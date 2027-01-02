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
	"unicode/utf8"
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
	menuSGRRe               = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
	menuBroadScopeRe        = regexp.MustCompile(`(?i)\b(?:always|session|workspace|project|directory|permanent|forever)\b`)
	menuNumberedRowRe       = regexp.MustCompile(`^[\s│┃║|]*(?:[↑↓]\s*)?([❯›>▶→●◉])?(?:\s*[↑↓])?\s*([1-9])[.)]\s+(\S.*?)(?:(?:\s*[│┃║]){1,3}|\s*\|)?\s*$`)
	menuScrolledRowRe       = regexp.MustCompile(`^[\s│┃║|]*(?:[↑↓]\s*(?:[❯›>▶→●◉])?|[❯›>▶→●◉]\s*[↑↓])\s*[1-9][.)]\s+`)
	menuMoreLineRe          = regexp.MustCompile(`^[\s│┃║|]{3,}(\S.*?)(?:(?:\s*[│┃║]){1,3}|\s*\|)?\s*$`)
	menuKeyHintRe           = regexp.MustCompile(`(?i)^[\s│┃║|]*(?:(?:press\s+)?(?:esc|escape|enter|tab(?:/arrow\s+keys)?|arrow\s+keys|ctrl\+\S+|shift\+tab|alt\+\S+|space|\^[a-z]|1-[2-9]|(?:number|digit)s?)\b|(?:[↑↓←→]+(?:/[↑↓←→]+)?))\s+(?:to\s+(?:select|choose|pick|confirm|continue|cancel|close|skip|later|go\s+back|back|quit|exit|dismiss|navigate|switch|add|submit|interrupt|toggle|amend|approve|edit|expand|hide|move|view)\b|(?:select|choose|pick|confirm|continue|cancel|close|skip|later|go\s+back|back|quit|exit|dismiss|navigate|switch|add\s+notes|submit|interrupt|toggle|amend)\b)`)
	menuStrictHintSplitRe   = regexp.MustCompile(`(?i)\s*[,·•|]\s*|\s+or\s+|\s{2,}`)
	menuRightClippedSplitRe = regexp.MustCompile(`\s*[·•|]\s*`)
	menuStrictHintSegRe     = regexp.MustCompile(`(?i)^(?:(?:press\s+)?(?:esc|escape)\s+(?:to\s+)?(?:cancel|close|skip|later|go\s+back|back|dismiss|interrupt|exit|quit)|(?:press\s+)?enter\s+(?:to\s+)?(?:select|confirm|continue|submit(?:\s+(?:all|answer))?|write-in)|(?:press\s+)?(?:1-[2-9]|(?:number|digit)s?)\s+(?:to\s+)?(?:select|choose|pick|confirm|continue)|(?:tab(?:/arrow\s+keys)?|arrow\s+keys|[↑↓←→]+(?:/[↑↓←→]+)?)\s+(?:to\s+)?(?:navigate(?:\s+questions)?|switch(?:\s+questions)?|select|move|amend|add\s+notes|back|next|go\s+back)|space\s+(?:to\s+)?(?:toggle(?:\s+[\w-]+)?|select)|(?:shift\+tab|ctrl\+[a-z](?:\s+[a-z])?|alt\+[a-z]|\^[a-z])\s+(?:to\s+)?(?:approve(?:\s+with\s+this\s+feedback)?|edit(?:/expand(?:\s+command)?|\s+in\s+vim|\s+command)?|expand(?:\s+command)?|review(?:\s+artifacts)?|cycle(?:\s+[\w-]+)?|quit|exit|cancel|interrupt|toggle(?:\s+[\w-]+)?|hide|view(?:\s+all)?|report(?:\s+unwanted\s+prompt)?|manage)|(?:notes:\s*press\s+)?n\s+to\s+add\s+notes|f\s+(?:to\s+)?(?:see\s+)?full\s+diff)$`)
	menuHintOrBlankRe       = regexp.MustCompile(`(?i)^[\s│┃║|╭╮╰╯─━═┌┐└┘╔╗╚╝├┤┣┫╠╣]*$|\b(esc|cancel|confirm|continue|navigate|select|skip|back|quit|dismiss|submit|amend)\b|^\s*(?:auto|plan|accept-edits)\s*·`)
	menuBetweenRuleRe       = regexp.MustCompile(`^[\s│┃║|]*[─━═]{4,}[\s─━═│┃║]*$`)
	menuCursorFootRe        = regexp.MustCompile(`(?i)^[\s│┃║|]*(?:enter\s+to\s+confirm\b|↑/?↓\s+navigate\s*·\s*enter\s+confirm\b)`)
	menuCursorRowRe         = regexp.MustCompile(`^([\s│┃║|]*)([❯>]\s+)?(\S.*?)(?:(?:\s*[│┃║]){1,3}|\s*\|)?\s*$`)
	menuChoiceHeadRe        = regexp.MustCompile(`^[\s│┃║|]*(?:[↑↓]\s*)?(?:[❯›>▶→●◉])?(?:\s*[↑↓])?\s*[1-9][.)]\s+(?:\[[ ✔✓xX]\]\s+)?`)
	menuChoiceHeadNumRe     = regexp.MustCompile(`^[\s│┃║|]*(?:[↑↓]\s*)?(?:[❯›>▶→●◉])?(?:\s*[↑↓])?\s*[1-9][.)]\s+`)
	menuChoiceHeadBaseRe    = regexp.MustCompile(`^[\s│┃║|]*(?:[↑↓]\s*)?(?:[❯›>▶→●◉])?(?:\s*[↑↓])?\s*[1-9][.)]\s(?:\[[ ✔✓xX]\]\s)?`)
	menuChoiceHeadNumBaseRe = regexp.MustCompile(`^[\s│┃║|]*(?:[↑↓]\s*)?(?:[❯›>▶→●◉])?(?:\s*[↑↓])?\s*[1-9][.)]\s`)
	menuNarrowConfirmCueRe  = regexp.MustCompile(`(?i)\benter\s+to\s+confirm\b`)
	menuCheckboxChoiceRe    = regexp.MustCompile(`^[\s│┃║|]*(?:[❯›>])?\s*[1-9][.)]\s+\[[ ✔✓xX]\]\s+\S`)
	menuDescribesRe         = regexp.MustCompile(`(?i)to navigate|to switch|space to toggle|enter to (?:select|submit)`)
	menuOwnAnswerRe         = regexp.MustCompile(`(?i)^(?:(?:\[[ ✔✓xX]\]\s+)?Type something(?:\s+else)?\.?|Chat about this)$`)
	menuCheckboxRe          = regexp.MustCompile(`^\[([ ✔✓xX])\]\s+`)
	menuNumPrefixRe         = regexp.MustCompile(`^[1-9][.)]\s+`)
	menuAnyNumPrefixRe      = regexp.MustCompile(`^[0-9]+[.)]\s+`)
	menuBlinkingMarkRe      = regexp.MustCompile(`^([ \t]*)(?:●|⏺)`)
	menuSpinnerLineRe       = regexp.MustCompile(`^(?:\*|·|✢|✳|✶|✻|✽) (?:[A-Za-z0-9 -]*….*|Waiting for [0-9]+ background (?:task|agent|shell)s?.*)$`)
	menuCodexHintRe         = regexp.MustCompile(`(?i)(?:press\s+)?(?:tab|enter|esc|space|\^c|ctrl\+[a-z]|←/→|↑/↓)\s+(?:to\s+)?(?:add\s+notes|submit(?:\s+(?:all|answer))?|navigate(?:\s+questions)?|interrupt|confirm|continue|cancel|skip|quit|exit|dismiss|go\s+back|back|select)\b`)
	menuCodexActionHintRe   = regexp.MustCompile(`(?i)(?:press\s+)?(?:enter|esc|\^c|ctrl\+[a-z])\s+(?:to\s+)?(?:confirm|submit(?:\s+(?:all|answer))?|select|continue|cancel|skip|quit|exit|dismiss|go\s+back|back|interrupt)\b`)
	menuCodexDanglingSepRe  = regexp.MustCompile(`(?i)^[|·•]|[|·•]$|(?:^|\s)or$`)
	menuCodexCleanRe        = regexp.MustCompile(`(?i)[|·\s]+|\bor\b`)
	menuASCIIWordRe         = regexp.MustCompile(`(?i)^\s+([a-z]+)\b`)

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
	menuSubmitRowRe    = regexp.MustCompile(`^(?:[\s│┃║]*([❯›>])\s+|[\s│┃║]+)(Submit(?:\s+All)?|Next)(?:\s*[│┃║]){0,3}\s*$`)
	menuAskFooterCueRe = regexp.MustCompile(`(?i)\bto\s+navigate\b|\bto\s+switch\b|\bspace\s+(?:to\s+)?toggle\b|\benter\s+(?:to\s+)?(?:select|submit(?:\s+all)?)\b|\bsubmit\s+all\b|\bnotes:\s*press\s+n\b`)
	menuFooterHintRe   = regexp.MustCompile(`(?i)^(?:(?:esc|enter|tab|space|shift\+tab|ctrl\+\w+|alt\+\w+|[↑↓←→]+(?:/[↑↓←→]+)?)(?:/[\w↑↓←→]+)?(?:\s+(?:keys|[a-z]|\w+\+\w+))?|n)\s+to\s+(?:cancel|close|skip|later|go\s+back|back|dismiss|interrupt|exit|quit|select|confirm|continue|submit(?:\s+(?:all|answer))?|choose|pick|navigate(?:\s+questions)?|switch(?:\s+questions)?|move|amend|add\s+notes|toggle(?:\s+[\w-]+)?|cycle(?:\s+[\w-]+)?|approve(?:\s+with\s+this\s+feedback)?|edit(?:\s+in\s+vim)?|expand|hide|view(?:\s+all)?|report(?:\s+unwanted\s+prompt)?|manage)$`)
	menuFooterEscEntRe = regexp.MustCompile(`(?i)^(?:esc|enter)\s`)
)

// MenuOption represents a single selectable option parsed from a terminal
// approval or choice menu (Devin, Claude Code, Codex, Antigravity).
type MenuOption struct {
	Target       string // canonical target verified before Enter/digit (label + scope when present)
	Label        string // normalized option text without number prefix or Devin scope
	WrappedLabel string // option text preserving terminal line breaks ('\n') and in-line spacing
	Selected     bool
	Number       int  // on-screen option number (1-9) parsed from the menu row; 0 if unnumbered
	Checkbox     bool // true only when this row is an interactive multi-select checkbox row
	Checked      bool // true when Checkbox is true and the box is checked
	IsSubmit     bool // true for unnumbered multi-select Submit/Next row
	Truncated    bool // true when the option text was cut off by a short terminal pane
}

// ParsedMenu holds the parsed options and cursor index of an on-screen menu.
type ParsedMenu struct {
	Kind          string // "devin" | "numbered" | "cursor" | "opencode_horizontal"
	Options       []MenuOption
	Selected      int
	MenuTop       int    // starting line index of the menu block (-1 for non-line menus)
	Subject       string // normalized multi-line prompt subject above the menu (or Devin approval body)
	agyRawSubject string // unstripped agy subject lines preserving blank lines and indentation
	Footer        string // raw key-hint footer text when captured (e.g. OpenCode question steps)
	Scrolled      bool   // true when options are a scrolled/partial slice or have a numbering gap
	OwnNumber     int    // 1-based number of the free-text "Type something" row when identified from screen
	OwnDraft      string // rejoined draft text already typed into OwnNumber (empty for placeholder)
}

var menuRightClippedCanonSegs = []string{
	"tab amend",
	"ctrl+g edit/expand",
	"ctrl+g edit/expand command",
	"ctrl+g edit",
	"ctrl+g expand",
	"ctrl+r review",
	"ctrl+r review artifacts",
	"enter confirm",
	"enter to confirm",
	"enter select",
	"enter to select",
	"enter submit",
	"enter submit all",
	"enter to submit",
	"enter write-in",
	"esc cancel",
	"esc to cancel",
	"esc skip",
	"esc to skip",
	"esc later",
	"esc to later",
	"esc back",
	"esc to go back",
	"esc dismiss",
	"space toggle",
	"space to toggle",
	"←/→ switch",
	"←/→ navigate",
	"← back",
	"→ next",
}

// isRightClippedMenuKeyHintLine reports whether t is a multi-segment key-hint
// footer clipped on the right by narrow-screen lipgloss.MaxWidth truncation.
// Every leading segment before the last explicit separator (·, •, |) must
// strictly match menuStrictHintSegRe, and the trailing segment must either be
// empty (clipped directly on a separator) or be a non-empty prefix of a known
// canonical key-hint segment.
func isRightClippedMenuKeyHintLine(t string) bool {
	if t == "" || strings.Contains(t, "❯") || strings.Contains(t, "›") {
		return false
	}
	segs := menuRightClippedSplitRe.Split(t, -1)
	if len(segs) < 2 {
		return false
	}
	// A 2-segment line shorter than 32 runes (e.g. "Enter to select · esc to")
	// is a partial mid-frame render, not a >=36-col lipgloss.MaxWidth right clip.
	if len(segs) == 2 && len([]rune(t)) < 32 {
		return false
	}
	for i := 0; i < len(segs)-1; i++ {
		s := strings.TrimSpace(segs[i])
		if s == "" || !menuStrictHintSegRe.MatchString(s) {
			return false
		}
	}
	rawLast := strings.TrimSpace(segs[len(segs)-1])
	if rawLast == "" {
		return true
	}
	last := strings.TrimSpace(strings.TrimRight(rawLast, ".…"))
	if last == "" {
		return false
	}
	lowLast := strings.ToLower(strings.Join(strings.Fields(last), " "))
	for _, canon := range menuRightClippedCanonSegs {
		if strings.HasPrefix(canon, lowLast) {
			return true
		}
	}
	return false
}

// isStrictMenuKeyHintLine reports whether line is a complete key-hint footer
// composed exclusively of valid key-action hint segments (rejecting prose like
// "1-3 files copied" or "Enter your name" and dangling separators).
func isStrictMenuKeyHintLine(line string) bool {
	t := strings.TrimSpace(stripBoxBorders(line))
	if t == "" || strings.Contains(t, "❯") || strings.Contains(t, "›") {
		return false
	}
	if strings.HasPrefix(t, "·") || strings.HasPrefix(t, "•") || strings.HasPrefix(t, "|") || strings.HasPrefix(t, ",") {
		return false
	}
	if strings.HasSuffix(t, "·") || strings.HasSuffix(t, "•") || strings.HasSuffix(t, "|") {
		return isRightClippedMenuKeyHintLine(t)
	}
	if strings.HasSuffix(t, ",") || menuCodexDanglingSepRe.MatchString(t) {
		return false
	}
	if IsAskKeyHintLine(t) || isCompleteMenuFooter(t) || IsAgyEscDisabledFooter(t) {
		return true
	}
	parts := menuStrictHintSplitRe.Split(t, -1)
	if len(parts) > 0 {
		allMatch := true
		count := 0
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" || !menuStrictHintSegRe.MatchString(p) {
				allMatch = false
				break
			}
			count++
		}
		if allMatch && count > 0 {
			return true
		}
	}
	return isRightClippedMenuKeyHintLine(t)
}

// cleanMenuScreen strips NUL, CR, and ANSI SGR escape sequences.
func cleanMenuScreen(screen string) string {
	s := strings.NewReplacer("\x00", "", "\r", "").Replace(screen)
	return menuSGRRe.ReplaceAllString(s, "")
}

func normMenuText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// normCodexMenuText collapses runs of whitespace outside backtick spans (e.g.
// column-padding spaces between a plan option label and its description) while
// preserving exact spacing inside backtick spans (closed or truncated) so
// command prefixes like `printf '%s' 'a  b'` keep their literal spaces.
func normCodexMenuText(s string) string {
	s = strings.TrimSpace(s)
	if !strings.ContainsRune(s, '`') {
		return normMenuText(s)
	}
	var out strings.Builder
	out.Grow(len(s))
	inBacktick := false
	inSpace := false
	for _, r := range s {
		if r == '`' {
			if inSpace && out.Len() > 0 {
				out.WriteByte(' ')
				inSpace = false
			}
			inBacktick = !inBacktick
			out.WriteRune(r)
			continue
		}
		if inBacktick {
			out.WriteRune(r)
			continue
		}
		if unicode.IsSpace(r) {
			inSpace = true
			continue
		}
		if inSpace && out.Len() > 0 {
			out.WriteByte(' ')
		}
		inSpace = false
		out.WriteRune(r)
	}
	return out.String()
}

func isPathTokenByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
		b == '_' || b == '-' || b == '.' || b == '/'
}

func isCommonFollowWord(w string) bool {
	switch strings.ToLower(w) {
	case "in", "for", "from", "with", "and", "or", "to", "on", "at", "by", "of", "the", "this", "that", "permanently":
		return true
	}
	return false
}

// isSoftWrappedPathJoin reports whether a column-0 continuation line (next) is
// a terminal mid-path or mid-hyphen soft wrap of prev (e.g. "/work/long-direct"
// + "ory/bin/tool", ".../web/" + "handlers/...", or "extra-nested-" +
// "directory-level/..."), as opposed to a word-boundary wrap.
func isSoftWrappedPathJoin(prev, next string) bool {
	if prev == "" || next == "" {
		return false
	}
	if len(prev) >= 2 && prev[len(prev)-1] == '-' {
		c := prev[len(prev)-2]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			return isPathTokenByte(next[0])
		}
	}
	if prev[len(prev)-1] == '/' {
		return isPathTokenByte(next[0])
	}
	lastTok := prev
	if sp := strings.LastIndexAny(prev, " \t"); sp >= 0 {
		lastTok = prev[sp+1:]
	}
	if strings.ContainsRune(lastTok, '/') && isPathTokenByte(prev[len(prev)-1]) && isPathTokenByte(next[0]) {
		firstNext := next
		if sp := strings.IndexAny(next, " \t"); sp >= 0 {
			firstNext = next[:sp]
		}
		if strings.ContainsAny(firstNext, "/._-") || !isCommonFollowWord(firstNext) {
			return true
		}
	}
	return false
}

func isCJKOrFullWidth(r rune) bool {
	return (r >= 0x3001 && r <= 0x303F) ||
		(r >= 0x3040 && r <= 0x30FF) ||
		(r >= 0x31F0 && r <= 0x31FF) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE30 && r <= 0xFE4F) ||
		(r >= 0xFF01 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) ||
		(r >= 0x20000 && r <= 0x3FFFF)
}

func isFullWidthPunct(r rune) bool {
	return (r >= 0x3001 && r <= 0x303F) ||
		(r >= 0xFE30 && r <= 0xFE4F) ||
		(r >= 0xFF01 && r <= 0xFF0F) ||
		(r >= 0xFF1A && r <= 0xFF20) ||
		(r >= 0xFF3B && r <= 0xFF40) ||
		(r >= 0xFF5B && r <= 0xFF60)
}

func isOpeningFullWidthPunct(r rune) bool {
	switch r {
	case '〈', '《', '「', '『', '【', '〔', '〖', '〘', '〚',
		'（', '［', '｛', '“', '‘':
		return true
	}
	return false
}

func isClosingFullWidthPunct(r rune) bool {
	switch r {
	case '、', '。', '〉', '》', '」', '』', '】', '〕', '〗', '〙', '〛',
		'，', '．', '：', '；', '！', '？', '）', '］', '｝':
		return true
	}
	return false
}

func isEmojiPictographic(r rune) bool {
	if (r >= 0x1F1E6 && r <= 0x1F1FF) || (r >= 0x1F3FB && r <= 0x1F3FF) {
		return false
	}
	switch {
	case r == 0x00A9 || r == 0x00AE || r == 0x203C || r == 0x2049 ||
		r == 0x2122 || r == 0x2139 || r == 0x2328 || r == 0x23CF ||
		r == 0x24C2 || r == 0x25B6 || r == 0x25C0 || r == 0x2B50 ||
		r == 0x2B55 || r == 0x3030 || r == 0x303D || r == 0x3297 || r == 0x3299:
		return true
	case (r >= 0x2194 && r <= 0x2199) || (r >= 0x21A9 && r <= 0x21AA) ||
		(r >= 0x231A && r <= 0x231B) || (r >= 0x23E9 && r <= 0x23F3) ||
		(r >= 0x23F8 && r <= 0x23FA) || (r >= 0x25AA && r <= 0x25AB) ||
		(r >= 0x25FB && r <= 0x25FE) || (r >= 0x2600 && r <= 0x27BF) ||
		(r >= 0x2934 && r <= 0x2935) || (r >= 0x2B05 && r <= 0x2B07) ||
		(r >= 0x2B1B && r <= 0x2B1C) || (r >= 0x1F000 && r <= 0x1FAFF):
		return true
	}
	return false
}

func isEmojiSkinTone(r rune) bool {
	return r >= 0x1F3FB && r <= 0x1F3FF
}

