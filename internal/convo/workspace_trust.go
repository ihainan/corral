package convo

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
)

// WorkspaceTrustInfo holds the structured result of parsing a startup
// workspace trust confirmation screen for Antigravity CLI ("agy"), Claude Code
// ("claude"), or Codex ("codex").
type WorkspaceTrustInfo struct {
	Agent         string
	WorkspacePath string
	SelectedRow   int
	TrustRow      int
	ExitRow       int
	Digest        string // 16-char lowercase hex SHA-256 (cursor-invariant)
}

// StartupUpdateInfo holds the structured result of parsing a standalone
// startup "Update available" prompt for Codex or Claude Code.
type StartupUpdateInfo struct {
	Agent       string
	Title       string
	SelectedRow int
	SkipRow     int
	Digest      string // 16-char lowercase hex SHA-256 (cursor-invariant)
}

var (
	// Shared anti-spoof patterns rejecting turn boundaries, tool approvals,
	// AskUserQuestion widgets, and plan confirmations.
	wsTurnPrefixRe    = regexp.MustCompile(`^[ \t]*(?:●|⏺|⎿|•|■)[ \t]`)
	wsToolSpoofLineRe = regexp.MustCompile(`(?i)(?:^(?:bash|shell|terminal)\s+command\b|^(?:edit|write|read|create|delete|update|run)\s+(?:file|command)\b|\bdo\s+you\s+want\s+to\s+(?:proceed|run|make\s+this\s+edit)\b|\bwould\s+you\s+like\s+to\s+run\b|\bapply\s+patch\b|\ballow\s+command\b|\btab\s+to\s+amend\b|\besc(?:ape)?\s+(?:to\s+)?deny\b|\bshift\+tab\b|\bspace\s+to\s+toggle\b|\bto\s+navigate\s+questions\b|\bto\s+switch\s+questions\b|[☐☑]|\btype\s+something\b|\bchat\s+about\s+this\b|\bsubmit\s+all\b|\bimplement\s+this\s+plan\b|\bready\s+to\s+code\?|\bplan\s+to\s+implement\b)`)
	wsShellCmdLineRe  = regexp.MustCompile(`^[ \t]*\$[ \t]+\S`)
	wsCheckboxOptRe   = regexp.MustCompile(`^\[[ ✔✓xX]\]\s+`)

	// Claude startup workspace trust patterns.
	clTrustQLineRe        = regexp.MustCompile(`(?i)^do\s+you\s+trust\s+(?:the\s+(?:files|contents)\s+in\s+this\s+(?:folder|project|directory)|this\s+(?:folder|project|directory))\?`)
	clTrustYesOptRe       = regexp.MustCompile(`(?i)^yes,\s*(?:i\s+)?trust\s+this\s+folder$`)
	clTrustYesProceedRe   = regexp.MustCompile(`(?i)^yes,\s*proceed$`)
	clTrustNoOptRe        = regexp.MustCompile(`(?i)^no,\s*exit$`)
	clTrustFooterCfmRe    = regexp.MustCompile(`(?i)\benter\s+(?:to\s+)?confirm\b`)
	clTrustFooterRejectRe = regexp.MustCompile(`(?i)\btab\s+to\s+amend\b|\besc(?:ape)?\s+(?:to\s+)?deny\b|\b1-[2-9]\s+select\b|\bspace\s+to\s+toggle\b|\bto\s+navigate\s+questions\b|\bto\s+switch\b`)

	// Codex startup workspace trust patterns.
	cxFolderAccessRe     = regexp.MustCompile(`(?i)^folder\s+access$`)
	cxYouAreInRe         = regexp.MustCompile(`(?i)^(?:[>›❯]\s*)?you\s+are\s+in\s+(.+)$`)
	cxTrustQLineRe       = regexp.MustCompile(`(?i)(?:^trust\s+this\s+folder\?|^do\s+you\s+trust\s+(?:the\s+contents\s+of\s+this\s+(?:directory|folder|project)|this\s+(?:directory|folder|project))\?)`)
	cxTrustYesOptRe      = regexp.MustCompile(`(?i)^(?:trust\s+and\s+continue|yes,\s*(?:i\s+)?trust\s+this\s+(?:folder|directory))$`)
	cxTrustYesContinueRe = regexp.MustCompile(`(?i)^yes,\s*continue$`)
	cxTrustExitOptRe     = regexp.MustCompile(`(?i)^(?:back\s+to\s+agent\s+command\s+center|no,\s*(?:quit|exit)|quit|exit)$`)
	cxTrustFooterCfmRe   = regexp.MustCompile(`(?i)\b(?:press\s+)?enter\s+(?:to\s+)?(?:continue|confirm)\b`)

	// Startup update prompt patterns.
	updHeaderRe        = regexp.MustCompile(`(?i)^(?:✨\s*)?update\s+available\b`)
	updFooterRe        = regexp.MustCompile(`(?i)\b(?:press\s+)?enter\s+(?:to\s+)?(?:continue|confirm|select)\b`)
	updNowOptRe        = regexp.MustCompile(`(?i)^(?:update\s+now|install\s+update)\b`)
	updSkipPlainOptRe  = regexp.MustCompile(`(?i)^skip(?:\s+for\s+now)?$`)
	updSkipOtherOptRe  = regexp.MustCompile(`(?i)^(?:skip\s+until\s+next\s+version|skip\s+this\s+version|not\s+now)$`)
	updBadOptSpoofRe   = regexp.MustCompile(`(?i)\b(?:allow|approve|deny|yes,\s*run|type\s+something|chat\s+about\s+this)\b`)
	wsOptNumStrictRe   = regexp.MustCompile(`^[1-9][.)]\s+(.*)$`)
	wsFooterHintPartRe = regexp.MustCompile(`(?i)^(?:(?:↑/?↓|↑↓)\s*navigate|enter\s+(?:to\s+)?(?:confirm|continue|select)|esc\s+(?:to\s+)?(?:cancel|back|skip|exit|quit)|\^c\s+quit|press\s+enter\b)`)
)

