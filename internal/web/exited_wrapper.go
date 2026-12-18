package web

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ihainan/corral/internal/sshx"
)

// exitedWrapperChildScript is the exact inner POSIX sh script invoked after
// preflight passes (pivot-v8 §2, pivot-v9 §1, Review P1-3).
//
// Its text is locked by TestWrapperV9_ChildScriptLocked:
//  1. Read own /proc/$$/stat field 22 (kernel starttime) inside a subshell so
//     outer positional args ($1, "$@") are untouched; $$ stays the inner sh PID,
//     and execve preserves both PID and kernel starttime.
//  2. printf '%s\t%s\n' "$$" "${_t:-0}" > "$1" 2>/dev/null || true — non-special
//     builtin; write/redirection failure never aborts sh.
//  3. shift; exec "$@" — replaces inner sh with the preflight-verified binary.
const exitedWrapperChildScript = `_t=$(set -f; IFS=' '; _s=$(tr '\n' ' ' < "/proc/$$/stat" 2>/dev/null) && case "$_s" in *') '*) set -- ${_s##*) }; shift 19 2>/dev/null && printf '%s' "$1" ;; esac); printf '%s\t%s\n' "$$" "${_t:-0}" > "$1" 2>/dev/null || true; shift; exec "$@"`

// wrapperSamplingBudgetMs is the maximum elapsed time allowed between tmux
// returning pane_pid and the creation script finishing /proc/<pane_pid>/stat
// (pivot-v7 §3, Review P1-3). Exceeding this budget or lacking a clock blanks
// shell_start so weak binding is refused.
const wrapperSamplingBudgetMs = 500

// wrapperDirVerifySh checks that a cache directory exists, is a real directory
// (never a symlink), is owned by the current user (-O), and is not writable by
// group or others (pivot-v3 §2, Review P1-9).
const wrapperDirVerifySh = `corral_dir_safe() {
  _cd=$1
  [ -n "$_cd" ] && [ ! -L "$_cd" ] && [ -d "$_cd" ] && [ -O "$_cd" ] || return 1
  _pm=$(stat -c %a "$_cd" 2>/dev/null || stat -f %Lp "$_cd" 2>/dev/null || echo "")
  case "$_pm" in
    ""|*[!0-7]*) return 1 ;;
    *2|*3|*6|*7|*[2367]?) return 1 ;;
  esac
  return 0
}`

// wrapperReadStartSh reads /proc/<pid>/stat field 22 (process start time in
// clock ticks after boot) safely by stripping everything through the last ") ".
const wrapperReadStartSh = `corral_proc_start() {
  [ -r "/proc/$1/stat" ] || return 1
  _st=$(tr '\n' ' ' < "/proc/$1/stat" 2>/dev/null) || return 1
  case "$_st" in
    *') '*) ;;
    *) return 1 ;;
  esac
  _st=${_st##*) }
  set -- $_st
  shift 19 2>/dev/null || return 1
  case "$1" in
    ""|*[!0-9]*) return 1 ;;
  esac
  printf '%s' "$1"
}
corral_now_ticks() {
  sh -c 'corral_t=$(tr "\n" " " < "/proc/$$/stat" 2>/dev/null) || exit 1; case "$corral_t" in *") "*) ;; *) exit 1 ;; esac; set -- ${corral_t##*) }; shift 19 2>/dev/null || exit 1; printf "%s" "$1"' 2>/dev/null
}`

// wrapperAtomicWriteSh atomically publishes a file without overwriting any
// existing target using noclobber (set -C) temp file + hard-link (ln) + rm
// inside a umask 077 subshell (pivot-v4 §1, pivot-v5 §1, pivot-v6 §1).
const wrapperAtomicWriteSh = `corral_atomic_pub() {
  _ad=$1 _af=$2 _ac=$3
  (
    umask 077
    _rnd=$(od -An -N6 -tx1 /dev/urandom 2>/dev/null | tr -d ' \t\r\n')
    [ -n "$_rnd" ] || _rnd="$$.$(date +%s 2>/dev/null || echo 0)"
    _tmp="$_ad/.${_af}.$$.${_rnd}.tmp"
    set -C
    printf '%s\n' "$_ac" > "$_tmp" 2>/dev/null || exit 1
    if ln "$_tmp" "$_ad/$_af" 2>/dev/null; then
      rm -f "$_tmp" 2>/dev/null
      exit 0
    fi
    rm -f "$_tmp" 2>/dev/null
    exit 1
  )
}`

// wrapperResolveExternalSh resolves an external executable file for $1 while:
//   - Defeating Bash-as-sh exported shell functions (BASH_FUNC_foo%%) and builtins (pivot-v9 §2).
//   - Disabling pathname expansion (set -f) around $PATH splitting so wildcards
//     in $PATH entries never expand into unintended directories (Review N4).
const wrapperResolveExternalSh = `corral_resolve_external() {
  _c=$1
  _res=""
  _notexec=""
  case "$_c" in
    */*)
      if [ -e "$_c" ]; then
        if [ -f "$_c" ] && [ ! -d "$_c" ] && [ -x "$_c" ]; then
          _res=$_c
        else
          _notexec=$_c
        fi
      fi
      return
      ;;
  esac
  _cv=$(command -v -- "$_c" 2>/dev/null || true)
  case "$_cv" in
    /*)
      if [ -f "$_cv" ] && [ ! -d "$_cv" ] && [ -x "$_cv" ]; then
        _res=$_cv
        return
      elif [ -e "$_cv" ]; then
        _notexec=$_cv
      fi
      ;;
  esac
  case "$-" in *f*) _had_f=1 ;; *) _had_f=0 ;; esac
  set -f
  _oldifs=$IFS
  IFS=:
  for _pd in $PATH; do
    [ -n "$_pd" ] || _pd=.
    _cand="$_pd/$_c"
    if [ -f "$_cand" ] && [ ! -d "$_cand" ] && [ -x "$_cand" ]; then
      _res=$_cand
      break
    elif [ -e "$_cand" ] && [ -z "$_notexec" ]; then
      _notexec=$_cand
    fi
  done
  IFS=$_oldifs
  [ "$_had_f" = "1" ] || set +f
}`

