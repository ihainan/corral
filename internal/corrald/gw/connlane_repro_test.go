package gw

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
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

func randomHexToken(t *testing.T) string {
	t.Helper()
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return hex.EncodeToString(b[:])
}

type testGate struct {
	entered chan struct{}
	release chan struct{}
	taken   atomic.Bool
	entOnce sync.Once
	relOnce sync.Once
}

func newTestGate() *testGate {
	return &testGate{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (g *testGate) EnterAndWait() {
	g.entOnce.Do(func() { close(g.entered) })
	<-g.release
}

// EnterOnceAndWait blocks ONLY the first caller until Release; concurrent
// callers return immediately without waiting on sync.Once.
func (g *testGate) EnterOnceAndWait() {
	if !g.taken.CompareAndSwap(false, true) {
		return
	}
	g.EnterAndWait()
}

func (g *testGate) EnterAndWaitCtx(ctx context.Context) bool {
	g.entOnce.Do(func() { close(g.entered) })
	select {
	case <-ctx.Done():
		return false
	case <-g.release:
		return true
	}
}

func (g *testGate) Release() {
	g.relOnce.Do(func() { close(g.release) })
}

func (g *testGate) WaitEntered(t *testing.T, label string) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for gate %s", label)
	}
}

func waitChan(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

// laneConn wraps a server-side net.Conn with a write mutex so RPC responses
// and pushed events never race under -race.
type laneConn struct {
	net.Conn
	wmu sync.Mutex
}

func (lc *laneConn) writeJSON(v any) error {
	lc.wmu.Lock()
	defer lc.wmu.Unlock()
	return proto.WriteJSON(lc.Conn, v)
}

type laneFakeDaemon struct {
	sockPath string
	stateDir string
	ln       net.Listener

	mu               sync.Mutex
	label            string
	machineID        string
	instanceToken    string
	version          string
	release          int64
	epoch            string
	manifest         proto.Manifest
	remainingClients int
	helloSeq         int
	onHello          func(ver string, rel int64, seq int) error
	onHelloParams    func(p proto.HelloParams)
	onHealth         func()
	onForget         func(p proto.ForgetParams)
	onHandoff        func(lc *laneConn, sendResp func())
	conns            map[*laneConn]struct{}
	zeroNotify       chan struct{}
}

func startLaneFakeDaemon(t *testing.T, label, stateDir, machineID, version string, release int64, mf proto.Manifest) *laneFakeDaemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "cln*")
	if err != nil {
		t.Fatal(err)
	}
	if len(filepath.Join(dir, "d.sock")) > 95 {
		_ = os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "cln*")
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
	tok := randomHexToken(t)
	if err := os.WriteFile(filepath.Join(stateDir, "instance-token"), []byte(tok+"\n"), 0o600); err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	d := &laneFakeDaemon{
		sockPath:      sock,
		stateDir:      stateDir,
		ln:            ln,
		label:         label,
		machineID:     machineID,
		instanceToken: tok,
		version:       version,
		release:       release,
		epoch:         "ep-" + label + "-1",
		manifest:      mf,
		conns:         make(map[*laneConn]struct{}),
	}
	t.Cleanup(d.Stop)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			lc := &laneConn{Conn: c}
			d.mu.Lock()
			d.conns[lc] = struct{}{}
			d.mu.Unlock()
			go d.serveConn(lc)
		}
	}()
	return d
}

// RotateInstance simulates `corrald serve` starting a new daemon process:
// every serve generates a brand-new 64-hex instance token, writes it to
// <stateDir>/instance-token, and advances the epoch.
func (d *laneFakeDaemon) RotateInstance(t *testing.T, version string, release int64, mf *proto.Manifest) string {
	t.Helper()
	tok := randomHexToken(t)
	if err := os.WriteFile(filepath.Join(d.stateDir, "instance-token"), []byte(tok+"\n"), 0o600); err != nil {
		t.Fatalf("write instance-token: %v", err)
	}
	d.mu.Lock()
	d.instanceToken = tok
	if version != "" {
		d.version = version
	}
	if release > 0 {
		d.release = release
	}
	if mf != nil {
		d.manifest = *mf
	}
	d.epoch = "ep-" + d.label + "-" + tok[:8]
	d.mu.Unlock()
	return tok
}

func (d *laneFakeDaemon) SetVersion(version string, release int64, mf *proto.Manifest) {
	d.mu.Lock()
	d.version = version
	d.release = release
	if mf != nil {
		d.manifest = *mf
	}
	d.mu.Unlock()
}

func (d *laneFakeDaemon) Stop() {
	_ = d.ln.Close()
	d.DropAllClients()
}

func (d *laneFakeDaemon) DropAllClients() {
	d.mu.Lock()
	list := make([]*laneConn, 0, len(d.conns))
	for lc := range d.conns {
		list = append(list, lc)
	}
	d.mu.Unlock()
	for _, lc := range list {
		_ = lc.Close()
	}
}

func (d *laneFakeDaemon) ActiveConnCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.conns)
}

func (d *laneFakeDaemon) WaitZeroConns(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	if len(d.conns) == 0 {
		d.mu.Unlock()
		return
	}
	ch := make(chan struct{})
	d.zeroNotify = ch
	d.mu.Unlock()
	waitChan(t, ch, "daemon active conns reach 0")
}

func (d *laneFakeDaemon) SendEventToAll(ev proto.Event, closeAfter bool) {
	d.mu.Lock()
	list := make([]*laneConn, 0, len(d.conns))
	for lc := range d.conns {
		list = append(list, lc)
	}
	d.mu.Unlock()
	for _, lc := range list {
		_ = lc.writeJSON(ev)
		if closeAfter {
			_ = lc.Close()
		}
	}
}

func (d *laneFakeDaemon) serveConn(lc *laneConn) {
	defer func() {
		_ = lc.Close()
		d.mu.Lock()
		delete(d.conns, lc)
		if len(d.conns) == 0 && d.zeroNotify != nil {
			close(d.zeroNotify)
			d.zeroNotify = nil
		}
		d.mu.Unlock()
	}()
	for {
		var req proto.Request
		if err := proto.ReadJSON(lc.Conn, &req); err != nil {
			return
		}
		switch req.Method {
		case proto.MethodDaemonHello:
			var hp proto.HelloParams
			_ = json.Unmarshal(req.Params, &hp)
			d.mu.Lock()
			d.helloSeq++
			seq := d.helloSeq
			ver := d.version
			rel := d.release
			cb := d.onHello
			pcb := d.onHelloParams
			d.mu.Unlock()
			if pcb != nil {
				pcb(hp)
			}
			if cb != nil {
				if err := cb(ver, rel, seq); err != nil {
					_ = lc.writeJSON(proto.Response{
						ID:    req.ID,
						Error: &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()},
					})
					continue
				}
			}
			d.mu.Lock()
			mid := d.machineID
			tok := d.instanceToken
			ver = d.version
			rel = d.release
			ep := d.epoch
			mf := d.manifest
			d.mu.Unlock()
			res, _ := json.Marshal(proto.HelloResult{
				Version:       ver,
				Release:       rel,
				Protocol:      proto.Protocol,
				Epoch:         ep,
				PID:           os.Getpid(),
				Manifest:      mf,
				State:         proto.StateRunning,
				Features:      proto.DefaultFeatures(),
				MachineID:     mid,
				InstanceToken: tok,
			})
			_ = lc.writeJSON(proto.Response{ID: req.ID, Result: res})
		case proto.MethodDaemonResume:
			d.mu.Lock()
			ep := d.epoch
			d.mu.Unlock()
			res, _ := json.Marshal(proto.ResumeResult{Epoch: ep})
			_ = lc.writeJSON(proto.Response{ID: req.ID, Result: res})
		case proto.MethodDaemonHealth:
			d.mu.Lock()
			hcb := d.onHealth
			d.mu.Unlock()
			if hcb != nil {
				hcb()
			}
			res, _ := json.Marshal(proto.HealthResult{
				Caps:              map[string]string{"locate": "ok", "tails": "ok", "watch": "ok"},
				PID:               os.Getpid(),
				ConnectedGateways: 1,
			})
			_ = lc.writeJSON(proto.Response{ID: req.ID, Result: res})
		case proto.MethodDaemonForget:
			var fp proto.ForgetParams
			_ = json.Unmarshal(req.Params, &fp)
			d.mu.Lock()
			fcb := d.onForget
			rem := d.remainingClients
			d.mu.Unlock()
			if fcb != nil {
				fcb(fp)
				d.mu.Lock()
				rem = d.remainingClients
				d.mu.Unlock()
			}
			res, _ := json.Marshal(proto.ForgetResult{RemainingClients: rem})
			_ = lc.writeJSON(proto.Response{ID: req.ID, Result: res})
		case proto.MethodDaemonShutdown:
			res, _ := json.Marshal(proto.ShutdownResult{OK: true})
			_ = lc.writeJSON(proto.Response{ID: req.ID, Result: res})
			return
		case proto.MethodAgentWatch:
			res, _ := json.Marshal(proto.AgentWatchResult{Watching: true})
			_ = lc.writeJSON(proto.Response{ID: req.ID, Result: res})
		case proto.MethodAgentUnwatch:
			res, _ := json.Marshal(proto.AgentWatchResult{Watching: false})
			_ = lc.writeJSON(proto.Response{ID: req.ID, Result: res})
		case proto.MethodDaemonHandoff:
			var hp proto.HandoffParams
			_ = json.Unmarshal(req.Params, &hp)
			d.mu.Lock()
			if hp.Release > 0 {
				d.release = hp.Release
				if hp.Release == 2000 {
					d.version = "0.3.2"
				}
			}
			hcb := d.onHandoff
			d.mu.Unlock()
			res, _ := json.Marshal(proto.HandoffResult{})
			sendResp := func() {
				_ = lc.writeJSON(proto.Response{ID: req.ID, Result: res})
			}
			if hcb != nil {
				hcb(lc, sendResp)
			} else {
				sendResp()
			}
		default:
			_ = lc.writeJSON(proto.Response{
				ID:    req.ID,
				Error: &proto.RPCError{Code: proto.ErrMethodNotFound, Message: req.Method},
			})
		}
	}
}

