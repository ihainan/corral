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

	// Open a running session on env.hostID watching herdrSock and mark pane w1:p3
	// as actively looked at.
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
	wantLegacyTag := waitTagPrefix(sess.ID) + "w1-p9"
	if got.Note.Title != "legacy finished" || got.Note.URL != agentAddress(sess.ID, "w1:p9") || got.Note.Tag != wantLegacyTag {
		t.Fatalf("unexpected legacy herdr notification (want tag %q): %+v", wantLegacyTag, got.Note)
	}
}

// startNotifySession opens a live terminal session in env for hostID/hostName
// and registers its herdr socket if socket != "".
func startNotifySession(t *testing.T, env *corraldNotifyEnv, hostID int64, hostName, socket string) *term.Session {
	t.Helper()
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
	sess, err := env.h.srv.terms.Start(context.Background(), res, env.uid, hostID, hostName, sessCl, term.StartOptions{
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

// Item #1 (corrald_notify.go:370): blocked -> done async log tail read must
// re-check host connectivity before calling replaceAlert; no send after disconnect.
func TestCorraldFix1_Item1_BlockedToDoneNoSendAfterDisconnect(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/item1.sock"
	logPath := "/tmp/item1-claude.jsonl"
	env.daemon.setTail(logPath, `{"type":"assistant","message":{"content":[{"type":"text","text":"Done after disconnect."}]}}`+"\n")

	// Enter blocked -> 1 alert sent and tracked in waitAlerts.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "item1",
		TerminalID: "t-item1",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	_ = waitNote(t, env.notes, 3*time.Second)

	tailsEntered := make(chan struct{}, 1)
	tailsRelease := make(chan struct{})
	env.daemon.setOnTails(func([]string) {
		select {
		case tailsEntered <- struct{}{}:
		default:
		}
		<-tailsRelease
	})

	// Emit blocked -> done; pause inside convo.tails RPC.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "item1",
		TerminalID: "t-item1",
		StateSeq:   2,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusDone,
		LogPath:    logPath,
	})

	select {
	case <-tailsEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for convo.tails during blocked -> done")
	}

	// Disconnect host BEFORE the tail read completes.
	env.h.srv.corrald.DetachHost(env.hostID)
	close(tailsRelease)

	// Delivery-time rule: no replacement notification after disconnect.
	assertNoNote(t, env.notes, 250*time.Millisecond)
}

// Item #2 (corrald_notify.go:280): looking-at-it suppression must be scoped to
// (host account, socket, pane); viewing w1:p1 on socket A must NOT suppress
// w1:p1 on socket B of the same host.
func TestCorraldFix1_Item2_LookingAtItScopedToSocket(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sockA = "/tmp/herdr-test/sock-a.sock"
	const sockB = "/tmp/herdr-test/sock-b.sock"

	sessA := startNotifySession(t, env, env.hostID, env.hostName, sockA)
	env.h.srv.looks.note(sessA.ID, "w1:p1", "look-sock-a")

	// Socket A's w1:p1 is currently looked at -> suppressed.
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

	// Socket B's w1:p1 on the SAME host is NOT looked at -> must notify!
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
}

// Item #3 (notify.go:424): if a terminal session closes during waitScreenDelay
// (while reading the waiting screen), corrald must still deliver the alert so
// the user gets 1 alert (not 0), whether corrald reported before or after close.
func TestCorraldFix1_Item3_SessionCloseDuringScreenReadDeliversOnce(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	origDelay := waitScreenDelay
	waitScreenDelay = 400 * time.Millisecond
	t.Cleanup(func() { waitScreenDelay = origDelay })

	hostRec, err := env.h.store.Host(context.Background(), env.uid, env.hostID)
	if err != nil {
		t.Fatal(err)
	}

	// Subcase A: Terminal starts screen read -> corrald reports same transition
	// while terminal is in-flight -> terminal session closes mid-read -> corrald
	// fallback delivers exactly 1 alert.
	const sockA = "/tmp/herdr-test/item3a.sock"
	sessA := startNotifySession(t, env, env.hostID, env.hostName, sockA)
	env.h.srv.onHerdrTransition(sessA, hostRec, herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p1",
			Agent:       "claude",
			Label:       "handoff-a",
			AgentStatus: herdr.StatusBlocked,
			TerminalID:  "t-3a",
			StateSeq:    1,
		},
		Workspace: "corral",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockA,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "handoff-a",
		TerminalID: "t-3a",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
		ScreenText: "──────────\n Approve A?\n ❯ 1. Yes\n   2. No",
	})
	time.Sleep(40 * time.Millisecond)
	sessA.Close("session closed during screen read")
	env.h.srv.endSessionAlerts(sessA)

	nA := waitNote(t, env.notes, 3*time.Second)
	if nA.Note.Title != "handoff-a needs you" || !strings.Contains(nA.Note.Body, "Approve A?") {
		t.Fatalf("subcase A: expected corrald fallback alert, got %+v", nA.Note)
	}
	assertNoNote(t, env.notes, 500*time.Millisecond)

	// Subcase B: Terminal starts screen read -> session closes BEFORE corrald
	// reports -> corrald then reports the same transition -> still delivers 1 alert.
	const sockB = "/tmp/herdr-test/item3b.sock"
	sessB := startNotifySession(t, env, env.hostID, env.hostName, sockB)
	env.h.srv.onHerdrTransition(sessB, hostRec, herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p2",
			Agent:       "claude",
			Label:       "handoff-b",
			AgentStatus: herdr.StatusBlocked,
			TerminalID:  "t-3b",
			StateSeq:    1,
		},
		Workspace: "corral",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	time.Sleep(40 * time.Millisecond)
	sessB.Close("session closed before corrald arrived")
	env.h.srv.endSessionAlerts(sessB)
	time.Sleep(40 * time.Millisecond)

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sockB,
		PaneID:     "w1:p2",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "handoff-b",
		TerminalID: "t-3b",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
		ScreenText: "──────────\n Approve B?\n ❯ 1. Yes\n   2. No",
	})
	nB := waitNote(t, env.notes, 3*time.Second)
	if nB.Note.Title != "handoff-b needs you" || !strings.Contains(nB.Note.Body, "Approve B?") {
		t.Fatalf("subcase B: expected corrald alert after session died, got %+v", nB.Note)
	}
	assertNoNote(t, env.notes, 250*time.Millisecond)
}

