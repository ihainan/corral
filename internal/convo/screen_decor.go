package convo

import (
	"regexp"
	"strconv"
	"strings"
)

// Unified decorative-line predicates for terminal screen parsers across Go
// packages (prompt_semantic.go, menu_enter.go, internal/web/convo_panel.go,
// internal/corrald/agent/screen_helpers.go, internal/web/notify_text.go).
//
// Policy: "lenient on decoration, strict on content".
// Decorative chrome (blank lines, horizontal divider rules, titled borders
// embedding a session name or heading, box-drawing borders, scroll indicators,
// and known key-hint lines) may appear before a dialog title or after a menu
// without causing the screen to be rejected. Any line that is neither
// decorative nor valid dialog content still fails recognition.
//
// Kept in exact semantic parity with web/src/terminal/screenDecor.ts.
// Note: prompt_semantic.go intentionally uses IsSolidRuleLine (excluding dashed
// ╌/┄/┈ dividers) for dialog header boundaries and input-box detection so inner
// dashed command/diff separators inside permission prompts do not split the
// header.

var (
	decorPureRuleRe           = regexp.MustCompile(`^[ \t]*[─━╌┄┈▔]{8,}[ \t]*$`)
	decorSolidPureRuleRe      = regexp.MustCompile(`^[ \t]*[─━▔]{8,}[ \t]*$`)
	decorUnindSolidPureRuleRe = regexp.MustCompile(`^ ?[─━▔]{8,}[ \t]*$`)
	decorDashedRuleRe         = regexp.MustCompile(`^[ \t]*[╌┄┈]{8,}[ \t]*$`)
	decorTitledRuleRe         = regexp.MustCompile(`^[ \t]*(?:[─━╌┄┈▔]{2,}.*[─━╌┄┈▔]|[─━╌┄┈▔].*[─━╌┄┈▔]{2,})[ \t]*$`)
	decorSolidTitledRe        = regexp.MustCompile(`^[ \t]*(?:[─━▔]{2,}.*[─━▔]|[─━▔].*[─━▔]{2,})[ \t]*$`)
	decorPureBoxLineRe        = regexp.MustCompile(`^[ \t]*[│┃╭╮╰╯┌┐└┘├┤┣┫─━╌┄┈▔][ \t│┃╭╮╰╯┌┐└┘├┤┣┫─━╌┄┈▔]*$`)
	decorFramedTitledRe       = regexp.MustCompile(`^[ \t]*[╭┌╰└├┣][─━╌┄┈▔]+.*[─━╌┄┈▔]+[╮┐╯┘┤┫][ \t]*$`)
	decorBoxTopRe             = regexp.MustCompile(`^[ \t]*[╭┌][─━]{4,}[╮┐][ \t]*$`)
	decorBoxTopTitledRe       = regexp.MustCompile(`^[ \t]*[╭┌][─━]+.*[─━]+[╮┐][ \t]*$`)
	decorBoxBotRe             = regexp.MustCompile(`^[ \t]*[╰└][─━]{4,}[╯┘][ \t]*$`)
	decorBoxBotTitledRe       = regexp.MustCompile(`^[ \t]*[╰└][─━]+.*[─━]+[╯┘][ \t]*$`)
	decorStripBarRe           = regexp.MustCompile(`^[ \t\x{00a0}]*│[ \t\x{00a0}]?`)
	decorScrollHintRe         = regexp.MustCompile(`(?i)^[↑↓][ \t\x{00a0}]+[0-9]+[ \t\x{00a0}]+more[ \t\x{00a0}]+lines?$`)
	decorVimPlanHintRe        = regexp.MustCompile(`(?i)^ctrl\+g to edit in Vim(?: [·•] \S.*)?$`)
	decorAskHintSegRe         = regexp.MustCompile(`(?i)^(?:shift\+tab to approve with this feedback|ctrl\+g to edit in Vim|Enter to (?:select|confirm|submit)|(?:[↑↓←→/]+|Tab/Arrow keys|Arrow keys)\s+to (?:navigate|switch)|Tab to (?:switch questions|amend)|Space to toggle|n to add notes|Esc to cancel)$`)
	decorAskNavCueRe          = regexp.MustCompile(`(?i)Enter to (?:select|confirm|submit)|to navigate|to switch|Space to toggle|Tab to switch questions`)
	decorHintSplitRe          = regexp.MustCompile(`\s*[·•]\s*`)
	decorNumberedOptChkRe     = regexp.MustCompile(`^\s*(?:[↑↓]\s*)?(?:❯)?(?:\s*[↑↓])?\s*\d{1,2}\.\s+`)
	decorCursorMenuRowRe      = regexp.MustCompile(`^[\s│|]*(?:[↑↓]\s*)?[❯›](?:\s*[↑↓])?\s*([1-9][0-9]?)[.)]\s+\S`)
	decorAnyMenuRowRe         = regexp.MustCompile(`^[\s│|]*(?:[↑↓]\s*)?(?:[❯›])?(?:\s*[↑↓])?\s*([1-9][0-9]?)[.)]\s+\S`)
	decorTurnBoundaryRe       = regexp.MustCompile(`^(?:● |⏺ |[❯›] )`)
	decorBgFooterRe           = regexp.MustCompile(`[0-9]+ background (?:task|agent|shell)s?|[0-9]+ local agents?|↓ to manage|ctrl\+o to expand|ctrl\+t to hide`)
	decorBgStatusRe           = regexp.MustCompile(`│.*(?:Ctx |\$[0-9])|(?:Ctx |\$[0-9]).*│`)
	decorBgModeRe             = regexp.MustCompile(`^[ \t]*(?:⏵|⏸|\? for shortcuts|Tip:[ \t])`)
)

