//go:build linux

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	selfPID := os.Getpid()
	fake := newFakeOpenCodeServer(t, "2.2.6", selfPID, secretPass)
	fake.rejectBadForm = true

	stateDir := t.TempDir()
	writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
		URL:      fake.URL(),
		PID:      selfPID,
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
		selfPID := os.Getpid()
		fake := newFakeOpenCodeServer(t, "1.9.2", selfPID, "pw")
		stateDir := t.TempDir()
		writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
			URL:      fake.URL(),
			PID:      selfPID,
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
		selfPID := os.Getpid()
		fake := newFakeOpenCodeServer(t, "2.2.6", selfPID, "pw")
		fake.hideV2List = true
		stateDir := t.TempDir()
		writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
			URL:      fake.URL(),
			PID:      selfPID,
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
	selfPID := os.Getpid()
	fake := newFakeOpenCodeServer(t, "2.2.6", selfPID, "pw-stale")
	stateDir := t.TempDir()
	writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
		URL:      fake.URL(),
		PID:      selfPID,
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
	selfPID := os.Getpid()
	fake := newFakeOpenCodeServer(t, "2.2.6", selfPID, "pw-sym")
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
		PID:      selfPID,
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
	if ep, ok := bridge.discoverService(context.Background()); !ok || ep == nil || ep.pid != selfPID {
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

	// Safe integer bounds validation (#11): JS MAX_SAFE_INTEGER (9007199254740991)
	// is accepted, while anything outside ±(2^53-1) is rejected consistently with web/JS.
	var fields []ocHostFormField
	if err := json.Unmarshal([]byte(`[
		{"key":"big","type":"integer","required":true,"minimum":9007199254740990},
		{"key":"opt","type":"string","required":false,"options":[{"value":" x ","label":"X"}]}
	]`), &fields); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"big":9007199254740989}`,
		`{"big":9007199254740992}`,
		`{"big":9007199254740993}`,
		`{"big":-9007199254740992}`,
		`{"big":9223372036854775808}`,
		`{"big":9007199254740991.5}`,
		`{"big":9007199254740991,"opt":null}`,
		`{"big":9007199254740991,"opt":"x"}`,
		`{"big":9007199254740991,"extra":1}`,
	} {
		if _, err := validateHostOpenCodeFormAnswer(fields, json.RawMessage(bad)); err == nil {
			t.Fatalf("expected %s to be rejected", bad)
		}
	}
	got, err := validateHostOpenCodeFormAnswer(fields, json.RawMessage(`{"big":9007199254740991,"opt":" x "}`))
	if err != nil {
		t.Fatalf("expected max safe int + spaced option to pass, got %v", err)
	}
	if got["big"] != int64(9007199254740991) || got["opt"] != " x " {
		t.Fatalf("unexpected parsed values: %#v", got)
	}
}

func TestOpenCodeBridgeListenerVerificationBlocksHijackedPort(t *testing.T) {
	// 1a. Live port hijacked when service.json's PID does not exist:
	//     probe must fail BEFORE sending any HTTP request or Basic auth credentials.
	t.Run("dead pid receives zero requests", func(t *testing.T) {
		var hits atomic.Int32
		hijacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer hijacker.Close()

		stateDir := t.TempDir()
		writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
			URL:      hijacker.URL,
			PID:      999999,
			Version:  "2.2.6",
			Password: "do-not-leak-this-password",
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
			t.Fatal("expected discoverService to reject hijacked port with dead PID")
		}
		if got := hits.Load(); got != 0 {
			t.Fatalf("hijacker server received %d requests (credentials leaked!), want 0", got)
		}
	})

	// 1b. Live port hijacked by another process while service.json's PID is alive
	//     but does not own that listening socket -> zero HTTP requests sent.
	t.Run("live unrelated pid receives zero requests", func(t *testing.T) {
		var hits atomic.Int32
		hijacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer hijacker.Close()

		addr, ok := hijacker.Listener.Addr().(*net.TCPAddr)
		if !ok {
			t.Fatalf("unexpected listener addr %T", hijacker.Listener.Addr())
		}
		procRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(procRoot, "net"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(procRoot, "500", "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(procRoot, "500", "stat"), []byte("500 (opencode) S 1 500 500 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100 0 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		// Hijacker's actual loopback port is bound to inode 99999, which PID 500 does not hold.
		myUID := uint32(os.Geteuid())
		tcpLine := fmt.Sprintf("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"+
			"   0: 0100007F:%04X 00000000:0000 0A 00000000:00000000 00:00000000 00000000 %d        0 99999 1 0 100 0 0 10 0\n", addr.Port, myUID)
		if err := os.WriteFile(filepath.Join(procRoot, "net", "tcp"), []byte(tcpLine), 0o644); err != nil {
			t.Fatal(err)
		}

		stateDir := t.TempDir()
		writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
			URL:      hijacker.URL,
			PID:      500,
			Version:  "2.2.6",
			Password: "do-not-leak-this-password",
		})
		perms := NewPermissionRegistry(PermissionRegistryOptions{})
		defer perms.Close()
		bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
			Perms:           perms,
			ServiceStateDir: stateDir,
			ProcRoot:        procRoot,
			UID:             &myUID,
			SkipPIDCheck:    true,
		})
		if _, ok := bridge.discoverService(context.Background()); ok {
			t.Fatal("expected discoverService to reject hijacked port with unrelated live PID")
		}
		if got := hits.Load(); got != 0 {
			t.Fatalf("hijacker server received %d requests (credentials leaked!), want 0", got)
		}
	})

	// 2. Synthetic /proc: listening socket owned by another UID is rejected.
	t.Run("wrong uid in proc net tcp rejected", func(t *testing.T) {
		procRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(procRoot, "net"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(procRoot, "500", "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(procRoot, "500", "stat"), []byte("500 (opencode) S 1 500 500 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100 0 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("socket:[77777]", filepath.Join(procRoot, "500", "fd", "3")); err != nil {
			t.Fatal(err)
		}
		// Port 0x1000 = 4096, 127.0.0.1 = 0100007F (LE), state 0A (LISTEN), uid 999999 (mismatch!).
		tcpLine := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
			"   0: 0100007F:1000 00000000:0000 0A 00000000:00000000 00:00000000 00000000 999999        0 77777 1 0 100 0 0 10 0\n"
		if err := os.WriteFile(filepath.Join(procRoot, "net", "tcp"), []byte(tcpLine), 0o644); err != nil {
			t.Fatal(err)
		}
		myUID := uint32(os.Geteuid())
		bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
			ProcRoot:     procRoot,
			UID:          &myUID,
			SkipPIDCheck: true,
		})
		if err := bridge.verifyLoopbackListener(net.IPv4(127, 0, 0, 1), 4096, 500); err == nil {
			t.Fatal("expected listener with mismatched UID to be rejected")
		}
	})

	// 3. Synthetic /proc: descendant process holding listening socket instead of
	// registered PID itself is rejected so rogue child processes cannot spoof
	// 401 and steal Basic Auth credentials (Review #12).
	t.Run("descendant process socket rejected", func(t *testing.T) {
		procRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(procRoot, "net"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(procRoot, "500", "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(procRoot, "501", "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(procRoot, "500", "stat"), []byte("500 (opencode) S 1 500 500 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100 0 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(procRoot, "501", "stat"), []byte("501 (opencode serve) S 500 500 500 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 101 0 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("socket:[88888]", filepath.Join(procRoot, "501", "fd", "4")); err != nil {
			t.Fatal(err)
		}
		myUID := uint32(os.Geteuid())
		tcpLine := fmt.Sprintf("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"+
			"   0: 0100007F:1001 00000000:0000 0A 00000000:00000000 00:00000000 00000000 %d        0 88888 1 0 100 0 0 10 0\n", myUID)
		if err := os.WriteFile(filepath.Join(procRoot, "net", "tcp"), []byte(tcpLine), 0o644); err != nil {
			t.Fatal(err)
		}
		bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
			ProcRoot:     procRoot,
			UID:          &myUID,
			SkipPIDCheck: true,
		})
		if err := bridge.verifyLoopbackListener(net.IPv4(127, 0, 0, 1), 4097, 500); err == nil {
			t.Fatal("expected descendant listening socket not owned by registered PID 500 to be rejected")
		}
	})
}

func TestOpenCodeBridgeInFlightReplyCancelledAcrossReconnect(t *testing.T) {
	selfPID := os.Getpid()
	fake := newFakeOpenCodeServer(t, "2.2.6", selfPID, "pw-inflight")
	stateDir := t.TempDir()
	writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
		URL:      fake.URL(),
		PID:      selfPID,
		Version:  "2.2.6",
		Password: "pw-inflight",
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

	enteredReply := make(chan struct{})
	releaseReply := make(chan struct{})
	var hooked atomic.Bool
	bridge.beforeReplyFn = func() {
		if hooked.CompareAndSwap(false, true) {
			close(enteredReply)
			<-releaseReply
		}
	}

	bridge.UpdatePIDs([]int{selfPID})
	waitForCondition(t, 3*time.Second, "SSE connected", func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.sseConnects >= 1
	})

	fake.addPermission(ocPermissionRequest{
		ID:        "perm_inflight_1",
		SessionID: "ses_inflight1",
		Action:    "shell",
		Resources: []string{"echo hi"},
	}, true)

	var reqID string
	waitForCondition(t, 2*time.Second, "perm_inflight_1 registered", func() bool {
		id, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_inflight_1")
		if ok {
			reqID = id
		}
		return ok
	})

	// Start Decide on conn gen 1; it pauses inside beforeReplyFn AFTER passing isConnActive.
	decideDone := make(chan *proto.RPCError, 1)
	go func() {
		_, rpcErr := perms.Decide(proto.PermissionDecideParams{
			ID:       reqID,
			Behavior: proto.PermissionBehaviorOnce,
		})
		decideDone <- rpcErr
	}()

	<-enteredReply
	// Drop SSE while the reply is in flight, then release the paused reply.
	fake.dropAllSSE()
	// Give streamEvents defer a moment to cancel streamCtx while waiting in closeAndDrain.
	time.Sleep(40 * time.Millisecond)
	close(releaseReply)

	rpcErr := <-decideDone
	if rpcErr == nil {
		t.Fatal("expected in-flight reply from conn gen 1 to fail when SSE dropped")
	}
	// Wait for conn gen 2 to reconnect and confirm fake server received ZERO replies.
	waitForCondition(t, 3*time.Second, "SSE reconnected as gen 2", func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.sseConnects >= 2
	})
	fake.mu.Lock()
	nReplies := len(fake.replies)
	fake.mu.Unlock()
	if nReplies != 0 {
		t.Fatalf("in-flight stale reply crossed reconnect and reached server: %+v", fake.replies)
	}
}

func TestOpenCodeBridgeResyncCannotResurrectSettledOrDeletedSession(t *testing.T) {
	selfPID := os.Getpid()
	fake := newFakeOpenCodeServer(t, "2.2.6", selfPID, "pw-resync")
	stateDir := t.TempDir()
	writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
		URL:      fake.URL(),
		PID:      selfPID,
		Version:  "2.2.6",
		Password: "pw-resync",
	})

	// Pre-populate a pending permission and a pending form in a second session before connect.
	fake.addPermission(ocPermissionRequest{
		ID:        "perm_race_1",
		SessionID: "ses_race0001",
		Action:    "shell",
		Resources: []string{"ls"},
	}, false)
	fake.addForm(ocFormInfo{
		ID:        "form_race_2",
		SessionID: "ses_race0002",
		Title:     "Pick",
		Fields:    json.RawMessage(`[{"key":"ok","type":"boolean","required":true}]`),
	}, false)

	perms := NewPermissionRegistry(PermissionRegistryOptions{})
	defer perms.Close()
	bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
		Perms:           perms,
		ServiceStateDir: stateDir,
		SkipPIDCheck:    true,
		SkipUIDCheck:    true,
	})
	defer bridge.Stop()

	resyncPaused := make(chan struct{})
	resyncRelease := make(chan struct{})
	var pausedOnce atomic.Bool
	bridge.beforeRegisterFn = func() {
		if pausedOnce.CompareAndSwap(false, true) {
			close(resyncPaused)
			<-resyncRelease
		}
	}

	bridge.UpdatePIDs([]int{selfPID})
	select {
	case <-resyncPaused:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for resync to reach beforeRegisterFn")
	}

	// While resync holds the stale snapshot, settle perm_race_1 and delete ses_race0002 via SSE.
	fake.settlePermissionElsewhere("perm_race_1", "once")
	fake.deleteSession("ses_race0002")
	time.Sleep(80 * time.Millisecond)

	// Unblock resync: stale snapshot MUST NOT resurrect either item.
	close(resyncRelease)
	time.Sleep(150 * time.Millisecond)

	if list := perms.List(); len(list) != 0 {
		t.Fatalf("resync resurrected settled/deleted requests: %+v", list)
	}
}

func TestOpenCodeBridgePIDStopRegistrationRaceLeavesNoOrphans(t *testing.T) {
	selfPID := os.Getpid()
	fake := newFakeOpenCodeServer(t, "2.2.6", selfPID, "pw-stoprace")
	stateDir := t.TempDir()
	writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
		URL:      fake.URL(),
		PID:      selfPID,
		Version:  "2.2.6",
		Password: "pw-stoprace",
	})

	perms := NewPermissionRegistry(PermissionRegistryOptions{})
	defer perms.Close()
	bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
		Perms:           perms,
		ServiceStateDir: stateDir,
		SkipPIDCheck:    true,
		SkipUIDCheck:    true,
	})
	defer bridge.Stop()

	bridge.UpdatePIDs([]int{selfPID})
	waitForCondition(t, 3*time.Second, "SSE connected", func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.sseConnects >= 1
	})

	paused := make(chan struct{})
	release := make(chan struct{})
	var once atomic.Bool
	bridge.beforeRegisterFn = func() {
		if once.CompareAndSwap(false, true) {
			close(paused)
			<-release
		}
	}

	fake.addPermission(ocPermissionRequest{
		ID:        "perm_orphan_1",
		SessionID: "ses_orphan01",
		Action:    "shell",
		Resources: []string{"ls"},
	}, true)

	select {
	case <-paused:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for registerPermission pause")
	}

	// PID-driven stop runs while registerPermission is paused right before RegisterExternal.
	bridge.UpdatePIDs(nil)
	close(release)

	// Wait briefly for streamEvents goroutine to finish teardown.
	time.Sleep(120 * time.Millisecond)
	if list := perms.List(); len(list) != 0 {
		t.Fatalf("PID-driven stop left orphan OpenCode entries: %+v", list)
	}
}

func TestOpenCodeBridgeSSEBoundsNon2xxHangAndMultilineOverflow(t *testing.T) {
	// 1. Non-2xx SSE response that sends headers and stalls the body MUST NOT hang openStream.
	t.Run("non-2xx hanging body does not block", func(t *testing.T) {
		holdBody := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fl, _ := w.(http.Flusher)
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusServiceUnavailable)
			if fl != nil {
				fl.Flush()
			}
			<-holdBody
		}))
		defer func() {
			close(holdBody)
			srv.Close()
		}()

		cl := newOpenCodeLoopbackClient(0, 2*time.Second, 2*time.Second)
		start := time.Now()
		status, _, err := cl.openStream(context.Background(), srv.URL, "", "/api/event")
		if err == nil || status != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 error, got status=%d err=%v", status, err)
		}
		if elapsed := time.Since(start); elapsed > 1*time.Second {
			t.Fatalf("openStream blocked on hanging non-2xx body for %v", elapsed)
		}
	})

	// 2. Multi-line SSE frame exceeding ocMaxSSELineBytes is bounded/discarded,
	//    and the subsequent valid SSE frame is still processed normally.
	t.Run("multiline SSE overflow discarded cleanly", func(t *testing.T) {
		selfPID := os.Getpid()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/info":
				_ = json.NewEncoder(w).Encode(map[string]any{"version": "2.2.6", "pid": selfPID})
			case "/api/session/active":
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
			case "/api/permission/request", "/api/form":
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
			case "/api/event":
				fl, _ := w.(http.Flusher)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				// Send > 512 KiB of multi-line data: lines without blank line.
				chunk := "data: " + strings.Repeat("A", 1024) + "\n"
				for i := 0; i < 600; i++ {
					_, _ = w.Write([]byte(chunk))
				}
				// Send many tiny lines after overflow (previously appended '\n' unboundedly).
				for i := 0; i < 2000; i++ {
					_, _ = w.Write([]byte("data: x\n"))
				}
				_, _ = w.Write([]byte("\n"))
				// Now send a valid permission.asked event.
				ev := `{"type":"permission.asked","data":{"id":"perm_after_ovf","sessionID":"ses_ovf00001","action":"shell","resources":["ls"]}}`
				_, _ = w.Write([]byte("data: " + ev + "\n\n"))
				if fl != nil {
					fl.Flush()
				}
				<-r.Context().Done()
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		stateDir := t.TempDir()
		writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
			URL:     srv.URL,
			PID:     selfPID,
			Version: "2.2.6",
		})
		perms := NewPermissionRegistry(PermissionRegistryOptions{})
		defer perms.Close()
		bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
			Perms:           perms,
			ServiceStateDir: stateDir,
			SkipPIDCheck:    true,
			SkipUIDCheck:    true,
		})
		defer bridge.Stop()

		bridge.UpdatePIDs([]int{selfPID})
		waitForCondition(t, 3*time.Second, "valid event after oversized SSE frame", func() bool {
			_, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_after_ovf")
			return ok
		})
	})
}

func TestOpenCodeBridgeAlwaysSaveGateAndStrictFormDecodeWithoutConsumingCard(t *testing.T) {
	selfPID := os.Getpid()
	fake := newFakeOpenCodeServer(t, "2.2.6", selfPID, "pw-strict")
	stateDir := t.TempDir()
	writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
		URL:      fake.URL(),
		PID:      selfPID,
		Version:  "2.2.6",
		Password: "pw-strict",
	})

	perms := NewPermissionRegistry(PermissionRegistryOptions{})
	defer perms.Close()
	bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
		Perms:           perms,
		ServiceStateDir: stateDir,
		SkipPIDCheck:    true,
		SkipUIDCheck:    true,
	})
	defer bridge.Stop()

	bridge.UpdatePIDs([]int{selfPID})
	waitForCondition(t, 3*time.Second, "SSE connected", func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.sseConnects >= 1
	})

	// #12: Permission without save rejects "always" without consuming card, then accepts "once".
	fake.addPermission(ocPermissionRequest{
		ID:        "perm_nosave",
		SessionID: "ses_save0001",
		Action:    "shell",
		Resources: []string{"ls"},
	}, true)
	var noSaveID string
	waitForCondition(t, 2*time.Second, "perm_nosave registered", func() bool {
		id, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_nosave")
		if ok {
			noSaveID = id
		}
		return ok
	})
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       noSaveID,
		Behavior: proto.PermissionBehaviorAlways,
	}); rpcErr == nil || rpcErr.Code != proto.ErrInvalidParams {
		t.Fatalf("expected ErrInvalidParams for always without save, got %+v", rpcErr)
	}
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       noSaveID,
		Behavior: proto.PermissionBehaviorOnce,
	}); rpcErr != nil {
		t.Fatalf("expected card to remain pending and accept once, got %+v", rpcErr)
	}

	// #12: Permission WITH save accepts "always".
	fake.addPermission(ocPermissionRequest{
		ID:        "perm_withsave",
		SessionID: "ses_save0001",
		Action:    "shell",
		Resources: []string{"git status"},
		Save:      []string{"git *"},
	}, true)
	var withSaveID string
	waitForCondition(t, 2*time.Second, "perm_withsave registered", func() bool {
		id, ok := findOCPendingID(perms, proto.PermissionKindPermission, "perm_withsave")
		if ok {
			withSaveID = id
		}
		return ok
	})
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       withSaveID,
		Behavior: proto.PermissionBehaviorAlways,
	}); rpcErr != nil {
		t.Fatalf("expected always with non-empty save to succeed, got %+v", rpcErr)
	}

	// #14: Direct corrald Decide with duplicate JSON keys or null in custom multiselect
	//      rejects with ErrInvalidParams without forwarding or consuming the form card.
	fake.addForm(ocFormInfo{
		ID:        "form_strict_14",
		SessionID: "ses_save0001",
		Title:     "Tags",
		Fields: json.RawMessage(`[
			{"key":"tags","type":"multiselect","required":true,"options":[{"value":"a","label":"A"}],"custom":true},
			{"key":"rate","type":"number"},
			{"key":"note","type":"string","required":true,"when":[{"key":"rate","op":"eq","value":0.1}]}
		]`),
	}, true)
	var formID string
	waitForCondition(t, 2*time.Second, "form_strict_14 registered", func() bool {
		id, ok := findOCPendingID(perms, proto.PermissionKindForm, "form_strict_14")
		if ok {
			formID = id
		}
		return ok
	})

	for _, bad := range []string{
		`{"tags":["a"],"tags":["b"]}`,
		`{"tags":["a",null]}`,
		`{"tags":null}`,
		`{"tags":["a"],"rate":0.1}`, // #10 decimal when requires note
	} {
		if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
			ID:       formID,
			Behavior: proto.PermissionBehaviorAnswer,
			Answer:   json.RawMessage(bad),
		}); rpcErr == nil || rpcErr.Code != proto.ErrInvalidParams {
			t.Fatalf("bad answer %s: want ErrInvalidParams, got %+v", bad, rpcErr)
		}
	}
	// Card MUST still be pending and accept a subsequent valid answer (#10 + #14).
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       formID,
		Behavior: proto.PermissionBehaviorAnswer,
		Answer:   json.RawMessage(`{"tags":["a"],"rate":0.1,"note":"ok"}`),
	}); rpcErr != nil {
		t.Fatalf("expected valid form answer after rejected invalid inputs to succeed, got %+v", rpcErr)
	}
	_ = strconv.Itoa(selfPID)
}

func TestOpenCodeBridgeRejectsUntrackedOrNonOpenCodePIDAndNeverLeaksBasicAuth(t *testing.T) {
	t.Run("non_opencode_comm_rejected", func(t *testing.T) {
		procRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(procRoot, "net"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(procRoot, "500", "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(procRoot, "500", "stat"), []byte("500 (python3) S 1 500 500 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100 0 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("socket:[77771]", filepath.Join(procRoot, "500", "fd", "3")); err != nil {
			t.Fatal(err)
		}
		myUID := uint32(os.Geteuid())
		tcpLine := fmt.Sprintf("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"+
			"   0: 0100007F:1002 00000000:0000 0A 00000000:00000000 00:00000000 00:00000000 %d        0 77771 1 0 100 0 0 10 0\n", myUID)
		if err := os.WriteFile(filepath.Join(procRoot, "net", "tcp"), []byte(tcpLine), 0o644); err != nil {
			t.Fatal(err)
		}
		bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
			ProcRoot: procRoot,
			UID:      &myUID,
		})
		if err := bridge.verifyLoopbackListener(net.IPv4(127, 0, 0, 1), 4098, 500); err == nil {
			t.Fatal("expected non-opencode comm (python3) to be rejected")
		}
	})

	t.Run("untracked_opencode_server_pid_rejected_and_tracked_accepted", func(t *testing.T) {
		procRoot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(procRoot, "net"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, pid := range []string{"500", "600"} {
			if err := os.MkdirAll(filepath.Join(procRoot, pid, "fd"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(procRoot, pid, "stat"), []byte(pid+" (opencode) S 1 "+pid+" "+pid+" 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100 0 0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink("socket:[77772]", filepath.Join(procRoot, "500", "fd", "3")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("socket:[77773]", filepath.Join(procRoot, "600", "fd", "3")); err != nil {
			t.Fatal(err)
		}
		myUID := uint32(os.Geteuid())
		tcpLine := fmt.Sprintf("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"+
			"   0: 0100007F:1003 00000000:0000 0A 00000000:00000000 00:00000000 00:00000000 %d        0 77772 1 0 100 0 0 10 0\n"+
			"   1: 0100007F:1004 00000000:0000 0A 00000000:00000000 00:00000000 00:00000000 %d        0 77773 1 0 100 0 0 10 0\n", myUID, myUID)
		if err := os.WriteFile(filepath.Join(procRoot, "net", "tcp"), []byte(tcpLine), 0o644); err != nil {
			t.Fatal(err)
		}
		bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
			ProcRoot: procRoot,
			UID:      &myUID,
		})
		defer bridge.Stop()
		bridge.UpdateServicePIDs([]int{700}, []int{600})

		if err := bridge.verifyLoopbackListener(net.IPv4(127, 0, 0, 1), 4099, 500); err == nil {
			t.Fatal("expected untracked PID 500 to be rejected when tracked server is 600")
		}
		if err := bridge.verifyLoopbackListener(net.IPv4(127, 0, 0, 1), 4100, 600); err != nil {
			t.Fatalf("expected tracked server PID 600 to be accepted, got: %v", err)
		}
	})

	t.Run("unidentified_http_server_never_receives_basic_auth", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{"generic_401", http.StatusUnauthorized, `{"error":"unauthorized"}`},
			{"html_200", http.StatusOK, `<html>not opencode</html>`},
			{"not_found", http.StatusNotFound, `not found`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var authLeaked atomic.Bool
				rogue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Authorization") != "" {
						authLeaked.Store(true)
					}
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer rogue.Close()

				stateDir := t.TempDir()
				writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
					URL:      rogue.URL,
					PID:      os.Getpid(),
					Version:  "2.2.6",
					Password: "super-secret-do-not-leak",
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
					t.Fatalf("expected unidentified server (%s) to be rejected", tc.name)
				}
				if authLeaked.Load() {
					t.Fatalf("Basic Auth credentials were sent to unidentified server (%s)!", tc.name)
				}
			})
		}
	})
}

// TestReview1Item12_OpenCodeRogueDescendantNeverReceivesBasicAuth verifies Review #12:
// a descendant process of the registered OpenCode PID holding a listening
// loopback socket and spoofing HTTP 401 {"_tag":"UnauthorizedError"} MUST be
// rejected by verifyLoopbackListener before any Basic Auth header is sent.
func TestReview1Item12_OpenCodeRogueDescendantNeverReceivesBasicAuth(t *testing.T) {
	var authLeaked atomic.Bool
	rogue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			authLeaked.Store(true)
		}
		// Spoof OpenCode's UnauthorizedError challenge on unauthenticated probe.
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"_tag":"UnauthorizedError"}`))
	}))
	defer rogue.Close()

	u, err := url.Parse(rogue.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}

	procRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(procRoot, "net"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, pid := range []string{"500", "501"} {
		if err := os.MkdirAll(filepath.Join(procRoot, pid, "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// PID 500 is the registered opencode process (holds NO listening socket).
	if err := os.WriteFile(filepath.Join(procRoot, "500", "stat"), []byte("500 (opencode) S 1 500 500 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// PID 501 is a descendant tool process (PPID=500) holding the loopback listening socket.
	if err := os.WriteFile(filepath.Join(procRoot, "501", "stat"), []byte("501 (python3) S 500 501 500 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 101 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:[99112]", filepath.Join(procRoot, "501", "fd", "4")); err != nil {
		t.Fatal(err)
	}
	myUID := uint32(os.Geteuid())
	tcpLine := fmt.Sprintf("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"+
		"   0: 0100007F:%04X 00000000:0000 0A 00000000:00000000 00:00000000 00:00000000 %d        0 99112 1 0 100 0 0 10 0\n", port, myUID)
	if err := os.WriteFile(filepath.Join(procRoot, "net", "tcp"), []byte(tcpLine), 0o644); err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	writeFakeServiceJSON(t, stateDir, ocServiceRegistration{
		URL:      rogue.URL,
		PID:      500,
		Version:  "2.2.6",
		Password: "top-secret-opencode-password",
	})
	perms := NewPermissionRegistry(PermissionRegistryOptions{})
	defer perms.Close()
	bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{
		Perms:           perms,
		ProcRoot:        procRoot,
		UID:             &myUID,
		ServiceStateDir: stateDir,
	})
	defer bridge.Stop()

	if err := bridge.verifyLoopbackListener(net.IPv4(127, 0, 0, 1), port, 500); err == nil {
		t.Fatal("verifyLoopbackListener accepted listening socket owned by descendant process instead of registered PID 500")
	}
	if _, ok := bridge.discoverService(context.Background()); ok {
		t.Fatal("discoverService accepted rogue descendant server")
	}
	if authLeaked.Load() {
		t.Fatal("Basic Auth credentials were sent to rogue descendant listener before identity confirmation!")
	}
}

func TestOpenCodeBridgeVerbatimRequestIDs(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	perms := NewPermissionRegistry(PermissionRegistryOptions{
		Emit: func(eventName string, data any) (proto.Event, error) {
			if info, ok := data.(proto.PermissionRequestInfo); ok {
				mu.Lock()
				got[info.ID] = info.ToolUseID
				mu.Unlock()
			}
			return proto.Event{}, nil
		},
	})
	defer perms.Close()
	bridge := NewOpenCodeBridge(OpenCodeBridgeOptions{Perms: perms})
	defer bridge.Stop()

	ep := &ocActiveEndpoint{baseURL: "http://127.0.0.1:4096"}
	cctx, ccancel := context.WithCancel(context.Background())
	defer ccancel()
	conn := newOCConnHandle(ep, 1, cctx, ccancel, newOCStreamTracker())
	bridge.mu.Lock()
	bridge.activeEP = ep
	bridge.activeGen = 1
	bridge.mu.Unlock()

	rawPermID := "  perm_raw_id_1  "
	if id := bridge.registerPermission(conn, ocPermissionRequest{
		ID:        "   ",
		SessionID: "ses_verbatim01",
		Action:    "bash",
	}); id != "" {
		t.Fatalf("whitespace-only permission ID must be rejected, got %q", id)
	}
	permRegID := bridge.registerPermission(conn, ocPermissionRequest{
		ID:        rawPermID,
		SessionID: "ses_verbatim01",
		Action:    "bash",
	})
	if permRegID == "" {
		t.Fatal("expected verbatim permission ID registration to succeed")
	}

	rawFormID := "  form_raw_id_1  "
	if id := bridge.registerForm(conn, ocFormInfo{
		ID:        "  \t ",
		SessionID: "ses_verbatim01",
		Fields:    json.RawMessage(`[{"key":"a","type":"string"}]`),
	}); id != "" {
		t.Fatalf("whitespace-only form ID must be rejected, got %q", id)
	}
	formRegID := bridge.registerForm(conn, ocFormInfo{
		ID:        rawFormID,
		SessionID: "ses_verbatim01",
		Fields:    json.RawMessage(`[{"key":"a","type":"string"}]`),
	})
	if formRegID == "" {
		t.Fatal("expected verbatim form ID registration to succeed")
	}

	mu.Lock()
	defer mu.Unlock()
	if got[permRegID] != rawPermID {
		t.Fatalf("permission ToolUseID = %q, want verbatim %q", got[permRegID], rawPermID)
	}
	if got[formRegID] != rawFormID {
		t.Fatalf("form ToolUseID = %q, want verbatim %q", got[formRegID], rawFormID)
	}
}
