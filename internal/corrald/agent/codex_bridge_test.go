//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/ihainan/corral/internal/corrald/proto"
)

// fakeCodexAppServer implements a test Codex app-server daemon over WebSocket
// on a Unix domain socket.
type fakeCodexAppServer struct {
	t        *testing.T
	sockPath string
	ln       net.Listener
	srv      *http.Server

	mu                   sync.Mutex
	userAgent            string
	rejectOptOut         bool
	resumeErrThreads     map[string]bool
	resumeTurnsByThread  map[string][]map[string]any
	replayByThread       map[string][]map[string]any
	conns                map[*websocket.Conn]struct{}
	dialCount            int
	initParams           []map[string]any
	resumedThreads       []string
	unsubscribedThreads  []string
	clientResponses      []map[string]any
	clientResponseNotify chan map[string]any
	unsubNotify          chan string
	closeNotify          chan struct{}
}

func startFakeCodexAppServer(t *testing.T, userAgent string) *fakeCodexAppServer {
	t.Helper()
	// Keep unix socket path short (< 108 bytes).
	dir, err := os.MkdirTemp(os.TempDir(), "cxas-")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return startFakeCodexAppServerAt(t, filepath.Join(dir, "app.sock"), userAgent)
}

func startFakeCodexAppServerAt(t *testing.T, sockPath, userAgent string) *fakeCodexAppServer {
	t.Helper()
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sockPath, err)
	}

	fs := &fakeCodexAppServer{
		t:                    t,
		sockPath:             sockPath,
		ln:                   ln,
		userAgent:            userAgent,
		resumeErrThreads:     make(map[string]bool),
		resumeTurnsByThread:  make(map[string][]map[string]any),
		replayByThread:       make(map[string][]map[string]any),
		conns:                make(map[*websocket.Conn]struct{}),
		clientResponseNotify: make(chan map[string]any, 32),
		unsubNotify:          make(chan string, 16),
		closeNotify:          make(chan struct{}, 16),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", fs.handleWS)
	fs.srv = &http.Server{Handler: mux}
	go func() {
		_ = fs.srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = fs.srv.Close()
		_ = ln.Close()
	})
	return fs
}

func (f *fakeCodexAppServer) handleWS(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	f.mu.Lock()
	f.dialCount++
	f.conns[ws] = struct{}{}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.conns, ws)
		f.mu.Unlock()
		_ = ws.CloseNow()
		select {
		case f.closeNotify <- struct{}{}:
		default:
		}
	}()

	ctx := r.Context()
	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var msg map[string]any
		if json.Unmarshal(data, &msg) != nil {
			return
		}
		method, _ := msg["method"].(string)
		id, hasID := msg["id"]
		if hasID && method == "" {
			// Client response to a server request!
			f.mu.Lock()
			f.clientResponses = append(f.clientResponses, msg)
			f.mu.Unlock()
			select {
			case f.clientResponseNotify <- msg:
			default:
			}
			continue
		}
		params, _ := msg["params"].(map[string]any)
		switch method {
		case "initialize":
			f.mu.Lock()
			f.initParams = append(f.initParams, params)
			rejectOpt := f.rejectOptOut
			ua := f.userAgent
			f.mu.Unlock()
			if rejectOpt {
				if caps, _ := params["capabilities"].(map[string]any); caps != nil {
					if _, has := caps["optOutNotificationMethods"]; has {
						f.send(ctx, ws, map[string]any{
							"id":    id,
							"error": map[string]any{"code": -32602, "message": "unknown capability optOutNotificationMethods"},
						})
						continue
					}
				}
			}
			f.send(ctx, ws, map[string]any{
				"id": id,
				"result": map[string]any{
					"userAgent":      ua,
					"codexHome":      "/tmp/codex",
					"platformFamily": "unix",
					"platformOs":     "linux",
				},
			})

		case "thread/resume":
			tid, _ := params["threadId"].(string)
			f.mu.Lock()
			fail := f.resumeErrThreads[tid]
			turns := f.resumeTurnsByThread[tid]
			replays := append([]map[string]any(nil), f.replayByThread[tid]...)
			if !fail {
				f.resumedThreads = append(f.resumedThreads, tid)
			}
			f.mu.Unlock()
			if fail {
				f.send(ctx, ws, map[string]any{
					"id":    id,
					"error": map[string]any{"code": -32001, "message": "thread not loaded"},
				})
				continue
			}
			f.send(ctx, ws, map[string]any{
				"id": id,
				"result": map[string]any{
					"thread": map[string]any{
						"id":    tid,
						"turns": turns,
					},
				},
			})
			for _, req := range replays {
				f.send(ctx, ws, req)
			}

		case "thread/unsubscribe":
			tid, _ := params["threadId"].(string)
			f.mu.Lock()
			f.unsubscribedThreads = append(f.unsubscribedThreads, tid)
			f.mu.Unlock()
			f.send(ctx, ws, map[string]any{
				"id":     id,
				"result": map[string]any{"status": "unsubscribed"},
			})
			select {
			case f.unsubNotify <- tid:
			default:
			}
		}
	}
}

