package convo

import (
	"strings"
	"testing"
)

const (
	ocTestPermPlain = "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  $ touch perm-probe\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	ocTestAskScreen = "  ┃  Which color should we pick?\n  ┃  ❯ 1. Red\n  ┃    2. Blue\n  ┃    3. Type your own answer\n  ┃\n  ┃  ↑↓ select  enter submit  esc dismiss\n  ┃                                   ~/proj\n"
)

func ocTestPermAnsi(selected string) string {
	return strings.Replace(ocTestPermPlain, selected, "\x1b[7m"+selected+"\x1b[0m", 1)
}

func TestOpenCodeResolveAndVerifyV2(t *testing.T) {
	ansiAllow := ocTestPermAnsi("Allow once")
	verbatimID := "  call_v25/special:id#" + strings.Repeat("x", 140) + "  "

	// 1. Unique pending v25 tool call preserves verbatim CallID (whitespace + >128 chars).
	snapV25 := OpenCodeCallCheckSnapshot{
		Schema:    "v25",
		SessionID: "ses_v25test123",
		Found:     true,
		LastRole:  "assistant",
		Parts: []OpenCodeCallPart{
			{Type: "reasoning", HasText: true},
			{Type: "tool", CallID: "call_prev", Tool: "read", Status: "completed", TimeUpdated: 100},
			{Type: "tool", CallID: verbatimID, Tool: "shell", Status: "running", TimeUpdated: 250, Command: "touch perm-probe", InputSummary: "touch perm-probe"},
		},
	}
	m, rd := ResolveOpenCodeCallV2(snapV25, ansiAllow)
	if !rd.Ready || m.Status != InstanceOK || m.CallID != verbatimID || m.ToolName != "shell" || m.TimeUpdated != 250 {
		t.Fatalf("v25 unique resolve = (%+v, ready=%v), want InstanceOK verbatim CallID", m, rd.Ready)
	}

	// 2. Unique pending v1 question call matches question dialog.
	snapV1Q := OpenCodeCallCheckSnapshot{
		Schema:    "v1",
		SessionID: "ses_v1test1234",
		Found:     true,
		LastRole:  "assistant",
		Parts: []OpenCodeCallPart{
			{Type: "tool", CallID: "call_q_1", Tool: "question", Status: "pending", TimeUpdated: 300, Questions: []string{"Which color should we pick?"}},
		},
	}
	mq, rdq := ResolveOpenCodeCallV2(snapV1Q, ocTestAskScreen)
	if !rdq.Ready || mq.Status != InstanceOK || mq.CallID != "call_q_1" || mq.ToolName != "question" || mq.TimeUpdated != 300 {
		t.Fatalf("v1 question resolve = (%+v, ready=%v), want InstanceOK call_q_1", mq, rdq.Ready)
	}

	// 3. Dialog-kind mismatches fail closed to InstanceNotFound.
	if mm, _ := ResolveOpenCodeCallV2(snapV1Q, ansiAllow); mm.Status != InstanceNotFound {
		t.Fatalf("question tool on permission dialog = %+v, want InstanceNotFound", mm)
	}
	if mm, _ := ResolveOpenCodeCallV2(snapV25, ocTestAskScreen); mm.Status != InstanceNotFound {
		t.Fatalf("shell tool on question dialog = %+v, want InstanceNotFound", mm)
	}

	// 4. 0 active tool parts: user spoke last, text after running tool, step-finish after running tool, aborted, reverted, v20_24.
	zeroCases := []struct {
		name string
		snap OpenCodeCallCheckSnapshot
	}{
		{
			name: "user_spoke_last",
			snap: OpenCodeCallCheckSnapshot{Schema: "v25", SessionID: "ses_1", Found: true, LastRole: "user"},
		},
		{
			name: "assistant_text_followed_stale_running",
			snap: OpenCodeCallCheckSnapshot{
				Schema: "v25", SessionID: "ses_1", Found: true, LastRole: "assistant",
				Parts: []OpenCodeCallPart{
					{Type: "tool", CallID: "call_stale", Tool: "bash", Status: "running", TimeUpdated: 100},
					{Type: "text", HasText: true},
				},
			},
		},
		{
			name: "step_finish_followed_stale_running",
			snap: OpenCodeCallCheckSnapshot{
				Schema: "v1", SessionID: "ses_1", Found: true, LastRole: "assistant",
				Parts: []OpenCodeCallPart{
					{Type: "tool", CallID: "call_stale", Tool: "bash", Status: "running", TimeUpdated: 100},
					{Type: "step-finish"},
				},
			},
		},
		{
			name: "assistant_aborted",
			snap: OpenCodeCallCheckSnapshot{
				Schema: "v25", SessionID: "ses_1", Found: true, LastRole: "assistant", Aborted: true,
				Parts: []OpenCodeCallPart{
					{Type: "tool", CallID: "call_aborted", Tool: "bash", Status: "running", TimeUpdated: 100},
				},
			},
		},
		{
			name: "reverted_part",
			snap: OpenCodeCallCheckSnapshot{
				Schema: "v25", SessionID: "ses_1", Found: true, LastRole: "assistant",
				Parts: []OpenCodeCallPart{
					{Type: "tool", CallID: "call_rev", Tool: "bash", Status: "running", TimeUpdated: 100, Reverted: true},
				},
			},
		},
		{
			name: "v20_24_unsupported",
			snap: OpenCodeCallCheckSnapshot{
				Schema: "v20_24", SessionID: "ses_1", Found: true, LastRole: "assistant",
				Parts: []OpenCodeCallPart{
					{Type: "tool", CallID: "call_22", Tool: "bash", Status: "running", TimeUpdated: 100},
				},
			},
		},
	}
	for _, tc := range zeroCases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := ResolveOpenCodeCallV2(tc.snap, ansiAllow)
			if got.Status != InstanceNotFound {
				t.Fatalf("%s: got %+v, want InstanceNotFound", tc.name, got)
			}
		})
	}

	// 5. >= 2 parallel active calls: ALWAYS fail-closed InstanceAmbiguous (even
	// when commands differ or when one tool is a different dialog kind!).
	snapParallelDistinct := OpenCodeCallCheckSnapshot{
		Schema: "v25", SessionID: "ses_par", Found: true, LastRole: "assistant",
		Parts: []OpenCodeCallPart{
			{Type: "tool", CallID: "call_a", Tool: "shell", Status: "running", TimeUpdated: 100, Command: "echo other"},
			{Type: "tool", CallID: "call_b", Tool: "shell", Status: "running", TimeUpdated: 101, Command: "touch perm-probe"},
		},
	}
	md, _ := ResolveOpenCodeCallV2(snapParallelDistinct, ansiAllow)
	if md.Status != InstanceAmbiguous || len(md.Candidates) != 2 {
		t.Fatalf("parallel distinct calls = %+v, want unconditional InstanceAmbiguous", md)
	}

	// Mixed dialog kinds (1 bash + 1 question) must ALSO fail closed
	// InstanceAmbiguous before dialog-kind filtering!
	snapParallelMixed := OpenCodeCallCheckSnapshot{
		Schema: "v25", SessionID: "ses_par_mix", Found: true, LastRole: "assistant",
		Parts: []OpenCodeCallPart{
			{Type: "tool", CallID: "call_bash", Tool: "bash", Status: "running", TimeUpdated: 100, Command: "touch perm-probe"},
			{Type: "tool", CallID: "call_q", Tool: "question", Status: "running", TimeUpdated: 101},
		},
	}
	mmix, _ := ResolveOpenCodeCallV2(snapParallelMixed, ansiAllow)
	if mmix.Status != InstanceAmbiguous || len(mmix.Candidates) != 2 {
		t.Fatalf("parallel mixed-kind calls = %+v, want unconditional InstanceAmbiguous", mmix)
	}

	snapAmbig := OpenCodeCallCheckSnapshot{
		Schema: "v25", SessionID: "ses_par", Found: true, LastRole: "assistant",
		Parts: []OpenCodeCallPart{
			{Type: "tool", CallID: "call_1", Tool: "shell", Status: "running", TimeUpdated: 100, Command: "touch perm-probe"},
			{Type: "tool", CallID: "call_2", Tool: "shell", Status: "running", TimeUpdated: 101, Command: "touch perm-probe"},
		},
	}
	ma, _ := ResolveOpenCodeCallV2(snapAmbig, ansiAllow)
	if ma.Status != InstanceAmbiguous || len(ma.Candidates) != 2 {
		t.Fatalf("ambiguous parallel calls = %+v, want InstanceAmbiguous with 2 candidates", ma)
	}

	// 6. VerifyOpenCodeCallPendingV2: OK, Answered, Superseded.
	snapV25.Target = &OpenCodePartState{
		Found: true, SessionID: "ses_v25test123", CallID: verbatimID, Tool: "shell", Status: "running", TimeUpdated: 250,
	}
	if chk, _ := VerifyOpenCodeCallPendingV2(snapV25, verbatimID, ansiAllow); chk.Status != InstanceOK || chk.CallID != verbatimID {
		t.Fatalf("VerifyOpenCodeCallPendingV2 OK = %+v", chk)
	}
	// Superseded when screen/tail moved to another call.
	if chk, _ := VerifyOpenCodeCallPendingV2(snapV25, "call_older", ansiAllow); chk.Status != InstanceSuperseded {
		t.Fatalf("VerifyOpenCodeCallPendingV2 superseded = %+v, want InstanceSuperseded", chk)
	}
	// Answered when target row already completed.
	snapAnswered := snapV25
	snapAnswered.Target = &OpenCodePartState{
		Found: true, SessionID: "ses_v25test123", CallID: verbatimID, Tool: "shell", Status: "completed", TimeUpdated: 300,
	}
	if chk, _ := VerifyOpenCodeCallPendingV2(snapAnswered, verbatimID, ansiAllow); chk.Status != InstanceAnswered {
		t.Fatalf("VerifyOpenCodeCallPendingV2 answered = %+v, want InstanceAnswered", chk)
	}
}

