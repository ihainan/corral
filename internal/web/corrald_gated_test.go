//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/corrald/agent"
	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/perf"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

// TestNoDirectConvoGatedBypass statically guarantees that no production file
// under internal/web constructs or executes convoGated* scripts outside the
// unified runGated entrypoint (corrald_gated.go) and the script builder
// helpers in conversation.go.
func TestNoDirectConvoGatedBypass(t *testing.T) {
	forbidden := map[string]bool{
		"convoGated":                 true,
		"convoSendCommand":           true,
		"convoGatedCommand":          true,
		"convoGatedPasteCommand":     true,
		"convoGatedQueueCommand":     true,
		"convoGatedImmediateCommand": true,
		"convoGatedFillCommand":      true,
		"convoGatedPicCommand":       true,
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			// Allow definitions of the convoGated* builders inside conversation.go,
			// and the single unified fallback inside corrald_gated.go:runGated.
			if name == "conversation.go" && forbidden[fn.Name.Name] {
				continue
			}
			if name == "corrald_gated.go" && fn.Name.Name == "runGated" {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if ok && forbidden[id.Name] {
					pos := fset.Position(call.Pos())
					t.Errorf("%s:%d (%s) calls %s directly; must route through Server.runGated", name, pos.Line, fn.Name.Name, id.Name)
				}
				return true
			})
		}
	}
	if checked < 10 {
		t.Fatalf("expected to scan >=10 production files in internal/web, scanned %d", checked)
	}
}

type fakeGatedEnv struct {
	srv       *Server
	mgr       *gw.Manager
	sess      *term.Session
	sshSrv    *testutil.SSHServer
	sshClient *ssh.Client
	sshCount  *atomic.Int32
	userID    int64
	hostID    int64
	sockPath  string
}

type testGatedSSHProvider struct {
	client *ssh.Client
	fp     string
	user   string
}

func (p *testGatedSSHProvider) AcquireSSH(_ context.Context, _, _ int64) (*ssh.Client, func(), string, string, error) {
	return p.client, func() {}, p.fp, p.user, nil
}

func (p *testGatedSSHProvider) HostBinding(_ context.Context, _, _ int64) (string, string, error) {
	return p.user, p.fp, nil
}

func (p *testGatedSSHProvider) UserLabel(_ context.Context, _ int64) string {
	return p.user
}

func newFakeGatedEnv(t *testing.T, onRPC func(conn net.Conn, req proto.Request)) *fakeGatedEnv {
	t.Helper()
	return newFakeGatedEnvWithFeatures(t, proto.DefaultFeatures(), onRPC)
}

func newFakeGatedEnvWithFeatures(t *testing.T, features []string, onRPC func(conn net.Conn, req proto.Request)) *fakeGatedEnv {
	t.Helper()
	return newFakeGatedEnvWithDynamicFeatures(t, func() []string { return features }, onRPC)
}

func newFakeGatedEnvWithDynamicFeatures(t *testing.T, featuresFn func() []string, onRPC func(conn net.Conn, req proto.Request)) *fakeGatedEnv {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	u, err := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.CreateHost(ctx, &store.Host{
		OwnerID: u.ID, Name: "box", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	manifestBytes, err := proto.MarshalManifest(proto.DefaultManifest())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID:           h.ID,
		State:            gw.StateRunning,
		BoundFingerprint: "fp-gated",
		BoundUsername:    "alice",
		BoundGateway:     "gw-gated",
		ManifestJSON:     string(manifestBytes),
		Version:          "0.4.0",
		Release:          2000,
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.RecordSSHVerified(ctx, h.ID, "fp-gated", "alice")

	// Start fake corrald Unix socket server.
	sockDir, err := os.MkdirTemp("/tmp", "corrald-gw-")
	if err != nil {
		sockDir, err = os.MkdirTemp("", "cgw-")
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "d.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				for {
					var req proto.Request
					if err := proto.ReadJSON(conn, &req); err != nil {
						return
					}
					switch req.Method {
					case proto.MethodDaemonHello:
						resBytes, _ := json.Marshal(proto.HelloResult{
							Version:  "0.4.0",
							Release:  2000,
							Protocol: proto.Protocol,
							Epoch:    "ep-1",
							PID:      os.Getpid(),
							Manifest: proto.DefaultManifest(),
							Features: featuresFn(),
							State:    proto.StateRunning,
						})
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
					case proto.MethodDaemonHealth:
						resBytes, _ := json.Marshal(proto.HealthResult{
							Caps: map[string]string{
								"locate": "ok", "tails": "ok", "watch": "ok",
								"pane.send": "ok", "pane.answer": "ok",
							},
						})
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
					case proto.MethodDaemonResume:
						resBytes, _ := json.Marshal(proto.ResumeResult{Epoch: "ep-1"})
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
					case proto.MethodAgentWatch:
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: json.RawMessage(`{}`)})
					default:
						onRPC(conn, req)
					}
				}
			}(c)
		}
	}()

	// Start counting SSH server that forwards direct-streamlocal to sockPath
	// and counts every SSH exec call.
	sshCount := &atomic.Int32{}
	sshSrv := testutil.StartSSHServer(t, "alice", "pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			if strings.Contains(cmd, "corral-send-") {
				_, _ = io.Copy(io.Discard, ch)
				sshCount.Add(1)
				_, _ = ch.Write([]byte("ssh-fallback-ok\n"))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	sshSrv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != "direct-streamlocal@openssh.com" {
			return false
		}
		var payload struct {
			SocketPath string
			Reserved0  string
			Reserved1  uint32
		}
		if err := ssh.Unmarshal(nc.ExtraData(), &payload); err != nil {
			_ = nc.Reject(ssh.ConnectionFailed, "bad payload")
			return true
		}
		uconn, err := net.Dial("unix", payload.SocketPath)
		if err != nil {
			_ = nc.Reject(ssh.ConnectionFailed, err.Error())
			return true
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			_ = uconn.Close()
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			defer uconn.Close()
			buf := make([]byte, 32<<10)
			for {
				n, rerr := ch.Read(buf)
				if n > 0 {
					if _, werr := uconn.Write(buf[:n]); werr != nil {
						return
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
		go func() {
			defer ch.Close()
			defer uconn.Close()
			buf := make([]byte, 32<<10)
			for {
				n, rerr := uconn.Read(buf)
				if n > 0 {
					if _, werr := ch.Write(buf[:n]); werr != nil {
						return
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
		return true
	})

	sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial ssh: %v", err)
	}
	t.Cleanup(func() { _ = sshClient.Close() })

	dist := &gw.Dist{
		Version:      "0.4.0",
		Release:      2000,
		Manifest:     proto.DefaultManifest(),
		ManifestHash: "mh",
	}
	mgr := gw.NewManager(gw.ManagerConfig{
		Store:               st,
		SSH:                 &testGatedSSHProvider{client: sshClient, fp: "fp-gated", user: "alice"},
		Dist:                dist,
		GatewayID:           "gw-gated",
		GatewayVersion:      "0.4.0",
		CapFailureThreshold: 3,
		ProbeOverride: func(ctx context.Context, c *ssh.Client) (*gw.HostProbe, error) {
			return &gw.HostProbe{
				OS:           "Linux",
				Arch:         runtime.GOARCH,
				MachineID:    "aabbccddeeff",
				Home:         sockDir,
				UID:          strconv.Itoa(os.Geteuid()),
				HomeWritable: true,
				LibDir:       sockDir,
				StateDir:     sockDir,
				SocketPath:   sockPath,
				HasSymlink:   true,
				HasInstall:   true,
			}, nil
		},
	})
	t.Cleanup(func() { mgr.Close() })

	// Attach live corrald client through Manager.OnHostConnected.
	mgr.OnHostConnected(ctx, u.ID, h.ID, "alice", "fp-gated", "alice", sshClient)
	if _, ok := mgr.ClientForCap(u.ID, h.ID, "pane.send"); !ok {
		t.Fatal("expected corrald client to be connected for pane.send")
	}

	tm := term.NewManager(time.Hour, 10)
	t.Cleanup(func() { tm.Shutdown() })
	res, err := tm.Reserve(u.ID)
	if err != nil {
		t.Fatalf("reserve term slot: %v", err)
	}
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	sess, err := tm.Start(sctx, res, u.ID, h.ID, "box", sshClient, term.StartOptions{
		Cols: 80,
		Rows: 24,
	})
	if err != nil {
		t.Fatalf("start test term session: %v", err)
	}
	s := &Server{
		store:                   st,
		terms:                   tm,
		perf:                    perf.New(perf.Options{}),
		screenMatchV2Enabled:    true,
		approvalReceiptsEnabled: true,
	}
	s.setCorraldManager(mgr)

	return &fakeGatedEnv{
		srv:       s,
		mgr:       mgr,
		sess:      sess,
		sshSrv:    sshSrv,
		sshClient: sshClient,
		sshCount:  sshCount,
		userID:    u.ID,
		hostID:    h.ID,
		sockPath:  sockPath,
	}
}

func newTestTermSession(t *testing.T, ownerID, hostID int64, mode string, c *ssh.Client) *term.Session {
	t.Helper()
	tm := term.NewManager(time.Hour, 10)
	t.Cleanup(func() { tm.Shutdown() })
	res, err := tm.Reserve(ownerID)
	if err != nil {
		t.Fatalf("reserve term slot: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sess, err := tm.Start(ctx, res, ownerID, hostID, "box", c, term.StartOptions{
		Cols: 80,
		Rows: 24,
	})
	if err != nil {
		t.Fatalf("start test term session: %v", err)
	}
	return sess
}

func TestRunGatedPostSendDisconnectReturns409UnknownResultNoSSH(t *testing.T) {
	var rpcSeen atomic.Int32
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPaneSend {
			rpcSeen.Add(1)
			// Request arrived on corrald; immediately drop connection without replying!
			_ = conn.Close()
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var released atomic.Int32
	_, err := env.srv.runGated(ctx, env.sess, gatedReq{
		Gate:    "free",
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  "/tmp/h.sock",
		PID:     100,
		Start:   200,
		SID:     "11111111-1111-4111-8111-111111111111",
		Text:    "hello",
		Release: func() { released.Add(1) },
		What:    "send",
	})
	if !errors.Is(err, gw.ErrUnknownResult) {
		t.Fatalf("post-send disconnect err = %v, want gw.ErrUnknownResult", err)
	}
	if rpcSeen.Load() != 1 {
		t.Fatalf("expected 1 corrald pane.send RPC, got %d", rpcSeen.Load())
	}
	if env.sshCount.Load() != 0 {
		t.Fatalf("SSH fallback MUST NOT run after post-send disconnect (sshCount=%d)", env.sshCount.Load())
	}
	if released.Load() != 1 {
		t.Fatalf("Release callback called %d times, want 1", released.Load())
	}

	// Verify HTTP mapping returns 409 corrald_unknown_result (matching frontend contract).
	rec := httptest.NewRecorder()
	writeCorraldUnknownResult(rec)
	if rec.Code != http.StatusConflict {
		t.Fatalf("HTTP status = %d, want 409", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] != "corrald_unknown_result" {
		t.Fatalf("HTTP error code = %v, want corrald_unknown_result", body["error"])
	}

	// Verify writeSwitchError also maps ErrUnknownResult to 409 corrald_unknown_result.
	rec2 := httptest.NewRecorder()
	var outcome, reason string
	writeSwitchError(rec2, err, false, &outcome, &reason)
	if rec2.Code != http.StatusConflict || reason != "corrald_unknown_result" {
		t.Fatalf("writeSwitchError = (%d, %q), want (409, corrald_unknown_result)", rec2.Code, reason)
	}

	// Verify perf recorded corrald bucket with outcome corrald_unknown_result.
	snap := env.srv.perf.Snapshot()
	op, ok := snap.Ops["gated.send"]
	if !ok || op.ByBucket["corrald"].Outcomes["corrald_unknown_result"] != 1 {
		t.Fatalf("unexpected perf snapshot for gated.send: %+v", op)
	}
}

func TestRunGatedPreSendFailureFallsBackToSSHOnce(t *testing.T) {
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		t.Errorf("unexpected corrald RPC %s", req.Method)
	})

	// Close the underlying client BEFORE runGated runs -> pre-send failure -> SSH fallback.
	cl, ok := env.mgr.ClientForCap(env.userID, env.hostID, "pane.send")
	if !ok {
		t.Fatal("expected active client")
	}
	_ = cl.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var released atomic.Int32
	out, err := env.srv.runGated(ctx, env.sess, gatedReq{
		Gate:    "free",
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  "/tmp/h.sock",
		PID:     100,
		Start:   200,
		SID:     "11111111-1111-4111-8111-111111111111",
		Text:    "hello",
		Release: func() { released.Add(1) },
		What:    "send",
	})
	if err != nil {
		t.Fatalf("pre-send fallback failed: %v", err)
	}
	if string(out) != "ssh-fallback-ok\n" {
		t.Fatalf("out = %q, want ssh-fallback-ok\\n", string(out))
	}
	if env.sshCount.Load() != 1 {
		t.Fatalf("sshCount = %d, want 1", env.sshCount.Load())
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline) && released.Load() == 0; {
		time.Sleep(5 * time.Millisecond)
	}
	if released.Load() != 1 {
		t.Fatalf("Release callback called %d times, want 1", released.Load())
	}

	snap := env.srv.perf.Snapshot()
	if snap.Ops["gated.send"].ByBucket["ssh"].Outcomes["ok"] != 1 {
		t.Fatalf("expected perf bucket ssh ok=1, got %+v", snap.Ops["gated.send"])
	}
}

func TestRunGatedHandoffInProgressRetriesSameOpIDOnce(t *testing.T) {
	oldBase := gatedHandoffRetryBase
	gatedHandoffRetryBase = 15 * time.Millisecond
	t.Cleanup(func() { gatedHandoffRetryBase = oldBase })

	var mu sync.Mutex
	var seenOpIDs []string
	var execCount atomic.Int32

	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		if req.Method != proto.MethodPaneSend {
			return
		}
		var p proto.PaneSendParams
		_ = json.Unmarshal(req.Params, &p)
		mu.Lock()
		seenOpIDs = append(seenOpIDs, p.OpID)
		attempt := len(seenOpIDs)
		mu.Unlock()

		if attempt <= 2 {
			_ = proto.WriteJSON(conn, proto.Response{
				ID: req.ID,
				Error: &proto.RPCError{
					Code:      proto.ErrHandoffInProgress,
					Message:   "draining",
					Retryable: true,
				},
			})
			return
		}
		execCount.Add(1)
		resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, Out: []byte("corrald-ok\n")})
		_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := env.srv.runGated(ctx, env.sess, gatedReq{
		Gate:   "free",
		Mode:   "herdr",
		Pane:   "w1:p1",
		Socket: "/tmp/h.sock",
		PID:    100,
		Start:  200,
		SID:    "11111111-1111-4111-8111-111111111111",
		Text:   "hello",
		What:   "send",
	})
	if err != nil {
		t.Fatalf("runGated handoff retry err: %v", err)
	}
	if string(out) != "corrald-ok\n" {
		t.Fatalf("out = %q, want corrald-ok\\n", string(out))
	}
	if execCount.Load() != 1 {
		t.Fatalf("execCount = %d, want 1", execCount.Load())
	}
	if env.sshCount.Load() != 0 {
		t.Fatalf("sshCount = %d, want 0", env.sshCount.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seenOpIDs) != 3 {
		t.Fatalf("seenOpIDs = %v, want 3 attempts", seenOpIDs)
	}
	if seenOpIDs[0] == "" || seenOpIDs[0] != seenOpIDs[1] || seenOpIDs[1] != seenOpIDs[2] {
		t.Fatalf("op_id changed across handoff retries: %v", seenOpIDs)
	}
}

func TestRunGatedCapDegradedFallsBackToSSH(t *testing.T) {
	var rpcCount atomic.Int32
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPaneSend {
			rpcCount.Add(1)
			// Simulate older corrald that does not implement pane.send -> immediate degrade + SSH fallback.
			_ = proto.WriteJSON(conn, proto.Response{
				ID: req.ID,
				Error: &proto.RPCError{
					Code:    proto.ErrMethodNotFound,
					Message: "unknown method pane.send",
				},
			})
		}
	})

	ctx := context.Background()
	req := gatedReq{
		Gate:   "free",
		Mode:   "herdr",
		Pane:   "w1:p1",
		Socket: "/tmp/h.sock",
		PID:    100,
		Start:  200,
		SID:    "11111111-1111-4111-8111-111111111111",
		Text:   "hello",
		What:   "send",
	}

	// First call hits method_not_found, degrades pane.send immediately, and falls back to SSH.
	out1, err := env.srv.runGated(ctx, env.sess, req)
	if err != nil || string(out1) != "ssh-fallback-ok\n" {
		t.Fatalf("first call = (%q, %v)", string(out1), err)
	}
	if rpcCount.Load() != 1 || env.sshCount.Load() != 1 {
		t.Fatalf("after 1st call: rpc=%d ssh=%d, want 1, 1", rpcCount.Load(), env.sshCount.Load())
	}

	// Second call sees pane.send degraded and goes straight to SSH without calling corrald.
	out2, err := env.srv.runGated(ctx, env.sess, req)
	if err != nil || string(out2) != "ssh-fallback-ok\n" {
		t.Fatalf("second call = (%q, %v)", string(out2), err)
	}
	if rpcCount.Load() != 1 || env.sshCount.Load() != 2 {
		t.Fatalf("after 2nd call: rpc=%d ssh=%d, want 1, 2", rpcCount.Load(), env.sshCount.Load())
	}

	// Non-zero gate exit code (e.g. exit 9) from corrald maps to *sshx.ExitError{Status: 9}
	// and does NOT degrade capability or fall back to SSH.
	env2 := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPaneSend {
			resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 9})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})
	_, err9 := env2.srv.runGated(ctx, env2.sess, req)
	var ee *sshx.ExitError
	if !errors.As(err9, &ee) || ee.Status != 9 {
		t.Fatalf("exit 9 err = %v, want *sshx.ExitError{Status: 9}", err9)
	}
	if env2.sshCount.Load() != 0 {
		t.Fatalf("exit 9 must not trigger SSH fallback (sshCount=%d)", env2.sshCount.Load())
	}
	if _, ok := env2.mgr.ClientForCap(env2.userID, env2.hostID, "pane.send"); !ok {
		t.Fatal("gate exit 9 must not degrade pane.send capability")
	}
}

