//go:build linux

package web

import (
	"context"
	"encoding/json"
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

	"github.com/coder/websocket"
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
	sockPath      string
	ln            net.Listener
	instanceToken string

	mu           sync.Mutex
	conns        map[net.Conn]*sync.Mutex
	seq          atomic.Uint64
	watchCalls   atomic.Int32
	unwatchCalls atomic.Int32
	tailsCalls   atomic.Int32
	watchCh      chan struct{}
	unwatchCh    chan struct{}
}

func startFakeNotifyCorraldWithToken(t *testing.T, instanceToken string) *fakeNotifyCorrald {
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
		sockPath:      sock,
		ln:            ln,
		instanceToken: instanceToken,
		conns:         make(map[net.Conn]*sync.Mutex),
		watchCh:       make(chan struct{}, 16),
		unwatchCh:     make(chan struct{}, 16),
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
				Version:       "0.3.1",
				Release:       1000,
				Protocol:      proto.Protocol,
				Epoch:         "ep-notify",
				Seq:           d.seq.Load(),
				PID:           os.Getpid(),
				StartTime:     "1",
				InstanceToken: d.instanceToken,
				Manifest:      proto.DefaultManifest(),
				State:         proto.StateRunning,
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

type corraldTestRoundTripper func(*http.Request) (*http.Response, error)

func (f corraldTestRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func setupCorraldNotifyEnv(t *testing.T, enableCorrald bool) *corraldNotifyEnv {
	t.Helper()
	return setupCorraldNotifyEnvWithToken(t, enableCorrald, "")
}

func setupCorraldNotifyEnvWithToken(t *testing.T, enableCorrald bool, instanceToken string) *corraldNotifyEnv {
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
		Transport: corraldTestRoundTripper(func(req *http.Request) (*http.Response, error) {
			if req.URL.Hostname() == "127.0.0.1" {
				return http.DefaultTransport.RoundTrip(req)
			}
			return &http.Response{
				StatusCode: http.StatusCreated,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	n.SetBadges(h.srv.agentsWaiting)
	n.SetSummaryFilter(h.srv.allowSummaryItem)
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

	stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", "0123456789ab")
	if instanceToken != "" {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stateDir, "instance-token"), []byte(instanceToken+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	daemon := startFakeNotifyCorraldWithToken(t, instanceToken)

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
	h.srv.setCorraldManager(mgr)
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

func waitForAgentsWaiting(t *testing.T, srv *Server, uid int64, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if got := srv.agentsWaiting(uid); got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for agentsWaiting(%d) == %d (got %d)", uid, want, srv.agentsWaiting(uid))
		}
		time.Sleep(10 * time.Millisecond)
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
	env.h.srv.CorraldManager().OnHostConnected(context.Background(), uid, hRec.ID, name, env.fp, "testuser", env.sshCl)
	return uid, hRec.ID
}

// 1. Send-once per blocked period, no replacement on leave/done/gone, and
// re-alerting on the same tag after leaving blocked and entering blocked again.
func TestCorraldNotify_SendOncePerBlockedNoReplacementsReAlertsAfterLeave(t *testing.T) {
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
	assertNoNote(t, env.notes, 150*time.Millisecond)
	if got := env.daemon.tailsCalls.Load(); got != 0 {
		t.Fatalf("expected 0 convo.tails RPCs, got %d", got)
	}

	// (b) working -> blocked sends "needs you" once (no quick-answer buttons) and sets badge=1.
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
	if n1.Note.URL != "/agents" || n1.Note.Quiet || !n1.Note.Distinct || n1.Note.Replace || n1.Note.Kind != "needs" || n1.Note.SummaryKind != notify.SummaryNeeds {
		t.Fatalf("unexpected blocked note fields: %+v", n1.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1, got %d", env.h.srv.agentsWaiting(env.uid))
	}
	wh := waitWebhook(t, env.webhooks, 3*time.Second)
	if wh.Title != "phase2c needs you" || wh.URL != "/agents" {
		t.Fatalf("unexpected webhook payload: %+v", wh)
	}

	// (c) Replayed/duplicate blocked events while still blocked (same seq,
	// lower/stale seq, or empty seq) MUST NOT send again.
	for _, ev := range []proto.AgentStatusEventData{
		{
			Socket: herdrSock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "phase2c",
			TerminalID: "term-1", StateSeq: 11, From: herdr.StatusBlocked, To: herdr.StatusBlocked,
		},
		{
			Socket: herdrSock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "phase2c",
			TerminalID: "term-1", StateSeq: 10, From: herdr.StatusBlocked, To: herdr.StatusBlocked,
		},
		{
			Socket: herdrSock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "phase2c",
			From: herdr.StatusBlocked, To: herdr.StatusBlocked,
		},
	} {
		env.daemon.emitStatus(ev)
	}
	assertNoNote(t, env.notes, 200*time.Millisecond)
	assertNoWebhook(t, env.webhooks, 50*time.Millisecond)
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1 while still blocked, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// (d) blocked -> done clears in-memory state ONLY (no replacement push, no convo.tails RPC).
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "phase2c",
		TerminalID: "term-1",
		StateSeq:   13,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusDone,
		LogPath:    "/tmp/fake-claude.jsonl",
	})
	waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 2*time.Second)
	assertNoNote(t, env.notes, 200*time.Millisecond)
	assertNoWebhook(t, env.webhooks, 50*time.Millisecond)
	if got := env.daemon.tailsCalls.Load(); got != 0 {
		t.Fatalf("expected 0 convo.tails RPCs on blocked->done, got %d", got)
	}

	// (e) Entering blocked again after leaving sends a new "needs you" on the SAME tag.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "phase2c",
		TerminalID: "term-1",
		StateSeq:   14,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
		ScreenText: "──────────\n Apply patch?\n ❯ 1. Yes\n   2. No",
	})
	n2 := waitNote(t, env.notes, 3*time.Second)
	if n2.Note.Replace || n2.Note.Quiet || n2.Note.Tag != n1.Note.Tag || n2.Note.Title != "phase2c needs you" {
		t.Fatalf("expected second needs-you on same tag %q, got %+v", n1.Note.Tag, n2.Note)
	}
	if !strings.Contains(n2.Note.Body, "Apply patch?") {
		t.Fatalf("expected updated question in second alert, got %q", n2.Note.Body)
	}
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1 on second blocked period, got %d", env.h.srv.agentsWaiting(env.uid))
	}
	_ = waitWebhook(t, env.webhooks, 3*time.Second)

	// (f) Leaving via working also sends NO push and clears state.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "phase2c",
		TerminalID: "term-1",
		StateSeq:   15,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusWorking,
	})
	waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 2*time.Second)
	assertNoNote(t, env.notes, 150*time.Millisecond)
	assertNoWebhook(t, env.webhooks, 50*time.Millisecond)
}

// 2. Partition by socket, NOT account:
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

	// Corrald MUST still notify on sockA despite the open tmux session.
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
	waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 2*time.Second)
	assertNoNote(t, env.notes, 150*time.Millisecond)

	// Open a terminal session actively watching sockA (herdrSocks set to sockA).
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

	// Events on sockB (DIFFERENT socket, SAME host account) MUST still notify.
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

// 3. Late-duplicate suppression after a terminal herdr watcher stops:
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

	// Delayed corrald blocked event for (tid-1, seq=5) -> IGNORED.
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

	// Strictly newer transition (tid-1, seq=6) -> DELIVERED.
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

	// Immediately (< 120ms grace): IGNORED.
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

	// After grace window expires -> DELIVERED.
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

// 4. Opening a terminal session after corrald already sent "needs you":
//   - Badge count is deduplicated (1, not 2).
//   - While the socket is covered, new blocked events are ignored by corrald.
//   - Leaving blocked while the terminal is open sends NO replacement push,
//     AND clears corrald's in-memory blocked record so a later offline blocked
//     period alerts again.
func TestCorraldNotify_TerminalOpenAfterCorraldAlertClearsOnLeaveWithoutPush(t *testing.T) {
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

	// User opens a terminal session with a herdr watcher on sock.
	sess := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "herdr", sock)
	snap := &herdr.Snapshot{Panes: []herdr.Pane{{ID: "w1:p1", AgentStatus: herdr.StatusBlocked, TerminalID: "t-3", StateSeq: 1}}}
	env.h.srv.herdrSocks.setServer(sess.ID, "srv-3", env.uid, func() (*herdr.Snapshot, time.Time) {
		return snap, time.Now()
	}, nil)
	env.h.srv.herdrSocks.setServerAccount(sess.ID, acct)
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
	assertNoNote(t, env.notes, 150*time.Millisecond)

	// When w1:p1 leaves blocked while the terminal session is STILL open,
	// corrald sends NO replacement push and clears its in-memory blocked record.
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
	assertNoNote(t, env.notes, 150*time.Millisecond)

	// Close terminal session: corrald's record was cleared, so a new blocked
	// transition (seq=3) alerts again on the same tag.
	sess.Close("done")
	env.h.srv.herdrSocks.set(sess.ID, "")
	if got := env.h.srv.agentsWaiting(env.uid); got != 0 {
		t.Fatalf("expected agentsWaiting=0 after closing terminal and leaving blocked, got %d", got)
	}

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "waiter",
		TerminalID: "t-3",
		StateSeq:   3,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	n2 := waitNote(t, env.notes, 3*time.Second)
	if n2.Note.Replace || n2.Note.Tag != n1.Note.Tag || n2.Note.Title != "waiter needs you" {
		t.Fatalf("expected new offline blocked alert on tag %q, got %+v", n1.Note.Tag, n2.Note)
	}
}

// 5. "gone" events carry the pane's last (TerminalID, StateSeq): never send any
// push, always clear that pane's record and badge count, and allow a later
// blocked event on the same pane ID to alert again.
func TestCorraldFix3_Item4_GoneClearsStateWithoutPush(t *testing.T) {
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

	// Daemon emits "gone" with the EXACT SAME TerminalID and StateSeq (7):
	// clears state in memory and sends NO push!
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
	waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 2*time.Second)
	assertNoNote(t, env.notes, 150*time.Millisecond)

	// New pane reusing w1:p1 enters blocked -> alerts again!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "reborn",
		TerminalID: "tid-new",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	n2 := waitNote(t, env.notes, 3*time.Second)
	if n2.Note.Replace || n2.Note.Tag != n1.Note.Tag || n2.Note.Title != "reborn needs you" {
		t.Fatalf("expected reborn pane to alert on %q, got %+v", n1.Note.Tag, n2.Note)
	}
}