// Item #4 (corrald_notify.go:261): registering herdrSocks before watchHerdr's
// first snapshot must NOT suppress corrald transitions (there is no "covered"
// check).
func TestCorraldFix1_Item4_TransitionBeforeFirstHerdrSnapshotNotMissed(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/item4.sock"

	sess := startNotifySession(t, env, env.hostID, env.hostName, herdrSock)
	// Simulate watchHerdr having registered the socket and server before its
	// first snapshot has arrived (LatestAt returns nil).
	env.h.srv.herdrSocks.setServer(sess.ID, "srv-item4", env.uid, func() (*herdr.Snapshot, time.Time) {
		return nil, time.Time{}
	}, nil)

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "early-bird",
		TerminalID: "t-4",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	got := waitNote(t, env.notes, 3*time.Second)
	if got.Note.Title != "early-bird needs you" {
		t.Fatalf("expected alert before first herdr snapshot, got %+v", got.Note)
	}
}

// Item #5 (corrald_notify.go:405): two host records pointing to the same
// remote account (same SSH host-key fingerprint + login user) must share one
// canonical agent identity, producing 1 alert and the exact same tag across
// both host records and both sources.
func TestCorraldFix1_Item5_TwoHostRecordsSameAccountOneAlertSameTag(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/item5.sock"

	// Create a second host record (alias) for the same user & same SSH host key.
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

	// (a) Corrald reports working -> blocked on the shared connection (attached to
	// both host1 and host2): must send 1 alert with canonical tag.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "shared-agent",
		TerminalID: "t-5",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	n1 := waitNote(t, env.notes, 3*time.Second)
	assertNoNote(t, env.notes, 150*time.Millisecond)

	// (b) Terminal session opened on host2 (alias) reports blocked -> working AND
	// corrald (primary host1) also reports it -> exactly 1 replacement on SAME tag!
	sess2 := startNotifySession(t, env, host2.ID, host2.Name, herdrSock)
	env.h.srv.onHerdrTransition(sess2, host2, herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p1",
			Agent:       "claude",
			Label:       "shared-agent",
			AgentStatus: herdr.StatusWorking,
			TerminalID:  "t-5",
			StateSeq:    2,
		},
		Workspace: "corral",
		From:      herdr.StatusBlocked,
		To:        herdr.StatusWorking,
	})
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "shared-agent",
		TerminalID: "t-5",
		StateSeq:   2,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusWorking,
	})
	n2 := waitNote(t, env.notes, 3*time.Second)
	if !n2.Note.Replace || n2.Note.Tag != n1.Note.Tag {
		t.Fatalf("expected replacement on canonical tag %q, got %+v", n1.Note.Tag, n2.Note)
	}
	assertNoNote(t, env.notes, 200*time.Millisecond)

	// (c) Terminal on host2 and corrald (primary host1) both report working -> done
	// on a second pane (avoiding Notifier's 20s per-tag minGap from step b) ->
	// exactly 1 alert, and its tag equals the canonical account-scoped tag!
	wantTagP2 := agentIdentityTag(hostAccountID{fingerprint: env.fp, username: "testuser"}, herdrSock, "w1:p2")
	env.h.srv.onHerdrTransition(sess2, host2, herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p2",
			Agent:       "claude",
			Label:       "shared-agent-2",
			AgentStatus: herdr.StatusDone,
			TerminalID:  "t-5b",
			StateSeq:    1,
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
		Label:      "shared-agent-2",
		TerminalID: "t-5b",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
	})
	n3 := waitNote(t, env.notes, 3*time.Second)
	if n3.Note.Tag != wantTagP2 {
		t.Fatalf("expected canonical tag %q on alias host, got %q", wantTagP2, n3.Note.Tag)
	}
	assertNoNote(t, env.notes, 250*time.Millisecond)
}

