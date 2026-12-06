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

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
)

func setupPermTestDaemon(t *testing.T, opts ServiceOptions) (*daemon.Server, *Service, string, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	var logBuf bytes.Buffer
	srv, svc, _, _ := startTestDaemonWithAgent(t, home, opts, &logBuf)
	return srv, svc, home, &logBuf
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

	// Late decide after terminal resolution returns already_resolved with terminal reason.
	_, rpcErr := svc.Permissions().Decide(proto.PermissionDecideParams{
		ID:       reqID,
		Behavior: proto.PermissionBehaviorAllow,
	})
	if rpcErr == nil || rpcErr.Code != proto.ErrAlreadyResolved || rpcErr.Message != proto.PermissionReasonTerminal {
		t.Fatalf("late Decide err = %v, want already_resolved(terminal)", rpcErr)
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
