package web

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// TestCodexLaunchFlagsPreserveDaemonMode verifies Corral never passes flags
// that push Codex TUI out of shared app-server daemon mode (--no-daemon,
// --profile, --strict-config, --dangerously-bypass-hook-trust, or non-features
// -c/--config overrides).
func TestCodexLaunchFlagsPreserveDaemonMode(t *testing.T) {
	forbidden := []string{
		"--no-daemon",
		"-c",
		"--config",
		"-p",
		"--profile",
		"--strict-config",
		"--dangerously-bypass-hook-trust",
	}
	cases := []struct {
		name string
		how  agentStart
	}{
		{name: "fresh", how: agentStart{}},
		{name: "with model", how: agentStart{model: "gpt-5.4"}},
		{name: "with worktree", how: agentStart{worktree: true}},
		{name: "with model and worktree", how: agentStart{model: "o3", worktree: true}},
		{name: "resume", how: agentStart{resume: "01984de2-8f74-7c91-a3b2-5c5e937cf318"}},
		{name: "fork", how: agentStart{resume: "01984de2-8f74-7c91-a3b2-5c5e937cf318", fork: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := agentArgs("codex", tc.how)
			for _, a := range args {
				for _, bad := range forbidden {
					if a == bad || strings.HasPrefix(a, bad+"=") {
						t.Fatalf("codex agentArgs(%s) emitted daemon-disabling flag %q in %v", tc.name, a, args)
					}
				}
			}
			if tc.how.model != "" && tc.how.resume == "" {
				idx := slices.Index(args, "--model")
				if idx < 0 || idx+1 >= len(args) || args[idx+1] != tc.how.model {
					t.Fatalf("expected --model %q in %v", tc.how.model, args)
				}
			}
			herdrCmd := agentStartCmd("/tmp/herdr.sock", "w1:p1", "codex-a", "codex", tc.how)
			tmuxCmd := agentTmuxCmdWithSocket("codex-a", "/home/alice/repo", "codex", "", tc.how, "")
			for _, cmd := range []string{herdrCmd, tmuxCmd} {
				for _, bad := range []string{"--no-daemon", "--strict-config", "--dangerously-bypass-hook-trust", "--profile"} {
					if strings.Contains(cmd, bad) {
						t.Fatalf("launch command unexpectedly contained %q: %s", bad, cmd)
					}
				}
			}
		})
	}
}

