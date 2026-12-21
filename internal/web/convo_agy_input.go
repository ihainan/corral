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
// /hooks, LimitOptionsModel, FeedbackModel, McpAuthModel, SettingsErrorModel,
// UnpairPanelModel, /btw, etc.) in place of its input box.
var errAgyPicker = errors.New("an interactive panel is open in the terminal")

// errAgySubagentView: agy is currently displaying a read-only SubagentDetailModel
// or Agent View screen rather than the main conversation input box.
var errAgySubagentView = errors.New("a subagent view is open in the terminal")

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
	"allow calling this tool?",
	"allow access to this url?",
	"allow remote debugging?",
	"allow external directory access?",
	"do you trust the contents of this project?",
	"do you trust the files in this folder?",
	"do you trust",
	"do you want to",
	"tab amend",
	"ctrl+g edit/expand",
	"ctrl+r review",
	"scroll full command",
	"your answer:",
	"submit all",
	"esc skip",
	"esc later",
}

// agyNonToolPickerPhrases: lower-cased phrases for non-approval interactive
// panels/modals that MUST be classified as errAgyPicker BEFORE agyChoiceCursorRe.
var agyNonToolPickerPhrases = []string{
	"quota limit reached",
	"out of ai credits",
	"upgrade to keep going",
	"what went wrong? select a category",
	"mind telling us more?",
	"authenticate mcp server:",
	"could not overwrite the file:",
	"⚠ unpair ",
	"press enter/esc to dismiss",
}

