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
	tails        map[string]string
	onTails      func(logs []string)
	seq          atomic.Uint64
	watchCalls   atomic.Int32
	unwatchCalls atomic.Int32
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
		tails:     make(map[string]string),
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

func (d *fakeNotifyCorrald) setTail(logPath, content string) {
	d.mu.Lock()
	d.tails[logPath] = content
	d.mu.Unlock()
}

func (d *fakeNotifyCorrald) setOnTails(fn func(logs []string)) {
	d.mu.Lock()
	d.onTails = fn
	d.mu.Unlock()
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
			var p proto.ConvoTailsParams
			_ = json.Unmarshal(req.Params, &p)
			d.mu.Lock()
			hook := d.onTails
			d.mu.Unlock()
			if hook != nil {
				hook(p.Logs)
			}
			var out strings.Builder
			d.mu.Lock()
			for _, lp := range p.Logs {
				out.WriteString(lp)
				out.WriteByte('\n')
				out.WriteString(d.tails[lp])
				out.WriteByte(0)
			}
			d.mu.Unlock()
			writeResp(req.ID, proto.ConvoTailsResult{Out: []byte(out.String())})
		default:
			writeResp(req.ID, map[string]any{"ok": true})
		}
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

func startNotifySession(t *testing.T, env *corraldNotifyEnv, ownerID, hostID int64, hostName, socket string) *term.Session {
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
		Persistence: "herdr",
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

// 1. Offline end-to-end: no browsers and no open terminal sessions -> corrald
// delivers "finished", "needs you" (without quick-answer buttons), and silent
// "no longer waits for you" replacement on the same stable per-(user, account,
// socket, pane) tag, updating agentsWaiting badge count accurately.
func TestCorraldNotifyWithoutBrowsersOrTerminalSession(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/default.sock"

	if got := env.h.srv.terms.Running(env.uid, env.hostID); len(got) != 0 {
		t.Fatalf("expected 0 terminal sessions, got %d", len(got))
	}

	logPath := "/tmp/fake-claude.jsonl"
	env.daemon.setTail(logPath, `{"type":"assistant","message":{"content":[{"type":"text","text":"Implemented **Phase 2c** cleanly."}]}}`+"\n")

	// (a) working -> done ("finished")
	nowMs := time.Now().UnixMilli()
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
		LogPath:    logPath,
		LogMtimeMs: nowMs - 1000,
		HostNowMs:  nowMs,
	})
	n1 := waitNote(t, env.notes, 3*time.Second)
	if n1.UserID != env.uid {
		t.Fatalf("wrong user: %d", n1.UserID)
	}
	if n1.Note.Title != "phase2c finished" || n1.Note.TitleZh != "phase2c 已完成" {
		t.Fatalf("unexpected finished titles: %+v", n1.Note)
	}
	if !strings.Contains(n1.Note.Body, "Implemented Phase 2c cleanly.") || !strings.Contains(n1.Note.Body, "devbox · corral · Claude Code") {
		t.Fatalf("unexpected finished body: %q", n1.Note.Body)
	}
	if n1.Note.URL != "/agents" || n1.Note.Quiet {
		t.Fatalf("expected audible finished alert opening /agents, got %+v", n1.Note)
	}
	wh := waitWebhook(t, env.webhooks, 3*time.Second)
	if wh.Title != "phase2c finished" || wh.URL != "/agents" {
		t.Fatalf("unexpected webhook payload: %+v", wh)
	}

	// (b) working -> blocked ("needs you", same tag, Distinct: true, no quick-answer buttons)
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
	n2 := waitNote(t, env.notes, 3*time.Second)
	if n2.Note.Tag != n1.Note.Tag {
		t.Fatalf("expected same tag %q across transitions of same agent, got %q", n1.Note.Tag, n2.Note.Tag)
	}
	if n2.Note.Title != "phase2c needs you" || n2.Note.TitleZh != "phase2c 在等你处理" {
		t.Fatalf("unexpected blocked titles: %q / %q", n2.Note.Title, n2.Note.TitleZh)
	}
	if !strings.Contains(n2.Note.Body, "devbox · corral · Claude Code") || !strings.Contains(n2.Note.Body, "Run go test?") {
		t.Fatalf("unexpected blocked body: %q", n2.Note.Body)
	}
	if len(n2.Note.Actions) != 0 || n2.Note.Answer != "" {
		t.Fatalf("corrald path must not offer quick-answer buttons without terminal session: %+v", n2.Note)
	}
	if n2.Note.URL != "/agents" || n2.Note.Quiet || !n2.Note.Distinct {
		t.Fatalf("unexpected blocked note fields: %+v", n2.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1, got %d", env.h.srv.agentsWaiting(env.uid))
	}
	_ = waitWebhook(t, env.webhooks, 3*time.Second)

	// (c) blocked -> working (silent replacement on same tag)
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "phase2c",
		TerminalID: "term-1",
		StateSeq:   12,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusWorking,
	})
	n3 := waitNote(t, env.notes, 3*time.Second)
	if !n3.Note.Replace || !n3.Note.Quiet || n3.Note.Tag != n1.Note.Tag {
		t.Fatalf("expected silent replacement on same tag %q, got %+v", n1.Note.Tag, n3.Note)
	}
	if n3.Note.Title != "phase2c no longer waits for you" || n3.Note.TitleZh != "phase2c 不再等你了" {
		t.Fatalf("unexpected replacement title: %+v", n3.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after leaving blocked, got %d", env.h.srv.agentsWaiting(env.uid))
	}
}

