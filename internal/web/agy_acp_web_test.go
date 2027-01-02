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
	termSess.SetPersistence(store.PersistHerdr)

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
	termSess.SetPersistence(store.PersistNone)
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
	termSess.SetPersistence(store.PersistHerdr)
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

func TestAgyACPRound1P1FixesCoverage(t *testing.T) {
	const sid = "88888888-9999-4aaa-8bbb-cccccccc0008"

	// --- P1-8 & P1-9: POST /api/hosts/{id}/agents accepts fork:false, intent_id, key & deduplicates retries ---
	t.Run("P1-8_P1-9_HostNewAgentSchemaAndIdempotency", func(t *testing.T) {
		var spawnCount atomic.Int32
		env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
			if req.Method == proto.MethodAgyACPGet {
				resBytes, _ := json.Marshal(proto.AgyACPSessionSnap{
					SID: sid, WorkerInstanceID: "inst-idem-1", CWD: "/work/idem", Phase: proto.AgyACPPhaseIdle, UpdatedAtMs: time.Now().UnixMilli(),
				})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
				return
			}
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: json.RawMessage(`{}`)})
		})
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "agy-acp-worker") {
					spawnCount.Add(1)
					_, _ = ch.Write([]byte("resolved_dir=/work/idem\nresult=ok\nsid=" + sid + "\ninstance=inst-idem-1\nsock=/tmp/acp-idem.sock\n"))
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
					return
				}
				_, _ = ch.Write([]byte("/home/alice\n"))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		env.srv.cfg = &config.Config{}
		env.srv.files = newSFTPPool()
		env.srv.observer = newHostObserverManager(env.srv)
		t.Cleanup(func() { env.srv.observer.Close() })
		env.srv.events = newEventHub(env.srv)
		hostRec, _ := env.srv.store.Host(context.Background(), env.userID, env.hostID)
		env.sess.HostConfig = hostConfig(hostRec)
		u, _ := env.srv.store.UserByID(context.Background(), env.userID)

		// Include all frontend fields (fork:false, intent_id, confirm_duplicate, in_session, key).
		payload := `{"dir":"/work/idem","kind":"agy","agy_transport":"acp","fork":false,"confirm_duplicate":false,"in_session":false,"key":"key-idem-123456","intent_id":"intent-acp-12345678"}`
		call := func(body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest("POST", "/api/hosts/1/agents", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.SetPathValue("id", "1")
			req = req.WithContext(context.WithValue(req.Context(), userKey, u))
			rec := httptest.NewRecorder()
			env.srv.apiHostNewAgent(rec, req)
			return rec
		}

		r1 := call(payload)
		if r1.Code != http.StatusOK {
			t.Fatalf("first host launch status=%d body=%s", r1.Code, r1.Body.String())
		}
		// Exact retry with same key replays first 200 OK without spawning a second worker!
		r2 := call(payload)
		if r2.Code != http.StatusOK || r2.Body.String() != r1.Body.String() {
			t.Fatalf("duplicate key replay mismatch: status=%d body=%s vs %s", r2.Code, r2.Body.String(), r1.Body.String())
		}
		if spawnCount.Load() != 1 {
			t.Fatalf("expected spawnCount=1 after duplicate key retry, got %d", spawnCount.Load())
		}
		// Different key with same already-succeeded intent_id returns 409 launch_already_succeeded!
		payloadDiffKey := `{"dir":"/work/idem","kind":"agy","agy_transport":"acp","fork":false,"key":"key-idem-999999","intent_id":"intent-acp-12345678"}`
		r3 := call(payloadDiffKey)
		if r3.Code != http.StatusConflict || !strings.Contains(r3.Body.String(), "launch_already_succeeded") {
			t.Fatalf("duplicate intent_id = %d %s, want 409 launch_already_succeeded", r3.Code, r3.Body.String())
		}
	})

	// --- P1-7, P1-10, P1-11, P1-12: close error handling, ImagePath, 1MiB cap, LastError visibility, SSH client refresh ---
	t.Run("P1-7_P1-10_P1-11_P1-12_CloseErrorImagePathLastErrorAndClientRefresh", func(t *testing.T) {
		var (
			closeErrCode atomic.Value
			lastPrompt   atomic.Value
			promptErr    atomic.Value
		)
		closeErrCode.Store(proto.ErrInternal)
		curSnap := proto.AgyACPSessionSnap{
			SID:              sid,
			WorkerInstanceID: "inst-p1-all",
			CWD:              "/work/demo",
			CurrentModelID:   "gemini-3-pro",
			Phase:            proto.AgyACPPhaseIdle,
			LastError:        "429 rate limit exceeded on upstream model",
			UpdatedAtMs:      time.Now().UnixMilli(),
		}
		env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
			switch req.Method {
			case proto.MethodAgyACPGet:
				resBytes, _ := json.Marshal(curSnap)
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			case proto.MethodAgyACPPrompt:
				var p proto.AgyACPPromptParams
				_ = json.Unmarshal(req.Params, &p)
				lastPrompt.Store(p)
				if msg, _ := promptErr.Load().(string); msg != "" {
					_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Error: &proto.RPCError{Code: proto.ErrInvalidParams, Message: msg}})
					return
				}
				resBytes, _ := json.Marshal(proto.AgyACPPromptResult{OK: true, TurnID: "t-img"})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			case proto.MethodAgyACPClose:
				code, _ := closeErrCode.Load().(string)
				if code != "" {
					_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Error: &proto.RPCError{Code: code, Message: code}})
					return
				}
				resBytes, _ := json.Marshal(proto.AgyACPCloseResult{OK: true})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			default:
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: json.RawMessage(`{}`)})
			}
		})
		env.srv.cfg = &config.Config{}
		env.srv.files = newSFTPPool()
		env.srv.observer = newHostObserverManager(env.srv)
		t.Cleanup(func() { env.srv.observer.Close() })
		env.srv.events = newEventHub(env.srv)
		u, _ := env.srv.store.UserByID(context.Background(), env.userID)

		// P1-12: UpsertACPSession updates stale SSH client to newer live client!
		staleClient := &ssh.Client{}
		obs := env.srv.observer.UpsertACPSession(env.userID, env.hostID, "box", curSnap, staleClient)
		if obs.Client() != staleClient {
			t.Fatal("expected initial staleClient")
		}
		env.srv.observer.UpsertACPSession(env.userID, env.hostID, "box", curSnap, env.sshClient)
		if obs.Client() != env.sshClient {
			t.Fatal("expected UpsertACPSession to refresh stale client to newer live sshClient")
		}

		// P1-11: LastError sets herdrAgent.Failed AND surfaces in GET /conversation as AcpLastError + KindTrouble entry!
		var sum herdrSummary
		_ = json.Unmarshal(obs.Info().Meta, &sum)
		if len(sum.Workspaces) == 0 || len(sum.Workspaces[0].Agents) == 0 || sum.Workspaces[0].Agents[0].Failed != "rate_limit" {
			t.Fatalf("expected Failed=rate_limit on Meta, got %+v", sum)
		}
		reqConv := httptest.NewRequest("GET", "/api/sessions/"+obs.ID+"/conversation?pane=acp", nil)
		reqConv.SetPathValue("id", obs.ID)
		reqConv = reqConv.WithContext(context.WithValue(reqConv.Context(), userKey, u))
		recConv := httptest.NewRecorder()
		env.srv.apiConversation(recConv, reqConv)
		if recConv.Code != http.StatusOK {
			t.Fatalf("apiConversation status=%d body=%s", recConv.Code, recConv.Body.String())
		}
		var ans convoAnswer
		_ = json.Unmarshal(recConv.Body.Bytes(), &ans)
		if ans.AcpLastError != curSnap.LastError {
			t.Fatalf("AcpLastError = %q, want %q", ans.AcpLastError, curSnap.LastError)
		}
		if len(ans.Entries) == 0 || len(ans.Entries[0].Parts) == 0 || ans.Entries[0].Parts[0].Trouble == nil || ans.Entries[0].Parts[0].Trouble.Kind != "limit" {
			t.Fatalf("expected synthetic trouble entry for LastError, got entries=%+v", ans.Entries)
		}
		if ans.Entries[0].Seq < acpSyntheticErrSeqOffset {
			t.Fatalf("expected synthetic trouble entry Seq >= %d (R2-#11), got %d", acpSyntheticErrSeqOffset, ans.Entries[0].Seq)
		}

		// P1-10: Send with @/tmp/big.png passes ImagePath (never inline Data) over corrald RPC!
		sendReq := func(text string) *httptest.ResponseRecorder {
			bodyBytes, _ := json.Marshal(map[string]any{"pane": "acp", "text": text})
			req := httptest.NewRequest("POST", "/send", bytes.NewReader(bodyBytes))
			req.Header.Set("Content-Type", "application/json")
			req.SetPathValue("id", obs.ID)
			req = req.WithContext(context.WithValue(req.Context(), userKey, u))
			rec := httptest.NewRecorder()
			env.srv.apiConversationSend(rec, req)
			return rec
		}
		if r := sendReq("Inspect @/work/demo/screenshot.png please"); r.Code != http.StatusOK {
			t.Fatalf("image_path send failed: %d %s", r.Code, r.Body.String())
		}
		gotP := lastPrompt.Load().(proto.AgyACPPromptParams)
		if len(gotP.PromptBlocks) != 2 || gotP.PromptBlocks[1].ImagePath != "/work/demo/screenshot.png" || gotP.PromptBlocks[1].Data != "" {
			t.Fatalf("expected ImagePath block without inline Data, got %+v", gotP.PromptBlocks)
		}
		// Oversized text > 1 MiB -> 413 payload_too_large.
		if r := sendReq(strings.Repeat("a", acpMaxPromptTextBytes+16)); r.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized text status=%d, want 413", r.Code)
		}
		// Worker image_too_large RPC error -> 413 image_too_large.
		promptErr.Store("image_too_large: image exceeds 20 MiB limit")
		if r := sendReq("Check @/work/demo/huge.png"); r.Code != http.StatusRequestEntityTooLarge || !strings.Contains(r.Body.String(), "image_too_large") {
			t.Fatalf("worker image_too_large = %d %s, want 413 image_too_large", r.Code, r.Body.String())
		}
		promptErr.Store("")

		// P1-6: Send while conversion holds exclusive lock -> 409 conversion_in_progress!
		unlockConv := env.srv.convertAgyLocks.lock(convertLockKey(env.userID, env.hostID, sid))
		rConvBusy := sendReq("hello during convert")
		unlockConv()
		if rConvBusy.Code != http.StatusConflict || !strings.Contains(rConvBusy.Body.String(), "conversion_in_progress") {
			t.Fatalf("send during convert = %d %s, want 409 conversion_in_progress", rConvBusy.Code, rConvBusy.Body.String())
		}

		// P1-7: closeACPSessionHTTP fails closed (502) and keeps observed session when remote AgyACPClose fails!
		closeCall := func() *httptest.ResponseRecorder {
			req := httptest.NewRequest("DELETE", "/api/sessions/"+obs.ID, nil)
			req.SetPathValue("id", obs.ID)
			req = req.WithContext(context.WithValue(req.Context(), userKey, u))
			rec := httptest.NewRecorder()
			env.srv.apiCloseSession(rec, req)
			return rec
		}
		if r := closeCall(); r.Code != http.StatusBadGateway || !strings.Contains(r.Body.String(), "acp_close_failed") {
			t.Fatalf("close on internal error = %d %s, want 502 acp_close_failed", r.Code, r.Body.String())
		}
		if _, err := env.srv.observer.GetSession(env.userID, obs.ID); err != nil {
			t.Fatal("observed session must NOT be removed when remote AgyACPClose fails")
		}
		// ErrNotFound (worker already gone) succeeds and cleans up observed session!
		closeErrCode.Store(proto.ErrNotFound)
		if r := closeCall(); r.Code != http.StatusOK {
			t.Fatalf("close on ErrNotFound = %d %s, want 200 OK", r.Code, r.Body.String())
		}
		if _, err := env.srv.observer.GetSession(env.userID, obs.ID); err == nil {
			t.Fatal("observed session should be removed after ErrNotFound close")
		}
	})

	// --- P1-1, P1-4, P1-5, P1-6: inst_<hex> accepted, rollback_failed surfaced, ssh_busy & RequireIdle busy confirm ---
	t.Run("P1-1_P1-4_P1-5_P1-6_ConvertEdgeCases", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		uid := h.userID(admin)
		srv := h.sshServer(t.TempDir())
		hr := admin.do("POST", "/api/hosts", map[string]any{
			"name": "p1-box", "address": "127.0.0.1", "port": srv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass",
		})
		mustStatus(t, hr, http.StatusCreated, "create host")
		hostID := int64(hr.json()["id"].(float64))
		sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
		mustStatus(t, sr, http.StatusCreated, "open session")
		termSessID := sr.json()["id"].(string)
		termSess, _ := h.srv.terms.Get(uid, termSessID)
		termSess.SetPersistence(store.PersistHerdr)

		// Publish frontend inst_<hex> on termSess Meta (P1-1).
		const frontendInst = "inst_a1b2c3d4e5f60718293a4b5c"
		metaBytes, _ := json.Marshal(herdrSummary{
			T: "herdr", Session: "default",
			Workspaces: []herdrWorkspace{{
				ID: "w1",
				Agents: []herdrAgent{{
					PaneID: "w1:p1", Agent: "agy", Session: sid, InstanceID: frontendInst, Status: "idle",
				}},
			}},
		})
		termSess.PublishMeta(metaBytes)

		var rollbackShouldFail bool
		var closeShouldBusy bool
		var launchErr error

		h.srv.convertOps = &convertAgyTestOps{
			inspectTerminal: func(_ context.Context, _ *term.Session, _ string) (*convertTerminalAgyInfo, error) {
				return &convertTerminalAgyInfo{PID: 5555, Start: 77777, SID: sid, CWD: "/work/p1"}, nil
			},
			stopTerminal: func(_ context.Context, _ *term.Session, _ string, _ *convertTerminalAgyInfo) error {
				return nil
			},
			rollbackStart: func(_ context.Context, _ *term.Session, _ string, _ string, _ *convertTerminalAgyInfo) error {
				if rollbackShouldFail {
					return errors.New("pane gone")
				}
				return nil
			},
			spawnACP: func(_ context.Context, ownerID, hid int64, dir, resumeSID, _, _, _, _ string, _ bool) (*spawnACPResult, error) {
				if rollbackShouldFail {
					return nil, errAgyACPAuthRequired
				}
				obs := h.srv.observer.UpsertACPSession(ownerID, hid, "p1-box", proto.AgyACPSessionSnap{
					SID: resumeSID, WorkerInstanceID: "inst-acp-p1", CWD: dir, Phase: proto.AgyACPPhaseIdle, UpdatedAtMs: time.Now().UnixMilli(),
				}, nil)
				return &spawnACPResult{ObsSess: obs, SID: resumeSID, InstanceID: "inst-acp-p1", ResolvedDir: dir}, nil
			},
			closeACP: func(_ context.Context, _, _ int64, _, _ string) error {
				if closeShouldBusy {
					return &proto.RPCError{Code: proto.ErrBusy, Message: "agent_busy"}
				}
				return nil
			},
			verifyUnlocked: func(_ context.Context, _, _ int64, _ string) error { return nil },
			launchTerminal: func(_ context.Context, _ *term.Session, _ string, _ proto.AgyACPSessionSnap) (string, error) {
				if launchErr != nil {
					return "", launchErr
				}
				return "w1:p2", nil
			},
		}

		// P1-4: Rollback failure surfaces rollback_failed=true in extra!
		rollbackShouldFail = true
		rRB := admin.do("POST", "/api/sessions/"+termSessID+"/agents/convert-mode", map[string]any{
			"pane": "w1:p1", "target_mode": "acp", "expected_sid": sid, "expected_instance": frontendInst,
		})
		if rRB.Status != http.StatusConflict || rRB.code() != "agy_auth_required" {
			t.Fatalf("rollback fail status=%d body=%s", rRB.Status, string(rRB.Body))
		}
		if ex, _ := rRB.json()["extra"].(map[string]any); ex == nil || ex["rollback_failed"] != true {
			t.Fatalf("expected rollback_failed=true in extra, got %s", string(rRB.Body))
		}

		// P1-1: Real frontend inst_<hex> succeeds Terminal->ACP!
		rollbackShouldFail = false
		rOK := admin.do("POST", "/api/sessions/"+termSessID+"/agents/convert-mode", map[string]any{
			"pane": "w1:p1", "target_mode": "acp", "expected_sid": sid, "expected_instance": frontendInst,
		})
		if rOK.Status != http.StatusOK {
			t.Fatalf("inst_<hex> Terminal->ACP failed: %d %s", rOK.Status, string(rOK.Body))
		}
		obsID := rOK.json()["session_id"].(string)

		// P1-6: Worker returning ErrBusy on RequireIdle close turns into 409 agent_busy_confirm without deleting ACP!
		closeShouldBusy = true
		rBusyClose := admin.do("POST", "/api/sessions/"+obsID+"/agents/convert-mode", map[string]any{
			"target_mode": "terminal", "expected_sid": sid, "expected_instance": "inst-acp-p1", "target_session_id": termSessID,
		})
		if rBusyClose.Status != http.StatusConflict || rBusyClose.code() != "agent_busy_confirm" {
			t.Fatalf("RequireIdle busy close = %d %s, want 409 agent_busy_confirm", rBusyClose.Status, string(rBusyClose.Body))
		}
		if _, err := h.srv.observer.GetSession(uid, obsID); err != nil {
			t.Fatal("ACP session must remain active when RequireIdle close returns ErrBusy")
		}

		// P1-5: SSH busy during herdr startAgent returns 503 ssh_busy with acp_closed_resume_sid (never 200 OK)!
		closeShouldBusy = false
		launchErr = errConvertSSHBusy
		rSSHBusy := admin.do("POST", "/api/sessions/"+obsID+"/agents/convert-mode", map[string]any{
			"target_mode": "terminal", "expected_sid": sid, "expected_instance": "inst-acp-p1", "target_session_id": termSessID,
		})
		if rSSHBusy.Status != http.StatusServiceUnavailable || rSSHBusy.code() != "ssh_busy" {
			t.Fatalf("SSH busy launch = %d %s, want 503 ssh_busy", rSSHBusy.Status, string(rSSHBusy.Body))
		}
		if ex, _ := rSSHBusy.json()["extra"].(map[string]any); ex == nil || ex["acp_closed_resume_sid"] != sid {
			t.Fatalf("expected acp_closed_resume_sid=%s in extra, got %s", sid, string(rSSHBusy.Body))
		}
	})
}

