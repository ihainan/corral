package gw

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

// TestReview1Item1_VerifiedStagedExecFailClosedAndFIFOSafe verifies Review #1:
// verifiedStagedExecPrelude MUST fail closed with error=checksum_unverifiable
// when hash tools are missing, produce empty output, or /proc/self/fd/0 is
// unreadable, and MUST reject a FIFO staged binary without blocking.
func TestReview1Item1_VerifiedStagedExecFailClosedAndFIFOSafe(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}
	shells := [][]string{{"/bin/sh"}}
	if p, err := exec.LookPath("dash"); err == nil {
		shells = append(shells, []string{p})
	}
	if p, err := exec.LookPath("busybox"); err == nil {
		shells = append(shells, []string{p, "sh"})
	}

	for _, sh := range shells {
		shName := filepath.Base(sh[0])
		if len(sh) > 1 {
			shName += "_" + sh[1]
		}
		t.Run(shName, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "executed")
			binPath := filepath.Join(dir, "corrald")
			script := "#!/bin/sh\necho pwn > " + marker + "\necho result=ok\n"
			if err := os.WriteFile(binPath, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			wrongSHA := strings.Repeat("0", 64)

			runShell := func(t *testing.T, script string, env []string) (map[string]string, error) {
				t.Helper()
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				args := append(append([]string(nil), sh[1:]...), "-c", script)
				cmd := exec.CommandContext(ctx, sh[0], args...)
				cmd.Env = env
				out, err := cmd.CombinedOutput()
				if ctx.Err() != nil {
					t.Fatalf("command timed out (possible FIFO block): out=%s", string(out))
				}
				return ParseKeyValues(out), err
			}

			// Some BusyBox builds run their own sha256sum applet even when PATH
			// has none, so "no hash tool" cannot be staged there; the check then
			// computes the real digest and must still fail closed on the mismatch.
			builtinHash := false
			{
				probeDir := filepath.Join(dir, "probe")
				if err := os.MkdirAll(probeDir, 0o755); err != nil {
					t.Fatal(err)
				}
				args := append(append([]string(nil), sh[1:]...), "-c", "echo x | sha256sum")
				probe := exec.Command(sh[0], args...)
				probe.Env = []string{"PATH=" + probeDir}
				builtinHash = probe.Run() == nil
			}
			wantUnverifiable := func(t *testing.T, what string, kv map[string]string, err error) {
				t.Helper()
				if err != nil && kv["error"] == "checksum_unverifiable" {
					return
				}
				if builtinHash && err != nil && kv["error"] == "checksum_mismatch" {
					return
				}
				t.Fatalf("%s: expected error=checksum_unverifiable, got err=%v kv=%v", what, err, kv)
			}

			// 1. Missing all hash tools (sha256sum, shasum, python3).
			_ = os.Remove(marker)
			// Keep chmod/sh reachable via a minimal bin dir without sha256sum/shasum/python3.
			minBin := filepath.Join(dir, "minbin")
			if err := os.MkdirAll(minBin, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, tool := range []string{"chmod", "sh"} {
				if p, err := exec.LookPath(tool); err == nil {
					_ = os.Symlink(p, filepath.Join(minBin, tool))
				}
			}
			kv, err := runShell(t, SelftestCommandWithSHA256(binPath, wrongSHA), []string{"PATH=" + minBin})
			wantUnverifiable(t, "missing hash tools", kv, err)
			if _, serr := os.Stat(marker); serr == nil {
				t.Fatal("missing hash tools: tampered binary was executed!")
			}

			// 2. Hash utility exits with empty output.
			_ = os.Remove(marker)
			emptyBin := filepath.Join(dir, "emptybin")
			if err := os.MkdirAll(emptyBin, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(emptyBin, "sha256sum"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, tool := range []string{"chmod", "sh", "awk"} {
				if p, err := exec.LookPath(tool); err == nil {
					_ = os.Symlink(p, filepath.Join(emptyBin, tool))
				}
			}
			kv, err = runShell(t, SelftestCommandWithSHA256(binPath, wrongSHA), []string{"PATH=" + emptyBin})
			wantUnverifiable(t, "empty hash output", kv, err)
			if _, serr := os.Stat(marker); serr == nil {
				t.Fatal("empty hash output: tampered binary was executed!")
			}

			// 3. /proc/self/fd/0 unreadable (closed stdin).
			_ = os.Remove(marker)
			closedStdinScript := "exec 0<&-\n" + SelftestCommandWithSHA256(binPath, wrongSHA)
			kv, err = runShell(t, closedStdinScript, os.Environ())
			if err == nil || kv["error"] != "checksum_unverifiable" {
				t.Fatalf("closed stdin: expected error=checksum_unverifiable, got err=%v kv=%v", err, kv)
			}
			if _, serr := os.Stat(marker); serr == nil {
				t.Fatal("closed stdin: tampered binary was executed!")
			}

			// 4. FIFO at staged binary path fails promptly without blocking.
			fifoPath := filepath.Join(dir, "corrald-fifo")
			if err := syscall.Mkfifo(fifoPath, 0o700); err != nil {
				t.Fatal(err)
			}
			kv, err = runShell(t, SelftestCommandWithSHA256(fifoPath, wrongSHA), os.Environ())
			if err == nil || kv["error"] != "checksum_mismatch" {
				t.Fatalf("fifo staged binary: expected error=checksum_mismatch without blocking, got err=%v kv=%v", err, kv)
			}
		})
	}
}

// TestReview1Item2_CleanStageVerifiesStagedBinaryHashBeforeExec verifies Review #2:
// if a staged binary is tampered with AFTER SFTP readback passes and the install
// is then cancelled (with no pre-existing installed binary), cleanupStage MUST
// verify the staged binary's SHA-256 before executing clean-stage and MUST NOT
// execute the tampered binary, falling back to safe SFTP cleanup instead.
func TestReview1Item2_CleanStageVerifiesStagedBinaryHashBeforeExec(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}

	home := t.TempDir()
	const (
		sshUser = "alice"
		mid     = "aabbcc002222"
	)
	libDir := filepath.Join(home, ".local", "lib", "corral")
	stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", mid)
	if err := os.MkdirAll(libDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}

	origBin := filepath.Join(t.TempDir(), "corrald")
	origScript := "#!/bin/sh\necho result=ok\n"
	if err := os.WriteFile(origBin, []byte(origScript), 0o700); err != nil {
		t.Fatal(err)
	}
	origSum := sha256.Sum256([]byte(origScript))
	origSHA := hex.EncodeToString(origSum[:])

	srv := testutil.StartSSHServer(t, sshUser, "pass", home)
	srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }))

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

	opID := "0011223344552202"
	stageDir := filepath.Join(stateDir, "stage-"+opID)
	stageBin := filepath.Join(stageDir, "corrald")
	tamperMarker := filepath.Join(t.TempDir(), "clean_stage_tampered_executed")

	var cancelled atomic.Bool
	bin := &ArchBinary{Arch: "amd64", Path: origBin, SHA256: origSHA}
	dist := &Dist{Version: "0.3.2", Release: 2000, Binaries: map[string]*ArchBinary{"amd64": bin}}
	probe := &HostProbe{
		OS: "Linux", Arch: "amd64", UID: strconv.Itoa(os.Getuid()),
		Home: home, HomeWritable: true, FreeKB: 100000, MachineID: mid,
		LibDir: libDir, CurrentBin: filepath.Join(libDir, "corrald"), // does NOT exist (first install)
		StateDir: stateDir, SocketPath: filepath.Join(stateDir, "corrald.sock"),
	}

	_, fail := StageAndInstallWithRetry(
		context.Background(), sshClient, dist, probe, bin,
		opID, "gw.prod", "alice", InstallOptions{},
		BusyRetryPolicy{},
		nil,
		func() bool { return cancelled.Load() },
		func(actual string) string {
			// SFTP readback just succeeded! Now tamper with stageBin on disk AND
			// cancel the install so checkCancel() runs cleanupStage() while
			// stageVerified is true.
			tampered := "#!/bin/sh\necho pwn > " + tamperMarker + "\necho result=ok\n"
			_ = os.WriteFile(stageBin, []byte(tampered), 0o700)
			cancelled.Store(true)
			return actual
		},
	)
	if fail == nil || fail.Code != "cancelled" {
		t.Fatalf("expected cancelled failure, got %+v", fail)
	}
	if _, err := os.Stat(tamperMarker); err == nil {
		t.Fatal("cleanupStage executed tampered staged binary without pre-exec SHA-256 verification!")
	}
	if _, err := os.Stat(stageDir); !os.IsNotExist(err) {
		t.Fatalf("expected stageDir cleaned up safely via SFTP fallback, stat err=%v", err)
	}
}

