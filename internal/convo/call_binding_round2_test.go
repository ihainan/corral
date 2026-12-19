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
}
