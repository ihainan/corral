package convo

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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
	Status             InstanceStatus  `json:"status"`
	ID                 string          `json:"id,omitempty"`
	ToolName           string          `json:"tool_name,omitempty"`
	ToolInput          json.RawMessage `json:"tool_input,omitempty"`
	CWD                string          `json:"cwd,omitempty"`
	Version            string          `json:"version,omitempty"` // Claude Code version that made the call
	Candidates         []string        `json:"candidates,omitempty"`
	AllCandidatesMatch bool            `json:"all_candidates_match,omitempty"`
}

// ClaudeInstanceCheck is returned by VerifyClaudeToolUsePending.
type ClaudeInstanceCheck struct {
	Status     InstanceStatus  `json:"status"`
	WantID     string          `json:"want_id,omitempty"`
	CurrentID  string          `json:"current_id,omitempty"`
	ToolName   string          `json:"tool_name,omitempty"`
	ToolInput  json.RawMessage `json:"tool_input,omitempty"`
	CWD        string          `json:"cwd,omitempty"`
	Version    string          `json:"version,omitempty"` // Claude Code version that made the call
	Candidates []string        `json:"candidates,omitempty"`
}

// OK reports whether the target tool_use instance is uniquely verified as still pending.
func (c ClaudeInstanceCheck) OK() bool {
	return c.Status == InstanceOK
}

type pendingToolUseItem struct {
	id      string
	name    string
	input   json.RawMessage
	cwd     string
	version string // Claude Code version on the row that made the call
}

// parseClaudePendingToolUses scans Claude Code JSONL log bytes (full file or a
// tail slice; truncated first/malformed lines are safely skipped) reusing
// claudeRow and claudeBlock from claude.go. It returns all unanswered tool_use
// calls in log order together with the set of answered tool_use_ids.
func parseClaudePendingToolUses(jsonlData []byte) (pending []pendingToolUseItem, answered map[string]bool) {
	return parseClaudePendingToolUsesMode(jsonlData, false)
}

func parseClaudePendingToolUsesMode(jsonlData []byte, verbatim bool) (pending []pendingToolUseItem, answered map[string]bool) {
	pending, answered, _ = parseClaudePendingToolUsesWithMeta(jsonlData, verbatim, true)
	return pending, answered
}