// ParseWorkspaceTrust parses startup workspace trust screens across "agy",
// "claude", and "codex". For "agy", it delegates directly to
// ParseAgyWorkspaceTrust so existing agy behavior and digests are unchanged.
// Fails closed (ok=false) on any tool-approval spoof, turn boundary, missing
// or elided workspace path, ambiguous cursor, or missing confirm footer.
func ParseWorkspaceTrust(agent, rawScreen string) (WorkspaceTrustInfo, bool) {
	ag := strings.ToLower(strings.TrimSpace(agent))
	switch ag {
	case "agy":
		info, ok := ParseAgyWorkspaceTrust(rawScreen)
		if !ok {
			return WorkspaceTrustInfo{}, false
		}
		return WorkspaceTrustInfo{
			Agent:         "agy",
			WorkspacePath: info.WorkspacePath,
			SelectedRow:   info.SelectedIndex,
			TrustRow:      0,
			ExitRow:       1,
			Digest:        info.Digest,
		}, true
	case "claude":
		return parseClaudeWorkspaceTrust(rawScreen)
	case "codex":
		return parseCodexWorkspaceTrust(rawScreen)
	default:
		return WorkspaceTrustInfo{}, false
	}
}

func cleanStartupLines(rawScreen string) ([]string, bool) {
	if strings.TrimSpace(rawScreen) == "" {
		return nil, false
	}
	plain := cleanMenuScreen(rawScreen)
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if end == 0 {
		return nil, false
	}
	return lines[:end], true
}

func hasStartupSpoofOrTurn(lines []string, rejectShellPrompt bool) bool {
	for _, raw := range lines {
		clean := strings.TrimSpace(stripBoxBorders(raw))
		if clean == "" {
			continue
		}
		if wsTurnPrefixRe.MatchString(raw) || wsTurnPrefixRe.MatchString(clean) || isMenuTurnBoundary(raw) {
			return true
		}
		if wsToolSpoofLineRe.MatchString(clean) {
			return true
		}
		if rejectShellPrompt && wsShellCmdLineRe.MatchString(clean) {
			return true
		}
	}
	return false
}

// isStartupTrailingStatusLine reports whether raw is a CLI status bar line
// (e.g. model/effort/context/mode chips) that may legitimately sit below a
// startup dialog's confirm footer. Never matches prompt footers ("Enter to
// confirm · Esc to cancel") or arbitrary prose.
var startupStatusBarRe = regexp.MustCompile(`(?i)^[ \t]*(?:(?:auto|plan|accept[- ]edits|default|bypass\s+permissions|don't\s+ask)[ \t]*·|shift\+tab\s+to\s+cycle\b|\?\s+for\s+shortcuts\b|gpt-[0-9].*·|claude[- ].*·|gemini[ \t].*·|[0-9]+%\s+(?:context\s+)?left\b)`)