// Item #6 (corrald_notify.go:137): two herdr sockets on the same host with the
// same pane ID (even on older herdr without TerminalID/StateSeq) are completely
// independent — both send alerts with distinct tags, and rapid re-entry into
// blocked on one socket is never swallowed by a 5-second dedup window.
func TestCorraldFix1_Item6_TwoSocketsSamePaneIndependent(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sockA = "/tmp/herdr-test/old-a.sock"
	const sockB = "/tmp/herdr-test/old-b.sock"

	// Older herdr: no TerminalID, StateSeq == 0.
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

	// Rapid blocked -> working -> blocked on sockA within <1s (no 5s window!).
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:    sockA,
		PaneID:    "w1:p1",
		Workspace: "proj-a",
		Agent:     "claude",
		Label:     "alpha",
		From:      herdr.StatusBlocked,
		To:        herdr.StatusWorking,
	})
	_ = waitNote(t, env.notes, 3*time.Second) // replacement

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:    sockA,
		PaneID:    "w1:p1",
		Workspace: "proj-a",
		Agent:     "claude",
		Label:     "alpha",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	nA2 := waitNote(t, env.notes, 3*time.Second)
	if nA2.Note.Title != "alpha needs you" || nA2.Note.Tag != nA.Note.Tag {
		t.Fatalf("expected immediate second blocked alert on sockA, got %+v", nA2.Note)
	}
}

// Item #8 (corrald_notify.go:445): on working -> done, if the agent resumes
// working while corrald's async convo.tails read is in flight, the stale
// "finished" alert must NOT be sent.
func TestCorraldFix1_Item8_WorkingToDoneAbortsIfAgentResumesWorking(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/item8.sock"
	logPath := "/tmp/item8-claude.jsonl"
	env.daemon.setTail(logPath, `{"type":"assistant","message":{"content":[{"type":"text","text":"Old turn text."}]}}`+"\n")

	tailsEntered := make(chan struct{}, 1)
	tailsRelease := make(chan struct{})
	env.daemon.setOnTails(func([]string) {
		select {
		case tailsEntered <- struct{}{}:
		default:
		}
		<-tailsRelease
	})

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "busy-again",
		TerminalID: "t-8",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
		LogPath:    logPath,
	})

	select {
	case <-tailsEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for convo.tails on working -> done")
	}

	// Agent resumes working before the tail read finishes!
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "busy-again",
		TerminalID: "t-8",
		StateSeq:   2,
		From:       herdr.StatusDone,
		To:         herdr.StatusWorking,
	})
	// Wait briefly so the event is processed before releasing the tail read.
	time.Sleep(50 * time.Millisecond)
	close(tailsRelease)

	assertNoNote(t, env.notes, 250*time.Millisecond)
}

