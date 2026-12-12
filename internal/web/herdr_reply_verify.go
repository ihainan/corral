package web

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/convo"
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
	scanAt            time.Time
	bootID            string
	btime             int64
	hz                int64
	fgClaude          *convoProc
	fgClaudeCount     int
	otherFGAgent      string
	otherOwnsHerdrSID bool
	herdrLogMtimeRaw  string
	herdrLogOK        bool
	logSize           int64
	logBytes          []byte
	logOK             bool
}

type herdrReplyRefusal struct {
	status    int
	code      string
	detail    string
	msgEn     string
	msgZh     string
	refusalAs string
}

type verifiedClaudeReply struct {
	required      bool
	verified      bool
	instID        string
	ambiguous     bool
	candidates    []string
	relSubagentID string
	logPath       string
	pid           int64
	start         int64
	sid           string
	bootID        string
	termID        string
	sem           *convo.PromptSemantic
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
case $hsid in *[!0-9a-f-]*) hsid=;; esac
case $tbytes in ''|*[!0-9]*) tbytes=524288;; esac
printf 'CORRAL_REPLY_PROBE=1\0'
[ -r /proc/self/stat ] || { printf 'noproc=1\0'; exit 0; }
nl=$(printf '\nx'); nl=${nl%x}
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
_other_owns=0
_fg_pids=" "
_pick_pid= _pick_start= _pick_sid= _pick_log= _pick_cfg=
_check_claude() {
  _cpid=$1 _cf=$2 _ccfg=$3
  case $_seen_claude in *" $_cpid "*) return 0;; esac
  _seen_claude="$_seen_claude$_cpid "
  [ -f "$_cf" ] && [ -r "/proc/$_cpid/environ" ] || return 0
  stat_of "$_cpid" || return 0
  c=$(head -c 65536 "$_cf" 2>/dev/null | tr -d '\n')
  json_str sessionId; sid=$v
  json_num procStart; ps=$v
  case $ps in ''|*[!0-9]*) return 0;; esac
  [ "$ps" = "$st" ] || return 0
  case $sid in *[!0-9a-fA-F-]*) return 0;; ????????-????-????-????-????????????) ;; *) return 0;; esac
  sid=$(printf '%s' "$sid" | tr 'A-F' 'a-f')
  [ "$sid" != "00000000-0000-0000-0000-000000000000" ] || return 0
  json_str entrypoint
  _env=$(tr '\0\n' '\n\001' <"/proc/$_cpid/environ" 2>/dev/null)
  if [ "$v" = sdk-cli ] && printf '%s\n' "$_env" | grep -qx 'CORRAL_SIDE_COPY=1'; then
    return 0
  fi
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
  for l in "$_ccfg"/projects/*/"$sid".jsonl; do
    case $l in *"$nl"*) continue;; esac
    [ -f "$l" ] || continue
    _ln=$((_ln + 1))
    if [ "$_ln" -eq 1 ]; then log=$l; else log=; fi
  done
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
      [ -f "$_fdt" ] || continue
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
  [ -O "/proc/$pid" ] && [ -r "/proc/$pid/environ" ] || continue
  claude_cfg_dir "/proc/$pid"
  if [ -f "$clcfg/sessions/$pid.json" ]; then
    _check_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg"
  else
    _check_claude "$pid" "$f" "$HOME/.claude"
  fi
done
if [ -n "${CLAUDE_CONFIG_DIR:-}" ] && [ -d "$CLAUDE_CONFIG_DIR/sessions" ]; then
  for f in "$CLAUDE_CONFIG_DIR"/sessions/*.json; do
    [ -f "$f" ] || continue
    pid=${f##*/}; pid=${pid%.json}
    case $pid in ''|*[!0-9]*) continue;; esac
    [ -O "/proc/$pid" ] && [ -r "/proc/$pid/environ" ] || continue
    claude_cfg_dir "/proc/$pid"
    [ -f "$clcfg/sessions/$pid.json" ] && _check_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg"
  done
