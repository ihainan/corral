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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

func startManifestDaemon(t *testing.T, ver string, rel int64, tok string, mf proto.Manifest) (sockPath string, update func(ver string, rel int64, mf proto.Manifest)) {
	t.Helper()
	dir, err := os.MkdirTemp("", "asr2*")
	if err != nil {
		t.Fatal(err)
	}
	if len(filepath.Join(dir, "d.sock")) > 95 {
		_ = os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "asr2*")
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var mu sync.Mutex
	curVer := ver
	curRel := rel
	curMF := mf
	epoch := "ep-" + ver + "-" + strconv.FormatInt(rel, 10)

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
					mu.Lock()
					v, r, m, ep := curVer, curRel, curMF, epoch
					mu.Unlock()
					var result any
					switch req.Method {
					case proto.MethodDaemonHello:
						result = proto.HelloResult{
							Protocol:      proto.Protocol,
							Version:       v,
							Release:       r,
							Epoch:         ep,
							Seq:           1,
							PID:           os.Getpid(),
							MachineID:     "0123456789ab",
							InstanceToken: tok,
							Manifest:      m,
							State:         proto.StateRunning,
						}
					case proto.MethodDaemonResume:
						result = proto.ResumeResult{Epoch: ep}
					case proto.MethodDaemonHealth:
						result = proto.HealthResult{
							State: proto.StateRunning,
							PID:   os.Getpid(),
							Caps:  map[string]string{"locate": "ok", "watch": "ok"},
						}
					default:
						result = map[string]any{"ok": true}
					}
					raw, _ := json.Marshal(result)
					_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: raw})
				}
			}(c)
		}
	}()

	return sock, func(nv string, nr int64, nm proto.Manifest) {
		mu.Lock()
		curVer = nv
		curRel = nr
		curMF = nm
		epoch = "ep-" + nv + "-" + strconv.FormatInt(nr, 10)
		mu.Unlock()
	}
}

