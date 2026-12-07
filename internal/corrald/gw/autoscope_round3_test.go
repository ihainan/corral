package gw

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

// Round 3 Item A: Cold-start consent must NOT clear pendingColdStart before the
// update operation is claimed. When another operation is already running on the
// same account, StartUpdateWithBase returns store.ErrOpInProgress, preserves
// the pending item for Status/PendingScopeChanges, and retrying with the exact
// same target + base hashes succeeds once the account is idle (no new SSH probe).
func TestAutoScopeRound3_ItemA_ColdStartConsentKeepsPendingOnOpInProgress(t *testing.T) {
	home := t.TempDir()
	libDir := filepath.Join(home, ".local", "lib", "corral")
	stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", "0123456789ab")
	_ = os.MkdirAll(stateDir, 0o700)
	_ = os.MkdirAll(filepath.Join(libDir, "corrald-0.3.1-1000"), 0o700)
	_ = os.MkdirAll(filepath.Join(libDir, "corrald-0.3.3-3000"), 0o700)

	srv := testutil.StartSSHServer(t, "dev", "pass", home)
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{1}))
		}
	})
	sshClient, err := ssh.Dial("tcp", srv.Addr.String(), &ssh.ClientConfig{
		User: "dev", Auth: []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sshClient.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	alice, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	bob, _ := st.CreateUser(ctx, "bob", "Bob", "hash", "member")
	hA, _ := st.CreateHost(ctx, &store.Host{OwnerID: alice.ID, Name: "cold-a", Address: "127.0.0.1", Port: srv.Addr.Port, Username: "dev", Auth: "password"})
	hB, _ := st.CreateHost(ctx, &store.Host{OwnerID: bob.ID, Name: "cold-b", Address: "127.0.0.1", Port: srv.Addr.Port, Username: "dev", Auth: "password"})
	_ = st.RecordSSHVerified(ctx, hA.ID, "fp-cold-a", "dev")
	_ = st.RecordSSHVerified(ctx, hB.ID, "fp-cold-a", "dev")

	baseM := proto.DefaultManifest()
	baseJSON, _ := proto.MarshalManifest(baseM)
	baseHash, _ := proto.ManifestSHA256(baseM)

	r3HighM := proto.DefaultManifest()
	r3HighM.Writes = append(r3HighM.Writes, "external")
	r3HighHash, _ := proto.ManifestSHA256(r3HighM)
	r3HighJSON, _ := proto.MarshalManifest(r3HighM)

	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hA.ID, State: StateStopped, BoundFingerprint: "fp-cold-a", BoundUsername: "dev",
		BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
	})
	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hB.ID, State: StateStopped, BoundFingerprint: "fp-cold-a", BoundUsername: "dev",
		BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
	})

	var acquireCalled atomic.Int32
	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      &Dist{Version: "0.3.1", Release: 1000, Manifest: baseM, ManifestHash: baseHash},
		GatewayID: "gw-1",
		ProbeOverride: func(context.Context, *ssh.Client) (*HostProbe, error) {
			return &HostProbe{
				OS: "Linux", Arch: "amd64", UID: strconv.Itoa(os.Getuid()), Home: home, HomeWritable: true, FreeKB: 100000,
				MachineID: "0123456789ab", HasSymlink: true, CurrentTarget: "corrald-0.3.3-3000/corrald",
				Versions: []string{"corrald-0.3.1-1000", "corrald-0.3.3-3000"},
				LibDir:   libDir, CurrentBin: filepath.Join(libDir, "corrald"), StateDir: stateDir,
				FailedJSON: filepath.Join(stateDir, "failed.json"), SocketPath: filepath.Join(stateDir, "nonexistent.sock"),
			}, nil
		},
		ManifestOverride: func(_ context.Context, _ *ssh.Client, binPath string) (proto.Manifest, error) {
			if strings.Contains(binPath, "corrald-0.3.3-3000") {
				return r3HighM, nil
			}
			return baseM, nil
		},
		SSH: &stubSSHProvider{
			bindings: map[int64][2]string{
				hA.ID: {"dev", "fp-cold-a"},
				hB.ID: {"dev", "fp-cold-a"},
			},
			acquire: func(context.Context, int64, int64) (*ssh.Client, func(), string, string, error) {
				acquireCalled.Add(1)
				return nil, nil, "", "", ErrNotConnected
			},
		},
	})
	defer mgr.Close()

	// Build cold-start pending consent for Host A via OnHostConnected.
	mgr.OnHostConnected(ctx, alice.ID, hA.ID, "alice", "fp-cold-a", "dev", sshClient)
	pending := mgr.PendingScopeChanges(ctx, alice.ID)
	if len(pending) != 1 || pending[0].ManifestHash != r3HighHash || pending[0].BaseManifestHash != baseHash {
		t.Fatalf("expected cold-start pending for R3, got %+v", pending)
	}

	// Simulate an active operation running on the same account (peer Host B).
	peerRop := &runningOp{
		opID:   "peer-op-1",
		hostID: hB.ID,
		acct:   accountKey{Fingerprint: "fp-cold-a", Username: "dev"},
		kind:   OpUpdate,
		step:   "upload",
		done:   make(chan struct{}),
	}
	if err := mgr.registerRunningOp(peerRop); err != nil {
		t.Fatalf("register peer op: %v", err)
	}

	// 1. Submitting cold-start consent while account has an op running MUST return store.ErrOpInProgress.
	if _, err := mgr.StartUpdateWithBase(ctx, alice.ID, hA.ID, "alice", r3HighHash, baseHash, false); !errors.Is(err, store.ErrOpInProgress) {
		t.Fatalf("StartUpdateWithBase while account busy err = %v, want store.ErrOpInProgress", err)
	}

	// 2. Pending cold-start item MUST still be present in both PendingScopeChanges and Status.
	pendingAfter := mgr.PendingScopeChanges(ctx, alice.ID)
	if len(pendingAfter) != 1 || pendingAfter[0].ManifestHash != r3HighHash || pendingAfter[0].BaseManifestHash != baseHash || !reflect.DeepEqual(pendingAfter[0].Added, []string{"writes:external"}) {
		t.Fatalf("cold-start pending lost after op_in_progress: got %+v", pendingAfter)
	}
	statusAfter, err := mgr.Status(ctx, alice.ID, hA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if statusAfter.ScopeChange == nil || statusAfter.ScopeChange.ManifestHash != r3HighHash || statusAfter.ScopeChange.BaseManifestHash != baseHash {
		t.Fatalf("status scope_change lost after op_in_progress: got %+v", statusAfter.ScopeChange)
	}
	chAfterBusy, _ := st.CorraldHostByID(ctx, hA.ID)
	if chAfterBusy.ManifestJSON != string(baseJSON) {
		t.Fatalf("manifest_json mutated on op_in_progress: %s", chAfterBusy.ManifestJSON)
	}

	// 3. Finish the peer op; retrying with the exact SAME hash (no new SSH probe) MUST succeed!
	close(peerRop.done)
	mgr.clearRunningOp(peerRop)

	op, err := mgr.StartUpdateWithBase(ctx, alice.ID, hA.ID, "alice", r3HighHash, baseHash, false)
	if err != nil {
		t.Fatalf("retry StartUpdateWithBase after account idle err = %v, want nil", err)
	}
	if op == nil || op.ID == "" {
		t.Fatalf("expected claimed op view, got %+v", op)
	}
	// Pending item is now consumed once claimed.
	if got := mgr.getColdStartPending(hA.ID); got != nil {
		t.Fatalf("expected cold-start pending cleared after claim, got %+v", got)
	}
	_ = mgr.WaitOpsIdle(ctx)
	chAfterRetry, _ := st.CorraldHostByID(ctx, hA.ID)
	if chAfterRetry.ManifestJSON != string(r3HighJSON) {
		t.Fatalf("manifest_json after claimed retry = %s, want %s", chAfterRetry.ManifestJSON, r3HighJSON)
	}
	if acquireCalled.Load() == 0 {
		t.Fatal("expected update op to run after retry succeeded")
	}
}

