package gw

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

// TestSelftestAndInstallVerifyOpenedFDHash verifies SecAudit Item #1:
// if a staged binary is replaced after SFTP readback and before selftest or
// install runs, the shell prelude verifies the opened fd's SHA-256 and aborts
// with error=checksum_mismatch without executing the tampered binary.
func TestSelftestAndInstallVerifyOpenedFDHash(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "executed")
	binPath := filepath.Join(dir, "corrald")
	script := "#!/bin/sh\necho pwn > " + marker + "\necho result=ok\n"
	if err := os.WriteFile(binPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	wrongSHA := strings.Repeat("0", 64)

	// 1. SelftestCommandWithSHA256 rejects tampered binary without executing it.
	cmd := exec.Command(sh, "-c", SelftestCommandWithSHA256(binPath, wrongSHA))
	out, runErr := cmd.CombinedOutput()
	if runErr == nil || ParseKeyValues(out)["error"] != "checksum_mismatch" {
		t.Fatalf("SelftestCommandWithSHA256 expected error=checksum_mismatch, got err=%v out=%s", runErr, string(out))
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("SelftestCommandWithSHA256 executed tampered staged binary")
	}

	// 2. InstallCommand with ExpectedSHA256 rejects tampered binary without executing it.
	cmd2 := exec.Command(sh, "-c", InstallCommand(binPath, dir, "0123456789abcdef", "gw.test", "alice", InstallOptions{ExpectedSHA256: wrongSHA}))
	out2, runErr2 := cmd2.CombinedOutput()
	if runErr2 == nil || ParseKeyValues(out2)["error"] != "checksum_mismatch" {
		t.Fatalf("InstallCommand expected error=checksum_mismatch, got err=%v out=%s", runErr2, string(out2))
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("InstallCommand executed tampered staged binary")
	}

	// 3. Matching SHA-256 executes the verified fd cleanly.
	sum := sha256.Sum256([]byte(script))
	goodSHA := hex.EncodeToString(sum[:])
	cmd3 := exec.Command(sh, "-c", SelftestCommandWithSHA256(binPath, goodSHA))
	out3, runErr3 := cmd3.CombinedOutput()
	if runErr3 != nil || ParseKeyValues(out3)["result"] != "ok" {
		t.Fatalf("SelftestCommandWithSHA256 with matching hash failed: err=%v out=%s", runErr3, string(out3))
	}
}

