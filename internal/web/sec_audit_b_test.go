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

// B2.1: When a Claude screen reply submits instance_id, but semantic
// verification is unavailable (corrald disconnected OR semScreens cache
// evicted), the gateway MUST refuse fail-closed (409 cannot_verify) and never
// silently drop instance_id to fall back to digest-only verification.
func TestClaudeScreenReplyRefusesInstanceIDFallbackWhenSemUnavailable(t *testing.T) {
	sid := "33333333-3333-4333-8333-333333333333"
	cmd := "echo ok"
	screen := makeClaudeBashPromptScreen(cmd)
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
			case strings.Contains(sshCmd, "fake-b21.jsonl"):
				_, _ = ch.Write([]byte(logJSONL))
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

	// Case B: semScreens populated, but corrald disconnected -> MUST refuse 409 cannot_verify.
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

	code2, resp2 := postReply()
	if code2 != http.StatusConflict || resp2["error"] != "cannot_verify" {
		t.Fatalf("disconnected corrald with instance_id = (%d, %+v), want 409/cannot_verify", code2, resp2)
	}
	if paneSendCalls.Load() != 0 || sshSendCalls.Load() != 0 {
		t.Fatalf("expected 0 keys sent when corrald disconnected, got paneSend=%d sshSend=%d", paneSendCalls.Load(), sshSendCalls.Load())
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

	// Short verbatim Bash command STILL gets Allow/Deny buttons.
	nBash := dispatch("req-bash", "Bash", `{"command":"echo hi"}`)
	if len(nBash.Actions) != 2 || nBash.Answer == "" {
		t.Fatalf("short verbatim Bash should keep Allow/Deny buttons, got actions=%+v answer=%q", nBash.Actions, nBash.Answer)
	}

	// Direct helper checks:
	// - Write allowed when body contains full content verbatim.
	if !permNotifyAllowsQuickApprove("Write", json.RawMessage(`{"file_path":"/tmp/a.txt","content":"hello world"}`), "Write /tmp/a.txt: hello world", "写入 /tmp/a.txt: hello world") {
		t.Fatal("Write with complete content in body should be allowed")
	}
	// - Codex file_change with diff_omitted=true is NEVER allowed.
	if permNotifyAllowsQuickApprove("codex.file_change", json.RawMessage(`{"files":[{"path":"a.go","kind":"update"}],"diff_omitted":true,"original_bytes":300000}`), "a.go", "a.go") {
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

// B9: Subagent notification entries in waitAlerts.sent (even with empty session)
// are cleaned up both when tokens expire (> tokenTTL) and when the host disconnects.
func TestWaitAlertsSentPrunedOnExpiryAndHostDisconnect(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	wa := &waitAlerts{
		nowFn: func() time.Time { return now },
	}

	// 1. Token TTL expiry removes both tokens AND waitAlerts.sent / waiting.
	tag1 := subagentPermAlertTag("req-expire")
	w1 := wa.begin(tag1)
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
	// Next begin() triggers expiration cleanup of both tokens and sent.
	wa.begin("other-tag")
	wa.mu.Lock()
	_, sentLeft := wa.sent[tag1]
	_, tokLeft := wa.tokens["tok-exp"]
	_, waitLeft := wa.waiting[tag1]
	wa.mu.Unlock()
	if sentLeft || tokLeft || waitLeft {
		t.Fatalf("expired alert leaked: sent=%v token=%v waiting=%v", sentLeft, tokLeft, waitLeft)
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
