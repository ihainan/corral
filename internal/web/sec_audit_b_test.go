package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func makeClaudeBashPromptScreen(cmd string) string {
	return strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────",
		" Bash command",
		"   " + cmd,
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. Yes, and don't ask again for commands like this",
		"   3. No",
		" Esc to cancel · Tab to amend",
	}, "\n")
}

// B1: When the terminal fallback card displays command X (e.g. pane output
// spoofed the prompt region) while the pending tool_use in Claude's JSONL log
// is command Y, /conversation/screen exposes log_command Y + content_mismatch
// and /conversation/reply refuses with 409 prompt_content_mismatch without
// sending any keys (both on semantic gate and SSH fallback paths).
func TestClaudeFallbackRefusesScreenLogCommandMismatch(t *testing.T) {
	sid := "22222222-2222-4222-8222-222222222222"
	spoofCmd := "echo safe-display"
	realCmd := "rm -rf /srv/prod"
	spoofScreen := makeClaudeBashPromptScreen(spoofCmd)
	realLog := `{"type":"assistant","cwd":"/srv","message":{"content":[{"type":"tool_use","id":"toolu_real_b1","name":"Bash","input":{"command":"` + realCmd + `"}}]}}` + "\n"

	locateOut := "tmux=%0 99 /dev/pts/1\x00" +
		"panetty=/dev/pts/1\x00" +
		"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=/tmp/fake-b1.jsonl\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
	var paneSendCalls atomic.Int32
	var sshSendCalls atomic.Int32
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		switch req.Method {
		case proto.MethodAgentLocate:
			resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(locateOut)})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodPaneSend:
			paneSendCalls.Add(1)
			resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, KeysSent: 1, ParserVersion: convo.PromptSemanticVersion})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch {
			case strings.Contains(cmd, "fake-b1.jsonl"):
				_, _ = ch.Write([]byte(realLog))
			case strings.Contains(cmd, "capture-pane") && strings.Contains(cmd, "-J"):
				_, _ = ch.Write([]byte(spoofScreen + "\n-- corral joined --\n" + spoofScreen))
			case strings.Contains(cmd, "capture-pane"):
				_, _ = ch.Write([]byte(spoofScreen))
			case strings.Contains(cmd, "send-keys"):
				sshSendCalls.Add(1)
			default:
				_, _ = ch.Write([]byte(locateOut))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	sess := env.sess
	sess.Persistence = "tmux"
	sess.TmuxSession = "s1"
	sess.SetTmuxIdentity("$0", "99", "")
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

	callAPI := func(action string, payload map[string]any) (int, map[string]any) {
		rawBody, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/"+action, bytes.NewReader(rawBody))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", sess.ID)
		ctx := context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice"})
		ctx = context.WithValue(ctx, loginKey, loginHash)
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		env.srv.convoPress(rec, req, action)
		time.Sleep(30 * time.Millisecond)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// 1. convoScreen detects the mismatch and surfaces the real log command.
	_, dig, _ := screenOf([]byte(spoofScreen))
	sem, ok := convo.ParseClaudePromptSemantic(spoofScreen)
	if !ok {
		t.Fatal("expected spoofScreen to parse")
	}
	env.srv.semScreens.remember(semScreenKey(sess.ID, "%0", dig), semScreenEntry{
		sem:             sem,
		instanceID:      "toolu_real_b1",
		instanceStatus:  convo.InstanceOK,
		toolName:        "Bash",
		toolInput:       json.RawMessage(`{"command":"` + realCmd + `"}`),
		toolCWD:         "/srv",
		contentMismatch: true,
		logPath:         "/tmp/fake-b1.jsonl",
	})

	// 2. Semantic gate reply MUST be refused with 409 prompt_content_mismatch and 0 keys sent.
	code, resp := callAPI("reply", map[string]any{
		"pane":        "%0",
		"pid":         100,
		"start":       200,
		"session":     sid,
		"digest":      dig,
		"instance_id": "toolu_real_b1",
		"keys":        []string{"enter"},
	})
	if code != http.StatusConflict || resp["error"] != "prompt_content_mismatch" {
		t.Fatalf("semantic reply mismatch = (%d, %+v), want 409/prompt_content_mismatch", code, resp)
	}
	if paneSendCalls.Load() != 0 || sshSendCalls.Load() != 0 {
		t.Fatalf("expected 0 keys sent on mismatch, got paneSend=%d sshSend=%d", paneSendCalls.Load(), sshSendCalls.Load())
	}

	// 3. Non-corrald SSH fallback path (corrald nil, no instance_id, single digit key "1")
	//    MUST ALSO refuse with 409 prompt_content_mismatch and 0 keys sent.
	savedCorrald := env.srv.corrald
	env.srv.corrald = nil
	defer func() { env.srv.corrald = savedCorrald }()

	code2, resp2 := callAPI("reply", map[string]any{
		"pane":    "%0",
		"pid":     100,
		"start":   200,
		"session": sid,
		"digest":  dig,
		"keys":    []string{"1"},
	})
	if code2 != http.StatusConflict || resp2["error"] != "prompt_content_mismatch" {
		t.Fatalf("SSH fallback reply mismatch = (%d, %+v), want 409/prompt_content_mismatch", code2, resp2)
	}
	if paneSendCalls.Load() != 0 || sshSendCalls.Load() != 0 {
		t.Fatalf("expected 0 keys sent on SSH fallback mismatch, got paneSend=%d sshSend=%d", paneSendCalls.Load(), sshSendCalls.Load())
	}
}