// wrapperScanSurvivorsSh scans /proc/[0-9]*/stat IN-PROCESS (zero forks / zero
// subshells) to determine whether any non-zombie process other than $$ remains
// in the wrapper's foreground process group after the child exits
// (pivot-v5 §2, pivot-v6 §2, Review P1-5):
//   - "0": verified complete enumeration (saw self in glob) with zero unreadable
//     or unparseable live entries and zero surviving processes in pgrp.
//   - "1": at least one surviving process confirmed in pgrp.
//   - "?": /proc unavailable, globbing disabled (self not enumerated), or any
//     existing process stat was unreadable or failed to parse.
const wrapperScanSurvivorsSh = `corral_scan_survivors() {
  surv="?"
  [ -r "/proc/$$/stat" ] || return
  _my=$$
  _myline=""
  while IFS= read -r _p; do
    _myline="$_myline $_p"
  done < "/proc/$$/stat" 2>/dev/null
  case "$_myline" in
    *') '*) ;;
    *) return ;;
  esac
  _myrest=${_myline##*) }
  set -- $_myrest
  _mypgrp=$3
  case "$_mypgrp" in ''|*[!0-9]*) return ;; esac
  _saw_self=0
  _uncertain=0
  _found=0
  for _sf in /proc/[0-9]*/stat; do
    case "$_sf" in
      /proc/[0-9]*/stat)
        # Literal unexpanded glob (e.g. set -f / noglob active) -> incomplete enumeration.
        if [ "$_sf" = "/proc/[0-9]*/stat" ]; then
          _uncertain=1
          break
        fi
        ;;
    esac
    _sp=${_sf#/proc/}
    _sp=${_sp%/stat}
    case "$_sp" in
      ""|*[!0-9]*) _uncertain=1; continue ;;
    esac
    if [ "$_sp" = "$_my" ]; then
      _saw_self=1
      continue
    fi
    if [ ! -e "$_sf" ]; then
      continue
    fi
    if [ ! -r "$_sf" ]; then
      [ -e "$_sf" ] && _uncertain=1
      continue
    fi
    _line=""
    if ! { while IFS= read -r _p; do _line="$_line $_p"; done < "$_sf"; } 2>/dev/null; then
      [ -e "$_sf" ] && _uncertain=1
      continue
    fi
    case "$_line" in
      *') '*) ;;
      *)
        [ -e "$_sf" ] && _uncertain=1
        continue
        ;;
    esac
    _rest=${_line##*) }
    set -- $_rest
    _state=$1
    _pgrp=$3
    case "$_pgrp" in
      ""|*[!0-9]*)
        [ -e "$_sf" ] && _uncertain=1
        continue
        ;;
    esac
    case "$_state" in
      Z|X|x) continue ;;
    esac
    if [ "$_pgrp" = "$_mypgrp" ]; then
      _found=1
      break
    fi
  done
  if [ "$_found" = "1" ]; then
    surv=1
  elif [ "$_saw_self" = "1" ] && [ "$_uncertain" = "0" ]; then
    surv=0
  else
    surv="?"
  fi
}`

// wrapperReadPkgVerSh extracts a read-only semver string from an adjacent
// package.json (same directory or parent directory of a Node script) without
// executing anything.
const wrapperReadPkgVerSh = `corral_read_pkg_ver() {
  _rp=$1
  _pver="-"
  _rdir=${_rp%/*}
  for _pj in "$_rdir/package.json" "${_rdir%/*}/package.json"; do
    if [ -f "$_pj" ] && [ -r "$_pj" ]; then
      _pv=$(awk -F'"' '/"version"[[:space:]]*:/ { print $4; exit }' "$_pj" 2>/dev/null | tr -d ' \t\r\n')
      case "$_pv" in
        [0-9]*.[0-9]*) _pver=$_pv; break ;;
      esac
    fi
  done
  printf '%s' "$_pver"
}`

// buildExitedWrapperScript builds the POSIX /bin/sh outer wrapper body executed
// inside the pane after the user's login shell profile and PATH supplement chain.
//
// Position arguments passed to the outer wrapper (`corral-run`):
//
//	$1 = token
//	$2 = cache_dir (or "-" if host dir check failed)
//	$3 = command name (e.g. "claude", "codex", ...)
//	$4.. = agent CLI arguments
func buildExitedWrapperScript(envPrefix string) string {
	var b strings.Builder
	b.WriteString(agentSupplementPathBody)
	b.WriteString("\nexport PATH\nunset _corral_run\n")
	if envPrefix != "" {
		b.WriteString(envPrefix)
		b.WriteByte('\n')
	}
	b.WriteString("trap : INT TERM QUIT\n")
	b.WriteString(wrapperDirVerifySh + "\n")
	b.WriteString(wrapperReadStartSh + "\n")
	b.WriteString(wrapperAtomicWriteSh + "\n")
	b.WriteString(wrapperResolveExternalSh + "\n")
	b.WriteString(wrapperScanSurvivorsSh + "\n")
	b.WriteString(wrapperReadPkgVerSh + "\n")
	b.WriteString(`tok=$1
dir=$2
shift 2
cmd=$1
shift
wstart=$(corral_proc_start "$$" 2>/dev/null || echo 0)
bootid=$(cat /proc/sys/kernel/random/boot_id 2>/dev/null | tr -d ' \t\r\n' || true)
[ -n "$bootid" ] || bootid="-"
own=0
if [ -n "$tok" ] && [ "$dir" != "-" ] && corral_dir_safe "$dir"; then
  if [ -f "$dir/$tok.ticket" ] && mv "$dir/$tok.ticket" "$dir/$tok.claimed.$$.$wstart" 2>/dev/null; then
    own=1
  fi
fi
corral_resolve_external "$cmd"
if [ -z "$_res" ]; then
  _lfreason="not_found"
  _lfpath="not_found"
  _lfrc=127
  if [ -n "$_notexec" ]; then
    _lfreason="not_executable"
    _lfpath=$(printf '%s' "$_notexec" | tr '\t\r\n' '   ')
    _lfrc=126
  fi
  if [ "$own" = "1" ]; then
    _ts=$(date +%s 2>/dev/null || echo 0)
    _scmd=$(printf '%s' "$cmd" | tr '\t\r\n' '   ')
    corral_atomic_pub "$dir" "$tok.launchfail" "$(printf 'v9\tlaunchfail\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s' "$tok" "$$" "$wstart" "$bootid" "$_lfreason" "$_scmd" "$_lfpath" "$_ts")" || true
  fi
  printf 'corral: %s: %s\n' "$cmd" "$_lfreason" >&2
  exit "$_lfrc"
fi
_realp=$(readlink -f "$_res" 2>/dev/null || realpath "$_res" 2>/dev/null || printf '%s' "$_res")
_magic=$(od -An -N4 -tx1 "$_realp" 2>/dev/null | tr -d ' \t\r\n')
[ -n "$_magic" ] || _magic="-"
_shebang="-"
_pkgver="-"
case "$_magic" in
  2321*)
    _shebang=$(head -n 1 "$_realp" 2>/dev/null | tr '\t\r\n' '   ' | cut -c1-160)
    [ -n "$_shebang" ] || _shebang="-"
    _pkgver=$(corral_read_pkg_ver "$_realp")
    ;;
esac
cpidfile="/dev/null"
if [ "$own" = "1" ]; then
  _ts=$(date +%s 2>/dev/null || echo 0)
  _pre=$(corral_now_ticks || echo 0)
  _scmd=$(printf '%s' "$cmd" | tr '\t\r\n' '   ')
  _sres=$(printf '%s' "$_res" | tr '\t\r\n' '   ')
  _sreal=$(printf '%s' "$_realp" | tr '\t\r\n' '   ')
  corral_atomic_pub "$dir" "$tok.child" "$(printf 'v9\tchild\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s' "$tok" "$$" "$wstart" "$bootid" "$_scmd" "$_sres" "$_sreal" "$_magic" "$_shebang" "$_ts" "$_pre" "$_pkgver")" || true
  if ( umask 077; set -C; : > "$dir/$tok.cpid" ) 2>/dev/null; then
    cpidfile="$dir/$tok.cpid"
  fi
fi
/bin/sh -c ` + sshx.QuoteShell(exitedWrapperChildScript) + ` corral-child "$cpidfile" "$_res" "$@"
code=$?
if [ "$own" = "1" ]; then
  corral_scan_survivors
  _post=$(corral_now_ticks || echo 0)
  cpid=0
  cstart=0
  if [ "$cpidfile" != "/dev/null" ] && [ -r "$cpidfile" ]; then
    IFS='	 ' read -r _rawcp _rawcs < "$cpidfile" 2>/dev/null || true
    case "$_rawcp" in
      ""|*[!0-9]*) cpid=0 ;;
      *) cpid=$_rawcp ;;
    esac
    case "$_rawcs" in
      ""|*[!0-9]*) cstart=0 ;;
      *) cstart=$_rawcs ;;
    esac
  fi
  _ts=$(date +%s 2>/dev/null || echo 0)
  corral_atomic_pub "$dir" "$tok.exit" "$(printf 'v9\texit\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s' "$tok" "$$" "$wstart" "$bootid" "$cpid" "$code" "$surv" "$_ts" "$_post" "$cstart")" || true
fi
exit "$code"
`)
	return b.String()
}

