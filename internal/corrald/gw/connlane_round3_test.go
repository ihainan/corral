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

func round3Dist(ver string, rel int64, mf proto.Manifest) *Dist {
	bin := []byte("#!/bin/sh\nexit 0\n")
	sum := sha256.Sum256(bin)
	h, _ := proto.ManifestSHA256(mf)
	return &Dist{
		Version:      ver,
		Release:      rel,
		Manifest:     mf,
		ManifestHash: h,
		Binaries: map[string]*ArchBinary{
			"amd64": {Arch: "amd64", Path: "", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(bin))},
		},
	}
}

// Finding 1: After a host is deleted during an install upload, the install must
// not start the remote component or register the deleted host in hostConn/conns.
func TestConnLane_R3_01_InstallAfterHostDeletedDoesNotServeOrAttach(t *testing.T) {
	beforeStartGate := newTestGate()
	t.Cleanup(beforeStartGate.Release)

	var installed atomic.Bool
	var h *connLaneHarness
	h = newConnLaneHarness(t, "r3-01", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
		binFile := filepath.Join(t.TempDir(), "corrald-bin")
		binData := []byte("#!/bin/sh\nexit 0\n")
		if err := os.WriteFile(binFile, binData, 0o755); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(binData)
		dist := round3Dist("0.3.2", 2000, proto.DefaultManifest())
		dist.Binaries["amd64"] = &ArchBinary{Arch: "amd64", Path: binFile, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binData))}
		cfg.Dist = dist
		cfg.BeforeInstallStart = func(hostID int64, _ string) {
			if hostID == ch.hostA {
				beforeStartGate.EnterOnceAndWait()
			}
		}
		cfg.ProbeOverride = func(context.Context, *ssh.Client) (*HostProbe, error) {
			hasSym := installed.Load()
			var vers []string
			curTarget := ""
			if hasSym {
				vers = []string{"corrald-0.3.2-2000"}
				curTarget = "corrald-0.3.2-2000/corrald"
			}
			return &HostProbe{
				OS: "Linux", Machine: "x86_64", Arch: "amd64", UID: strconv.Itoa(os.Getuid()),
				Home: ch.home, HomeWritable: true, FreeKB: 100000, MachineID: ch.mid,
				HasSymlink: hasSym, CurrentTarget: curTarget, Versions: vers,
				LibDir: ch.libDir, CurrentBin: filepath.Join(ch.libDir, "corrald"),
				StateDir: ch.stateDir, FailedJSON: filepath.Join(ch.stateDir, "failed.json"), SocketPath: ch.daemon.sockPath,
			}, nil
		}
	})
	h.onExec = func(cmd string) (bool, string, uint32) {
		if strings.Contains(cmd, "install") {
			installed.Store(true)
			return true, "result=ok\ninstalled=" + filepath.Join(h.libDir, "corrald-0.3.2-2000/corrald") + "\n", 0
		}
		if strings.Contains(cmd, "selftest") {
			return true, "result=ok\n", 0
		}
		return false, "", 0
	}

	ctx := context.Background()
	// Reset hostA to off so StartInstall is allowed.
	if err := h.store.CorraldResetHosts(ctx, []int64{h.hostA}, ""); err != nil {
		t.Fatal(err)
	}
	dist := h.mgr.Dist()
	if _, err := h.mgr.StartInstall(ctx, h.userA, h.hostA, "acct-u1", dist.ManifestHash, false); err != nil {
		t.Fatalf("StartInstall: %v", err)
	}

	beforeStartGate.WaitEntered(t, "BeforeInstallStart")
	// Simulate DELETE /api/hosts/{id} completing while install was uploading:
	// DB row deleted + post-delete detach runs before install enters the lane.
	if err := h.store.DeleteHost(ctx, h.userA, h.hostA); err != nil {
		t.Fatalf("DeleteHost: %v", err)
	}
	h.sshProv.DeleteHost(h.hostA)
	h.mgr.DetachHostAccount(h.hostA, h.fp, h.sshUser)

	beforeStartGate.Release()

	waitCond(t, 5*time.Second, "install op exits", func() bool {
		return !h.mgr.hasRunningOp(h.hostA, accountKey{Fingerprint: h.fp, Username: h.sshUser})
	})

	_, serves := h.counts()
	if serves != 0 {
		t.Fatalf("deleted host install ran remote serve %d times, want 0", serves)
	}
	if h.mgr.SharedConnCount() != 0 {
		t.Fatalf("deleted host remained registered in SharedConnCount=%d, want 0", h.mgr.SharedConnCount())
	}
	if h.mgr.sharedConnForHost(h.hostA, "", "") != nil {
		t.Fatal("deleted host remained in hostConn")
	}
}

