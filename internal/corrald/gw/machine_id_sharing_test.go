package gw

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

type fakeMachineDaemon struct {
	sockPath string
	ln       net.Listener

	mu               sync.Mutex
	label            string
	machineID        string // returned in HelloResult.MachineID
	instanceToken    string // returned in HelloResult.InstanceToken (empty simulates legacy corrald)
	bootID           string
	hostname         string
	runtimeTokenPath string
	release          int64
	locateCalls      int
	helloCalls       int
	conns            []net.Conn
}

func startFakeMachineDaemon(t *testing.T, label, machineID, instanceToken string, release int64) *fakeMachineDaemon {
	t.Helper()
	// Keep socket path under Unix sun_path limit while honoring TMPDIR/GOTMPDIR.
	dir, err := os.MkdirTemp("", "tok*")
	if err != nil {
		t.Fatal(err)
	}
	if len(filepath.Join(dir, "d.sock")) > 95 {
		_ = os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "tok*")
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	return startFakeMachineDaemonAt(t, filepath.Join(dir, "d.sock"), label, machineID, instanceToken, release)
}

func startFakeMachineDaemonAt(t *testing.T, sock, label, machineID, instanceToken string, release int64) *fakeMachineDaemon {
	t.Helper()
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeMachineDaemon{
		sockPath:      sock,
		ln:            ln,
		label:         label,
		machineID:     machineID,
		instanceToken: instanceToken,
		release:       release,
	}
	t.Cleanup(d.Stop)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			d.mu.Lock()
			d.conns = append(d.conns, c)
			d.mu.Unlock()
			go d.serve(c)
		}
	}()
	return d
}

func (d *fakeMachineDaemon) Stop() {
	_ = d.ln.Close()
	d.mu.Lock()
	for _, c := range d.conns {
		_ = c.Close()
	}
	d.conns = nil
	d.mu.Unlock()
}

func (d *fakeMachineDaemon) serve(c net.Conn) {
	defer c.Close()
	for {
		var req proto.Request
		if err := proto.ReadJSON(c, &req); err != nil {
			return
		}
		switch req.Method {
		case proto.MethodDaemonHello:
			d.mu.Lock()
			d.helloCalls++
			mid := d.machineID
			tok := d.instanceToken
			bootID := d.bootID
			hostname := d.hostname
			rtPath := d.runtimeTokenPath
			rel := d.release
			d.mu.Unlock()
			res, _ := json.Marshal(proto.HelloResult{
				Version:          "0.3.2",
				Release:          rel,
				Protocol:         proto.Protocol,
				Epoch:            "ep-" + d.label,
				PID:              os.Getpid(),
				Manifest:         proto.DefaultManifest(),
				State:            proto.StateRunning,
				Features:         proto.DefaultFeatures(),
				MachineID:        mid,
				InstanceToken:    tok,
				BootID:           bootID,
				Hostname:         hostname,
				RuntimeTokenPath: rtPath,
			})
			_ = proto.WriteJSON(c, proto.Response{ID: req.ID, Result: res})
		case proto.MethodDaemonResume:
			res, _ := json.Marshal(proto.ResumeResult{Epoch: "ep-" + d.label})
			_ = proto.WriteJSON(c, proto.Response{ID: req.ID, Result: res})
		case proto.MethodDaemonHealth:
			res, _ := json.Marshal(proto.HealthResult{
				Caps: map[string]string{"locate": "ok", "tails": "ok", "watch": "ok"},
				PID:  os.Getpid(),
			})
			_ = proto.WriteJSON(c, proto.Response{ID: req.ID, Result: res})
		case proto.MethodAgentLocate:
			d.mu.Lock()
			d.locateCalls++
			lbl := d.label
			d.mu.Unlock()
			res, _ := json.Marshal(proto.AgentLocateResult{Out: []byte("from-" + lbl)})
			_ = proto.WriteJSON(c, proto.Response{ID: req.ID, Result: res})
		case proto.MethodDaemonForget:
			res, _ := json.Marshal(proto.ForgetResult{RemainingClients: 1})
			_ = proto.WriteJSON(c, proto.Response{ID: req.ID, Result: res})
		default:
			_ = proto.WriteJSON(c, proto.Response{
				ID:    req.ID,
				Error: &proto.RPCError{Code: proto.ErrMethodNotFound, Message: req.Method},
			})
		}
	}
}

func (d *fakeMachineDaemon) locates() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.locateCalls
}

type twoHostHarness struct {
	mgr      *Manager
	store    *store.Store
	dist     *Dist
	userA    int64
	userB    int64
	hostA    int64
	hostB    int64
	sshA     *ssh.Client
	sshB     *ssh.Client
	fp       string
	sshUsr   string
	stateDir string

	mu    sync.Mutex
	tokA  string
	tokB  string
	errA  error
	errB  error
	sockA string
	sockB string
}

func (h *twoHostHarness) setHostTokens(tokA, tokB string, errA, errB error) {
	h.mu.Lock()
	h.tokA = tokA
	h.tokB = tokB
	h.errA = errA
	h.errB = errB
	h.mu.Unlock()
}

func (h *twoHostHarness) setHostSockets(sockA, sockB string) {
	h.mu.Lock()
	h.sockA = sockA
	h.sockB = sockB
	h.mu.Unlock()
}

func setupTwoFakeHosts(
	t *testing.T,
	daemonA, daemonB *fakeMachineDaemon,
	sshMachineIDA, sshMachineIDB string,
	sshTokenA, sshTokenB string,
	tokenErrA, tokenErrB error,
) *twoHostHarness {
	return setupTwoFakeHostsOpt(t, daemonA, daemonB, sshMachineIDA, sshMachineIDB, sshTokenA, sshTokenB, tokenErrA, tokenErrB, true, true)
}

