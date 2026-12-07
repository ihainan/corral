//go:build linux

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
)

// TestCodexBridgeStaleAnswerRejectedAcrossReconnect reproduces A2:
// an answer closure captured from connection generation 1 must fail and must
// NOT be written onto connection generation 2 even when request ID 101 is reused.
func TestCodexBridgeStaleAnswerRejectedAcrossReconnect(t *testing.T) {
	const threadID = "a2000000-1111-4222-8333-444444444444"
	const launchTok = "tok-codex-a2-0123456789abcdef"

	srv := startFakeCodexAppServer(t, "codex_cli_rs/0.174.0 (linux)")
	srv.replayByThread[threadID] = []map[string]any{
		{
			"id":     101,
			"method": "item/commandExecution/requestApproval",
			"params": map[string]any{
				"kind":               "command",
				"threadId":           threadID,
				"turnId":             "turn-1",
				"itemId":             "cmd-1",
				"command":            "echo first",
				"cwd":                "/repo",
				"availableDecisions": []any{"accept", "decline"},
			},
		},
	}

	bridge, perms, events := newTestCodexBridge(t, srv.sockPath)
	bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: threadID, LaunchToken: launchTok},
	})

	ev1 := waitPermEvent(t, events, proto.EventPermissionRequest, nil)
	req1 := ev1.data.(proto.PermissionRequestInfo)

	// Capture conn-1's respond closure as Decide does right before releasing perms.mu.
	perms.mu.Lock()
	ent1 := perms.pending[req1.ID]
	if ent1 == nil || ent1.externalRespond == nil {
		perms.mu.Unlock()
		t.Fatal("expected pending external entry for req1")
	}
	staleRespond := ent1.externalRespond
	perms.mu.Unlock()

	// Force disconnect on server so the bridge reconnects (conn gen 2) and
	// receives a fresh request reusing JSON-RPC ID 101.
	srv.mu.Lock()
	for c := range srv.conns {
		_ = c.Close(websocket.StatusGoingAway, "simulate restart")
	}
	srv.mu.Unlock()

	waitPermEvent(t, events, proto.EventPermissionResolved, func(d any) bool {
		ev, ok := d.(proto.PermissionResolvedEventData)
		return ok && ev.ID == req1.ID && ev.Reason == proto.PermissionReasonDisconnected
	})
	ev2 := waitPermEvent(t, events, proto.EventPermissionRequest, func(d any) bool {
		info, ok := d.(proto.PermissionRequestInfo)
		return ok && info.ID != req1.ID
	})
	_ = ev2

	// Drain any prior responses (should be empty).
	err := staleRespond(proto.PermissionDecideParams{
		ID:       req1.ID,
		Behavior: proto.PermissionBehaviorAllow,
	})
	if err == nil {
		t.Fatal("expected stale respond closure from conn gen 1 to fail after reconnect, got nil")
	}
	select {
	case resp := <-srv.clientResponseNotify:
		t.Fatalf("stale respond from conn gen 1 wrote onto conn gen 2: %#v", resp)
	case <-time.After(120 * time.Millisecond):
	}
}

// TestCodexBridgeUnsubscribeResolvesPendingBeforeRPC reproduces A5 (part 1):
// removing a watched thread must resolve its pending requests BEFORE calling
// thread/unsubscribe so an answer cannot succeed while unsubscribe is in flight.
func TestCodexBridgeUnsubscribeResolvesPendingBeforeRPC(t *testing.T) {
	const thread1 = "a5000001-1111-4222-8333-444444444444"
	const thread2 = "a5000002-1111-4222-8333-444444444444"
	const launchTok = "tok-codex-a5-0123456789abcdef"

	dir, err := os.MkdirTemp(os.TempDir(), "cxas-a5-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "app.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	unsubEntered := make(chan string, 4)
	unsubRelease := make(chan struct{})
	clientRespCh := make(chan map[string]any, 4)
	resumedCh := make(chan string, 4)

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		ctx := r.Context()
		send := func(v any) {
			b, _ := json.Marshal(v)
			_ = ws.Write(ctx, websocket.MessageText, b)
		}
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
				clientRespCh <- msg
				continue
			}
			params, _ := msg["params"].(map[string]any)
			switch method {
			case "initialize":
				send(map[string]any{"id": id, "result": map[string]any{"userAgent": "codex_cli_rs/0.174.0"}})
			case "thread/resume":
				tid, _ := params["threadId"].(string)
				send(map[string]any{"id": id, "result": map[string]any{"thread": map[string]any{"id": tid}}})
				if tid == thread1 {
					send(map[string]any{
						"id":     501,
						"method": "item/commandExecution/requestApproval",
						"params": map[string]any{
							"kind":               "command",
							"threadId":           thread1,
							"command":            "echo hi",
							"availableDecisions": []any{"accept", "decline"},
						},
					})
				}
				resumedCh <- tid
			case "thread/unsubscribe":
				tid, _ := params["threadId"].(string)
				unsubEntered <- tid
				select {
				case <-unsubRelease:
				case <-ctx.Done():
					return
				}
				send(map[string]any{"id": id, "result": map[string]any{"status": "unsubscribed"}})
			}
		}
	})
	httpSrv := &http.Server{Handler: mux}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() {
		select {
		case <-unsubRelease:
		default:
			close(unsubRelease)
		}
		_ = httpSrv.Close()
	})

	bridge, perms, events := newTestCodexBridge(t, sockPath)
	bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: thread1, LaunchToken: launchTok},
		{ThreadID: thread2, LaunchToken: launchTok},
	})

	// Wait for both threads to resume and thread1's request to register.
	reqEv := waitPermEvent(t, events, proto.EventPermissionRequest, nil)
	req1 := reqEv.data.(proto.PermissionRequestInfo)
	for i := 0; i < 2; i++ {
		select {
		case <-resumedCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for thread/resume")
		}
	}

	// Remove thread1 (keeping thread2 so socket stays open and runs reconcileThreads).
	bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: thread2, LaunchToken: launchTok},
	})

	select {
	case tid := <-unsubEntered:
		if tid != thread1 {
			t.Fatalf("unsubscribing %q, want %q", tid, thread1)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for thread/unsubscribe")
	}

	// While thread/unsubscribe is STILL in flight, req1 must already be resolved.
	res, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       req1.ID,
		Behavior: proto.PermissionBehaviorAllow,
	})
	close(unsubRelease)
	if rpcErr == nil || rpcErr.Code != proto.ErrAlreadyResolved {
		t.Fatalf("Decide during in-flight unsubscribe = (%+v, %+v), want already_resolved", res, rpcErr)
	}
	select {
	case unexpected := <-clientRespCh:
		t.Fatalf("unexpected client response sent during unsubscribe: %#v", unexpected)
	case <-time.After(80 * time.Millisecond):
	}
}

