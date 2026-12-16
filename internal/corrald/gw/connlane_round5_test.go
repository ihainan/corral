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
)

// Round 5 N2: DeleteHostCleanup with removeCorrald=true must cancel only the
// deleted host's own connection work, never a sibling isolated connection's
// disconnect handling or recovery on the same account.
func TestConnLane_R5_N2_DeleteWithUninstallSiblingIsolatedPreservesDisconnect(t *testing.T) {
	disconnGate := newTestGate()
	t.Cleanup(disconnGate.Release)

	h := newConnLaneHarness(t, "r5-n2", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.RestartBackoffs = []time.Duration{20 * time.Millisecond}
		cfg.AfterDisconnectCrashCount = func(_, _ string) {
			disconnGate.EnterOnceAndWait()
		}
	})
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

	// Delete B with removeCorrald=true (unreachable, sshClient=nil) while A holds
	// laneJobDisconnect; wait until DeleteHostCleanup queues on the lane.
	delDone := make(chan struct{})
	go func() {
		defer close(delDone)
		h.mgr.DeleteHostCleanup(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, true, nil)
	}()
	waitChan(t, h.laneWaitCh, "DeleteHostCleanup(B) queued on lane")

	// Release A's disconnect handling: it must NOT have been cancelled by deleting B.
	disconnGate.Release()
	waitChan(t, delDone, "DeleteHostCleanup(B) finished")

	waitCond(t, 5*time.Second, "hostA recovers to running after DeleteHostCleanup(B)", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		scA.mu.Lock()
		live := scA.client != nil && scA.client != clA && !scA.client.Closed()
		scA.mu.Unlock()
		return ch != nil && ch.State == StateRunning && live
	})
}

