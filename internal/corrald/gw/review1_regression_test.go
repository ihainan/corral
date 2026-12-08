package gw

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

// TestReview1Item3_OldDistBinaryWithoutSHA256FlagRetriesSafely verifies Review #3:
// when a newer gateway runs against an older CORRAL_CORRALD_DIR whose corrald
// binary does not recognize --sha256 (returning error=invalid_args), both
// StageAndInstallWithRetry and runLibDirReinstallUninstall retry without --sha256
// while keeping SFTP readback verification and pre-exec fd SHA-256 verification.
func TestReview1Item3_OldDistBinaryWithoutSHA256FlagRetriesSafely(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}

	home := t.TempDir()
	const (
		sshUser = "alice"
		mid     = "aabbcc001122"
	)
	libDir := filepath.Join(home, ".local", "lib", "corral")
	stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", mid)
	if err := os.MkdirAll(libDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}

	fakeBin := filepath.Join(t.TempDir(), "corrald")
	fakeData := []byte("#!/bin/sh\necho result=ok\n")
	if err := os.WriteFile(fakeBin, fakeData, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(fakeData)
	binSHA := hex.EncodeToString(sum[:])

	srv := testutil.StartSSHServer(t, sshUser, "pass", home)
	realExec := testutil.ShellExec(home, func(string) bool { return true })
	writeReply := func(out string, rc uint32) func(ch ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = ch.Write([]byte(out))
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{rc}))
		}
	}

	var mu sync.Mutex
	var installCmds []string
	var recoveryInstallCmds []string
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		switch {
		case strings.Contains(cmd, " selftest"):
			return writeReply("result=ok\nsocket="+filepath.Join(stateDir, "corrald.sock")+"\n", 0)
		case strings.Contains(cmd, " install ") && strings.Contains(cmd, "--for-uninstall-recovery"):
			mu.Lock()
			recoveryInstallCmds = append(recoveryInstallCmds, cmd)
			mu.Unlock()
			if strings.Contains(cmd, "--sha256") {
				return writeReply("error=invalid_args\ndetail=flag provided but not defined: -sha256\n", 2)
			}
			return writeReply("result=ok\nbinary="+filepath.Join(libDir, "corrald-0.3.1-1000", "corrald")+"\n", 0)
		case strings.Contains(cmd, " install "):
			mu.Lock()
			installCmds = append(installCmds, cmd)
			mu.Unlock()
			if strings.Contains(cmd, "--sha256") {
				return writeReply("error=invalid_args\ndetail=flag provided but not defined: -sha256\n", 2)
			}
			return writeReply("result=ok\nbinary="+filepath.Join(libDir, "corrald-0.3.1-1000", "corrald")+"\n", 0)
		case strings.Contains(cmd, " uninstall "):
			return writeReply("result=removed\n", 0)
		case strings.Contains(cmd, " clean-stage "):
			return writeReply("result=ok\n", 0)
		default:
			return realExec(cmd)
		}
	})

	cc := &ssh.ClientConfig{
		User:            sshUser,
		Auth:            []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	}
	sshClient, err := ssh.Dial("tcp", srv.Addr.String(), cc)
	if err != nil {
		t.Fatal(err)
	}
	defer sshClient.Close()

	bin := &ArchBinary{Arch: "amd64", Path: fakeBin, SHA256: binSHA}
	dist := &Dist{Version: "0.3.1", Release: 1000, Binaries: map[string]*ArchBinary{"amd64": bin}}
	probe := &HostProbe{
		OS: "Linux", Arch: "amd64", UID: strconv.Itoa(os.Getuid()),
		Home: home, HomeWritable: true, FreeKB: 100000, MachineID: mid,
		LibDir: libDir, CurrentBin: filepath.Join(libDir, "corrald"),
		StateDir: stateDir, SocketPath: filepath.Join(stateDir, "corrald.sock"),
	}

	t.Run("StageAndInstallWithRetry", func(t *testing.T) {
		var readbackCalled bool
		installed, fail := StageAndInstallWithRetry(
			context.Background(), sshClient, dist, probe, bin,
			"0011223344556601", "gw.prod", "alice", InstallOptions{},
			BusyRetryPolicy{}, nil, nil, func(actual string) string {
				readbackCalled = true
				return actual
			},
		)
		if fail != nil {
			t.Fatalf("StageAndInstallWithRetry failed against legacy dist without --sha256: %+v", fail)
		}
		if installed == "" {
			t.Fatal("expected non-empty installed binary path")
		}
		if !readbackCalled {
			t.Fatal("expected SFTP readback SHA-256 verification to still run")
		}
		mu.Lock()
		cmds := append([]string(nil), installCmds...)
		mu.Unlock()
		if len(cmds) != 2 {
			t.Fatalf("expected 2 install attempts (with --sha256 then fallback without), got %d", len(cmds))
		}
		if !strings.Contains(cmds[0], "--sha256") {
			t.Fatalf("first install attempt should pass --sha256, cmd:\n%s", cmds[0])
		}
		if strings.Contains(cmds[1], "--sha256") {
			t.Fatalf("fallback install attempt must omit --sha256, cmd:\n%s", cmds[1])
		}
		if !strings.Contains(cmds[1], binSHA) {
			t.Fatalf("fallback install attempt must still enforce pre-exec fd SHA-256 verification, cmd:\n%s", cmds[1])
		}
	})

	t.Run("runLibDirReinstallUninstall", func(t *testing.T) {
		out := runLibDirReinstallUninstall(
			context.Background(), sshClient, dist, probe,
			"0011223344556602", "", false, BusyRetryPolicy{}, nil,
		)
		if out.Result != "removed" {
			t.Fatalf("runLibDirReinstallUninstall = %+v, want result=removed", out)
		}
		mu.Lock()
		cmds := append([]string(nil), recoveryInstallCmds...)
		mu.Unlock()
		if len(cmds) != 2 {
			t.Fatalf("expected 2 recovery install attempts (with --sha256 then fallback without), got %d", len(cmds))
		}
		if !strings.Contains(cmds[0], "--sha256") {
			t.Fatalf("first recovery install attempt should pass --sha256, cmd:\n%s", cmds[0])
		}
		if strings.Contains(cmds[1], "--sha256") {
			t.Fatalf("fallback recovery install attempt must omit --sha256, cmd:\n%s", cmds[1])
		}
		if !strings.Contains(cmds[1], binSHA) {
			t.Fatalf("fallback recovery install attempt must still enforce pre-exec fd SHA-256 verification, cmd:\n%s", cmds[1])
		}
	})
}