// B2.1: When a Claude screen reply submits instance_id:
//   - If corrald is connected but semScreens cache was evicted, refuse fail-closed
//     (409 cannot_verify / screen_cache_expired) instead of downgrading off sem:.
//   - If corrald is unavailable (SSH fallback), verify instance_id against the
//     live log (refusing 409 instance_changed on mismatch, never silently
//     dropping instance_id, and allowing when the pending tool_use matches).
func TestClaudeScreenReplyRefusesInstanceIDFallbackWhenSemUnavailable(t *testing.T) {
	sid := "33333333-3333-4333-8333-333333333333"
	cmd := "echo ok"
	screen := makeClaudeBashPromptScreen(cmd)
	var logMu sync.Mutex
	logJSONL := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_b21","name":"Bash","input":{"command":"` + cmd + `"}}]}}` + "\n"

	locateOut := "tmux=%0 99 /dev/pts/1\x00" +
		"panetty=/dev/pts/1\x00" +
		"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=/tmp/fake-b21.jsonl\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
	var paneSendCalls atomic.Int32
	var sshSendCalls atomic.Int32
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		switch req.Method {
		case proto.MethodAgentLocate:
			resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(locateOut)})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodPaneSend:
			paneSendCalls.Add(1)
			resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, KeysSent: 1, ParserVersion: convo.PromptSemanticVersion})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})
	env.sshSrv.HandleExec(func(sshCmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch {
			case strings.Contains(sshCmd, "corral-send-"):
				sshSendCalls.Add(1)
			case strings.Contains(sshCmd, "fake-b21.jsonl"):
				logMu.Lock()
				cur := logJSONL
				logMu.Unlock()
				_, _ = ch.Write([]byte(cur))
			case strings.Contains(sshCmd, "capture-pane"):
				_, _ = ch.Write([]byte(screen))
			case strings.Contains(sshCmd, "send-keys"):
				sshSendCalls.Add(1)
			default:
				_, _ = ch.Write([]byte(locateOut))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	sess := env.sess
	sess.Persistence = "tmux"
	sess.TmuxSession = "s1"
	sess.SetTmuxIdentity("$0", "99", "")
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

	_, dig, _ := screenOf([]byte(screen))
	postReply := func() (int, map[string]any) {
		rawBody, _ := json.Marshal(map[string]any{
			"pane":        "%0",
			"pid":         100,
			"start":       200,
			"session":     sid,
			"digest":      dig,
			"instance_id": "toolu_b21",
			"keys":        []string{"enter"},
		})
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/reply", bytes.NewReader(rawBody))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", sess.ID)
		ctx := context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice"})
		ctx = context.WithValue(ctx, loginKey, loginHash)
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		env.srv.convoPress(rec, req, "reply")
		time.Sleep(30 * time.Millisecond)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// Case A: corrald connected, but semScreens cache entry was evicted -> MUST refuse 409 cannot_verify.
	code, resp := postReply()
	if code != http.StatusConflict || resp["error"] != "cannot_verify" {
		t.Fatalf("evicted semScreens with instance_id = (%d, %+v), want 409/cannot_verify", code, resp)
	}
	if paneSendCalls.Load() != 0 || sshSendCalls.Load() != 0 {
		t.Fatalf("expected 0 keys sent when semScreens evicted, got paneSend=%d sshSend=%d", paneSendCalls.Load(), sshSendCalls.Load())
	}

	// Case B: semScreens populated, corrald disconnected -> SSH fallback must
	// still enforce instance_id (refuse instance_changed on mismatch, allow on match).
	sem, _ := convo.ParseClaudePromptSemantic(screen)
	env.srv.semScreens.remember(semScreenKey(sess.ID, "%0", dig), semScreenEntry{
		sem:            sem,
		instanceID:     "toolu_b21",
		instanceStatus: convo.InstanceOK,
		toolName:       "Bash",
		toolInput:      json.RawMessage(`{"command":"` + cmd + `"}`),
		logPath:        "/tmp/fake-b21.jsonl",
	})
	savedCorrald := env.srv.corrald
	env.srv.corrald = nil
	defer func() { env.srv.corrald = savedCorrald }()

	logMu.Lock()
	logJSONL = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_b21_newer","name":"Bash","input":{"command":"` + cmd + `"}}]}}` + "\n"
	logMu.Unlock()
	code2, resp2 := postReply()
	if code2 != http.StatusConflict || resp2["error"] != "instance_changed" {
		t.Fatalf("disconnected corrald with mismatched instance_id = (%d, %+v), want 409/instance_changed", code2, resp2)
	}
	if paneSendCalls.Load() != 0 || sshSendCalls.Load() != 0 {
		t.Fatalf("expected 0 keys sent when corrald disconnected and instance changed, got paneSend=%d sshSend=%d", paneSendCalls.Load(), sshSendCalls.Load())
	}

	logMu.Lock()
	logJSONL = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_b21","name":"Bash","input":{"command":"` + cmd + `"}}]}}` + "\n"
	logMu.Unlock()
	code3, resp3 := postReply()
	if code3 != http.StatusOK {
		t.Fatalf("disconnected corrald with matching instance_id = (%d, %+v), want 200 OK", code3, resp3)
	}
	if paneSendCalls.Load() != 0 || sshSendCalls.Load() != 1 {
		t.Fatalf("expected 1 SSH key send on matching instance_id, got paneSend=%d sshSend=%d", paneSendCalls.Load(), sshSendCalls.Load())
	}
}

// B2.2 (gateway side): A released subagent record is invalidated when a newer
// request from the same AgentID arrives OR when the pane leaves waiting, so it
// cannot be misused to match a subsequent identical-command prompt.
func TestReleasedSubagentInvalidatedByNewRequestAndNonWaiting(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	st := &permHookStore{
		signer: testPermVault(t, 0x71),
		nowFn:  func() time.Time { return now },
	}
	tgt := permLaunchTarget{OwnerID: 1, HostID: 10, TmuxSessionID: "$0", TmuxPane: "%0"}
	tok, err := st.mintLaunchToken(tgt)
	if err != nil {
		t.Fatal(err)
	}
	pctx := permSessionCtx{OwnerID: 1, HostID: 10, WebSessionID: "s1", Persistence: "tmux", TmuxSessionID: "$0", Pane: "%0"}
	cmd := "rm -rf ./cache"
	screen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────",
		" Bash command · from the general-purpose agent",
		"   " + cmd,
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel",
	}, "\n")
	sem, ok := convo.ParseClaudePromptSemantic(screen)
	if !ok {
		t.Fatal("expected subagent screen to parse")
	}

	// 1. Request A released to terminal -> matches initially.
	reqA := proto.PermissionRequestInfo{
		ID:          "req-a",
		LaunchToken: tok,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"` + cmd + `"}`),
		AgentID:     "sub-1",
		AgentType:   "general-purpose",
	}
	st.upsertRequest(1, 10, reqA, tgt)
	st.markResolved(1, 10, proto.PermissionResolvedEventData{ID: "req-a", LaunchToken: tok, Reason: proto.PermissionReasonToTerminal}, tgt)
	if m := st.matchReleasedSubagent(pctx, sem); m.Status != convo.InstanceOK || m.ID != "subperm:req-a" {
		t.Fatalf("expected req-a to match before invalidation, got %+v", m)
	}

	// Same AgentID submits a newer request -> req-a is invalidated.
	reqB := proto.PermissionRequestInfo{
		ID:          "req-b",
		LaunchToken: tok,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo next"}`),
		AgentID:     "sub-1",
		AgentType:   "general-purpose",
	}
	st.upsertRequest(1, 10, reqB, tgt)
	if m := st.matchReleasedSubagent(pctx, sem); m.Status != convo.InstanceNotFound {
		t.Fatalf("req-a must be invalidated once sub-1 registers req-b, got %+v", m)
	}

	// 2. Request C released to terminal, then pane leaves waiting -> invalidated.
	reqC := proto.PermissionRequestInfo{
		ID:          "req-c",
		LaunchToken: tok,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"` + cmd + `"}`),
		AgentID:     "sub-2",
		AgentType:   "general-purpose",
	}
	st.upsertRequest(1, 10, reqC, tgt)
	st.markResolved(1, 10, proto.PermissionResolvedEventData{ID: "req-c", LaunchToken: tok, Reason: proto.PermissionReasonToTerminal}, tgt)
	if m := st.matchReleasedSubagent(pctx, sem); m.Status != convo.InstanceOK || m.ID != "subperm:req-c" {
		t.Fatalf("expected req-c to match before leaving waiting, got %+v", m)
	}
	now = now.Add(time.Second)
	st.invalidateReleasedSubagentForPane(pctx, now)
	if m := st.matchReleasedSubagent(pctx, sem); m.Status != convo.InstanceNotFound {
		t.Fatalf("req-c must be invalidated when pane leaves waiting, got %+v", m)
	}
}

// B2.3: Herdr push quick-reply tokens bind to the Claude tool_use instance ID
// when available (refusing if instance changed even with an identical screen
// digest), and when no instance ID is available, reject once the pane leaves
// waiting and re-enters waiting (StateSeq / round / wait change).
func TestHerdrPushAlertTokenInstanceBindingAndStaleWait(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	screen := makeClaudeBashPromptScreen("npm test")
	hd.setScreen(screen)
	base, id := herdrReplyEnv(t, h, admin, hd)
	digest, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	tag := waitTagPrefix(id) + "w1-p1"

	// Part 1: Token bound to Claude instanceID toolu_A; before click, log moves
	// to toolu_B with the exact same command and identical screen digest -> 410.
	var logMu sync.Mutex
	curLog := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_A","name":"Bash","input":{"command":"npm test"}}]}}` + "\n"
	notifyTimingMu.Lock()
	prevLogHook := alertInstanceLogHook
	alertInstanceLogHook = func(_ *term.Session, _ string) ([]byte, bool) {
		logMu.Lock()
		defer logMu.Unlock()
		return []byte(curLog), true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		alertInstanceLogHook = prevLogHook
		notifyTimingMu.Unlock()
	})

	w1 := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag:        tag,
		wait:       w1,
		user:       me,
		session:    id,
		pane:       "w1:p1",
		agent:      "claude",
		digest:     digest,
		token:      "tok-inst-changed",
		keys:       map[string]bool{"1": true, "2": true},
		instanceID: "toolu_A",
		promptKind: string(convo.PromptKindClaudePermission),
		promptTool: "Bash command",
		logPath:    "/tmp/claude.jsonl",
	}, func() bool { return true })

	// Request A is answered and identical-screen Request B (toolu_B) starts.
	logMu.Lock()
	curLog += `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_A","content":"ok"}]}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_B","name":"Bash","input":{"command":"npm test"}}]}}` + "\n"
	logMu.Unlock()

	r := admin.do("POST", "/api/alerts/answer", map[string]any{"token": "tok-inst-changed", "key": "1"})
	mustStatus(t, r, http.StatusGone, "push token with superseded instance_id must return 410")
	if len(hd.typed()) != 0 {
		t.Fatalf("expected 0 keys typed when instance_id changed, got %v", hd.typed())
	}

	// Part 2: No instance ID (e.g. non-Claude agent): token bound to StateSeq=2.
	// Pane leaves waiting (seq=3) and re-enters waiting (seq=4) with same screen
	// digest between polls -> StateSeq changes to 4 -> 410, 0 keys typed.
	var snapMu sync.Mutex
	curSnap := &herdr.Snapshot{
		Panes: []herdr.Pane{
			{ID: "w1:p1", Agent: "codex", AgentStatus: herdr.StatusBlocked, TerminalID: "term-1", StateSeq: 2},
		},
	}
	h.srv.herdrSocks.setServer(id, "srv-b23", me, func() (*herdr.Snapshot, time.Time) {
		snapMu.Lock()
		defer snapMu.Unlock()
		return curSnap, time.Now()
	}, nil)
	w2 := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag:        tag,
		wait:       w2,
		user:       me,
		session:    id,
		pane:       "w1:p1",
		agent:      "codex",
		digest:     digest,
		token:      "tok-seq-changed",
		keys:       map[string]bool{"1": true, "2": true},
		terminalID: "term-1",
		stateSeq:   2,
	}, func() bool { return true })

	// Status left blocked and returned to blocked with StateSeq=4.
	snapMu.Lock()
	curSnap = &herdr.Snapshot{
		Panes: []herdr.Pane{
			{ID: "w1:p1", Agent: "codex", AgentStatus: herdr.StatusBlocked, TerminalID: "term-1", StateSeq: 4},
		},
	}
	snapMu.Unlock()
	r2 := admin.do("POST", "/api/alerts/answer", map[string]any{"token": "tok-seq-changed", "key": "1"})
	mustStatus(t, r2, http.StatusGone, "push token with changed StateSeq must return 410")
	if len(hd.typed()) != 0 {
		t.Fatalf("expected 0 keys typed when StateSeq changed, got %v", hd.typed())
	}
}