// Round 5 #3: When Retry falls through to runInstallWithSSH and the second SSH
// probe fails outside the lane after a concurrent Pause succeeded, finishOpFail
// must re-read inside the lane and preserve paused_users.
func TestConnLane_R5_03_RetryFullInstallSecondProbeFailPreservesPause(t *testing.T) {
	probe2Gate := newTestGate()
	t.Cleanup(probe2Gate.Release)

	binFile := filepath.Join(t.TempDir(), "corrald-bin")
	binData := []byte("#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(binFile, binData, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(binData)

	var probeCalls atomic.Int32
	h := newConnLaneHarness(t, "r5-03", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
		dist := round3Dist("0.3.2", 2000, proto.DefaultManifest())
		dist.Binaries["amd64"] = &ArchBinary{Arch: "amd64", Path: binFile, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binData))}
		cfg.Dist = dist
		cfg.ProbeOverride = func(context.Context, *ssh.Client) (*HostProbe, error) {
			n := probeCalls.Add(1)
			if n == 1 {
				// 1st probe (inside Retry lane): missing install triggers runInstallWithSSH.
				return &HostProbe{
					OS: "Linux", Machine: "x86_64", Arch: "amd64", UID: strconv.Itoa(os.Getuid()),
					Home: ch.home, HomeWritable: true, FreeKB: 100000, MachineID: ch.mid,
					HasSymlink: false, HasInstall: false,
					LibDir: ch.libDir, CurrentBin: filepath.Join(ch.libDir, "corrald"),
					StateDir: ch.stateDir, FailedJSON: filepath.Join(ch.stateDir, "failed.json"), SocketPath: ch.daemon.sockPath,
				}, nil
			}
			// 2nd probe (runInstallWithSSH outside lane): pause so Pause() succeeds, then fail.
			probe2Gate.EnterOnceAndWait()
			return nil, errors.New("ssh probe dropped")
		}
	})

	ctx := context.Background()
	if _, err := h.store.SetCorraldStateIfIdle(ctx, h.hostA, StateError, StateRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := h.mgr.Retry(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	probe2Gate.WaitEntered(t, "runInstallWithSSH second probe")

	// Pause succeeds while Retry's full-install branch is in the 2nd SSH probe.
	if err := h.mgr.Pause(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	probe2Gate.Release()

	waitCond(t, 5*time.Second, "Retry op clears", func() bool {
		return !h.mgr.hasRunningOp(h.hostA, accountKey{Fingerprint: h.fp, Username: h.sshUser})
	})

	ch, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ch.PausedUsers, h.userA) {
		t.Fatalf("Retry 2nd probe failure overwrote paused_users: state=%s paused=%v", ch.State, ch.PausedUsers)
	}
}

// Round 5 N6:
//  1. applyProtoMismatch seeing zero rows from UpdateCorraldHostIfOp must return
//     errHostOrOpGone so a cold-start upgrade does not roll back for a deleted host.
//  2. When zero-row commit happens on a sharedConn that still has peer host B,
//     the client opened by the deleted host's op must be closed (and its SSH not kept).
func TestConnLane_R5_N6_ProtoMismatchAndSharedPeerZeroRow(t *testing.T) {
	t.Run("proto_mismatch_zero_row_no_rollback", func(t *testing.T) {
		binFile := filepath.Join(t.TempDir(), "corrald-v2")
		binData := []byte("#!/bin/sh\nexit 0\n")
		if err := os.WriteFile(binFile, binData, 0o755); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(binData)

		var installedV2 atomic.Bool
		var h *connLaneHarness
		h = newConnLaneHarness(t, "r5-n6-proto", false, "0.3.1", 1000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
			cfg.Dist = round3Dist("0.3.1", 1000, proto.DefaultManifest())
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

		// During V2 Hello, delete hostA and trigger protocol range mismatch so
		// applyProtoMismatch hits zero rows on UpdateCorraldHostIfOp.
		var deletedOnce sync.Once
		h.daemon.mu.Lock()
		h.daemon.onHello = func(_ string, rel int64, _ int) error {
			if rel == 2000 {
				deletedOnce.Do(func() {
					_ = h.store.DeleteHost(context.Background(), h.userA, h.hostA)
					h.mgr.SetProtoRange(99, 99)
				})
			}
			return nil
		}
		h.daemon.mu.Unlock()

		ctx := context.Background()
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
			t.Fatalf("proto mismatch zero-row commit still triggered rollback: stops=%d serves=%d, want 0/1", stops, serves)
		}
	})

	t.Run("shared_peer_zero_row_closes_op_client", func(t *testing.T) {
		var deletedOnce sync.Once
		var forgetCount atomic.Int32
		var h *connLaneHarness
		h = newConnLaneHarness(t, "r5-n6-peer", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
			baseProbe := cfg.ProbeOverride
			cfg.ProbeOverride = func(pctx context.Context, c *ssh.Client) (*HostProbe, error) {
				p, err := baseProbe(pctx, c)
				if p != nil {
					p.HasInstall = true
				}
				return p, err
			}
			cfg.AfterAttachHello = func(hostID int64) {
				if hostID == ch.hostA {
					deletedOnce.Do(func() {
						_ = ch.store.DeleteHost(context.Background(), ch.userA, ch.hostA)
					})
				}
			}
		})
		h.daemon.mu.Lock()
		h.daemon.onForget = func(proto.ForgetParams) {
			forgetCount.Add(1)
		}
		h.daemon.mu.Unlock()
		// Real `corrald serve` when the daemon is already running returns result=running
		// without rotating the instance token, so Retry(A) reuses peer B's sharedConn.
		h.onExec = func(cmd string) (bool, string, uint32) {
			if strings.Contains(cmd, " serve ") {
				return true, "result=running\npid=202\nsocket=" + h.daemon.sockPath + "\n", 0
			}
			return false, "", 0
		}

		ctx := context.Background()
		// Attach peer B first on the shared connection.
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)
		sc := h.mgr.sharedConnForHost(h.hostB, "", "")
		if sc == nil {
			t.Fatal("expected sharedConn for hostB")
		}

		// Put hostA in StateError and run Retry(A). During attachAndHelloOptLocked,
		// AfterAttachHello deletes hostA so UpdateCorraldHostIfOp returns 0 rows
		// while peer B remains on sc.
		if _, err := h.store.SetCorraldStateIfIdle(ctx, h.hostA, StateError, StateRunning); err != nil {
			t.Fatal(err)
		}
		if _, err := h.mgr.Retry(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
			t.Fatalf("Retry(A): %v", err)
		}
		waitCond(t, 5*time.Second, "Retry(A) op clears", func() bool {
			return !h.mgr.hasRunningOp(h.hostA, accountKey{Fingerprint: h.fp, Username: h.sshUser})
		})

		if forgetCount.Load() == 0 {
			t.Fatal("expected Forget for deleted hostA")
		}
		sc.mu.Lock()
		curSSH := sc.sshClient
		curClient := sc.client
		_, hasA := sc.hostRefs[h.hostA]
		_, hasB := sc.hostRefs[h.hostB]
		sc.mu.Unlock()

		if hasA {
			t.Fatal("deleted hostA still in sc.hostRefs")
		}
		if !hasB {
			t.Fatal("peer hostB should still be in sc.hostRefs")
		}
		if curSSH == h.sshA {
			t.Fatalf("sharedConn retained deleted hostA's SSH client after zero-row commit")
		}
		if curClient == nil || curClient.Closed() {
			t.Fatalf("expected peer hostB to have a live reconnected client over B's SSH")
		}
		// Closing deleted hostA's SSH must not break peer hostB's live client.
		_ = h.sshA.Close()
		if _, err := curClient.Health(ctx); err != nil {
			t.Fatalf("peer hostB's client broke when hostA's SSH closed: %v", err)
		}
	})
}
