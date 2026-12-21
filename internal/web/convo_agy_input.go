package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

const agyPaneColsPrefix = "CORRAL_PCOLS="

// unwrapAgyScreenCols strips a leading "CORRAL_PCOLS=<N>\n" metadata header
// emitted by agyScreenCommandWithTmux / agyColorScreenCommandWithTmux and
// returns the clean screen bytes plus the parsed column width (>= 12, or 0).
func unwrapAgyScreenCols(raw []byte) ([]byte, int) {
	if len(raw) <= len(agyPaneColsPrefix) {
		return raw, 0
	}
	if string(raw[:len(agyPaneColsPrefix)]) != agyPaneColsPrefix {
		return raw, 0
	}
	nl := -1
	for i := len(agyPaneColsPrefix); i < len(raw); i++ {
		if raw[i] == '\n' {
			nl = i
			break
		}
	}
	var numStr string
	var rest []byte
	if nl < 0 {
		numStr = strings.TrimRight(string(raw[len(agyPaneColsPrefix):]), "\r")
		rest = nil
	} else {
		numStr = strings.TrimRight(string(raw[len(agyPaneColsPrefix):nl]), "\r")
		rest = raw[nl+1:]
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n < 12 {
		return rest, 0
	}
	return rest, n
}

func unwrapAgyScreenColsStr(raw string) (string, int) {
	if !strings.HasPrefix(raw, agyPaneColsPrefix) {
		return raw, 0
	}
	nl := strings.IndexByte(raw, '\n')
	var numStr, rest string
	if nl < 0 {
		numStr = strings.TrimRight(raw[len(agyPaneColsPrefix):], "\r")
		rest = ""
	} else {
		numStr = strings.TrimRight(raw[len(agyPaneColsPrefix):nl], "\r")
		rest = raw[nl+1:]
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n < 12 {
		return rest, 0
	}
	return rest, n
}

// herdrPaneColsSh emits a POSIX shell snippet that resolves a herdr pane's real
// PTY column width into varName (defaulting to 0).
// Priority 1: query `herdr pane process-info --pane <pane>`, extract shell_pid
// and foreground_processes[].pid (key-order independent), and read the kernel
// PTY column width via `stty size` on /proc/<pid>/fd/{0,1,2} (Linux) or
// /dev/$(ps -o tty= -p <pid>) (macOS/BSD). Never uses `herdr pane layout`
// rect.width (UI outer frame width, not PTY column width).
// Priority 2: fall back to explicit `"cols"` from `herdr pane get <pane>` when
// >= 12; otherwise leave varName=0.
func herdrPaneColsSh(paneExpr, varName string) string {
	return varName + `=0
_hpi=$(HERDR_SOCKET_PATH=$sock herdr pane process-info --pane ` + paneExpr + ` 2>/dev/null 9>&-)
if [ -n "$_hpi" ]; then
  _hpids=$(printf '%s\n' "$_hpi" | LC_ALL=C awk '
    { buf = buf " " $0 }
    END {
      if (match(buf, /"shell_pid"[ 	]*:[ 	]*[0-9]+/)) {
        s = substr(buf, RSTART, RLENGTH)
        sub(/^"shell_pid"[ 	]*:[ 	]*/, "", s)
        if (s + 0 > 0 && !seen[s]++) print s
      }
      fp = index(buf, "\"foreground_processes\"")
      if (fp > 0) {
        rest = substr(buf, fp)
        while (match(rest, /"pid"[ 	]*:[ 	]*[0-9]+/)) {
          s = substr(rest, RSTART, RLENGTH)
          sub(/^"pid"[ 	]*:[ 	]*/, "", s)
          if (s + 0 > 0 && !seen[s]++) print s
          rest = substr(rest, RSTART + RLENGTH)
          if (++k >= 4) break
        }
      }
    }')
  for _ppid in $_hpids; do
    case $_ppid in ''|*[!0-9]*) continue ;; esac
    if [ -d "/proc/$_ppid/fd" ]; then
      for _pfd in 0 1 2; do
        [ -c "/proc/$_ppid/fd/$_pfd" ] || continue
        _sz=$(stty size <"/proc/$_ppid/fd/$_pfd" 2>/dev/null 9>&-)
        case $_sz in *[0-9]" "[0-9]*) _cw=${_sz##* } ;; *) _cw=0 ;; esac
        case $_cw in ''|*[!0-9]*) _cw=0 ;; esac
        if [ "$_cw" -ge 12 ]; then ` + varName + `=$_cw; break; fi
      done
    else
      _ptty=$(ps -o tty= -p "$_ppid" 2>/dev/null 9>&- | tr -d '[:space:]')
      case $_ptty in ''|'?'|'??'|/*|*..*|*[!A-Za-z0-9_./-]*) _ptty= ;; esac
      if [ -n "$_ptty" ] && [ -c "/dev/$_ptty" ]; then
        _sz=$(stty size <"/dev/$_ptty" 2>/dev/null 9>&-)
        case $_sz in *[0-9]" "[0-9]*) _cw=${_sz##* } ;; *) _cw=0 ;; esac
        case $_cw in ''|*[!0-9]*) _cw=0 ;; esac
        if [ "$_cw" -ge 12 ]; then ` + varName + `=$_cw; fi
      fi
    fi
    [ "$` + varName + `" -ge 12 ] && break
  done
fi
if [ "$` + varName + `" -lt 12 ]; then
  _hpg=$(HERDR_SOCKET_PATH=$sock herdr pane get ` + paneExpr + ` 2>/dev/null 9>&-)
  ` + varName + `=$(printf '%s' "$_hpg" | sed -n 's/.*"cols" *: *\([0-9][0-9]*\).*/\1/p' | head -n 1)
  case $` + varName + ` in ''|*[!0-9]*) ` + varName + `=0 ;; esac
  [ "$` + varName + `" -lt 12 ] && ` + varName + `=0
fi`
}

// agyScreenForSession prints the live bottom of an agy pane (plain text). In
// herdr, --source recent --lines 90 reads the live tail even when the user
// scrolled up in the pane (whereas --source visible returns the scrolled-up
// viewport without the input box), falling back to --source visible if needed.
func agyScreenForSession(sess *term.Session, pane, socket string) string {
	return agyScreenCommandWithTmux(sess.CurrentPersistence(), pane, socket, tmuxTargetOf(sess))
}

func agyScreenCommandWithTmux(mode, pane, socket string, id tmuxTargetID) string {
	id = sanitizeTmuxTarget(id)
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
mode=$1 pane=$2 sock=$3 sidwant=$4 pidwant=$5 tsock=$6
f=
trap 'rm -f "$f"' EXIT
trap 'exit 4' HUP INT TERM
f=$(mktemp) || exit 4
_pc=0
if [ "$mode" = tmux ]; then
` + tmuxCheckPaneSh + `check_tmux_pane || exit 22
tcmd capture-pane -p -t "$pane" >"$f" 2>/dev/null 9>&- || exit 1
_pc=$(tcmd display-message -p -t "$pane" '#{pane_width}' 2>/dev/null 9>&-)
check_tmux_pane || exit 22
else
  { ` + herdrTailSh(`"$pane"`, false) + `; } >"$f" || exit 1
  ` + herdrPaneColsSh(`"$pane"`, "_pc") + `
fi
case $_pc in ''|*[!0-9]*) ;; *) [ "$_pc" -ge 12 ] && printf 'CORRAL_PCOLS=%s\n' "$_pc" ;; esac
cat "$f"`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(socket) + " " + sshx.QuoteShell(id.SessionID) + " " + sshx.QuoteShell(id.ServerPID) + " " + sshx.QuoteShell(id.SocketPath)
}

// agyColorScreenForSession is agyScreenForSession with ANSI SGR colours preserved,
// used to distinguish greyed placeholders/suggestions from user drafts and to
// show the live bottom in PanelWindow even if the herdr pane was scrolled up.
func agyColorScreenForSession(sess *term.Session, pane, socket string) string {
	return agyColorScreenCommandWithTmux(sess.CurrentPersistence(), pane, socket, tmuxTargetOf(sess))
}

func agyColorScreenCommandWithTmux(mode, pane, socket string, id tmuxTargetID) string {
	id = sanitizeTmuxTarget(id)
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
mode=$1 pane=$2 sock=$3 sidwant=$4 pidwant=$5 tsock=$6
f=
trap 'rm -f "$f"' EXIT
trap 'exit 4' HUP INT TERM
f=$(mktemp) || exit 4
_pc=0
if [ "$mode" = tmux ]; then
` + tmuxCheckPaneSh + `check_tmux_pane || exit 22
tcmd capture-pane -p -e -t "$pane" >"$f" 2>/dev/null 9>&- || exit 1
_pc=$(tcmd display-message -p -t "$pane" '#{pane_width}' 2>/dev/null 9>&-)
check_tmux_pane || exit 22
else
  { ` + herdrTailSh(`"$pane"`, true) + `; } >"$f" || exit 1
  ` + herdrPaneColsSh(`"$pane"`, "_pc") + `
fi
case $_pc in ''|*[!0-9]*) ;; *) [ "$_pc" -ge 12 ] && printf 'CORRAL_PCOLS=%s\n' "$_pc" ;; esac
cat "$f"`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(socket) + " " + sshx.QuoteShell(id.SessionID) + " " + sshx.QuoteShell(id.ServerPID) + " " + sshx.QuoteShell(id.SocketPath)
}

// Antigravity CLI (agy) process and screen helpers.
//
// An interactive agy process holds open
// ~/.gemini/antigravity-cli/presence/<uuid>.lock for its active conversation
// (and switches that lock on /clear while older conversations/<uuid>.db FDs
// may remain open). Before its first message, no presence lock is open yet,
// so locate emits the zero session id (convoNoSession) and empty log.

// agyFdsSh: POSIX shell helpers for locating an agy process's active session
// and excluding non-interactive invocations (-p/--print/--prompt/--hub or
// utility subcommands). Included in convoLocateWith and convoGated.
const agyFdsSh = `
agy_noninter() {
  tr '\0' '\001' <"/proc/$1/cmdline" 2>/dev/null | awk 'BEGIN { RS = "\001" }
    NR == 1 { next }
    skip { skip = 0; next }
    /^--$/ { exit }
    /^(-p|--print|--prompt|--hub)$/ { print 1; exit }
    /^(--print=|--prompt=|--hub=)/ { print 1; exit }
    /^(-i|--prompt-interactive|-r|--resume|--add-dir|--agent|--conversation|--effort|--hub-port|--input-format|--json-schema|--log-file|--mode|--model|--output-format|--print-timeout|--project|--settings)$/ { skip = 1; next }
    /^-/ { next }
    /^(acp|agent|agents|agentview|changelog|conversations|help|install|login|logout|mcp|mic-serve|models|plugin|plugins|remote-control|server|update|usage)$/ { print 1; exit }
    { exit }'
}
agy_fds() {
  agysid= agylog= agybase=
  agynl=$(printf '\nx'); agynl=${agynl%x}
  for fd in "$1"/fd/*; do
    l=$(readlink "$fd" 2>/dev/null) || continue
    case $l in
    *"$agynl"*) continue;;
    */presence/????????-????-????-????-????????????.lock)
      id=${l##*/}; id=${id%.lock}
      case $id in *[!0-9a-fA-F-]*) continue;; esac
      agysid=$(printf '%s' "$id" | tr 'A-F' 'a-f')
      agybase=${l%/presence/*}
      cand="$agybase/brain/$agysid/.system_generated/logs/transcript_full.jsonl"
      [ -f "$cand" ] && agylog=$cand
      break ;;
    esac
  done
}
`

