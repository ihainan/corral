package convo

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ErrMenuChanged is returned by PressMenuEnterFor when the live terminal screen
// highlights a different option (name or scope) after navigation than the user
// chose.
var ErrMenuChanged = errors.New("approval menu changed")

// ErrMenuUnreadable is returned whenever a menu Enter verification cannot
// clearly read the cursor option, cannot resolve the target option, finds a
// mismatch between the frontend-clicked option name and the backend target, or
// receives an empty target. No keys are sent.
var ErrMenuUnreadable = errors.New("could not read the options clearly in the terminal; please answer in the terminal")

// Semantic gate sentinel errors returned by StepSemanticKey and
// PressMenuEnterSemantic.
var (
	ErrPromptChanged      = errors.New("prompt content changed")
	ErrPromptStateChanged = errors.New("prompt interactive state changed")
	ErrInstanceChanged    = errors.New("prompt instance answered or superseded")
	ErrInstanceUnverified = errors.New("prompt instance could not be verified")
	ErrStepNotApplied     = errors.New("key did not move prompt to expected state")
)

// MenuEnterRepaintPause is the brief settle delay after sending arrow keys
// before re-reading the live screen to verify cursor position prior to Enter.
// Overridable in tests.
var MenuEnterRepaintPause = 150 * time.Millisecond

// SemanticStepPollSchedule is the backoff schedule used by StepSemanticKey to
// confirm a navigation, tab-switch, or checkbox-toggle key took effect.
// Overridable in tests.
var SemanticStepPollSchedule = []time.Duration{
	40 * time.Millisecond,
	80 * time.Millisecond,
	120 * time.Millisecond,
	200 * time.Millisecond,
	300 * time.Millisecond,
}

const (
	// Shared narrow-screen continuation lookback and footer limits, kept in
	// exact parity with web/src/terminal/menu.ts.
	maxMenuContLines = 12
	menuFooterLimit  = 6
)

var (
	menuSGRRe           = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
	menuBroadScopeRe    = regexp.MustCompile(`(?i)\b(?:always|session|workspace|project|directory|permanent|forever)\b`)
	menuNumberedRowRe   = regexp.MustCompile(`^[\s│|]*([❯›>▶→●◉])?\s*([1-9])[.)]\s+(\S.*?)\s*[│|]?\s*$`)
	menuMoreLineRe      = regexp.MustCompile(`^[\s│|]{3,}(\S.*?)\s*[│|]?\s*$`)
	menuKeyHintRe       = regexp.MustCompile(`(?i)^[\s│|]*(?:(?:press\s+)?(?:esc|enter|tab|ctrl|shift|space)\b|[↑↓←→]+)(?:\s+(?:to\b|select|confirm|continue|cancel|skip|back|navigate|add|submit|interrupt)|[\s·•|])`)
	menuHintOrBlankRe   = regexp.MustCompile(`(?i)^[\s│|╭╮╰╯─━┌┐└┘├┤]*$|\b(esc|cancel|confirm|continue|navigate|select|skip|back|submit|amend)\b|^\s*(?:auto|plan|accept-edits)\s*·`)
	menuBetweenRuleRe   = regexp.MustCompile(`^[\s│|]*[─━]{4,}[\s─━]*$`)
	menuCursorFootRe    = regexp.MustCompile(`(?i)^[\s│|]*(?:enter\s+to\s+confirm\b|↑/?↓\s+navigate\s*·\s*enter\s+confirm\b)`)
	menuCursorRowRe     = regexp.MustCompile(`^([\s│|]*)([❯>]\s+)?(\S.*?)\s*[│|]?\s*$`)
	menuChoiceHeadRe    = regexp.MustCompile(`^[\s│|]*(?:[❯›>▶→●◉])?\s*[1-9][.)]\s+(?:\[[ ✔✓xX]\]\s+)?`)
	menuChoiceHeadNumRe = regexp.MustCompile(`^[\s│|]*(?:[❯›>▶→●◉])?\s*[1-9][.)]\s+`)
	menuDescribesRe     = regexp.MustCompile(`(?i)to navigate|space to toggle`)
	menuOwnAnswerRe     = regexp.MustCompile(`(?i)^(?:(?:\[[ ✔✓xX]\]\s+)?Type something(?:\s+else)?\.?|Chat about this)$`)
	menuCheckboxRe      = regexp.MustCompile(`^\[[ ✔✓xX]\]\s+`)
	menuNumPrefixRe     = regexp.MustCompile(`^[1-9][.)]\s+`)
	menuCodexHintRe     = regexp.MustCompile(`(?i)(?:press\s+)?(?:tab|enter|esc|space|←/→|↑/↓)\s+(?:to\s+)?(?:add\s+notes|submit(?:\s+(?:all|answer))?|navigate(?:\s+questions)?|interrupt|confirm|continue|cancel|skip|go\s+back|back|select)\b`)
	menuCodexCleanRe    = regexp.MustCompile(`(?i)[|·\s]+|\bor\b`)
	menuASCIIWordRe     = regexp.MustCompile(`(?i)^\s+([a-z]+)\b`)

	// Claude Code AskUserQuestion side-by-side preview box and footer chrome.
	// Kept in exact parity with web/src/terminal/menu.ts.
	menuPreviewTopRe   = regexp.MustCompile(`^((?:.*?\S)?)\s{2,}[┌╭][─━]+[┐╮]\s*$`)
	menuPreviewBotRe   = regexp.MustCompile(`^((?:.*?\S)?)\s{2,}[└╰][─━]+[┘╯]\s*$`)
	menuPreviewCutRe   = regexp.MustCompile(`(?i)^((?:.*?\S)?)\s{2,}[├┣][─━\s]*✂\x{fe0f}?[─━\s]*\d+\s+lines?\s+hidden[─━\s]*[┤┫]\s*$`)
	menuPreviewMidRe   = regexp.MustCompile(`^((?:.*?\S)?)\s{2,}[├┣][─━]+.*[┤┫]\s*$`)
	menuPreviewBodyRe  = regexp.MustCompile(`^((?:.*?\S)?)\s{2,}[│┃].*[│┃]\s*$`)
	menuStackedTopRe   = regexp.MustCompile(`^\s*[┌╭][─━]+[┐╮]\s*$`)
	menuStackedBotRe   = regexp.MustCompile(`^\s*[└╰][─━]+[┘╯]\s*$`)
	menuStackedBodyRe  = regexp.MustCompile(`^\s*[│┃].*[│┃]\s*$`)
	menuStackedMidRe   = regexp.MustCompile(`^\s*[├┣][─━]+.*[┤┫]\s*$`)
	menuBareCutRe      = regexp.MustCompile(`(?i)^\s*[├┣─━][─━\s]*✂\x{fe0f}?[─━\s]*\d+\s+lines?\s+hidden[─━\s]*[┤┫─━]\s*$`)
	menuNotesHintRe    = regexp.MustCompile(`(?i)^\s*Notes:\s*press\s+n\b`)
	menuNotesContRe    = regexp.MustCompile(`(?i)^\s+(?:to\s+add\s+notes|add\s+notes|notes)\s*$`)
	menuChatFooterRe   = regexp.MustCompile(`(?i)^\s*Chat about this\s*$`)
	menuChatRowRe      = regexp.MustCompile(`(?i)^\s*(?:❯\s+)?Chat about this\s*$`)
	menuSubmitRowRe    = regexp.MustCompile(`^(?:\s*(❯)\s+|\s+)(Submit|Next)\s*$`)
	menuAskFooterCueRe = regexp.MustCompile(`(?i)\bto\s+navigate\b|\benter\s+to\s+select\b|\bnotes:\s*press\s+n\b`)
)