func (f *fakeCodexAppServer) send(ctx context.Context, ws *websocket.Conn, payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_ = ws.Write(ctx, websocket.MessageText, b)
}

func (f *fakeCodexAppServer) broadcast(payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	f.mu.Lock()
	conns := make([]*websocket.Conn, 0, len(f.conns))
	for c := range f.conns {
		conns = append(conns, c)
	}
	f.mu.Unlock()
	for _, c := range conns {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = c.Write(ctx, websocket.MessageText, b)
		cancel()
	}
}

func (f *fakeCodexAppServer) broadcastRaw(raw string) {
	f.mu.Lock()
	conns := make([]*websocket.Conn, 0, len(f.conns))
	for c := range f.conns {
		conns = append(conns, c)
	}
	f.mu.Unlock()
	for _, c := range conns {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = c.Write(ctx, websocket.MessageText, []byte(raw))
		cancel()
	}
}

type recordedPermEvent struct {
	name string
	data any
}

func newTestCodexBridge(t *testing.T, sockPath string) (*CodexBridge, *PermissionRegistry, chan recordedPermEvent) {
	t.Helper()
	events := make(chan recordedPermEvent, 64)
	perms := NewPermissionRegistry(PermissionRegistryOptions{
		Emit: func(eventName string, data any) (proto.Event, error) {
			select {
			case events <- recordedPermEvent{name: eventName, data: data}:
			default:
			}
			return proto.Event{Event: eventName}, nil
		},
	})
	t.Cleanup(perms.Close)

	bridge := NewCodexBridge(CodexBridgeOptions{
		Home:             "/tmp/codex-test-home",
		CheckUID:         false,
		Perms:            perms,
		SocketPathFn:     func(string) string { return sockPath },
		ReconnectInitial: 50 * time.Millisecond,
		ReconnectMax:     200 * time.Millisecond,
		FailedRetryAfter: 100 * time.Millisecond,
	})
	t.Cleanup(bridge.Close)
	return bridge, perms, events
}

func waitPermEvent(t *testing.T, ch <-chan recordedPermEvent, wantName string, pred func(any) bool) recordedPermEvent {
	t.Helper()
	deadline := time.After(4 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.name == wantName && (pred == nil || pred(ev.data)) {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for event %s", wantName)
		}
	}
}