// Finding 2: Second detach after store.DeleteHost must also call daemon.forget
// when a queued attach re-registered the host between DeleteHostCleanup and DeleteHost.
func TestConnLane_R3_02_PostDeleteDetachForgetsRemoteClient(t *testing.T) {
	h := newConnLaneHarness(t, "r3-02", true, "0.3.2", 2000, proto.DefaultManifest(), nil)
	ctx := context.Background()

	// Track active clients on fake daemon just like real corrald clients.json.
	var cmu sync.Mutex
	clients := make(map[string]struct{})
	h.daemon.mu.Lock()
	h.daemon.onHelloParams = func(p proto.HelloParams) {
		if p.Client.HostID != "" {
			cmu.Lock()
			clients[p.Client.CorralUser+":"+p.Client.HostID] = struct{}{}
			h.daemon.mu.Lock()
			h.daemon.remainingClients = len(clients)
			h.daemon.mu.Unlock()
			cmu.Unlock()
		}
	}
	h.daemon.onForget = func(p proto.ForgetParams) {
		cmu.Lock()
		delete(clients, p.CorralUser+":"+p.HostID)
		rem := len(clients)
		cmu.Unlock()
		h.daemon.mu.Lock()
		h.daemon.remainingClients = rem
		h.daemon.mu.Unlock()
	}
	h.daemon.mu.Unlock()

	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)

	// 1. DeleteHostCleanup for A (keep corrald) calls Forget(A).
	h.mgr.DeleteHostCleanup(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, false, nil)
	// 2. A queued attach for A arrives before DeleteHost and re-registers A via Hello(A).
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	// 3. store.DeleteHost succeeds and post-delete DetachHostAccount runs.
	if err := h.store.DeleteHost(ctx, h.userA, h.hostA); err != nil {
		t.Fatalf("DeleteHost(A): %v", err)
	}
	h.sshProv.DeleteHost(h.hostA)
	h.mgr.DetachHostAccount(h.hostA, h.fp, h.sshUser)

	cmu.Lock()
	_, aStillRegistered := clients["acct-u1:"+strconv.FormatInt(h.hostA, 10)]
	remCount := len(clients)
	cmu.Unlock()
	if aStillRegistered {
		t.Fatalf("deleted host A still registered on remote daemon after post-delete DetachHostAccount (clients=%d)", remCount)
	}
}

// Finding 3: A Retry waiting on SSH outside the lane must re-read paused state
// once inside the lane and never overwrite paused_users_json or restart a paused host.
func TestConnLane_R3_03_RetryDoesNotUndoPause(t *testing.T) {
	sshGate := newTestGate()
	t.Cleanup(sshGate.Release)

	h := newConnLaneHarness(t, "r3-03", false, "0.3.2", 2000, proto.DefaultManifest(), nil)
	ctx := context.Background()

	// Seed hostA as lost so BOTH Retry and Pause are allowed.
	if _, err := h.store.SetCorraldStateIfIdle(ctx, h.hostA, StateLost, StateRunning); err != nil {
		t.Fatal(err)
	}
	h.sshProv.mu.Lock()
	h.sshProv.onAcquire = func(_ context.Context, hostID int64) error {
		if hostID == h.hostA {
			sshGate.EnterOnceAndWait()
		}
		return nil
	}
	h.sshProv.mu.Unlock()

	if _, err := h.mgr.Retry(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	sshGate.WaitEntered(t, "Retry AcquireSSH")

	// Pause succeeds while Retry is waiting for SSH.
	if err := h.mgr.Pause(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
		t.Fatalf("Pause during Retry: %v", err)
	}
	sshGate.Release()

	waitCond(t, 5*time.Second, "Retry op exits", func() bool {
		return !h.mgr.hasRunningOp(h.hostA, accountKey{Fingerprint: h.fp, Username: h.sshUser})
	})

	ch, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ch.PausedUsers, h.userA) {
		t.Fatalf("Retry wiped paused_users (state=%s, paused=%v)", ch.State, ch.PausedUsers)
	}
	if h.mgr.SharedConnCount() != 0 {
		t.Fatalf("Retry attached a paused host: SharedConnCount=%d", h.mgr.SharedConnCount())
	}
}

// Finding 4: Rapid admin disable -> re-enable while an attach reuses an isolated
// sharedConn must not let the cancelled attach republish the old sc or let the
// obsolete disable worker close the newly published conn.
func TestConnLane_R3_04_StaleAdminDisableDoesNotCloseRepublishedConn(t *testing.T) {
	attachHelloGate := newTestGate()
	disableGate := newTestGate()
	t.Cleanup(attachHelloGate.Release)
	t.Cleanup(disableGate.Release)

	var blockSecondAttach atomic.Bool
	h := newConnLaneHarness(t, "r3-04", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
		cfg.AfterAttachHello = func(hostID int64) {
			if hostID == ch.hostA && blockSecondAttach.Load() {
				attachHelloGate.EnterOnceAndWait()
			}
		}
		cfg.BeforeAdminDisableCheck = func(hostID int64) {
			if hostID == ch.hostA {
				disableGate.EnterOnceAndWait()
			}
		}
	})
	ctx := context.Background()

	// Make the connection isolated (no instance token) so a second attach looks up
	// the same isolated connKey and reuses the same *sharedConn pointer.
	h.daemon.mu.Lock()
	h.daemon.instanceToken = ""
	h.daemon.mu.Unlock()

	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	if h.mgr.SharedConnCount() != 1 {
		t.Fatalf("expected 1 isolated conn, got %d", h.mgr.SharedConnCount())
	}

	// Start a second attach that pauses in AfterAttachHello holding the same sc pointer.
	blockSecondAttach.Store(true)
	attachDone := make(chan struct{})
	go func() {
		defer close(attachDone)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	}()
	attachHelloGate.WaitEntered(t, "second attach AfterAttachHello")

	// Rapid admin disable -> re-enable while the obsolete disable worker pauses in BeforeAdminDisableCheck.
	h.mgr.SetAdminDisabled(ctx, true)
	disableGate.WaitEntered(t, "BeforeAdminDisableCheck")
	h.mgr.SetAdminDisabled(ctx, false)

	// Unblock the cancelled second attach: it must NOT republish the cancelled client onto the old sc.
	attachHelloGate.Release()
	waitChan(t, attachDone, "second attach return")

	// Wait for the obsolete disable worker to finish, and verify a live post-re-enable
	// attach stays alive and unclosed!
	blockSecondAttach.Store(false)
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, "", "")
	if sc == nil {
		t.Fatal("expected live sharedConn after post-re-enable attach")
	}
	sc.mu.Lock()
	liveCl := sc.client
	sc.mu.Unlock()

	disableGate.Release()
	// Sync through the lane so the obsolete disable worker's defer has executed.
	h.mgr.DetachHostAccount(999999, h.fp, h.sshUser)

	if liveCl == nil || liveCl.Closed() {
		t.Fatal("stale admin disable worker closed the newly published live client")
	}
	select {
	case <-sc.stopCh:
		t.Fatal("stale admin disable worker closed stopCh of the newly published sharedConn")
	default:
	}
}