// TestCodexBridgeQuestionAutoResolutionExpiry reproduces A5 (part 2):
// item/tool/requestUserInput with autoResolutionMs must set ExpiresAtMs and
// reject late Decide calls after expiry.
func TestCodexBridgeQuestionAutoResolutionExpiry(t *testing.T) {
	const threadID = "a5000003-1111-4222-8333-444444444444"
	const launchTok = "tok-codex-a5q-0123456789abcde"

	srv := startFakeCodexAppServer(t, "codex_cli_rs/0.174.0")
	srv.replayByThread[threadID] = []map[string]any{
		{
			"id":     55,
			"method": "item/tool/requestUserInput",
			"params": map[string]any{
				"threadId":         threadID,
				"autoResolutionMs": 120,
				"questions": []map[string]any{
					{
						"id":       "q1",
						"header":   "Choice",
						"question": "Pick one?",
						"options":  []map[string]any{{"label": "Yes"}},
					},
				},
			},
		},
	}

	bridge, perms, events := newTestCodexBridge(t, srv.sockPath)
	bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: threadID, LaunchToken: launchTok},
	})

	reqEv := waitPermEvent(t, events, proto.EventPermissionRequest, nil)
	qReq := reqEv.data.(proto.PermissionRequestInfo)
	if qReq.ExpiresAtMs <= qReq.CreatedAtMs {
		t.Fatalf("expected ExpiresAtMs > CreatedAtMs when autoResolutionMs=120, got created=%d expires=%d", qReq.CreatedAtMs, qReq.ExpiresAtMs)
	}

	time.Sleep(180 * time.Millisecond)

	ansJSON, _ := json.Marshal(map[string]any{
		"answers": map[string]any{"q1": map[string]any{"answers": []string{"Yes"}}},
	})
	res, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:           qReq.ID,
		Behavior:     proto.PermissionBehaviorAllow,
		UpdatedInput: ansJSON,
	})
	if rpcErr == nil || rpcErr.Code != proto.ErrAlreadyResolved {
		t.Fatalf("Decide after autoResolutionMs = (%+v, %+v), want already_resolved", res, rpcErr)
	}
	select {
	case unexpected := <-srv.clientResponseNotify:
		t.Fatalf("expired question answer must not be sent to Codex: %#v", unexpected)
	case <-time.After(80 * time.Millisecond):
	}
}

// TestCodexBridgeOldReadLoopCannotRegisterAfterCleanup reproduces A6:
// if readLoop has already read a server request and is delayed right before
// RegisterExternal while the session tears down, runSession must wait for
// readLoop to exit before cleanup and old readLoop must not register an orphan.
func TestCodexBridgeOldReadLoopCannotRegisterAfterCleanup(t *testing.T) {
	const threadID = "a6000000-1111-4222-8333-444444444444"
	const launchTok = "tok-codex-a6-0123456789abcdef"

	srv := startFakeCodexAppServer(t, "codex_cli_rs/0.174.0")
	bridge, perms, _ := newTestCodexBridge(t, srv.sockPath)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	bridge.beforeRegisterFn = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}

	bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: threadID, LaunchToken: launchTok},
	})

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
		time.Sleep(10 * time.Millisecond)
	}

	srv.broadcast(map[string]any{
		"id":     601,
		"method": "item/commandExecution/requestApproval",
		"params": map[string]any{
			"kind":     "command",
			"threadId": threadID,
			"command":  "echo race",
		},
	})
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for readLoop to reach beforeRegisterFn")
	}

	// Start teardown while readLoop is paused right before RegisterExternal.
	stopDone := make(chan struct{})
	go func() {
		bridge.UpdateConn("gw-1", nil)
		close(stopDone)
	}()

	// runSession MUST wait for readLoop to exit (stopDone must not finish yet).
	select {
	case <-stopDone:
		close(release)
		t.Fatal("teardown finished before old readLoop exited")
	case <-time.After(80 * time.Millisecond):
	}

	close(release)
	select {
	case <-stopDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for teardown after releasing readLoop")
	}

	if pending := perms.List(); len(pending) != 0 {
		t.Fatalf("expected 0 orphaned pending requests after teardown, got %+v", pending)
	}
}