func TestFormatCodexPermissionDecision(t *testing.T) {
	// 1. Command approval honors available_decisions.
	cmdReq := proto.PermissionRequestInfo{
		ID:        "req-cmd",
		AgentKind: proto.PermissionAgentCodex,
		ToolName:  proto.CodexToolCommand,
		ToolInput: json.RawMessage(`{"command":"npm test","cwd":"/repo","available_decisions":["accept","decline","cancel"]}`),
	}
	if got, err := formatCodexPermissionDecision(cmdReq, permissionAnswerBody{Behavior: proto.PermissionBehaviorAllow}); err != nil || got.Behavior != proto.PermissionBehaviorAllow {
		t.Fatalf("allow: got=%+v err=%v", got, err)
	}
	if _, err := formatCodexPermissionDecision(cmdReq, permissionAnswerBody{Behavior: proto.PermissionBehaviorAllowSession}); err == nil {
		t.Fatal("expected allow_session rejected when absent from available_decisions")
	}
	if got, err := formatCodexPermissionDecision(cmdReq, permissionAnswerBody{Behavior: proto.PermissionBehaviorCancel}); err != nil || got.Behavior != proto.PermissionBehaviorCancel {
		t.Fatalf("cancel: got=%+v err=%v", got, err)
	}

	// 2. File change approval supports all 4 behaviors when diffs are present.
	fcReq := proto.PermissionRequestInfo{
		ID:        "req-fc",
		AgentKind: proto.PermissionAgentCodex,
		ToolName:  proto.CodexToolFileChange,
		ToolInput: json.RawMessage(`{"files":[{"path":"a.go","kind":"update"}]}`),
	}
	for _, b := range []string{proto.PermissionBehaviorAllow, proto.PermissionBehaviorAllowSession, proto.PermissionBehaviorDeny, proto.PermissionBehaviorCancel} {
		if got, err := formatCodexPermissionDecision(fcReq, permissionAnswerBody{Behavior: b}); err != nil || got.Behavior != b {
			t.Fatalf("file change %q: got=%+v err=%v", b, got, err)
		}
	}

	// 2b. #4: File change approval with diff_omitted=true MUST reject allow and
	// allow_session while still permitting deny and cancel.
	fcOmittedReq := proto.PermissionRequestInfo{
		ID:        "req-fc-omitted",
		AgentKind: proto.PermissionAgentCodex,
		ToolName:  proto.CodexToolFileChange,
		ToolInput: json.RawMessage(`{"files":[{"path":"big.go","kind":"update"}],"diff_omitted":true,"original_bytes":320000}`),
	}
	for _, b := range []string{proto.PermissionBehaviorAllow, proto.PermissionBehaviorAllowSession} {
		if _, err := formatCodexPermissionDecision(fcOmittedReq, permissionAnswerBody{Behavior: b}); err == nil {
			t.Fatalf("#4: diff_omitted file change must reject %q", b)
		}
	}
	for _, b := range []string{proto.PermissionBehaviorDeny, proto.PermissionBehaviorCancel} {
		if got, err := formatCodexPermissionDecision(fcOmittedReq, permissionAnswerBody{Behavior: b}); err != nil || got.Behavior != b {
			t.Fatalf("#4: diff_omitted file change must still permit %q: got=%+v err=%v", b, got, err)
		}
	}

	// 3. Questions (1-3 questions) map by question_id into Codex ToolRequestUserInputResponse shape.
	qReq := proto.PermissionRequestInfo{
		ID:        "req-q",
		AgentKind: proto.PermissionAgentCodex,
		ToolName:  proto.CodexToolQuestion,
		ToolInput: json.RawMessage(`{"questions":[{"id":"q1","question":"Pick DB","options":[{"label":"SQLite"}]},{"id":"q2","question":"Port?","is_other":true}]}`),
	}
	gotQ, err := formatCodexPermissionDecision(qReq, permissionAnswerBody{
		Behavior: proto.PermissionBehaviorAllow,
		Answers: []permissionQuestionAnswer{
			{QuestionID: "q1", Question: "Pick DB", Selected: []string{"SQLite"}},
			{QuestionID: "q2", Question: "Port?", Text: "8080"},
		},
	})
	if err != nil {
		t.Fatalf("question allow: %v", err)
	}
	var qPayload struct {
		Answers map[string]struct {
			Answers []string `json:"answers"`
		} `json:"answers"`
	}
	if err := json.Unmarshal(gotQ.UpdatedInput, &qPayload); err != nil {
		t.Fatalf("unmarshal question UpdatedInput: %v", err)
	}
	if len(qPayload.Answers["q1"].Answers) != 1 || qPayload.Answers["q1"].Answers[0] != "SQLite" ||
		len(qPayload.Answers["q2"].Answers) != 1 || qPayload.Answers["q2"].Answers[0] != "8080" {
		t.Fatalf("unexpected formatted answers: %+v", qPayload.Answers)
	}

	// 4. Simple elicitation validates types & required fields; complex elicitation rejects allow.
	simpleElicit := proto.PermissionRequestInfo{
		ID:        "req-el-simple",
		AgentKind: proto.PermissionAgentCodex,
		ToolName:  proto.CodexToolElicitation,
		ToolInput: json.RawMessage(`{"server_name":"srv","mode":"form","simple":true,"complex":false,"fields":[{"name":"title","type":"string","required":true},{"name":"count","type":"integer","minimum":1,"maximum":5},{"name":"flag","type":"boolean"}]}`),
	}
	if _, err := formatCodexPermissionDecision(simpleElicit, permissionAnswerBody{
		Behavior:   proto.PermissionBehaviorAllow,
		FormValues: map[string]any{"count": float64(2)},
	}); err == nil {
		t.Fatal("expected missing required title to fail")
	}
	gotE, err := formatCodexPermissionDecision(simpleElicit, permissionAnswerBody{
		Behavior:   proto.PermissionBehaviorAllow,
		FormValues: map[string]any{"title": "hello", "count": float64(3), "flag": true},
	})
	if err != nil {
		t.Fatalf("simple elicitation allow: %v", err)
	}
	if !strings.Contains(string(gotE.UpdatedInput), `"title":"hello"`) || !strings.Contains(string(gotE.UpdatedInput), `"count":3`) {
		t.Fatalf("unexpected elicitation payload: %s", gotE.UpdatedInput)
	}

	complexElicit := proto.PermissionRequestInfo{
		ID:        "req-el-complex",
		AgentKind: proto.PermissionAgentCodex,
		ToolName:  proto.CodexToolElicitation,
		ToolInput: json.RawMessage(`{"server_name":"srv","mode":"url","simple":false,"complex":true,"url":"https://example.com"}`),
	}
	if _, err := formatCodexPermissionDecision(complexElicit, permissionAnswerBody{Behavior: proto.PermissionBehaviorAllow}); err == nil {
		t.Fatal("expected complex elicitation allow to fail")
	}
	if got, err := formatCodexPermissionDecision(complexElicit, permissionAnswerBody{Behavior: proto.PermissionBehaviorDeny}); err != nil || got.Behavior != proto.PermissionBehaviorDeny {
		t.Fatalf("complex elicitation deny: got=%+v err=%v", got, err)
	}
}