func TestCodexBridgeReplayAnswerAndResolved(t *testing.T) {
	const threadID = "01984de2-8f74-7c91-a3b2-5c5e937cf318"
	const launchTok = "tok-codex-replay-0123456789abcdef"

	srv := startFakeCodexAppServer(t, "codex_cli_rs/0.174.0 (linux)")
	srv.resumeTurnsByThread[threadID] = []map[string]any{
		{
			"id": "turn-1",
			"items": []map[string]any{
				{
					"type": "fileChange",
					"id":   "fc-1",
					"changes": []map[string]any{
						{"path": "src/main.go", "kind": "update", "diff": "+fmt.Println(\"hi\")"},
						{"path": "README.md", "kind": "add", "diff": "# hello"},
					},
				},
			},
		},
	}
	srv.replayByThread[threadID] = []map[string]any{
		{
			"id":     101,
			"method": "item/commandExecution/requestApproval",
			"params": map[string]any{
				"kind":               "command",
				"threadId":           threadID,
				"turnId":             "turn-1",
				"itemId":             "cmd-1",
				"command":            "go test ./...",
				"cwd":                "/home/alice/repo",
				"reason":             "run unit tests",
				"availableDecisions": []any{"accept", "acceptForSession", "decline", "cancel"},
			},
		},
		{
			"id":     "fc-req-2",
			"method": "item/fileChange/requestApproval",
			"params": map[string]any{
				"threadId":  threadID,
				"turnId":    "turn-1",
				"itemId":    "fc-1",
				"reason":    "apply patch",
				"grantRoot": "/home/alice/repo",
			},
		},
	}

	bridge, perms, events := newTestCodexBridge(t, srv.sockPath)

	// No watched threads -> no connection to control socket.
	time.Sleep(50 * time.Millisecond)
	srv.mu.Lock()
	if srv.dialCount != 0 {
		t.Fatalf("expected 0 dials with no watched threads, got %d", srv.dialCount)
	}
	srv.mu.Unlock()

	// Watch the Corral-known Codex thread.
	if n := bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: threadID, LaunchToken: launchTok},
	}); n != 1 {
		t.Fatalf("UpdateConn = %d, want 1", n)
	}

	// Both replayed requests should arrive.
	var cmdReq, fcReq proto.PermissionRequestInfo
	for cmdReq.ID == "" || fcReq.ID == "" {
		ev := waitPermEvent(t, events, proto.EventPermissionRequest, nil)
		info := ev.data.(proto.PermissionRequestInfo)
		if info.AgentKind != proto.PermissionAgentCodex {
			t.Fatalf("expected agent_kind=codex, got %q", info.AgentKind)
		}
		if info.LaunchToken != launchTok || info.SessionID != threadID {
			t.Fatalf("unexpected routing metadata: %+v", info)
		}
		switch info.ToolName {
		case proto.CodexToolCommand:
			cmdReq = info
		case proto.CodexToolFileChange:
			fcReq = info
		}
	}

	// Verify initialize did NOT opt into requiredHumanApproval, DID opt into experimentalApi.
	srv.mu.Lock()
	if len(srv.initParams) == 0 {
		t.Fatal("expected initialize request")
	}
	caps, _ := srv.initParams[0]["capabilities"].(map[string]any)
	if caps["experimentalApi"] != true {
		t.Fatalf("expected experimentalApi=true, got %#v", caps)
	}
	if caps["requiredHumanApproval"] == true {
		t.Fatalf("must never request requiredHumanApproval=true: %#v", caps)
	}
	srv.mu.Unlock()

	// Verify fileChange request extracted files from thread/resume turns.
	var fcInput struct {
		Files []codexFileChangeSummary `json:"files"`
	}
	if err := json.Unmarshal(fcReq.ToolInput, &fcInput); err != nil {
		t.Fatalf("unmarshal fileChange tool_input: %v", err)
	}
	if len(fcInput.Files) != 2 || fcInput.Files[0].Path != "src/main.go" || fcInput.Files[1].Path != "README.md" {
		t.Fatalf("unexpected fileChange files: %+v", fcInput.Files)
	}

	// Answer command approval with allow_session -> JSON-RPC acceptForSession.
	res, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       cmdReq.ID,
		Behavior: proto.PermissionBehaviorAllowSession,
	})
	if rpcErr != nil || res == nil || !res.OK {
		t.Fatalf("Decide command: res=%+v err=%v", res, rpcErr)
	}

	select {
	case resp := <-srv.clientResponseNotify:
		if resp["id"] != float64(101) {
			t.Fatalf("response id = %#v, want 101", resp["id"])
		}
		rObj, _ := resp["result"].(map[string]any)
		if rObj["decision"] != "acceptForSession" {
			t.Fatalf("decision = %#v, want acceptForSession", rObj["decision"])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for JSON-RPC response on fake app-server")
	}

	// Broadcast serverRequest/resolved for the fileChange approval -> dropped from registry.
	srv.broadcast(map[string]any{
		"method": "serverRequest/resolved",
		"params": map[string]any{
			"threadId":  threadID,
			"requestId": "fc-req-2",
		},
	})
	waitPermEvent(t, events, proto.EventPermissionResolved, func(d any) bool {
		ev, ok := d.(proto.PermissionResolvedEventData)
		return ok && ev.ID == fcReq.ID && ev.Reason == proto.PermissionReasonTerminal
	})
	if pending := perms.List(); len(pending) != 0 {
		t.Fatalf("expected 0 pending requests after resolve, got %+v", pending)
	}

	// Remove watched thread -> thread/unsubscribe sent and connection closed.
	if n := bridge.UpdateConn("gw-1", nil); n != 0 {
		t.Fatalf("UpdateConn(nil) = %d, want 0", n)
	}
	select {
	case unsubTID := <-srv.unsubNotify:
		if unsubTID != threadID {
			t.Fatalf("unsubscribed %q, want %q", unsubTID, threadID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for thread/unsubscribe")
	}
	select {
	case <-srv.closeNotify:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for control socket disconnect")
	}
}

func TestCodexBridgeAllRequestTypesAndHumanCommandSkipped(t *testing.T) {
	const threadID = "11111111-2222-3333-4444-555555555555"
	const launchTok = "tok-codex-alltypes-0123456789abc"

	srv := startFakeCodexAppServer(t, "codex_cli_rs/0.172.0")
	bridge, perms, events := newTestCodexBridge(t, srv.sockPath)

	bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: threadID, LaunchToken: launchTok},
	})

	// Wait for resume to finish.
	deadline := time.Now().Add(3 * time.Second)
	for {
		srv.mu.Lock()
		n := len(srv.resumedThreads)
		srv.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for thread/resume")
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 1. HumanCommand must NOT be held or registered.
	srv.broadcast(map[string]any{
		"id":     10,
		"method": "item/commandExecution/requestApproval",
		"params": map[string]any{
			"kind":     "humanCommand",
			"threadId": threadID,
			"turnId":   "t1",
			"itemId":   "h1",
			"command":  "rm -rf /important",
		},
	})

	// 2. Question (item/tool/requestUserInput) with 2 questions.
	srv.broadcast(map[string]any{
		"id":     11,
		"method": "item/tool/requestUserInput",
		"params": map[string]any{
			"threadId": threadID,
			"turnId":   "t1",
			"itemId":   "q-item",
			"questions": []map[string]any{
				{
					"id":       "db",
					"header":   "Database",
					"question": "Which database?",
					"isOther":  true,
					"options":  []map[string]any{{"label": "SQLite", "description": "Local file"}},
				},
				{
					"id":       "env",
					"header":   "Env",
					"question": "Target env?",
					"options":  []map[string]any{{"label": "Staging", "description": ""}},
				},
			},
		},
	})
	qEv := waitPermEvent(t, events, proto.EventPermissionRequest, func(d any) bool {
		return d.(proto.PermissionRequestInfo).ToolName == proto.CodexToolQuestion
	})
	qReq := qEv.data.(proto.PermissionRequestInfo)

	// Confirm HumanCommand was never registered.
	for _, p := range perms.List() {
		if p.ToolName == proto.CodexToolCommand {
			t.Fatalf("humanCommand must not be registered: %+v", p)
		}
	}

	// Answer the 2 questions.
	ansJSON, _ := json.Marshal(map[string]any{
		"answers": map[string]any{
			"db":  map[string]any{"answers": []string{"SQLite"}},
			"env": map[string]any{"answers": []string{"Staging"}},
		},
	})
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:           qReq.ID,
		Behavior:     proto.PermissionBehaviorAllow,
		UpdatedInput: ansJSON,
	}); rpcErr != nil {
		t.Fatalf("Decide question: %v", rpcErr)
	}
	resp := <-srv.clientResponseNotify
	if resp["id"] != float64(11) {
		t.Fatalf("question response id = %#v", resp["id"])
	}
	ansMap, _ := resp["result"].(map[string]any)["answers"].(map[string]any)
	if len(ansMap) != 2 {
		t.Fatalf("expected 2 question answers, got %#v", ansMap)
	}

	// 3. Permissions approval (allow_session + deny).
	srv.broadcast(map[string]any{
		"id":     12,
		"method": "item/permissions/requestApproval",
		"params": map[string]any{
			"threadId": threadID,
			"turnId":   "t1",
			"itemId":   "perm-1",
			"cwd":      "/repo",
			"reason":   "need network",
			"permissions": map[string]any{
				"network":    map[string]any{"enabled": true},
				"fileSystem": map[string]any{"write": []string{"/tmp/out"}},
			},
		},
	})
	pEv := waitPermEvent(t, events, proto.EventPermissionRequest, func(d any) bool {
		return d.(proto.PermissionRequestInfo).ToolName == proto.CodexToolPermissions
	})
	pReq := pEv.data.(proto.PermissionRequestInfo)
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       pReq.ID,
		Behavior: proto.PermissionBehaviorAllowSession,
	}); rpcErr != nil {
		t.Fatalf("Decide permissions: %v", rpcErr)
	}
	pResp := <-srv.clientResponseNotify
	pResult, _ := pResp["result"].(map[string]any)
	if pResult["scope"] != "session" {
		t.Fatalf("permissions scope = %#v, want session", pResult["scope"])
	}
	grantedPerms, _ := pResult["permissions"].(map[string]any)
	if grantedPerms["network"] == nil || grantedPerms["fileSystem"] == nil {
		t.Fatalf("expected granted network+fileSystem, got %#v", grantedPerms)
	}

	// 4. Simple MCP elicitation form.
	srv.broadcast(map[string]any{
		"id":     13,
		"method": "mcpServer/elicitation/request",
		"params": map[string]any{
			"threadId":   threadID,
			"serverName": "linear",
			"mode":       "form",
			"message":    "Create issue details",
			"requestedSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":    map[string]any{"type": "string", "title": "Title"},
					"priority": map[string]any{"type": "integer", "minimum": 1, "maximum": 4},
					"urgent":   map[string]any{"type": "boolean"},
					"team":     map[string]any{"type": "string", "enum": []string{"eng", "ops"}},
				},
				"required": []string{"title", "team"},
			},
		},
	})
	eEv := waitPermEvent(t, events, proto.EventPermissionRequest, func(d any) bool {
		return d.(proto.PermissionRequestInfo).ToolName == proto.CodexToolElicitation
	})
	eReq := eEv.data.(proto.PermissionRequestInfo)
	formJSON, _ := json.Marshal(map[string]any{
		"content": map[string]any{
			"title":    "Fix login",
			"priority": 2,
			"urgent":   true,
			"team":     "eng",
		},
	})
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:           eReq.ID,
		Behavior:     proto.PermissionBehaviorAllow,
		UpdatedInput: formJSON,
	}); rpcErr != nil {
		t.Fatalf("Decide simple elicitation: %v", rpcErr)
	}
	eResp := <-srv.clientResponseNotify
	eResult, _ := eResp["result"].(map[string]any)
	if eResult["action"] != "accept" {
		t.Fatalf("elicitation action = %#v, want accept", eResult["action"])
	}
	eContent, _ := eResult["content"].(map[string]any)
	if eContent["title"] != "Fix login" || eContent["team"] != "eng" || eContent["urgent"] != true {
		t.Fatalf("unexpected elicitation content: %#v", eContent)
	}

	// 5. Complex MCP elicitation (mode: url) -> allow rejected; Release drops without answering Codex.
	srv.broadcast(map[string]any{
		"id":     14,
		"method": "mcpServer/elicitation/request",
		"params": map[string]any{
			"threadId":      threadID,
			"serverName":    "github",
			"mode":          "url",
			"message":       "Sign in via browser",
			"url":           "https://github.com/login/device",
			"elicitationId": "el-1",
		},
	})
	cEv := waitPermEvent(t, events, proto.EventPermissionRequest, func(d any) bool {
		info := d.(proto.PermissionRequestInfo)
		return info.ToolName == proto.CodexToolElicitation && info.ID != eReq.ID
	})
	cReq := cEv.data.(proto.PermissionRequestInfo)
	if !strings.Contains(string(cReq.ToolInput), `"complex":true`) {
		t.Fatalf("expected complex:true in tool_input, got %s", cReq.ToolInput)
	}
	if _, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       cReq.ID,
		Behavior: proto.PermissionBehaviorAllow,
	}); rpcErr == nil {
		t.Fatal("expected allow on complex elicitation to fail validation")
	}
	if _, rpcErr := perms.Release(proto.PermissionReleaseParams{ID: cReq.ID}); rpcErr != nil {
		t.Fatalf("Release complex elicitation: %v", rpcErr)
	}
	select {
	case unexpected := <-srv.clientResponseNotify:
		t.Fatalf("Release must not send a JSON-RPC response to Codex, got %#v", unexpected)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestCodexBridgeVersionProbeAndProtocolErrorFallback(t *testing.T) {
	const threadID = "22222222-3333-4444-5555-666666666666"
	const launchTok = "tok-codex-version-0123456789abcd"

	t.Run("unsupported version below 0.164 falls back", func(t *testing.T) {
		srv := startFakeCodexAppServer(t, "codex_cli_rs/0.160.0")
		bridge, perms, _ := newTestCodexBridge(t, srv.sockPath)
		bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
			{ThreadID: threadID, LaunchToken: launchTok},
		})
		time.Sleep(150 * time.Millisecond)
		srv.mu.Lock()
		resumed := len(srv.resumedThreads)
		srv.mu.Unlock()
		if resumed != 0 {
			t.Fatalf("expected 0 thread/resume calls on unsupported version, got %d", resumed)
		}
		if len(perms.List()) != 0 {
			t.Fatal("expected 0 pending requests on unsupported version")
		}
	})

	t.Run("optOutNotificationMethods rejection retries and succeeds", func(t *testing.T) {
		srv := startFakeCodexAppServer(t, "codex_cli_rs/0.164.0")
		srv.rejectOptOut = true
		bridge, _, _ := newTestCodexBridge(t, srv.sockPath)
		bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
			{ThreadID: threadID, LaunchToken: launchTok},
		})
		deadline := time.Now().Add(3 * time.Second)
		for {
			srv.mu.Lock()
			n := len(srv.resumedThreads)
			inits := len(srv.initParams)
			srv.mu.Unlock()
			if n == 1 && inits >= 2 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected retry initialize + thread/resume, got inits=%d resumed=%d", inits, n)
			}
			time.Sleep(15 * time.Millisecond)
		}
	})

	t.Run("protocol parse error drops pending requests for screen fallback", func(t *testing.T) {
		srv := startFakeCodexAppServer(t, "codex_cli_rs/0.174.0")
		srv.replayByThread[threadID] = []map[string]any{
			{
				"id":     77,
				"method": "item/commandExecution/requestApproval",
				"params": map[string]any{
					"kind":     "command",
					"threadId": threadID,
					"turnId":   "t1",
					"itemId":   "c1",
					"command":  "ls",
				},
			},
		}
		bridge, perms, events := newTestCodexBridge(t, srv.sockPath)
		bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
			{ThreadID: threadID, LaunchToken: launchTok},
		})
		reqEv := waitPermEvent(t, events, proto.EventPermissionRequest, nil)
		reqID := reqEv.data.(proto.PermissionRequestInfo).ID

		// Inject corrupt frame -> bridge disconnects and emits PermissionReasonDisconnected.
		srv.broadcastRaw("{not-json")
		waitPermEvent(t, events, proto.EventPermissionResolved, func(d any) bool {
			ev, ok := d.(proto.PermissionResolvedEventData)
			return ok && ev.ID == reqID && ev.Reason == proto.PermissionReasonDisconnected
		})
		if len(perms.List()) != 0 {
			t.Fatal("expected pending request cleared after protocol error")
		}
	})
}