// MenuOption represents a single selectable option parsed from a terminal
// approval or choice menu (Devin, Claude Code, Codex, Antigravity).
type MenuOption struct {
	Target   string // canonical target verified before Enter/digit (label + scope when present)
	Label    string // normalized option text without number prefix or Devin scope
	Selected bool
	Number   int // on-screen option number (1-9) parsed from the menu row; 0 if unnumbered
}

// ParsedMenu holds the parsed options and cursor index of an on-screen menu.
type ParsedMenu struct {
	Kind     string // "devin" | "numbered" | "cursor"
	Options  []MenuOption
	Selected int
}

// cleanMenuScreen strips NUL, CR, and ANSI SGR escape sequences.
func cleanMenuScreen(screen string) string {
	s := strings.NewReplacer("\x00", "", "\r", "").Replace(screen)
	return menuSGRRe.ReplaceAllString(s, "")
}

func normMenuText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func menuJoinWrapped(a, b string) string {
	if len(a) >= 2 && a[len(a)-1] == '-' {
		c := a[len(a)-2]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			return a + b
		}
	}
	return a + " " + b
}

// stripCodexHints mirrors menu.ts's codexHint stripping without negative
// lookahead (for Go's RE2 engine).
func stripCodexHints(tail string) string {
	var out strings.Builder
	pos := 0
	for pos < len(tail) {
		loc := menuCodexHintRe.FindStringIndex(tail[pos:])
		if loc == nil {
			out.WriteString(tail[pos:])
			break
		}
		out.WriteString(tail[pos : pos+loc[0]])
		matched := tail[pos+loc[0] : pos+loc[1]]
		nextPos := pos + loc[1]
		if strings.HasSuffix(strings.ToLower(matched), "select") {
			for words := 0; words < 3 && nextPos < len(tail); words++ {
				wm := menuASCIIWordRe.FindStringSubmatchIndex(tail[nextPos:])
				if wm == nil {
					break
				}
				word := strings.ToLower(tail[nextPos+wm[2] : nextPos+wm[3]])
				if word == "or" || word == "esc" {
					break
				}
				nextPos += wm[1]
			}
		}
		out.WriteByte(' ')
		pos = nextPos
	}
	return menuCodexCleanRe.ReplaceAllString(out.String(), "")
}

// codexMenuLines mirrors web/src/terminal/menu.ts's codexLinesWithFooter.
func codexMenuLines(lines []string) ([]string, bool) {
	last := -1
	for i := len(lines) - 1; i >= 0 && len(lines)-i <= maxMenuContLines; i-- {
		if menuNumberedRowRe.MatchString(lines[i]) {
			last = i
			break
		}
	}
	if last < 0 {
		return lines, true
	}
	end := last + 1
	for end < len(lines) && menuGoesOn(lines, end) {
		end++
	}
	var tailParts []string
	for _, l := range lines[end:] {
		if t := strings.TrimSpace(l); t != "" {
			tailParts = append(tailParts, t)
		}
	}
	tail := strings.Join(tailParts, " ")
	if stripCodexHints(tail) != "" {
		return nil, false
	}
	return lines[:end], true
}

// ParseChoiceMenu parses an approval or choice menu at the bottom of screen
// across Devin, Claude Code, Codex, and Antigravity CLI.
func ParseChoiceMenu(screen string) (*ParsedMenu, bool) {
	return ParseChoiceMenuFor("", screen)
}

// ParseChoiceMenuFor parses an approval or choice menu using agent-specific
// wrapping and footer rules matching web/src/terminal/menu.ts.
func ParseChoiceMenuFor(agent, screen string) (*ParsedMenu, bool) {
	plain := cleanMenuScreen(screen)
	ag := strings.ToLower(strings.TrimSpace(agent))
	parseDevin := func() (*ParsedMenu, bool) {
		dv := ParseDevinScreen(plain)
		if dv.State != DevinStateApproval || dv.Approval == nil ||
			dv.Approval.Selected < 0 || dv.Approval.Selected >= len(dv.Approval.Options) {
			return nil, false
		}
		opts := make([]MenuOption, len(dv.Approval.Options))
		for i, o := range dv.Approval.Options {
			opts[i] = MenuOption{
				Target:   DevinApprovalOptionTarget(o),
				Label:    normMenuText(o.Label),
				Selected: i == dv.Approval.Selected,
			}
		}
		return &ParsedMenu{Kind: "devin", Options: opts, Selected: dv.Approval.Selected}, true
	}
	if ag == "devin" {
		return parseDevin()
	}

	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	if ag == "codex" {
		cxLines, ok := codexMenuLines(lines)
		if !ok {
			return nil, false
		}
		return parseNumberedChoiceMenuAt(cxLines, true, false)
	}
	if m, ok := parseNumberedChoiceMenuAt(lines, false, false); ok {
		return m, true
	}
	if m, ok := parseCursorChoiceMenu(lines); ok {
		return m, true
	}
	if ag == "" {
		if cxLines, ok := codexMenuLines(lines); ok {
			if m, ok := parseNumberedChoiceMenuAt(cxLines, true, false); ok {
				return m, true
			}
		}
		return parseDevin()
	}
	return nil, false
}

// parseChoiceMenuForDigit parses a menu for single-digit replies. It first runs
// the strict ParseChoiceMenuFor parser (requiring numbering from 1), and only
// when that fails allows a visible contiguous scrolled slice (e.g. "2. [ ] …",
// "3. …", "4. …" after option 1 scrolled off-screen on a narrow pane) at the
// bottom of the screen with a highlighted row and no duplicate numbers.
func parseChoiceMenuForDigit(agent, screen string) (*ParsedMenu, bool) {
	if m, ok := ParseChoiceMenuFor(agent, screen); ok {
		return m, true
	}
	ag := strings.ToLower(strings.TrimSpace(agent))
	if ag == "devin" {
		return nil, false
	}
	plain := cleanMenuScreen(screen)
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	if ag == "codex" {
		cxLines, ok := codexMenuLines(lines)
		if !ok {
			return nil, false
		}
		return parseNumberedChoiceMenuAt(cxLines, true, true)
	}
	if m, ok := parseNumberedChoiceMenuAt(lines, false, true); ok {
		return m, true
	}
	if ag == "" {
		if cxLines, ok := codexMenuLines(lines); ok {
			if m, ok := parseNumberedChoiceMenuAt(cxLines, true, true); ok {
				return m, true
			}
		}
	}
	return nil, false
}

func menuLead(l string) int {
	n := 0
	for _, r := range l {
		if r == ' ' || r == '\t' || r == '│' || r == '|' {
			n++
		} else {
			break
		}
	}
	return n
}

func menuGoesOn(lines []string, i int) bool {
	return menuGoesOnMode(lines, i, false)
}

