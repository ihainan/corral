package convo

import (
	"regexp"
	"strconv"
	"strings"
)

// OpenCodeCallPart describes one part row of the latest non-reverted OpenCode
// assistant message returned by the host read-only SQLite callcheck query.
// CallID is preserved verbatim (never trimmed or truncated).
type OpenCodeCallPart struct {
	PartID       string   `json:"part_id,omitempty"`
	MessageID    string   `json:"message_id,omitempty"`
	CallID       string   `json:"call_id,omitempty"`
	Type         string   `json:"type"`
	HasText      bool     `json:"has_text,omitempty"`
	Tool         string   `json:"tool,omitempty"`
	Status       string   `json:"status,omitempty"`
	Error        string   `json:"error,omitempty"`
	TimeUpdated  int64    `json:"time_updated,omitempty"`
	Reverted     bool     `json:"reverted,omitempty"`
	Command      string   `json:"command,omitempty"`
	Paths        []string `json:"paths,omitempty"`
	Questions    []string `json:"questions,omitempty"`
	InputSummary string   `json:"input_summary,omitempty"`
}

// OpenCodePartState describes the exact SQLite row state for a targeted
// (session_id, call_id) pair used for pre-send verification and post-submit
// outcome receipt confirmation.
type OpenCodePartState struct {
	Found       bool   `json:"found"`
	SessionID   string `json:"session_id,omitempty"`
	MessageID   string `json:"message_id,omitempty"`
	PartID      string `json:"part_id,omitempty"`
	CallID      string `json:"call_id,omitempty"`
	Tool        string `json:"tool,omitempty"`
	Status      string `json:"status,omitempty"`
	Error       string `json:"error,omitempty"`
	TimeUpdated int64  `json:"time_updated,omitempty"`
	Reverted    bool   `json:"reverted,omitempty"`
	Aborted     bool   `json:"aborted,omitempty"`
}

// OpenCodeCallCheckSnapshot is the compact JSON payload produced by the host
// read-only SQLite `callcheck` query for OpenCode 2.5+ (`v25`) and 1.x (`v1`).
type OpenCodeCallCheckSnapshot struct {
	Schema         string             `json:"sc"`
	SessionID      string             `json:"sid"`
	Found          bool               `json:"found"`
	Title          string             `json:"title,omitempty"`
	Dir            string             `json:"dir,omitempty"`
	NewerSessionID string             `json:"newer_sid,omitempty"`
	Aborted        bool               `json:"aborted,omitempty"`
	LastRole       string             `json:"last_role,omitempty"`
	Parts          []OpenCodeCallPart `json:"parts,omitempty"`
	Target         *OpenCodePartState `json:"target,omitempty"`
}

// OpenCodeInstanceMatch is the resolved v2 call-ID binding result for an
// OpenCode 2.5+ or 1.x standalone prompt.
type OpenCodeInstanceMatch struct {
	Status       InstanceStatus
	CallID       string // verbatim call_id / callID / id (never trimmed or truncated)
	ToolName     string
	Command      string
	InputSummary string
	TimeUpdated  int64
	Candidates   []string
}

var (
	ocQuestionStepProgressRe = regexp.MustCompile(`(?i)(?:\bquestions?\s+|\()(\d+)\s*(?:/|of)\s*(\d+)\b`)
	ocQuestionStepBareRe     = regexp.MustCompile(`(?i)^\s*(?:step\s+|q\s*)?(\d+)\s*(?:/|of)\s*(\d+)\b`)
	ocIntermediateFooterRe   = regexp.MustCompile(`(?i)\benter\s+(?:next|continue)\b`)
	ocFinalSubmitFooterRe    = regexp.MustCompile(`(?i)\benter\s+(?:submit|confirm)\b`)
	ocCardPathTokenRe        = regexp.MustCompile(`(?:^|[\s"'(\[])((?:\.{0,2}/)?[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)+|[A-Za-z0-9._-]+\.[A-Za-z0-9]{1,12})(?:$|[\s"')\].,:;])`)
)

func isOpenCodeQuestionTool(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "question", "askuserquestion":
		return true
	default:
		return false
	}
}

func isOpenCodeShellTool(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "bash", "shell":
		return true
	default:
		return false
	}
}

