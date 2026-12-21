package convo

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// AgyInstanceMatch is the resolved v2 synthetic call-ID binding result for an
// Antigravity CLI ToolConfirmationModel or AskQuestionModel dialog.
type AgyInstanceMatch struct {
	Status     InstanceStatus
	CallID     string // deterministic synthetic agy:<stepIndex>:<callIdx>:<toolName>:<hash16>
	ToolName   string
	Command    string
	CWD        string
	Asks       []Ask
	Candidates []AgyPendingCandidate
}

// AgyDialogMeta captures agy-specific dialog metadata parsed from the active
// screen region (after stripping ActiveItemsModel / status footer).
type AgyDialogMeta struct {
	ExpandedView    bool
	AmendActive     bool
	WriteInActive   bool
	EscDisabled     bool
	IsAskQuestion   bool
	IsPermission    bool
	PermCategory    string // "command" | "file_edit" | "file_access" | "generic" | ""
	QuestionCur     int
	QuestionTotal   int
	SecurityWarning string
}

var (
	agyExpandedTitleRe       = regexp.MustCompile(`(?i)\bExpanded Tool Permission Editor\b`)
	agyExpandedReqPermRe     = regexp.MustCompile(`(?i)\bRequested Permission \(Editable\):`)
	agyExpandedScrollCmdRe   = regexp.MustCompile(`(?i)\bscroll Full Command\b`)
	agyExpandedFullCmdLineRe = regexp.MustCompile(`(?i)\bFull Command:\s*\(\d+[–-]\d+\s+of\s+\d+\s+lines\)`)

	agyEscDisabledHintRe = regexp.MustCompile(`(?i)\bEsc disabled during file edits\b`)
	agyYourAnswerRe      = regexp.MustCompile(`(?i)^[ \t]*(?:[│|][ \t]*)?Your answer:[ \t]*$`)
	agyAmendInputLineRe  = regexp.MustCompile(`^[ \t]*(?:[│|][ \t]*)?[>❯›](?:[ \t].*)?$`)
	agyEnterSubmitRe     = regexp.MustCompile(`(?i)\benter\s+(?:to\s+)?submit\b`)
	agyEnterConfirmRe    = regexp.MustCompile(`(?i)\benter\s+(?:to\s+)?confirm\b`)

	// Positive ToolConfirmationModel headers verified in agy 1.6.1.
	agyPermCmdHeaderRe     = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?(?:Run this command\?|Allow sandbox bypass for command execution\?|Allow administrator elevation\?)\s*$`)
	agyPermEditHeaderRe    = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?(?:Accept this file edit\?|Allow creation of this file\?)\s*$`)
	agyPermAccessHeaderRe  = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?Allow access to this file\?\s*$`)
	agyPermGenericHeaderRe = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?(?:Grant requested permission\?|Requesting permission for:)\s*`)

	// Security warning cues rendered by ToolConfirmationModel.
	agySecSandboxBypassRe = regexp.MustCompile(`(?i)Allow sandbox bypass for command execution\?`)
	agySecSandboxSafeRe   = regexp.MustCompile(`(?i)Confirm the command is safe to run outside the sandbox\.?`)
	agySecOutsideWsRe     = regexp.MustCompile(`(?i)Reason:\s*outside workspace\b`)
	agySecAdminElevRe     = regexp.MustCompile(`(?i)Allow administrator elevation\?`)

	// Positive AskQuestionModel headers & cues verified in agy 1.6.1.
	agyQuestionFractionHeaderRe = regexp.MustCompile(`(?i)^[ \t]*(?:─+[ \t]+)?Question[ \t]+(\d+)\s*/\s*(\d+)(?:[ \t]*:[ \t]*(.*))?$`)
	agyQuestionRuleHeaderRe     = regexp.MustCompile(`(?i)^[ \t]*(?:─+[ \t]+)?Question(?:[ \t]+─+|[ \t]*:.*)?[ \t]*$`)
	agyAskFooterCueRe           = regexp.MustCompile(`(?i)\b(?:space\s+(?:to\s+)?toggle|submit\s+all|esc\s+(?:to\s+)?skip|←\s*back|→\s*next)\b`)

	// Preview extraction helpers for ToolConfirmationModel subjects.
	agyPreviewPathLabelRe     = regexp.MustCompile(`(?i)^(?:Edit|New file|Create file|File|Path|Read|Write|Access)\s*:\s*(\S.*?)\s*$`)
	agyPreviewPathStatsTailRe = regexp.MustCompile(`\s+\+\d+(?:\s+-\d+)?\s*$`)
	agyPreviewFileStatLineRe  = regexp.MustCompile(`^(\S+?)\s+\+\d+(?:\s+-\d+)?$`)
	agyPreviewCmdLabelRe      = regexp.MustCompile(`(?i)^(?:Full command|Command|Requesting permission for)\s*:\s*(.*)$`)
	agyPreviewPathTokenRe     = regexp.MustCompile(`(?:^|[\s"'(\[])((?:\.{0,2}/|~/|[A-Za-z0-9_.-]+/)[A-Za-z0-9_./-]+|[A-Za-z0-9_-]+\.[A-Za-z0-9]{1,8})(?:$|[\s"')\],:;])`)
	agyDiffNumLineRe          = regexp.MustCompile(`^\d+\s+[-+|│]`)
	agyDiffUnifiedLineRe      = regexp.MustCompile(`^(?:[-+](?:\s|$)|@@\s|diff --git\s|index [0-9a-f]+\.\.[0-9a-f]+|---\s|\+\+\+\s)`)
	agyCmdHintSkipRe          = regexp.MustCompile(`(?i)^(?:reason\s*:|warning\s*:|⚠️?|to make auto\b|open antigravity\b|confirm the command is safe\b)`)
	agyWriteInPromptPrefixRe  = regexp.MustCompile(`^[>❯›](?:[ \t]+|$)`)
	agyBrainUUIDRe            = regexp.MustCompile(`(?i)(?:^|/)brain/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:/|$)`)

	agySanitizeIDPartRe = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)
)

func agyRawAndTrimmedLines(rawScreen string) (rawLines, trimmed []string) {
	plain := cleanMenuScreen(rawScreen)
	rawLines = strings.Split(strings.TrimRight(plain, "\n"), "\n")
	trimmed = trimAgyActiveItemsFooter(rawLines)
	return rawLines, trimmed
}

func agyHasExpandedView(lines []string) bool {
	start := len(lines) - 50
	if start < 0 {
		start = 0
	}
	sawFullCmd := false
	for i := start; i < len(lines); i++ {
		l := strings.TrimSpace(stripBoxBorders(lines[i]))
		if l == "" {
			continue
		}
		if agyExpandedTitleRe.MatchString(l) || agyExpandedReqPermRe.MatchString(l) || agyExpandedScrollCmdRe.MatchString(l) || agyExpandedFullCmdLineRe.MatchString(l) {
			return true
		}
		if strings.Contains(l, "Full Command:") {
			sawFullCmd = true
		}
		if sawFullCmd && regexp.MustCompile(`\(\d+[–-]\d+\s+of\s+\d+\s+lines\)`).MatchString(l) {
			return true
		}
	}
	return false
}

// isAgyFooterLine reports whether a single line at the bottom of an agy dialog
// is a recognized key-hint or file-edit Esc-disabled footer line (excluding
// numbered options, Submit rows, and input prompts).
func isAgyFooterLine(l string) bool {
	t := strings.TrimSpace(stripBoxBorders(l))
	if t == "" {
		return false
	}
	if menuNumberedRowRe.MatchString(l) || menuSubmitRowRe.MatchString(l) || agyAmendInputLineRe.MatchString(l) {
		return false
	}
	if agyEscDisabledHintRe.MatchString(t) {
		return true
	}
	return isStrictMenuKeyHintLine(l)
}