func TestAgyACPAvailableFalseSerializedExplicitly(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	kr := admin.do("POST", "/api/credentials", map[string]any{"name": "k-json", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	credID := int64(kr.json()["id"].(float64))

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "no-acp-box", "address": "127.0.0.1", "port": 2222, "username": "alice",
		"auth": "key", "credential_id": credID,
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hostID := int64(hr.json()["id"].(float64))

	// GET /api/hosts must explicitly include `"agy_acp_available":false` (never omitted).
	rList := admin.do("GET", "/api/hosts", nil)
	mustStatus(t, rList, http.StatusOK, "list hosts")
	if !strings.Contains(string(rList.Body), `"agy_acp_available":false`) {
		t.Fatalf("GET /api/hosts missing explicit agy_acp_available:false; body=%s", string(rList.Body))
	}

	// GET /api/hosts/{id} must explicitly include `"agy_acp_available":false`.
	rGet := admin.do("GET", fmt.Sprintf("/api/hosts/%d", hostID), nil)
	mustStatus(t, rGet, http.StatusOK, "get host")
	if !strings.Contains(string(rGet.Body), `"agy_acp_available":false`) {
		t.Fatalf("GET /api/hosts/{id} missing explicit agy_acp_available:false; body=%s", string(rGet.Body))
	}

	// AgentLaunchInfo must explicitly include `"agy_acp_available":false`.
	rawInfo, err := json.Marshal(AgentLaunchInfo{AgyACPAvailable: false, AgyACPReason: "corrald_not_running"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawInfo), `"agy_acp_available":false`) {
		t.Fatalf("AgentLaunchInfo missing explicit agy_acp_available:false; body=%s", string(rawInfo))
	}
}

func TestAgyACPRound2Fixes(t *testing.T) {
	// 1. Live E2E /bin/dash tilde expansion in buildSpawnAgyACPWorkerCmd.
	t.Run("DashTildeExpansionInSpawnCmd", func(t *testing.T) {
		fakeHome := t.TempDir()
		projDir := filepath.Join(fakeHome, "projects", "acp-svc")
		binDir := filepath.Join(fakeHome, ".local", "bin")
		if err := os.MkdirAll(projDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(binDir, 0o700); err != nil {
			t.Fatal(err)
		}
		fakeAgy := filepath.Join(binDir, "agy")
		if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		fakeCorrald := filepath.Join(binDir, "corrald")
		if err := os.WriteFile(fakeCorrald, []byte("#!/bin/sh\nprintf 'args=%s\\n' \"$*\"\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmdStr := buildSpawnAgyACPWorkerCmd(gw.AgyACPWorkerTarget{
			BinPath:   fakeCorrald,
			HomeDir:   fakeHome,
			StateDir:  filepath.Join(fakeHome, "state"),
			SocketDir: filepath.Join(fakeHome, "sock"),
		}, "~/projects/acp-svc", "", "", "", "", "", false, false, "")

		c := exec.Command("/bin/sh", "-c", cmdStr)
		c.Env = []string{"HOME=" + fakeHome, "PATH=" + binDir + ":/usr/bin:/bin"}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("buildSpawnAgyACPWorkerCmd failed under /bin/sh: %v\n%s", err, string(out))
		}
		wantLine := "resolved_dir=" + projDir
		if !strings.Contains(string(out), wantLine) {
			t.Fatalf("expected %q in output, got:\n%s", wantLine, string(out))
		}
	})

	// 2. P0-1: SyncUserHosts calling resetConnectionAndBackoff -> closeOwnedClient
	// while holding m.mu MUST NOT self-deadlock when an ACP session exists on host.
	t.Run("P0-1_SyncUserHostsResetOwnClientNoDeadlock", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		uid := h.userID(admin)
		ctx := context.Background()

		kr := admin.do("POST", "/api/credentials", map[string]any{"name": "k-p0", "mode": "generate"})
		mustStatus(t, kr, http.StatusCreated, "create key")
		credID := int64(kr.json()["id"].(float64))
		hr := admin.do("POST", "/api/hosts", map[string]any{
			"name": "p0-box", "address": "127.0.0.1", "port": 2222, "username": "alice",
			"auth": "key", "credential_id": credID, "auto_discover_agents": true,
		})
		mustStatus(t, hr, http.StatusCreated, "create host")
		hostID := int64(hr.json()["id"].(float64))
		if err := h.store.PinHostKey(ctx, uid, hostID, &store.HostKey{KeyType: "ssh-ed25519", KeyData: []byte("k"), Fingerprint: "SHA256:p0"}); err != nil {
			t.Fatal(err)
		}

		// Create observer via SyncUserHosts.
		h.srv.observer.SyncUserHosts(ctx, uid)
		key := hostObserverKey{ownerID: uid, hostID: hostID}

		// Register an ACP session and attach a real dialed SSH client as ob.ownClient.
		sshSrv := h.sshServer(t.TempDir())
		sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
			User:            "alice",
			Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			Timeout:         3 * time.Second,
		})
		if err != nil {
			t.Fatalf("dial ssh: %v", err)
		}
		obs := h.srv.observer.UpsertACPSession(uid, hostID, "p0-box", proto.AgyACPSessionSnap{
			SID: "99999999-aaaa-4bbb-8ccc-dddddddd0009", WorkerInstanceID: "inst-p0", CWD: "/work", Phase: proto.AgyACPPhaseIdle, UpdatedAtMs: time.Now().UnixMilli(),
		}, sshClient)

		h.srv.observer.mu.Lock()
		ob := h.srv.observer.hosts[key]
		h.srv.observer.mu.Unlock()
		if ob == nil {
			t.Fatal("expected hostObserver to be registered")
		}
		ob.mu.Lock()
		ob.ownClient = sshClient
		ob.mu.Unlock()

		// Update host port so hostCfg changes -> SyncUserHosts triggers ob.resetConnectionAndBackoff() under m.mu!
		ur := admin.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
			"name": "p0-box", "address": "127.0.0.1", "port": 2223, "username": "alice",
			"auth": "key", "credential_id": credID, "auto_discover_agents": true,
		})
		mustStatus(t, ur, http.StatusOK, "update host port")

		done := make(chan struct{})
		go func() {
			defer close(done)
			h.srv.observer.SyncUserHosts(ctx, uid)
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("SyncUserHosts deadlocked inside closeOwnedClient!")
		}
		if obs.Client() != nil {
			t.Fatal("expected obs.Client() to be cleared when ob.ownClient closed")
		}
	})

	// 3. R2-#6: resolveConvertTargetMuxSession must never auto-pick or accept obs_* observed sessions.
	t.Run("R2-6_NeverTargetObservedMuxSession", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		uid := h.userID(admin)
		kr := admin.do("POST", "/api/credentials", map[string]any{"name": "k-r26", "mode": "generate"})
		mustStatus(t, kr, http.StatusCreated, "create key")
		credID := int64(kr.json()["id"].(float64))
		hr := admin.do("POST", "/api/hosts", map[string]any{
			"name": "r26-box", "address": "127.0.0.1", "port": 2222, "username": "alice",
			"auth": "key", "credential_id": credID,
		})
		mustStatus(t, hr, http.StatusCreated, "create host")
		hostID := int64(hr.json()["id"].(float64))

		// Seed an observed herdr session (obs_...) in hostObserverManager with ZERO attached terms.
		obsHerdr := term.NewObservedSession(term.ObservedSessionSpec{
			OwnerID: uid, HostID: hostID, HostName: "r26-box",
			Persistence: store.PersistHerdr, MuxSession: "default",
			IdentityTuple: term.ObservedIdentity{HostID: hostID, MuxKind: store.PersistHerdr, SessionID: "default"},
		})
		h.srv.observer.mu.Lock()
		h.srv.observer.bySessID[obsHerdr.ID] = obsHerdr
		h.srv.observer.sessOwner[obsHerdr.ID] = uid
		h.srv.observer.mu.Unlock()

		if _, err := h.srv.resolveConvertTargetMuxSession(context.Background(), uid, hostID, "", ""); err == nil {
			t.Fatal("expected resolveConvertTargetMuxSession to reject auto-picking unattached obs_* session")
		}
		if _, err := h.srv.resolveConvertTargetMuxSession(context.Background(), uid, hostID, obsHerdr.ID, ""); err == nil {
			t.Fatal("expected resolveConvertTargetMuxSession to reject explicit obs_* target_session_id")
		}
	})

	// 4. R2-#9: pathPrefix returns "@" for ACP & buildACPPromptBlocks recognizes bare upload paths.
	t.Run("R2-9_UploadPrefixAndBareUploadImageBlocks", func(t *testing.T) {
		srv := &Server{}
		acpSess := term.NewObservedSession(term.ObservedSessionSpec{
			OwnerID: 1, HostID: 1, Persistence: persistACP,
			IdentityTuple: term.ObservedIdentity{HostID: 1, MuxKind: persistACP, SessionID: "11111111-2222-4333-8444-555555555599"},
		})
		if got := srv.pathPrefix(context.Background(), acpSess); got != "@" {
			t.Fatalf("pathPrefix(acp) = %q, want \"@\"", got)
		}
		blocks := srv.buildACPPromptBlocks("Look at /home/alice/.cache/corral/uploads/20261230-abcd.png and @/tmp/explicit.jpg and /tmp/corral-uploads/shot.webp")
		if len(blocks) != 4 {
			t.Fatalf("expected 1 text + 3 image blocks, got %+v", blocks)
		}
		gotPaths := map[string]bool{}
		for _, blk := range blocks[1:] {
			gotPaths[blk.ImagePath] = true
		}
		for _, want := range []string{"/home/alice/.cache/corral/uploads/20261230-abcd.png", "/tmp/explicit.jpg", "/tmp/corral-uploads/shot.webp"} {
			if !gotPaths[want] {
				t.Fatalf("missing expected ImagePath %q in %+v", want, blocks)
			}
		}
	})

	// 5. R2-#11 & R2-#12: synthetic KindTrouble Seq offset + invalidateACPSessionClient clears borrowed ob.ownClient.
	t.Run("R2-11_SeqOffsetAndR2-12_InvalidateOwnClient", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		uid := h.userID(admin)
		ctx := context.Background()

		sshSrv := h.sshServer(t.TempDir())
		sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
			User:            "alice",
			Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			Timeout:         3 * time.Second,
		})
		if err != nil {
			t.Fatalf("dial ssh: %v", err)
		}
		const hostID int64 = 42
		key := hostObserverKey{ownerID: uid, hostID: hostID}
		obs := h.srv.observer.UpsertACPSession(uid, hostID, "box42", proto.AgyACPSessionSnap{
			SID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeee0012", WorkerInstanceID: "inst-12", CWD: "/work", Phase: proto.AgyACPPhaseIdle, UpdatedAtMs: time.Now().UnixMilli(),
		}, sshClient)

		ob := &hostObserver{
			mgr:         h.srv.observer,
			key:         key,
			cancel:      func() {},
			ownClient:   sshClient,
			acpSessions: map[string]*term.Session{obs.IdentityTuple.SessionID: obs},
		}
		h.srv.observer.mu.Lock()
		h.srv.observer.hosts[key] = ob
		h.srv.observer.mu.Unlock()

		h.srv.invalidateACPSessionClient(obs, sshClient)
		ob.mu.Lock()
		remainingOwn := ob.ownClient
		ob.mu.Unlock()
		if remainingOwn != nil || obs.Client() != nil {
			t.Fatalf("expected invalidateACPSessionClient to clear borrowed ob.ownClient and obs.Client(); own=%v sess=%v", remainingOwn, obs.Client())
		}
		_ = ctx
	})
}