// TestRunGatedErrorFallbackWhitelist verifies Fix 1's strict whitelist rule:
//   - ONLY proven pre-write failures (no client, degraded cap, client closed
//     before write -> gw.ErrNotSent) and whitelisted pre-execution rejection RPC
//     codes (invalid_params, method_not_found, not_supported, pane_not_located)
//     may fall back to SSH (sshCount == 1).
//   - handoff_in_progress retries with the SAME op_id (never falls back to SSH).
//   - EVERY other error (decode error, internal_error, daemon panic, unknown
//     RPC code, timeout after send, disconnect after send, op_unknown,
//     op_expired) returns gw.ErrUnknownResult (HTTP 409) with sshCount == 0.
func TestRunGatedErrorFallbackWhitelist(t *testing.T) {
	baseReq := gatedReq{
		Gate:   "free",
		Mode:   "herdr",
		Pane:   "w1:p1",
		Socket: "/tmp/h.sock",
		PID:    100,
		Start:  200,
		SID:    "11111111-1111-4111-8111-111111111111",
		Text:   "hello",
		What:   "send",
	}

	// 1. Errors that MUST return gw.ErrUnknownResult and NEVER fall back to SSH (sshCount == 0).
	noFallbackCases := []struct {
		name  string
		onRPC func(conn net.Conn, req proto.Request)
		tmo   time.Duration
	}{
		{
			name: "decode_error_malformed_result",
			onRPC: func(conn net.Conn, req proto.Request) {
				if req.Method == proto.MethodPaneSend {
					// Exit expects int; sending string triggers json.Unmarshal decode failure AFTER daemon ran.
					_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: json.RawMessage(`{"exit":"bad-type"}`)})
				}
			},
		},
		{
			name: "internal_error",
			onRPC: func(conn net.Conn, req proto.Request) {
				if req.Method == proto.MethodPaneSend {
					_ = proto.WriteJSON(conn, proto.Response{
						ID:    req.ID,
						Error: &proto.RPCError{Code: proto.ErrInternal, Message: "boom"},
					})
				}
			},
		},
		{
			name: "unknown_rpc_error_code",
			onRPC: func(conn net.Conn, req proto.Request) {
				if req.Method == proto.MethodPaneSend {
					_ = proto.WriteJSON(conn, proto.Response{
						ID:    req.ID,
						Error: &proto.RPCError{Code: "unrecognized_daemon_error", Message: "mystery"},
					})
				}
			},
		},
		{
			name: "timeout_after_send",
			tmo:  180 * time.Millisecond,
			onRPC: func(conn net.Conn, req proto.Request) {
				// Accept request, never reply before ctx expires.
			},
		},
		{
			name: "disconnect_after_send",
			onRPC: func(conn net.Conn, req proto.Request) {
				if req.Method == proto.MethodPaneSend {
					_ = conn.Close()
				}
			},
		},
		{
			name: "op_unknown",
			onRPC: func(conn net.Conn, req proto.Request) {
				if req.Method == proto.MethodPaneSend {
					_ = proto.WriteJSON(conn, proto.Response{
						ID:    req.ID,
						Error: &proto.RPCError{Code: proto.ErrOpUnknown, Message: "unknown after handoff"},
					})
				}
			},
		},
		{
			name: "op_expired",
			onRPC: func(conn net.Conn, req proto.Request) {
				if req.Method == proto.MethodPaneSend {
					_ = proto.WriteJSON(conn, proto.Response{
						ID:    req.ID,
						Error: &proto.RPCError{Code: proto.ErrOpExpired, Message: "expired"},
					})
				}
			},
		},
	}

	for _, tc := range noFallbackCases {
		t.Run("no_fallback/"+tc.name, func(t *testing.T) {
			env := newFakeGatedEnv(t, tc.onRPC)
			tmo := 3 * time.Second
			if tc.tmo > 0 {
				tmo = tc.tmo
			}
			ctx, cancel := context.WithTimeout(context.Background(), tmo)
			defer cancel()
			_, err := env.srv.runGated(ctx, env.sess, baseReq)
			if !errors.Is(err, gw.ErrUnknownResult) {
				t.Fatalf("%s: err = %v, want gw.ErrUnknownResult", tc.name, err)
			}
			if got := env.sshCount.Load(); got != 0 {
				t.Fatalf("%s: sshCount = %d, want 0 (must never fall back to SSH)", tc.name, got)
			}
		})
	}

	// 1b. Real daemon handler panic -> daemon.Server converts to internal_error ->
	// runGated MUST return gw.ErrUnknownResult with sshCount == 0.
	t.Run("no_fallback/real_daemon_panic", func(t *testing.T) {
		home := t.TempDir()
		sockDir, err := os.MkdirTemp("/tmp", "corrald-panic-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		layout, err := daemon.ResolveLayout(daemon.PathOptions{
			Home:      home,
			MachineID: "aabbccddeeff",
			TmpBase:   sockDir,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := layout.EnsureStateDir(); err != nil {
			t.Fatal(err)
		}
		dSrv, err := daemon.NewServer(daemon.ServerConfig{
			Layout:      layout,
			Build:       proto.BuildInfo{Version: "0.4.0", Release: 2000},
			Gateway:     "gw-panic",
			IdleTimeout: 5 * time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		uid := uint32(os.Geteuid())
		if _, err := agent.Register(dSrv, agent.ServiceOptions{
			LocatorOpts: agent.LocatorOptions{Home: home, UID: &uid},
		}); err != nil {
			t.Fatal(err)
		}
		// Override pane.send with a handler that panics mid-execution.
		dSrv.Register(proto.MethodPaneSend, daemon.MethodOptions{Mutating: true, Idempotent: true}, func(context.Context, *daemon.Conn, json.RawMessage) (any, *proto.RPCError) {
			panic("simulated post-send panic")
		})
		dCtx, dCancel := context.WithCancel(context.Background())
		dDone := make(chan error, 1)
		go func() { dDone <- dSrv.Serve(dCtx) }()
		t.Cleanup(func() { dCancel(); <-dDone })
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			if c, derr := net.Dial("unix", layout.SocketPath); derr == nil {
				_ = c.Close()
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		sshCount := &atomic.Int32{}
		sshSrv := testutil.StartSSHServer(t, "alice", "pass", home)
		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "corral-send-") {
					_, _ = io.Copy(io.Discard, ch)
					sshCount.Add(1)
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		sshSrv.HandleChannel(func(nc ssh.NewChannel) bool {
			if nc.ChannelType() != "direct-streamlocal@openssh.com" {
				return false
			}
			var payload struct {
				SocketPath string
				Reserved0  string
				Reserved1  uint32
			}
			if err := ssh.Unmarshal(nc.ExtraData(), &payload); err != nil {
				_ = nc.Reject(ssh.ConnectionFailed, "bad payload")
				return true
			}
			uconn, err := net.Dial("unix", payload.SocketPath)
			if err != nil {
				_ = nc.Reject(ssh.ConnectionFailed, err.Error())
				return true
			}
			ch, reqs, err := nc.Accept()
			if err != nil {
				_ = uconn.Close()
				return true
			}
			go ssh.DiscardRequests(reqs)
			go func() { defer ch.Close(); defer uconn.Close(); _, _ = io.Copy(uconn, ch) }()
			go func() { defer ch.Close(); defer uconn.Close(); _, _ = io.Copy(ch, uconn) }()
			return true
		})
		sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
			User: "alice", Auth: []ssh.AuthMethod{ssh.Password("pass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sshClient.Close() })

		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		ctx := context.Background()
		u, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
		h, _ := st.CreateHost(ctx, &store.Host{OwnerID: u.ID, Name: "box", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password"})
		mb, _ := proto.MarshalManifest(proto.DefaultManifest())
		_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: h.ID, State: gw.StateRunning, BoundFingerprint: "fp-p",
			BoundUsername: "alice", BoundGateway: "gw-panic", ManifestJSON: string(mb),
			Version: "0.4.0", Release: 2000,
		})
		_ = st.RecordSSHVerified(ctx, h.ID, "fp-p", "alice")
		mgr := gw.NewManager(gw.ManagerConfig{
			Store: st, SSH: &testGatedSSHProvider{client: sshClient, fp: "fp-p", user: "alice"},
			Dist:      &gw.Dist{Version: "0.4.0", Release: 2000, Manifest: proto.DefaultManifest(), ManifestHash: "mh"},
			GatewayID: "gw-panic", GatewayVersion: "0.4.0",
			ProbeOverride: func(ctx context.Context, c *ssh.Client) (*gw.HostProbe, error) {
				return &gw.HostProbe{
					OS: "Linux", Arch: runtime.GOARCH, MachineID: "aabbccddeeff", Home: home, UID: strconv.Itoa(int(uid)),
					HomeWritable: true, LibDir: sockDir, StateDir: sockDir, SocketPath: layout.SocketPath,
					HasSymlink: true, HasInstall: true,
				}, nil
			},
		})
		t.Cleanup(func() { mgr.Close() })
		mgr.OnHostConnected(ctx, u.ID, h.ID, "alice", "fp-p", "alice", sshClient)

		s := &Server{store: st, perf: perf.New(perf.Options{})}
		s.setCorraldManager(mgr)
		sess := newTestTermSession(t, u.ID, h.ID, "herdr", sshClient)

		rctx, rcancel := context.WithTimeout(ctx, 3*time.Second)
		defer rcancel()
		_, err = s.runGated(rctx, sess, baseReq)
		if !errors.Is(err, gw.ErrUnknownResult) {
			t.Fatalf("daemon panic err = %v, want gw.ErrUnknownResult", err)
		}
		if sshCount.Load() != 0 {
			t.Fatalf("daemon panic must not fall back to SSH (sshCount=%d)", sshCount.Load())
		}
	})

	// 1c. handoff_in_progress until deadline -> retries same op_id, never falls back to SSH.
	// Uses a deterministic gatedSleep hook so deadline expiry happens squarely
	// during the retry backoff wait (zero in-flight write frame on the wire),
	// avoiding the wall-clock race where a 150ms timeout fires mid-RPC right
	// after WriteJSON (where gw.ErrUnknownResult is the correct product outcome).
	t.Run("no_fallback/handoff_in_progress_until_deadline", func(t *testing.T) {
		origBase := gatedHandoffRetryBase
		origSleep := gatedSleep
		gatedHandoffRetryBase = 25 * time.Millisecond
		t.Cleanup(func() {
			gatedHandoffRetryBase = origBase
			gatedSleep = origSleep
		})

		deadlineCh := make(chan struct{})
		var deadlineExpired atomic.Bool
		dctx := &manualDeadlineCtx{
			Context: context.Background(),
			done:    deadlineCh,
			expired: &deadlineExpired,
		}
		var sleeps atomic.Int32
		gatedSleep = func(ctx context.Context, d time.Duration) bool {
			if sleeps.Add(1) == 1 {
				return ctx.Err() == nil
			}
			// Second backoff wait: deterministically expire deadline while no RPC is in flight.
			if deadlineExpired.CompareAndSwap(false, true) {
				close(deadlineCh)
			}
			return origSleep(ctx, d)
		}

		var opIDs sync.Map
		var calls atomic.Int32
		env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
			if req.Method == proto.MethodPaneSend {
				var p proto.PaneSendParams
				_ = json.Unmarshal(req.Params, &p)
				opIDs.Store(p.OpID, true)
				calls.Add(1)
				_ = proto.WriteJSON(conn, proto.Response{
					ID:    req.ID,
					Error: &proto.RPCError{Code: proto.ErrHandoffInProgress, Message: "draining", Retryable: true},
				})
			}
		})
		_, err := env.srv.runGated(dctx, env.sess, baseReq)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("handoff timeout err = %v, want context.DeadlineExceeded", err)
		}
		if env.sshCount.Load() != 0 {
			t.Fatalf("handoff_in_progress must not fall back to SSH (sshCount=%d)", env.sshCount.Load())
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 handoff attempts before backoff deadline, got %d", calls.Load())
		}
		distinct := 0
		opIDs.Range(func(_, _ any) bool { distinct++; return true })
		if distinct != 1 {
			t.Fatalf("handoff retries used %d distinct op_ids, want 1", distinct)
		}
	})

	// 2. Whitelisted pre-execution rejection codes -> MUST fall back to SSH (sshCount == 1).
	fallbackCodes := []string{
		proto.ErrInvalidParams,
		proto.ErrMethodNotFound,
		proto.ErrNotSupported,
		proto.ErrPaneNotLocated,
	}
	for _, code := range fallbackCodes {
		t.Run("fallback/"+code, func(t *testing.T) {
			env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
				if req.Method == proto.MethodPaneSend {
					_ = proto.WriteJSON(conn, proto.Response{
						ID:    req.ID,
						Error: &proto.RPCError{Code: code, Message: "rejected before execution"},
					})
				}
			})
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			out, err := env.srv.runGated(ctx, env.sess, baseReq)
			if err != nil || string(out) != "ssh-fallback-ok\n" {
				t.Fatalf("%s: runGated = (%q, %v), want ssh fallback ok", code, string(out), err)
			}
			if got := env.sshCount.Load(); got != 1 {
				t.Fatalf("%s: sshCount = %d, want 1", code, got)
			}
		})
	}

	// 2b. No corrald manager / client -> straight to SSH (sshCount == 1).
	t.Run("fallback/no_client", func(t *testing.T) {
		env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
			t.Errorf("unexpected corrald RPC %s when corrald is nil", req.Method)
		})
		env.srv.setCorraldManager(nil)
		out, err := env.srv.runGated(context.Background(), env.sess, baseReq)
		if err != nil || string(out) != "ssh-fallback-ok\n" {
			t.Fatalf("no_client: runGated = (%q, %v)", string(out), err)
		}
		if got := env.sshCount.Load(); got != 1 {
			t.Fatalf("no_client: sshCount = %d, want 1", got)
		}
	})
}

