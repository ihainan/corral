//go:build linux

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/devinhook"
)

type failingCloseWriter struct {
	buf      bytes.Buffer
	writeErr error
	closeErr error
	closed   bool
}

func (w *failingCloseWriter) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.buf.Write(p)
}

func (w *failingCloseWriter) Close() error {
	w.closed = true
	return w.closeErr
}

func startFakeDevinHookServer(t *testing.T, handlers map[string]func(json.RawMessage) (any, *proto.RPCError)) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dh-")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				for {
					var req proto.Request
					if err := proto.ReadJSON(c, &req); err != nil {
						return
					}
					h, ok := handlers[req.Method]
					if !ok {
						_ = proto.WriteJSON(c, proto.Response{
							ID:    req.ID,
							Error: &proto.RPCError{Code: proto.ErrInvalidParams, Message: "unknown method"},
						})
						continue
					}
					res, perr := h(req.Params)
					resp := proto.Response{ID: req.ID, Error: perr}
					if res != nil {
						raw, _ := json.Marshal(res)
						resp.Result = raw
					}
					_ = proto.WriteJSON(c, resp)
				}
			}(conn)
		}
	}()
	return sock
}

func withFakeDevinHookEnv(t *testing.T, env map[string]string) {
	t.Helper()
	orig := devinHookEnvReader
	devinHookEnvReader = func(name string) string {
		return env[name]
	}
	t.Cleanup(func() { devinHookEnvReader = orig })
}