// TestLoadDistManifestBindingAndBlocksUnboundAutoUpdate verifies SecAudit Item #2:
// an unbound or mismatched manifest.json in the dist directory marks arch
// binaries ManifestVerified=false and causes evaluateUpdateAfterConnect to
// block auto-update and require explicit consent instead.
func TestLoadDistManifestBindingAndBlocksUnboundAutoUpdate(t *testing.T) {
	dir := t.TempDir()
	amdBytes := []byte("fake-amd64-binary-v2")
	armBytes := []byte("fake-arm64-binary-v2")
	for arch, data := range map[string][]byte{"amd64": amdBytes, "arm64": armBytes} {
		p := filepath.Join(dir, "linux-"+arch, "corrald")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	baseM := proto.DefaultManifest()
	mb, err := proto.MarshalManifest(baseM)
	if err != nil {
		t.Fatal(err)
	}
	// Case 1: legacy unbound manifest.json (no binary_sha256 map).
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "version.json"), []byte(`{"version":"0.3.9","release":2000,"protocol":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	distUnbound, err := LoadDist(dir)
	if err != nil {
		t.Fatalf("LoadDist unbound: %v", err)
	}
	if distUnbound.ManifestVerifiedForArch("amd64") || distUnbound.ManifestVerifiedForArch("arm64") {
		t.Fatalf("expected unbound manifest.json to fail ManifestVerifiedForArch, got amd64=%v arm64=%v",
			distUnbound.ManifestVerifiedForArch("amd64"), distUnbound.ManifestVerifiedForArch("arm64"))
	}

	// Verify evaluateUpdateAfterConnect blocks auto-update and notifies consent.
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	u, err := st.CreateUser(ctx, "alice", "hash", "admin", "active")
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.CreateHost(ctx, &store.Host{
		OwnerID: u.ID, Name: "box1", Address: "10.0.0.1", Port: 22, Username: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: h.ID, State: StateRunning, BoundFingerprint: "fp-1", BoundUsername: "alice",
		BoundGateway: "gw-1", ManifestJSON: string(mb), Version: "0.3.1", Release: 1000,
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var consentNotified []string
	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      distUnbound,
		GatewayID: "gw-1",
	})
	defer mgr.Close()
	mgr.SetScopeCallbacks(nil, func(_ int64, _ int64, _ string, _ string, _ string, added []string) {
		mu.Lock()
		consentNotified = append(consentNotified, added...)
		mu.Unlock()
	})
	sc := newSharedConn(connKey{Fingerprint: "fp-1", Username: "alice", SharedID: 1})
	sc.hello = &proto.HelloResult{Version: "0.3.1", Release: 1000, Protocol: proto.Protocol, Manifest: baseM}
	sc.arch = "amd64"
	sc.hostRefs[h.ID] = &hostRef{HostID: h.ID, OwnerID: u.ID, CorralUser: "alice"}
	mgr.mu.Lock()
	mgr.conns[sc.key] = sc
	mgr.hostConn[h.ID] = sc.key
	mgr.mu.Unlock()

	mgr.evaluateUpdateAfterConnect(ctx, u.ID, h.ID, "alice", "fp-1", "alice", &HostProbe{Arch: "amd64"}, nil)
	if mgr.hasRunningOp(h.ID, accountKey{Fingerprint: "fp-1", Username: "alice"}) {
		t.Fatal("evaluateUpdateAfterConnect launched auto-update despite unbound manifest.json")
	}
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := len(consentNotified)
		mu.Unlock()
		if got > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if len(consentNotified) == 0 {
		mu.Unlock()
		t.Fatal("expected consent-needed callback for unbound manifest.json")
	}
	mu.Unlock()

	// Case 2: bound manifest.json with matching binary_sha256 verifies cleanly.
	amdSum := sha256.Sum256(amdBytes)
	armSum := sha256.Sum256(armBytes)
	bound, err := json.Marshal(distManifestFile{
		Manifest: baseM,
		BinarySHA256: map[string]string{
			"amd64": hex.EncodeToString(amdSum[:]),
			"arm64": hex.EncodeToString(armSum[:]),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), bound, 0o644); err != nil {
		t.Fatal(err)
	}
	distBound, err := LoadDist(dir)
	if err != nil {
		t.Fatalf("LoadDist bound: %v", err)
	}
	if !distBound.ManifestVerifiedForArch("amd64") || !distBound.ManifestVerifiedForArch("arm64") {
		t.Fatalf("expected bound manifest.json to pass ManifestVerifiedForArch, got amd64=%v arm64=%v",
			distBound.ManifestVerifiedForArch("amd64"), distBound.ManifestVerifiedForArch("arm64"))
	}

	// Case 3: modifying amd64 binary breaks its binding while arm64 stays bound.
	if err := os.WriteFile(filepath.Join(dir, "linux-amd64", "corrald"), []byte("tampered-amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	distTampered, err := LoadDist(dir)
	if err != nil {
		t.Fatalf("LoadDist tampered: %v", err)
	}
	if distTampered.ManifestVerifiedForArch("amd64") {
		t.Fatal("expected tampered amd64 binary to fail ManifestVerifiedForArch")
	}
	if !distTampered.ManifestVerifiedForArch("arm64") {
		t.Fatal("expected untouched arm64 binary to still pass ManifestVerifiedForArch")
	}
}

// TestColdStartChecksManifestEvenWhenObservedReleaseMatchesCandidate verifies
// SecAudit Item #3: if a host previously observed a high-risk release (recording
// hch.Release = 2000) without user consent (hch.ManifestJSON still at base
// scope), cold start MUST NOT skip manifest comparison when cand.Release ==
// hch.Release and cand.Release <= dist.Release.
func TestColdStartChecksManifestEvenWhenObservedReleaseMatchesCandidate(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	u, err := st.CreateUser(ctx, "alice", "hash", "admin", "active")
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.CreateHost(ctx, &store.Host{
		OwnerID: u.ID, Name: "box-cold", Address: "10.0.0.2", Port: 22, Username: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	baseM := proto.DefaultManifest()
	baseJSON, _ := proto.MarshalManifest(baseM)
	highM := baseM
	highM.Actions = append(append([]string(nil), baseM.Actions...), "dangerous-action")
	highHash, _ := proto.ManifestSHA256(highM)

	// Host observed release 2000 (e.g. from another gateway), but consented
	// manifest is STILL baseM (without dangerous-action).
	if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: h.ID, State: StateStopped, BoundFingerprint: "fp-cold", BoundUsername: "alice",
		BoundGateway: "gw-1", ManifestJSON: string(baseJSON), Version: "0.3.2", Release: 2000,
	}); err != nil {
		t.Fatal(err)
	}

	dist := &Dist{
		Version:      "0.3.2",
		Release:      2000,
		Manifest:     highM,
		ManifestHash: highHash,
	}
	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      dist,
		GatewayID: "gw-1",
		ManifestOverride: func(_ context.Context, _ *ssh.Client, _ string) (proto.Manifest, error) {
			return highM, nil
		},
	})
	defer mgr.Close()

	allowed, cerr := mgr.checkColdStartCandidateScope(
		ctx, nil, nil, h.ID, "fp-cold", "alice",
		StartCandidate{Path: "/home/alice/.local/lib/corral/corrald-0.3.2-2000/corrald", Version: "0.3.2", Release: 2000},
	)
	if cerr != nil {
		t.Fatalf("checkColdStartCandidateScope err: %v", cerr)
	}
	if allowed {
		t.Fatal("checkColdStartCandidateScope allowed cold start of unconsented high-risk binary because observed hch.Release == cand.Release")
	}
	if pending := mgr.getColdStartPending(h.ID); pending == nil || pending.ManifestHash != highHash {
		t.Fatalf("expected coldStartPending recorded with highHash, got %+v", pending)
	}
}

// TestClonedHostsSharedNFSHomeIsolatedByRuntimeIdentity verifies SecAudit Item #5:
// two cloned hosts with identical SSH fingerprint, login, machine-id, AND a
// shared NFS home directory (so both return the exact same <stateDir>/instance-token)
// MUST NOT share a connection when their non-shared runtime token path, boot_id,
// or hostname differ.
func TestClonedHostsSharedNFSHomeIsolatedByRuntimeIdentity(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}
	const mid = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	tok := strings.Repeat("5", 64)
	dA := startFakeMachineDaemon(t, "NFS-CLONE-A", mid, tok, 2000)
	dB := startFakeMachineDaemon(t, "NFS-CLONE-B", mid, tok, 2000)
	h := setupTwoFakeHosts(t, dA, dB, mid, mid, tok, tok, nil, nil)

	// Simulate daemon A reporting non-shared runtime identity (boot_id + hostname + runtime_token_path)
	// via HelloResult while NFS stateDir/instance-token is identical on A and B.
	dA.mu.Lock()
	dA.bootID = "11111111-1111-4111-8111-111111111111"
	dA.hostname = "clone-a"
	dA.runtimeTokenPath = "/run/user/1000/corrald-a1a1a1a1a1a1.instance-token"
	dA.mu.Unlock()
	dB.mu.Lock()
	dB.bootID = "22222222-2222-4222-8222-222222222222"
	dB.hostname = "clone-b"
	dB.runtimeTokenPath = "/run/user/1000/corrald-a1a1a1a1a1a1.instance-token"
	dB.mu.Unlock()

	h.mgr.cfg.InstanceTokenOverride = func(_ context.Context, c *ssh.Client, tokenPath string) (string, error) {
		if strings.HasPrefix(tokenPath, "/run/user/") {
			if c == h.sshA {
				return tok, nil
			}
			// Host B has its own local /run/user/1000 with a different token (or missing).
			return "", os.ErrNotExist
		}
		// Shared NFS home returns A's token for BOTH A and B!
		return tok, nil
	}
	h.mgr.cfg.HostRuntimeIDOverride = func(_ context.Context, c *ssh.Client) (string, string, error) {
		if c == h.sshA {
			return "11111111-1111-4111-8111-111111111111", "clone-a", nil
		}
		return "22222222-2222-4222-8222-222222222222", "clone-b", nil
	}

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

	if n := h.mgr.SharedConnCount(); n != 2 {
		t.Fatalf("SharedConnCount = %d, want 2 (NFS clones with different boot_id/runtime token must not share)", n)
	}
	scA := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUsr)
	scB := h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr)
	if scA == nil || scB == nil || scA == scB {
		t.Fatalf("expected isolated connections for NFS clones: scA=%p scB=%p", scA, scB)
	}
}

// TestSharedConnReconnectReverifiesAllPeersAndDetachesMismatched verifies
// SecAudit Item #6: when hostA and hostB share a connection and hostA is
// repointed to clone B (same SSH key + login, different instance token) before
// reconnect, reconnectSharedConn MUST re-verify hostB over hostB's own SSH
// connection and detach hostB from the reconnected connection.
func TestSharedConnReconnectReverifiesAllPeersAndDetachesMismatched(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}
	const mid = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	tokA := strings.Repeat("a", 64)
	tokB := strings.Repeat("b", 64)
	dA := startFakeMachineDaemon(t, "ORIG-A", mid, tokA, 2000)
	h := setupTwoFakeHosts(t, dA, dA, mid, mid, tokA, tokA, nil, nil)

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

	sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUsr)
	if sc == nil || h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr) != sc {
		t.Fatal("expected hostA and hostB to share sc initially")
	}

	// Simulate hostA's DNS/IP switching to clone B (running dB with tokB),
	// while hostB STILL points to original host A (still has tokA on disk).
	dA.Stop()
	_ = startFakeMachineDaemonAt(t, dA.sockPath, "CLONE-B", mid, tokB, 2000)
	h.setHostTokens(tokB, tokA, nil, nil)

	// Reconnect using hostA's SSH (which matches tokB): hostB's own SSH still
	// reports tokA != tokB, so hostB MUST be detached from sc!
	if err := h.mgr.reconnectSharedConnForHost(ctx, sc, h.sshA, nil, h.hostA); err != nil {
		t.Fatalf("reconnectSharedConnForHost: %v", err)
	}
	if h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUsr) != sc {
		t.Fatal("hostA should remain attached to reconnected sc")
	}
	if gotB := h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr); gotB != nil {
		t.Fatalf("hostB failed re-verification on reconnect and MUST be detached from sc, got %p", gotB)
	}
}

// TestIndependentInstancesDoNotOverwriteEachOthersLifecycleState verifies
// SecAudit Item #8: two independent instances with the same (fp, sshUser)
// isolated on separate connections MUST NOT pollute each other's
// failed_releases or reset each other to off on uninstall.
func TestIndependentInstancesDoNotOverwriteEachOthersLifecycleState(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}
	const mid = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	tokA := strings.Repeat("c", 64)
	tokB := strings.Repeat("d", 64)
	dA := startFakeMachineDaemon(t, "IND-A", mid, tokA, 2000)
	dB := startFakeMachineDaemon(t, "IND-B", mid, tokB, 2000)
	h := setupTwoFakeHosts(t, dA, dB, mid, mid, tokA, tokB, nil, nil)

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
	if h.mgr.SharedConnCount() != 2 {
		t.Fatalf("expected 2 isolated conns, got %d", h.mgr.SharedConnCount())
	}

	// 1. Recording a failed release on hostA's group MUST NOT affect hostB.
	scA := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUsr)
	if err := h.store.RecordCorraldFailedReleasesForHosts(ctx, h.mgr.sharedGroupHostIDs(scA, h.hostA), []int64{3000}); err != nil {
		t.Fatal(err)
	}
	chA, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatal(err)
	}
	chB, err := h.store.CorraldHostByID(ctx, h.hostB)
	if err != nil {
		t.Fatal(err)
	}
	if len(chA.FailedReleases) != 1 || chA.FailedReleases[0] != 3000 {
		t.Fatalf("hostA FailedReleases = %v, want [3000]", chA.FailedReleases)
	}
	if len(chB.FailedReleases) != 0 {
		t.Fatalf("independent hostB FailedReleases polluted by hostA: %v", chB.FailedReleases)
	}

	// 2. Resetting hostA's group after uninstall MUST NOT reset hostB to off.
	groupA := h.mgr.sharedGroupHostIDs(scA, h.hostA)
	if err := h.store.CorraldResetHosts(ctx, groupA, ""); err != nil {
		t.Fatal(err)
	}
	chA2, _ := h.store.CorraldHostByID(ctx, h.hostA)
	chB2, _ := h.store.CorraldHostByID(ctx, h.hostB)
	if chA2.State != StateOff {
		t.Fatalf("hostA state = %q, want off", chA2.State)
	}
	if chB2.State != StateRunning {
		t.Fatalf("independent hostB state overwritten by hostA uninstall: got %q, want running", chB2.State)
	}
}

// TestEventOverflowCoalescesOverlappingPermissionSync verifies SecAudit Item #17:
// repeated event-queue overflows on the same connection while a permission.list
// sync is in flight MUST NOT launch overlapping sync goroutines; they coalesce
// into at most one follow-up sync after the in-flight sync finishes.
func TestEventOverflowCoalescesOverlappingPermissionSync(t *testing.T) {
	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })

	var (
		inFlight      atomic.Int32
		maxConcurrent atomic.Int32
		totalCalls    atomic.Int32
		firstEntered  = make(chan struct{})
		releaseFirst  = make(chan struct{})
		secondDone    = make(chan struct{})
	)
	go func() {
		for {
			var req proto.Request
			if err := proto.ReadJSON(c2, &req); err != nil {
				return
			}
			if req.Method == proto.MethodPermissionList {
				n := totalCalls.Add(1)
				cur := inFlight.Add(1)
				for {
					prev := maxConcurrent.Load()
					if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
						break
					}
				}
				if n == 1 {
					close(firstEntered)
					<-releaseFirst
				}
				inFlight.Add(-1)
				res, _ := json.Marshal(proto.PermissionListResult{})
				_ = proto.WriteJSON(c2, proto.Response{ID: req.ID, Result: res})
				if n == 2 {
					close(secondDone)
				}
			}
		}
	}()

	cl := NewClient(c1, nil)
	t.Cleanup(func() { _ = cl.Close() })

	mgr := NewManager(ManagerConfig{GatewayID: "gw-ov.local"})
	defer mgr.Close()

	var syncCallbacks atomic.Int32
	mgr.SetPermissionCallbacks(nil, nil, nil, func(_ []HostUserRef, _ []proto.PermissionRequestInfo, _ uint64) {
		syncCallbacks.Add(1)
	})

	hello := &proto.HelloResult{
		Version:  "0.3.2",
		Release:  2000,
		Protocol: proto.Protocol,
		Features: []string{proto.FeaturePermissionHook},
	}
	sc := newSharedConn(connKey{Fingerprint: "fp-ov", Username: "alice", SharedID: 1})
	sc.client = cl
	sc.hello = hello
	sc.hostRefs[1] = &hostRef{HostID: 1, OwnerID: 1, CorralUser: "alice"}

	// First overflow starts sync #1.
	mgr.handleDaemonEventOverflow(sc, cl, 1)
	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("first permission.list sync did not start")
	}

	// Trigger 5 more overflows while sync #1 is still blocked in flight.
	for i := 0; i < 5; i++ {
		mgr.handleDaemonEventOverflow(sc, cl, uint64(i+2))
	}
	time.Sleep(50 * time.Millisecond)
	if got := maxConcurrent.Load(); got != 1 {
		t.Fatalf("overlapping permission.list syncs observed: maxConcurrent=%d, want 1", got)
	}
	if got := totalCalls.Load(); got != 1 {
		t.Fatalf("expected only 1 in-flight sync before release, got %d", got)
	}

	// Unblock sync #1 -> exactly ONE coalesced follow-up sync (#2) runs.
	close(releaseFirst)
	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		t.Fatal("coalesced follow-up permission.list sync did not run")
	}
	time.Sleep(80 * time.Millisecond)
	if got := totalCalls.Load(); got != 2 {
		t.Fatalf("total permission.list calls = %d, want 2 (initial + 1 coalesced follow-up)", got)
	}
	if got := maxConcurrent.Load(); got != 1 {
		t.Fatalf("maxConcurrent = %d, want 1", got)
	}
}