// 6. Per-user live blocked record cap refuses new records without evicting live
// ones and isolates users on the same account.
func TestCorraldFix3_Item9_LiveRecordsNeverEvictedPerUserCapRefusesNew(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	origCap := corraldMaxBlockedPerUser
	corraldMaxBlockedPerUser = 3
	t.Cleanup(func() { corraldMaxBlockedPerUser = origCap })

	bobUID, _ := attachSecondUserOnSameAccount(t, env, "bob")
	const sock = "/tmp/herdr-test/cap.sock"

	// Fill admin's 3 live blocked slots (p1, p2, p3); bob also receives all 3.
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
		_ = waitNote(t, env.notes, 3*time.Second)
		_ = waitNote(t, env.notes, 3*time.Second)
	}
	if env.h.srv.agentsWaiting(env.uid) != 3 || env.h.srv.agentsWaiting(bobUID) != 3 {
		t.Fatalf("expected 3 waiting for both users, got admin=%d bob=%d",
			env.h.srv.agentsWaiting(env.uid), env.h.srv.agentsWaiting(bobUID))
	}

	// Bob drops one pane so bob has 2/3 while admin is still at cap 3/3.
	env.h.srv.corraldNotify.leaveBlocked(corraldAgentKey{
		userID: bobUID,
		acct:   hostAccountID{fingerprint: env.fp, username: "testuser"},
		socket: sock,
		paneID: "w1:p3",
	})

	// 4th pane (p4) enters blocked: REFUSED for admin (at cap 3/3), ACCEPTED for bob (2/3).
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
	assertNoNote(t, env.notes, 150*time.Millisecond)
	if env.h.srv.agentsWaiting(env.uid) != 3 {
		t.Fatalf("admin cap refusal must preserve 3 live records, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// p1 leaves blocked for both users: NO replacement push, both counts drop to 2.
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
	waitForAgentsWaiting(t, env.h.srv, env.uid, 2, 2*time.Second)
	waitForAgentsWaiting(t, env.h.srv, bobUID, 2, 2*time.Second)
	assertNoNote(t, env.notes, 150*time.Millisecond)

	// Now that both admin and bob are below cap (2/3), a new blocked pane (p5)
	// is accepted for both users (delivery order across users is independent,
	// including when each host has its own isolated corrald connection).
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p5",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "a-p5",
		TerminalID: "t-p5",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	got5A := waitNote(t, env.notes, 3*time.Second)
	got5B := waitNote(t, env.notes, 3*time.Second)
	got5ByUser := map[int64]capturedNote{
		got5A.UserID: got5A,
		got5B.UserID: got5B,
	}
	for _, uid := range []int64{env.uid, bobUID} {
		got, ok := got5ByUser[uid]
		if !ok || got.Note.Title != "a-p5 needs you" {
			t.Fatalf("expected p5 accepted for user %d after freeing slot, got notes %+v and %+v", uid, got5A, got5B)
		}
	}
	if env.h.srv.agentsWaiting(env.uid) != 3 || env.h.srv.agentsWaiting(bobUID) != 3 {
		t.Fatalf("expected 3 waiting for both users after p5, got admin=%d bob=%d",
			env.h.srv.agentsWaiting(env.uid), env.h.srv.agentsWaiting(bobUID))
	}
}

// 7. No pushes on disconnect, hot update, host pause, host detach, host delete,
// user gone/disabled, or BeginShutdown — all only clear in-memory state.
func TestCorraldNotify_NoPushOnDisconnectPauseDetachDeleteUserGoneShutdown(t *testing.T) {
	const sock = "/tmp/herdr-test/no-push-lifecycle.sock"

	// Subcase A: unexpected disconnect + reconnect, then hot update handoff.
	t.Run("DisconnectAndHotUpdate", func(t *testing.T) {
		env := setupCorraldNotifyEnv(t, true)
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "still-blocked",
			TerminalID: "tid-1", StateSeq: 2, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		})
		n1 := waitNote(t, env.notes, 3*time.Second)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)
		if env.h.srv.agentsWaiting(env.uid) != 1 {
			t.Fatalf("expected agentsWaiting=1 before disconnect, got %d", env.h.srv.agentsWaiting(env.uid))
		}

		for len(env.daemon.watchCh) > 0 {
			<-env.daemon.watchCh
		}
		// Drop connection -> clears in-memory state, sends NO push!
		env.daemon.closeConns()
		waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 3*time.Second)
		select {
		case <-env.daemon.watchCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for post-reconnect agent.watch")
		}
		assertNoNote(t, env.notes, 200*time.Millisecond)
		assertNoWebhook(t, env.webhooks, 50*time.Millisecond)

		// Next live blocked transition after reconnect alerts normally on the same tag.
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "still-blocked",
			TerminalID: "tid-1", StateSeq: 4, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		})
		nNext := waitNote(t, env.notes, 3*time.Second)
		if nNext.Note.Tag != n1.Note.Tag || nNext.Note.Replace || nNext.Note.Title != "still-blocked needs you" {
			t.Fatalf("expected normal live needs-you after reconnect, got %+v", nNext.Note)
		}

		// Hot update (EventDaemonReconnect) -> clears state, sends NO push!
		env.daemon.emitReconnect()
		waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 3*time.Second)
		assertNoNote(t, env.notes, 200*time.Millisecond)
	})

	// Subcase B: host Pause clears state without sending any push.
	t.Run("PauseHost", func(t *testing.T) {
		env := setupCorraldNotifyEnv(t, true)
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "pause-me",
			TerminalID: "tid-p", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		})
		_ = waitNote(t, env.notes, 3*time.Second)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)

		if err := env.h.srv.CorraldManager().Pause(context.Background(), env.uid, env.hostID, "admin"); err != nil {
			t.Fatalf("Pause failed: %v", err)
		}
		waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 2*time.Second)
		assertNoNote(t, env.notes, 200*time.Millisecond)
		assertNoWebhook(t, env.webhooks, 50*time.Millisecond)
	})

	// Subcase C: DetachHost + DeleteHost + OnUserGone clear state without sending any push.
	t.Run("DetachDeleteAndUserGone", func(t *testing.T) {
		env := setupCorraldNotifyEnv(t, true)
		bobID, _ := attachSecondUserOnSameAccount(t, env, "bob-gone")

		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "shared-stop",
			TerminalID: "tid-d", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		})
		_ = waitNote(t, env.notes, 3*time.Second)
		_ = waitNote(t, env.notes, 3*time.Second)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)

		// Detach admin's host and remove it -> NO push, admin waiting=0, bob waiting=1.
		acct := hostAccountID{fingerprint: env.fp, username: "testuser"}
		env.h.srv.CorraldManager().DetachHost(env.hostID)
		_ = env.h.store.DeleteHost(context.Background(), env.uid, env.hostID)
		env.h.srv.onCorraldHostRemoved(context.Background(), env.uid, acct)
		if env.h.srv.agentsWaiting(env.uid) != 0 || env.h.srv.agentsWaiting(bobID) != 1 {
			t.Fatalf("unexpected waiting counts after admin detach: admin=%d bob=%d",
				env.h.srv.agentsWaiting(env.uid), env.h.srv.agentsWaiting(bobID))
		}
		assertNoNote(t, env.notes, 150*time.Millisecond)
		assertNoWebhook(t, env.webhooks, 50*time.Millisecond)

		// Subsequent event on detached host is ignored for admin.
		env.h.srv.onCorraldAgentStatus([]gw.HostUserRef{{HostID: env.hostID, UserID: env.uid, Fingerprint: env.fp, SSHUser: "testuser"}}, proto.AgentStatusEventData{
			Socket: sock, PaneID: "w1:p9", Workspace: "corral", Agent: "claude", Label: "after-detach",
			TerminalID: "tid-ad", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		})
		assertNoNote(t, env.notes, 150*time.Millisecond)

		// OnUserGone for bob -> clears bob's state, sends NO push!
		env.h.auth.OnUserGone(bobID)
		if env.h.srv.agentsWaiting(bobID) != 0 {
			t.Fatalf("expected bob agentsWaiting=0 after OnUserGone, got %d", env.h.srv.agentsWaiting(bobID))
		}
		assertNoNote(t, env.notes, 150*time.Millisecond)
		assertNoWebhook(t, env.webhooks, 50*time.Millisecond)
	})

	// Subcase D: BeginShutdown clears state immediately without sending any push
	// and ignores all subsequent corrald events.
	t.Run("BeginShutdown", func(t *testing.T) {
		env := setupCorraldNotifyEnv(t, true)
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "pre-stop",
			TerminalID: "tid-sh1", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		})
		_ = waitNote(t, env.notes, 3*time.Second)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)
		if env.h.srv.agentsWaiting(env.uid) != 1 {
			t.Fatalf("expected agentsWaiting=1 before BeginShutdown, got %d", env.h.srv.agentsWaiting(env.uid))
		}

		start := time.Now()
		env.h.srv.BeginShutdown(context.Background())
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("BeginShutdown should not wait on notifications, took %v", elapsed)
		}
		if env.h.srv.agentsWaiting(env.uid) != 0 {
			t.Fatalf("expected agentsWaiting=0 after BeginShutdown, got %d", env.h.srv.agentsWaiting(env.uid))
		}
		assertNoNote(t, env.notes, 200*time.Millisecond)
		assertNoWebhook(t, env.webhooks, 50*time.Millisecond)

		// Post-shutdown corrald events are completely ignored.
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "post-stop",
			TerminalID: "tid-sh2", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		})
		assertNoNote(t, env.notes, 150*time.Millisecond)
		if env.h.srv.agentsWaiting(env.uid) != 0 {
			t.Fatalf("expected agentsWaiting=0 after post-shutdown event, got %d", env.h.srv.agentsWaiting(env.uid))
		}
	})
}