type laneSSHProvider struct {
	mu              sync.Mutex
	bindings        map[int64][2]string
	clients         map[int64]*ssh.Client
	labels          map[int64]string
	onAcquire       func(ctx context.Context, hostID int64) error
	onAcquireResult func(ctx context.Context, hostID int64) (bool, *ssh.Client, func(), string, string, error)
}

func (p *laneSSHProvider) AcquireSSH(ctx context.Context, _, hostID int64) (*ssh.Client, func(), string, string, error) {
	p.mu.Lock()
	resCB := p.onAcquireResult
	cb := p.onAcquire
	p.mu.Unlock()
	if resCB != nil {
		if ok, c, rel, fp, user, err := resCB(ctx, hostID); ok {
			return c, rel, fp, user, err
		}
	}
	if cb != nil {
		if err := cb(ctx, hostID); err != nil {
			return nil, nil, "", "", err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	b, ok := p.bindings[hostID]
	c := p.clients[hostID]
	if !ok || c == nil {
		return nil, nil, "", "", ErrNotConnected
	}
	return c, func() {}, b[1], b[0], nil
}

func (p *laneSSHProvider) HostBinding(_ context.Context, _, hostID int64) (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, ok := p.bindings[hostID]
	if !ok {
		return "", "", store.ErrNotFound
	}
	return b[0], b[1], nil
}

func (p *laneSSHProvider) UserLabel(_ context.Context, userID int64) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if lbl, ok := p.labels[userID]; ok {
		return lbl
	}
	return fmt.Sprintf("user-%d", userID)
}

func (p *laneSSHProvider) DeleteHost(hostID int64) {
	p.mu.Lock()
	delete(p.bindings, hostID)
	delete(p.clients, hostID)
	p.mu.Unlock()
}

type connLaneHarness struct {
	t        *testing.T
	mgr      *Manager
	store    *store.Store
	daemon   *laneFakeDaemon
	sshProv  *laneSSHProvider
	sshA     *ssh.Client
	sshB     *ssh.Client
	userA    int64
	userB    int64
	hostA    int64
	hostB    int64
	fp       string
	sshUser  string
	home     string
	libDir   string
	stateDir string
	mid      string

	mu           sync.Mutex
	stopCalls    int
	serveCalls   int
	rollbackVer  string
	rollbackRel  int64
	rollbackMf   *proto.Manifest
	onStop       func(cmd string)
	onServe      func(cmd string)
	onExec       func(cmd string) (bool, string, uint32)
	disconnectCh chan *Client
	laneWaitCh   chan struct{}
	laneWaitOnce sync.Once
}

func newConnLaneHarness(t *testing.T, label string, twoHosts bool, initVer string, initRel int64, initMf proto.Manifest, cfgMut func(*ManagerConfig, *connLaneHarness)) *connLaneHarness {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}
	home := t.TempDir()
	uidStr := strconv.Itoa(os.Getuid())
	mid := "a1" + strings.Repeat("b", 30)
	libDir := filepath.Join(home, ".local", "lib", "corral")
	stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", mid)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"corrald-0.3.1-1000", "corrald-0.3.2-2000", "corrald-0.3.3-3000"} {
		if err := os.MkdirAll(filepath.Join(libDir, v), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	d := startLaneFakeDaemon(t, label, stateDir, mid, initVer, initRel, initMf)

	h := &connLaneHarness{
		t:            t,
		daemon:       d,
		fp:           "fp-lane-" + label,
		sshUser:      "svcuser",
		home:         home,
		libDir:       libDir,
		stateDir:     stateDir,
		mid:          mid,
		rollbackVer:  "0.3.1",
		rollbackRel:  1000,
		disconnectCh: make(chan *Client, 16),
		laneWaitCh:   make(chan struct{}),
	}

	srv := testutil.StartSSHServer(t, h.sshUser, "testpass", home)
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		h.mu.Lock()
		execCb := h.onExec
		h.mu.Unlock()
		if execCb != nil {
			if handled, out, code := execCb(cmd); handled {
				return func(ch ssh.Channel) {
					defer ch.Close()
					if out != "" {
						_, _ = ch.Write([]byte(out))
					}
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{code}))
				}
			}
		}
		if strings.Contains(cmd, " stop") {
			h.mu.Lock()
			h.stopCalls++
			cb := h.onStop
			h.mu.Unlock()
			if cb != nil {
				cb(cmd)
			}
			return func(ch ssh.Channel) {
				defer ch.Close()
				_, _ = ch.Write([]byte("result=ok\nstopped=true\n"))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		}
		if strings.Contains(cmd, " serve ") {
			h.mu.Lock()
			h.serveCalls++
			rbVer := h.rollbackVer
			rbRel := h.rollbackRel
			rbMf := h.rollbackMf
			cb := h.onServe
			h.mu.Unlock()
			// Real corrald serve always generates a new instance token.
			if strings.Contains(cmd, "corrald-0.3.1-1000") {
				d.RotateInstance(t, rbVer, rbRel, rbMf)
			} else {
				d.RotateInstance(t, "", 0, nil)
			}
			if cb != nil {
				cb(cmd)
			}
			return func(ch ssh.Channel) {
				defer ch.Close()
				_, _ = ch.Write([]byte("result=ok\npid=202\nsocket=" + d.sockPath + "\n"))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		}
		return testutil.ShellExec(home, func(string) bool { return true })(cmd)
	})

	dialSSH := func() *ssh.Client {
		c, err := ssh.Dial("tcp", srv.Addr.String(), &ssh.ClientConfig{
			User:            h.sshUser,
			Auth:            []ssh.AuthMethod{ssh.Password("testpass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			Timeout:         5 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	h.sshA = dialSSH()
	if twoHosts {
		h.sshB = dialSSH()
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h.store = st

	ctx := context.Background()
	consentedBytes, _ := proto.MarshalManifest(proto.DefaultManifest())
	seedHost := func(uname, display, box string, sshC *ssh.Client) (int64, int64) {
		u, err := st.CreateUser(ctx, uname, display, "hash", "admin")
		if err != nil {
			t.Fatal(err)
		}
		host, err := st.CreateHost(ctx, &store.Host{
			OwnerID: u.ID, Name: box, Address: "127.0.0.1", Port: srv.Addr.Port,
			Username: h.sshUser, Auth: "password",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PinHostKey(ctx, u.ID, host.ID, &store.HostKey{KeyType: "ssh-ed25519", KeyData: []byte("k"), Fingerprint: h.fp}); err != nil {
			t.Fatal(err)
		}
		if err := st.RecordSSHVerified(ctx, host.ID, h.fp, h.sshUser); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID:           host.ID,
			State:            StateRunning,
			BoundFingerprint: h.fp,
			BoundUsername:    h.sshUser,
			BoundGateway:     "gw-lane-test",
			ManifestJSON:     string(consentedBytes),
			Version:          initVer,
			Release:          initRel,
			MachineID:        mid,
			SocketPath:       d.sockPath,
		}); err != nil {
			t.Fatal(err)
		}
		return u.ID, host.ID
	}

	h.userA, h.hostA = seedHost("acct-u1-"+label, "User One", "host-1-"+label, h.sshA)
	h.sshProv = &laneSSHProvider{
		bindings: map[int64][2]string{h.hostA: {h.sshUser, h.fp}},
		clients:  map[int64]*ssh.Client{h.hostA: h.sshA},
		labels:   map[int64]string{h.userA: "acct-u1"},
	}
	if twoHosts {
		h.userB, h.hostB = seedHost("acct-u2-"+label, "User Two", "host-2-"+label, h.sshB)
		h.sshProv.bindings[h.hostB] = [2]string{h.sshUser, h.fp}
		h.sshProv.clients[h.hostB] = h.sshB
		h.sshProv.labels[h.userB] = "acct-u2"
		d.mu.Lock()
		d.remainingClients = 1
		d.mu.Unlock()
	}

	distM := proto.DefaultManifest()
	distHash, _ := proto.ManifestSHA256(distM)
	cfg := ManagerConfig{
		Store:           st,
		Dist:            &Dist{Version: initVer, Release: initRel, Manifest: distM, ManifestHash: distHash},
		GatewayID:       "gw-lane-test",
		HealthInterval:  time.Hour,
		RestartBackoffs: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
		CrashWindow:     30 * time.Minute,
		CrashThreshold:  2,
		ProbeOverride: func(context.Context, *ssh.Client) (*HostProbe, error) {
			return &HostProbe{
				OS: "Linux", Machine: "x86_64", Arch: "amd64", UID: uidStr,
				Home: home, HomeWritable: true, FreeKB: 100000, MachineID: mid,
				HasSymlink:    true,
				CurrentTarget: "corrald-0.3.2-2000/corrald",
				Versions:      []string{"corrald-0.3.1-1000", "corrald-0.3.2-2000"},
				LibDir:        libDir,
				CurrentBin:    filepath.Join(libDir, "corrald"),
				StateDir:      stateDir,
				FailedJSON:    filepath.Join(stateDir, "failed.json"),
				SocketPath:    d.sockPath,
			}, nil
		},
		SSH: h.sshProv,
		AfterDisconnectReturn: func(_, _ string, c *Client) {
			select {
			case h.disconnectCh <- c:
			default:
			}
		},
		OnLaneWait: func(_, _ string) {
			h.laneWaitOnce.Do(func() { close(h.laneWaitCh) })
		},
	}
	if cfgMut != nil {
		cfgMut(&cfg, h)
	}
	h.mgr = NewManager(cfg)
	t.Cleanup(func() { h.mgr.Close() })
	return h
}

func (h *connLaneHarness) armCrashWindow(sc *sharedConn, count int) {
	sc.mu.Lock()
	sc.updatedAt = time.Now()
	sc.updateTargetVer = "0.3.2"
	sc.updateTargetRel = 2000
	sc.updateCrashCount = count
	sc.mu.Unlock()
	if h.store != nil {
		ids := []int64{h.hostA}
		if h.hostB > 0 {
			ids = append(ids, h.hostB)
		}
		_ = h.store.UpdateCorraldCrashWindowForHosts(
			context.Background(), ids,
			time.Now().Unix(), "0.3.2", 2000, "", 0, "", count,
		)
	}
}

func (h *connLaneHarness) waitDisconnectReturn(t *testing.T, want *Client, label string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case got := <-h.disconnectCh:
			if want == nil || got == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for AfterDisconnectReturn (%s)", label)
		}
	}
}

func (h *connLaneHarness) counts() (stops, serves int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stopCalls, h.serveCalls
}

func (h *connLaneHarness) resetCounts() {
	h.mu.Lock()
	h.stopCalls = 0
	h.serveCalls = 0
	h.mu.Unlock()
}

// a. status shows running/old version without the failure for a moment when a rollback completes
func TestConnLane_a_RollbackNeverShowsRunningWithoutFailure(t *testing.T) {

	rbGate := newTestGate()
	h := newConnLaneHarness(t, "a", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.AfterRollbackReconnect = func(_, _ string) {
			rbGate.EnterOnceAndWait()
		}
	})
	t.Cleanup(rbGate.Release)

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
	if sc == nil {
		t.Fatal("expected sharedConn for hostA")
	}
	h.armCrashWindow(sc, 1)
	sc.mu.Lock()
	c1 := sc.client
	sc.mu.Unlock()

	_ = c1.Close()
	rbGate.WaitEntered(t, "AfterRollbackReconnect")

	// Check Status directly while rollback has reconnected but has not yet committed update_failed.
	stDirect, err := h.mgr.Status(ctx, h.userA, h.hostA)
	if err != nil {
		t.Fatalf("Status during rollback pause: %v", err)
	}
	if stDirect.State == StateRunning && (stDirect.Error == nil || stDirect.Error.Code != "update_failed") {
		t.Fatalf("torn Status during rollback completion: state=%s version=%s error=%+v", stDirect.State, stDirect.Version, stDirect.Error)
	}

	// Also race a concurrent OnHostConnected during the same window.
	connDone := make(chan struct{})
	go func() {
		defer close(connDone)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	}()
	select {
	case <-connDone:
	case <-h.laneWaitCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for concurrent OnHostConnected or lane wait")
	}

	stConcurrent, err := h.mgr.Status(ctx, h.userA, h.hostA)
	if err != nil {
		t.Fatalf("Status after concurrent attach during rollback: %v", err)
	}
	if stConcurrent.State == StateRunning && (stConcurrent.Error == nil || stConcurrent.Error.Code != "update_failed") {
		t.Fatalf("torn Status after concurrent attach during rollback: state=%s version=%s error=%+v", stConcurrent.State, stConcurrent.Version, stConcurrent.Error)
	}

	rbGate.Release()
	waitChan(t, connDone, "concurrent OnHostConnected")
	h.waitDisconnectReturn(t, c1, "rollback c1")

	stFinal, err := h.mgr.Status(ctx, h.userA, h.hostA)
	if err != nil {
		t.Fatalf("final Status: %v", err)
	}
	if stFinal.State != StateRunning || stFinal.Version != "0.3.1" || stFinal.Error == nil || stFinal.Error.Code != "update_failed" {
		t.Fatalf("final Status = state=%s version=%s err=%+v, want running/0.3.1/update_failed", stFinal.State, stFinal.Version, stFinal.Error)
	}
}

// b. a second real disconnect during recovery is not counted / does not reach the rollback
func TestConnLane_b_SecondRealDisconnectDuringRecoveryReachesRollback(t *testing.T) {

	rec1Gate := newTestGate()
	var c2Mu sync.Mutex
	var c2Ref *Client
	c2Returned := make(chan struct{})
	var c2RetOnce sync.Once
	c1Returned := make(chan struct{})
	var c1RetOnce sync.Once
	var c1Ref *Client

	h := newConnLaneHarness(t, "b", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.BeforeRecoveryDefer = func(_, _ string) {
			rec1Gate.EnterOnceAndWait()
		}
		cfg.AfterDisconnectReturn = func(_, _ string, c *Client) {
			c2Mu.Lock()
			isC1 := c1Ref != nil && c == c1Ref
			isC2 := c2Ref != nil && c == c2Ref
			c2Mu.Unlock()
			if isC1 {
				c1RetOnce.Do(func() { close(c1Returned) })
			}
			if isC2 {
				c2RetOnce.Do(func() { close(c2Returned) })
			}
		}
	})
	t.Cleanup(rec1Gate.Release)

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
	if sc == nil {
		t.Fatal("expected sharedConn for hostA")
	}
	h.armCrashWindow(sc, 0)
	sc.mu.Lock()
	c1 := sc.client
	sc.mu.Unlock()
	c2Mu.Lock()
	c1Ref = c1
	c2Mu.Unlock()

	// 1st real disconnect -> recovery 1 installs c2 and pauses before its defer clears recovering.
	_ = c1.Close()
	rec1Gate.WaitEntered(t, "BeforeRecoveryDefer")

	sc.mu.Lock()
	c2 := sc.client
	sc.mu.Unlock()
	if c2 == nil || c2 == c1 || c2.Closed() {
		t.Fatalf("expected live c2 after 1st recovery; c1=%p c2=%p", c1, c2)
	}
	c2Mu.Lock()
	c2Ref = c2
	c2Mu.Unlock()

	// 2nd real disconnect while 1st recovery is still active.
	_ = c2.Close()
	select {
	case <-c2Returned:
		// On main: handleUnexpectedDisconnect saw sc.recovering==true and returned without counting c2.
	case <-h.laneWaitCh:
		// In stage 2: c2's disconnect waits on the account lane.
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for c2 disconnect handling or lane wait")
	}

	// Concurrent OnHostConnected installs a fresh c3 before recovery 1 finishes.
	connDone := make(chan struct{})
	go func() {
		defer close(connDone)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	}()
	select {
	case <-connDone:
	case <-h.laneWaitCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for OnHostConnected or lane wait")
	}

	// Release recovery 1 and wait for all recovery/attach work to complete.
	rec1Gate.Release()
	waitChan(t, c1Returned, "c1 disconnect return")
	waitChan(t, c2Returned, "c2 disconnect return")
	waitChan(t, connDone, "OnHostConnected")

	ch, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatalf("CorraldHostByID: %v", err)
	}
	if ch.Version != "0.3.1" || ch.Release != 1000 {
		sc.mu.Lock()
		cnt := sc.updateCrashCount
		sc.mu.Unlock()
		t.Fatalf("2nd real disconnect during recovery did not roll back: state=%s version=%s release=%d crashCount=%d", ch.State, ch.Version, ch.Release, cnt)
	}
	if le := decodeLastError(ch.LastError); le == nil || le.Code != "update_failed" {
		t.Fatalf("expected update_failed after rollback, got %q", ch.LastError)
	}
}

