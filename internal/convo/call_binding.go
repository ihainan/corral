package convo

import "strings"

// V2DialogKind classifies a ready terminal dialog for v2 call-ID binding.
type V2DialogKind string

const (
	V2DialogUnknown    V2DialogKind = ""
	V2DialogPermission V2DialogKind = "permission"
	V2DialogQuestion   V2DialogKind = "question"
	V2DialogPlan       V2DialogKind = "plan"
	V2DialogNonTool    V2DialogKind = "non_tool"
)

// ClassifyDialogKind classifies a ready DialogReadiness result into a coarse
// dialog kind used to verify compatibility with a pending tool call in the
// session log (e.g. rejecting non-tool menus such as folder trust, login, or
// update dialogs when a tool call is pending, or rejecting mismatched
// question vs permission dialogs).
func ClassifyDialogKind(agent string, rd DialogReadiness) V2DialogKind {
	if !rd.Ready || rd.Menu == nil {
		return V2DialogUnknown
	}
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "codex":
		subject := rd.Menu.Subject
		if strings.TrimSpace(subject) == "" {
			return V2DialogUnknown
		}
		firstLine, restAfterFirst, _ := strings.Cut(subject, "\n")
		secondLine, _, _ := strings.Cut(restAfterFirst, "\n")
		firstTrim := strings.TrimSpace(firstLine)
		headerPair := firstTrim
		if s2 := strings.TrimSpace(secondLine); s2 != "" {
			headerPair += " " + s2
		}
		isRunApproval := codexRunApprovalHeaderRe.MatchString(firstTrim) || codexRunApprovalHeaderRe.MatchString(headerPair)
		isEdits := codexEditsHeaderRe.MatchString(subject)
		if isRunApproval || isEdits {
			return V2DialogPermission
		}
		if codexQuestionSubjRe.FindStringSubmatch(firstTrim) != nil {
			return V2DialogQuestion
		}
		if !strings.HasPrefix(firstTrim, "$ ") && codexNonToolSubjectRe.MatchString(subject) {
			return V2DialogNonTool
		}
		return V2DialogPermission

	case "claude":
		if rd.Semantic != nil {
			switch rd.Semantic.Kind {
			case PromptKindClaudeAsk, PromptKindClaudeReview:
				return V2DialogQuestion
			case PromptKindClaudePermission:
				if isClaudePlanHeader(strings.Split(rd.Semantic.RegionText, "\n")) ||
					isClaudePlanHeader(strings.Split(rd.Menu.Subject, "\n")) {
					return V2DialogPlan
				}
				return V2DialogPermission
			default:
				return V2DialogNonTool
			}
		}
		if isClaudePlanHeader(strings.Split(rd.Menu.Subject, "\n")) {
			return V2DialogPlan
		}
		return V2DialogNonTool

	default:
		return V2DialogUnknown
	}
}

// ClaudeToolCompatibleWithDialog reports whether a main-session Claude Code
// tool_use name is compatible with the ready dialog currently rendered on
// screen. Released subagent dialogs ("· from the <type> agent") are NEVER
// compatible with main-session tool calls.
func ClaudeToolCompatibleWithDialog(toolName string, rd DialogReadiness) bool {
	if !rd.Ready || rd.Menu == nil {
		return false
	}
	if rd.Semantic != nil && strings.TrimSpace(rd.Semantic.AgentType) != "" {
		return false
	}
	lt := strings.ToLower(strings.TrimSpace(toolName))
	if lt == "" {
		return false
	}
	switch ClassifyDialogKind("claude", rd) {
	case V2DialogQuestion:
		return lt == "askuserquestion"
	case V2DialogPlan:
		return lt == "exitplanmode"
	case V2DialogPermission:
		if lt == "askuserquestion" || lt == "exitplanmode" {
			return false
		}
		if rd.Semantic != nil && strings.TrimSpace(rd.Semantic.ToolName) != "" {
			return claudeToolMatchesPrompt(toolName, PromptKindClaudePermission, rd.Semantic.ToolName)
		}
		return true
	default:
		return false
	}
}

