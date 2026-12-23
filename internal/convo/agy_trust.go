package convo

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// AgyWorkspaceTrustInfo holds the structured result of parsing Antigravity
// CLI's startup WorkspaceTrustModel screen.
type AgyWorkspaceTrustInfo struct {
	WorkspacePath string
	SelectedIndex int    // 0 = trust ("Yes, I trust this folder"), 1 = exit ("No, exit")
	Digest        string // 16-char lowercase hex SHA-256 binding WorkspacePath and both option labels
}

var (
	agyTrustAccessingRe = regexp.MustCompile(`(?i)^accessing\s+workspace\s*:\s*(.*)$`)
	agyTrustPathStartRe = regexp.MustCompile(`^(?:/|~/|[A-Za-z]:\\)`)
	agyTrustYesOptRe    = regexp.MustCompile(`(?i)^yes,\s*(?:i\s+)?trust\s+this\s+folder$`)
	agyTrustNoOptRe     = regexp.MustCompile(`(?i)^no,\s*exit$`)
	agyTrustCursorPreRe = regexp.MustCompile(`^[ \t]*([>›❯])[ \t]*(.*)$`)
	agyTrustNumPreRe    = regexp.MustCompile(`^[ \t]*(?:[0-9]+\.[ \t]+)?(.*)$`)
	agyTrustFooterNavRe = regexp.MustCompile(`(?i)(?:↑/?↓|↑↓)\s*navigate`)
	agyTrustFooterCfmRe = regexp.MustCompile(`(?i)\benter\s+confirm\b`)
	agyTrustSubApprRe   = regexp.MustCompile(`(?i)\besc(?:ape)?\s+(?:to\s+)?deny\b|\b1-[2-9]\s+select\b`)
)

