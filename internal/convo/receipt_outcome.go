package convo

import (
	"bytes"
	"encoding/json"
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
// Resolved is true ONLY when a complete, verbatim-matching final result record
// appeared strictly after the pre-submit log cursor. Aborted is true when a
// turn-ending / interruption record appeared without any final result for the
// call (signaling the caller to stop polling without writing a receipt).
type LogCallOutcome struct {
	Resolved bool
	Aborted  bool
	Verdict  ReceiptVerdict
	IsError  bool
}

// ComputePostCursorOffset locates the exact byte offset in latest where bytes
// appended AFTER baseline begin.
//
//   - If latest has baseline as a prefix (normal non-rolling growth), returns
//     (len(baseline), true).
//   - If baseline is empty, returns (0, true).
//   - If the tail window rolled forward past its cap, matches the trailing
//     anchor suffix of baseline inside latest and returns the byte index right
//     after that anchor.
//   - If the log was truncated, rewritten, or rolled completely past baseline,
//     returns (0, false) so callers fail closed.
func ComputePostCursorOffset(baseline, latest []byte) (int, bool) {
	if len(baseline) == 0 {
		return 0, true
	}
	if len(latest) == 0 {
		return 0, false
	}
	if bytes.HasPrefix(latest, baseline) {
		return len(baseline), true
	}
	// Rolling tail window: the front of baseline fell off the tail cap, so a
	// suffix of baseline forms a prefix of latest. Locate a trailing anchor
	// from baseline inside latest and verify that every byte of latest before
	// that anchor matches baseline immediately preceding the anchor.
	for _, anchorLen := range []int{4096, 512, 128, 64} {
		if len(baseline) < anchorLen {
			continue
		}
		anchor := baseline[len(baseline)-anchorLen:]
		idx := bytes.LastIndex(latest, anchor)
		if idx < 0 {
			continue
		}
		if bytes.HasSuffix(baseline[:len(baseline)-anchorLen], latest[:idx]) {
			return idx + anchorLen, true
		}
	}
	return 0, false
}

// CheckClaudeToolResultAfter inspects jsonlData strictly from fromOffset
// onward for a complete, non-sidechain type="user" JSONL line containing a
// content block with exact type=="tool_result" and verbatim tool_use_id ==
// toolUseID (no TrimSpace, no truncation).
//
// If a matching tool_result already existed strictly before fromOffset, this
// function returns Resolved=false so pre-submit results never confirm a later
// submit. Incomplete trailing lines are ignored. Turn aborts/interrupts after
// fromOffset without a matching tool_result return Aborted=true, Resolved=false.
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
	if fromOffset == len(jsonlData) {
		return LogCallOutcome{}
	}

	// Pass 2: scan complete JSONL lines strictly after fromOffset.
	aborted := false
	for _, rawLine := range bytes.Split(jsonlData[fromOffset:], []byte("\n")) {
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
			aborted = true
			continue
		}
		if r.Message == nil || len(r.Message.Content) == 0 {
			continue
		}
		switch r.Type {
		case "user":
			if isClaudeInterruptText(r.Message.Content) {
				aborted = true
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
				aborted = true
			}
		}
	}
	return LogCallOutcome{Aborted: aborted}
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
	if isError && isClaudeRejectedResult(text) {
		return ReceiptVerdictDenied
	}
	if !isError && len(parseAskAnswerKeys(toolUseResult)) > 0 {
		return ReceiptVerdictAnswered
	}
	return ReceiptVerdictAllowed
}

// CheckCodexCallOutcomeAfter inspects a Codex rollout JSONL log for a terminal
// execution output belonging verbatim to wantCallID (no TrimSpace, no 128-byte
// truncation) that appeared strictly at or after fromOffset.
//
// Pass 1 scans [0:fromOffset] only to seed call names and code-mode
// `cellID -> execCallID` / `waitCallID -> cellID` links (and fails closed if
// wantCallID already had a terminal output before fromOffset).
//
// Pass 2 scans [fromOffset:] for complete JSONL lines:
//   - Intermediate "Script running with cell ID <cellID>" outputs are NEVER
//     terminal; they register/update cellToCall and wait for a subsequent
//     terminal `wait` function_call_output (or direct terminal output).
//   - `turn_aborted`, `task_complete`, and `thread_rolled_back` NEVER confirm
//     a receipt; they set Aborted=true.
//   - `item_completed` and `request_user_input_async` acknowledgements NEVER
//     confirm a receipt.
func CheckCodexCallOutcomeAfter(jsonlData []byte, wantCallID string, fromOffset int) LogCallOutcome {
	if wantCallID == "" || len(jsonlData) == 0 || fromOffset < 0 || fromOffset > len(jsonlData) {
		return LogCallOutcome{}
	}

	callName := make(map[string]string)
	cellToCall := make(map[string]string)
	waitToCell := make(map[string]string)

	// Pass 1: seed metadata and code-mode cell chain from pre-cursor lines.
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
					if cid != "" {
						cellToCall[cid] = p.CallID
					}
					continue
				}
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
					if _, running := codexExecRunningCellID(raw); running {
						continue
					}
					// Already terminally resolved before the submit cursor.
					return LogCallOutcome{}
				}
				if cid := waitToCell[p.CallID]; cid != "" {
					if execID := cellToCall[cid]; execID != "" {
						if nextCID, running := codexExecRunningCellID(raw); running {
							if nextCID != "" {
								cellToCall[nextCID] = execID
							}
						} else if execID == wantCallID {
							// Already terminally resolved via wait before the submit cursor.
							return LogCallOutcome{}
						}
					}
				}
			}
		}
	}

	if fromOffset == len(jsonlData) {
		return LogCallOutcome{}
	}

	// Pass 2: inspect post-cursor complete JSONL lines for a terminal result.
	aborted := false
	for _, rawLine := range bytes.Split(jsonlData[fromOffset:], []byte("\n")) {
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
				aborted = true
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
					if cid != "" {
						cellToCall[cid] = p.CallID
					}
					continue
				}
				if p.CallID == wantCallID {
					verdict, isErr := classifyCodexCallVerdict(callName[wantCallID], p.Output)
					return LogCallOutcome{
						Resolved: true,
						Verdict:  verdict,
						IsError:  isErr,
					}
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
						if cid != "" {
							cellToCall[cid] = p.CallID
						}
						continue
					}
					verdict, isErr := classifyCodexCallVerdict(callName[wantCallID], p.Output)
					return LogCallOutcome{
						Resolved: true,
						Verdict:  verdict,
						IsError:  isErr,
					}
				}
				if cid := waitToCell[p.CallID]; cid != "" {
					if execID := cellToCall[cid]; execID != "" {
						if nextCID, running := codexExecRunningCellID(raw); running {
							if nextCID != "" {
								cellToCall[nextCID] = execID
							}
							continue
						}
						if execID == wantCallID {
							verdict, isErr := classifyCodexCallVerdict(callName[wantCallID], p.Output)
							return LogCallOutcome{
								Resolved: true,
								Verdict:  verdict,
								IsError:  isErr,
							}
						}
					}
				}
			}
		}
	}
	return LogCallOutcome{Aborted: aborted}
}

func classifyCodexCallVerdict(toolName string, output json.RawMessage) (ReceiptVerdict, bool) {
	text, failed, _, ran := codexResultInfo(output)
	if !ran && isCodexRejectedResult(text) {
		return ReceiptVerdictDenied, true
	}
	if toolName == "request_user_input" {
		return ReceiptVerdictAnswered, failed
	}
	return ReceiptVerdictAllowed, failed
}
