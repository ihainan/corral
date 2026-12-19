package gw

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

// N1: Deleting an unreachable host with no saved fingerprint (invalid accountKey)
// must not cancel recovery on other accounts.
func TestConnLane_R4_N1_DeleteHostWithoutFingerprintPreservesOtherRecoveries(t *testing.T) {
	h := newConnLaneHarness(t, "r4-n1", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.RestartBackoffs = []time.Duration{250 * time.Millisecond}
	})
	ctx := context.Background()

	// Create a second host with NO saved fingerprint and no corrald row.
	noFPHost, err := h.store.CreateHost(ctx, &store.Host{
		OwnerID: h.userA, Name: "host-nofp", Address: "127.0.0.1", Port: 22,
		Username: "otheruser", Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}

	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	scA := h.mgr.sharedConnForHost(h.hostA, "", "")
	scA.mu.Lock()
	clA := scA.client
	scA.mu.Unlock()

	// Drop hostA so it enters recovery backoff.
	_ = clA.Close()
	waitCond(t, 5*time.Second, "hostA enters lost", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		return ch != nil && ch.State == StateLost
	})

	// Delete the never-connected host with removeCorrald=true and empty fp/sshClient.
	h.mgr.DeleteHostCleanup(ctx, h.userA, noFPHost.ID, "acct-u1", "", "", true, nil)

	// Host A's recovery must still be alive and recover to running.
	waitCond(t, 5*time.Second, "hostA recovers after deleting no-fp host", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		return ch != nil && ch.State == StateRunning
	})
}

// N2: Uninstalling one isolated host must cancel only that host's connection,
// never a sibling isolated connection's disconnect handling on the same account.
func TestConnLane_R4_N2_UninstallSiblingIsolatedHostDoesNotCancelDisconnect(t *testing.T) {
	disconnGate := newTestGate()
	t.Cleanup(disconnGate.Release)

	h := newConnLaneHarness(t, "r4-n2", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.RestartBackoffs = []time.Duration{20 * time.Millisecond}
		cfg.AfterDisconnectCrashCount = func(_, _ string) {
			disconnGate.EnterOnceAndWait()
		}
	})
	h.onExec = func(cmd string) (bool, string, uint32) {
		if strings.Contains(cmd, "uninstall") {
			return true, "result=removed\n", 0
		}
		return false, "", 0
	}
	ctx := context.Background()

	// Empty instanceToken forces isolated per-host connections under the same account.
	h.daemon.mu.Lock()
	h.daemon.instanceToken = ""
	h.daemon.mu.Unlock()

	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)
	if h.mgr.SharedConnCount() != 2 {
		t.Fatalf("expected 2 isolated conns, got %d", h.mgr.SharedConnCount())
	}

	scA := h.mgr.sharedConnForHost(h.hostA, "", "")
	scA.mu.Lock()
	clA := scA.client
	scA.mu.Unlock()

	// Drop A so its laneJobDisconnect pauses in Step 0 before registering recovery.
	_ = clA.Close()
	disconnGate.WaitEntered(t, "AfterDisconnectCrashCount for A")

	// Start uninstall on sibling isolated host B; wait until B queues on the lane
	// (meaning B has already executed its pre-lane cancellation).
	if _, err := h.mgr.StartRemove(ctx, h.userB, h.hostB); err != nil {
		t.Fatalf("StartRemove(B): %v", err)
	}
	waitChan(t, h.laneWaitCh, "remove(B) queued on lane")

	// Release A's disconnect handling: it must NOT have been cancelled by B's uninstall,
	// so A registers recovery and reconnects a live client on scA.
	disconnGate.Release()

	waitCond(t, 5*time.Second, "hostA recovers live client on scA", func() bool {
		scA.mu.Lock()
		defer scA.mu.Unlock()
		return scA.client != nil && scA.client != clA && !scA.client.Closed()
	})
}

// N3: A recovery that has already published a client must still commit running
// (and the new instance ID) even if its lane jobCtx is cancelled after publish.
func TestConnLane_R4_N3_RecoveryPublishedClientCommitsRunningDespiteCancel(t *testing.T) {
	h := newConnLaneHarness(t, "r4-n3", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.RestartBackoffs = []time.Duration{20 * time.Millisecond}
	})
	ctx := context.Background()

	// Isolated per-host connections under the same account.
	h.daemon.mu.Lock()
	h.daemon.instanceToken = ""
	h.daemon.mu.Unlock()

	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	scA := h.mgr.sharedConnForHost(h.hostA, "", "")

	// Use h.sshB as the recovered SSH for hostA so oldSSH != sshClient and oldRelease runs
	// right after scA.client is published in reconnectSharedConnLocked.
	h.sshProv.mu.Lock()
	h.sshProv.onAcquireResult = func(_ context.Context, hostID int64) (bool, *ssh.Client, func(), string, string, error) {
		if hostID == h.hostA {
			return true, h.sshB, func() {}, h.fp, h.sshUser, nil
		}
		return false, nil, nil, "", "", nil
	}
	h.sshProv.mu.Unlock()

	attachBDone := make(chan struct{})
	var triggerOnce sync.Once
	scA.mu.Lock()
	clA := scA.client
	scA.sshRelease = func() {
		triggerOnce.Do(func() {
			go func() {
				defer close(attachBDone)
				h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)
			}()
			waitChan(t, h.laneWaitCh, "hostB OnHostConnected queued (cancelling A recovery jobCtx)")
		})
	}
	scA.mu.Unlock()

	_ = clA.Close()
	waitChan(t, attachBDone, "hostB OnHostConnected finished")

	// Give recovery a moment to finish its DB commit, then verify hostA is running.
	waitCond(t, 5*time.Second, "hostA committed to running after publish", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		return ch != nil && ch.State == StateRunning
	})
}

