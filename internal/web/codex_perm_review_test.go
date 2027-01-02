package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// TestCodexPermissionStrictThreadAndWebSessionIsolation reproduces B1:
//   - switching a pane from Codex thread A to thread B must hide A's cards on read
//     and reject submit/release of A's card from B
//   - missing convoState (unbound pane) must reject Codex submit/release
//   - another web session opened on the same host pane must not see/submit/release
//     the first web session's Codex card.
func TestCodexPermissionStrictThreadAndWebSessionIsolation(t *testing.T) {
	const threadA = "b1000001-1111-4222-8333-444444444444"
	const threadB = "b1000002-1111-4222-8333-444444444444"

	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	sshSrv := h.sshServer(t.TempDir())

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "devbox", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))

	r1 := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r1, 201, "open session 1")
	sess1ID := r1.json()["id"].(string)

	r2 := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r2, 201, "open session 2")
	sess2ID := r2.json()["id"].(string)

	aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))

	s1, err := h.srv.terms.Get(aliceID, sess1ID)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := h.srv.terms.Get(aliceID, sess2ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*term.Session{s1, s2} {
		s.SetPersistence(store.PersistTmux)
		s.TmuxSession = "codex-work"
		s.TmuxSocket = "/tmp/tmux-1000/default"
		s.SetTmuxSessionID("$42")
	}

	// Capture launch token minted when s1 observes threadA on pane %3.
	var (
		tokMu    sync.Mutex
		lastTok  string
		syncDone = make(chan struct{}, 8)
	)
	h.srv.codexPerms.syncFn = func(_ context.Context, _, _ int64, threads []proto.CodexWatchThread) error {
		tokMu.Lock()
		if len(threads) > 0 {
			lastTok = threads[0].LaunchToken
		}
		tokMu.Unlock()
		select {
		case syncDone <- struct{}{}:
		default:
		}
		return nil
	}

	st1 := h.srv.convos.get(convoStateKey(s1, "%3"))
	st1.mu.Lock()
	st1.agent = proto.PermissionAgentCodex
	st1.sid = threadA
	st1.log = "/home/alice/.codex/sessions/2026/12/07/rollout-2026-12-07-" + threadA + ".jsonl"
	st1.mu.Unlock()

	h.srv.observeCodexConversation(s1, "%3", st1)
	<-syncDone

	tokMu.Lock()
	tok := lastTok
	tokMu.Unlock()
	if tok == "" {
		t.Fatal("expected launch token minted for s1")
	}

	// Incoming pending Codex request for threadA on s1 / pane %3.
	h.srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: aliceID, HostID: hostID}}, proto.PermissionRequestInfo{
		ID:          "cx-b1-req",
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: tok,
		SessionID:   threadA,
		ToolName:    proto.CodexToolCommand,
		ToolInput:   json.RawMessage(`{"command":"ls","cwd":"/repo","available_decisions":["accept","cancel"]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})

	// 1. Reading on s1 pane %3 with threadA returns the card.
	var ansA convoAnswer
	h.srv.attachConversationPermission(s1, "%3", st1, &ansA)
	if len(ansA.PermissionRequests) != 1 || ansA.PermissionRequests[0].ID != "cx-b1-req" {
		t.Fatalf("expected request for matching threadA on s1, got %+v", ansA.PermissionRequests)
	}

	// 2. Reading on s2 (different web session on same host pane %3, even if bound to threadA) MUST NOT see s1's card.
	st2 := h.srv.convos.get(convoStateKey(s2, "%3"))
	st2.mu.Lock()
	st2.agent = proto.PermissionAgentCodex
	st2.sid = threadA
	st2.mu.Unlock()
	var ansS2 convoAnswer
	h.srv.attachConversationPermission(s2, "%3", st2, &ansS2)
	if len(ansS2.PermissionRequests) != 0 {
		t.Fatalf("other web session s2 must not see s1's Codex card, got %+v", ansS2.PermissionRequests)
	}
	// s2 submit & release MUST return 404.
	resp := alice.do("POST", "/api/sessions/"+sess2ID+"/conversation/permission", map[string]any{
		"request_id": "cx-b1-req", "pane": "%3", "behavior": "allow",
	})
	mustStatus(t, resp, http.StatusNotFound, "s2 submit must be 404")
	resp = alice.do("POST", "/api/sessions/"+sess2ID+"/conversation/permission/release", map[string]any{
		"request_id": "cx-b1-req", "pane": "%3",
	})
	mustStatus(t, resp, http.StatusNotFound, "s2 release must be 404")

	// 3. Switching s1 pane %3 to threadB: read, submit, and release of threadA's card MUST fail.
	st1.mu.Lock()
	st1.sid = threadB
	st1.mu.Unlock()
	var ansB convoAnswer
	h.srv.attachConversationPermission(s1, "%3", st1, &ansB)
	if len(ansB.PermissionRequests) != 0 {
		t.Fatalf("threadB must not see threadA's Codex card, got %+v", ansB.PermissionRequests)
	}
	resp = alice.do("POST", "/api/sessions/"+sess1ID+"/conversation/permission", map[string]any{
		"request_id": "cx-b1-req", "pane": "%3", "behavior": "allow",
	})
	mustStatus(t, resp, http.StatusNotFound, "threadB submit of threadA card must be 404")
	resp = alice.do("POST", "/api/sessions/"+sess1ID+"/conversation/permission/release", map[string]any{
		"request_id": "cx-b1-req", "pane": "%3",
	})
	mustStatus(t, resp, http.StatusNotFound, "threadB release of threadA card must be 404")

	// 4. Missing convoState (unbound pane) must also reject Codex submit & release.
	h.srv.convos.forgetPrefix(convoStateKey(s1, "%3"))
	resp = alice.do("POST", "/api/sessions/"+sess1ID+"/conversation/permission", map[string]any{
		"request_id": "cx-b1-req", "pane": "%3", "behavior": "allow",
	})
	mustStatus(t, resp, http.StatusNotFound, "unbound pane submit must be 404")
	resp = alice.do("POST", "/api/sessions/"+sess1ID+"/conversation/permission/release", map[string]any{
		"request_id": "cx-b1-req", "pane": "%3",
	})
	mustStatus(t, resp, http.StatusNotFound, "unbound pane release must be 404")
}

// TestCodexPermissionTmuxPaneNoWildcard reproduces B2:
// missing pane on either side must never wildcard-match for Codex.
func TestCodexPermissionTmuxPaneNoWildcard(t *testing.T) {
	const threadA = "b2000001-1111-4222-8333-444444444444"

	srv := &Server{}
	srv.permHooks.signer = testPermVault(t, 0x52)

	var syncCalls atomic.Int32
	srv.codexPerms.syncFn = func(_ context.Context, _, _ int64, _ []proto.CodexWatchThread) error {
		syncCalls.Add(1)
		return nil
	}

	sess := &term.Session{
		ID:          "web-b2",
		OwnerID:     10,
		HostID:      100,
		Persistence: store.PersistTmux,
		TmuxSession: "work",
		TmuxSocket:  "/tmp/tmux-1000/default",
	}
	sess.SetTmuxSessionID("$9")

	// 1. Observing a tmux Codex conversation WITHOUT pane must NOT mint a panelless token.
	stNoPane := &convoState{
		agent: proto.PermissionAgentCodex,
		sid:   threadA,
		log:   "/home/alice/.codex/sessions/2026/12/07/rollout-2026-12-07-" + threadA + ".jsonl",
	}
	srv.observeCodexConversation(sess, "", stNoPane)
	time.Sleep(40 * time.Millisecond)
	if syncCalls.Load() != 0 {
		t.Fatalf("expected panelless tmux entry not to register Codex watch, got %d sync calls", syncCalls.Load())
	}

	// 2. Request bound to explicit pane %3 must NOT match a panelless caller (pane == "")
	//    nor another pane %4.
	tokPane3, err := srv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:       10,
		HostID:        100,
		TmuxSocket:    "/tmp/tmux-1000/default",
		TmuxSessionID: "$9",
		TmuxPane:      "%3",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: 10, HostID: 100}}, proto.PermissionRequestInfo{
		ID:          "cx-b2-pane3",
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: tokPane3,
		SessionID:   threadA,
		ToolName:    proto.CodexToolCommand,
		ToolInput:   json.RawMessage(`{"command":"ls","available_decisions":["accept","cancel"]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})

	var ansNoPane convoAnswer
	srv.attachConversationPermission(sess, "", stNoPane, &ansNoPane)
	if len(ansNoPane.PermissionRequests) != 0 {
		t.Fatalf("panelless tmux read must not see pane %%3 Codex request, got %+v", ansNoPane.PermissionRequests)
	}
	var ansPane4 convoAnswer
	srv.attachConversationPermission(sess, "%4", stNoPane, &ansPane4)
	if len(ansPane4.PermissionRequests) != 0 {
		t.Fatalf("pane %%4 must not see pane %%3 Codex request, got %+v", ansPane4.PermissionRequests)
	}
}