func parseClaudePendingToolUsesWithMeta(jsonlData []byte, verbatim, fullFromStart bool) (pending []pendingToolUseItem, answered map[string]bool, turnComplete bool) {
	answered = make(map[string]bool)
	seenTool := make(map[string]int) // tool_use id -> index in allTools
	var allTools []pendingToolUseItem
	lastCwd := ""
	turnComplete = fullFromStart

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
		if r.IsSidechain {
			continue
		}
		if cw := strings.TrimSpace(r.Cwd); cw != "" {
			lastCwd = cw
		}
		if r.Message == nil || len(r.Message.Content) == 0 {
			continue
		}
		// A person's own message starts a new turn: a prompt on screen now
		// belongs to a call made after it, so calls left without a result
		// before it (a crash, a killed process) can never be it and must not
		// make the current one ambiguous.
		if r.Type == "user" && !r.IsMeta && !r.IsCompactSummary && claudeHumanText(r.Message.Content) {
			allTools, seenTool = nil, make(map[string]int)
			turnComplete = true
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
					id := b.ID
					if !verbatim {
						id = strings.TrimSpace(id)
					}
					if id == "" {
						continue
					}
					inp := append(json.RawMessage(nil), bytes.TrimSpace(b.Input)...)
					if idx, dup := seenTool[id]; dup {
						allTools[idx].name = b.Name
						if len(inp) > 0 {
							allTools[idx].input = inp
						}
						if lastCwd != "" {
							allTools[idx].cwd = lastCwd
						}
						if v := strings.TrimSpace(r.Version); v != "" {
							allTools[idx].version = v
						}
					} else {
						seenTool[id] = len(allTools)
						allTools = append(allTools, pendingToolUseItem{id: id, name: b.Name, input: inp, cwd: lastCwd, version: strings.TrimSpace(r.Version)})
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
	return pending, answered, turnComplete
}

// ContainsStrictToolResult parses each complete, newline-terminated JSONL line
// (ignoring empty, malformed, or incomplete trailing lines) and returns true
// ONLY when a non-sidechain type="user" message contains a content block with
// exact type=="tool_result" and verbatim tool_use_id==toolUseID (no TrimSpace,
// no truncation, no raw-byte substring scans). Unlike post-cursor confirmation
// (CheckClaudeToolResultAfter), this scans the full tail across earlier turns'
// system/turn_duration boundaries so an answered call from the current turn is
// still detected as already_answered even when a previous turn ended earlier in
// the same tail window.
func ContainsStrictToolResult(jsonlData []byte, toolUseID string) bool {
	if toolUseID == "" || len(jsonlData) == 0 {
		return false
	}
	lines := sliceCompletePostCursorLines(jsonlData, 0)
	for _, rawLine := range lines {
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
	return findPendingClaudeToolUseMode(jsonlData, kind, screenToolName, false)
}

// FindPendingClaudeToolUseVerbatim behaves like FindPendingClaudeToolUse while
// preserving tool_use IDs verbatim without TrimSpace.
func FindPendingClaudeToolUseVerbatim(jsonlData []byte, kind PromptKind, screenToolName string) ClaudeInstanceMatch {
	return findPendingClaudeToolUseMode(jsonlData, kind, screenToolName, true)
}

func findPendingClaudeToolUseMode(jsonlData []byte, kind PromptKind, screenToolName string, verbatim bool) ClaudeInstanceMatch {
	pending, _ := parseClaudePendingToolUsesMode(jsonlData, verbatim)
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
			Status:    InstanceOK,
			ID:        matches[0].id,
			ToolName:  matches[0].name,
			ToolInput: matches[0].input,
			CWD:       matches[0].cwd,
			Version:   matches[0].version,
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

// FindAnyPendingClaudeToolUse independently locates the pending (unanswered)
// tool_use call in jsonlData without filtering by the screen's parsed tool
// header, so tool-type mismatches between the log and a spoofed screen cannot
// hide as InstanceNotFound.
func FindAnyPendingClaudeToolUse(jsonlData []byte) ClaudeInstanceMatch {
	pending, _ := parseClaudePendingToolUses(jsonlData)
	switch len(pending) {
	case 0:
		return ClaudeInstanceMatch{Status: InstanceNotFound}
	case 1:
		return ClaudeInstanceMatch{
			Status:    InstanceOK,
			ID:        pending[0].id,
			ToolName:  pending[0].name,
			ToolInput: pending[0].input,
			CWD:       pending[0].cwd,
			Version:   pending[0].version,
		}
	default:
		ids := make([]string, len(pending))
		for i, p := range pending {
			ids[i] = p.id
		}
		return ClaudeInstanceMatch{
			Status:     InstanceAmbiguous,
			Candidates: ids,
		}
	}
}

// VerifyClaudePromptAgainstLog independently determines the pending tool_use
// call(s) in jsonlData first, then compares both tool type and tool input
// against sem. If a unique pending call exists in the log whose tool type or
// input does not match sem, it returns (InstanceOK with that log call,
// contentMismatch=true) so callers refuse with prompt_content_mismatch rather
// than falling through on InstanceNotFound.
func VerifyClaudePromptAgainstLog(jsonlData []byte, sem *PromptSemantic) (ClaudeInstanceMatch, bool) {
	return verifyClaudePromptAgainstLogMode(jsonlData, sem, false)
}

// VerifyClaudePromptAgainstLogVerbatim behaves like VerifyClaudePromptAgainstLog
// while preserving tool_use IDs verbatim without TrimSpace.
func VerifyClaudePromptAgainstLogVerbatim(jsonlData []byte, sem *PromptSemantic) (ClaudeInstanceMatch, bool) {
	return verifyClaudePromptAgainstLogMode(jsonlData, sem, true)
}

func verifyClaudePromptAgainstLogMode(jsonlData []byte, sem *PromptSemantic, verbatim bool) (ClaudeInstanceMatch, bool) {
	if sem == nil {
		return ClaudeInstanceMatch{Status: InstanceNotFound}, false
	}
	pending, _ := parseClaudePendingToolUsesMode(jsonlData, verbatim)
	switch len(pending) {
	case 0:
		return ClaudeInstanceMatch{Status: InstanceNotFound}, false
	case 1:
		item := pending[0]
		m := ClaudeInstanceMatch{
			Status:    InstanceOK,
			ID:        item.id,
			ToolName:  item.name,
			ToolInput: item.input,
			CWD:       item.cwd,
			Version:   item.version,
		}
		if !claudeToolMatchesPrompt(item.name, sem.Kind, sem.ToolName) {
			return m, true
		}
		if !ClaudeToolInputMatchesPromptVersion(item.name, item.input, item.cwd, item.version, sem) {
			return m, true
		}
		return m, false
	default:
		var matches []pendingToolUseItem
		for _, item := range pending {
			if claudeToolMatchesPrompt(item.name, sem.Kind, sem.ToolName) {
				matches = append(matches, item)
			}
		}
		switch len(matches) {
		case 0:
			ids := make([]string, len(pending))
			for i, p := range pending {
				ids[i] = p.id
			}
			return ClaudeInstanceMatch{Status: InstanceAmbiguous, Candidates: ids}, true
		case 1:
			item := matches[0]
			m := ClaudeInstanceMatch{
				Status:    InstanceOK,
				ID:        item.id,
				ToolName:  item.name,
				ToolInput: item.input,
				CWD:       item.cwd,
				Version:   item.version,
			}
			if !ClaudeToolInputMatchesPromptVersion(item.name, item.input, item.cwd, item.version, sem) {
				return m, true
			}
			return m, false
		default:
			ids := make([]string, len(matches))
			allMatch := true
			anyMatch := false
			for i, item := range matches {
				ids[i] = item.id
				if ClaudeToolInputMatchesPromptVersion(item.name, item.input, item.cwd, item.version, sem) {
					anyMatch = true
				} else {
					allMatch = false
				}
			}
			return ClaudeInstanceMatch{
				Status:             InstanceAmbiguous,
				Candidates:         ids,
				AllCandidatesMatch: allMatch,
			}, !anyMatch
		}
	}
}

// VerifyClaudeToolUsePending confirms that wantID has no tool_result in
// jsonlData AND remains the sole (and therefore last) pending tool_use call
// matching (kind, screenToolName).
func VerifyClaudeToolUsePending(jsonlData []byte, wantID string, kind PromptKind, screenToolName string) ClaudeInstanceCheck {
	return verifyClaudeToolUsePendingMode(jsonlData, wantID, kind, screenToolName, false)
}

// VerifyClaudeToolUsePendingVerbatim verifies wantID verbatim (without
// TrimSpace) and checks answered state using strict parsed tool_result rows.
func VerifyClaudeToolUsePendingVerbatim(jsonlData []byte, wantID string, kind PromptKind, screenToolName string) ClaudeInstanceCheck {
	return verifyClaudeToolUsePendingMode(jsonlData, wantID, kind, screenToolName, true)
}

func verifyClaudeToolUsePendingMode(jsonlData []byte, wantID string, kind PromptKind, screenToolName string, verbatim bool) ClaudeInstanceCheck {
	if !verbatim {
		wantID = strings.TrimSpace(wantID)
	}
	if wantID == "" {
		return ClaudeInstanceCheck{Status: InstanceNotFound}
	}
	if verbatim {
		if ContainsStrictToolResult(jsonlData, wantID) {
			return ClaudeInstanceCheck{Status: InstanceAnswered, WantID: wantID}
		}
	} else if ContainsToolResult(jsonlData, wantID) {
		return ClaudeInstanceCheck{Status: InstanceAnswered, WantID: wantID}
	}
	m := findPendingClaudeToolUseMode(jsonlData, kind, screenToolName, verbatim)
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
			ToolName:  m.ToolName,
			ToolInput: m.ToolInput,
			CWD:       m.CWD,
			Version:   m.Version,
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
		case strings.HasPrefix(st, "edit notebook"), strings.HasPrefix(st, "notebookedit"):
			return lt == "notebookedit"
		case strings.HasPrefix(st, "edit"), strings.HasPrefix(st, "update file"), strings.HasPrefix(st, "file edit"):
			return lt == "edit" || lt == "multiedit" || lt == "notebookedit"
		case strings.HasPrefix(st, "write"), strings.HasPrefix(st, "create file"), strings.HasPrefix(st, "overwrite file"):
			return lt == "write"
		case strings.HasPrefix(st, "read"):
			return lt == "read"
		case strings.HasPrefix(st, "webfetch"), strings.HasPrefix(st, "web fetch"), strings.HasPrefix(st, "fetch"):
			return lt == "webfetch"
		case strings.HasPrefix(st, "websearch"), strings.HasPrefix(st, "web search"):
			return lt == "websearch"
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

// ClaudeTurnToolUse describes one tool_use call in the current turn (after the
// last human message) of a Claude Code JSONL transcript.
type ClaudeTurnToolUse struct {
	ID       string
	Name     string
	Input    json.RawMessage
	Answered bool
}

// ClaudeAskAnswerRow records a user tool_result row that carried structured
// AskUserQuestion answers in toolUseResult.answers.
type ClaudeAskAnswerRow struct {
	ToolUseID string
	Questions map[string]bool
}

// ClaudeTurnState summarizes the current turn (after the last human message) of
// a Claude Code JSONL transcript for matching PermissionRequest hooks against
// terminal resolution.
type ClaudeTurnState struct {
	HumanCount     int
	LastHumanKey   string
	Tools          []ClaudeTurnToolUse
	AllAnsweredIDs map[string]bool
	AskAnswerRows  []ClaudeAskAnswerRow
	TurnEnded      bool
}

// claudePermRow decodes only the fields ParseClaudeCurrentTurn inspects so
// schema drift in unrelated Claude Code JSONL fields can never drop a row.
type claudePermRow struct {
	Type             string          `json:"type"`
	UUID             string          `json:"uuid"`
	Subtype          string          `json:"subtype"`
	IsMeta           bool            `json:"isMeta"`
	IsSidechain      bool            `json:"isSidechain"`
	IsCompactSummary bool            `json:"isCompactSummary"`
	ToolUseResult    json.RawMessage `json:"toolUseResult"`
	Message          *struct {
		Content    json.RawMessage `json:"content"`
		StopReason string          `json:"stop_reason"`
	} `json:"message"`
}

func isClaudeInterruptText(content json.RawMessage) bool {
	txt := strings.TrimSpace(extractClaudeText(content))
	return strings.HasPrefix(txt, "[Request interrupted by user") && strings.HasSuffix(txt, "]") && len(txt) < 80
}

func parseAskAnswerKeys(toolUseResult json.RawMessage) map[string]bool {
	b := bytes.TrimSpace(toolUseResult)
	if len(b) == 0 || b[0] != '{' {
		return nil
	}
	var obj struct {
		Answers map[string]json.RawMessage `json:"answers"`
	}
	if json.Unmarshal(b, &obj) != nil || len(obj.Answers) == 0 {
		return nil
	}
	keys := make(map[string]bool, len(obj.Answers))
	for k := range obj.Answers {
		if q := strings.TrimSpace(k); q != "" {
			keys[q] = true
		}
	}
	if len(keys) == 0 {
		return nil
	}
	return keys
}

// ParseClaudeCurrentTurn scans Claude Code JSONL log bytes (full file or tail
// slice) and returns the tool_use calls in the current turn (after the last
// human message), whether each has a tool_result, and whether the turn has
// already ended (via turn_duration, user interruption, or assistant end_turn).
func ParseClaudeCurrentTurn(jsonlData []byte) ClaudeTurnState {
	answered := make(map[string]bool)
	seenTool := make(map[string]int)
	var allTools []ClaudeTurnToolUse
	var askAnswerRows []ClaudeAskAnswerRow
	humanCount := 0
	lastHumanKey := ""
	turnEnded := false

	lines := bytes.Split(jsonlData, []byte("\n"))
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
			turnEnded = true
			continue
		}
		if r.Message == nil || len(r.Message.Content) == 0 {
			continue
		}
		if r.Type == "user" && r.IsMeta {
			if isClaudeInterruptText(r.Message.Content) {
				turnEnded = true
			}
			continue
		}
		if r.Type == "user" && !r.IsMeta && !r.IsCompactSummary && claudeHumanText(r.Message.Content) {
			if isClaudeInterruptText(r.Message.Content) {
				turnEnded = true
				continue
			}
			humanCount++
			if u := strings.TrimSpace(r.UUID); u != "" {
				lastHumanKey = u
			} else {
				txt := strings.TrimSpace(extractClaudeText(r.Message.Content))
				if len(txt) > 128 {
					txt = txt[:128]
				}
				lastHumanKey = txt
			}
			allTools, seenTool = nil, make(map[string]int)
			askAnswerRows = nil
			turnEnded = false
			continue
		}
		var blocks []claudeBlock
		blocksOK := json.Unmarshal(r.Message.Content, &blocks) == nil
		switch r.Type {
		case "assistant":
			if !blocksOK {
				continue
			}
			sawToolUse := false
			for _, b := range blocks {
				switch b.Type {
				case "tool_use", "server_tool_use":
					id := strings.TrimSpace(b.ID)
					if id == "" {
						continue
					}
					sawToolUse = true
					turnEnded = false
					inp := append(json.RawMessage(nil), bytes.TrimSpace(b.Input)...)
					if idx, dup := seenTool[id]; dup {
						allTools[idx].Name = b.Name
						if len(inp) > 0 {
							allTools[idx].Input = inp
						}
					} else {
						seenTool[id] = len(allTools)
						allTools = append(allTools, ClaudeTurnToolUse{ID: id, Name: b.Name, Input: inp})
					}
				default:
					if strings.HasSuffix(b.Type, "_tool_result") && b.ToolUseID != "" {
						answered[b.ToolUseID] = true
					}
				}
			}
			if !sawToolUse && (r.Message.StopReason == "end_turn" || r.Message.StopReason == "stop_sequence") {
				turnEnded = true
			}
		case "user":
			ansKeys := parseAskAnswerKeys(r.ToolUseResult)
			recordedAns := false
			if blocksOK {
				for _, b := range blocks {
					if (b.Type == "tool_result" || strings.HasSuffix(b.Type, "_tool_result")) && b.ToolUseID != "" {
						answered[b.ToolUseID] = true
						if len(ansKeys) > 0 {
							askAnswerRows = append(askAnswerRows, ClaudeAskAnswerRow{
								ToolUseID: b.ToolUseID,
								Questions: ansKeys,
							})
							recordedAns = true
						}
					}
				}
			}
			if len(ansKeys) > 0 && !recordedAns {
				askAnswerRows = append(askAnswerRows, ClaudeAskAnswerRow{
					Questions: ansKeys,
				})
			}
		}
	}

	for i := range allTools {
		allTools[i].Answered = answered[allTools[i].ID]
	}
	return ClaudeTurnState{
		HumanCount:     humanCount,
		LastHumanKey:   lastHumanKey,
		Tools:          allTools,
		AllAnsweredIDs: answered,
		AskAnswerRows:  askAnswerRows,
		TurnEnded:      turnEnded,
	}
}

// CanonicalJSONEqual reports whether two JSON fragments represent the same JSON
// value (independent of key ordering and whitespace). Empty/blank inputs are
// normalized to "{}".
func CanonicalJSONEqual(a, b json.RawMessage) bool {
	ca, okA := canonicalizeJSON(a)
	cb, okB := canonicalizeJSON(b)
	if !okA || !okB {
		return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
	}
	return bytes.Equal(ca, cb)
}

func canonicalizeJSON(raw json.RawMessage) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	return out, true
}

type askToolQuestion struct {
	Header      string
	Question    string
	MultiSelect bool
	// Options are the question's choices, in order; nil when the tool_use gave
	// none.
	Options []askToolOption
}

type askToolOption struct {
	Label       string
	Description string
}

func extractAskToolQuestions(raw json.RawMessage) []askToolQuestion {
	var in struct {
		Questions []struct {
			Header      string `json:"header"`
			Question    string `json:"question"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(bytes.TrimSpace(raw), &in) != nil || len(in.Questions) == 0 {
		return nil
	}
	out := make([]askToolQuestion, 0, len(in.Questions))
	for _, q := range in.Questions {
		qt := strings.TrimSpace(q.Question)
		if qt == "" {
			return nil
		}
		var labels []askToolOption
		for _, o := range q.Options {
			labels = append(labels, askToolOption{Label: o.Label, Description: o.Description})
		}
		out = append(out, askToolQuestion{Header: strings.TrimSpace(q.Header), Question: qt, MultiSelect: q.MultiSelect, Options: labels})
	}
	return out
}

func extractAskQuestionTexts(raw json.RawMessage) []string {
	qs := extractAskToolQuestions(raw)
	if len(qs) == 0 {
		return nil
	}
	out := make([]string, 0, len(qs))
	for _, q := range qs {
		out = append(out, q.Question)
	}
	return out
}

func extractJSONStringField(raw json.RawMessage, field string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(raw), &m) != nil {
		return ""
	}
	val, ok := m[field]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(val, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// toolInputsMatchSemantically matches tool_use input against hook tool_input
// when Claude Code adds/strips optional or defaulted fields between the raw
// model call in the transcript and the Zod-normalized hook payload.
func toolInputsMatchSemantically(toolName string, a, b json.RawMessage) bool {
	switch toolName {
	case "AskUserQuestion":
		qa := extractAskQuestionTexts(a)
		qb := extractAskQuestionTexts(b)
		if len(qa) == 0 || len(qa) != len(qb) {
			return false
		}
		for i := range qa {
			if qa[i] != qb[i] {
				return false
			}
		}
		return true
	case "Bash":
		ca := extractJSONStringField(a, "command")
		cb := extractJSONStringField(b, "command")
		return ca != "" && ca == cb
	case "Edit", "MultiEdit", "Write", "Read":
		pa := extractJSONStringField(a, "file_path")
		pb := extractJSONStringField(b, "file_path")
		return pa != "" && pa == pb
	case "NotebookEdit":
		pa := extractJSONStringField(a, "notebook_path")
		pb := extractJSONStringField(b, "notebook_path")
		return pa != "" && pa == pb
	case "ExitPlanMode":
		pa := extractJSONStringField(a, "planFilePath")
		pb := extractJSONStringField(b, "planFilePath")
		if pa != "" && pb != "" {
			return pa == pb
		}
		plA := extractJSONStringField(a, "plan")
		plB := extractJSONStringField(b, "plan")
		if plA != "" && plB != "" {
			return plA == plB || strings.HasPrefix(plA, plB) || strings.HasPrefix(plB, plA)
		}
		// Claude Code injects plan/planFilePath into hooks after the model emits
		// an empty {} ExitPlanMode tool_use in the transcript.
		return true
	default:
		return false
	}
}

func askToolUseResultMatches(toolInput json.RawMessage, answerKeys map[string]bool) bool {
	if len(answerKeys) == 0 {
		return false
	}
	qs := extractAskQuestionTexts(toolInput)
	if len(qs) == 0 {
		return false
	}
	qset := make(map[string]bool, len(qs))
	for _, q := range qs {
		qset[q] = true
	}
	if len(qset) != len(answerKeys) {
		return false
	}
	for q := range qset {
		if !answerKeys[q] {
			return false
		}
	}
	return true
}

// ClaudePermissionTracker tracks a pending PermissionRequest hook against the
// Claude Code JSONL transcript to detect when the matching tool_use has been
// answered in the terminal or the turn has ended.
type ClaudePermissionTracker struct {
	ToolName             string
	ToolInput            json.RawMessage
	ToolUseID            string
	Initialized          bool
	BaselineValid        bool
	BaselineHumanCnt     int
	BaselineLastHumanKey string
	BaselineTurnEnded    bool
	PreAnsweredIDs       map[string]bool
	PreAskAnswerCount    int
	MatchedID            string
}

// Init captures the transcript baseline right when the hook registers so
// earlier answered calls with the same tool_name and tool_input in the same
// turn never falsely resolve the new hook.
func (t *ClaudePermissionTracker) Init(jsonlData []byte) {
	t.InitExcluding(jsonlData, nil)
}

// InitExcluding behaves like Init while avoiding pinning any tool_use_id
// already claimed by another concurrently pending PermissionRequest hook.
func (t *ClaudePermissionTracker) InitExcluding(jsonlData []byte, claimedIDs map[string]bool) {
	t.Initialized = true
	t.PreAnsweredIDs = make(map[string]bool)
	if id := strings.TrimSpace(t.ToolUseID); id != "" {
		t.MatchedID = id
	}
	if len(bytes.TrimSpace(jsonlData)) == 0 {
		return
	}
	st := ParseClaudeCurrentTurn(jsonlData)
	t.BaselineValid = true
	t.BaselineHumanCnt = st.HumanCount
	t.BaselineLastHumanKey = st.LastHumanKey
	t.BaselineTurnEnded = st.TurnEnded
	t.PreAskAnswerCount = len(st.AskAnswerRows)
	for id := range st.AllAnsweredIDs {
		t.PreAnsweredIDs[id] = true
	}
	for _, item := range st.Tools {
		if item.Answered {
			t.PreAnsweredIDs[item.ID] = true
		}
	}
	if t.MatchedID != "" {
		return
	}
	// Pass 1: exact canonical JSON input match (oldest unanswered, unclaimed call first).
	for i := 0; i < len(st.Tools); i++ {
		item := st.Tools[i]
		if item.Answered || claimedIDs[item.ID] {
			continue
		}
		if item.Name == t.ToolName && CanonicalJSONEqual(item.Input, t.ToolInput) {
			t.MatchedID = item.ID
			return
		}
	}
	// Pass 2: semantic input match (immune to defaulted/omitted fields).
	// Only bind when exactly one unanswered, unclaimed call in the turn matches.
	var semID string
	semCount := 0
	for _, item := range st.Tools {
		if item.Answered || claimedIDs[item.ID] {
			continue
		}
		if item.Name == t.ToolName && toolInputsMatchSemantically(t.ToolName, item.Input, t.ToolInput) {
			semID = item.ID
			semCount++
		}
	}
	if semCount == 1 {
		t.MatchedID = semID
	}
}

// CheckResolved inspects the latest transcript bytes and reports whether the
// tracked tool call has been answered in the terminal or its turn has ended.
func (t *ClaudePermissionTracker) CheckResolved(jsonlData []byte) bool {
	return t.CheckResolvedExcluding(jsonlData, nil)
}

// CheckResolvedExcluding behaves like CheckResolved while skipping tool_use_ids
// already claimed by other concurrently pending PermissionRequest hooks.
func (t *ClaudePermissionTracker) CheckResolvedExcluding(jsonlData []byte, claimedIDs map[string]bool) bool {
	if !t.Initialized {
		t.InitExcluding(jsonlData, claimedIDs)
		return false
	}
	if len(bytes.TrimSpace(jsonlData)) == 0 {
		return false
	}
	if t.MatchedID != "" && ContainsToolResult(jsonlData, t.MatchedID) {
		return true
	}
	st := ParseClaudeCurrentTurn(jsonlData)
	if t.MatchedID != "" {
		if st.AllAnsweredIDs[t.MatchedID] {
			return true
		}
		for _, item := range st.Tools {
			if item.ID == t.MatchedID {
				if !t.BaselineValid {
					t.BaselineValid = true
					t.BaselineHumanCnt = st.HumanCount
					t.BaselineLastHumanKey = st.LastHumanKey
					t.BaselineTurnEnded = st.TurnEnded
				}
				if item.Answered || st.TurnEnded {
					return true
				}
				return false
			}
		}
		// Matched tool_use is absent from st.Tools: treat a row scrolled out of
		// the tail window (or not yet flushed) as "unknown", not "answered",
		// unless the transcript clearly shows a newer human turn or turn end.
		if !t.BaselineValid {
			t.BaselineValid = true
			t.BaselineHumanCnt = st.HumanCount
			t.BaselineLastHumanKey = st.LastHumanKey
			t.BaselineTurnEnded = st.TurnEnded
			t.PreAskAnswerCount = len(st.AskAnswerRows)
			for id := range st.AllAnsweredIDs {
				t.PreAnsweredIDs[id] = true
			}
			for _, item := range st.Tools {
				if item.Answered {
					t.PreAnsweredIDs[item.ID] = true
				}
			}
			return false
		}
		if t.BaselineLastHumanKey != "" && st.LastHumanKey != "" && st.LastHumanKey != t.BaselineLastHumanKey {
			return true
		}
		if t.BaselineHumanCnt > 0 && st.HumanCount > t.BaselineHumanCnt {
			return true
		}
		if st.TurnEnded && !t.BaselineTurnEnded {
			return true
		}
		return false
	}

	// Pass 1: exact canonical JSON input match (oldest non-pre-answered, unclaimed call first).
	for i := 0; i < len(st.Tools); i++ {
		item := st.Tools[i]
		if t.PreAnsweredIDs[item.ID] || claimedIDs[item.ID] {
			continue
		}
		if item.Name != t.ToolName || !CanonicalJSONEqual(item.Input, t.ToolInput) {
			continue
		}
		t.MatchedID = item.ID
		if item.Answered {
			return true
		}
		t.BaselineValid = true
		t.BaselineHumanCnt = st.HumanCount
		t.BaselineLastHumanKey = st.LastHumanKey
		t.BaselineTurnEnded = st.TurnEnded
		return st.TurnEnded
	}

	// Pass 2: semantic input match (e.g. AskUserQuestion question texts, Bash command).
	// Only bind/resolve when exactly one unclaimed, non-pre-answered call in the turn matches.
	var semCands []ClaudeTurnToolUse
	for _, item := range st.Tools {
		if t.PreAnsweredIDs[item.ID] || claimedIDs[item.ID] {
			continue
		}
		if item.Name == t.ToolName && toolInputsMatchSemantically(t.ToolName, item.Input, t.ToolInput) {
			semCands = append(semCands, item)
		}
	}
	if len(semCands) == 1 {
		item := semCands[0]
		t.MatchedID = item.ID
		if item.Answered {
			return true
		}
		t.BaselineValid = true
		t.BaselineHumanCnt = st.HumanCount
		t.BaselineLastHumanKey = st.LastHumanKey
		t.BaselineTurnEnded = st.TurnEnded
		return st.TurnEnded
	}

	// Direct AskUserQuestion toolUseResult.answers check (covers cases where the
	// assistant tool_use row was omitted or rolled off the tail window).
	if t.ToolName == "AskUserQuestion" {
		inTurnTools := make(map[string]bool, len(st.Tools))
		for _, item := range st.Tools {
			inTurnTools[item.ID] = true
		}
		for i, row := range st.AskAnswerRows {
			if row.ToolUseID != "" {
				if inTurnTools[row.ToolUseID] || t.PreAnsweredIDs[row.ToolUseID] || claimedIDs[row.ToolUseID] {
					continue
				}
			} else if i < t.PreAskAnswerCount {
				continue
			}
			if askToolUseResultMatches(t.ToolInput, row.Questions) {
				if row.ToolUseID != "" {
					t.MatchedID = row.ToolUseID
				}
				return true
			}
		}
	}

	// If Init saw an empty/unreadable transcript, establish baseline now after
	// checking for matching calls above.
	if !t.BaselineValid {
		t.BaselineValid = true
		t.BaselineHumanCnt = st.HumanCount
		t.BaselineLastHumanKey = st.LastHumanKey
		t.BaselineTurnEnded = st.TurnEnded
		t.PreAskAnswerCount = len(st.AskAnswerRows)
		for id := range st.AllAnsweredIDs {
			t.PreAnsweredIDs[id] = true
		}
		for _, item := range st.Tools {
			if item.Answered {
				t.PreAnsweredIDs[item.ID] = true
			}
		}
		return false
	}

	if t.BaselineLastHumanKey != "" && st.LastHumanKey != "" && st.LastHumanKey != t.BaselineLastHumanKey {
		return true
	}
	if t.BaselineHumanCnt > 0 && st.HumanCount > t.BaselineHumanCnt {
		return true
	}
	if st.TurnEnded && !t.BaselineTurnEnded {
		return true
	}
	return false
}

const (
	// ReleasedSubagentInstancePrefix namespaces synthetic prompt instance IDs
	// backed by a released subagent PermissionRequest hook so they never collide
	// with main-session Claude tool_use IDs ("toolu_...").
	ReleasedSubagentInstancePrefix = "subperm:"

	// DefaultReleasedSubagentTTL is the maximum time a released subagent hook
	// record stays eligible for screen-card reply verification.
	DefaultReleasedSubagentTTL = 15 * time.Minute

	// DefaultReleasedSubagentMaxPerAgent caps retained released subagent
	// records per agent launch/session.
	DefaultReleasedSubagentMaxPerAgent = 32
)

// FormatReleasedSubagentInstanceID builds the synthetic prompt instance ID for
// a released subagent permission request.
func FormatReleasedSubagentInstanceID(reqID string) string {
	reqID = strings.TrimSpace(reqID)
	if reqID == "" {
		return ""
	}
	return ReleasedSubagentInstancePrefix + reqID
}

// ParseReleasedSubagentInstanceID extracts the underlying PermissionRequest ID
// from a synthetic released-subagent instance ID.
func ParseReleasedSubagentInstanceID(instanceID string) (string, bool) {
	if !strings.HasPrefix(instanceID, ReleasedSubagentInstancePrefix) {
		return "", false
	}
	id := strings.TrimSpace(strings.TrimPrefix(instanceID, ReleasedSubagentInstancePrefix))
	if id == "" {
		return "", false
	}
	return id, true
}

// ReleasedSubagentPrompt holds the minimal identifying fields of a held
// subagent PermissionRequest hook released to Claude Code's terminal dialog
// (via timeout or explicit "Move to terminal").
type ReleasedSubagentPrompt struct {
	ID           string
	ToolName     string
	Command      string            // Bash: tool_input.command
	Description  string            // Bash: optional tool_input.description (for unruled screen disambiguation)
	FilePath     string            // Edit/MultiEdit/Write/Read: file_path; NotebookEdit: notebook_path
	CWD          string            // optional working directory for relative screen path matching
	Questions    []string          // AskUserQuestion: question texts
	AskQuestions []askToolQuestion // AskUserQuestion: headers and question texts
	URL          string            // WebFetch: url
	Query        string            // WebSearch: query
	AgentID      string
	AgentType    string
	ReleasedAt   time.Time
}

// ExtractReleasedSubagentPrompt extracts the identifying fields used by the 2a
// permission matcher from a released subagent PermissionRequest. Returns false
// when required attribution (agent_id, agent_type) or identifying input fields
// are absent so matching remains fail-closed.
func ExtractReleasedSubagentPrompt(id, toolName string, toolInput json.RawMessage, cwd, agentID, agentType string, releasedAt time.Time) (ReleasedSubagentPrompt, bool) {
	id = strings.TrimSpace(id)
	toolName = strings.TrimSpace(toolName)
	agentID = strings.TrimSpace(agentID)
	agentType = strings.TrimSpace(agentType)
	cwd = strings.TrimSpace(cwd)
	if id == "" || toolName == "" || agentID == "" || agentType == "" {
		return ReleasedSubagentPrompt{}, false
	}
	rec := ReleasedSubagentPrompt{
		ID:         id,
		ToolName:   toolName,
		CWD:        cwd,
		AgentID:    agentID,
		AgentType:  agentType,
		ReleasedAt: releasedAt,
	}
	switch toolName {
	case "Bash":
		rec.Command = extractJSONStringField(toolInput, "command")
		if rec.Command == "" {
			return ReleasedSubagentPrompt{}, false
		}
		rec.Description = extractJSONStringField(toolInput, "description")
	case "Edit", "MultiEdit", "Write", "Read":
		rec.FilePath = extractJSONStringField(toolInput, "file_path")
		if rec.FilePath == "" {
			return ReleasedSubagentPrompt{}, false
		}
	case "NotebookEdit":
		rec.FilePath = extractJSONStringField(toolInput, "notebook_path")
		if rec.FilePath == "" {
			rec.FilePath = extractJSONStringField(toolInput, "file_path")
		}
		if rec.FilePath == "" {
			return ReleasedSubagentPrompt{}, false
		}
	case "AskUserQuestion":
		rec.AskQuestions = extractAskToolQuestions(toolInput)
		if len(rec.AskQuestions) == 0 {
			return ReleasedSubagentPrompt{}, false
		}
		rec.Questions = make([]string, len(rec.AskQuestions))
		for i, q := range rec.AskQuestions {
			rec.Questions[i] = q.Question
		}
	case "WebFetch":
		rec.URL = extractJSONStringField(toolInput, "url")
		if rec.URL == "" {
			return ReleasedSubagentPrompt{}, false
		}
	case "WebSearch":
		rec.Query = extractJSONStringField(toolInput, "query")
		if rec.Query == "" {
			return ReleasedSubagentPrompt{}, false
		}
	default:
		return ReleasedSubagentPrompt{}, false
	}
	return rec, true
}

// MatchesPromptSemantic reports whether sem (parsed from the live terminal
// screen) exactly matches this released subagent request: same agent type
// ("· from the <type> agent"), same tool header, and same identifying input.
func (r ReleasedSubagentPrompt) MatchesPromptSemantic(sem *PromptSemantic) bool {
	if sem == nil {
		return false
	}
	if r.AgentType == "" || sem.AgentType == "" || !strings.EqualFold(strings.TrimSpace(r.AgentType), strings.TrimSpace(sem.AgentType)) {
		return false
	}
	if sem.Kind == PromptKindClaudePermission && strings.TrimSpace(sem.ToolName) == "" {
		return false
	}
	if !claudeToolMatchesPrompt(r.ToolName, sem.Kind, sem.ToolName) {
		return false
	}
	switch r.ToolName {
	case "Bash":
		return bashPromptMatchesCommand(r.Command, r.Description, sem)
	case "Edit", "MultiEdit", "Write", "Read", "NotebookEdit":
		return filePromptMatchesPath(r.FilePath, r.CWD, sem)
	case "AskUserQuestion":
		if len(r.AskQuestions) > 0 {
			return askPromptMatchesToolQuestions(r.AskQuestions, sem)
		}
		return askPromptMatchesQuestions(r.Questions, sem)
	case "WebFetch":
		return singleValuePromptMatches(r.URL, "url:", sem)
	case "WebSearch":
		return singleValuePromptMatches(r.Query, "query:", sem)
	default:
		return false
	}
}

// MatchReleasedSubagentPrompts matches sem against a slice of active,
// unexpired, unconsumed released subagent records for one agent.
//
// Fail-closed contract:
//   - 0 matches -> InstanceNotFound
//   - >1 matches -> InstanceAmbiguous (refuse rather than guess)
//   - exactly 1 match -> InstanceOK with synthetic ID "subperm:<reqID>"
func MatchReleasedSubagentPrompts(records []ReleasedSubagentPrompt, sem *PromptSemantic) ClaudeInstanceMatch {
	if sem == nil || strings.TrimSpace(sem.AgentType) == "" {
		return ClaudeInstanceMatch{Status: InstanceNotFound}
	}
	var matches []ReleasedSubagentPrompt
	for _, rec := range records {
		if rec.MatchesPromptSemantic(sem) {
			matches = append(matches, rec)
		}
	}
	switch len(matches) {
	case 0:
		return ClaudeInstanceMatch{Status: InstanceNotFound}
	case 1:
		return ClaudeInstanceMatch{
			Status:   InstanceOK,
			ID:       FormatReleasedSubagentInstanceID(matches[0].ID),
			ToolName: matches[0].ToolName,
		}
	default:
		ids := make([]string, len(matches))
		for i, m := range matches {
			ids[i] = FormatReleasedSubagentInstanceID(m.ID)
		}
		return ClaudeInstanceMatch{
			Status:     InstanceAmbiguous,
			Candidates: ids,
		}
	}
}

func rawCommandLines(s string) []string {
	rawLines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	start := 0
	for start < len(rawLines) && strings.TrimSpace(rawLines[start]) == "" {
		start++
	}
	end := len(rawLines)
	for end > start && strings.TrimSpace(rawLines[end-1]) == "" {
		end--
	}
	if start >= end {
		return nil
	}
	out := make([]string, 0, end-start)
	for _, l := range rawLines[start:end] {
		out = append(out, strings.TrimRight(l, " \t"))
	}
	return out
}

func dedentRawLines(lines []string) []string {
	if len(lines) == 0 {
		return nil
	}
	minIndent := -1
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		indent := 0
		for indent < len(l) && l[indent] == ' ' {
			indent++
		}
		if minIndent < 0 || indent < minIndent {
			minIndent = indent
		}
	}
	if minIndent <= 0 {
		return lines
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		if len(l) >= minIndent {
			out[i] = l[minIndent:]
		} else {
			out[i] = l
		}
	}
	return out
}

// commandLinesEqualExact compares terminal-unwrapped raw command lines against
// the authoritative tool_use command byte-for-byte without collapsing internal
// whitespace (e.g. spaces inside quotes) or conflating real newlines with
// terminal soft-wraps.
func commandLinesEqualExact(bodyLines, wantLines []string) bool {
	if len(bodyLines) == 0 || len(wantLines) == 0 {
		return false
	}
	if strings.Join(bodyLines, "\n") == strings.Join(wantLines, "\n") {
		return true
	}
	// If the authoritative command itself had uniform leading spaces across all
	// lines, compare after stripping that common indentation (relative indent,
	// internal spaces, and newlines remain byte-exact).
	wantDedent := dedentRawLines(wantLines)
	return strings.Join(bodyLines, "\n") == strings.Join(wantDedent, "\n")
}

// matchClippedTailLines reports whether bodyLines matches a suffix of want
// where every visible screen line appears verbatim (preserving internal spaces)
// and adjacent screen lines are separated in want only by:
//   - empty string (mid-word terminal wrap),
//   - one or more ASCII spaces (wrap at spaces eaten by the terminal), or
//   - a single newline '\n' (real line break in the command).
//
// The first visible line may start mid-line in want (top lines clipped off).
//
// Known limitation: two commands that differ solely in their clipped prefix
// will both match here. Upper-layer VerifyClaudePromptAgainstLog handles
// multiple pending tool_use calls by returning InstanceAmbiguous without
// comparing content, so this tail check only runs against a unique pending call.
func matchClippedTailLines(bodyLines []string, want string) bool {
	if len(bodyLines) == 0 {
		return false
	}
	type state struct {
		idx int
		pos int
	}
	seen := make(map[state]bool)
	var match func(idx, pos int) bool
	match = func(idx, pos int) bool {
		line := bodyLines[idx]
		if pos < len(line) || !strings.HasSuffix(want[:pos], line) {
			return false
		}
		start := pos - len(line)
		if idx == 0 {
			return true
		}
		st := state{idx: idx, pos: pos}
		if seen[st] {
			return false
		}
		seen[st] = true

		// Separator 1: no characters (terminal wrapped mid-word).
		if line != "" && bodyLines[idx-1] != "" && match(idx-1, start) {
			return true
		}
		// Separator 2: a single newline (real command line break).
		if start > 0 && want[start-1] == '\n' && match(idx-1, start-1) {
			return true
		}
		// Separator 3: one or more ASCII spaces (wrapped at space(s) eaten by terminal).
		if line != "" && bodyLines[idx-1] != "" && start > 0 && want[start-1] == ' ' {
			for sp := start - 1; sp >= 0 && want[sp] == ' '; sp-- {
				if match(idx-1, sp) {
					return true
				}
			}
		}
		return false
	}
	return match(len(bodyLines)-1, len(want))
}

func commandLinesMatchClippedTail(bodyLines, wantLines []string) bool {
	if len(bodyLines) == 0 || len(wantLines) == 0 {
		return false
	}
	nonWS := 0
	for _, l := range bodyLines {
		for _, r := range l {
			if r != ' ' && r != '\t' {
				nonWS++
			}
		}
	}
	if nonWS < 4 {
		return false
	}
	// Exact trailing-line suffix match for multi-line commands clipped at a line boundary.
	if len(bodyLines) < len(wantLines) {
		tail := wantLines[len(wantLines)-len(bodyLines):]
		if commandLinesEqualExact(bodyLines, tail) {
			return true
		}
	}
	// Terminal soft-wrap tail match when a long command's top wrapped rows scrolled off.
	// Only line-to-line wrap boundaries are relaxed; internal whitespace within each
	// visible screen line must match the logged command verbatim.
	if nonWS >= 12 {
		if matchClippedTailLines(bodyLines, strings.Join(wantLines, "\n")) {
			return true
		}
		if wantDedent := dedentRawLines(wantLines); matchClippedTailLines(bodyLines, strings.Join(wantDedent, "\n")) {
			return true
		}
	}
	return false
}

func bashPromptMatchesCommand(wantCmd, wantDesc string, sem *PromptSemantic) bool {
	wantLines := rawCommandLines(wantCmd)
	if len(wantLines) == 0 {
		return false
	}
	bodySrc := sem.RawSubjectBody
	if bodySrc == "" {
		bodySrc = sem.SubjectBody
	}
	bodyLines := rawCommandLines(bodySrc)
	if len(sem.BoxLines) > 0 {
		// The box as drawn, blank lines inside it kept: the subject body
		// drops them, which would let "a\nb" stand for a box showing a, a
		// blank line and b.
		if bl := boxBodyLines(sem.BoxLines); boxHasBlankRow(bl) {
			bodyLines = bl
		}
	}
	// A box whose start scrolled off is checked by redrawing it below, where
	// "↑ N more lines" bounds what is hidden: its visible rows alone are not
	// the command.
	redrawable := len(sem.BoxLines) > 0 && sem.ScreenCols > 0
	clipped := sem.TopClipped && !sem.SubjectHasBothRules
	if !(redrawable && clipped) && commandLinesEqualExact(bodyLines, wantLines) {
		return true
	}
	// Only allow tail/suffix matching when the command body itself may be
	// clipped at the top. When both upper and lower dashed rules are visible,
	// the entire command body is framed on screen and must match verbatim.
	// (With the box and the screen width known, a clipped box is checked by
	// redrawing it below; joining its rows here would ignore where they end.)
	if !redrawable && sem.TopClipped && !sem.SubjectHasBothRules && commandLinesMatchClippedTail(bodyLines, wantLines) {
		return true
	}
	// Claude Code word-wraps a long command inside its box with real line
	// breaks; match the box as drawn, wraps allowed only where a line ran out
	// of room (prompt_wrap.go).
	if len(sem.BoxLines) > 0 && boxWrapMatches(wrapBox{Lines: sem.BoxLines, Cols: sem.ScreenCols, TopClipped: sem.TopClipped && !sem.SubjectHasBothRules, HiddenAbove: sem.HiddenAbove, Version: sem.claudeVersion}, wantCmd) {
		return true
	}
	// When no dashed rules frame the command, Claude Code may show the tool's
	// description alongside the command; strip only an exact description line
	// and compare the remaining command lines byte-for-byte.
	if !sem.SubjectHasRules && strings.TrimSpace(wantDesc) != "" && len(bodyLines) > 1 {
		descNorm := normMenuText(wantDesc)
		filtered := make([]string, 0, len(bodyLines))
		removed := false
		for _, l := range bodyLines {
			if !removed && normMenuText(l) == descNorm {
				removed = true
				continue
			}
			filtered = append(filtered, l)
		}
		if removed && commandLinesEqualExact(dedentRawLines(filtered), wantLines) {
			return true
		}
	}
	return false
}

func filePromptMatchesPath(wantPath, cwd string, sem *PromptSemantic) bool {
	if wantPath == "" {
		return false
	}
	trimmedWant := strings.TrimSpace(wantPath)
	if trimmedWant == "" {
		return false
	}
	cleanWant := filepath.Clean(wantPath)
	candidates := []string{wantPath}
	if trimmedWant != wantPath {
		candidates = append(candidates, trimmedWant)
	}
	if cleanWant != wantPath && cleanWant != trimmedWant {
		candidates = append(candidates, cleanWant)
	}
	if cwd != "" && filepath.IsAbs(cleanWant) && filepath.IsAbs(cwd) {
		if rel, err := filepath.Rel(filepath.Clean(cwd), cleanWant); err == nil && rel != "" && rel != "." {
			// Claude Code shows a path relative to the working directory,
			// with "../" for one outside it ("../outside/notes.md").
			candidates = append(candidates, rel)
		}
	}
	isRead := strings.HasPrefix(strings.ToLower(strings.TrimSpace(sem.ToolName)), "read")
	var cutRowFull func(drawn string) bool
	matchesCand := func(s string) bool {
		t := strings.Trim(s, " \t")
		if t == "" {
			return false
		}
		if isRead {
			// Read draws its path as Read(<path>): compare the path inside,
			// never the whole line (a path named "Read(x)" is not x).
			if inner, ok := strings.CutPrefix(t, "Read("); ok && strings.HasSuffix(inner, ")") {
				t = strings.TrimSuffix(inner, ")")
			}
		}
		low := strings.ToLower(t)
		for _, pfx := range []string{"file:", "path:", "notebook:"} {
			if strings.HasPrefix(low, pfx) {
				t = strings.Trim(t[len(pfx):], " \t")
				break
			}
		}
		t = strings.Trim(t, "`\"'")
		if t == "" {
			return false
		}
		ct := filepath.Clean(t)
		for _, c := range candidates {
			if t == c || ct == c {
				return true
			}
		}
		// On a short screen (and on every screen before 2.1.340 or so) Claude
		// Code keeps a long path on one line by cutting its start:
		// "…ark/configuration-reference.md", sometimes inside the file name
		// ("…e-notification-channels-edit.md"). Accept the
		// visible tail only when it is long enough to say something and the
		// path it stands for really is longer.
		if tail, ok := strings.CutPrefix(t, "…"); ok && len([]rune(strings.TrimSpace(tail))) >= wrapClippedMinCover && cutRowFull(s) {
			for _, c := range candidates {
				if len(c) > len(tail) && strings.HasSuffix(c, tail) && wrapWidth(c) > wrapWidth(t) {
					return true
				}
			}
		}
		return false
	}
	subjLines := sem.SubjectScreenLines
	if len(subjLines) == 0 {
		subjLines = sem.RawSubjectLines
	}
	if len(subjLines) == 0 && sem.Subject != "" {
		subjLines = strings.Split(sem.Subject, "\n")
	}
	// The path is drawn in the prompt's first block, above the file's
	// contents: a line of the contents ("1 x" in a new file) that reads like a
	// path is not the one asked about.
	head := false
	if pathRows, ok := filePromptPathRows(sem, isRead); ok {
		subjLines, head = pathRows, true
	}
	// A path shown whole on its own line; Claude Code cuts a long one's start
	// only to fit it on a row, so a cut line must reach the row's end.
	cutRowFull = func(drawn string) bool {
		if sem.ScreenCols <= 0 {
			return false
		}
		return wrapWidth(strings.TrimRight(drawn, " \t")) >= sem.ScreenCols-1
	}
	// A row matches alone only when it is the whole block it sits in: one
	// row of a path wrapped over several ("phone/screen/notes.md" under
	// "../outside/…/edge/of/a/") is not that path.
	for i, rawLine := range subjLines {
		if matchesCand(rawLine) && wrapRunBounded(subjLines, i, i+1, false) {
			return true
		}
	}
	// A path wider than the box wraps across lines, usually inside a word
	// ("…/direct⏎ory/…"), and Read shows it as "Read(<path>)".
	// Only the Read prompt draws its path as "Read(<path>)".
	var wants []string
	for _, c := range candidates {
		wants = append(wants, c)
		if isRead {
			wants = append(wants, "Read("+c+")")
		}
	}
	valueLines := promptValueLines(sem)
	if head {
		valueLines = [][]string{subjLines}
	}
	for _, ls := range valueLines {
		if wrappedRunMatches(ls, sem.ScreenCols, wrapKindText, sem.claudeVersion, wants) {
			return true
		}
	}
	// The question ("Do you want to create notes.md?") names only the file,
	// not its directory: it never stands in for the path the box shows.
	return false
}

// filePromptPathRows returns the rows a file prompt draws its path on: those
// above the subject's first dashed rule (Write, Edit: the file's contents
// are in the box below), or for Read, which draws "Read(<path>)" in a box,
// those inside the first box when nothing is above it. ok is false when the
// subject has no dashed rule.
func filePromptPathRows(sem *PromptSemantic, isRead bool) ([]string, bool) {
	ls := sem.SubjectScreenLines
	if len(ls) == 0 || len(sem.SubjectRuleRows) == 0 {
		return nil, false
	}
	if sem.TopClipped && len(sem.SubjectRuleRows) < 2 {
		// With the top scrolled off and one rule left, the rows above it are
		// the end of the file's contents; the path went with the top.
		return nil, true
	}
	first := min(sem.SubjectRuleRows[0], len(ls))
	above := ls[:first]
	for _, l := range above {
		if strings.TrimSpace(l) != "" {
			return above, true
		}
	}
	if !isRead {
		// The path scrolled off with the top; the box holds the contents.
		return nil, true
	}
	end := len(ls)
	if len(sem.SubjectRuleRows) > 1 {
		end = min(sem.SubjectRuleRows[1], len(ls))
	}
	if first+1 > end {
		return nil, true
	}
	return ls[first+1 : end], true
}

func stripReviewBulletPrefix(s string) string {
	s = strings.TrimSpace(s)
	for _, pfx := range []string{"● ", "⏺ ", "• ", "- ", "* "} {
		if strings.HasPrefix(s, pfx) {
			return strings.TrimSpace(strings.TrimPrefix(s, pfx))
		}
	}
	return s
}

// stripReviewGutter drops the vertical rule Claude Code (2.1.335 and later)
// draws down the left of each question in "Review your answers" ("│ ● Q…",
// "│   continued…"), so a wrapped question reassembles to its own text instead
// of "…name│ continued…". Only a rule at the start of the row, as the screen
// draws it, is dropped; the question's own text is left as it is.
func stripReviewGutter(s string) string {
	t := strings.TrimSpace(s)
	for _, g := range []string{"│", "┃"} {
		if t == g {
			return ""
		}
		if strings.HasPrefix(t, g+" ") {
			return strings.TrimSpace(strings.TrimPrefix(t, g))
		}
	}
	return t
}

func isReviewAnswerLine(s string) bool {
	t := strings.TrimSpace(s)
	return strings.HasPrefix(t, "→") || strings.HasPrefix(t, "->") || strings.HasPrefix(t, "↳")
}

// reviewBulletPrefix is the bullet a review line starts with ("● "), "" if none.
func reviewBulletPrefix(s string) string {
	t := strings.TrimSpace(s)
	for _, pfx := range []string{"● ", "⏺ ", "• ", "- ", "* "} {
		if strings.HasPrefix(t, pfx) {
			return pfx
		}
	}
	return ""
}

func isReviewBulletLine(s string) bool {
	t := strings.TrimSpace(s)
	for _, pfx := range []string{"● ", "⏺ ", "• ", "- ", "* "} {
		if strings.HasPrefix(t, pfx) {
			return true
		}
	}
	return false
}

// reviewEntryRows groups the rows of each question in a Claude "Review your
// answers" summary: each question's screen rows, gutter and bullet removed, so
// a comparison can tell a space dropped at a row break from one that is
// really missing.
func reviewEntryRows(lines []string) [][]string {
	var groups [][]string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			groups = append(groups, cur)
		}
		cur = nil
	}
	// With each question drawn after a bullet, an answer that wraps goes on
	// below its "→" row without one ("→ 标记已处理并写处理说明" over
	// "的作用是什么……"): rows after an answer are more of it until the next
	// bullet, not another question.
	// The questions all start with the page's own bullet ("● "); inside an
	// answer only that bullet starts the next question, so an answer row that
	// starts "- " is more of the answer.
	qBullet := ""
	for _, raw := range lines {
		if t := stripReviewGutter(raw); isReviewBulletLine(t) {
			qBullet = reviewBulletPrefix(t)
			break
		}
	}
	bullets := qBullet != ""
	inAnswer := false
	for _, raw := range lines {
		t := stripReviewGutter(raw)
		if t == "" {
			flush()
			inAnswer = false
			continue
		}
		if isReviewAnswerLine(t) {
			flush()
			inAnswer = true
			continue
		}
		if isReviewBulletLine(t) && (!inAnswer || reviewBulletPrefix(t) == qBullet) {
			flush()
			inAnswer = false
			cur = append(cur, stripReviewBulletPrefix(t))
			continue
		}
		if inAnswer && bullets {
			continue
		}
		inAnswer = false
		cur = append(cur, t)
	}
	flush()
	return groups
}