// Parsed wrapper-shell protocol records.

type wrapperCreatedRecord struct {
	Token       string
	PaneID      string
	PanePID     int64
	ShellStart  int64
	BootID      string
	ServerPID   string
	ServerStart string
	T0          int64
	TS          int64
	CacheDir    string
}

type wrapperClaimedRecord struct {
	Token      string
	ShellPID   int64
	ShellStart int64
}

type wrapperChildMetaRecord struct {
	Token      string
	ShellPID   int64
	ShellStart int64
	BootID     string
	Cmd        string
	Resolved   string
	RealPath   string
	Magic      string
	Shebang    string
	TS         int64
	PreStart   int64  // kernel ticks sampled right before invoking inner sh (P1-3)
	Version    string // optional read-only package.json version (P1-4)
}

type wrapperLaunchFailRecord struct {
	Token      string
	ShellPID   int64
	ShellStart int64
	BootID     string
	Reason     string // "not_found" | "not_executable"
	Cmd        string
	Path       string
	TS         int64
}

type wrapperExitRecord struct {
	Token      string
	ShellPID   int64
	ShellStart int64
	BootID     string
	ChildPID   int64
	ChildStart int64 // independent child kernel starttime recorded in .cpid before exec (P1-3)
	Code       int
	Survivors  string // "0" | "1" | "?"
	TS         int64
	PostStart  int64 // kernel ticks sampled right after child exited (P1-3)
}

type wrapperChildLiveProbe struct {
	Token      string
	ChildPID   int64
	PPID       int64
	ChildStart int64
	ExeReal    string
	Cmdline    []string
	ShellStart int64  // live /proc/<ppid>/stat starttime verified at probe time (P1-3)
	HostBootID string // live /proc/sys/kernel/random/boot_id verified at probe time (P1-3)
	PkgVersion string // optional read-only package.json version for Node scripts (P1-4)
}

// wrapperTokenBundle aggregates all wrapper files observed for one launch token
// during a single remote host scan.
type wrapperTokenBundle struct {
	Token      string
	Created    *wrapperCreatedRecord
	Claimed    *wrapperClaimedRecord
	ChildMeta  *wrapperChildMetaRecord
	ChildPID   int64
	ChildStart int64 // independent child starttime from .cpid (P1-3)
	ChildProbe *wrapperChildLiveProbe
	LaunchFail *wrapperLaunchFailRecord
	Exit       *wrapperExitRecord
}

// wrapperTokenSpec names a launch token and its persisted cache directory (P1-9).
type wrapperTokenSpec struct {
	Token    string
	CacheDir string
}

func cleanWrapperOptField(s string) string {
	s = strings.TrimSpace(s)
	if s == "-" {
		return ""
	}
	return s
}

func parseWrapperCreatedLine(line string) (wrapperCreatedRecord, bool) {
	line = strings.TrimSpace(line)
	if rest, ok := strings.CutPrefix(line, "created "); ok {
		line = rest
	}
	f := strings.Split(line, "\t")
	if len(f) < 11 || f[0] != "v9" || f[1] != "created" || !exitedTokenRE.MatchString(f[2]) {
		return wrapperCreatedRecord{}, false
	}
	if !tmuxPane.MatchString(f[3]) {
		return wrapperCreatedRecord{}, false
	}
	panePID, err := strconv.ParseInt(f[4], 10, 64)
	if err != nil || panePID <= 0 {
		return wrapperCreatedRecord{}, false
	}
	var shellStart int64
	if s := cleanWrapperOptField(f[5]); s != "" {
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil || v <= 0 {
			return wrapperCreatedRecord{}, false
		}
		shellStart = v
	}
	bootID := cleanWrapperOptField(f[6])
	srvPID := cleanWrapperOptField(f[7])
	srvStart := cleanWrapperOptField(f[8])
	if srvPID != "" {
		if _, err := strconv.ParseInt(srvPID, 10, 64); err != nil {
			srvPID = ""
		}
	}
	if srvStart != "" {
		if _, err := strconv.ParseInt(srvStart, 10, 64); err != nil {
			srvStart = ""
		}
	}
	t0, _ := strconv.ParseInt(cleanWrapperOptField(f[9]), 10, 64)
	ts, _ := strconv.ParseInt(cleanWrapperOptField(f[10]), 10, 64)
	cacheDir := ""
	if len(f) >= 12 {
		cacheDir = cleanWrapperOptField(f[11])
	}
	return wrapperCreatedRecord{
		Token:       f[2],
		PaneID:      f[3],
		PanePID:     panePID,
		ShellStart:  shellStart,
		BootID:      bootID,
		ServerPID:   srvPID,
		ServerStart: srvStart,
		T0:          t0,
		TS:          ts,
		CacheDir:    cacheDir,
	}, true
}