func setupTwoFakeHostsOpt(
	t *testing.T,
	daemonA, daemonB *fakeMachineDaemon,
	sshMachineIDA, sshMachineIDB string,
	sshTokenA, sshTokenB string,
	tokenErrA, tokenErrB error,
	seedHostB, verifyHostB bool,
) *twoHostHarness {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ctx := context.Background()
	uA, err := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	if err != nil {
		t.Fatal(err)
	}
	uB, err := st.CreateUser(ctx, "bob", "Bob", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}

	homeA := t.TempDir()
	homeB := t.TempDir()
	srvA := testutil.StartSSHServer(t, "ubuntu", "pass-a", homeA)
	srvB := testutil.StartSSHServer(t, "ubuntu", "pass-b", homeB)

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

	// Both hosts share the EXACT same host key fingerprint, SSH username, and
	// remote stateDir path (simulating cloned VMs / container images).
	const sharedFP = "SHA256:cloned-host-key-fingerprint"
	const sshUser = "ubuntu"
	shortMIDA := sshMachineIDA
	if len(shortMIDA) > 12 {
		shortMIDA = shortMIDA[:12]
	}
	if shortMIDA == "" {
		shortMIDA = "aabbccddeeff"
	}
	shortMIDB := sshMachineIDB
	if len(shortMIDB) > 12 {
		shortMIDB = shortMIDB[:12]
	}
	if shortMIDB == "" {
		shortMIDB = "aabbccddeeff"
	}
	stateDirA := "/home/ubuntu/.local/state/corral/corrald/" + shortMIDA
	stateDirB := "/home/ubuntu/.local/state/corral/corrald/" + shortMIDB

	hA, err := st.CreateHost(ctx, &store.Host{
		OwnerID: uA.ID, Name: "clone-a", Address: "127.0.0.1", Port: srvA.Addr.Port, Username: sshUser, Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	hB, err := st.CreateHost(ctx, &store.Host{
		OwnerID: uB.ID, Name: "clone-b", Address: "127.0.0.1", Port: srvB.Addr.Port, Username: sshUser, Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}

	mb, _ := proto.MarshalManifest(proto.DefaultManifest())
	mHash, _ := proto.ManifestSHA256(proto.DefaultManifest())
	dist := &Dist{Version: "0.3.2", Release: 2000, Manifest: proto.DefaultManifest(), ManifestHash: mHash}

	for _, entry := range []struct {
		hostID int64
		sock   string
		mid    string
		seed   bool
		verify bool
	}{
		{hA.ID, daemonA.sockPath, shortMIDA, true, true},
		{hB.ID, daemonB.sockPath, shortMIDB, seedHostB, verifyHostB},
	} {
		if entry.seed {
			if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
				HostID:           entry.hostID,
				State:            StateRunning,
				BoundFingerprint: sharedFP,
				BoundUsername:    sshUser,
				BoundGateway:     "gw-clone.local",
				ManifestJSON:     string(mb),
				Version:          "0.3.2",
				Release:          2000,
				MachineID:        entry.mid,
				SocketPath:       entry.sock,
			}); err != nil {
				t.Fatal(err)
			}
		}
		if entry.verify {
			_ = st.RecordSSHVerified(ctx, entry.hostID, sharedFP, sshUser)
		}
	}

	h := &twoHostHarness{
		store:    st,
		dist:     dist,
		userA:    uA.ID,
		userB:    uB.ID,
		hostA:    hA.ID,
		hostB:    hB.ID,
		sshA:     sshA,
		sshB:     sshB,
		fp:       sharedFP,
		sshUsr:   sshUser,
		stateDir: stateDirA,
		tokA:     sshTokenA,
		tokB:     sshTokenB,
		errA:     tokenErrA,
		errB:     tokenErrB,
		sockA:    daemonA.sockPath,
		sockB:    daemonB.sockPath,
	}

	sshProv := &stubSSHProvider{
		bindings: map[int64][2]string{
			hA.ID: {sshUser, sharedFP},
			hB.ID: {sshUser, sharedFP},
		},
		acquire: func(_ context.Context, _ int64, hostID int64) (*ssh.Client, func(), string, string, error) {
			if hostID == hA.ID {
				return sshA, func() {}, sharedFP, sshUser, nil
			}
			if hostID == hB.ID {
				return sshB, func() {}, sharedFP, sshUser, nil
			}
			return nil, nil, "", "", ErrNotConnected
		},
	}

	mgr := NewManager(ManagerConfig{
		Store:           st,
		Dist:            dist,
		GatewayID:       "gw-clone.local",
		SSH:             sshProv,
		HealthInterval:  time.Hour,
		RestartBackoffs: []time.Duration{time.Hour},
		InstanceTokenOverride: func(_ context.Context, c *ssh.Client, tokenPath string) (string, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if c == sshA {
				if tokenPath != stateDirA+"/"+daemon.InstanceTokenFileName {
					return "", os.ErrNotExist
				}
				return h.tokA, h.errA
			}
			if c == sshB {
				if tokenPath != stateDirB+"/"+daemon.InstanceTokenFileName {
					return "", os.ErrNotExist
				}
				return h.tokB, h.errB
			}
			return "", os.ErrNotExist
		},
		ProbeOverride: func(_ context.Context, c *ssh.Client) (*HostProbe, error) {
			h.mu.Lock()
			sA, sB := h.sockA, h.sockB
			h.mu.Unlock()
			if c == sshA {
				return &HostProbe{
					OS: "Linux", Machine: "x86_64", Arch: "amd64",
					Home: "/home/ubuntu", HomeWritable: true, HasSymlink: true,
					MachineID: shortMIDA, VerifiedMachineID: sshMachineIDA,
					StateDir:          stateDirA,
					InstanceTokenPath: stateDirA + "/" + daemon.InstanceTokenFileName,
					SocketPath:        sA,
				}, nil
			}
			return &HostProbe{
				OS: "Linux", Machine: "x86_64", Arch: "amd64",
				Home: "/home/ubuntu", HomeWritable: true, HasSymlink: true,
				MachineID: shortMIDB, VerifiedMachineID: sshMachineIDB,
				StateDir:          stateDirB,
				InstanceTokenPath: stateDirB + "/" + daemon.InstanceTokenFileName,
				SocketPath:        sB,
			}, nil
		},
	})
	t.Cleanup(func() { mgr.Close() })
	h.mgr = mgr
	return h
}

func TestParseMachineIDAndProbeFallback(t *testing.T) {
	// 1. Primary /etc/machine-id wins.
	out1 := []byte("etc_mid=0123456789abcdef0123456789abcdef\ndbus_mid=fedcba9876543210fedcba9876543210\nresult=ok\n")
	if got := ParseMachineID(out1); got != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("primary etc_mid: got %q", got)
	}

	// 2. Missing or invalid /etc/machine-id falls back to /var/lib/dbus/machine-id.
	out2 := []byte("etc_mid=uninitialized\ndbus_mid=FEDCBA98-7654-3210-FEDC-BA9876543210\nresult=ok\n")
	if got := ParseMachineID(out2); got != "fedcba9876543210fedcba9876543210" {
		t.Fatalf("dbus fallback: got %q", got)
	}

	// 3. Neither file present -> unknown ("").
	out3 := []byte("result=ok\n")
	if got := ParseMachineID(out3); got != "" {
		t.Fatalf("missing both: got %q, want empty", got)
	}

	// 4. ParseProbe sets VerifiedMachineID from files, but leaves it empty on hostname fallback.
	probeWithFile, err := ParseProbe([]byte("os=Linux\nmachine=x86_64\nuid=1000\nhome=/home/u\netc_mid=aaaa1111bbbb2222cccc3333dddd4444\nhostname=box1\nresult=ok\n"))
	if err != nil {
		t.Fatal(err)
	}
	if probeWithFile.VerifiedMachineID != "aaaa1111bbbb2222cccc3333dddd4444" || probeWithFile.MachineID != "aaaa1111bbbb" {
		t.Fatalf("probe with etc_mid: got mid=%q verified=%q", probeWithFile.MachineID, probeWithFile.VerifiedMachineID)
	}
	if probeWithFile.InstanceTokenPath != "/home/u/.local/state/corral/corrald/aaaa1111bbbb/instance-token" {
		t.Fatalf("unexpected InstanceTokenPath: %q", probeWithFile.InstanceTokenPath)
	}

	probeHostnameOnly, err := ParseProbe([]byte("os=Linux\nmachine=x86_64\nuid=1000\nhome=/home/u\nhostname=cloned-box\nresult=ok\n"))
	if err != nil {
		t.Fatal(err)
	}
	if probeHostnameOnly.MachineID == "" {
		t.Fatal("expected layout MachineID from hostname fallback")
	}
	if probeHostnameOnly.VerifiedMachineID != "" {
		t.Fatalf("hostname fallback must NOT produce VerifiedMachineID, got %q", probeHostnameOnly.VerifiedMachineID)
	}
}

