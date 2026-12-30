package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestAgyACPObservedSessionAndRaceFreeMerge(t *testing.T) {
	const sid1 = "11111111-2222-4333-8444-555555555501"
	const sid2 = "22222222-3333-4444-8555-666666666602"

	var (
		listMu       sync.Mutex
		listSessions []proto.AgyACPSessionSnap
		listGate     chan struct{}
		listStarted  chan struct{}
		closedSIDs   []string
	)

	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		switch req.Method {
		case proto.MethodAgyACPList:
			listMu.Lock()
			gate := listGate
			started := listStarted
			listMu.Unlock()
			if started != nil {
				close(started)
			}
			if gate != nil {
				<-gate
			}
			listMu.Lock()
			cp := append([]proto.AgyACPSessionSnap(nil), listSessions...)
			listMu.Unlock()
			resBytes, _ := json.Marshal(proto.AgyACPListResult{Sessions: cp})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodAgyACPClose:
			var p proto.AgyACPCloseParams
			_ = json.Unmarshal(req.Params, &p)
			listMu.Lock()
			closedSIDs = append(closedSIDs, p.SID)
			listMu.Unlock()
			resBytes, _ := json.Marshal(proto.AgyACPCloseResult{OK: true})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		default:
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: json.RawMessage(`{}`)})
		}
	})

	env.srv.cfg = &config.Config{}
	env.srv.observer = newHostObserverManager(env.srv)
	t.Cleanup(func() { env.srv.observer.Close() })
	env.srv.events = newEventHub(env.srv)

	// 1. Deterministic obs_<hostID>_<16hex>, Info fields, and HerdrSummary Meta.
	snap1 := proto.AgyACPSessionSnap{
		SID:              sid1,
		WorkerInstanceID: "inst-1",
		CWD:              "/work/demo",
		Title:            "Refactor ACP gateway",
		CurrentModelID:   "gemini-3-pro",
		CurrentModeID:    "accept-edits",
		Phase:            proto.AgyACPPhaseStreaming,
		Sandbox:          proto.AgyACPSandboxEnabled,
		CreatedAtMs:      time.Now().UnixMilli(),
		UpdatedAtMs:      time.Now().UnixMilli(),
	}
	obs := env.srv.observer.UpsertACPSession(env.userID, env.hostID, "box", snap1, nil)
	if obs == nil {
		t.Fatal("expected observed ACP session")
	}
	wantID := term.ObservedSessionID(term.ObservedIdentity{HostID: env.hostID, MuxKind: persistACP, SessionID: sid1})
	if obs.ID != wantID {
		t.Fatalf("obs.ID = %q, want %q", obs.ID, wantID)
	}
	info := obs.Info()
	if info.Persistence != persistACP || info.MuxSession != persistACP || info.InboxServerKey != "acp:"+sid1 || info.SourceLabel != "acp:"+sid1[:8] {
		t.Fatalf("unexpected Info: %+v", info)
	}
	var sum herdrSummary
	if err := json.Unmarshal(info.Meta, &sum); err != nil {
		t.Fatalf("unmarshal Meta: %v", err)
	}
	if sum.Session != persistACP || len(sum.Workspaces) != 1 || len(sum.Workspaces[0].Agents) != 1 {
		t.Fatalf("unexpected HerdrSummary: %+v", sum)
	}
	ag := sum.Workspaces[0].Agents[0]
	if ag.Agent != "agy" || ag.AgyTransport != persistACP || ag.Session != sid1 || ag.Model != "gemini-3-pro" || ag.InstanceID != "inst-1" || ag.Status != "working" {
		t.Fatalf("unexpected synthesized agent entry: %+v", ag)
	}

	// 2. Race-free merge: an in-flight AgyACPList that started BEFORE sid2 was
	// upserted must NOT delete sid2 when it completes.
	listMu.Lock()
	listSessions = []proto.AgyACPSessionSnap{snap1}
	listStarted = make(chan struct{})
	listGate = make(chan struct{})
	listMu.Unlock()

	reconcileDone := make(chan struct{})
	go func() {
		defer close(reconcileDone)
		env.srv.observer.ReconcileACPHost(context.Background(), env.userID, env.hostID, "box", nil)
	}()
	<-listStarted

	// While AgyACPList is in flight, register sid2 directly.
	snap2 := proto.AgyACPSessionSnap{
		SID:              sid2,
		WorkerInstanceID: "inst-2",
		CWD:              "/work/demo2",
		Phase:            proto.AgyACPPhaseIdle,
		UpdatedAtMs:      time.Now().UnixMilli(),
	}
	obs2 := env.srv.observer.UpsertACPSession(env.userID, env.hostID, "box", snap2, nil)
	if obs2 == nil {
		t.Fatal("expected obs2")
	}

	// Unblock the stale AgyACPList (which only contains sid1).
	close(listGate)
	<-reconcileDone

	if _, err := env.srv.observer.GetSession(env.userID, obs2.ID); err != nil {
		t.Fatalf("stale ReconcileACPHost deleted newly upserted sid2: %v", err)
	}

	// A fresh ReconcileACPHost started AFTER sid2 was upserted that omits sid2
	// MUST remove sid2 while keeping sid1.
	listMu.Lock()
	listStarted = nil
	listGate = nil
	listMu.Unlock()
	env.srv.observer.ReconcileACPHost(context.Background(), env.userID, env.hostID, "box", nil)
	if _, err := env.srv.observer.GetSession(env.userID, obs2.ID); err == nil {
		t.Fatal("expected fresh ReconcileACPHost to prune missing sid2")
	}
	if _, err := env.srv.observer.GetSession(env.userID, obs.ID); err != nil {
		t.Fatalf("expected sid1 to remain active: %v", err)
	}

	// 3. DELETE /api/sessions/{obsID} closes the ACP worker and removes it.
	u, err := env.srv.store.UserByID(context.Background(), env.userID)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("DELETE", "/api/sessions/"+obs.ID, nil)
	req.SetPathValue("id", obs.ID)
	req = req.WithContext(context.WithValue(req.Context(), userKey, u))
	rec := httptest.NewRecorder()
	env.srv.apiCloseSession(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("apiCloseSession status=%d body=%s", rec.Code, rec.Body.String())
	}
	listMu.Lock()
	gotClosed := append([]string(nil), closedSIDs...)
	listMu.Unlock()
	if len(gotClosed) != 1 || gotClosed[0] != sid1 {
		t.Fatalf("closedSIDs = %v, want [%s]", gotClosed, sid1)
	}
	if _, err := env.srv.observer.GetSession(env.userID, obs.ID); err == nil {
		t.Fatal("expected obs session to be removed after apiCloseSession")
	}
}