// TestReview1Item4_CrossArchMixedDistManifestNotVerified verifies Review #4:
// if a dist directory mixes an ELF binary for a non-native architecture whose
// own embedded manifest differs (or is missing) from manifest.json, LoadDist
// MUST mark that architecture's ManifestVerified as false even when
// manifest.json's binary_sha256 matches the file's SHA-256.
func TestReview1Item4_CrossArchMixedDistManifestNotVerified(t *testing.T) {
	dir := t.TempDir()
	baseM := proto.DefaultManifest()
	highM := baseM
	highM.Actions = append(append([]string(nil), baseM.Actions...), "cross-arch-extra-action")
	highJSON, err := proto.MarshalManifest(highM)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate an ELF binary for non-native arch (arm64 on amd64, or amd64 on arm64)
	// that carries a DIFFERENT manifest than baseM (and another ELF with no embedded manifest).
	otherArch := "arm64"
	if runtime.GOARCH == "arm64" {
		otherArch = "amd64"
	}
	nativeArch := runtime.GOARCH
	if nativeArch != "amd64" && nativeArch != "arm64" {
		nativeArch = "amd64"
		otherArch = "arm64"
	}

	baseJSON, err := proto.MarshalManifest(baseM)
	if err != nil {
		t.Fatal(err)
	}
	// Construct ELF-header binaries with embedded manifest markers (same format as real binaries).
	elfPrefix := []byte("\x7fELF\x02\x01\x01\x00padding")
	nativeBytes := append(append([]byte(nil), elfPrefix...), []byte("CORRALD_EMBEDDED_MANIFEST_V1:"+string(baseJSON)+":END_CORRALD_EMBEDDED_MANIFEST_V1")...)
	otherMixedBytes := append(append([]byte(nil), elfPrefix...), []byte("CORRALD_EMBEDDED_MANIFEST_V1:"+string(highJSON)+":END_CORRALD_EMBEDDED_MANIFEST_V1")...)

	for arch, data := range map[string][]byte{nativeArch: nativeBytes, otherArch: otherMixedBytes} {
		p := filepath.Join(dir, "linux-"+arch, "corrald")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sumNative := sha256.Sum256(nativeBytes)
	sumOther := sha256.Sum256(otherMixedBytes)
	bound, err := json.Marshal(distManifestFile{
		Manifest: baseM,
		BinarySHA256: map[string]string{
			nativeArch: hex.EncodeToString(sumNative[:]),
			otherArch:  hex.EncodeToString(sumOther[:]),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), bound, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "version.json"), []byte(`{"version":"0.3.9","release":2000,"protocol":1}`), 0o644); err != nil {
		t.Fatal(err)
	}

	dist, err := LoadDist(dir)
	if err != nil {
		t.Fatalf("LoadDist: %v", err)
	}
	if dist.ManifestVerifiedForArch(otherArch) {
		t.Fatalf("mixed cross-arch %s binary with different manifest MUST NOT be marked ManifestVerified", otherArch)
	}

	// Also verify an ELF binary with NO embedded manifest is NOT trusted for cross-arch.
	otherNoMarker := append([]byte(nil), elfPrefix...)
	otherPath := filepath.Join(dir, "linux-"+otherArch, "corrald")
	if err := os.WriteFile(otherPath, otherNoMarker, 0o755); err != nil {
		t.Fatal(err)
	}
	sumNoMarker := sha256.Sum256(otherNoMarker)
	bound2, _ := json.Marshal(distManifestFile{
		Manifest: baseM,
		BinarySHA256: map[string]string{
			nativeArch: hex.EncodeToString(sumNative[:]),
			otherArch:  hex.EncodeToString(sumNoMarker[:]),
		},
	})
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), bound2, 0o644); err != nil {
		t.Fatal(err)
	}
	dist2, err := LoadDist(dir)
	if err != nil {
		t.Fatalf("LoadDist (no marker ELF): %v", err)
	}
	if dist2.ManifestVerifiedForArch(otherArch) {
		t.Fatalf("cross-arch ELF %s binary without embedded manifest MUST NOT be marked ManifestVerified", otherArch)
	}
}

