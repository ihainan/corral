package gw

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

type fakeMachineDaemon struct {
	sockPath string
	ln       net.Listener

	mu          sync.Mutex
	label       string
	machineID   string // returned in HelloResult.MachineID (empty simulates legacy corrald)
	release     int64
	locateCalls int
	helloCalls  int
	conns       []net.Conn
}

func startFakeMachineDaemon(t *testing.T, label, machineID string, release int64) *fakeMachineDaemon {
	t.Helper()
	// Keep socket path under Unix sun_path limit while honoring TMPDIR/GOTMPDIR.
	dir, err := os.MkdirTemp("", "mid*")
	if err != nil {
		t.Fatal(err)
	}
	if len(filepath.Join(dir, "d.sock")) > 95 {
		_ = os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "mid*")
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
	d := &fakeMachineDaemon{
		sockPath:  sock,
		ln:        ln,
		label:     label,
		machineID: machineID,
		release:   release,
	}
	t.Cleanup(func() {
		_ = ln.Close()
		d.mu.Lock()
		for _, c := range d.conns {
			_ = c.Close()
		}
		d.mu.Unlock()
	})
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
			rel := d.release
			d.mu.Unlock()
			res, _ := json.Marshal(proto.HelloResult{
				Version:   "0.3.2",
				Release:   rel,
				Protocol:  proto.Protocol,
				Epoch:     "ep-" + d.label,
				PID:       os.Getpid(),
				Manifest:  proto.DefaultManifest(),
				State:     proto.StateRunning,
				Features:  proto.DefaultFeatures(),
				MachineID: mid,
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
	mgr    *Manager
	store  *store.Store
	dist   *Dist
	userA  int64
	userB  int64
	hostA  int64
	hostB  int64
	sshA   *ssh.Client
	sshB   *ssh.Client
	fp     string
	sshUsr string
}

func setupTwoFakeHosts(
	t *testing.T,
	daemonA, daemonB *fakeMachineDaemon,
	sshMachineIDA, sshMachineIDB string,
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

	// Both hosts share the EXACT same host key fingerprint and SSH username
	// (simulating cloned VMs / container images with identical SSH host keys).
	const sharedFP = "SHA256:cloned-host-key-fingerprint"
	const sshUser = "ubuntu"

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
	}{
		{hA.ID, daemonA.sockPath, sshMachineIDA},
		{hB.ID, daemonB.sockPath, sshMachineIDB},
	} {
		shortMID := entry.mid
		if len(shortMID) > 12 {
			shortMID = shortMID[:12]
		}
		if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID:           entry.hostID,
			State:            StateRunning,
			BoundFingerprint: sharedFP,
			BoundUsername:    sshUser,
			BoundGateway:     "gw-clone.local",
			ManifestJSON:     string(mb),
			Version:          "0.3.2",
			Release:          2000,
			MachineID:        shortMID,
			SocketPath:       entry.sock,
		}); err != nil {
			t.Fatal(err)
		}
		_ = st.RecordSSHVerified(ctx, entry.hostID, sharedFP, sshUser)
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
		Store:          st,
		Dist:           dist,
		GatewayID:      "gw-clone.local",
		SSH:            sshProv,
		HealthInterval: time.Hour,
		MachineIDOverride: func(_ context.Context, c *ssh.Client) (string, error) {
			if c == sshA {
				return sshMachineIDA, nil
			}
			if c == sshB {
				return sshMachineIDB, nil
			}
			return "", nil
		},
		ProbeOverride: func(_ context.Context, c *ssh.Client) (*HostProbe, error) {
			if c == sshA {
				short := sshMachineIDA
				if len(short) > 12 {
					short = short[:12]
				}
				return &HostProbe{
					OS: "Linux", Machine: "x86_64", Arch: "amd64",
					Home: homeA, HomeWritable: true, HasSymlink: true,
					MachineID: short, VerifiedMachineID: sshMachineIDA,
					SocketPath: daemonA.sockPath,
				}, nil
			}
			short := sshMachineIDB
			if len(short) > 12 {
				short = short[:12]
			}
			return &HostProbe{
				OS: "Linux", Machine: "x86_64", Arch: "amd64",
				Home: homeB, HomeWritable: true, HasSymlink: true,
				MachineID: short, VerifiedMachineID: sshMachineIDB,
				SocketPath: daemonB.sockPath,
			}, nil
		},
	})
	t.Cleanup(func() { mgr.Close() })

	return &twoHostHarness{
		mgr:    mgr,
		store:  st,
		dist:   dist,
		userA:  uA.ID,
		userB:  uB.ID,
		hostA:  hA.ID,
		hostB:  hB.ID,
		sshA:   sshA,
		sshB:   sshB,
		fp:     sharedFP,
		sshUsr: sshUser,
	}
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