// Item 1: Banner delta and manifest_hash must come from the exact same
// (consented, target) pair per host; shared daemons must not reuse another
// host's cached delta; server rejects a mismatched hash and never writes
// unshown permissions into consented record.
func TestAutoScopeRound2_Item1_BannerDeltaMatchesManifestHashAndNoSharedCache(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	alice, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	bob, _ := st.CreateUser(ctx, "bob", "Bob", "hash", "member")
	hA, _ := st.CreateHost(ctx, &store.Host{OwnerID: alice.ID, Name: "box-a", Address: "127.0.0.1", Port: 22, Username: "dev", Auth: "password"})
	hB, _ := st.CreateHost(ctx, &store.Host{OwnerID: bob.ID, Name: "box-b", Address: "127.0.0.1", Port: 22, Username: "dev", Auth: "password"})
	_ = st.RecordSSHVerified(ctx, hA.ID, "fp-shared", "dev")
	_ = st.RecordSSHVerified(ctx, hB.ID, "fp-shared", "dev")

	baseM := proto.DefaultManifest()
	baseJSON, _ := proto.MarshalManifest(baseM)

	// Live daemon (release 1500 < dist release 2000) adds high-risk actions:live-only.
	liveM := proto.DefaultManifest()
	liveM.Actions = append(liveM.Actions, "live-only")
	liveHash, _ := proto.ManifestSHA256(liveM)

	// Bundled dist (release 2000) adds DIFFERENT high-risk egress:dist-only (and live-only).
	distM := proto.DefaultManifest()
	distM.Actions = append(distM.Actions, "live-only")
	distM.Egress = append(distM.Egress, "dist-only")
	distHash, _ := proto.ManifestSHA256(distM)

	// Host A consented to baseM; Host B consented to baseM + actions:live-only (different baseline!).
	hostBM := proto.DefaultManifest()
	hostBM.Actions = append(hostBM.Actions, "live-only")
	hostBJSON, _ := proto.MarshalManifest(hostBM)

	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hA.ID, State: StateRunning, BoundFingerprint: "fp-shared", BoundUsername: "dev",
		BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
	})
	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hB.ID, State: StateRunning, BoundFingerprint: "fp-shared", BoundUsername: "dev",
		BoundGateway: "gw-1", ManifestJSON: string(hostBJSON), Version: "0.3.1", Release: 1000,
	})

	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      &Dist{Version: "0.3.2", Release: 2000, Manifest: distM, ManifestHash: distHash},
		GatewayID: "gw-1",
		SSH: &stubSSHProvider{bindings: map[int64][2]string{
			hA.ID: {"dev", "fp-shared"},
			hB.ID: {"dev", "fp-shared"},
		}},
	})
	defer mgr.Close()

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	cl := NewClient(c1, nil)
	defer cl.Close()

	key := connKey{Fingerprint: "fp-shared", Username: "dev", SharedID: 1}
	sc := newSharedConn(key)
	sc.instanceToken = strings.Repeat("a", 32)
	sc.client = cl
	sc.hello = &proto.HelloResult{Protocol: proto.Protocol, Version: "0.3.1-live", Release: 1500, Manifest: liveM}
	sc.hostRefs[hA.ID] = &hostRef{HostID: hA.ID, OwnerID: alice.ID, CorralUser: "alice"}
	sc.hostRefs[hB.ID] = &hostRef{HostID: hB.ID, OwnerID: bob.ID, CorralUser: "bob"}
	mgr.mu.Lock()
	mgr.conns[key] = sc
	mgr.hostConn[hA.ID] = key
	mgr.hostConn[hB.ID] = key
	mgr.mu.Unlock()

	// 1. Host A's banner and Status must show liveM's delta AND liveHash (NOT distHash!).
	pendingA := mgr.PendingScopeChanges(ctx, alice.ID)
	if len(pendingA) != 1 {
		t.Fatalf("alice pending = %+v, want 1", pendingA)
	}
	if !reflect.DeepEqual(pendingA[0].Added, []string{"actions:live-only"}) {
		t.Fatalf("alice pending added = %v, want [actions:live-only]", pendingA[0].Added)
	}
	if pendingA[0].ManifestHash != liveHash {
		t.Fatalf("alice pending manifest_hash = %q, want liveHash %q (must NOT be distHash %q)", pendingA[0].ManifestHash, liveHash, distHash)
	}
	statusA, err := mgr.Status(ctx, alice.ID, hA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if statusA.ScopeChange == nil || statusA.ManifestHash != liveHash || statusA.ScopeChange.ManifestHash != liveHash {
		t.Fatalf("statusA mismatch: scope=%+v manifest_hash=%q want %q", statusA.ScopeChange, statusA.ManifestHash, liveHash)
	}

	// 2. Host B shares the SAME daemon but already consented to live-only -> B's
	// banner must show ONLY dist's delta (egress:dist-only) + distHash, never A's delta!
	pendingB := mgr.PendingScopeChanges(ctx, bob.ID)
	if len(pendingB) != 1 {
		t.Fatalf("bob pending = %+v, want 1", pendingB)
	}
	if !reflect.DeepEqual(pendingB[0].Added, []string{"egress:dist-only"}) {
		t.Fatalf("bob pending added = %v, want [egress:dist-only]", pendingB[0].Added)
	}
	if pendingB[0].ManifestHash != distHash {
		t.Fatalf("bob pending manifest_hash = %q, want distHash %q", pendingB[0].ManifestHash, distHash)
	}

	// 3. Submitting distHash for Host A (whose shown delta is liveM) MUST be rejected with ErrManifestChanged!
	baseHash, _ := proto.ManifestSHA256(baseM)
	if pendingA[0].BaseManifestHash != baseHash || statusA.ScopeChange.BaseManifestHash != baseHash {
		t.Fatalf("expected BaseManifestHash %q, got pending=%q status=%q", baseHash, pendingA[0].BaseManifestHash, statusA.ScopeChange.BaseManifestHash)
	}
	if _, err := mgr.StartUpdateWithBase(ctx, alice.ID, hA.ID, "alice", distHash, baseHash, false); !errors.Is(err, ErrManifestChanged) {
		t.Fatalf("StartUpdateWithBase(distHash) err = %v, want ErrManifestChanged", err)
	}
	afterReject, _ := st.CorraldHostByID(ctx, hA.ID)
	if afterReject.ManifestJSON != string(baseJSON) {
		t.Fatalf("rejected StartUpdate mutated manifest_json: %s", afterReject.ManifestJSON)
	}

	// 4. Submitting liveHash + baseHash for Host A succeeds and writes ONLY liveM (NOT distM's egress:dist-only!).
	if _, err := mgr.StartUpdateWithBase(ctx, alice.ID, hA.ID, "alice", liveHash, baseHash, false); err != nil {
		t.Fatalf("StartUpdateWithBase(liveHash) err = %v", err)
	}
	afterAccept, _ := st.CorraldHostByID(ctx, hA.ID)
	var storedA proto.Manifest
	_ = json.Unmarshal([]byte(afterAccept.ManifestJSON), &storedA)
	if slices.Contains(storedA.Egress, "dist-only") {
		t.Fatalf("unshown egress:dist-only leaked into consented manifest: %+v", storedA)
	}
	if !slices.Contains(storedA.Actions, "live-only") {
		t.Fatalf("consented actions:live-only missing from stored manifest: %+v", storedA)
	}

	// 5. Now Host A's next banner shows dist's remaining delta (egress:dist-only) + distHash.
	pendingA2 := mgr.PendingScopeChanges(ctx, alice.ID)
	if len(pendingA2) != 1 || !reflect.DeepEqual(pendingA2[0].Added, []string{"egress:dist-only"}) || pendingA2[0].ManifestHash != distHash {
		t.Fatalf("alice next pending = %+v, want [egress:dist-only] with distHash", pendingA2)
	}
}

