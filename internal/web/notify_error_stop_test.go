package web

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	asktext "github.com/ihainan/corral/web/src/terminal"
)

func withTurnOutcomeHook(t *testing.T, fn func(*term.Session, herdr.Transition, int64) (turnOutcome, bool)) {
	t.Helper()
	notifyTimingMu.Lock()
	orig := turnOutcomeHook
	turnOutcomeHook = fn
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		turnOutcomeHook = orig
		notifyTimingMu.Unlock()
	})
}

// Synthetic protobuf helpers matching Antigravity CLI's step_type=17 payload
// (same wire layout as internal/convo/agy_test.go).
func notifyTestPBVarint(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			out = append(out, b|0x80)
		} else {
			out = append(out, b)
			return out
		}
	}
}

func notifyTestPBFieldVarint(field, v uint64) []byte {
	return append(notifyTestPBVarint(field<<3|0), notifyTestPBVarint(v)...)
}

func notifyTestPBFieldBytes(field uint64, b []byte) []byte {
	out := append(notifyTestPBVarint(field<<3|2), notifyTestPBVarint(uint64(len(b)))...)
	return append(out, b...)
}

func makeAgyErrorStepPB(t *testing.T, idx int, createdAt int64, msg, detail string, httpStatus int, reason string) convo.AgyErrorStep {
	t.Helper()
	var errInner []byte
	if msg != "" {
		errInner = append(errInner, notifyTestPBFieldBytes(1, []byte(msg))...)
	}
	if detail != "" {
		errInner = append(errInner, notifyTestPBFieldBytes(2, []byte(detail))...)
	}
	if httpStatus > 0 {
		errInner = append(errInner, notifyTestPBFieldVarint(7, uint64(httpStatus))...)
	}
	if reason != "" {
		rpc := `{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"` + reason + `"}`
		errInner = append(errInner, notifyTestPBFieldBytes(10, []byte(rpc))...)
	}
	payload := append(notifyTestPBFieldVarint(1, 17), notifyTestPBFieldVarint(4, 3)...)
	if createdAt > 0 {
		ts := notifyTestPBFieldBytes(1, notifyTestPBFieldVarint(1, uint64(createdAt)))
		payload = append(payload, notifyTestPBFieldBytes(5, ts)...)
	}
	payload = append(payload, notifyTestPBFieldBytes(24, notifyTestPBFieldBytes(3, errInner))...)
	step, ok := convo.DecodeAgyErrorStep(idx, payload)
	if !ok {
		t.Fatalf("DecodeAgyErrorStep failed for idx=%d", idx)
	}
	return step
}

