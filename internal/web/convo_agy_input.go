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
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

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
if [ "$mode" = tmux ]; then
` + tmuxCheckPaneSh + `f=
trap 'rm -f "$f"' EXIT
trap 'exit 4' HUP INT TERM
f=$(mktemp) || exit 4
check_tmux_pane || exit 22
tcmd capture-pane -p -t "$pane" >"$f" 2>/dev/null 9>&- || exit 1
check_tmux_pane || exit 22
cat "$f"
else
  ` + herdrTailSh(`"$pane"`, false) + `
fi`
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
if [ "$mode" = tmux ]; then
` + tmuxCheckPaneSh + `f=
trap 'rm -f "$f"' EXIT
trap 'exit 4' HUP INT TERM
f=$(mktemp) || exit 4
check_tmux_pane || exit 22
tcmd capture-pane -p -e -t "$pane" >"$f" 2>/dev/null 9>&- || exit 1
check_tmux_pane || exit 22
cat "$f"
else
  ` + herdrTailSh(`"$pane"`, true) + `
fi`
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

// agyStrongAsking: lower-cased phrases unique to agy's permission, question,
// or trust prompts. Deliberately excludes generic navigation hints such as
// "↑/↓ navigate" and "enter confirm" (which also appear on non-approval slash
// pickers like /model, /tasks, /rewind) and "esc to cancel" (working footer).
var agyStrongAsking = []string{
	"requesting permission for:",
	"requesting permission",
	"run this command?",
	"do you trust the contents of this project?",
	"do you want to",
	"tab amend",
	"ctrl+g edit/expand",
	"ctrl+r review",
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
	agyBoxMaxHeight      = 88
	agyBoxMaxFooterLines = 16
)

// agyRule: a plain column-0 horizontal rule drawn above and below agy's input
// box (≥12 box-drawing dashes, no leading indentation so indented rules pasted
// inside a multi-line draft are never mistaken for box borders).
var agyRule = regexp.MustCompile(`^─{12,}[ \t]*$`)

// agyContextDividerRe: agy 1.6.1's column-0 top input-box divider showing
// context window usage, e.g. "────── 14% · 28k/200k ctx ──" or "── 5% · 50k/1m ctx ──".
// Kept in exact parity with agyBoxPipe and corrald's isAgyContextDivider.
var agyContextDividerRe = regexp.MustCompile(`^─{2,}[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?/[0-9]+(?:\.[0-9]+)?[kKmM]?)?(?:[ \t]+ctx)?[ \t]+─{2,}[ \t]*$`)

// agyCanonicalTopRule is the normalized top divider substituted ONLY for lines
// strictly matching agyContextDividerRe in agyBox / agyBoxPipe / corrald so a
// context-percentage tick between pre-check and send never causes a false
// mismatch. Never applied to arbitrary text inside the input box.
const agyCanonicalTopRule = "────────────"

// agyAuxMoreLinesRe, agyAuxAttachRe, agyAuxInterruptedRe match auxiliary header
// lines agy 1.6.1 may draw inside the top of its input box before the ">" row.
var (
	agyAuxMoreLinesRe   = regexp.MustCompile(`^[ \t]*↑[ \t]+[0-9]+[ \t]+more[ \t]+lines?[ \t]*$`)
	agyAuxAttachRe      = regexp.MustCompile(`^[ \t]*(?:[▸►▶][ \t]+)?📎`)
	agyAuxInterruptedRe = regexp.MustCompile(`^[ \t]*⎿[ \t]+Interrupted(?:[ \t·]|$)`)
)

// agyActiveItemRowRe, agyActiveSummaryRe, and agyFooterStatusRe strictly
// whitelist legitimate AGY footer lines allowed below an active input box's
// bottom rule (status bar, shortcut hints, and ActiveItemsModel rows).
// Any approval menu, numbered option, picker footer, or ordinary output below
// a stale scrollback box fails this whitelist and aborts box matching.
var (
	agyFooterOptionLineRe = regexp.MustCompile(`^[ \t]*(?:[>›❯][ \t]*)?[0-9]+\.[ \t]`)
	agyActiveItemRowRe    = regexp.MustCompile(`(?i)^[ \t]*[●◐○◌▸►▶][ \t]+(?:\[[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?\]|.*[ \t]+(?:running|working|queued|in progress|\(running\)|\(working\)|\(queued\))[ \t]*$)`)
	agyActiveSummaryRe    = regexp.MustCompile(`(?i)^[ \t]*(?:·[ \t]*)?[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\))(?:[^a-z0-9_]|$)`)
	agyFooterStatusRe     = regexp.MustCompile(`(?i)(?:^[ \t]*(?:\? for shortcuts|esc to cancel|press up to edit queued messages|press \? for help|update available|shift\+tab)(?:[ \t]|$)|^[ \t]*(?:auto|plan|accept-edits|default)[ \t]+·[ \t]+|[ \t]{2,}(?:auto|plan|accept-edits)[ \t]+·[ \t]+|^[ \t]*(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*[ \t]+·[ \t]+(?:none|low|medium|high|xhigh|max|extra)(?:[ \t·]|$))`)
)

