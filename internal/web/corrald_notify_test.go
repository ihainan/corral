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
	h.srv.onNotifySend = func(userID int64, note notify.Note) {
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

	// Enable webhook notification for admin.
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
		t.Fatal("timed out waiting for notification")
		return capturedNote{}
	}
}

func assertNoNote(t *testing.T, ch <-chan capturedNote, wait time.Duration) {
	t.Helper()
	select {
	case n := <-ch:
		t.Fatalf("unexpected notification sent: %+v", n)
	case <-time.After(wait):
	}
}

// 1. No browsers open and no terminal session running: corrald agent.status
// delivers "needs you", "no longer waits" replacement, and "finished" alerts
// with consistent content, same per-agent tag, and /agents URL.
func TestCorraldNotifyWithoutBrowsersOrTerminalSession(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/default.sock"

	// Confirm zero running terminal sessions and zero browser event sockets.
	if got := env.h.srv.terms.Running(env.uid, env.hostID); len(got) != 0 {
		t.Fatalf("expected 0 terminal sessions, got %d", len(got))
	}

	// Set a Claude log tail so "finished" includes the agent's last words.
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
		t.Fatalf("expected audible finished alert opening /agents (default chime on), got %+v", n1.Note)
	}

	// Verify real webhook HTTP delivery occurred.
	select {
	case wh := <-env.webhooks:
		if wh.Title != "phase2c finished" || wh.URL != "/agents" {
			t.Fatalf("unexpected webhook payload: %+v", wh)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for webhook delivery")
	}

	// (b) working -> blocked ("needs you", same tag replaces earlier alert,
	// Distinct: true passes Notifier's 20s burst-collapse window).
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
	if n2.Note.URL != "/agents" || n2.Note.Quiet || !n2.Note.Distinct {
		t.Fatalf("unexpected blocked note fields: %+v", n2.Note)
	}
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// (c) blocked -> working (replaces earlier alert silently on same tag)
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

// 2. When a live herdr terminal session is already watching the same herdr
// server, corrald does NOT duplicate the notification; the terminal-session
// herdr path wins.
func TestCorraldNotifyDedupWhenTerminalSessionActive(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/active.sock"

	// Start a live terminal session owned by admin on env.hostID watching herdrSock.
	res, err := env.h.srv.terms.Reserve(env.uid)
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
	sess, err := env.h.srv.terms.Start(context.Background(), res, env.uid, env.hostID, env.hostName, sessCl, term.StartOptions{
		Persistence: "herdr",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close("test done") })
	env.h.srv.herdrSocks.set(sess.ID, herdrSock)

	hostRec, err := env.h.store.Host(context.Background(), env.uid, env.hostID)
	if err != nil {
		t.Fatal(err)
	}

	// Both Path A (terminal herdr watcher) and Path B (corrald) observe the same
	// working -> done transition.
	env.h.srv.onHerdrTransition(sess, hostRec, herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p2",
			Agent:       "claude",
			Label:       "worker",
			AgentStatus: herdr.StatusDone,
			TerminalID:  "term-2",
			StateSeq:    5,
		},
		Workspace: "corral",
		From:      herdr.StatusWorking,
		To:        herdr.StatusDone,
	})
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p2",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "worker",
		TerminalID: "term-2",
		StateSeq:   5,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
	})

	got := waitNote(t, env.notes, 3*time.Second)
	wantURL := agentAddress(sess.ID, "w1:p2")
	if got.Note.URL != wantURL {
		t.Fatalf("expected terminal-session path URL %q, got %q", wantURL, got.Note.URL)
	}
	assertNoNote(t, env.notes, 250*time.Millisecond)

	// Even if the terminal session closes immediately after Path A handled the
	// transition and corrald delivers the same (TerminalID, StateSeq) right
	// afterward, cross-path dedup suppresses the duplicate.
	env.h.srv.herdrSocks.set(sess.ID, "")
	sess.Close("reaped")
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p2",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "worker",
		TerminalID: "term-2",
		StateSeq:   5,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
	})
	assertNoNote(t, env.notes, 250*time.Millisecond)
}

// 3. When the user is currently looking at the agent pane, corrald does NOT push.
func TestCorraldNotifySuppressedWhileLookingAtAgent(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/look.sock"

	// Open a running session on env.hostID (without herdrSocks matching herdrSock,
	// so Path B is the active path) and mark pane w1:p3 as actively looked at.
	res, err := env.h.srv.terms.Reserve(env.uid)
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
	sess, err := env.h.srv.terms.Start(context.Background(), res, env.uid, env.hostID, env.hostName, sessCl, term.StartOptions{
		Persistence: "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close("test done") })

	env.h.srv.looks.note(sess.ID, "w1:p3", "look-1")
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p3",
		Workspace:  "corral",
		Agent:      "codex",
		Label:      "reviewer",
		TerminalID: "term-3",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)

	// Once the user stops looking, the next transition notifies normally.
	env.h.srv.looks.end(sess.ID, "w1:p3", "look-1")
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p3",
		Workspace:  "corral",
		Agent:      "codex",
		Label:      "reviewer",
		TerminalID: "term-3",
		StateSeq:   2,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
	})
	got := waitNote(t, env.notes, 3*time.Second)
	if got.Note.Title != "reviewer finished" {
		t.Fatalf("unexpected note after unlook: %+v", got.Note)
	}
}