func TestCodexPermissionRoutingAndObserveLifecycle(t *testing.T) {
	srv := &Server{}
	srv.permHooks.signer = testPermVault(t, 0x51)

	const herdrSock = "/run/user/1000/herdr/main.sock"
	const threadA = "01984de2-8f74-7c91-a3b2-5c5e937cf318"
	const threadB = "11984de2-8f74-7c91-a3b2-5c5e937cf319"

	var (
		mu      sync.Mutex
		updates [][]proto.CodexWatchThread
		doneCh  = make(chan struct{}, 8)
	)
	srv.codexPerms.syncFn = func(_ context.Context, ownerID, hostID int64, threads []proto.CodexWatchThread) error {
		mu.Lock()
		updates = append(updates, append([]proto.CodexWatchThread(nil), threads...))
		mu.Unlock()
		select {
		case doneCh <- struct{}{}:
		default:
		}
		return nil
	}

	sess := &term.Session{
		ID:          "web-1",
		OwnerID:     10,
		HostID:      100,
		HostName:    "prod",
		Persistence: store.PersistHerdr,
	}
	sess.SetHerdrIdentity(herdrSock, "/tmp/herdr-dir")

	// Observe bound Codex pane -> mints launch token & syncs threadA + codexHome.
	st := &convoState{
		agent: "codex",
		sid:   threadA,
		log:   "/home/alice/.codex-work/sessions/2026/12/07/rollout-2026-12-07-" + threadA + ".jsonl",
	}
	srv.observeCodexConversation(sess, "w1:p1", st)
	<-doneCh

	mu.Lock()
	if len(updates) != 1 || len(updates[0]) != 1 {
		t.Fatalf("expected 1 watch update with 1 thread, got %+v", updates)
	}
	watched := updates[0][0]
	mu.Unlock()

	if watched.ThreadID != threadA || watched.CodexHome != "/home/alice/.codex-work" || !proto.ValidPermissionLaunchToken(watched.LaunchToken) {
		t.Fatalf("unexpected watched thread: %+v", watched)
	}

	// Incoming Codex permission request routes ONLY to matching Codex pane (not Claude or another pane).
	srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: 10, HostID: 100}}, proto.PermissionRequestInfo{
		ID:          "cx-req-1",
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: watched.LaunchToken,
		SessionID:   threadA,
		ToolName:    proto.CodexToolCommand,
		ToolInput:   json.RawMessage(`{"command":"git status","cwd":"/repo"}`),
		CreatedAtMs: 1000,
	})

	ctxMatch := herdrPermCtx(10, 100, "web-1", herdrSock, "", "w1:p1")
	ctxMatch.ThreadID = threadA
	if reqs, _ := srv.permHooks.matchAllForConversation(ctxMatch, "codex", ""); len(reqs) != 1 || reqs[0].ID != "cx-req-1" || reqs[0].AgentKind != "codex" {
		t.Fatalf("expected Codex request on matching Codex pane, got %+v", reqs)
	}
	if reqs, _ := srv.permHooks.matchAllForConversation(ctxMatch, "claude", ""); len(reqs) != 0 {
		t.Fatalf("Codex request must never appear on a Claude conversation, got %+v", reqs)
	}
	ctxOtherPane := herdrPermCtx(10, 100, "web-1", herdrSock, "", "w1:p2")
	ctxOtherPane.ThreadID = threadA
	if reqs, _ := srv.permHooks.matchAllForConversation(ctxOtherPane, "codex", ""); len(reqs) != 0 {
		t.Fatalf("Codex request must not leak to another pane, got %+v", reqs)
	}

	// Thread switch -> syncs threadB.
	st.sid = threadB
	srv.observeCodexConversation(sess, "w1:p1", st)
	<-doneCh
	mu.Lock()
	if len(updates) != 2 || len(updates[1]) != 1 || updates[1][0].ThreadID != threadB {
		t.Fatalf("expected thread switch to %s, got %+v", threadB, updates)
	}
	mu.Unlock()

	// Session close -> clears watched threads so corrald unsubscribes & disconnects.
	srv.codexPerms.forgetSession(srv, sess.ID)
	<-doneCh
	mu.Lock()
	if len(updates) != 3 || len(updates[2]) != 0 {
		t.Fatalf("expected empty thread list after session close, got %+v", updates)
	}
	mu.Unlock()
}