// errAgyAsks: agy is currently displaying a permission prompt, question, or
// trust dialog in place of its input box.
var errAgyAsks = errors.New("it asks something: its input is not there")

// errAgyPicker: agy is currently displaying an interactive slash panel/picker
// (/usage, /tasks, /rewind, /resume, /model, /effort, /permissions, /mcp,
// /hooks, etc.) in place of its input box.
var errAgyPicker = errors.New("an interactive panel is open in the terminal")

// errAgyModePrompt: agy's input box is visible and empty, but currently in
// Bash mode ("!") or search mode (":") rather than the normal ">" prompt.
// Host-side afree:<digest> auto-recovers empty "!" / ":" back to empty ">"
// before pasting.
var errAgyModePrompt = errors.New("agy input is in shell or search mode")

// agyStrongAsking: lower-cased phrases unique to agy's permission, question,
// or trust prompts. Deliberately excludes generic navigation hints such as
// "↑/↓ navigate" and "enter confirm" (which also appear on non-approval slash
// pickers like /model, /tasks, /rewind) and "esc to cancel" (working footer).
var agyStrongAsking = []string{
	"requesting permission for:",
	"requesting permission",
	"allow sandbox bypass",
	"accept this file edit?",
	"allow creation of this file?",
	"allow access to this file?",
	"allow administrator elevation?",
	"grant requested permission?",
	"run this command?",
	"do you trust the contents of this project?",
	"do you trust",
	"do you want to",
	"tab amend",
	"ctrl+g edit/expand",
	"ctrl+r review",
	"scroll full command",
	"your answer:",
	"submit all",
	"esc skip",
}

// agyWeakAsking: lower-cased prompt phrases checked only after non-approval
// slash pickers have been ruled out.
var agyWeakAsking = []string{
	"enter confirm",
	"↑/↓ navigate",
}

// agyChoiceCursorRe matches the active numbered option line of an interactive
// permission or question menu (e.g. "> 1. Yes, run command"), without matching
// the non-blocking "[1] Good [2] Fine [3] Bad [0] Skip" feedback strip.
var agyChoiceCursorRe = regexp.MustCompile(`(?m)^[ \t]*[>›❯][ \t]*\d+\.[ \t]+\S`)

// agyQuestionHeaderRe matches agy's multi-question header ("Question 1/2").
var agyQuestionHeaderRe = regexp.MustCompile(`(?im)^[ \t]*Question[ \t]+\d+/\d+`)

// agyPickerHintRe matches interactive slash-panel footer keybinding hints
// (e.g. "esc to close", "esc back", "↑/↓ Navigate · Enter Select · Esc Back"),
// while deliberately excluding plain working footers ("esc to cancel") and
// approval footers ("esc skip").
var (
	agyPickerEscCloseRe = regexp.MustCompile(`(?i)\besc(?:ape)?\s+(?:to\s+)?(?:close|back|go\s+back|dismiss|exit|return|quit)\b`)
	agyPickerNavRe      = regexp.MustCompile(`(?i)(?:↑/?↓|↑↓|←/?→|j/k)\s*(?:to\s+)?(?:move|select|navigate|scroll|switch|browse)|enter\s+(?:to\s+)?(?:select|open|switch|view|apply|restore|rewind|resume|toggle)`)
	agyPickerEscWordRe  = regexp.MustCompile(`(?i)\besc(?:ape)?\b`)
	agyWorkingCancelRe  = regexp.MustCompile(`(?i)^\s*esc\s+to\s+cancel\b`)
)

const (
	agyBoxMaxHeight            = 88
	agyBoxMaxFooterLines       = 8
	agyBoxMaxAutocompleteLines = 20
	agyBoxMaxFooterScan        = 24
	agyBoxMaxShifts            = 2
)

// agyRule: a plain column-0 horizontal rule drawn above and below agy's input
// box (≥12 box-drawing dashes, no leading indentation so indented rules pasted
// inside a multi-line draft are never mistaken for box borders).
var agyRule = regexp.MustCompile(`^─{12,}[ \t]*$`)

// agyContextDividerRe / agyContextDividerCtxFirstRe: agy 1.6.1's column-0
// input-box dividers showing context window usage, supporting both "% first"
// ("────── 14% · 28k/200k ctx ──────────────", "── 5% · 50k/1m ctx ──") and
// "ctx first" ("──── ctx 0% ──", "──── ctx 42% · 84k/200k ──").
// Kept in exact parity with agyBoxPipe and corrald's isAgyContextDivider.
var (
	agyContextDividerRe         = regexp.MustCompile(`^─{2,}[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?/[0-9]+(?:\.[0-9]+)?[kKmM]?)?(?:[ \t]+ctx)?[ \t]+─{2,}[ \t]*$`)
	agyContextDividerCtxFirstRe = regexp.MustCompile(`^─{2,}[ \t]+ctx[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?/[0-9]+(?:\.[0-9]+)?[kKmM]?)?[ \t]+─{2,}[ \t]*$`)
)

// agyCanonicalTopRule is the normalized divider substituted for non-plain
// dividers (context or themed) on both top and bottom borders in agyBox /
// agyBoxPipe / corrald so context-percentage ticks or themed decorations never
// cause false mismatches. Never applied to arbitrary text inside the input box.
const agyCanonicalTopRule = "────────────"

// agySurveyBox is the canonical 3-line virtual box emitted by agyBoxWithCols,
// agyBoxPipe, and corrald when agy 1.6.1's idle ProactiveFeedbackModel survey
// replaces PromptModel.View, enabling atomic '0' auto-skip under afree:<digest>.
var agySurveyBox = []string{agyCanonicalTopRule, "?", agyCanonicalTopRule}

var agySurveyBoxDigest = func() string {
	sum := sha256.Sum256([]byte(strings.Join(agySurveyBox, "\n") + "\n"))
	return hex.EncodeToString(sum[:])
}()

func isAgyVirtualSurveyBox(box []string) bool {
	return len(box) == 3 && box[0] == agyCanonicalTopRule && box[1] == "?" && box[2] == agyCanonicalTopRule
}

// agyAuxMoreLinesRe, agyAuxAttachRe, agyAuxInterruptedRe match auxiliary header
// lines agy 1.6.1 may draw inside the top of its input box before the prompt row.
var (
	agyAuxMoreLinesRe   = regexp.MustCompile(`^[ \t]*↑[ \t]+[0-9]+[ \t]+more[ \t]+lines?[ \t]*$`)
	agyAuxAttachRe      = regexp.MustCompile(`^[ \t]*(?:[▸►▶][ \t]+)?📎`)
	agyAuxInterruptedRe = regexp.MustCompile(`^[ \t]*⎿[ \t]+(?:Interrupted|Compaction cancelled)(?:[ \t·]|$)`)
	agyCol0ChevronRe    = regexp.MustCompile(`^[>!:](?:[ \t]|$)`)
)

// Negative modal exclusion patterns (approvals, questions, trust dialogs,
// expanded command previews, selectors) and assistant output markers.
var (
	agyFooterOptionLineRe   = regexp.MustCompile(`^[ \t]*(?:[>›❯][ \t]*)?[0-9]+\.[ \t]`)
	agyFooterCheckboxLineRe = regexp.MustCompile(`^[ \t]*\[[ xX✓]\][ \t]`)
	agyCol0AssistantRe      = regexp.MustCompile(`^●[ \t]`)
	agyActiveItemRowRe      = regexp.MustCompile(`(?i)^[ \t]*[●◐○◌▸►▶][ \t]+(?:\[[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?\]|.*[ \t]+(?:running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|[0-9]+[hms][0-9hms]*)[ \t]*$)`)
	agyActiveSummaryRe      = regexp.MustCompile(`(?i)^[ \t]*(?:·[ \t]*)?[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\))(?:[^a-z0-9_]|$)`)
	agyFooterStatusRe       = regexp.MustCompile(`(?i)(?:^[ \t]*(?:\? for shortcuts|esc to cancel|press up to edit queued messages|press \? for help|update available|shift\+tab)(?:[ \t]|$)|^[ \t]*(?:auto|plan|accept[- ]edits|default)[ \t]+·[ \t]+|[ \t]{2,}(?:auto|plan|accept[- ]edits)[ \t]+·[ \t]+|^[ \t]*(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*[ \t]+·[ \t]+(?:none|low|medium|high|xhigh|max|extra)(?:[ \t·]|$)|^[ \t]*·[ \t]*(?:none|low|medium|high|xhigh|max|extra)(?:[ \t·]|$)|⚑[ \t]*[0-9]+[ \t]+needs[ \t]+you|alt\+\[[ \t]*agents)`)
)

var agyModalHardPhrases = []string{
	"requesting permission",
	"allow once",
	"allow always",
	"allow sandbox bypass",
	"accept this file edit?",
	"allow creation of this file?",
	"allow access to this file?",
	"allow administrator elevation?",
	"grant requested permission?",
	"run this command?",
	"do you trust",
	"do you want to",
	"enter confirm",
	"esc skip",
	"tab amend",
	"ctrl+g edit/expand",
	"ctrl+r review",
	"scroll full command",
	"your answer:",
	"submit all",
}

var agyPickerClosePhrases = []string{
	"esc to close",
	"esc close",
	"esc back",
}

func isAgyASCIISpace(r rune) bool {
	return r == ' ' || r == '\t'
}

func trimAgyASCIISpace(s string) string {
	return strings.Trim(s, " \t")
}

func trimRightAgyASCIISpace(s string) string {
	return strings.TrimRight(s, " \t")
}

// agyRuneDisplayWidth returns the terminal cell width (0, 1, or 2) for a
// Unicode codepoint, or -1 for disallowed ASCII control characters. Kept in
// exact parity with corrald's agyRuneDisplayWidth and agyBoxPipe's cp_width().
func agyRuneDisplayWidth(r rune) int {
	if r < 0x20 || r == 0x7f {
		return -1
	}
	if (r >= 0x0300 && r <= 0x036F) ||
		(r >= 0x200B && r <= 0x200D) ||
		(r >= 0xFE00 && r <= 0xFE0F) {
		return 0
	}
	if r >= 0x10000 {
		return 2
	}
	if (r >= 0x1100 && r <= 0x115F) ||
		(r >= 0x2329 && r <= 0x232A) ||
		(r >= 0x2E80 && r <= 0xA4CF && r != 0x303F) ||
		(r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE10 && r <= 0xFE19) ||
		(r >= 0xFE30 && r <= 0xFE6F) ||
		(r >= 0xFF00 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) {
		return 2
	}
	if (r >= 0x231A && r <= 0x231B) ||
		(r >= 0x23E9 && r <= 0x23EC) ||
		r == 0x23F0 || r == 0x23F3 ||
		(r >= 0x25FD && r <= 0x25FE) ||
		(r >= 0x2614 && r <= 0x2615) ||
		(r >= 0x2648 && r <= 0x2653) ||
		r == 0x267F || r == 0x2693 || r == 0x26A1 ||
		(r >= 0x26AA && r <= 0x26AB) ||
		(r >= 0x26BD && r <= 0x26BE) ||
		(r >= 0x26C4 && r <= 0x26C5) ||
		r == 0x26CE || r == 0x26D4 || r == 0x26EA ||
		(r >= 0x26F2 && r <= 0x26F3) ||
		r == 0x26F5 || r == 0x26FA || r == 0x26FD ||
		r == 0x2705 ||
		(r >= 0x270A && r <= 0x270B) ||
		r == 0x2728 ||
		r == 0x274C || r == 0x274E ||
		(r >= 0x2753 && r <= 0x2755) ||
		r == 0x2757 ||
		(r >= 0x2795 && r <= 0x2797) ||
		r == 0x27B0 || r == 0x27BF ||
		(r >= 0x2B1B && r <= 0x2B1C) ||
		r == 0x2B50 || r == 0x2B55 {
		return 2
	}
	return 1
}