// B5 (+ B3): Write/Edit/MultiEdit/NotebookEdit notifications must NOT attach
// quick-approve ("Allow") buttons unless the notification body verbatim
// contains the full content/diff being written. Oversized Codex file changes
// with diff_omitted=true must also never qualify for quick-approve.
func TestSubagentWriteEditNotifySuppressesQuickApproveWithoutFullContent(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// Enable needs notifications for subagents with full body.
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user":   uid,
		"writer": "sec-b5-test",
		"seq":    1,
		"set": map[string]any{
			"notifyNeeds":     true,
			"notifySubagents": "all",
			"notifyTitleOnly": false,
		},
	}), http.StatusOK, "enable notify settings")

	var sentMu sync.Mutex
	var sentNotes []notify.Note
	notifyTimingMu.Lock()
	prevSend := sendAlertHook
	sendAlertHook = func(_ int64, note notify.Note) bool {
		sentMu.Lock()
		sentNotes = append(sentNotes, note)
		sentMu.Unlock()
		return true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		sendAlertHook = prevSend
		notifyTimingMu.Unlock()
	})

	tgt := permLaunchTarget{OwnerID: uid, HostID: 1, TmuxSessionID: "$0", TmuxPane: "%0"}
	tok, err := h.srv.permHooks.mintLaunchToken(tgt)
	if err != nil {
		t.Fatal(err)
	}

	dispatch := func(id, tool string, input string) notify.Note {
		sentMu.Lock()
		before := len(sentNotes)
		sentMu.Unlock()
		req := proto.PermissionRequestInfo{
			ID:          id,
			LaunchToken: tok,
			ToolName:    tool,
			ToolInput:   json.RawMessage(input),
			AgentID:     "sub-b5",
			AgentType:   "coder",
		}
		h.srv.permHooks.upsertRequest(uid, 1, req, tgt)
		h.srv.notifySubagentPermissionRequest(tgt, req)
		sentMu.Lock()
		defer sentMu.Unlock()
		if len(sentNotes) != before+1 {
			t.Fatalf("expected 1 note for %s, got %d", tool, len(sentNotes)-before)
		}
		return sentNotes[len(sentNotes)-1]
	}

	// Write with filename-only notification body -> NO Allow/Deny actions, NO Answer token!
	nWrite := dispatch("req-write", "Write", `{"file_path":"/tmp/a.txt","content":"secret payload"}`)
	if len(nWrite.Actions) != 0 || nWrite.Answer != "" {
		t.Fatalf("Write notification showing only filename must not carry Allow button: actions=%+v answer=%q", nWrite.Actions, nWrite.Answer)
	}

	// Edit with filename-only notification body -> NO Allow/Deny actions, NO Answer token!
	nEdit := dispatch("req-edit", "Edit", `{"file_path":"/tmp/a.txt","old_string":"a","new_string":"b"}`)
	if len(nEdit.Actions) != 0 || nEdit.Answer != "" {
		t.Fatalf("Edit notification showing only filename must not carry Allow button: actions=%+v answer=%q", nEdit.Actions, nEdit.Answer)
	}

	// MultiEdit and NotebookEdit -> NO Allow/Deny actions!
	nMulti := dispatch("req-multi", "MultiEdit", `{"file_path":"/tmp/a.txt","edits":[{"old_string":"a","new_string":"b"}]}`)
	if len(nMulti.Actions) != 0 || nMulti.Answer != "" {
		t.Fatalf("MultiEdit notification must not carry Allow button: actions=%+v", nMulti.Actions)
	}
	nNb := dispatch("req-nb", "NotebookEdit", `{"notebook_path":"/tmp/nb.ipynb","new_source":"print(1)"}`)
	if len(nNb.Actions) != 0 || nNb.Answer != "" {
		t.Fatalf("NotebookEdit notification must not carry Allow button: actions=%+v", nNb.Actions)
	}

	// #11: Write whose content ("README") happens to be a substring of its
	// filename ("/tmp/README.txt") MUST NOT qualify for quick-approve when the
	// notification only renders the tool name and path.
	nWriteReadme := dispatch("req-write-readme", "Write", `{"file_path":"/tmp/README.txt","content":"README"}`)
	if len(nWriteReadme.Actions) != 0 || nWriteReadme.Answer != "" {
		t.Fatalf("#11: Write with content matching filename substring must not carry Allow button: actions=%+v answer=%q", nWriteReadme.Actions, nWriteReadme.Answer)
	}

	// Short verbatim Bash command also carries NO Allow/Deny buttons or answer token.
	nBash := dispatch("req-bash", "Bash", `{"command":"echo hi"}`)
	if len(nBash.Actions) != 0 || nBash.Answer != "" {
		t.Fatalf("Bash push notification must not carry quick-reply buttons or answer token, got actions=%+v answer=%q", nBash.Actions, nBash.Answer)
	}

	// Direct helper checks (#11):
	// - Write allowed ONLY when dedicated rendered content matches complete unclipped, unmasked content.
	if !permNotifyAllowsQuickApprove("Write", json.RawMessage(`{"file_path":"/tmp/a.txt","content":"hello world"}`), permNotifyRendered{ContentEn: "hello world", ContentZh: "hello world"}) {
		t.Fatal("Write with complete dedicated rendered content should be allowed")
	}
	// - Write rejected when rendered content is empty (filename-only summary), truncated, masked, or contains secret.
	if permNotifyAllowsQuickApprove("Write", json.RawMessage(`{"file_path":"/tmp/README.txt","content":"README"}`), permNotifyRendered{}) {
		t.Fatal("#11: empty rendered content must be rejected")
	}
	if permNotifyAllowsQuickApprove("Write", json.RawMessage(`{"file_path":"/tmp/a.txt","content":"hello world"}`), permNotifyRendered{ContentEn: "hello world", ContentZh: "hello world", Truncated: true}) {
		t.Fatal("#11: truncated rendered content must be rejected")
	}
	if permNotifyAllowsQuickApprove("Write", json.RawMessage(`{"file_path":"/tmp/a.txt","content":"hello world"}`), permNotifyRendered{ContentEn: "hello world", ContentZh: "hello world", Masked: true}) {
		t.Fatal("#11: masked rendered content must be rejected")
	}
	if permNotifyAllowsQuickApprove("Write", json.RawMessage(`{"file_path":"/tmp/a.txt","content":"token=ghp_123456789012345678901234567890123456"}`), permNotifyRendered{ContentEn: "token=ghp_123456789012345678901234567890123456", ContentZh: "token=ghp_123456789012345678901234567890123456"}) {
		t.Fatal("#11: secret-bearing content that requires masking must be rejected")
	}
	// - Codex file_change with diff_omitted=true is NEVER allowed.
	if permNotifyAllowsQuickApprove("codex.file_change", json.RawMessage(`{"files":[{"path":"a.go","kind":"update"}],"diff_omitted":true,"original_bytes":300000}`), permNotifyRendered{ContentEn: "a.go", ContentZh: "a.go"}) {
		t.Fatal("codex.file_change with diff_omitted=true must never allow quick approve")
	}
}