func TestCodexPermissionAuditAndValidationHTTP(t *testing.T) {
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

	me := alice.do("GET", "/api/me", nil).json()
	aliceID := int64(me["id"].(float64))

	s, err := h.srv.terms.Get(aliceID, sessID)
	if err != nil {
		t.Fatal(err)
	}
	s.SetPersistence(store.PersistTmux)
	s.TmuxSession = "codex-work"
	s.TmuxSocket = "/tmp/tmux-1000/default"
	s.SetTmuxSessionID("$42")

	tok, err := h.srv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:       aliceID,
		HostID:        hostID,
		TmuxSocket:    "/tmp/tmux-1000/default",
		TmuxSessionID: "$42",
		TmuxPane:      "%3",
		WebSessionID:  sessID,
	})
	if err != nil {
		t.Fatalf("mintLaunchToken: %v", err)
	}
	st := h.srv.convos.get(convoStateKey(s, "%3"))
	st.mu.Lock()
	st.agent = proto.PermissionAgentCodex
	st.sid = "01984de2-8f74-7c91-a3b2-5c5e937cf318"
	st.mu.Unlock()

	// Register a resolved Codex request to test already_resolved audit with agent=codex.
	h.srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: aliceID, HostID: hostID}}, proto.PermissionRequestInfo{
		ID:          "cx-req-done",
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: tok,
		SessionID:   "01984de2-8f74-7c91-a3b2-5c5e937cf318",
		ToolName:    proto.CodexToolCommand,
		ToolInput:   json.RawMessage(`{"command":"echo secret-token","cwd":"/repo"}`),
		CreatedAtMs: 1000,
	})
	h.srv.onCorraldPermissionResolved([]gw.HostUserRef{{UserID: aliceID, HostID: hostID}}, proto.PermissionResolvedEventData{
		ID:          "cx-req-done",
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: tok,
		ToolName:    proto.CodexToolCommand,
		Reason:      proto.PermissionReasonTerminal,
	})

	r = alice.do("POST", "/api/sessions/"+sessID+"/conversation/permission", map[string]any{
		"request_id": "cx-req-done",
		"pane":       "%3",
		"behavior":   "allow_session",
	})
	mustStatus(t, r, http.StatusConflict, "already resolved Codex request")

	// Verify audit event recorded agent="codex", tool="codex.command", decision="allow_session", and no command content.
	auditResp := admin.do("GET", "/api/admin/audit?action=session.permission_answer", nil)
	mustStatus(t, auditResp, 200, "list audit")
	rawAudit := string(auditResp.Body)
	if !strings.Contains(rawAudit, `"agent":"codex"`) ||
		!strings.Contains(rawAudit, `"tool":"codex.command"`) ||
		!strings.Contains(rawAudit, `"decision":"allow_session"`) ||
		!strings.Contains(rawAudit, sessID) {
		t.Fatalf("unexpected audit detail: %s", rawAudit)
	}
	if strings.Contains(rawAudit, "secret-token") || strings.Contains(rawAudit, tok) {
		t.Fatalf("audit detail leaked forbidden content: %s", rawAudit)
	}
}
