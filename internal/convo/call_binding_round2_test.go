package convo

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestRound2ClippedTailNeverManufacturesFalseUniqueness(t *testing.T) {
	// Claude: 1 surviving Bash call in a clipped tail (fullFromStart=false, no
	// human turn boundary) whose command ("ls -la") does NOT match the screen
	// ("pwd") must return InstanceAmbiguous instead of blindly binding.
	claudeLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_clipped_b","name":"Bash","input":{"command":"ls -la"}}]}}` + "\n"
	pwdScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"",
		"  pwd",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel · Tab to amend",
	}, "\n")

	mClip, _, tcClip := ResolveClaudeCallV2WithMeta([]byte(claudeLog), pwdScreen, "", false)
	if tcClip {
		t.Fatalf("expected turnComplete=false on clipped Claude tail without human boundary")
	}
	if mClip.Status != InstanceAmbiguous {
		t.Fatalf("clipped Claude tail with mismatched screen must fail closed as InstanceAmbiguous, got %+v", mClip)
	}

	// Same call with a human turn boundary before it -> turnComplete=true,
	// binds directly without wrap-matching even when preview is elided.
	claudeWithTurn := `{"type":"user","message":{"content":"please check files"}}` + "\n" + claudeLog
	mTurn, _, tcTurn := ResolveClaudeCallV2WithMeta([]byte(claudeWithTurn), pwdScreen, "", false)
	if !tcTurn || mTurn.Status != InstanceOK || mTurn.ID != "toolu_clipped_b" {
		t.Fatalf("complete Claude turn must bind uniquely, got match=%+v turnComplete=%v", mTurn, tcTurn)
	}

	// Codex: clipped tail without task_started/session_meta and mismatched screen -> InstanceAmbiguous.
	ts := time.Now().UTC().Format(time.RFC3339)
	codexClipped := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_clipped_b","name":"exec_command","arguments":"{\"cmd\":\"ls -la\"}"}}`+"\n", ts)
	codexScreen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ pwd",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	cxClip, _, cxTC := ResolveCodexCallV2WithMeta([]byte(codexClipped), codexScreen, false)
	if cxTC {
		t.Fatalf("expected turnComplete=false on clipped Codex tail without turn boundary")
	}
	if cxClip.Status != InstanceAmbiguous {
		t.Fatalf("clipped Codex tail with mismatched screen must return InstanceAmbiguous, got %+v", cxClip)
	}

	codexWithTurn := fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"task_started","turn_id":"turn_1"}}`+"\n", ts) + codexClipped
	cxTurn, _, cxTC2 := ResolveCodexCallV2WithMeta([]byte(codexWithTurn), codexScreen, false)
	if !cxTC2 || cxTurn.Status != InstanceOK || cxTurn.CallID != "call_clipped_b" {
		t.Fatalf("complete Codex turn must bind uniquely, got match=%+v turnComplete=%v", cxTurn, cxTC2)
	}
}

func TestRound2TopClippedClaudeDialogRefusesMainSessionBinding(t *testing.T) {
	// Top-clipped Claude permission dialog (e.g. a released subagent's header
	// scrolled off above "↑ 4 more lines"): must NEVER bind to a main-session tool_use.
	topClippedScreen := strings.Join([]string{
		"  pwd",
		"  ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"↑ 4 more lines",
		"Esc to cancel · Tab to amend",
	}, "\n")
	mainLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_main_bash","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"

	rd := CheckDialogReady("claude", topClippedScreen)
	if rd.Semantic != nil && !rd.Semantic.TopClipped {
		t.Fatalf("fixture should parse as TopClipped=true, got %+v", rd.Semantic)
	}
	if ClaudeToolCompatibleWithDialog("Bash", rd) {
		t.Fatalf("top-clipped Claude dialog must never be compatible with main-session Bash tool")
	}
	m, _ := ResolveClaudeCallV2([]byte(mainLog), topClippedScreen, "")
	if m.Status != InstanceNotFound {
		t.Fatalf("top-clipped Claude dialog must refuse main-session binding, got %+v", m)
	}
}