func menuGoesOnMode(lines []string, i int, beside bool) bool {
	if !menuMoreLineRe.MatchString(lines[i]) || menuKeyHintRe.MatchString(lines[i]) ||
		menuBareCutRe.MatchString(lines[i]) || menuNotesHintRe.MatchString(lines[i]) ||
		IsScrollHint(lines[i]) || menuChatRowRe.MatchString(lines[i]) ||
		menuSubmitRowRe.MatchString(lines[i]) {
		return false
	}
	for j := i - 1; j >= 0 && i-j <= maxMenuContLines; j-- {
		head := menuChoiceHeadRe.FindString(lines[j])
		if head != "" && menuNumberedRowRe.MatchString(lines[j]) {
			lead := menuLead(lines[i])
			headLen := len([]rune(head))
			headNumLen := headLen
			if hn := menuChoiceHeadNumRe.FindString(lines[j]); hn != "" {
				headNumLen = len([]rune(hn))
			}
			if beside {
				return lead >= headNumLen-1 && lead <= headLen
			}
			return lead == headLen || lead == headNumLen
		}
		if !menuMoreLineRe.MatchString(lines[j]) {
			return false
		}
	}
	return false
}

// IsMenuPreviewTruncationLine reports whether line is a standalone Claude Code
// preview-box truncation divider (e.g. "├─── ✂ ─── 1 lines hidden ───┤").
func IsMenuPreviewTruncationLine(line string) bool {
	return menuBareCutRe.MatchString(line)
}

func stripMenuPreviewLine(line string, allowTop, allowBot, allowBody bool) (left string, kind string, ok bool) {
	if allowTop {
		if m := menuPreviewTopRe.FindStringSubmatch(line); m != nil {
			return m[1], "top", true
		}
	}
	if allowBot {
		if m := menuPreviewBotRe.FindStringSubmatch(line); m != nil {
			return m[1], "bot", true
		}
	}
	if allowBody {
		if m := menuPreviewCutRe.FindStringSubmatch(line); m != nil {
			return m[1], "cut", true
		}
		if m := menuPreviewMidRe.FindStringSubmatch(line); m != nil {
			return m[1], "mid", true
		}
		if m := menuPreviewBodyRe.FindStringSubmatch(line); m != nil {
			return m[1], "body", true
		}
	}
	return "", "", false
}

func isMenuTrailingLineBelowPreview(lines []string, i int) bool {
	l := lines[i]
	if strings.TrimSpace(l) == "" {
		return true
	}
	if IsDecorativeLine(l) || IsStatusFooterLine(l) || menuBareCutRe.MatchString(l) || menuHintOrBlankRe.MatchString(l) || menuKeyHintRe.MatchString(l) {
		return true
	}
	if !strings.Contains(l, "❯") && (menuChatFooterRe.MatchString(l) || menuNotesHintRe.MatchString(l)) {
		return true
	}
	if i > 0 && menuNotesContRe.MatchString(l) && menuNotesHintRe.MatchString(lines[i-1]) {
		return true
	}
	if i > 0 && !strings.Contains(l, "❯") && !menuNumberedRowRe.MatchString(l) &&
		!strings.Contains(lines[i-1], "❯") && !menuNumberedRowRe.MatchString(lines[i-1]) {
		a, b := strings.TrimSpace(lines[i-1]), strings.TrimSpace(l)
		if menuKeyHintRe.MatchString(a+" "+b) || IsAskKeyHintLine(a+" "+b) || IsAskKeyHintLine(a+b) {
			return true
		}
	}
	if i > 1 && !strings.Contains(l, "❯") && !menuNumberedRowRe.MatchString(l) &&
		!strings.Contains(lines[i-1], "❯") && !menuNumberedRowRe.MatchString(lines[i-1]) &&
		!strings.Contains(lines[i-2], "❯") && !menuNumberedRowRe.MatchString(lines[i-2]) {
		a, b, c := strings.TrimSpace(lines[i-2]), strings.TrimSpace(lines[i-1]), strings.TrimSpace(l)
		if a != "" && b != "" && c != "" && (IsAskKeyHintLine(a+" "+b+" "+c) || IsAskKeyHintLine(a+b+c) || IsAskKeyHintLine(a+" "+b+c) || IsAskKeyHintLine(a+b+" "+c)) {
			return true
		}
	}
	if menuNumberedRowRe.MatchString(l) || menuSubmitRowRe.MatchString(l) {
		return true
	}
	if menuMoreLineRe.MatchString(l) && i > 0 {
		for j := i - 1; j >= 0 && i-j <= maxMenuContLines; j-- {
			if menuNumberedRowRe.MatchString(lines[j]) {
				return true
			}
			if !menuMoreLineRe.MatchString(lines[j]) {
				break
			}
		}
	}
	return false
}

// StripMenuBesidePreview detects a Claude Code AskUserQuestion side-by-side
// preview box drawn to the right of the option list (including truncated
// previews containing "├─── ✂ ─── N lines hidden ───┤" and boxes spanning
// only a subset of options or extending past the last option), and returns a
// copy of lines with the right-hand preview box removed while preserving line
// indices. previewOnly[i] is true for lines that held only the preview box.
func StripMenuBesidePreview(lines []string) (out []string, previewOnly []bool, beside bool) {
	n := len(lines)
	for n > 0 && strings.TrimSpace(lines[n-1]) == "" {
		n--
	}
	if n < 2 {
		return lines, nil, false
	}
	minIdx := n - 60
	if minIdx < 0 {
		minIdx = 0
	}
	for bot := n - 1; bot >= minIdx; bot-- {
		if _, _, ok := stripMenuPreviewLine(lines[bot], false, true, false); ok {
			boxTop := -1
			allBody := true
			lim := bot - 40
			if lim < 0 {
				lim = 0
			}
			for i := bot - 1; i >= lim; i-- {
				_, kind, ok := stripMenuPreviewLine(lines[i], true, false, true)
				if !ok {
					allBody = false
					break
				}
				if kind == "top" {
					boxTop = i
					break
				}
			}
			// If the top border scrolled off the top of the viewport, accept
			// line 0 as boxTop when every line from 0..bot-1 is preview body.
			if boxTop < 0 && allBody && lim == 0 && bot >= 1 {
				boxTop = 0
			}
			if boxTop >= 0 {
				hasOpt := false
				stripped := make([]string, bot-boxTop+1)
				for i := boxTop; i <= bot; i++ {
					left, _, _ := stripMenuPreviewLine(lines[i], i == boxTop, i == bot, i < bot)
					stripped[i-boxTop] = left
					if menuNumberedRowRe.MatchString(left) {
						hasOpt = true
					}
				}
				if hasOpt {
					out = make([]string, len(lines))
					copy(out, lines)
					previewOnly = make([]bool, len(lines))
					for i := boxTop; i <= bot; i++ {
						out[i] = stripped[i-boxTop]
						if strings.TrimSpace(out[i]) == "" {
							previewOnly[i] = true
						}
					}
					return out, previewOnly, true
				}
			}
		}
		if !isMenuTrailingLineBelowPreview(lines, bot) {
			break
		}
	}
	return lines, nil, false
}

func matchStackedPreviewTop(lines []string, bot int) int {
	if !menuStackedBotRe.MatchString(lines[bot]) {
		return -1
	}
	lim := bot - 40
	if lim < 0 {
		lim = 0
	}
	for j := bot - 1; j >= lim; j-- {
		if menuStackedTopRe.MatchString(lines[j]) {
			return j
		}
		if !menuStackedBodyRe.MatchString(lines[j]) && !menuStackedMidRe.MatchString(lines[j]) && !menuBareCutRe.MatchString(lines[j]) {
			return -1
		}
	}
	return -1
}