// agySplitTrailingFooter peels trailing blank lines, decorative rules, status
// lines, and genuine agy footer hint lines from the bottom of lines.
func agySplitTrailingFooter(lines []string) (bodyEnd int, footerLines []string, hasRealFooter bool) {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	skipped := 0
	for end > 0 && skipped < 12 {
		l := lines[end-1]
		t := strings.TrimSpace(stripBoxBorders(l))
		if t == "" {
			end--
			skipped++
			continue
		}
		if menuNumberedRowRe.MatchString(l) || menuSubmitRowRe.MatchString(l) || agyYourAnswerRe.MatchString(l) || agyAmendInputLineRe.MatchString(l) {
			break
		}
		if isAgyFooterLine(l) {
			footerLines = append([]string{t}, footerLines...)
			hasRealFooter = true
			end--
			skipped++
			continue
		}
		// Allow two-line wrapped key-hint footer (e.g. narrow pane).
		if end >= 2 && !menuNumberedRowRe.MatchString(lines[end-2]) && !agyAmendInputLineRe.MatchString(lines[end-2]) && !agyYourAnswerRe.MatchString(lines[end-2]) {
			a := strings.TrimSpace(stripBoxBorders(lines[end-2]))
			if a != "" && isAgyFooterLine(a+" "+t) {
				footerLines = append([]string{a + " " + t}, footerLines...)
				hasRealFooter = true
				end -= 2
				skipped += 2
				continue
			}
		}
		if IsDecorativeLine(l) || IsStatusFooterLine(l) || IsScrollHint(l) {
			end--
			skipped++
			continue
		}
		break
	}
	return end, footerLines, hasRealFooter
}

// agyFindWriteInSection locates an active AskQuestionModel `Your answer:` edit
// block directly below the numbered options and above the trailing footer.
func agyFindWriteInSection(lines []string, bodyEnd int) (yaIdx int, ok bool) {
	if bodyEnd <= 1 {
		return -1, false
	}
	limit := bodyEnd - 14
	if limit < 0 {
		limit = 0
	}
	for i := bodyEnd - 1; i >= limit; i-- {
		l := lines[i]
		if agyYourAnswerRe.MatchString(l) {
			// Verify no numbered row or turn boundary appears below Your answer:,
			// and that a numbered menu exists directly above it.
			for j := i + 1; j < bodyEnd; j++ {
				if menuNumberedRowRe.MatchString(lines[j]) || isMenuTurnBoundary(lines[j]) {
					return -1, false
				}
			}
			// Find a numbered option row within 6 non-blank lines above yaIdx.
			seenNum := false
			nonBlank := 0
			for j := i - 1; j >= 0 && nonBlank < 6; j-- {
				t := strings.TrimSpace(stripBoxBorders(lines[j]))
				if t == "" || IsDecorativeLine(lines[j]) {
					continue
				}
				if menuNumberedRowRe.MatchString(lines[j]) || menuSubmitRowRe.MatchString(lines[j]) {
					seenNum = true
					break
				}
				nonBlank++
			}
			if seenNum {
				return i, true
			}
			return -1, false
		}
		if menuNumberedRowRe.MatchString(l) {
			break
		}
	}
	return -1, false
}

// agyHasAmendInputBelowOptions reports whether lines[:bodyEnd] shows a
// ToolConfirmationModel renderAmendInput prompt (`>` / `❯` / `›` box, even
// when empty) directly below a numbered choice block.
func agyHasAmendInputBelowOptions(lines []string, bodyEnd int) bool {
	if bodyEnd <= 1 {
		return false
	}
	limit := bodyEnd - 12
	if limit < 0 {
		limit = 0
	}
	sawPrompt := false
	for i := bodyEnd - 1; i >= limit; i-- {
		l := lines[i]
		if menuNumberedRowRe.MatchString(l) {
			return sawPrompt
		}
		if menuSubmitRowRe.MatchString(l) || agyYourAnswerRe.MatchString(l) {
			return false
		}
		if IsScrollHint(l) {
			continue
		}
		if agyAmendInputLineRe.MatchString(l) {
			sawPrompt = true
			continue
		}
		t := strings.TrimSpace(stripBoxBorders(l))
		if t == "" || IsDecorativeLine(l) {
			continue
		}
		// Allow wrapped continuation lines inside the amend EditArea below `> `.
		if sawPrompt {
			break
		}
	}
	return false
}

func agyClassifySubject(subject, footer string, menu *ParsedMenu, writeInActive bool) (isPerm bool, permCat string, isAsk bool, qCur, qTotal int) {
	lines := strings.Split(subject, "\n")
	hasQuestionRule := false
	for _, raw := range lines {
		t := strings.TrimSpace(stripBoxBorders(raw))
		if t == "" {
			continue
		}
		switch {
		case agyPermCmdHeaderRe.MatchString(t):
			isPerm = true
			permCat = "command"
		case agyPermEditHeaderRe.MatchString(t):
			isPerm = true
			if permCat == "" || permCat == "generic" {
				permCat = "file_edit"
			}
		case agyPermAccessHeaderRe.MatchString(t):
			isPerm = true
			if permCat == "" || permCat == "generic" {
				permCat = "file_access"
			}
		case agyPermGenericHeaderRe.MatchString(t):
			isPerm = true
			if permCat == "" {
				permCat = "generic"
			}
		}
		if m := agyQuestionFractionHeaderRe.FindStringSubmatch(t); m != nil {
			c, err1 := strconv.Atoi(m[1])
			tot, err2 := strconv.Atoi(m[2])
			if err1 == nil && err2 == nil && c >= 1 && tot >= 1 && c <= tot && tot <= 20 {
				qCur, qTotal = c, tot
			}
		}
		if agyQuestionRuleHeaderRe.MatchString(t) {
			hasQuestionRule = true
		}
	}
	if isPerm {
		return true, permCat, false, 0, 0
	}
	hasWriteInOpt := false
	hasCheckbox := false
	hasSubmitRow := false
	if menu != nil {
		for _, o := range menu.Options {
			if o.Checkbox {
				hasCheckbox = true
			}
			if o.IsSubmit {
				hasSubmitRow = true
			}
			if isAgyWriteInLabel(o.Label) {
				hasWriteInOpt = true
			}
		}
	}
	hasAskFooter := agyAskFooterCueRe.MatchString(footer)
	if qTotal > 0 || writeInActive {
		return false, "", true, qCur, qTotal
	}
	if hasCheckbox && (hasSubmitRow || hasAskFooter || hasQuestionRule) {
		return false, "", true, qCur, qTotal
	}
	if hasQuestionRule && (hasWriteInOpt || hasCheckbox || hasSubmitRow || hasAskFooter || strings.Contains(strings.ToLower(footer), "enter select")) {
		return false, "", true, qCur, qTotal
	}
	if hasWriteInOpt && (hasAskFooter || strings.Contains(strings.ToLower(footer), "enter select")) {
		return false, "", true, qCur, qTotal
	}
	return false, "", false, 0, 0
}

func isAgyWriteInLabel(label string) bool {
	lbl := strings.TrimSpace(stripTargetNumberLabel(label))
	lbl = strings.TrimSpace(menuCheckboxRe.ReplaceAllString(lbl, ""))
	lbl = strings.TrimSuffix(lbl, "...")
	lbl = strings.TrimSuffix(lbl, "…")
	return strings.EqualFold(strings.TrimSpace(lbl), "Write-in")
}

