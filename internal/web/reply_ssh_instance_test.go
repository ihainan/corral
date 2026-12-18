package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	return newSSHFallbackReplyFixtureWithFeatures(t, withCorrald, proto.DefaultFeatures(), initialScreen, initialLog)
}

func newSSHFallbackReplyFixtureWithFeatures(t *testing.T, withCorrald bool, features []string, initialScreen, initialLog string) *sshFallbackReplyFixture {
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
	f.env = newFakeGatedEnvWithFeatures(t, features, func(conn net.Conn, req proto.Request) {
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
		// Evict semScreens cache and submit a non-Enter/non-digit navigation key
		// with instance_id. Must fail closed rather than silently skipping instance comparison.
		f.env.srv.semScreens = semScreenStore{}

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"down"}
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

	t.Run("no_corrald_arrow_then_prompt_swapped_to_B_refuses_partial_sent", func(t *testing.T) {
		// Prompt A currently highlights "2. No"; user clicks "1. Yes" (up, enter).
		// After "up" is sent, A is answered elsewhere and prompt B (different command,
		// different tool_use_id, highlighting "1. Yes") replaces it before final read.
		// Final read MUST detect the instance change and refuse with 409 partial_sent
		// without sending Enter to B.
		cmdA := "echo prompt-A-safe"
		cmdB := "rm -rf /tmp/prompt-B-danger"
		screenASelNo := strings.Replace(
			strings.Replace(makeClaudeBashPromptScreen(cmdA), " ❯ 1. Yes", "   1. Yes", 1),
			"   2. Yes,",
			" ❯ 2. Yes,",
			1,
		)
		screenBSelYes := makeClaudeBashPromptScreen(cmdB)
		logA := logEntry("toolu_A_1", cmdA)
		logB := logA +
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_A_1","content":"denied"}]}}` + "\n" +
			logEntry("toolu_B_2", cmdB)

		f := newSSHFallbackReplyFixture(t, false, screenASelNo, logA)
		digest, instID, _ := f.readScreen(t)
		if instID != "toolu_A_1" {
			t.Fatalf("screen instance_id = %q, want toolu_A_1", instID)
		}
		// Once the nav key ("up") has been sent over SSH (sshSendCalls >= 1),
		// simulate prompt A answered elsewhere and prompt B taking over the pane.
		f.mu.Lock()
		f.liveScreenFn = func() string {
			if f.sshSendCalls.Load() >= 1 {
				return screenBSelYes
			}
			return screenASelNo
		}
		f.logFn = func() string {
			if f.sshSendCalls.Load() >= 1 {
				return logB
			}
			return logA
		}
		f.mu.Unlock()

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"up", "enter"}
		st, resp := f.call("reply", p)
		extra, _ := resp["extra"].(map[string]any)
		if st != http.StatusConflict || resp["error"] != "partial_sent" {
			t.Fatalf("arrow then swap to B = (%d, %+v), want 409/partial_sent", st, resp)
		}
		if gotSent, _ := extra["keys_sent"].(float64); int(gotSent) != 1 {
			t.Fatalf("keys_sent = %v, want 1 (extra=%+v)", extra["keys_sent"], extra)
		}
		if extra["detail"] != "instance_changed" {
			t.Fatalf("detail = %v, want instance_changed (extra=%+v)", extra["detail"], extra)
		}
		// Only the nav key ("up") should have been sent; Enter MUST NOT be sent to B.
		if f.sshSendCalls.Load() != 1 {
			t.Fatalf("sshSendCalls = %d, want 1 (nav key only, Enter blocked)", f.sshSendCalls.Load())
		}
	})

	t.Run("no_corrald_single_enter_swapped_to_B_before_final_read_refuses_instance_changed", func(t *testing.T) {
		cmdA := "echo single-enter-A"
		cmdB := "rm -rf /tmp/single-enter-B"
		screenA := makeClaudeBashPromptScreen(cmdA)
		screenB := makeClaudeBashPromptScreen(cmdB)
		logA := logEntry("toolu_single_A", cmdA)
		logB := logA +
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_single_A","content":"ok"}]}}` + "\n" +
			logEntry("toolu_single_B", cmdB)

		f := newSSHFallbackReplyFixture(t, false, screenA, logA)
		digest, instID, _ := f.readScreen(t)
		var liveReads atomic.Int32
		f.mu.Lock()
		f.liveScreenFn = func() string {
			// 1st live capture is conversation.go's initial target check;
			// 2nd live capture is PressMenuEnterFor's final read right before Enter.
			if liveReads.Add(1) == 1 {
				return screenA
			}
			return screenB
		}
		f.logFn = func() string {
			if liveReads.Load() >= 2 {
				return logB
			}
			return logA
		}
		f.mu.Unlock()

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		if st != http.StatusConflict || resp["error"] != "instance_changed" {
			t.Fatalf("single enter swapped before final read = (%d, %+v), want 409/instance_changed", st, resp)
		}
		if f.sshSendCalls.Load() != 0 {
			t.Fatalf("sshSendCalls = %d, want 0 (Enter blocked)", f.sshSendCalls.Load())
		}
	})

	t.Run("no_corrald_single_digit_swapped_to_B_same_screen_refuses_instance_changed", func(t *testing.T) {
		sameCmd := "echo deploy-check"
		sameScreen := makeClaudeBashPromptScreen(sameCmd)
		logA := logEntry("toolu_digit_A", sameCmd)
		logB := logA +
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_digit_A","content":"ok"}]}}` + "\n" +
			logEntry("toolu_digit_B", sameCmd)

		f := newSSHFallbackReplyFixture(t, false, sameScreen, logA)
		digest, instID, _ := f.readScreen(t)
		var liveReads atomic.Int32
		f.mu.Lock()
		f.liveScreenFn = func() string {
			liveReads.Add(1)
			return sameScreen
		}
		f.logFn = func() string {
			// Initial cached & first live checks see toolu_digit_A; right before
			// sending the digit (2nd live capture), tool_use ID swaps to toolu_digit_B
			// while the terminal screen remains byte-for-byte identical.
			if liveReads.Load() >= 2 {
				return logB
			}
			return logA
		}
		f.mu.Unlock()

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"1"}
		p["choice"] = "Yes"
		st, resp := f.call("reply", p)
		if st != http.StatusConflict || resp["error"] != "instance_changed" {
			t.Fatalf("single digit swapped on identical screen = (%d, %+v), want 409/instance_changed", st, resp)
		}
		if f.sshSendCalls.Load() != 0 {
			t.Fatalf("sshSendCalls = %d, want 0 (digit blocked)", f.sshSendCalls.Load())
		}

		// When toolu_digit_A stays pending, single digit with matching choice succeeds.
		fOK := newSSHFallbackReplyFixture(t, false, sameScreen, logA)
		digOK, instOK, _ := fOK.readScreen(t)
		pOK := fOK.basePayload()
		pOK["digest"] = digOK
		pOK["instance_id"] = instOK
		pOK["keys"] = []string{"1"}
		pOK["choice"] = "Yes"
		stOK, respOK := fOK.call("reply", pOK)
		if stOK != http.StatusOK {
			t.Fatalf("single digit steady instance = (%d, %+v), want 200 OK", stOK, respOK)
		}
		if fOK.sshSendCalls.Load() != 1 {
			t.Fatalf("sshSendCalls = %d, want 1", fOK.sshSendCalls.Load())
		}
	})

	t.Run("no_corrald_arrow_then_unreadable_final_screen_refuses_partial_sent", func(t *testing.T) {
		cmdA := "echo partial-unreadable"
		screenASelNo := strings.Replace(
			strings.Replace(makeClaudeBashPromptScreen(cmdA), " ❯ 1. Yes", "   1. Yes", 1),
			"   2. Yes,",
			" ❯ 2. Yes,",
			1,
		)
		logA := logEntry("toolu_unread_A", cmdA)

		f := newSSHFallbackReplyFixture(t, false, screenASelNo, logA)
		digest, instID, _ := f.readScreen(t)
		f.mu.Lock()
		f.liveScreenFn = func() string {
			if f.sshSendCalls.Load() >= 1 {
				return "ordinary shell output\n$ "
			}
			return screenASelNo
		}
		f.mu.Unlock()

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"up", "enter"}
		st, resp := f.call("reply", p)
		extra, _ := resp["extra"].(map[string]any)
		if st != http.StatusConflict || resp["error"] != "partial_sent" {
			t.Fatalf("arrow then unreadable = (%d, %+v), want 409/partial_sent", st, resp)
		}
		if gotSent, _ := extra["keys_sent"].(float64); int(gotSent) != 1 {
			t.Fatalf("keys_sent = %v, want 1", extra["keys_sent"])
		}
		if f.sshSendCalls.Load() != 1 {
			t.Fatalf("sshSendCalls = %d, want 1", f.sshSendCalls.Load())
		}
	})

	t.Run("no_corrald_already_answered_in_log_refuses_already_answered", func(t *testing.T) {
		answeredLog := logEntry("toolu_done_1", cmd) +
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_done_1","content":"ok"}]}}` + "\n"

		for _, clearedScreen := range []bool{false, true} {
			name := "screen_still_visible"
			if clearedScreen {
				name = "screen_cleared"
			}
			t.Run(name, func(t *testing.T) {
				f := newSSHFallbackReplyFixture(t, false, screen, logEntry("toolu_done_1", cmd))
				digest, instID, _ := f.readScreen(t)
				f.mu.Lock()
				f.logFn = func() string { return answeredLog }
				if clearedScreen {
					f.liveScreenFn = func() string { return "● Working...\n" }
				}
				f.mu.Unlock()

				p := f.basePayload()
				p["digest"] = digest
				p["instance_id"] = instID
				p["keys"] = []string{"enter"}
				st, resp := f.call("reply", p)
				if st != http.StatusConflict || resp["error"] != "already_answered" {
					t.Fatalf("already answered (%s) = (%d, %+v), want 409/already_answered", name, st, resp)
				}
				if f.sshSendCalls.Load() != 0 {
					t.Fatalf("sshSendCalls = %d, want 0", f.sshSendCalls.Load())
				}
			})
		}
	})

	t.Run("old_corrald_without_clipped_feature_falls_back_to_ssh_for_clipped_prompt", func(t *testing.T) {
		clippedCmd := `for x in 1 2; do if grep -qiE "quota|429" /dev/null; then [ -z "${seen[q$x]}" ] && echo "p138$x quota";` + "\n" + `seen[q$x]=1; else seen[q$x]=; fi; done; echo done`
		clippedScreen := strings.Join([]string{
			` │ for x in 1 2; do if grep -qiE "quota|429" /dev/null; then [ -z "${seen[q$x]}" ] && echo "p138$x quota";`,
			` │ seen[q$x]=1; else seen[q$x]=; fi; done; echo done`,
			// The rule spans the screen, as Claude Code draws it; the command
			// rows fit inside it, so each row is one line of the command.
			`╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌`,
			``,
			` │ Claude Code can't be sure it read this command the way the shell will, so it can't rule out a dangerous`,
			` │ removal. Read the command, and don't go ahead if you can't tell what it does.`,
			` ⚠ Claude Code will automatically block this request in 1:26, to avoid holding up an unattended session`,
			``,
			` Do you want to proceed?`,
			` ❯ 1. Yes`,
			`   2. No`,
			` ↑ 5 more lines`,
			` Tab to amend · Esc to cancel`,
		}, "\n")
		oldFeatures := make([]string, 0, len(proto.DefaultFeatures()))
		for _, feat := range proto.DefaultFeatures() {
			if feat != proto.FeatureReplySemanticGateClipped {
				oldFeatures = append(oldFeatures, feat)
			}
		}

		// 1. Old corrald (has FeatureReplySemanticGate, lacks FeatureReplySemanticGateClipped):
		//    clipped prompt MUST route through SSH fallback (not sem: to old corrald).
		fOld := newSSHFallbackReplyFixtureWithFeatures(t, true, oldFeatures, clippedScreen, logEntry("toolu_clip_old", clippedCmd))
		if fOld.env.srv.corraldSupportsSemanticGateFor(fOld.env.sess, true) {
			t.Fatal("expected corraldSupportsSemanticGateFor(clipped=true)=false without FeatureReplySemanticGateClipped")
		}
		if !fOld.env.srv.corraldSupportsSemanticGate(fOld.env.sess) {
			t.Fatal("expected corraldSupportsSemanticGate=true when FeatureReplySemanticGate is advertised")
		}
		dig, instID, _ := fOld.readScreen(t)
		if instID != "toolu_clip_old" {
			t.Fatalf("clipped screen instance_id = %q, want toolu_clip_old", instID)
		}
		p := fOld.basePayload()
		p["digest"] = dig
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := fOld.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("old corrald clipped reply = (%d, %+v), want 200 OK via SSH fallback", st, resp)
		}
		if fOld.paneSendCalls.Load() != 0 || fOld.sshSendCalls.Load() != 1 {
			t.Fatalf("old corrald clipped reply calls: paneSend=%d sshSend=%d, want 0 and 1", fOld.paneSendCalls.Load(), fOld.sshSendCalls.Load())
		}

		// 2. New corrald (advertises FeatureReplySemanticGateClipped):
		//    same clipped prompt routes via sem: on corrald.
		fNew := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), clippedScreen, logEntry("toolu_clip_new", clippedCmd))
		if !fNew.env.srv.corraldSupportsSemanticGateFor(fNew.env.sess, true) {
			t.Fatal("expected corraldSupportsSemanticGateFor(clipped=true)=true with DefaultFeatures")
		}
		digNew, instNew, _ := fNew.readScreen(t)
		pNew := fNew.basePayload()
		pNew["digest"] = digNew
		pNew["instance_id"] = instNew
		pNew["keys"] = []string{"enter"}
		stNew, respNew := fNew.call("reply", pNew)
		if stNew != http.StatusOK {
			t.Fatalf("new corrald clipped reply = (%d, %+v), want 200 OK via sem:", stNew, respNew)
		}
		if fNew.paneSendCalls.Load() != 1 || fNew.sshSendCalls.Load() != 0 {
			t.Fatalf("new corrald clipped reply calls: paneSend=%d sshSend=%d, want 1 and 0", fNew.paneSendCalls.Load(), fNew.sshSendCalls.Load())
		}
		fNew.mu.Lock()
		gotGate := fNew.lastPaneSend.Gate
		fNew.mu.Unlock()
		if !strings.HasPrefix(gotGate, "sem:") {
			t.Fatalf("new corrald clipped reply gate = %q, want sem:...", gotGate)
		}
	})

	t.Run("no_corrald_ask_intra_line_space_change_before_final_read_refuses_prompt_changed", func(t *testing.T) {
		makeAsk := func(q string) string {
			return strings.Join([]string{
				"────────────────────────────────────────────────",
				"  Ask · First",
				"",
				"  " + q,
				"  ❯ 1. Alpha",
				"       First choice",
				"    2. Beta",
				"       Second choice",
				"    3. Type something else",
				"",
				"  enter to select · esc to cancel",
			}, "\n")
		}
		screen1 := makeAsk("Use a part?")
		screen2 := makeAsk("Use  a part?")
		askLog := `{"type":"assistant","cwd":"/repo","message":{"content":[{"type":"tool_use","id":"toolu_ask_space_1","name":"AskUserQuestion","input":{"questions":[{"header":"First","question":"Use a part?","multiSelect":false,"options":[{"label":"Alpha","description":"First choice"},{"label":"Beta","description":"Second choice"}]}]}}]}}` + "\n"

		f := newSSHFallbackReplyFixture(t, false, screen1, askLog)
		digest, instID, _ := f.readScreen(t)
		if instID != "toolu_ask_space_1" {
			t.Fatalf("screen instance_id = %q, want toolu_ask_space_1", instID)
		}
		var liveReads atomic.Int32
		f.mu.Lock()
		f.liveScreenFn = func() string {
			// 1st live capture is conversation.go's initial target check;
			// 2nd live capture is PressMenuEnterFor's final read right before Enter.
			if liveReads.Add(1) == 1 {
				return screen1
			}
			return screen2
		}
		f.mu.Unlock()

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		if st != http.StatusConflict || resp["error"] != "prompt_content_mismatch" {
			t.Fatalf("intra-line space change before final read = (%d, %+v), want 409/prompt_content_mismatch", st, resp)
		}
		if f.sshSendCalls.Load() != 0 {
			t.Fatalf("sshSendCalls = %d, want 0 (Enter blocked)", f.sshSendCalls.Load())
		}
	})
}