func TestSharedConnDifferentMachineIDsNotShared(t *testing.T) {
	const midA = "11111111111111111111111111111111"
	const midB = "22222222222222222222222222222222"
	dA := startFakeMachineDaemon(t, "A", midA, 2000)
	dB := startFakeMachineDaemon(t, "B", midB, 2000)
	h := setupTwoFakeHosts(t, dA, dB, midA, midB)

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

	if n := h.mgr.SharedConnCount(); n != 2 {
		t.Fatalf("SharedConnCount = %d, want 2 (different machine IDs must not share)", n)
	}
	cA, okA := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
	cB, okB := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
	if !okA || !okB || cA == nil || cB == nil {
		t.Fatalf("expected both clients live: okA=%v okB=%v", okA, okB)
	}
	if cA == cB {
		t.Fatal("different machines with same fingerprint+username MUST NOT share the same corrald client")
	}

	// Verify an RPC for host B actually executes on daemon B, never daemon A.
	outB, err := cB.Locate(ctx, proto.AgentLocateParams{})
	if err != nil {
		t.Fatalf("Locate on host B: %v", err)
	}
	if string(outB) != "from-B" {
		t.Fatalf("host B locate hit %q, want %q", string(outB), "from-B")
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
		t.Fatal("tryAttachInstallToLiveConn must NOT attach host B (midB) to host A's connection (midA)")
	}
}

func TestSharedConnSameMachineIDShared(t *testing.T) {
	const midSame = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	dA := startFakeMachineDaemon(t, "SAME", midSame, 2000)
	dB := startFakeMachineDaemon(t, "UNUSED-B", midSame, 2000)
	h := setupTwoFakeHosts(t, dA, dB, midSame, midSame)

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

	if n := h.mgr.SharedConnCount(); n != 1 {
		t.Fatalf("SharedConnCount = %d, want 1 (same verified machine ID should share)", n)
	}
	cA, okA := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
	cB, okB := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
	if !okA || !okB || cA == nil || cB == nil {
		t.Fatalf("expected both clients live: okA=%v okB=%v", okA, okB)
	}
	if cA != cB {
		t.Fatal("hosts with same fingerprint, username, and verified machine ID should share one corrald connection")
	}
}

func TestSharedConnUnknownMachineIDNotShared(t *testing.T) {
	// Neither /etc/machine-id nor /var/lib/dbus/machine-id readable -> sshMID == "".
	// Even if daemons report the same machine_id (or empty), SSH side is unknown -> MUST NOT share.
	const daemonMID = "cccccccccccccccccccccccccccccccc"
	dA := startFakeMachineDaemon(t, "UNK-A", daemonMID, 2000)
	dB := startFakeMachineDaemon(t, "UNK-B", daemonMID, 2000)
	h := setupTwoFakeHosts(t, dA, dB, "", "")

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

	if n := h.mgr.SharedConnCount(); n != 2 {
		t.Fatalf("SharedConnCount = %d, want 2 (unknown machine ID must not share)", n)
	}
	cA, okA := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
	cB, okB := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
	if !okA || !okB || cA == nil || cB == nil {
		t.Fatalf("expected both dedicated clients live: okA=%v okB=%v", okA, okB)
	}
	if cA == cB {
		t.Fatal("hosts with unknown machine ID MUST NOT share a corrald connection")
	}
}

func TestSharedConnLegacyCorraldNotShared(t *testing.T) {
	// Both SSH connections read the same machine ID, but legacy corrald omits
	// HelloResult.MachineID ("") -> treated as unknown -> MUST NOT share.
	const sshMID = "dddddddddddddddddddddddddddddddd"
	dA := startFakeMachineDaemon(t, "LEGACY-A", "", 2000)
	dB := startFakeMachineDaemon(t, "LEGACY-B", "", 2000)
	h := setupTwoFakeHosts(t, dA, dB, sshMID, sshMID)

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "alice", h.fp, h.sshUsr, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "bob", h.fp, h.sshUsr, h.sshB)

	if n := h.mgr.SharedConnCount(); n != 2 {
		t.Fatalf("SharedConnCount = %d, want 2 (legacy corrald without machine_id must not share)", n)
	}
	cA, okA := h.mgr.ClientForCap(h.userA, h.hostA, "locate")
	cB, okB := h.mgr.ClientForCap(h.userB, h.hostB, "locate")
	if !okA || !okB || cA == nil || cB == nil {
		t.Fatalf("expected both dedicated clients live: okA=%v okB=%v", okA, okB)
	}
	if cA == cB {
		t.Fatal("legacy corrald without machine_id MUST NOT be shared across host records")
	}
}