var agyFooterForbiddenPhrases = []string{
	"requesting permission",
	"allow once",
	"allow always",
	"deny",
	"run this command?",
	"do you trust",
	"do you want to",
	"enter confirm",
	"esc skip",
	"esc back",
	"esc to close",
	"esc close",
	"↑/↓",
	"tab amend",
	"ctrl+g edit/expand",
	"ctrl+r review",
}

func isAgyFooterForbidden(line string) bool {
	if agyFooterOptionLineRe.MatchString(line) || agyQuestionHeaderRe.MatchString(line) {
		return true
	}
	low := strings.ToLower(line)
	for _, p := range agyFooterForbiddenPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

func isAgyContextDivider(line string) bool {
	return agyContextDividerRe.MatchString(line)
}

func isAgyTopRule(line string) bool {
	return agyRule.MatchString(line) || isAgyContextDivider(line)
}

func isAgyBoxAuxHeader(line string) bool {
	if strings.TrimSpace(line) == "" {
		return true
	}
	return agyAuxMoreLinesRe.MatchString(line) || agyAuxAttachRe.MatchString(line) || agyAuxInterruptedRe.MatchString(line)
}

func isAgyActiveItemFooterLine(line string) bool {
	if strings.TrimSpace(line) == "" || isAgyFooterForbidden(line) {
		return false
	}
	return agyActiveItemRowRe.MatchString(line) || agyActiveSummaryRe.MatchString(line)
}

func isAgyBoxFooterLine(line string) bool {
	if strings.TrimSpace(line) == "" || isAgyFooterForbidden(line) {
		return false
	}
	return agyFooterStatusRe.MatchString(line) || agyActiveItemRowRe.MatchString(line) || agyActiveSummaryRe.MatchString(line)
}

func isAgyActiveFooterLine(line string) bool {
	if strings.TrimSpace(line) == "" {
		return true
	}
	if agyRule.MatchString(line) || isAgyContextDivider(line) {
		return true
	}
	return isAgyBoxFooterLine(line)
}

// splitAgyScreenLines normalizes NUL/CR, splits raw into lines first, and then
// strips ANSI SGR (including colon-separated parameters) per line so rawLines
// and plainLines are always 1:1 aligned and can never suffer line-count drift.
func splitAgyScreenLines(raw string) (rawLines, plainLines []string) {
	clean := strings.NewReplacer("\x00", "", "\r", "").Replace(raw)
	rawLines = strings.Split(clean, "\n")
	plainLines = make([]string, len(rawLines))
	for i, l := range rawLines {
		plainLines[i] = strings.TrimRight(panelSGR.ReplaceAllString(l, ""), " \t")
	}
	return rawLines, plainLines
}

// agyBoxPromptLine finds the ">" prompt line inside lines[top+1 : bot],
// skipping optional auxiliary header lines ("↑ N more lines", "📎 ...",
// "⎿ Interrupted") between the top divider and ">".
func agyBoxPromptLine(lines []string, top, bot int) (int, bool) {
	for i := top + 1; i < bot; i++ {
		if isAgyBoxAuxHeader(lines[i]) {
			continue
		}
		if strings.HasPrefix(strings.TrimLeft(lines[i], " \t"), ">") {
			return i, true
		}
		return 0, false
	}
	return 0, false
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
// text, or errScreen when the layout is unrecognized.
func agyIdleInput(screen string) error {
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	_, bot, promptIdx, ok := agyBoxBoundsWithPrompt(lines)
	if !ok {
		return agyNotBoxedErr(lines)
	}
	var parts []string
	for i := promptIdx; i < bot; i++ {
		t := strings.TrimSpace(lines[i])
		if i == promptIdx {
			t = strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(lines[i], " \t"), ">"))
		}
		if t != "" {
			parts = append(parts, t)
		}
	}
	joined := strings.Join(parts, " ")
	if joined != "" && !agyPlaceholder.MatchString(joined) {
		return errDraft
	}
	return nil
}

