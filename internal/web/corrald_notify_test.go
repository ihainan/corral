//go:build linux

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

type fakeNotifyCorrald struct {
	sockPath string
	ln       net.Listener

	mu           sync.Mutex
	conns        map[net.Conn]*sync.Mutex
	seq          atomic.Uint64
	watchCalls   atomic.Int32
	unwatchCalls atomic.Int32
	tailsCalls   atomic.Int32
	watchCh      chan struct{}
	unwatchCh    chan struct{}
}

func startFakeNotifyCorrald(t *testing.T) *fakeNotifyCorrald {
	t.Helper()
	dir, err := os.MkdirTemp("", "corral-wn-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "corrald.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen %s: %v", sock, err)
	}
	d := &fakeNotifyCorrald{
		sockPath:  sock,
		ln:        ln,
		conns:     make(map[net.Conn]*sync.Mutex),
		watchCh:   make(chan struct{}, 16),
		unwatchCh: make(chan struct{}, 16),
	}
	t.Cleanup(func() {
		_ = ln.Close()
		d.mu.Lock()
		for c := range d.conns {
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
			go d.serve(c)
		}
	}()
	return d
}

func (d *fakeNotifyCorrald) serve(c net.Conn) {
	wmu := &sync.Mutex{}
	d.mu.Lock()
	d.conns[c] = wmu
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.conns, c)
		d.mu.Unlock()
		_ = c.Close()
	}()

	writeResp := func(id uint64, res any) {
		raw, _ := json.Marshal(res)
		wmu.Lock()
		_ = proto.WriteJSON(c, proto.Response{ID: id, Result: raw})
		wmu.Unlock()
	}

	for {
		var req proto.Request
		if err := proto.ReadJSON(c, &req); err != nil {
			return
		}
		switch req.Method {
		case proto.MethodDaemonHello:
			writeResp(req.ID, proto.HelloResult{
				Version:   "0.3.1",
				Release:   1000,
				Protocol:  proto.Protocol,
				Epoch:     "ep-notify",
				Seq:       d.seq.Load(),
				PID:       os.Getpid(),
				StartTime: "1",
				Manifest:  proto.DefaultManifest(),
				State:     proto.StateRunning,
			})
		case proto.MethodDaemonHealth:
			writeResp(req.ID, proto.HealthResult{
				Caps:              map[string]string{"locate": "ok", "tails": "ok", "watch": "ok"},
				State:             proto.StateRunning,
				ConnectedGateways: 1,
			})
		case proto.MethodDaemonResume:
			writeResp(req.ID, proto.ResumeResult{Epoch: "ep-notify", CurrentSeq: d.seq.Load()})
		case proto.MethodDaemonForget:
			writeResp(req.ID, proto.ForgetResult{RemainingClients: 1})
		case proto.MethodAgentWatch:
			d.watchCalls.Add(1)
			select {
			case d.watchCh <- struct{}{}:
			default:
			}
			writeResp(req.ID, proto.AgentWatchResult{
				Watching: true,
				Mode:     "inotify",
				Epoch:    "ep-notify",
				Seq:      d.seq.Load(),
			})
		case proto.MethodAgentUnwatch:
			d.unwatchCalls.Add(1)
			select {
			case d.unwatchCh <- struct{}{}:
			default:
			}
			writeResp(req.ID, proto.AgentWatchResult{
				Watching: false,
				Mode:     "idle",
				Epoch:    "ep-notify",
				Seq:      d.seq.Load(),
			})
		case proto.MethodConvoTails:
			d.tailsCalls.Add(1)
			writeResp(req.ID, proto.ConvoTailsResult{})
		default:
			writeResp(req.ID, map[string]any{"ok": true})
		}
	}
}