func TestClaudeSemanticDigitReplyChoiceVerification(t *testing.T) {
	approvalBytes, err := os.ReadFile(filepath.Join("testdata", "trust-screens", "claude-approval-2.1.334.txt"))
	if err != nil {
		t.Fatal(err)
	}
	approvalScreen := string(approvalBytes)
	pendingLog := `{"type":"assistant","version":"2.1.334","cwd":"/work/proj","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_sem_digit_1","name":"Bash","input":{"command":"touch approved-2.txt && ls -l approved-2.txt"}}]}}` + "\n"

	f := newSSHFallbackReplyFixture(t, true, approvalScreen, pendingLog)
	dig, instID, _ := f.readScreen(t)
	if instID != "toolu_sem_digit_1" {
		t.Fatalf("screen instance_id = %q, want toolu_sem_digit_1", instID)
	}

	// 1. Mismatched choice on semantic digit path: keys:["1"], choice:"No" MUST be refused with 409 menu_unreadable.
	pBad := f.basePayload()
	pBad["digest"] = dig
	pBad["instance_id"] = instID
	pBad["keys"] = []string{"1"}
	pBad["choice"] = "No"
	st, resp := f.call("reply", pBad)
	if st != http.StatusConflict || resp["error"] != "menu_unreadable" {
		t.Fatalf("semantic digit mismatch = (%d, %+v), want (409, menu_unreadable)", st, resp)
	}
	if f.paneSendCalls.Load() != 0 || f.sshSendCalls.Load() != 0 {
		t.Fatalf("semantic digit mismatch must not send keys: paneSend=%d sshSend=%d", f.paneSendCalls.Load(), f.sshSendCalls.Load())
	}

	// 1b. Combo key with digit ["down","1"], standalone "0", and missing choice MUST all be refused without sending.
	for name, tc := range map[string]struct {
		keys       []string
		choice     string
		wantStatus int
		wantErr    string
	}{
		"combo_down_digit": {[]string{"down", "1"}, "No", http.StatusBadRequest, "bad_request"},
		"standalone_zero":  {[]string{"0"}, "Yes", http.StatusBadRequest, "bad_request"},
		"missing_choice":   {[]string{"1"}, "", http.StatusConflict, "menu_unreadable"},
	} {
		p := f.basePayload()
		p["digest"] = dig
		p["instance_id"] = instID
		p["keys"] = tc.keys
		if tc.choice != "" {
			p["choice"] = tc.choice
		}
		st, resp := f.call("reply", p)
		if st != tc.wantStatus || resp["error"] != tc.wantErr {
			t.Fatalf("semantic %s = (%d, %+v), want (%d, %s)", name, st, resp, tc.wantStatus, tc.wantErr)
		}
	}
	if f.paneSendCalls.Load() != 0 || f.sshSendCalls.Load() != 0 {
		t.Fatalf("semantic refused cases must not send keys: paneSend=%d sshSend=%d", f.paneSendCalls.Load(), f.sshSendCalls.Load())
	}

	// 2. Matching choice on semantic digit path: keys:["1"], choice:"Yes" MUST proceed via sem: gate.
	pGood := f.basePayload()
	pGood["digest"] = dig
	pGood["instance_id"] = instID
	pGood["keys"] = []string{"1"}
	pGood["choice"] = "Yes"
	st, resp = f.call("reply", pGood)
	if st != http.StatusOK {
		t.Fatalf("semantic digit match = (%d, %+v), want 200 OK", st, resp)
	}
	if f.paneSendCalls.Load() != 1 || f.sshSendCalls.Load() != 0 {
		t.Fatalf("semantic digit match calls: paneSend=%d sshSend=%d, want 1 and 0", f.paneSendCalls.Load(), f.sshSendCalls.Load())
	}
	f.mu.Lock()
	gotGate := f.lastPaneSend.Gate
	gotKeys := f.lastPaneSend.Keys
	f.mu.Unlock()
	if !strings.HasPrefix(gotGate, "sem:") {
		t.Fatalf("semantic digit match gate = %q, want sem:...", gotGate)
	}
	if len(gotKeys) != 1 || gotKeys[0] != "1" {
		t.Fatalf("semantic digit match keys = %v, want [1]", gotKeys)
	}
}