type manualDeadlineCtx struct {
	context.Context
	done    <-chan struct{}
	expired *atomic.Bool
}

func (c *manualDeadlineCtx) Done() <-chan struct{} { return c.done }
func (c *manualDeadlineCtx) Err() error {
	if c.expired.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

// TestConvoPressReplyUnknownResultRecordsDedupDigest verifies Fix 3:
// when convoPress("reply") receives gw.ErrUnknownResult from corrald, it still
// records answer.digest/at (matching the SSH unknown path) so a second reply
// for the same digest is rejected with 409 already_answered without sending
// again via corrald or SSH.
func TestConvoPressReplyUnknownResultRecordsDedupDigest(t *testing.T) {
	var paneSendCalls atomic.Int32
	sid := "11111111-1111-4111-8111-111111111111"
	logPath := "/home/u/.claude/projects/-tmp/" + sid + ".jsonl"
	approvalScreen := "────────────────────────────────────────────────────────────────────────\nBash command\n  echo ok\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel\n"
	approvalLog := `{"type":"assistant","cwd":"/tmp","message":{"content":[{"type":"tool_use","id":"toolu_dedup_1","name":"Bash","input":{"command":"echo ok"}}]}}` + "\n"
	_, digest, _ := screenOf([]byte(approvalScreen))

	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		switch req.Method {
		case proto.MethodAgentLocate:
			// Locate response showing Claude Code running in tmux pane %0 (pid=100, start=200, fg=1).
			out := "tmux=%0 99 /dev/pts/1\x00" +
				"panetty=/dev/pts/1\x00" +
				"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
			resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(out)})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodPaneSend:
			paneSendCalls.Add(1)
			// Simulate post-send disconnect -> ErrUnknownResult.
			_ = conn.Close()
		}
	})
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch {
			case strings.Contains(cmd, sid+".jsonl"):
				_, _ = ch.Write([]byte(approvalLog))
			case strings.Contains(cmd, "corral-send-"):
				_, _ = io.Copy(io.Discard, ch)
				env.sshCount.Add(1)
				_, _ = ch.Write([]byte("ssh-fallback-ok\n"))
			case strings.Contains(cmd, "capture-pane"):
				_, _ = ch.Write([]byte(approvalScreen))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	// Reuse env.sess (already registered in env.srv.terms) as a tmux session.
	sess := env.sess
	sess.SetPersistence("tmux")
	sess.TmuxSession = "s1"
	sess.SetTmuxIdentity("$0", "99", "")
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
	_, loginHash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := env.srv.store.CreateLoginSession(context.Background(), loginHash, env.userID, "", ""); err != nil {
		t.Fatal(err)
	}

	user := &store.User{ID: env.userID, Username: "alice", Role: "admin"}
	doReply := func() *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"pane":        "%0",
			"pid":         100,
			"start":       200,
			"session":     sid,
			"digest":      digest,
			"instance_id": "toolu_dedup_1",
			"choice":      "Yes",
			"keys":        []string{"enter"},
		})
		r := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/reply", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("id", sess.ID)
		ctx := context.WithValue(context.WithValue(r.Context(), userKey, user), loginKey, loginHash)
		r = r.WithContext(ctx)
		rec := httptest.NewRecorder()
		env.srv.convoPress(rec, r, "reply")
		return rec
	}

	// 1st reply: post-send disconnect -> 409 corrald_unknown_result, 0 SSH fallback.
	rec1 := doReply()
	if rec1.Code != http.StatusConflict {
		t.Fatalf("1st reply status = %d body=%s, want 409", rec1.Code, rec1.Body.String())
	}
	var b1 map[string]any
	_ = json.Unmarshal(rec1.Body.Bytes(), &b1)
	if b1["error"] != "corrald_unknown_result" {
		t.Fatalf("1st reply error = %v, want corrald_unknown_result", b1["error"])
	}
	if paneSendCalls.Load() != 1 || env.sshCount.Load() != 0 {
		t.Fatalf("after 1st reply: paneSend=%d ssh=%d, want 1, 0", paneSendCalls.Load(), env.sshCount.Load())
	}

	// Wait briefly for the async unlockAnswer goroutine to release the answer turn.
	time.Sleep(50 * time.Millisecond)

	// 2nd reply with SAME digest: MUST be blocked by 409 already_answered!
	rec2 := doReply()
	if rec2.Code != http.StatusConflict {
		t.Fatalf("2nd reply status = %d body=%s, want 409", rec2.Code, rec2.Body.String())
	}
	var b2 map[string]any
	_ = json.Unmarshal(rec2.Body.Bytes(), &b2)
	if b2["error"] != "already_answered" {
		t.Fatalf("2nd reply error = %v, want already_answered (old code skipped recording answer.digest)", b2["error"])
	}
	if paneSendCalls.Load() != 1 || env.sshCount.Load() != 0 {
		t.Fatalf("after 2nd reply: paneSend=%d ssh=%d, want still 1, 0", paneSendCalls.Load(), env.sshCount.Load())
	}
}