func isStartupTrailingStatusLine(raw string) bool {
	clean := strings.TrimSpace(stripBoxBorders(raw))
	if clean == "" {
		return false
	}
	return agyTrustStatusModelRe.MatchString(clean) || agyTrustStatusDotRe.MatchString(clean) || startupStatusBarRe.MatchString(clean)
}

// findStartupFooter locates the confirm/continue footer at the bottom of lines.
// Only blank, decorative, box, rule, scroll-hint, and strict status bar lines
// may appear below the footer; any other trailing content fails closed.
func findStartupFooter(lines []string, footerRe *regexp.Regexp) (footerStart int, footerJoined string, ok bool) {
	i := len(lines) - 1
	for i >= 0 {
		raw := lines[i]
		clean := strings.TrimSpace(stripBoxBorders(raw))
		if clean == "" || IsBoxLine(raw) || IsRuleLine(raw) || IsScrollHint(raw) {
			i--
			continue
		}
		if footerRe.MatchString(clean) {
			break
		}
		if isStartupTrailingStatusLine(raw) {
			i--
			continue
		}
		if i > 0 {
			prevClean := strings.TrimSpace(stripBoxBorders(lines[i-1]))
			if agyTrustStatusDotRe.MatchString(prevClean) && agyTrustStatusTailRe.MatchString(clean) {
				i -= 2
				continue
			}
		}
		// Any non-status trailing line below the footer fails closed.
		return -1, "", false
	}
	if i < 0 {
		return -1, "", false
	}
	footStart := i
	var parts []string
	parts = append(parts, strings.TrimSpace(stripBoxBorders(lines[i])))
	// Allow up to 1 wrapped footer continuation line directly above (e.g.
	// "↑/↓ navigate ·\n enter to confirm · esc to cancel").
	if i > 0 {
		prevRaw := lines[i-1]
		prevClean := strings.TrimSpace(stripBoxBorders(prevRaw))
		if prevClean != "" && !IsDecorativeLine(prevRaw) && !IsBoxLine(prevRaw) && !IsRuleLine(prevRaw) &&
			wsFooterHintPartRe.MatchString(prevClean) && !agyTrustCursorPreRe.MatchString(prevClean) && !wsOptNumStrictRe.MatchString(prevClean) {
			footStart = i - 1
			parts = append([]string{prevClean}, parts...)
		}
	}
	joined := strings.Join(parts, " ")
	if !footerRe.MatchString(joined) || clTrustFooterRejectRe.MatchString(joined) {
		return -1, "", false
	}
	return footStart, joined, true
}

func isClaudeTrustProseStop(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(low, "quick safety check") ||
		strings.HasPrefix(low, "workspace verification") ||
		strings.HasPrefix(low, "do you trust") ||
		strings.HasPrefix(low, "claude code") ||
		strings.HasPrefix(low, "security guide") ||
		strings.HasPrefix(low, "with your permission") ||
		strings.HasPrefix(low, "if not,") ||
		strings.HasPrefix(low, "trusting ")
}