func TestSharedConnSameMachineIDDifferentTokensNotShared(t *testing.T) {
	// Cloned VMs / containers: IDENTICAL fingerprint, username, and machine-id,
	// but each running corrald instance has its own distinct runtime token.
	const sameMID = "11111111111111111111111111111111"
	tokA := strings.Repeat("a", 64)
	tokB := strings.Repeat("b", 64)
	dA := startFakeMachineDaemon(t, "CLONE-A", sameMID, tokA, 2000)
	dB := startFakeMachineDaemon(t, "CLONE-B", sameMID, tokB, 2000)
	h := setupTwoFakeHosts(t, dA, dB, sameMID, sameMID, tokA, tokB, nil, nil)

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

	if n := h.mgr.SharedConnCount(); n != 2 {
		t.Fatalf("SharedConnCount = %d, want 2 (same machine-id with different instance tokens must NOT share)", n)
	}
	cA, okA := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
	cB, okB := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
	if !okA || !okB || cA == nil || cB == nil {
		t.Fatalf("expected both clients live: okA=%v okB=%v", okA, okB)
	}
	if cA == cB {
		t.Fatal("cloned hosts with same fingerprint, username, and machine-id but different instance tokens MUST NOT share a corrald client")
	}

	// Verify an RPC for host B actually executes on daemon B, never daemon A.
	outB, err := cB.Locate(ctx, proto.AgentLocateParams{})
	if err != nil {
		t.Fatalf("Locate on host B: %v", err)
	}
	if string(outB) != "from-CLONE-B" {
		t.Fatalf("host B locate hit %q, want %q", string(outB), "from-CLONE-B")
	}
	if dA.locates() != 0 || dB.locates() != 1 {
		t.Fatalf("locate counts: daemonA=%d daemonB=%d, want 0 and 1", dA.locates(), dB.locates())
	}

	// Also verify install fast-path refuses to attach host B onto host A's connection.
	h.mgr.DetachHost(h.hostB)
	if h.mgr.SharedConnCount() != 1 {
		t.Fatalf("after detaching host B expected 1 live conn (host A), got %d", h.mgr.SharedConnCount())
	}
	rop := &runningOp{opID: "op-b", hostID: h.hostB, acct: accountKey{Fingerprint: h.fp, Username: h.sshUsr}}
	op := &store.CorraldOp{ID: "op-b", HostID: h.hostB, Kind: OpInstall, State: OpRunning}
	chB, _ := h.store.CorraldHostByID(ctx, h.hostB)
	if attached := h.mgr.tryAttachInstallToLiveConn(ctx, rop, op, chB, h.dist, h.userB, h.hostB, "bob", accountKey{Fingerprint: h.fp, Username: h.sshUsr}, h.sshB); attached {
		t.Fatal("tryAttachInstallToLiveConn must NOT attach host B (tokB) to host A's connection (tokA)")
	}

	// Also verify peer adoption refuses to adopt host A for a fresh host record on clone B.
	hB2, err := h.store.CreateHost(ctx, &store.Host{
		OwnerID: h.userB, Name: "clone-b-new", Address: "127.0.0.1", Port: 2222, Username: h.sshUsr, Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	if adopted := h.mgr.tryAdoptPeerVerified(ctx, h.userB, hB2.ID, h.fp, h.sshUsr, h.sshB); adopted != nil {
		t.Fatalf("tryAdoptPeerVerified must NOT adopt clone A's live peer when instance tokens differ: %+v", adopted)
	}
}

func TestSharedConnSameInstanceTokenShared(t *testing.T) {
	t.Run("same_machine_id_and_token", func(t *testing.T) {
		const sameMID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		tokSame := strings.Repeat("1", 64)
		dA := startFakeMachineDaemon(t, "SAME", sameMID, tokSame, 2000)
		dB := startFakeMachineDaemon(t, "UNUSED-B", sameMID, tokSame, 2000)
		h := setupTwoFakeHosts(t, dA, dB, sameMID, sameMID, tokSame, tokSame, nil, nil)

		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		if n := h.mgr.SharedConnCount(); n != 1 {
			t.Fatalf("SharedConnCount = %d, want 1 (same instance token should share)", n)
		}
		cA, okA := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
		cB, okB := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
		if !okA || !okB || cA == nil || cB == nil {
			t.Fatalf("expected both clients live: okA=%v okB=%v", okA, okB)
		}
		if cA != cB {
			t.Fatal("hosts with same fingerprint, username, and matching instance token should share one corrald connection")
		}
	})

	t.Run("unknown_machine_id_still_shares_when_token_matches", func(t *testing.T) {
		// Sharing depends solely on runtime instance token, not /etc/machine-id.
		tokSame := strings.Repeat("2", 64)
		dA := startFakeMachineDaemon(t, "NOMID-SAME", "", tokSame, 2000)
		dB := startFakeMachineDaemon(t, "NOMID-UNUSED", "", tokSame, 2000)
		h := setupTwoFakeHosts(t, dA, dB, "", "", tokSame, tokSame, nil, nil)

		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		if n := h.mgr.SharedConnCount(); n != 1 {
			t.Fatalf("SharedConnCount = %d, want 1 (matching instance token should share even without machine-id)", n)
		}
		cA, okA := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
		cB, okB := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
		if !okA || !okB || cA == nil || cB == nil || cA != cB {
			t.Fatalf("expected shared live client when instance tokens match: okA=%v okB=%v same=%v", okA, okB, cA == cB)
		}
	})
}

func TestSharedConnUnreadableTokenFileNotShared(t *testing.T) {
	t.Run("both_unreadable", func(t *testing.T) {
		const sameMID = "cccccccccccccccccccccccccccccccc"
		tok := strings.Repeat("c", 64)
		dA := startFakeMachineDaemon(t, "UNREAD-A", sameMID, tok, 2000)
		dB := startFakeMachineDaemon(t, "UNREAD-B", sameMID, tok, 2000)
		h := setupTwoFakeHosts(t, dA, dB, sameMID, sameMID, "", "", os.ErrNotExist, os.ErrNotExist)

		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		if n := h.mgr.SharedConnCount(); n != 2 {
			t.Fatalf("SharedConnCount = %d, want 2 (unreadable token file must not share)", n)
		}
		cA, okA := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
		cB, okB := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
		if !okA || !okB || cA == nil || cB == nil || cA == cB {
			t.Fatalf("expected two isolated clients when token file unreadable: okA=%v okB=%v same=%v", okA, okB, cA == cB)
		}
	})

	t.Run("second_host_cannot_read_token_file", func(t *testing.T) {
		const sameMID = "cccccccccccccccccccccccccccccccc"
		tok := strings.Repeat("d", 64)
		dA := startFakeMachineDaemon(t, "READ-A", sameMID, tok, 2000)
		dB := startFakeMachineDaemon(t, "UNREAD-B", sameMID, tok, 2000)
		h := setupTwoFakeHosts(t, dA, dB, sameMID, sameMID, tok, "", nil, errors.New("sftp permission denied"))

		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		if n := h.mgr.SharedConnCount(); n != 2 {
			t.Fatalf("SharedConnCount = %d, want 2 (second host unable to read token file must not share)", n)
		}
		cA, okA := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
		cB, okB := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
		if !okA || !okB || cA == nil || cB == nil || cA == cB {
			t.Fatalf("expected isolated client for host B when its SSH cannot read token: okA=%v okB=%v same=%v", okA, okB, cA == cB)
		}
	})
}

func TestSharedConnLegacyCorraldNoTokenNotShared(t *testing.T) {
	// Legacy corrald reports machine_id but omits HelloResult.InstanceToken ("") -> MUST NOT share.
	const sameMID = "dddddddddddddddddddddddddddddddd"
	diskTok := strings.Repeat("e", 64)
	dA := startFakeMachineDaemon(t, "LEGACY-A", sameMID, "", 2000)
	dB := startFakeMachineDaemon(t, "LEGACY-B", sameMID, "", 2000)
	h := setupTwoFakeHosts(t, dA, dB, sameMID, sameMID, diskTok, diskTok, nil, nil)

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

	if n := h.mgr.SharedConnCount(); n != 2 {
		t.Fatalf("SharedConnCount = %d, want 2 (legacy corrald without instance_token must not share)", n)
	}
	cA, okA := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
	cB, okB := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
	if !okA || !okB || cA == nil || cB == nil {
		t.Fatalf("expected both dedicated clients live: okA=%v okB=%v", okA, okB)
	}
	if cA == cB {
		t.Fatal("legacy corrald without instance_token MUST NOT be shared across host records")
	}
}

func TestSharedConnDaemonRestartTokenRotationRebuilds(t *testing.T) {
	t.Run("old_shared_conn_invalidated_and_rebuilt_on_reconnect", func(t *testing.T) {
		const sameMID = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		tok1 := strings.Repeat("1", 64)
		tok2 := strings.Repeat("2", 64)

		d1 := startFakeMachineDaemon(t, "GEN1", sameMID, tok1, 2000)
		h := setupTwoFakeHosts(t, d1, d1, sameMID, sameMID, tok1, tok1, nil, nil)

		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		if n := h.mgr.SharedConnCount(); n != 1 {
			t.Fatalf("initial SharedConnCount = %d, want 1", n)
		}
		cA1, okA1 := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
		cB1, okB1 := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
		if !okA1 || !okB1 || cA1 != cB1 {
			t.Fatalf("expected initial shared client: okA=%v okB=%v same=%v", okA1, okB1, cA1 == cB1)
		}

		// Simulate daemon restart: old daemon stops (invalidating old shared conn),
		// new daemon starts on the same socket path with a brand new token tok2
		// and overwrites <stateDir>/instance-token with tok2.
		d1.Stop()
		deadline := time.Now().Add(3 * time.Second)
		for !cA1.Closed() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !cA1.Closed() {
			t.Fatal("expected old client to close after daemon stop")
		}

		d2 := startFakeMachineDaemonAt(t, d1.sockPath, "GEN2", sameMID, tok2, 2000)
		h.setHostTokens(tok2, tok2, nil, nil)
		h.setHostSockets(d2.sockPath, d2.sockPath)

		// Both hosts reconnect via OnHostConnected -> old tok1 conn must NOT be reused;
		// a new shared connection to GEN2 (tok2) must be built and shared by both hosts.
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		if n := h.mgr.SharedConnCount(); n != 1 {
			t.Fatalf("post-restart SharedConnCount = %d, want 1", n)
		}
		cA2, okA2 := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
		cB2, okB2 := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
		if !okA2 || !okB2 || cA2 == nil || cB2 == nil {
			t.Fatalf("expected rebuilt live clients: okA=%v okB=%v", okA2, okB2)
		}
		if cA2 != cB2 {
			t.Fatal("rebuilt connection after daemon restart must be shared by both hosts")
		}
		if cA2 == cA1 {
			t.Fatal("expected a newly built client after daemon restart, got stale client")
		}
		out, err := cB2.Locate(ctx, proto.AgentLocateParams{})
		if err != nil {
			t.Fatalf("Locate on rebuilt client: %v", err)
		}
		if string(out) != "from-GEN2" {
			t.Fatalf("Locate hit %q, want %q", string(out), "from-GEN2")
		}
	})

	t.Run("reconnect_shared_conn_updates_token_and_rejects_mismatch", func(t *testing.T) {
		const sameMID = "ffffffffffffffffffffffffffffffff"
		tok1 := strings.Repeat("3", 64)
		tok2 := strings.Repeat("4", 64)

		d1 := startFakeMachineDaemon(t, "RECONN-1", sameMID, tok1, 2000)
		h := setupTwoFakeHosts(t, d1, d1, sameMID, sameMID, tok1, tok1, nil, nil)

		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUsr)
		if sc == nil {
			t.Fatal("expected active sharedConn for host A")
		}

		// Daemon restarts with tok2, but disk token still reports stale tok1 -> reconnect MUST fail.
		d1.Stop()
		d2 := startFakeMachineDaemonAt(t, d1.sockPath, "RECONN-2", sameMID, tok2, 2000)
		if err := h.mgr.reconnectSharedConn(ctx, sc, h.sshA, nil); err == nil {
			t.Fatal("reconnectSharedConn must reject daemon whose instance_token disagrees with disk token")
		}

		// Once disk token reflects tok2, reconnectSharedConn succeeds and updates sc.instanceToken to tok2.
		h.setHostTokens(tok2, tok2, nil, nil)
		if err := h.mgr.reconnectSharedConn(ctx, sc, h.sshA, nil); err != nil {
			t.Fatalf("reconnectSharedConn with matching tok2 failed: %v", err)
		}

		// Both host A (recovering from StateLost) and host B with tok2 now share sc.
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
		if n := h.mgr.SharedConnCount(); n != 1 {
			t.Fatalf("SharedConnCount = %d, want 1", n)
		}
		if h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr) != sc {
			t.Fatal("host B with tok2 should attach to the reconnected sharedConn")
		}
		cA, _ := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
		cB, _ := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
		if cA == nil || cA != cB {
			t.Fatal("host B with tok2 should share reconnected connection")
		}
		out, err := cB.Locate(ctx, proto.AgentLocateParams{})
		if err != nil || string(out) != "from-RECONN-2" {
			t.Fatalf("Locate after reconnect = (%q, %v), want from-RECONN-2", string(out), err)
		}

		// Ensure stale tok1 can no longer match sc: detach host B, switch host B to stale tok1 + separate daemon.
		h.mgr.DetachHost(h.hostB)
		dClone := startFakeMachineDaemon(t, "STALE-CLONE", sameMID, tok1, 2000)
		h.setHostTokens(tok2, tok1, nil, nil)
		h.setHostSockets(d2.sockPath, dClone.sockPath)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
		if n := h.mgr.SharedConnCount(); n != 2 {
			t.Fatalf("SharedConnCount = %d, want 2 (stale tok1 must not match rotated tok2 conn)", n)
		}
	})
}

