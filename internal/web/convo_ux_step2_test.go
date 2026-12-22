package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func newUXStep2TestEnv(
	t *testing.T,
	locateFn func() string,
	sshFn func(cmd string) (string, uint32),
	sendFn func(p proto.PaneSendParams) proto.PaneSendResult,
) (*fakeGatedEnv, string) {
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
	env.sess.Persistence = "tmux"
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

func callUXStep2Press(env *fakeGatedEnv, loginHash, action string, bodyMap map[string]any) *httptest.ResponseRecorder {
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

func withUXStep2FakeClock(t *testing.T) (*sync.Mutex, *time.Time, *[]time.Duration) {
	t.Helper()
	origNow := sendCheckFailedNow
	origSleep := sendCheckFailedSleep
	t.Cleanup(func() {
		sendCheckFailedNow = origNow
		sendCheckFailedSleep = origSleep
	})
	var mu sync.Mutex
	now := time.Unix(1700000000, 0)
	var sleeps []time.Duration
	sendCheckFailedNow = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	sendCheckFailedSleep = func(_ context.Context, d time.Duration) bool {
		mu.Lock()
		defer mu.Unlock()
		sleeps = append(sleeps, d)
		now = now.Add(d)
		return true
	}
	return &mu, &now, &sleeps
}

func withInitialSessionLogHook(t *testing.T, fn func(ctx context.Context, sess *term.Session, agent, logPath string) ([]byte, bool)) {
	t.Helper()
	initialSessionLogReaderMu.Lock()
	prev := initialSessionLogReaderHook
	initialSessionLogReaderHook = fn
	initialSessionLogReaderMu.Unlock()
	t.Cleanup(func() {
		initialSessionLogReaderMu.Lock()
		initialSessionLogReaderHook = prev
		initialSessionLogReaderMu.Unlock()
	})
}

func TestUXStep2_InitialSessionCreated(t *testing.T) {
	const (
		newSID = "11111111-2222-4333-8444-555555555555"
		oldSID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	)

	logPathFor := func(agent, sid string) string {
		switch agent {
		case "codex":
			return "/home/alice/.codex/sessions/2026/12/22/rollout-2026-12-22T00-00-00-" + sid + ".jsonl"
		case "agy":
			return "/home/alice/.gemini/antigravity-cli/brain/" + sid + "/.system_generated/logs/transcript_full.jsonl"
		default:
			return "/home/alice/.claude/projects/p/" + sid + ".jsonl"
		}
	}

	locateFor := func(agent string, pid, start int64, sid, logPath string, btimeSec, logMtimeSec int64) func() string {
		return func() string {
			b := strings.Builder{}
			b.WriteString("tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00")
			b.WriteString("pid=" + strconv.FormatInt(pid, 10) + "\n")
			b.WriteString("start=" + strconv.FormatInt(start, 10) + "\n")
			b.WriteString("procstart=" + strconv.FormatInt(start, 10) + "\n")
			b.WriteString("fg=1\n")
			if btimeSec > 0 {
				b.WriteString("btime=" + strconv.FormatInt(btimeSec, 10) + "\nhz=100\n")
			}
			if logMtimeSec > 0 {
				b.WriteString("logmtime=" + strconv.FormatInt(logMtimeSec, 10) + "\n")
			}
			b.WriteString("sid=" + sid + "\n")
			b.WriteString("log=" + logPath + "\n")
			b.WriteString("agent=" + agent + "\n")
			b.WriteString("TMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00")
			return b.String()
		}
	}

	t.Run("same_process_zero_turn_initial_session_sets_reason", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			agent string
			raw   string
		}{
			{"claude_empty", "claude", ""},
			{"claude_meta_only", "claude", `{"type":"system","subtype":"init","sessionId":"` + newSID + `"}` + "\n"},
			{"codex_meta_only", "codex", `{"type":"session_meta","payload":{"id":"` + newSID + `"}}` + "\n"},
			{"agy_empty", "agy", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				wantLog := logPathFor(tc.agent, newSID)
				withInitialSessionLogHook(t, func(_ context.Context, _ *term.Session, agent, logPath string) ([]byte, bool) {
					if agent == tc.agent && logPath == wantLog {
						return []byte(tc.raw), true
					}
					return nil, false
				})
				env, lh := newUXStep2TestEnv(
					t,
					locateFor(tc.agent, 100, 200, newSID, wantLog, 1700000000, 1700000005),
					func(string) (string, uint32) { return "", 0 },
					func(proto.PaneSendParams) proto.PaneSendResult {
						t.Fatal("PaneSend must not be called on agent_changed")
						return proto.PaneSendResult{}
					},
				)
				rec := callUXStep2Press(env, lh, "send", map[string]any{
					"pane": "%0", "pid": 100, "start": 200, "session": convoNoSession, "text": "hello",
				})
				code, _, body := decodeErrResp(t, rec)
				ex, _ := body["extra"].(map[string]any)
				if rec.Code != http.StatusConflict || code != "agent_changed" || ex["reason"] != "initial_session_created" {
					t.Fatalf("got (%d, %q, %v), want 409 agent_changed reason=initial_session_created", rec.Code, code, body)
				}
			})
		}
	})

	t.Run("non_empty_history_session_never_marked_initial", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			agent string
			raw   string
		}{
			{
				"claude_has_user_turn",
				"claude",
				`{"type":"user","uuid":"u1","timestamp":"2026-12-22T00:00:00Z","message":{"role":"user","content":"previous turn"}}` + "\n",
			},
			{
				"codex_has_user_turn",
				"codex",
				`{"type":"event_msg","timestamp":"2026-12-22T00:00:00Z","payload":{"type":"user_message","message":"previous turn"}}` + "\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				withInitialSessionLogHook(t, func(_ context.Context, _ *term.Session, _, _ string) ([]byte, bool) {
					return []byte(tc.raw), true
				})
				env, lh := newUXStep2TestEnv(
					t,
					locateFor(tc.agent, 100, 200, newSID, logPathFor(tc.agent, newSID), 1700000000, 1700000005),
					func(string) (string, uint32) { return "", 0 },
					func(proto.PaneSendParams) proto.PaneSendResult { return proto.PaneSendResult{} },
				)
				rec := callUXStep2Press(env, lh, "send", map[string]any{
					"pane": "%0", "pid": 100, "start": 200, "session": convoNoSession, "text": "hello",
				})
				code, _, body := decodeErrResp(t, rec)
				ex, _ := body["extra"].(map[string]any)
				if rec.Code != http.StatusConflict || code != "agent_changed" || ex["reason"] != nil {
					t.Fatalf("non-empty history must NOT set initial_session_created: got (%d, %q, %v)", rec.Code, code, body)
				}
			})
		}
	})

	t.Run("old_session_switch_or_restarted_process_or_predated_log_never_marked_initial", func(t *testing.T) {
		withInitialSessionLogHook(t, func(_ context.Context, _ *term.Session, _, _ string) ([]byte, bool) {
			return []byte(""), true
		})
		cases := []struct {
			name        string
			reqPID      int64
			reqStart    int64
			reqSID      string
			procPID     int64
			procStart   int64
			btimeSec    int64
			logMtimeSec int64
			action      string
		}{
			{"old_real_session_new_cmd", 100, 200, oldSID, 100, 200, 1700000000, 1700000005, "send"},
			{"restarted_different_pid", 100, 200, convoNoSession, 101, 200, 1700000000, 1700000005, "send"},
			{"restarted_different_start", 100, 200, convoNoSession, 100, 201, 1700000000, 1700000005, "send"},
			{"resumed_predated_empty_log", 100, 200, convoNoSession, 100, 200, 1700000060, 1700000000, "send"},
			{"non_send_interrupt_action", 100, 200, convoNoSession, 100, 200, 1700000000, 1700000005, "interrupt"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env, lh := newUXStep2TestEnv(
					t,
					locateFor("claude", tc.procPID, tc.procStart, newSID, logPathFor("claude", newSID), tc.btimeSec, tc.logMtimeSec),
					func(string) (string, uint32) { return "", 0 },
					func(proto.PaneSendParams) proto.PaneSendResult { return proto.PaneSendResult{} },
				)
				body := map[string]any{
					"pane": "%0", "pid": tc.reqPID, "start": tc.reqStart, "session": tc.reqSID,
				}
				if tc.action == "send" {
					body["text"] = "hello"
				}
				rec := callUXStep2Press(env, lh, tc.action, body)
				code, _, resp := decodeErrResp(t, rec)
				ex, _ := resp["extra"].(map[string]any)
				if rec.Code != http.StatusConflict || code != "agent_changed" || ex["reason"] != nil {
					t.Fatalf("%s must NOT set initial_session_created: got (%d, %q, %v)", tc.name, rec.Code, code, resp)
				}
			})
		}
	})
}