// askSpaceKey collapses every run of white space (newlines included) to one
// space and trims the ends: Claude Code draws a question's runs of spaces and
// its paragraph breaks as single spaces or row breaks, so only whether there is
// a space between two words is compared, never how many.
func askSpaceKey(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

type askRowBreak struct {
	rowIdx     int    // break between clean[rowIdx] and clean[rowIdx+1]
	hasNewline bool   // skipped whitespace in want contained '\n'
	hadSpace   bool   // any whitespace was skipped at this break
	nextWord   string // first non-space token (space break) or first rune (hard break)
}

func askNonSpaceRunes(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

// matchAskRows reports whether rows, the screen rows a question, choice, or
// review entry is drawn on, match want with whitespace flexibility restricted
// strictly to row boundaries:
//   - Within each screen row, every character (including exact space counts)
//     must match want verbatim (leading/trailing row whitespace excluded).
//   - Across a screen row boundary, 0, 1, or multiple whitespace characters
//     (including line/paragraph breaks) in want may be skipped.
//   - If exact match fails and the last non-empty row ends in "…" or "...",
//     the shown prefix before the ellipsis must match a prefix of want with
//     at least 8 non-space runes (returning truncated=true).
func matchAskRows(rows []string, want string) (matched bool, truncated bool, breaks []askRowBreak) {
	w := strings.ReplaceAll(want, "\r\n", "\n")
	w = strings.ReplaceAll(w, "\r", "\n")
	w = strings.TrimSpace(w)
	if w == "" {
		return false, false, nil
	}
	clean := make([]string, 0, len(rows))
	for _, r := range rows {
		if t := strings.TrimSpace(r); t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return false, false, nil
	}
	pos := 0
	var brks []askRowBreak
	for i := 0; i < len(clean)-1; i++ {
		row := clean[i]
		if !strings.HasPrefix(w[pos:], row) {
			return false, false, nil
		}
		pos += len(row)
		wsStart := pos
		hasNL := false
		for pos < len(w) {
			r, sz := utf8.DecodeRuneInString(w[pos:])
			if !unicode.IsSpace(r) {
				break
			}
			if r == '\n' {
				hasNL = true
			}
			pos += sz
		}
		hadSpace := pos > wsStart
		nextWord := ""
		if pos < len(w) {
			if hadSpace {
				end := pos
				for end < len(w) {
					r, sz := utf8.DecodeRuneInString(w[end:])
					if unicode.IsSpace(r) {
						break
					}
					end += sz
				}
				nextWord = w[pos:end]
			} else {
				_, sz := utf8.DecodeRuneInString(w[pos:])
				nextWord = w[pos : pos+sz]
			}
		}
		brks = append(brks, askRowBreak{
			rowIdx:     i,
			hasNewline: hasNL,
			hadSpace:   hadSpace,
			nextWord:   nextWord,
		})
	}
	last := clean[len(clean)-1]
	if w[pos:] == last {
		return true, false, brks
	}
	for _, cut := range []string{"…", "..."} {
		if !strings.HasSuffix(last, cut) {
			continue
		}
		head := strings.TrimRight(strings.TrimSuffix(last, cut), " \t")
		if strings.HasPrefix(w[pos:], head) {
			nonSpace := askNonSpaceRunes(head)
			for i := 0; i < len(clean)-1; i++ {
				nonSpace += askNonSpaceRunes(clean[i])
			}
			if nonSpace >= 8 {
				return true, true, brks
			}
		}
	}
	return false, false, nil
}

// askRowsMatch reports whether rows, the screen rows a question or choice is
// drawn on, match want with intra-line characters (including space counts)
// compared verbatim and whitespace differences allowed only across row breaks.
func askRowsMatch(rows []string, want string) bool {
	ok, _, _ := matchAskRows(rows, want)
	return ok
}

func askHeaderMatches(got, want string) bool {
	g := strings.TrimSpace(got)
	w := strings.TrimSpace(want)
	if g == "" || w == "" {
		return false
	}
	return g == w
}

func askScreenHasCheckbox(sem *PromptSemantic) bool {
	if sem == nil {
		return false
	}
	for _, o := range sem.Options {
		if o.Checkbox {
			return true
		}
	}
	return false
}

func askPromptMatchesToolQuestions(qs []askToolQuestion, sem *PromptSemantic) bool {
	if len(qs) == 0 || sem == nil {
		return false
	}
	switch sem.Kind {
	case PromptKindClaudeAsk:
		if len(sem.Tabs) > 1 || sem.HasSubmitTab {
			allHaveHeader := true
			for _, q := range qs {
				if strings.TrimSpace(q.Header) == "" {
					allHaveHeader = false
					break
				}
			}
			// A wrapped multi-line tab bar is accepted only when every parsed
			// tab matches the tool_use header list in exact order, so prose
			// lines that happen to look like "<words>  Submit" can never be
			// absorbed into the tab bar without matching the log's headers.
			if sem.TabWrapped && !allHaveHeader {
				return false
			}
			if allHaveHeader {
				if len(sem.Tabs) != len(qs) {
					return false
				}
				for i, q := range qs {
					if !askHeaderMatches(sem.Tabs[i].Label, q.Header) {
						return false
					}
				}
			}
		}
		screenMulti := askScreenHasCheckbox(sem)
		// The page shows one question at a time. It must be one of this tool_use's
		// questions, and the choices under it must be that same question's: a page
		// showing question 2's text over question 1's options is not this prompt.
		// When the screen identifies the active tab (via ANSI highlight on a
		// multi-question tab bar, or a single-tab header "Ask · <Header>" /
		// "← ☐ <Header> →"), the matched question must be that exact tab's question.
		if sem.HasActiveTab {
			if sem.ActiveTab < 0 || sem.ActiveTab >= len(qs) {
				return false
			}
			q := qs[sem.ActiveTab]
			if q.MultiSelect != screenMulti {
				return false
			}
			if sem.ActiveTab < len(sem.Tabs) && strings.TrimSpace(sem.Tabs[sem.ActiveTab].Label) != "" && strings.TrimSpace(q.Header) != "" {
				if !askHeaderMatches(sem.Tabs[sem.ActiveTab].Label, q.Header) {
					return false
				}
			}
			return askQuestionShown(sem, q.Question) && askOptionsShown(sem, q.Options)
		}
		for _, q := range qs {
			if q.MultiSelect != screenMulti {
				continue
			}
			if len(sem.Tabs) == 1 && strings.TrimSpace(sem.Tabs[0].Label) != "" && strings.TrimSpace(q.Header) != "" {
				if !askHeaderMatches(sem.Tabs[0].Label, q.Header) {
					continue
				}
			}
			qOK := askQuestionShown(sem, q.Question)
			if !qOK && sem.Scrolled && strings.TrimSpace(sem.Question) == "" && len(sem.QuestionLines) == 0 && len(askAgentOptions(sem.Options)) >= 2 {
				qOK = true
			}
			if qOK && askOptionsShown(sem, q.Options) {
				return true
			}
		}
		return false
	case PromptKindClaudeReview:
		if sem.HasActiveTab && sem.HasSubmitTab && sem.ActiveTab != len(sem.Tabs) {
			return false
		}
		// Compact review (Claude Code 2.1.340+): no full question text on screen;
		// strictly verify every header, tab bar label, answered mark, and answer
		// against tool_use's headers and option labels.
		if len(sem.ReviewEntries) > 0 {
			if len(sem.ReviewEntries) != len(qs) || len(sem.Tabs) != len(qs) {
				return false
			}
			for i, q := range qs {
				hdr := strings.TrimSpace(q.Header)
				if hdr == "" {
					return false
				}
				if !askHeaderMatches(sem.Tabs[i].Label, hdr) {
					return false
				}
				if !askHeaderMatches(sem.ReviewEntries[i].Header, hdr) {
					return false
				}
				ans := normMenuText(sem.ReviewEntries[i].Answer)
				if strings.EqualFold(ans, "Not answered") {
					if sem.Tabs[i].Answered {
						return false
					}
					continue
				}
				if !sem.Tabs[i].Answered {
					return false
				}
				// The answer itself is what the user chose, an option label or their own
				// words from "Type something else" ("Database:  MySQL"), and the card
				// shows it as on screen. As on the classic review, whose answer lines are
				// never compared, it is not checked against the options: refusing typed
				// answers sent every such submit back to the terminal. What ties the
				// screen to this tool_use is the rest: every header, in order, on the tab
				// bar and the summary, the answered marks, and the question count.
				if ans == "" {
					return false
				}
			}
			return true
		}
		texts := make([]string, len(qs))
		for i, q := range qs {
			texts[i] = q.Question
		}
		return askPromptMatchesQuestions(texts, sem)
	default:
		return false
	}
}

func askPromptMatchesQuestions(wantQuestions []string, sem *PromptSemantic) bool {
	if len(wantQuestions) == 0 {
		return false
	}
	switch sem.Kind {
	case PromptKindClaudeAsk:
		if sem.HasActiveTab {
			if sem.ActiveTab < 0 || sem.ActiveTab >= len(wantQuestions) {
				return false
			}
			return askQuestionShown(sem, wantQuestions[sem.ActiveTab])
		}
		for _, q := range wantQuestions {
			if askQuestionShown(sem, q) {
				return true
			}
		}
		return false
	case PromptKindClaudeReview:
		if sem.HasActiveTab && sem.HasSubmitTab && sem.ActiveTab != len(sem.Tabs) {
			return false
		}
		// Compact review without full question text cannot be verified with
		// question texts alone; require full tool_use headers and options.
		if len(sem.ReviewEntries) > 0 {
			return false
		}
		srcLines := sem.RawReviewSummary
		if len(srcLines) == 0 {
			srcLines = sem.ReviewSummary
		}
		if len(srcLines) == 0 {
			return false
		}
		groups := reviewEntryRows(srcLines)
		// The summary lists every question of the tool_use, in order, each as a
		// whole entry, and nothing else: a summary with one more entry is
		// another set of questions.
		if len(groups) != len(wantQuestions) {
			return false
		}
		for i, q := range wantQuestions {
			if !askRowsMatch(groups[i], q) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// askQuestionShown reports whether the AskUserQuestion page shows want as its
// question: exact intra-line comparison with whitespace differences allowed
// only across screen row breaks (see matchAskRows).
func askQuestionShown(sem *PromptSemantic, want string) bool {
	rows := sem.QuestionLines
	if len(rows) == 0 {
		rows = []string{sem.Question}
	}
	ok, truncated, _ := matchAskRows(rows, want)
	if !ok {
		return false
	}
	if !truncated {
		return true
	}
	// Matched only via the "…" / "..." truncation prefix rule.
	// Claude Code cuts a question only where it runs out of row: a short
	// "Which mode..." that fits with room to spare is the question's own
	// text, not a cut.
	if sem.ScreenCols > 0 && len(sem.QuestionScreenRows) > 0 {
		drawn := strings.TrimRight(sem.QuestionScreenRows[len(sem.QuestionScreenRows)-1], " \t")
		return wrapWidth(drawn) >= sem.ScreenCols-askCutSlack
	}
	return true
}

// askCutSlack is how far short of the screen's width a row cut with "…" may
// end: the cut falls before a character that does not fit, which can be a
// wide one, and the row keeps its last column free.
const askCutSlack = 3

// askWrapSlack is how far short of the effective line width a soft-wrapped
// option row plus the next token may land (accounts for Claude Code's 2-cell
// right padding plus 1-cell wide-character rounding).
const askWrapSlack = 3

// askTypeOption and askChatOption report the entries Claude Code adds under
// every question ("Type something else", "Chat about this") rather than one
// of the agent's choices.
func askTypeOption(label string) bool {
	switch strings.ToLower(askSpaceKey(label)) {
	case "type something.", "type something", "type something else", "type something else.":
		return true
	}
	return false
}

func askChatOption(label string) bool {
	return strings.ToLower(askSpaceKey(label)) == "chat about this"
}

// askTrimFooterOptions drops trailing Submit/Next and bare "Chat about this"
// rows added by Claude Code after the numbered choices (at most once each).
func askTrimFooterOptions(opts []PromptOption) []PromptOption {
	got := opts
	drop := func(is func(PromptOption) bool) {
		if len(got) > 0 && is(got[len(got)-1]) {
			got = got[:len(got)-1]
		}
	}
	bare := func(o PromptOption) bool { return strings.TrimSpace(o.Description) == "" && len(o.Rows) <= 1 }
	drop(func(o PromptOption) bool { return o.IsSubmit })
	drop(func(o PromptOption) bool { return bare(o) && askChatOption(o.Label) })
	drop(func(o PromptOption) bool { return o.IsSubmit })
	return got
}

// askAgentOptions drops the entries Claude Code adds after the agent's
// choices: in order, one "Type something…", one "Chat about this" and one
// Submit, each at most once, so a last choice of the agent's that is also
// called "Type something else" stays.
func askAgentOptions(opts []PromptOption) []PromptOption {
	got := askTrimFooterOptions(opts)
	bare := func(o PromptOption) bool { return strings.TrimSpace(o.Description) == "" && len(o.Rows) <= 1 }
	if len(got) > 0 && bare(got[len(got)-1]) && askTypeOption(got[len(got)-1].Label) {
		got = got[:len(got)-1]
	}
	return got
}

// askOptionsShown reports whether the choices on the page are want, in order.
// Claude Code adds its own entries ("Type something else" — or an unsent draft
// typed into that row — "Chat about this", Submit) after the agent's choices,
// so only those at the end are left out: a choice of the agent's that happens
// to be called "Type something else" is still one of them. Label and
// description are compared row by row with whitespace flexibility restricted
// to screen row breaks and strict label/description boundary checks (see
// askOptionMatches). No choices in the tool_use (older logs, tests) checks
// nothing.
func askOptionsShown(sem *PromptSemantic, want []askToolOption) bool {
	if len(want) == 0 {
		return true
	}
	got := askTrimFooterOptions(sem.Options)
	bare := func(o PromptOption) bool { return strings.TrimSpace(o.Description) == "" && len(o.Rows) <= 1 }
	if len(got) > 0 {
		last := got[len(got)-1]
		wantOwnNum := len(want) + 1
		isTrailingOwnPos := (len(got) == wantOwnNum && last.Number == wantOwnNum) || (sem.Scrolled && last.Number == wantOwnNum)
		if isTrailingOwnPos {
			if sem.OwnNumber == last.Number || (bare(last) && askTypeOption(last.Label)) || ownDraftLooksWrappedPromptOpt(last, sem.ScreenCols) {
				got = got[:len(got)-1]
			}
		} else if !sem.Scrolled && sem.OwnNumber == last.Number && len(got) != len(want) {
			got = got[:len(got)-1]
		}
	}
	wantSlice := want
	if len(got) != len(want) {
		if !sem.Scrolled || len(got) == 0 || len(got) > len(want) {
			return false
		}
		startNum := got[0].Number
		if startNum < 1 || startNum-1+len(got) > len(want) {
			return false
		}
		for i, o := range got {
			if o.Number != startNum+i {
				return false
			}
		}
		wantSlice = want[startNum-1 : startNum-1+len(got)]
	}
	for i := range wantSlice {
		if !askOptionMatches(got[i], wantSlice[i], sem.ScreenCols) {
			return false
		}
	}
	return true
}

func askOptionSplitIndentsOK(indents []int, split int) bool {
	// Every label continuation row (1..split-1) must align with row 0's label column.
	for i := 1; i < split; i++ {
		if indents[i] != indents[0] {
			return false
		}
	}
	// Every description row (split..end) must share a single indent column.
	descIndent := indents[split]
	for i := split + 1; i < len(indents); i++ {
		if indents[i] != descIndent {
			return false
		}
	}
	return true
}

func askWrapBreaksFull(rows []string, indents []int, breaks []askRowBreak, effCols int) bool {
	if effCols <= 0 || len(breaks) == 0 || len(indents) != len(rows) {
		return true
	}
	for _, b := range breaks {
		if b.hasNewline || b.rowIdx < 0 || b.rowIdx >= len(rows) || b.nextWord == "" {
			continue
		}
		rw := indents[b.rowIdx] + wrapWidth(rows[b.rowIdx])
		gap := 0
		if b.hadSpace {
			gap = 1
		}
		fit := rw + gap + wrapWidth(b.nextWord)
		if fit < effCols-askWrapSlack {
			return false
		}
	}
	return true
}

// askOptionMatches reports whether one drawn choice matches want's label and
// optional description. Within each screen row characters (including space
// counts) must match verbatim; whitespace flexibility applies only at row
// breaks. When a description is present, the label must end at a screen row
// boundary and the description must begin on the next row, respecting indent
// columns when they differ and verifying that soft-wrapped rows of both label
// and description filled their available width so the boundary cannot slide.
func askOptionMatches(got PromptOption, want askToolOption, screenCols int) bool {
	if strings.TrimSpace(want.Label) == "" {
		return false
	}
	if len(got.Rows) == 0 {
		return askRowsMatch([]string{got.Label}, want.Label)
	}
	var rows []string
	var indents []int
	hasIndents := len(got.RowIndents) == len(got.Rows)
	for i, r := range got.Rows {
		if t := strings.TrimSpace(r); t != "" {
			rows = append(rows, t)
			if hasIndents {
				indents = append(indents, got.RowIndents[i])
			}
		}
	}
	if len(rows) == 0 {
		return false
	}
	// Side-by-side preview layout draws no descriptions beneath options; all
	// left-column continuation rows belong to the option label.
	if got.Beside {
		return askRowsMatch(rows, want.Label)
	}
	effCols := screenCols
	if effCols <= 0 && hasIndents {
		for i, r := range rows {
			if w := indents[i] + wrapWidth(r); w > effCols {
				effCols = w
			}
		}
	}
	if strings.TrimSpace(want.Description) == "" {
		if hasIndents {
			for i := 1; i < len(indents); i++ {
				if indents[i] != indents[0] {
					return false
				}
			}
		}
		ok, _, breaks := matchAskRows(rows, want.Label)
		if !ok {
			return false
		}
		return askWrapBreaksFull(rows, indents, breaks, effCols)
	}
	// Claude Code draws the description on its own line(s) below the label.
	for split := 1; split < len(rows); split++ {
		if hasIndents && !askOptionSplitIndentsOK(indents, split) {
			continue
		}
		lblOK, lblTrunc, lblBreaks := matchAskRows(rows[:split], want.Label)
		if !lblOK || lblTrunc {
			continue
		}
		descOK, _, descBreaks := matchAskRows(rows[split:], want.Description)
		if !descOK {
			continue
		}
		if hasIndents {
			if !askWrapBreaksFull(rows[:split], indents[:split], lblBreaks, effCols) {
				continue
			}
			if !askWrapBreaksFull(rows[split:], indents[split:], descBreaks, effCols) {
				continue
			}
		}
		return true
	}
	return false
}

func singleValuePromptMatches(want, labelPrefix string, sem *PromptSemantic) bool {
	v := want
	if strings.TrimSpace(v) == "" || strings.ContainsAny(v, "\r\n") {
		return false
	}
	// Exactly the forms Claude Code draws: "url: <url>" on one line or the
	// label alone above the URL's rows, and the query as Web Search("<query>").
	// A bare value elsewhere on the screen (another field's continuation, the
	// description above the box) is not the one being asked about.
	var forms []string
	switch labelPrefix {
	case "url:":
		if v != strings.TrimSpace(v) {
			return false // (a URL holds no spaces, and the screen would not show them)
		}
		forms = []string{"url: " + v}
	case "query:":
		forms = []string{"Web Search(\"" + v + "\")"}
		if v == strings.TrimSpace(v) {
			forms = append(forms, "query: "+v)
		}
	default:
		if v != strings.TrimSpace(v) {
			return false
		}
		forms = []string{v}
		if labelPrefix != "" {
			forms = append(forms, labelPrefix+" "+v)
		}
	}
	for _, ls := range promptValueLines(sem) {
		if labelPrefix == "url:" {
			// The URL is the box's first field, drawn on its first rows: a
			// "url:" further down is the prompt's text, not the field.
			first := 0
			for first < len(ls) && wrapBlankLine(ls[first]) {
				first++
			}
			for _, f := range forms {
				if wrappedRunAt(ls, first, sem.ScreenCols, wrapKindText, sem.claudeVersion, f, true) {
					return true
				}
			}
			if labelledRunAt(ls, first, sem.ScreenCols, sem.claudeVersion, labelPrefix, v) {
				return true
			}
			continue
		}
		if wrappedRunMatches(ls, sem.ScreenCols, wrapKindText, sem.claudeVersion, forms) {
			return true
		}
	}
	return false
}

// ClaudeToolInputMatchesPrompt verifies that the key identifying field(s) of a
// pending Claude Code tool_use call in the session JSONL log match what is
// displayed on the terminal screen fallback card (sem). This prevents pane
// output from spoofing a different command/path than the actual pending call.
func ClaudeToolInputMatchesPrompt(toolName string, toolInput json.RawMessage, cwd string, sem *PromptSemantic) bool {
	return ClaudeToolInputMatchesPromptVersion(toolName, toolInput, cwd, "", sem)
}

// ClaudeToolInputMatchesPromptVersion is ClaudeToolInputMatchesPrompt for a
// call made by Claude Code version (the log row's "version"): Claude Code
// changed how it wraps a command between 2.1.334 and 2.1.341, and knowing
// which build drew the box lets only that build's wrapping stand for a
// screen. With version empty or not understood both are tried.
func ClaudeToolInputMatchesPromptVersion(toolName string, toolInput json.RawMessage, cwd, version string, sem *PromptSemantic) bool {
	if sem == nil {
		return false
	}
	if v := strings.TrimSpace(version); v != "" {
		cp := *sem
		cp.claudeVersion = v
		sem = &cp
	}
	name := strings.TrimSpace(toolName)
	if name == "" {
		return false
	}
	switch name {
	case "Bash":
		cmd := extractJSONStringField(toolInput, "command")
		if cmd == "" {
			return false
		}
		desc := extractJSONStringField(toolInput, "description")
		return bashPromptMatchesCommand(cmd, desc, sem)
	case "Edit", "MultiEdit", "Write", "Read":
		fp := extractJSONStringField(toolInput, "file_path")
		if fp == "" {
			fp = extractJSONStringField(toolInput, "path")
		}
		if fp == "" {
			return false
		}
		return filePromptMatchesPath(fp, cwd, sem)
	case "NotebookEdit":
		fp := extractJSONStringField(toolInput, "notebook_path")
		if fp == "" {
			fp = extractJSONStringField(toolInput, "file_path")
		}
		if fp == "" {
			return false
		}
		return filePromptMatchesPath(fp, cwd, sem)
	case "AskUserQuestion":
		qs := extractAskToolQuestions(toolInput)
		if len(qs) == 0 {
			return false
		}
		return askPromptMatchesToolQuestions(qs, sem)
	case "WebFetch":
		u := extractJSONStringField(toolInput, "url")
		if u == "" {
			return false
		}
		return singleValuePromptMatches(u, "url:", sem)
	case "WebSearch":
		q := extractJSONStringField(toolInput, "query")
		if q == "" {
			return false
		}
		return singleValuePromptMatches(q, "query:", sem)
	case "Glob", "Grep":
		if pat := extractJSONStringField(toolInput, "pattern"); pat != "" {
			return singleValuePromptMatches(pat, "pattern:", sem) || strings.Contains(normMenuText(sem.Subject), normMenuText(pat))
		}
		if fp := extractJSONStringField(toolInput, "path"); fp != "" {
			return filePromptMatchesPath(fp, cwd, sem)
		}
		return true
	case "ExitPlanMode":
		return true
	default:
		// For MCP or custom tools, verify standard identifying fields if present.
		if cmd := extractJSONStringField(toolInput, "command"); cmd != "" {
			return bashPromptMatchesCommand(cmd, extractJSONStringField(toolInput, "description"), sem)
		}
		if fp := extractJSONStringField(toolInput, "file_path"); fp != "" {
			return filePromptMatchesPath(fp, cwd, sem)
		}
		if u := extractJSONStringField(toolInput, "url"); u != "" {
			return singleValuePromptMatches(u, "url:", sem)
		}
		return true
	}
}

// ClaudeToolInputDisplay extracts the authoritative primary command/path/query
// and optional description from a Claude Code JSONL tool_use input so fallback
// cards can display what the agent will actually execute.
func ClaudeToolInputDisplay(toolName string, toolInput json.RawMessage) (kind, primary, desc string) {
	switch strings.TrimSpace(toolName) {
	case "Bash":
		return "run", extractJSONStringField(toolInput, "command"), extractJSONStringField(toolInput, "description")
	case "Edit", "MultiEdit", "Write":
		fp := extractJSONStringField(toolInput, "file_path")
		if fp == "" {
			fp = extractJSONStringField(toolInput, "path")
		}
		return "edit", fp, ""
	case "NotebookEdit":
		fp := extractJSONStringField(toolInput, "notebook_path")
		if fp == "" {
			fp = extractJSONStringField(toolInput, "file_path")
		}
		return "edit", fp, ""
	case "Read":
		fp := extractJSONStringField(toolInput, "file_path")
		if fp == "" {
			fp = extractJSONStringField(toolInput, "path")
		}
		return "read", fp, ""
	case "WebFetch":
		return "fetch", extractJSONStringField(toolInput, "url"), ""
	case "WebSearch":
		return "search", extractJSONStringField(toolInput, "query"), ""
	default:
		if cmd := extractJSONStringField(toolInput, "command"); cmd != "" {
			return "run", cmd, extractJSONStringField(toolInput, "description")
		}
		if fp := extractJSONStringField(toolInput, "file_path"); fp != "" {
			return "edit", fp, ""
		}
		return "", "", ""
	}
}