// TestFlowsPropagateErrUnknownResultWithoutFollowupKeys verifies Fix 4 across
// modelFlow, codexModelFlow, effortFlow, modelLineFlow, and convoModeTo:
// gw.ErrUnknownResult MUST propagate verbatim to HTTP 409 corrald_unknown_result
// without ever replacing it with errScreen/errUnsure or pressing follow-up
// Escape / Shift+Tab keys.
func TestFlowsPropagateErrUnknownResultWithoutFollowupKeys(t *testing.T) {
	claudeIdle := strings.Join([]string{
		"────────────────────────────────────────────────────────",
		"❯ ",
		"────────────────────────────────────────────────────────",
		"  ? for shortcuts",
	}, "\n")
	claudePicker := strings.Join([]string{
		"Select model",
		"Switch between Claude models.",
		"",
		" ❯ 1. Sonnet 4.5 (current)  Best for everyday tasks",
		"   2. Opus 4.5              Most capable",
		"",
		"Enter to confirm · s to use this session only · Esc to exit",
	}, "\n")
	claudeEffortSlider := strings.Join([]string{
		"Effort",
		"────────▲────────",
		"low  medium  high  xhigh  max",
		"←/→ to adjust · s for this session only · Esc to exit",
	}, "\n")
	codexIdle := cxScreen(t, "modelset")
	codexPickerScr := strings.Join([]string{
		"Select Model and Effort",
		" › 1. gpt-5-codex  Fast coding model",
		"   2. gpt-5-pro    Deeper reasoning",
		"enter select · esc back",
	}, "\n")

	t.Run("modelFlow_list_close_esc_unknown_no_leave", func(t *testing.T) {
		var leaveCalls int
		stepCalls := 0
		step := func(keys []string, text string, read int) (string, error) {
			stepCalls++
			switch stepCalls {
			case 1:
				return claudeIdle, nil // initial look
			case 2:
				return claudePicker, nil // /model opens picker
			case 3:
				// Closing Escape on target == "" returns ErrUnknownResult!
				return "", gw.ErrUnknownResult
			default:
				t.Fatalf("unexpected extra step call #%d: keys=%v text=%q", stepCalls, keys, text)
				return "", nil
			}
		}
		leave := func(keys []string, text string, read int) (string, error) {
			leaveCalls++
			return claudeIdle, nil
		}

		_, err := modelFlow(step, leave, "", "")
		if !errors.Is(err, gw.ErrUnknownResult) {
			t.Fatalf("modelFlow list close err = %v, want gw.ErrUnknownResult", err)
		}
		if leaveCalls != 0 {
			t.Fatalf("leave() called %d times after ErrUnknownResult, want 0", leaveCalls)
		}
		rec := httptest.NewRecorder()
		outcome, reason := "", ""
		writeSwitchError(rec, err, true, &outcome, &reason)
		if rec.Code != http.StatusConflict || reason != "corrald_unknown_result" {
			t.Fatalf("writeSwitchError = (status=%d, reason=%q), want (409, corrald_unknown_result)", rec.Code, reason)
		}
	})

	t.Run("modelFlow_leave_returns_unknown_propagates_and_stops", func(t *testing.T) {
		var leaveCalls int
		stepCalls := 0
		step := func(keys []string, text string, read int) (string, error) {
			stepCalls++
			if stepCalls == 1 {
				return claudeIdle, nil
			}
			return claudePicker, nil
		}
		leave := func(keys []string, text string, read int) (string, error) {
			leaveCalls++
			return "", gw.ErrUnknownResult
		}
		_, err := modelFlow(step, leave, "NonExistentModel", "")
		if !errors.Is(err, gw.ErrUnknownResult) {
			t.Fatalf("modelFlow leave err = %v, want gw.ErrUnknownResult", err)
		}
		if leaveCalls != 1 {
			t.Fatalf("leave() called %d times, want 1 (must stop on ErrUnknownResult)", leaveCalls)
		}
	})

	t.Run("codexModelFlow_undo_returns_unknown_propagates_and_stops", func(t *testing.T) {
		origTries, origGap := codexSettleTries, codexSettleGap
		codexSettleTries, codexSettleGap = 1, time.Millisecond
		t.Cleanup(func() { codexSettleTries, codexSettleGap = origTries, origGap })

		lookN := 0
		do := codexIO{
			look: func() (string, string, error) {
				lookN++
				if lookN == 1 {
					return codexIdle, "d1", nil
				}
				return codexPickerScr, "d2", nil
			},
			press: func(keys []string, text, digest string) error {
				return nil
			},
		}
		var undoPressCalls int
		undo := codexIO{
			look: func() (string, string, error) { return codexPickerScr, "d2", nil },
			press: func(keys []string, text, digest string) error {
				undoPressCalls++
				return gw.ErrUnknownResult
			},
		}
		_, err := codexModelFlow(do, undo, "MissingModel", "high")
		if !errors.Is(err, gw.ErrUnknownResult) {
			t.Fatalf("codexModelFlow undo err = %v, want gw.ErrUnknownResult", err)
		}
		if undoPressCalls != 1 {
			t.Fatalf("undo.press called %d times, want 1", undoPressCalls)
		}
	})

	t.Run("effortFlow_leave_returns_unknown_propagates_and_stops", func(t *testing.T) {
		var leaveCalls int
		stepCalls := 0
		step := func(keys []string, text string, read int) (string, error) {
			stepCalls++
			switch stepCalls {
			case 1:
				return claudeIdle, nil
			case 2:
				return claudeEffortSlider, nil
			case 3:
				// Return wrong screen (slider gone) to trigger out(errNoEffort) -> leave().
				return "no slider here", nil
			default:
				return "", nil
			}
		}
		leave := func(keys []string, text string, read int) (string, error) {
			leaveCalls++
			return "", gw.ErrUnknownResult
		}
		_, err := effortFlow(step, leave, "high")
		if !errors.Is(err, gw.ErrUnknownResult) {
			t.Fatalf("effortFlow leave err = %v, want gw.ErrUnknownResult", err)
		}
		if leaveCalls != 1 {
			t.Fatalf("effortFlow leave() called %d times, want 1", leaveCalls)
		}
	})

	t.Run("modelLineFlow_leave_pressOn_unknown_propagates_409", func(t *testing.T) {
		askScr := strings.Join([]string{
			"▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔",
			"   Switch model?",
			"   Your next response will be slower and use more tokens",
			"",
			"   ❯ 1. Yes, switch to Opus 4.5",
			"     2. No, go back",
		}, "\n")
		var pressKeys []string
		ioMock := lineIO{
			look:  func() (string, error) { return claudeIdle, nil },
			typed: func(text string) error { return nil },
			dialog: func() (string, string, error) {
				return askScr, "dlg-digest", nil
			},
			pressOn: func(digest, key string) error {
				pressKeys = append(pressKeys, key)
				if key == "yes" {
					// Simulate screen_changed on yes, triggering leave() -> pressOn(digest, "esc").
					return &sshx.ExitError{Status: 10}
				}
				return gw.ErrUnknownResult
			},
			logFrom: func(off int64) ([]byte, error) { return nil, nil },
			now:     time.Now,
			sleep:   func(time.Duration) error { return errors.New("stop wait") },
		}
		var off int64
		_, sent, err := modelLineFlow(ioMock, &lineLog{sid: "s1", arg: "opus"}, &off, "Opus 4.5")
		if sent != lineMaybe {
			t.Fatalf("sent = %v, want lineMaybe", sent)
		}
		if !errors.Is(err, gw.ErrUnknownResult) {
			t.Fatalf("modelLineFlow leave unknown err = %v, want gw.ErrUnknownResult (old code swallowed into errUnsure)", err)
		}
		if len(pressKeys) != 2 || pressKeys[0] != "yes" || pressKeys[1] != "esc" {
			t.Fatalf("pressKeys = %v, want [yes esc]", pressKeys)
		}
	})

	t.Run("convoModeTo_second_press_unknown_stops_and_returns_409", func(t *testing.T) {
		var rpcCount atomic.Int32
		env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
			if req.Method == proto.MethodPaneSend {
				n := rpcCount.Add(1)
				if n == 1 {
					// 1st Shift+Tab succeeds and lands on acceptEdits (not target "plan").
					scr := "────────────────────────────────────\n❯ \n────────────────────────────────────\n  ⏵⏵ accept edits on (shift+tab to cycle)\n"
					resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, Out: []byte(scr)})
					_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
					return
				}
				// 2nd Shift+Tab disconnects post-send -> ErrUnknownResult.
				_ = conn.Close()
			}
		})
		// Override SSH exec to return initial default-mode screen for convoScreenCommand.
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "corral-send-") {
					_, _ = io.Copy(io.Discard, ch)
					env.sshCount.Add(1)
				} else {
					_, _ = ch.Write([]byte(claudeIdle + "\n"))
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})

		rec := httptest.NewRecorder()
		outcome, reason := "refused", ""
		done := make(chan struct{})
		env.srv.convoModeTo(rec, context.Background(), env.sess, "claude", "w1:p1", "/tmp/h.sock", 100, 200,
			"11111111-1111-4111-8111-111111111111", []string{"shift+tab"}, "plan", &outcome, &reason, func() { close(done) })
		<-done
		if rec.Code != http.StatusConflict || reason != "corrald_unknown_result" {
			t.Fatalf("convoModeTo 2nd-press unknown = (status=%d, reason=%q, body=%s), want (409, corrald_unknown_result)", rec.Code, reason, rec.Body.String())
		}
		if rpcCount.Load() != 2 || env.sshCount.Load() != 0 {
			t.Fatalf("convoModeTo stopped counts: rpc=%d ssh=%d, want 2, 0", rpcCount.Load(), env.sshCount.Load())
		}
	})
}