// TestCodexBridgeLastThreadClosedClosesSocketWithoutResubscribe reproduces A7:
// receiving thread/closed for the last watched thread must close the socket
// and must NOT re-subscribe the closed thread.
func TestCodexBridgeLastThreadClosedClosesSocketWithoutResubscribe(t *testing.T) {
	const threadID = "a7000000-1111-4222-8333-444444444444"
	const launchTok = "tok-codex-a7-0123456789abcdef"

	srv := startFakeCodexAppServer(t, "codex_cli_rs/0.174.0")
	bridge, _, _ := newTestCodexBridge(t, srv.sockPath)
	bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: threadID, LaunchToken: launchTok},
	})

	deadline := time.Now().Add(3 * time.Second)
	for {
		srv.mu.Lock()
		n := len(srv.resumedThreads)
		srv.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for initial thread/resume")
		}
		time.Sleep(10 * time.Millisecond)
	}

	srv.broadcast(map[string]any{
		"method": "thread/closed",
		"params": map[string]any{"threadId": threadID},
	})

	select {
	case <-srv.closeNotify:
	case <-time.After(2 * time.Second):
		t.Fatal("expected control socket to close after last thread received thread/closed")
	}

	time.Sleep(150 * time.Millisecond)
	srv.mu.Lock()
	resumed := len(srv.resumedThreads)
	srv.mu.Unlock()
	if resumed != 1 {
		t.Fatalf("expected closed thread not to be re-subscribed, got %d resumes", resumed)
	}
}

// TestCodexBridgeMalformedInitializeFallback reproduces A8:
// unparseable initialize result, response missing both result and error, or
// missing userAgent must fail initialization and fall back (no thread/resume).
func TestCodexBridgeMalformedInitializeFallback(t *testing.T) {
	const threadID = "a8000000-1111-4222-8333-444444444444"
	const launchTok = "tok-codex-a8-0123456789abcdef"

	cases := []struct {
		name      string
		replyJSON func(id any) string
	}{
		{
			name: "non-object result",
			replyJSON: func(id any) string {
				return fmt.Sprintf(`{"id":%v,"result":"not-an-object"}`, id)
			},
		},
		{
			name: "missing both result and error",
			replyJSON: func(id any) string {
				return fmt.Sprintf(`{"id":%v}`, id)
			},
		},
		{
			name: "missing userAgent",
			replyJSON: func(id any) string {
				return fmt.Sprintf(`{"id":%v,"result":{}}`, id)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp(os.TempDir(), "cxas-a8-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			sockPath := filepath.Join(dir, "app.sock")
			ln, err := net.Listen("unix", sockPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ln.Close() })

			var mu sync.Mutex
			resumed := 0
			mux := http.NewServeMux()
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer ws.CloseNow()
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
					id := msg["id"]
					switch method {
					case "initialize":
						_ = ws.Write(ctx, websocket.MessageText, []byte(tc.replyJSON(id)))
					case "thread/resume":
						mu.Lock()
						resumed++
						mu.Unlock()
					}
				}
			})
			httpSrv := &http.Server{Handler: mux}
			go func() { _ = httpSrv.Serve(ln) }()
			t.Cleanup(func() { _ = httpSrv.Close() })

			bridge, _, _ := newTestCodexBridge(t, sockPath)
			bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
				{ThreadID: threadID, LaunchToken: launchTok},
			})
			time.Sleep(180 * time.Millisecond)

			mu.Lock()
			got := resumed
			mu.Unlock()
			if got != 0 {
				t.Fatalf("expected 0 thread/resume calls on malformed initialize (%s), got %d", tc.name, got)
			}
		})
	}
}

// TestCodexBridgeFailedAtBoundedWhenThreadsChurn reproduces A9:
// failedAt must drop entries for threads no longer watched so it stays bounded.
func TestCodexBridgeFailedAtBoundedWhenThreadsChurn(t *testing.T) {
	const activeThread = "a9000000-0000-4000-8000-000000000000"
	const launchTok = "tok-codex-a9-0123456789abcdef"

	srv := startFakeCodexAppServer(t, "codex_cli_rs/0.174.0")
	for i := 1; i <= 20; i++ {
		tid := fmt.Sprintf("a9000000-0000-4000-8000-%012d", i)
		srv.resumeErrThreads[tid] = true
	}

	bridge, _, _ := newTestCodexBridge(t, srv.sockPath)
	bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: activeThread, LaunchToken: launchTok},
	})

	deadline := time.Now().Add(3 * time.Second)
	for {
		srv.mu.Lock()
		n := len(srv.resumedThreads)
		srv.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for activeThread resume")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Churn 20 failing threads while keeping activeThread alive.
	for i := 1; i <= 20; i++ {
		tid := fmt.Sprintf("a9000000-0000-4000-8000-%012d", i)
		bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
			{ThreadID: activeThread, LaunchToken: launchTok},
			{ThreadID: tid, LaunchToken: launchTok},
		})
		// Wait briefly for thread/resume error to populate failedAt.
		waitDeadline := time.Now().Add(time.Second)
		for time.Now().Before(waitDeadline) {
			bridge.mu.Lock()
			cl := bridge.clients[bridge.defaultCodexHome()]
			bridge.mu.Unlock()
			cl.mu.Lock()
			_, recorded := cl.failedAt[tid]
			cl.mu.Unlock()
			if recorded {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	// Now watch ONLY activeThread.
	bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: activeThread, LaunchToken: launchTok},
	})
	time.Sleep(80 * time.Millisecond)

	bridge.mu.Lock()
	cl := bridge.clients[bridge.defaultCodexHome()]
	bridge.mu.Unlock()
	cl.mu.Lock()
	failedCount := len(cl.failedAt)
	cl.mu.Unlock()
	if failedCount != 0 {
		t.Fatalf("expected failedAt to be cleaned for unwatched threads (0 entries), got %d", failedCount)
	}
}

