package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/ihainan/corral/internal/store"
)

type sshFallbackReplyFixture struct {
	env           *fakeGatedEnv
	sid           string
	logPath       string
	loginHash     string
	paneSendCalls atomic.Int32
	sshSendCalls  atomic.Int32

	mu           sync.Mutex
	lastPaneSend proto.PaneSendParams
	logFn        func() string
	screenFn     func() string
	liveScreenFn func() string
}

func newSSHFallbackReplyFixture(t *testing.T, withCorrald bool, initialScreen, initialLog string) *sshFallbackReplyFixture {
	t.Helper()
	sid := "55555555-5555-4555-8555-555555555555"
	logPath := "/home/u/.claude/projects/-repo/" + sid + ".jsonl"
	locateOut := "tmux=%0 99 /dev/pts/1\x00" +
		"panetty=/dev/pts/1\x00" +
		"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"

	f := &sshFallbackReplyFixture{
		sid:          sid,
		logPath:      logPath,
		logFn:        func() string { return initialLog },
		screenFn:     func() string { return initialScreen },
		liveScreenFn: func() string { return initialScreen },
	}
	f.env = newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		switch req.Method {
		case proto.MethodAgentLocate:
			resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(locateOut)})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodPaneSend:
			var p proto.PaneSendParams
			_ = json.Unmarshal(req.Params, &p)
			f.mu.Lock()
			f.lastPaneSend = p
			f.mu.Unlock()
			f.paneSendCalls.Add(1)
			resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, KeysSent: 1, ParserVersion: convo.PromptSemanticVersion})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})
	if !withCorrald {
		f.env.srv.corrald = nil
	}
	f.env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch {
			case strings.Contains(cmd, "corral-send-"):
				_, _ = io.Copy(io.Discard, ch)
				f.sshSendCalls.Add(1)
			case strings.Contains(cmd, sid+".jsonl"):
				f.mu.Lock()
				fn := f.logFn
				f.mu.Unlock()
				_, _ = ch.Write([]byte(fn()))
			case strings.Contains(cmd, "capture-pane") && strings.Contains(cmd, "-J"):
				f.mu.Lock()
				fn := f.screenFn
				f.mu.Unlock()
				scr := fn()
				_, _ = ch.Write([]byte(fmt.Sprintf("%d\n%s%s", len(scr), scr, scr)))
			case strings.Contains(cmd, "capture-pane"):
				f.mu.Lock()
				fn := f.liveScreenFn
				f.mu.Unlock()
				_, _ = ch.Write([]byte(fn()))
			default:
				_, _ = ch.Write([]byte(locateOut))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	sess := f.env.sess
	sess.Persistence = "tmux"
	sess.TmuxSession = "s1"
	sess.SetTmuxIdentity("$0", "99", "")
	f.env.srv.cfg = &config.Config{}
	f.env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	f.env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	f.env.srv.auth = auth.NewService(f.env.srv.store, time.Hour, 24*time.Hour)
	_, loginHash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.env.srv.store.CreateLoginSession(context.Background(), loginHash, f.env.userID, "", ""); err != nil {
		t.Fatal(err)
	}
	f.loginHash = loginHash
	return f
}