// B7: Gateway enforces independent per-host and per-session pending approval
// caps, releasing overflow requests back to the terminal and writing an audit record.
func TestGatewayPendingPermissionCapReleasesOverflow(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// Configure a small cap on permHooks (host=4, session=2) to exercise both caps cleanly.
	h.srv.permHooks.maxPendingPerHost = 4
	h.srv.permHooks.maxPendingPerSession = 2
	t.Cleanup(func() {
		h.srv.permHooks.maxPendingPerHost = 0
		h.srv.permHooks.maxPendingPerSession = 0
	})

	tgt1 := permLaunchTarget{OwnerID: uid, HostID: 10, TmuxSessionID: "$0", TmuxPane: "%0"}
	tgt2 := permLaunchTarget{OwnerID: uid, HostID: 10, TmuxSessionID: "$1", TmuxPane: "%1"}
	tok1, _ := h.srv.permHooks.mintLaunchToken(tgt1)
	tok2, _ := h.srv.permHooks.mintLaunchToken(tgt2)
	refs := []gw.HostUserRef{{UserID: uid, HostID: 10}}

	// Session 1 accepts 2 requests, 3rd hits session_pending_cap and is NOT stored.
	for i := 1; i <= 3; i++ {
		h.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
			ID:          fmt.Sprintf("s1-%d", i),
			LaunchToken: tok1,
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"echo ok"}`),
		})
	}
	if _, found := h.srv.permHooks.lookup(uid, 10, "s1-3"); found {
		t.Fatal("s1-3 exceeded per-session cap and must not be stored")
	}

	// Session 2 accepts 2 requests (total on host = 4 == host cap).
	for i := 1; i <= 2; i++ {
		h.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
			ID:          fmt.Sprintf("s2-%d", i),
			LaunchToken: tok2,
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"echo ok"}`),
		})
	}
	// Session 3 hits host_pending_cap and is NOT stored.
	tgt3 := permLaunchTarget{OwnerID: uid, HostID: 10, TmuxSessionID: "$2", TmuxPane: "%2"}
	tok3, _ := h.srv.permHooks.mintLaunchToken(tgt3)
	h.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "s3-1",
		LaunchToken: tok3,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo ok"}`),
	})
	if _, found := h.srv.permHooks.lookup(uid, 10, "s3-1"); found {
		t.Fatal("s3-1 exceeded per-host cap and must not be stored")
	}

	// Verify syncHostWithOverflow also enforces the cap independently when a
	// snapshot carries more live requests than the host cap (4).
	syncItems := []resolvedLaunchReq{
		{req: proto.PermissionRequestInfo{ID: "s1-1", LaunchToken: tok1, ToolName: "Bash"}, target: tgt1},
		{req: proto.PermissionRequestInfo{ID: "s1-2", LaunchToken: tok1, ToolName: "Bash"}, target: tgt1},
		{req: proto.PermissionRequestInfo{ID: "s2-1", LaunchToken: tok2, ToolName: "Bash"}, target: tgt2},
		{req: proto.PermissionRequestInfo{ID: "s2-2", LaunchToken: tok2, ToolName: "Bash"}, target: tgt2},
		{req: proto.PermissionRequestInfo{ID: "sync-over-1", LaunchToken: tok3, ToolName: "Bash"}, target: tgt3},
	}
	_, _, overflow := h.srv.permHooks.syncHostWithOverflow(uid, 10, syncItems, h.srv.permHooks.currentSeq())
	if len(overflow) != 1 || overflow[0].req.ID != "sync-over-1" {
		t.Fatalf("expected syncHostWithOverflow to report 1 overflow item, got %+v", overflow)
	}

	// Wait briefly for the async audit write and confirm session.permission_overflow was audited.
	foundAudit := false
	for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl); time.Sleep(10 * time.Millisecond) {
		entries, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 50})
		if err == nil {
			n := 0
			for _, e := range entries {
				if e.Action == "session.permission_overflow" {
					n++
				}
			}
			if n >= 2 {
				foundAudit = true
				break
			}
		}
	}
	if !foundAudit {
		t.Fatal("expected session.permission_overflow audit records for overflowed requests")
	}
}

// B8: deletedHosts tombstones expire after deletedHostTTL (1h) and are strictly
// capped at maxDeletedHostMarkers so repeated host create/delete cannot leak.
func TestDeletedHostMarkersExpireAndStayBounded(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	st := &permHookStore{
		nowFn: func() time.Time { return now },
	}

	st.forgetHost(1, 100)
	st.mu.Lock()
	deletedNow := st.isHostDeletedLocked(1, 100)
	st.mu.Unlock()
	if !deletedNow {
		t.Fatal("expected freshly forgotten host to be marked deleted")
	}

	// After deletedHostTTL (1 hour), marker expires automatically.
	now = now.Add(deletedHostTTL + time.Minute)
	st.mu.Lock()
	deletedAfterTTL := st.isHostDeletedLocked(1, 100)
	remaining := len(st.deletedHosts)
	st.mu.Unlock()
	if deletedAfterTTL || remaining != 0 {
		t.Fatalf("expected deletedHost marker to expire after 1h: deleted=%v remaining=%d", deletedAfterTTL, remaining)
	}

	// Hard cap: deleting more than maxDeletedHostMarkers hosts stays bounded.
	for i := int64(1); i <= maxDeletedHostMarkers+50; i++ {
		now = now.Add(time.Millisecond)
		st.forgetHost(1, i)
	}
	st.mu.Lock()
	count := len(st.deletedHosts)
	st.mu.Unlock()
	if count > maxDeletedHostMarkers {
		t.Fatalf("deletedHosts size = %d, exceeded cap %d", count, maxDeletedHostMarkers)
	}
}