func isOpenCodeIntermediateQuestionStep(rd DialogReadiness) bool {
	if !rd.Ready || rd.Menu == nil {
		return false
	}
	if f := strings.TrimSpace(rd.Menu.Footer); f != "" {
		if ocIntermediateFooterRe.MatchString(f) && !ocFinalSubmitFooterRe.MatchString(f) {
			return true
		}
	}
	for _, raw := range strings.Split(rd.Menu.Subject, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if isAskTabBarLine(raw) {
			// Multi-tab OpenCode question bar with a Submit tab: any tab other
			// than the final Submit/Review step is intermediate.
			if !strings.Contains(strings.ToLower(line), "review") {
				return true
			}
		}
		for _, re := range []*regexp.Regexp{ocQuestionStepProgressRe, ocQuestionStepBareRe} {
			if m := re.FindStringSubmatch(line); m != nil {
				cur, err1 := strconv.Atoi(m[1])
				total, err2 := strconv.Atoi(m[2])
				if err1 == nil && err2 == nil && cur >= 1 && total > 1 && cur < total {
					return true
				}
			}
		}
	}
	return false
}

func isOpenCodeOSExecutionError(low string) bool {
	if strings.Contains(low, "eacces") ||
		strings.Contains(low, "eperm") ||
		strings.Contains(low, "enoent") ||
		strings.Contains(low, "exit code") ||
		strings.Contains(low, "exit status") ||
		strings.Contains(low, "/bin/sh:") ||
		strings.Contains(low, "/bin/bash:") ||
		strings.HasPrefix(low, "sh:") ||
		strings.HasPrefix(low, "bash:") ||
		strings.HasPrefix(low, "zsh:") {
		return true
	}
	if strings.Contains(low, "permission denied") && (strings.Contains(low, ", open ") ||
		strings.Contains(low, ", stat ") ||
		strings.Contains(low, ", mkdir ") ||
		strings.Contains(low, ", unlink ") ||
		strings.Contains(low, ", chmod ") ||
		strings.Contains(low, ": permission denied")) {
		return true
	}
	return false
}

// IsOpenCodeRejectedResult reports whether an OpenCode tool error string
// represents an explicit user rejection/denial/dismissal of a permission or
// question prompt (never an OS/command execution failure such as EACCES).
func IsOpenCodeRejectedResult(errText string) bool {
	low := strings.ToLower(strings.TrimSpace(errText))
	if low == "" || isOpenCodeOSExecutionError(low) {
		return false
	}
	switch low {
	case "rejected", "denied", "dismissed", "declined", "cancelled", "canceled",
		"permission rejected", "permission denied":
		return true
	}
	return strings.Contains(low, "rejected permission") ||
		strings.Contains(low, "permission rejected") ||
		strings.Contains(low, "user rejected") ||
		strings.Contains(low, "the user rejected") ||
		strings.Contains(low, "rejected by user") ||
		strings.Contains(low, "rejected by the user") ||
		strings.Contains(low, "rejected this tool") ||
		strings.Contains(low, "rejected the tool") ||
		strings.Contains(low, "rejected the request") ||
		strings.Contains(low, "permission denied by user") ||
		strings.Contains(low, "permission denied by the user") ||
		strings.Contains(low, "user denied") ||
		strings.Contains(low, "denied by user") ||
		strings.Contains(low, "denied by the user") ||
		strings.Contains(low, "user declined") ||
		strings.Contains(low, "declined by user") ||
		strings.Contains(low, "declined by the user") ||
		strings.Contains(low, "user dismissed") ||
		strings.Contains(low, "dismissed by user") ||
		strings.Contains(low, "dismissed by the user") ||
		strings.Contains(low, "question dismissed") ||
		strings.Contains(low, "dismissed this question") ||
		strings.Contains(low, "cancelled by user") ||
		strings.Contains(low, "canceled by user") ||
		strings.Contains(low, "cancelled by the user") ||
		strings.Contains(low, "canceled by the user")
}

// OpenCodeToolCompatibleWithDialog reports whether an OpenCode pending tool
// name is compatible with the ready OpenCode dialog currently rendered on
// screen (question <-> V2DialogQuestion; non-question tool <-> V2DialogPermission).
func OpenCodeToolCompatibleWithDialog(toolName string, rd DialogReadiness) bool {
	if !rd.Ready || rd.Menu == nil {
		return false
	}
	if strings.TrimSpace(toolName) == "" {
		return false
	}
	dk := ClassifyDialogKind("opencode", rd)
	if isOpenCodeQuestionTool(toolName) {
		return dk == V2DialogQuestion
	}
	return dk == V2DialogPermission
}

