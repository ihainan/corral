//go:build linux

package agent

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestValidateTmuxArgsStrictAllowlist(t *testing.T) {
	good := [][]string{
		{"-u", "display-message", "-p", "-t", "=main:", tmuxFormatSessionPane},
		{"-u", "display-message", "-p", "-t", "%12", tmuxFormatPaneTTY},
		{"-u", "display-message", "-p", "-t", "%12", tmuxFormatPaneTitle},
		{"-u", "display-message", "-p", "-t", "%12", tmuxFormatSessionName},
		{"-L", "sock_1", "-u", "capture-pane", "-p", "-t", "%0"},
		{"-L", "sock_1", "-u", "capture-pane", "-p", "-e", "-t", "%0"},
		{"send-keys", "-t", "%0", "Enter"},
		{"send-keys", "-t", "%0", "BTab"},
		{"send-keys", "-t", "%0", "M-m"},
		{"send-keys", "-t", "%0", "M-Enter"},
		{"send-keys", "-t", "%0", "1"},
		{"send-keys", "-t", "%0", "y"},
		{"load-buffer", "-b", "corral-send-123-1", "-"},
		{"paste-buffer", "-p", "-r", "-d", "-b", "corral-send-123-1", "-t", "%0"},
		{"delete-buffer", "-b", "corral-send-123-1"},
	}
	for _, args := range good {
		if err := validateTmuxArgs(args); err != nil {
			t.Errorf("validateTmuxArgs(%v) rejected valid command: %v", args, err)
		}
	}

	bad := [][]string{
		{},
		{"-u", "display-message", "-p", "-t", "%0", "#(id)"},
		{"-u", "capture-pane", "-p", "-S", "-100", "-t", "%0"},
		{"send-keys", "-t", "%0", "-l", "rm -rf /"},
		{"send-keys", "-t", "%0", "rm -rf /"},
		{"send-keys", "-t", "%0", "M-x"},
		{"send-keys", "-t", "badpane", "Enter"},
		{"load-buffer", "-b", "corral-send-123-1", "/etc/passwd"},
		{"load-buffer", "-b", "../evil", "-"},
		{"paste-buffer", "-p", "-r", "-d", "-b", "evil", "-t", "%0"},
		{"run-shell", "id"},
		{"-L", "../bad", "send-keys", "-t", "%0", "Enter"},
	}
	for _, args := range bad {
		if err := validateTmuxArgs(args); err == nil {
			t.Errorf("validateTmuxArgs(%v) accepted forbidden command", args)
		}
	}
}

func startFakeHerdrSocketServer(t *testing.T, onReq func(method string, params map[string]any) (any, *struct{ Code, Message string })) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "corral-hd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", sock)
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
				sc := bufio.NewScanner(conn)
				if !sc.Scan() {
					return
				}
				var req struct {
					ID     string         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal(sc.Bytes(), &req) != nil {
					return
				}
				res, apiErr := onReq(req.Method, req.Params)
				resp := map[string]any{"id": req.ID}
				if apiErr != nil {
					resp["error"] = map[string]any{"code": apiErr.Code, "message": apiErr.Message}
				} else {
					if res == nil {
						res = map[string]any{}
					}
					resp["result"] = res
				}
				b, _ := json.Marshal(resp)
				_, _ = conn.Write(append(b, '\n'))
			}(c)
		}
	}()
	return sock
}

func TestHerdrExecutorSocketSecurity(t *testing.T) {
	uid := uint32(os.Geteuid())
	rd := newCapReader("/proc")
	val := NewPathValidator(t.TempDir(), uid, "/proc")

	sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
		if method == "pane.read" {
			return map[string]any{"read": map[string]any{"text": "screen-ok\n"}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	exec := NewHerdrExecutor(uid, rd, val)
	ctx := context.Background()

	// 1. Unlocated socket path MUST be rejected even though it is a real owned Unix socket.
	if _, err := exec.ReadPane(ctx, sock, "w1:p1", "visible", 0, false); err == nil {
		t.Fatal("expected unlocated herdr socket to be rejected")
	}

	// 2. Once recorded in located sockets, ReadPane succeeds.
	val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
	txt, err := exec.ReadPane(ctx, sock, "w1:p1", "visible", 0, false)
	if err != nil || txt != "screen-ok\n" {
		t.Fatalf("located socket ReadPane = (%q, %v), want (screen-ok\\n, nil)", txt, err)
	}

	// 3. Symlink pointing to a real socket MUST be rejected even if registered.
	symPath := filepath.Join(filepath.Dir(sock), "sym.sock")
	if err := os.Symlink(sock, symPath); err != nil {
		t.Fatal(err)
	}
	val.UpdateHerdrSockets("tree:1", []string{symPath})
	if _, err := exec.ReadPane(ctx, symPath, "w1:p1", "visible", 0, false); err == nil {
		t.Fatal("expected symlink herdr socket to be rejected")
	}

	// 4. Regular file MUST be rejected even if registered.
	regPath := filepath.Join(filepath.Dir(sock), "not-a-sock")
	if err := os.WriteFile(regPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	val.UpdateHerdrSockets("tree:2", []string{regPath})
	if _, err := exec.ReadPane(ctx, regPath, "w1:p1", "visible", 0, false); err == nil {
		t.Fatal("expected regular file herdr socket to be rejected")
	}

	// 5. UID mismatch MUST be rejected.
	wrongUIDExec := NewHerdrExecutor(uid+1, rd, val)
	if _, err := wrongUIDExec.ReadPane(ctx, sock, "w1:p1", "visible", 0, false); err == nil {
		t.Fatal("expected uid mismatch to be rejected")
	}
}

func startPaneSendTestDaemon(t *testing.T, extraCfg func(*daemon.ServerConfig)) (*daemon.Server, *Service, string, func()) {
	t.Helper()
	home := t.TempDir()
	// Short socket path inside /tmp to avoid 99-byte unix socket limit.
	sockDir, err := os.MkdirTemp("", "corrald-ps-")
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

	cfg := daemon.ServerConfig{
		Layout:      layout,
		Build:       proto.BuildInfo{Version: "test", Release: 100},
		Gateway:     "gw.test",
		IdleTimeout: 5 * time.Minute,
	}
	if extraCfg != nil {
		extraCfg(&cfg)
	}
	srv, err := daemon.NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := Register(srv, ServiceOptions{
		LocatorOpts: LocatorOptions{Home: home},
	})
	if err != nil {
		t.Fatal(err)
	}

	ready := make(chan struct{})
	cfgReady := srv
	_ = cfgReady
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ctx)
	}()

	// Wait until socket accepts connections.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c, derr := net.Dial("unix", layout.SocketPath); derr == nil {
			_ = c.Close()
			close(ready)
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	select {
	case <-ready:
	default:
		cancel()
		t.Fatalf("daemon did not become ready")
	}

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			select {
			case <-errCh:
			case <-time.After(5 * time.Second):
				t.Errorf("daemon did not exit cleanly")
			}
		})
	}
	return srv, svc, layout.SocketPath, stop
}

func dialLocalDaemon(t *testing.T, sockPath string) *gw.Client {
	t.Helper()
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("dial daemon %s: %v", sockPath, err)
	}
	cl := gw.NewClient(conn, nil)
	t.Cleanup(func() { _ = cl.Close() })
	return cl
}

func TestPaneSendOpIDDedupConcurrencyAndEpochRules(t *testing.T) {
	srv, svc, sockPath, stop := startPaneSendTestDaemon(t, nil)
	defer stop()

	// Replace pane.send handler wrapper with a controllable slow mock that still
	// exercises Server's real MethodOptions{Mutating: true, Idempotent: true}
	// and OpTable!
	var execCount atomic.Int32
	started := make(chan struct{}, 4)
	release := make(chan struct{})

	srv.Register(proto.MethodPaneSend, daemon.MethodOptions{Mutating: true, Idempotent: true}, func(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
		var p proto.PaneSendParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
		}
		n := execCount.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return proto.PaneSendResult{Exit: 0, Out: []byte("run-" + p.Pane + "-" + string('0'+byte(n)))}, nil
	})
	_ = svc

	cl := dialLocalDaemon(t, sockPath)
	hello1, err := cl.Hello(context.Background(), proto.HelloParams{
		Gateway: "gw.test", GatewayVersion: "1", ProtoMin: 1, ProtoMax: 1,
		Client: proto.ClientIdentity{CorralUser: "alice", HostID: "1"},
	})
	if err != nil {
		t.Fatalf("hello: %v", err)
	}

	opID := proto.NewOpID(time.Now())
	req := proto.PaneSendParams{
		OpID: opID, Mode: "herdr", Pane: "w1:p1", LenSpec: "2", Text: []byte("hi"),
	}

	// 1. Start first request; while it's in flight, send duplicate -> in_progress.
	var wg sync.WaitGroup
	var firstRes *proto.PaneSendResult
	var firstErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		firstRes, firstErr = cl.PaneSend(context.Background(), req)
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first pane.send did not start")
	}

	_, dupErr := cl.PaneSend(context.Background(), req)
	var rpcErr *proto.RPCError
	if !errors.As(dupErr, &rpcErr) || rpcErr.Code != proto.ErrInProgress || !rpcErr.Retryable {
		t.Fatalf("concurrent duplicate op_id error = %v, want retryable in_progress", dupErr)
	}

	// Let first complete.
	close(release)
	wg.Wait()
	if firstErr != nil || firstRes == nil || firstRes.Exit != 0 || string(firstRes.Out) != "run-w1:p1-1" {
		t.Fatalf("first result = (%+v, %v)", firstRes, firstErr)
	}

	// 2. Repeat same op_id in same epoch -> cached first result, handler NOT re-executed.
	secondRes, secondErr := cl.PaneSend(context.Background(), req)
	if secondErr != nil || secondRes == nil || string(secondRes.Out) != "run-w1:p1-1" {
		t.Fatalf("cached duplicate result = (%+v, %v)", secondRes, secondErr)
	}
	if execCount.Load() != 1 {
		t.Fatalf("handler executed %d times for same op_id, want 1", execCount.Load())
	}

	// 3. Expired op_id (> OpDedupWindow old) -> op_expired (mapped to ErrUnknownResult by CallMutating).
	oldOpID := proto.NewOpID(time.Now().Add(-proto.OpDedupWindow - time.Minute))
	oldReq := req
	oldReq.OpID = oldOpID
	_, expErr := cl.PaneSend(context.Background(), oldReq)
	if !errors.Is(expErr, gw.ErrUnknownResult) {
		t.Fatalf("expired op_id error = %v, want ErrUnknownResult", expErr)
	}
	if execCount.Load() != 1 {
		t.Fatalf("expired op_id executed handler (count=%d)", execCount.Load())
	}

	// 4. Snapshot/Restore across handoff (new epoch):
	//    - completed op_id stays cached (not re-executed)
	//    - in-flight op_id becomes OpStateUnknown -> op_unknown -> ErrUnknownResult
	inFlightOp := proto.NewOpID(time.Now())
	admitted, _, _ := srv.Ops().Begin(inFlightOp)
	if !admitted {
		t.Fatal("failed to begin synthetic in-flight op")
	}
	opsSnap := srv.Ops().Snapshot()
	srv.Ops().Finish(inFlightOp, nil, nil)

	_ = cl.Close()
	stop()

	// Start a fresh daemon (new epoch) restored from the handoff snapshot.
	srv2, _, sockPath2, stop2 := startPaneSendTestDaemon(t, func(cfg *daemon.ServerConfig) {
		cfg.InitialSnapshot = &daemon.HandoffSnapshot{
			Schema: daemon.HandoffSnapshotSchema,
			Ops:    opsSnap,
		}
	})
	defer stop2()

	var execCount2 atomic.Int32
	srv2.Register(proto.MethodPaneSend, daemon.MethodOptions{Mutating: true, Idempotent: true}, func(ctx context.Context, _ *daemon.Conn, raw json.RawMessage) (any, *proto.RPCError) {
		execCount2.Add(1)
		return proto.PaneSendResult{Exit: 0, Out: []byte("fresh-epoch")}, nil
	})

	cl2 := dialLocalDaemon(t, sockPath2)
	hello2, err := cl2.Hello(context.Background(), proto.HelloParams{
		Gateway: "gw.test", GatewayVersion: "1", ProtoMin: 1, ProtoMax: 1,
		Client: proto.ClientIdentity{CorralUser: "alice", HostID: "1"},
	})
	if err != nil {
		t.Fatalf("hello2: %v", err)
	}
	if hello2.Epoch == hello1.Epoch {
		t.Fatalf("expected new epoch after handoff, got same %q", hello2.Epoch)
	}

	// Completed op_id carried across handoff returns cached result without re-running.
	afterRes, afterErr := cl2.PaneSend(context.Background(), req)
	if afterErr != nil || afterRes == nil || string(afterRes.Out) != "run-w1:p1-1" {
		t.Fatalf("post-handoff completed op_id = (%+v, %v), want cached run-w1:p1-1", afterRes, afterErr)
	}
	if execCount2.Load() != 0 {
		t.Fatalf("post-handoff completed op_id re-executed handler (%d)", execCount2.Load())
	}

	// In-flight op_id carried across handoff returns op_unknown -> ErrUnknownResult.
	unkReq := req
	unkReq.OpID = inFlightOp
	_, unkErr := cl2.PaneSend(context.Background(), unkReq)
	if !errors.Is(unkErr, gw.ErrUnknownResult) {
		t.Fatalf("post-handoff in-flight op_id error = %v, want ErrUnknownResult", unkErr)
	}
	if execCount2.Load() != 0 {
		t.Fatalf("post-handoff in-flight op_id re-executed handler (%d)", execCount2.Load())
	}

	// Fresh op_id in new epoch executes normally.
	freshReq := req
	freshReq.OpID = proto.NewOpID(time.Now())
	freshRes, freshErr := cl2.PaneSend(context.Background(), freshReq)
	if freshErr != nil || freshRes == nil || string(freshRes.Out) != "fresh-epoch" {
		t.Fatalf("fresh op_id = (%+v, %v), want fresh-epoch", freshRes, freshErr)
	}
	if execCount2.Load() != 1 {
		t.Fatalf("fresh op_id execCount = %d, want 1", execCount2.Load())
	}
	_ = cl2.Close()
}