// Finding 5: Pausing or deleting one host on a shared connection must not cancel
// recovery needed by the remaining peer host on that connection.
func TestConnLane_R3_05_PauseOrDeleteOnePeerPreservesOtherPeersRecovery(t *testing.T) {
	for _, action := range []string{"pause", "delete"} {
		t.Run(action, func(t *testing.T) {
			recDone := make(chan struct{}, 1)
			h := newConnLaneHarness(t, "r3-05-"+action, true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
				cfg.RestartBackoffs = []time.Duration{150 * time.Millisecond}
				cfg.BeforeRecoveryDefer = func(_, _ string) {
					select {
					case recDone <- struct{}{}:
					default:
					}
				}
			})
			ctx := context.Background()
			h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
			h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)

			// Drop shared connection; recovery enters backoff sleep.
			h.daemon.DropAllClients()
			waitCond(t, 5*time.Second, "both hosts enter lost", func() bool {
				chA, _ := h.store.CorraldHostByID(ctx, h.hostA)
				chB, _ := h.store.CorraldHostByID(ctx, h.hostB)
				return chA != nil && chB != nil && chA.State == StateLost && chB.State == StateLost
			})

			if action == "pause" {
				if err := h.mgr.Pause(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
					t.Fatalf("Pause(A): %v", err)
				}
			} else {
				h.mgr.DeleteHostCleanup(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, false, nil)
				_ = h.store.DeleteHost(ctx, h.userA, h.hostA)
				h.mgr.DetachHostAccount(h.hostA, h.fp, h.sshUser)
			}

			// Peer B must still recover automatically!
			select {
			case <-recDone:
			case <-time.After(3 * time.Second):
				chB, _ := h.store.CorraldHostByID(ctx, h.hostB)
				t.Fatalf("peer B recovery was cancelled by %s(A); B state=%s", action, chB.State)
			}
			waitCond(t, 3*time.Second, "peer B returns to running", func() bool {
				chB, _ := h.store.CorraldHostByID(ctx, h.hostB)
				return chB != nil && chB.State == StateRunning
			})
		})
	}
}

// Finding 6: A failed attach (probe error) or a paused peer's attach must not
// terminate an active recovery for a connection that still needs recovery.
func TestConnLane_R3_06_UnsuccessfulOrPausedAttachPreservesRecovery(t *testing.T) {
	t.Run("probe_error_attach", func(t *testing.T) {
		recDone := make(chan struct{}, 1)
		var failNextProbe atomic.Bool
		h := newConnLaneHarness(t, "r3-06-probe", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
			cfg.RestartBackoffs = []time.Duration{150 * time.Millisecond}
			origProbe := cfg.ProbeOverride
			cfg.ProbeOverride = func(ctx context.Context, c *ssh.Client) (*HostProbe, error) {
				if failNextProbe.CompareAndSwap(true, false) {
					return nil, errors.New("transient ssh probe error")
				}
				return origProbe(ctx, c)
			}
			cfg.BeforeRecoveryDefer = func(_, _ string) {
				select {
				case recDone <- struct{}{}:
				default:
				}
			}
		})
		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		h.daemon.DropAllClients()
		waitCond(t, 5*time.Second, "hostA lost", func() bool {
			ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
			return ch != nil && ch.State == StateLost
		})

		// Unsuccessful attach fails probe while recovery is sleeping.
		failNextProbe.Store(true)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)

		select {
		case <-recDone:
		case <-time.After(3 * time.Second):
			ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
			t.Fatalf("failed attach killed recovery; hostA state=%s", ch.State)
		}
	})

	t.Run("paused_peer_attach", func(t *testing.T) {
		recDone := make(chan struct{}, 1)
		h := newConnLaneHarness(t, "r3-06-paused", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.RestartBackoffs = []time.Duration{150 * time.Millisecond}
			cfg.BeforeRecoveryDefer = func(_, _ string) {
				select {
				case recDone <- struct{}{}:
				default:
				}
			}
		})
		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		// Pause B first so B is paused on the same account.
		if _, err := h.store.SetCorraldUserPaused(ctx, h.hostB, h.userB, true); err != nil {
			t.Fatal(err)
		}
		h.daemon.DropAllClients()
		waitCond(t, 5*time.Second, "hostA lost", func() bool {
			ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
			return ch != nil && ch.State == StateLost
		})

		// Paused peer B opens a terminal -> exits at paused check, must NOT kill A's recovery.
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)

		select {
		case <-recDone:
		case <-time.After(3 * time.Second):
			ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
			t.Fatalf("paused peer attach killed hostA recovery; hostA state=%s", ch.State)
		}
	})
}