// OpenCodeActiveTailTools returns the active (status in {"pending","running"}),
// non-reverted tool parts at the tail of the latest non-reverted assistant
// message in snap, matching (*OpenCode).OpenTool() turn-tail semantics:
//   - returns nil if the session is missing, unsupported schema (e.g. v20_24),
//     the latest non-reverted message is not an assistant message, or the
//     assistant turn was aborted;
//   - any non-reverted assistant text/reasoning/step-finish part that follows
//     an earlier running/pending tool part clears that stale tool part.
func OpenCodeActiveTailTools(snap OpenCodeCallCheckSnapshot) []OpenCodeCallPart {
	if !snap.Found || (snap.Schema != "v25" && snap.Schema != "v1") {
		return nil
	}
	if snap.LastRole != "assistant" || snap.Aborted {
		return nil
	}
	var tail []OpenCodeCallPart
	for _, p := range snap.Parts {
		if p.Reverted {
			continue
		}
		switch p.Type {
		case "tool":
			if p.Status == "pending" || p.Status == "running" {
				tail = append(tail, p)
			}
		case "step-finish":
			tail = nil
		case "text", "reasoning":
			if p.HasText {
				tail = nil
			}
		}
	}
	return tail
}

// extractOpenCodeActiveCardBody extracts ONLY the body lines belonging to the
// bottommost active OpenCode dialog card (never any scrollback above the card
// boundary, and never the option/button/footer rows at or below the menu row).
func extractOpenCodeActiveCardBody(rawScreen string, rd DialogReadiness) string {
	if !rd.Ready || rd.Menu == nil {
		return ""
	}
	plain := cleanMenuScreen(rawScreen)
	if strings.TrimSpace(plain) == "" {
		return ""
	}
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	if block, hasSidebar := extractOpenCodeBottomSidebarCard(lines); hasSidebar {
		// Determine where the active option/button row starts inside block.
		limit := len(block)
		if rd.Menu.Kind == "opencode_horizontal" {
			// Walk bottom-up inside block to find the horizontal button bar.
			for i := len(block) - 1; i >= 0; i-- {
				row := strings.TrimSpace(block[i])
				if row == "" || isOpenCodePathFooter(row) || isOpenCodeKeyHintFooter(row) {
					continue
				}
				hits := 0
				for _, opt := range rd.Menu.Options {
					if opt.Label != "" && strings.Contains(row, opt.Label) {
						hits++
					}
				}
				if hits >= 2 {
					limit = i
					break
				}
			}
		} else if rd.Menu.MenuTop >= 0 && rd.Menu.MenuTop < len(block) {
			limit = rd.Menu.MenuTop
		}
		var out []string
		for _, l := range block[:limit] {
			if t := strings.TrimSpace(l); t != "" {
				out = append(out, t)
			}
		}
		return strings.Join(out, "\n")
	}
	return strings.TrimSpace(rd.Menu.Subject)
}

func isShellTokenBoundaryByte(b byte) bool {
	if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
		return false
	}
	switch b {
	case '_', '-', '/', '.', '$':
		return false
	default:
		return true
	}
}

func tokenAppearsWithShellBoundary(haystack, tok string) bool {
	if tok == "" || haystack == "" {
		return false
	}
	for off := 0; off < len(haystack); {
		idx := strings.Index(haystack[off:], tok)
		if idx < 0 {
			return false
		}
		start := off + idx
		end := start + len(tok)
		leftOK := start == 0 || isShellTokenBoundaryByte(haystack[start-1])
		rightOK := end == len(haystack) || isShellTokenBoundaryByte(haystack[end])
		if leftOK && rightOK {
			return true
		}
		off = start + 1
	}
	return false
}

func stripPromptDollarPrefix(line string) string {
	t := strings.TrimSpace(line)
	if strings.HasPrefix(t, "$ ") {
		return strings.TrimSpace(t[2:])
	}
	return t
}

func openCodeCommandMatchesCard(cmd, cardBody string) bool {
	var cmdLines []string
	for _, raw := range strings.Split(cmd, "\n") {
		if t := collapseStepWhitespace(raw); t != "" {
			cmdLines = append(cmdLines, t)
		}
	}
	if len(cmdLines) == 0 {
		return false
	}
	var cardLines []string
	for _, raw := range strings.Split(cardBody, "\n") {
		if t := collapseStepWhitespace(stripPromptDollarPrefix(raw)); t != "" {
			cardLines = append(cardLines, t)
		}
	}
	if len(cardLines) == 0 {
		return false
	}
	if len(cmdLines) == 1 {
		want := cmdLines[0]
		for _, cl := range cardLines {
			if cl == want || tokenAppearsWithShellBoundary(cl, want) {
				return true
			}
		}
		normCard := strings.Join(cardLines, " ")
		return tokenAppearsWithShellBoundary(normCard, want)
	}
	// Multi-line command: require ALL non-empty command lines to appear
	// consecutively in order inside the active card body (never a single
	// interior line).
	for i := 0; i+len(cmdLines) <= len(cardLines); i++ {
		if cardLines[i] != cmdLines[0] {
			continue
		}
		allMatch := true
		for j := 1; j < len(cmdLines); j++ {
			if cardLines[i+j] != cmdLines[j] {
				allMatch = false
				break
			}
		}
		if allMatch {
			return true
		}
	}
	return false
}