// Item #9 (corrald_notify.go:439): corrald working -> done must suppress
// "finished" while Claude's log reports pendingBackgroundAgentCount > 0, and
// deliver once the subagents complete (task-notification or count 0).
func TestCorraldFix1_Item9_CorraldSuppressesDoneWhileClaudeBgSubagentsRunning(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/item9.sock"
	logPath := "/tmp/item9-claude.jsonl"

	// Turn ended with 2 background subagents still running.
	tailRunning := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Dispatched two subagents."}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"u-turn-1","pendingBackgroundAgentCount":2}`,
	}, "\n") + "\n"
	env.daemon.setTail(logPath, tailRunning)

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "bg-claude",
		TerminalID: "t-9",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
		LogPath:    logPath,
	})
	assertNoNote(t, env.notes, 250*time.Millisecond)

	// Both background subagents finish via task-notification -> next done alerts!
	tailDone := tailRunning + strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"<task-notification>\n<task-id>bg-1</task-id>\n<status>completed</status>\n<summary>Agent \"worker-1\" finished</summary>\n</task-notification>"}}`,
		`{"type":"user","message":{"role":"user","content":"<task-notification>\n<task-id>bg-2</task-id>\n<status>completed</status>\n<summary>Agent \"worker-2\" finished</summary>\n</task-notification>"}}`,
	}, "\n") + "\n"
	env.daemon.setTail(logPath, tailDone)

	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "bg-claude",
		TerminalID: "t-9",
		StateSeq:   2,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
		LogPath:    logPath,
	})
	got := waitNote(t, env.notes, 3*time.Second)
	if got.Note.Title != "bg-claude finished" || !strings.Contains(got.Note.Body, "Dispatched two subagents.") {
		t.Fatalf("expected finished alert after subagents completed, got %+v", got.Note)
	}
}

// Item #10 (corrald_notify.go:288): session-less waitAlerts created without a
// terminal session are dropped on host disconnect/removal and bounded by TTL
// and max capacity.
func TestCorraldFix1_Item10_SessionlessWaitAlertsDroppedAndBounded(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const herdrSock = "/tmp/herdr-test/item10.sock"

	// (a) Session-less waitAlert created by corrald is dropped on disconnect.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "ephemeral",
		TerminalID: "t-10",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	n := waitNote(t, env.notes, 3*time.Second)
	tag := n.Note.Tag

	env.h.srv.waitAlerts.mu.Lock()
	_, hasWaitBefore := env.h.srv.waitAlerts.waiting[tag]
	_, hasSentBefore := env.h.srv.waitAlerts.sent[tag]
	env.h.srv.waitAlerts.mu.Unlock()
	if !hasWaitBefore || !hasSentBefore {
		t.Fatalf("expected session-less waitAlert tracked before disconnect (wait=%v sent=%v)", hasWaitBefore, hasSentBefore)
	}

	env.h.srv.corrald.DetachHost(env.hostID)

	env.h.srv.waitAlerts.mu.Lock()
	_, hasWaitAfter := env.h.srv.waitAlerts.waiting[tag]
	_, hasSentAfter := env.h.srv.waitAlerts.sent[tag]
	env.h.srv.waitAlerts.mu.Unlock()
	if hasWaitAfter || hasSentAfter {
		t.Fatalf("expected session-less waitAlert dropped on disconnect (wait=%v sent=%v)", hasWaitAfter, hasSentAfter)
	}

	// (b) Capacity cap and TTL prune stale session-less waitAlerts.
	origTTL, origMax := waitAlertTTL, waitAlertMax
	waitAlertTTL = 50 * time.Millisecond
	waitAlertMax = 3
	t.Cleanup(func() {
		waitAlertTTL = origTTL
		waitAlertMax = origMax
	})

	var wa waitAlerts
	acct := hostAccountID{fingerprint: "SHA256:cap", username: "u"}
	for i := 0; i < 6; i++ {
		tg := "herdr-cap-" + string(rune('a'+i))
		w := wa.beginFor(tg, 1, "", acct)
		wa.send(&waitAlert{tag: tg, wait: w, user: 1, acct: acct, pane: "w1:p1"}, func() bool { return true })
	}
	wa.mu.Lock()
	gotWait, gotSent := len(wa.waiting), len(wa.sent)
	wa.mu.Unlock()
	if gotWait > 3 || gotSent > 3 {
		t.Fatalf("expected waitAlerts capped at 3, got waiting=%d sent=%d", gotWait, gotSent)
	}

	time.Sleep(70 * time.Millisecond)
	// Trigger prune via a fresh beginFor -> all 3 older entries expire.
	wFresh := wa.beginFor("herdr-fresh", 1, "", acct)
	wa.send(&waitAlert{tag: "herdr-fresh", wait: wFresh, user: 1, acct: acct, pane: "w1:p2"}, func() bool { return true })
	wa.mu.Lock()
	gotWait, gotSent = len(wa.waiting), len(wa.sent)
	_, freshOK := wa.sent["herdr-fresh"]
	wa.mu.Unlock()
	if gotWait != 1 || gotSent != 1 || !freshOK {
		t.Fatalf("expected TTL to expire old entries leaving only fresh (wait=%d sent=%d fresh=%v)", gotWait, gotSent, freshOK)
	}
}

// Item #11 (corrald_notify.go:190): agentsWaiting badge count must scope
// covered herdr servers by (host account, socket) so watching
// /tmp/herdr/default.sock on Host A does NOT exclude Host B's
// /tmp/herdr/default.sock.
func TestCorraldFix1_Item11_AgentsWaitingScopedToHostAccountAndSocket(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	const sharedSockPath = "/tmp/herdr/default.sock"

	// Host B (env.hostID) has 1 blocked agent on sharedSockPath via corrald.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     sharedSockPath,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "host-b-agent",
		TerminalID: "t-11",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	_ = waitNote(t, env.notes, 3*time.Second)

	// Host A is a DIFFERENT host (different SSH fingerprint) whose terminal
	// session watches the exact same socket path /tmp/herdr/default.sock with 0
	// blocked panes.
	hostA, err := env.h.store.CreateHost(context.Background(), &store.Host{
		OwnerID:  env.uid,
		Name:     "host-a",
		Address:  "10.0.0.2",
		Port:     22,
		Username: "testuser",
		Auth:     store.AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.h.store.PinHostKey(context.Background(), env.uid, hostA.ID, &store.HostKey{
		Fingerprint: "SHA256:different-host-a-key",
		KeyType:     "ssh-ed25519",
		KeyData:     []byte("fake-key-a"),
	}); err != nil {
		t.Fatal(err)
	}

	sessA := startNotifySession(t, env, hostA.ID, hostA.Name, sharedSockPath)
	snapA := &herdr.Snapshot{Panes: []herdr.Pane{{ID: "w1:p1", AgentStatus: herdr.StatusWorking}}}
	env.h.srv.herdrSocks.setServer(sessA.ID, "srv-host-a", env.uid, func() (*herdr.Snapshot, time.Time) {
		return snapA, time.Now()
	}, nil)
	env.h.srv.herdrSocks.setServerAccount(sessA.ID, hostAccountID{
		fingerprint: "SHA256:different-host-a-key",
		username:    "testuser",
	})

	// Host B's blocked agent MUST still be counted (badge == 1)!
	if got := env.h.srv.agentsWaiting(env.uid); got != 1 {
		t.Fatalf("expected agentsWaiting=1 (Host A must not mask Host B's same socket path), got %d", got)
	}

	// Now a terminal session on Host B ALSO watches sharedSockPath with a
	// snapshot showing the blocked pane: counted ONCE (not double-counted as 2).
	sessB := startNotifySession(t, env, env.hostID, env.hostName, sharedSockPath)
	snapB := &herdr.Snapshot{Panes: []herdr.Pane{{ID: "w1:p1", AgentStatus: herdr.StatusBlocked}}}
	env.h.srv.herdrSocks.setServer(sessB.ID, "srv-host-b", env.uid, func() (*herdr.Snapshot, time.Time) {
		return snapB, time.Now()
	}, nil)
	env.h.srv.herdrSocks.setServerAccount(sessB.ID, hostAccountID{
		fingerprint: env.fp,
		username:    "testuser",
	})

	if got := env.h.srv.agentsWaiting(env.uid); got != 1 {
		t.Fatalf("expected agentsWaiting=1 when both terminal snapshot and corrald see Host B's blocked pane, got %d", got)
	}
}

// Both sources reporting the same transition in EITHER order (terminal-first or
// corrald-first) produce exactly 1 alert with the same canonical agent tag, and
// cross-source leaving-blocked replaces the earlier alert on that same tag.
func TestCorraldFix1_BothSourcesEitherOrderOneAlertSameTag(t *testing.T) {
	env := setupCorraldNotifyEnv(t, true)
	origDelay := waitScreenDelay
	waitScreenDelay = 20 * time.Millisecond
	t.Cleanup(func() { waitScreenDelay = origDelay })

	const herdrSock = "/tmp/herdr-test/both-orders.sock"
	sess := startNotifySession(t, env, env.hostID, env.hostName, herdrSock)
	hostRec, err := env.h.store.Host(context.Background(), env.uid, env.hostID)
	if err != nil {
		t.Fatal(err)
	}

	wantTag := agentIdentityTag(hostAccountID{fingerprint: env.fp, username: "testuser"}, herdrSock, "w1:p1")

	// 1. Terminal first, then Corrald (working -> done) -> 1 alert, canonical tag.
	env.h.srv.onHerdrTransition(sess, hostRec, herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p1",
			Agent:       "claude",
			Label:       "dual",
			AgentStatus: herdr.StatusDone,
			TerminalID:  "t-dual",
			StateSeq:    1,
		},
		Workspace: "corral",
		From:      herdr.StatusWorking,
		To:        herdr.StatusDone,
	})
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "dual",
		TerminalID: "t-dual",
		StateSeq:   1,
		From:       herdr.StatusWorking,
		To:         herdr.StatusDone,
	})
	n1 := waitNote(t, env.notes, 3*time.Second)
	if n1.Note.Tag != wantTag {
		t.Fatalf("terminal-first: expected canonical tag %q, got %q", wantTag, n1.Note.Tag)
	}
	assertNoNote(t, env.notes, 200*time.Millisecond)

	// 2. Corrald first, then Terminal (working -> blocked) -> 1 alert, SAME canonical tag.
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "dual",
		TerminalID: "t-dual",
		StateSeq:   2,
		From:       herdr.StatusWorking,
		To:         herdr.StatusBlocked,
	})
	n2 := waitNote(t, env.notes, 3*time.Second)
	if n2.Note.Tag != wantTag {
		t.Fatalf("corrald-first: expected canonical tag %q, got %q", wantTag, n2.Note.Tag)
	}
	env.h.srv.onHerdrTransition(sess, hostRec, herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p1",
			Agent:       "claude",
			Label:       "dual",
			AgentStatus: herdr.StatusBlocked,
			TerminalID:  "t-dual",
			StateSeq:    2,
		},
		Workspace: "corral",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)

	// 3. Cross-source replacement: Terminal reports blocked -> working (replaces
	// corrald's earlier blocked alert on exact same tag!), then Corrald reports
	// the same blocked -> working -> no-op.
	env.h.srv.onHerdrTransition(sess, hostRec, herdr.Transition{
		Pane: herdr.Pane{
			ID:          "w1:p1",
			Agent:       "claude",
			Label:       "dual",
			AgentStatus: herdr.StatusWorking,
			TerminalID:  "t-dual",
			StateSeq:    3,
		},
		Workspace: "corral",
		From:      herdr.StatusBlocked,
		To:        herdr.StatusWorking,
	})
	n3 := waitNote(t, env.notes, 3*time.Second)
	if !n3.Note.Replace || n3.Note.Tag != wantTag {
		t.Fatalf("expected cross-source replacement on %q, got %+v", wantTag, n3.Note)
	}
	env.daemon.emitStatus(proto.AgentStatusEventData{
		Socket:     herdrSock,
		PaneID:     "w1:p1",
		Workspace:  "corral",
		Agent:      "claude",
		Label:      "dual",
		TerminalID: "t-dual",
		StateSeq:   3,
		From:       herdr.StatusBlocked,
		To:         herdr.StatusWorking,
	})
	assertNoNote(t, env.notes, 200*time.Millisecond)
}
