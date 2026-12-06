package convo

import (
	"bytes"
	"encoding/json"
	"strings"
)

// InstanceStatus describes the result of resolving or verifying a Claude Code
// prompt's underlying tool_use instance ID against the session JSONL log.
type InstanceStatus string

const (
	InstanceOK            InstanceStatus = "ok"
	InstanceNotFound      InstanceStatus = "not_found"
	InstanceAmbiguous     InstanceStatus = "ambiguous"
	InstanceLogUnreadable InstanceStatus = "log_unreadable"
	InstanceAnswered      InstanceStatus = "answered"
	InstanceSuperseded    InstanceStatus = "superseded"
)

// ClaudeInstanceMatch is returned by FindPendingClaudeToolUse.
type ClaudeInstanceMatch struct {
	Status     InstanceStatus `json:"status"`
	ID         string         `json:"id,omitempty"`
	ToolName   string         `json:"tool_name,omitempty"`
	Candidates []string       `json:"candidates,omitempty"`
}

// ClaudeInstanceCheck is returned by VerifyClaudeToolUsePending.
type ClaudeInstanceCheck struct {
	Status     InstanceStatus `json:"status"`
	WantID     string         `json:"want_id,omitempty"`
	CurrentID  string         `json:"current_id,omitempty"`
	Candidates []string       `json:"candidates,omitempty"`
}

// OK reports whether the target tool_use instance is uniquely verified as still pending.
func (c ClaudeInstanceCheck) OK() bool {
	return c.Status == InstanceOK
}

type pendingToolUseItem struct {
	id   string
	name string
}

// parseClaudePendingToolUses scans Claude Code JSONL log bytes (full file or a
// tail slice; truncated first/malformed lines are safely skipped) reusing
// claudeRow and claudeBlock from claude.go. It returns all unanswered tool_use
// calls in log order together with the set of answered tool_use_ids.
func parseClaudePendingToolUses(jsonlData []byte) (pending []pendingToolUseItem, answered map[string]bool) {
	answered = make(map[string]bool)
	seenTool := make(map[string]int) // tool_use id -> index in allTools
	var allTools []pendingToolUseItem

	lines := bytes.Split(jsonlData, []byte("\n"))
	for _, rawLine := range lines {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var r claudeRow
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		if r.IsSidechain || r.Message == nil || len(r.Message.Content) == 0 {
			continue
		}
		// A person's own message starts a new turn: a prompt on screen now
		// belongs to a call made after it, so calls left without a result
		// before it (a crash, a killed process) can never be it and must not
		// make the current one ambiguous.
		if r.Type == "user" && !r.IsMeta && !r.IsCompactSummary && claudeHumanText(r.Message.Content) {
			allTools, seenTool = nil, make(map[string]int)
			continue
		}
		var blocks []claudeBlock
		if json.Unmarshal(r.Message.Content, &blocks) != nil {
			continue
		}
		switch r.Type {
		case "assistant":
			for _, b := range blocks {
				switch b.Type {
				case "tool_use", "server_tool_use":
					id := strings.TrimSpace(b.ID)
					if id == "" {
						continue
					}
					if idx, dup := seenTool[id]; dup {
						allTools[idx].name = b.Name
					} else {
						seenTool[id] = len(allTools)
						allTools = append(allTools, pendingToolUseItem{id: id, name: b.Name})
					}
				default:
					if strings.HasSuffix(b.Type, "_tool_result") && b.ToolUseID != "" {
						answered[b.ToolUseID] = true
					}
				}
			}
		case "user":
			for _, b := range blocks {
				if (b.Type == "tool_result" || strings.HasSuffix(b.Type, "_tool_result")) && b.ToolUseID != "" {
					answered[b.ToolUseID] = true
				}
			}
		}
	}

	for _, item := range allTools {
		if !answered[item.id] {
			pending = append(pending, item)
		}
	}
	return pending, answered
}

// ContainsToolResult performs a fast, allocation-light check for whether
// jsonlData already contains a tool_result referencing toolUseID (matching
// both compact `"tool_use_id":"<id>"` and spaced JSON formatting, as well as
// parsed JSONL rows).
func ContainsToolResult(jsonlData []byte, toolUseID string) bool {
	if toolUseID == "" || len(jsonlData) == 0 {
		return false
	}
	quoted, err := json.Marshal(toolUseID)
	if err != nil {
		return false
	}
	needleCompact := append([]byte(`"tool_use_id":`), quoted...)
	if bytes.Contains(jsonlData, needleCompact) {
		return true
	}
	needleSpaced := append([]byte(`"tool_use_id": `), quoted...)
	if bytes.Contains(jsonlData, needleSpaced) {
		return true
	}
	_, answered := parseClaudePendingToolUses(jsonlData)
	return answered[toolUseID]
}