func TestOpenCodeDialogHelpersV2(t *testing.T) {
	ansiAllow := ocTestPermAnsi("Allow once")
	rdPerm := CheckDialogReady("opencode", ansiAllow)
	if !rdPerm.Ready || ClassifyDialogKind("opencode", rdPerm) != V2DialogPermission {
		t.Fatalf("perm readiness/kind = (%v, %q)", rdPerm.Ready, ClassifyDialogKind("opencode", rdPerm))
	}
	if DialogStepKey("opencode", rdPerm) != "" {
		t.Fatalf("permission dialog must have empty step key")
	}
	// Horizontal menu requires non-empty wantChoice and supports Left/Right + Enter.
	if _, err := ResolveDialogEnterTargetV2("opencode", rdPerm, []string{"right", "right", "enter"}, ""); err == nil {
		t.Fatal("opencode_horizontal without wantChoice must fail")
	}
	tgt, err := ResolveDialogEnterTargetV2("opencode", rdPerm, []string{"right", "right", "enter"}, "Reject")
	if err != nil || tgt != "Reject" {
		t.Fatalf("ResolveDialogEnterTargetV2 right+right+enter = (%q, %v), want (Reject, nil)", tgt, err)
	}
	if _, err := ResolveDialogEnterTargetV2("opencode", rdPerm, []string{"down", "enter"}, "Always allow"); err == nil {
		t.Fatal("vertical arrow on opencode_horizontal must fail")
	}
	if !IsDialogFinalSubmitAction("opencode", rdPerm, []string{"right", "right", "enter"}, "") {
		t.Fatal("Right+Right+Enter on opencode_horizontal must be final submit")
	}
	if !IsDialogFinalSubmitAction("opencode", rdPerm, []string{"esc"}, "") {
		t.Fatal("Esc on opencode_horizontal must be final submit")
	}

	// Plain screen without ANSI SGR highlight is not ready.
	if rdPlain := CheckDialogReady("opencode", ocTestPermPlain); rdPlain.Ready {
		t.Fatal("plain OpenCode horizontal screen without ANSI SGR highlight must NOT be ready")
	}

	// Question dialog: classified as question, produces stable step key, allows free-text.
	rdAsk := CheckDialogReady("opencode", ocTestAskScreen)
	if !rdAsk.Ready || ClassifyDialogKind("opencode", rdAsk) != V2DialogQuestion {
		t.Fatalf("ask readiness/kind = (%v, %q)", rdAsk.Ready, ClassifyDialogKind("opencode", rdAsk))
	}
	if sk := DialogStepKey("opencode", rdAsk); !strings.Contains(sk, "Which color should we pick?") {
		t.Fatalf("unexpected opencode question step key: %q", sk)
	}
	if !IsDialogFinalSubmitAction("opencode", rdAsk, nil, "Green") {
		t.Fatal("free-text answer on opencode question must be final submit")
	}
}