func makeFakeDevinProcRoot(t *testing.T, home, mode, pane, sid, tty string) (procRoot string, pid, start int64) {
	t.Helper()
	procRoot = t.TempDir()
	pid = 4242
	start = 98765
	childPID := 4243

	// Parent interactive devin process (pgrp == tpgid -> foreground).
	pdir := filepath.Join(procRoot, "4242")
	if err := os.MkdirAll(filepath.Join(pdir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "comm"), []byte("devin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "cmdline"), []byte("devin\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	// /proc/<pid>/stat fields after ") ":
	// f1=state f2=ppid f3=pgrp f4=session f5=tty f6=tpgid ... f20=starttime
	statRest := "S 1 4242 4242 0 4242 0 0 0 0 0 0 0 0 0 0 0 0 0 98765 0\n"
	if err := os.WriteFile(filepath.Join(pdir, "stat"), []byte("4242 (devin) "+statRest), 0o644); err != nil {
		t.Fatal(err)
	}
	envKey := "HERDR_PANE_ID"
	if mode == "tmux" {
		envKey = "TMUX_PANE"
	}
	envData := fmt.Sprintf("HOME=%s\x00%s=%s\x00", home, envKey, pane)
	if err := os.WriteFile(filepath.Join(pdir, "environ"), []byte(envData), 0o644); err != nil {
		t.Fatal(err)
	}
	if tty != "" {
		if err := os.Symlink(tty, filepath.Join(pdir, "fd", "0")); err != nil {
			t.Fatal(err)
		}
	}

	// Child devin acp process holding session lock.
	cdir := filepath.Join(procRoot, fmt.Sprintf("%d", childPID))
	if err := os.MkdirAll(filepath.Join(cdir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cdir, "comm"), []byte("devin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cdir, "stat"), []byte(fmt.Sprintf("%d (devin) S %d %d %d 0 %d 0 0 0 0 0 0 0 0 0 0 0 0 0 98766 0\n", childPID, pid, pid, pid, pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	lockDir := filepath.Join(home, ".local", "share", "devin", "cli", "session_locks")
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(lockDir, sid+".lock")
	if err := os.WriteFile(lockPath, []byte("lock"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(lockPath, filepath.Join(cdir, "fd", "3")); err != nil {
		t.Fatal(err)
	}
	return procRoot, pid, start
}

func TestDevinReplyReverifiesCursorBeforeEnterHerdrAndTmux(t *testing.T) {
	denyScreen := strings.Join([]string{
		" ● Editing ./a.txt",
		" │ 1 -  hello",
		" └ 1 +  world",
		"  Allow",
		"  Accept edits mode",
		"  Bypass mode",
		"❭ Deny",
		"↑↓ select · ↵ confirm · esc cancel",
	}, "\n") + "\n"
	allowScreen := strings.Join([]string{
		" ● Editing ./a.txt",
		" │ 1 -  hello",
		" └ 1 +  world",
		"❭ Allow  Write(~/projects/demo)",
		"  Accept edits mode",
		"  Bypass mode",
		"  Deny",
		"↑↓ select · ↵ confirm · esc cancel",
	}, "\n") + "\n"
	bypassScreen := strings.Join([]string{
		" ● Editing ./a.txt",
		" │ 1 -  hello",
		" └ 1 +  world",
		"  Allow",
		"  Accept edits mode",
		"❭ Bypass mode",
		"  Deny",
		"↑↓ select · ↵ confirm · esc cancel",
	}, "\n") + "\n"

	denyDig := steadyDigest([]byte(denyScreen))
	wantAllowGate := "dreply:" + denyDig + ":" + hex.EncodeToString([]byte("Allow"))
	if ActionCapForGate(wantAllowGate) != proto.ActionAnswerCard {
		t.Fatalf("ActionCapForGate(%q) = %q, want %q", wantAllowGate, ActionCapForGate(wantAllowGate), proto.ActionAnswerCard)
	}

	// 1. herdr mode: cursor hijacked to Bypass mode between arrows and Enter -> exit 20, NO Enter, NO Esc.
	t.Run("herdr_cursor_moved_to_bypass_blocks_enter", func(t *testing.T) {
		home := t.TempDir()
		uid := uint32(os.Geteuid())
		procRoot, pid, start := makeFakeDevinProcRoot(t, home, "herdr", "w1:p1", "cuddly-dime", "")
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)

		var mu sync.Mutex
		curScreen := denyScreen
		var sentKeys []string
		sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
			mu.Lock()
			defer mu.Unlock()
			switch method {
			case "pane.read":
				return map[string]any{"read": map[string]any{"text": curScreen}}, nil
			case "pane.send_keys":
				if ks, ok := params["keys"].([]any); ok {
					for _, k := range ks {
						s := fmt.Sprint(k)
						sentKeys = append(sentKeys, s)
					}
				}
				// Simulate concurrent terminal input moving cursor to Bypass mode after 3 Up keys.
				if len(sentKeys) >= 3 {
					curScreen = bypassScreen
				}
				return map[string]any{"ok": true}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		})
		val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
		ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
		ps.SetRuntimeDirForTest(t.TempDir())
		ps.sleepFn = func(context.Context, time.Duration) error { return nil }

		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Pane:    "w1:p1",
			Socket:  sock,
			PID:     pid,
			Start:   start,
			SID:     "cuddly-dime",
			LenSpec: "keys",
			Keys:    []string{"up", "up", "up", "enter"},
			Gate:    wantAllowGate,
		})
		if res.Exit != exitPartialSent || res.Reason != "menu_changed" || res.KeysSent != 3 {
			t.Fatalf("herdr moved-to-bypass = %+v, want exit=%d reason=menu_changed keysSent=3 (keys=%v)", res, exitPartialSent, sentKeys)
		}
		for _, k := range sentKeys {
			if k == "enter" || k == "Enter" || k == "esc" || k == "Escape" {
				t.Fatalf("forbidden key %q sent after cursor moved to Bypass mode (keys=%v)", k, sentKeys)
			}
		}

		// Happy path: cursor lands on Allow before Enter -> exit 0 and Enter sent.
		mu.Lock()
		curScreen = denyScreen
		sentKeys = nil
		mu.Unlock()
		sockOK := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
			mu.Lock()
			defer mu.Unlock()
			switch method {
			case "pane.read":
				return map[string]any{"read": map[string]any{"text": curScreen}}, nil
			case "pane.send_keys":
				if ks, ok := params["keys"].([]any); ok {
					for _, k := range ks {
						sentKeys = append(sentKeys, fmt.Sprint(k))
					}
				}
				if len(sentKeys) >= 3 {
					curScreen = allowScreen
				}
				return map[string]any{"ok": true}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		})
		val.UpdateHerdrSockets(LocateScopeFull, []string{sockOK})
		resOK := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Pane:    "w1:p1",
			Socket:  sockOK,
			PID:     pid,
			Start:   start,
			SID:     "cuddly-dime",
			LenSpec: "keys",
			Keys:    []string{"up", "up", "up", "enter"},
			Gate:    wantAllowGate,
		})
		if resOK.Exit != 0 {
			t.Fatalf("herdr happy-path exit = %d, want 0 (keys=%v)", resOK.Exit, sentKeys)
		}
		if len(sentKeys) != 4 || sentKeys[3] != "enter" {
			t.Fatalf("herdr happy-path keys = %v, want [up up up enter]", sentKeys)
		}
	})

	// 2. tmux mode: cursor hijacked to Bypass mode between Up arrows and Enter -> exit 20, NO Enter, NO Esc.
	t.Run("tmux_cursor_moved_to_bypass_blocks_enter", func(t *testing.T) {
		home := t.TempDir()
		defer daemon.SetTrustedTmuxCheckRootForTest(home)()
		uid := uint32(os.Geteuid())
		tty := "/dev/pts/99"
		procRoot, pid, start := makeFakeDevinProcRoot(t, home, "tmux", "%1", "cuddly-dime", tty)
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)

		stateDir := t.TempDir()
		screenFile := filepath.Join(stateDir, "screen.txt")
		bypassFile := filepath.Join(stateDir, "bypass.txt")
		logFile := filepath.Join(stateDir, "keys.log")
		if err := os.WriteFile(screenFile, []byte(denyScreen), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bypassFile, []byte(bypassScreen), 0o644); err != nil {
			t.Fatal(err)
		}
		binDir := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(binDir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, d := range []string{home, filepath.Join(home, ".local"), binDir} {
			if err := os.Chmod(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		fakeTmux := filepath.Join(binDir, "tmux")
		tmuxSrc := filepath.Join(stateDir, "tmux_fake.go")
		tmuxGo := fmt.Sprintf(`package main
import (
	"fmt"
	"os"
	"strings"
)
func main() {
	joined := strings.Join(os.Args[1:], " ")
	switch {
	case strings.Contains(joined, "#{pane_tty}"):
		fmt.Println(%q)
	case strings.Contains(joined, "#{session_id}"):
		fmt.Println("504 $0 %%1")
	case strings.Contains(joined, "#{session_name}"):
		fmt.Println("main")
	case strings.Contains(joined, "capture-pane"):
		b, _ := os.ReadFile(%q)
		os.Stdout.Write(b)
	case strings.Contains(joined, "send-keys"):
		last := os.Args[len(os.Args)-1]
		f, _ := os.OpenFile(%q, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		_, _ = f.WriteString(last + "\n")
		_ = f.Close()
		b, _ := os.ReadFile(%q)
		if len(strings.Split(strings.TrimSpace(string(b)), "\n")) >= 3 {
			bp, _ := os.ReadFile(%q)
			_ = os.WriteFile(%q, bp, 0o644)
		}
	}
}
`, tty, screenFile, logFile, logFile, bypassFile, screenFile)
		if err := os.WriteFile(tmuxSrc, []byte(tmuxGo), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("go", "build", "-o", fakeTmux, tmuxSrc).CombinedOutput(); err != nil {
			t.Fatalf("build fake tmux: %v %s", err, out)
		}
		if err := os.Chmod(fakeTmux, 0o755); err != nil {
			t.Fatal(err)
		}

		tmuxExec := NewTmuxExecutorWithPath(home, fakeTmux, uid)
		if gotTTY, err := tmuxExec.QueryPaneTTY(context.Background(), "%1"); err != nil {
			t.Fatalf("fake tmux QueryPaneTTY failed: %v (out=%q)", err, gotTTY)
		}
		ps := NewPaneSender(loc, val, tmuxExec, NewHerdrExecutor(uid, newCapReader(procRoot), val))
		ps.SetRuntimeDirForTest(t.TempDir())
		ps.sleepFn = func(context.Context, time.Duration) error { return nil }

		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:      proto.NewOpID(time.Now()),
			Mode:      "tmux",
			Session:   "main",
			SessionID: "$0",
			ServerPID: "504",
			Pane:      "%1",
			PID:       pid,
			Start:     start,
			SID:       "cuddly-dime",
			LenSpec:   "keys",
			Keys:      []string{"Up", "Up", "Up", "Enter"},
			Gate:      wantAllowGate,
		})
		loggedBytes, _ := os.ReadFile(logFile)
		logged := string(loggedBytes)
		if res.Exit != exitPartialSent || res.Reason != "menu_changed" || res.KeysSent != 3 {
			t.Fatalf("tmux moved-to-bypass = %+v, want exit=%d reason=menu_changed keysSent=3 (keys=%q)", res, exitPartialSent, logged)
		}
		if strings.Contains(logged, "Enter") || strings.Contains(logged, "Escape") {
			t.Fatalf("tmux sent Enter or Escape after cursor moved to Bypass mode: %q", logged)
		}
	})
}