// MenuDisplayWidth returns the terminal column width of s using grapheme-level
// emoji-cluster widths (ZWJ sequences, VS16, and skin-tone modifiers take 2
// columns as rendered by tmux 3.5a and mirrored by web/src/terminal/menu.ts
// textCols).
func MenuDisplayWidth(s string) int {
	runes := []rune(s)
	w := 0
	for i := 0; i < len(runes); {
		r := runes[i]
		if isEmojiPictographic(r) {
			hasMod := false
			baseW := wrapRuneWidth(r)
			j := i + 1
			for j < len(runes) {
				for j < len(runes) && (runes[j] == 0xFE0F || isEmojiSkinTone(runes[j]) || (wrapRuneWidth(runes[j]) == 0 && runes[j] != 0x200D)) {
					if runes[j] == 0xFE0F || isEmojiSkinTone(runes[j]) {
						hasMod = true
					}
					j++
				}
				if j+1 < len(runes) && runes[j] == 0x200D && isEmojiPictographic(runes[j+1]) {
					hasMod = true
					j += 2
					continue
				}
				break
			}
			if hasMod || baseW == 2 {
				w += 2
			} else {
				w += baseW
			}
			i = j
			continue
		}
		w += wrapRuneWidth(r)
		i++
	}
	return w
}

// nextCJKUnitCols returns the display width of the first indivisible unit at
// the start of continuation text b (a single CJK char, an opening bracket plus
// its attached character/closing punctuation, a CJK char plus attached closing
// punctuation, or a leading non-CJK word after full-width punctuation).
func nextCJKUnitCols(b string) int {
	if b == "" {
		return 0
	}
	runes := []rune(b)
	first := runes[0]
	if isOpeningFullWidthPunct(first) {
		end := 1
		if end < len(runes) {
			end++
		}
		for end < len(runes) && isClosingFullWidthPunct(runes[end]) {
			end++
		}
		return MenuDisplayWidth(string(runes[:end]))
	}
	if isCJKOrFullWidth(first) {
		end := 1
		for end < len(runes) && isClosingFullWidthPunct(runes[end]) {
			end++
		}
		return MenuDisplayWidth(string(runes[:end]))
	}
	// Non-CJK continuation (e.g. ASCII token after full-width punctuation):
	// measure up to the first whitespace.
	end := 0
	for end < len(runes) && !unicode.IsSpace(runes[end]) && !isCJKOrFullWidth(runes[end]) {
		end++
	}
	if end == 0 {
		end = 1
	}
	return MenuDisplayWidth(string(runes[:end]))
}

// isCJKWrapJoin reports whether joining a wrapped continuation b onto a should
// omit the space because the wrap fell between two CJK/full-width characters
// or adjacent to full-width punctuation AND the wrap was forced (the previous
// line had no room left for the next indivisible unit within maxLineCols).
// If the line broke early (leaving room for another wide character), the space
// is preserved so real spaces between CJK tokens are not lost.
func isCJKWrapJoin(a, b string, prevRawCols, maxLineCols int) bool {
	if a == "" || b == "" || maxLineCols <= 0 || prevRawCols <= 0 {
		return false
	}
	last, _ := utf8.DecodeLastRuneInString(a)
	first, _ := utf8.DecodeRuneInString(b)
	if !((isCJKOrFullWidth(last) && isCJKOrFullWidth(first)) ||
		isFullWidthPunct(last) ||
		isClosingFullWidthPunct(first)) {
		return false
	}
	unit := nextCJKUnitCols(b)
	if unit < 2 && isCJKOrFullWidth(first) {
		unit = 2
	}
	return prevRawCols+unit > maxLineCols
}

func isCodexPathContStart(next string) bool {
	if next == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(next)
	if r == '.' {
		return !strings.HasPrefix(next, "./") && !strings.HasPrefix(next, "../")
	}
	if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
		return true
	}
	return r >= 0x80 && !unicode.IsSpace(r)
}

func isCodexScrollArrow(l string) bool {
	t := strings.TrimSpace(l)
	return t == "↓" || t == "↑"
}

func menuJoinWrapped(a, b string) string {
	return menuJoinWrappedCodex(a, "", b, 0, 0)
}

// menuJoinWrappedCodex rejoins a Codex wrapped continuation line b onto acc.
// prevPart and prevRawCols are the previous line's trimmed text and raw display
// column width; maxLineCols is the widest line on screen.
func menuJoinWrappedCodex(acc, prevPart, b string, prevRawCols, maxLineCols int) string {
	if isCJKWrapJoin(acc, b, prevRawCols, maxLineCols) {
		return acc + b
	}
	if len(acc) >= 2 && acc[len(acc)-1] == '-' {
		c := acc[len(acc)-2]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			return acc + b
		}
	}
	if strings.Count(acc, "`")%2 == 1 && b != "" {
		if b[0] == '`' {
			return acc + b
		}
		if strings.HasSuffix(acc, "/") {
			if strings.HasSuffix(acc, ":/") && b[0] == '/' {
				return acc + b
			}
			if isCodexPathContStart(b) {
				return acc + b
			}
		}
		if prevPart != "" && !strings.ContainsAny(prevPart, " \t") && maxLineCols >= 20 && prevRawCols >= maxLineCols-1 {
			first, _ := utf8.DecodeRuneInString(b)
			if first != '|' && first != '&' && first != '>' && first != '<' && first != ';' {
				return acc + b
			}
		}
	}
	return acc + " " + b
}

var (
	codexShortcutEndRe   = regexp.MustCompile(`(?i)\([a-z]+\)$`)
	codexYesProceedEndRe = regexp.MustCompile(`(?i)\(y\)$`)
	codexDontAskStartRe  = regexp.MustCompile(`(?i)^yes,?\s+and\s+don['’]t\s+ask\s+again\b`)
	codexNoTellStartRe   = regexp.MustCompile(`(?i)^no,?\s+and\s+tell\s+codex\b`)
	codexEscEndRe        = regexp.MustCompile(`(?i)\(esc\)$`)
	codexElideLineRe     = regexp.MustCompile(`(?i)^\s*\[…\s+\d+\s+lines?\]\s+\^a\s+view\s+all\s*$`)
)

func codexOptionTruncated(label string, hasOpt1Shortcut bool) bool {
	if strings.Count(label, "`")%2 == 1 {
		return true
	}
	if hasOpt1Shortcut {
		if codexDontAskStartRe.MatchString(label) && !codexShortcutEndRe.MatchString(label) {
			return true
		}
		if codexNoTellStartRe.MatchString(label) && !codexEscEndRe.MatchString(label) {
			return true
		}
	}
	return false
}

// matchWrapSegmentsInCmd checks whether cmd starts with segs (anchored at index
// 0 so later substrings or shell comments cannot hijack a "commands that start
// with …" prefix rule), where each segment's in-line characters and spacing
// match literally and each wrap boundary between segs[i] and segs[i+1] matches
// ONLY "" or a single ASCII space " " in cmd (never tabs, newlines, or multiple
// spaces). Returns the joined prefix on match, else "".
func matchWrapSegmentsInCmd(segs []string, cmd string) string {
	if len(segs) < 2 || cmd == "" {
		return ""
	}
	for _, seg := range segs {
		if seg == "" {
			return ""
		}
	}
	first := segs[0]
	if !strings.HasPrefix(cmd, first) {
		return ""
	}
	pos := len(first)
	for k := 1; k < len(segs); k++ {
		next := segs[k]
		switch {
		case strings.HasPrefix(cmd[pos:], next):
			pos += len(next)
		case pos < len(cmd) && cmd[pos] == ' ' && strings.HasPrefix(cmd[pos+1:], next):
			pos += 1 + len(next)
		default:
			return ""
		}
	}
	cand := cmd[:pos]
	if strings.ContainsAny(cand, "\r\n\t") {
		return ""
	}
	return cand
}