func TestCheckOpenCodePartOutcome(t *testing.T) {
	sid := "ses_outcome123"
	cid := " call_exact_1 "

	// 1. time_updated <= beforeTimeUpdated ignored.
	if out := CheckOpenCodePartOutcome(OpenCodePartState{
		Found: true, SessionID: sid, CallID: cid, Tool: "shell", Status: "completed", TimeUpdated: 500,
	}, sid, cid, 500); out.Resolved || out.Aborted {
		t.Fatalf("time_updated == before must not resolve: %+v", out)
	}
	if out := CheckOpenCodePartOutcome(OpenCodePartState{
		Found: true, SessionID: sid, CallID: cid, Tool: "shell", Status: "completed", TimeUpdated: 499,
	}, sid, cid, 500); out.Resolved || out.Aborted {
		t.Fatalf("time_updated < before must not resolve: %+v", out)
	}

	// 2. pending / running ignored even when time_updated increased.
	for _, st := range []string{"pending", "running"} {
		if out := CheckOpenCodePartOutcome(OpenCodePartState{
			Found: true, SessionID: sid, CallID: cid, Tool: "shell", Status: st, TimeUpdated: 600,
		}, sid, cid, 500); out.Resolved || out.Aborted {
			t.Fatalf("status=%q must not resolve: %+v", st, out)
		}
	}

	// 3. Verbatim call_id / session_id mismatch ignored (no TrimSpace).
	if out := CheckOpenCodePartOutcome(OpenCodePartState{
		Found: true, SessionID: sid, CallID: strings.TrimSpace(cid), Tool: "shell", Status: "completed", TimeUpdated: 600,
	}, sid, cid, 500); out.Resolved || out.Aborted {
		t.Fatalf("trimmed call_id mismatch must not resolve: %+v", out)
	}
	if out := CheckOpenCodePartOutcome(OpenCodePartState{
		Found: true, SessionID: "ses_other99999", CallID: cid, Tool: "shell", Status: "completed", TimeUpdated: 600,
	}, sid, cid, 500); out.Resolved || out.Aborted {
		t.Fatalf("session_id mismatch must not resolve: %+v", out)
	}

	// 4. Reverted or aborted stops polling without writing receipt.
	if out := CheckOpenCodePartOutcome(OpenCodePartState{
		Found: true, SessionID: sid, CallID: cid, Tool: "shell", Status: "completed", TimeUpdated: 600, Reverted: true,
	}, sid, cid, 500); !out.Aborted || out.Resolved {
		t.Fatalf("reverted row = %+v, want Aborted=true Resolved=false", out)
	}
	if out := CheckOpenCodePartOutcome(OpenCodePartState{
		Found: true, SessionID: sid, CallID: cid, Tool: "shell", Status: "running", TimeUpdated: 600, Aborted: true,
	}, sid, cid, 500); !out.Aborted || out.Resolved {
		t.Fatalf("aborted turn = %+v, want Aborted=true Resolved=false", out)
	}

	// 5. Rejected / denied / dismissed / cancelled by user -> denied.
	for _, errMsg := range []string{
		"The user rejected permission to use this specific tool call.",
		"User rejected",
		"Permission denied by user",
		"Question dismissed by user",
		"Cancelled by user",
		"Canceled by user",
		"rejected",
		"dismissed",
	} {
		out := CheckOpenCodePartOutcome(OpenCodePartState{
			Found: true, SessionID: sid, CallID: cid, Tool: "shell", Status: "error", Error: errMsg, TimeUpdated: 600,
		}, sid, cid, 500)
		if !out.Resolved || out.Verdict != ReceiptVerdictDenied || !out.IsError {
			t.Fatalf("error %q -> %+v, want denied", errMsg, out)
		}
	}

	// 6. Question completed -> answered.
	for _, qTool := range []string{"question", "AskUserQuestion"} {
		out := CheckOpenCodePartOutcome(OpenCodePartState{
			Found: true, SessionID: sid, CallID: cid, Tool: qTool, Status: "completed", TimeUpdated: 600,
		}, sid, cid, 500)
		if !out.Resolved || out.Verdict != ReceiptVerdictAnswered || out.IsError {
			t.Fatalf("question tool %q completed -> %+v, want answered", qTool, out)
		}
	}

	// 7. Non-question completed or non-rejection error (command ran and exited non-zero) -> allowed.
	if out := CheckOpenCodePartOutcome(OpenCodePartState{
		Found: true, SessionID: sid, CallID: cid, Tool: "bash", Status: "completed", TimeUpdated: 600,
	}, sid, cid, 500); !out.Resolved || out.Verdict != ReceiptVerdictAllowed || out.IsError {
		t.Fatalf("bash completed -> %+v, want allowed", out)
	}
	for _, osErr := range []string{
		"Command failed with exit code 1",
		"Permission denied",
		"Access denied",
		"EACCES: permission denied, open /project/results.log",
		"bash: ./deploy.sh: Permission denied",
		"sh: 1: /root/secret: Permission denied",
		"EPERM: operation not permitted, chmod '/etc/hosts'",
	} {
		if IsOpenCodeRejectedResult(osErr) {
			t.Fatalf("OS/command error %q must NOT be classified as user rejection", osErr)
		}
		if out := CheckOpenCodePartOutcome(OpenCodePartState{
			Found: true, SessionID: sid, CallID: cid, Tool: "bash", Status: "error", Error: osErr, TimeUpdated: 600,
		}, sid, cid, 500); !out.Resolved || out.Verdict != ReceiptVerdictAllowed || !out.IsError {
			t.Fatalf("OS error %q -> %+v, want allowed IsError=true", osErr, out)
		}
	}
}

