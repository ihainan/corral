package web

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	corraldagent "github.com/ihainan/corral/internal/corrald/agent"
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
				if rec.Code != http.StatusConflict || code != "agent_changed" || ex["reason"] != "initial_session_created" || ex["verified_session"] != newSID {
					t.Fatalf("got (%d, %q, %v), want 409 agent_changed reason=initial_session_created verified_session=%s", rec.Code, code, body, newSID)
				}
			})
		}
	})

	t.Run("require_initial_session_rechecks_zero_history_before_sending", func(t *testing.T) {
		claudeEmptyScreen := "────────────────────\n❯ \n────────────────────\n"
		wantLog := logPathFor("claude", newSID)
		var logBody atomic.Value
		logBody.Store("")
		withInitialSessionLogHook(t, func(_ context.Context, _ *term.Session, agent, logPath string) ([]byte, bool) {
			if agent == "claude" && logPath == wantLog {
				return []byte(logBody.Load().(string)), true
			}
			return nil, false
		})
		var sends atomic.Int32
		env, lh := newUXStep2TestEnv(
			t,
			locateFor("claude", 100, 200, newSID, wantLog, 1700000000, 1700000005),
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return claudeEmptyScreen, 0
				}
				return "", 0
			},
			func(proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: 0}
			},
		)

		// 1) Still empty 0-turn session -> require_initial_session=true succeeds (200 OK).
		recOK := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": newSID,
			"text": "hello", "require_initial_session": true,
		})
		if recOK.Code != http.StatusOK || sends.Load() != 1 {
			t.Fatalf("empty session require_initial_session: status=%d sends=%d body=%s", recOK.Code, sends.Load(), recOK.Body.String())
		}

		// 2) Meanwhile a user message landed in the session -> require_initial_session=true refuses with plain 409 agent_changed (0 extra sends).
		logBody.Store(`{"type":"user","uuid":"u1","timestamp":"2026-12-22T00:00:00Z","message":{"role":"user","content":"already wrote"}}` + "\n")
		recRefused := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": newSID,
			"text": "hello", "require_initial_session": true,
		})
		code, _, resp := decodeErrResp(t, recRefused)
		ex, _ := resp["extra"].(map[string]any)
		if recRefused.Code != http.StatusConflict || code != "agent_changed" || ex["reason"] != nil || sends.Load() != 1 {
			t.Fatalf("non-empty session with require_initial_session must refuse without initial_session_created: got (%d, %q, %v) sends=%d", recRefused.Code, code, resp, sends.Load())
		}

		// 3) require_initial_session rejected on non-send actions.
		recBad := callUXStep2Press(env, lh, "interrupt", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": newSID, "require_initial_session": true,
		})
		if recBad.Code != http.StatusBadRequest {
			t.Fatalf("require_initial_session on interrupt: status=%d, want 400", recBad.Code)
		}
	})

	t.Run("non_empty_history_or_fork_or_partial_json_never_marked_initial", func(t *testing.T) {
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
				"claude_truncated_trailing_json",
				"claude",
				`{"type":"system","subtype":"init"}` + "\n" + `{"type":"user","message":{"role":"user","content":"half`,
			},
			{
				"codex_has_user_turn",
				"codex",
				`{"type":"event_msg","timestamp":"2026-12-22T00:00:00Z","payload":{"type":"user_message","message":"previous turn"}}` + "\n",
			},
			{
				"codex_history_base_rewind_or_fork",
				"codex",
				`{"type":"session_meta","payload":{"id":"` + newSID + `","history_mode":"paginated","history_base":{"thread_id":"` + oldSID + `","end_byte_offset":128,"end_ordinal_exclusive":4}}}` + "\n",
			},
			{
				"codex_forked_from_id",
				"codex",
				`{"type":"session_meta","payload":{"id":"` + newSID + `","forked_from_id":"` + oldSID + `"}}` + "\n",
			},
			{
				"codex_unpaired_response_item",
				"codex",
				`{"type":"session_meta","payload":{"id":"` + newSID + `"}}` + "\n" + `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}}` + "\n",
			},
			{
				"agy_has_user_input_step",
				"agy",
				`{"step_index":0,"step_type":"USER_INPUT","user_input":{"items":[{"text":"hi"}]}}` + "\n",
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
					t.Fatalf("%s must NOT set initial_session_created: got (%d, %q, %v)", tc.name, rec.Code, code, body)
				}
			})
		}

		// Verify initialSessionLogCommand checks non-symlink, regular file, and /proc/$pid mtime.
		cmd := initialSessionLogCommand(1234, "/home/alice/.codex/sessions/2026/12/22/rollout-x.jsonl", 262144)
		for _, want := range []string{`[ ! -L "$1" ]`, `[ -f "$1" ]`, `[ ! -L "${1%/*}" ]`, `/proc/$2`, `'1234'`} {
			if !strings.Contains(cmd, want) {
				t.Fatalf("initialSessionLogCommand missing %q: %s", want, cmd)
			}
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

	t.Run("mixed_exit24_and_exit10_respect_combined_cap_of_2_retries", func(t *testing.T) {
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
				if n%2 == 1 {
					return proto.PaneSendResult{Exit: exitCheckFailed, Reason: "check_failed"}
				}
				return proto.PaneSendResult{Exit: 10, Stage: "pre_type", Reason: "screen_changed"}
			},
		)
		rec := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID, "text": "hello",
		})
		if rec.Code != http.StatusConflict {
			t.Fatalf("mixed retries: status=%d, want 409", rec.Code)
		}
		if sends.Load() != 3 || len(*sleeps) != 2 {
			t.Fatalf("mixed exit 24 + exit 10 must cap at 2 retries (3 attempts): sends=%d sleeps=%v", sends.Load(), *sleeps)
		}
	})

	t.Run("real_corrald_afree_producer_transient_empty_chrome_redraw_retries_and_succeeds", func(t *testing.T) {
		_, _, sleeps := withUXStep2FakeClock(t)
		const agySID = "55555555-6666-4777-8888-999999999999"
		ruleA := strings.Repeat("─", 40)
		ruleB := strings.Repeat("─", 44)
		// Gateway pre-read sees 40-col empty box, host sees transient 44-col redraw (e.g. pane resize,
		// box still provably empty!) on attempt 1 -> real corraldagent.PaneSender returns Exit=10
		// Stage="pre_type" KeysSent=0 Reason="screen_changed"; gateway retries once (180ms), re-reads
		// 44-col screen, and real PaneSender matches afree:<digestB>, pastes, presses enter -> 200 OK!
		screenA := "Done.\n" + ruleA + "\n> \x1b[90mType your message\x1b[0m\n" + ruleA + "\n"
		screenB := "Done.\n" + ruleB + "\n> \x1b[90mType your message\x1b[0m\n" + ruleB + "\n"
		screenDraft := "Done.\n" + ruleB + "\n> user typed real draft\n" + ruleB + "\n"

		home := t.TempDir()
		procRoot := t.TempDir()
		const (
			pid   int64 = 51001
			start int64 = 9876543
		)
		presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
		if err := os.MkdirAll(presDir, 0o755); err != nil {
			t.Fatal(err)
		}
		lockPath := filepath.Join(presDir, agySID+".lock")
		if err := os.WriteFile(lockPath, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		pdir := filepath.Join(procRoot, strconv.FormatInt(pid, 10))
		if err := os.MkdirAll(filepath.Join(pdir, "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(pdir, "comm"), []byte("agy\n"), 0o644)
		_ = os.WriteFile(filepath.Join(pdir, "cmdline"), []byte("agy\x00"), 0o644)
		statLine := fmt.Sprintf("%d (agy) S 1 %d 1 0 %d 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0\n", pid, pid, pid, start)
		_ = os.WriteFile(filepath.Join(pdir, "stat"), []byte(statLine), 0o644)
		_ = os.WriteFile(filepath.Join(pdir, "environ"), []byte(fmt.Sprintf("HOME=%s\x00HERDR_PANE_ID=w1:p1\x00", home)), 0o644)
		if err := os.Symlink(lockPath, filepath.Join(pdir, "fd", "7")); err != nil {
			t.Fatal(err)
		}

		// Start a real Unix socket fake herdr server for the real corraldagent.PaneSender.
		sockDir, err := os.MkdirTemp("", "ux2-hd-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sock := filepath.Join(sockDir, "h.sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })

		var hostMu sync.Mutex
		curHostScreen := screenB
		var pastedTexts []string
		var sentKeys []string
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					sc := bufio.NewScanner(c)
					if !sc.Scan() {
						return
					}
					var req struct {
						ID     string         `json:"id"`
						Method string         `json:"method"`
						Params map[string]any `json:"params"`
					}
					if json.Unmarshal(sc.Bytes(), &req) != nil {
						return
					}
					var res any = map[string]any{"ok": true}
					hostMu.Lock()
					switch req.Method {
					case "pane.read":
						res = map[string]any{"read": map[string]any{"text": curHostScreen}}
					case "pane.send_text":
						if s, ok := req.Params["text"].(string); ok {
							pastedTexts = append(pastedTexts, s)
							pasted := strings.TrimSuffix(strings.TrimPrefix(s, "\x1b[200~"), "\x1b[201~")
							curHostScreen = "Done.\n" + ruleB + "\n> " + pasted + "\n" + ruleB + "\n"
						}
					case "pane.send_keys":
						if ks, ok := req.Params["keys"].([]any); ok {
							for _, k := range ks {
								sentKeys = append(sentKeys, fmt.Sprint(k))
							}
						}
						// Simulate agy consuming the submitted message and clearing the input box.
						curHostScreen = screenB
					}
					hostMu.Unlock()
					b, _ := json.Marshal(map[string]any{"id": req.ID, "result": res})
					_, _ = c.Write(append(b, '\n'))
				}(conn)
			}
		}()

		uid := uint32(os.Geteuid())
		loc, err := corraldagent.NewLocator(corraldagent.LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := corraldagent.NewPathValidator(home, uid, procRoot)
		val.UpdateHerdrSockets(corraldagent.LocateScopeFull, []string{sock})
		ps := corraldagent.NewPaneSender(loc, val, corraldagent.NewTmuxExecutor(home), corraldagent.NewHerdrExecutorForTest(uid, procRoot, val))
		ps.SetRuntimeDirForTest(t.TempDir())
		ps.SetSleepForTest(func(context.Context, time.Duration) error { return nil })

		agyLocate := func() string {
			return fmt.Sprintf("panetty=/dev/pts/1\x00pid=%d\nstart=%d\nprocstart=%d\nfg=1\nsid=%s\nlog=%s/.gemini/antigravity-cli/brain/%s/.system_generated/logs/transcript_full.jsonl\ncwd=/repo\nagent=agy\nanc=50:bash,10:herdr\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=%s\ntty=/dev/pts/1\x00",
				pid, start, start, agySID, home, agySID, sock)
		}

		var gwCaptures atomic.Int32
		var hostCalls atomic.Int32
		var firstRes proto.PaneSendResult
		env, lh := newUXStep2TestEnv(
			t,
			agyLocate,
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "pane read") || strings.Contains(cmd, "herdr") || strings.Contains(cmd, "capture-pane") {
					n := gwCaptures.Add(1)
					if n == 1 {
						return screenA, 0
					}
					hostMu.Lock()
					out := curHostScreen
					hostMu.Unlock()
					return out, 0
				}
				return agyLocate(), 0
			},
			func(p proto.PaneSendParams) proto.PaneSendResult {
				n := hostCalls.Add(1)
				res := ps.Send(context.Background(), p)
				if n == 1 {
					firstRes = res
				}
				return res
			},
		)
		env.sess.SetPersistence(store.PersistHerdr)
		env.srv.herdrSocks = herdrSockets{path: map[string]string{env.sess.ID: sock}}

		// 1) Transient chrome redraw (14% -> 15%, box still empty):
		//    Real PaneSender.Send returns Exit=10, Stage="pre_type", KeysSent=0, Reason="screen_changed".
		//    Gateway retries once (180ms), re-reads 15% screen, and real PaneSender sends & returns Exit=0 -> 200 OK!
		rec := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "w1:p1", "pid": pid, "start": start, "session": agySID, "text": "hello agy",
		})
		if firstRes.Exit != 10 || firstRes.Stage != "pre_type" || firstRes.KeysSent != 0 || firstRes.Reason != "screen_changed" {
			t.Fatalf("real PaneSender attempt 1 = %+v, want exit=10 stage=pre_type keys_sent=0 reason=screen_changed", firstRes)
		}
		if rec.Code != http.StatusOK || hostCalls.Load() != 2 || len(*sleeps) != 1 || (*sleeps)[0] != 180*time.Millisecond {
			t.Fatalf("afree transient chrome retry: status=%d hostCalls=%d sleeps=%v body=%s", rec.Code, hostCalls.Load(), *sleeps, rec.Body.String())
		}
		hostMu.Lock()
		gotPasted := append([]string(nil), pastedTexts...)
		hostMu.Unlock()
		if len(gotPasted) != 1 || !strings.Contains(gotPasted[0], "hello agy") {
			t.Fatalf("expected exactly 1 paste of 'hello agy', got %v", gotPasted)
		}

		// 2) Real user draft appeared -> real PaneSender returns Exit 17 draft, ZERO retries, ZERO pastes!
		gwCaptures.Store(0)
		hostCalls.Store(0)
		*sleeps = nil
		hostMu.Lock()
		curHostScreen = screenDraft
		pastedTexts = nil
		hostMu.Unlock()
		rec2 := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "w1:p1", "pid": pid, "start": start, "session": agySID, "text": "hello agy",
		})
		if code, _, _ := decodeErrResp(t, rec2); rec2.Code != http.StatusConflict || code != "draft" || hostCalls.Load() != 1 || len(*sleeps) != 0 {
			t.Fatalf("afree real draft must NOT retry: status=%d code=%q hostCalls=%d sleeps=%v", rec2.Code, code, hostCalls.Load(), *sleeps)
		}
		hostMu.Lock()
		gotPasted2 := len(pastedTexts)
		hostMu.Unlock()
		if gotPasted2 != 0 {
			t.Fatalf("afree real draft must send 0 pastes, got %d", gotPasted2)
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

		// 1. Exact match without digest -> 200 OK with whitespace-preserving host-side rawbox:<rawDigest> gate.
		rec := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID,
			"action": "clear", "expected_text": "hello claude draft",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("exact match clear: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if sends.Load() != 1 || lastGate.Load().(string) != "rawbox:"+boxRawDigest(draftScreen) {
			t.Fatalf("sends=%d gate=%v, want 1 and rawbox:%s", sends.Load(), lastGate.Load(), boxRawDigest(draftScreen))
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

		// 4. P1-4: double spaces, short-line newlines, and picture paths must return 409 draft_modified (0 keys).
		doubleSpaceScreen := "────────────────────\n❯ a  b\n────────────────────\n"
		curScreen.Store(doubleSpaceScreen)
		recSpace := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID,
			"action": "clear", "expected_text": "a b",
		})
		if code, _, _ := decodeErrResp(t, recSpace); recSpace.Code != http.StatusConflict || code != "draft_modified" || sends.Load() != 1 {
			t.Fatalf("claude double-space mismatch: status=%d code=%q sends=%d", recSpace.Code, code, sends.Load())
		}

		shortNewlineScreen := "────────────────────────────────────────\n❯ a\n  b\n────────────────────────────────────────\n"
		curScreen.Store(shortNewlineScreen)
		recNL := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID,
			"action": "clear", "expected_text": "a b",
		})
		if code, _, _ := decodeErrResp(t, recNL); recNL.Code != http.StatusConflict || code != "draft_modified" || sends.Load() != 1 {
			t.Fatalf("claude short-line newline mismatch: status=%d code=%q sends=%d", recNL.Code, code, sends.Load())
		}

		imgScreen := "────────────────────\n❯ [Image #1] check this\n────────────────────\n"
		curScreen.Store(imgScreen)
		recImg := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": claudeSID,
			"action": "clear", "expected_text": "/tmp/shot.png check this",
		})
		if code, _, _ := decodeErrResp(t, recImg); recImg.Code != http.StatusConflict || code != "draft_modified" || sends.Load() != 1 {
			t.Fatalf("claude image replacement must refuse: status=%d code=%q sends=%d", recImg.Code, code, sends.Load())
		}

		// 5. expected_text rejected for action=="send" -> 400 bad_request.
		curScreen.Store(draftScreen)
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

		// P1-3 & P1-4a: blank line + appended paragraph, footer-with-[Image #1],
		// wide/unknown-width explicit 20+ char newline, double spaces, or picture paths MUST return 409 draft_modified (0 keys).
		for _, tc := range []struct {
			name string
			scr  string
			want string
		}{
			{"blank_line_extra_para", "› 继续\n\n  新增段落\n", "继续"},
			{"blank_line_image_token", "› 继续\n\n  [Image #1]\n", "继续"},
			{"footer_line_with_image_token", "› 继续\n\n  ? for shortcuts  [Image #1]\n", "继续"},
			{"footer_line_with_pasted_token", "› 继续\n\n  ? for shortcuts  [Pasted Content 90 chars]\n", "继续"},
			{"wide_explicit_newline_20plus_chars", "› abcdefghijklmnopqrst\n  xyz\n\n  ? for shortcuts\n", "abcdefghijklmnopqrst xyz"},
			{"double_space_mismatch", "› a  b\n\n  ? for shortcuts\n", "a b"},
			{"short_newline_mismatch", "› a\n  b\n\n  ? for shortcuts\n", "a b"},
			{"picture_path_rejected", "› [Image #1] ok\n\n  ? for shortcuts\n", "/tmp/a.png ok"},
		} {
			curScreen.Store(tc.scr)
			recBad := callUXStep2Press(env, lh, "box_draft", map[string]any{
				"pane": "%0", "pid": 100, "start": 200, "session": codexSID,
				"action": "clear", "expected_text": tc.want,
			})
			if code, _, _ := decodeErrResp(t, recBad); recBad.Code != http.StatusConflict || code != "draft_modified" || sends.Load() != 1 {
				t.Fatalf("codex %s: status=%d code=%q sends=%d, want 409 draft_modified with 0 extra sends", tc.name, recBad.Code, code, sends.Load())
			}
		}

		// P1-4a: direct width checks — 120-col and unknown (0) reject 20-char explicit newline;
		// genuine 22-col soft wrap (availWidth=20) accepts it.
		wrapped20 := "› abcdefghijklmnopqrst\n  xyz\n\n  ? for shortcuts\n"
		if codexDraftMatchesExpected(wrapped20, "abcdefghijklmnopqrst xyz", 120) {
			t.Fatal("120-col codex screen must NOT treat 20-char newline as soft wrap")
		}
		if codexDraftMatchesExpected(wrapped20, "abcdefghijklmnopqrst xyz", 0) {
			t.Fatal("unknown-col codex screen must NOT treat 20-char newline as soft wrap")
		}
		if !codexDraftMatchesExpected(wrapped20, "abcdefghijklmnopqrst xyz", 22) {
			t.Fatal("22-col codex screen should accept genuine soft wrap at col 20")
		}

		// Genuine multi-paragraph draft without footer matches verbatim -> 200 OK.
		curScreen.Store("› 第一段\n\n  第二段\n")
		recMulti := callUXStep2Press(env, lh, "box_draft", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": codexSID,
			"action": "clear", "expected_text": "第一段\n\n第二段",
		})
		if recMulti.Code != http.StatusOK || sends.Load() != 2 {
			t.Fatalf("codex genuine multi-paragraph match: status=%d sends=%d body=%s", recMulti.Code, sends.Load(), recMulti.Body.String())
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

	t.Run("claude_rawbox_host_whitespace_parity_and_corrald_refusal", func(t *testing.T) {
		scrSingle := "────────────────────\n❯ a b\n────────────────────\n"
		scrDouble := "────────────────────\n❯ a  b\n────────────────────\n"
		scrIndent := "────────────────────\n❯   a b\n────────────────────\n"
		scrNbspPad := "────────────────────\n❯\u00a0a  b   \n────────────────────\n"

		// Old boxDigest collides on single vs double space; boxRawDigest distinguishes them!
		if boxDigest(scrSingle) != boxDigest(scrDouble) {
			t.Fatal("sanity: expected legacy boxDigest to collapse spaces")
		}
		if boxRawDigest(scrSingle) == boxRawDigest(scrDouble) {
			t.Fatal("boxRawDigest MUST distinguish 'a b' vs 'a  b'")
		}
		if boxRawDigest(scrSingle) == boxRawDigest(scrIndent) {
			t.Fatal("boxRawDigest MUST distinguish 'a b' vs '  a b'")
		}
		if boxRawDigest(scrDouble) != boxRawDigest(scrNbspPad) {
			t.Fatal("boxRawDigest must strip single NBSP after ❯ and trailing right-margin spaces identically")
		}

		// Verify host AWK script (claudeBoxRawAwk) matches Go boxRawDigest byte-for-byte.
		if awkBin, err := exec.LookPath("awk"); err == nil {
			for name, scr := range map[string]string{
				"single":  scrSingle,
				"double":  scrDouble,
				"indent":  scrIndent,
				"nbspPad": scrNbspPad,
			} {
				cmd := exec.Command(awkBin, claudeBoxRawAwk)
				cmd.Stdin = strings.NewReader(strings.TrimRight(scr, "\n") + "\n")
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("awk claudeBoxRawAwk(%s): %v", name, err)
				}
				sum := sha256.Sum256(out)
				if hex.EncodeToString(sum[:]) != boxRawDigest(scr) {
					t.Fatalf("awk vs Go boxRawDigest mismatch on %s: awk=%q", name, string(out))
				}
			}
		}

		// Verify real corraldagent.PaneSender rawbox:<rawDigest> accepts exact match
		// and refuses space-mutated draft with Exit=10 and 0 keys sent!
		const sid = "77777777-8888-4999-8aaa-bbbbbbbbbbbb"
		home := t.TempDir()
		procRoot := t.TempDir()
		const (
			pid   int64 = 52002
			start int64 = 1234567
		)
		pdir := filepath.Join(procRoot, strconv.FormatInt(pid, 10))
		if err := os.MkdirAll(filepath.Join(pdir, "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(pdir, "comm"), []byte("claude\n"), 0o644)
		_ = os.WriteFile(filepath.Join(pdir, "cmdline"), []byte("claude\x00"), 0o644)
		_ = os.WriteFile(filepath.Join(pdir, "stat"), []byte(fmt.Sprintf("%d (claude) S 1 %d 1 0 %d 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0\n", pid, pid, pid, start)), 0o644)
		_ = os.WriteFile(filepath.Join(pdir, "environ"), []byte(fmt.Sprintf("HOME=%s\x00HERDR_PANE_ID=w1:p1\x00", home)), 0o644)
		sessDir := filepath.Join(home, ".claude", "sessions")
		_ = os.MkdirAll(sessDir, 0o755)
		_ = os.WriteFile(filepath.Join(sessDir, fmt.Sprintf("%d.json", pid)), []byte(`{"pid":52002,"sessionId":"`+sid+`","status":"idle"}`), 0o600)

		sockDir, err := os.MkdirTemp("", "ux2-rb-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sock := filepath.Join(sockDir, "h.sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })

		var mu sync.Mutex
		curScr := scrDouble // mutated to "a  b" before host Ctrl+C!
		var sentKeys []string
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					sc := bufio.NewScanner(c)
					if !sc.Scan() {
						return
					}
					var req struct {
						ID     string         `json:"id"`
						Method string         `json:"method"`
						Params map[string]any `json:"params"`
					}
					if json.Unmarshal(sc.Bytes(), &req) != nil {
						return
					}
					var res any = map[string]any{"ok": true}
					mu.Lock()
					switch req.Method {
					case "pane.read":
						res = map[string]any{"read": map[string]any{"text": curScr}}
					case "pane.send_keys":
						if ks, ok := req.Params["keys"].([]any); ok {
							for _, k := range ks {
								sentKeys = append(sentKeys, fmt.Sprint(k))
							}
						}
					}
					mu.Unlock()
					b, _ := json.Marshal(map[string]any{"id": req.ID, "result": res})
					_, _ = c.Write(append(b, '\n'))
				}(conn)
			}
		}()

		uid := uint32(os.Geteuid())
		loc, err := corraldagent.NewLocator(corraldagent.LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := corraldagent.NewPathValidator(home, uid, procRoot)
		val.UpdateHerdrSockets(corraldagent.LocateScopeFull, []string{sock})
		ps := corraldagent.NewPaneSender(loc, val, corraldagent.NewTmuxExecutor(home), corraldagent.NewHerdrExecutorForTest(uid, procRoot, val))
		ps.SetRuntimeDirForTest(t.TempDir())
		ps.SetSleepForTest(func(context.Context, time.Duration) error { return nil })

		// 1) Gateway hashed "a b", terminal was mutated to "a  b" -> Exit 10, 0 keys sent!
		resMut := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     sid,
			LenSpec: "keys",
			Keys:    []string{"ctrl+c"},
			Gate:    "rawbox:" + boxRawDigest(scrSingle),
		})
		if resMut.Exit != 10 || resMut.KeysSent != 0 {
			t.Fatalf("rawbox mutated space: got exit=%d keysSent=%d, want exit=10 keysSent=0", resMut.Exit, resMut.KeysSent)
		}
		mu.Lock()
		gotKeys := len(sentKeys)
		mu.Unlock()
		if gotKeys != 0 {
			t.Fatalf("rawbox mutated space sent keys: %v", sentKeys)
		}

		// 2) Exact match ("a b" on host) -> Exit 0 and sends ctrl+c!
		mu.Lock()
		curScr = scrSingle
		mu.Unlock()
		resOK := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     sid,
			LenSpec: "keys",
			Keys:    []string{"ctrl+c"},
			Gate:    "rawbox:" + boxRawDigest(scrSingle),
		})
		if resOK.Exit != 0 {
			t.Fatalf("rawbox exact match: got %+v, want exit=0", resOK)
		}
	})

	t.Run("initial_session_log_command_fail_closed_and_agy_zero_line", func(t *testing.T) {
		// P1-1: agy rejects any non-empty JSON line (even untyped objects).
		if initialSessionLogHasZeroUserTurns("agy", []byte(`{"foo":"bar"}`+"\n")) {
			t.Fatal("agy must reject untyped non-empty JSON lines as non-initial")
		}
		if !initialSessionLogHasZeroUserTurns("agy", []byte("  \n")) {
			t.Fatal("agy should allow completely empty initial log")
		}

		// Execute real initialSessionLogCommand shell script locally against real files.
		dir := t.TempDir()
		fresh := filepath.Join(dir, "fresh.jsonl")
		if err := os.WriteFile(fresh, []byte(`{"type":"session_meta"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		stale := filepath.Join(dir, "stale.jsonl")
		if err := os.WriteFile(stale, []byte(`{"type":"session_meta"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		oldTime := time.Now().Add(-60 * time.Second)
		if err := os.Chtimes(stale, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}

		myPID := int64(os.Getpid())
		// 1) Fresh log + valid /proc/<pid> -> exit 0 and returns file content.
		out, err := exec.Command("sh", "-c", initialSessionLogCommand(myPID, fresh, 1024)).Output()
		if err != nil || strings.TrimSpace(string(out)) != `{"type":"session_meta"}` {
			t.Fatalf("fresh log failed: err=%v out=%q", err, string(out))
		}
		// 2) Missing /proc/<pid> -> fail closed (exit 3).
		if err := exec.Command("sh", "-c", initialSessionLogCommand(99999999, fresh, 1024)).Run(); err == nil {
			t.Fatal("missing /proc/<pid> MUST fail closed")
		}
		// 3) pid == 0 -> fail closed (exit 3).
		if err := exec.Command("sh", "-c", initialSessionLogCommand(0, fresh, 1024)).Run(); err == nil {
			t.Fatal("pid == 0 MUST fail closed")
		}
		// 4) Stale log (> 30s old) -> fail closed (exit 4).
		if err := exec.Command("sh", "-c", initialSessionLogCommand(myPID, stale, 1024)).Run(); err == nil {
			t.Fatal("stale log (>30s old) MUST fail closed")
		}
	})
}
