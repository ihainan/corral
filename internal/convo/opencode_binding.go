package convo

import (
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
	Schema    string             `json:"sc"`
	SessionID string             `json:"sid"`
	Found     bool               `json:"found"`
	Aborted   bool               `json:"aborted,omitempty"`
	LastRole  string             `json:"last_role,omitempty"`
	Parts     []OpenCodeCallPart `json:"parts,omitempty"`
	Target    *OpenCodePartState `json:"target,omitempty"`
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

func isOpenCodeQuestionTool(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "question", "askuserquestion":
		return true
	default:
		return false
	}
}

// IsOpenCodeRejectedResult reports whether an OpenCode tool error string
// represents an explicit user rejection/denial/dismissal of a permission or
// question prompt (rather than a tool that was allowed to execute and failed).
func IsOpenCodeRejectedResult(errText string) bool {
	low := strings.ToLower(strings.TrimSpace(errText))
	if low == "" {
		return false
	}
	switch low {
	case "rejected", "denied", "dismissed", "declined", "cancelled", "canceled":
		return true
	}
	return strings.Contains(low, "rejected permission") ||
		strings.Contains(low, "user rejected") ||
		strings.Contains(low, "rejected by user") ||
		strings.Contains(low, "rejected by the user") ||
		strings.Contains(low, "rejected this tool") ||
		strings.Contains(low, "rejected the tool") ||
		strings.Contains(low, "rejected the request") ||
		strings.Contains(low, "permission denied by user") ||
		strings.Contains(low, "permission denied by the user") ||
		strings.Contains(low, "permission denied") ||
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

func openCodePartMatchesScreen(p OpenCodeCallPart, rawScreen string) bool {
	plain := cleanMenuScreen(rawScreen)
	if strings.TrimSpace(plain) == "" {
		return false
	}
	plainLines := strings.Split(plain, "\n")
	for i, l := range plainLines {
		plainLines[i] = ocLeftBarStripRe.ReplaceAllString(l, "")
	}
	stripped := strings.Join(plainLines, "\n")
	normPlain := collapseStepWhitespace(stripped)
	if normPlain == "" {
		return false
	}
	if cmd := strings.TrimSpace(p.Command); cmd != "" {
		if normCmd := collapseStepWhitespace(cmd); normCmd != "" && strings.Contains(normPlain, normCmd) {
			return true
		}
		for _, line := range strings.Split(cmd, "\n") {
			if fl := collapseStepWhitespace(line); len([]rune(fl)) >= 6 && strings.Contains(normPlain, fl) {
				return true
			}
		}
		return false
	}
	if len(p.Paths) > 0 {
		return CodexPatchCallMatchesScreen(p.Paths, stripped)
	}
	if len(p.Questions) > 0 {
		for _, q := range p.Questions {
			if nq := collapseStepWhitespace(q); nq != "" && strings.Contains(normPlain, nq) {
				return true
			}
		}
		return false
	}
	if sum := collapseStepWhitespace(p.InputSummary); sum != "" {
		return strings.Contains(normPlain, sum)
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
		var matched []OpenCodeCallPart
		for _, p := range compat {
			if openCodePartMatchesScreen(p, rawScreen) {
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
//     completed or non-rejection error outcomes as ReceiptVerdictAllowed.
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