// 8. Notification preferences parity with the terminal session path:
//   - notifyNeeds=false suppresses corrald blocked alerts (even with active
//     webhook/push) and drops background watch demand; re-enabling restores both.
//   - No notification channels (no webhook, no push subscription) suppresses
//     alerts and unsubscribes agent.watch; Web Push alone enables delivery.
//   - Disabled user suppresses alerts.
//   - Looking at the agent (socket+pane scoped) suppresses alerts for that pane
//     only without affecting other sockets.
//   - Shared canSendNeedsAlert/allowsNeeds enforces notifyNeeds & notifySubagents.
func TestCorraldNotify_UserNotificationPreferencesAndChannels(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sockA = "/tmp/herdr-test/pref-a.sock"
	const sockB = "/tmp/herdr-test/pref-b.sock"

	seq := 0
	patchPrefs := func(set map[string]any) {
		t.Helper()
		seq++
		mustStatus(t, env.admin.do("PATCH", "/api/me/settings", map[string]any{
			"user":   env.uid,
			"writer": "corrald-pref-test",
			"seq":    seq,
			"set":    set,
		}), http.StatusOK, "patch settings")
	}

	// (a) notifyNeeds=false suppresses corrald alerts AND unsubscribes background watch,
	// even while the user still has an active webhook configured.
	for len(env.daemon.unwatchCh) > 0 {
		<-env.daemon.unwatchCh
	}
	patchPrefs(map[string]any{"notifyNeeds": false})

	// Even before unwatch completes (or via direct delivery), blocked MUST NOT push.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sockA, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "needs-off",
		TerminalID: "t-pref-1", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
	assertNoWebhook(t, env.webhooks, 50*time.Millisecond)
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 when notifyNeeds=false, got %d", env.h.srv.agentsWaiting(env.uid))
	}
	select {
	case <-env.daemon.unwatchCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected agent.unwatch when notifyNeeds=false drops background notify demand")
	}

	// Re-enabling notifyNeeds=true re-subscribes agent.watch and delivers next blocked event.
	for len(env.daemon.watchCh) > 0 {
		<-env.daemon.watchCh
	}
	patchPrefs(map[string]any{"notifyNeeds": true})
	select {
	case <-env.daemon.watchCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected agent.watch re-subscribed after notifyNeeds=true")
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sockA, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "needs-on",
		TerminalID: "t-pref-1", StateSeq: 2, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	nOn := waitNote(t, env.notes, 3*time.Second)
	if nOn.Note.Title != "needs-on needs you" {
		t.Fatalf("expected alert after re-enabling notifyNeeds, got %+v", nOn.Note)
	}
	_ = waitWebhook(t, env.webhooks, 3*time.Second)

	// (b) Looking-at-it suppression: scoped by (account, socket, pane).
	acct := hostAccountID{fingerprint: env.fp, username: "testuser"}
	env.h.srv.corraldNotify.noteHerdrWatcherStopped("closed-sess-a", env.uid, acct, sockA, nil)
	env.h.srv.looks.note("closed-sess-a", "w1:p2", "look-a")

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sockA, PaneID: "w1:p2", Workspace: "ws-a", Agent: "claude", Label: "looked-a",
		TerminalID: "t-look-a", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)

	// Same pane ID on sockB is NOT looked at -> MUST alert.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sockB, PaneID: "w1:p2", Workspace: "ws-b", Agent: "claude", Label: "unlooked-b",
		TerminalID: "t-look-b", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	gotB := waitNote(t, env.notes, 3*time.Second)
	if gotB.Note.Title != "unlooked-b needs you" {
		t.Fatalf("expected alert on unlooked socket B, got %+v", gotB.Note)
	}
	_ = waitWebhook(t, env.webhooks, 3*time.Second)
	env.h.srv.looks.end("closed-sess-a", "w1:p2", "look-a")

	// (c) No notification channels (webhook cleared, no Web Push subscriptions):
	// suppresses alerts and unsubscribes agent.watch.
	for len(env.daemon.unwatchCh) > 0 {
		<-env.daemon.unwatchCh
	}
	patchPrefs(map[string]any{"webhook": ""})
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sockA, PaneID: "w1:p3", Workspace: "corral", Agent: "claude", Label: "no-channel",
		TerminalID: "t-nc", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
	select {
	case <-env.daemon.unwatchCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected agent.unwatch after clearing all notification channels")
	}

	// (d) Web Push subscription alone (without webhook) enables corrald alerts,
	// and notifyNeeds=false still suppresses it even with Web Push subscribed.
	for len(env.daemon.watchCh) > 0 {
		<-env.daemon.watchCh
	}
	mustStatus(t, env.admin.do("POST", "/api/push/subscriptions", map[string]any{
		"endpoint": "https://fcm.googleapis.com/fcm/send/corrald-test-device",
		"keys":     map[string]string{"p256dh": "p256dh-test", "auth": "auth-test"},
	}), http.StatusOK, "subscribe push")
	select {
	case <-env.daemon.watchCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected agent.watch re-subscribed after Web Push subscribe")
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sockA, PaneID: "w1:p4", Workspace: "corral", Agent: "claude", Label: "push-only",
		TerminalID: "t-po", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	nPush := waitNote(t, env.notes, 3*time.Second)
	if nPush.Note.Title != "push-only needs you" {
		t.Fatalf("expected alert with Web Push subscription alone, got %+v", nPush.Note)
	}

	// With Web Push still subscribed, setting notifyNeeds=false MUST suppress.
	patchPrefs(map[string]any{"notifyNeeds": false})
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sockA, PaneID: "w1:p5", Workspace: "corral", Agent: "claude", Label: "push-needs-off",
		TerminalID: "t-pno", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
	patchPrefs(map[string]any{"notifyNeeds": true})

	// (e) Disabled user MUST NOT receive corrald alerts.
	if err := env.h.store.SetDisabled(context.Background(), env.uid, true); err != nil {
		t.Fatal(err)
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sockA, PaneID: "w1:p6", Workspace: "corral", Agent: "claude", Label: "disabled-user",
		TerminalID: "t-du", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
	_ = env.h.store.SetDisabled(context.Background(), env.uid, false)

	// (f) Shared predicate canSendNeedsAlert enforces notifySubagents="off" for subagents
	// while still allowing top-level agents, matching terminal session rules.
	patchPrefs(map[string]any{"notifySubagents": "off"})
	if _, ok := env.h.srv.canSendNeedsAlert(env.uid, true, false); ok {
		t.Fatal("canSendNeedsAlert must reject subagent when notifySubagents=off")
	}
	if _, ok := env.h.srv.canSendNeedsAlert(env.uid, false, false); !ok {
		t.Fatal("canSendNeedsAlert must allow top-level agent when notifyNeeds=true and notifySubagents=off")
	}
	if _, ok := env.h.srv.canSendNeedsAlert(env.uid, false, true); ok {
		t.Fatal("canSendNeedsAlert must reject when agent is actively watched")
	}
}

// 9. Per-user isolation and independent sockets (same pane ID on two sockets,
// and two Corral users on the same remote account).
func TestCorraldNotify_TwoUsersAndIndependentSocketsIsolated(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sockA = "/tmp/herdr-test/shared-a.sock"
	const sockB = "/tmp/herdr-test/shared-b.sock"

	bobUID, _ := attachSecondUserOnSameAccount(t, env, "bob")

	// Same pane ID on sockA -> both users get distinct tags.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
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

	// Same pane ID on sockB -> distinct tag from sockA for admin.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockB,
		PaneID:     "w1:p1",
		Workspace:  "proj-b",
		Agent:      "claude",
		Label:      "beta",
		TerminalID: "t-iso-b",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	m1 := waitNote(t, env.notes, 3*time.Second)
	m2 := waitNote(t, env.notes, 3*time.Second)
	var adminTagA, adminTagB string
	if nA.UserID == env.uid {
		adminTagA = nA.Note.Tag
	} else {
		adminTagA = nB.Note.Tag
	}
	if m1.UserID == env.uid {
		adminTagB = m1.Note.Tag
	} else {
		adminTagB = m2.Note.Tag
	}
	if adminTagA == adminTagB {
		t.Fatalf("expected distinct tags for two sockets with same pane id, both got %q", adminTagA)
	}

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
	if got := env.h.srv.agentsWaiting(env.uid); got != 2 {
		t.Fatalf("expected agentsWaiting=2 (other host's same socket path must not mask env.hostID), got %d", got)
	}

	// Admin dropUser -> bob's state remains intact, NO push sent!
	env.h.srv.corraldNotify.dropUser(env.uid)
	if env.h.srv.agentsWaiting(env.uid) != 0 || env.h.srv.agentsWaiting(bobUID) != 2 {
		t.Fatalf("dropUser(admin) must not affect bob: admin=%d bob=%d",
			env.h.srv.agentsWaiting(env.uid), env.h.srv.agentsWaiting(bobUID))
	}
	assertNoNote(t, env.notes, 150*time.Millisecond)

	// Leaving blocked on sockA clears bob's record without sending any push.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "shared-pane",
		TerminalID: "t-iso",
		StateSeq:   2,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusWorking,
	})
	waitForAgentsWaiting(t, env.h.srv, bobUID, 1, 2*time.Second)
	assertNoNote(t, env.notes, 150*time.Millisecond)
}

// 10. Hosts WITHOUT corrald must behave identically to main,
// covering non-corrald terminal session notification scenarios.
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
	env.h.srv.CorraldManager().OnHostConnected(context.Background(), env.uid, env.hostID, "admin", env.fp, "testuser", env.sshCl)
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

	// Two terminal sessions A and B watch the same pane; A closes mid-read -> B still sends.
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
	if wh2.Title != "Needs you: two-sess" || wh2.URL != agentAddressForSession(sessB, "w1:p2") {
		t.Fatalf("expected live session B to deliver alert, got %+v", wh2)
	}

	// Ending session B consumes its waitAlerts.sent entry on legacy tag.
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
		t.Fatalf("expected endSessionAlerts to consume waitAlerts.sent[%q]", wantTagB)
	}

	// blocked->done with bgRunning then bg.setBack replay delivers "Done".
	env.h.srv.doneSettleDelay = 20 * time.Millisecond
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
	// Upgraded waiting -> done notification now also delivers to webhooks (Alma1 Round 3 #2).
	whUp := waitWebhook(t, env.webhooks, 3*time.Second)
	if whUp.Title != "Done: bg-legacy" || !strings.Contains(whUp.Body, "Background tasks still running") {
		t.Fatalf("expected upgraded done webhook on blocked->done, got %+v", whUp)
	}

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
	if whFin.Title != "Done: bg-legacy (#2)" || !strings.Contains(whFin.Body, "Subagents completed.") {
		t.Fatalf("expected finished alert (#2) on bg.setBack replay, got %+v", whFin)
	}

	// Old herdr across fresh sessions delivers working -> blocked.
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
	if wh6B.Title != "Needs you: old-herdr" || wh6B.URL != agentAddressForSession(sess6B, "w1:p6") {
		t.Fatalf("fresh session 6B working->blocked must not be swallowed, got %+v", wh6B)
	}

	// Terminal waitAlerts preserves >24h sent alerts.
	var wa waitAlerts
	oldTag := waitTagPrefix("0123456789abcdef") + "w1-p7"
	wOld := wa.begin(oldTag)
	wa.send(&waitAlert{tag: oldTag, wait: wOld, user: env.uid, session: "0123456789abcdef"}, func() bool { return true })
	wa.mu.Lock()
	wa.sent[oldTag].at = time.Now().Add(-25 * time.Hour)
	wa.mu.Unlock()
	wa.begin(waitTagPrefix("fedcba9876543210") + "w1-p8")
	if got := wa.end(oldTag); got == nil {
		t.Fatal("terminal waitAlerts must not drop >24h sent alerts during unrelated begin()")
	}
}