// Finding 7: Two isolated connections under the same account must have
// independent recoveries; B disconnecting must not cancel A's recovery.
func TestConnLane_R3_07_IsolatedConnsSameAccountRecoverIndependently(t *testing.T) {
	h := newConnLaneHarness(t, "r3-07", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.RestartBackoffs = []time.Duration{150 * time.Millisecond}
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
	scB := h.mgr.sharedConnForHost(h.hostB, "", "")
	scA.mu.Lock()
	clA := scA.client
	scA.mu.Unlock()
	scB.mu.Lock()
	clB := scB.client
	scB.mu.Unlock()

	// Drop A first (enters recovery sleep), then drop B (must not cancel A's recovery).
	_ = clA.Close()
	waitCond(t, 5*time.Second, "hostA lost", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		return ch != nil && ch.State == StateLost
	})
	_ = clB.Close()
	waitCond(t, 5*time.Second, "hostB lost", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostB)
		return ch != nil && ch.State == StateLost
	})

	waitCond(t, 5*time.Second, "both isolated hosts recover to running", func() bool {
		chA, _ := h.store.CorraldHostByID(ctx, h.hostA)
		chB, _ := h.store.CorraldHostByID(ctx, h.hostB)
		return chA != nil && chB != nil && chA.State == StateRunning && chB.State == StateRunning
	})
}

// Finding 8: A failed install on unconnected peer B (same account) must not
// swallow an unexpected disconnect of already-connected host A.
func TestConnLane_R3_08_PeerInstallFailureDoesNotSwallowConnectedHostDisconnect(t *testing.T) {
	bSSHGate := newTestGate()
	t.Cleanup(bSSHGate.Release)

	h := newConnLaneHarness(t, "r3-08", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.RestartBackoffs = []time.Duration{20 * time.Millisecond}
	})
	ctx := context.Background()

	// Connect hostA; reset hostB to off so B can StartInstall.
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	if err := h.store.CorraldResetHosts(ctx, []int64{h.hostB}, ""); err != nil {
		t.Fatal(err)
	}

	h.sshProv.mu.Lock()
	h.sshProv.onAcquire = func(_ context.Context, hostID int64) error {
		if hostID == h.hostB {
			bSSHGate.EnterOnceAndWait()
			return errors.New("ssh unreachable for B")
		}
		return nil
	}
	h.sshProv.mu.Unlock()

	if _, err := h.mgr.StartInstall(ctx, h.userB, h.hostB, "acct-u2", h.mgr.Dist().ManifestHash, false); err != nil {
		t.Fatalf("StartInstall(B): %v", err)
	}
	bSSHGate.WaitEntered(t, "B AcquireSSH")

	// While B holds opsByAcct waiting on SSH, A's client drops unexpectedly.
	scA := h.mgr.sharedConnForHost(h.hostA, "", "")
	scA.mu.Lock()
	oldCl := scA.client
	scA.mu.Unlock()
	h.daemon.DropAllClients()
	h.waitDisconnectReturn(t, oldCl, "A disconnect during B install")

	// B's SSH fails and install exits.
	bSSHGate.Release()
	waitCond(t, 5*time.Second, "B install exits", func() bool {
		return !h.mgr.hasRunningOp(h.hostB, accountKey{Fingerprint: h.fp, Username: h.sshUser})
	})

	// A must recover with a live client!
	waitCond(t, 5*time.Second, "hostA recovered after B install failed", func() bool {
		scA.mu.Lock()
		defer scA.mu.Unlock()
		return scA.client != nil && scA.client != oldCl && !scA.client.Closed()
	})
}