// RefineCodexLabelWithCmd refines ONLY the display text of a Codex approval
// option label using the rollout log's cmd. The screen's in-line spacing is
// authoritative: wrappedLabel carries '\n' at terminal wrap points, and cmd may
// ONLY decide whether each wrap point inside the backtick span becomes "" or a
// single " ". If there are no wrap points inside the backtick span, or if any
// in-line spacing differs (or cmd contains tabs/newlines at a wrap point),
// label is returned unchanged. For a truncated label ending in "…" with an
// unclosed backtick span, only the visible prefix is refined and "…" is kept.
func RefineCodexLabelWithCmd(wrappedLabel, label, cmd string) string {
	if wrappedLabel == "" || label == "" || cmd == "" {
		return label
	}
	wOpen := strings.IndexByte(wrappedLabel, '`')
	lOpen := strings.IndexByte(label, '`')
	if wOpen < 0 || lOpen < 0 {
		return label
	}
	wAfter := wrappedLabel[wOpen+1:]
	lAfter := label[lOpen+1:]
	var wSpan, lSuffix string
	if wClose := strings.IndexByte(wAfter, '`'); wClose >= 0 {
		lClose := strings.IndexByte(lAfter, '`')
		if lClose < 0 {
			return label
		}
		wSpan = wAfter[:wClose]
		lSuffix = lAfter[lClose:]
	} else if strings.HasSuffix(wAfter, "…") && strings.HasSuffix(lAfter, "…") {
		wSpan = strings.TrimSuffix(wAfter, "…")
		lSuffix = "…"
	} else {
		return label
	}
	if !strings.ContainsRune(wSpan, '\n') {
		// No wrap points inside the backtick span: screen's in-line text is authoritative.
		return label
	}
	rawSegs := strings.Split(wSpan, "\n")
	segs := make([]string, 0, len(rawSegs))
	for _, s := range rawSegs {
		if s == "" {
			return label
		}
		segs = append(segs, s)
	}
	refined := matchWrapSegmentsInCmd(segs, cmd)
	if refined == "" {
		return label
	}
	return label[:lOpen+1] + refined + lSuffix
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

// isValidCodexFooter reports whether tail is a complete Codex key-hint footer
// (no dangling separators like "|", "·", "or", or "tab to add notes |" and
// contains at least one confirm/submit/select/continue/cancel action hint).
func isValidCodexFooter(tail string) bool {
	t := strings.TrimSpace(tail)
	if t == "" {
		return false
	}
	if menuCodexDanglingSepRe.MatchString(t) {
		return false
	}
	if stripCodexHints(t) != "" {
		return false
	}
	return menuCodexActionHintRe.MatchString(t)
}

// codexMenuLines mirrors web/src/terminal/menu.ts's codexLinesWithFooter.
// hasFooter reports whether a complete, valid Codex key-hint footer was stripped.
// hasScrollBelow reports whether a standalone "↓" / "↑" scroll indicator line
// appeared beneath the visible options.
func codexMenuLines(lines []string) (out []string, hasFooter bool, hasScrollBelow bool, ok bool) {
	last := -1
	scanLimit := maxMenuContLines + 6
	for i := len(lines) - 1; i >= 0 && len(lines)-i <= scanLimit; i-- {
		if menuNumberedRowRe.MatchString(lines[i]) {
			last = i
			break
		}
	}
	if last < 0 {
		return lines, false, false, true
	}
	end := last + 1
	for end < len(lines) && menuGoesOnMode(lines, end, false, true) {
		end++
	}
	var tailParts []string
	for _, l := range lines[end:] {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if isCodexScrollArrow(t) {
			hasScrollBelow = true
			continue
		}
		tailParts = append(tailParts, t)
	}
	tail := strings.Join(tailParts, " ")
	if stripCodexHints(tail) != "" {
		return nil, false, false, false
	}
	return lines[:end], isValidCodexFooter(tail), hasScrollBelow, true
}

func devinApprovalSubject(ap *DevinApproval) string {
	if ap == nil {
		return ""
	}
	var parts []string
	if k := strings.TrimSpace(ap.Kind); k != "" {
		parts = append(parts, k)
	}
	if title := strings.TrimSpace(ap.Title); title != "" {
		parts = append(parts, title)
	}
	if len(ap.Lines) > 0 {
		for _, l := range ap.Lines {
			if t := strings.TrimSpace(l); t != "" {
				parts = append(parts, t)
			}
		}
	} else if body := strings.TrimSpace(ap.Body); body != "" {
		for _, l := range strings.Split(body, "\n") {
			if t := strings.TrimSpace(l); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n")
}

var (
	menuCodexPlanHeaderRe = regexp.MustCompile(`(?i)^implement\s+this\s+plan\?$`)
	menuPromptHeaderRe    = regexp.MustCompile(`(?i)^(?:` +
		`(?:allow\s+)?(?:running\s+|run\s+|execute\s+)?this\s+command\??$` +
		`|run\s+command\??$` +
		`|would\s+you\s+like\s+to\s+(?:run|make|apply|execute|allow|delete|edit|create|modify|write|read|fetch|search)\b` +
		`|(?:△\s*)?permission\s+required\b` +
		`|do\s+you\s+trust\b` +
		`|accessing\s+workspace:?$` +
		`|folder\s+access:?$` +
		`|update\s+available\b` +
		`|ready\s+to\s+code\?$` +
		`|exit\s+plan\s+mode\?$` +
		`|review\s+your\s+answers$` +
		`|bash\s+command$` +
		`|(?:edit|write|create|read|delete|update|patch|overwrite)\s+file\b` +
		`|web(?:fetch|search)\b` +
		`|mcp\s+tool\b` +
		`|tool\s+call\b` +
		`|command\s+approval\b` +
		`|allow\s+\S+.*\?$` +
		`)`)

	// codexKnownHeaderRe anchors Codex prompt subjects strictly on Codex's own
	// known headers (never on generic phrases like "write file" inside a command
	// body). Kept in parity with web/src/terminal/menu.ts.
	codexKnownHeaderRe = regexp.MustCompile(`(?i)^(?:` +
		`would\s+you\s+like\s+to\s+(?:run\s+the\s+following\s+command|make\s+the\s+following\s+edits|proceed|allow\s+.+|grant\s+.+|apply\s+.+)\?$` +
		`|questions?\s+\d+/\d+(?:\s+\(\d+\s+unanswered\))?$` +
		`|folder\s+access:?$` +
		`|trust\s+this\s+folder\?(?:\s|$)` +
		`|(?:[✨⚡⬆]\s*)?update\s+available\b` +
		`|(?:[✨⚡⬆]\s*)?(?:codex\s+just\s+got\s+an\s+upgrade|model\s+migration|new\s+model\s+available|introducing\s+\S.*\bmodel\b)` +
		`|(?:please\s+(?:sign|log)\s+in(?:\s+again)?|sign\s+in\s+(?:to\s+(?:continue|codex)|with\s+(?:chatgpt|openai|api\s+key|device\s+code|browser)|required|expired)|log\s+in\s+(?:to\s+(?:continue|codex)|again|required)|(?:select|choose)\s+(?:a\s+)?login\s+method)\b` +
		`)`)
	codexBodyFieldRe = regexp.MustCompile(`^(?:\$ |(?:Environment|Reason|Permission rule|Description|Destination):|diff --git |\*\*\* Begin Patch|--- |(?:\+\+\+ ))`)
)

func isMenuTurnBoundary(l string) bool {
	if strings.HasPrefix(l, "● ") || strings.HasPrefix(l, "⏺ ") || strings.HasPrefix(l, "⎿ ") {
		return true
	}
	if strings.HasPrefix(l, "❯ ") || strings.HasPrefix(l, "› ") {
		return !menuNumberedRowRe.MatchString(l)
	}
	return false
}

func isCodexTurnBoundary(l string) bool {
	if strings.HasPrefix(l, "• ") || strings.HasPrefix(l, "■ ") {
		return true
	}
	return isMenuTurnBoundary(l)
}

// menuPromptSubjectSlice isolates the prompt box / header / command block
// directly above the menu options (lines[:top]), excluding older terminal
// scrollback above the prompt's border, rule, turn boundary, or top header so
// pane widening that reveals earlier output in a fixed-line capture does not
// look like a changed prompt.
func menuPromptSubjectSlice(lines []string, top int) []string {
	return menuPromptSubjectSliceFor(lines, top, false)
}

var (
	codexQuestionHeaderLineRe = regexp.MustCompile(`(?i)^questions?\s+(\d+)\/(\d+)(?:\s+\(\d+\s+unanswered\))?\s*$`)
	codexApprovalHeaderRe     = regexp.MustCompile(`(?i)^would\s+you\s+like\s+to\s+(?:run\s+the\s+following\s+command|make\s+the\s+following\s+edits|proceed|allow\s+.+|grant\s+.+|apply\s+.+)\?$`)
)

// codexLineAttachedToTurnBullet reports whether lines[idx] sits directly inside
// a contiguous non-blank paragraph headed by a Codex turn boundary (e.g.
// "• Summary:\n  Questions 1/2").
func codexLineAttachedToTurnBullet(lines []string, idx int) bool {
	for k := idx - 1; k >= 0; k-- {
		lk := lines[k]
		if strings.TrimSpace(lk) == "" {
			return false
		}
		if !boundsIsIndented(lk) && IsSolidRuleLine(lk) {
			return false
		}
		if isCodexMenuFooterLine(lk) || decorCursorMenuRowRe.MatchString(lk) {
			return false
		}
		if isCodexTurnBoundary(lk) {
			return true
		}
	}
	return false
}

// codexHasTurnBulletAbove reports whether lines[idx] sits inside an indented
// section under a Codex turn boundary (even across a blank line, e.g.
// "• Summary:\n\n  Questions 1/2").
func codexHasTurnBulletAbove(lines []string, idx int) bool {
	lim := max(0, idx-20)
	for k := idx - 1; k >= lim; k-- {
		lk := lines[k]
		if strings.TrimSpace(lk) == "" {
			continue
		}
		if !boundsIsIndented(lk) && IsSolidRuleLine(lk) {
			return false
		}
		if isCodexMenuFooterLine(lk) || decorCursorMenuRowRe.MatchString(lk) {
			return false
		}
		if isCodexTurnBoundary(lk) {
			return true
		}
		if !boundsIsIndented(lk) {
			return false
		}
	}
	return false
}

func codexHasBodyAndApprovalAbove(lines []string, beforeIdx int) bool {
	lim := max(0, beforeIdx-40)
	sawBody := false
	for j := beforeIdx - 1; j >= lim; j-- {
		lj := lines[j]
		if !boundsIsIndented(lj) && IsSolidRuleLine(lj) {
			break
		}
		if isCodexTurnBoundary(lj) || isCodexMenuFooterLine(lj) || strings.HasPrefix(lj, "› ") || strings.HasPrefix(lj, "❯ ") {
			break
		}
		clean := strings.TrimSpace(stripBoxBorders(lj))
		if clean == "" {
			continue
		}
		if codexBodyFieldRe.MatchString(clean) {
			sawBody = true
			continue
		}
		if sawBody {
			if codexApprovalHeaderRe.MatchString(clean) {
				return true
			}
			if j+1 < beforeIdx {
				nextClean := strings.TrimSpace(stripBoxBorders(lines[j+1]))
				if nextClean != "" && codexApprovalHeaderRe.MatchString(clean+" "+nextClean) {
					return true
				}
			}
		}
	}
	return false
}

func menuPromptSubjectSliceFor(lines []string, top int, codex bool) []string {
	if top <= 0 || len(lines) == 0 {
		return nil
	}
	if top > len(lines) {
		top = len(lines)
	}
	if codex {
		for top > 0 && (strings.TrimSpace(lines[top-1]) == "" || isCodexScrollArrow(lines[top-1])) {
			if isCodexScrollArrow(lines[top-1]) {
				top--
				continue
			}
			break
		}
		// Anchor Codex subjects strictly on Codex's known headers, scanning up to
		// the turn boundary and picking the TOP-MOST known header so text inside
		// a command body can never be mistaken for the prompt header.
		turnBound := 0
		topHeader := -1
		topHeaderIsQuestion := false
		topHeaderQIdx := 0
		topHeaderQTotal := 0
		sawBodyAboveTopHeader := false
		sawBlankSinceTopHeader := false
		for i := top - 1; i >= 0; i-- {
			l := lines[i]
			trimmed := strings.TrimSpace(l)
			indented := strings.HasPrefix(l, "  ") || strings.HasPrefix(l, "\t")
			if !indented && IsSolidRuleLine(l) {
				turnBound = i + 1
				break
			}
			if isCodexTurnBoundary(l) {
				turnBound = i + 1
				break
			}
			// Once a Codex dialog header has been found, never cross an earlier
			// dialog's key-hint footer or a column-0 user prompt into chat history
			// or a previous answered dialog. An indented cursor-menu-like line
			// (e.g. "  › 1. Example" inside a heredoc) is skipped only when a
			// Codex command body + approval header appears above it.
			if topHeader >= 0 {
				if isCodexMenuFooterLine(l) || strings.HasPrefix(l, "› ") || strings.HasPrefix(l, "❯ ") {
					turnBound = i + 1
					break
				}
				if decorCursorMenuRowRe.MatchString(l) && !codexHasBodyAndApprovalAbove(lines, i) {
					turnBound = i + 1
					break
				}
			}
			if trimmed == "" {
				if topHeader >= 0 {
					sawBlankSinceTopHeader = true
				}
				continue
			}
			if IsDecorativeLine(l) || IsBoxLine(l) || menuSpinnerLineRe.MatchString(trimmed) {
				continue
			}
			clean := strings.TrimSpace(stripBoxBorders(l))
			if menuCodexPlanHeaderRe.MatchString(clean) {
				// Codex plan cards render the proposed plan body ABOVE
				// "Implement this plan?" — keep the full prefix so any change to
				// the plan body is detected before confirming.
				return lines[:top]
			}
			if topHeader >= 0 && codexBodyFieldRe.MatchString(clean) {
				sawBodyAboveTopHeader = true
			}
			matchedHeader := false
			isQ := false
			qIdx, qTotal := 0, 0
			if codexKnownHeaderRe.MatchString(clean) {
				matchedHeader = true
				if qm := codexQuestionHeaderLineRe.FindStringSubmatch(clean); qm != nil {
					isQ = true
					qIdx, _ = strconv.Atoi(qm[1])
					qTotal, _ = strconv.Atoi(qm[2])
				}
			} else if i+1 < top {
				nextClean := strings.TrimSpace(stripBoxBorders(lines[i+1]))
				if nextClean != "" && codexKnownHeaderRe.MatchString(clean+" "+nextClean) {
					matchedHeader = true
					if qm := codexQuestionHeaderLineRe.FindStringSubmatch(clean + " " + nextClean); qm != nil {
						isQ = true
						qIdx, _ = strconv.Atoi(qm[1])
						qTotal, _ = strconv.Atoi(qm[2])
					}
				}
			}
			if matchedHeader {
				if topHeader < 0 {
					topHeader = i
					topHeaderIsQuestion = isQ
					topHeaderQIdx = qIdx
					topHeaderQTotal = qTotal
					sawBodyAboveTopHeader = false
					sawBlankSinceTopHeader = false
				} else if isQ && topHeaderIsQuestion &&
					!codexLineAttachedToTurnBullet(lines, i) &&
					!(codexHasTurnBulletAbove(lines, i) && (sawBlankSinceTopHeader || (qTotal == topHeaderQTotal && qIdx < topHeaderQIdx))) {
					topHeader = i
					topHeaderQIdx = qIdx
					topHeaderQTotal = qTotal
					sawBodyAboveTopHeader = false
					sawBlankSinceTopHeader = false
				} else if !isQ && !codexLineAttachedToTurnBullet(lines, i) && (!topHeaderIsQuestion || sawBodyAboveTopHeader) {
					topHeader = i
					topHeaderIsQuestion = false
					topHeaderQIdx = 0
					topHeaderQTotal = 0
					sawBodyAboveTopHeader = false
					sawBlankSinceTopHeader = false
				}
			}
		}
		if topHeader >= 0 {
			// If Codex body cues ("$ ...", "Environment:", "Reason:", ...) appear
			// above topHeader within the same turn, the true header scrolled off
			// the top and topHeader was inside the command body — keep the full
			// visible turn block.
			for j := turnBound; j < topHeader; j++ {
				if codexBodyFieldRe.MatchString(strings.TrimSpace(stripBoxBorders(lines[j]))) {
					return lines[turnBound:top]
				}
			}
			return lines[topHeader:top]
		}
		return lines[turnBound:top]
	}
	bound := 0
	permHeadBound := -1
	boxDepth := 0
	seenContent := false
	for i := top - 1; i >= 0; i-- {
		l := lines[i]
		trimmed := strings.TrimSpace(l)
		if IsBoxBotLine(l) {
			boxDepth++
			continue
		}
		if IsBoxTopLine(l) {
			if boxDepth > 0 {
				boxDepth--
				continue
			}
			bound = i
			break
		}
		if boxDepth > 0 {
			continue
		}
		indented := strings.HasPrefix(l, "  ") || strings.HasPrefix(l, "\t")
		if isMenuTurnBoundary(l) {
			if seenContent {
				bound = i + 1
				break
			}
			continue
		}
		if permHeadBound >= 0 && (menuNumberedRowRe.MatchString(l) || IsAskKeyHintLine(trimmed) || isCompleteMenuFooter(trimmed) || decorPermConfirmQRe.MatchString(trimmed)) {
			if isRuleInsideHeredoc(lines, i, top, 0) {
				continue
			}
			bound = i + 1
			break
		}
		if !indented && IsSolidRuleLine(l) {
			if seenContent {
				// Stop at the active dialog's real top rule UNLESS this rule
				// sits strictly inside an active shell heredoc body (<<TAG ... TAG).
				if isRuleInsideHeredoc(lines, i, top, 0) {
					continue
				}
				bound = i + 1
				break
			}
			continue
		}
		if trimmed == "" || IsDecorativeLine(l) || IsBoxLine(l) || menuSpinnerLineRe.MatchString(trimmed) {
			continue
		}
		seenContent = true
		unboxed := stripBoxBorders(l)
		clean := strings.TrimSpace(unboxed)
		if isAskTabBarLine(clean) {
			bound = i
			break
		}
		leadSpaces := 0
		for _, r := range unboxed {
			if r == ' ' {
				leadSpaces++
			} else if r == '\t' {
				leadSpaces += 2
			} else {
				break
			}
		}
		if leadSpaces <= 1 && menuCodexPlanHeaderRe.MatchString(clean) {
			// Codex plan cards render the proposed plan body ABOVE
			// "Implement this plan?" — keep the full prefix so any change to
			// the plan body is detected before confirming.
			return lines[:top]
		}
		if leadSpaces <= 1 && menuPromptHeaderRe.MatchString(clean) {
			if isRuleInsideHeredoc(lines, i, top, 0) {
				continue
			}
			permHeadBound = i
			continue
		}
	}
	if permHeadBound >= 0 && permHeadBound >= bound {
		bound = permHeadBound
	}
	return lines[bound:top]
}

func leadingSpaceCount(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

func stripUpToSpaces(s string, n int) string {
	i := 0
	for i < len(s) && i < n && s[i] == ' ' {
		i++
	}
	return s[i:]
}

func menuSubjectFromLines(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	joined := strings.Join(lines, "\n")
	if masked, _, _, ok := MaskSteadyCountdown([]byte(joined)); ok {
		joined = string(masked)
	}
	rawLines := strings.Split(joined, "\n")
	out := make([]string, 0, len(rawLines))
	inCmdBody := false
	cmdMargin := 0
	pendingBlanks := 0
	for _, l := range rawLines {
		trimmed := strings.TrimSpace(l)
		if inCmdBody {
			if codexElideLineRe.MatchString(trimmed) {
				inCmdBody = false
				pendingBlanks = 0
				out = append(out, trimmed)
				continue
			}
			if trimmed == "" {
				pendingBlanks++
				continue
			}
			if IsDecorativeLine(l) || IsBoxLine(l) || menuSpinnerLineRe.MatchString(trimmed) {
				continue
			}
			for pendingBlanks > 0 {
				out = append(out, "")
				pendingBlanks--
			}
			clean := stripBoxBorders(l)
			clean = menuBlinkingMarkRe.ReplaceAllString(clean, "${1} ")
			clean = strings.TrimRight(stripUpToSpaces(clean, cmdMargin), " \t")
			out = append(out, clean)
			continue
		}
		if trimmed == "" || IsDecorativeLine(l) || IsBoxLine(l) || menuSpinnerLineRe.MatchString(trimmed) {
			continue
		}
		clean := stripBoxBorders(l)
		clean = menuBlinkingMarkRe.ReplaceAllString(clean, "${1} ")
		if t := strings.TrimSpace(clean); t != "" {
			if strings.HasPrefix(t, "$ ") {
				inCmdBody = true
				cmdMargin = leadingSpaceCount(clean)
				pendingBlanks = 0
				out = append(out, strings.TrimRight(stripUpToSpaces(clean, cmdMargin), " \t"))
			} else if stripped := strings.Trim(t, " \t│|╭╮╰╯─━┌┐└┘├┤"); stripped != "" {
				out = append(out, stripped)
			}
		}
	}
	return strings.Join(out, "\n")
}

// ParseChoiceMenu parses an approval or choice menu at the bottom of screen
// across Devin, Claude Code, Codex, and Antigravity CLI.
func ParseChoiceMenu(screen string) (*ParsedMenu, bool) {
	return ParseChoiceMenuFor("", screen)
}

var (
	agyMenuRuleRe           = regexp.MustCompile(`^[ \t]*─{12,}[ \t]*$`)
	agyMenuCtxDivRe         = regexp.MustCompile(`^[ \t]*─{2,}[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?/[0-9]+(?:\.[0-9]+)?[kKmM]?)?(?:[ \t]+ctx)?[ \t]+─{2,}[ \t]*$`)
	agyMenuActiveItemRowRe  = regexp.MustCompile(`(?i)^(?:●[ \t]+(?:\[\d{1,2}:\d{2}(?::\d{2})?\]|(?:.*[ \t]+)?\((?:running|working|queued|in progress)\)[ \t]*$)|(?:[ \t]+●|[ \t]*[◐◑◒◓○◌▸►▶])[ \t]+(?:\[\d{1,2}:\d{2}(?::\d{2})?\]|agent\((?:[^)\n]+\)|[^)\n]*(?:\.\.\.|…)[ \t]*$)|.*(?:\b(?:running|working|queued|in progress)\b|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)))`)
	agyMenuActiveSummaryRe  = regexp.MustCompile(`(?i)^[ \t]*(?:·[ \t]*)?(?:\d+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?)\b|[↑↓][ \t]+\d+[ \t]+more(?:[ \t]+(?:background[ \t]+tasks?|tasks?|items?|subagents?|agents?))?[ \t]*$)`)
	agyMenuFooterStatusRe   = regexp.MustCompile(`(?i)(?:^\s*\? for shortcuts\b|^\s*esc to cancel\s{2,}\S|\b(?:press (?:up|↑) to edit queued messages|alt\+m to send immediately)\b|(?:^|\s{2,})(?:auto|plan|accept[- ]edits|default)\s+·|(?:^|\s{2,})(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .():_-]*\s+·\s+(?:none|low|medium|high|xhigh|max|extra)(?:[\s·]|$)|⚑\s+\d+\s+needs\s+you\b|\balt\+\[\s+agents\b|\bAI(?:\s+Credits)?:\s*[0-9][0-9,.\s%kKmM]*\b|^[ \t]*·[ \t]*(?:low|medium|high|xhigh|max|extra|none|/agents|/tasks|\? for shortcuts|AI(?:\s+Credits)?:\s*\S+)(?:[ \t]*·[ \t]*\S.*)?[ \t]*$)`)
	agyMenuStatusPairHeadRe = regexp.MustCompile(`(?i)(?:^|\s{2,})(?:(?:auto|plan|accept[- ]edits|default)|(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .():_-]*)\s+·\s*$`)
	agyMenuStatusPairTailRe = regexp.MustCompile(`(?i)^\s*(?:none|low|medium|high|xhigh|max|extra)(?:[\s·].*)?$`)
)

// trimAgyActiveItemsFooter anchors at the bottom of an Antigravity CLI screen
// and strips only contiguous trailing blank lines, status bars, divider rules,
// and ActiveItemsModel background-task rows (up to 32 non-blank lines) so a
// live approval or ask_question menu pushed above the active-items strip can
// still be parsed without scanning stale scrollback.
func trimAgyActiveItemsFooter(lines []string) []string {
	end := len(lines)
	skipped := 0
	for end > 0 && skipped < 36 {
		l := lines[end-1]
		u := stripBoxBorders(l)
		if strings.TrimSpace(l) == "" {
			end--
			continue
		}
		if agyMenuRuleRe.MatchString(u) || agyMenuCtxDivRe.MatchString(u) ||
			agyMenuFooterStatusRe.MatchString(u) || agyMenuActiveSummaryRe.MatchString(u) ||
			agyMenuActiveItemRowRe.MatchString(u) {
			end--
			skipped++
			continue
		}
		if end >= 2 && agyMenuStatusPairHeadRe.MatchString(stripBoxBorders(lines[end-2])) && agyMenuStatusPairTailRe.MatchString(u) {
			end -= 2
			skipped += 2
			continue
		}
		break
	}
	if end == len(lines) || end <= 0 {
		return lines
	}
	return lines[:end]
}

// ParseChoiceMenuFor parses an approval or choice menu using agent-specific
// wrapping and footer rules matching web/src/terminal/menu.ts.
func ParseChoiceMenuFor(agent, screen string) (*ParsedMenu, bool) {
	rawNorm := strings.NewReplacer("\x00", "", "\r", "").Replace(screen)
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
			lbl := normMenuText(o.Label)
			opts[i] = MenuOption{
				Target:       DevinApprovalOptionTarget(o),
				Label:        lbl,
				WrappedLabel: lbl,
				Selected:     i == dv.Approval.Selected,
			}
		}
		return &ParsedMenu{
			Kind:     "devin",
			Options:  opts,
			Selected: dv.Approval.Selected,
			MenuTop:  -1,
			Subject:  devinApprovalSubject(dv.Approval),
		}, true
	}
	if ag == "devin" {
		return parseDevin()
	}

	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	if ag == "codex" {
		cxLines, hasCodexFooter, hasScrollBelow, ok := codexMenuLines(lines)
		if !ok {
			return nil, false
		}
		return parseNumberedChoiceMenuAt(cxLines, true, hasCodexFooter, hasScrollBelow, true, false)
	}
	if ag == "opencode" {
		if m, ok := parseOpenCodeHorizontalMenu(rawNorm, plain); ok {
			return m, true
		}
		return parseOpenCodeNumberedMenu(lines, true)
	}
	if ag == "agy" {
		return parseAgyChoiceMenu(screen)
	}
	if m, ok := parseNumberedChoiceMenuAt(lines, false, false, false, true, ag == "agy"); ok {
		return m, true
	}
	if m, ok := parseCursorChoiceMenu(lines); ok {
		return m, true
	}
	if ag == "" {
		if cxLines, hasCodexFooter, hasScrollBelow, ok := codexMenuLines(lines); ok {
			if m, ok := parseNumberedChoiceMenuAt(cxLines, true, hasCodexFooter, hasScrollBelow, true, false); ok {
				return m, true
			}
		}
		if m, ok := parseDevin(); ok {
			return m, true
		}
		return parseOpenCodeHorizontalMenu(rawNorm, plain)
	}
	return nil, false
}

// parseChoiceMenuForDigit parses a menu for single-digit replies. It delegates
// to ParseChoiceMenuFor (which already supports scrolled/gapped menus guarded
// by genuine menu features) while refusing unnumbered Devin menus.
func parseChoiceMenuForDigit(agent, screen string) (*ParsedMenu, bool) {
	if strings.EqualFold(strings.TrimSpace(agent), "devin") {
		return nil, false
	}
	return ParseChoiceMenuFor(agent, screen)
}

func menuLead(l string) int {
	n := 0
	for _, r := range l {
		if r == ' ' || r == '\t' || r == '│' || r == '┃' || r == '║' || r == '|' {
			n++
		} else {
			break
		}
	}
	return n
}

func menuGoesOnMode(lines []string, i int, beside, codex bool) bool {
	trimmed := strings.TrimSpace(stripBoxBorders(lines[i]))
	if !menuMoreLineRe.MatchString(lines[i]) || IsAskKeyHintLine(trimmed) || isCompleteMenuFooter(trimmed) ||
		menuBareCutRe.MatchString(lines[i]) || menuNotesHintRe.MatchString(lines[i]) ||
		IsScrollHint(lines[i]) || isCodexScrollArrow(lines[i]) || menuChatRowRe.MatchString(lines[i]) ||
		menuSubmitRowRe.MatchString(lines[i]) {
		return false
	}
	limit := maxMenuContLines
	if codex {
		limit = maxMenuContLines + 6
	}
	lead := menuLead(lines[i])
	for j := i - 1; j >= 0 && i-j <= limit; j-- {
		head := menuChoiceHeadRe.FindString(lines[j])
		if head != "" && menuNumberedRowRe.MatchString(lines[j]) {
			headLen := len([]rune(head))
			headNumLen := headLen
			if hn := menuChoiceHeadNumRe.FindString(lines[j]); hn != "" {
				headNumLen = len([]rune(hn))
			}
			headBaseLen := headLen
			if hb := menuChoiceHeadBaseRe.FindString(lines[j]); hb != "" {
				headBaseLen = len([]rune(hb))
			}
			headNumBaseLen := headNumLen
			if hnb := menuChoiceHeadNumBaseRe.FindString(lines[j]); hnb != "" {
				headNumBaseLen = len([]rune(hnb))
			}
			// If lines[j] is itself an indented numbered continuation line (no
			// cursor/scroll arrow and deeper than lines[i]'s indent), keep walking
			// up to the enclosing option row.
			if !strings.Contains(head, "❯") && !strings.Contains(head, "›") && !menuScrolledRowRe.MatchString(lines[j]) &&
				menuLead(lines[j]) >= lead && headNumBaseLen > lead {
				continue
			}
			if codex {
				return lead >= headNumBaseLen
			}
			hasScrollArrow := strings.Contains(head, "↑") || strings.Contains(head, "↓")
			if beside {
				minLead := headNumBaseLen - 1
				if hasScrollArrow {
					minLead = headNumBaseLen - 3
				}
				return lead >= minLead && lead <= headLen
			}
			if hasScrollArrow && (lead == headLen-2 || lead == headNumLen-2 || lead == headBaseLen-2 || lead == headNumBaseLen-2) {
				return true
			}
			return lead == headLen || lead == headNumLen || lead == headBaseLen || lead == headNumBaseLen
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
	if _, _, ok := JoinWrappedAskKeyHint(lines, i); ok {
		return true
	}
	if i > 0 && !strings.Contains(l, "❯") && !menuNumberedRowRe.MatchString(l) &&
		!strings.Contains(lines[i-1], "❯") && !menuNumberedRowRe.MatchString(lines[i-1]) {
		a, b := strings.TrimSpace(lines[i-1]), strings.TrimSpace(l)
		if menuKeyHintRe.MatchString(a + " " + b) {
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

// menuGoesAfterLast reports whether lines[i] is a column-0 soft-wrapped
// continuation of the LAST numbered menu option (when no subsequent numbered
// option appears below it, e.g. Antigravity CLI narrow pane wrapping a long
// path on the final option).
func menuGoesAfterLast(lines []string, i int, hasFooterCue bool) bool {
	if i <= 0 {
		return false
	}
	raw := lines[i]
	if len(raw) == 0 || raw[0] == ' ' || raw[0] == '\t' {
		return false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" ||
		menuKeyHintRe.MatchString(raw) ||
		IsAskKeyHintLine(trimmed) ||
		menuBetweenRuleRe.MatchString(raw) ||
		IsDecorativeLine(raw) ||
		IsStatusFooterLine(raw) ||
		IsScrollHint(raw) ||
		menuSubmitRowRe.MatchString(raw) ||
		menuNumberedRowRe.MatchString(raw) ||
		isMenuTurnBoundary(raw) ||
		strings.HasSuffix(trimmed, "?") ||
		strings.HasSuffix(trimmed, "？") {
		return false
	}
	prevRaw := lines[i-1]
	if prevRaw == "" || strings.HasSuffix(prevRaw, " ") || strings.HasSuffix(prevRaw, "\t") {
		return false
	}
	prevTrimmed := strings.TrimSpace(prevRaw)
	if prevTrimmed == "" || strings.HasSuffix(prevTrimmed, "?") || strings.HasSuffix(prevTrimmed, "？") {
		return false
	}
	pathWrap := isSoftWrappedPathJoin(prevTrimmed, trimmed)
	if !pathWrap {
		if !hasFooterCue || menuHintOrBlankRe.MatchString(raw) || len([]rune(prevTrimmed)) < 16 ||
			strings.HasSuffix(prevTrimmed, ".") || strings.HasSuffix(prevTrimmed, "!") {
			return false
		}
	}
	for j := i - 1; j >= 0 && i-j <= maxMenuContLines; j-- {
		if m := menuNumberedRowRe.FindStringSubmatch(lines[j]); m != nil {
			n, _ := strconv.Atoi(m[2])
			return n >= 2
		}
		t := strings.TrimSpace(lines[j])
		if t == "" || menuKeyHintRe.MatchString(lines[j]) || menuBetweenRuleRe.MatchString(lines[j]) ||
			IsDecorativeLine(lines[j]) || strings.HasSuffix(t, "?") || strings.HasSuffix(t, "？") {
			return false
		}
		if j > 0 && !menuMoreLineRe.MatchString(lines[j]) &&
			(lines[j][0] == ' ' || lines[j][0] == '\t' || strings.HasSuffix(lines[j-1], " ") || strings.HasSuffix(lines[j-1], "\t")) {
			return false
		}
	}
	return false
}

func menuHasCueInTail(lines []string, start, end int, re *regexp.Regexp) bool {
	if start < 0 {
		start = 0
	}
	if end > len(lines) {
		end = len(lines)
	}
	for i := start; i < end; i++ {
		if re.MatchString(lines[i]) {
			return true
		}
		if i > start && !strings.Contains(lines[i], "❯") && !menuNumberedRowRe.MatchString(lines[i]) &&
			!strings.Contains(lines[i-1], "❯") && !menuNumberedRowRe.MatchString(lines[i-1]) {
			prev, cur := strings.TrimSpace(lines[i-1]), strings.TrimSpace(lines[i])
			if prev != "" && cur != "" && re.MatchString(prev+" "+cur) {
				return true
			}
		}
		if st, joined, ok := JoinWrappedAskKeyHint(lines, i); ok && st >= start && re.MatchString(joined) {
			return true
		}
	}
	return false
}

// menuHasNarrowAskConfirmCue recognizes narrow (<80 col) Claude Code 2.1.347
// AskUserQuestion footers ("enter to confirm · esc to cancel") ONLY when genuine
// Ask structure (an Ask tab bar or >=2 checkbox rows + Submit/Next) appears
// directly above it, keeping permission/trust/plan//model menus rejected.
func menuHasNarrowAskConfirmCue(lines []string, end int) bool {
	if end > len(lines) {
		end = len(lines)
	}
	cueStart := end - 12
	if cueStart < 0 {
		cueStart = 0
	}
	if !menuHasCueInTail(lines, cueStart, end, menuNarrowConfirmCueRe) {
		return false
	}
	lim := end - 40
	if lim < 0 {
		lim = 0
	}
	hasSubmit := false
	checkboxOpts := 0
	for i := end - 1; i >= lim; i-- {
		l := lines[i]
		if strings.HasPrefix(l, "● ") || strings.HasPrefix(l, "⏺ ") || strings.HasPrefix(l, "• ") || strings.HasPrefix(l, "■ ") || strings.HasPrefix(l, "⎿ ") {
			break
		}
		if isAskTabBarAt(lines, i, end) {
			return true
		}
		if menuSubmitRowRe.MatchString(l) {
			hasSubmit = true
		}
		if menuCheckboxChoiceRe.MatchString(l) {
			checkboxOpts++
		}
		if hasSubmit && checkboxOpts >= 2 {
			return true
		}
	}
	return false
}

func isCompleteMenuFooter(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" || strings.Contains(t, "❯") {
		return false
	}
	if strings.HasPrefix(t, "·") || strings.HasPrefix(t, "•") || strings.HasSuffix(t, "·") || strings.HasSuffix(t, "•") {
		return false
	}
	parts := decorHintSplitRe.Split(t, -1)
	if len(parts) == 0 {
		return false
	}
	hasEscOrEnter := false
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if !menuFooterHintRe.MatchString(p) {
			return false
		}
		if menuFooterEscEntRe.MatchString(p) {
			hasEscOrEnter = true
		}
	}
	return hasEscOrEnter
}

func menuHasAskTabAbove(lines []string, top int) bool {
	if top <= 0 || top > len(lines) {
		return false
	}
	lim := top - 24
	if lim < 0 {
		lim = 0
	}
	for i := top - 1; i >= lim; i-- {
		l := lines[i]
		if isMenuTurnBoundary(l) || IsRuleLine(l) || IsBoxTopLine(l) {
			break
		}
		if isAskTabBarAt(lines, i, top) {
			return true
		}
	}
	return false
}

func parseNumberedChoiceMenuAt(lines []string, codex, hasCodexFooter, hasCodexScrollBelow, allowScrolledSlice, requireFooter bool) (*ParsedMenu, bool) {
	if !codex {
		start := len(lines) - 10
		if start < 0 {
			start = 0
		}
		if menuHasCueInTail(lines, start, len(lines), menuDescribesRe) || menuHasNarrowAskConfirmCue(lines, len(lines)) {
			if q, ok := parseNumberedChoiceMenu(lines, true, false, false, false, allowScrolledSlice, requireFooter); ok {
				for _, o := range q.Options {
					if menuOwnAnswerRe.MatchString(o.Label) || o.Target == "Submit" || o.Target == "Next" {
						return q, true
					}
				}
				if len(q.Options) >= 2 && (menuHasCueInTail(lines, start, len(lines), semVimEditHintRe) || menuHasAskTabAbove(lines, q.MenuTop)) {
					return q, true
				}
			}
		}
	}
	return parseNumberedChoiceMenu(lines, false, codex, hasCodexFooter, hasCodexScrollBelow, allowScrolledSlice, requireFooter)
}

// findMenuAnchorOptDigitCol determines the option digit column from the active
// numbered option block ending at end (preferring the cursor-marked non-scrolled
// option row, falling back to the minimum digit column among non-scrolled
// numbered rows in that contiguous block). Anchoring before the bottom-up loop
// ensures an indented wrapped continuation starting with "1. ..." or "3. ..."
// directly above the footer is never mistaken for an option row.
func findMenuAnchorOptDigitCol(lines []string, end int, codex bool) int {
	minPhys := -1
	minLogical := -1
	seenNumbered := false
	limit := end - 80
	if limit < 0 {
		limit = 0
	}
	for i := end - 1; i >= limit; i-- {
		l := lines[i]
		t := strings.TrimSpace(stripBoxBorders(l))
		if t == "" {
			if seenNumbered {
				break
			}
			continue
		}
		if isMenuTurnBoundary(l) || (codex && isCodexTurnBoundary(l)) || IsUnindentedSolidPureRule(l) || IsBoxTopLine(l) || isAskTabBarLine(l) {
			break
		}
		if menuSubmitRowRe.MatchString(l) || menuChatRowRe.MatchString(l) || menuBetweenRuleRe.MatchString(l) {
			continue
		}
		idx := menuNumberedRowRe.FindStringSubmatchIndex(l)
		if idx == nil || idx[4] < 0 {
			continue
		}
		seenNumbered = true
		prefix := l[:idx[4]]
		phys := MenuDisplayWidth(prefix)
		logical := MenuDisplayWidth(optScrollArrowStripRe.ReplaceAllString(prefix, ""))
		if minPhys < 0 || phys < minPhys {
			minPhys = phys
		}
		if minLogical < 0 || logical < minLogical {
			minLogical = logical
		}
	}
	return anchorDigitColFromRange(minLogical, minPhys)
}

func parseNumberedChoiceMenu(lines []string, told, codex, hasCodexFooter, hasCodexScrollBelow, allowScrolledSlice, requireFooter bool) (*ParsedMenu, bool) {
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
		if menuHasCueInTail(lines, cueStart, end, menuAskFooterCueRe) || menuHasNarrowAskConfirmCue(lines, end) {
			hasAskFooter = true
		} else {
			for i := cueStart; i < end; i++ {
				if !strings.Contains(lines[i], "❯") && menuChatFooterRe.MatchString(lines[i]) {
					hasAskFooter = true
					break
				}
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
	hasScrollCue := hasCodexScrollBelow
	hasFooterCue := hasCodexFooter || beside
	seenRealFooter := hasCodexFooter
	footerLine := ""
	maxLineCols := 0
	for _, l := range lines {
		if w := MenuDisplayWidth(strings.TrimRight(l, " \t")); w > maxLineCols {
			maxLineCols = w
		}
	}
	hasSpaceToggle := false
	for end > 0 && footerLimit < maxFooter && totalSkipped < maxSkipped &&
		!menuNumberedRowRe.MatchString(lines[end-1]) &&
		!(hasAskFooter && menuSubmitRowRe.MatchString(lines[end-1])) &&
		!menuGoesOnMode(lines, end-1, beside, codex) &&
		!(!told && menuGoesAfterLast(lines, end-1, hasFooterCue)) {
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
		if !codex {
			if lo := bottomAgentListStart(lines, end-1); lo >= 0 {
				totalSkipped += end - lo
				end = lo
				continue
			}
		}
		isTurnLine := strings.HasPrefix(l, "● ") || strings.HasPrefix(l, "⏺ ") ||
			strings.HasPrefix(l, "✻ ") || strings.HasPrefix(l, "• ") ||
			strings.HasPrefix(l, "■ ") || strings.HasPrefix(l, "❯ ") ||
			strings.HasPrefix(l, "› ") || strings.HasPrefix(l, "⎿ ") ||
			strings.HasPrefix(strings.TrimLeft(l, " \t"), "⎿ ") || strings.Contains(l, "❯")
		if isTurnLine {
			break
		}
		lowL := strings.ToLower(l)
		if strings.Contains(lowL, "space to toggle") || strings.Contains(lowL, "space toggle") {
			hasSpaceToggle = true
			hasFooterCue = true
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
				if IsScrollHint(l) {
					hasScrollCue = true
				} else {
					hasFooterCue = true
				}
				end--
				totalSkipped++
				footerLimit++
				continue
			}
			if end >= 2 && menuNotesContRe.MatchString(l) && menuNotesHintRe.MatchString(lines[end-2]) {
				hasFooterCue = true
				end -= 2
				totalSkipped += 2
				footerLimit++
				continue
			}
			if st, joined, ok := MatchWrappedAgyEscDisabledFooter(lines, end-1); ok {
				hasFooterCue = true
				seenRealFooter = true
				if footerLine == "" {
					footerLine = strings.TrimSpace(joined)
				}
				span := end - st
				end = st
				totalSkipped += span
				footerLimit++
				continue
			}
			if st, joined, ok := JoinWrappedAskKeyHint(lines, end-1); ok && st < end-1 {
				lowJoined := strings.ToLower(joined)
				if strings.Contains(lowJoined, "space to toggle") || strings.Contains(lowJoined, "space toggle") {
					hasSpaceToggle = true
				}
				hasFooterCue = true
				seenRealFooter = true
				if footerLine == "" {
					footerLine = strings.TrimSpace(joined)
				}
				span := end - st
				end = st
				totalSkipped += span
				footerLimit++
				continue
			}
			if end >= 2 && !strings.Contains(l, "❯") && !menuNumberedRowRe.MatchString(l) &&
				!strings.Contains(lines[end-2], "❯") && !menuNumberedRowRe.MatchString(lines[end-2]) {
				a, b := strings.TrimSpace(stripBoxBorders(lines[end-2])), strings.TrimSpace(stripBoxBorders(l))
				if a != "" && b != "" && !IsAskKeyHintLine(a) && !isCompleteMenuFooter(a) &&
					(isCompleteMenuFooter(a+" "+b) || isStrictMenuKeyHintLine(a+" "+b) || isStrictMenuKeyHintLine(a+b)) {
					joined := a + " " + b
					if !isCompleteMenuFooter(joined) && !isStrictMenuKeyHintLine(joined) {
						joined = a + b
					}
					lowAB := strings.ToLower(joined)
					if strings.Contains(lowAB, "space to toggle") || strings.Contains(lowAB, "space toggle") {
						hasSpaceToggle = true
					}
					hasFooterCue = true
					seenRealFooter = true
					if footerLine == "" {
						footerLine = strings.TrimSpace(joined)
					}
					end -= 2
					totalSkipped += 2
					footerLimit++
					continue
				}
			}
		}
		if !hasAskFooter {
			if st, joined, ok := MatchWrappedAgyEscDisabledFooter(lines, end-1); ok {
				hasFooterCue = true
				seenRealFooter = true
				if footerLine == "" {
					footerLine = strings.TrimSpace(joined)
				}
				span := end - st
				end = st
				totalSkipped += span
				footerLimit++
				continue
			}
			if st, joined, ok := MatchWrappedAgyEscDisabledFooter(lines, end-1); ok {
				hasFooterCue = true
				seenRealFooter = true
				if footerLine == "" {
					footerLine = strings.TrimSpace(joined)
				}
				span := end - st
				end = st
				totalSkipped += span
				footerLimit++
				continue
			}
			if st, joined, ok := JoinWrappedAskKeyHint(lines, end-1); ok && st < end-1 {
				hasFooterCue = true
				seenRealFooter = true
				if footerLine == "" {
					footerLine = strings.TrimSpace(joined)
				}
				span := end - st
				end = st
				totalSkipped += span
				footerLimit++
				continue
			}
			if end >= 2 && !strings.Contains(l, "❯") && !menuNumberedRowRe.MatchString(l) &&
				!strings.Contains(lines[end-2], "❯") && !menuNumberedRowRe.MatchString(lines[end-2]) {
				a, b := strings.TrimSpace(stripBoxBorders(lines[end-2])), strings.TrimSpace(stripBoxBorders(l))
				if a != "" && b != "" && !IsAskKeyHintLine(a) && (isCompleteMenuFooter(a+" "+b) || isStrictMenuKeyHintLine(a+" "+b) || isStrictMenuKeyHintLine(a+b)) {
					joined := a + " " + b
					if !isCompleteMenuFooter(joined) && !isStrictMenuKeyHintLine(joined) {
						joined = a + b
					}
					hasFooterCue = true
					seenRealFooter = true
					if footerLine == "" {
						footerLine = strings.TrimSpace(joined)
					}
					end -= 2
					totalSkipped += 2
					footerLimit++
					continue
				}
			}
		}
		if IsScrollHint(l) {
			hasScrollCue = true
			end--
			totalSkipped++
			footerLimit++
			continue
		}
		if !IsDecorativeLine(l) && !IsStatusFooterLine(l) && !menuHintOrBlankRe.MatchString(l) && !isStrictMenuKeyHintLine(l) && !menuBareCutRe.MatchString(l) {
			break
		}
		if isStrictMenuKeyHintLine(l) {
			hasFooterCue = true
			seenRealFooter = true
			if footerLine == "" {
				footerLine = strings.TrimSpace(stripBoxBorders(l))
			}
		} else if menuDescribesRe.MatchString(l) || menuAskFooterCueRe.MatchString(l) || IsAskKeyHintLine(strings.TrimSpace(stripBoxBorders(l))) {
			hasFooterCue = true
			if footerLine == "" {
				footerLine = strings.TrimSpace(stripBoxBorders(l))
			}
		}
		end--
		totalSkipped++
		footerLimit++
	}
	if end <= 0 {
		return nil, false
	}
	type row struct {
		num         int
		text        string
		wrapped     string
		labelIndent int
		cont        []string
		contIndents []int
		selected    bool
		submit      bool
		scrolled    bool
		truncated   bool
	}
	type menuContPart struct {
		text     string
		softWrap bool
		rawCols  int
		indent   int
	}
	var rows []row
	var more []menuContPart
	marked := 0
	top := -1
	seenSubmit := false
	optDigitCol := findMenuAnchorOptDigitCol(lines, end, codex)
	sawChatRule := false
	hasVimHint := !codex && menuHasCueInTail(lines, end, len(lines), semVimEditHintRe)
	for i := end - 1; i >= 0; i-- {
		m := menuNumberedRowRe.FindStringSubmatch(lines[i])
		if m != nil && m[1] == "" && !menuScrolledRowRe.MatchString(lines[i]) && optDigitCol >= 0 {
			if idx := menuNumberedRowRe.FindStringSubmatchIndex(lines[i]); idx != nil && idx[4] >= 0 {
				if MenuDisplayWidth(lines[i][:idx[4]]) >= optDigitCol+2 {
					m = nil
				}
			}
		}
		if m == nil {
			if !codex && hasAskFooter && !seenSubmit && len(more) == 0 {
				if sm := menuSubmitRowRe.FindStringSubmatch(lines[i]); sm != nil {
					if len(rows) == 0 || (len(rows) == 1 && !rows[0].submit && menuChatFooterRe.MatchString(rows[0].text)) {
						sel := sm[1] != ""
						if sel {
							marked++
						}
						rows = append([]row{{text: sm[2], wrapped: sm[2], selected: sel, submit: true}}, rows...)
						seenSubmit = true
						top = i
						continue
					}
				}
			}
			if menuGoesOnMode(lines, i, beside, codex) {
				if mm := menuMoreLineRe.FindStringSubmatch(lines[i]); mm != nil {
					rc := MenuDisplayWidth(strings.TrimRight(lines[i], " \t"))
					more = append([]menuContPart{{text: mm[1], softWrap: false, rawCols: rc, indent: lineLeadWidth(lines[i])}}, more...)
				}
				continue
			}
			if !told && len(rows) > 0 && !rows[0].submit && menuGoesBetween(lines, i, rows[0].num) {
				rawLine := lines[i]
				prevRaw := ""
				if i > 0 {
					prevRaw = lines[i-1]
				}
				softWrap := len(rawLine) > 0 && rawLine[0] != ' ' && rawLine[0] != '\t' &&
					!strings.HasSuffix(prevRaw, " ") && !strings.HasSuffix(prevRaw, "\t")
				rc := MenuDisplayWidth(strings.TrimRight(rawLine, " \t"))
				more = append([]menuContPart{{text: strings.TrimSpace(rawLine), softWrap: softWrap, rawCols: rc}}, more...)
				continue
			}
			if !told && len(rows) == 0 && menuGoesAfterLast(lines, i, hasFooterCue) {
				rc := MenuDisplayWidth(strings.TrimRight(lines[i], " \t"))
				more = append([]menuContPart{{text: strings.TrimSpace(lines[i]), softWrap: true, rawCols: rc}}, more...)
				continue
			}
			if told && len(rows) > 0 && len(more) == 0 && menuBetweenRuleRe.MatchString(lines[i]) {
				j := i - 1
				for j >= 0 && i-j <= 3 && menuBetweenRuleRe.MatchString(lines[j]) {
					j--
				}
				if j >= 0 && i-j <= 3 && (menuNumberedRowRe.MatchString(lines[j]) ||
					(hasAskFooter && menuSubmitRowRe.MatchString(lines[j])) ||
					menuGoesOnMode(lines, j, beside, codex)) {
					if strings.EqualFold(strings.TrimSpace(menuCheckboxRe.ReplaceAllString(rows[0].text, "")), "Chat about this") {
						sawChatRule = true
					}
					i = j + 1
					continue
				}
			}
			break
		}
		if optDigitCol < 0 {
			if idx := menuNumberedRowRe.FindStringSubmatchIndex(lines[i]); idx != nil && idx[4] >= 0 {
				optDigitCol = MenuDisplayWidth(lines[i][:idx[4]])
			}
		}
		n, _ := strconv.Atoi(m[2])
		var joined string
		var contLines []string
		var contIndents []int
		lblIndent := 0
		if idx := menuNumberedRowRe.FindStringSubmatchIndex(lines[i]); idx != nil && idx[6] >= 0 {
			lblIndent = wrapWidth(wrapExpandTabs(lines[i][:idx[6]]))
		}
		wrappedLines := []string{strings.TrimSpace(m[3])}
		prevCols := MenuDisplayWidth(strings.TrimRight(lines[i], " \t"))
		if told && !beside {
			joined = m[3]
			for _, part := range more {
				if t := strings.TrimSpace(part.text); t != "" {
					contLines = append(contLines, t)
					contIndents = append(contIndents, part.indent)
				}
			}
		} else if codex {
			joined = m[3]
			prevPart := m[3]
			for _, part := range more {
				wrappedLines = append(wrappedLines, strings.TrimSpace(part.text))
				if part.softWrap && isSoftWrappedPathJoin(joined, part.text) {
					joined += part.text
				} else {
					joined = menuJoinWrappedCodex(joined, prevPart, part.text, prevCols, maxLineCols)
				}
				prevPart = part.text
				prevCols = part.rawCols
			}
		} else {
			joined = m[3]
			for _, part := range more {
				wrappedLines = append(wrappedLines, strings.TrimSpace(part.text))
				if (part.softWrap && isSoftWrappedPathJoin(joined, part.text)) || isCJKWrapJoin(joined, part.text, prevCols, maxLineCols) {
					joined += part.text
				} else {
					joined += " " + part.text
				}
				prevCols = part.rawCols
			}
		}
		var text string
		if codex {
			text = normCodexMenuText(joined)
		} else {
			text = normMenuText(joined)
		}
		wrapped := strings.Join(wrappedLines, "\n")
		more = nil
		sel := m[1] != ""
		if sel {
			marked++
		}
		scrolled := menuScrolledRowRe.MatchString(lines[i])
		if scrolled {
			hasScrollCue = true
		}
		rows = append([]row{{num: n, text: text, wrapped: wrapped, labelIndent: lblIndent, cont: contLines, contIndents: contIndents, selected: sel, scrolled: scrolled}}, rows...)
		top = i
	}
	if len(rows) < 2 || marked != 1 {
		return nil, false
	}
	if requireFooter && !seenRealFooter {
		return nil, false
	}
	if top > 0 && HasEarlierCursorMenu(lines, top) {
		return nil, false
	}
	// Also check lines inside the active dialog directly above the first menu
	// row for scroll hints (e.g. "↑ 1 more line" or Codex's standalone "↑") or
	// an AskUserQuestion tab bar.
	hasAskTabAbove := false
	hasNewAskTabAbove := false
	askTabFloor := ActiveDialogFloor(lines, top)
	for k := top - 1; k >= askTabFloor && top-k <= 20; k-- {
		clean := stripBoxBorders(lines[k])
		if top-k <= 4 && (IsScrollHint(clean) || (codex && isCodexScrollArrow(clean))) {
			hasScrollCue = true
		}
		if isAskTabBarLine(clean) {
			hasAskTabAbove = true
			if semNewLoneTabRe.MatchString(clean) || semNewMultiTabRe.MatchString(clean) || semNewMultiTabStartRe.MatchString(clean) {
				hasNewAskTabAbove = true
			}
		}
	}
	if codex && len(rows) >= 2 {
		hasOpt1Shortcut := codexYesProceedEndRe.MatchString(rows[0].text)
		last := &rows[len(rows)-1]
		if codexOptionTruncated(last.text, hasOpt1Shortcut) {
			if !strings.HasSuffix(last.text, "…") {
				last.text += "…"
			}
			if !strings.HasSuffix(last.wrapped, "…") {
				last.wrapped += "…"
			}
			last.truncated = true
			hasScrollCue = true
		} else if hasOpt1Shortcut && codexDontAskStartRe.MatchString(last.text) {
			// Codex approval menu whose trailing "No, and tell Codex ... (esc)" option fell off the pane.
			hasScrollCue = true
		}
	}
	numCount := 0
	regularNonOwnCount := 0
	checkboxCount := 0
	hasChecked := false
	startNum := 0
	prevNum := 0
	hasChatGap := false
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
				IsSubmit: true,
			}
			continue
		}
		if r.num < 1 || r.num > 9 {
			return nil, false
		}
		bareText := menuCheckboxRe.ReplaceAllString(r.text, "")
		isChatRow := strings.EqualFold(strings.TrimSpace(bareText), "Chat about this")
		if numCount == 0 {
			if !allowScrolledSlice && r.num != 1 {
				return nil, false
			}
			startNum = r.num
		} else if r.num != prevNum+1 {
			// Allow a numbering gap ONLY before a trailing "Chat about this" row
			// when middle options scrolled out of a narrow AskUserQuestion pane
			// (matching askScreen.ts hasChatGap).
			if !(allowScrolledSlice && isChatRow && i == len(rows)-1 && r.num > prevNum+1) {
				return nil, false
			}
			hasChatGap = true
		}
		prevNum = r.num
		numCount++
		if cm := menuCheckboxRe.FindStringSubmatch(r.text); cm != nil {
			checkboxCount++
			if cm[1] != " " {
				hasChecked = true
			}
		}
		if !isChatRow && !semOwnTypeRe.MatchString(strings.TrimSpace(bareText)) && !isAgyWriteInLabel(bareText) {
			regularNonOwnCount++
		}
		if r.selected {
			selIdx = i
		}
		opts[i] = MenuOption{
			Target:       strconv.Itoa(r.num) + ". " + r.text,
			Label:        r.text,
			WrappedLabel: r.wrapped,
			Selected:     r.selected,
			Number:       r.num,
			Truncated:    r.truncated,
		}
	}
	if numCount < 2 {
		return nil, false
	}
	lastNumIdx := -1
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].submit {
			continue
		}
		bare := strings.TrimSpace(menuCheckboxRe.ReplaceAllString(strings.TrimSpace(rows[i].text), ""))
		if strings.EqualFold(bare, "Chat about this") && len(rows[i].cont) == 0 {
			continue
		}
		lastNumIdx = i
		break
	}
	onlyLastHasCb := checkboxCount == 1 && numCount >= 2 && lastNumIdx >= 0 && menuCheckboxRe.MatchString(rows[lastNumIdx].text)
	// Mark rows as interactive multi-select checkboxes ONLY when the menu
	// actually exhibits multi-select checkbox structure (not a single-select
	// menu whose literal option text happens to begin with "[ ] ").
	isCheckboxMenu := !codex && checkboxCount > 0 && !onlyLastHasCb &&
		(submitIdx >= 0 || hasSpaceToggle || (checkboxCount >= 2 && checkboxCount >= regularNonOwnCount && (hasChecked || hasAskTabAbove))) &&
		(checkboxCount >= regularNonOwnCount || (checkboxCount >= 2 && (submitIdx >= 0 || hasSpaceToggle)))
	if isCheckboxMenu {
		for i := range opts {
			if opts[i].Number == 0 {
				continue
			}
			if cm := menuCheckboxRe.FindStringSubmatch(opts[i].Label); cm != nil {
				opts[i].Checkbox = true
				opts[i].Checked = cm[1] != " "
			}
		}
	}
	if submitIdx >= 0 && !isCheckboxMenu && !rows[submitIdx].selected {
		return nil, false
	}
	if selIdx < 0 {
		return nil, false
	}
	// When numbering does not start at 1 (scrolled slice) or has a scrolled gap
	// before "Chat about this", require genuine menu features (scroll cue,
	// multi-select checkboxes, Submit/Next row, or menu footer) so ordinary
	// numbered output is never mistaken for a menu.
	if startNum > 1 && !hasScrollCue && !isCheckboxMenu && !hasFooterCue && submitIdx < 0 {
		return nil, false
	}
	if hasChatGap && !hasScrollCue && !hasFooterCue {
		return nil, false
	}
	subj := ""
	if top > 0 {
		subj = menuSubjectFromLines(menuPromptSubjectSliceFor(lines, top, codex))
	}
	ownNum, ownDraft := 0, ""
	if !codex && !hasChatGap {
		lastIdx := -1
		for i := len(opts) - 1; i >= 0; i-- {
			o := opts[i]
			if o.IsSubmit {
				continue
			}
			bare := strings.TrimSpace(menuCheckboxRe.ReplaceAllString(strings.TrimSpace(o.Label), ""))
			if strings.EqualFold(bare, "Chat about this") && len(rows[i].cont) == 0 {
				continue
			}
			lastIdx = i
			break
		}
		if lastIdx >= 0 && opts[lastIdx].Number >= 2 {
			lastOpt := opts[lastIdx]
			bareLabel := strings.TrimSpace(lastOpt.Label)
			firstIndent := rows[lastIdx].labelIndent
			if isCheckboxMenu && lastOpt.Checkbox {
				bareLabel = strings.TrimSpace(menuCheckboxRe.ReplaceAllString(bareLabel, ""))
				firstIndent += 4
			}
			isBare := len(rows[lastIdx].cont) == 0
			draftRows := append([]string{bareLabel}, rows[lastIdx].cont...)
			draftIndents := append([]int{firstIndent}, rows[lastIdx].contIndents...)
			screenCols := promptScreenCols(lines)
			if semOwnTypeRe.MatchString(bareLabel) && isBare {
				ownNum = lastOpt.Number
			} else if sawChatRule && !beside {
				ownNum = lastOpt.Number
				if d := joinOwnDraftRowsWithCols(draftRows, draftIndents, screenCols); !semOwnTypeRe.MatchString(d) {
					ownDraft = d
				}
			} else if hasVimHint && lastOpt.Selected {
				ownNum = lastOpt.Number
				if d := joinOwnDraftRowsWithCols(draftRows, draftIndents, screenCols); !semOwnTypeRe.MatchString(d) {
					ownDraft = d
				}
			} else if isCheckboxMenu && submitIdx >= 0 && hasNewAskTabAbove && lastOpt.Checkbox && lastOpt.Checked &&
				(isBare || ownDraftLooksWrappedPromptOpt(PromptOption{Rows: draftRows, RowIndents: draftIndents}, screenCols)) {
				ownNum = lastOpt.Number
				if d := joinOwnDraftRowsWithCols(draftRows, draftIndents, screenCols); !semOwnTypeRe.MatchString(d) {
					ownDraft = d
				}
			}
		}
	}
	return &ParsedMenu{Kind: "numbered", Options: opts, Selected: selIdx, MenuTop: top, Subject: subj, Footer: footerLine, Scrolled: startNum > 1 || hasChatGap || hasScrollCue, OwnNumber: ownNum, OwnDraft: ownDraft}, true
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
		if menuCursorFootRe.MatchString(lines[i]) && isStrictMenuKeyHintLine(lines[i]) {
			footerIdx = i
			break
		}
		if isMenuTurnBoundary(lines[i]) {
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
	top := -1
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
		top = i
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
		opts[i] = MenuOption{Target: r.text, Label: r.text, WrappedLabel: r.text, Selected: r.selected}
	}
	if selIdx < 0 {
		return nil, false
	}
	subj := ""
	if top > 0 {
		subj = menuSubjectFromLines(menuPromptSubjectSlice(lines, top))
	}
	return &ParsedMenu{Kind: "cursor", Options: opts, Selected: selIdx, MenuTop: top, Subject: subj}, true
}

var (
	ocHorizHintTailRe = regexp.MustCompile(`(?i)\s{2,}(?:ctrl\+\S|⇆|←|→|enter\s+confirm\b|esc\s+dismiss\b)`)
	ocHorizHintCueRe  = regexp.MustCompile(`(?i)\benter\s+confirm\b|⇆\s*select|\besc\s+dismiss\b`)
	ocPermHeaderRe    = regexp.MustCompile(`(?i)(?:^|[\s┃│])(?:△\s*)?permission\s+required\b`)
	ocLeftBarStripRe  = regexp.MustCompile(`^[ \t]*[┃│][ \t]?`)
	ocMultiSpaceRe    = regexp.MustCompile(`\s{2,}`)
	ocActionLabelRe   = regexp.MustCompile(`(?i)^(?:allow\s+once|always\s+allow|allow\s+always|reject|deny|allow|once|always)$`)
)

func isOpenCodePathFooter(s string) bool {
	if s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "/") {
		return true
	}
	return len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/')
}

type ocAnsiCellStyle struct {
	bg   string
	fg   string
	rev  bool
	bold bool
	dim  bool
}

func parseOCAnsiLineStyles(rawLine string) ([]ocAnsiCellStyle, bool) {
	if !strings.Contains(rawLine, "\x1b[") {
		return nil, false
	}
	var styles []ocAnsiCellStyle
	var cur ocAnsiCellStyle
	for i := 0; i < len(rawLine); {
		if rawLine[i] == '\x1b' && i+1 < len(rawLine) && rawLine[i+1] == '[' {
			j := i + 2
			for j < len(rawLine) && ((rawLine[j] >= '0' && rawLine[j] <= '9') || rawLine[j] == ';' || rawLine[j] == ':') {
				j++
			}
			if j < len(rawLine) && rawLine[j] == 'm' {
				params := rawLine[i+2 : j]
				applyOCSGR(&cur, params)
				i = j + 1
				continue
			}
		}
		_, sz := utf8.DecodeRuneInString(rawLine[i:])
		if sz <= 0 {
			sz = 1
		}
		styles = append(styles, cur)
		i += sz
	}
	return styles, true
}

func applyOCSGR(st *ocAnsiCellStyle, params string) {
	if params == "" {
		*st = ocAnsiCellStyle{}
		return
	}
	parts := strings.Split(params, ";")
	for i := 0; i < len(parts); i++ {
		code := parts[i]
		if code == "" || code == "0" {
			*st = ocAnsiCellStyle{}
			continue
		}
		switch code {
		case "1":
			st.bold = true
		case "2":
			st.dim = true
		case "7":
			st.rev = true
		case "22":
			st.bold = false
			st.dim = false
		case "27":
			st.rev = false
		case "39":
			st.fg = ""
		case "49":
			st.bg = ""
		case "38":
			if i+2 < len(parts) && parts[i+1] == "5" {
				st.fg = "38;5;" + parts[i+2]
				i += 2
			} else if i+4 < len(parts) && parts[i+1] == "2" {
				st.fg = strings.Join(parts[i:i+5], ";")
				i += 4
			}
		case "48":
			if i+2 < len(parts) && parts[i+1] == "5" {
				st.bg = "48;5;" + parts[i+2]
				i += 2
			} else if i+4 < len(parts) && parts[i+1] == "2" {
				st.bg = strings.Join(parts[i:i+5], ";")
				i += 4
			}
		default:
			n, err := strconv.Atoi(code)
			if err != nil {
				continue
			}
			if (n >= 30 && n <= 37) || (n >= 90 && n <= 97) {
				st.fg = code
			} else if (n >= 40 && n <= 47) || (n >= 100 && n <= 107) {
				st.bg = code
			}
		}
	}
}

func dominantOCSpanStyle(styles []ocAnsiCellStyle, plainRunes []rune, start, end int) ocAnsiCellStyle {
	counts := make(map[ocAnsiCellStyle]int)
	var best ocAnsiCellStyle
	bestN := 0
	for col := start; col < end && col < len(styles) && col < len(plainRunes); col++ {
		if unicode.IsSpace(plainRunes[col]) {
			continue
		}
		st := styles[col]
		counts[st]++
		if counts[st] > bestN {
			bestN = counts[st]
			best = st
		}
	}
	return best
}

func nonSelectedOCButtonsUniform(optStyles []ocAnsiCellStyle, selIdx int) bool {
	if selIdx < 0 || selIdx >= len(optStyles) {
		return false
	}
	otherBg := ""
	otherFg := ""
	otherDim := false
	otherSet := false
	for i, st := range optStyles {
		if i == selIdx {
			continue
		}
		if st.rev {
			return false
		}
		if !otherSet {
			otherBg = st.bg
			otherFg = st.fg
			otherDim = st.dim
			otherSet = true
		} else {
			if st.bg != otherBg {
				return false
			}
			if st.fg != otherFg && ((!st.dim && st.fg != "") || (!otherDim && otherFg != "")) {
				return false
			}
		}
	}
	if len(optStyles) == 2 && otherSet {
		if otherBg != "" && optStyles[selIdx].bg == "" {
			return false
		}
		if !otherDim && otherFg != "" && optStyles[selIdx].fg == "" {
			return false
		}
	}
	return true
}

// detectOCHorizAnsiSelection determines which horizontal option is highlighted
// by ANSI SGR styles. Returns (idx, true, false) when a single highlighted
// option is identified, (-1, false, true) when styles are ambiguous (fail
// closed), or (-1, false, false) when ANSI styles do not distinguish options.
func detectOCHorizAnsiSelection(rawLine, plainLine string, spans [][2]int) (sel int, found bool, ambiguous bool) {
	styles, hasAnsi := parseOCAnsiLineStyles(rawLine)
	if !hasAnsi || len(spans) < 2 {
		return -1, false, false
	}
	plainRunes := []rune(plainLine)
	optStyles := make([]ocAnsiCellStyle, len(spans))
	for i, sp := range spans {
		optStyles[i] = dominantOCSpanStyle(styles, plainRunes, sp[0], sp[1])
	}
	// Step 1: Explicit reverse video (SGR 7). If >= 2 buttons are reversed, fail
	// closed immediately. If 1 button is reversed, require all non-selected
	// buttons to share uniform bg and non-dim fg (no cross-channel conflict).
	revIdx := -1
	revCount := 0
	for i, st := range optStyles {
		if st.rev {
			revIdx = i
			revCount++
		}
	}
	if revCount >= 2 {
		return -1, false, true
	}
	if revCount == 1 {
		if !nonSelectedOCButtonsUniform(optStyles, revIdx) {
			return -1, false, true
		}
		return revIdx, true, false
	}

	// Step 2: Explicit background color distinction (only when no button uses SGR 7).
	bgCounts := make(map[string]int, len(optStyles))
	nonEmptyBgCount := 0
	nonEmptyBgIdx := -1
	for i, st := range optStyles {
		bgCounts[st.bg]++
		if st.bg != "" {
			nonEmptyBgCount++
			nonEmptyBgIdx = i
		}
	}
	if len(bgCounts) > 1 {
		if bgCounts[""] > 0 {
			if nonEmptyBgCount == 1 && nonSelectedOCButtonsUniform(optStyles, nonEmptyBgIdx) {
				return nonEmptyBgIdx, true, false
			}
			return -1, false, true
		}
		// All buttons carry an explicit bg (e.g. themed card bg + accent bg on focus).
		// Accept only when a single button has a unique bg and all others are uniform.
		if len(optStyles) >= 3 && len(bgCounts) == 2 {
			uniqueIdx := -1
			uniqueCount := 0
			for i, st := range optStyles {
				if bgCounts[st.bg] == 1 {
					uniqueIdx = i
					uniqueCount++
				}
			}
			if uniqueCount == 1 && nonSelectedOCButtonsUniform(optStyles, uniqueIdx) {
				return uniqueIdx, true, false
			}
		}
		return -1, false, true
	}

	// Step 3: Distinct non-dim foreground accent color (only when rev==0 and all
	// bg identical). Bold-only styling without reverse video or color distinction
	// is never accepted as focus.
	fgCounts := make(map[string]int, len(optStyles))
	for _, st := range optStyles {
		fgCounts[st.fg]++
	}
	if len(fgCounts) > 1 {
		if len(optStyles) >= 3 && len(fgCounts) == 2 {
			uniqueIdx := -1
			uniqueCount := 0
			for i, st := range optStyles {
				if fgCounts[st.fg] == 1 && !st.dim && st.fg != "" {
					uniqueIdx = i
					uniqueCount++
				}
			}
			if uniqueCount == 1 && nonSelectedOCButtonsUniform(optStyles, uniqueIdx) {
				return uniqueIdx, true, false
			}
		}
		return -1, false, true
	}
	return -1, false, false
}

// parseOpenCodeHorizontalMenu parses OpenCode 2.2.6+'s horizontal permission
// action bar (e.g. "Allow once   Always allow   Reject   ctrl+f fullscreen  ⇆ select  enter confirm").
func parseOpenCodeHorizontalMenu(rawScreen, plainScreen string) (*ParsedMenu, bool) {
	rawLines := strings.Split(strings.TrimRight(rawScreen, "\n"), "\n")
	plainLines := strings.Split(strings.TrimRight(plainScreen, "\n"), "\n")
	if len(plainLines) == 0 {
		return nil, false
	}
	end := len(plainLines)
	for end > 0 && strings.TrimSpace(plainLines[end-1]) == "" {
		end--
	}
	if end <= 0 {
		return nil, false
	}
	minRow := end - 15
	if minRow < 0 {
		minRow = 0
	}
	for rowIdx := end - 1; rowIdx >= minRow; rowIdx-- {
		plainLine := plainLines[rowIdx]
		if strings.TrimSpace(plainLine) == "" {
			continue
		}
		// Never match a stale OpenCode permission bar above an active OpenCode
		// input box ("╹▀") or below-bar conversation output.
		if strings.HasPrefix(strings.TrimLeft(plainLine, " \t"), "╹▀") {
			return nil, false
		}
		// Strip optional leading OpenCode left-bar ("  ┃  ") while keeping rune
		// offset into plainLine for ANSI span mapping.
		barMatch := ocLeftBarStripRe.FindStringIndex(plainLine)
		contentStartByte := 0
		if barMatch != nil {
			contentStartByte = barMatch[1]
		}
		rest := plainLine[contentStartByte:]
		hasRowHint := ocHorizHintCueRe.MatchString(rest)
		optSeg := rest
		if hloc := ocHorizHintTailRe.FindStringIndex(rest); hloc != nil {
			optSeg = rest[:hloc[0]]
		}
		leadTrim := len(optSeg) - len(strings.TrimLeft(optSeg, " \t"))
		trimmedOptSeg := strings.TrimSpace(optSeg)
		if trimmedOptSeg == "" {
			continue
		}
		// Split horizontal buttons by 2+ spaces, recording rune spans in plainLine.
		type candOpt struct {
			rawLabel string
			label    string
			span     [2]int
		}
		sepLocs := ocMultiSpaceRe.FindAllStringIndex(trimmedOptSeg, -1)
		var cands []candOpt
		pos := 0
		baseByte := contentStartByte + leadTrim
		addPart := func(s, e int) {
			tok := strings.TrimSpace(trimmedOptSeg[s:e])
			if tok == "" {
				return
			}
			lbl := normMenuText(tok)
			startRune := utf8.RuneCountInString(plainLine[:baseByte+s])
			endRune := utf8.RuneCountInString(plainLine[:baseByte+e])
			cands = append(cands, candOpt{
				rawLabel: tok,
				label:    lbl,
				span:     [2]int{startRune, endRune},
			})
		}
		for _, loc := range sepLocs {
			addPart(pos, loc[0])
			pos = loc[1]
		}
		addPart(pos, len(trimmedOptSeg))
		if len(cands) < 2 || len(cands) > 4 {
			continue
		}
		actionHits := 0
		for _, c := range cands {
			if ocActionLabelRe.MatchString(c.label) {
				actionHits++
			}
		}
		if actionHits < 2 {
			continue
		}
		// Reject stale scrollback horizontal bars buried under non-chrome output
		// or followed by a newer (possibly incomplete) OpenCode permission card.
		// Within the same card, below the button bar we allow at most:
		//   - optional 1 standalone key-hint row (only when the button row itself
		//     lacked hints, and never when the line is a path like "~/enter confirm");
		//   - [0..1 blank sidebar row "  ┃"] + [exactly 1 valid path footer line];
		// and NO dangling empty "  ┃" without a path footer, NO non-path output
		// (e.g. "exit code 0"), and NOTHING non-blank after the path footer or a
		// true blank line.
		blankSidebarRows := 0
		sawTrueBlank := false
		sawPathFooter := false
		sawBelowHintLine := false
		for k := rowIdx + 1; k < end; k++ {
			rawBelow := plainLines[k]
			bk := strings.TrimSpace(rawBelow)
			if bk == "" {
				sawTrueBlank = true
				continue
			}
			if sawTrueBlank || sawPathFooter {
				return nil, false
			}
			if ocPermHeaderRe.MatchString(rawBelow) {
				return nil, false
			}
			hasLeftBar := ocLeftBarStripRe.MatchString(rawBelow)
			inner := bk
			if hasLeftBar {
				inner = strings.TrimSpace(ocLeftBarStripRe.ReplaceAllString(rawBelow, ""))
			}
			if hasLeftBar && inner == "" {
				blankSidebarRows++
				if blankSidebarRows > 1 {
					return nil, false
				}
				continue
			}
			if strings.HasPrefix(inner, "$ ") || strings.HasPrefix(inner, "╹▀") ||
				strings.HasPrefix(inner, "✓ ") || strings.HasPrefix(inner, "✗ ") ||
				isMenuTurnBoundary(rawBelow) || isMenuTurnBoundary(inner) {
				return nil, false
			}
			if isOpenCodePathFooter(inner) {
				sawPathFooter = true
				continue
			}
			if IsDecorativeLine(rawBelow) {
				continue
			}
			if !hasRowHint && !sawBelowHintLine && blankSidebarRows == 0 && (ocHorizHintCueRe.MatchString(bk) || ocHorizHintCueRe.MatchString(inner)) {
				sawBelowHintLine = true
				continue
			}
			return nil, false
		}
		if blankSidebarRows > 0 && !sawPathFooter {
			return nil, false
		}
		// Require OpenCode permission context: key hints on/below the row
		// (excluding path footer rows like "~/enter confirm") OR "Permission
		// required" header within 30 lines above.
		hasBelowHint := hasRowHint || sawBelowHintLine
		hasPermHeader := false
		permHeaderIdx := -1
		hdrMin := rowIdx - 30
		if hdrMin < 0 {
			hdrMin = 0
		}
		for k := rowIdx - 1; k >= hdrMin; k-- {
			if strings.HasPrefix(strings.TrimLeft(plainLines[k], " \t"), "╹▀") {
				break
			}
			if ocPermHeaderRe.MatchString(plainLines[k]) {
				hasPermHeader = true
				permHeaderIdx = k
				break
			}
		}
		if !hasBelowHint && !hasPermHeader {
			continue
		}
		// Horizontal button focus MUST be determined by a unique explicit ANSI
		// SGR highlight (never plain-text "[Reject]" brackets or a default of 0).
		spans := make([][2]int, len(cands))
		for i, c := range cands {
			spans[i] = c.span
		}
		selIdx := -1
		if rowIdx < len(rawLines) {
			if idx, ok, ambig := detectOCHorizAnsiSelection(rawLines[rowIdx], plainLine, spans); ambig || !ok {
				return nil, false
			} else {
				selIdx = idx
			}
		}
		if selIdx < 0 {
			return nil, false
		}
		opts := make([]MenuOption, len(cands))
		for i, c := range cands {
			opts[i] = MenuOption{
				Target:       c.label,
				Label:        c.label,
				WrappedLabel: c.label,
				Selected:     i == selIdx,
			}
		}
		subj := ""
		if rowIdx > 0 {
			if permHeaderIdx >= 0 {
				parts := make([]string, 0, rowIdx-permHeaderIdx)
				for i := permHeaderIdx; i < rowIdx; i++ {
					if t := strings.TrimSpace(ocLeftBarStripRe.ReplaceAllString(plainLines[i], "")); t != "" {
						parts = append(parts, t)
					}
				}
				subj = strings.Join(parts, "\n")
			} else {
				strippedAbove := make([]string, rowIdx)
				for i := 0; i < rowIdx; i++ {
					strippedAbove[i] = ocLeftBarStripRe.ReplaceAllString(plainLines[i], "")
				}
				subj = menuSubjectFromLines(menuPromptSubjectSlice(strippedAbove, rowIdx))
			}
		}
		return &ParsedMenu{
			Kind:     "opencode_horizontal",
			Options:  opts,
			Selected: selIdx,
			MenuTop:  rowIdx,
			Subject:  subj,
		}, true
	}
	return nil, false
}

var ocFooterTokenRe = regexp.MustCompile(`(?i)^(?:↑↓|↓↑|⇆|←→|tab|space|enter|esc|ctrl\+[a-z0-9])\s+(?:select|submit|confirm|dismiss|cancel|toggle|switch|fullscreen|navigate|choose|next|continue|back)(?:\s+\w+)?$`)

func isOpenCodeKeyHintFooter(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" || strings.Contains(t, "❯") {
		return false
	}
	parts := ocMultiSpaceRe.Split(t, -1)
	if len(parts) == 0 {
		return false
	}
	hasSubmitOrEsc := false
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !ocFooterTokenRe.MatchString(p) {
			return false
		}
		low := strings.ToLower(p)
		if strings.HasPrefix(low, "enter ") || strings.HasPrefix(low, "esc ") {
			hasSubmitOrEsc = true
		}
	}
	return hasSubmitOrEsc
}