// 2. Partition (Requirement B): while the user has ANY open terminal session on
// that remote host account (across all host records pointing to it), corrald
// events for (user, account) are ignored; once the LAST session closes, corrald
// starts handling subsequent events fresh (re-baselining, no replay).
func TestCorraldPartition_IgnoredWhileSessionExistsAndActiveAfterLastCloses(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/partition.sock"

	// Create a second host record (alias) for the same user & same SSH account.
	host2, err := env.h.store.CreateHost(context.Background(), &store.Host{
		OwnerID:  env.uid,
		Name:     "devbox-alias",
		Address:  "127.0.0.1",
		Port:     22,
		Username: "testuser",
		Auth:     store.AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.h.store.PinHostKey(context.Background(), env.uid, host2.ID, &store.HostKey{
		Fingerprint: env.fp,
		KeyType:     env.sshSrv.HostKey.Type(),
		KeyData:     env.sshSrv.HostKey.Marshal(),
	}); err != nil {
		t.Fatal(err)
	}
	mb, _ := proto.MarshalManifest(proto.DefaultManifest())
	if err := env.h.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
		HostID:           host2.ID,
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
	env.h.srv.corrald.OnHostConnected(context.Background(), env.uid, host2.ID, "admin", env.fp, "testuser", env.sshCl)

	// Open session 1 on host1 (even without herdrSocks set — ANY open session
	// on this host account partitions corrald off).
	sess1 := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "")
	sess2 := startNotifySession(t, env, env.uid, host2.ID, host2.Name, "")

	// While both sessions are open -> corrald events are ignored.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "part",
		TerminalID: "t-part",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
	if got := env.h.srv.agentsWaiting(env.uid); got != 0 {
		t.Fatalf("corrald must not add to agentsWaiting while a session is open, got %d", got)
	}

	// Close session 1 while session 2 (on alias host2) is still open -> STILL ignored!
	sess1.Close("first closed")
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "part",
		TerminalID: "t-part",
		StateSeq:   2,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)

	// Close session 2 (the LAST open session on this account) -> NO replay of
	// earlier ignored events, and the NEXT corrald event is handled!
	sess2.Close("last closed")
	assertNoNote(t, env.notes, 150*time.Millisecond)

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "part",
		TerminalID: "t-part",
		StateSeq:   3,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	got := waitNote(t, env.notes, 3*time.Second)
	if got.Note.Title != "part needs you" {
		t.Fatalf("expected corrald alert after last session closed, got %+v", got.Note)
	}
	assertNoNote(t, env.notes, 150*time.Millisecond) // 1 alert across both host aliases
}