func parseClaudeWorkspaceTrust(rawScreen string) (WorkspaceTrustInfo, bool) {
	lines, ok := cleanStartupLines(rawScreen)
	if !ok {
		return WorkspaceTrustInfo{}, false
	}
	if hasStartupSpoofOrTurn(lines, false) {
		return WorkspaceTrustInfo{}, false
	}
	footStart, _, ok := findStartupFooter(lines, clTrustFooterCfmRe)
	if !ok || footStart <= 0 {
		return WorkspaceTrustInfo{}, false
	}

	// Find trust header anchor(s) within the active tail window above footStart.
	winStart := max(0, footStart-40)
	accessingIdx := -1
	trustQIdx := -1
	for i := winStart; i < footStart; i++ {
		raw := lines[i]
		clean := strings.TrimSpace(stripBoxBorders(raw))
		if clean == "" || IsDecorativeLine(raw) || IsBoxLine(raw) || IsRuleLine(raw) {
			continue
		}
		if agyTrustAccessingRe.MatchString(clean) {
			accessingIdx = i
		}
		if clTrustQLineRe.MatchString(clean) {
			trustQIdx = i
		} else if i+1 < footStart {
			nextClean := strings.TrimSpace(stripBoxBorders(lines[i+1]))
			if nextClean != "" && clTrustQLineRe.MatchString(clean+" "+nextClean) {
				trustQIdx = i
			}
		}
	}
	if accessingIdx < 0 && trustQIdx < 0 {
		return WorkspaceTrustInfo{}, false
	}
	anchorIdx := accessingIdx
	if anchorIdx < 0 || (trustQIdx >= 0 && trustQIdx < anchorIdx) {
		anchorIdx = trustQIdx
	}

	// Parse option rows from bottom-up? No, scan downward from anchorIdx+1 to footStart
	// while collecting pre-option path/prose lines and strictly validating option rows.
	type parsedOpt struct {
		selected bool
		rawText  string
	}
	var opts []parsedOpt
	inOpts := false
	firstOptIdx := footStart

	isClaudeOptStart := func(clean string) (hasCursor bool, rest string, matched bool) {
		if wsCheckboxOptRe.MatchString(clean) {
			return false, "", false
		}
		r := clean
		if m := agyTrustCursorPreRe.FindStringSubmatch(clean); m != nil {
			hasCursor = true
			r = strings.TrimSpace(m[2])
		}
		hasNum := false
		if m := wsOptNumStrictRe.FindStringSubmatch(r); m != nil {
			hasNum = true
			r = strings.TrimSpace(m[1])
		}
		if wsCheckboxOptRe.MatchString(r) {
			return false, "", false
		}
		low := strings.ToLower(r)
		if clTrustYesOptRe.MatchString(r) || clTrustNoOptRe.MatchString(r) || clTrustYesProceedRe.MatchString(r) ||
			strings.HasPrefix(low, "yes, i trust") || strings.HasPrefix(low, "yes, trust") || strings.HasPrefix(low, "no, exit") {
			return hasCursor, r, true
		}
		// Any other cursor-marked or numbered line in the option block is an
		// unrecognized option -> return matched=true so validation fails closed!
		if hasCursor || hasNum {
			return hasCursor, r, true
		}
		return false, "", false
	}

	for j := anchorIdx + 1; j < footStart; j++ {
		raw := lines[j]
		clean := strings.TrimSpace(stripBoxBorders(raw))
		if clean == "" || IsDecorativeLine(raw) || IsBoxLine(raw) || IsRuleLine(raw) || IsScrollHint(raw) {
			continue
		}
		hasCursor, rest, matched := isClaudeOptStart(clean)
		if matched {
			if !inOpts {
				inOpts = true
				firstOptIdx = j
			}
			opts = append(opts, parsedOpt{selected: hasCursor, rawText: rest})
			continue
		}
		if inOpts {
			// Allow narrow-screen wrapped continuation of the previous option label only.
			if len(opts) > 0 {
				last := &opts[len(opts)-1]
				jSp := strings.TrimSpace(last.rawText + " " + clean)
				jTight := strings.TrimSpace(last.rawText + clean)
				if clTrustYesOptRe.MatchString(jSp) || clTrustNoOptRe.MatchString(jSp) || clTrustYesProceedRe.MatchString(jSp) {
					last.rawText = jSp
					continue
				}
				if clTrustYesOptRe.MatchString(jTight) || clTrustNoOptRe.MatchString(jTight) || clTrustYesProceedRe.MatchString(jTight) {
					last.rawText = jTight
					continue
				}
			}
			// Unexpected non-option text after options started -> fail closed.
			return WorkspaceTrustInfo{}, false
		}
	}

	if len(opts) != 2 {
		return WorkspaceTrustInfo{}, false
	}
	hasTrustQ := trustQIdx >= 0
	trustRow, exitRow := -1, -1
	selectedRow, selectedCount := -1, 0
	var trustCanon, exitCanon string
	for idx, o := range opts {
		if o.selected {
			selectedRow = idx
			selectedCount++
		}
		switch {
		case clTrustYesOptRe.MatchString(o.rawText):
			if trustRow >= 0 {
				return WorkspaceTrustInfo{}, false
			}
			trustRow = idx
			trustCanon = strings.Join(strings.Fields(o.rawText), " ")
		case hasTrustQ && clTrustYesProceedRe.MatchString(o.rawText):
			if trustRow >= 0 {
				return WorkspaceTrustInfo{}, false
			}
			trustRow = idx
			trustCanon = strings.Join(strings.Fields(o.rawText), " ")
		case clTrustNoOptRe.MatchString(o.rawText):
			if exitRow >= 0 {
				return WorkspaceTrustInfo{}, false
			}
			exitRow = idx
			exitCanon = strings.Join(strings.Fields(o.rawText), " ")
		default:
			return WorkspaceTrustInfo{}, false
		}
	}
	if trustRow < 0 || exitRow < 0 || selectedCount != 1 {
		return WorkspaceTrustInfo{}, false
	}

	// Extract workspace path.
	wsPath := ""
	if accessingIdx >= 0 {
		m := agyTrustAccessingRe.FindStringSubmatch(strings.TrimSpace(stripBoxBorders(lines[accessingIdx])))
		var segs []trustPathSeg
		baseIndent := trustLineLeadSpaces(lines[accessingIdx])
		hasBase := false
		if m != nil {
			if head := strings.TrimSpace(m[1]); head != "" {
				segs = append(segs, trustPathSeg{text: head, leadSpaces: baseIndent})
				hasBase = true
			}
		}
		for j := accessingIdx + 1; j < firstOptIdx; j++ {
			jr := lines[j]
			jc := strings.TrimSpace(stripBoxBorders(jr))
			if jc == "" || IsDecorativeLine(jr) || IsBoxLine(jr) || IsRuleLine(jr) {
				if len(segs) > 0 {
					break
				}
				continue
			}
			if isClaudeTrustProseStop(jc) {
				break
			}
			ls := trustLineLeadSpaces(jr)
			if !hasBase {
				baseIndent = ls
				hasBase = true
			}
			segs = append(segs, trustPathSeg{text: jc, leadSpaces: ls})
		}
		wsPath = stitchWrappedTrustPath(segs, baseIndent)
	} else {
		// Legacy "Do you trust the files in this folder?" with bare path lines below.
		for j := trustQIdx + 1; j < firstOptIdx; j++ {
			jr := lines[j]
			jc := strings.TrimSpace(stripBoxBorders(jr))
			if jc == "" || IsDecorativeLine(jr) || IsBoxLine(jr) || IsRuleLine(jr) {
				continue
			}
			if agyTrustPathStartRe.MatchString(jc) {
				baseIndent := trustLineLeadSpaces(jr)
				segs := []trustPathSeg{{text: jc, leadSpaces: baseIndent}}
				for k := j + 1; k < firstOptIdx; k++ {
					kr := lines[k]
					kc := strings.TrimSpace(stripBoxBorders(kr))
					if kc == "" || IsDecorativeLine(kr) || IsBoxLine(kr) || IsRuleLine(kr) || isClaudeTrustProseStop(kc) {
						break
					}
					segs = append(segs, trustPathSeg{text: kc, leadSpaces: trustLineLeadSpaces(kr)})
				}
				wsPath = stitchWrappedTrustPath(segs, baseIndent)
				break
			}
		}
	}
	if !isValidAgyTrustPath(wsPath) {
		return WorkspaceTrustInfo{}, false
	}

	canonical := "claude_workspace_trust_v1\n" + wsPath + "\n" +
		strconv.Itoa(trustRow) + ":" + strings.ToLower(trustCanon) + "\n" +
		strconv.Itoa(exitRow) + ":" + strings.ToLower(exitCanon) + "\n"
	sum := sha256.Sum256([]byte(canonical))
	return WorkspaceTrustInfo{
		Agent:         "claude",
		WorkspacePath: wsPath,
		SelectedRow:   selectedRow,
		TrustRow:      trustRow,
		ExitRow:       exitRow,
		Digest:        hex.EncodeToString(sum[:])[:16],
	}, true
}