// N4: A deferred disconnect of an older V1 client replayed after a cold-start
// upgrade installed V2 must not increment V2's post-update crash count.
func TestConnLane_R4_N4_DeferredOldClientDisconnectDoesNotCountAgainstNewVersion(t *testing.T) {
	installGate := newTestGate()
	t.Cleanup(installGate.Release)

	binFile := filepath.Join(t.TempDir(), "corrald-v2")
	binData := []byte("#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(binFile, binData, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(binData)

	var installedV2 atomic.Bool
	h := newConnLaneHarness(t, "r4-n4", false, "0.3.1", 1000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
		cfg.Dist = round3Dist("0.3.1", 1000, proto.DefaultManifest())
		cfg.RestartBackoffs = []time.Duration{20 * time.Millisecond}
		cfg.ProbeOverride = func(context.Context, *ssh.Client) (*HostProbe, error) {
			vers := []string{"corrald-0.3.1-1000"}
			cur := "corrald-0.3.1-1000/corrald"
			if installedV2.Load() {
				vers = append(vers, "corrald-0.3.2-2000")
				cur = "corrald-0.3.2-2000/corrald"
			}
			return &HostProbe{
				OS: "Linux", Machine: "x86_64", Arch: "amd64", UID: strconv.Itoa(os.Getuid()),
				Home: ch.home, HomeWritable: true, FreeKB: 100000, MachineID: ch.mid,
				HasSymlink: true, HasInstall: true, CurrentTarget: cur, Versions: vers,
				LibDir: ch.libDir, CurrentBin: filepath.Join(ch.libDir, "corrald"),
				StateDir: ch.stateDir, FailedJSON: filepath.Join(ch.stateDir, "failed.json"), SocketPath: ch.daemon.sockPath,
			}, nil
		}
	})
	mfJSON, _ := proto.MarshalManifest(proto.DefaultManifest())
	h.onExec = func(cmd string) (bool, string, uint32) {
		if strings.Contains(cmd, " manifest") {
			return true, string(mfJSON) + "\n", 0
		}
		if strings.Contains(cmd, " install ") && !strings.Contains(cmd, " serve ") {
			installGate.EnterOnceAndWait()
			installedV2.Store(true)
			return true, "result=ok\ninstalled=" + filepath.Join(h.libDir, "corrald-0.3.2-2000/corrald") + "\n", 0
		}
		if strings.Contains(cmd, "selftest") {
			return true, "result=ok\n", 0
		}
		return false, "", 0
	}
	h.onServe = func(cmd string) {
		if strings.Contains(cmd, "corrald-0.3.2-2000") {
			h.daemon.SetVersion("0.3.2", 2000, nil)
			// Keep empty instanceToken so V2 reuses the same isolated sharedConn.
			h.daemon.mu.Lock()
			h.daemon.instanceToken = ""
			h.daemon.mu.Unlock()
		}
	}

	ctx := context.Background()
	// Empty instanceToken forces isolated connKey ("host:<id>") so cold-start reuses the same sc.
	h.daemon.mu.Lock()
	h.daemon.instanceToken = ""
	h.daemon.mu.Unlock()

	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, "", "")
	sc.mu.Lock()
	v1Client := sc.client
	sc.mu.Unlock()

	distV2 := round3Dist("0.3.2", 2000, proto.DefaultManifest())
	distV2.Binaries["amd64"] = &ArchBinary{Arch: "amd64", Path: binFile, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binData))}
	h.mgr.SetDist(distV2)

	if _, err := h.mgr.StartUpdate(ctx, h.userA, h.hostA, "acct-u1", distV2.ManifestHash, false); err != nil {
		t.Fatalf("StartUpdate: %v", err)
	}
	installGate.WaitEntered(t, "install upload")

	// Drop V1 client unexpectedly while upload is in progress (no daemon.reconnect).
	// Disconnect handling defers (sc, v1Client) onto rop.deferred.
	h.daemon.DropAllClients()
	h.waitDisconnectReturn(t, v1Client, "v1Client deferred disconnect")

	// Let upgrade finish: hot-update sees v1Client closed and runs cold-start upgrade -> V2 live.
	installGate.Release()

	// Wait for V2 to become live and op to finish, then synchronize on the lane so
	// any replayed deferred v1Client disconnect has completed Step 0.
	waitCond(t, 5*time.Second, "V2 update done", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		return ch != nil && ch.State == StateRunning && ch.Version == "0.3.2" && ch.ActiveOpID == "" &&
			!h.mgr.hasRunningOp(h.hostA, accountKey{Fingerprint: h.fp, Username: h.sshUser})
	})
	// Wait until replayed handleClientDisconnect has finished (checkConnAfterOp spawns it
	// before releasing rop; synchronize via AfterDisconnectCrashCount or lane barrier).
	_ = h.mgr.withLane(ctx, accountKey{Fingerprint: h.fp, Username: h.sshUser}, laneJobLifecycle, func(context.Context, *laneEffects) error {
		return nil
	})
	// One more barrier in case the goroutine spawned by checkConnAfterOp queued after the first.
	waitCond(t, 5*time.Second, "replayed v1Client disconnect settled", func() bool {
		// On buggy code this becomes true as soon as crash count increments; on fixed code
		// wait until v1Client is no longer in any pending goroutine by verifying lane is idle
		// after a short tick.
		sc.mu.Lock()
		crashes := sc.updateCrashCount
		sc.mu.Unlock()
		return crashes > 0 || v1Client.disconnectCounted.Load() || sc.client != v1Client
	})
	// Give any spawned goroutine from checkConnAfterOp a chance to acquire the lane.
	time.Sleep(50 * time.Millisecond)
	_ = h.mgr.withLane(ctx, accountKey{Fingerprint: h.fp, Username: h.sshUser}, laneJobLifecycle, func(context.Context, *laneEffects) error {
		return nil
	})

	sc.mu.Lock()
	crashes := sc.updateCrashCount
	sc.mu.Unlock()
	if crashes != 0 {
		t.Fatalf("stale V1 deferred disconnect incremented V2 crash count: got %d, want 0", crashes)
	}
}