// Item 2: (A) Auto-update of a shared daemon is allowed ONLY when target is
// low-risk-only for EVERY host sharing that daemon; otherwise no auto-update
// starts and blocked hosts get consent prompts. (B) Cold start encountering a
// newer binary installed by another gateway compares its manifest BEFORE
// starting it; high-risk does NOT start it (consent path), low-risk proceeds.
func TestAutoScopeRound2_Item2_SharedDaemonAutoUpdateAndColdStartPrecheck(t *testing.T) {
	t.Run("shared_daemon_blocks_auto_update_when_peer_has_high_risk_delta", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		ctx := context.Background()

		alice, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
		bob, _ := st.CreateUser(ctx, "bob", "Bob", "hash", "member")
		hA, _ := st.CreateHost(ctx, &store.Host{OwnerID: alice.ID, Name: "shared-a", Address: "127.0.0.1", Port: 22, Username: "dev", Auth: "password"})
		hB, _ := st.CreateHost(ctx, &store.Host{OwnerID: bob.ID, Name: "shared-b", Address: "127.0.0.1", Port: 22, Username: "dev", Auth: "password"})

		// Host A already consented to writes:extra; Host B did NOT.
		mA := proto.DefaultManifest()
		mA.Writes = append(mA.Writes, "extra")
		mAJSON, _ := proto.MarshalManifest(mA)

		mB := proto.DefaultManifest()
		mBJSON, _ := proto.MarshalManifest(mB)

		// Dist adds writes:extra (already in A, HIGH-RISK for B) + low-risk agent-logs:newagent.
		distM := proto.DefaultManifest()
		distM.Writes = append(distM.Writes, "extra")
		distM.Reads = append(distM.Reads, "agent-logs:newagent")
		distHash, _ := proto.ManifestSHA256(distM)

		_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hA.ID, State: StateRunning, BoundFingerprint: "fp-1", BoundUsername: "dev",
			BoundGateway: "gw-1", ManifestJSON: string(mAJSON), Version: "0.3.1", Release: 1000,
		})
		_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hB.ID, State: StateRunning, BoundFingerprint: "fp-1", BoundUsername: "dev",
			BoundGateway: "gw-1", ManifestJSON: string(mBJSON), Version: "0.3.1", Release: 1000,
		})

		var consentMu sync.Mutex
		var consentHosts []int64
		var acquireCalled atomic.Int32
		mgr := NewManager(ManagerConfig{
			Store:     st,
			Dist:      &Dist{Version: "0.3.2", Release: 2000, Manifest: distM, ManifestHash: distHash},
			GatewayID: "gw-1",
			SSH: &stubSSHProvider{
				bindings: map[int64][2]string{hA.ID: {"dev", "fp-1"}, hB.ID: {"dev", "fp-1"}},
				acquire: func(context.Context, int64, int64) (*ssh.Client, func(), string, string, error) {
					acquireCalled.Add(1)
					return nil, nil, "", "", ErrNotConnected
				},
			},
		})
		defer mgr.Close()
		mgr.SetScopeCallbacks(nil, func(userID, hostID int64, hostName, targetVer, manifestHash string, added []string) {
			consentMu.Lock()
			consentHosts = append(consentHosts, hostID)
			consentMu.Unlock()
		})

		c1, c2 := net.Pipe()
		defer c1.Close()
		defer c2.Close()
		cl := NewClient(c1, nil)
		defer cl.Close()

		key := connKey{Fingerprint: "fp-1", Username: "dev", SharedID: 1}
		sc := newSharedConn(key)
		sc.instanceToken = strings.Repeat("b", 32)
		sc.client = cl
		sc.hello = &proto.HelloResult{Protocol: proto.Protocol, Version: "0.3.1", Release: 1000, Manifest: proto.DefaultManifest()}
		sc.hostRefs[hA.ID] = &hostRef{HostID: hA.ID, OwnerID: alice.ID, CorralUser: "alice"}
		sc.hostRefs[hB.ID] = &hostRef{HostID: hB.ID, OwnerID: bob.ID, CorralUser: "bob"}
		mgr.mu.Lock()
		mgr.conns[key] = sc
		mgr.hostConn[hA.ID] = key
		mgr.hostConn[hB.ID] = key
		mgr.mu.Unlock()

		// Evaluating auto-update from Host A MUST NOT launch an update because Host B has high-risk writes:extra!
		mgr.evaluateUpdateAfterConnect(ctx, alice.ID, hA.ID, "alice", "fp-1", "dev", nil, nil)
		_ = mgr.WaitOpsIdle(ctx)
		if acquireCalled.Load() != 0 {
			t.Fatalf("auto-update launched despite peer Host B having high-risk delta!")
		}
		if _, err := st.LatestCorraldOp(ctx, hA.ID); err == nil {
			t.Fatalf("expected no update op created for Host A while peer Host B needs consent")
		}
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			consentMu.Lock()
			n := len(consentHosts)
			consentMu.Unlock()
			if n > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		consentMu.Lock()
		gotHosts := slices.Clone(consentHosts)
		consentMu.Unlock()
		if !slices.Contains(gotHosts, hB.ID) {
			t.Fatalf("expected consent notification for Host B (%d), got %v", hB.ID, gotHosts)
		}

		// Once Host B also consents to writes:extra, checkGroupAutoUpdateAllowed returns true.
		_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hB.ID, State: StateRunning, BoundFingerprint: "fp-1", BoundUsername: "dev",
			BoundGateway: "gw-1", ManifestJSON: string(mAJSON), Version: "0.3.1", Release: 1000,
		})
		if allowed, blocked := mgr.checkGroupAutoUpdateAllowed(ctx, sc, hA.ID, distM); !allowed || len(blocked) != 0 {
			t.Fatalf("expected group auto-update allowed once all hosts have low-risk-only delta, got (%v, %+v)", allowed, blocked)
		}
	})

	t.Run("cold_start_checks_newer_installed_manifest_before_serving", func(t *testing.T) {
		home := t.TempDir()
		libDir := filepath.Join(home, ".local", "lib", "corral")
		stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", "0123456789ab")
		_ = os.MkdirAll(stateDir, 0o700)
		_ = os.MkdirAll(filepath.Join(libDir, "corrald-0.3.1-1000"), 0o700)
		_ = os.MkdirAll(filepath.Join(libDir, "corrald-0.3.3-3000"), 0o700)

		var serveCalls atomic.Int32
		srv := testutil.StartSSHServer(t, "alice", "pass", home)
		srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
			if strings.Contains(cmd, " serve ") {
				serveCalls.Add(1)
			}
			return func(ch ssh.Channel) {
				defer ch.Close()
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{1}))
			}
		})
		sshClient, err := ssh.Dial("tcp", srv.Addr.String(), &ssh.ClientConfig{
			User: "alice", Auth: []ssh.AuthMethod{ssh.Password("pass")},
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
		u, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
		h, _ := st.CreateHost(ctx, &store.Host{OwnerID: u.ID, Name: "cold-box", Address: "127.0.0.1", Port: srv.Addr.Port, Username: "alice", Auth: "password"})
		_ = st.RecordSSHVerified(ctx, h.ID, "fp-cold", "alice")

		baseM := proto.DefaultManifest()
		baseJSON, _ := proto.MarshalManifest(baseM)
		baseHash, _ := proto.ManifestSHA256(baseM)

		// Another gateway installed R3 with HIGH-RISK writes:external!
		r3HighM := proto.DefaultManifest()
		r3HighM.Writes = append(r3HighM.Writes, "external")
		r3HighHash, _ := proto.ManifestSHA256(r3HighM)

		_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: h.ID, State: StateStopped, BoundFingerprint: "fp-cold", BoundUsername: "alice",
			BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
		})

		var curManifest proto.Manifest = r3HighM
		var consentFired atomic.Int32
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
					return curManifest, nil
				}
				return baseM, nil
			},
			SSH: &stubSSHProvider{bindings: map[int64][2]string{h.ID: {"alice", "fp-cold"}}},
		})
		defer mgr.Close()
		mgr.SetScopeCallbacks(nil, func(userID, hostID int64, hostName, targetVer, manifestHash string, added []string) {
			if hostID == h.ID && manifestHash == r3HighHash {
				consentFired.Add(1)
			}
		})

		// Cold start MUST NOT run serve when R3 adds high-risk scope!
		mgr.OnHostConnected(ctx, u.ID, h.ID, "alice", "fp-cold", "alice", sshClient)
		if serveCalls.Load() != 0 {
			t.Fatalf("cold start executed serve (%d times) for high-risk R3 binary!", serveCalls.Load())
		}
		pending := mgr.PendingScopeChanges(ctx, u.ID)
		if len(pending) != 1 || pending[0].ManifestHash != r3HighHash || !reflect.DeepEqual(pending[0].Added, []string{"writes:external"}) {
			t.Fatalf("expected pending cold-start consent for R3, got %+v", pending)
		}
		deadline := time.Now().Add(time.Second)
		for consentFired.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if consentFired.Load() == 0 {
			t.Fatal("expected consent push notification for blocked cold-start R3")
		}

		// When R3 only adds low-risk scope, checkColdStartCandidateScope allows auto-start!
		r3LowM := proto.DefaultManifest()
		r3LowM.Reads = append(r3LowM.Reads, "agent-logs:newagent")
		curManifest = r3LowM
		cand := StartCandidate{Path: filepath.Join(libDir, "corrald-0.3.3-3000", "corrald"), Version: "0.3.3", Release: 3000}
		if allowed, err := mgr.checkColdStartCandidateScope(ctx, sshClient, nil, h.ID, "fp-cold", "alice", cand); err != nil || !allowed {
			t.Fatalf("low-risk R3 cold-start check = (%v, %v), want (true, nil)", allowed, err)
		}
	})
}