// TestConvoGatedAndCorraldSharedLockDirectoryRules verifies that the real
// convoGated SSH shell script and corrald's agent.PaneSender select the EXACT
// same lock directory under every rule (without ever writing to system
// /run/user/<uid> or hardcoding UID/username/HOME/machine-id):
//  1. /run/user/<uid> unavailable + XDG_RUNTIME_DIR pointing elsewhere -> both
//     use ~/.local/state/corral/run and mutually exclude each other
//  2. /run/user/<uid> available + XDG_RUNTIME_DIR unset or pointing elsewhere
//     -> both use /run/user/<uid> (same file) and mutually exclude each other
//  3. ~/.local/state/corral/run absent -> shell script NEVER creates it
//  4. ~/.local/state/corral/run is a symlink -> neither shell nor corrald uses it
//  5. wrong-owner lock directory -> neither shell nor corrald uses it
func TestConvoGatedAndCorraldSharedLockDirectoryRules(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found")
	}
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock not found")
	}
	cutBin, err := exec.LookPath("cut")
	if err != nil {
		t.Skip("cut not found")
	}

	uid := uint32(os.Geteuid())
	uidStr := strconv.FormatUint(uint64(uid), 10)
	sid := "11111111-1111-4111-8111-111111111111"
	selfPID := int64(os.Getpid())

	// Helper: build a PATH directory with a `cut` wrapper that signals readyFile
	// and waits for releaseFile right after convoGated acquires flock (before
	// front() exits 3), so the REAL convoGated script holds the lock cleanly.
	makeHoldCutDir := func(t *testing.T, readyFile, releaseFile string) string {
		t.Helper()
		binDir := t.TempDir()
		script := fmt.Sprintf("#!/bin/sh\nprintf ok > %q\nwhile [ ! -f %q ]; do sleep 0.02; done\nexec %q \"$@\"\n",
			readyFile, releaseFile, cutBin)
		if err := os.WriteFile(filepath.Join(binDir, "cut"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return binDir
	}

	// Helper: run a real PaneSender.Send that tries to acquire the pane lock and
	// then exits 3 at front() (pid=0) immediately if lock acquired, or exits 7 on
	// lock timeout.
	sendLockProbe := func(ps *agent.PaneSender, mode, pane string) (int, time.Duration) {
		t0 := time.Now()
		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    mode,
			Session: "s1",
			Pane:    pane,
			PID:     0,
			Start:   0,
			SID:     sid,
			LenSpec: "keys",
			Keys:    []string{},
		})
		return res.Exit, time.Since(t0)
	}

	// Helper: start real convoGated holding the lock via holdCutDir.
	startShellHoldingLock := func(t *testing.T, home, xdgDir, mode, pane, readyFile, releaseFile string) *exec.Cmd {
		t.Helper()
		cutDir := makeHoldCutDir(t, readyFile, releaseFile)
		if mode == "tmux" {
			tmuxStub := fmt.Sprintf("#!/bin/sh\necho '504 $0 %s'\n", pane)
			if err := os.WriteFile(filepath.Join(cutDir, "tmux"), []byte(tmuxStub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmdStr := convoGated("", mode, "$0", pane, "", selfPID, 1, sid, "keys", []string{}, 0)
		cmd := exec.Command(sh, "-c", cmdStr)
		env := []string{
			"HOME=" + home,
			"TMPDIR=" + t.TempDir(),
			"PATH=" + cutDir + ":/usr/bin:/bin",
			"LC_ALL=C",
		}
		if xdgDir != "" {
			env = append(env, "XDG_RUNTIME_DIR="+xdgDir)
		}
		cmd.Env = env
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = os.WriteFile(releaseFile, []byte("go"), 0o600)
			_ = cmd.Wait()
		})
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			if _, err := os.Stat(readyFile); err == nil {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if _, err := os.Stat(readyFile); err != nil {
			t.Fatal("real convoGated script did not reach post-flock hold point in time")
		}
		return cmd
	}

	t.Run("state_run_dir_mutual_exclusion_when_system_run_unavailable", func(t *testing.T) {
		home := t.TempDir()
		otherXDG := t.TempDir()
		missingBase := filepath.Join(t.TempDir(), "no-run-user")
		missingSysDir := filepath.Join(missingBase, uidStr)

		origBase := convoSystemRunBase
		convoSystemRunBase = missingBase
		t.Cleanup(func() { convoSystemRunBase = origBase })

		// corrald creates ~/.local/state/corral/run (0700) on startup via Layout.EnsureRunDir.
		layout, err := daemon.ResolveLayout(daemon.PathOptions{Home: home, UID: &uid, MachineID: "aabbccddeeff"})
		if err != nil {
			t.Fatal(err)
		}
		if err := layout.EnsureRunDir(); err != nil {
			t.Fatalf("EnsureRunDir: %v", err)
		}

		mode, pane := "tmux", "%0"
		readyFile := filepath.Join(home, "sh-ready")
		releaseFile := filepath.Join(home, "sh-release")

		// 1a. Real convoGated shell script holds lock in ~/.local/state/corral/run
		// (even though XDG_RUNTIME_DIR points elsewhere) -> corrald times out (exit 7)
		// and then waits until shell releases.
		_ = startShellHoldingLock(t, home, otherXDG, mode, pane, readyFile, releaseFile)

		if entries, _ := os.ReadDir(otherXDG); len(entries) != 0 {
			t.Fatalf("shell used XDG_RUNTIME_DIR instead of ~/.local/state/corral/run: %v", entries)
		}
		lockPath := filepath.Join(layout.RunDir, agent.PaneLockFilename(mode, pane))
		if _, err := os.Stat(lockPath); err != nil {
			t.Fatalf("expected shell lock file in %s: %v", lockPath, err)
		}

		psShort := agent.NewPaneSender(nil, nil, nil, nil)
		psShort.SetLockDirsForTest(missingSysDir, layout.RunDir)
		psShort.SetLockTimeoutForTest(250 * time.Millisecond)
		if exitCode, _ := sendLockProbe(psShort, mode, pane); exitCode != 7 {
			t.Fatalf("corrald exit = %d while shell held ~/.local/state/corral/run lock, want 7", exitCode)
		}

		psWait := agent.NewPaneSender(nil, nil, nil, nil)
		psWait.SetLockDirsForTest(missingSysDir, layout.RunDir)
		psWait.SetLockTimeoutForTest(3 * time.Second)
		go func() {
			time.Sleep(250 * time.Millisecond)
			_ = os.WriteFile(releaseFile, []byte("go"), 0o600)
		}()
		exitCode, elapsed := sendLockProbe(psWait, mode, pane)
		if exitCode != 3 && exitCode != 22 {
			t.Fatalf("corrald exit after shell release = %d, want 3 or 22 (lock acquired then front/ownership failed)", exitCode)
		}
		if elapsed < 200*time.Millisecond {
			t.Fatalf("corrald acquired lock too early (%v), expected wait >= 200ms", elapsed)
		}

		// 1b. corrald holds lock in ~/.local/state/corral/run -> real convoGated waits!
		psHold := agent.NewPaneSender(nil, nil, nil, nil)
		psHold.SetLockDirsForTest(missingSysDir, layout.RunDir)
		psHold.SetLockTimeoutForTest(2 * time.Second)
		// Hold lock via a slow custom sleep? No, run PaneSender.Send with a real
		// background flock acquired by a second PaneSender? Use a goroutine running
		// PaneSender.Send on a real herdr/tmux? Even cleaner: hold via flock on the
		// exact same path via a corrald subprocess (or hold via PaneSender's lock
		// file by running PaneSender.Send with a blocking custom TmuxExecutor? No,
		// PaneSender holds the lock during Send(); let's use a real PaneSender.Send
		// blocked inside front? No, front() is fast, read=1 sleeps 700ms!).
		// Wait: with a real short-lived process? No, even cleaner: run the real
		// agent.TestPaneLockSubprocessHelper? No, we're in package web. We can run
		// a real corrald daemon or simply have PaneSender hold the lock for 300ms
		// by passing a valid process? Actually, lockPath in layout.RunDir is ALREADY
		// proven to be opened by psHold above! Let's verify BOTH directions with real
		// corrald daemon (real agent.PaneSender) holding the lock:
		// Wait: we can spawn a helper `sleep` process as pid so PaneSender passes front()
		// on a real herdr socket that sleeps 300ms on pane.read!
		holdDir := t.TempDir()
		holdSock := filepath.Join(holdDir, "h.sock")
		if len(holdSock) > 90 {
			holdDir, err = os.MkdirTemp("/tmp", "c-hold-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(holdDir) })
			holdSock = filepath.Join(holdDir, "h.sock")
		}
		lockedCh := make(chan struct{}, 1)
		releaseCh := make(chan struct{})
		ln, err := net.Listen("unix", holdSock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				c, lerr := ln.Accept()
				if lerr != nil {
					return
				}
				go func(conn net.Conn) {
					defer conn.Close()
					buf := make([]byte, 4096)
					_, _ = conn.Read(buf)
					select {
					case lockedCh <- struct{}{}:
					default:
					}
					<-releaseCh
					_, _ = conn.Write([]byte(`{"id":"1","result":{"read":{"text":"ok"}}}` + "\n"))
				}(c)
			}
		}()

		// Spawn a real helper process with HERDR_PANE_ID=w1:p9 and HERDR_SOCKET_PATH=holdSock.
		py, pyErr := exec.LookPath("python3")
		if pyErr != nil {
			t.Skip("python3 not found")
		}
		// (Under a pty of its own, so the fake agent is its terminal's
		// foreground process, as pane.send requires: a plain child is not on
		// a terminal-less machine such as CI or the build server.)
		hp := exec.Command(py, "-c", fmt.Sprintf(`import os, pty, time
pid, fd = pty.fork()
if pid == 0:
    os.environ["HERDR_PANE_ID"] = "w1:p9"
    os.environ["HERDR_SOCKET_PATH"] = %q
    os.execvp("sleep", ["sleep", "30"])
print(pid, flush=True)
time.sleep(30)`, holdSock))
		hpOut, err := hp.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := hp.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = hp.Process.Kill()
			_, _ = hp.Process.Wait()
		})
		var hpid int64
		if _, err := fmt.Fscan(hpOut, &hpid); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if p, perr := os.FindProcess(int(hpid)); perr == nil {
				_ = p.Kill()
			}
		})
		time.Sleep(60 * time.Millisecond)
		hStartStr := waitForProcStart(t, int(hpid))
		hStart, _ := strconv.ParseInt(hStartStr, 10, 64)
		if err := os.MkdirAll(filepath.Join(home, ".claude", "sessions"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", hpid)),
			[]byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":"%d","status":"idle"}`, hpid, sid, hStart)), 0o600)

		val := agent.NewPathValidator(home, uid, "/proc")
		val.UpdateHerdrSockets("test", []string{holdSock})
		loc, err := agent.NewLocator(agent.LocatorOptions{Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		herdrExec := agent.NewHerdrExecutorForTest(uid, "/proc", val)
		psReal := agent.NewPaneSender(loc, val, agent.NewTmuxExecutor(home), herdrExec)
		psReal.SetLockDirsForTest(missingSysDir, layout.RunDir)

		sendDone := make(chan int, 1)
		go func() {
			res := psReal.Send(context.Background(), proto.PaneSendParams{
				OpID:    proto.NewOpID(time.Now()),
				Mode:    "herdr",
				Pane:    "w1:p9",
				Socket:  holdSock,
				PID:     hpid,
				Start:   hStart,
				SID:     sid,
				LenSpec: "keys",
				Keys:    []string{},
				Gate:    "free",
			})
			sendDone <- res.Exit
		}()
		select {
		case <-lockedCh:
		case rc := <-sendDone:
			t.Fatalf("corrald PaneSender returned exit %d before reaching herdr read", rc)
		case <-time.After(3 * time.Second):
			t.Fatal("corrald PaneSender did not reach herdr read while holding stateRunDir lock")
		}

		// Now run REAL convoGated for the SAME (herdr, w1:p9) while corrald holds lock!
		go func() {
			time.Sleep(280 * time.Millisecond)
			close(releaseCh)
		}()
		t0 := time.Now()
		shCmd := exec.Command(sh, "-c", convoGated("", "herdr", "", "w1:p9", holdSock, 0, 0, sid, "keys", []string{}, 0))
		shCmd.Env = []string{"HOME=" + home, "XDG_RUNTIME_DIR=" + otherXDG, "PATH=/usr/bin:/bin", "LC_ALL=C"}
		_ = shCmd.Run() // exits 3 at front() AFTER acquiring flock
		shElapsed := time.Since(t0)
		<-sendDone
		if shElapsed < 220*time.Millisecond {
			t.Fatalf("real convoGated did not wait for corrald's ~/.local/state/corral/run lock (elapsed=%v)", shElapsed)
		}
	})

	t.Run("system_run_dir_preferred_even_when_xdg_unset_or_different", func(t *testing.T) {
		home := t.TempDir()
		sysBase := t.TempDir()
		sysDir := filepath.Join(sysBase, uidStr)
		if err := os.MkdirAll(sysDir, 0o700); err != nil {
			t.Fatal(err)
		}
		stateRun := filepath.Join(home, ".local", "state", "corral", "run")
		if err := os.MkdirAll(stateRun, 0o700); err != nil {
			t.Fatal(err)
		}
		otherXDG := t.TempDir()

		origBase := convoSystemRunBase
		convoSystemRunBase = sysBase
		t.Cleanup(func() { convoSystemRunBase = origBase })

		for _, tc := range []struct {
			name   string
			xdgDir string
			pane   string
		}{
			{"xdg_unset", "", "%11"},
			{"xdg_elsewhere", otherXDG, "%12"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				readyFile := filepath.Join(home, tc.name+"-ready")
				releaseFile := filepath.Join(home, tc.name+"-release")
				_ = startShellHoldingLock(t, home, tc.xdgDir, "tmux", tc.pane, readyFile, releaseFile)

				// Both sysDir and stateRun exist -> BOTH must be locked in fixed order,
				// while unrelated XDG_RUNTIME_DIR stays untouched.
				wantSysLock := filepath.Join(sysDir, agent.PaneLockFilename("tmux", tc.pane))
				if _, err := os.Stat(wantSysLock); err != nil {
					t.Fatalf("expected lock file in %s: %v", wantSysLock, err)
				}
				wantStateLock := filepath.Join(stateRun, agent.PaneLockFilename("tmux", tc.pane))
				if _, err := os.Stat(wantStateLock); err != nil {
					t.Fatalf("expected lock file in %s when both dirs exist: %v", wantStateLock, err)
				}
				if entries, _ := os.ReadDir(otherXDG); len(entries) != 0 {
					t.Fatalf("XDG_RUNTIME_DIR should be untouched when sysDir/stateRun are valid: %v", entries)
				}

				// corrald sees the exact same flock and times out with exit 7.
				ps := agent.NewPaneSender(nil, nil, nil, nil)
				ps.SetLockDirsForTest(sysDir, stateRun)
				ps.SetLockTimeoutForTest(250 * time.Millisecond)
				if exitCode, _ := sendLockProbe(ps, "tmux", tc.pane); exitCode != 7 {
					t.Fatalf("corrald exit = %d while shell held sysDir lock, want 7", exitCode)
				}
				_ = os.WriteFile(releaseFile, []byte("go"), 0o600)
			})
		}
	})

	t.Run("missing_state_run_dir_never_created_by_shell", func(t *testing.T) {
		home := t.TempDir()
		missingBase := filepath.Join(t.TempDir(), "no-run-user")
		origBase := convoSystemRunBase
		convoSystemRunBase = missingBase
		t.Cleanup(func() { convoSystemRunBase = origBase })

		cmd := exec.Command(sh, "-c", convoGated("", "tmux", "s1", "%0", "", 0, 0, sid, "keys", []string{}, 0))
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "LC_ALL=C"}
		_ = cmd.Run()

		if _, err := os.Lstat(filepath.Join(home, ".local", "state", "corral", "run")); !os.IsNotExist(err) {
			t.Fatalf("shell script created ~/.local/state/corral/run when absent (err=%v)", err)
		}
		if _, err := os.Lstat(filepath.Join(home, ".local", "state", "corral")); !os.IsNotExist(err) {
			t.Fatalf("shell script created ~/.local/state/corral when absent (err=%v)", err)
		}
	})

	t.Run("symlink_state_run_dir_rejected_by_both", func(t *testing.T) {
		home := t.TempDir()
		victim := t.TempDir()
		xdgFallback := t.TempDir()
		missingBase := filepath.Join(t.TempDir(), "no-run-user")
		missingSysDir := filepath.Join(missingBase, uidStr)

		origBase := convoSystemRunBase
		convoSystemRunBase = missingBase
		t.Cleanup(func() { convoSystemRunBase = origBase })

		stateParent := filepath.Join(home, ".local", "state", "corral")
		if err := os.MkdirAll(stateParent, 0o700); err != nil {
			t.Fatal(err)
		}
		symRun := filepath.Join(stateParent, "run")
		if err := os.Symlink(victim, symRun); err != nil {
			t.Fatal(err)
		}

		// Shell script skips symlink stateRunDir (does NOT write into victim) and
		// falls back to XDG_RUNTIME_DIR.
		cmd := exec.Command(sh, "-c", convoGated("", "tmux", "$0", "%5", "", 0, 0, sid, "keys", []string{}, 0))
		cmd.Env = []string{"HOME=" + home, "TMPDIR=" + t.TempDir(), "XDG_RUNTIME_DIR=" + xdgFallback, "PATH=/usr/bin:/bin", "LC_ALL=C"}
		_ = cmd.Run()

		if entries, _ := os.ReadDir(victim); len(entries) != 0 {
			t.Fatalf("shell script followed symlink ~/.local/state/corral/run into victim: %v", entries)
		}
		if _, err := os.Stat(filepath.Join(xdgFallback, agent.PaneLockFilename("tmux", "%5"))); err != nil {
			t.Fatalf("expected shell fallback lock in XDG_RUNTIME_DIR: %v", err)
		}

		// corrald also skips symlink stateRunDir (victim stays empty) and falls back to in-process lock.
		ps := agent.NewPaneSender(nil, nil, nil, nil)
		ps.SetLockDirsForTest(missingSysDir, symRun)
		if exitCode, _ := sendLockProbe(ps, "tmux", "%5"); exitCode != 3 && exitCode != 22 {
			t.Fatalf("corrald probe exit = %d, want 3 or 22", exitCode)
		}
		if entries, _ := os.ReadDir(victim); len(entries) != 0 {
			t.Fatalf("corrald followed symlink stateRunDir into victim: %v", entries)
		}
	})

	t.Run("wrong_owner_dir_rejected_by_both", func(t *testing.T) {
		home := t.TempDir()
		realRun := filepath.Join(home, ".local", "state", "corral", "run")
		if err := os.MkdirAll(realRun, 0o700); err != nil {
			t.Fatal(err)
		}

		// Go side: inject expected UID = uid+1 so realRun is owned by a different user -> skipped.
		ps := agent.NewPaneSender(nil, nil, nil, nil)
		ps.SetLockUIDForTest(uid + 1)
		ps.SetLockDirsForTest(filepath.Join(home, "missing-sys"), realRun)
		if exitCode, _ := sendLockProbe(ps, "tmux", "%6"); exitCode != 3 && exitCode != 22 {
			t.Fatalf("corrald wrong-owner probe exit = %d, want 3 or 22", exitCode)
		}
		if entries, _ := os.ReadDir(realRun); len(entries) != 0 {
			t.Fatalf("corrald used wrong-owner stateRunDir: %v", entries)
		}

		// Shell side: when running as non-root, /usr/bin is a real non-symlink
		// directory owned by root/nobody (!= current uid). Use an `id` shim printing
		// "bin" with convoSystemRunBase="/usr" so shell tests `[ -O "/usr/bin" ]`,
		// rejects it, and falls back to XDG_RUNTIME_DIR.
		if os.Geteuid() != 0 {
			xdgFallback := t.TempDir()
			emptyHome := t.TempDir()
			idShimDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(idShimDir, "id"), []byte("#!/bin/sh\necho bin\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			origBase := convoSystemRunBase
			convoSystemRunBase = "/usr"
			t.Cleanup(func() { convoSystemRunBase = origBase })

			cmd := exec.Command(sh, "-c", convoGated("", "tmux", "$0", "%8", "", 0, 0, sid, "keys", []string{}, 0))
			cmd.Env = []string{"HOME=" + emptyHome, "TMPDIR=" + t.TempDir(), "XDG_RUNTIME_DIR=" + xdgFallback, "PATH=" + idShimDir + ":/usr/bin:/bin", "LC_ALL=C"}
			_ = cmd.Run()

			if _, err := os.Stat(filepath.Join(xdgFallback, agent.PaneLockFilename("tmux", "%8"))); err != nil {
				t.Fatalf("expected shell to reject non-owned /usr/bin and fall back to XDG_RUNTIME_DIR: %v", err)
			}
		}
	})

	// Regression for 1(b): /run/user/<uid> appears AFTER an active send has
	// already locked ~/.local/state/corral/run. Both SSH->corrald and SSH->SSH
	// and corrald->SSH must remain strictly mutually exclusive.
	t.Run("runtime_dir_appears_mid_send_keeps_mutex_both_directions", func(t *testing.T) {
		home := t.TempDir()
		sysBase := t.TempDir()
		sysDir := filepath.Join(sysBase, uidStr) // NOT created yet!
		otherXDG := t.TempDir()

		origBase := convoSystemRunBase
		convoSystemRunBase = sysBase
		t.Cleanup(func() { convoSystemRunBase = origBase })

		layout, err := daemon.ResolveLayout(daemon.PathOptions{Home: home, UID: &uid, MachineID: "1122334455aa"})
		if err != nil {
			t.Fatal(err)
		}
		if err := layout.EnsureRunDir(); err != nil {
			t.Fatalf("EnsureRunDir: %v", err)
		}

		// Direction 1: SSH convoGated locks stateRun while sysDir is absent ->
		// sysDir appears -> corrald PaneSender AND a 2nd SSH convoGated MUST block!
		mode, pane := "tmux", "%31"
		readyFile := filepath.Join(home, "mid-ready")
		releaseFile := filepath.Join(home, "mid-release")
		_ = startShellHoldingLock(t, home, otherXDG, mode, pane, readyFile, releaseFile)

		// Now simulate user login creating /run/user/<uid> mid-send!
		if err := os.MkdirAll(sysDir, 0o700); err != nil {
			t.Fatal(err)
		}

		// corrald with short timeout MUST fail with exit 7 (cannot bypass via sysDir).
		psShort := agent.NewPaneSender(nil, nil, nil, nil)
		psShort.SetLockDirsForTest(sysDir, layout.RunDir)
		psShort.SetLockTimeoutForTest(250 * time.Millisecond)
		if exitCode, _ := sendLockProbe(psShort, mode, pane); exitCode != 7 {
			t.Fatalf("corrald bypassed stateRun lock after sysDir appeared: exit=%d, want 7", exitCode)
		}

		// 2nd SSH convoGated MUST wait for 1st SSH convoGated to release stateRun.
		go func() {
			time.Sleep(280 * time.Millisecond)
			_ = os.WriteFile(releaseFile, []byte("go"), 0o600)
		}()
		t0 := time.Now()
		sh2 := exec.Command(sh, "-c", convoGated("", mode, "$0", pane, "", 0, 0, sid, "keys", []string{}, 0))
		sh2.Env = []string{"HOME=" + home, "TMPDIR=" + t.TempDir(), "XDG_RUNTIME_DIR=" + otherXDG, "PATH=/usr/bin:/bin", "LC_ALL=C"}
		_ = sh2.Run() // exits 3 at front() AFTER acquiring locks
		if elapsed := time.Since(t0); elapsed < 220*time.Millisecond {
			t.Fatalf("2nd convoGated bypassed 1st convoGated after sysDir appeared (elapsed=%v)", elapsed)
		}

		// Direction 2: corrald holds stateRun while sysDir is absent -> sysDir
		// appears -> SSH convoGated MUST wait for corrald!
		if err := os.RemoveAll(sysDir); err != nil {
			t.Fatal(err)
		}
		py, pyErr := exec.LookPath("python3")
		if pyErr != nil {
			t.Skip("python3 not found")
		}
		holdDir := t.TempDir()
		holdSock := filepath.Join(holdDir, "h2.sock")
		if len(holdSock) > 90 {
			holdDir, err = os.MkdirTemp("/tmp", "c-hold2-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(holdDir) })
			holdSock = filepath.Join(holdDir, "h2.sock")
		}
		lockedCh := make(chan struct{}, 1)
		releaseCh := make(chan struct{})
		ln, err := net.Listen("unix", holdSock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				c, lerr := ln.Accept()
				if lerr != nil {
					return
				}
				go func(conn net.Conn) {
					defer conn.Close()
					buf := make([]byte, 4096)
					_, _ = conn.Read(buf)
					select {
					case lockedCh <- struct{}{}:
					default:
					}
					<-releaseCh
					_, _ = conn.Write([]byte(`{"id":"1","result":{"read":{"text":"ok"}}}` + "\n"))
				}(c)
			}
		}()

		hp := exec.Command(py, "-c", fmt.Sprintf(`import os, pty, time
pid, fd = pty.fork()
if pid == 0:
    os.environ["HERDR_PANE_ID"] = "w2:p9"
    os.environ["HERDR_SOCKET_PATH"] = %q
    os.execvp("sleep", ["sleep", "30"])
print(pid, flush=True)
time.sleep(30)`, holdSock))
		hpOut, err := hp.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := hp.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = hp.Process.Kill()
			_, _ = hp.Process.Wait()
		})
		var hpid int64
		if _, err := fmt.Fscan(hpOut, &hpid); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if p, perr := os.FindProcess(int(hpid)); perr == nil {
				_ = p.Kill()
			}
		})
		time.Sleep(60 * time.Millisecond)
		hStartStr := waitForProcStart(t, int(hpid))
		hStart, _ := strconv.ParseInt(hStartStr, 10, 64)
		if err := os.MkdirAll(filepath.Join(home, ".claude", "sessions"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", hpid)),
			[]byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":"%d","status":"idle"}`, hpid, sid, hStart)), 0o600)

		val := agent.NewPathValidator(home, uid, "/proc")
		val.UpdateHerdrSockets("test", []string{holdSock})
		loc, err := agent.NewLocator(agent.LocatorOptions{Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		herdrExec := agent.NewHerdrExecutorForTest(uid, "/proc", val)
		psReal := agent.NewPaneSender(loc, val, agent.NewTmuxExecutor(home), herdrExec)
		psReal.SetLockDirsForTest(sysDir, layout.RunDir)

		sendDone := make(chan int, 1)
		go func() {
			res := psReal.Send(context.Background(), proto.PaneSendParams{
				OpID:    proto.NewOpID(time.Now()),
				Mode:    "herdr",
				Pane:    "w2:p9",
				Socket:  holdSock,
				PID:     hpid,
				Start:   hStart,
				SID:     sid,
				LenSpec: "keys",
				Keys:    []string{},
				Gate:    "free",
			})
			sendDone <- res.Exit
		}()
		select {
		case <-lockedCh:
		case rc := <-sendDone:
			t.Fatalf("corrald PaneSender returned exit %d before herdr read", rc)
		case <-time.After(3 * time.Second):
			t.Fatal("corrald PaneSender did not reach herdr read")
		}

		// /run/user/<uid> appears while corrald holds stateRun lock!
		if err := os.MkdirAll(sysDir, 0o700); err != nil {
			close(releaseCh)
			t.Fatal(err)
		}

		go func() {
			time.Sleep(280 * time.Millisecond)
			close(releaseCh)
		}()
		t1 := time.Now()
		shCmd := exec.Command(sh, "-c", convoGated("", "herdr", "", "w2:p9", holdSock, 0, 0, sid, "keys", []string{}, 0))
		shCmd.Env = []string{"HOME=" + home, "XDG_RUNTIME_DIR=" + otherXDG, "PATH=/usr/bin:/bin", "LC_ALL=C"}
		_ = shCmd.Run()
		shElapsed := time.Since(t1)
		<-sendDone
		if shElapsed < 220*time.Millisecond {
			t.Fatalf("convoGated bypassed corrald stateRun lock after sysDir appeared (elapsed=%v)", shElapsed)
		}
	})

	// Regression for 1(a): while SSH convoGated holds a lock in stateRunDir,
	// uninstall's RemoveRunDirLocked MUST fail with ErrLocked and leave stateRunDir
	// intact so a 2nd SSH send still blocks behind the 1st send.
	t.Run("uninstall_busy_preserves_state_run_lock_for_concurrent_ssh_sends", func(t *testing.T) {
		home := t.TempDir()
		otherXDG := t.TempDir()
		missingBase := filepath.Join(t.TempDir(), "no-run-user")
		missingSysDir := filepath.Join(missingBase, uidStr)

		origBase := convoSystemRunBase
		convoSystemRunBase = missingBase
		t.Cleanup(func() { convoSystemRunBase = origBase })

		layout, err := daemon.ResolveLayout(daemon.PathOptions{Home: home, UID: &uid, MachineID: "5544332211ff"})
		if err != nil {
			t.Fatal(err)
		}
		if err := layout.EnsureRunDir(); err != nil {
			t.Fatalf("EnsureRunDir: %v", err)
		}

		mode, pane := "tmux", "%33"
		readyFile := filepath.Join(home, "uninst-ready")
		releaseFile := filepath.Join(home, "uninst-release")
		_ = startShellHoldingLock(t, home, otherXDG, mode, pane, readyFile, releaseFile)

		// Concurrent uninstall attempts to remove run/ -> MUST return ErrLocked and keep run/ intact.
		if err := daemon.RemoveRunDirLocked(layout.RunDir, missingSysDir, uid, 80*time.Millisecond); !errors.Is(err, daemon.ErrLocked) {
			t.Fatalf("RemoveRunDirLocked = %v, want ErrLocked while SSH convoGated holds lock", err)
		}
		if _, err := os.Stat(filepath.Join(layout.RunDir, agent.PaneLockFilename(mode, pane))); err != nil {
			t.Fatalf("lock file disappeared during busy RemoveRunDirLocked: %v", err)
		}

		// 2nd SSH send MUST still wait for 1st SSH send (cannot slip through unlocked).
		go func() {
			time.Sleep(280 * time.Millisecond)
			_ = os.WriteFile(releaseFile, []byte("go"), 0o600)
		}()
		t0 := time.Now()
		sh2 := exec.Command(sh, "-c", convoGated("", mode, "$0", pane, "", 0, 0, sid, "keys", []string{}, 0))
		sh2.Env = []string{"HOME=" + home, "TMPDIR=" + t.TempDir(), "XDG_RUNTIME_DIR=" + otherXDG, "PATH=/usr/bin:/bin", "LC_ALL=C"}
		_ = sh2.Run()
		if elapsed := time.Since(t0); elapsed < 220*time.Millisecond {
			t.Fatalf("2nd SSH send did not wait after busy uninstall attempt (elapsed=%v)", elapsed)
		}

		// Once both sends finished, RemoveRunDirLocked cleanly removes run/.
		if err := daemon.RemoveRunDirLocked(layout.RunDir, missingSysDir, uid, 500*time.Millisecond); err != nil {
			t.Fatalf("RemoveRunDirLocked after sends completed: %v", err)
		}
		if _, err := os.Lstat(layout.RunDir); !os.IsNotExist(err) {
			t.Fatalf("expected run/ removed, lstat err=%v", err)
		}
	})
}

// TestCorraldGatedAgyPhase1FeatureFallback verifies P0-4: when a connected
// corrald daemon does NOT advertise proto.FeatureAgyPhase1, afree:, abox:
// (both agy_clear_draft and Enter), and amode gates automatically fall back to
// the gateway SSH path without ever issuing pane.send to the older daemon.
func TestCorraldGatedAgyPhase1FeatureFallback(t *testing.T) {
	var oldFeatures []string
	for _, f := range proto.DefaultFeatures() {
		if f != proto.FeatureAgyPhase1 {
			oldFeatures = append(oldFeatures, f)
		}
	}
	var rpcSendCount atomic.Int32
	env := newFakeGatedEnvWithFeatures(t, oldFeatures, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPaneSend {
			rpcSendCount.Add(1)
		}
		resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 6})
		_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
	})

	cases := []struct {
		name    string
		gate    string
		lenSpec string
		keys    []string
		text    string
	}{
		{"afree_send", "afree:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "5", nil, "hello"},
		{"abox_clear", "abox:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "keys", []string{"agy_clear_draft"}, ""},
		{"abox_enter", "abox:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "keys", []string{"enter"}, ""},
		{"amode_shift_tab", "amode:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "keys", []string{"shift+tab"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			beforeSSH := env.sshCount.Load()
			beforeRPC := rpcSendCount.Load()
			out, err := env.srv.runGated(context.Background(), env.sess, gatedReq{
				Gate:    tc.gate,
				Mode:    "herdr",
				Pane:    "w1:p1",
				Socket:  "/run/herdr.sock",
				PID:     1234,
				Start:   5678,
				SID:     "11111111-1111-4111-8111-111111111111",
				LenSpec: tc.lenSpec,
				Keys:    tc.keys,
				Text:    tc.text,
				MaxOut:  4096,
			})
			if err != nil {
				t.Fatalf("runGated(%s) err=%v, want nil via SSH fallback", tc.name, err)
			}
			if strings.TrimSpace(string(out)) != "ssh-fallback-ok" {
				t.Fatalf("runGated(%s) out=%q, want ssh-fallback-ok", tc.name, string(out))
			}
			if env.sshCount.Load() != beforeSSH+1 {
				t.Fatalf("runGated(%s) did not execute SSH fallback (sshCount=%d -> %d)", tc.name, beforeSSH, env.sshCount.Load())
			}
			if rpcSendCount.Load() != beforeRPC {
				t.Fatalf("runGated(%s) sent %d pane.send RPCs to old corrald lacking FeatureAgyPhase1", tc.name, rpcSendCount.Load()-beforeRPC)
			}
		})
	}
}

// TestCorraldGatedAgyNewFeatureFlagsMixedVersionFallback verifies that when a
// connected corrald lacks any of the 5 new protocol capabilities
// (FeatureAgySurveyGateV1, FeatureAgyTrustGateV1, FeatureAgyModeDigestV1,
// FeatureAgyStopStrictV1, FeatureAgyPanelGuardV1), the gateway NEVER delegates
// those gates to the old daemon (0 pane.send RPCs) and transparently falls back
// to the upgraded SSH script, while a daemon advertising DefaultFeatures()
// handles all of them over corrald.
func TestCorraldGatedAgyNewFeatureFlagsMixedVersionFallback(t *testing.T) {
	dig64 := strings.Repeat("a", 64)
	dig16 := "0123456789abcdef"

	cases := []struct {
		name        string
		dropFeature string
		req         gatedReq
	}{
		{
			name:        "asurvey_requires_FeatureAgySurveyGateV1",
			dropFeature: proto.FeatureAgySurveyGateV1,
			req: gatedReq{
				Gate: "asurvey:" + dig16, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{"0"}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "asurvey_choice_1_requires_FeatureAgySurveyChoiceV2",
			dropFeature: proto.FeatureAgySurveyChoiceV2,
			req: gatedReq{
				Gate: "asurvey:" + dig16, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{"1"}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "asurvey_requires_FeatureAgySurveySteadyV1",
			dropFeature: proto.FeatureAgySurveySteadyV1,
			req: gatedReq{
				Gate: "asurvey:" + dig16, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{"0"}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "aescp16_requires_FeatureAgySurveySteadyV1",
			dropFeature: proto.FeatureAgySurveySteadyV1,
			req: gatedReq{
				Gate: "aescp:" + dig16, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{"esc"}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "afree_requires_FeatureAgySurveyGateV1",
			dropFeature: proto.FeatureAgySurveyGateV1,
			req: gatedReq{
				Gate: "afree:" + dig64, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				LenSpec: "5", Text: "hello", Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "afree_requires_FeatureAgyAutocompleteCursorV1",
			dropFeature: proto.FeatureAgyAutocompleteCursorV1,
			req: gatedReq{
				Gate: "afree:" + dig64, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				LenSpec: "5", Text: "hello", Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "abox_requires_FeatureAgyAutocompleteCursorV1",
			dropFeature: proto.FeatureAgyAutocompleteCursorV1,
			req: gatedReq{
				Gate: "abox:" + dig64, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				LenSpec: "keys", Keys: []string{"enter"}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "atrust_requires_FeatureAgyTrustGateV1",
			dropFeature: proto.FeatureAgyTrustGateV1,
			req: gatedReq{
				Gate: "atrust:" + dig16 + ":trust", Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "asendnow_requires_FeatureAgyAutocompleteCursorV1",
			dropFeature: proto.FeatureAgyAutocompleteCursorV1,
			req: gatedReq{
				Gate: "asendnow:" + dig64, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{"ctrl+enter"}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "amode_digest_requires_FeatureAgyModeDigestV1",
			dropFeature: proto.FeatureAgyModeDigestV1,
			req: gatedReq{
				Gate: "amode:" + dig64, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{"shift+tab"}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "amode_digest_requires_FeatureAgyAutocompleteCursorV1",
			dropFeature: proto.FeatureAgyAutocompleteCursorV1,
			req: gatedReq{
				Gate: "amode:" + dig64, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{"shift+tab"}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "amode_bare_requires_FeatureAgyAutocompleteCursorV1",
			dropFeature: proto.FeatureAgyAutocompleteCursorV1,
			req: gatedReq{
				Gate: "amode", Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{"shift+tab"}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "astop_requires_FeatureAgyStopStrictV1",
			dropFeature: proto.FeatureAgyStopStrictV1,
			req: gatedReq{
				Gate: "astop", Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{"esc"}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "aescp_requires_FeatureAgyPanelGuardV1",
			dropFeature: proto.FeatureAgyPanelGuardV1,
			req: gatedReq{
				Gate: "aescp:" + dig16, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{"esc"}, Agent: "agy", MaxOut: 4096,
			},
		},
		{
			name:        "look_agy_requires_FeatureAgyPanelGuardV1",
			dropFeature: proto.FeatureAgyPanelGuardV1,
			req: gatedReq{
				Gate: "look:" + dig64, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Keys: []string{"1"}, Agent: "agy", MaxOut: 4096,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var oldFeatures []string
			for _, f := range proto.DefaultFeatures() {
				if f != tc.dropFeature {
					oldFeatures = append(oldFeatures, f)
				}
			}
			var rpcSendCount atomic.Int32
			envOld := newFakeGatedEnvWithFeatures(t, oldFeatures, func(conn net.Conn, req proto.Request) {
				if req.Method == proto.MethodPaneSend {
					rpcSendCount.Add(1)
				}
				resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, Out: []byte("corrald-ok")})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			})
			out, err := envOld.srv.runGated(context.Background(), envOld.sess, tc.req)
			if err != nil || strings.TrimSpace(string(out)) != "ssh-fallback-ok" {
				t.Fatalf("old daemon without %s: got (%q, %v), want ssh-fallback-ok", tc.dropFeature, string(out), err)
			}
			if envOld.sshCount.Load() != 1 || rpcSendCount.Load() != 0 {
				t.Fatalf("old daemon without %s must NOT receive pane.send RPC: ssh=%d rpc=%d", tc.dropFeature, envOld.sshCount.Load(), rpcSendCount.Load())
			}

			// Upgraded daemon advertising DefaultFeatures() runs directly on corrald (1 RPC, 0 SSH).
			var newRPC atomic.Int32
			envNew := newFakeGatedEnvWithFeatures(t, proto.DefaultFeatures(), func(conn net.Conn, req proto.Request) {
				if req.Method == proto.MethodPaneSend {
					newRPC.Add(1)
				}
				resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, Out: []byte("corrald-ok")})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			})
			outNew, errNew := envNew.srv.runGated(context.Background(), envNew.sess, tc.req)
			if errNew != nil || strings.TrimSpace(string(outNew)) != "corrald-ok" {
				t.Fatalf("new daemon with DefaultFeatures: got (%q, %v), want corrald-ok", string(outNew), errNew)
			}
			if envNew.sshCount.Load() != 0 || newRPC.Load() != 1 {
				t.Fatalf("new daemon should run over corrald: ssh=%d rpc=%d", envNew.sshCount.Load(), newRPC.Load())
			}
		})
	}

	// Verify mixed-version FeatureAgySurveyChoiceV2 fallback behavior:
	// a daemon with FeatureAgySurveyGateV1 but WITHOUT FeatureAgySurveyChoiceV2
	// still handles Keys=["0"] over corrald while Keys=["1"|"2"|"3"] fall back to SSH.
	t.Run("asurvey_v1_daemon_uses_corrald_for_0_and_ssh_fallback_for_ratings", func(t *testing.T) {
		var v1Features []string
		for _, f := range proto.DefaultFeatures() {
			if f != proto.FeatureAgySurveyChoiceV2 {
				v1Features = append(v1Features, f)
			}
		}
		var rpcSendCount atomic.Int32
		envV1 := newFakeGatedEnvWithFeatures(t, v1Features, func(conn net.Conn, req proto.Request) {
			if req.Method == proto.MethodPaneSend {
				rpcSendCount.Add(1)
			}
			resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, Out: []byte("corrald-ok")})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		})

		baseReq := gatedReq{
			Gate: "asurvey:" + dig16, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
			PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
			Agent: "agy", MaxOut: 4096,
		}

		// Choice "0" still uses corrald (1 RPC, 0 SSH).
		req0 := baseReq
		req0.Keys = []string{"0"}
		out0, err0 := envV1.srv.runGated(context.Background(), envV1.sess, req0)
		if err0 != nil || strings.TrimSpace(string(out0)) != "corrald-ok" {
			t.Fatalf("v1 daemon choice 0: got (%q, %v), want corrald-ok", string(out0), err0)
		}
		if envV1.sshCount.Load() != 0 || rpcSendCount.Load() != 1 {
			t.Fatalf("v1 daemon choice 0 should use corrald: ssh=%d rpc=%d", envV1.sshCount.Load(), rpcSendCount.Load())
		}

		// Rating choices "1", "2", "3" cleanly fall back to SSH (0 new RPCs).
		for i, choice := range []string{"1", "2", "3"} {
			reqR := baseReq
			reqR.Keys = []string{choice}
			outR, errR := envV1.srv.runGated(context.Background(), envV1.sess, reqR)
			if errR != nil || strings.TrimSpace(string(outR)) != "ssh-fallback-ok" {
				t.Fatalf("v1 daemon choice %q: got (%q, %v), want ssh-fallback-ok", choice, string(outR), errR)
			}
			if envV1.sshCount.Load() != int32(i+1) || rpcSendCount.Load() != 1 {
				t.Fatalf("v1 daemon choice %q should fall back to SSH without calling corrald: ssh=%d rpc=%d", choice, envV1.sshCount.Load(), rpcSendCount.Load())
			}
		}
	})
}

// TestCorraldGatedAgyPhase2FeatureFallback verifies P0-3: when a connected
// corrald daemon advertises all DefaultFeatures EXCEPT proto.FeatureAgyPhase2,
// runGated(..., Gate: "areplyv2:...") does not issue pane.send RPCs to the old
// daemon and transparently falls back to SSH.
func TestCorraldGatedAgyPhase2FeatureFallback(t *testing.T) {
	var oldFeatures []string
	for _, f := range proto.DefaultFeatures() {
		if f != proto.FeatureAgyPhase2 {
			oldFeatures = append(oldFeatures, f)
		}
	}
	var rpcSendCount atomic.Int32
	env := newFakeGatedEnvWithFeatures(t, oldFeatures, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPaneSend {
			rpcSendCount.Add(1)
		}
		resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 6})
		_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
	})

	scr := strings.Join([]string{
		"────────────────────────────────────────────",
		"  echo hi",
		"Run this command?",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"Enter confirm · Esc cancel",
	}, "\n") + "\n"
	_, dig, _ := screenOf([]byte(scr))
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			if strings.Contains(cmd, "corral-send-") {
				env.sshCount.Add(1)
				_, _ = io.Copy(io.Discard, ch)
				_, _ = ch.Write([]byte("ssh-fallback-ok\n"))
			} else {
				_, _ = ch.Write([]byte("CORRAL_PCOLS=80\n" + scr))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	beforeSSH := env.sshCount.Load()
	beforeRPC := rpcSendCount.Load()
	out, err := env.srv.runGated(context.Background(), env.sess, gatedReq{
		Gate:          "areplyv2:" + dig,
		Mode:          "herdr",
		Pane:          "w1:p1",
		Socket:        "/run/herdr.sock",
		PID:           1234,
		Start:         5678,
		SID:           "11111111-1111-4111-8111-111111111111",
		LenSpec:       "keys",
		Keys:          []string{"1"},
		Agent:         "agy",
		MenuWant:      "1. Yes, run command",
		InitialScreen: scr,
		MaxOut:        4096,
	})
	if err != nil {
		t.Fatalf("runGated(areplyv2) err=%v, want nil via SSH fallback", err)
	}
	if strings.TrimSpace(string(out)) != "ssh-fallback-ok" {
		t.Fatalf("runGated(areplyv2) out=%q, want ssh-fallback-ok", string(out))
	}
	if env.sshCount.Load() != beforeSSH+1 {
		t.Fatalf("runGated(areplyv2) did not execute SSH fallback (sshCount=%d -> %d)", beforeSSH, env.sshCount.Load())
	}
	if rpcSendCount.Load() != beforeRPC {
		t.Fatalf("runGated(areplyv2) sent %d pane.send RPCs to old corrald lacking FeatureAgyPhase2", rpcSendCount.Load()-beforeRPC)
	}
}

// TestCorraldGatedAgyClassfixV3FeatureFallback verifies 4.3:
//   - When corrald advertises Phase1/Phase2/SurveyRecover EXCEPT FeatureAgyClassfixV3,
//     all upgraded agy gates (afree:, abox:, amode, astop, aescp, aescp:<dig>) route
//     directly to the updated SSH AWK gate before any write starts (0 pane.send RPCs).
//   - When corrald advertises FeatureAgyClassfixV3, those gates use native corrald RPC.
func TestCorraldGatedAgyClassfixV3FeatureFallback(t *testing.T) {
	var oldFeatures []string
	for _, f := range proto.DefaultFeatures() {
		if f != proto.FeatureAgyClassfixV3 {
			oldFeatures = append(oldFeatures, f)
		}
	}
	var oldRPCCount atomic.Int32
	envOld := newFakeGatedEnvWithFeatures(t, oldFeatures, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPaneSend {
			oldRPCCount.Add(1)
		}
		resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 6})
		_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
	})

	var newRPCCount atomic.Int32
	envNew := newFakeGatedEnvWithFeatures(t, proto.DefaultFeatures(), func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPaneSend {
			newRPCCount.Add(1)
		}
		resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, Out: []byte("corrald-v3-ok\n")})
		_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
	})

	dig := strings.Repeat("b", 64)
	cases := []struct {
		name string
		req  gatedReq
	}{
		{
			name: "afree",
			req: gatedReq{
				Gate: "afree:" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				Text: "hello", MaxOut: 4096,
			},
		},
		{
			name: "abox",
			req: gatedReq{
				Gate: "abox:" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				LenSpec: "keys", Keys: []string{"enter"}, MaxOut: 4096,
			},
		},
		{
			name: "amode",
			req: gatedReq{
				Gate: "amode:" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				LenSpec: "keys", Keys: []string{"shift+tab"}, MaxOut: 4096,
			},
		},
		{
			name: "astop",
			req: gatedReq{
				Gate: "astop", Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				LenSpec: "keys", Keys: []string{"esc"}, MaxOut: 4096,
			},
		},
		{
			name: "aescp",
			req: gatedReq{
				Gate: "aescp", Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				LenSpec: "keys", Keys: []string{"esc"}, MaxOut: 4096,
			},
		},
		{
			name: "aescp_digest",
			req: gatedReq{
				Gate: "aescp:" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				LenSpec: "keys", Keys: []string{"esc"}, MaxOut: 4096,
			},
		},
		{
			name: "asendnow",
			req: gatedReq{
				Gate: "asendnow:" + dig + ":" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock",
				PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111",
				LenSpec: "keys", Keys: []string{"alt+m"}, MaxOut: 4096,
			},
		},
	}

	for _, tc := range cases {
		t.Run("old_fallback_"+tc.name, func(t *testing.T) {
			beforeSSH := envOld.sshCount.Load()
			beforeRPC := oldRPCCount.Load()
			out, err := envOld.srv.runGated(context.Background(), envOld.sess, tc.req)
			if err != nil || strings.TrimSpace(string(out)) != "ssh-fallback-ok" {
				t.Fatalf("old corrald %s: got (%q, %v), want ssh-fallback-ok", tc.name, string(out), err)
			}
			if envOld.sshCount.Load() != beforeSSH+1 || oldRPCCount.Load() != beforeRPC {
				t.Fatalf("old corrald %s: ssh=%d->%d rpc=%d->%d, want +1 SSH and 0 RPC",
					tc.name, beforeSSH, envOld.sshCount.Load(), beforeRPC, oldRPCCount.Load())
			}
		})
		t.Run("new_native_"+tc.name, func(t *testing.T) {
			beforeSSH := envNew.sshCount.Load()
			beforeRPC := newRPCCount.Load()
			out, err := envNew.srv.runGated(context.Background(), envNew.sess, tc.req)
			if err != nil || strings.TrimSpace(string(out)) != "corrald-v3-ok" {
				t.Fatalf("new corrald %s: got (%q, %v), want corrald-v3-ok", tc.name, string(out), err)
			}
			if envNew.sshCount.Load() != beforeSSH || newRPCCount.Load() != beforeRPC+1 {
				t.Fatalf("new corrald %s: ssh=%d->%d rpc=%d->%d, want 0 SSH and +1 RPC",
					tc.name, beforeSSH, envNew.sshCount.Load(), beforeRPC, newRPCCount.Load())
			}
		})
	}
}