// N5: When an update op itself completes reconnect after daemon.reconnect, the
// old client must be marked handedOver so its disconnect handler never acts on
// a later crash of the new client.
func TestConnLane_R4_N5_OpCompletedHandoverMarksOldClientHandedOver(t *testing.T) {
	beforeClearGate := newTestGate()
	t.Cleanup(beforeClearGate.Release)

	binFile := filepath.Join(t.TempDir(), "corrald-v2")
	binData := []byte("#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(binFile, binData, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(binData)

	h := newConnLaneHarness(t, "r4-n5", false, "0.3.1", 1000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
		cfg.Dist = round3Dist("0.3.1", 1000, proto.DefaultManifest())
		cfg.RestartBackoffs = []time.Duration{200 * time.Millisecond}
		cfg.BeforeClearRunningOp = func(hostID int64, _ string) {
			if hostID == ch.hostA {
				beforeClearGate.EnterOnceAndWait()
			}
		}
	})
	h.onExec = func(cmd string) (bool, string, uint32) {
		if strings.Contains(cmd, " install ") && !strings.Contains(cmd, " serve ") {
			return true, "result=ok\ninstalled=" + filepath.Join(h.libDir, "corrald-0.3.2-2000/corrald") + "\n", 0
		}
		if strings.Contains(cmd, "selftest") {
			return true, "result=ok\n", 0
		}
		return false, "", 0
	}

	var failNextHello atomic.Bool
	var handoverReconnectCalls atomic.Int32
	h.daemon.mu.Lock()
	ep := h.daemon.epoch
	h.daemon.onHandoff = func(lc *laneConn, sendResp func()) {
		// Real daemon broadcasts daemon.reconnect BEFORE enqueuing HandoffResult
		// so the client's FIFO readLoop always observes EventDaemonReconnect
		// before Handoff(...) returns, then closes the old conn after a short
		// flush delay.
		_ = lc.writeJSON(proto.Event{Event: proto.EventDaemonReconnect, Epoch: ep, Seq: 9})
		sendResp()
		time.AfterFunc(60*time.Millisecond, func() {
			_ = lc.Close()
		})
	}
	h.daemon.onHello = func(_ string, _ int64, _ int) error {
		if failNextHello.Load() {
			handoverReconnectCalls.Add(1)
			return errors.New("temporary hello failure")
		}
		return nil
	}
	h.daemon.mu.Unlock()

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, "", "")
	sc.mu.Lock()
	oldClient := sc.client
	sc.mu.Unlock()

	distV2 := round3Dist("0.3.2", 2000, proto.DefaultManifest())
	distV2.Binaries["amd64"] = &ArchBinary{Arch: "amd64", Path: binFile, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binData))}
	h.mgr.SetDist(distV2)

	if _, err := h.mgr.StartUpdate(ctx, h.userA, h.hostA, "acct-u1", distV2.ManifestHash, false); err != nil {
		t.Fatalf("StartUpdate: %v", err)
	}
	beforeClearGate.WaitEntered(t, "BeforeClearRunningOp")

	// Wait for oldClient to have seen daemon.reconnect and closed.
	waitCond(t, 5*time.Second, "oldClient saw reconnect and closed", func() bool {
		return oldClient.Closed() && oldClient.sawReconnect.Load()
	})

	// Update op already completed reconnectSharedConnLocked onto newClient.
	// oldClient MUST already be marked handedOver!
	if !oldClient.handedOver.Load() {
		beforeClearGate.Release()
		t.Fatalf("oldClient was not marked handedOver after update op completed reconnect")
	}

	// Also verify: if newClient now crashes before oldClient's disconnect runs,
	// oldClient does not perform an extra handover reconnect.
	sc.mu.Lock()
	newClient := sc.client
	sc.mu.Unlock()
	if newClient == nil || newClient == oldClient || newClient.Closed() {
		beforeClearGate.Release()
		t.Fatalf("expected live replacement newClient distinct from oldClient, got newClient=%p oldClient=%p closed=%v",
			newClient, oldClient, newClient != nil && newClient.Closed())
	}
	failNextHello.Store(true)
	_ = newClient.Close()
	beforeClearGate.Release()

	// Wait for newClient disconnect to register recovery (lost), then verify
	// oldClient did NOT trigger a spurious handover reconnect Hello.
	waitCond(t, 5*time.Second, "hostA enters lost after newClient crash", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		return ch != nil && ch.State == StateLost
	})
	if got := handoverReconnectCalls.Load(); got != 0 {
		t.Fatalf("oldClient triggered %d extra handover reconnect Hello(s), want 0", got)
	}
}