// Item 3: Auto-update computes consented record from hello.Manifest (NOT
// Dist.Manifest), takes union with old consented record, never lowers budgets,
// and keeps crash rollback to v1 fully working without blocking capabilities.
func TestAutoScopeRound2_Item3_ConsentedRecordUsesHelloUnionAndPreservesRollback(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	u, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	h, _ := st.CreateHost(ctx, &store.Host{OwnerID: u.ID, Name: "union-box", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password"})

	oldV1 := proto.DefaultManifest()
	oldV1.Budget = proto.Budget{RSSMB: 60, DiskMB: 40, LogMB: 15}
	oldJSON, _ := proto.MarshalManifest(oldV1)

	// Running hello.Manifest adds ONLY agent-logs:real-hello and LOWERS RSS budget to 30.
	helloM := proto.DefaultManifest()
	helloM.Budget = proto.Budget{RSSMB: 30, DiskMB: 20, LogMB: 5}
	helloM.Reads = append(helloM.Reads, "agent-logs:real-hello")

	// Bundled Dist.Manifest claims an EXTRA agent-logs:dist-only not present in hello.Manifest!
	distM := proto.DefaultManifest()
	distM.Reads = append(distM.Reads, "agent-logs:real-hello", "agent-logs:dist-only")
	distHash, _ := proto.ManifestSHA256(distM)

	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: h.ID, State: StateRunning, BoundFingerprint: "fp-u", BoundUsername: "alice",
		BoundGateway: "gw-1", ManifestJSON: string(oldJSON), Version: "0.3.1", Release: 1000,
	})

	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      &Dist{Version: "0.3.2", Release: 2000, Manifest: distM, ManifestHash: distHash},
		GatewayID: "gw-1",
		SSH:       &stubSSHProvider{bindings: map[int64][2]string{h.ID: {"alice", "fp-u"}}},
	})
	defer mgr.Close()

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	cl := NewClient(c1, nil)
	defer cl.Close()

	key := connKey{Fingerprint: "fp-u", Username: "alice", SharedID: 1}
	sc := newSharedConn(key)
	sc.instanceToken = strings.Repeat("c", 32)
	sc.client = cl
	sc.hello = &proto.HelloResult{Protocol: proto.Protocol, Version: "0.3.2", Release: 2000, Manifest: helloM}
	sc.hostRefs[h.ID] = &hostRef{HostID: h.ID, OwnerID: u.ID, CorralUser: "alice"}
	mgr.mu.Lock()
	mgr.conns[key] = sc
	mgr.hostConn[h.ID] = key
	mgr.mu.Unlock()

	mgr.evaluateUpdateAfterConnect(ctx, u.ID, h.ID, "alice", "fp-u", "alice", nil, nil)

	after, err := st.CorraldHostByID(ctx, h.ID)
	if err != nil {
		t.Fatal(err)
	}
	var stored proto.Manifest
	if err := json.Unmarshal([]byte(after.ManifestJSON), &stored); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(stored.Reads, "agent-logs:real-hello") {
		t.Fatalf("stored manifest missing real hello read: %v", stored.Reads)
	}
	if slices.Contains(stored.Reads, "agent-logs:dist-only") {
		t.Fatalf("stored manifest must NOT include Dist-only read absent from hello.Manifest: %v", stored.Reads)
	}
	if stored.Budget != oldV1.Budget {
		t.Fatalf("budget lowered as side effect: got %+v, want %+v", stored.Budget, oldV1.Budget)
	}
	// Simulating crash rollback to oldV1: every capability must remain allowed!
	for _, capName := range []string{"locate", "watch", "tails", "pane.send", "pane.answer"} {
		if !CapAllowedByScope(stored, oldV1, capName) {
			t.Fatalf("capability %q blocked after crash rollback to v1!", capName)
		}
	}
}