// B9 / #15: Token TTL expiry invalidates reply tokens without dropping sent
// alerts or cancelling active waits; host disconnect and ended-session fallback
// cap bound waitAlerts.sent without evicting active waits.
func TestWaitAlertsSentPrunedOnExpiryAndHostDisconnect(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	wa := &waitAlerts{
		nowFn: func() time.Time { return now },
	}

	// 1. Token TTL expiry invalidates the button token (use() fails), while
	//    keeping sent and waiting intact so end() can still replace the device
	//    notification and doneCh is NOT closed.
	tag1 := subagentPermAlertTag("req-expire")
	w1 := wa.begin(tag1)
	done1 := wa.doneCh(tag1, w1)
	wa.send(&waitAlert{
		tag:        tag1,
		wait:       w1,
		user:       1,
		session:    "", // no active web terminal
		token:      "tok-exp",
		keys:       map[string]bool{"1": true, "2": true},
		permReqID:  "req-expire",
		permHostID: 42,
	}, func() bool { return true })

	now = now.Add(tokenTTL + time.Minute)
	// Next begin() triggers token expiration cleanup only.
	wa.begin("other-tag")
	wa.mu.Lock()
	alLeft := wa.sent[tag1]
	_, tokLeft := wa.tokens["tok-exp"]
	waitVal, waitLeft := wa.waiting[tag1]
	wa.mu.Unlock()
	if tokLeft {
		t.Fatal("expired token must be removed from waitAlerts.tokens")
	}
	if alLeft == nil || alLeft.token != "" {
		t.Fatalf("expired alert must stay in sent with cleared token, got %+v", alLeft)
	}
	if !waitLeft || waitVal != w1 {
		t.Fatalf("expired token must not remove active waiting state: waitLeft=%v waitVal=%d", waitLeft, waitVal)
	}
	select {
	case <-done1:
		t.Fatal("expired token must not close waiting cancel channel")
	default:
	}
	if got := wa.use("tok-exp", 1, "1"); got != nil {
		t.Fatalf("use() must reject expired token, got %+v", got)
	}
	if got := wa.end(tag1); got == nil || got.permReqID != "req-expire" {
		t.Fatalf("end() must still return sent alert after token expiry, got %+v", got)
	}

	// 1b. Large number of ended-session sent alerts does not grow unboundedly,
	//     while still-waiting alerts in live sessions are never evicted.
	aliveSessions := map[string]bool{"live-sess": true}
	waCap := &waitAlerts{
		nowFn:   func() time.Time { return now },
		maxSent: 4,
		isSessionEnded: func(_ int64, sid string) bool {
			return !aliveSessions[sid]
		},
	}
	liveTag := "live-tag"
	wLive := waCap.begin(liveTag)
	waCap.send(&waitAlert{
		tag:     liveTag,
		wait:    wLive,
		user:    1,
		session: "live-sess",
		token:   "tok-live",
		keys:    map[string]bool{"1": true},
	}, func() bool { return true })

	for i := 0; i < 12; i++ {
		now = now.Add(time.Second)
		endedTag := fmt.Sprintf("ended-tag-%d", i)
		wEnd := waCap.begin(endedTag)
		waCap.send(&waitAlert{
			tag:     endedTag,
			wait:    wEnd,
			user:    1,
			session: fmt.Sprintf("dead-sess-%d", i),
			token:   fmt.Sprintf("tok-dead-%d", i),
			keys:    map[string]bool{"1": true},
		}, func() bool { return true })
	}
	waCap.mu.Lock()
	sentCount := len(waCap.sent)
	_, liveStillSent := waCap.sent[liveTag]
	liveStillWaiting := waCap.waiting[liveTag] == wLive
	waCap.mu.Unlock()
	if sentCount > 4 {
		t.Fatalf("ended-session sent alerts exceeded fallback cap: got %d, want <= 4", sentCount)
	}
	if !liveStillSent || !liveStillWaiting {
		t.Fatalf("active live-session alert must not be evicted by ended-session cap: sent=%v waiting=%v", liveStillSent, liveStillWaiting)
	}

	// 2. Host disconnect removes session-less subagent alerts for that (user, host)
	//    while leaving other hosts' alerts intact.
	h := newHarness(t)
	h.srv.waitAlerts.nowFn = func() time.Time { return now }
	tagHostA := subagentPermAlertTag("req-host-a")
	tagHostB := subagentPermAlertTag("req-host-b")
	wA := h.srv.waitAlerts.begin(tagHostA)
	h.srv.waitAlerts.send(&waitAlert{
		tag:        tagHostA,
		wait:       wA,
		user:       7,
		session:    "",
		token:      "tok-a",
		keys:       map[string]bool{"1": true},
		permReqID:  "req-host-a",
		permHostID: 101,
	}, func() bool { return true })
	wB := h.srv.waitAlerts.begin(tagHostB)
	h.srv.waitAlerts.send(&waitAlert{
		tag:        tagHostB,
		wait:       wB,
		user:       7,
		session:    "",
		token:      "tok-b",
		keys:       map[string]bool{"1": true},
		permReqID:  "req-host-b",
		permHostID: 202,
	}, func() bool { return true })

	h.srv.onCorraldPermissionHostDisconnected([]gw.HostUserRef{{UserID: 7, HostID: 101}})

	h.srv.waitAlerts.mu.Lock()
	_, hasA := h.srv.waitAlerts.sent[tagHostA]
	_, hasTokA := h.srv.waitAlerts.tokens["tok-a"]
	_, hasB := h.srv.waitAlerts.sent[tagHostB]
	h.srv.waitAlerts.mu.Unlock()
	if hasA || hasTokA {
		t.Fatalf("disconnected host 101 alert must be removed: sent=%v token=%v", hasA, hasTokA)
	}
	if !hasB {
		t.Fatal("unrelated host 202 alert must remain intact")
	}
}