// c. a new instance token (every serve makes one; the fake daemon must do so too)
// lets an attach bypass the rollback, and the failure notice is lost
func TestConnLane_c_NewInstanceTokenAttachBypassesRollbackAndLosesNotice(t *testing.T) {

	rbHelloGate := newTestGate()
	h := newConnLaneHarness(t, "c", false, "0.3.2", 2000, proto.DefaultManifest(), nil)
	t.Cleanup(rbHelloGate.Release)

	h.daemon.mu.Lock()
	h.daemon.onHello = func(ver string, _ int64, _ int) error {
		if ver == "0.3.1" {
			rbHelloGate.EnterOnceAndWait()
		}
		return nil
	}
	h.daemon.mu.Unlock()

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
	if sc == nil {
		t.Fatal("expected sharedConn for hostA")
	}
	h.armCrashWindow(sc, 1)
	sc.mu.Lock()
	c1 := sc.client
	sc.mu.Unlock()

	// Drop c1 -> rollback runs serve(0.3.1) which rotates instance-token, then pauses in 0.3.1 Hello.
	_ = c1.Close()
	rbHelloGate.WaitEntered(t, "rollback 0.3.1 Hello")

	// Concurrent attach sees the new instance token from serve(0.3.1) before rollback publishes it.
	connDone := make(chan struct{})
	go func() {
		defer close(connDone)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	}()
	select {
	case <-connDone:
	case <-h.laneWaitCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for concurrent OnHostConnected or lane wait")
	}

	rbHelloGate.Release()
	waitChan(t, connDone, "concurrent OnHostConnected")
	h.waitDisconnectReturn(t, c1, "rollback c1")

	st, err := h.mgr.Status(ctx, h.userA, h.hostA)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	notices, err := h.store.ListUnseenCorraldUpdateNotices(ctx, h.userA)
	if err != nil {
		t.Fatalf("ListUnseenCorraldUpdateNotices: %v", err)
	}
	foundFail := false
	for _, n := range notices {
		if !n.Success && n.HostID == h.hostA && n.NewVersion == "0.3.2" && n.OldVersion == "0.3.1" {
			foundFail = true
			break
		}
	}
	if st.State != StateRunning || st.Version != "0.3.1" || st.Error == nil || st.Error.Code != "update_failed" || !foundFail {
		t.Fatalf("attach with rotated token bypassed rollback: state=%s version=%s error=%+v failureNotice=%v (notices=%d)", st.State, st.Version, st.Error, foundFail, len(notices))
	}
}

