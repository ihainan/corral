package convo

import (
	"bytes"
	"encoding/json"
	"strings"
)

// CodexPendingCall describes an unanswered tool/function call observed in a
// Codex rollout JSONL log (~/.codex/sessions/.../rollout-*.jsonl).
type CodexPendingCall struct {
	CallID string
	Name   string
	Cmd    string
}

// CodexInstanceMatch is returned by FindPendingCodexCall and
// VerifyCodexCallPending when matching a live Codex prompt against the
// rollout log.
type CodexInstanceMatch struct {
	Status     InstanceStatus `json:"status"`
	CallID     string         `json:"call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
	Cmd        string         `json:"cmd,omitempty"`
	Candidates []string       `json:"candidates,omitempty"`
}

// extractCodexCallCmd pulls the command string from a Codex function_call's
// JSON arguments for shell/exec calls (mirroring codexFn).
func extractCodexCallCmd(name, args string) string {
	switch name {
	case "exec_command", "shell_command", "shell", "local_shell", "container.exec":
	default:
		return ""
	}
	var a map[string]json.RawMessage
	if json.Unmarshal([]byte(args), &a) != nil {
		return ""
	}
	str := func(k string) string {
		var s string
		if json.Unmarshal(a[k], &s) == nil {
			return s
		}
		return ""
	}
	cmd := str("cmd")
	if cmd == "" {
		cmd = str("command")
	}
	if cmd == "" {
		var argv []string
		if json.Unmarshal(a["command"], &argv) == nil {
			cmd = shellLine(argv)
		}
	}
	return clean(cmd)
}

// parseCodexPendingCalls scans Codex rollout JSONL bytes (full file or tail
// slice; truncated/malformed lines are safely skipped) and returns all
// currently pending calls in the active turn along with the set of completed
// call IDs.
func parseCodexPendingCalls(jsonlData []byte) (pending []CodexPendingCall, completed map[string]bool) {
	completed = make(map[string]bool)
	seen := make(map[string]int)
	var allCalls []CodexPendingCall

	resetTurn := func() {
		allCalls = nil
		seen = make(map[string]int)
	}

	lines := bytes.Split(jsonlData, []byte("\n"))
	for _, rawLine := range lines {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var r codexRow
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		var p codexPayload
		if json.Unmarshal(r.Payload, &p) != nil {
			continue
		}
		switch r.Type {
		case "event_msg":
			switch p.Type {
			case "task_started", "task_complete", "turn_aborted", "thread_rolled_back", "user_message":
				resetTurn()
			case "item_completed":
				if p.Item == nil {
					continue
				}
				if p.Item.Type == "UserMessage" {
					resetTurn()
					continue
				}
				if id := clip(strings.TrimSpace(p.Item.ID), maxID); id != "" && p.Item.Status != "in_progress" {
					completed[id] = true
				}
			case "web_search_end", "view_image_tool_call", "mcp_tool_call_end":
				if id := clip(strings.TrimSpace(p.CallID), maxID); id != "" {
					completed[id] = true
				}
			}
		case "response_item":
			switch p.Type {
			case "function_call", "custom_tool_call":
				id := clip(strings.TrimSpace(p.CallID), maxID)
				if id == "" {
					continue
				}
				cmd := ""
				if p.Type == "function_call" {
					cmd = extractCodexCallCmd(p.Name, p.Arguments)
				}
				if idx, dup := seen[id]; dup {
					allCalls[idx].Name = p.Name
					if cmd != "" {
						allCalls[idx].Cmd = cmd
					}
				} else {
					seen[id] = len(allCalls)
					allCalls = append(allCalls, CodexPendingCall{
						CallID: id,
						Name:   p.Name,
						Cmd:    cmd,
					})
				}
			case "function_call_output", "custom_tool_call_output":
				if id := clip(strings.TrimSpace(p.CallID), maxID); id != "" {
					completed[id] = true
				}
			}
		}
	}

	for _, call := range allCalls {
		if !completed[call.CallID] {
			pending = append(pending, call)
		}
	}
	return pending, completed
}

// FindPendingCodexCall locates the single currently pending Codex tool call
// in jsonlData. Returns InstanceOK only when exactly one pending call exists,
// InstanceAmbiguous when multiple calls are simultaneously pending, and
// InstanceNotFound when none are pending.
func FindPendingCodexCall(jsonlData []byte) CodexInstanceMatch {
	pending, _ := parseCodexPendingCalls(jsonlData)
	switch len(pending) {
	case 0:
		return CodexInstanceMatch{Status: InstanceNotFound}
	case 1:
		return CodexInstanceMatch{
			Status: InstanceOK,
			CallID: pending[0].CallID,
			Name:   pending[0].Name,
			Cmd:    pending[0].Cmd,
		}
	default:
		cands := make([]string, len(pending))
		for i, c := range pending {
			cands[i] = c.CallID
		}
		return CodexInstanceMatch{
			Status:     InstanceAmbiguous,
			Candidates: cands,
		}
	}
}

// VerifyCodexCallPending verifies that wantCallID is still the unique pending
// call in the Codex rollout log. Returns:
//   - InstanceOK if wantCallID is the unique pending call;
//   - InstanceAnswered if wantCallID already completed/was denied;
//   - InstanceSuperseded if a different single call is now pending;
//   - InstanceAmbiguous if multiple calls are concurrently pending;
//   - InstanceNotFound otherwise (e.g. turn aborted/rolled back or call absent).
func VerifyCodexCallPending(jsonlData []byte, wantCallID string) CodexInstanceMatch {
	wantCallID = clip(strings.TrimSpace(wantCallID), maxID)
	if wantCallID == "" {
		return CodexInstanceMatch{Status: InstanceNotFound}
	}
	pending, completed := parseCodexPendingCalls(jsonlData)
	if completed[wantCallID] {
		return CodexInstanceMatch{Status: InstanceAnswered, CallID: wantCallID}
	}
	switch len(pending) {
	case 0:
		return CodexInstanceMatch{Status: InstanceNotFound}
	case 1:
		if pending[0].CallID == wantCallID {
			return CodexInstanceMatch{
				Status: InstanceOK,
				CallID: pending[0].CallID,
				Name:   pending[0].Name,
				Cmd:    pending[0].Cmd,
			}
		}
		return CodexInstanceMatch{
			Status: InstanceSuperseded,
			CallID: pending[0].CallID,
			Name:   pending[0].Name,
			Cmd:    pending[0].Cmd,
		}
	default:
		cands := make([]string, len(pending))
		for i, c := range pending {
			cands[i] = c.CallID
		}
		return CodexInstanceMatch{
			Status:     InstanceAmbiguous,
			Candidates: cands,
		}
	}
}
