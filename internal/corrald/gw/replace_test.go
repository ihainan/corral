package gw

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

func TestInstallCommandFlags(t *testing.T) {
	normal := InstallCommand("/tmp/stage/corrald", "/tmp/stage", "0123456789abcdef", "gw.prod", "alice", InstallOptions{})
	if strings.Contains(normal, "--replace") || strings.Contains(normal, "--upgrade") {
		t.Fatalf("normal InstallCommand must not include --replace or --upgrade:\n%s", normal)
	}

	upgrade := InstallCommand("/tmp/stage/corrald", "/tmp/stage", "0123456789abcdef", "gw.prod", "alice", InstallOptions{Upgrade: true})
	if !strings.Contains(upgrade, "--upgrade") || strings.Contains(upgrade, "--replace") {
		t.Fatalf("upgrade InstallCommand must include --upgrade and not --replace:\n%s", upgrade)
	}

	replace := InstallCommand("/tmp/stage/corrald", "/tmp/stage", "0123456789abcdef", "gw.prod", "alice", InstallOptions{Replace: true})
	if !strings.Contains(replace, "--replace") || strings.Contains(replace, "--upgrade") {
		t.Fatalf("replace InstallCommand must include --replace and not --upgrade:\n%s", replace)
	}
}

// TestRunUpdateOpReplaceFlagPassing verifies that Manager.StartUpdate passes
// --replace to `corrald install` ONLY when replace=true, and omits --replace
// during non-replace cold-start updates and hot updates (--upgrade).
func TestRunUpdateOpReplaceFlagPassing(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}

	cases := []struct {
		name        string
		initial     string
		replace     bool
		liveDaemon  bool
		wantReplace bool
		wantUpgrade bool
	}{
		{
			name:        "replace_true_passes_replace_flag",
			initial:     StateIncompatible,
			replace:     true,
			liveDaemon:  false,
			wantReplace: true,
			wantUpgrade: false,
		},
		{
			name:        "cold_start_update_omits_replace_flag",
			initial:     StateStopped,
			replace:     false,
			liveDaemon:  false,
			wantReplace: false,
			wantUpgrade: false,
		},
		{
			name:        "hot_update_passes_upgrade_not_replace",
			initial:     StateRunning,
			replace:     false,
			liveDaemon:  true,
			wantReplace: false,
			wantUpgrade: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			const (
				sshUser = "alice"
				mid     = "001122334455"
			)
			libDir := filepath.Join(home, ".local", "lib", "corral")
			stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", mid)
			if err := os.MkdirAll(libDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			sockPath := filepath.Join(stateDir, "corrald.sock")
			uidStr := strconv.Itoa(os.Getuid())

			srv := testutil.StartSSHServer(t, sshUser, "pass", home)
			realExec := testutil.ShellExec(home, func(string) bool { return true })
			var mu sync.Mutex
			var installCmds []string
			writeReply := func(out string, rc uint32) func(ch ssh.Channel) {
				return func(ch ssh.Channel) {
					defer ch.Close()
					_, _ = ch.Write([]byte(out))
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{rc}))
				}
			}
			srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
				switch {
				case strings.Contains(cmd, " selftest"):
					return writeReply("result=ok\nsocket="+sockPath+"\n", 0)
				case strings.Contains(cmd, " install "):
					mu.Lock()
					installCmds = append(installCmds, cmd)
					mu.Unlock()
					// Return a terminal error after recording the exact command so
					// we don't need a full daemon handoff/serve socket for this check.
					return writeReply("error=install_recorded\ndetail=stop test here\n", 1)
				case strings.Contains(cmd, " clean-stage "):
					return writeReply("result=ok\n", 0)
				case strings.Contains(cmd, " stop"):
					return writeReply("result=ok\nstopped=true\n", 0)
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

			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			ctx := context.Background()
			u, err := st.CreateUser(ctx, "admin", "Admin", "hash", "admin")
			if err != nil {
				t.Fatal(err)
			}
			h, err := st.CreateHost(ctx, &store.Host{
				OwnerID: u.ID, Name: "box", Address: "127.0.0.1", Port: srv.Addr.Port, Username: sshUser, Auth: "password",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.PinHostKey(ctx, u.ID, h.ID, &store.HostKey{
				KeyType: "ssh-ed25519", KeyData: []byte("k1"), Fingerprint: "fp-1",
			}); err != nil {
				t.Fatal(err)
			}

			fakeBin := filepath.Join(t.TempDir(), "corrald")
			if err := os.WriteFile(fakeBin, []byte("fake-corrald-bin"), 0o700); err != nil {
				t.Fatal(err)
			}
			m := proto.DefaultManifest()
			mHash, _ := proto.ManifestSHA256(m)
			mJSON, _ := proto.MarshalManifest(m)
			dist := &Dist{
				Version:      "0.3.1",
				Release:      1000,
				Manifest:     m,
				ManifestHash: mHash,
				Binaries:     map[string]*ArchBinary{"amd64": {Arch: "amd64", Path: fakeBin, SHA256: "deadbeef"}},
			}

			if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
				HostID:           h.ID,
				State:            tc.initial,
				BoundFingerprint: "fp-1",
				BoundUsername:    sshUser,
				BoundGateway:     "gw-prod",
				ManifestJSON:     string(mJSON),
				Version:          "0.3.2",
				Release:          2000,
			}); err != nil {
				t.Fatal(err)
			}

			mgr := NewManager(ManagerConfig{
				Store:             st,
				Dist:              dist,
				GatewayID:         "gw-prod",
				BusyRetryInterval: 10 * time.Millisecond,
				BusyMaxRetries:    0,
				VerifySHA256Hook:  func(string) string { return "deadbeef" },
				ProbeOverride: func(context.Context, *ssh.Client) (*HostProbe, error) {
					return &HostProbe{
						OS: "Linux", Machine: "x86_64", Arch: "amd64", UID: uidStr,
						Home: home, HomeWritable: true, FreeKB: 100000, MachineID: mid,
						HasSymlink:    true,
						CurrentTarget: "corrald-0.3.2-2000/corrald",
						Versions:      []string{"corrald-0.3.2-2000"},
						LibDir:        libDir,
						CurrentBin:    filepath.Join(libDir, "corrald"),
						StateDir:      stateDir,
						FailedJSON:    filepath.Join(stateDir, "failed.json"),
						SocketPath:    sockPath,
					}, nil
				},
				SSH: &stubSSHProvider{
					bindings: map[int64][2]string{h.ID: {sshUser, "fp-1"}},
					acquire: func(context.Context, int64, int64) (*ssh.Client, func(), string, string, error) {
						return sshClient, func() {}, "fp-1", sshUser, nil
					},
				},
			})
			defer mgr.Close()

			if tc.liveDaemon {
				c1, c2 := net.Pipe()
				defer c1.Close()
				defer c2.Close()
				cl := NewClient(c1, nil)
				defer cl.Close()
				key := connKey{Fingerprint: "fp-1", Username: sshUser}
				sc := newSharedConn(key)
				sc.client = cl
				sc.hello = &proto.HelloResult{Version: "0.3.0", Release: 900, Manifest: m}
				mgr.mu.Lock()
				mgr.conns[key] = sc
				mgr.hostConn[h.ID] = key
				mgr.mu.Unlock()
			}

			if _, err := mgr.StartUpdate(ctx, u.ID, h.ID, "admin", mHash, tc.replace); err != nil {
				t.Fatalf("StartUpdate(replace=%v): %v", tc.replace, err)
			}
			if err := mgr.WaitOpsIdle(ctx); err != nil {
				t.Fatalf("WaitOpsIdle: %v", err)
			}

			mu.Lock()
			got := append([]string(nil), installCmds...)
			mu.Unlock()
			if len(got) != 1 {
				t.Fatalf("expected 1 install command, got %d: %v", len(got), got)
			}
			hasReplace := strings.Contains(got[0], "--replace")
			hasUpgrade := strings.Contains(got[0], "--upgrade")
			if hasReplace != tc.wantReplace || hasUpgrade != tc.wantUpgrade {
				t.Fatalf("install command flags mismatch: got replace=%v upgrade=%v, want replace=%v upgrade=%v\ncmd:\n%s",
					hasReplace, hasUpgrade, tc.wantReplace, tc.wantUpgrade, got[0])
			}
		})
	}
}