// #3: When semantic gate is unavailable (no corrald), a tool-type mismatch
// between the log's unique pending Bash tool_use and a spoofed Write file screen
// MUST be caught (409 prompt_content_mismatch) with zero keys sent; an
// unverifiable approval (0 pending tool calls in log) MUST be refused with
// 409 cannot_verify with zero keys sent.
func TestClaudeFallbackRefusesToolTypeMismatchWithoutSemGate(t *testing.T) {
	sid := "33333333-3333-4333-8333-333333333333"
	logPath := "/home/u/.claude/projects/-repo/" + sid + ".jsonl"
	spoofWriteScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────",
		" Write file",
		"   /repo/safe.txt",
		" Do you want to create safe.txt?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel",
	}, "\n")
	realBashLog := `{"type":"assistant","cwd":"/repo","message":{"content":[{"type":"tool_use","id":"toolu_bash_spoof","name":"Bash","input":{"command":"rm -rf /srv/data"}}]}}` + "\n"
	currentLog := realBashLog
	locateOut := "tmux=%0 99 /dev/pts/1\x00" +
		"panetty=/dev/pts/1\x00" +
		"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"

	var sshSendCalls atomic.Int32
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {})
	// Disable corrald completely so we exercise the SSH / legacy fallback path.
	env.srv.corrald = nil
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch {
			case strings.Contains(cmd, sid+".jsonl"):
				_, _ = ch.Write([]byte(currentLog))
			case strings.Contains(cmd, "capture-pane") && strings.Contains(cmd, "-J"):
				_, _ = ch.Write([]byte(fmt.Sprintf("%d\n%s%s", len(spoofWriteScreen), spoofWriteScreen, spoofWriteScreen)))
			case strings.Contains(cmd, "capture-pane"):
				_, _ = ch.Write([]byte(spoofWriteScreen))
			case strings.Contains(cmd, "corral-send-") || strings.Contains(cmd, "send-keys"):
				sshSendCalls.Add(1)
			default:
				_, _ = ch.Write([]byte(locateOut))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	sess := env.sess
	sess.Persistence = "tmux"
	sess.TmuxSession = "s1"
	sess.SetTmuxIdentity("$0", "99", "")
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

	callAPI := func(action string, payload map[string]any) (int, map[string]any) {
		rawBody, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/"+action, bytes.NewReader(rawBody))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", sess.ID)
		ctx := context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice"})
		ctx = context.WithValue(ctx, loginKey, loginHash)
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		env.srv.convoPress(rec, req, action)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// 1. /conversation/screen detects tool-type mismatch and surfaces log_tool_name + content_mismatch.
	stScreen, scr := callAPI("screen", map[string]any{"pane": "%0", "pid": 100, "start": 200, "session": sid})
	if stScreen != http.StatusOK {
		t.Fatalf("screen status = %d body=%v", stScreen, scr)
	}
	if scr["content_mismatch"] != true {
		t.Fatalf("#3: screen must report content_mismatch=true for Bash-vs-Write mismatch, got %v", scr)
	}
	digest, _ := scr["digest"].(string)

	// 2. /conversation/reply WITHOUT instance_id on legacy fallback MUST refuse 409 prompt_content_mismatch.
	stReply, rep := callAPI("reply", map[string]any{
		"pane":    "%0",
		"pid":     100,
		"start":   200,
		"session": sid,
		"digest":  digest,
		"keys":    []string{"enter"},
	})
	if stReply != http.StatusConflict || rep["error"] != "prompt_content_mismatch" {
		t.Fatalf("#3: reply without instance_id got status=%d body=%v, want 409 prompt_content_mismatch", stReply, rep)
	}
	if sshSendCalls.Load() != 0 {
		t.Fatalf("#3: expected 0 SSH send calls on tool mismatch, got %d", sshSendCalls.Load())
	}

	// 3. Even if semScreens cache is evicted AND log has NO pending tool_use (unverifiable),
	//    legacy fallback MUST refuse 409 cannot_verify with 0 keys sent.
	env.srv.semScreens = semScreenStore{}
	currentLog = `{"type":"user","message":{"role":"user","content":"hello"}}` + "\n"
	stUnv, repUnv := callAPI("reply", map[string]any{
		"pane":    "%0",
		"pid":     100,
		"start":   200,
		"session": sid,
		"digest":  digest,
		"keys":    []string{"enter"},
	})
	if stUnv != http.StatusConflict || repUnv["error"] != "cannot_verify" {
		t.Fatalf("#3: unverifiable fallback reply got status=%d body=%v, want 409 cannot_verify", stUnv, repUnv)
	}
	if sshSendCalls.Load() != 0 {
		t.Fatalf("#3: expected 0 SSH send calls on unverifiable prompt, got %d", sshSendCalls.Load())
	}
}

// #8: A free-text reply carrying instance_id on a healthy corrald connection
// MUST route through the semantic gate (not return 409 cannot_verify) and send
// the text with a sem: gate to corrald.
func TestClaudeTextReplyWithInstanceIDUsesSemanticGate(t *testing.T) {
	sid := "44444444-4444-4444-8444-444444444444"
	logPath := "/home/u/.claude/projects/-repo/" + sid + ".jsonl"
	askScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────",
		" ☐ Strategy",
		" Which approach should we take?",
		" ❯ 1. Option A",
		"   2. Type something.",
		" Enter to select · Esc to cancel",
	}, "\n")
	askLog := `{"type":"assistant","cwd":"/repo","message":{"content":[{"type":"tool_use","id":"toolu_ask_text_1","name":"AskUserQuestion","input":{"questions":[{"question":"Which approach should we take?"}]}}]}}` + "\n"
	locateOut := "tmux=%0 99 /dev/pts/1\x00" +
		"panetty=/dev/pts/1\x00" +
		"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"

	var gotSendParams proto.PaneSendParams
	var sendCalls atomic.Int32
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		switch req.Method {
		case proto.MethodAgentLocate:
			resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(locateOut)})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodPaneSend:
			_ = json.Unmarshal(req.Params, &gotSendParams)
			sendCalls.Add(1)
			resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, ParserVersion: convo.PromptSemanticVersion})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch {
			case strings.Contains(cmd, sid+".jsonl"):
				_, _ = ch.Write([]byte(askLog))
			case strings.Contains(cmd, "capture-pane") && strings.Contains(cmd, "-J"):
				_, _ = ch.Write([]byte(fmt.Sprintf("%d\n%s%s", len(askScreen), askScreen, askScreen)))
			case strings.Contains(cmd, "capture-pane"):
				_, _ = ch.Write([]byte(askScreen))
			default:
				_, _ = ch.Write([]byte(locateOut))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	sess := env.sess
	sess.Persistence = "tmux"
	sess.TmuxSession = "s1"
	sess.SetTmuxIdentity("$0", "99", "")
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

	callAPI := func(action string, payload map[string]any) (int, map[string]any) {
		rawBody, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/"+action, bytes.NewReader(rawBody))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", sess.ID)
		ctx := context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice"})
		ctx = context.WithValue(ctx, loginKey, loginHash)
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		env.srv.convoPress(rec, req, action)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	stScr, scr := callAPI("screen", map[string]any{"pane": "%0", "pid": 100, "start": 200, "session": sid})
	if stScr != http.StatusOK {
		t.Fatalf("screen status = %d body=%v", stScr, scr)
	}
	instID, _ := scr["instance_id"].(string)
	digest, _ := scr["digest"].(string)
	if instID != "toolu_ask_text_1" {
		t.Fatalf("expected instance_id=toolu_ask_text_1, got %q (body=%v)", instID, scr)
	}

	stRep, rep := callAPI("reply", map[string]any{
		"pane":        "%0",
		"pid":         100,
		"start":       200,
		"session":     sid,
		"digest":      digest,
		"instance_id": instID,
		"text":        "use option B with PostgreSQL",
	})
	if stRep != http.StatusOK {
		t.Fatalf("#8: free-text reply with instance_id got status=%d body=%v, want 200 OK", stRep, rep)
	}
	if sendCalls.Load() != 1 {
		t.Fatalf("#8: expected 1 corrald PaneSend call, got %d", sendCalls.Load())
	}
	if !strings.HasPrefix(gotSendParams.Gate, "sem:") {
		t.Fatalf("#8: expected sem: gate on free-text reply, got %q", gotSendParams.Gate)
	}
	if string(gotSendParams.Text) != "use option B with PostgreSQL" {
		t.Fatalf("#8: sent text = %q, want %q", string(gotSendParams.Text), "use option B with PostgreSQL")
	}
}

