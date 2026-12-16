package web

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/sshx"
)

func decodeErrResp(t *testing.T, rec *httptest.ResponseRecorder) (code, msg string, extra map[string]any) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error JSON %q: %v", rec.Body.String(), err)
	}
	code, _ = body["error"].(string)
	msg, _ = body["message"].(string)
	return code, msg, body
}

func TestGatewayCheckFailedMappingsAndAfterTyping(t *testing.T) {
	t.Run("writeSwitchError_before_and_after_typing", func(t *testing.T) {
		// Before typing: exitCheckFailed -> 409 check_failed (nothing sent).
		rec := httptest.NewRecorder()
		outcome, reason := "refused", ""
		writeSwitchError(rec, &sshx.ExitError{Status: exitCheckFailed}, false, &outcome, &reason)
		code, msg, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "check_failed" || reason != "check_failed" || outcome != "refused" {
			t.Fatalf("pre-type check_failed = (%d, %q, outcome=%q, reason=%q)", rec.Code, code, outcome, reason)
		}
		if !strings.Contains(msg, "nothing was sent") {
			t.Fatalf("pre-type message = %q, want mention of nothing was sent", msg)
		}

		// After typing (typed=true + exitCheckFailed): MUST NOT claim nothing was sent.
		rec2 := httptest.NewRecorder()
		outcome2, reason2 := "refused", ""
		writeSwitchError(rec2, &sshx.ExitError{Status: exitCheckFailed}, true, &outcome2, &reason2)
		code2, msg2, _ := decodeErrResp(t, rec2)
		if rec2.Code != http.StatusConflict || code2 != "typed_check_failed" || reason2 != "typed_check_failed" || outcome2 != "unknown" {
			t.Fatalf("post-type check_failed = (%d, %q, outcome=%q, reason=%q)", rec2.Code, code2, outcome2, reason2)
		}
		if strings.Contains(msg2, "nothing was sent") {
			t.Fatalf("post-type message must not claim nothing was sent: %q", msg2)
		}

		// After typing via exitCheckFailedTyped even if caller typed==false:
		rec3 := httptest.NewRecorder()
		outcome3, reason3 := "refused", ""
		writeSwitchError(rec3, &sshx.ExitError{Status: exitCheckFailedTyped}, false, &outcome3, &reason3)
		code3, msg3, _ := decodeErrResp(t, rec3)
		if rec3.Code != http.StatusConflict || code3 != "typed_check_failed" || reason3 != "typed_check_failed" || outcome3 != "unknown" {
			t.Fatalf("exitCheckFailedTyped = (%d, %q, outcome=%q, reason=%q)", rec3.Code, code3, outcome3, reason3)
		}
		if strings.Contains(msg3, "nothing was sent") {
			t.Fatalf("exitCheckFailedTyped message must not claim nothing was sent: %q", msg3)
		}
	})

	t.Run("modelFlow_and_effortFlow_escape_cleanup_matches_exit16", func(t *testing.T) {
		idleScreen := "────────────────────\n❯ \n────────────────────\n"
		cases := []struct {
			status      int
			wantEscapes int
		}{
			{status: 3, wantEscapes: 1},
			{status: exitOwnerTyped, wantEscapes: 0},       // exit 16 skips blind Escape
			{status: exitCheckFailed, wantEscapes: 0},      // exit 24: nothing typed, no picker opened
			{status: exitCheckFailedTyped, wantEscapes: 0}, // exit 27: matches exit 16 (item 5)
		}
		for _, tc := range cases {
			escapes := 0
			step := func(keys []string, text string, read int) (string, error) {
				if len(keys) == 0 && text == "" {
					return idleScreen, nil
				}
				return "", &sshx.ExitError{Status: tc.status}
			}
			leave := func(keys []string, text string, read int) (string, error) {
				if len(keys) == 1 && keys[0] == "esc" {
					escapes++
				}
				return idleScreen, nil
			}
			_, err := modelFlow(step, leave, "sonnet", "")
			var ee *sshx.ExitError
			if !errors.As(err, &ee) || ee.Status != tc.status {
				t.Fatalf("modelFlow status=%d err=%v, want exit %d", tc.status, err, tc.status)
			}
			if escapes != tc.wantEscapes {
				t.Fatalf("modelFlow status=%d escapes=%d, want %d", tc.status, escapes, tc.wantEscapes)
			}

			effEscapes := 0
			effLeave := func(keys []string, text string, read int) (string, error) {
				if len(keys) == 1 && keys[0] == "esc" {
					effEscapes++
				}
				return idleScreen, nil
			}
			_, eerr := effortFlow(step, effLeave, "high")
			if !errors.As(eerr, &ee) || ee.Status != tc.status {
				t.Fatalf("effortFlow status=%d err=%v, want exit %d", tc.status, eerr, tc.status)
			}
			if effEscapes != tc.wantEscapes {
				t.Fatalf("effortFlow status=%d escapes=%d, want %d", tc.status, effEscapes, tc.wantEscapes)
			}
		}
	})

	t.Run("lineNotTyped_and_devinPreSendRefused", func(t *testing.T) {
		if !lineNotTyped(&sshx.ExitError{Status: exitCheckFailed}) {
			t.Fatal("lineNotTyped(exitCheckFailed) = false, want true")
		}
		if lineNotTyped(&sshx.ExitError{Status: exitCheckFailedTyped}) {
			t.Fatal("lineNotTyped(exitCheckFailedTyped) = true, want false")
		}
		if !devinPreSendRefused(&sshx.ExitError{Status: exitCheckFailed}) {
			t.Fatal("devinPreSendRefused(exitCheckFailed) = false, want true")
		}
		if devinPreSendRefused(&sshx.ExitError{Status: exitCheckFailedTyped}) {
			t.Fatal("devinPreSendRefused(exitCheckFailedTyped) = true, want false")
		}
	})

	t.Run("rewind_and_codex_rewind_and_perf_and_refusal_summary", func(t *testing.T) {
		re := mapRewindExitErr(&sshx.ExitError{Status: exitCheckFailed})
		if rwe := asRewindErr(re); rwe == nil || rwe.code != "check_failed" {
			t.Fatalf("mapRewindExitErr(exitCheckFailed) = %v, want check_failed", re)
		}
		if cm, cerr := evalCommitExec(sshx.ExecResult{Ended: true, Started: true}, &sshx.ExitError{Status: exitCheckFailed}); cm.started || asRewindErr(cerr).code != "check_failed" {
			t.Fatalf("evalCommitExec(exitCheckFailed) = (%+v, %v), want started=false check_failed", cm, cerr)
		}
		if !errors.Is(notSent(&sshx.ExitError{Status: exitCheckFailed}), errNotSent) {
			t.Fatal("codex rewind notSent(exitCheckFailed) != errNotSent")
		}
		if got := gatedOutcome(&sshx.ExitError{Status: exitCheckFailed}, "send"); got != "check_failed" {
			t.Fatalf("gatedOutcome(exitCheckFailed) = %q, want check_failed", got)
		}
		if got := gatedOutcome(&sshx.ExitError{Status: exitCheckFailedTyped}, "send"); got != "typed_check_failed" {
			t.Fatalf("gatedOutcome(exitCheckFailedTyped) = %q, want typed_check_failed", got)
		}
		zh, en := replyRefusalReasonDesc("check_failed")
		if zh == "" || en == "" || strings.Contains(en, "changed") {
			t.Fatalf("replyRefusalReasonDesc(check_failed) = (%q, %q)", zh, en)
		}
		zhT, enT := replyRefusalReasonDesc("typed_check_failed")
		if zhT == "" || enT == "" || strings.Contains(enT, "nothing was sent") {
			t.Fatalf("replyRefusalReasonDesc(typed_check_failed) = (%q, %q)", zhT, enT)
		}
	})
}