func TestAgyACPRound3Fixes(t *testing.T) {
	const sid = "bbbbbbbb-cccc-4ddd-8eee-ffffffff0013"

	// 1. R3-#1: confirm_busy_token minted for Turn A ("turn-a") MUST be rejected
	// with 409 agent_busy_confirm when Turn B ("turn-b") starts with identical counts!
	t.Run("R3-1_TurnIDBoundInConfirmBusyToken", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		uid := h.userID(admin)
		srv := h.sshServer(t.TempDir())
		hr := admin.do("POST", "/api/hosts", map[string]any{
			"name": "r3-box", "address": "127.0.0.1", "port": srv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass",
		})
		mustStatus(t, hr, http.StatusCreated, "create host")
		hostID := int64(hr.json()["id"].(float64))
		sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
		mustStatus(t, sr, http.StatusCreated, "open session")
		termSessID := sr.json()["id"].(string)
		termSess, _ := h.srv.terms.Get(uid, termSessID)
		termSess.SetPersistence(store.PersistHerdr)

		h.srv.convertOps = &convertAgyTestOps{
			closeACP:       func(_ context.Context, _, _ int64, _, _ string) error { return nil },
			verifyUnlocked: func(_ context.Context, _, _ int64, _ string) error { return nil },
			launchTerminal: func(_ context.Context, _ *term.Session, _ string, _ proto.AgyACPSessionSnap) (string, error) {
				return "w1:p9", nil
			},
		}

		// Register ACP session streaming Turn A ("turn-a").
		snapA := proto.AgyACPSessionSnap{
			SID:              sid,
			WorkerInstanceID: "inst-r3",
			CWD:              "/work/r3",
			Phase:            proto.AgyACPPhaseStreaming,
			Revision:         1,
			Live:             &proto.AgyACPLiveTurn{WorkerInstanceID: "inst-r3", TurnID: "turn-a", Phase: proto.AgyACPPhaseStreaming},
			UpdatedAtMs:      time.Now().UnixMilli(),
		}
		obs := h.srv.observer.UpsertACPSession(uid, hostID, "r3-box", snapA, nil)

		// First attempt returns 409 agent_busy_confirm with token bound to turn-a.
		rA := admin.do("POST", "/api/sessions/"+obs.ID+"/agents/convert-mode", map[string]any{
			"target_mode":       "terminal",
			"expected_sid":      sid,
			"expected_instance": "inst-r3",
			"target_session_id": termSessID,
		})
		if rA.Status != http.StatusConflict || rA.code() != "agent_busy_confirm" {
			t.Fatalf("turn-a busy = %d %s, want 409 agent_busy_confirm", rA.Status, string(rA.Body))
		}
		extraA, _ := rA.json()["extra"].(map[string]any)
		tokA, _ := extraA["confirm_busy_token"].(string)
		if tokA == "" {
			t.Fatalf("expected confirm_busy_token for turn-a, got %s", string(rA.Body))
		}

		// Now Turn A finishes and another tab starts Turn B ("turn-b") with identical counts!
		snapB := snapA
		snapB.Revision = 2
		snapB.Live = &proto.AgyACPLiveTurn{WorkerInstanceID: "inst-r3", TurnID: "turn-b", Phase: proto.AgyACPPhaseStreaming}
		h.srv.observer.UpsertACPSession(uid, hostID, "r3-box", snapB, nil)

		// Reusing tokA against turn-b MUST be rejected with a fresh 409 agent_busy_confirm!
		rStale := admin.do("POST", "/api/sessions/"+obs.ID+"/agents/convert-mode", map[string]any{
			"target_mode":        "terminal",
			"expected_sid":       sid,
			"expected_instance":  "inst-r3",
			"target_session_id":  termSessID,
			"confirm_busy_token": tokA,
		})
		if rStale.Status != http.StatusConflict || rStale.code() != "agent_busy_confirm" {
			t.Fatalf("tokA reused on turn-b = %d %s, want 409 agent_busy_confirm", rStale.Status, string(rStale.Body))
		}
		extraB, _ := rStale.json()["extra"].(map[string]any)
		tokB, _ := extraB["confirm_busy_token"].(string)
		if tokB == "" || tokB == tokA {
			t.Fatalf("expected fresh confirm_busy_token for turn-b distinct from tokA; got %q", tokB)
		}

		// Using tokB succeeds cleanly!
		rOK := admin.do("POST", "/api/sessions/"+obs.ID+"/agents/convert-mode", map[string]any{
			"target_mode":        "terminal",
			"expected_sid":       sid,
			"expected_instance":  "inst-r3",
			"target_session_id":  termSessID,
			"confirm_busy_token": tokB,
		})
		if rOK.Status != http.StatusOK {
			t.Fatalf("tokB conversion failed: %d %s", rOK.Status, string(rOK.Body))
		}
	})

	// 2. R3-#2: Disconnected tmux client returns non-nil error on rollback instead of nil,
	// AND sole-window tmux rollback recreates the named tmux session via new-session.
	t.Run("R3-2_TmuxRollbackDisconnectedAndSoleWindowRecreate", func(t *testing.T) {
		srv := &Server{}
		disconnectedTmux := &term.Session{
			ID:          "sess-tmux-disc",
			Persistence: store.PersistTmux,
			TmuxSession: "agy-solo",
		}
		err := srv.rollbackTerminalAgyStart(context.Background(), disconnectedTmux, "%1", sid, &convertTerminalAgyInfo{CWD: "/work/r3"}, true)
		if err == nil {
			t.Fatal("expected non-nil error when tmux ssh client is disconnected during rollback")
		}

		// Verify sole-window tmux rollback falls back to `new-session -d ... -s agy-solo`
		// and updates the session's bound tmux session_id.
		env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: json.RawMessage(`{}`)})
		})
		var sawNewSession atomic.Bool
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "pane_not_found") {
					// Simulate tmuxRestartPaneCommand failing because the sole window/session exited.
					_, _ = ch.Write([]byte("pane_not_found\n"))
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{2}))
					return
				}
				if strings.Contains(cmd, "corral-convert-tmux") && strings.Contains(cmd, "new-session -d") {
					sawNewSession.Store(true)
					_, _ = ch.Write([]byte("$42\t%9\n"))
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
					return
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		env.sess.SetPersistence(store.PersistTmux)
		env.sess.SetTmuxSession("agy-solo")
		env.sess.SetTmuxIdentity("", "1234", "/tmp/tmux-1000/default")

		if rerr := env.srv.rollbackTerminalAgyStart(context.Background(), env.sess, "%1", sid, &convertTerminalAgyInfo{CWD: "/work/r3"}, true); rerr != nil {
			t.Fatalf("sole-window tmux rollback failed: %v", rerr)
		}
		if !sawNewSession.Load() {
			t.Fatal("expected rollback fallback to emit tmux new-session -d command")
		}
		if gotSID := env.sess.CurrentTmuxSessionID(); gotSID != "$42" {
			t.Fatalf("expected tmux session_id $42 when previously unbound, got %q", gotSID)
		}
	})
}