// TestCodexValidationStrictB3B8B9B10 reproduces B3, B8, B9, B10.
func TestCodexValidationStrictB3B8B9B10(t *testing.T) {
	// B3: Questions strict validation.
	qReq := proto.PermissionRequestInfo{
		ID:        "req-b3",
		AgentKind: proto.PermissionAgentCodex,
		ToolName:  proto.CodexToolQuestion,
		ToolInput: json.RawMessage(`{"questions":[{"id":"q1","question":"Pick DB","is_other":false,"options":[{"label":"SQLite"},{"label":"Postgres"}]},{"id":"q2","question":"Port?","is_other":true,"options":[{"label":"8080"}]}]}`),
	}
	idx0, idx1 := 0, 1
	b3Bad := []struct {
		name string
		body permissionAnswerBody
	}{
		{
			name: "unknown question_id even with valid index",
			body: permissionAnswerBody{
				Behavior: proto.PermissionBehaviorAllow,
				Answers: []permissionQuestionAnswer{
					{QuestionID: "unknown", Index: &idx0, Selected: []string{"SQLite"}},
					{QuestionID: "q2", Index: &idx1, Text: "9090"},
				},
			},
		},
		{
			name: "duplicate question answer",
			body: permissionAnswerBody{
				Behavior: proto.PermissionBehaviorAllow,
				Answers: []permissionQuestionAnswer{
					{QuestionID: "q1", Selected: []string{"SQLite"}},
					{QuestionID: "q1", Selected: []string{"Postgres"}},
					{QuestionID: "q2", Text: "9090"},
				},
			},
		},
		{
			name: "option not in request list",
			body: permissionAnswerBody{
				Behavior: proto.PermissionBehaviorAllow,
				Answers: []permissionQuestionAnswer{
					{QuestionID: "q1", Selected: []string{"Oracle"}},
					{QuestionID: "q2", Selected: []string{"8080"}},
				},
			},
		},
		{
			name: "multiple selected options",
			body: permissionAnswerBody{
				Behavior: proto.PermissionBehaviorAllow,
				Answers: []permissionQuestionAnswer{
					{QuestionID: "q1", Selected: []string{"SQLite", "Postgres"}},
					{QuestionID: "q2", Selected: []string{"8080"}},
				},
			},
		},
		{
			name: "free text on fixed-option question",
			body: permissionAnswerBody{
				Behavior: proto.PermissionBehaviorAllow,
				Answers: []permissionQuestionAnswer{
					{QuestionID: "q1", Text: "MySQL"},
					{QuestionID: "q2", Selected: []string{"8080"}},
				},
			},
		},
		{
			name: "answers attached on deny (B8)",
			body: permissionAnswerBody{
				Behavior: proto.PermissionBehaviorDeny,
				Answers:  []permissionQuestionAnswer{{QuestionID: "bogus", Text: "x"}},
			},
		},
		{
			name: "answers attached on cancel (B8)",
			body: permissionAnswerBody{
				Behavior: proto.PermissionBehaviorCancel,
				Answers:  []permissionQuestionAnswer{{QuestionID: "bogus", Text: "x"}},
			},
		},
	}
	for _, tc := range b3Bad {
		t.Run("B3_"+tc.name, func(t *testing.T) {
			if _, err := formatCodexPermissionDecision(qReq, tc.body); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}

	// B8 & B9: Elicitation strict validation + json.Number integer precision/range.
	elReq := proto.PermissionRequestInfo{
		ID:        "req-b8",
		AgentKind: proto.PermissionAgentCodex,
		ToolName:  proto.CodexToolElicitation,
		ToolInput: json.RawMessage(`{"server_name":"srv","mode":"form","simple":true,"complex":false,"fields":[{"name":"title","type":"string","required":true},{"name":"opt","type":"string","required":false},{"name":"mode","type":"enum","required":false,"options":[{"value":" x "},{"value":"x"}]},{"name":"big","type":"integer","required":false}]}`),
	}
	b8Bad := []struct {
		name string
		body permissionAnswerBody
	}{
		{
			name: "extra unknown field",
			body: permissionAnswerBody{
				Behavior:   proto.PermissionBehaviorAllow,
				FormValues: map[string]any{"title": "ok", "extra": "nope"},
			},
		},
		{
			name: "null optional field",
			body: permissionAnswerBody{
				Behavior:   proto.PermissionBehaviorAllow,
				FormValues: map[string]any{"title": "ok", "opt": nil},
			},
		},
		{
			name: "form_values attached on deny",
			body: permissionAnswerBody{
				Behavior:   proto.PermissionBehaviorDeny,
				FormValues: map[string]any{"extra": "nope"},
			},
		},
		{
			name: "form_values attached on cancel",
			body: permissionAnswerBody{
				Behavior:   proto.PermissionBehaviorCancel,
				FormValues: map[string]any{"extra": "nope"},
			},
		},
		{
			name: "integer overflow beyond int64",
			body: permissionAnswerBody{
				Behavior:   proto.PermissionBehaviorAllow,
				FormValues: map[string]any{"title": "ok", "big": json.Number("9223372036854775808")},
			},
		},
		{
			name: "integer fractional value",
			body: permissionAnswerBody{
				Behavior:   proto.PermissionBehaviorAllow,
				FormValues: map[string]any{"title": "ok", "big": json.Number("12.5")},
			},
		},
	}
	for _, tc := range b8Bad {
		t.Run("B8_B9_"+tc.name, func(t *testing.T) {
			if _, err := formatCodexPermissionDecision(elReq, tc.body); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}

	// B9 exact 64-bit integer > 2^53 preserved without rounding + B11 enum with spaces preserved!
	gotExact, err := formatCodexPermissionDecision(elReq, permissionAnswerBody{
		Behavior: proto.PermissionBehaviorAllow,
		FormValues: map[string]any{
			"title": "ok",
			"mode":  " x ",
			"big":   json.Number("9007199254740993"),
		},
	})
	if err != nil {
		t.Fatalf("exact int64 + spaced enum failed: %v", err)
	}
	if !strings.Contains(string(gotExact.UpdatedInput), `"big":9007199254740993`) {
		t.Fatalf("expected exact 9007199254740993 without float rounding, got %s", gotExact.UpdatedInput)
	}
	if !strings.Contains(string(gotExact.UpdatedInput), `"mode":" x "`) {
		t.Fatalf("expected enum value \" x \" preserved without trim, got %s", gotExact.UpdatedInput)
	}

	// B10: empty or unparseable available_decisions -> ONLY cancel allowed.
	for _, raw := range []string{
		`{"command":"ls","available_decisions":[]}`,
		`{"command":"ls"}`,
		`{"command":"ls","available_decisions":"bad"}`,
		`{"command":"ls","available_decisions":["customOnly"]}`,
	} {
		cmdReq := proto.PermissionRequestInfo{
			ID:        "req-b10",
			AgentKind: proto.PermissionAgentCodex,
			ToolName:  proto.CodexToolCommand,
			ToolInput: json.RawMessage(raw),
		}
		for _, badBeh := range []string{proto.PermissionBehaviorAllow, proto.PermissionBehaviorAllowSession, proto.PermissionBehaviorDeny} {
			if _, err := formatCodexPermissionDecision(cmdReq, permissionAnswerBody{Behavior: badBeh}); err == nil {
				t.Fatalf("B10: expected %q rejected for tool_input %s", badBeh, raw)
			}
		}
		if got, err := formatCodexPermissionDecision(cmdReq, permissionAnswerBody{Behavior: proto.PermissionBehaviorCancel}); err != nil || got.Behavior != proto.PermissionBehaviorCancel {
			t.Fatalf("B10: expected cancel allowed for tool_input %s, got (%+v, %v)", raw, got, err)
		}
	}
}

// TestCodexWatchOrderingRetryDedupeAndImmediateRemoval reproduces B4 and B6.
func TestCodexWatchOrderingRetryDedupeAndImmediateRemoval(t *testing.T) {
	const t1 = "b4000001-1111-4222-8333-444444444444"
	const t2 = "b4000002-1111-4222-8333-444444444444"
	const herdrSock = "/run/user/1000/herdr/main.sock"

	srv := &Server{}
	srv.permHooks.signer = testPermVault(t, 0x54)

	var (
		mu       sync.Mutex
		history  [][]proto.CodexWatchThread
		failOnce = true
		blockCh  = make(chan struct{})
		entered1 = make(chan struct{})
		syncCh   = make(chan struct{}, 16)
	)
	callNum := 0
	srv.codexPerms.syncFn = func(_ context.Context, _, _ int64, threads []proto.CodexWatchThread) error {
		mu.Lock()
		callNum++
		n := callNum
		fail := failOnce
		failOnce = false
		mu.Unlock()
		if n == 1 {
			close(entered1)
			<-blockCh
		}
		mu.Lock()
		history = append(history, append([]proto.CodexWatchThread(nil), threads...))
		mu.Unlock()
		select {
		case syncCh <- struct{}{}:
		default:
		}
		if fail {
			return errors.New("transient send failure")
		}
		return nil
	}

	sess := &term.Session{
		ID:          "web-b4-0001",
		OwnerID:     10,
		HostID:      100,
		Persistence: store.PersistHerdr,
	}
	sess.SetHerdrIdentity(herdrSock, "/tmp/herdr")

	st := &convoState{
		agent: proto.PermissionAgentCodex,
		sid:   t1,
		log:   "/home/alice/.codex/sessions/2026/12/07/rollout-2026-12-07-" + t1 + ".jsonl",
	}

	// 1. Trigger sync #1 (t1), which blocks inside syncFn and will fail.
	srv.observeCodexConversation(sess, "w1:p1", st)
	<-entered1

	// While #1 is in flight, switch to t2 then immediately remove via revokeTmuxPaneState / convoRelocNow ->
	// final state should be t2, sent strictly AFTER #1 finishes!
	st.sid = t2
	srv.observeCodexConversation(sess, "w1:p1", st)

	// Release #1.
	close(blockCh)
	<-syncCh // #1 finished (failed)
	<-syncCh // #2 ran serialized after #1 with t2!

	mu.Lock()
	if len(history) < 2 {
		mu.Unlock()
		t.Fatalf("expected at least 2 serialized syncs, got %d", len(history))
	}
	last := history[len(history)-1]
	mu.Unlock()
	if len(last) != 1 || last[0].ThreadID != t2 {
		t.Fatalf("expected final synced thread to be %s, got %+v", t2, last)
	}

	// 2. B4 retry after failure: make next send fail, then call observeCodexConversation with same state -> must retry!
	mu.Lock()
	failOnce = true
	beforeRetryCount := len(history)
	mu.Unlock()
	// Add a second pane with t1 so a send fires and fails.
	stP2 := &convoState{
		agent: proto.PermissionAgentCodex,
		sid:   t1,
		log:   "/home/alice/.codex/sessions/2026/12/07/rollout-2026-12-07-" + t1 + ".jsonl",
	}
	srv.observeCodexConversation(sess, "w1:p2", stP2)
	<-syncCh // failed!

	// Same observeCodexConversation again must NOT early-return — it must retry the failed sync!
	srv.observeCodexConversation(sess, "w1:p2", stP2)
	select {
	case <-syncCh:
	case <-time.After(2 * time.Second):
		t.Fatal("B4: expected failed watch sync to retry on subsequent observeCodexConversation")
	}
	mu.Lock()
	afterRetryCount := len(history)
	mu.Unlock()
	if afterRetryCount < beforeRetryCount+2 {
		t.Fatalf("expected failed sync + retry, got %d -> %d", beforeRetryCount, afterRetryCount)
	}

	// 3. B6 immediate removal on herdr pane close & agent transition without waiting for next read!
	srv.noteHerdrPaneEvent(sess.ID, "pane_closed", json.RawMessage(`{"pane_id":"w1:p2"}`))
	select {
	case <-syncCh:
	case <-time.After(2 * time.Second):
		t.Fatal("B6: expected immediate sync after herdr pane_closed")
	}
	mu.Lock()
	afterClose := history[len(history)-1]
	mu.Unlock()
	if len(afterClose) != 1 || afterClose[0].ThreadID != t2 {
		t.Fatalf("B6: expected only t2 remaining after w1:p2 closed, got %+v", afterClose)
	}

	// Pane switches to gone via onHerdrTransition -> immediately removes w1:p1!
	srv.onHerdrTransition(sess, nil, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p1", Agent: "codex"},
		From: herdr.StatusWorking,
		To:   herdr.StatusGone,
	})
	select {
	case <-syncCh:
	case <-time.After(2 * time.Second):
		t.Fatal("B6: expected immediate sync after herdr StatusGone transition")
	}
	mu.Lock()
	afterGone := history[len(history)-1]
	mu.Unlock()
	if len(afterGone) != 0 {
		t.Fatalf("B6: expected empty watch list after w1:p1 gone, got %+v", afterGone)
	}
}

// TestCodexPermissionExpiryRejectedOnReadAndSubmit reproduces B7 (gateway side):
// an expired Codex request (even 1ms past ExpiresAtMs) must not be returned on
// read and must return 409 already_resolved (timeout) on submit.
func TestCodexPermissionExpiryRejectedOnReadAndSubmit(t *testing.T) {
	const threadA = "b7000001-1111-4222-8333-444444444444"

	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	sshSrv := h.sshServer(t.TempDir())

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "devbox", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))

	r = alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session")
	sessID := r.json()["id"].(string)
	aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))

	sess, err := h.srv.terms.Get(aliceID, sessID)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetPersistence(store.PersistTmux)
	sess.TmuxSession = "codex-work"
	sess.TmuxSocket = "/tmp/tmux-1000/default"
	sess.SetTmuxSessionID("$77")

	st := h.srv.convos.get(convoStateKey(sess, "%3"))
	st.mu.Lock()
	st.agent = proto.PermissionAgentCodex
	st.sid = threadA
	st.log = "/home/alice/.codex/sessions/2026/12/07/rollout-2026-12-07-" + threadA + ".jsonl"
	st.mu.Unlock()

	var tok string
	done := make(chan struct{}, 2)
	h.srv.codexPerms.syncFn = func(_ context.Context, _, _ int64, threads []proto.CodexWatchThread) error {
		if len(threads) > 0 {
			tok = threads[0].LaunchToken
		}
		select {
		case done <- struct{}{}:
		default:
		}
		return nil
	}
	h.srv.observeCodexConversation(sess, "%3", st)
	<-done

	nowMs := time.Now().UnixMilli()
	h.srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: aliceID, HostID: hostID}}, proto.PermissionRequestInfo{
		ID:          "cx-b7-expired",
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: tok,
		SessionID:   threadA,
		ToolName:    proto.CodexToolQuestion,
		ToolInput:   json.RawMessage(`{"questions":[{"id":"q1","question":"Pick?","options":[{"label":"Yes"}]}]}`),
		CreatedAtMs: nowMs - 2000,
		ExpiresAtMs: nowMs - 10, // Expired 10ms ago (well within the old +5000ms grace!)
	})

	var ans convoAnswer
	h.srv.attachConversationPermission(sess, "%3", st, &ans)
	if len(ans.PermissionRequests) != 0 {
		t.Fatalf("B7: expired Codex request must not be returned on read, got %+v", ans.PermissionRequests)
	}

	resp := alice.do("POST", "/api/sessions/"+sessID+"/conversation/permission", map[string]any{
		"request_id": "cx-b7-expired",
		"pane":       "%3",
		"behavior":   "allow",
		"answers": []map[string]any{
			{"question_id": "q1", "selected": []string{"Yes"}},
		},
	})
	mustStatus(t, resp, http.StatusConflict, "B7: submit of expired Codex request must return 409 already_resolved")
	j := resp.json()
	extra, _ := j["extra"].(map[string]any)
	if j["error"] != "already_resolved" || extra["resolved_by"] != proto.PermissionReasonTimeout {
		t.Fatalf("B7: unexpected 409 body: %+v", j)
	}
}

