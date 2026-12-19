package convo

import (
	"regexp"
	"strings"
)

var (
	boundsBlankLine           = regexp.MustCompile(`^[ \t]*$`)
	boundsOverlinePure        = regexp.MustCompile(`^ ?▔{8,}[ \t]*$`)
	boundsOverlineBar         = regexp.MustCompile(`^ ?▔{2,}.*▔+[ \t]*$`)
	boundsOverlineTail        = regexp.MustCompile(`^ ?[^ \t].*[ \t]▔+[ \t]*$`)
	boundsSolidRule           = regexp.MustCompile(`^[ \t]*[─━]{8,}[ \t]*$`)
	boundsPromptTop           = regexp.MustCompile(`^[ \t]*❯(?:[ \t]|$)`)
	boundsDialogTitle         = regexp.MustCompile(`^[ \t]*[A-Z][A-Za-z0-9 ,-]{2,}\?[ \t]*$`)
	boundsMultiTab            = regexp.MustCompile(`^[ \t]*(?:←[ \t]+)?(?:☐|☒|☑)[ \t]+[^ \t].*[ \t]+(?:✔|✓)[ \t]+Submit(?:[ \t]+→)?[ \t]*$`)
	boundsLoneTab             = regexp.MustCompile(`^[ \t]*(?:☐|☒)[ \t]+[^ \t]`)
	boundsNewMultiTab         = regexp.MustCompile(`^[ \t]*Ask[ \t]{2,}[^ \t].*[ \t]{2,}Submit[ \t]*$`)
	boundsNewMultiTabStart    = regexp.MustCompile(`^[ \t]*Ask[ \t]{2,}[^ \t]`)
	boundsNewTabSubmitEnd     = regexp.MustCompile(`^[ \t]*(?:[^ \t].*[ \t]{2,})?Submit[ \t]*$`)
	boundsLegacyMultiTabStart = regexp.MustCompile(`^[ \t]*(?:←[ \t]+)?(?:☐|☒|☑|✔|✓)[ \t]+[^ \t]`)
	boundsLegacyTabCont       = regexp.MustCompile(`^[ \t]*(?:☐|☒|☑|✔|✓)[ \t]+[^ \t]`)
	boundsLegacyTabSubmitEnd  = regexp.MustCompile(`^[ \t]*(?:(?:☐|☒|☑|✔|✓)[ \t]+[^ \t].*[ \t]+)?(?:✔|✓)[ \t]+Submit(?:[ \t]+→)?[ \t]*$`)
	boundsGutter              = regexp.MustCompile(`^[ \t]*│`)
	boundsNewLoneTab          = regexp.MustCompile(`^[ \t]*Ask[ \t]+·[ \t]+[^ \t]`)
	boundsOptLine             = regexp.MustCompile(`^[ \t]*(?:[↑↓][ \t]*)?(❯)?(?:[ \t]*[↑↓])?[ \t]*([0-9]{1,2})\.[ \t]+(.*)$`)
	boundsSubmitLn            = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?(?:Submit|Next)[ \t]*$`)
	boundsChatLine            = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?(?:[0-9]{1,2}\.[ \t]+)?Chat about this[ \t]*$`)
	boundsReviewHd            = regexp.MustCompile(`^[ \t]*Review your answers[ \t]*$`)
	boundsSpinnerLine         = regexp.MustCompile(`^(?:\*|·|✢|✳|✶|✻|✽) (?:[A-Za-z0-9 -]*….*|Waiting for [0-9]+ background (?:task|agent|shell)s?.*)$`)
	boundsAgentRow            = regexp.MustCompile(`^(?:[ \t]*❯[ \t]+|(?:  |\t)[ \t]*)(?:●|◯)[ \t]`)
	boundsAgentMain           = regexp.MustCompile(`^(?:[ \t]*❯[ \t]+|(?:  |\t)[ \t]*)(?:●|◯)[ \t]+main[ \t]*$`)
	boundsAgentExplicitMark   = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+(?:●|◯)|◯)[ \t]`)
	boundsAgentSwitcherHint   = regexp.MustCompile(`(?i)(?:↑\/?↓\s+to\s+select|enter\s+to\s+switch)`)
	boundsLeadingCursor       = regexp.MustCompile(`^[ \t]*(?:│[ \t]*)?❯[ \t]`)
)

// isBottomAgentListRun reports whether lines[lo..hi] (a contiguous run of
// boundsAgentRow lines starting at the "main" row) is genuinely Claude Code's
// bottom subagent switcher list rather than assistant replies like "● main" or
// "● main\n● Done.".
// Requires lines[lo] to be the "main" row AND either a leading subagent-only
// glyph ("◯" or leading "❯ ●/◯") on at least one row of the run, or an explicit
// switcher footer strictly BELOW hi (never scanning upward across dialog
// footers/options, and never treating background-task status bars like
// "↓ to manage" as a switcher).
func isBottomAgentListRun(lines []string, lo, hi int) bool {
	if lo < 0 || hi >= len(lines) || lo > hi {
		return false
	}
	if !boundsAgentMain.MatchString(lines[lo]) {
		return false
	}
	hasExplicitMark := false
	for i := lo; i <= hi; i++ {
		if boundsAgentExplicitMark.MatchString(lines[i]) {
			hasExplicitMark = true
			break
		}
	}
	if hasExplicitMark {
		return true
	}
	for seen, j := 0, hi+1; j < len(lines) && seen < 2; j++ {
		if boundsBlankLine.MatchString(lines[j]) {
			continue
		}
		seen++
		if boundsAgentSwitcherHint.MatchString(lines[j]) {
			return true
		}
	}
	return false
}

// bottomAgentListStart returns the starting index ("main" row) of a valid
// bottom subagent switcher run ending at hi, or -1 if lines[hi] does not end a
// valid switcher run.
func bottomAgentListStart(lines []string, hi int) int {
	if hi < 0 || hi >= len(lines) || !boundsAgentRow.MatchString(lines[hi]) {
		return -1
	}
	lo := hi
	for lo > 0 && !boundsAgentMain.MatchString(lines[lo]) && boundsAgentRow.MatchString(lines[lo-1]) {
		lo--
	}
	if !isBottomAgentListRun(lines, lo, hi) {
		return -1
	}
	return lo
}

func boundsIsIndented(s string) bool {
	return strings.HasPrefix(s, "  ") || strings.HasPrefix(s, "\t")
}

func boundsIsOverlineLine(s string) bool {
	if strings.Contains(s, "❯") || boundsIsIndented(s) || boundsOptLine.MatchString(s) {
		return false
	}
	return boundsOverlinePure.MatchString(s) || boundsOverlineBar.MatchString(s) || boundsOverlineTail.MatchString(s)
}

func boundsWrappedTabContOK(s string) bool {
	if boundsBlankLine.MatchString(s) || strings.Contains(s, "❯") || boundsGutter.MatchString(s) {
		return false
	}
	if IsRuleLine(s) || IsBoxLine(s) || IsScrollHint(s) || boundsOptLine.MatchString(s) || boundsChatLine.MatchString(s) || boundsReviewHd.MatchString(s) || IsAskKeyHintLine(s) {
		return false
	}
	return true
}

func boundsIsNewMultiTabStart(s string) bool {
	if !boundsNewMultiTabStart.MatchString(s) || boundsNewLoneTab.MatchString(s) || boundsNewMultiTab.MatchString(s) {
		return false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "Ask"))
	return rest != "" && !strings.HasPrefix(rest, "·")
}

func boundsWrappedNewTabEnd(lines []string, start, endLimit int) int {
	if start < 0 || start >= len(lines) || !boundsIsNewMultiTabStart(lines[start]) {
		return -1
	}
	lim := min(endLimit, min(len(lines), start+5))
	for k := start + 1; k < lim; k++ {
		if !boundsWrappedTabContOK(lines[k]) {
			return -1
		}
		if boundsNewTabSubmitEnd.MatchString(lines[k]) {
			return k
		}
	}
	return -1
}

func boundsWrappedLegacyTabEnd(lines []string, start, endLimit int) int {
	if start < 0 || start >= len(lines) || !boundsLegacyMultiTabStart.MatchString(lines[start]) || boundsMultiTab.MatchString(lines[start]) {
		return -1
	}
	lim := min(endLimit, min(len(lines), start+5))
	for k := start + 1; k < lim; k++ {
		if !boundsWrappedTabContOK(lines[k]) {
			return -1
		}
		if boundsLegacyTabSubmitEnd.MatchString(lines[k]) {
			return k
		}
		if !boundsLegacyTabCont.MatchString(lines[k]) {
			return -1
		}
	}
	return -1
}

func boundsWrappedTabEnd(lines []string, start, endLimit int) int {
	if e := boundsWrappedNewTabEnd(lines, start, endLimit); e >= 0 {
		return e
	}
	return boundsWrappedLegacyTabEnd(lines, start, endLimit)
}

// WrappedNewTabStartEndingAt returns the start index of a wrapped 2.1.340+
// AskUserQuestion tab bar whose Submit line is at endIdx, or -1 if none.
func WrappedNewTabStartEndingAt(lines []string, endIdx int) int {
	for st := max(0, endIdx-4); st < endIdx; st++ {
		if boundsWrappedNewTabEnd(lines, st, endIdx+1) == endIdx {
			return st
		}
	}
	return -1
}

func boundsWrappedLegacyTabStartEndingAt(lines []string, endIdx int) int {
	for st := max(0, endIdx-4); st < endIdx; st++ {
		if boundsWrappedLegacyTabEnd(lines, st, endIdx+1) == endIdx {
			return st
		}
	}
	return -1
}

// WrappedAskTabBarStartEndingAt returns the start index of a wrapped
// AskUserQuestion tab bar (2.1.340+ or legacy) whose Submit line is at endIdx,
// or -1 if none. Delegates to parseAskTabBarBlock so notification parsing and
// semantic parsing agree on every single-line vs wrapped tab bar boundary.
func WrappedAskTabBarStartEndingAt(lines []string, endIdx int) int {
	for st := max(0, endIdx-maxWrappedAskTabLines+1); st < endIdx; st++ {
		if _, _, e, _, wrapped, _, ok := parseAskTabBarBlock(lines, st); ok && wrapped && e == endIdx {
			return st
		}
	}
	return -1
}

// IsOverlineChrome reports whether plain[i] is an overline top-edge chrome row
// sitting immediately above a dialog or input box (within 0-2 blank lines of a
// solid ─/━ border rule, ❯ prompt, Ask/Review header, or dialog title).
func IsOverlineChrome(plain []string, i int) bool {
	if i < 0 || i >= len(plain) || !boundsIsOverlineLine(plain[i]) {
		return false
	}
	blanks := 0
	for j := i + 1; j < len(plain); j++ {
		if boundsBlankLine.MatchString(plain[j]) {
			blanks++
			if blanks > 2 {
				return false
			}
			continue
		}
		nxt := plain[j]
		return boundsSolidRule.MatchString(nxt) ||
			boundsPromptTop.MatchString(nxt) ||
			boundsMultiTab.MatchString(nxt) ||
			boundsLoneTab.MatchString(nxt) ||
			boundsNewMultiTab.MatchString(nxt) ||
			boundsNewLoneTab.MatchString(nxt) ||
			boundsWrappedTabEnd(plain, j, len(plain)) >= 0 ||
			boundsReviewHd.MatchString(nxt) ||
			boundsDialogTitle.MatchString(nxt)
	}
	return false
}

func boundsIsBgFooterLine(s string) bool {
	return IsStatusFooterLine(s)
}

// AskDialogBounds returns the [top, end] (0-indexed inclusive) line range of an
// active Claude Code AskUserQuestion or Review your answers dialog at the
// bottom of lines (each with trailing \r stripped). Returns ok=false for any
// other screen (e.g. a permission prompt or stale scrollback under another
// dialog).
//
// Shared by internal/web/convo_panel.go and internal/corrald/agent/screen_helpers.go,
// and kept in exact parity with steadyAwk in internal/web/convo_panel.go.
func AskDialogBounds(lines []string) (top, end int, ok bool) {
	n := len(lines)
	for n > 0 && boundsBlankLine.MatchString(lines[n-1]) {
		n--
	}
	if n < 2 {
		return 0, 0, false
	}
	k := n - 1
	sawAskHint, sawChat := false, false
	chatCursor, chatLineIdx := 0, -1
	for k >= 0 {
		l := lines[k]
		if boundsBlankLine.MatchString(l) {
			k--
			continue
		}
		if boundsAgentRow.MatchString(l) {
			if lo := bottomAgentListStart(lines, k); lo >= 0 {
				k = lo - 1
				continue
			}
			break
		}
		if startIdx, joined, ok := JoinWrappedAskKeyHint(lines, k); ok {
			if HasAskNavHint(joined) {
				sawAskHint = true
			}
			k = startIdx - 1
			continue
		}
		if IsRuleLine(l) || IsBoxLine(l) || IsScrollHint(l) {
			k--
			continue
		}
		if boundsChatLine.MatchString(l) {
			sawChat = true
			if strings.Contains(l, "❯") {
				chatCursor++
				chatLineIdx = k
			}
			k--
			continue
		}
		if boundsSpinnerLine.MatchString(l) || boundsIsBgFooterLine(l) {
			k--
			continue
		}
		break
	}
	end = k
	if end < 1 {
		return 0, 0, false
	}
	submitCursor := 0
	scanStart := end
	if boundsSubmitLn.MatchString(lines[end]) {
		if strings.Contains(lines[end], "❯") {
			submitCursor = 1
		}
		scanStart = end - 1
	}
	optCount, lastNum, cursorCount, firstOpt, maxOptLine, baseDigitCol := 0, 0, 0, -1, -1, -1
	opt1Text, opt2Text := "", ""
	badOpt := false
	limit := scanStart - 80
	if limit < 0 {
		limit = 0
	}
	// Pre-anchor baseDigitCol from the cursor-marked (or minimum-column) option
	// row in the contiguous option block so an indented wrapped continuation
	// starting with "1. ..." or "3. ..." directly above the footer is never
	// mistaken for the anchor option column.
	{
		minPhys := -1
		minLogical := -1
		seenOpt := false
		for i := scanStart; i >= limit; i-- {
			l := lines[i]
			if boundsBlankLine.MatchString(l) {
				if seenOpt {
					break
				}
				continue
			}
			if IsRuleLine(l) || IsBoxTopLine(l) || boundsMultiTab.MatchString(l) || boundsLoneTab.MatchString(l) || boundsNewMultiTab.MatchString(l) || boundsNewLoneTab.MatchString(l) || boundsReviewHd.MatchString(l) {
				break
			}
			if idx := boundsOptLine.FindStringSubmatchIndex(l); idx != nil {
				seenOpt = true
				prefix := l[:idx[4]]
				phys := wrapWidth(wrapExpandTabs(prefix))
				logical := logicalOptDigitCol(prefix)
				if minPhys < 0 || phys < minPhys {
					minPhys = phys
				}
				if minLogical < 0 || logical < minLogical {
					minLogical = logical
				}
			}
		}
		baseDigitCol = anchorDigitColFromRange(minLogical, minPhys)
	}
	for i := scanStart; i >= limit; i-- {
		l := lines[i]
		if IsRuleLine(l) || IsBoxTopLine(l) || boundsMultiTab.MatchString(l) || boundsLoneTab.MatchString(l) || boundsNewMultiTab.MatchString(l) || boundsNewLoneTab.MatchString(l) || boundsReviewHd.MatchString(l) {
			break
		}
		if idx := boundsOptLine.FindStringSubmatchIndex(l); idx != nil {
			hasCursor := idx[2] >= 0
			digitCol := wrapWidth(wrapExpandTabs(l[:idx[4]]))
			if !hasCursor && baseDigitCol >= 0 && digitCol >= baseDigitCol+2 {
				continue
			}
			numStr := l[idx[4]:idx[5]]
			num := 0
			for _, ch := range numStr {
				num = num*10 + int(ch-'0')
			}
			if optCount == 0 {
				lastNum = num
				maxOptLine = i
				if baseDigitCol < 0 {
					baseDigitCol = digitCol
				}
			} else if num != lastNum-1 {
				badOpt = true
				break
			} else {
				lastNum = num
			}
			optCount++
			if hasCursor {
				cursorCount++
			}
			optText := l[idx[6]:idx[7]]
			if num == 1 {
				opt1Text = strings.Trim(optText, " \t")
			} else if num == 2 {
				opt2Text = strings.Trim(optText, " \t")
			}
			firstOpt = i
			if num == 1 {
				break
			}
		} else if strings.Contains(l, "❯") {
			badOpt = true
			break
		}
	}
	if !badOpt && maxOptLine >= 0 {
		for m := maxOptLine + 1; m <= end; m++ {
			if boundsSubmitLn.MatchString(lines[m]) || boundsBlankLine.MatchString(lines[m]) {
				continue
			}
			if !boundsIsIndented(lines[m]) {
				badOpt = true
				break
			}
		}
	}
	if badOpt || optCount < 2 || lastNum != 1 || cursorCount+submitCursor+chatCursor != 1 || firstOpt <= 0 {
		return 0, 0, false
	}
	askEnd := end
	if chatCursor == 1 && chatLineIdx > end {
		askEnd = chatLineIdx
	}
	// (A) Review your answers dialog.
	if optCount == 2 && opt1Text == "Submit answers" && opt2Text == "Cancel" {
		revLimit := firstOpt - 60
		if revLimit < 0 {
			revLimit = 0
		}
		revIdx := -1
		for j := firstOpt - 1; j >= revLimit; j-- {
			l := lines[j]
			if strings.Contains(l, "❯") {
				return 0, 0, false
			}
			if IsRuleLine(l) || IsBoxTopLine(l) || boundsMultiTab.MatchString(l) {
				break
			}
			if boundsReviewHd.MatchString(l) {
				revIdx = j
			}
		}
		if revIdx >= 0 {
			top = revIdx
			for u := revIdx - 1; u >= 0; u-- {
				if boundsBlankLine.MatchString(lines[u]) || IsScrollHint(lines[u]) || (IsBoxLine(lines[u]) && !IsRuleLine(lines[u]) && !IsBoxTopLine(lines[u])) {
					continue
				}
				if boundsMultiTab.MatchString(lines[u]) {
					top = u
				} else if st := boundsWrappedLegacyTabStartEndingAt(lines, u); st >= 0 {
					top = st
				}
				break
			}
			return top, end, true
		}
		// New 2.1.340+ compact review page: "Ask  <tabs>  Submit" + "<Header>: <Answer>" rows.
		newTabIdx := -1
		hasColon := false
		for j := firstOpt - 1; j >= revLimit; j-- {
			l := lines[j]
			if strings.Contains(l, "❯") {
				return 0, 0, false
			}
			if IsRuleLine(l) || IsBoxTopLine(l) {
				break
			}
			if boundsNewMultiTab.MatchString(l) {
				newTabIdx = j
				break
			}
			if st := WrappedNewTabStartEndingAt(lines, j); st >= revLimit {
				newTabIdx = st
				break
			}
			if !boundsBlankLine.MatchString(l) && !IsScrollHint(l) && !IsBoxLine(l) && strings.Contains(l, ": ") {
				hasColon = true
			}
		}
		if newTabIdx >= 0 && hasColon {
			return newTabIdx, end, true
		}
	}
	// (B) AskUserQuestion dialog: anchor the tab bar strictly at the first
	// non-decorative line under the dialog's top border rule (or at the very top
	// of the screen when the rule scrolled off) so a tab-like line inside the
	// question body (e.g. "☐ Preview ✔ Submit") can never drop earlier lines
	// of the question from the digest.
	if !sawAskHint && !sawChat {
		return 0, 0, false
	}
	tabLimit := firstOpt - 60
	if tabLimit < 0 {
		tabLimit = 0
	}
	firstNonBlank, nonBlankCount := -1, 0
	hitRule := false
	for j := firstOpt - 1; j >= tabLimit; j-- {
		l := lines[j]
		if IsRuleLine(l) || IsBoxTopLine(l) || IsOverlineChrome(lines, j) {
			hitRule = true
			break
		}
		if boundsLeadingCursor.MatchString(l) {
			return 0, 0, false
		}
		if !boundsBlankLine.MatchString(l) && !IsScrollHint(l) && !IsBoxLine(l) {
			firstNonBlank = j
			nonBlankCount++
		}
	}
	if (hitRule || tabLimit == 0) && firstNonBlank >= 0 && nonBlankCount >= 2 {
		if boundsMultiTab.MatchString(lines[firstNonBlank]) || boundsLoneTab.MatchString(lines[firstNonBlank]) ||
			boundsNewMultiTab.MatchString(lines[firstNonBlank]) || boundsNewLoneTab.MatchString(lines[firstNonBlank]) {
			return firstNonBlank, askEnd, true
		}
		if endIdx := boundsWrappedTabEnd(lines, firstNonBlank, firstOpt); endIdx >= 0 {
			for j := endIdx + 1; j < firstOpt; j++ {
				l := lines[j]
				if !boundsBlankLine.MatchString(l) && !IsScrollHint(l) && !IsBoxLine(l) {
					return firstNonBlank, askEnd, true
				}
			}
		}
	}
	return 0, 0, false
}