func menuGoesBetween(lines []string, i int, nextKey int) bool {
	if nextKey <= 1 {
		return false
	}
	trimmed := strings.TrimSpace(lines[i])
	if trimmed == "" || menuKeyHintRe.MatchString(lines[i]) || menuBetweenRuleRe.MatchString(lines[i]) ||
		strings.HasSuffix(trimmed, "?") || strings.HasSuffix(trimmed, "？") {
		return false
	}
	for j := i - 1; j >= 0 && i-j <= maxMenuContLines; j-- {
		if m := menuNumberedRowRe.FindStringSubmatch(lines[j]); m != nil {
			n, _ := strconv.Atoi(m[2])
			return n == nextKey-1
		}
		t := strings.TrimSpace(lines[j])
		if t == "" || menuKeyHintRe.MatchString(lines[j]) || menuBetweenRuleRe.MatchString(lines[j]) ||
			strings.HasSuffix(t, "?") || strings.HasSuffix(t, "？") {
			return false
		}
	}
	return false
}

func parseNumberedChoiceMenuAt(lines []string, codex, allowScrolledSlice bool) (*ParsedMenu, bool) {
	if !codex {
		start := len(lines) - 10
		if start < 0 {
			start = 0
		}
		hasDescribes := false
		for _, l := range lines[start:] {
			if menuDescribesRe.MatchString(l) {
				hasDescribes = true
				break
			}
		}
		if hasDescribes {
			if q, ok := parseNumberedChoiceMenu(lines, true, false, allowScrolledSlice); ok {
				for _, o := range q.Options {
					if menuOwnAnswerRe.MatchString(o.Label) || o.Target == "Submit" || o.Target == "Next" {
						return q, true
					}
				}
			}
		}
	}
	return parseNumberedChoiceMenu(lines, false, codex, allowScrolledSlice)
}

func parseNumberedChoiceMenu(lines []string, told, codex, allowScrolledSlice bool) (*ParsedMenu, bool) {
	var previewOnly []bool
	beside := false
	if !codex {
		lines, previewOnly, beside = StripMenuBesidePreview(lines)
	}
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	hasAskFooter := beside
	if !codex && !hasAskFooter {
		cueStart := end - 12
		if cueStart < 0 {
			cueStart = 0
		}
		for i := cueStart; i < end; i++ {
			if menuAskFooterCueRe.MatchString(lines[i]) || (!strings.Contains(lines[i], "❯") && menuChatFooterRe.MatchString(lines[i])) {
				hasAskFooter = true
				break
			}
		}
	}
	footerLimit := 0
	totalSkipped := 0
	maxFooter := menuFooterLimit
	maxSkipped := menuFooterLimit
	if hasAskFooter {
		maxFooter = 12
		maxSkipped = 48
	}
	for end > 0 && footerLimit < maxFooter && totalSkipped < maxSkipped &&
		!menuNumberedRowRe.MatchString(lines[end-1]) &&
		!(hasAskFooter && menuSubmitRowRe.MatchString(lines[end-1])) &&
		!menuGoesOnMode(lines, end-1, beside) {
		l := lines[end-1]
		if previewOnly != nil && previewOnly[end-1] {
			end--
			totalSkipped++
			continue
		}
		if strings.TrimSpace(l) == "" {
			end--
			totalSkipped++
			if !hasAskFooter {
				footerLimit++
			}
			continue
		}
		if hasAskFooter {
			if top := matchStackedPreviewTop(lines, end-1); top >= 0 {
				totalSkipped += end - top
				end = top
				footerLimit++
				continue
			}
			if menuBareCutRe.MatchString(l) {
				end--
				totalSkipped++
				footerLimit++
				continue
			}
			if !strings.Contains(l, "❯") && (menuChatFooterRe.MatchString(l) || IsScrollHint(l) || menuNotesHintRe.MatchString(l)) {
				end--
				totalSkipped++
				footerLimit++
				continue
			}
			if end >= 2 && menuNotesContRe.MatchString(l) && menuNotesHintRe.MatchString(lines[end-2]) {
				end -= 2
				totalSkipped += 2
				footerLimit++
				continue
			}
			if end >= 2 && !strings.Contains(l, "❯") && !menuNumberedRowRe.MatchString(l) &&
				!strings.Contains(lines[end-2], "❯") && !menuNumberedRowRe.MatchString(lines[end-2]) {
				a, b := strings.TrimSpace(lines[end-2]), strings.TrimSpace(l)
				if menuKeyHintRe.MatchString(a+" "+b) || IsAskKeyHintLine(a+" "+b) || IsAskKeyHintLine(a+b) {
					end -= 2
					totalSkipped += 2
					footerLimit++
					continue
				}
			}
			if end >= 3 && !strings.Contains(l, "❯") && !menuNumberedRowRe.MatchString(l) &&
				!strings.Contains(lines[end-2], "❯") && !menuNumberedRowRe.MatchString(lines[end-2]) &&
				!strings.Contains(lines[end-3], "❯") && !menuNumberedRowRe.MatchString(lines[end-3]) {
				a, b, c := strings.TrimSpace(lines[end-3]), strings.TrimSpace(lines[end-2]), strings.TrimSpace(l)
				if a != "" && b != "" && c != "" && (IsAskKeyHintLine(a+" "+b+" "+c) || IsAskKeyHintLine(a+b+c) || IsAskKeyHintLine(a+" "+b+c) || IsAskKeyHintLine(a+b+" "+c)) {
					end -= 3
					totalSkipped += 3
					footerLimit++
					continue
				}
			}
		}
		if !IsDecorativeLine(l) && !IsStatusFooterLine(l) && !menuHintOrBlankRe.MatchString(l) && !menuKeyHintRe.MatchString(l) && !menuBareCutRe.MatchString(l) {
			break
		}
		end--
		totalSkipped++
		footerLimit++
	}
	if end <= 0 {
		return nil, false
	}
	type row struct {
		num      int
		text     string
		selected bool
		submit   bool
	}
	var rows []row
	var more []string
	marked := 0
	top := -1
	seenSubmit := false
	for i := end - 1; i >= 0; i-- {
		m := menuNumberedRowRe.FindStringSubmatch(lines[i])
		if m == nil {
			if !codex && hasAskFooter && !seenSubmit && len(more) == 0 {
				if sm := menuSubmitRowRe.FindStringSubmatch(lines[i]); sm != nil {
					if len(rows) == 0 || (len(rows) == 1 && !rows[0].submit && menuChatFooterRe.MatchString(rows[0].text)) {
						sel := sm[1] != ""
						if sel {
							marked++
						}
						rows = append([]row{{text: sm[2], selected: sel, submit: true}}, rows...)
						seenSubmit = true
						continue
					}
				}
			}
			if menuGoesOnMode(lines, i, beside) {
				if mm := menuMoreLineRe.FindStringSubmatch(lines[i]); mm != nil {
					more = append([]string{mm[1]}, more...)
				}
				continue
			}
			if !told && len(rows) > 0 && !rows[0].submit && menuGoesBetween(lines, i, rows[0].num) {
				more = append([]string{strings.TrimSpace(lines[i])}, more...)
				continue
			}
			if told && len(rows) > 0 && len(more) == 0 && menuBetweenRuleRe.MatchString(lines[i]) {
				j := i - 1
				for j >= 0 && i-j <= 3 && menuBetweenRuleRe.MatchString(lines[j]) {
					j--
				}
				if j >= 0 && i-j <= 3 && (menuNumberedRowRe.MatchString(lines[j]) ||
					(hasAskFooter && menuSubmitRowRe.MatchString(lines[j])) ||
					menuGoesOnMode(lines, j, beside)) {
					i = j + 1
					continue
				}
			}
			break
		}
		n, _ := strconv.Atoi(m[2])
		var joined string
		if told && !beside {
			joined = m[3]
		} else if codex {
			joined = m[3]
			for _, part := range more {
				joined = menuJoinWrapped(joined, part)
			}
		} else {
			parts := append([]string{m[3]}, more...)
			joined = strings.Join(parts, " ")
		}
		text := normMenuText(joined)
		more = nil
		sel := m[1] != ""
		if sel {
			marked++
		}
		rows = append([]row{{num: n, text: text, selected: sel}}, rows...)
		top = i
	}
	if len(rows) < 2 || marked != 1 {
		return nil, false
	}
	if top > 0 && HasEarlierCursorMenu(lines, top) {
		return nil, false
	}
	numCount := 0
	startNum := 0
	hasCheckbox := false
	submitIdx := -1
	selIdx := -1
	opts := make([]MenuOption, len(rows))
	for i, r := range rows {
		if r.submit {
			if submitIdx >= 0 || numCount < 2 {
				return nil, false
			}
			submitIdx = i
			if r.selected {
				selIdx = i
			}
			lbl := r.text
			if lbl == "" {
				lbl = "Submit"
			}
			opts[i] = MenuOption{
				Target:   lbl,
				Label:    lbl,
				Selected: r.selected,
			}
			continue
		}
		if r.num < 1 || r.num > 9 {
			return nil, false
		}
		if numCount == 0 {
			if !allowScrolledSlice && r.num != 1 {
				return nil, false
			}
			startNum = r.num
		} else if r.num != startNum+numCount {
			return nil, false
		}
		numCount++
		if menuCheckboxRe.MatchString(r.text) {
			hasCheckbox = true
		}
		if r.selected {
			selIdx = i
		}
		opts[i] = MenuOption{
			Target:   strconv.Itoa(r.num) + ". " + r.text,
			Label:    r.text,
			Selected: r.selected,
			Number:   r.num,
		}
	}
	if numCount < 2 {
		return nil, false
	}
	if submitIdx >= 0 && !hasCheckbox && !rows[submitIdx].selected {
		return nil, false
	}
	if selIdx < 0 {
		return nil, false
	}
	return &ParsedMenu{Kind: "numbered", Options: opts, Selected: selIdx}, true
}