// agyIdleInputColor checks an ANSI-coloured agy screen: only grey/dim text
// inside the input box (SGR 2, 90, 38;5;8/240..250, colon SGR, or
// low-saturation truecolor grey) counts as empty. Non-grey text is ALWAYS
// treated as a real user draft (errDraft), even if its literal words happen to
// match a placeholder phrase — never falling back to plain-text prefix matching.
func agyIdleInputColor(ansiScreen string) error {
	rawLines, plainLines := splitAgyScreenLines(ansiScreen)
	_, bot, promptIdx, ok := agyBoxBoundsWithPrompt(plainLines)
	if !ok {
		return agyNotBoxedErr(plainLines)
	}
	allGrey := true
	hasText := false
	for i := promptIdx; i < bot; i++ {
		t := strings.TrimSpace(plainLines[i])
		if i == promptIdx {
			t = strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(plainLines[i], " \t"), ">"))
		}
		if t != "" {
			hasText = true
			if !agyLineAllGrey(rawLines[i], i == promptIdx) {
				allGrey = false
			}
		}
	}
	if !hasText || allGrey {
		return nil
	}
	return errDraft
}

// agyDraftText extracts recognizable non-grey unsent draft text from agy's
// ANSI-coloured input box. Returns ok=false when the box is absent, empty, or
// contains only grey/dim placeholder/suggestion text. Never strips plain-text
// placeholder strings when styled as non-grey user input.
func agyDraftText(colorScr string) (string, bool) {
	rawLines, plainLines := splitAgyScreenLines(colorScr)
	_, bot, promptIdx, ok := agyBoxBoundsWithPrompt(plainLines)
	if !ok {
		return "", false
	}
	allGrey := true
	var parts []string
	for i := promptIdx; i < bot; i++ {
		t := strings.TrimSpace(plainLines[i])
		if i == promptIdx {
			t = strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(plainLines[i], " \t"), ">"))
		}
		if t != "" {
			parts = append(parts, t)
			if !agyLineAllGrey(rawLines[i], i == promptIdx) {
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
	_, lines := splitAgyScreenLines(screen)
	if _, _, ok := agyBoxBounds(lines); ok {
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
			if unicode.IsSpace(r) {
				continue
			}
			if r == '>' {
				pastPrompt = true
				continue
			}
			return false
		}
		if unicode.IsSpace(r) {
			continue
		}
		if !fgGrey && !(dim && !fgOther) {
			return false
		}
	}
	return pastPrompt
}

// agyBoxBounds finds the top and bottom horizontal rules enclosing agy's
// input box near the bottom of the screen.
func agyBoxBounds(lines []string) (top, bot int, ok bool) {
	top, bot, _, ok = agyBoxBoundsWithPrompt(lines)
	return top, bot, ok
}

// agyBoxBoundsWithPrompt locates agy's active input box (top divider, bottom
// column-0 plain rule, and ">" prompt row) within the bottom 90-line capture
// window. Every non-blank line below the bottom border must strictly match a
// legitimate AGY footer line (status bar, shortcuts hint, decorative rule, or
// ActiveItemsModel row, bounded at agyBoxMaxFooterLines) so stale scrollback
// boxes above a permission prompt, ask_question, or picker NEVER match.
// Multi-line drafts containing pasted rules are preserved in full up to
// agyBoxMaxHeight (88 lines).
func agyBoxBoundsWithPrompt(lines []string) (top, bot, promptIdx int, ok bool) {
	bot = -1
	footerNonBlank := 0
	sawActiveAboveBot := false
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if footerNonBlank >= agyBoxMaxFooterLines {
			break
		}
		if agyRule.MatchString(lines[i]) {
			if bot < 0 || sawActiveAboveBot {
				bot = i
				sawActiveAboveBot = false
				footerNonBlank++
				continue
			}
			// Another rule directly above bot without an ActiveItemsModel strip
			// between them belongs to the draft content above the outer bot.
			break
		}
		if isAgyBoxFooterLine(lines[i]) {
			if bot >= 0 {
				if isAgyActiveItemFooterLine(lines[i]) {
					sawActiveAboveBot = true
					footerNonBlank++
					continue
				}
				break
			}
			footerNonBlank++
			continue
		}
		break
	}
	if bot < 2 {
		return 0, 0, 0, false
	}
	for i := bot - 2; i >= 0 && bot-i <= agyBoxMaxHeight; i-- {
		if isAgyTopRule(lines[i]) {
			if pi, found := agyBoxPromptLine(lines, i, bot); found {
				return i, bot, pi, true
			}
		}
	}
	return 0, 0, 0, false
}

