package convo

import (
	"regexp"
	"strings"
)

var (
	boundsBlankLine    = regexp.MustCompile(`^[ \t]*$`)
	boundsOverlinePure = regexp.MustCompile(`^ ?▔{8,}[ \t]*$`)
	boundsOverlineBar  = regexp.MustCompile(`^ ?▔{2,}.*▔+[ \t]*$`)
	boundsOverlineTail = regexp.MustCompile(`^ ?[^ \t].*[ \t]▔+[ \t]*$`)
	boundsSolidRule    = regexp.MustCompile(`^[ \t]*[─━]{8,}[ \t]*$`)
	boundsPromptTop    = regexp.MustCompile(`^[ \t]*❯(?:[ \t]|$)`)
	boundsDialogTitle  = regexp.MustCompile(`^[ \t]*[A-Z][A-Za-z0-9 ,-]{2,}\?[ \t]*$`)
	boundsMultiTab     = regexp.MustCompile(`^[ \t]*(?:←[ \t]+)?(?:☐|☒|☑)[ \t]+[^ \t].*[ \t]+(?:✔|✓)[ \t]+Submit(?:[ \t]+→)?[ \t]*$`)
	boundsLoneTab      = regexp.MustCompile(`^[ \t]*(?:☐|☒)[ \t]+[^ \t]`)
	boundsNewMultiTab  = regexp.MustCompile(`^[ \t]*Ask[ \t]{2,}[^ \t].*[ \t]{2,}Submit[ \t]*$`)
	boundsNewLoneTab   = regexp.MustCompile(`^[ \t]*Ask[ \t]+·[ \t]+[^ \t]`)
	boundsOptLine      = regexp.MustCompile(`^[ \t]*(❯)?[ \t]*([0-9]{1,2})\.[ \t]+(.*)$`)
	boundsSubmitLn     = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?(?:Submit|Next)[ \t]*$`)
	boundsChatLine     = regexp.MustCompile(`^[ \t]*(?:[0-9]{1,2}\.[ \t]+)?Chat about this[ \t]*$`)
	boundsReviewHd     = regexp.MustCompile(`^[ \t]*Review your answers[ \t]*$`)
	boundsSpinnerLine  = regexp.MustCompile(`^(?:\*|·|✢|✳|✶|✻|✽) (?:[A-Za-z0-9 -]*….*|Waiting for [0-9]+ background (?:task|agent|shell)s?.*)$`)
	boundsAgentRow     = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?(?:●|◯)[ \t]`)
	boundsAgentMain    = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?(?:●|◯)[ \t]+main[ \t]*$`)
)

func boundsIsIndented(s string) bool {
	return strings.HasPrefix(s, "  ") || strings.HasPrefix(s, "\t")
}

func boundsIsOverlineLine(s string) bool {
	if strings.Contains(s, "❯") || boundsIsIndented(s) || boundsOptLine.MatchString(s) {
		return false
	}
	return boundsOverlinePure.MatchString(s) || boundsOverlineBar.MatchString(s) || boundsOverlineTail.MatchString(s)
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
	for k >= 0 {
		l := lines[k]
		if boundsBlankLine.MatchString(l) {
			k--
			continue
		}
		if boundsAgentRow.MatchString(l) {
			j, hasMain := k, false
			for j >= 0 && boundsAgentRow.MatchString(lines[j]) {
				hasMain = hasMain || boundsAgentMain.MatchString(lines[j])
				j--
			}
			if hasMain {
				k = j
				continue
			}
			break
		}
		if IsAskKeyHintLine(l) {
			if HasAskNavHint(l) {
				sawAskHint = true
			}
			k--
			continue
		}
		if k >= 1 && !strings.Contains(l, "❯") && !boundsOptLine.MatchString(l) &&
			!boundsBlankLine.MatchString(lines[k-1]) && !strings.Contains(lines[k-1], "❯") && !boundsOptLine.MatchString(lines[k-1]) {
			prev := strings.Trim(lines[k-1], " \t")
			cur := strings.Trim(l, " \t")
			if joined := prev + " " + cur; IsAskKeyHintLine(joined) {
				if HasAskNavHint(joined) {
					sawAskHint = true
				}
				k -= 2
				continue
			}
			if joined := prev + cur; IsAskKeyHintLine(joined) {
				if HasAskNavHint(joined) {
					sawAskHint = true
				}
				k -= 2
				continue
			}
		}
		if k >= 2 && !strings.Contains(l, "❯") && !boundsOptLine.MatchString(l) &&
			!boundsBlankLine.MatchString(lines[k-1]) && !strings.Contains(lines[k-1], "❯") && !boundsOptLine.MatchString(lines[k-1]) &&
			!boundsBlankLine.MatchString(lines[k-2]) && !strings.Contains(lines[k-2], "❯") && !boundsOptLine.MatchString(lines[k-2]) {
			p2 := strings.Trim(lines[k-2], " \t")
			p1 := strings.Trim(lines[k-1], " \t")
			cur := strings.Trim(l, " \t")
			matched3 := false
			for _, joined := range []string{p2 + " " + p1 + " " + cur, p2 + p1 + cur, p2 + " " + p1 + cur, p2 + p1 + " " + cur} {
				if IsAskKeyHintLine(joined) {
					if HasAskNavHint(joined) {
						sawAskHint = true
					}
					k -= 3
					matched3 = true
					break
				}
			}
			if matched3 {
				continue
			}
		}
		if IsRuleLine(l) || IsBoxLine(l) || IsScrollHint(l) {
			k--
			continue
		}
		if boundsChatLine.MatchString(l) {
			sawChat = true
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
	optCount, lastNum, cursorCount, firstOpt, maxOptLine := 0, 0, 0, -1, -1
	opt1Text, opt2Text := "", ""
	badOpt := false
	limit := scanStart - 80
	if limit < 0 {
		limit = 0
	}
	for i := scanStart; i >= limit; i-- {
		l := lines[i]
		if IsRuleLine(l) || IsBoxTopLine(l) || boundsMultiTab.MatchString(l) || boundsLoneTab.MatchString(l) || boundsNewMultiTab.MatchString(l) || boundsNewLoneTab.MatchString(l) || boundsReviewHd.MatchString(l) {
			break
		}
		if m := boundsOptLine.FindStringSubmatch(l); m != nil {
			num := 0
			for _, ch := range m[2] {
				num = num*10 + int(ch-'0')
			}
			if optCount == 0 {
				lastNum = num
				maxOptLine = i
			} else if num != lastNum-1 {
				badOpt = true
				break
			} else {
				lastNum = num
			}
			optCount++
			if m[1] != "" {
				cursorCount++
			}
			if num == 1 {
				opt1Text = strings.Trim(m[3], " \t")
			} else if num == 2 {
				opt2Text = strings.Trim(m[3], " \t")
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
	if badOpt || optCount < 2 || lastNum != 1 || cursorCount+submitCursor != 1 || firstOpt <= 0 {
		return 0, 0, false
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
		if strings.Contains(l, "❯") {
			return 0, 0, false
		}
		if !boundsBlankLine.MatchString(l) && !IsScrollHint(l) && !IsBoxLine(l) {
			firstNonBlank = j
			nonBlankCount++
		}
	}
	if (hitRule || tabLimit == 0) && firstNonBlank >= 0 && nonBlankCount >= 2 &&
		(boundsMultiTab.MatchString(lines[firstNonBlank]) || boundsLoneTab.MatchString(lines[firstNonBlank]) ||
			boundsNewMultiTab.MatchString(lines[firstNonBlank]) || boundsNewLoneTab.MatchString(lines[firstNonBlank])) {
		return firstNonBlank, end, true
	}
	return 0, 0, false
}
