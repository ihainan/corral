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

	// 5. >= 2 parallel active calls: disambiguated by screen command vs ambiguous fail-closed.
	snapDisambig := OpenCodeCallCheckSnapshot{
		Schema: "v25", SessionID: "ses_par", Found: true, LastRole: "assistant",
		Parts: []OpenCodeCallPart{
			{Type: "tool", CallID: "call_a", Tool: "shell", Status: "running", TimeUpdated: 100, Command: "echo other"},
			{Type: "tool", CallID: "call_b", Tool: "shell", Status: "running", TimeUpdated: 101, Command: "touch perm-probe"},
		},
	}
	md, _ := ResolveOpenCodeCallV2(snapDisambig, ansiAllow)
	if md.Status != InstanceOK || md.CallID != "call_b" {
		t.Fatalf("disambiguated parallel calls = %+v, want InstanceOK call_b", md)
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
		"denied",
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
	// P1-01: Historical scrollback above the active card must NEVER satisfy
	// parallel call disambiguation, multi-line commands must match all lines in
	// order, empty commands never match, and root a.go never matches pkg/a.go.
	t.Run("P1-01_active_card_only_disambiguation", func(t *testing.T) {
		scrollbackAndActive := "  ┃  $ echo old-scrollback-cmd\n  ┃  old-scrollback-cmd\n\n" + ocTestPermAnsi("Allow once")
		// Call A is only in historical scrollback; Call B has empty/incomplete command -> must fail closed InstanceAmbiguous!
		snapScroll := OpenCodeCallCheckSnapshot{
			Schema: "v25", SessionID: "ses_r2p101", Found: true, LastRole: "assistant",
			Parts: []OpenCodeCallPart{
				{Type: "tool", CallID: "call_old_scrollback", Tool: "shell", Status: "running", TimeUpdated: 100, Command: "echo old-scrollback-cmd"},
				{Type: "tool", CallID: "call_active_incomplete", Tool: "shell", Status: "running", TimeUpdated: 101, Command: ""},
			},
		}
		if m, _ := ResolveOpenCodeCallV2(snapScroll, scrollbackAndActive); m.Status != InstanceAmbiguous {
			t.Fatalf("scrollback command must not win disambiguation: got %+v, want InstanceAmbiguous", m)
		}

		// Multi-line command: a single interior line match must NOT disambiguate.
		multiCardPlain := "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  $ set -e\n  ┃  echo step2\n  ┃  rm -f target.tmp\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
		multiCardAnsi := strings.Replace(multiCardPlain, "Allow once", "\x1b[7mAllow once\x1b[0m", 1)
		snapMulti := OpenCodeCallCheckSnapshot{
			Schema: "v25", SessionID: "ses_r2p101m", Found: true, LastRole: "assistant",
			Parts: []OpenCodeCallPart{
				{Type: "tool", CallID: "call_wrong_multi", Tool: "shell", Status: "running", TimeUpdated: 100, Command: "set -e\necho step2\nrm -f other.tmp"},
				{Type: "tool", CallID: "call_exact_multi", Tool: "shell", Status: "running", TimeUpdated: 101, Command: "set -e\necho step2\nrm -f target.tmp"},
			},
		}
		if m, _ := ResolveOpenCodeCallV2(snapMulti, multiCardAnsi); m.Status != InstanceOK || m.CallID != "call_exact_multi" {
			t.Fatalf("multi-line disambiguation = %+v, want InstanceOK call_exact_multi", m)
		}

		// Path boundary: root "a.go" must NOT match "pkg/a.go".
		editCardPlain := "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  Edit pkg/a.go\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
		editCardAnsi := strings.Replace(editCardPlain, "Allow once", "\x1b[7mAllow once\x1b[0m", 1)
		snapPath := OpenCodeCallCheckSnapshot{
			Schema: "v25", SessionID: "ses_r2p101p", Found: true, LastRole: "assistant",
			Parts: []OpenCodeCallPart{
				{Type: "tool", CallID: "call_root_a", Tool: "edit", Status: "running", TimeUpdated: 100, Paths: []string{"a.go"}},
				{Type: "tool", CallID: "call_pkg_a", Tool: "edit", Status: "running", TimeUpdated: 101, Paths: []string{"pkg/a.go"}},
			},
		}
		if m, _ := ResolveOpenCodeCallV2(snapPath, editCardAnsi); m.Status != InstanceOK || m.CallID != "call_pkg_a" {
			t.Fatalf("path boundary disambiguation = %+v, want InstanceOK call_pkg_a", m)
		}
	})

	// P1-05: Trailing blank gap + newly-starting "  ┃" card or dangling empty "  ┃" must fail closed.
	t.Run("P1-05_trailing_new_card_sidebar_guard", func(t *testing.T) {
		withNewCard := ocTestAskScreen + "\n\n  ┃\n"
		if rd := CheckDialogReady("opencode", withNewCard); rd.Ready {
			t.Fatalf("trailing new-card ┃ must NOT be ready: %+v", rd)
		}
		if m, ok := ParseChoiceMenuFor("opencode", withNewCard); ok {
			t.Fatalf("ParseChoiceMenuFor must reject trailing new-card ┃: %+v", m)
		}
		danglingBar := "  ┃  Which color should we pick?\n  ┃  ❯ 1. Red\n  ┃    2. Blue\n  ┃  ↑↓ select  enter submit  esc dismiss\n  ┃\n"
		if rd := CheckDialogReady("opencode", danglingBar); rd.Ready {
			t.Fatalf("dangling empty ┃ without path footer must NOT be ready: %+v", rd)
		}
	})

	// P1-08: Multi-question intermediate step detection & distinct step keys.
	t.Run("P1-08_opencode_multi_question_steps", func(t *testing.T) {
		q1Next := "  ┃  Question 1 of 2\n  ┃  Pick environment?\n  ┃  ❯ 1. Staging\n  ┃    2. Prod\n  ┃\n  ┃  ↑↓ select  enter next  esc dismiss\n  ┃                                   ~/proj\n"
		q2Submit := "  ┃  Question 2 of 2\n  ┃  Confirm rollout?\n  ┃  ❯ 1. Yes\n  ┃    2. No\n  ┃\n  ┃  ↑↓ select  enter submit  esc dismiss\n  ┃                                   ~/proj\n"
		rd1 := CheckDialogReady("opencode", q1Next)
		rd2 := CheckDialogReady("opencode", q2Submit)
		if !rd1.Ready || !rd2.Ready {
			t.Fatalf("expected both Q1 and Q2 ready: rd1=%+v rd2=%+v", rd1, rd2)
		}
		if IsDialogFinalSubmitAction("opencode", rd1, []string{"enter"}, "") {
			t.Fatal("Q1/2 Enter must NOT be a final submit action")
		}
		if IsDialogFinalSubmitAction("opencode", rd1, []string{"1"}, "") {
			t.Fatal("Q1/2 digit must NOT be a final submit action")
		}
		if !IsDialogFinalSubmitAction("opencode", rd1, []string{"esc"}, "") {
			t.Fatal("Q1/2 Esc dismiss MUST be a final submit action")
		}
		if !IsDialogFinalSubmitAction("opencode", rd2, []string{"enter"}, "") {
			t.Fatal("Q2/2 Enter submit MUST be a final submit action")
		}
		sk1 := DialogStepKey("opencode", rd1)
		sk2 := DialogStepKey("opencode", rd2)
		if sk1 == "" || sk2 == "" || sk1 == sk2 {
			t.Fatalf("Q1 and Q2 must have distinct non-empty step keys: sk1=%q sk2=%q", sk1, sk2)
		}
	})
}