// TestReview1Item14_PermissionSyncPendingNotLostOnReconnect verifies Review #14:
// when an in-flight permission sync pops a closed old client and a reconnect
// schedules syncPermissionsAsync with a live new client concurrently, the new
// client's permission.list sync MUST NOT be dropped while permSyncRunning clears.
func TestReview1Item14_PermissionSyncPendingNotLostOnReconnect(t *testing.T) {
	hello := &proto.HelloResult{
		Version:  "0.3.2",
		Release:  2000,
		Protocol: proto.Protocol,
		Features: []string{proto.FeaturePermissionHook},
	}

	for iter := 0; iter < 40; iter++ {
		oldC1, oldC2 := net.Pipe()
		newC1, newC2 := net.Pipe()

		firstEntered := make(chan struct{})
		releaseFirst := make(chan struct{})
		go func() {
			defer oldC2.Close()
			var req proto.Request
			if err := proto.ReadJSON(oldC2, &req); err != nil {
				return
			}
			close(firstEntered)
			<-releaseFirst
			res, _ := json.Marshal(proto.PermissionListResult{})
			_ = proto.WriteJSON(oldC2, proto.Response{ID: req.ID, Result: res})
		}()

		newSynced := make(chan struct{}, 1)
		go func() {
			defer newC2.Close()
			for {
				var req proto.Request
				if err := proto.ReadJSON(newC2, &req); err != nil {
					return
				}
				if req.Method == proto.MethodPermissionList {
					res, _ := json.Marshal(proto.PermissionListResult{})
					_ = proto.WriteJSON(newC2, proto.Response{ID: req.ID, Result: res})
					select {
					case newSynced <- struct{}{}:
					default:
					}
				}
			}
		}()

		oldCl := NewClient(oldC1, nil)
		newCl := NewClient(newC1, nil)

		mgr := NewManager(ManagerConfig{GatewayID: "gw-r14.local"})
		var syncCallbacks atomic.Int32
		mgr.SetPermissionCallbacks(nil, nil, nil, func(_ []HostUserRef, _ []proto.PermissionRequestInfo, _ uint64) {
			syncCallbacks.Add(1)
		})

		sc := newSharedConn(connKey{Fingerprint: "fp-r14", Username: "alice", SharedID: 1})
		sc.client = oldCl
		sc.hello = hello
		sc.hostRefs[1] = &hostRef{HostID: 1, OwnerID: 1, CorralUser: "alice"}

		// Start first sync on oldCl and wait until it is in flight.
		mgr.syncPermissionsAsync(sc, oldCl, hello)
		<-firstEntered

		// Queue a pending sync for oldCl, then close oldCl so the popped nextClient is closed.
		mgr.syncPermissionsAsync(sc, oldCl, hello)
		_ = oldCl.Close()

		// Pause the worker right after it unlocks sc.mu (before it acquires m.mu in the old code)
		// by holding mgr.mu briefly, then race reconnect syncPermissionsAsync(newCl) with worker exit.
		mgr.mu.Lock()
		close(releaseFirst)
		// Wait briefly for worker to pop permSyncPending=false on old code (will not happen while mgr.mu is held on fixed code).
		waitDeadline := time.Now().Add(3 * time.Millisecond)
		for time.Now().Before(waitDeadline) {
			sc.mu.Lock()
			pending := sc.permSyncPending
			sc.mu.Unlock()
			if !pending {
				break
			}
			runtime.Gosched()
		}
		sc.mu.Lock()
		sc.client = newCl
		sc.hello = hello
		sc.mu.Unlock()

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			mgr.syncPermissionsAsync(sc, newCl, hello)
		}()
		runtime.Gosched()
		mgr.mu.Unlock()
		wg.Wait()

		select {
		case <-newSynced:
		case <-time.After(300 * time.Millisecond):
			_ = newCl.Close()
			mgr.Close()
			t.Fatalf("iter %d: reconnect permission.list sync on newClient was lost (permSyncPending dropped on worker exit)", iter)
		}

		_ = newCl.Close()
		mgr.Close()
	}
}