// d. one daemon ends up as two shared connections, and is stopped and started twice
func TestConnLane_d_OneDaemonSplitIntoTwoSharedConnsAndRolledBackTwice(t *testing.T) {

	recHelloGate := newTestGate()
	var failHelloBeforeServe sync.Mutex
	failNextHello := false
	pauseAfterServe := false

	h := newConnLaneHarness(t, "d", true, "0.3.2", 2000, proto.DefaultManifest(), nil)
	t.Cleanup(recHelloGate.Release)

	h.mu.Lock()
	h.onServe = func(cmd string) {
		if strings.Contains(cmd, "corrald-0.3.2-2000") {
			failHelloBeforeServe.Lock()
			failNextHello = false
			pauseAfterServe = true
			failHelloBeforeServe.Unlock()
		}
	}
	h.mu.Unlock()

	h.daemon.mu.Lock()
	h.daemon.onHello = func(_ string, _ int64, _ int) error {
		failHelloBeforeServe.Lock()
		shouldFail := failNextHello
		shouldPause := pauseAfterServe
		failHelloBeforeServe.Unlock()
		if shouldFail {
			return errors.New("daemon restarting")
		}
		if shouldPause {
			recHelloGate.EnterOnceAndWait()
		}
		return nil
	}
	h.daemon.mu.Unlock()

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)
	scA := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
	scB := h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUser)
	if scA == nil || scA != scB {
		t.Fatalf("expected hostA and hostB to share one sharedConn initially: scA=%p scB=%p", scA, scB)
	}
	h.armCrashWindow(scA, 0)
	scA.mu.Lock()
	c1 := scA.client
	scA.mu.Unlock()

	// Force 1st disconnect to restart via `serve` (which rotates instance-token),
	// then pause recovery's reconnect in Hello before publishing the new token onto scA.
	failHelloBeforeServe.Lock()
	failNextHello = true
	failHelloBeforeServe.Unlock()
	_ = c1.Close()
	recHelloGate.WaitEntered(t, "recovery 1 post-serve Hello")

	// While recovery holds scA with old token, hostA attaches and reads the new token.
	connADone := make(chan struct{})
	go func() {
		defer close(connADone)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	}()
	select {
	case <-connADone:
	case <-h.laneWaitCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for hostA OnHostConnected or lane wait")
	}

	recHelloGate.Release()
	waitChan(t, connADone, "hostA OnHostConnected")
	h.waitDisconnectReturn(t, c1, "1st disconnect c1")

	connsAfterRec1 := h.mgr.SharedConnCount()
	h.resetCounts()

	// Collect current clients across hostA and hostB before triggering 2nd disconnect.
	curClients := make(map[*Client]struct{})
	for _, hid := range []int64{h.hostA, h.hostB} {
		if sc := h.mgr.sharedConnForHost(hid, h.fp, h.sshUser); sc != nil {
			sc.mu.Lock()
			if sc.client != nil {
				curClients[sc.client] = struct{}{}
			}
			sc.mu.Unlock()
		}
	}
	if len(curClients) == 0 {
		t.Fatal("expected at least one active client before 2nd disconnect")
	}
	h.daemon.DropAllClients()
	for len(curClients) > 0 {
		select {
		case got := <-h.disconnectCh:
			delete(curClients, got)
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for 2nd disconnect returns (%d remaining)", len(curClients))
		}
	}

	stops, serves := h.counts()
	if connsAfterRec1 != 1 || stops != 1 || serves != 1 {
		t.Fatalf("single daemon split across sharedConns: connsAfterRec1=%d rollback stops=%d serves=%d (want 1, 1, 1)", connsAfterRec1, stops, serves)
	}
}

// e. recovery replaces a client that stays alive after Manager.Close()
func TestConnLane_e_RecoveryLeaksReplacedClientAfterClose(t *testing.T) {

	recHelloGate := newTestGate()
	var pauseHello sync.Mutex
	armPause := false

	h := newConnLaneHarness(t, "e", false, "0.3.2", 2000, proto.DefaultManifest(), nil)
	t.Cleanup(recHelloGate.Release)

	h.daemon.mu.Lock()
	h.daemon.onHello = func(_ string, _ int64, _ int) error {
		pauseHello.Lock()
		p := armPause
		pauseHello.Unlock()
		if p {
			recHelloGate.EnterOnceAndWait()
		}
		return nil
	}
	h.daemon.mu.Unlock()

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
	if sc == nil {
		t.Fatal("expected sharedConn for hostA")
	}
	sc.mu.Lock()
	c1 := sc.client
	sc.mu.Unlock()

	pauseHello.Lock()
	armPause = true
	pauseHello.Unlock()

	// Drop c1 -> recovery enters reconnectSharedConnForHost (capturing oldClient=c1) and pauses in Hello for c3.
	_ = c1.Close()
	recHelloGate.WaitEntered(t, "recovery Hello for c3")

	// While recovery is paused, OnHostConnected installs c2 on sc.
	connDone := make(chan struct{})
	go func() {
		defer close(connDone)
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	}()
	select {
	case <-connDone:
	case <-h.laneWaitCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for OnHostConnected or lane wait")
	}

	sc.mu.Lock()
	c2 := sc.client
	sc.mu.Unlock()

	recHelloGate.Release()
	waitChan(t, connDone, "OnHostConnected")
	h.waitDisconnectReturn(t, c1, "recovery c1")

	h.mgr.Close()

	if c2 != nil && c2 != c1 {
		wasClosed := c2.Closed()
		hctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		health, err := c2.Health(hctx)
		cancel()
		if !wasClosed || err == nil {
			_ = c2.Close()
			t.Fatalf("replaced client c2 stayed alive after Manager.Close(): closed=%v healthOK=%v err=%v", wasClosed, health != nil, err)
		}
	}
	h.daemon.WaitZeroConns(t)
}