func isCodexTrustProseStop(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(low, "trust this folder") ||
		strings.HasPrefix(low, "do you trust") ||
		strings.HasPrefix(low, "codex can ") ||
		strings.HasPrefix(low, "working with untrusted") ||
		strings.HasPrefix(low, "continue only if") ||
		strings.HasPrefix(low, "folder settings")
}

func parseCodexWorkspaceTrust(rawScreen string) (WorkspaceTrustInfo, bool) {
	lines, ok := cleanStartupLines(rawScreen)
	if !ok {
		return WorkspaceTrustInfo{}, false
	}
	if hasStartupSpoofOrTurn(lines, true) {
		return WorkspaceTrustInfo{}, false
	}
	footStart, _, ok := findStartupFooter(lines, cxTrustFooterCfmRe)
	if !ok || footStart <= 0 {
		return WorkspaceTrustInfo{}, false
	}

	winStart := max(0, footStart-40)
	folderAccessIdx := -1
	trustQIdx := -1
	youAreInIdx := -1
	for i := winStart; i < footStart; i++ {
		raw := lines[i]
		clean := strings.TrimSpace(stripBoxBorders(raw))
		if clean == "" || IsDecorativeLine(raw) || IsBoxLine(raw) || IsRuleLine(raw) {
			continue
		}
		if cxFolderAccessRe.MatchString(clean) {
			folderAccessIdx = i
		}
		if cxYouAreInRe.MatchString(clean) {
			youAreInIdx = i
		}
		if cxTrustQLineRe.MatchString(clean) {
			trustQIdx = i
		} else if i+1 < footStart {
			nextClean := strings.TrimSpace(stripBoxBorders(lines[i+1]))
			if nextClean != "" && cxTrustQLineRe.MatchString(clean+" "+nextClean) {
				trustQIdx = i
			}
		}
	}
	if trustQIdx < 0 {
		return WorkspaceTrustInfo{}, false
	}

	// Parse options strictly below trustQIdx and above footStart.
	type parsedOpt struct {
		selected bool
		rawText  string
	}
	var opts []parsedOpt
	inOpts := false
	firstOptIdx := footStart

	isCodexOptStart := func(clean string) (hasCursor bool, rest string, matched bool) {
		if wsCheckboxOptRe.MatchString(clean) {
			return false, "", false
		}
		r := clean
		if m := agyTrustCursorPreRe.FindStringSubmatch(clean); m != nil {
			hasCursor = true
			r = strings.TrimSpace(m[2])
		}
		hasNum := false
		if m := wsOptNumStrictRe.FindStringSubmatch(r); m != nil {
			hasNum = true
			r = strings.TrimSpace(m[1])
		}
		if wsCheckboxOptRe.MatchString(r) {
			return false, "", false
		}
		if hasCursor || hasNum {
			return hasCursor, r, true
		}
		low := strings.ToLower(r)
		if cxTrustYesOptRe.MatchString(r) || cxTrustYesContinueRe.MatchString(r) || cxTrustExitOptRe.MatchString(r) ||
			strings.HasPrefix(low, "trust and continue") || strings.HasPrefix(low, "back to agent command") {
			return false, r, true
		}
		return false, "", false
	}

	for j := trustQIdx + 1; j < footStart; j++ {
		raw := lines[j]
		clean := strings.TrimSpace(stripBoxBorders(raw))
		if clean == "" || IsDecorativeLine(raw) || IsBoxLine(raw) || IsRuleLine(raw) || IsScrollHint(raw) {
			continue
		}
		hasCursor, rest, matched := isCodexOptStart(clean)
		if matched {
			if !inOpts {
				inOpts = true
				firstOptIdx = j
			}
			opts = append(opts, parsedOpt{selected: hasCursor, rawText: rest})
			continue
		}
		if inOpts {
			if len(opts) > 0 {
				last := &opts[len(opts)-1]
				jSp := strings.TrimSpace(last.rawText + " " + clean)
				jTight := strings.TrimSpace(last.rawText + clean)
				if cxTrustYesOptRe.MatchString(jSp) || cxTrustYesContinueRe.MatchString(jSp) || cxTrustExitOptRe.MatchString(jSp) {
					last.rawText = jSp
					continue
				}
				if cxTrustYesOptRe.MatchString(jTight) || cxTrustYesContinueRe.MatchString(jTight) || cxTrustExitOptRe.MatchString(jTight) {
					last.rawText = jTight
					continue
				}
			}
			return WorkspaceTrustInfo{}, false
		}
	}

	if len(opts) != 2 {
		return WorkspaceTrustInfo{}, false
	}
	trustRow, exitRow := -1, -1
	selectedRow, selectedCount := -1, 0
	var trustCanon, exitCanon string
	for idx, o := range opts {
		if o.selected {
			selectedRow = idx
			selectedCount++
		}
		switch {
		case cxTrustYesOptRe.MatchString(o.rawText) || cxTrustYesContinueRe.MatchString(o.rawText):
			if trustRow >= 0 {
				return WorkspaceTrustInfo{}, false
			}
			trustRow = idx
			trustCanon = strings.Join(strings.Fields(o.rawText), " ")
		case cxTrustExitOptRe.MatchString(o.rawText):
			if exitRow >= 0 {
				return WorkspaceTrustInfo{}, false
			}
			exitRow = idx
			exitCanon = strings.Join(strings.Fields(o.rawText), " ")
		default:
			return WorkspaceTrustInfo{}, false
		}
	}
	if trustRow < 0 || exitRow < 0 || selectedCount != 1 {
		return WorkspaceTrustInfo{}, false
	}

	// Extract workspace path:
	// 1. After "Folder access" header (Codex 0.163+/0.172/0.177)
	// 2. From "You are in <path>" banner (older Codex)
	// 3. Bare path lines near trustQIdx
	wsPath := ""
	if folderAccessIdx >= 0 && folderAccessIdx < trustQIdx {
		var segs []trustPathSeg
		baseIndent := 0
		hasBase := false
		for j := folderAccessIdx + 1; j < trustQIdx; j++ {
			jr := lines[j]
			jc := strings.TrimSpace(stripBoxBorders(jr))
			if jc == "" || IsDecorativeLine(jr) || IsBoxLine(jr) || IsRuleLine(jr) {
				if len(segs) > 0 {
					break
				}
				continue
			}
			if isCodexTrustProseStop(jc) {
				break
			}
			ls := trustLineLeadSpaces(jr)
			if !hasBase {
				baseIndent = ls
				hasBase = true
			}
			segs = append(segs, trustPathSeg{text: jc, leadSpaces: ls})
		}
		wsPath = stitchWrappedTrustPath(segs, baseIndent)
	}
	if wsPath == "" && youAreInIdx >= 0 && youAreInIdx < trustQIdx {
		m := cxYouAreInRe.FindStringSubmatch(strings.TrimSpace(stripBoxBorders(lines[youAreInIdx])))
		if m != nil {
			head := strings.TrimSpace(m[1])
			baseIndent := trustLineLeadSpaces(lines[youAreInIdx])
			segs := []trustPathSeg{{text: head, leadSpaces: baseIndent}}
			for j := youAreInIdx + 1; j < trustQIdx; j++ {
				jr := lines[j]
				jc := strings.TrimSpace(stripBoxBorders(jr))
				if jc == "" || IsDecorativeLine(jr) || IsBoxLine(jr) || IsRuleLine(jr) || isCodexTrustProseStop(jc) {
					break
				}
				segs = append(segs, trustPathSeg{text: jc, leadSpaces: trustLineLeadSpaces(jr)})
			}
			wsPath = stitchWrappedTrustPath(segs, baseIndent)
		}
	}
	if wsPath == "" {
		// Bare path line above or immediately below trustQIdx.
		for j := winStart; j < firstOptIdx; j++ {
			jr := lines[j]
			jc := strings.TrimSpace(stripBoxBorders(jr))
			if jc == "" || !agyTrustPathStartRe.MatchString(jc) {
				continue
			}
			baseIndent := trustLineLeadSpaces(jr)
			segs := []trustPathSeg{{text: jc, leadSpaces: baseIndent}}
			for k := j + 1; k < firstOptIdx; k++ {
				kr := lines[k]
				kc := strings.TrimSpace(stripBoxBorders(kr))
				if kc == "" || IsDecorativeLine(kr) || IsBoxLine(kr) || IsRuleLine(kr) || isCodexTrustProseStop(kc) {
					break
				}
				segs = append(segs, trustPathSeg{text: kc, leadSpaces: trustLineLeadSpaces(kr)})
			}
			wsPath = stitchWrappedTrustPath(segs, baseIndent)
			if wsPath != "" {
				break
			}
		}
	}
	if !isValidAgyTrustPath(wsPath) {
		return WorkspaceTrustInfo{}, false
	}

	canonical := "codex_workspace_trust_v1\n" + wsPath + "\n" +
		strconv.Itoa(trustRow) + ":" + strings.ToLower(trustCanon) + "\n" +
		strconv.Itoa(exitRow) + ":" + strings.ToLower(exitCanon) + "\n"
	sum := sha256.Sum256([]byte(canonical))
	return WorkspaceTrustInfo{
		Agent:         "codex",
		WorkspacePath: wsPath,
		SelectedRow:   selectedRow,
		TrustRow:      trustRow,
		ExitRow:       exitRow,
		Digest:        hex.EncodeToString(sum[:])[:16],
	}, true
}