// TestStageAndInstallReplaceUnsupportedOldBinary verifies that if the gateway's
// bundled corrald binary is too old and rejects --replace with invalid_args,
// StageAndInstallWithRetry fails loudly with Code="unsupported_replace" (never
// silently succeeding) and cleans up the staging directory.
func TestStageAndInstallReplaceUnsupportedOldBinary(t *testing.T) {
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

	srv := testutil.StartSSHServer(t, sshUser, "pass", home)
	realExec := testutil.ShellExec(home, func(string) bool { return true })
	var cleanCalled bool
	writeReply := func(out string, rc uint32) func(ch ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = ch.Write([]byte(out))
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{rc}))
		}
	}
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		switch {
		case strings.Contains(cmd, " selftest"):
			return writeReply("result=ok\nsocket="+filepath.Join(stateDir, "corrald.sock")+"\n", 0)
		case strings.Contains(cmd, " install "):
			return writeReply("error=invalid_args\ndetail=flag provided but not defined: -replace\n", 2)
		case strings.Contains(cmd, " clean-stage "):
			cleanCalled = true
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

	fakeBin := filepath.Join(t.TempDir(), "corrald")
	if err := os.WriteFile(fakeBin, []byte("old-corrald-bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := &ArchBinary{Arch: "amd64", Path: fakeBin, SHA256: "deadbeef"}
	dist := &Dist{Version: "0.3.1", Release: 1000, Binaries: map[string]*ArchBinary{"amd64": bin}}
	probe := &HostProbe{
		OS: "Linux", Arch: "amd64", UID: strconv.Itoa(os.Getuid()),
		Home: home, HomeWritable: true, FreeKB: 100000, MachineID: mid,
		LibDir: libDir, CurrentBin: filepath.Join(libDir, "corrald"),
		StateDir: stateDir, SocketPath: filepath.Join(stateDir, "corrald.sock"),
	}

	// Mutually exclusive Upgrade+Replace rejected before touching the host.
	_, badFail := StageAndInstallWithRetry(
		context.Background(), sshClient, dist, probe, bin,
		"0011223344556677", "gw.prod", "alice", InstallOptions{Upgrade: true, Replace: true},
		BusyRetryPolicy{}, nil, nil, func(string) string { return "deadbeef" },
	)
	if badFail == nil || badFail.Code != "invalid_args" {
		t.Fatalf("expected invalid_args for mutually exclusive Upgrade+Replace, got %+v", badFail)
	}

	// Old corrald rejecting --replace surfaces explicit unsupported_replace error and cleans stage.
	_, fail := StageAndInstallWithRetry(
		context.Background(), sshClient, dist, probe, bin,
		"0011223344556678", "gw.prod", "alice", InstallOptions{Replace: true},
		BusyRetryPolicy{}, nil, nil, func(string) string { return "deadbeef" },
	)
	if fail == nil || fail.Code != "unsupported_replace" {
		t.Fatalf("expected unsupported_replace failure, got %+v", fail)
	}
	if !strings.Contains(fail.Detail, "--replace") || !strings.Contains(fail.Detail, "CORRAL_CORRALD_DIR") {
		t.Fatalf("expected actionable detail mentioning --replace and CORRAL_CORRALD_DIR, got %q", fail.Detail)
	}
	if !cleanCalled {
		t.Fatal("expected staging directory cleanup to run after unsupported --replace failure")
	}
}