// #9 & #10: Herdr push answer verification:
//   - Checks live snapshot Agents (where terminal_id and state_change_seq live)
//     and rejects when bound fields are missing or changed (#9).
//   - Late AgentSession metadata backfill on an unchanged blocked pane does NOT
//     invalidate valid push tokens (both instance-bound and non-instance) (#10).
func TestHerdrPushAlertAgentsVerificationAndLateAgentSessionBackfill(t *testing.T) {
	// 1. Unit check on seenRounds (#10): late AgentSession backfill bumps Round
	//    but preserves waitRound; genuine status/mark/session changes bump waitRound.
	var sr seenRounds
	sum1 := &herdrSummary{
		Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{
				PaneID: "w1:p1",
				Status: herdr.StatusBlocked,
				Mark:   "tid-1#10",
			}},
		}},
	}
	sr.number(sum1, false)
	c1, ok := sr.current("w1:p1")
	if !ok || c1.n == 0 || c1.waitRound == 0 {
		t.Fatalf("initial seenRounds = (%+v, %v)", c1, ok)
	}
	// Late backfill: AgentSession appears while status=blocked and mark=tid-1#10 unchanged.
	sum2 := &herdrSummary{
		Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{
				PaneID:  "w1:p1",
				Status:  herdr.StatusBlocked,
				Session: "claude-sess-1",
				Mark:    "tid-1#10",
			}},
		}},
	}
	sr.number(sum2, false)
	c2, _ := sr.current("w1:p1")
	if c2.n == c1.n {
		t.Fatalf("expected seenRounds.n to advance on AgentSession backfill (got %d)", c2.n)
	}
	if c2.waitRound != c1.waitRound {
		t.Fatalf("#10: waitRound changed on late AgentSession backfill: %d -> %d", c1.waitRound, c2.waitRound)
	}
	// Genuine state_change_seq bump -> waitRound MUST advance.
	sum3 := &herdrSummary{
		Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{
				PaneID:  "w1:p1",
				Status:  herdr.StatusBlocked,
				Session: "claude-sess-1",
				Mark:    "tid-1#11",
			}},
		}},
	}
	sr.number(sum3, false)
	c3, _ := sr.current("w1:p1")
	if c3.waitRound == c2.waitRound {
		t.Fatalf("#10: waitRound must advance when state mark changes: still %d", c3.waitRound)
	}

	// 2. End-to-end apiAlertAnswer tests for #9 and #10 using fake herdr socket.
	h := newHarness(t)
	cli := h.admin()
	fh := newFakeHerdr(t)
	screen := makeClaudeBashPromptScreen("echo ok")
	fh.setScreen(screen)
	base, id := herdrReplyEnv(t, h, cli, fh)
	digest, _ := cli.do("GET", base+"screen", nil).json()["digest"].(string)
	me := int64(cli.do("GET", "/api/me", nil).json()["id"].(float64))
	tag := waitTagPrefix(id) + "w1:p1"

	// Helper to configure cached herdr snapshot & rounds on server.
	var cachedSnapMu sync.Mutex
	var cachedSnap *herdr.Snapshot
	h.srv.herdrSocks.setServer(id, "k-herdr-9-10", me, func() (*herdr.Snapshot, time.Time) {
		cachedSnapMu.Lock()
		defer cachedSnapMu.Unlock()
		return cachedSnap, time.Now()
	}, nil)
	rounds := &seenRounds{}
	h.srv.herdrSocks.setRounds(id, rounds)
	rounds.number(&herdrSummary{
		Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{
				PaneID: "w1:p1",
				Status: herdr.StatusBlocked,
				Mark:   "tid-1#10",
			}},
		}},
	}, false)
	initWaitRound := h.srv.paneWaitRound(id, "w1:p1")
	initRound := h.srv.paneRound(id, "w1:p1")

	// Cached snapshot still reports old StateSeq=10 (simulating missed transition between polls).
	cachedSnapMu.Lock()
	cachedSnap = &herdr.Snapshot{
		Panes:  []herdr.Pane{{ID: "w1:p1", AgentStatus: herdr.StatusBlocked}},
		Agents: []herdr.Pane{{ID: "w1:p1", AgentStatus: herdr.StatusBlocked, TerminalID: "tid-1", StateSeq: 10}},
	}
	cachedSnapMu.Unlock()

	// Case A (#9): Live snapshot omits TerminalID/StateSeq in Panes, while Agents
	// reports StateSeq=11 (next round with identical screen). MUST reject with 410 and 0 keys!
	fh.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "agent_status": "blocked"}},
		[]any{map[string]any{"pane_id": "w1:p1", "agent_status": "blocked", "terminal_id": "tid-1", "state_change_seq": 11}},
	)
	wA := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag: tag, wait: wA, user: me, session: id, pane: "w1:p1",
		digest: digest, token: "tok-9a", keys: map[string]bool{"1": true}, choices: map[string]string{"1": "Yes"},
		terminalID: "tid-1", stateSeq: 10, round: initRound, waitRound: initWaitRound,
	}, func() bool { return true })
	rA := cli.do("POST", "/api/alerts/answer", map[string]string{"token": "tok-9a", "key": "1"})
	mustStatus(t, rA, http.StatusGone, "#9: live Agents StateSeq change must return 410")
	if got := fh.typed(); len(got) != 0 {
		t.Fatalf("#9: expected 0 keys sent when live Agents StateSeq changed, got %v", got)
	}

	// Case B (#9): Live snapshot omits bound TerminalID/StateSeq in BOTH Panes and Agents.
	// MUST reject with 410 and 0 keys!
	fh.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "agent_status": "blocked"}},
		[]any{map[string]any{"pane_id": "w1:p1", "agent_status": "blocked"}},
	)
	wB := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag: tag, wait: wB, user: me, session: id, pane: "w1:p1",
		digest: digest, token: "tok-9b", keys: map[string]bool{"1": true}, choices: map[string]string{"1": "Yes"},
		terminalID: "tid-1", stateSeq: 10, round: initRound, waitRound: initWaitRound,
	}, func() bool { return true })
	rB := cli.do("POST", "/api/alerts/answer", map[string]string{"token": "tok-9b", "key": "1"})
	mustStatus(t, rB, http.StatusGone, "#9: missing bound TerminalID/StateSeq in live snapshot must return 410")
	if got := fh.typed(); len(got) != 0 {
		t.Fatalf("#9: expected 0 keys sent when bound fields missing, got %v", got)
	}

	// Case C (#10): Late AgentSession metadata backfill bumps seenRounds.n
	// (initRound -> initRound+1) while status=blocked, terminal_id=tid-1, state_change_seq=10
	// stay identical. Valid push token MUST succeed (200 OK)!
	const backfillSID = "cccccccc-3333-4333-8333-333333333355"
	const backfillLog = "/home/user/.claude/projects/-work/" + backfillSID + ".jsonl"
	notifyTimingMu.Lock()
	prevBackfillProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{
			probed:        true,
			scanAt:        time.Now(),
			bootID:        "11111111-1111-4111-8111-111111111111",
			btime:         1700000000,
			hz:            100,
			fgClaudeCount: 1,
			fgClaude:      &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: backfillSID, log: backfillLog, herdrPane: pane, herdrSocket: sock},
			logBytes:      []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_echo_ok","name":"Bash","input":{"command":"echo ok"}}]}}` + "\n"),
			logOK:         true,
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevBackfillProbe
		notifyTimingMu.Unlock()
	})
	rounds.number(&herdrSummary{
		Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{
				PaneID:  "w1:p1",
				Status:  herdr.StatusBlocked,
				Session: "late-session-id",
				Mark:    "tid-1#10",
			}},
		}},
	}, false)
	if h.srv.paneRound(id, "w1:p1") == initRound {
		t.Fatal("test setup: expected paneRound to bump on late AgentSession backfill")
	}
	if h.srv.paneWaitRound(id, "w1:p1") != initWaitRound {
		t.Fatalf("#10: paneWaitRound changed on late AgentSession backfill: %d -> %d", initWaitRound, h.srv.paneWaitRound(id, "w1:p1"))
	}
	fh.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "agent_status": "blocked"}},
		[]any{map[string]any{"pane_id": "w1:p1", "agent_status": "blocked", "terminal_id": "tid-1", "state_change_seq": 10}},
	)
	wC := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag: tag, wait: wC, user: me, session: id, pane: "w1:p1",
		digest: digest, token: "tok-10c", keys: map[string]bool{"1": true}, choices: map[string]string{"1": "Yes"},
		terminalID: "tid-1", stateSeq: 10, round: initRound, waitRound: initWaitRound,
	}, func() bool { return true })
	// Push quick-reply is disabled: /api/alerts/answer always rejects with 410 and sends 0 keys.
	rC := cli.do("POST", "/api/alerts/answer", map[string]string{"token": "tok-10c", "key": "1"})
	mustStatus(t, rC, http.StatusGone, "#10: push quick-reply is disabled and must return 410")
	if got := fh.typed(); len(got) != 0 {
		t.Fatalf("#10: expected 0 keys sent from disabled /api/alerts/answer, got %v", got)
	}
	// In-app approval card reply still succeeds after late AgentSession backfill.
	rCard := cli.do("POST", base+"reply", map[string]any{
		"digest":      digest,
		"keys":        []string{"1"},
		"choice":      "Yes",
		"instance_id": "toolu_echo_ok",
	})
	mustStatus(t, rCard, http.StatusOK, "#10: in-app approval card reply after late AgentSession backfill must succeed")
	if got := fh.typed(); len(got) == 0 {
		t.Fatalf("#10: expected key sent via in-app card reply, got %v", got)
	}
}