// TestCodexTurnOutcome verifies explicit structured error signals in Codex
// rollout JSONL logs vs normal turns whose prose mentions "error".
//
// Basis: internal/convo/codex.go (codexTrouble) and codex_trouble_test.go:
//   - Codex 0.146+: event_msg payload.type=="task_complete" with non-null
//     payload.error ({message, codex_error_info}).
//   - Older Codex (to 0.128): event_msg payload.type=="error" with non-empty
//     payload.message.
func TestCodexTurnOutcome(t *testing.T) {
	// 1. Modern Codex 0.146+ task_complete.error variants.
	cases := []struct {
		name     string
		tail     string
		wantFail string
		wantSaid string
	}{
		{
			name: "rate_limit_429",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"run tests"}]}}}`,
				`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":null,"error":{"message":"exceeded retry limit, last status: 429 Too Many Requests","codex_error_info":{"response_too_many_failed_attempts":{"http_status_code":429}}}}}`,
			}, "\n"),
			wantFail: "rate_limit",
		},
		{
			name: "usage_limit_exceeded",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"user_message","message":"ship it"}}`,
				`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":null,"error":{"message":"You've hit your usage limit. Try again at 6:48 PM.","codex_error_info":"usage_limit_exceeded"}}}`,
			}, "\n"),
			wantFail: "billing_error",
		},
		{
			name: "auth_401",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":null,"error":{"message":"unexpected status 401 Unauthorized","codex_error_info":{"http_connection_failed":{"http_status_code":401}}}}}`,
			}, "\n"),
			wantFail: "authentication_failed",
		},
		{
			name: "server_overloaded_503",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":null,"error":{"message":"Selected model is at capacity.","codex_error_info":"server_overloaded"}}}`,
			}, "\n"),
			wantFail: "server_error",
		},
		{
			name: "cyber_policy",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":null,"error":{"message":"This content was flagged for possible cybersecurity risk.","codex_error_info":"cyber_policy"}}}`,
			}, "\n"),
			wantFail: "invalid_request",
		},
		{
			name: "older_codex_error_event",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"user_message","message":"hi"}}`,
				`{"type":"event_msg","payload":{"type":"error","message":"unexpected status 401 Unauthorized"}}`,
			}, "\n"),
			wantFail: "authentication_failed",
		},
		{
			name: "mid_turn_error_then_clean_task_complete_no_last_message",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"error","message":"unexpected status 503 Service Unavailable"}}`,
				`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":null,"error":null}}`,
			}, "\n"),
			wantFail: "",
		},
		{
			name: "mid_turn_error_then_clean_task_complete_with_reply",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"error","message":"unexpected status 503 Service Unavailable"}}`,
				`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Retried and finished."}]}}`,
				`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":null,"error":null}}`,
			}, "\n"),
			wantFail: "",
			wantSaid: "Retried and finished.",
		},
		{
			name: "error_then_non_user_turn_aborted_without_task_complete",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"error","message":"unexpected status 503 Service Unavailable"}}`,
				`{"type":"event_msg","payload":{"type":"turn_aborted","reason":"error"}}`,
			}, "\n"),
			wantFail: "server_error",
		},
		{
			name: "normal_reply_mentioning_error_keywords",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"fix error handling"}]}}}`,
				`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Fixed API Error: 429 rate_limit_error and usage_limit_exceeded parsing in notify.go."}]}}`,
				`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"Fixed API Error: 429 rate_limit_error and usage_limit_exceeded parsing in notify.go.","error":null}}`,
			}, "\n"),
			wantFail: "",
			wantSaid: "Fixed API Error: 429 rate_limit_error and usage_limit_exceeded parsing in notify.go.",
		},
		{
			name: "previous_turn_failed_but_latest_turn_succeeded",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":null,"error":{"message":"503 Service Unavailable","codex_error_info":{"http_connection_failed":{"http_status_code":503}}}}}`,
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"user_message","message":"retry"}}`,
				`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"All checks passed with zero errors."}}`,
			}, "\n"),
			wantFail: "",
			wantSaid: "All checks passed with zero errors.",
		},
		{
			name: "user_interrupted_turn_is_not_api_error",
			tail: strings.Join([]string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"event_msg","payload":{"type":"user_message","message":"check"}}`,
				`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking error logs..."}]}}`,
				`{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`,
			}, "\n"),
			wantFail: "",
			wantSaid: "Checking error logs...",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := codexTurnOutcome([]byte(tc.tail))
			if got.failKind != tc.wantFail {
				t.Fatalf("failKind = %q, want %q (outcome=%+v)", got.failKind, tc.wantFail, got)
			}
			if tc.wantSaid != "" && got.said != tc.wantSaid {
				t.Fatalf("said = %q, want %q", got.said, tc.wantSaid)
			}
		})
	}
}

