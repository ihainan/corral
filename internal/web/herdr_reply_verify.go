package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

const (
	claudeInstanceExpandedTailBytes = 4 << 20
	claudeInstanceMaxTailBytes      = 8 << 20
)

var (
	// claudeNotFoundRetryDelay is the brief pause before re-reading a Claude
	// session log when VerifyClaudePromptAgainstLog returns InstanceNotFound
	// (the pending tool_use line may not have been flushed to disk yet).
	// Protected by notifyTimingMu for deterministic fast tests.
	claudeNotFoundRetryDelay = 150 * time.Millisecond

	// herdrReplyProbeHook overrides the remote combined locate+tail probe in
	// unit tests. Nil in production. Protected by notifyTimingMu.
	herdrReplyProbeHook func(ctx context.Context, sess *term.Session, socket, pane, herdrSID string, tailBytes int) (herdrClaudeProbeResult, bool)

	// errClaudeFinalVerifyFailed is returned from PressMenuEnterFor /
	// PressMenuDigitFor readScreen callbacks when the final pre-send instance
	// or process check fails.
	errClaudeFinalVerifyFailed = errors.New("claude final instance verification failed")
)

func getClaudeNotFoundRetryDelay() time.Duration {
	notifyTimingMu.RLock()
	d := claudeNotFoundRetryDelay
	notifyTimingMu.RUnlock()
	return d
}

// herdrClaudeProbeResult is the parsed output of a single combined remote
// lightweight foreground Claude locate + current log tail + herdr-SID mtime
// check for replyToPaneWithCheck.
type herdrClaudeProbeResult struct {
	probed            bool
	noProc            bool
	noProcSID         string
	noProcLog         string
	scanAt            time.Time
	bootID            string
	btime             int64
	hz                int64
	fgClaude          *convoProc
	fgClaudeNoSess    *convoProc
	fgClaudeCount     int
	paneClaudeCount   int
	totalClaudeCount  int
	claudeUnreadable  bool
	otherFGAgent      string
	otherOwnsHerdrSID bool
	herdrLogMtimeRaw  string
	herdrLogOK        bool
	logSize           int64
	logBytes          []byte
	logOK             bool
}

type herdrReplyRefusal struct {
	status      int
	code        string
	detail      string
	msgEn       string
	msgZh       string
	refusalAs   string
	logExpected *ReplyRefusalLogExpected
}

type verifiedClaudeReply struct {
	required      bool
	verified      bool
	nonToolMenu   bool
	noProc        bool
	instID        string
	ambiguous     bool
	candidates    []string
	relSubagentID string
	logPath       string
	tailBytes     int
	pid           int64
	start         int64
	sid           string
	bootID        string
	termID        string
	sem           *convo.PromptSemantic
	logExpected   *ReplyRefusalLogExpected
	toolName      string
	toolInput     json.RawMessage
}

// herdrReplyClaudeProbeCommand builds a single POSIX shell command that
// atomically:
//  1. Reads host boot_id, btime, and CLK_TCK.
//  2. Inspects live Claude Code processes (and foreground non-Claude agents) in
//     (socket, pane), matching each Claude process's sessions/<pid>.json by
//     procStart and verifying herdr ancestry.
//  3. Picks the primary foreground Claude process in that pane, checks whether
//     herdrSID belongs to another live Claude process, and if herdrSID differs
//     from the located SID stats <same-project>/<herdrSID>.jsonl for proof 8(a).
//  4. Reads the tail (tailBytes) and total size of the located foreground
//     Claude log in the SAME remote invocation (zero extra SSH round trips).
func herdrReplyClaudeProbeCommand(socket, pane, herdrSID string, tailBytes int) string {
	if tailBytes <= 0 {
		tailBytes = claudeInstanceTailBytes
	}
	// herdr's session id names a log file next to the picked one: only a
	// UUID may, never a path.
	if herdrSID = strings.ToLower(strings.TrimSpace(herdrSID)); !convoUUID.MatchString(herdrSID) {
		herdrSID = ""
	}
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
sock=$1 pane=$2 hsid=$3 tbytes=$4
case $hsid in *[!0-9a-f-]*) hsid=;; ????????-????-????-????-????????????) ;; *) hsid=;; esac
[ "$hsid" != "00000000-0000-0000-0000-000000000000" ] || hsid=
case $tbytes in ''|*[!0-9]*) tbytes=524288;; esac
nl=$(printf '\nx'); nl=${nl%x}
printf 'CORRAL_REPLY_PROBE=1\0'
if [ ! -r /proc/self/stat ]; then
  printf 'noproc=1\0'
  if [ -n "$hsid" ]; then
    _np_log= _np_n=0
    _np_scan() {
      _d=${1%/}
      [ -n "$_d" ] && [ -d "$_d/projects" ] && [ ! -L "$_d/projects" ] || return 0
      for l in "$_d"/projects/*/"$hsid".jsonl; do
        case $l in *"$nl"*) continue;; esac
        [ -f "$l" ] && [ ! -L "$l" ] && [ ! -L "${l%/*}" ] || continue
        _np_n=$((_np_n + 1))
        if [ "$_np_n" -eq 1 ]; then _np_log=$l; else _np_log=; fi
      done
    }
    _np_scan "$HOME/.claude"
    if [ -n "${CLAUDE_CONFIG_DIR:-}" ] && [ "${CLAUDE_CONFIG_DIR%/}" != "$HOME/.claude" ]; then
      _np_scan "$CLAUDE_CONFIG_DIR"
    fi
    if [ "$_np_n" -eq 1 ] && [ -n "$_np_log" ] && [ -f "$_np_log" ] && [ ! -L "$_np_log" ] && [ ! -L "${_np_log%/*}" ]; then
      _lsize=$(wc -c <"$_np_log" 2>/dev/null)
      _lsize=$(printf '%s' "$_lsize" | tr -dc '0-9')
      printf 'noproc_sid=%s\0noproc_log=%s\0logsize=%s\0' "$hsid" "$_np_log" "$_lsize"
      printf 'logdata='
      tail -c "$tbytes" "$_np_log" 2>/dev/null
    fi
  fi
  exit 0
fi
_bid=
{ IFS= read -r _bid </proc/sys/kernel/random/boot_id; } 2>/dev/null || _bid=
[ -n "$_bid" ] && printf 'bootid=%s\0' "$_bid"
btime=$(sed -n 's/^btime \([0-9]*\)$/\1/p' /proc/stat 2>/dev/null)
hz=$(getconf CLK_TCK 2>/dev/null)
case $hz in ''|*[!0-9]*|0) hz=;; esac
printf 'btime=%s\0hz=%s\0' "$btime" "$hz"
read_all() {
  x= y=
  { while IFS= read -r y; do x=$x$y$2; done; x=$x$y; } <"$1" 2>/dev/null
}
stat_of() {
  read_all "/proc/$1/stat" ' '; stat=$x
  set -f; set -- ${stat##*) }; set +f
  st=${20-}; pgrp=${3-}; tpgid=${6-}
  [ "${stat##*) }" != "$stat" ] || st=
  fg=0; [ -n "$pgrp" ] && [ "$pgrp" = "$tpgid" ] && fg=1
  case $st in ''|*[!0-9]*) return 1;; esac
}
ppid_of() {
  pp=; read_all "/proc/$1/stat" ' '; s=$x
  case $s in *') '*) ;; *) return 0;; esac
  set -f; set -- ${s##*) }; set +f
  pp=${2-}
}
json_after() {
  v=; r=${c#*\"$1\"}
  [ "$r" != "$c" ] || return 0
  while :; do case $r in ' '*) r=${r# };; *) break;; esac; done
  case $r in :*) r=${r#:};; *) return 0;; esac
  while :; do case $r in ' '*) r=${r# };; *) break;; esac; done
}
json_str() {
  json_after "$1"; [ -n "$r" ] || return 0
  case $r in '"'*) r=${r#\"}; case $r in *'"'*) v=${r%%\"*};; esac;; esac
}
json_num() {
  json_after "$1"; [ -n "$r" ] || return 0
  while :; do case $r in '"'*) r=${r#\"};; *) break;; esac; done
  v=${r%%[!0-9]*}
}
` + claudeConfigDirSh + `
_seen_claude=" "
_live_claudes=" "
_total_claude=0
_unreadable_claude=0
_other_owns=0
_fg_pids=" "
_pick_pid= _pick_start= _pick_sid= _pick_log= _pick_cfg=
_note_live_claude() {
  case $_live_claudes in *" $1 "*) ;; *) _live_claudes="$_live_claudes$1 "; _total_claude=$((_total_claude + 1));; esac
}
_check_claude() {
  _cpid=$1 _cf=$2 _ccfg=$3
  case $_seen_claude in *" $_cpid "*) return 0;; esac
  _seen_claude="$_seen_claude$_cpid "
  [ -f "$_cf" ] || return 0
  stat_of "$_cpid" || return 0
  c=$(head -c 65536 "$_cf" 2>/dev/null | tr -d '\n')
  json_str sessionId; sid=$v
  json_num procStart; ps=$v
  case $ps in ''|*[!0-9]*) return 0;; esac
  [ "$ps" = "$st" ] || return 0
  if [ ! -r "/proc/$_cpid/environ" ]; then
    _unreadable_claude=1
    _note_live_claude "$_cpid"
    return 0
  fi
  case $sid in *[!0-9a-fA-F-]*) return 0;; ????????-????-????-????-????????????) ;; *) return 0;; esac
  sid=$(printf '%s' "$sid" | tr 'A-F' 'a-f')
  [ "$sid" != "00000000-0000-0000-0000-000000000000" ] || return 0
  json_str entrypoint
  _env=$(tr '\0\n' '\n\001' <"/proc/$_cpid/environ" 2>/dev/null)
  if [ "$v" = sdk-cli ] && printf '%s\n' "$_env" | grep -qx 'CORRAL_SIDE_COPY=1'; then
    return 0
  fi
  _note_live_claude "$_cpid"
  _hp=$(printf '%s\n' "$_env" | sed -n 's/^HERDR_PANE_ID=//p' | head -n 1)
  _hs=$(printf '%s\n' "$_env" | sed -n 's/^HERDR_SOCKET_PATH=//p' | head -n 1)
  if [ "$_hp" != "$pane" ] || [ "$_hs" != "$sock" ]; then
    if [ -n "$hsid" ] && [ "$sid" = "$hsid" ]; then
      _other_owns=1
    fi
    return 0
  fi
  anc= a=$_cpid i=0 _has_herdr=0
  while [ "$i" -lt 40 ]; do
    ppid_of "$a"; a=$pp
    case $a in ''|0|1) break;; esac
    read_all "/proc/$a/comm" ''; cm=$x
    case $cm in *[!A-Za-z0-9._+-]*) cm=$(printf '%s' "$cm" | head -c 32 | tr -c 'A-Za-z0-9._+-' _);; esac
    [ "$cm" = herdr ] && _has_herdr=1
    anc="$anc$a:$cm,"
    i=$((i + 1))
  done
  if [ "$_has_herdr" != 1 ]; then
    if [ -n "$hsid" ] && [ "$sid" = "$hsid" ]; then
      _other_owns=1
    fi
    return 0
  fi
  log= _ln=0
  if [ ! -L "$_ccfg/projects" ]; then
    for l in "$_ccfg"/projects/*/"$sid".jsonl; do
      case $l in *"$nl"*) continue;; esac
      [ -f "$l" ] && [ ! -L "$l" ] && [ ! -L "${l%/*}" ] || continue
      _ln=$((_ln + 1))
      if [ "$_ln" -eq 1 ]; then log=$l; else log=; fi
    done
  fi
  if [ "$_ln" -gt 1 ]; then
    _creal=$(cd -- "$_ccfg" 2>/dev/null && pwd -P)
    _fdm=0
    for _fd in "/proc/$_cpid"/fd/*; do
      _fdt=$(readlink "$_fd" 2>/dev/null) || continue
      case $_fdt in
      *"$nl"*) continue;;
      "$_ccfg"/projects/*/"$sid".jsonl) ;;
      *)
        if [ -n "$_creal" ]; then
          case $_fdt in
          "$_creal"/projects/*/"$sid".jsonl) ;;
          *) continue;;
          esac
        else
          continue
        fi ;;
      esac
      [ -f "$_fdt" ] && [ ! -L "$_fdt" ] && [ ! -L "${_fdt%/*}" ] || continue
      if [ "$_fdm" -eq 0 ]; then
        log=$_fdt _fdm=1
      elif [ "$log" != "$_fdt" ]; then
        log= _fdm=2
        break
      fi
    done
  fi
  printf 'proc\npid=%s\nstart=%s\nfg=%s\nprocstart=%s\nsid=%s\nlog=%s\nanc=%s\nagent=claude\nHERDR_PANE_ID=%s\nHERDR_SOCKET_PATH=%s\0' "$_cpid" "$st" "$fg" "$ps" "$sid" "$log" "$anc" "$_hp" "$_hs"
  if [ "$fg" = 1 ]; then
    _fg_pids="$_fg_pids$_cpid "
    _under_pick=0
    if [ -n "$_pick_pid" ]; then
      case ",$anc" in *,"$_pick_pid":*) _under_pick=1;; esac
    fi
    if [ "$_under_pick" = 0 ] && { [ -z "$_pick_pid" ] || [ "$st" -gt "$_pick_start" ]; }; then
      _pick_pid=$_cpid _pick_start=$st _pick_sid=$sid _pick_log=$log _pick_cfg=$_ccfg
    fi
  fi
}
for f in "$HOME"/.claude/sessions/*.json; do
  [ -f "$f" ] || continue
  pid=${f##*/}; pid=${pid%.json}
  case $pid in ''|*[!0-9]*) continue;; esac
  [ -O "/proc/$pid" ] || continue
  if [ -r "/proc/$pid/environ" ]; then
    claude_cfg_dir "/proc/$pid"
    if [ -f "$clcfg/sessions/$pid.json" ]; then
      _check_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg"
    else
      _check_claude "$pid" "$f" "$HOME/.claude"
    fi
  else
    _check_claude "$pid" "$f" "$HOME/.claude"
  fi
