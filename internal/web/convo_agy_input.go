package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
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
agy_conv_hint() {
  [ -r "$1/cmdline" ] || return 0
  tr '\0' '\001' <"$1/cmdline" 2>/dev/null | awk 'BEGIN { RS = "\001" }
    NR == 1 { next }
    want { want = 0; v = tolower($0); if (length(v) == 36 && v ~ /^[0-9a-f-]+$/) hint = v; next }
    skip { skip = 0; next }
    /^--$/ { exit }
    /^(--conversation|--resume|-r)$/ { want = 1; next }
    /^(--conversation=|--resume=|-r=)/ {
      sub(/^[^=]*=/, ""); v = tolower($0)
      if (length(v) == 36 && v ~ /^[0-9a-f-]+$/) hint = v
      next
    }
    /^(-i|--prompt-interactive|--add-dir|--agent|--effort|--hub-port|--input-format|--json-schema|--log-file|--mode|--model|--output-format|--print-timeout|--project|--settings)$/ { skip = 1; next }
    END { if (hint != "") print hint }'
}
agy_fds() {
  agysid= agylog= agybase=
  agynl=$(printf '\nx'); agynl=${agynl%x}
  _awant=
  if [ -n "${2:-}" ] && [ "$2" != 00000000-0000-0000-0000-000000000000 ]; then
    _awant=$(printf '%s' "$2" | tr 'A-F' 'a-f')
  fi
  _abestfd=-1 _abestid= _abestbase= _anlocks=0 _aseen=
  for fd in "$1"/fd/*; do
    l=$(readlink "$fd" 2>/dev/null) || continue
    case $l in
    *"$agynl"*) continue;;
    */presence/????????-????-????-????-????????????.lock)
      id=${l##*/}; id=${id%.lock}
      case $id in *[!0-9a-fA-F-]*) continue;; esac
      _aid=$(printf '%s' "$id" | tr 'A-F' 'a-f')
      _abase=${l%/presence/*}
      if [ -n "$_awant" ] && [ "$_aid" = "$_awant" ]; then
        _abestid=$_aid _abestbase=$_abase
        break
      fi
      _anlocks=$((_anlocks + 1))
      _aseen="${_aseen}${agynl}${_aid}	${_abase}"
      _afdn=${fd##*/}
      case $_afdn in
      ''|*[!0-9]*)
        if [ -z "$_abestid" ]; then _abestid=$_aid _abestbase=$_abase; fi ;;
      *)
        if [ "$_abestfd" -lt 0 ] || [ "$_afdn" -lt "$_abestfd" ]; then
          _abestfd=$_afdn _abestid=$_aid _abestbase=$_abase
        fi ;;
      esac ;;
    esac
  done
  if [ -z "$_awant" ] && [ "$_anlocks" -ge 2 ]; then
    _ahint=$(agy_conv_hint "$1")
    if [ -n "$_ahint" ]; then
      _arest=$_aseen
      while [ -n "$_arest" ]; do
        _arest=${_arest#"$agynl"}
        _aline=${_arest%%"$agynl"*}
        if [ "$_aline" = "$_arest" ]; then _arest=; else _arest=${_arest#*"$agynl"}; fi
        _asid=${_aline%%	*}
        if [ "$_asid" = "$_ahint" ]; then
          _abestid=$_asid _abestbase=${_aline#*	}
          break
        fi
      done
    fi
  fi
  if [ -n "$_abestid" ]; then
    agysid=$_abestid agybase=$_abestbase
    cand="$agybase/brain/$agysid/.system_generated/logs/transcript_full.jsonl"
    [ -f "$cand" ] && agylog=$cand
  fi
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

func isAgyVirtualSurveyBox(box []string) bool {
	return len(box) == 3 && box[0] == agyCanonicalTopRule && box[1] == "?" && box[2] == agyCanonicalTopRule
}

// Auxiliary header and folded-line patterns inside agy's PromptModel box.
var (
	agyAuxMoreLinesRe       = regexp.MustCompile(`^[ \t]*↑[ \t]+[0-9]+[ \t]+more[ \t]+lines?[ \t]*$`)
	agyAuxMoreLinesDownRe   = regexp.MustCompile(`^[ \t]*↓[ \t]+[0-9]+[ \t]+more[ \t]+lines?[ \t]*$`)
	agyCollapsedPasteRe     = regexp.MustCompile(`\[Pasted text #[1-9][0-9]* (?:\+[1-9][0-9]* lines|[1-9][0-9]* chars)\]`)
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
	agyOptionOneLineRe      = regexp.MustCompile(`^[ \t]*(?:[>›❯][ \t]*)?1\.[ \t]`)
	agyFooterCheckboxLineRe = regexp.MustCompile(`^[ \t]*\[[ xX✓]\][ \t]`)
	agyCol0AssistantRe      = regexp.MustCompile(`^●[ \t]`)
	agyActiveItemRowRe      = regexp.MustCompile(`(?i)^(?:●[ \t]+(?:\[[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?\]|(?:.*[ \t]+)?\((?:running|working|queued|in progress)\)[ \t]*$)|(?:[ \t]+●|[ \t]*[◐◑◒◓○◌▸►▶⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏✽✢✳✶✻✼])[ \t]+(?:\[[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?\]|(?:agent|bash|run|command|task|timer|tool|mcp|skill)\([^)\n]*|.*(?:\.\.\.|…)[ \t]*$|.*[ \t]+(?:running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)[ \t]*$))`)
	agyActiveSummaryRe      = regexp.MustCompile(`(?i)^[ \t]*(?:·[ \t]*)?[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?)(?:[^a-z0-9_]|$)`)
	agyFooterMoreRe         = regexp.MustCompile(`(?i)^[ \t]*[↑↓][ \t]+[0-9]+[ \t]+more(?:[ \t]+(?:lines?|items?|tasks?|subagents?|agents?))?[ \t]*$`)
	agyFooterStatusRe       = regexp.MustCompile(`(?i)(?:^[ \t]*(?:\? for shortcuts|esc to cancel|hold shift \(or alt\) to select text|press (?:↑|up) to edit queued messages|press \? for help|update available|shift\+tab|bash mode|reverse-i-search|search mode|-- (?:normal|insert|visual|v-line|replace) --)(?:[ \t]|$)|^[ \t]*press[ \t]+[^ \t]+(?:[ \t]+[^ \t]+)?[ \t]+again[ \t]+to[ \t]+(?:exit|detach|send|clear|interrupt|cancel|quit)(?:[^a-z0-9_]|$)|^[ \t]*(?:auto|plan|accept[- ]edits|default)[ \t]+·(?:[ \t]|$)|[ \t]{2,}(?:auto|plan|accept[- ]edits)[ \t]+·(?:[ \t]|$)|^[ \t]*(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .():_-]*[ \t]+·[ \t]+(?:none|low|medium|high|xhigh|max|extra)(?:[ \t·]|$)|^[ \t]*·[ \t]*(?:none|low|medium|high|xhigh|max|extra|/agents|/tasks|ai(?:[ \t]+credits)?:[ \t]*[0-9]|[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?))(?:[ \t·]|$)|^[ \t]*(?:·[ \t]*)?ai(?:[ \t]+credits)?:[ \t]*[0-9]|^[ \t]*(?:·[ \t]*)?/(?:agents|tasks)(?:[ \t·]|$)|⚑[ \t]*[0-9]+[ \t]+needs[ \t]+you|alt\+\[[ \t]*agents)`)
	agyStatusTailRe         = regexp.MustCompile(`(?i)^(?:(?:none|low|medium|high|xhigh|max|extra)(?:[ \t]+·|[ \t]*$)|(?:auto|plan|accept[- ]edits|default)[ \t]+·|(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .():_-]*(?:[ \t]+·|[ \t]*$)|(?:[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?)|/(?:agents|tasks)|ai(?:[ \t]+credits)?:[ \t]*[0-9]|⚑[ \t]*[0-9]+[ \t]+needs[ \t]+you|alt\+\[[ \t]*agents)(?:[ \t·]|$))`)
	agyStatusHeadOnlyRe     = regexp.MustCompile(`(?i)^(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .():_-]*$|^(?:auto|plan|accept[- ]edits|default)$`)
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
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

var (
	agySubagentEscDenyRe      = regexp.MustCompile(`(?i)\besc(?:ape)?[ \t]+(?:to[ \t]+)?deny\b`)
	agySubagentSelectRangeRe  = regexp.MustCompile(`(?i)\b1-[2-9][ \t]+select\b`)
	agySubagentApprovalHeadRe = regexp.MustCompile(`(?i)\bsubagent\b.*(?:needs[ \t]+approval|waiting[ \t]+for[ \t]+approval|awaiting[ \t]+approval|tool[ \t]+confirmation|wants[ \t]+to[ \t]+run|requesting[ \t]+permission|approval[ \t]+required|pending[ \t]+approval)`)
	agySubagentApproveTitleRe = regexp.MustCompile(`(?i)(?:subagent[ \t]+approval|approve[ \t]+subagent)`)
	agyApprovalOptionOrCueRe  = regexp.MustCompile(`(?i)(?:^[ \t]*(?:[>›❯][ \t]*)?[0-9]+\.[ \t]+\S|^[ \t]*[>›❯][ \t]+(?:allow|approve|deny|reject|yes|no)\b|\b(?:allow once|allow always|deny|reject|confirm|cancel|1-[2-9][ \t]+select|enter[ \t]+confirm|esc(?:ape)?[ \t]+(?:to[ \t]+)?deny)\b)`)
	agyToolApprNumOptRe       = regexp.MustCompile(`^[ \t]*(?:[>›❯][ \t]*)?[1-9][.)][ \t]+\S`)
	agyToolApprCurOptRe       = regexp.MustCompile(`^[ \t]*[>›❯][ \t]+\S`)
	agyToolApprWordOptRe      = regexp.MustCompile(`(?i)^[ \t]*(?:yes|no|allow|deny|approve|reject)\b`)
	agyToolApprFooterCueRe    = regexp.MustCompile(`(?i)\b(?:enter[ \t]+confirm|esc(?:ape)?[ \t]+cancel|esc(?:ape)?[ \t]+(?:to[ \t]+)?deny|esc[ \t]+skip|esc[ \t]+later|tab[ \t]+amend)\b|(?:↑/?↓|↑↓)[ \t]+navigate\b`)
	agyToolApprQuestionRe     = regexp.MustCompile(`(?i)^[ \t]*question[ \t]+[0-9]+/[0-9]+`)
	agyFenceLineRe            = regexp.MustCompile("^[ \t]*(?:```|~~~)")
	agyCloseFenceLineRe       = regexp.MustCompile("^[ \t]*(?:```|~~~)[ \t]*$")
	agyNuxCardLineRe          = regexp.MustCompile(`^[ \t]*┃`)
	hex16Digest               = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

var (
	agySteadySpinnerRe     = regexp.MustCompile(`^([ \t]*)(?:⠋|⠙|⠹|⠸|⠼|⠴|⠦|⠧|⠇|⠏|◐|◑|◒|◓|○|◌|✽|✢|✳|✶|✻|✼)([ \t]+)`)
	agySteadyTrailDurRe    = regexp.MustCompile(`[ \t]*·[ \t]*[0-9]+[hms](?:[ \t]*[0-9]+[hms])*$`)
	agySteadyParenDurRe    = regexp.MustCompile(`[ \t]*\([0-9]+[hms](?:[ \t]*[0-9]+[hms])*\)`)
	agySteadyTimerPrefixRe = regexp.MustCompile(`\[[0-9]{2}:[0-9]{2}:[0-9]{2}\][ \t]+[0-9]+[hms][0-9hms]*[ \t]+timer[ \t]+running`)
)

func agySteadyNormalizeLine(line string) string {
	l := trimRightAgyASCIISpace(line)
	l = agySteadySpinnerRe.ReplaceAllString(l, "${1} ${2}")
	l = agySteadyTrailDurRe.ReplaceAllString(l, "")
	l = agySteadyParenDurRe.ReplaceAllString(l, "")
	l = agySteadyTimerPrefixRe.ReplaceAllString(l, "[timer] timer running")
	return trimRightAgyASCIISpace(l)
}

func agyScreenDigest16(raw []byte) string {
	norm := lookNormalized(raw)
	s := strings.ReplaceAll(string(norm), "\r", "")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = agySteadyNormalizeLine(l)
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		sum := sha256.Sum256(nil)
		return hex.EncodeToString(sum[:])[:16]
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\n"))
	return hex.EncodeToString(sum[:])[:16]
}

func stripAgyCardBorders(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimLeft(s, "│┃╭╮╰╯┌┐└┘─━ ")
	s = strings.TrimRight(s, "│┃╭╮╰╯┌┐└┘─━ ")
	return strings.TrimSpace(s)
}

func agyTextHasSubagentApprovalActionBar(s string) bool {
	if s == "" {
		return false
	}
	if agySubagentEscDenyRe.MatchString(s) {
		return true
	}
	low := strings.ToLower(s)
	if agySubagentSelectRangeRe.MatchString(s) && (strings.Contains(low, "confirm") || strings.Contains(low, "deny") || strings.Contains(low, "navigate")) {
		return true
	}
	if strings.Contains(low, "navigate") && strings.Contains(low, "select") && strings.Contains(low, "confirm") {
		return true
	}
	if strings.Contains(low, "enter confirm") && strings.Contains(low, "deny") {
		return true
	}
	return false
}

func agyTextHasSubagentApprovalHeader(s string) bool {
	if s == "" {
		return false
	}
	return agySubagentApprovalHeadRe.MatchString(s) || agySubagentApproveTitleRe.MatchString(s)
}

func agyIsInsideFenceBefore(plainLines []string, idx int) bool {
	fences := 0
	for i := 0; i < idx && i < len(plainLines); i++ {
		if agyFenceLineRe.MatchString(plainLines[i]) {
			fences++
		}
	}
	return fences%2 == 1
}

func agyIsInsideClosedFence(plainLines []string, idx, maxEnd int) bool {
	if !agyIsInsideFenceBefore(plainLines, idx) {
		return false
	}
	if maxEnd <= 0 || maxEnd > len(plainLines) {
		maxEnd = len(plainLines)
	}
	for j := idx + 1; j < maxEnd; j++ {
		lj := plainLines[j]
		if strings.HasPrefix(lj, "• ") || agyCol0AssistantRe.MatchString(lj) {
			return false
		}
		if agyCloseFenceLineRe.MatchString(lj) {
			return true
		}
	}
	return false
}

func agyIsInsideAssistantBubbleQuoteBounded(plainLines []string, idx, maxEnd int) bool {
	if idx < 0 || idx >= len(plainLines) {
		return false
	}
	if agyIsInsideClosedFence(plainLines, idx, maxEnd) {
		return true
	}
	l := plainLines[idx]
	if strings.ContainsAny(l, "│┃╭┌") {
		return false
	}
	if agyCol0AssistantRe.MatchString(l) {
		return true
	}
	if len(l) >= 2 && (l[0] == ' ' && l[1] == ' ' || l[0] == '\t') {
		for j := idx - 1; j >= 0 && idx-j <= 16; j-- {
			lj := plainLines[j]
			if trimAgyASCIISpace(lj) == "" || isAgyDivider(lj) || strings.ContainsAny(lj, "╭┌╰└─━") {
				break
			}
			if agyCol0AssistantRe.MatchString(lj) {
				return true
			}
		}
	}
	return false
}

func agyFenceMaxEndFor(n, idx, skipStart int) int {
	if skipStart >= 0 && idx < skipStart {
		return skipStart
	}
	return n
}

func agyBlockHasApprovalCueNear(plainLines []string, idx, skipStart, skipEnd int) bool {
	n := len(plainLines)
	lo := max(0, idx-8)
	hi := min(n-1, idx+10)
	for j := lo; j <= hi; j++ {
		if skipStart >= 0 && j >= skipStart && j <= skipEnd {
			continue
		}
		raw := plainLines[j]
		if trimAgyASCIISpace(raw) == "" {
			continue
		}
		if agyIsInsideAssistantBubbleQuoteBounded(plainLines, j, agyFenceMaxEndFor(n, j, skipStart)) {
			continue
		}
		clean := stripAgyCardBorders(raw)
		if agyTextHasSubagentApprovalActionBar(clean) || agyApprovalOptionOrCueRe.MatchString(clean) {
			return true
		}
	}
	return false
}

func agyHasSubagentApprovalCard(plainLines []string) bool {
	return agyHasSubagentApprovalCardExcluding(plainLines, -1, -1)
}

func agyHasSubagentApprovalCardExcluding(plainLines []string, skipStart, skipEnd int) bool {
	n := len(plainLines)
	if n == 0 {
		return false
	}
	checked := 0
	prevClean := ""
	prevIdx := -1
	for i := n - 1; i >= 0 && checked < 36; i-- {
		if skipStart >= 0 && i >= skipStart && i <= skipEnd {
			prevClean = ""
			prevIdx = -1
			continue
		}
		raw := plainLines[i]
		if trimAgyASCIISpace(raw) == "" {
			prevClean = ""
			prevIdx = -1
			continue
		}
		checked++
		if agyIsInsideAssistantBubbleQuoteBounded(plainLines, i, agyFenceMaxEndFor(n, i, skipStart)) {
			prevClean = ""
			prevIdx = -1
			continue
		}
		clean := stripAgyCardBorders(raw)
		if agyTextHasSubagentApprovalActionBar(clean) {
			return true
		}
		if agyTextHasSubagentApprovalHeader(clean) && agyBlockHasApprovalCueNear(plainLines, i, skipStart, skipEnd) {
			return true
		}
		if prevClean != "" && prevIdx == i+1 && clean != "" {
			joinedSp := clean + " " + prevClean
			joinedTight := clean + prevClean
			if agyTextHasSubagentApprovalActionBar(joinedSp) || agyTextHasSubagentApprovalActionBar(joinedTight) {
				return true
			}
			if (agyTextHasSubagentApprovalHeader(joinedSp) || agyTextHasSubagentApprovalHeader(joinedTight)) &&
				agyBlockHasApprovalCueNear(plainLines, i, skipStart, skipEnd) {
				return true
			}
		}
		prevClean = clean
		prevIdx = i
	}
	return false
}

func agyHasSubagentApprovalAboveBox(plainLines []string, top int) bool {
	if top <= 0 || top > len(plainLines) {
		return false
	}
	i := top - 1
	blanks := 0
	for i >= 0 && trimAgyASCIISpace(plainLines[i]) == "" {
		blanks++
		if blanks > 1 {
			return false
		}
		i--
	}
	scanned := 0
	prevClean := ""
	prevIdx := -1
	hasHeader := false
	hasCue := false
	for ; i >= 0 && scanned < 16; i-- {
		raw := plainLines[i]
		if trimAgyASCIISpace(raw) == "" {
			break
		}
		if agyCol0AssistantRe.MatchString(raw) || strings.HasPrefix(raw, "• ") || agyFenceLineRe.MatchString(raw) {
			break
		}
		scanned++
		if agyIsInsideClosedFence(plainLines, i, top) {
			break
		}
		clean := stripAgyCardBorders(raw)
		if agyTextHasSubagentApprovalActionBar(clean) {
			return true
		}
		if agyTextHasSubagentApprovalHeader(clean) {
			hasHeader = true
		}
		if agyApprovalOptionOrCueRe.MatchString(clean) {
			hasCue = true
		}
		if prevClean != "" && prevIdx == i+1 && clean != "" {
			joinedSp := clean + " " + prevClean
			joinedTight := clean + prevClean
			if agyTextHasSubagentApprovalActionBar(joinedSp) || agyTextHasSubagentApprovalActionBar(joinedTight) {
				return true
			}
			if agyTextHasSubagentApprovalHeader(joinedSp) || agyTextHasSubagentApprovalHeader(joinedTight) {
				hasHeader = true
			}
		}
		if hasHeader && hasCue {
			return true
		}
		prevClean = clean
		prevIdx = i
	}
	return false
}

func agyHasUnboundToolApprovalAboveBox(plainLines []string, top int) bool {
	if top <= 0 || top > len(plainLines) {
		return false
	}
	i := top - 1
	blanks := 0
	for i >= 0 && trimAgyASCIISpace(plainLines[i]) == "" {
		blanks++
		if blanks > 2 {
			return false
		}
		i--
	}
	scanned := 0
	hasAskHdr := false
	hasFooter := false
	hasCursorOpt := false
	numOptCount := 0
	curOptCount := 0
	wordOptCount := 0
	hitAsst := false
	prevClean := ""
	prevIdx := -1
	for ; i >= 0 && scanned < 24; i-- {
		raw := plainLines[i]
		if trimAgyASCIISpace(raw) == "" {
			prevClean = ""
			prevIdx = -1
			continue
		}
		if agyCol0AssistantRe.MatchString(raw) {
			hitAsst = true
			break
		}
		if strings.HasPrefix(raw, "• ") {
			break
		}
		if agyFenceLineRe.MatchString(raw) {
			if agyIsInsideClosedFence(plainLines, i, top) {
				break
			}
			continue
		}
		if !hasFooter && (strings.HasPrefix(raw, "> ") || strings.HasPrefix(raw, ">\t")) {
			continue
		}
		scanned++
		if agyIsInsideClosedFence(plainLines, i, top) {
			continue
		}
		clean := stripAgyCardBorders(raw)
		low := strings.ToLower(clean)
		for _, w := range agyStrongAsking {
			if strings.Contains(low, w) {
				hasAskHdr = true
				break
			}
		}
		if agyToolApprQuestionRe.MatchString(clean) {
			hasAskHdr = true
		}
		if prevClean != "" && prevIdx == i+1 && clean != "" {
			sp := strings.ToLower(clean + " " + prevClean)
			tight := strings.ToLower(clean + prevClean)
			for _, w := range agyStrongAsking {
				if strings.Contains(sp, w) || strings.Contains(tight, w) {
					hasAskHdr = true
					break
				}
			}
		}
		if agyToolApprNumOptRe.MatchString(clean) {
			numOptCount++
			if agyToolApprCurOptRe.MatchString(clean) {
				hasCursorOpt = true
			}
		} else if agyToolApprCurOptRe.MatchString(clean) {
			curOptCount++
			hasCursorOpt = true
		} else if agyToolApprWordOptRe.MatchString(clean) && len(clean) <= 48 && !strings.Contains(clean, "。") && !strings.Contains(clean, ". ") {
			wordOptCount++
		}
		if agyToolApprFooterCueRe.MatchString(clean) {
			hasFooter = true
		}
		prevClean = clean
		prevIdx = i
	}
	totalOpts := numOptCount
	if hasCursorOpt {
		totalOpts = numOptCount + curOptCount + wordOptCount
	}
	if totalOpts < 2 {
		return false
	}
	if hitAsst && !hasFooter {
		return false
	}
	return hasFooter || hasAskHdr
}

// agyFeedbackSurveyFooterStart reports whether plainLines (when no PromptModel
// box is present) ends with agy 1.6.3's ProactiveFeedbackModel view
// ("How's the CLI experience so far? Help us improve:" + "[1] Good ... [0] Skip")
// directly above an optional status/ActiveItems footer (allowing "esc to cancel"
// and "Hold Shift (or Alt) to select text"), while strictly rejecting
// subagentApprovalCard, top-level/approval blockers, fenced code blocks,
// assistant "● " bubble quotes, and duplicate survey blocks elsewhere on screen.
// Kept in strict 3-way parity with agySurveyPipe and corrald's screen_helpers.go.
func agyFeedbackSurveyFooterStart(plainLines []string) (footerStart int, ok bool) {
	_, footerStart, _, ok = agyDetectFeedbackSurveyLines(plainLines)
	return footerStart, ok
}

func agyDetectFeedbackSurveyLines(plainLines []string) (surveyStart, footerStart int, hasWorkingCancel, ok bool) {
	n := len(plainLines)
	if n < 2 {
		return 0, 0, false, false
	}
	if agyHasSubagentApprovalCard(plainLines) {
		return 0, 0, false, false
	}
	scanStart := max(0, n-50)
	for i := scanStart; i < n; i++ {
		if isAgySurveyBlockerLine(plainLines[i]) {
			return 0, 0, false, false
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
		if isAgySurveyFooterRejectLine(l) {
			return 0, 0, false, false
		}
		if agyWorkingCancelRe.MatchString(l) {
			hasWorkingCancel = true
			end--
			skipped++
			continue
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
		if prev >= 0 && !isAgySurveyFooterRejectLine(plainLines[prev]) && isAgyWrappedStatusPair(plainLines[prev], l) {
			if agyWorkingCancelRe.MatchString(plainLines[prev]) {
				hasWorkingCancel = true
			}
			end = prev - 1
			skipped += 2
			continue
		}
		break
	}
	if end < 0 {
		return 0, 0, false, false
	}
	footerStart = end + 1
	nb := 0
	acc := ""
	surveyStart = -1
	allIndented := true
	for i := end; i >= 0 && nb < 10; i-- {
		l := plainLines[i]
		if trimAgyASCIISpace(l) == "" {
			continue
		}
		if agyCol0AssistantRe.MatchString(l) || agyFenceLineRe.MatchString(l) {
			return 0, 0, false, false
		}
		if strings.HasPrefix(strings.TrimSpace(l), "│") || strings.HasPrefix(strings.TrimSpace(l), "┃") || strings.HasPrefix(l, ">") {
			return 0, 0, false, false
		}
		if isAgyFeedbackSurveyLineExcluded(l) {
			return 0, 0, false, false
		}
		bsq := agySurveySqueeze(l)
		if bsq == "" {
			continue
		}
		if !(len(l) >= 2 && (l[0] == ' ' && l[1] == ' ' || l[0] == '\t')) {
			allIndented = false
		}
		acc = bsq + acc
		nb++
		if len(acc) > len(agySurveyCanonicalSqueezed) || !strings.HasSuffix(agySurveyCanonicalSqueezed, acc) {
			return 0, 0, false, false
		}
		if acc == agySurveyCanonicalSqueezed {
			surveyStart = i
			break
		}
	}
	if surveyStart < 0 {
		return 0, 0, false, false
	}
	// P0-4: unbound tool approval anywhere in the active screen or above the
	// survey strictly outranks ProactiveFeedbackModel.
	if agyClassifyNonBoxed(plainLines) == "waiting" || (surveyStart > 0 && agyClassifyNonBoxed(plainLines[:surveyStart]) == "waiting") {
		return 0, 0, false, false
	}
	if agyIsInsideFenceBefore(plainLines, surveyStart) {
		return 0, 0, false, false
	}
	for i := surveyStart - 1; i >= 0; i-- {
		l := plainLines[i]
		if trimAgyASCIISpace(l) == "" || isAgyDivider(l) {
			break
		}
		if strings.HasPrefix(l, "> ") || strings.HasPrefix(l, ">\t") {
			return 0, 0, false, false
		}
		if allIndented && agyCol0AssistantRe.MatchString(l) {
			return 0, 0, false, false
		}
	}
	if allIndented {
		for i := surveyStart - 1; i >= 0 && surveyStart-i <= 20; i-- {
			l := plainLines[i]
			if isAgyDivider(l) {
				break
			}
			if agyCol0AssistantRe.MatchString(l) {
				return 0, 0, false, false
			}
		}
	}
	var aboveSq strings.Builder
	for i := 0; i < surveyStart; i++ {
		aboveSq.WriteString(agySurveySqueeze(plainLines[i]))
	}
	above := aboveSq.String()
	if strings.Contains(above, "how'sthecliexperiencesofar?") || strings.Contains(above, "[1]good[2]fine[3]bad[0]skip") {
		return 0, 0, false, false
	}
	return surveyStart, footerStart, hasWorkingCancel, true
}

func agyScreenShowsFeedbackSurvey(plainLines []string) bool {
	_, ok := agyFeedbackSurveyFooterStart(plainLines)
	return ok
}

// agyDetectFeedbackSurveyFromRaw inspects an ANSI or plain agy screen and
// returns the 16-hex survey_digest, whether "esc to cancel" is in the footer,
// whether any assistant "● " output line appears above the survey, and ok=true
// ONLY when ProactiveFeedbackModel is actively displayed (not a PromptModel
// box, not subagentApprovalCard, not quoted/fenced/duplicated).
func agyDetectFeedbackSurveyFromRaw(raw []byte, paneCols int) (surveyDigest string, hasWorkingCancel bool, hasAssistantAbove bool, ok bool) {
	body, hdrCols := unwrapAgyScreenColsStr(string(raw))
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	if _, _, _, hasBox := agyBoxBoundsWithPromptCols(rawLines, plainLines, paneCols); hasBox {
		return "", false, false, false
	}
	surveyStart, _, hasWC, sok := agyDetectFeedbackSurveyLines(plainLines)
	if !sok {
		return "", false, false, false
	}
	for i := 0; i < surveyStart; i++ {
		if agyCol0AssistantRe.MatchString(plainLines[i]) {
			hasAssistantAbove = true
			break
		}
	}
	return agyScreenDigest16([]byte(body)), hasWC, hasAssistantAbove, true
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
	hasCollapsedPaste    bool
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

func agyIsInlineFoldUp(plainLines []string, promptIdx, bot int) bool {
	return promptIdx+1 < bot && len(plainLines[promptIdx]) > 1 && agyAuxMoreLinesRe.MatchString(plainLines[promptIdx][1:])
}

func agyBoxSpanHasUserDraft(rawLines, plainLines []string, top, promptIdx, bot int) bool {
	hasFolded, hasAttach := agySpanAuxFlags(plainLines, top, promptIdx, bot)
	inlineFoldUp := agyIsInlineFoldUp(plainLines, promptIdx, bot) && (rawLines == nil || agyLineAllGrey(rawLines[promptIdx], true))
	if hasFolded || hasAttach || inlineFoldUp {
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
		return agyBoxInfo{}, false
	}
	chev := plainLines[promptIdx][0]
	hasFolded, hasAttach := agySpanAuxFlags(plainLines, top, promptIdx, bot)
	inlineFoldUp := agyIsInlineFoldUp(plainLines, promptIdx, bot) && (rawLines == nil || agyLineAllGrey(rawLines[promptIdx], true))
	if inlineFoldUp {
		hasFolded = true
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
	var visLines []string
	var rawDraftLines []string
	var displayParts []string
	hasVisible := false
	hasExtraIndent := false
	hasBlankDraftLine := false
	hasNonStandardGutter := false
	lastVisibleRawIdx := -1
	for i := promptIdx; i < bot; i++ {
		if i == promptIdx && inlineFoldUp {
			if rawLines != nil {
				out[i-top] = string(chev) + " " + trimAgyASCIISpace(plainLines[i][1:]) + "\t"
			} else {
				out[i-top] = plainLines[i]
			}
			continue
		}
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
	joinedDisplay := strings.Join(displayParts, " ")
	hasCollapsedPaste := len(displayParts) > 0 && agyCollapsedPasteRe.MatchString(joinedDisplay)
	visDraft := joinedDisplay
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
		hasCollapsedPaste:    hasCollapsedPaste,
		hasExtraIndent:       hasExtraIndent,
		hasBlankDraftLine:    hasBlankDraftLine,
		hasNonStandardGutter: hasNonStandardGutter,
		complete:             !hasFolded && !hasAttach && !hasCollapsedPaste,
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

var (
	agyPosRunCompletedBulletRe = regexp.MustCompile(`^[ \t]*(?:●|✓|✔|✗|✘)(?:[ \t]|$)`)
	agyPosRunCompletedStepRe   = regexp.MustCompile(`^•[ \t]+(?:Explored|Ran|Edited|Created|Read|Searched|Wrote|Updated|Deleted)\b`)
	agyPosRunUserBulletRe      = regexp.MustCompile(`^•[ \t]`)
	agyIdleBoxActiveFooterRe   = regexp.MustCompile(`(?i)^[ \t]*esc[ \t]+to[ \t]+cancel\b|^[ \t]*[\x{2800}-\x{28FF}✽✢✳✶✻✼][ \t]+\S|^[ \t]*(?:working|thinking)\.{0,3}(?:[ \t]*\([0-9]+[smh][0-9smh ]*\)|[ \t]+·|[ \t]*$)`)
	agyIdleBoxActiveAboveRe    = regexp.MustCompile(`(?i)^[ \t]*[\x{2800}-\x{28FF}◐◓◑◒✽✢✳✶✻✼][ \t]+\S|^[ \t]*[○◐◌][ \t]+(?:running|working|thinking|generating|executing|reading|writing|editing|searching)\b`)
	agyIdleBoxStandaloneVerbRe = regexp.MustCompile(`(?i)^[ \t]{0,2}(?:thinking|working)(?:\.{3}|…)(?:[ \t]*\([0-9]+[smh][0-9smh ]*\))?[ \t]*$`)
	agyAltMSendNowRe           = regexp.MustCompile(`(?i)\balt\+m[ \t]+to[ \t]+send[ \t]+immediately\b`)
)

func agyHasAuxInterruptNotice(lines []string, top, promptIdx int) bool {
	for i := top + 1; i < promptIdx; i++ {
		loc := agyAuxNoticeStartRe.FindStringIndex(lines[i])
		if loc == nil {
			continue
		}
		first := trimAgyASCIISpace(lines[i][loc[1]:])
		if first == "" {
			continue
		}
		maxEnd := min(promptIdx-1, i+3)
		for end := maxEnd; end >= i; end-- {
			valid := true
			parts := make([]string, 0, end-i+1)
			parts = append(parts, first)
			for k := i + 1; k <= end; k++ {
				if !isAgyAuxIndentedCont(lines[k]) {
					valid = false
					break
				}
				parts = append(parts, trimAgyASCIISpace(lines[k]))
			}
			if !valid {
				continue
			}
			if agyJoinCombosMatch(parts, func(s string) bool {
				return s == "Interrupted · What should Antigravity CLI do instead?" || s == "Interrupted"
			}) {
				return true
			}
		}
	}
	return false
}

// agyScreenIdleBoxState classifies whether an Antigravity CLI live pane screen
// currently displays an idle PromptModel input box (no working footer, no
// approval/picker/search modal, and no active foreground running indicator),
// and whether the box's auxiliary header contains AGY's explicit interrupt
// notice ("Interrupted · What should Antigravity CLI do instead?" / "Interrupted").
func agyScreenIdleBoxState(screen string, paneCols int) (isIdleBox bool, hasInterruptNotice bool) {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	var inspectRaw []string
	if strings.Contains(body, "\x1b[") {
		inspectRaw = rawLines
	}
	info, ok := agyInspectBoxLines(inspectRaw, plainLines, paneCols)
	if !ok || info.isSurvey || info.chevron == ':' {
		return false, false
	}
	if agyHasSubagentApprovalAboveBox(plainLines, info.top) ||
		agyHasUnboundToolApprovalAboveBox(plainLines, info.top) ||
		agyHasSubagentApprovalCardExcluding(plainLines, info.top, info.bot) {
		return false, false
	}
	hasQueuedCue := false
	hasPausedCue := false
	for _, fl := range plainLines[info.bot+1:] {
		if trimAgyASCIISpace(fl) == "" {
			continue
		}
		low := strings.ToLower(fl)
		if agyWorkingCancelRe.MatchString(fl) ||
			isAgyPickerHardCloseLine(fl) ||
			strings.Contains(low, "tab complete") ||
			strings.Contains(fl, "↑/↓") ||
			strings.Contains(low, "reverse-i-search") ||
			strings.Contains(low, "search mode") ||
			agyAltMSendNowRe.MatchString(fl) ||
			agyIdleBoxActiveFooterRe.MatchString(fl) {
			return false, false
		}
		if agyTmuxQueuedCueRe.MatchString(fl) {
			hasQueuedCue = true
		}
		if agyTmuxPausedCueRe.MatchString(fl) {
			hasPausedCue = true
		}
	}
	checked := 0
	for i := info.top - 1; i >= 0 && checked < 24; i-- {
		l := plainLines[i]
		if trimAgyASCIISpace(l) == "" {
			continue
		}
		checked++
		if isAgyDivider(l) {
			continue
		}
		// Stop upward scan at completed assistant/tool turn boundaries so
		// historical "○ Running (...)" or "⠋ Thinking..." above a newer
		// completed turn never poisons the current idle check.
		if agyPosRunCompletedBulletRe.MatchString(l) ||
			agyPosRunCompletedStepRe.MatchString(l) ||
			agyCol0AssistantRe.MatchString(l) {
			break
		}
		if agyQueuedPausedRe.MatchString(l) {
			hasPausedCue = true
			continue
		}
		if agyAltMSendNowRe.MatchString(l) {
			return false, false
		}
		if agyTmuxQueuedCueRe.MatchString(l) {
			if agyTmuxPausedCueRe.MatchString(l) {
				hasPausedCue = true
			} else {
				hasQueuedCue = true
			}
			continue
		}
		if agyPosRunUserBulletRe.MatchString(l) || agyHasCol0Chevron(l) {
			continue
		}
		low := strings.ToLower(l)
		if strings.Contains(low, "tab complete") ||
			strings.Contains(low, "reverse-i-search") ||
			strings.Contains(low, "search mode") {
			return false, false
		}
		if agyIdleBoxActiveAboveRe.MatchString(l) ||
			agyIdleBoxStandaloneVerbRe.MatchString(l) {
			return false, false
		}
	}
	if hasQueuedCue && !hasPausedCue {
		return false, false
	}
	return true, agyHasAuxInterruptNotice(plainLines, info.top, info.promptIdx)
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

func agyAnchoredTailLinesWith24(lines []string) (tail12, tail24 []string, hasWorkingCancel bool) {
	// Anchor strictly at the bottom of the screen: skip only contiguous
	// trailing blank lines, status bars, and ActiveItemsModel task/subagent
	// rows (bounded at 32 lines), then inspect at most 12 non-blank lines for
	// general dialog/picker checks and up to 24 non-blank lines for wrapped
	// numbered Q&A menus so stale scrollback can never trigger a false popup.
	end := len(lines) - 1
	skipped := 0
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
	for i := end; i >= 0 && len(tail24) < 24; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if len(tail24) < 12 && agyWorkingCancelRe.MatchString(lines[i]) {
			hasWorkingCancel = true
		}
		tail24 = append(tail24, lines[i])
	}
	// Restore top-to-bottom order for line-anchored patterns.
	for l, r := 0, len(tail24)-1; l < r; l, r = l+1, r-1 {
		tail24[l], tail24[r] = tail24[r], tail24[l]
	}
	if len(tail24) > 12 {
		tail12 = tail24[len(tail24)-12:]
	} else {
		tail12 = tail24
	}
	return tail12, tail24, hasWorkingCancel
}

func agyAnchoredTailLines(lines []string) ([]string, bool) {
	tail12, _, hasWorkingCancel := agyAnchoredTailLinesWith24(lines)
	return tail12, hasWorkingCancel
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

func agyLineHasNonToolPickerPhrase(line string) bool {
	low := strings.ToLower(line)
	for _, w := range agyNonToolPickerPhrases {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

var agyQANonContMarkerRe = regexp.MustCompile(`^(?:[>!:●⎿▸►▶▾⋮]|[ \t]*(?:●|⎿|▸|►|▶|▾|⋮|─|━)|(?i)\?[ \t]+for[ \t]+shortcuts(?:[ \t]|$))`)

func agyIsNumberedQAContLine(line string) bool {
	if trimAgyASCIISpace(line) == "" || isAgyDivider(line) {
		return false
	}
	if agyQANonContMarkerRe.MatchString(line) || agyFooterOptionLineRe.MatchString(line) {
		return false
	}
	if agyLineHasNonToolPickerPhrase(line) {
		return false
	}
	return true
}

func agyMenuHasActivePickerHeader(tail24 []string, menuStart int, isConfirmFoot bool) bool {
	if menuStart <= 0 {
		return false
	}
	if agyLineHasNonToolPickerPhrase(tail24[menuStart-1]) {
		return true
	}
	if isConfirmFoot {
		return false
	}
	// Allow at most 2 non-question subtitle lines between a picker title and
	// option 1 (never crossing a question line ending in '?', divider, or
	// assistant bullet such as "Which color?").
	for k := 1; k <= 3 && menuStart-k >= 0; k++ {
		l := tail24[menuStart-k]
		if agyLineHasNonToolPickerPhrase(l) {
			return true
		}
		t := trimAgyASCIISpace(l)
		if t == "" || strings.HasSuffix(t, "?") || isAgyDivider(l) || agyCol0AssistantRe.MatchString(l) {
			return false
		}
	}
	return false
}

// agyTailNumberedQAMenuIdx reports the bottom-most line index (in tail12
// coordinates) of an active numbered Q&A / confirmation menu anchored at the
// bottom of tail24 (e.g. "Which color?\n› 1. Red\n  2. Blue\nEnter confirm ·
// Esc cancel"), immune to col-0 / multi-line wrapped option continuations and
// historical non-tool picker headings such as "Quota limit reached" further up
// in scrollback.
func agyTailNumberedQAMenuIdx(tail24 []string, tail12Len int) int {
	if len(tail24) == 0 || tail12Len <= 0 {
		return -1
	}
	menuEnd := -1
	for i := len(tail24) - 1; i >= 0; i-- {
		if agyFooterOptionLineRe.MatchString(tail24[i]) {
			menuEnd = i
			break
		}
	}
	if menuEnd < 0 || menuEnd+1 >= len(tail24) {
		return -1
	}
	foot := strings.Join(tail24[menuEnd+1:], "\n")
	lowFoot := strings.ToLower(foot)
	isConfirmFoot := strings.Contains(lowFoot, "enter confirm") || strings.Contains(lowFoot, "esc skip") || strings.Contains(lowFoot, "esc later")
	isCancelFoot := strings.Contains(lowFoot, "esc cancel") && !agyPickerEnterActionRe.MatchString(foot)
	isAnyEscDialogFoot := isConfirmFoot || isCancelFoot || agyPickerEscWordRe.MatchString(foot)
	if !isAnyEscDialogFoot {
		return -1
	}
	menuStart := menuEnd
	hasCursor := agyChoiceCursorRe.MatchString(tail24[menuEnd])
	for i := menuEnd - 1; i >= 0; i-- {
		if agyFooterOptionLineRe.MatchString(tail24[i]) {
			menuStart = i
			if agyChoiceCursorRe.MatchString(tail24[i]) {
				hasCursor = true
			}
			continue
		}
		if agyIsNumberedQAContLine(tail24[i]) {
			optIdx := -1
			for j := i - 1; j >= 0 && i-j <= 10; j-- {
				if agyFooterOptionLineRe.MatchString(tail24[j]) {
					optIdx = j
					break
				}
				if !agyIsNumberedQAContLine(tail24[j]) {
					break
				}
			}
			if optIdx >= 0 {
				menuStart = optIdx
				if agyChoiceCursorRe.MatchString(tail24[optIdx]) {
					hasCursor = true
				}
				i = optIdx
				continue
			}
		}
		break
	}
	if !hasCursor {
		for i := menuEnd - 1; i >= 0; i-- {
			if isAgyDivider(tail24[i]) || agyCol0AssistantRe.MatchString(tail24[i]) {
				break
			}
			if agyChoiceCursorRe.MatchString(tail24[i]) {
				hasCursor = true
				if i < menuStart {
					menuStart = i
				}
				break
			}
		}
	}
	if !agyOptionOneLineRe.MatchString(tail24[menuStart]) {
		return tail12Len - 1
	}
	if (!isConfirmFoot && !isCancelFoot) || !hasCursor {
		return -1
	}
	if agyMenuHasActivePickerHeader(tail24, menuStart, isConfirmFoot) {
		return -1
	}
	return tail12Len - 1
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
	if agyHasSubagentApprovalCard(plainLines) {
		return "waiting"
	}
	tail, tail24, hasWorkingCancel := agyAnchoredTailLinesWith24(plainLines)
	if len(tail) == 0 {
		if hasWorkingCancel {
			return "working"
		}
		return "unknown"
	}
	strongIdx := max(agyTailLastStrongAskingIdx(tail), agyTailNumberedQAMenuIdx(tail24, len(tail)))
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
	// working footers, nuxCard left-bar hints ("┃ esc to dismiss"), and the
	// non-blocking CLI experience feedback strip.
	start := max(0, len(tail)-4)
	hasNav := false
	hasEsc := false
	for _, l := range tail[start:] {
		if agyNuxCardLineRe.MatchString(l) {
			continue
		}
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
// approval/question/subagentApprovalCard prompt).
func agyEscPanelSafe(raw []byte, paneCols int) bool {
	body, hdrCols := unwrapAgyScreenColsStr(string(raw))
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	if strings.TrimSpace(strings.Join(plainLines, "")) == "" {
		return false
	}
	if _, _, _, hasRawBox := agyBoxBoundsWithPromptColsOpt(rawLines, plainLines, paneCols, false); hasRawBox {
		return false
	}
	if agyHasSubagentApprovalCard(plainLines) {
		return false
	}
	cls := agyClassifyNonBoxed(plainLines)
	if cls == "waiting" {
		return false
	}
	if agyScreenShowsFeedbackSurvey(plainLines) {
		return false
	}
	switch cls {
	case "dialog", "subagent":
		return true
	default:
		return false
	}
}

// agyHasSubagentApprovalOrUnboundApproval reports whether an agy screen is
// showing subagentApprovalCard or any unbound tool approval / question / trust
// dialog that MUST NOT receive keys via look / look:<digest> or panel channels.
func agyHasSubagentApprovalOrUnboundApproval(raw []byte, paneCols int) bool {
	body, hdrCols := unwrapAgyScreenColsStr(string(raw))
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, plainLines := splitAgyScreenLines(body)
	if top, bot, _, hasRawBox := agyBoxBoundsWithPromptColsOpt(rawLines, plainLines, paneCols, false); hasRawBox {
		return agyHasSubagentApprovalAboveBox(plainLines, top) || agyHasUnboundToolApprovalAboveBox(plainLines, top) || agyHasSubagentApprovalCardExcluding(plainLines, top, bot)
	}
	if agyHasSubagentApprovalCard(plainLines) {
		return true
	}
	return agyClassifyNonBoxed(plainLines) == "waiting"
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
	if errors.Is(agyNotBoxedErr(lines), errAgyAsks) {
		return true
	}
	return false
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
	return agyBoxBoundsWithPromptColsOpt(rawLines, plainLines, paneCols, true)
}

func agyBoxBoundsWithPromptColsOpt(rawLines, plainLines []string, paneCols int, checkSubagentAbove bool) (top, bot, promptIdx int, ok bool) {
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
			if !(hasTabComplete && strings.HasPrefix(l, ">") && len(l) > 1 && isAgyASCIISpace(rune(l[1])) && trimAgyASCIISpace(l[1:]) != "") {
				return 0, 0, 0, false
			}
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
			if checkSubagentAbove && (agyHasSubagentApprovalAboveBox(plainLines, r) || agyHasUnboundToolApprovalAboveBox(plainLines, r)) {
				return 0, 0, 0, false
			}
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
// its input box (or, when a narrow status bar omits the right-hand mode label,
// from the empty input box's grey mode placeholder): "auto", "plan",
// "acceptEdits", or "default" when the input box is present with no mode
// indicator; "" when the input box is absent.
var (
	agyModeRe            = regexp.MustCompile(`(?:^|\s{2,})(auto|plan|accept[- ]edits)\s+·`)
	agyModePlaceholderRe = regexp.MustCompile(`(?i)^(auto mode|accept[- ]edits(?: mode)?|plan mode):`)
)

func agyModeOnScreen(screen string) string {
	return agyModeOnScreenWithCols(screen, 0)
}

func agyModeOnScreenWithCols(screen string, paneCols int) string {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	if paneCols < 12 && hdrCols >= 12 {
		paneCols = hdrCols
	}
	rawLines, lines := splitAgyScreenLines(body)
	hasANSI := strings.Contains(body, "\x1b[")
	var optRaw []string
	if hasANSI {
		optRaw = rawLines
	}
	top, bot, promptIdx, ok := agyBoxBoundsWithPromptCols(optRaw, lines, paneCols)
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
	if ok && promptIdx == bot-1 && len(lines[promptIdx]) > 1 && lines[promptIdx][0] == '>' {
		hasFolded, hasAttach := agySpanAuxFlags(lines, top, promptIdx, bot)
		if !hasFolded && !hasAttach && hasANSI && agyLineAllGrey(rawLines[promptIdx], true) {
			if m := agyModePlaceholderRe.FindStringSubmatch(trimAgyASCIISpace(lines[promptIdx][1:])); m != nil {
				switch strings.ToLower(m[1]) {
				case "auto mode":
					return "auto"
				case "plan mode":
					return "plan"
				default:
					return "acceptEdits"
				}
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

// agyDraftHasWrapAmbiguity reports whether rawDraftLines has multi-line wrap
// vs explicit-newline ambiguity. Because bubbles/textarea strips arbitrary
// trailing spaces on soft-wrapped rows (so e.g. 40-col 34*'x' + "  bar" renders
// identically to 34*'x' + "\nbar"), any multi-line physical screen fails closed
// for asynchronous Enter-only auto-submit (sentEnter / in_box).
func agyDraftHasWrapAmbiguity(rawDraftLines []string, paneCols int) bool {
	return len(rawDraftLines) > 1
}

// agyDraftMatchesExactWithCols reports whether rawDraftLines (physical rows
// inside agy's input box with only the 2-col "> "/"  " gutter removed)
// unambiguously match wantText for sentEnter / in_box authorization:
//   - Only single-line drafts without explicit newlines or trailing ASCII
//     spaces (which terminals strip) can be verified verbatim.
//   - Any multi-line draft fails closed because soft-wrap trailing-space
//     stripping makes wrapped vs newline-separated drafts indistinguishable.
func agyDraftMatchesExactWithCols(rawDraftLines []string, wantText string, paneCols int) bool {
	want := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(wantText)
	want = strings.TrimRight(want, "\n")
	if want == "" || len(rawDraftLines) == 0 {
		return false
	}
	return len(rawDraftLines) == 1 &&
		!strings.ContainsRune(want, '\n') &&
		want == trimRightAgyASCIISpace(want) &&
		rawDraftLines[0] == want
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
	if agyDraftHasWrapAmbiguity(info.rawDraftLines, info.paneCols) {
		return false, false
	}
	if len(info.rawDraftLines) == 1 && !strings.ContainsRune(want, '\n') && want != trimRightAgyASCIISpace(want) && info.rawDraftLines[0] == trimRightAgyASCIISpace(want) {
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
  return (low ~ /^([ 	]+\342\227\217|[ 	]*(\342\227\220|\342\227\221|\342\227\222|\342\227\223|\342\227\213|\342\227\214|\342\226\270|\342\226\272|\342\226\266|\342\240\213|\342\240\231|\342\240\271|\342\240\270|\342\240\274|\342\240\264|\342\240\246|\342\240\247|\342\240\207|\342\240\217|\342\234\275|\342\234\242|\342\234\263|\342\234\266|\342\234\273|\342\234\274))[ 	]+(\[[0-9][0-9]?:[0-9][0-9](:[0-9][0-9])?\]|(agent|bash|run|command|task|timer|tool|mcp|skill)\([^)]*|.*(\.\.\.|\342\200\246)[ 	]*$|.*[ 	]+(running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)[ 	]*$)/)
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
  if (low ~ /^[ 	]*(\? for shortcuts|esc to cancel|hold shift \(or alt\) to select text|press (\342\206\221|up) to edit queued messages|press \? for help|update available|shift\+tab|bash mode|reverse-i-search|search mode|-- (normal|insert|visual|v-line|replace) --)([ 	]|$)/) return 1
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
function strip_card_b(s,  t) {
  t = trim_sp(s)
  gsub(/^(\342\224\202|\342\224\203|\342\225\255|\342\225\256|\342\225\257|\342\225\260|\342\224\214|\342\224\220|\342\224\224|\342\224\230|\342\224\200|\342\224\201|[ 	])+/, "", t)
  gsub(/(\342\224\202|\342\224\203|\342\225\255|\342\225\256|\342\225\257|\342\225\260|\342\224\214|\342\224\220|\342\224\224|\342\224\230|\342\224\200|\342\224\201|[ 	])+$/, "", t)
  return trim_sp(t)
}
function is_sa_bar_box(s,  low) {
  if (s == "") return 0
  low = tolower(s)
  if (low ~ /(^|[^a-z0-9_])esc(ape)?[ 	]+(to[ 	]+)?deny([^a-z0-9_]|$)/) return 1
  if (low ~ /(^|[^a-z0-9_])1-[2-9][ 	]+select([^a-z0-9_]|$)/ && (index(low, "confirm") > 0 || index(low, "deny") > 0 || index(low, "navigate") > 0)) return 1
  if (index(low, "navigate") > 0 && index(low, "select") > 0 && index(low, "confirm") > 0) return 1
  if (index(low, "enter confirm") > 0 && index(low, "deny") > 0) return 1
  return 0
}
function is_sa_hdr_box(s,  low) {
  if (s == "") return 0
  low = tolower(s)
  if (low ~ /(^|[^a-z0-9_])subagent([^a-z0-9_]|$).*(needs[ 	]+approval|waiting[ 	]+for[ 	]+approval|awaiting[ 	]+approval|tool[ 	]+confirmation|wants[ 	]+to[ 	]+run|requesting[ 	]+permission|approval[ 	]+required|pending[ 	]+approval)/) return 1
  if (low ~ /(subagent[ 	]+approval|approve[ 	]+subagent)/) return 1
  return 0
}
function is_sa_cue_box(s,  low) {
  if (s == "") return 0
  low = tolower(s)
  if (s ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]+[^ 	]/) return 1
  if (low ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]+(allow|approve|deny|reject|yes|no)([^a-z0-9_]|$)/) return 1
  if (low ~ /(allow once|allow always|(^|[^a-z0-9_])(deny|reject|confirm|cancel)([^a-z0-9_]|$)|1-[2-9][ 	]+select|enter[ 	]+confirm|esc(ape)?[ 	]+(to[ 	]+)?deny)/) return 1
  return 0
}
function inside_closed_fence_box(idx, max_e,  i, fc, j) {
  fc = 0
  for (i = 1; i < idx; i++) if (pl[i] ~ /^[ 	]*(\140\140\140|~~~)/) fc++
  if ((fc % 2) != 1) return 0
  for (j = idx + 1; j <= max_e; j++) {
    if (pl[j] ~ /^(\342\200\242|\342\227\217)[ 	]/) return 0
    if (pl[j] ~ /^[ 	]*(\140\140\140|~~~)[ 	]*$/) return 1
  }
  return 0
}
function has_subagent_appr_above(top,  i, bl, sc, pc, pi_prev, cl, hh, hc) {
  i = top - 1; bl = 0
  while (i >= 1 && pl[i] ~ /^[ 	]*$/) { bl++; if (bl > 1) return 0; i-- }
  sc = 0; pc = ""; pi_prev = 0; hh = 0; hc = 0
  for (; i >= 1 && sc < 16; i--) {
    if (pl[i] ~ /^[ 	]*$/) break
    if (pl[i] ~ /^\342\227\217[ 	]/ || pl[i] ~ /^\342\200\242[ 	]/ || pl[i] ~ /^[ 	]*(\140\140\140|~~~)/) break
    sc++
    if (inside_closed_fence_box(i, top - 1)) break
    cl = strip_card_b(pl[i])
    if (is_sa_bar_box(cl)) return 1
    if (is_sa_hdr_box(cl)) hh = 1
    if (is_sa_cue_box(cl)) hc = 1
    if (pc != "" && pi_prev == i + 1 && cl != "") {
      if (is_sa_bar_box(cl " " pc) || is_sa_bar_box(cl pc)) return 1
      if (is_sa_hdr_box(cl " " pc) || is_sa_hdr_box(cl pc)) hh = 1
    }
    if (hh && hc) return 1
    pc = cl; pi_prev = i
  }
  return 0
}
function has_tool_appr_above(top,  i, bl, sc, hh, hf, hco, no, co, wo, ha, tot, pc, pi_p, cl, low) {
  i = top - 1; bl = 0
  while (i >= 1 && pl[i] ~ /^[ 	]*$/) { bl++; if (bl > 2) return 0; i-- }
  sc = 0; hh = 0; hf = 0; hco = 0; no = 0; co = 0; wo = 0; ha = 0; pc = ""; pi_p = 0
  for (; i >= 1 && sc < 24; i--) {
    if (pl[i] ~ /^[ 	]*$/) { pc = ""; pi_p = 0; continue }
    if (pl[i] ~ /^\342\227\217[ 	]/) { ha = 1; break }
    if (pl[i] ~ /^\342\200\242[ 	]/) break
    if (pl[i] ~ /^[ 	]*(\140\140\140|~~~)/) { if (inside_closed_fence_box(i, top - 1)) break; continue }
    if (!hf && pl[i] ~ /^>[ 	]/) continue
    sc++
    if (inside_closed_fence_box(i, top - 1)) continue
    cl = strip_card_b(pl[i]); low = tolower(cl)
    if (is_modal_phrase(low) || low ~ /^[ 	]*question[ 	]+[0-9]+\/[0-9]+/) hh = 1
    if (pc != "" && pi_p == i + 1 && cl != "" && (is_modal_phrase(tolower(cl " " pc)) || is_modal_phrase(tolower(cl pc)))) hh = 1
    if (cl ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[1-9][.)][ 	]+[^ 	]/) {
      no++
      if (cl ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]+[^ 	]/) hco = 1
    } else if (cl ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]+[^ 	]/) {
      co++; hco = 1
    } else if (low ~ /^[ 	]*(yes|no|allow|deny|approve|reject)([^a-z0-9_]|$)/ && length(cl) <= 48 && index(cl, "\343\200\202") == 0 && index(cl, ". ") == 0) {
      wo++
    }
    if (low ~ /(enter[ 	]+confirm|esc(ape)?[ 	]+cancel|esc(ape)?[ 	]+(to[ 	]+)?deny|esc[ 	]+skip|esc[ 	]+later|tab[ 	]+amend|(\342\206\221\/?\342\206\223)[ 	]+navigate)/) hf = 1
    pc = cl; pi_p = i
  }
  tot = hco ? (no + co + wo) : no
  if (tot < 2) return 0
  if (ha && !hf) return 0
  return (hf || hh)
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
  if (pi + 1 < bot && substr(pl[pi], 2) ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/ && line_all_grey(raw[pi], 1)) return 1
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
    if (is_col0_chev(pl[i]) && !(has_tab && pl[i] ~ /^>[ 	]+[^ 	]/)) return 0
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
      if (has_subagent_appr_above(r) || has_tool_appr_above(r)) return 0
      if (has_tab && !span_has_draft(r, pi, cand_bot)) return 0
      if (!is_plain_rule(pl[r])) print canon
      else print pl[r]
      for (i = r + 1; i < pi; i++) print pl[i]
      chev = substr(pl[pi], 1, 1)
      for (i = pi; i < cand_bot; i++) {
        if (i == pi && pi + 1 < cand_bot && substr(pl[i], 2) ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/ && line_all_grey(raw[i], 1)) {
          print chev " " trim_sp(substr(pl[i], 2)) "\t"
          continue
        }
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
  emit_prompt_box(canon)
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
    if (i < pi && a[i] ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) {
      t = a[i]
      sub(/^[ 	]*\342\206\221[ 	]+/, "", t)
      sub(/[ 	]+more[ 	]+lines?[ 	]*$/, "", t)
      folded += (t + 0)
    } else if (i == pi && pi + 1 < NR && a[i] ~ /^[>!:][ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?\t$/) {
      t = substr(a[i], 2)
      sub(/^[ 	]*\342\206\221[ 	]+/, "", t)
      sub(/[ 	]+more[ 	]+lines?\t$/, "", t)
      folded += (t + 0)
    } else if (i > pi && a[i] ~ /^[ 	]*\342\206\223[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) {
      t = a[i]
      sub(/^[ 	]*\342\206\223[ 	]+/, "", t)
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
const agyScreenGuardPipe = `tr -d '\000\r' | LC_ALL=C awk "$@" '
function strip_sgr(s,  p) { p = s; gsub(/\033\[[0-9;:]*m/, "", p); sub(/[ 	]+$/, "", p); return p }
function trim_sp(s,  t) { t = s; sub(/^[ 	]+/, "", t); sub(/[ 	]+$/, "", t); return t }
function is_div(s) { return (s ~ /^(\342\224\200)(\342\224\200)+.*(\342\224\200)(\342\224\200)+$/ && length(s) >= 12) }
function is_qacont(s,  t, low) {
  t = trim_sp(s)
  if (t == "" || is_div(s)) return 0
  if (s ~ /^[>!:]/ || s ~ /^[ 	]*(\342\227\217|\342\216\277|\342\226\270|\342\226\272|\342\226\266|\342\226\276|\342\213\256|\342\224\200|\342\224\201)/) return 0
  low = tolower(s)
  if (low ~ /^\?[ 	]+for[ 	]+shortcuts([ 	]|$)/) return 0
  if (s ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]/) return 0
  if (is_pick(low)) return 0
  return 1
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
  if (low ~ /^[ 	]*(\? for shortcuts|esc to cancel|hold shift \(or alt\) to select text|press (\342\206\221|up) to edit queued messages|press \? for help|update available|shift\+tab|bash mode|reverse-i-search|search mode|-- (normal|insert|visual|v-line|replace) --)([ 	]|$)/) return 1
  if (low ~ /^[ 	]*press[ 	]+[^ 	]+([ 	]+[^ 	]+)?[ 	]+again[ 	]+to[ 	]+(exit|detach|send|clear|interrupt|cancel|quit)([^a-z0-9_]|$)/) return 1
  if (low ~ /(^[ 	]*(auto|plan|accept[- ]edits|default)|[ 	][ 	]+(auto|plan|accept[- ]edits))[ 	]+\302\267([ 	]|$)/) return 1
  if (low ~ /^[ 	]*(gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*[ 	]+\302\267[ 	]+(none|low|medium|high|xhigh|max|extra)([ 	]|\302\267|$)/) return 1
  if (low ~ /^[ 	]*\302\267[ 	]*(none|low|medium|high|xhigh|max|extra|\/agents|\/tasks|ai([ 	]+credits)?:[ 	]*[0-9]|[0-9]+[ 	]+(background[ 	]+tasks?|task\(s\)|subagents?))([ 	]|\302\267|$)/) return 1
  if (low ~ /^[ 	]*(\302\267[ 	]*)?ai([ 	]+credits)?:[ 	]*[0-9]/ || low ~ /^[ 	]*(\302\267[ 	]*)?\/(agents|tasks)([ 	]|\302\267|$)/) return 1
  if (low ~ /(\342\232\221[ 	]*[0-9]+[ 	]+needs[ 	]+you|alt\+\[[ 	]*agents)/) return 1
  if (low ~ /^[ 	]*(\342\206\221|\342\206\223)[ 	]+[0-9]+[ 	]+more([ 	]+(lines?|items?|tasks?|subagents?|agents?))?[ 	]*$/) return 1
  if (low ~ /^\342\227\217[ 	]+(\[[0-9][0-9]?:[0-9][0-9](:[0-9][0-9])?\]|(.*[ 	]+)?\((running|working|queued|in progress)\)[ 	]*$)/) return 1
  if (low ~ /^([ 	]+\342\227\217|[ 	]*(\342\227\220|\342\227\221|\342\227\222|\342\227\223|\342\227\213|\342\227\214|\342\226\270|\342\226\272|\342\226\266|\342\240\213|\342\240\231|\342\240\271|\342\240\270|\342\240\274|\342\240\264|\342\240\246|\342\240\247|\342\240\207|\342\240\217|\342\234\275|\342\234\242|\342\234\263|\342\234\266|\342\234\273|\342\234\274))[ 	]+(\[[0-9][0-9]?:[0-9][0-9](:[0-9][0-9])?\]|(agent|bash|run|command|task|timer|tool|mcp|skill)\([^)]*|.*(\.\.\.|\342\200\246)[ 	]*$|.*[ 	]+(running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)[ 	]*$)/) return 1
  return (low ~ /^[ 	]*(\302\267[ 	]*)?[0-9]+[ 	]+(background[ 	]+tasks?|task\(s\)|subagents?)([^a-z0-9_]|$)/)
}
function strip_cb(s,  t) {
  t = trim_sp(s)
  gsub(/^(\342\224\202|\342\224\203|\342\225\255|\342\225\256|\342\225\257|\342\225\260|\342\224\214|\342\224\220|\342\224\224|\342\224\230|\342\224\200|\342\224\201|[ 	])+/, "", t)
  gsub(/(\342\224\202|\342\224\203|\342\225\255|\342\225\256|\342\225\257|\342\225\260|\342\224\214|\342\224\220|\342\224\224|\342\224\230|\342\224\200|\342\224\201|[ 	])+$/, "", t)
  return trim_sp(t)
}
function is_sa_bar(s,  low) {
  if (s == "") return 0
  low = tolower(s)
  if (low ~ /(^|[^a-z0-9_])esc(ape)?[ 	]+(to[ 	]+)?deny([^a-z0-9_]|$)/) return 1
  if (low ~ /(^|[^a-z0-9_])1-[2-9][ 	]+select([^a-z0-9_]|$)/ && (index(low, "confirm") > 0 || index(low, "deny") > 0 || index(low, "navigate") > 0)) return 1
  if (index(low, "navigate") > 0 && index(low, "select") > 0 && index(low, "confirm") > 0) return 1
  if (index(low, "enter confirm") > 0 && index(low, "deny") > 0) return 1
  return 0
}
function is_sa_hdr(s,  low) {
  if (s == "") return 0
  low = tolower(s)
  if (low ~ /(^|[^a-z0-9_])subagent([^a-z0-9_]|$).*(needs[ 	]+approval|waiting[ 	]+for[ 	]+approval|awaiting[ 	]+approval|tool[ 	]+confirmation|wants[ 	]+to[ 	]+run|requesting[ 	]+permission|approval[ 	]+required|pending[ 	]+approval)/) return 1
  if (low ~ /(subagent[ 	]+approval|approve[ 	]+subagent)/) return 1
  return 0
}
function is_sa_cue(s,  low) {
  if (s == "") return 0
  low = tolower(s)
  if (s ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]+[^ 	]/) return 1
  if (low ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]+(allow|approve|deny|reject|yes|no)([^a-z0-9_]|$)/) return 1
  if (low ~ /(allow once|allow always|(^|[^a-z0-9_])(deny|reject|confirm|cancel)([^a-z0-9_]|$)|1-[2-9][ 	]+select|enter[ 	]+confirm|esc(ape)?[ 	]+(to[ 	]+)?deny)/) return 1
  return 0
}
function in_fence(idx,  i, fc) {
  fc = 0
  for (i = 1; i < idx; i++) if (pl[i] ~ /^[ 	]*(\140\140\140|~~~)/) fc++
  return (fc % 2) == 1
}
function in_closed_fence(idx, max_e,  j) {
  if (!in_fence(idx)) return 0
  for (j = idx + 1; j <= max_e; j++) {
    if (pl[j] ~ /^(\342\200\242|\342\227\217)[ 	]/) return 0
    if (pl[j] ~ /^[ 	]*(\140\140\140|~~~)[ 	]*$/) return 1
  }
  return 0
}
function fence_max_e(idx, slo) {
  if (slo > 0 && idx < slo) return slo - 1
  return NR
}
function in_asst_quote(idx, max_e,  l, j, lj) {
  if (in_closed_fence(idx, max_e)) return 1
  l = pl[idx]
  if (l ~ /(\342\224\202|\342\224\203|\342\225\255|\342\224\214)/) return 0
  if (l ~ /^\342\227\217[ 	]/) return 1
  if (l ~ /^(  |\t)/) {
    for (j = idx - 1; j >= 1 && idx - j <= 16; j--) {
      lj = pl[j]
      if (lj ~ /^[ 	]*$/ || is_div(lj) || lj ~ /(\342\225\255|\342\224\214|\342\225\260|\342\224\224|\342\224\200|\342\224\201)/) break
      if (lj ~ /^\342\227\217[ 	]/) return 1
    }
  }
  return 0
}
function has_sa_cue_near(idx, slo, shi,  lo, hi, j, cl) {
  lo = idx - 8; if (lo < 1) lo = 1
  hi = idx + 10; if (hi > NR) hi = NR
  for (j = lo; j <= hi; j++) {
    if (slo > 0 && j >= slo && j <= shi) continue
    if (pl[j] ~ /^[ 	]*$/) continue
    if (in_asst_quote(j, fence_max_e(j, slo))) continue
    cl = strip_cb(pl[j])
    if (is_sa_bar(cl) || is_sa_cue(cl)) return 1
  }
  return 0
}
function has_subagent_appr(slo, shi,  i, ch, pc, pi_p, cl) {
  ch = 0; pc = ""; pi_p = 0
  for (i = NR; i >= 1 && ch < 36; i--) {
    if (slo > 0 && i >= slo && i <= shi) { pc = ""; pi_p = 0; continue }
    if (pl[i] ~ /^[ 	]*$/) { pc = ""; pi_p = 0; continue }
    ch++
    if (in_asst_quote(i, fence_max_e(i, slo))) { pc = ""; pi_p = 0; continue }
    cl = strip_cb(pl[i])
    if (is_sa_bar(cl)) return 1
    if (is_sa_hdr(cl) && has_sa_cue_near(i, slo, shi)) return 1
    if (pc != "" && pi_p == i + 1 && cl != "") {
      if (is_sa_bar(cl " " pc) || is_sa_bar(cl pc)) return 1
      if ((is_sa_hdr(cl " " pc) || is_sa_hdr(cl pc)) && has_sa_cue_near(i, slo, shi)) return 1
    }
    pc = cl; pi_p = i
  }
  return 0
}
function has_tool_appr_above(top,  i, bl, sc, hh, hf, hco, no, co, wo, ha, tot, pc, pi_p, cl, low) {
  i = top - 1; bl = 0
  while (i >= 1 && pl[i] ~ /^[ 	]*$/) { bl++; if (bl > 2) return 0; i-- }
  sc = 0; hh = 0; hf = 0; hco = 0; no = 0; co = 0; wo = 0; ha = 0; pc = ""; pi_p = 0
  for (; i >= 1 && sc < 24; i--) {
    if (pl[i] ~ /^[ 	]*$/) { pc = ""; pi_p = 0; continue }
    if (pl[i] ~ /^\342\227\217[ 	]/) { ha = 1; break }
    if (pl[i] ~ /^\342\200\242[ 	]/) break
    if (pl[i] ~ /^[ 	]*(\140\140\140|~~~)/) { if (in_closed_fence(i, top - 1)) break; continue }
    if (!hf && pl[i] ~ /^>[ 	]/) continue
    sc++
    if (in_closed_fence(i, top - 1)) continue
    cl = strip_cb(pl[i]); low = tolower(cl)
    if (is_ask(low) || low ~ /^[ 	]*question[ 	]+[0-9]+\/[0-9]+/) hh = 1
    if (pc != "" && pi_p == i + 1 && cl != "" && (is_ask(tolower(cl " " pc)) || is_ask(tolower(cl pc)))) hh = 1
    if (cl ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[1-9][.)][ 	]+[^ 	]/) {
      no++
      if (cl ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]+[^ 	]/) hco = 1
    } else if (cl ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]+[^ 	]/) {
      co++; hco = 1
    } else if (low ~ /^[ 	]*(yes|no|allow|deny|approve|reject)([^a-z0-9_]|$)/ && length(cl) <= 48 && index(cl, "\343\200\202") == 0 && index(cl, ". ") == 0) {
      wo++
    }
    if (low ~ /(enter[ 	]+confirm|esc(ape)?[ 	]+cancel|esc(ape)?[ 	]+(to[ 	]+)?deny|esc[ 	]+skip|esc[ 	]+later|tab[ 	]+amend|(\342\206\221\/?\342\206\223)[ 	]+navigate)/) hf = 1
    pc = cl; pi_p = i
  }
  tot = hco ? (no + co + wo) : no
  if (tot < 2) return 0
  if (ha && !hf) return 0
  return (hf || hh)
}
function has_search_or_ac(max_i,  i, ch, low) {
  ch = 0
  for (i = max_i; i >= 1 && ch < 20; i--) {
    if (pl[i] ~ /^[ 	]*$/) continue
    ch++
    low = tolower(pl[i])
    if (index(low, "tab complete") > 0) return 1
    if (low ~ /(^[ 	]*(search|find)[ 	]*:|(^|[^a-z0-9_])[0-9]+[ 	]+of[ 	]+[0-9]+[ 	]+match(es)?([^a-z0-9_]|$)|reverse-i-search|search[ 	]+mode)/) return 1
  }
  return 0
}
function is_active_run_item(l,  low) {
  if (l ~ /^[ 	]*(\342\227\217|\342\234\223|\342\234\224|\342\234\227|\342\234\230)([ 	]|$)/) return 0
  low = tolower(l)
  if (low ~ /(^|[^a-z0-9_])(finished|completed|done|failed|error|cancelled|canceled|stopped|exited|passed)([^a-z0-9_]|$)/) return 0
  if (l ~ /^[ 	]*(\342\240\213|\342\240\231|\342\240\271|\342\240\270|\342\240\274|\342\240\264|\342\240\246|\342\240\247|\342\240\207|\342\240\217|\342\227\220|\342\227\221|\342\227\222|\342\227\223|\342\234\275|\342\234\242|\342\234\263|\342\234\266|\342\234\273|\342\234\274)[ 	]*[^ 	]/) return 1
  return (low ~ /^[ 	]*(\342\227\220|\342\227\221|\342\227\222|\342\227\223|\342\227\213|\342\227\214|\342\226\270|\342\226\272|\342\226\266)[ 	]+(\[[0-9][0-9]?:[0-9][0-9](:[0-9][0-9])?\]|(agent|bash|run|command|task|timer|tool|mcp|skill)\([^)]*|.*(\.\.\.|\342\200\246)[ 	]*$|.*[ 	]+(running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)[ 	]*$)/)
}
function has_pos_run_foot(min_i, max_i,  i, low) {
  for (i = min_i; i <= max_i; i++) {
    low = tolower(pl[i])
    if (low ~ /(press[ 	]+(\342\206\221|up)[ 	]+to[ 	]+edit[ 	]+queued[ 	]+messages|alt\+m[ 	]+to[ 	]+send[ 	]+immediately)/) return 1
    if (is_active_run_item(pl[i])) return 1
    if (low ~ /^[ 	]*(\302\267[ 	]*)?[0-9]+[ 	]+(background[ 	]+tasks?|task\(s\)|subagents?)([^a-z0-9_]|$)/) return 1
  }
  return 0
}
function has_pos_run(max_i,  i, ch, l, low) {
  ch = 0
  for (i = max_i; i >= 1 && ch < 24; i--) {
    l = pl[i]
    if (l ~ /^[ 	]*$/) continue
    ch++
    if (is_wc(l) || is_div(l)) continue
    if (l ~ /^[ 	]*(\342\227\217|\342\234\223|\342\234\224|\342\234\227|\342\234\230)([ 	]|$)/ || l ~ /^\342\200\242[ 	]/ || l ~ /^[>!:]([ 	]|$)/) continue
    low = tolower(l)
    if (l ~ /^[ 	]*(\342\240[\200-\277]|\342\241[\200-\277]|\342\227\220|\342\227\221|\342\227\222|\342\227\223|\342\234\275|\342\234\242|\342\234\263|\342\234\266|\342\234\273|\342\234\274)[ 	]*[^ 	]/) return 1
    if (low ~ /(^|[ 	]|\342\227\213|\342\227\220|\342\226\270|\342\226\272|\342\226\266)(running|thinking|working|generating|searching|reading|writing|editing|analyzing|planning|compacting|executing|calling|fetching|building|testing|streaming|waiting[ 	]+for)([^a-z0-9_]|$).*(\.\.\.|\342\200\246|\([0-9]+[smh]|\([0-9]+m[ 	]*[0-9]+s\)|\[[0-9][0-9]?:[0-9][0-9]|running|working|in[ 	]+progress)/) return 1
    if (low ~ /(press[ 	]+(\342\206\221|up)[ 	]+to[ 	]+edit[ 	]+queued[ 	]+messages|alt\+m[ 	]+to[ 	]+send[ 	]+immediately)/) return 1
    if (is_active_run_item(l)) return 1
    if (low ~ /^[ 	]*(\302\267[ 	]*)?[0-9]+[ 	]+(background[ 	]+tasks?|task\(s\)|subagents?)([^a-z0-9_]|$)/) return 1
  }
  return 0
}
function is_st_tail(s,  low) {
  low = tolower(trim_sp(s))
  if (low ~ /^(none|low|medium|high|xhigh|max|extra)([ 	]+\302\267|[ 	]*$)/) return 1
  if (low ~ /^(auto|plan|accept[- ]edits|default)[ 	]+\302\267/) return 1
  if (low ~ /^(gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*([ 	]+\302\267|[ 	]*$)/) return 1
  return (low ~ /^([0-9]+[ 	]+(background[ 	]+tasks?|task\(s\)|subagents?)|\/(agents|tasks)|ai([ 	]+credits)?:[ 	]*[0-9]|\342\232\221[ 	]*[0-9]+[ 	]+needs[ 	]+you|alt\+\[[ 	]*agents)([ 	]|\302\267|$)/)
}
function is_ws_pair(a, b,  ta, tb) {
  ta = trim_sp(a); tb = trim_sp(b)
  if (ta == "" || tb == "") return 0
  if (is_div(a) || is_div(b) || is_ask(tolower(a)) || is_ask(tolower(b)) || is_pick(tolower(a)) || is_pick(tolower(b))) return 0
  if (length(ta) >= 2 && substr(ta, length(ta) - 1, 2) == "\302\267" && is_st_tail(tb)) return is_af(ta " " tb)
  if (length(tb) >= 2 && substr(tb, 1, 2) == "\302\267" && is_af(a)) return is_af(ta " " tb)
  return 0
}
function is_survey_strict(  ws, end_i, skipped, i, nb, canon, clen, acc, bsq, ss, all_ind, ab, p_i, low, ao, ap) {
  if (NR < 2) return 0
  ws = NR - 49; if (ws < 1) ws = 1
  ao = 0; ap = 0
  for (i = ws; i <= NR; i++) {
    low = tolower(pl[i])
    if (is_ask(low) || low ~ /^[ 	]*question[ 	]+[0-9]+\/[0-9]+/) return 0
    if (index(low, "allow once") > 0) ao = 1
    if (low ~ /(allow always|deny|reject|confirm|skip)/) ap = 1
    if (index(low, "viewing subagent") > 0 || index(low, "read-only trajectory view") > 0 || index(low, "use /bots to return") > 0 || index(low, "trajectory \342\200\224 ") > 0 || index(low, "esc to return") > 0 || index(low, "ctrl+o to return") > 0 || index(low, "transcript \302\267 (") > 0 || index(low, "prev/next prompt") > 0 || index(low, "do you trust") > 0 || index(low, "sign in with google") > 0 || index(low, "authentication required") > 0 || index(low, "run agy login") > 0) return 0
  }
  if (ao && ap) return 0
  end_i = NR; skipped = 0
  while (end_i >= 1 && skipped < 16) {
    if (pl[end_i] ~ /^[ 	]*$/) { end_i--; continue }
    low = tolower(pl[end_i])
    if (index(low, "esc to return") > 0 || index(low, "ctrl+o to return") > 0 || index(low, "esc to close") > 0 || index(low, "esc close") > 0 || index(low, "esc back") > 0 || index(low, "esc to dismiss") > 0 || index(low, "esc skip") > 0 || index(low, "esc later") > 0 || index(low, "transcript \302\267 (") > 0) return 0
    if (is_wc(pl[end_i]) || is_af(pl[end_i])) { end_i--; skipped++; continue }
    p_i = end_i - 1
    while (p_i >= 1 && pl[p_i] ~ /^[ 	]*$/) p_i--
    if (p_i >= 1 && is_ws_pair(pl[p_i], pl[end_i])) { end_i = p_i - 1; skipped += 2; continue }
    break
  }
  if (end_i < 1) return 0
  canon = "how\047sthecliexperiencesofar?helpusimprove:[1]good[2]fine[3]bad[0]skip"
  clen = length(canon); nb = 0; acc = ""; ss = 0; all_ind = 1
  for (i = end_i; i >= 1 && nb < 10; i--) {
    if (pl[i] ~ /^[ 	]*$/) continue
    if (pl[i] ~ /^\342\227\217[ 	]/ || pl[i] ~ /^[ 	]*(\140\140\140|~~~)/ || pl[i] ~ /^[ 	]*(\342\224\202|\342\224\203)/ || pl[i] ~ /^>/) return 0
    if (is_ask(tolower(pl[i])) || is_pick(tolower(pl[i]))) return 0
    bsq = pl[i]; gsub(/[ 	]+/, "", bsq); bsq = tolower(bsq)
    if (bsq == "") continue
    if (pl[i] !~ /^(  |\t)/) all_ind = 0
    acc = bsq acc; nb++
    if (length(acc) > clen || substr(canon, clen - length(acc) + 1) != acc) return 0
    if (acc == canon) { ss = i; break }
  }
  if (!ss) return 0
  if (in_fence(ss)) return 0
  for (i = ss - 1; i >= 1; i--) {
    if (pl[i] ~ /^[ 	]*$/ || is_div(pl[i])) break
    if (pl[i] ~ /^>[ 	]/) return 0
    if (all_ind && pl[i] ~ /^\342\227\217[ 	]/) return 0
  }
  if (all_ind) {
    for (i = ss - 1; i >= 1 && ss - i <= 20; i--) {
      if (is_div(pl[i])) break
      if (pl[i] ~ /^\342\227\217[ 	]/) return 0
    }
  }
  ab = ""
  for (i = 1; i < ss; i++) {
    bsq = pl[i]; gsub(/[ 	]+/, "", bsq); ab = ab tolower(bsq)
  }
  if (index(ab, "how\047sthecliexperiencesofar?") > 0 || index(ab, "[1]good[2]fine[3]bad[0]skip") > 0) return 0
  return 1
}
{ pl[NR] = strip_sgr($0) }
END {
  if (boxed == 1) {
    has_wc_b = 0; bot_d = 0; top_d = 0; cand_b = 0
    for (i = NR; i >= 1; i--) {
      if (pl[i] ~ /^[ 	]*$/) continue
      if (is_div(pl[i])) { cand_b = i; break }
    }
    for (sh = 0; sh <= 2 && cand_b >= 3; sh++) {
      r_d = 0
      for (i = cand_b - 1; i >= 1 && cand_b - i <= 88; i--) {
        if (is_div(pl[i])) { r_d = i; break }
      }
      if (r_d < 1 || cand_b - r_d < 2) break
      found_p = 0
      for (i = r_d + 1; i < cand_b; i++) {
        if (pl[i] ~ /^[>!:]([ 	]|$)/) { found_p = 1; break }
      }
      if (found_p) { top_d = r_d; bot_d = cand_b; break }
      cand_b = r_d
    }
    if (has_subagent_appr(top_d, bot_d)) { print "waiting"; exit }
    if (top_d > 0 && has_tool_appr_above(top_d)) { print "waiting"; exit }
    if (bot_d < 3 || top_d < 1) { print "dialog"; exit }
    for (i = NR; i > bot_d; i--) {
      if (pl[i] ~ /^[ 	]*$/) continue
      if (is_wc(pl[i])) has_wc_b = 1
      low = tolower(pl[i])
      if (index(low, "tab complete") > 0 || index(pl[i], "\342\206\221/\342\206\223") > 0 || low ~ /reverse-i-search|search[ 	]+mode|esc (to )?close|esc back|esc to dismiss/) { print "dialog"; exit }
    }
    if (!has_wc_b) { print "dialog"; exit }
    if (has_search_or_ac(top_d - 1)) { print "dialog"; exit }
    if (has_pos_run(top_d - 1) || has_pos_run_foot(bot_d + 1, NR)) { print "running"; exit }
    print "dialog"; exit
  }
  if (has_subagent_appr(0, 0)) { print "waiting"; exit }
  end_i = NR; skipped = 0; has_wc = 0
  while (end_i >= 1 && skipped < 32) {
    if (pl[end_i] ~ /^[ 	]*$/) { end_i--; continue }
    if (is_wc(pl[end_i])) has_wc = 1
    if (is_af(pl[end_i])) { end_i--; skipped++; continue }
    p_i = end_i - 1
    while (p_i >= 1 && pl[p_i] ~ /^[ 	]*$/) p_i--
    if (p_i >= 1 && is_ws_pair(pl[p_i], pl[end_i])) {
      if (is_wc(pl[p_i])) has_wc = 1
      end_i = p_i - 1; skipped += 2; continue
    }
    break
  }
  nt24 = 0
  for (i = end_i; i >= 1 && nt24 < 24; i--) {
    if (pl[i] ~ /^[ 	]*$/) continue
    if (nt24 < 12 && is_wc(pl[i])) has_wc = 1
    rev24[++nt24] = pl[i]
  }
  if (nt24 == 0) {
    if (has_wc) {
      if (has_pos_run(NR)) { print "running"; exit }
      print "working_unverified"; exit
    }
    print "unknown"; exit
  }
  for (i = 1; i <= nt24; i++) tl24[i] = rev24[nt24 - i + 1]
  nt = (nt24 > 12 ? 12 : nt24)
  off12 = nt24 - nt
  foot = ""
  for (i = 1; i <= nt; i++) {
    tl[i] = tl24[off12 + i]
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
  for (i = nt24; i >= 1; i--) {
    if (tl24[i] ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]/) { m_end = i; break }
  }
  qa_idx = 0
  if (m_end > 0 && m_end < nt24) {
    mf = ""
    for (i = m_end + 1; i <= nt24; i++) mf = (mf == "" ? tl24[i] : mf "\n" tl24[i])
    lmf = tolower(mf)
    is_cf = (index(lmf, "enter confirm") > 0 || index(lmf, "esc skip") > 0 || index(lmf, "esc later") > 0)
    is_xf = (index(lmf, "esc cancel") > 0 && lmf !~ /(^|[^a-z0-9_])enter[ 	]+(to[ 	]+)?(select|open|resume|save|switch|apply|restore|rewind|view|toggle)([^a-z0-9_]|$)/)
    is_ef = (is_cf || is_xf || lmf ~ /(^|[^a-z0-9_])esc(ape)?([^a-z0-9_]|$)/)
    if (is_ef) {
      m_st = m_end; m_cur = (tl24[m_end] ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]*[0-9]+\.[ 	]+[^ 	]/)
      for (i = m_end - 1; i >= 1; i--) {
        if (tl24[i] ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]/) {
          m_st = i
          if (tl24[i] ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]*[0-9]+\.[ 	]+[^ 	]/) m_cur = 1
          continue
        }
        if (is_qacont(tl24[i])) {
          opt_j = 0
          for (j = i - 1; j >= 1 && i - j <= 10; j--) {
            if (tl24[j] ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]/) { opt_j = j; break }
            if (!is_qacont(tl24[j])) break
          }
          if (opt_j > 0) {
            m_st = opt_j
            if (tl24[opt_j] ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]*[0-9]+\.[ 	]+[^ 	]/) m_cur = 1
            i = opt_j
            continue
          }
        }
        break
      }
      if (!m_cur) {
        for (i = m_end - 1; i >= 1; i--) {
          if (is_div(tl24[i]) || tl24[i] ~ /^\342\227\217[ 	]/) break
          if (tl24[i] ~ /^[ 	]*(>|\342\200\272|\342\235\257)[ 	]*[0-9]+\.[ 	]+[^ 	]/) {
            m_cur = 1
            if (i < m_st) m_st = i
            break
          }
        }
      }
      is_one = (tl24[m_st] ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?1\.[ 	]/)
      if (!is_one) {
        qa_idx = nt
      } else if ((is_cf || is_xf) && m_cur) {
        has_ph = 0
        if (m_st > 1) {
          if (is_pick(tolower(tl24[m_st - 1]))) {
            has_ph = 1
          } else if (!is_cf) {
            for (k = 1; k <= 3 && m_st - k >= 1; k++) {
              hl = tl24[m_st - k]
              if (is_pick(tolower(hl))) { has_ph = 1; break }
              ht = trim_sp(hl)
              if (ht == "" || substr(ht, length(ht), 1) == "?" || is_div(hl) || hl ~ /^\342\227\217[ 	]/) break
            }
          }
        }
        if (!has_ph) qa_idx = nt
      }
    }
  }
  if (qa_idx > str_idx) str_idx = qa_idx
  if (str_idx > 0 && str_idx >= sub_idx) { print "waiting"; exit }
  if (is_survey_strict()) { print "survey"; exit }
  if (sub_idx > 0) { print (has_wc ? "dialog_working" : "dialog"); exit }
  if (is_pick(lf)) { print (has_wc ? "dialog_working" : "dialog"); exit }
  st = nt - 3; if (st < 1) st = 1
  has_nav = 0; has_esc = 0; is_p = 0
  for (i = st; i <= nt; i++) {
    if (tl[i] ~ /^[ 	]*\342\224\203/) continue
    t = tr[i]
    if (t == "" || is_wc(t)) continue
    lt = tolower(t)
    if (lt ~ /(^|[^a-z0-9_])esc(ape)?[ 	]+(to[ 	]+)?(close|back|go[ 	]+back|dismiss|exit|return|quit|cancel)([^a-z0-9_]|$)/) { is_p = 1; break }
    if (lt ~ /((\342\206\221\/?\342\206\223|\342\206\221\342\206\223|\342\206\220\/?\342\206\222|j\/k)[ 	]*(to[ 	]+)?(move|select|navigate|scroll|switch|browse)|enter[ 	]+(to[ 	]+)?(select|open|switch|view|apply|restore|rewind|resume|toggle))/) has_nav = 1
    if (lt ~ /(^|[^a-z0-9_])esc(ape)?([^a-z0-9_]|$)/) has_esc = 1
  }
  if (is_p || (has_nav && has_esc)) { print (has_wc ? "dialog_working" : "dialog"); exit }
  if (index(lf, "enter confirm") > 0 || index(lf, "\342\206\221/\342\206\223 navigate") > 0 || has_choice) { print "waiting"; exit }
  if (has_search_or_ac(NR)) { print "autocomplete"; exit }
  if (has_wc) {
    if (has_pos_run(NR)) { print "running"; exit }
    print "working_unverified"; exit
  }
  print "unknown"
}'`

// agyScreenDigest16Pipe mirrors agyScreenDigest16 on the host: strips ANSI SGR,
// normalizes blinking/spinner lines via lookNormPipe, normalizes agy
// ActiveItemsModel live-ticking spinners/elapsed timers/parenthesized durations
// and bracketed wall-clock timer rows, strips CR and trailing horizontal
// whitespace + trailing blank lines, hashes with sha256sum, and outputs the
// first 16 lowercase hex characters.
var agyScreenDigest16Pipe = lookNormPipe + ` | tr -d '\r' | LC_ALL=C awk 'BEGIN{sp="\342\240\213|\342\240\231|\342\240\271|\342\240\270|\342\240\274|\342\240\264|\342\240\246|\342\240\247|\342\240\207|\342\240\217|\342\227\220|\342\227\221|\342\227\222|\342\227\223|\342\227\213|\342\227\214|\342\234\275|\342\234\242|\342\234\263|\342\234\266|\342\234\273|\342\234\274"} {sub(/[ 	]+$/, ""); if (match($0, "^[ 	]*(" sp ")[ 	]+")) sub("(" sp ")", " "); sub(/[ 	]*\302\267[ 	]*[0-9]+[hms]([ 	]*[0-9]+[hms])*$/, ""); gsub(/[ 	]*\([0-9]+[hms]([ 	]*[0-9]+[hms])*\)/, ""); gsub(/\[[0-9][0-9]:[0-9][0-9]:[0-9][0-9]\][ 	]+[0-9]+[hms][0-9hms]*[ 	]+timer[ 	]+running/, "[timer] timer running"); sub(/[ 	]+$/, ""); a[NR]=$0} END {n=NR; while(n>0 && a[n]=="") n--; for(i=1;i<=n;i++) print a[i]}' | sha256sum | cut -c1-16`

// agyTrustPipe parses Antigravity CLI's WorkspaceTrustModel startup screen on
// the host in strict parity with convo.ParseAgyWorkspaceTrust.
// On success (exit 0), prints 5 lines:
//
//	line 1: selected_index ("0" or "1")
//	line 2: "agy_workspace_trust_v1"
//	line 3: workspace_path
//	line 4: lowercased canonical option 0
//	line 5: lowercased canonical option 1
//
// On any missing/elided path, missing option, ambiguous cursor, missing footer,
// or subagentApprovalCard, exits 1 with empty output.
const agyTrustPipe = `tr -d '\000\r' | LC_ALL=C awk '
function strip_sgr(s,  p) { p = s; gsub(/\033\[[0-9;:]*m/, "", p); sub(/[ 	]+$/, "", p); return p }
function trim_sp(s,  t) { t = s; sub(/^[ 	]+/, "", t); sub(/[ 	]+$/, "", t); return t }
function strip_b(s,  t) {
  t = trim_sp(s)
  gsub(/^(\342\224\202|\342\224\203|\342\225\255|\342\225\256|\342\225\257|\342\225\260|\342\224\214|\342\224\220|\342\224\224|\342\224\230|\342\224\200|\342\224\201|[ 	])+/, "", t)
  gsub(/(\342\224\202|\342\224\203|\342\225\255|\342\225\256|\342\225\257|\342\225\260|\342\224\214|\342\224\220|\342\224\224|\342\224\230|\342\224\200|\342\224\201|[ 	])+$/, "", t)
  return trim_sp(t)
}
function lead_sp(raw,  s, t, n) {
  s = raw; t = raw; sub(/^[ 	]+/, "", t)
  if (substr(t, 1, 3) == "\342\224\202" || substr(t, 1, 3) == "\342\224\203") s = substr(t, 4)
  n = 0
  while (n < length(s) && substr(s, n + 1, 1) == " ") n++
  return n
}
function append_path(cur, seg, ls, bi) {
  if (cur == "") return seg
  if (ls > bi && substr(cur, length(cur), 1) != " " && substr(cur, length(cur), 1) != "/") return cur " " seg
  return cur seg
}
function is_rule(s,  t) { t = trim_sp(s); return (length(t) >= 12 && t ~ /^(\342\224\200|\342\224\201|\342\225\220)+$/) }
function is_trust_hdr(s,  low) {
  low = tolower(s)
  return (index(low, "do you trust the contents of this project?") > 0 || index(low, "do you trust the files in this folder?") > 0)
}
function is_trust_opt_start(cl,  r, lr) {
  r = cl
  if (r ~ /^(>|\342\200\272|\342\235\257)[ 	]*/) { sub(/^(>|\342\200\272|\342\235\257)[ 	]*/, "", r); r = trim_sp(r) }
  if (r ~ /^[0-9]+\.[ 	]+/) { sub(/^[0-9]+\.[ 	]+/, "", r); r = trim_sp(r) }
  lr = tolower(r)
  return (lr ~ /^yes,[ 	]+(i[ 	]+)?trust/ || lr ~ /^no,[ 	]*exit/)
}
function is_trust_status(s,  cl, low) {
  cl = strip_b(s); low = tolower(cl)
  if (low ~ /^[ 	]*(\? for shortcuts|esc to cancel|hold shift \(or alt\) to select text|shift\+tab)([ 	]|$)/) return 1
  if (low ~ /(^[ 	]*(auto|plan|accept[- ]edits|default)|[ 	][ 	]+(auto|plan|accept[- ]edits))[ 	]+\302\267([ 	]|$)/) return 1
  if (low ~ /^[ 	]*([a-z0-9][a-z0-9 .:()\/_-]*[ 	]+)?\302\267[ 	]*(none|low|medium|high|xhigh|max|extra|ai([ 	]+credits)?:|\/agents|\/tasks|[0-9]+[ 	]+(background[ 	]+tasks?|task\(s\)|subagents?))/) return 1
  if (low ~ /[ 	]*\302\267[ 	]*$/) return 1
  if (low ~ /(\342\232\221[ 	]*[0-9]+[ 	]+needs[ 	]+you|alt\+\[[ 	]*agents)/) return 1
  return 0
}
function is_trust_status_pair(prev, cur,  p, c) {
  p = tolower(strip_b(prev)); c = tolower(strip_b(cur))
  if (p == "" || c == "") return 0
  if (p ~ /[ 	]*\302\267[ 	]*$/ && c ~ /^(none|low|medium|high|xhigh|max|extra)[ 	]*$/) return 1
  return is_trust_status(p " " c)
}
function is_turn_b(s) { return (s ~ /^(\342\227\217|\342\200\242|\342\226\240)[ 	]/) }
function is_prose_stop(s,  low) {
  low = tolower(s)
  return (index(low, "read, edit, and execute") > 0 || index(low, "allow antigravity") > 0 || index(low, "only trust") > 0 || index(low, "do you trust") > 0 || index(low, "if you don\047t trust") > 0)
}
function norm_ws(s,  t) { t = trim_sp(s); gsub(/[ 	]+/, " ", t); return t }
{ pl[NR] = strip_sgr($0) }
END {
  end = NR
  while (end >= 1 && trim_sp(pl[end]) == "") end--
  if (end < 3) exit 1
  lim = end - 31; if (lim < 1) lim = 1
  ti = 0; ts = 0
  for (i = end; i >= lim; i--) {
    if (is_turn_b(pl[i])) break
    ci = strip_b(pl[i])
    if (is_trust_hdr(ci)) { ti = i; ts = 1; break }
    if (i > lim && ci != "" && !is_trust_opt_start(ci)) {
      cp = strip_b(pl[i-1])
      if (cp != "" && !is_trust_hdr(cp) && (is_trust_hdr(cp " " ci) || is_trust_hdr(cp ci))) { ti = i - 1; ts = 2; break }
    }
  }
  if (!ti) exit 1
  nopt = 0; nfoot = 0; nbpath = 0; in_opts = 0
  for (j = ti + ts; j <= end; j++) {
    raw = pl[j]
    if (is_turn_b(raw)) exit 1
    cl = strip_b(raw); low = tolower(cl)
    if (low ~ /(^|[^a-z0-9_])esc(ape)?[ 	]+(to[ 	]+)?deny([^a-z0-9_]|$)/ || low ~ /(^|[^a-z0-9_])1-[2-9][ 	]+select([^a-z0-9_]|$)/) exit 1
    if (cl == "" || is_rule(raw)) continue
    if (low ~ /enter[ 	]+confirm/ || low ~ /(\342\206\221\/?\342\206\223|\342\206\221\342\206\223)[ 	]*navigate/ || low ~ /esc[ 	]+cancel/) {
      foot[++nfoot] = cl; continue
    }
    if (nfoot > 0) {
      if (is_trust_status(raw)) continue
      if (j > ti + ts && is_trust_status_pair(pl[j-1], raw)) continue
      exit 1
    }
    cur = 0; rest = cl
    if (rest ~ /^(>|\342\200\272|\342\235\257)[ 	]*/) {
      cur = 1; sub(/^(>|\342\200\272|\342\235\257)[ 	]*/, "", rest); rest = trim_sp(rest)
    }
    if (rest ~ /^[0-9]+\.[ 	]+/) { sub(/^[0-9]+\.[ 	]+/, "", rest); rest = trim_sp(rest) }
    lr = tolower(rest)
    if (lr ~ /^yes,[ 	]+(i[ 	]+)?trust/) {
      in_opts = 1; nopt++; o_sel[nopt] = cur; o_txt[nopt] = rest; continue
    }
    if (lr ~ /^no,[ 	]*exit/) {
      in_opts = 1; nopt++; o_sel[nopt] = cur; o_txt[nopt] = rest; continue
    }
    if (in_opts && !cur && nopt > 0 && nfoot == 0) {
      js = norm_ws(o_txt[nopt] " " cl); jt = norm_ws(o_txt[nopt] cl)
      if (tolower(js) ~ /^yes,[ 	]+(i[ 	]+)?trust[ 	]+this[ 	]+folder$/ || tolower(js) ~ /^no,[ 	]*exit$/) { o_txt[nopt] = js; continue }
      if (tolower(jt) ~ /^yes,[ 	]+(i[ 	]+)?trust[ 	]+this[ 	]+folder$/ || tolower(jt) ~ /^no,[ 	]*exit$/) { o_txt[nopt] = jt; continue }
    }
    if (!in_opts && nfoot == 0) { nbpath++; bpath[nbpath] = cl; bpath_raw[nbpath] = raw; continue }
  }
  has_y = 0; has_n = 0; sel_idx = -1; sel_cnt = 0; y_c = ""; n_c = ""
  for (i = 1; i <= nopt; i++) {
    ot = norm_ws(o_txt[i]); lot = tolower(ot)
    if (lot ~ /^yes,[ 	]+(i[ 	]+)?trust[ 	]+this[ 	]+folder$/) {
      if (has_y) exit 1
      has_y = 1; y_c = lot
      if (o_sel[i]) { sel_idx = 0; sel_cnt++ }
    } else if (lot ~ /^no,[ 	]*exit$/) {
      if (has_n) exit 1
      has_n = 1; n_c = lot
      if (o_sel[i]) { sel_idx = 1; sel_cnt++ }
    } else exit 1
  }
  if (!has_y || !has_n || sel_cnt != 1 || (sel_idx != 0 && sel_idx != 1)) exit 1
  fj = ""
  for (i = 1; i <= nfoot; i++) fj = (i == 1 ? foot[i] : fj " " foot[i])
  if (tolower(fj) !~ /enter[ 	]+confirm/) exit 1
  wsp = ""
  st_a = ti - 14; if (st_a < 1) st_a = 1
  for (i = ti - 1; i >= st_a; i--) {
    if (is_turn_b(pl[i])) break
    cl = strip_b(pl[i])
    if (cl == "") continue
    if (tolower(cl) ~ /^accessing[ 	]+workspace[ 	]*:/) {
      hd = cl; sub(/^[Aa][Cc][Cc][Ee][Ss][Ss][Ii][Nn][Gg][ 	]+[Ww][Oo][Rr][Kk][Ss][Pp][Aa][Cc][Ee][ 	]*:[ 	]*/, "", hd)
      hd = trim_sp(hd); wsp = hd
      bi = lead_sp(pl[i]); has_bi = (hd != "")
      for (j = i + 1; j < ti; j++) {
        jc = strip_b(pl[j])
        if (jc == "" || is_rule(pl[j])) { if (wsp != "") break; continue }
        ljc = tolower(jc)
        if (ljc ~ /^(do you trust|trusting |antigravity )/) break
        ls = lead_sp(pl[j])
        if (!has_bi) { bi = ls; has_bi = 1 }
        wsp = append_path(wsp, jc, ls, bi)
      }
      break
    }
  }
  if (wsp == "" && nbpath > 0) {
    for (i = 1; i <= nbpath; i++) {
      if (tolower(bpath[i]) ~ /^accessing[ 	]+workspace[ 	]*:/) {
        hd = bpath[i]; sub(/^[Aa][Cc][Cc][Ee][Ss][Ss][Ii][Nn][Gg][ 	]+[Ww][Oo][Rr][Kk][Ss][Pp][Aa][Cc][Ee][ 	]*:[ 	]*/, "", hd)
        wsp = trim_sp(hd); bi = lead_sp(bpath_raw[i]); has_bi = (wsp != "")
        for (j = i + 1; j <= nbpath; j++) {
          if (is_prose_stop(bpath[j])) break
          ls = lead_sp(bpath_raw[j])
          if (!has_bi) { bi = ls; has_bi = 1 }
          wsp = append_path(wsp, trim_sp(bpath[j]), ls, bi)
        }
        break
      }
    }
    if (wsp == "") {
      for (i = 1; i <= nbpath; i++) {
        if (bpath[i] ~ /^(\/|~\/|[A-Za-z]:\\)/) {
          wsp = trim_sp(bpath[i]); bi = lead_sp(bpath_raw[i])
          for (j = i + 1; j <= nbpath; j++) {
            if (is_prose_stop(bpath[j])) break
            wsp = append_path(wsp, trim_sp(bpath[j]), lead_sp(bpath_raw[j]), bi)
          }
          break
        }
      }
    }
  }
  wsp = trim_sp(wsp)
  if (wsp == "" || wsp !~ /^(\/|~\/|[A-Za-z]:\\)/ || index(wsp, "\342\200\246") > 0 || index(wsp, "...") > 0) exit 1
  print sel_idx
  print "agy_workspace_trust_v1"
  print wsp
  print y_c
  print n_c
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
  bs = end_i + 1; saw_hint = 0; pend = 0; bounded = 0; stop_i = 0
  for (i = end_i; i >= min_s; i--) {
    r = pl[i]; low = tolower(r)
    if (r ~ /^[ 	]*$/) { bounded = 1; break }
    if (low ~ /^[ 	]*queued[ 	]+messages[ 	]+are[ 	]+paused([^a-z0-9_]|$)/) exit 1
    if (r ~ /^[ 	]*(\342\226\270|\342\226\272|\342\226\266)[ 	]+.+/) {
      b = r; sub(/^[ 	]*(\342\226\270|\342\226\272|\342\226\266)[ 	]+/, "", b); b = trim_sp(b)
      if (index(b, "(ctrl+o to expand)") > 0 || index(b, "(ctrl+o to collapse)") > 0) exit 1
      pend = 0; bs = i; continue
    }
    if (low ~ /^[ 	]*press[ 	]+(\342\206\221|up)[ 	]+to[ 	]+edit[ 	]+queued[ 	]+messages[ 	]*$/) { if (pend) exit 1; saw_hint = 1; bs = i; continue }
    if ((r ~ /^(  |\t)[ 	]*[^ 	]/) && r !~ /^[ 	]*(\342\227\217|\342\216\277|\342\226\270|\342\226\272|\342\226\266|\342\226\276|\342\213\256)/ && !is_div(r)) {
      pend = 1; bs = i; continue
    }
    stop_i = i; bounded = 1; break
  }
  if (!bounded && min_s > 1) exit 1
  if (pend) exit 1
  if (stop_i > 0) {
    sr = pl[stop_i]
    if (!is_div(sr) && sr !~ /^\342\227\217[ 	]/) {
      for (j = stop_i - 1; j >= 1; j--) {
        if (is_div(pl[j]) || pl[j] ~ /^\342\227\217[ 	]/) break
        if (pl[j] ~ /^[ 	]*(\342\226\270|\342\226\272|\342\226\266)[ 	]+.+/) exit 1
      }
    }
  }
  if (bs > end_i) exit 1
  ni = 0; has_inline = 0
  for (i = bs; i <= end_i; i++) {
    r = pl[i]; low = tolower(r)
    if (r ~ /^[ 	]*(\342\226\270|\342\226\272|\342\226\266)[ 	]+.+/) {
      b = r; sub(/^[ 	]*(\342\226\270|\342\226\272|\342\226\266)[ 	]+/, "", b); b = trim_sp(b)
      items[++ni] = b; continue
    }
    if (low ~ /^[ 	]*press[ 	]+(\342\206\221|up)[ 	]+to[ 	]+edit[ 	]+queued[ 	]+messages[ 	]*$/) continue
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
	agyQueuedBulletRe         = regexp.MustCompile(`^[ \t]*[▸►▶][ \t]+(.+?)\s*$`)
	agyQueuedHintRe           = regexp.MustCompile(`\s*\(alt\+m to send immediately\)\s*$`)
	agyQueuedPausedRe         = regexp.MustCompile(`(?i)^[ \t]*queued[ \t]+messages[ \t]+are[ \t]+paused\b`)
	agyQueuedEditRe           = regexp.MustCompile(`(?i)^[ \t]*press[ \t]+(?:↑|up)[ \t]+to[ \t]+edit[ \t]+queued[ \t]+messages[ \t]*$`)
	agyQueuedEditFooterRe     = regexp.MustCompile(`(?i)^[ \t]*press[ \t]+(?:↑|up)[ \t]+to[ \t]+edit[ \t]+queued[ \t]+messages(?:[ \t]|$)`)
	agyQueuedContRe           = regexp.MustCompile(`^(?:  |\t)[ \t]*[^ \t]`)
	agyQueuedNonCont          = regexp.MustCompile(`^[ \t]*(?:●|⎿|▸|►|▶|▾|⋮)`)
	agyQueuedAttachCtrlORe    = regexp.MustCompile(`^[ \t]*[▸►▶▾][ \t]+📎\s*(.+?)\s*\(ctrl\+o to (?:expand|collapse)\)\s*$`)
	agyQueuedAttachCountRe    = regexp.MustCompile(`(?i)\b(\d+)\s+(?:image\(s\)|images?|media\s+attached)\b`)
	agyQueuedAttachImageExtRe = regexp.MustCompile(`(?i)\.(?:png|jpe?g|gif|webp)\b`)
	agyQueuedIndentedRe       = regexp.MustCompile(`^[ \t]+`)
)

func agyAttachChipImageCount(label string) int {
	if m := agyQueuedAttachCountRe.FindStringSubmatch(label); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n
		}
	}
	if agyQueuedAttachImageExtRe.MatchString(label) {
		return 1
	}
	low := strings.ToLower(label)
	if strings.Contains(low, "image") || strings.Contains(low, "media") {
		return 1
	}
	return 0
}

// agyExtractQueuedForDisplay extracts queued user messages directly above agy's
// active input box [top..bot] for UI display and reconciliation. Unlike
// agyExtractQueuedItems (used by agyActiveQueuedDigestWithCols, which stays
// strictly fail-closed on any "(ctrl+o to expand|collapse)"), this recognizes
// collapsible attachment chip lines ("▸ 📎 1 image(s) ... (ctrl+o to expand)")
// inside the contiguous queue block and records ImageCount on the associated
// convo.Queued item while still failing closed on non-attachment ctrl+o lines
// and isolating historical chips above "●"/"⋮"/divider boundaries.
func agyExtractQueuedForDisplay(lines []string, top, bot int) ([]convo.Queued, bool) {
	hasFooterHint := false
	for i := bot + 1; i < len(lines); i++ {
		if agyQueuedEditFooterRe.MatchString(lines[i]) || strings.Contains(strings.ToLower(lines[i]), "alt+m to send immediately") {
			hasFooterHint = true
			break
		}
	}
	end := top - 1
	if end >= 0 && trimAgyASCIISpace(lines[end]) == "" {
		end--
	}
	if end < 0 {
		return nil, false
	}
	minStart := max(0, end-64)
	blockStart := end + 1
	sawPausedHeader := false
	sawBlockHint := false
	pendingCont := false
	bounded := false
	stopIdx := -1
	for i := end; i >= minStart; i-- {
		raw := lines[i]
		if trimAgyASCIISpace(raw) == "" {
			bounded = true
			break
		}
		if agyQueuedPausedRe.MatchString(raw) {
			if pendingCont {
				return nil, false
			}
			sawPausedHeader = true
			blockStart = i
			bounded = true
			break
		}
		if agyQueuedAttachCtrlORe.MatchString(raw) {
			pendingCont = false
			blockStart = i
			continue
		}
		if m := agyQueuedBulletRe.FindStringSubmatch(raw); m != nil {
			b := strings.TrimSpace(m[1])
			if strings.Contains(b, "(ctrl+o to expand)") || strings.Contains(b, "(ctrl+o to collapse)") {
				return nil, false
			}
			pendingCont = false
			blockStart = i
			continue
		}
		if agyQueuedEditRe.MatchString(raw) {
			if pendingCont {
				return nil, false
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
		stopIdx = i
		bounded = true
		break
	}
	if !bounded && minStart > 0 {
		return nil, false
	}
	if pendingCont {
		return nil, false
	}
	if stopIdx >= 0 {
		sr := lines[stopIdx]
		if !isAgyDivider(sr) && !agyCol0AssistantRe.MatchString(sr) {
			for j := stopIdx - 1; j >= 0; j-- {
				if isAgyDivider(lines[j]) || agyCol0AssistantRe.MatchString(lines[j]) {
					break
				}
				if agyQueuedBulletRe.MatchString(lines[j]) {
					return nil, false
				}
			}
		}
	}
	if blockStart > end {
		return nil, false
	}
	type rawQueued struct {
		text       string
		imageCount int
	}
	var rawItems []rawQueued
	pendingImages := 0
	lastChipLabel := ""
	lastChipIndented := false
	inAttachChip := false
	for i := blockStart; i <= end; i++ {
		raw := lines[i]
		if agyQueuedPausedRe.MatchString(raw) {
			inAttachChip = false
			continue
		}
		if m := agyQueuedAttachCtrlORe.FindStringSubmatch(raw); m != nil {
			label := strings.TrimSpace(m[1])
			pendingImages += agyAttachChipImageCount(label)
			lastChipLabel = "📎 " + label
			lastChipIndented = agyQueuedIndentedRe.MatchString(raw)
			inAttachChip = true
			continue
		}
		if m := agyQueuedBulletRe.FindStringSubmatch(raw); m != nil {
			inAttachChip = false
			rawItems = append(rawItems, rawQueued{
				text:       strings.TrimSpace(m[1]),
				imageCount: pendingImages,
			})
			pendingImages = 0
			lastChipLabel = ""
			lastChipIndented = false
			continue
		}
		if agyQueuedEditRe.MatchString(raw) {
			inAttachChip = false
			continue
		}
		if !inAttachChip && len(rawItems) > 0 && agyQueuedContRe.MatchString(raw) {
			rawItems[len(rawItems)-1].text += " " + strings.TrimSpace(raw)
		}
	}
	if pendingImages > 0 || lastChipLabel != "" {
		if len(rawItems) > 0 && lastChipIndented {
			rawItems[len(rawItems)-1].imageCount += pendingImages
		} else if len(rawItems) == 0 && (sawPausedHeader || sawBlockHint || hasFooterHint) && lastChipLabel != "" {
			rawItems = append(rawItems, rawQueued{
				text:       lastChipLabel,
				imageCount: pendingImages,
			})
		}
	}
	if len(rawItems) == 0 {
		return nil, false
	}
	hasInlineHint := false
	for _, it := range rawItems {
		if strings.Contains(it.text, "(ctrl+o to expand)") || strings.Contains(it.text, "(ctrl+o to collapse)") {
			return nil, false
		}
		if agyQueuedHintRe.MatchString(it.text) {
			hasInlineHint = true
		}
	}
	if !sawPausedHeader && !sawBlockHint && !hasFooterHint && !hasInlineHint {
		return nil, false
	}
	out := make([]convo.Queued, 0, len(rawItems))
	for _, it := range rawItems {
		text := strings.TrimSpace(agyQueuedHintRe.ReplaceAllString(it.text, ""))
		if text == "" {
			text = strings.TrimSpace(it.text)
		}
		if text == "" {
			continue
		}
		out = append(out, convo.Queued{Text: text, ImageCount: it.imageCount})
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

// agyExtractQueuedItems extracts normalized queued messages directly above
// agy's active input box [top..bot] using a single shared set of structure and
// integrity rules for both UI display (allowPaused=true) and send_now digest
// verification (allowPaused=false). Fails closed (ok=false) on orphan
// continuations, scan-limit truncation, or partial queues with another ▸ item
// anywhere above the stop line without an intervening divider or col-0 ●.
func agyExtractQueuedItems(lines []string, top, bot int, allowPaused bool) ([]string, bool) {
	hasFooterHint := false
	for i := bot + 1; i < len(lines); i++ {
		if agyQueuedEditFooterRe.MatchString(lines[i]) || strings.Contains(strings.ToLower(lines[i]), "alt+m to send immediately") {
			hasFooterHint = true
			break
		}
	}
	end := top - 1
	if end >= 0 && trimAgyASCIISpace(lines[end]) == "" {
		end--
	}
	if end < 0 {
		return nil, false
	}
	minStart := max(0, end-64)
	blockStart := end + 1
	sawPausedHeader := false
	sawBlockHint := false
	pendingCont := false
	bounded := false
	stopIdx := -1
	for i := end; i >= minStart; i-- {
		raw := lines[i]
		if trimAgyASCIISpace(raw) == "" {
			bounded = true
			break
		}
		if agyQueuedPausedRe.MatchString(raw) {
			if !allowPaused || pendingCont {
				return nil, false
			}
			sawPausedHeader = true
			blockStart = i
			bounded = true
			break
		}
		if m := agyQueuedBulletRe.FindStringSubmatch(raw); m != nil {
			b := strings.TrimSpace(m[1])
			if strings.Contains(b, "(ctrl+o to expand)") || strings.Contains(b, "(ctrl+o to collapse)") {
				return nil, false
			}
			pendingCont = false
			blockStart = i
			continue
		}
		if agyQueuedEditRe.MatchString(raw) {
			if pendingCont {
				return nil, false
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
		stopIdx = i
		bounded = true
		break
	}
	if !bounded && minStart > 0 {
		return nil, false
	}
	if pendingCont {
		return nil, false
	}
	if stopIdx >= 0 {
		sr := lines[stopIdx]
		if !isAgyDivider(sr) && !agyCol0AssistantRe.MatchString(sr) {
			for j := stopIdx - 1; j >= 0; j-- {
				if isAgyDivider(lines[j]) || agyCol0AssistantRe.MatchString(lines[j]) {
					break
				}
				if agyQueuedBulletRe.MatchString(lines[j]) {
					return nil, false
				}
			}
		}
	}
	if blockStart > end {
		return nil, false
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
		return nil, false
	}
	hasInlineHint := false
	for _, it := range rawItems {
		if strings.Contains(it, "(ctrl+o to expand)") || strings.Contains(it, "(ctrl+o to collapse)") {
			return nil, false
		}
		if agyQueuedHintRe.MatchString(it) {
			hasInlineHint = true
		}
	}
	if !sawPausedHeader && !sawBlockHint && !hasFooterHint && !hasInlineHint {
		return nil, false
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
		return nil, false
	}
	return items, true
}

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
	out, ok := agyExtractQueuedForDisplay(lines, top, bot)
	if !ok {
		return nil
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
	items, ok := agyExtractQueuedItems(lines, info.top, info.bot, false)
	if !ok {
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
	if st.agyIdleBoxFor != "" && st.agyIdleBoxFor != who {
		st.agyIdleBox = false
		st.agyInterruptNotice = false
		st.agyIdleBoxStreak = 0
		st.agyIdleBoxFor = ""
		st.agyIdleBoxStep = 0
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
				screen, err = c.ReadPaneANSI(rctx, b.Pane, "recent", 90)
				c.Close()
				if err != nil {
					if c2, derr := herdr.DialWait(rctx, sess.Client(), socket, 2*time.Second); derr == nil {
						screen, err = c2.ReadPaneSource(rctx, b.Pane, "recent", 90)
						c2.Close()
					}
					if err != nil {
						if c3, derr := herdr.DialWait(rctx, sess.Client(), socket, 2*time.Second); derr == nil {
							screen, err = c3.ReadPane(rctx, b.Pane, 0)
							c3.Close()
						}
					}
				}
			}
		} else {
			err = errors.New("no herdr socket")
		}
	} else {
		var res sshx.ExecResult
		res, err = sshx.Exec(rctx, sess.Client(), agyColorScreenForSession(sess, b.Pane, ""), 256<<10, sshx.ExecOptions{})
		if err == nil {
			clean, _ := s.unwrapAndNoteAgyScreen(sess, b.Pane, res.Out)
			screen = string(clean)
		}
	}
	paneCols := s.agyPaneCols(sess, b.Pane)
	waits := err == nil && agyScreenAsksWithCols(screen, paneCols)
	if err == nil {
		if b != nil && b.Session != "" && strings.Contains(screen, "Models & Quota") {
			s.observeAgyModelsQuotaScreen(rctx, sess, b.Session, b.Pane, b.PID, b.Start, screen)
		}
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
		curStep := 0
		if ag, ok := st.parser.(*convo.Agy); ok {
			curStep = ag.MaxStep()
		}
		if !waits {
			isIdleBox, hasIntNotice := agyScreenIdleBoxState(screen, paneCols)
			if isIdleBox {
				if st.agyIdleBoxFor == who && st.agyIdleBox && st.agyIdleBoxStep == curStep {
					st.agyIdleBoxStreak++
				} else {
					st.agyIdleBoxStreak = 1
				}
				st.agyIdleBox = true
				st.agyInterruptNotice = hasIntNotice
				st.agyIdleBoxFor = who
				st.agyIdleBoxStep = curStep
			} else {
				st.agyIdleBox = false
				st.agyInterruptNotice = false
				st.agyIdleBoxStreak = 0
				st.agyIdleBoxFor = who
				st.agyIdleBoxStep = curStep
			}
		} else {
			st.agyIdleBox = false
			st.agyInterruptNotice = false
			st.agyIdleBoxStreak = 0
			st.agyIdleBoxFor = who
			st.agyIdleBoxStep = curStep
		}
	} else {
		// Transient read error: retain briefly for the same bind, then expire.
		if st.agyQueuedFor != who || time.Since(st.agyQueuedAt) >= agyQueuedFailGrace {
			st.agyQueued = nil
			st.agyQueuedFor = ""
			st.agyQueuedAt = time.Time{}
		}
		st.agyIdleBox = false
		st.agyInterruptNotice = false
		st.agyIdleBoxStreak = 0
		st.agyIdleBoxFor = who
		st.agyIdleBoxStep = 0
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
		if b.Session != "" && strings.Contains(scr, "Models & Quota") {
			s.observeAgyModelsQuotaScreen(rctx, sess, b.Session, b.Pane, b.PID, b.Start, scr)
		}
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

var (
	agyScreenRetryDelay  = 200 * time.Millisecond
	agyResizeRetryDelays = []time.Duration{120 * time.Millisecond, 240 * time.Millisecond}
)

type agyReadScreenOpts struct {
	Interactive bool
	AwaitSlot   time.Duration
	MaxBytes    int
	Release     func()
}

func classifyNoScreenErr(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, sshx.ErrBusy) {
		return "ssh_busy"
	}
	var exitErr *sshx.ExitError
	if errors.As(err, &exitErr) {
		return "exit_nonzero"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, "timeout"):
		return "timeout"
	case strings.Contains(msg, "eof"):
		return "eof"
	case strings.Contains(msg, "output limit") || strings.Contains(msg, "too large"):
		return "output_limit"
	case strings.Contains(msg, "channel") || strings.Contains(msg, "ssh"):
		return "ssh_chan"
	case strings.Contains(msg, "empty"):
		return "empty_visible"
	default:
		return "read_error"
	}
}

func logNoScreenWarn(sess *term.Session, pane, agent, via string, start time.Time, err error) {
	if err != nil && errors.Is(err, context.Canceled) {
		return
	}
	sessID := ""
	if sess != nil {
		sessID = sess.ID
	}
	slog.Warn("pane screen read failed (no_screen)",
		"session_id", sessID,
		"pane", pane,
		"agent", agent,
		"via", via,
		"elapsed_ms", time.Since(start).Milliseconds(),
		"err_kind", classifyNoScreenErr(err),
		"err", err,
	)
}

// agyHasResizeColMismatch reports whether screen failed prompt-box parsing at
// liveCols while a plain horizontal rule near the bottom has width differing
// from liveCols by 1–2 columns (a transient resize frame before agy redraws).
func agyHasResizeColMismatch(raw []byte, liveCols int) bool {
	if liveCols < 12 || len(raw) == 0 {
		return false
	}
	if _, ok := agyBoxInspectWithCols(raw, liveCols); ok {
		return false
	}
	_, plainLines := splitAgyScreenLines(string(raw))
	if agyHasSubagentApprovalCard(plainLines) || agyScreenShowsFeedbackSurvey(plainLines) {
		return false
	}
	start := max(0, len(plainLines)-40)
	for i := len(plainLines) - 1; i >= start; i-- {
		l := plainLines[i]
		if !isAgyPlainRule(l) {
			continue
		}
		w, _, valid := agyDividerMetrics(trimRightAgyASCIISpace(l))
		if !valid {
			continue
		}
		diff := w - liveCols
		if diff < 0 {
			diff = -diff
		}
		if diff >= 1 && diff <= 2 {
			return true
		}
	}
	return false
}

func herdrReadLivePaneCols(ctx context.Context, sess *term.Session, socket, pane string) (int, bool) {
	if sess == nil || sess.Client() == nil || socket == "" || pane == "" {
		return 0, false
	}
	c, err := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second)
	if err != nil {
		return 0, false
	}
	defer c.Close()
	cols, err := c.ReadPaneCols(ctx, pane)
	if err != nil || cols < 12 {
		return 0, true
	}
	return cols, true
}

func (s *Server) readAgyColorScreenWithCols(ctx context.Context, sess *term.Session, pane, socket string) (screen []byte, liveCols int, via string, err error) {
	return s.readAgyColorScreenWithColsOpts(ctx, sess, pane, socket, agyReadScreenOpts{
		Interactive: true,
		AwaitSlot:   2 * time.Second,
		MaxBytes:    512 << 10,
	})
}

func (s *Server) readAgyColorScreenWithColsOpts(ctx context.Context, sess *term.Session, pane, socket string, opts agyReadScreenOpts) (screen []byte, liveCols int, via string, err error) {
	if opts.Release != nil {
		defer opts.Release()
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = 512 << 10
	}
	start := time.Now()

	readOnce := func(preferHerdr bool) ([]byte, int, string, error) {
		if preferHerdr && sess != nil && sess.CurrentPersistence() == "herdr" && socket != "" {
			raw, dialed, herr := herdrReadPanelANSI(ctx, sess, socket, pane, true)
			if dialed && herr == nil && len(raw) > 0 {
				if cols, _ := herdrReadLivePaneCols(ctx, sess, socket, pane); cols >= 12 {
					if s != nil {
						s.agyPaneColsCache.Store(sess.ID+"\x00"+pane, cols)
					}
					return raw, cols, "herdr", nil
				}
				// Could not read live real PTY cols via herdr directly; fall
				// through to sshx.Exec(agyColorScreenForSession) so screen and
				// kernel PTY cols come from the same fresh capture.
			} else if dialed && herr != nil && ctx.Err() != nil {
				return nil, 0, "herdr", herr
			}
		}
		if sess == nil || sess.Client() == nil {
			return nil, 0, "ssh_exec", errors.New("no ssh client")
		}
		res, serr := sshx.Exec(ctx, sess.Client(), agyColorScreenForSession(sess, pane, socket), opts.MaxBytes, sshx.ExecOptions{
			Interactive: opts.Interactive,
			AwaitSlot:   opts.AwaitSlot,
		})
		if serr != nil {
			return nil, 0, "ssh_exec", serr
		}
		clean, cols := s.unwrapAndNoteAgyScreen(sess, pane, res.Out)
		return clean, cols, "ssh_exec", nil
	}

	screen, liveCols, via, err = readOnce(true)
	if err != nil {
		if isPaneMovedExit(err) || errors.Is(err, sshx.ErrBusy) || ctx.Err() != nil {
			if !isPaneMovedExit(err) && !errors.Is(err, sshx.ErrBusy) {
				logNoScreenWarn(sess, pane, "agy", via, start, err)
			}
			return nil, 0, via, err
		}
		// One short backoff retry on transient timeout/channel glitch.
		if gatedSleep(ctx, agyScreenRetryDelay) {
			screen, liveCols, via, err = readOnce(false)
		}
		if err != nil {
			if !isPaneMovedExit(err) && !errors.Is(err, sshx.ErrBusy) {
				logNoScreenWarn(sess, pane, "agy", via, start, err)
			}
			return nil, 0, via, err
		}
	}

	// If a resize transient caused a 1–2 col width mismatch against liveCols,
	// re-read up to 2 times with short backoff so agy finishes redrawing.
	for _, d := range agyResizeRetryDelays {
		if !agyHasResizeColMismatch(screen, liveCols) {
			break
		}
		if !gatedSleep(ctx, d) {
			break
		}
		s2, c2, v2, e2 := readOnce(true)
		if e2 != nil {
			break
		}
		screen, liveCols, via = s2, c2, v2
	}
	return screen, liveCols, via, nil
}