// agyDividerMetrics computes display column width and box-drawing dash count
// for a right-trimmed, ANSI-stripped line in exact parity with agyBoxPipe's
// LC_ALL=C awk div_metrics(). Rejects any ASCII control character.
func agyDividerMetrics(line string) (width, dashes int, ok bool) {
	if line == "" {
		return 0, 0, false
	}
	for _, r := range line {
		cw := agyRuneDisplayWidth(r)
		if cw < 0 {
			return 0, 0, false
		}
		if r == '─' {
			dashes++
		}
		width += cw
	}
	return width, dashes, true
}

func isAgyPlainRule(line string) bool {
	t := trimRightAgyASCIISpace(line)
	w, d, ok := agyDividerMetrics(t)
	return ok && w == d && d >= 12
}

func isAgyContextDivider(line string) bool {
	return agyContextDividerRe.MatchString(line) || agyContextDividerCtxFirstRe.MatchString(line)
}

func isAgyThemedDivider(line string) bool {
	t := trimRightAgyASCIISpace(line)
	if !strings.HasPrefix(t, "──") || !strings.HasSuffix(t, "──") {
		return false
	}
	w, d, ok := agyDividerMetrics(t)
	if !ok || w < 12 {
		return false
	}
	return d >= (w*60)/100
}

func isAgyDivider(line string) bool {
	return isAgyPlainRule(line) || isAgyContextDivider(line) || isAgyThemedDivider(line)
}