// Finding 9: All three handover reconnect failure paths must leave exactly one
// party recovering the connection:
//
//	a) new Hello fails before old client closes;
//	b) reconnect times out waiting for the lane;
//	c) daemon.reconnect is dropped on event queue overflow.
func TestConnLane_R3_09_HandoverReconnectFailuresAlwaysRecovered(t *testing.T) {
	t.Run("hello_fails_before_old_client_closes", func(t *testing.T) {
		helloFailed := make(chan struct{}, 1)
		h := newConnLaneHarness(t, "r3-09a", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.RestartBackoffs = []time.Duration{20 * time.Millisecond}
		})
		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		sc := h.mgr.sharedConnForHost(h.hostA, "", "")
		sc.mu.Lock()
		oldCl := sc.client
		sc.mu.Unlock()

		var failOnce atomic.Bool
		failOnce.Store(true)
		h.daemon.mu.Lock()
		h.daemon.onHello = func(_ string, _ int64, _ int) error {
			if failOnce.CompareAndSwap(true, false) {
				select {
				case helloFailed <- struct{}{}:
				default:
				}
				return errors.New("v2 hello failed before old closed")
			}
			return nil
		}
		h.daemon.mu.Unlock()

		// Send EventDaemonReconnect WITHOUT closing the old connection yet.
		h.daemon.SendEventToAll(proto.Event{Event: proto.EventDaemonReconnect, Epoch: "ep-ho", Seq: 5}, false)
		waitChan(t, helloFailed, "reconnect Hello failure")
		// Wait until reconnect job releases the lane, then close the old client.
		h.mgr.DetachHostAccount(999999, h.fp, h.sshUser)
		h.daemon.DropAllClients()

		waitCond(t, 5*time.Second, "connection recovered after Hello failed before old close", func() bool {
			sc.mu.Lock()
			defer sc.mu.Unlock()
			return sc.client != nil && sc.client != oldCl && !sc.client.Closed()
		})
	})

	t.Run("lane_wait_timeout", func(t *testing.T) {
		holdLane := newTestGate()
		t.Cleanup(holdLane.Release)

		h := newConnLaneHarness(t, "r3-09b", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.RestartBackoffs = []time.Duration{20 * time.Millisecond}
		})
		h.mgr.reconnectTimeout = 60 * time.Millisecond
		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		sc := h.mgr.sharedConnForHost(h.hostA, "", "")
		sc.mu.Lock()
		oldCl := sc.client
		sc.mu.Unlock()

		// Hold the lane longer than reconnectTimeout while EventDaemonReconnect arrives and old closes.
		holderDone := make(chan struct{})
		go func() {
			defer close(holderDone)
			_ = h.mgr.withLane(ctx, sc.key.account(), laneJobOp, func(_ context.Context, _ *laneEffects) error {
				holdLane.EnterAndWait()
				return nil
			})
		}()
		holdLane.WaitEntered(t, "lane holder")

		h.daemon.SendEventToAll(proto.Event{Event: proto.EventDaemonReconnect, Epoch: "ep-to", Seq: 6}, true)
		waitChan(t, h.laneWaitCh, "reconnect queued on lane")
		// Wait past reconnectTimeout (60ms) so reconnect gives up waiting for the lane.
		time.Sleep(100 * time.Millisecond)
		holdLane.Release()
		waitChan(t, holderDone, "lane holder release")

		waitCond(t, 5*time.Second, "connection recovered after reconnect lane timeout", func() bool {
			sc.mu.Lock()
			defer sc.mu.Unlock()
			return sc.client != nil && sc.client != oldCl && !sc.client.Closed()
		})
	})

	t.Run("event_queue_overflow", func(t *testing.T) {
		evGate := newTestGate()
		t.Cleanup(evGate.Release)

		h := newConnLaneHarness(t, "r3-09c", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.RestartBackoffs = []time.Duration{20 * time.Millisecond}
			cfg.OnEvent = func(_, _ string, ev proto.Event) {
				if ev.Event == "test.block" {
					evGate.EnterOnceAndWait()
				}
			}
		})
		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		sc := h.mgr.sharedConnForHost(h.hostA, "", "")
		sc.mu.Lock()
		oldCl := sc.client
		sc.mu.Unlock()

		// Block eventLoop on first event, fill the 256-slot eventQ, then send EventDaemonReconnect + close.
		h.daemon.SendEventToAll(proto.Event{Event: "test.block", Epoch: "ep-ov", Seq: 1}, false)
		evGate.WaitEntered(t, "eventLoop blocked")
		for i := 0; i < 300; i++ {
			h.daemon.SendEventToAll(proto.Event{Event: "test.fill", Epoch: "ep-ov", Seq: uint64(i + 2)}, false)
		}
		h.daemon.SendEventToAll(proto.Event{Event: proto.EventDaemonReconnect, Epoch: "ep-ov", Seq: 400}, true)
		waitCond(t, 5*time.Second, "event queue dropped events", func() bool {
			return oldCl.DroppedEvents() > 0 && oldCl.Closed()
		})
		evGate.Release()

		waitCond(t, 5*time.Second, "connection recovered after event queue overflow dropped reconnect", func() bool {
			sc.mu.Lock()
			defer sc.mu.Unlock()
			return sc.client != nil && sc.client != oldCl && !sc.client.Closed()
		})
	})
}

// Finding 10: A recovery cancelled during peer B verification must not treat
// context.Canceled as a mismatch (must not detach B / write stopped) and must
// not publish an unsubscribed client.
func TestConnLane_R3_10_CancelledRecoveryDoesNotDropPeerOrPublishClient(t *testing.T) {
	verifyBGate := newTestGate()
	t.Cleanup(verifyBGate.Release)

	h := newConnLaneHarness(t, "r3-10", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.RestartBackoffs = []time.Duration{10 * time.Millisecond}
	})
	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)

	// Block AcquireSSH for peer B during recovery's reconnectSharedConnLocked.
	h.sshProv.mu.Lock()
	h.sshProv.onAcquire = func(acqCtx context.Context, hostID int64) error {
		if hostID == h.hostB {
			if !verifyBGate.EnterAndWaitCtx(acqCtx) {
				return acqCtx.Err()
			}
		}
		return nil
	}
	h.sshProv.mu.Unlock()

	h.daemon.DropAllClients()
	verifyBGate.WaitEntered(t, "recovery verifying peer B")

	// Cancel recovery while it is blocked in B's AcquireSSH by attaching A (or cancelling lane work).
	attachDone := make(chan struct{})
	go func() {
		defer close(attachDone)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	}()
	// Wait until attach finishes (which cancelled recovery, got the lane, and re-attached).
	verifyBGate.Release()
	waitChan(t, attachDone, "attach A completes")

	// B must NOT have been written to StateStopped or dropped from the shared connection!
	chB, err := h.store.CorraldHostByID(ctx, h.hostB)
	if err != nil {
		t.Fatal(err)
	}
	if chB.State == StateStopped {
		t.Fatalf("cancelled recovery wrongly wrote peer B to StateStopped")
	}
	if h.mgr.sharedConnForHost(h.hostB, "", "") == nil {
		t.Fatal("cancelled recovery wrongly detached peer B from sharedConn")
	}
}