func (d *fakeNotifyCorrald) closeConns() {
	d.mu.Lock()
	conns := make([]net.Conn, 0, len(d.conns))
	for c := range d.conns {
		conns = append(conns, c)
	}
	d.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (d *fakeNotifyCorrald) emitReconnect() {
	raw, _ := json.Marshal(proto.ReconnectEventData{Reason: "handoff", NewRelease: 2000})
	frame := proto.Event{
		Event: proto.EventDaemonReconnect,
		Epoch: "ep-notify",
		Seq:   d.seq.Add(1),
		Data:  raw,
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for c, wmu := range d.conns {
		wmu.Lock()
		_ = proto.WriteJSON(c, frame)
		wmu.Unlock()
	}
}

func (d *fakeNotifyCorrald) emitStatus(ev proto.AgentStatusEventData) {
	raw, _ := json.Marshal(ev)
	frame := proto.Event{
		Event: proto.EventAgentStatus,
		Epoch: "ep-notify",
		Seq:   d.seq.Add(1),
		Data:  raw,
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for c, wmu := range d.conns {
		wmu.Lock()
		_ = proto.WriteJSON(c, frame)
		wmu.Unlock()
	}
}

type notifyTestSSHProvider struct {
	client *ssh.Client
	fp     string
	user   string
}

func (p *notifyTestSSHProvider) AcquireSSH(context.Context, int64, int64) (*ssh.Client, func(), string, string, error) {
	return p.client, func() {}, p.fp, p.user, nil
}

func (p *notifyTestSSHProvider) HostBinding(context.Context, int64, int64) (string, string, error) {
	return p.user, p.fp, nil
}

func (p *notifyTestSSHProvider) UserLabel(context.Context, int64) string { return "admin" }

type capturedWebhook struct {
	Path  string
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
}

type capturedNote struct {
	UserID int64
	Note   notify.Note
}

type corraldNotifyEnv struct {
	h        *harness
	admin    *client
	uid      int64
	hostID   int64
	hostName string
	fp       string
	sshSrv   *testutil.SSHServer
	sshCl    *ssh.Client
	daemon   *fakeNotifyCorrald
	hookBase string
	hookURL  string
	notes    chan capturedNote
	webhooks chan capturedWebhook
}

func setupCorraldNotifyEnv(t *testing.T, enableCorrald bool) *corraldNotifyEnv {
	t.Helper()
	h := newHarness(t)
	admin := h.admin()
	uid := h.userID(admin)

	webhooks := make(chan capturedWebhook, 32)
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body capturedWebhook
		if json.NewDecoder(r.Body).Decode(&body) == nil {
			body.Path = r.URL.Path
			webhooks <- body
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(hookSrv.Close)

	n, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		LoginValid:      h.auth.LoginValid,
		WebhookPrefixes: []string{hookSrv.URL + "/"},
	})
	if err != nil {
		t.Fatal(err)
	}
	n.SetBadges(h.srv.agentsWaiting)
	h.srv.notifier = n

	notes := make(chan capturedNote, 32)
	h.srv.onCorraldNotifySend = func(userID int64, note notify.Note) {
		notes <- capturedNote{UserID: userID, Note: note}
	}

	home := t.TempDir()
	sshSrv := testutil.StartSSHServer(t, "testuser", "testpass", home)
	sshCl, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "testuser",
		Auth:            []ssh.AuthMethod{ssh.Password("testpass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatalf("ssh dial: %v", err)
	}
	t.Cleanup(func() { _ = sshCl.Close() })

	fp := ssh.FingerprintSHA256(sshSrv.HostKey)
	hostRec, err := h.store.CreateHost(context.Background(), &store.Host{
		OwnerID:  uid,
		Name:     "devbox",
		Address:  "127.0.0.1",
		Port:     22,
		Username: "testuser",
		Auth:     store.AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.PinHostKey(context.Background(), uid, hostRec.ID, &store.HostKey{
		Fingerprint: fp,
		KeyType:     sshSrv.HostKey.Type(),
		KeyData:     sshSrv.HostKey.Marshal(),
	}); err != nil {
		t.Fatal(err)
	}
	_ = h.store.RecordSSHVerified(context.Background(), hostRec.ID, fp, "testuser")

	daemon := startFakeNotifyCorrald(t)

	if enableCorrald {
		mb, _ := proto.MarshalManifest(proto.DefaultManifest())
		if err := h.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
			HostID:           hostRec.ID,
			State:            gw.StateRunning,
			BoundFingerprint: fp,
			BoundUsername:    "testuser",
			BoundGateway:     "gw-notify.test",
			ManifestJSON:     string(mb),
			Version:          "0.3.1",
			Release:          1000,
			MachineID:        "0123456789ab",
			SocketPath:       daemon.sockPath,
		}); err != nil {
			t.Fatal(err)
		}
	}

	mgr := gw.NewManager(gw.ManagerConfig{
		Store:                 h.store,
		Dist:                  &gw.Dist{Version: "0.3.1", Release: 1000, Manifest: proto.DefaultManifest(), ManifestHash: "mh"},
		GatewayID:             "gw-notify.test",
		SSH:                   &notifyTestSSHProvider{client: sshCl, fp: fp, user: "testuser"},
		WatchUnsubscribeDelay: 80 * time.Millisecond,
		HealthInterval:        time.Hour,
		RestartBackoffs:       []time.Duration{20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond},
		ProbeOverride: func(context.Context, *ssh.Client) (*gw.HostProbe, error) {
			return &gw.HostProbe{
				OS:           "Linux",
				Machine:      "x86_64",
				Arch:         "amd64",
				Home:         home,
				HomeWritable: true,
				HasSymlink:   true,
				MachineID:    "0123456789ab",
				SocketPath:   daemon.sockPath,
				StateDir:     filepath.Join(home, ".local", "state", "corral", "corrald", "0123456789ab"),
			}, nil
		},
	})
	t.Cleanup(func() { mgr.Close() })
	h.srv.corrald = mgr
	h.srv.wireCorraldEvents()

	hookURL := hookSrv.URL + "/alice"
	if err := h.store.SaveUserSettings(context.Background(), uid, `{"webhook":"`+hookURL+`"}`); err != nil {
		t.Fatal(err)
	}

	if enableCorrald {
		mgr.OnHostConnected(context.Background(), uid, hostRec.ID, "admin", fp, "testuser", sshCl)
		select {
		case <-daemon.watchCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for background agent.watch subscription")
		}
	}

	return &corraldNotifyEnv{
		h:        h,
		admin:    admin,
		uid:      uid,
		hostID:   hostRec.ID,
		hostName: hostRec.Name,
		fp:       fp,
		sshSrv:   sshSrv,
		sshCl:    sshCl,
		daemon:   daemon,
		hookBase: hookSrv.URL,
		hookURL:  hookURL,
		notes:    notes,
		webhooks: webhooks,
	}
}

func waitNote(t *testing.T, ch <-chan capturedNote, timeout time.Duration) capturedNote {
	t.Helper()
	select {
	case n := <-ch:
		return n
	case <-time.After(timeout):
		t.Fatal("timed out waiting for corrald notification")
		return capturedNote{}
	}
}

func assertNoNote(t *testing.T, ch <-chan capturedNote, wait time.Duration) {
	t.Helper()
	select {
	case n := <-ch:
		t.Fatalf("unexpected corrald notification sent: %+v", n)
	case <-time.After(wait):
	}
}

func waitWebhook(t *testing.T, ch <-chan capturedWebhook, timeout time.Duration) capturedWebhook {
	t.Helper()
	select {
	case wh := <-ch:
		return wh
	case <-time.After(timeout):
		t.Fatal("timed out waiting for webhook delivery")
		return capturedWebhook{}
	}
}

func assertNoWebhook(t *testing.T, ch <-chan capturedWebhook, wait time.Duration) {
	t.Helper()
	select {
	case wh := <-ch:
		t.Fatalf("unexpected webhook sent: %+v", wh)
	case <-time.After(wait):
	}
}

func startNotifySession(t *testing.T, env *corraldNotifyEnv, ownerID, hostID int64, hostName, persistence, socket string) *term.Session {
	t.Helper()
	res, err := env.h.srv.terms.Reserve(ownerID)
	if err != nil {
		t.Fatal(err)
	}
	sessCl, err := ssh.Dial("tcp", env.sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "testuser",
		Auth:            []ssh.AuthMethod{ssh.Password("testpass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := env.h.srv.terms.Start(context.Background(), res, ownerID, hostID, hostName, sessCl, term.StartOptions{
		Persistence: persistence,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close("test done") })
	if socket != "" {
		env.h.srv.herdrSocks.set(sess.ID, socket)
	}
	return sess
}

func attachSecondUserOnSameAccount(t *testing.T, env *corraldNotifyEnv, name string) (int64, int64) {
	t.Helper()
	u := env.h.member(env.admin, name)
	uid := env.h.userID(u)
	if err := env.h.store.SaveUserSettings(context.Background(), uid, `{"webhook":"`+env.hookBase+`/`+name+`"}`); err != nil {
		t.Fatal(err)
	}
	hRec, err := env.h.store.CreateHost(context.Background(), &store.Host{
		OwnerID:  uid,
		Name:     name + "-devbox",
		Address:  "127.0.0.1",
		Port:     22,
		Username: "testuser",
		Auth:     store.AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.h.store.PinHostKey(context.Background(), uid, hRec.ID, &store.HostKey{
		Fingerprint: env.fp,
		KeyType:     env.sshSrv.HostKey.Type(),
		KeyData:     env.sshSrv.HostKey.Marshal(),
	}); err != nil {
		t.Fatal(err)
	}
	mb, _ := proto.MarshalManifest(proto.DefaultManifest())
	if err := env.h.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
		HostID:           hRec.ID,
		State:            gw.StateRunning,
		BoundFingerprint: env.fp,
		BoundUsername:    "testuser",
		BoundGateway:     "gw-notify.test",
		ManifestJSON:     string(mb),
		Version:          "0.3.1",
		Release:          1000,
		MachineID:        "0123456789ab",
		SocketPath:       env.daemon.sockPath,
	}); err != nil {
		t.Fatal(err)
	}
	env.h.srv.corrald.OnHostConnected(context.Background(), uid, hRec.ID, name, env.fp, "testuser", env.sshCl)
	return uid, hRec.ID
}

// 1. Scope (Part A): corrald sends ONLY "needs you" (blocked) and its silent
// replacement ("no longer waits for you") when leaving blocked or going away;
// NO "finished"/done alerts and NO convo.tails RPCs.
func TestCorraldNotify_BlockedAndReplacementOnlyNoDoneAlerts(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/default.sock"

	// (a) working -> done sends NO alert and makes NO convo.tails RPC.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "phase2c",
		TerminalID: "term-1",
		StateSeq:   10,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
		LogPath:    "/tmp/fake-claude.jsonl",
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
	if got := env.daemon.tailsCalls.Load(); got != 0 {
		t.Fatalf("expected 0 convo.tails RPCs in blocked-only scope, got %d", got)
	}

	// (b) working -> blocked sends "needs you" (no quick-answer buttons) and sets badge=1.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "phase2c",
		TerminalID: "term-1",
		StateSeq:   11,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
		ScreenText: "──────────\n Run go test?\n ❯ 1. Yes\n   2. No",
	})
	n1 := waitNote(t, env.notes, 3*time.Second)
	if n1.UserID != env.uid || n1.Note.Title != "phase2c needs you" || n1.Note.TitleZh != "phase2c 在等你处理" {
		t.Fatalf("unexpected blocked note: %+v", n1)
	}
	if !strings.Contains(n1.Note.Body, "devbox · corral · Claude Code") || !strings.Contains(n1.Note.Body, "Run go test?") {
		t.Fatalf("unexpected blocked body: %q", n1.Note.Body)
	}
	if len(n1.Note.Actions) != 0 || n1.Note.Answer != "" {
		t.Fatalf("corrald path must not offer quick-answer buttons: %+v", n1.Note)
	}
	if n1.Note.URL != "/agents" || n1.Note.Quiet || !n1.Note.Distinct {
		t.Fatalf("unexpected blocked note fields: %+v", n1.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1, got %d", env.h.srv.agentsWaiting(env.uid))
	}
	wh := waitWebhook(t, env.webhooks, 3*time.Second)
	if wh.Title != "phase2c needs you" || wh.URL != "/agents" {
		t.Fatalf("unexpected webhook payload: %+v", wh)
	}

	// (c) blocked -> done is treated ONLY as "left blocked" (silent replacement,
	// NOT "finished", and zero convo.tails RPCs).
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "phase2c",
		TerminalID: "term-1",
		StateSeq:   12,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusDone,
		LogPath:    "/tmp/fake-claude.jsonl",
	})
	n2 := waitNote(t, env.notes, 3*time.Second)
	if !n2.Note.Replace || !n2.Note.Quiet || n2.Note.Tag != n1.Note.Tag {
		t.Fatalf("expected silent replacement on same tag %q, got %+v", n1.Note.Tag, n2.Note)
	}
	if n2.Note.Title != "phase2c no longer waits for you" || n2.Note.TitleZh != "phase2c 不再等你了" {
		t.Fatalf("blocked->done must send no-longer-waits replacement (not finished): %+v", n2.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after leaving blocked, got %d", env.h.srv.agentsWaiting(env.uid))
	}
	if got := env.daemon.tailsCalls.Load(); got != 0 {
		t.Fatalf("expected 0 convo.tails RPCs on blocked->done, got %d", got)
	}
}

// 2. Partition by socket, NOT account (Part B / fails on c5aa30e item #2):
//   - Plain SSH/tmux session on the same host account does NOT block corrald.
//   - Active herdr watcher on socket A suppresses corrald ONLY on socket A;
//     socket B on the same host account STILL notifies via corrald.
func TestCorraldFix3_PartitionBySocketNotAccount(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sockA = "/tmp/herdr-test/sock-a.sock"
	const sockB = "/tmp/herdr-test/sock-b.sock"

	// Plain SSH/tmux session without a herdr watcher on any socket.
	plainSess := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "tmux", "")
	defer plainSess.Close("done")

	// Corrald MUST still notify on sockA despite the open tmux session!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p1",
		Workspace:  "ws-a",
		Agent:      "claude",
		Label:      "alpha",
		TerminalID: "t-a",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	nPlain := waitNote(t, env.notes, 3*time.Second)
	if nPlain.Note.Title != "alpha needs you" {
		t.Fatalf("plain tmux session must not block corrald notifications, got %+v", nPlain.Note)
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p1",
		Workspace:  "ws-a",
		Agent:      "claude",
		Label:      "alpha",
		TerminalID: "t-a",
		StateSeq:   2,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusWorking,
	})
	_ = waitNote(t, env.notes, 3*time.Second)

	// Now open a terminal session actively watching sockA (herdrSocks set to sockA).
	herdrSessA := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "herdr", sockA)
	defer herdrSessA.Close("done")

	// Events on sockA are ignored while herdrSessA covers sockA.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p2",
		Workspace:  "ws-a",
		Agent:      "claude",
		Label:      "alpha-2",
		TerminalID: "t-a2",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)

	// Events on sockB (DIFFERENT socket, SAME host account!) MUST still notify!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockB,
		PaneID:     "w1:p1",
		Workspace:  "ws-b",
		Agent:      "claude",
		Label:      "beta",
		TerminalID: "t-b",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	nB := waitNote(t, env.notes, 3*time.Second)
	if nB.Note.Title != "beta needs you" {
		t.Fatalf("watching sockA must not block sockB on the same account, got %+v", nB.Note)
	}
}