func parseCursorChoiceMenu(lines []string) (*ParsedMenu, bool) {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	footerIdx := -1
	for i := end - 1; i >= 0 && end-1-i < 4; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if menuCursorFootRe.MatchString(lines[i]) {
			footerIdx = i
			break
		}
		if !IsDecorativeLine(lines[i]) && !menuHintOrBlankRe.MatchString(lines[i]) {
			break
		}
	}
	if footerIdx <= 0 {
		return nil, false
	}
	e := footerIdx
	for e > 0 && strings.Trim(lines[e-1], " \t│|") == "" {
		e--
	}
	type row struct {
		text     string
		selected bool
	}
	var rows []row
	col := -1
	marked := 0
	for i := e - 1; i >= 0 && len(rows) <= 4; i-- {
		m := menuCursorRowRe.FindStringSubmatch(lines[i])
		if m == nil {
			break
		}
		at := len([]rune(m[1])) + len([]rune(m[2]))
		if col < 0 {
			col = at
		}
		if at != col || (m[2] == "" && len([]rune(m[1])) < 2) {
			break
		}
		text := normMenuText(m[3])
		if menuNumberedRowRe.MatchString("  " + text) {
			return nil, false
		}
		sel := m[2] != ""
		if sel {
			marked++
		}
		rows = append([]row{{text: text, selected: sel}}, rows...)
	}
	if len(rows) < 2 || len(rows) > 4 || marked != 1 {
		return nil, false
	}
	selIdx := -1
	opts := make([]MenuOption, len(rows))
	for i, r := range rows {
		if r.selected {
			selIdx = i
		}
		opts[i] = MenuOption{Target: r.text, Label: r.text, Selected: r.selected}
	}
	if selIdx < 0 {
		return nil, false
	}
	return &ParsedMenu{Kind: "cursor", Options: opts, Selected: selIdx}, true
}

// MenuSelectedTarget extracts the currently highlighted option's canonical
// target (name + scope when present) from any supported approval/choice menu.
func MenuSelectedTarget(screen string) (string, bool) {
	return MenuSelectedTargetFor("", screen)
}

// MenuSelectedTargetFor extracts the currently highlighted option's canonical
// target using agent-specific menu parsing rules.
func MenuSelectedTargetFor(agent, screen string) (string, bool) {
	m, ok := ParseChoiceMenuFor(agent, screen)
	if !ok || m.Selected < 0 || m.Selected >= len(m.Options) {
		return "", false
	}
	return m.Options[m.Selected].Target, true
}

func menuKeysHaveEnter(keys []string) bool {
	for _, k := range keys {
		if k == "enter" || k == "Enter" {
			return true
		}
	}
	return false
}

// MenuChoiceMatchesTarget checks whether the frontend-clicked choice name
// matches the backend-resolved canonical menu target.
func MenuChoiceMatchesTarget(choice, target string) bool {
	choice = strings.TrimSpace(choice)
	target = strings.TrimSpace(target)
	if choice == "" || target == "" {
		return false
	}
	if strings.ContainsRune(choice, '\t') {
		return MenuTargetMatches(target, choice)
	}
	wantLabel := normMenuText(menuNumPrefixRe.ReplaceAllString(choice, ""))
	tLabel, _, _ := strings.Cut(target, "\t")
	gotLabel := normMenuText(menuNumPrefixRe.ReplaceAllString(tLabel, ""))
	if wantLabel == "" || gotLabel == "" {
		return false
	}
	return wantLabel == gotLabel
}

// ResolveMenuEnterTarget is the fail-closed pre-key resolver for menu Enter
// replies. For any key sequence containing Enter, it refuses (returning
// ErrMenuUnreadable) unless:
//  1. A recognized menu with a highlighted cursor option is parsed from screen.
//  2. The requested keys cleanly resolve to an in-bounds, non-empty target.
//  3. When wantChoice is provided by the frontend, its option name matches the
//     resolved target option name.
//
// For non-Enter keys (e.g. Esc), it returns ("", nil).
func ResolveMenuEnterTarget(agent, screen string, keys []string, wantChoice string) (string, error) {
	if len(keys) == 0 {
		return "", ErrMenuUnreadable
	}
	if !menuKeysHaveEnter(keys) {
		return "", nil
	}
	m, ok := ParseChoiceMenuFor(agent, screen)
	if !ok || m.Selected < 0 || m.Selected >= len(m.Options) {
		return "", ErrMenuUnreadable
	}
	last := keys[len(keys)-1]
	if last != "enter" && last != "Enter" {
		return "", ErrMenuUnreadable
	}
	idx := m.Selected
	for _, k := range keys[:len(keys)-1] {
		switch k {
		case "down", "Down":
			idx++
		case "up", "Up":
			idx--
		default:
			return "", ErrMenuUnreadable
		}
	}
	if idx < 0 || idx >= len(m.Options) {
		return "", ErrMenuUnreadable
	}
	target := strings.TrimSpace(m.Options[idx].Target)
	if target == "" {
		return "", ErrMenuUnreadable
	}
	if strings.TrimSpace(wantChoice) != "" && !MenuChoiceMatchesTarget(wantChoice, target) {
		return "", ErrMenuUnreadable
	}
	return target, nil
}