// Item 4: Cloned machines with identical (host key fingerprint, SSH username)
// but distinct instance tokens must NEVER share sync, audit, notices, or push.
func TestAutoScopeRound2_Item4_ClonedMachinesNotMergedByBinding(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	alice, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	bob, _ := st.CreateUser(ctx, "bob", "Bob", "hash", "member")
	hA, _ := st.CreateHost(ctx, &store.Host{OwnerID: alice.ID, Name: "clone-a", Address: "10.0.0.1", Port: 22, Username: "dev", Auth: "password"})
	hB, _ := st.CreateHost(ctx, &store.Host{OwnerID: bob.ID, Name: "clone-b", Address: "10.0.0.2", Port: 22, Username: "dev", Auth: "password"})

	baseM := proto.DefaultManifest()
	baseJSON, _ := proto.MarshalManifest(baseM)
	lowM := proto.DefaultManifest()
	lowM.Reads = append(lowM.Reads, "agent-logs:clone-only")
	lowHash, _ := proto.ManifestSHA256(lowM)

	// Same BoundFingerprint and BoundUsername (cloned VM image!).
	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hA.ID, State: StateRunning, BoundFingerprint: "fp-clone", BoundUsername: "dev",
		BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
	})
	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hB.ID, State: StateRunning, BoundFingerprint: "fp-clone", BoundUsername: "dev",
		BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
	})

	var notifMu sync.Mutex
	var autoNotifHosts, consentNotifHosts []int64

	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      &Dist{Version: "0.3.2", Release: 2000, Manifest: lowM, ManifestHash: lowHash},
		GatewayID: "gw-1",
		SSH:       &stubSSHProvider{bindings: map[int64][2]string{hA.ID: {"dev", "fp-clone"}, hB.ID: {"dev", "fp-clone"}}},
	})
	defer mgr.Close()
	mgr.SetScopeCallbacks(
		func(userID, hostID int64, hostName, fromVer, toVer, manifestHash string, added []string) {
			notifMu.Lock()
			autoNotifHosts = append(autoNotifHosts, hostID)
			notifMu.Unlock()
		},
		func(userID, hostID int64, hostName, targetVer, manifestHash string, added []string) {
			notifMu.Lock()
			consentNotifHosts = append(consentNotifHosts, hostID)
			notifMu.Unlock()
		},
	)

	cA1, cA2 := net.Pipe()
	defer cA1.Close()
	defer cA2.Close()
	clA := NewClient(cA1, nil)
	defer clA.Close()

	cB1, cB2 := net.Pipe()
	defer cB1.Close()
	defer cB2.Close()
	clB := NewClient(cB1, nil)
	defer clB.Close()

	// Distinct instance tokens -> distinct sharedConns!
	keyA := connKey{Fingerprint: "fp-clone", Username: "dev", SharedID: 1}
	scA := newSharedConn(keyA)
	scA.instanceToken = strings.Repeat("1", 32)
	scA.client = clA
	scA.hello = &proto.HelloResult{Protocol: proto.Protocol, Version: "0.3.2", Release: 2000, Manifest: lowM}
	scA.hostRefs[hA.ID] = &hostRef{HostID: hA.ID, OwnerID: alice.ID, CorralUser: "alice"}

	keyB := connKey{Fingerprint: "fp-clone", Username: "dev", SharedID: 2}
	scB := newSharedConn(keyB)
	scB.instanceToken = strings.Repeat("2", 32)
	scB.client = clB
	scB.hello = &proto.HelloResult{Protocol: proto.Protocol, Version: "0.3.1", Release: 1000, Manifest: baseM}
	scB.hostRefs[hB.ID] = &hostRef{HostID: hB.ID, OwnerID: bob.ID, CorralUser: "bob"}

	mgr.mu.Lock()
	mgr.conns[keyA] = scA
	mgr.conns[keyB] = scB
	mgr.hostConn[hA.ID] = keyA
	mgr.hostConn[hB.ID] = keyB
	mgr.mu.Unlock()

	// Auto-extension on Host A must NOT sync Host B or notify Bob!
	mgr.evaluateUpdateAfterConnect(ctx, alice.ID, hA.ID, "alice", "fp-clone", "dev", nil, nil)

	// High-risk consent notification on scA must NOT notify Host B either!
	highM := proto.DefaultManifest()
	highM.Writes = append(highM.Writes, "clone-a-high")
	highHash, _ := proto.ManifestSHA256(highM)
	mgr.notifyScopeConsentNeededForGroup(scA, hA.ID, "0.4.0", highHash, highM)

	time.Sleep(100 * time.Millisecond)

	chB, _ := st.CorraldHostByID(ctx, hB.ID)
	if chB.ManifestJSON != string(baseJSON) {
		t.Fatalf("cloned Host B manifest was mutated by Host A sync: %s", chB.ManifestJSON)
	}
	if histB, _ := st.ListCorraldAutoAddedScopes(ctx, hB.ID); len(histB) != 0 {
		t.Fatalf("cloned Host B got auto-added history from Host A: %+v", histB)
	}
	if noticesB, _ := st.ListUnseenCorraldUpdateNotices(ctx, bob.ID); len(noticesB) != 0 {
		t.Fatalf("cloned Host B user received notices from Host A: %+v", noticesB)
	}
	notifMu.Lock()
	defer notifMu.Unlock()
	if slices.Contains(autoNotifHosts, hB.ID) || slices.Contains(consentNotifHosts, hB.ID) {
		t.Fatalf("cloned Host B received push from Host A: auto=%v consent=%v", autoNotifHosts, consentNotifHosts)
	}
	if !slices.Contains(autoNotifHosts, hA.ID) || !slices.Contains(consentNotifHosts, hA.ID) {
		t.Fatalf("expected Host A to receive its own notifications: auto=%v consent=%v", autoNotifHosts, consentNotifHosts)
	}
}