// 3. Item C.1 (fails on c5aa30e item #1): late duplicate after a terminal herdr
// watcher stops.
//   - With TerminalID/StateSeq: corrald ignores blocked events at or below the
//     watcher's last seen seq, and delivers strictly newer seqs.
//   - Without TerminalID/StateSeq (old herdr): corrald ignores blocked events
//     for that pane for corraldOldHerdrStopGrace (5 s in production) after the
//     watcher stopped, then delivers afterward.
func TestCorraldFix3_Item1_LateDuplicateAfterWatcherStops(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	origGrace := corraldOldHerdrStopGrace
	corraldOldHerdrStopGrace = 120 * time.Millisecond
	t.Cleanup(func() { corraldOldHerdrStopGrace = origGrace })

	const sock = "/tmp/herdr-test/late-dup.sock"
	acct := hostAccountID{fingerprint: env.fp, username: "testuser"}

	// (a) With TerminalID/StateSeq: terminal watcher saw p1 at (tid-1, seq=5).
	sess := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "herdr", sock)
	snap := &herdr.Snapshot{
		Panes: []herdr.Pane{
			{ID: "w1:p1", AgentStatus: herdr.StatusBlocked, TerminalID: "tid-1", StateSeq: 5},
			{ID: "w1:p2", AgentStatus: herdr.StatusBlocked}, // old herdr: no TerminalID/StateSeq
		},
	}
	env.h.srv.herdrSocks.setServer(sess.ID, "srv-late", env.uid, func() (*herdr.Snapshot, time.Time) {
		return snap, time.Now()
	}, nil)
	env.h.srv.herdrSocks.setServerAccount(sess.ID, acct)

	// Session stops -> OnEnd records watermarks and clears herdrSocks.
	sess.Close("user closed")
	env.h.srv.herdrSocks.set(sess.ID, "")

	// Delayed corrald blocked event for (tid-1, seq=5) -> IGNORED!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "p1",
		TerminalID: "tid-1",
		StateSeq:   5,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)

	// Strictly newer transition (tid-1, seq=6) -> DELIVERED!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "p1",
		TerminalID: "tid-1",
		StateSeq:   6,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	gotNew := waitNote(t, env.notes, 3*time.Second)
	if gotNew.Note.Title != "p1 needs you" {
		t.Fatalf("expected newer seq=6 to deliver, got %+v", gotNew.Note)
	}

	// (b) Old herdr (no TerminalID/StateSeq): re-run watcher stop on p2 and
	// confirm blocked within grace window is ignored, and after grace window delivers.
	sess2 := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "herdr", sock)
	env.h.srv.herdrSocks.setServer(sess2.ID, "srv-late2", env.uid, func() (*herdr.Snapshot, time.Time) {
		return snap, time.Now()
	}, nil)
	env.h.srv.herdrSocks.setServerAccount(sess2.ID, acct)
	sess2.Close("user closed old herdr")
	env.h.srv.herdrSocks.set(sess2.ID, "")

	// Immediately (< 120ms grace): IGNORED!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:    sock,
		PaneID:    "w1:p2",
		Workspace: "corral",
		Agent:     "claude",
		Label:     "p2-old",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 60*time.Millisecond)

	// After grace window expires -> DELIVERED!
	time.Sleep(100 * time.Millisecond)
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:    sock,
		PaneID:    "w1:p2",
		Workspace: "corral",
		Agent:     "claude",
		Label:     "p2-old",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	gotOld := waitNote(t, env.notes, 3*time.Second)
	if gotOld.Note.Title != "p2-old needs you" {
		t.Fatalf("expected old-herdr blocked after stop grace to deliver, got %+v", gotOld.Note)
	}
}

// 4. Item C.3 (fails on c5aa30e item #3): opening a terminal session after
// corrald already sent "needs you" does NOT drop corrald's wait record; while
// the socket is covered, corrald ignores NEW blocked alerts but STILL replaces
// its earlier "needs you" when that pane leaves blocked or goes away.
func TestCorraldFix3_Item3_TerminalOpenAfterCorraldAlertStillReplaces(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sock = "/tmp/herdr-test/term-after-alert.sock"
	acct := hostAccountID{fingerprint: env.fp, username: "testuser"}

	// Corrald alerts on w1:p1 while no terminal session exists.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "waiter",
		TerminalID: "t-3",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	n1 := waitNote(t, env.notes, 3*time.Second)

	// User now opens a terminal session with a herdr watcher on sock (baseline
	// snapshot already has w1:p1 blocked, so terminal watcher will not replace
	// corrald's alert).
	sess := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "herdr", sock)
	defer sess.Close("done")
	snap := &herdr.Snapshot{Panes: []herdr.Pane{{ID: "w1:p1", AgentStatus: herdr.StatusBlocked}}}
	env.h.srv.herdrSocks.setServer(sess.ID, "srv-3", env.uid, func() (*herdr.Snapshot, time.Time) {
		return snap, time.Now()
	}, nil)
	env.h.srv.herdrSocks.setServerAccount(sess.ID, acct)
	// Badge must still be 1 (not double-counted as 2).
	if got := env.h.srv.agentsWaiting(env.uid); got != 1 {
		t.Fatalf("expected agentsWaiting=1 (deduplicated with herdr snapshot), got %d", got)
	}

	// While socket is covered, a NEW blocked event on w1:p2 is ignored by corrald.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p2",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "other",
		TerminalID: "t-3b",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)

	// When w1:p1 leaves blocked while the terminal session is STILL open,
	// corrald MUST still send the silent replacement on n1.Note.Tag!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "waiter",
		TerminalID: "t-3",
		StateSeq:   2,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusWorking,
	})
	rep := waitNote(t, env.notes, 3*time.Second)
	if !rep.Note.Replace || !rep.Note.Quiet || rep.Note.Tag != n1.Note.Tag {
		t.Fatalf("expected silent replacement on corrald tag %q while terminal open, got %+v", n1.Note.Tag, rep.Note)
	}
}

// 5. Item C.4 (fails on c5aa30e item #4): "gone" events carry the pane's last
// (TerminalID, StateSeq) and must NEVER be dropped by seq dedup; gone always
// replaces any corrald alert and clears that pane's record and badge count.
func TestCorraldFix3_Item4_GoneNeverDroppedBySeqDedup(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sock = "/tmp/herdr-test/gone-seq.sock"

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "doomed",
		TerminalID: "tid-gone",
		StateSeq:   7,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	n1 := waitNote(t, env.notes, 3*time.Second)
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Daemon emits "gone" with the EXACT SAME TerminalID and StateSeq (7)!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "doomed",
		TerminalID: "tid-gone",
		StateSeq:   7,
		From:       herdr.StatusBlocked,
		To:         "gone",
	})
	rep := waitNote(t, env.notes, 3*time.Second)
	if !rep.Note.Replace || !rep.Note.Quiet || rep.Note.Tag != n1.Note.Tag {
		t.Fatalf("expected gone replacement on %q, got %+v", n1.Note.Tag, rep.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after pane gone, got %d", env.h.srv.agentsWaiting(env.uid))
	}
}