// 3. Per-user isolation (p2c-b #1 / Requirement C): two Corral users on the
// exact same remote host account, socket, and pane get distinct tags and
// isolated wait-alert records; one user opening a session, disconnecting, or
// being revoked never deletes or overwrites the other user's state.
func TestCorraldNotify_TwoUsersSameRemoteAccountIsolated(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/shared-acct.sock"

	bob := env.h.member(env.admin, "bob")
	bobUID := env.h.userID(bob)
	bobHook := env.hookBase + "/bob"
	if err := env.h.store.SaveUserSettings(context.Background(), bobUID, `{"webhook":"`+bobHook+`"}`); err != nil {
		t.Fatal(err)
	}
	bobHost, err := env.h.store.CreateHost(context.Background(), &store.Host{
		OwnerID:  bobUID,
		Name:     "bob-devbox",
		Address:  "127.0.0.1",
		Port:     22,
		Username: "testuser",
		Auth:     store.AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.h.store.PinHostKey(context.Background(), bobUID, bobHost.ID, &store.HostKey{
		Fingerprint: env.fp,
		KeyType:     env.sshSrv.HostKey.Type(),
		KeyData:     env.sshSrv.HostKey.Marshal(),
	}); err != nil {
		t.Fatal(err)
	}
	mb, _ := proto.MarshalManifest(proto.DefaultManifest())
	if err := env.h.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
		HostID:           bobHost.ID,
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
	env.h.srv.corrald.OnHostConnected(context.Background(), bobUID, bobHost.ID, "bob", env.fp, "testuser", env.sshCl)

	// Both admin and bob have no open sessions -> both receive "needs you" on
	// distinct per-user tags.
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
	if env.h.srv.agentsWaiting(env.uid) != 1 || env.h.srv.agentsWaiting(bobUID) != 1 {
		t.Fatalf("expected agentsWaiting=1 for both users, got admin=%d bob=%d",
			env.h.srv.agentsWaiting(env.uid), env.h.srv.agentsWaiting(bobUID))
	}

	// Admin opens a terminal session (clearing admin's corrald state & wait
	// records) -> bob's wait record and badge count MUST remain intact!
	adminSess := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "")
	defer adminSess.Close("done")
	env.h.srv.corraldNotify.clearAccount(env.uid, hostAccountID{fingerprint: env.fp, username: "testuser"})
	if env.h.srv.agentsWaiting(bobUID) != 1 {
		t.Fatalf("clearing admin's account must not affect bob's agentsWaiting, got %d", env.h.srv.agentsWaiting(bobUID))
	}

	// Agent leaves blocked -> only bob receives the silent replacement on bob's tag.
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

// 4. Hosts WITHOUT corrald must behave byte-for-byte like main 41d32f4,
// covering every non-corrald regression from review p2c-b (items 2, 3, 4, 6, 7).
func TestNoCorrald_Main41d32f4Parity_P2cbScenarios(t *testing.T) {
	env := setupCorraldNotifyEnv(t, false)
	origDelay := waitScreenDelay
	waitScreenDelay = 80 * time.Millisecond
	t.Cleanup(func() { waitScreenDelay = origDelay })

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

	// p2c-b #2: Two terminal sessions A and B watch the same pane; A starts
	// reading screen for blocked, B also receives blocked, A closes during the
	// screen read -> B still delivers the "needs you" alert with B's legacy tag.
	const sock2 = "/tmp/herdr-test/p2cb-2.sock"
	sessA := startNotifySession(t, env, env.uid, env.hostID, env.hostName, sock2)
	sessB := startNotifySession(t, env, env.uid, env.hostID, env.hostName, sock2)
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
	if wh2.Title != "two-sess needs you" || wh2.URL != agentAddress(sessB.ID, "w1:p2") {
		t.Fatalf("p2c-b #2: expected live session B to deliver alert, got %+v", wh2)
	}

	// p2c-b #3: Ending session B while its "needs you" alert is active removes
	// it from waitAlerts.sent and dispatches the "<host>: session ended"
	// replacement on B's legacy tag (replacements are push-device-only, not webhooks).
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

	// p2c-b #4: Claude enters blocked -> blocked->done while bgProber reports
	// bgRunning -> "no longer waits for you" replacement consumes the waitAlert;
	// later bgProber reports bgNone and bg.setBack replays working->done with
	// the SAME (TerminalID, StateSeq) -> "finished" MUST be sent (not deduped).
	waitScreenDelay = time.Millisecond
	sess4 := startNotifySession(t, env, env.uid, env.hostID, env.hostName, "/tmp/herdr-test/p2cb-4.sock")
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
	_ = waitWebhook(t, env.webhooks, 3*time.Second) // needs you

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
	// Wait briefly for the async blocked->done replacement goroutine to finish.
	time.Sleep(50 * time.Millisecond)

	// Reset Notifier burst window by swapping in a fresh Notifier (simulating
	// >20s passing while background subagents ran) without sleeping 21 seconds.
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
	if whFin.Title != "bg-legacy finished" || !strings.Contains(whFin.Body, "Subagents completed.") {
		t.Fatalf("p2c-b #4: expected finished alert on bg.setBack replay, got %+v", whFin)
	}

	// p2c-b #6: Old herdr (no TerminalID/StateSeq): session 6A sees
	// working -> blocked and ends; fresh session 6B on the same host/socket sees
	// working -> blocked -> MUST deliver (never swallowed by stale state).
	const sock6 = "/tmp/herdr-test/p2cb-6.sock"
	sess6A := startNotifySession(t, env, env.uid, env.hostID, env.hostName, sock6)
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
	wh6A := waitWebhook(t, env.webhooks, 3*time.Second)
	if wh6A.Title != "old-herdr needs you" {
		t.Fatalf("p2c-b #6: expected session 6A alert, got %+v", wh6A)
	}
	sess6A.Close("done")
	env.h.srv.endSessionAlerts(sess6A)

	sess6B := startNotifySession(t, env, env.uid, env.hostID, env.hostName, sock6)
	env.h.srv.onHerdrTransition(sess6B, hostRec, tr6)
	wh6B := waitWebhook(t, env.webhooks, 3*time.Second)
	if wh6B.Title != "old-herdr needs you" || wh6B.URL != agentAddress(sess6B.ID, "w1:p6") {
		t.Fatalf("p2c-b #6: fresh session 6B working->blocked must not be swallowed, got %+v", wh6B)
	}

	// p2c-b #7: A terminal waitAlert older than 24h must NOT be evicted by a
	// global 24h sweep when another pane starts waiting.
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

// 5. Socket + pane scoped looking-at-it suppression and badge counts
// (Requirement C2).
func TestCorraldNotify_SocketScopedLookingAtItAndBadgeCount(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sockA = "/tmp/herdr-test/sock-a.sock"
	const sockB = "/tmp/herdr-test/sock-b.sock"

	// Simulate a session that was watching sockA and just closed while the user
	// was still looking at w1:p1 on the agents page (within lookTTL).
	acct := hostAccountID{fingerprint: env.fp, username: "testuser"}
	env.h.srv.corraldNotify.noteClosedSession("closed-sess-a", env.uid, acct, sockA)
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

	// After unlook on sockA, next transition on sockA alerts normally.
	env.h.srv.looks.end("closed-sess-a", "w1:p1", "look-a")
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p1",
		Workspace:  "ws-a",
		Agent:      "claude",
		Label:      "agent-a",
		TerminalID: "t-a",
		StateSeq:   2,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
	})
	gotA := waitNote(t, env.notes, 3*time.Second)
	if gotA.Note.Title != "agent-a finished" {
		t.Fatalf("expected alert for socket A after unlook, got %+v", gotA.Note)
	}

	// Badge count scoping: watching sockB on a DIFFERENT host (different SSH
	// host key) must NOT hide env.hostID's blocked agent on sockB.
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
	sessOther := startNotifySession(t, env, env.uid, hostOther.ID, hostOther.Name, sockB)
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

// 6. Delivery-time re-checks after async convo.tails read:
//   - disconnect during blocked -> done tail read -> no replacement sent
//   - agent resumes working during working -> done tail read -> no stale finished sent
//   - terminal session opens during working -> done tail read -> no corrald alert sent
func TestCorraldNotify_DeliveryTimeChecksAfterAsyncRead(t *testing.T) {
	// (a) Disconnect during blocked -> done async tail read -> no send.
	t.Run("blocked_to_done_disconnect", func(t *testing.T) {
		env := setupCorraldNotifyEnv(t, true)
		const sock = "/tmp/herdr-test/disc-b2d.sock"
		logPath := "/tmp/disc-b2d.jsonl"
		env.daemon.setTail(logPath, `{"type":"assistant","message":{"content":[{"type":"text","text":"After disconnect."}]}}`+"\n")

		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     sock,
			PaneID:     "w1:p1",
			Workspace:  "corral",
			Agent:      "claude",
			Label:      "d1",
			TerminalID: "t-d1",
			StateSeq:   1,
			From:       herdr.StatusWorking,
			To:         herdr.StatusBlocked,
		})
		_ = waitNote(t, env.notes, 3*time.Second)

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		env.daemon.setOnTails(func([]string) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		})

		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     sock,
			PaneID:     "w1:p1",
			Workspace:  "corral",
			Agent:      "claude",
			Label:      "d1",
			TerminalID: "t-d1",
			StateSeq:   2,
			From:       herdr.StatusBlocked,
			To:         herdr.StatusDone,
			LogPath:    logPath,
		})
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for convo.tails")
		}
		env.h.srv.corrald.DetachHost(env.hostID)
		close(release)
		assertNoNote(t, env.notes, 250*time.Millisecond)
		if env.h.srv.agentsWaiting(env.uid) != 0 {
			t.Fatalf("expected agentsWaiting=0 after disconnect, got %d", env.h.srv.agentsWaiting(env.uid))
		}
	})

	// (b) Agent resumes working during working -> done async tail read -> no send.
	t.Run("working_to_done_resumed", func(t *testing.T) {
		env := setupCorraldNotifyEnv(t, true)
		const sock = "/tmp/herdr-test/resumed.sock"
		logPath := "/tmp/resumed.jsonl"
		env.daemon.setTail(logPath, `{"type":"assistant","message":{"content":[{"type":"text","text":"Stale turn."}]}}`+"\n")

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		env.daemon.setOnTails(func([]string) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		})

		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     sock,
			PaneID:     "w1:p1",
			Workspace:  "corral",
			Agent:      "claude",
			Label:      "busy",
			TerminalID: "t-busy",
			StateSeq:   1,
			From:       herdr.StatusWorking,
			To:         herdr.StatusDone,
			LogPath:    logPath,
		})
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for convo.tails")
		}
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     sock,
			PaneID:     "w1:p1",
			Workspace:  "corral",
			Agent:      "claude",
			Label:      "busy",
			TerminalID: "t-busy",
			StateSeq:   2,
			From:       herdr.StatusDone,
			To:         herdr.StatusWorking,
		})
		time.Sleep(50 * time.Millisecond)
		close(release)
		assertNoNote(t, env.notes, 250*time.Millisecond)
	})

	// (c) Terminal session opens during working -> done async tail read -> no send.
	t.Run("working_to_done_session_opened", func(t *testing.T) {
		env := setupCorraldNotifyEnv(t, true)
		const sock = "/tmp/herdr-test/sess-open.sock"
		logPath := "/tmp/sess-open.jsonl"
		env.daemon.setTail(logPath, `{"type":"assistant","message":{"content":[{"type":"text","text":"Done text."}]}}`+"\n")

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		env.daemon.setOnTails(func([]string) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		})

		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     sock,
			PaneID:     "w1:p1",
			Workspace:  "corral",
			Agent:      "claude",
			Label:      "opened",
			TerminalID: "t-open",
			StateSeq:   1,
			From:       herdr.StatusWorking,
			To:         herdr.StatusDone,
			LogPath:    logPath,
		})
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for convo.tails")
		}
		_ = startNotifySession(t, env, env.uid, env.hostID, env.hostName, "")
		close(release)
		assertNoNote(t, env.notes, 250*time.Millisecond)
	})
}