// TestAgyTurnOutcome verifies explicit structured error signals in Antigravity
// CLI's conversations/<sid>.db (step_type = 17 ERROR_MESSAGE) and
// transcript_full.jsonl vs normal replies mentioning "error".
func TestAgyTurnOutcome(t *testing.T) {
	now := time.Unix(1795232900, 0)

	// 1. DB step_type=17 QUOTA_EXHAUSTED occurring right after USER_INPUT (step 1600 -> DB error 1601).
	tailAfterUser := strings.Join([]string{
		`{"step_index":1599,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T03:00:00Z","content":"Previous turn done."}`,
		`{"step_index":1600,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-21T03:20:00Z","content":"<USER_REQUEST>continue</USER_REQUEST>"}`,
	}, "\n") + "\n"
	quotaStep := makeAgyErrorStepPB(t, 1601, 1795232837,
		"Individual quota reached. Resets in 1h37m22s.",
		"RESOURCE_EXHAUSTED (code 429): Individual quota reached.",
		429, "QUOTA_EXHAUSTED")
	if got := agyTurnOutcome([]byte(tailAfterUser), []convo.AgyErrorStep{quotaStep}, now); got.failKind != "billing_error" {
		t.Fatalf("db quota error: got %+v, want failKind=billing_error", got)
	}

	// 2. DB step_type=17 UNAVAILABLE (503) and UNAUTHENTICATED (401).
	srvStep := makeAgyErrorStepPB(t, 1601, 1795232837, "Service temporarily unavailable", "", 503, "UNAVAILABLE")
	if got := agyTurnOutcome([]byte(tailAfterUser), []convo.AgyErrorStep{srvStep}, now); got.failKind != "server_error" {
		t.Fatalf("db 503 error: got %+v, want failKind=server_error", got)
	}
	authStep := makeAgyErrorStepPB(t, 1601, 1795232837, "Session expired", "", 401, "UNAUTHENTICATED")
	if got := agyTurnOutcome([]byte(tailAfterUser), []convo.AgyErrorStep{authStep}, now); got.failKind != "authentication_failed" {
		t.Fatalf("db 401 error: got %+v, want failKind=authentication_failed", got)
	}

	// 3. DB error with empty/stale transcript tail: recent CreatedAt counts, stale does not.
	recentStep := makeAgyErrorStepPB(t, 42, now.Unix()-30, "Rate limit exceeded", "", 429, "RATE_LIMIT_EXCEEDED")
	if got := agyTurnOutcome(nil, []convo.AgyErrorStep{recentStep}, now); got.failKind != "rate_limit" {
		t.Fatalf("recent db error without transcript: got %+v, want failKind=rate_limit", got)
	}
	staleStep := makeAgyErrorStepPB(t, 42, now.Unix()-600, "Rate limit exceeded", "", 429, "RATE_LIMIT_EXCEEDED")
	if got := agyTurnOutcome(nil, []convo.AgyErrorStep{staleStep}, now); got.failKind != "" {
		t.Fatalf("stale db error without transcript should be ignored, got %+v", got)
	}

	// 4. Transcript-level explicit ERROR_MESSAGE or PLANNER_RESPONSE status=ERROR.
	tailWithPlannerErr := strings.Join([]string{
		`{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-21T03:20:00Z","content":"<USER_REQUEST>go</USER_REQUEST>"}`,
		`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"ERROR","created_at":"2026-11-21T03:20:05Z","error":"RESOURCE_EXHAUSTED (code 429): rate limit"}`,
	}, "\n") + "\n"
	if got := agyTurnOutcome([]byte(tailWithPlannerErr), nil, now); got.failKind != "rate_limit" {
		t.Fatalf("planner status=ERROR: got %+v, want failKind=rate_limit", got)
	}

	// 5. Normal turn whose assistant content mentions "error" / "429" / "QUOTA_EXHAUSTED"
	// AND had a failing tool result (GENERIC status=ERROR) AND an older DB error before maxStep.
	normalWithErrorProse := strings.Join([]string{
		`{"step_index":1600,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-21T03:20:00Z","content":"<USER_REQUEST>fix error banner</USER_REQUEST>"}`,
		`{"step_index":1601,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T03:20:02Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}`,
		`{"step_index":1602,"source":"SYSTEM","type":"GENERIC","status":"ERROR","created_at":"2026-11-21T03:20:03Z","content":"Command exited with code 1.\nFAIL"}`,
		`{"step_index":1603,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-21T03:20:06Z","content":"Handled API Error: 429 rate_limit_error and QUOTA_EXHAUSTED cleanly."}`,
	}, "\n") + "\n"
	olderDBErr := makeAgyErrorStepPB(t, 1597, 1795231392, "Individual quota reached.", "", 429, "QUOTA_EXHAUSTED")
	got := agyTurnOutcome([]byte(normalWithErrorProse), []convo.AgyErrorStep{olderDBErr}, now)
	if got.failKind != "" {
		t.Fatalf("normal agy turn mentioning error must not fail: got %+v", got)
	}
	if got.said != "Handled API Error: 429 rate_limit_error and QUOTA_EXHAUSTED cleanly." {
		t.Fatalf("normal agy turn said = %q", got.said)
	}

	// 6. First turn (step_index: 0) with only USER_INPUT followed by DB ERROR_MESSAGE
	// at idx=1 and host clock 61s ahead of gateway: must be recognized as transcript
	// step 0 (not "missing transcript") and reported as billing_error.
	firstTurnTail := []byte(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>hello</USER_REQUEST>"}` + "\n")
	if maxStep, ok := agyTranscriptMaxStep(firstTurnTail); !ok || maxStep != 0 {
		t.Fatalf("agyTranscriptMaxStep(step_index=0) = (%d, %v), want (0, true)", maxStep, ok)
	}
	if _, ok := agyTranscriptMaxStep(nil); ok {
		t.Fatal("agyTranscriptMaxStep(nil) should report ok=false")
	}
	firstTurnQuota := makeAgyErrorStepPB(t, 1, now.Unix()+61,
		"Individual quota reached.",
		"RESOURCE_EXHAUSTED (code 429)",
		429, "QUOTA_EXHAUSTED")
	if got := agyTurnOutcome(firstTurnTail, []convo.AgyErrorStep{firstTurnQuota}, now); got.failKind != "billing_error" {
		t.Fatalf("first turn step_index=0 + clock skew +61s: got %+v, want failKind=billing_error", got)
	}
}

// TestOnHerdrTransitionCodexAndAgyErrorStop exercises the full onHerdrTransition
// dispatch path for both Codex and Antigravity:
//   - explicit error log/DB -> "Stopped with an error" / "出错停止" (Quiet: false)
//   - normal completion mentioning "error" in prose -> "Done" / "已完成" (Quiet: true)
func TestOnHerdrTransitionCodexAndAgyErrorStop(t *testing.T) {
	codexErrTail := []byte(strings.Join([]string{
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":null,"error":{"message":"exceeded retry limit, last status: 429 Too Many Requests","codex_error_info":{"response_too_many_failed_attempts":{"http_status_code":429}}}}}`,
	}, "\n"))
	codexOkTail := []byte(strings.Join([]string{
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"Fixed the error handling for 429 responses.","error":null}}`,
	}, "\n"))
	agyErrTail := []byte(`{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>go</USER_REQUEST>"}` + "\n")
	agyErrDB := []convo.AgyErrorStep{
		makeAgyErrorStepPB(t, 11, 1795232837, "Individual quota reached.", "RESOURCE_EXHAUSTED (code 429)", 429, "QUOTA_EXHAUSTED"),
	}
	agyOkTail := []byte(strings.Join([]string{
		`{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>go</USER_REQUEST>"}`,
		`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Everything works; no error occurred."}`,
	}, "\n") + "\n")

	scenarios := []struct {
		name        string
		agent       string
		label       string
		outcome     turnOutcome
		wantTitleEn string
		wantTitleZh string
		wantQuiet   bool
		wantSummary notify.SummaryKind
		wantBodySub string
	}{
		{
			name:        "codex_error_stop",
			agent:       "codex",
			label:       "Fix login",
			outcome:     codexTurnOutcome(codexErrTail),
			wantTitleEn: "Stopped with an error: Fix login",
			wantTitleZh: "出错停止：Fix login",
			wantQuiet:   false,
			wantSummary: notify.SummaryFailed,
			wantBodySub: "API 限流",
		},
		{
			name:        "codex_done_with_error_word",
			agent:       "codex",
			label:       "Fix login",
			outcome:     codexTurnOutcome(codexOkTail),
			wantTitleEn: "Done: Fix login",
			wantTitleZh: "已完成：Fix login",
			wantQuiet:   true,
			wantSummary: "",
			wantBodySub: "Fixed the error handling",
		},
		{
			name:        "agy_error_stop",
			agent:       "agy",
			label:       "Blog redesign",
			outcome:     agyTurnOutcome(agyErrTail, agyErrDB, time.Unix(1795232850, 0)),
			wantTitleEn: "Stopped with an error: Blog redesign",
			wantTitleZh: "出错停止：Blog redesign",
			wantQuiet:   false,
			wantSummary: notify.SummaryFailed,
			wantBodySub: "额度不足",
		},
		{
			name:        "agy_done_with_error_word",
			agent:       "agy",
			label:       "Blog redesign",
			outcome:     agyTurnOutcome(agyOkTail, nil, time.Unix(1795232850, 0)),
			wantTitleEn: "Done: Blog redesign",
			wantTitleZh: "已完成：Blog redesign",
			wantQuiet:   true,
			wantSummary: "",
			wantBodySub: "no error occurred",
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			notes, mu := withNotifyTestTiming(t, nil)
			withTurnOutcomeHook(t, func(_ *term.Session, _ herdr.Transition, _ int64) (turnOutcome, bool) {
				return sc.outcome, true
			})
			sessID := "abcdef0123456789"
			pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: sc.agent, AgentStatus: herdr.StatusDone, Label: sc.label}
			snap := &herdr.Snapshot{
				Workspaces: []herdr.Workspace{{ID: "w1", Label: "Corral"}},
				Panes:      []herdr.Pane{pane},
			}
			s, sess, host := newTestNotifyServer(sessID, snap, nil)
			s.onHerdrTransition(sess, host, herdr.Transition{
				Pane:      pane,
				Workspace: "Corral",
				From:      herdr.StatusWorking,
				To:        herdr.StatusDone,
			})
			got := waitForNotes(t, notes, mu, 1, 500*time.Millisecond)
			if len(got) != 1 {
				t.Fatalf("got %d notes, want 1", len(got))
			}
			n := got[0]
			if n.Title != sc.wantTitleEn || n.TitleZh != sc.wantTitleZh {
				t.Fatalf("title = (%q, %q), want (%q, %q)", n.Title, n.TitleZh, sc.wantTitleEn, sc.wantTitleZh)
			}
			if n.Quiet != sc.wantQuiet {
				t.Fatalf("Quiet = %v, want %v", n.Quiet, sc.wantQuiet)
			}
			if n.SummaryKind != sc.wantSummary {
				t.Fatalf("SummaryKind = %q, want %q", n.SummaryKind, sc.wantSummary)
			}
			if !strings.Contains(n.BodyZh, sc.wantBodySub) && !strings.Contains(n.Body, sc.wantBodySub) {
				t.Fatalf("body (%q / %q) does not contain %q", n.Body, n.BodyZh, sc.wantBodySub)
			}
		})
	}
}

// TestWaitKindTrackerAndSubagentProbe verifies that a blocked confirmed subagent
// gets its classified wait_kind decorated into herdr summaries immediately after
// screen read (unaffected by the 30s subagent notification delay or push-off),
// and cleared as soon as the subagent resumes working or disappears.
func TestWaitKindTrackerAndSubagentProbe(t *testing.T) {
	approveScreen := strings.Join([]string{
		"──────────────────────────────────────",
		"Would you like to run the following command?",
		"  $ npm test",
		"❯ 1. Yes, proceed (y)",
		"  2. No, and tell Codex what to do differently (esc)",
		"Press enter to confirm or esc to cancel",
	}, "\n")

	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return approveScreen, "dig-1", true
	})
	// Use a long subagent notification delay so push notification has NOT fired yet
	// when waitKindTracker already populates WaitKind for the parent banner.
	notifyTimingMu.Lock()
	subagentNotifyDelay = 5 * time.Second
	notifyTimingMu.Unlock()

	sessID := "1122334455667788"
	parentPane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, Label: "博客改版", TerminalID: "t-parent"}
	childPane := herdr.Pane{ID: "w1:p2", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusBlocked, Label: "WP2 下载按钮", TerminalID: "t-child"}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Blog"}},
		Panes:      []herdr.Pane{parentPane, childPane},
	}
	lt := makeLineageTracker(
		map[string]livePaneInfo{
			"w1:p1": {PaneID: "w1:p1", WorkspaceID: "w1", TerminalID: "t-parent", Agent: "claude", Status: herdr.StatusWorking},
			"w1:p2": {PaneID: "w1:p2", WorkspaceID: "w1", TerminalID: "t-child", Agent: "codex", Status: herdr.StatusBlocked},
		},
		[]store.AgentLineage{
			{ChildPane: "w1:p2", ChildTermID: "t-child", ParentPane: "w1:p1", ParentTermID: "t-parent", State: store.LineageConfirmed, Source: store.LineageMetadata},
		},
	)
	s, sess, host := newTestNotifyServer(sessID, snap, lt)
	wt := newWaitKindTracker()
	var pokes atomic.Int32
	wt.setPoke(func() { pokes.Add(1) })
	s.herdrSocks.setWaitKinds(sessID, wt)

	s.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      childPane,
		Workspace: "Blog",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})

	// Wait up to 300ms for waitKind to be classified — well before the 5s subagent push delay.
	deadline := time.Now().Add(300 * time.Millisecond)
	gotKind := ""
	for time.Now().Before(deadline) {
		sum := herdrSummary{
			Workspaces: []herdrWorkspace{{
				ID:     "w1",
				Agents: []herdrAgent{{PaneID: "w1:p2", Status: herdr.StatusBlocked}},
			}},
		}
		wt.decorate(&sum)
		if k := sum.Workspaces[0].Agents[0].WaitKind; k != "" {
			gotKind = k
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if gotKind != "approve" {
		t.Fatalf("decorated WaitKind = %q, want %q", gotKind, "approve")
	}
	if pokes.Load() == 0 {
		t.Fatalf("expected waitKindTracker poke to trigger summary republish")
	}
	// Verify push notification has NOT fired yet (still inside 5s subagent delay).
	mu.Lock()
	pushedCount := len(*notes)
	mu.Unlock()
	if pushedCount != 0 {
		t.Fatalf("subagent push fired too early: %d notes", pushedCount)
	}

	// Subagent resumes working -> WaitKind clears immediately.
	childPane.AgentStatus = herdr.StatusWorking
	s.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      childPane,
		Workspace: "Blog",
		From:      herdr.StatusBlocked,
		To:        herdr.StatusWorking,
	})
	sumAfter := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID:     "w1",
			Agents: []herdrAgent{{PaneID: "w1:p2", Status: herdr.StatusBlocked}},
		}},
	}
	wt.decorate(&sumAfter)
	if sumAfter.Workspaces[0].Agents[0].WaitKind != "" {
		t.Fatalf("WaitKind was not cleared after leaving blocked: %q", sumAfter.Workspaces[0].Agents[0].WaitKind)
	}
}