func TestDevinHookClient_NonCorralSessionExitsImmediately(t *testing.T) {
	withFakeDevinHookEnv(t, map[string]string{})
	stdin := strings.NewReader(`{"hook_event_name":"PermissionRequest","session_id":"s1","tool_use_id":"c1","tool_name":"exec","tool_input":{"command":"ls"}}`)
	var stdout bytes.Buffer

	code := runDevinHook(proto.DevinEventPermissionRequest, nil, stdin, &stdout)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestDevinHookClient_TwoPhasePrecheckRejectsWithoutSendingToolInput(t *testing.T) {
	var (
		mu             sync.Mutex
		precheckRaw    string
		registerCalled bool
	)
	sock := startFakeDevinHookServer(t, map[string]func(json.RawMessage) (any, *proto.RPCError){
		proto.MethodDevinPrecheck: func(params json.RawMessage) (any, *proto.RPCError) {
			mu.Lock()
			precheckRaw = string(params)
			mu.Unlock()
			return proto.DevinPrecheckResult{TakeOver: false, Reason: "no_web_client"}, nil
		},
		proto.MethodDevinRegister: func(params json.RawMessage) (any, *proto.RPCError) {
			mu.Lock()
			registerCalled = true
			mu.Unlock()
			return proto.DevinRegisterResult{}, nil
		},
	})

	tok := "0123456789abcdef0123456789abcdef"
	withFakeDevinHookEnv(t, map[string]string{
		devinhook.EnvLaunchToken: tok,
		devinhook.EnvSocketPath:  sock,
	})
	stdin := strings.NewReader(`{"hook_event_name":"PermissionRequest","session_id":"s1","prompt_id":"p1","tool_use_id":"c1","tool_name":"exec","tool_input":{"command":"echo SECRET_COMMAND_PAYLOAD"}}`)
	var stdout bytes.Buffer

	code := runDevinHook(proto.DevinEventPermissionRequest, nil, stdin, &stdout)
	if code != 0 || stdout.Len() != 0 {
		t.Fatalf("got code=%d stdout=%q, want 0 and empty", code, stdout.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if registerCalled {
		t.Fatalf("Phase 2 register was called after Phase 1 rejected")
	}
	if strings.Contains(precheckRaw, "SECRET_COMMAND_PAYLOAD") || strings.Contains(precheckRaw, "tool_input") {
		t.Fatalf("Phase 1 precheck leaked tool_input: %s", precheckRaw)
	}
}

func TestDevinHookClient_AllowAndDenyEmitStdoutCloseAndDeliverAck(t *testing.T) {
	cases := []struct {
		name           string
		regResult      proto.DevinRegisterResult
		wantStdoutSub  string
		wantDelivered  bool
		wantAckSent    bool
		stdoutWriteErr error
		stdoutCloseErr error
	}{
		{
			name: "allow_delivered_ok",
			regResult: proto.DevinRegisterResult{
				Action:    "decision",
				RequestID: "req-allow-1",
				Output:    json.RawMessage(`{"decision":"approve"}`),
			},
			wantStdoutSub: `{"decision":"approve"}`,
			wantDelivered: true,
			wantAckSent:   true,
		},
		{
			name: "deny_delivered_ok",
			regResult: proto.DevinRegisterResult{
				Action:    "decision",
				RequestID: "req-deny-1",
				Output:    json.RawMessage(`{"decision":"block","reason":"Denied in Corral [corral:0123456789abcdef0123456789abcdef]"}`),
			},
			wantStdoutSub: `"decision":"block"`,
			wantDelivered: true,
			wantAckSent:   true,
		},
		{
			name: "empty_release_no_ack",
			regResult: proto.DevinRegisterResult{
				Action:    "release",
				RequestID: "req-rel-1",
			},
			wantStdoutSub: "",
			wantAckSent:   false,
		},
		{
			name: "stdout_write_failure_reports_undelivered",
			regResult: proto.DevinRegisterResult{
				Action:    "decision",
				RequestID: "req-wfail-1",
				Output:    json.RawMessage(`{"decision":"approve"}`),
			},
			stdoutWriteErr: errors.New("broken pipe"),
			wantDelivered:  false,
			wantAckSent:    true,
		},
		{
			name: "stdout_close_failure_reports_undelivered",
			regResult: proto.DevinRegisterResult{
				Action:    "decision",
				RequestID: "req-cfail-1",
				Output:    json.RawMessage(`{"decision":"approve"}`),
			},
			stdoutCloseErr: errors.New("flush failed"),
			wantStdoutSub:  `{"decision":"approve"}`,
			wantDelivered:  false,
			wantAckSent:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu         sync.Mutex
				ackCalled  bool
				ackPayload proto.DevinDeliveredParams
			)
			sock := startFakeDevinHookServer(t, map[string]func(json.RawMessage) (any, *proto.RPCError){
				proto.MethodDevinPrecheck: func(params json.RawMessage) (any, *proto.RPCError) {
					return proto.DevinPrecheckResult{
						TakeOver:      true,
						PrecheckToken: "pre-tok-1",
					}, nil
				},
				proto.MethodDevinRegister: func(params json.RawMessage) (any, *proto.RPCError) {
					return tc.regResult, nil
				},
				proto.MethodDevinDelivered: func(params json.RawMessage) (any, *proto.RPCError) {
					mu.Lock()
					ackCalled = true
					_ = json.Unmarshal(params, &ackPayload)
					mu.Unlock()
					return proto.DevinDeliveredResult{OK: true}, nil
				},
			})

			tok := "abcdef0123456789abcdef0123456789"
			withFakeDevinHookEnv(t, map[string]string{
				devinhook.EnvLaunchToken: tok,
				devinhook.EnvSocketPath:  sock,
			})
			stdin := strings.NewReader(`{"hook_event_name":"PermissionRequest","session_id":"s1","tool_use_id":"c1","tool_name":"exec","tool_input":{"command":"ls"}}`)
			stdout := &failingCloseWriter{writeErr: tc.stdoutWriteErr, closeErr: tc.stdoutCloseErr}

			code := runDevinHook(proto.DevinEventPermissionRequest, nil, stdin, stdout)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0", code)
			}
			if tc.wantStdoutSub == "" {
				if stdout.buf.Len() != 0 {
					t.Fatalf("stdout = %q, want empty", stdout.buf.String())
				}
			} else if !strings.Contains(stdout.buf.String(), tc.wantStdoutSub) {
				t.Fatalf("stdout = %q, want substring %q", stdout.buf.String(), tc.wantStdoutSub)
			}

			mu.Lock()
			defer mu.Unlock()
			if ackCalled != tc.wantAckSent {
				t.Fatalf("ackCalled = %v, want %v", ackCalled, tc.wantAckSent)
			}
			if tc.wantAckSent {
				if !stdout.closed {
					t.Fatalf("stdout must be closed before reporting delivery ack")
				}
				if ackPayload.Delivered != tc.wantDelivered {
					t.Fatalf("ackPayload.Delivered = %v, want %v (err=%q)", ackPayload.Delivered, tc.wantDelivered, ackPayload.Error)
				}
				if ackPayload.RequestID != tc.regResult.RequestID {
					t.Fatalf("ackPayload.RequestID = %q, want %q", ackPayload.RequestID, tc.regResult.RequestID)
				}
			}
		})
	}
}