// TestPermissionRegistryExternalValidateRunsOutsideLock reproduces A10 (part 2):
// Decide must not hold r.mu while calling externalValidate.
func TestPermissionRegistryExternalValidateRunsOutsideLock(t *testing.T) {
	perms := NewPermissionRegistry(PermissionRegistryOptions{})
	defer perms.Close()

	entered := make(chan struct{})
	release := make(chan struct{})
	validate := func(proto.PermissionDecideParams) error {
		close(entered)
		<-release
		return errors.New("rejected after check")
	}
	respond := func(proto.PermissionDecideParams) error { return nil }

	id, ok := perms.RegisterExternal(proto.PermissionRequestInfo{
		AgentKind: proto.PermissionAgentCodex,
		SessionID: "a1000000-1111-4222-8333-444444444444",
		ToolName:  proto.CodexToolCommand,
	}, "codex:/home:t1:n:1", validate, respond)
	if !ok {
		t.Fatal("RegisterExternal failed")
	}

	decideDone := make(chan *proto.RPCError, 1)
	go func() {
		_, rpcErr := perms.Decide(proto.PermissionDecideParams{
			ID:       id,
			Behavior: proto.PermissionBehaviorAllow,
		})
		decideDone <- rpcErr
	}()

	<-entered

	listDone := make(chan int, 1)
	go func() {
		listDone <- len(perms.List())
	}()

	select {
	case n := <-listDone:
		if n != 1 {
			t.Fatalf("expected 1 pending request during validation, got %d", n)
		}
	case <-time.After(300 * time.Millisecond):
		close(release)
		t.Fatal("perms.List() blocked while externalValidate was running (r.mu held during externalValidate)")
	}

	close(release)
	if rpcErr := <-decideDone; rpcErr == nil || rpcErr.Code != proto.ErrInvalidParams {
		t.Fatalf("expected invalid_params from validate, got %+v", rpcErr)
	}
}

// TestCodexBridgeCodexHomeValidationAndSymlinkResolveDial covers A3:
//   - unapproved codex_home is rejected; default ~/.codex and PathValidator-discovered
//     CODEX_HOME are accepted
//   - control socket symlink is resolved, verified for unix socket + UID, and the
//     resolved target path (not the symlink path) is dialed.
func TestCodexBridgeCodexHomeValidationAndSymlinkResolveDial(t *testing.T) {
	const threadID = "a3000000-1111-4222-8333-444444444444"
	const launchTok = "tok-codex-a3-0123456789abcdef"

	homeDir, err := os.MkdirTemp("", "a3-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(homeDir) })
	customHome := filepath.Join(homeDir, "c")
	sockDir := filepath.Join(customHome, "app-server-control")
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	realDir := filepath.Join(customHome, "r")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	realSock := filepath.Join(realDir, "a.sock")
	srv := startFakeCodexAppServerAt(t, realSock, "codex_cli_rs/0.174.0")
	symlinkPath := filepath.Join(sockDir, "app-server-control.sock")
	if err := os.Symlink(srv.sockPath, symlinkPath); err != nil {
		t.Fatal(err)
	}
	resolvedExpected, err := filepath.EvalSymlinks(srv.sockPath)
	if err != nil {
		t.Fatal(err)
	}

	val := NewPathValidator(homeDir, uint32(os.Getuid()), "/proc")
	perms := NewPermissionRegistry(PermissionRegistryOptions{})
	defer perms.Close()

	var (
		dialMu      sync.Mutex
		dialedPaths []string
	)
	bridge := NewCodexBridge(CodexBridgeOptions{
		Home:             homeDir,
		UID:              uint32(os.Getuid()),
		CheckUID:         true,
		Validator:        val,
		Perms:            perms,
		ReconnectInitial: 50 * time.Millisecond,
		ReconnectMax:     200 * time.Millisecond,
	})
	defer bridge.Close()
	bridge.dialFn = func(ctx context.Context, sp string, to time.Duration, checkUID bool, uid uint32) (*websocket.Conn, error) {
		dialMu.Lock()
		dialedPaths = append(dialedPaths, sp)
		dialMu.Unlock()
		return dialCodexUnixWebSocket(ctx, sp, to, checkUID, uid)
	}

	// 1. Unapproved codex_home must be rejected before creating any client.
	if n := bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: threadID, LaunchToken: launchTok, CodexHome: customHome},
	}); n != 0 {
		t.Fatalf("expected unapproved codex_home to be rejected (0 watched), got %d", n)
	}

	// 2. Once Locator discovers customHome from a user Codex process, allow it.
	val.UpdateDiscovered(LocateScopeFull, nil, nil, []string{customHome})
	if n := bridge.UpdateConn("gw-1", []proto.CodexWatchThread{
		{ThreadID: threadID, LaunchToken: launchTok, CodexHome: customHome},
	}); n != 1 {
		t.Fatalf("expected discovered codex_home to be accepted (1 watched), got %d", n)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		srv.mu.Lock()
		n := len(srv.resumedThreads)
		srv.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for thread/resume over resolved symlink")
		}
		time.Sleep(15 * time.Millisecond)
	}

	dialMu.Lock()
	gotPaths := append([]string(nil), dialedPaths...)
	dialMu.Unlock()
	if len(gotPaths) == 0 || gotPaths[0] != resolvedExpected {
		t.Fatalf("expected resolved path %q to be dialed (not symlink %q), got %v", resolvedExpected, symlinkPath, gotPaths)
	}

	// 3. Mismatched UID must fail control socket ownership check before dial.
	bridgeWrongUID := NewCodexBridge(CodexBridgeOptions{
		Home:      homeDir,
		UID:       uint32(os.Getuid()) + 1,
		CheckUID:  true,
		Validator: val,
		Perms:     perms,
	})
	cl := newCodexSocketClient(bridgeWrongUID, customHome, map[string]string{threadID: launchTok})
	if _, err := cl.dialControlSocket(context.Background()); err == nil || !strings.Contains(err.Error(), "not owned by user") {
		t.Fatalf("expected UID ownership error, got %v", err)
	}
}