func TestMarshalFileChangeToolInputSetsDiffOmittedAndPreservesWhitespacePath(t *testing.T) {
	// 1. Small diff fits under cap -> diff_omitted is NOT set.
	smallFiles := []codexFileChangeSummary{
		{Path: "src/app.ts", Kind: "update", Diff: "@@ -1 +1 @@\n-old\n+new\n"},
	}
	rawSmall := marshalFileChangeToolInput(smallFiles, "small edit", "/repo", "item-1")
	if len(rawSmall) == 0 {
		t.Fatal("expected non-empty small tool_input")
	}
	var smallObj map[string]any
	if err := json.Unmarshal(rawSmall, &smallObj); err != nil {
		t.Fatalf("unmarshal small: %v", err)
	}
	if _, hasOmitted := smallObj["diff_omitted"]; hasOmitted {
		t.Fatalf("small diff must not set diff_omitted: %s", rawSmall)
	}

	// 2. Oversized diff exceeds MaxPermissionToolInputBytes -> diffs stripped,
	//    diff_omitted=true and original_bytes > MaxPermissionToolInputBytes set.
	hugeDiff := "+" + strings.Repeat("x", proto.MaxPermissionToolInputBytes+4096)
	bigFiles := []codexFileChangeSummary{
		{Path: "big.txt ", Kind: "update", MovePath: " moved.txt ", Diff: hugeDiff},
	}
	rawBig := marshalFileChangeToolInput(bigFiles, "huge edit", "/repo", "item-2")
	if len(rawBig) == 0 {
		t.Fatal("expected stripped tool_input to fit under cap")
	}
	var bigObj struct {
		DiffOmitted   bool                     `json:"diff_omitted"`
		OriginalBytes int                      `json:"original_bytes"`
		Files         []codexFileChangeSummary `json:"files"`
	}
	if err := json.Unmarshal(rawBig, &bigObj); err != nil {
		t.Fatalf("unmarshal big: %v", err)
	}
	if !bigObj.DiffOmitted {
		t.Fatalf("expected diff_omitted=true when diffs were stripped, got %s", rawBig)
	}
	if bigObj.OriginalBytes <= proto.MaxPermissionToolInputBytes {
		t.Fatalf("original_bytes = %d, want > %d", bigObj.OriginalBytes, proto.MaxPermissionToolInputBytes)
	}
	if len(bigObj.Files) != 1 || bigObj.Files[0].Diff != "" {
		t.Fatalf("expected stripped diff, got %+v", bigObj.Files)
	}
	if bigObj.Files[0].Path != "big.txt " || bigObj.Files[0].MovePath != " moved.txt " {
		t.Fatalf("whitespace in paths must be preserved verbatim, got %+v", bigObj.Files[0])
	}

	// 3. parseCodexFileChanges preserves paths with leading/trailing spaces verbatim.
	parsed := parseCodexFileChanges([]json.RawMessage{
		json.RawMessage(`{"path":" trailing.txt ","kind":{"type":"update","move_path":" dest.txt "},"diff":"+a"}`),
	})
	if len(parsed) != 1 || parsed[0].Path != " trailing.txt " || parsed[0].MovePath != " dest.txt " {
		t.Fatalf("parseCodexFileChanges altered whitespace paths: %+v", parsed)
	}
}