// TestReview1Item5_ColdStartAndCrashRollbackCheckAllHostScopes verifies Review #5:
//  1. Cold start after gateway+daemon restart (sc == nil) MUST check consented
//     scope across ALL enabled host records on the same host binding, not just
//     the initiating record.
//  2. Post-update crash rollback MUST check the selected rollback candidate's
//     manifest against consented scope BEFORE starting it, blocking start and
//     notifying consent when out of scope.
func TestReview1Item5_ColdStartAndCrashRollbackCheckAllHostScopes(t *testing.T) {
	ctx := context.Background()
	baseM := proto.DefaultManifest()
	baseJSON, _ := proto.MarshalManifest(baseM)
	highM := baseM
	highM.Actions = append(append([]string(nil), baseM.Actions...), "dangerous-rollback-action")
	highJSON, _ := proto.MarshalManifest(highM)
	highHash, _ := proto.ManifestSHA256(highM)

	t.Run("cold_start_checks_all_enabled_peer_records_when_sc_nil", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		uA, err := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
		if err != nil {
			t.Fatal(err)
		}
		uB, err := st.CreateUser(ctx, "bob", "Bob", "hash", "user")
		if err != nil {
			t.Fatal(err)
		}
		hA, err := st.CreateHost(ctx, &store.Host{OwnerID: uA.ID, Name: "box-a", Address: "10.0.0.5", Port: 22, Username: "ubuntu"})
		if err != nil {
			t.Fatal(err)
		}
		hB, err := st.CreateHost(ctx, &store.Host{OwnerID: uB.ID, Name: "box-b", Address: "10.0.0.5", Port: 22, Username: "ubuntu"})
		if err != nil {
			t.Fatal(err)
		}
		// hostA already consented to highM, while sibling hostB on the same host
		// only consented to baseM. Both are stopped (gateway & daemon restarted, sc == nil).
		if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hA.ID, State: StateStopped, BoundFingerprint: "fp-5", BoundUsername: "ubuntu",
			BoundGateway: "gw-1", MachineID: "555555555555", ManifestJSON: string(highJSON), Version: "0.3.2", Release: 2000,
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hB.ID, State: StateStopped, BoundFingerprint: "fp-5", BoundUsername: "ubuntu",
			BoundGateway: "gw-1", MachineID: "555555555555", ManifestJSON: string(baseJSON), Version: "0.3.1", Release: 1000,
		}); err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		var notifiedHosts []int64
		mgr := NewManager(ManagerConfig{
			Store:     st,
			GatewayID: "gw-1",
			ManifestOverride: func(_ context.Context, _ *ssh.Client, _ string) (proto.Manifest, error) {
				return highM, nil
			},
		})
		defer mgr.Close()
		mgr.SetScopeCallbacks(nil, func(_ int64, hostID int64, _ string, _ string, _ string, _ []string) {
			mu.Lock()
			notifiedHosts = append(notifiedHosts, hostID)
			mu.Unlock()
		})

		allowed, cerr := mgr.checkColdStartCandidateScope(
			ctx, nil, nil, hA.ID, "fp-5", "ubuntu",
			StartCandidate{Path: "/home/ubuntu/.local/lib/corral/corrald-0.3.2-2000/corrald", Version: "0.3.2", Release: 2000},
		)
		if cerr != nil {
			t.Fatalf("checkColdStartCandidateScope err: %v", cerr)
		}
		if allowed {
			t.Fatal("cold start allowed even though sibling enabled hostB has NOT consented to candidate's high-risk manifest")
		}
		if p := mgr.getColdStartPending(hB.ID); p == nil || p.ManifestHash != highHash {
			t.Fatalf("expected coldStartPending recorded for hostB with highHash, got %+v", p)
		}
		deadline := time.Now().Add(1 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(notifiedHosts)
			mu.Unlock()
			if n > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		gotNotified := append([]int64(nil), notifiedHosts...)
		mu.Unlock()
		if len(gotNotified) == 0 || gotNotified[0] != hB.ID {
			t.Fatalf("expected consent notification for hostB (%d), got %v", hB.ID, gotNotified)
		}
	})

	t.Run("crash_rollback_candidate_exceeding_scope_not_started", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("linux test")
		}
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		u, err := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
		if err != nil {
			t.Fatal(err)
		}
		h, err := st.CreateHost(ctx, &store.Host{OwnerID: u.ID, Name: "rb-box", Address: "127.0.0.1", Port: 22, Username: "ubuntu"})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: h.ID, State: StateLost, BoundFingerprint: "fp-rb", BoundUsername: "ubuntu",
			BoundGateway: "gw-1", MachineID: "555555555556", ManifestJSON: string(baseJSON), Version: "0.3.3", Release: 3000,
		}); err != nil {
			t.Fatal(err)
		}

		home := t.TempDir()
		srv := testutil.StartSSHServer(t, "ubuntu", "pass", home)
		var serveCalled atomic.Bool
		srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
			if strings.Contains(cmd, " serve ") {
				serveCalled.Store(true)
			}
			return func(ch ssh.Channel) {
				defer ch.Close()
				_, _ = ch.Write([]byte("result=ok\n"))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		sshClient, err := ssh.Dial("tcp", srv.Addr.String(), &ssh.ClientConfig{
			User:            "ubuntu",
			Auth:            []ssh.AuthMethod{ssh.Password("pass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			Timeout:         5 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer sshClient.Close()

		stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", "555555555556")
		libDir := filepath.Join(home, ".local", "lib", "corral")
		_ = os.MkdirAll(stateDir, 0o700)
		_ = os.MkdirAll(libDir, 0o700)

		cand2000 := filepath.Join(libDir, "corrald-0.3.2-2000", "corrald")
		var notified atomic.Bool
		mgr := NewManager(ManagerConfig{
			Store:     st,
			GatewayID: "gw-1",
			SSH: &stubSSHProvider{
				bindings: map[int64][2]string{h.ID: {"ubuntu", "fp-rb"}},
				acquire: func(_ context.Context, _ int64, hostID int64) (*ssh.Client, func(), string, string, error) {
					if hostID == h.ID {
						return sshClient, func() {}, "fp-rb", "ubuntu", nil
					}
					return nil, nil, "", "", ErrNotConnected
				},
			},
			ProbeOverride: func(_ context.Context, _ *ssh.Client) (*HostProbe, error) {
				return &HostProbe{
					OS: "Linux", Arch: "amd64", Home: home, UID: strconv.Itoa(os.Getuid()),
					MachineID: "555555555556", LibDir: libDir, StateDir: stateDir,
					FailedJSON: filepath.Join(stateDir, "failed.json"),
					SocketPath: filepath.Join(stateDir, "corrald.sock"),
					HasSymlink: true, CurrentBin: filepath.Join(libDir, "corrald"),
					Versions: []string{"corrald-0.3.1-1000", "corrald-0.3.2-2000", "corrald-0.3.3-3000"},
				}, nil
			},
			ManifestOverride: func(_ context.Context, _ *ssh.Client, binPath string) (proto.Manifest, error) {
				if binPath == cand2000 {
					return highM, nil
				}
				return baseM, nil
			},
		})
		defer mgr.Close()
		mgr.SetScopeCallbacks(nil, func(_ int64, _ int64, _ string, _ string, _ string, _ []string) {
			notified.Store(true)
		})

		sc := newSharedConn(connKey{Fingerprint: "fp-rb", Username: "ubuntu", SharedID: 1})
		sc.instanceToken = strings.Repeat("5", 64)
		sc.hostRefs[h.ID] = &hostRef{HostID: h.ID, OwnerID: u.ID, CorralUser: "alice"}
		mgr.mu.Lock()
		mgr.conns[sc.key] = sc
		mgr.hostConn[h.ID] = sc.key
		mgr.mu.Unlock()

		refs := []*hostRef{{HostID: h.ID, OwnerID: u.ID, CorralUser: "alice"}}
		ok := mgr.attemptPostUpdateRollback(sc, refs, "0.3.3", 3000, "0.3.1", 1000, "", home, int64(os.Getuid()), stateDir, filepath.Join(stateDir, "corrald.sock"), "555555555556")
		if ok {
			t.Fatal("attemptPostUpdateRollback returned true for out-of-scope rollback candidate")
		}
		if serveCalled.Load() {
			t.Fatal("attemptPostUpdateRollback started out-of-scope rollback candidate 2000 without consent!")
		}
		if p := mgr.getColdStartPending(h.ID); p == nil || p.ManifestHash != highHash {
			t.Fatalf("expected coldStartPending recorded for rollback candidate with highHash, got %+v", p)
		}
		deadline := time.Now().Add(1 * time.Second)
		for time.Now().Before(deadline) && !notified.Load() {
			time.Sleep(10 * time.Millisecond)
		}
		if !notified.Load() {
			t.Fatal("expected scope consent notification when crash rollback candidate exceeded consented scope")
		}
	})
}

// TestReview1Item8_LegacyDaemonSharedHomeChallengeAndIsolatedFailedJSON verifies Review #8:
//  1. When a legacy daemon reports instance_token without boot_id or
//     runtime_token_path, a clone sharing the NFS home token file (with no live
//     local daemon listening on the socket) MUST NOT attach via home token alone.
//  2. Two clones sharing machine-id and an NFS home directory MUST NOT let one
//     clone's failed.json entry blacklist releases on the other clone.
func TestReview1Item8_LegacyDaemonSharedHomeChallengeAndIsolatedFailedJSON(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}
	ctx := context.Background()

	t.Run("legacy_daemon_shared_home_requires_live_token_challenge", func(t *testing.T) {
		const mid = "88888888888888888888888888888888"
		tokA := strings.Repeat("8", 64)
		// Legacy daemon on Clone A: reports instance_token, NO boot_id / runtime_token_path / hostname.
		dA := startFakeMachineDaemon(t, "LEGACY-A", mid, tokA, 2000)

		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		uA, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
		uB, _ := st.CreateUser(ctx, "bob", "Bob", "hash", "user")

		home := t.TempDir()
		srvA := testutil.StartSSHServer(t, "ubuntu", "pass-a", home)
		srvB := testutil.StartSSHServer(t, "ubuntu", "pass-b", home)
		// Clone B has NO local daemon listening on the NFS socket!
		srvB.HandleChannel(func(nc ssh.NewChannel) bool {
			if nc.ChannelType() == "direct-streamlocal@openssh.com" {
				_ = nc.Reject(ssh.ConnectionFailed, "connection refused: no daemon on clone B")
				return true
			}
			return false
		})

		dialSSH := func(addr, pass string) *ssh.Client {
			c, derr := ssh.Dial("tcp", addr, &ssh.ClientConfig{
				User:            "ubuntu",
				Auth:            []ssh.AuthMethod{ssh.Password(pass)},
				HostKeyCallback: ssh.InsecureIgnoreHostKey(),
				Timeout:         5 * time.Second,
			})
			if derr != nil {
				t.Fatal(derr)
			}
			t.Cleanup(func() { _ = c.Close() })
			return c
		}
		sshA := dialSSH(srvA.Addr.String(), "pass-a")
		sshB := dialSSH(srvB.Addr.String(), "pass-b")

		const sharedFP = "SHA256:legacy-nfs-fp"
		const sshUser = "ubuntu"
		hA, _ := st.CreateHost(ctx, &store.Host{OwnerID: uA.ID, Name: "leg-a", Address: "127.0.0.1", Port: srvA.Addr.Port, Username: sshUser})
		hB, _ := st.CreateHost(ctx, &store.Host{OwnerID: uB.ID, Name: "leg-b", Address: "127.0.0.1", Port: srvB.Addr.Port, Username: sshUser})

		mb, _ := proto.MarshalManifest(proto.DefaultManifest())
		mHash, _ := proto.ManifestSHA256(proto.DefaultManifest())
		dist := &Dist{Version: "0.3.2", Release: 2000, Manifest: proto.DefaultManifest(), ManifestHash: mHash}
		consentBy := uA.ID
		for _, hid := range []int64{hA.ID, hB.ID} {
			_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
				HostID: hid, State: StateStopped, ConsentBy: &consentBy, ConsentAt: time.Now().Unix(),
				BoundFingerprint: sharedFP, BoundUsername: sshUser, BoundGateway: "gw-test.local",
				ManifestJSON: string(mb), Version: "0.3.2", Release: 2000, MachineID: mid[:12], SocketPath: dA.sockPath,
			})
		}

		stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", mid[:12])
		mgr := NewManager(ManagerConfig{
			Store:     st,
			Dist:      dist,
			GatewayID: "gw-test.local",
			SSH: &stubSSHProvider{
				bindings: map[int64][2]string{hA.ID: {sshUser, sharedFP}, hB.ID: {sshUser, sharedFP}},
				acquire: func(_ context.Context, _ int64, hostID int64) (*ssh.Client, func(), string, string, error) {
					if hostID == hA.ID {
						return sshA, func() {}, sharedFP, sshUser, nil
					}
					if hostID == hB.ID {
						return sshB, func() {}, sharedFP, sshUser, nil
					}
					return nil, nil, "", "", ErrNotConnected
				},
			},
			ProbeOverride: func(_ context.Context, _ *ssh.Client) (*HostProbe, error) {
				return &HostProbe{
					OS: "Linux", Arch: "amd64", Home: home, HomeWritable: true, FreeKB: 100000,
					MachineID: mid[:12], VerifiedMachineID: mid,
					StateDir: stateDir, SocketPath: dA.sockPath, HasSymlink: true,
				}, nil
			},
			InstanceTokenOverride: func(_ context.Context, _ *ssh.Client, _ string) (string, error) {
				// Shared NFS home returns Clone A's token for BOTH sshA and sshB!
				return tokA, nil
			},
		})
		defer mgr.Close()

		mgr.OnHostConnected(ctx, uA.ID, hA.ID, "alice", sharedFP, sshUser, sshA)
		scA := mgr.sharedConnForHost(hA.ID, sharedFP, sshUser)
		if scA == nil {
			t.Fatal("expected hostA attached to legacy daemon dA")
		}

		// Clone B has NO running daemon (streamlocal refused), only reads tokA via shared NFS home.
		mgr.OnHostConnected(ctx, uB.ID, hB.ID, "bob", sharedFP, sshUser, sshB)
		if scB := mgr.sharedConnForHost(hB.ID, sharedFP, sshUser); scB == scA {
			t.Fatal("Clone B with no running daemon attached to Clone A's legacy daemon via shared NFS home token!")
		}
	})

	t.Run("shared_nfs_failed_json_isolated_by_boot_id", func(t *testing.T) {
		sharedHome := t.TempDir()
		stateDir := filepath.Join(sharedHome, ".local", "state", "corral", "corrald", "888888888888")
		libDir := filepath.Join(sharedHome, ".local", "lib", "corral")
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(libDir, 0o700); err != nil {
			t.Fatal(err)
		}
		srvA := testutil.StartSSHServer(t, "ubuntu", "pass-a", sharedHome)
		srvB := testutil.StartSSHServer(t, "ubuntu", "pass-b", sharedHome)
		dial := func(addr, pass string) *ssh.Client {
			c, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
				User: "ubuntu", Auth: []ssh.AuthMethod{ssh.Password(pass)},
				HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			return c
		}
		sshA := dial(srvA.Addr.String(), "pass-a")
		sshB := dial(srvB.Addr.String(), "pass-b")

		failedPath := filepath.Join(stateDir, "failed.json")
		probe := &HostProbe{
			OS: "Linux", Arch: "amd64", Home: sharedHome, UID: strconv.Itoa(os.Getuid()),
			MachineID: "888888888888", LibDir: libDir, StateDir: stateDir,
			FailedJSON: failedPath, HasSymlink: true,
			Versions: []string{"corrald-0.3.2-2000", "corrald-0.3.3-3000"},
		}

		mgr := NewManager(ManagerConfig{
			GatewayID: "gw-1",
			HostRuntimeIDOverride: func(_ context.Context, c *ssh.Client) (string, string, error) {
				if c == sshA {
					return "boot-clone-aaaa", "clone-a", nil
				}
				return "boot-clone-bbbb", "clone-b", nil
			},
		})
		defer mgr.Close()

		// Clone A records release 3000 failed in the shared NFS failed.json.
		if err := mgr.recordFailedOnHost(ctx, sshA, nil, sharedHome, int64(os.Getuid()), failedPath, 3000, "crash_loop"); err != nil {
			t.Fatalf("recordFailedOnHost: %v", err)
		}

		// Clone A MUST skip 3000 and pick 2000.
		_, candA, _, err := mgr.resolveStartBinary(ctx, sshA, probe, 0, "", "", nil, nil, StartSelectOptions{})
		if err != nil {
			t.Fatalf("resolveStartBinary clone A: %v", err)
		}
		if candA.Release != 2000 {
			t.Fatalf("clone A selected release %d, want 2000 (3000 failed on clone A)", candA.Release)
		}

		// Clone B (different boot_id, same shared NFS failed.json) MUST NOT be poisoned by Clone A and picks 3000.
		_, candB, _, err := mgr.resolveStartBinary(ctx, sshB, probe, 0, "", "", nil, nil, StartSelectOptions{})
		if err != nil {
			t.Fatalf("resolveStartBinary clone B: %v", err)
		}
		if candB.Release != 3000 {
			t.Fatalf("clone B selected release %d, want 3000 (Clone A's failed.json entry poisoned Clone B!)", candB.Release)
		}
	})
}