// TestReview1Item7_HostnameAndRuntimeDirChangeStillMatchSameInstance verifies Review #7:
// when a host's hostname changes at runtime or its /run/user/<uid> (or /tmp)
// runtime token file is cleaned up while corrald is still running, identity
// verification anchored on live boot_id + instance_token MUST still match the
// same instance for both reconnect and sibling host sharing.
func TestReview1Item7_HostnameAndRuntimeDirChangeStillMatchSameInstance(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}
	const (
		mid    = "77777777777777777777777777777777"
		bootID = "77777777-7777-4777-8777-777777777777"
		rtPath = "/run/user/1000/corrald-777777777777.instance-token"
	)
	tok := strings.Repeat("7", 64)
	d := startFakeMachineDaemon(t, "HOST-MUTATE", mid, tok, 2000)
	d.mu.Lock()
	d.bootID = bootID
	d.hostname = "box-old-name"
	d.runtimeTokenPath = rtPath
	d.mu.Unlock()

	h := setupTwoFakeHosts(t, d, d, mid, mid, tok, tok, nil, nil)

	var (
		mu             sync.Mutex
		curHostname    = "box-old-name"
		rtTokenPresent = true
	)
	h.mgr.cfg.InstanceTokenOverride = func(_ context.Context, _ *ssh.Client, tokenPath string) (string, error) {
		mu.Lock()
		present := rtTokenPresent
		mu.Unlock()
		if tokenPath == rtPath {
			if !present {
				return "", os.ErrNotExist
			}
			return tok, nil
		}
		return tok, nil
	}
	h.mgr.cfg.HostRuntimeIDOverride = func(_ context.Context, _ *ssh.Client) (string, string, error) {
		mu.Lock()
		hn := curHostname
		mu.Unlock()
		return bootID, hn, nil
	}

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUsr)
	if sc == nil {
		t.Fatal("expected hostA attached initially")
	}

	// Simulate runtime hostname change AND /run/user/<uid> cleanup while daemon stays alive.
	mu.Lock()
	curHostname = "box-renamed-live"
	rtTokenPresent = false
	mu.Unlock()

	if err := h.mgr.reconnectSharedConnForHost(ctx, sc, h.sshA, nil, h.hostA); err != nil {
		t.Fatalf("reconnectSharedConnForHost failed after hostname change + runtime token cleanup: %v", err)
	}

	// Sibling record on the same host should also share sc despite hostname/runtime-dir drift.
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
	if n := h.mgr.SharedConnCount(); n != 1 {
		t.Fatalf("SharedConnCount = %d, want 1 (same boot_id + instance_token should still share)", n)
	}
	if h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr) != sc {
		t.Fatal("hostB should share hostA's connection when boot_id + instance_token match")
	}
}