func TestAgyACPTerminalEndpointsFailClosed(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := h.userID(admin)
	const sid = "33333333-4444-4555-8666-777777777703"

	kr := admin.do("POST", "/api/credentials", map[string]any{"name": "k-acp", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	credID := int64(kr.json()["id"].(float64))
	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "acp-box", "address": "127.0.0.1", "port": 2222, "username": "alice",
		"auth": "key", "credential_id": credID,
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hostID := int64(hr.json()["id"].(float64))

	obs := h.srv.observer.UpsertACPSession(uid, hostID, "acp-box", proto.AgyACPSessionSnap{
		SID:              sid,
		WorkerInstanceID: "inst-fc",
		CWD:              "/work",
		Phase:            proto.AgyACPPhaseIdle,
		UpdatedAtMs:      time.Now().UnixMilli(),
	}, nil)
	if obs == nil {
		t.Fatal("expected observed ACP session")
	}

	cases := []struct {
		method string
		path   string
		body   any
	}{
		{"GET", "/api/sessions/" + obs.ID + "/ws", nil},
		{"GET", "/api/sessions/" + obs.ID + "/pane-ws?pane=acp", nil},
		{"POST", "/api/sessions/" + obs.ID + "/attach", map[string]any{"cols": 80, "rows": 24}},
		{"GET", "/api/sessions/" + obs.ID + "/scrollback", nil},
		{"POST", "/api/sessions/" + obs.ID + "/conversation/screen", map[string]any{"pane": "acp"}},
		{"POST", "/api/sessions/" + obs.ID + "/conversation/panel", map[string]any{"pane": "acp", "key": "Enter"}},
		{"POST", "/api/sessions/" + obs.ID + "/conversation/panel-screen", map[string]any{"pane": "acp"}},
		{"POST", "/api/sessions/" + obs.ID + "/herdr", map[string]any{"action": "focus_pane", "target": "w1:p1"}},
		{"GET", "/api/sessions/" + obs.ID + "/tmux-prefix", nil},
		{"POST", "/api/sessions/" + obs.ID + "/tmux/focus-pane", map[string]any{"pane": "%1"}},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			r := admin.do(tc.method, tc.path, tc.body)
			if r.Status != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body=%s", r.Status, string(r.Body))
			}
			if got := r.code(); got != "acp_no_terminal" {
				t.Fatalf("error = %v, want acp_no_terminal; body=%s", got, string(r.Body))
			}
		})
	}
}