// Finding 11: Cancel delivered during disconnect Step 0 (while writing crash count)
// must stop rollback before any remote stop/serve.
func TestConnLane_R3_11_CancelDuringStep0StopsRollbackBeforeRemoteStop(t *testing.T) {
	crashCountGate := newTestGate()
	t.Cleanup(crashCountGate.Release)

	h := newConnLaneHarness(t, "r3-11", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.AfterDisconnectCrashCount = func(_, _ string) {
			crashCountGate.EnterOnceAndWait()
		}
	})
	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, "", "")
	h.armCrashWindow(sc, 1) // next crash reaches threshold=2 -> rollback
	h.resetCounts()

	h.daemon.DropAllClients()
	crashCountGate.WaitEntered(t, "AfterDisconnectCrashCount")

	// Pause arrives while Step 0 holds the lane before rollback starts.
	pauseDone := make(chan error, 1)
	go func() {
		pauseDone <- h.mgr.Pause(ctx, h.userA, h.hostA, "acct-u1")
	}()
	waitChan(t, h.laneWaitCh, "Pause queued on lane")
	crashCountGate.Release()

	if err := <-pauseDone; err != nil {
		t.Fatalf("Pause: %v", err)
	}
	stops, serves := h.counts()
	if stops != 0 || serves != 0 {
		t.Fatalf("rollback cancelled during Step 0 still ran remote stop=%d serve=%d, want 0/0", stops, serves)
	}
}

// Finding 12: A rollback that ends by its own timeout (e.g. serve returns busy
// past rollbackTimeout, NOT cancelled by lifecycle) must hand off to normal recovery.
func TestConnLane_R3_12_RollbackOwnTimeoutFallsBackToNormalRecovery(t *testing.T) {
	var serveBusy atomic.Bool
	serveBusy.Store(true)

	h := newConnLaneHarness(t, "r3-12", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.RestartBackoffs = []time.Duration{20 * time.Millisecond}
	})
	h.mgr.busyRetry = BusyRetryPolicy{Interval: 15 * time.Millisecond, MaxRetries: 20}
	h.mgr.rollbackTimeout = 80 * time.Millisecond
	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, "", "")
	h.armCrashWindow(sc, 1)

	h.onExec = func(cmd string) (bool, string, uint32) {
		if strings.Contains(cmd, " serve ") && serveBusy.Load() {
			return true, "error=busy\ndetail=lock held\n", 1
		}
		return false, "", 0
	}

	// Trigger rollback: stop succeeds, serve keeps returning busy until rollbackTimeout (80ms) expires.
	sc.mu.Lock()
	oldCl := sc.client
	sc.mu.Unlock()
	h.daemon.DropAllClients()

	// Wait for rollback timeout to finish (at least one stop happened and serve returned busy).
	waitCond(t, 5*time.Second, "rollback stopped daemon and timed out on busy", func() bool {
		stops, _ := h.counts()
		return stops >= 1
	})
	// Release the busy lock so normal recovery can succeed once rollback hands off to it.
	time.Sleep(110 * time.Millisecond)
	serveBusy.Store(false)

	waitCond(t, 5*time.Second, "normal recovery took over after rollback timeout", func() bool {
		ch, _ := h.store.CorraldHostByID(ctx, h.hostA)
		sc.mu.Lock()
		live := sc.client != nil && sc.client != oldCl && !sc.client.Closed()
		sc.mu.Unlock()
		return live && ch != nil && ch.State == StateRunning
	})
}

// Finding 13: A real crash of the newly hot-updated client happening after the
// update releases the lane but before clearRunningOp must still be counted once
// towards the post-update crash window so the second crash triggers rollback.
func TestConnLane_R3_13_CrashRightAfterHotUpdateStillCountedTowardsRollback(t *testing.T) {
	beforeClearGate := newTestGate()
	t.Cleanup(beforeClearGate.Release)

	binFile := filepath.Join(t.TempDir(), "corrald-v2")
	binData := []byte("#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(binFile, binData, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(binData)

	h := newConnLaneHarness(t, "r3-13", false, "0.3.1", 1000, proto.DefaultManifest(), func(cfg *ManagerConfig, ch *connLaneHarness) {
		cfg.Dist = round3Dist("0.3.1", 1000, proto.DefaultManifest())
		cfg.RestartBackoffs = []time.Duration{20 * time.Millisecond}
		cfg.BeforeClearRunningOp = func(hostID int64, _ string) {
			if hostID == ch.hostA {
				beforeClearGate.EnterOnceAndWait()
			}
		}
	})
	h.onExec = func(cmd string) (bool, string, uint32) {
		if strings.Contains(cmd, "install") {
			return true, "result=ok\ninstalled=" + filepath.Join(h.libDir, "corrald-0.3.2-2000/corrald") + "\n", 0
		}
		if strings.Contains(cmd, "selftest") {
			return true, "result=ok\n", 0
		}
		return false, "", 0
	}
	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)

	// Upgrade dist to v0.3.2 and launch hot update.
	distV2 := round3Dist("0.3.2", 2000, proto.DefaultManifest())
	distV2.Binaries["amd64"] = &ArchBinary{Arch: "amd64", Path: binFile, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binData))}
	h.mgr.SetDist(distV2)

	if _, err := h.mgr.StartUpdate(ctx, h.userA, h.hostA, "acct-u1", distV2.ManifestHash, false); err != nil {
		t.Fatalf("StartUpdate: %v", err)
	}
	beforeClearGate.WaitEntered(t, "BeforeClearRunningOp")

	// Update has installed new v0.3.2 client, armed crash window, and released the lane,
	// but has NOT called clearRunningOp yet. Now crash #1 happens!
	sc := h.mgr.sharedConnForHost(h.hostA, "", "")
	sc.mu.Lock()
	v2Client := sc.client
	sc.mu.Unlock()
	h.daemon.DropAllClients()
	h.waitDisconnectReturn(t, v2Client, "crash #1 while update op still clearing")

	// Now let clearRunningOp + checkConnAfterOp run.
	beforeClearGate.Release()

	// Wait for recovery to bring v2 back up.
	waitCond(t, 5*time.Second, "v2 recovered after crash #1", func() bool {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		return sc.client != nil && sc.client != v2Client && !sc.client.Closed()
	})
	sc.mu.Lock()
	crashCountAfterFirst := sc.updateCrashCount
	sc.mu.Unlock()
	if crashCountAfterFirst < 1 {
		t.Fatalf("crash #1 right after update was dropped: updateCrashCount=%d, want >= 1", crashCountAfterFirst)
	}
}

