package convo

import (
	"bytes"
	"encoding/json"
	"strings"
)

// ReceiptVerdict is the canonical outcome derived strictly from the agent's
// final log record (never from the label clicked in the web UI).
type ReceiptVerdict string

const (
	ReceiptVerdictNone     ReceiptVerdict = ""
	ReceiptVerdictAllowed  ReceiptVerdict = "allowed"
	ReceiptVerdictDenied   ReceiptVerdict = "denied"
	ReceiptVerdictAnswered ReceiptVerdict = "answered"
)

// LogCallOutcome describes the post-cursor log state for one tool invocation.
// Resolved is true ONLY when a complete, newline-terminated, verbatim-matching
// final result record appeared strictly after the pre-submit log cursor.
// Aborted is true when a turn-ending / interruption / user-cancellation record
// appeared before any final result (signaling the caller to stop polling
// immediately without writing a receipt).
type LogCallOutcome struct {
	Resolved bool
	Aborted  bool
	Verdict  ReceiptVerdict
	IsError  bool
}

// ComputePostCursorOffset locates the exact byte offset in latest where bytes
// appended strictly AFTER baseline begin.
//
// Fail-closed contract:
//   - If baseline is empty, returns (0, true).
//   - If latest starts with baseline verbatim (exact prefix match), returns
//     (len(baseline), true).
//   - Any truncation, rewrite, rotation, or rolling tail shift returns (0, false)
//     so callers never confirm a receipt from a non-contiguous log.
func ComputePostCursorOffset(baseline, latest []byte) (int, bool) {
	if len(baseline) == 0 {
		return 0, true
	}
	if len(latest) < len(baseline) {
		return 0, false
	}
	if bytes.HasPrefix(latest, baseline) {
		return len(baseline), true
	}
	return 0, false
}

// sliceCompletePostCursorLines extracts only complete, newline-terminated JSONL
// lines strictly after fromOffset:
//   - If fromOffset is mid-line (fromOffset > 0 && data[fromOffset-1] != '\n'),
//     the partial record spanning the cursor is skipped up through its '\n'.
//   - Any trailing segment that does not end with '\n' is excluded so incomplete
//     or mid-write JSON records are never parsed.
func sliceCompletePostCursorLines(data []byte, fromOffset int) [][]byte {
	if fromOffset < 0 || fromOffset >= len(data) {
		return nil
	}
	start := fromOffset
	if start > 0 && data[start-1] != '\n' {
		nl := bytes.IndexByte(data[start:], '\n')
		if nl < 0 {
			return nil
		}
		start += nl + 1
		if start >= len(data) {
			return nil
		}
	}
	suffix := data[start:]
	lastNL := bytes.LastIndexByte(suffix, '\n')
	if lastNL < 0 {
		return nil
	}
	return bytes.Split(suffix[:lastNL], []byte("\n"))
}

// CheckClaudeToolResultAfter inspects jsonlData strictly from fromOffset
// onward for a complete, newline-terminated, non-sidechain type="user" JSONL
// line containing a content block with exact type=="tool_result" and verbatim
// tool_use_id == toolUseID (no TrimSpace, no truncation).
//
// If a matching tool_result already existed strictly before fromOffset, this
// function returns Resolved=false. Lines spanning fromOffset or lacking a
// trailing '\n' are ignored. Scanning processes records strictly in log order:
// if a turn abort/interruption record appears before a matching tool_result,
// scanning stops immediately and returns Aborted=true, Resolved=false.
func CheckClaudeToolResultAfter(jsonlData []byte, toolUseID string, fromOffset int) LogCallOutcome {
	if toolUseID == "" || len(jsonlData) == 0 || fromOffset < 0 || fromOffset > len(jsonlData) {
		return LogCallOutcome{}
	}
	// Pass 1: if the target tool_use_id ALREADY had a final tool_result before
	// fromOffset, refuse to confirm it as a post-submit result.
	if fromOffset > 0 {
		if claudeHasExactToolResultInSlice(jsonlData[:fromOffset], toolUseID) {
			return LogCallOutcome{}
		}
	}
	lines := sliceCompletePostCursorLines(jsonlData, fromOffset)
	if len(lines) == 0 {
		return LogCallOutcome{}
	}

	// Pass 2: scan complete post-cursor JSONL lines strictly in log order.
	for _, rawLine := range lines {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var r claudePermRow
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		if r.IsSidechain {
			continue
		}
		if r.Type == "system" && r.Subtype == "turn_duration" {
			return LogCallOutcome{Aborted: true}
		}
		if r.Message == nil || len(r.Message.Content) == 0 {
			continue
		}
		switch r.Type {
		case "user":
			if isClaudeInterruptText(r.Message.Content) {
				return LogCallOutcome{Aborted: true}
			}
			var blocks []claudeBlock
			if json.Unmarshal(r.Message.Content, &blocks) != nil {
				continue
			}
			for _, b := range blocks {
				if b.Type == "tool_result" && b.ToolUseID == toolUseID {
					text, _, _ := resultText(b.Content)
					verdict := classifyClaudeToolResultVerdict(b.IsError, text, r.ToolUseResult)
					return LogCallOutcome{
						Resolved: true,
						Verdict:  verdict,
						IsError:  b.IsError,
					}
				}
			}
		case "assistant":
			if r.Message.StopReason == "end_turn" || r.Message.StopReason == "stop_sequence" {
				return LogCallOutcome{Aborted: true}
			}
		}
	}
	return LogCallOutcome{}
}