// parseWrapperClaimedLine parses "v9\tclaimed\t<tok>\t<pid>\t<start>" or "<tok>.claimed.<pid>.<start>".
func parseWrapperClaimedLine(line string) (wrapperClaimedRecord, bool) {
	line = strings.TrimSpace(line)
	if rest, ok := strings.CutPrefix(line, "claimed "); ok {
		line = rest
	}
	if strings.HasPrefix(line, "v9\tclaimed\t") {
		f := strings.Split(line, "\t")
		if len(f) < 5 || !exitedTokenRE.MatchString(f[2]) {
			return wrapperClaimedRecord{}, false
		}
		pid, err1 := strconv.ParseInt(f[3], 10, 64)
		start, err2 := strconv.ParseInt(f[4], 10, 64)
		if err1 != nil || pid <= 0 || err2 != nil || start <= 0 {
			return wrapperClaimedRecord{}, false
		}
		return wrapperClaimedRecord{Token: f[2], ShellPID: pid, ShellStart: start}, true
	}
	base := filepath.Base(line)
	idx := strings.Index(base, ".claimed.")
	if idx <= 0 {
		return wrapperClaimedRecord{}, false
	}
	tok := base[:idx]
	if !exitedTokenRE.MatchString(tok) {
		return wrapperClaimedRecord{}, false
	}
	rest := base[idx+len(".claimed."):]
	pidStr, startStr, ok := strings.Cut(rest, ".")
	if !ok {
		return wrapperClaimedRecord{}, false
	}
	pid, err1 := strconv.ParseInt(pidStr, 10, 64)
	start, err2 := strconv.ParseInt(startStr, 10, 64)
	if err1 != nil || pid <= 0 || err2 != nil || start <= 0 {
		return wrapperClaimedRecord{}, false
	}
	return wrapperClaimedRecord{Token: tok, ShellPID: pid, ShellStart: start}, true
}

func parseWrapperChildMetaLine(line string) (wrapperChildMetaRecord, bool) {
	line = strings.TrimSpace(line)
	f := strings.Split(line, "\t")
	if len(f) < 12 || f[0] != "v9" || f[1] != "child" || !exitedTokenRE.MatchString(f[2]) {
		return wrapperChildMetaRecord{}, false
	}
	pid, err1 := strconv.ParseInt(f[3], 10, 64)
	start, err2 := strconv.ParseInt(f[4], 10, 64)
	if err1 != nil || pid <= 0 || err2 != nil || start <= 0 {
		return wrapperChildMetaRecord{}, false
	}
	ts, _ := strconv.ParseInt(f[11], 10, 64)
	var preStart int64
	if len(f) >= 13 {
		preStart, _ = strconv.ParseInt(cleanWrapperOptField(f[12]), 10, 64)
	}
	ver := ""
	if len(f) >= 14 {
		ver = cleanWrapperOptField(f[13])
	}
	return wrapperChildMetaRecord{
		Token:      f[2],
		ShellPID:   pid,
		ShellStart: start,
		BootID:     cleanWrapperOptField(f[5]),
		Cmd:        cleanWrapperOptField(f[6]),
		Resolved:   cleanWrapperOptField(f[7]),
		RealPath:   cleanWrapperOptField(f[8]),
		Magic:      cleanWrapperOptField(f[9]),
		Shebang:    cleanWrapperOptField(f[10]),
		TS:         ts,
		PreStart:   preStart,
		Version:    ver,
	}, true
}

func parseWrapperLaunchFailLine(line string) (wrapperLaunchFailRecord, bool) {
	line = strings.TrimSpace(line)
	if rest, ok := strings.CutPrefix(line, "launchfail "); ok {
		line = rest
	}
	f := strings.Split(line, "\t")
	if len(f) < 10 || f[0] != "v9" || f[1] != "launchfail" || !exitedTokenRE.MatchString(f[2]) {
		return wrapperLaunchFailRecord{}, false
	}
	pid, err1 := strconv.ParseInt(f[3], 10, 64)
	start, err2 := strconv.ParseInt(f[4], 10, 64)
	if err1 != nil || pid <= 0 || err2 != nil || start <= 0 {
		return wrapperLaunchFailRecord{}, false
	}
	reason := strings.TrimSpace(f[6])
	if reason != "not_found" && reason != "not_executable" {
		return wrapperLaunchFailRecord{}, false
	}
	ts, _ := strconv.ParseInt(f[9], 10, 64)
	return wrapperLaunchFailRecord{
		Token:      f[2],
		ShellPID:   pid,
		ShellStart: start,
		BootID:     cleanWrapperOptField(f[5]),
		Reason:     reason,
		Cmd:        cleanWrapperOptField(f[7]),
		Path:       cleanWrapperOptField(f[8]),
		TS:         ts,
	}, true
}

func parseWrapperExitLine(line string) (wrapperExitRecord, bool) {
	line = strings.TrimSpace(line)
	f := strings.Split(line, "\t")
	if len(f) < 10 || f[0] != "v9" || f[1] != "exit" || !exitedTokenRE.MatchString(f[2]) {
		return wrapperExitRecord{}, false
	}
	pid, err1 := strconv.ParseInt(f[3], 10, 64)
	start, err2 := strconv.ParseInt(f[4], 10, 64)
	if err1 != nil || pid <= 0 || err2 != nil || start <= 0 {
		return wrapperExitRecord{}, false
	}
	cpid, err3 := strconv.ParseInt(f[6], 10, 64)
	if err3 != nil || cpid < 0 {
		return wrapperExitRecord{}, false
	}
	code, err4 := strconv.Atoi(f[7])
	if err4 != nil || code < 0 || code > 255 {
		return wrapperExitRecord{}, false
	}
	surv := strings.TrimSpace(f[8])
	if surv != "0" && surv != "1" && surv != "?" {
		return wrapperExitRecord{}, false
	}
	ts, _ := strconv.ParseInt(f[9], 10, 64)
	var postStart int64
	if len(f) >= 11 {
		postStart, _ = strconv.ParseInt(cleanWrapperOptField(f[10]), 10, 64)
	}
	var childStart int64
	if len(f) >= 12 {
		childStart, _ = strconv.ParseInt(cleanWrapperOptField(f[11]), 10, 64)
	}
	return wrapperExitRecord{
		Token:      f[2],
		ShellPID:   pid,
		ShellStart: start,
		BootID:     cleanWrapperOptField(f[5]),
		ChildPID:   cpid,
		ChildStart: childStart,
		Code:       code,
		Survivors:  surv,
		TS:         ts,
		PostStart:  postStart,
	}, true
}