func TestRound2CodexStrictPositiveAllowlistRejectsPlanAndUnknownMenus(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339)
	pendingExec := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_exec_1","name":"exec_command","arguments":"{\"cmd\":\"echo step1\"}"}}`+"\n", ts)

	// Plan confirmation whose body happens to start with "$ " and ends with "Implement this plan?".
	planWithDollar := strings.Join([]string{
		"$ echo step1",
		"Implement this plan?",
		"",
		"› 1. Yes, implement this plan",
		"  2. No, stay in Plan mode",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	rdPlan := CheckDialogReady("codex", planWithDollar)
	if !rdPlan.Ready {
		t.Fatalf("expected plan dialog ready, got %+v", rdPlan)
	}
	if got := ClassifyDialogKind("codex", rdPlan); got != V2DialogNonTool {
		t.Fatalf("plan ending with Implement this plan? must classify as V2DialogNonTool, got %q", got)
	}
	if m, _ := ResolveCodexCallV2([]byte(pendingExec), planWithDollar); m.Status != InstanceNotFound {
		t.Fatalf("plan dialog must not bind to pending exec_command, got %+v", m)
	}

	// Unknown Codex menu must fail closed to V2DialogNonTool (never V2DialogPermission).
	unknownMenu := strings.Join([]string{
		"Choose your preferred workspace mode:",
		"",
		"› 1. Standard",
		"  2. Minimal",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	rdUnk := CheckDialogReady("codex", unknownMenu)
	if rdUnk.Ready {
		if got := ClassifyDialogKind("codex", rdUnk); got != V2DialogNonTool {
			t.Fatalf("unknown Codex menu must fail closed to V2DialogNonTool, got %q", got)
		}
		if m, _ := ResolveCodexCallV2([]byte(pendingExec), unknownMenu); m.Status != InstanceNotFound {
			t.Fatalf("unknown Codex menu must not bind to pending exec_command, got %+v", m)
		}
	}

	// Legitimate positive headers still classify as V2DialogPermission.
	allowHeader := strings.Join([]string{
		"Would you like to allow access to mcp-server?",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	rdAllow := CheckDialogReady("codex", allowHeader)
	if !rdAllow.Ready || ClassifyDialogKind("codex", rdAllow) != V2DialogPermission {
		t.Fatalf("positive Codex allow header should classify as V2DialogPermission, got rd=%+v kind=%q", rdAllow, ClassifyDialogKind("codex", rdAllow))
	}
}

func TestRound2DialogStepKeySpaceTargetAndDuplicateLabelNumbers(t *testing.T) {
	// 1. Multi-question Codex step keys differ between Q1 and Q2 even with identical options.
	q1 := strings.Join([]string{
		"Questions 1/2 (2 unanswered)",
		"Enable caching?",
		"",
		"› 1. Yes",
		"  2. No",
		"",
		"tab to add notes | enter to submit answer",
	}, "\n")
	q2 := strings.Join([]string{
		"Questions 2/2 (1 unanswered)",
		"Enable telemetry?",
		"",
		"› 1. Yes",
		"  2. No",
		"",
		"tab to add notes | enter to submit answer",
	}, "\n")
	rd1 := CheckDialogReady("codex", q1)
	rd2 := CheckDialogReady("codex", q2)
	k1 := DialogStepKey("codex", rd1)
	k2 := DialogStepKey("codex", rd2)
	if k1 == "" || k2 == "" || k1 == k2 {
		t.Fatalf("distinct Codex question steps must produce distinct non-empty DialogStepKey: k1=%q k2=%q", k1, k2)
	}

	// 2. Space toggle target resolution and verification.
	multiScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ☐ Features  ✔ Submit  →",
		"Pick features:",
		"❯ 1. [ ] Alpha",
		"  2. [ ] Beta",
		"  Submit",
		"Space to toggle · Enter to select · Esc to cancel",
	}, "\n")
	rdMulti := CheckDialogReady("claude", multiScreen)
	tgt, err := ResolveDialogSpaceTarget("claude", rdMulti, []string{"Down", "Space"}, "")
	if err != nil || !strings.Contains(tgt, "Beta") {
		t.Fatalf("ResolveDialogSpaceTarget(Down, Space) = (%q, %v), want Beta target", tgt, err)
	}
	if err := VerifyDialogSpaceTarget("claude", rdMulti, tgt); err == nil {
		t.Fatalf("VerifyDialogSpaceTarget must reject when cursor is still on Alpha instead of Beta")
	}
	multiMoved := strings.Replace(strings.Replace(multiScreen, "❯ 1. [ ] Alpha", "  1. [ ] Alpha", 1), "  2. [ ] Beta", "❯ 2. [ ] Beta", 1)
	if err := VerifyDialogSpaceTarget("claude", CheckDialogReady("claude", multiMoved), tgt); err != nil {
		t.Fatalf("VerifyDialogSpaceTarget should pass after cursor moved to Beta, got %v", err)
	}

	// 3. Duplicate-label option numbers must never cross-match ("1. Same" != "2. Same").
	dupScreen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ echo hi",
		"",
		"  1. Same",
		"› 2. Same",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	rdDup := CheckDialogReady("codex", dupScreen)
	if err := VerifyDialogEnterTarget("codex", rdDup, "1. Same"); err == nil {
		t.Fatalf("VerifyDialogEnterTarget must reject 1. Same when cursor is on 2. Same")
	}
	if err := VerifyDialogEnterTarget("codex", rdDup, "2. Same"); err != nil {
		t.Fatalf("VerifyDialogEnterTarget should accept exact 2. Same, got %v", err)
	}
}

func TestRound2IsDialogFinalSubmitAction(t *testing.T) {
	// Codex Q1/2 is intermediate -> false; Q2/2 is final -> true.
	q1 := strings.Join([]string{
		"Questions 1/2 (2 unanswered)",
		"First?",
		"",
		"› 1. Yes",
		"  2. No",
		"",
		"tab to add notes | enter to submit answer",
	}, "\n")
	q2 := strings.Replace(q1, "Questions 1/2 (2 unanswered)", "Questions 2/2 (1 unanswered)", 1)
	if IsDialogFinalSubmitAction("codex", CheckDialogReady("codex", q1), []string{"enter"}, "") {
		t.Fatalf("Codex Q1/2 Enter must NOT be treated as final submit")
	}
	if !IsDialogFinalSubmitAction("codex", CheckDialogReady("codex", q2), []string{"enter"}, "") {
		t.Fatalf("Codex Q2/2 Enter must be treated as final submit")
	}

	// Multi-select Claude: Space, digit, or Enter on checkbox row -> false; Enter on Submit -> true.
	multiScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ☐ Features  ✔ Submit  →",
		"Pick features:",
		"❯ 1. [ ] Alpha",
		"  2. [ ] Beta",
		"  Submit",
		"Space to toggle · Enter to select · Esc to cancel",
	}, "\n")
	rdMulti := CheckDialogReady("claude", multiScreen)
	if IsDialogFinalSubmitAction("claude", rdMulti, []string{"Space"}, "") {
		t.Fatalf("Space toggle must not be final submit")
	}
	if IsDialogFinalSubmitAction("claude", rdMulti, []string{"1"}, "") {
		t.Fatalf("Multi-select digit toggle must not be final submit")
	}
	if IsDialogFinalSubmitAction("claude", rdMulti, []string{"Enter"}, "") {
		t.Fatalf("Multi-select Enter on checkbox row must not be final submit")
	}
	if !IsDialogFinalSubmitAction("claude", rdMulti, []string{"Down", "Down", "Enter"}, "") {
		t.Fatalf("Multi-select Enter on Submit row must be final submit")
	}

	// Multi-tab Claude (2 tabs): answering tab 1 -> false; single-tab Claude -> true.
	twoTab := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ☐ Mode  ☐ Region  ✔ Submit  →",
		"Which mode?",
		"❯ 1. Fast",
		"  2. Safe",
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel",
	}, "\n")
	if IsDialogFinalSubmitAction("claude", CheckDialogReady("claude", twoTab), []string{"1"}, "") {
		t.Fatalf("2-tab Claude Q1 digit must not be final submit")
	}
	oneTab := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ☐ Mode  ✔ Submit  →",
		"Which mode?",
		"❯ 1. Fast",
		"  2. Safe",
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel",
	}, "\n")
	if !IsDialogFinalSubmitAction("claude", CheckDialogReady("claude", oneTab), []string{"1"}, "") {
		t.Fatalf("1-tab single-select Claude Q1 digit must be final submit")
	}

	// P1-5: Custom text on a Claude multi-select dialog only fills the option
	// row and must NOT be treated as a final submit.
	if IsDialogFinalSubmitAction("claude", rdMulti, nil, "custom item") {
		t.Fatalf("custom text on Claude multi-select must NOT be treated as final submit")
	}
}

func TestRound3ResolveTargetV2DuplicateLabelsAndCheckedReviewStepKey(t *testing.T) {
	// P0-A: ResolveDialogEnterTargetV2 & ResolveDialogDigitTargetV2 must reject
	// explicit number mismatch and ambiguous duplicate labels.
	dupScreen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ echo hi",
		"",
		"  1. Same",
		"› 2. Same",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	rdDup := CheckDialogReady("codex", dupScreen)
	if _, err := ResolveDialogEnterTargetV2("codex", rdDup, []string{"enter"}, "1. Same"); err == nil {
		t.Fatalf("ResolveDialogEnterTargetV2 must reject 1. Same when cursor is on 2. Same")
	}
	if _, err := ResolveDialogEnterTargetV2("codex", rdDup, []string{"enter"}, "Same"); err == nil {
		t.Fatalf("ResolveDialogEnterTargetV2 must reject unnumbered duplicate label Same")
	}
	if tgt, err := ResolveDialogEnterTargetV2("codex", rdDup, []string{"enter"}, "2. Same"); err != nil || tgt != "2. Same" {
		t.Fatalf("ResolveDialogEnterTargetV2(2. Same) = (%q, %v), want (2. Same, nil)", tgt, err)
	}
	if _, err := ResolveDialogDigitTargetV2("codex", rdDup, []string{"2"}, "1. Same"); err == nil {
		t.Fatalf("ResolveDialogDigitTargetV2(2, 1. Same) must reject mismatched number")
	}

	// P0-C: Claude DialogStepKey must change when CheckedSet changes or ReviewSummary changes.
	checked2 := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ☐ Features  ✔ Submit  →",
		"Pick features:",
		"  1. [ ] Alpha",
		"  2. [✔] Beta",
		"❯ Submit",
		"Space to toggle · Enter to select · Esc to cancel",
	}, "\n")
	checked12 := strings.Replace(checked2, "1. [ ] Alpha", "1. [✔] Alpha", 1)
	sk2 := DialogStepKey("claude", CheckDialogReady("claude", checked2))
	sk12 := DialogStepKey("claude", CheckDialogReady("claude", checked12))
	if sk2 == "" || sk12 == "" || sk2 == sk12 {
		t.Fatalf("Claude multi-select DialogStepKey must reflect CheckedSet changes: sk2=%q sk12=%q", sk2, sk12)
	}

	rev1 := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ✔ Mode  ✔ Submit  →",
		"Review your answers",
		"  • Which mode?",
		"    → Fast",
		"Ready to submit your answers?",
		"❯ 1. Submit answers",
		"  2. Cancel",
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel",
	}, "\n")
	revDiff := strings.Replace(rev1, "→ Fast", "→ Safe", 1)
	sr1 := DialogStepKey("claude", CheckDialogReady("claude", rev1))
	sr2 := DialogStepKey("claude", CheckDialogReady("claude", revDiff))
	if sr1 == "" || sr2 == "" || sr1 == sr2 {
		t.Fatalf("Claude Review DialogStepKey must reflect edited ReviewSummary answers: sr1=%q sr2=%q", sr1, sr2)
	}
}

func TestRound3ClippedCodexApplyPatchVerifiesFilePath(t *testing.T) {
	// P0-D: On >4 MiB clipped window (!turnComplete), apply_patch for b.go must
	// NOT bind to an edits prompt showing a.go -> returns InstanceAmbiguous.
	ts := time.Now().UTC().Format(time.RFC3339)
	patchBLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_patch_b","name":"apply_patch","input":"*** Begin Patch\n*** Update File: pkg/b.go\n@@\n-old\n+new\n*** End Patch"}}`+"\n", ts)
	patchALog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_patch_a","name":"apply_patch","input":"*** Begin Patch\n*** Update File: pkg/a.go\n@@\n-old\n+new\n*** End Patch"}}`+"\n", ts)
	screenA := strings.Join([]string{
		"Would you like to make the following edits?",
		"",
		"diff --git a/pkg/a.go b/pkg/a.go",
		"--- a/pkg/a.go",
		"+++ b/pkg/a.go",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")

	mB, _, tcB := ResolveCodexCallV2WithMeta([]byte(patchBLog), screenA, false)
	if tcB || mB.Status != InstanceAmbiguous {
		t.Fatalf("clipped apply_patch(b.go) against screen(a.go) must return InstanceAmbiguous, got match=%+v tc=%v", mB, tcB)
	}
	mA, _, _ := ResolveCodexCallV2WithMeta([]byte(patchALog), screenA, false)
	if mA.Status != InstanceOK || mA.CallID != "call_patch_a" {
		t.Fatalf("clipped apply_patch(a.go) matching screen(a.go) should bind, got %+v", mA)
	}
}

func TestRound3TopClippedAskAndCodexQuestionMCPClassification(t *testing.T) {
	// P0-F: Top-clipped Claude AskUserQuestion without visible top rule/tab bar
	// must set TopClipped=true and refuse main-session AskUserQuestion binding.
	clippedAsk := strings.Join([]string{
		"Which environment should we deploy to?",
		"❯ 1. Staging",
		"  2. Production",
		"  3. Type something.",
		"Enter to select · Esc to cancel",
	}, "\n")
	askLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_ask_main","name":"AskUserQuestion","input":{"questions":[{"header":"Env","question":"Which environment should we deploy to?","options":[{"label":"Staging"},{"label":"Production"}]}]}}]}}` + "\n"
	rdClipAsk := CheckDialogReady("claude", clippedAsk)
	if rdClipAsk.Semantic == nil || !rdClipAsk.Semantic.TopClipped {
		t.Fatalf("AskUserQuestion lacking top border/tab bar must set TopClipped=true, got %+v", rdClipAsk.Semantic)
	}
	if m, _ := ResolveClaudeCallV2([]byte(askLog), clippedAsk, ""); m.Status != InstanceNotFound {
		t.Fatalf("top-clipped AskUserQuestion must refuse main-session binding, got %+v", m)
	}

	// P1-5: Questions 1/1 whose question text says "Implement this plan?" MUST
	// classify as V2DialogQuestion (not V2DialogNonTool).
	qPlanText := strings.Join([]string{
		"Questions 1/1 (1 unanswered)",
		"Implement this plan?",
		"",
		"› 1. Yes",
		"  2. No",
		"",
		"tab to add notes | enter to submit answer",
	}, "\n")
	rdQPlan := CheckDialogReady("codex", qPlanText)
	if got := ClassifyDialogKind("codex", rdQPlan); got != V2DialogQuestion {
		t.Fatalf("Questions 1/1 asking 'Implement this plan?' must classify as V2DialogQuestion, got %q", got)
	}

	// P1-5: Generic MCP approval header matches MCP tools, NOT exec_command.
	mcpAllow := strings.Join([]string{
		"Would you like to allow access to mcp-server?",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	rdMCP := CheckDialogReady("codex", mcpAllow)
	if CodexToolCompatibleWithDialog("exec_command", rdMCP) {
		t.Fatalf("MCP approval header must NOT be compatible with exec_command")
	}
	if !CodexToolCompatibleWithDialog("mcp__github__list_issues", rdMCP) {
		t.Fatalf("MCP approval header should be compatible with MCP tool call")
	}
}

func TestRound4CodexPatchPathBoundaryMatch(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339)

	// Root-level patch modifies "a.go", while clipped (>4 MiB) screen shows "pkg/a.go".
	// Must NOT match across a directory boundary -> InstanceAmbiguous.
	rootPatchLog := fmt.Sprintf(
		`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_root_a","name":"apply_patch","input":"*** Begin Patch\n*** Update File: a.go\n@@\n-old\n+new\n*** End Patch"}}`+"\n",
		ts,
	)

	pkgDiffScreen := strings.Join([]string{
		"Would you like to make the following edits?",
		"",
		"diff --git a/pkg/a.go b/pkg/a.go",
		"--- a/pkg/a.go",
		"+++ b/pkg/a.go",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No, and tell Codex what to do differently (esc)",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	if res, _, _ := ResolveCodexCallV2WithMeta([]byte(rootPatchLog), pkgDiffScreen, false); res.Status != InstanceAmbiguous {
		t.Fatalf("root a.go must NOT match diff header pkg/a.go when !turnComplete: got %+v, want InstanceAmbiguous", res)
	}

	pkgPlainScreen := strings.Join([]string{
		"Would you like to make the following edits?",
		"",
		"  pkg/a.go (+1 -1)",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No, and tell Codex what to do differently (esc)",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	if res, _, _ := ResolveCodexCallV2WithMeta([]byte(rootPatchLog), pkgPlainScreen, false); res.Status != InstanceAmbiguous {
		t.Fatalf("root a.go must NOT match plain path pkg/a.go when !turnComplete: got %+v, want InstanceAmbiguous", res)
	}

	rootDiffScreen := strings.Join([]string{
		"Would you like to make the following edits?",
		"",
		"diff --git a/a.go b/a.go",
		"--- a/a.go",
		"+++ b/a.go",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No, and tell Codex what to do differently (esc)",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	if res, _, _ := ResolveCodexCallV2WithMeta([]byte(rootPatchLog), rootDiffScreen, false); res.Status != InstanceOK || res.CallID != "call_root_a" {
		t.Fatalf("root a.go must match diff header a.go when !turnComplete: got %+v", res)
	}

	absPatchLog := fmt.Sprintf(
		`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_abs_pkg_a","name":"apply_patch","input":"*** Begin Patch\n*** Update File: /work/repo/pkg/a.go\n@@\n-old\n+new\n*** End Patch"}}`+"\n",
		ts,
	)
	if res, _, _ := ResolveCodexCallV2WithMeta([]byte(absPatchLog), pkgDiffScreen, false); res.Status != InstanceOK || res.CallID != "call_abs_pkg_a" {
		t.Fatalf("absolute /work/repo/pkg/a.go must match diff header pkg/a.go when !turnComplete: got %+v", res)
	}
}