// extractOpenCodeBottomSidebarCard extracts ONLY the bottommost contiguous
// ┃/│-prefixed OpenCode card block at the foot of lines (skipping trailing
// pure-whitespace lines). If a blank non-┃ gap separates an earlier card from
// a newly-starting ┃ card at the bottom, ONLY the bottom card is returned so a
// stale earlier dialog can never mask an incomplete new card.
func extractOpenCodeBottomSidebarCard(lines []string) ([]string, bool) {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if end == 0 || !ocLeftBarStripRe.MatchString(lines[end-1]) {
		return nil, false
	}
	start := end - 1
	for start > 0 && ocLeftBarStripRe.MatchString(lines[start-1]) {
		start--
	}
	block := make([]string, end-start)
	for i := start; i < end; i++ {
		block[i-start] = ocLeftBarStripRe.ReplaceAllString(lines[i], "")
	}
	return block, true
}

func isOpenCodeStandardEscFooter(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	switch low {
	case "esc to cancel", "enter to confirm · esc to cancel", "enter to select · esc to cancel":
		return true
	default:
		return false
	}
}

func isOpenCodeSidebarPathLine(s string) bool {
	return strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "/")
}

// parseOpenCodeNumberedMenu parses an OpenCode numbered question/choice menu,
// supporting OpenCode's left sidebar ("  ┃  "), compact key-hint footer
// ("↑↓ select  enter submit  esc dismiss"), and optional trailing single path
// footer line ("~/proj") while keeping missing-footer, dangling blank sidebar
// lines, extra lines below the footer, duplicate footers, and trailing new-card
// "┃" boundaries strictly fail-closed.
func parseOpenCodeNumberedMenu(lines []string, requireFooter bool) (*ParsedMenu, bool) {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if end == 0 {
		return nil, false
	}
	if block, hasSidebar := extractOpenCodeBottomSidebarCard(lines[:end]); hasSidebar {
		bEnd := len(block)
		// Never swallow a dangling empty "  ┃" below a card without a path footer.
		if bEnd == 0 || strings.TrimSpace(block[bEnd-1]) == "" {
			return nil, false
		}
		if strings.HasPrefix(strings.TrimLeft(block[bEnd-1], " \t"), "╹▀") {
			return nil, false
		}
		// Below the key-hint footer, allow ONLY [at most 1 blank ┃ line] +
		// [at most 1 path line whose trimmed content starts with ~/ or /].
		if isOpenCodeSidebarPathLine(strings.TrimSpace(block[bEnd-1])) {
			bEnd--
			if bEnd > 0 && strings.TrimSpace(block[bEnd-1]) == "" {
				bEnd--
			}
			if bEnd == 0 || strings.TrimSpace(block[bEnd-1]) == "" {
				return nil, false
			}
		}
		// The line immediately at bEnd-1 MUST be a valid OpenCode footer (rejects
		// any extra non-empty ┃ line below the footer such as "┃  ───────────").
		footerTrim := strings.TrimSpace(block[bEnd-1])
		isKeyHint := isOpenCodeKeyHintFooter(footerTrim)
		if !isKeyHint && !isOpenCodeStandardEscFooter(footerTrim) {
			return nil, false
		}
		// Reject stacked footers anywhere between the last numbered option and
		// bEnd-1 (including "Footer -> Rule -> Footer" with a decorative divider
		// between two footer lines).
		lastOptIdx := -1
		for i := bEnd - 2; i >= 0; i-- {
			if menuNumberedRowRe.MatchString(block[i]) {
				lastOptIdx = i
				break
			}
		}
		if lastOptIdx < 0 {
			return nil, false
		}
		for i := lastOptIdx + 1; i < bEnd-1; i++ {
			midTrim := strings.TrimSpace(block[i])
			if midTrim == "" {
				continue
			}
			if isOpenCodeKeyHintFooter(midTrim) || isOpenCodeStandardEscFooter(midTrim) || isStrictMenuKeyHintLine(midTrim) {
				return nil, false
			}
		}
		work := append([]string(nil), block[:bEnd]...)
		rawFooter := footerTrim
		if isKeyHint {
			work[bEnd-1] = "Enter to select · Esc to cancel"
		}
		m, ok := parseNumberedChoiceMenuAt(work, false, false, false, true, true)
		if !ok || m == nil {
			return nil, false
		}
		m.Footer = rawFooter
		return m, true
	}
	// Sidebarless OpenCode numbered menu: reject stacked footers between the
	// last numbered option and the matched footer line, and preserve rawFooter
	// when the bottom line is an OpenCode key-hint footer (e.g. "enter select").
	work := append([]string(nil), lines[:end]...)
	rawFooter := ""
	footerIdx := -1
	if t := strings.TrimSpace(work[end-1]); isOpenCodeKeyHintFooter(t) {
		rawFooter = t
		footerIdx = end - 1
		work[end-1] = "Enter to select · Esc to cancel"
	} else if isOpenCodeStandardEscFooter(t) || isStrictMenuKeyHintLine(t) {
		footerIdx = end - 1
	}
	if footerIdx > 0 {
		lastOptIdx := -1
		for i := footerIdx - 1; i >= 0; i-- {
			if menuNumberedRowRe.MatchString(work[i]) {
				lastOptIdx = i
				break
			}
		}
		if lastOptIdx >= 0 {
			for i := lastOptIdx + 1; i < footerIdx; i++ {
				midTrim := strings.TrimSpace(work[i])
				if midTrim == "" {
					continue
				}
				if isOpenCodeKeyHintFooter(midTrim) || isOpenCodeStandardEscFooter(midTrim) || isStrictMenuKeyHintLine(midTrim) {
					return nil, false
				}
			}
		}
	}
	m, ok := parseNumberedChoiceMenuAt(work, false, false, false, true, requireFooter)
	if !ok || m == nil {
		return nil, false
	}
	if rawFooter != "" {
		m.Footer = rawFooter
	}
	return m, true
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

func menuOptionsNonContiguous(opts []MenuOption) bool {
	prevNum := 0
	for _, o := range opts {
		if o.IsSubmit || o.Number == 0 {
			continue
		}
		if prevNum == 0 {
			if o.Number > 1 {
				return true
			}
		} else if o.Number != prevNum+1 {
			return true
		}
		prevNum = o.Number
	}
	return false
}

func semanticOptionsNonContiguous(opts []PromptOption) bool {
	prevNum := 0
	for _, o := range opts {
		if o.IsSubmit || o.Number == 0 {
			continue
		}
		if prevNum == 0 {
			if o.Number > 1 {
				return true
			}
		} else if o.Number != prevNum+1 {
			return true
		}
		prevNum = o.Number
	}
	return false
}

func menuOptionsContiguousBetween(opts []MenuOption, a, b int) bool {
	if a > b {
		a, b = b, a
	}
	if a < 0 || b >= len(opts) {
		return false
	}
	for k := a; k <= b; k++ {
		if opts[k].IsSubmit || opts[k].Number <= 0 {
			return false
		}
		if k > a && opts[k].Number != opts[k-1].Number+1 {
			return false
		}
	}
	return true
}

func optionWrappedLabel(opt MenuOption) string {
	if opt.WrappedLabel != "" {
		return opt.WrappedLabel
	}
	return opt.Label
}

func sameWrappedChoice(wantChoice string, opt MenuOption, allowNumPrefix bool) bool {
	wantChoice = strings.TrimSpace(wantChoice)
	if wantChoice == "" || strings.ContainsRune(wantChoice, '\t') || strings.ContainsRune(opt.Target, '\t') {
		return false
	}
	if wantChoice == opt.Label {
		return true
	}
	wrapped := optionWrappedLabel(opt)
	if sameWrappedText(wantChoice, wrapped) {
		return true
	}
	if allowNumPrefix && opt.Number > 0 {
		prefix := strconv.Itoa(opt.Number) + ". "
		if stripped, ok := strings.CutPrefix(wantChoice, prefix); ok && strings.TrimSpace(stripped) != "" {
			st := strings.TrimSpace(stripped)
			return st == opt.Label || sameWrappedText(st, wrapped)
		}
	}
	return false
}

func sameWrappedTarget(wantTarget string, opt MenuOption) bool {
	wantTarget = strings.TrimSpace(wantTarget)
	if wantTarget == "" || strings.ContainsRune(wantTarget, '\t') || strings.ContainsRune(opt.Target, '\t') {
		return false
	}
	wantNumStr, wantLabel, hasDot := strings.Cut(wantTarget, ". ")
	if !hasDot || wantNumStr == "" || wantLabel == "" {
		return false
	}
	wantNum, err := strconv.Atoi(wantNumStr)
	if err != nil || wantNum != opt.Number {
		return false
	}
	return sameWrappedText(wantLabel, optionWrappedLabel(opt))
}

// ResolveMenuEnterTarget is the fail-closed pre-key resolver for menu Enter
// replies. For any key sequence containing Enter, it refuses (returning
// ErrMenuUnreadable) unless:
//  1. A recognized menu with a highlighted cursor option is parsed from screen.
//  2. The requested keys cleanly resolve to an in-bounds, non-empty, untruncated
//     target (on non-Codex scrolled/gapped menus arrow+Enter is refused; on
//     partial Codex menus arrow+Enter is allowed only when every row between
//     the cursor and target is visible and contiguous and the target option is
//     completely visible).
//  3. When wantChoice is provided by the frontend (required for OpenCode
//     horizontal bars where plain-text digests do not capture ANSI focus), its
//     option name matches the resolved target option name.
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
	isCodex := strings.EqualFold(strings.TrimSpace(agent), "codex")
	if len(keys) > 1 && !isCodex && (m.Scrolled || menuOptionsNonContiguous(m.Options)) {
		// Scrolled/gapped menus must be navigated step-by-step before sending
		// standalone Enter so arrow offsets can never land on a different row.
		return "", ErrMenuUnreadable
	}
	idx := m.Selected
	for _, k := range keys[:len(keys)-1] {
		if m.Kind == "opencode_horizontal" {
			switch k {
			case "right", "Right":
				idx++
			case "left", "Left":
				idx--
			default:
				return "", ErrMenuUnreadable
			}
			continue
		}
		switch k {
		case "down", "Down":
			idx++
		case "up", "Up":
			idx--
		default:
			return "", ErrMenuUnreadable
		}
		if idx < 0 || idx >= len(m.Options) {
			return "", ErrMenuUnreadable
		}
	}
	if idx < 0 || idx >= len(m.Options) {
		return "", ErrMenuUnreadable
	}
	if m.Options[idx].Truncated {
		return "", ErrMenuUnreadable
	}
	if len(keys) > 1 && isCodex && (m.Scrolled || menuOptionsNonContiguous(m.Options)) {
		if !menuOptionsContiguousBetween(m.Options, m.Selected, idx) {
			return "", ErrMenuUnreadable
		}
	}
	target := strings.TrimSpace(m.Options[idx].Target)
	if target == "" {
		return "", ErrMenuUnreadable
	}
	if m.Kind == "opencode_horizontal" {
		if strings.TrimSpace(wantChoice) == "" {
			return "", ErrMenuUnreadable
		}
		if !MenuChoiceMatchesTarget(wantChoice, target) {
			return "", ErrMenuChanged
		}
		return target, nil
	}
	if strings.TrimSpace(wantChoice) != "" {
		if isCodex {
			if !sameWrappedChoice(wantChoice, m.Options[idx], true) {
				return "", ErrMenuUnreadable
			}
		} else if !MenuChoiceMatchesTarget(wantChoice, target) && !digitChoiceMatchesOptionInList(wantChoice, idx, digitMatchOptsFromMenu(m)) {
			return "", ErrMenuUnreadable
		}
	}
	return target, nil
}