func parseWrapperChildProbeLine(line string) (wrapperChildLiveProbe, bool) {
	line = strings.TrimSpace(line)
	f := strings.Split(line, "\t")
	if len(f) < 7 || f[0] != "v9" || f[1] != "cprobe" || !exitedTokenRE.MatchString(f[2]) {
		return wrapperChildLiveProbe{}, false
	}
	cpid, err1 := strconv.ParseInt(f[3], 10, 64)
	ppid, err2 := strconv.ParseInt(f[4], 10, 64)
	cstart, err3 := strconv.ParseInt(f[5], 10, 64)
	if err1 != nil || cpid <= 0 || err2 != nil || ppid <= 0 || err3 != nil || cstart <= 0 {
		return wrapperChildLiveProbe{}, false
	}
	exeReal := cleanWrapperOptField(f[6])
	var cmdline []string
	if len(f) >= 8 && f[7] != "" && f[7] != "-" {
		for _, part := range strings.Split(f[7], "\x1f") {
			if part != "" {
				cmdline = append(cmdline, part)
			}
		}
	}
	var shellStart int64
	if len(f) >= 9 {
		shellStart, _ = strconv.ParseInt(cleanWrapperOptField(f[8]), 10, 64)
	}
	hostBootID := ""
	if len(f) >= 10 {
		hostBootID = cleanWrapperOptField(f[9])
	}
	pkgVer := ""
	if len(f) >= 11 {
		pkgVer = cleanWrapperOptField(f[10])
	}
	return wrapperChildLiveProbe{
		Token:      f[2],
		ChildPID:   cpid,
		PPID:       ppid,
		ChildStart: cstart,
		ExeReal:    exeReal,
		Cmdline:    cmdline,
		ShellStart: shellStart,
		HostBootID: hostBootID,
		PkgVersion: pkgVer,
	}, true
}

// wrapperDecision is the v9 adoption decision for a completed wrapper launch.
type wrapperDecision struct {
	Ready        bool   // true when the launch has reached a terminal decision
	ExitCode     *int   // non-nil ONLY for Path R verified native body with survivors=0
	ExitAbnormal bool   // true for non-zero Path R exit or explicit launch_failed
	FailKind     string // "", "exit_code:N", "launch_failed", "exit_unknown"
	ExitReason   string // diagnostic detail (e.g. "claude (not_found)")
	Confidence   int    // exitConfExplicit (Path R or launch_failed) or exitConfInferred (unknown)
	Source       string // "wrapper:path_r" | "wrapper:launch_failed" | "wrapper:path_q_unknown" | "wrapper:unknown"
}

// evaluateWrapperExit implements the pivot-v9 §1 & §2 adoption rules cleanly as
// a pure function so every scenario can be exhaustively unit tested:
//
//  1. Explicit preflight launch failure (.launchfail with verified shell identity)
//     -> FailKind="launch_failed", ExitAbnormal=true, ExitReason="<cmd> (<path>: <reason>)".
//  2. Invalidated pending launch (wrapper exited while agent kept running, v4 §4 & v5 §2)
//     -> "exited, exit code unknown", ExitAbnormal=false (NO alert).
//  3. Missing exit file or mismatched shell/boot/child identity
//     -> "exited, exit code unknown", ExitAbnormal=false (NO alert).
//  4. Path Q (never observed in any live scan: verifiedKind == "")
//     -> "exited, exit code unknown", ExitAbnormal=false (NO alert, v9 §1).
//  5. Launcher (npm Codex) or unknown executable form (verifiedKind != "native")
//     -> "exited, exit code unknown", ExitAbnormal=false (NO alert, v8 §1 & v9 §1).
//  6. survivors != "0" ("1" or "?")
//     -> "exited, exit code unknown", ExitAbnormal=false (NO alert, v5 §2 & v6 §2).
//  7. Path R (verifiedKind == "native" && survivors == "0" && full identity matches)
//     -> Adopt exit.Code! code == 0 => normal; code != 0 => abnormal + FailKind="exit_code:N" (alert).
func evaluateWrapperExit(
	shellPID, shellStart int64,
	bootID string,
	childPID, childStart int64,
	verifiedKind wrapperBodyClass,
	invalidated bool,
	launchFail *wrapperLaunchFailRecord,
	exitRec *wrapperExitRecord,
) wrapperDecision {
	// Rule 1: Explicit preflight launch failure (only from .launchfail, never from 126/127!).
	if launchFail != nil && wrapperShellIdentityMatches(shellPID, shellStart, bootID, launchFail.ShellPID, launchFail.ShellStart, launchFail.BootID) {
		detail := launchFail.Cmd
		if launchFail.Path != "" && launchFail.Path != "not_found" {
			detail = fmt.Sprintf("%s (%s: %s)", launchFail.Cmd, launchFail.Path, launchFail.Reason)
		} else {
			detail = fmt.Sprintf("%s (%s)", launchFail.Cmd, launchFail.Reason)
		}
		return wrapperDecision{
			Ready:        true,
			ExitAbnormal: true,
			FailKind:     "launch_failed",
			ExitReason:   truncate(detail, 240),
			Confidence:   exitConfExplicit,
			Source:       "wrapper:launch_failed",
		}
	}

	unknown := wrapperDecision{
		Ready:        true,
		ExitAbnormal: false,
		FailKind:     "exit_unknown",
		Confidence:   exitConfInferred,
		Source:       "wrapper:unknown",
	}

	// Rule 2: Persisted invalidation (wrapper exited while agent still lived).
	if invalidated {
		unknown.ExitReason = "wrapper_invalidated"
		return unknown
	}

	// Rule 3: Must have an identity-verified exit file.
	if exitRec == nil || !wrapperShellIdentityMatches(shellPID, shellStart, bootID, exitRec.ShellPID, exitRec.ShellStart, exitRec.BootID) {
		return unknown
	}

	// Rule 4: Path Q (never observed alive during runtime) -> ALWAYS unknown, NO alert!
	if verifiedKind == "" {
		unknown.Source = "wrapper:path_q_unknown"
		unknown.ExitReason = "fast_exit"
		return unknown
	}

	// Rule 5: Forwarding launcher or unknown form -> ALWAYS unknown, NO alert!
	if verifiedKind == wrapperBodyLauncher {
		unknown.ExitReason = "npm_launcher"
		return unknown
	}
	if verifiedKind != wrapperBodyNative {
		unknown.ExitReason = "unverified_body"
		return unknown
	}

	// Rule 6: survivors must be strictly "0".
	if exitRec.Survivors != "0" {
		unknown.ExitReason = "survivors"
		return unknown
	}

	// Child PID AND independent starttime must match the Path-R verified child identity (Review P1-3).
	if childPID <= 0 || childStart <= 0 || exitRec.ChildPID != childPID || exitRec.ChildStart != childStart {
		return unknown
	}
	if childStart < shellStart {
		return unknown
	}
	if exitRec.PostStart > 0 && childStart > exitRec.PostStart {
		return unknown
	}

	// Rule 7: Path R verified native body + survivors=0 -> adopt exit code!
	code := exitRec.Code
	abnormal := code != 0
	failKind := ""
	if abnormal {
		failKind = fmt.Sprintf("exit_code:%d", code)
	}
	return wrapperDecision{
		Ready:        true,
		ExitCode:     &code,
		ExitAbnormal: abnormal,
		FailKind:     failKind,
		Confidence:   exitConfExplicit,
		Source:       "wrapper:path_r",
	}
}