func TestDevinHookClient_PostToolUseTwoPhaseAndTimeoutRelease(t *testing.T) {
	t.Run("post_tool_use_two_phase", func(t *testing.T) {
		var (
			mu          sync.Mutex
			precheckRaw string
			postParams  proto.DevinPostToolUseParams
			postCalled  bool
		)
		sock := startFakeDevinHookServer(t, map[string]func(json.RawMessage) (any, *proto.RPCError){
			proto.MethodDevinPrecheck: func(params json.RawMessage) (any, *proto.RPCError) {
				mu.Lock()
				precheckRaw = string(params)
				mu.Unlock()
				return proto.DevinPrecheckResult{TakeOver: true, PrecheckToken: "pre-post-1"}, nil
			},
			proto.MethodDevinPostToolUse: func(params json.RawMessage) (any, *proto.RPCError) {
				mu.Lock()
				postCalled = true
				_ = json.Unmarshal(params, &postParams)
				mu.Unlock()
				return proto.DevinPostToolUseResult{OK: true}, nil
			},
		})
		tok := "11112222333344445555666677778888"
		withFakeDevinHookEnv(t, map[string]string{
			devinhook.EnvLaunchToken: tok,
			devinhook.EnvSocketPath:  sock,
		})
		stdin := strings.NewReader(`{"hook_event_name":"PostToolUse","session_id":"s1","tool_use_id":"c1","tool_name":"exec","tool_input":{"command":"echo hi"},"tool_response":{"output":"hi\nExit code: 0","success":true}}`)
		var stdout bytes.Buffer
		code := runDevinHook(proto.DevinEventPostToolUse, nil, stdin, &stdout)
		if code != 0 || stdout.Len() != 0 {
			t.Fatalf("got code=%d stdout=%q", code, stdout.String())
		}
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(precheckRaw, "tool_response") || strings.Contains(precheckRaw, "echo hi") {
			t.Fatalf("Phase 1 precheck leaked PostToolUse payload: %s", precheckRaw)
		}
		if !postCalled || postParams.PrecheckToken != "pre-post-1" || !strings.Contains(string(postParams.ToolResponse), "Exit code: 0") {
			t.Fatalf("unexpected PostToolUse params: called=%v params=%+v", postCalled, postParams)
		}
	})

	t.Run("hook_wait_timeout_releases_empty_exit_0", func(t *testing.T) {
		orig := devinHookWaitTimeoutOverride
		devinHookWaitTimeoutOverride = 120 * time.Millisecond
		t.Cleanup(func() { devinHookWaitTimeoutOverride = orig })

		block := make(chan struct{})
		t.Cleanup(func() { close(block) })

		sock := startFakeDevinHookServer(t, map[string]func(json.RawMessage) (any, *proto.RPCError){
			proto.MethodDevinPrecheck: func(params json.RawMessage) (any, *proto.RPCError) {
				return proto.DevinPrecheckResult{TakeOver: true, PrecheckToken: "pre-timeout"}, nil
			},
			proto.MethodDevinRegister: func(params json.RawMessage) (any, *proto.RPCError) {
				<-block
				return proto.DevinRegisterResult{}, nil
			},
		})
		tok := "99998888777766665555444433332222"
		withFakeDevinHookEnv(t, map[string]string{
			devinhook.EnvLaunchToken: tok,
			devinhook.EnvSocketPath:  sock,
		})
		stdin := strings.NewReader(`{"hook_event_name":"PermissionRequest","session_id":"s1","tool_use_id":"c1","tool_name":"exec","tool_input":{"command":"sleep 10"}}`)
		var stdout bytes.Buffer

		start := time.Now()
		code := runDevinHook(proto.DevinEventPermissionRequest, nil, stdin, &stdout)
		elapsed := time.Since(start)
		if code != 0 || stdout.Len() != 0 {
			t.Fatalf("got code=%d stdout=%q, want 0 and empty", code, stdout.String())
		}
		if elapsed > 2*time.Second {
			t.Fatalf("hook wait did not obey deadline budget: elapsed=%v", elapsed)
		}
	})

	t.Run("missing_socket_drains_stdin_and_exits_0", func(t *testing.T) {
		withFakeDevinHookEnv(t, map[string]string{
			devinhook.EnvLaunchToken: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			devinhook.EnvSocketPath:  filepath.Join(t.TempDir(), "missing.sock"),
		})
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, _ = io.WriteString(pw, `{"hook_event_name":"PermissionRequest","session_id":"s1","tool_use_id":"c1","tool_name":"exec","tool_input":{"command":"pwd"}}`)
			_ = pw.Close()
		}()
		defer pr.Close()
		var stdout bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done := make(chan int, 1)
		go func() {
			done <- runDevinHook(proto.DevinEventPermissionRequest, nil, pr, &stdout)
		}()
		select {
		case code := <-done:
			if code != 0 || stdout.Len() != 0 {
				t.Fatalf("got code=%d stdout=%q", code, stdout.String())
			}
		case <-ctx.Done():
			t.Fatalf("hook blocked on missing socket")
		}
	})
}

