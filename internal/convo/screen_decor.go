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
	decorPureRuleRe            = regexp.MustCompile(`^[ \t]*[─━╌┄┈▔]{8,}[ \t]*$`)
	decorSolidPureRuleRe       = regexp.MustCompile(`^[ \t]*[─━▔]{8,}[ \t]*$`)
	decorUnindSolidPureRuleRe  = regexp.MustCompile(`^ ?[─━▔]{8,}[ \t]*$`)
	decorDashedRuleRe          = regexp.MustCompile(`^[ \t]*[╌┄┈]{8,}[ \t]*$`)
	decorTitledRuleRe          = regexp.MustCompile(`^[ \t]*(?:[─━╌┄┈▔]{2,}.*[─━╌┄┈▔]|[─━╌┄┈▔].*[─━╌┄┈▔]{2,})[ \t]*$`)
	decorSolidTitledRe         = regexp.MustCompile(`^[ \t]*(?:[─━▔]{2,}.*[─━▔]|[─━▔].*[─━▔]{2,})[ \t]*$`)
	decorPureBoxLineRe         = regexp.MustCompile(`^[ \t]*[│┃║╭╮╰╯┌┐└┘╔╗╚╝├┤┣┫╠╣─━═╌┄┈▔][ \t│┃║╭╮╰╯┌┐└┘╔╗╚╝├┤┣┫╠╣─━═╌┄┈▔]*$`)
	decorFramedTitledRe        = regexp.MustCompile(`^[ \t]*[╭┌╔╰└╚├┣╠][─━═╌┄┈▔]+.*[─━═╌┄┈▔]+[╮┐╗╯┘╝┤┫╣][ \t]*$`)
	decorBoxTopRe              = regexp.MustCompile(`^[ \t]*[╭┌╔][─━═]{4,}[╮┐╗][ \t]*$`)
	decorBoxTopTitledRe        = regexp.MustCompile(`^[ \t]*[╭┌╔][─━═]+.*[─━═]+[╮┐╗][ \t]*$`)
	decorBoxBotRe              = regexp.MustCompile(`^[ \t]*[╰└╚][─━═]{4,}[╯┘╝][ \t]*$`)
	decorBoxBotTitledRe        = regexp.MustCompile(`^[ \t]*[╰└╚][─━═]+.*[─━═]+[╯┘╝][ \t]*$`)
	decorStripBarRe            = regexp.MustCompile(`^[ \t\x{00a0}]*[│┃║][ \t\x{00a0}]?`)
	decorScrollHintRe          = regexp.MustCompile(`(?i)^[↑↓][ \t\x{00a0}]+[0-9]+[ \t\x{00a0}]+more[ \t\x{00a0}]+lines?$`)
	decorVimPlanHintRe         = regexp.MustCompile(`(?i)^ctrl\+g to edit in Vim(?: [·•] (?:[~./\\]|[A-Za-z]:\\)\S.*)?$`)
	decorAskHintSegRe          = regexp.MustCompile(`(?i)^(?:shift\+tab to approve with this feedback|ctrl\+g to edit in Vim|Enter to (?:select|confirm|submit)|(?:[↑↓←→/]+|Tab/Arrow keys|Arrow keys)\s+to (?:navigate|switch)|Tab to (?:switch questions|amend)|Space to toggle|n to add notes|Esc (?:to )?(?:cancel|later))$`)
	decorAgyEscDisabledExactRe = regexp.MustCompile(`(?i)^Esc disabled during file edits\s*[—–-]+\s*press 1 to accept or 2 to reject\.?$`)
	decorDashNormRe            = regexp.MustCompile(`[—–-]+`)
	decorTrailEllipsisRe       = regexp.MustCompile(`(?:\.{3}|…)\s*$`)
	decorAskNavCueRe           = regexp.MustCompile(`(?i)Enter to (?:select|confirm|submit)|to navigate|to switch|Space to toggle|Tab to switch questions`)
	decorHintSplitRe           = regexp.MustCompile(`\s*[·•]\s*`)
	decorNumberedOptChkRe      = regexp.MustCompile(`^\s*(?:[↑↓]\s*)?(?:❯)?(?:\s*[↑↓])?\s*\d{1,2}\.\s+`)
	decorCursorMenuRowRe       = regexp.MustCompile(`^[\s│|]*(?:[↑↓]\s*)?[❯›](?:\s*[↑↓])?\s*([1-9][0-9]?)[.)]\s+\S`)
	decorAnyMenuRowRe          = regexp.MustCompile(`^[\s│|]*(?:[↑↓]\s*)?(?:[❯›])?(?:\s*[↑↓])?\s*([1-9][0-9]?)[.)]\s+\S`)
	decorTurnBoundaryRe        = regexp.MustCompile(`^(?:● |⏺ |• |■ |[❯›] )`)
	decorPermConfirmQRe        = regexp.MustCompile(`(?i)^(?:do you want to|would you like to|allow\s+\S|run\s+(?:this\s+)?command\??$)\b.*[?？]\s*$`)
	decorDialogTopHeadRe       = regexp.MustCompile(`(?i)^(?:` +
		`bash command|edit file|update file|write file|create file|overwrite file|delete file|read file|edit notebook|` +
		`webfetch|web fetch|websearch|web search|fetch|notebookedit|multiedit|mcp tool|tool call|command|file edit|shell command|run command|` +
		`requesting permission for:?|(?:reason|safety check|warning):|` +
		`(?:allow\s+)?(?:running\s+|run\s+|execute\s+)?this\s+command\??$|run\s+command\??$|` +
		`ready\s+to\s+code\?$|exit\s+plan\s+mode\?$|implement\s+this\s+plan\?$|` +
		`accessing\s+workspace:?$|folder\s+access:?$|do\s+you\s+trust\b|trust\s+this\s+folder\?(?:\s|$)|` +
		`(?:[✨⚡⬆]\s*)?update\s+available\b|` +
		`(?:[✨⚡⬆]\s*)?(?:codex\s+just\s+got\s+an\s+upgrade|model\s+migration|new\s+model\s+available|introducing\s+\S.*\bmodel\b)|` +
		`(?:please\s+(?:sign|log)\s+in(?:\s+again)?|sign\s+in\s+(?:to\s+(?:continue|claude|codex|antigravity)|with\s+(?:chatgpt|openai|claude|anthropic|google|api\s+key|device\s+code|browser)|required|expired)|log\s+in\s+(?:to\s+(?:continue|claude|codex|antigravity)|again|required)|(?:select|choose)\s+(?:a\s+)?login\s+method)\b|` +
		`let['’]s\s+get\s+started\b|choose\s+the\s+text\s+style\b|select\s+a\s+theme\b|welcome\s+to\s+claude\b|` +
		`are\s+you\s+sure\s+you\s+want\s+to\s+(?:exit|quit|leave)\b|(?:exit|quit|leave)\s+claude(?:\s+code)?\??$|` +
		`(?:△\s*)?permission\s+required\b` +
		`)`)
	decorRulelessAgyHeadRe  = regexp.MustCompile(`(?i)^(?:(?:allow\s+)?(?:running\s+|run\s+|execute\s+)?this\s+command\??$|run\s+command\??$|requesting\s+permission\s+for:?$)`)
	decorAgyReasonRe        = regexp.MustCompile(`(?i)^(?:reason|safety\s+check|warning):`)
	decorCodexProceedOnlyRe = regexp.MustCompile(`(?i)^would\s+you\s+like\s+to\s+proceed\?$`)
	decorCodexCursorLineRe  = regexp.MustCompile(`^[\s│|]*(?:[↑↓]\s*)?›(?:\s*[↑↓])?\s*[1-9][0-9]?[.)]\s+\S`)
	decorBgFooterRe         = regexp.MustCompile(`[0-9]+ background (?:task|agent|shell)s?|[0-9]+ local agents?|↓ to manage|ctrl\+o to expand|ctrl\+t to hide`)
	decorBgStatusRe         = regexp.MustCompile(`│.*(?:Ctx |\$[0-9])|(?:Ctx |\$[0-9]).*│`)
	decorBgModeRe           = regexp.MustCompile(`^[ \t]*(?:⏵|⏸|\? for shortcuts|Tip:[ \t])`)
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
// or a framed horizontal border with embedded title (e.g. "╰─── session ───╯"),
// including inner framed borders nested inside outer box-drawing side bars.
func IsBoxLine(l string) bool {
	if strings.Contains(l, "❯") || strings.Contains(l, "✂") {
		return false
	}
	if decorPureBoxLineRe.MatchString(l) || decorFramedTitledRe.MatchString(l) {
		return true
	}
	if u := stripBoxBorders(l); u != l {
		return decorPureBoxLineRe.MatchString(u) || decorFramedTitledRe.MatchString(u)
	}
	return false
}