func menuDigitKey(keys []string) (int, bool) {
	if len(keys) != 1 {
		return 0, false
	}
	return semanticKeyDigit(keys[0])
}

// IsMenuDigitKeys reports whether keys is a single digit key ("1"-"9").
func IsMenuDigitKeys(keys []string) bool {
	_, ok := menuDigitKey(keys)
	return ok
}

func stripMenuWhitespace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// digitChoiceMatchesOption checks whether the frontend-clicked option name
// matches the resolved numbered option on a single-digit reply.
//
// Unlike MenuChoiceMatchesTarget (used on the Enter path), it never strips a
// leading "N. " prefix from choice or label so an option whose own label
// starts with a number (e.g. "2. Canary" at row 1) cannot match row 2
// ("Canary"). Whitespace differences are ignored so terminal soft-wrapping
// mid-word (e.g. "long-direct ory/bin/tool" vs "long-directory/bin/tool")
// does not cause false rejections. Scope-qualified choices containing '\t'
// continue to use MenuTargetMatches.
func digitChoiceMatchesOption(choice, label, target string, checkbox, checked bool) bool {
	choice = strings.TrimSpace(choice)
	label = strings.TrimSpace(label)
	target = strings.TrimSpace(target)
	if choice == "" || label == "" || target == "" {
		return false
	}
	if strings.ContainsRune(choice, '\t') {
		return MenuTargetMatches(target, choice)
	}
	wantCompact := stripMenuWhitespace(choice)
	gotCompact := stripMenuWhitespace(label)
	if wantCompact == "" || gotCompact == "" {
		return false
	}
	if wantCompact == gotCompact {
		return true
	}
	// Multi-select checkbox rows: ParseChoiceMenuFor keeps "[ ] " / "[✔] " in
	// MenuOption.Label while askCard.tsx (and PromptOption.Label) use the bare
	// option label without the checkbox prefix. Allow matching a bare choice
	// against a checkbox MenuOption.Label, or a matching checkbox-prefixed
	// choice (from ReplyDialog) against a PromptOption with Checkbox=true.
	choiceHasBox := menuCheckboxRe.MatchString(choice)
	labelHasBox := menuCheckboxRe.MatchString(label)
	if labelHasBox && !choiceHasBox {
		bare := stripMenuWhitespace(menuCheckboxRe.ReplaceAllString(label, ""))
		return bare != "" && wantCompact == bare
	}
	if checkbox && !labelHasBox && choiceHasBox {
		box := "[ ] "
		if checked {
			box = "[✔] "
		}
		if wantCompact == stripMenuWhitespace(box+label) {
			return true
		}
		if checked {
			for _, alt := range []string{"[✓] ", "[x] ", "[X] "} {
				if wantCompact == stripMenuWhitespace(alt+label) {
					return true
				}
			}
		}
	}
	return false
}

// ResolveMenuDigitTarget is the fail-closed pre-key resolver for single-digit
// menu replies ("1"-"9"). For any other key sequence, it returns ("", nil).
//
// When keys is a single digit ("1"-"9"), it refuses (returning ErrMenuUnreadable)
// unless:
//  1. A recognized menu (or visible contiguous scrolled slice at the bottom of
//     the screen with a highlighted row) is parsed from screen.
//  2. The option's printed on-screen number (parsed from the row text, never
//     inferred from slice index + 1) matches digit, with no duplicate option
//     numbers.
//  3. The matched option has a non-empty canonical target.
//  4. When wantChoice is provided by the frontend, its option name matches the
//     resolved option's Label without stripping numeric prefixes (ignoring
//     whitespace differences for soft-wrapped lines, or delegating '\t'-scoped
//     choices to MenuTargetMatches).
func ResolveMenuDigitTarget(agent, screen string, keys []string, wantChoice string) (string, error) {
	digit, ok := menuDigitKey(keys)
	if !ok {
		return "", nil
	}
	m, ok := parseChoiceMenuForDigit(agent, screen)
	if !ok || m == nil || len(m.Options) == 0 {
		return "", ErrMenuUnreadable
	}
	seen := make(map[int]bool, len(m.Options))
	matchedIdx := -1
	for i, opt := range m.Options {
		if opt.Number == 0 {
			continue
		}
		if opt.Number < 1 || opt.Number > 9 || seen[opt.Number] {
			return "", ErrMenuUnreadable
		}
		seen[opt.Number] = true
		if opt.Number == digit {
			matchedIdx = i
		}
	}
	if matchedIdx < 0 {
		return "", ErrMenuUnreadable
	}
	opt := m.Options[matchedIdx]
	target := strings.TrimSpace(opt.Target)
	if target == "" {
		return "", ErrMenuUnreadable
	}
	if strings.TrimSpace(wantChoice) != "" && !digitChoiceMatchesOption(wantChoice, opt.Label, target, false, false) {
		return "", ErrMenuUnreadable
	}
	return target, nil
}