func TestSharedConnRealSFTPInstanceToken(t *testing.T) {
	// Exercise the real production sftpReadFile path (InstanceTokenOverride == nil).
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ctx := context.Background()
	uA, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	uB, _ := st.CreateUser(ctx, "bob", "Bob", "hash", "user")
	uC, _ := st.CreateUser(ctx, "carol", "Carol", "hash", "user")

	home := t.TempDir()
	const midShort = "0123456789ab"
	const midFull = "0123456789abcdef0123456789abcdef"
	stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", midShort)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tok := strings.Repeat("5", 64)
	tokPath := filepath.Join(stateDir, daemon.InstanceTokenFileName)
	if err := daemon.WriteInstanceToken(tokPath, tok); err != nil {
		t.Fatal(err)
	}

	d := startFakeMachineDaemon(t, "SFTP-HOST", midFull, tok, 2000)
	srv := testutil.StartSSHServer(t, "ubuntu", "pass", home)
	dialSSH := func() *ssh.Client {
		c, derr := ssh.Dial("tcp", srv.Addr.String(), &ssh.ClientConfig{
			User:            "ubuntu",
			Auth:            []ssh.AuthMethod{ssh.Password("pass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			Timeout:         5 * time.Second,
		})
		if derr != nil {
			t.Fatal(derr)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	sshA := dialSSH()
	sshB := dialSSH()
	sshC := dialSSH()

	const fp = "SHA256:sftp-host-fp"
	const sshUser = "ubuntu"
	hA, _ := st.CreateHost(ctx, &store.Host{OwnerID: uA.ID, Name: "hA", Address: "127.0.0.1", Port: srv.Addr.Port, Username: sshUser, Auth: "password"})
	hB, _ := st.CreateHost(ctx, &store.Host{OwnerID: uB.ID, Name: "hB", Address: "127.0.0.1", Port: srv.Addr.Port, Username: sshUser, Auth: "password"})
	hC, _ := st.CreateHost(ctx, &store.Host{OwnerID: uC.ID, Name: "hC", Address: "127.0.0.1", Port: srv.Addr.Port, Username: sshUser, Auth: "password"})

	mb, _ := proto.MarshalManifest(proto.DefaultManifest())
	mHash, _ := proto.ManifestSHA256(proto.DefaultManifest())
	dist := &Dist{Version: "0.3.2", Release: 2000, Manifest: proto.DefaultManifest(), ManifestHash: mHash}
	for _, hid := range []int64{hA.ID, hB.ID, hC.ID} {
		_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hid, State: StateRunning, BoundFingerprint: fp, BoundUsername: sshUser,
			BoundGateway: "gw-sftp.local", ManifestJSON: string(mb), Version: "0.3.2", Release: 2000,
			MachineID: midShort, SocketPath: d.sockPath,
		})
		_ = st.RecordSSHVerified(ctx, hid, fp, sshUser)
	}

	sshProv := &stubSSHProvider{
		bindings: map[int64][2]string{
			hA.ID: {sshUser, fp},
			hB.ID: {sshUser, fp},
			hC.ID: {sshUser, fp},
		},
	}
	mgr := NewManager(ManagerConfig{
		Store:          st,
		Dist:           dist,
		GatewayID:      "gw-sftp.local",
		SSH:            sshProv,
		HealthInterval: time.Hour,
		ProbeOverride: func(_ context.Context, _ *ssh.Client) (*HostProbe, error) {
			return &HostProbe{
				OS: "Linux", Machine: "x86_64", Arch: "amd64",
				Home: home, HomeWritable: true, HasSymlink: true,
				MachineID: midShort, VerifiedMachineID: midFull,
				StateDir:          stateDir,
				InstanceTokenPath: tokPath,
				SocketPath:        d.sockPath,
			}, nil
		},
	})
	t.Cleanup(func() { mgr.Close() })

	// 1. Real SFTP reads regular 0600 instance-token file -> host A and host B share 1 connection.
	mgr.OnHostConnected(ctx, uA.ID, hA.ID, "alice", fp, sshUser, sshA)
	mgr.OnHostConnected(ctx, uB.ID, hB.ID, "bob", fp, sshUser, sshB)
	if n := mgr.SharedConnCount(); n != 1 {
		t.Fatalf("real SFTP matching token: SharedConnCount = %d, want 1", n)
	}
	cA, _ := mgr.ClientForCap(uA.ID, hA.ID, "locate")
	cB, _ := mgr.ClientForCap(uB.ID, hB.ID, "locate")
	if cA == nil || cA != cB {
		t.Fatal("expected host A and host B to share connection via real SFTP instance-token")
	}

	// 2. Replace instance-token with a symlink -> sftpReadFile rejects symlinks -> host C gets isolated conn.
	realTarget := filepath.Join(stateDir, "other-token")
	if err := os.WriteFile(realTarget, []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(tokPath)
	if err := os.Symlink(realTarget, tokPath); err != nil {
		t.Fatal(err)
	}
	mgr.OnHostConnected(ctx, uC.ID, hC.ID, "carol", fp, sshUser, sshC)
	if n := mgr.SharedConnCount(); n != 2 {
		t.Fatalf("symlinked instance-token: SharedConnCount = %d, want 2 (symlink must not share)", n)
	}
	cC, _ := mgr.ClientForCap(uC.ID, hC.ID, "locate")
	if cC == nil || cC == cA {
		t.Fatal("host C reading symlinked instance-token MUST NOT share host A's connection")
	}
}

func TestFirstLoginPeerAdoptionTokenVerification(t *testing.T) {
	ctx := context.Background()

	// Helper to set up Alice (already running) + Eve (fresh host record with NO corrald_hosts row).
	setup := func(t *testing.T, dA, dB *fakeMachineDaemon, midA, midB, tokA, tokB string, errA, errB error, eveHasSymlink bool) (*twoHostHarness, *store.User, *store.Host) {
		t.Helper()
		h := setupTwoFakeHostsOpt(t, dA, dB, midA, midB, tokA, tokB, errA, errB, false, true)
		origProbe := h.mgr.cfg.ProbeOverride
		h.mgr.cfg.ProbeOverride = func(pctx context.Context, c *ssh.Client) (*HostProbe, error) {
			p, err := origProbe(pctx, c)
			if err != nil {
				return nil, err
			}
			if c == h.sshB {
				p.HasSymlink = eveHasSymlink
			}
			return p, nil
		}
		// Connect Alice first so Alice's corrald is live.
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		if h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUsr) == nil {
			t.Fatal("expected Alice to be attached to a live connection")
		}
		uB, _ := h.store.UserByID(ctx, h.userB)
		hB, _ := h.store.Host(ctx, h.userB, h.hostB)
		return h, uB, hB
	}

	t.Run("matching_token_attaches_shared_conn", func(t *testing.T) {
		const mid = "12121212121212121212121212121212"
		tok := strings.Repeat("6", 64)
		dA := startFakeMachineDaemon(t, "SHARED-A", mid, tok, 2000)
		dUnused := startFakeMachineDaemon(t, "UNUSED-B", mid, tok, 2000)
		h, _, _ := setup(t, dA, dUnused, mid, mid, tok, tok, nil, nil, true)

		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		if n := h.mgr.SharedConnCount(); n != 1 {
			t.Fatalf("SharedConnCount = %d, want 1", n)
		}
		scA := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUsr)
		scB := h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr)
		if scA == nil || scB == nil || scA != scB {
			t.Fatalf("expected Eve/Bob to share Alice's connection: scA=%p scB=%p", scA, scB)
		}
		stB, err := h.mgr.Status(ctx, h.userB, h.hostB)
		if err != nil {
			t.Fatal(err)
		}
		if stB.State != StateRunning || stB.Running == nil {
			t.Fatalf("Status(hostB) = {state:%q running:%+v}, want running with non-nil Running", stB.State, stB.Running)
		}
	})

	t.Run("mismatched_token_does_not_inherit_peer_consent", func(t *testing.T) {
		const mid = "34343434343434343434343434343434"
		tokA := strings.Repeat("7", 64)
		tokB := strings.Repeat("8", 64)
		dA := startFakeMachineDaemon(t, "CLONE-A", mid, tokA, 2000)
		dB := startFakeMachineDaemon(t, "CLONE-B", mid, tokB, 2000)
		h, _, _ := setup(t, dA, dB, mid, mid, tokA, tokB, nil, nil, true)

		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		// SecAudit Item #7: First-time adoption MUST NOT inherit another host's
		// authorization when the live instance token does not match.
		if n := h.mgr.SharedConnCount(); n != 1 {
			t.Fatalf("SharedConnCount = %d, want 1 (mismatched token must not adopt peer consent)", n)
		}
		if scB := h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr); scB != nil {
			t.Fatalf("hostB with mismatched token must not attach without own consent, got %p", scB)
		}
		stB, err := h.mgr.Status(ctx, h.userB, h.hostB)
		if err != nil {
			t.Fatal(err)
		}
		if stB.State != StateOff || stB.Running != nil {
			t.Fatalf("Status(hostB) = {state:%q running:%+v}, want off without own consent", stB.State, stB.Running)
		}
		if _, err := h.store.CorraldHostByID(ctx, h.hostB); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected no corrald_hosts row for unconsented clone hostB, got err=%v", err)
		}
	})

	t.Run("unreadable_token_does_not_inherit_peer_consent", func(t *testing.T) {
		const mid = "56565656565656565656565656565656"
		tok := strings.Repeat("9", 64)
		dA := startFakeMachineDaemon(t, "UNREAD-A", mid, tok, 2000)
		dB := startFakeMachineDaemon(t, "UNREAD-B", mid, tok, 2000)
		h, _, _ := setup(t, dA, dB, mid, mid, tok, "", nil, os.ErrNotExist, true)

		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		if n := h.mgr.SharedConnCount(); n != 1 {
			t.Fatalf("SharedConnCount = %d, want 1 (unreadable token must not inherit peer consent)", n)
		}
		if scB := h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr); scB != nil {
			t.Fatalf("hostB with unreadable token must not attach without own consent, got %p", scB)
		}
		stB, err := h.mgr.Status(ctx, h.userB, h.hostB)
		if err != nil {
			t.Fatal(err)
		}
		if stB.State != StateOff || stB.Running != nil {
			t.Fatalf("Status(hostB) = {state:%q running:%+v}, want off", stB.State, stB.Running)
		}
	})

	t.Run("legacy_daemon_does_not_inherit_peer_consent", func(t *testing.T) {
		const mid = "78787878787878787878787878787878"
		tok := strings.Repeat("a", 64)
		dA := startFakeMachineDaemon(t, "LEG-A", mid, "", 2000)
		dB := startFakeMachineDaemon(t, "LEG-B", mid, "", 2000)
		h, _, _ := setup(t, dA, dB, mid, mid, tok, tok, nil, nil, true)

		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		if n := h.mgr.SharedConnCount(); n != 1 {
			t.Fatalf("SharedConnCount = %d, want 1 (legacy daemon without token must not inherit peer consent)", n)
		}
		if scB := h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr); scB != nil {
			t.Fatalf("hostB on legacy daemon must not attach without own consent, got %p", scB)
		}
		stB, err := h.mgr.Status(ctx, h.userB, h.hostB)
		if err != nil {
			t.Fatal(err)
		}
		if stB.State != StateOff || stB.Running != nil {
			t.Fatalf("Status(hostB) = {state:%q running:%+v}, want off", stB.State, stB.Running)
		}
	})

	t.Run("clone_without_corrald_stays_off", func(t *testing.T) {
		const mid = "90909090909090909090909090909090"
		tokA := strings.Repeat("b", 64)
		dA := startFakeMachineDaemon(t, "REAL-A", mid, tokA, 2000)
		dB := startFakeMachineDaemon(t, "NONE-B", mid, "", 2000)
		h, _, _ := setup(t, dA, dB, mid, mid, tokA, "", nil, os.ErrNotExist, false)

		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		stB, err := h.mgr.Status(ctx, h.userB, h.hostB)
		if err != nil {
			t.Fatal(err)
		}
		if stB.State != StateOff || stB.Running != nil || stB.Users != nil {
			t.Fatalf("clone without corrald must stay off with no shared metadata, got %+v", stB)
		}
		if n := h.mgr.SharedConnCount(); n != 1 {
			t.Fatalf("SharedConnCount = %d, want 1", n)
		}
		if scB := h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr); scB != nil {
			t.Fatalf("clone without corrald must not attach to any conn, got %p", scB)
		}
		if _, err := h.store.CorraldHostByID(ctx, h.hostB); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected no corrald_hosts row for clone without corrald, got err=%v", err)
		}
	})
}