// Item 5: Daemon auto-reconnect after another gateway updated it must run the
// same scope review (low-risk -> atomic auto-extend + audit + history + notice
// + push; high-risk -> consent banner + one push).
func TestAutoScopeRound2_Item5_ReconnectRunsScopeReview(t *testing.T) {
	home := t.TempDir()
	srv := testutil.StartSSHServer(t, "alice", "pass", home)
	sshClient, err := ssh.Dial("tcp", srv.Addr.String(), &ssh.ClientConfig{
		User: "alice", Auth: []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sshClient.Close()

	tok := strings.Repeat("d", 32)
	baseM := proto.DefaultManifest()
	baseJSON, _ := proto.MarshalManifest(baseM)
	baseHash, _ := proto.ManifestSHA256(baseM)

	sock, setDaemon := startManifestDaemon(t, "0.3.1", 1000, tok, baseM)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	u, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	h, _ := st.CreateHost(ctx, &store.Host{OwnerID: u.ID, Name: "reconn-box", Address: "127.0.0.1", Port: srv.Addr.Port, Username: "alice", Auth: "password"})
	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: h.ID, State: StateRunning, BoundFingerprint: "fp-r", BoundUsername: "alice",
		BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
	})

	var mu sync.Mutex
	var autoCalls, consentCalls []string

	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      &Dist{Version: "0.3.1", Release: 1000, Manifest: baseM, ManifestHash: baseHash},
		GatewayID: "gw-1",
		InstanceTokenOverride: func(context.Context, *ssh.Client, string) (string, error) {
			return tok, nil
		},
		SSH: &stubSSHProvider{bindings: map[int64][2]string{h.ID: {"alice", "fp-r"}}},
	})
	defer mgr.Close()
	mgr.SetScopeCallbacks(
		func(userID, hostID int64, hostName, fromVer, toVer, manifestHash string, added []string) {
			mu.Lock()
			autoCalls = append(autoCalls, toVer+":"+manifestHash)
			mu.Unlock()
		},
		func(userID, hostID int64, hostName, targetVer, manifestHash string, added []string) {
			mu.Lock()
			consentCalls = append(consentCalls, targetVer+":"+manifestHash)
			mu.Unlock()
		},
	)

	key := connKey{Fingerprint: "fp-r", Username: "alice", SharedID: 1}
	sc := newSharedConn(key)
	sc.instanceToken = tok
	sc.socketPath = sock
	sc.stateDir = home
	sc.sshClient = sshClient
	sc.hostRefs[h.ID] = &hostRef{HostID: h.ID, OwnerID: u.ID, CorralUser: "alice"}
	mgr.mu.Lock()
	mgr.conns[key] = sc
	mgr.hostConn[h.ID] = key
	mgr.mu.Unlock()

	// 1. Another gateway upgrades daemon to 0.3.2 with LOW-RISK read -> reconnect runs auto-extend!
	lowM := proto.DefaultManifest()
	lowM.Reads = append(lowM.Reads, "agent-logs:reconn-agent")
	lowHash, _ := proto.ManifestSHA256(lowM)
	setDaemon("0.3.2", 2000, lowM)

	if err := mgr.reconnectSharedConn(ctx, sc, sshClient, nil); err != nil {
		t.Fatalf("reconnectSharedConn low-risk: %v", err)
	}
	ch1, _ := st.CorraldHostByID(ctx, h.ID)
	var m1 proto.Manifest
	_ = json.Unmarshal([]byte(ch1.ManifestJSON), &m1)
	if !slices.Contains(m1.Reads, "agent-logs:reconn-agent") {
		t.Fatalf("low-risk reconnect did not auto-extend manifest_json: %v", m1.Reads)
	}
	if hist, _ := st.ListCorraldAutoAddedScopes(ctx, h.ID); len(hist) != 1 {
		t.Fatalf("expected 1 auto-added history row after low-risk reconnect, got %+v", hist)
	}
	audits, _ := st.ListAudit(ctx, store.AuditQuery{Limit: 10})
	autoAudits := 0
	for _, a := range audits {
		if a.Action == "corrald.scope_auto_extended" {
			autoAudits++
		}
	}
	if autoAudits != 1 {
		t.Fatalf("expected 1 corrald.scope_auto_extended audit row after low-risk reconnect, got %d", autoAudits)
	}
	if notices, _ := st.ListUnseenCorraldUpdateNotices(ctx, u.ID); len(notices) != 1 || len(notices[0].AddedScope) != 1 {
		t.Fatalf("expected 1 auto-extended notice after low-risk reconnect, got %+v", notices)
	}

	// 2. Another gateway upgrades daemon to 0.3.3 with HIGH-RISK write -> reconnect surfaces consent banner + push!
	highM := lowM
	highM.Writes = append(append([]string(nil), lowM.Writes...), "other-gw-write")
	highHash, _ := proto.ManifestSHA256(highM)
	setDaemon("0.3.3", 3000, highM)

	if err := mgr.reconnectSharedConn(ctx, sc, sshClient, nil); err != nil {
		t.Fatalf("reconnectSharedConn high-risk: %v", err)
	}
	ch2, _ := st.CorraldHostByID(ctx, h.ID)
	if ch2.ManifestJSON != ch1.ManifestJSON {
		t.Fatalf("high-risk reconnect must NOT auto-extend manifest_json")
	}
	pending := mgr.PendingScopeChanges(ctx, u.ID)
	if len(pending) != 1 || pending[0].ManifestHash != highHash || !reflect.DeepEqual(pending[0].Added, []string{"writes:other-gw-write"}) {
		t.Fatalf("expected high-risk consent banner after reconnect, got %+v", pending)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := len(autoCalls) == 1 && len(consentCalls) == 1
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(autoCalls) != 1 || autoCalls[0] != "0.3.2:"+lowHash {
		t.Fatalf("autoCalls = %v, want [0.3.2:%s]", autoCalls, lowHash)
	}
	if len(consentCalls) != 1 || consentCalls[0] != "0.3.3:"+highHash {
		t.Fatalf("consentCalls = %v, want [0.3.3:%s]", consentCalls, highHash)
	}
}