// 6. Item C.9 (fails on c5aa30e item #9): live blocked records are NEVER
// evicted by TTL or capacity; a per-user cap refuses NEW records (logging once)
// while keeping all live records intact and completely isolated per user.
func TestCorraldFix3_Item9_LiveRecordsNeverEvictedPerUserCapRefusesNew(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	origCap := corraldMaxBlockedPerUser
	corraldMaxBlockedPerUser = 3
	t.Cleanup(func() { corraldMaxBlockedPerUser = origCap })

	bobUID, _ := attachSecondUserOnSameAccount(t, env, "bob")
	const sock = "/tmp/herdr-test/cap.sock"

	// Fill admin's 3 live blocked slots (p1, p2, p3); bob also receives all 3.
	var adminTagP1 string
	for i := 1; i <= 3; i++ {
		pid := "w1:p" + string(rune('0'+i))
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     sock,
			PaneID:     pid,
			Workspace:  "corral",
			Agent:      "claude",
			Label:      "a-" + pid,
			TerminalID: "t-" + pid,
			StateSeq:   1,
			From:       herdr.StatusWorking,
			To:         herdr.StatusBlocked,
		})
		nA := waitNote(t, env.notes, 3*time.Second)
		nB := waitNote(t, env.notes, 3*time.Second)
		if i == 1 {
			if nA.UserID == env.uid {
				adminTagP1 = nA.Note.Tag
			} else {
				adminTagP1 = nB.Note.Tag
			}
		}
	}
	if env.h.srv.agentsWaiting(env.uid) != 3 || env.h.srv.agentsWaiting(bobUID) != 3 {
		t.Fatalf("expected 3 waiting for both users, got admin=%d bob=%d",
			env.h.srv.agentsWaiting(env.uid), env.h.srv.agentsWaiting(bobUID))
	}

	// Bob drops one pane so bob has 2/3 while admin is still at cap 3/3.
	env.h.srv.corraldNotify.clearBlocked(corraldAgentKey{
		userID: bobUID,
		acct:   hostAccountID{fingerprint: env.fp, username: "testuser"},
		socket: sock,
		paneID: "w1:p3",
	})

	// 4th pane (p4) enters blocked: REFUSED for admin (at cap 3/3), ACCEPTED for bob (2/3)!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p4",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "a-p4",
		TerminalID: "t-p4",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	got4 := waitNote(t, env.notes, 3*time.Second)
	if got4.UserID != bobUID {
		t.Fatalf("expected p4 accepted only for bob (admin at cap), got user=%d note=%+v", got4.UserID, got4.Note)
	}
	assertNoNote(t, env.notes, 200*time.Millisecond)
	if env.h.srv.agentsWaiting(env.uid) != 3 {
		t.Fatalf("admin cap refusal must preserve 3 live records, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Admin's oldest live record (p1) was NOT evicted: leaving blocked still sends its replacement!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "a-w1:p1",
		TerminalID: "t-w1:p1",
		StateSeq:   2,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusWorking,
	})
	rA := waitNote(t, env.notes, 3*time.Second)
	rB := waitNote(t, env.notes, 3*time.Second)
	foundAdminRep := (rA.UserID == env.uid && rA.Note.Replace && rA.Note.Tag == adminTagP1) ||
		(rB.UserID == env.uid && rB.Note.Replace && rB.Note.Tag == adminTagP1)
	if !foundAdminRep {
		t.Fatalf("expected live record p1 preserved and replaced for admin (tag %q), got %+v and %+v", adminTagP1, rA, rB)
	}
	if env.h.srv.agentsWaiting(env.uid) != 2 {
		t.Fatalf("expected admin waiting=2 after p1 left blocked, got %d", env.h.srv.agentsWaiting(env.uid))
	}
}

// 7. Item C.11 (fails on c5aa30e item #11): BeginShutdown sets a closed flag
// making the corrald path ignore all further events and clear state.
func TestCorraldFix3_Item11_BeginShutdownIgnoresFurtherEvents(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sock = "/tmp/herdr-test/shutdown.sock"

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "pre-stop",
		TerminalID: "t-s1",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	n1 := waitNote(t, env.notes, 3*time.Second)
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1 before shutdown, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	env.h.srv.BeginShutdown(context.Background())
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after BeginShutdown, got %d", env.h.srv.agentsWaiting(env.uid))
	}
	// BeginShutdown must replace the already-sent alert before clearing state.
	rep := waitNote(t, env.notes, 2*time.Second)
	if !rep.Note.Replace || !rep.Note.Quiet || rep.Note.Tag != n1.Note.Tag {
		t.Fatalf("expected silent replacement on BeginShutdown, got %+v", rep.Note)
	}

	// Further corrald events arriving while HTTP drains must be ignored completely.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p2",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "post-stop",
		TerminalID: "t-s2",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after post-shutdown event, got %d", env.h.srv.agentsWaiting(env.uid))
	}
}

// 8. Per-user isolation: two Corral users on the same remote account, socket,
// and pane get distinct tags and isolated wait records; one user's watcher or
// dropUser never affects the other user.
func TestCorraldNotify_TwoUsersSameRemoteAccountIsolated(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/shared-acct.sock"

	bobUID, _ := attachSecondUserOnSameAccount(t, env, "bob")

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "shared-pane",
		TerminalID: "t-iso",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	nA := waitNote(t, env.notes, 3*time.Second)
	nB := waitNote(t, env.notes, 3*time.Second)
	if nA.UserID == nB.UserID {
		t.Fatalf("expected one alert per user, got %+v and %+v", nA, nB)
	}
	if nA.Note.Tag == nB.Note.Tag {
		t.Fatalf("two users on the same account must have distinct tags, both got %q", nA.Note.Tag)
	}
	var bobTag string
	if nA.UserID == bobUID {
		bobTag = nA.Note.Tag
	} else {
		bobTag = nB.Note.Tag
	}

	// Admin revoked (dropUser) -> bob's wait record and badge count remain intact!
	env.h.srv.corraldNotify.dropUser(env.uid)
	if env.h.srv.agentsWaiting(env.uid) != 0 || env.h.srv.agentsWaiting(bobUID) != 1 {
		t.Fatalf("dropUser(admin) must not affect bob: admin=%d bob=%d",
			env.h.srv.agentsWaiting(env.uid), env.h.srv.agentsWaiting(bobUID))
	}

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "shared-pane",
		TerminalID: "t-iso",
		StateSeq:   2,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusWorking,
	})
	rep := waitNote(t, env.notes, 3*time.Second)
	if rep.UserID != bobUID || !rep.Note.Replace || rep.Note.Tag != bobTag {
		t.Fatalf("expected replacement only for bob on %q, got %+v", bobTag, rep)
	}
	assertNoNote(t, env.notes, 200*time.Millisecond)
}