fi
_other_fg=
for d in /proc/[0-9]*; do
  [ -O "$d" ] || continue
  pid=${d#/proc/}
  read_all "$d/comm" "$nl"
  while :; do case $x in *"$nl") x=${x%"$nl"};; *) break;; esac; done
  case $x in
  claude)
    case $_seen_claude in *" $pid "*) continue;; esac
    [ -r "$d/environ" ] || continue
    claude_cfg_dir "$d"
    [ -f "$clcfg/sessions/$pid.json" ] && _check_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg" ;;
  node|bun)
    case $_seen_claude in *" $pid "*) continue;; esac
    grep -q 'claude' "$d/cmdline" 2>/dev/null || continue
    [ -r "$d/environ" ] || continue
    claude_cfg_dir "$d"
    [ -f "$clcfg/sessions/$pid.json" ] && _check_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg" ;;
  [0-9]*.[0-9]*)
    case $_seen_claude in *" $pid "*) continue;; esac
    case $(readlink "$d/exe" 2>/dev/null) in */claude/*) ;; *) continue;; esac
    [ -r "$d/environ" ] || continue
    claude_cfg_dir "$d"
    [ -f "$clcfg/sessions/$pid.json" ] && _check_claude "$pid" "$clcfg/sessions/$pid.json" "$clcfg" ;;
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
    [ "$_has_herdr" = 1 ] && _other_fg=$x ;;
  esac
done
[ -n "$_other_fg" ] && printf 'otherfg=%s\0' "$_other_fg"
printf 'otherowns=%s\0' "$_other_owns"
if [ -n "$_pick_log" ] && [ -f "$_pick_log" ] && [ ! -L "$_pick_log" ]; then
  if [ -n "$hsid" ] && [ "$hsid" != "$_pick_sid" ] && [ "$_other_owns" = 0 ]; then
    _hlog="${_pick_log%/*}/$hsid.jsonl"
    if [ -f "$_hlog" ] && [ ! -L "$_hlog" ]; then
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
		}
	}

	// Filter to valid foreground Claude processes in this pane (top-level only:
	// never let a descendant Claude process beat its parent).
	for i := range procs {
		if procs[i].started == 0 && res.btime > 0 && res.hz > 0 && procs[i].start > 0 {
			procs[i].started = res.btime*1000 + (procs[i].start*1000)/res.hz
		}
	}

	// Count distinct foreground Claude processes in this pane.
	for i := range procs {
		p := &procs[i]
		if p.agent == "claude" && p.fg && p.herdrPane == pane && p.herdrSocket == socket {
			res.fgClaudeCount++
		}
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
	return res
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
	// Proof (a): log mtime strictly after sole foreground Claude process start.
	if probe.fgClaudeCount == 1 && !probe.otherOwnsHerdrSID && probe.herdrLogOK &&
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
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := herdrReplyClaudeProbeCommand(socket, pane, herdrSID, tailBytes)
	out, err := sshx.Output(tctx, sess.Client(), cmd, tailBytes+convoLocateMax)
	if err != nil {
		return herdrClaudeProbeResult{}, false
	}
	res := parseHerdrClaudeProbe(out, socket, pane, s.herdrWantSID(sess, pane), scanAt)
	if !res.probed || res.noProc {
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
			status:    http.StatusConflict,
			code:      "prompt_content_mismatch",
			detail:    "prompt_content_mismatch",
			msgEn:     "Card content does not match the command the agent is actually about to run. Check the terminal instead.",
			msgZh:     "卡片内容与智能体实际要执行的命令不一致，请到终端查看",
			refusalAs: "prompt_content_mismatch",
		}
	}

	switch m.Status {
	case convo.InstanceOK:
		if !convo.ClaudeToolInputMatchesPromptVersion(m.ToolName, m.ToolInput, m.CWD, m.Version, liveSem) {
			return verifiedClaudeReply{}, &herdrReplyRefusal{
				status:    http.StatusConflict,
				code:      "prompt_content_mismatch",
				detail:    "prompt_content_mismatch",
				msgEn:     "Card content does not match the command the agent is actually about to run. Check the terminal instead.",
				msgZh:     "卡片内容与智能体实际要执行的命令不一致，请到终端查看",
				refusalAs: "prompt_content_mismatch",
			}
		}
		return verifiedClaudeReply{
			required: true,
			verified: true,
			instID:   m.ID,
			logPath:  logPath,
			sem:      liveSem,
		}, nil
	case convo.InstanceAmbiguous:
		if m.AllCandidatesMatch && len(m.Candidates) > 0 {
			return verifiedClaudeReply{
				required:   true,
				verified:   true,
				ambiguous:  true,
				candidates: m.Candidates,
				logPath:    logPath,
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

// reverifyClaudeBeforeFinalSubmit re-checks the verified Claude instance right
// before sending the final Enter/digit/text key after arrow navigation or for
// released subagent approvals.
func (s *Server) reverifyClaudeBeforeFinalSubmit(ctx context.Context, sess *term.Session, socket, pane, afterFull string, v verifiedClaudeReply, checkLog bool) error {
	if !v.required {
		return nil
	}
	liveSem, ok := convo.ParseClaudePromptSemantic(afterFull)
	if !ok {
		return errClaudeFinalVerifyFailed
	}
	if v.sem != nil && (liveSem.Kind != v.sem.Kind || liveSem.ContentHash != v.sem.ContentHash) {
		return convo.ErrMenuChanged
	}
	if v.relSubagentID != "" {
		match := s.permHooks.matchReleasedSubagent(s.permSessionCtx(sess, pane), liveSem)
		if match.Status != convo.InstanceOK || match.ID != v.instID {
			return errClaudeFinalVerifyFailed
		}
		return nil
	}
	if !checkLog {
		return nil
	}
	// After arrow navigation + repaint pause, re-verify the live foreground
	// process and pending log instance (unless test alertInstanceLogHook is in
	// use without probe hook, in which case re-read the log via hook).
	notifyTimingMu.RLock()
	hasLogHook := alertInstanceLogHook != nil
	hasProbeHook := herdrReplyProbeHook != nil
	notifyTimingMu.RUnlock()

	var raw []byte
	var rawOK bool
	if !hasLogHook || hasProbeHook {
		probe, ok := s.runHerdrClaudeProbe(ctx, sess, socket, pane, "", claudeInstanceTailBytes)
		if !ok || probe.fgClaude == nil {
			return errClaudeFinalVerifyFailed
		}
		if v.pid > 0 && v.start > 0 && (probe.fgClaude.pid != v.pid || probe.fgClaude.start != v.start) {
			return errClaudeFinalVerifyFailed
		}
		if v.sid != "" && !strings.EqualFold(probe.fgClaude.sid, v.sid) {
			return errClaudeFinalVerifyFailed
		}
		raw, rawOK = probe.logBytes, probe.logOK
		if !rawOK && probe.fgClaude.log != "" {
			raw, rawOK = s.readClaudeLogTailForAlert(ctx, sess, probe.fgClaude.log)
		}
	} else {
		raw, rawOK = s.readClaudeLogTailForAlert(ctx, sess, v.logPath)
	}
	if !rawOK {
		return errClaudeFinalVerifyFailed
	}
	if v.instID != "" {
		chk := convo.VerifyClaudeToolUsePending(raw, v.instID, liveSem.Kind, liveSem.ToolName)
		if !chk.OK() || !convo.ClaudeToolInputMatchesPromptVersion(chk.ToolName, chk.ToolInput, chk.CWD, chk.Version, liveSem) {
			return errClaudeFinalVerifyFailed
		}
		return nil
	}
	if v.ambiguous {
		m, mismatch := convo.VerifyClaudePromptAgainstLog(raw, liveSem)
		if mismatch || !((m.Status == convo.InstanceOK && convo.ClaudeToolInputMatchesPromptVersion(m.ToolName, m.ToolInput, m.CWD, m.Version, liveSem)) || (m.Status == convo.InstanceAmbiguous && m.AllCandidatesMatch)) {
			return errClaudeFinalVerifyFailed
		}
	}
	return nil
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