// Item 7: Conditional update must refuse rebind or changed binding; on a failed
// CAS evaluateUpdateAfterConnect re-reads stored record instead of carrying on
// from hello.Manifest.
func TestAutoScopeRound2_Item7_CASRefusesRebindAndReReadsStoredRecord(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	u, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	h, _ := st.CreateHost(ctx, &store.Host{OwnerID: u.ID, Name: "rebind-box", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password"})

	baseM := proto.DefaultManifest()
	baseJSON, _ := proto.MarshalManifest(baseM)
	lowHelloM := proto.DefaultManifest()
	lowHelloM.Reads = append(lowHelloM.Reads, "agent-logs:hello-low")

	// Dist is newer (release 2000) with no further growth beyond lowHelloM.
	distM := lowHelloM
	distHash, _ := proto.ManifestSHA256(distM)

	// Host is in StateRebind with old binding -> evaluateUpdateAfterConnect must NOT write manifest or start update.
	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: h.ID, State: StateRebind, BoundFingerprint: "fp-1", BoundUsername: "alice",
		BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
	})

	var acquireCalled atomic.Int32
	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      &Dist{Version: "0.3.2", Release: 2000, Manifest: distM, ManifestHash: distHash},
		GatewayID: "gw-1",
		SSH: &stubSSHProvider{
			bindings: map[int64][2]string{h.ID: {"alice", "fp-1"}},
			acquire: func(context.Context, int64, int64) (*ssh.Client, func(), string, string, error) {
				acquireCalled.Add(1)
				return nil, nil, "", "", ErrNotConnected
			},
		},
	})
	defer mgr.Close()

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	cl := NewClient(c1, nil)
	defer cl.Close()

	key := connKey{Fingerprint: "fp-1", Username: "alice", SharedID: 1}
	sc := newSharedConn(key)
	sc.instanceToken = strings.Repeat("e", 32)
	sc.client = cl
	sc.hello = &proto.HelloResult{Protocol: proto.Protocol, Version: "0.3.1", Release: 1000, Manifest: lowHelloM}
	sc.hostRefs[h.ID] = &hostRef{HostID: h.ID, OwnerID: u.ID, CorralUser: "alice"}
	mgr.mu.Lock()
	mgr.conns[key] = sc
	mgr.hostConn[h.ID] = key
	mgr.mu.Unlock()

	mgr.evaluateUpdateAfterConnect(ctx, u.ID, h.ID, "alice", "fp-1", "alice", nil, nil)
	_ = mgr.WaitOpsIdle(ctx)

	after, _ := st.CorraldHostByID(ctx, h.ID)
	if after.ManifestJSON != string(baseJSON) {
		t.Fatalf("rebind host manifest_json was modified: %s", after.ManifestJSON)
	}
	if acquireCalled.Load() != 0 {
		t.Fatalf("auto-update ran on rebind host!")
	}

	// Now simulate CAS failure due to an active op on a running host:
	// ApplyCorraldAutoScopeExtension fails because active_op_id != '';
	// evaluateUpdateAfterConnect must re-read stored record (NOT carry on as
	// hello.Manifest) and must NOT launch a new update op!
	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: h.ID, State: StateRunning, BoundFingerprint: "fp-1", BoundUsername: "alice",
		BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
		ActiveOpID: "concurrent-op",
	})
	mgr.evaluateUpdateAfterConnect(ctx, u.ID, h.ID, "alice", "fp-1", "alice", nil, nil)
	_ = mgr.WaitOpsIdle(ctx)
	afterCASFail, _ := st.CorraldHostByID(ctx, h.ID)
	if afterCASFail.ManifestJSON != string(baseJSON) {
		t.Fatalf("manifest_json modified despite active_op_id: %s", afterCASFail.ManifestJSON)
	}
	if acquireCalled.Load() != 0 {
		t.Fatalf("auto-update launched after CAS failure!")
	}
}