// 9. Socket + pane scoped looking-at-it suppression and badge counts.
func TestCorraldNotify_SocketScopedLookingAtItAndBadgeCount(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sockA = "/tmp/herdr-test/sock-a.sock"
	const sockB = "/tmp/herdr-test/sock-b.sock"

	acct := hostAccountID{fingerprint: env.fp, username: "testuser"}
	env.h.srv.corraldNotify.noteHerdrWatcherStopped("closed-sess-a", env.uid, acct, sockA, nil)
	env.h.srv.looks.note("closed-sess-a", "w1:p1", "look-a")

	// sockA w1:p1 is actively looked at -> suppressed.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p1",
		Workspace:  "ws-a",
		Agent:      "claude",
		Label:      "agent-a",
		TerminalID: "t-a",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)

	// sockB w1:p1 on the SAME host & pane ID is NOT looked at -> MUST alert!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockB,
		PaneID:     "w1:p1",
		Workspace:  "ws-b",
		Agent:      "claude",
		Label:      "agent-b",
		TerminalID: "t-b",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	got := waitNote(t, env.notes, 3*time.Second)
	if got.Note.Title != "agent-b needs you" {
		t.Fatalf("expected alert for socket B agent-b, got %+v", got.Note)
	}

	// Clear sockA w1:p1 so only sockB w1:p1 is blocked.
	env.h.srv.looks.end("closed-sess-a", "w1:p1", "look-a")
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p1",
		Workspace:  "ws-a",
		Agent:      "claude",
		Label:      "agent-a",
		TerminalID: "t-a",
		StateSeq:   2,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusWorking,
	})
	assertNoNote(t, env.notes, 150*time.Millisecond) // never alerted on sockA, so no replacement

	// Watching sockB on a DIFFERENT host (different SSH key) must NOT hide env.hostID's badge.
	hostOther, err := env.h.store.CreateHost(context.Background(), &store.Host{
		OwnerID:  env.uid,
		Name:     "host-other",
		Address:  "10.0.0.2",
		Port:     22,
		Username: "testuser",
		Auth:     store.AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.h.store.PinHostKey(context.Background(), env.uid, hostOther.ID, &store.HostKey{
		Fingerprint: "SHA256:other-host-key",
		KeyType:     "ssh-ed25519",
		KeyData:     []byte("fake-other-key"),
	}); err != nil {
		t.Fatal(err)
	}
	sessOther := startNotifySession(t, env, env.uid, hostOther.ID, hostOther.Name, "herdr", sockB)
	snapOther := &herdr.Snapshot{Panes: []herdr.Pane{{ID: "w1:p1", AgentStatus: herdr.StatusWorking}}}
	env.h.srv.herdrSocks.setServer(sessOther.ID, "srv-other", env.uid, func() (*herdr.Snapshot, time.Time) {
		return snapOther, time.Now()
	}, nil)
	env.h.srv.herdrSocks.setServerAccount(sessOther.ID, hostAccountID{
		fingerprint: "SHA256:other-host-key",
		username:    "testuser",
	})
	if got := env.h.srv.agentsWaiting(env.uid); got != 1 {
		t.Fatalf("expected agentsWaiting=1 (other host's same socket path must not mask env.hostID), got %d", got)
	}
}

// 10. Disconnect, user settings, pause, and independent sockets.
func TestCorraldNotify_DisconnectSettingsAndIndependentSockets(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sockA = "/tmp/herdr-test/ind-a.sock"
	const sockB = "/tmp/herdr-test/ind-b.sock"

	// Two sockets with same pane ID -> independent alerts, distinct tags.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:    sockA,
		PaneID:    "w1:p1",
		Workspace: "proj-a",
		Agent:     "claude",
		Label:     "alpha",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	nA := waitNote(t, env.notes, 3*time.Second)

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:    sockB,
		PaneID:    "w1:p1",
		Workspace: "proj-b",
		Agent:     "claude",
		Label:     "beta",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	nB := waitNote(t, env.notes, 3*time.Second)
	if nA.Note.Tag == nB.Note.Tag {
		t.Fatalf("expected distinct tags for two sockets with same pane id, both got %q", nA.Note.Tag)
	}
	if env.h.srv.agentsWaiting(env.uid) != 2 {
		t.Fatalf("expected agentsWaiting=2, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Clearing webhook unsubscribes agent.watch and suppresses pushes.
	if err := env.h.store.SaveUserSettings(context.Background(), env.uid, `{"webhook":""}`); err != nil {
		t.Fatal(err)
	}
	env.h.srv.reconcileCorraldWatchForUser(env.uid)
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p4",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "disabled",
		TerminalID: "t-d",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
	select {
	case <-env.daemon.unwatchCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected agent.unwatch after user disabled all notifications")
	}

	// Re-enable webhook, then detach host (permanent) -> immediately replaces
	// sent alerts, clears corrald waits & badges, and stops pushes.
	if err := env.h.store.SaveUserSettings(context.Background(), env.uid, `{"webhook":"`+env.hookURL+`"}`); err != nil {
		t.Fatal(err)
	}
	env.h.srv.corrald.DetachHost(env.hostID)
	replacedTags := map[string]bool{}
	for i := 0; i < 2; i++ {
		rep := waitNote(t, env.notes, 3*time.Second)
		if !rep.Note.Replace || !rep.Note.Quiet || !strings.HasSuffix(rep.Note.Title, "no longer waits for you") {
			t.Fatalf("expected immediate silent replacement on permanent host detach, got %+v", rep.Note)
		}
		replacedTags[rep.Note.Tag] = true
	}
	if !replacedTags[nA.Note.Tag] || !replacedTags[nB.Note.Tag] {
		t.Fatalf("expected replacements for tags %q and %q, got %v", nA.Note.Tag, nB.Note.Tag, replacedTags)
	}
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after detach, got %d", env.h.srv.agentsWaiting(env.uid))
	}
	env.h.srv.onCorraldAgentStatus([]gw.HostUserRef{{HostID: env.hostID, UserID: env.uid, Fingerprint: env.fp, SSHUser: "testuser"}}, proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p5",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "after-disc",
		TerminalID: "t-ad",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
}

// 11. Hosts WITHOUT corrald must behave byte-for-byte like main 41d32f4,
// covering every non-corrald regression from review p2c-b (items 2, 3, 4, 6, 7).
func TestNoCorrald_Main41d32f4Parity_P2cbScenarios(t *testing.T) {
	env := setupCorraldNotifyEnv(t, false)
	notifyTimingMu.Lock()
	origDelay := waitScreenDelay
	origConfirm := waitConfirmDelays
	origLineage := lineageConfirmWait
	waitScreenDelay = 80 * time.Millisecond
	waitConfirmDelays = []time.Duration{20 * time.Millisecond, 20 * time.Millisecond}
	lineageConfirmWait = 50 * time.Millisecond
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		waitScreenDelay = origDelay
		waitConfirmDelays = origConfirm
		lineageConfirmWait = origLineage
		notifyTimingMu.Unlock()
	})

	hostRec, err := env.h.store.Host(context.Background(), env.uid, env.hostID)
	if err != nil {
		t.Fatal(err)
	}

	// Verify corrald never subscribes or pushes on a corrald-disabled host.
	env.h.srv.corrald.OnHostConnected(context.Background(), env.uid, env.hostID, "admin", env.fp, "testuser", env.sshCl)
	time.Sleep(60 * time.Millisecond)
	if got := env.daemon.watchCalls.Load(); got != 0 {
		t.Fatalf("expected 0 agent.watch calls on corrald-disabled host, got %d", got)
	}
	env.h.srv.onCorraldAgentStatus([]gw.HostUserRef{{HostID: env.hostID, UserID: env.uid, Fingerprint: env.fp, SSHUser: "testuser"}}, proto.AgentStatusEventData{
		Socket: "/tmp/herdr-test/off.sock",
		PaneID: "w1:p9",
		Agent:  "claude",
		From:   herdr.StatusWorking,
		To:     herdr.StatusBlocked,
	})
	assertNoWebhook(t, env.webhooks, 150*time.Millisecond)

	// p2c-b #2: Two terminal sessions A and B watch the same pane; A closes mid-read -> B still sends.
	const sock2 = "/tmp/herdr-test/p2cb-2.sock"
	sessA := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "herdr", sock2)
	sessB := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "herdr", sock2)
	tr2 := herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p2",
			Agent:       "claude",
			Label:       "two-sess",
			AgentStatus: herdr.StatusBlocked,
			TerminalID:  "tid-2",
			StateSeq:    1,
		},
		Workspace: "corral",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	}
	env.h.srv.onHerdrTransition(sessA, hostRec, tr2)
	env.h.srv.onHerdrTransition(sessB, hostRec, tr2)
	sessA.Close("first session closed mid-read")
	env.h.srv.endSessionAlerts(sessA)

	wh2 := waitWebhook(t, env.webhooks, 3*time.Second)
	if wh2.Title != "Waiting for you: two-sess" || wh2.URL != agentAddress(sessB.ID, "w1:p2") {
		t.Fatalf("p2c-b #2: expected live session B to deliver alert, got %+v", wh2)
	}

	// p2c-b #3: Ending session B consumes its waitAlerts.sent entry on legacy tag.
	wantTagB := waitTagPrefix(sessB.ID) + "w1-p2"
	env.h.srv.waitAlerts.mu.Lock()
	_, hadB := env.h.srv.waitAlerts.sent[wantTagB]
	env.h.srv.waitAlerts.mu.Unlock()
	if !hadB {
		t.Fatalf("expected waitAlerts.sent[%q] present for legacy terminal alert", wantTagB)
	}
	sessB.Close("ended")
	env.h.srv.endSessionAlerts(sessB)
	env.h.srv.waitAlerts.mu.Lock()
	_, stillB := env.h.srv.waitAlerts.sent[wantTagB]
	env.h.srv.waitAlerts.mu.Unlock()
	if stillB {
		t.Fatalf("p2c-b #3: expected endSessionAlerts to consume waitAlerts.sent[%q]", wantTagB)
	}

	// p2c-b #4: blocked->done with bgRunning then bg.setBack replay delivers "Done".
	notifyTimingMu.Lock()
	waitScreenDelay = time.Millisecond
	notifyTimingMu.Unlock()
	sess4 := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "herdr", "/tmp/herdr-test/p2cb-4.sock")
	tr4 := herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p4",
			Agent:       "claude",
			Label:       "bg-legacy",
			AgentStatus: herdr.StatusBlocked,
			TerminalID:  "tid-4",
			StateSeq:    1,
		},
		Workspace: "corral",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	}
	env.h.srv.onHerdrTransition(sess4, hostRec, tr4)
	_ = waitWebhook(t, env.webhooks, 3*time.Second)

	settled := make(chan struct{})
	close(settled)
	bg := newBgProber(nil)
	bg.panes["w1:p4"] = &bgPane{state: bgRunning, settled: settled}
	env.h.srv.herdrSocks.setBg(sess4.ID, bg)

	tr4.Pane.StateSeq = 2
	tr4.Pane.AgentStatus = herdr.StatusDone
	tr4.From = herdr.StatusBlocked
	tr4.To = herdr.StatusDone
	env.h.srv.onHerdrTransition(sess4, hostRec, tr4)
	time.Sleep(50 * time.Millisecond)

	freshN, err := notify.New(context.Background(), env.h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		LoginValid:      env.h.auth.LoginValid,
		WebhookPrefixes: []string{env.hookBase + "/"},
	})
	if err != nil {
		t.Fatal(err)
	}
	freshN.SetBadges(env.h.srv.agentsWaiting)
	env.h.srv.notifier = freshN

	bg.mu.Lock()
	bg.panes["w1:p4"].state = bgNone
	bg.panes["w1:p4"].said = "Subagents completed."
	bg.mu.Unlock()

	tr4.From = herdr.StatusWorking
	env.h.srv.onHerdrTransition(sess4, hostRec, tr4)
	whFin := waitWebhook(t, env.webhooks, 3*time.Second)
	if whFin.Title != "Done: bg-legacy" || !strings.Contains(whFin.Body, "Subagents completed.") {
		t.Fatalf("p2c-b #4: expected finished alert on bg.setBack replay, got %+v", whFin)
	}

	// p2c-b #6: Old herdr across fresh sessions delivers working -> blocked.
	const sock6 = "/tmp/herdr-test/p2cb-6.sock"
	sess6A := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "herdr", sock6)
	tr6 := herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p6",
			Agent:       "claude",
			Label:       "old-herdr",
			AgentStatus: herdr.StatusBlocked,
		},
		Workspace: "corral",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	}
	env.h.srv.onHerdrTransition(sess6A, hostRec, tr6)
	_ = waitWebhook(t, env.webhooks, 3*time.Second)
	sess6A.Close("done")
	env.h.srv.endSessionAlerts(sess6A)

	sess6B := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "herdr", sock6)
	env.h.srv.onHerdrTransition(sess6B, hostRec, tr6)
	wh6B := waitWebhook(t, env.webhooks, 3*time.Second)
	if wh6B.Title != "Waiting for you: old-herdr" || wh6B.URL != agentAddress(sess6B.ID, "w1:p6") {
		t.Fatalf("p2c-b #6: fresh session 6B working->blocked must not be swallowed, got %+v", wh6B)
	}

	// p2c-b #7: Terminal waitAlerts preserves >24h sent alerts.
	var wa waitAlerts
	oldTag := waitTagPrefix("0123456789abcdef") + "w1-p7"
	wOld := wa.begin(oldTag)
	wa.send(&waitAlert{tag: oldTag, wait: wOld, user: env.uid, session: "0123456789abcdef"}, func() bool { return true })
	wa.mu.Lock()
	wa.sent[oldTag].at = time.Now().Add(-25 * time.Hour)
	wa.mu.Unlock()
	wa.begin(waitTagPrefix("fedcba9876543210") + "w1-p8")
	if got := wa.end(oldTag); got == nil {
		t.Fatal("p2c-b #7: terminal waitAlerts must not drop >24h sent alerts during unrelated begin()")
	}
}