// FindPendingClaudeToolUse locates the single pending (unanswered) tool_use
// call in a Claude Code JSONL log matching the parsed prompt kind and tool
// header.
//
// Fail-closed contract:
//   - 0 matching pending calls -> InstanceNotFound
//   - >1 matching pending calls -> InstanceAmbiguous (refuse rather than guess)
//   - exactly 1 matching pending call -> InstanceOK
func FindPendingClaudeToolUse(jsonlData []byte, kind PromptKind, screenToolName string) ClaudeInstanceMatch {
	pending, _ := parseClaudePendingToolUses(jsonlData)
	var matches []pendingToolUseItem
	for _, item := range pending {
		if claudeToolMatchesPrompt(item.name, kind, screenToolName) {
			matches = append(matches, item)
		}
	}
	switch len(matches) {
	case 0:
		return ClaudeInstanceMatch{Status: InstanceNotFound}
	case 1:
		return ClaudeInstanceMatch{
			Status:   InstanceOK,
			ID:       matches[0].id,
			ToolName: matches[0].name,
		}
	default:
		ids := make([]string, len(matches))
		for i, m := range matches {
			ids[i] = m.id
		}
		return ClaudeInstanceMatch{
			Status:     InstanceAmbiguous,
			Candidates: ids,
		}
	}
}

// VerifyClaudeToolUsePending confirms that wantID has no tool_result in
// jsonlData AND remains the sole (and therefore last) pending tool_use call
// matching (kind, screenToolName).
func VerifyClaudeToolUsePending(jsonlData []byte, wantID string, kind PromptKind, screenToolName string) ClaudeInstanceCheck {
	wantID = strings.TrimSpace(wantID)
	if wantID == "" {
		return ClaudeInstanceCheck{Status: InstanceNotFound}
	}
	if ContainsToolResult(jsonlData, wantID) {
		return ClaudeInstanceCheck{Status: InstanceAnswered, WantID: wantID}
	}
	m := FindPendingClaudeToolUse(jsonlData, kind, screenToolName)
	switch m.Status {
	case InstanceOK:
		if m.ID != wantID {
			return ClaudeInstanceCheck{
				Status:    InstanceSuperseded,
				WantID:    wantID,
				CurrentID: m.ID,
			}
		}
		return ClaudeInstanceCheck{
			Status:    InstanceOK,
			WantID:    wantID,
			CurrentID: m.ID,
		}
	case InstanceAmbiguous:
		return ClaudeInstanceCheck{
			Status:     InstanceAmbiguous,
			WantID:     wantID,
			Candidates: m.Candidates,
		}
	default:
		return ClaudeInstanceCheck{
			Status: InstanceNotFound,
			WantID: wantID,
		}
	}
}

func claudeToolMatchesPrompt(logToolName string, kind PromptKind, screenToolName string) bool {
	lt := strings.ToLower(strings.TrimSpace(logToolName))
	if lt == "" {
		return false
	}
	switch kind {
	case PromptKindClaudeAsk, PromptKindClaudeReview:
		return lt == "askuserquestion"
	case PromptKindClaudePermission:
		if lt == "askuserquestion" || lt == "exitplanmode" {
			return false
		}
		st := strings.ToLower(strings.TrimSpace(screenToolName))
		if st == "" {
			return true
		}
		switch {
		case strings.HasPrefix(st, "bash"), strings.HasPrefix(st, "shell command"), strings.HasPrefix(st, "run command"), st == "command":
			return lt == "bash"
		case strings.HasPrefix(st, "edit"), strings.HasPrefix(st, "update file"), strings.HasPrefix(st, "file edit"):
			return lt == "edit" || lt == "multiedit" || lt == "notebookedit"
		case strings.HasPrefix(st, "write"), strings.HasPrefix(st, "create file"), strings.HasPrefix(st, "overwrite file"):
			return lt == "write"
		case strings.HasPrefix(st, "read"):
			return lt == "read"
		case strings.HasPrefix(st, "webfetch"), strings.HasPrefix(st, "fetch"):
			return lt == "webfetch"
		case strings.HasPrefix(st, "websearch"):
			return lt == "websearch"
		case strings.HasPrefix(st, "notebookedit"):
			return lt == "notebookedit"
		default:
			// Exact tool name, MCP tool name suffix, or generic tool header.
			if st == lt || strings.Contains(st, lt) || strings.HasSuffix(lt, "__"+st) {
				return true
			}
			if strings.HasPrefix(st, "mcp") && strings.HasPrefix(lt, "mcp__") {
				return true
			}
			if st == "tool call" {
				return true
			}
			return false
		}
	default:
		return false
	}
}

// claudeHumanText reports whether a user row's content is a message the
// person typed (a plain string, or text blocks with no tool_result), as
// opposed to tool results Claude Code writes back on the user side.
func claudeHumanText(content json.RawMessage) bool {
	c := bytes.TrimSpace(content)
	if len(c) == 0 {
		return false
	}
	if c[0] == '"' {
		var s string
		return json.Unmarshal(c, &s) == nil && strings.TrimSpace(s) != ""
	}
	var blocks []claudeBlock
	if json.Unmarshal(c, &blocks) != nil {
		return false
	}
	text := false
	for _, b := range blocks {
		switch {
		case b.Type == "tool_result" || strings.HasSuffix(b.Type, "_tool_result"):
			return false
		case b.Type == "text":
			text = true
		}
	}
	return text
}