// TestCorraldGatedHandoffInProgressDowngradeReverifiesAgyV3 verifies P1-3:
// when the initial V3 corrald rejects PaneSend cleanly with ErrHandoffInProgress
// (before writing anything) and the replacement corrald does NOT advertise
// FeatureAgyClassfixV3, runGated MUST re-check capabilities before calling
// nextCl.PaneSend and fall back cleanly to SSH with 0 RPCs on the old daemon.
func TestCorraldGatedHandoffInProgressDowngradeReverifiesAgyV3(t *testing.T) {
	origBase := gatedHandoffRetryBase
	gatedHandoffRetryBase = 10 * time.Millisecond
	t.Cleanup(func() { gatedHandoffRetryBase = origBase })

	var oldFeatures []string
	for _, f := range proto.DefaultFeatures() {
		if f != proto.FeatureAgyClassfixV3 {
			oldFeatures = append(oldFeatures, f)
		}
	}

	dig := strings.Repeat("c", 64)
	gates := []struct {
		name string
		req  gatedReq
	}{
		{"afree", gatedReq{Gate: "afree:" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock", PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111", Text: "hello", MaxOut: 4096}},
		{"abox", gatedReq{Gate: "abox:" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock", PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111", LenSpec: "keys", Keys: []string{"enter"}, MaxOut: 4096}},
		{"amode", gatedReq{Gate: "amode:" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock", PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111", LenSpec: "keys", Keys: []string{"shift+tab"}, MaxOut: 4096}},
		{"astop", gatedReq{Gate: "astop", Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock", PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111", LenSpec: "keys", Keys: []string{"esc"}, MaxOut: 4096}},
		{"aescp", gatedReq{Gate: "aescp:" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock", PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111", LenSpec: "keys", Keys: []string{"esc"}, MaxOut: 4096}},
		{"asendnow", gatedReq{Gate: "asendnow:" + dig + ":" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock", PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111", LenSpec: "keys", Keys: []string{"alt+m"}, MaxOut: 4096}},
	}

	for _, tc := range gates {
		t.Run(tc.name, func(t *testing.T) {
			var firstRPCCount atomic.Int32
			var oldRPCCount atomic.Int32
			var useOld atomic.Bool

			env := newFakeGatedEnvWithDynamicFeatures(t, func() []string {
				if useOld.Load() {
					return oldFeatures
				}
				return proto.DefaultFeatures()
			}, func(conn net.Conn, req proto.Request) {
				if req.Method == proto.MethodPaneSend {
					if useOld.Load() {
						oldRPCCount.Add(1)
						resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 6})
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
						return
					}
					firstRPCCount.Add(1)
					useOld.Store(true)
					_ = proto.WriteJSON(conn, proto.Response{
						ID: req.ID,
						Error: &proto.RPCError{
							Code:      proto.ErrHandoffInProgress,
							Message:   "draining",
							Retryable: true,
						},
					})
					// Close the draining connection so Manager reconnects and
					// receives the downgraded oldFeatures Hello on nextCl.
					_ = conn.Close()
				}
			})

			beforeSSH := env.sshCount.Load()
			out, err := env.srv.runGated(context.Background(), env.sess, tc.req)
			if err != nil || strings.TrimSpace(string(out)) != "ssh-fallback-ok" {
				t.Fatalf("handoff downgrade %s: got (%q, %v), want ssh-fallback-ok", tc.name, string(out), err)
			}
			if firstRPCCount.Load() != 1 || oldRPCCount.Load() != 0 || env.sshCount.Load() != beforeSSH+1 {
				t.Fatalf("handoff downgrade %s: firstRPC=%d oldRPC=%d ssh=%d->%d, want firstRPC=1 oldRPC=0 ssh=+1",
					tc.name, firstRPCCount.Load(), oldRPCCount.Load(), beforeSSH, env.sshCount.Load())
			}
		})
	}
}