// 11. Atomic generation-checked cleanup never deletes a newer generation's
// blocked record, and concurrent enterBlocked/leaveBlocked/clearAccount remain consistent.
func TestCorraldNotify_AtomicSeqCheckedCleanupNeverDeletesNewerGeneration(t *testing.T) {
	var cn corraldNotifier
	acct := hostAccountID{fingerprint: "SHA256:gen-fp", username: "dev"}
	key := corraldAgentKey{userID: 7, acct: acct, socket: "/tmp/h.sock", paneID: "w1:p1"}

	// Generation 1 entered.
	seq1, prev1, res1, _ := cn.enterBlocked(key, "tid-1", 1)
	if res1 != enterBlockedOK || seq1 == 0 || prev1 != 0 {
		t.Fatalf("enterBlocked gen1 failed: seq=%d prev=%d res=%v", seq1, prev1, res1)
	}
	// Replay of same (TerminalID, StateSeq) while still blocked is refused.
	if _, _, dupRes, _ := cn.enterBlocked(key, "tid-1", 1); dupRes != enterBlockedDuplicate {
		t.Fatalf("expected duplicate for same (tid, stateSeq), got %v", dupRes)
	}
	// Strictly higher StateSeq starts a new wait round in-place without double-counting,
	// returning the superseded round's token in prevSeq.
	seq1b, prev1b, res1b, _ := cn.enterBlocked(key, "tid-1", 2)
	if res1b != enterBlockedOK || seq1b <= seq1 || prev1b != seq1 {
		t.Fatalf("expected higher stateSeq to start new round: seq1=%d seq1b=%d prev1b=%d res=%v", seq1, seq1b, prev1b, res1b)
	}
	if got := cn.countWaiting(7, nil); got != 1 {
		t.Fatalf("expected countWaiting=1 after in-place round update, got %d", got)
	}

	// Leave blocked, then enter generation 2.
	if leftSeq, ok := cn.leaveBlocked(key); !ok || leftSeq != seq1b {
		t.Fatalf("leaveBlocked returned (%d, %v), want (%d, true)", leftSeq, ok, seq1b)
	}
	seq2, prev2, res2, _ := cn.enterBlocked(key, "tid-1", 3)
	if res2 != enterBlockedOK || seq2 <= seq1b || prev2 != 0 {
		t.Fatalf("enterBlocked gen2 failed: seq1b=%d seq2=%d prev2=%d res=%v", seq1b, seq2, prev2, res2)
	}

	// Stale generation-1 cleanup must be a no-op and leave generation 2 intact.
	if cn.clearIfSeq(key, seq1) {
		t.Fatal("clearIfSeq(seq1) must NOT clear newer generation seq2")
	}
	if !cn.isBlockedSeq(key, seq2) {
		t.Fatal("generation 2 blocked state was corrupted by stale clearIfSeq(seq1)")
	}
	if got := cn.countWaiting(7, nil); got != 1 {
		t.Fatalf("expected countWaiting=1, got %d", got)
	}

	// Concurrent enterBlocked / leaveBlocked / clearAccount must stay race-free and keep userCounts accurate.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := int64(4); i < 100; i++ {
			cn.enterBlocked(key, "tid-1", i)
			cn.leaveBlocked(key)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			cn.clearAccount(7, acct)
		}
	}()
	wg.Wait()
	cn.clearAccount(7, acct)
	if got := cn.countWaiting(7, nil); got != 0 {
		t.Fatalf("expected countWaiting=0 after final clearAccount, got %d", got)
	}
}

// 12. Review-j #1 [P1]: higher StateSeq or new TerminalID while already
// blocked represents a new wait round (e.g. blocked->working->blocked coalesced
// between snapshots or transient read failure recovery) and MUST alert again on
// the same tag, whereas same/lower StateSeq or empty identity replays MUST be
// suppressed.
func TestCorraldNotify_ReviewJ1_NewBlockedRoundByStateSeqVsReplay(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	origCap := corraldMaxBlockedPerUser
	corraldMaxBlockedPerUser = 1
	t.Cleanup(func() { corraldMaxBlockedPerUser = origCap })

	const sock = "/tmp/herdr-test/review-j1.sock"

	// Initial wait round at (term-r1, seq=2) -> alerts once and occupies the 1/1 slot.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "alpha",
		TerminalID: "term-r1",
		StateSeq:   2,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	n1 := waitNote(t, env.notes, 3*time.Second)
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Replays/duplicates of the same blocked state MUST NOT send again:
	// same StateSeq, lower/out-of-order StateSeq, and empty TerminalID/StateSeq.
	for _, ev := range []proto.AgentStatusEventData{
		{
			Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "alpha",
			TerminalID: "term-r1", StateSeq: 2, From: herdr.StatusBlocked, To: herdr.StatusBlocked,
		},
		{
			Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "alpha",
			TerminalID: "term-r1", StateSeq: 1, From: herdr.StatusBlocked, To: herdr.StatusBlocked,
		},
		{
			Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "alpha",
			From: herdr.StatusBlocked, To: herdr.StatusBlocked,
		},
	} {
		env.daemon.emitStatus(ev)
	}
	assertNoNote(t, env.notes, 180*time.Millisecond)

	// Coalesced blocked->working->blocked between snapshots (or after transient read
	// failure) reports From=blocked, To=blocked with strictly higher StateSeq=5:
	// MUST alert again on the SAME tag, even while at per-user cap (1/1), without
	// double-counting agentsWaiting.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "alpha",
		TerminalID: "term-r1",
		StateSeq:   5,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusBlocked,
	})
	n2 := waitNote(t, env.notes, 3*time.Second)
	if n2.Note.Tag != n1.Note.Tag || n2.Note.Replace || n2.Note.Title != "alpha needs you" {
		t.Fatalf("expected new round alert on tag %q, got %+v", n1.Note.Tag, n2.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1 after updating existing blocked slot, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Replaying seq=5 MUST be suppressed.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "alpha",
		TerminalID: "term-r1",
		StateSeq:   5,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 150*time.Millisecond)

	// In-place terminal replacement (different TerminalID, lower StateSeq=1, no gone)
	// MUST also be treated as a new round on the same tag.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "alpha-new",
		TerminalID: "term-r2",
		StateSeq:   1,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusBlocked,
	})
	n3 := waitNote(t, env.notes, 3*time.Second)
	if n3.Note.Tag != n1.Note.Tag || n3.Note.Title != "alpha-new needs you" {
		t.Fatalf("expected new-terminal round alert on tag %q, got %+v", n1.Note.Tag, n3.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1 after terminal replacement, got %d", env.h.srv.agentsWaiting(env.uid))
	}
}

// 13. Review-j #2 [P2]: disabling notifyNeeds (causing agent.watch unsubscribe)
// clears all in-memory corrald records for that user without sending any push,
// so re-enabling does not misidentify a fresh wait as the old one, vanished
// panes cannot leak quota, and other users on the same account stay intact.
func TestCorraldNotify_ReviewJ2_DisableNotifyNeedsClearsUserState(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	origCap := corraldMaxBlockedPerUser
	corraldMaxBlockedPerUser = 1
	t.Cleanup(func() { corraldMaxBlockedPerUser = origCap })

	const sock = "/tmp/herdr-test/review-j2.sock"
	patchNeeds := func(seq int, enabled bool) {
		t.Helper()
		mustStatus(t, env.admin.do("PATCH", "/api/me/settings", map[string]any{
			"user":   env.uid,
			"writer": "corrald-j2-test",
			"seq":    seq,
			"set":    map[string]any{"notifyNeeds": enabled},
		}), http.StatusOK, "patch notifyNeeds")
	}

	// Pane enters blocked and fills admin's 1/1 quota.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "p1",
		TerminalID: "term-j2",
		StateSeq:   2,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	_ = waitNote(t, env.notes, 3*time.Second)
	_ = waitWebhook(t, env.webhooks, 3*time.Second)
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1 before disabling notifyNeeds, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Disable notifyNeeds -> clears admin's in-memory records immediately without
	// sending any push, and triggers agent.unwatch.
	for len(env.daemon.unwatchCh) > 0 {
		<-env.daemon.unwatchCh
	}
	patchNeeds(1, false)
	select {
	case <-env.daemon.unwatchCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected agent.unwatch after disabling notifyNeeds")
	}
	if got := env.h.srv.agentsWaiting(env.uid); got != 0 {
		t.Fatalf("expected agentsWaiting=0 after disabling notifyNeeds, got %d", got)
	}
	assertNoNote(t, env.notes, 150*time.Millisecond)
	assertNoWebhook(t, env.webhooks, 50*time.Millisecond)

	// Re-enable notifyNeeds -> agent.watch resubscribes.
	for len(env.daemon.watchCh) > 0 {
		<-env.daemon.watchCh
	}
	patchNeeds(2, true)
	select {
	case <-env.daemon.watchCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected agent.watch after re-enabling notifyNeeds")
	}

	// Suppose w1:p1 recovered while unsubscribed (gateway never saw working), and
	// later enters a fresh wait (even with the same seq=2 or higher seq=4), AND
	// a new pane w1:p2 can use the freed quota slot without cap refusal.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "p1-again",
		TerminalID: "term-j2",
		StateSeq:   2,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	got := waitNote(t, env.notes, 3*time.Second)
	if got.Note.Title != "p1-again needs you" {
		t.Fatalf("expected first alert after off/on to deliver, got %+v", got.Note)
	}

	// Verify isolation: disabling admin's notifyNeeds does NOT clear bob's state.
	bobUID, _ := attachSecondUserOnSameAccount(t, env, "bob-j2")
	corraldMaxBlockedPerUser = 4
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p2",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "shared-p2",
		TerminalID: "term-j2-b",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	_ = waitNote(t, env.notes, 3*time.Second)
	_ = waitNote(t, env.notes, 3*time.Second)
	if env.h.srv.agentsWaiting(env.uid) != 2 || env.h.srv.agentsWaiting(bobUID) != 1 {
		t.Fatalf("unexpected counts before admin off: admin=%d bob=%d",
			env.h.srv.agentsWaiting(env.uid), env.h.srv.agentsWaiting(bobUID))
	}
	patchNeeds(3, false)
	if env.h.srv.agentsWaiting(env.uid) != 0 || env.h.srv.agentsWaiting(bobUID) != 1 {
		t.Fatalf("disabling admin notifyNeeds must clear only admin: admin=%d bob=%d",
			env.h.srv.agentsWaiting(env.uid), env.h.srv.agentsWaiting(bobUID))
	}
}