// IsBoxTopLine reports whether l is a top frame border (╭───╮ or ┌───┐, with or without embedded title),
// including inner box tops nested inside outer box-drawing side bars.
func IsBoxTopLine(l string) bool {
	if strings.Contains(l, "❯") || strings.Contains(l, "✂") {
		return false
	}
	if decorBoxTopRe.MatchString(l) || decorBoxTopTitledRe.MatchString(l) {
		return true
	}
	if u := stripBoxBorders(l); u != l {
		return decorBoxTopRe.MatchString(u) || decorBoxTopTitledRe.MatchString(u)
	}
	return false
}

// IsBoxBotLine reports whether l is a bottom frame border (╰───╯ or └───┘, with or without embedded title),
// including inner box bottoms nested inside outer box-drawing side bars.
func IsBoxBotLine(l string) bool {
	if strings.Contains(l, "❯") || strings.Contains(l, "✂") {
		return false
	}
	if decorBoxBotRe.MatchString(l) || decorBoxBotTitledRe.MatchString(l) {
		return true
	}
	if u := stripBoxBorders(l); u != l {
		return decorBoxBotRe.MatchString(u) || decorBoxBotTitledRe.MatchString(u)
	}
	return false
}

// IsScrollHint reports whether l is a scroll indicator such as "↑ 1 more line"
// or "↓ 3 more lines" (with optional leading/nested "│" box borders).
func IsScrollHint(l string) bool {
	return decorScrollHintRe.MatchString(StripBar(stripBoxBorders(l)))
}