func TestInspectTerminalAgyForConvertLiveScreenAndCanonicalModel(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv := h.sshServer(t.TempDir())

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "conv-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))

	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session")
	sessID := r.json()["id"].(string)

	me := admin.do("GET", "/api/me", nil)
	ownerID := int64(me.json()["id"].(float64))
	sess, err := h.srv.resolveWorkSession(ownerID, sessID)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetPersistence(store.PersistHerdr)

	agyCatalog := parseAgyModels(strings.Join([]string{
		"gemini-4-neon-high\tGemini Neon (High)",
		"gemini-4-carbon-low\tGemini Carbon (Low)",
		"gemini-4-carbon-medium\tGemini Carbon (Medium)",
		"gemini-4-carbon-high\tGemini Carbon (High)",
		"orchestrator-neon\tOrchestrator (Neon)",
	}, "\n"))
	h.srv.storeAgyModels(hostID, agyCatalog, time.Now())
	t.Cleanup(func() {
		agyModelsCacheMu.Lock()
		delete(agyModelsCache, hostID)
		agyModelsCacheMu.Unlock()
	})

	rule := strings.Repeat("─", 80)

	// 1. Live screen shows display name "Gemini Carbon" + "high" + "plan":
	// inspectTerminalAgyForConvert must canonicalize to real model ID "gemini-4-carbon-high".
	h.srv.convertOps = &convertAgyTestOps{
		agyPlainScreen: func(_ context.Context, _ *term.Session, _, _ string) ([]byte, error) {
			return []byte(strings.Join([]string{
				rule,
				">",
				rule,
				"? for shortcuts                                    plan · Gemini Carbon · high",
			}, "\n")), nil
		},
	}
	info, err := h.srv.inspectTerminalAgyForConvert(context.Background(), sess, "w1:p1")
	if err != nil {
		t.Fatalf("inspectTerminalAgyForConvert: %v", err)
	}
	if info.Model != "gemini-4-carbon-high" || info.Effort != "high" || info.Mode != "plan" {
		t.Fatalf("got model=%q effort=%q mode=%q, want gemini-4-carbon-high / high / plan", info.Model, info.Effort, info.Mode)
	}

	// 2. Live screen shows "Orchestrator (Neon)" in default mode (no mode chip):
	// must override stale meta model/effort/mode and clear Mode to "" (default) and Effort to "".
	st := h.srv.convos.get(convoStateKey(sess, "w1:p2"))
	ap := convo.NewAgy()
	ap.Feed([]byte(`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-neon-high"}` + "\n"))
	st.mu.Lock()
	st.agent = "agy"
	st.parser = ap
	st.mu.Unlock()
	st.done()

	h.srv.convertOps = &convertAgyTestOps{
		agyPlainScreen: func(_ context.Context, _ *term.Session, _, _ string) ([]byte, error) {
			return []byte(strings.Join([]string{
				rule,
				">",
				rule,
				"? for shortcuts                                             Orchestrator (Neon)",
			}, "\n")), nil
		},
	}
	info2, err := h.srv.inspectTerminalAgyForConvert(context.Background(), sess, "w1:p2")
	if err != nil {
		t.Fatalf("inspectTerminalAgyForConvert default mode: %v", err)
	}
	if info2.Model != "orchestrator-neon" || info2.Effort != "" || info2.Mode != "" {
		t.Fatalf("got model=%q effort=%q mode=%q, want orchestrator-neon / '' / ''", info2.Model, info2.Effort, info2.Mode)
	}

	// 3. Narrow screen (<50 cols) with ANSI grey placeholder "> auto mode: ..."
	// detects "auto", whereas plain narrow screen without ANSI or model chip does
	// NOT falsely clear an existing mode.
	narrowRule := strings.Repeat("─", 44)
	h.srv.convertOps = &convertAgyTestOps{
		agyPlainScreen: func(_ context.Context, _ *term.Session, _, _ string) ([]byte, error) {
			return []byte(strings.Join([]string{
				"\x1b[90m" + narrowRule + "\x1b[0m",
				"\x1b[94m>\x1b[39m \x1b[90mauto mode: ask anything\x1b[0m",
				"\x1b[90m" + narrowRule + "\x1b[0m",
				"? for shortcuts",
			}, "\n")), nil
		},
	}
	info3, err := h.srv.inspectTerminalAgyForConvert(context.Background(), sess, "w1:p3")
	if err != nil {
		t.Fatalf("inspectTerminalAgyForConvert narrow ANSI: %v", err)
	}
	if info3.Mode != "auto" {
		t.Fatalf("narrow ANSI placeholder mode = %q, want auto", info3.Mode)
	}
}