// Item 8: StartUpdate with consent must refuse when the user has paused corrald
// for that host (both live-daemon consent and bundled-dist update paths).
func TestAutoScopeRound2_Item8_StartUpdateRefusesWhenPaused(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	u, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	h, _ := st.CreateHost(ctx, &store.Host{OwnerID: u.ID, Name: "paused-box", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password"})

	baseM := proto.DefaultManifest()
	baseJSON, _ := proto.MarshalManifest(baseM)
	highM := proto.DefaultManifest()
	highM.Writes = append(highM.Writes, "paused-write")
	highHash, _ := proto.ManifestSHA256(highM)

	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: h.ID, State: StateRunning, BoundFingerprint: "fp-p", BoundUsername: "alice",
		BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
		PausedUsers: []int64{u.ID},
	})

	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      &Dist{Version: "0.3.2", Release: 2000, Manifest: highM, ManifestHash: highHash},
		GatewayID: "gw-1",
		SSH:       &stubSSHProvider{bindings: map[int64][2]string{h.ID: {"alice", "fp-p"}}},
	})
	defer mgr.Close()

	// 1. Bundled-dist consent path refused while paused.
	if _, err := mgr.StartUpdate(ctx, u.ID, h.ID, "alice", highHash, false); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("StartUpdate (dist) while paused err = %v, want ErrInvalidState", err)
	}

	// 2. Live-daemon consent path ALSO refused while paused.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	cl := NewClient(c1, nil)
	defer cl.Close()
	key := connKey{Fingerprint: "fp-p", Username: "alice", SharedID: 1}
	sc := newSharedConn(key)
	sc.instanceToken = strings.Repeat("f", 32)
	sc.client = cl
	sc.hello = &proto.HelloResult{Protocol: proto.Protocol, Version: "0.3.2", Release: 2000, Manifest: highM}
	sc.hostRefs[h.ID] = &hostRef{HostID: h.ID, OwnerID: u.ID, CorralUser: "alice"}
	mgr.mu.Lock()
	mgr.conns[key] = sc
	mgr.hostConn[h.ID] = key
	mgr.mu.Unlock()

	if _, err := mgr.StartUpdate(ctx, u.ID, h.ID, "alice", highHash, false); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("StartUpdate (live) while paused err = %v, want ErrInvalidState", err)
	}

	after, _ := st.CorraldHostByID(ctx, h.ID)
	if after.ManifestJSON != string(baseJSON) {
		t.Fatalf("paused StartUpdate mutated manifest_json: %s", after.ManifestJSON)
	}
}