// CodexToolCompatibleWithDialog reports whether a pending Codex tool/function
// call name is compatible with the ready dialog currently rendered on screen.
// Non-tool dialogs (folder trust, update, relogin, plan confirmation) return
// false for every tool call.
func CodexToolCompatibleWithDialog(toolName string, rd DialogReadiness) bool {
	if !rd.Ready || rd.Menu == nil {
		return false
	}
	dk := ClassifyDialogKind("codex", rd)
	if dk == V2DialogNonTool || dk == V2DialogUnknown {
		return false
	}
	name := strings.TrimSpace(toolName)
	if name == "" {
		return false
	}
	if name == "request_user_input" {
		return dk == V2DialogQuestion
	}
	if dk == V2DialogQuestion {
		return false
	}
	subject := rd.Menu.Subject
	firstLine, restAfterFirst, _ := strings.Cut(subject, "\n")
	secondLine, _, _ := strings.Cut(restAfterFirst, "\n")
	firstTrim := strings.TrimSpace(firstLine)
	headerPair := firstTrim
	if s2 := strings.TrimSpace(secondLine); s2 != "" {
		headerPair += " " + s2
	}
	isRunApproval := codexRunApprovalHeaderRe.MatchString(firstTrim) || codexRunApprovalHeaderRe.MatchString(headerPair)
	isEdits := codexEditsHeaderRe.MatchString(subject)

	if isEdits {
		return isCodexPatchToolName(name)
	}
	if isCodexPatchToolName(name) {
		return false
	}
	if isRunApproval {
		return isCodexExecToolName(name)
	}
	return dk == V2DialogPermission
}

// ResolveClaudeCallV2 resolves the authoritative verbatim pending Claude Code
// tool_use ID for a ready screen:
//   - Requires CheckDialogReady("claude", rawScreen).Ready == true.
//   - Refuses released subagent dialogs (sem.AgentType != "") from binding to
//     main-session tool calls.
//   - When exactly 1 pending call is compatible with the dialog kind/tool,
//     binds directly to its verbatim ID WITHOUT running
//     ClaudeToolInputMatchesPromptVersion line-wrap command simulation.
//   - When >= 2 compatible parallel pending calls exist, disambiguates via
//     ClaudeToolInputMatchesPromptVersion: binds if exactly 1 matches, else
//     returns InstanceAmbiguous.
//   - When 0 compatible pending calls exist, returns InstanceNotFound.
func ResolveClaudeCallV2(jsonlData []byte, rawScreen, joinedScreen string) (ClaudeInstanceMatch, DialogReadiness) {
	rd := CheckDialogReady("claude", rawScreen)
	if !rd.Ready {
		return ClaudeInstanceMatch{Status: InstanceNotFound}, rd
	}
	if joinedScreen != "" && rd.Semantic != nil {
		if enriched, ok := ParseClaudePromptSemanticWithJoined(rawScreen, joinedScreen); ok && enriched != nil {
			rd.Semantic = enriched
		}
	}
	if rd.Semantic != nil && strings.TrimSpace(rd.Semantic.AgentType) != "" {
		return ClaudeInstanceMatch{Status: InstanceNotFound}, rd
	}
	pending, _ := parseClaudePendingToolUsesMode(jsonlData, true)
	if len(pending) == 0 {
		return ClaudeInstanceMatch{Status: InstanceNotFound}, rd
	}
	var compat []pendingToolUseItem
	for _, item := range pending {
		if ClaudeToolCompatibleWithDialog(item.name, rd) {
			compat = append(compat, item)
		}
	}
	switch len(compat) {
	case 0:
		return ClaudeInstanceMatch{Status: InstanceNotFound}, rd
	case 1:
		item := compat[0]
		return ClaudeInstanceMatch{
			Status:    InstanceOK,
			ID:        item.id,
			ToolName:  item.name,
			ToolInput: item.input,
			CWD:       item.cwd,
			Version:   item.version,
		}, rd
	default:
		var matched []pendingToolUseItem
		if rd.Semantic != nil {
			for _, item := range compat {
				if ClaudeToolInputMatchesPromptVersion(item.name, item.input, item.cwd, item.version, rd.Semantic) {
					matched = append(matched, item)
				}
			}
		}
		if len(matched) == 1 {
			item := matched[0]
			return ClaudeInstanceMatch{
				Status:    InstanceOK,
				ID:        item.id,
				ToolName:  item.name,
				ToolInput: item.input,
				CWD:       item.cwd,
				Version:   item.version,
			}, rd
		}
		ids := make([]string, len(compat))
		for i, c := range compat {
			ids[i] = c.id
		}
		return ClaudeInstanceMatch{
			Status:     InstanceAmbiguous,
			Candidates: ids,
		}, rd
	}
}