// 14. Review-j #3 [P2]: corrald resolves subagent status from persisted
// agent_lineage (the same store source as the terminal path, zero remote RPCs),
// suppressing confirmed subagents when notifySubagents="off" and propagating
// Note.Subagent=true when allowed.
func TestCorraldNotify_ReviewJ3_SubagentLineageHonorsNotifySubagentsOff(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sock = "/tmp/herdr-test/review-j3.sock"

	h, err := env.h.store.Host(context.Background(), env.uid, env.hostID)
	if err != nil {
		t.Fatal(err)
	}
	srvKey := herdrServerKey(h, sock)

	// Persist confirmed parent->child relation for w1:p2 (term-child).
	if _, err := env.h.store.UpsertAgentLineage(context.Background(), store.AgentLineage{
		OwnerID:      env.uid,
		HostID:       env.hostID,
		Server:       srvKey,
		ChildPane:    "w1:p2",
		ChildTermID:  "term-child",
		ParentPane:   "w1:p1",
		ParentTermID: "term-parent",
		Source:       store.LineageManual,
		State:        store.LineageConfirmed,
	}); err != nil {
		t.Fatal(err)
	}
	// Persist a rejected tombstone for w1:p3 (term-rej): NOT a subagent.
	if err := env.h.store.RejectAgentLineage(context.Background(), env.uid, env.hostID, srvKey, "w1:p3", "term-rej", "", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}

	patchSub := func(seq int, mode string) {
		t.Helper()
		mustStatus(t, env.admin.do("PATCH", "/api/me/settings", map[string]any{
			"user":   env.uid,
			"writer": "corrald-j3-test",
			"seq":    seq,
			"set":    map[string]any{"notifySubagents": mode},
		}), http.StatusOK, "patch notifySubagents")
	}

	patchSub(1, "off")

	liveWithParent := []proto.AgentLivePane{
		{PaneID: "w1:p1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "term-parent"},
		{PaneID: "w1:p2", Agent: "claude", AgentStatus: herdr.StatusBlocked, TerminalID: "term-child"},
	}

	// Confirmed subagent w1:p2 (same TerminalID, live parent w1:p1) MUST be suppressed when notifySubagents=off.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "sub-worker",
		TerminalID: "term-child", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		LivePanes: liveWithParent,
	})
	assertNoNote(t, env.notes, 180*time.Millisecond)
	if got := env.h.srv.agentsWaiting(env.uid); got != 0 {
		t.Fatalf("suppressed subagent must not record blocked state, got agentsWaiting=%d", got)
	}

	// A different terminal reusing w1:p2 (different TerminalID) is NOT that subagent -> MUST alert.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "reused-top",
		TerminalID: "term-unrelated", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		LivePanes: []proto.AgentLivePane{
			{PaneID: "w1:p1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "term-parent"},
			{PaneID: "w1:p2", Agent: "claude", AgentStatus: herdr.StatusBlocked, TerminalID: "term-unrelated"},
		},
	})
	nReused := waitNote(t, env.notes, 3*time.Second)
	if nReused.Note.Title != "reused-top needs you" || nReused.Note.Subagent {
		t.Fatalf("expected top-level alert for unrelated occupant on w1:p2, got %+v", nReused.Note)
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "reused-top",
		TerminalID: "term-unrelated", StateSeq: 2, From: herdr.StatusBlocked, To: herdr.StatusWorking,
	})
	waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 2*time.Second)

	// Rejected lineage w1:p3 -> NOT a subagent -> MUST alert.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p3", Workspace: "corral", Agent: "claude", Label: "unlinked-p3",
		TerminalID: "term-rej", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		LivePanes: []proto.AgentLivePane{
			{PaneID: "w1:p1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "term-parent"},
			{PaneID: "w1:p3", Agent: "claude", AgentStatus: herdr.StatusBlocked, TerminalID: "term-rej"},
		},
	})
	nRej := waitNote(t, env.notes, 3*time.Second)
	if nRej.Note.Title != "unlinked-p3 needs you" || nRej.Note.Subagent {
		t.Fatalf("expected top-level alert for rejected lineage pane, got %+v", nRej.Note)
	}

	// Top-level pane w1:p1 (no lineage row) -> MUST alert.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p1", Workspace: "corral", Agent: "claude", Label: "parent-p1",
		TerminalID: "term-parent", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		LivePanes: []proto.AgentLivePane{
			{PaneID: "w1:p1", Agent: "claude", AgentStatus: herdr.StatusBlocked, TerminalID: "term-parent"},
		},
	})
	nTop := waitNote(t, env.notes, 3*time.Second)
	if nTop.Note.Title != "parent-p1 needs you" || nTop.Note.Subagent {
		t.Fatalf("expected top-level alert for parent pane, got %+v", nTop.Note)
	}

	// Re-enable notifySubagents="needs" -> confirmed subagent w1:p2 (with live parent) MUST alert with Subagent=true.
	patchSub(2, "needs")
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "sub-worker",
		TerminalID: "term-child", StateSeq: 2, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		LivePanes: liveWithParent,
	})
	nSub := waitNote(t, env.notes, 3*time.Second)
	if nSub.Note.Title != "sub-worker needs you" || !nSub.Note.Subagent {
		t.Fatalf("expected subagent alert with Subagent=true, got %+v", nSub.Note)
	}
}

// 15. Review-j #4 [P2]: rate-limited corrald alerts held in SummaryNeeds MUST
// be cancelled (without sending any push) when the pane leaves blocked, goes
// gone, or the host/user/server disconnects, pauses, detaches, unsubscribes,
// or shuts down.
func TestCorraldNotify_ReviewJ4_CancelRateLimitedSummaryOnLifecycleClear(t *testing.T) {
	const sock = "/tmp/herdr-test/review-j4.sock"

	setupRateLimited := func(t *testing.T, rateWindow time.Duration) *corraldNotifyEnv {
		t.Helper()
		env := setupCorraldNotifyEnv(t, true)
		env.h.srv.notifier.Stop()
		n, err := notify.New(context.Background(), env.h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
			LoginValid:      env.h.auth.LoginValid,
			WebhookPrefixes: []string{env.hookBase + "/"},
			RateMax:         1,
			RateWindow:      rateWindow,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(n.Stop)
		n.SetBadges(env.h.srv.agentsWaiting)
		n.SetSummaryFilter(env.h.srv.allowSummaryItem)
		env.h.srv.notifier = n
		return env
	}

	emit := func(env *corraldNotifyEnv, pane string, seq int64, from, to string) {
		env.h.srv.onCorraldAgentStatus([]gw.HostUserRef{{
			HostID: env.hostID, UserID: env.uid, Fingerprint: env.fp, SSHUser: "testuser",
		}}, proto.AgentStatusEventData{
			Socket: sock, PaneID: pane, Workspace: "corral", Agent: "claude", Label: pane,
			TerminalID: "term-" + pane, StateSeq: seq, From: from, To: to,
		})
	}

	t.Run("LeaveAndGoneCancelHeld", func(t *testing.T) {
		env := setupRateLimited(t, 250*time.Millisecond)
		emit(env, "w1:p1", 1, herdr.StatusWorking, herdr.StatusBlocked)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)

		// p2 and p3 are rate-limited into SummaryNeeds.
		emit(env, "w1:p2", 1, herdr.StatusWorking, herdr.StatusBlocked)
		emit(env, "w1:p3", 1, herdr.StatusWorking, herdr.StatusBlocked)

		// p2 leaves blocked; p3 goes gone -> both cancelled from held summary, no push.
		emit(env, "w1:p2", 2, herdr.StatusBlocked, herdr.StatusWorking)
		emit(env, "w1:p3", 1, herdr.StatusBlocked, "gone")
		assertNoWebhook(t, env.webhooks, 450*time.Millisecond)
	})

	t.Run("LeaveOneKeepsOtherInSummary", func(t *testing.T) {
		env := setupRateLimited(t, 250*time.Millisecond)
		emit(env, "w1:p1", 1, herdr.StatusWorking, herdr.StatusBlocked)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)

		emit(env, "w1:p2", 1, herdr.StatusWorking, herdr.StatusBlocked)
		emit(env, "w1:p3", 1, herdr.StatusWorking, herdr.StatusBlocked)
		emit(env, "w1:p2", 2, herdr.StatusBlocked, herdr.StatusWorking)

		wh := waitWebhook(t, env.webhooks, 3*time.Second)
		if !strings.Contains(wh.Title, "w1:p3") || strings.Contains(wh.Title, "w1:p2") {
			t.Fatalf("summary must contain only still-blocked w1:p3, got %+v", wh)
		}
	})

	t.Run("DisconnectCancelsHeld", func(t *testing.T) {
		env := setupRateLimited(t, 250*time.Millisecond)
		emit(env, "w1:p1", 1, herdr.StatusWorking, herdr.StatusBlocked)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)

		emit(env, "w1:p2", 1, herdr.StatusWorking, herdr.StatusBlocked)
		env.daemon.closeConns()
		waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 2*time.Second)
		assertNoWebhook(t, env.webhooks, 450*time.Millisecond)
	})

	t.Run("PauseCancelsHeld", func(t *testing.T) {
		env := setupRateLimited(t, 250*time.Millisecond)
		emit(env, "w1:p1", 1, herdr.StatusWorking, herdr.StatusBlocked)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)

		emit(env, "w1:p2", 1, herdr.StatusWorking, herdr.StatusBlocked)
		if err := env.h.srv.CorraldManager().Pause(context.Background(), env.uid, env.hostID, "admin"); err != nil {
			t.Fatalf("Pause failed: %v", err)
		}
		waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 2*time.Second)
		assertNoWebhook(t, env.webhooks, 450*time.Millisecond)
	})

	t.Run("DetachCancelsHeld", func(t *testing.T) {
		env := setupRateLimited(t, 250*time.Millisecond)
		emit(env, "w1:p1", 1, herdr.StatusWorking, herdr.StatusBlocked)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)

		emit(env, "w1:p2", 1, herdr.StatusWorking, herdr.StatusBlocked)
		env.h.srv.CorraldManager().DetachHost(env.hostID)
		waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 2*time.Second)
		assertNoWebhook(t, env.webhooks, 450*time.Millisecond)
	})

	t.Run("BeginShutdownCancelsHeld", func(t *testing.T) {
		env := setupRateLimited(t, 250*time.Millisecond)
		emit(env, "w1:p1", 1, herdr.StatusWorking, herdr.StatusBlocked)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)

		emit(env, "w1:p2", 1, herdr.StatusWorking, herdr.StatusBlocked)
		env.h.srv.BeginShutdown(context.Background())
		assertNoWebhook(t, env.webhooks, 450*time.Millisecond)
	})
}