func TestGatewayCorraldVersionMixesCheckFailed(t *testing.T) {
	// 1. Older corrald (returns Exit=3, Reason="agent_changed", no CheckLookup) + New gateway:
	//    runGated returns ExitError{Status: 3}, gateway treats as agent_changed.
	t.Run("old_corrald_with_new_gateway", func(t *testing.T) {
		env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
			if req.Method == proto.MethodPaneSend {
				resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 3, Reason: "agent_changed"})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			}
		})
		var meta *gatedRefusalMeta
		_, err := env.srv.runGated(context.Background(), env.sess, gatedReq{
			Mode:       "herdr",
			Pane:       "w1:p1",
			Socket:     "/tmp/h.sock",
			PID:        100,
			Start:      200,
			SID:        "33333333-4444-4555-8666-777777777777",
			Keys:       []string{"a"},
			MaxOut:     4096,
			RefusalOut: &meta,
			What:       "send",
		})
		var ee *sshx.ExitError
		if !errors.As(err, &ee) || ee.Status != 3 {
			t.Fatalf("old corrald exit 3: err=%v, want ExitError{3}", err)
		}
		if env.sshCount.Load() != 0 {
			t.Fatalf("old corrald exit 3 fell back to SSH: sshCount=%d", env.sshCount.Load())
		}
		rec := httptest.NewRecorder()
		outcome, reason := "refused", ""
		writeSwitchError(rec, err, false, &outcome, &reason)
		if rec.Code != http.StatusConflict || reason != "agent_changed" {
			t.Fatalf("new gateway handling old corrald exit 3 = (%d, %q), want (409, agent_changed)", rec.Code, reason)
		}
	})

	// 2. Newer corrald (returns Exit=24 check_failed / Exit=27 typed_check_failed /
	//    future unknown exit 99) + Gateway:
	//    runGated ALWAYS returns a non-nil ExitError (never success), and an unknown
	//    exit code falls back to a refusal/error, never to success.
	t.Run("new_corrald_exits_and_unknown_future_exit_never_succeed", func(t *testing.T) {
		cases := []struct {
			name       string
			res        proto.PaneSendResult
			wantStatus int
			wantCode   string
			wantHTTP   int
		}{
			{
				name:       "check_failed_24",
				res:        proto.PaneSendResult{Exit: exitCheckFailed, Reason: "check_failed", CheckLookup: "tmux_tty"},
				wantStatus: exitCheckFailed,
				wantCode:   "check_failed",
				wantHTTP:   http.StatusConflict,
			},
			{
				name:       "typed_check_failed_27",
				res:        proto.PaneSendResult{Exit: exitCheckFailedTyped, Reason: "typed_check_failed", CheckLookup: "claude_session"},
				wantStatus: exitCheckFailedTyped,
				wantCode:   "typed_check_failed",
				wantHTTP:   http.StatusConflict,
			},
			{
				name:       "unknown_future_exit_99_refuses",
				res:        proto.PaneSendResult{Exit: 99, Reason: "future_refusal"},
				wantStatus: 99,
				wantCode:   "unknown", // writeSwitchError default branch (502, never 200)
				wantHTTP:   http.StatusBadGateway,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
					if req.Method == proto.MethodPaneSend {
						resBytes, _ := json.Marshal(tc.res)
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
					}
				})
				var meta *gatedRefusalMeta
				_, err := env.srv.runGated(context.Background(), env.sess, gatedReq{
					Mode:       "herdr",
					Pane:       "w1:p1",
					Socket:     "/tmp/h.sock",
					PID:        100,
					Start:      200,
					SID:        "33333333-4444-4555-8666-777777777777",
					Keys:       []string{"a"},
					MaxOut:     4096,
					RefusalOut: &meta,
					What:       "send",
				})
				var ee *sshx.ExitError
				if !errors.As(err, &ee) || ee.Status != tc.wantStatus {
					t.Fatalf("err=%v, want ExitError{%d}", err, tc.wantStatus)
				}
				if env.sshCount.Load() != 0 {
					t.Fatalf("must not fall back to SSH: sshCount=%d", env.sshCount.Load())
				}
				rec := httptest.NewRecorder()
				outcome, reason := "refused", ""
				writeSwitchError(rec, err, false, &outcome, &reason)
				code, _, _ := decodeErrResp(t, rec)
				if rec.Code != tc.wantHTTP || code != tc.wantCode {
					t.Fatalf("writeSwitchError = (%d, %q), want (%d, %q)", rec.Code, code, tc.wantHTTP, tc.wantCode)
				}
			})
		}
	})
}