func TestConnLane_R4_N5b_PostHandoffReconnectFailureStillRecoversOnOldClientClose(t *testing.T) {
	binFile := filepath.Join(t.TempDir(), "corrald-v2")
	binData := []byte("#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(binFile, binData, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(binData)

	h := newConnLaneHarness(t, "r4-n5b", false, "0.3.1", 1000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.Dist = round3Dist("0.3.1", 1000, proto.DefaultManifest())
		cfg.RestartBackoffs = []time.Duration{50 * time.Millisecond}
	})
	h.onExec = func(cmd string) (bool, string, uint32) {
		if strings.Contains(cmd, " install ") && !strings.Contains(cmd, " serve ") {
			return true, "result=ok\ninstalled=" + filepath.Join(h.libDir, "corrald-0.3.2-2000/corrald") + "\n", 0
		}
		if strings.Contains(cmd, "selftest") {
			return true, "result=ok\n", 0
		}
		return false, "", 0
	}

	var failNextHello atomic.Bool
	h.daemon.mu.Lock()
	h.daemon.onHandoff = func(lc *laneConn, sendResp func()) {
		// Simulate an older remote corrald that sends HandoffResult without
		// EventDaemonReconnect and retires the old connection ~80ms later.
		failNextHello.Store(true)
		sendResp()
		time.AfterFunc(80*time.Millisecond, func() {
			_ = lc.Close()
		})
	}
	h.daemon.onHello = func(_ string, _ int64, _ int) error {
		if failNextHello.Load() {
			return errors.New("temporary post-handoff hello failure")
		}
		return nil
	}
	h.daemon.mu.Unlock()

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, "", "")
	sc.mu.Lock()
	oldClient := sc.client
	sc.mu.Unlock()

	distV2 := round3Dist("0.3.2", 2000, proto.DefaultManifest())
	distV2.Binaries["amd64"] = &ArchBinary{Arch: "amd64", Path: binFile, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binData))}
	h.mgr.SetDist(distV2)

	opView, err := h.mgr.StartUpdate(ctx, h.userA, h.hostA, "acct-u1", distV2.ManifestHash, false)
	if err != nil {
		t.Fatalf("StartUpdate: %v", err)
	}

	waitCond(t, 5*time.Second, "update op fails when post-handoff reconnect fails", func() bool {
		op, err := h.store.LatestCorraldOp(ctx, h.hostA)
		return err == nil && op != nil && op.ID == opView.ID && op.State == OpFailed
	})

	// reconnectSharedConnLocked failed, so sc.client was NOT replaced; oldClient
	// must NOT be marked handedOver or monitorConn will suppress disconnect recovery.
	if oldClient.handedOver.Load() {
		t.Fatalf("oldClient was prematurely marked handedOver despite post-handoff reconnect failure")
	}

	// Once the 80ms retire timer closes oldClient, monitorConn must NOT be
	// suppressed and must transition hostA to StateLost.
	waitCond(t, 5*time.Second, "oldClient closed by retire timer", func() bool {
		return oldClient.Closed()
	})
	waitCond(t, 5*time.Second, "hostA transitions to StateLost on oldClient close", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		return ch != nil && ch.State == StateLost
	})

	// Re-enable Hello and verify background recovery restores StateRunning with a new client.
	failNextHello.Store(false)
	waitCond(t, 5*time.Second, "hostA recovers to StateRunning with replacement client", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		if ch == nil || ch.State != StateRunning {
			return false
		}
		sc.mu.Lock()
		cur := sc.client
		sc.mu.Unlock()
		return cur != nil && cur != oldClient && !cur.Closed()
	})
}