// 12. p2c fix6 (clear on any connection loss, NO snapshot re-announce on reconnect):
//   - Subcase A (unexpected disconnect / StateLost): immediately sends silent
//     replacements for EVERY sent corrald needs-you of the account and drops all
//     records & blocked state. After reconnect, nothing is announced from a
//     snapshot; the next live transition alerts as usual.
//   - Subcase B (hot update / EventDaemonReconnect while old client is still live):
//     also immediately replaces & drops prior alerts before switching to the new
//     client, so a pane that moved to working during handoff never stays stuck.
func TestCorraldNotify_ConnectionLossAndHotUpdateClearImmediatelyNoReannounce(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sock = "/tmp/herdr-test/clear-no-reannounce.sock"

	// Subcase A: two blocked panes before unexpected disconnect.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "still-blocked",
		TerminalID: "tid-1", StateSeq: 2, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	n1 := waitNote(t, env.notes, 3*time.Second)

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "moved-on",
		TerminalID: "tid-2", StateSeq: 5, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	n2 := waitNote(t, env.notes, 3*time.Second)

	if env.h.srv.agentsWaiting(env.uid) != 2 {
		t.Fatalf("expected agentsWaiting=2 before disconnect, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Drain earlier watchCh notifications before forcing disconnect + auto-reconnect.
	for len(env.daemon.watchCh) > 0 {
		<-env.daemon.watchCh
	}

	// Drop the daemon connection -> immediate silent replacements for both p1 & p2,
	// and NO re-announcement after reconnect!
	env.daemon.closeConns()

	replaced := map[string]bool{}
	for i := 0; i < 2; i++ {
		got := waitNote(t, env.notes, 5*time.Second)
		if !got.Note.Replace || !got.Note.Quiet || !strings.HasSuffix(got.Note.Title, "no longer waits for you") {
			t.Fatalf("expected immediate silent replacement on disconnect, got %+v", got.Note)
		}
		replaced[got.Note.Tag] = true
	}
	if !replaced[n1.Note.Tag] || !replaced[n2.Note.Tag] {
		t.Fatalf("expected immediate silent replacements for BOTH p1 (%q) and p2 (%q), got %v", n1.Note.Tag, n2.Note.Tag, replaced)
	}
	select {
	case <-env.daemon.watchCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for post-reconnect agent.watch")
	}
	assertNoNote(t, env.notes, 200*time.Millisecond)
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after disconnect + reconnect (no snapshot re-announce), got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Next live transition after reconnect alerts normally!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "still-blocked",
		TerminalID: "tid-1", StateSeq: 4, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	n1Next := waitNote(t, env.notes, 3*time.Second)
	if n1Next.Note.Tag != n1.Note.Tag || n1Next.Note.Quiet || n1Next.Note.Replace || n1Next.Note.Title != "still-blocked needs you" {
		t.Fatalf("expected normal live needs-you on next transition, got %+v", n1Next.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1 after live blocked transition, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Subcase B: hot update (EventDaemonReconnect) while old client is still live
	// must immediately replace & drop the active alert.
	env.daemon.emitReconnect()

	rep1 := waitNote(t, env.notes, 5*time.Second)
	if !rep1.Note.Replace || !rep1.Note.Quiet || rep1.Note.Tag != n1.Note.Tag || rep1.Note.Title != "still-blocked no longer waits for you" {
		t.Fatalf("expected immediate silent replacement on hot update handoff, got %+v", rep1.Note)
	}
	assertNoNote(t, env.notes, 200*time.Millisecond)
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after hot update clear, got %d", env.h.srv.agentsWaiting(env.uid))
	}
}

// 13. p2c fix6 #2 (sendWait vs Pause/DetachHost/clearAccount race):
// If clearAccount / DetachHost runs while sendWait has released mu to call
// sendNote, the in-flight record is marked canceled-after-send; when sendNote
// returns true, sendWait immediately sends the silent replacement and drops the
// record so NO alert is ever left on a device without a record.
func TestCorraldNotify_SendVsClearAccountRaceReplacesAfterSend(t *testing.T) {
	// Subcase A: direct corraldNotifier unit test deterministically triggering the exact window.
	var cn corraldNotifier
	acct := hostAccountID{fingerprint: "SHA256:send-race-fp", username: "dev"}
	key := corraldAgentKey{userID: 9, acct: acct, socket: "/tmp/race.sock", paneID: "w1:p1"}
	tag := corraldAlertTag(9, acct, key.socket, key.paneID)

	seq, res, _ := cn.enterBlocked(key, "tid-r", 1, tag, "racy", "racy", "box")
	if res != enterBlockedOK {
		t.Fatalf("enterBlocked failed: %v", res)
	}

	inSend := make(chan struct{})
	releaseSend := make(chan struct{})
	var replaced []corraldReplacement
	sendDone := make(chan bool, 1)

	go func() {
		ok := cn.sendWait(key, seq, func() bool {
			close(inSend)
			<-releaseSend
			return true
		}, func(r corraldReplacement) bool {
			replaced = append(replaced, r)
			return true
		})
		sendDone <- ok
	}()

	<-inSend
	// Concurrent clearAccount while sendNote is in flight (mu released):
	// must NOT return a replacement itself (sendWait owns sending it after sendNote returns),
	// and must immediately drop badge count to 0 and mark the sending record canceled.
	if got := cn.clearAccount(9, acct); len(got) != 0 {
		close(releaseSend)
		t.Fatalf("clearAccount during in-flight send should defer replacement to sendWait, got %+v", got)
	}
	if cn.countWaiting(9, nil) != 0 {
		close(releaseSend)
		t.Fatalf("expected countWaiting=0 immediately after clearAccount")
	}

	close(releaseSend)
	if ok := <-sendDone; ok {
		t.Fatal("expected sendWait to return false for canceled-after-send record")
	}
	if len(replaced) != 1 || replaced[0].tag != tag || replaced[0].agent != "racy" {
		t.Fatalf("expected sendWait to send silent replacement after canceled send returned, got %+v", replaced)
	}
	cn.mu.Lock()
	leftWaits := len(cn.waits)
	leftBlocked := len(cn.blocked)
	cn.mu.Unlock()
	if leftWaits != 0 || leftBlocked != 0 {
		t.Fatalf("expected 0 records left after canceled send, got waits=%d blocked=%d", leftWaits, leftBlocked)
	}

	// Subcase B: end-to-end Server test — DetachHost fires while onCorraldNotifySend
	// (inside sendWait's sendNote) is in flight -> device MUST receive the follow-up
	// silent replacement on the same tag!
	env := setupCorraldNotifyEnv(t, true)
	const sock = "/tmp/herdr-test/send-vs-detach.sock"

	var detached atomic.Bool
	origHook := env.h.srv.onCorraldNotifySend
	env.h.srv.onCorraldNotifySend = func(uid int64, note notify.Note) {
		if !note.Replace && detached.CompareAndSwap(false, true) {
			// Simulate Pause / DetachHost racing inside sendWait before w.sent=true!
			env.h.srv.corrald.DetachHost(env.hostID)
		}
		origHook(uid, note)
	}

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "race-detach",
		TerminalID: "tid-rd", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})

	first := waitNote(t, env.notes, 3*time.Second)
	if first.Note.Replace || first.Note.Title != "race-detach needs you" {
		t.Fatalf("expected initial needs-you, got %+v", first.Note)
	}
	second := waitNote(t, env.notes, 3*time.Second)
	if !second.Note.Replace || !second.Note.Quiet || second.Note.Tag != first.Note.Tag || second.Note.Title != "race-detach no longer waits for you" {
		t.Fatalf("expected follow-up silent replacement after DetachHost raced with sendWait, got %+v", second.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after race replacement, got %d", env.h.srv.agentsWaiting(env.uid))
	}
}

// 14. p2c fix5 #1 (host removal and user gone replace & drop immediately).
func TestCorraldNotify_HostRemovalAndUserGoneReplaceImmediately(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sock = "/tmp/herdr-test/remove-and-gone.sock"

	// Subcase A: alert sent -> host deleted -> immediate silent replacement and drop.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "del-host",
		TerminalID: "tid-del", StateSeq: 2, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	n1 := waitNote(t, env.notes, 3*time.Second)

	acct := hostAccountID{fingerprint: env.fp, username: "testuser"}
	env.h.srv.corrald.DetachHost(env.hostID)
	_ = env.h.store.DeleteHost(context.Background(), env.uid, env.hostID)
	env.h.srv.onCorraldHostRemoved(context.Background(), env.uid, acct)
	repDel := waitNote(t, env.notes, 2*time.Second)
	if !repDel.Note.Replace || !repDel.Note.Quiet || repDel.Note.Tag != n1.Note.Tag || repDel.Note.Title != "del-host no longer waits for you" {
		t.Fatalf("expected immediate silent replacement on host removal, got %+v", repDel.Note)
	}
	assertNoNote(t, env.notes, 80*time.Millisecond)
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after host removal, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Subcase B: second user has a sent alert -> OnUserGone immediately replaces and drops it.
	bobID, _ := attachSecondUserOnSameAccount(t, env, "bob-gone")
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "gone-user",
		TerminalID: "tid-u", StateSeq: 3, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	nBob := waitNote(t, env.notes, 3*time.Second)
	if nBob.UserID != bobID {
		t.Fatalf("expected alert for bob (%d), got user %d", bobID, nBob.UserID)
	}
	if env.h.srv.agentsWaiting(bobID) != 1 {
		t.Fatalf("expected bob agentsWaiting=1, got %d", env.h.srv.agentsWaiting(bobID))
	}

	env.h.auth.OnUserGone(bobID)
	repUser := waitNote(t, env.notes, 2*time.Second)
	if repUser.UserID != bobID || !repUser.Note.Replace || !repUser.Note.Quiet || repUser.Note.Tag != nBob.Note.Tag || repUser.Note.Title != "gone-user no longer waits for you" {
		t.Fatalf("expected immediate silent replacement on OnUserGone, got %+v", repUser)
	}
	if env.h.srv.agentsWaiting(bobID) != 0 {
		t.Fatalf("expected bob agentsWaiting=0 after OnUserGone, got %d", env.h.srv.agentsWaiting(bobID))
	}
}

// 15. p2c fix5 #5 (atomic single-lock generation-checked cleanup):
// Stale cleanup or stale replacement for generation seq1 can NEVER delete or
// clobber a newer generation seq2's blocked/wait state.
func TestCorraldNotify_AtomicSeqCheckedCleanupNeverDeletesNewerGeneration(t *testing.T) {
	var cn corraldNotifier
	acct := hostAccountID{fingerprint: "SHA256:gen-fp", username: "dev"}
	key := corraldAgentKey{userID: 7, acct: acct, socket: "/tmp/h.sock", paneID: "w1:p1"}
	tag := corraldAlertTag(7, acct, key.socket, key.paneID)

	// Generation 1 entered and sent.
	seq1, res1, _ := cn.enterBlocked(key, "tid-1", 1, tag, "alpha", "alpha", "box")
	if res1 != enterBlockedOK || seq1 == 0 {
		t.Fatalf("enterBlocked gen1 failed: seq=%d res=%v", seq1, res1)
	}
	if !cn.sendWait(key, seq1, func() bool { return true }, nil) {
		t.Fatal("sendWait gen1 failed")
	}

	// Generation 2 replaces generation 1 atomically under one lock.
	seq2, res2, _ := cn.enterBlocked(key, "tid-1", 2, tag, "alpha", "alpha", "box")
	if res2 != enterBlockedOK || seq2 <= seq1 {
		t.Fatalf("enterBlocked gen2 failed: seq1=%d seq2=%d res=%v", seq1, seq2, res2)
	}

	// Stale generation-1 cleanup must be a no-op and leave generation 2 intact!
	if cleared, _, _ := cn.clearIfSeq(key, seq1); cleared {
		t.Fatal("clearIfSeq(seq1) must NOT clear newer generation seq2")
	}
	if !cn.isBlockedSeq(key, seq2) {
		t.Fatal("generation 2 blocked/wait state was corrupted by stale clearIfSeq(seq1)")
	}
	if got := cn.countWaiting(7, nil); got != 1 {
		t.Fatalf("expected countWaiting=1, got %d", got)
	}

	// Stale generation-1 replacement must be suppressed while generation 2 is active.
	staleSent := false
	cn.sendReplacement(key, seq1, func() bool {
		staleSent = true
		return true
	})
	if staleSent {
		t.Fatal("stale replacement for seq1 must not send while generation seq2 is waiting")
	}

	// Generation 2 sendWait still succeeds because its blocked+wait records remained intact.
	if !cn.sendWait(key, seq2, func() bool { return true }, nil) {
		t.Fatal("sendWait(seq2) must succeed after stale seq1 cleanup")
	}

	// Concurrent clearAccount vs enterBlocked must always keep blocked and waits
	// in strict 1:1 lockstep with matching seq under one lock.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := int64(3); i < 100; i++ {
			cn.enterBlocked(key, "tid-1", i, tag, "alpha", "alpha", "box")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			cn.clearAccount(7, acct)
			cn.mu.Lock()
			b, hasB := cn.blocked[key]
			w, hasW := cn.waits[key]
			if hasB != hasW || (hasB && b.seq != w.seq) {
				cn.mu.Unlock()
				t.Errorf("blocked/wait invariant broken: hasB=%v (%d) hasW=%v (%+v)", hasB, b.seq, hasW, w)
				return
			}
			cn.mu.Unlock()
		}
	}()
	wg.Wait()
}