// f. deleting a host, closing the manager or disabling during a rollback still runs remote stop/serve
func TestConnLane_f_LifecycleDuringRollbackStopsRemoteStopAndServe(t *testing.T) {

	rbManifest := proto.DefaultManifest()

	for _, tc := range []string{"delete_host", "manager_close", "admin_disable"} {
		t.Run(tc, func(t *testing.T) {
			manifestGate := newTestGate()
			manifestCtxDone := make(chan struct{})
			var mfOnce sync.Once
			var mgrRef *Manager

			h := newConnLaneHarness(t, "f-"+tc, false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
				cfg.ManifestOverride = func(mctx context.Context, _ *ssh.Client, _ string) (proto.Manifest, error) {
					var aborted bool
					mfOnce.Do(func() {
						manifestGate.entOnce.Do(func() { close(manifestGate.entered) })
						var bgDone <-chan struct{}
						if tc == "manager_close" && mgrRef != nil && mgrRef.bgCtx != nil {
							bgDone = mgrRef.bgCtx.Done()
						}
						select {
						case <-mctx.Done():
							aborted = true
							close(manifestCtxDone)
						case <-bgDone:
							// On main, Close() cancels m.bgCtx while rollback's rctx is still Background().
						case <-manifestGate.release:
						}
					})
					if aborted || mctx.Err() != nil {
						return proto.Manifest{}, mctx.Err()
					}
					return rbManifest, nil
				}
			})
			mgrRef = h.mgr
			t.Cleanup(manifestGate.Release)

			ctx := context.Background()
			h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
			sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
			if sc == nil {
				t.Fatal("expected sharedConn for hostA")
			}
			h.armCrashWindow(sc, 1)
			sc.mu.Lock()
			c1 := sc.client
			sc.mu.Unlock()

			_ = c1.Close()
			manifestGate.WaitEntered(t, "rollback ManifestOverride")

			opDone := make(chan struct{})
			switch tc {
			case "delete_host":
				go func() {
					defer close(opDone)
					h.sshProv.DeleteHost(h.hostA)
					_ = h.store.DeleteHost(ctx, h.userA, h.hostA)
					_ = h.mgr.DeleteHostCleanup(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, false, nil)
				}()
				select {
				case <-opDone:
					manifestGate.Release()
				case <-manifestCtxDone:
				case <-time.After(10 * time.Second):
					t.Fatal("timed out waiting for delete_host or rollback cancellation")
				}
			case "manager_close":
				go func() {
					defer close(opDone)
					h.mgr.Close()
				}()
			case "admin_disable":
				go func() {
					defer close(opDone)
					h.mgr.SetAdminDisabled(ctx, true)
				}()
				select {
				case <-opDone:
					manifestGate.Release()
				case <-manifestCtxDone:
				case <-time.After(10 * time.Second):
					t.Fatal("timed out waiting for admin_disable or rollback cancellation")
				}
			}

			waitChan(t, opDone, tc)
			h.waitDisconnectReturn(t, c1, tc)

			stops, serves := h.counts()
			if stops != 0 || serves != 0 {
				t.Fatalf("%s during rollback still ran remote side effects: stop=%d serve=%d (want 0, 0)", tc, stops, serves)
			}
		})
	}
}

// g. an old reconnect extends permissions from an outdated manifest and writes wrong history
func TestConnLane_g_StaleReconnectDoesNotExtendOutdatedManifestOrWriteWrongHistory(t *testing.T) {

	v033Mf := proto.DefaultManifest()
	v033Mf.Reads = append(v033Mf.Reads, "agent-logs:stale-v033-only")
	v034Mf := proto.DefaultManifest()

	v033Gate := newTestGate()
	v033Done := make(chan struct{})
	var v033DoneOnce sync.Once
	v034Done := make(chan struct{})
	var v034DoneOnce sync.Once

	h := newConnLaneHarness(t, "g", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.BeforeManifestReview = func(_, _ string, hello *proto.HelloResult) {
			if hello != nil && hello.Version == "0.3.3" {
				v033Gate.EnterOnceAndWait()
			}
		}
		cfg.AfterManifestReview = func(_, _ string, hello *proto.HelloResult) {
			if hello == nil {
				return
			}
			switch hello.Version {
			case "0.3.3":
				v033DoneOnce.Do(func() { close(v033Done) })
			case "0.3.4":
				v034DoneOnce.Do(func() { close(v034Done) })
			}
		}
	})
	t.Cleanup(v033Gate.Release)

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
	if sc == nil {
		t.Fatal("expected sharedConn for hostA")
	}

	// 1st reconnect sees 0.3.3 (with stale-v033-only read) and pauses before manifest review.
	h.daemon.SetVersion("0.3.3", 3000, &v033Mf)
	sc.mu.Lock()
	c1 := sc.client
	sc.mu.Unlock()
	h.mgr.handleDaemonEvent(sc, c1, proto.Event{Event: proto.EventDaemonReconnect})
	v033Gate.WaitEntered(t, "v033 BeforeManifestReview")

	// 2nd reconnect advances daemon to 0.3.4 (which removed stale-v033-only).
	h.daemon.SetVersion("0.3.4", 4000, &v034Mf)
	sc.mu.Lock()
	c2 := sc.client
	sc.mu.Unlock()
	h.mgr.handleDaemonEvent(sc, c2, proto.Event{Event: proto.EventDaemonReconnect})

	v034OvertookV033 := false
	select {
	case <-v034Done:
		v034OvertookV033 = true
	case <-h.laneWaitCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for v034 review or lane wait")
	}

	v033Gate.Release()
	waitChan(t, v033Done, "v033 manifest review done")
	waitChan(t, v034Done, "v034 manifest review done")

	ch, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatalf("CorraldHostByID: %v", err)
	}
	hist, err := h.store.ListCorraldAutoAddedScopes(ctx, h.hostA)
	if err != nil {
		t.Fatalf("ListCorraldAutoAddedScopes: %v", err)
	}
	var storedM proto.Manifest
	_ = json.Unmarshal([]byte(ch.ManifestJSON), &storedM)

	for _, entry := range hist {
		if entry.FromVersion == "0.3.4" && entry.ToVersion == "0.3.3" {
			t.Fatalf("stale reconnect wrote backwards history 0.3.4->0.3.3 and extended outdated manifest (dbVer=%s reads=%v)", ch.Version, storedM.Reads)
		}
	}
	if ch.Version != "0.3.4" || ch.Release != 4000 {
		t.Fatalf("stale reconnect overwrote DB version: got %s/%d, want 0.3.4/4000", ch.Version, ch.Release)
	}
	if v034OvertookV033 && slices.Contains(storedM.Reads, "agent-logs:stale-v033-only") {
		t.Fatalf("stale 0.3.3 reconnect extended outdated read after 0.3.4 completed: reads=%v hist=%+v", storedM.Reads, hist)
	}
}