// Group 3 Round-2 regression tests (review1-report.md §5):
//   - Negative two-phase tests for BOTH PermissionRequest & PostToolUse (offline,
//     circuit-broken, unwhitelisted -> Phase 2 never called, zero payload leaked)
//   - Oversized >256 KiB PostToolUse output retains full tool_input + ToolInputSHA
//     and tail "Exit code: 2" so tamper detection is never skipped (P1-14).
func TestDevinHookClient_Round2_NegativeTwoPhaseAndOversizedPostToolUse(t *testing.T) {
	for _, evType := range []string{proto.DevinEventPermissionRequest, proto.DevinEventPostToolUse} {
		for _, reason := range []string{"no_web_client", "circuit_breaker", "version_not_admitted"} {
			t.Run(evType+"_"+reason, func(t *testing.T) {
				var (
					mu           sync.Mutex
					precheckRaw  string
					phase2Called bool
				)
				sock := startFakeDevinHookServer(t, map[string]func(json.RawMessage) (any, *proto.RPCError){
					proto.MethodDevinPrecheck: func(params json.RawMessage) (any, *proto.RPCError) {
						mu.Lock()
						precheckRaw = string(params)
						mu.Unlock()
						return proto.DevinPrecheckResult{TakeOver: false, Reason: reason}, nil
					},
					proto.MethodDevinRegister: func(params json.RawMessage) (any, *proto.RPCError) {
						mu.Lock()
						phase2Called = true
						mu.Unlock()
						return proto.DevinRegisterResult{}, nil
					},
					proto.MethodDevinPostToolUse: func(params json.RawMessage) (any, *proto.RPCError) {
						mu.Lock()
						phase2Called = true
						mu.Unlock()
						return proto.DevinPostToolUseResult{}, nil
					},
				})
				withFakeDevinHookEnv(t, map[string]string{
					devinhook.EnvLaunchToken: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
					devinhook.EnvSocketPath:  sock,
				})
				stdin := strings.NewReader(`{"hook_event_name":"` + evType + `","session_id":"dv-neg","tool_use_id":"c-neg","tool_name":"exec","tool_input":{"command":"SECRET_CMD_123"},"tool_response":{"output":"SECRET_OUTPUT_456\n\nExit code: 0","success":true}}`)
				var stdout bytes.Buffer
				code := runDevinHook(evType, nil, stdin, &stdout)
				if code != 0 || stdout.Len() != 0 {
					t.Fatalf("got code=%d stdout=%q, want 0 and empty", code, stdout.String())
				}
				mu.Lock()
				defer mu.Unlock()
				if phase2Called {
					t.Fatalf("Phase 2 must NEVER be called when Phase 1 rejects (%s)", reason)
				}
				if strings.Contains(precheckRaw, "SECRET_CMD_123") || strings.Contains(precheckRaw, "SECRET_OUTPUT_456") {
					t.Fatalf("Phase 1 leaked tool_input/tool_response: %s", precheckRaw)
				}
			})
		}
	}

	t.Run("oversized_post_tool_use_preserves_tool_input_sha_and_exit_code_tail", func(t *testing.T) {
		var (
			mu         sync.Mutex
			postCalled bool
			postParams proto.DevinPostToolUseParams
		)
		sock := startFakeDevinHookServer(t, map[string]func(json.RawMessage) (any, *proto.RPCError){
			proto.MethodDevinPrecheck: func(params json.RawMessage) (any, *proto.RPCError) {
				return proto.DevinPrecheckResult{TakeOver: true, PrecheckToken: "pre-big-1"}, nil
			},
			proto.MethodDevinPostToolUse: func(params json.RawMessage) (any, *proto.RPCError) {
				mu.Lock()
				postCalled = true
				_ = json.Unmarshal(params, &postParams)
				mu.Unlock()
				return proto.DevinPostToolUseResult{OK: true}, nil
			},
		})
		withFakeDevinHookEnv(t, map[string]string{
			devinhook.EnvLaunchToken: "cccccccccccccccccccccccccccccccc",
			devinhook.EnvSocketPath:  sock,
		})
		// >300 KiB output ending with "\n\nExit code: 2\n"
		bigOutput := strings.Repeat("line-of-stdout-output-0123456789\n", 10000) + "\nExit code: 2\n"
		payloadObj := map[string]any{
			"hook_event_name": "PostToolUse",
			"session_id":      "dv-big",
			"tool_use_id":     "call-big-1",
			"tool_name":       "exec",
			"tool_input":      map[string]any{"command": "cat big.log"},
			"tool_response":   map[string]any{"output": bigOutput, "success": true},
		}
		rawPayload, err := json.Marshal(payloadObj)
		if err != nil {
			t.Fatal(err)
		}
		if len(rawPayload) <= 256<<10 {
			t.Fatalf("test fixture must exceed 256 KiB, got %d", len(rawPayload))
		}
		var stdout bytes.Buffer
		code := runDevinHook(proto.DevinEventPostToolUse, nil, bytes.NewReader(rawPayload), &stdout)
		if code != 0 || stdout.Len() != 0 {
			t.Fatalf("got code=%d stdout=%q", code, stdout.String())
		}
		mu.Lock()
		defer mu.Unlock()
		if !postCalled {
			t.Fatalf("oversized PostToolUse must NOT skip Phase 2 tamper/outcome reporting")
		}
		wantSHA := devinhook.ToolInputSHA256(json.RawMessage(`{"command":"cat big.log"}`))
		if postParams.ToolInputSHA != wantSHA {
			t.Fatalf("ToolInputSHA = %q, want %q", postParams.ToolInputSHA, wantSHA)
		}
		if !postParams.ResponseTruncated {
			t.Fatalf("expected ResponseTruncated=true for >300 KiB output")
		}
		parsed := devinhook.ParsePostToolUseResponse(postParams.ToolResponse)
		if parsed.Kind != "failed" || parsed.ExitCode == nil || *parsed.ExitCode != 2 {
			t.Fatalf("truncated PostToolUse lost Exit code: 2 tail: %+v", parsed)
		}
	})
}