func TestDevinBoxStrictBorderAndDigestGate(t *testing.T) {
	reviewScreen := strings.Join([]string{
		"──────────────────────────────",
		"❭",
		"  ──────────────────",
		"  existing unsent draft",
		"──────────────────────────────",
		"SWE-2 High",
	}, "\n")
	box, ok := devinBox(reviewScreen)
	if !ok || len(box) != 5 {
		t.Fatalf("devinBox(reviewScreen) = (%v, %v), want 5-line box", box, ok)
	}
	missingBottom := strings.Join([]string{
		"──────────────────────────────",
		"❭",
		"  ──────────────────",
		"  existing unsent draft",
	}, "\n")
	if _, ok := devinBox(missingBottom); ok {
		t.Fatal("devinBox must refuse screen without bottom border above status bar")
	}
	widthMismatch := strings.Join([]string{
		"──────────────────────────────",
		"❭",
		"──────────────────",
		"SWE-2 High",
	}, "\n")
	if _, ok := devinBox(widthMismatch); ok {
		t.Fatal("devinBox must refuse mismatched top/bottom border widths")
	}
	// Draft changed between gateway verification and host Enter: dfree:<digest> returns exit 17.
	rule := strings.Repeat("─", 40)
	origDraft := strings.Join([]string{rule, "❭ Read README", rule, "SWE-2 High"}, "\n") + "\n"
	editedDraft := strings.Join([]string{rule, "❭ Read README and delete tests", rule, "SWE-2 High"}, "\n") + "\n"
	origDig, ok := devinBoxDigest(origDraft)
	if !ok {
		t.Fatal("expected box digest on origDraft")
	}
	home := t.TempDir()
	uid := uint32(os.Geteuid())
	procRoot, pid, start := makeFakeDevinProcRoot(t, home, "herdr", "w1:p1", "cuddly-dime", "")
	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}
	val := NewPathValidator(home, uid, procRoot)
	var sentAny bool
	sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
		if method == "pane.read" {
			return map[string]any{"read": map[string]any{"text": editedDraft}}, nil
		}
		sentAny = true
		return map[string]any{"ok": true}, nil
	})
	val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
	ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
	ps.SetRuntimeDirForTest(t.TempDir())
	res := ps.Send(context.Background(), proto.PaneSendParams{
		OpID:    proto.NewOpID(time.Now()),
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  sock,
		PID:     pid,
		Start:   start,
		SID:     "cuddly-dime",
		LenSpec: "keys",
		Keys:    []string{"enter"},
		Gate:    "dfree:" + origDig,
	})
	if res.Exit != 17 || sentAny {
		t.Fatalf("edited draft dfree gate: exit=%d sentAny=%v, want exit=17 sentAny=false", res.Exit, sentAny)
	}
}

func TestCorraldTmuxDevinMEnterAllowed(t *testing.T) {
	home := t.TempDir()
	defer daemon.SetTrustedTmuxCheckRootForTest(home)()
	uid := uint32(os.Geteuid())
	tty := "/dev/pts/88"
	procRoot, pid, start := makeFakeDevinProcRoot(t, home, "tmux", "%1", "cuddly-dime", tty)
	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}
	val := NewPathValidator(home, uid, procRoot)

	rule := strings.Repeat("─", 60)
	pickerScreen := strings.Join([]string{
		rule,
		"/ SWE-2",
		rule,
		"❭ SWE-2                 ← ◼◼◼    → High",
		"",
		"↑↓ select · ↵ confirm · alt+↵ this session only · esc cancel",
	}, "\n") + "\n"
	lookDig := steadyDigest([]byte(pickerScreen))

	stateDir := t.TempDir()
	screenFile := filepath.Join(stateDir, "screen.txt")
	logFile := filepath.Join(stateDir, "keys.log")
	if err := os.WriteFile(screenFile, []byte(pickerScreen), 0o644); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{home, filepath.Join(home, ".local"), binDir} {
		if err := os.Chmod(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fakeTmux := filepath.Join(binDir, "tmux")
	tmuxSrc := filepath.Join(stateDir, "tmux_fake.go")
	tmuxGo := fmt.Sprintf(`package main
import (
	"fmt"
	"os"
	"strings"
)
func main() {
	joined := strings.Join(os.Args[1:], " ")
	switch {
	case strings.Contains(joined, "#{pane_tty}"):
		fmt.Println(%q)
	case strings.Contains(joined, "#{session_id}"):
		fmt.Println("504 $0 %%1")
	case strings.Contains(joined, "#{session_name}"):
		fmt.Println("main")
	case strings.Contains(joined, "capture-pane"):
		b, _ := os.ReadFile(%q)
		os.Stdout.Write(b)
	case strings.Contains(joined, "send-keys"):
		last := os.Args[len(os.Args)-1]
		f, _ := os.OpenFile(%q, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		_, _ = f.WriteString(last + "\n")
		_ = f.Close()
	}
}
`, tty, screenFile, logFile)
	if err := os.WriteFile(tmuxSrc, []byte(tmuxGo), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", fakeTmux, tmuxSrc).CombinedOutput(); err != nil {
		t.Fatalf("build fake tmux: %v %s", err, out)
	}
	if err := os.Chmod(fakeTmux, 0o755); err != nil {
		t.Fatal(err)
	}

	tmuxExec := NewTmuxExecutorWithPath(home, fakeTmux, uid)
	ps := NewPaneSender(loc, val, tmuxExec, NewHerdrExecutor(uid, newCapReader(procRoot), val))
	ps.SetRuntimeDirForTest(t.TempDir())
	ps.sleepFn = func(context.Context, time.Duration) error { return nil }

	res := ps.Send(context.Background(), proto.PaneSendParams{
		OpID:      proto.NewOpID(time.Now()),
		Mode:      "tmux",
		Session:   "main",
		SessionID: "$0",
		ServerPID: "504",
		Pane:      "%1",
		PID:       pid,
		Start:     start,
		SID:       "cuddly-dime",
		LenSpec:   "keys",
		Keys:      []string{"M-Enter"},
		Gate:      "look:" + lookDig,
	})
	loggedBytes, _ := os.ReadFile(logFile)
	logged := strings.TrimSpace(string(loggedBytes))
	if res.Exit != 0 || logged != "M-Enter" {
		t.Fatalf("corrald+tmux M-Enter: exit=%d logged=%q, want exit=0 logged=\"M-Enter\"", res.Exit, logged)
	}
}

func TestCorraldHerdrDevinAltEnterFallbackPolicy(t *testing.T) {
	rule := strings.Repeat("─", 60)
	pickerScreen := strings.Join([]string{
		rule,
		"/ SWE-2",
		rule,
		"❭ SWE-2                 ← ◼◼◼    → High",
		"",
		"↑↓ select · ↵ confirm · alt+↵ this session only · esc cancel",
	}, "\n") + "\n"
	lookDig := steadyDigest([]byte(pickerScreen))

	t.Run("unsupported_key_falls_back_to_esc_cr", func(t *testing.T) {
		home := t.TempDir()
		uid := uint32(os.Geteuid())
		procRoot, pid, start := makeFakeDevinProcRoot(t, home, "herdr", "w1:p1", "cuddly-dime", "")
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)
		var mu sync.Mutex
		var sendTextCalls []string
		sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
			mu.Lock()
			defer mu.Unlock()
			switch method {
			case "pane.read":
				return map[string]any{"read": map[string]any{"text": pickerScreen}}, nil
			case "pane.send_keys":
				return nil, &struct{ Code, Message string }{Code: "invalid_key", Message: "unknown key: alt+enter"}
			case "pane.send_text":
				sendTextCalls = append(sendTextCalls, fmt.Sprint(params["text"]))
				return map[string]any{"ok": true}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		})
		val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
		ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
		ps.SetRuntimeDirForTest(t.TempDir())
		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Pane:    "w1:p1",
			Socket:  sock,
			PID:     pid,
			Start:   start,
			SID:     "cuddly-dime",
			LenSpec: "keys",
			Keys:    []string{"alt+enter"},
			Gate:    "look:" + lookDig,
		})
		if res.Exit != 0 || len(sendTextCalls) != 1 || sendTextCalls[0] != "\x1b\r" {
			t.Fatalf("unsupported key fallback: exit=%d sendTextCalls=%q, want exit=0 [\"\\x1b\\r\"]", res.Exit, sendTextCalls)
		}
	})

	t.Run("uncertain_api_error_does_not_resend", func(t *testing.T) {
		home := t.TempDir()
		uid := uint32(os.Geteuid())
		procRoot, pid, start := makeFakeDevinProcRoot(t, home, "herdr", "w1:p1", "cuddly-dime", "")
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)
		var mu sync.Mutex
		var sendTextCalls []string
		sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
			mu.Lock()
			defer mu.Unlock()
			switch method {
			case "pane.read":
				return map[string]any{"read": map[string]any{"text": pickerScreen}}, nil
			case "pane.send_keys":
				return nil, &struct{ Code, Message string }{Code: "internal_error", Message: "write timeout"}
			case "pane.send_text":
				sendTextCalls = append(sendTextCalls, fmt.Sprint(params["text"]))
				return map[string]any{"ok": true}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		})
		val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
		ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
		ps.SetRuntimeDirForTest(t.TempDir())
		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Pane:    "w1:p1",
			Socket:  sock,
			PID:     pid,
			Start:   start,
			SID:     "cuddly-dime",
			LenSpec: "keys",
			Keys:    []string{"alt+enter"},
			Gate:    "look:" + lookDig,
		})
		if res.Exit != 6 || len(sendTextCalls) != 0 {
			t.Fatalf("uncertain API error: exit=%d sendTextCalls=%q, want exit=6 []", res.Exit, sendTextCalls)
		}
	})

	t.Run("disconnect_error_does_not_resend", func(t *testing.T) {
		home := t.TempDir()
		uid := uint32(os.Geteuid())
		procRoot, pid, start := makeFakeDevinProcRoot(t, home, "herdr", "w1:p1", "cuddly-dime", "")
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)

		dir, err := os.MkdirTemp("", "corral-hd-drop-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		sock := filepath.Join(dir, "h.sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		var sendTextCount int32
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func(conn net.Conn) {
					defer conn.Close()
					sc := bufio.NewScanner(conn)
					if !sc.Scan() {
						return
					}
					var req struct {
						ID     string `json:"id"`
						Method string `json:"method"`
					}
					if json.Unmarshal(sc.Bytes(), &req) != nil {
						return
					}
					switch req.Method {
					case "pane.read":
						b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"read": map[string]any{"text": pickerScreen}}})
						_, _ = conn.Write(append(b, '\n'))
					case "pane.send_keys":
						// Drop connection abruptly without response (uncertain delivery).
						return
					case "pane.send_text":
						atomic.AddInt32(&sendTextCount, 1)
						b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"ok": true}})
						_, _ = conn.Write(append(b, '\n'))
					}
				}(c)
			}
		}()

		val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
		ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
		ps.SetRuntimeDirForTest(t.TempDir())
		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Pane:    "w1:p1",
			Socket:  sock,
			PID:     pid,
			Start:   start,
			SID:     "cuddly-dime",
			LenSpec: "keys",
			Keys:    []string{"alt+enter"},
			Gate:    "look:" + lookDig,
		})
		if res.Exit != 6 || atomic.LoadInt32(&sendTextCount) != 0 {
			t.Fatalf("disconnect error: exit=%d sendTextCount=%d, want exit=6 sendTextCount=0", res.Exit, atomic.LoadInt32(&sendTextCount))
		}
	})
}