// h. a connection in standalone mode does not check the manifest after a rollback
func TestConnLane_h_StandaloneRollbackReviewsManifest(t *testing.T) {

	rbManifest := proto.DefaultManifest()
	rbManifest.Reads = append(rbManifest.Reads, "agent-logs:standalone-rb-agent")

	h := newConnLaneHarness(t, "h", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, h *connLaneHarness) {
		h.rollbackMf = &rbManifest
		// Unreadable instance token puts the connection into standalone (isolated) mode.
		cfg.InstanceTokenOverride = func(context.Context, *ssh.Client, string) (string, error) {
			return "", errors.New("instance token unreadable")
		}
		cfg.ManifestOverride = func(context.Context, *ssh.Client, string) (proto.Manifest, error) {
			return rbManifest, nil
		}
	})

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
	if sc == nil {
		t.Fatal("expected isolated sharedConn for hostA")
	}
	if sc.key.shareable() {
		t.Fatalf("expected standalone (non-shareable) connKey, got %+v", sc.key)
	}
	h.armCrashWindow(sc, 1)
	sc.mu.Lock()
	c1 := sc.client
	sc.mu.Unlock()

	_ = c1.Close()
	h.waitDisconnectReturn(t, c1, "standalone rollback")

	ch, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatalf("CorraldHostByID: %v", err)
	}
	if ch.State != StateRunning || ch.Version != "0.3.1" || ch.Release != 1000 {
		t.Fatalf("expected rollback to running 0.3.1/1000, got state=%s ver=%s rel=%d", ch.State, ch.Version, ch.Release)
	}
	if le := decodeLastError(ch.LastError); le == nil || le.Code != "update_failed" {
		t.Fatalf("expected update_failed banner, got %q", ch.LastError)
	}
	var storedM proto.Manifest
	if err := json.Unmarshal([]byte(ch.ManifestJSON), &storedM); err != nil {
		t.Fatalf("unmarshal manifest_json: %v", err)
	}
	if !slices.Contains(storedM.Reads, "agent-logs:standalone-rb-agent") {
		t.Fatalf("standalone rollback skipped manifest review: manifest_json reads=%v missing agent-logs:standalone-rb-agent", storedM.Reads)
	}
	hist, err := h.store.ListCorraldAutoAddedScopes(ctx, h.hostA)
	if err != nil || len(hist) != 1 || hist[0].FromVersion != "0.3.2" || hist[0].ToVersion != "0.3.1" {
		t.Fatalf("standalone rollback missing auto-added scope history: hist=%+v err=%v", hist, err)
	}
}

// i. a host deleted or paused while an attach waits is attached again
func TestConnLane_i_DeletedOrPausedHostWhileAttachWaitsNotReattached(t *testing.T) {

	t.Run("deleted_while_attach_waits", func(t *testing.T) {
		attachGate := newTestGate()

		h := newConnLaneHarness(t, "i-del", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.AfterConnectOpCheck = func(_ int64) {
				attachGate.EnterOnceAndWait()
			}
		})
		t.Cleanup(attachGate.Release)

		ctx := context.Background()
		connDone := make(chan struct{})
		go func() {
			defer close(connDone)
			h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		}()
		attachGate.WaitEntered(t, "AfterConnectOpCheck")

		h.sshProv.DeleteHost(h.hostA)
		if err := h.store.DeleteHost(ctx, h.userA, h.hostA); err != nil {
			t.Fatalf("DeleteHost: %v", err)
		}
		_ = h.mgr.DeleteHostCleanup(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, false, nil)

		attachGate.Release()
		waitChan(t, connDone, "OnHostConnected after delete")

		if sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser); sc != nil || h.mgr.SharedConnCount() != 0 {
			t.Fatalf("deleted host was re-attached: sharedConn=%p SharedConnCount=%d", sc, h.mgr.SharedConnCount())
		}
	})

	t.Run("paused_while_attach_waits", func(t *testing.T) {
		attachGate := newTestGate()
		var armMu sync.Mutex
		armed := false

		h := newConnLaneHarness(t, "i-pause", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.AfterConnectOpCheck = func(_ int64) {
				armMu.Lock()
				a := armed
				armMu.Unlock()
				if a {
					attachGate.EnterOnceAndWait()
				}
			}
		})
		t.Cleanup(attachGate.Release)

		ctx := context.Background()
		// Initial connect so Pause has an active connection to detach and shut down.
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		if h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser) == nil {
			t.Fatal("expected initial sharedConn")
		}

		armMu.Lock()
		armed = true
		armMu.Unlock()

		connDone := make(chan struct{})
		go func() {
			defer close(connDone)
			h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		}()
		attachGate.WaitEntered(t, "AfterConnectOpCheck (2nd attach)")

		if err := h.mgr.Pause(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
			t.Fatalf("Pause: %v", err)
		}

		attachGate.Release()
		waitChan(t, connDone, "OnHostConnected after pause")

		if sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser); sc != nil || h.mgr.SharedConnCount() != 0 {
			t.Fatalf("paused host was re-attached: sharedConn=%p SharedConnCount=%d", sc, h.mgr.SharedConnCount())
		}
	})
}

// Guard 1: a normal hot-update handover is never counted as a crash.
func TestConnLane_Guard_HotUpdateHandoverNotCountedAsCrash(t *testing.T) {
	v033Done := make(chan struct{})
	var v033Once sync.Once
	v033Mf := proto.DefaultManifest()

	h := newConnLaneHarness(t, "guard-handover", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.AfterManifestReview = func(_, _ string, hello *proto.HelloResult) {
			if hello != nil && hello.Version == "0.3.3" {
				v033Once.Do(func() { close(v033Done) })
			}
		}
	})

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
	if sc == nil {
		t.Fatal("expected sharedConn for hostA")
	}
	sc.mu.Lock()
	c1 := sc.client
	sc.mu.Unlock()
	// Arm crash count at 1 with threshold=2 so any spurious crash count would trigger rollback.
	h.armCrashWindow(sc, 1)

	// When reconnect dials the new 0.3.3 daemon, close the old process stream
	// before reconnect publishes the new client (matching real handoff exit).
	var closeOldOnce sync.Once
	h.daemon.mu.Lock()
	h.daemon.onHello = func(ver string, _ int64, _ int) error {
		if ver == "0.3.3" {
			closeOldOnce.Do(func() { _ = c1.Close() })
		}
		return nil
	}
	h.daemon.mu.Unlock()

	// Another gateway hot-updates the daemon to 0.3.3 (new token + epoch) and
	// broadcasts EventDaemonReconnect on the old process stream.
	h.daemon.RotateInstance(t, "0.3.3", 3000, &v033Mf)
	h.daemon.SendEventToAll(proto.Event{Event: proto.EventDaemonReconnect}, false)

	waitChan(t, v033Done, "v033 handover reconnect")

	ch, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatalf("CorraldHostByID: %v", err)
	}
	if ch.State != StateRunning || ch.Version != "0.3.3" || ch.Release != 3000 {
		t.Fatalf("expected running 0.3.3/3000 after handover, got state=%s ver=%s rel=%d", ch.State, ch.Version, ch.Release)
	}
	if le := decodeLastError(ch.LastError); le != nil {
		t.Fatalf("expected no error after normal handover, got %+v", le)
	}
	sc.mu.Lock()
	cnt := sc.updateCrashCount
	sc.mu.Unlock()
	if cnt != 1 {
		t.Fatalf("normal hot-update handover incremented crash count: got %d, want 1", cnt)
	}
	if stops, serves := h.counts(); stops != 0 || serves != 0 {
		t.Fatalf("normal handover should not run stop/serve: stops=%d serves=%d", stops, serves)
	}
}

// Guard 2: two hosts on one connection: one stop, one serve, both get the
// history entry from the true previous version.
func TestConnLane_Guard_SharedTwoHostsSingleRollbackAndTruePrevVersion(t *testing.T) {
	rbManifest := proto.DefaultManifest()
	rbManifest.Reads = append(rbManifest.Reads, "agent-logs:shared-guard-agent")

	h := newConnLaneHarness(t, "guard-shared", true, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, h *connLaneHarness) {
		h.rollbackMf = &rbManifest
		cfg.ManifestOverride = func(context.Context, *ssh.Client, string) (proto.Manifest, error) {
			return rbManifest, nil
		}
	})

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	h.mgr.OnHostConnected(ctx, h.userB, h.hostB, "acct-u2", h.fp, h.sshUser, h.sshB)
	scA := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
	scB := h.mgr.sharedConnForHost(h.hostB, h.fp, h.sshUser)
	if scA == nil || scA != scB {
		t.Fatalf("expected both hosts on one sharedConn: scA=%p scB=%p", scA, scB)
	}
	h.armCrashWindow(scA, 1)
	scA.mu.Lock()
	c1 := scA.client
	scA.mu.Unlock()

	_ = c1.Close()
	h.waitDisconnectReturn(t, c1, "shared rollback")

	stops, serves := h.counts()
	if stops != 1 || serves != 1 {
		t.Fatalf("expected exactly 1 stop and 1 serve for shared connection, got stop=%d serve=%d", stops, serves)
	}
	if n := h.mgr.SharedConnCount(); n != 1 {
		t.Fatalf("expected 1 sharedConn after shared rollback, got %d", n)
	}
	for _, hid := range []int64{h.hostA, h.hostB} {
		ch, err := h.store.CorraldHostByID(ctx, hid)
		if err != nil {
			t.Fatalf("CorraldHostByID(%d): %v", hid, err)
		}
		if ch.State != StateRunning || ch.Version != "0.3.1" || ch.Release != 1000 {
			t.Fatalf("host %d state=%s ver=%s rel=%d, want running 0.3.1/1000", hid, ch.State, ch.Version, ch.Release)
		}
		if le := decodeLastError(ch.LastError); le == nil || le.Code != "update_failed" || le.TargetVersion != "0.3.2" || le.FallbackVersion != "0.3.1" {
			t.Fatalf("host %d expected update_failed(0.3.2->0.3.1), got %q", hid, ch.LastError)
		}
		hist, err := h.store.ListCorraldAutoAddedScopes(ctx, hid)
		if err != nil || len(hist) != 1 || hist[0].FromVersion != "0.3.2" || hist[0].ToVersion != "0.3.1" {
			t.Fatalf("host %d auto-added scope history = %+v (err=%v), want 1 entry 0.3.2->0.3.1", hid, hist, err)
		}
	}
}