// Finding 14: OnHostDisconnected callback calling DetachHost synchronously during
// reconnect must not deadlock on the account lane.
func TestConnLane_R3_14_DisconnectCallbackCallingDetachHostDoesNotDeadlock(t *testing.T) {
	h := newConnLaneHarness(t, "r3-14", false, "0.3.2", 2000, proto.DefaultManifest(), nil)
	ctx := context.Background()

	detached := make(chan struct{}, 1)
	var called atomic.Bool
	h.mgr.SetAgentStatusCallbacks(nil, func(refs []HostUserRef) {
		if called.CompareAndSwap(false, true) && len(refs) > 0 {
			h.mgr.DetachHost(refs[0].HostID)
			detached <- struct{}{}
		}
	}, nil)

	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	h.daemon.SendEventToAll(proto.Event{Event: proto.EventDaemonReconnect, Epoch: "ep-r14", Seq: 2}, true)

	select {
	case <-detached:
	case <-time.After(4 * time.Second):
		t.Fatal("deadlock: OnHostDisconnected calling DetachHost synchronously hung inside lane")
	}
}

// Finding 15:
//
//	a) A stale deferred disconnect callback must not fire if the host is already
//	   served by a newer connection.
//	b) Peer verification failure during reconnect must fire at most one disconnect
//	   callback per detached host, not two.
func TestConnLane_R3_15_DeferredDisconnectIdentityAndNoDuplicate(t *testing.T) {
	t.Run("stale_disconnect_suppressed_by_newer_attach", func(t *testing.T) {
		flushGate := newTestGate()
		t.Cleanup(flushGate.Release)

		var discCalls atomic.Int32
		h := newConnLaneHarness(t, "r3-15a", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.BeforeLaneEffectsFlush = func(_, _ string) {
				flushGate.EnterOnceAndWait()
			}
		})
		ctx := context.Background()
		h.mgr.SetAgentStatusCallbacks(nil, func(refs []HostUserRef) {
			for _, r := range refs {
				if r.HostID == h.hostA {
					discCalls.Add(1)
				}
			}
		}, nil)

		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)

		pauseDone := make(chan error, 1)
		go func() {
			pauseDone <- h.mgr.Pause(ctx, h.userA, h.hostA, "acct-u1")
		}()
		flushGate.WaitEntered(t, "BeforeLaneEffectsFlush")

		// Pause has already released the lane; immediately Resume A before Pause's
		// deferred OnHostDisconnected runs.
		if err := h.mgr.Resume(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
			t.Fatalf("Resume(A): %v", err)
		}
		flushGate.Release()
		if err := <-pauseDone; err != nil {
			t.Fatalf("Pause(A): %v", err)
		}

		if got := discCalls.Load(); got != 0 {
			t.Fatalf("stale deferred disconnect callback fired %d times after host A re-attached, want 0", got)
		}
	})

	t.Run("peer_verify_failure_emits_single_disconnect", func(t *testing.T) {
		var bDiscCalls atomic.Int32
		h := newConnLaneHarness(t, "r3-15b", true, "0.3.2", 2000, proto.DefaultManifest(), nil)
		ctx := context.Background()
		h.mgr.SetAgentStatusCallbacks(nil, func(refs []HostUserRef) {
			for _, r := range refs {
				if r.HostID == h.hostB {
					bDiscCalls.Add(1)
				}
			}
		}, nil)

		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)
		bDiscCalls.Store(0)

		// Fail AcquireSSH for peer B during reconnect so B is detached.
		h.sshProv.mu.Lock()
		h.sshProv.onAcquire = func(_ context.Context, hostID int64) error {
			if hostID == h.hostB {
				return errors.New("peer B unreachable")
			}
			return nil
		}
		h.sshProv.mu.Unlock()

		sc := h.mgr.sharedConnForHost(h.hostA, "", "")
		if err := h.mgr.reconnectSharedConn(ctx, sc, nil, nil); err != nil {
			t.Fatalf("reconnectSharedConn: %v", err)
		}

		if got := bDiscCalls.Load(); got != 1 {
			t.Fatalf("peer B received %d disconnect callbacks on verify failure, want 1", got)
		}
	})
}