func openCodePathsMatchCard(paths []string, cardBody string) bool {
	if len(paths) == 0 || strings.TrimSpace(cardBody) == "" {
		return false
	}
	normCard := strings.ReplaceAll(cardBody, `\`, `/`)
	// First check git/patch headers via strict CodexPatchCallMatchesScreen.
	if CodexPatchCallMatchesScreen(paths, normCard) {
		// Double-check against explicit path tokens in cardBody so a relative
		// root path "a.go" never matches "pkg/a.go" even outside diff headers.
		var screenPaths []string
		seen := make(map[string]struct{})
		for _, m := range ocCardPathTokenRe.FindAllStringSubmatch(normCard, -1) {
			sp := normalizePatchMatchPath(m[1])
			if sp == "" {
				continue
			}
			if _, dup := seen[sp]; !dup {
				seen[sp] = struct{}{}
				screenPaths = append(screenPaths, sp)
			}
		}
		if len(screenPaths) > 0 {
			for _, cp := range paths {
				for _, sp := range screenPaths {
					if patchPathMatchesScreenPath(cp, sp) {
						return true
					}
				}
			}
			return false
		}
		return true
	}
	return false
}

func openCodePartMatchesCard(p OpenCodeCallPart, cardBody string) bool {
	if strings.TrimSpace(cardBody) == "" {
		return false
	}
	if isOpenCodeShellTool(p.Tool) {
		// Shell/bash calls require a non-empty command that matches inside the
		// active card body; empty/incomplete command inputs never match.
		return openCodeCommandMatchesCard(p.Command, cardBody)
	}
	if strings.TrimSpace(p.Command) != "" {
		return openCodeCommandMatchesCard(p.Command, cardBody)
	}
	if len(p.Paths) > 0 {
		return openCodePathsMatchCard(p.Paths, cardBody)
	}
	if len(p.Questions) > 0 {
		normCard := collapseStepWhitespace(cardBody)
		for _, q := range p.Questions {
			if nq := collapseStepWhitespace(q); nq != "" && strings.Contains(normCard, nq) {
				return true
			}
		}
		return false
	}
	if sum := collapseStepWhitespace(p.InputSummary); sum != "" {
		return tokenAppearsWithPathBoundary(collapseStepWhitespace(cardBody), sum)
	}
	return false
}

// ResolveOpenCodeCallV2 resolves the authoritative verbatim pending OpenCode
// tool call_id from snap against a ready OpenCode terminal screen (preserving
// ANSI SGR for opencode_horizontal focus detection).
func ResolveOpenCodeCallV2(snap OpenCodeCallCheckSnapshot, rawScreen string) (OpenCodeInstanceMatch, DialogReadiness) {
	rd := CheckDialogReady("opencode", rawScreen)
	if !rd.Ready {
		return OpenCodeInstanceMatch{Status: InstanceNotFound}, rd
	}
	active := OpenCodeActiveTailTools(snap)
	if len(active) == 0 {
		return OpenCodeInstanceMatch{Status: InstanceNotFound}, rd
	}
	var compat []OpenCodeCallPart
	for _, p := range active {
		if OpenCodeToolCompatibleWithDialog(p.Tool, rd) {
			compat = append(compat, p)
		}
	}
	switch len(compat) {
	case 0:
		return OpenCodeInstanceMatch{Status: InstanceNotFound}, rd
	case 1:
		p := compat[0]
		if p.CallID == "" {
			return OpenCodeInstanceMatch{Status: InstanceNotFound}, rd
		}
		return OpenCodeInstanceMatch{
			Status:       InstanceOK,
			CallID:       p.CallID,
			ToolName:     p.Tool,
			Command:      p.Command,
			InputSummary: p.InputSummary,
			TimeUpdated:  p.TimeUpdated,
		}, rd
	default:
		cardBody := extractOpenCodeActiveCardBody(rawScreen, rd)
		var matched []OpenCodeCallPart
		for _, p := range compat {
			if openCodePartMatchesCard(p, cardBody) {
				matched = append(matched, p)
			}
		}
		if len(matched) == 1 && matched[0].CallID != "" {
			p := matched[0]
			return OpenCodeInstanceMatch{
				Status:       InstanceOK,
				CallID:       p.CallID,
				ToolName:     p.Tool,
				Command:      p.Command,
				InputSummary: p.InputSummary,
				TimeUpdated:  p.TimeUpdated,
			}, rd
		}
		cands := make([]string, 0, len(compat))
		for _, p := range compat {
			cands = append(cands, p.CallID)
		}
		return OpenCodeInstanceMatch{
			Status:     InstanceAmbiguous,
			Candidates: cands,
		}, rd
	}
}

// VerifyOpenCodeCallPendingV2 confirms before sending keys that wantCallID has
// not already reached a terminal state ("completed"/"error") AND resolves
// uniquely to wantCallID verbatim against the ready OpenCode screen.
func VerifyOpenCodeCallPendingV2(snap OpenCodeCallCheckSnapshot, wantCallID, rawScreen string) (OpenCodeInstanceMatch, DialogReadiness) {
	rd := CheckDialogReady("opencode", rawScreen)
	if wantCallID == "" || !snap.Found || (snap.Schema != "v25" && snap.Schema != "v1") {
		return OpenCodeInstanceMatch{Status: InstanceNotFound}, rd
	}
	if t := snap.Target; t != nil && t.Found && t.SessionID == snap.SessionID && t.CallID == wantCallID {
		if !t.Reverted && !t.Aborted && (t.Status == "completed" || t.Status == "error") {
			return OpenCodeInstanceMatch{
				Status:      InstanceAnswered,
				CallID:      wantCallID,
				ToolName:    t.Tool,
				TimeUpdated: t.TimeUpdated,
			}, rd
		}
	}
	match, rd := ResolveOpenCodeCallV2(snap, rawScreen)
	if !rd.Ready {
		return OpenCodeInstanceMatch{Status: InstanceNotFound}, rd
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
		return OpenCodeInstanceMatch{Status: InstanceNotFound}, rd
	}
}

// CheckOpenCodePartOutcome evaluates a queried OpenCode SQLite part row for
// (wantSessionID, wantCallID) against the pre-submit beforeTimeUpdated
// baseline (per screenmatch-design-v1 §2.2.3 & §4.5):
//   - Requires verbatim session_id == wantSessionID and call_id == wantCallID.
//   - Returns Aborted=true, Resolved=false if the row/message was reverted by
//     /undo or the assistant turn was aborted (stopping polling with no receipt).
//   - Requires time_updated > beforeTimeUpdated and status in {"completed","error"}.
//   - Classifies user rejection/denial/dismissal errors as ReceiptVerdictDenied,
//     completed question tools as ReceiptVerdictAnswered, and all other
//     completed or non-rejection error outcomes (including OS EACCES failures)
//     as ReceiptVerdictAllowed.
func CheckOpenCodePartOutcome(part OpenCodePartState, wantSessionID, wantCallID string, beforeTimeUpdated int64) LogCallOutcome {
	if wantSessionID == "" || wantCallID == "" {
		return LogCallOutcome{}
	}
	if !part.Found {
		if part.Reverted || part.Aborted {
			return LogCallOutcome{Aborted: true}
		}
		return LogCallOutcome{}
	}
	if part.SessionID != wantSessionID || part.CallID != wantCallID {
		return LogCallOutcome{}
	}
	if part.Reverted || part.Aborted {
		return LogCallOutcome{Aborted: true}
	}
	if part.TimeUpdated <= beforeTimeUpdated {
		return LogCallOutcome{}
	}
	switch part.Status {
	case "completed":
		if isOpenCodeQuestionTool(part.Tool) {
			return LogCallOutcome{
				Resolved: true,
				Verdict:  ReceiptVerdictAnswered,
			}
		}
		return LogCallOutcome{
			Resolved: true,
			Verdict:  ReceiptVerdictAllowed,
		}
	case "error":
		if IsOpenCodeRejectedResult(part.Error) {
			return LogCallOutcome{
				Resolved: true,
				Verdict:  ReceiptVerdictDenied,
				IsError:  true,
			}
		}
		return LogCallOutcome{
			Resolved: true,
			Verdict:  ReceiptVerdictAllowed,
			IsError:  true,
		}
	default:
		return LogCallOutcome{}
	}
}