func TestRound2Repro_Item5_And_Item8(t *testing.T) {
	t.Run("item5_gateRefused_includes_exit27_like_exit16", func(t *testing.T) {
		if !gateRefused(&sshx.ExitError{Status: exitOwnerTyped}) {
			t.Fatal("sanity: gateRefused(16) should be true")
		}
		if !gateRefused(&sshx.ExitError{Status: exitCheckFailedTyped}) {
			t.Fatal("Item 5: gateRefused(27) = false, want true (must match exit 16 and skip blind Escape)")
		}
	})

	t.Run("item8_after_enter_stage_carried_through_gateway", func(t *testing.T) {
		env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
			if req.Method == proto.MethodPaneSend {
				resBytes, _ := json.Marshal(proto.PaneSendResult{
					Exit:        exitCheckFailedTyped,
					Stage:       "after_enter",
					Reason:      "typed_check_failed",
					CheckLookup: "tmux_tty",
				})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			}
		})
		var meta *gatedRefusalMeta
		_, err := env.srv.runGated(context.Background(), env.sess, gatedReq{
			Mode:       "herdr",
			Pane:       "w1:p1",
			Socket:     "/tmp/h.sock",
			PID:        100,
			Start:      200,
			SID:        "33333333-4444-4555-8666-777777777777",
			Text:       "hello",
			MaxOut:     4096,
			RefusalOut: &meta,
			What:       "send",
		})
		rec := httptest.NewRecorder()
		outcome, reason := "refused", ""
		writeSwitchError(rec, err, false, &outcome, &reason)
		code, msg, body := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "typed_check_failed" {
			t.Fatalf("status/code = (%d, %q), want (409, typed_check_failed)", rec.Code, code)
		}
		extra, _ := body["extra"].(map[string]any)
		if stage, _ := extra["stage"].(string); stage != "after_enter" {
			t.Fatalf("Item 8: extra.stage = %q, want after_enter (body=%v)", stage, body)
		}
		if strings.Contains(strings.ToLower(msg), "before submitting") || strings.Contains(strings.ToLower(msg), "before finishing") {
			t.Fatalf("Item 8: after_enter message must not claim before submitting/finishing: %q", msg)
		}
		if !strings.Contains(strings.ToLower(msg), "submitted") {
			t.Fatalf("Item 8: after_enter message must warn message may have been submitted: %q", msg)
		}
	})

	t.Run("item6_agy_restore_condition_matches_stage", func(t *testing.T) {
		// Before submitting key (after_type / before_enter), gatedErrorStage is not after_enter.
		errBefore := &gatedStageError{err: &sshx.ExitError{Status: exitCheckFailedTyped}, stage: "after_type"}
		if gatedErrorStage(errBefore, nil) == "after_enter" {
			t.Fatal("after_type must not report after_enter")
		}
		errAfter := &gatedStageError{err: &sshx.ExitError{Status: exitCheckFailedTyped}, stage: "after_enter"}
		if gatedErrorStage(errAfter, nil) != "after_enter" {
			t.Fatal("after_enter must be preserved via gatedStageError")
		}
		// Verify writeTypedCheckFailed carries stage and distinct wording for both stages.
		recPre := httptest.NewRecorder()
		writeTypedCheckFailed(recPre, "after_type", "input was already typed into the pane, but the agent could not be verified before submitting; check the terminal")
		_, msgPre, bodyPre := decodeErrResp(t, recPre)
		if ex, _ := bodyPre["extra"].(map[string]any); ex["stage"] != "after_type" || !strings.Contains(msgPre, "before submitting") {
			t.Fatalf("pre-submit typed_check_failed = (%q, %v)", msgPre, bodyPre)
		}
		recPost := httptest.NewRecorder()
		writeTypedCheckFailed(recPost, "after_enter", "unused")
		_, msgPost, bodyPost := decodeErrResp(t, recPost)
		if ex, _ := bodyPost["extra"].(map[string]any); ex["stage"] != "after_enter" || !strings.Contains(msgPost, "may have been submitted") {
			t.Fatalf("post-submit typed_check_failed = (%q, %v)", msgPost, bodyPost)
		}
	})
}
