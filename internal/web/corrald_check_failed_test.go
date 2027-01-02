package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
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

func TestRound3GatewaySendRetryOnExit24(t *testing.T) {
	const (
		claudeSID = "33333333-4444-4555-8666-777777777777"
		ocSIDA    = "ses_11111111111111111111111111"
		ocSIDB    = "ses_22222222222222222222222222"
	)

	claudeEmptyScreen := "────────────────────\n❯ \n────────────────────\n"
	claudeDraftScreen := "────────────────────\n❯ user typed draft\n────────────────────\n"
	ocEmptyScreen := "     Build · Mock One · 8.5s · 9.9 tok/s\n\n\n  ┃\n  ┃\n  ┃\n  ┃  Build · Mock One Mock\n  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀\n  ~/proj                                1.0K (1%)  ctrl+p commands\n\n"
	claudeApprovalScreen := "Bash command\n\n  npm test\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"

	makeEnv := func(t *testing.T, locateFn func() string, sshFn func(cmd string) (string, uint32), sendFn func(p proto.PaneSendParams) proto.PaneSendResult) (*fakeGatedEnv, string) {
		t.Helper()
		env := newFakeGatedEnvWithFeatures(t, proto.DefaultFeatures(), func(conn net.Conn, req proto.Request) {
			switch req.Method {
			case proto.MethodAgentLocate:
				resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(locateFn())})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			case proto.MethodPaneSend:
				var p proto.PaneSendParams
				_ = json.Unmarshal(req.Params, &p)
				resBytes, _ := json.Marshal(sendFn(p))
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			}
		})
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			out, status := sshFn(cmd)
			return sshExecReply(out, status)
		})
		env.sess.SetPersistence("tmux")
		env.sess.TmuxSession = "s1"
		env.sess.SetTmuxIdentity("$0", "99", "")
		env.srv.cfg = &config.Config{}
		env.srv.pending = map[int64]map[*liveSocket]struct{}{}
		env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
		env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
		_, loginHash, err := auth.NewToken()
		if err != nil {
			t.Fatal(err)
		}
		if err := env.srv.store.CreateLoginSession(context.Background(), loginHash, env.userID, "", ""); err != nil {
			t.Fatal(err)
		}
		return env, loginHash
	}

	callPress := func(env *fakeGatedEnv, loginHash, action string, bodyMap map[string]any) *httptest.ResponseRecorder {
		rawBody, _ := json.Marshal(bodyMap)
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/"+action, bytes.NewReader(rawBody))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", env.sess.ID)
		ctx := context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice"})
		ctx = context.WithValue(ctx, loginKey, loginHash)
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		env.srv.convoPress(rec, req, action)
		return rec
	}

	claudeLocate := func() string {
		return "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00" +
			"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + claudeSID + "\nlog=/tmp/c.jsonl\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
	}

	ocLocate := func() string {
		return "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00" +
			"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + convoNoSession + "\ncwd=/home/alice/proj\nlog=/home/alice/.local/share/opencode/opencode.db\nagent=opencode\nvia=service\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
	}

	// Use fast deterministic clock/sleep hooks for all subtests.
	withFakeClock := func(t *testing.T) (*sync.Mutex, *time.Time, *[]time.Duration) {
		t.Helper()
		origNow := sendCheckFailedNow
		origSleep := sendCheckFailedSleep
		t.Cleanup(func() {
			sendCheckFailedNow = origNow
			sendCheckFailedSleep = origSleep
		})
		var mu sync.Mutex
		now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
		var sleeps []time.Duration
		sendCheckFailedNow = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		sendCheckFailedSleep = func(ctx context.Context, d time.Duration) bool {
			mu.Lock()
			sleeps = append(sleeps, d)
			now = now.Add(d)
			mu.Unlock()
			return ctx.Err() == nil
		}
		return &mu, &now, &sleeps
	}

	t.Run("24_then_success_sends_once", func(t *testing.T) {
		_, _, sleeps := withFakeClock(t)
		var sends atomic.Int32
		env, lh := makeEnv(t, claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return claudeEmptyScreen, 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				n := sends.Add(1)
				if n == 1 {
					return proto.PaneSendResult{Exit: exitCheckFailed, Reason: "check_failed", CheckLookup: "tmux_tty"}
				}
				return proto.PaneSendResult{Exit: 0, ParserVersion: convo.PromptSemanticVersion}
			},
		)
		rec := callPress(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200 OK", rec.Code, rec.Body.String())
		}
		if sends.Load() != 2 {
			t.Fatalf("PaneSend calls=%d, want 2 (1 exit-24 + 1 success)", sends.Load())
		}
		if len(*sleeps) != 1 || (*sleeps)[0] != 300*time.Millisecond {
			t.Fatalf("sleeps=%v, want [300ms]", *sleeps)
		}
	})

	t.Run("opencode_is_not_repeated", func(t *testing.T) {
		withFakeClock(t)
		var sends atomic.Int32
		var ocCurSID atomic.Value
		ocCurSID.Store(ocSIDA)

		env, lh := makeEnv(t, ocLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return ocEmptyScreen, 0
				}
				return `{"k":"sid","id":"` + ocCurSID.Load().(string) + `","now":1700000000000}`, 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				n := sends.Add(1)
				if n == 1 {
					// OpenCode switches to session B before the gateway retries.
					ocCurSID.Store(ocSIDB)
					return proto.PaneSendResult{Exit: exitCheckFailed, Reason: "check_failed"}
				}
				return proto.PaneSendResult{Exit: 0}
			},
		)
		rec := callPress(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": ocSIDA, "text": "hello",
		})
		code, _, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "check_failed" {
			t.Fatalf("status=%d code=%q body=%s, want 409 check_failed", rec.Code, code, rec.Body.String())
		}
		if sends.Load() != 1 {
			t.Fatalf("PaneSend calls=%d, want 1 (must NOT send into switched OpenCode session B)", sends.Load())
		}
	})

	t.Run("24_meanwhile_another_draft_in_box_nothing_sent", func(t *testing.T) {
		withFakeClock(t)
		var sends atomic.Int32
		var scr atomic.Value
		scr.Store(claudeEmptyScreen)

		env, lh := makeEnv(t, claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return scr.Load().(string), 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				n := sends.Add(1)
				if n == 1 {
					scr.Store(claudeDraftScreen)
					return proto.PaneSendResult{Exit: exitCheckFailed, Reason: "check_failed"}
				}
				return proto.PaneSendResult{Exit: 0}
			},
		)
		rec := callPress(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		code, _, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "box_draft" {
			t.Fatalf("status=%d code=%q body=%s, want 409 box_draft", rec.Code, code, rec.Body.String())
		}
		if sends.Load() != 1 {
			t.Fatalf("PaneSend calls=%d, want 1 (must NOT send onto new draft)", sends.Load())
		}
	})

	// The box cannot be read at the repeat: a draft may be there, so nothing is sent.
	t.Run("24_then_box_unread_nothing_sent", func(t *testing.T) {
		withFakeClock(t)
		var sends atomic.Int32
		env, lh := makeEnv(t, claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					if sends.Load() > 0 {
						return "", 1
					}
					return claudeEmptyScreen, 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				if sends.Add(1) == 1 {
					return proto.PaneSendResult{Exit: exitCheckFailed, Reason: "check_failed"}
				}
				return proto.PaneSendResult{Exit: 0}
			},
		)
		rec := callPress(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		code, _, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "check_failed" || sends.Load() != 1 {
			t.Fatalf("status=%d code=%q sends=%d, want 409 check_failed after one send", rec.Code, code, sends.Load())
		}
	})

	// The checks of the repeat take until after the window: nothing is sent any more.
	t.Run("24_then_slow_checks_past_window_nothing_sent", func(t *testing.T) {
		mu, now, _ := withFakeClock(t)
		var sends atomic.Int32
		env, lh := makeEnv(t, claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					if sends.Load() > 0 {
						mu.Lock()
						*now = now.Add(3 * time.Second)
						mu.Unlock()
					}
					return claudeEmptyScreen, 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				if sends.Add(1) == 1 {
					return proto.PaneSendResult{Exit: exitCheckFailed, Reason: "check_failed"}
				}
				return proto.PaneSendResult{Exit: 0}
			},
		)
		rec := callPress(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		code, _, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "check_failed" || sends.Load() != 1 {
			t.Fatalf("status=%d code=%q sends=%d, want 409 check_failed after one send", rec.Code, code, sends.Load())
		}
	})

	t.Run("24_meanwhile_approval_appears_says_it_waits", func(t *testing.T) {
		withFakeClock(t)
		var sends atomic.Int32
		var scr atomic.Value
		scr.Store(claudeEmptyScreen)

		env, lh := makeEnv(t, claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return scr.Load().(string), 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				n := sends.Add(1)
				if n == 1 {
					scr.Store(claudeApprovalScreen)
					return proto.PaneSendResult{Exit: exitCheckFailed, Reason: "check_failed"}
				}
				return proto.PaneSendResult{Exit: 9, Reason: "agent_waiting"} // (the gate, on that screen)
			},
		)
		rec := callPress(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		code, _, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "agent_waiting" {
			t.Fatalf("status=%d code=%q body=%s, want 409 agent_waiting", rec.Code, code, rec.Body.String())
		}
		if sends.Load() != 2 {
			t.Fatalf("PaneSend calls=%d, want 2 (the gate refused the second)", sends.Load())
		}
	})

	t.Run("24_three_times_returns_plain_check_failed", func(t *testing.T) {
		_, _, sleeps := withFakeClock(t)
		var sends atomic.Int32
		env, lh := makeEnv(t, claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return claudeEmptyScreen, 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: exitCheckFailed, Reason: "check_failed"}
			},
		)
		rec := callPress(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		code, msg, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "check_failed" || !strings.Contains(msg, "nothing was sent") {
			t.Fatalf("status=%d code=%q msg=%q, want 409 check_failed nothing was sent", rec.Code, code, msg)
		}
		if sends.Load() != 3 {
			t.Fatalf("PaneSend calls=%d, want 3 (initial + 2 repeats)", sends.Load())
		}
		if len(*sleeps) != 2 {
			t.Fatalf("sleeps=%v, want 2 sleeps of 300ms", *sleeps)
		}
	})

	t.Run("no_repeat_after_2s_window", func(t *testing.T) {
		mu, now, sleeps := withFakeClock(t)
		var sends atomic.Int32
		env, lh := makeEnv(t, claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return claudeEmptyScreen, 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				mu.Lock()
				*now = now.Add(1800 * time.Millisecond)
				mu.Unlock()
				return proto.PaneSendResult{Exit: exitCheckFailed, Reason: "check_failed"}
			},
		)
		rec := callPress(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		code, _, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "check_failed" {
			t.Fatalf("status=%d code=%q, want 409 check_failed", rec.Code, code)
		}
		if sends.Load() != 1 || len(*sleeps) != 0 {
			t.Fatalf("sends=%d sleeps=%v, want 1 send and 0 sleeps when 1.8s+300ms > 2s", sends.Load(), *sleeps)
		}
	})

	t.Run("27_is_never_repeated", func(t *testing.T) {
		_, _, sleeps := withFakeClock(t)
		var sends atomic.Int32
		env, lh := makeEnv(t, claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return claudeEmptyScreen, 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: exitCheckFailedTyped, Stage: "after_type", Reason: "typed_check_failed"}
			},
		)
		rec := callPress(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		code, _, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "typed_check_failed" {
			t.Fatalf("status=%d code=%q, want 409 typed_check_failed", rec.Code, code)
		}
		if sends.Load() != 1 || len(*sleeps) != 0 {
			t.Fatalf("exit 27 must never retry: sends=%d sleeps=%v", sends.Load(), *sleeps)
		}
	})

	t.Run("keys_and_queue_and_sent_enter_never_repeated", func(t *testing.T) {
		_, _, sleeps := withFakeClock(t)
		var sends atomic.Int32
		var scr atomic.Value
		scr.Store(claudeDraftScreen)
		env, lh := makeEnv(t, claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return scr.Load().(string), 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: exitCheckFailed, Reason: "check_failed"}
			},
		)
		// 1. interrupt (keys)
		rec1 := callPress(env, lh, "interrupt", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID,
		})
		if code, _, _ := decodeErrResp(t, rec1); rec1.Code != http.StatusConflict || code != "check_failed" {
			t.Fatalf("interrupt: status=%d code=%q", rec1.Code, code)
		}
		// 2. sent_enter (press Enter again)
		rec2 := callPress(env, lh, "sent_enter", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "user typed draft",
		})
		if code, _, _ := decodeErrResp(t, rec2); rec2.Code != http.StatusConflict || code != "check_failed" {
			t.Fatalf("sent_enter: status=%d code=%q body=%s", rec2.Code, code, rec2.Body.String())
		}
		// 3. queue send (reaches PaneSend on empty screen, still must never retry)
		scr.Store(claudeEmptyScreen)
		rec3 := callPress(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello", "queue": true,
		})
		if code, _, _ := decodeErrResp(t, rec3); rec3.Code != http.StatusConflict || code != "check_failed" {
			t.Fatalf("queue send: status=%d code=%q body=%s", rec3.Code, code, rec3.Body.String())
		}
		if sends.Load() != 3 || len(*sleeps) != 0 {
			t.Fatalf("non-plain sends must never retry: sends=%d sleeps=%v, want 3 sends 0 sleeps", sends.Load(), *sleeps)
		}
	})

	t.Run("exit8_after_enter_reports_may_have_been_submitted", func(t *testing.T) {
		withFakeClock(t)
		env, lh := makeEnv(t, claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return claudeDraftScreen, 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				return proto.PaneSendResult{Exit: 8, Stage: "after_enter", KeysSent: 1}
			},
		)
		// sent_enter receiving exit 8 + Stage=after_enter + KeysSent=1 -> 409 typed_check_failed stage=after_enter.
		rec := callPress(env, lh, "sent_enter", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "user typed draft",
		})
		code, msg, body := decodeErrResp(t, rec)
		ex, _ := body["extra"].(map[string]any)
		if rec.Code != http.StatusConflict || code != "typed_check_failed" || ex["stage"] != "after_enter" || !strings.Contains(msg, "may have been submitted") {
			t.Fatalf("sent_enter exit 8 after_enter = (%d, %q, %q, %v)", rec.Code, code, msg, body)
		}

		// Plain text send receiving exit 8 + Stage=after_enter (KeysSent=0) -> 409 typed_check_failed stage=after_enter.
		env2, lh2 := makeEnv(t, claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return claudeEmptyScreen, 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				return proto.PaneSendResult{Exit: 8, Stage: "after_enter"}
			},
		)
		rec2 := callPress(env2, lh2, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		code2, msg2, body2 := decodeErrResp(t, rec2)
		ex2, _ := body2["extra"].(map[string]any)
		if rec2.Code != http.StatusConflict || code2 != "typed_check_failed" || ex2["stage"] != "after_enter" || !strings.Contains(msg2, "may have been submitted") {
			t.Fatalf("plain send exit 8 after_enter = (%d, %q, %q, %v)", rec2.Code, code2, msg2, body2)
		}
	})
}
