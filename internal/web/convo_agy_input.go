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

// agyAsking: lower-cased phrases present in agy's permission, question, or
// trust prompts. Deliberately excludes "esc to cancel", which agy also prints
// on its working footer bar whenever a turn or command is running (including
// while showing the non-blocking "How's the CLI experience so far?" feedback
// strip).
var agyAsking = []string{
	"requesting permission for:",
	"run this command?",
	"do you trust the contents of this project?",
	"↑/↓ navigate",
	"tab amend",
	"ctrl+g edit/expand",
	"ctrl+r review",
	"esc skip",
	"enter confirm",
}

// agyChoiceCursorRe matches the active numbered option line of an interactive
// permission or question menu (e.g. "> 1. Yes, run command"), without matching
// the non-blocking "[1] Good [2] Fine [3] Bad [0] Skip" feedback strip.
var agyChoiceCursorRe = regexp.MustCompile(`(?m)^[ \t]*[>›❯][ \t]*\d+\.[ \t]+\S`)

// agyQuestionHeaderRe matches agy's multi-question header ("Question 1/2").
var agyQuestionHeaderRe = regexp.MustCompile(`(?m)^[ \t]*Question[ \t]+\d+/\d+`)

// agyPickerHintRe matches interactive slash-panel footer keybinding hints
// (e.g. "esc to close", "esc back", "↑/↓ select · enter confirm · esc close"),
// while deliberately excluding plain working footers ("esc to cancel").
var (
	agyPickerEscCloseRe = regexp.MustCompile(`(?i)\besc(?:ape)?\s+(?:to\s+)?(?:close|back|go\s+back|dismiss|exit|return|quit)\b`)
	agyPickerNavRe      = regexp.MustCompile(`(?i)(?:↑/?↓|↑↓|←/?→|j/k)\s*(?:to\s+)?(?:move|select|navigate|scroll|switch|browse)|enter\s+(?:to\s+)?(?:select|open|switch|view|apply|restore|rewind|resume|toggle)`)
	agyPickerEscWordRe  = regexp.MustCompile(`(?i)\besc(?:ape)?\b`)
	agyWorkingCancelRe  = regexp.MustCompile(`(?i)^\s*esc\s+to\s+cancel\b`)
)

// agyRule: a plain horizontal rule drawn above and below agy's input box (≥12 box-drawing dashes).
var agyRule = regexp.MustCompile(`^[ \t]*─{12,}[ \t]*$`)

// agyContextDividerRe: agy 1.6.1's top input-box divider showing context window
// usage, e.g. "────── 14% · 28k/200k ctx ──" or "── 5% · 50k/1m ctx ──".
// Kept in exact parity with agyBoxPipe and corrald's isAgyContextDivider.
var agyContextDividerRe = regexp.MustCompile(`^[ \t]*─{2,}[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?/[0-9]+(?:\.[0-9]+)?[kKmM]?)?(?:[ \t]+ctx)?[ \t]+─{2,}[ \t]*$`)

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

// agyActiveItemRowRe and agyActiveSummaryRe match agy's bottom ActiveItemsModel
// task/subagent rows and status bar lines so bottom-anchored prompt detection
// can skip them without scanning stale scrollback.
var (
	agyActiveItemRowRe = regexp.MustCompile(`(?i)^[ \t]*[●◐○◌▸►▶][ \t]+(?:\[\d{1,2}:\d{2}(?::\d{2})?\]|.*(?:\b(?:running|working|queued|in progress)\b|\(running\)|\(working\)))`)
	agyActiveSummaryRe = regexp.MustCompile(`(?i)^[ \t]*(?:·[ \t]*)?\d+[ \t]+(?:background[ \t]+tasks?|task\(s\))\b`)
	agyFooterStatusRe  = regexp.MustCompile(`(?i)(?:^\s*(?:\? for shortcuts|esc to cancel|press up to edit queued messages)\b|(?:^|\s{2,})(?:auto|plan|accept-edits)\s+·)`)
)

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

func isAgyActiveFooterLine(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return true
	}
	if agyRule.MatchString(line) || isAgyContextDivider(line) {
		return true
	}
	if agyFooterStatusRe.MatchString(line) || agyActiveSummaryRe.MatchString(line) || agyActiveItemRowRe.MatchString(line) {
		return true
	}
	return false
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