// ParseAgyWorkspaceTrust parses Antigravity CLI's WorkspaceTrustModel startup
// screen, supporting narrow-screen multi-line wrapped paths and wrapped
// headers/options. Fails closed (ok=false) when the workspace path is missing
// or truncated, either option is missing, the active cursor is ambiguous, the
// navigation footer is missing, or active conversation/approval content appears
// below the trust card.
func ParseAgyWorkspaceTrust(rawScreen string) (AgyWorkspaceTrustInfo, bool) {
	if strings.TrimSpace(rawScreen) == "" {
		return AgyWorkspaceTrustInfo{}, false
	}
	_, trimmed := agyRawAndTrimmedLines(rawScreen)
	end := len(trimmed)
	for end > 0 && strings.TrimSpace(trimmed[end-1]) == "" {
		end--
	}
	if end == 0 {
		return AgyWorkspaceTrustInfo{}, false
	}
	lines := trimmed[:end]

	// Locate the bottom-most WorkspaceTrustModel question header within the
	// active tail window (never crossing a turn boundary below it).
	limit := max(0, end-32)
	trustIdx := -1
	trustSpan := 0
	for i := end - 1; i >= limit; i-- {
		raw := lines[i]
		if isMenuTurnBoundary(raw) || strings.HasPrefix(raw, "• ") || strings.HasPrefix(raw, "■ ") {
			break
		}
		if cat, _, span, ok := MatchAgyDialogHeaderAt(lines, i); ok {
			if cat == "workspace_trust" {
				trustIdx = i
				trustSpan = span
			}
			break
		}
	}
	if trustIdx < 0 {
		return AgyWorkspaceTrustInfo{}, false
	}

	// Scan below trustIdx+trustSpan for options, optional path (when path is
	// rendered below the question), and required confirm/navigate footer.
	// Reject any turn boundary, tool approval, or subagentApprovalCard below.
	type parsedOpt struct {
		idx      int
		selected bool
		rawText  string
	}
	var opts []parsedOpt
	var footLines []string
	var belowPathLines []string
	inOpts := false
	for j := trustIdx + trustSpan; j < end; j++ {
		raw := lines[j]
		if isMenuTurnBoundary(raw) || strings.HasPrefix(raw, "• ") || strings.HasPrefix(raw, "■ ") {
			return AgyWorkspaceTrustInfo{}, false
		}
		clean := strings.TrimSpace(stripBoxBorders(raw))
		if agyTrustSubApprRe.MatchString(clean) {
			return AgyWorkspaceTrustInfo{}, false
		}
		if clean == "" || IsDecorativeLine(raw) || IsBoxLine(raw) || IsRuleLine(raw) || IsScrollHint(raw) {
			continue
		}
		// Check footer lines first.
		if agyTrustFooterCfmRe.MatchString(clean) || agyTrustFooterNavRe.MatchString(clean) || isAgyFooterLine(raw) || menuCursorFootRe.MatchString(raw) {
			footLines = append(footLines, clean)
			continue
		}
		// Check option lines (with or without cursor, with or without 1./2.).
		hasCursor := false
		rest := clean
		if m := agyTrustCursorPreRe.FindStringSubmatch(clean); m != nil {
			hasCursor = true
			rest = strings.TrimSpace(m[2])
		}
		if m := agyTrustNumPreRe.FindStringSubmatch(rest); m != nil {
			rest = strings.TrimSpace(m[1])
		}
		// Check if this is an option start or continuation of a wrapped option.
		lowRest := strings.ToLower(rest)
		if agyTrustYesOptRe.MatchString(rest) || strings.HasPrefix(lowRest, "yes, i trust") || strings.HasPrefix(lowRest, "yes, trust") {
			inOpts = true
			opts = append(opts, parsedOpt{idx: 0, selected: hasCursor, rawText: rest})
			continue
		}
		if agyTrustNoOptRe.MatchString(rest) || strings.HasPrefix(lowRest, "no, exit") {
			inOpts = true
			opts = append(opts, parsedOpt{idx: 1, selected: hasCursor, rawText: rest})
			continue
		}
		if inOpts && !hasCursor && len(opts) > 0 && len(footLines) == 0 {
			// Narrow-screen wrapped continuation of the previous option label.
			last := &opts[len(opts)-1]
			joinedSp := strings.TrimSpace(last.rawText + " " + clean)
			joinedTight := strings.TrimSpace(last.rawText + clean)
			if agyTrustYesOptRe.MatchString(joinedSp) || agyTrustNoOptRe.MatchString(joinedSp) {
				last.rawText = joinedSp
				continue
			}
			if agyTrustYesOptRe.MatchString(joinedTight) || agyTrustNoOptRe.MatchString(joinedTight) {
				last.rawText = joinedTight
				continue
			}
		}
		if !inOpts && len(footLines) == 0 {
			// Path lines rendered below the question (e.g. "  /workspace/demo" or
			// "Accessing workspace: /path").
			belowPathLines = append(belowPathLines, clean)
			continue
		}
		// Unknown trailing non-footer content after options -> fail closed.
		if len(footLines) > 0 {
			return AgyWorkspaceTrustInfo{}, false
		}
	}

	// Verify both options are present and unambiguous.
	var hasYes, hasNo bool
	var yesCanon, noCanon string
	selectedIdx := -1
	selectedCount := 0
	for _, o := range opts {
		switch {
		case agyTrustYesOptRe.MatchString(o.rawText):
			if hasYes {
				return AgyWorkspaceTrustInfo{}, false
			}
			hasYes = true
			yesCanon = strings.Join(strings.Fields(o.rawText), " ")
			if o.selected {
				selectedIdx = 0
				selectedCount++
			}
		case agyTrustNoOptRe.MatchString(o.rawText):
			if hasNo {
				return AgyWorkspaceTrustInfo{}, false
			}
			hasNo = true
			noCanon = strings.Join(strings.Fields(o.rawText), " ")
			if o.selected {
				selectedIdx = 1
				selectedCount++
			}
		default:
			return AgyWorkspaceTrustInfo{}, false
		}
	}
	if !hasYes || !hasNo || selectedCount != 1 || (selectedIdx != 0 && selectedIdx != 1) {
		return AgyWorkspaceTrustInfo{}, false
	}

	// Verify confirm footer is present.
	footJoined := strings.Join(footLines, " ")
	if !agyTrustFooterCfmRe.MatchString(footJoined) {
		return AgyWorkspaceTrustInfo{}, false
	}

	// Extract workspace path:
	// Priority 1: "Accessing workspace: <path>" above trustIdx (with narrow-screen wrapped path lines).
	// Priority 2: "Accessing workspace: <path>" or bare path lines in belowPathLines.
	wsPath := extractAgyTrustPathAbove(lines, trustIdx)
	if wsPath == "" {
		wsPath = extractAgyTrustPathFromSlice(belowPathLines)
	}
	if !isValidAgyTrustPath(wsPath) {
		return AgyWorkspaceTrustInfo{}, false
	}

	canonical := "agy_workspace_trust_v1\n" + wsPath + "\n" + strings.ToLower(yesCanon) + "\n" + strings.ToLower(noCanon) + "\n"
	sum := sha256.Sum256([]byte(canonical))
	return AgyWorkspaceTrustInfo{
		WorkspacePath: wsPath,
		SelectedIndex: selectedIdx,
		Digest:        hex.EncodeToString(sum[:])[:16],
	}, true
}