// TestServiceCodexWatchThreadsDisconnectAndOrderingRace covers A4:
// stale Seq updates are dropped and disconnecting a gateway connection cleans up
// all watched threads deterministically even under concurrent updates.
func TestServiceCodexWatchThreadsDisconnectAndOrderingRace(t *testing.T) {
	const t1 = "a4000001-1111-4222-8333-444444444444"
	const t2 = "a4000002-1111-4222-8333-444444444444"
	const launchTok = "tok-codex-a4-0123456789abcdef"

	srvSock := startFakeCodexAppServer(t, "codex_cli_rs/0.174.0")

	homeDir := t.TempDir()
	sockDir, err := os.MkdirTemp("", "cd-a4-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	layout, err := daemon.ResolveLayout(daemon.PathOptions{
		Home:      homeDir,
		MachineID: "aabbccddeeff",
		TmpBase:   sockDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.EnsureStateDir(); err != nil {
		t.Fatal(err)
	}
	ds, err := daemon.NewServer(daemon.ServerConfig{
		Layout:      layout,
		Build:       proto.BuildInfo{Version: "test", Release: 100},
		Gateway:     "gw.test",
		IdleTimeout: 5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := Register(ds, ServiceOptions{
		CodexSocketPathFn: func(string) string { return srvSock.sockPath },
	})
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, serveCancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() { serveDone <- ds.Serve(serveCtx) }()
	t.Cleanup(func() {
		serveCancel()
		<-serveDone
	})

	// Wait for socket to be ready.
	var conn net.Conn
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conn, err = net.Dial("unix", layout.SocketPath)
		if err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial corrald socket: %v", err)
	}

	var reqSeq atomic.Uint64
	sendWatch := func(c net.Conn, seq uint64, threads []proto.CodexWatchThread) proto.CodexWatchThreadsResult {
		t.Helper()
		id := reqSeq.Add(1)
		raw, _ := json.Marshal(proto.CodexWatchThreadsParams{Seq: seq, Threads: threads})
		if err := proto.WriteJSON(c, proto.Request{ID: id, Method: proto.MethodCodexWatchThreads, Params: raw}); err != nil {
			t.Fatalf("write req: %v", err)
		}
		var resp proto.Response
		if err := proto.ReadJSON(c, &resp); err != nil {
			t.Fatalf("read resp: %v", err)
		}
		if resp.Error != nil {
			t.Fatalf("unexpected rpc error: %+v", resp.Error)
		}
		var res proto.CodexWatchThreadsResult
		if err := json.Unmarshal(resp.Result, &res); err != nil {
			t.Fatalf("unmarshal res: %v", err)
		}
		return res
	}

	// Send Seq=5 with 1 thread, then stale Seq=3 with empty threads -> Seq=3 must be dropped.
	res := sendWatch(conn, 5, []proto.CodexWatchThread{{ThreadID: t1, LaunchToken: launchTok}})
	if res.WatchedThreads != 1 {
		t.Fatalf("Seq=5 WatchedThreads = %d, want 1", res.WatchedThreads)
	}
	res = sendWatch(conn, 3, nil)
	if res.WatchedThreads != 1 {
		t.Fatalf("stale Seq=3 should be dropped (want 1), got %d", res.WatchedThreads)
	}
	if svc.CodexBridge().WatchedCount() != 1 {
		t.Fatalf("WatchedCount after stale Seq=3 = %d, want 1", svc.CodexBridge().WatchedCount())
	}

	// Fire a newer Seq=6 and immediately close the connection -> must cleanly detach to 0.
	raw, _ := json.Marshal(proto.CodexWatchThreadsParams{
		Seq: 6,
		Threads: []proto.CodexWatchThread{
			{ThreadID: t1, LaunchToken: launchTok},
			{ThreadID: t2, LaunchToken: launchTok},
		},
	})
	_ = proto.WriteJSON(conn, proto.Request{ID: reqSeq.Add(1), Method: proto.MethodCodexWatchThreads, Params: raw})
	_ = conn.Close()

	waitDetach := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitDetach) {
		if svc.CodexBridge().WatchedCount() == 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("expected WatchedCount to reach 0 after client disconnect, got %d", svc.CodexBridge().WatchedCount())
}

// TestCodexBridgeWriteTimeoutDoesNotBlockForever covers A10 (part 1):
// writeJSON enforces a bounded write timeout when a peer stops reading.
func TestCodexBridgeWriteTimeoutDoesNotBlockForever(t *testing.T) {
	dir, err := os.MkdirTemp(os.TempDir(), "cxas-a10-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "wedge.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	// Server accepts WS upgrade and never reads from ws.
	holdPeer := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		<-holdPeer
	})
	httpSrv := &http.Server{Handler: mux}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() {
		close(holdPeer)
		_ = httpSrv.Close()
	})

	perms := NewPermissionRegistry(PermissionRegistryOptions{})
	defer perms.Close()
	bridge := NewCodexBridge(CodexBridgeOptions{
		Home:         "/tmp/codex-a10-home",
		CheckUID:     false,
		Perms:        perms,
		SocketPathFn: func(string) string { return sockPath },
		WriteTimeout: 120 * time.Millisecond,
	})
	defer bridge.Close()

	cl := newCodexSocketClient(bridge, bridge.defaultCodexHome(), nil)
	ws, err := dialCodexUnixWebSocket(context.Background(), sockPath, 2*time.Second, false, 0)
	if err != nil {
		t.Fatalf("dial wedged server: %v", err)
	}
	defer ws.CloseNow()

	// Saturate the unix socket send buffer using context.Background() (no caller deadline)
	// so writeJSON itself must bound the write via bridge.writeTimeout.
	big := map[string]any{"pad": strings.Repeat("x", 128*1024)}
	start := time.Now()
	var writeErr error
	for i := 0; i < 64; i++ {
		if err := cl.writeJSON(context.Background(), ws, big); err != nil {
			writeErr = err
			break
		}
	}
	elapsed := time.Since(start)
	if writeErr == nil {
		t.Fatal("expected writeJSON to fail with timeout against non-reading peer")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("writeJSON took too long (%v); expected bounded timeout", elapsed)
	}
}