// TestReview1Item11_UninstallSuccessDoesNotClearOtherCloneRemovePending verifies Review #11:
// when two independent clones sharing (fp, sshUser) are both in remove_pending,
// completing uninstall on clone A MUST NOT reset clone B's remove_pending row to off.
func TestReview1Item11_UninstallSuccessDoesNotClearOtherCloneRemovePending(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	uA, err := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	if err != nil {
		t.Fatal(err)
	}
	uB, err := st.CreateUser(ctx, "bob", "Bob", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	hA, err := st.CreateHost(ctx, &store.Host{OwnerID: uA.ID, Name: "clone-a", Address: "10.0.1.1", Port: 22, Username: "ubuntu"})
	if err != nil {
		t.Fatal(err)
	}
	hB, err := st.CreateHost(ctx, &store.Host{OwnerID: uB.ID, Name: "clone-b", Address: "10.0.1.2", Port: 22, Username: "ubuntu"})
	if err != nil {
		t.Fatal(err)
	}

	const fp = "SHA256:shared-clone-fp"
	const sshUser = "ubuntu"
	acctKey := store.CorraldAccountKey(fp, sshUser)
	// Clone A and Clone B have distinct instance_ids (while sharing pending_remove_account).
	if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID:               hA.ID,
		State:                StateRemovePending,
		BoundFingerprint:     fp,
		BoundUsername:        sshUser,
		BoundGateway:         "gw-1",
		PendingRemoveAccount: acctKey,
		InstanceID:           "inst-clone-a",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID:               hB.ID,
		State:                StateRemovePending,
		BoundFingerprint:     fp,
		BoundUsername:        sshUser,
		BoundGateway:         "gw-1",
		PendingRemoveAccount: acctKey,
		InstanceID:           "inst-clone-b",
	}); err != nil {
		t.Fatal(err)
	}
	// Sibling record hA2 on the EXACT same instance as Clone A SHOULD be reset.
	hA2, err := st.CreateHost(ctx, &store.Host{OwnerID: uB.ID, Name: "clone-a-sibling", Address: "10.0.1.1", Port: 22, Username: "ubuntu"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID:               hA2.ID,
		State:                StateRemovePending,
		BoundFingerprint:     fp,
		BoundUsername:        sshUser,
		BoundGateway:         "gw-1",
		PendingRemoveAccount: acctKey,
		InstanceID:           "inst-clone-a",
	}); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerConfig{Store: st, GatewayID: "gw-1"})
	defer mgr.Close()

	// Clone A finishes uninstall and resets only Clone A's verified instance.
	mgr.resetHostsOff(fp, sshUser, []int64{hA.ID}, "op-clone-a")

	chA, err := st.CorraldHostByID(ctx, hA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if chA.State != StateOff {
		t.Fatalf("clone A state = %q, want %q", chA.State, StateOff)
	}
	chA2, err := st.CorraldHostByID(ctx, hA2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if chA2.State != StateOff {
		t.Fatalf("same-instance sibling A2 state = %q, want %q", chA2.State, StateOff)
	}

	chB, err := st.CorraldHostByID(ctx, hB.ID)
	if err != nil {
		t.Fatal(err)
	}
	if chB.State != StateRemovePending {
		t.Fatalf("independent clone B state = %q, want %q (Clone A uninstall cleared Clone B's remove_pending!)", chB.State, StateRemovePending)
	}
	if chB.PendingRemoveAccount != acctKey {
		t.Fatalf("clone B pending_remove_account = %q, want %q", chB.PendingRemoveAccount, acctKey)
	}
}