// StripBar removes an optional leading box gutter ("│ ") and trims whitespace.
func StripBar(l string) string {
	return strings.TrimSpace(decorStripBarRe.ReplaceAllString(l, ""))
}

// IsBlankLine reports whether l contains only whitespace.
func IsBlankLine(l string) bool {
	return strings.TrimSpace(l) == ""
}

// IsPureRule reports whether l is a pure horizontal rule of >=8 rule characters
// (─, ━, ╌, ┄, ┈, ▔).
func IsPureRule(l string) bool {
	return decorPureRuleRe.MatchString(l)
}

// IsSolidPureRule reports whether l is a pure solid horizontal rule (─, ━, ▔),
// intentionally excluding dashed dividers (╌, ┄, ┈).
func IsSolidPureRule(l string) bool {
	return decorSolidPureRuleRe.MatchString(l)
}

// IsUnindentedSolidPureRule reports whether l is a column-0/1 pure solid
// horizontal rule (never an indented rule inside a command body).
func IsUnindentedSolidPureRule(l string) bool {
	return decorUnindSolidPureRuleRe.MatchString(l)
}

// IsDashedRule reports whether l is a pure dashed horizontal divider (╌, ┄, ┈).
func IsDashedRule(l string) bool {
	return decorDashedRuleRe.MatchString(l)
}

// IsTitledRule reports whether l is a horizontal border rule with an embedded
// title/session name/hint between rule characters (e.g. "──── Acme 博客 ─").
// Active cursor lines (❯) and preview truncation dividers (✂) are excluded.
func IsTitledRule(l string) bool {
	return !strings.Contains(l, "❯") && !strings.Contains(l, "✂") && decorTitledRuleRe.MatchString(l)
}

// IsSolidTitledRule is the solid-only counterpart of IsTitledRule used by
// prompt_semantic.go so dashed dividers never split permission headers.
func IsSolidTitledRule(l string) bool {
	return !strings.Contains(l, "❯") && !strings.Contains(l, "✂") && decorSolidTitledRe.MatchString(l)
}

// IsRuleLine reports whether l is any pure or titled horizontal rule.
func IsRuleLine(l string) bool {
	return IsPureRule(l) || IsTitledRule(l)
}

// IsSolidRuleLine reports whether l is a solid pure or titled horizontal rule.
func IsSolidRuleLine(l string) bool {
	return IsSolidPureRule(l) || IsSolidTitledRule(l)
}

// IsBoxLine reports whether l is a pure box-drawing line (│╭╮╰╯┌┐└┘├┤ etc.)
// or a framed horizontal border with embedded title (e.g. "╰─── session ───╯").
func IsBoxLine(l string) bool {
	return !strings.Contains(l, "❯") && !strings.Contains(l, "✂") &&
		(decorPureBoxLineRe.MatchString(l) || decorFramedTitledRe.MatchString(l))
}

// IsBoxTopLine reports whether l is a top frame border (╭───╮ or ┌───┐, with or without embedded title).
func IsBoxTopLine(l string) bool {
	return !strings.Contains(l, "❯") && !strings.Contains(l, "✂") &&
		(decorBoxTopRe.MatchString(l) || decorBoxTopTitledRe.MatchString(l))
}

// IsBoxBotLine reports whether l is a bottom frame border (╰───╯ or └───┘, with or without embedded title).
func IsBoxBotLine(l string) bool {
	return !strings.Contains(l, "❯") && !strings.Contains(l, "✂") &&
		(decorBoxBotRe.MatchString(l) || decorBoxBotTitledRe.MatchString(l))
}