// agyDialogSubjectSlice isolates the active ToolConfirmationModel or
// AskQuestionModel dialog body directly above lines[top].
//
// In agy 1.6.1, ToolConfirmationModel.View() renders a top divider rule, then
// the command/file preview, then optional "Reason: outside workspace", then the
// confirmation question ("Run this command?", "Accept this file edit?", etc.),
// and finally the numbered options. We therefore NEVER truncate at the
// confirmation question when a top divider/box exists OR when no preview lines
// appear below the question (preview is above it). Only for rule-less dialogs
// where preview lines sit below the confirmation header do we anchor the
// subject at that header so widened scrollback above a rule-less prompt does
// not pollute Subject.
func agyDialogSubjectSlice(lines []string, top int) (int, []string) {
	if top <= 0 || len(lines) == 0 {
		return 0, nil
	}
	if top > len(lines) {
		top = len(lines)
	}
	bound := 0
	hasRuleBound := false
	permHeadIdx := -1
	hasPreviewBelowHead := false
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
			hasRuleBound = true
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
		// Keep AskQuestion titled rules (e.g. "── Question ──" / "── Question 1/2 ──")
		// inside the active dialog subject.
		if agyQuestionRuleHeaderRe.MatchString(trimmed) || agyQuestionFractionHeaderRe.MatchString(trimmed) {
			seenContent = true
			continue
		}
		if !indented && IsSolidRuleLine(l) {
			if seenContent {
				if isRuleInsideHeredoc(lines, i, top, 0) {
					continue
				}
				bound = i + 1
				hasRuleBound = true
				break
			}
			continue
		}
		if seenContent && !isAgyDiffBodyLine(l, trimmed) &&
			(menuNumberedRowRe.MatchString(l) || menuSubmitRowRe.MatchString(l) || isAgyFooterLine(l) || IsAskKeyHintLine(trimmed) || isCompleteMenuFooter(trimmed)) {
			if !isRuleInsideHeredoc(lines, i, top, 0) {
				bound = i + 1
				break
			}
		}
		if trimmed == "" || IsDecorativeLine(l) || IsBoxLine(l) || menuSpinnerLineRe.MatchString(trimmed) {
			continue
		}
		unboxed := stripBoxBorders(l)
		clean := strings.TrimSpace(unboxed)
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
		if permHeadIdx < 0 && leadSpaces <= 1 && menuPromptHeaderRe.MatchString(clean) && !isRuleInsideHeredoc(lines, i, top, 0) {
			permHeadIdx = i
			hasPreviewBelowHead = seenContent
			seenContent = true
			continue
		}
		if !agySecSandboxSafeRe.MatchString(clean) {
			seenContent = true
		}
	}
	subjStart := bound
	if !hasRuleBound && permHeadIdx >= bound && hasPreviewBelowHead {
		subjStart = permHeadIdx
	}
	return bound, lines[subjStart:top]
}

// ExtractAgySecurityWarning extracts prominent ToolConfirmationModel security
// warnings (sandbox bypass, outside-workspace reason, admin elevation) from
// the active dialog region of rawScreen.
func ExtractAgySecurityWarning(rawScreen string) string {
	rawLines, trimmed := agyRawAndTrimmedLines(rawScreen)
	if len(rawLines) == 0 {
		return ""
	}
	lines := trimmed
	var menu *ParsedMenu
	if len(trimmed) < len(rawLines) {
		if rd, definitive := checkAgyDialogReadyOnLines(trimmed); definitive {
			if rd.Ready && rd.Menu != nil {
				menu = rd.Menu
			}
		} else {
			lines = rawLines
			if rd2, _ := checkAgyDialogReadyOnLines(rawLines); rd2.Ready && rd2.Menu != nil {
				menu = rd2.Menu
			}
		}
	} else {
		lines = rawLines
		if rd2, _ := checkAgyDialogReadyOnLines(rawLines); rd2.Ready && rd2.Menu != nil {
			menu = rd2.Menu
		}
	}
	if len(lines) == 0 {
		return ""
	}
	start := len(lines) - 45
	if start < 0 {
		start = 0
	}
	// Narrow to the active dialog block above the bottom menu if a menu parses.
	if menu != nil && menu.MenuTop > 0 {
		floor, _ := agyDialogSubjectSlice(lines, menu.MenuTop)
		if floor > 0 || start == 0 {
			start = floor
		}
	}
	var out []string
	seen := make(map[string]struct{})
	add := func(s string) {
		s = normMenuText(s)
		if s == "" {
			return
		}
		key := strings.ToLower(s)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, s)
	}
	for i := start; i < len(lines); i++ {
		t := strings.TrimSpace(stripBoxBorders(lines[i]))
		if t == "" {
			continue
		}
		if agySecSandboxBypassRe.MatchString(t) || agySecSandboxSafeRe.MatchString(t) || agySecOutsideWsRe.MatchString(t) || agySecAdminElevRe.MatchString(t) {
			add(t)
		}
	}
	return strings.Join(out, "\n")
}

// ParseAgyDialogMeta inspects an Antigravity CLI screen capture (after
// stripping ActiveItemsModel / status footer) and returns structured dialog
// metadata including ExpandedView, AmendActive, WriteInActive, EscDisabled,
// permission/question classification, question progress, and security warnings.
func ParseAgyDialogMeta(rawScreen string) AgyDialogMeta {
	var meta AgyDialogMeta
	rawLines, trimmed := agyRawAndTrimmedLines(rawScreen)
	if len(rawLines) == 0 {
		return meta
	}
	meta.SecurityWarning = ExtractAgySecurityWarning(rawScreen)
	for _, l := range rawLines[max(0, len(rawLines)-40):] {
		t := strings.TrimSpace(stripBoxBorders(l))
		if agyEscDisabledHintRe.MatchString(t) || strings.Contains(t, "Accept this file edit?") {
			meta.EscDisabled = true
			break
		}
	}
	rd := checkAgyDialogReady(rawScreen)
	switch rd.Reason {
	case "agy_expanded_view":
		meta.ExpandedView = true
		return meta
	case "agy_amend_active":
		meta.AmendActive = true
		return meta
	}
	meta.WriteInActive = rd.AgyWriteInActive
	if rd.Ready && rd.Menu != nil {
		footer := rd.Menu.Footer
		if footer == "" {
			_, footerLines, _ := agySplitTrailingFooter(trimmed)
			if len(footerLines) == 0 {
				_, footerLines, _ = agySplitTrailingFooter(rawLines)
			}
			footer = strings.Join(footerLines, " · ")
		}
		isPerm, permCat, isAsk, qCur, qTotal := agyClassifySubject(rd.Menu.Subject, footer, rd.Menu, meta.WriteInActive)
		meta.IsPermission = isPerm
		meta.PermCategory = permCat
		meta.IsAskQuestion = isAsk
		meta.QuestionCur = qCur
		meta.QuestionTotal = qTotal
	}
	return meta
}

// agySubjectFromLines cleans an Antigravity dialog subject slice while
// preserving ASCII '|' (shell pipes) and CLI flags on command lines.
func agySubjectFromLines(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if trimmed == "" || IsDecorativeLine(l) || IsBoxLine(l) || menuSpinnerLineRe.MatchString(trimmed) {
			continue
		}
		clean := stripBoxBorders(l)
		clean = menuBlinkingMarkRe.ReplaceAllString(clean, "${1} ")
		t := strings.TrimSpace(clean)
		if t == "" {
			continue
		}
		if agyQuestionRuleHeaderRe.MatchString(t) || agyQuestionFractionHeaderRe.MatchString(t) {
			out = append(out, t)
			continue
		}
		// Only strip Unicode box-drawing chrome — NEVER trim ASCII '|' so
		// wrapped shell pipe commands (e.g. "echo ready |\n./deploy.sh") stay intact.
		if stripped := strings.Trim(t, " \t│╭╮╰╯─━┌┐└┘├┤"); stripped != "" {
			out = append(out, stripped)
		}
	}
	return strings.Join(out, "\n")
}