// agySubagentViewPhrases: lower-cased markers for SubagentDetailModel / Agent View.
var agySubagentViewPhrases = []string{
	"read-only trajectory view",
	"use /bots to return",
	"viewing subagent",
	"trajectory — ",
	"esc to return",
	"ctrl+o to return",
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
// (e.g. "esc to close", "esc back", "↑/↓ Navigate · Enter Select · Esc Cancel"),
// while deliberately excluding plain working footers ("esc to cancel") and
// approval footers ("esc skip").
var (
	agyPickerEscCloseRe = regexp.MustCompile(`(?i)\besc(?:ape)?\s+(?:to\s+)?(?:close|back|go\s+back|dismiss|exit|return|quit|cancel)\b`)
	agyPickerNavRe      = regexp.MustCompile(`(?i)(?:↑/?↓|↑↓|←/?→|j/k)\s*(?:to\s+)?(?:move|select|navigate|scroll|switch|browse)|enter\s+(?:to\s+)?(?:select|open|switch|view|apply|restore|rewind|resume|toggle)`)
	agyPickerEscWordRe  = regexp.MustCompile(`(?i)\besc(?:ape)?\b`)
	agyWorkingCancelRe  = regexp.MustCompile(`(?i)^\s*esc\s+to\s+cancel\b`)
)

const (
	agyBoxMaxHeight            = 88
	agyBoxMaxFooterLines       = 14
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

// Auxiliary header and folded-line patterns inside agy's PromptModel box.
var (
	agyAuxMoreLinesRe       = regexp.MustCompile(`^[ \t]*↑[ \t]+[0-9]+[ \t]+more[ \t]+lines?[ \t]*$`)
	agyAuxMoreLinesDownRe   = regexp.MustCompile(`^[ \t]*↓[ \t]+[0-9]+[ \t]+more[ \t]+lines?[ \t]*$`)
	agyFoldedMoreLinesRe    = regexp.MustCompile(`^[ \t]*[↑↓][ \t]+([0-9]+)[ \t]+more[ \t]+lines?[ \t]*$`)
	agyAuxAttachCollapsedRe = regexp.MustCompile(`^[ \t]*(?:[▸►▶][ \t]+)?📎`)
	agyAuxAttachExpandedRe  = regexp.MustCompile(`^[ \t]*▾[ \t]+📎`)
	agyAuxAttachItemStartRe = regexp.MustCompile(`^[ \t]+[0-9]+\.[ \t]+[^ \t]`)
	agyAuxAttachItemFullRe  = regexp.MustCompile(`(?i)^[0-9]+\.[ \t]+.+[ \t]*·[ \t]*[a-z0-9.+-]+/[a-z0-9.+-]+[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[ \t]*(?:b|kb|mb|gb|tb|bytes?)$`)
	agyAuxAttachTailHintRe  = regexp.MustCompile(`(?i)(?:\(ctrl\+o[ \t]+to[ \t]+(?:expand|collapse)\)|[0-9]+(?:\.[0-9]+)?[ \t]*(?:b|kb|mb|gb|tb|bytes?)\))$`)
	agyAuxNoticeStartRe     = regexp.MustCompile(`^[ \t]*⎿[ \t]+`)
	agyAuxBlockStarterRe    = regexp.MustCompile(`^[ \t]*(?:↑|↓|▸|►|▶|▾|📎|⎿)`)
	agyCol0ChevronRe        = regexp.MustCompile(`^[>!:](?:[ \t]|$)`)
)

var agyAuxNoticeCanonicals = []string{
	"Interrupted · What should Antigravity CLI do instead?",
	"Compaction cancelled. Conversation was not compacted.",
	"Interrupted",
	"Compaction cancelled.",
	"Compaction cancelled",
}

// Negative modal exclusion patterns (approvals, questions, trust dialogs,
// expanded command previews, selectors, /btw, subagent views) and active footer patterns.
var (
	agyFooterOptionLineRe   = regexp.MustCompile(`^[ \t]*(?:[>›❯][ \t]*)?[0-9]+\.[ \t]`)
	agyFooterCheckboxLineRe = regexp.MustCompile(`^[ \t]*\[[ xX✓]\][ \t]`)
	agyCol0AssistantRe      = regexp.MustCompile(`^●[ \t]`)
	agyActiveItemRowRe      = regexp.MustCompile(`(?i)^(?:●[ \t]+(?:\[[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?\]|(?:.*[ \t]+)?\((?:running|working|queued|in progress)\)[ \t]*$)|(?:[ \t]+●|[ \t]*[◐○◌▸►▶])[ \t]+(?:\[[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?\]|.*[ \t]+(?:running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)[ \t]*$))`)
	agyActiveSummaryRe      = regexp.MustCompile(`(?i)^[ \t]*(?:·[ \t]*)?[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?)(?:[^a-z0-9_]|$)`)
	agyFooterMoreRe         = regexp.MustCompile(`(?i)^[ \t]*[↑↓][ \t]+[0-9]+[ \t]+more(?:[ \t]+(?:lines?|items?|tasks?|subagents?|agents?))?[ \t]*$`)
	agyFooterStatusRe       = regexp.MustCompile(`(?i)(?:^[ \t]*(?:\? for shortcuts|esc to cancel|press (?:↑|up) to edit queued messages|press \? for help|update available|shift\+tab|bash mode|reverse-i-search|search mode|-- (?:normal|insert|visual|v-line|replace) --)(?:[ \t]|$)|^[ \t]*press[ \t]+[^ \t]+(?:[ \t]+[^ \t]+)?[ \t]+again[ \t]+to[ \t]+(?:exit|detach|send|clear|interrupt|cancel|quit)(?:[^a-z0-9_]|$)|^[ \t]*(?:auto|plan|accept[- ]edits|default)[ \t]+·(?:[ \t]|$)|[ \t]{2,}(?:auto|plan|accept[- ]edits)[ \t]+·(?:[ \t]|$)|^[ \t]*(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*[ \t]+·[ \t]+(?:none|low|medium|high|xhigh|max|extra)(?:[ \t·]|$)|^[ \t]*·[ \t]*(?:none|low|medium|high|xhigh|max|extra|/agents|/tasks|ai(?:[ \t]+credits)?:[ \t]*[0-9]|[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?))(?:[ \t·]|$)|^[ \t]*(?:·[ \t]*)?ai(?:[ \t]+credits)?:[ \t]*[0-9]|^[ \t]*(?:·[ \t]*)?/(?:agents|tasks)(?:[ \t·]|$)|⚑[ \t]*[0-9]+[ \t]+needs[ \t]+you|alt\+\[[ \t]*agents)`)
	agyStatusTailRe         = regexp.MustCompile(`(?i)^(?:(?:none|low|medium|high|xhigh|max|extra)(?:[ \t]+·|[ \t]*$)|(?:auto|plan|accept[- ]edits|default)[ \t]+·|(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*(?:[ \t]+·|[ \t]*$)|(?:[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?)|/(?:agents|tasks)|ai(?:[ \t]+credits)?:[ \t]*[0-9]|⚑[ \t]*[0-9]+[ \t]+needs[ \t]+you|alt\+\[[ \t]*agents)(?:[ \t·]|$))`)
	agyStatusHeadOnlyRe     = regexp.MustCompile(`(?i)^(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*$|^(?:auto|plan|accept[- ]edits|default)$`)
	agyPickerEnterActionRe  = regexp.MustCompile(`(?i)\benter[ \t]+(?:to[ \t]+)?(?:select|open|resume|save|switch|apply|restore|rewind|view|toggle)\b`)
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
	"allow calling this tool?",
	"allow access to this url?",
	"allow remote debugging?",
	"allow external directory access?",
	"do you trust",
	"do you want to",
	"enter confirm",
	"esc skip",
	"esc later",
	"tab amend",
	"ctrl+g edit/expand",
	"ctrl+r review",
	"scroll full command",
	"your answer:",
	"submit all",
	"press enter/esc to dismiss",
	"esc to dismiss",
	"read-only trajectory view",
	"use /bots to return",
	"viewing subagent",
	"trajectory — ",
}

var agyPickerClosePhrases = []string{
	"esc to close",
	"esc close",
	"esc back",
	"esc to dismiss",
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

func isAgyModalHardPhrase(low string) bool {
	for _, p := range agyModalHardPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

func isAgyModalHardPair(topLine, botLine string) bool {
	a := trimAgyASCIISpace(topLine)
	b := trimAgyASCIISpace(botLine)
	if a == "" || b == "" {
		return false
	}
	return isAgyModalHardPhrase(strings.ToLower(a+" "+b)) || isAgyModalHardPhrase(strings.ToLower(a+b))
}

func isAgyModalHardLine(line string) bool {
	if (agyCol0AssistantRe.MatchString(line) && !agyActiveItemRowRe.MatchString(line)) ||
		agyFooterOptionLineRe.MatchString(line) ||
		agyFooterCheckboxLineRe.MatchString(line) ||
		agyQuestionHeaderRe.MatchString(line) {
		return true
	}
	return isAgyModalHardPhrase(strings.ToLower(line))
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

func isAgyAuxIndentedCont(s string) bool {
	if len(s) == 0 || (s[0] != ' ' && s[0] != '\t') {
		return false
	}
	if trimAgyASCIISpace(s) == "" || agyHasCol0Chevron(s) || isAgyDivider(s) || agyAuxBlockStarterRe.MatchString(s) {
		return false
	}
	return true
}

func agyJoinCombosMatch(parts []string, pred func(string) bool) bool {
	n := len(parts)
	if n == 0 || n > 4 {
		return false
	}
	seams := n - 1
	combos := 1 << seams
	for mask := 0; mask < combos; mask++ {
		var b strings.Builder
		b.WriteString(parts[0])
		for i := 0; i < seams; i++ {
			if (mask>>i)&1 == 1 {
				b.WriteByte(' ')
			}
			b.WriteString(parts[i+1])
		}
		if pred(b.String()) {
			return true
		}
	}
	return false
}

func isAgyAuxNoticeCanonical(s string) bool {
	for _, c := range agyAuxNoticeCanonicals {
		if s == c {
			return true
		}
	}
	return false
}

func agyMatchAuxNoticeBlock(lines []string, start, bot int) int {
	loc := agyAuxNoticeStartRe.FindStringIndex(lines[start])
	if loc == nil {
		return 0
	}
	first := trimAgyASCIISpace(lines[start][loc[1]:])
	if first == "" {
		return 0
	}
	maxEnd := min(bot-1, start+3)
	for end := maxEnd; end >= start; end-- {
		valid := true
		parts := make([]string, 0, end-start+1)
		parts = append(parts, first)
		for k := start + 1; k <= end; k++ {
			if !isAgyAuxIndentedCont(lines[k]) {
				valid = false
				break
			}
			parts = append(parts, trimAgyASCIISpace(lines[k]))
		}
		if !valid {
			continue
		}
		if agyJoinCombosMatch(parts, isAgyAuxNoticeCanonical) {
			return end + 1
		}
	}
	return 0
}

func agyMatchAuxAttachHeader(lines []string, start, bot int) (nextIdx int, expanded bool) {
	if agyAuxAttachExpandedRe.MatchString(lines[start]) {
		expanded = true
	} else if !agyAuxAttachCollapsedRe.MatchString(lines[start]) {
		return 0, false
	}
	first := trimAgyASCIISpace(lines[start])
	maxEnd := min(bot-1, start+2)
	for end := maxEnd; end > start; end-- {
		valid := true
		parts := make([]string, 0, end-start+1)
		parts = append(parts, first)
		for k := start + 1; k <= end; k++ {
			if !isAgyAuxIndentedCont(lines[k]) || agyAuxAttachItemStartRe.MatchString(lines[k]) {
				valid = false
				break
			}
			parts = append(parts, trimAgyASCIISpace(lines[k]))
		}
		if !valid {
			continue
		}
		if agyJoinCombosMatch(parts, func(joined string) bool {
			return agyAuxAttachTailHintRe.MatchString(joined)
		}) {
			return end + 1, expanded
		}
	}
	return start + 1, expanded
}

func agyMatchAuxAttachItem(lines []string, start, bot int) int {
	if !agyAuxAttachItemStartRe.MatchString(lines[start]) {
		return 0
	}
	first := trimAgyASCIISpace(lines[start])
	maxEnd := min(bot-1, start+2)
	for end := maxEnd; end >= start; end-- {
		valid := true
		parts := make([]string, 0, end-start+1)
		parts = append(parts, first)
		for k := start + 1; k <= end; k++ {
			if !isAgyAuxIndentedCont(lines[k]) || agyAuxAttachItemStartRe.MatchString(lines[k]) {
				valid = false
				break
			}
			parts = append(parts, trimAgyASCIISpace(lines[k]))
		}
		if !valid {
			continue
		}
		if agyJoinCombosMatch(parts, func(joined string) bool {
			return agyAuxAttachItemFullRe.MatchString(joined)
		}) {
			return end + 1
		}
	}
	return 0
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
	return isAgyModalHardPhrase(strings.ToLower(line))
}

var agySurveyBlockerPhrases = []string{
	"viewing subagent",
	"read-only trajectory view",
	"use /bots to return",
	"trajectory — ",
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
	"esc later",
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
		prev := end - 1
		for prev >= 0 && trimAgyASCIISpace(plainLines[prev]) == "" {
			prev--
		}
		if prev >= 0 && !agyWorkingCancelRe.MatchString(plainLines[prev]) && !isAgySurveyFooterRejectLine(plainLines[prev]) && isAgyWrappedStatusPair(plainLines[prev], l) {
			end = prev - 1
			skipped += 2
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
	if isAgyModalHardPhrase(strings.ToLower(line)) {
		return false
	}
	if isAgyDivider(line) {
		return true
	}
	return agyFooterStatusRe.MatchString(line) || agyActiveItemRowRe.MatchString(line) || agyActiveSummaryRe.MatchString(line) || agyFooterMoreRe.MatchString(line)
}

// isAgyWrappedStatusPair recognizes bounded 2-line wrapped agy status bars where
// the "·" delimiter lands either at the end of line a ("accept edits · Gemini Carbon ·\nhigh")
// or at the start of line b ("accept edits · Gemini Carbon\n· high").
func isAgyWrappedStatusPair(a, b string) bool {
	ta := trimAgyASCIISpace(a)
	tb := trimAgyASCIISpace(b)
	if ta == "" || tb == "" {
		return false
	}
	if isAgyDivider(a) || isAgyDivider(b) || agyActiveItemRowRe.MatchString(a) || agyActiveItemRowRe.MatchString(b) {
		return false
	}
	if isAgyModalExclusionLine(a) || isAgyModalExclusionLine(b) || agyHasCol0Chevron(a) || agyHasCol0Chevron(b) || isAgyModalHardPair(a, b) {
		return false
	}
	if strings.HasSuffix(ta, "·") && agyStatusTailRe.MatchString(tb) {
		return isAgyActiveFooterLine(ta + " " + tb)
	}
	if strings.HasPrefix(tb, "·") && (isAgyActiveFooterLine(a) || agyStatusHeadOnlyRe.MatchString(ta)) {
		return isAgyActiveFooterLine(ta + " " + tb)
	}
	return false
}

// isAgyActiveFooterBlock validates that every non-blank line in plainLines[start..end]
// (inclusive) belongs to agy's strict active-footer whitelist (single active footer
// lines, dividers, ActiveItemsModel rows, or bounded 2-line wrapped status bars),
// with zero modal exclusions, col-0 chevrons, or split modal hard phrases.
func isAgyActiveFooterBlock(plainLines []string, start, end int) (nonBlank int, ok bool) {
	if start > end {
		return 0, true
	}
	var nb []string
	for i := start; i <= end; i++ {
		l := plainLines[i]
		if trimAgyASCIISpace(l) == "" {
			continue
		}
		if agyHasCol0Chevron(l) || isAgyModalExclusionLine(l) {
			return 0, false
		}
		if len(nb) > 0 && isAgyModalHardPair(nb[len(nb)-1], l) {
			return 0, false
		}
		nb = append(nb, l)
	}
	for i := 0; i < len(nb); {
		if i+1 < len(nb) && isAgyWrappedStatusPair(nb[i], nb[i+1]) {
			i += 2
			continue
		}
		if isAgyActiveFooterLine(nb[i]) {
			i++
			continue
		}
		return 0, false
	}
	return len(nb), true
}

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
// lines[top+1 : bot], validating bounded canonical auxiliary headers ("↑ N more
// lines", wrapped "⎿ Interrupted ..." / "⎿ Compaction cancelled ...",
// collapsed/expanded "📎 ..." headers, and numbered attachment rows immediately
// following an expanded "▾ 📎" header).
func agyBoxPromptLine(lines []string, top, bot int) (int, bool) {
	inExpandedAttach := false
	for i := top + 1; i < bot; {
		l := lines[i]
		if trimAgyASCIISpace(l) == "" {
			inExpandedAttach = false
			i++
			continue
		}
		if agyHasCol0Chevron(l) {
			return i, true
		}
		if agyAuxMoreLinesRe.MatchString(l) {
			inExpandedAttach = false
			i++
			continue
		}
		if next := agyMatchAuxNoticeBlock(lines, i, bot); next > i {
			inExpandedAttach = false
			i = next
			continue
		}
		if next, expanded := agyMatchAuxAttachHeader(lines, i, bot); next > i {
			inExpandedAttach = expanded
			i = next
			continue
		}
		if inExpandedAttach {
			if next := agyMatchAuxAttachItem(lines, i, bot); next > i {
				i = next
				continue
			}
		}
		return 0, false
	}
	return 0, false
}

// agyBoxInfo describes the structured state of an extracted agy PromptModel
// input box (or virtual "?" survey box).
type agyBoxInfo struct {
	top                  int
	bot                  int
	promptIdx            int
	paneCols             int
	chevron              byte
	hasVisibleDraft      bool
	hasFoldedDraft       bool
	hasAttachments       bool
	hasExtraIndent       bool
	hasBlankDraftLine    bool
	hasNonStandardGutter bool
	complete             bool
	isSurvey             bool
	visibleLines         []string // non-empty visible non-grey draft lines (excluding ↓ N more lines)
	rawDraftLines        []string // physical draft lines from promptIdx..lastNonGrey preserving internal blank lines & user indentation
	visibleDraft         string   // display draft joined by " " (excluding ↓ N more lines)
	box                  []string
	digest               string
}

// exactComplete reports whether this box can be unambiguously represented by
// visibleDraft alone for automatic draft-clear authorization (no folded lines,
// no attachments, col-0 ">", no extra user indentation or blank lines, and no
// multi-line wrap/newline ambiguity).
func (info agyBoxInfo) exactComplete() bool {
	if info.isSurvey || info.chevron != '>' || !info.complete || !info.hasVisibleDraft {
		return false
	}
	if info.hasExtraIndent || info.hasBlankDraftLine || info.hasNonStandardGutter {
		return false
	}
	if len(info.rawDraftLines) > 1 {
		if info.paneCols < 12 {
			return false
		}
		// Multi-line display joins lines with " ", which is lossy unless every
		// line break is unambiguously a single-space soft wrap; fail closed so
		// auto-clear never deletes a draft with newlines or wrap ambiguity.
		return false
	}
	return true
}

func agyDisplayWidth(s string) int {
	w := 0
	for _, r := range s {
		cw := agyRuneDisplayWidth(r)
		if cw > 0 {
			w += cw
		}
	}
	return w
}

func agyFirstWordDisplayWidth(s string) int {
	w := 0
	for _, r := range s {
		if isAgyASCIISpace(r) {
			break
		}
		cw := agyRuneDisplayWidth(r)
		if cw > 0 {
			w += cw
		}
	}
	return w
}

func agyFirstRuneDisplayWidth(s string) int {
	for _, r := range s {
		cw := agyRuneDisplayWidth(r)
		if cw > 0 {
			return cw
		}
		return 1
	}
	return 0
}

func agySpanAuxFlags(plainLines []string, top, promptIdx, bot int) (hasFolded, hasAttach bool) {
	for i := top + 1; i < promptIdx; i++ {
		if agyAuxMoreLinesRe.MatchString(plainLines[i]) {
			hasFolded = true
		}
		if strings.Contains(plainLines[i], "📎") {
			hasAttach = true
		}
	}
	for i := promptIdx + 1; i < bot; i++ {
		if agyAuxMoreLinesDownRe.MatchString(plainLines[i]) {
			hasFolded = true
		}
	}
	return hasFolded, hasAttach
}

func agyBoxSpanHasUserDraft(rawLines, plainLines []string, top, promptIdx, bot int) bool {
	hasFolded, hasAttach := agySpanAuxFlags(plainLines, top, promptIdx, bot)
	if hasFolded || hasAttach {
		return true
	}
	if rawLines == nil {
		chev := plainLines[promptIdx][0]
		var parts []string
		for i := promptIdx; i < bot; i++ {
			if i > promptIdx && agyAuxMoreLinesDownRe.MatchString(plainLines[i]) {
				continue
			}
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
		if i > promptIdx && agyAuxMoreLinesDownRe.MatchString(plainLines[i]) {
			continue
		}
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

// agyInspectBoxLines builds a structured agyBoxInfo from ANSI or plain lines.
// When rawLines is nil, plain-text placeholder heuristics apply (for plain
// captures); when rawLines is non-nil, only ANSI grey styling distinguishes
// placeholders from user drafts.
func agyInspectBoxLines(rawLines, plainLines []string, paneCols int) (agyBoxInfo, bool) {
	top, bot, promptIdx, ok := agyBoxBoundsWithPromptCols(rawLines, plainLines, paneCols)
	if !ok {
		if agyScreenShowsFeedbackSurvey(plainLines) {
			box := append([]string(nil), agySurveyBox...)
			return agyBoxInfo{
				chevron:  '?',
				isSurvey: true,
				box:      box,
				digest:   agySurveyBoxDigest,
			}, true
		}
		return agyBoxInfo{}, false
	}
	chev := plainLines[promptIdx][0]
	hasFolded, hasAttach := agySpanAuxFlags(plainLines, top, promptIdx, bot)
	out := make([]string, bot-top+1)
	if !isAgyPlainRule(plainLines[top]) {
		out[0] = agyCanonicalTopRule
	} else {
		out[0] = plainLines[top]
	}
	for i := top + 1; i < promptIdx; i++ {
		out[i-top] = plainLines[i]
	}
	var visLines []string
	var rawDraftLines []string
	var displayParts []string
	hasVisible := false
	hasExtraIndent := false
	hasBlankDraftLine := false
	hasNonStandardGutter := false
	lastVisibleRawIdx := -1
	for i := promptIdx; i < bot; i++ {
		if i > promptIdx && agyAuxMoreLinesDownRe.MatchString(plainLines[i]) {
			out[i-top] = plainLines[i]
			continue
		}
		t := trimAgyASCIISpace(plainLines[i])
		if i == promptIdx {
			t = trimAgyASCIISpace(plainLines[i][1:])
		}
		isGrey := false
		if t != "" && rawLines != nil {
			isGrey = agyLineAllGrey(rawLines[i], i == promptIdx)
		}
		if t == "" || isGrey {
			if i == promptIdx {
				out[i-top] = string(chev)
			} else {
				out[i-top] = ""
			}
			// Preserve internal blank lines inside rawDraftLines (trimmed after
			// lastVisibleRawIdx below).
			if t == "" {
				rawDraftLines = append(rawDraftLines, "")
			}
			continue
		}
		out[i-top] = plainLines[i]
		hasVisible = true
		if i == promptIdx {
			rawAfter := plainLines[i][1:]
			if strings.HasPrefix(rawAfter, " ") {
				rawAfter = rawAfter[1:]
			} else if len(rawAfter) > 0 {
				hasNonStandardGutter = true
			}
			lineVal := trimRightAgyASCIISpace(rawAfter)
			if chev == '>' {
				if len(lineVal) > 0 && isAgyASCIISpace(rune(lineVal[0])) {
					hasExtraIndent = true
				}
				visLines = append(visLines, lineVal)
				rawDraftLines = append(rawDraftLines, lineVal)
				lastVisibleRawIdx = len(rawDraftLines) - 1
				displayParts = append(displayParts, t)
			} else {
				full := trimRightAgyASCIISpace(plainLines[i])
				visLines = append(visLines, full)
				rawDraftLines = append(rawDraftLines, full)
				lastVisibleRawIdx = len(rawDraftLines) - 1
				displayParts = append(displayParts, trimAgyASCIISpace(plainLines[i]))
			}
		} else {
			lineRaw := trimRightAgyASCIISpace(plainLines[i])
			// PromptModel wraps continuation rows with a 2-space gutter matching "> ".
			if strings.HasPrefix(lineRaw, "  ") {
				lineRaw = lineRaw[2:]
			} else {
				hasNonStandardGutter = true
			}
			if len(lineRaw) > 0 && isAgyASCIISpace(rune(lineRaw[0])) {
				hasExtraIndent = true
			}
			visLines = append(visLines, lineRaw)
			rawDraftLines = append(rawDraftLines, lineRaw)
			lastVisibleRawIdx = len(rawDraftLines) - 1
			displayParts = append(displayParts, t)
		}
	}
	if lastVisibleRawIdx >= 0 {
		rawDraftLines = rawDraftLines[:lastVisibleRawIdx+1]
		for _, rl := range rawDraftLines {
			if rl == "" {
				hasBlankDraftLine = true
				break
			}
		}
	} else {
		rawDraftLines = nil
	}
	if rawLines == nil && hasVisible && chev == '>' && agyPlaceholder.MatchString(strings.Join(displayParts, " ")) {
		hasVisible = false
		visLines = nil
		rawDraftLines = nil
		displayParts = nil
		hasExtraIndent = false
		hasBlankDraftLine = false
		hasNonStandardGutter = false
	}
	if !isAgyPlainRule(plainLines[bot]) {
		out[bot-top] = agyCanonicalTopRule
	} else {
		out[bot-top] = plainLines[bot]
	}
	sum := sha256.Sum256([]byte(strings.Join(out, "\n") + "\n"))
	visDraft := strings.Join(displayParts, " ")
	if len(rawDraftLines) == 1 && !hasExtraIndent {
		visDraft = rawDraftLines[0]
	}
	return agyBoxInfo{
		top:                  top,
		bot:                  bot,
		promptIdx:            promptIdx,
		paneCols:             paneCols,
		chevron:              chev,
		hasVisibleDraft:      hasVisible,
		hasFoldedDraft:       hasFolded,
		hasAttachments:       hasAttach,
		hasExtraIndent:       hasExtraIndent,
		hasBlankDraftLine:    hasBlankDraftLine,
		hasNonStandardGutter: hasNonStandardGutter,
		complete:             !hasFolded && !hasAttach,
		visibleLines:         visLines,
		rawDraftLines:        rawDraftLines,
		visibleDraft:         visDraft,
		box:                  out,
		digest:               hex.EncodeToString(sum[:]),
	}, true
}

// agyBoxInspectWithCols inspects an ANSI-coloured agy screen and returns full
// structured box state (visible/folded draft, attachments, completeness, digest).
func agyBoxInspectWithCols(raw []byte, paneCols int) (agyBoxInfo, bool) {
	body, hdrCols := unwrapAgyScreenColsStr(string(raw))
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	return agyInspectBoxLines(rawLines, plainLines, paneCols)
}

// agyPlaceholder: grey hint lines agy shows inside an empty input box across
// its modes (auto, accept-edits, plan, default). Used ONLY on plain-text
// (non-ANSI) fallbacks such as agyIdleInput; ANSI-coloured checks
// (agyIdleInputColor / agyDraftText) rely exclusively on ANSI grey styling and
// never strip plain-text placeholder phrases from user drafts.
var agyPlaceholder = regexp.MustCompile(`^(?:Auto mode:|Accept[- ]edits(?: mode)?:|Plan mode:|Manual mode:|Default mode:|Type (?:a|your) message|Ask anything|Press |Send a message|\s*$)`)

// agyIdleInput checks that agy's input box (two horizontal rules enclosing
// "> ...") is visible at the foot of a plain screen and holds no user draft,
// folded draft lines, or attachments.
func agyIdleInput(screen string) error {
	return agyIdleInputWithCols(screen, 0)
}

func agyIdleInputWithCols(screen string, paneCols int) error {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	_, plainLines := splitAgyScreenLines(body)
	info, ok := agyInspectBoxLines(nil, plainLines, paneCols)
	if !ok {
		return agyNotBoxedErr(plainLines)
	}
	if info.isSurvey {
		return errAgyModePrompt
	}
	if info.hasVisibleDraft || info.hasFoldedDraft || info.hasAttachments {
		return errDraft
	}
	if info.chevron != '>' {
		return errAgyModePrompt
	}
	return nil
}

// agyIdleInputColor checks an ANSI-coloured agy screen: only grey/dim text
// inside the input box (SGR 2, 90, 38;5;8/240..250, colon SGR, or
// low-saturation truecolor grey) counts as empty. Non-grey text, folded draft
// lines ("↑/↓ N more lines"), or attached media ("📎") are ALWAYS treated as
// non-empty (errDraft).
func agyIdleInputColor(ansiScreen string) error {
	return agyIdleInputColorWithCols(ansiScreen, 0)
}

func agyIdleInputColorWithCols(ansiScreen string, paneCols int) error {
	body, hdrCols := unwrapAgyScreenColsStr(ansiScreen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	info, ok := agyInspectBoxLines(rawLines, plainLines, paneCols)
	if !ok {
		return agyNotBoxedErr(plainLines)
	}
	if info.isSurvey {
		return errAgyModePrompt
	}
	if info.hasVisibleDraft || info.hasFoldedDraft || info.hasAttachments {
		return errDraft
	}
	if info.chevron != '>' {
		return errAgyModePrompt
	}
	return nil
}

// agyDraftText extracts recognizable non-grey unsent draft text from agy's
// ANSI-coloured input box (stripping "↓ N more lines" indicators). Returns
// ok=false when the box is absent, has no visible non-grey draft text, or
// contains only grey/dim placeholder/suggestion text.
func agyDraftText(colorScr string) (string, bool) {
	return agyDraftTextWithCols(colorScr, 0)
}

func agyDraftTextWithCols(colorScr string, paneCols int) (string, bool) {
	info, ok := agyBoxInspectWithCols([]byte(colorScr), paneCols)
	if !ok || info.isSurvey || !info.hasVisibleDraft || info.visibleDraft == "" {
		return "", false
	}
	return info.visibleDraft, true
}

func agyAnchoredTailLines(lines []string) ([]string, bool) {
	// Anchor strictly at the bottom of the screen: skip only contiguous
	// trailing blank lines, status bars, and ActiveItemsModel task/subagent
	// rows (bounded at 32 lines), then inspect at most 14 non-blank lines
	// immediately above that anchor so stale scrollback can never trigger a
	// false "waiting for you" popup.
	end := len(lines) - 1
	skipped := 0
	hasWorkingCancel := false
	for end >= 0 && skipped < 32 {
		l := lines[end]
		if strings.TrimSpace(l) == "" {
			end--
			continue
		}
		if agyWorkingCancelRe.MatchString(l) {
			hasWorkingCancel = true
		}
		if isAgyActiveFooterLine(l) {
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
		if agyWorkingCancelRe.MatchString(lines[i]) {
			hasWorkingCancel = true
		}
		tail = append(tail, lines[i])
	}
	// Restore top-to-bottom order for line-anchored patterns.
	for l, r := 0, len(tail)-1; l < r; l, r = l+1, r-1 {
		tail[l], tail[r] = tail[r], tail[l]
	}
	return tail, hasWorkingCancel
}

func agyTailLastSubagentIdx(tail []string) int {
	if len(tail) == 0 {
		return -1
	}
	trimmed := make([]string, len(tail))
	for i, l := range tail {
		trimmed[i] = trimAgyASCIISpace(l)
	}
	last := -1
	for i, l := range trimmed {
		low := strings.ToLower(l)
		for _, w := range agySubagentViewPhrases {
			if strings.Contains(low, w) {
				last = i
			}
		}
		if i > 0 && trimmed[i-1] != "" && l != "" {
			sp := strings.ToLower(trimmed[i-1] + " " + l)
			tight := strings.ToLower(trimmed[i-1] + l)
			for _, w := range agySubagentViewPhrases {
				if strings.Contains(sp, w) || strings.Contains(tight, w) {
					last = i
				}
			}
		}
		if i >= 2 && trimmed[i-2] != "" && trimmed[i-1] != "" && l != "" {
			sp3 := strings.ToLower(trimmed[i-2] + " " + trimmed[i-1] + " " + l)
			for _, w := range agySubagentViewPhrases {
				if strings.Contains(sp3, w) {
					last = i
				}
			}
		}
	}
	return last
}

func agyTailHasSubagentView(tail []string) bool {
	return agyTailLastSubagentIdx(tail) >= 0
}

func agyLineHasNonToolPickerPhrase(line string) bool {
	low := strings.ToLower(line)
	for _, w := range agyNonToolPickerPhrases {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

func agyTailHasNonToolPickerPhrase(tail []string) bool {
	lowFoot := strings.ToLower(strings.Join(tail, "\n"))
	for _, w := range agyNonToolPickerPhrases {
		if strings.Contains(lowFoot, w) {
			return true
		}
	}
	return false
}

var agyNumberedQAContRe = regexp.MustCompile(`^(?:  |\t| \t)[ \t]*[^ \t]`)

func agyIsNumberedQAContLine(line string) bool {
	return agyNumberedQAContRe.MatchString(line) && !agyQueuedNonCont.MatchString(line) && !isAgyDivider(line)
}

// agyTailNumberedQAMenuIdx reports the bottom-most line index of an active
// numbered Q&A / confirmation menu anchored at the bottom of tail (e.g.
// "Which color?\n› 1. Red\n  2. Blue\nEnter confirm · Esc cancel"), immune to
// historical non-tool picker headings such as "Quota limit reached" further up
// in scrollback.
func agyTailNumberedQAMenuIdx(tail []string) int {
	if len(tail) == 0 {
		return -1
	}
	menuEnd := -1
	for i := len(tail) - 1; i >= 0; i-- {
		if agyFooterOptionLineRe.MatchString(tail[i]) {
			menuEnd = i
			break
		}
	}
	if menuEnd < 0 {
		return -1
	}
	menuStart := menuEnd
	hasCursor := agyChoiceCursorRe.MatchString(tail[menuEnd])
	for i := menuEnd - 1; i >= 0; i-- {
		if agyFooterOptionLineRe.MatchString(tail[i]) {
			menuStart = i
			if agyChoiceCursorRe.MatchString(tail[i]) {
				hasCursor = true
			}
			continue
		}
		if agyIsNumberedQAContLine(tail[i]) {
			optIdx := -1
			for j := i - 1; j >= 0 && i-j <= 4; j-- {
				if agyFooterOptionLineRe.MatchString(tail[j]) {
					optIdx = j
					break
				}
				if !agyIsNumberedQAContLine(tail[j]) {
					break
				}
			}
			if optIdx >= 0 {
				menuStart = optIdx
				if agyChoiceCursorRe.MatchString(tail[optIdx]) {
					hasCursor = true
				}
				i = optIdx
				continue
			}
		}
		break
	}
	if !hasCursor {
		return -1
	}
	if menuEnd+1 >= len(tail) {
		return -1
	}
	foot := strings.Join(tail[menuEnd+1:], "\n")
	lowFoot := strings.ToLower(foot)
	if strings.Contains(lowFoot, "enter confirm") || strings.Contains(lowFoot, "esc skip") || strings.Contains(lowFoot, "esc later") {
		return len(tail) - 1
	}
	if strings.Contains(lowFoot, "esc cancel") && !agyPickerEnterActionRe.MatchString(foot) {
		// Only yield to a non-tool picker if its title sits immediately above
		// this numbered menu block (never historical scrollback further up).
		if menuStart > 0 && agyLineHasNonToolPickerPhrase(tail[menuStart-1]) {
			return -1
		}
		return len(tail) - 1
	}
	return -1
}

func agyTailHasNumberedQAMenu(tail []string) bool {
	return agyTailNumberedQAMenuIdx(tail) >= 0
}

func agyTailLastStrongAskingIdx(tail []string) int {
	if len(tail) == 0 {
		return -1
	}
	last := -1
	for i, l := range tail {
		low := strings.ToLower(l)
		for _, w := range agyStrongAsking {
			if strings.Contains(low, w) {
				last = i
			}
		}
		if agyQuestionHeaderRe.MatchString(l) {
			last = i
		}
		if i > 0 {
			a := trimAgyASCIISpace(tail[i-1])
			b := trimAgyASCIISpace(l)
			sp := strings.ToLower(a + " " + b)
			tight := strings.ToLower(a + b)
			for _, w := range agyStrongAsking {
				if strings.Contains(sp, w) || strings.Contains(tight, w) {
					last = i
				}
			}
		}
	}
	allowOnceIdx := -1
	allowPairIdx := -1
	for i, l := range tail {
		low := strings.ToLower(l)
		if strings.Contains(low, "allow once") {
			allowOnceIdx = i
		}
		if strings.Contains(low, "allow always") || strings.Contains(low, "deny") || strings.Contains(low, "reject") || strings.Contains(low, "confirm") || strings.Contains(low, "skip") {
			allowPairIdx = i
		}
	}
	if allowOnceIdx >= 0 && allowPairIdx >= 0 {
		if m := max(allowOnceIdx, allowPairIdx); m > last {
			last = m
		}
	}
	return last
}

// agyClassifyNonBoxed provides the single unified classification order shared
// across Go, SSH AWK (agyScreenGuardPipe), and corrald for non-boxed,
// non-survey agy screens, strictly anchored to the bottom-most active dialog:
//  1. Bottom-most strong approval, trust prompt, or numbered Q&A menu -> "waiting"
//     (strictly takes precedence over historical subagent/picker lines above it)
//  2. Active SubagentDetailModel / read-only trajectory footer -> "subagent_working" / "subagent"
//  3. Non-tool pickers/panels -> "dialog_working" (if working cancel) or "dialog"
//  4. Weak asking fallbacks -> "waiting"
//  5. Active working turn ("esc to cancel") -> "working"
//  6. Unrecognized non-boxed screen -> "unknown"
func agyClassifyNonBoxed(plainLines []string) string {
	tail, hasWorkingCancel := agyAnchoredTailLines(plainLines)
	if len(tail) == 0 {
		if hasWorkingCancel {
			return "working"
		}
		return "unknown"
	}
	strongIdx := max(agyTailLastStrongAskingIdx(tail), agyTailNumberedQAMenuIdx(tail))
	subIdx := agyTailLastSubagentIdx(tail)
	if strongIdx >= 0 && strongIdx >= subIdx {
		return "waiting"
	}
	if subIdx >= 0 {
		if hasWorkingCancel {
			return "subagent_working"
		}
		return "subagent"
	}
	if agyFooterLooksLikePicker(tail) {
		if hasWorkingCancel {
			return "dialog_working"
		}
		return "dialog"
	}
	foot := strings.Join(tail, "\n")
	lowFoot := strings.ToLower(foot)
	for _, w := range agyWeakAsking {
		if strings.Contains(lowFoot, w) {
			return "waiting"
		}
	}
	if agyChoiceCursorRe.MatchString(foot) {
		return "waiting"
	}
	if hasWorkingCancel {
		return "working"
	}
	return "unknown"
}

func agyTailHasStrongAsking(tail []string) bool {
	return agyTailLastStrongAskingIdx(tail) >= 0
}

func agyNotBoxedErr(lines []string) error {
	switch agyClassifyNonBoxed(lines) {
	case "subagent", "subagent_working":
		return errAgySubagentView
	case "waiting":
		return errAgyAsks
	case "dialog", "dialog_working":
		return errAgyPicker
	default:
		return errScreen
	}
}

func agyFooterLooksLikePicker(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	lowFoot := strings.ToLower(strings.Join(tail, "\n"))
	for _, w := range agyNonToolPickerPhrases {
		if strings.Contains(lowFoot, w) {
			return true
		}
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

// agyEscPanelSafe reports whether an agy screen is currently showing an active
// non-input, non-working, non-approval panel where pressing Esc is safe (has
// NOT closed back to PromptModel, entered a working turn, or opened an
// approval/question prompt).
func agyEscPanelSafe(raw []byte, paneCols int) bool {
	body, hdrCols := unwrapAgyScreenColsStr(string(raw))
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	if strings.TrimSpace(strings.Join(plainLines, "")) == "" {
		return false
	}
	if _, _, _, ok := agyBoxBoundsWithPromptCols(rawLines, plainLines, paneCols); ok {
		return false
	}
	if agyScreenShowsFeedbackSurvey(plainLines) {
		return false
	}
	switch agyClassifyNonBoxed(plainLines) {
	case "dialog", "subagent":
		return true
	default:
		return false
	}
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
// ActiveItemsModel), strict 14-line active-footer validation, and negative
// modal exclusion with an explicit exception for SuggestionModel autocomplete
// menus ("tab complete" + non-empty draft).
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
	prevFooterNB := ""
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
		if isAgyModalHardLine(l) || isAgyPickerHardCloseLine(l) || (prevFooterNB != "" && isAgyModalHardPair(l, prevFooterNB)) {
			return 0, 0, 0, false
		}
		if strings.Contains(l, "↑/↓") {
			hasUpDown = true
		}
		if strings.Contains(strings.ToLower(l), "tab complete") {
			hasTabComplete = true
		}
		prevFooterNB = l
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
	} else {
		if footerNonBlank > agyBoxMaxFooterLines {
			return 0, 0, 0, false
		}
		if _, okFooter := isAgyActiveFooterBlock(plainLines, candBot+1, n-1); !okFooter {
			return 0, 0, 0, false
		}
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
			if isAutocomplete && !agyBoxSpanHasUserDraft(rawLines, plainLines, r, pi, candBot) {
				return 0, 0, 0, false
			}
			return r, candBot, pi, true
		}
		if shift == agyBoxMaxShifts {
			return 0, 0, 0, false
		}
		spanNB, okSpan := isAgyActiveFooterBlock(plainLines, r+1, candBot-1)
		if !okSpan {
			return 0, 0, 0, false
		}
		footerNonBlank += 1 + spanNB
		maxFooter := agyBoxMaxFooterLines
		if isAutocomplete {
			maxFooter = agyBoxMaxAutocompleteLines
		}
		if footerNonBlank > maxFooter {
			return 0, 0, 0, false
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
	info, ok := agyBoxInspectWithCols(raw, paneCols)
	if !ok {
		return nil, false
	}
	return info.box, true
}

func agyBoxDigest(raw []byte) (string, bool) {
	return agyBoxDigestWithCols(raw, 0)
}

func agyBoxDigestWithCols(raw []byte, paneCols int) (string, bool) {
	info, ok := agyBoxInspectWithCols(raw, paneCols)
	if !ok {
		return "", false
	}
	return info.digest, true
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
	for i := 1; i < len(box)-1; i++ {
		if agyHasCol0Chevron(box[i]) {
			return box[i][0]
		}
	}
	return 0
}

// agyBoxHasText reports whether an extracted agy box holds any user draft text,
// folded draft lines ("↑/↓ N more lines"), or attached media ("📎").
func agyBoxHasText(box []string) bool {
	if isAgyVirtualSurveyBox(box) || len(box) < 3 {
		return false
	}
	pi := 0
	for i := 1; i < len(box)-1; i++ {
		if agyHasCol0Chevron(box[i]) {
			pi = i
			break
		}
	}
	if pi == 0 {
		return false
	}
	for i := 1; i < pi; i++ {
		if agyAuxMoreLinesRe.MatchString(box[i]) || strings.Contains(box[i], "📎") {
			return true
		}
	}
	for i := pi; i < len(box)-1; i++ {
		if i > pi && agyAuxMoreLinesDownRe.MatchString(box[i]) {
			return true
		}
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

// agyJoinFooterStatusLines collects non-divider, non-ActiveItem status bar lines
// below the input box (e.g. "accept edits · Gemini Carbon\n· high" on 36–53 col
// screens) and joins wrapped status continuations into a single logical line.
func agyJoinFooterStatusLines(lines []string, bot int) string {
	var parts []string
	for i := bot + 1; i < len(lines); i++ {
		t := trimAgyASCIISpace(lines[i])
		if t == "" || isAgyDivider(lines[i]) {
			continue
		}
		if agyActiveItemRowRe.MatchString(lines[i]) || agyFooterMoreRe.MatchString(lines[i]) {
			continue
		}
		parts = append(parts, t)
	}
	return strings.Join(parts, " ")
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
	if joined := agyJoinFooterStatusLines(lines, bot); joined != "" {
		if m := agyModeRe.FindStringSubmatch(joined); m != nil {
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
// (without its leading ">", auxiliary header lines, or "↓ N more lines"), or
// ok=false when the input box is not visible or is in "!" Bash / ":" search /
// "?" survey mode.
func agyInputText(screen string) (string, bool) {
	return agyInputTextWithCols(screen, 0)
}

func agyInputTextWithCols(screen string, paneCols int) (string, bool) {
	info, ok := agyBoxInspectWithCols([]byte(screen), paneCols)
	if !ok || info.isSurvey || info.chevron != '>' {
		return "", false
	}
	if !info.hasVisibleDraft {
		return "", true
	}
	return info.visibleDraft, true
}

// agyDraftMatchesExact reports whether rawDraftLines from agy's PromptModel
// represent the exact sent text verbatim. Prefer agyDraftMatchesExactWithCols
// whenever paneCols is known; with paneCols < 12, multi-line drafts fail closed
// to prevent wrap vs newline ambiguity.
func agyDraftMatchesExact(rawDraftLines []string, wantText string) bool {
	return agyDraftMatchesExactWithCols(rawDraftLines, wantText, 0)
}

// agyWrapParagraph deterministically simulates agy PromptModel line wrapping
// for a single newline-free paragraph at content width avail (= paneCols - 2).
// Kept in strict parity with corrald's agyWrapParagraph and SSH agyPostPastePipe.
func agyWrapParagraph(para string, avail int) []string {
	if para == "" {
		return []string{""}
	}
	var out []string
	var cur strings.Builder
	curW := 0
	pushRunes := func(rs []rune) {
		for _, r := range rs {
			cw := agyRuneDisplayWidth(r)
			if cw < 0 {
				cw = 0
			}
			if curW > 0 && curW+cw > avail {
				out = append(out, trimRightAgyASCIISpace(cur.String()))
				cur.Reset()
				curW = 0
			}
			cur.WriteRune(r)
			curW += cw
		}
	}
	runes := []rune(para)
	n := len(runes)
	i := 0
	for i < n {
		if runes[i] == ' ' || runes[i] == '\t' {
			spStart := i
			spW := 0
			for i < n && (runes[i] == ' ' || runes[i] == '\t') {
				spW++
				i++
			}
			wStart := i
			wW := 0
			for i < n && runes[i] != ' ' && runes[i] != '\t' {
				cw := agyRuneDisplayWidth(runes[i])
				if cw > 0 {
					wW += cw
				}
				i++
			}
			if wStart == i {
				break
			}
			if curW == 0 {
				pushRunes(runes[spStart:wStart])
				pushRunes(runes[wStart:i])
			} else if curW+spW+wW <= avail {
				for _, r := range runes[spStart:i] {
					cur.WriteRune(r)
				}
				curW += spW + wW
			} else {
				out = append(out, trimRightAgyASCIISpace(cur.String()))
				cur.Reset()
				curW = 0
				pushRunes(runes[wStart:i])
			}
		} else {
			wStart := i
			for i < n && runes[i] != ' ' && runes[i] != '\t' {
				i++
			}
			pushRunes(runes[wStart:i])
		}
	}
	out = append(out, trimRightAgyASCIISpace(cur.String()))
	return out
}

func agyWrapWantLines(want string, avail int) []string {
	paras := strings.Split(want, "\n")
	out := make([]string, 0, len(paras))
	for _, p := range paras {
		out = append(out, agyWrapParagraph(p, avail)...)
	}
	return out
}

// agyDraftHasWrapAmbiguity reports whether any physical line break in a
// multi-line rawDraftLines slice at paneCols could represent BOTH an explicit
// newline ("\n") AND either a soft word-wrap (" ") or exact-width hard wrap ("").
//   - Hard wrap ("") is possible ONLY when the previous physical line fills the
//     exact available content width (curW == avail, or curW == avail-1 before a
//     2-column rune).
//   - Soft word-wrap (" ") is possible ONLY when curW + 1 + firstWordW > avail
//     (i.e. 2 + curW + 1 + firstWordW > paneCols) and the next line is not
//     user-indented.
func agyDraftHasWrapAmbiguity(rawDraftLines []string, paneCols int) bool {
	if len(rawDraftLines) <= 1 {
		return false
	}
	if paneCols < 12 {
		return true
	}
	avail := paneCols - 2
	for i := 0; i+1 < len(rawDraftLines); i++ {
		seg := rawDraftLines[i]
		nxt := rawDraftLines[i+1]
		if seg == "" || nxt == "" {
			continue
		}
		curW := agyDisplayWidth(seg)
		canSoft := !isAgyASCIISpace(rune(nxt[0])) && curW+1+agyFirstWordDisplayWidth(nxt) > avail
		canHard := curW == avail || (curW == avail-1 && agyFirstRuneDisplayWidth(nxt) == 2)
		if canSoft || canHard {
			return true
		}
	}
	return false
}

// agyDraftMatchesExactWithCols reports whether rawDraftLines (physical rows
// inside agy's input box with only the 2-col "> "/"  " gutter removed,
// preserving internal blank lines and user indentation) unambiguously match
// wantText under paneCols for sentEnter / in_box authorization:
//   - Single-line drafts match exact verbatim text (right-trimmed of ASCII spaces).
//   - Multi-line drafts fail closed whenever paneCols < 12 OR whenever ANY
//     physical line break has wrap-vs-newline ambiguity (so e.g. 40-col
//     "> abcdefghijklmnopqrstuvwxyz0123456789\n  bar" NEVER auto-authorizes
//     Enter for "...89bar", "...89 bar", or "...89\nbar").
//   - Unambiguous multi-line drafts (short lines, blank lines, indented lines)
//     match strictly line-by-line against explicit "\n" paragraphs.
func agyDraftMatchesExactWithCols(rawDraftLines []string, wantText string, paneCols int) bool {
	want := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(wantText)
	want = strings.TrimRight(want, "\n")
	if want == "" || len(rawDraftLines) == 0 {
		return false
	}
	if len(rawDraftLines) == 1 {
		if strings.ContainsRune(want, '\n') {
			return false
		}
		return rawDraftLines[0] == trimRightAgyASCIISpace(want)
	}
	if paneCols < 12 || agyDraftHasWrapAmbiguity(rawDraftLines, paneCols) {
		return false
	}
	wantLines := strings.Split(want, "\n")
	if len(wantLines) != len(rawDraftLines) {
		return false
	}
	for i, wl := range wantLines {
		if rawDraftLines[i] != trimRightAgyASCIISpace(wl) {
			return false
		}
	}
	return true
}

func agyRunePrefix(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

// agyInInput reports whether a sent message is still sitting in agy's input
// box (for sent-missing diagnosis). Rune-safe and fail-closed on folded/attached
// boxes whose hidden content cannot be verified.
func agyInInput(screen, text string) (waiting, known bool) {
	return agyInInputWithCols(screen, text, 0)
}

func agyInInputWithCols(screen, text string, paneCols int) (waiting, known bool) {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	// Plain captures lack ANSI grey styling, so use rawLines only when ANSI is present.
	var info agyBoxInfo
	var ok bool
	if strings.Contains(body, "\x1b[") {
		info, ok = agyInspectBoxLines(rawLines, plainLines, paneCols)
	} else {
		info, ok = agyInspectBoxLines(nil, plainLines, paneCols)
	}
	if !ok || info.isSurvey || info.chevron != '>' {
		return false, false
	}
	if !info.complete {
		return false, false
	}
	want := strings.TrimRight(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text), "\n")
	if trimAgyASCIISpace(want) == "" {
		return false, true
	}
	if !info.hasVisibleDraft || len(info.rawDraftLines) == 0 {
		return false, true
	}
	if len(info.rawDraftLines) > 1 && (info.paneCols < 12 || agyDraftHasWrapAmbiguity(info.rawDraftLines, info.paneCols)) {
		return false, false
	}
	if agyDraftMatchesExactWithCols(info.rawDraftLines, want, info.paneCols) {
		return true, true
	}
	return false, true
}

// agyTypedWhole reports whether agy's normal ">" input box currently holds the
// complete, exact, unfolded message that was sent (safe to re-press Enter).
// Requires complete == true (no folded lines or attachments), chevron == '>',
// and full end-to-end match preserving blank lines, indentation, and true wrap boundaries.
func agyTypedWhole(screen, text string) bool {
	return agyTypedWholeWithCols(screen, text, 0)
}

func agyTypedWholeWithCols(screen, text string, paneCols int) bool {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	var info agyBoxInfo
	var ok bool
	if strings.Contains(body, "\x1b[") {
		info, ok = agyInspectBoxLines(rawLines, plainLines, paneCols)
	} else {
		info, ok = agyInspectBoxLines(nil, plainLines, paneCols)
	}
	if !ok || info.isSurvey || info.chevron != '>' || !info.complete || !info.hasVisibleDraft {
		return false
	}
	return agyDraftMatchesExactWithCols(info.rawDraftLines, text, info.paneCols)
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
function trim_sp(s,  t) {
  t = s
  sub(/^[ 	]+/, "", t)
  sub(/[ 	]+$/, "", t)
  return t
}
function is_aux_ind_cont(s) {
  if (s !~ /^[ 	]+[^ 	]/) return 0
  if (is_col0_chev(s) || is_div(s)) return 0
  if (s ~ /^[ 	]*(\342\206\221|\342\206\223|\342\226\270|\342\226\272|\342\226\266|\342\226\276|\360\237\223\216|\342\216\277)/) return 0
  return 1
}
function is_aux_notice_canon(s) {
  return (s == "Interrupted \302\267 What should Antigravity CLI do instead?" || s == "Compaction cancelled. Conversation was not compacted." || s == "Interrupted" || s == "Compaction cancelled." || s == "Compaction cancelled")
}
function match_aux_notice(st, bot,  f, mx, ei, k, valid, seams, combos, m, p, cand) {
  if (pl[st] !~ /^[ 	]*\342\216\277[ 	]+/) return 0
  f = pl[st]
  sub(/^[ 	]*\342\216\277[ 	]+/, "", f)
  f = trim_sp(f)
  if (f == "") return 0
  mx = st + 3; if (mx >= bot) mx = bot - 1
  for (ei = mx; ei >= st; ei--) {
    valid = 1
    for (k = st + 1; k <= ei; k++) {
      if (!is_aux_ind_cont(pl[k])) { valid = 0; break }
    }
    if (!valid) continue
    seams = ei - st
    combos = 1; for (k = 0; k < seams; k++) combos *= 2
    for (m = 0; m < combos; m++) {
      cand = f; p = 1
      for (k = 0; k < seams; k++) {
        if (int(m / p) % 2 == 1) cand = cand " " trim_sp(pl[st + 1 + k])
        else cand = cand trim_sp(pl[st + 1 + k])
        p *= 2
      }
      if (is_aux_notice_canon(cand)) return ei + 1
    }
  }
  return 0
}
function match_aux_attach_hdr(st, bot,  is_exp, f, mx, ei, k, valid, seams, combos, m, p, cand) {
  aux_exp = 0
  if (pl[st] ~ /^[ 	]*\342\226\276[ 	]+\360\237\223\216/) is_exp = 1
  else if (pl[st] ~ /^[ 	]*((\342\226\270|\342\226\272|\342\226\266)[ 	]+)?\360\237\223\216/) is_exp = 0
  else return 0
  aux_exp = is_exp
  f = trim_sp(pl[st])
  mx = st + 2; if (mx >= bot) mx = bot - 1
  for (ei = mx; ei > st; ei--) {
    valid = 1
    for (k = st + 1; k <= ei; k++) {
      if (!is_aux_ind_cont(pl[k]) || pl[k] ~ /^[ 	]+[0-9]+\.[ 	]+[^ 	]/) { valid = 0; break }
    }
    if (!valid) continue
    seams = ei - st
    combos = 1; for (k = 0; k < seams; k++) combos *= 2
    for (m = 0; m < combos; m++) {
      cand = f; p = 1
      for (k = 0; k < seams; k++) {
        if (int(m / p) % 2 == 1) cand = cand " " trim_sp(pl[st + 1 + k])
        else cand = cand trim_sp(pl[st + 1 + k])
        p *= 2
      }
      if (tolower(cand) ~ /(\(ctrl\+o[ 	]+to[ 	]+(expand|collapse)\)|[0-9]+(\.[0-9]+)?[ 	]*(b|kb|mb|gb|tb|bytes?)\))$/) return ei + 1
    }
  }
  return st + 1
}
function match_aux_attach_item(st, bot,  f, mx, ei, k, valid, seams, combos, m, p, cand) {
  if (pl[st] !~ /^[ 	]+[0-9]+\.[ 	]+[^ 	]/) return 0
  f = trim_sp(pl[st])
  mx = st + 2; if (mx >= bot) mx = bot - 1
  for (ei = mx; ei >= st; ei--) {
    valid = 1
    for (k = st + 1; k <= ei; k++) {
      if (!is_aux_ind_cont(pl[k]) || pl[k] ~ /^[ 	]+[0-9]+\.[ 	]+[^ 	]/) { valid = 0; break }
    }
    if (!valid) continue
    seams = ei - st
    combos = 1; for (k = 0; k < seams; k++) combos *= 2
    for (m = 0; m < combos; m++) {
      cand = f; p = 1
      for (k = 0; k < seams; k++) {
        if (int(m / p) % 2 == 1) cand = cand " " trim_sp(pl[st + 1 + k])
        else cand = cand trim_sp(pl[st + 1 + k])
        p *= 2
      }
      if (tolower(cand) ~ /^[0-9]+\.[ 	]+.+[ 	]*\302\267[ 	]*[a-z0-9.+-]+\/[a-z0-9.+-]+[ 	]*\302\267[ 	]*[0-9]+(\.[0-9]+)?[ 	]*(b|kb|mb|gb|tb|bytes?)$/) return ei + 1
    }
  }
  return 0
}
function is_modal_phrase(low) {
  return (low ~ /requesting permission|allow once|allow always|allow sandbox bypass|accept this file edit\?|allow creation of this file\?|allow access to this file\?|allow administrator elevation\?|grant requested permission\?|run this command\?|allow calling this tool\?|allow access to this url\?|allow remote debugging\?|allow external directory access\?|do you trust|do you want to|enter confirm|esc skip|esc later|tab amend|ctrl\+g edit\/expand|ctrl\+r review|scroll full command|your answer:|submit all|press enter\/esc to dismiss|esc to dismiss|read-only trajectory view|use \/bots to return|viewing subagent|trajectory \342\200\224 /)
}
function is_modal_pair(a, b,  ta, tb) {
  ta = trim_sp(a); tb = trim_sp(b)
  if (ta == "" || tb == "") return 0
  return is_modal_phrase(tolower(ta " " tb)) || is_modal_phrase(tolower(ta tb))
}
function is_opt_or_q(s, low) {
  return (s ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]/ || s ~ /^[ 	]*\[([ xX]|\342\234\223)\][ 	]/ || low ~ /^[ 	]*question[ 	]+[0-9]+\/[0-9]+/)
}
function is_picker_close(s,  low) {
  low = tolower(s)
  return (low ~ /esc (to )?close|esc back|esc to dismiss/)
}
function is_modal_excl_nb(s,  low) {
  low = tolower(s)
  return (is_opt_or_q(s, low) || is_picker_close(s) || index(s, "\342\206\221/\342\206\223") > 0 || is_modal_phrase(low))
}
function is_active_item_row(s,  low) {
  low = tolower(s)
  if (low ~ /^\342\227\217[ 	]+(\[[0-9][0-9]?:[0-9][0-9](:[0-9][0-9])?\]|(.*[ 	]+)?\((running|working|queued|in progress)\)[ 	]*$)/) return 1
  return (low ~ /^([ 	]+\342\227\217|[ 	]*(\342\227\220|\342\227\213|\342\227\214|\342\226\270|\342\226\272|\342\226\266))[ 	]+(\[[0-9][0-9]?:[0-9][0-9](:[0-9][0-9])?\]|.*[ 	]+(running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)[ 	]*$)/)
}
function is_modal_hard(s,  low) {
  if (s ~ /^\342\227\217[ 	]/ && !is_active_item_row(s)) return 1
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
  if (low ~ /^[ 	]*(\? for shortcuts|esc to cancel|press (\342\206\221|up) to edit queued messages|press \? for help|update available|shift\+tab|bash mode|reverse-i-search|search mode|-- (normal|insert|visual|v-line|replace) --)([ 	]|$)/) return 1
  if (low ~ /^[ 	]*press[ 	]+[^ 	]+([ 	]+[^ 	]+)?[ 	]+again[ 	]+to[ 	]+(exit|detach|send|clear|interrupt|cancel|quit)([^a-z0-9_]|$)/) return 1
  if (low ~ /(^[ 	]*(auto|plan|accept[- ]edits|default)|[ 	][ 	]+(auto|plan|accept[- ]edits))[ 	]+\302\267([ 	]|$)/) return 1
  if (low ~ /^[ 	]*(gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*[ 	]+\302\267[ 	]+(none|low|medium|high|xhigh|max|extra)([ 	]|\302\267|$)/) return 1
  if (low ~ /^[ 	]*\302\267[ 	]*(none|low|medium|high|xhigh|max|extra|\/agents|\/tasks|ai([ 	]+credits)?:[ 	]*[0-9]|[0-9]+[ 	]+(background[ 	]+tasks?|task\(s\)|subagents?))([ 	]|\302\267|$)/) return 1
  if (low ~ /^[ 	]*(\302\267[ 	]*)?ai([ 	]+credits)?:[ 	]*[0-9]/) return 1
  if (low ~ /^[ 	]*(\302\267[ 	]*)?\/(agents|tasks)([ 	]|\302\267|$)/) return 1
  if (low ~ /(\342\232\221[ 	]*[0-9]+[ 	]+needs[ 	]+you|alt\+\[[ 	]*agents)/) return 1
  if (low ~ /^[ 	]*(\342\206\221|\342\206\223)[ 	]+[0-9]+[ 	]+more([ 	]+(lines?|items?|tasks?|subagents?|agents?))?[ 	]*$/) return 1
  if (is_active_item_row(s)) return 1
  return (low ~ /^[ 	]*(\302\267[ 	]*)?[0-9]+[ 	]+(background[ 	]+tasks?|task\(s\)|subagents?)([^a-z0-9_]|$)/)
}
function is_status_tail(s,  low) {
  low = tolower(s)
  if (low ~ /^(none|low|medium|high|xhigh|max|extra)([ 	]+\302\267|[ 	]*$)/) return 1
  if (low ~ /^(auto|plan|accept[- ]edits|default)[ 	]+\302\267/) return 1
  if (low ~ /^(gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*([ 	]+\302\267|[ 	]*$)/) return 1
  return (low ~ /^([0-9]+[ 	]+(background[ 	]+tasks?|task\(s\)|subagents?)|\/(agents|tasks)|ai([ 	]+credits)?:[ 	]*[0-9]|\342\232\221[ 	]*[0-9]+[ 	]+needs[ 	]+you|alt\+\[[ 	]*agents)([ 	]|\302\267|$)/)
}
function is_status_head_only(s,  low) {
  low = tolower(s)
  return (low ~ /^(gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*$/ || low ~ /^(auto|plan|accept[- ]edits|default)$/)
}
function is_wrapped_status_pair(a, b,  ta, tb) {
  ta = trim_sp(a); tb = trim_sp(b)
  if (ta == "" || tb == "") return 0
  if (is_div(a) || is_div(b) || is_active_item_row(a) || is_active_item_row(b)) return 0
  if (is_modal_excl(a) || is_modal_excl(b) || is_col0_chev(a) || is_col0_chev(b) || is_modal_pair(a, b)) return 0
  if (length(ta) >= 2 && substr(ta, length(ta) - 1, 2) == "\302\267" && is_status_tail(tb)) return is_active_footer(ta " " tb)
  if (length(tb) >= 2 && substr(tb, 1, 2) == "\302\267" && (is_active_footer(a) || is_status_head_only(ta))) return is_active_footer(ta " " tb)
  return 0
}
function valid_footer_block(st, en,  i, nb, fl) {
  fb_count = 0
  if (st > en) return 1
  nb = 0
  for (i = st; i <= en; i++) {
    if (pl[i] ~ /^[ 	]*$/) continue
    if (is_col0_chev(pl[i]) || is_modal_excl(pl[i])) return 0
    if (nb > 0 && is_modal_pair(fl[nb], pl[i])) return 0
    fl[++nb] = pl[i]
  }
  i = 1
  while (i <= nb) {
    if (i < nb && is_wrapped_status_pair(fl[i], fl[i+1])) { i += 2; continue }
    if (is_active_footer(fl[i])) { i++; continue }
    return 0
  }
  fb_count = nb
  return 1
}
function is_survey_blocker(s,  low) {
  low = tolower(s)
  return (index(low, "viewing subagent") > 0 || index(low, "read-only trajectory view") > 0 || index(low, "use /bots to return") > 0 || index(low, "trajectory \342\200\224 ") > 0 || index(low, "esc to return") > 0 || index(low, "ctrl+o to return") > 0 || index(low, "transcript \302\267 (") > 0 || index(low, "prev/next prompt") > 0 || index(low, "do you trust") > 0 || index(low, "sign in with google") > 0 || index(low, "authentication required") > 0 || index(low, "run agy login") > 0)
}
function is_survey_footer_reject(s,  low) {
  low = tolower(s)
  return (index(low, "esc to return") > 0 || index(low, "ctrl+o to return") > 0 || index(low, "esc to close") > 0 || index(low, "esc close") > 0 || index(low, "esc back") > 0 || index(low, "esc to dismiss") > 0 || index(low, "esc skip") > 0 || index(low, "esc later") > 0 || index(low, "transcript \302\267 (") > 0)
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
    p_i = end_i - 1
    while (p_i >= 1 && pl[p_i] ~ /^[ 	]*$/) p_i--
    if (p_i >= 1 && !is_working_cancel(pl[p_i]) && !is_survey_footer_reject(pl[p_i]) && is_wrapped_status_pair(pl[p_i], pl[end_i])) { end_i = p_i - 1; skipped += 2; continue }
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
function find_prompt(top, bot,  i, in_exp, nxt) {
  in_exp = 0
  i = top + 1
  while (i < bot) {
    if (pl[i] ~ /^[ 	]*$/) { in_exp = 0; i++; continue }
    if (is_col0_chev(pl[i])) return i
    if (pl[i] ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) { in_exp = 0; i++; continue }
    nxt = match_aux_notice(i, bot)
    if (nxt > i) { in_exp = 0; i = nxt; continue }
    nxt = match_aux_attach_hdr(i, bot)
    if (nxt > i) { in_exp = aux_exp; i = nxt; continue }
    if (in_exp) {
      nxt = match_aux_attach_item(i, bot)
      if (nxt > i) { i = nxt; continue }
    }
    return 0
  }
  return 0
}
function span_has_draft(top, pi, bot,  i, vis) {
  for (i = top + 1; i < pi; i++) {
    if (pl[i] ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/ || index(pl[i], "\360\237\223\216") > 0) return 1
  }
  for (i = pi; i < bot; i++) {
    if (i > pi && pl[i] ~ /^[ 	]*\342\206\223[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) return 1
    vis = (i == pi) ? substr(pl[i], 2) : pl[i]
    gsub(/[ 	]+/, "", vis)
    if (vis != "" && !line_all_grey(raw[i], i == pi)) return 1
  }
  return 0
}
function emit_prompt_box(canon,  ws, i, cand_bot, fn, has_tab, has_ud, prev_nb, shift, r, pi, chev, vis, mx_fn) {
  if (NR < 3) return 0
  max_plain = 0
  if (pane_cols < 12) {
    ws = NR - 119; if (ws < 1) ws = 1
    for (i = ws; i <= NR; i++) {
      if (is_plain_rule(pl[i]) && div_w > max_plain) max_plain = div_w
    }
  }
  cand_bot = 0; fn = 0; has_tab = 0; has_ud = 0; prev_nb = ""
  for (i = NR; i >= 1; i--) {
    if (pl[i] ~ /^[ 	]*$/) continue
    if (is_cand_div(pl[i])) { cand_bot = i; break }
    if (is_col0_chev(pl[i])) return 0
    fn++
    if (fn > 24) return 0
    if (is_modal_hard(pl[i]) || is_picker_close(pl[i]) || (prev_nb != "" && is_modal_pair(pl[i], prev_nb))) return 0
    if (index(pl[i], "\342\206\221/\342\206\223") > 0) has_ud = 1
    if (index(tolower(pl[i]), "tab complete") > 0) has_tab = 1
    prev_nb = pl[i]
  }
  if (cand_bot < 3) return 0
  if (has_ud && !has_tab) return 0
  if (has_tab) {
    if (fn > 20) return 0
  } else {
    if (fn > 14 || !valid_footer_block(cand_bot + 1, NR)) return 0
  }

  for (shift = 0; shift <= 2; shift++) {
    r = 0
    for (i = cand_bot - 1; i >= 1 && cand_bot - i <= 88; i--) {
      if (is_cand_div(pl[i])) { r = i; break }
    }
    if (r < 1 || cand_bot - r < 2) return 0
    pi = find_prompt(r, cand_bot)
    if (pi > 0) {
      if (has_tab && !span_has_draft(r, pi, cand_bot)) return 0
      if (!is_plain_rule(pl[r])) print canon
      else print pl[r]
      for (i = r + 1; i < pi; i++) print pl[i]
      chev = substr(pl[pi], 1, 1)
      for (i = pi; i < cand_bot; i++) {
        if (i > pi && pl[i] ~ /^[ 	]*\342\206\223[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) {
          print pl[i]
          continue
        }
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
    if (!valid_footer_block(r + 1, cand_bot - 1)) return 0
    fn += 1 + fb_count
    mx_fn = has_tab ? 20 : 14
    if (fn > mx_fn) return 0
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

// agyBoxHasTextPipe checks whether validated stdout of agyBoxPipe holds any
// user draft text, folded draft lines ("↑/↓ N more lines"), or attached media
// ("📎"). Relies on agyBoxPipe having already validated lines 2..pi-1 as aux
// headers not starting with col-0 [>!:], avoiding duplicate aux-header parsing.
// Exits 0 if content is present, 1 if empty (or virtual "?" survey box).
const agyBoxHasTextPipe = `LC_ALL=C awk '
{ a[NR] = $0 }
END {
  canon = "\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200"
  if (NR == 3 && a[1] == canon && a[2] == "?" && a[3] == canon) exit 1
  if (NR < 3) exit 1
  pi = 0
  for (i = 2; i < NR; i++) {
    if (a[i] ~ /^[>!:]([ 	]|$)/) { pi = i; break }
  }
  if (!pi) exit 1
  for (i = 2; i < pi; i++) {
    if (a[i] ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/ || index(a[i], "\360\237\223\216") > 0) exit 0
  }
  for (i = pi; i < NR; i++) {
    if (i > pi && a[i] ~ /^[ 	]*\342\206\223[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) exit 0
    t = (i == pi) ? substr(a[i], 2) : a[i]
    gsub(/[ 	]+/, "", t)
    if (t != "") exit 0
  }
  exit 1
}'`

// agyBoxMetaPipe inspects validated stdout of agyBoxPipe and prints
// "<chevron> <lines>" (e.g. "> 3" or "! 2") where lines includes folded
// "↑/↓ N more lines" counts (plus 2 lines of safety margin) clamped to [2, 256].
// Relies on agyBoxPipe having already validated aux headers above pi.
const agyBoxMetaPipe = `LC_ALL=C awk '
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
    if (a[i] ~ /^[>!:]([ 	]|$)/) { pi = i; break }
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

// agyScreenGuardPipe classifies a non-boxed ANSI screen for SSH astop / aescp
// gates (strict POSIX LC_ALL=C awk; only injected for astop / aescp gates).
// Prints one of: "waiting" (approval/question/trust/numbered Q&A), "dialog"
// (non-tool picker, /btw, or subagent view with no working footer),
// "dialog_working" (picker/subagent view while working cancel footer is also
// visible — refused by BOTH astop and aescp), "working" (working cancel footer),
// or "unknown" (unrecognized non-boxed screen — refused by both astop and aescp).
const agyScreenGuardPipe = `tr -d '\000\r' | LC_ALL=C awk '
function strip_sgr(s,  p) { p = s; gsub(/\033\[[0-9;:]*m/, "", p); sub(/[ 	]+$/, "", p); return p }
function trim_sp(s,  t) { t = s; sub(/^[ 	]+/, "", t); sub(/[ 	]+$/, "", t); return t }
function is_div(s) { return (s ~ /^(\342\224\200)(\342\224\200)+.*(\342\224\200)(\342\224\200)+$/ && length(s) >= 12) }
function is_qacont(s) {
  return ((s ~ /^(  |\t| \t)[ 	]*[^ 	]/) && s !~ /^[ 	]*(\342\227\217|\342\216\277|\342\226\270|\342\226\272|\342\226\266|\342\226\276|\342\213\256|\342\224\200|\342\224\201|\?)/ && !is_div(s))
}
function is_wc(s) { return tolower(s) ~ /^[ 	]*esc[ 	]+to[ 	]+cancel([^a-z0-9_]|$)/ }
function is_ask(low) {
  return (low ~ /requesting permission|allow sandbox bypass|accept this file edit\?|allow creation of this file\?|allow access to this file\?|allow administrator elevation\?|grant requested permission\?|run this command\?|allow calling this tool\?|allow access to this url\?|allow remote debugging\?|allow external directory access\?|do you trust|do you want to|tab amend|ctrl\+g edit\/expand|ctrl\+r review|scroll full command|your answer:|submit all|esc skip|esc later/)
}
function is_sub(low) {
  return (low ~ /read-only trajectory view|use \/bots to return|viewing subagent|trajectory \342\200\224 |esc to return|ctrl\+o to return/)
}
function is_pick(low) {
  return (low ~ /quota limit reached|out of ai credits|upgrade to keep going|what went wrong\? select a category|mind telling us more\?|authenticate mcp server:|could not overwrite the file:|\342\232\240 unpair |press enter\/esc to dismiss/)
}
function is_af(s,  low) {
  if (s ~ /^[ 	]*$/) return 1
  low = tolower(s)
  if (is_ask(low) || is_sub(low) || is_pick(low) || index(s, "\342\206\221/\342\206\223") > 0) return 0
  if (s ~ /^(\342\224\200)(\342\224\200)+.*(\342\224\200)(\342\224\200)+$/) return 1
  if (low ~ /^[ 	]*(\? for shortcuts|esc to cancel|press (\342\206\221|up) to edit queued messages|press \? for help|update available|shift\+tab|bash mode|reverse-i-search|search mode|-- (normal|insert|visual|v-line|replace) --)([ 	]|$)/) return 1
  if (low ~ /^[ 	]*press[ 	]+[^ 	]+([ 	]+[^ 	]+)?[ 	]+again[ 	]+to[ 	]+(exit|detach|send|clear|interrupt|cancel|quit)([^a-z0-9_]|$)/) return 1
  if (low ~ /(^[ 	]*(auto|plan|accept[- ]edits|default)|[ 	][ 	]+(auto|plan|accept[- ]edits))[ 	]+\302\267([ 	]|$)/) return 1
  if (low ~ /^[ 	]*(gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*[ 	]+\302\267[ 	]+(none|low|medium|high|xhigh|max|extra)([ 	]|\302\267|$)/) return 1
  if (low ~ /^[ 	]*\302\267[ 	]*(none|low|medium|high|xhigh|max|extra|\/agents|\/tasks|ai([ 	]+credits)?:[ 	]*[0-9]|[0-9]+[ 	]+(background[ 	]+tasks?|task\(s\)|subagents?))([ 	]|\302\267|$)/) return 1
  if (low ~ /^[ 	]*(\302\267[ 	]*)?ai([ 	]+credits)?:[ 	]*[0-9]/ || low ~ /^[ 	]*(\302\267[ 	]*)?\/(agents|tasks)([ 	]|\302\267|$)/) return 1
  if (low ~ /(\342\232\221[ 	]*[0-9]+[ 	]+needs[ 	]+you|alt\+\[[ 	]*agents)/) return 1
  if (low ~ /^[ 	]*(\342\206\221|\342\206\223)[ 	]+[0-9]+[ 	]+more([ 	]+(lines?|items?|tasks?|subagents?|agents?))?[ 	]*$/) return 1
  if (low ~ /^\342\227\217[ 	]+(\[[0-9][0-9]?:[0-9][0-9](:[0-9][0-9])?\]|(.*[ 	]+)?\((running|working|queued|in progress)\)[ 	]*$)/) return 1
  if (low ~ /^([ 	]+\342\227\217|[ 	]*(\342\227\220|\342\227\213|\342\227\214|\342\226\270|\342\226\272|\342\226\266))[ 	]+(\[[0-9][0-9]?:[0-9][0-9](:[0-9][0-9])?\]|.*[ 	]+(running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)[ 	]*$)/) return 1
  return (low ~ /^[ 	]*(\302\267[ 	]*)?[0-9]+[ 	]+(background[ 	]+tasks?|task\(s\)|subagents?)([^a-z0-9_]|$)/)
}
{ pl[NR] = strip_sgr($0) }
END {
  end_i = NR; skipped = 0; has_wc = 0
  while (end_i >= 1 && skipped < 32) {
    if (pl[end_i] ~ /^[ 	]*$/) { end_i--; continue }
    if (is_wc(pl[end_i])) has_wc = 1
    if (is_af(pl[end_i])) { end_i--; skipped++; continue }
    break
  }
  nt = 0
  for (i = end_i; i >= 1 && nt < 12; i--) {
    if (pl[i] ~ /^[ 	]*$/) continue
    if (is_wc(pl[i])) has_wc = 1
    rev[++nt] = pl[i]
  }
  if (nt == 0) { print (has_wc ? "working" : "unknown"); exit }
  foot = ""
  for (i = 1; i <= nt; i++) {
    tl[i] = rev[nt - i + 1]
    tr[i] = trim_sp(tl[i])
    foot = (i == 1 ? tl[i] : foot "\n" tl[i])
  }
  lf = tolower(foot)
  sub_idx = 0; str_idx = 0; ao_idx = 0; ap_idx = 0; has_choice = 0
  for (i = 1; i <= nt; i++) {
    li = tolower(tr[i])
    if (is_sub(li)) sub_idx = i
    if (i > 1 && tr[i-1] != "" && tr[i] != "") {
      if (is_sub(tolower(tr[i-1] " " tr[i])) || is_sub(tolower(tr[i-1] tr[i]))) sub_idx = i
    }
    if (i > 2 && tr[i-2] != "" && tr[i-1] != "" && tr[i] != "") {
      if (is_sub(tolower(tr[i-2] " " tr[i-1] " " tr[i]))) sub_idx = i
    }
    if (is_ask(li) || li ~ /^[ 	]*question[ 	]+[0-9]+\/[0-9]+/) str_idx = i
    if (i > 1 && (is_ask(tolower(tr[i-1] " " tr[i])) || is_ask(tolower(tr[i-1] tr[i])))) str_idx = i
    if (index(li, "allow once") > 0) ao_idx = i
    if (li ~ /(allow always|deny|reject|confirm|skip)/) ap_idx = i
    if (tl[i] ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]*[0-9]+\.[ 	]+[^ 	]/) has_choice = 1
  }
  if (ao_idx > 0 && ap_idx > 0) {
    m_idx = (ao_idx > ap_idx ? ao_idx : ap_idx)
    if (m_idx > str_idx) str_idx = m_idx
  }
  m_end = 0
  for (i = nt; i >= 1; i--) {
    if (tl[i] ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]/) { m_end = i; break }
  }
  qa_idx = 0
  if (m_end > 0 && m_end < nt) {
    m_st = m_end; m_cur = (tl[m_end] ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]*[0-9]+\.[ 	]+[^ 	]/)
    for (i = m_end - 1; i >= 1; i--) {
      if (tl[i] ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]/) {
        m_st = i
        if (tl[i] ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]*[0-9]+\.[ 	]+[^ 	]/) m_cur = 1
        continue
      }
      if (is_qacont(tl[i])) {
        opt_j = 0
        for (j = i - 1; j >= 1 && i - j <= 4; j--) {
          if (tl[j] ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]/) { opt_j = j; break }
          if (!is_qacont(tl[j])) break
        }
        if (opt_j > 0) {
          m_st = opt_j
          if (tl[opt_j] ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]*[0-9]+\.[ 	]+[^ 	]/) m_cur = 1
          i = opt_j
          continue
        }
      }
      break
    }
    if (m_cur) {
      mf = ""
      for (i = m_end + 1; i <= nt; i++) mf = (mf == "" ? tl[i] : mf "\n" tl[i])
      lmf = tolower(mf)
      if (index(lmf, "enter confirm") > 0 || index(lmf, "esc skip") > 0 || index(lmf, "esc later") > 0) {
        qa_idx = nt
      } else if (index(lmf, "esc cancel") > 0 && lmf !~ /(^|[^a-z0-9_])enter[ 	]+(to[ 	]+)?(select|open|resume|save|switch|apply|restore|rewind|view|toggle)([^a-z0-9_]|$)/) {
        if (!(m_st > 1 && is_pick(tolower(tl[m_st - 1])))) qa_idx = nt
      }
    }
  }
  if (qa_idx > str_idx) str_idx = qa_idx
  if (str_idx > 0 && str_idx >= sub_idx) { print "waiting"; exit }
  if (sub_idx > 0) { print (has_wc ? "dialog_working" : "dialog"); exit }
  if (is_pick(lf)) { print (has_wc ? "dialog_working" : "dialog"); exit }
  st = nt - 3; if (st < 1) st = 1
  has_nav = 0; has_esc = 0; is_p = 0
  for (i = st; i <= nt; i++) {
    t = tr[i]
    if (t == "" || is_wc(t)) continue
    lt = tolower(t)
    if (lt ~ /(^|[^a-z0-9_])esc(ape)?[ 	]+(to[ 	]+)?(close|back|go[ 	]+back|dismiss|exit|return|quit|cancel)([^a-z0-9_]|$)/) { is_p = 1; break }
    if (lt ~ /((\342\206\221\/?\342\206\223|\342\206\221\342\206\223|\342\206\220\/?\342\206\222|j\/k)[ 	]*(to[ 	]+)?(move|select|navigate|scroll|switch|browse)|enter[ 	]+(to[ 	]+)?(select|open|switch|view|apply|restore|rewind|resume|toggle))/) has_nav = 1
    if (lt ~ /(^|[^a-z0-9_])esc(ape)?([^a-z0-9_]|$)/) has_esc = 1
  }
  if (is_p || (has_nav && has_esc)) { print (has_wc ? "dialog_working" : "dialog"); exit }
  if (index(lf, "enter confirm") > 0 || index(lf, "\342\206\221/\342\206\223 navigate") > 0 || has_choice) { print "waiting"; exit }
  print (has_wc ? "working" : "unknown")
}'`

// agyPostPastePipe verifies that the post-paste extracted box on stdin holds
// the expected text from want-file "$1" on a col-0 ">" prompt with no
// attachments ("📎") and strict exact wrapped line count & tail verification
// for folded boxes ("↑ F more line(s)").
// Only injected into SSH scripts for afree: paste sends (never on key sends).
const agyPostPastePipe = `LC_ALL=C awk -v cols="${pcols:-0}" -v wf="$1" '
BEGIN {
  for (i = 0; i < 256; i++) ord[sprintf("%c", i)] = i
  want = ""; fw = 1
  while ((getline wl < wf) > 0) {
    gsub(/\000/, "", wl); sub(/\r$/, "", wl)
    if (fw) { want = wl; fw = 0 } else { want = want "\n" wl }
  }
  close(wf)
  sub(/\n+$/, "", want)
}
function cpw(cp) {
  if (cp < 32 || cp == 127) return 0
  if ((cp >= 768 && cp <= 879) || (cp >= 8203 && cp <= 8205) || (cp >= 65024 && cp <= 65039)) return 0
  if (cp >= 65536) return 2
  if ((cp >= 4352 && cp <= 4447) || (cp >= 9001 && cp <= 9002) || (cp >= 11904 && cp <= 42191 && cp != 12351) || (cp >= 44032 && cp <= 55203) || (cp >= 63744 && cp <= 64255) || (cp >= 65040 && cp <= 65049) || (cp >= 65072 && cp <= 65135) || (cp >= 65280 && cp <= 65376) || (cp >= 65504 && cp <= 65510)) return 2
  if ((cp >= 8986 && cp <= 8987) || (cp >= 9193 && cp <= 9196) || cp == 9200 || cp == 9203 || (cp >= 9725 && cp <= 9726) || (cp >= 9748 && cp <= 9749) || (cp >= 9800 && cp <= 9811) || cp == 9855 || cp == 9875 || cp == 9889 || (cp >= 9898 && cp <= 9899) || (cp >= 9917 && cp <= 9918) || (cp >= 9924 && cp <= 9925) || cp == 9934 || cp == 9940 || cp == 9962 || (cp >= 9970 && cp <= 9971) || cp == 9973 || cp == 9978 || cp == 9981 || cp == 9989 || (cp >= 9994 && cp <= 9995) || cp == 10024 || cp == 10060 || cp == 10062 || (cp >= 10067 && cp <= 10069) || cp == 10071 || (cp >= 10133 && cp <= 10135) || cp == 10160 || cp == 10175 || (cp >= 11035 && cp <= 11036) || cp == 11088 || cp == 11093) return 2
  return 1
}
function next_cp(s, pos, n,  b1, b2, b3, b4) {
  b1 = ord[substr(s, pos, 1)]
  if (b1 < 128) { nc_cp = b1; nc_len = 1; return }
  if (b1 >= 192 && b1 < 224 && pos + 1 <= n) { b2 = ord[substr(s, pos+1, 1)]; nc_cp = (b1-192)*64+(b2-128); nc_len = 2; return }
  if (b1 >= 224 && b1 < 240 && pos + 2 <= n) { b2 = ord[substr(s, pos+1, 1)]; b3 = ord[substr(s, pos+2, 1)]; nc_cp = (b1-224)*4096+(b2-128)*64+(b3-128); nc_len = 3; return }
  if (b1 >= 240 && b1 < 248 && pos + 3 <= n) { b2 = ord[substr(s, pos+1, 1)]; b3 = ord[substr(s, pos+2, 1)]; b4 = ord[substr(s, pos+3, 1)]; nc_cp = (b1-240)*262144+(b2-128)*4096+(b3-128)*64+(b4-128); nc_len = 4; return }
  nc_cp = 65533; nc_len = 1
}
function push_word(wstr, avail,  p, wn, cw) {
  wn = length(wstr); p = 1
  while (p <= wn) {
    next_cp(wstr, p, wn)
    cw = cpw(nc_cp)
    if (cur_w > 0 && cur_w + cw > avail) {
      sub(/[ 	]+$/, "", cur_s)
      exp_l[++exp_n] = cur_s
      cur_s = ""; cur_w = 0
    }
    cur_s = cur_s substr(wstr, p, nc_len)
    cur_w += cw
    p += nc_len
  }
}
function wrap_para(para, avail,  n, i, sp_s, sp_w, w_s, w_w, ch) {
  if (para == "") { exp_l[++exp_n] = ""; return }
  cur_s = ""; cur_w = 0
  n = length(para); i = 1
  while (i <= n) {
    ch = substr(para, i, 1)
    if (ch == " " || ch == "\t") {
      sp_s = ""; sp_w = 0
      while (i <= n && (substr(para, i, 1) == " " || substr(para, i, 1) == "\t")) {
        sp_s = sp_s substr(para, i, 1); sp_w++; i++
      }
      w_s = ""; w_w = 0
      while (i <= n && substr(para, i, 1) != " " && substr(para, i, 1) != "\t") {
        next_cp(para, i, n)
        w_s = w_s substr(para, i, nc_len)
        w_w += cpw(nc_cp)
        i += nc_len
      }
      if (w_s == "") break
      if (cur_w == 0) {
        push_word(sp_s, avail)
        push_word(w_s, avail)
      } else if (cur_w + sp_w + w_w <= avail) {
        cur_s = cur_s sp_s w_s
        cur_w += sp_w + w_w
      } else {
        sub(/[ 	]+$/, "", cur_s)
        exp_l[++exp_n] = cur_s
        cur_s = ""; cur_w = 0
        push_word(w_s, avail)
      }
    } else {
      w_s = ""
      while (i <= n && substr(para, i, 1) != " " && substr(para, i, 1) != "\t") {
        next_cp(para, i, n)
        w_s = w_s substr(para, i, nc_len)
        i += nc_len
      }
      push_word(w_s, avail)
    }
  }
  sub(/[ 	]+$/, "", cur_s)
  exp_l[++exp_n] = cur_s
}
{ a[NR] = $0 }
END {
  if (NR < 3 || want == "") exit 1
  pi = 0
  for (i = 2; i < NR; i++) {
    if (a[i] ~ /^[>!:]([ 	]|$)/) { pi = i; break }
  }
  if (!pi || substr(a[pi], 1, 1) != ">") exit 1
  folded_up = 0
  for (i = 2; i < pi; i++) {
    if (index(a[i], "\360\237\223\216") > 0) exit 1
    if (a[i] ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) {
      t = a[i]; sub(/^[ 	]*\342\206\221[ 	]+/, "", t); sub(/[ 	]+more[ 	]+lines?[ 	]*$/, "", t)
      folded_up += (t + 0)
    }
  }
  m = 0
  for (i = pi; i < NR; i++) {
    if (i > pi && a[i] ~ /^[ 	]*\342\206\223[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) exit 1
    if (i == pi) {
      s = substr(a[i], 2)
      if (substr(s, 1, 1) == " ") s = substr(s, 2)
      sub(/[ 	]+$/, "", s)
    } else {
      s = a[i]; sub(/[ 	]+$/, "", s)
      if (substr(s, 1, 2) == "  ") s = substr(s, 3)
    }
    rl[++m] = s
  }
  while (m > 0 && rl[m] == "") m--
  if (m == 0) exit 1
  pcols = (cols ~ /^[0-9]+$/) ? (cols + 0) : 0
  if (folded_up == 0 && m == 1 && index(want, "\n") == 0) {
    w1 = want; sub(/[ 	]+$/, "", w1)
    exit (rl[1] == w1 ? 0 : 1)
  }
  if (pcols < 12) exit 1
  avail = pcols - 2
  exp_n = 0
  np_cnt = split(want, paras, "\n")
  for (i = 1; i <= np_cnt; i++) wrap_para(paras[i], avail)
  if (folded_up == 0) {
    if (m != exp_n) exit 1
    for (i = 1; i <= m; i++) if (rl[i] != exp_l[i]) exit 1
    exit 0
  }
  if (exp_n <= m || folded_up + m != exp_n) exit 1
  for (i = 1; i <= m; i++) if (rl[i] != exp_l[folded_up + i]) exit 1
  exit 0
}'`

// agyQueueDigestPipe extracts ALL active (non-paused) queued messages directly
// above agy's input box on stdin and prints one normalized item per line (exit
// 1 if no active queue exists, if "Queued messages are paused" is present, or
// if the queue extends past the scan limit so completeness cannot be verified).
// Only injected into SSH scripts for asendnow: gates.
const agyQueueDigestPipe = `tr -d '\000\r' | LC_ALL=C awk '
function strip_sgr(s,  p) { p = s; gsub(/\033\[[0-9;:]*m/, "", p); sub(/[ 	]+$/, "", p); return p }
function trim_sp(s,  t) { t = s; sub(/^[ 	]+/, "", t); sub(/[ 	]+$/, "", t); return t }
function is_div(s) { return (s ~ /^(\342\224\200)(\342\224\200)+.*(\342\224\200)(\342\224\200)+$/ && length(s) >= 12) }
{ pl[NR] = strip_sgr($0) }
END {
  while (NR > 0 && pl[NR] == "") NR--
  if (NR < 3) exit 1
  top = 0; bot = 0
  for (i = NR; i >= 2; i--) {
    if (pl[i] ~ /^>([ 	]|$)/) {
      for (j = i - 1; j >= 1 && i - j <= 12; j--) { if (is_div(pl[j])) { top = j; break } }
      for (j = i + 1; j <= NR && j - i <= 88; j++) { if (is_div(pl[j])) { bot = j; break } }
      break
    }
  }
  if (top < 2 || bot <= top) exit 1
  has_foot = 0
  for (i = bot + 1; i <= NR; i++) {
    low = tolower(pl[i])
    if (low ~ /^[ 	]*press[ 	]+(\342\206\221|up)[ 	]+to[ 	]+edit[ 	]+queued[ 	]+messages/ || index(low, "alt+m to send immediately") > 0) { has_foot = 1; break }
  }
  end_i = top - 1
  if (end_i >= 1 && pl[end_i] ~ /^[ 	]*$/) end_i--
  if (end_i < 1) exit 1
  min_s = end_i - 64; if (min_s < 1) min_s = 1
  bs = end_i + 1; saw_hint = 0; pend = 0; bounded = 0
  for (i = end_i; i >= min_s; i--) {
    r = pl[i]; low = tolower(r)
    if (r ~ /^[ 	]*$/) { bounded = 1; break }
    if (low ~ /^[ 	]*queued[ 	]+messages[ 	]+are[ 	]+paused([^a-z0-9_]|$)/) exit 1
    if (r ~ /^[ 	]*(\342\226\270|\342\226\272|\342\226\266)[ 	]+.+/) {
      b = r; sub(/^[ 	]*(\342\226\270|\342\226\272|\342\226\266)[ 	]+/, "", b); b = trim_sp(b)
      if (index(b, "(ctrl+o to expand)") > 0 || index(b, "(ctrl+o to collapse)") > 0) exit 1
      pend = 0; bs = i; continue
    }
    if (low ~ /^[ 	]*press[ 	]+(\342\206\221|up)[ 	]+to[ 	]+edit[ 	]+queued[ 	]+messages/) { if (pend) { bounded = 1; break } saw_hint = 1; bs = i; continue }
    if ((r ~ /^(  |\t)[ 	]*[^ 	]/) && r !~ /^[ 	]*(\342\227\217|\342\216\277|\342\226\270|\342\226\272|\342\226\266|\342\226\276|\342\213\256|\342\224\200|\342\224\201|\?)/ && !is_div(r)) {
      pend = 1; bs = i; continue
    }
    bounded = 1; break
  }
  if (!bounded && min_s > 1) exit 1
  if (bs > end_i) exit 1
  while (bs <= end_i) {
    r = pl[bs]; low = tolower(r)
    if (r ~ /^[ 	]*(\342\226\270|\342\226\272|\342\226\266)[ 	]+.+/ || low ~ /^[ 	]*press[ 	]+(\342\206\221|up)[ 	]+to[ 	]+edit[ 	]+queued[ 	]+messages/) break
    bs++
  }
  ni = 0; has_inline = 0
  for (i = bs; i <= end_i; i++) {
    r = pl[i]; low = tolower(r)
    if (r ~ /^[ 	]*(\342\226\270|\342\226\272|\342\226\266)[ 	]+.+/) {
      b = r; sub(/^[ 	]*(\342\226\270|\342\226\272|\342\226\266)[ 	]+/, "", b); b = trim_sp(b)
      items[++ni] = b; continue
    }
    if (low ~ /^[ 	]*press[ 	]+(\342\206\221|up)[ 	]+to[ 	]+edit[ 	]+queued[ 	]+messages/) continue
    if (ni > 0 && r ~ /^(  |\t)[ 	]*[^ 	]/) items[ni] = items[ni] " " trim_sp(r)
  }
  if (ni == 0) exit 1
  for (i = 1; i <= ni; i++) {
    if (index(items[i], "(ctrl+o to expand)") > 0 || index(items[i], "(ctrl+o to collapse)") > 0) exit 1
    if (items[i] ~ /[ 	]*\(alt\+m to send immediately\)[ 	]*$/) has_inline = 1
  }
  if (!saw_hint && !has_foot && !has_inline) exit 1
  out_n = 0
  for (i = 1; i <= ni; i++) {
    t = items[i]; sub(/[ 	]*\(alt\+m to send immediately\)[ 	]*$/, "", t); t = trim_sp(t)
    if (t == "") t = trim_sp(items[i])
    if (t != "") { print t; out_n++ }
  }
  if (out_n == 0) exit 1
}'`

// agyQueuedBulletRe matches queued user message lines agy renders directly
// above its input box while working or paused, e.g.:
//
//	▸ follow-up prompt text (alt+m to send immediately)
//	Queued messages are paused
//	▸ first queued message
//	  wrapped continuation line
var (
	agyQueuedBulletRe = regexp.MustCompile(`^[ \t]*[▸►▶][ \t]+(.+?)\s*$`)
	agyQueuedHintRe   = regexp.MustCompile(`\s*\(alt\+m to send immediately\)\s*$`)
	agyQueuedPausedRe = regexp.MustCompile(`(?i)^[ \t]*queued[ \t]+messages[ \t]+are[ \t]+paused\b`)
	agyQueuedEditRe   = regexp.MustCompile(`(?i)^[ \t]*press[ \t]+(?:↑|up)[ \t]+to[ \t]+edit[ \t]+queued[ \t]+messages\b`)
	agyQueuedContRe   = regexp.MustCompile(`^(?:  |\t)[ \t]*[^ \t]`)
	agyQueuedNonCont  = regexp.MustCompile(`^[ \t]*(?:●|⎿|▸|►|▶|▾|⋮|─|━|\?)`)
)

// agyQueuedOnScreen extracts queued user messages visible in the contiguous
// queue block immediately above agy's active PromptModel input box.
func agyQueuedOnScreen(screen string) []convo.Queued {
	return agyQueuedOnScreenWithCols(screen, 0)
}

func agyQueuedOnScreenWithCols(screen string, paneCols int) []convo.Queued {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(body), "")
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	top, bot, _, boxed := agyBoxBoundsWithPromptCols(nil, lines, paneCols)
	if !boxed {
		return nil
	}
	hasFooterHint := false
	for i := bot + 1; i < len(lines); i++ {
		if agyQueuedEditRe.MatchString(lines[i]) || strings.Contains(strings.ToLower(lines[i]), "alt+m to send immediately") {
			hasFooterHint = true
			break
		}
	}
	// Anchor strictly to the contiguous queue block immediately above `top`:
	// skip at most 1 blank line directly above the top rule, then walk upward
	// only across valid queue lines (paused header, ▸ items, standalone edit
	// hint, and indented continuations of ▸ items) — stopping immediately on
	// any non-queue line (assistant output, dividers, blank breaks, attachments)
	// so historical scrollback ▸ bullets are NEVER ingested.
	end := top - 1
	if end >= 0 && trimAgyASCIISpace(lines[end]) == "" {
		end--
	}
	if end < 0 {
		return nil
	}
	minStart := max(0, end-64)
	blockStart := end + 1
	sawPausedHeader := false
	sawBlockHint := false
	pendingCont := false
	for i := end; i >= minStart; i-- {
		raw := lines[i]
		if trimAgyASCIISpace(raw) == "" {
			break
		}
		if agyQueuedPausedRe.MatchString(raw) {
			if pendingCont {
				break
			}
			sawPausedHeader = true
			blockStart = i
			// Strict upper boundary: historical ▸ lines immediately above
			// "Queued messages are paused" belong to scrollback, NEVER to
			// the current paused queue.
			break
		}
		if m := agyQueuedBulletRe.FindStringSubmatch(raw); m != nil {
			b := strings.TrimSpace(m[1])
			if strings.Contains(b, "(ctrl+o to expand)") || strings.Contains(b, "(ctrl+o to collapse)") || strings.HasPrefix(b, "📎") {
				break
			}
			pendingCont = false
			blockStart = i
			continue
		}
		if agyQueuedEditRe.MatchString(raw) {
			if pendingCont {
				break
			}
			sawBlockHint = true
			blockStart = i
			continue
		}
		if agyQueuedContRe.MatchString(raw) && !agyQueuedNonCont.MatchString(raw) && !isAgyDivider(raw) {
			pendingCont = true
			blockStart = i
			continue
		}
		break
	}
	if blockStart > end {
		return nil
	}
	// If the top of the walked block had orphan indented continuations with no
	// owning ▸ bullet, trim them off.
	for blockStart <= end {
		raw := lines[blockStart]
		if agyQueuedPausedRe.MatchString(raw) || agyQueuedBulletRe.MatchString(raw) || agyQueuedEditRe.MatchString(raw) {
			break
		}
		blockStart++
	}
	var rawItems []string
	for i := blockStart; i <= end; i++ {
		raw := lines[i]
		if agyQueuedPausedRe.MatchString(raw) {
			continue
		}
		if m := agyQueuedBulletRe.FindStringSubmatch(raw); m != nil {
			rawItems = append(rawItems, strings.TrimSpace(m[1]))
			continue
		}
		if agyQueuedEditRe.MatchString(raw) {
			continue
		}
		if len(rawItems) > 0 && agyQueuedContRe.MatchString(raw) {
			rawItems[len(rawItems)-1] += " " + strings.TrimSpace(raw)
		}
	}
	if len(rawItems) == 0 {
		return nil
	}
	hasInlineHint := false
	for _, it := range rawItems {
		if agyQueuedHintRe.MatchString(it) {
			hasInlineHint = true
			break
		}
	}
	if !sawPausedHeader && !sawBlockHint && !hasFooterHint && !hasInlineHint {
		return nil
	}
	out := make([]convo.Queued, 0, len(rawItems))
	for _, it := range rawItems {
		text := strings.TrimSpace(agyQueuedHintRe.ReplaceAllString(it, ""))
		if text == "" {
			continue
		}
		out = append(out, convo.Queued{Text: text})
	}
	return out
}

// agyActiveQueuedDigestWithCols returns a SHA-256 hex digest of ALL active
// (non-paused) queued messages directly above agy's input box, or ok=false if
// no active queue is present, the box is absent/non-empty/non-">" or the queue
// is paused ("Queued messages are paused") or extends past the scan limit.
// Kept in strict parity with corrald's agyActiveQueuedDigestWithCols and SSH's
// agyQueueDigestPipe.
func agyActiveQueuedDigestWithCols(screen string, paneCols int) (string, bool) {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, lines := splitAgyScreenLines(body)
	var info agyBoxInfo
	var ok bool
	if strings.Contains(body, "\x1b[") {
		info, ok = agyInspectBoxLines(rawLines, lines, paneCols)
	} else {
		info, ok = agyInspectBoxLines(nil, lines, paneCols)
	}
	if !ok || info.isSurvey || info.chevron != '>' || info.hasVisibleDraft || info.hasFoldedDraft || info.hasAttachments {
		return "", false
	}
	top, bot := info.top, info.bot
	hasFooterHint := false
	for i := bot + 1; i < len(lines); i++ {
		if agyQueuedEditRe.MatchString(lines[i]) || strings.Contains(strings.ToLower(lines[i]), "alt+m to send immediately") {
			hasFooterHint = true
			break
		}
	}
	end := top - 1
	if end >= 0 && trimAgyASCIISpace(lines[end]) == "" {
		end--
	}
	if end < 0 {
		return "", false
	}
	minStart := max(0, end-64)
	blockStart := end + 1
	sawBlockHint := false
	pendingCont := false
	bounded := false
	for i := end; i >= minStart; i-- {
		raw := lines[i]
		if trimAgyASCIISpace(raw) == "" {
			bounded = true
			break
		}
		if agyQueuedPausedRe.MatchString(raw) {
			return "", false
		}
		if m := agyQueuedBulletRe.FindStringSubmatch(raw); m != nil {
			b := strings.TrimSpace(m[1])
			if strings.Contains(b, "(ctrl+o to expand)") || strings.Contains(b, "(ctrl+o to collapse)") {
				return "", false
			}
			pendingCont = false
			blockStart = i
			continue
		}
		if agyQueuedEditRe.MatchString(raw) {
			if pendingCont {
				bounded = true
				break
			}
			sawBlockHint = true
			blockStart = i
			continue
		}
		if agyQueuedContRe.MatchString(raw) && !agyQueuedNonCont.MatchString(raw) && !isAgyDivider(raw) {
			pendingCont = true
			blockStart = i
			continue
		}
		bounded = true
		break
	}
	if !bounded && minStart > 0 {
		return "", false
	}
	if blockStart > end {
		return "", false
	}
	for blockStart <= end {
		raw := lines[blockStart]
		if agyQueuedBulletRe.MatchString(raw) || agyQueuedEditRe.MatchString(raw) {
			break
		}
		blockStart++
	}
	var rawItems []string
	for i := blockStart; i <= end; i++ {
		raw := lines[i]
		if m := agyQueuedBulletRe.FindStringSubmatch(raw); m != nil {
			rawItems = append(rawItems, strings.TrimSpace(m[1]))
			continue
		}
		if agyQueuedEditRe.MatchString(raw) {
			continue
		}
		if len(rawItems) > 0 && agyQueuedContRe.MatchString(raw) {
			rawItems[len(rawItems)-1] += " " + strings.TrimSpace(raw)
		}
	}
	if len(rawItems) == 0 {
		return "", false
	}
	hasInlineHint := false
	for _, it := range rawItems {
		if strings.Contains(it, "(ctrl+o to expand)") || strings.Contains(it, "(ctrl+o to collapse)") {
			return "", false
		}
		if agyQueuedHintRe.MatchString(it) {
			hasInlineHint = true
		}
	}
	if !sawBlockHint && !hasFooterHint && !hasInlineHint {
		return "", false
	}
	items := make([]string, 0, len(rawItems))
	for _, it := range rawItems {
		text := strings.TrimSpace(agyQueuedHintRe.ReplaceAllString(it, ""))
		if text == "" {
			text = strings.TrimSpace(it)
		}
		if text == "" {
			continue
		}
		items = append(items, text)
	}
	if len(items) == 0 {
		return "", false
	}
	sum := sha256.Sum256([]byte(strings.Join(items, "\n") + "\n"))
	return hex.EncodeToString(sum[:]), true
}

const agyQueuedFailGrace = 6 * time.Second

// agyWaits checks whether an Antigravity CLI pane is currently waiting on a
// permission prompt, question, or trust dialog — and in the same ~1ms read
// captures any queued messages (active or paused) visible above agy's input box.
// Cached on st for convoTitleTTL (2s) and invalidated immediately on any press/reply.
// On clean read, replaces st.agyQueued immediately (clearing vanished queues);
// on transient read error, retains cached queue briefly (6s) before clearing;
// on pane/session rebind, clears immediately.
func (s *Server) agyWaits(ctx context.Context, sess *term.Session, st *convoState) bool {
	b := st.bind
	who := strings.Join([]string{b.Pane, strconv.FormatInt(b.PID, 10), strconv.FormatInt(b.Start, 10), b.Session}, "\x00")
	if st.agyQueuedFor != "" && st.agyQueuedFor != who {
		st.agyQueued = nil
		st.agyQueuedFor = ""
		st.agyQueuedAt = time.Time{}
	}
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
	if err == nil {
		var queued []convo.Queued
		if !waits {
			queued = agyQueuedOnScreenWithCols(screen, paneCols)
		}
		st.agyQueued = queued
		st.agyQueuedAt = began
		st.agyQueuedFor = who
		if m := agyModeOnScreenWithCols(screen, paneCols); m != "" {
			st.agyMode, st.agyModeAt, st.agyModeFor = m, began, who
		}
	} else {
		// Transient read error: retain briefly for the same bind, then expire.
		if st.agyQueuedFor != who || time.Since(st.agyQueuedAt) >= agyQueuedFailGrace {
			st.agyQueued = nil
			st.agyQueuedFor = ""
			st.agyQueuedAt = time.Time{}
		}
	}
	st.agyWaitAt, st.agyWaitFor, st.agyWait, st.agyWaitFail, st.agyWaitFailAt = began, who, waits, err != nil, time.Now()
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
