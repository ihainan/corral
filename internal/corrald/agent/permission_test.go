//go:build linux

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
)

// lockedLogBuf is the daemon's log as the tests read it while the daemon
// still writes to it from its connection goroutines.
type lockedLogBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLogBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLogBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func setupPermTestDaemon(t *testing.T, opts ServiceOptions) (*daemon.Server, *Service, string, *lockedLogBuf) {
	t.Helper()
	home := t.TempDir()
	logBuf := &lockedLogBuf{}
	srv, svc, _, _ := startTestDaemonWithAgent(t, home, opts, logBuf)
	return srv, svc, home, logBuf
}

func TestPermissionRegistryFirstDecisionWinsAndNeverLogsInput(t *testing.T) {
	srv, svc, _, logBuf := setupPermTestDaemon(t, ServiceOptions{
		PermissionHoldTimeout: 5 * time.Second,
	})
	_ = srv

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var events []proto.Event
	var evMu sync.Mutex
	reg := NewPermissionRegistry(PermissionRegistryOptions{
		Emit: func(eventName string, data any) (proto.Event, error) {
			b, _ := json.Marshal(data)
			ev := proto.Event{Event: eventName, Data: b}
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
			return ev, nil
		},
		Logger:      srv.Logger(),
		HoldTimeout: 5 * time.Second,
	})
	_ = svc

	secretInput := `{"command":"echo TOP_SECRET_TOKEN_987654"}`
	resCh := make(chan proto.PermissionRegisterResult, 1)
	go func() {
		res, _ := reg.Register(ctx, nil, proto.PermissionRegisterParams{
			SessionID: "sess-1",
			ToolName:  "Bash",
			ToolInput: json.RawMessage(secretInput),
		})
		resCh <- res
	}()

	var reqID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list := reg.List()
		if len(list) == 1 {
			reqID = list[0].ID
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if reqID == "" {
		t.Fatal("timed out waiting for pending permission request")
	}

	// First decision wins.
	d1, rpcErr := reg.Decide(proto.PermissionDecideParams{
		ID:       reqID,
		Behavior: proto.PermissionBehaviorAllow,
	})
	if rpcErr != nil || d1 == nil || !d1.OK {
		t.Fatalf("first Decide failed: res=%v err=%v", d1, rpcErr)
	}

	// Second decision gets already_resolved.
	_, rpcErr2 := reg.Decide(proto.PermissionDecideParams{
		ID:       reqID,
		Behavior: proto.PermissionBehaviorDeny,
		Message:  "too late",
	})
	if rpcErr2 == nil || rpcErr2.Code != proto.ErrAlreadyResolved {
		t.Fatalf("second Decide err = %v, want already_resolved", rpcErr2)
	}

	select {
	case res := <-resCh:
		if res.Action != proto.PermissionActionDecision {
			t.Fatalf("action = %q, want decision", res.Action)
		}
		want := `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}`
		if string(res.Output) != want {
			t.Fatalf("output = %s, want %s", string(res.Output), want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for hook register to unblock")
	}

	if strings.Contains(logBuf.String(), "TOP_SECRET_TOKEN_987654") {
		t.Fatalf("corrald log leaked tool_input content: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), reqID) || !strings.Contains(logBuf.String(), "Bash") {
		t.Fatalf("corrald log missing id/tool: %s", logBuf.String())
	}
}

func TestPermissionRegistryTerminalResolutionViaTranscript(t *testing.T) {
	_, svc, home, _ := setupPermTestDaemon(t, ServiceOptions{
		PermissionHoldTimeout:  5 * time.Second,
		PermissionPollInterval: 30 * time.Millisecond,
	})

	projDir := filepath.Join(home, ".claude", "projects", "testproj")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(projDir, "11111111-1111-1111-1111-111111111111.jsonl")
	initial := `{"type":"user","message":{"content":"run ls"}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_term_1","name":"Bash","input":{"command":"ls -la"}}]}}` + "\n"
	if err := os.WriteFile(logPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resCh := make(chan proto.PermissionRegisterResult, 1)
	go func() {
		res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
			SessionID:      "11111111-1111-1111-1111-111111111111",
			TranscriptPath: logPath,
			ToolName:       "Bash",
			ToolInput:      json.RawMessage(`{"command":"ls -la"}`),
		})
		resCh <- res
	}()

	var reqID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list := svc.Permissions().List()
		if len(list) == 1 {
			reqID = list[0].ID
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if reqID == "" {
		t.Fatal("request did not register")
	}

	// Simulate user answering in the terminal: tool_result appended to transcript.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_term_1","content":"file.txt"}]}}` + "\n")
	_ = f.Close()

	select {
	case res := <-resCh:
		if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTerminal {
			t.Fatalf("got (%q, %q), want (release, terminal)", res.Action, res.Reason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hook was not released after transcript tool_result")
	}

	// Late decide after terminal resolution returns already_resolved with clear terminal message.
	_, rpcErr := svc.Permissions().Decide(proto.PermissionDecideParams{
		ID:       reqID,
		Behavior: proto.PermissionBehaviorAllow,
	})
	if rpcErr == nil || rpcErr.Code != proto.ErrAlreadyResolved || !strings.Contains(rpcErr.Message, "already answered in the terminal") {
		t.Fatalf("late Decide err = %v, want already_resolved(already answered in the terminal)", rpcErr)
	}
}

func TestPermissionRegistryClosedConnectionCleansUp(t *testing.T) {
	srv, svc, _, _ := setupPermTestDaemon(t, ServiceOptions{
		PermissionHoldTimeout: 5 * time.Second,
	})
	sockPath := srv.Layout().SocketPath

	// Connect a gateway subscriber to observe permission.resolved event.
	gwConn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("dial gw: %v", err)
	}
	defer gwConn.Close()
	_ = proto.WriteJSON(gwConn, proto.Request{
		ID:     1,
		Method: proto.MethodDaemonHello,
		Params: json.RawMessage(`{"gateway":"gw-test","gateway_version":"dev","proto_min":1,"proto_max":1,"client":{"corral_user":"alice","host_id":"h1"}}`),
	})
	var helloEnv proto.Envelope
	_ = gwConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := proto.ReadJSON(gwConn, &helloEnv); err != nil {
		t.Fatalf("read hello: %v", err)
	}

	// Connect hook client and send permission.register, then close it abruptly.
	hookConn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("dial hook: %v", err)
	}
	params, _ := json.Marshal(proto.PermissionRegisterParams{
		SessionID: "sess-close",
		ToolName:  "Bash",
		ToolInput: json.RawMessage(`{"command":"sleep 1"}`),
	})
	if err := proto.WriteJSON(hookConn, proto.Request{ID: 1, Method: proto.MethodPermissionRegister, Params: params}); err != nil {
		t.Fatalf("write register: %v", err)
	}

	// Wait for gateway to receive permission.request event.
	var reqID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_ = gwConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var ev proto.Envelope
		if err := proto.ReadJSON(gwConn, &ev); err != nil {
			t.Fatalf("read event: %v", err)
		}
		if ev.Event == proto.EventPermissionRequest {
			var info proto.PermissionRequestInfo
			_ = json.Unmarshal(ev.Data, &info)
			reqID = info.ID
			break
		}
	}
	if reqID == "" {
		t.Fatal("gateway did not receive permission.request")
	}

	// Close hook connection -> registry must clean up and publish permission.resolved(closed).
	_ = hookConn.Close()

	resolved := false
	for time.Now().Before(deadline) {
		_ = gwConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var ev proto.Envelope
		if err := proto.ReadJSON(gwConn, &ev); err != nil {
			t.Fatalf("read resolved event: %v", err)
		}
		if ev.Event == proto.EventPermissionResolved {
			var data proto.PermissionResolvedEventData
			_ = json.Unmarshal(ev.Data, &data)
			if data.ID == reqID && data.Reason == proto.PermissionReasonClosed {
				resolved = true
				break
			}
		}
	}
	if !resolved {
		t.Fatal("did not receive permission.resolved(closed) after hook disconnect")
	}
	if len(svc.Permissions().List()) != 0 {
		t.Fatalf("pending list not empty after hook close: %v", svc.Permissions().List())
	}
}

func TestPermissionRegistryDeadlineAndCap(t *testing.T) {
	t.Run("deadline releases hook", func(t *testing.T) {
		reg := NewPermissionRegistry(PermissionRegistryOptions{
			HoldTimeout: 80 * time.Millisecond,
		})
		res, rpcErr := reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
			SessionID: "sess-dl",
			ToolName:  "Bash",
			ToolInput: json.RawMessage(`{"command":"ls"}`),
		})
		if rpcErr != nil {
			t.Fatalf("unexpected rpcErr: %v", rpcErr)
		}
		if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTimeout {
			t.Fatalf("got (%q, %q), want (release, timeout)", res.Action, res.Reason)
		}
		if len(reg.List()) != 0 {
			t.Fatalf("expected 0 pending after deadline, got %d", len(reg.List()))
		}
	})

	t.Run("cap refuses excess requests with release", func(t *testing.T) {
		const capN = 3
		reg := NewPermissionRegistry(PermissionRegistryOptions{
			MaxPending:  capN,
			HoldTimeout: 5 * time.Second,
		})
		defer reg.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		for i := 0; i < capN; i++ {
			go func() {
				_, _ = reg.Register(ctx, nil, proto.PermissionRegisterParams{
					SessionID: "sess-cap",
					ToolName:  "Bash",
					ToolInput: json.RawMessage(`{"command":"ls"}`),
				})
			}()
		}
		deadline := time.Now().Add(3 * time.Second)
		for len(reg.List()) < capN && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if len(reg.List()) != capN {
			t.Fatalf("got %d pending, want %d", len(reg.List()), capN)
		}

		// 4th request exceeds cap -> released immediately with no output.
		res, rpcErr := reg.Register(ctx, nil, proto.PermissionRegisterParams{
			SessionID: "sess-cap",
			ToolName:  "Bash",
			ToolInput: json.RawMessage(`{"command":"ls"}`),
		})
		if rpcErr != nil {
			t.Fatalf("unexpected rpcErr: %v", rpcErr)
		}
		if res.Action != proto.PermissionActionRelease || res.Reason != proto.ErrCapacityFull {
			t.Fatalf("excess request got (%q, %q), want (release, capacity_full)", res.Action, res.Reason)
		}
	})
}

func TestPermissionRegistryRejectsUpdatedInputForNonAskTools(t *testing.T) {
	reg := NewPermissionRegistry(PermissionRegistryOptions{
		HoldTimeout: 5 * time.Second,
	})
	defer reg.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go func() {
		_, _ = reg.Register(ctx, nil, proto.PermissionRegisterParams{
			LaunchToken: "tok_updatedInput_test_123456",
			SessionID:   "sess-upd",
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"ls"}`),
		})
	}()

	var reqID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if list := reg.List(); len(list) == 1 {
			reqID = list[0].ID
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if reqID == "" {
		t.Fatal("request did not register")
	}

	// updatedInput on Bash allow MUST be rejected without resolving the request.
	_, rpcErr := reg.Decide(proto.PermissionDecideParams{
		ID:           reqID,
		Behavior:     proto.PermissionBehaviorAllow,
		UpdatedInput: json.RawMessage(`{"command":"rm -rf /"}`),
	})
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidParams {
		t.Fatalf("Bash allow with updatedInput err = %v, want invalid_params", rpcErr)
	}
	if len(reg.List()) != 1 {
		t.Fatal("rejected Decide unexpectedly removed pending request")
	}

	// updatedInput on deny MUST also be rejected.
	_, rpcErr = reg.Decide(proto.PermissionDecideParams{
		ID:           reqID,
		Behavior:     proto.PermissionBehaviorDeny,
		Message:      "nope",
		UpdatedInput: json.RawMessage(`{"command":"ls"}`),
	})
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidParams {
		t.Fatalf("deny with updatedInput err = %v, want invalid_params", rpcErr)
	}

	// Clean allow without updatedInput succeeds.
	res, rpcErr := reg.Decide(proto.PermissionDecideParams{
		ID:       reqID,
		Behavior: proto.PermissionBehaviorAllow,
	})
	if rpcErr != nil || res == nil || !res.OK {
		t.Fatalf("clean allow failed: res=%v err=%v", res, rpcErr)
	}
}

func TestPermissionRegistrySizeCapsAdmissionBeforeWorkAnd32MaximalList(t *testing.T) {
	srv, svc, home, logBuf := setupPermTestDaemon(t, ServiceOptions{
		PermissionMaxPending:  DefaultPermissionMaxPending,
		PermissionHoldTimeout: 30 * time.Second,
	})
	sockPath := srv.Layout().SocketPath

	// Create a transcript file so we can verify rejected requests don't trigger work.
	projDir := filepath.Join(home, ".claude", "projects", "p1")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(projDir, "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa.jsonl")
	if err := os.WriteFile(logPath, []byte(`{"type":"user","message":{"content":"hi"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Over tool_input cap (>256 KiB) rejected synchronously in Admit before goroutine/transcript read.
	oversizedInput := `{"command":"` + strings.Repeat("x", proto.MaxPermissionToolInputBytes) + `"}`
	rawOver, _ := json.Marshal(proto.PermissionRegisterParams{
		LaunchToken:    "tok_oversized_check_12345678",
		SessionID:      "sess-over",
		TranscriptPath: logPath,
		ToolName:       "Bash",
		ToolInput:      json.RawMessage(oversizedInput),
	})
	_, admitRes, admitErr, handled := svc.Permissions().Admit(context.Background(), nil, rawOver)
	if !handled || admitErr != nil {
		t.Fatalf("oversized Admit = (%v, %v, handled=%v), want handled release", admitRes, admitErr, handled)
	}
	rr, ok := admitRes.(proto.PermissionRegisterResult)
	if !ok || rr.Action != proto.PermissionActionRelease || rr.Reason != "input_too_large" {
		t.Fatalf("oversized admit result = %+v, want release(input_too_large)", admitRes)
	}

	// 2. Invalid tool_name rejected before logging (never appears in corrald log).
	rawBadTool, _ := json.Marshal(proto.PermissionRegisterParams{
		LaunchToken: "tok_badtool_check_1234567890",
		SessionID:   "sess-bad",
		ToolName:    "BAD TOOL\nINJECTED_LOG_MARKER",
		ToolInput:   json.RawMessage(`{"x":1}`),
	})
	_, badRes, badErr, badHandled := svc.Permissions().Admit(context.Background(), nil, rawBadTool)
	if !badHandled || badErr != nil {
		t.Fatalf("invalid tool Admit = (%v, %v, %v)", badRes, badErr, badHandled)
	}
	if strings.Contains(logBuf.String(), "INJECTED_LOG_MARKER") {
		t.Fatalf("invalid tool_name leaked into corrald log: %s", logBuf.String())
	}

	// 3. Register 32 maximal requests (each with 256 KiB tool_input) over real Unix sockets.
	// Build an exact 256 KiB JSON payload: {"command":"..."} -> 14 bytes overhead.
	maxCmd := strings.Repeat("a", proto.MaxPermissionToolInputBytes-14)
	maxToolInput := json.RawMessage(`{"command":"` + maxCmd + `"}`)
	if len(maxToolInput) != proto.MaxPermissionToolInputBytes {
		t.Fatalf("maxToolInput len = %d, want %d", len(maxToolInput), proto.MaxPermissionToolInputBytes)
	}

	const N = DefaultPermissionMaxPending
	hookConns := make([]*net.UnixConn, 0, N)
	defer func() {
		for _, c := range hookConns {
			_ = c.Close()
		}
	}()

	secretTokenPrefix := "tok_max32_secret_"
	for i := 0; i < N; i++ {
		c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sockPath, Net: "unix"})
		if err != nil {
			t.Fatalf("dial hook %d: %v", i, err)
		}
		hookConns = append(hookConns, c)
		tok := secretTokenPrefix + strings.Repeat("0", 10) + string(rune('a'+(i%26))) + string(rune('A'+(i/26)))
		params, _ := json.Marshal(proto.PermissionRegisterParams{
			LaunchToken: tok,
			SessionID:   "sess-max32",
			ToolName:    "Bash",
			ToolInput:   maxToolInput,
		})
		if err := proto.WriteJSON(c, proto.Request{ID: 1, Method: proto.MethodPermissionRegister, Params: params}); err != nil {
			t.Fatalf("write register %d: %v", i, err)
		}
	}

	deadline := time.Now().Add(5 * time.Second)
	for len(svc.Permissions().List()) < N && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if got := len(svc.Permissions().List()); got != N {
		t.Fatalf("registered %d pending requests, want %d", got, N)
	}

	// Verify launch tokens are NEVER logged by corrald.
	if strings.Contains(logBuf.String(), secretTokenPrefix) {
		t.Fatalf("corrald log leaked launch_token: %s", logBuf.String())
	}

	// 4. 33rd request is rejected synchronously in Admit with capacity_full.
	raw33, _ := json.Marshal(proto.PermissionRegisterParams{
		LaunchToken: "tok_33rd_request_1234567890",
		SessionID:   "sess-33",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo 33"}`),
	})
	_, res33, err33, handled33 := svc.Permissions().Admit(context.Background(), nil, raw33)
	if !handled33 || err33 != nil {
		t.Fatalf("33rd Admit = (%v, %v, handled=%v)", res33, err33, handled33)
	}
	if r33, ok := res33.(proto.PermissionRegisterResult); !ok || r33.Action != proto.PermissionActionRelease || r33.Reason != proto.ErrCapacityFull {
		t.Fatalf("33rd Admit result = %+v, want release(capacity_full)", res33)
	}

	// 5. Paginated permission.list over a real socket must return all 32 maximal
	// requests without exceeding MaxFrameSize or closing the connection.
	gwConn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("dial gw: %v", err)
	}
	defer gwConn.Close()

	var (
		all    []proto.PermissionRequestInfo
		cursor string
		pages  int
		reqSeq uint64
	)
	for {
		pages++
		if pages > 20 {
			t.Fatal("permission.list pagination did not terminate")
		}
		reqSeq++
		var rawParams json.RawMessage
		if cursor != "" {
			rawParams, _ = json.Marshal(proto.PermissionListParams{Cursor: cursor})
		}
		_ = gwConn.SetDeadline(time.Now().Add(5 * time.Second))
		if err := proto.WriteJSON(gwConn, proto.Request{
			ID:     reqSeq,
			Method: proto.MethodPermissionList,
			Params: rawParams,
		}); err != nil {
			t.Fatalf("write permission.list page %d: %v", pages, err)
		}
		var env proto.Envelope
		if err := proto.ReadJSON(gwConn, &env); err != nil {
			t.Fatalf("read permission.list page %d failed (connection closed?): %v", pages, err)
		}
		if env.Error != nil {
			t.Fatalf("permission.list page %d rpc error: %v", pages, env.Error)
		}
		var pageRes proto.PermissionListResult
		if err := json.Unmarshal(env.Result, &pageRes); err != nil {
			t.Fatalf("unmarshal page %d: %v", pages, err)
		}
		all = append(all, pageRes.Requests...)
		if pageRes.NextCursor == "" {
			break
		}
		cursor = pageRes.NextCursor
	}
	if pages < 2 {
		t.Fatalf("expected pagination across multiple frames for 32x256KiB requests, got %d page(s)", pages)
	}
	if len(all) != N {
		t.Fatalf("paginated permission.list returned %d requests, want %d", len(all), N)
	}

	// Connection must remain open and usable for subsequent RPCs.
	reqSeq++
	if err := proto.WriteJSON(gwConn, proto.Request{ID: reqSeq, Method: proto.MethodDaemonHealth}); err != nil {
		t.Fatalf("write health after list: %v", err)
	}
	var pingEnv proto.Envelope
	if err := proto.ReadJSON(gwConn, &pingEnv); err != nil || pingEnv.Error != nil {
		t.Fatalf("connection unhealthy after 32 maximal list: env=%+v err=%v", pingEnv, err)
	}
}

func TestPermissionRegistryTerminalAnsweredFirstSynchronousCheck(t *testing.T) {
	// Long poll interval ensures background poller NEVER triggers during this test;
	// Decide MUST synchronously inspect the transcript before accepting.
	_, svc, home, _ := setupPermTestDaemon(t, ServiceOptions{
		PermissionHoldTimeout:  30 * time.Second,
		PermissionPollInterval: time.Hour,
	})

	projDir := filepath.Join(home, ".claude", "projects", "sync-check")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(projDir, "22222222-2222-2222-2222-222222222222.jsonl")
	initial := `{"type":"user","message":{"content":"run date"}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_sync_1","name":"Bash","input":{"command":"date"}}]}}` + "\n"
	if err := os.WriteFile(logPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resCh := make(chan proto.PermissionRegisterResult, 1)
	go func() {
		res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
			LaunchToken:    "tok_sync_terminal_1234567890",
			SessionID:      "22222222-2222-2222-2222-222222222222",
			TranscriptPath: logPath,
			ToolName:       "Bash",
			ToolInput:      json.RawMessage(`{"command":"date"}`),
		})
		resCh <- res
	}()

	var reqID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if list := svc.Permissions().List(); len(list) == 1 {
			reqID = list[0].ID
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if reqID == "" {
		t.Fatal("request did not register")
	}

	// Terminal answers first and writes tool_result to transcript.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_sync_1","content":"Mon"}]}}` + "\n")
	_ = f.Close()

	// Corral Decide runs immediately (before the 1-hour poller could ever fire).
	decRes, rpcErr := svc.Permissions().Decide(proto.PermissionDecideParams{
		ID:       reqID,
		Behavior: proto.PermissionBehaviorAllow,
	})
	if decRes != nil {
		t.Fatalf("expected Decide to reject after terminal answer, got %+v", decRes)
	}
	if rpcErr == nil || rpcErr.Code != proto.ErrAlreadyResolved || rpcErr.Message != "already answered in the terminal" {
		t.Fatalf("Decide err = %v, want already_resolved(already answered in the terminal)", rpcErr)
	}

	// Hook must receive release(terminal), never an allow decision.
	select {
	case res := <-resCh:
		if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTerminal {
			t.Fatalf("hook result = (%q, %q), want (release, terminal)", res.Action, res.Reason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hook did not unblock after synchronous terminal detection")
	}
}

func TestPermissionRegistryRaceDecideVsTimeoutAndCloseMatchesHookOutput(t *testing.T) {
	for iter := 0; iter < 40; iter++ {
		var (
			evMu     sync.Mutex
			resolved []proto.PermissionResolvedEventData
		)
		reg := NewPermissionRegistry(PermissionRegistryOptions{
			HoldTimeout: 4 * time.Millisecond,
			Emit: func(eventName string, data any) (proto.Event, error) {
				if eventName == proto.EventPermissionResolved {
					if d, ok := data.(proto.PermissionResolvedEventData); ok {
						evMu.Lock()
						resolved = append(resolved, d)
						evMu.Unlock()
					}
				}
				return proto.Event{Event: eventName}, nil
			},
		})

		ctx, cancel := context.WithCancel(context.Background())
		regDone := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := reg.Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken: "tok_race_iter_12345678901234",
				SessionID:   "sess-race",
				ToolName:    "Bash",
				ToolInput:   json.RawMessage(`{"command":"true"}`),
			})
			regDone <- res
		}()

		var reqID string
		waitDL := time.Now().Add(time.Second)
		for time.Now().Before(waitDL) {
			if list := reg.List(); len(list) == 1 {
				reqID = list[0].ID
				break
			}
			time.Sleep(100 * time.Microsecond)
		}
		if reqID == "" {
			// Already timed out before we saw it; still must drain cleanly.
			res := <-regDone
			cancel()
			if res.Action != proto.PermissionActionRelease {
				t.Fatalf("iter %d: unexpected action %q without Decide", iter, res.Action)
			}
			continue
		}

		// Race Decide against timeout (even iters) or Close (odd iters).
		closeDone := make(chan struct{})
		if iter%2 == 1 {
			go func() { reg.Close(); close(closeDone) }()
		} else {
			close(closeDone)
			time.Sleep(time.Duration(iter%5) * time.Millisecond)
		}
		decRes, rpcErr := reg.Decide(proto.PermissionDecideParams{
			ID:       reqID,
			Behavior: proto.PermissionBehaviorAllow,
		})
		hookRes := <-regDone
		cancel()
		// Close hands the hook its result under the lock and emits the
		// resolved event after unlocking, so the event is certain only once
		// Close has returned (as it is for Decide and the timeout).
		<-closeDone

		evMu.Lock()
		evCount := len(resolved)
		var ev proto.PermissionResolvedEventData
		if evCount > 0 {
			ev = resolved[0]
		}
		evMu.Unlock()

		if evCount != 1 {
			t.Fatalf("iter %d: expected exactly 1 resolved event, got %d", iter, evCount)
		}
		if rpcErr == nil && decRes != nil && decRes.OK {
			if hookRes.Action != proto.PermissionActionDecision || hookRes.Reason != proto.PermissionReasonCorral {
				t.Fatalf("iter %d: Decide reported OK(corral), but hook received (%q, %q)", iter, hookRes.Action, hookRes.Reason)
			}
			if ev.Reason != proto.PermissionReasonCorral {
				t.Fatalf("iter %d: Decide reported OK(corral), but emitted event had reason %q", iter, ev.Reason)
			}
		} else {
			if hookRes.Action != proto.PermissionActionRelease {
				t.Fatalf("iter %d: Decide returned err=%v, but hook received action=%q", iter, rpcErr, hookRes.Action)
			}
			if ev.Reason != hookRes.Reason {
				t.Fatalf("iter %d: emitted reason=%q != hook release reason=%q", iter, ev.Reason, hookRes.Reason)
			}
		}
	}
}

func TestPermissionRegistryTerminalReleaseReal21334Transcripts(t *testing.T) {
	// Use the production 400 ms poll interval and verify every terminal answer
	// releases the hook well within 2 s.
	_, svc, home, _ := setupPermTestDaemon(t, ServiceOptions{
		PermissionHoldTimeout:  15 * time.Second,
		PermissionPollInterval: DefaultPermissionPollInterval,
	})

	projDir := filepath.Join(home, ".claude", "projects", "-tmp-realcc")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}

	waitPendingID := func(t *testing.T, wantCount int) string {
		t.Helper()
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			if list := svc.Permissions().List(); len(list) == wantCount {
				return list[len(list)-1].ID
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %d pending request(s), got %d", wantCount, len(svc.Permissions().List()))
		return ""
	}

	appendLine := func(t *testing.T, path, line string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(line); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("AskUserQuestion answered in terminal with toolUseResult.answers (hook input normalized)", func(t *testing.T) {
		sid := "aaaa1111-1111-1111-1111-111111111111"
		logPath := filepath.Join(projDir, sid+".jsonl")
		userRow := `{"parentUuid":null,"isSidechain":false,"userType":"external","cwd":"/tmp/realcc","sessionId":"` + sid + `","version":"2.1.334","type":"user","uuid":"u1","timestamp":"2026-12-07T04:10:00.000Z","message":{"role":"user","content":"Ask me which theme to use."}}` + "\n"
		askToolRow := `{"parentUuid":"u1","isSidechain":false,"userType":"external","cwd":"/tmp/realcc","sessionId":"` + sid + `","version":"2.1.334","type":"assistant","uuid":"a1","timestamp":"2026-12-07T04:10:01.000Z","message":{"id":"msg_ask1","role":"assistant","stop_reason":null,"content":[{"type":"tool_use","id":"toolu_01Theme1","name":"AskUserQuestion","input":{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light","description":"Light theme"},{"label":"Dark","description":"Dark theme"}],"multiSelect":false}]}}]}}` + "\n"
		askResultRow := `{"parentUuid":"a1","isSidechain":false,"userType":"external","cwd":"/tmp/realcc","sessionId":"` + sid + `","version":"2.1.334","type":"user","uuid":"u2","timestamp":"2026-12-07T04:10:05.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01Theme1","content":"User has answered your questions: \"Which theme should the app use?\"=\"Dark\"."}]},"toolUseResult":{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light","description":"Light theme"},{"label":"Dark","description":"Dark theme"}],"multiSelect":false}],"answers":{"Which theme should the app use?":"Dark"}}}` + "\n"

		if err := os.WriteFile(logPath, []byte(userRow+askToolRow), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resCh := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken:    "tok_realcc_ask_1_1234567890ab",
				SessionID:      sid,
				TranscriptPath: logPath,
				ToolName:       "AskUserQuestion",
				// Hook tool_input differs in optional fields (no multiSelect, extra answers:{}).
				ToolInput: json.RawMessage(`{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light"},{"label":"Dark"}]}],"answers":{}}`),
			})
			resCh <- res
		}()

		_ = waitPendingID(t, 1)
		start := time.Now()
		appendLine(t, logPath, askResultRow)

		select {
		case res := <-resCh:
			if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTerminal {
				t.Fatalf("got (%q, %q), want (release, terminal)", res.Action, res.Reason)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("release took %v, want <= 2s", elapsed)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("AskUserQuestion hook was not released within 2s after toolUseResult.answers row")
		}
	})

	t.Run("AskUserQuestion held back until terminal answer (tool_use + tool_result written together)", func(t *testing.T) {
		sid := "aaaa2222-2222-2222-2222-222222222222"
		logPath := filepath.Join(projDir, sid+".jsonl")
		userRow := `{"type":"user","uuid":"u1","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":"Ask theme"}}` + "\n"
		askToolRow := `{"type":"assistant","uuid":"a1","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01Theme2","name":"AskUserQuestion","input":{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light"},{"label":"Dark"}],"multiSelect":false}]}}]}}` + "\n"
		askResultRow := `{"type":"user","uuid":"u2","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01Theme2","content":"User has answered your questions: \"Which theme should the app use?\"=\"Dark\"."}]},"toolUseResult":{"answers":{"Which theme should the app use?":"Dark"}}}` + "\n"

		if err := os.WriteFile(logPath, []byte(userRow), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resCh := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken:    "tok_realcc_ask_2_1234567890ab",
				SessionID:      sid,
				TranscriptPath: logPath,
				ToolName:       "AskUserQuestion",
				ToolInput:      json.RawMessage(`{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light"},{"label":"Dark"}]}]}`),
			})
			resCh <- res
		}()

		_ = waitPendingID(t, 1)
		start := time.Now()
		appendLine(t, logPath, askToolRow+askResultRow)

		select {
		case res := <-resCh:
			if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTerminal {
				t.Fatalf("got (%q, %q), want (release, terminal)", res.Action, res.Reason)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("release took %v, want <= 2s", elapsed)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("held-back AskUserQuestion hook was not released within 2s")
		}
	})

	t.Run("Bash approved in terminal (Yes -> normal tool_result)", func(t *testing.T) {
		sid := "bbbb1111-1111-1111-1111-111111111111"
		logPath := filepath.Join(projDir, sid+".jsonl")
		userRow := `{"type":"user","uuid":"ub1","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":"run uname"}}` + "\n"
		bashToolRow := `{"type":"assistant","uuid":"ab1","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01BashYes","name":"Bash","input":{"command":"uname -s"}}]}}` + "\n"
		bashYesRow := `{"type":"user","uuid":"ub2","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01BashYes","content":"Linux","is_error":false}]},"toolUseResult":{"stdout":"Linux\n","stderr":"","interrupted":false}}` + "\n"

		if err := os.WriteFile(logPath, []byte(userRow+bashToolRow), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resCh := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken:    "tok_realcc_bash_yes_1234567890",
				SessionID:      sid,
				TranscriptPath: logPath,
				ToolName:       "Bash",
				ToolInput:      json.RawMessage(`{"command":"uname -s","description":"check OS"}`),
			})
			resCh <- res
		}()

		_ = waitPendingID(t, 1)
		start := time.Now()
		appendLine(t, logPath, bashYesRow)

		select {
		case res := <-resCh:
			if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTerminal {
				t.Fatalf("got (%q, %q), want (release, terminal)", res.Action, res.Reason)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("release took %v, want <= 2s", elapsed)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Bash Yes hook was not released within 2s")
		}
	})

	t.Run("Bash rejected in terminal (No -> rejection tool_result)", func(t *testing.T) {
		sid := "bbbb2222-2222-2222-2222-222222222222"
		logPath := filepath.Join(projDir, sid+".jsonl")
		userRow := `{"type":"user","uuid":"ub3","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":"delete build"}}` + "\n"
		bashToolRow := `{"type":"assistant","uuid":"ab3","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01BashNo","name":"Bash","input":{"command":"rm -rf build"}}]}}` + "\n"
		bashNoRow := `{"type":"user","uuid":"ub4","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01BashNo","is_error":true,"content":"The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). STOP what you are doing and wait for the user to tell you how to proceed."}]},"toolUseResult":"User rejected tool use"}` + "\n"

		if err := os.WriteFile(logPath, []byte(userRow+bashToolRow), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resCh := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken:    "tok_realcc_bash_no_1234567890a",
				SessionID:      sid,
				TranscriptPath: logPath,
				ToolName:       "Bash",
				ToolInput:      json.RawMessage(`{"command":"rm -rf build"}`),
			})
			resCh <- res
		}()

		_ = waitPendingID(t, 1)
		start := time.Now()
		appendLine(t, logPath, bashNoRow)

		select {
		case res := <-resCh:
			if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTerminal {
				t.Fatalf("got (%q, %q), want (release, terminal)", res.Action, res.Reason)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("release took %v, want <= 2s", elapsed)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Bash No hook was not released within 2s")
		}
	})

	t.Run("missing or symlink-mismatched transcript_path still resolves via session_id", func(t *testing.T) {
		sid := "cccc3333-3333-3333-3333-333333333333"
		logPath := filepath.Join(projDir, sid+".jsonl")
		userRow := `{"type":"user","uuid":"uc1","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":"ask theme"}}` + "\n"
		askToolRow := `{"type":"assistant","uuid":"ac1","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01ThemeSym","name":"AskUserQuestion","input":{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light"},{"label":"Dark"}]}]}}]}}` + "\n"
		askResultRow := `{"type":"user","uuid":"uc2","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01ThemeSym","content":"answered"}]},"toolUseResult":{"answers":{"Which theme should the app use?":"Dark"}}}` + "\n"

		if err := os.WriteFile(logPath, []byte(userRow+askToolRow), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resCh := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken: "tok_realcc_nosym_1234567890abc",
				SessionID:   sid,
				// Deliberately empty transcript_path: watcher must still start and find <sid>.jsonl.
				TranscriptPath: "",
				ToolName:       "AskUserQuestion",
				ToolInput:      json.RawMessage(`{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light"},{"label":"Dark"}]}]}`),
			})
			resCh <- res
		}()

		_ = waitPendingID(t, 1)
		start := time.Now()
		appendLine(t, logPath, askResultRow)

		select {
		case res := <-resCh:
			if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTerminal {
				t.Fatalf("got (%q, %q), want (release, terminal)", res.Action, res.Reason)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("release took %v, want <= 2s", elapsed)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("session_id fallback hook was not released within 2s")
		}
	})

	t.Run("two different Bash calls in one turn: terminal answer on A leaves B pending and answerable from web", func(t *testing.T) {
		sid := "dddd1111-1111-1111-1111-111111111111"
		logPath := filepath.Join(projDir, sid+".jsonl")
		userRow := `{"type":"user","uuid":"ud1","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":"run two commands"}}` + "\n"
		bashARow := `{"type":"assistant","uuid":"ad1","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01TwoA","name":"Bash","input":{"command":"echo alpha"}}]}}` + "\n"
		bashADenyRow := `{"type":"user","uuid":"ud2","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01TwoA","is_error":true,"content":"The user doesn't want to proceed with this tool use."}]},"toolUseResult":"User rejected tool use"}` + "\n"

		if err := os.WriteFile(logPath, []byte(userRow+bashARow), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resACh := make(chan proto.PermissionRegisterResult, 1)
		resBCh := make(chan proto.PermissionRegisterResult, 1)

		go func() {
			res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken:    "tok_two_bash_A_1234567890abcd",
				SessionID:      sid,
				TranscriptPath: logPath,
				ToolName:       "Bash",
				ToolInput:      json.RawMessage(`{"command":"echo alpha"}`),
			})
			resACh <- res
		}()
		idA := waitPendingID(t, 1)

		// Register B (different Bash command) before B's tool_use row is flushed.
		go func() {
			res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken:    "tok_two_bash_B_1234567890abcd",
				SessionID:      sid,
				TranscriptPath: logPath,
				ToolName:       "Bash",
				ToolInput:      json.RawMessage(`{"command":"echo beta"}`),
			})
			resBCh <- res
		}()
		deadline := time.Now().Add(2 * time.Second)
		var idB string
		for time.Now().Before(deadline) {
			list := svc.Permissions().List()
			if len(list) == 2 {
				for _, item := range list {
					if item.ID != idA {
						idB = item.ID
					}
				}
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if idB == "" {
			t.Fatal("second Bash request B did not register")
		}

		// User denies A in the terminal -> A must release, B must stay pending!
		appendLine(t, logPath, bashADenyRow)
		select {
		case resA := <-resACh:
			if resA.Action != proto.PermissionActionRelease || resA.Reason != proto.PermissionReasonTerminal {
				t.Fatalf("A got (%q, %q), want (release, terminal)", resA.Action, resA.Reason)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("A was not released after terminal denial")
		}

		// Wait a few poll cycles to ensure B is NOT falsely released.
		select {
		case resB := <-resBCh:
			t.Fatalf("B was falsely released after A was answered in terminal: %+v", resB)
		case <-time.After(200 * time.Millisecond):
		}

		// B can still be answered from the web.
		decRes, rpcErr := svc.Permissions().Decide(proto.PermissionDecideParams{
			ID:       idB,
			Behavior: proto.PermissionBehaviorAllow,
		})
		if rpcErr != nil || decRes == nil || !decRes.OK {
			t.Fatalf("Decide(B) = (%+v, %+v), want OK", decRes, rpcErr)
		}
		select {
		case resB := <-resBCh:
			if resB.Action != proto.PermissionActionDecision || resB.Reason != proto.PermissionReasonCorral {
				t.Fatalf("B got (%q, %q), want (decision, corral)", resB.Action, resB.Reason)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("B did not receive web decision")
		}
	})

	t.Run("identical concurrent Bash inputs: one terminal result releases exactly one, other stays answerable", func(t *testing.T) {
		sid := "dddd2222-2222-2222-2222-222222222222"
		logPath := filepath.Join(projDir, sid+".jsonl")
		userRow := `{"type":"user","uuid":"ud3","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":"run ls twice"}}` + "\n"
		bothCalls := `{"type":"assistant","uuid":"ad3","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01Dup1","name":"Bash","input":{"command":"ls"}},{"type":"tool_use","id":"toolu_01Dup2","name":"Bash","input":{"command":"ls"}}]}}` + "\n"
		oneResult := `{"type":"user","uuid":"ud4","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01Dup2","content":"ok"}]}}` + "\n"

		if err := os.WriteFile(logPath, []byte(userRow), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res1Ch := make(chan proto.PermissionRegisterResult, 1)
		res2Ch := make(chan proto.PermissionRegisterResult, 1)
		for _, ch := range []chan proto.PermissionRegisterResult{res1Ch, res2Ch} {
			ch := ch
			go func() {
				res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
					LaunchToken:    "tok_dup_bash_1234567890abcdef",
					SessionID:      sid,
					TranscriptPath: logPath,
					ToolName:       "Bash",
					ToolInput:      json.RawMessage(`{"command":"ls"}`),
				})
				ch <- res
			}()
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if len(svc.Permissions().List()) == 2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if len(svc.Permissions().List()) != 2 {
			t.Fatal("expected 2 concurrent identical Bash requests pending")
		}

		// Both calls + ONLY ONE result appear.
		appendLine(t, logPath, bothCalls+oneResult)
		var firstRes proto.PermissionRegisterResult
		var otherCh chan proto.PermissionRegisterResult
		select {
		case firstRes = <-res1Ch:
			otherCh = res2Ch
		case firstRes = <-res2Ch:
			otherCh = res1Ch
		case <-time.After(2 * time.Second):
			t.Fatal("neither identical request released after one tool_result")
		}
		if firstRes.Action != proto.PermissionActionRelease || firstRes.Reason != proto.PermissionReasonTerminal {
			t.Fatalf("first released got (%q, %q), want (release, terminal)", firstRes.Action, firstRes.Reason)
		}

		// Second request MUST NOT release on the same single result!
		select {
		case res := <-otherCh:
			t.Fatalf("second identical request also released on single result: %+v", res)
		case <-time.After(200 * time.Millisecond):
		}

		rem := svc.Permissions().List()
		if len(rem) != 1 {
			t.Fatalf("expected 1 remaining pending request, got %d", len(rem))
		}
		if decRes, rpcErr := svc.Permissions().Decide(proto.PermissionDecideParams{
			ID:       rem[0].ID,
			Behavior: proto.PermissionBehaviorAllow,
		}); rpcErr != nil || decRes == nil || !decRes.OK {
			t.Fatalf("Decide(remaining) = (%+v, %+v), want OK", decRes, rpcErr)
		}
		select {
		case res := <-otherCh:
			if res.Action != proto.PermissionActionDecision || res.Reason != proto.PermissionReasonCorral {
				t.Fatalf("remaining got (%q, %q), want (decision, corral)", res.Action, res.Reason)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("remaining identical request did not receive web decision")
		}
	})

	t.Run("real 2.1.334 sequence: A approved from web, A result written, B tool_use written, B registers -> B stays pending, answerable, then B rejection releases it", func(t *testing.T) {
		runSeq := func(t *testing.T, sid string, cmdA, cmdB string, hookInputB json.RawMessage, answerBFromWeb bool) {
			t.Helper()
			logPath := filepath.Join(projDir, sid+".jsonl")
			userRow := `{"type":"user","uuid":"us1","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":"run A then B"}}` + "\n"
			toolARow := `{"type":"assistant","uuid":"as1","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01SeqA","name":"Bash","input":{"command":"` + cmdA + `"}}]}}` + "\n"
			resARow := `{"type":"user","uuid":"us2","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01SeqA","content":"ok-A","is_error":false}]},"toolUseResult":{"stdout":"ok-A\n","stderr":"","interrupted":false,"isImage":false}}` + "\n"
			toolBRow := `{"type":"assistant","uuid":"as2","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01SeqB","name":"Bash","input":{"command":"` + cmdB + `"}}]}}` + "\n"
			resBRejectRow := `{"type":"user","uuid":"us3","sessionId":"` + sid + `","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01SeqB","is_error":true,"content":"The user doesn't want to proceed with this tool use."}]},"toolUseResult":"User rejected tool use"}` + "\n"

			// 1. tool_use Bash A is already in transcript when hook A registers.
			if err := os.WriteFile(logPath, []byte(userRow+toolARow), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			resACh := make(chan proto.PermissionRegisterResult, 1)
			go func() {
				res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
					LaunchToken:    "tok_seq_A_1234567890abcdef123",
					SessionID:      sid,
					TranscriptPath: logPath,
					ToolName:       "Bash",
					ToolInput:      json.RawMessage(`{"command":"` + cmdA + `"}`),
				})
				resACh <- res
			}()
			idA := waitPendingID(t, 1)

			// 2. A is decided (web, allow).
			if decRes, rpcErr := svc.Permissions().Decide(proto.PermissionDecideParams{
				ID:       idA,
				Behavior: proto.PermissionBehaviorAllow,
			}); rpcErr != nil || decRes == nil || !decRes.OK {
				t.Fatalf("Decide(A) = (%+v, %+v), want OK", decRes, rpcErr)
			}
			select {
			case resA := <-resACh:
				if resA.Action != proto.PermissionActionDecision || resA.Reason != proto.PermissionReasonCorral {
					t.Fatalf("A got (%q, %q), want (decision, corral)", resA.Action, resA.Reason)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("A did not receive web allow decision")
			}

			// 3. A's tool_result is written, then B's tool_use is written, then B registers.
			appendLine(t, logPath, resARow+toolBRow)
			resBCh := make(chan proto.PermissionRegisterResult, 1)
			go func() {
				res, _ := svc.Permissions().Register(ctx, nil, proto.PermissionRegisterParams{
					LaunchToken:    "tok_seq_B_1234567890abcdef123",
					SessionID:      sid,
					TranscriptPath: logPath,
					ToolName:       "Bash",
					ToolInput:      hookInputB,
				})
				resBCh <- res
			}()
			idB := waitPendingID(t, 1)

			// 4. B MUST stay pending across multiple poll cycles (never released by A's result).
			select {
			case resB := <-resBCh:
				t.Fatalf("B was falsely released before its own decision/result: %+v", resB)
			case <-time.After(200 * time.Millisecond):
			}
			if list := svc.Permissions().List(); len(list) != 1 || list[0].ID != idB {
				t.Fatalf("expected B (%s) to remain pending, got %+v", idB, list)
			}

			if answerBFromWeb {
				if decRes, rpcErr := svc.Permissions().Decide(proto.PermissionDecideParams{
					ID:       idB,
					Behavior: proto.PermissionBehaviorAllow,
				}); rpcErr != nil || decRes == nil || !decRes.OK {
					t.Fatalf("Decide(B) = (%+v, %+v), want OK", decRes, rpcErr)
				}
				select {
				case resB := <-resBCh:
					if resB.Action != proto.PermissionActionDecision || resB.Reason != proto.PermissionReasonCorral {
						t.Fatalf("B got (%q, %q), want (decision, corral)", resB.Action, resB.Reason)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("B did not receive web decision")
				}
				return
			}

			// 5. B's rejection tool_result releases B promptly as terminal.
			appendLine(t, logPath, resBRejectRow)
			select {
			case resB := <-resBCh:
				if resB.Action != proto.PermissionActionRelease || resB.Reason != proto.PermissionReasonTerminal {
					t.Fatalf("B got (%q, %q), want (release, terminal)", resB.Action, resB.Reason)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("B was not released after B's rejection tool_result")
			}
		}

		// B rejected in terminal (exact input match).
		runSeq(t, "dddd3333-3333-3333-3333-333333333333", "echo A", "echo B", json.RawMessage(`{"command":"echo B"}`), false)
		// B answered from web (identical command as A + extra defaulted hook field -> Pass 2 unique unanswered match).
		runSeq(t, "dddd4444-4444-4444-4444-444444444444", "echo same", "echo same", json.RawMessage(`{"command":"echo same","timeout":120000}`), true)
	})
}

func TestPermissionTranscriptFallbackScanCachedPerRequest(t *testing.T) {
	home := t.TempDir()
	uid := uint32(os.Geteuid())
	projDir := filepath.Join(home, ".claude", "projects", "-tmp-cache-proj")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	val := NewPathValidator(home, uid, "")
	reg := NewPermissionRegistry(PermissionRegistryOptions{
		Validator:    val,
		Reader:       newCapReader(""),
		HoldTimeout:  5 * time.Second,
		PollInterval: 15 * time.Millisecond,
	})
	defer reg.Close()

	waitPending := func(t *testing.T) string {
		t.Helper()
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			if list := reg.List(); len(list) == 1 {
				return list[0].ID
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("request did not become pending")
		return ""
	}

	t.Run("normal readable transcript_path never triggers fallback scan", func(t *testing.T) {
		reg.fallbackScans.Store(0)
		sid := "eeee1111-1111-1111-1111-111111111111"
		logPath := filepath.Join(projDir, sid+".jsonl")
		u := `{"type":"user","uuid":"ue1","message":{"role":"user","content":"hi"}}` + "\n"
		a := `{"type":"assistant","uuid":"ae1","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_e1","name":"Bash","input":{"command":"ls"}}]}}` + "\n"
		if err := os.WriteFile(logPath, []byte(u+a), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		resCh := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := reg.Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken:    "tok_cache_normal_1234567890ab",
				SessionID:      sid,
				TranscriptPath: logPath,
				ToolName:       "Bash",
				ToolInput:      json.RawMessage(`{"command":"ls"}`),
			})
			resCh <- res
		}()
		id := waitPending(t)
		time.Sleep(80 * time.Millisecond) // several poll intervals
		if _, rpcErr := reg.Decide(proto.PermissionDecideParams{ID: id, Behavior: proto.PermissionBehaviorAllow}); rpcErr != nil {
			t.Fatalf("Decide: %+v", rpcErr)
		}
		<-resCh
		if got := reg.fallbackScans.Load(); got != 0 {
			t.Fatalf("fallbackScans = %d, want 0 for readable transcript_path", got)
		}
	})

	t.Run("missing transcript_path positive fallback scans once and still resolves", func(t *testing.T) {
		reg.fallbackScans.Store(0)
		sid := "eeee2222-2222-2222-2222-222222222222"
		logPath := filepath.Join(projDir, sid+".jsonl")
		u := `{"type":"user","uuid":"ue2","message":{"role":"user","content":"hi"}}` + "\n"
		a := `{"type":"assistant","uuid":"ae2","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_e2","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
		r := `{"type":"user","uuid":"re2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_e2","content":"/tmp"}]}}` + "\n"
		if err := os.WriteFile(logPath, []byte(u+a), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		resCh := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := reg.Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken:    "tok_cache_pos_1234567890abcde",
				SessionID:      sid,
				TranscriptPath: "",
				ToolName:       "Bash",
				ToolInput:      json.RawMessage(`{"command":"pwd"}`),
			})
			resCh <- res
		}()
		_ = waitPending(t)
		time.Sleep(80 * time.Millisecond) // several poll intervals
		if got := reg.fallbackScans.Load(); got != 1 {
			t.Fatalf("fallbackScans during polls = %d, want 1", got)
		}
		f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(r)
		_ = f.Close()
		select {
		case res := <-resCh:
			if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTerminal {
				t.Fatalf("got (%q, %q), want (release, terminal)", res.Action, res.Reason)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("cached fallback did not resolve on terminal answer")
		}
		if got := reg.fallbackScans.Load(); got != 1 {
			t.Fatalf("fallbackScans after resolve = %d, want 1", got)
		}
	})

	t.Run("unreadable transcript_path negative fallback scans at most once across polls and Decide, and prefers exact path once readable", func(t *testing.T) {
		reg.fallbackScans.Store(0)
		sid := "eeee3333-3333-3333-3333-333333333333"
		exactPath := filepath.Join(projDir, sid+".jsonl") // does not exist yet

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		resCh := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := reg.Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken:    "tok_cache_neg_1234567890abcde",
				SessionID:      sid,
				TranscriptPath: exactPath,
				ToolName:       "Bash",
				ToolInput:      json.RawMessage(`{"command":"date"}`),
			})
			resCh <- res
		}()
		_ = waitPending(t)
		time.Sleep(100 * time.Millisecond) // many 15ms poll ticks while file is absent
		if got := reg.fallbackScans.Load(); got != 1 {
			t.Fatalf("negative fallback rescanned on polls: fallbackScans = %d, want 1", got)
		}

		// Once exactPath becomes readable with tool_use + tool_result, the cheap exact-path check resolves it without rescanning!
		u := `{"type":"user","uuid":"ue3","message":{"role":"user","content":"date"}}` + "\n"
		a := `{"type":"assistant","uuid":"ae3","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_e3","name":"Bash","input":{"command":"date"}}]}}` + "\n"
		r := `{"type":"user","uuid":"re3","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_e3","content":"Mon"}]}}` + "\n"
		if err := os.WriteFile(exactPath, []byte(u+a+r), 0o600); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-resCh:
			if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTerminal {
				t.Fatalf("got (%q, %q), want (release, terminal)", res.Action, res.Reason)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("exact transcript_path did not resolve once it became readable")
		}
		if got := reg.fallbackScans.Load(); got != 1 {
			t.Fatalf("fallbackScans after exact path became readable = %d, want 1", got)
		}
	})

	t.Run("session_id-only negative fallback retries at most every 5s and starts polling once found", func(t *testing.T) {
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 7, 5, 0, 0, 0, time.UTC)
		nowFn := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}

		clkReg := NewPermissionRegistry(PermissionRegistryOptions{
			Validator:    val,
			Reader:       newCapReader(""),
			HoldTimeout:  5 * time.Second,
			PollInterval: 15 * time.Millisecond,
			NowFn:        nowFn,
		})
		defer clkReg.Close()

		sid := "eeee4444-4444-4444-4444-444444444444"
		logPath := filepath.Join(projDir, sid+".jsonl") // absent at registration

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resCh := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := clkReg.Register(ctx, nil, proto.PermissionRegisterParams{
				LaunchToken:    "tok_cache_retry_1234567890abc",
				SessionID:      sid,
				TranscriptPath: "",
				ToolName:       "Bash",
				ToolInput:      json.RawMessage(`{"command":"uname"}`),
			})
			resCh <- res
		}()

		// Wait until pending.
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			if len(clkReg.List()) == 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if len(clkReg.List()) != 1 {
			t.Fatal("request did not become pending")
		}

		// Initial negative scan ran once at registration.
		if got := clkReg.fallbackScans.Load(); got != 1 {
			t.Fatalf("initial fallbackScans = %d, want 1", got)
		}

		// Advancing < 5s across many poll ticks must NOT rescan.
		advance(4*time.Second + 900*time.Millisecond)
		time.Sleep(80 * time.Millisecond)
		if got := clkReg.fallbackScans.Load(); got != 1 {
			t.Fatalf("fallbackScans before 5s cooldown elapsed = %d, want 1", got)
		}

		// Crossing 5s with file still absent triggers exactly one retry scan.
		advance(200 * time.Millisecond)
		dl = time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) && clkReg.fallbackScans.Load() < 2 {
			time.Sleep(10 * time.Millisecond)
		}
		if got := clkReg.fallbackScans.Load(); got != 2 {
			t.Fatalf("fallbackScans after 5s retry = %d, want 2", got)
		}

		// Stay within the next 5s window: no third scan.
		advance(3 * time.Second)
		time.Sleep(80 * time.Millisecond)
		if got := clkReg.fallbackScans.Load(); got != 2 {
			t.Fatalf("fallbackScans during second 5s cooldown = %d, want 2", got)
		}

		// Create the transcript with unanswered tool_use, then cross the 5s cooldown.
		u := `{"type":"user","uuid":"ue4","message":{"role":"user","content":"uname"}}` + "\n"
		a := `{"type":"assistant","uuid":"ae4","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_e4","name":"Bash","input":{"command":"uname"}}]}}` + "\n"
		r := `{"type":"user","uuid":"re4","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_e4","content":"Linux"}]}}` + "\n"
		if err := os.WriteFile(logPath, []byte(u+a), 0o600); err != nil {
			t.Fatal(err)
		}
		advance(2*time.Second + 100*time.Millisecond)
		dl = time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) && clkReg.fallbackScans.Load() < 3 {
			time.Sleep(10 * time.Millisecond)
		}
		if got := clkReg.fallbackScans.Load(); got != 3 {
			t.Fatalf("fallbackScans when transcript appeared = %d, want 3", got)
		}

		// Request stays pending while unanswered, and polling now reads cached fallbackPath directly (no more scans).
		select {
		case res := <-resCh:
			t.Fatalf("request falsely released before tool_result: %+v", res)
		case <-time.After(80 * time.Millisecond):
		}

		// Append tool_result WITHOUT advancing clock: active polling resolves it promptly with zero extra scans!
		f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(r)
		_ = f.Close()
		select {
		case res := <-resCh:
			if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTerminal {
				t.Fatalf("got (%q, %q), want (release, terminal)", res.Action, res.Reason)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("request was not released after transcript was found and tool_result arrived")
		}
		if got := clkReg.fallbackScans.Load(); got != 3 {
			t.Fatalf("fallbackScans after cached polling resolved = %d, want 3", got)
		}
	})
}

func TestPermissionRegistrySubagentLifecycle(t *testing.T) {
	t.Run("holds for subagent hold then times out without polling main transcript", func(t *testing.T) {
		var (
			evMu     sync.Mutex
			resolved []proto.PermissionResolvedEventData
		)
		reg := NewPermissionRegistry(PermissionRegistryOptions{
			HoldTimeout:         10 * time.Second,
			SubagentHoldTimeout: 160 * time.Millisecond,
			PollInterval:        10 * time.Millisecond,
			Emit: func(eventName string, data any) (proto.Event, error) {
				if eventName == proto.EventPermissionResolved {
					if d, ok := data.(proto.PermissionResolvedEventData); ok {
						evMu.Lock()
						resolved = append(resolved, d)
						evMu.Unlock()
					}
				}
				return proto.Event{Event: eventName}, nil
			},
		})
		defer reg.Close()

		start := time.Now()
		res, rpcErr := reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
			LaunchToken: "tok_sub_timeout_123456789012",
			SessionID:   "main-sess-1",
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"ls"}`),
			AgentID:     "a50315160ce91a930",
			AgentType:   "general-purpose",
		})
		elapsed := time.Since(start)
		if rpcErr != nil {
			t.Fatalf("Register err = %v", rpcErr)
		}
		if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTimeout {
			t.Fatalf("res = %+v, want release/timeout", res)
		}
		if elapsed < 120*time.Millisecond || elapsed > 2*time.Second {
			t.Fatalf("elapsed = %v, want ~160ms", elapsed)
		}
		if reg.fallbackScans.Load() != 0 {
			t.Fatalf("subagent request triggered %d transcript fallback scans, want 0", reg.fallbackScans.Load())
		}
		evMu.Lock()
		defer evMu.Unlock()
		if len(resolved) != 1 || resolved[0].Reason != proto.PermissionReasonTimeout || resolved[0].AgentID != "a50315160ce91a930" || resolved[0].AgentType != "general-purpose" {
			t.Fatalf("resolved events = %+v", resolved)
		}
	})

	t.Run("decide during hold writes decision and release button releases immediately", func(t *testing.T) {
		var (
			evMu     sync.Mutex
			resolved []proto.PermissionResolvedEventData
		)
		reg := NewPermissionRegistry(PermissionRegistryOptions{
			HoldTimeout:         10 * time.Second,
			SubagentHoldTimeout: 5 * time.Second,
			Emit: func(eventName string, data any) (proto.Event, error) {
				if eventName == proto.EventPermissionResolved {
					if d, ok := data.(proto.PermissionResolvedEventData); ok {
						evMu.Lock()
						resolved = append(resolved, d)
						evMu.Unlock()
					}
				}
				return proto.Event{Event: eventName}, nil
			},
		})
		defer reg.Close()

		// 1. Subagent decided during hold.
		resCh1 := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			r, _ := reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
				LaunchToken: "tok_sub_decide_1234567890123",
				SessionID:   "main-sess-2",
				ToolName:    "Bash",
				ToolInput:   json.RawMessage(`{"command":"pwd"}`),
				AgentID:     "sub-decide-1",
				AgentType:   "Explore",
				HoldSeconds: 30,
			})
			resCh1 <- r
		}()
		var id1 string
		for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl); time.Sleep(5 * time.Millisecond) {
			if list := reg.List(); len(list) == 1 {
				id1 = list[0].ID
				if list[0].AgentID != "sub-decide-1" || list[0].AgentType != "Explore" {
					t.Fatalf("pending info missing subagent metadata: %+v", list[0])
				}
				break
			}
		}
		if id1 == "" {
			t.Fatal("subagent request 1 did not register")
		}
		decRes, rpcErr := reg.Decide(proto.PermissionDecideParams{
			ID:       id1,
			Behavior: proto.PermissionBehaviorAllow,
		})
		if rpcErr != nil || !decRes.OK {
			t.Fatalf("Decide err=%v res=%+v", rpcErr, decRes)
		}
		hr1 := <-resCh1
		if hr1.Action != proto.PermissionActionDecision || !strings.Contains(string(hr1.Output), `"allow"`) {
			t.Fatalf("hook 1 got %+v, want allow decision", hr1)
		}

		// 2. Subagent released immediately via Release (move-to-terminal button).
		resCh2 := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			r, _ := reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
				LaunchToken: "tok_sub_release_123456789012",
				SessionID:   "main-sess-2",
				ToolName:    "Bash",
				ToolInput:   json.RawMessage(`{"command":"echo hi"}`),
				AgentID:     "sub-release-2",
				AgentType:   "general-purpose",
				HoldSeconds: 30,
			})
			resCh2 <- r
		}()
		var id2 string
		for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl); time.Sleep(5 * time.Millisecond) {
			if list := reg.List(); len(list) == 1 {
				id2 = list[0].ID
				break
			}
		}
		if id2 == "" {
			t.Fatal("subagent request 2 did not register")
		}
		relStart := time.Now()
		relRes, rpcErr := reg.Release(proto.PermissionReleaseParams{ID: id2})
		if rpcErr != nil || !relRes.OK || relRes.ResolvedBy != proto.PermissionReasonToTerminal {
			t.Fatalf("Release err=%v res=%+v", rpcErr, relRes)
		}
		hr2 := <-resCh2
		if hr2.Action != proto.PermissionActionRelease || hr2.Reason != proto.PermissionReasonToTerminal {
			t.Fatalf("hook 2 got %+v, want release/to_terminal", hr2)
		}
		if time.Since(relStart) > 500*time.Millisecond {
			t.Fatalf("Release did not unblock promptly: %v", time.Since(relStart))
		}
		// Second release / decide on already-released request fails with already_resolved.
		if _, err2 := reg.Decide(proto.PermissionDecideParams{ID: id2, Behavior: proto.PermissionBehaviorAllow}); err2 == nil || err2.Code != proto.ErrAlreadyResolved {
			t.Fatalf("second Decide after Release = %v, want already_resolved", err2)
		}

		evMu.Lock()
		defer evMu.Unlock()
		if len(resolved) != 2 || resolved[1].Reason != proto.PermissionReasonToTerminal || resolved[1].AgentID != "sub-release-2" {
			t.Fatalf("resolved events = %+v", resolved)
		}
	})

	t.Run("agent_type-only is main request and subagent counts toward pending cap", func(t *testing.T) {
		reg := NewPermissionRegistry(PermissionRegistryOptions{
			MaxPending:          2,
			HoldTimeout:         5 * time.Second,
			SubagentHoldTimeout: 5 * time.Second,
		})
		defer reg.Close()

		// 1. agent_type without agent_id -> treated as main request (AgentType cleared).
		go func() {
			_, _ = reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
				LaunchToken: "tok_main_agenttype_123456789",
				SessionID:   "main-sess-3",
				ToolName:    "Bash",
				ToolInput:   json.RawMessage(`{"command":"ls"}`),
				AgentType:   "code-reviewer",
				HoldSeconds: 5,
			})
		}()
		for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl); time.Sleep(5 * time.Millisecond) {
			if list := reg.List(); len(list) == 1 {
				if list[0].AgentID != "" || list[0].AgentType != "" {
					t.Fatalf("agent_type-only should be main request: %+v", list[0])
				}
				break
			}
		}

		// 2. Subagent takes slot 2 (reaching MaxPending=2).
		go func() {
			_, _ = reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
				LaunchToken: "tok_sub_cap_slot2_1234567890",
				SessionID:   "main-sess-3",
				ToolName:    "Bash",
				ToolInput:   json.RawMessage(`{"command":"ls"}`),
				AgentID:     "sub-cap-1",
				AgentType:   "Explore",
				HoldSeconds: 30,
			})
		}()
		for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl); time.Sleep(5 * time.Millisecond) {
			if len(reg.List()) == 2 {
				break
			}
		}
		if len(reg.List()) != 2 {
			t.Fatalf("expected 2 pending requests, got %d", len(reg.List()))
		}

		// 3. Third request (subagent) is immediately rejected by the shared cap.
		capRes, rpcErr := reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
			LaunchToken: "tok_sub_cap_slot3_1234567890",
			SessionID:   "main-sess-3",
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"ls"}`),
			AgentID:     "sub-cap-2",
			AgentType:   "Explore",
			HoldSeconds: 30,
		})
		if rpcErr != nil || capRes.Action != proto.PermissionActionRelease || capRes.Reason != proto.ErrCapacityFull {
			t.Fatalf("cap rejection = (%+v, %v), want release/capacity_full", capRes, rpcErr)
		}
	})
}

func TestPermissionReleasedSubagentInvalidatedByCapacityBypassAndNewRequest(t *testing.T) {
	reg := NewPermissionRegistry(PermissionRegistryOptions{
		MaxPending:          1,
		HoldTimeout:         5 * time.Second,
		SubagentHoldTimeout: 5 * time.Second,
	})
	defer reg.Close()

	const (
		tok    = "tok_sub_reuse_guard_1234567890"
		sessID = "sess-sub-reuse-1"
		cmd    = "rm -rf ./tmp-work"
		agType = "general-purpose"
	)

	// 1. Subagent A registers and is released to terminal.
	doneA := make(chan proto.PermissionRegisterResult, 1)
	go func() {
		res, _ := reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
			LaunchToken: tok,
			SessionID:   sessID,
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"` + cmd + `"}`),
			AgentID:     "sub-a",
			AgentType:   agType,
			HoldSeconds: 30,
		})
		doneA <- res
	}()
	var reqAID string
	for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl); time.Sleep(5 * time.Millisecond) {
		if list := reg.List(); len(list) == 1 {
			reqAID = list[0].ID
			break
		}
	}
	if reqAID == "" {
		t.Fatal("expected request A to register")
	}
	if _, err := reg.Release(proto.PermissionReleaseParams{ID: reqAID}); err != nil {
		t.Fatalf("Release(A): %v", err)
	}
	<-doneA

	screen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────",
		" Bash command · from the " + agType + " agent",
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
	if st := reg.VerifyReleasedSubagent(reqAID, sessID, sem); st != convo.InstanceOK {
		t.Fatalf("before bypass: VerifyReleasedSubagent = %q, want ok", st)
	}

	// 2. Fill the 1 pending slot with another request, then submit same-type
	//    subagent request B which hits capacity_full and goes straight to terminal.
	go func() {
		_, _ = reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
			LaunchToken: "tok_other_filler_1234567890123",
			SessionID:   "sess-filler",
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"echo filler"}`),
			HoldSeconds: 30,
		})
	}()
	for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl); time.Sleep(5 * time.Millisecond) {
		if len(reg.List()) == 1 {
			break
		}
	}
	rawB, _ := json.Marshal(proto.PermissionRegisterParams{
		LaunchToken: tok,
		SessionID:   sessID,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"` + cmd + `"}`),
		AgentID:     "sub-b",
		AgentType:   agType,
		HoldSeconds: 30,
	})
	_, resB, rpcErr, done := reg.Admit(context.Background(), nil, rawB)
	if !done || rpcErr != nil {
		t.Fatalf("Admit(B) = (res=%+v, err=%v, done=%v), want immediate capacity_full release", resB, rpcErr, done)
	}
	// Stale released record A MUST now be invalidated so it cannot match B!
	if st := reg.VerifyReleasedSubagent(reqAID, sessID, sem); st != convo.InstanceNotFound {
		t.Fatalf("after capacity bypass B: VerifyReleasedSubagent(A) = %q, want not_found", st)
	}

	// 3. Also test: same AgentID registering a newer request invalidates its own
	//    earlier released record immediately.
	reg2 := NewPermissionRegistry(PermissionRegistryOptions{
		MaxPending:          4,
		HoldTimeout:         5 * time.Second,
		SubagentHoldTimeout: 5 * time.Second,
	})
	defer reg2.Close()

	doneC := make(chan struct{}, 1)
	go func() {
		_, _ = reg2.Register(context.Background(), nil, proto.PermissionRegisterParams{
			LaunchToken: tok,
			SessionID:   sessID,
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"` + cmd + `"}`),
			AgentID:     "sub-same",
			AgentType:   agType,
			HoldSeconds: 30,
		})
		doneC <- struct{}{}
	}()
	var reqCID string
	for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl); time.Sleep(5 * time.Millisecond) {
		if list := reg2.List(); len(list) == 1 {
			reqCID = list[0].ID
			break
		}
	}
	if _, err := reg2.Release(proto.PermissionReleaseParams{ID: reqCID}); err != nil {
		t.Fatalf("Release(C): %v", err)
	}
	<-doneC
	if st := reg2.VerifyReleasedSubagent(reqCID, sessID, sem); st != convo.InstanceOK {
		t.Fatalf("before new request from sub-same: VerifyReleasedSubagent = %q, want ok", st)
	}
	go func() {
		_, _ = reg2.Register(context.Background(), nil, proto.PermissionRegisterParams{
			LaunchToken: tok,
			SessionID:   sessID,
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"echo next"}`),
			AgentID:     "sub-same",
			AgentType:   agType,
			HoldSeconds: 30,
		})
	}()
	for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl); time.Sleep(5 * time.Millisecond) {
		if len(reg2.List()) == 1 {
			break
		}
	}
	if st := reg2.VerifyReleasedSubagent(reqCID, sessID, sem); st != convo.InstanceNotFound {
		t.Fatalf("after same AgentID registered newer request: VerifyReleasedSubagent(C) = %q, want not_found", st)
	}
}
