package convo

import (
	"bytes"
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// CodexPendingCall describes an unanswered tool/function call observed in a
// Codex rollout JSONL log (~/.codex/sessions/.../rollout-*.jsonl).
type CodexPendingCall struct {
	CallID        string
	TurnID        string
	Name          string
	Cmd           string
	Justification string
	Workdir       string
	Questions     []string
	PatchPaths    []string
}

// CodexInstanceMatch is returned by FindPendingCodexCall and
// VerifyCodexCallPending when matching a live Codex prompt against the
// rollout log.
type CodexInstanceMatch struct {
	Status        InstanceStatus `json:"status"`
	CallID        string         `json:"call_id,omitempty"`
	Name          string         `json:"name,omitempty"`
	Cmd           string         `json:"cmd,omitempty"`
	Justification string         `json:"justification,omitempty"`
	Workdir       string         `json:"workdir,omitempty"`
	Questions     []string       `json:"questions,omitempty"`
	PatchPaths    []string       `json:"patch_paths,omitempty"`
	Candidates    []string       `json:"candidates,omitempty"`
}

func isCodexExecToolName(name string) bool {
	switch name {
	case "exec", "exec_command", "shell_command", "shell", "local_shell", "container.exec":
		return true
	default:
		return false
	}
}

func isCodexPatchToolName(name string) bool {
	switch name {
	case "apply_patch", "write_file", "edit_file":
		return true
	default:
		return false
	}
}

var codexPatchPathLineRe = regexp.MustCompile(`(?m)^\*\*\*\s+(?:Update File|Add File|Delete File|Move to):\s*(.+?)\s*$`)

func extractCodexPatchPathsFromText(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	addPath := func(p string) {
		p = strings.TrimSpace(p)
		p = strings.Trim(p, `"'`)
		if p == "" {
			return
		}
		p = path.Clean(strings.ReplaceAll(p, `\`, `/`))
		p = strings.TrimPrefix(p, "./")
		if p == "" || p == "." {
			return
		}
		if _, dup := seen[p]; dup {
			return
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	for _, m := range codexPatchPathLineRe.FindAllStringSubmatch(raw, -1) {
		addPath(m[1])
	}
	var a map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &a) == nil {
		for _, k := range []string{"path", "file_path", "filePath", "target_file", "filename"} {
			var s string
			if json.Unmarshal(a[k], &s) == nil && strings.TrimSpace(s) != "" {
				addPath(s)
			}
		}
		for _, k := range []string{"patch", "input", "diff", "content"} {
			var s string
			if json.Unmarshal(a[k], &s) == nil && s != "" {
				for _, m := range codexPatchPathLineRe.FindAllStringSubmatch(s, -1) {
					addPath(m[1])
				}
			}
		}
	}
	return out
}

// extractCodexCallArgs pulls command, justification, workdir, or question texts
// from a Codex function_call's JSON arguments (mirroring codexFn), preserving
// exact decoded command text without stripping characters like '\r'.
func extractCodexCallArgs(name, args string) (cmd, justification, workdir string, questions []string) {
	var a map[string]json.RawMessage
	if json.Unmarshal([]byte(args), &a) != nil {
		return "", "", "", nil
	}
	str := func(k string) string {
		var s string
		if json.Unmarshal(a[k], &s) == nil {
			return s
		}
		return ""
	}
	if isCodexExecToolName(name) {
		cmd = str("cmd")
		if cmd == "" {
			cmd = str("command")
		}
		if cmd == "" {
			var argv []string
			if json.Unmarshal(a["cmd"], &argv) == nil && len(argv) > 0 {
				cmd = shellLine(argv)
			} else if json.Unmarshal(a["command"], &argv) == nil && len(argv) > 0 {
				cmd = shellLine(argv)
			}
		}
		wd := str("workdir")
		if wd == "" {
			wd = str("cwd")
		}
		return cmd, str("justification"), wd, nil
	}
	if name == "request_user_input" {
		var qs []struct {
			Question string `json:"question"`
		}
		if json.Unmarshal(a["questions"], &qs) == nil && len(qs) > 0 {
			out := make([]string, 0, len(qs))
			for _, q := range qs {
				out = append(out, clean(q.Question))
			}
			return "", "", "", out
		}
	}
	return "", "", "", nil
}

// codexExecRunningCellID reports whether a custom_tool_call_output or wait
// function_call_output clearly indicates that a code-mode `exec` cell is still
// running (yielded with a cell ID, e.g. `Script running with cell ID g4:1`).
// Anything not clearly "still running" (completion, error, cancellation such
// as `aborted by user after 6.7s`, etc.) is conservatively treated as terminal
// so finished or cancelled calls never remain stuck pending.
func codexExecRunningCellID(text string) (cellID string, running bool) {
	t := strings.TrimSpace(text)
	if !strings.HasPrefix(t, "Script running with cell ID ") {
		return "", false
	}
	firstLine, _, _ := strings.Cut(t, "\n")
	firstLine = strings.TrimRight(firstLine, "\r")
	if loc := cellIDOf.FindStringSubmatchIndex(firstLine); loc != nil && loc[0] == 0 {
		return firstLine[loc[2]:loc[3]], true
	}
	return "", false
}

func normalizeCodexWorkdir(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "file://") {
		if u, err := url.Parse(s); err == nil && u.Scheme == "file" && u.Path != "" {
			s = u.Path
		} else {
			s = strings.TrimPrefix(s, "file://")
		}
	}
	return path.Clean(s)
}

func codexCommandExecutionMatchesCmd(item *codexItem, wantCmd string) bool {
	if item == nil || wantCmd == "" {
		return false
	}
	if len(item.Command) > 0 {
		if n := len(item.Command); n >= 3 && strings.HasPrefix(item.Command[n-2], "-") && strings.HasSuffix(item.Command[n-2], "c") {
			if item.Command[n-1] == wantCmd {
				return true
			}
		}
		if shellLine(item.Command) == wantCmd || strings.Join(item.Command, " ") == wantCmd {
			return true
		}
		return false
	}
	return len(item.Parsed) == 1 && item.Parsed[0].Cmd == wantCmd
}

// codexCommandExecutionTiedToCall reports whether an item_completed
// CommandExecution can be strictly tied to a pending single-call `exec` item:
// same turn (when turn_id is present), exact same command text, and same
// workdir (when specified on the call or turn context).
func codexCommandExecutionTiedToCall(item *codexItem, itemTurn string, call CodexPendingCall, turnCwd string) bool {
	if item == nil || call.Name != "exec" || call.Cmd == "" {
		return false
	}
	if (call.TurnID != "" || itemTurn != "") && call.TurnID != itemTurn {
		return false
	}
	if !codexCommandExecutionMatchesCmd(item, call.Cmd) {
		return false
	}
	gotWD := normalizeCodexWorkdir(item.Cwd)
	if call.Workdir != "" {
		wantWD := normalizeCodexWorkdir(call.Workdir)
		if !path.IsAbs(wantWD) && turnCwd != "" {
			wantWD = path.Join(normalizeCodexWorkdir(turnCwd), wantWD)
		}
		return gotWD != "" && gotWD == wantWD
	}
	if turnCwd != "" && gotWD != "" {
		return gotWD == normalizeCodexWorkdir(turnCwd)
	}
	return true
}

func parseCodexWaitCellID(args string) string {
	var a struct {
		CellID string `json:"cell_id"`
	}
	if json.Unmarshal([]byte(args), &a) != nil {
		return ""
	}
	return strings.TrimSpace(a.CellID)
}

// parseCodexPendingCallsMode scans Codex rollout JSONL bytes (full file or tail
// slice; truncated/malformed lines are safely skipped) and returns all
// currently pending calls in the active turn along with the set of completed
// call IDs.
func parseCodexPendingCallsMode(jsonlData []byte, verbatim bool) (pending []CodexPendingCall, completed map[string]bool) {
	pending, completed, _ = parseCodexPendingCallsWithMeta(jsonlData, verbatim, true)
	return pending, completed
}

func parseCodexPendingCallsWithMeta(jsonlData []byte, verbatim, fullFromStart bool) (pending []CodexPendingCall, completed map[string]bool, turnComplete bool) {
	normID := func(s string) string {
		if verbatim {
			return s
		}
		return clip(strings.TrimSpace(s), maxID)
	}
	completed = make(map[string]bool)
	seen := make(map[string]int)
	cellToCall := make(map[string]string)
	waitToCell := make(map[string]string)
	var allCalls []CodexPendingCall
	currentTurnID := ""
	currentTurnCwd := ""
	turnComplete = fullFromStart

	resetTurn := func(turnID string) {
		allCalls = nil
		seen = make(map[string]int)
		cellToCall = make(map[string]string)
		waitToCell = make(map[string]string)
		currentTurnID = turnID
		turnComplete = true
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
		if r.Type == "session_meta" {
			turnComplete = true
			continue
		}
		var p codexPayload
		if json.Unmarshal(r.Payload, &p) != nil {
			continue
		}
		switch r.Type {
		case "turn_context":
			if cwd := strings.TrimSpace(p.Cwd); cwd != "" {
				currentTurnCwd = cwd
			}
		case "event_msg":
			switch p.Type {
			case "task_started":
				resetTurn(strings.TrimSpace(p.TurnID))
			case "task_complete", "turn_aborted", "thread_rolled_back":
				for _, call := range allCalls {
					completed[call.CallID] = true
				}
				resetTurn("")
			case "user_message":
				resetTurn("")
			case "item_completed":
				if p.Item == nil {
					continue
				}
				if p.Item.Type == "UserMessage" {
					turnID := strings.TrimSpace(p.TurnID)
					if turnID == "" {
						turnID = currentTurnID
					}
					resetTurn(turnID)
					continue
				}
				if p.Item.Status == "in_progress" {
					continue
				}
				if id := normID(p.Item.ID); id != "" {
					completed[id] = true
				}
				if p.Item.Type == "CommandExecution" {
					itemTurn := strings.TrimSpace(p.TurnID)
					matchIdx := -1
					ambiguous := false
					for idx, call := range allCalls {
						if completed[call.CallID] {
							continue
						}
						if !codexCommandExecutionTiedToCall(p.Item, itemTurn, call, currentTurnCwd) {
							continue
						}
						if matchIdx >= 0 {
							ambiguous = true
							break
						}
						matchIdx = idx
					}
					if matchIdx >= 0 && !ambiguous {
						completed[allCalls[matchIdx].CallID] = true
					}
				}
			case "web_search_end", "view_image_tool_call", "mcp_tool_call_end":
				if id := normID(p.CallID); id != "" {
					completed[id] = true
				}
			}
		case "response_item":
			switch p.Type {
			case "function_call", "custom_tool_call":
				id := normID(p.CallID)
				if id == "" {
					continue
				}
				if p.Type == "function_call" && p.Name == "wait" {
					if cellID := parseCodexWaitCellID(p.Arguments); cellID != "" {
						waitToCell[id] = cellID
						if execID := cellToCall[cellID]; execID != "" && !completed[execID] {
							// Waiting on an already-tracked yielded exec cell: do
							// not mark the pending exec call ambiguous while wait
							// is merely polling for its completion.
							continue
						}
					}
				}
				turnID := currentTurnID
				if p.MetaPassthrough != nil && strings.TrimSpace(p.MetaPassthrough.TurnID) != "" {
					turnID = strings.TrimSpace(p.MetaPassthrough.TurnID)
				} else if strings.TrimSpace(p.TurnID) != "" {
					turnID = strings.TrimSpace(p.TurnID)
				}
				var cmd, just, wd string
				var qs []string
				var patchPaths []string
				if p.Type == "function_call" {
					cmd, just, wd, qs = extractCodexCallArgs(p.Name, p.Arguments)
					if isCodexPatchToolName(p.Name) {
						patchPaths = extractCodexPatchPathsFromText(p.Arguments)
					}
				} else if p.Name == "exec" {
					if parsed, ok := extractCodexExecCall(p.Input); ok {
						cmd = parsed.Cmd
						just = parsed.Justification
						wd = parsed.Workdir
					}
				} else if isCodexPatchToolName(p.Name) {
					patchPaths = extractCodexPatchPathsFromText(p.Input)
				}
				if idx, dup := seen[id]; dup {
					allCalls[idx].Name = p.Name
					if turnID != "" {
						allCalls[idx].TurnID = turnID
					}
					if cmd != "" {
						allCalls[idx].Cmd = cmd
					}
					if just != "" {
						allCalls[idx].Justification = just
					}
					if wd != "" {
						allCalls[idx].Workdir = wd
					}
					if len(qs) > 0 {
						allCalls[idx].Questions = qs
					}
					if len(patchPaths) > 0 {
						allCalls[idx].PatchPaths = patchPaths
					}
				} else {
					seen[id] = len(allCalls)
					allCalls = append(allCalls, CodexPendingCall{
						CallID:        id,
						TurnID:        turnID,
						Name:          p.Name,
						Cmd:           cmd,
						Justification: just,
						Workdir:       wd,
						Questions:     qs,
						PatchPaths:    patchPaths,
					})
				}
			case "function_call_output":
				if id := normID(p.CallID); id != "" {
					completed[id] = true
					if cellID := waitToCell[id]; cellID != "" {
						if execID := cellToCall[cellID]; execID != "" {
							if nextCellID, running := codexExecRunningCellID(rawOutput(p.Output)); running {
								if nextCellID != "" {
									cellToCall[nextCellID] = execID
								}
							} else {
								completed[execID] = true
							}
						}
					}
				}
			case "custom_tool_call_output":
				id := normID(p.CallID)
				if id == "" {
					continue
				}
				if idx, known := seen[id]; known && allCalls[idx].Name != "exec" {
					completed[id] = true
					continue
				}
				if cellID, running := codexExecRunningCellID(rawOutput(p.Output)); running {
					if cellID != "" {
						cellToCall[cellID] = id
					}
					continue
				}
				completed[id] = true
			}
		}
	}

	for _, call := range allCalls {
		if !completed[call.CallID] {
			pending = append(pending, call)
		}
	}
	return pending, completed, turnComplete
}

// FindPendingCodexCall locates the single currently pending Codex tool call
// in jsonlData. Returns InstanceOK only when exactly one pending call exists,
// InstanceAmbiguous when multiple calls are simultaneously pending, and
// InstanceNotFound when none are pending.
func FindPendingCodexCall(jsonlData []byte) CodexInstanceMatch {
	return findPendingCodexCallMode(jsonlData, false)
}

// FindPendingCodexCallVerbatim behaves like FindPendingCodexCall while
// preserving call_id verbatim (no TrimSpace, no 128-byte truncation).
func FindPendingCodexCallVerbatim(jsonlData []byte) CodexInstanceMatch {
	return findPendingCodexCallMode(jsonlData, true)
}

func findPendingCodexCallMode(jsonlData []byte, verbatim bool) CodexInstanceMatch {
	pending, _ := parseCodexPendingCallsMode(jsonlData, verbatim)
	switch len(pending) {
	case 0:
		return CodexInstanceMatch{Status: InstanceNotFound}
	case 1:
		return CodexInstanceMatch{
			Status:        InstanceOK,
			CallID:        pending[0].CallID,
			Name:          pending[0].Name,
			Cmd:           pending[0].Cmd,
			Justification: pending[0].Justification,
			Workdir:       pending[0].Workdir,
			Questions:     pending[0].Questions,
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

// HasStrictCodexCallOutput reports whether jsonlData contains a complete,
// well-formed terminal response_item execution output (`function_call_output`
// or `custom_tool_call_output`, or a terminal `wait` output chained via cellID)
// whose `call_id` matches wantCallID verbatim (no TrimSpace, no truncation).
// Intermediate "Script running with cell ID ..." outputs, turn_aborted,
// task_complete, thread_rolled_back, item_completed, and incomplete trailing
// JSON lines never match.
func HasStrictCodexCallOutput(jsonlData []byte, wantCallID string) bool {
	return CheckCodexCallOutcomeAfter(jsonlData, wantCallID, 0).Resolved
}

// VerifyCodexCallPending verifies that wantCallID is still the unique pending
// call in the Codex rollout log. Returns:
//   - InstanceOK if wantCallID is the unique pending call;
//   - InstanceAnswered if wantCallID already completed, was denied, or its turn aborted;
//   - InstanceSuperseded if a different single call is now pending;
//   - InstanceAmbiguous if multiple calls are concurrently pending;
//   - InstanceNotFound otherwise (e.g. call absent and no pending calls).
func VerifyCodexCallPending(jsonlData []byte, wantCallID string) CodexInstanceMatch {
	return verifyCodexCallPendingMode(jsonlData, wantCallID, false)
}

// VerifyCodexCallPendingVerbatim verifies wantCallID verbatim (no TrimSpace,
// no 128-byte truncation).
func VerifyCodexCallPendingVerbatim(jsonlData []byte, wantCallID string) CodexInstanceMatch {
	return verifyCodexCallPendingMode(jsonlData, wantCallID, true)
}

func verifyCodexCallPendingMode(jsonlData []byte, wantCallID string, verbatim bool) CodexInstanceMatch {
	if !verbatim {
		wantCallID = clip(strings.TrimSpace(wantCallID), maxID)
	}
	if wantCallID == "" {
		return CodexInstanceMatch{Status: InstanceNotFound}
	}
	pending, completed := parseCodexPendingCallsMode(jsonlData, verbatim)
	if completed[wantCallID] {
		return CodexInstanceMatch{Status: InstanceAnswered, CallID: wantCallID}
	}
	switch len(pending) {
	case 0:
		return CodexInstanceMatch{Status: InstanceNotFound}
	case 1:
		if pending[0].CallID == wantCallID {
			return CodexInstanceMatch{
				Status:        InstanceOK,
				CallID:        pending[0].CallID,
				Name:          pending[0].Name,
				Cmd:           pending[0].Cmd,
				Justification: pending[0].Justification,
				Workdir:       pending[0].Workdir,
				Questions:     pending[0].Questions,
			}
		}
		return CodexInstanceMatch{
			Status:        InstanceSuperseded,
			CallID:        pending[0].CallID,
			Name:          pending[0].Name,
			Cmd:           pending[0].Cmd,
			Justification: pending[0].Justification,
			Workdir:       pending[0].Workdir,
			Questions:     pending[0].Questions,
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

var (
	codexNonToolSubjectRe    = regexp.MustCompile(`(?im)^(?:implement\s+this\s+plan\?$|folder\s+access:?$|trust\s+this\s+folder\?(?:\s|$)|(?:[✨⚡⬆]\s*)?update\s+available\b|(?:[✨⚡⬆]\s*)?(?:codex\s+just\s+got\s+an\s+upgrade|model\s+migration|new\s+model\s+available|introducing\s+\S.*\bmodel\b)|(?:please\s+(?:sign|log)\s+in(?:\s+again)?|sign\s+in\s+(?:to\s+(?:continue|codex)|with\s+(?:chatgpt|openai|api\s+key|device\s+code|browser)|required|expired)|log\s+in\s+(?:to\s+(?:continue|codex)|again|required)|(?:select|choose)\s+(?:a\s+)?login\s+method)\b)`)
	codexQuestionSubjRe      = regexp.MustCompile(`(?i)^questions?\s+(\d+)/(\d+)(?:\s+\(\d+\s+unanswered\))?\s*$`)
	codexEditsHeaderRe       = regexp.MustCompile(`(?i)^would\s+you\s+like\s+to\s+make\s+the\s+following(?:\s+|\n)edits\?(?:\n|$)`)
	codexRunApprovalHeaderRe = regexp.MustCompile(`(?i)^would\s+you\s+like\s+to\s+run\s+the\s+following\s+command\?$`)
)

func normalizeCodexMultilineForMatch(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

func extractCodexSubjectParts(subject string) (cmdText, reasonText string, elided bool) {
	lines := strings.Split(subject, "\n")
	var cmdLines []string
	var reasonLines []string
	inCmd := false
	inReason := false
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if codexElideLineRe.MatchString(trimmed) {
			elided = true
			inCmd = false
			inReason = false
			continue
		}
		if inCmd {
			cmdLines = append(cmdLines, l)
			continue
		}
		if strings.HasPrefix(l, "$ ") {
			inCmd = true
			inReason = false
			cmdLines = append(cmdLines, strings.TrimPrefix(l, "$ "))
			continue
		}
		if inReason {
			if strings.HasPrefix(trimmed, "Environment:") || strings.HasPrefix(trimmed, "Permission rule:") {
				inReason = false
				continue
			}
			reasonLines = append(reasonLines, l)
			continue
		}
		if strings.HasPrefix(trimmed, "Reason:") {
			inReason = true
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "Reason:"))
			if rest != "" {
				reasonLines = append(reasonLines, rest)
			}
		}
	}
	for len(cmdLines) > 0 && cmdLines[len(cmdLines)-1] == "" {
		cmdLines = cmdLines[:len(cmdLines)-1]
	}
	return strings.Join(cmdLines, "\n"), strings.Join(reasonLines, "\n"), elided
}

func extractCodexOptionBacktickSpan(opt MenuOption) string {
	w := optionWrappedLabel(opt)
	open := strings.IndexByte(w, '`')
	if open < 0 {
		return ""
	}
	after := w[open+1:]
	if closeIdx := strings.IndexByte(after, '`'); closeIdx >= 0 {
		return after[:closeIdx]
	}
	if strings.HasSuffix(after, "…") {
		return strings.TrimSuffix(after, "…")
	}
	return ""
}

// CodexPendingCallMatchesScreen reports whether the pending tool call from the
// Codex rollout log matches the approval/question prompt currently rendered on
// screen (using wrap-point-only whitespace tolerance, keeping blank lines,
// leading indentation, and in-line spacing strict). Returns false whenever the
// screen and log are out of step or the screen shows a non-tool prompt.
func CodexPendingCallMatchesScreen(call CodexInstanceMatch, screen string) bool {
	if call.Status != InstanceOK || strings.TrimSpace(call.CallID) == "" {
		return false
	}
	m, ok := ParseChoiceMenuFor("codex", screen)
	if !ok || strings.TrimSpace(m.Subject) == "" {
		return false
	}
	subject := m.Subject
	firstLine, restAfterFirst, _ := strings.Cut(subject, "\n")
	secondLine, _, _ := strings.Cut(restAfterFirst, "\n")
	firstTrim := strings.TrimSpace(firstLine)
	headerPair := firstTrim
	if s2 := strings.TrimSpace(secondLine); s2 != "" {
		headerPair += " " + s2
	}
	isRunApproval := codexRunApprovalHeaderRe.MatchString(firstTrim) || codexRunApprovalHeaderRe.MatchString(headerPair)
	isEdits := codexEditsHeaderRe.MatchString(subject)
	var qm []string
	isQuestion := false
	if !isRunApproval && !isEdits {
		if m := codexQuestionSubjRe.FindStringSubmatch(firstTrim); m != nil {
			isQuestion = true
			qm = m
		} else if !strings.HasPrefix(firstTrim, "$ ") && codexNonToolSubjectRe.MatchString(subject) {
			return false
		}
	}

	if isCodexExecToolName(call.Name) {
		if call.Cmd == "" || isQuestion || isEdits {
			return false
		}
		screenCmd, screenReason, elided := extractCodexSubjectParts(subject)
		normCmd := normalizeCodexMultilineForMatch(call.Cmd)
		normReason := strings.TrimSpace(normalizeCodexMultilineForMatch(call.Justification))
		if screenCmd != "" {
			if elided {
				if !sameWrappedPrefix(screenCmd, normCmd) {
					return false
				}
			} else if !sameWrappedText(screenCmd, normCmd) {
				return false
			}
			if screenReason != "" {
				if normReason == "" {
					return false
				}
				if elided {
					if !sameWrappedPrefix(screenReason, normReason) {
						return false
					}
				} else if !sameWrappedText(screenReason, normReason) {
					return false
				}
			}
			return true
		}
		if elided {
			matchedAny := false
			if screenReason != "" {
				if normReason == "" || !sameWrappedPrefix(screenReason, normReason) {
					return false
				}
				matchedAny = true
			}
			for _, opt := range m.Options {
				if codexDontAskStartRe.MatchString(opt.Label) {
					if span := extractCodexOptionBacktickSpan(opt); span != "" {
						if !sameWrappedPrefix(span, normCmd) {
							return false
						}
						matchedAny = true
					}
				}
			}
			return matchedAny
		}
		return false
	}

	if call.Name == "request_user_input" {
		if !isQuestion || qm == nil {
			return false
		}
		if len(call.Questions) == 0 {
			return true
		}
		idx, err1 := strconv.Atoi(qm[1])
		total, err2 := strconv.Atoi(qm[2])
		if err1 != nil || err2 != nil || idx < 1 || idx > len(call.Questions) || total != len(call.Questions) {
			return false
		}
		lines := strings.Split(subject, "\n")
		qStart := 1
		if qStart >= len(lines) {
			return false
		}
		screenQ := strings.TrimSpace(strings.Join(lines[qStart:], "\n"))
		wantQ := strings.TrimSpace(normalizeCodexMultilineForMatch(call.Questions[idx-1]))
		return screenQ != "" && wantQ != "" && sameWrappedText(screenQ, wantQ)
	}

	if isCodexPatchToolName(call.Name) {
		return isEdits && !isQuestion
	}

	// Other tool calls (e.g. MCP): never bind to an exec command prompt, edits
	// prompt, or request_user_input prompt.
	if isQuestion || isEdits {
		return false
	}
	if screenCmd, _, _ := extractCodexSubjectParts(subject); screenCmd != "" {
		return false
	}
	if call.Name == "" {
		return false
	}
	return strings.Contains(strings.ToLower(subject), strings.ToLower(call.Name))
}