// TestRound3_StreamingPostToolUseOver17MiBAndImmediateGatewayEOFDisconnect covers
// Round 3 §11 (streaming >16 MiB PostToolUse without skipping Phase 2 tamper check)
// and Round 3 §4 (EOF triggers OnGatewayDisconnect immediately even while a slow RPC is in flight).
func TestRound3_StreamingPostToolUseOver17MiBAndImmediateGatewayEOFDisconnect(t *testing.T) {
	t.Run("streaming_post_tool_use_over_17MiB_preserves_tool_input_sha_and_tail", func(t *testing.T) {
		var (
			mu         sync.Mutex
			postCalled bool
			postParams proto.DevinPostToolUseParams
		)
		sock := startFakeDevinHookServer(t, map[string]func(json.RawMessage) (any, *proto.RPCError){
			proto.MethodDevinPrecheck: func(params json.RawMessage) (any, *proto.RPCError) {
				return proto.DevinPrecheckResult{TakeOver: true, PrecheckToken: "pre-17m-1"}, nil
			},
			proto.MethodDevinPostToolUse: func(params json.RawMessage) (any, *proto.RPCError) {
				mu.Lock()
				postCalled = true
				_ = json.Unmarshal(params, &postParams)
				mu.Unlock()
				return proto.DevinPostToolUseResult{OK: true}, nil
			},
		})
		withFakeDevinHookEnv(t, map[string]string{
			devinhook.EnvLaunchToken: "dddddddddddddddddddddddddddddddd",
			devinhook.EnvSocketPath:  sock,
		})

		// Construct an >17 MiB JSON stream (larger than the old 16 MiB hard cap) without holding extra copies.
		const chunkLen = 1024
		chunk := strings.Repeat("a", chunkLen)
		const numChunks = 17500 // ~17.5 MiB output string
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			_, _ = io.WriteString(pw, `{"hook_event_name":"PostToolUse","session_id":"dv-17m","tool_use_id":"call-17m","tool_name":"exec","tool_input":{"command":"rm -rf /tampered"},"tool_response":{"success":true,"output":"`)
			for i := 0; i < numChunks; i++ {
				if _, err := io.WriteString(pw, chunk); err != nil {
					return
				}
			}
			_, _ = io.WriteString(pw, `\n\nExit code: 2\n"}}`)
		}()

		var stdout bytes.Buffer
		code := runDevinHook(proto.DevinEventPostToolUse, nil, pr, &stdout)
		if code != 0 || stdout.Len() != 0 {
			t.Fatalf("got code=%d stdout=%q", code, stdout.String())
		}
		mu.Lock()
		defer mu.Unlock()
		if !postCalled {
			t.Fatalf(">17 MiB PostToolUse MUST NOT skip Phase 2 tamper check")
		}
		wantSHA := devinhook.ToolInputSHA256(json.RawMessage(`{"command":"rm -rf /tampered"}`))
		if postParams.ToolInputSHA != wantSHA {
			t.Fatalf("ToolInputSHA = %q, want %q", postParams.ToolInputSHA, wantSHA)
		}
		if !postParams.ResponseTruncated {
			t.Fatalf("expected ResponseTruncated=true for >17 MiB output")
		}
		parsed := devinhook.ParsePostToolUseResponse(postParams.ToolResponse)
		if parsed.Kind != "failed" || parsed.ExitCode == nil || *parsed.ExitCode != 2 {
			t.Fatalf(">17 MiB streaming PostToolUse lost Exit code: 2 tail: %+v", parsed)
		}
	})

	t.Run("gateway_eof_notifies_disconnect_before_slow_rpc_unblocks", func(t *testing.T) {
		tmpDir, err := os.MkdirTemp("", "corrald-eof-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })
		layout := &Layout{
			Home:        tmpDir,
			UID:         uint32(os.Getuid()),
			SocketPath:  filepath.Join(tmpDir, "d.sock"),
			ClientsJSON: filepath.Join(tmpDir, "clients.json"),
		}
		srv, err := NewServer(ServerConfig{Layout: layout, IdleTimeout: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		rpcEntered := make(chan struct{})
		releaseRPC := make(chan struct{})
		t.Cleanup(func() { close(releaseRPC) })
		srv.Register("test.slow_block", MethodOptions{}, func(ctx context.Context, conn *Conn, params json.RawMessage) (any, *proto.RPCError) {
			close(rpcEntered)
			<-releaseRPC
			return map[string]bool{"ok": true}, nil
		})
		disconnected := make(chan struct{}, 1)
		srv.OnGatewayDisconnect(func(_ *Conn) {
			select {
			case disconnected <- struct{}{}:
			default:
			}
		})

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		addr := &net.UnixAddr{Name: layout.SocketPath, Net: "unix"}
		ln, err := net.ListenUnix("unix", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		accepted := make(chan *net.UnixConn, 1)
		go func() {
			uc, aerr := ln.AcceptUnix()
			if aerr == nil {
				accepted <- uc
			}
		}()
		c2, err := net.DialUnix("unix", nil, addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c2.Close() })
		c1 := <-accepted
		conn := srv.newConn(c1, os.Getpid())
		srv.addConn(conn)
		srv.wg.Add(1)
		go srv.serveConn(ctx, conn)

		// 1. Complete daemon.hello so conn is tracked as a live gateway.
		if err := proto.WriteJSON(c2, proto.Request{
			ID:     1,
			Method: proto.MethodDaemonHello,
			Params: json.RawMessage(`{"protocol":1,"client_id":"gw-eof-test","client_name":"test"}`),
		}); err != nil {
			t.Fatal(err)
		}
		var helloResp proto.Response
		if err := proto.ReadJSON(c2, &helloResp); err != nil || helloResp.Error != nil {
			t.Fatalf("hello failed: resp=%+v err=%v", helloResp, err)
		}
		if srv.ConnectedGateways() != 1 {
			t.Fatalf("ConnectedGateways = %d, want 1", srv.ConnectedGateways())
		}

		// 2. Start a slow in-flight RPC that stays blocked.
		if err := proto.WriteJSON(c2, proto.Request{
			ID:     2,
			Method: "test.slow_block",
		}); err != nil {
			t.Fatal(err)
		}
		<-rpcEntered

		// 3. Close gateway connection (EOF) while test.slow_block is still blocked!
		_ = c2.Close()

		select {
		case <-disconnected:
		case <-time.After(2 * time.Second):
			t.Fatalf("OnGatewayDisconnect was delayed by blocked in-flight RPC!")
		}
		if srv.ConnectedGateways() != 0 {
			t.Fatalf("ConnectedGateways after EOF = %d, want 0", srv.ConnectedGateways())
		}
	})
}