// agyIdleInputColor is agyIdleInput on an ANSI-coloured screen: only grey/dim
// text inside the input box (SGR 2, 90, 38;5;8/240..250, colon SGR, or
// low-saturation truecolor grey) counts as empty. Non-grey text is ALWAYS
// treated as a real user draft (errDraft), even if its literal words happen to
// match a placeholder phrase.
func agyIdleInputColor(ansiScreen string) error {
	cleanANSI := strings.NewReplacer("\x00", "", "\r", "").Replace(ansiScreen)
	plain := panelSGR.ReplaceAllString(cleanANSI, "")
	rawLines := strings.Split(strings.TrimRight(cleanANSI, "\n"), "\n")
	plainLines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	if len(rawLines) != len(plainLines) {
		return agyIdleInput(plain)
	}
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
	cleanANSI := strings.NewReplacer("\x00", "", "\r", "").Replace(colorScr)
	plain := panelSGR.ReplaceAllString(cleanANSI, "")
	rawLines := strings.Split(strings.TrimRight(cleanANSI, "\n"), "\n")
	plainLines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	if len(rawLines) != len(plainLines) {
		return "", false
	}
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
	for _, w := range agyAsking {
		if strings.Contains(lowFoot, w) {
			return errAgyAsks
		}
	}
	if strings.Contains(lowFoot, "allow once") &&
		(strings.Contains(lowFoot, "allow always") || strings.Contains(lowFoot, "deny") || strings.Contains(lowFoot, "reject") || strings.Contains(lowFoot, "confirm") || strings.Contains(lowFoot, "skip")) {
		return errAgyAsks
	}
	if agyChoiceCursorRe.MatchString(foot) || agyQuestionHeaderRe.MatchString(foot) {
		return errAgyAsks
	}
	if agyFooterLooksLikePicker(tail) {
		return errAgyPicker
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
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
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

// agyBoxBoundsWithPrompt locates agy's input box (top divider, bottom plain
// rule, and ">" prompt row) within the bottom 90-line capture window. Supports
// agy 1.6.1's contextDivider top rule, auxiliary header lines ("↑ N more lines",
// "📎 ...", "⎿ Interrupted"), and a bottom ActiveItemsModel task strip.
func agyBoxBoundsWithPrompt(lines []string) (top, bot, promptIdx int, ok bool) {
	// Collect up to 8 plain bottom-rule candidates within the last 48 non-blank lines.
	var bots []int
	seen := 0
	for i := len(lines) - 1; i >= 0 && seen < 48; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		seen++
		if agyRule.MatchString(lines[i]) {
			bots = append(bots, i)
			if len(bots) >= 8 {
				break
			}
		}
	}
	for _, b := range bots {
		t := -1
		for i := b - 2; i >= 0 && b-i <= 60; i-- {
			if isAgyTopRule(lines[i]) {
				t = i
				break
			}
		}
		if t < 0 || b-t < 2 || b-t > 60 {
			continue
		}
		if pi, found := agyBoxPromptLine(lines, t, b); found {
			return t, b, pi, true
		}
	}
	return 0, 0, 0, false
}

// agyBox returns the lines of agy's input box (from its top rule through its
// bottom rule, trailing spaces trimmed), matching agyBoxPipe on the host and
// corrald's agyBox byte-for-byte. Only a top border strictly matching
// contextDivider is normalized to agyCanonicalTopRule; box contents are NEVER
// stripped or altered.
func agyBox(raw []byte) (box []string, ok bool) {
	s := strings.NewReplacer("\x00", "", "\r", "").Replace(string(raw))
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	top, bot, _, ok := agyBoxBoundsWithPrompt(lines)
	if !ok {
		return nil, false
	}
	out := make([]string, bot-top+1)
	copy(out, lines[top:bot+1])
	if isAgyContextDivider(out[0]) {
		out[0] = agyCanonicalTopRule
	}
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
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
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
	plain := panelSGR.ReplaceAllString(screen, "")
	box, ok := agyBox([]byte(plain))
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

// agyBoxPipe: agyBox on the host, printing the exact same lines whose SHA-256
// equals agyBoxDigest (empty when the input box is absent, e.g. while agy
// displays a permission prompt, question, picker, or trust dialog). Walks up
// across rule pairs so a background task strip below the input box is skipped
// cleanly, supports agy 1.6.1 contextDivider top rules (normalizing ONLY a
// strict contextDivider top border to 12 box-drawing dashes, never stripping
// inner draft text) and auxiliary header lines before ">".
// UTF-8 bytes of "─" (U+2500) are \342\224\200 (12 repeats = 36 bytes).
const agyBoxPipe = `tr -d '\000\r' | LC_ALL=C sed 's/[ 	]*$//' | LC_ALL=C awk '
function is_rule(s,  t) {
  t = s
  gsub(/^[ 	]+|[ 	]+$/, "", t)
  if (length(t) < 36) return 0
  gsub(/\342\224\200/, "", t)
  return t == ""
}
function is_ctx_div(s) {
  return s ~ /^[ 	]*(\342\224\200)(\342\224\200)+[ 	]+[0-9][0-9]?[0-9]?%([ 	]*\302\267[ 	]*[0-9]+(\.[0-9]+)?[kKmM]?\/[0-9]+(\.[0-9]+)?[kKmM]?)?([ 	]+ctx)?[ 	]+(\342\224\200)(\342\224\200)+[ 	]*$/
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
function find_prompt(top, bot,  i, t) {
  for (i = top + 1; i < bot; i++) {
    if (is_aux_hdr(a[i])) continue
    t = a[i]; sub(/^[ 	]+/, "", t)
    if (substr(t, 1, 1) == ">") return i
    return 0
  }
  return 0
}
{ a[NR] = $0 }
END {
  s = 0; nb = 0
  for (i = NR; i >= 1 && s < 48; i--) {
    t = a[i]; gsub(/^[ 	]+/, "", t)
    if (t == "") continue
    s++
    if (is_rule(a[i])) {
      nb++; b[nb] = i
      if (nb >= 8) break
    }
  }
  canon = "\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200\342\224\200"
  for (k = 1; k <= nb; k++) {
    bot = b[k]; top = 0
    for (i = bot - 2; i >= 1 && bot - i <= 60; i--) {
      if (is_top_rule(a[i])) { top = i; break }
    }
    if (!top || bot - top < 2 || bot - top > 60) continue
    if (find_prompt(top, bot) > 0) {
      if (is_ctx_div(a[top])) print canon
      else print a[top]
      for (i = top + 1; i <= bot; i++) print a[i]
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