func makeFakeClaudeProcRoot(t *testing.T, home, mode, pane, sid, tty string) (procRoot string, pid, start int64) {
	t.Helper()
	procRoot = t.TempDir()
	pid = 5151
	start = 54321

	pdir := filepath.Join(procRoot, "5151")
	if err := os.MkdirAll(filepath.Join(pdir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "comm"), []byte("claude\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	statRest := "S 1 5151 5151 0 5151 0 0 0 0 0 0 0 0 0 0 0 0 0 54321 0\n"
	if err := os.WriteFile(filepath.Join(pdir, "stat"), []byte("5151 (claude) "+statRest), 0o644); err != nil {
		t.Fatal(err)
	}
	envKey := "HERDR_PANE_ID"
	if mode == "tmux" {
		envKey = "TMUX_PANE"
	}
	envData := fmt.Sprintf("HOME=%s\x00%s=%s\x00", home, envKey, pane)
	if err := os.WriteFile(filepath.Join(pdir, "environ"), []byte(envData), 0o644); err != nil {
		t.Fatal(err)
	}
	if tty != "" {
		if err := os.Symlink(tty, filepath.Join(pdir, "fd", "0")); err != nil {
			t.Fatal(err)
		}
	}
	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessBody := fmt.Sprintf(`{"sessionId":"%s","status":"idle"}`, sid)
	if err := os.WriteFile(filepath.Join(sessDir, "5151.json"), []byte(sessBody), 0o600); err != nil {
		t.Fatal(err)
	}
	return procRoot, pid, start
}

func TestPaneSenderClaudeBangShellMode(t *testing.T) {
	const sid = "11111111-2222-4333-8444-555555555501"
	rule := strings.Repeat("─", 80)
	idleScreen := rule + "\n❯\u00a0\n" + rule + "\n  ⏸ manual mode on · ? for shortcuts\n"
	pastedScreen := rule + "\n!\u00a0echo hello-bang && pwd\n" + rule + "\n  ! for shell mode\n"
	tamperedScreen := rule + "\n!\u00a0echo tampered && pwd\n" + rule + "\n  ! for shell mode\n"
	folded6Screen := rule + "\n!\u00a0[Pasted text #1 +5 lines]\n" + rule + "\n  paste again to expand\n"
	foldedWrongScreen := rule + "\n!\u00a0[Pasted text #1 +9 lines]\n" + rule + "\n  paste again to expand\n"
	afterScreen := "! echo hello-bang && pwd\n  ⎿  hello-bang\n\n" + rule + "\n❯\u00a0\n" + rule + "\n  ⏸ manual mode on · ? for shortcuts\n"
	msg := "!echo hello-bang && pwd"
	sixLineMsg := "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f"

	for _, tc := range []struct {
		name        string
		msg         string
		afterPaste  string
		wantExit    int
		wantEntered bool
	}{
		{"matching bang sends enter", msg, pastedScreen, 0, true},
		{"folded 6-line bang sends enter", sixLineMsg, folded6Screen, 0, true},
		{"folded wrong line count refuses enter", sixLineMsg, foldedWrongScreen, 16, false},
		{"modified content refuses enter", msg, tamperedScreen, 16, false},
	} {
		t.Run("herdr/"+tc.name, func(t *testing.T) {
			home := t.TempDir()
			uid := uint32(os.Geteuid())
			procRoot, pid, start := makeFakeClaudeProcRoot(t, home, "herdr", "w1:p1", sid, "")
			loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
			if err != nil {
				t.Fatal(err)
			}
			val := NewPathValidator(home, uid, procRoot)

			var mu sync.Mutex
			state := "idle"
			enterSent := false
			sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
				mu.Lock()
				defer mu.Unlock()
				switch method {
				case "pane.read":
					txt := idleScreen
					if state == "pasted" {
						txt = tc.afterPaste
					} else if state == "after" {
						txt = afterScreen
					}
					return map[string]any{"read": map[string]any{"text": txt}}, nil
				case "pane.send_text":
					state = "pasted"
					return map[string]any{"ok": true}, nil
				case "pane.send_keys":
					enterSent = true
					state = "after"
					return map[string]any{"ok": true}, nil
				}
				return map[string]any{"ok": true}, nil
			})
			val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
			ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
			ps.SetRuntimeDirForTest(t.TempDir())
			ps.sleepFn = func(ctx context.Context, d time.Duration) error { return nil }

			res := ps.Send(context.Background(), proto.PaneSendParams{
				OpID:    proto.NewOpID(time.Now()),
				Mode:    "herdr",
				Pane:    "w1:p1",
				Socket:  sock,
				PID:     pid,
				Start:   start,
				SID:     sid,
				LenSpec: fmt.Sprintf("%d", len(tc.msg)),
				Text:    []byte(tc.msg),
				Gate:    "free",
			})
			if res.Exit != tc.wantExit {
				t.Fatalf("exit = %d, want %d", res.Exit, tc.wantExit)
			}
			if enterSent != tc.wantEntered {
				t.Fatalf("enterSent = %v, want %v", enterSent, tc.wantEntered)
			}
		})

		t.Run("tmux/"+tc.name, func(t *testing.T) {
			home := t.TempDir()
			defer daemon.SetTrustedTmuxCheckRootForTest(home)()
			uid := uint32(os.Geteuid())
			const fakeTTY = "/dev/pts/99"
			procRoot, pid, start := makeFakeClaudeProcRoot(t, home, "tmux", "%1", sid, fakeTTY)
			loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
			if err != nil {
				t.Fatal(err)
			}
			val := NewPathValidator(home, uid, procRoot)

			binDir := filepath.Join(home, ".local", "bin")
			if err := os.MkdirAll(binDir, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{home, filepath.Join(home, ".local"), binDir} {
				if err := os.Chmod(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			stateDir := t.TempDir()
			idleFile := filepath.Join(stateDir, "idle.txt")
			pastedFile := filepath.Join(stateDir, "pasted.txt")
			afterFile := filepath.Join(stateDir, "after.txt")
			stateFile := filepath.Join(stateDir, "state")
			enterFile := filepath.Join(stateDir, "enter")
			_ = os.WriteFile(idleFile, []byte(idleScreen), 0o600)
			_ = os.WriteFile(pastedFile, []byte(tc.afterPaste), 0o600)
			_ = os.WriteFile(afterFile, []byte(afterScreen), 0o600)
			_ = os.WriteFile(stateFile, []byte("idle"), 0o600)

			fakeTmux := filepath.Join(binDir, "tmux")
			tmuxSrc := filepath.Join(stateDir, "tmux_fake.go")
			tmuxGo := fmt.Sprintf(`package main
import (
	"fmt"
	"io"
	"os"
	"strings"
)
func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "-u" {
		args = args[1:]
	}
	if len(args) == 0 {
		return
	}
	switch args[0] {
	case "display-message":
		all := strings.Join(args, " ")
		if strings.Contains(all, "pane_tty") {
			fmt.Println(%q)
		} else if strings.Contains(all, "session_id") {
			fmt.Println("504 $0 %%1")
		} else if strings.Contains(all, "session_name") {
			fmt.Println("s1")
		}
	case "capture-pane":
		st, _ := os.ReadFile(%q)
		var p string
		switch strings.TrimSpace(string(st)) {
		case "pasted":
			p = %q
		case "after":
			p = %q
		default:
			p = %q
		}
		b, _ := os.ReadFile(p)
		os.Stdout.Write(b)
	case "load-buffer":
		_, _ = io.Copy(io.Discard, os.Stdin)
	case "paste-buffer":
		_ = os.WriteFile(%q, []byte("pasted"), 0o600)
	case "send-keys":
		f, _ := os.OpenFile(%q, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if f != nil {
			fmt.Fprintln(f, strings.Join(args, " "))
			f.Close()
		}
		_ = os.WriteFile(%q, []byte("after"), 0o600)
	}
}
`, fakeTTY, stateFile, pastedFile, afterFile, idleFile, stateFile, enterFile, stateFile)
			if err := os.WriteFile(tmuxSrc, []byte(tmuxGo), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command("go", "build", "-o", fakeTmux, tmuxSrc).CombinedOutput(); err != nil {
				t.Fatalf("build fake tmux: %v %s", err, out)
			}
			if err := os.Chmod(fakeTmux, 0o755); err != nil {
				t.Fatal(err)
			}
			tmuxExec := NewTmuxExecutorWithPath(home, fakeTmux, uid)
			if gotTTY, err := tmuxExec.QueryPaneTTY(context.Background(), "%1"); err != nil {
				t.Fatalf("fake tmux QueryPaneTTY failed: %v (out=%q)", err, gotTTY)
			}

			ps := NewPaneSender(loc, val, tmuxExec, NewHerdrExecutor(uid, newCapReader(procRoot), val))
			ps.SetRuntimeDirForTest(t.TempDir())
			ps.sleepFn = func(ctx context.Context, d time.Duration) error { return nil }

			res := ps.Send(context.Background(), proto.PaneSendParams{
				OpID:      proto.NewOpID(time.Now()),
				Mode:      "tmux",
				Session:   "s1",
				SessionID: "$0",
				ServerPID: "504",
				Pane:      "%1",
				PID:       pid,
				Start:     start,
				SID:       sid,
				LenSpec:   fmt.Sprintf("%d", len(tc.msg)),
				Text:      []byte(tc.msg),
				Gate:      "free",
			})
			if res.Exit != tc.wantExit {
				t.Fatalf("exit = %d, want %d", res.Exit, tc.wantExit)
			}
			enterBytes, _ := os.ReadFile(enterFile)
			enterSent := strings.Contains(string(enterBytes), "Enter")
			if enterSent != tc.wantEntered {
				t.Fatalf("enterSent = %v, want %v (log=%q)", enterSent, tc.wantEntered, string(enterBytes))
			}
		})
	}
}

func TestDevinReplyRefusesScopeEscalationBeforeEnter(t *testing.T) {
	onceScreen := strings.Join([]string{
		" ● Running command",
		" └ $ touch approved-by-devin.txt",
		"❭ Allow       ← ◼◼◼◼ → Once     Exec(touch)",
		"  Bypass mode",
		"  Deny",
		"↑↓ select · ←→ 1-4 scope · e edit · ↵ confirm · esc cancel",
	}, "\n") + "\n"
	alwaysScreen := strings.Replace(onceScreen, "→ Once", "→ Always", 1)
	narrowOnce := strings.Join([]string{
		" ● Running command",
		" └ $ touch approved-by-devin.txt",
		"❭ Allow ← ◼◼◼◼ → Once",
		"    Exec(touch)",
		"  Bypass mode",
		"  Deny",
		"↑↓ select · ←→ 1-4 scope · e edit · ↵ confirm",
		"· esc cancel",
	}, "\n") + "\n"

	wantOnce := "Allow\t← ◼◼◼◼ → Once Exec(touch)"
	if got, ok := devinApprovalSelectedTarget([]byte(onceScreen)); !ok || got != wantOnce {
		t.Fatalf("wide Once target = (%q, %v), want (%q, true)", got, ok, wantOnce)
	}
	if got, ok := devinApprovalSelectedTarget([]byte(narrowOnce)); !ok || got != wantOnce {
		t.Fatalf("narrow Once target = (%q, %v), want (%q, true)", got, ok, wantOnce)
	}
	if got, ok := devinApprovalSelectedTarget([]byte(alwaysScreen)); !ok || got == wantOnce || !strings.Contains(got, "Always") {
		t.Fatalf("Always target = (%q, %v), want Always target != Once", got, ok)
	}
	// End-to-end herdr test: another terminal widens scope Once -> Always between
	// arrow navigation and Enter -> must refuse with exit 20 and never send Enter.
	t.Run("herdr_scope_widened_blocks_enter", func(t *testing.T) {
		home := t.TempDir()
		uid := uint32(os.Geteuid())
		procRoot, pid, start := makeFakeDevinProcRoot(t, home, "herdr", "w1:p1", "cuddly-dime", "")
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)

		startScreen := strings.Join([]string{
			" ● Running command",
			" └ $ touch approved-by-devin.txt",
			"  Allow       ← ◼◼◼◼ → Once     Exec(touch)",
			"  Bypass mode",
			"❭ Deny",
			"↑↓ select · ←→ 1-4 scope · e edit · ↵ confirm · esc cancel",
		}, "\n") + "\n"
		dig := steadyDigest([]byte(startScreen))
		gate := "dreply:" + dig + ":" + hex.EncodeToString([]byte(wantOnce))

		var mu sync.Mutex
		curScreen := startScreen
		var sentKeys []string
		sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
			mu.Lock()
			defer mu.Unlock()
			switch method {
			case "pane.read":
				return map[string]any{"read": map[string]any{"text": curScreen}}, nil
			case "pane.send_keys":
				if ks, ok := params["keys"].([]any); ok {
					for _, k := range ks {
						sentKeys = append(sentKeys, fmt.Sprint(k))
					}
				}
				// After navigating up to Allow, another terminal changes Once -> Always.
				if len(sentKeys) >= 2 {
					curScreen = alwaysScreen
				}
				return map[string]any{"ok": true}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		})
		val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
		ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
		ps.SetRuntimeDirForTest(t.TempDir())
		ps.sleepFn = func(context.Context, time.Duration) error { return nil }

		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     "cuddly-dime",
			LenSpec: "keys",
			Keys:    []string{"up", "up", "enter"},
			Gate:    gate,
		})
		if res.Exit != exitPartialSent || res.Reason != "menu_changed" || res.KeysSent != 2 {
			t.Fatalf("scope widened Once->Always = %+v, want exit=%d reason=menu_changed keysSent=2 (keys=%v)", res, exitPartialSent, sentKeys)
		}
		for _, k := range sentKeys {
			if k == "enter" || k == "esc" {
				t.Fatalf("must not send %q after scope widened to Always (keys=%v)", k, sentKeys)
			}
		}
	})
}