func isAgyModalHardLine(line string) bool {
	if agyCol0AssistantRe.MatchString(line) ||
		agyFooterOptionLineRe.MatchString(line) ||
		agyFooterCheckboxLineRe.MatchString(line) ||
		agyQuestionHeaderRe.MatchString(line) {
		return true
	}
	low := strings.ToLower(line)
	for _, p := range agyModalHardPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

func isAgyPickerHardCloseLine(line string) bool {
	low := strings.ToLower(line)
	for _, p := range agyPickerClosePhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

func isAgyModalExclusionLine(line string) bool {
	if isAgyModalHardLine(line) || isAgyPickerHardCloseLine(line) {
		return true
	}
	return strings.Contains(line, "↑/↓")
}

func agyHasCol0Chevron(line string) bool {
	return agyCol0ChevronRe.MatchString(line)
}

func isAgyBoxAuxHeader(line string) bool {
	if trimAgyASCIISpace(line) == "" {
		return true
	}
	return agyAuxMoreLinesRe.MatchString(line) || agyAuxAttachRe.MatchString(line) || agyAuxInterruptedRe.MatchString(line)
}

func isAgyFeedbackSurveyLineExcluded(line string) bool {
	if agyFooterOptionLineRe.MatchString(line) ||
		agyFooterCheckboxLineRe.MatchString(line) ||
		agyQuestionHeaderRe.MatchString(line) ||
		isAgyPickerHardCloseLine(line) ||
		strings.Contains(line, "↑/↓") ||
		agyWorkingCancelRe.MatchString(line) ||
		(agyHasCol0Chevron(line) && trimAgyASCIISpace(line) != ":") {
		return true
	}
	low := strings.ToLower(line)
	for _, p := range agyModalHardPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

var agySurveyBlockerPhrases = []string{
	"viewing subagent",
	"esc to return",
	"ctrl+o to return",
	"transcript · (",
	"prev/next prompt",
	"do you trust",
	"sign in with google",
	"authentication required",
	"run agy login",
}

var agySurveyFooterRejectPhrases = []string{
	"esc to return",
	"ctrl+o to return",
	"esc to close",
	"esc close",
	"esc back",
	"esc to dismiss",
	"esc skip",
	"transcript · (",
}

func isAgySurveyBlockerLine(line string) bool {
	low := strings.ToLower(line)
	for _, p := range agySurveyBlockerPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

func isAgySurveyFooterRejectLine(line string) bool {
	low := strings.ToLower(line)
	for _, p := range agySurveyFooterRejectPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

const agySurveyCanonicalSqueezed = "how'sthecliexperiencesofar?helpusimprove:[1]good[2]fine[3]bad[0]skip"

func agySurveySqueeze(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// agyFeedbackSurveyFooterStart reports whether plainLines (when no PromptModel
// box is present) ends with agy 1.6.1's idle ProactiveFeedbackModel view
// ("How's the CLI experience so far? Help us improve:" + "[1] Good ... [0] Skip")
// directly above an optional status/ActiveItems footer, with no "esc to cancel"
// working footer, no top-level non-main-convo view markers, and no
// approval/question/picker modal exclusion lines.
// Kept in strict 3-way parity with agyBoxPipe and corrald's screen_helpers.go.
func agyFeedbackSurveyFooterStart(plainLines []string) (footerStart int, ok bool) {
	n := len(plainLines)
	if n < 2 {
		return 0, false
	}
	scanStart := max(0, n-50)
	for i := scanStart; i < n; i++ {
		if isAgySurveyBlockerLine(plainLines[i]) {
			return 0, false
		}
	}
	end := n - 1
	skipped := 0
	for end >= 0 && skipped < 16 {
		l := plainLines[end]
		if trimAgyASCIISpace(l) == "" {
			end--
			continue
		}
		if agyWorkingCancelRe.MatchString(l) || isAgySurveyFooterRejectLine(l) {
			return 0, false
		}
		if isAgyActiveFooterLine(l) {
			end--
			skipped++
			continue
		}
		break
	}
	if end < 0 {
		return 0, false
	}
	footerStart = end + 1
	nb := 0
	acc := ""
	for i := end; i >= 0 && nb < 10; i-- {
		l := plainLines[i]
		if trimAgyASCIISpace(l) == "" {
			continue
		}
		if agyCol0AssistantRe.MatchString(l) {
			break
		}
		if isAgyFeedbackSurveyLineExcluded(l) {
			return 0, false
		}
		bsq := agySurveySqueeze(l)
		if bsq == "" {
			continue
		}
		acc = bsq + acc
		nb++
		if len(acc) > len(agySurveyCanonicalSqueezed) || !strings.HasSuffix(agySurveyCanonicalSqueezed, acc) {
			return 0, false
		}
		if acc == agySurveyCanonicalSqueezed {
			return footerStart, true
		}
	}
	return 0, false
}

func agyScreenShowsFeedbackSurvey(plainLines []string) bool {
	_, ok := agyFeedbackSurveyFooterStart(plainLines)
	return ok
}

func isAgyActiveFooterLine(line string) bool {
	if trimAgyASCIISpace(line) == "" {
		return true
	}
	if agyFooterOptionLineRe.MatchString(line) ||
		agyFooterCheckboxLineRe.MatchString(line) ||
		agyQuestionHeaderRe.MatchString(line) ||
		isAgyPickerHardCloseLine(line) ||
		strings.Contains(line, "↑/↓") {
		return false
	}
	low := strings.ToLower(line)
	for _, p := range agyModalHardPhrases {
		if strings.Contains(low, p) {
			return false
		}
	}
	if isAgyDivider(line) {
		return true
	}
	return agyFooterStatusRe.MatchString(line) || agyActiveItemRowRe.MatchString(line) || agyActiveSummaryRe.MatchString(line)
}

// splitAgyScreenLines normalizes NUL/CR, splits raw into lines first, and then
// splitAgyScreenLines normalizes NUL/CR, strips any leading CORRAL_PCOLS header
// and trailing newlines, splits raw into lines first, and then strips ANSI SGR
// (including colon-separated parameters) per line so rawLines and plainLines
// are always 1:1 aligned and match shell $(...) captures on >=120-line screens.
func splitAgyScreenLines(raw string) (rawLines, plainLines []string) {
	body, _ := unwrapAgyScreenColsStr(raw)
	clean := strings.TrimRight(strings.NewReplacer("\x00", "", "\r", "").Replace(body), "\n")
	rawLines = strings.Split(clean, "\n")
	plainLines = make([]string, len(rawLines))
	for i, l := range rawLines {
		plainLines[i] = trimRightAgyASCIISpace(panelSGR.ReplaceAllString(l, ""))
	}
	return rawLines, plainLines
}

// agyBoxPromptLine finds the column-0 prompt line (">", "!", or ":") inside
// lines[top+1 : bot], skipping optional auxiliary header lines ("↑ N more
// lines", "📎 ...", "⎿ Interrupted", "⎿ Compaction cancelled").
func agyBoxPromptLine(lines []string, top, bot int) (int, bool) {
	for i := top + 1; i < bot; i++ {
		if isAgyBoxAuxHeader(lines[i]) {
			continue
		}
		if agyHasCol0Chevron(lines[i]) {
			return i, true
		}
		return 0, false
	}
	return 0, false
}

func agyBoxSpanHasUserDraft(rawLines, plainLines []string, promptIdx, bot int) bool {
	if rawLines == nil {
		chev := plainLines[promptIdx][0]
		var parts []string
		for i := promptIdx; i < bot; i++ {
			var t string
			if i == promptIdx {
				if len(plainLines[i]) > 1 {
					t = trimAgyASCIISpace(plainLines[i][1:])
				}
			} else {
				t = trimAgyASCIISpace(plainLines[i])
			}
			if t != "" {
				parts = append(parts, t)
			}
		}
		joined := strings.Join(parts, " ")
		if joined == "" {
			return false
		}
		if chev == '>' && agyPlaceholder.MatchString(joined) {
			return false
		}
		return true
	}
	for i := promptIdx; i < bot; i++ {
		var t string
		if i == promptIdx {
			if len(plainLines[i]) > 1 {
				t = trimAgyASCIISpace(plainLines[i][1:])
			}
		} else {
			t = trimAgyASCIISpace(plainLines[i])
		}
		if t != "" && !agyLineAllGrey(rawLines[i], i == promptIdx) {
			return true
		}
	}
	return false
}

// agyPlaceholder: grey hint lines agy shows inside an empty input box across
// its modes (auto, accept-edits, plan, default). Used ONLY on plain-text
// (non-ANSI) fallbacks such as agyIdleInput; ANSI-coloured checks
// (agyIdleInputColor / agyDraftText) rely exclusively on ANSI grey styling and
// never strip plain-text placeholder phrases from user drafts.
var agyPlaceholder = regexp.MustCompile(`^(?:Auto mode:|Accept[- ]edits(?: mode)?:|Plan mode:|Manual mode:|Default mode:|Type (?:a|your) message|Ask anything|Press |Send a message|\s*$)`)

// agyIdleInput checks that agy's input box (two horizontal rules enclosing
// "> ...") is visible at the foot of a plain screen and holds no user draft.
// Returns errAgyAsks when a prompt/question replaces the box, errAgyPicker
// when an interactive slash panel is open, errDraft when the box holds typed
// text, errAgyModePrompt when empty in "!" or ":" mode, or errScreen when the
// layout is unrecognized.
func agyIdleInput(screen string) error {
	return agyIdleInputWithCols(screen, 0)
}

func agyIdleInputWithCols(screen string, paneCols int) error {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	_, plainLines := splitAgyScreenLines(body)
	_, bot, promptIdx, ok := agyBoxBoundsWithPromptCols(nil, plainLines, paneCols)
	if !ok {
		if agyScreenShowsFeedbackSurvey(plainLines) {
			return errAgyModePrompt
		}
		return agyNotBoxedErr(plainLines)
	}
	chev := plainLines[promptIdx][0]
	var parts []string
	for i := promptIdx; i < bot; i++ {
		t := trimAgyASCIISpace(plainLines[i])
		if i == promptIdx {
			t = trimAgyASCIISpace(plainLines[i][1:])
		}
		if t != "" {
			parts = append(parts, t)
		}
	}
	joined := strings.Join(parts, " ")
	if joined != "" && (chev != '>' || !agyPlaceholder.MatchString(joined)) {
		return errDraft
	}
	if chev != '>' {
		return errAgyModePrompt
	}
	return nil
}

// agyIdleInputColor checks an ANSI-coloured agy screen: only grey/dim text
// inside the input box (SGR 2, 90, 38;5;8/240..250, colon SGR, or
// low-saturation truecolor grey) counts as empty. Non-grey text is ALWAYS
// treated as a real user draft (errDraft), even if its literal words happen to
// match a placeholder phrase — never falling back to plain-text prefix matching.
func agyIdleInputColor(ansiScreen string) error {
	return agyIdleInputColorWithCols(ansiScreen, 0)
}

func agyIdleInputColorWithCols(ansiScreen string, paneCols int) error {
	body, hdrCols := unwrapAgyScreenColsStr(ansiScreen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	_, bot, promptIdx, ok := agyBoxBoundsWithPromptCols(rawLines, plainLines, paneCols)
	if !ok {
		if agyScreenShowsFeedbackSurvey(plainLines) {
			return errAgyModePrompt
		}
		return agyNotBoxedErr(plainLines)
	}
	chev := plainLines[promptIdx][0]
	if agyBoxSpanHasUserDraft(rawLines, plainLines, promptIdx, bot) {
		return errDraft
	}
	if chev != '>' {
		return errAgyModePrompt
	}
	return nil
}

// agyDraftText extracts recognizable non-grey unsent draft text from agy's
// ANSI-coloured input box. Returns ok=false when the box is absent, empty, or
// contains only grey/dim placeholder/suggestion text. Never strips plain-text
// placeholder strings when styled as non-grey user input.
func agyDraftText(colorScr string) (string, bool) {
	return agyDraftTextWithCols(colorScr, 0)
}

func agyDraftTextWithCols(colorScr string, paneCols int) (string, bool) {
	body, hdrCols := unwrapAgyScreenColsStr(colorScr)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	_, bot, promptIdx, ok := agyBoxBoundsWithPromptCols(rawLines, plainLines, paneCols)
	if !ok {
		return "", false
	}
	chev := plainLines[promptIdx][0]
	allGrey := true
	var parts []string
	for i := promptIdx; i < bot; i++ {
		if i == promptIdx {
			after := trimAgyASCIISpace(plainLines[i][1:])
			if after != "" {
				if !agyLineAllGrey(rawLines[i], true) {
					allGrey = false
				}
				if chev == '>' {
					parts = append(parts, after)
				} else {
					parts = append(parts, trimAgyASCIISpace(plainLines[i]))
				}
			}
			continue
		}
		t := trimAgyASCIISpace(plainLines[i])
		if t != "" {
			parts = append(parts, t)
			if !agyLineAllGrey(rawLines[i], false) {
				allGrey = false
			}
		}
	}
	if len(parts) == 0 || allGrey {
		return "", false
	}
	return strings.Join(parts, " "), true
}

func agyNotBoxedErr(lines []string) error {
	// Anchor strictly at the bottom of the screen: skip only contiguous
	// trailing blank lines, status bars, and ActiveItemsModel task/subagent
	// rows (bounded at 32 lines), then inspect at most 12 non-blank lines
	// immediately above that anchor so stale scrollback can never trigger a
	// false "waiting for you" popup.
	end := len(lines) - 1
	skipped := 0
	for end >= 0 && skipped < 32 {
		if strings.TrimSpace(lines[end]) == "" {
			end--
			continue
		}
		if isAgyActiveFooterLine(lines[end]) {
			end--
			skipped++
			continue
		}
		break
	}
	var tail []string
	for i := end; i >= 0 && len(tail) < 12; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		tail = append(tail, lines[i])
	}
	if len(tail) == 0 {
		return errScreen
	}
	// Restore top-to-bottom order for line-anchored patterns.
	for l, r := 0, len(tail)-1; l < r; l, r = l+1, r-1 {
		tail[l], tail[r] = tail[r], tail[l]
	}
	foot := strings.Join(tail, "\n")
	lowFoot := strings.ToLower(foot)
	// 1. Explicit approval, trust, or ask_question prompts always win.
	for _, w := range agyStrongAsking {
		if strings.Contains(lowFoot, w) {
			return errAgyAsks
		}
	}
	if strings.Contains(lowFoot, "allow once") &&
		(strings.Contains(lowFoot, "allow always") || strings.Contains(lowFoot, "deny") || strings.Contains(lowFoot, "reject") || strings.Contains(lowFoot, "confirm") || strings.Contains(lowFoot, "skip")) {
		return errAgyAsks
	}
	if agyQuestionHeaderRe.MatchString(foot) {
		return errAgyAsks
	}
	// 2. Non-approval interactive slash pickers (/model, /usage, /tasks,
	//    /rewind, /resume, /effort, /permissions, /mcp, /hooks) MUST be
	//    classified as errAgyPicker before weak navigation/cursor checks.
	if agyFooterLooksLikePicker(tail) {
		return errAgyPicker
	}
	// 3. Fallback prompt checks (e.g. tall permission command whose header
	//    scrolled out, leaving only "> 1. Yes, allow" + "esc to cancel").
	for _, w := range agyWeakAsking {
		if strings.Contains(lowFoot, w) {
			return errAgyAsks
		}
	}
	if agyChoiceCursorRe.MatchString(foot) {
		return errAgyAsks
	}
	return errScreen
}

func agyFooterLooksLikePicker(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	// Check the bottom-most few lines of the anchored region for interactive
	// slash-panel keybinding hints while excluding plain "esc to cancel"
	// working footers and the non-blocking CLI experience feedback strip.
	start := max(0, len(tail)-4)
	hasNav := false
	hasEsc := false
	for _, l := range tail[start:] {
		t := strings.TrimSpace(l)
		if t == "" || agyWorkingCancelRe.MatchString(t) {
			continue
		}
		if agyPickerEscCloseRe.MatchString(t) {
			return true
		}
		if agyPickerNavRe.MatchString(t) {
			hasNav = true
		}
		if agyPickerEscWordRe.MatchString(t) {
			hasEsc = true
		}
	}
	return hasNav && hasEsc
}

// agyScreenAsks reports whether an Antigravity CLI screen is currently showing
// a permission confirmation, question, or trust dialog in place of its input box.
func agyScreenAsks(screen string) bool {
	return agyScreenAsksWithCols(screen, 0)
}

func agyScreenAsksWithCols(screen string, paneCols int) bool {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	_, lines := splitAgyScreenLines(body)
	if _, _, _, ok := agyBoxBoundsWithPromptCols(nil, lines, paneCols); ok {
		return false
	}
	if agyScreenShowsFeedbackSurvey(lines) {
		return false
	}
	return errors.Is(agyNotBoxedErr(lines), errAgyAsks)
}

func isAgyGreyRGB(r, g, b int) bool {
	if r < 0 || r > 255 || g < 0 || g > 255 || b < 0 || b > 255 {
		return false
	}
	mn := min(r, min(g, b))
	mx := max(r, max(g, b))
	if mx-mn > 24 {
		return false
	}
	lum := (r + g + b) / 3
	return lum >= 70 && lum <= 195
}

func isAgyGrey256(n int) bool {
	return n == 8 || (n >= 240 && n <= 250)
}

// agyLineAllGrey reports whether every visible non-whitespace character in
// line (after the leading ">" when firstLine is true) is styled dim or grey
// (SGR 2, 90, 38;5;8/240..250, colon-separated 38:5:... / 38:2:..., or
// 24-bit truecolor low-saturation grey — how agy renders placeholders and
// suggestions).
func agyLineAllGrey(line string, firstLine bool) bool {
	dim, fgGrey, fgOther := false, false, false
	pastPrompt := !firstLine
	for len(line) > 0 {
		if loc := panelSGR.FindStringIndex(line); loc != nil && loc[0] == 0 {
			body := strings.TrimSuffix(strings.TrimPrefix(line[:loc[1]], "\x1b["), "m")
			params := strings.Split(body, ";")
			for i := 0; i < len(params); i++ {
				p := params[i]
				if strings.ContainsRune(p, ':') {
					sub := strings.Split(p, ":")
					switch sub[0] {
					case "38":
						if len(sub) >= 3 && sub[1] == "5" {
							if n, err := strconv.Atoi(sub[2]); err == nil && isAgyGrey256(n) {
								fgGrey, fgOther = true, false
							} else {
								fgGrey, fgOther = false, true
							}
						} else if len(sub) >= 5 && sub[1] == "2" {
							off := 2
							if len(sub) >= 6 {
								off = 3 // ISO-8613-6 colorspace ID slot: 38:2:<cs>:R:G:B
							}
							r, err1 := strconv.Atoi(sub[off])
							g, err2 := strconv.Atoi(sub[off+1])
							b, err3 := strconv.Atoi(sub[off+2])
							if err1 == nil && err2 == nil && err3 == nil && isAgyGreyRGB(r, g, b) {
								fgGrey, fgOther = true, false
							} else {
								fgGrey, fgOther = false, true
							}
						}
					case "39":
						fgGrey, fgOther = false, false
					}
					continue
				}
				switch p {
				case "", "0":
					dim, fgGrey, fgOther = false, false, false
				case "2":
					dim = true
				case "22":
					dim = false
				case "90":
					fgGrey, fgOther = true, false
				case "39":
					fgGrey, fgOther = false, false
				case "38":
					if i+2 < len(params) && params[i+1] == "5" {
						if n, err := strconv.Atoi(params[i+2]); err == nil && isAgyGrey256(n) {
							fgGrey, fgOther = true, false
						} else {
							fgGrey, fgOther = false, true
						}
						i += 2
					} else if i+4 < len(params) && params[i+1] == "2" {
						r, err1 := strconv.Atoi(params[i+2])
						g, err2 := strconv.Atoi(params[i+3])
						b, err3 := strconv.Atoi(params[i+4])
						if err1 == nil && err2 == nil && err3 == nil && isAgyGreyRGB(r, g, b) {
							fgGrey, fgOther = true, false
						} else {
							fgGrey, fgOther = false, true
						}
						i += 4
					}
				case "30", "31", "32", "33", "34", "35", "36", "37", "91", "92", "93", "94", "95", "96", "97":
					fgGrey, fgOther = false, true
				}
			}
			line = line[loc[1]:]
			continue
		}
		r, size := utf8.DecodeRuneInString(line)
		line = line[size:]
		if !pastPrompt {
			if r == '>' || r == '!' || r == ':' {
				pastPrompt = true
				continue
			}
			return false
		}
		if isAgyASCIISpace(r) {
			continue
		}
		if !fgGrey && !(dim && !fgOther) {
			return false
		}
	}
	return pastPrompt
}

// agyBoxBounds finds the top and bottom horizontal rules enclosing agy's
// input box near the bottom of the screen (plain-text fallback: rawLines=nil
// enables known placeholder recognition when ANSI SGR is unavailable).
func agyBoxBounds(lines []string) (top, bot int, ok bool) {
	top, bot, _, ok = agyBoxBoundsWithPromptCols(nil, lines, 0)
	return top, bot, ok
}

// agyBoxBoundsWithPromptCols locates agy's active PromptModel input box using
// column-width-aware full-width divider matching, strict adjacent-divider
// pairing (never crossing an internal full-width divider to swallow
// ActiveItemsModel), and negative modal exclusion with an explicit exception
// for SuggestionModel autocomplete menus ("tab complete" + non-empty draft).
func agyBoxBoundsWithPromptCols(rawLines, plainLines []string, paneCols int) (top, bot, promptIdx int, ok bool) {
	n := len(plainLines)
	if n < 3 {
		return 0, 0, 0, false
	}
	maxPlainCols := 0
	if paneCols < 12 {
		winStart := max(0, n-120)
		for i := winStart; i < n; i++ {
			if isAgyPlainRule(plainLines[i]) {
				if w, _, valid := agyDividerMetrics(trimRightAgyASCIISpace(plainLines[i])); valid && w > maxPlainCols {
					maxPlainCols = w
				}
			}
		}
	}
	isCandDiv := func(line string) bool {
		if !isAgyDivider(line) {
			return false
		}
		w, _, valid := agyDividerMetrics(trimRightAgyASCIISpace(line))
		if !valid {
			return false
		}
		if paneCols >= 12 {
			return w == paneCols
		}
		if !isAgyPlainRule(line) {
			return true
		}
		return maxPlainCols >= 12 && w == maxPlainCols
	}

	candBot := -1
	footerNonBlank := 0
	hasTabComplete := false
	hasUpDown := false
	for i := n - 1; i >= 0; i-- {
		l := plainLines[i]
		if trimAgyASCIISpace(l) == "" {
			continue
		}
		if isCandDiv(l) {
			candBot = i
			break
		}
		if agyHasCol0Chevron(l) {
			return 0, 0, 0, false
		}
		footerNonBlank++
		if footerNonBlank > agyBoxMaxFooterScan {
			return 0, 0, 0, false
		}
		if isAgyModalHardLine(l) || isAgyPickerHardCloseLine(l) {
			return 0, 0, 0, false
		}
		if strings.Contains(l, "↑/↓") {
			hasUpDown = true
		}
		if strings.Contains(strings.ToLower(l), "tab complete") {
			hasTabComplete = true
		}
	}
	if candBot < 2 {
		return 0, 0, 0, false
	}
	if hasUpDown && !hasTabComplete {
		return 0, 0, 0, false
	}
	isAutocomplete := hasTabComplete
	if isAutocomplete {
		if footerNonBlank > agyBoxMaxAutocompleteLines {
			return 0, 0, 0, false
		}
	} else if footerNonBlank > agyBoxMaxFooterLines {
		return 0, 0, 0, false
	}

	for shift := 0; shift <= agyBoxMaxShifts; shift++ {
		r := -1
		for i := candBot - 1; i >= 0 && candBot-i <= agyBoxMaxHeight; i-- {
			if isCandDiv(plainLines[i]) {
				r = i
				break
			}
		}
		if r < 0 || candBot-r < 2 {
			return 0, 0, 0, false
		}
		if pi, found := agyBoxPromptLine(plainLines, r, candBot); found {
			if isAutocomplete && !agyBoxSpanHasUserDraft(rawLines, plainLines, pi, candBot) {
				return 0, 0, 0, false
			}
			return r, candBot, pi, true
		}
		if shift == agyBoxMaxShifts {
			return 0, 0, 0, false
		}
		for k := r + 1; k < candBot; k++ {
			lk := plainLines[k]
			if trimAgyASCIISpace(lk) == "" {
				continue
			}
			if isAgyModalExclusionLine(lk) || agyHasCol0Chevron(lk) {
				return 0, 0, 0, false
			}
		}
		candBot = r
	}
	return 0, 0, 0, false
}

// agyBox returns the normalized lines of agy's input box (from its top rule
// through its bottom rule, ANSI stripped and trailing spaces trimmed), matching
// agyBoxPipe on the host and corrald's agyBox byte-for-byte.
func agyBox(raw []byte) (box []string, ok bool) {
	return agyBoxWithCols(raw, 0)
}

func agyBoxWithCols(raw []byte, paneCols int) (box []string, ok bool) {
	body, hdrCols := unwrapAgyScreenColsStr(string(raw))
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	top, bot, promptIdx, ok := agyBoxBoundsWithPromptCols(rawLines, plainLines, paneCols)
	if !ok {
		if agyScreenShowsFeedbackSurvey(plainLines) {
			return []string{agyCanonicalTopRule, "?", agyCanonicalTopRule}, true
		}
		return nil, false
	}
	out := make([]string, bot-top+1)
	if !isAgyPlainRule(plainLines[top]) {
		out[0] = agyCanonicalTopRule
	} else {
		out[0] = plainLines[top]
	}
	for i := top + 1; i < promptIdx; i++ {
		out[i-top] = plainLines[i]
	}
	chev := plainLines[promptIdx][0]
	for i := promptIdx; i < bot; i++ {
		t := trimAgyASCIISpace(plainLines[i])
		if i == promptIdx {
			t = trimAgyASCIISpace(plainLines[i][1:])
		}
		if t == "" || agyLineAllGrey(rawLines[i], i == promptIdx) {
			if i == promptIdx {
				out[i-top] = string(chev)
			} else {
				out[i-top] = ""
			}
		} else {
			out[i-top] = plainLines[i]
		}
	}
	if !isAgyPlainRule(plainLines[bot]) {
		out[bot-top] = agyCanonicalTopRule
	} else {
		out[bot-top] = plainLines[bot]
	}
	return out, true
}

func agyBoxDigest(raw []byte) (string, bool) {
	return agyBoxDigestWithCols(raw, 0)
}

func agyBoxDigestWithCols(raw []byte, paneCols int) (string, bool) {
	box, ok := agyBoxWithCols(raw, paneCols)
	if !ok {
		return "", false
	}
	sum := sha256.Sum256([]byte(strings.Join(box, "\n") + "\n"))
	return hex.EncodeToString(sum[:]), true
}

// agyBoxChevron returns the column-0 prompt character ('>', '!', ':', or '?'
// for the virtual ProactiveFeedbackModel box) of an extracted agy box, or 0 if
// invalid.
func agyBoxChevron(box []string) byte {
	if isAgyVirtualSurveyBox(box) {
		return '?'
	}
	if len(box) < 3 {
		return 0
	}
	pi, ok := agyBoxPromptLine(box, 0, len(box)-1)
	if !ok || len(box[pi]) == 0 {
		return 0
	}
	return box[pi][0]
}

// agyBoxHasText reports whether an extracted agy box holds any non-whitespace
// characters after its column-0 prompt chevron (ignoring auxiliary header lines).
func agyBoxHasText(box []string) bool {
	if len(box) < 3 {
		return false
	}
	pi, ok := agyBoxPromptLine(box, 0, len(box)-1)
	if !ok {
		return false
	}
	for i := pi; i < len(box)-1; i++ {
		t := trimAgyASCIISpace(box[i])
		if i == pi {
			t = trimAgyASCIISpace(box[i][1:])
		}
		if t != "" {
			return true
		}
	}
	return false
}

// agyModeOnScreen reads agy's active execution mode from the status bar below
// its input box: "auto", "plan", "acceptEdits", or "default" when the input
// box is present with no mode prefix; "" when the input box is absent.
var agyModeRe = regexp.MustCompile(`(?:^|\s{2,})(auto|plan|accept[- ]edits)\s+·`)

func agyModeOnScreen(screen string) string {
	return agyModeOnScreenWithCols(screen, 0)
}

func agyModeOnScreenWithCols(screen string, paneCols int) string {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	_, lines := splitAgyScreenLines(body)
	_, bot, _, ok := agyBoxBoundsWithPromptCols(nil, lines, paneCols)
	if !ok {
		footerStart, isSurvey := agyFeedbackSurveyFooterStart(lines)
		if !isSurvey {
			return ""
		}
		bot = footerStart - 1
	}
	for i := bot + 1; i < len(lines); i++ {
		if m := agyModeRe.FindStringSubmatch(lines[i]); m != nil {
			switch m[1] {
			case "auto":
				return "auto"
			case "plan":
				return "plan"
			case "accept-edits", "accept edits":
				return "acceptEdits"
			}
		}
	}
	return "default"
}

// agyInputText returns the trimmed text inside agy's normal ">" input box
// (without its leading ">" or auxiliary header lines), or ok=false when the
// input box is not visible or is in "!" Bash mode / ":" search mode.
func agyInputText(screen string) (string, bool) {
	return agyInputTextWithCols(screen, 0)
}

func agyInputTextWithCols(screen string, paneCols int) (string, bool) {
	box, ok := agyBoxWithCols([]byte(screen), paneCols)
	if !ok || len(box) < 3 {
		return "", false
	}
	if agyBoxChevron(box) != '>' {
		return "", false
	}
	pi, found := agyBoxPromptLine(box, 0, len(box)-1)
	if !found {
		return "", false
	}
	var parts []string
	for i := pi; i < len(box)-1; i++ {
		t := trimAgyASCIISpace(box[i])
		if i == pi {
			t = trimAgyASCIISpace(box[i][1:])
		}
		if t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " "), true
}

// agyInInput reports whether a sent message is still sitting in agy's input
// box (for sent-missing diagnosis).
func agyInInput(screen, text string) (waiting, known bool) {
	return agyInInputWithCols(screen, text, 0)
}

func agyInInputWithCols(screen, text string, paneCols int) (waiting, known bool) {
	in, ok := agyInputTextWithCols(screen, paneCols)
	if !ok {
		return false, false
	}
	want := strings.Join(strings.Fields(text), " ")
	if want == "" {
		return false, true
	}
	if in == "" || agyPlaceholder.MatchString(in) {
		return false, true
	}
	got := strings.Join(strings.Fields(in), " ")
	head := want
	if len(head) > 24 {
		head = head[:24]
	}
	return strings.Contains(got, head), true
}

// agyTypedWhole reports whether agy's input box currently begins with the
// message that was sent (safe to re-press Enter).
func agyTypedWhole(screen, text string) bool {
	return agyTypedWholeWithCols(screen, text, 0)
}

func agyTypedWholeWithCols(screen, text string, paneCols int) bool {
	in, ok := agyInputTextWithCols(screen, paneCols)
	if !ok {
		return false
	}
	want := strings.Join(strings.Fields(text), " ")
	got := strings.Join(strings.Fields(in), " ")
	if want == "" || got == "" || agyPlaceholder.MatchString(got) {
		return false
	}
	head := want
	if len(head) > 32 {
		head = head[:32]
	}
	return strings.HasPrefix(got, head)
}

// agyBoxPipe: agyBoxWithCols on the host, accepting ANSI-coloured screen input
// (and optional pane column width via env `pcols`, defaulting to 0) and
// printing the exact same normalized lines whose SHA-256 equals
// agyBoxDigestWithCols. Kept in strict byte-for-byte parity with Go
// agyBoxWithCols and corrald's agyBoxWithCols:
//   - Column-width-aware full-width dividers (plain / context / themed).
//   - Adjacent-divider pairing with up to 2 upward shifts (never crossing an
//     internal divider to swallow ActiveItemsModel).
//   - Negative modal exclusion with SuggestionModel autocomplete pass-through
//     ("tab complete" + confirmed non-empty draft).
//   - Both top and bottom non-plain dividers normalized to 12 box-drawing dashes.
//   - Three-state column-0 prompt chevron (">", "!", ":"), all-grey lines
//     normalized to the bare chevron or "".
//
// UTF-8 bytes of "─" (U+2500) are \342\224\200 (12 repeats = 36 bytes).
const agyBoxPipe = `tr -d '\000\r' | LC_ALL=C awk -v cols="${pcols:-0}" '
BEGIN {
  for (i = 0; i < 256; i++) ord[sprintf("%c", i)] = i
}
function strip_sgr(s,  p) {
  p = s
  gsub(/\033\[[0-9;:]*m/, "", p)
  sub(/[ 	]+$/, "", p)
  return p
}
function cp_width(cp) {
  if (cp < 32 || cp == 127) return -1
  if ((cp >= 768 && cp <= 879) || (cp >= 8203 && cp <= 8205) || (cp >= 65024 && cp <= 65039)) return 0
  if (cp >= 65536) return 2
  if ((cp >= 4352 && cp <= 4447) || (cp >= 9001 && cp <= 9002) || (cp >= 11904 && cp <= 42191 && cp != 12351) || (cp >= 44032 && cp <= 55203) || (cp >= 63744 && cp <= 64255) || (cp >= 65040 && cp <= 65049) || (cp >= 65072 && cp <= 65135) || (cp >= 65280 && cp <= 65376) || (cp >= 65504 && cp <= 65510)) return 2
  if ((cp >= 8986 && cp <= 8987) || (cp >= 9193 && cp <= 9196) || cp == 9200 || cp == 9203 || (cp >= 9725 && cp <= 9726) || (cp >= 9748 && cp <= 9749) || (cp >= 9800 && cp <= 9811) || cp == 9855 || cp == 9875 || cp == 9889 || (cp >= 9898 && cp <= 9899) || (cp >= 9917 && cp <= 9918) || (cp >= 9924 && cp <= 9925) || cp == 9934 || cp == 9940 || cp == 9962 || (cp >= 9970 && cp <= 9971) || cp == 9973 || cp == 9978 || cp == 9981 || cp == 9989 || (cp >= 9994 && cp <= 9995) || cp == 10024 || cp == 10060 || cp == 10062 || (cp >= 10067 && cp <= 10069) || cp == 10071 || (cp >= 10133 && cp <= 10135) || cp == 10160 || cp == 10175 || (cp >= 11035 && cp <= 11036) || cp == 11088 || cp == 11093) return 2
  return 1
}
function div_metrics(s,  i, n, b1, b2, b3, b4, cp, cw) {
  div_w = 0; div_d = 0
  n = length(s)
  if (n == 0) return 0
  i = 1
  while (i <= n) {
    b1 = ord[substr(s, i, 1)]
    if (b1 < 128) {
      cp = b1; i++
    } else if (b1 >= 192 && b1 < 224 && i + 1 <= n) {
      b2 = ord[substr(s, i + 1, 1)]
      cp = (b1 - 192) * 64 + (b2 - 128); i += 2
    } else if (b1 >= 224 && b1 < 240 && i + 2 <= n) {
      b2 = ord[substr(s, i + 1, 1)]
      b3 = ord[substr(s, i + 2, 1)]
      cp = (b1 - 224) * 4096 + (b2 - 128) * 64 + (b3 - 128); i += 3
    } else if (b1 >= 240 && b1 < 248 && i + 3 <= n) {
      b2 = ord[substr(s, i + 1, 1)]
      b3 = ord[substr(s, i + 2, 1)]
      b4 = ord[substr(s, i + 3, 1)]
      cp = (b1 - 240) * 262144 + (b2 - 128) * 4096 + (b3 - 128) * 64 + (b4 - 128); i += 4
    } else {
      cp = 65533; i++
    }
    cw = cp_width(cp)
    if (cw < 0) return 0
    if (cp == 9472) div_d++
    div_w += cw
  }
  return 1
}
function is_plain_rule(s) {
  if (!div_metrics(s)) return 0
  return (div_w == div_d && div_d >= 12)
}
function is_ctx_div(s) {
  if (s ~ /^(\342\224\200)(\342\224\200)+[ 	]+[0-9][0-9]?[0-9]?%([ 	]*\302\267[ 	]*[0-9]+(\.[0-9]+)?[kKmM]?\/[0-9]+(\.[0-9]+)?[kKmM]?)?([ 	]+ctx)?[ 	]+(\342\224\200)(\342\224\200)+$/) return 1
  if (s ~ /^(\342\224\200)(\342\224\200)+[ 	]+ctx[ 	]+[0-9][0-9]?[0-9]?%([ 	]*\302\267[ 	]*[0-9]+(\.[0-9]+)?[kKmM]?\/[0-9]+(\.[0-9]+)?[kKmM]?)?[ 	]+(\342\224\200)(\342\224\200)+$/) return 1
  return 0
}
function is_themed_div(s) {
  if (length(s) < 12) return 0
  if (substr(s, 1, 6) != "\342\224\200\342\224\200") return 0
  if (substr(s, length(s) - 5, 6) != "\342\224\200\342\224\200") return 0
  if (!div_metrics(s)) return 0
  if (div_w < 12) return 0
  return (div_d >= int((div_w * 60) / 100))
}
function is_div(s) {
  return is_plain_rule(s) || is_ctx_div(s) || is_themed_div(s)
}
function is_cand_div(s) {
  if (!is_div(s)) return 0
  if (!div_metrics(s)) return 0
  if (pane_cols >= 12) return (div_w == pane_cols)
  if (!is_plain_rule(s)) return 1
  return (max_plain >= 12 && div_w == max_plain)
}
function is_col0_chev(s) {
  return s ~ /^[>!:]([ 	]|$)/
}
function is_aux_hdr(s) {
  if (s ~ /^[ 	]*$/) return 1
  if (s ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) return 1
  if (s ~ /^[ 	]*((\342\226\270|\342\226\272|\342\226\266)[ 	]+)?\360\237\223\216/) return 1
  if (s ~ /^[ 	]*\342\216\277[ 	]+(Interrupted|Compaction cancelled)($|[ 	]|\302\267)/) return 1
  return 0
}
function is_modal_phrase(low) {
  return (low ~ /requesting permission|allow once|allow always|allow sandbox bypass|accept this file edit\?|allow creation of this file\?|allow access to this file\?|allow administrator elevation\?|grant requested permission\?|run this command\?|do you trust|do you want to|enter confirm|esc skip|tab amend|ctrl\+g edit\/expand|ctrl\+r review|scroll full command|your answer:|submit all/)
}
function is_opt_or_q(s, low) {
  return (s ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]/ || s ~ /^[ 	]*\[([ xX]|\342\234\223)\][ 	]/ || low ~ /^[ 	]*question[ 	]+[0-9]+\/[0-9]+/)
}
function is_picker_close(s,  low) {
  low = tolower(s)
  return (low ~ /esc (to )?close|esc back/)
}
function is_modal_excl_nb(s,  low) {
  low = tolower(s)
  return (is_opt_or_q(s, low) || is_picker_close(s) || index(s, "\342\206\221/\342\206\223") > 0 || is_modal_phrase(low))
}
function is_modal_hard(s,  low) {
  if (s ~ /^\342\227\217[ 	]/) return 1
  low = tolower(s)
  return (is_opt_or_q(s, low) || is_modal_phrase(low))
}
function is_modal_excl(s) {
  return is_modal_hard(s) || is_picker_close(s) || index(s, "\342\206\221/\342\206\223") > 0
}
function is_working_cancel(s) {
  return (tolower(s) ~ /^[ 	]*esc[ 	]+to[ 	]+cancel([^a-z0-9_]|$)/)
}
function is_active_footer(s,  low) {
  if (s ~ /^[ 	]*$/) return 1
  if (is_modal_excl_nb(s)) return 0
  if (is_div(s)) return 1
  low = tolower(s)
  if (low ~ /^[ 	]*(\? for shortcuts|esc to cancel|press up to edit queued messages|press \? for help|update available|shift\+tab)([ 	]|$)/) return 1
  if (low ~ /(^[ 	]*(auto|plan|accept[- ]edits|default)|[ 	][ 	]+(auto|plan|accept[- ]edits))[ 	]+\302\267[ 	]+/) return 1
  if (low ~ /^[ 	]*(gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*[ 	]+\302\267[ 	]+(none|low|medium|high|xhigh|max|extra)([ 	]|\302\267|$)/) return 1
  if (low ~ /^[ 	]*\302\267[ 	]*(none|low|medium|high|xhigh|max|extra)([ 	]|\302\267|$)/) return 1
  if (low ~ /(\342\232\221[ 	]*[0-9]+[ 	]+needs[ 	]+you|alt\+\[[ 	]*agents)/) return 1
  if (low ~ /^[ 	]*(\342\227\217|\342\227\220|\342\227\213|\342\227\214|\342\226\270|\342\226\272|\342\226\266)[ 	]+(\[[0-9][0-9]?:[0-9][0-9](:[0-9][0-9])?\]|.*[ 	]+(running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|[0-9]+[hms][0-9hms]*)[ 	]*$)/) return 1
  return (low ~ /^[ 	]*(\302\267[ 	]*)?[0-9]+[ 	]+(background[ 	]+tasks?|task\(s\))([^a-z0-9_]|$)/)
}
function is_survey_blocker(s,  low) {
  low = tolower(s)
  return (index(low, "viewing subagent") > 0 || index(low, "esc to return") > 0 || index(low, "ctrl+o to return") > 0 || index(low, "transcript \302\267 (") > 0 || index(low, "prev/next prompt") > 0 || index(low, "do you trust") > 0 || index(low, "sign in with google") > 0 || index(low, "authentication required") > 0 || index(low, "run agy login") > 0)
}
function is_survey_footer_reject(s,  low) {
  low = tolower(s)
  return (index(low, "esc to return") > 0 || index(low, "ctrl+o to return") > 0 || index(low, "esc to close") > 0 || index(low, "esc close") > 0 || index(low, "esc back") > 0 || index(low, "esc to dismiss") > 0 || index(low, "esc skip") > 0 || index(low, "transcript \302\267 (") > 0)
}
function is_feedback_survey(  ws, end_i, skipped, i, nb, canon, clen, acc, bsq) {
  if (NR < 2) return 0
  ws = NR - 49; if (ws < 1) ws = 1
  for (i = ws; i <= NR; i++) {
    if (is_survey_blocker(pl[i])) return 0
  }
  end_i = NR; skipped = 0
  while (end_i >= 1 && skipped < 16) {
    if (pl[end_i] ~ /^[ 	]*$/) { end_i--; continue }
    if (is_working_cancel(pl[end_i]) || is_survey_footer_reject(pl[end_i])) return 0
    if (is_active_footer(pl[end_i])) { end_i--; skipped++; continue }
    break
  }
  if (end_i < 1) return 0
  canon = "how\047sthecliexperiencesofar?helpusimprove:[1]good[2]fine[3]bad[0]skip"
  clen = length(canon)
  nb = 0; acc = ""
  for (i = end_i; i >= 1 && nb < 10; i--) {
    if (pl[i] ~ /^[ 	]*$/) continue
    if (pl[i] ~ /^\342\227\217[ 	]/) break
    if (is_modal_excl_nb(pl[i]) || is_working_cancel(pl[i]) || (is_col0_chev(pl[i]) && pl[i] !~ /^:[ 	]*$/)) return 0
    bsq = pl[i]
    gsub(/[ 	]+/, "", bsq)
    bsq = tolower(bsq)
    if (bsq == "") continue
    acc = bsq acc
    nb++
    if (length(acc) > clen || substr(canon, clen - length(acc) + 1) != acc) return 0
    if (acc == canon) return 1
  }
  return 0
}
function is_grey_256(s,  n) {
  if (s !~ /^[0-9]+$/) return 0
  n = s + 0
  return (n == 8 || (n >= 240 && n <= 250))
}
function is_grey_rgb(rs, gs, bs,  r, g, b, mn, mx, lum) {
  if (rs !~ /^[0-9]+$/ || gs !~ /^[0-9]+$/ || bs !~ /^[0-9]+$/) return 0
  r = rs + 0; g = gs + 0; b = bs + 0
  if (r < 0 || r > 255 || g < 0 || g > 255 || b < 0 || b > 255) return 0
  mn = r; if (g < mn) mn = g; if (b < mn) mn = b
  mx = r; if (g > mx) mx = g; if (b > mx) mx = b
  if (mx - mn > 24) return 0
  lum = int((r + g + b) / 3)
  return (lum >= 70 && lum <= 195)
}
function line_all_grey(raw, first,  dim, fg_grey, fg_other, past, pos, n, j, ch, body, np, params, k, p, ns, subp, off) {
  dim = 0; fg_grey = 0; fg_other = 0
  past = first ? 0 : 1
  pos = 1; n = length(raw)
  while (pos <= n) {
    if (substr(raw, pos, 2) == "\033[") {
      j = pos + 2
      while (j <= n && substr(raw, j, 1) ~ /[0-9;:]/) j++
      if (j <= n && substr(raw, j, 1) == "m") {
        body = substr(raw, pos + 2, j - pos - 2)
        np = split(body, params, ";")
        if (np == 0) { np = 1; params[1] = "" }
        for (k = 1; k <= np; k++) {
          p = params[k]
          if (index(p, ":") > 0) {
            ns = split(p, subp, ":")
            if (subp[1] == "38") {
              if (ns >= 3 && subp[2] == "5") {
                if (is_grey_256(subp[3])) { fg_grey = 1; fg_other = 0 } else { fg_grey = 0; fg_other = 1 }
              } else if (ns >= 5 && subp[2] == "2") {
                off = (ns >= 6) ? 4 : 3
                if (is_grey_rgb(subp[off], subp[off+1], subp[off+2])) { fg_grey = 1; fg_other = 0 } else { fg_grey = 0; fg_other = 1 }
              }
            } else if (subp[1] == "39") {
              fg_grey = 0; fg_other = 0
            }
            continue
          }
          if (p == "" || p == "0") { dim = 0; fg_grey = 0; fg_other = 0 }
          else if (p == "2") { dim = 1 }
          else if (p == "22") { dim = 0 }
          else if (p == "90") { fg_grey = 1; fg_other = 0 }
          else if (p == "39") { fg_grey = 0; fg_other = 0 }
          else if (p == "38") {
            if (k + 2 <= np && params[k+1] == "5") {
              if (is_grey_256(params[k+2])) { fg_grey = 1; fg_other = 0 } else { fg_grey = 0; fg_other = 1 }
              k += 2
            } else if (k + 4 <= np && params[k+1] == "2") {
              if (is_grey_rgb(params[k+2], params[k+3], params[k+4])) { fg_grey = 1; fg_other = 0 } else { fg_grey = 0; fg_other = 1 }
              k += 4
            }
          } else if (p ~ /^(3[0-7]|9[1-7])$/) {
            fg_grey = 0; fg_other = 1
          }
        }
        pos = j + 1
        continue
      }
    }
    ch = substr(raw, pos, 1); pos++
    if (!past) {
      if (ch == ">" || ch == "!" || ch == ":") { past = 1; continue }
      return 0
    }
    if (ch == " " || ch == "\t") continue
    if (!fg_grey && !(dim && !fg_other)) return 0
  }
  return past
}
function find_prompt(top, bot,  i) {
  for (i = top + 1; i < bot; i++) {
    if (is_aux_hdr(pl[i])) continue
    if (is_col0_chev(pl[i])) return i
    return 0
  }
  return 0
}
function span_has_draft(pi, bot,  i, vis) {
  for (i = pi; i < bot; i++) {
    vis = (i == pi) ? substr(pl[i], 2) : pl[i]
    gsub(/[ 	]+/, "", vis)
    if (vis != "" && !line_all_grey(raw[i], i == pi)) return 1
  }
  return 0
}
function emit_prompt_box(canon,  ws, i, cand_bot, fn, has_tab, has_ud, shift, r, pi, chev, vis, k) {
  if (NR < 3) return 0
  max_plain = 0
  if (pane_cols < 12) {
    ws = NR - 119; if (ws < 1) ws = 1
    for (i = ws; i <= NR; i++) {
      if (is_plain_rule(pl[i]) && div_w > max_plain) max_plain = div_w
    }
  }
  cand_bot = 0; fn = 0; has_tab = 0; has_ud = 0
  for (i = NR; i >= 1; i--) {
    if (pl[i] ~ /^[ 	]*$/) continue
    if (is_cand_div(pl[i])) { cand_bot = i; break }
    if (is_col0_chev(pl[i])) return 0
    fn++
    if (fn > 24) return 0
    if (is_modal_hard(pl[i]) || is_picker_close(pl[i])) return 0
    if (index(pl[i], "\342\206\221/\342\206\223") > 0) has_ud = 1
    if (index(tolower(pl[i]), "tab complete") > 0) has_tab = 1
  }
  if (cand_bot < 3) return 0
  if (has_ud && !has_tab) return 0
  if (has_tab) { if (fn > 20) return 0 } else { if (fn > 8) return 0 }

  for (shift = 0; shift <= 2; shift++) {
    r = 0
    for (i = cand_bot - 1; i >= 1 && cand_bot - i <= 88; i--) {
      if (is_cand_div(pl[i])) { r = i; break }
    }
    if (r < 1 || cand_bot - r < 2) return 0
    pi = find_prompt(r, cand_bot)
    if (pi > 0) {
      if (has_tab && !span_has_draft(pi, cand_bot)) return 0
      if (!is_plain_rule(pl[r])) print canon
      else print pl[r]
      for (i = r + 1; i < pi; i++) print pl[i]
      chev = substr(pl[pi], 1, 1)
      for (i = pi; i < cand_bot; i++) {
        vis = (i == pi) ? substr(pl[i], 2) : pl[i]
        gsub(/[ 	]+/, "", vis)
        if (vis == "" || line_all_grey(raw[i], i == pi)) {
          if (i == pi) print chev
          else print ""
        } else {
          print pl[i]
        }
      }
      if (!is_plain_rule(pl[cand_bot])) print canon
      else print pl[cand_bot]
      return 1
    }
    if (shift == 2) return 0
    for (k = r + 1; k < cand_bot; k++) {
      if (pl[k] ~ /^[ 	]*$/) continue
      if (is_modal_excl(pl[k]) || is_col0_chev(pl[k])) return 0
    }
    cand_bot = r
  }
  return 0
}
{ raw[NR] = $0; pl[NR] = strip_sgr($0) }
END {
  while (NR > 0 && raw[NR] == "") NR--
  if (NR < 2) exit
  pane_cols = (cols ~ /^[0-9]+$/) ? (cols + 0) : 0
  canon = "\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200"
  if (emit_prompt_box(canon)) exit
  if (is_feedback_survey()) {
    print canon
    print "?"
    print canon
  }
}'`

// agyBoxHasTextPipe checks whether stdout of agyBoxPipe holds any non-whitespace
// characters after its column-0 prompt chevron (ignoring auxiliary header lines).
// Exits 0 if text is present, 1 if empty. Used by the host-side abox:<digest> gate.
const agyBoxHasTextPipe = `LC_ALL=C awk '
function is_aux_hdr(s) {
  if (s ~ /^[ 	]*$/) return 1
  if (s ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) return 1
  if (s ~ /^[ 	]*((\342\226\270|\342\226\272|\342\226\266)[ 	]+)?\360\237\223\216/) return 1
  if (s ~ /^[ 	]*\342\216\277[ 	]+(Interrupted|Compaction cancelled)($|[ 	]|\302\267)/) return 1
  return 0
}
{ a[NR] = $0 }
END {
  if (NR < 3) exit 1
  pi = 0
  for (i = 2; i < NR; i++) {
    if (is_aux_hdr(a[i])) continue
    if (a[i] ~ /^[>!:]([ 	]|$)/) { pi = i; break }
    exit 1
  }
  if (!pi) exit 1
  for (i = pi; i < NR; i++) {
    t = (i == pi) ? substr(a[i], 2) : a[i]
    gsub(/[ 	]+/, "", t)
    if (t != "") exit 0
  }
  exit 1
}'`

// agyBoxMetaPipe inspects stdout of agyBoxPipe and prints "<chevron> <lines>"
// (e.g. "> 3" or "! 2") where lines includes folded "↑/↓ N more lines" counts
// (plus 2 lines of safety margin when folded lines are present) and is clamped
// to [2, 256]. Prints nothing when invalid. Used by host-side agy mode
// auto-recovery and two-stage draft clear.
const agyBoxMetaPipe = `LC_ALL=C awk '
function is_aux_hdr(s) {
  if (s ~ /^[ 	]*$/) return 1
  if (s ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) return 1
  if (s ~ /^[ 	]*((\342\226\270|\342\226\272|\342\226\266)[ 	]+)?\360\237\223\216/) return 1
  if (s ~ /^[ 	]*\342\216\277[ 	]+(Interrupted|Compaction cancelled)($|[ 	]|\302\267)/) return 1
  return 0
}
{ a[NR] = $0 }
END {
  canon = "\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200"
  if (NR == 3 && a[1] == canon && a[2] == "?" && a[3] == canon) {
    print "? 2"
    exit
  }
  if (NR < 3) exit 1
  pi = 0
  for (i = 2; i < NR; i++) {
    if (is_aux_hdr(a[i])) continue
    if (a[i] ~ /^[>!:]([ 	]|$)/) { pi = i; break }
    exit 1
  }
  if (!pi) exit 1
  n = NR - pi
  folded = 0
  for (i = 2; i < NR; i++) {
    if (a[i] ~ /^[ 	]*(\342\206\221|\342\206\223)[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) {
      t = a[i]
      sub(/^[ 	]*(\342\206\221|\342\206\223)[ 	]+/, "", t)
      sub(/[ 	]+more[ 	]+lines?[ 	]*$/, "", t)
      folded += (t + 0)
    }
  }
  if (folded > 0) n += folded + 2
  if (n < 2) n = 2
  if (n > 256) n = 256
  print substr(a[pi], 1, 1) " " n
}'`

// agyQueuedBulletRe matches queued user message lines agy renders directly
// above its input box while working, e.g.:
//
//	▸ follow-up prompt text (alt+m to send immediately)
var (
	agyQueuedBulletRe = regexp.MustCompile(`^[ \t]*[▸►▶][ \t]+(.+?)\s*$`)
	agyQueuedHintRe   = regexp.MustCompile(`\s*\(alt\+m to send immediately\)\s*$`)
)

// agyQueuedOnScreen extracts queued user messages visible on an Antigravity CLI
// pane screen so Chat Mode can render the same Queue UI as Claude Code.
func agyQueuedOnScreen(screen string) []convo.Queued {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(body), "")
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	top, _, _, boxed := agyBoxBoundsWithPromptCols(nil, lines, hdrCols)
	hasFooterHint := false
	footStart := max(0, len(lines)-10)
	if boxed && top+1 < len(lines) {
		footStart = top + 1
	}
	for i := footStart; i < len(lines); i++ {
		if strings.Contains(lines[i], "Press up to edit queued messages") || strings.Contains(lines[i], "alt+m to send immediately") {
			hasFooterHint = true
			break
		}
	}
	// Scan up to 16 lines immediately above the input box (or the bottom 20
	// lines when the box is not yet drawn).
	end := len(lines)
	if boxed {
		end = top
	}
	start := max(0, end-16)
	var out []convo.Queued
	for i := start; i < end; i++ {
		raw := lines[i]
		m := agyQueuedBulletRe.FindStringSubmatch(raw)
		if m == nil {
			continue
		}
		body := strings.TrimSpace(m[1])
		// Exclude collapsed attachment lines ("▸ 📎 1 image(s) (277 KB) (ctrl+o to expand)").
		if strings.Contains(body, "(ctrl+o to expand)") || strings.HasPrefix(body, "📎") {
			continue
		}
		hasInlineHint := agyQueuedHintRe.MatchString(body)
		if !hasInlineHint && !hasFooterHint {
			continue
		}
		text := strings.TrimSpace(agyQueuedHintRe.ReplaceAllString(body, ""))
		if text == "" {
			continue
		}
		out = append(out, convo.Queued{Text: text})
		if len(out) >= 16 {
			break
		}
	}
	return out
}

// agyWaits checks whether an Antigravity CLI pane is currently waiting on a
// permission prompt, question, or trust dialog — and in the same ~1ms read
// captures any queued messages visible above agy's input box. Cached on st
// for convoTitleTTL (2s) and invalidated immediately on any press/reply.
// In herdr mode, reads directly over herdr's Unix socket (~1ms, no shell spawn).
func (s *Server) agyWaits(ctx context.Context, sess *term.Session, st *convoState) bool {
	b := st.bind
	who := strings.Join([]string{b.Pane, strconv.FormatInt(b.PID, 10), strconv.FormatInt(b.Start, 10), b.Session}, "\x00")
	pressed, _ := s.agyPressedMap.Load(s.convoReplyKey(sess, b.Pane))
	at, _ := pressed.(time.Time)
	if waits, ok := st.agyWaitKept(who, at, time.Now()); ok {
		return waits
	}
	began := time.Now()
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var screen string
	var err error
	if sess.CurrentPersistence() == "herdr" {
		socket := s.herdrSocks.get(sess.ID)
		if socket != "" {
			var c *herdr.Client
			c, err = herdr.DialWait(rctx, sess.Client(), socket, 2*time.Second)
			if err == nil {
				screen, err = c.ReadPaneSource(rctx, b.Pane, "recent", 90)
				c.Close()
				if err != nil {
					if c2, derr := herdr.DialWait(rctx, sess.Client(), socket, 2*time.Second); derr == nil {
						screen, err = c2.ReadPane(rctx, b.Pane, 0)
						c2.Close()
					}
				}
			}
		} else {
			err = errors.New("no herdr socket")
		}
	} else {
		var res sshx.ExecResult
		res, err = sshx.Exec(rctx, sess.Client(), agyScreenForSession(sess, b.Pane, ""), 256<<10, sshx.ExecOptions{})
		if err == nil {
			clean, _ := s.unwrapAndNoteAgyScreen(sess, b.Pane, res.Out)
			screen = string(clean)
		}
	}
	paneCols := s.agyPaneCols(sess, b.Pane)
	waits := err == nil && agyScreenAsksWithCols(screen, paneCols)
	var queued []convo.Queued
	if err == nil && !waits {
		queued = agyQueuedOnScreen(screen)
	}
	if err == nil {
		if m := agyModeOnScreenWithCols(screen, paneCols); m != "" {
			st.agyMode, st.agyModeAt, st.agyModeFor = m, began, who
		}
	}
	st.agyWaitAt, st.agyWaitFor, st.agyWait, st.agyQueued, st.agyWaitFail, st.agyWaitFailAt = began, who, waits, queued, err != nil, time.Now()
	return waits
}

// agyScreenMode returns the Antigravity CLI execution mode ("auto", "plan",
// "acceptEdits", "default") parsed from the pane's live status bar, cached for
// freshMetaTTL (4s) and invalidated immediately on agyPressed (e.g. mode switch).
func (s *Server) agyScreenMode(ctx context.Context, sess *term.Session, st *convoState) string {
	if st == nil || st.bind == nil || sess == nil || sess.Client() == nil {
		return ""
	}
	b := st.bind
	who := strings.Join([]string{b.Pane, strconv.FormatInt(b.PID, 10), strconv.FormatInt(b.Start, 10), b.Session}, "\x00")
	pressed, _ := s.agyPressedMap.Load(s.convoReplyKey(sess, b.Pane))
	at, _ := pressed.(time.Time)
	now := time.Now()
	if st.agyModeFor == who && st.agyMode != "" && now.Sub(st.agyModeAt) < freshMetaTTL && st.agyModeAt.After(at) {
		return st.agyMode
	}
	if st.agyModeFor != who {
		st.agyMode = ""
		st.agyModeFor = who
		st.agyModeAt = time.Time{}
	}
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	scr, ok := s.readFreshAgentScreen(rctx, sess, b)
	if ok && scr != "" {
		if m := agyModeOnScreen(scr); m != "" {
			st.agyMode, st.agyModeAt, st.agyModeFor = m, now, who
			return m
		}
	}
	if st.agyModeFor == who {
		return st.agyMode
	}
	return ""
}

// agyPressed marks keys/text/replies sent to an agy pane so the next poll
// re-checks its screen immediately instead of serving a cached wait result.
func (s *Server) agyPressed(sess *term.Session, pane string) {
	s.agyPressedMap.Store(s.convoReplyKey(sess, pane), time.Now())
}

func (st *convoState) agyWaitKept(who string, pressed, now time.Time) (waits, ok bool) {
	fresh := now.Sub(st.agyWaitAt) < convoTitleTTL
	if st.agyWaitFail {
		fresh = now.Sub(st.agyWaitFailAt) < convoTitleBackoff
	}
	if st.agyWaitFor != who || !fresh || !st.agyWaitAt.After(pressed) {
		return false, false
	}
	return st.agyWait, true
}

// isAgyHerdrPane reports whether a herdr pane is known to run Antigravity CLI,
// checking herdr's live reported agent name first and falling back to Corral's
// bound conversation marker ONLY when herdr has not reported an agent name.
func (s *Server) isAgyHerdrPane(sessID, pane string) bool {
	if hp, ok := s.herdrSocks.paneOf(sessID, pane); ok {
		if strings.TrimSpace(hp.Agent) != "" {
			if isAgyAgent(hp.Agent) {
				return true
			}
			// Clear stale agyPanes marker when live watcher already reports a
			// different agent (e.g. user exited agy and started Claude).
			s.noteAgyPane(sessID, pane, false)
			return false
		}
	}
	v, ok := s.agyPanes.Load(sessID + "\x00" + pane)
	return ok && v.(bool)
}

// unwrapAndNoteAgyScreen strips any leading CORRAL_PCOLS=<N>\n header emitted
// by agyScreenCommandWithTmux / agyColorScreenCommandWithTmux, caches the
// observed pane column width on the Server, and returns the clean screen bytes
// together with the best known column width (>= 12, or 0).
func (s *Server) unwrapAndNoteAgyScreen(sess *term.Session, pane string, raw []byte) ([]byte, int) {
	clean, cols := unwrapAgyScreenCols(raw)
	if cols >= 12 && s != nil && sess != nil && pane != "" {
		s.agyPaneColsCache.Store(sess.ID+"\x00"+pane, cols)
		return clean, cols
	}
	return clean, s.agyPaneCols(sess, pane)
}

// agyPaneCols returns the known column width of an Antigravity CLI pane when
// available (e.g. from herdr's cached pane snapshot or recent tmux/herdr
// screen capture), or 0 to fall back to automatic full-width divider inference.
func (s *Server) agyPaneCols(sess *term.Session, pane string) int {
	if s == nil || sess == nil || pane == "" {
		return 0
	}
	if v, ok := s.agyPaneColsCache.Load(sess.ID + "\x00" + pane); ok {
		if cols, ok2 := v.(int); ok2 && cols >= 12 {
			return cols
		}
	}
	if sess.CurrentPersistence() == "herdr" {
		if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok && hp.Cols >= 12 {
			return hp.Cols
		}
	}
	return 0
}

func (s *Server) noteAgyPane(sessID, pane string, isAgy bool) {
	if pane == "" {
		return
	}
	key := sessID + "\x00" + pane
	if isAgy {
		s.agyPanes.Store(key, true)
	} else {
		s.agyPanes.Delete(key)
	}
}