// parseAgyWriteInMenu parses the AskQuestionModel menu sitting above an active
// `Your answer:` block, returning a ParsedMenu with Kind == "agy_ask_writein"
// and OwnDraft populated with any visible draft lines typed below `Your answer:`.
func parseAgyWriteInMenu(lines []string, yaIdx, bodyEnd int, footerLines []string, hasRealFooter bool) (*ParsedMenu, bool) {
	if yaIdx <= 0 || !hasRealFooter {
		return nil, false
	}
	head := make([]string, 0, yaIdx+len(footerLines)+1)
	head = append(head, lines[:yaIdx]...)
	// Check whether any numbered row in the bottom block above yaIdx already
	// has a cursor marker; if EditArea took focus and no numbered row is marked,
	// mark the Write-in row (or last numbered row) so parseNumberedChoiceMenuAt
	// yields the enclosing AskQuestionModel options cleanly.
	hasCursor := false
	writeInRow := -1
	lastNumRow := -1
	for i := yaIdx - 1; i >= 0 && yaIdx-i <= 24; i-- {
		m := menuNumberedRowRe.FindStringSubmatch(lines[i])
		if m != nil {
			if lastNumRow < 0 {
				lastNumRow = i
			}
			if m[1] != "" {
				hasCursor = true
			}
			if writeInRow < 0 && isAgyWriteInLabel(m[3]) {
				writeInRow = i
			}
			continue
		}
		if lastNumRow >= 0 && (isMenuTurnBoundary(lines[i]) || IsUnindentedSolidPureRule(lines[i])) {
			break
		}
	}
	if !hasCursor {
		markIdx := writeInRow
		if markIdx < 0 {
			markIdx = lastNumRow
		}
		if markIdx >= 0 {
			l := head[markIdx]
			if strings.HasPrefix(l, "  ") {
				head[markIdx] = "› " + l[2:]
			} else {
				head[markIdx] = "› " + strings.TrimLeft(l, " \t")
			}
		}
	}
	head = append(head, "")
	head = append(head, footerLines...)
	m, ok := parseNumberedChoiceMenuAt(head, false, false, false, true, true)
	if !ok || m == nil {
		return nil, false
	}
	if m.MenuTop > 0 {
		_, subjSlice := agyDialogSubjectSlice(head, m.MenuTop)
		m.Subject = agySubjectFromLines(subjSlice)
		m.agyRawSubject = strings.Join(subjSlice, "\n")
	}
	m.Kind = "agy_ask_writein"
	if m.Footer == "" && len(footerLines) > 0 {
		m.Footer = strings.Join(footerLines, " · ")
	}
	if bodyEnd > len(lines) {
		bodyEnd = len(lines)
	}
	var draftLines []string
	for i := yaIdx + 1; i < bodyEnd; i++ {
		raw := lines[i]
		if IsDecorativeLine(raw) || IsBoxLine(raw) {
			continue
		}
		t := strings.TrimSpace(stripBoxBorders(raw))
		if t == "" {
			continue
		}
		if len(draftLines) == 0 {
			t = strings.TrimSpace(agyWriteInPromptPrefixRe.ReplaceAllString(t, ""))
			if t == "" {
				continue
			}
		}
		draftLines = append(draftLines, t)
	}
	m.OwnDraft = strings.Join(draftLines, "\n")
	return m, true
}

// parseAgyChoiceMenu parses an Antigravity CLI approval or AskQuestion menu
// while failing closed on ExpandedView and active ToolConfirmationModel Amend
// prompts, and preserving AskQuestionModel Write-in state as Kind="agy_ask_writein".
func parseAgyChoiceMenu(rawScreen string) (*ParsedMenu, bool) {
	rd := checkAgyDialogReady(rawScreen)
	if !rd.Ready || rd.Menu == nil {
		return nil, false
	}
	return rd.Menu, true
}

func checkAgyDialogReadyOnLines(lines []string) (DialogReadiness, bool) {
	if len(lines) == 0 {
		return DialogReadiness{Ready: false, Reason: "empty_screen"}, false
	}
	if agyHasExpandedView(lines) {
		return DialogReadiness{Ready: false, Reason: "agy_expanded_view"}, true
	}
	bodyEnd, footerLines, hasRealFooter := agySplitTrailingFooter(lines)
	footerJoined := strings.Join(footerLines, " · ")
	if yaIdx, ok := agyFindWriteInSection(lines, bodyEnd); ok {
		if !hasRealFooter {
			return DialogReadiness{Ready: false, Reason: "agy_missing_footer"}, false
		}
		m, mok := parseAgyWriteInMenu(lines, yaIdx, bodyEnd, footerLines, true)
		if !mok || m == nil {
			return DialogReadiness{Ready: false, Reason: "agy_dialog_not_ready"}, false
		}
		isPerm, _, isAsk, _, _ := agyClassifySubject(m.Subject, footerJoined, m, true)
		if isPerm || !isAsk {
			return DialogReadiness{Ready: false, Reason: "agy_dialog_not_ready"}, false
		}
		return DialogReadiness{Ready: true, Menu: m, AgyWriteInActive: true}, true
	}
	if agyHasAmendInputBelowOptions(lines, bodyEnd) {
		return DialogReadiness{Ready: false, Reason: "agy_amend_active"}, true
	}
	m, ok := parseNumberedChoiceMenuAt(lines, false, false, false, true, true)
	if !ok || m == nil {
		if mc, cok := parseCursorChoiceMenu(lines); cok && mc != nil {
			m = mc
			ok = true
		}
	}
	if !ok || m == nil {
		if _, looseOK := parseNumberedChoiceMenuAt(lines, false, false, false, true, false); looseOK {
			return DialogReadiness{Ready: false, Reason: "agy_missing_footer"}, false
		}
		return DialogReadiness{Ready: false, Reason: "agy_dialog_not_ready"}, false
	}
	if m.MenuTop > 0 {
		_, subjSlice := agyDialogSubjectSlice(lines, m.MenuTop)
		m.Subject = agySubjectFromLines(subjSlice)
		m.agyRawSubject = strings.Join(subjSlice, "\n")
	}
	if m.Footer == "" && footerJoined != "" {
		m.Footer = footerJoined
	}
	isPerm, _, isAsk, _, _ := agyClassifySubject(m.Subject, m.Footer, m, false)
	if isPerm && !isAsk && agyEnterSubmitRe.MatchString(m.Footer) && !agyEnterConfirmRe.MatchString(m.Footer) {
		return DialogReadiness{Ready: false, Reason: "agy_amend_active"}, true
	}
	return DialogReadiness{Ready: true, Menu: m}, true
}

func checkAgyDialogReady(rawScreen string) DialogReadiness {
	rawLines, trimmed := agyRawAndTrimmedLines(rawScreen)
	if len(rawLines) == 0 {
		return DialogReadiness{Ready: false, Reason: "empty_screen"}
	}
	if len(trimmed) < len(rawLines) {
		if rd, definitive := checkAgyDialogReadyOnLines(trimmed); definitive {
			return rd
		}
	}
	rd, _ := checkAgyDialogReadyOnLines(rawLines)
	return rd
}

func classifyAgyDialogKind(rd DialogReadiness) V2DialogKind {
	if !rd.Ready || rd.Menu == nil {
		return V2DialogUnknown
	}
	writeIn := rd.AgyWriteInActive || rd.Menu.Kind == "agy_ask_writein"
	isPerm, _, isAsk, _, _ := agyClassifySubject(rd.Menu.Subject, rd.Menu.Footer, rd.Menu, writeIn)
	if isPerm {
		return V2DialogPermission
	}
	if isAsk {
		return V2DialogQuestion
	}
	return V2DialogNonTool
}