// TestCorraldGatedAgyClassfixV4FeatureFallback verifies that:
//   - When corrald advertises FeatureAgyClassfixV3 but lacks FeatureAgyClassfixV4,
//     afree: and abox: gates fall back cleanly to SSH before any RPC write starts
//     while non-V4 gates (amode, astop, aescp, asendnow) still route to corrald.
//   - When corrald advertises FeatureAgyClassfixV4, afree: and abox: use native RPC.
//   - On ErrHandoffInProgress downgrade from V4 to V3-only, afree:/abox: re-verify
//     and fall back to SSH with 0 RPCs on the V3-only daemon.
func TestCorraldGatedAgyClassfixV4FeatureFallback(t *testing.T) {
	origBase := gatedHandoffRetryBase
	gatedHandoffRetryBase = 10 * time.Millisecond
	t.Cleanup(func() { gatedHandoffRetryBase = origBase })

	var v3OnlyFeatures []string
	for _, f := range proto.DefaultFeatures() {
		if f != proto.FeatureAgyClassfixV4 {
			v3OnlyFeatures = append(v3OnlyFeatures, f)
		}
	}

	var v3RPCCount atomic.Int32
	envV3 := newFakeGatedEnvWithFeatures(t, v3OnlyFeatures, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPaneSend {
			v3RPCCount.Add(1)
		}
		resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, Out: []byte("corrald-v3-ok\n")})
		_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
	})

	var v4RPCCount atomic.Int32
	envV4 := newFakeGatedEnvWithFeatures(t, proto.DefaultFeatures(), func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPaneSend {
			v4RPCCount.Add(1)
		}
		resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, Out: []byte("corrald-v4-ok\n")})
		_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
	})

	dig := strings.Repeat("d", 64)
	v4Gates := []struct {
		name string
		req  gatedReq
	}{
		{"afree", gatedReq{Gate: "afree:" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock", PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111", Text: "hello", MaxOut: 4096}},
		{"abox", gatedReq{Gate: "abox:" + dig, Mode: "herdr", Pane: "w1:p1", Socket: "/run/herdr.sock", PID: 1234, Start: 5678, SID: "11111111-1111-4111-8111-111111111111", LenSpec: "keys", Keys: []string{"enter"}, MaxOut: 4096}},
	}
	for _, tc := range v4Gates {
		t.Run("v3_fallback_"+tc.name, func(t *testing.T) {
			beforeSSH := envV3.sshCount.Load()
			beforeRPC := v3RPCCount.Load()
			out, err := envV3.srv.runGated(context.Background(), envV3.sess, tc.req)
			if err != nil || strings.TrimSpace(string(out)) != "ssh-fallback-ok" {
				t.Fatalf("v3 corrald %s: got (%q, %v), want ssh-fallback-ok", tc.name, string(out), err)
			}
			if envV3.sshCount.Load() != beforeSSH+1 || v3RPCCount.Load() != beforeRPC {
				t.Fatalf("v3 corrald %s: ssh=%d->%d rpc=%d->%d, want +1 SSH and 0 RPC", tc.name, beforeSSH, envV3.sshCount.Load(), beforeRPC, v3RPCCount.Load())
			}
		})
		t.Run("v4_native_"+tc.name, func(t *testing.T) {
			beforeSSH := envV4.sshCount.Load()
			beforeRPC := v4RPCCount.Load()
			out, err := envV4.srv.runGated(context.Background(), envV4.sess, tc.req)
			if err != nil || strings.TrimSpace(string(out)) != "corrald-v4-ok" {
				t.Fatalf("v4 corrald %s: got (%q, %v), want corrald-v4-ok", tc.name, string(out), err)
			}
			if envV4.sshCount.Load() != beforeSSH || v4RPCCount.Load() != beforeRPC+1 {
				t.Fatalf("v4 corrald %s: ssh=%d->%d rpc=%d->%d, want 0 SSH and +1 RPC", tc.name, beforeSSH, envV4.sshCount.Load(), beforeRPC, v4RPCCount.Load())
			}
		})
		t.Run("handoff_downgrade_"+tc.name, func(t *testing.T) {
			var firstRPCCount atomic.Int32
			var oldRPCCount atomic.Int32
			var useOld atomic.Bool
			env := newFakeGatedEnvWithDynamicFeatures(t, func() []string {
				if useOld.Load() {
					return v3OnlyFeatures
				}
				return proto.DefaultFeatures()
			}, func(conn net.Conn, req proto.Request) {
				if req.Method == proto.MethodPaneSend {
					if useOld.Load() {
						oldRPCCount.Add(1)
						resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 6})
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
						return
					}
					firstRPCCount.Add(1)
					useOld.Store(true)
					_ = proto.WriteJSON(conn, proto.Response{
						ID: req.ID,
						Error: &proto.RPCError{
							Code:      proto.ErrHandoffInProgress,
							Message:   "draining",
							Retryable: true,
						},
					})
					_ = conn.Close()
				}
			})
			beforeSSH := env.sshCount.Load()
			out, err := env.srv.runGated(context.Background(), env.sess, tc.req)
			if err != nil || strings.TrimSpace(string(out)) != "ssh-fallback-ok" {
				t.Fatalf("v4->v3 handoff downgrade %s: got (%q, %v), want ssh-fallback-ok", tc.name, string(out), err)
			}
			if firstRPCCount.Load() != 1 || oldRPCCount.Load() != 0 || env.sshCount.Load() != beforeSSH+1 {
				t.Fatalf("v4->v3 handoff downgrade %s: firstRPC=%d oldRPC=%d ssh=%d->%d", tc.name, firstRPCCount.Load(), oldRPCCount.Load(), beforeSSH, env.sshCount.Load())
			}
		})
	}
}