// 7. Background sub-agents (p2c-b #5 / Requirement C): when "done" is held
// because pendingBackgroundAgentCount > 0, corrald schedules periodic
// convo.tails re-checks and sends "finished" once the count reaches 0 while
// still done — WITHOUT requiring a second working -> done event — and stops on
// disconnect, state change, or user change.
func TestCorraldNotify_BgSubagentRecheckAndStopConditions(t *testing.T) {
	origInterval := corraldBgRecheckInterval
	origMaxWait := corraldBgRecheckMaxWait
	corraldBgRecheckInterval = 30 * time.Millisecond
	corraldBgRecheckMaxWait = 5 * time.Second
	t.Cleanup(func() {
		corraldBgRecheckInterval = origInterval
		corraldBgRecheckMaxWait = origMaxWait
	})

	tailRunning := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Dispatched two subagents."}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"u-turn-1","pendingBackgroundAgentCount":2}`,
	}, "\n") + "\n"
	tailCompleted := tailRunning + strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"<task-notification>\n<task-id>bg-1</task-id>\n<status>completed</status>\n<summary>Agent \"w1\" finished</summary>\n</task-notification>"}}`,
		`{"type":"user","message":{"role":"user","content":"<task-notification>\n<task-id>bg-2</task-id>\n<status>completed</status>\n<summary>Agent \"w2\" finished</summary>\n</task-notification>"}}`,
	}, "\n") + "\n"

	// (a) Single working -> done held while pendingBackgroundAgentCount=2, then
	// log updates to 0 pending without any second agent.status -> re-check sends "finished"!
	t.Run("sends_done_without_second_transition", func(t *testing.T) {
		env := setupCorraldNotifyEnv(t, true)
		const sock = "/tmp/herdr-test/bg-recheck.sock"
		logPath := "/tmp/bg-recheck.jsonl"
		env.daemon.setTail(logPath, tailRunning)

		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     sock,
			PaneID:     "w1:p1",
			Workspace:  "corral",
			Agent:      "claude",
			Label:      "bg-agent",
			TerminalID: "t-bg1",
			StateSeq:   1,
			From:       herdr.StatusWorking,
			To:         herdr.StatusDone,
			LogPath:    logPath,
		})
		assertNoNote(t, env.notes, 120*time.Millisecond)

		// Subagents finish in the transcript; NO second working -> done event emitted!
		env.daemon.setTail(logPath, tailCompleted)

		got := waitNote(t, env.notes, 3*time.Second)
		if got.Note.Title != "bg-agent finished" || !strings.Contains(got.Note.Body, "Dispatched two subagents.") {
			t.Fatalf("expected finished alert from bg re-check, got %+v", got.Note)
		}
		assertNoNote(t, env.notes, 150*time.Millisecond)
	})

	// (b) Stops on disconnect, state change, and user loss/disable.
	t.Run("stops_on_disconnect_state_change_and_user_change", func(t *testing.T) {
		env := setupCorraldNotifyEnv(t, true)
		const sock = "/tmp/herdr-test/bg-stop.sock"

		// Sub-test 1: state change (done -> working) cancels re-check.
		lp1 := "/tmp/bg-stop-1.jsonl"
		env.daemon.setTail(lp1, tailRunning)
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     sock,
			PaneID:     "w1:p1",
			Workspace:  "corral",
			Agent:      "claude",
			Label:      "bg-s1",
			TerminalID: "t-s1",
			StateSeq:   1,
			From:       herdr.StatusWorking,
			To:         herdr.StatusDone,
			LogPath:    lp1,
		})
		time.Sleep(60 * time.Millisecond)
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     sock,
			PaneID:     "w1:p1",
			Workspace:  "corral",
			Agent:      "claude",
			Label:      "bg-s1",
			TerminalID: "t-s1",
			StateSeq:   2,
			From:       herdr.StatusDone,
			To:         herdr.StatusWorking,
		})
		time.Sleep(50 * time.Millisecond)
		env.daemon.setTail(lp1, tailCompleted)
		assertNoNote(t, env.notes, 150*time.Millisecond)

		// Sub-test 2: user loss (dropUser) cancels re-check.
		lp2 := "/tmp/bg-stop-2.jsonl"
		env.daemon.setTail(lp2, tailRunning)
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     sock,
			PaneID:     "w1:p2",
			Workspace:  "corral",
			Agent:      "claude",
			Label:      "bg-s2",
			TerminalID: "t-s2",
			StateSeq:   1,
			From:       herdr.StatusWorking,
			To:         herdr.StatusDone,
			LogPath:    lp2,
		})
		time.Sleep(60 * time.Millisecond)
		env.h.srv.corraldNotify.dropUser(env.uid)
		env.daemon.setTail(lp2, tailCompleted)
		assertNoNote(t, env.notes, 150*time.Millisecond)

		// Sub-test 3: host disconnect cancels re-check.
		lp3 := "/tmp/bg-stop-3.jsonl"
		env.daemon.setTail(lp3, tailRunning)
		env.daemon.emitStatus(proto.AgentStatusEventData{
			Socket:     sock,
			PaneID:     "w1:p3",
			Workspace:  "corral",
			Agent:      "claude",
			Label:      "bg-s3",
			TerminalID: "t-s3",
			StateSeq:   1,
			From:       herdr.StatusWorking,
			To:         herdr.StatusDone,
			LogPath:    lp3,
		})
		time.Sleep(60 * time.Millisecond)
		env.h.srv.corrald.DetachHost(env.hostID)
		env.daemon.setTail(lp3, tailCompleted)
		assertNoNote(t, env.notes, 150*time.Millisecond)
	})
}

// 8. Corrald wait-alert records are completely separate from terminal
// waitAlerts, dropped on disconnect/removal/user loss, and bounded by TTL & cap.
func TestCorraldNotify_WaitsDroppedAndBounded(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sock = "/tmp/herdr-test/waits.sock"
	acct := hostAccountID{fingerprint: env.fp, username: "testuser"}

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "ephemeral",
		TerminalID: "t-w1",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	_ = waitNote(t, env.notes, 3*time.Second)

	key := corraldAgentKey{userID: env.uid, acct: acct, socket: sock, paneID: "w1:p1"}
	env.h.srv.corraldNotify.waitMu.Lock()
	_, inCorraldWaits := env.h.srv.corraldNotify.waits[key]
	env.h.srv.corraldNotify.waitMu.Unlock()
	if !inCorraldWaits {
		t.Fatal("expected wait record in corraldNotify.waits")
	}
	env.h.srv.waitAlerts.mu.Lock()
	termLen := len(env.h.srv.waitAlerts.sent) + len(env.h.srv.waitAlerts.waiting)
	env.h.srv.waitAlerts.mu.Unlock()
	if termLen != 0 {
		t.Fatalf("corrald path must not write to terminal waitAlerts, got %d entries", termLen)
	}

	// Disconnect drops corrald wait records.
	env.h.srv.corrald.DetachHost(env.hostID)
	env.h.srv.corraldNotify.waitMu.Lock()
	_, afterDisc := env.h.srv.corraldNotify.waits[key]
	env.h.srv.corraldNotify.waitMu.Unlock()
	if afterDisc {
		t.Fatal("expected corrald wait record dropped on host disconnect")
	}

	// Capacity cap and TTL prune corrald waits without touching terminal waitAlerts.
	origTTL, origMax := corraldWaitTTL, corraldWaitMax
	corraldWaitTTL = 50 * time.Millisecond
	corraldWaitMax = 3
	t.Cleanup(func() {
		corraldWaitTTL = origTTL
		corraldWaitMax = origMax
	})

	var cn corraldNotifier
	for i := 0; i < 6; i++ {
		k := corraldAgentKey{userID: 1, acct: acct, socket: sock, paneID: "w1:p" + string(rune('1'+i))}
		seq := cn.beginWait(k, "tag-"+k.paneID)
		cn.sendWait(k, seq, func() bool { return true })
	}
	cn.waitMu.Lock()
	gotCap := len(cn.waits)
	cn.waitMu.Unlock()
	if gotCap > 3 {
		t.Fatalf("expected corrald waits capped at 3, got %d", gotCap)
	}

	time.Sleep(70 * time.Millisecond)
	kFresh := corraldAgentKey{userID: 1, acct: acct, socket: sock, paneID: "w1:p9"}
	seqFresh := cn.beginWait(kFresh, "tag-fresh")
	cn.sendWait(kFresh, seqFresh, func() bool { return true })
	cn.waitMu.Lock()
	gotAfterTTL := len(cn.waits)
	_, hasFresh := cn.waits[kFresh]
	cn.waitMu.Unlock()
	if gotAfterTTL != 1 || !hasFresh {
		t.Fatalf("expected TTL to expire old corrald waits leaving only fresh (len=%d fresh=%v)", gotAfterTTL, hasFresh)
	}
}

// 9. User settings respected & two sockets with same pane ID independent.
func TestCorraldNotify_SettingsAndIndependentSockets(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sockA = "/tmp/herdr-test/ind-a.sock"
	const sockB = "/tmp/herdr-test/ind-b.sock"

	// Two sockets with same pane ID (no TerminalID/StateSeq) -> independent alerts, distinct tags.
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

	// chime="off" -> finished alert has Quiet=true.
	if err := env.h.store.SaveUserSettings(context.Background(), env.uid, `{"webhook":"`+env.hookURL+`","chime":"off"}`); err != nil {
		t.Fatal(err)
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p4",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "quiet-agent",
		TerminalID: "t-q",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
	})
	gotQ := waitNote(t, env.notes, 3*time.Second)
	if !gotQ.Note.Quiet {
		t.Fatalf("expected Quiet=true when chime=off, got %+v", gotQ.Note)
	}

	// Clearing webhook (no push subscriptions) suppresses pushes and unsubscribes agent.watch.
	if err := env.h.store.SaveUserSettings(context.Background(), env.uid, `{"webhook":""}`); err != nil {
		t.Fatal(err)
	}
	env.h.srv.reconcileCorraldWatchForUser(env.uid)
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p4",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "quiet-agent",
		TerminalID: "t-q",
		StateSeq:   2,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
	select {
	case <-env.daemon.unwatchCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected agent.unwatch after user disabled all notifications")
	}

	// Pausing corrald suppresses corrald pushes even if webhook is re-enabled.
	if err := env.h.store.SaveUserSettings(context.Background(), env.uid, `{"webhook":"`+env.hookURL+`"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.h.store.SetCorraldUserPaused(context.Background(), env.hostID, env.uid, true); err != nil {
		t.Fatal(err)
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p5",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "paused-agent",
		TerminalID: "t-p",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
}