// N6 + Part One #2: When UpdateCorraldHostIfOp updates zero rows (host deleted
// between Hello and DB commit), attach must Forget the host on the remote daemon
// and callers must neither run serve (install reuse) nor trigger cold rollback.
func TestConnLane_R4_N6_2_ZeroRowCommitForgetsRemoteAndNeverServesOrRollsBack(t *testing.T) {
	t.Run("install_reuse_no_serve_and_forget", func(t *testing.T) {
		binFile := filepath.Join(t.TempDir(), "corrald-v2")
		binData := []byte("#!/bin/sh\nexit 0\n")
		if err := os.WriteFile(binFile, binData, 0o755); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(binData)

		var deleted atomic.Bool
		var forgetCount atomic.Int32
		h := newConnLaneHarness(t, "r4-n6-inst", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
			dist := round3Dist("0.3.2", 2000, proto.DefaultManifest())
			dist.Binaries["amd64"] = &ArchBinary{Arch: "amd64", Path: binFile, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binData))}
			cfg.Dist = dist
			baseProbe := cfg.ProbeOverride
			cfg.ProbeOverride = func(pctx context.Context, c *ssh.Client) (*HostProbe, error) {
				p, err := baseProbe(pctx, c)
				if p != nil {
					p.InstallJSON = filepath.Join(ch.stateDir, "install.json")
				}
				return p, err
			}
			cfg.AfterAttachHello = func(hostID int64) {
				if hostID == ch.hostA && deleted.CompareAndSwap(false, true) {
					_ = ch.store.DeleteHost(context.Background(), ch.userA, ch.hostA)
				}
			}
		})
		h.daemon.mu.Lock()
		h.daemon.onForget = func(proto.ForgetParams) {
			forgetCount.Add(1)
		}
		h.daemon.mu.Unlock()

		mfJSON, _ := proto.MarshalManifest(proto.DefaultManifest())
		h.onExec = func(cmd string) (bool, string, uint32) {
			if strings.Contains(cmd, " manifest") {
				return true, string(mfJSON) + "\n", 0
			}
			return false, "", 0
		}
		// Write install.json with release 2000 so StartInstall takes the reuse branch.
		if err := os.WriteFile(filepath.Join(h.stateDir, "install.json"), []byte(`{"version":"0.3.2","release":2000}`), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		if err := h.store.CorraldResetHosts(ctx, []int64{h.hostA}, ""); err != nil {
			t.Fatal(err)
		}
		dist := h.mgr.Dist()
		if _, err := h.mgr.StartInstall(ctx, h.userA, h.hostA, "acct-u1", dist.ManifestHash, false); err != nil {
			t.Fatalf("StartInstall: %v", err)
		}
		waitCond(t, 5*time.Second, "install op clears", func() bool {
			return !h.mgr.hasRunningOp(h.hostA, accountKey{Fingerprint: h.fp, Username: h.sshUser})
		})

		if !deleted.Load() {
			t.Fatal("expected install reuse branch to reach AfterAttachHello and delete host")
		}
		_, serves := h.counts()
		if serves != 0 {
			t.Fatalf("zero-row commit in install reuse branch still ran serve=%d, want 0", serves)
		}
		if forgetCount.Load() == 0 {
			t.Fatalf("zero-row commit did not Forget host on remote daemon")
		}
		if h.mgr.SharedConnCount() != 0 {
			t.Fatalf("deleted host remained attached: SharedConnCount=%d", h.mgr.SharedConnCount())
		}
	})

	t.Run("cold_upgrade_no_rollback_and_forget", func(t *testing.T) {
		binFile := filepath.Join(t.TempDir(), "corrald-v2")
		binData := []byte("#!/bin/sh\nexit 0\n")
		if err := os.WriteFile(binFile, binData, 0o755); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(binData)

		var deletedOnce sync.Once
		var forgetCount atomic.Int32
		var installedV2 atomic.Bool
		h := newConnLaneHarness(t, "r4-n6-cold", false, "0.3.1", 1000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
			cfg.Dist = round3Dist("0.3.1", 1000, proto.DefaultManifest())
			cfg.AfterAttachHello = func(hostID int64) {
				if hostID == ch.hostA {
					deletedOnce.Do(func() {
						_ = ch.store.DeleteHost(context.Background(), ch.userA, ch.hostA)
					})
				}
			}
			cfg.ProbeOverride = func(context.Context, *ssh.Client) (*HostProbe, error) {
				vers := []string{"corrald-0.3.1-1000"}
				cur := "corrald-0.3.1-1000/corrald"
				if installedV2.Load() {
					vers = append(vers, "corrald-0.3.2-2000")
					cur = "corrald-0.3.2-2000/corrald"
				}
				return &HostProbe{
					OS: "Linux", Machine: "x86_64", Arch: "amd64", UID: strconv.Itoa(os.Getuid()),
					Home: ch.home, HomeWritable: true, FreeKB: 100000, MachineID: ch.mid,
					HasSymlink: true, HasInstall: true, CurrentTarget: cur, Versions: vers,
					LibDir: ch.libDir, CurrentBin: filepath.Join(ch.libDir, "corrald"),
					StateDir: ch.stateDir, FailedJSON: filepath.Join(ch.stateDir, "failed.json"), SocketPath: ch.daemon.sockPath,
				}, nil
			}
		})
		h.daemon.mu.Lock()
		h.daemon.onForget = func(proto.ForgetParams) {
			forgetCount.Add(1)
		}
		h.daemon.mu.Unlock()
		mfJSON, _ := proto.MarshalManifest(proto.DefaultManifest())
		h.onExec = func(cmd string) (bool, string, uint32) {
			if strings.Contains(cmd, " manifest") {
				return true, string(mfJSON) + "\n", 0
			}
			if strings.Contains(cmd, " install ") && !strings.Contains(cmd, " serve ") {
				installedV2.Store(true)
				return true, "result=ok\ninstalled=" + filepath.Join(h.libDir, "corrald-0.3.2-2000/corrald") + "\n", 0
			}
			if strings.Contains(cmd, "selftest") {
				return true, "result=ok\n", 0
			}
			return false, "", 0
		}
		h.onServe = func(cmd string) {
			if strings.Contains(cmd, "corrald-0.3.2-2000") {
				h.daemon.SetVersion("0.3.2", 2000, nil)
			}
		}

		ctx := context.Background()
		// Host is NOT connected (cold-start upgrade path), row is in StateStopped.
		if _, err := h.store.SetCorraldStateIfIdle(ctx, h.hostA, StateStopped, StateRunning); err != nil {
			t.Fatal(err)
		}
		distV2 := round3Dist("0.3.2", 2000, proto.DefaultManifest())
		distV2.Binaries["amd64"] = &ArchBinary{Arch: "amd64", Path: binFile, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binData))}
		h.mgr.SetDist(distV2)

		if _, err := h.mgr.StartUpdate(ctx, h.userA, h.hostA, "acct-u1", distV2.ManifestHash, false); err != nil {
			t.Fatalf("StartUpdate: %v", err)
		}
		waitCond(t, 5*time.Second, "cold upgrade op clears", func() bool {
			return !h.mgr.hasRunningOp(h.hostA, accountKey{Fingerprint: h.fp, Username: h.sshUser})
		})

		stops, serves := h.counts()
		if stops != 0 || serves != 1 {
			t.Fatalf("zero-row commit in cold upgrade triggered rollback: stops=%d serves=%d, want 0/1", stops, serves)
		}
		if forgetCount.Load() == 0 {
			t.Fatalf("zero-row commit did not Forget host on remote daemon")
		}
		if h.mgr.SharedConnCount() != 0 {
			t.Fatalf("deleted host remained attached: SharedConnCount=%d", h.mgr.SharedConnCount())
		}
	})
}