// 16. Review-k #1: a new blocked round (higher StateSeq) superseding a
// rate-limited earlier round on the same tag MUST cancel the earlier round's
// held summary item before sending the new alert — even while flushHeld is
// currently running summaryFilter outside Notifier.mu.
func TestCorraldNotify_ReviewK1_NewRoundCancelsStaleHeldSummary(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	env.h.srv.notifier.Stop()
	n, err := notify.New(context.Background(), env.h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		LoginValid:      env.h.auth.LoginValid,
		WebhookPrefixes: []string{env.hookBase + "/"},
		RateMax:         1,
		RateWindow:      100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	n.SetBadges(env.h.srv.agentsWaiting)
	env.h.srv.notifier = n

	inFilter := make(chan struct{}, 1)
	releaseFilter := make(chan struct{})
	n.SetSummaryFilter(func(uid int64, it notify.SummaryItem) bool {
		if uid == env.uid && strings.Contains(it.NameEn, "old-round") {
			select {
			case inFilter <- struct{}{}:
			default:
			}
			<-releaseFilter
		}
		return env.h.srv.allowSummaryItem(uid, it)
	})

	const sock = "/tmp/herdr-test/review-k1.sock"
	emit := func(pane, label string, seq int64) {
		env.h.srv.onCorraldAgentStatus([]gw.HostUserRef{{
			HostID: env.hostID, UserID: env.uid, Fingerprint: env.fp, SSHUser: "testuser",
		}}, proto.AgentStatusEventData{
			Socket: sock, PaneID: pane, Workspace: "corral", Agent: "claude", Label: label,
			TerminalID: "term-" + pane, StateSeq: seq, From: herdr.StatusBlocked, To: herdr.StatusBlocked,
		})
	}

	// Primer consumes RateMax=1.
	emit("w1:p1", "primer", 2)
	_ = waitWebhook(t, env.webhooks, 3*time.Second)

	// Old round is rate-limited into held summary.
	emit("w1:p2", "old-round", 2)
	select {
	case <-inFilter:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for flushHeld to enter summaryFilter")
	}

	// Rate window has elapsed while flushHeld is in summaryFilter: new round
	// with higher StateSeq supersedes old round and sends immediately.
	emit("w1:p2", "new-round", 5)
	newNote := waitWebhook(t, env.webhooks, 3*time.Second)
	if !strings.Contains(newNote.Title, "new-round") {
		close(releaseFilter)
		t.Fatalf("expected immediate new-round alert, got %+v", newNote)
	}

	// Releasing flushHeld MUST NOT deliver a stale summary containing old-round.
	close(releaseFilter)
	assertNoWebhook(t, env.webhooks, 300*time.Millisecond)
}

// 17. Review-k #2: a concurrent cleanup (dropUser / clearAccount / leaveBlocked)
// that clears blocked records before calling CancelHeldRefs MUST NOT cancel a
// newer wait round that concurrently registered and entered the held summary on
// the same deterministic tag.
func TestCorraldNotify_ReviewK2_CleanupDoesNotCancelConcurrentNewRound(t *testing.T) {
	const sock = "/tmp/herdr-test/review-k2.sock"

	runCase := func(t *testing.T, clearOnly func(env *corraldNotifyEnv) []notify.HeldRef) {
		t.Helper()
		env := setupCorraldNotifyEnv(t, true)
		env.h.srv.notifier.Stop()
		n, err := notify.New(context.Background(), env.h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
			LoginValid:      env.h.auth.LoginValid,
			WebhookPrefixes: []string{env.hookBase + "/"},
			RateMax:         1,
			RateWindow:      250 * time.Millisecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(n.Stop)
		n.SetBadges(env.h.srv.agentsWaiting)
		n.SetSummaryFilter(env.h.srv.allowSummaryItem)
		env.h.srv.notifier = n

		emit := func(pane, label string, seq int64) {
			env.h.srv.onCorraldAgentStatus([]gw.HostUserRef{{
				HostID: env.hostID, UserID: env.uid, Fingerprint: env.fp, SSHUser: "testuser",
			}}, proto.AgentStatusEventData{
				Socket: sock, PaneID: pane, Workspace: "corral", Agent: "claude", Label: label,
				TerminalID: "term-" + pane, StateSeq: seq, From: herdr.StatusBlocked, To: herdr.StatusBlocked,
			})
		}

		// Primer consumes RateMax=1.
		emit("w1:p1", "primer", 2)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)

		// Old round is rate-limited into held summary.
		emit("w1:p2", "old-round", 2)

		// Interleave cleanup at its unlock boundary before CancelHeldRefs:
		// a concurrent new round enters blocked and gets held under the same
		// tag before the old cleanup cancels held items.
		cleared := clearOnly(env)
		if len(cleared) == 0 {
			t.Fatal("expected cleanup to return cleared HeldRefs")
		}
		emit("w1:p2", "new-round", 5)
		env.h.srv.cancelCorraldHeldSummaries(env.uid, cleared...)

		// The new round's held summary MUST still flush (never dropped by old cleanup).
		wh := waitWebhook(t, env.webhooks, 3*time.Second)
		if !strings.Contains(wh.Title, "new-round") || strings.Contains(wh.Title, "old-round") {
			t.Fatalf("expected new-round summary to flush intact, got %+v", wh)
		}
	}

	t.Run("DropUser", func(t *testing.T) {
		runCase(t, func(env *corraldNotifyEnv) []notify.HeldRef {
			return env.h.srv.corraldNotify.dropUser(env.uid)
		})
	})
	t.Run("ClearAccount", func(t *testing.T) {
		runCase(t, func(env *corraldNotifyEnv) []notify.HeldRef {
			return env.h.srv.corraldNotify.clearAccount(env.uid, hostAccountID{fingerprint: env.fp, username: "testuser"})
		})
	})
	t.Run("LeaveBlocked", func(t *testing.T) {
		runCase(t, func(env *corraldNotifyEnv) []notify.HeldRef {
			acct := hostAccountID{fingerprint: env.fp, username: "testuser"}
			key := corraldAgentKey{userID: env.uid, acct: acct, socket: sock, paneID: "w1:p2"}
			prevSeq, ok := env.h.srv.corraldNotify.leaveBlocked(key)
			if !ok {
				return nil
			}
			return []notify.HeldRef{{Tag: corraldAlertTag(env.uid, acct, sock, "w1:p2"), Token: prevSeq}}
		})
	})
}

// 18. Review-k #3: when a persisted confirmed parent pane is no longer alive
// (closed/gone), corrald MUST classify the orphan child as a top-level agent
// (matching terminal path resolveLineageEdges), so notifySubagents="off" does
// not suppress its alert.
func TestCorraldNotify_ReviewK3_OrphanSubagentTreatedAsTopLevelLikeTerminal(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sock = "/tmp/herdr-test/review-k3.sock"

	h, err := env.h.store.Host(context.Background(), env.uid, env.hostID)
	if err != nil {
		t.Fatal(err)
	}
	srvKey := herdrServerKey(h, sock)
	row := store.AgentLineage{
		OwnerID:      env.uid,
		HostID:       env.hostID,
		Server:       srvKey,
		ChildPane:    "w1:p2",
		ChildTermID:  "term-child",
		ParentPane:   "w1:p1",
		ParentTermID: "term-parent",
		Source:       store.LineageManual,
		State:        store.LineageConfirmed,
	}
	if _, err := env.h.store.UpsertAgentLineage(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	mustStatus(t, env.admin.do("PATCH", "/api/me/settings", map[string]any{
		"user":   env.uid,
		"writer": "corrald-k3-test",
		"seq":    1,
		"set":    map[string]any{"notifySubagents": "off"},
	}), http.StatusOK, "patch notifySubagents=off")

	// 1. Live parent w1:p1 present with matching occupant: both terminal and offline
	// classify w1:p2 as subagent -> suppressed when notifySubagents="off".
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "attached-child",
		TerminalID: "term-child", StateSeq: 1, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		LivePanes: []proto.AgentLivePane{
			{PaneID: "w1:p1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "term-parent"},
			{PaneID: "w1:p2", Agent: "claude", AgentStatus: herdr.StatusBlocked, TerminalID: "term-child"},
		},
	})
	assertNoNote(t, env.notes, 180*time.Millisecond)

	// 2. Orphan: parent w1:p1 closed (only w1:p2 live). Terminal path treats w1:p2
	// as top-level; offline corrald MUST also treat w1:p2 as top-level and alert.
	termEdges := resolveLineageEdges(
		[]store.AgentLineage{row},
		map[string]livePaneInfo{"w1:p2": {PaneID: "w1:p2", TerminalID: "term-child", Agent: "claude", Status: herdr.StatusBlocked}},
		map[string]bool{"w1:p2": true},
	)
	if _, isSub := termEdges["w1:p2"]; isSub {
		t.Fatalf("sanity check: terminal resolveLineageEdges must treat orphan w1:p2 as top-level")
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "orphan-child",
		TerminalID: "term-child", StateSeq: 2, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		LivePanes: []proto.AgentLivePane{
			{PaneID: "w1:p2", Agent: "claude", AgentStatus: herdr.StatusBlocked, TerminalID: "term-child"},
		},
	})
	n := waitNote(t, env.notes, 3*time.Second)
	if n.Note.Title != "orphan-child needs you" || n.Note.Subagent {
		t.Fatalf("expected top-level alert for orphan child, got %+v", n.Note)
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "orphan-child",
		TerminalID: "term-child", StateSeq: 3, From: herdr.StatusBlocked, To: herdr.StatusWorking,
	})
	waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 2*time.Second)

	// 3. Parent pane reused by a different terminal occupant -> treated as top-level.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "reused-parent-child",
		TerminalID: "term-child", StateSeq: 4, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		LivePanes: []proto.AgentLivePane{
			{PaneID: "w1:p1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "term-other-parent"},
			{PaneID: "w1:p2", Agent: "claude", AgentStatus: herdr.StatusBlocked, TerminalID: "term-child"},
		},
	})
	nReused := waitNote(t, env.notes, 3*time.Second)
	if nReused.Note.Title != "reused-parent-child needs you" || nReused.Note.Subagent {
		t.Fatalf("expected top-level alert when parent pane was reused, got %+v", nReused.Note)
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "reused-parent-child",
		TerminalID: "term-child", StateSeq: 5, From: herdr.StatusBlocked, To: herdr.StatusWorking,
	})
	waitForAgentsWaiting(t, env.h.srv, env.uid, 0, 2*time.Second)

	// 4. Parent pane no longer running an agent (Agent == "") -> treated as top-level.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket: sock, PaneID: "w1:p2", Workspace: "corral", Agent: "claude", Label: "shell-parent-child",
		TerminalID: "term-child", StateSeq: 6, From: herdr.StatusWorking, To: herdr.StatusBlocked,
		LivePanes: []proto.AgentLivePane{
			{PaneID: "w1:p1", Agent: "", AgentStatus: "", TerminalID: "term-parent"},
			{PaneID: "w1:p2", Agent: "claude", AgentStatus: herdr.StatusBlocked, TerminalID: "term-child"},
		},
	})
	nShell := waitNote(t, env.notes, 3*time.Second)
	if nShell.Note.Title != "shell-parent-child needs you" || nShell.Note.Subagent {
		t.Fatalf("expected top-level alert when parent pane has no live agent, got %+v", nShell.Note)
	}
}