// KeysHaveDigit reports whether any key in keys is an ASCII digit ("0"-"9").
func KeysHaveDigit(keys []string) bool {
	for _, k := range keys {
		if len(k) == 1 && k[0] >= '0' && k[0] <= '9' {
			return true
		}
	}
	return false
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

func isMenuOwnInputLabel(label string) bool {
	s := strings.TrimSpace(menuCheckboxRe.ReplaceAllString(strings.TrimSpace(label), ""))
	return semOwnTypeRe.MatchString(s)
}

func isParsedMenuOwnOption(m *ParsedMenu, idx int) bool {
	if m == nil || idx < 0 || idx >= len(m.Options) {
		return false
	}
	opt := m.Options[idx]
	if m.OwnNumber > 0 && opt.Number == m.OwnNumber {
		return true
	}
	return isMenuOwnInputLabel(opt.Label)
}

func isSemanticOwnOption(sem *PromptSemantic, idx int) bool {
	if sem == nil || idx < 0 || idx >= len(sem.Options) {
		return false
	}
	opt := sem.Options[idx]
	if sem.OwnNumber > 0 && opt.Number == sem.OwnNumber {
		return true
	}
	return semOwnTypeRe.MatchString(opt.Label)
}

func stripMenuWhitespace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// isSoftWrapNewline reports whether s[idx] is a '\n' that could have been
// introduced by terminal soft-wrapping (not a blank line '\n\n' and not
// followed by leading indentation on the next line).
func isSoftWrapNewline(s string, idx int) bool {
	if idx <= 0 || idx >= len(s)-1 || s[idx] != '\n' {
		return false
	}
	if s[idx-1] == '\n' || s[idx+1] == '\n' {
		return false
	}
	if s[idx+1] == ' ' || s[idx+1] == '\t' {
		return false
	}
	return true
}

// sameWrappedText reports whether two multi-line texts (prompt subjects or
// wrapped option labels) represent the same text up to terminal line-wrap
// differences: a soft-wrap '\n' in one string may match a single ASCII space
// ' ' or "" (mid-word/CJK soft-wrap) in the other. Blank lines, leading
// indentation, and whitespace inside a single line (multiple spaces, tabs, or
// spaces with no wrap break) must match strictly.
func sameWrappedText(a, b string) bool {
	if a == b {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	type pair struct{ i, j int }
	const maxStates = 20000
	visited := make(map[pair]struct{}, 64)
	stack := []pair{{0, 0}}
	for len(stack) > 0 {
		if len(visited) >= maxStates {
			return false
		}
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		i, j := cur.i, cur.j
		for i < len(a) && j < len(b) && a[i] != '\n' && b[j] != '\n' {
			if a[i] != b[j] {
				break
			}
			i++
			j++
		}
		if i == len(a) && j == len(b) {
			return true
		}
		p := pair{i, j}
		if _, seen := visited[p]; seen {
			continue
		}
		visited[p] = struct{}{}
		if i < len(a) && j < len(b) && a[i] == '\n' && b[j] == '\n' {
			// Both sides have a line break here; match directly so "\n beta"
			// cannot match "\nbeta" by skipping one newline and consuming a
			// space with the other.
			stack = append(stack, pair{i + 1, j + 1})
			continue
		}
		if i < len(a) && j < len(b) && a[i] == b[j] {
			stack = append(stack, pair{i + 1, j + 1})
		}
		if isSoftWrapNewline(a, i) {
			stack = append(stack, pair{i + 1, j})
			if j < len(b) && b[j] == ' ' {
				stack = append(stack, pair{i + 1, j + 1})
			}
		}
		if isSoftWrapNewline(b, j) {
			stack = append(stack, pair{i, j + 1})
			if i < len(a) && a[i] == ' ' {
				stack = append(stack, pair{i + 1, j + 1})
			}
		}
	}
	return false
}

// MenuPromptSameFor reports whether initialScreen and liveScreen still show
// the same prompt subject (and Claude semantic ContentHash when applicable).
func MenuPromptSameFor(agent, initialScreen, liveScreen string) bool {
	initMenu, ok1 := ParseChoiceMenuFor(agent, initialScreen)
	liveMenu, ok2 := ParseChoiceMenuFor(agent, liveScreen)
	if !ok1 || !ok2 {
		return false
	}
	return menuPromptSame(agent, initialScreen, initMenu, liveScreen, liveMenu, false)
}

func samePromptTabAnswered(a, b []PromptTab) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Answered != b[i].Answered {
			return false
		}
	}
	return true
}