// Amendment 1: Recovery sleeping between tries is cancelled by attach and pause.
func TestConnLane_Amend1_SleepingRecoveryCancelledByAttachAndPause(t *testing.T) {
	t.Run("cancelled_by_attach", func(t *testing.T) {
		lostCh := make(chan struct{})
		var lostOnce sync.Once
		h := newConnLaneHarness(t, "a1-attach", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.RestartBackoffs = []time.Duration{time.Hour, time.Hour, time.Hour}
			cfg.OnCoverageChanged = func(_ []int64) {
				lostOnce.Do(func() { close(lostCh) })
			}
		})

		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
		sc.mu.Lock()
		c1 := sc.client
		sc.mu.Unlock()

		// Reset lostOnce after initial attach by waiting on a fresh coverage signal
		// triggered when Step 0 releases the lane and enters the 1h backoff sleep.
		sleepEntered := make(chan struct{})
		var sleepOnce sync.Once
		h.mgr.SetWatchCallbacks(nil, func(_ []int64) {
			if ch, err := h.store.CorraldHostByID(ctx, h.hostA); err == nil && ch.State == StateLost {
				sleepOnce.Do(func() { close(sleepEntered) })
			}
		})

		_ = c1.Close()
		waitChan(t, sleepEntered, "recovery entered backoff sleep")

		// Attach must cancel the sleeping recovery immediately and connect without waiting 1h.
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		h.waitDisconnectReturn(t, c1, "sleeping recovery cancelled by attach")

		st, err := h.mgr.Status(ctx, h.userA, h.hostA)
		if err != nil || st.State != StateRunning || st.Running == nil {
			t.Fatalf("expected running after attach cancelled sleeping recovery, got st=%+v err=%v", st, err)
		}
	})

	t.Run("cancelled_by_pause", func(t *testing.T) {
		h := newConnLaneHarness(t, "a1-pause", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.RestartBackoffs = []time.Duration{time.Hour, time.Hour, time.Hour}
		})

		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
		sc.mu.Lock()
		c1 := sc.client
		sc.mu.Unlock()

		sleepEntered := make(chan struct{})
		var sleepOnce sync.Once
		h.mgr.SetWatchCallbacks(nil, func(_ []int64) {
			if ch, err := h.store.CorraldHostByID(ctx, h.hostA); err == nil && ch.State == StateLost {
				sleepOnce.Do(func() { close(sleepEntered) })
			}
		})

		_ = c1.Close()
		waitChan(t, sleepEntered, "recovery entered backoff sleep")

		if err := h.mgr.Pause(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
			t.Fatalf("Pause: %v", err)
		}
		h.waitDisconnectReturn(t, c1, "sleeping recovery cancelled by pause")

		if h.mgr.SharedConnCount() != 0 {
			t.Fatalf("expected 0 sharedConns after pause, got %d", h.mgr.SharedConnCount())
		}
	})
}

// Amendment 2: Lost connections are always recovered across all three handoff/op exits.
func TestConnLane_Amend2_LostConnectionAlwaysRecovered(t *testing.T) {
	t.Run("reconnect_fails_after_handover", func(t *testing.T) {
		var failMu sync.Mutex
		failHello := false
		failSeen := make(chan struct{})
		var failOnce sync.Once
		recoveredCh := make(chan struct{})
		var recOnce sync.Once

		h := newConnLaneHarness(t, "a2-reconn", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.AfterManifestReview = func(_, _ string, hello *proto.HelloResult) {
				if hello != nil && hello.Version == "0.3.3" {
					recOnce.Do(func() { close(recoveredCh) })
				}
			}
		})

		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
		sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
		h.armCrashWindow(sc, 1) // threshold=2: any crash count would trigger rollback!

		sc.mu.Lock()
		c1 := sc.client
		sc.mu.Unlock()

		// Make the first handover reconnect fail (and close c1), then succeed on recovery.
		h.daemon.mu.Lock()
		h.daemon.onHello = func(ver string, _ int64, _ int) error {
			failMu.Lock()
			f := failHello
			if f {
				failHello = false
			}
			failMu.Unlock()
			if f {
				_ = c1.Close()
				failOnce.Do(func() { close(failSeen) })
				return errors.New("injected handover reconnect failure")
			}
			return nil
		}
		h.daemon.mu.Unlock()

		failMu.Lock()
		failHello = true
		failMu.Unlock()
		v033Mf := proto.DefaultManifest()
		h.daemon.RotateInstance(t, "0.3.3", 3000, &v033Mf)
		h.daemon.SendEventToAll(proto.Event{Event: proto.EventDaemonReconnect}, false)

		waitChan(t, failSeen, "handover reconnect failure")
		waitChan(t, recoveredCh, "recovery after failed handover reconnect")

		st, err := h.mgr.Status(ctx, h.userA, h.hostA)
		if err != nil || st.State != StateRunning || st.Version != "0.3.3" || st.Running == nil {
			t.Fatalf("expected running 0.3.3 after failed handover recovery, got st=%+v err=%v", st, err)
		}
		sc.mu.Lock()
		cnt := sc.updateCrashCount
		sc.mu.Unlock()
		if cnt != 1 {
			t.Fatalf("failed handover reconnect was counted as a crash: crashCount=%d, want 1", cnt)
		}
	})

	t.Run("update_fails_with_dead_client", func(t *testing.T) {
		recoveredCh := make(chan struct{})
		var recOnce sync.Once
		var h *connLaneHarness

		h = newConnLaneHarness(t, "a2-updfail", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.BeforeUpdateStage = func(_ int64, _ string) {
				// Kill the live client while update owns the account, then fail the update.
				if sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser); sc != nil {
					sc.mu.Lock()
					cl := sc.client
					sc.mu.Unlock()
					if cl != nil {
						_ = cl.Close()
					}
				}
			}
			cfg.BeforeRecoveryDefer = func(_, _ string) {
				recOnce.Do(func() { close(recoveredCh) })
			}
		})

		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)

		// Install a newer dist with an invalid/empty binary map so StageAndInstall fails cleanly.
		v033Mf := proto.DefaultManifest()
		v033Hash, _ := proto.ManifestSHA256(v033Mf)
		h.mgr.SetDist(&Dist{
			Version:      "0.3.3",
			Release:      3000,
			Manifest:     v033Mf,
			ManifestHash: v033Hash,
			Binaries:     map[string]*ArchBinary{"amd64": {Arch: "amd64", Path: "/nonexistent/corrald-bin", SHA256: "0000"}},
		})
		if _, err := h.mgr.StartUpdate(ctx, h.userA, h.hostA, "acct-u1", v033Hash, false); err != nil {
			t.Fatalf("StartUpdate: %v", err)
		}
		if err := h.mgr.WaitOpsIdle(ctx); err != nil {
			t.Fatalf("WaitOpsIdle: %v", err)
		}
		waitChan(t, recoveredCh, "recovery after failed update with dead client")

		st, err := h.mgr.Status(ctx, h.userA, h.hostA)
		if err != nil || st.State != StateRunning || st.Running == nil {
			t.Fatalf("expected recovered running connection after failed update, got st=%+v err=%v", st, err)
		}
	})

	t.Run("update_cancelled_with_dead_client", func(t *testing.T) {
		recoveredCh := make(chan struct{})
		var recOnce sync.Once
		var h *connLaneHarness

		h = newConnLaneHarness(t, "a2-updcancel", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
			cfg.BeforeUpdateStage = func(hostID int64, _ string) {
				if sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser); sc != nil {
					sc.mu.Lock()
					cl := sc.client
					sc.mu.Unlock()
					if cl != nil {
						_ = cl.Close()
					}
				}
				// Cancel the running update op directly (simulating cancel while client is dead).
				h.mgr.mu.Lock()
				if rop := h.mgr.opsByHost[hostID]; rop != nil {
					rop.cancelled = true
					if rop.cancel != nil {
						rop.cancel()
					}
				}
				h.mgr.mu.Unlock()
			}
			cfg.BeforeRecoveryDefer = func(_, _ string) {
				recOnce.Do(func() { close(recoveredCh) })
			}
		})

		ctx := context.Background()
		h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)

		v033Mf := proto.DefaultManifest()
		v033Hash, _ := proto.ManifestSHA256(v033Mf)
		h.mgr.SetDist(&Dist{
			Version:      "0.3.3",
			Release:      3000,
			Manifest:     v033Mf,
			ManifestHash: v033Hash,
			Binaries:     map[string]*ArchBinary{"amd64": {Arch: "amd64", Path: "/nonexistent/corrald-bin", SHA256: "0000"}},
		})
		if _, err := h.mgr.StartUpdate(ctx, h.userA, h.hostA, "acct-u1", v033Hash, false); err != nil {
			t.Fatalf("StartUpdate: %v", err)
		}
		if err := h.mgr.WaitOpsIdle(ctx); err != nil {
			t.Fatalf("WaitOpsIdle: %v", err)
		}
		waitChan(t, recoveredCh, "recovery after cancelled update with dead client")

		st, err := h.mgr.Status(ctx, h.userA, h.hostA)
		if err != nil || st.State != StateRunning || st.Running == nil {
			t.Fatalf("expected recovered running connection after cancelled update, got st=%+v err=%v", st, err)
		}
	})
}