// TestCodexWatchDedupeNoRedundantSend covers B6 (unchanged snapshot sends no RPC).
func TestCodexWatchDedupeNoRedundantSend(t *testing.T) {
	const t1 = "b6000001-1111-4222-8333-444444444444"
	const herdrSock = "/run/user/1000/herdr/main.sock"

	srv := &Server{}
	srv.permHooks.signer = testPermVault(t, 0x56)

	var sends atomic.Int32
	done := make(chan struct{}, 8)
	srv.codexPerms.syncFn = func(_ context.Context, _, _ int64, _ []proto.CodexWatchThread) error {
		sends.Add(1)
		select {
		case done <- struct{}{}:
		default:
		}
		return nil
	}

	s1 := &term.Session{ID: "web-b6-1001", OwnerID: 10, HostID: 100, Persistence: store.PersistHerdr}
	s1.SetHerdrIdentity(herdrSock, "/tmp/herdr")
	s2 := &term.Session{ID: "web-b6-2002", OwnerID: 10, HostID: 100, Persistence: store.PersistHerdr}
	s2.SetHerdrIdentity(herdrSock, "/tmp/herdr")

	st := &convoState{
		agent: proto.PermissionAgentCodex,
		sid:   t1,
		log:   "/home/alice/.codex/sessions/2026/12/07/rollout-2026-12-07-" + t1 + ".jsonl",
	}

	// Register on s1 -> sends 1.
	srv.observeCodexConversation(s1, "w1:p1", st)
	<-done
	if sends.Load() != 1 {
		t.Fatalf("expected 1 send after first pane, got %d", sends.Load())
	}

	// Register same thread on s2 (s2 key sorts after s1 key, so snapshotLocked keeps s1's token -> identical list!).
	srv.observeCodexConversation(s2, "w1:p1", st)
	time.Sleep(50 * time.Millisecond)
	if sends.Load() != 1 {
		t.Fatalf("B6: expected no redundant send when snapshot unchanged on add, got %d", sends.Load())
	}

	// Removing s2 still leaves identical snapshot -> no redundant send!
	srv.codexPerms.forgetSession(srv, s2.ID)
	time.Sleep(50 * time.Millisecond)
	if sends.Load() != 1 {
		t.Fatalf("B6: expected no redundant send when snapshot unchanged on remove, got %d", sends.Load())
	}
}