// ParseStartupUpdatePrompt parses a standalone startup "Update available" menu
// for Codex or Claude Code. Fails closed when "Update available" is not the
// prompt's own header line, when tool-approval/command/turn markers appear,
// when the confirm/continue footer is missing, or when no skip option exists.
func ParseStartupUpdatePrompt(agent, rawScreen string) (StartupUpdateInfo, bool) {
	ag := strings.ToLower(strings.TrimSpace(agent))
	if ag != "codex" && ag != "claude" {
		return StartupUpdateInfo{}, false
	}
	lines, ok := cleanStartupLines(rawScreen)
	if !ok {
		return StartupUpdateInfo{}, false
	}
	if hasStartupSpoofOrTurn(lines, true) {
		return StartupUpdateInfo{}, false
	}
	footStart, _, ok := findStartupFooter(lines, updFooterRe)
	if !ok || footStart <= 0 {
		return StartupUpdateInfo{}, false
	}

	// The first non-blank, non-decorative content line of the dialog MUST
	// itself be the "Update available" header (anti-spoof: never match
	// "Update available" buried inside a command body or second paragraph).
	headIdx := -1
	title := ""
	for i := 0; i < footStart; i++ {
		raw := lines[i]
		clean := strings.TrimSpace(stripBoxBorders(raw))
		if clean == "" || IsDecorativeLine(raw) || IsBoxLine(raw) || IsRuleLine(raw) || IsScrollHint(raw) {
			continue
		}
		if !updHeaderRe.MatchString(clean) {
			return StartupUpdateInfo{}, false
		}
		headIdx = i
		title = strings.Join(strings.Fields(clean), " ")
		if len(title) > 160 {
			title = title[:160]
		}
		break
	}
	if headIdx < 0 || title == "" {
		return StartupUpdateInfo{}, false
	}

	type parsedOpt struct {
		selected bool
		rawText  string
	}
	var opts []parsedOpt
	inOpts := false
	for j := headIdx + 1; j < footStart; j++ {
		raw := lines[j]
		clean := strings.TrimSpace(stripBoxBorders(raw))
		if clean == "" || IsDecorativeLine(raw) || IsBoxLine(raw) || IsRuleLine(raw) || IsScrollHint(raw) {
			continue
		}
		hasCursor := false
		rest := clean
		if m := agyTrustCursorPreRe.FindStringSubmatch(clean); m != nil {
			hasCursor = true
			rest = strings.TrimSpace(m[2])
		}
		hasNum := false
		if m := wsOptNumStrictRe.FindStringSubmatch(rest); m != nil {
			hasNum = true
			rest = strings.TrimSpace(m[1])
		}
		if wsCheckboxOptRe.MatchString(rest) {
			return StartupUpdateInfo{}, false
		}
		isOpt := hasCursor || hasNum || updNowOptRe.MatchString(rest) || updSkipPlainOptRe.MatchString(rest) || updSkipOtherOptRe.MatchString(rest)
		if isOpt {
			inOpts = true
			opts = append(opts, parsedOpt{selected: hasCursor, rawText: rest})
			continue
		}
		if inOpts {
			// Narrow-screen wrapped continuation of an update option (e.g.
			// "Update now (runs `npm install -g\n @openai/codex`)").
			if len(opts) > 0 && !updBadOptSpoofRe.MatchString(clean) {
				last := &opts[len(opts)-1]
				last.rawText = strings.TrimSpace(last.rawText + " " + clean)
				continue
			}
			return StartupUpdateInfo{}, false
		}
	}

	if len(opts) < 2 || len(opts) > 4 {
		return StartupUpdateInfo{}, false
	}
	hasUpdateOpt := false
	plainSkipRow := -1
	otherSkipRow := -1
	selectedRow, selectedCount := -1, 0
	canons := make([]string, len(opts))
	for i, o := range opts {
		canon := strings.Join(strings.Fields(o.rawText), " ")
		if canon == "" || updBadOptSpoofRe.MatchString(canon) {
			return StartupUpdateInfo{}, false
		}
		canons[i] = canon
		if o.selected {
			selectedRow = i
			selectedCount++
		}
		if updNowOptRe.MatchString(canon) {
			hasUpdateOpt = true
		}
		if plainSkipRow < 0 && updSkipPlainOptRe.MatchString(canon) {
			plainSkipRow = i
		} else if otherSkipRow < 0 && updSkipOtherOptRe.MatchString(canon) {
			otherSkipRow = i
		}
	}
	skipRow := plainSkipRow
	if skipRow < 0 {
		skipRow = otherSkipRow
	}
	if !hasUpdateOpt || skipRow < 0 || selectedCount != 1 {
		return StartupUpdateInfo{}, false
	}

	var b strings.Builder
	b.WriteString("startup_update_v1\n")
	b.WriteString(ag)
	b.WriteByte('\n')
	b.WriteString(strings.ToLower(title))
	b.WriteByte('\n')
	for i, c := range canons {
		b.WriteString(strconv.Itoa(i))
		b.WriteByte(':')
		b.WriteString(strings.ToLower(c))
		b.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return StartupUpdateInfo{
		Agent:       ag,
		Title:       title,
		SelectedRow: selectedRow,
		SkipRow:     skipRow,
		Digest:      hex.EncodeToString(sum[:])[:16],
	}, true
}
