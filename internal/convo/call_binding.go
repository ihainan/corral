package convo

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// V2DialogKind classifies a ready terminal dialog for v2 call-ID binding.
type V2DialogKind string

const (
	V2DialogUnknown    V2DialogKind = ""
	V2DialogPermission V2DialogKind = "permission"
	V2DialogQuestion   V2DialogKind = "question"
	V2DialogPlan       V2DialogKind = "plan"
	V2DialogNonTool    V2DialogKind = "non_tool"
)

func subjectHeaderAndTail(subject string) (firstTrim, headerPair, lastTrim string) {
	lines := strings.Split(subject, "\n")
	var secondTrim string
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if firstTrim == "" {
			firstTrim = t
		} else if secondTrim == "" {
			secondTrim = t
		}
		lastTrim = t
	}
	headerPair = firstTrim
	if secondTrim != "" {
		headerPair += " " + secondTrim
	}
	return firstTrim, headerPair, lastTrim
}

func isCodexEditsHeader(firstTrim, headerPair string) bool {
	return codexEditsHeaderRe.MatchString(firstTrim) || codexEditsHeaderRe.MatchString(headerPair)
}

func isCodexRunHeader(firstTrim, headerPair string) bool {
	return codexRunApprovalHeaderRe.MatchString(firstTrim) || codexRunApprovalHeaderRe.MatchString(headerPair)
}

func isCodexPositiveApprovalHeader(firstTrim, headerPair string) bool {
	return isCodexRunHeader(firstTrim, headerPair) ||
		isCodexEditsHeader(firstTrim, headerPair) ||
		codexApprovalHeaderRe.MatchString(firstTrim) ||
		codexApprovalHeaderRe.MatchString(headerPair)
}

// ClassifyDialogKind classifies a ready DialogReadiness result into a coarse
// dialog kind used to verify compatibility with a pending tool call in the
// session log. For Codex, this is a strict positive allowlist: explicit
// Questions X/Y headers classify as V2DialogQuestion; explicit tool-approval
// headers classify as V2DialogPermission; non-tool prompts (folder trust, plan
// confirmation, update, login) and unknown menus fail closed to V2DialogNonTool.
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
		firstTrim, headerPair, lastTrim := subjectHeaderAndTail(subject)
		// Check explicit Codex Questions X/Y header first so a legitimate
		// request_user_input question whose text happens to say "Implement this
		// plan?" is classified as V2DialogQuestion rather than V2DialogNonTool.
		if codexQuestionSubjRe.FindStringSubmatch(firstTrim) != nil {
			return V2DialogQuestion
		}
		isApproval := isCodexPositiveApprovalHeader(firstTrim, headerPair)
		// A trailing non-tool prompt line (e.g. "Implement this plan?" below a
		// plan body that happens to start with "$ ...") is always non-tool.
		if lastTrim != "" && codexNonToolSubjectRe.MatchString(lastTrim) {
			return V2DialogNonTool
		}
		if isApproval {
			return V2DialogPermission
		}
		if codexNonToolSubjectRe.MatchString(subject) {
			return V2DialogNonTool
		}
		return V2DialogNonTool

	case "claude":
		if rd.Semantic == nil || rd.Semantic.TopClipped {
			return V2DialogNonTool
		}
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

	case "opencode":
		if rd.Menu.Kind == "opencode_horizontal" {
			return V2DialogPermission
		}
		if ocPermHeaderRe.MatchString(rd.Menu.Subject) {
			return V2DialogPermission
		}
		actionHits := 0
		for _, opt := range rd.Menu.Options {
			if ocActionLabelRe.MatchString(normMenuText(opt.Label)) {
				actionHits++
			}
		}
		if actionHits >= 2 {
			return V2DialogPermission
		}
		return V2DialogQuestion

	case "agy":
		return classifyAgyDialogKind(rd)

	default:
		return V2DialogUnknown
	}
}

// ClaudeToolCompatibleWithDialog reports whether a main-session Claude Code
// tool_use name is compatible with the ready dialog currently rendered on
// screen. Released subagent dialogs ("· from the <type> agent") and
// top-clipped prompts (where a subagent header may have scrolled off) are
// NEVER compatible with main-session tool calls.
func ClaudeToolCompatibleWithDialog(toolName string, rd DialogReadiness) bool {
	if !rd.Ready || rd.Menu == nil || rd.Semantic == nil {
		return false
	}
	if rd.Semantic.TopClipped || strings.TrimSpace(rd.Semantic.AgentType) != "" {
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
		if strings.TrimSpace(rd.Semantic.ToolName) != "" {
			return claudeToolMatchesPrompt(toolName, PromptKindClaudePermission, rd.Semantic.ToolName)
		}
		return true
	default:
		return false
	}
}

// CodexToolCompatibleWithDialog reports whether a pending Codex tool/function
// call name is compatible with the ready dialog currently rendered on screen.
// Non-tool dialogs (folder trust, update, relogin, plan confirmation, unknown
// menus) return false for every tool call. Run-command approvals bind only to
// exec tools, edit approvals bind only to patch tools, and generic/MCP
// approvals bind only to non-exec/non-patch MCP/other tools.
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
	firstTrim, headerPair, _ := subjectHeaderAndTail(rd.Menu.Subject)
	isRunApproval := isCodexRunHeader(firstTrim, headerPair)
	isEdits := isCodexEditsHeader(firstTrim, headerPair)

	if isEdits {
		return isCodexPatchToolName(name)
	}
	if isCodexPatchToolName(name) {
		return false
	}
	if isRunApproval {
		return isCodexExecToolName(name)
	}
	if isCodexExecToolName(name) {
		return false
	}
	return dk == V2DialogPermission
}