// agyBox returns the normalized lines of agy's input box (from its top rule
// through its bottom rule, ANSI stripped and trailing spaces trimmed), matching
// agyBoxPipe on the host and corrald's agyBox byte-for-byte.
//   - A top border strictly matching agyContextDividerRe is normalized to
//     agyCanonicalTopRule so context-% ticks never cause false mismatches.
//   - Prompt/body lines whose visible characters are confirmed ALL grey/dim by
//     ANSI SGR (placeholders/suggestions) are normalized to ">" (prompt row)
//     or "" (wrapped placeholder continuation), so grey placeholders and
//     non-grey user drafts with identical literal words ALWAYS produce distinct
//     digests and hasText states.
//   - Plain (non-ANSI) non-empty lines are treated fail-safe as real user text.
func agyBox(raw []byte) (box []string, ok bool) {
	rawLines, plainLines := splitAgyScreenLines(string(raw))
	top, bot, promptIdx, ok := agyBoxBoundsWithPrompt(plainLines)
	if !ok {
		return nil, false
	}
	out := make([]string, bot-top+1)
	if isAgyContextDivider(plainLines[top]) {
		out[0] = agyCanonicalTopRule
	} else {
		out[0] = plainLines[top]
	}
	for i := top + 1; i < promptIdx; i++ {
		out[i-top] = plainLines[i]
	}
	for i := promptIdx; i < bot; i++ {
		t := strings.TrimSpace(plainLines[i])
		if i == promptIdx {
			t = strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(plainLines[i], " \t"), ">"))
		}
		if t == "" || agyLineAllGrey(rawLines[i], i == promptIdx) {
			if i == promptIdx {
				out[i-top] = ">"
			} else {
				out[i-top] = ""
			}
		} else {
			out[i-top] = plainLines[i]
		}
	}
	out[bot-top] = plainLines[bot]
	return out, true
}

func agyBoxDigest(raw []byte) (string, bool) {
	box, ok := agyBox(raw)
	if !ok {
		return "", false
	}
	sum := sha256.Sum256([]byte(strings.Join(box, "\n") + "\n"))
	return hex.EncodeToString(sum[:]), true
}

