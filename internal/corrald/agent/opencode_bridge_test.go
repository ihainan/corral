//go:build linux

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

type fakeOpenCodeReply struct {
	Kind      string
	SessionID string
	ItemID    string
	Decision  string
	Message   string
	Answer    map[string]any
	Cancelled bool
}

type fakeOpenCodeServer struct {
	srv      *httptest.Server
	password string
	version  string
	pid      int

	mu            sync.Mutex
	hideV2List    bool
	rejectBadForm bool
	perms         map[string]ocPermissionRequest // requestID -> req
	forms         map[string]ocFormInfo          // formID -> form
	replies       []fakeOpenCodeReply
	sseClients    map[chan string]struct{}
	sseConnects   int
	listCalls     int
}

func newFakeOpenCodeServer(t *testing.T, version string, pid int, password string) *fakeOpenCodeServer {
	t.Helper()
	f := &fakeOpenCodeServer{
		password:   password,
		version:    version,
		pid:        pid,
		perms:      make(map[string]ocPermissionRequest),
		forms:      make(map[string]ocFormInfo),
		sseClients: make(map[chan string]struct{}),
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handleHTTP))
	t.Cleanup(func() {
		f.dropAllSSE()
		f.srv.Close()
	})
	return f
}

func (f *fakeOpenCodeServer) URL() string { return f.srv.URL }