// 16. review-h #1: BeginShutdown must send silent replacements for already-sent
// (and in-flight) corrald alerts before clearing state, with a bounded timeout
// so slow/blocked sends never stall deployment shutdown, and ignore all later
// events and post-Close sends.
func TestCorraldNotify_BeginShutdownReplacesSentAlertsWithBoundedTimeout(t *testing.T) {
	// Subcase A: already-sent needs-you is silently replaced on BeginShutdown,
	// badge drops to 0, and subsequent events after BeginShutdown are ignored.
	env := setupCorraldNotifyEnv(t, true)
	const sock = "/tmp/herdr-test/review-h-1a.sock"

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "pre-shutdown",
		TerminalID: "tid-sh1", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	n1 := waitNote(t, env.notes, 3*time.Second)
	if n1.Note.Replace || n1.Note.Title != "pre-shutdown needs you" {
		t.Fatalf("expected initial needs-you, got %+v", n1.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1 before BeginShutdown, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	env.h.srv.BeginShutdown(context.Background())
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after BeginShutdown, got %d", env.h.srv.agentsWaiting(env.uid))
	}
	rep := waitNote(t, env.notes, 2*time.Second)
	if !rep.Note.Replace || !rep.Note.Quiet || rep.Note.Tag != n1.Note.Tag || rep.Note.Title != "pre-shutdown no longer waits for you" {
		t.Fatalf("expected silent replacement on BeginShutdown, got %+v", rep.Note)
	}

	// Post-shutdown corrald events must be ignored completely.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "after-shutdown",
		TerminalID: "tid-sh2", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 150*time.Millisecond)

	// Subcase B: BeginShutdown racing with an in-flight sendWait must still
	// produce the follow-up silent replacement once the send returns.
	envB := setupCorraldNotifyEnv(t, true)
	const sockB = "/tmp/herdr-test/review-h-1b.sock"
	inSend := make(chan struct{})
	releaseSend := make(chan struct{})
	shutdownDone := make(chan struct{})
	origHookB := envB.h.srv.onCorraldNotifySend
	var firedB atomic.Bool
	envB.h.srv.onCorraldNotifySend = func(uid int64, note notify.Note) {
		origHookB(uid, note)
		if !note.Replace && firedB.CompareAndSwap(false, true) {
			close(inSend)
			<-releaseSend
		}
	}

	envB.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sockB, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "inflight-stop",
		TerminalID: "tid-shb", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	<-inSend
	go func() {
		defer close(shutdownDone)
		envB.h.srv.BeginShutdown(context.Background())
	}()
	// Wait until close() has marked corraldNotify closed while sendWait is still in flight.
	deadline := time.Now().Add(2 * time.Second)
	for !envB.h.srv.corraldNotify.isClosed() {
		if time.Now().After(deadline) {
			close(releaseSend)
			t.Fatal("timed out waiting for BeginShutdown to mark corraldNotify closed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(releaseSend)
	select {
	case <-shutdownDone:
	case <-time.After(3 * time.Second):
		t.Fatal("BeginShutdown hung waiting for in-flight sendWait")
	}
	firstB := waitNote(t, envB.notes, 2*time.Second)
	if firstB.Note.Replace || firstB.Note.Title != "inflight-stop needs you" {
		t.Fatalf("expected initial needs-you in subcase B, got %+v", firstB.Note)
	}
	repB := waitNote(t, envB.notes, 2*time.Second)
	if !repB.Note.Replace || !repB.Note.Quiet || repB.Note.Tag != firstB.Note.Tag || repB.Note.Title != "inflight-stop no longer waits for you" {
		t.Fatalf("expected silent replacement after in-flight sendWait canceled by BeginShutdown, got %+v", repB.Note)
	}

	// Subcase C: bounded timeout — a blocked replacement send cannot stall BeginShutdown.
	envC := setupCorraldNotifyEnv(t, true)
	const sockC = "/tmp/herdr-test/review-h-1c.sock"
	envC.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sockC, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "slow-stop",
		TerminalID: "tid-shc", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	_ = waitNote(t, envC.notes, 3*time.Second)

	blockCh := make(chan struct{})
	defer close(blockCh)
	origHookC := envC.h.srv.onCorraldNotifySend
	envC.h.srv.onCorraldNotifySend = func(uid int64, note notify.Note) {
		if note.Replace {
			<-blockCh
		}
		origHookC(uid, note)
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	envC.h.srv.BeginShutdown(stopCtx)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("BeginShutdown blocked for %v past 80ms stopCtx deadline", elapsed)
	}
}

// 17. review-h #2: when a new blocked round on the same pane is rate-limited
// (after a previous round already sent needs-you), the record must retain
// sent=true so subsequent done/gone or disconnect cleanup still sends a silent
// replacement.
func TestCorraldNotify_RateLimitedNewBlockedPreservesSentForReplacement(t *testing.T) {
	// Subcase A: end-to-end with real Notifier 10/min rate limit.
	env := setupCorraldNotifyEnv(t, true)
	const sock = "/tmp/herdr-test/review-h-2.sock"

	// Round 1: blocked(seq=2) on w1:p1 -> delivered (1/10 of minute quota).
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "rate-pane",
		TerminalID: "tid-r1", StateSeq: 2, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	n1 := waitNote(t, env.notes, 3*time.Second)
	if n1.Note.Replace || n1.Note.Title != "rate-pane needs you" {
		t.Fatalf("expected round-1 needs-you, got %+v", n1.Note)
	}

	// Exhaust remaining 9 slots of the per-user 10/min rate limit on other panes.
	for i := 0; i < 9; i++ {
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket: sock, PaneID: fmt.Sprintf("w1:p%d", 10+i), Workspace: "corral", Agent: "claude",
			Label: fmt.Sprintf("filler-%d", i), TerminalID: fmt.Sprintf("tid-f%d", i), StateSeq: 1,
			From: herdr.StatusWorking, To: herdr.StatusBlocked,
		})
		_ = waitNote(t, env.notes, 3*time.Second)
	}

	// Round 2: working(seq=3) coalesced away, blocked(seq=4) arrives and is rate-limited.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "rate-pane",
		TerminalID: "tid-r1", StateSeq: 4, From: herdr.StatusBlocked, To: herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 150*time.Millisecond)

	// Pane finishes (done, seq=5): MUST still send silent replacement for the earlier alert!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "rate-pane",
		TerminalID: "tid-r1", StateSeq: 5, From: herdr.StatusBlocked, To: herdr.StatusDone,
	})
	rep := waitNote(t, env.notes, 3*time.Second)
	if !rep.Note.Replace || !rep.Note.Quiet || rep.Note.Tag != n1.Note.Tag || rep.Note.Title != "rate-pane no longer waits for you" {
		t.Fatalf("expected silent replacement after rate-limited round 2 left blocked, got %+v", rep.Note)
	}

	// Subcase B: direct corraldNotifier check — rate-limited round 2 followed by
	// clearAccount (disconnect) and suppressed-replacement -> rate-limited round 3 -> leaveBlocked.
	var cn corraldNotifier
	acct := hostAccountID{fingerprint: "SHA256:rl-fp", username: "dev"}
	key := corraldAgentKey{userID: 42, acct: acct, socket: sock, paneID: "w1:p2"}
	tag := corraldAlertTag(42, acct, sock, "w1:p2")

	seq1, res1, _ := cn.enterBlocked(key, "tid-b", 2, tag, "beta", "beta", "box")
	if res1 != enterBlockedOK || !cn.sendWait(key, seq1, func() bool { return true }, nil) {
		t.Fatalf("round 1 failed: res=%v", res1)
	}
	seq2, res2, _ := cn.enterBlocked(key, "tid-b", 4, tag, "beta", "beta", "box")
	if res2 != enterBlockedOK {
		t.Fatalf("round 2 enterBlocked failed: res=%v", res2)
	}
	// Rate-limited sendNote returns false.
	if cn.sendWait(key, seq2, func() bool { return false }, nil) {
		t.Fatal("expected rate-limited sendWait to return false")
	}
	// Disconnect cleanup must still return the replacement!
	reps := cn.clearAccount(42, acct)
	if len(reps) != 1 || reps[0].tag != tag {
		t.Fatalf("expected clearAccount to preserve replacement after rate-limited round 2, got %+v", reps)
	}

	// Race subcase: round 1 sent -> leaveBlocked -> round 2 arrives before
	// sendReplacement -> sendReplacement suppresses old replacement -> round 2
	// is rate-limited -> later leaveBlocked must still return a replacement.
	seq3, _, _ := cn.enterBlocked(key, "tid-c", 1, tag, "gamma", "gamma", "box")
	if !cn.sendWait(key, seq3, func() bool { return true }, nil) {
		t.Fatal("round 3 sendWait failed")
	}
	oldRepl, ok := cn.leaveBlocked(key)
	if !ok {
		t.Fatal("expected leaveBlocked to return oldRepl")
	}
	seq4, _, _ := cn.enterBlocked(key, "tid-c", 3, tag, "gamma", "gamma", "box")
	suppressedSend := false
	cn.sendReplacement(key, oldRepl.seq, func() bool {
		suppressedSend = true
		return true
	})
	if suppressedSend {
		t.Fatal("expected oldRepl to be suppressed while seq4 is waiting")
	}
	if cn.sendWait(key, seq4, func() bool { return false }, nil) {
		t.Fatal("expected rate-limited seq4 to return false")
	}
	finalRepl, ok := cn.leaveBlocked(key)
	if !ok || finalRepl.tag != tag {
		t.Fatalf("expected final leaveBlocked to still require replacement after suppressed oldRepl + rate-limited seq4, got ok=%v repl=%+v", ok, finalRepl)
	}
}