func TestUXStep2_PreTypeScreenChangedRetry(t *testing.T) {
	const claudeSID = "33333333-4444-4555-8666-777777777777"
	claudeEmptyScreen := "────────────────────\n❯ \n────────────────────\n"
	claudeDraftScreen := "────────────────────\n❯ draft in terminal\n────────────────────\n"
	claudeLocate := func() string {
		return "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00" +
			"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + claudeSID + "\nlog=/tmp/c.jsonl\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
	}

	t.Run("pre_type_retries_up_to_2_times_180ms_and_succeeds", func(t *testing.T) {
		_, _, sleeps := withUXStep2FakeClock(t)
		var sends atomic.Int32
		env, lh := newUXStep2TestEnv(
			t,
			claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return claudeEmptyScreen, 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				n := sends.Add(1)
				if n <= 2 {
					return proto.PaneSendResult{Exit: 10, Stage: "pre_type", Reason: "screen_changed"}
				}
				return proto.PaneSendResult{Exit: 0}
			},
		)
		rec := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200 OK after 2 pre_type retries", rec.Code, rec.Body.String())
		}
		if sends.Load() != 3 {
			t.Fatalf("PaneSend calls=%d, want 3 (initial + 2 retries)", sends.Load())
		}
		if len(*sleeps) != 2 || (*sleeps)[0] != 180*time.Millisecond || (*sleeps)[1] != 180*time.Millisecond {
			t.Fatalf("sleeps=%v, want [180ms, 180ms]", *sleeps)
		}
	})

	t.Run("pre_type_three_failures_returns_409_screen_changed", func(t *testing.T) {
		_, _, sleeps := withUXStep2FakeClock(t)
		var sends atomic.Int32
		env, lh := newUXStep2TestEnv(
			t,
			claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return claudeEmptyScreen, 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: 10, Stage: "pre_type", Reason: "screen_changed"}
			},
		)
		rec := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		code, _, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "screen_changed" {
			t.Fatalf("got (%d, %q), want 409 screen_changed", rec.Code, code)
		}
		if sends.Load() != 3 || len(*sleeps) != 2 {
			t.Fatalf("sends=%d sleeps=%v, want 3 sends and 2 sleeps", sends.Load(), *sleeps)
		}
	})

	t.Run("after_type_and_after_enter_never_retry", func(t *testing.T) {
		for _, stage := range []string{"after_type", "before_enter", "after_enter", ""} {
			t.Run("stage_"+stage, func(t *testing.T) {
				_, _, sleeps := withUXStep2FakeClock(t)
				var sends atomic.Int32
				env, lh := newUXStep2TestEnv(
					t,
					claudeLocate,
					func(cmd string) (string, uint32) {
						if strings.Contains(cmd, "capture-pane") {
							return claudeEmptyScreen, 0
						}
						return claudeLocate(), 0
					},
					func(p proto.PaneSendParams) proto.PaneSendResult {
						sends.Add(1)
						return proto.PaneSendResult{Exit: 10, Stage: stage, Reason: "screen_changed"}
					},
				)
				rec := callUXStep2Press(env, lh, "send", map[string]any{
					"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
				})
				code, _, _ := decodeErrResp(t, rec)
				if rec.Code != http.StatusConflict || code != "screen_changed" {
					t.Fatalf("stage=%q: got (%d, %q), want 409 screen_changed", stage, rec.Code, code)
				}
				if sends.Load() != 1 || len(*sleeps) != 0 {
					t.Fatalf("stage=%q must NEVER retry: sends=%d sleeps=%v", stage, sends.Load(), *sleeps)
				}
			})
		}
	})

	t.Run("non_plain_send_actions_never_retry_pre_type_screen_changed", func(t *testing.T) {
		_, _, sleeps := withUXStep2FakeClock(t)
		var sends atomic.Int32
		var scr atomic.Value
		scr.Store(claudeDraftScreen)
		env, lh := newUXStep2TestEnv(
			t,
			claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return scr.Load().(string), 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: 10, Stage: "pre_type", Reason: "screen_changed"}
			},
		)
		// 1. box_draft clear
		rec1 := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID,
			"action": "clear", "digest": boxDigest(claudeDraftScreen),
		})
		if code, _, _ := decodeErrResp(t, rec1); rec1.Code != http.StatusConflict || code != "screen_changed" {
			t.Fatalf("box_draft: got (%d, %q)", rec1.Code, code)
		}
		// 2. sent_enter
		rec2 := callUXStep2Press(env, lh, "sent_enter", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "draft in terminal",
		})
		if code, _, _ := decodeErrResp(t, rec2); rec2.Code != http.StatusConflict || code != "screen_changed" {
			t.Fatalf("sent_enter: got (%d, %q)", rec2.Code, code)
		}
		// 3. queue send
		scr.Store(claudeEmptyScreen)
		rec3 := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello", "queue": true,
		})
		if code, _, _ := decodeErrResp(t, rec3); rec3.Code != http.StatusConflict || code != "screen_changed" {
			t.Fatalf("queue send: got (%d, %q)", rec3.Code, code)
		}
		if sends.Load() != 3 || len(*sleeps) != 0 {
			t.Fatalf("non-plain sends must never retry screen_changed: sends=%d sleeps=%v", sends.Load(), *sleeps)
		}
	})
}