// TestAgyScreenDigest16ThreeWayParity verifies exact 3-way digest equality across:
//  1. gateway Go (web.agyScreenDigest16),
//  2. SSH host shell pipe (agyScreenDigest16Pipe), and
//  3. corrald daemon Go (agent.AgyScreenDigest16ForTest)
//
// across live-ticking ActiveItemsModel rows, bracketed wall-clock timer rows,
// and leading spinners + parenthesized durations.
func TestAgyScreenDigest16ThreeWayParity(t *testing.T) {
	baseSurvey := "\nHow's the CLI experience so far? Help us improve:\n[1] Good  [2] Fine  [3] Bad  [0] Skip\n\nesc to cancel   auto · Gemini Carbon · high\n"
	runShell := func(raw string) string {
		t.Helper()
		cmd := exec.Command("sh", "-c", agyScreenDigest16Pipe)
		cmd.Stdin = strings.NewReader(raw)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("agyScreenDigest16Pipe failed: %v\n%s", err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	checkAllThree := func(name, raw string) string {
		t.Helper()
		webDig := agyScreenDigest16([]byte(raw))
		shDig := runShell(raw)
		agentDig := agent.AgyScreenDigest16ForTest([]byte(raw))
		if webDig != shDig || webDig != agentDig {
			t.Fatalf("%s 3-way digest mismatch: web=%q shell=%q corrald=%q", name, webDig, shDig, agentDig)
		}
		return webDig
	}

	pairs := []struct {
		name string
		a    string
		b    string
	}{
		{
			name: "active_subagent_elapsed_dot_duration",
			a:    "\x1b[32m  ● Agent(self: Worker)  Matrix review... · 5m12s\x1b[0m\r\n" + baseSurvey,
			b:    "  ● Agent(self: Worker)  Matrix review... · 5m13s   \n" + baseSurvey + "\n\n",
		},
		{
			name: "active_subagent_hms_vs_s",
			a:    "  ● Agent(self: Worker)  Matrix review... · 1h 2m 3s\n" + baseSurvey,
			b:    "  ● Agent(self: Worker)  Matrix review... · 12s\n" + baseSurvey,
		},
		{
			name: "bracketed_wall_clock_timer",
			a:    "  ● [20:38:04] 4m timer running\n" + baseSurvey,
			b:    "  ● [20:38:05] 3m59s timer running\n" + baseSurvey,
		},
		{
			name: "leading_spinner_and_paren_duration",
			a:    "  ⠋ Working (12s)\n" + baseSurvey,
			b:    "  ⠙ Working (13s)\n" + baseSurvey,
		},
		{
			name: "circle_spinner_and_spaced_paren_duration",
			a:    "  ◐ Running (1m 23s)\n" + baseSurvey,
			b:    "  ◌ Running (2m 4s)\n" + baseSurvey,
		},
		{
			name: "indented_asterisk_spinner_and_elapsed_dot_duration",
			a:    "  ✽ Agent(self: Worker) · 12s\n" + baseSurvey,
			b:    "  ✻ Agent(self: Worker) · 15s\n" + baseSurvey,
		},
		{
			name: "indented_asterisk_spinner_all_glyphs_1",
			a:    "  ✢ Agent(self: Worker) · 1s\n" + baseSurvey,
			b:    "  ✳ Agent(self: Worker) · 2s\n" + baseSurvey,
		},
		{
			name: "indented_asterisk_spinner_all_glyphs_2",
			a:    "  ✶ Agent(self: Worker) · 3s\n" + baseSurvey,
			b:    "  ✼ Agent(self: Worker) · 4s\n" + baseSurvey,
		},
	}
	for _, p := range pairs {
		da := checkAllThree(p.name+"/a", p.a)
		db := checkAllThree(p.name+"/b", p.b)
		if da != db {
			t.Fatalf("%s: digest changed across tick: a=%q b=%q", p.name, da, db)
		}
	}

	// Non-ticking content differences MUST still produce distinct digests across all 3.
	dOrig := checkAllThree("distinct/orig", "  ⠋ Working (12s)\n"+baseSurvey)
	dDiff := checkAllThree("distinct/diff", "  ⠋ Compiling (12s)\n"+baseSurvey)
	if dOrig == dDiff {
		t.Fatalf("distinct non-timer text unexpectedly produced identical digest %q", dOrig)
	}
}