func menuCheckedStateSame(a, b *ParsedMenu) bool {
	if a == nil || b == nil {
		return false
	}
	var ac, bc []struct {
		num     int
		checked bool
	}
	for _, o := range a.Options {
		if o.Checkbox {
			ac = append(ac, struct {
				num     int
				checked bool
			}{num: o.Number, checked: o.Checked})
		}
	}
	for _, o := range b.Options {
		if o.Checkbox {
			bc = append(bc, struct {
				num     int
				checked bool
			}{num: o.Number, checked: o.Checked})
		}
	}
	if len(ac) == 0 && len(bc) == 0 {
		return true
	}
	if len(ac) != len(bc) {
		return false
	}
	for i := range ac {
		if ac[i] != bc[i] {
			return false
		}
	}
	return true
}

// sameWrappedOwnRows compares two visual line slices of a confirmed own-answer
// draft row: every intra-line rune must match verbatim, tolerating 0 or 1 space
// ONLY at visual line-wrap seams so cursor-width line reflow never causes false
// ErrPromptChanged while any genuine character or mid-line space change still fails.
func sameWrappedOwnRows(a, b []string) bool {
	clean := func(xs []string) [][]rune {
		out := make([][]rune, 0, len(xs))
		for _, s := range xs {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, []rune(t))
			}
		}
		return out
	}
	la, lb := clean(a), clean(b)
	if len(la) == 0 || len(lb) == 0 {
		return len(la) == 0 && len(lb) == 0
	}
	ai, ak, bi, bk := 0, 0, 0, 0
	aSeam, bSeam := false, false
	for ai < len(la) && bi < len(lb) {
		if la[ai][ak] == lb[bi][bk] {
			ak++
			bk++
			aSeam = false
			bSeam = false
		} else if aSeam && lb[bi][bk] == ' ' {
			bk++
			aSeam = false
		} else if bSeam && la[ai][ak] == ' ' {
			ak++
			bSeam = false
		} else {
			return false
		}
		if ak >= len(la[ai]) {
			ai++
			ak = 0
			aSeam = ai < len(la)
		}
		if bk >= len(lb[bi]) {
			bi++
			bk = 0
			bSeam = bi < len(lb)
		}
	}
	return ai == len(la) && bi == len(lb)
}