// ResolveCodexCallV2 resolves the authoritative verbatim pending Codex call_id
// for a ready screen:
//   - Requires CheckDialogReady("codex", rawScreen).Ready == true.
//   - Rejects non-tool dialogs (folder trust, update, relogin, plan menu).
//   - When exactly 1 pending call is compatible with the dialog kind/tool,
//     binds directly to its verbatim call_id WITHOUT running
//     CodexPendingCallMatchesScreen full-command/question wrap matching.
//   - When >= 2 compatible parallel pending calls exist, disambiguates via
//     CodexPendingCallMatchesScreen: binds if exactly 1 matches, else returns
//     InstanceAmbiguous.
//   - When 0 compatible pending calls exist, returns InstanceNotFound.
func ResolveCodexCallV2(jsonlData []byte, rawScreen string) (CodexInstanceMatch, DialogReadiness) {
	rd := CheckDialogReady("codex", rawScreen)
	if !rd.Ready {
		return CodexInstanceMatch{Status: InstanceNotFound}, rd
	}
	pending, _ := parseCodexPendingCallsMode(jsonlData, true)
	if len(pending) == 0 {
		return CodexInstanceMatch{Status: InstanceNotFound}, rd
	}
	var compat []CodexPendingCall
	for _, call := range pending {
		if CodexToolCompatibleWithDialog(call.Name, rd) {
			compat = append(compat, call)
		}
	}
	switch len(compat) {
	case 0:
		return CodexInstanceMatch{Status: InstanceNotFound}, rd
	case 1:
		c := compat[0]
		return CodexInstanceMatch{
			Status:        InstanceOK,
			CallID:        c.CallID,
			Name:          c.Name,
			Cmd:           c.Cmd,
			Justification: c.Justification,
			Workdir:       c.Workdir,
			Questions:     c.Questions,
		}, rd
	default:
		var matched []CodexPendingCall
		for _, c := range compat {
			cand := CodexInstanceMatch{
				Status:        InstanceOK,
				CallID:        c.CallID,
				Name:          c.Name,
				Cmd:           c.Cmd,
				Justification: c.Justification,
				Workdir:       c.Workdir,
				Questions:     c.Questions,
			}
			if CodexPendingCallMatchesScreen(cand, rawScreen) {
				matched = append(matched, c)
			}
		}
		if len(matched) == 1 {
			c := matched[0]
			return CodexInstanceMatch{
				Status:        InstanceOK,
				CallID:        c.CallID,
				Name:          c.Name,
				Cmd:           c.Cmd,
				Justification: c.Justification,
				Workdir:       c.Workdir,
				Questions:     c.Questions,
			}, rd
		}
		cands := make([]string, len(compat))
		for i, c := range compat {
			cands[i] = c.CallID
		}
		return CodexInstanceMatch{
			Status:     InstanceAmbiguous,
			Candidates: cands,
		}, rd
	}
}

// VerifyClaudeCallPendingV2 confirms before sending keys that wantCallID has
// no strict tool_result yet AND resolves uniquely to wantCallID against the
// ready Claude screen.
func VerifyClaudeCallPendingV2(jsonlData []byte, wantCallID, rawScreen, joinedScreen string) (ClaudeInstanceCheck, DialogReadiness) {
	if wantCallID == "" {
		return ClaudeInstanceCheck{Status: InstanceNotFound}, CheckDialogReady("claude", rawScreen)
	}
	if ContainsStrictToolResult(jsonlData, wantCallID) {
		return ClaudeInstanceCheck{Status: InstanceAnswered, WantID: wantCallID}, CheckDialogReady("claude", rawScreen)
	}
	match, rd := ResolveClaudeCallV2(jsonlData, rawScreen, joinedScreen)
	if !rd.Ready {
		return ClaudeInstanceCheck{Status: InstanceNotFound, WantID: wantCallID}, rd
	}
	switch match.Status {
	case InstanceOK:
		if match.ID != wantCallID {
			return ClaudeInstanceCheck{
				Status:    InstanceSuperseded,
				WantID:    wantCallID,
				CurrentID: match.ID,
				ToolName:  match.ToolName,
				ToolInput: match.ToolInput,
				CWD:       match.CWD,
				Version:   match.Version,
			}, rd
		}
		return ClaudeInstanceCheck{
			Status:    InstanceOK,
			WantID:    wantCallID,
			CurrentID: match.ID,
			ToolName:  match.ToolName,
			ToolInput: match.ToolInput,
			CWD:       match.CWD,
			Version:   match.Version,
		}, rd
	case InstanceAmbiguous:
		return ClaudeInstanceCheck{
			Status:     InstanceAmbiguous,
			WantID:     wantCallID,
			Candidates: match.Candidates,
		}, rd
	default:
		return ClaudeInstanceCheck{
			Status: InstanceNotFound,
			WantID: wantCallID,
		}, rd
	}
}