func claudeHasExactToolResultInSlice(data []byte, toolUseID string) bool {
	for _, rawLine := range bytes.Split(data, []byte("\n")) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var r claudePermRow
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		if r.IsSidechain || r.Type != "user" || r.Message == nil || len(r.Message.Content) == 0 {
			continue
		}
		var blocks []claudeBlock
		if json.Unmarshal(r.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == "tool_result" && b.ToolUseID == toolUseID {
				return true
			}
		}
	}
	return false
}

func classifyClaudeToolResultVerdict(isError bool, text string, toolUseResult json.RawMessage) ReceiptVerdict {
	if isError && isClaudeReceiptRejectedResult(text) {
		return ReceiptVerdictDenied
	}
	if !isError && len(parseAskAnswerKeys(toolUseResult)) > 0 {
		return ReceiptVerdictAnswered
	}
	return ReceiptVerdictAllowed
}

// isCodexCanceledResult reports whether a non-executed Codex tool output
// represents user cancellation/interruption (e.g. "aborted by user after 6.7s")
// rather than an approval decision. Canceled calls must dismiss the card
// without writing a receipt or confirmation audit.
func isCodexCanceledResult(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return false
	}
	return strings.HasPrefix(low, "aborted by user") ||
		strings.HasPrefix(low, "canceled by user") ||
		strings.HasPrefix(low, "cancelled by user") ||
		strings.HasPrefix(low, "interrupted by user") ||
		strings.HasPrefix(low, "execution aborted")
}

// CheckCodexCallOutcomeAfter inspects a Codex rollout JSONL log for a complete,
// newline-terminated terminal execution output belonging verbatim to wantCallID
// (no TrimSpace, no 128-byte truncation) that appeared strictly after
// fromOffset.
//
// Pass 1 scans [0:fromOffset] only to seed call names and code-mode active
// cell links (`activeCell[execID] = cid`, `cellToCall[cid] = execID`,
// `waitToCell[waitID] = cid`) and fails closed if wantCallID already had a
// terminal output before fromOffset.
//
// Pass 2 scans complete post-cursor JSONL lines strictly in log order:
//   - Intermediate "Script running with cell ID <cellID>" outputs are NEVER
//     terminal; they replace activeCell[execID] (retiring any older cell ID)
//     so only the latest active cell can resolve wantCallID.
//   - `turn_aborted`, `task_complete`, and `thread_rolled_back` stop scanning
//     immediately and return Aborted=true, Resolved=false.
//   - User cancellation outputs (e.g. "aborted by user after 6.7s", direct or
//     via active wait chain) return Aborted=true, Resolved=false.
//   - `item_completed` and `request_user_input_async` acknowledgements NEVER
//     confirm a receipt.
//
// FindActiveCodexCellID scans a pre-submit Codex rollout tail and returns the
// latest still-active code-mode cell ID and tool name bound verbatim to
// wantCallID, so post-submit receipt confirmation never loses the call->cell
// link even if large pre-cursor noise lines sit between the yield output and
// the submit cursor.
func FindActiveCodexCellID(jsonlData []byte, wantCallID string) (cellID string, toolName string) {
	if wantCallID == "" || len(jsonlData) == 0 {
		return "", ""
	}
	callName := make(map[string]string)
	activeCell := make(map[string]string)
	cellToCall := make(map[string]string)
	waitToCell := make(map[string]string)

	setActive := func(execID, newCellID string) {
		if execID == "" || newCellID == "" {
			return
		}
		if prev := activeCell[execID]; prev != "" && prev != newCellID {
			if cellToCall[prev] == execID {
				delete(cellToCall, prev)
			}
		}
		activeCell[execID] = newCellID
		cellToCall[newCellID] = execID
	}
	clearActive := func(execID string) {
		if prev := activeCell[execID]; prev != "" {
			if cellToCall[prev] == execID {
				delete(cellToCall, prev)
			}
			delete(activeCell, execID)
		}
	}

	for _, rawLine := range bytes.Split(jsonlData, []byte("\n")) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var r codexRow
		if json.Unmarshal(line, &r) != nil || r.Type != "response_item" || len(r.Payload) == 0 {
			continue
		}
		var p codexPayload
		if json.Unmarshal(r.Payload, &p) != nil {
			continue
		}
		switch p.Type {
		case "function_call", "custom_tool_call":
			if p.CallID == "" {
				continue
			}
			callName[p.CallID] = p.Name
			if p.Type == "function_call" && p.Name == "wait" {
				if cid := parseCodexWaitCellID(p.Arguments); cid != "" {
					waitToCell[p.CallID] = cid
				}
			}
		case "custom_tool_call_output":
			if p.CallID == "" {
				continue
			}
			if cid, running := codexExecRunningCellID(rawOutput(p.Output)); running {
				setActive(p.CallID, cid)
			} else {
				clearActive(p.CallID)
			}
		case "function_call_output":
			if p.CallID == "" {
				continue
			}
			raw := rawOutput(p.Output)
			if cid, running := codexExecRunningCellID(raw); running {
				setActive(p.CallID, cid)
			} else if p.CallID == wantCallID && callName[wantCallID] != "request_user_input_async" {
				clearActive(p.CallID)
			} else if cid := waitToCell[p.CallID]; cid != "" {
				if execID := cellToCall[cid]; execID != "" && activeCell[execID] == cid {
					if nextCID, running := codexExecRunningCellID(raw); running {
						setActive(execID, nextCID)
					} else {
						clearActive(execID)
					}
				}
			}
		}
	}
	return activeCell[wantCallID], callName[wantCallID]
}