// PressMenuDigitFor is the agent-aware pre-send verification gate for
// single-digit menu replies ("1"-"9"). Right before pressing the digit key, it
// re-reads the live screen, re-resolves the digit option on that screen, and
// refuses unless the resolved target matches wantTarget:
//   - ErrMenuUnreadable when wantTarget is empty, keys is not a single digit,
//     or the live screen cannot be parsed / does not contain that digit option.
//   - ErrMenuChanged when the live screen's digit option resolves to a
//     different target than wantTarget.
func PressMenuDigitFor(
	ctx context.Context,
	agent string,
	keys []string,
	wantTarget string,
	readScreen func(context.Context) (string, error),
	sendDigit func(context.Context) error,
) error {
	if strings.TrimSpace(wantTarget) == "" || !IsMenuDigitKeys(keys) {
		return ErrMenuUnreadable
	}
	live, err := readScreen(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(live) == "" {
		return ErrMenuUnreadable
	}
	liveTarget, err := ResolveMenuDigitTarget(agent, live, keys, "")
	if err != nil || strings.TrimSpace(liveTarget) == "" {
		return ErrMenuUnreadable
	}
	if !MenuTargetMatches(liveTarget, wantTarget) {
		return ErrMenuChanged
	}
	return sendDigit(ctx)
}

// MenuTargetForKeys resolves which menu option target will be confirmed by
// keys on screen. Returns (target, hasMenu, valid):
//   - hasMenu=false when screen does not show a recognized approval/choice menu.
//   - For Esc-only cancellation, returns ("", true, true).
//   - For arrow-navigation + Enter sequences (e.g. ["enter"], ["down","enter"]),
//     computes the target option and returns (target, true, true) when in bounds,
//     or ("", true, false) when invalid/out of bounds.
func MenuTargetForKeys(screen string, keys []string) (target string, hasMenu bool, valid bool) {
	m, ok := ParseChoiceMenu(screen)
	if !ok {
		return "", false, false
	}
	if len(keys) == 0 {
		return "", true, false
	}
	if len(keys) == 1 && (keys[0] == "esc" || keys[0] == "Escape") {
		return "", true, true
	}
	last := keys[len(keys)-1]
	if last != "enter" && last != "Enter" {
		return "", true, false
	}
	idx := m.Selected
	for _, k := range keys[:len(keys)-1] {
		switch k {
		case "down", "Down":
			idx++
		case "up", "Up":
			idx--
		default:
			return "", true, false
		}
	}
	if idx < 0 || idx >= len(m.Options) {
		return "", true, false
	}
	return m.Options[idx].Target, true, true
}

// MenuTargetMatches checks whether liveTarget (from MenuSelectedTarget on a
// freshly re-read screen) matches wantTarget (computed from the user's click).
//
// Exact equality always matches. When wantTarget carries a scope tab
// ("<label>\t<scope>"), exact equality is strictly required so any scope
// escalation (e.g. Once -> Always) is rejected. When wantTarget is a bare
// Devin label (3000.15.14 where cursor started on another row and the benign
// tool hint like "Write(~/proj)" wasn't painted yet), accepts that benign tool
// hint on the same label while still rejecting any scope selector ("←") or
// broad/permanent scope keyword.
func MenuTargetMatches(liveTarget, wantTarget string) bool {
	if wantTarget == "" || liveTarget == "" {
		return false
	}
	if liveTarget == wantTarget {
		return true
	}
	if strings.ContainsRune(wantTarget, '\t') {
		return false
	}
	liveLabel, liveScope, hasScope := strings.Cut(liveTarget, "\t")
	if !hasScope || liveLabel != wantTarget {
		return false
	}
	if strings.Contains(liveScope, "←") || menuBroadScopeRe.MatchString(liveScope) {
		return false
	}
	return true
}

// PressMenuEnter is the SINGLE unified verification gate for pressing Enter on
// any approval or choice menu across all transports (herdr direct reply, tmux,
// corrald, and SSH shell fallback) and all agents (Devin, Claude, Codex, agy).
func PressMenuEnter(
	ctx context.Context,
	wantTarget string,
	moved bool,
	readScreen func(context.Context) (string, error),
	sendEnter func(context.Context) error,
) error {
	return PressMenuEnterFor(ctx, "", wantTarget, moved, readScreen, sendEnter)
}

// pressMenuEnterCore is the single shared Enter execution gate used by both
// PressMenuEnterFor and PressMenuEnterSemantic.
func pressMenuEnterCore(
	ctx context.Context,
	wantTarget string,
	moved bool,
	readSelectedTarget func(context.Context) (string, error),
	sendEnter func(context.Context) error,
) error {
	if strings.TrimSpace(wantTarget) == "" {
		return ErrMenuUnreadable
	}
	if moved && MenuEnterRepaintPause > 0 {
		t := time.NewTimer(MenuEnterRepaintPause)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	sel, err := readSelectedTarget(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(sel) == "" {
		return ErrMenuUnreadable
	}
	if !MenuTargetMatches(sel, wantTarget) {
		return ErrMenuChanged
	}
	return sendEnter(ctx)
}

// PressMenuEnterFor is the agent-aware entry point of the unified menu Enter
// verification gate. Never allows an empty target: returns ErrMenuUnreadable
// when wantTarget is empty or the live screen cannot be parsed, and
// ErrMenuChanged when the highlighted item's name or scope disagrees with
// wantTarget.
func PressMenuEnterFor(
	ctx context.Context,
	agent string,
	wantTarget string,
	moved bool,
	readScreen func(context.Context) (string, error),
	sendEnter func(context.Context) error,
) error {
	return pressMenuEnterCore(
		ctx,
		wantTarget,
		moved,
		func(pctx context.Context) (string, error) {
			live, err := readScreen(pctx)
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(live) == "" {
				return "", ErrMenuUnreadable
			}
			sel, ok := MenuSelectedTargetFor(agent, live)
			if !ok {
				return "", ErrMenuUnreadable
			}
			return sel, nil
		},
		sendEnter,
	)
}

// ResolveSemanticEnterTarget resolves the expected menu target from an already
// parsed PromptSemantic for a key sequence ending in Enter, keeping parity
// with ResolveMenuEnterTarget while remaining immune to footer/status chrome.
func ResolveSemanticEnterTarget(sem *PromptSemantic, keys []string, wantChoice string) (string, error) {
	if sem == nil || len(keys) == 0 {
		return "", ErrMenuUnreadable
	}
	if !menuKeysHaveEnter(keys) {
		return "", nil
	}
	if sem.SelectedIndex < 0 || sem.SelectedIndex >= len(sem.Options) {
		return "", ErrMenuUnreadable
	}
	last := keys[len(keys)-1]
	if last != "enter" && last != "Enter" {
		return "", ErrMenuUnreadable
	}
	idx := sem.SelectedIndex
	for _, k := range keys[:len(keys)-1] {
		switch k {
		case "down", "Down":
			idx++
		case "up", "Up":
			idx--
		default:
			return "", ErrMenuUnreadable
		}
	}
	if idx < 0 || idx >= len(sem.Options) {
		return "", ErrMenuUnreadable
	}
	target := strings.TrimSpace(sem.Options[idx].Target)
	if target == "" {
		return "", ErrMenuUnreadable
	}
	if strings.TrimSpace(wantChoice) != "" && !MenuChoiceMatchesTarget(wantChoice, target) {
		return "", ErrMenuUnreadable
	}
	return target, nil
}

// ResolveSemanticDigitTarget resolves the expected menu target from an already
// parsed PromptSemantic for a single-digit reply ("1"-"9"). It matches the
// option by its printed on-screen number (never slice index + 1), rejects
// missing/duplicate numbers, and when wantChoice is non-empty requires it to
// match the option's Label via digitChoiceMatchesOption (never stripping
// numeric prefixes and ignoring whitespace differences from soft wrapping).
func ResolveSemanticDigitTarget(sem *PromptSemantic, keys []string, wantChoice string) (string, error) {
	digit, ok := menuDigitKey(keys)
	if !ok {
		return "", nil
	}
	if sem == nil || len(sem.Options) == 0 {
		return "", ErrMenuUnreadable
	}
	seen := make(map[int]bool, len(sem.Options))
	matchedIdx := -1
	for i, opt := range sem.Options {
		if opt.IsSubmit || opt.Number == 0 {
			continue
		}
		if opt.Number < 1 || opt.Number > 9 || seen[opt.Number] {
			return "", ErrMenuUnreadable
		}
		seen[opt.Number] = true
		if opt.Number == digit {
			matchedIdx = i
		}
	}
	if matchedIdx < 0 {
		return "", ErrMenuUnreadable
	}
	opt := sem.Options[matchedIdx]
	target := strings.TrimSpace(opt.Target)
	if target == "" {
		return "", ErrMenuUnreadable
	}
	if strings.TrimSpace(wantChoice) != "" && !digitChoiceMatchesOption(wantChoice, opt.Label, target, opt.Checkbox, opt.Checked) {
		return "", ErrMenuUnreadable
	}
	return target, nil
}

// PressMenuEnterSemantic extends PressMenuEnterFor (via pressMenuEnterCore)
// with full prompt instance + semantic content/state verification before
// sending Enter. Because target extraction uses ParseClaudePromptSemantic
// directly, unknown footer lines below the prompt never cause false
// ErrMenuUnreadable refusals.
func PressMenuEnterSemantic(
	ctx context.Context,
	wantContentHash string,
	wantStateHash string,
	wantTarget string,
	moved bool,
	verifyInstance func(context.Context) error,
	readScreen func(context.Context) (string, error),
	sendEnter func(context.Context) error,
) (*PromptSemantic, error) {
	if strings.TrimSpace(wantTarget) == "" || strings.TrimSpace(wantContentHash) == "" || strings.TrimSpace(wantStateHash) == "" {
		return nil, ErrMenuUnreadable
	}
	var lastSem *PromptSemantic
	err := pressMenuEnterCore(
		ctx,
		wantTarget,
		moved,
		func(pctx context.Context) (string, error) {
			if verifyInstance != nil {
				if err := verifyInstance(pctx); err != nil {
					return "", err
				}
			}
			live, err := readScreen(pctx)
			if err != nil {
				return "", err
			}
			sem, ok := ParseClaudePromptSemantic(live)
			if !ok {
				return "", ErrMenuUnreadable
			}
			lastSem = sem
			if sem.ContentHash != wantContentHash {
				return "", ErrPromptChanged
			}
			if sem.StateHash != wantStateHash {
				return "", ErrPromptStateChanged
			}
			sel, ok := sem.SelectedTarget()
			if !ok {
				return "", ErrMenuUnreadable
			}
			return sel, nil
		},
		sendEnter,
	)
	return lastSem, err
}

func toggleIntInSortedSet(set []int, val int) []int {
	out := make([]int, 0, len(set)+1)
	found := false
	for _, x := range set {
		if x == val {
			found = true
			continue
		}
		out = append(out, x)
	}
	if !found {
		out = append(out, val)
		slices.Sort(out)
	}
	return out
}

func semanticKeyDigit(key string) (int, bool) {
	if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
		return int(key[0] - '0'), true
	}
	return 0, false
}

// StepSemanticKey executes one non-Enter navigation, tab-switch, checkbox-toggle,
// or direct-choice key in closed loop:
//  1. Validates the key is in bounds for curSem.
//  2. Invokes sendKey(ctx) (only after the caller verified pre-step instance + state).
//  3. For state-mutating keys (Up/Down, Space, multi-select digit, Tab/Left/Right),
//     polls live screen and instance state until the expected state transition is
//     observed, or fails fast if the instance or prompt content changes.
func StepSemanticKey(
	ctx context.Context,
	curSem *PromptSemantic,
	key string,
	verifyInstance func(context.Context) error,
	readScreen func(context.Context) (string, error),
	sendKey func(context.Context) error,
) (*PromptSemantic, error) {
	if curSem == nil {
		return nil, ErrMenuUnreadable
	}
	normKey := strings.ToLower(strings.TrimSpace(key))
	type stepMode int
	const (
		stepModeTerminal stepMode = iota
		stepModeCursor
		stepModeToggle
		stepModeTab
	)
	mode := stepModeTerminal
	wantIdx := curSem.SelectedIndex
	var wantChecked []int

	curOnOwn := curSem.SelectedIndex >= 0 && curSem.SelectedIndex < len(curSem.Options) &&
		semOwnTypeRe.MatchString(curSem.Options[curSem.SelectedIndex].Label)
	curOnSubmit := curSem.SelectedIndex >= 0 && curSem.SelectedIndex < len(curSem.Options) &&
		curSem.Options[curSem.SelectedIndex].IsSubmit

	switch normKey {
	case "down":
		if curSem.SelectedIndex+1 >= len(curSem.Options) {
			return curSem, ErrMenuUnreadable
		}
		mode = stepModeCursor
		wantIdx = curSem.SelectedIndex + 1
		wantChecked = curSem.CheckedSet
	case "up":
		if curSem.SelectedIndex-1 < 0 {
			return curSem, ErrMenuUnreadable
		}
		mode = stepModeCursor
		wantIdx = curSem.SelectedIndex - 1
		wantChecked = curSem.CheckedSet
	case "space":
		if curSem.SelectedIndex >= 0 && curSem.SelectedIndex < len(curSem.Options) && curSem.Options[curSem.SelectedIndex].Checkbox && !curOnOwn {
			mode = stepModeToggle
			wantChecked = toggleIntInSortedSet(curSem.CheckedSet, curSem.Options[curSem.SelectedIndex].Number)
		}
	case "tab", "shift+tab", "btab", "left", "right":
		// When cursor is on the free-text "Type something else" row or on the
		// multi-select "Next"/"Submit" row in 2.1.340+, Left/Right move the
		// input cursor instead of switching question tabs.
		if (normKey == "left" || normKey == "right") && (curOnOwn || curOnSubmit) {
			break
		}
		if curSem.Kind == PromptKindClaudeAsk || curSem.Kind == PromptKindClaudeReview {
			if len(curSem.Tabs) > 1 || (len(curSem.Tabs) >= 1 && curSem.HasSubmitTab) {
				mode = stepModeTab
			}
		}
	case "esc", "escape":
		mode = stepModeTerminal
	default:
		if d, ok := semanticKeyDigit(normKey); ok && !curOnOwn {
			// Check if this digit corresponds to a checkbox option in multi-select.
			for _, o := range curSem.Options {
				if o.Number == d && o.Checkbox {
					mode = stepModeToggle
					wantChecked = toggleIntInSortedSet(curSem.CheckedSet, d)
					break
				}
			}
		}
	}

	// A key that commits by itself (a direct digit, Esc) is checked against
	// the screen as it is right now, not as the last step left it: nothing
	// after it would catch a prompt or state that changed in between.
	if mode == stepModeTerminal {
		if verifyInstance != nil {
			if err := verifyInstance(ctx); err != nil {
				return curSem, err
			}
		}
		live, err := readScreen(ctx)
		if err != nil {
			return curSem, err
		}
		nowSem, ok := ParseClaudePromptSemantic(live)
		if !ok {
			return curSem, ErrMenuUnreadable
		}
		if nowSem.Kind != curSem.Kind || nowSem.ContentHash != curSem.ContentHash {
			return nowSem, ErrPromptChanged
		}
		if nowSem.StateHash != curSem.StateHash {
			return nowSem, ErrPromptStateChanged
		}
	}
	if err := sendKey(ctx); err != nil {
		return curSem, err
	}
	if mode == stepModeTerminal {
		return curSem, nil
	}

	lastSem := curSem
	schedule := SemanticStepPollSchedule
	if len(schedule) == 0 {
		schedule = []time.Duration{0}
	}
	for _, wait := range schedule {
		if wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return lastSem, ctx.Err()
			case <-t.C:
			}
		}
		if verifyInstance != nil {
			if err := verifyInstance(ctx); err != nil {
				return lastSem, err
			}
		}
		live, err := readScreen(ctx)
		if err != nil {
			return lastSem, err
		}
		nextSem, ok := ParseClaudePromptSemantic(live)
		if !ok {
			// Screen may still be repainting mid-transition; keep polling until schedule expires.
			continue
		}
		lastSem = nextSem
		switch mode {
		case stepModeCursor:
			if nextSem.ContentHash != curSem.ContentHash {
				return nextSem, ErrPromptChanged
			}
			if nextSem.SelectedIndex == wantIdx && slices.Equal(nextSem.CheckedSet, wantChecked) {
				return nextSem, nil
			}
		case stepModeToggle:
			if nextSem.ContentHash != curSem.ContentHash {
				return nextSem, ErrPromptChanged
			}
			if slices.Equal(nextSem.CheckedSet, wantChecked) {
				return nextSem, nil
			}
		case stepModeTab:
			if !SamePromptTabSet(curSem, nextSem) {
				return nextSem, ErrPromptChanged
			}
			if nextSem.Kind != curSem.Kind || nextSem.Question != curSem.Question {
				return nextSem, nil
			}
		}
	}
	return lastSem, ErrStepNotApplied
}