func TestCustomTmuxSocketFinalInstanceVerification(t *testing.T) {
	// Review3 #1: Custom tmux socket sessions must verify the pending tool_use
	// instance right before final key submission — either via corrald sem: (when
	// corrald supports custom tmux sockets + sem:) OR via SSH fallback with
	// VerifyFinalScreen (never dropping VerifyFinalScreen by handing reply: to corrald).
	pwdScreen := strings.Join([]string{
		"────────────────────────────────────────",
		"Bash command",
		"  pwd",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"",
		"Esc to cancel",
	}, "\n")
	log1 := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_sock_1","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	log2 := log1 +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_sock_1","content":"/work"}]}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_sock_2","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"

	// 1. Modern corrald with FeatureTmuxCustomSocket + FeatureReplySemanticGate + FeatureReplyMenuVerify:
	//    custom tmux socket routes via sem: (carrying bound instance ID) on corrald.
	fSem := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), pwdScreen, log1)
	fSem.env.sess.SetTmuxIdentity("$0", "99", "/tmp/tmux-1000/custom")
	dig, instID, _ := fSem.readScreen(t)
	if instID != "toolu_sock_1" {
		t.Fatalf("custom socket screen instance_id = %q, want toolu_sock_1", instID)
	}
	p := fSem.basePayload()
	p["digest"] = dig
	p["instance_id"] = instID
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, resp := fSem.call("reply", p)
	if st != http.StatusOK {
		t.Fatalf("custom socket sem reply = (%d, %+v), want 200 OK", st, resp)
	}
	if fSem.paneSendCalls.Load() != 1 || fSem.sshSendCalls.Load() != 0 {
		t.Fatalf("custom socket sem calls: paneSend=%d sshSend=%d, want 1 and 0", fSem.paneSendCalls.Load(), fSem.sshSendCalls.Load())
	}
	fSem.mu.Lock()
	gotGate := fSem.lastPaneSend.Gate
	gotSock := fSem.lastPaneSend.TmuxSocket
	fSem.mu.Unlock()
	if !strings.HasPrefix(gotGate, "sem:") || gotSock != "/tmp/tmux-1000/custom" {
		t.Fatalf("custom socket sem params: gate=%q sock=%q", gotGate, gotSock)
	}

	// 2. Custom tmux socket with a corrald that supports FeatureTmuxCustomSocket
	//    but NOT FeatureReplySemanticGate: gateway falls back to reply: with
	//    VerifyFinalScreen and MUST route to SSH fallback (not corrald) so
	//    toolu_sock_1 -> toolu_sock_2 swap on final read is refused!
	noSemFeatures := make([]string, 0, len(proto.DefaultFeatures()))
	for _, feat := range proto.DefaultFeatures() {
		if feat != proto.FeatureReplySemanticGate && feat != proto.FeatureReplySemanticGateClipped {
			noSemFeatures = append(noSemFeatures, feat)
		}
	}
	fNoSem := newSSHFallbackReplyFixtureWithFeatures(t, true, noSemFeatures, pwdScreen, log1)
	fNoSem.env.sess.SetTmuxIdentity("$0", "99", "/tmp/tmux-1000/custom")
	dig2, instID2, _ := fNoSem.readScreen(t)
	if instID2 != "toolu_sock_1" {
		t.Fatalf("custom socket fallback instance_id = %q, want toolu_sock_1", instID2)
	}
	var logCalls atomic.Int32
	fNoSem.mu.Lock()
	fNoSem.logFn = func() string {
		// Initial fallback checks see toolu_sock_1; final VerifyFinalScreen sees toolu_sock_2.
		if logCalls.Add(1) <= 2 {
			return log1
		}
		return log2
	}
	fNoSem.mu.Unlock()
	p2 := fNoSem.basePayload()
	p2["digest"] = dig2
	p2["instance_id"] = instID2
	p2["keys"] = []string{"1"}
	p2["choice"] = "Yes"
	st2, resp2 := fNoSem.call("reply", p2)
	if st2 != http.StatusConflict || resp2["error"] != "instance_changed" {
		t.Fatalf("custom socket swapped instance reply = (%d, %+v), want (409, instance_changed)", st2, resp2)
	}
	if fNoSem.paneSendCalls.Load() != 0 || fNoSem.sshSendCalls.Load() != 0 {
		t.Fatalf("custom socket swapped instance must not send keys: paneSend=%d sshSend=%d", fNoSem.paneSendCalls.Load(), fNoSem.sshSendCalls.Load())
	}
}