type selectiveFailSSHProvider struct {
	SSHProvider
	mu      sync.Mutex
	failIDs map[int64]error
}

func (p *selectiveFailSSHProvider) AcquireSSH(ctx context.Context, userID, hostID int64) (*ssh.Client, func(), string, string, error) {
	p.mu.Lock()
	err := p.failIDs[hostID]
	p.mu.Unlock()
	if err != nil {
		return nil, nil, "", "", err
	}
	return p.SSHProvider.AcquireSSH(ctx, userID, hostID)
}

// TestReview1Item9_DetachedSecondaryNotWrittenBackRunningOnRecovery verifies Review #9:
// when two hosts share a connection and handleUnexpectedDisconnect recovers via
// primary hostA while secondary hostB fails SSH re-verification (so hostB is
// detached and marked stopped), recovery MUST NOT use the stale pre-reconnect
// refs list to write hostB back to running in the database.
func TestReview1Item9_DetachedSecondaryNotWrittenBackRunningOnRecovery(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}
	const mid = "99999999999999999999999999999999"
	tok := strings.Repeat("9", 64)
	d := startFakeMachineDaemon(t, "REC-9", mid, tok, 2000)
	h := setupTwoFakeHosts(t, d, d, mid, mid, tok, tok, nil, nil)

	// Wrap SSH provider so we can fail AcquireSSH specifically for hostB during recovery.
	selSSH := &selectiveFailSSHProvider{
		SSHProvider: h.mgr.ssh,
		failIDs:     make(map[int64]error),
	}
	h.mgr.ssh = selSSH
	h.mgr.restartBackoffs = []time.Duration{5 * time.Millisecond}

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
	sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUsr)
	if sc == nil || h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr) != sc {
		t.Fatal("expected hostA and hostB to share sc initially")
	}

	// Make hostB's SSH temporarily fail during recovery, then run handleUnexpectedDisconnect.
	selSSH.mu.Lock()
	selSSH.failIDs[h.hostB] = errors.New("ssh unreachable for secondary host")
	selSSH.mu.Unlock()

	h.mgr.handleUnexpectedDisconnect(sc)

	if h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUsr) != sc {
		t.Fatal("expected hostA to stay attached to recovered sc")
	}
	if gotB := h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr); gotB != nil {
		t.Fatalf("expected hostB detached from sc, got %p", gotB)
	}
	chA, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatal(err)
	}
	if chA.State != StateRunning {
		t.Fatalf("hostA DB state = %q, want %q", chA.State, StateRunning)
	}
	chB, err := h.store.CorraldHostByID(ctx, h.hostB)
	if err != nil {
		t.Fatal(err)
	}
	if chB.State == StateRunning {
		t.Fatalf("detached hostB DB state was overwritten back to %q after recovery; want %q", chB.State, StateStopped)
	}
	if chB.State != StateStopped {
		t.Fatalf("detached hostB DB state = %q, want %q", chB.State, StateStopped)
	}
}