// Round 3 Item B: A stale consent dialog/banner must be refused with
// ErrManifestChanged when another tab changed the host's stored consented
// manifest (even when target manifest_hash is unchanged), and both banner
// (PendingScopeChanges) and host-page (Status) expose base_manifest_hash.
func TestAutoScopeRound3_ItemB_BaseHashRejectsStaleConsent(t *testing.T) {
	t.Run("changed_consented_manifest_same_target_hash", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		ctx := context.Background()

		alice, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
		hA, _ := st.CreateHost(ctx, &store.Host{OwnerID: alice.ID, Name: "stale-a", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password"})
		_ = st.RecordSSHVerified(ctx, hA.ID, "fp-b1", "alice")

		baseM := proto.DefaultManifest()
		baseJSON, _ := proto.MarshalManifest(baseM)
		baseHash, _ := proto.ManifestSHA256(baseM)

		// Narrower manifest missing actions:pane-input (simulates another tab changing consented record).
		narrowerM := proto.DefaultManifest()
		narrowerM.Actions = []string{proto.ActionAnswerCard}
		narrowerJSON, _ := proto.MarshalManifest(narrowerM)
		narrowerHash, _ := proto.ManifestSHA256(narrowerM)

		targetM := proto.DefaultManifest()
		targetM.Writes = append(targetM.Writes, "extra-write")
		targetHash, _ := proto.ManifestSHA256(targetM)

		_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hA.ID, State: StateRunning, BoundFingerprint: "fp-b1", BoundUsername: "alice",
			BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
		})

		mgr := NewManager(ManagerConfig{
			Store:     st,
			Dist:      &Dist{Version: "0.3.2", Release: 2000, Manifest: targetM, ManifestHash: targetHash},
			GatewayID: "gw-1",
			SSH: &stubSSHProvider{
				bindings: map[int64][2]string{hA.ID: {"alice", "fp-b1"}},
				acquire: func(context.Context, int64, int64) (*ssh.Client, func(), string, string, error) {
					return nil, nil, "", "", ErrNotConnected
				},
			},
		})
		defer mgr.Close()

		// Tab 1 reads banner + host-page status while consented record is baseM.
		pending1 := mgr.PendingScopeChanges(ctx, alice.ID)
		if len(pending1) != 1 || pending1[0].ManifestHash != targetHash || pending1[0].BaseManifestHash != baseHash {
			t.Fatalf("tab1 pending = %+v, want target=%s base=%s", pending1, targetHash, baseHash)
		}
		status1, err := mgr.Status(ctx, alice.ID, hA.ID)
		if err != nil {
			t.Fatal(err)
		}
		if status1.ScopeChange == nil || status1.ScopeChange.ManifestHash != targetHash || status1.ScopeChange.BaseManifestHash != baseHash {
			t.Fatalf("tab1 status.ScopeChange = %+v, want target=%s base=%s", status1.ScopeChange, targetHash, baseHash)
		}

		// Another tab changes the host's stored consented record to narrowerM;
		// targetHash is STILL targetHash, but the delta now also includes actions:pane-input!
		_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hA.ID, State: StateRunning, BoundFingerprint: "fp-b1", BoundUsername: "alice",
			BoundGateway: "gw-1", ManifestJSON: string(narrowerJSON), Version: "0.3.1", Release: 1000,
		})

		// Tab 1 submits its stale (targetHash, baseHash) -> MUST be refused with ErrManifestChanged!
		if _, err := mgr.StartUpdateWithBase(ctx, alice.ID, hA.ID, "alice", targetHash, baseHash, false); !errors.Is(err, ErrManifestChanged) {
			t.Fatalf("stale submit err = %v, want ErrManifestChanged", err)
		}
		// Omitting base_manifest_hash on a pending scope change MUST also be refused!
		if _, err := mgr.StartUpdateWithBase(ctx, alice.ID, hA.ID, "alice", targetHash, "", false); !errors.Is(err, ErrManifestChanged) {
			t.Fatalf("empty base_manifest_hash err = %v, want ErrManifestChanged", err)
		}
		afterReject, _ := st.CorraldHostByID(ctx, hA.ID)
		if afterReject.ManifestJSON != string(narrowerJSON) {
			t.Fatalf("rejected stale submit mutated manifest_json: %s", afterReject.ManifestJSON)
		}

		// Tab 1 reloads -> sees the current delta (including actions:pane-input) and narrowerHash.
		pending2 := mgr.PendingScopeChanges(ctx, alice.ID)
		if len(pending2) != 1 || pending2[0].BaseManifestHash != narrowerHash || !slices.Contains(pending2[0].Added, "actions:pane-input") {
			t.Fatalf("reloaded pending = %+v, want base=%s including actions:pane-input", pending2, narrowerHash)
		}
		status2, _ := mgr.Status(ctx, alice.ID, hA.ID)
		if status2.ScopeChange == nil || status2.ScopeChange.BaseManifestHash != narrowerHash || !slices.Contains(status2.ScopeChange.Added, "actions:pane-input") {
			t.Fatalf("reloaded status.ScopeChange = %+v, want base=%s including actions:pane-input", status2.ScopeChange, narrowerHash)
		}

		// Submitting with the refreshed (targetHash, narrowerHash) succeeds!
		if _, err := mgr.StartUpdateWithBase(ctx, alice.ID, hA.ID, "alice", targetHash, narrowerHash, false); err != nil {
			t.Fatalf("refreshed submit err = %v, want nil", err)
		}
		_ = mgr.WaitOpsIdle(ctx)
	})

	t.Run("live_dialog_refuses_stale_base_after_other_tab_consents", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		ctx := context.Background()

		alice, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
		hA, _ := st.CreateHost(ctx, &store.Host{OwnerID: alice.ID, Name: "live-b", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password"})
		_ = st.RecordSSHVerified(ctx, hA.ID, "fp-b2", "alice")

		baseM := proto.DefaultManifest()
		baseJSON, _ := proto.MarshalManifest(baseM)
		baseHash, _ := proto.ManifestSHA256(baseM)

		liveM := proto.DefaultManifest()
		liveM.Actions = append(liveM.Actions, "live-extra")
		liveHash, _ := proto.ManifestSHA256(liveM)

		_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hA.ID, State: StateRunning, BoundFingerprint: "fp-b2", BoundUsername: "alice",
			BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
		})

		mgr := NewManager(ManagerConfig{
			Store:     st,
			Dist:      &Dist{Version: "0.3.1", Release: 1000, Manifest: baseM, ManifestHash: baseHash},
			GatewayID: "gw-1",
			SSH:       &stubSSHProvider{bindings: map[int64][2]string{hA.ID: {"alice", "fp-b2"}}},
		})
		defer mgr.Close()

		c1, c2 := net.Pipe()
		defer c1.Close()
		defer c2.Close()
		cl := NewClient(c1, nil)
		defer cl.Close()
		key := connKey{Fingerprint: "fp-b2", Username: "alice", SharedID: 1}
		sc := newSharedConn(key)
		sc.instanceToken = strings.Repeat("c", 32)
		sc.client = cl
		sc.hello = &proto.HelloResult{Protocol: proto.Protocol, Version: "0.3.2", Release: 2000, Manifest: liveM}
		sc.hostRefs[hA.ID] = &hostRef{HostID: hA.ID, OwnerID: alice.ID, CorralUser: "alice"}
		mgr.mu.Lock()
		mgr.conns[key] = sc
		mgr.hostConn[hA.ID] = key
		mgr.mu.Unlock()

		// Tab 2 consents first with (liveHash, baseHash) -> succeeds.
		if _, err := mgr.StartUpdateWithBase(ctx, alice.ID, hA.ID, "alice", liveHash, baseHash, false); err != nil {
			t.Fatalf("tab2 consent err = %v", err)
		}
		// Tab 1 submits stale (liveHash, baseHash) -> MUST be refused with ErrManifestChanged!
		if _, err := mgr.StartUpdateWithBase(ctx, alice.ID, hA.ID, "alice", liveHash, baseHash, false); !errors.Is(err, ErrManifestChanged) {
			t.Fatalf("tab1 stale submit after tab2 consent err = %v, want ErrManifestChanged", err)
		}
	})
}