func TestDevinLocateCustomDataDirDoesNotFallBackToDefaultDB(t *testing.T) {
	home := t.TempDir()
	// Default data directory has a sessions.db that must NOT be paired with a
	// lock held in a custom data directory.
	defaultCli := filepath.Join(home, ".local", "share", "devin", "cli")
	if err := os.MkdirAll(defaultCli, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultCli, "sessions.db"), []byte("default-db"), 0o644); err != nil {
		t.Fatal(err)
	}

	customCli := filepath.Join(t.TempDir(), "devin", "cli")
	customLocks := filepath.Join(customCli, "session_locks")
	if err := os.MkdirAll(customLocks, 0o755); err != nil {
		t.Fatal(err)
	}
	customLock := filepath.Join(customLocks, "climbing-serpent.lock")
	if err := os.WriteFile(customLock, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	procRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(procRoot, "self"), 0o755)
	_ = os.WriteFile(filepath.Join(procRoot, "self", "stat"), []byte("1 (self) S 0 1 1 0 1 0 0 0 0 0 0 0 0 0 0 0 0 1 0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(procRoot, "stat"), []byte("btime 1700000000\n"), 0o644)
	uid := uint32(os.Geteuid())
	pid := "4242"
	pdir := filepath.Join(procRoot, pid)
	_ = os.MkdirAll(filepath.Join(pdir, "fd"), 0o755)
	_ = os.WriteFile(filepath.Join(pdir, "comm"), []byte("devin\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pdir, "cmdline"), []byte("devin\x00"), 0o644)
	_ = os.WriteFile(filepath.Join(pdir, "stat"), []byte("4242 (devin) S 1 4242 4242 0 4242 0 0 0 0 0 0 0 0 0 0 0 0 0 98765 0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pdir, "environ"), []byte("HERDR_PANE_ID=w1:p1\x00HERDR_SOCKET_PATH=/tmp/h.sock\x00"), 0o644)
	_ = os.Symlink(home, filepath.Join(pdir, "cwd"))

	cdir := filepath.Join(procRoot, "4243")
	_ = os.MkdirAll(filepath.Join(cdir, "fd"), 0o755)
	_ = os.WriteFile(filepath.Join(cdir, "comm"), []byte("devin\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cdir, "cmdline"), []byte("devin\x00acp\x00"), 0o644)
	_ = os.WriteFile(filepath.Join(cdir, "stat"), []byte("4243 (devin) S 4242 4242 4242 0 4242 0 0 0 0 0 0 0 0 0 0 0 0 0 98766 0\n"), 0o644)
	_ = os.Symlink(customLock, filepath.Join(cdir, "fd", "7"))

	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Custom dir has no sessions.db -> must NOT fall back to default ~/.local/share/devin/cli/sessions.db.
	out := string(loc.Locate(context.Background(), proto.AgentLocateParams{Mode: "herdr"}))
	if strings.Contains(out, "log="+filepath.Join(defaultCli, "sessions.db")) {
		t.Fatalf("custom lock dir must NOT fall back to default sessions.db: %q", out)
	}
	if !strings.Contains(out, "sid=climbing-serpent\nlog=\n") {
		t.Fatalf("expected sid=climbing-serpent with empty log when custom sessions.db missing, got %q", out)
	}

	// 2. When custom dir DOES have sessions.db, pairs with custom sessions.db.
	customDB := filepath.Join(customCli, "sessions.db")
	if err := os.WriteFile(customDB, []byte("custom-db"), 0o644); err != nil {
		t.Fatal(err)
	}
	out2 := string(loc.Locate(context.Background(), proto.AgentLocateParams{Mode: "herdr"}))
	if !strings.Contains(out2, "sid=climbing-serpent\nlog="+customDB+"\n") {
		t.Fatalf("expected custom sessions.db %q, got %q", customDB, out2)
	}
}

func TestParseGateUnifiedReplyMenuTargetAllAgents(t *testing.T) {
	want := "2. Back to Agent Command Center"
	wantHex := hex.EncodeToString([]byte(want))
	for _, prefix := range []string{"reply", "creply", "preply", "areply", "dreply"} {
		g := parseGate(prefix + ":0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef:" + wantHex)
		if g.menuWantBad || g.menuWant != want || g.gate != "reply:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
			t.Fatalf("parseGate(%s) = %+v, want menuWant=%q", prefix, g, want)
		}
	}
	bad := parseGate("creply:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef:not-hex")
	if !bad.menuWantBad {
		t.Fatalf("invalid hex target must set menuWantBad: %+v", bad)
	}
}

func TestPaneSendReplyEnterEmptyTargetFailsClosed(t *testing.T) {
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	defer func() { convo.MenuEnterRepaintPause = origPause }()

	home := t.TempDir()
	uid := uint32(os.Geteuid())
	procRoot, pid, start := makeFakeDevinProcRoot(t, home, "herdr", "w1:p1", "cuddly-dime", "")
	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}
	val := NewPathValidator(home, uid, procRoot)

	screenText := "Do you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	dig := steadyDigest([]byte(screenText))

	var mu sync.Mutex
	var sentKeys []string
	sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "pane.read":
			return map[string]any{"read": map[string]any{"text": screenText}}, nil
		case "pane.send_keys":
			if ks, ok := params["keys"].([]any); ok {
				for _, k := range ks {
					sentKeys = append(sentKeys, fmt.Sprint(k))
				}
			}
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	})
	val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
	ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
	ps.SetRuntimeDirForTest(t.TempDir())
	ps.sleepFn = func(context.Context, time.Duration) error { return nil }

	// reply:<digest> with NO target hex and Keys=["enter"] MUST fail closed with exit 21
	// and NEVER send Enter.
	res := ps.Send(context.Background(), proto.PaneSendParams{
		OpID:    proto.NewOpID(time.Now()),
		Mode:    "herdr",
		Socket:  sock,
		Pane:    "w1:p1",
		PID:     pid,
		Start:   start,
		SID:     "cuddly-dime",
		LenSpec: "keys",
		Keys:    []string{"enter"},
		Gate:    "areply:" + dig,
	})
	if res.Exit != 21 {
		t.Fatalf("empty-target reply Enter exit = %d, want 21 (ErrMenuUnreadable)", res.Exit)
	}
	if len(sentKeys) > 0 {
		t.Fatalf("empty-target reply Enter must NOT send any keys, got %v", sentKeys)
	}
}

func TestPaneSendDevinFreshZeroSessionParity(t *testing.T) {
	rule := strings.Repeat("─", 80)
	idleScreen := rule + "\n❭ Ask Devin to build features, fix bugs, or work on your code\n" + rule + "\nSWE-2 High                                            Use /bug to report\n"
	boxDig, ok := devinBoxDigest(idleScreen)
	if !ok {
		t.Fatal("failed to compute devinBoxDigest")
	}

	t.Run("fresh_devin_no_child_lock_allows_zero_sid", func(t *testing.T) {
		home := t.TempDir()
		uid := uint32(os.Geteuid())
		procRoot, pid, start := makeFakeDevinProcRoot(t, home, "herdr", "w1:p1", "cuddly-dime", "")
		// Remove child devin acp process so no session lock is held (fresh pre-first-message Devin).
		_ = os.RemoveAll(filepath.Join(procRoot, fmt.Sprintf("%d", pid+1)))

		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)
		var sentText string
		sockPath := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
			switch method {
			case "pane.read":
				return map[string]any{"read": map[string]any{"text": idleScreen}}, nil
			case "pane.send_text":
				if s, ok := params["text"].(string); ok {
					sentText = s
				}
				return map[string]any{"ok": true}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		})
		val.UpdateHerdrSockets(LocateScopeFull, []string{sockPath})

		ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
		ps.SetRuntimeDirForTest(t.TempDir())
		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Pane:    "w1:p1",
			Socket:  sockPath,
			PID:     pid,
			Start:   start,
			SID:     zeroSessionID,
			LenSpec: "6-",
			Text:    []byte("/model"),
			Gate:    "dfree:" + boxDig,
		})
		if res.Exit != 0 || !strings.Contains(sentText, "/model") {
			t.Fatalf("fresh devin zeroSessionID: exit=%d sentText=%q, want exit=0 containing /model", res.Exit, sentText)
		}
	})

	t.Run("devin_with_active_child_lock_refuses_zero_sid", func(t *testing.T) {
		home := t.TempDir()
		uid := uint32(os.Geteuid())
		procRoot, pid, start := makeFakeDevinProcRoot(t, home, "herdr", "w1:p1", "cuddly-dime", "")
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)
		var sentAny bool
		sockPath := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
			if method == "pane.send_text" || method == "pane.send_keys" {
				sentAny = true
			}
			return map[string]any{"read": map[string]any{"text": idleScreen}}, nil
		})
		val.UpdateHerdrSockets(LocateScopeFull, []string{sockPath})

		ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
		ps.SetRuntimeDirForTest(t.TempDir())
		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Pane:    "w1:p1",
			Socket:  sockPath,
			PID:     pid,
			Start:   start,
			SID:     zeroSessionID,
			LenSpec: "6-",
			Text:    []byte("/model"),
			Gate:    "dfree:" + boxDig,
		})
		if res.Exit != 3 || sentAny {
			t.Fatalf("locked devin with zeroSessionID must exit 3 without sending: exit=%d sentAny=%v", res.Exit, sentAny)
		}
	})
}

func TestPaneSenderRawLookGate(t *testing.T) {
	scrRow0 := "\x1b[48;2;40;60;90mKimi K3  Default / OpenCode\x1b[0m\nKimi K3  OpenCode Go\n"
	scrRow1 := "Kimi K3  Default / OpenCode\n\x1b[48;2;40;60;90mKimi K3  OpenCode Go\x1b[0m\n"
	// Plain lookDigest is identical across ANSI-only highlight moves, while rawLookDigest differs.
	if lookDigest([]byte(scrRow0)) != lookDigest([]byte(scrRow1)) {
		t.Fatalf("expected plain lookDigest to match across ANSI-only highlight change")
	}
	if rawLookDigest([]byte(scrRow0)) == rawLookDigest([]byte(scrRow1)) {
		t.Fatalf("expected rawLookDigest to differ when ANSI highlight moves")
	}
	// Trailing newline / CR differences are normalized without stripping ANSI.
	if rawLookDigest([]byte(scrRow0)) != rawLookDigest([]byte(strings.ReplaceAll(scrRow0, "\n", "\r\n")+"\n")) {
		t.Fatalf("rawLookDigest should normalize CR and trailing newlines only")
	}
}