// TestReview1Item10_NewRecordReusesOnlineDaemonAfterGatewayRestart verifies Review #10:
// after a gateway restart (empty in-memory m.conns), a new host record with no
// corrald_hosts row pointing to the same machine as an enabled peer MUST probe
// the remote socket, verify live daemon identity, and reuse the online daemon
// (both via OnHostConnected and via Status-triggered background attach), while
// never cold-starting a stopped daemon.
func TestReview1Item10_NewRecordReusesOnlineDaemonAfterGatewayRestart(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}
	ctx := context.Background()

	restartManager := func(t *testing.T, h *twoHostHarness) *Manager {
		t.Helper()
		cfg := h.mgr.cfg
		h.mgr.Close()
		mgr2 := NewManager(cfg)
		t.Cleanup(func() { mgr2.Close() })
		h.mgr = mgr2
		return mgr2
	}

	t.Run("on_host_connected_reuses_online_daemon", func(t *testing.T) {
		const mid = "10101010101010101010101010101010"
		tok := strings.Repeat("a", 64)
		d := startFakeMachineDaemon(t, "R10-LIVE", mid, tok, 2000)
		h := setupTwoFakeHostsOpt(t, d, d, mid, mid, tok, tok, nil, nil, false, true)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)

		// Gateway restarts -> empty m.conns; Bob (new record) connects FIRST.
		mgr2 := restartManager(t, h)
		mgr2.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		if n := mgr2.SharedConnCount(); n != 1 {
			t.Fatalf("SharedConnCount = %d, want 1 (new record should attach to online daemon after restart)", n)
		}
		stB, err := mgr2.Status(ctx, h.userB, h.hostB)
		if err != nil {
			t.Fatal(err)
		}
		if stB.State != StateRunning || stB.Running == nil {
			t.Fatalf("Status(hostB) = {state:%q running:%+v}, want running with non-nil Running", stB.State, stB.Running)
		}

		// When Alice reconnects later, Alice shares the same connection.
		mgr2.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		if n := mgr2.SharedConnCount(); n != 1 {
			t.Fatalf("SharedConnCount after Alice reconnect = %d, want 1", n)
		}
		if mgr2.sharedConnForHost(h.hostA, h.fp, h.sshUsr) != mgr2.sharedConnForHost(h.hostB, h.fp, h.sshUsr) {
			t.Fatal("Alice and Bob should share the same connection")
		}
	})

	t.Run("status_triggers_attach_after_restart", func(t *testing.T) {
		const mid = "10101010101010101010101010101011"
		tok := strings.Repeat("b", 64)
		d := startFakeMachineDaemon(t, "R10-STATUS", mid, tok, 2000)
		h := setupTwoFakeHostsOpt(t, d, d, mid, mid, tok, tok, nil, nil, false, true)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)

		mgr2 := restartManager(t, h)
		if err := h.store.RecordSSHVerified(ctx, h.hostB, h.fp, h.sshUsr); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		var converged bool
		for time.Now().Before(deadline) {
			st, err := mgr2.Status(ctx, h.userB, h.hostB)
			if err != nil {
				t.Fatal(err)
			}
			if st.State == StateRunning && st.Running != nil {
				converged = true
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if !converged {
			t.Fatal("Status() did not trigger verified attach to online daemon after gateway restart")
		}
	})

	t.Run("stopped_daemon_not_cold_started_by_unadopted_record", func(t *testing.T) {
		const mid = "10101010101010101010101010101012"
		tok := strings.Repeat("c", 64)
		d := startFakeMachineDaemon(t, "R10-STOPPED", mid, tok, 2000)
		h := setupTwoFakeHostsOpt(t, d, d, mid, mid, tok, tok, nil, nil, false, true)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)

		// Stop daemon and restart gateway.
		d.Stop()
		mgr2 := restartManager(t, h)
		mgr2.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		if n := mgr2.SharedConnCount(); n != 0 {
			t.Fatalf("SharedConnCount = %d, want 0 when daemon is stopped", n)
		}
		if _, err := h.store.CorraldHostByID(ctx, h.hostB); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("unadopted record must not create row or cold-start stopped daemon, got err=%v", err)
		}
	})
}