// TestCorraldNotify_MultiUserCapIsolation_SharedAndIsolatedConns verifies that
// per-user blocked-record caps and multi-user notification delivery work
// deterministically both when users share a verified instance-token connection
// (1 sharedConn) and when a legacy daemon without instance_token isolates each
// host onto its own connection (2 sharedConns delivering concurrently).
func TestCorraldNotify_MultiUserCapIsolation_SharedAndIsolatedConns(t *testing.T) {
	cases := []struct {
		name          string
		instanceToken string
		wantConns     int
	}{
		{
			name:          "IsolatedLegacyConn",
			instanceToken: "",
			wantConns:     2,
		},
		{
			name:          "SharedVerifiedTokenConn",
			instanceToken: strings.Repeat("a", 64),
			wantConns:     1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := setupCorraldNotifyEnvWithToken(t, true, tc.instanceToken)
			origCap := corraldMaxBlockedPerUser
			corraldMaxBlockedPerUser = 2
			t.Cleanup(func() { corraldMaxBlockedPerUser = origCap })

			bobUID, _ := attachSecondUserOnSameAccount(t, env, "bob")
			if got := env.h.srv.CorraldManager().SharedConnCount(); got != tc.wantConns {
				t.Fatalf("SharedConnCount() = %d, want %d", got, tc.wantConns)
			}

			const sock = "/tmp/herdr-test/cap-mode.sock"
			for i := 1; i <= 2; i++ {
				pid := "w1:p" + string(rune('0'+i))
				env.daemon.emitStatus(proto.AgentStatusEventData{
					Socket:     sock,
					PaneID:     pid,
					Workspace:  "corral",
					Agent:      "claude",
					Label:      "m-" + pid,
					TerminalID: "tm-" + pid,
					StateSeq:   1,
					From:       herdr.StatusWorking,
					To:         herdr.StatusBlocked,
				})
				_ = waitNote(t, env.notes, 3*time.Second)
				_ = waitNote(t, env.notes, 3*time.Second)
			}
			if env.h.srv.agentsWaiting(env.uid) != 2 || env.h.srv.agentsWaiting(bobUID) != 2 {
				t.Fatalf("expected 2 waiting for both users, got admin=%d bob=%d",
					env.h.srv.agentsWaiting(env.uid), env.h.srv.agentsWaiting(bobUID))
			}

			// Free p1 for both users, then emit p3 -> both must accept p3 in any order.
			env.daemon.emitStatus(proto.AgentStatusEventData{
				Socket:     sock,
				PaneID:     "w1:p1",
				Workspace:  "corral",
				Agent:      "claude",
				Label:      "m-w1:p1",
				TerminalID: "tm-w1:p1",
				StateSeq:   2,
				From:       herdr.StatusBlocked,
				To:         herdr.StatusWorking,
			})
			waitForAgentsWaiting(t, env.h.srv, env.uid, 1, 2*time.Second)
			waitForAgentsWaiting(t, env.h.srv, bobUID, 1, 2*time.Second)
			assertNoNote(t, env.notes, 150*time.Millisecond)

			env.daemon.emitStatus(proto.AgentStatusEventData{
				Socket:     sock,
				PaneID:     "w1:p3",
				Workspace:  "corral",
				Agent:      "claude",
				Label:      "m-p3",
				TerminalID: "tm-p3",
				StateSeq:   1,
				From:       herdr.StatusWorking,
				To:         herdr.StatusBlocked,
			})
			n1 := waitNote(t, env.notes, 3*time.Second)
			n2 := waitNote(t, env.notes, 3*time.Second)
			byUser := map[int64]capturedNote{n1.UserID: n1, n2.UserID: n2}
			for _, uid := range []int64{env.uid, bobUID} {
				got, ok := byUser[uid]
				if !ok || got.Note.Title != "m-p3 needs you" {
					t.Fatalf("expected p3 accepted for user %d, got %+v and %+v", uid, n1, n2)
				}
			}
			if byUser[env.uid].Note.Tag == byUser[bobUID].Note.Tag {
				t.Fatalf("expected distinct tags per user, both got %q", byUser[env.uid].Note.Tag)
			}
		})
	}
}

func TestCorraldNotify_BodyReasonBilingualAndFallback(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/reason-bilingual.sock"

	// 1. Command approval box (waitKindApprove): command lives in w.command
	//    while w.question may be empty or standard prompt; both English and
	//    Chinese bodies must carry the command, mask secrets, and populate Detail.
	approveScreen := strings.Join([]string{
		"────────────────────────────────────────────",
		"Bash command",
		"  go test ./internal/web/...",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "ci-run",
		TerminalID: "term-approve",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
		ScreenText: approveScreen,
	})
	nApprove := waitNote(t, env.notes, 3*time.Second)
	_ = waitWebhook(t, env.webhooks, 3*time.Second)
	if nApprove.Note.URL != "/agents" || nApprove.Note.Host != "devbox" {
		t.Fatalf("approve note URL/Host = (%q, %q), want (/agents, devbox)", nApprove.Note.URL, nApprove.Note.Host)
	}
	if !strings.Contains(nApprove.Note.Body, "devbox · corral · Claude Code\n") ||
		!strings.Contains(nApprove.Note.Body, "Claude Code wants to run: go test ./internal/web/...") {
		t.Fatalf("approve note Body = %q, want host/where + command reason", nApprove.Note.Body)
	}
	if !strings.Contains(nApprove.Note.BodyZh, "devbox · corral · Claude Code\n") ||
		!strings.Contains(nApprove.Note.BodyZh, "Claude Code 要运行命令：go test ./internal/web/...") {
		t.Fatalf("approve note BodyZh = %q, want Chinese command reason", nApprove.Note.BodyZh)
	}
	if nApprove.Note.Detail == "" || nApprove.Note.DetailZh == "" {
		t.Fatalf("approve note Detail/DetailZh empty: %+v", nApprove.Note)
	}

	// 2. Real agy 1.6.1 trust prompt with bottom status bar.
	agyTrustScreen := strings.Join([]string{
		"╭──────────────────────────────────────────────────────────────────────────────╮",
		"│ Do you trust the contents of this project?                                   │",
		"│                                                                              │",
		"│ /srv/proj                                                                    │",
		"│                                                                              │",
		"│   > Yes, I trust this folder                                                 │",
		"│     No, exit                                                                 │",
		"│                                                                              │",
		"│ ↑/↓ Navigate · enter Confirm                                                 │",
		"╰──────────────────────────────────────────────────────────────────────────────╯",
		"? for shortcuts                                 auto · Gemini Carbon · high",
	}, "\n")
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p2",
		Workspace:  "proj",
		Agent:      "agy",
		Label:      "proj",
		TerminalID: "term-agy-trust",
		StateSeq:   2,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
		ScreenText: agyTrustScreen,
	})
	nTrust := waitNote(t, env.notes, 3*time.Second)
	_ = waitWebhook(t, env.webhooks, 3*time.Second)
	if nTrust.Note.URL != "/agents" || nTrust.Note.Host != "devbox" {
		t.Fatalf("trust note URL/Host = (%q, %q), want (/agents, devbox)", nTrust.Note.URL, nTrust.Note.Host)
	}
	if !strings.Contains(nTrust.Note.Body, "devbox · Antigravity CLI\nDo you trust the contents of this project?") {
		t.Fatalf("trust note Body = %q, want trust question on line 2", nTrust.Note.Body)
	}
	if !strings.HasPrefix(nTrust.Note.BodyZh, "devbox · Antigravity CLI\n") || len(strings.Split(nTrust.Note.BodyZh, "\n")) < 2 || strings.TrimSpace(strings.SplitN(nTrust.Note.BodyZh, "\n", 2)[1]) == "" {
		t.Fatalf("trust note BodyZh = %q, want non-empty second line", nTrust.Note.BodyZh)
	}
	if nTrust.Note.Detail == "" || nTrust.Note.DetailZh == "" {
		t.Fatalf("trust note Detail/DetailZh empty: %+v", nTrust.Note)
	}

	// 3. Unrecognized screen (waitKindUnknown) and empty ev.Title: MUST emit
	//    bilingual fallback reason instead of a bare host · CLI line.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p3",
		Workspace:  "agy-bench",
		Agent:      "agy",
		Label:      "agy-bench",
		TerminalID: "term-unknown",
		StateSeq:   3,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
		ScreenText: "? for shortcuts                                 auto · Gemini Carbon · high",
		Title:      "",
	})
	nUnknown := waitNote(t, env.notes, 3*time.Second)
	_ = waitWebhook(t, env.webhooks, 3*time.Second)
	if nUnknown.Note.URL != "/agents" || nUnknown.Note.Host != "devbox" {
		t.Fatalf("unknown note URL/Host = (%q, %q), want (/agents, devbox)", nUnknown.Note.URL, nUnknown.Note.Host)
	}
	if !strings.Contains(nUnknown.Note.Body, "devbox · Antigravity CLI\nAntigravity CLI stopped for your input") {
		t.Fatalf("unknown note Body = %q, want English fallback reason on line 2", nUnknown.Note.Body)
	}
	if !strings.Contains(nUnknown.Note.BodyZh, "devbox · Antigravity CLI\nAntigravity CLI 停下来等你输入") {
		t.Fatalf("unknown note BodyZh = %q, want Chinese fallback reason on line 2", nUnknown.Note.BodyZh)
	}
	if nUnknown.Note.Detail == "" || nUnknown.Note.DetailZh == "" {
		t.Fatalf("unknown note Detail/DetailZh empty: %+v", nUnknown.Note)
	}
}

func TestCorraldNotify_LeaveBlockedAndGoneBroadcastAlertDismiss(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/dismiss-ws.sock"

	// Capture the real Note.Seq assigned by Notifier.enqueueLocked.
	seqCh := make(chan notify.Note, 8)
	env.h.srv.notifier.SetInPageAlert(func(_ int64, note notify.Note) map[string]struct{} {
		seqCh <- note
		return nil
	})

	ws, resp, err := dialEventsWS(t, env.h, env.admin, env.h.cfg.Origin())
	if err != nil {
		t.Fatalf("dial /api/events/ws: %v (resp=%v)", err, resp)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")
	if m := readPushMsg(t, ws, 3*time.Second); m.T != "cover" {
		t.Fatalf("first ws message = %+v, want cover", m)
	}

	readDismiss := func(wantTag string) int64 {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			ctx, cancel := context.WithDeadline(context.Background(), deadline)
			_, data, rerr := ws.Read(ctx)
			cancel()
			if rerr != nil {
				t.Fatalf("read ws alert_dismiss: %v", rerr)
			}
			var msg struct {
				T   string `json:"t"`
				Tag string `json:"tag"`
				Seq int64  `json:"seq"`
			}
			if json.Unmarshal(data, &msg) == nil && msg.T == "alert_dismiss" && msg.Tag == wantTag {
				return msg.Seq
			}
		}
		t.Fatalf("timed out waiting for alert_dismiss for tag %q", wantTag)
		return 0
	}

	transitions := []struct {
		pane string
		to   string
		seq  int64
	}{
		{pane: "w1:p1", to: herdr.StatusWorking, seq: 10},
		{pane: "w1:p2", to: herdr.StatusDone, seq: 20},
		{pane: "w1:p3", to: herdr.StatusGone, seq: 30},
	}

	for _, tr := range transitions {
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     herdrSock,
			PaneID:     tr.pane,
			Workspace:  "corral",
			Agent:      "agy",
			Label:      "task-" + tr.pane,
			TerminalID: "term-" + tr.pane,
			StateSeq:   tr.seq,
			From:       herdr.StatusWorking,
			To:         herdr.StatusBlocked,
			ScreenText: "──────────\n Continue?\n ❯ 1. Yes\n   2. No",
		})
		sentNote := waitNote(t, env.notes, 3*time.Second)
		_ = waitWebhook(t, env.webhooks, 3*time.Second)
		var pushedNote notify.Note
		select {
		case pushedNote = <-seqCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for pushed Note.Seq on %s", tr.pane)
		}
		if pushedNote.Seq <= 0 {
			t.Fatalf("pushedNote.Seq = %d, want > 0", pushedNote.Seq)
		}

		// Transition out of blocked -> 0 extra pushes, 0 extra webhooks,
		// and WS client receives alert_dismiss with seq > pushedNote.Seq.
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     herdrSock,
			PaneID:     tr.pane,
			Workspace:  "corral",
			Agent:      "agy",
			Label:      "task-" + tr.pane,
			TerminalID: "term-" + tr.pane,
			StateSeq:   tr.seq + 1,
			From:       herdr.StatusBlocked,
			To:         tr.to,
		})
		dismissSeq := readDismiss(sentNote.Note.Tag)
		if dismissSeq <= pushedNote.Seq {
			t.Fatalf("transition to %s: alert_dismiss seq = %d, want > pushedNote.Seq %d", tr.to, dismissSeq, pushedNote.Seq)
		}
		assertNoNote(t, env.notes, 150*time.Millisecond)
		assertNoWebhook(t, env.webhooks, 50*time.Millisecond)
	}
}