func TestAgyACPLaunchReadinessAndHostNewAgent(t *testing.T) {
	const sid = "44444444-5555-4666-8777-888888888804"

	var spawnMode atomic.Int32 // 0 = ok, 1 = auth_required
	var lastSpawnCmd atomic.Value

	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		switch req.Method {
		case proto.MethodAgyACPGet:
			snap := proto.AgyACPSessionSnap{
				SID:              sid,
				WorkerInstanceID: "inst-new-1",
				CWD:              "/work/proj",
				CurrentModelID:   "gemini-3-pro",
				CurrentModeID:    "accept-edits",
				ThoughtLevel:     "high",
				Sandbox:          proto.AgyACPSandboxEnabled,
				Phase:            proto.AgyACPPhaseIdle,
				UpdatedAtMs:      time.Now().UnixMilli(),
			}
			resBytes, _ := json.Marshal(snap)
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		default:
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: json.RawMessage(`{}`)})
		}
	})

	// Override SSH exec on env.sshSrv to emulate `corrald agy-acp-worker --detach`.
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			if strings.Contains(cmd, "agy-acp-worker") {
				lastSpawnCmd.Store(cmd)
				if spawnMode.Load() == 1 {
					_, _ = ch.Write([]byte("error=auth_required\ndetail=please sign in\n"))
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{1}))
					return
				}
				_, _ = ch.Write([]byte("resolved_dir=/work/proj\nresult=ok\nsid=" + sid + "\ninstance=inst-new-1\nsock=/tmp/acp-1.sock\n"))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
				return
			}
			_, _ = ch.Write([]byte("/home/alice\n"))
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	env.srv.cfg = &config.Config{}
	env.srv.cfg = &config.Config{}
	env.srv.observer = newHostObserverManager(env.srv)
	t.Cleanup(func() { env.srv.observer.Close() })
	env.srv.events = newEventHub(env.srv)
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)

	// Mark host capabilities with agy 1.6.0 installed.
	if err := env.srv.store.SaveHostCapabilities(context.Background(), env.userID, env.hostID, &store.HostCapabilities{
		Agents:        map[string]string{"agy": "/usr/local/bin/agy"},
		AgentVersions: map[string]string{"agy": "1.6.0"},
	}); err != nil {
		t.Fatal(err)
	}
	hostRec, err := env.srv.store.Host(context.Background(), env.userID, env.hostID)
	if err != nil {
		t.Fatal(err)
	}
	env.sess.HostConfig = hostConfig(hostRec)

	// Verify readiness helper: ready when agy >= 1.6.0 + corrald running with consent.
	avail, reason := env.srv.agyACPReadinessForHostID(context.Background(), env.userID, env.hostID)
	if !avail || reason != "" {
		t.Fatalf("agyACPReadinessForHostID = (%v, %q), want (true, \"\")", avail, reason)
	}
	// Verify older agy reports agy_acp_unsupported.
	oldHost := &store.Host{
		ID: env.hostID,
		Capabilities: &store.HostCapabilities{
			Agents:        map[string]string{"agy": "/usr/local/bin/agy"},
			AgentVersions: map[string]string{"agy": "1.5.9"},
		},
	}
	if av2, r2 := env.srv.agyACPReadinessForHost(env.userID, oldHost); av2 || r2 != "agy_acp_unsupported" {
		t.Fatalf("old agy readiness = (%v, %q), want (false, agy_acp_unsupported)", av2, r2)
	}

	u, err := env.srv.store.UserByID(context.Background(), env.userID)
	if err != nil {
		t.Fatal(err)
	}

	// Test POST /api/hosts/{id}/agents -> 200 OK.
	// Attach env.sshClient on env.sess (already in env.srv.terms) so acquireSSHClientForHost reuses it!
	body := `{"dir":"/work/proj","kind":"agy","agy_transport":"acp","model":"gemini-3-pro","mode":"acceptEdits","effort":"high","sandbox":true,"label":"My ACP"}`
	req := httptest.NewRequest("POST", "/api/hosts/1/agents", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "1")
	req = req.WithContext(context.WithValue(req.Context(), userKey, u))
	rec := httptest.NewRecorder()
	env.srv.apiHostNewAgent(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("apiHostNewAgent status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["acp_sid"] != sid || resp["pane"] != "acp" || resp["transport"] != "acp" {
		t.Fatalf("unexpected apiHostNewAgent response: %+v", resp)
	}
	cmdStr, _ := lastSpawnCmd.Load().(string)
	if !strings.Contains(cmdStr, "--sandbox") || !strings.Contains(cmdStr, "accept-edits") || !strings.Contains(cmdStr, "--detach") {
		t.Fatalf("spawn command missing expected flags: %s", cmdStr)
	}

	// Verify observed session is registered immediately.
	obsID, _ := resp["session_id"].(string)
	if _, err := env.srv.observer.GetSession(env.userID, obsID); err != nil {
		t.Fatalf("expected obs session %q registered immediately: %v", obsID, err)
	}

	// Test POST /api/sessions/{id}/agents with agy_transport="acp" when auth_required -> 409 agy_auth_required.
	spawnMode.Store(1)
	sessBody := `{"dir":"/work/proj","kind":"agy","agy_transport":"acp","key":"12345678-abcd"}`
	req2 := httptest.NewRequest("POST", "/api/sessions/"+env.sess.ID+"/agents", strings.NewReader(sessBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.SetPathValue("id", env.sess.ID)
	req2 = req2.WithContext(context.WithValue(req2.Context(), userKey, u))
	rec2 := httptest.NewRecorder()
	env.srv.apiNewAgent(rec2, req2)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("auth_required status=%d, want 409; body=%s", rec2.Code, rec2.Body.String())
	}
	var errResp map[string]any
	_ = json.Unmarshal(rec2.Body.Bytes(), &errResp)
	if errResp["error"] != "agy_auth_required" {
		t.Fatalf("error=%v, want agy_auth_required; body=%s", errResp["error"], rec2.Body.String())
	}
}

func TestAgyACPConversationActionsAndPermissions(t *testing.T) {
	const sid = "55555555-6666-4777-8888-999999999905"

	var (
		mu             sync.Mutex
		promptCalls    []proto.AgyACPPromptParams
		cancelCalls    []proto.AgyACPCancelParams
		modeCalls      []proto.AgyACPSetModeParams
		modelCalls     []proto.AgyACPSetModelParams
		effortCalls    []proto.AgyACPSetEffortParams
		retryAuthCalls []proto.AgyACPRetryAuthParams
		decideCalls    []proto.PermissionDecideParams
		curSnap        = proto.AgyACPSessionSnap{
			SID:              sid,
			WorkerInstanceID: "inst-conv-1",
			CWD:              "/work/demo",
			Title:            "ACP Live Chat",
			CurrentModelID:   "gemini-3-pro",
			CurrentModeID:    "accept-edits",
			ThoughtLevel:     "High",
			Sandbox:          proto.AgyACPSandboxEnabled,
			Phase:            proto.AgyACPPhaseStreaming,
			AuthRequired:     false,
			AvailableModels: []proto.AgyACPModelOption{
				{ModelID: "gemini-3-pro", Name: "Gemini 3 Pro"},
				{ModelID: "gemini-3-flash", Name: "Gemini 3 Flash"},
			},
			ThoughtLevels: []proto.AgyACPThoughtLevelOption{
				{Value: "Low", Name: "Low"},
				{Value: "High", Name: "High"},
				{Value: "Extra", Name: "Extra"},
			},
			Live: &proto.AgyACPLiveTurn{
				TurnID:  "turn-1",
				Phase:   proto.AgyACPPhaseStreaming,
				Text:    "Working on it...",
				Thought: "Checking files",
			},
			UpdatedAtMs: time.Now().UnixMilli(),
		}
	)

	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.Method {
		case proto.MethodAgyACPGet:
			resBytes, _ := json.Marshal(curSnap)
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodAgyACPPrompt:
			var p proto.AgyACPPromptParams
			_ = json.Unmarshal(req.Params, &p)
			promptCalls = append(promptCalls, p)
			resBytes, _ := json.Marshal(proto.AgyACPPromptResult{OK: true, TurnID: "turn-2"})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodAgyACPCancel:
			var p proto.AgyACPCancelParams
			_ = json.Unmarshal(req.Params, &p)
			cancelCalls = append(cancelCalls, p)
			resBytes, _ := json.Marshal(proto.AgyACPCancelResult{OK: true})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodAgyACPSetMode:
			var p proto.AgyACPSetModeParams
			_ = json.Unmarshal(req.Params, &p)
			modeCalls = append(modeCalls, p)
			curSnap.CurrentModeID = p.ModeID
			resBytes, _ := json.Marshal(proto.AgyACPSetModeResult{OK: true, CurrentModeID: p.ModeID})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodAgyACPSetModel:
			var p proto.AgyACPSetModelParams
			_ = json.Unmarshal(req.Params, &p)
			modelCalls = append(modelCalls, p)
			curSnap.CurrentModelID = p.ModelID
			resBytes, _ := json.Marshal(proto.AgyACPSetModelResult{OK: true, CurrentModelID: p.ModelID})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodAgyACPSetEffort:
			var p proto.AgyACPSetEffortParams
			_ = json.Unmarshal(req.Params, &p)
			effortCalls = append(effortCalls, p)
			curSnap.ThoughtLevel = p.Effort
			resBytes, _ := json.Marshal(proto.AgyACPSetEffortResult{OK: true, ThoughtLevel: p.Effort})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodAgyACPRetryAuth:
			var p proto.AgyACPRetryAuthParams
			_ = json.Unmarshal(req.Params, &p)
			retryAuthCalls = append(retryAuthCalls, p)
			resBytes, _ := json.Marshal(proto.AgyACPRetryAuthResult{OK: true, AuthRequired: false})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodPermissionDecide:
			var p proto.PermissionDecideParams
			_ = json.Unmarshal(req.Params, &p)
			decideCalls = append(decideCalls, p)
			resBytes, _ := json.Marshal(proto.PermissionDecideResult{OK: true, ID: p.ID, ResolvedBy: proto.PermissionReasonCorral})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		default:
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: json.RawMessage(`{}`)})
		}
	})

	env.srv.cfg = &config.Config{}
	env.srv.cfg = &config.Config{}
	env.srv.observer = newHostObserverManager(env.srv)
	t.Cleanup(func() { env.srv.observer.Close() })
	env.srv.events = newEventHub(env.srv)
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x71)}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)

	obs := env.srv.observer.UpsertACPSession(env.userID, env.hostID, "box", curSnap, nil)
	if obs == nil {
		t.Fatal("expected observed ACP session")
	}

	// Register both a permission request and an elicitation form request.
	refs := []gw.HostUserRef{{UserID: env.userID, HostID: env.hostID}}
	env.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "agy_acp:perm:1",
		AgentKind:   proto.PermissionAgentAgyACP,
		Kind:        proto.PermissionKindPermission,
		SessionID:   sid,
		ToolName:    "run_command",
		ToolInput:   json.RawMessage(`{"title":"Run tests","options":[{"optionId":"allow_once","name":"Allow once","kind":"allow_once"}]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})
	env.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "agy_acp:elicit:2",
		AgentKind:   proto.PermissionAgentAgyACP,
		Kind:        proto.PermissionKindForm,
		SessionID:   sid,
		ToolName:    "elicitation",
		ToolInput:   json.RawMessage(`{"message":"Choose environment","requestedSchema":{"type":"object","properties":{"env":{"type":"string"}}}}`),
		CreatedAtMs: time.Now().UnixMilli() + 10,
	})

	u, err := env.srv.store.UserByID(context.Background(), env.userID)
	if err != nil {
		t.Fatal(err)
	}
	doReq := func(method, target, body string, fn http.HandlerFunc) *httptest.ResponseRecorder {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, target, rdr)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.SetPathValue("id", obs.ID)
		req = req.WithContext(context.WithValue(req.Context(), userKey, u))
		rec := httptest.NewRecorder()
		fn(rec, req)
		return rec
	}

	// 1. GET /conversation verifies AcpLive separation, mapped mode, sandbox, and permissions.
	rec := doReq("GET", "/api/sessions/"+obs.ID+"/conversation?pane=acp", "", env.srv.apiConversation)
	if rec.Code != http.StatusOK {
		t.Fatalf("apiConversation status=%d body=%s", rec.Code, rec.Body.String())
	}
	var ans convoAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil {
		t.Fatal(err)
	}
	if !ans.Available || ans.Bind == nil || ans.Bind.Transport != persistACP || ans.Bind.WorkerInstanceID != "inst-conv-1" {
		t.Fatalf("unexpected bind: %+v", ans.Bind)
	}
	if ans.AcpLive == nil || ans.AcpLive.Text != "Working on it..." || len(ans.Entries) != 0 {
		t.Fatalf("expected AcpLive separate from Entries: live=%+v entries=%d", ans.AcpLive, len(ans.Entries))
	}
	if ans.Meta == nil || ans.Meta.Mode != "acceptEdits" || ans.Meta.Model != "gemini-3-pro" {
		t.Fatalf("unexpected meta: %+v", ans.Meta)
	}
	if ans.AcpSandbox != proto.AgyACPSandboxEnabled || len(ans.PermissionRequests) != 2 {
		t.Fatalf("unexpected sandbox/perms: sandbox=%q perms=%d", ans.AcpSandbox, len(ans.PermissionRequests))
	}

	// 2. Send, Interrupt, Mode, Models, Model, Effort, RetryAuth.
	if r := doReq("POST", "/send", `{"pane":"acp","text":"Hello ACP"}`, env.srv.apiConversationSend); r.Code != http.StatusOK {
		t.Fatalf("send failed: %d %s", r.Code, r.Body.String())
	}
	if r := doReq("POST", "/interrupt", `{"pane":"acp"}`, env.srv.apiConversationInterrupt); r.Code != http.StatusOK {
		t.Fatalf("interrupt failed: %d %s", r.Code, r.Body.String())
	}
	if r := doReq("POST", "/mode", `{"pane":"acp","mode":"acceptEdits"}`, env.srv.apiConversationMode); r.Code != http.StatusOK {
		t.Fatalf("mode failed: %d %s", r.Code, r.Body.String())
	}
	if r := doReq("POST", "/models", `{"pane":"acp"}`, env.srv.apiConversationModels); r.Code != http.StatusOK {
		t.Fatalf("models failed: %d %s", r.Code, r.Body.String())
	} else if !strings.Contains(r.Body.String(), "gemini-3-flash") || !strings.Contains(r.Body.String(), "xhigh") {
		t.Fatalf("models output unexpected: %s", r.Body.String())
	}
	if r := doReq("POST", "/model", `{"pane":"acp","model":"gemini-3-flash","effort":"xhigh"}`, env.srv.apiConversationModel); r.Code != http.StatusOK {
		t.Fatalf("model failed: %d %s", r.Code, r.Body.String())
	}
	if r := doReq("POST", "/effort", `{"pane":"acp","effort":"low"}`, env.srv.apiConversationEffort); r.Code != http.StatusOK {
		t.Fatalf("effort failed: %d %s", r.Code, r.Body.String())
	}
	if r := doReq("POST", "/acp-retry-auth", `{}`, env.srv.apiConversationACPRetryAuth); r.Code != http.StatusOK {
		t.Fatalf("retry-auth failed: %d %s", r.Code, r.Body.String())
	}

	mu.Lock()
	if len(promptCalls) != 1 || promptCalls[0].SID != sid || promptCalls[0].OperationID == "" || len(promptCalls[0].PromptBlocks) != 1 || promptCalls[0].PromptBlocks[0].Text != "Hello ACP" {
		t.Fatalf("unexpected promptCalls: %+v", promptCalls)
	}
	if len(cancelCalls) != 1 || len(modeCalls) != 1 || modeCalls[0].ModeID != "accept-edits" {
		t.Fatalf("unexpected cancel/mode calls: cancel=%+v mode=%+v", cancelCalls, modeCalls)
	}
	if len(modelCalls) != 1 || modelCalls[0].ModelID != "gemini-3-flash" || len(effortCalls) != 2 || len(retryAuthCalls) != 1 {
		t.Fatalf("unexpected model/effort/retry calls: model=%+v effort=%+v retry=%+v", modelCalls, effortCalls, retryAuthCalls)
	}
	mu.Unlock()

	// 3. Permission release MUST fail with 409 not_supported_in_acp.
	relRec := doReq("POST", "/permission/release", `{"pane":"acp","request_id":"agy_acp:perm:1"}`, env.srv.apiConversationPermissionRelease)
	if relRec.Code != http.StatusConflict || !strings.Contains(relRec.Body.String(), "not_supported_in_acp") {
		t.Fatalf("permission release = %d %s, want 409 not_supported_in_acp", relRec.Code, relRec.Body.String())
	}

	// 4. Non-ACP session MUST NOT be allowed to decide an ACP permission request.
	wrongReq := httptest.NewRequest("POST", "/permission", strings.NewReader(`{"pane":"w1:p1","request_id":"agy_acp:perm:1","behavior":"select_option","option_id":"allow_once"}`))
	wrongReq.Header.Set("Content-Type", "application/json")
	wrongReq.SetPathValue("id", env.sess.ID)
	wrongReq = wrongReq.WithContext(context.WithValue(wrongReq.Context(), userKey, u))
	wrongRec := httptest.NewRecorder()
	env.srv.apiConversationPermission(wrongRec, wrongReq)
	if wrongRec.Code != http.StatusForbidden && wrongRec.Code != http.StatusConflict && wrongRec.Code != http.StatusNotFound {
		t.Fatalf("wrong session permission status=%d, want 403/409/404; body=%s", wrongRec.Code, wrongRec.Body.String())
	}

	// 5. Decide permission (select_option) and elicitation (answer with answers_map), plus decline & cancel.
	if r := doReq("POST", "/permission", `{"pane":"acp","request_id":"agy_acp:perm:1","behavior":"select_option","option_id":"allow_once"}`, env.srv.apiConversationPermission); r.Code != http.StatusOK {
		t.Fatalf("select_option failed: %d %s", r.Code, r.Body.String())
	}
	if r := doReq("POST", "/permission", `{"pane":"acp","request_id":"agy_acp:elicit:2","behavior":"answer","answers_map":{"env":"prod"}}`, env.srv.apiConversationPermission); r.Code != http.StatusOK {
		t.Fatalf("elicitation answer failed: %d %s", r.Code, r.Body.String())
	}

	// Add two more requests for decline and cancel.
	env.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID: "agy_acp:elicit:3", AgentKind: proto.PermissionAgentAgyACP, Kind: proto.PermissionKindForm,
		SessionID: sid, ToolName: "elicitation", ToolInput: json.RawMessage(`{"message":"Decline me"}`), CreatedAtMs: time.Now().UnixMilli(),
	})
	env.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID: "agy_acp:perm:4", AgentKind: proto.PermissionAgentAgyACP, Kind: proto.PermissionKindPermission,
		SessionID: sid, ToolName: "run_command", ToolInput: json.RawMessage(`{"title":"Cancel me"}`), CreatedAtMs: time.Now().UnixMilli(),
	})
	if r := doReq("POST", "/permission", `{"pane":"acp","request_id":"agy_acp:elicit:3","behavior":"decline"}`, env.srv.apiConversationPermission); r.Code != http.StatusOK {
		t.Fatalf("decline failed: %d %s", r.Code, r.Body.String())
	}
	if r := doReq("POST", "/permission", `{"pane":"acp","request_id":"agy_acp:perm:4","behavior":"cancel"}`, env.srv.apiConversationPermission); r.Code != http.StatusOK {
		t.Fatalf("cancel failed: %d %s", r.Code, r.Body.String())
	}

	mu.Lock()
	if len(decideCalls) != 4 {
		t.Fatalf("expected 4 decide calls, got %d: %+v", len(decideCalls), decideCalls)
	}
	if decideCalls[0].Behavior != proto.PermissionBehaviorSelectOption || decideCalls[0].OptionID != "allow_once" {
		t.Fatalf("decide[0] = %+v", decideCalls[0])
	}
	if decideCalls[1].Behavior != proto.PermissionBehaviorAnswer || !strings.Contains(string(decideCalls[1].Answer), `"prod"`) {
		t.Fatalf("decide[1] = %+v", decideCalls[1])
	}
	if decideCalls[2].Behavior != proto.PermissionBehaviorDecline {
		t.Fatalf("decide[2] = %+v", decideCalls[2])
	}
	if decideCalls[3].Behavior != proto.PermissionBehaviorCancel {
		t.Fatalf("decide[3] = %+v", decideCalls[3])
	}
	mu.Unlock()
}

func TestAgyACPConvertModeBidirectional(t *testing.T) {
	const sid = "66666666-7777-4888-8999-aaaaaaaaaa06"

	// Verify agentArgs preserves --model/--effort/--mode/--sandbox when allowResumeConfig=true.
	gotArgs := agentArgs("agy", agentStart{
		resume:            sid,
		model:             "gemini-3-pro",
		effort:            "high",
		mode:              "accept-edits",
		sandbox:           true,
		allowResumeConfig: true,
	})
	joined := strings.Join(gotArgs, " ")
	for _, want := range []string{"--conversation " + sid, "--model gemini-3-pro", "--effort high", "--mode accept-edits", "--sandbox"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("agentArgs with allowResumeConfig=true = %q, missing %q", joined, want)
		}
	}

	h := newHarness(t)
	admin := h.admin()
	uid := h.userID(admin)
	srv := h.sshServer(t.TempDir())

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "conv-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hostID := int64(hr.json()["id"].(float64))

	// Open a real term session and mark it as herdr persistence for Terminal->ACP tests.
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, sr, http.StatusCreated, "open session")
	termSessID := sr.json()["id"].(string)
	termSess, err := h.srv.terms.Get(uid, termSessID)
	if err != nil {
		t.Fatal(err)
	}
	termSess.Persistence = store.PersistHerdr

	// 1. Zero-UUID expected_sid -> 409 session_not_committed.
	rZero := admin.do("POST", "/api/sessions/"+termSessID+"/agents/convert-mode", map[string]any{
		"pane":         "w1:p1",
		"target_mode":  "acp",
		"expected_sid": zeroUUIDString,
	})
	if rZero.Status != http.StatusConflict || rZero.code() != "session_not_committed" {
		t.Fatalf("zero uuid = %d %s, want 409 session_not_committed", rZero.Status, string(rZero.Body))
	}

	// 2. Terminal -> ACP: busy check -> invalid token rejected -> valid token succeeds.
	var (
		busyFlag       = true
		spawnShouldErr error
		rollbackCalls  int
		spawnedSandbox bool
	)
	obsACPID := term.ObservedSessionID(term.ObservedIdentity{HostID: hostID, MuxKind: persistACP, SessionID: sid})

	h.srv.convertOps = &convertAgyTestOps{
		inspectTerminal: func(_ context.Context, _ *term.Session, _ string) (*convertTerminalAgyInfo, error) {
			return &convertTerminalAgyInfo{
				PID:          4242,
				Start:        99999,
				SID:          sid,
				CWD:          "/work/conv",
				Model:        "gemini-3-pro",
				Mode:         "accept-edits",
				Effort:       "high",
				Sandbox:      true,
				SandboxKnown: false, // unknown must default to --sandbox for safety
				Busy:         convertBusyState{TurnActive: busyFlag},
			}, nil
		},
		stopTerminal: func(_ context.Context, _ *term.Session, _ string, _ *convertTerminalAgyInfo) error {
			return nil
		},
		rollbackStart: func(_ context.Context, _ *term.Session, _ string, _ string, _ *convertTerminalAgyInfo) error {
			rollbackCalls++
			return nil
		},
		spawnACP: func(_ context.Context, ownerID, hid int64, dir, resumeSID, label, model, effort, mode string, sandbox bool) (*spawnACPResult, error) {
			spawnedSandbox = sandbox
			if spawnShouldErr != nil {
				return nil, spawnShouldErr
			}
			obs := h.srv.observer.UpsertACPSession(ownerID, hid, "conv-box", proto.AgyACPSessionSnap{
				SID:              resumeSID,
				WorkerInstanceID: "inst-converted",
				CWD:              dir,
				CurrentModelID:   model,
				CurrentModeID:    mode,
				ThoughtLevel:     effort,
				Sandbox:          proto.AgyACPSandboxEnabled,
				Phase:            proto.AgyACPPhaseIdle,
				UpdatedAtMs:      time.Now().UnixMilli(),
			}, nil)
			return &spawnACPResult{ObsSess: obs, SID: resumeSID, InstanceID: "inst-converted", ResolvedDir: dir}, nil
		},
	}

	// Busy without token -> 409 agent_busy_confirm with confirm_busy_token.
	rBusy := admin.do("POST", "/api/sessions/"+termSessID+"/agents/convert-mode", map[string]any{
		"pane":              "w1:p1",
		"target_mode":       "acp",
		"expected_sid":      sid,
		"expected_instance": "4242:99999",
	})
	if rBusy.Status != http.StatusConflict || rBusy.code() != "agent_busy_confirm" {
		t.Fatalf("busy without token = %d %s, want 409 agent_busy_confirm", rBusy.Status, string(rBusy.Body))
	}
	extra, _ := rBusy.json()["extra"].(map[string]any)
	tok, _ := extra["confirm_busy_token"].(string)
	if tok == "" {
		t.Fatalf("expected confirm_busy_token in extra: %s", string(rBusy.Body))
	}

	// Tampered/stale token -> still 409 agent_busy_confirm.
	rBadTok := admin.do("POST", "/api/sessions/"+termSessID+"/agents/convert-mode", map[string]any{
		"pane":               "w1:p1",
		"target_mode":        "acp",
		"expected_sid":       sid,
		"expected_instance":  "4242:99999",
		"confirm_busy_token": tok + "deadbeef",
	})
	if rBadTok.Status != http.StatusConflict || rBadTok.code() != "agent_busy_confirm" {
		t.Fatalf("tampered token = %d %s, want 409 agent_busy_confirm", rBadTok.Status, string(rBadTok.Body))
	}

	// Failure during spawnACP triggers rollbackStart!
	spawnShouldErr = errAgyACPAuthRequired
	rFail := admin.do("POST", "/api/sessions/"+termSessID+"/agents/convert-mode", map[string]any{
		"pane":               "w1:p1",
		"target_mode":        "acp",
		"expected_sid":       sid,
		"expected_instance":  "4242:99999",
		"confirm_busy_token": tok,
	})
	if rFail.Status != http.StatusConflict || rFail.code() != "agy_auth_required" {
		t.Fatalf("spawn failure = %d %s, want 409 agy_auth_required", rFail.Status, string(rFail.Body))
	}
	if rollbackCalls != 1 {
		t.Fatalf("expected rollbackStart called once on spawn failure, got %d", rollbackCalls)
	}

	// Happy path with valid token -> 200 OK & sandbox defaulted to true!
	spawnShouldErr = nil
	rOK := admin.do("POST", "/api/sessions/"+termSessID+"/agents/convert-mode", map[string]any{
		"pane":               "w1:p1",
		"target_mode":        "acp",
		"expected_sid":       sid,
		"expected_instance":  "4242:99999",
		"confirm_busy_token": tok,
	})
	if rOK.Status != http.StatusOK {
		t.Fatalf("Terminal->ACP failed: %d %s", rOK.Status, string(rOK.Body))
	}
	if !spawnedSandbox {
		t.Fatal("expected unknown terminal sandbox to default to true when converting to ACP")
	}
	if rOK.json()["session_id"] != obsACPID || rOK.json()["transport"] != "acp" || rOK.json()["pane"] != "acp" {
		t.Fatalf("unexpected Terminal->ACP response: %s", string(rOK.Body))
	}

	// 3. ACP -> Terminal: fails fast with 409 mux_unavailable BEFORE closing ACP when no mux exists.
	var closeACPCalls int
	var launchedTermPane string
	h.srv.convertOps.closeACP = func(_ context.Context, _, _ int64, _, _ string) error {
		closeACPCalls++
		return nil
	}
	h.srv.convertOps.verifyUnlocked = func(_ context.Context, _, _ int64, _ string) error {
		return nil
	}
	h.srv.convertOps.launchTerminal = func(_ context.Context, _ *term.Session, _ string, _ proto.AgyACPSessionSnap) (string, error) {
		launchedTermPane = "w2:p9"
		return launchedTermPane, nil
	}

	// Temporarily remove termSess from s.terms and clear host mux caps so no mux is available.
	termSess.Persistence = store.PersistNone
	rNoMux := admin.do("POST", "/api/sessions/"+obsACPID+"/agents/convert-mode", map[string]any{
		"target_mode":       "terminal",
		"expected_sid":      sid,
		"expected_instance": "inst-converted",
	})
	if rNoMux.Status != http.StatusConflict || rNoMux.code() != "mux_unavailable" {
		t.Fatalf("ACP->Terminal without mux = %d %s, want 409 mux_unavailable", rNoMux.Status, string(rNoMux.Body))
	}
	if closeACPCalls != 0 {
		t.Fatalf("ACP worker must NOT be closed before mux availability check; closeACPCalls=%d", closeACPCalls)
	}

	// Restore herdr persistence on termSess -> ACP -> Terminal succeeds cleanly!
	termSess.Persistence = store.PersistHerdr
	rBack := admin.do("POST", "/api/sessions/"+obsACPID+"/agents/convert-mode", map[string]any{
		"target_mode":       "terminal",
		"expected_sid":      sid,
		"expected_instance": "inst-converted",
		"target_session_id": termSessID,
	})
	if rBack.Status != http.StatusOK {
		t.Fatalf("ACP->Terminal failed: %d %s", rBack.Status, string(rBack.Body))
	}
	if closeACPCalls != 1 || launchedTermPane != "w2:p9" {
		t.Fatalf("expected closeACPCalls=1, pane=w2:p9; got close=%d pane=%q", closeACPCalls, launchedTermPane)
	}
	if rBack.json()["session_id"] != termSessID || rBack.json()["pane"] != "w2:p9" || rBack.json()["transport"] != "terminal" {
		t.Fatalf("unexpected ACP->Terminal response: %s", string(rBack.Body))
	}
	if _, err := h.srv.observer.GetSession(uid, obsACPID); err == nil {
		t.Fatal("expected ACP observed session to be removed after converting to terminal")
	}

	// Confirm errors package used if needed.
	_ = errors.New
	_ = bytes.NewReader
}