// VerifyCodexCallPendingV2 confirms before sending keys that wantCallID has
// no terminal output yet AND resolves uniquely to wantCallID against the ready
// Codex screen.
func VerifyCodexCallPendingV2(jsonlData []byte, wantCallID, rawScreen string) (CodexInstanceMatch, DialogReadiness) {
	if wantCallID == "" {
		return CodexInstanceMatch{Status: InstanceNotFound}, CheckDialogReady("codex", rawScreen)
	}
	_, completed := parseCodexPendingCallsMode(jsonlData, true)
	if completed[wantCallID] || HasStrictCodexCallOutput(jsonlData, wantCallID) {
		return CodexInstanceMatch{Status: InstanceAnswered, CallID: wantCallID}, CheckDialogReady("codex", rawScreen)
	}
	match, rd := ResolveCodexCallV2(jsonlData, rawScreen)
	if !rd.Ready {
		return CodexInstanceMatch{Status: InstanceNotFound}, rd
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
		return CodexInstanceMatch{Status: InstanceNotFound}, rd
	}
}

func targetMatchesOptionV2(liveOpt MenuOption, wantTarget string, isCodex bool) bool {
	if isCodex {
		if liveOpt.Target == wantTarget || sameWrappedTarget(wantTarget, liveOpt) {
			return true
		}
	}
	if MenuTargetMatches(liveOpt.Target, wantTarget) {
		return true
	}
	if !strings.ContainsRune(wantTarget, '\t') && !strings.ContainsRune(liveOpt.Target, '\t') && MenuChoiceMatchesTarget(wantTarget, liveOpt.Target) {
		return true
	}
	return false
}

// VerifyDialogEnterTarget verifies that the currently focused option in a
// ready dialog matches wantTarget (non-empty, non-truncated, exact scope
// preserved). Used by the v2 call: send gate right before pressing Enter.
func VerifyDialogEnterTarget(agent string, rd DialogReadiness, wantTarget string) error {
	wantTarget = strings.TrimSpace(wantTarget)
	if !rd.Ready || rd.Menu == nil || wantTarget == "" {
		return ErrMenuUnreadable
	}
	if rd.Menu.Selected < 0 || rd.Menu.Selected >= len(rd.Menu.Options) {
		return ErrMenuUnreadable
	}
	liveOpt := rd.Menu.Options[rd.Menu.Selected]
	if liveOpt.Truncated {
		return ErrMenuUnreadable
	}
	isCodex := strings.ToLower(strings.TrimSpace(agent)) == "codex"
	if targetMatchesOptionV2(liveOpt, wantTarget, isCodex) {
		return nil
	}
	if !isCodex && rd.Semantic != nil && rd.Semantic.SelectedIndex >= 0 && rd.Semantic.SelectedIndex < len(rd.Semantic.Options) {
		semOpt := rd.Semantic.Options[rd.Semantic.SelectedIndex]
		if MenuTargetMatches(semOpt.Target, wantTarget) ||
			(!strings.ContainsRune(wantTarget, '\t') && !strings.ContainsRune(semOpt.Target, '\t') && MenuChoiceMatchesTarget(wantTarget, semOpt.Target)) {
			return nil
		}
	}
	return ErrMenuChanged
}

// VerifyDialogDigitTarget verifies that a single digit key ("1"-"9") matches
// a unique, non-truncated printed option in a ready dialog whose target
// matches wantTarget, and that the cursor is not currently on an own-answer
// or submit row.
func VerifyDialogDigitTarget(agent string, rd DialogReadiness, keys []string, wantTarget string) error {
	wantTarget = strings.TrimSpace(wantTarget)
	digit, ok := menuDigitKey(keys)
	if !rd.Ready || rd.Menu == nil || !ok || wantTarget == "" {
		return ErrMenuUnreadable
	}
	if rd.Menu.Selected < 0 || rd.Menu.Selected >= len(rd.Menu.Options) {
		return ErrMenuUnreadable
	}
	if isParsedMenuOwnOption(rd.Menu, rd.Menu.Selected) || rd.Menu.Options[rd.Menu.Selected].IsSubmit {
		return ErrMenuChanged
	}
	seen := make(map[int]bool, len(rd.Menu.Options))
	matchedIdx := -1
	for i, opt := range rd.Menu.Options {
		if opt.Number == 0 {
			continue
		}
		if opt.Number < 1 || opt.Number > 9 || seen[opt.Number] {
			return ErrMenuUnreadable
		}
		seen[opt.Number] = true
		if opt.Number == digit {
			matchedIdx = i
		}
	}
	if matchedIdx < 0 || rd.Menu.Options[matchedIdx].Truncated {
		return ErrMenuUnreadable
	}
	isCodex := strings.ToLower(strings.TrimSpace(agent)) == "codex"
	liveOpt := rd.Menu.Options[matchedIdx]
	if targetMatchesOptionV2(liveOpt, wantTarget, isCodex) {
		return nil
	}
	if !isCodex && digitTargetMatchesLiveOption(wantTarget, rd.Menu, matchedIdx) {
		return nil
	}
	return ErrMenuChanged
}