func isAgyQuestionToolName(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "ask_question", "askuserquestion":
		return true
	default:
		return false
	}
}

func isAgyCommandToolName(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "bash", "run_command":
		return true
	default:
		return false
	}
}

func isAgyFileEditToolName(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "edit", "write", "multiedit", "edit_file", "write_file", "replace_file_content", "multi_replace_file_content":
		return true
	default:
		return false
	}
}

// AgyToolCompatibleWithDialog reports whether an Antigravity CLI pending tool
// call name is compatible with the ready dialog currently rendered on screen.
func AgyToolCompatibleWithDialog(toolName string, rd DialogReadiness) bool {
	if !rd.Ready || rd.Menu == nil {
		return false
	}
	name := strings.TrimSpace(toolName)
	if name == "" {
		return false
	}
	dk := classifyAgyDialogKind(rd)
	switch dk {
	case V2DialogQuestion:
		return isAgyQuestionToolName(name)
	case V2DialogPermission:
		if isAgyQuestionToolName(name) {
			return false
		}
		_, permCat, _, _, _ := agyClassifySubject(rd.Menu.Subject, rd.Menu.Footer, rd.Menu, false)
		switch permCat {
		case "command":
			return isAgyCommandToolName(name)
		case "file_edit":
			return isAgyFileEditToolName(name)
		case "file_access", "generic", "":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func agyDialogStepKey(rd DialogReadiness) string {
	if !rd.Ready || rd.Menu == nil || classifyAgyDialogKind(rd) != V2DialogQuestion {
		return ""
	}
	writeIn := rd.AgyWriteInActive || rd.Menu.Kind == "agy_ask_writein"
	_, _, _, qCur, qTotal := agyClassifySubject(rd.Menu.Subject, rd.Menu.Footer, rd.Menu, writeIn)
	var subjLines []string
	for _, raw := range strings.Split(rd.Menu.Subject, "\n") {
		t := collapseStepWhitespace(stripBoxBorders(raw))
		if t == "" {
			continue
		}
		if m := agyQuestionFractionHeaderRe.FindStringSubmatch(t); m != nil {
			if rest := collapseStepWhitespace(m[3]); rest != "" {
				subjLines = append(subjLines, rest)
			}
			continue
		}
		if agyQuestionRuleHeaderRe.MatchString(t) {
			continue
		}
		subjLines = append(subjLines, t)
	}
	var b strings.Builder
	b.WriteString("agy_q")
	if qTotal > 0 {
		b.WriteString("|q=")
		b.WriteString(strconv.Itoa(qCur))
		b.WriteByte('/')
		b.WriteString(strconv.Itoa(qTotal))
	}
	if len(subjLines) > 0 {
		b.WriteByte('|')
		b.WriteString(strings.Join(subjLines, "\n"))
	}
	if writeIn {
		b.WriteString("|writein=1")
	} else {
		b.WriteString("|writein=0")
	}
	if isMultiSelectDialog(rd) {
		var cs []int
		for _, o := range rd.Menu.Options {
			if o.Checkbox && o.Checked {
				cs = append(cs, o.Number)
			}
		}
		slices.Sort(cs)
		b.WriteString("|checked=")
		for i, n := range cs {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Itoa(n))
		}
	}
	if writeIn && rd.Menu != nil {
		b.WriteString("|draft=")
		b.WriteString(collapseStepWhitespace(rd.Menu.OwnDraft))
	}
	return b.String()
}

func isAgyIntermediateQuestionStep(rd DialogReadiness) bool {
	if !rd.Ready || rd.Menu == nil || classifyAgyDialogKind(rd) != V2DialogQuestion {
		return false
	}
	writeIn := rd.AgyWriteInActive || rd.Menu.Kind == "agy_ask_writein"
	_, _, _, qCur, qTotal := agyClassifySubject(rd.Menu.Subject, rd.Menu.Footer, rd.Menu, writeIn)
	return qCur >= 1 && qTotal > 1 && qCur < qTotal
}

func isAgyWriteInDigitAction(rd DialogReadiness, keys []string) bool {
	if !rd.Ready || rd.Menu == nil || classifyAgyDialogKind(rd) != V2DialogQuestion {
		return false
	}
	digit, ok := menuDigitKey(keys)
	if !ok {
		return false
	}
	for _, opt := range rd.Menu.Options {
		if opt.Number == digit {
			return isAgyWriteInLabel(opt.Label)
		}
	}
	return false
}

type agyTrackedCall struct {
	synthID  string
	stepIdx  int
	callIdx  int
	rawName  string
	toolName string
	cmd      string
	cwd      string
	asks     []Ask
	complete bool
}

// AgyCallScope derives a canonical session scope string from sid / logPath so
// synthetic agy call IDs cannot replay across sessions sharing the same
// stepIndex, callIdx, and command text.
func AgyCallScope(sid, logPath string) string {
	s := strings.ToLower(strings.TrimSpace(sid))
	if s != "" && s != "none" {
		return s
	}
	lp := strings.TrimSpace(logPath)
	if lp == "" {
		return ""
	}
	if m := agyBrainUUIDRe.FindStringSubmatch(lp); m != nil {
		return strings.ToLower(m[1])
	}
	return lp
}

func agySynthesizeCallID(scope string, stepIdx, callIdx int, rawName, toolName, cmd string, asks []Ask) string {
	cleanTool := agySanitizeIDPartRe.ReplaceAllString(strings.TrimSpace(toolName), "_")
	cleanTool = strings.Trim(cleanTool, "_")
	if cleanTool == "" {
		cleanTool = "tool"
	}
	if len(cleanTool) > 40 {
		cleanTool = cleanTool[:40]
	}
	payload := cmd
	if len(asks) > 0 {
		if b, err := json.Marshal(asks); err == nil {
			payload = string(b)
		}
	}
	rawCanon := strings.ToLower(strings.TrimSpace(rawName))
	if rawCanon == "" {
		rawCanon = strings.ToLower(cleanTool)
	}
	hashInput := rawCanon + "\x00" + payload
	if sc := strings.TrimSpace(scope); sc != "" {
		hashInput = sc + "\x00" + hashInput
	}
	sum := sha256.Sum256([]byte(hashInput))
	hash16 := hex.EncodeToString(sum[:8])
	return fmt.Sprintf("agy:%d:%d:%s:%s", stepIdx, callIdx, cleanTool, hash16)
}

type agyTranscriptPendingState struct {
	pending   []agyTrackedCall
	answered  map[string]bool
	sawMalBad bool
}

func parseAgyTranscriptPending(raw []byte, scope string) agyTranscriptPendingState {
	lines := bytes.Split(raw, []byte("\n"))
	var st agyTranscriptPendingState
	st.answered = make(map[string]bool)
	sawPlanner := false
	plannerOrdinal := 0

	for i, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var r agyRow
		if json.Unmarshal(line, &r) != nil || r.Type == "" {
			if i == 0 && !sawPlanner {
				continue
			}
			if sawPlanner {
				st.pending = nil
				st.sawMalBad = true
				return st
			}
			continue
		}
		switch r.Type {
		case "USER_INPUT":
			if !strings.Contains(r.Content, "<USER_REQUEST>") && strings.Contains(r.Content, "<SYSTEM_MESSAGE>") {
				continue
			}
			for _, p := range st.pending {
				st.answered[p.synthID] = true
			}
			st.pending = nil
		case "ERROR_MESSAGE":
			for _, p := range st.pending {
				st.answered[p.synthID] = true
			}
			st.pending = nil
		case "PLANNER_RESPONSE":
			sawPlanner = true
			plannerOrdinal++
			stepIdx := r.StepIndex
			if stepIdx <= 0 {
				stepIdx = plannerOrdinal
			}
			st.pending = nil
			if len(r.ToolCalls) > 0 {
				st.pending = make([]agyTrackedCall, 0, len(r.ToolCalls))
				for idx, tc := range r.ToolCalls {
					tn, cmd, cwd, asks, complete := agyExtractPendingCall(tc)
					synthID := agySynthesizeCallID(scope, stepIdx, idx, tc.Name, tn, cmd, asks)
					st.pending = append(st.pending, agyTrackedCall{
						synthID:  synthID,
						stepIdx:  stepIdx,
						callIdx:  idx,
						rawName:  tc.Name,
						toolName: tn,
						cmd:      cmd,
						cwd:      cwd,
						asks:     asks,
						complete: complete,
					})
				}
			}
		case "GENERIC":
			if len(st.pending) > 1 {
				body := agyStripTimestamps(r.Content)
				if named := agyErrorNamedTool(r, body); named != "" && st.pending[0].rawName != named {
					matched := false
					for idx := 1; idx < len(st.pending); idx++ {
						if st.pending[idx].rawName == named {
							st.answered[st.pending[idx].synthID] = true
							st.pending = append(st.pending[:idx], st.pending[idx+1:]...)
							matched = true
							break
						}
					}
					if matched {
						continue
					}
				}
			}
			if len(st.pending) > 0 {
				st.answered[st.pending[0].synthID] = true
				st.pending = st.pending[1:]
			}
		}
	}
	return st
}

func agyPendingCandidates(pending []agyTrackedCall) []AgyPendingCandidate {
	cands := make([]AgyPendingCandidate, 0, min(len(pending), maxAgyPendingCandidates))
	for _, tc := range pending {
		if len(cands) >= maxAgyPendingCandidates {
			break
		}
		if tc.toolName == "" {
			continue
		}
		cands = append(cands, AgyPendingCandidate{
			ToolName: tc.toolName,
			Command:  tc.cmd,
			CWD:      tc.cwd,
		})
	}
	return cands
}

func agyStripPreviewEllipsis(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "...")
	s = strings.TrimSuffix(s, "…")
	return strings.TrimSpace(s)
}