// agyBoxHasText reports whether an extracted agy box holds any non-whitespace
// characters after the ">" prompt (ignoring auxiliary header lines).
func agyBoxHasText(box []string) bool {
	if len(box) < 3 {
		return false
	}
	pi, ok := agyBoxPromptLine(box, 0, len(box)-1)
	if !ok {
		return false
	}
	for i := pi; i < len(box)-1; i++ {
		t := strings.TrimSpace(box[i])
		if i == pi {
			t = strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(box[i], " \t"), ">"))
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
var agyModeRe = regexp.MustCompile(`(?:^|\s{2,})(auto|plan|accept-edits)\s+·`)

func agyModeOnScreen(screen string) string {
	_, lines := splitAgyScreenLines(screen)
	_, bot, ok := agyBoxBounds(lines)
	if !ok {
		return ""
	}
	for i := bot + 1; i < len(lines); i++ {
		if m := agyModeRe.FindStringSubmatch(lines[i]); m != nil {
			switch m[1] {
			case "auto":
				return "auto"
			case "plan":
				return "plan"
			case "accept-edits":
				return "acceptEdits"
			}
		}
	}
	return "default"
}

// agyInputText returns the trimmed text inside agy's input box (without its
// leading ">" or auxiliary header lines), or ok=false when the input box is
// not visible.
func agyInputText(screen string) (string, bool) {
	box, ok := agyBox([]byte(screen))
	if !ok || len(box) < 3 {
		return "", false
	}
	pi, found := agyBoxPromptLine(box, 0, len(box)-1)
	if !found {
		return "", false
	}
	var parts []string
	for i := pi; i < len(box)-1; i++ {
		t := strings.TrimSpace(box[i])
		if i == pi {
			t = strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(box[i], " \t"), ">"))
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
	in, ok := agyInputText(screen)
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
	in, ok := agyInputText(screen)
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

// agyBoxPipe: agyBox on the host, accepting ANSI-coloured screen input and
// printing the exact same normalized lines whose SHA-256 equals agyBoxDigest
// (empty when the input box is absent, or when non-footer content such as a
// permission prompt, ask_question, or picker sits below a stale scrollback box).
// Kept in strict parity with Go agyBox and corrald's agyBox:
//   - Column-0 borders only (no leading spaces), max box span 88 lines.
//   - Strict bottom-anchored footer whitelist (<=16 non-blank footer lines).
//   - Context-divider top border normalized to 12 box-drawing dashes.
//   - ANSI-confirmed all-grey placeholder/suggestion lines normalized to ">"
//     (prompt row) or "" (wrapped continuation); non-grey text preserved in full.
//
// UTF-8 bytes of "─" (U+2500) are \342\224\200 (12 repeats = 36 bytes).
const agyBoxPipe = `tr -d '\000\r' | LC_ALL=C awk '
function strip_sgr(s,  p) {
  p = s
  gsub(/\033\[[0-9;:]*m/, "", p)
  sub(/[ 	]+$/, "", p)
  return p
}
function is_rule(s,  t) {
  if (length(s) < 36) return 0
  t = s
  gsub(/\342\224\200/, "", t)
  return t == ""
}
function is_ctx_div(s) {
  return s ~ /^(\342\224\200)(\342\224\200)+[ 	]+[0-9][0-9]?[0-9]?%([ 	]*\302\267[ 	]*[0-9]+(\.[0-9]+)?[kKmM]?\/[0-9]+(\.[0-9]+)?[kKmM]?)?([ 	]+ctx)?[ 	]+(\342\224\200)(\342\224\200)+$/
}
function is_top_rule(s) {
  return is_rule(s) || is_ctx_div(s)
}
function is_aux_hdr(s) {
  if (s ~ /^[ 	]*$/) return 1
  if (s ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) return 1
  if (s ~ /^[ 	]*((\342\226\270|\342\226\272|\342\226\266)[ 	]+)?\360\237\223\216/) return 1
  if (s ~ /^[ 	]*\342\216\277[ 	]+Interrupted($|[ 	]|\302\267)/) return 1
  return 0
}
function is_footer_forbidden(s,  low) {
  if (s ~ /^[ 	]*((>|\342\200\272|\342\235\257)[ 	]*)?[0-9]+\.[ 	]/) return 1
  low = tolower(s)
  if (low ~ /^[ 	]*question[ 	]+[0-9]+\/[0-9]+/) return 1
  if (index(low, "requesting permission") > 0) return 1
  if (index(low, "allow once") > 0) return 1
  if (index(low, "allow always") > 0) return 1
  if (index(low, "deny") > 0) return 1
  if (index(low, "run this command?") > 0) return 1
  if (index(low, "do you trust") > 0) return 1
  if (index(low, "do you want to") > 0) return 1
  if (index(low, "enter confirm") > 0) return 1
  if (index(low, "esc skip") > 0) return 1
  if (index(low, "esc back") > 0) return 1
  if (index(low, "esc to close") > 0) return 1
  if (index(low, "esc close") > 0) return 1
  if (index(low, "\342\206\221/\342\206\223") > 0) return 1
  if (index(low, "tab amend") > 0) return 1
  if (index(low, "ctrl+g edit/expand") > 0) return 1
  if (index(low, "ctrl+r review") > 0) return 1
  return 0
}
function is_active_item_footer(s,  low) {
  if (s ~ /^[ 	]*$/ || is_footer_forbidden(s)) return 0
  low = tolower(s)
  if (low ~ /^[ 	]*(\342\227\217|\342\227\220|\342\227\213|\342\227\214|\342\226\270|\342\226\272|\342\226\266)[ 	]+(\[[0-9][0-9]?:[0-9][0-9](:[0-9][0-9])?\]|.*[ 	]+(running|working|queued|in progress|\(running\)|\(working\)|\(queued\))[ 	]*$)/) return 1
  if (low ~ /^[ 	]*(\302\267[ 	]*)?[0-9]+[ 	]+(background[ 	]+tasks?|task\(s\))([^a-z0-9_]|$)/) return 1
  return 0
}
function is_box_footer(s,  low) {
  if (s ~ /^[ 	]*$/ || is_footer_forbidden(s)) return 0
  if (is_active_item_footer(s)) return 1
  low = tolower(s)
  if (low ~ /^[ 	]*(\? for shortcuts|esc to cancel|press up to edit queued messages|press \? for help|update available|shift\+tab)([ 	]|$)/) return 1
  if (low ~ /^[ 	]*(auto|plan|accept-edits|default)[ 	]+\302\267[ 	]+/) return 1
  if (low ~ /[ 	][ 	]+(auto|plan|accept-edits)[ 	]+\302\267[ 	]+/) return 1
  if (low ~ /^[ 	]*(gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*[ 	]+\302\267[ 	]+(none|low|medium|high|xhigh|max|extra)([ 	]|\302\267|$)/) return 1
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
      if (ch == " " || ch == "\t") continue
      if (ch == ">") { past = 1; continue }
      return 0
    }
    if (ch == " " || ch == "\t") continue
    if (!fg_grey && !(dim && !fg_other)) return 0
  }
  return past
}
function find_prompt(top, bot,  i, t) {
  for (i = top + 1; i < bot; i++) {
    if (is_aux_hdr(pl[i])) continue
    t = pl[i]; sub(/^[ 	]+/, "", t)
    if (substr(t, 1, 1) == ">") return i
    return 0
  }
  return 0
}
{ raw[NR] = $0; pl[NR] = strip_sgr($0) }
END {
  bot = 0; fn = 0; saw_act = 0
  for (i = NR; i >= 1; i--) {
    if (pl[i] ~ /^[ 	]*$/) continue
    if (fn >= 16) break
    if (is_rule(pl[i])) {
      if (!bot || saw_act) {
        bot = i; saw_act = 0; fn++
        continue
      }
      break
    }
    if (is_box_footer(pl[i])) {
      if (bot) {
        if (is_active_item_footer(pl[i])) {
          saw_act = 1; fn++
          continue
        }
        break
      }
      fn++
      continue
    }
    break
  }
  if (bot < 3) exit
  canon = "\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200"
  for (top = bot - 2; top >= 1 && bot - top <= 88; top--) {
    if (!is_top_rule(pl[top])) continue
    pi = find_prompt(top, bot)
    if (pi > 0) {
      if (is_ctx_div(pl[top])) print canon
      else print pl[top]
      for (i = top + 1; i < pi; i++) print pl[i]
      for (i = pi; i < bot; i++) {
        vis = pl[i]
        if (i == pi) sub(/^[ 	]*>/, "", vis)
        gsub(/[ 	]+/, "", vis)
        if (vis == "" || line_all_grey(raw[i], i == pi)) {
          if (i == pi) print ">"
          else print ""
        } else {
          print pl[i]
        }
      }
      print pl[bot]
      exit
    }
  }
}'`

// agyBoxHasTextPipe checks whether stdout of agyBoxPipe holds any non-whitespace
// characters after the ">" prompt (ignoring auxiliary header lines). Exits 0 if
// text is present, 1 if empty. Used by the host-side abox:<digest> gate.
const agyBoxHasTextPipe = `LC_ALL=C awk '
function is_aux_hdr(s) {
  if (s ~ /^[ 	]*$/) return 1
  if (s ~ /^[ 	]*\342\206\221[ 	]+[0-9]+[ 	]+more[ 	]+lines?[ 	]*$/) return 1
  if (s ~ /^[ 	]*((\342\226\270|\342\226\272|\342\226\266)[ 	]+)?\360\237\223\216/) return 1
  if (s ~ /^[ 	]*\342\216\277[ 	]+Interrupted($|[ 	]|\302\267)/) return 1
  return 0
}
{ a[NR] = $0 }
END {
  if (NR < 3) exit 1
  pi = 0
  for (i = 2; i < NR; i++) {
    if (is_aux_hdr(a[i])) continue
    t = a[i]; sub(/^[ 	]+/, "", t)
    if (substr(t, 1, 1) == ">") { pi = i; break }
    exit 1
  }
  if (!pi) exit 1
  for (i = pi; i < NR; i++) {
    t = a[i]
    if (i == pi) { sub(/^[ 	]*>/, "", t) }
    gsub(/[ 	]+/, "", t)
    if (t != "") exit 0
  }
  exit 1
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
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	top, _, boxed := agyBoxBounds(lines)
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
			screen = string(res.Out)
		}
	}
	waits := err == nil && agyScreenAsks(screen)
	var queued []convo.Queued
	if err == nil && !waits {
		queued = agyQueuedOnScreen(screen)
	}
	if err == nil {
		if m := agyModeOnScreen(screen); m != "" {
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