// N7: Close must wait for policyMu so a DB writer that already passed the closing
// check finishes before Close returns.
func TestConnLane_R4_N7_CloseWaitsForInFlightPolicyMuWrite(t *testing.T) {
	h := newConnLaneHarness(t, "r4-n7", false, "0.3.2", 2000, proto.DefaultManifest(), nil)
	h.mgr.closeTimeout = 80 * time.Millisecond

	h.mgr.policyMu.RLock()
	released := false
	t.Cleanup(func() {
		if !released {
			h.mgr.policyMu.RUnlock()
		}
	})

	closeDone := make(chan struct{})
	go func() {
		defer close(closeDone)
		h.mgr.Close()
	}()

	// Wait longer than closeTimeout: Close must still be blocked on policyMu.
	select {
	case <-closeDone:
		t.Fatal("Close returned before in-flight policyMu.RLock writer finished")
	case <-time.After(200 * time.Millisecond):
	}

	released = true
	h.mgr.policyMu.RUnlock()
	waitChan(t, closeDone, "Close returns after policyMu.RUnlock")
}

// Part One #3: Retry's failure path (AcquireSSH fail) and full-install fallback
// branch must re-read inside the lane and never overwrite or bypass paused_users.
func TestConnLane_R4_03_RetryFailAndFullInstallPreservePause(t *testing.T) {
	t.Run("acquire_ssh_fail_preserves_paused_users", func(t *testing.T) {
		sshGate := newTestGate()
		t.Cleanup(sshGate.Release)

		h := newConnLaneHarness(t, "r4-03-fail", false, "0.3.2", 2000, proto.DefaultManifest(), nil)
		h.sshProv.mu.Lock()
		h.sshProv.onAcquire = func(_ context.Context, hostID int64) error {
			if hostID == h.hostA {
				sshGate.EnterOnceAndWait()
				return errors.New("ssh dial failed")
			}
			return nil
		}
		h.sshProv.mu.Unlock()

		ctx := context.Background()
		if _, err := h.store.SetCorraldStateIfIdle(ctx, h.hostA, StateError, StateRunning); err != nil {
			t.Fatal(err)
		}
		if _, err := h.mgr.Retry(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		sshGate.WaitEntered(t, "Retry AcquireSSH")

		// Pause succeeds while Retry is blocked in AcquireSSH.
		if err := h.mgr.Pause(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
			t.Fatalf("Pause: %v", err)
		}
		sshGate.Release()

		waitCond(t, 5*time.Second, "Retry op clears", func() bool {
			return !h.mgr.hasRunningOp(h.hostA, accountKey{Fingerprint: h.fp, Username: h.sshUser})
		})

		ch, err := h.store.CorraldHostByID(ctx, h.hostA)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(ch.PausedUsers, h.userA) {
			t.Fatalf("Retry finishOpFail overwrote paused_users: state=%s paused=%v", ch.State, ch.PausedUsers)
		}
	})

	t.Run("full_install_branch_respects_pause", func(t *testing.T) {
		installGate := newTestGate()
		t.Cleanup(installGate.Release)

		binFile := filepath.Join(t.TempDir(), "corrald-bin")
		binData := []byte("#!/bin/sh\nexit 0\n")
		if err := os.WriteFile(binFile, binData, 0o755); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(binData)

		var installed atomic.Bool
		h := newConnLaneHarness(t, "r4-03-inst", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
			dist := round3Dist("0.3.2", 2000, proto.DefaultManifest())
			dist.Binaries["amd64"] = &ArchBinary{Arch: "amd64", Path: binFile, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binData))}
			cfg.Dist = dist
			cfg.ProbeOverride = func(context.Context, *ssh.Client) (*HostProbe, error) {
				has := installed.Load()
				var vers []string
				cur := ""
				if has {
					vers = []string{"corrald-0.3.2-2000"}
					cur = "corrald-0.3.2-2000/corrald"
				}
				return &HostProbe{
					OS: "Linux", Machine: "x86_64", Arch: "amd64", UID: strconv.Itoa(os.Getuid()),
					Home: ch.home, HomeWritable: true, FreeKB: 100000, MachineID: ch.mid,
					HasSymlink: has, HasInstall: has, CurrentTarget: cur, Versions: vers,
					LibDir: ch.libDir, CurrentBin: filepath.Join(ch.libDir, "corrald"),
					StateDir: ch.stateDir, FailedJSON: filepath.Join(ch.stateDir, "failed.json"), SocketPath: ch.daemon.sockPath,
				}, nil
			}
		})
		h.onExec = func(cmd string) (bool, string, uint32) {
			if strings.Contains(cmd, " install ") && !strings.Contains(cmd, " serve ") {
				installGate.EnterOnceAndWait()
				installed.Store(true)
				return true, "result=ok\ninstalled=" + filepath.Join(h.libDir, "corrald-0.3.2-2000/corrald") + "\n", 0
			}
			if strings.Contains(cmd, "selftest") {
				return true, "result=ok\n", 0
			}
			return false, "", 0
		}

		ctx := context.Background()
		if _, err := h.store.SetCorraldStateIfIdle(ctx, h.hostA, StateError, StateRunning); err != nil {
			t.Fatal(err)
		}
		if _, err := h.mgr.Retry(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		installGate.WaitEntered(t, "Retry full-install upload")

		// Pause succeeds while Retry is uploading in runInstallWithSSH.
		if err := h.mgr.Pause(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
			t.Fatalf("Pause: %v", err)
		}
		installGate.Release()

		waitCond(t, 5*time.Second, "Retry full-install op clears", func() bool {
			return !h.mgr.hasRunningOp(h.hostA, accountKey{Fingerprint: h.fp, Username: h.sshUser})
		})

		_, serves := h.counts()
		if serves != 0 {
			t.Fatalf("Retry full-install branch served paused host: serves=%d, want 0", serves)
		}
		if h.mgr.SharedConnCount() != 0 {
			t.Fatalf("Retry full-install branch attached paused host: SharedConnCount=%d", h.mgr.SharedConnCount())
		}
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		if !slices.Contains(ch.PausedUsers, h.userA) {
			t.Fatalf("Retry full-install branch lost pause: state=%s paused=%v", ch.State, ch.PausedUsers)
		}
	})
}