func agyCompactAlphaNum(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '/' || r == '.' || r == '_' || r == '-' || r > 0x7f {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func agyCompactCommand(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isAgyDiffBodyLine(raw, trimmed string) bool {
	if agyDiffNumLineRe.MatchString(trimmed) || agyDiffUnifiedLineRe.MatchString(trimmed) {
		return true
	}
	return false
}

func isAgyStatFilenameToken(p string) bool {
	if p == "" || strings.HasPrefix(p, "+") || strings.HasPrefix(p, "-") || strings.HasSuffix(p, ":") {
		return false
	}
	hasLetter := false
	for _, r := range p {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r > 0x7f {
			hasLetter = true
		} else if (r >= '0' && r <= '9') || r == '/' || r == '.' || r == '_' || r == '-' || r == '~' {
			// valid filename / path character
		} else {
			return false
		}
	}
	if !hasLetter {
		return false
	}
	switch strings.ToLower(p) {
	case "total", "lines", "line", "changes", "change", "changed", "diff", "file", "files", "summary", "insertions", "deletions", "added", "removed":
		return false
	}
	return true
}

func agySubjectPreviewLines(subject string) (cmdLines, explicitPaths, loosePaths, questionLines []string, hasCmdLabel bool) {
	rawLines := strings.Split(subject, "\n")

	// Locate the first structural command label ("Requesting permission for:",
	// "Full command:", or "Command:"). When present, command preview lines MUST
	// only be collected from cmdLabelIdx onward so wrapped Reason:/Warning:
	// paragraphs above it never pollute cmdLines.
	cmdLabelIdx := -1
	hasPermCmdHeader := false
	hasPermFileHeader := false
	for i, raw := range rawLines {
		unboxed := stripBoxBorders(raw)
		t := strings.TrimSpace(unboxed)
		if t == "" || IsDecorativeLine(raw) {
			continue
		}
		isIndented := strings.HasPrefix(unboxed, "  ") || strings.HasPrefix(unboxed, "\t")
		if !isIndented && agyPermCmdHeaderRe.MatchString(t) {
			hasPermCmdHeader = true
		}
		if !isIndented && (agyPermEditHeaderRe.MatchString(t) || agyPermAccessHeaderRe.MatchString(t)) {
			hasPermFileHeader = true
		}
		if !isIndented && cmdLabelIdx < 0 && agyPreviewCmdLabelRe.MatchString(t) {
			cmdLabelIdx = i
		}
	}
	hasCmdLabel = cmdLabelIdx >= 0
	isCmdDialog := hasPermCmdHeader || (cmdLabelIdx >= 0 && !hasPermFileHeader)

	inMetaParagraph := false
	inCmdSection := cmdLabelIdx < 0
	sawBlankInCmd := false
	for i, raw := range rawLines {
		unboxed := stripBoxBorders(raw)
		t := strings.TrimSpace(unboxed)
		if t == "" {
			inMetaParagraph = false
			if inCmdSection && len(cmdLines) > 0 {
				sawBlankInCmd = true
			}
			continue
		}
		if IsDecorativeLine(raw) {
			inMetaParagraph = false
			continue
		}
		isIndented := strings.HasPrefix(unboxed, "  ") || strings.HasPrefix(unboxed, "\t")
		if isCmdDialog && cmdLabelIdx >= 0 && i > cmdLabelIdx && inCmdSection {
			if !isIndented && (agyPermCmdHeaderRe.MatchString(t) || agyPermGenericHeaderRe.MatchString(t) ||
				agyPermEditHeaderRe.MatchString(t) || agyPermAccessHeaderRe.MatchString(t) ||
				agySecSandboxSafeRe.MatchString(t) || agySecOutsideWsRe.MatchString(t)) {
				inMetaParagraph = false
				inCmdSection = false
				continue
			}
			if sawBlankInCmd && !isIndented && agyCmdHintSkipRe.MatchString(t) {
				inCmdSection = false
				inMetaParagraph = true
				continue
			}
			sawBlankInCmd = false
			cmdLines = append(cmdLines, t)
			questionLines = append(questionLines, t)
			for _, pm := range agyPreviewPathTokenRe.FindAllStringSubmatch(t, -1) {
				if p := strings.TrimSpace(pm[1]); p != "" {
					loosePaths = append(loosePaths, p)
				}
			}
			continue
		}
		if agyPermCmdHeaderRe.MatchString(t) || agyPermEditHeaderRe.MatchString(t) || agyPermAccessHeaderRe.MatchString(t) ||
			agySecSandboxSafeRe.MatchString(t) || agySecOutsideWsRe.MatchString(t) {
			inMetaParagraph = false
			if cmdLabelIdx >= 0 && i > cmdLabelIdx {
				inCmdSection = false
			}
			continue
		}
		if m := agyQuestionFractionHeaderRe.FindStringSubmatch(t); m != nil {
			inMetaParagraph = false
			if rest := strings.TrimSpace(m[3]); rest != "" {
				questionLines = append(questionLines, rest)
			}
			continue
		}
		if agyQuestionRuleHeaderRe.MatchString(t) {
			inMetaParagraph = false
			continue
		}
		inCmdPreview := isCmdDialog && (cmdLabelIdx < 0 || (i > cmdLabelIdx && inCmdSection))
		if !inCmdPreview {
			if m := agyPreviewPathLabelRe.FindStringSubmatch(t); m != nil {
				inMetaParagraph = false
				p := strings.TrimSpace(agyPreviewPathStatsTailRe.ReplaceAllString(m[1], ""))
				if p != "" {
					explicitPaths = append(explicitPaths, p)
				}
				continue
			}
			if m := agyPreviewFileStatLineRe.FindStringSubmatch(t); m != nil {
				p := strings.TrimSpace(m[1])
				if isAgyStatFilenameToken(p) {
					inMetaParagraph = false
					explicitPaths = append(explicitPaths, p)
					continue
				}
			}
		}
		if !isIndented {
			if m := agyPreviewCmdLabelRe.FindStringSubmatch(t); m != nil {
				inMetaParagraph = false
				if i == cmdLabelIdx {
					inCmdSection = true
				}
				if rest := strings.TrimSpace(m[1]); rest != "" && inCmdSection {
					sawBlankInCmd = false
					cmdLines = append(cmdLines, rest)
				}
				continue
			}
		}
		if agyPermGenericHeaderRe.MatchString(t) {
			inMetaParagraph = false
			if cmdLabelIdx >= 0 && i > cmdLabelIdx {
				inCmdSection = false
			}
			continue
		}
		if !inCmdPreview && isAgyDiffBodyLine(raw, t) {
			inMetaParagraph = false
			continue
		}
		if agyCmdHintSkipRe.MatchString(t) && (!isCmdDialog || (!isIndented && (len(cmdLines) == 0 || sawBlankInCmd))) {
			if cmdLabelIdx >= 0 && i > cmdLabelIdx {
				inCmdSection = false
			}
			if !isIndented {
				inMetaParagraph = true
			}
			continue
		}
		if inMetaParagraph {
			if !isIndented {
				continue
			}
			inMetaParagraph = false
		}
		if inCmdSection {
			sawBlankInCmd = false
			cmdLines = append(cmdLines, t)
		}
		questionLines = append(questionLines, t)
		if cmdLabelIdx < 0 || inCmdSection {
			for _, pm := range agyPreviewPathTokenRe.FindAllStringSubmatch(t, -1) {
				if p := strings.TrimSpace(pm[1]); p != "" {
					loosePaths = append(loosePaths, p)
				}
			}
		}
	}
	return cmdLines, explicitPaths, loosePaths, questionLines, hasCmdLabel
}

func agyCommandMatchesScreenPreview(cmdLines []string, hasCmdLabel bool, rawSubject, candCmd string, strict bool) bool {
	ct := collapseStepWhitespace(candCmd)
	if ct == "" {
		return false
	}
	// !hasCmdLabel: command header scrolled off the top of a short viewport.
	// Concurrent multi-command disambiguation MUST fail closed before any
	// exact/suffix/substring comparison because the leading lines of a
	// multi-line command may have scrolled off, leaving a tail identical to a
	// sibling pending command.
	if strict && !hasCmdLabel {
		return false
	}
	cleaned := make([]string, 0, len(cmdLines))
	truncated := false
	for _, raw := range cmdLines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if t == "..." || t == "…" {
			truncated = true
			continue
		}
		t = strings.TrimSpace(strings.TrimPrefix(t, "$ "))
		if t == "" {
			continue
		}
		cleaned = append(cleaned, t)
	}
	if len(cleaned) == 0 {
		return !strict
	}
	joined := collapseStepWhitespace(strings.Join(cleaned, " "))
	if joined == "" {
		return !strict
	}
	if strings.HasSuffix(joined, "...") || strings.HasSuffix(joined, "…") {
		truncated = true
	}
	if strings.EqualFold(joined, ct) {
		return true
	}
	joinedComp := agyCompactCommand(joined)
	ctComp := agyCompactCommand(ct)
	if joinedComp != "" && joinedComp == ctComp {
		return true
	}
	sp := agyStripPreviewEllipsis(joined)
	spComp := agyCompactCommand(sp)
	if sp == "" || spComp == "" {
		return !strict
	}
	if hasCmdLabel {
		// "Requesting permission for:" / "Full command:" / "Command:" is visible
		// on screen, so the command did not scroll off the top: non-truncated
		// previews require exact match (already checked above); truncated
		// previews may ONLY prefix-match and NEVER arbitrary substring-match.
		if !truncated {
			return false
		}
		if strict && len([]rune(spComp)) < 6 {
			return false
		}
		return strings.HasPrefix(strings.ToLower(ct), strings.ToLower(sp)) || strings.HasPrefix(ctComp, spComp)
	}
	// !hasCmdLabel: command header scrolled off the top of a short viewport.
	// Concurrent multi-command disambiguation MUST fail closed because
	// distinguishing command binary/flags at the start may have scrolled off.
	if strict {
		return false
	}
	if len([]rune(spComp)) < 12 {
		return false
	}
	if !truncated {
		return strings.HasSuffix(ctComp, spComp)
	}
	return strings.Contains(ctComp, spComp)
}

func agyTextMatchesCandidatePreview(screenPreview, candText string, strict bool) bool {
	sp := agyStripPreviewEllipsis(collapseStepWhitespace(screenPreview))
	ct := collapseStepWhitespace(candText)
	if sp == "" {
		return !strict
	}
	if strict && len([]rune(sp)) < 3 {
		return false
	}
	if ct == "" {
		return false
	}
	spLow := strings.ToLower(sp)
	ctLow := strings.ToLower(ct)
	if strings.Contains(ctLow, spLow) || strings.Contains(spLow, ctLow) {
		return true
	}
	// Handle narrow-pane soft wrapping where whitespace may have been inserted
	// mid-token or dropped at a line break.
	spComp := agyCompactAlphaNum(sp)
	ctComp := agyCompactAlphaNum(ct)
	if len(spComp) >= 3 && (strings.Contains(ctComp, spComp) || strings.Contains(spComp, ctComp)) {
		return true
	}
	// Handle multi-line preview where only the first visible line(s) match a
	// truncated prefix of candText (full visible length, no 24-char cap).
	if len(spComp) >= 6 && len(ctComp) >= 6 && strings.HasPrefix(ctComp, spComp) {
		return true
	}
	return false
}

func agySinglePathMatchesCandidate(cp, rawHint string, strict bool) bool {
	rawTrim := strings.TrimSpace(rawHint)
	truncated := strings.HasSuffix(rawTrim, "...") || strings.HasSuffix(rawTrim, "…")
	h := normalizePatchMatchPath(agyStripPreviewEllipsis(rawTrim))
	if h == "" {
		return false
	}
	if patchPathMatchesScreenPath(cp, h) {
		return true
	}
	if strict {
		if truncated && len(h) >= 4 && (strings.HasPrefix(cp, h) || strings.HasSuffix(cp, h)) {
			return true
		}
		return false
	}
	cpBase := path.Base(cp)
	if strings.HasSuffix(cp, "/"+h) || cp == h || (cpBase != "" && h == cpBase) {
		return true
	}
	if truncated && (strings.HasPrefix(cp, h) || strings.HasSuffix(cp, h)) {
		return true
	}
	return false
}

func agyFilePathMatchesCandidate(explicitPaths, loosePaths []string, candPath string, strict bool) bool {
	cp := normalizePatchMatchPath(candPath)
	if cp == "" {
		return !strict
	}
	if len(explicitPaths) > 0 {
		matchedAny := false
		for _, rawHint := range explicitPaths {
			if strings.TrimSpace(rawHint) == "" {
				continue
			}
			if !agySinglePathMatchesCandidate(cp, rawHint, strict) {
				return false
			}
			matchedAny = true
		}
		if matchedAny {
			return true
		}
		return !strict
	}
	if len(loosePaths) == 0 {
		return !strict
	}
	for _, rawHint := range loosePaths {
		if agySinglePathMatchesCandidate(cp, rawHint, strict) {
			return true
		}
	}
	return false
}

// agyCallMatchesScreenPreview checks whether cand is consistent with the
// visible dialog preview on rd. When strict is true (multi-pending
// disambiguation), a concrete, non-empty preview match is required.
func agyCallMatchesScreenPreview(cand agyTrackedCall, rd DialogReadiness, strict bool) bool {
	if !rd.Ready || rd.Menu == nil {
		return false
	}
	subj := rd.Menu.agyRawSubject
	if subj == "" {
		subj = rd.Menu.Subject
	}
	cmdLines, explicitPaths, loosePaths, qLines, hasCmdLabel := agySubjectPreviewLines(subj)
	switch {
	case isAgyQuestionToolName(cand.toolName):
		qPreview := strings.Join(qLines, " ")
		if strings.TrimSpace(qPreview) == "" {
			return !strict
		}
		for _, a := range cand.asks {
			if agyTextMatchesCandidatePreview(qPreview, a.Question, strict) {
				return true
			}
			// Also check individual lines when a header/description precedes the question.
			for _, ql := range qLines {
				if len([]rune(strings.TrimSpace(ql))) >= 4 && agyTextMatchesCandidatePreview(ql, a.Question, strict) {
					return true
				}
			}
		}
		if len(cand.asks) == 0 && cand.cmd != "" {
			return agyTextMatchesCandidatePreview(qPreview, cand.cmd, strict)
		}
		return false

	case isAgyCommandToolName(cand.toolName):
		return agyCommandMatchesScreenPreview(cmdLines, hasCmdLabel, rd.Menu.Subject, cand.cmd, strict)

	case isAgyFileEditToolName(cand.toolName) || strings.EqualFold(cand.toolName, "Read") || strings.EqualFold(cand.toolName, "read_file"):
		if len(explicitPaths) > 0 || len(loosePaths) > 0 {
			return agyFilePathMatchesCandidate(explicitPaths, loosePaths, cand.cmd, strict)
		}
		if len(cmdLines) > 0 {
			return agyTextMatchesCandidatePreview(strings.Join(cmdLines, " "), cand.cmd, strict)
		}
		return !strict

	default:
		if len(cmdLines) == 0 {
			return !strict
		}
		joined := strings.Join(cmdLines, " ")
		if agyTextMatchesCandidatePreview(joined, cand.cmd, strict) || agyTextMatchesCandidatePreview(joined, cand.toolName, strict) || agyTextMatchesCandidatePreview(joined, cand.rawName, strict) {
			return true
		}
		return false
	}
}

// ResolveAgyCallV2 resolves a deterministic synthetic V2 call_id for a ready
// Antigravity CLI dialog from transcript_full.jsonl tail bytes without session
// scoping (retained for pure unit tests).
func ResolveAgyCallV2(raw []byte, rawScreen string) (AgyInstanceMatch, DialogReadiness) {
	return ResolveAgyCallV2Scoped(raw, "", rawScreen)
}

// ResolveAgyCallV2Scoped resolves a deterministic session-scoped synthetic V2
// call_id for a ready Antigravity CLI dialog from transcript_full.jsonl tail bytes.
//
// Fail-closed contract:
//   - Non-ready dialog or non-tool dialog -> InstanceNotFound.
//   - Malformed JSONL after PLANNER_RESPONSE -> InstanceNotFound.
//   - Single pending call: must be complete, compatible with dialog kind/category,
//     and non-contradicting with any visible screen preview -> InstanceOK.
//   - Multiple pending calls: binds ONLY when strictly 1 compatible complete
//     candidate positively and uniquely matches the concrete screen preview;
//     otherwise fails closed with InstanceAmbiguous and returns Candidates.
func ResolveAgyCallV2Scoped(raw []byte, scope, rawScreen string) (AgyInstanceMatch, DialogReadiness) {
	rd := CheckDialogReady("agy", rawScreen)
	if !rd.Ready {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	dk := classifyAgyDialogKind(rd)
	if dk != V2DialogPermission && dk != V2DialogQuestion {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	st := parseAgyTranscriptPending(raw, scope)
	if st.sawMalBad || len(st.pending) == 0 {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	if len(st.pending) == 1 {
		cand := st.pending[0]
		if !cand.complete || !AgyToolCompatibleWithDialog(cand.toolName, rd) {
			return AgyInstanceMatch{Status: InstanceNotFound}, rd
		}
		if !agyCallMatchesScreenPreview(cand, rd, false) {
			return AgyInstanceMatch{Status: InstanceNotFound}, rd
		}
		return AgyInstanceMatch{
			Status:   InstanceOK,
			CallID:   cand.synthID,
			ToolName: cand.toolName,
			Command:  cand.cmd,
			CWD:      cand.cwd,
			Asks:     cand.asks,
		}, rd
	}

	// Multiple concurrent pending tool calls: filter by dialog compatibility,
	// then require a strictly unique positive screen-preview match.
	var compat []agyTrackedCall
	for _, c := range st.pending {
		if AgyToolCompatibleWithDialog(c.toolName, rd) {
			compat = append(compat, c)
		}
	}
	if len(compat) == 0 {
		return AgyInstanceMatch{
			Status:     InstanceNotFound,
			Candidates: agyPendingCandidates(st.pending),
		}, rd
	}
	var strictMatches []agyTrackedCall
	for _, c := range compat {
		if !c.complete {
			// Incomplete compatible candidate cannot be ruled out: fail closed.
			return AgyInstanceMatch{
				Status:     InstanceAmbiguous,
				Candidates: agyPendingCandidates(st.pending),
			}, rd
		}
		if agyCallMatchesScreenPreview(c, rd, true) {
			strictMatches = append(strictMatches, c)
		}
	}
	if len(strictMatches) == 1 {
		cand := strictMatches[0]
		return AgyInstanceMatch{
			Status:     InstanceOK,
			CallID:     cand.synthID,
			ToolName:   cand.toolName,
			Command:    cand.cmd,
			CWD:        cand.cwd,
			Asks:       cand.asks,
			Candidates: agyPendingCandidates(st.pending),
		}, rd
	}
	return AgyInstanceMatch{
		Status:     InstanceAmbiguous,
		Candidates: agyPendingCandidates(st.pending),
	}, rd
}

// VerifyAgyCallPendingV2 confirms before sending keys that wantCallID has not
// already received a GENERIC tool result (or been wiped by USER_INPUT /
// ERROR_MESSAGE) AND resolves uniquely to wantCallID against the live ready
// Antigravity CLI screen (unscoped compatibility wrapper).
func VerifyAgyCallPendingV2(raw []byte, wantCallID, rawScreen string) (AgyInstanceMatch, DialogReadiness) {
	return VerifyAgyCallPendingV2Scoped(raw, "", wantCallID, rawScreen)
}

// VerifyAgyCallPendingV2Scoped confirms before sending keys that wantCallID
// (computed under session scope) is still pending and resolves uniquely against
// the live ready Antigravity CLI screen.
func VerifyAgyCallPendingV2Scoped(raw []byte, scope, wantCallID, rawScreen string) (AgyInstanceMatch, DialogReadiness) {
	rd := CheckDialogReady("agy", rawScreen)
	if wantCallID == "" {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	st := parseAgyTranscriptPending(raw, scope)
	if st.sawMalBad {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	if st.answered[wantCallID] {
		return AgyInstanceMatch{
			Status: InstanceAnswered,
			CallID: wantCallID,
		}, rd
	}
	match, rd := ResolveAgyCallV2Scoped(raw, scope, rawScreen)
	if !rd.Ready {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	switch match.Status {
	case InstanceOK:
		if match.CallID != wantCallID {
			match.Status = InstanceSuperseded
			return match, rd
		}
		return match, rd
	case InstanceAmbiguous:
		return match, rd
	default:
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
}