var (
	codexScreenDiffGitRe    = regexp.MustCompile(`(?m)^[ \t]*diff --git a/(\S+) b/(\S+)\s*$`)
	codexScreenDiffHeaderRe = regexp.MustCompile(`(?m)^[ \t]*(?:\+\+\+ b/|--- a/|\*\*\*\s+(?:Update File|Add File|Delete File|Move to):)\s*(\S+)\s*$`)
	codexScreenEditVerbRe   = regexp.MustCompile(`(?m)^[ \t]*(?:[•●*-]\s*)?(?:Edited|Created|Deleted|Updated|Added|Modified)\s+(\S+\.\S+|\S+/\S+)`)
)

func normalizePatchMatchPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.Trim(p, `"'`)
	if p == "" || p == "/dev/null" {
		return ""
	}
	p = path.Clean(strings.ReplaceAll(p, `\`, `/`))
	p = strings.TrimPrefix(p, "./")
	if p == "" || p == "." {
		return ""
	}
	return p
}

func patchPathMatchesScreenPath(callPath, screenPath string) bool {
	cp := normalizePatchMatchPath(callPath)
	sp := normalizePatchMatchPath(screenPath)
	if cp == "" || sp == "" {
		return false
	}
	if cp == sp {
		return true
	}
	// Only allow suffix matching when one side is an absolute path and the
	// other is a repo-relative path (never match relative root "a.go" against
	// relative "pkg/a.go").
	cpAbs := strings.HasPrefix(cp, "/")
	spAbs := strings.HasPrefix(sp, "/")
	if cpAbs && !spAbs {
		return strings.HasSuffix(cp, "/"+sp)
	}
	if spAbs && !cpAbs {
		return strings.HasSuffix(sp, "/"+cp)
	}
	return false
}

func isPatchPathBoundaryChar(b byte) bool {
	if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
		return false
	}
	switch b {
	case '/', '_', '-', '.':
		return false
	default:
		return true
	}
}

func tokenAppearsWithPathBoundary(haystack, tok string) bool {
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
		leftOK := start == 0 || isPatchPathBoundaryChar(haystack[start-1])
		rightOK := end == len(haystack) || isPatchPathBoundaryChar(haystack[end])
		if leftOK && rightOK {
			return true
		}
		off = start + 1
	}
	return false
}

func patchPathAppearsInScreen(callPath, normScreen string) bool {
	cp := normalizePatchMatchPath(callPath)
	if cp == "" {
		return false
	}
	if tokenAppearsWithPathBoundary(normScreen, cp) {
		return true
	}
	// If callPath is absolute, allow matching its trailing parent/base segment
	// (e.g. "pkg/a.go") on exact path boundaries when the terminal shows a
	// repo-relative path. Relative paths must match verbatim.
	if strings.HasPrefix(cp, "/") {
		parts := strings.Split(strings.TrimPrefix(cp, "/"), "/")
		if len(parts) >= 2 {
			tail2 := parts[len(parts)-2] + "/" + parts[len(parts)-1]
			if tokenAppearsWithPathBoundary(normScreen, tail2) {
				return true
			}
		}
	}
	return false
}

// CodexPatchCallMatchesScreen verifies that a pending Codex apply_patch /
// write_file / edit_file call's extracted file paths match the concrete edit
// prompt rendered on rawScreen with exact path-segment boundaries. Used when
// !turnComplete (clipped >4 MiB tail) or when disambiguating parallel patches.
func CodexPatchCallMatchesScreen(patchPaths []string, rawScreen string) bool {
	if len(patchPaths) == 0 || strings.TrimSpace(rawScreen) == "" {
		return false
	}
	normScreen := strings.ReplaceAll(rawScreen, `\`, `/`)
	// Extract concrete file paths from diff/edit headers on screen first.
	var screenPaths []string
	seen := make(map[string]struct{})
	addSP := func(s string) {
		sp := normalizePatchMatchPath(s)
		if sp == "" {
			return
		}
		if _, dup := seen[sp]; dup {
			return
		}
		seen[sp] = struct{}{}
		screenPaths = append(screenPaths, sp)
	}
	for _, m := range codexScreenDiffGitRe.FindAllStringSubmatch(normScreen, -1) {
		addSP(m[1])
		addSP(m[2])
	}
	for _, m := range codexScreenDiffHeaderRe.FindAllStringSubmatch(normScreen, -1) {
		addSP(m[1])
	}
	for _, m := range codexScreenEditVerbRe.FindAllStringSubmatch(normScreen, -1) {
		addSP(m[1])
	}
	if len(screenPaths) > 0 {
		for _, sp := range screenPaths {
			ok := false
			for _, cp := range patchPaths {
				if patchPathMatchesScreenPath(cp, sp) {
					ok = true
					break
				}
			}
			if !ok {
				return false
			}
		}
		return true
	}
	for _, p := range patchPaths {
		if patchPathAppearsInScreen(p, normScreen) {
			return true
		}
	}
	return false
}

// ResolveClaudeCallV2 resolves the authoritative verbatim pending Claude Code
// tool_use ID for a ready screen assuming jsonlData covers the active turn
// from its start. Callers reading bounded log tails should call
// ResolveClaudeCallV2WithMeta.
func ResolveClaudeCallV2(jsonlData []byte, rawScreen, joinedScreen string) (ClaudeInstanceMatch, DialogReadiness) {
	m, rd, _ := ResolveClaudeCallV2WithMeta(jsonlData, rawScreen, joinedScreen, true)
	return m, rd
}

// ResolveClaudeCallV2WithMeta resolves the authoritative verbatim pending
// Claude Code tool_use ID for a ready screen and reports whether jsonlData
// covered the start of the active turn (turnComplete).
//
// Fail-closed contract (screenmatch-design-v1.md §2.3):
//   - len(compat) == 0 -> InstanceNotFound
//   - len(compat) >= 2 -> InstanceAmbiguous (never guess via screen-wrap text)
//   - len(compat) == 1 && !turnComplete -> InstanceAmbiguous (clipped tail)
//   - len(compat) == 1 && turnComplete -> InstanceOK
func ResolveClaudeCallV2WithMeta(jsonlData []byte, rawScreen, joinedScreen string, fullFromStart bool) (ClaudeInstanceMatch, DialogReadiness, bool) {
	rd := CheckDialogReady("claude", rawScreen)
	if !rd.Ready {
		return ClaudeInstanceMatch{Status: InstanceNotFound}, rd, true
	}
	if joinedScreen != "" && rd.Semantic != nil {
		if enriched, ok := ParseClaudePromptSemanticWithJoined(rawScreen, joinedScreen); ok && enriched != nil {
			rd.Semantic = enriched
		}
	}
	if rd.Semantic == nil || rd.Semantic.TopClipped || strings.TrimSpace(rd.Semantic.AgentType) != "" {
		return ClaudeInstanceMatch{Status: InstanceNotFound}, rd, true
	}
	pending, _, turnComplete := parseClaudePendingToolUsesWithMeta(jsonlData, true, fullFromStart)
	if len(pending) == 0 {
		return ClaudeInstanceMatch{Status: InstanceNotFound}, rd, turnComplete
	}
	var compat []pendingToolUseItem
	for _, item := range pending {
		if ClaudeToolCompatibleWithDialog(item.name, rd) {
			compat = append(compat, item)
		}
	}
	switch len(compat) {
	case 0:
		return ClaudeInstanceMatch{Status: InstanceNotFound}, rd, turnComplete
	case 1:
		item := compat[0]
		if !turnComplete {
			return ClaudeInstanceMatch{
				Status:     InstanceAmbiguous,
				Candidates: []string{item.id},
			}, rd, false
		}
		return ClaudeInstanceMatch{
			Status:    InstanceOK,
			ID:        item.id,
			ToolName:  item.name,
			ToolInput: item.input,
			CWD:       item.cwd,
			Version:   item.version,
		}, rd, turnComplete
	default:
		ids := make([]string, len(compat))
		for i, c := range compat {
			ids[i] = c.id
		}
		return ClaudeInstanceMatch{
			Status:     InstanceAmbiguous,
			Candidates: ids,
		}, rd, turnComplete
	}
}

// ResolveCodexCallV2 resolves the authoritative verbatim pending Codex call_id
// for a ready screen assuming jsonlData covers the active turn from its start.
func ResolveCodexCallV2(jsonlData []byte, rawScreen string) (CodexInstanceMatch, DialogReadiness) {
	m, rd, _ := ResolveCodexCallV2WithMeta(jsonlData, rawScreen, true)
	return m, rd
}

// ResolveCodexCallV2WithMeta resolves the authoritative verbatim pending Codex
// call_id for a ready screen and reports whether jsonlData covered the active
// turn boundary (turnComplete).
//
// Fail-closed contract (screenmatch-design-v1.md §2.3):
//   - len(compat) == 0 -> InstanceNotFound
//   - len(compat) >= 2 -> InstanceAmbiguous (never guess via screen-wrap text)
//   - len(compat) == 1 && !turnComplete -> for apply_patch/edit calls,
//     CodexPatchCallMatchesScreen must verify exact path-boundary match; for
//     all non-patch calls, fail closed with InstanceAmbiguous.
func ResolveCodexCallV2WithMeta(jsonlData []byte, rawScreen string, fullFromStart bool) (CodexInstanceMatch, DialogReadiness, bool) {
	rd := CheckDialogReady("codex", rawScreen)
	if !rd.Ready {
		return CodexInstanceMatch{Status: InstanceNotFound}, rd, true
	}
	pending, _, turnComplete := parseCodexPendingCallsWithMeta(jsonlData, true, fullFromStart)
	if len(pending) == 0 {
		return CodexInstanceMatch{Status: InstanceNotFound}, rd, turnComplete
	}
	var compat []CodexPendingCall
	for _, call := range pending {
		if CodexToolCompatibleWithDialog(call.Name, rd) {
			compat = append(compat, call)
		}
	}
	switch len(compat) {
	case 0:
		return CodexInstanceMatch{Status: InstanceNotFound}, rd, turnComplete
	case 1:
		c := compat[0]
		cand := CodexInstanceMatch{
			Status:        InstanceOK,
			CallID:        c.CallID,
			Name:          c.Name,
			Cmd:           c.Cmd,
			Justification: c.Justification,
			Workdir:       c.Workdir,
			Questions:     c.Questions,
			PatchPaths:    c.PatchPaths,
		}
		if !turnComplete {
			if !isCodexPatchToolName(c.Name) || !CodexPatchCallMatchesScreen(c.PatchPaths, rawScreen) {
				return CodexInstanceMatch{
					Status:     InstanceAmbiguous,
					Candidates: []string{c.CallID},
				}, rd, false
			}
		}
		return cand, rd, turnComplete
	default:
		cands := make([]string, len(compat))
		for i, c := range compat {
			cands[i] = c.CallID
		}
		return CodexInstanceMatch{
			Status:     InstanceAmbiguous,
			Candidates: cands,
		}, rd, turnComplete
	}
}

// VerifyClaudeCallPendingV2 confirms before sending keys that wantCallID has
// no strict tool_result yet AND resolves uniquely to wantCallID against the
// ready Claude screen.
func VerifyClaudeCallPendingV2(jsonlData []byte, wantCallID, rawScreen, joinedScreen string) (ClaudeInstanceCheck, DialogReadiness) {
	chk, rd, _ := VerifyClaudeCallPendingV2WithMeta(jsonlData, wantCallID, rawScreen, joinedScreen, true)
	return chk, rd
}

// VerifyClaudeCallPendingV2WithMeta behaves like VerifyClaudeCallPendingV2
// while propagating fullFromStart and returning turnComplete.
func VerifyClaudeCallPendingV2WithMeta(jsonlData []byte, wantCallID, rawScreen, joinedScreen string, fullFromStart bool) (ClaudeInstanceCheck, DialogReadiness, bool) {
	if wantCallID == "" {
		return ClaudeInstanceCheck{Status: InstanceNotFound}, CheckDialogReady("claude", rawScreen), true
	}
	if ContainsStrictToolResult(jsonlData, wantCallID) {
		return ClaudeInstanceCheck{Status: InstanceAnswered, WantID: wantCallID}, CheckDialogReady("claude", rawScreen), true
	}
	match, rd, turnComplete := ResolveClaudeCallV2WithMeta(jsonlData, rawScreen, joinedScreen, fullFromStart)
	if !rd.Ready {
		return ClaudeInstanceCheck{Status: InstanceNotFound, WantID: wantCallID}, rd, turnComplete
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
			}, rd, turnComplete
		}
		return ClaudeInstanceCheck{
			Status:    InstanceOK,
			WantID:    wantCallID,
			CurrentID: match.ID,
			ToolName:  match.ToolName,
			ToolInput: match.ToolInput,
			CWD:       match.CWD,
			Version:   match.Version,
		}, rd, turnComplete
	case InstanceAmbiguous:
		return ClaudeInstanceCheck{
			Status:     InstanceAmbiguous,
			WantID:     wantCallID,
			Candidates: match.Candidates,
		}, rd, turnComplete
	default:
		return ClaudeInstanceCheck{
			Status: InstanceNotFound,
			WantID: wantCallID,
		}, rd, turnComplete
	}
}

// VerifyCodexCallPendingV2 confirms before sending keys that wantCallID has
// no terminal output yet AND resolves uniquely to wantCallID against the ready
// Codex screen.
func VerifyCodexCallPendingV2(jsonlData []byte, wantCallID, rawScreen string) (CodexInstanceMatch, DialogReadiness) {
	chk, rd, _ := VerifyCodexCallPendingV2WithMeta(jsonlData, wantCallID, rawScreen, true)
	return chk, rd
}

// VerifyCodexCallPendingV2WithMeta behaves like VerifyCodexCallPendingV2 while
// propagating fullFromStart and returning turnComplete.
func VerifyCodexCallPendingV2WithMeta(jsonlData []byte, wantCallID, rawScreen string, fullFromStart bool) (CodexInstanceMatch, DialogReadiness, bool) {
	if wantCallID == "" {
		return CodexInstanceMatch{Status: InstanceNotFound}, CheckDialogReady("codex", rawScreen), true
	}
	_, completed, _ := parseCodexPendingCallsWithMeta(jsonlData, true, fullFromStart)
	if completed[wantCallID] || HasStrictCodexCallOutput(jsonlData, wantCallID) {
		return CodexInstanceMatch{Status: InstanceAnswered, CallID: wantCallID}, CheckDialogReady("codex", rawScreen), true
	}
	match, rd, turnComplete := ResolveCodexCallV2WithMeta(jsonlData, rawScreen, fullFromStart)
	if !rd.Ready {
		return CodexInstanceMatch{Status: InstanceNotFound}, rd, turnComplete
	}
	switch match.Status {
	case InstanceOK:
		if match.CallID != wantCallID {
			match.Status = InstanceSuperseded
			return match, rd, turnComplete
		}
		return match, rd, turnComplete
	case InstanceAmbiguous:
		return match, rd, turnComplete
	default:
		return CodexInstanceMatch{Status: InstanceNotFound}, rd, turnComplete
	}
}

func collapseStepWhitespace(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// DialogStepKey returns a stable step identifier for multi-step question
// dialogs (AskUserQuestion / request_user_input) so an in-flight reply for
// Question 1 can never land on Question 2 even though both share one call_id.
// For Claude multi-select and Review screens, it also binds the canonical
// CheckedSet and ReviewSummary/ContentHash so out-of-band checkbox toggles or
// edited review answers invalidate stale Submit clicks.
// Returns "" for non-question dialogs.
func DialogStepKey(agent string, rd DialogReadiness) string {
	if !rd.Ready || rd.Menu == nil || ClassifyDialogKind(agent, rd) != V2DialogQuestion {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "claude":
		if rd.Semantic == nil {
			return ""
		}
		var b strings.Builder
		b.WriteString(string(rd.Semantic.Kind))
		if rd.Semantic.HasActiveTab {
			b.WriteString("|tab=")
			b.WriteString(strconv.Itoa(rd.Semantic.ActiveTab))
		}
		if q := collapseStepWhitespace(rd.Semantic.Question); q != "" {
			b.WriteByte('|')
			b.WriteString(q)
		} else if rd.Semantic.Kind == PromptKindClaudeReview {
			b.WriteString("|review")
		}
		if isMultiSelectDialog(rd) || len(rd.Semantic.CheckedSet) > 0 {
			cs := append([]int(nil), rd.Semantic.CheckedSet...)
			slices.Sort(cs)
			b.WriteString("|checked=")
			for i, n := range cs {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteString(strconv.Itoa(n))
			}
		}
		if rd.Semantic.Kind == PromptKindClaudeReview || len(rd.Semantic.ReviewSummary) > 0 {
			b.WriteString("|content=")
			if rd.Semantic.ContentHash != "" {
				b.WriteString(rd.Semantic.ContentHash)
			} else {
				for i, line := range rd.Semantic.ReviewSummary {
					if i > 0 {
						b.WriteByte(';')
					}
					b.WriteString(collapseStepWhitespace(line))
				}
			}
		}
		return b.String()

	case "codex":
		lines := strings.Split(rd.Menu.Subject, "\n")
		var nonEmpty []string
		for _, l := range lines {
			if t := collapseStepWhitespace(l); t != "" {
				nonEmpty = append(nonEmpty, t)
			}
		}
		if len(nonEmpty) == 0 {
			return ""
		}
		var b strings.Builder
		b.WriteString("codex_q")
		if m := codexQuestionSubjRe.FindStringSubmatch(nonEmpty[0]); m != nil {
			b.WriteByte('|')
			b.WriteString(m[1])
			b.WriteByte('/')
			b.WriteString(m[2])
			nonEmpty = nonEmpty[1:]
		}
		if len(nonEmpty) > 0 {
			b.WriteByte('|')
			b.WriteString(strings.Join(nonEmpty, "\n"))
		}
		return b.String()

	case "opencode":
		lines := strings.Split(rd.Menu.Subject, "\n")
		var nonEmpty []string
		for _, l := range lines {
			if t := collapseStepWhitespace(l); t != "" {
				nonEmpty = append(nonEmpty, t)
			}
		}
		if len(nonEmpty) == 0 {
			return ""
		}
		var b strings.Builder
		b.WriteString("opencode_q|")
		b.WriteString(strings.Join(nonEmpty, "\n"))
		if f := collapseStepWhitespace(rd.Menu.Footer); f != "" {
			b.WriteString("|footer=")
			b.WriteString(strings.ToLower(f))
		}
		if isMultiSelectDialog(rd) {
			var cs []int
			for _, o := range rd.Menu.Options {
				if o.Checkbox && o.Checked {
					cs = append(cs, o.Number)
				}
			}
			slices.Sort(cs)
			b.WriteString("|checked=")
			for i, n := range cs {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteString(strconv.Itoa(n))
			}
		}
		return b.String()

	case "agy":
		return agyDialogStepKey(rd)

	default:
		return ""
	}
}

// explicitTargetNumber extracts a leading option number from a canonical target
// (e.g. "2. Allow" -> 2, true; "Allow" -> 0, false).
func explicitTargetNumber(target string) (int, bool) {
	t := strings.TrimSpace(target)
	if idx := strings.IndexByte(t, '\t'); idx >= 0 {
		t = strings.TrimSpace(t[:idx])
	}
	numStr, rest, ok := strings.Cut(t, ". ")
	if !ok || numStr == "" || strings.TrimSpace(rest) == "" {
		return 0, false
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func stripTargetNumberLabel(target string) string {
	t := strings.TrimSpace(target)
	if idx := strings.IndexByte(t, '\t'); idx >= 0 {
		t = strings.TrimSpace(t[:idx])
	}
	if _, rest, ok := strings.Cut(t, ". "); ok {
		return collapseStepWhitespace(rest)
	}
	return collapseStepWhitespace(t)
}

func menuHasDuplicateLabels(menu *ParsedMenu) bool {
	if menu == nil || len(menu.Options) < 2 {
		return false
	}
	seen := make(map[string]struct{}, len(menu.Options))
	for _, opt := range menu.Options {
		lbl := collapseStepWhitespace(opt.Label)
		if lbl == "" {
			lbl = stripTargetNumberLabel(opt.Target)
		}
		if lbl == "" {
			continue
		}
		if _, dup := seen[lbl]; dup {
			return true
		}
		seen[lbl] = struct{}{}
	}
	return false
}

func targetMatchesOptionV2(menu *ParsedMenu, liveOpt MenuOption, wantTarget string, isCodex bool) bool {
	wantNum, wantHasNum := explicitTargetNumber(wantTarget)
	liveNum, liveHasNum := explicitTargetNumber(liveOpt.Target)
	if !liveHasNum && liveOpt.Number > 0 {
		liveNum, liveHasNum = liveOpt.Number, true
	}
	if wantHasNum && liveHasNum && wantNum != liveNum {
		return false
	}
	if isCodex {
		if liveOpt.Target == wantTarget || sameWrappedTarget(wantTarget, liveOpt) {
			return true
		}
	}
	if MenuTargetMatches(liveOpt.Target, wantTarget) {
		return true
	}
	if menuHasDuplicateLabels(menu) {
		return false
	}
	if !strings.ContainsRune(wantTarget, '\t') && !strings.ContainsRune(liveOpt.Target, '\t') && MenuChoiceMatchesTarget(wantTarget, liveOpt.Target) {
		return true
	}
	return false
}

// ResolveDialogEnterTargetV2 resolves the canonical target option on a ready
// clicked dialog for an Enter key sequence while enforcing strict V2 option
// number and duplicate-label matching (never stripping explicit leading numbers
// across differently numbered options or accepting ambiguous duplicate labels).
func ResolveDialogEnterTargetV2(agent string, rd DialogReadiness, keys []string, wantChoice string) (string, error) {
	if !rd.Ready || rd.Menu == nil {
		return "", ErrMenuUnreadable
	}
	if rd.Menu.Selected < 0 || rd.Menu.Selected >= len(rd.Menu.Options) {
		return "", ErrMenuUnreadable
	}
	cur := rd.Menu.Selected
	isHoriz := rd.Menu.Kind == "opencode_horizontal"
	foundEnter := false
	for _, k := range keys {
		switch k {
		case "pause":
			continue
		case "Left", "left":
			if !isHoriz || foundEnter {
				return "", ErrMenuUnreadable
			}
			cur--
		case "Right", "right":
			if !isHoriz || foundEnter {
				return "", ErrMenuUnreadable
			}
			cur++
		case "Up", "up":
			if isHoriz || foundEnter {
				return "", ErrMenuUnreadable
			}
			cur--
		case "Down", "down":
			if isHoriz || foundEnter {
				return "", ErrMenuUnreadable
			}
			cur++
		case "Enter", "enter":
			if foundEnter {
				return "", ErrMenuUnreadable
			}
			foundEnter = true
		default:
			return "", ErrMenuUnreadable
		}
		if cur < 0 || cur >= len(rd.Menu.Options) {
			return "", ErrMenuChanged
		}
	}
	if !foundEnter {
		return "", ErrMenuUnreadable
	}
	opt := rd.Menu.Options[cur]
	if opt.Truncated || strings.TrimSpace(opt.Target) == "" {
		return "", ErrMenuUnreadable
	}
	isCodex := strings.ToLower(strings.TrimSpace(agent)) == "codex"
	wc := strings.TrimSpace(wantChoice)
	if isHoriz && wc == "" {
		return "", ErrMenuUnreadable
	}
	if wc != "" {
		if menuHasDuplicateLabels(rd.Menu) {
			wantNum, hasNum := explicitTargetNumber(wc)
			if !hasNum || (opt.Number > 0 && wantNum != opt.Number) {
				return "", ErrMenuChanged
			}
		}
		if !targetMatchesOptionV2(rd.Menu, opt, wc, isCodex) {
			return "", ErrMenuChanged
		}
	}
	return opt.Target, nil
}

// ResolveDialogDigitTargetV2 resolves the canonical target option on a ready
// clicked dialog for a single digit key ("1"-"9") while enforcing strict V2
// option number and duplicate-label matching.
func ResolveDialogDigitTargetV2(agent string, rd DialogReadiness, keys []string, wantChoice string) (string, error) {
	digit, ok := menuDigitKey(keys)
	if !rd.Ready || rd.Menu == nil || !ok {
		return "", ErrMenuUnreadable
	}
	if strings.EqualFold(strings.TrimSpace(agent), "agy") && (rd.AgyWriteInActive || rd.Menu.Kind == "agy_ask_writein") {
		return "", ErrMenuChanged
	}
	if strings.TrimSpace(wantChoice) == "" {
		return "", ErrMenuUnreadable
	}
	if rd.Menu.Selected < 0 || rd.Menu.Selected >= len(rd.Menu.Options) {
		return "", ErrMenuUnreadable
	}
	if isParsedMenuOwnOption(rd.Menu, rd.Menu.Selected) || rd.Menu.Options[rd.Menu.Selected].IsSubmit {
		return "", ErrMenuChanged
	}
	seen := make(map[int]bool, len(rd.Menu.Options))
	matchedIdx := -1
	for i, opt := range rd.Menu.Options {
		if opt.Number == 0 {
			continue
		}
		if opt.Number < 1 || opt.Number > 9 || seen[opt.Number] {
			return "", ErrMenuUnreadable
		}
		seen[opt.Number] = true
		if opt.Number == digit {
			matchedIdx = i
		}
	}
	if matchedIdx < 0 || rd.Menu.Options[matchedIdx].Truncated || strings.TrimSpace(rd.Menu.Options[matchedIdx].Target) == "" {
		return "", ErrMenuUnreadable
	}
	opt := rd.Menu.Options[matchedIdx]
	isCodex := strings.ToLower(strings.TrimSpace(agent)) == "codex"
	if wc := strings.TrimSpace(wantChoice); wc != "" {
		if menuHasDuplicateLabels(rd.Menu) {
			wantNum, hasNum := explicitTargetNumber(wc)
			if !hasNum || wantNum != digit {
				return "", ErrMenuChanged
			}
		}
		if !targetMatchesOptionV2(rd.Menu, opt, wc, isCodex) {
			return "", ErrMenuChanged
		}
	}
	return opt.Target, nil
}

// ResolveCodexTextFocusTargetV2 extracts the currently focused option target
// on a Codex request_user_input question dialog so custom free-text notes are
// bound strictly to that focused option both before paste and before Enter.
func ResolveCodexTextFocusTargetV2(rd DialogReadiness) (string, error) {
	if !rd.Ready || rd.Menu == nil || ClassifyDialogKind("codex", rd) != V2DialogQuestion {
		return "", ErrMenuUnreadable
	}
	if rd.Menu.Selected < 0 || rd.Menu.Selected >= len(rd.Menu.Options) {
		return "", ErrMenuUnreadable
	}
	opt := rd.Menu.Options[rd.Menu.Selected]
	if opt.Truncated || strings.TrimSpace(opt.Target) == "" {
		return "", ErrMenuUnreadable
	}
	return opt.Target, nil
}

// KeysHaveSpace reports whether keys contains a Space toggle key.
func KeysHaveSpace(keys []string) bool {
	for _, k := range keys {
		if k == "Space" || k == "space" || k == " " {
			return true
		}
	}
	return false
}

// ResolveDialogSpaceTarget computes the intended option target on the clicked
// dialog when a key sequence toggles a checkbox via Space (e.g. ["Down", "Space"]
// or ["Space"]). Refuses out-of-bounds navigation or truncated options.
func ResolveDialogSpaceTarget(agent string, rd DialogReadiness, keys []string, wantChoice string) (string, error) {
	if !rd.Ready || rd.Menu == nil || !KeysHaveSpace(keys) {
		return "", ErrMenuUnreadable
	}
	if rd.Menu.Selected < 0 || rd.Menu.Selected >= len(rd.Menu.Options) {
		return "", ErrMenuUnreadable
	}
	cur := rd.Menu.Selected
	foundSpace := false
	for _, k := range keys {
		switch k {
		case "pause":
			continue
		case "Up", "up":
			if foundSpace {
				return "", ErrMenuUnreadable
			}
			cur--
		case "Down", "down":
			if foundSpace {
				return "", ErrMenuUnreadable
			}
			cur++
		case "Space", "space", " ":
			if foundSpace {
				return "", ErrMenuUnreadable
			}
			foundSpace = true
		default:
			return "", ErrMenuUnreadable
		}
		if cur < 0 || cur >= len(rd.Menu.Options) {
			return "", ErrMenuChanged
		}
	}
	if !foundSpace {
		return "", ErrMenuUnreadable
	}
	opt := rd.Menu.Options[cur]
	if opt.Truncated || strings.TrimSpace(opt.Target) == "" {
		return "", ErrMenuUnreadable
	}
	isCodex := strings.ToLower(strings.TrimSpace(agent)) == "codex"
	if wc := strings.TrimSpace(wantChoice); wc != "" {
		if menuHasDuplicateLabels(rd.Menu) {
			wantNum, hasNum := explicitTargetNumber(wc)
			if !hasNum || (opt.Number > 0 && wantNum != opt.Number) {
				return "", ErrMenuChanged
			}
		}
		if !targetMatchesOptionV2(rd.Menu, opt, wc, isCodex) {
			return "", ErrMenuChanged
		}
	}
	return opt.Target, nil
}

// VerifyDialogSpaceTarget verifies that the currently focused option in a
// ready dialog matches wantTarget right before sending Space.
func VerifyDialogSpaceTarget(agent string, rd DialogReadiness, wantTarget string) error {
	return VerifyDialogEnterTarget(agent, rd, wantTarget)
}

// VerifyDialogEnterTarget verifies that the currently focused option in a
// ready dialog matches wantTarget (non-empty, non-truncated, exact scope and
// option number preserved). Used by the v2 call: send gate right before
// pressing Enter, Space, or Codex custom text paste/Enter.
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
	if targetMatchesOptionV2(rd.Menu, liveOpt, wantTarget, isCodex) {
		return nil
	}
	if !isCodex && rd.Semantic != nil && rd.Semantic.SelectedIndex >= 0 && rd.Semantic.SelectedIndex < len(rd.Semantic.Options) {
		semOpt := rd.Semantic.Options[rd.Semantic.SelectedIndex]
		semAsMenu := MenuOption{
			Target: semOpt.Target,
			Label:  semOpt.Label,
			Number: semOpt.Number,
		}
		if targetMatchesOptionV2(rd.Menu, semAsMenu, wantTarget, false) {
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
	if strings.EqualFold(strings.TrimSpace(agent), "agy") && (rd.AgyWriteInActive || rd.Menu.Kind == "agy_ask_writein") {
		return ErrMenuChanged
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
	if targetMatchesOptionV2(rd.Menu, liveOpt, wantTarget, isCodex) {
		return nil
	}
	if !isCodex && !menuHasDuplicateLabels(rd.Menu) && digitTargetMatchesLiveOption(wantTarget, rd.Menu, matchedIdx) {
		return nil
	}
	return ErrMenuChanged
}

func isMultiSelectDialog(rd DialogReadiness) bool {
	if rd.Menu != nil {
		for _, o := range rd.Menu.Options {
			if o.Checkbox {
				return true
			}
		}
	}
	if rd.Semantic != nil {
		for _, o := range rd.Semantic.Options {
			if o.Checkbox {
				return true
			}
		}
	}
	return false
}

func isIntermediateMultiQuestionStep(agent string, rd DialogReadiness) bool {
	if ClassifyDialogKind(agent, rd) != V2DialogQuestion {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "codex":
		if rd.Menu == nil {
			return false
		}
		firstTrim, _, _ := subjectHeaderAndTail(rd.Menu.Subject)
		if m := codexQuestionSubjRe.FindStringSubmatch(firstTrim); m != nil {
			cur, err1 := strconv.Atoi(m[1])
			total, err2 := strconv.Atoi(m[2])
			if err1 == nil && err2 == nil && cur < total {
				return true
			}
		}
		return false
	case "claude":
		if rd.Semantic == nil {
			return false
		}
		if rd.Semantic.Kind == PromptKindClaudeReview {
			return false
		}
		return len(rd.Semantic.Tabs) > 1
	case "opencode":
		return isOpenCodeIntermediateQuestionStep(rd)
	case "agy":
		return isAgyIntermediateQuestionStep(rd)
	default:
		return false
	}
}

// IsDialogFinalSubmitAction reports whether executing keys/text on rd is a
// terminal submit action that should complete the underlying tool call and
// start post-cursor log receipt polling. Intermediate navigation, Space
// checkbox toggles, multi-select non-submit rows (including custom text on a
// multi-select option row), and non-final steps of a multi-question wizard
// return false so they do not spawn premature receipt polling.
func IsDialogFinalSubmitAction(agent string, rd DialogReadiness, keys []string, text string) bool {
	if !rd.Ready || rd.Menu == nil {
		return false
	}
	if text != "" {
		if ClassifyDialogKind(agent, rd) != V2DialogQuestion {
			return false
		}
		if strings.EqualFold(strings.TrimSpace(agent), "agy") {
			if !(rd.AgyWriteInActive || rd.Menu.Kind == "agy_ask_writein") {
				return false
			}
			return !isIntermediateMultiQuestionStep(agent, rd)
		}
		if isIntermediateMultiQuestionStep(agent, rd) || isMultiSelectDialog(rd) {
			return false
		}
		return true
	}
	if len(keys) == 1 && (keys[0] == "esc" || keys[0] == "Escape") {
		if strings.EqualFold(strings.TrimSpace(agent), "agy") && (rd.AgyWriteInActive || rd.Menu.Kind == "agy_ask_writein") {
			return false
		}
		return true
	}
	hasEnter := false
	for _, k := range keys {
		if k == "Enter" || k == "enter" {
			hasEnter = true
			break
		}
	}
	isDigit := IsMenuDigitKeys(keys)
	if !hasEnter && !isDigit {
		return false
	}
	if isMultiSelectDialog(rd) {
		if isDigit {
			return false
		}
		isAgy := strings.EqualFold(strings.TrimSpace(agent), "agy")
		hasSubmitRow := false
		for _, opt := range rd.Menu.Options {
			if opt.IsSubmit {
				hasSubmitRow = true
				break
			}
		}
		// Walk arrows from rd.Menu.Selected to see if Enter lands on IsSubmit
		// (or for agy 1.6.1 without a dedicated Submit row, any non-Write-in row).
		cur := rd.Menu.Selected
		for _, k := range keys {
			switch k {
			case "Up", "up":
				cur--
			case "Down", "down":
				cur++
			case "Enter", "enter":
				if cur < 0 || cur >= len(rd.Menu.Options) {
					return false
				}
				opt := rd.Menu.Options[cur]
				if opt.IsSubmit {
					return !isIntermediateMultiQuestionStep(agent, rd)
				}
				if isAgy && !hasSubmitRow && !isAgyWriteInLabel(opt.Label) {
					return !isIntermediateMultiQuestionStep(agent, rd)
				}
				return false
			}
		}
		return false
	}
	if strings.EqualFold(strings.TrimSpace(agent), "agy") {
		if isDigit && isAgyWriteInDigitAction(rd, keys) {
			return false
		}
		if hasEnter && ClassifyDialogKind(agent, rd) == V2DialogQuestion {
			cur := rd.Menu.Selected
			for _, k := range keys {
				switch k {
				case "Up", "up":
					cur--
				case "Down", "down":
					cur++
				case "Enter", "enter":
					if cur >= 0 && cur < len(rd.Menu.Options) && isAgyWriteInLabel(rd.Menu.Options[cur].Label) {
						return false
					}
				}
			}
		}
	}
	if isIntermediateMultiQuestionStep(agent, rd) {
		return false
	}
	return true
}