// wrapperShellIdentityMatches enforces v6 §1 strict binding:
// shellPID, shellStart (> 0), and bootID (non-empty) must ALL match.
func wrapperShellIdentityMatches(wantPID, wantStart int64, wantBoot string, gotPID, gotStart int64, gotBoot string) bool {
	if wantPID <= 0 || gotPID != wantPID {
		return false
	}
	if wantStart <= 0 || gotStart != wantStart {
		return false
	}
	if wantBoot == "" || gotBoot != wantBoot {
		return false
	}
	return true
}

// wrapperBindingMatchesCreatedAndClaimed verifies the v6 §1 & Review P1-3 binding contract:
//  1. .created exists with expected token, non-empty shellStart > 0, and bootID != "".
//  2. .claimed.<pid>.<start> matches created.Token, created.PanePID, and created.ShellStart.
func wrapperBindingMatchesCreatedAndClaimed(expectedTok string, created *wrapperCreatedRecord, claimed *wrapperClaimedRecord) bool {
	if created == nil || claimed == nil {
		return false
	}
	if expectedTok != "" && created.Token != expectedTok {
		return false
	}
	if created.PanePID <= 0 || created.ShellStart <= 0 || created.BootID == "" {
		return false
	}
	return claimed.Token == created.Token &&
		claimed.ShellPID == created.PanePID &&
		claimed.ShellStart == created.ShellStart
}

func sanitizeWrapperCacheDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" || dir == "-" || !strings.HasPrefix(dir, "/") {
		return ""
	}
	if strings.ContainsAny(dir, "\x00\r\n\t") {
		return ""
	}
	return filepath.Clean(dir)
}

func sanitizeWrapperTokenSpecs(specs []wrapperTokenSpec) []wrapperTokenSpec {
	if len(specs) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(specs))
	out := make([]wrapperTokenSpec, 0, len(specs))
	for _, s := range specs {
		if !exitedTokenRE.MatchString(s.Token) {
			continue
		}
		cd := sanitizeWrapperCacheDir(s.CacheDir)
		key := s.Token + "\x00" + cd
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, wrapperTokenSpec{Token: s.Token, CacheDir: cd})
	}
	return out
}

// wrapperReadAndProbeTokensSnippet builds the shell snippet for plain token
// lists (using the host's default cache directory).
func wrapperReadAndProbeTokensSnippet(readTokens, deleteTokens []string) string {
	reads := make([]wrapperTokenSpec, 0, len(readTokens))
	for _, t := range readTokens {
		reads = append(reads, wrapperTokenSpec{Token: t})
	}
	dels := make([]wrapperTokenSpec, 0, len(deleteTokens))
	for _, t := range deleteTokens {
		dels = append(dels, wrapperTokenSpec{Token: t})
	}
	return wrapperReadAndProbeTokenSpecsSnippet(reads, dels, readTokens)
}

// wrapperReadAndProbeTokenSpecsSnippet builds the shell snippet appended to
// tmux_all scans (and standalone probes) to:
//  1. Verify corral_dir_safe on each token's saved cache_dir (or default cache dir)
//     before reading or deleting (Review P1-9).
//  2. Read ONLY the specified active readSpecs' wrapper files (.created,
//     .claimed.*, .child, .cpid, .launchfail, .exit) AND probe /proc/<cpid>
//     (stat ppid/starttime re-checked after exe+cmdline, live shell starttime,
//     live host boot_id, read-only package.json version) for Path R verification
//     (Review P0-1, P1-3, P1-4).
//  3. Delete ONLY deleteSpecs (already persisted/terminal).
//  4. Prune >7-day orphan token files ONLY when their token is NOT in activeKeepTokens
//     (Review P1-9: never deletes active long-running instances' .cpid/.child/.created!).
func wrapperReadAndProbeTokenSpecsSnippet(readSpecs, deleteSpecs []wrapperTokenSpec, activeKeepTokens []string) string {
	return wrapperReadAndProbeTokenSpecsSnippetWithCleanup(readSpecs, deleteSpecs, activeKeepTokens, true)
}