func (f *fakeOpenCodeServer) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	if f.password == "" {
		return true
	}
	u, p, ok := r.BasicAuth()
	if !ok || u != "opencode" || p != f.password {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"_tag":"UnauthorizedError"}`))
		return false
	}
	return true
}

func (f *fakeOpenCodeServer) broadcastSSE(eventType string, data any) {
	raw, err := json.Marshal(map[string]any{
		"type": eventType,
		"data": data,
	})
	if err != nil {
		return
	}
	frame := "data: " + string(raw) + "\n\n"
	f.mu.Lock()
	for ch := range f.sseClients {
		select {
		case ch <- frame:
		default:
		}
	}
	f.mu.Unlock()
}

func (f *fakeOpenCodeServer) dropAllSSE() {
	f.mu.Lock()
	for ch := range f.sseClients {
		close(ch)
		delete(f.sseClients, ch)
	}
	f.mu.Unlock()
}

func (f *fakeOpenCodeServer) addPermission(req ocPermissionRequest, emitEvent bool) {
	f.mu.Lock()
	f.perms[req.ID] = req
	f.mu.Unlock()
	if emitEvent {
		f.broadcastSSE("permission.asked", req)
	}
}

func (f *fakeOpenCodeServer) settlePermissionElsewhere(reqID, reply string) {
	f.mu.Lock()
	req, ok := f.perms[reqID]
	delete(f.perms, reqID)
	f.mu.Unlock()
	if ok {
		f.broadcastSSE("permission.replied", map[string]any{
			"sessionID": req.SessionID,
			"requestID": req.ID,
			"reply":     reply,
		})
	}
}

func (f *fakeOpenCodeServer) addForm(form ocFormInfo, emitEvent bool) {
	f.mu.Lock()
	f.forms[form.ID] = form
	f.mu.Unlock()
	if emitEvent {
		f.broadcastSSE("form.created", map[string]any{"form": form})
	}
}


func (f *fakeOpenCodeServer) deleteSession(sid string) {
	f.mu.Lock()
	for id, req := range f.perms {
		if req.SessionID == sid {
			delete(f.perms, id)
		}
	}
	for id, form := range f.forms {
		if form.SessionID == sid {
			delete(f.forms, id)
		}
	}
	f.mu.Unlock()
	f.broadcastSSE("session.deleted", map[string]any{"sessionID": sid})
}

func (f *fakeOpenCodeServer) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if !f.checkAuth(w, r) {
		return
	}
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/api/info":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version": f.version,
			"pid":     f.pid,
		})
		return

	case r.Method == http.MethodGet && path == "/api/session/active":
		f.mu.Lock()
		hide := f.hideV2List
		active := make(map[string]any)
		for _, p := range f.perms {
			active[p.SessionID] = map[string]any{"running": true}
		}
		for _, fm := range f.forms {
			active[fm.SessionID] = map[string]any{"running": true}
		}
		f.mu.Unlock()
		if hide {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": active})
		return

	case r.Method == http.MethodGet && path == "/api/permission/request":
		f.mu.Lock()
		hide := f.hideV2List
		f.mu.Unlock()
		if hide {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// Return empty for default location so per-session /api/session/{sid}/permission is exercised too.
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
		return

	case r.Method == http.MethodGet && path == "/api/form":
		f.mu.Lock()
		hide := f.hideV2List
		f.mu.Unlock()
		if hide {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
		return

	case r.Method == http.MethodGet && path == "/api/event":
		flusher, ok := w.(http.Flusher)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)

		ch := make(chan string, 64)
		f.mu.Lock()
		f.sseClients[ch] = struct{}{}
		f.sseConnects++
		f.mu.Unlock()
		defer func() {
			f.mu.Lock()
			delete(f.sseClients, ch)
			f.mu.Unlock()
		}()

		_, _ = fmt.Fprint(w, "data: {\"type\":\"server.connected\",\"data\":{}}\n\n")
		flusher.Flush()

		for {
			select {
			case <-r.Context().Done():
				return
			case msg, alive := <-ch:
				if !alive {
					return
				}
				_, _ = fmt.Fprint(w, msg)
				flusher.Flush()
			}
		}
	}

	// /api/session/{sid}/...
	if rest, ok := strings.CutPrefix(path, "/api/session/"); ok {
		parts := strings.Split(rest, "/")
		if len(parts) == 2 && r.Method == http.MethodGet && parts[1] == "permission" {
			sid := parts[0]
			f.mu.Lock()
			f.listCalls++
			var list []ocPermissionRequest
			for _, p := range f.perms {
				if p.SessionID == sid {
					list = append(list, p)
				}
			}
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": list})
			return
		}
		if len(parts) == 2 && r.Method == http.MethodGet && parts[1] == "form" {
			sid := parts[0]
			f.mu.Lock()
			f.listCalls++
			var list []ocFormInfo
			for _, fm := range f.forms {
				if fm.SessionID == sid {
					list = append(list, fm)
				}
			}
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": list})
			return
		}
		if len(parts) == 4 && r.Method == http.MethodPost && parts[1] == "permission" && parts[3] == "reply" {
			sid, rid := parts[0], parts[2]
			var body struct {
				Decision string `json:"decision"`
				Message  string `json:"message"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			req, exists := f.perms[rid]
			if !exists || req.SessionID != sid {
				f.mu.Unlock()
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"_tag":"PermissionNotFoundError"}`))
				return
			}
			delete(f.perms, rid)
			f.replies = append(f.replies, fakeOpenCodeReply{
				Kind:      "permission",
				SessionID: sid,
				ItemID:    rid,
				Decision:  body.Decision,
				Message:   body.Message,
			})
			f.mu.Unlock()
			// Mirror real OpenCode: broadcast permission.replied BEFORE HTTP 204 returns.
			f.broadcastSSE("permission.replied", map[string]any{
				"sessionID": sid,
				"requestID": rid,
				"reply":     body.Decision,
			})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if len(parts) == 4 && r.Method == http.MethodPost && parts[1] == "form" && parts[3] == "reply" {
			sid, fid := parts[0], parts[2]
			var body struct {
				Answer map[string]any `json:"answer"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			fm, exists := f.forms[fid]
			if !exists || fm.SessionID != sid {
				f.mu.Unlock()
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"_tag":"FormAlreadySettledError"}`))
				return
			}
			if f.rejectBadForm && body.Answer["bad"] != nil {
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"_tag":"InvalidAnswerError","message":"invalid value for field"}`))
				return
			}
			delete(f.forms, fid)
			f.replies = append(f.replies, fakeOpenCodeReply{
				Kind:      "form",
				SessionID: sid,
				ItemID:    fid,
				Answer:    body.Answer,
			})
			f.mu.Unlock()
			f.broadcastSSE("form.replied", map[string]any{
				"id":        fid,
				"sessionID": sid,
				"answer":    body.Answer,
			})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if len(parts) == 4 && r.Method == http.MethodPost && parts[1] == "form" && parts[3] == "cancel" {
			sid, fid := parts[0], parts[2]
			f.mu.Lock()
			fm, exists := f.forms[fid]
			if !exists || fm.SessionID != sid {
				f.mu.Unlock()
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"_tag":"FormNotFoundError"}`))
				return
			}
			delete(f.forms, fid)
			f.replies = append(f.replies, fakeOpenCodeReply{
				Kind:      "form",
				SessionID: sid,
				ItemID:    fid,
				Cancelled: true,
			})
			f.mu.Unlock()
			f.broadcastSSE("form.cancelled", map[string]any{
				"id":        fid,
				"sessionID": sid,
			})
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

func writeFakeServiceJSON(t *testing.T, stateDir string, reg ocServiceRegistration) {
	t.Helper()
	b, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "service.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", desc)
}

func findOCPendingID(perms *PermissionRegistry, kind, rawID string) (string, bool) {
	for _, item := range perms.List() {
		if item.AgentKind != proto.PermissionAgentOpenCode || item.Kind != kind {
			continue
		}
		var payload struct {
			RequestID string `json:"request_id"`
			FormID    string `json:"form_id"`
		}
		if json.Unmarshal(item.ToolInput, &payload) != nil {
			continue
		}
		if kind == proto.PermissionKindPermission && payload.RequestID == rawID {
			return item.ID, true
		}
		if kind == proto.PermissionKindForm && payload.FormID == rawID {
			return item.ID, true
		}
	}
	return "", false
}

func TestOpenCodeBridgePermissionsFormsRepliesAndReconnect(t *testing.T) {
	const secretPass = "super-secret-oc-password-xyz"
	fake := newFakeOpenCodeServer(t, "2.2.6", 34392, secretPass)
	fake.rejectBadForm = true

	stateDir := t.TempDir()
	writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
		URL:      fake.URL(),
		PID:      34392,
		Version:  "2.2.6",
		Password: secretPass,
	})

	var (
		evMu   sync.Mutex
		events []proto.Event
		logBuf bytes.Buffer
	)
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	perms := NewPermissionRegistry(PermissionRegistryOptions{
		Emit: func(name string, data any) (proto.Event, error) {
			b, _ := json.Marshal(data)
			ev := proto.Event{Event: name, Data: b}
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
			return ev, nil
		},
		Logger: logger,
	})
	defer perms.Close()

	bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
		Perms:           perms,
		ServiceStateDir: stateDir,
		SkipPIDCheck:    true,
		SkipUIDCheck:    true,
		RetryBase:       40 * time.Millisecond,
		RetryMax:        200 * time.Millisecond,
		Logger:          logger,
	})
	defer bridge.Stop()

	// Before UpdatePIDs reports a running OpenCode agent, bridge must stay idle.
	if bridge.Running() {
		t.Fatal("bridge must stay idle before an OpenCode agent runs")
	}

	// Start bridge with a known OpenCode client PID.
	bridge.UpdatePIDs([]int{4242})
	waitForCondition(t, 3*time.Second, "SSE connected", func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.sseConnects >= 1
	})

	// 1. Permission asked via SSE -> registered -> answered via Decide (once / always / reject+note).
	fake.addPermission(ocPermissionRequest{
		ID:        "perm_1",
		SessionID: "ses_abc12345",
		Action:    "shell",
		Resources: []string{"git status"},
		Save:      []string{"git *"},
		Message:   "Run git status",
	}, true)

	var perm1ID string
	waitForCondition(t, 2*time.Second, "perm_1 registered", func() bool {
		if id, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_1"); ok {
			perm1ID = id
			return true
		}
		return false
	})

	// Decide with "always" -> verify exact wire value on fake OpenCode server.
	res, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       perm1ID,
		Behavior: proto.PermissionBehaviorAlways,
	})
	if rpcErr != nil || res == nil || !res.OK || res.ResolvedBy != proto.PermissionReasonCorral {
		t.Fatalf("Decide(always): res=%+v err=%v", res, rpcErr)
	}
	fake.mu.Lock()
	if len(fake.replies) != 1 || fake.replies[0].Decision != "always" || fake.replies[0].SessionID != "ses_abc12345" || fake.replies[0].ItemID != "perm_1" {
		t.Fatalf("unexpected fake replies: %+v", fake.replies)
	}
	fake.mu.Unlock()

	// Second decide must return ErrAlreadyResolved.
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       perm1ID,
		Behavior: proto.PermissionBehaviorOnce,
	}); rpcErr == nil || rpcErr.Code != proto.ErrAlreadyResolved {
		t.Fatalf("expected ErrAlreadyResolved on second decide, got %v", rpcErr)
	}

	// Reject with optional note.
	fake.addPermission(ocPermissionRequest{
		ID:        "perm_2",
		SessionID: "ses_abc12345",
		Action:    "edit",
		Resources: []string{"main.go"},
	}, true)
	var perm2ID string
	waitForCondition(t, 2*time.Second, "perm_2 registered", func() bool {
		if id, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_2"); ok {
			perm2ID = id
			return true
		}
		return false
	})
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       perm2ID,
		Behavior: proto.PermissionBehaviorReject,
		Message:  "do not edit main.go",
	}); rpcErr != nil {
		t.Fatalf("Decide(reject): %v", rpcErr)
	}
	fake.mu.Lock()
	lastReply := fake.replies[len(fake.replies)-1]
	fake.mu.Unlock()
	if lastReply.Decision != "reject" || lastReply.Message != "do not edit main.go" {
		t.Fatalf("unexpected reject reply: %+v", lastReply)
	}

	// Release-to-terminal removes an OpenCode external entry cleanly.
	fake.addPermission(ocPermissionRequest{
		ID:        "perm_rel",
		SessionID: "ses_abc12345",
		Action:    "bash",
		Resources: []string{"echo hi"},
	}, true)
	var permRelID string
	waitForCondition(t, 2*time.Second, "perm_rel registered", func() bool {
		if id, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_rel"); ok {
			permRelID = id
			return true
		}
		return false
	})
	if relRes, relErr := perms.Release(proto.PermissionReleaseParams{ID: permRelID}); relErr != nil || relRes == nil || relRes.ResolvedBy != proto.PermissionReasonToTerminal {
		t.Fatalf("Release(opencode): res=%+v err=%v", relRes, relErr)
	}
	fake.settlePermissionElsewhere("perm_rel", "once")

	// 2. Answered elsewhere -> card removed with reason "terminal".
	fake.addPermission(ocPermissionRequest{
		ID:        "perm_3",
		SessionID: "ses_abc12345",
		Action:    "read",
		Resources: []string{"/etc/hosts"},
	}, true)
	waitForCondition(t, 2*time.Second, "perm_3 registered", func() bool {
		_, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_3")
		return ok
	})
	fake.settlePermissionElsewhere("perm_3", "once")
	waitForCondition(t, 2*time.Second, "perm_3 dropped after terminal reply", func() bool {
		_, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_3")
		return !ok
	})

	// 3. Form lifecycle: validation error keeps form pending, valid reply succeeds, cancel works.
	fake.addForm(ocFormInfo{
		ID:        "form_1",
		SessionID: "ses_abc12345",
		Title:     "Configure build",
		Fields:    json.RawMessage(`[{"key":"target","type":"string","required":true}]`),
	}, true)
	var form1ID string
	waitForCondition(t, 2*time.Second, "form_1 registered", func() bool {
		if id, ok := findOCPendingID(perms, proto.PermissionKindForm, "form_1"); ok {
			form1ID = id
			return true
		}
		return false
	})

	// Validation error returns ErrInvalidParams and keeps form pending.
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       form1ID,
		Behavior: proto.PermissionBehaviorAnswer,
		Answer:   json.RawMessage(`{"bad":true}`),
	}); rpcErr == nil || rpcErr.Code != proto.ErrInvalidParams {
		t.Fatalf("expected ErrInvalidParams on bad form reply, got %v", rpcErr)
	}
	if len(perms.List()) != 1 {
		t.Fatalf("form_1 should stay pending after validation error, list=%+v", perms.List())
	}

	// Valid form answer succeeds.
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       form1ID,
		Behavior: proto.PermissionBehaviorAnswer,
		Answer:   json.RawMessage(`{"target":"linux"}`),
	}); rpcErr != nil {
		t.Fatalf("Decide(form answer): %v", rpcErr)
	}
	fake.mu.Lock()
	formReply := fake.replies[len(fake.replies)-1]
	fake.mu.Unlock()
	if formReply.Kind != "form" || formReply.Answer["target"] != "linux" {
		t.Fatalf("unexpected form reply: %+v", formReply)
	}

	// 4. Reconnect with pending items: drop SSE, add new pending perm & form while disconnected, reconnect -> re-listed with fresh IDs!
	fake.addPermission(ocPermissionRequest{
		ID:        "perm_keep",
		SessionID: "ses_reconn01",
		Action:    "shell",
		Resources: []string{"ls"},
	}, true)
	var permKeepOldID string
	waitForCondition(t, 2*time.Second, "perm_keep registered before drop", func() bool {
		if id, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_keep"); ok {
			permKeepOldID = id
			return true
		}
		return false
	})

	// Drop SSE stream and queue a brand-new form while disconnected (no SSE event sent).
	fake.dropAllSSE()
	fake.addForm(ocFormInfo{
		ID:        "form_reconn",
		SessionID: "ses_reconn01",
		Title:     "After reconnect",
		Fields:    json.RawMessage(`[{"key":"ok","type":"boolean"}]`),
	}, false)

	var permKeepNewID string
	waitForCondition(t, 3*time.Second, "bridge reconnected and re-listed both pending items", func() bool {
		pid, hasPerm := findOCPendingID(perms, proto.PermissionKindPermission, "perm_keep")
		_, hasForm := findOCPendingID(perms, proto.PermissionKindForm, "form_reconn")
		if hasPerm && hasForm && pid != permKeepOldID {
			permKeepNewID = pid
			return true
		}
		return false
	})

	// Answering the old pre-disconnect ID must fail with already_resolved (disconnected).
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       permKeepOldID,
		Behavior: proto.PermissionBehaviorOnce,
	}); rpcErr == nil || rpcErr.Code != proto.ErrAlreadyResolved || rpcErr.Message != proto.PermissionReasonDisconnected {
		t.Fatalf("expected disconnected error on stale pre-reconnect ID %s (new=%s), got %+v", permKeepOldID, permKeepNewID, rpcErr)
	}

	// 5. Session deleted drops all requests for that session.
	fake.deleteSession("ses_reconn01")
	waitForCondition(t, 2*time.Second, "session.deleted drops pending items", func() bool {
		return len(perms.List()) == 0
	})

	// 6. When no OpenCode agents remain, bridge stops cleanly.
	bridge.UpdatePIDs(nil)
	if bridge.Running() {
		t.Fatal("expected bridge to stop when UpdatePIDs(nil) is called")
	}
	bridge.Stop()

	// Verify password was never logged.
	if strings.Contains(logBuf.String(), secretPass) {
		t.Fatalf("bridge leaked OpenCode service password in logs: %s", logBuf.String())
	}
}

func TestOpenCodeBridgeVersionGateAndLoopbackValidation(t *testing.T) {
	// 1. Version 1.x must be rejected (screen path stays active).
	t.Run("rejects 1.x", func(t *testing.T) {
		fake := newFakeOpenCodeServer(t, "1.9.2", 1111, "pw")
		stateDir := t.TempDir()
		writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
			URL:      fake.URL(),
			PID:      1111,
			Version:  "1.9.2",
			Password: "pw",
		})
		perms := NewPermissionRegistry(PermissionRegistryOptions{})
		defer perms.Close()
		bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
			Perms:           perms,
			ServiceStateDir: stateDir,
			SkipPIDCheck:    true,
			SkipUIDCheck:    true,
		})
		if _, ok := bridge.discoverService(context.Background()); ok {
			t.Fatal("expected 1.x OpenCode server to fail version gate")
		}
	})

	// 2. Version 2.x without 2.x endpoints (404) must fail probe.
	t.Run("rejects 2.x missing endpoints", func(t *testing.T) {
		fake := newFakeOpenCodeServer(t, "2.2.6", 2222, "pw")
		fake.hideV2List = true
		stateDir := t.TempDir()
		writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
			URL:      fake.URL(),
			PID:      2222,
			Version:  "2.2.6",
			Password: "pw",
		})
		perms := NewPermissionRegistry(PermissionRegistryOptions{})
		defer perms.Close()
		bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
			Perms:           perms,
			ServiceStateDir: stateDir,
			SkipPIDCheck:    true,
			SkipUIDCheck:    true,
		})
		if _, ok := bridge.discoverService(context.Background()); ok {
			t.Fatal("expected 2.x server with 404 endpoints to fail endpoint gate")
		}
	})

	// 3. Loopback-only URL validation rejects remote or non-HTTP URLs.
	t.Run("loopback url gate", func(t *testing.T) {
		for _, bad := range []string{
			"http://10.0.0.5:4096",
			"https://127.0.0.1:4096",
			"http://example.com:4096",
			"http://user:pass@127.0.0.1:4096",
			"file:///etc/passwd",
		} {
			if _, ok := parseLoopbackHTTPURL(bad); ok {
				t.Fatalf("expected %q to be rejected", bad)
			}
		}
		for _, good := range []string{
			"http://127.0.0.1:49374",
			"http://127.0.0.1:49374/prefix",
			"http://[::1]:49374",
			"http://localhost:49374",
		} {
			if _, ok := parseLoopbackHTTPURL(good); !ok {
				t.Fatalf("expected %q to be accepted", good)
			}
		}
	})

	// 4. Version parser checks.
	for _, good := range []string{"2.0.0", "2.2.6", "v2.4.5", "2.10.1-beta.1"} {
		if !isOpenCode2xVersion(good) {
			t.Fatalf("expected %q to match 2.x", good)
		}
	}
	for _, bad := range []string{"", "1.2.3", "0.9.0", "3.0.0", "2.", "2.x", "20.1.0"} {
		if isOpenCode2xVersion(bad) {
			t.Fatalf("expected %q to fail 2.x check", bad)
		}
	}
}

func TestOpenCodeBridgeStaleAnswerRejectedAcrossReconnect(t *testing.T) {
	fake := newFakeOpenCodeServer(t, "2.2.6", 55001, "pw-stale")
	stateDir := t.TempDir()
	writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
		URL:      fake.URL(),
		PID:      55001,
		Version:  "2.2.6",
		Password: "pw-stale",
	})

	perms := NewPermissionRegistry(PermissionRegistryOptions{})
	defer perms.Close()
	bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
		Perms:           perms,
		ServiceStateDir: stateDir,
		SkipPIDCheck:    true,
		SkipUIDCheck:    true,
		RetryBase:       30 * time.Millisecond,
		RetryMax:        120 * time.Millisecond,
	})
	defer bridge.Stop()

	bridge.UpdatePIDs([]int{9911})
	waitForCondition(t, 3*time.Second, "initial SSE connected", func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.sseConnects >= 1
	})

	fake.addPermission(ocPermissionRequest{
		ID:        "perm_reuse",
		SessionID: "ses_stale001",
		Action:    "shell",
		Resources: []string{"echo 1"},
	}, true)

	var req1ID string
	waitForCondition(t, 2*time.Second, "perm_reuse registered on conn 1", func() bool {
		id, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_reuse")
		if ok {
			req1ID = id
		}
		return ok
	})

	// Capture conn 1's externalRespond closure before disconnect.
	perms.mu.Lock()
	ent1 := perms.pending[req1ID]
	if ent1 == nil || ent1.externalRespond == nil {
		perms.mu.Unlock()
		t.Fatal("expected pending externalRespond for req1")
	}
	staleRespond := ent1.externalRespond
	perms.mu.Unlock()

	// Drop SSE so bridge reconnects (conn gen 2) and re-lists perm_reuse.
	fake.dropAllSSE()
	waitForCondition(t, 3*time.Second, "perm_reuse re-registered on conn 2 with new ID", func() bool {
		id, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_reuse")
		return ok && id != req1ID
	})

	// Invoking conn 1's captured respond closure must fail and MUST NOT POST to OpenCode.
	if err := staleRespond(proto.PermissionDecideParams{
		ID:       req1ID,
		Behavior: proto.PermissionBehaviorOnce,
	}); err == nil {
		t.Fatal("expected stale respond closure from conn gen 1 to fail after reconnect")
	}
	fake.mu.Lock()
	nReplies := len(fake.replies)
	fake.mu.Unlock()
	if nReplies != 0 {
		t.Fatalf("stale respond from conn gen 1 sent reply onto conn gen 2: %+v", fake.replies)
	}
}

func TestOpenCodeBridgeSymlinkOutsideStateDirRejected(t *testing.T) {
	fake := newFakeOpenCodeServer(t, "2.2.6", 55002, "pw-sym")
	baseDir := t.TempDir()
	stateDir := filepath.Join(baseDir, "opencode")
	siblingDir := filepath.Join(baseDir, "opencode2")
	outsideDir := filepath.Join(baseDir, "outside")
	insideSub := filepath.Join(stateDir, "nested")
	for _, d := range []string{stateDir, siblingDir, outsideDir, insideSub} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	regBytes, _ := json.Marshal(ocServiceRegistration{
		URL:      fake.URL(),
		PID:      55002,
		Version:  "2.2.6",
		Password: "pw-sym",
	})
	outsideFile := filepath.Join(outsideDir, "real.json")
	siblingFile := filepath.Join(siblingDir, "real.json")
	insideFile := filepath.Join(insideSub, "real.json")
	for _, p := range []string{outsideFile, siblingFile, insideFile} {
		if err := os.WriteFile(p, regBytes, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	perms := NewPermissionRegistry(PermissionRegistryOptions{})
	defer perms.Close()
	bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
		Perms:           perms,
		ServiceStateDir: stateDir,
		SkipPIDCheck:    true,
		SkipUIDCheck:    true,
		Logger:          logger,
	})

	svcLink := filepath.Join(stateDir, "service.json")

	// 1. Symlink escaping outside stateDir -> MUST reject & log.
	if err := os.Symlink(outsideFile, svcLink); err != nil {
		t.Fatal(err)
	}
	if _, ok := bridge.discoverService(context.Background()); ok {
		t.Fatal("expected service.json symlink outside state dir to be rejected")
	}
	if !strings.Contains(logBuf.String(), "outside") {
		t.Fatalf("expected outside rejection logged, got %q", logBuf.String())
	}

	// 2. Symlink targeting sibling prefix directory (opencode2) -> MUST reject.
	_ = os.Remove(svcLink)
	if err := os.Symlink(siblingFile, svcLink); err != nil {
		t.Fatal(err)
	}
	if _, ok := bridge.discoverService(context.Background()); ok {
		t.Fatal("expected service.json symlink to sibling prefix dir (opencode2) to be rejected")
	}

	// 3. Symlink staying strictly inside stateDir -> MUST succeed.
	_ = os.Remove(svcLink)
	if err := os.Symlink(insideFile, svcLink); err != nil {
		t.Fatal(err)
	}
	if ep, ok := bridge.discoverService(context.Background()); !ok || ep == nil || ep.pid != 55002 {
		t.Fatalf("expected symlink inside state dir to succeed, got ep=%+v ok=%v", ep, ok)
	}
}

func TestOpenCodeBridgeHTTPClientLoopbackNoRedirectTimeout(t *testing.T) {
	// 1. Non-loopback host rejected before any network dial.
	cl := newOpenCodeLoopbackClient(500*time.Millisecond, 500*time.Millisecond, 0)
	if _, _, err := cl.doJSON(context.Background(), "http://10.0.0.5:4096", "", "GET", "/api/info", nil, 4096); err == nil {
		t.Fatal("expected non-loopback IP URL to be rejected")
	}
	if _, _, err := cl.doJSON(context.Background(), "https://127.0.0.1:4096", "", "GET", "/api/info", nil, 4096); err == nil {
		t.Fatal("expected https URL to be rejected")
	}

	// 2. Redirects MUST NOT be followed (returns 302 directly without hitting target).
	targetHit := false
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/secret", http.StatusFound)
	}))
	defer redirSrv.Close()

	status, _, err := cl.doJSON(context.Background(), redirSrv.URL, "", "GET", "/api/info", nil, 4096)
	if err != nil {
		t.Fatalf("expected 302 response without following redirect, got err=%v", err)
	}
	if status != http.StatusFound {
		t.Fatalf("expected status 302, got %d", status)
	}
	if targetHit {
		t.Fatal("loopback client followed redirect to target server")
	}

	// 3. Timeout enforced against a wedged server.
	hold := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-hold
	}))
	defer func() {
		close(hold)
		slowSrv.Close()
	}()

	fastCl := newOpenCodeLoopbackClient(120*time.Millisecond, 120*time.Millisecond, 0)
	start := time.Now()
	if _, _, err := fastCl.doJSON(context.Background(), slowSrv.URL, "", "GET", "/api/info", nil, 4096); err == nil {
		t.Fatal("expected timeout error against wedged server")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("expected bounded timeout, took %v", elapsed)
	}
}

func TestOpenCodeBridgeKnownSessionsBoundedAndExactIntValidation(t *testing.T) {
	bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{SkipPIDCheck: true})
	for i := 0; i < ocMaxKnownSessions+50; i++ {
		bridge.rememberSession(fmt.Sprintf("ses_bound%06d", i))
	}
	bridge.mu.Lock()
	n := len(bridge.knownSessions)
	bridge.mu.Unlock()
	if n > ocMaxKnownSessions {
		t.Fatalf("knownSessions grew unbounded: got %d, want <= %d", n, ocMaxKnownSessions)
	}

	// Exact int64 bounds validation (C4b/B9): min=9007199254740993 must reject 9007199254740992 and accept 9007199254740993.
	var fields []ocHostFormField
	if err := json.Unmarshal([]byte(`[
		{"key":"big","type":"integer","required":true,"minimum":9007199254740993},
		{"key":"opt","type":"string","required":false,"options":[{"value":" x ","label":"X"}]}
	]`), &fields); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"big":9007199254740992}`,
		`{"big":9223372036854775808}`,
		`{"big":9007199254740993.5}`,
		`{"big":9007199254740993,"opt":null}`,
		`{"big":9007199254740993,"opt":"x"}`,
		`{"big":9007199254740993,"extra":1}`,
	} {
		if _, err := validateHostOpenCodeFormAnswer(fields, json.RawMessage(bad)); err == nil {
			t.Fatalf("expected %s to be rejected", bad)
		}
	}
	got, err := validateHostOpenCodeFormAnswer(fields, json.RawMessage(`{"big":9007199254740993,"opt":" x "}`))
	if err != nil {
		t.Fatalf("expected exact int64 + spaced option to pass, got %v", err)
	}
	if got["big"] != int64(9007199254740993) || got["opt"] != " x " {
		t.Fatalf("unexpected parsed values: %#v", got)
	}
}