// TestPermissionDecideExternalRespondDisconnectReturnsAlreadyResolvedDisconnected reproduces Review-C #2:
// when an external permission respond callback fails on write disconnect and records
// PermissionReasonDisconnected, Decide must return ErrAlreadyResolved("disconnected") rather than ErrInternal.
func TestPermissionDecideExternalRespondDisconnectReturnsAlreadyResolvedDisconnected(t *testing.T) {
	perms := NewPermissionRegistry(PermissionRegistryOptions{})
	defer perms.Close()

	id, ok := perms.RegisterExternal(proto.PermissionRequestInfo{
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: "tok-c2-disconnect-0123456789ab",
		SessionID:   "c2000001-1111-4222-8333-444444444444",
		ToolName:    proto.CodexToolCommand,
		ToolInput:   json.RawMessage(`{"command":"ls","available_decisions":["accept","cancel"]}`),
	}, "codex:/home:c2:n:1", nil, func(proto.PermissionDecideParams) error {
		return errors.New("codex app-server connection replaced or disconnected")
	})
	if !ok || id == "" {
		t.Fatal("RegisterExternal failed")
	}

	_, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       id,
		Behavior: proto.PermissionBehaviorAllow,
	})
	if rpcErr == nil {
		t.Fatal("expected error from Decide when respond fails")
	}
	if rpcErr.Code != proto.ErrAlreadyResolved || rpcErr.Message != proto.PermissionReasonDisconnected {
		t.Fatalf("expected ErrAlreadyResolved(%q), got code=%q message=%q", proto.PermissionReasonDisconnected, rpcErr.Code, rpcErr.Message)
	}
}