done
if [ -n "${CLAUDE_CONFIG_DIR:-}" ] && [ -d "$CLAUDE_CONFIG_DIR/sessions" ]; then
  for f in "$CLAUDE_CONFIG_DIR"/sessions/*.json; do
    [ -f "$f" ] || continue
    pid=${f##*/}; pid=${pid%.json}
    case $pid in ''|*[!0-9]*) continue;; esac
    [ -O "/proc/$pid" ] || continue
    if [ -r "/proc/$pid/environ" ]; then
      claude_cfg_dir "/proc/$pid"
      [ -f "$clcfg/sessions/$pid.json" ] && _check_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg"
    else
      _check_claude "$pid" "$f" "$CLAUDE_CONFIG_DIR"
    fi
  done
fi
_other_fg=
_seen_fg_nosess=" "
_check_claude_fg_nosess() {
  _npid=$1 _ncomm=$2
  case $_fg_pids in *" $_npid "*) return 0;; esac
  case $_seen_fg_nosess in *" $_npid "*) return 0;; esac
  _seen_fg_nosess="$_seen_fg_nosess$_npid "
  if [ ! -r "/proc/$_npid/environ" ]; then
    _unreadable_claude=1
    _note_live_claude "$_npid"
    return 0
  fi
  _nenv=$(tr '\0\n' '\n\001' <"/proc/$_npid/environ" 2>/dev/null)
  if printf '%s\n' "$_nenv" | grep -qx 'CORRAL_SIDE_COPY=1'; then
    return 0
  fi
  _note_live_claude "$_npid"
  stat_of "$_npid" || return 0
  [ "$fg" = 1 ] || return 0
  _nhp=$(printf '%s\n' "$_nenv" | sed -n 's/^HERDR_PANE_ID=//p' | head -n 1)
  _nhs=$(printf '%s\n' "$_nenv" | sed -n 's/^HERDR_SOCKET_PATH=//p' | head -n 1)
  [ "$_nhp" = "$pane" ] && [ "$_nhs" = "$sock" ] || return 0
  _nanc= _na=$_npid _ni=0 _nhas_herdr=0
  while [ "$_ni" -lt 40 ]; do
    ppid_of "$_na"; _na=$pp
    case $_na in ''|0|1) break;; esac
    read_all "/proc/$_na/comm" ''; _ncm=$x
    case $_ncm in *[!A-Za-z0-9._+-]*) _ncm=$(printf '%s' "$_ncm" | head -c 32 | tr -c 'A-Za-z0-9._+-' _);; esac
    [ "$_ncm" = herdr ] && _nhas_herdr=1
    _nanc="$_nanc$_na:$_ncm,"
    _ni=$((_ni + 1))
  done
  [ "$_nhas_herdr" = 1 ] || return 0
  _nexe=$(readlink "/proc/$_npid/exe" 2>/dev/null | tr '\n\r' '  ')
  [ -n "$_nexe" ] || return 0
  _nargv=$(head -c 4096 "/proc/$_npid/cmdline" 2>/dev/null | tr '\0\n\r' '\001  ')
  printf 'fgclaude\npid=%s\nstart=%s\ncomm=%s\nexe=%s\nargv=%s\nanc=%s\nHERDR_PANE_ID=%s\nHERDR_SOCKET_PATH=%s\0' "$_npid" "$st" "$_ncomm" "$_nexe" "$_nargv" "$_nanc" "$_nhp" "$_nhs"
}
for d in /proc/[0-9]*; do
  [ -O "$d" ] || continue
  pid=${d#/proc/}
  read_all "$d/comm" "$nl"
  while :; do case $x in *"$nl") x=${x%"$nl"};; *) break;; esac; done
  _comm=$x
  case $_comm in
  claude)
    case $_fg_pids in *" $pid "*) continue;; esac
    if [ ! -r "$d/environ" ]; then _unreadable_claude=1; _note_live_claude "$pid"; continue; fi
    case $_seen_claude in *" $pid "*) ;; *)
      claude_cfg_dir "$d"
      if [ -f "$clcfg/sessions/$pid.json" ]; then
        _check_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg"
      fi ;;
    esac
    _check_claude_fg_nosess "$pid" "$_comm" ;;
  node|bun)
    case $_fg_pids in *" $pid "*) continue;; esac
    grep -q 'claude' "$d/cmdline" 2>/dev/null || continue
    if [ ! -r "$d/environ" ]; then _unreadable_claude=1; _note_live_claude "$pid"; continue; fi
    case $_seen_claude in *" $pid "*) ;; *)
      claude_cfg_dir "$d"
      if [ -f "$clcfg/sessions/$pid.json" ]; then
        _check_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg"
      fi ;;
    esac
    _check_claude_fg_nosess "$pid" "$_comm" ;;
  [0-9]*.[0-9]*)
    case $_fg_pids in *" $pid "*) continue;; esac
    case $(readlink "$d/exe" 2>/dev/null) in */claude/*) ;; *) continue;; esac
    if [ ! -r "$d/environ" ]; then _unreadable_claude=1; _note_live_claude "$pid"; continue; fi
    case $_seen_claude in *" $pid "*) ;; *)
      claude_cfg_dir "$d"
      if [ -f "$clcfg/sessions/$pid.json" ]; then
        _check_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg"
      fi ;;
    esac
    _check_claude_fg_nosess "$pid" "$_comm" ;;
  codex|agy|devin|opencode|pi)
    [ -z "$_other_fg" ] || continue
    stat_of "$pid" || continue
    [ "$fg" = 1 ] || continue
    [ -r "$d/environ" ] || continue
    _env=$(tr '\0\n' '\n\001' <"$d/environ" 2>/dev/null)
    _hp=$(printf '%s\n' "$_env" | sed -n 's/^HERDR_PANE_ID=//p' | head -n 1)
    _hs=$(printf '%s\n' "$_env" | sed -n 's/^HERDR_SOCKET_PATH=//p' | head -n 1)
    [ "$_hp" = "$pane" ] && [ "$_hs" = "$sock" ] || continue
    a=$pid i=0 _has_herdr=0
    while [ "$i" -lt 40 ]; do
      ppid_of "$a"; a=$pp
      case $a in ''|0|1) break;; esac
      read_all "/proc/$a/comm" ''
      [ "$x" = herdr ] && { _has_herdr=1; break; }
      i=$((i + 1))
    done
    [ "$_has_herdr" = 1 ] && _other_fg=$_comm ;;
  esac
done
[ -n "$_other_fg" ] && printf 'otherfg=%s\0' "$_other_fg"
printf 'otherowns=%s\0totalclaude=%s\0' "$_other_owns" "$_total_claude"
[ "$_unreadable_claude" = 1 ] && printf 'claudeunreadable=1\0'
if [ -n "$_pick_log" ] && [ -f "$_pick_log" ] && [ ! -L "$_pick_log" ] && [ ! -L "${_pick_log%/*}" ]; then
  if [ -n "$hsid" ] && [ "$hsid" != "$_pick_sid" ] && [ "$_other_owns" = 0 ] && [ "$_total_claude" -eq 1 ] && [ "$_unreadable_claude" = 0 ]; then
    _hlog="${_pick_log%/*}/$hsid.jsonl"
    if [ -f "$_hlog" ] && [ ! -L "$_hlog" ] && [ ! -L "${_hlog%/*}" ]; then
      _hm=$(stat -c '%.3Y' "$_hlog" 2>/dev/null)
      case $_hm in [0-9]*.*) ;; *) _hm=$(stat -c '%Y' "$_hlog" 2>/dev/null);; esac
      [ -n "$_hm" ] && printf 'herdrlogmtime=%s\0' "$_hm"
    fi
  fi
  _lsize=$(stat -c %s "$_pick_log" 2>/dev/null || wc -c <"$_pick_log" 2>/dev/null)
  _lsize=$(printf '%s' "$_lsize" | tr -dc '0-9')
  printf 'pickedpid=%s\0pickedstart=%s\0pickedsid=%s\0pickedlog=%s\0logsize=%s\0' "$_pick_pid" "$_pick_start" "$_pick_sid" "$_pick_log" "$_lsize"
  printf 'logdata='
  tail -c "$tbytes" "$_pick_log" 2>/dev/null
fi
exit 0`
	return "sh -c " + sshx.QuoteShell(script) + " corral " +
		sshx.QuoteShell(socket) + " " +
		sshx.QuoteShell(pane) + " " +
		sshx.QuoteShell(herdrSID) + " " +
		sshx.QuoteShell(strconv.Itoa(tailBytes))
}

func parseHerdrClaudeProbe(out []byte, socket, pane, wantSID string, scanAt time.Time) herdrClaudeProbeResult {
	var res herdrClaudeProbeResult
	res.scanAt = scanAt
	const sentinel = "CORRAL_REPLY_PROBE=1\x00"
	idx := bytes.Index(out, []byte(sentinel))
	if idx < 0 {
		return res
	}
	res.probed = true
	body := out[idx+len(sentinel):]

	// Separate trailing logdata= (may contain arbitrary JSONL bytes).
	var metaBytes []byte
	if li := bytes.Index(body, []byte("\x00logdata=")); li >= 0 {
		metaBytes = body[:li]
		res.logBytes = body[li+len("\x00logdata="):]
		if len(bytes.TrimSpace(res.logBytes)) > 0 {
			res.logOK = true
		}
	} else if bytes.HasPrefix(body, []byte("logdata=")) {
		res.logBytes = body[len("logdata="):]
		if len(bytes.TrimSpace(res.logBytes)) > 0 {
			res.logOK = true
		}
	} else {
		metaBytes = body
	}

	var procs []convoProc
	var noSessProcs []convoProc
	var pickedPID, pickedStart int64
	var pickedLog string
	for _, rawRec := range bytes.Split(metaBytes, []byte{0}) {
		rec := string(rawRec)
		if rec == "" {
			continue
		}
		switch {
		case rec == "noproc=1":
			res.noProc = true
		case strings.HasPrefix(rec, "noproc_sid="):
			v := normalizeSessionID(strings.TrimPrefix(rec, "noproc_sid="))
			if isValidLocatedSID(v) {
				res.noProcSID = v
			}
		case strings.HasPrefix(rec, "noproc_log="):
			res.noProcLog = strings.TrimSpace(strings.TrimPrefix(rec, "noproc_log="))
		case strings.HasPrefix(rec, "bootid="):
			v := strings.TrimSpace(strings.TrimPrefix(rec, "bootid="))
			if convoUUID.MatchString(v) {
				res.bootID = strings.ToLower(v)
			}
		case strings.HasPrefix(rec, "btime="):
			res.btime, _ = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(rec, "btime=")), 10, 64)
		case strings.HasPrefix(rec, "hz="):
			res.hz, _ = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(rec, "hz=")), 10, 64)
		case strings.HasPrefix(rec, "otherfg="):
			res.otherFGAgent = canonicalAgentKind(strings.TrimSpace(strings.TrimPrefix(rec, "otherfg=")))
		case rec == "otherowns=1":
			res.otherOwnsHerdrSID = true
		case strings.HasPrefix(rec, "totalclaude="):
			n, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(rec, "totalclaude=")))
			if n > res.totalClaudeCount {
				res.totalClaudeCount = n
			}
		case rec == "claudeunreadable=1":
			res.claudeUnreadable = true
		case strings.HasPrefix(rec, "herdrlogmtime="):
			v := strings.TrimSpace(strings.TrimPrefix(rec, "herdrlogmtime="))
			if v != "" {
				res.herdrLogMtimeRaw = v
				res.herdrLogOK = true
			}
		case strings.HasPrefix(rec, "pickedpid="):
			pickedPID, _ = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(rec, "pickedpid=")), 10, 64)
		case strings.HasPrefix(rec, "pickedstart="):
			pickedStart, _ = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(rec, "pickedstart=")), 10, 64)
		case strings.HasPrefix(rec, "pickedlog="):
			pickedLog = strings.TrimSpace(strings.TrimPrefix(rec, "pickedlog="))
		case strings.HasPrefix(rec, "logsize="):
			res.logSize, _ = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(rec, "logsize=")), 10, 64)
		case strings.HasPrefix(rec, "proc\n"):
			parsed := parseConvoLocate(strings.TrimPrefix(rec, "proc\n") + "\x00")
			procs = append(procs, parsed.procs...)
		case strings.HasPrefix(rec, "fgclaude\n"):
			if p, ok := parseHerdrForegroundClaudeRecord(strings.TrimPrefix(rec, "fgclaude\n")); ok {
				noSessProcs = append(noSessProcs, p)
			}
		}
	}

	if res.noProc {
		if !isValidLocatedSID(res.noProcSID) || res.noProcLog == "" || !convoLogOf("claude", res.noProcLog, res.noProcSID) {
			res.noProcSID = ""
			res.noProcLog = ""
			res.logBytes = nil
			res.logOK = false
			res.logSize = 0
		}
		return res
	}

	// Filter to valid foreground Claude processes in this pane (top-level only:
	// never let a descendant Claude process beat its parent).
	for i := range procs {
		if procs[i].started == 0 && res.btime > 0 && res.hz > 0 && procs[i].start > 0 {
			procs[i].started = res.btime*1000 + (procs[i].start*1000)/res.hz
		}
	}

	// Count all Claude processes (fg + suspended/background) and foreground
	// Claude processes in this pane.
	for i := range procs {
		p := &procs[i]
		if p.agent == "claude" && p.herdrPane == pane && p.herdrSocket == socket {
			res.paneClaudeCount++
			if p.fg {
				res.fgClaudeCount++
			}
		}
	}
	if res.paneClaudeCount > res.totalClaudeCount {
		res.totalClaudeCount = res.paneClaudeCount
	}

	primary := pickConvoProc(procs, "herdr", pane, socket, "", "", wantSID)
	if primary != nil && primary.agent == "claude" && primary.fg && isValidLocatedSID(primary.sid) {
		res.fgClaude = primary
		// Only trust the piggybacked log tail if it was read for the exact
		// primary process picked by Go's pickConvoProc.
		if pickedPID != primary.pid || pickedStart != primary.start || (pickedLog != "" && primary.log != "" && pickedLog != primary.log) {
			res.logBytes = nil
			res.logOK = false
			res.logSize = 0
		}
	} else {
		res.logBytes = nil
		res.logOK = false
		res.logSize = 0
	}
	if len(noSessProcs) > 0 {
		for i := range noSessProcs {
			if noSessProcs[i].started == 0 && res.btime > 0 && res.hz > 0 && noSessProcs[i].start > 0 {
				noSessProcs[i].started = res.btime*1000 + (noSessProcs[i].start*1000)/res.hz
			}
		}
		if fgNoSess := pickConvoProc(noSessProcs, "herdr", pane, socket, "", "", ""); fgNoSess != nil && fgNoSess.agent == "claude" && fgNoSess.fg {
			res.fgClaudeNoSess = fgNoSess
		}
	}
	return res
}

func (p herdrClaudeProbeResult) foregroundClaudeProc() *convoProc {
	if p.fgClaude != nil {
		return p.fgClaude
	}
	return p.fgClaudeNoSess
}

var reClaudeVersionComm = regexp.MustCompile(`^[0-9]+\.[0-9]+[A-Za-z0-9._+-]*$`)

func isClaudeNodeScriptArgv(argv []string) bool {
	script, _ := nodeScriptArg(argv)
	if script == "" {
		return false
	}
	sb := path.Base(script)
	if sb == "claude" || sb == "claude-code" {
		return true
	}
	if strings.Contains(script, "/@anthropic-ai/claude-code/") || strings.HasPrefix(script, "@anthropic-ai/claude-code/") {
		return true
	}
	return strings.HasSuffix(script, "/claude-code/cli.js") ||
		strings.HasSuffix(script, "/claude-code/cli.mjs") ||
		strings.HasSuffix(script, "/claude-code/cli.cjs") ||
		script == "claude-code/cli.js" ||
		script == "claude-code/cli.mjs" ||
		script == "claude-code/cli.cjs"
}

// isClaudeCLIProcess verifies that a /proc process (comm, readlink exe,
// \x01-delimited argv) matches Claude Code using the same candidate rules as
// convoLocateWith:
//   - comm == "claude" (with non-empty exe; covers npm-installed Claude whose
//     exe is .../node after setting process.title="claude", as well as native
//     binaries and symlinks named claude)
//   - comm == "node" || comm == "bun" executing a Claude Code CLI script
//   - version-named comm (e.g. "2.1.346") whose exe is under */claude/*
//
// Never matches cat, less, shells, MainThread, or arbitrary node/bun scripts
// that merely mention "claude" in arguments.
func isClaudeCLIProcess(comm, exe, argvRaw string) bool {
	comm = strings.TrimSpace(comm)
	exe = strings.TrimSuffix(strings.TrimSpace(exe), " (deleted)")
	if comm == "" || exe == "" {
		return false
	}
	var argv []string
	if argvRaw != "" {
		argv = strings.Split(argvRaw, "\x01")
		for len(argv) > 0 && argv[len(argv)-1] == "" {
			argv = argv[:len(argv)-1]
		}
	}
	switch {
	case comm == "claude":
		return true
	case comm == "node" || comm == "bun":
		return isClaudeNodeScriptArgv(argv)
	case reClaudeVersionComm.MatchString(comm):
		return strings.Contains(exe, "/claude/")
	default:
		return false
	}
}

// isClaudeProcessEntry verifies a herdr pane.process_info entry on non-/proc
// hosts (macOS/BSD). Fails closed when PID <= 0 or Argv is empty, and aligns
// with the /proc Claude identity rules without adding shell-wrapper branches.
func isClaudeProcessEntry(e herdr.ProcessEntry) bool {
	if e.PID <= 0 || len(e.Argv) == 0 {
		return false
	}
	name := strings.TrimSpace(e.Name)
	a0 := strings.TrimSpace(e.Argv[0])
	if a0 == "" {
		return false
	}
	switch {
	case name == "claude":
		return true
	case name == "node" || name == "bun":
		return path.Base(a0) == "claude" || isClaudeNodeScriptArgv(e.Argv)
	case reClaudeVersionComm.MatchString(name):
		return path.Base(a0) == "claude" || strings.Contains(a0, "/claude/")
	case name == "":
		return path.Base(a0) == "claude"
	default:
		return false
	}
}

func parseHerdrForegroundClaudeRecord(body string) (convoProc, bool) {
	var p convoProc
	var comm, exe, argvRaw string
	for _, line := range strings.Split(body, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "pid":
			p.pid, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		case "start":
			p.start, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		case "comm":
			comm = strings.TrimSpace(v)
		case "exe":
			exe = strings.TrimSpace(v)
		case "argv":
			argvRaw = v
		case "anc":
			for _, item := range strings.Split(v, ",") {
				if item == "" {
					continue
				}
				ps, cm, ok := strings.Cut(item, ":")
				if !ok {
					continue
				}
				apid, err := strconv.ParseInt(ps, 10, 64)
				if err != nil || apid <= 0 {
					continue
				}
				p.anc = append(p.anc, convoAnc{pid: apid, comm: cm})
			}
		case "HERDR_PANE_ID":
			p.herdrPane = strings.TrimSpace(v)
		case "HERDR_SOCKET_PATH":
			p.herdrSocket = strings.TrimSpace(v)
		}
	}
	if p.pid <= 0 || p.start <= 0 || p.herdrPane == "" || p.herdrSocket == "" {
		return convoProc{}, false
	}
	if !isClaudeCLIProcess(comm, exe, argvRaw) {
		return convoProc{}, false
	}
	p.fg = true
	p.agent = "claude"
	return p, true
}

func (s *Server) herdrPaneProcessInfoForReply(ctx context.Context, sess *term.Session, socket, pane string) *herdr.PaneProcessInfoResult {
	if sess == nil || sess.Client() == nil || socket == "" || !herdrPane.MatchString(pane) {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cl, err := herdrDialWaitFn(pctx, sess.Client(), socket, 2*time.Second)
	if err != nil {
		return nil
	}
	defer cl.Close()
	pi, err := cl.PaneProcessInfo(pctx, pane)
	if err != nil {
		return nil
	}
	if pi.PaneID != "" && pi.PaneID != pane {
		return nil
	}
	return pi
}

func findNoProcForegroundClaudePID(pi *herdr.PaneProcessInfoResult) (int64, bool) {
	if pi == nil || len(pi.ForegroundProcesses) == 0 {
		return 0, false
	}
	for _, e := range pi.ForegroundProcesses {
		if isClaudeProcessEntry(e) {
			return int64(e.PID), true
		}
	}
	return 0, false
}

// herdrLogMtimeAfterProcStart verifies proof 8(a): herdrSID's log file mtime is
// strictly after the foreground Claude process's start time.
//
// When mtimeRaw has sub-second precision (e.g. "1700000005.800" from GNU
// `stat -c %.3Y`), compares in milliseconds (mtimeMs > procStartMs). When only
// whole-second resolution is available, compares strictly in whole seconds
// (mtimeSec > procStartSec) so a same-second process replacement never passes.
func herdrLogMtimeAfterProcStart(mtimeRaw string, btime, hz, procStartTicks int64) bool {
	mtimeRaw = strings.TrimSpace(mtimeRaw)
	if mtimeRaw == "" || btime <= 0 || hz <= 0 || procStartTicks <= 0 {
		return false
	}
	if secStr, fracStr, hasDot := strings.Cut(mtimeRaw, "."); hasDot {
		sec, err1 := strconv.ParseInt(secStr, 10, 64)
		if err1 != nil || sec <= 0 {
			return false
		}
		if len(fracStr) > 3 {
			fracStr = fracStr[:3]
		}
		for len(fracStr) < 3 {
			fracStr += "0"
		}
		ms, err2 := strconv.ParseInt(fracStr, 10, 64)
		if err2 != nil || ms < 0 {
			return false
		}
		mtimeMs := sec*1000 + ms
		procStartMs := btime*1000 + (procStartTicks*1000)/hz
		return mtimeMs > procStartMs
	}
	mtimeSec, err := strconv.ParseInt(mtimeRaw, 10, 64)
	if err != nil || mtimeSec <= 0 {
		return false
	}
	procStartSec := btime + procStartTicks/hz
	return mtimeSec > procStartSec
}

// proveLaggingHerdrSID checks whether herdrSID (lagging behind located current
// SID) can be proven to belong to the exact same foreground Claude process via:
//   - Proof (a): sole foreground Claude process in pane, no other live Claude
//     owns herdrSID, herdrSID.jsonl exists in the same project dir, and its
//     mtime is strictly after the foreground process's start time; OR
//   - Proof (b): persisted SQLite observation binding (owner, host, host_config,
//     boot_id, herdr_instance, terminal_id, pid, proc_start) -> herdrSID.
func (s *Server) proveLaggingHerdrSID(ctx context.Context, sess *term.Session, socket, pane, termID, herdrSID string, probe herdrClaudeProbeResult) (bool, string) {
	if !isValidLocatedSID(herdrSID) || probe.fgClaude == nil {
		return false, ""
	}
	fg := probe.fgClaude
	// Proof (a): log mtime strictly after sole Claude process start — valid ONLY
	// when NO other Claude process (foreground, suspended, or background) exists
	// in this pane or for the same user on the host.
	paneClaudes := probe.paneClaudeCount
	if paneClaudes == 0 {
		paneClaudes = probe.fgClaudeCount
	}
	totalClaudes := probe.totalClaudeCount
	if totalClaudes == 0 {
		totalClaudes = paneClaudes
	}
	if probe.fgClaudeCount == 1 && paneClaudes == 1 && totalClaudes == 1 &&
		!probe.otherOwnsHerdrSID && !probe.claudeUnreadable && probe.herdrLogOK &&
		herdrLogMtimeAfterProcStart(probe.herdrLogMtimeRaw, probe.btime, probe.hz, fg.start) {
		return true, "mtime"
	}
	// Proof (b): persisted DB observation bound to host_config + boot_id +
	// herdr_instance + terminal_id + pid + proc_start.
	if termID != "" && s.hasPersistedClaudeProcSession(ctx, sess, socket, probe.bootID, termID, fg.pid, fg.start, herdrSID) {
		return true, "db"
	}
	return false, ""
}

func (s *Server) runHerdrClaudeProbe(ctx context.Context, sess *term.Session, socket, pane, herdrSID string, tailBytes int) (herdrClaudeProbeResult, bool) {
	notifyTimingMu.RLock()
	hook := herdrReplyProbeHook
	notifyTimingMu.RUnlock()
	if hook != nil {
		return hook(ctx, sess, socket, pane, herdrSID, tailBytes)
	}
	if sess == nil || sess.Client() == nil || socket == "" || !herdrPane.MatchString(pane) {
		return herdrClaudeProbeResult{}, false
	}
	scanAt := time.Now()
	tctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	cmd := herdrReplyClaudeProbeCommand(socket, pane, herdrSID, tailBytes)
	execRes, err := sshx.Exec(tctx, sess.Client(), cmd, tailBytes+convoLocateMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return herdrClaudeProbeResult{}, false
	}
	res := parseHerdrClaudeProbe(execRes.Out, socket, pane, s.herdrWantSID(sess, pane), scanAt)
	if !res.probed {
		return res, false
	}
	return res, true
}

func (s *Server) readClaudeLogTailBytesForAlert(ctx context.Context, sess *term.Session, logPath string, tailBytes int) ([]byte, bool) {
	notifyTimingMu.RLock()
	hook := alertInstanceLogHook
	notifyTimingMu.RUnlock()
	if hook != nil {
		return hook(sess, logPath)
	}
	return s.readClaudeInstanceLogTailBytes(ctx, sess, logPath, tailBytes)
}

func (s *Server) expandedClaudeTailSize(sess *term.Session, pane, logPath string, logSize int64) int {
	want := claudeInstanceExpandedTailBytes
	if s != nil && sess != nil && pane != "" && logSize > 0 {
		if st := s.convos.peek(sess.ID + "\x00" + pane); st != nil {
			st.mu.Lock()
			stLog, stOff := st.log, st.offset
			st.mu.Unlock()
			if stLog == logPath && stOff > 0 && logSize > stOff {
				startOff := stOff - int64(claudeInstanceTailBytes)
				if startOff < 0 {
					startOff = 0
				}
				span := logSize - startOff
				if span > int64(want) {
					if span > claudeInstanceMaxTailBytes {
						span = claudeInstanceMaxTailBytes
					}
					want = int(span)
				}
			}
		}
	}
	return want
}

func (s *Server) verifyClaudePromptLogInstance(ctx context.Context, sess *term.Session, pane, logPath string, initialRaw []byte, initialOK bool, logSize int64, liveSem *convo.PromptSemantic) (verifiedClaudeReply, *herdrReplyRefusal) {
	if strings.TrimSpace(logPath) == "" {
		return verifiedClaudeReply{}, &herdrReplyRefusal{
			status:    http.StatusConflict,
			code:      "cannot_verify",
			detail:    "log_unavailable",
			msgEn:     "Cannot locate the current Claude Code session log to verify the command. Check and answer in the terminal.",
			msgZh:     "无法定位当前 Claude Code 会话日志以核对命令，请到终端查看并回复",
			refusalAs: "log_unavailable",
		}
	}
	raw, ok := initialRaw, initialOK
	if !ok {
		raw, ok = s.readClaudeLogTailForAlert(ctx, sess, logPath)
	}
	if !ok {
		return verifiedClaudeReply{}, &herdrReplyRefusal{
			status:    http.StatusConflict,
			code:      "cannot_verify",
			detail:    "log_unreadable",
			msgEn:     "Cannot read the current Claude Code session log to verify the command. Check and answer in the terminal.",
			msgZh:     "无法读取当前 Claude Code 会话日志以核对命令，请到终端查看并回复",
			refusalAs: "log_unreadable",
		}
	}

	m, mismatch := convo.VerifyClaudePromptAgainstLog(raw, liveSem)
	usedTail := claudeInstanceTailBytes

	// Recovery 1: If 512 KiB tail truncated the pending tool_use line, expand
	// the tail read (or read from convoState's recorded offset, bounded by 8 MiB).
	if !mismatch && m.Status == convo.InstanceNotFound && (logSize > int64(claudeInstanceTailBytes) || len(raw) >= claudeInstanceTailBytes) {
		usedTail = s.expandedClaudeTailSize(sess, pane, logPath, logSize)
		if expRaw, expOK := s.readClaudeLogTailBytesForAlert(ctx, sess, logPath, usedTail); expOK {
			raw = expRaw
			m, mismatch = convo.VerifyClaudePromptAgainstLog(raw, liveSem)
		}
	}

	// Recovery 2: Brief single retry in case the pending tool_use line has not
	// finished flushing to disk yet.
	if !mismatch && m.Status == convo.InstanceNotFound {
		delay := getClaudeNotFoundRetryDelay()
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return verifiedClaudeReply{}, &herdrReplyRefusal{
					status:    http.StatusConflict,
					code:      "cannot_verify",
					detail:    "instance_not_found",
					msgEn:     "No matching pending Claude Code tool call was found in the current session log. Check and answer in the terminal.",
					msgZh:     "当前 Claude Code 会话日志中未找到对应的待审批工具调用，请到终端查看并回复",
					refusalAs: "instance_not_found",
				}
			case <-timer.C:
			}
		}
		if retryRaw, retryOK := s.readClaudeLogTailBytesForAlert(ctx, sess, logPath, usedTail); retryOK {
			raw = retryRaw
			m, mismatch = convo.VerifyClaudePromptAgainstLog(raw, liveSem)
		}
	}

	if mismatch {
		return verifiedClaudeReply{}, &herdrReplyRefusal{
			status:      http.StatusConflict,
			code:        "prompt_content_mismatch",
			detail:      "prompt_content_mismatch",
			msgEn:       "Card content does not match the command the agent is actually about to run. Check the terminal instead.",
			msgZh:       "卡片内容与智能体实际要执行的命令不一致，请到终端查看",
			refusalAs:   "prompt_content_mismatch",
			logExpected: logExpectedFromClaudeMatch(m),
		}
	}

	switch m.Status {
	case convo.InstanceOK:
		if !convo.ClaudeToolInputMatchesPromptVersion(m.ToolName, m.ToolInput, m.CWD, m.Version, liveSem) {
			return verifiedClaudeReply{}, &herdrReplyRefusal{
				status:      http.StatusConflict,
				code:        "prompt_content_mismatch",
				detail:      "prompt_content_mismatch",
				msgEn:       "Card content does not match the command the agent is actually about to run. Check the terminal instead.",
				msgZh:       "卡片内容与智能体实际要执行的命令不一致，请到终端查看",
				refusalAs:   "prompt_content_mismatch",
				logExpected: logExpectedFromClaudeMatch(m),
			}
		}
		return verifiedClaudeReply{
			required:    true,
			verified:    true,
			instID:      m.ID,
			logPath:     logPath,
			tailBytes:   usedTail,
			sem:         liveSem,
			logExpected: logExpectedFromClaudeMatch(m),
			toolName:    m.ToolName,
			toolInput:   m.ToolInput,
		}, nil
	case convo.InstanceAmbiguous:
		if m.AllCandidatesMatch && len(m.Candidates) > 0 {
			cands := append([]string(nil), m.Candidates...)
			sort.Strings(cands)
			return verifiedClaudeReply{
				required:   true,
				verified:   true,
				ambiguous:  true,
				candidates: cands,
				logPath:    logPath,
				tailBytes:  usedTail,
				sem:        liveSem,
			}, nil
		}
		return verifiedClaudeReply{}, &herdrReplyRefusal{
			status:    http.StatusConflict,
			code:      "cannot_verify",
			detail:    "instance_ambiguous",
			msgEn:     "Multiple pending Claude Code tool calls conflict with this card. Check and answer in the terminal.",
			msgZh:     "当前存在多个待审批工具调用且内容不一致，无法确认此卡片，请到终端查看并回复",
			refusalAs: "instance_ambiguous",
		}
	default:
		return verifiedClaudeReply{}, &herdrReplyRefusal{
			status:    http.StatusConflict,
			code:      "cannot_verify",
			detail:    "instance_not_found",
			msgEn:     "No matching pending Claude Code tool call was found in the current session log. Check and answer in the terminal.",
			msgZh:     "当前 Claude Code 会话日志中未找到对应的待审批工具调用，请到终端查看并回复",
			refusalAs: "instance_not_found",
		}
	}
}

func herdrAmbiguousInstanceToken(cands []string) string {
	if len(cands) == 0 {
		return ""
	}
	sorted := append([]string(nil), cands...)
	sort.Strings(sorted)
	return "set:" + strings.Join(sorted, ",")
}

// resolveHerdrScreenClaudeInstance resolves the currently pending Claude Code
// prompt instance ID (unique tool_use ID, released-subagent ID, or canonical
// sorted candidate-set token) for GET /herdr/panes/{pane}/screen without
// mutating located-process caches or failing the screen read.
type herdrScreenClaudeInfo struct {
	instID    string
	status    convo.InstanceStatus
	toolName  string
	toolInput json.RawMessage
}

func (s *Server) resolveHerdrScreenClaudeInstance(ctx context.Context, sess *term.Session, socket, pane string, hp herdr.Pane, sem *convo.PromptSemantic) (string, convo.InstanceStatus) {
	info := s.resolveHerdrScreenClaudeInfo(ctx, sess, socket, pane, hp, sem)
	return info.instID, info.status
}

func (s *Server) resolveHerdrScreenClaudeInfo(ctx context.Context, sess *term.Session, socket, pane string, hp herdr.Pane, sem *convo.PromptSemantic) herdrScreenClaudeInfo {
	if s == nil || sess == nil || sem == nil || sem.TopClipped {
		return herdrScreenClaudeInfo{}
	}
	if hp.ID == "" {
		hp.ID = pane
	}
	herdrSID := normalizeSessionID(agentSession(hp))

	notifyTimingMu.RLock()
	hasLogHook := alertInstanceLogHook != nil
	hasProbeHook := herdrReplyProbeHook != nil
	notifyTimingMu.RUnlock()

	var probe herdrClaudeProbeResult
	probed := false
	if hasProbeHook || !hasLogHook {
		probe, probed = s.runHerdrClaudeProbe(ctx, sess, socket, pane, herdrSID, claudeInstanceTailBytes)
	}
	if probed && !probe.noProc && probe.fgClaude == nil {
		return herdrScreenClaudeInfo{}
	}
	if strings.TrimSpace(sem.AgentType) != "" {
		pctx := s.permSessionCtx(sess, pane)
		if probed && !probe.noProc && probe.fgClaude != nil {
			pctx.ProcPID = probe.fgClaude.pid
			pctx.ProcStart = probe.fgClaude.start
			if probe.bootID != "" {
				pctx.BootID = probe.bootID
			}
		}
		match := s.permHooks.matchReleasedSubagent(pctx, sem)
		if match.Status == convo.InstanceOK && match.ID != "" {
			return herdrScreenClaudeInfo{instID: match.ID, status: match.Status, toolName: match.ToolName, toolInput: match.ToolInput}
		}
		return herdrScreenClaudeInfo{status: match.Status}
	}
	var logPath string
	var initRaw []byte
	var initOK bool
	var initSize int64
	if probed && probe.noProc {
		logPath = probe.noProcLog
		if probe.logOK && logPath != "" {
			initRaw, initOK, initSize = probe.logBytes, true, probe.logSize
		}
	} else if probed && probe.fgClaude != nil {
		logPath = probe.fgClaude.log
		if probe.logOK && logPath != "" {
			initRaw, initOK, initSize = probe.logBytes, true, probe.logSize
		}
	} else {
		hpForResolve := hp
		hpForResolve.Agent = "claude"
		var conflict string
		logPath, conflict = s.resolveClaudeLogForPane(sess, sess.ID, hpForResolve)
		if conflict != "" {
			return herdrScreenClaudeInfo{}
		}
	}
	if strings.TrimSpace(logPath) == "" {
		return herdrScreenClaudeInfo{}
	}
	vc, ref := s.verifyClaudePromptLogInstance(ctx, sess, pane, logPath, initRaw, initOK, initSize, sem)
	if ref != nil || !vc.verified {
		return herdrScreenClaudeInfo{}
	}
	if vc.instID != "" {
		return herdrScreenClaudeInfo{instID: vc.instID, status: convo.InstanceOK, toolName: vc.toolName, toolInput: vc.toolInput}
	}
	if vc.ambiguous && len(vc.candidates) > 0 {
		return herdrScreenClaudeInfo{instID: herdrAmbiguousInstanceToken(vc.candidates), status: convo.InstanceAmbiguous}
	}
	return herdrScreenClaudeInfo{}
}

func sameStringSet(a, b []string) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	sa := append([]string(nil), a...)
	sb := append([]string(nil), b...)
	sort.Strings(sa)
	sort.Strings(sb)
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}

// reverifyClaudeBeforeFinalSubmit re-checks the verified Claude instance right
// before sending the final Enter/digit/text/Space key.
func (s *Server) reverifyClaudeBeforeFinalSubmit(ctx context.Context, sess *term.Session, socket, pane, afterFull string, v verifiedClaudeReply, checkLog bool) error {
	if !v.required {
		return nil
	}
	if v.nonToolMenu {
		if !isClaudeNonToolMenu(afterFull) {
			return errClaudeFinalVerifyFailed
		}
		if !checkLog {
			return nil
		}
		if v.noProc {
			pi := s.herdrPaneProcessInfoForReply(ctx, sess, socket, pane)
			if pi == nil {
				return errClaudeFinalVerifyFailed
			}
			for _, e := range pi.ForegroundProcesses {
				if int64(e.PID) == v.pid && isClaudeProcessEntry(e) {
					return nil
				}
			}
			return errClaudeFinalVerifyFailed
		}
		probe, ok := s.runHerdrClaudeProbe(ctx, sess, socket, pane, "", claudeInstanceTailBytes)
		if !ok || probe.noProc {
			return errClaudeFinalVerifyFailed
		}
		fg := probe.foregroundClaudeProc()
		if fg == nil {
			return errClaudeFinalVerifyFailed
		}
		if v.pid > 0 && v.start > 0 && (fg.pid != v.pid || fg.start != v.start) {
			return errClaudeFinalVerifyFailed
		}
		if v.bootID != "" && probe.bootID != "" && probe.bootID != v.bootID {
			return errClaudeFinalVerifyFailed
		}
		return nil
	}
	liveSem, ok := convo.ParseClaudePromptSemantic(afterFull)
	if !ok {
		return errClaudeFinalVerifyFailed
	}
	if v.sem != nil && !convo.SameSemanticPromptAcrossScroll(v.sem, liveSem) {
		return convo.ErrMenuChanged
	}
	notifyTimingMu.RLock()
	hasLogHook := alertInstanceLogHook != nil
	hasProbeHook := herdrReplyProbeHook != nil
	notifyTimingMu.RUnlock()

	if v.relSubagentID != "" {
		pctx := s.permSessionCtx(sess, pane)
		if checkLog && !v.noProc && v.pid > 0 && v.start > 0 && (!hasLogHook || hasProbeHook) {
			probe, ok := s.runHerdrClaudeProbe(ctx, sess, socket, pane, "", claudeInstanceTailBytes)
			if !ok || probe.fgClaude == nil {
				return errClaudeFinalVerifyFailed
			}
			if probe.fgClaude.pid != v.pid || probe.fgClaude.start != v.start {
				return errClaudeFinalVerifyFailed
			}
			if v.bootID != "" && probe.bootID != "" && probe.bootID != v.bootID {
				return errClaudeFinalVerifyFailed
			}
			if probe.bootID != "" {
				pctx.BootID = probe.bootID
			}
			pctx.ProcPID = probe.fgClaude.pid
			pctx.ProcStart = probe.fgClaude.start
		}
		match := s.permHooks.matchReleasedSubagent(pctx, liveSem)
		if match.Status != convo.InstanceOK || match.ID != v.instID {
			return errClaudeFinalVerifyFailed
		}
		return nil
	}
	if !checkLog {
		return nil
	}
	tailBytes := v.tailBytes
	if tailBytes <= 0 {
		tailBytes = claudeInstanceTailBytes
	}

	var raw []byte
	var rawOK bool
	var probeLogSize int64
	var activeLogPath string = v.logPath
	if !hasLogHook || hasProbeHook {
		probeSID := ""
		if v.noProc {
			probeSID = v.sid
		}
		probe, ok := s.runHerdrClaudeProbe(ctx, sess, socket, pane, probeSID, tailBytes)
		if !ok {
			return errClaudeFinalVerifyFailed
		}
		if v.noProc {
			if !probe.noProc || probe.noProcLog == "" || (v.logPath != "" && probe.noProcLog != v.logPath) {
				return errClaudeFinalVerifyFailed
			}
			activeLogPath = probe.noProcLog
			probeLogSize = probe.logSize
			raw, rawOK = probe.logBytes, probe.logOK
			if !rawOK {
				raw, rawOK = s.readClaudeLogTailBytesForAlert(ctx, sess, probe.noProcLog, tailBytes)
			}
		} else {
			if probe.fgClaude == nil {
				return errClaudeFinalVerifyFailed
			}
			if v.pid > 0 && v.start > 0 && (probe.fgClaude.pid != v.pid || probe.fgClaude.start != v.start) {
				return errClaudeFinalVerifyFailed
			}
			if v.sid != "" && !strings.EqualFold(probe.fgClaude.sid, v.sid) {
				return errClaudeFinalVerifyFailed
			}
			if v.bootID != "" && probe.bootID != "" && probe.bootID != v.bootID {
				return errClaudeFinalVerifyFailed
			}
			if probe.fgClaude.log != "" {
				activeLogPath = probe.fgClaude.log
			}
			probeLogSize = probe.logSize
			raw, rawOK = probe.logBytes, probe.logOK
			if !rawOK && activeLogPath != "" {
				raw, rawOK = s.readClaudeLogTailBytesForAlert(ctx, sess, activeLogPath, tailBytes)
			}
		}
	} else {
		raw, rawOK = s.readClaudeLogTailBytesForAlert(ctx, sess, v.logPath, tailBytes)
	}
	if !rawOK {
		return errClaudeFinalVerifyFailed
	}
	if v.instID != "" {
		chk := convo.VerifyClaudeToolUsePending(raw, v.instID, liveSem.Kind, liveSem.ToolName)
		if chk.Status == convo.InstanceNotFound && tailBytes < claudeInstanceExpandedTailBytes && activeLogPath != "" &&
			(probeLogSize > int64(tailBytes) || len(raw) >= tailBytes) {
			expTail := s.expandedClaudeTailSize(sess, pane, activeLogPath, probeLogSize)
			if expRaw, expOK := s.readClaudeLogTailBytesForAlert(ctx, sess, activeLogPath, expTail); expOK {
				raw = expRaw
				chk = convo.VerifyClaudeToolUsePending(raw, v.instID, liveSem.Kind, liveSem.ToolName)
			}
		}
		if !chk.OK() || !convo.ClaudeToolInputMatchesPromptVersion(chk.ToolName, chk.ToolInput, chk.CWD, chk.Version, liveSem) {
			return errClaudeFinalVerifyFailed
		}
		return nil
	}
	if v.ambiguous {
		m, mismatch := convo.VerifyClaudePromptAgainstLog(raw, liveSem)
		if mismatch || m.Status != convo.InstanceAmbiguous || !m.AllCandidatesMatch || !sameStringSet(v.candidates, m.Candidates) {
			return errClaudeFinalVerifyFailed
		}
	}
	return nil
}

var (
	reClaudeToolHeadLine   = regexp.MustCompile(`(?i)^(?:Bash command|Edit file|Update file|Write file|Create file|Overwrite file|Delete file|Read file|Edit notebook|WebFetch|Web fetch|WebSearch|Web search|Fetch|NotebookEdit|MultiEdit|MCP tool|Tool call|Command|File edit|Shell command|Run command)\b`)
	reClaudeSubagentLine   = regexp.MustCompile(`(?i)\s+·\s+from the .+? agent$`)
	reClaudePermCueLine    = regexp.MustCompile(`(?i)(?:^do you want to (?:proceed|make this edit|create|overwrite|run|allow)\b|^would you like to proceed\??$|^ready to code\??$|^exit plan mode\??$|claude code can['’]t be sure|claude code will automatically (?:deny|block)|^↑\s+[0-9]+\s+more\s+lines?$|\btab to amend\b)`)
	reClaudeTrustHeadLine  = regexp.MustCompile(`(?i)(?:\btrust (?:this folder|the contents|the files|this project|this workspace)\b|quick safety check|is this a project you created or one you trust|信任此文件夹|信任这个项目)`)
	reClaudeWorkspaceHead  = regexp.MustCompile(`(?i)^(?:accessing\s+workspace|folder\s+access):?$`)
	reClaudeTrustChoiceOpt = regexp.MustCompile(`(?i)(?:\btrust\s+(?:this\s+folder|this\s+project|this\s+workspace|and\s+continue)\b|^yes,\s*i\s+trust\b|信任此文件夹)`)
	reClaudeTrustAffirmOpt = regexp.MustCompile(`(?i)^(?:yes(?:,\s*(?:proceed|continue|trust\b.*))?|proceed|continue)$|^是(?:[，,]\s*(?:继续|信任.*))?$`)
	reClaudeTrustExitOpt   = regexp.MustCompile(`(?i)(?:^(?:no,\s*)?(?:exit|quit)\b|不信任.*退出|退出)`)
	reClaudeTrustFooter    = regexp.MustCompile(`(?i)(?:enter\s+(?:to\s+)?(?:confirm|continue|select)|esc\s+(?:to\s+)?(?:cancel|back|skip|exit)|↑/?↓\s+(?:to\s+)?navigate)`)
	reClaudeExitHeadLine   = regexp.MustCompile(`(?i)^(?:are you sure you want to (?:exit|quit|leave)(?:\s+claude(?:\s+code)?)?\??|(?:exit|quit|leave)\s+claude(?:\s+code)?\??)$`)
	reClaudeExitOptLine    = regexp.MustCompile(`(?i)^(?:yes(?:,\s*(?:exit|quit|leave))?|exit|quit|leave)\b`)
	reClaudeSlashMenuHead  = regexp.MustCompile(`(?i)^(?:select model|switch model|choose model|select theme|choose the text style|select output style|resume session|select session|choose a session|settings|configuration|manage permissions|permissions|select effort|fast mode|choose how claude should\b)`)
	reClaudePermOptScope   = regexp.MustCompile(`(?i)\b(?:always allow|don't ask again|do not ask again|allow all edits)\b`)
	reClaudeOnboarding     = regexp.MustCompile(`(?i)^(?:let['’]s get started|choose the text style|select a theme|welcome to claude)\b`)
)

// isClaudeNonToolMenu reports whether rawScreen shows an explicitly recognized
// non-tool Claude Code interactive menu (folder trust, login/re-auth, CLI
// update prompt, exit confirmation, or slash-command picker such as /model)
// that has no pending JSONL tool_use entry.
//
// Fail-closed: any tool approval, AskUserQuestion, Review, ExitPlanMode,
// clipped prompt, or unrecognized/bare numbered menu returns false so it must
// still pass full Claude process + tool_use instance verification.
func isClaudeNonToolMenu(rawScreen string) bool {
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(rawScreen), "")
	if strings.TrimSpace(plain) == "" {
		return false
	}
	rawLines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	for len(rawLines) > 0 && strings.TrimSpace(rawLines[len(rawLines)-1]) == "" {
		rawLines = rawLines[:len(rawLines)-1]
	}
	if len(rawLines) < 2 {
		return false
	}
	// Quick semantic rejection: AskUserQuestion, Review, any prompt with a
	// tool header, subagent suffix, countdown, rules, or top clipping MUST
	// NEVER be treated as a non-tool menu.
	if sem, ok := convo.ParseClaudePromptSemantic(plain); ok {
		if sem.Kind != convo.PromptKindClaudePermission {
			return false
		}
		if sem.ToolName != "" || sem.AgentType != "" || sem.TopClipped || sem.HasCountdown || sem.SubjectHasRules {
			return false
		}
	}

	// Must have an active selectable menu (numbered choice menu or unnumbered
	// cursor trust dialog).
	menu, hasMenu := convo.ParseChoiceMenuFor("claude", plain)
	if !hasMenu {
		if w, ok := cursorTrustWaitAsk(rawLines); ok && w.kind == waitKindConfirm {
			return true
		}
		return false
	}

	// Find where the menu's first option starts so we inspect ONLY the prompt's
	// own header above the menu (stopping at a solid horizontal rule, box top,
	// or assistant/tool bullet so earlier scrollback cannot spoof a header).
	firstOptIdx := -1
	if menu.Kind == "cursor" {
		if menu.MenuTop > 0 && menu.MenuTop < len(rawLines) {
			firstOptIdx = menu.MenuTop
		}
	} else if len(menu.Options) > 0 {
		firstLbl := strings.TrimSpace(menu.Options[0].Label)
		for i := len(rawLines) - 1; i >= 0; i-- {
			l := strings.TrimSpace(strings.Trim(rawLines[i], "│|"))
			if strings.Contains(l, "1.") && (firstLbl == "" || strings.Contains(l, firstLbl) || strings.HasPrefix(strings.TrimLeft(l, "❯>↑↓ "), "1.")) {
				firstOptIdx = i
				break
			}
		}
	}
	if firstOptIdx <= 0 {
		return false
	}
	hdrStart := firstOptIdx - 24
	if hdrStart < 0 {
		hdrStart = 0
	}
	for j := firstOptIdx - 1; j >= hdrStart; j-- {
		l := rawLines[j]
		if strings.HasPrefix(l, "● ") || strings.HasPrefix(l, "⏺ ") || strings.HasPrefix(l, "❯ ") || strings.HasPrefix(l, "⎿ ") {
			hdrStart = j + 1
			break
		}
		trimmed := strings.TrimSpace(l)
		if !strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "\t") && (convo.IsSolidRuleLine(l) || convo.IsBoxTopLine(l)) && trimmed != "" {
			hdrStart = j + 1
			break
		}
	}
	var hdrLines []string
	for j := hdrStart; j < firstOptIdx; j++ {
		t := strings.TrimSpace(strings.Trim(rawLines[j], " \t│|╭╮╰╯─━╌┌┐└┘├┤"))
		if t != "" {
			hdrLines = append(hdrLines, t)
		}
	}
	if len(hdrLines) == 0 {
		return false
	}

	// Hard deny if any header line or footer line carries tool-approval cues,
	// or any option carries permanent-allow approval scopes.
	for _, l := range hdrLines {
		if reClaudeToolHeadLine.MatchString(l) || reClaudeSubagentLine.MatchString(l) || reClaudePermCueLine.MatchString(l) {
			return false
		}
	}
	hasConfirmCancelFooter := false
	for j := firstOptIdx; j < len(rawLines); j++ {
		t := strings.TrimSpace(strings.Trim(rawLines[j], " \t│|"))
		if reClaudePermCueLine.MatchString(t) {
			return false
		}
		if reClaudeTrustFooter.MatchString(t) {
			hasConfirmCancelFooter = true
		}
	}
	var waitChoices []waitChoice
	hasTrustChoice := false
	hasTrustAffirm := false
	hasTrustExit := false
	hasExitOpt := false
	for i, opt := range menu.Options {
		lbl := strings.TrimSpace(opt.Label)
		if reClaudePermOptScope.MatchString(lbl) {
			return false
		}
		if reClaudeTrustChoiceOpt.MatchString(lbl) {
			hasTrustChoice = true
		}
		if reClaudeTrustAffirmOpt.MatchString(lbl) {
			hasTrustAffirm = true
		}
		if reClaudeTrustExitOpt.MatchString(lbl) {
			hasTrustExit = true
		}
		if reClaudeExitOptLine.MatchString(lbl) {
			hasExitOpt = true
		}
		waitChoices = append(waitChoices, waitChoice{key: strconv.Itoa(i + 1), label: lbl})
	}

	// Positive classification of known non-tool Claude Code menus:
	// 1. Folder / workspace trust dialog:
	//    - With an explicit trust question header (e.g. legacy "Do you trust the
	//      files in this folder?" + "1. Yes, proceed" / "2. No, exit", or
	//      "Do you trust the contents of this project?"), either an explicit
	//      trust option or a plain affirmative ("Yes, proceed" / "Yes") counts.
	//    - With only a workspace header ("Accessing workspace:" / "Folder access"),
	//      require explicit trust-folder wording on the affirmative choice.
	hasExplicitTrustHeader := false
	hasWorkspaceHeader := false
	for i, l := range hdrLines {
		if reClaudeTrustHeadLine.MatchString(l) {
			hasExplicitTrustHeader = true
		}
		if i > 0 && reClaudeTrustHeadLine.MatchString(hdrLines[i-1]+" "+l) {
			hasExplicitTrustHeader = true
		}
		if reClaudeWorkspaceHead.MatchString(l) {
			hasWorkspaceHeader = true
		}
	}
	trustOptOK := hasTrustChoice || (hasExplicitTrustHeader && hasTrustAffirm)
	if (hasExplicitTrustHeader || hasWorkspaceHeader) && trustOptOK && hasTrustExit && hasConfirmCancelFooter && len(menu.Options) >= 2 && len(menu.Options) <= 4 {
		return true
	}
	// 2. CLI update available prompt.
	if isStartupUpdatePrompt(hdrLines, waitChoices) {
		return true
	}
	// 3. Login / authentication / onboarding dialog.
	for _, l := range hdrLines {
		if reReloginText.MatchString(l) || reClaudeOnboarding.MatchString(l) {
			return true
		}
	}
	// 4. Exit / quit confirmation dialog.
	for _, l := range hdrLines {
		if reClaudeExitHeadLine.MatchString(l) && hasExitOpt {
			return true
		}
	}
	// 5. Slash-command selection menus (/model, /theme, /config, /permissions, etc.).
	if reClaudeSlashMenuHead.MatchString(hdrLines[0]) {
		return true
	}
	return false
}

// isClaudeLikePromptScreen reports whether rawScreen looks like a Claude Code
// prompt or interactive approval/choice menu (including scrolled-off approvals
// leaving only numbered options with Claude's cursor/hints) so an empty-metadata
// empty-probe reply fails closed instead of sending keys unverified.
func isClaudeLikePromptScreen(rawScreen string) bool {
	if _, ok := convo.ParseClaudePromptSemantic(rawScreen); ok {
		return true
	}
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(rawScreen), "")
	if _, ok := convo.ParseChoiceMenuFor("claude", plain); ok {
		return true
	}
	w := waitQuestionForMode("claude", plain, false)
	return w.kind == waitKindApprove || w.kind == waitKindQuestion || w.kind == waitKindPlan
}

// isBashScreenTool reports whether a parsed Claude permission header denotes
// a Bash / shell command execution prompt.
func isBashScreenTool(screenTool string) bool {
	st := strings.ToLower(strings.TrimSpace(screenTool))
	return strings.HasPrefix(st, "bash") || strings.HasPrefix(st, "shell command") || strings.HasPrefix(st, "run command") || st == "command"
}

// writeHerdrReplyRefusal writes a standardized bilingual 409 refusal response.
func writeHerdrReplyRefusal(w http.ResponseWriter, ref *herdrReplyRefusal) {
	extra := map[string]any{
		"detail": ref.detail,
	}
	if ref.msgZh != "" {
		extra["message_zh"] = ref.msgZh
	}
	writeErrorExtra(w, ref.status, ref.code, ref.msgEn, extra)
}