func TestFailedThenSuccessfulLoginNeverShowsDetachedRunning(t *testing.T) {
	ctx := context.Background()
	const mid = "abababababababababababababababab"
	tok := strings.Repeat("c", 64)
	d := startFakeMachineDaemon(t, "SHARED", mid, tok, 2000)
	// Start Alice running; Eve/Bob has NO corrald_hosts row and NO SSH verification
	// (simulating Eve having failed login with a wrong password).
	h := setupTwoFakeHostsOpt(t, d, d, mid, mid, tok, tok, nil, nil, false, false)
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)

	// 1. After failed login (not SSH verified), Status must show off and leak nothing.
	stUnauth, err := h.mgr.Status(ctx, h.userB, h.hostB)
	if err != nil {
		t.Fatal(err)
	}
	if stUnauth.State != StateOff || stUnauth.Running != nil || stUnauth.Users != nil || stUnauth.Consent != nil {
		t.Fatalf("unverified host leaked shared metadata: %+v", stUnauth)
	}

	// 2. Now simulate Eve fixing her password and completing SSH login:
	// RecordSSHVerified happens synchronously before async OnHostConnected finishes.
	// Pause OnHostConnected mid-token-read so Status() runs during the exact race window!
	tokenEntered := make(chan struct{})
	releaseToken := make(chan struct{})
	var once sync.Once
	origTok := h.mgr.cfg.InstanceTokenOverride
	h.mgr.cfg.InstanceTokenOverride = func(tctx context.Context, c *ssh.Client, tokenPath string) (string, error) {
		if c == h.sshB {
			once.Do(func() {
				close(tokenEntered)
				<-releaseToken
			})
		}
		return origTok(tctx, c, tokenPath)
	}

	if err := h.store.RecordSSHVerified(ctx, h.hostB, h.fp, h.sshUsr); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
	}()

	select {
	case <-tokenEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for OnHostConnected to enter token verification")
	}

	// Status() called while OnHostConnected is still verifying MUST NEVER report
	// StateRunning with Running == nil!
	stMid, err := h.mgr.Status(ctx, h.userB, h.hostB)
	if err != nil {
		t.Fatal(err)
	}
	if stMid.State == StateRunning && stMid.Running == nil {
		t.Fatalf("regression: Status reported state=running while Running==nil mid-login: %+v", stMid)
	}
	if stMid.State != StateOff {
		t.Fatalf("expected StateOff while verification is still in flight, got %+v", stMid)
	}

	close(releaseToken)
	<-done

	// Once OnHostConnected finishes, Status MUST report running with non-nil Running
	// and Eve MUST be attached to Alice's shared connection.
	stAfter, err := h.mgr.Status(ctx, h.userB, h.hostB)
	if err != nil {
		t.Fatal(err)
	}
	if stAfter.State != StateRunning || stAfter.Running == nil {
		t.Fatalf("expected state=running with non-nil Running after login, got %+v", stAfter)
	}
	if n := h.mgr.SharedConnCount(); n != 1 {
		t.Fatalf("SharedConnCount = %d, want 1", n)
	}
	if h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUsr) != h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUsr) {
		t.Fatal("expected Eve/Bob to attach to Alice's shared connection")
	}

	// 3. Also test Status()-triggered background attach (peer logged in BEFORE Alice
	// installed corrald, then later checks Status() without opening a new session).
	h2 := setupTwoFakeHostsOpt(t, d, d, mid, mid, tok, tok, nil, nil, false, true)
	h2.mgr.OnHostConnected(ctx, h2.userA, h2.hostA, "alice", h2.fp, h2.sshUsr, h2.sshA)

	deadline := time.Now().Add(5 * time.Second)
	var stConv *StatusResponse
	for time.Now().Before(deadline) {
		st, err := h2.mgr.Status(ctx, h2.userB, h2.hostB)
		if err != nil {
			t.Fatal(err)
		}
		if st.State == StateRunning && st.Running == nil {
			t.Fatalf("regression: Status-triggered attach reported state=running with Running==nil: %+v", st)
		}
		if st.State == StateRunning && st.Running != nil {
			stConv = st
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if stConv == nil {
		t.Fatal("timed out waiting for Status-triggered verified peer attach to reach running")
	}
	if n := h2.mgr.SharedConnCount(); n != 1 {
		t.Fatalf("SharedConnCount after Status-triggered attach = %d, want 1", n)
	}
	if h2.mgr.sharedConnForHost(h2.hostB, h2.fp, h2.sshUsr) != h2.mgr.sharedConnForHost(h2.hostA, h2.fp, h2.sshUsr) {
		t.Fatal("Status-triggered attach should share Alice's connection")
	}
}

func TestGatewayRestartReconnectInstanceTokenAttachment(t *testing.T) {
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

	t.Run("both_adopted_before_restart_matching_token_shares", func(t *testing.T) {
		const mid = "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
		tok := strings.Repeat("d", 64)
		d := startFakeMachineDaemon(t, "RESTART-SHARED", mid, tok, 2000)
		h := setupTwoFakeHosts(t, d, d, mid, mid, tok, tok, nil, nil)

		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
		if h.mgr.SharedConnCount() != 1 {
			t.Fatalf("pre-restart SharedConnCount = %d, want 1", h.mgr.SharedConnCount())
		}

		// Simulate gateway restart: fresh Manager on the same DB, zero in-memory conns.
		mgr2 := restartManager(t, h)
		if mgr2.SharedConnCount() != 0 {
			t.Fatalf("expected 0 conns right after restart, got %d", mgr2.SharedConnCount())
		}

		// Before reconnect, Status MUST NOT report state=running with Running==nil.
		for _, pair := range [][2]int64{{h.userA, h.hostA}, {h.userB, h.hostB}} {
			st, err := mgr2.Status(ctx, pair[0], pair[1])
			if err != nil {
				t.Fatal(err)
			}
			if st.State == StateRunning {
				t.Fatalf("post-restart unattached host %d reported state=running with Running=%+v", pair[1], st.Running)
			}
			if st.State != StateStopped {
				t.Fatalf("post-restart unattached host %d state = %q, want %q", pair[1], st.State, StateStopped)
			}
		}

		// Alice reconnects first -> Alice is running; Eve is still stopped until Eve reconnects.
		mgr2.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		stA, _ := mgr2.Status(ctx, h.userA, h.hostA)
		if stA.State != StateRunning || stA.Running == nil {
			t.Fatalf("Alice after reconnect: %+v, want running with non-nil Running", stA)
		}
		stBPre, _ := mgr2.Status(ctx, h.userB, h.hostB)
		if stBPre.State == StateRunning {
			t.Fatalf("Eve before her own reconnect must not report running: %+v", stBPre)
		}

		// Eve reconnects -> token matches Alice's rebuilt conn -> shares 1 conn.
		mgr2.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
		if n := mgr2.SharedConnCount(); n != 1 {
			t.Fatalf("post-restart SharedConnCount = %d, want 1", n)
		}
		if mgr2.sharedConnForHost(h.hostB, h.fp, h.sshUsr) != mgr2.sharedConnForHost(h.hostA, h.fp, h.sshUsr) {
			t.Fatal("Eve must share Alice's rebuilt connection after gateway restart")
		}
		stB, _ := mgr2.Status(ctx, h.userB, h.hostB)
		if stB.State != StateRunning || stB.Running == nil {
			t.Fatalf("Eve after reconnect: %+v, want running with non-nil Running", stB)
		}
	})

	t.Run("both_adopted_before_restart_mismatched_and_unreadable_token_isolates", func(t *testing.T) {
		const mid = "efefefefefefefefefefefefefefefef"
		tokA := strings.Repeat("1", 64)
		tokB := strings.Repeat("2", 64)
		dA := startFakeMachineDaemon(t, "RESTART-A", mid, tokA, 2000)
		dB := startFakeMachineDaemon(t, "RESTART-B", mid, tokB, 2000)
		h := setupTwoFakeHosts(t, dA, dB, mid, mid, tokA, tokB, nil, nil)

		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

		// Restart with mismatched tokens -> 2 separate live conns.
		mgr2 := restartManager(t, h)
		mgr2.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		mgr2.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
		if n := mgr2.SharedConnCount(); n != 2 {
			t.Fatalf("post-restart mismatched tokens SharedConnCount = %d, want 2", n)
		}
		stB, _ := mgr2.Status(ctx, h.userB, h.hostB)
		if stB.State != StateRunning || stB.Running == nil {
			t.Fatalf("hostB after restart (mismatched token): %+v", stB)
		}
		cB, ok := mgr2.ClientForCap(h.userB, h.hostB, "locate")
		if !ok || cB == nil {
			t.Fatal("expected live client for hostB after restart")
		}
		if out, err := cB.Locate(ctx, proto.AgentLocateParams{}); err != nil || string(out) != "from-RESTART-B" {
			t.Fatalf("hostB Locate after restart = (%q, %v), want from-RESTART-B", string(out), err)
		}

		// Restart again with unreadable token on hostB -> still 2 separate live conns.
		h.setHostTokens(tokA, "", nil, os.ErrNotExist)
		mgr3 := restartManager(t, h)
		mgr3.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		mgr3.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
		if n := mgr3.SharedConnCount(); n != 2 {
			t.Fatalf("post-restart unreadable token SharedConnCount = %d, want 2", n)
		}
		stB3, _ := mgr3.Status(ctx, h.userB, h.hostB)
		if stB3.State != StateRunning || stB3.Running == nil {
			t.Fatalf("hostB after restart (unreadable token): %+v", stB3)
		}
	})

	t.Run("unadopted_peer_connects_first_after_restart_waits_for_verified_live_owner", func(t *testing.T) {
		const mid = "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0"
		tok := strings.Repeat("e", 64)
		d := startFakeMachineDaemon(t, "RESTART-EVE-FIRST", mid, tok, 2000)
		// Before restart, only Alice has a corrald_hosts row; Eve has never adopted yet.
		h := setupTwoFakeHostsOpt(t, d, d, mid, mid, tok, tok, nil, nil, false, true)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)

		// Gateway restarts -> empty m.conns; Eve connects FIRST before Alice.
		// SecAudit Item #7: Without a live verified owner connection, Eve MUST
		// NOT inherit Alice's authorization record.
		mgr2 := restartManager(t, h)
		mgr2.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
		if n := mgr2.SharedConnCount(); n != 0 {
			t.Fatalf("after Eve connects first post-restart without live owner: SharedConnCount = %d, want 0", n)
		}
		stBPre, _ := mgr2.Status(ctx, h.userB, h.hostB)
		if stBPre.State != StateOff || stBPre.Running != nil {
			t.Fatalf("Eve before live verified owner: %+v, want off", stBPre)
		}

		// Once Alice reconnects and establishes the live verified instance, Eve
		// connecting to the exact same verified instance shares Alice's conn.
		mgr2.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
		mgr2.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)
		if n := mgr2.SharedConnCount(); n != 1 {
			t.Fatalf("after Alice and Eve connect post-restart: SharedConnCount = %d, want 1", n)
		}
		if mgr2.sharedConnForHost(h.hostA, h.fp, h.sshUsr) != mgr2.sharedConnForHost(h.hostB, h.fp, h.sshUsr) {
			t.Fatal("Eve should share Alice's post-restart connection once token matches live verified instance")
		}
		stB, _ := mgr2.Status(ctx, h.userB, h.hostB)
		if stB.State != StateRunning || stB.Running == nil {
			t.Fatalf("Eve after verified live match: %+v, want running with non-nil Running", stB)
		}
	})
}