// TestCodexElicitationHTTPBigIntValidation covers B9 end-to-end through
// apiConversationPermission's JSON decoder (UseNumber).
func TestCodexElicitationHTTPBigIntValidation(t *testing.T) {
	const threadA = "b9000001-1111-4222-8333-444444444444"

	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	sshSrv := h.sshServer(t.TempDir())

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "devbox", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))

	r = alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session")
	sessID := r.json()["id"].(string)
	aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))

	sess, err := h.srv.terms.Get(aliceID, sessID)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetPersistence(store.PersistTmux)
	sess.TmuxSession = "codex-work"
	sess.TmuxSocket = "/tmp/tmux-1000/default"
	sess.SetTmuxSessionID("$99")

	tok, err := h.srv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:       aliceID,
		HostID:        hostID,
		TmuxSocket:    "/tmp/tmux-1000/default",
		TmuxSessionID: "$99",
		TmuxPane:      "%3",
		WebSessionID:  sessID,
	})
	if err != nil {
		t.Fatal(err)
	}
	st := h.srv.convos.get(convoStateKey(sess, "%3"))
	st.mu.Lock()
	st.agent = proto.PermissionAgentCodex
	st.sid = threadA
	st.mu.Unlock()

	h.srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: aliceID, HostID: hostID}}, proto.PermissionRequestInfo{
		ID:          "cx-b9-int",
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: tok,
		SessionID:   threadA,
		ToolName:    proto.CodexToolElicitation,
		ToolInput:   json.RawMessage(`{"server_name":"srv","mode":"form","simple":true,"complex":false,"fields":[{"name":"big","type":"integer","required":true}]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})

	// Overflowing int64 must be rejected with 400.
	resp := alice.do("POST", "/api/sessions/"+sessID+"/conversation/permission",
		json.RawMessage(`{"request_id":"cx-b9-int","pane":"%3","behavior":"allow","form_values":{"big":9223372036854775808}}`))
	mustStatus(t, resp, http.StatusBadRequest, "B9: int64 overflow must return 400")

	// Valid int64 > 2^53 passes validation (reaches corrald unavailable 409, not 400).
	resp = alice.do("POST", "/api/sessions/"+sessID+"/conversation/permission",
		json.RawMessage(`{"request_id":"cx-b9-int","pane":"%3","behavior":"allow","form_values":{"big":9007199254740993}}`))
	mustStatus(t, resp, http.StatusConflict, "B9: valid int64 > 2^53 must pass validation")
}

// TestCodexPermissionMovedTmuxPaneBlockedEvenWithFreshSnapshot reproduces Review-C #1:
// After a tmux pane with a pending Codex card moves to another tmux session, even while
// tmuxWatch still holds a fresh cached snapshot (tmuxCacheHit), read, submit, and release
// must re-check live pane ownership and block the old web session (409 already_resolved on
// submit/release, no card leaked on read, never 500 on verification failure).
func TestCodexPermissionMovedTmuxPaneBlockedEvenWithFreshSnapshot(t *testing.T) {
	const threadA = "c1000001-1111-4222-8333-444444444444"

	h := newHarness(t)
	admin := h.admin()
	dir := t.TempDir()
	logDir := filepath.Join(dir, ".codex", "sessions", "2026", "12", "07")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "rollout-2026-12-07T00-00-00-"+threadA+".jsonl")
	logLine := fmt.Sprintf(`{"timestamp":"2026-12-07T00:00:00Z","type":"session_meta","payload":{"id":%q,"cwd":"/w"}}`+"\n"+
		`{"timestamp":"2026-12-07T00:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"hi"}}`+"\n", threadA)
	if err := os.WriteFile(logPath, []byte(logLine), 0o644); err != nil {
		t.Fatal(err)
	}

	var moved atomic.Bool
	var checkFail atomic.Bool
	sshSrv := h.sshServer(dir)
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case cmd == tmuxResolveSessionIDCommand("dev"):
			return sshExecReply("$0 504 /tmp/tmux-1000/default\n", 0)
		case strings.Contains(cmd, "corral 'tmux_all'"):
			sessForPane1 := "$0\x1fdev"
			if moved.Load() {
				sessForPane1 = "$1\x1fother"
			}
			row0 := "/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fbash\x1f/w\x1f1\x1f0\x1f0\x1fmain"
			row1 := "/tmp/tmux-1000/default\x1f504\x1f" + sessForPane1 + "\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%1\x1f1\x1f101\x1f/dev/pts/1\x1fcodex\x1f/w\x1f0\x1f0\x1f0\x1fwork"
			out := fmt.Sprintf("tmuxpanes=%s\n%s\x00hostnow=%d\x00pid=201\nstart=999\nbtime=1000\nhz=100\nfg=1\nprocstart=999\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/w\nanc=101:bash,\nagent=codex\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,504,0\nTMUX_PANE=%%1\x00",
				row0, row1, time.Now().Unix(), threadA, logPath, time.Now().Unix())
			return sshExecReply(out, 0)
		case strings.Contains(cmd, "#{pid} #{session_id} #{pane_id} #{pane_tty} #{pane_title}"):
			if checkFail.Load() {
				return sshExecReply("ssh error\n", 1)
			}
			if moved.Load() {
				return sshExecReply("paneother=1\x00", 0)
			}
			return sshExecReply("tmux=%1 504 /dev/pts/1 work\x00panetty=/dev/pts/1\x00panetitle=work\x00", 0)
		}
		return nil
	})

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "tmux", "tmux_session": "dev",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hostID := int64(hr.json()["id"].(float64))

	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)
	adminID := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	sess, err := h.srv.terms.Get(adminID, sessID)
	if err != nil {
		t.Fatal(err)
	}

	var (
		tokMu    sync.Mutex
		lastTok  string
		syncDone = make(chan struct{}, 8)
	)
	h.srv.codexPerms.syncFn = func(_ context.Context, _, _ int64, threads []proto.CodexWatchThread) error {
		tokMu.Lock()
		if len(threads) > 0 {
			lastTok = threads[0].LaunchToken
		}
		tokMu.Unlock()
		select {
		case syncDone <- struct{}{}:
		default:
		}
		return nil
	}

	// Open pane %1 before move -> populates convoState and mints launch token.
	rOpen := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251", sessID), nil)
	mustStatus(t, rOpen, http.StatusOK, "open pane %1 before move")
	<-syncDone

	tokMu.Lock()
	tok := lastTok
	tokMu.Unlock()
	if tok == "" {
		t.Fatal("expected Codex launch token")
	}

	// Wait for tmuxWatch to hold a fresh snapshot (tmuxCacheHit) for pane %1.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL); state == tmuxCacheHit {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for fresh tmuxWatch snapshot")
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Register pending Codex card on pane %1.
	h.srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: adminID, HostID: hostID}}, proto.PermissionRequestInfo{
		ID:          "cx-c1-moved",
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: tok,
		SessionID:   threadA,
		ToolName:    proto.CodexToolCommand,
		ToolInput:   json.RawMessage(`{"command":"ls","cwd":"/w","available_decisions":["accept","cancel"]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})

	// Before moving, read returns the card.
	rBefore := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251", sessID), nil)
	mustStatus(t, rBefore, http.StatusOK, "read before move")
	if reqs, _ := rBefore.json()["permission_requests"].([]any); len(reqs) != 1 {
		t.Fatalf("expected 1 permission request before move, got %s", rBefore.Body)
	}

	// Helper to re-seed cached convoState + fresh tmuxWatch snapshot so each path is tested independently
	// against the stale-snapshot window.
	seedFreshCache := func() {
		st := h.srv.convos.get(convoStateKey(sess, "%1"))
		st.mu.Lock()
		st.agent = proto.PermissionAgentCodex
		st.sid = threadA
		st.reason = ""
		st.pane = "%1"
		st.log = logPath
		st.located = time.Now()
		st.bind = &convoBind{Pane: "%1", PID: 201, Start: 999, Session: threadA, Agent: proto.PermissionAgentCodex}
		st.mu.Unlock()
		h.srv.tmuxWatch.mu.Lock()
		if w := h.srv.tmuxWatch.sessToHost[sessID]; w != nil {
			w.mu.Lock()
			w.lastSnapAt = time.Now()
			w.lastSnapBegan = time.Now()
			w.mu.Unlock()
		}
		h.srv.tmuxWatch.mu.Unlock()
		if _, _, _, stCache := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL); stCache != tmuxCacheHit {
			t.Fatalf("expected fresh tmuxCacheHit before check, got %v", stCache)
		}
	}

	// Move pane %1 to session $1 while tmuxWatch snapshot is still fresh!
	moved.Store(true)

	// 1. Submit path must reject with 409 already_resolved (resolved_by=closed).
	seedFreshCache()
	rSub := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission", map[string]any{
		"request_id": "cx-c1-moved", "pane": "%1", "behavior": "allow",
	})
	mustStatus(t, rSub, http.StatusConflict, "submit after pane move")
	jSub := rSub.json()
	extraSub, _ := jSub["extra"].(map[string]any)
	if jSub["error"] != "already_resolved" || extraSub["resolved_by"] != proto.PermissionReasonClosed {
		t.Fatalf("submit after pane move: want already_resolved/closed, got %+v", jSub)
	}

	// 2. Release-to-terminal path must reject with 409 already_resolved (resolved_by=closed).
	seedFreshCache()
	rRel := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission/release", map[string]any{
		"request_id": "cx-c1-moved", "pane": "%1",
	})
	mustStatus(t, rRel, http.StatusConflict, "release after pane move")
	jRel := rRel.json()
	extraRel, _ := jRel["extra"].(map[string]any)
	if jRel["error"] != "already_resolved" || extraRel["resolved_by"] != proto.PermissionReasonClosed {
		t.Fatalf("release after pane move: want already_resolved/closed, got %+v", jRel)
	}

	// 3. Read path must NOT return the Codex card even with fresh watcher snapshot.
	seedFreshCache()
	rRead := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251", sessID), nil)
	if rRead.Status == http.StatusInternalServerError {
		t.Fatalf("read after pane move must not return 500: %s", rRead.Body)
	}
	if rRead.Status == http.StatusOK {
		if reqs, _ := rRead.json()["permission_requests"].([]any); len(reqs) != 0 {
			t.Fatalf("read after pane move leaked Codex card: %s", rRead.Body)
		}
	} else if rRead.Status != http.StatusForbidden && rRead.Status != http.StatusConflict {
		t.Fatalf("unexpected read status after pane move: %d %s", rRead.Status, rRead.Body)
	}

	// 4. Verification failure ("核对不到"): submit/release must return 409 already_resolved (never 500),
	// and read must not leak the card or return 500.
	moved.Store(false)
	checkFail.Store(true)
	seedFreshCache()
	rSubFail := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission", map[string]any{
		"request_id": "cx-c1-moved", "pane": "%1", "behavior": "allow",
	})
	mustStatus(t, rSubFail, http.StatusConflict, "submit when live check fails")
	if j := rSubFail.json(); j["error"] != "already_resolved" {
		t.Fatalf("submit when live check fails: want already_resolved, got %+v", j)
	}
	seedFreshCache()
	rRelFail := admin.do("POST", "/api/sessions/"+sessID+"/conversation/permission/release", map[string]any{
		"request_id": "cx-c1-moved", "pane": "%1",
	})
	mustStatus(t, rRelFail, http.StatusConflict, "release when live check fails")
	if j := rRelFail.json(); j["error"] != "already_resolved" {
		t.Fatalf("release when live check fails: want already_resolved, got %+v", j)
	}
	seedFreshCache()
	rReadFail := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251", sessID), nil)
	if rReadFail.Status == http.StatusInternalServerError {
		t.Fatalf("read when live check fails must not return 500: %s", rReadFail.Body)
	}
	if rReadFail.Status == http.StatusOK {
		if reqs, _ := rReadFail.json()["permission_requests"].([]any); len(reqs) != 0 {
			t.Fatalf("read when live check fails leaked Codex card: %s", rReadFail.Body)
		}
	}
}

// TestCodexPermWatcherSyncStateCleanedOnDetachAndSyncError reproduces Review-C #5 (part 2)
// on the web side: when a detached/deleted host's empty sync fails with ErrNotConnected,
// codexPerms.syncState must not leak entries across repeated host create/delete cycles.
func TestCodexPermWatcherSyncStateCleanedOnDetachAndSyncError(t *testing.T) {
	const herdrSock = "/run/user/1000/herdr/main.sock"

	srv := &Server{}
	srv.permHooks.signer = testPermVault(t, 0x59)

	var (
		mu       sync.Mutex
		detached = make(map[int64]bool)
		syncCh   = make(chan int64, 64)
	)
	srv.codexPerms.syncFn = func(_ context.Context, _, hostID int64, _ []proto.CodexWatchThread) error {
		mu.Lock()
		isDetached := detached[hostID]
		mu.Unlock()
		defer func() {
			select {
			case syncCh <- hostID:
			default:
			}
		}()
		if isDetached {
			return gw.ErrNotConnected
		}
		return nil
	}

	// Persistent host record keeping shared connection alive.
	sKeep := &term.Session{ID: "web-keep", OwnerID: 10, HostID: 100, Persistence: store.PersistHerdr}
	sKeep.SetHerdrIdentity(herdrSock, "/tmp/herdr")
	srv.observeCodexConversation(sKeep, "w1:p1", &convoState{
		agent: proto.PermissionAgentCodex,
		sid:   "c5100000-1111-4222-8333-444444444444",
		log:   "/home/alice/.codex/sessions/2026/12/07/rollout-2026-12-07-c5100000-1111-4222-8333-444444444444.jsonl",
	})
	<-syncCh

	for i := int64(1); i <= 8; i++ {
		hid := 1000 + i
		sid := fmt.Sprintf("c51000%02d-1111-4222-8333-444444444444", i)
		sTmp := &term.Session{ID: fmt.Sprintf("web-tmp-%d", i), OwnerID: 10, HostID: hid, Persistence: store.PersistHerdr}
		sTmp.SetHerdrIdentity(herdrSock, "/tmp/herdr")
		srv.observeCodexConversation(sTmp, "w1:p1", &convoState{
			agent: proto.PermissionAgentCodex,
			sid:   sid,
			log:   "/home/alice/.codex/sessions/2026/12/07/rollout-2026-12-07-" + sid + ".jsonl",
		})
		<-syncCh

		// Simulate host detach BEFORE session close (just like deleteHost does):
		mu.Lock()
		detached[hid] = true
		mu.Unlock()
		srv.onCorraldPermissionHostDisconnected([]gw.HostUserRef{{UserID: 10, HostID: hid}})
		srv.codexPerms.forgetSession(srv, sTmp.ID)
		<-syncCh

		// Wait briefly for runScopeSync goroutine to finish cleanup.
		deadline := time.Now().Add(2 * time.Second)
		for {
			srv.codexPerms.mu.Lock()
			st := srv.codexPerms.syncState[permScopeKey{ownerID: 10, hostID: hid}]
			running := st != nil && st.running
			srv.codexPerms.mu.Unlock()
			if !running {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("iter %d: runScopeSync did not finish", i)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	srv.codexPerms.mu.Lock()
	byHostLen := len(srv.codexPerms.byHost)
	syncStateLen := len(srv.codexPerms.syncState)
	srv.codexPerms.mu.Unlock()
	if byHostLen != 1 || syncStateLen != 1 {
		t.Fatalf("codexPerms state leaked after repeated host detaches: byHost=%d syncState=%d (want 1, 1)", byHostLen, syncStateLen)
	}
}