// Round 3 Item C: When the only blocker of a shared daemon's auto-update
// consents to the RUNNING version, the shared group's update decision is
// immediately re-evaluated (same path as after connect) and launches the
// pending auto-update without waiting for another SSH connect. When another
// blocker still remains, auto-update stays blocked until that blocker also consents.
func TestAutoScopeRound3_ItemC_ConsentToRunningVersionReEvaluatesSharedGroupUpdate(t *testing.T) {
	setupShared := func(t *testing.T, threeHosts bool) (
		st *store.Store,
		mgr *Manager,
		sc *sharedConn,
		aliceID, bobID, carolID int64,
		hA, hB, hC int64,
		baseHash, liveHash string,
		acquireCalled *atomic.Int32,
	) {
		t.Helper()
		var err error
		st, err = store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		ctx := context.Background()

		alice, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
		bob, _ := st.CreateUser(ctx, "bob", "Bob", "hash", "member")
		aliceID, bobID = alice.ID, bob.ID
		hostA, _ := st.CreateHost(ctx, &store.Host{OwnerID: alice.ID, Name: "grp-a", Address: "127.0.0.1", Port: 22, Username: "dev", Auth: "password"})
		hostB, _ := st.CreateHost(ctx, &store.Host{OwnerID: bob.ID, Name: "grp-b", Address: "127.0.0.1", Port: 22, Username: "dev", Auth: "password"})
		hA, hB = hostA.ID, hostB.ID

		baseM := proto.DefaultManifest()
		baseJSON, _ := proto.MarshalManifest(baseM)
		baseHash, _ = proto.ManifestSHA256(baseM)

		// Running daemon (release 1500) adds high-risk actions:live-only.
		liveM := proto.DefaultManifest()
		liveM.Actions = append(liveM.Actions, "live-only")
		liveJSON, _ := proto.MarshalManifest(liveM)
		liveHash, _ = proto.ManifestSHA256(liveM)

		// Bundled Dist (release 2000) adds ONLY low-risk reads:agent-logs:newagent on top of liveM!
		distM := proto.DefaultManifest()
		distM.Actions = append(distM.Actions, "live-only")
		distM.Reads = append(distM.Reads, "agent-logs:newagent")
		distHash, _ := proto.ManifestSHA256(distM)

		// Host A already consented to liveM; Host B only consented to baseM (blocker!).
		_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hA, State: StateRunning, BoundFingerprint: "fp-grp", BoundUsername: "dev",
			BoundGateway: "gw-1", ManifestJSON: string(liveJSON), Version: "0.3.2-live", Release: 1500,
		})
		_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hB, State: StateRunning, BoundFingerprint: "fp-grp", BoundUsername: "dev",
			BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
		})

		bindings := map[int64][2]string{
			hA: {"dev", "fp-grp"},
			hB: {"dev", "fp-grp"},
		}
		if threeHosts {
			carol, _ := st.CreateUser(ctx, "carol", "Carol", "hash", "member")
			carolID = carol.ID
			hostC, _ := st.CreateHost(ctx, &store.Host{OwnerID: carol.ID, Name: "grp-c", Address: "127.0.0.1", Port: 22, Username: "dev", Auth: "password"})
			hC = hostC.ID
			_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
				HostID: hC, State: StateRunning, BoundFingerprint: "fp-grp", BoundUsername: "dev",
				BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
			})
			bindings[hC] = [2]string{"dev", "fp-grp"}
		}

		acquireCalled = &atomic.Int32{}
		mgr = NewManager(ManagerConfig{
			Store:     st,
			Dist:      &Dist{Version: "0.3.3", Release: 2000, Manifest: distM, ManifestHash: distHash},
			GatewayID: "gw-1",
			SSH: &stubSSHProvider{
				bindings: bindings,
				acquire: func(context.Context, int64, int64) (*ssh.Client, func(), string, string, error) {
					acquireCalled.Add(1)
					return nil, nil, "", "", ErrNotConnected
				},
			},
		})
		t.Cleanup(mgr.Close)

		c1, c2 := net.Pipe()
		t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
		cl := NewClient(c1, nil)
		t.Cleanup(func() { _ = cl.Close() })

		key := connKey{Fingerprint: "fp-grp", Username: "dev", SharedID: 1}
		sc = newSharedConn(key)
		sc.instanceToken = strings.Repeat("d", 32)
		sc.client = cl
		sc.hello = &proto.HelloResult{Protocol: proto.Protocol, Version: "0.3.2-live", Release: 1500, Manifest: liveM}
		sc.hostRefs[hA] = &hostRef{HostID: hA, OwnerID: aliceID, CorralUser: "alice"}
		sc.hostRefs[hB] = &hostRef{HostID: hB, OwnerID: bobID, CorralUser: "bob"}
		mgr.mu.Lock()
		mgr.conns[key] = sc
		mgr.hostConn[hA] = key
		mgr.hostConn[hB] = key
		if threeHosts {
			sc.hostRefs[hC] = &hostRef{HostID: hC, OwnerID: carolID, CorralUser: "carol"}
			mgr.hostConn[hC] = key
		}
		mgr.mu.Unlock()
		return
	}

	t.Run("sole_blocker_consents_to_running_version_triggers_auto_update_immediately", func(t *testing.T) {
		ctx := context.Background()
		st, mgr, _, aliceID, bobID, _, hA, hB, _, baseHash, liveHash, acquireCalled := setupShared(t, false)

		// Initial evaluation from Host A is blocked by Host B.
		mgr.evaluateUpdateAfterConnect(ctx, aliceID, hA, "alice", "fp-grp", "dev", nil, nil)
		_ = mgr.WaitOpsIdle(ctx)
		if acquireCalled.Load() != 0 {
			t.Fatalf("auto-update launched while Host B still blocked!")
		}

		// Bob (sole blocker) consents to the RUNNING version (liveM).
		if _, err := mgr.StartUpdateWithBase(ctx, bobID, hB, "bob", liveHash, baseHash, false); err != nil {
			t.Fatalf("bob consent to running version err = %v", err)
		}
		_ = mgr.WaitOpsIdle(ctx)

		// Without any new SSH connect, the pending auto-update to 0.3.3 MUST have been launched immediately!
		if acquireCalled.Load() == 0 {
			t.Fatal("expected shared group auto-update to launch immediately after sole blocker consented to running version")
		}
		chB, _ := st.CorraldHostByID(ctx, hB)
		var storedB proto.Manifest
		_ = json.Unmarshal([]byte(chB.ManifestJSON), &storedB)
		if !slices.Contains(storedB.Actions, "live-only") {
			t.Fatalf("expected Host B consented manifest to contain actions:live-only, got %+v", storedB)
		}
	})

	t.Run("second_blocker_keeps_auto_update_blocked_until_it_also_consents", func(t *testing.T) {
		ctx := context.Background()
		_, mgr, _, _, bobID, carolID, _, hB, hC, baseHash, liveHash, acquireCalled := setupShared(t, true)

		// Bob consents, but Carol is still blocking -> MUST NOT launch auto-update yet!
		if _, err := mgr.StartUpdateWithBase(ctx, bobID, hB, "bob", liveHash, baseHash, false); err != nil {
			t.Fatalf("bob consent err = %v", err)
		}
		_ = mgr.WaitOpsIdle(ctx)
		if acquireCalled.Load() != 0 {
			t.Fatalf("auto-update launched while Host C still blocked!")
		}

		// Now Carol (the last remaining blocker) consents to the running version -> auto-update launches immediately!
		if _, err := mgr.StartUpdateWithBase(ctx, carolID, hC, "carol", liveHash, baseHash, false); err != nil {
			t.Fatalf("carol consent err = %v", err)
		}
		_ = mgr.WaitOpsIdle(ctx)
		if acquireCalled.Load() == 0 {
			t.Fatal("expected shared group auto-update to launch immediately once final blocker consented")
		}
	})
}