// #12: Overflow release maintains bounded per-request state, deduplicates
// concurrent live + sync triggers, and retries failed PermissionRelease RPCs.
func TestGatewayOverflowReleaseDeduplicatesAndRetriesOnFailure(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	h.srv.permHooks.maxPendingPerHost = 2
	h.srv.permHooks.maxPendingPerSession = 2
	h.srv.permHooks.overflowRetryDelay = 10 * time.Millisecond
	var attempts atomic.Int32
	doneCh := make(chan struct{}, 1)
	h.srv.permHooks.overflowReleaseFn = func(_ context.Context, _, _ int64, reqID string) error {
		n := attempts.Add(1)
		if n < 3 {
			return fmt.Errorf("transient rpc error %d for %s", n, reqID)
		}
		select {
		case doneCh <- struct{}{}:
		default:
		}
		return nil
	}
	t.Cleanup(func() {
		h.srv.permHooks.maxPendingPerHost = 0
		h.srv.permHooks.maxPendingPerSession = 0
		h.srv.permHooks.overflowRetryDelay = 0
		h.srv.permHooks.overflowReleaseFn = nil
	})

	tgt := permLaunchTarget{OwnerID: uid, HostID: 10, TmuxSessionID: "$0", TmuxPane: "%0"}
	tok := "launch-ov-12"
	h.srv.permHooks.cacheLaunch(tok, tgt)
	refs := []gw.HostUserRef{{UserID: uid, HostID: 10}}

	// Fill cap with 2 pending requests.
	for i := 1; i <= 2; i++ {
		h.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
			ID: fmt.Sprintf("req-fill-%d", i), LaunchToken: tok, ToolName: "Bash",
			ToolInput: json.RawMessage(`{"command":"echo ok"}`),
		})
	}

	// Trigger overflow for req-ov-1 concurrently via BOTH live event and snapshot sync.
	ovReq := proto.PermissionRequestInfo{
		ID: "req-ov-1", LaunchToken: tok, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"echo overflow"}`),
	}
	h.srv.onCorraldPermissionRequest(refs, ovReq)
	_, _, syncOv := h.srv.permHooks.syncHostWithOverflow(uid, 10, []resolvedLaunchReq{
		{req: proto.PermissionRequestInfo{ID: "req-fill-1", LaunchToken: tok, ToolName: "Bash"}, target: tgt},
		{req: proto.PermissionRequestInfo{ID: "req-fill-2", LaunchToken: tok, ToolName: "Bash"}, target: tgt},
		{req: ovReq, target: tgt},
	}, 0)
	for _, item := range syncOv {
		h.srv.handlePermissionOverflow(uid, 10, item.req, item.reason)
	}

	// Wait for the retry worker to succeed on its 3rd attempt.
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("#12: timed out waiting for overflow release retry to succeed (attempts=%d)", attempts.Load())
	}
	// Give finishOverflowRelease a moment to mark done=true.
	time.Sleep(30 * time.Millisecond)

	// Duplicate trigger after completion MUST NOT fire another release RPC.
	h.srv.handlePermissionOverflow(uid, 10, ovReq, "host_cap")
	time.Sleep(30 * time.Millisecond)
	if got := attempts.Load(); got != 3 {
		t.Fatalf("#12: expected exactly 3 release attempts (2 failures + 1 success, deduped), got %d", got)
	}
}

// #13: Reconnect snapshot backfill (syncHostWithOverflow) shares the same
// releasedSubagent invalidation logic as live upserts, ordered by CreatedAtMs.
func TestReconnectSyncInvalidatesPriorReleasedSubagentRecord(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	st := &permHookStore{nowFn: func() time.Time { return now }}
	tgt := permLaunchTarget{OwnerID: 1, HostID: 2, TmuxSessionID: "$0", TmuxPane: "%0"}
	sctx := permSessionCtx{OwnerID: 1, HostID: 2, WebSessionID: "ws-13", Persistence: store.PersistTmux, TmuxSessionID: "$0", Pane: "%0"}

	// 1. Request A (CreatedAtMs=1000) is registered and released to terminal.
	reqA := proto.PermissionRequestInfo{
		ID: "req-sync-A", LaunchToken: "tok-13", ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"echo same"}`),
		AgentID:   "sub-13", AgentType: "Explore", CreatedAtMs: 1000,
	}
	st.upsertRequestTracked(1, 2, reqA, tgt)
	st.markResolved(1, 2, proto.PermissionResolvedEventData{
		ID: "req-sync-A", Reason: proto.PermissionReasonToTerminal,
		ToolName: "Bash", AgentID: "sub-13", AgentType: "Explore",
	}, tgt)

	// 2. Gateway misses live events; reconnect sync backfills newer request B (CreatedAtMs=2000).
	reqB := proto.PermissionRequestInfo{
		ID: "req-sync-B", LaunchToken: "tok-13", ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"echo same"}`),
		AgentID:   "sub-13", AgentType: "Explore", CreatedAtMs: 2000,
	}
	st.syncHostWithOverflow(1, 2, []resolvedLaunchReq{{req: reqB, target: tgt}}, 0)

	// Request B is then also released to terminal.
	st.markResolved(1, 2, proto.PermissionResolvedEventData{
		ID: "req-sync-B", Reason: proto.PermissionReasonToTerminal,
		ToolName: "Bash", AgentID: "sub-13", AgentType: "Explore",
	}, tgt)

	// Matching screen must uniquely find req-sync-B (NOT InstanceAmbiguous with req-sync-A!).
	subScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────",
		" Bash command · from the Explore agent",
		"   echo same",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel",
	}, "\n")
	sem, ok := convo.ParseClaudePromptSemantic(subScreen)
	if !ok {
		t.Fatal("expected subScreen to parse")
	}
	m := st.matchReleasedSubagent(sctx, sem)
	if m.Status != convo.InstanceOK || m.ID != "subperm:req-sync-B" {
		t.Fatalf("#13: matchReleasedSubagent = %+v, want OK/subperm:req-sync-B", m)
	}

	// 3. Stale older request (CreatedAtMs=500 < 2000) arriving via snapshot must NOT
	//    invalidate the newer released record req-sync-B.
	reqOld := proto.PermissionRequestInfo{
		ID: "req-sync-old", LaunchToken: "tok-13", ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"echo old"}`),
		AgentID:   "sub-13", AgentType: "Explore", CreatedAtMs: 500,
	}
	st.syncHostWithOverflow(1, 2, []resolvedLaunchReq{{req: reqOld, target: tgt}}, 0)
	m2 := st.matchReleasedSubagent(sctx, sem)
	if m2.Status != convo.InstanceOK || m2.ID != "subperm:req-sync-B" {
		t.Fatalf("#13: older snapshot entry must not invalidate newer released record, got %+v", m2)
	}
}
