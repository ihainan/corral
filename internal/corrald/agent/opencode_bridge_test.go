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

func (f *fakeOpenCodeServer) settleFormElsewhere(formID string, cancelled bool) {
	f.mu.Lock()
	form, ok := f.forms[formID]
	delete(f.forms, formID)
	f.mu.Unlock()
	if !ok {
		return
	}
	if cancelled {
		f.broadcastSSE("form.cancelled", map[string]any{
			"id":        form.ID,
			"sessionID": form.SessionID,
		})
	} else {
		f.broadcastSSE("form.replied", map[string]any{
			"id":        form.ID,
			"sessionID": form.SessionID,
			"answer":    map[string]any{},
		})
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

	// 1. Permission asked via SSE -> registered -> answered via DecideCtx (once / always / reject+note).
	fake.addPermission(ocPermissionRequest{
		ID:        "perm_1",
		SessionID: "ses_abc12345",
		Action:    "shell",
		Resources: []string{"git status"},
		Save:      []string{"git *"},
		Message:   "Run git status",
	}, true)

	waitForCondition(t, 2*time.Second, "perm_1 registered", func() bool {
		for _, item := range perms.List() {
			if item.ID == "oc:perm:perm_1" && item.AgentKind == proto.PermissionAgentOpenCode && item.SessionID == "ses_abc12345" {
				return true
			}
		}
		return false
	})

	// Release is not supported for OpenCode bridge entries.
	if _, rpcErr := perms.Release(proto.PermissionReleaseParams{ID: "oc:perm:perm_1"}); rpcErr == nil || rpcErr.Code != proto.ErrNotSupported {
		t.Fatalf("expected ErrNotSupported on Release for OpenCode, got %v", rpcErr)
	}

	// Decide with "always" -> verify exact wire value on fake OpenCode server.
	res, rpcErr := perms.DecideCtx(context.Background(), proto.PermissionDecideParams{
		ID:       "oc:perm:perm_1",
		Behavior: proto.PermissionBehaviorAlways,
	})
	if rpcErr != nil || res == nil || !res.OK || res.ResolvedBy != proto.PermissionReasonCorral {
		t.Fatalf("DecideCtx(always): res=%+v err=%v", res, rpcErr)
	}
	fake.mu.Lock()
	if len(fake.replies) != 1 || fake.replies[0].Decision != "always" || fake.replies[0].SessionID != "ses_abc12345" || fake.replies[0].ItemID != "perm_1" {
		t.Fatalf("unexpected fake replies: %+v", fake.replies)
	}
	fake.mu.Unlock()

	// Second decide must return ErrAlreadyResolved.
	if _, rpcErr := perms.DecideCtx(context.Background(), proto.PermissionDecideParams{
		ID:       "oc:perm:perm_1",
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
	waitForCondition(t, 2*time.Second, "perm_2 registered", func() bool {
		for _, item := range perms.List() {
			if item.ID == "oc:perm:perm_2" {
				return true
			}
		}
		return false
	})
	if _, rpcErr := perms.DecideCtx(context.Background(), proto.PermissionDecideParams{
		ID:       "oc:perm:perm_2",
		Behavior: proto.PermissionBehaviorReject,
		Message:  "do not edit main.go",
	}); rpcErr != nil {
		t.Fatalf("DecideCtx(reject): %v", rpcErr)
	}
	fake.mu.Lock()
	lastReply := fake.replies[len(fake.replies)-1]
	fake.mu.Unlock()
	if lastReply.Decision != "reject" || lastReply.Message != "do not edit main.go" {
		t.Fatalf("unexpected reject reply: %+v", lastReply)
	}

	// 2. Answered elsewhere -> card removed with reason "terminal".
	fake.addPermission(ocPermissionRequest{
		ID:        "perm_3",
		SessionID: "ses_abc12345",
		Action:    "read",
		Resources: []string{"/etc/hosts"},
	}, true)
	waitForCondition(t, 2*time.Second, "perm_3 registered", func() bool {
		for _, item := range perms.List() {
			if item.ID == "oc:perm:perm_3" {
				return true
			}
		}
		return false
	})
	fake.settlePermissionElsewhere("perm_3", "once")
	waitForCondition(t, 2*time.Second, "perm_3 dropped after terminal reply", func() bool {
		for _, item := range perms.List() {
			if item.ID == "oc:perm:perm_3" {
				return false
			}
		}
		return true
	})

	// 3. Form lifecycle: validation error keeps form pending, valid reply succeeds, cancel works.
	fake.addForm(ocFormInfo{
		ID:        "form_1",
		SessionID: "ses_abc12345",
		Title:     "Configure build",
		Fields:    json.RawMessage(`[{"key":"target","type":"string","required":true}]`),
	}, true)
	waitForCondition(t, 2*time.Second, "form_1 registered", func() bool {
		for _, item := range perms.List() {
			if item.ID == "oc:form:form_1" && item.Kind == proto.PermissionKindForm {
				return true
			}
		}
		return false
	})

	// Validation error from OpenCode (400) returns ErrInvalidParams and keeps form pending.
	if _, rpcErr := perms.DecideCtx(context.Background(), proto.PermissionDecideParams{
		ID:       "oc:form:form_1",
		Behavior: proto.PermissionBehaviorAnswer,
		Answer:   json.RawMessage(`{"bad":true}`),
	}); rpcErr == nil || rpcErr.Code != proto.ErrInvalidParams {
		t.Fatalf("expected ErrInvalidParams on 400 form reply, got %v", rpcErr)
	}
	if len(perms.List()) != 1 {
		t.Fatalf("form_1 should stay pending after 400 validation error, list=%+v", perms.List())
	}

	// Valid form answer succeeds.
	if _, rpcErr := perms.DecideCtx(context.Background(), proto.PermissionDecideParams{
		ID:       "oc:form:form_1",
		Behavior: proto.PermissionBehaviorAnswer,
		Answer:   json.RawMessage(`{"target":"linux"}`),
	}); rpcErr != nil {
		t.Fatalf("DecideCtx(form answer): %v", rpcErr)
	}
	fake.mu.Lock()
	formReply := fake.replies[len(fake.replies)-1]
	fake.mu.Unlock()
	if formReply.Kind != "form" || formReply.Answer["target"] != "linux" {
		t.Fatalf("unexpected form reply: %+v", formReply)
	}

	// 4. Reconnect with pending items: drop SSE, add new pending perm & form while disconnected, reconnect -> re-listed!
	fake.addPermission(ocPermissionRequest{
		ID:        "perm_keep",
		SessionID: "ses_reconn01",
		Action:    "shell",
		Resources: []string{"ls"},
	}, true)
	waitForCondition(t, 2*time.Second, "perm_keep registered before drop", func() bool {
		for _, item := range perms.List() {
			if item.ID == "oc:perm:perm_keep" {
				return true
			}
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

	waitForCondition(t, 3*time.Second, "bridge reconnected and re-listed both pending items", func() bool {
		var hasPerm, hasForm bool
		for _, item := range perms.List() {
			if item.ID == "oc:perm:perm_keep" {
				hasPerm = true
			}
			if item.ID == "oc:form:form_reconn" {
				hasForm = true
			}
		}
		return hasPerm && hasForm
	})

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
