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
	if elapsed > 100*time.Millisecond {
		t.Fatalf("hook took %v on missing socket, want <100ms", elapsed)
	}
}

func TestHookAgentIDAndExitPlanModeReturnImmediately(t *testing.T) {
	// Even with a socket that would block if dialed, agent_id and ExitPlanMode
	// must exit immediately without dialing or printing output.
	sock := filepath.Join(t.TempDir(), "unused.sock")
	cases := []struct {
		name string
		in   string
	}{
		{
			name: "agent_id present",
			in:   `{"session_id":"sess-1","agent_id":"sub-123","agent_type":"Explore","tool_name":"Bash","tool_input":{"command":"ls"}}`,
		},
		{
			name: "ExitPlanMode",
			in:   `{"session_id":"sess-1","tool_name":"ExitPlanMode","tool_input":{"plan":"step 1"}}`,
		},
		{
			name: "EnterPlanMode",
			in:   `{"session_id":"sess-1","tool_name":"EnterPlanMode","tool_input":{}}`,
		},
		{
			name: "oversized stdin",
			in:   `{"session_id":"sess-1","tool_name":"Bash","tool_input":{"command":"` + strings.Repeat("a", maxHookStdinBytes+10) + `"}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			start := time.Now()
			rc := runPermissionRequestHook([]string{"--socket", sock}, strings.NewReader(tc.in), &out)
			if rc != 0 {
				t.Fatalf("rc = %d, want 0", rc)
			}
			if out.Len() != 0 {
				t.Fatalf("expected empty stdout, got %q", out.String())
			}
			if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
				t.Fatalf("took %v, want immediate exit", elapsed)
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
		rc := runPermissionRequestHook([]string{"--socket", sock, "--timeout", "5"}, strings.NewReader(in), &out)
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

func TestMainHookSubcommandDispatch(t *testing.T) {
	// Ensure daemon.Main routes "hook" cleanly without writing error lines.
	var out, errBuf bytes.Buffer
	rc := Main([]string{"hook", "permission-request", "--socket", filepath.Join(t.TempDir(), "nope.sock")}, proto.BuildInfo{Version: "test"}, &out, &errBuf)
	if rc != 0 || out.Len() != 0 || errBuf.Len() != 0 {
		t.Fatalf("Main(hook) rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	_ = context.Background()
}