func CheckCodexCallOutcomeAfter(jsonlData []byte, wantCallID string, fromOffset int) LogCallOutcome {
	return CheckCodexCallOutcomeAfterWithSeed(jsonlData, wantCallID, fromOffset, "", "")
}

func CheckCodexCallOutcomeAfterWithSeed(jsonlData []byte, wantCallID string, fromOffset int, initialCellID, initialToolName string) LogCallOutcome {
	if wantCallID == "" || len(jsonlData) == 0 || fromOffset < 0 || fromOffset > len(jsonlData) {
		return LogCallOutcome{}
	}

	callName := make(map[string]string)
	activeCell := make(map[string]string) // execCallID -> latest active cellID
	cellToCall := make(map[string]string) // latest active cellID -> execCallID
	waitToCell := make(map[string]string) // waitCallID -> cellID

	setActiveCell := func(execID, newCellID string) {
		if execID == "" || newCellID == "" {
			return
		}
		if prev := activeCell[execID]; prev != "" && prev != newCellID {
			if cellToCall[prev] == execID {
				delete(cellToCall, prev)
			}
		}
		activeCell[execID] = newCellID
		cellToCall[newCellID] = execID
	}
	clearActiveCell := func(execID string) {
		if prev := activeCell[execID]; prev != "" {
			if cellToCall[prev] == execID {
				delete(cellToCall, prev)
			}
			delete(activeCell, execID)
		}
	}

	if initialToolName != "" {
		callName[wantCallID] = initialToolName
	}
	if initialCellID != "" {
		setActiveCell(wantCallID, initialCellID)
	}

	// Pass 1: seed metadata and active code-mode cell chain from pre-cursor lines.
	if fromOffset > 0 {
		for _, rawLine := range bytes.Split(jsonlData[:fromOffset], []byte("\n")) {
			line := bytes.TrimSpace(rawLine)
			if len(line) == 0 || line[0] != '{' {
				continue
			}
			var r codexRow
			if json.Unmarshal(line, &r) != nil || r.Type != "response_item" || len(r.Payload) == 0 {
				continue
			}
			var p codexPayload
			if json.Unmarshal(r.Payload, &p) != nil {
				continue
			}
			switch p.Type {
			case "function_call", "custom_tool_call":
				if p.CallID == "" {
					continue
				}
				callName[p.CallID] = p.Name
				if p.Type == "function_call" && p.Name == "wait" {
					if cid := parseCodexWaitCellID(p.Arguments); cid != "" {
						waitToCell[p.CallID] = cid
					}
				}
			case "custom_tool_call_output":
				if p.CallID == "" {
					continue
				}
				raw := rawOutput(p.Output)
				if cid, running := codexExecRunningCellID(raw); running {
					setActiveCell(p.CallID, cid)
					continue
				}
				clearActiveCell(p.CallID)
				if p.CallID == wantCallID {
					// Already terminally resolved before the submit cursor.
					return LogCallOutcome{}
				}
			case "function_call_output":
				if p.CallID == "" {
					continue
				}
				raw := rawOutput(p.Output)
				if p.CallID == wantCallID {
					if callName[wantCallID] == "request_user_input_async" {
						continue
					}
					if cid, running := codexExecRunningCellID(raw); running {
						setActiveCell(p.CallID, cid)
						continue
					}
					clearActiveCell(p.CallID)
					// Already terminally resolved before the submit cursor.
					return LogCallOutcome{}
				}
				if cid := waitToCell[p.CallID]; cid != "" {
					if execID := cellToCall[cid]; execID != "" && activeCell[execID] == cid {
						if nextCID, running := codexExecRunningCellID(raw); running {
							setActiveCell(execID, nextCID)
						} else {
							clearActiveCell(execID)
							if execID == wantCallID {
								// Already terminally resolved via wait before the submit cursor.
								return LogCallOutcome{}
							}
						}
					}
				}
			}
		}
	}

	lines := sliceCompletePostCursorLines(jsonlData, fromOffset)
	if len(lines) == 0 {
		return LogCallOutcome{}
	}

	// Pass 2: inspect complete post-cursor JSONL lines strictly in log order.
	for _, rawLine := range lines {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var r codexRow
		if json.Unmarshal(line, &r) != nil || len(r.Payload) == 0 {
			continue
		}
		var p codexPayload
		if json.Unmarshal(r.Payload, &p) != nil {
			continue
		}
		switch r.Type {
		case "event_msg":
			switch p.Type {
			case "turn_aborted", "task_complete", "thread_rolled_back":
				return LogCallOutcome{Aborted: true}
			}
		case "response_item":
			switch p.Type {
			case "function_call", "custom_tool_call":
				if p.CallID == "" {
					continue
				}
				callName[p.CallID] = p.Name
				if p.Type == "function_call" && p.Name == "wait" {
					if cid := parseCodexWaitCellID(p.Arguments); cid != "" {
						waitToCell[p.CallID] = cid
					}
				}
			case "custom_tool_call_output":
				if p.CallID == "" {
					continue
				}
				raw := rawOutput(p.Output)
				if cid, running := codexExecRunningCellID(raw); running {
					setActiveCell(p.CallID, cid)
					continue
				}
				clearActiveCell(p.CallID)
				if p.CallID == wantCallID {
					return classifyCodexTerminalOutcome(callName[wantCallID], p.Output)
				}
			case "function_call_output":
				if p.CallID == "" {
					continue
				}
				raw := rawOutput(p.Output)
				if p.CallID == wantCallID {
					if callName[wantCallID] == "request_user_input_async" {
						continue
					}
					if cid, running := codexExecRunningCellID(raw); running {
						setActiveCell(p.CallID, cid)
						continue
					}
					clearActiveCell(p.CallID)
					return classifyCodexTerminalOutcome(callName[wantCallID], p.Output)
				}
				if cid := waitToCell[p.CallID]; cid != "" {
					if execID := cellToCall[cid]; execID != "" && activeCell[execID] == cid {
						if nextCID, running := codexExecRunningCellID(raw); running {
							setActiveCell(execID, nextCID)
							continue
						}
						clearActiveCell(execID)
						if execID == wantCallID {
							return classifyCodexTerminalOutcome(callName[wantCallID], p.Output)
						}
					}
				}
			}
		}
	}
	return LogCallOutcome{}
}

func classifyCodexTerminalOutcome(toolName string, output json.RawMessage) LogCallOutcome {
	text, failed, _, ran := codexResultInfo(output)
	if !ran && isCodexCanceledResult(text) {
		return LogCallOutcome{Aborted: true}
	}
	if !ran && isCodexRejectedResult(text) {
		return LogCallOutcome{Resolved: true, Verdict: ReceiptVerdictDenied, IsError: true}
	}
	if toolName == "request_user_input" {
		return LogCallOutcome{Resolved: true, Verdict: ReceiptVerdictAnswered, IsError: failed}
	}
	return LogCallOutcome{Resolved: true, Verdict: ReceiptVerdictAllowed, IsError: failed}
}