// TestCodexBridgeRejectsSymlinkOutsideCodexHomeAndAllowsInside reproduces Review-C #3 (part 1):
// After EvalSymlinks on the control socket path, the resolved path must remain inside the
// resolved allowed Codex directory; symlinks escaping outside (including sibling prefix dirs)
// must be rejected before dialing and logged, while symlinks staying within the Codex dir
// (including when the Codex dir itself is a symlink) dial the resolved target.
func TestCodexBridgeRejectsSymlinkOutsideCodexHomeAndAllowsInside(t *testing.T) {
	const threadID = "c3000001-1111-4222-8333-444444444444"
	const launchTok = "tok-codex-c3-0123456789abcdef"

	baseDir, err := os.MkdirTemp("", "c3-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(baseDir) })

	// Helper to start a unix websocket listener at an explicit short socket path.
	listenWS := func(sockPath string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatalf("listen %s: %v", sockPath, err)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer ws.CloseNow()
			<-r.Context().Done()
		})
		srv := &http.Server{Handler: mux}
		go func() { _ = srv.Serve(ln) }()
		t.Cleanup(func() {
			_ = srv.Close()
			_ = ln.Close()
		})
	}

	homeDir := filepath.Join(baseDir, "h")
	codexDir := filepath.Join(homeDir, ".codex")
	siblingDir := filepath.Join(homeDir, ".codex2")
	outsideSock := filepath.Join(baseDir, "out.sock")
	siblingSock := filepath.Join(siblingDir, "s.sock")
	insideSock := filepath.Join(codexDir, "r", "in.sock")
	listenWS(outsideSock)
	listenWS(siblingSock)
	listenWS(insideSock)

	ctlDir := filepath.Join(codexDir, "app-server-control")
	if err := os.MkdirAll(ctlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ctlSock := filepath.Join(ctlDir, "app-server-control.sock")

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	perms := NewPermissionRegistry(PermissionRegistryOptions{})
	defer perms.Close()

	var dialed []string
	bridge := NewCodexBridge(CodexBridgeOptions{
		Home:     homeDir,
		UID:      uint32(os.Getuid()),
		CheckUID: true,
		Perms:    perms,
		Logger:   logger,
	})
	defer bridge.Close()
	bridge.dialFn = func(ctx context.Context, sp string, to time.Duration, checkUID bool, uid uint32) (*websocket.Conn, error) {
		dialed = append(dialed, sp)
		return dialCodexUnixWebSocket(ctx, sp, to, checkUID, uid)
	}

	// 1. Symlink pointing completely outside codexDir -> MUST reject & log, MUST NOT dial.
	if err := os.Symlink(outsideSock, ctlSock); err != nil {
		t.Fatal(err)
	}
	cl := newCodexSocketClient(bridge, codexDir, map[string]string{threadID: launchTok})
	if ws, err := cl.dialControlSocket(context.Background()); err == nil {
		_ = ws.CloseNow()
		t.Fatal("expected symlink pointing outside codex dir to be rejected")
	}
	if len(dialed) != 0 {
		t.Fatalf("must not dial symlink outside codex dir, dialed=%v", dialed)
	}
	if !strings.Contains(logBuf.String(), "outside") {
		t.Fatalf("expected rejection reason logged, got log=%q", logBuf.String())
	}

	// 2. Symlink pointing to sibling directory with matching prefix (.codex2) -> MUST reject.
	_ = os.Remove(ctlSock)
	if err := os.Symlink(siblingSock, ctlSock); err != nil {
		t.Fatal(err)
	}
	if ws, err := cl.dialControlSocket(context.Background()); err == nil {
		_ = ws.CloseNow()
		t.Fatal("expected symlink pointing to sibling prefix dir (.codex2) to be rejected")
	}
	if len(dialed) != 0 {
		t.Fatalf("must not dial sibling dir symlink, dialed=%v", dialed)
	}

	// 3. Symlink staying INSIDE codexDir -> MUST succeed and dial the resolved path.
	_ = os.Remove(ctlSock)
	if err := os.Symlink(insideSock, ctlSock); err != nil {
		t.Fatal(err)
	}
	wantInside, err := filepath.EvalSymlinks(insideSock)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := cl.dialControlSocket(context.Background())
	if err != nil {
		t.Fatalf("expected symlink inside codex dir to succeed, got %v", err)
	}
	_ = ws.CloseNow()
	if len(dialed) != 1 || dialed[0] != wantInside {
		t.Fatalf("expected resolved inside path %q dialed, got %v", wantInside, dialed)
	}

	// 4. When codexHome itself is a symlink to realDir, socket inside realDir -> MUST succeed.
	linkHome := filepath.Join(baseDir, "lh")
	if err := os.MkdirAll(linkHome, 0o700); err != nil {
		t.Fatal(err)
	}
	codexLink := filepath.Join(linkHome, ".codex")
	if err := os.Symlink(codexDir, codexLink); err != nil {
		t.Fatal(err)
	}
	dialed = nil
	bridgeLink := NewCodexBridge(CodexBridgeOptions{
		Home:     linkHome,
		UID:      uint32(os.Getuid()),
		CheckUID: true,
		Perms:    perms,
		Logger:   logger,
	})
	defer bridgeLink.Close()
	bridgeLink.dialFn = func(ctx context.Context, sp string, to time.Duration, checkUID bool, uid uint32) (*websocket.Conn, error) {
		dialed = append(dialed, sp)
		return dialCodexUnixWebSocket(ctx, sp, to, checkUID, uid)
	}
	clLink := newCodexSocketClient(bridgeLink, codexLink, map[string]string{threadID: launchTok})
	ws2, err := clLink.dialControlSocket(context.Background())
	if err != nil {
		t.Fatalf("expected symlinked codexHome containing socket to succeed, got %v", err)
	}
	_ = ws2.CloseNow()
	if len(dialed) != 1 || dialed[0] != wantInside {
		t.Fatalf("expected resolved path %q dialed for symlinked codexHome, got %v", wantInside, dialed)
	}
}