func TestUXStep2_BoxDraftExpectedTextWithdraw(t *testing.T) {
	const (
		claudeSID = "33333333-4444-4555-8666-777777777777"
		codexSID  = "44444444-5555-4666-8777-888888888888"
		agySID    = "55555555-6666-4777-8888-999999999999"
	)

	t.Run("claude_exact_match_clears_without_digest_and_modified_returns_409_draft_modified", func(t *testing.T) {
		draftScreen := "────────────────────\n❯ hello claude draft\n────────────────────\n"
		foldedScreen := "────────────────────\n❯ [Pasted text #1 +5 lines]\n────────────────────\n"
		var curScreen atomic.Value
		curScreen.Store(draftScreen)
		var lastGate atomic.Value
		var sends atomic.Int32

		claudeLocate := func() string {
			return "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00" +
				"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + claudeSID + "\nlog=/tmp/c.jsonl\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
		}
		env, lh := newUXStep2TestEnv(
			t,
			claudeLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return curScreen.Load().(string), 0
				}
				return claudeLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				lastGate.Store(p.Gate)
				return proto.PaneSendResult{Exit: 0}
			},
		)

		// 1. Exact match without digest -> 200 OK with host-side box:<curDigest> gate.
		rec := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID,
			"action": "clear", "expected_text": "hello claude draft",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("exact match clear: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if sends.Load() != 1 || lastGate.Load().(string) != "box:"+boxDigest(draftScreen) {
			t.Fatalf("sends=%d gate=%v, want 1 and box:%s", sends.Load(), lastGate.Load(), boxDigest(draftScreen))
		}

		// 2. Modified draft in terminal -> 409 draft_modified, 0 additional PaneSend calls.
		rec2 := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID,
			"action": "clear", "expected_text": "different original text",
		})
		code2, _, _ := decodeErrResp(t, rec2)
		if rec2.Code != http.StatusConflict || code2 != "draft_modified" {
			t.Fatalf("modified draft: got (%d, %q), want 409 draft_modified", rec2.Code, code2)
		}
		if sends.Load() != 1 {
			t.Fatalf("modified draft must NOT call PaneSend: sends=%d", sends.Load())
		}

		// 3. Folded paste -> 409 draft_modified, 0 additional PaneSend calls.
		curScreen.Store(foldedScreen)
		rec3 := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID,
			"action": "clear", "expected_text": "[Pasted text #1 +5 lines]",
		})
		code3, _, _ := decodeErrResp(t, rec3)
		if rec3.Code != http.StatusConflict || code3 != "draft_modified" {
			t.Fatalf("folded paste: got (%d, %q), want 409 draft_modified", rec3.Code, code3)
		}
		if sends.Load() != 1 {
			t.Fatalf("folded paste must NOT call PaneSend: sends=%d", sends.Load())
		}

		// 4. expected_text rejected for action=="send" -> 400 bad_request.
		rec4 := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID,
			"action": "send", "expected_text": "hello claude draft",
		})
		if rec4.Code != http.StatusBadRequest {
			t.Fatalf("expected_text on send: status=%d, want 400", rec4.Code)
		}
	})

	t.Run("codex_exact_match_clears_and_modified_or_folded_returns_409_draft_modified", func(t *testing.T) {
		codexDraft := "Some output\n\n› check this api\n\n  gpt-5.4 high · ~/proj\n"
		codexFolded := "Some output\n\n› [Pasted Content 1200 chars]\n\n  gpt-5.4 high · ~/proj\n"
		var curScreen atomic.Value
		curScreen.Store(codexDraft)
		var lastGate atomic.Value
		var sends atomic.Int32

		codexLocate := func() string {
			return "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00" +
				"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + codexSID + "\nlog=/home/alice/.codex/sessions/2026/12/22/rollout-2026-12-22T00-00-00-" + codexSID + ".jsonl\nagent=codex\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
		}
		env, lh := newUXStep2TestEnv(
			t,
			codexLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return curScreen.Load().(string), 0
				}
				return codexLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				lastGate.Store(p.Gate)
				return proto.PaneSendResult{Exit: 0}
			},
		)

		rec := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": codexSID,
			"action": "clear", "expected_text": "check this api",
		})
		_, wantDig, _ := screenOf([]byte(codexDraft))
		if rec.Code != http.StatusOK || sends.Load() != 1 || lastGate.Load().(string) != "cscreen:"+wantDig {
			t.Fatalf("codex exact clear: status=%d sends=%d gate=%v body=%s", rec.Code, sends.Load(), lastGate.Load(), rec.Body.String())
		}

		recMod := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": codexSID,
			"action": "clear", "expected_text": "check other api",
		})
		if code, _, _ := decodeErrResp(t, recMod); recMod.Code != http.StatusConflict || code != "draft_modified" || sends.Load() != 1 {
			t.Fatalf("codex modified: status=%d code=%q sends=%d", recMod.Code, code, sends.Load())
		}

		curScreen.Store(codexFolded)
		recFold := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": codexSID,
			"action": "clear", "expected_text": "check this api",
		})
		if code, _, _ := decodeErrResp(t, recFold); recFold.Code != http.StatusConflict || code != "draft_modified" || sends.Load() != 1 {
			t.Fatalf("codex folded: status=%d code=%q sends=%d", recFold.Code, code, sends.Load())
		}
	})

	t.Run("agy_exact_match_clears_and_modified_or_attachment_returns_409_draft_modified", func(t *testing.T) {
		rule := strings.Repeat("─", 40)
		agyDraft := "Done.\n" + rule + "\n> hello agy draft\n" + rule + "\n"
		agyAttach := "Done.\n" + rule + "\n  📎 1 image\n> hello agy draft\n" + rule + "\n"
		var curScreen atomic.Value
		curScreen.Store(agyDraft)
		var lastGate atomic.Value
		var lastKeys atomic.Value
		var sends atomic.Int32

		agyLocate := func() string {
			return "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00" +
				"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + agySID + "\nlog=/home/alice/.gemini/antigravity-cli/brain/" + agySID + "/.system_generated/logs/transcript_full.jsonl\nagent=agy\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
		}
		env, lh := newUXStep2TestEnv(
			t,
			agyLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return curScreen.Load().(string), 0
				}
				return agyLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				lastGate.Store(p.Gate)
				lastKeys.Store(strings.Join(p.Keys, ","))
				return proto.PaneSendResult{Exit: 0}
			},
		)

		rec := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": agySID,
			"action": "clear", "expected_text": "hello agy draft",
		})
		if rec.Code != http.StatusOK || sends.Load() != 1 || !strings.HasPrefix(lastGate.Load().(string), "abox:") || lastKeys.Load().(string) != "agy_clear_draft" {
			t.Fatalf("agy exact clear: status=%d sends=%d gate=%v keys=%v body=%s", rec.Code, sends.Load(), lastGate.Load(), lastKeys.Load(), rec.Body.String())
		}

		recMod := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": agySID,
			"action": "clear", "expected_text": "hello agy edited",
		})
		if code, _, _ := decodeErrResp(t, recMod); recMod.Code != http.StatusConflict || code != "draft_modified" || sends.Load() != 1 {
			t.Fatalf("agy modified: status=%d code=%q sends=%d", recMod.Code, code, sends.Load())
		}

		curScreen.Store(agyAttach)
		recAtt := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": agySID,
			"action": "clear", "expected_text": "hello agy draft",
		})
		if code, _, _ := decodeErrResp(t, recAtt); recAtt.Code != http.StatusConflict || code != "draft_modified" || sends.Load() != 1 {
			t.Fatalf("agy attachment: status=%d code=%q sends=%d", recAtt.Code, code, sends.Load())
		}
	})
}