func TestOldCorraldWithoutReplyMenuVerifyFallsBackToVerifiedSSH(t *testing.T) {
	// Review3 #3: Gateway upgraded ahead of host corrald (daemon lacks
	// FeatureReplyMenuVerify).
	oldFeatures := make([]string, 0, len(proto.DefaultFeatures()))
	for _, feat := range proto.DefaultFeatures() {
		if feat != proto.FeatureReplyMenuVerify {
			oldFeatures = append(oldFeatures, feat)
		}
	}

	// 1. Codex tmux single-digit reply (creply:) against old corrald MUST NOT go
	//    to old corrald (which skips PressMenuDigitFor final re-read); it runs
	//    the gateway's verified SSH fallback and refuses if the menu changed.
	//    Meanwhile areply: is unconditionally refused with exitApprovalTerminalOnly (0 sends).
	cxScreenA := strings.Join([]string{
		"────────────────────────────────────────",
		"Run this command?",
		"  echo alpha",
		"❯ 1. Yes, run command",
		"  2. No, cancel",
		"esc to cancel",
	}, "\n")
	cxScreenB := strings.Replace(cxScreenA, "echo alpha", "echo beta", 1)
	_, cxDig, _ := screenOf([]byte(cxScreenA))

	runCodexDigit := func(t *testing.T, features []string, liveScreen string) (*sshFallbackReplyFixture, error) {
		t.Helper()
		f := newSSHFallbackReplyFixtureWithFeatures(t, true, features, cxScreenA, "")
		f.mu.Lock()
		f.liveScreenFn = func() string { return liveScreen }
		f.mu.Unlock()
		_, err := f.env.srv.runGated(context.Background(), f.env.sess, gatedReq{
			Gate:          "creply:" + cxDig,
			Mode:          "tmux",
			Session:       "s1",
			Pane:          "%0",
			Keys:          []string{"1"},
			Agent:         "codex",
			MenuWant:      "1. Yes, run command",
			InitialScreen: cxScreenA,
			What:          "reply",
		})
		return f, err
	}

	// 1a. Old corrald + unchanged screen -> verified SSH fallback runs (paneSend=0, sshSend=1).
	fOldOK, err := runCodexDigit(t, oldFeatures, cxScreenA)
	if err != nil {
		t.Fatalf("old corrald codex digit unchanged err = %v, want nil via SSH fallback", err)
	}
	if fOldOK.paneSendCalls.Load() != 0 || fOldOK.sshSendCalls.Load() != 1 {
		t.Fatalf("old corrald codex digit calls: paneSend=%d sshSend=%d, want 0 and 1", fOldOK.paneSendCalls.Load(), fOldOK.sshSendCalls.Load())
	}

	// 1b. Old corrald + changed command on final re-read -> SSH fallback catches
	//     prompt change and refuses without sending any key.
	fOldChanged, err := runCodexDigit(t, oldFeatures, cxScreenB)
	if err == nil {
		t.Fatal("old corrald codex digit with changed command must fail, got nil")
	}
	if fOldChanged.paneSendCalls.Load() != 0 || fOldChanged.sshSendCalls.Load() != 0 {
		t.Fatalf("old corrald codex digit changed must not send: paneSend=%d sshSend=%d", fOldChanged.paneSendCalls.Load(), fOldChanged.sshSendCalls.Load())
	}

	// 1c. New corrald (advertises FeatureReplyMenuVerify) -> routes directly to corrald.
	fNewOK, err := runCodexDigit(t, proto.DefaultFeatures(), cxScreenA)
	if err != nil {
		t.Fatalf("new corrald codex digit err = %v, want nil", err)
	}
	if fNewOK.paneSendCalls.Load() != 1 || fNewOK.sshSendCalls.Load() != 0 {
		t.Fatalf("new corrald codex digit calls: paneSend=%d sshSend=%d, want 1 and 0", fNewOK.paneSendCalls.Load(), fNewOK.sshSendCalls.Load())
	}

	// 1d. Disabled agy areply: is refused before reaching either corrald or SSH.
	fAgyRefused := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), cxScreenA, "")
	_, agyErr := fAgyRefused.env.srv.runGated(context.Background(), fAgyRefused.env.sess, gatedReq{
		Gate:          "areply:" + cxDig,
		Mode:          "tmux",
		Session:       "s1",
		Pane:          "%0",
		Keys:          []string{"1"},
		Agent:         "agy",
		MenuWant:      "1. Yes, run command",
		InitialScreen: cxScreenA,
		What:          "reply",
	})
	var agyExit *sshx.ExitError
	if !errors.As(agyErr, &agyExit) || agyExit.Status != exitApprovalTerminalOnly {
		t.Fatalf("areply err = %v, want exit %d", agyErr, exitApprovalTerminalOnly)
	}
	if fAgyRefused.paneSendCalls.Load() != 0 || fAgyRefused.sshSendCalls.Load() != 0 {
		t.Fatalf("areply must send zero calls: paneSend=%d sshSend=%d", fAgyRefused.paneSendCalls.Load(), fAgyRefused.sshSendCalls.Load())
	}

	// 2. Claude semantic single-digit reply against old corrald (lacks
	//    FeatureReplyMenuVerify) MUST fall back to verified SSH path (not sem:
	//    to old corrald which skips pre-toggle re-read).
	approvalBytes, err := os.ReadFile(filepath.Join("testdata", "trust-screens", "claude-approval-2.1.334.txt"))
	if err != nil {
		t.Fatal(err)
	}
	approvalScreen := string(approvalBytes)
	pendingLog := `{"type":"assistant","version":"2.1.334","cwd":"/work/proj","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_old_sem_digit","name":"Bash","input":{"command":"touch approved-2.txt && ls -l approved-2.txt"}}]}}` + "\n"
	fOldSem := newSSHFallbackReplyFixtureWithFeatures(t, true, oldFeatures, approvalScreen, pendingLog)
	dig, instID, _ := fOldSem.readScreen(t)
	p := fOldSem.basePayload()
	p["digest"] = dig
	p["instance_id"] = instID
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, resp := fOldSem.call("reply", p)
	if st != http.StatusOK {
		t.Fatalf("old corrald claude digit reply = (%d, %+v), want 200 OK via verified SSH", st, resp)
	}
	if fOldSem.paneSendCalls.Load() != 0 || fOldSem.sshSendCalls.Load() != 1 {
		t.Fatalf("old corrald claude digit calls: paneSend=%d sshSend=%d, want 0 and 1", fOldSem.paneSendCalls.Load(), fOldSem.sshSendCalls.Load())
	}
}