// TestAskTextWaitKindsMatchAlertActions verifies that Go alertActions and
// web/src/terminal/askTextData.json share the exact same wait-kind definitions.
func TestAskTextWaitKindsMatchAlertActions(t *testing.T) {
	var raw struct {
		WaitKinds map[string]struct {
			En       string `json:"en"`
			Zh       string `json:"zh"`
			SubEn    string `json:"subEn"`
			SubZh    string `json:"subZh"`
			BannerEn string `json:"bannerEn"`
			BannerZh string `json:"bannerZh"`
		} `json:"waitKinds"`
	}
	if err := json.Unmarshal(asktext.Data, &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []alertKind{alertApprove, alertQuestion, alertPlan, alertConfirm, alertRelogin, alertWaiting} {
		w, ok := raw.WaitKinds[string(k)]
		if !ok {
			t.Fatalf("missing waitKind %q in askTextData.json", k)
		}
		a := alertActions[k]
		if a.en != w.En || a.zh != w.Zh || a.subEn != w.SubEn || a.subZh != w.SubZh {
			t.Fatalf("alertActions[%q] = %+v != askTextData.json %+v", k, a, w)
		}
		if !strings.Contains(w.BannerEn, "{name}") || !strings.Contains(w.BannerZh, "{name}") {
			t.Fatalf("waitKind %q banner templates must include {name}: %+v", k, w)
		}
	}
}
