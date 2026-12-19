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
	Status     InstanceStatus  `json:"status"`
	ID         string          `json:"id,omitempty"`
	ToolName   string          `json:"tool_name,omitempty"`
	ToolInput  json.RawMessage `json:"tool_input,omitempty"`
	CWD        string          `json:"cwd,omitempty"`
	Version    string          `json:"version,omitempty"` // Claude Code version that made the call
	Candidates []string        `json:"candidates,omitempty"`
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

// VerifyClaudeToolUsePending confirms that wantID has no strict tool_result in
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
	if ContainsStrictToolResult(jsonlData, wantID) {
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
	if t.MatchedID != "" && ContainsStrictToolResult(jsonlData, t.MatchedID) {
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