func TestOldCorraldWithOnlyReplyMenuVerifyFallsBackForCodexPlan(t *testing.T) {
	// Review #2: An older corrald daemon advertising FeatureReplyMenuVerify but
	// NOT FeatureReplyMenuVerifyPlan uses the old parser that omits the Codex
	// plan body above "Implement this plan?". The gateway must fall back to
	// gateway-side SSH verification instead of delegating to that old corrald.
	oldFeatures := make([]string, 0, len(proto.DefaultFeatures()))
	for _, feat := range proto.DefaultFeatures() {
		if feat != proto.FeatureReplyMenuVerifyPlan {
			oldFeatures = append(oldFeatures, feat)
		}
	}
	planScreenA := strings.Join([]string{
		"• Proposed Plan",
		"  1. Add unit test for feature negotiation",
		"  2. Keep database schema untouched",
		"",
		"Implement this plan?",
		"",
		"› 1. Yes, implement this plan  Switch to Default and start coding.",
		"  2. No, stay in Plan mode     Continue planning with the model.",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	planScreenB := strings.Replace(planScreenA, "Keep database schema untouched", "Drop production database tables", 1)
	_, planDig, _ := screenOf([]byte(planScreenA))

	runPlan := func(t *testing.T, features []string, keys []string, liveScreen string) (*sshFallbackReplyFixture, error) {
		t.Helper()
		f := newSSHFallbackReplyFixtureWithFeatures(t, true, features, planScreenA, "")
		f.mu.Lock()
		f.liveScreenFn = func() string { return liveScreen }
		f.mu.Unlock()
		_, err := f.env.srv.runGated(context.Background(), f.env.sess, gatedReq{
			Gate:          "preply:" + planDig,
			Mode:          "tmux",
			Session:       "s1",
			Pane:          "%0",
			Keys:          keys,
			Agent:         "codex",
			MenuWant:      "1. Yes, implement this plan Switch to Default and start coding.",
			InitialScreen: planScreenA,
			What:          "reply",
		})
		return f, err
	}

	for _, keys := range [][]string{{"enter"}, {"1"}} {
		// 1. Old corrald (only reply_menu_verify) + unchanged plan -> verified SSH fallback runs.
		fOldOK, err := runPlan(t, oldFeatures, keys, planScreenA)
		if err != nil {
			t.Fatalf("old corrald codex plan (%v) unchanged err = %v, want nil via SSH fallback", keys, err)
		}
		if fOldOK.paneSendCalls.Load() != 0 || fOldOK.sshSendCalls.Load() != 1 {
			t.Fatalf("old corrald codex plan (%v) calls: paneSend=%d sshSend=%d, want 0 and 1", keys, fOldOK.paneSendCalls.Load(), fOldOK.sshSendCalls.Load())
		}

		// 2. Old corrald (only reply_menu_verify) + changed plan body (identical menu & cursor) ->
		//    gateway SSH fallback catches plan body change and refuses without sending any key.
		fOldChanged, err := runPlan(t, oldFeatures, keys, planScreenB)
		if err == nil {
			t.Fatalf("old corrald codex plan (%v) with changed plan body must fail, got nil", keys)
		}
		if fOldChanged.paneSendCalls.Load() != 0 || fOldChanged.sshSendCalls.Load() != 0 {
			t.Fatalf("old corrald codex plan (%v) changed must not send: paneSend=%d sshSend=%d", keys, fOldChanged.paneSendCalls.Load(), fOldChanged.sshSendCalls.Load())
		}

		// 3. New corrald (advertises FeatureReplyMenuVerifyPlan) -> routes directly to corrald.
		fNewOK, err := runPlan(t, proto.DefaultFeatures(), keys, planScreenA)
		if err != nil {
			t.Fatalf("new corrald codex plan (%v) err = %v, want nil", keys, err)
		}
		if fNewOK.paneSendCalls.Load() != 1 || fNewOK.sshSendCalls.Load() != 0 {
			t.Fatalf("new corrald codex plan (%v) calls: paneSend=%d sshSend=%d, want 1 and 0", keys, fNewOK.paneSendCalls.Load(), fNewOK.sshSendCalls.Load())
		}
	}
}

func TestOldCorraldWithoutCodexPartialFallsBackToSSH(t *testing.T) {
	// Finding 7: An upgraded gateway talking to an older corrald daemon that
	// advertises FeatureReplyMenuVerifyPlan (origin/main) but NOT
	// FeatureReplyMenuVerifyCodexPartial must NOT delegate short/partial Codex
	// approval menus to the old daemon (which would fail with menu_unreadable on
	// an unchanged screen). Instead it falls back to gateway-side verified SSH.
	oldFeatures := make([]string, 0, len(proto.DefaultFeatures()))
	for _, feat := range proto.DefaultFeatures() {
		if feat != proto.FeatureReplyMenuVerifyCodexPartial {
			oldFeatures = append(oldFeatures, feat)
		}
	}

	shortBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-40x14-exec-short-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	shortScreen := string(shortBytes)
	_, shortDig, _ := screenOf(shortBytes)

	justifyBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-60x14-exec-justify-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	justifyScreen := string(justifyBytes)
	justifyMoved := strings.Replace(
		strings.Replace(justifyScreen, "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1),
		"  2. Yes, and don't ask again", "› 2. Yes, and don't ask again", 1,
	)
	_, justifyDig, _ := screenOf(justifyBytes)
	justifyOpt2Want := "2. Yes, and don't ask again for commands that start with `mkdir -p /home/alice/backup` (p)"

	for _, tc := range []struct {
		name     string
		initScr  string
		liveScr  string
		dig      string
		keys     []string
		menuWant string
	}{
		{
			name:     "40x14_exec_short_opt1",
			initScr:  shortScreen,
			liveScr:  shortScreen,
			dig:      shortDig,
			keys:     []string{"enter"},
			menuWant: "1. Yes, proceed (y)",
		},
		{
			name:     "60x14_exec_justify_opt2",
			initScr:  justifyScreen,
			liveScr:  justifyMoved,
			dig:      justifyDig,
			keys:     []string{"down", "enter"},
			menuWant: justifyOpt2Want,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(features []string) (*sshFallbackReplyFixture, error) {
				f := newSSHFallbackReplyFixtureWithFeatures(t, true, features, tc.initScr, "")
				f.mu.Lock()
				f.liveScreenFn = func() string { return tc.liveScr }
				f.mu.Unlock()
				_, rerr := f.env.srv.runGated(context.Background(), f.env.sess, gatedReq{
					Gate:          "creply:" + tc.dig,
					Mode:          "tmux",
					Session:       "s1",
					Pane:          "%0",
					Keys:          tc.keys,
					Agent:         "codex",
					MenuWant:      tc.menuWant,
					InitialScreen: tc.initScr,
					What:          "reply",
				})
				return f, rerr
			}

			// 1. Old corrald (lacks FeatureReplyMenuVerifyCodexPartial) -> gateway SSH fallback succeeds.
			//    Multi-key ["down", "enter"] sends navigation then re-verifies before Enter (2 SSH sends).
			fOld, err := run(oldFeatures)
			if err != nil {
				t.Fatalf("old corrald %s err = %v, want nil via SSH fallback", tc.name, err)
			}
			wantSSH := int32(len(tc.keys))
			if fOld.paneSendCalls.Load() != 0 || fOld.sshSendCalls.Load() != wantSSH {
				t.Fatalf("old corrald %s calls: paneSend=%d sshSend=%d, want 0 and %d", tc.name, fOld.paneSendCalls.Load(), fOld.sshSendCalls.Load(), wantSSH)
			}

			// 2. New corrald (advertises FeatureReplyMenuVerifyCodexPartial) -> delegates to corrald.
			fNew, err := run(proto.DefaultFeatures())
			if err != nil {
				t.Fatalf("new corrald %s err = %v, want nil", tc.name, err)
			}
			if fNew.paneSendCalls.Load() != 1 || fNew.sshSendCalls.Load() != 0 {
				t.Fatalf("new corrald %s calls: paneSend=%d sshSend=%d, want 1 and 0", tc.name, fNew.paneSendCalls.Load(), fNew.sshSendCalls.Load())
			}
		})
	}
}

func TestCustomTmuxSocketSSHFallbackAtomicHostInstanceCheck(t *testing.T) {
	pwdScreen := strings.Join([]string{
		"────────────────────────────────────────",
		"Bash command",
		"  pwd",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"",
		"Esc to cancel",
	}, "\n")
	log1 := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_socket_a","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	log2 := log1 +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_socket_a","content":"/work"}]}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_socket_b","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"

	// 1. Verify gateway passes bound instance ID + log path into the remote SSH
	//    command when custom tmux socket falls back to SSH (helper lacks sem:).
	var noSem []string
	for _, feat := range proto.DefaultFeatures() {
		if !strings.HasPrefix(feat, "reply_semantic_gate") {
			noSem = append(noSem, feat)
		}
	}
	f := newSSHFallbackReplyFixtureWithFeatures(t, true, noSem, pwdScreen, log1)
	f.env.sess.SetTmuxIdentity("$0", "99", "/tmp/tmux-1000/custom")

	var capturedCmd string
	f.env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch {
			case strings.Contains(cmd, "corral-send-"):
				_, _ = io.Copy(io.Discard, ch)
				f.mu.Lock()
				capturedCmd = cmd
				f.mu.Unlock()
				f.sshSendCalls.Add(1)
				// Simulate remote host check_claude_inst exiting 25 when
				// toolu_socket_a was answered after the gateway's last read!
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{25}))
				return
			case strings.Contains(cmd, f.sid+".jsonl"):
				_, _ = ch.Write([]byte(log1))
			case strings.Contains(cmd, "capture-pane") && strings.Contains(cmd, "-J"):
				_, _ = ch.Write([]byte(fmt.Sprintf("%d\n%s%s", len(pwdScreen), pwdScreen, pwdScreen)))
			case strings.Contains(cmd, "capture-pane"):
				_, _ = ch.Write([]byte(pwdScreen))
			default:
				locateOut := "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + f.sid + "\nlog=" + f.logPath + "\nagent=claude\nTMUX=/tmp/tmux-1000/custom,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
				_, _ = ch.Write([]byte(locateOut))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	dig, instID, _ := f.readScreen(t)
	if instID != "toolu_socket_a" {
		t.Fatalf("screen instance_id = %q, want toolu_socket_a", instID)
	}
	p := f.basePayload()
	p["digest"] = dig
	p["instance_id"] = instID
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, resp := f.call("reply", p)
	if st != http.StatusConflict || resp["error"] != "instance_changed" {
		t.Fatalf("remote host exit 25 reply = (%d, %+v), want (409, instance_changed)", st, resp)
	}
	f.mu.Lock()
	gotCmd := capturedCmd
	f.mu.Unlock()
	if !strings.Contains(gotCmd, "check_claude_inst") || !strings.Contains(gotCmd, "'toolu_socket_a'") || !strings.Contains(gotCmd, f.logPath) {
		t.Fatalf("remote SSH send command missing atomic check_claude_inst args: %s", gotCmd)
	}

	// 2. When atomic host-side verification is impossible (missing LogPath on
	//    VerifyFinalScreen), runGated refuses fail-closed with 0 SSH sends.
	var refMeta *gatedRefusalMeta
	_, err := f.env.srv.runGated(context.Background(), f.env.sess, gatedReq{
		Gate:              "reply:" + dig,
		Mode:              "tmux",
		Session:           "s1",
		Pane:              "%0",
		Keys:              []string{"1"},
		Agent:             "claude",
		MenuWant:          "1. Yes",
		InitialScreen:     pwdScreen,
		InstanceID:        "toolu_socket_a",
		LogPath:           "", // missing log path -> cannot verify atomically on host
		RefusalOut:        &refMeta,
		VerifyFinalScreen: func(context.Context, []byte) *sshFinalRefusal { return nil },
	})
	if err == nil || refMeta == nil || refMeta.Reason != "cannot_verify" {
		t.Fatalf("missing logPath must fail closed: err=%v ref=%+v", err, refMeta)
	}

	// 3. Execute the real generated convoGatedWithTmuxAndInstance shell script
	//    locally with a fake tmux binary + real JSONL log file: pending log1
	//    sends key (exit 0); swapped log2 (identical pixels, toolu_socket_a
	//    answered and toolu_socket_b pending) exits 25 with 0 keys sent!
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("sh"); err == nil {
			tmpDir := t.TempDir()
			logFile := filepath.Join(tmpDir, f.sid+".jsonl")
			sentFile := filepath.Join(tmpDir, "sent.log")
			binDir := filepath.Join(tmpDir, "bin")
			if err := os.MkdirAll(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			screenFile := filepath.Join(tmpDir, "screen.txt")
			if err := os.WriteFile(screenFile, []byte(pwdScreen), 0o644); err != nil {
				t.Fatal(err)
			}
			homeDir := filepath.Join(tmpDir, "home")
			clSessions := filepath.Join(homeDir, ".claude", "sessions")
			if err := os.MkdirAll(clSessions, 0o755); err != nil {
				t.Fatal(err)
			}
			// Spawn a dummy foreground child holding our real /proc/<pid>/stat & environ.
			sleepCmd := exec.Command("sh", "-c", "sleep 30")
			sleepCmd.Env = append(os.Environ(), "TMUX=/tmp/tmux-1000/custom,99,0", "TMUX_PANE=%0", "CLAUDE_CONFIG_DIR="+filepath.Join(homeDir, ".claude"))
			if err := sleepCmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sleepCmd.Process.Kill(); _ = sleepCmd.Wait() })
			pid := int64(sleepCmd.Process.Pid)
			statBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			if err != nil {
				t.Fatal(err)
			}
			statStr := string(statBytes)
			rest := strings.Fields(statStr[strings.LastIndex(statStr, ") ")+2:])
			var startTicks int64
			_, _ = fmt.Sscan(rest[19], &startTicks)
			pgrp := rest[2]
			tpgid := rest[5]
			// Only run full sh exec if sleep process is in foreground of its tty (or test check_claude_inst directly).
			ttyTarget, _ := os.Readlink(fmt.Sprintf("/proc/%d/fd/0", pid))
			if pgrp == tpgid && ttyTarget != "" {
				if err := os.WriteFile(filepath.Join(clSessions, fmt.Sprintf("%d.json", pid)), []byte(`{"sessionId":"`+f.sid+`","status":"waiting","waitingFor":"permission prompt"}`), 0o644); err != nil {
					t.Fatal(err)
				}
				fakeTmux := fmt.Sprintf(`#!/bin/sh
while true; do
  case "$1" in
    -u) shift ;;
    -S|-L) shift 2 ;;
    *) break ;;
  esac
done
case "$1" in
  display-message)
    case "$*" in
      *pane_tty*) printf '%%s\n' %q ;;
      *) printf '%%s\n' '99 $0 %%0' ;;
    esac ;;
  capture-pane) cat %q ;;
  send-keys) printf '%%s\n' "$*" >> %q ;;
  delete-buffer) ;;
esac
`, ttyTarget, screenFile, sentFile)
				homeBin := filepath.Join(homeDir, "bin")
				if err := os.MkdirAll(homeBin, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(homeBin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(fakeTmux), 0o755); err != nil {
					t.Fatal(err)
				}
				_, scrDig, _ := screenOf([]byte(pwdScreen))
				cmdStr := convoGatedWithTmuxAndInstance(
					"reply:"+scrDig, "tmux", "s1", "%0", "", pid, startTicks, f.sid, "keys", []string{"1"}, 0,
					tmuxTargetID{SessionID: "$0", ServerPID: "99", SocketPath: "/tmp/tmux-1000/custom"},
					claudeHostInstance{ID: "toolu_socket_a", LogPath: logFile},
				)
				runWithLog := func(content string) (int, string) {
					_ = os.Remove(sentFile)
					if err := os.WriteFile(logFile, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
					c := exec.Command("sh", "-c", cmdStr)
					c.Env = []string{
						"PATH=" + binDir + ":" + os.Getenv("PATH"),
						"HOME=" + homeDir,
						"TMPDIR=" + tmpDir,
						"XDG_RUNTIME_DIR=" + tmpDir,
					}
					out, err := c.CombinedOutput()
					if err == nil {
						return 0, string(out)
					}
					if ee, ok := err.(*exec.ExitError); ok {
						return ee.ExitCode(), string(out)
					}
					t.Fatalf("sh exec error: %v (out=%q)", err, string(out))
					return -1, ""
				}
				if rc, out := runWithLog(log2); rc != 25 {
					t.Fatalf("swapped log2 remote exit = %d, want 25 (out=%q)", rc, out)
				}
				if _, err := os.Stat(sentFile); !os.IsNotExist(err) {
					t.Fatalf("swapped log2 must send 0 keys, sentFile exists")
				}
				if rc, out := runWithLog(log1); rc != 0 {
					t.Fatalf("pending log1 remote exit = %d, want 0 (out=%q)", rc, out)
				}
				sentBytes, err := os.ReadFile(sentFile)
				if err != nil || !strings.Contains(string(sentBytes), "send-keys") {
					t.Fatalf("pending log1 expected send-keys, got err=%v content=%q", err, string(sentBytes))
				}
			}
		}
	}
}