// IsScrollHint reports whether l is a scroll indicator such as "↑ 1 more line"
// or "↓ 3 more lines" (with optional leading "│" gutter).
func IsScrollHint(l string) bool {
	return decorScrollHintRe.MatchString(StripBar(l))
}

// IsAskKeyHintLine reports whether l is composed strictly of known Claude Code
// AskUserQuestion / Review / Plan key-hint segments separated by · or •.
func IsAskKeyHintLine(l string) bool {
	s := strings.TrimSpace(l)
	if s == "" || strings.Contains(s, "❯") {
		return false
	}
	if decorVimPlanHintRe.MatchString(s) {
		return true
	}
	parts := decorHintSplitRe.Split(s, -1)
	count := 0
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !decorAskHintSegRe.MatchString(p) {
			return false
		}
		count++
	}
	return count > 0
}

// HasAskNavHint reports whether s contains a navigation/selection hint segment
// typical of AskUserQuestion footers.
func HasAskNavHint(s string) bool {
	return decorAskNavCueRe.MatchString(s)
}

// IsStatusFooterLine reports whether l is a known Claude Code bottom status
// bar, mode bar, or background-task footer row (exact parity with
// web/src/terminal/screenDecor.ts isStatusFooterLine and steadyAwk isbgfoot).
func IsStatusFooterLine(l string) bool {
	if strings.Contains(l, "❯") || decorNumberedOptChkRe.MatchString(l) {
		return false
	}
	return decorBgModeRe.MatchString(l) || decorBgFooterRe.MatchString(l) || decorBgStatusRe.MatchString(l)
}

// HasEarlierCursorMenu reports whether another cursor-marked numbered option
// group (e.g. a quoted dialog inside a question body: "❯ 1. ..." adjacent to
// "  2. ...") appears above beforeIdx without an intervening assistant/user
// turn boundary.
func HasEarlierCursorMenu(lines []string, beforeIdx int) bool {
	if beforeIdx <= 0 {
		return false
	}
	if beforeIdx > len(lines) {
		beforeIdx = len(lines)
	}
	lim := beforeIdx - 60
	if lim < 0 {
		lim = 0
	}
	for i := beforeIdx - 1; i >= lim; i-- {
		l := lines[i]
		if decorTurnBoundaryRe.MatchString(l) && !decorCursorMenuRowRe.MatchString(l) {
			break
		}
		cm := decorCursorMenuRowRe.FindStringSubmatch(l)
		if cm == nil {
			continue
		}
		num, err := strconv.Atoi(cm[1])
		if err != nil {
			continue
		}
		lo := i - 6
		if lo < lim {
			lo = lim
		}
		hi := i + 6
		if hi > beforeIdx-1 {
			hi = beforeIdx - 1
		}
		for j := lo; j <= hi; j++ {
			if j == i {
				continue
			}
			if om := decorAnyMenuRowRe.FindStringSubmatch(lines[j]); om != nil {
				n2, err2 := strconv.Atoi(om[1])
				if err2 == nil && ((j < i && n2 == num-1) || (j > i && n2 == num+1)) {
					return true
				}
			}
		}
	}
	return false
}

// IsDecorativeLine reports whether l is pure visual chrome (blank line,
// horizontal rule, titled border, box-drawing border, scroll indicator, or
// known key hint).
func IsDecorativeLine(l string) bool {
	return IsBlankLine(l) || IsRuleLine(l) || IsBoxLine(l) || IsScrollHint(l) || IsAskKeyHintLine(l)
}

// IsDecorativeTail checks whether all lines in rest are decorative or known
// status-bar rows, allowing a single wrapped key-hint line split across up to
// 3 lines while strictly rejecting any other non-decorative text.
func IsDecorativeTail(rest []string, maxLines int) bool {
	if maxLines <= 0 {
		maxLines = 12
	}
	if len(rest) > maxLines {
		return false
	}
	var rem []string
	for _, l := range rest {
		if IsDecorativeLine(l) || IsStatusFooterLine(l) {
			continue
		}
		rem = append(rem, l)
	}
	if len(rem) == 0 {
		return true
	}
	if len(rem) <= 3 {
		parts := make([]string, len(rem))
		for i, r := range rem {
			if strings.Contains(r, "❯") || decorNumberedOptChkRe.MatchString(r) {
				return false
			}
			parts[i] = strings.TrimSpace(r)
		}
		if IsAskKeyHintLine(strings.Join(parts, " ")) || IsAskKeyHintLine(strings.Join(parts, "")) {
			return true
		}
	}
	return false
}