// Part One #6: A recovery attempt interrupted by an attach that later fails must
// not consume one of the MaxAutoRestarts attempts.
func TestConnLane_R4_06_CancelledRecoveryAttemptDoesNotConsumeQuota(t *testing.T) {
	attempt3Entered := make(chan struct{})
	var attempt3Once sync.Once

	var probeShouldFail atomic.Bool
	var acquireCalls atomic.Int32
	h := newConnLaneHarness(t, "r4-06", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
		cfg.RestartBackoffs = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}
		baseProbe := cfg.ProbeOverride
		cfg.ProbeOverride = func(ctx context.Context, c *ssh.Client) (*HostProbe, error) {
			if probeShouldFail.Load() {
				return nil, errors.New("probe failed during attach")
			}
			return baseProbe(ctx, c)
		}
	})

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, "", "")
	sc.mu.Lock()
	cl := sc.client
	sc.mu.Unlock()

	h.sshProv.mu.Lock()
	h.sshProv.onAcquire = func(actx context.Context, hostID int64) error {
		if hostID != h.hostA {
			return nil
		}
		n := acquireCalls.Add(1)
		switch n {
		case 1, 2:
			return errors.New("transient ssh fail")
		case 3:
			// 3rd (last) recovery attempt: wait until cancelled by failing attach.
			attempt3Once.Do(func() { close(attempt3Entered) })
			<-actx.Done()
			return actx.Err()
		default:
			return nil
		}
	}
	h.sshProv.mu.Unlock()

	// Drop client -> attempts 1 and 2 fail, attempt 3 enters and blocks.
	_ = cl.Close()
	waitChan(t, attempt3Entered, "3rd recovery attempt")

	// Trigger a failing OnHostConnected that cancels attempt 3's jobCtx and fails at probe.
	probeShouldFail.Store(true)
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	probeShouldFail.Store(false)

	// Interrupted attempt 3 must not consume the quota; recovery must retry and reach running.
	waitCond(t, 5*time.Second, "hostA recovers on retried 3rd attempt", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		return ch != nil && ch.State == StateRunning
	})
}