func TestSendReplyMenuEnterClaudePreviewTruncated(t *testing.T) {
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	defer func() { convo.MenuEnterRepaintPause = origPause }()

	rawOpt2, err := os.ReadFile(filepath.Join("..", "..", "convo", "testdata", "menu-parity", "claude-preview-truncated-opt2.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rawOpt1, err := os.ReadFile(filepath.Join("..", "..", "convo", "testdata", "menu-parity", "claude-preview-truncated-opt1.txt"))
	if err != nil {
		t.Fatal(err)
	}
	scrOpt2 := string(rawOpt2)
	scrOpt1 := string(rawOpt1)

	// corrald askDialogBounds must recognize truncated preview dialog (including dash-only scissors divider).
	dashCut := strings.Replace(scrOpt2, "├─── ✂ ─── 1 lines hidden ─────────────────┤", "─── ✂ ─── 1 lines hidden ─────────────────", 1)
	for _, s := range []string{scrOpt2, dashCut} {
		lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
		if top, end, ok := askDialogBounds(lines); !ok || top != 0 || end < 6 {
			t.Fatalf("corrald askDialogBounds = (%d, %d, %v), want ok=true top=0 end>=6", top, end, ok)
		}
	}

	// End-to-end corrald sendReplyMenuEnter verification via convo.PressMenuEnterFor:
	// cursor on 2. SQLite matches wantTarget "2. SQLite" and sends Enter;
	// cursor on 1. PostgreSQL refuses with ErrMenuChanged without sending Enter.
	wantTarget, err := convo.ResolveMenuEnterTarget("claude", scrOpt2, []string{"enter"}, "SQLite")
	if err != nil || wantTarget != "2. SQLite" {
		t.Fatalf("ResolveMenuEnterTarget = (%q, %v), want (2. SQLite, nil)", wantTarget, err)
	}
	sent := false
	if err := convo.PressMenuEnterFor(
		context.Background(),
		"",
		scrOpt2,
		wantTarget,
		true,
		func(context.Context) (string, error) { return scrOpt2, nil },
		func(context.Context) error { sent = true; return nil },
	); err != nil || !sent {
		t.Fatalf("corrald PressMenuEnterFor opt2 = (err=%v, sent=%v), want (nil, true)", err, sent)
	}
	sent = false
	if err := convo.PressMenuEnterFor(
		context.Background(),
		"",
		scrOpt2,
		wantTarget,
		true,
		func(context.Context) (string, error) { return scrOpt1, nil },
		func(context.Context) error { sent = true; return nil },
	); !errors.Is(err, convo.ErrMenuChanged) || sent {
		t.Fatalf("corrald PressMenuEnterFor opt1 mismatch = (err=%v, sent=%v), want (ErrMenuChanged, false)", err, sent)
	}
}

func TestCorraldReview1208TitledBorder(t *testing.T) {
	baseLines := []string{
		"────────────────────────────────────────────────────────────────────────────────",
		"←  ☒ 讨论功能  ☒ 段落讨论  ✔ Submit  →",
		"",
		"Review your answers",
		"",
		"  │ ● 讨论的「类型标签」（疑问、纠错、复现结果、合作意向）和作者的「标记已处理",
		"  │   并写处理说明」，要不要删？",
		"    → 标记已处理并写处理说明",
		"    的作用是什么，为什么我们要给作者开放这种功能，有需要吗。",
		"  ● 段落讨论（选中正文某一段后在侧边讨论）要不要保留？",
		"    → 保留 (Recommended)",
		"",
		"❯ 1. Submit answers",
		"  2. Cancel",
	}
	var wantDigest string
	for _, border := range []string{
		"──────────────────────────────────────────────────────── Acme 团队内部博客系统 ─",
		"─────────────────────────────────────────────────────── my-feature-session ─",
		"━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━ Acme 团队内部博客系统 ━",
		"────────────────────────────────────────────────────────────────────────────────",
	} {
		lines := append(append([]string(nil), baseLines...), border)
		top, end, ok := askDialogBounds(lines)
		if !ok || top != 1 || end != 13 {
			t.Fatalf("corrald askDialogBounds(%q) = (%d, %d, %v), want (1, 13, true)", border, top, end, ok)
		}
		dig := steadyDigest([]byte(strings.Join(lines, "\n") + "\n"))
		if wantDigest == "" {
			wantDigest = dig
		} else if dig != wantDigest {
			t.Fatalf("corrald steadyDigest differed for %q: %s != %s", border, dig, wantDigest)
		}
	}
	stale := []string{
		"Review your answers",
		"  ● Earlier question?",
		"    → Yes",
		"──────────────────────────────────────────────────────── Acme 团队内部博客系统 ─",
		"❯ 1. Submit answers",
		"  2. Cancel",
	}
	if top, end, ok := askDialogBounds(stale); ok {
		t.Fatalf("corrald askDialogBounds must reject titled border between review and menu: (%d, %d)", top, end)
	}
}

func TestLegacyDigitReplyWithoutTargetStillVerifiesLiveMenu(t *testing.T) {
	home := t.TempDir()
	uid := uint32(os.Geteuid())
	procRoot, pid, start := makeFakeDevinProcRoot(t, home, "herdr", "w1:p1", "cuddly-dime", "")
	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}
	val := NewPathValidator(home, uid, procRoot)

	screenA := "Run this command?\n  echo alpha\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	screenB := "Run this command?\n  echo beta\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	screenGone := "Working again; no option menu.\n"

	runCase := func(t *testing.T, finalScreen string, keys []string) (proto.PaneSendResult, []string) {
		t.Helper()
		var mu sync.Mutex
		var reads int
		var typed []string
		sock := startFakeHerdrSocketServer(t, func(method string, p map[string]any) (any, *struct{ Code, Message string }) {
			mu.Lock()
			defer mu.Unlock()
			switch method {
			case "pane.read":
				reads++
				text := screenA
				if reads > 2 {
					text = finalScreen
				}
				return map[string]any{"read": map[string]any{"text": text}}, nil
			case "pane.send_keys":
				for _, k := range p["keys"].([]any) {
					typed = append(typed, fmt.Sprint(k))
				}
			}
			return map[string]any{"ok": true}, nil
		})
		val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
		ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
		ps.SetRuntimeDirForTest(t.TempDir())
		// Legacy gateway format: "areply:<digest>" with NO ":<hex-target>" suffix.
		gate := "areply:" + steadyDigest([]byte(screenA))
		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     "cuddly-dime",
			LenSpec: "keys",
			Keys:    keys,
			Gate:    gate,
		})
		mu.Lock()
		defer mu.Unlock()
		return res, append([]string(nil), typed...)
	}

	// 1. Menu vanishes before final re-read -> exit 21 (menu_unreadable), 0 keys typed.
	resGone, typedGone := runCase(t, screenGone, []string{"1"})
	if resGone.Exit != 21 || len(typedGone) != 0 {
		t.Fatalf("legacy digit menu gone = (exit=%d, typed=%v), want (21, [])", resGone.Exit, typedGone)
	}
	// 2. Prompt command changes before final re-read -> exit 20 (menu_changed), 0 keys typed.
	resChanged, typedChanged := runCase(t, screenB, []string{"1"})
	if resChanged.Exit != 20 || len(typedChanged) != 0 {
		t.Fatalf("legacy digit prompt changed = (exit=%d, typed=%v), want (20, [])", resChanged.Exit, typedChanged)
	}
	// 3. Steady menu -> exit 0, single key "1" typed.
	resOK, typedOK := runCase(t, screenA, []string{"1"})
	if resOK.Exit != 0 || len(typedOK) != 1 || typedOK[0] != "1" {
		t.Fatalf("legacy digit steady = (exit=%d, typed=%v), want (0, [1])", resOK.Exit, typedOK)
	}
	// 4. Legacy digit combo ["down", "1"] -> refused fail-closed, 0 keys typed.
	resCombo, typedCombo := runCase(t, screenA, []string{"down", "1"})
	if resCombo.Exit != 21 || len(typedCombo) != 0 {
		t.Fatalf("legacy digit combo = (exit=%d, typed=%v), want (21, [])", resCombo.Exit, typedCombo)
	}
}