func wrapperReadAndProbeTokenSpecsSnippetWithCleanup(readSpecs, deleteSpecs []wrapperTokenSpec, activeKeepTokens []string, allowOrphanCleanup bool) string {
	reads := sanitizeWrapperTokenSpecs(readSpecs)
	dels := sanitizeWrapperTokenSpecs(deleteSpecs)
	keeps := sanitizeExitTokens(activeKeepTokens)
	if len(reads) == 0 && len(dels) == 0 {
		return ""
	}
	// Group reads and deletes by cacheDir ("" means default "${XDG_CACHE_HOME:-$HOME/.cache}/corral/exits").
	readByDir := map[string][]string{}
	delByDir := map[string][]string{}
	dirOrder := []string{}
	seenDir := map[string]bool{}
	addDir := func(d string) {
		if !seenDir[d] {
			seenDir[d] = true
			dirOrder = append(dirOrder, d)
		}
	}
	for _, s := range reads {
		addDir(s.CacheDir)
		readByDir[s.CacheDir] = append(readByDir[s.CacheDir], s.Token)
	}
	for _, s := range dels {
		addDir(s.CacheDir)
		delByDir[s.CacheDir] = append(delByDir[s.CacheDir], s.Token)
	}
	addDir("")

	var b strings.Builder
	b.WriteString(wrapperDirVerifySh + "\n")
	b.WriteString(wrapperReadPkgVerSh + "\n")
	b.WriteString("_corral_defxd=\"${XDG_CACHE_HOME:-$HOME/.cache}/corral/exits\"\n")
	b.WriteString("_corral_hboot=$(cat /proc/sys/kernel/random/boot_id 2>/dev/null | tr -d ' \\t\\r\\n' || true)\n")
	b.WriteString("[ -n \"$_corral_hboot\" ] || _corral_hboot=\"-\"\n")
	if len(reads) > 0 {
		b.WriteString("_corral_cprobe() {\n")
		b.WriteString("  _ptok=$1 _ppid_c=$2\n")
		b.WriteString("  [ -r \"/proc/$_ppid_c/stat\" ] || return 0\n")
		b.WriteString("  _csline=$(tr '\\n' ' ' < \"/proc/$_ppid_c/stat\" 2>/dev/null || true)\n")
		b.WriteString("  case \"$_csline\" in *') '*) ;; *) return 0 ;; esac\n")
		b.WriteString("  _csrest=${_csline##*) }\n")
		b.WriteString("  set -- $_csrest\n")
		b.WriteString("  _cppid=$2\n")
		b.WriteString("  shift 19 2>/dev/null && _cstart=$1 || _cstart=\"\"\n")
		b.WriteString("  [ -n \"$_cppid\" ] && [ -n \"$_cstart\" ] || return 0\n")
		b.WriteString("  _cexe=$(readlink -f \"/proc/$_ppid_c/exe\" 2>/dev/null || readlink \"/proc/$_ppid_c/exe\" 2>/dev/null || true)\n")
		b.WriteString("  _cexe=$(printf '%s' \"$_cexe\" | tr '\\t\\r\\n' '   ')\n")
		b.WriteString("  [ -n \"$_cexe\" ] || _cexe=\"-\"\n")
		b.WriteString("  _ccmd=$(tr '\\0' '\\037' < \"/proc/$_ppid_c/cmdline\" 2>/dev/null | tr '\\t\\r\\n' '   ' | cut -c1-1024 || true)\n")
		b.WriteString("  [ -n \"$_ccmd\" ] || _ccmd=\"-\"\n")
		// Re-check /proc/<cpid>/stat after reading exe+cmdline to rule out PID reuse mid-probe.
		b.WriteString("  _csline2=$(tr '\\n' ' ' < \"/proc/$_ppid_c/stat\" 2>/dev/null || true)\n")
		b.WriteString("  case \"$_csline2\" in *') '*) ;; *) return 0 ;; esac\n")
		b.WriteString("  _csrest2=${_csline2##*) }\n")
		b.WriteString("  set -- $_csrest2\n")
		b.WriteString("  _cppid2=$2\n")
		b.WriteString("  shift 19 2>/dev/null && _cstart2=$1 || _cstart2=\"\"\n")
		b.WriteString("  [ \"$_cppid2\" = \"$_cppid\" ] && [ \"$_cstart2\" = \"$_cstart\" ] || return 0\n")
		// Read live parent (wrapper shell) starttime from /proc/<cppid>/stat for P1-3 verification.
		b.WriteString("  _sstart=\"-\"\n")
		b.WriteString("  if [ -r \"/proc/$_cppid/stat\" ]; then\n")
		b.WriteString("    _ssline=$(tr '\\n' ' ' < \"/proc/$_cppid/stat\" 2>/dev/null || true)\n")
		b.WriteString("    case \"$_ssline\" in *') '*) _ssrest=${_ssline##*) }; set -- $_ssrest; shift 19 2>/dev/null && [ -n \"$1\" ] && _sstart=$1 ;; esac\n")
		b.WriteString("  fi\n")
		// Read-only package.json version hint if Node script (P1-4).
		b.WriteString("  _pver=\"-\"\n")
		b.WriteString("  case \"${_cexe##*/}\" in node|nodejs)\n")
		b.WriteString("    _nscript=$(printf '%s' \"$_ccmd\" | awk -F'\\037' '{ for (i=2; i<=NF; i++) { if ($i == \"--\") { if (i+1<=NF) print $(i+1); exit } if ($i == \"-e\" || $i == \"--eval\" || $i == \"-p\" || $i == \"--print\") exit; if ($i ~ /^-/) { if ($i !~ /=/ && ($i == \"-r\" || $i == \"--require\" || $i == \"--import\" || $i == \"--loader\" || $i == \"-C\" || $i == \"--conditions\")) i++; continue } print $i; exit } }')\n")
		b.WriteString("    if [ -n \"$_nscript\" ] && [ -f \"$_nscript\" ]; then\n")
		b.WriteString("      _nreal=$(readlink -f \"$_nscript\" 2>/dev/null || printf '%s' \"$_nscript\")\n")
		b.WriteString("      _pver=$(corral_read_pkg_ver \"$_nreal\")\n")
		b.WriteString("    fi\n")
		b.WriteString("    ;;\n")
		b.WriteString("  esac\n")
		b.WriteString("  printf 'v9\\tcprobe\\t%s\\t%s\\t%s\\t%s\\t%s\\t%s\\t%s\\t%s\\t%s\\n' \"$_ptok\" \"$_ppid_c\" \"$_cppid\" \"$_cstart\" \"$_cexe\" \"$_ccmd\" \"$_sstart\" \"$_corral_hboot\" \"$_pver\"\n")
		b.WriteString("}\n")
		b.WriteString("_corral_wo=\"\"\n")
		b.WriteString("_corral_legacy=\"\"\n")
	}

	// Build space-padded keep token list so 7-day orphan cleanup NEVER deletes any active token's files (P1-9).
	var keepBuf strings.Builder
	keepBuf.WriteByte(' ')
	for _, k := range keeps {
		keepBuf.WriteString(k)
		keepBuf.WriteByte(' ')
	}
	b.WriteString("_corral_keep=" + sshx.QuoteShell(keepBuf.String()) + "\n")

	for _, dir := range dirOrder {
		if dir == "" {
			b.WriteString("_corral_xd=\"$_corral_defxd\"\n")
		} else {
			b.WriteString("_corral_xd=" + sshx.QuoteShell(dir) + "\n")
		}
		b.WriteString("if corral_dir_safe \"$_corral_xd\"; then\n")
		if dtoks := delByDir[dir]; len(dtoks) > 0 {
			b.WriteString("  for _dtok in")
			for _, tok := range dtoks {
				b.WriteByte(' ')
				b.WriteString(tok)
			}
			b.WriteString("; do\n")
			b.WriteString("    rm -f \"$_corral_xd/$_dtok\" \"$_corral_xd/$_dtok.ticket\" \"$_corral_xd/$_dtok.created\" \"$_corral_xd/$_dtok.child\" \"$_corral_xd/$_dtok.cpid\" \"$_corral_xd/$_dtok.launchfail\" \"$_corral_xd/$_dtok.exit\" \"$_corral_xd/$_dtok\".claimed.* \"$_corral_xd/.$_dtok\".*.tmp 2>/dev/null\n")
			b.WriteString("  done\n")
		}
		if rtoks := readByDir[dir]; len(rtoks) > 0 {
			b.WriteString("  for _rtok in")
			for _, tok := range rtoks {
				b.WriteByte(' ')
				b.WriteString(tok)
			}
			b.WriteString("; do\n")
			// Legacy v2 file read (for smooth rolling upgrade from pre-wrapper tokens).
			b.WriteString("    if [ -f \"$_corral_xd/$_rtok\" ]; then\n")
			b.WriteString("      _lv=$(head -n 1 \"$_corral_xd/$_rtok\" 2>/dev/null || true)\n")
			b.WriteString("      [ -n \"$_lv\" ] && _corral_legacy=\"${_corral_legacy}${_lv}\n\"\n")
			b.WriteString("    fi\n")
			b.WriteString("    for _wf in \"$_corral_xd/$_rtok.created\" \"$_corral_xd/$_rtok.child\" \"$_corral_xd/$_rtok.launchfail\" \"$_corral_xd/$_rtok.exit\"; do\n")
			b.WriteString("      if [ -f \"$_wf\" ]; then\n")
			b.WriteString("        _wl=$(head -n 1 \"$_wf\" 2>/dev/null || true)\n")
			b.WriteString("        [ -n \"$_wl\" ] && _corral_wo=\"${_corral_wo}${_wl}\n\"\n")
			b.WriteString("      fi\n")
			b.WriteString("    done\n")
			b.WriteString("    for _cf in \"$_corral_xd/$_rtok\".claimed.*; do\n")
			b.WriteString("      [ -f \"$_cf\" ] || continue\n")
			b.WriteString("      _cb=${_cf##*/}\n")
			b.WriteString("      _cr=${_cb#\"$_rtok.claimed.\"}\n")
			b.WriteString("      _cp=${_cr%%.*}; _cs=${_cr#*.}\n")
			b.WriteString("      _corral_wo=\"${_corral_wo}v9\tclaimed\t${_rtok}\t${_cp}\t${_cs}\n\"\n")
			b.WriteString("    done\n")
			b.WriteString("    if [ -f \"$_corral_xd/$_rtok.cpid\" ]; then\n")
			b.WriteString("      IFS='\t ' read -r _cpid _cstart < \"$_corral_xd/$_rtok.cpid\" 2>/dev/null || true\n")
			b.WriteString("      case \"$_cstart\" in ''|*[!0-9]*) _cstart=0 ;; esac\n")
			b.WriteString("      case \"$_cpid\" in\n")
			b.WriteString("        ''|*[!0-9]*) ;;\n")
			b.WriteString("        *)\n")
			b.WriteString("          _corral_wo=\"${_corral_wo}v9\tcpid\t${_rtok}\t${_cpid}\t${_cstart}\n\"\n")
			b.WriteString("          _cpr=$(_corral_cprobe \"$_rtok\" \"$_cpid\")\n")
			b.WriteString("          [ -n \"$_cpr\" ] && _corral_wo=\"${_corral_wo}${_cpr}\n\"\n")
			b.WriteString("          ;;\n")
			b.WriteString("      esac\n")
			b.WriteString("    fi\n")
			b.WriteString("  done\n")
		}
		if allowOrphanCleanup {
			// 7-day orphan cleanup: ONLY runs when SQLite pending-launch loading succeeded
			// so activeKeepTokens is complete (Review P1-9).
			b.WriteString("  find \"$_corral_xd\" -maxdepth 1 -type f \\( -name 'c[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]' -o -name 'c[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f].*' \\) -mmin +10080 2>/dev/null | while IFS= read -r _of; do\n")
			b.WriteString("    _ob=${_of##*/}\n")
			b.WriteString("    _ot=${_ob%%.*}\n")
			b.WriteString("    case \"$_corral_keep\" in *\" $_ot \"*) continue ;; esac\n")
			b.WriteString("    rm -f \"$_of\" 2>/dev/null || true\n")
			b.WriteString("  done\n")
		}
		b.WriteString("fi\n")
	}
	if len(reads) > 0 {
		b.WriteString("[ -n \"$_corral_wo\" ] && printf 'tmuxwrap=%s\\0' \"$_corral_wo\"\n")
		b.WriteString("[ -n \"$_corral_legacy\" ] && printf 'tmuxexits=%s\\0' \"$_corral_legacy\"\n")
	}
	b.WriteString(":\n")
	return b.String()
}

