//go:build linux

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestHookNoSocketExitsFastAndEmpty(t *testing.T) {
	missingSock := filepath.Join(t.TempDir(), "does-not-exist.sock")
	in := `{"session_id":"sess-1","tool_name":"Bash","tool_input":{"command":"ls"}}`
	var out bytes.Buffer
	start := time.Now()
	rc := runPermissionRequestHook([]string{"--socket", missingSock}, strings.NewReader(in), &out)
	elapsed := time.Since(start)
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	if out.Len() != 0 {
		t.Fatalf("expected empty stdout, got %q", out.String())
	}
	if elapsed > 2*time.Second {
		t.Fatalf("hook took %v on missing socket, want <2s", elapsed)
	}
}

func TestHookAgentIDAndExitPlanModeReturnImmediately(t *testing.T) {
	// Even with a real listening Unix socket, agent_id with --subagent-hold 0,
	// ExitPlanMode/EnterPlanMode, and oversized stdin must exit early without
	// dialing corrald or printing output.
	dir, err := os.MkdirTemp("/tmp", "cd-hk-fast-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "corrald.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var dialed atomic.Bool
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			c, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			dialed.Store(true)
			_ = c.Close()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-acceptDone
	})

	cases := []struct {
		name string
		args []string
		in   string
	}{
		{
			name: "agent_id with subagent-hold 0",
			args: []string{"--socket", sock, "--subagent-hold", "0"},
			in:   `{"session_id":"sess-1","agent_id":"sub-123","agent_type":"Explore","tool_name":"Bash","tool_input":{"command":"ls"}}`,
		},
		{
			name: "subagent ExitPlanMode",
			args: []string{"--socket", sock, "--subagent-hold", "30"},
			in:   `{"session_id":"sess-1","agent_id":"sub-plan-1","agent_type":"Plan","tool_name":"ExitPlanMode","tool_input":{"plan":"step 1"}}`,
		},
		{
			name: "EnterPlanMode",
			args: []string{"--socket", sock},
			in:   `{"session_id":"sess-1","tool_name":"EnterPlanMode","tool_input":{}}`,
		},
		{
			name: "oversized stdin",
			args: []string{"--socket", sock},
			in:   `{"session_id":"sess-1","tool_name":"Bash","tool_input":{"command":"` + strings.Repeat("a", maxHookStdinBytes+10) + `"}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dialed.Store(false)
			var out bytes.Buffer
			start := time.Now()
			rc := runPermissionRequestHook(tc.args, strings.NewReader(tc.in), &out)
			if rc != 0 {
				t.Fatalf("rc = %d, want 0", rc)
			}
			if out.Len() != 0 {
				t.Fatalf("expected empty stdout, got %q", out.String())
			}
			if dialed.Load() {
				t.Fatalf("expected hook to exit before dialing socket")
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("took %v, want <2s", elapsed)
			}
		})
	}
}

func TestHookDecisionAndReleaseOverSocket(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "corrald.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	defer os.Remove(sock)

	// Helper to serve one permission.register RPC on ln.
	serveOne := func(t *testing.T, handler func(req proto.Request) (any, *proto.RPCError)) <-chan struct{} {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = ln.SetDeadline(time.Now().Add(5 * time.Second))
			c, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			defer c.Close()
			var req proto.Request
			if err := proto.ReadJSON(c, &req); err != nil {
				return
			}
			res, rpcErr := handler(req)
			var raw json.RawMessage
			if rpcErr == nil {
				b, _ := json.Marshal(res)
				raw = b
			}
			_ = proto.WriteJSON(c, proto.Response{ID: req.ID, Result: raw, Error: rpcErr})
		}()
		return done
	}

	t.Run("decision prints exact JSON", func(t *testing.T) {
		wantOut, err := proto.BuildPermissionHookOutput("Bash", proto.PermissionBehaviorDeny, "use git status instead", nil)
		if err != nil {
			t.Fatal(err)
		}
		done := serveOne(t, func(req proto.Request) (any, *proto.RPCError) {
			if req.Method != proto.MethodPermissionRegister {
				return nil, &proto.RPCError{Code: proto.ErrMethodNotFound}
			}
			return proto.PermissionRegisterResult{
				Action: proto.PermissionActionDecision,
				Output: wantOut,
				Reason: proto.PermissionReasonCorral,
			}, nil
		})
		in := `{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"rm -rf /"}}`
		var out bytes.Buffer
		launchTok := "abcdefghijklmnopqrstuvwxyz012345"
		rc := runPermissionRequestHook([]string{"--socket", sock, "--launch", launchTok, "--timeout", "5"}, strings.NewReader(in), &out)
		<-done
		if rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		got := strings.TrimSpace(out.String())
		want := `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"use git status instead"}}}`
		if got != want {
			t.Fatalf("stdout = %s\nwant   = %s", got, want)
		}
	})

	t.Run("launch token forwarded in permission.register", func(t *testing.T) {
		var gotTok string
		done := serveOne(t, func(req proto.Request) (any, *proto.RPCError) {
			var p proto.PermissionRegisterParams
			_ = json.Unmarshal(req.Params, &p)
			gotTok = p.LaunchToken
			return proto.PermissionRegisterResult{
				Action: proto.PermissionActionRelease,
				Reason: proto.PermissionReasonTerminal,
			}, nil
		})
		launchTok := "launch_Token-0123456789ABCDEF"
		in := `{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"ls"}}`
		var out bytes.Buffer
		rc := runPermissionRequestHook([]string{"--socket", sock, "--launch", launchTok, "--timeout", "5"}, strings.NewReader(in), &out)
		<-done
		if rc != 0 || out.Len() != 0 {
			t.Fatalf("rc=%d out=%q", rc, out.String())
		}
		if gotTok != launchTok {
			t.Fatalf("forwarded launch_token = %q, want %q", gotTok, launchTok)
		}
	})

	t.Run("peer uid mismatch exits empty without sending request", func(t *testing.T) {
		origCheck := hookPeerUIDCheck
		defer func() { hookPeerUIDCheck = origCheck }()
		hookPeerUIDCheck = func(conn *net.UnixConn, expectedUID uint32) error {
			// Verify real kernel SO_PEERCRED rejects a mismatched UID.
			_, _, err := CheckPeerCred(conn, expectedUID+1)
			return err
		}

		accepted := make(chan struct{})
		receivedReq := false
		go func() {
			defer close(accepted)
			_ = ln.SetDeadline(time.Now().Add(2 * time.Second))
			c, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			defer c.Close()
			_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			var req proto.Request
			if err := proto.ReadJSON(c, &req); err == nil {
				receivedReq = true
			}
		}()

		in := `{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"ls"}}`
		var out bytes.Buffer
		rc := runPermissionRequestHook([]string{"--socket", sock, "--timeout", "5"}, strings.NewReader(in), &out)
		<-accepted
		if rc != 0 || out.Len() != 0 {
			t.Fatalf("peer uid mismatch: rc=%d out=%q, want 0 and empty", rc, out.String())
		}
		if receivedReq {
			t.Fatal("hook sent permission.register despite peer UID mismatch")
		}
	})

	t.Run("silent accepting socket hits single total no-reply deadline", func(t *testing.T) {
		if defaultHookWaitTimeout != 10*time.Minute {
			t.Fatalf("defaultHookWaitTimeout = %v, want 10m (same as hold deadline)", defaultHookWaitTimeout)
		}
		origOverride := hookWaitTimeoutOverride
		hookWaitTimeoutOverride = 180 * time.Millisecond
		defer func() { hookWaitTimeoutOverride = origOverride }()

		serverDone := make(chan struct{})
		go func() {
			defer close(serverDone)
			_ = ln.SetDeadline(time.Now().Add(2 * time.Second))
			c, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			defer c.Close()
			// Read the request and intentionally never reply until peer closes.
			var req proto.Request
			_ = proto.ReadJSON(c, &req)
			buf := make([]byte, 1)
			_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
			_, _ = c.Read(buf)
		}()

		in := `{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"ls"}}`
		var out bytes.Buffer
		start := time.Now()
		rc := runPermissionRequestHook([]string{"--socket", sock}, strings.NewReader(in), &out)
		elapsed := time.Since(start)
		<-serverDone

		if rc != 0 || out.Len() != 0 {
			t.Fatalf("rc=%d out=%q, want 0 and empty", rc, out.String())
		}
		if elapsed < 120*time.Millisecond || elapsed > 1200*time.Millisecond {
			t.Fatalf("silent socket exit elapsed = %v, want ~180ms", elapsed)
		}
	})

	t.Run("release prints no output", func(t *testing.T) {
		done := serveOne(t, func(req proto.Request) (any, *proto.RPCError) {
			return proto.PermissionRegisterResult{
				Action: proto.PermissionActionRelease,
				Reason: proto.PermissionReasonTerminal,
			}, nil
		})
		in := `{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"ls"}}`
		var out bytes.Buffer
		rc := runPermissionRequestHook([]string{"--socket", sock, "--timeout", "5"}, strings.NewReader(in), &out)
		<-done
		if rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		if out.Len() != 0 {
			t.Fatalf("expected empty stdout on release, got %q", out.String())
		}
	})

	t.Run("unknown method exits immediately with no output", func(t *testing.T) {
		done := serveOne(t, func(req proto.Request) (any, *proto.RPCError) {
			return nil, &proto.RPCError{Code: proto.ErrMethodNotFound, Message: "unknown method"}
		})
		in := `{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"ls"}}`
		var out bytes.Buffer
		start := time.Now()
		rc := runPermissionRequestHook([]string{"--socket", sock, "--timeout", "5"}, strings.NewReader(in), &out)
		<-done
		if rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		if out.Len() != 0 {
			t.Fatalf("expected empty stdout on method_not_found, got %q", out.String())
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("method_not_found did not return promptly")
		}
	})
}

func TestHookSubagentHoldDecisionAndMainAgentTypeOnly(t *testing.T) {
	// Not t.TempDir(): with this test's name in it the socket path can exceed the limit.
	dir, err := os.MkdirTemp("/tmp", "cd-hk-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "corrald.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	defer os.Remove(sock)

	serveOne := func(t *testing.T, handler func(req proto.Request) (any, *proto.RPCError)) <-chan struct{} {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = ln.SetDeadline(time.Now().Add(5 * time.Second))
			c, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			defer c.Close()
			var req proto.Request
			if err := proto.ReadJSON(c, &req); err != nil {
				return
			}
			res, rpcErr := handler(req)
			var raw json.RawMessage
			if rpcErr == nil {
				b, _ := json.Marshal(res)
				raw = b
			}
			_ = proto.WriteJSON(c, proto.Response{ID: req.ID, Result: raw, Error: rpcErr})
		}()
		return done
	}

	t.Run("subagent forwards metadata and prints web decision", func(t *testing.T) {
		var gotParams proto.PermissionRegisterParams
		wantOut, err := proto.BuildPermissionHookOutput("Bash", proto.PermissionBehaviorAllow, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		done := serveOne(t, func(req proto.Request) (any, *proto.RPCError) {
			_ = json.Unmarshal(req.Params, &gotParams)
			return proto.PermissionRegisterResult{
				Action: proto.PermissionActionDecision,
				Output: wantOut,
				Reason: proto.PermissionReasonCorral,
			}, nil
		})
		in := `{"session_id":"main-s1","agent_id":"a50315160ce91a930","agent_type":"general-purpose","tool_name":"Bash","tool_input":{"command":"git status"}}`
		var out bytes.Buffer
		rc := runPermissionRequestHook([]string{"--socket", sock, "--subagent-hold", "15"}, strings.NewReader(in), &out)
		<-done
		if rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		if gotParams.AgentID != "a50315160ce91a930" || gotParams.AgentType != "general-purpose" || gotParams.HoldSeconds != 15 {
			t.Fatalf("got params = %+v, want agent_id/agent_type/hold_seconds=15", gotParams)
		}
		if got := strings.TrimSpace(out.String()); got != string(wantOut) {
			t.Fatalf("stdout = %s, want %s", got, string(wantOut))
		}
	})

	t.Run("subagent holds for given duration then exits empty on timeout", func(t *testing.T) {
		serverDone := make(chan struct{})
		go func() {
			defer close(serverDone)
			_ = ln.SetDeadline(time.Now().Add(5 * time.Second))
			c, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			defer c.Close()
			var req proto.Request
			if err := proto.ReadJSON(c, &req); err != nil {
				return
			}
			var p proto.PermissionRegisterParams
			_ = json.Unmarshal(req.Params, &p)
			// Hold for ~150ms then release with timeout (simulating corrald hold expiry).
			time.Sleep(150 * time.Millisecond)
			raw, _ := json.Marshal(proto.PermissionRegisterResult{
				Action: proto.PermissionActionRelease,
				Reason: proto.PermissionReasonTimeout,
			})
			_ = proto.WriteJSON(c, proto.Response{ID: req.ID, Result: raw})
		}()
		in := `{"session_id":"main-s1","agent_id":"sub-timeout-1","agent_type":"Explore","tool_name":"Bash","tool_input":{"command":"ls"}}`
		var out bytes.Buffer
		start := time.Now()
		rc := runPermissionRequestHook([]string{"--socket", sock, "--subagent-hold", "5"}, strings.NewReader(in), &out)
		elapsed := time.Since(start)
		<-serverDone
		if rc != 0 || out.Len() != 0 {
			t.Fatalf("rc=%d out=%q, want 0 and empty", rc, out.String())
		}
		if elapsed < 120*time.Millisecond || elapsed > 3*time.Second {
			t.Fatalf("elapsed = %v, want ~150ms (within [120ms, 3s])", elapsed)
		}
	})

	t.Run("agent_type-only input is treated as main request even with subagent-hold 0", func(t *testing.T) {
		var gotParams proto.PermissionRegisterParams
		wantOut, _ := proto.BuildPermissionHookOutput("Bash", proto.PermissionBehaviorAllow, "", nil)
		done := serveOne(t, func(req proto.Request) (any, *proto.RPCError) {
			_ = json.Unmarshal(req.Params, &gotParams)
			return proto.PermissionRegisterResult{
				Action: proto.PermissionActionDecision,
				Output: wantOut,
				Reason: proto.PermissionReasonCorral,
			}, nil
		})
		in := `{"session_id":"main-s1","agent_type":"code-reviewer","tool_name":"Bash","tool_input":{"command":"ls"}}`
		var out bytes.Buffer
		rc := runPermissionRequestHook([]string{"--socket", sock, "--subagent-hold", "0", "--timeout", "5"}, strings.NewReader(in), &out)
		<-done
		if rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		if gotParams.AgentID != "" || gotParams.AgentType != "" || gotParams.HoldSeconds != 0 {
			t.Fatalf("agent_type-only should be main request without subagent metadata: %+v", gotParams)
		}
		if got := strings.TrimSpace(out.String()); got != string(wantOut) {
			t.Fatalf("stdout = %s, want %s", got, string(wantOut))
		}
	})
}

func TestMainHookSubcommandDispatch(t *testing.T) {
	// Ensure daemon.Main routes "hook" cleanly without writing error lines.
	var out, errBuf bytes.Buffer
	rc := Main([]string{"hook", "permission-request", "--socket", filepath.Join(t.TempDir(), "nope.sock")}, proto.BuildInfo{Version: "test"}, &out, &errBuf)
	if rc != 0 || out.Len() != 0 || errBuf.Len() != 0 {
		t.Fatalf("Main(hook) rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	_ = context.Background()
}