// 4. User notification settings are respected:
//   - chime="off" makes "finished" notifications quiet (matching onHerdrTransition)
//   - clearing webhook + having no push subscriptions suppresses pushes and unsubscribes agent.watch
//   - pausing corrald on the host suppresses corrald pushes
func TestCorraldNotifyRespectsUserSettings(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/prefs.sock"

	// (a) chime="off" -> finished alert has Quiet=true.
	if err := env.h.store.SaveUserSettings(context.Background(), env.uid, `{"webhook":"`+env.hookURL+`","chime":"off"}`); err != nil {
		t.Fatal(err)
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p4",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "quiet-agent",
		TerminalID: "term-4",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
	})
	got := waitNote(t, env.notes, 3*time.Second)
	if !got.Note.Quiet {
		t.Fatalf("expected Quiet=true when chime=off, got %+v", got.Note)
	}

	// (b) User disables notifications (no push subscriptions and webhook cleared):
	// no alerts sent, and background agent.watch unsubscribes after grace delay.
	if err := env.h.store.SaveUserSettings(context.Background(), env.uid, `{"webhook":""}`); err != nil {
		t.Fatal(err)
	}
	env.h.srv.reconcileCorraldWatchForUser(env.uid)

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p4",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "quiet-agent",
		TerminalID: "term-4",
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

	// (c) Re-enable webhook, then pause corrald for this user -> no corrald pushes.
	if err := env.h.store.SaveUserSettings(context.Background(), env.uid, `{"webhook":"`+env.hookURL+`"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.h.store.SetCorraldUserPaused(context.Background(), env.hostID, env.uid, true); err != nil {
		t.Fatal(err)
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p5",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "paused-agent",
		TerminalID: "term-5",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
}

// 5. After gateway disconnects from the host, no corrald notifications are sent
// and offline waiting badge state is cleared.
func TestCorraldNotifyStopsAfterGatewayDisconnect(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/disc.sock"

	// Put one agent into blocked so agentsWaiting == 1.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p6",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "disc-agent",
		TerminalID: "term-6",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	_ = waitNote(t, env.notes, 3*time.Second)
	if env.h.srv.agentsWaiting(env.uid) != 1 {
		t.Fatalf("expected agentsWaiting=1 before disconnect, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Detach host (simulating gateway disconnect / teardown).
	env.h.srv.corrald.DetachHost(env.hostID)
	if env.h.srv.agentsWaiting(env.uid) != 0 {
		t.Fatalf("expected agentsWaiting=0 after disconnect, got %d", env.h.srv.agentsWaiting(env.uid))
	}

	// Emitting further events (or directly invoking onCorraldAgentStatus) must
	// not send any notifications once disconnected.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p6",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "disc-agent",
		TerminalID: "term-6",
		StateSeq:   2,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
	})
	env.h.srv.onCorraldAgentStatus([]gw.HostUserRef{{HostID: env.hostID, UserID: env.uid}}, proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p6",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "disc-agent",
		TerminalID: "term-6",
		StateSeq:   3,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
}

// 6. Hosts without corrald enabled are completely unaffected: corrald never
// subscribes or pushes, while existing terminal-session herdr notifications
// continue to work identically.
func TestCorraldDisabledHostUnaffected(t *testing.T) {
	env := setupCorraldNotifyEnv(t, false)
	const herdrSock = "/tmp/herdr-test/nocorrald.sock"

	// Connecting SSH on a host where corrald is NOT enabled must not subscribe watch.
	env.h.srv.corrald.OnHostConnected(context.Background(), env.uid, env.hostID, "admin", env.fp, "testuser", env.sshCl)
	time.Sleep(80 * time.Millisecond)
	if got := env.daemon.watchCalls.Load(); got != 0 {
		t.Fatalf("expected 0 agent.watch calls on corrald-disabled host, got %d", got)
	}
	if env.h.srv.corrald.IsAgentStatusEligible(env.uid, env.hostID) {
		t.Fatal("corrald-disabled host must not be eligible for agent status notifications")
	}

	// Stray onCorraldAgentStatus for a disabled host must be ignored.
	env.h.srv.onCorraldAgentStatus([]gw.HostUserRef{{HostID: env.hostID, UserID: env.uid}}, proto.AgentStatusEventData{
		Socket: herdrSock,
		PaneID: "w1:p9",
		Agent:  "claude",
		From:   herdr.StatusWorking,
		To:     herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 150*time.Millisecond)

	// Existing terminal-session herdr notification still works identically.
	res, err := env.h.srv.terms.Reserve(env.uid)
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
	sess, err := env.h.srv.terms.Start(context.Background(), res, env.uid, env.hostID, env.hostName, sessCl, term.StartOptions{
		Persistence: "herdr",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close("test done") })
	hostRec, err := env.h.store.Host(context.Background(), env.uid, env.hostID)
	if err != nil {
		t.Fatal(err)
	}
	env.h.srv.onHerdrTransition(sess, hostRec, herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p9",
			Agent:       "claude",
			Label:       "legacy",
			AgentStatus: herdr.StatusDone,
		},
		Workspace: "corral",
		From:      herdr.StatusWorking,
		To:        herdr.StatusDone,
	})
	got := waitNote(t, env.notes, 3*time.Second)
	if got.Note.Title != "legacy finished" || got.Note.URL != agentAddress(sess.ID, "w1:p9") {
		t.Fatalf("unexpected legacy herdr notification: %+v", got.Note)
	}
}