// TestServiceCodexWatchThreadsSlowUnsubscribeDoesNotHoldConnLock reproduces Review-C #5 (part 1)
// on the host side: removing the last subscription must detach the socket client under st.mu and
// release st.mu BEFORE waiting on thread/unsubscribe and socket shutdown, so a subsequent update
// on the same connection is not blocked behind slow unsubscribe I/O.
func TestServiceCodexWatchThreadsSlowUnsubscribeDoesNotHoldConnLock(t *testing.T) {
	const t1 = "c5200001-1111-4222-8333-444444444444"
	const t2 = "c5200002-1111-4222-8333-444444444444"
	const launchTok1 = "tok-codex-c5-1-0123456789abcdef"
	const launchTok2 = "tok-codex-c5-2-0123456789abcdef"

	// Custom slow-unsubscribe fake Codex app-server.
	sockDir, err := os.MkdirTemp("", "c5u-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	codexSock := filepath.Join(sockDir, "app.sock")
	ln, err := net.Listen("unix", codexSock)
	if err != nil {
		t.Fatal(err)
	}

	resumed := make(chan string, 8)
	unsubStarted := make(chan struct{})
	releaseUnsub := make(chan struct{})
	var unsubOnce sync.Once

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		ctx := r.Context()
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(data, &msg) != nil || msg.Method == "" {
				continue
			}
			switch msg.Method {
			case "initialize":
				resp, _ := json.Marshal(map[string]any{"id": msg.ID, "result": map[string]any{"userAgent": "codex_cli_rs/0.174.0"}})
				_ = ws.Write(ctx, websocket.MessageText, resp)
			case "thread/resume":
				var p struct {
					ThreadID string `json:"threadId"`
				}
				_ = json.Unmarshal(msg.Params, &p)
				resp, _ := json.Marshal(map[string]any{"id": msg.ID, "result": map[string]any{"thread": map[string]any{"id": p.ThreadID}}})
				_ = ws.Write(ctx, websocket.MessageText, resp)
				select {
				case resumed <- p.ThreadID:
				default:
				}
			case "thread/unsubscribe":
				unsubOnce.Do(func() { close(unsubStarted) })
				select {
				case <-releaseUnsub:
				case <-ctx.Done():
					return
				}
				resp, _ := json.Marshal(map[string]any{"id": msg.ID, "result": map[string]any{}})
				_ = ws.Write(ctx, websocket.MessageText, resp)
			}
		}
	})
	httpSrv := &http.Server{Handler: mux}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() {
		_ = httpSrv.Close()
		_ = ln.Close()
	})

	homeDir := t.TempDir()
	layout, err := daemon.ResolveLayout(daemon.PathOptions{
		Home:      homeDir,
		MachineID: "aabbccddeeff",
		TmpBase:   sockDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.EnsureStateDir(); err != nil {
		t.Fatal(err)
	}
	ds, err := daemon.NewServer(daemon.ServerConfig{
		Layout:      layout,
		Build:       proto.BuildInfo{Version: "test", Release: 100},
		Gateway:     "gw.test",
		IdleTimeout: 5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := Register(ds, ServiceOptions{
		CodexSocketPathFn: func(string) string { return codexSock },
	})
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, serveCancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() { serveDone <- ds.Serve(serveCtx) }()
	t.Cleanup(func() {
		serveCancel()
		<-serveDone
	})

	var conn net.Conn
	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		conn, err = net.Dial("unix", layout.SocketPath)
		if err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial daemon: %v", err)
	}
	defer conn.Close()

	// Step 1: watch t1 (seq=1) and wait for thread/resume.
	p1, _ := json.Marshal(proto.CodexWatchThreadsParams{
		Seq:     1,
		Threads: []proto.CodexWatchThread{{ThreadID: t1, LaunchToken: launchTok1}},
	})
	if err := proto.WriteJSON(conn, proto.Request{ID: 1, Method: proto.MethodCodexWatchThreads, Params: p1}); err != nil {
		t.Fatal(err)
	}
	var resp proto.Response
	if err := proto.ReadJSON(conn, &resp); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-resumed:
		if got != t1 {
			t.Fatalf("resumed %q, want %q", got, t1)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for t1 resume")
	}
	// Wait until codexSocketClient records t1 in c.subscribed after processing the resume response.
	subDL := time.Now().Add(2 * time.Second)
	for time.Now().Before(subDL) {
		svc.CodexBridge().mu.Lock()
		cl := svc.CodexBridge().clients[svc.CodexBridge().defaultCodexHome()]
		svc.CodexBridge().mu.Unlock()
		if cl != nil {
			cl.mu.Lock()
			ok := cl.subscribed[t1]
			cl.mu.Unlock()
			if ok {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Step 2: send empty watch list (seq=2) -> triggers slow unsubscribe & client stop.
	p2, _ := json.Marshal(proto.CodexWatchThreadsParams{Seq: 2, Threads: nil})
	if err := proto.WriteJSON(conn, proto.Request{ID: 2, Method: proto.MethodCodexWatchThreads, Params: p2}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-unsubStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for thread/unsubscribe to start")
	}

	// Step 3: while w2 is blocked waiting for thread/unsubscribe to finish, send seq=3 [t2]
	// on the SAME daemon connection. w3 MUST complete immediately without blocking on st.mu!
	p3, _ := json.Marshal(proto.CodexWatchThreadsParams{
		Seq:     3,
		Threads: []proto.CodexWatchThread{{ThreadID: t2, LaunchToken: launchTok2}},
	})
	if err := proto.WriteJSON(conn, proto.Request{ID: 3, Method: proto.MethodCodexWatchThreads, Params: p3}); err != nil {
		t.Fatal(err)
	}

	gotW3 := make(chan proto.Response, 1)
	go func() {
		for {
			var r proto.Response
			if err := proto.ReadJSON(conn, &r); err != nil {
				return
			}
			if r.ID == 3 {
				gotW3 <- r
				return
			}
		}
	}()

	select {
	case r3 := <-gotW3:
		if r3.Error != nil {
			close(releaseUnsub)
			t.Fatalf("w3 returned error: %+v", r3.Error)
		}
	case <-time.After(500 * time.Millisecond):
		close(releaseUnsub)
		t.Fatal("w3 was blocked while w2 held st.mu waiting for slow thread/unsubscribe")
	}

	close(releaseUnsub)
	select {
	case got := <-resumed:
		if got != t2 {
			t.Fatalf("expected t2 resumed, got %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for t2 resume")
	}
	if n := svc.CodexBridge().WatchedCount(); n != 1 {
		t.Fatalf("WatchedCount = %d, want 1", n)
	}
}