// Amendment 3: Rollback cancelled between stop and serve by Pause leaves a clean
// non-running state from which Resume starts the component again.
func TestConnLane_Amend3_RollbackCancelledBetweenStopAndServeThenResume(t *testing.T) {
	stopGate := newTestGate()
	var stoppedMu sync.Mutex
	daemonStopped := false

	h := newConnLaneHarness(t, "a3-stop-pause", false, "0.3.2", 2000, proto.DefaultManifest(), nil)
	t.Cleanup(stopGate.Release)

	h.mu.Lock()
	h.onStop = func(_ string) {
		stoppedMu.Lock()
		daemonStopped = true
		stoppedMu.Unlock()
		stopGate.EnterOnceAndWait()
	}
	h.onServe = func(_ string) {
		stoppedMu.Lock()
		daemonStopped = false
		stoppedMu.Unlock()
	}
	h.mu.Unlock()

	h.daemon.mu.Lock()
	h.daemon.onHello = func(_ string, _ int64, _ int) error {
		stoppedMu.Lock()
		s := daemonStopped
		stoppedMu.Unlock()
		if s {
			return errors.New("daemon stopped")
		}
		return nil
	}
	h.daemon.mu.Unlock()

	ctx := context.Background()
	h.mgr.OnHostConnected(ctx, h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	sc := h.mgr.sharedConnForHost(h.hostA, h.fp, h.sshUser)
	h.armCrashWindow(sc, 1)
	sc.mu.Lock()
	c1 := sc.client
	sc.mu.Unlock()

	// Trigger rollback; pause right after stop ran and before serve runs.
	_ = c1.Close()
	stopGate.WaitEntered(t, "rollback stop")

	pauseDone := make(chan error, 1)
	go func() {
		pauseDone <- h.mgr.Pause(ctx, h.userA, h.hostA, "acct-u1")
	}()
	var pauseErr error
	var gotPause bool
	select {
	case <-h.laneWaitCh:
	case pauseErr = <-pauseDone:
		gotPause = true
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Pause waiting on rollback lane")
	}
	stopGate.Release()

	if !gotPause {
		select {
		case pauseErr = <-pauseDone:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for Pause")
		}
	}
	if pauseErr != nil {
		t.Fatalf("Pause during rollback: %v", pauseErr)
	}
	h.waitDisconnectReturn(t, c1, "cancelled rollback")

	stops, serves := h.counts()
	if stops != 1 || serves != 0 {
		t.Fatalf("expected stop=1 serve=0 after pause between stop and serve, got stop=%d serve=%d", stops, serves)
	}
	ch, err := h.store.CorraldHostByID(ctx, h.hostA)
	if err != nil {
		t.Fatalf("CorraldHostByID: %v", err)
	}
	if ch.State == StateRunning {
		t.Fatalf("cancelled rollback must not record StateRunning, got %+v", ch)
	}
	if notices, _ := h.store.ListUnseenCorraldUpdateNotices(ctx, h.userA); len(notices) != 0 {
		t.Fatalf("cancelled rollback must not record update notices, got %+v", notices)
	}

	// Resume must start the non-blacklisted old version (0.3.1) and reach running.
	if err := h.mgr.Resume(ctx, h.userA, h.hostA, "acct-u1"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	st, err := h.mgr.Status(ctx, h.userA, h.hostA)
	if err != nil || st.State != StateRunning || st.Version != "0.3.1" || st.Running == nil {
		t.Fatalf("expected running 0.3.1 after Resume, got st=%+v err=%v", st, err)
	}
}

// Amendment 5: Attach checks hasRunningOp before queueing for the lane and does
// not wait behind an active install/update.
func TestConnLane_Amend5_AttachDoesNotWaitBehindRunningOp(t *testing.T) {
	laneGate := newTestGate()
	h := newConnLaneHarness(t, "a5-noopwait", false, "0.3.2", 2000, proto.DefaultManifest(), nil)
	t.Cleanup(laneGate.Release)

	acct := accountKey{Fingerprint: h.fp, Username: h.sshUser}
	rop := &runningOp{opID: "op-busy", hostID: h.hostA, acct: acct, kind: OpUpdate, step: "handoff", done: make(chan struct{})}
	if err := h.mgr.registerRunningOp(rop); err != nil {
		t.Fatalf("registerRunningOp: %v", err)
	}
	t.Cleanup(func() {
		h.mgr.clearRunningOp(rop)
		close(rop.done)
	})

	holderDone := make(chan struct{})
	go func() {
		defer close(holderDone)
		_ = h.mgr.withLane(context.Background(), acct, laneJobOp, func(context.Context, *laneEffects) error {
			laneGate.EnterAndWait()
			return nil
		})
	}()
	laneGate.WaitEntered(t, "op holding lane")

	// OnHostConnected must return immediately without waiting on the lane.
	attachDone := make(chan struct{})
	go func() {
		defer close(attachDone)
		h.mgr.OnHostConnected(context.Background(), h.userA, h.hostA, "acct-u1", h.fp, h.sshUser, h.sshA)
	}()
	waitChan(t, attachDone, "OnHostConnected skipped while op running")

	select {
	case <-h.laneWaitCh:
		t.Fatal("OnHostConnected queued on the lane while a running op owned the account")
	default:
	}

	laneGate.Release()
	waitChan(t, holderDone, "op lane holder")
}

// Amendment 6: Manager.Close returns within CloseTimeout even if a lane job
// ignores its context cancellation.
func TestConnLane_Amend6_CloseReturnsWithinBoundOnStuckLaneJob(t *testing.T) {
	const closeBound = 80 * time.Millisecond
	stuckGate := newTestGate()

	h := newConnLaneHarness(t, "a6-stuck", false, "0.3.2", 2000, proto.DefaultManifest(), func(cfg *ManagerConfig, _ *connLaneHarness) {
		cfg.CloseTimeout = closeBound
	})
	t.Cleanup(stuckGate.Release)

	acct := accountKey{Fingerprint: h.fp, Username: h.sshUser}
	stuckDone := make(chan struct{})
	go func() {
		defer close(stuckDone)
		_ = h.mgr.withLane(context.Background(), acct, laneJobAttach, func(context.Context, *laneEffects) error {
			// Deliberately ignore jobCtx.Done() to simulate a wedged remote call.
			stuckGate.EnterAndWait()
			return nil
		})
	}()
	stuckGate.WaitEntered(t, "stuck lane job")

	start := time.Now()
	h.mgr.Close()
	elapsed := time.Since(start)

	if elapsed > 2*time.Second {
		t.Fatalf("Manager.Close took %v, expected bounded return near %v", elapsed, closeBound)
	}
	stuckGate.Release()
	waitChan(t, stuckDone, "stuck lane job released")
}