// parseWrapperBundles parses the newline-delimited `tmuxwrap=` payload into
// per-token bundles.
func parseWrapperBundles(raw string) map[string]*wrapperTokenBundle {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	out := map[string]*wrapperTokenBundle{}
	get := func(tok string) *wrapperTokenBundle {
		b := out[tok]
		if b == nil {
			b = &wrapperTokenBundle{Token: tok}
			out[tok] = b
		}
		return b
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "v9\tcreated\t"):
			if rec, ok := parseWrapperCreatedLine(line); ok {
				cp := rec
				get(rec.Token).Created = &cp
			}
		case strings.HasPrefix(line, "v9\tclaimed\t"):
			if rec, ok := parseWrapperClaimedLine(line); ok {
				cp := rec
				get(rec.Token).Claimed = &cp
			}
		case strings.HasPrefix(line, "v9\tchild\t"):
			if rec, ok := parseWrapperChildMetaLine(line); ok {
				cp := rec
				get(rec.Token).ChildMeta = &cp
			}
		case strings.HasPrefix(line, "v9\tcpid\t"):
			f := strings.Split(line, "\t")
			if len(f) >= 4 && exitedTokenRE.MatchString(f[2]) {
				if pid, err := strconv.ParseInt(f[3], 10, 64); err == nil && pid > 0 {
					b := get(f[2])
					b.ChildPID = pid
					if len(f) >= 5 {
						if cs, err := strconv.ParseInt(strings.TrimSpace(f[4]), 10, 64); err == nil && cs > 0 {
							b.ChildStart = cs
						}
					}
				}
			}
		case strings.HasPrefix(line, "v9\tcprobe\t"):
			if rec, ok := parseWrapperChildProbeLine(line); ok {
				cp := rec
				get(rec.Token).ChildProbe = &cp
			}
		case strings.HasPrefix(line, "v9\tlaunchfail\t"):
			if rec, ok := parseWrapperLaunchFailLine(line); ok {
				cp := rec
				get(rec.Token).LaunchFail = &cp
			}
		case strings.HasPrefix(line, "v9\texit\t"):
			if rec, ok := parseWrapperExitLine(line); ok {
				cp := rec
				get(rec.Token).Exit = &cp
			}
		}
	}
	return out
}

// wrapperSignalHintForExitCode interprets POSIX exit codes > 128 as a possible
// signal name for display (pivot-v2 §2.4), without claiming a guaranteed signal.
func wrapperSignalHintForExitCode(code int) string {
	if code <= 128 || code > 255 {
		return ""
	}
	return signalNameFromNumber(code - 128)
}

// signalNameFromNumber returns the standard POSIX signal name for common
// termination signals (used for 128+N hints).
func signalNameFromNumber(sig int) string {
	switch sig {
	case 1:
		return "SIGHUP"
	case 2:
		return "SIGINT"
	case 3:
		return "SIGQUIT"
	case 4:
		return "SIGILL"
	case 6:
		return "SIGABRT"
	case 7:
		return "SIGBUS"
	case 8:
		return "SIGFPE"
	case 9:
		return "SIGKILL"
	case 11:
		return "SIGSEGV"
	case 13:
		return "SIGPIPE"
	case 14:
		return "SIGALRM"
	case 15:
		return "SIGTERM"
	default:
		return fmt.Sprintf("SIG%d", sig)
	}
}