func extractAgyTrustPathAbove(lines []string, trustIdx int) string {
	start := max(0, trustIdx-14)
	for i := trustIdx - 1; i >= start; i-- {
		raw := lines[i]
		if isMenuTurnBoundary(raw) || strings.HasPrefix(raw, "• ") || strings.HasPrefix(raw, "■ ") {
			break
		}
		clean := strings.TrimSpace(stripBoxBorders(raw))
		if clean == "" {
			continue
		}
		if m := agyTrustAccessingRe.FindStringSubmatch(clean); m != nil {
			var segs []string
			if head := strings.TrimSpace(m[1]); head != "" {
				segs = append(segs, head)
			}
			for j := i + 1; j < trustIdx; j++ {
				jr := lines[j]
				jc := strings.TrimSpace(stripBoxBorders(jr))
				if jc == "" || IsDecorativeLine(jr) || IsBoxLine(jr) || IsRuleLine(jr) {
					if len(segs) > 0 {
						break
					}
					continue
				}
				if isTrustHeaderStart(jc) {
					break
				}
				segs = append(segs, jc)
			}
			return stitchWrappedTrustPath(segs)
		}
	}
	return ""
}

func extractAgyTrustPathFromSlice(cleanLines []string) string {
	if len(cleanLines) == 0 {
		return ""
	}
	for i, cl := range cleanLines {
		if m := agyTrustAccessingRe.FindStringSubmatch(cl); m != nil {
			var segs []string
			if head := strings.TrimSpace(m[1]); head != "" {
				segs = append(segs, head)
			}
			for j := i + 1; j < len(cleanLines); j++ {
				if isTrustProseStopLine(cleanLines[j]) {
					break
				}
				segs = append(segs, cleanLines[j])
			}
			return stitchWrappedTrustPath(segs)
		}
	}
	// Fallback: bare path lines starting with /, ~/, or C:\ directly below header.
	for i, cl := range cleanLines {
		if agyTrustPathStartRe.MatchString(cl) {
			segs := []string{cl}
			for j := i + 1; j < len(cleanLines); j++ {
				if isTrustProseStopLine(cleanLines[j]) {
					break
				}
				segs = append(segs, cleanLines[j])
			}
			return stitchWrappedTrustPath(segs)
		}
	}
	return ""
}

func isTrustHeaderStart(s string) bool {
	low := strings.ToLower(s)
	return strings.HasPrefix(low, "do you trust") || strings.HasPrefix(low, "trusting ") || strings.HasPrefix(low, "antigravity ")
}

func isTrustProseStopLine(s string) bool {
	low := strings.ToLower(s)
	if strings.Contains(low, "read, edit, and execute") ||
		strings.Contains(low, "allow antigravity") ||
		strings.Contains(low, "only trust") ||
		strings.Contains(low, "do you trust") ||
		strings.Contains(low, "if you don't trust") {
		return true
	}
	return false
}

func stitchWrappedTrustPath(segs []string) string {
	if len(segs) == 0 {
		return ""
	}
	var b strings.Builder
	for i, seg := range segs {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if i > 0 && b.Len() > 0 {
			// Terminal hard-wrapping splits long paths directly without extra
			// spaces; preserve exact concatenation unless there's clearly no
			// path token.
		}
		b.WriteString(seg)
	}
	return strings.TrimSpace(b.String())
}

func isValidAgyTrustPath(p string) bool {
	if p == "" || !agyTrustPathStartRe.MatchString(p) {
		return false
	}
	// Fail closed on truncated/elided paths ("…", "...").
	if strings.Contains(p, "…") || strings.Contains(p, "...") {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