func TestPaneSenderSlashPaletteWait(t *testing.T) {
	const sid = "11111111-2222-4333-8444-555555555509"
	rule := strings.Repeat("─", 60)
	idleSuggestionScreen := "● Previous reply\n\n" + rule + "\n❯ Try \"explain this codebase\"\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	paletteScreen := "  /compact   Compact conversation\n  /clear     Clear conversation\n"
	mainPastedScreen := "● Previous reply\n\n" + rule + "\n❯ /compact\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	mainHintScreen := "● Previous reply\n\n" + rule + "\n❯ /compact [instructions]\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	mainAngleHintScreen := "● Previous reply\n\n" + rule + "\n❯ /model <name>\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	mainAppendedScreen := "● Previous reply\n\n" + rule + "\n❯ /compact focus on other topic\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	mainModifiedScreen := "● Previous reply\n\n" + rule + "\n❯ /clear something else\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	mainEmptyScreen := "● Previous reply\n\n" + rule + "\n❯ \n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	longCmd := "/compact " + strings.Repeat("abcdefghij", 26)
	longSlice := strings.Repeat("abcdefghij", 21) // 210 chars >= 200, substring of squeezed longCmd
	mainLongSliceScreen := "● Previous reply\n\n" + rule + "\n❯ " + longSlice + "\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	hanziLongCmd := "/compact " + strings.Repeat("汉", 240)
	hanzi67Screen := "● Previous reply\n\n" + rule + "\n❯ " + strings.Repeat("汉", 67) + "\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	hanzi199Screen := "● Previous reply\n\n" + rule + "\n❯ " + strings.Repeat("汉", 199) + "\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	hanzi200Screen := "● Previous reply\n\n" + rule + "\n❯ " + strings.Repeat("汉", 200) + "\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	questionScreen := "Do you want to run `ls`?\n\n  ❯ 1. Yes\n    2. No\n"
	subagentScreen := rule + "\n❯ Message @worker…\n" + rule + "\n  ◯ main\n  ● worker  doing work\n"
	listScreen := rule + "\n❯ \n" + rule + "\n  ❯ ● main\n  ↑/↓ to select · Enter to switch\n"
	afterEnterScreen := "● Compacted\n\n" + rule + "\n❯ \n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	tornScreen := "\n\n" + rule + "\n"

	writeSess := func(t *testing.T, home string, pid, start int64, status, wf string) {
		t.Helper()
		p := filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", pid))
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":"%d","status":%q,"waitingFor":%q}`, pid, sid, start, status, wf)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name              string
		gate              string // default "free"
		msg               string // default "/compact"
		initStatus        string // default "idle" (use "<empty>" for explicit "")
		pasteScreen       string // default paletteScreen
		pasteStatus       string
		pasteWF           string
		preTornReads      int // when > 0, first N gateEnter screen reads stay pasteScreen, next read flips to preNextScreen
		preScreenAt       int // 1-based pre-Escape sleep when screen transitions to preNextScreen (0 = none)
		preNextScreen     string
		preStatusAt       int // 1-based pre-Escape sleep when session status transitions (0 = none)
		preNextStatus     string
		preNextWF         string
		preMovePaneAt     int // 1-based pre-Escape sleep when tmux pane moves away (tmux only)
		preFrontFailAt    int // 1-based pre-Escape sleep when front() fails
		tmuxOnly          bool
		screenAfterPolls  int // 1-based palette poll number when screen transitions (0 = never)
		nextScreen        string
		thenAfterPolls    int // a second transition, after nextScreen (0 = none)
		thenScreen        string
		tornSessAtPoll    int // the session file is half written at this poll, whole again at the next (0 = never)
		emptyStatusAtPoll int // session file has valid sessionId but empty status at this poll (0 = never)
		emptyStatusKeep   bool
		statusAfterPolls  int // 1-based palette poll number when session status transitions (0 = never)
		nextStatus        string
		nextWF            string
		retryScreen       string        // when non-empty, 1st Enter is dropped and taken() retry sees this screen
		clockStepPerPoll  time.Duration // advances fake nowFn on every palette poll
		wantExit          int
		wantEscapes       int
		wantEnters        int
		wantPreSleeps     int
		wantPreReads      int // when > 0, assert exact herdr pane.read count between pasted() and Escape/exit
		wantPaletteSleeps int
	}{
		{
			name:              "delay_0_first_poll_succeeds",
			screenAfterPolls:  1,
			nextScreen:        mainPastedScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPreReads:      1,
			wantPaletteSleeps: 1,
		},
		{
			name:              "delay_600ms_12_polls_succeeds",
			screenAfterPolls:  12,
			nextScreen:        mainPastedScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 12,
		},
		{
			name:              "greyed_arg_hint_succeeds",
			screenAfterPolls:  1,
			nextScreen:        mainHintScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 1,
		},
		{
			name:              "angle_bracket_arg_hint_succeeds",
			msg:               "/model",
			screenAfterPolls:  1,
			nextScreen:        mainAngleHintScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 1,
		},
		{
			name:              "user_appended_text_after_command_refuses_16_no_enter",
			screenAfterPolls:  1,
			nextScreen:        mainAppendedScreen,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: gatedPaletteOdd,
		},
		{
			name:              "long_command_200char_slice_succeeds",
			msg:               longCmd,
			screenAfterPolls:  1,
			nextScreen:        mainLongSliceScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 1,
		},
		{
			name:              "hanzi_67_slice_refuses_16_no_enter",
			msg:               hanziLongCmd,
			screenAfterPolls:  1,
			nextScreen:        hanzi67Screen,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: gatedPaletteOdd,
		},
		{
			name:              "hanzi_199_slice_refuses_16_no_enter",
			msg:               hanziLongCmd,
			screenAfterPolls:  1,
			nextScreen:        hanzi199Screen,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: gatedPaletteOdd,
		},
		{
			name:              "hanzi_200_slice_succeeds",
			msg:               hanziLongCmd,
			screenAfterPolls:  1,
			nextScreen:        hanzi200Screen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 1,
		},
		{
			name:              "box_modified_by_user_refuses_16_no_enter",
			screenAfterPolls:  1,
			nextScreen:        mainModifiedScreen,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: gatedPaletteOdd,
		},
		{
			name:              "box_empty_after_escape_refuses_16_no_enter",
			screenAfterPolls:  1,
			nextScreen:        mainEmptyScreen,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: gatedPaletteOdd,
		},
		{
			name:              "dialog_open_waits_for_both_main_and_idle",
			pasteStatus:       "waiting",
			pasteWF:           "dialog open",
			screenAfterPolls:  2,
			nextScreen:        mainPastedScreen,
			statusAfterPolls:  5,
			nextStatus:        "idle",
			nextWF:            "",
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 5,
		},
		{
			name:              "half_drawn_frame_then_main_succeeds",
			screenAfterPolls:  2,
			nextScreen:        "\n\n" + rule + "\n",
			thenAfterPolls:    5,
			thenScreen:        mainPastedScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 5,
		},
		{
			name:              "session_file_half_written_once_then_succeeds",
			tornSessAtPoll:    2,
			screenAfterPolls:  5,
			nextScreen:        mainPastedScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 5,
		},
		{
			name:              "empty_status_mid_poll_retries_then_succeeds",
			emptyStatusAtPoll: 2,
			screenAfterPolls:  4,
			nextScreen:        mainPastedScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 4,
		},
		{
			name:              "empty_status_persists_refuses_16_no_enter",
			emptyStatusAtPoll: 1,
			emptyStatusKeep:   true,
			screenAfterPolls:  1,
			nextScreen:        mainPastedScreen,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: gatedPaletteOdd,
		},
		{
			name:              "legacy_empty_status_before_escape_succeeds",
			initStatus:        "<empty>",
			screenAfterPolls:  1,
			nextScreen:        mainPastedScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 1,
		},
		{
			name:              "empty_before_escape_then_status_then_empty_refuses_16_no_enter",
			initStatus:        "<empty>",
			statusAfterPolls:  1,
			nextStatus:        "waiting",
			nextWF:            "dialog open",
			emptyStatusAtPoll: 2,
			emptyStatusKeep:   true,
			screenAfterPolls:  2,
			nextScreen:        mainPastedScreen,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: 1 + gatedPaletteOdd,
		},
		{
			name:              "never_closes_times_out_16_no_enter",
			screenAfterPolls:  0,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: gatedPaletteIters,
		},
		{
			name:              "slow_screen_reads_hit_3s_deadline_no_enter",
			screenAfterPolls:  0,
			clockStepPerPoll:  800 * time.Millisecond,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: 4, // 4 × 800ms = 3.2s > 3s deadline
		},
		{
			name:              "approval_prompt_during_wait_5_no_enter",
			screenAfterPolls:  3,
			nextScreen:        questionScreen,
			statusAfterPolls:  3,
			nextStatus:        "waiting",
			nextWF:            "permission prompt",
			wantExit:          5,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: 3,
		},
		{
			name:              "question_screen_only_during_wait_16_no_enter",
			screenAfterPolls:  3,
			nextScreen:        questionScreen,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: 2 + gatedPaletteOdd,
		},
		{
			name:              "subagent_during_wait_16_no_enter",
			screenAfterPolls:  3,
			nextScreen:        subagentScreen,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: 3,
		},
		{
			name:              "list_during_wait_16_no_enter",
			screenAfterPolls:  3,
			nextScreen:        listScreen,
			wantExit:          16,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: 3,
		},
		{
			name:              "idle_gate_delay_0_succeeds",
			gate:              "idle",
			screenAfterPolls:  1,
			nextScreen:        mainPastedScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 1,
		},
		{
			name:              "idle_gate_delay_600ms_succeeds",
			gate:              "idle",
			screenAfterPolls:  12,
			nextScreen:        mainPastedScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 12,
		},
		{
			name:              "idle_gate_busy_after_paste_refuses_5_no_escape",
			gate:              "idle",
			pasteStatus:       "busy",
			wantExit:          5,
			wantEscapes:       0,
			wantEnters:        0,
			wantPaletteSleeps: 0,
		},
		{
			name:              "idle_gate_busy_during_wait_refuses_5_no_enter",
			gate:              "idle",
			statusAfterPolls:  3,
			nextStatus:        "busy",
			wantExit:          5,
			wantEscapes:       1,
			wantEnters:        0,
			wantPaletteSleeps: 3,
		},
		{
			name:              "taken_retry_palette_reopened_no_second_escape_27",
			screenAfterPolls:  1,
			nextScreen:        mainPastedScreen,
			retryScreen:       paletteScreen,
			wantExit:          exitCheckFailedTyped,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 1,
		},
		{
			name:              "taken_retry_box_changed_treated_as_taken_0",
			screenAfterPolls:  1,
			nextScreen:        mainPastedScreen,
			retryScreen:       mainModifiedScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 1,
		},
		{
			name:              "taken_retry_box_cleared_treated_as_taken_0",
			screenAfterPolls:  1,
			nextScreen:        mainPastedScreen,
			retryScreen:       mainEmptyScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPaletteSleeps: 1,
		},
		{
			name:              "pre_escape_torn_frame_then_palette_succeeds",
			pasteScreen:       tornScreen,
			preTornReads:      1,
			preNextScreen:     paletteScreen,
			screenAfterPolls:  1,
			nextScreen:        mainPastedScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPreSleeps:     1,
			wantPreReads:      2,
			wantPaletteSleeps: 1,
		},
		{
			name:              "pre_escape_torn_5_frames_6th_palette_succeeds",
			pasteScreen:       tornScreen,
			preScreenAt:       gatedPaletteOdd - 1,
			preNextScreen:     paletteScreen,
			screenAfterPolls:  1,
			nextScreen:        mainPastedScreen,
			wantExit:          0,
			wantEscapes:       1,
			wantEnters:        1,
			wantPreSleeps:     gatedPaletteOdd - 1,
			wantPaletteSleeps: 1,
		},
		{
			name:              "pre_escape_torn_then_main_no_escape_succeeds",
			pasteScreen:       tornScreen,
			preScreenAt:       2,
			preNextScreen:     mainPastedScreen,
			wantExit:          0,
			wantEscapes:       0,
			wantEnters:        1,
			wantPreSleeps:     2,
			wantPaletteSleeps: 0,
		},
		{
			name:              "pre_escape_torn_then_subagent_refuses_16_no_escape",
			pasteScreen:       tornScreen,
			preScreenAt:       2,
			preNextScreen:     subagentScreen,
			wantExit:          16,
			wantEscapes:       0,
			wantEnters:        0,
			wantPreSleeps:     2,
			wantPaletteSleeps: 0,
		},
		{
			name:              "pre_escape_torn_then_question_refuses_5_no_escape",
			pasteScreen:       tornScreen,
			preStatusAt:       2,
			preNextStatus:     "waiting",
			preNextWF:         "permission prompt",
			wantExit:          5,
			wantEscapes:       0,
			wantEnters:        0,
			wantPreSleeps:     2,
			wantPaletteSleeps: 0,
		},
		{
			name:              "pre_escape_torn_idle_gate_busy_refuses_5_no_escape",
			gate:              "idle",
			pasteScreen:       tornScreen,
			preStatusAt:       1,
			preNextStatus:     "busy",
			wantExit:          5,
			wantEscapes:       0,
			wantEnters:        0,
			wantPreSleeps:     1,
			wantPaletteSleeps: 0,
		},
		{
			name:              "pre_escape_torn_front_lost_refuses_16_no_escape",
			pasteScreen:       tornScreen,
			preFrontFailAt:    2,
			wantExit:          16,
			wantEscapes:       0,
			wantEnters:        0,
			wantPreSleeps:     2,
			wantPaletteSleeps: 0,
		},
		{
			name:              "pre_escape_torn_pane_moved_exits_22_no_escape",
			pasteScreen:       tornScreen,
			preMovePaneAt:     2,
			tmuxOnly:          true,
			wantExit:          exitTmuxPaneMoved,
			wantEscapes:       0,
			wantEnters:        0,
			wantPreSleeps:     2,
			wantPaletteSleeps: 0,
		},
		{
			name:              "pre_escape_6_torn_frames_refuses_16_no_escape",
			pasteScreen:       tornScreen,
			wantExit:          16,
			wantEscapes:       0,
			wantEnters:        0,
			wantPreSleeps:     gatedPaletteOdd - 1,
			wantPreReads:      gatedPaletteOdd + 1, // 6 in pre-Escape loop + 1 in owned()
			wantPaletteSleeps: 0,
		},
		{
			name:              "pre_escape_main_immediate_no_sleep_no_escape",
			pasteScreen:       mainPastedScreen,
			wantExit:          0,
			wantEscapes:       0,
			wantEnters:        1,
			wantPreSleeps:     0,
			wantPreReads:      2, // 1 in pre-Escape check + 1 in owned()
			wantPaletteSleeps: 0,
		},
	}

	for _, tc := range cases {
		gate := tc.gate
		if gate == "" {
			gate = "free"
		}
		msg := tc.msg
		if msg == "" {
			msg = "/compact"
		}
		initStatus := tc.initStatus
		if initStatus == "" {
			initStatus = "idle"
		} else if initStatus == "<empty>" {
			initStatus = ""
		}
		pasteScr := tc.pasteScreen
		if pasteScr == "" {
			pasteScr = paletteScreen
		}

		if !tc.tmuxOnly {
			t.Run("herdr/"+tc.name, func(t *testing.T) {
				home := t.TempDir()
				uid := uint32(os.Geteuid())
				procRoot, pid, start := makeFakeClaudeProcRoot(t, home, "herdr", "w1:p1", sid, "")
				writeSess(t, home, pid, start, initStatus, "")
				loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
				if err != nil {
					t.Fatal(err)
				}
				val := NewPathValidator(home, uid, procRoot)

				var mu sync.Mutex
				curScreen := idleSuggestionScreen
				pastedDone := false
				postPasteReads := 0
				escapes := 0
				enters := 0
				readsAfterEnter := 0
				preSleeps := 0
				paletteSleeps := 0
				fakeNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

				sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
					mu.Lock()
					defer mu.Unlock()
					switch method {
					case "pane.read":
						if pastedDone && escapes == 0 && enters == 0 {
							postPasteReads++
							// Read 1 is pasted(); reads 2..1+preTornReads stay torn; next read flips to preNextScreen.
							if tc.preTornReads > 0 && postPasteReads == 1+tc.preTornReads+1 {
								curScreen = tc.preNextScreen
							}
						}
						if enters > 0 && tc.retryScreen != "" {
							readsAfterEnter++
							if readsAfterEnter >= 12 {
								curScreen = tc.retryScreen
							}
						}
						return map[string]any{"read": map[string]any{"text": curScreen}}, nil
					case "pane.send_text":
						pastedDone = true
						curScreen = pasteScr
						if tc.pasteStatus != "" {
							writeSess(t, home, pid, start, tc.pasteStatus, tc.pasteWF)
						}
						return map[string]any{"ok": true}, nil
					case "pane.send_keys":
						keys, _ := params["keys"].([]any)
						for _, k := range keys {
							switch fmt.Sprint(k) {
							case "esc":
								escapes++
							case "enter":
								enters++
								if tc.retryScreen == "" {
									curScreen = afterEnterScreen
								}
							}
						}
						return map[string]any{"ok": true}, nil
					}
					return map[string]any{"ok": true}, nil
				})
				val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
				ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
				ps.SetRuntimeDirForTest(t.TempDir())
				ps.nowFn = func() time.Time {
					mu.Lock()
					defer mu.Unlock()
					return fakeNow
				}
				ps.sleepFn = func(ctx context.Context, d time.Duration) error {
					mu.Lock()
					defer mu.Unlock()
					if escapes == 0 && d == gatedPaletteStep {
						preSleeps++
						if tc.preFrontFailAt > 0 && preSleeps == tc.preFrontFailAt {
							_ = os.WriteFile(filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", pid)), []byte(`{"pid":1,"sessionId":"00000000-0000-4000-8000-000000000000","status":"idle"}`), 0o600)
						}
						if tc.preStatusAt > 0 && preSleeps == tc.preStatusAt {
							writeSess(t, home, pid, start, tc.preNextStatus, tc.preNextWF)
						}
						if tc.preScreenAt > 0 && preSleeps == tc.preScreenAt {
							curScreen = tc.preNextScreen
						}
					} else if escapes > 0 && d == gatedPaletteStep {
						paletteSleeps++
						if tc.clockStepPerPoll > 0 {
							fakeNow = fakeNow.Add(tc.clockStepPerPoll)
						}
						if tc.tornSessAtPoll > 0 && paletteSleeps == tc.tornSessAtPoll {
							_ = os.WriteFile(filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", pid)), []byte(`{"pid":`), 0o600)
						} else if tc.tornSessAtPoll > 0 && paletteSleeps == tc.tornSessAtPoll+1 {
							writeSess(t, home, pid, start, initStatus, "")
						}
						if tc.emptyStatusAtPoll > 0 && paletteSleeps == tc.emptyStatusAtPoll {
							writeSess(t, home, pid, start, "", "")
						} else if tc.emptyStatusAtPoll > 0 && !tc.emptyStatusKeep && paletteSleeps == tc.emptyStatusAtPoll+1 {
							writeSess(t, home, pid, start, initStatus, "")
						}
						if tc.statusAfterPolls > 0 && paletteSleeps == tc.statusAfterPolls {
							writeSess(t, home, pid, start, tc.nextStatus, tc.nextWF)
						}
						if tc.screenAfterPolls > 0 && paletteSleeps == tc.screenAfterPolls {
							curScreen = tc.nextScreen
						}
						if tc.thenAfterPolls > 0 && paletteSleeps == tc.thenAfterPolls {
							curScreen = tc.thenScreen
						}
					}
					return nil
				}

				res := ps.Send(context.Background(), proto.PaneSendParams{
					OpID:    proto.NewOpID(time.Now()),
					Mode:    "herdr",
					Pane:    "w1:p1",
					Socket:  sock,
					PID:     pid,
					Start:   start,
					SID:     sid,
					LenSpec: strconv.Itoa(len(msg)),
					Text:    []byte(msg),
					Gate:    gate,
				})
				mu.Lock()
				gotEsc, gotEnt, gotPreSleeps, gotSleeps, gotPreReads := escapes, enters, preSleeps, paletteSleeps, postPasteReads-1
				mu.Unlock()
				if res.Exit != tc.wantExit || gotEsc != tc.wantEscapes || gotEnt != tc.wantEnters || gotPreSleeps != tc.wantPreSleeps || gotSleeps != tc.wantPaletteSleeps {
					t.Fatalf("got (exit=%d esc=%d enter=%d preSleeps=%d paletteSleeps=%d), want (exit=%d esc=%d enter=%d preSleeps=%d paletteSleeps=%d)",
						res.Exit, gotEsc, gotEnt, gotPreSleeps, gotSleeps,
						tc.wantExit, tc.wantEscapes, tc.wantEnters, tc.wantPreSleeps, tc.wantPaletteSleeps)
				}
				if tc.wantPreReads > 0 && gotPreReads != tc.wantPreReads {
					t.Fatalf("pre-Escape/owned pane.read count = %d, want %d", gotPreReads, tc.wantPreReads)
				}
			})
		}

		t.Run("tmux/"+tc.name, func(t *testing.T) {
			home := t.TempDir()
			defer daemon.SetTrustedTmuxCheckRootForTest(home)()
			uid := uint32(os.Geteuid())
			const fakeTTY = "/dev/pts/99"
			procRoot, pid, start := makeFakeClaudeProcRoot(t, home, "tmux", "%1", sid, fakeTTY)
			writeSess(t, home, pid, start, initStatus, "")
			loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
			if err != nil {
				t.Fatal(err)
			}
			val := NewPathValidator(home, uid, procRoot)

			binDir := filepath.Join(home, ".local", "bin")
			if err := os.MkdirAll(binDir, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{home, filepath.Join(home, ".local"), binDir} {
				if err := os.Chmod(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			stateDir := t.TempDir()
			screenFile := filepath.Join(stateDir, "screen.txt")
			paletteFile := filepath.Join(stateDir, "palette.txt")
			afterFile := filepath.Join(stateDir, "after.txt")
			retryFile := filepath.Join(stateDir, "retry.txt")
			enterCountFile := filepath.Join(stateDir, "enter_reads")
			pasteDoneFile := filepath.Join(stateDir, "paste_done")
			preCountFile := filepath.Join(stateDir, "pre_reads")
			preNextFile := filepath.Join(stateDir, "pre_next.txt")
			movedFile := filepath.Join(stateDir, "pane_moved")
			keysLog := filepath.Join(stateDir, "keys.log")
			_ = os.WriteFile(screenFile, []byte(idleSuggestionScreen), 0o600)
			_ = os.WriteFile(paletteFile, []byte(pasteScr), 0o600)
			_ = os.WriteFile(afterFile, []byte(afterEnterScreen), 0o600)
			if tc.retryScreen != "" {
				_ = os.WriteFile(retryFile, []byte(tc.retryScreen), 0o600)
			}
			if tc.preTornReads > 0 && tc.preNextScreen != "" {
				_ = os.WriteFile(preNextFile, []byte(tc.preNextScreen), 0o600)
			}

			fakeTmux := filepath.Join(binDir, "tmux")
			tmuxSrc := filepath.Join(stateDir, "tmux_fake.go")
			tmuxGo := fmt.Sprintf(`package main
import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)
func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "-u" {
		args = args[1:]
	}
	if len(args) == 0 {
		return
	}
	switch args[0] {
	case "display-message":
		all := strings.Join(args, " ")
		if strings.Contains(all, "pane_tty") {
			fmt.Println(%q)
		} else if strings.Contains(all, "session_id") {
			if _, err := os.Stat(%q); err == nil {
				fmt.Println("504 $9 %%1")
			} else {
				fmt.Println("504 $0 %%1")
			}
		} else if strings.Contains(all, "session_name") {
			fmt.Println("s1")
		}
	case "capture-pane":
		if %d > 0 {
			if _, err := os.Stat(%q); err == nil {
				if raw, rerr := os.ReadFile(%q); rerr != nil || !strings.Contains(string(raw), "Escape\n") {
					cntBytes, _ := os.ReadFile(%q)
					cnt, _ := strconv.Atoi(strings.TrimSpace(string(cntBytes)))
					cnt++
					_ = os.WriteFile(%q, []byte(strconv.Itoa(cnt)), 0o600)
					if cnt == 1+%d+1 {
						b, _ := os.ReadFile(%q)
						_ = os.WriteFile(%q, b, 0o600)
					}
				}
			}
		}
		if _, err := os.Stat(%q); err == nil {
			if raw, rerr := os.ReadFile(%q); rerr == nil && strings.Contains(string(raw), "Enter\n") {
				cntBytes, _ := os.ReadFile(%q)
				cnt, _ := strconv.Atoi(strings.TrimSpace(string(cntBytes)))
				cnt++
				_ = os.WriteFile(%q, []byte(strconv.Itoa(cnt)), 0o600)
				if cnt >= 12 {
					b, _ := os.ReadFile(%q)
					_ = os.WriteFile(%q, b, 0o600)
				}
			}
		}
		b, _ := os.ReadFile(%q)
		os.Stdout.Write(b)
	case "load-buffer":
		_, _ = io.Copy(io.Discard, os.Stdin)
	case "paste-buffer":
		b, _ := os.ReadFile(%q)
		_ = os.WriteFile(%q, b, 0o600)
		_ = os.WriteFile(%q, []byte("1"), 0o600)
	case "send-keys":
		key := args[len(args)-1]
		f, _ := os.OpenFile(%q, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if f != nil {
			fmt.Fprintln(f, key)
			f.Close()
		}
		if key == "Enter" {
			if _, err := os.Stat(%q); err != nil {
				b, _ := os.ReadFile(%q)
				_ = os.WriteFile(%q, b, 0o600)
			}
		}
	}
}
`, fakeTTY, movedFile, tc.preTornReads, pasteDoneFile, keysLog, preCountFile, preCountFile, tc.preTornReads, preNextFile, screenFile, retryFile, keysLog, enterCountFile, enterCountFile, retryFile, screenFile, screenFile, paletteFile, screenFile, pasteDoneFile, keysLog, retryFile, afterFile, screenFile)
			if err := os.WriteFile(tmuxSrc, []byte(tmuxGo), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command("go", "build", "-o", fakeTmux, tmuxSrc).CombinedOutput(); err != nil {
				t.Fatalf("build fake tmux: %v %s", err, out)
			}
			if err := os.Chmod(fakeTmux, 0o755); err != nil {
				t.Fatal(err)
			}
			tmuxExec := NewTmuxExecutorWithPath(home, fakeTmux, uid)
			ps := NewPaneSender(loc, val, tmuxExec, NewHerdrExecutor(uid, newCapReader(procRoot), val))
			ps.SetRuntimeDirForTest(t.TempDir())
			fakeNow := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
			ps.nowFn = func() time.Time { return fakeNow }
			preSleeps := 0
			paletteSleeps := 0
			ps.sleepFn = func(ctx context.Context, d time.Duration) error {
				if d == gatedPastePause && tc.pasteStatus != "" {
					writeSess(t, home, pid, start, tc.pasteStatus, tc.pasteWF)
				}
				if d == gatedPaletteStep {
					if raw, rerr := os.ReadFile(keysLog); rerr == nil && strings.Contains(string(raw), "Escape") {
						paletteSleeps++
						if tc.clockStepPerPoll > 0 {
							fakeNow = fakeNow.Add(tc.clockStepPerPoll)
						}
						if tc.tornSessAtPoll > 0 && paletteSleeps == tc.tornSessAtPoll {
							_ = os.WriteFile(filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", pid)), []byte(`{"pid":`), 0o600)
						} else if tc.tornSessAtPoll > 0 && paletteSleeps == tc.tornSessAtPoll+1 {
							writeSess(t, home, pid, start, initStatus, "")
						}
						if tc.emptyStatusAtPoll > 0 && paletteSleeps == tc.emptyStatusAtPoll {
							writeSess(t, home, pid, start, "", "")
						} else if tc.emptyStatusAtPoll > 0 && !tc.emptyStatusKeep && paletteSleeps == tc.emptyStatusAtPoll+1 {
							writeSess(t, home, pid, start, initStatus, "")
						}
						if tc.statusAfterPolls > 0 && paletteSleeps == tc.statusAfterPolls {
							writeSess(t, home, pid, start, tc.nextStatus, tc.nextWF)
						}
						if tc.screenAfterPolls > 0 && paletteSleeps == tc.screenAfterPolls {
							_ = os.WriteFile(screenFile, []byte(tc.nextScreen), 0o600)
						}
						if tc.thenAfterPolls > 0 && paletteSleeps == tc.thenAfterPolls {
							_ = os.WriteFile(screenFile, []byte(tc.thenScreen), 0o600)
						}
					} else {
						preSleeps++
						if tc.preMovePaneAt > 0 && preSleeps == tc.preMovePaneAt {
							_ = os.WriteFile(movedFile, []byte("1"), 0o600)
						}
						if tc.preFrontFailAt > 0 && preSleeps == tc.preFrontFailAt {
							_ = os.WriteFile(filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", pid)), []byte(`{"pid":1,"sessionId":"00000000-0000-4000-8000-000000000000","status":"idle"}`), 0o600)
						}
						if tc.preStatusAt > 0 && preSleeps == tc.preStatusAt {
							writeSess(t, home, pid, start, tc.preNextStatus, tc.preNextWF)
						}
						if tc.preScreenAt > 0 && preSleeps == tc.preScreenAt {
							_ = os.WriteFile(screenFile, []byte(tc.preNextScreen), 0o600)
						}
					}
				}
				return nil
			}

			res := ps.Send(context.Background(), proto.PaneSendParams{
				OpID:      proto.NewOpID(time.Now()),
				Mode:      "tmux",
				Session:   "s1",
				SessionID: "$0",
				ServerPID: "504",
				Pane:      "%1",
				PID:       pid,
				Start:     start,
				SID:       sid,
				LenSpec:   strconv.Itoa(len(msg)),
				Text:      []byte(msg),
				Gate:      gate,
			})
			rawKeys, _ := os.ReadFile(keysLog)
			gotEsc := strings.Count(string(rawKeys), "Escape\n")
			gotEnt := strings.Count(string(rawKeys), "Enter\n")
			if res.Exit != tc.wantExit || gotEsc != tc.wantEscapes || gotEnt != tc.wantEnters || preSleeps != tc.wantPreSleeps || paletteSleeps != tc.wantPaletteSleeps {
				t.Fatalf("got (exit=%d esc=%d enter=%d preSleeps=%d paletteSleeps=%d keys=%q), want (exit=%d esc=%d enter=%d preSleeps=%d paletteSleeps=%d)",
					res.Exit, gotEsc, gotEnt, preSleeps, paletteSleeps, string(rawKeys),
					tc.wantExit, tc.wantEscapes, tc.wantEnters, tc.wantPreSleeps, tc.wantPaletteSleeps)
			}
		})
	}

	// Direct verification of gateEnter(retrying=true) box-change vs mismatch vs unreadable rules.
	t.Run("taken_retry_gateEnter_box_rules", func(t *testing.T) {
		home := t.TempDir()
		uid := uint32(os.Geteuid())
		procRoot, pid, start := makeFakeClaudeProcRoot(t, home, "herdr", "w1:p1", sid, "")
		writeSess(t, home, pid, start, "idle", "")
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)

		var mu sync.Mutex
		curScreen := mainEmptyScreen
		sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
			mu.Lock()
			defer mu.Unlock()
			if method == "pane.read" {
				return map[string]any{"read": map[string]any{"text": curScreen}}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
		ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))

		newRun := func(b1 string) *gatedRun {
			return &gatedRun{
				ps:             ps,
				ctx:            context.Background(),
				p:              proto.PaneSendParams{Mode: "herdr", Pane: "w1:p1", Socket: sock, PID: pid, Start: start, SID: sid, Text: []byte("/compact")},
				pg:             parseGate("free"),
				pidStr:         strconv.FormatInt(pid, 10),
				startStr:       strconv.FormatInt(start, 10),
				cmd1:           '/',
				kind:           "claude",
				b1:             b1,
				paletteEscaped: true,
			}
		}

		// 1. Box cleared ("" != b1="/compact") -> treated as taken (0, true).
		mu.Lock()
		curScreen = mainEmptyScreen
		mu.Unlock()
		if code, taken := newRun("/compact").gateEnter(true); code != 0 || !taken {
			t.Fatalf("box cleared on retry = (%d, %v), want (0, true)", code, taken)
		}

		// 2. Box still equals b1 ("/clear something else") and fails match -> refused (16, false).
		mu.Lock()
		curScreen = mainModifiedScreen
		mu.Unlock()
		if code, taken := newRun("/clear something else").gateEnter(true); code != 16 || taken {
			t.Fatalf("box equal to b1 mismatch on retry = (%d, %v), want (16, false)", code, taken)
		}

		// 3. No box readable on retry -> refused (16, false).
		mu.Lock()
		curScreen = paletteScreen
		mu.Unlock()
		if code, taken := newRun("/compact").gateEnter(true); code != 16 || taken {
			t.Fatalf("unreadable box on retry = (%d, %v), want (16, false)", code, taken)
		}
	})
}