// sameSemanticPromptWithOwnWrap reports whether prev and next represent the
// exact same Claude AskUserQuestion prompt when moving the cursor onto or off
// the confirmed own-answer draft row reflows its wrapped lines (including
// 2.1.340+ single-select/tabs where only the frame with cursor on the own row
// confirms OwnNumber from the screen alone).
func sameSemanticPromptWithOwnWrap(prev, next *PromptSemantic) bool {
	if prev == nil || next == nil || prev.Kind != PromptKindClaudeAsk || next.Kind != PromptKindClaudeAsk {
		return false
	}
	ownNum := prev.OwnNumber
	if ownNum == 0 {
		ownNum = next.OwnNumber
	} else if next.OwnNumber != 0 && next.OwnNumber != ownNum {
		return false
	}
	if ownNum <= 0 {
		return false
	}
	if prev.HasSubmitTab != next.HasSubmitTab || prev.ToolName != next.ToolName ||
		prev.AgentType != next.AgentType || prev.Subject != next.Subject ||
		prev.HasCountdown != next.HasCountdown || prev.Question != next.Question ||
		len(prev.Tabs) != len(next.Tabs) || len(prev.Options) != len(next.Options) {
		return false
	}
	for i := range prev.Tabs {
		if prev.Tabs[i].Label != next.Tabs[i].Label {
			return false
		}
	}
	matchedOwn := false
	for i := range prev.Options {
		po, no := prev.Options[i], next.Options[i]
		if po.Number != no.Number || po.IsSubmit != no.IsSubmit || po.Checkbox != no.Checkbox || po.Scope != no.Scope {
			return false
		}
		if !po.IsSubmit && po.Number == ownNum {
			matchedOwn = true
			pRows := po.Rows
			if len(pRows) == 0 {
				pRows = []string{po.Label}
				if po.Description != "" {
					pRows = append(pRows, po.Description)
				}
			}
			nRows := no.Rows
			if len(nRows) == 0 {
				nRows = []string{no.Label}
				if no.Description != "" {
					nRows = append(nRows, no.Description)
				}
			}
			if !sameWrappedOwnRows(pRows, nRows) {
				return false
			}
			continue
		}
		if po.Label != no.Label || po.Description != no.Description {
			return false
		}
	}
	return matchedOwn
}

// SameSemanticPromptAcrossScroll reports whether prev and next represent the
// same Claude Code prompt when arrow navigation scrolls the visible option
// viewport (e.g. narrow AskUserQuestion single-select or multi-select menus)
// or reflows a confirmed own-answer draft row across cursor-width changes.
func SameSemanticPromptAcrossScroll(prev, next *PromptSemantic) bool {
	if prev == nil || next == nil || prev.Kind != next.Kind {
		return false
	}
	if prev.ContentHash == next.ContentHash {
		return true
	}
	if sameSemanticPromptWithOwnWrap(prev, next) {
		return true
	}
	if !prev.Scrolled && !next.Scrolled {
		return false
	}
	if prev.ToolName != next.ToolName || prev.AgentType != next.AgentType ||
		prev.Subject != next.Subject {
		return false
	}
	if len(prev.Tabs) > 0 && len(next.Tabs) > 0 {
		if !SamePromptTabSet(prev, next) || !samePromptTabAnswered(prev.Tabs, next.Tabs) {
			return false
		}
	}
	if prev.Question != "" && next.Question != "" && !sameWrappedText(prev.Question, next.Question) {
		return false
	}
	prevByNum := make(map[int]PromptOption, len(prev.Options))
	var prevSubmit *PromptOption
	for i := range prev.Options {
		o := prev.Options[i]
		if o.IsSubmit {
			cp := o
			prevSubmit = &cp
		} else if o.Number > 0 {
			prevByNum[o.Number] = o
		}
	}
	nextByNum := make(map[int]PromptOption, len(next.Options))
	var nextSubmit *PromptOption
	for i := range next.Options {
		o := next.Options[i]
		if o.IsSubmit {
			cp := o
			nextSubmit = &cp
		} else if o.Number > 0 {
			nextByNum[o.Number] = o
		}
	}
	overlap := 0
	sameKeySet := len(prevByNum) == len(nextByNum) && ((prevSubmit != nil) == (nextSubmit != nil))
	for num, po := range prevByNum {
		no, ok := nextByNum[num]
		if !ok {
			sameKeySet = false
			continue
		}
		overlap++
		if po.Label != no.Label || po.Checkbox != no.Checkbox || po.IsSubmit != no.IsSubmit {
			return false
		}
		if po.Description != no.Description && !sameWrappedText(po.Description, no.Description) {
			return false
		}
	}
	if prevSubmit != nil && nextSubmit != nil {
		overlap++
		if prevSubmit.Label != nextSubmit.Label {
			return false
		}
	}
	// Require at least one shared option across a 1-step viewport scroll, and
	// refuse if the exact same option numbers remained visible while ContentHash
	// changed (meaning prompt content itself changed rather than scrolling).
	if overlap == 0 || sameKeySet {
		return false
	}
	return true
}

func visibleCheckedMatches(prev, next *PromptSemantic, wantChecked []int, toggledNum int) bool {
	if prev == nil || next == nil {
		return false
	}
	wantSet := make(map[int]bool, len(wantChecked))
	for _, n := range wantChecked {
		wantSet[n] = true
	}
	prevVis := make(map[int]bool, len(prev.Options))
	for _, o := range prev.Options {
		if o.Checkbox && o.Number > 0 {
			prevVis[o.Number] = true
		}
	}
	toggledSeen := toggledNum == 0
	for _, o := range next.Options {
		if !o.Checkbox || o.Number <= 0 {
			continue
		}
		if o.Number == toggledNum {
			toggledSeen = true
			if o.Checked != wantSet[o.Number] {
				return false
			}
			continue
		}
		if prevVis[o.Number] && o.Checked != wantSet[o.Number] {
			return false
		}
	}
	return toggledSeen
}

func scrolledCursorMatchesStep(curSem, nextSem *PromptSemantic, dir string) bool {
	if curSem == nil || nextSem == nil ||
		curSem.SelectedIndex < 0 || curSem.SelectedIndex >= len(curSem.Options) ||
		nextSem.SelectedIndex < 0 || nextSem.SelectedIndex >= len(nextSem.Options) {
		return false
	}
	curOpt := curSem.Options[curSem.SelectedIndex]
	nextOpt := nextSem.Options[nextSem.SelectedIndex]
	switch dir {
	case "down":
		if curOpt.Number > 0 && nextOpt.Number == curOpt.Number+1 {
			return true
		}
		if !curOpt.IsSubmit && nextOpt.IsSubmit {
			return true
		}
		if curOpt.IsSubmit && nextOpt.Number > 0 {
			return true
		}
		if curOpt.Number > 0 && nextOpt.Number > curOpt.Number &&
			nextSem.SelectedIndex > 0 && nextSem.Options[nextSem.SelectedIndex-1].Number == curOpt.Number {
			return true
		}
	case "up":
		if curOpt.Number > 1 && nextOpt.Number == curOpt.Number-1 {
			return true
		}
		if curOpt.IsSubmit && !nextOpt.IsSubmit && nextOpt.Number > 0 {
			return true
		}
		if curOpt.Number > 0 && nextOpt.Number > 0 && nextOpt.Number < curOpt.Number &&
			nextSem.SelectedIndex+1 < len(nextSem.Options) && nextSem.Options[nextSem.SelectedIndex+1].Number == curOpt.Number {
			return true
		}
	}
	return false
}

func menuOptionLabelsSame(a, b []MenuOption) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Number != b[i].Number || a[i].Checkbox != b[i].Checkbox || a[i].IsSubmit != b[i].IsSubmit || a[i].Truncated != b[i].Truncated {
			return false
		}
		wa := optionWrappedLabel(a[i])
		wb := optionWrappedLabel(b[i])
		if wa == wb {
			continue
		}
		if !sameWrappedText(wa, wb) {
			return false
		}
	}
	return true
}

func codexScrolledOptionsOverlapSame(a, b []MenuOption) bool {
	byNum := make(map[int]MenuOption, len(a))
	for _, o := range a {
		if o.Number > 0 {
			byNum[o.Number] = o
		}
	}
	overlap := 0
	for _, o := range b {
		if o.Number <= 0 {
			continue
		}
		prev, ok := byNum[o.Number]
		if !ok {
			continue
		}
		overlap++
		if prev.Checkbox != o.Checkbox || prev.IsSubmit != o.IsSubmit {
			return false
		}
		if !prev.Truncated && !o.Truncated && !sameWrappedText(optionWrappedLabel(prev), optionWrappedLabel(o)) {
			return false
		}
	}
	return overlap > 0
}

// menuPromptSame verifies that initialScreen and liveScreen show the same
// prompt subject (command/question/tool/approval body) and compatible
// interaction state (checkbox selections and tab answered state, plus full
// StateHash when moved is false) so a re-read showing a different command or
// modified multi-select checkboxes is refused.
func menuPromptSame(agent, initialScreen string, initMenu *ParsedMenu, liveScreen string, liveMenu *ParsedMenu, moved bool) bool {
	ag := strings.ToLower(strings.TrimSpace(agent))
	if ag == "" || ag == "claude" {
		initSem, ok1 := ParseClaudePromptSemantic(initialScreen)
		liveSem, ok2 := ParseClaudePromptSemantic(liveScreen)
		if ok1 && ok2 {
			if initSem.Kind != liveSem.Kind {
				return false
			}
			if !moved {
				return initSem.ContentHash == liveSem.ContentHash && initSem.StateHash == liveSem.StateHash
			}
			if initSem.ContentHash != liveSem.ContentHash {
				if !SameSemanticPromptAcrossScroll(initSem, liveSem) {
					return false
				}
				return visibleCheckedMatches(initSem, liveSem, initSem.CheckedSet, 0)
			}
			return slices.Equal(initSem.CheckedSet, liveSem.CheckedSet) &&
				samePromptTabAnswered(initSem.Tabs, liveSem.Tabs)
		}
		if ok1 != ok2 {
			return false
		}
	}
	if initMenu == nil || liveMenu == nil || initMenu.Kind != liveMenu.Kind {
		return false
	}
	if !menuCheckedStateSame(initMenu, liveMenu) {
		return false
	}
	if !menuOptionLabelsSame(initMenu.Options, liveMenu.Options) {
		if !(moved && ag == "codex" && (initMenu.Scrolled || liveMenu.Scrolled) && codexScrolledOptionsOverlapSame(initMenu.Options, liveMenu.Options)) {
			return false
		}
	}
	return sameWrappedText(initMenu.Subject, liveMenu.Subject)
}

type digitMatchOpt struct {
	Label    string
	Target   string
	Checkbox bool
	Checked  bool
}

func digitMatchOptsFromMenu(m *ParsedMenu) []digitMatchOpt {
	if m == nil {
		return nil
	}
	out := make([]digitMatchOpt, len(m.Options))
	for i, o := range m.Options {
		out[i] = digitMatchOpt{
			Label:    o.Label,
			Target:   o.Target,
			Checkbox: o.Checkbox,
			Checked:  o.Checked,
		}
	}
	return out
}

func digitMatchOptsFromSemantic(sem *PromptSemantic) []digitMatchOpt {
	if sem == nil {
		return nil
	}
	out := make([]digitMatchOpt, len(sem.Options))
	for i, o := range sem.Options {
		out[i] = digitMatchOpt{
			Label:    o.Label,
			Target:   o.Target,
			Checkbox: o.Checkbox,
			Checked:  o.Checked,
		}
	}
	return out
}

func digitChoiceExtractCheckbox(wantNorm string, opt digitMatchOpt) (wantBase, gotBase string, ok bool) {
	gotNorm := normMenuText(opt.Label)
	if wantNorm == "" || gotNorm == "" {
		return "", "", false
	}
	if !opt.Checkbox {
		return wantNorm, gotNorm, true
	}
	wantBox := menuCheckboxRe.FindStringSubmatch(wantNorm)
	gotBox := menuCheckboxRe.FindStringSubmatch(gotNorm)
	if wantBox != nil {
		wantChecked := wantBox[1] != " "
		if wantChecked != opt.Checked {
			return "", "", false
		}
		wantNorm = normMenuText(menuCheckboxRe.ReplaceAllString(wantNorm, ""))
	}
	if gotBox != nil {
		gotNorm = normMenuText(menuCheckboxRe.ReplaceAllString(gotNorm, ""))
	}
	if wantNorm == "" || gotNorm == "" {
		return "", "", false
	}
	return wantNorm, gotNorm, true
}

func digitChoiceExactMatches(wantNorm string, opt digitMatchOpt) bool {
	wantBase, gotBase, ok := digitChoiceExtractCheckbox(wantNorm, opt)
	return ok && wantBase == gotBase
}

func digitChoiceCompactMatches(wantNorm string, opt digitMatchOpt) bool {
	wantBase, gotBase, ok := digitChoiceExtractCheckbox(wantNorm, opt)
	if !ok {
		return false
	}
	// Never confuse a leading numeric prefix followed by whitespace ("2. Canary")
	// with a token without whitespace ("2.Canary").
	if menuAnyNumPrefixRe.MatchString(wantBase) != menuAnyNumPrefixRe.MatchString(gotBase) {
		return false
	}
	wc := stripMenuWhitespace(wantBase)
	gc := stripMenuWhitespace(gotBase)
	return wc != "" && wc == gc
}

// digitChoiceMatchesOptionInList checks whether choice matches opts[targetIdx]
// on a single-digit reply:
//  1. Scope-qualified choices containing '\t' delegate to MenuTargetMatches.
//  2. Exact whitespace-normalized match (with checkbox prefix compatibility
//     ONLY when opts[targetIdx].Checkbox is true) succeeds immediately.
//  3. Whitespace-stripped soft-wrap tolerance is accepted ONLY when it does
//     not blur numeric-prefix boundaries ("2. Canary" vs "2.Canary") AND
//     matches opts[targetIdx] UNIQUELY across all options in opts (e.g. rejects
//     "New York" for "NewYork" when both exist in the same menu).
func digitChoiceMatchesOptionInList(choice string, targetIdx int, opts []digitMatchOpt) bool {
	if targetIdx < 0 || targetIdx >= len(opts) {
		return false
	}
	choice = strings.TrimSpace(choice)
	opt := opts[targetIdx]
	if choice == "" || strings.TrimSpace(opt.Label) == "" || strings.TrimSpace(opt.Target) == "" {
		return false
	}
	if strings.ContainsRune(choice, '\t') {
		return MenuTargetMatches(strings.TrimSpace(opt.Target), choice)
	}
	wantNorm := normMenuText(choice)
	if wantNorm == "" {
		return false
	}
	if digitChoiceExactMatches(wantNorm, opt) {
		return true
	}
	if !digitChoiceCompactMatches(wantNorm, opt) {
		return false
	}
	matches := 0
	for _, o := range opts {
		if digitChoiceExactMatches(wantNorm, o) || digitChoiceCompactMatches(wantNorm, o) {
			matches++
		}
	}
	return matches == 1
}

// digitChoiceMatchesOption is a single-option convenience wrapper used by tests.
func digitChoiceMatchesOption(choice, label, target string, checkbox, checked bool) bool {
	return digitChoiceMatchesOptionInList(choice, 0, []digitMatchOpt{{
		Label:    label,
		Target:   target,
		Checkbox: checkbox,
		Checked:  checked,
	}})
}

// digitTargetMatchesLiveOption verifies that liveMenu.Options[matchedIdx] still
// represents wantTarget, allowing agy/terminal soft-wrap reflow using the same
// unique compact-matching rule as ResolveMenuDigitTarget.
func digitTargetMatchesLiveOption(wantTarget string, liveMenu *ParsedMenu, matchedIdx int) bool {
	if liveMenu == nil || matchedIdx < 0 || matchedIdx >= len(liveMenu.Options) {
		return false
	}
	opt := liveMenu.Options[matchedIdx]
	if MenuTargetMatches(opt.Target, wantTarget) {
		return true
	}
	if strings.ContainsRune(wantTarget, '\t') || strings.ContainsRune(opt.Target, '\t') {
		return false
	}
	wantNumStr, wantLabel, hasDot := strings.Cut(strings.TrimSpace(wantTarget), ". ")
	if !hasDot || wantNumStr == "" || wantLabel == "" {
		return false
	}
	wantNum, err := strconv.Atoi(wantNumStr)
	if err != nil || wantNum != opt.Number {
		return false
	}
	return digitChoiceMatchesOptionInList(wantLabel, matchedIdx, digitMatchOptsFromMenu(liveMenu))
}