func TestCorraldNotify_AlertTagConsistencyAcrossPushSummaryAndExitedAPI(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const (
		sock1  = "/tmp/herdr-test/tag-consistency-1.sock"
		sock2  = "/tmp/herdr-test/tag-consistency-2.sock"
		paneID = "w1:p1"
	)

	ctx := context.Background()
	h1, err := env.h.store.Host(ctx, env.uid, env.hostID)
	if err != nil {
		t.Fatalf("load host1: %v", err)
	}
	// Create a second distinct host with a different host-key fingerprint.
	h2, err := env.h.store.CreateHost(ctx, &store.Host{
		OwnerID:  env.uid,
		Name:     "devbox-2",
		Address:  "127.0.0.2",
		Port:     22,
		Username: "testuser",
		Auth:     store.AuthPassword,
	})
	if err != nil {
		t.Fatalf("create host2: %v", err)
	}
	if err := env.h.store.PinHostKey(ctx, env.uid, h2.ID, &store.HostKey{
		Fingerprint: "SHA256:other-host-fingerprint",
		KeyType:     "ssh-ed25519",
		KeyData:     []byte("other-host-key"),
	}); err != nil {
		t.Fatalf("pin host2 key: %v", err)
	}

	// 1. Trigger a real corrald blocked notification for (uid, h1, sock1, w1:p1).
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock1,
		PaneID:     paneID,
		Workspace:  "alpha",
		Agent:      "claude",
		Label:      "alpha",
		TerminalID: "term-tag-1",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	sentNote := waitNote(t, env.notes, 3*time.Second)
	_ = waitWebhook(t, env.webhooks, 3*time.Second)
	pushTag := sentNote.Note.Tag
	if !strings.HasPrefix(pushTag, "herdr-") || !strings.HasSuffix(pushTag, "-w1-p1") {
		t.Fatalf("unexpected push tag %q", pushTag)
	}

	// 2. Verify herdrSummary.AlertTagPrefix produces the exact same tag when combined with cleanPane.
	acct1 := env.h.srv.hostAccountOf(ctx, env.uid, h1.ID, h1)
	sum := herdrSummary{
		T:              "herdr",
		Session:        "default",
		AlertTagPrefix: corraldAlertPrefix(env.uid, acct1, sock1),
		Workspaces:     []herdrWorkspace{},
	}
	rawSum, err := json.Marshal(sum)
	if err != nil {
		t.Fatalf("marshal herdrSummary: %v", err)
	}
	var decodedSum struct {
		AlertTagPrefix string `json:"alert_tag_prefix"`
	}
	if err := json.Unmarshal(rawSum, &decodedSum); err != nil {
		t.Fatalf("unmarshal herdrSummary: %v", err)
	}
	summaryTag := decodedSum.AlertTagPrefix + "-" + strings.ReplaceAll(paneID, ":", "-")
	if summaryTag != pushTag {
		t.Fatalf("summary alert_tag = %q, want push tag %q", summaryTag, pushTag)
	}

	// 3. Record exited agents for:
	//    - same (h1, sock1, w1:p1) -> must equal pushTag
	//    - same host, different socket (h1, sock2, w1:p1) -> must differ
	//    - different host, same socket (h2, sock1, w1:p1) -> must differ
	//    - tmux record on h1 -> alert_tag must be omitted/empty
	nowMs := time.Now().UnixMilli()
	code0 := 0
	for _, rec := range []store.ExitedAgent{
		{
			OwnerID:        env.uid,
			HostID:         h1.ID,
			InstanceID:     "herdr-same-sock",
			Backend:        store.PersistHerdr,
			ServerKey:      herdrServerKey(h1, sock1),
			MuxSession:     "default",
			PaneID:         paneID,
			StablePaneID:   "term:t1",
			WorkspaceID:    "w1",
			WorkspaceLabel: "alpha",
			Agent:          "claude",
			ExitCode:       &code0,
			Confidence:     exitConfExplicit,
			Source:         "herdr:exit",
			Seq:            1,
			Round:          1,
			ExitedAt:       nowMs,
		},
		{
			OwnerID:        env.uid,
			HostID:         h1.ID,
			InstanceID:     "herdr-other-sock",
			Backend:        store.PersistHerdr,
			ServerKey:      herdrServerKey(h1, sock2),
			MuxSession:     "other",
			PaneID:         paneID,
			StablePaneID:   "term:t2",
			WorkspaceID:    "w1",
			WorkspaceLabel: "beta",
			Agent:          "claude",
			ExitCode:       &code0,
			Confidence:     exitConfExplicit,
			Source:         "herdr:exit",
			Seq:            1,
			Round:          1,
			ExitedAt:       nowMs,
		},
		{
			OwnerID:        env.uid,
			HostID:         h2.ID,
			InstanceID:     "herdr-other-host",
			Backend:        store.PersistHerdr,
			ServerKey:      herdrServerKey(h2, sock1),
			MuxSession:     "default",
			PaneID:         paneID,
			StablePaneID:   "term:t3",
			WorkspaceID:    "w1",
			WorkspaceLabel: "alpha",
			Agent:          "claude",
			ExitCode:       &code0,
			Confidence:     exitConfExplicit,
			Source:         "herdr:exit",
			Seq:            1,
			Round:          1,
			ExitedAt:       nowMs,
		},
		{
			OwnerID:        env.uid,
			HostID:         h1.ID,
			InstanceID:     "tmux-same-host",
			Backend:        store.PersistTmux,
			ServerKey:      "999:1",
			MuxSession:     "dev",
			PaneID:         "%1",
			StablePaneID:   "tmux:999:%1",
			WorkspaceID:    "@0",
			WorkspaceLabel: "alpha",
			Agent:          "claude",
			ExitCode:       &code0,
			Confidence:     exitConfExplicit,
			Source:         "tmux:hook",
			Seq:            1,
			Round:          1,
			ExitedAt:       nowMs,
		},
	} {
		env.h.srv.exitedAgents.recordExit(ctx, rec)
	}

	apiResp := env.admin.do("GET", "/api/exited-agents", nil)
	if apiResp.Status != http.StatusOK {
		t.Fatalf("GET /api/exited-agents status = %d, body = %s", apiResp.Status, apiResp.Body)
	}
	var resp struct {
		Enabled bool                 `json:"enabled"`
		Agents  []apiExitedAgentItem `json:"agents"`
	}
	if err := json.Unmarshal([]byte(apiResp.Body), &resp); err != nil {
		t.Fatalf("unmarshal apiListExitedAgents: %v", err)
	}
	byInst := map[string]apiExitedAgentItem{}
	for _, it := range resp.Agents {
		byInst[it.Agent.InstanceID] = it
	}

	gotSame, ok := byInst["herdr-same-sock"]
	if !ok {
		t.Fatalf("missing herdr-same-sock in %+v", resp.Agents)
	}
	if gotSame.AlertTag != pushTag {
		t.Fatalf("exited API alert_tag = %q, want push tag %q", gotSame.AlertTag, pushTag)
	}

	gotOtherSock, ok := byInst["herdr-other-sock"]
	if !ok || gotOtherSock.AlertTag == "" {
		t.Fatalf("missing alert_tag on herdr-other-sock: %+v", gotOtherSock)
	}
	if gotOtherSock.AlertTag == pushTag {
		t.Fatalf("different socket produced identical alert_tag %q", gotOtherSock.AlertTag)
	}

	gotOtherHost, ok := byInst["herdr-other-host"]
	if !ok || gotOtherHost.AlertTag == "" {
		t.Fatalf("missing alert_tag on herdr-other-host: %+v", gotOtherHost)
	}
	if gotOtherHost.AlertTag == pushTag {
		t.Fatalf("different host produced identical alert_tag %q", gotOtherHost.AlertTag)
	}

	gotTmux, ok := byInst["tmux-same-host"]
	if !ok {
		t.Fatalf("missing tmux-same-host in %+v", resp.Agents)
	}
	if gotTmux.AlertTag != "" {
		t.Fatalf("tmux exited agent must not have alert_tag, got %q", gotTmux.AlertTag)
	}

	// 4. Retargeting h1 to a different machine address must NOT stamp historical
	// exited records (recorded under the old ServerKey) with the new host's alert_tag.
	h1.Address = "127.0.0.99"
	if err := env.h.store.UpdateHost(ctx, h1, true); err != nil {
		t.Fatalf("update host1 address: %v", err)
	}
	apiRespAfter := env.admin.do("GET", "/api/exited-agents", nil)
	if apiRespAfter.Status != http.StatusOK {
		t.Fatalf("GET /api/exited-agents after retarget status = %d, body = %s", apiRespAfter.Status, apiRespAfter.Body)
	}
	var respAfter struct {
		Enabled bool                 `json:"enabled"`
		Agents  []apiExitedAgentItem `json:"agents"`
	}
	if err := json.Unmarshal([]byte(apiRespAfter.Body), &respAfter); err != nil {
		t.Fatalf("unmarshal apiListExitedAgents after retarget: %v", err)
	}
	byInstAfter := map[string]apiExitedAgentItem{}
	for _, it := range respAfter.Agents {
		byInstAfter[it.Agent.InstanceID] = it
	}
	if got := byInstAfter["herdr-same-sock"].AlertTag; got != "" {
		t.Fatalf("retargeted host old exited record must have empty alert_tag, got %q", got)
	}
	if got := byInstAfter["herdr-other-sock"].AlertTag; got != "" {
		t.Fatalf("retargeted host other-sock old exited record must have empty alert_tag, got %q", got)
	}
	if got := byInstAfter["herdr-other-host"].AlertTag; got == "" {
		t.Fatalf("untouched host2 exited record should keep alert_tag")
	}
}