func TestOpenCodeRound2Regressions(t *testing.T) {
	// Round 3 Fix #4: ALL >= 2 concurrent OpenCode active tail tool calls fail
	// closed unconditionally with InstanceAmbiguous (including wrapped command
	// prefix overlap, multi-line commands, path edits, and mixed tool kinds).
	t.Run("R3-04_unconditional_ambiguous_for_parallel_calls", func(t *testing.T) {
		scrollbackAndActive := "  ┃  $ echo old-scrollback-cmd\n  ┃  old-scrollback-cmd\n\n" + ocTestPermAnsi("Allow once")
		snapScroll := OpenCodeCallCheckSnapshot{
			Schema: "v25", SessionID: "ses_r2p101", Found: true, LastRole: "assistant",
			Parts: []OpenCodeCallPart{
				{Type: "tool", CallID: "call_old_scrollback", Tool: "shell", Status: "running", TimeUpdated: 100, Command: "echo old-scrollback-cmd"},
				{Type: "tool", CallID: "call_active_incomplete", Tool: "shell", Status: "running", TimeUpdated: 101, Command: ""},
			},
		}
		if m, _ := ResolveOpenCodeCallV2(snapScroll, scrollbackAndActive); m.Status != InstanceAmbiguous {
			t.Fatalf("parallel calls must fail closed InstanceAmbiguous: got %+v", m)
		}

		// Wrapped prefix overlap: A="git status", B="git status --short --untracked-files=all".
		wrappedPlain := "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  $ git status --short --untracked-fi\n  ┃  les=all\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
		wrappedAnsi := strings.Replace(wrappedPlain, "Allow once", "\x1b[7mAllow once\x1b[0m", 1)
		snapWrap := OpenCodeCallCheckSnapshot{
			Schema: "v25", SessionID: "ses_r3wrap", Found: true, LastRole: "assistant",
			Parts: []OpenCodeCallPart{
				{Type: "tool", CallID: "call_short_cmd", Tool: "shell", Status: "running", TimeUpdated: 100, Command: "git status"},
				{Type: "tool", CallID: "call_long_cmd", Tool: "shell", Status: "running", TimeUpdated: 101, Command: "git status --short --untracked-files=all"},
			},
		}
		if m, _ := ResolveOpenCodeCallV2(snapWrap, wrappedAnsi); m.Status != InstanceAmbiguous {
			t.Fatalf("wrapped parallel calls must fail closed InstanceAmbiguous: got %+v", m)
		}

		// Edit parallel calls must also fail closed InstanceAmbiguous.
		editCardPlain := "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  Edit pkg/a.go\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
		editCardAnsi := strings.Replace(editCardPlain, "Allow once", "\x1b[7mAllow once\x1b[0m", 1)
		snapPath := OpenCodeCallCheckSnapshot{
			Schema: "v25", SessionID: "ses_r2p101p", Found: true, LastRole: "assistant",
			Parts: []OpenCodeCallPart{
				{Type: "tool", CallID: "call_root_a", Tool: "edit", Status: "running", TimeUpdated: 100, Paths: []string{"a.go"}},
				{Type: "tool", CallID: "call_pkg_a", Tool: "edit", Status: "running", TimeUpdated: 101, Paths: []string{"pkg/a.go"}},
			},
		}
		if m, _ := ResolveOpenCodeCallV2(snapPath, editCardAnsi); m.Status != InstanceAmbiguous {
			t.Fatalf("parallel edit calls must fail closed InstanceAmbiguous: got %+v", m)
		}
	})

	// P1-05 & R3-08: Trailing blank gap + newly-starting "  ┃" card, dangling
	// empty "  ┃", extra non-path line below footer, and duplicate footer must
	// all fail closed in both CheckDialogReady and ParseChoiceMenuFor.
	t.Run("P1-05_R3-08_sidebar_footer_strictness", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			scr  string
		}{
			{"trailing_new_card", ocTestAskScreen + "\n\n  ┃\n"},
			{"dangling_bar", "  ┃  Which color should we pick?\n  ┃  ❯ 1. Red\n  ┃    2. Blue\n  ┃  ↑↓ select  enter submit  esc dismiss\n  ┃\n"},
			{"extra_rule_below_footer", "  ┃  Which color should we pick?\n  ┃  ❯ 1. Red\n  ┃    2. Blue\n  ┃\n  ┃  ↑↓ select  enter submit  esc dismiss\n  ┃  ───────────\n"},
			{"duplicate_footer", "  ┃  Which color should we pick?\n  ┃  ❯ 1. Red\n  ┃    2. Blue\n  ┃\n  ┃  ↑↓ select  enter submit  esc dismiss\n  ┃  enter confirm\n"},
			{"stacked_footer_rule_footer", "  ┃  Which color should we pick?\n  ┃  ❯ 1. Red\n  ┃    2. Blue\n  ┃  ↑↓ select  enter submit  esc dismiss\n  ┃  ───────────\n  ┃  enter confirm\n"},
			{"sidebarless_stacked_footer_rule_footer", "Which color should we pick?\n❯ 1. Red\n  2. Blue\n↑↓ select  enter submit  esc dismiss\n───────────\nenter confirm\n"},
		} {
			if rd := CheckDialogReady("opencode", tc.scr); rd.Ready {
				t.Fatalf("%s: CheckDialogReady must NOT be ready: %+v", tc.name, rd)
			}
			if m, ok := ParseChoiceMenuFor("opencode", tc.scr); ok {
				t.Fatalf("%s: ParseChoiceMenuFor must reject: %+v", tc.name, m)
			}
		}
	})

	// P1-08 & R3-07: Multi-question intermediate step detection ("Question 1 of 2",
	// "Choose color 1/2", "enter select" / "enter next") & distinct step keys.
	t.Run("P1-08_R3-07_opencode_multi_question_steps", func(t *testing.T) {
		q1Next := "  ┃  Question 1 of 2\n  ┃  Pick environment?\n  ┃  ❯ 1. Staging\n  ┃    2. Prod\n  ┃\n  ┃  ↑↓ select  enter next  esc dismiss\n  ┃                                   ~/proj\n"
		q1FracSelect := "  ┃  Choose color 1/2\n  ┃  ❯ 1. Red\n  ┃    2. Blue\n  ┃\n  ┃  ↑↓ select  enter select  esc dismiss\n  ┃                                   ~/proj\n"
		q1SelectOnly := "  ┃  Choose color\n  ┃  ❯ 1. Red\n  ┃    2. Blue\n  ┃\n  ┃  ↑↓ select  enter select  esc dismiss\n  ┃                                   ~/proj\n"
		q1SidebarlessSelect := "Choose color?\n❯ 1. Red\n  2. Blue\n\n↑↓ select  enter select  esc dismiss\n"
		q2Submit := "  ┃  Choose color 2/2\n  ┃  Confirm rollout?\n  ┃  ❯ 1. Yes\n  ┃    2. No\n  ┃\n  ┃  ↑↓ select  enter submit  esc dismiss\n  ┃                                   ~/proj\n"
		pathNotFrac := "  ┃  Edit src/1/2/foo.go?\n  ┃  ❯ 1. Yes\n  ┃    2. No\n  ┃\n  ┃  ↑↓ select  enter submit  esc dismiss\n  ┃                                   ~/proj\n"
		for _, tc := range []struct {
			name string
			scr  string
		}{
			{"q1_next", q1Next},
			{"q1_frac_select", q1FracSelect},
			{"q1_enter_select", q1SelectOnly},
			{"q1_sidebarless_enter_select", q1SidebarlessSelect},
		} {
			rd := CheckDialogReady("opencode", tc.scr)
			if !rd.Ready {
				t.Fatalf("%s must be ready: %+v", tc.name, rd)
			}
			if IsDialogFinalSubmitAction("opencode", rd, []string{"enter"}, "") {
				t.Fatalf("%s Enter must NOT be a final submit action", tc.name)
			}
			if IsDialogFinalSubmitAction("opencode", rd, []string{"1"}, "") {
				t.Fatalf("%s digit must NOT be a final submit action", tc.name)
			}
			if !IsDialogFinalSubmitAction("opencode", rd, []string{"esc"}, "") {
				t.Fatalf("%s Esc dismiss MUST be a final submit action", tc.name)
			}
		}
		rd2 := CheckDialogReady("opencode", q2Submit)
		if !rd2.Ready || !IsDialogFinalSubmitAction("opencode", rd2, []string{"enter"}, "") {
			t.Fatalf("Q2/2 Enter submit MUST be a final submit action: %+v", rd2)
		}
		rdPath := CheckDialogReady("opencode", pathNotFrac)
		if !rdPath.Ready || !IsDialogFinalSubmitAction("opencode", rdPath, []string{"enter"}, "") {
			t.Fatalf("path src/1/2/foo.go with enter submit must NOT be misclassified as intermediate: %+v", rdPath)
		}
		rd1 := CheckDialogReady("opencode", q1Next)
		sk1 := DialogStepKey("opencode", rd1)
		sk2 := DialogStepKey("opencode", rd2)
		if sk1 == "" || sk2 == "" || sk1 == sk2 {
			t.Fatalf("Q1 and Q2 must have distinct non-empty step keys: sk1=%q sk2=%q", sk1, sk2)
		}
	})
}