// ResolveMenuDigitTarget is the fail-closed pre-key resolver for single-digit
// menu replies ("1"-"9"). For any other key sequence, it returns ("", nil).
//
// When keys is a single digit ("1"-"9"), it refuses (returning ErrMenuUnreadable)
// unless:
//  1. wantChoice is non-empty (digit replies must identify the clicked option).
//  2. A recognized menu (or visible contiguous scrolled slice with menu
//     features) is parsed from screen, and the cursor is not on a free-text
//     "Type something" row.
//  3. The option's printed on-screen number (parsed from the row text, never
//     inferred from slice index + 1) matches digit, with no duplicate option
//     numbers.
//  4. The matched option has a non-empty canonical target and matches
//     wantChoice via digitChoiceMatchesOptionInList.
func ResolveMenuDigitTarget(agent, screen string, keys []string, wantChoice string) (string, error) {
	digit, ok := menuDigitKey(keys)
	if !ok {
		return "", nil
	}
	if strings.TrimSpace(wantChoice) == "" {
		return "", ErrMenuUnreadable
	}
	m, ok := parseChoiceMenuForDigit(agent, screen)
	if !ok || m == nil || len(m.Options) == 0 {
		return "", ErrMenuUnreadable
	}
	if isParsedMenuOwnOption(m, m.Selected) {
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
	if opt.Truncated {
		return "", ErrMenuUnreadable
	}
	target := strings.TrimSpace(opt.Target)
	if target == "" {
		return "", ErrMenuUnreadable
	}
	if strings.EqualFold(strings.TrimSpace(agent), "codex") {
		if !sameWrappedChoice(wantChoice, opt, false) {
			return "", ErrMenuUnreadable
		}
	} else if !digitChoiceMatchesOptionInList(wantChoice, matchedIdx, digitMatchOptsFromMenu(m)) {
		return "", ErrMenuUnreadable
	}
	return target, nil
}

// ResolveMenuDigitTargetFromScreen resolves the canonical target for a single
// digit key ("1"-"9") directly from an already digest-verified initial screen
// when a legacy gateway did not attach an explicit option target. It enforces
// the same structural checks as ResolveMenuDigitTarget (single digit, non-Devin
// numbered menu, cursor not on "Type something", unique printed option number).
func ResolveMenuDigitTargetFromScreen(agent, screen string, keys []string) (string, error) {
	digit, ok := menuDigitKey(keys)
	if !ok {
		return "", ErrMenuUnreadable
	}
	m, ok := parseChoiceMenuForDigit(agent, screen)
	if !ok || m == nil || len(m.Options) == 0 {
		return "", ErrMenuUnreadable
	}
	if isParsedMenuOwnOption(m, m.Selected) {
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
	if matchedIdx < 0 || m.Options[matchedIdx].Truncated {
		return "", ErrMenuUnreadable
	}
	target := strings.TrimSpace(m.Options[matchedIdx].Target)
	if target == "" {
		return "", ErrMenuUnreadable
	}
	return target, nil
}

// PressMenuDigitFor is the agent-aware pre-send verification gate for
// single-digit menu replies ("1"-"9"). Right before pressing the digit key, it
// re-reads the live screen and refuses unless:
//   - The live screen still shows the SAME prompt subject as initialScreen
//     (and for Claude semantic prompts, the same Kind, ContentHash, and
//     StateHash);
//   - The cursor did not move (and is not on a free-text "Type something" or
//     Submit/Next row);
//   - The printed digit option still uniquely matches wantTarget (tolerating
//     soft-wrap reflow via digitTargetMatchesLiveOption).
func PressMenuDigitFor(
	ctx context.Context,
	agent string,
	initialScreen string,
	keys []string,
	wantTarget string,
	readScreen func(context.Context) (string, error),
	sendDigit func(context.Context) error,
) error {
	digit, ok := menuDigitKey(keys)
	if strings.TrimSpace(wantTarget) == "" || !ok || strings.TrimSpace(initialScreen) == "" {
		return ErrMenuUnreadable
	}
	initMenu, initOK := parseChoiceMenuForDigit(agent, initialScreen)
	if !initOK || initMenu == nil || initMenu.Selected < 0 || initMenu.Selected >= len(initMenu.Options) {
		return ErrMenuUnreadable
	}
	if isParsedMenuOwnOption(initMenu, initMenu.Selected) || initMenu.Options[initMenu.Selected].IsSubmit {
		return ErrMenuUnreadable
	}
	live, err := readScreen(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(live) == "" {
		return ErrMenuUnreadable
	}
	liveMenu, liveOK := parseChoiceMenuForDigit(agent, live)
	if !liveOK || liveMenu == nil || liveMenu.Selected < 0 || liveMenu.Selected >= len(liveMenu.Options) {
		return ErrMenuUnreadable
	}
	if !menuPromptSame(agent, initialScreen, initMenu, live, liveMenu, false) {
		return ErrMenuChanged
	}
	ag := strings.ToLower(strings.TrimSpace(agent))
	if ag == "" || ag == "claude" {
		if initSem, ok1 := ParseClaudePromptSemantic(initialScreen); ok1 {
			liveSem, ok2 := ParseClaudePromptSemantic(live)
			if !ok2 || liveSem.Kind != initSem.Kind || liveSem.ContentHash != initSem.ContentHash || liveSem.StateHash != initSem.StateHash {
				return ErrMenuChanged
			}
		}
	}
	liveSel := liveMenu.Options[liveMenu.Selected]
	initSel := initMenu.Options[initMenu.Selected]
	if isParsedMenuOwnOption(liveMenu, liveMenu.Selected) || liveSel.IsSubmit {
		return ErrMenuChanged
	}
	if liveMenu.Selected != initMenu.Selected || liveSel.Number != initSel.Number {
		return ErrMenuChanged
	}
	seen := make(map[int]bool, len(liveMenu.Options))
	matchedIdx := -1
	for i, opt := range liveMenu.Options {
		if opt.Number == 0 {
			continue
		}
		if opt.Number < 1 || opt.Number > 9 || seen[opt.Number] {
			return ErrMenuUnreadable
		}
		seen[opt.Number] = true
		if opt.Number == digit {
			matchedIdx = i
		}
	}
	if matchedIdx < 0 || liveMenu.Options[matchedIdx].Truncated {
		return ErrMenuUnreadable
	}
	if ag == "codex" {
		liveOpt := liveMenu.Options[matchedIdx]
		matched := liveOpt.Target == wantTarget || sameWrappedTarget(wantTarget, liveOpt)
		if !matched {
			for _, io := range initMenu.Options {
				if io.Number == liveOpt.Number && io.Target == wantTarget && sameWrappedText(optionWrappedLabel(io), optionWrappedLabel(liveOpt)) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return ErrMenuChanged
		}
	} else if !digitTargetMatchesLiveOption(wantTarget, liveMenu, matchedIdx) {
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
	if len(keys) > 1 && (m.Scrolled || menuOptionsNonContiguous(m.Options)) {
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
	if idx < 0 || idx >= len(m.Options) || m.Options[idx].Truncated {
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

// MenuTargetMatchesFor checks MenuTargetMatches and, for Antigravity numbered
// options, also tolerates whitespace differences caused by terminal soft-wrap
// reflow while keeping option numbers and non-whitespace text strict. Codex
// options are compared via wrap-preserving MenuSelectedSameFor instead.
func MenuTargetMatchesFor(agent, liveTarget, wantTarget string) bool {
	if MenuTargetMatches(liveTarget, wantTarget) {
		return true
	}
	ag := strings.ToLower(strings.TrimSpace(agent))
	if ag != "agy" {
		return false
	}
	if strings.ContainsRune(wantTarget, '\t') || strings.ContainsRune(liveTarget, '\t') {
		return false
	}
	wantNum, wantLabel, ok1 := strings.Cut(strings.TrimSpace(wantTarget), ". ")
	liveNum, liveLabel, ok2 := strings.Cut(strings.TrimSpace(liveTarget), ". ")
	if !ok1 || !ok2 || wantNum == "" || wantNum != liveNum {
		return false
	}
	ws := stripMenuWhitespace(wantLabel)
	ls := stripMenuWhitespace(liveLabel)
	return ws != "" && ws == ls
}

// MenuSelectedSameFor reports whether screenA and screenB highlight the same
// option (using wrap-point-only whitespace tolerance on WrappedLabel for Codex
// and MenuTargetMatchesFor otherwise).
func MenuSelectedSameFor(agent, screenA, screenB string) bool {
	mA, okA := ParseChoiceMenuFor(agent, screenA)
	mB, okB := ParseChoiceMenuFor(agent, screenB)
	if !okA || !okB || mA.Selected < 0 || mA.Selected >= len(mA.Options) ||
		mB.Selected < 0 || mB.Selected >= len(mB.Options) {
		return false
	}
	oA := mA.Options[mA.Selected]
	oB := mB.Options[mB.Selected]
	if strings.EqualFold(strings.TrimSpace(agent), "codex") {
		if oA.Number != oB.Number || oA.Checkbox != oB.Checkbox || oA.IsSubmit != oB.IsSubmit || oA.Truncated || oB.Truncated {
			return false
		}
		return sameWrappedText(optionWrappedLabel(oA), optionWrappedLabel(oB))
	}
	return MenuTargetMatchesFor(agent, oB.Target, oA.Target)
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
	return PressMenuEnterFor(ctx, "", "", wantTarget, moved, readScreen, sendEnter)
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
// ErrMenuChanged when the prompt subject changed (when initialScreen is
// provided) or the highlighted item's name/scope disagrees with wantTarget.
func PressMenuEnterFor(
	ctx context.Context,
	agent string,
	initialScreen string,
	wantTarget string,
	moved bool,
	readScreen func(context.Context) (string, error),
	sendEnter func(context.Context) error,
) error {
	var initMenu *ParsedMenu
	checkPrompt := strings.TrimSpace(initialScreen) != ""
	if checkPrompt {
		var ok bool
		initMenu, ok = ParseChoiceMenuFor(agent, initialScreen)
		if !ok {
			return ErrMenuUnreadable
		}
	}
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
			liveMenu, ok := ParseChoiceMenuFor(agent, live)
			if !ok || liveMenu.Selected < 0 || liveMenu.Selected >= len(liveMenu.Options) {
				return "", ErrMenuUnreadable
			}
			if checkPrompt && !menuPromptSame(agent, initialScreen, initMenu, live, liveMenu, moved) {
				return "", ErrMenuChanged
			}
			liveOpt := liveMenu.Options[liveMenu.Selected]
			if liveOpt.Truncated {
				return "", ErrMenuUnreadable
			}
			sel := liveOpt.Target
			ag := strings.ToLower(strings.TrimSpace(agent))
			if ag == "codex" {
				if sel == wantTarget || sameWrappedTarget(wantTarget, liveOpt) {
					return wantTarget, nil
				}
				if initMenu != nil {
					for _, io := range initMenu.Options {
						if io.Number == liveOpt.Number && io.Target == wantTarget && sameWrappedText(optionWrappedLabel(io), optionWrappedLabel(liveOpt)) {
							return wantTarget, nil
						}
					}
				}
				return "", ErrMenuChanged
			}
			if !MenuTargetMatches(sel, wantTarget) {
				if ag == "agy" && digitTargetMatchesLiveOption(wantTarget, liveMenu, liveMenu.Selected) {
					return wantTarget, nil
				}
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
	if len(keys) > 1 && (sem.Scrolled || semanticOptionsNonContiguous(sem.Options)) {
		// Scrolled/gapped menus must be navigated step-by-step before sending
		// standalone Enter so arrow offsets can never land on a different row.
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
	if strings.TrimSpace(wantChoice) != "" && !MenuChoiceMatchesTarget(wantChoice, target) &&
		!digitChoiceMatchesOptionInList(wantChoice, idx, digitMatchOptsFromSemantic(sem)) {
		return "", ErrMenuUnreadable
	}
	return target, nil
}

// ResolveSemanticDigitTarget resolves the expected menu target from an already
// parsed PromptSemantic for a single-digit reply ("1"-"9"). It requires a
// non-empty wantChoice, refuses when the cursor is on a free-text "Type
// something" row, matches the option by its printed on-screen number (never
// slice index + 1), rejects missing/duplicate numbers, and verifies wantChoice
// against the menu via digitChoiceMatchesOptionInList.
func ResolveSemanticDigitTarget(sem *PromptSemantic, keys []string, wantChoice string) (string, error) {
	digit, ok := menuDigitKey(keys)
	if !ok {
		return "", nil
	}
	if strings.TrimSpace(wantChoice) == "" {
		return "", ErrMenuUnreadable
	}
	if sem == nil || len(sem.Options) == 0 {
		return "", ErrMenuUnreadable
	}
	if isSemanticOwnOption(sem, sem.SelectedIndex) {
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
	if !digitChoiceMatchesOptionInList(wantChoice, matchedIdx, digitMatchOptsFromSemantic(sem)) {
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
		stepModeClearOwn
		stepModeClearOwnEnd
	)
	mode := stepModeTerminal
	wantIdx := curSem.SelectedIndex
	var wantChecked []int
	toggledNum := 0

	curOnOwn := isSemanticOwnOption(curSem, curSem.SelectedIndex)
	curOnSubmit := curSem.SelectedIndex >= 0 && curSem.SelectedIndex < len(curSem.Options) &&
		curSem.Options[curSem.SelectedIndex].IsSubmit

	_, isDigit := semanticKeyDigit(normKey)
	if isDigit && curOnOwn {
		return curSem, ErrPromptStateChanged
	}

	switch normKey {
	case "ctrl+e", "c-e":
		if !curOnOwn {
			return curSem, ErrPromptStateChanged
		}
		mode = stepModeClearOwnEnd
	case "ctrl+u", "c-u":
		if !curOnOwn {
			return curSem, ErrPromptStateChanged
		}
		mode = stepModeClearOwn
	case "down":
		canScrollDown := curSem.Scrolled && curSem.SelectedIndex >= 0 && curSem.SelectedIndex < len(curSem.Options) && curSem.Options[curSem.SelectedIndex].Number > 0
		if curSem.SelectedIndex+1 >= len(curSem.Options) && !canScrollDown {
			return curSem, ErrMenuUnreadable
		}
		mode = stepModeCursor
		wantIdx = curSem.SelectedIndex + 1
		wantChecked = curSem.CheckedSet
	case "up":
		canScrollUp := curSem.Scrolled && curSem.SelectedIndex == 0 && len(curSem.Options) > 0 && curSem.Options[0].Number > 1
		if curSem.SelectedIndex-1 < 0 && !canScrollUp {
			return curSem, ErrMenuUnreadable
		}
		mode = stepModeCursor
		wantIdx = curSem.SelectedIndex - 1
		wantChecked = curSem.CheckedSet
	case "space":
		if curSem.SelectedIndex >= 0 && curSem.SelectedIndex < len(curSem.Options) && curSem.Options[curSem.SelectedIndex].Checkbox && !curOnOwn {
			mode = stepModeToggle
			toggledNum = curSem.Options[curSem.SelectedIndex].Number
			wantChecked = toggleIntInSortedSet(curSem.CheckedSet, toggledNum)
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
					toggledNum = d
					wantChecked = toggleIntInSortedSet(curSem.CheckedSet, d)
					break
				}
			}
		}
	}

	// Re-check instance + live screen right before sending any committing key
	// (single-select digit, Esc) OR multi-select digit key: if the cursor moved
	// onto "Type something" or the prompt changed since initial verification,
	// sending a digit would type into the text box or act on the wrong prompt.
	if mode == stepModeTerminal || isDigit || mode == stepModeClearOwn || mode == stepModeClearOwnEnd {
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
		if isDigit && nowSem.SelectedIndex >= 0 && nowSem.SelectedIndex < len(nowSem.Options) {
			sel := nowSem.Options[nowSem.SelectedIndex]
			if isSemanticOwnOption(nowSem, nowSem.SelectedIndex) || sel.IsSubmit {
				return nowSem, ErrPromptStateChanged
			}
		}
		if (mode == stepModeClearOwn || mode == stepModeClearOwnEnd) && !isSemanticOwnOption(nowSem, nowSem.SelectedIndex) {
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
			if !SameSemanticPromptAcrossScroll(curSem, nextSem) {
				return nextSem, ErrPromptChanged
			}
			if nextSem.ContentHash == curSem.ContentHash || sameSemanticPromptWithOwnWrap(curSem, nextSem) {
				if nextSem.SelectedIndex == wantIdx && slices.Equal(nextSem.CheckedSet, wantChecked) {
					return nextSem, nil
				}
			} else if scrolledCursorMatchesStep(curSem, nextSem, normKey) && visibleCheckedMatches(curSem, nextSem, wantChecked, 0) {
				return nextSem, nil
			}
		case stepModeToggle:
			if !SameSemanticPromptAcrossScroll(curSem, nextSem) {
				return nextSem, ErrPromptChanged
			}
			if nextSem.ContentHash == curSem.ContentHash || sameSemanticPromptWithOwnWrap(curSem, nextSem) {
				if slices.Equal(nextSem.CheckedSet, wantChecked) {
					return nextSem, nil
				}
			} else if visibleCheckedMatches(curSem, nextSem, wantChecked, toggledNum) {
				return nextSem, nil
			}
		case stepModeTab:
			if !SamePromptTabSet(curSem, nextSem) {
				return nextSem, ErrPromptChanged
			}
			if nextSem.Kind != curSem.Kind || nextSem.Question != curSem.Question {
				return nextSem, nil
			}
		case stepModeClearOwnEnd:
			if !SameSemanticPromptExceptOwn(curSem, nextSem) {
				return nextSem, ErrPromptChanged
			}
			if nextSem.SelectedIndex == curSem.SelectedIndex &&
				isSemanticOwnOption(nextSem, nextSem.SelectedIndex) &&
				nextSem.OwnDraft == curSem.OwnDraft {
				return nextSem, nil
			}
		case stepModeClearOwn:
			if !SameSemanticPromptExceptOwn(curSem, nextSem) {
				return nextSem, ErrPromptChanged
			}
			if nextSem.SelectedIndex == curSem.SelectedIndex &&
				isSemanticOwnOption(nextSem, nextSem.SelectedIndex) {
				if nextSem.OwnDraft == "" && semOwnTypeRe.MatchString(nextSem.Options[nextSem.SelectedIndex].Label) {
					return nextSem, nil
				}
				if curSem.OwnDraft != "" && isStrictOwnDraftShorten(curSem.OwnDraft, nextSem.OwnDraft) {
					return nextSem, nil
				}
			}
		}
	}
	return lastSem, ErrStepNotApplied
}

func isOwnDraftCtrlE(k string) bool {
	l := strings.ToLower(strings.TrimSpace(k))
	return l == "ctrl+e" || l == "c-e"
}

func isOwnDraftCtrlU(k string) bool {
	l := strings.ToLower(strings.TrimSpace(k))
	return l == "ctrl+u" || l == "c-u"
}

// KeysHaveOwnDraftClear reports whether keys contain any own-answer draft clear
// key (ctrl+e / C-e or ctrl+u / C-u).
func KeysHaveOwnDraftClear(keys []string) bool {
	for _, k := range keys {
		if isOwnDraftCtrlE(k) || isOwnDraftCtrlU(k) {
			return true
		}
	}
	return false
}

// IsValidOwnDraftClearKeys reports whether keys form a valid own-answer draft
// clear sequence: at most one ctrl+e (C-e) first, followed by EXACTLY ONE
// ctrl+u (C-u), and no other keys. Standalone ctrl+e and multi-ctrl+u batches
// are rejected so the client re-reads and verifies strict prefix shortening
// after every single ctrl+u.
func IsValidOwnDraftClearKeys(keys []string) bool {
	if len(keys) == 1 {
		return isOwnDraftCtrlU(keys[0])
	}
	if len(keys) == 2 {
		return isOwnDraftCtrlE(keys[0]) && isOwnDraftCtrlU(keys[1])
	}
	return false
}

// ClaudeAskHasOwnDraft reports whether a parsed Claude AskUserQuestion screen
// currently has unsent draft text in its own-answer row (either confirmed from
// screen structure alone via OwnDraft, or detected against the AskUserQuestion
// session log when the last numbered non-Submit/non-Chat option is logCount+1
// with non-placeholder text).
func ClaudeAskHasOwnDraft(sem *PromptSemantic, toolName string, toolInput []byte) bool {
	if sem == nil || sem.Kind != PromptKindClaudeAsk {
		return false
	}
	if strings.TrimSpace(sem.OwnDraft) != "" {
		return true
	}
	if toolName != "AskUserQuestion" || len(toolInput) == 0 {
		return false
	}
	qs := extractAskToolQuestions(toolInput)
	if len(qs) == 0 {
		return false
	}
	var lastOpt *PromptOption
	for i := len(sem.Options) - 1; i >= 0; i-- {
		o := &sem.Options[i]
		if o.IsSubmit {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(o.Label), "Chat about this") && len(o.Rows) <= 1 && strings.TrimSpace(o.Description) == "" {
			continue
		}
		lastOpt = o
		break
	}
	if lastOpt == nil || lastOpt.Number < 2 {
		return false
	}
	if semOwnTypeRe.MatchString(strings.TrimSpace(lastOpt.Label)) && len(lastOpt.Rows) <= 1 && strings.TrimSpace(lastOpt.Description) == "" {
		return false
	}
	for _, q := range qs {
		if len(q.Options)+1 == lastOpt.Number {
			if sem.Question == "" || sameWrappedText(q.Question, sem.Question) || len(qs) == 1 {
				return true
			}
		}
	}
	return false
}

func isStrictOwnDraftShorten(prev, next string) bool {
	prev = strings.TrimSpace(prev)
	next = strings.TrimSpace(next)
	if prev == "" || next == "" {
		return false
	}
	pr := []rune(prev)
	nr := []rune(next)
	nonSpace := func(rs []rune) int {
		n := 0
		for _, r := range rs {
			if r != ' ' && r != '\t' {
				n++
			}
		}
		return n
	}
	if nonSpace(nr) >= nonSpace(pr) {
		return false
	}
	pi, ni := 0, 0
	for ni < len(nr) {
		if pi >= len(pr) {
			return false
		}
		if nr[ni] == pr[pi] {
			ni++
			pi++
			continue
		}
		if pr[pi] == ' ' {
			pi++
			continue
		}
		if nr[ni] == ' ' {
			ni++
			continue
		}
		return false
	}
	return true
}

// SameSemanticPromptExceptOwn reports whether a and b describe the same
// AskUserQuestion prompt (kind, tabs, question, and all non-own options and
// their checkbox ticks), ignoring changes to the own-answer row's draft text
// and its own checkbox state.
func SameSemanticPromptExceptOwn(a, b *PromptSemantic) bool {
	if a == nil || b == nil || a.Kind != b.Kind || a.HasSubmitTab != b.HasSubmitTab {
		return false
	}
	if len(a.Tabs) != len(b.Tabs) || a.Question != b.Question || len(a.Options) != len(b.Options) {
		return false
	}
	for i := range a.Tabs {
		if a.Tabs[i].Label != b.Tabs[i].Label {
			return false
		}
	}
	ownNum := a.OwnNumber
	if ownNum == 0 && a.SelectedIndex >= 0 && a.SelectedIndex < len(a.Options) {
		ownNum = a.Options[a.SelectedIndex].Number
	}
	for i := range a.Options {
		oa, ob := a.Options[i], b.Options[i]
		if oa.Number != ob.Number || oa.IsSubmit != ob.IsSubmit || oa.Checkbox != ob.Checkbox {
			return false
		}
		if ownNum > 0 && oa.Number == ownNum {
			continue
		}
		if oa.Label != ob.Label || oa.Description != ob.Description || oa.Checked != ob.Checked {
			return false
		}
	}
	return true
}