// IsAskKeyHintLine reports whether l is composed strictly of known Claude Code
// AskUserQuestion / Review / Plan key-hint segments separated by · or •.
func IsAskKeyHintLine(l string) bool {
	s := strings.TrimSpace(l)
	if s == "" || strings.Contains(s, "❯") {
		return false
	}
	if strings.HasPrefix(s, "·") || strings.HasSuffix(s, "·") || strings.HasPrefix(s, "•") || strings.HasSuffix(s, "•") {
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

// MatchWrappedAskKeyHint joins trimmed lines from a wrapped key-hint block
// (trying space, tight, and mixed seam joins up to 6 lines) and returns the
// matched key-hint string when it forms a valid Claude Code key-hint line.
func MatchWrappedAskKeyHint(parts []string) (string, bool) {
	if len(parts) == 0 {
		return "", false
	}
	if len(parts) == 1 {
		if IsAskKeyHintLine(parts[0]) {
			return parts[0], true
		}
		return "", false
	}
	if sp := strings.Join(parts, " "); IsAskKeyHintLine(sp) {
		return sp, true
	}
	if tight := strings.Join(parts, ""); IsAskKeyHintLine(tight) {
		return tight, true
	}
	seams := len(parts) - 1
	if seams <= 5 {
		combos := 1 << seams
		for mask := 1; mask < combos-1; mask++ {
			var b strings.Builder
			b.WriteString(parts[0])
			for i := 0; i < seams; i++ {
				if (mask>>i)&1 != 0 {
					b.WriteByte(' ')
				}
				b.WriteString(parts[i+1])
			}
			if cand := b.String(); IsAskKeyHintLine(cand) {
				return cand, true
			}
		}
	}
	return "", false
}

func isWrappedHintPartCandidate(l string) bool {
	t := strings.TrimSpace(stripBoxBorders(l))
	if t == "" || strings.Contains(l, "❯") || decorNumberedOptChkRe.MatchString(l) {
		return false
	}
	if IsRuleLine(l) || IsBoxLine(l) || IsScrollHint(l) || IsStatusFooterLine(l) {
		return false
	}
	return true
}

const (
	agyEscDisabledMinPrefix = "esc disabled during file edits"
	agyEscDisabledCanonical = "esc disabled during file edits - press 1 to accept or 2 to reject."
)

// IsAgyEscDisabledFooter reports whether s is the canonical Antigravity CLI
// file-edit footer ("Esc disabled during file edits — press 1 to accept or 2 to
// reject.") or a right-clipped narrow-screen prefix of it starting with the
// complete "Esc disabled during file edits" clause.
func IsAgyEscDisabledFooter(s string) bool {
	t := strings.Join(strings.Fields(strings.TrimSpace(StripBar(stripBoxBorders(s)))), " ")
	if t == "" || strings.Contains(t, "❯") || strings.Contains(t, "›") {
		return false
	}
	if decorAgyEscDisabledExactRe.MatchString(t) {
		return true
	}
	norm := strings.ToLower(decorDashNormRe.ReplaceAllString(t, "-"))
	norm = strings.TrimSpace(decorTrailEllipsisRe.ReplaceAllString(norm, ""))
	return strings.HasPrefix(norm, agyEscDisabledMinPrefix) && strings.HasPrefix(agyEscDisabledCanonical, norm)
}

func isAgyEscDisabledPartCandidate(l string) bool {
	if strings.Contains(l, "❯") || strings.Contains(l, "›") {
		return false
	}
	t := strings.TrimSpace(StripBar(stripBoxBorders(l)))
	if t == "" || decorNumberedOptChkRe.MatchString(l) || decorAnyMenuRowRe.MatchString(l) {
		return false
	}
	if strings.HasPrefix(t, "> ") || t == ">" || strings.HasPrefix(t, "! ") || t == "!" || strings.HasPrefix(t, "```") {
		return false
	}
	if decorTurnBoundaryRe.MatchString(l) || IsRuleLine(l) || IsBoxLine(l) || IsScrollHint(l) || IsStatusFooterLine(l) {
		return false
	}
	return true
}

// MatchWrappedAgyEscDisabledFooter matches the 66-column Antigravity file-edit
// footer ("Esc disabled during file edits — press 1 to accept or 2 to reject.")
// across 1 to 4 contiguous wrapped lines ending at index end, testing both
// word-boundary soft wraps (" ") and mid-word hard wraps ("") without greedy
// wildcards or crossing numbered options / prompts / turn boundaries.
func MatchWrappedAgyEscDisabledFooter(lines []string, end int) (start int, joined string, ok bool) {
	if end < 0 || end >= len(lines) || !isAgyEscDisabledPartCandidate(lines[end]) {
		return 0, "", false
	}
	maxSpan := 4
	if end+1 < maxSpan {
		maxSpan = end + 1
	}
	for span := 1; span <= maxSpan; span++ {
		s := end - span + 1
		valid := true
		parts := make([]string, 0, span)
		for i := s; i <= end; i++ {
			if !isAgyEscDisabledPartCandidate(lines[i]) {
				valid = false
				break
			}
			t := strings.TrimSpace(strings.Trim(StripBar(stripBoxBorders(lines[i])), "│┃║|"))
			if t == "" {
				valid = false
				break
			}
			parts = append(parts, t)
		}
		if !valid {
			break
		}
		if span == 1 {
			if IsAgyEscDisabledFooter(parts[0]) {
				return s, strings.Join(strings.Fields(parts[0]), " "), true
			}
			continue
		}
		seams := span - 1
		combos := 1 << seams
		for mask := 0; mask < combos; mask++ {
			var b strings.Builder
			b.WriteString(parts[0])
			for k := 0; k < seams; k++ {
				if (mask>>k)&1 == 0 {
					b.WriteByte(' ')
				}
				b.WriteString(parts[k+1])
			}
			cand := strings.Join(strings.Fields(b.String()), " ")
			if IsAgyEscDisabledFooter(cand) {
				return s, cand, true
			}
		}
	}
	return 0, "", false
}

// JoinWrappedAskKeyHint matches the longest contiguous wrapped Ask/Review/Plan
// key-hint block ending at index end (up to 6 lines), returning its start index
// and joined text.
func JoinWrappedAskKeyHint(lines []string, end int) (start int, joined string, ok bool) {
	if end < 0 || end >= len(lines) || !isWrappedHintPartCandidate(lines[end]) {
		return 0, "", false
	}
	lo := end
	minLo := end - 5
	if minLo < 0 {
		minLo = 0
	}
	for lo > minLo && isWrappedHintPartCandidate(lines[lo-1]) {
		lo--
	}
	for s := lo; s <= end; s++ {
		parts := make([]string, 0, end-s+1)
		for i := s; i <= end; i++ {
			parts = append(parts, strings.TrimSpace(stripBoxBorders(lines[i])))
		}
		if matched, matchedOK := MatchWrappedAskKeyHint(parts); matchedOK {
			return s, matched, true
		}
	}
	return 0, "", false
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

func hasAskOrReviewAboveInDialog(lines []string, from, lim int) bool {
	if from >= len(lines) {
		from = len(lines) - 1
	}
	for i := from; i >= lim && i >= 0; i-- {
		l := lines[i]
		if decorTurnBoundaryRe.MatchString(l) && !decorCursorMenuRowRe.MatchString(l) {
			break
		}
		if IsUnindentedSolidPureRule(l) || IsBoxTopLine(l) {
			break
		}
		clean := strings.TrimSpace(stripBoxBorders(l))
		if isAskTabBarAt(lines, i, from+1) || semReviewHdRe.MatchString(clean) {
			return true
		}
	}
	return false
}

func isRecognizedRuledDialogStart(lines []string, fb, menuTop int, hasPermQAboveMenu bool) bool {
	if fb < 0 || fb >= menuTop || fb >= len(lines) {
		return false
	}
	raw := lines[fb]
	clean := strings.TrimSpace(stripBoxBorders(raw))
	if clean == "" {
		return false
	}
	if isAskTabBarAt(lines, fb, menuTop) || semReviewHdRe.MatchString(clean) {
		return true
	}
	if !boundsIsIndented(raw) {
		base, _, _ := splitSubagentHeaderSuffix(clean)
		if decorDialogTopHeadRe.MatchString(base) {
			return true
		}
		if hasPermQAboveMenu &&
			!strings.Contains(raw, "❯") &&
			!decorAnyMenuRowRe.MatchString(raw) &&
			!IsRuleLine(raw) &&
			!hasAskOrReviewAboveInDialog(lines, fb-1, max(0, fb-30)) {
			return true
		}
	}
	if semGutterRe.MatchString(raw) && !hasAskOrReviewAboveInDialog(lines, fb-1, max(0, fb-30)) {
		return true
	}
	return false
}

func menuUsesCodexCursor(lines []string, menuTop int) bool {
	lim := min(len(lines), menuTop+16)
	for i := menuTop; i < lim; i++ {
		if decorCodexCursorLineRe.MatchString(lines[i]) {
			return true
		}
		if strings.Contains(lines[i], "❯") {
			return false
		}
	}
	return false
}

func isCodexMenuFooterLine(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" || !menuCodexHintRe.MatchString(t) {
		return false
	}
	return stripCodexHints(t) == ""
}

func matchRulelessCodexDialogHeader(lines []string, i, menuTop, lim int) (int, bool) {
	if i < 0 || i >= menuTop || i >= len(lines) {
		return 0, false
	}
	clean := strings.TrimSpace(stripBoxBorders(lines[i]))
	if clean == "" {
		return 0, false
	}
	isHeader := menuCodexPlanHeaderRe.MatchString(clean) || codexKnownHeaderRe.MatchString(clean)
	if !isHeader && i+1 < menuTop {
		nextClean := strings.TrimSpace(stripBoxBorders(lines[i+1]))
		if nextClean != "" {
			if codexKnownHeaderRe.MatchString(clean+" "+nextClean) ||
				(strings.EqualFold(clean, "Trust this") && strings.HasPrefix(strings.ToLower(nextClean), "folder?")) {
				isHeader = true
			}
		}
	}
	if !isHeader {
		return 0, false
	}
	// Bare "Would you like to proceed?" only anchors a rule-less Codex dialog
	// (using "›"), never a Claude Code prompt where it could appear in prose.
	if decorCodexProceedOnlyRe.MatchString(clean) && !menuUsesCodexCursor(lines, menuTop) {
		return 0, false
	}
	if hasAskOrReviewAboveInDialog(lines, i-1, lim) {
		return 0, false
	}
	// Guard against matching a header string embedded inside a Codex command body
	// (e.g. a heredoc under "$ cat <<'EOF'"): if Codex body cues appear above i
	// in the same turn without an intervening earlier dialog boundary, keep scanning.
	guardLim := max(lim, i-30)
	for j := i - 1; j >= guardLim; j-- {
		lj := lines[j]
		if !boundsIsIndented(lj) && IsSolidRuleLine(lj) {
			break
		}
		if strings.HasPrefix(lj, "• ") || strings.HasPrefix(lj, "■ ") ||
			strings.HasPrefix(lj, "● ") || strings.HasPrefix(lj, "⏺ ") ||
			strings.HasPrefix(lj, "⎿ ") || strings.HasPrefix(lj, "❯ ") ||
			strings.HasPrefix(lj, "› ") {
			break
		}
		if isCodexMenuFooterLine(lj) {
			break
		}
		if codexBodyFieldRe.MatchString(strings.TrimSpace(stripBoxBorders(lj))) {
			return 0, false
		}
	}
	anchor := i
	if strings.HasPrefix(strings.ToLower(clean), "trust this") {
		for k := i - 1; k >= lim && i-k <= 8; k-- {
			t := strings.TrimSpace(stripBoxBorders(lines[k]))
			if t == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSuffix(t, ":"), "folder access") {
				anchor = k
				break
			}
			if strings.HasPrefix(lines[k], "• ") || strings.HasPrefix(lines[k], "■ ") || strings.HasPrefix(lines[k], "› ") {
				break
			}
		}
	}
	return anchor, true
}

// ActiveDialogFloor returns the earliest line index belonging to the active
// dialog whose option menu starts at menuTop, stopping at reliable dialog top
// anchors (box top borders, unindented solid pure rules / overlines directly
// above a recognized dialog header, or rule-less Codex / Antigravity headers).
// Returns 0 when no reliable anchor is found (preserving fail-closed behavior).
func ActiveDialogFloor(lines []string, menuTop int) int {
	if menuTop <= 0 {
		return 0
	}
	if menuTop > len(lines) {
		menuTop = len(lines)
	}
	lim := menuTop - 60
	if lim < 0 {
		lim = 0
	}
	hasPermQAboveMenu := false
	for k := menuTop - 1; k >= lim; k-- {
		t := strings.TrimSpace(stripBoxBorders(lines[k]))
		if t == "" || IsDashedRule(lines[k]) {
			continue
		}
		hasPermQAboveMenu = decorPermConfirmQRe.MatchString(t)
		break
	}
	for i := menuTop - 1; i >= lim; i-- {
		l := lines[i]
		if IsBoxTopLine(l) {
			return i
		}
		if IsUnindentedSolidPureRule(l) || IsOverlineChrome(lines, i) {
			fb := i + 1
			for fb < menuTop && (IsBlankLine(lines[fb]) || IsScrollHint(lines[fb]) || IsBoxLine(lines[fb])) {
				fb++
			}
			if fb < menuTop && isRecognizedRuledDialogStart(lines, fb, menuTop, hasPermQAboveMenu) {
				return i
			}
			continue
		}
		if anchor, ok := matchRulelessCodexDialogHeader(lines, i, menuTop, lim); ok {
			return includeTopBorderAbove(lines, anchor, lim)
		}
		if !boundsIsIndented(l) {
			clean := strings.TrimSpace(stripBoxBorders(l))
			if decorRulelessAgyHeadRe.MatchString(clean) {
				anchor := i
				// Antigravity prompts often draw "Requesting permission for:\n  <cmd>\nRun this command?".
				// When i is the trailing "Run this command?" question, include its
				// "Requesting permission for:" header directly above it without crossing
				// an earlier dialog's footer, menu row, rule, or turn boundary.
				if !strings.HasPrefix(strings.ToLower(clean), "requesting permission for") {
					for r := i - 1; r >= lim && i-r <= 16; r-- {
						rl := lines[r]
						if (!boundsIsIndented(rl) && IsSolidRuleLine(rl)) || IsBoxTopLine(rl) ||
							(decorTurnBoundaryRe.MatchString(rl) && !decorCursorMenuRowRe.MatchString(rl)) ||
							decorCursorMenuRowRe.MatchString(rl) ||
							strings.HasPrefix(strings.TrimSpace(rl), "> ") ||
							menuKeyHintRe.MatchString(rl) || IsAskKeyHintLine(strings.TrimSpace(rl)) {
							break
						}
						rt := strings.TrimSpace(stripBoxBorders(rl))
						if !boundsIsIndented(rl) && strings.HasPrefix(strings.ToLower(rt), "requesting permission for") {
							anchor = r
							break
						}
					}
				}
				for r := anchor - 1; r >= lim && anchor-r <= 12; r-- {
					rt := strings.TrimSpace(stripBoxBorders(lines[r]))
					if rt == "" {
						break
					}
					if !boundsIsIndented(lines[r]) && decorAgyReasonRe.MatchString(rt) {
						anchor = r
						break
					}
				}
				return includeTopBorderAbove(lines, anchor, lim)
			}
		}
	}
	return 0
}

func includeTopBorderAbove(lines []string, anchor, lim int) int {
	for r := anchor - 1; r >= lim && anchor-r <= 2; r-- {
		if IsBlankLine(lines[r]) {
			continue
		}
		if IsUnindentedSolidPureRule(lines[r]) || IsBoxTopLine(lines[r]) {
			return r
		}
		break
	}
	return anchor
}

// HasEarlierCursorMenuInRange reports whether another cursor-marked numbered
// option group (e.g. a quoted dialog inside a question body: "❯ 1. ..."
// adjacent to "  2. ...") appears strictly within [floor, beforeIdx) without
// an intervening assistant/user turn boundary.
func HasEarlierCursorMenuInRange(lines []string, floor, beforeIdx int) bool {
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
	if floor > lim {
		lim = floor
	}
	if lim >= beforeIdx {
		return false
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

// HasEarlierCursorMenu reports whether another cursor-marked numbered option
// group (e.g. a quoted dialog inside a question body: "❯ 1. ..." adjacent to
// "  2. ...") appears inside the active dialog above beforeIdx without an
// intervening dialog top anchor or assistant/user turn boundary.
func HasEarlierCursorMenu(lines []string, beforeIdx int) bool {
	return HasEarlierCursorMenuInRange(lines, ActiveDialogFloor(lines, beforeIdx), beforeIdx)
}

// IsDecorativeLine reports whether l is pure visual chrome (blank line,
// horizontal rule, titled border, box-drawing border, scroll indicator, or
// known key hint).
func IsDecorativeLine(l string) bool {
	if IsBlankLine(l) || IsRuleLine(l) || IsBoxLine(l) || IsScrollHint(l) || IsAskKeyHintLine(l) {
		return true
	}
	if u := stripBoxBorders(l); u != l {
		return IsBlankLine(u) || IsRuleLine(u) || IsAskKeyHintLine(u)
	}
	return false
}

// IsDecorativeTail checks whether all lines in rest are decorative or known
// status-bar rows, joining contiguous wrapped key-hint lines of any length
// while strictly rejecting any other non-decorative text.
func IsDecorativeTail(rest []string, maxLines int) bool {
	if maxLines <= 0 {
		maxLines = 12
	}
	if len(rest) > maxLines {
		return false
	}
	isNonHintChrome := func(l string) bool {
		return IsBlankLine(l) || IsRuleLine(l) || IsBoxLine(l) || IsScrollHint(l) || IsStatusFooterLine(l)
	}
	for i := 0; i < len(rest); {
		if isNonHintChrome(rest[i]) {
			i++
			continue
		}
		var block []string
		for i < len(rest) && !isNonHintChrome(rest[i]) {
			if strings.Contains(rest[i], "❯") || decorNumberedOptChkRe.MatchString(rest[i]) {
				return false
			}
			block = append(block, strings.TrimSpace(rest[i]))
			i++
		}
		if _, ok := MatchWrappedAskKeyHint(block); ok {
			continue
		}
		if len(block) <= 4 {
			if _, _, ok := MatchWrappedAgyEscDisabledFooter(block, len(block)-1); ok {
				continue
			}
		}
		allSingle := true
		for _, b := range block {
			if !IsAskKeyHintLine(b) {
				allSingle = false
				break
			}
		}
		if !allSingle {
			return false
		}
	}
	return true
}