// Finding 16: If the daemon upgrades from V2 to V3 while StartUpdateWithBase's
// live manifest consent waits for the lane, the stale V2 consent must not
// overwrite the V3 row in the database.
func TestConnLane_R3_16_StaleLiveConsentDoesNotOverwriteNewerVersion(t *testing.T) {
	laneGate := newTestGate()
	t.Cleanup(laneGate.Release)

	mfV1 := proto.DefaultManifest()
	mfV2 := proto.DefaultManifest()
	mfV2.Actions = append(mfV2.Actions, "answer_card") // high-risk growth -> requires consent
	mfV3 := proto.DefaultManifest()
	mfV3.Actions = append(mfV3.Actions, "answer_card")
	mfV3.Reads = append(mfV3.Reads, "codex_logs")

	h := newConnLaneHarness(t, "r3-16", false, "0.3.2", 2000, mfV2, func(cfg *ManagerConfig, _ *connLaneHarness) {
		// Base consented row is V1; dist is V2.
		cfg.Dist = round3Dist("0.3.2", 2000, mfV2)
	})
	ctx := context.Background()
	// Ensure stored row is V1 consented manifest.
	mfV1Bytes, _ := proto.MarshalManifest(mfV1)
	if err := h.store.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: h.hostA, State: StateRunning, BoundFingerprint: h.fp, BoundUsername: h.sshUser,
		BoundGateway: "gw-lane-test", ManifestJSON: string(mfV1Bytes), Version: "0.3.1", Release: 1000,
		MachineID: h.mid, SocketPath: h.daemon.sockPath,
	}); err != nil {
		t.Fatal(err)
	}
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, "", "")

	// Hold the lane so StartUpdateWithBase reads V2's Hello before queueing on the lane.
	holderDone := make(chan struct{})
	go func() {
		defer close(holderDone)
		_ = h.mgr.withLane(ctx, sc.key.account(), laneJobReconnect, func(jobCtx context.Context, fx *laneEffects) error {
			laneGate.EnterAndWait()
			// While StartUpdateWithBase is queued, another gateway upgraded the daemon to V3
			// and our reconnect updates sc.hello and DB to V3.
			h.daemon.RotateInstance(t, "0.3.3", 3000, &mfV3)
			hello, err := h.mgr.reconnectSharedConnLocked(jobCtx, sc, nil, nil, 0, fx)
			if err == nil && hello != nil {
				h.mgr.reviewRunningManifestLocked(jobCtx, sc, hello, nil, fx)
			}
			return nil
		})
	}()
	laneGate.WaitEntered(t, "lane holder")

	v2Hash, _ := proto.ManifestSHA256(mfV2)
	v1Hash, _ := proto.ManifestSHA256(mfV1)
	updErrCh := make(chan error, 1)
	go func() {
		_, err := h.mgr.StartUpdateWithBase(ctx, h.userA, h.hostA, "acct-u1", v2Hash, v1Hash, false)
		updErrCh <- err
	}()
	waitChan(t, h.laneWaitCh, "StartUpdateWithBase queued on lane")
	laneGate.Release()
	waitChan(t, holderDone, "V3 reconnect finished")

	updErr := <-updErrCh
	ch, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Version != "0.3.3" || ch.Release != 3000 {
		t.Fatalf("stale V2 live consent overwrote V3 row: got version=%s release=%d (updErr=%v)", ch.Version, ch.Release, updErr)
	}
	if !errors.Is(updErr, ErrManifestChanged) {
		t.Fatalf("expected ErrManifestChanged for stale V2 consent against V3 daemon, got %v", updErr)
	}
}

// Findings 17 & 18: Close timeout bounds the entire Close (including policyMu wait),
// and work running after Close returns writes nothing more to the database.
func TestConnLane_R3_17_18_CloseBoundsPolicyMuAndBlocksPostCloseWrites(t *testing.T) {
	h := newConnLaneHarness(t, "r3-17", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.CloseTimeout = 80 * time.Millisecond
	})
	ctx := context.Background()

	// Hold policyMu.RLock while calling Close; Close must return within CloseTimeout.
	h.mgr.policyMu.RLock()
	releasePolicy := sync.OnceFunc(func() { h.mgr.policyMu.RUnlock() })
	t.Cleanup(releasePolicy)

	start := time.Now()
	h.mgr.Close()
	elapsed := time.Since(start)
	releasePolicy()

	if elapsed > 2*time.Second {
		t.Fatalf("Close took %v while policyMu.RLock was held, want bounded by CloseTimeout (80ms)", elapsed)
	}
	if h.mgr.baseCtx().Err() == nil {
		t.Fatal("expected Manager baseCtx to be cancelled immediately on Close")
	}

	// Post-Close DB mutation helpers must be no-ops.
	chBefore, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatal(err)
	}
	h.mgr.resetHostsOffForInstance(h.fp, h.sshUser, []int64{h.hostA}, "", "")
	chAfter, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatal(err)
	}
	if chAfter.State != chBefore.State {
		t.Fatalf("post-Close resetHostsOffForInstance mutated DB state from %s to %s", chBefore.State, chAfter.State)
	}
}
