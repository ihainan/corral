package web

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/ihainan/corral/internal/sftplite"
)

// piSessionFileRe matches pi coding agent's session log filenames:
// `<ISO timestamp with : and . replaced by ->_<uuid>.jsonl`, e.g.
// `2026-12-01T19-19-20-330Z_01a2330c-1809-71e1-b539-ce05b62175f9.jsonl`.
var piSessionFileRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}-[0-9]{2}-[0-9]{2}(?:-[0-9]{1,9})?Z_([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})\.jsonl$`)

// piLogFileOK reports whether l is a clean pi session filename whose embedded
// UUID matches sid.
func piLogFileOK(l, sid string) bool {
	base := path.Base(l)
	m := piSessionFileRe.FindStringSubmatch(base)
	return m != nil && strings.EqualFold(m[1], sid)
}

// isPiAgent reports whether a herdr/pane agent name identifies pi.
func isPiAgent(name string) bool {
	s := strings.ToLower(strings.TrimSpace(name))
	return s == "pi" || strings.HasPrefix(s, "pi-") || strings.HasPrefix(s, "pi_")
}

// piPathUnder reports whether child is strictly beneath parent (both cleaned
// absolute paths with trailing slashes removed except "/").
func piPathUnder(child, parent string) bool {
	if child == "" || parent == "" || !strings.HasPrefix(child, "/") || !strings.HasPrefix(parent, "/") {
		return false
	}
	if parent == "/" {
		return child != "/" && strings.HasPrefix(child, "/")
	}
	return strings.HasPrefix(child, parent+"/")
}

// sftpEvalSymlinks resolves the canonical real path of p on the remote host
// over SFTP, returning both the resolved path and the leaf FileInfo.
//
// It calls SFTP RealPath first (which resolves symlinks in one hop on OpenSSH)
// and then walks path components with Lstat/ReadLink so servers whose RealPath
// only cleans paths (such as pkg/sftp) still resolve symlinks faithfully.
func sftpEvalSymlinks(c *sftplite.Client, p string) (string, os.FileInfo, error) {
	if p == "" || !strings.HasPrefix(p, "/") || strings.ContainsRune(p, '\x00') {
		return "", nil, fmt.Errorf("unsafe pi session path: %w", fs.ErrPermission)
	}
	rp, err := c.RealPath(p)
	if err != nil {
		return "", nil, err
	}
	if !strings.HasPrefix(rp, "/") || strings.ContainsRune(rp, '\x00') {
		return "", nil, fmt.Errorf("invalid resolved pi path: %w", fs.ErrPermission)
	}
	cur := path.Clean(rp)
	const maxLinks = 40
	hops := 0
	for {
		segs := strings.Split(strings.TrimPrefix(cur, "/"), "/")
		built := ""
		restarted := false
		var lastFI os.FileInfo
		for i, seg := range segs {
			if seg == "" {
				continue
			}
			next := built + "/" + seg
			fi, err := c.Lstat(next)
			if err != nil {
				return "", nil, err
			}
			if fi.Mode()&fs.ModeSymlink != 0 {
				hops++
				if hops > maxLinks {
					return "", nil, fmt.Errorf("too many symlinks resolving pi path: %w", fs.ErrPermission)
				}
				target, err := c.ReadLink(next)
				if err != nil {
					return "", nil, err
				}
				if target == "" || strings.ContainsRune(target, '\x00') {
					return "", nil, fmt.Errorf("invalid symlink target: %w", fs.ErrPermission)
				}
				var joined string
				if strings.HasPrefix(target, "/") {
					joined = target
				} else if built == "" {
					joined = "/" + target
				} else {
					joined = built + "/" + target
				}
				if i+1 < len(segs) {
					joined += "/" + strings.Join(segs[i+1:], "/")
				}
				cur = path.Clean(joined)
				restarted = true
				break
			}
			built = next
			lastFI = fi
		}
		if !restarted {
			if built == "" {
				fi, err := c.Lstat("/")
				if err != nil {
					return "", nil, err
				}
				return "/", fi, nil
			}
			return built, lastFI, nil
		}
	}
}

// piVerifyRealPath verifies before every pi SFTP read that p still resolves to
// the same real path recorded at locate/first-read time and is a regular
// non-symlink file. It never inspects $HOME or any path component above the
// session directory.
func piVerifyRealPath(c *sftplite.Client, st *convoState, p string) (os.FileInfo, error) {
	if p == "" || !strings.HasPrefix(p, "/") || strings.ContainsRune(p, '\x00') || path.Clean(p) != p {
		return nil, fmt.Errorf("unsafe pi session path: %w", fs.ErrPermission)
	}
	lfi, err := c.Lstat(p)
	if err != nil {
		return nil, err
	}
	if lfi.Mode()&fs.ModeSymlink != 0 || !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("pi session file %q is a symlink or not a regular file: %w", p, fs.ErrPermission)
	}
	curReal, fi, err := sftpEvalSymlinks(c, p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("pi session target %q is not a regular file: %w", curReal, fs.ErrPermission)
	}
	if st.piRealLog == "" {
		dirReal, dirFI, err := sftpEvalSymlinks(c, path.Dir(p))
		if err != nil {
			return nil, err
		}
		if !dirFI.IsDir() || !piPathUnder(curReal, dirReal) {
			return nil, fmt.Errorf("pi session file %q resolves outside its session directory %q: %w", curReal, dirReal, fs.ErrPermission)
		}
		st.piRealLog = curReal
		return fi, nil
	}
	if curReal != st.piRealLog {
		return nil, fmt.Errorf("pi session real path changed (%q != %q): %w", curReal, st.piRealLog, fs.ErrPermission)
	}
	return fi, nil
}

// piFdsSh holds the POSIX shell helpers used by convoLocateWith to recognize
// pi processes and safely locate their session files.
//
// Process identification: /proc/PID/comm == "pi" AND basename(/proc/PID/exe)
// (after stripping " (deleted)") is "node", "bun", or "pi".
//
// Session directory resolution priority:
//  1. PI_CODING_AGENT_SESSION_DIR env (flat, filtered by header cwd)
//  2. <agentDir>/settings.json "sessionDir" key (flat, filtered by header cwd)
//  3. <agentDir>/sessions/--<encoded-cwd>-- (per-project subdir)
//
// where <agentDir> is PI_CODING_AGENT_DIR env or ~/.pi/agent.
// CLI --session-dir cannot be observed because pi rewrites /proc/PID/cmdline
// to "pi".
//
// Path security: resolve real paths of $HOME, the session directory, and the
// session file (via readlink -f / realpath); require the real session directory
// under the real $HOME, the real session file strictly under the real session
// directory, non-symlink regular file owned by the user, and filename matching
// <timestamp>_<uuid>.jsonl. Emit the resolved real file path so subsequent SFTP
// reads pin and re-verify it.
const piFdsSh = `
pi_exe_ok() {
  _pe=$(readlink "$1/exe" 2>/dev/null) || return 1
  _pe=${_pe% (deleted)}
  case ${_pe##*/} in node|bun|pi) return 0;; esac
  return 1
}
pi_realpath() { # path -> preal
  preal=$(readlink -f "$1" 2>/dev/null) || preal=$(realpath "$1" 2>/dev/null) || return 1
  [ -n "$preal" ] || return 1
  while [ "$preal" != / ] && [ "${preal%/}" != "$preal" ]; do preal=${preal%/}; done
}
pi_under_dir() { # child parent
  [ -n "$1" ] && [ -n "$2" ] || return 1
  if [ "$2" = / ]; then
    case $1 in /*) [ "$1" != / ];; *) return 1;; esac
  else
    case $1 in "$2"/*) return 0;; *) return 1;; esac
  fi
}
pi_norm_path() { # raw cwd home -> pnorm
  pnorm=
  _pr=$1 _pc=$2 _ph=$3
  case $_pr in ''|*"$nl"*|*'	'*|*` + "\x01" + `*|*` + "\x1f" + `*) return 1;; esac
  case $_pr in
  '~') _pr=$_ph;;
  '~/'*) _pr="$_ph/${_pr#\~/}";;
  /*) ;;
  *)
    case $_pc in
    /*) _pr="$_pc/$_pr";;
    *) return 1;;
    esac ;;
  esac
  while :; do
    case $_pr in
    *//*) _pr=$(printf '%s' "$_pr" | sed 's|//*|/|g'); break;;
    *) break;;
    esac
  done
  while [ "$_pr" != / ] && [ "${_pr%/}" != "$_pr" ]; do _pr=${_pr%/}; done
  case "/$_pr/" in */../*|*/./*) return 1;; esac
  pnorm=$_pr
  return 0
}
pi_proj_dir() { # cwd -> pdir
  _pc=$1
  while [ "$_pc" != / ] && [ "${_pc%/}" != "$_pc" ]; do _pc=${_pc%/}; done
  case $_pc in /*|\\*) _pc=${_pc#?};; esac
  _pc=$(printf '%s' "$_pc" | sed 's|[/\:]|-|g')
  pdir="--${_pc}--"
}
pi_file_sid() { # path -> pisid
  pisid=
  _pb=${1##*/}
  case $_pb in
  *[!A-Za-z0-9._-]*) return 1;;
  [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]-[0-9][0-9]-[0-9][0-9]*Z_????????-????-????-????-????????????.jsonl)
    _pts=${_pb%%_*}
    _pid=${_pb#*_}; _pid=${_pid%.jsonl}
    _pfrac=${_pts#????-??-??T??-??-??}
    case $_pfrac in
    Z) ;;
    -[0-9]Z|-[0-9][0-9]Z|-[0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z|-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]Z) ;;
    *) return 1;;
    esac
    case $_pid in
    *[!0123456789abcdefABCDEF-]*) return 1;;
    ????????-????-????-????-????????????)
      _p1=${_pid%%-*}; _pr=${_pid#*-}
      _p2=${_pr%%-*}; _pr=${_pr#*-}
      _p3=${_pr%%-*}; _pr=${_pr#*-}
      _p4=${_pr%%-*}; _p5=${_pr#*-}
      case "$_p1/$_p2/$_p3/$_p4/$_p5" in
      *-*) return 1;;
      ????????/????/????/????/????????????) pisid=$_pid; return 0;;
      esac ;;
    esac ;;
  esac
  return 1
}
pi_json_escape() { # raw -> pje
  pje=$(printf '%s\n' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g')
}
pi_header_cwd_ok() { # file escaped_cwd
  [ -n "$2" ] || return 1
  c=$(head -n 1 "$1" 2>/dev/null | head -c 8192 | tr -d '\r\n')
  json_str type; [ "$v" = session ] || return 1
  json_after cwd; [ -n "$r" ] || return 1
  case $r in '"'*) r=${r#\"};; *) return 1;; esac
  _prest=${r#"$2"}
  [ "$_prest" != "$r" ] || return 1
  if [ "$2" != / ]; then
    while [ "${_prest#/}" != "$_prest" ]; do _prest=${_prest#/}; done
  fi
  case $_prest in '"'*) return 0;; *) return 1;; esac
}
pi_settings_session_dir() { # agentDir cwd home -> psdir
  psdir=
  pi_realpath "$3" || return 1; _prh=$preal
  [ -d "$1" ] && [ -O "$1" ] || return 1
  pi_realpath "$1" || return 1; _pra=$preal
  pi_under_dir "$_pra" "$_prh" || return 1
  _psf="$1/settings.json"
  [ ! -L "$_psf" ] && [ -f "$_psf" ] && [ -O "$_psf" ] || return 1
  pi_realpath "$_psf" || return 1
  pi_under_dir "$preal" "$_pra" || return 1
  c=$(head -c 65536 "$preal" 2>/dev/null | tr '\r\n\t' '   ')
  json_str sessionDir
  [ -n "$v" ] || return 1
  case $v in *\\*) return 1;; esac
  pi_norm_path "$v" "$2" "$3" || return 1
  psdir=$pnorm
}
pi_resolve_dir() { # procdir cwd -> psessdir pflat
  psessdir= pflat=0
  _penv=$(tr '\0\n' '\n\001' <"$1/environ" 2>/dev/null | grep -E '^(PI_CODING_AGENT_SESSION_DIR|PI_CODING_AGENT_DIR)=' | head -c 4096)
  _psenv= _paenv=
  while IFS= read -r _pl; do
    case $_pl in
    PI_CODING_AGENT_SESSION_DIR=*) [ -z "$_psenv" ] && _psenv=${_pl#PI_CODING_AGENT_SESSION_DIR=};;
    PI_CODING_AGENT_DIR=*) [ -z "$_paenv" ] && _paenv=${_pl#PI_CODING_AGENT_DIR=};;
    esac
  done <<CORRAL_PI_ENV
$_penv
CORRAL_PI_ENV
  _phome=$HOME
  while [ "$_phome" != / ] && [ "${_phome%/}" != "$_phome" ]; do _phome=${_phome%/}; done
  if [ -n "$_psenv" ]; then
    if pi_norm_path "$_psenv" "$2" "$_phome"; then
      psessdir=$pnorm pflat=1
    fi
    return 0
  fi
  _padir="$_phome/.pi/agent"
  if [ -n "$_paenv" ]; then
    if pi_norm_path "$_paenv" "$2" "$_phome"; then
      _padir=$pnorm
    else
      return 0
    fi
  fi
  if pi_settings_session_dir "$_padir" "$2" "$_phome"; then
    psessdir=$psdir pflat=1
    return 0
  fi
  [ -n "$2" ] || return 0
  pi_proj_dir "$2"
  psessdir="$_padir/sessions/$pdir" pflat=0
}
pi_newest_file() { # sessDir flat cwd home -> pbestf pbestsid pbestms
  pbestf= pbestsid= pbestms=
  [ -d "$1" ] && [ -O "$1" ] || return 0
  pi_realpath "$4" || return 0; _prhome=$preal
  pi_realpath "$1" || return 0; _prdir=$preal
  pi_under_dir "$_prdir" "$_prhome" || return 0
  _pbests=0 _pbestm=0 _pbestb=
  _pncwd=$3
  while [ "$_pncwd" != / ] && [ "${_pncwd%/}" != "$_pncwd" ]; do _pncwd=${_pncwd%/}; done
  [ -n "$_pncwd" ] || return 0
  pi_json_escape "$_pncwd"; _pjcwd=$pje
  for _pf in "$1"/*.jsonl; do
    [ ! -L "$_pf" ] && [ -f "$_pf" ] && [ -O "$_pf" ] || continue
    pi_file_sid "$_pf" || continue
    pi_realpath "$_pf" || continue; _prf=$preal
    pi_under_dir "$_prf" "$_prdir" || continue
    pi_header_cwd_ok "$_prf" "$_pjcwd" || continue
    _pstat=$(stat -c '%Y %y' "$_prf" 2>/dev/null) || continue
    _psec=${_pstat%% *}
    case $_psec in ''|*[!0-9]*) continue;; esac
    _pms=000
    case $_pstat in *.*)
      _pfr=${_pstat#*.}; _pfr=${_pfr%%[!0-9]*}000
      _prst=${_pfr#???}
      _pms=${_pfr%"$_prst"}
    ;; esac
    _pms1="1$_pms"
    _pbname=${_pf##*/}
    _ptake=0
    if [ -z "$pbestf" ] || [ "$_psec" -gt "$_pbests" ]; then
      _ptake=1
    elif [ "$_psec" -eq "$_pbests" ] && [ "$_pms1" -gt "$_pbestm" ]; then
      _ptake=1
    elif [ "$_psec" -eq "$_pbests" ] && [ "$_pms1" -eq "$_pbestm" ]; then
      if [ "$(printf '%s\n%s\n' "$_pbname" "$_pbestb" | LC_ALL=C sort | tail -n 1)" = "$_pbname" ]; then
        _ptake=1
      fi
    fi
    if [ "$_ptake" = 1 ]; then
      pbestf=$_prf pbestsid=$pisid _pbests=$_psec _pbestm=$_pms1 pbestms="${_psec}${_pms}" _pbestb=$_pbname
    fi
  done
}
`

// piLocateSh is the locating script's part for pi: resolves each pi process's
// session directory, detects when multiple pi processes share the same session
// directory (emitting via=ambiguous), and otherwise picks the newest valid
// session file (emitting via=mtime:<ms> so Go compares against proc start).
const piLocateSh = `
if [ -n "$pis" ]; then
  _us=$(printf '\037')
  _pi_rows=
  for d in $pis; do
    pid=${d#/proc/}
    stat_of "$pid" || continue
    link_of "$d/cwd" 1024; _pcwd=$l
    case $_pcwd in *"$_us"*) _pcwd=;; esac
    _pncwd=$_pcwd
    while [ "$_pncwd" != / ] && [ "${_pncwd%/}" != "$_pncwd" ]; do _pncwd=${_pncwd%/}; done
    pi_resolve_dir "$d" "$_pncwd"
    _pbucket=
    if [ -n "$psessdir" ]; then
      if [ "$pflat" = 1 ]; then
        _pbucket="${psessdir}|${_pncwd}"
      else
        _pbucket="$psessdir"
      fi
    fi
    _pi_rows="${_pi_rows}${pid}${_us}${st}${_us}${fg}${_us}${_pncwd}${_us}${psessdir}${_us}${pflat}${_us}${_pbucket}${_us}x${nl}"
  done
  _phome=$HOME
  while [ "$_phome" != / ] && [ "${_phome%/}" != "$_phome" ]; do _phome=${_phome%/}; done
  while IFS="$_us" read -r _ppid _pst _pfg _pcwd _pdir _pflat _pbucket _px; do
    [ -n "$_ppid" ] || continue
    _pcnt=0
    if [ -n "$_pbucket" ]; then
      while IFS="$_us" read -r _qpid _qst _qfg _qcwd _qdir _qflat _qbucket _qx; do
        [ "$_qbucket" = "$_pbucket" ] && _pcnt=$((_pcnt + 1))
      done <<CORRAL_PI_CNT
$_pi_rows
CORRAL_PI_CNT
    fi
    if [ "$_pcnt" -gt 1 ]; then
      rec "$_ppid" "$_pst" "$_pfg" "$_pst" 00000000-0000-0000-0000-000000000000 "" pi ambiguous
    else
      pbestf= pbestsid= pbestms=
      [ -n "$_pdir" ] && pi_newest_file "$_pdir" "$_pflat" "$_pcwd" "$_phome"
      if [ -n "$pbestf" ] && [ -n "$pbestsid" ]; then
        rec "$_ppid" "$_pst" "$_pfg" "$_pst" "$pbestsid" "$pbestf" pi "mtime:$pbestms"
      else
        rec "$_ppid" "$_pst" "$_pfg" "$_pst" 00000000-0000-0000-0000-000000000000 "" pi
      fi
    fi
  done <<CORRAL_PI_ROWS
$_pi_rows
CORRAL_PI_ROWS
fi
`