// Part One #10: acquireMatchingSSHWithHostID must treat a cancelled context (or
// empty fingerprint from a cancelled lookup) as cancellation, never as a binding
// mismatch that detaches the peer host.
func TestConnLane_R4_10_AcquireMatchingSSHCancelDoesNotDropHost(t *testing.T) {
	acqEntered := make(chan struct{})
	var acqOnce sync.Once

	h := newConnLaneHarness(t, "r4-10", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.RestartBackoffs = []time.Duration{10 * time.Millisecond}
	})
	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)
	if h.mgr.SharedConnCount() != 1 {
		t.Fatalf("expected 1 shared conn, got %d", h.mgr.SharedConnCount())
	}

	sc := h.mgr.sharedConnForHost(h.hostA, "", "")
	sc.mu.Lock()
	cl := sc.client
	sc.mu.Unlock()

	var bTried atomic.Bool
	h.sshProv.mu.Lock()
	h.sshProv.onAcquireResult = func(actx context.Context, hostID int64) (bool, *ssh.Client, func(), string, string, error) {
		if hostID == h.hostA && !bTried.Load() {
			return true, nil, nil, "", "", ErrNotConnected
		}
		if hostID == h.hostB && bTried.CompareAndSwap(false, true) {
			acqOnce.Do(func() { close(acqEntered) })
			<-actx.Done()
			// Simulate Web SSH provider when HostKey lookup fails due to ctx cancel:
			// valid ssh client, empty fingerprint, nil error.
			return true, h.sshB, func() {}, "", h.sshUser, nil
		}
		return false, nil, nil, "", "", nil
	}
	h.sshProv.mu.Unlock()

	_ = cl.Close()
	waitChan(t, acqEntered, "acquireMatchingSSHWithHostID AcquireSSH")

	// Attach A cancels recovery's jobCtx, unblocking AcquireSSH(B) with empty fp and nil err.
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)

	// Host B must remain attached and NOT marked rebind.
	ch, err := h.store.CorraldHostByID(ctx, h.hostB)
	if err != nil {
		t.Fatal(err)
	}
	if ch.State == StateRebind {
		t.Fatalf("cancelled AcquireSSH wrongly marked hostB as rebind")
	}
	if h.mgr.sharedConnForHost(h.hostB, "", "") == nil {
		t.Fatalf("cancelled AcquireSSH wrongly detached hostB from shared conn")
	}
}

// Part One #14: Detaching a host on binding mismatch inside acquireMatchingSSHWithHostID
// (while holding the lane) must defer OnHostDisconnected via laneEffects so a callback
// calling DetachHostAccount cannot deadlock.
func TestConnLane_R4_14_MismatchDetachInsideLaneDoesNotDeadlock(t *testing.T) {
	h := newConnLaneHarness(t, "r4-14", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.RestartBackoffs = []time.Duration{10 * time.Millisecond}
	})
	ctx := context.Background()

	cbDone := make(chan struct{})
	var cbOnce sync.Once
	h.mgr.SetAgentStatusCallbacks(nil, func(refs []HostUserRef) {
		for _, r := range refs {
			if r.HostID == h.hostB && !r.ConnectionLost {
				h.mgr.DetachHostAccount(r.HostID, r.Fingerprint, r.SSHUser)
				cbOnce.Do(func() { close(cbDone) })
			}
		}
	}, nil)

	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)
	sc := h.mgr.sharedConnForHost(h.hostA, "", "")
	sc.mu.Lock()
	cl := sc.client
	sc.mu.Unlock()

	// Make AcquireSSH for hostB report a different fingerprint so acquireMatchingSSHWithHostID
	// detaches hostB while holding the lane, and make hostA succeed.
	h.sshProv.mu.Lock()
	h.sshProv.bindings[h.hostB] = [2]string{h.sshUser, "fp-drifted-other"}
	h.sshProv.mu.Unlock()

	// Force hostB to be checked before hostA by ensuring hostA returns ErrNotConnected once
	// if checked first, then succeeds after hostB is checked.
	var bChecked atomic.Bool
	h.sshProv.mu.Lock()
	h.sshProv.onAcquire = func(_ context.Context, hostID int64) error {
		if hostID == h.hostB {
			bChecked.Store(true)
			return nil
		}
		if hostID == h.hostA && !bChecked.Load() {
			return ErrNotConnected
		}
		return nil
	}
	h.sshProv.mu.Unlock()

	_ = cl.Close()

	select {
	case <-cbDone:
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock: OnHostDisconnected calling DetachHostAccount hung inside lane")
	}

	waitCond(t, 5*time.Second, "hostA recovers after hostB mismatch detach", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		return ch != nil && ch.State == StateRunning
	})
}