func (f *sshFallbackReplyFixture) call(action string, payload map[string]any) (int, map[string]any) {
	rawBody, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+f.env.sess.ID+"/conversation/"+action, bytes.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", f.env.sess.ID)
	ctx := context.WithValue(req.Context(), userKey, &store.User{ID: f.env.userID, Username: "alice"})
	ctx = context.WithValue(ctx, loginKey, f.loginHash)
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	f.env.srv.convoPress(rec, req, action)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (f *sshFallbackReplyFixture) basePayload() map[string]any {
	return map[string]any{
		"pane":    "%0",
		"pid":     100,
		"start":   200,
		"session": f.sid,
	}
}

func (f *sshFallbackReplyFixture) readScreen(t *testing.T) (digest, instanceID string, body map[string]any) {
	t.Helper()
	st, resp := f.call("screen", f.basePayload())
	if st != http.StatusOK {
		t.Fatalf("screen status = %d body=%v", st, resp)
	}
	digest, _ = resp["digest"].(string)
	instanceID, _ = resp["instance_id"].(string)
	return digest, instanceID, resp
}

func TestReplyClaudeSSHFallbackWithInstanceID(t *testing.T) {
	cmd := "ls /nonexistent-permcd 2>&1; echo permcd-ran"
	screen := makeClaudeBashPromptScreen(cmd)
	logEntry := func(id, command string) string {
		return fmt.Sprintf(`{"type":"assistant","cwd":"/repo","message":{"content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":%q}}]}}`+"\n", id, command)
	}

	t.Run("no_corrald_matching_instance_id_sends_keys", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, screen, logEntry("toolu_match_1", cmd))
		digest, instID, _ := f.readScreen(t)
		if instID != "toolu_match_1" {
			t.Fatalf("screen instance_id = %q, want toolu_match_1", instID)
		}
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("reply status = %d body=%v, want 200 OK", st, resp)
		}
		if f.sshSendCalls.Load() != 1 {
			t.Fatalf("sshSendCalls = %d, want 1", f.sshSendCalls.Load())
		}
		if f.paneSendCalls.Load() != 0 {
			t.Fatalf("paneSendCalls = %d, want 0", f.paneSendCalls.Load())
		}
	})

	t.Run("no_corrald_mismatched_instance_id_refuses_instance_changed", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, screen, logEntry("toolu_old_1", cmd))
		digest, instID, _ := f.readScreen(t)
		if instID != "toolu_old_1" {
			t.Fatalf("screen instance_id = %q, want toolu_old_1", instID)
		}
		// Before reply, log moves to a newer tool_use with the same command.
		f.mu.Lock()
		f.logFn = func() string { return logEntry("toolu_new_2", cmd) }
		f.mu.Unlock()

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		if st != http.StatusConflict || resp["error"] != "instance_changed" {
			t.Fatalf("mismatched instance reply = (%d, %+v), want 409/instance_changed", st, resp)
		}
		if f.sshSendCalls.Load() != 0 || f.paneSendCalls.Load() != 0 {
			t.Fatalf("expected 0 keys sent, got ssh=%d pane=%d", f.sshSendCalls.Load(), f.paneSendCalls.Load())
		}
	})

	t.Run("no_corrald_mismatched_instance_id_on_live_recheck_refuses_instance_changed", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, screen, logEntry("toolu_live_1", cmd))
		digest, instID, _ := f.readScreen(t)
		if instID != "toolu_live_1" {
			t.Fatalf("screen instance_id = %q, want toolu_live_1", instID)
		}
		// First log read (cached sem check) matches; second log read (live screen recheck)
		// sees a newer tool_use ID.
		var reads atomic.Int32
		f.mu.Lock()
		f.logFn = func() string {
			if reads.Add(1) == 1 {
				return logEntry("toolu_live_1", cmd)
			}
			return logEntry("toolu_live_2", cmd)
		}
		f.mu.Unlock()

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		if st != http.StatusConflict || resp["error"] != "instance_changed" {
			t.Fatalf("live recheck mismatch = (%d, %+v), want 409/instance_changed", st, resp)
		}
		if reads.Load() < 2 {
			t.Fatalf("expected at least 2 log reads (cached + live recheck), got %d", reads.Load())
		}
		if f.sshSendCalls.Load() != 0 || f.paneSendCalls.Load() != 0 {
			t.Fatalf("expected 0 keys sent, got ssh=%d pane=%d", f.sshSendCalls.Load(), f.paneSendCalls.Load())
		}
	})

	t.Run("no_corrald_multiple_candidates_refuses_cannot_verify", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, screen, logEntry("toolu_cand_1", cmd))
		digest, instID, _ := f.readScreen(t)
		f.mu.Lock()
		f.logFn = func() string {
			return logEntry("toolu_cand_1", cmd) + logEntry("toolu_cand_2", "echo two")
		}
		f.mu.Unlock()

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		extra, _ := resp["extra"].(map[string]any)
		if st != http.StatusConflict || resp["error"] != "cannot_verify" || extra["detail"] != "multiple_candidates" {
			t.Fatalf("multiple candidates reply = (%d, %+v), want 409/cannot_verify/multiple_candidates", st, resp)
		}
		if f.sshSendCalls.Load() != 0 || f.paneSendCalls.Load() != 0 {
			t.Fatalf("expected 0 keys sent, got ssh=%d pane=%d", f.sshSendCalls.Load(), f.paneSendCalls.Load())
		}
	})

	t.Run("no_corrald_unparseable_live_screen_with_instance_id_refuses_instance_not_found", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, screen, logEntry("toolu_unparse_1", cmd))
		digest, instID, _ := f.readScreen(t)
		// Before the live screen check, the screen no longer has a parseable prompt box.
		f.mu.Lock()
		f.liveScreenFn = func() string { return "ordinary terminal output\n$ " }
		f.mu.Unlock()

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		extra, _ := resp["extra"].(map[string]any)
		if st != http.StatusConflict || resp["error"] != "cannot_verify" || extra["detail"] != "instance_not_found" {
			t.Fatalf("unparseable live screen reply = (%d, %+v), want 409/cannot_verify/instance_not_found", st, resp)
		}
		if f.sshSendCalls.Load() != 0 || f.paneSendCalls.Load() != 0 {
			t.Fatalf("expected 0 keys sent, got ssh=%d pane=%d", f.sshSendCalls.Load(), f.paneSendCalls.Load())
		}
	})

	t.Run("no_corrald_cache_miss_non_enter_with_instance_id_refuses_cannot_verify", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, screen, logEntry("toolu_miss_1", cmd))
		digest, instID, _ := f.readScreen(t)
		// Evict semScreens cache and submit a non-Enter key with instance_id.
		// Must fail closed rather than silently skipping instance comparison.
		f.env.srv.semScreens = semScreenStore{}

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"1"}
		st, resp := f.call("reply", p)
		extra, _ := resp["extra"].(map[string]any)
		if st != http.StatusConflict || resp["error"] != "cannot_verify" || extra["detail"] != "screen_cache_expired" {
			t.Fatalf("cache miss non-enter with instance_id = (%d, %+v), want 409/cannot_verify/screen_cache_expired", st, resp)
		}
		if f.sshSendCalls.Load() != 0 || f.paneSendCalls.Load() != 0 {
			t.Fatalf("expected 0 keys sent, got ssh=%d pane=%d", f.sshSendCalls.Load(), f.paneSendCalls.Load())
		}
	})

	t.Run("no_corrald_without_instance_id_keeps_existing_behavior", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, screen, logEntry("toolu_noid_1", cmd))
		digest, _, _ := f.readScreen(t)

		p := f.basePayload()
		p["digest"] = digest
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("reply without instance_id = (%d, %+v), want 200 OK", st, resp)
		}
		if f.sshSendCalls.Load() != 1 {
			t.Fatalf("sshSendCalls = %d, want 1", f.sshSendCalls.Load())
		}
	})

	t.Run("no_corrald_subagent_released_instance_id_checked_and_consumed", func(t *testing.T) {
		subCmd := "rm -rf ./cache"
		subScreen := strings.Join([]string{
			"────────────────────────────────────────────────────────────────────────",
			" Bash command · from the general-purpose agent",
			"   " + subCmd,
			" Do you want to proceed?",
			" ❯ 1. Yes",
			"   2. No",
			" Esc to cancel",
		}, "\n")
		f := newSSHFallbackReplyFixture(t, false, subScreen, "")
		now := time.Now().UTC()
		f.env.srv.permHooks = permHookStore{
			signer: testPermVault(t, 0x82),
			nowFn:  func() time.Time { return now },
		}
		tgt := permLaunchTarget{
			OwnerID:       f.env.sess.OwnerID,
			HostID:        f.env.sess.HostID,
			TmuxSessionID: "$0",
			TmuxPane:      "%0",
		}
		tok, err := f.env.srv.permHooks.mintLaunchToken(tgt)
		if err != nil {
			t.Fatal(err)
		}
		f.env.srv.permHooks.upsertRequest(f.env.sess.OwnerID, f.env.sess.HostID, proto.PermissionRequestInfo{
			ID:          "req-sub-1",
			LaunchToken: tok,
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"` + subCmd + `"}`),
			AgentID:     "sub-1",
			AgentType:   "general-purpose",
		}, tgt)
		f.env.srv.permHooks.markResolved(f.env.sess.OwnerID, f.env.sess.HostID, proto.PermissionResolvedEventData{
			ID:          "req-sub-1",
			LaunchToken: tok,
			Reason:      proto.PermissionReasonToTerminal,
		}, tgt)

		digest, instID, _ := f.readScreen(t)
		if instID != "subperm:req-sub-1" {
			t.Fatalf("subagent screen instance_id = %q, want subperm:req-sub-1", instID)
		}

		// Wrong subagent instance_id must refuse instance_changed without consuming record.
		pWrong := f.basePayload()
		pWrong["digest"] = digest
		pWrong["instance_id"] = "subperm:req-other"
		pWrong["keys"] = []string{"enter"}
		stWrong, respWrong := f.call("reply", pWrong)
		if stWrong != http.StatusConflict || respWrong["error"] != "instance_changed" {
			t.Fatalf("wrong subagent instance_id = (%d, %+v), want 409/instance_changed", stWrong, respWrong)
		}
		if f.sshSendCalls.Load() != 0 {
			t.Fatalf("expected 0 keys sent on wrong subagent instance_id, got %d", f.sshSendCalls.Load())
		}

		// Matching subagent instance_id succeeds and consumes the released record.
		pOK := f.basePayload()
		pOK["digest"] = digest
		pOK["instance_id"] = instID
		pOK["keys"] = []string{"enter"}
		stOK, respOK := f.call("reply", pOK)
		if stOK != http.StatusOK {
			t.Fatalf("matching subagent instance_id = (%d, %+v), want 200 OK", stOK, respOK)
		}
		if f.sshSendCalls.Load() != 1 {
			t.Fatalf("sshSendCalls = %d, want 1", f.sshSendCalls.Load())
		}
		sem, _ := convo.ParseClaudePromptSemantic(subScreen)
		if m := f.env.srv.permHooks.matchReleasedSubagent(f.env.srv.permSessionCtx(f.env.sess, "%0"), sem); m.Status != convo.InstanceNotFound {
			t.Fatalf("expected released subagent record to be consumed, got %+v", m)
		}
	})

	t.Run("with_corrald_unchanged_semantic_gate", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, true, screen, logEntry("toolu_sem_1", cmd))
		digest, instID, _ := f.readScreen(t)
		if instID != "toolu_sem_1" {
			t.Fatalf("screen instance_id = %q, want toolu_sem_1", instID)
		}
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("corrald semantic reply = (%d, %+v), want 200 OK", st, resp)
		}
		if f.paneSendCalls.Load() != 1 || f.sshSendCalls.Load() != 0 {
			t.Fatalf("expected 1 corrald paneSend and 0 sshSend, got pane=%d ssh=%d", f.paneSendCalls.Load(), f.sshSendCalls.Load())
		}
		f.mu.Lock()
		gotGate := f.lastPaneSend.Gate
		f.mu.Unlock()
		if !strings.HasPrefix(gotGate, "sem:") {
			t.Fatalf("expected sem: gate with corrald, got %q", gotGate)
		}
	})
}
