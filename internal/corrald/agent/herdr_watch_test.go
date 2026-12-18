//go:build linux

package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

type fakeLocalHerdr struct {
	sockPath string
	ln       net.Listener

	mu             sync.Mutex
	snap           herdrSnapshot
	rawSnapshot    json.RawMessage
	failSnapshot   bool
	onSnapshotFail func()
	screen         string
	onRead         func()
	subConn        []net.Conn
}

func startFakeLocalHerdr(t *testing.T, initSnap herdrSnapshot) *fakeLocalHerdr {
	t.Helper()
	dir, err := os.MkdirTemp("", "corral-hw-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "herdr.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sock, err)
	}
	fh := &fakeLocalHerdr{
		sockPath: sock,
		ln:       ln,
		snap:     initSnap,
	}
	t.Cleanup(func() {
		_ = ln.Close()
		fh.mu.Lock()
		for _, c := range fh.subConn {
			_ = c.Close()
		}
		fh.mu.Unlock()
	})
	go fh.acceptLoop()
	return fh
}

func (f *fakeLocalHerdr) acceptLoop() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handleConn(c)
	}
}

func (f *fakeLocalHerdr) handleConn(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var req struct {
			ID     string          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &req) != nil {
			return
		}
		switch req.Method {
		case "session.snapshot":
			f.mu.Lock()
			snap := f.snap
			rawSnap := f.rawSnapshot
			failSnap := f.failSnapshot
			failHook := f.onSnapshotFail
			f.mu.Unlock()
			if failSnap {
				resp, _ := json.Marshal(map[string]any{
					"id":    req.ID,
					"error": map[string]any{"code": "busy", "message": "temporary snapshot failure"},
				})
				_, _ = c.Write(append(resp, '\n'))
				if failHook != nil {
					failHook()
				}
				continue
			}
			if len(rawSnap) > 0 {
				resp, _ := json.Marshal(map[string]any{
					"id":     req.ID,
					"result": map[string]any{"snapshot": rawSnap},
				})
				_, _ = c.Write(append(resp, '\n'))
				continue
			}
			if snap.Workspaces == nil {
				snap.Workspaces = []herdrWorkspace{}
			}
			if snap.Panes == nil {
				snap.Panes = []herdrPane{}
			}
			resp, _ := json.Marshal(map[string]any{
				"id":     req.ID,
				"result": map[string]any{"snapshot": snap},
			})
			_, _ = c.Write(append(resp, '\n'))
		case "pane.read":
			f.mu.Lock()
			txt := f.screen
			hook := f.onRead
			f.mu.Unlock()
			if hook != nil {
				hook()
			}
			resp, _ := json.Marshal(map[string]any{
				"id":     req.ID,
				"result": map[string]any{"read": map[string]any{"text": txt}},
			})
			_, _ = c.Write(append(resp, '\n'))
		case "events.subscribe":
			resp, _ := json.Marshal(map[string]any{
				"id":     req.ID,
				"result": map[string]any{"ok": true},
			})
			_, _ = c.Write(append(resp, '\n'))
			f.mu.Lock()
			f.subConn = append(f.subConn, c)
			f.mu.Unlock()
			// Hold connection open until client or server closes it.
			_, _ = r.ReadByte()
			return
		default:
			resp, _ := json.Marshal(map[string]any{
				"id":    req.ID,
				"error": map[string]any{"code": "unknown_method", "message": req.Method},
			})
			_, _ = c.Write(append(resp, '\n'))
		}
	}
}

func (f *fakeLocalHerdr) update(snap herdrSnapshot, screen string) {
	f.mu.Lock()
	f.snap = snap
	f.screen = screen
	conns := append([]net.Conn(nil), f.subConn...)
	f.mu.Unlock()
	ev := []byte(`{"event":"pane.agent_status_changed","data":{}}` + "\n")
	for _, c := range conns {
		_, _ = c.Write(ev)
	}
}

func (f *fakeLocalHerdr) waitSubscriber(t *testing.T, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		n := len(f.subConn)
		f.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for herdr events.subscribe")
}

func TestHerdrStatusMonitorEmitsBlockedDoneAndGone(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "working",
			Agent:       "claude",
			Label:       "worker-1",
			Title:       "Working on task",
			TerminalID:  "term-abc",
			StateSeq:    1,
		}},
	})

	// Create a synthetic owned /proc/4242 entry referencing fh.sockPath via
	// HERDR_SOCKET_PATH + HERDR_PANE_ID and a valid Claude session log so
	// Watcher discovers the herdr socket and pane log purely from procRoot.
	clDir := filepath.Join(home, ".claude")
	projDir := filepath.Join(clDir, "projects", "-work")
	if err := os.MkdirAll(filepath.Join(clDir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sid := "11111111-2222-3333-4444-555555555555"
	logPath := filepath.Join(projDir, sid+".jsonl")
	if err := os.WriteFile(logPath, []byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"All checks passed."}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clDir, "sessions", "4242.json"), []byte(`{"sessionId":"`+sid+`","cwd":"/work","procStart":987654}`), 0o600); err != nil {
		t.Fatal(err)
	}

	pidDir := filepath.Join(procRoot, "4242")
	if err := os.MkdirAll(pidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "stat"), []byte("4242 (claude) S 1 4242 4242 0 4242 0 0 0 0 0 0 0 0 0 0 0 1 0 987654 0 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "comm"), []byte("claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte("claude\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	envData := strings.Join([]string{
		"HERDR_SOCKET_PATH=" + fh.sockPath,
		"HERDR_PANE_ID=w1:p1",
		"CLAUDE_CONFIG_DIR=" + clDir,
	}, "\x00") + "\x00"
	if err := os.WriteFile(filepath.Join(pidDir, "environ"), []byte(envData), 0o600); err != nil {
		t.Fatal(err)
	}

	val := NewPathValidator(home, uid, procRoot)
	loc, err := NewLocator(LocatorOptions{
		Home:     home,
		UID:      &uid,
		ProcRoot: procRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	herdrExec := NewHerdrExecutor(uid, loc.rd, val)

	statusCh := make(chan proto.AgentStatusEventData, 16)
	watcher := NewWatcher(WatchWatcherOptions{
		Locator:         loc,
		Validator:       val,
		Herdr:           herdrExec,
		PollInterval:    50 * time.Millisecond,
		HerdrKickSettle: 20 * time.Millisecond,
		HerdrRetryBase:  20 * time.Millisecond,
		Emit: func(eventName string, data any) (proto.Event, error) {
			if eventName == proto.EventAgentStatus {
				if ev, ok := data.(proto.AgentStatusEventData); ok {
					statusCh <- ev
				}
			}
			return proto.Event{Event: eventName}, nil
		},
	})
	defer watcher.Stop()

	sub := new(int)
	watcher.Subscribe(sub, nil)
	fh.waitSubscriber(t, 3*time.Second)

	// Baseline snapshot must NOT emit any status transition.
	select {
	case ev := <-statusCh:
		t.Fatalf("unexpected baseline event: %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}

	// 1. working -> blocked with screen prompt.
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "worker-1",
			Title:       "Confirm command",
			TerminalID:  "term-abc",
			StateSeq:    2,
		}},
	}, "──────────\n Run tests?\n ❯ 1. Yes\n   2. No")

	select {
	case ev := <-statusCh:
		if ev.Socket != fh.sockPath || ev.PaneID != "w1:p1" || ev.From != "working" || ev.To != "blocked" {
			t.Fatalf("unexpected blocked event: %+v", ev)
		}
		if ev.Workspace != "corral" || ev.Label != "worker-1" || ev.Agent != "claude" {
			t.Fatalf("missing metadata in blocked event: %+v", ev)
		}
		if !strings.Contains(ev.ScreenText, "Run tests?") {
			t.Fatalf("expected ScreenText with prompt, got %q", ev.ScreenText)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocked agent.status event")
	}

	// 2. blocked -> working.
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "working",
			Agent:       "claude",
			Label:       "worker-1",
			TerminalID:  "term-abc",
			StateSeq:    3,
		}},
	}, "")

	select {
	case ev := <-statusCh:
		if ev.From != "blocked" || ev.To != "working" {
			t.Fatalf("unexpected working event: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for working agent.status event")
	}

	// 3. working -> done (should include discovered LogPath and LogMtimeMs).
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "done",
			Agent:       "claude",
			Label:       "worker-1",
			Title:       "Finished refactor",
			TerminalID:  "term-abc",
			StateSeq:    4,
		}},
	}, "")

	select {
	case ev := <-statusCh:
		if ev.From != "working" || ev.To != "done" {
			t.Fatalf("unexpected done event: %+v", ev)
		}
		if ev.LogPath != logPath || ev.LogMtimeMs == 0 || ev.HostNowMs == 0 {
			t.Fatalf("expected LogPath=%q and timestamps, got %+v", logPath, ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for done agent.status event")
	}

	// 4. Pane removed -> emits gone.
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes:      nil,
	}, "")

	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.To != "gone" {
			t.Fatalf("unexpected gone event: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for gone agent.status event")
	}

	// 5. Unsubscribe cleanly stops herdr watch goroutines.
	st := watcher.Unsubscribe(sub)
	if st.Watching {
		t.Fatalf("expected watcher stopped after unsubscribe, got %+v", st)
	}
}

// Item #7: when multiple agent processes share HERDR_SOCKET_PATH/HERDR_PANE_ID
// (e.g. a parent Claude process plus direct or shell-wrapped child subagents),
// syncHerdrMonitoring must deterministically map the pane to the top-level
// agent process rather than iterating a map arbitrarily.
func TestSyncHerdrMonitoringPicksTopLevelAgentDeterministically(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	clDir := filepath.Join(home, ".claude")
	projDir := filepath.Join(clDir, "projects", "-work")
	if err := os.MkdirAll(filepath.Join(clDir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(t.TempDir(), "herdr.sock")

	writeProc := func(pid, ppid int, start, comm, sid string) string {
		pidStr := fmt.Sprintf("%d", pid)
		pidDir := filepath.Join(procRoot, pidStr)
		if err := os.MkdirAll(pidDir, 0o700); err != nil {
			t.Fatal(err)
		}
		statLine := fmt.Sprintf("%d (%s) S %d %d %d 0 %d 0 0 0 0 0 0 0 0 0 0 0 1 0 %s 0 0\n",
			pid, comm, ppid, pid, pid, pid, start)
		if err := os.WriteFile(filepath.Join(pidDir, "stat"), []byte(statLine), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pidDir, "comm"), []byte(comm+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte(comm+"\x00"), 0o600); err != nil {
			t.Fatal(err)
		}
		envData := strings.Join([]string{
			"HERDR_SOCKET_PATH=" + sock,
			"HERDR_PANE_ID=w1:p1",
			"CLAUDE_CONFIG_DIR=" + clDir,
		}, "\x00") + "\x00"
		if err := os.WriteFile(filepath.Join(pidDir, "environ"), []byte(envData), 0o600); err != nil {
			t.Fatal(err)
		}
		if sid == "" {
			return ""
		}
		lp := filepath.Join(projDir, sid+".jsonl")
		if err := os.WriteFile(lp, []byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		sessJSON := fmt.Sprintf(`{"sessionId":%q,"cwd":"/work","procStart":%s}`, sid, start)
		if err := os.WriteFile(filepath.Join(clDir, "sessions", pidStr+".json"), []byte(sessJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		return lp
	}

	// Intentionally give the parent a HIGHER PID (5000) than both child agents
	// (2000 direct child, 1500 shell-wrapped child via bash 3000) so simple
	// lowest-PID tie-breaking would pick the wrong process.
	parentLog := writeProc(5000, 1, "1000", "claude", "aaaaaaaa-1111-2222-3333-444444444444")
	_ = writeProc(2000, 5000, "1050", "claude", "bbbbbbbb-1111-2222-3333-444444444444")
	_ = writeProc(3000, 5000, "1055", "bash", "")
	_ = writeProc(1500, 3000, "1060", "claude", "cccccccc-1111-2222-3333-444444444444")

	val := NewPathValidator(home, uid, procRoot)
	loc, err := NewLocator(LocatorOptions{Home: home, UID: &uid, ProcRoot: procRoot})
	if err != nil {
		t.Fatal(err)
	}
	herdrExec := NewHerdrExecutor(uid, loc.rd, val)
	w := NewWatcher(WatchWatcherOptions{
		Locator:   loc,
		Validator: val,
		Herdr:     herdrExec,
		Emit:      func(eventName string, data any) (proto.Event, error) { return proto.Event{Event: eventName}, nil },
	})
	defer w.herdrMon.stopAll()

	w.seedProcesses()
	// Run syncHerdrMonitoring repeatedly to catch any non-deterministic map iteration.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for i := 0; i < 50; i++ {
		w.syncHerdrMonitoring(ctx)
		if got := w.lookupHerdrPaneLog(sock, "w1:p1"); got != parentLog {
			t.Fatalf("iteration %d: expected top-level parent log %q, got %q", i, parentLog, got)
		}
	}

	// If the top-level parent temporarily has no logPath yet, a child subagent's
	// logPath must NOT hijack the pane.
	ent := w.ownedProcs[5000]
	ent.logPath = ""
	w.ownedProcs[5000] = ent
	w.syncHerdrMonitoring(ctx)
	if got := w.lookupHerdrPaneLog(sock, "w1:p1"); got != "" {
		t.Fatalf("child subagent log %q must not replace top-level parent with empty logPath", got)
	}
}

// Verify emitTransition re-checks that the pane is still blocked after
// pane.read; if the pane moved back to working during the screen read, no stale
// blocked event is emitted.
func TestHerdrStatusMonitorAbortsBlockedIfMovedDuringScreenRead(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "racy",
			TerminalID:  "t-1",
			StateSeq:    2,
		}},
	})
	fh.mu.Lock()
	fh.screen = "Approve?"
	fh.onRead = func() {
		// Simulate the pane moving back to working while pane.read is in flight.
		fh.mu.Lock()
		fh.snap.Panes[0].AgentStatus = "working"
		fh.snap.Panes[0].StateSeq = 3
		fh.mu.Unlock()
	}
	fh.mu.Unlock()

	val := NewPathValidator(home, uid, procRoot)
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader(procRoot)
	herdrExec := NewHerdrExecutor(uid, rd, val)

	emitted := make(chan proto.AgentStatusEventData, 4)
	mon := newHerdrStatusMonitor(herdrExec, rd, func(eventName string, data any) (proto.Event, error) {
		if eventName == proto.EventAgentStatus {
			if ev, ok := data.(proto.AgentStatusEventData); ok {
				emitted <- ev
			}
		}
		return proto.Event{Event: eventName}, nil
	}, nil, nil, 10*time.Millisecond, 10*time.Millisecond)

	mon.emitTransition(context.Background(), fh.sockPath, herdrPane{
		ID:          "w1:p1",
		WorkspaceID: "w1",
		AgentStatus: "blocked",
		Agent:       "claude",
		Label:       "racy",
		TerminalID:  "t-1",
		StateSeq:    2,
	}, "corral", "working", "blocked", nil)

	select {
	case ev := <-emitted:
		t.Fatalf("expected stale blocked event suppressed after screen read re-check, got %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}
}

// p2c fix4 #2: when the whole herdr server disappears (listener/socket gone or
// dial/read fails after a successful snapshot), emit "gone" once for every pane
// of the last snapshot and reset prev so a later server on the same socket
// starts fresh.
func TestHerdrStatusMonitorWholeServerGoneEmitsOnceAndResets(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{
			{
				ID:          "w1:p1",
				WorkspaceID: "w1",
				AgentStatus: "blocked",
				Agent:       "claude",
				Label:       "alpha",
				TerminalID:  "t-a",
				StateSeq:    2,
			},
			{
				ID:          "w1:p2",
				WorkspaceID: "w1",
				AgentStatus: "working",
				Agent:       "codex",
				Label:       "beta",
				TerminalID:  "t-b",
				StateSeq:    5,
			},
		},
	})
	sockPath := fh.sockPath

	val := NewPathValidator(home, uid, procRoot)
	val.UpdateHerdrSockets("watch", []string{sockPath})
	rd := newCapReader(procRoot)
	herdrExec := NewHerdrExecutor(uid, rd, val)

	statusCh := make(chan proto.AgentStatusEventData, 16)
	mon := newHerdrStatusMonitor(herdrExec, rd, func(eventName string, data any) (proto.Event, error) {
		if eventName == proto.EventAgentStatus {
			if ev, ok := data.(proto.AgentStatusEventData); ok {
				statusCh <- ev
			}
		}
		return proto.Event{Event: eventName}, nil
	}, nil, nil, 10*time.Millisecond, 15*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mon.stopAll()
	}()

	mon.sync(ctx, []string{sockPath})
	fh.waitSubscriber(t, 3*time.Second)

	// Baseline must emit nothing.
	select {
	case ev := <-statusCh:
		t.Fatalf("unexpected baseline event: %+v", ev)
	case <-time.After(60 * time.Millisecond):
	}

	// Kill the whole herdr server and remove its socket file.
	_ = fh.ln.Close()
	fh.mu.Lock()
	for _, c := range fh.subConn {
		_ = c.Close()
	}
	fh.subConn = nil
	fh.mu.Unlock()
	_ = os.Remove(sockPath)

	// Expect exactly one "gone" event for each pane in the last snapshot.
	gotGone := make(map[string]proto.AgentStatusEventData)
	deadline := time.After(3 * time.Second)
	for len(gotGone) < 2 {
		select {
		case ev := <-statusCh:
			if ev.To != "gone" {
				t.Fatalf("expected gone event after server exit, got %+v", ev)
			}
			if _, dup := gotGone[ev.PaneID]; dup {
				t.Fatalf("duplicate gone event for pane %s", ev.PaneID)
			}
			gotGone[ev.PaneID] = ev
		case <-deadline:
			t.Fatalf("timed out waiting for 2 gone events; got %v", gotGone)
		}
	}
	if gotGone["w1:p1"].From != "blocked" || gotGone["w1:p2"].From != "working" {
		t.Fatalf("unexpected From statuses on gone events: %+v", gotGone)
	}

	// Subsequent retry failures must NOT re-emit gone.
	select {
	case ev := <-statusCh:
		t.Fatalf("unexpected duplicate event while server stays gone: %+v", ev)
	case <-time.After(120 * time.Millisecond):
	}

	// Start a fresh herdr server at the same socket path with fresh panes:
	// prev must have been reset so the fresh baseline emits nothing.
	ln2, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("re-listen unix %s: %v", sockPath, err)
	}
	fh2 := &fakeLocalHerdr{
		sockPath: sockPath,
		ln:       ln2,
		snap: herdrSnapshot{
			Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
			Panes: []herdrPane{{
				ID:          "w1:p1",
				WorkspaceID: "w1",
				AgentStatus: "working",
				Agent:       "claude",
				Label:       "alpha-restarted",
				TerminalID:  "t-new",
				StateSeq:    1,
			}},
		},
	}
	t.Cleanup(func() {
		_ = ln2.Close()
		fh2.mu.Lock()
		for _, c := range fh2.subConn {
			_ = c.Close()
		}
		fh2.mu.Unlock()
	})
	go fh2.acceptLoop()

	fh2.waitSubscriber(t, 3*time.Second)
	select {
	case ev := <-statusCh:
		t.Fatalf("expected fresh server baseline to emit nothing, got %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}

	// Next real transition on the restarted server must still be reported.
	fh2.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "alpha-restarted",
			TerminalID:  "t-new",
			StateSeq:    2,
		}},
	}, "Continue?")

	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.From != "working" || ev.To != "blocked" || ev.TerminalID != "t-new" || ev.StateSeq != 2 {
			t.Fatalf("unexpected transition on restarted server: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for transition on restarted herdr server")
	}
}

// p2c fix4 #3: when a blocked transition is aborted by the post-pane.read
// re-check (pane moved back to working during pane.read), prev must be updated
// to the fresh re-check snapshot (not the stale blocked snapshot), so a second
// approval arriving 75 ms later with a new StateSeq is still reported.
func TestHerdrStatusMonitorAbortedBlockedRecheckAllowsSubsequentBlocked(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "working",
			Agent:       "claude",
			Label:       "fast-approve",
			TerminalID:  "t-1",
			StateSeq:    1,
		}},
	})

	firstReadDone := make(chan struct{}, 1)
	var readCount int
	fh.mu.Lock()
	fh.onRead = func() {
		fh.mu.Lock()
		readCount++
		n := readCount
		if n == 1 {
			// During the first blocked screen read, the pane leaves blocked -> working.
			fh.snap.Panes[0].AgentStatus = "working"
			fh.snap.Panes[0].StateSeq = 3
		}
		fh.mu.Unlock()
		if n == 1 {
			select {
			case firstReadDone <- struct{}{}:
			default:
			}
		}
	}
	fh.mu.Unlock()

	val := NewPathValidator(home, uid, procRoot)
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader(procRoot)
	herdrExec := NewHerdrExecutor(uid, rd, val)

	statusCh := make(chan proto.AgentStatusEventData, 16)
	mon := newHerdrStatusMonitor(herdrExec, rd, func(eventName string, data any) (proto.Event, error) {
		if eventName == proto.EventAgentStatus {
			if ev, ok := data.(proto.AgentStatusEventData); ok {
				statusCh <- ev
			}
		}
		return proto.Event{Event: eventName}, nil
	}, nil, nil, 10*time.Millisecond, 15*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mon.stopAll()
	}()

	mon.sync(ctx, []string{fh.sockPath})
	fh.waitSubscriber(t, 3*time.Second)

	// First approval (seq=2): will be aborted by re-check because onRead moves pane to working (seq=3).
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "fast-approve",
			TerminalID:  "t-1",
			StateSeq:    2,
		}},
	}, "First approval?")

	select {
	case <-firstReadDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first pane.read")
	}

	// 75 ms later: second approval arrives with new StateSeq=4.
	time.Sleep(75 * time.Millisecond)
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "fast-approve",
			TerminalID:  "t-1",
			StateSeq:    4,
		}},
	}, "Second approval?")

	select {
	case ev := <-statusCh:
		if ev.To != "blocked" || ev.StateSeq != 4 || !strings.Contains(ev.ScreenText, "Second approval?") {
			t.Fatalf("expected second blocked (seq=4) after aborted first re-check, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for second blocked event (75 ms after aborted first blocked)")
	}
}

// p2c fix5 #4: closing ONLY the events.subscribe stream while the herdr server
// is still alive (session.snapshot succeeds) must NOT emit "gone" or clear prev;
// it must reconnect the stream, re-snapshot, and diff against prev.
func TestHerdrStatusMonitorClosedEventStreamReconnectsWithoutGone(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "stream-drop",
			TerminalID:  "t-stream",
			StateSeq:    2,
		}},
	})

	val := NewPathValidator(home, uid, procRoot)
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader(procRoot)
	herdrExec := NewHerdrExecutor(uid, rd, val)

	statusCh := make(chan proto.AgentStatusEventData, 16)
	mon := newHerdrStatusMonitor(herdrExec, rd, func(eventName string, data any) (proto.Event, error) {
		if eventName == proto.EventAgentStatus {
			if ev, ok := data.(proto.AgentStatusEventData); ok {
				statusCh <- ev
			}
		}
		return proto.Event{Event: eventName}, nil
	}, nil, nil, 10*time.Millisecond, 15*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mon.stopAll()
	}()

	mon.sync(ctx, []string{fh.sockPath})
	fh.waitSubscriber(t, 3*time.Second)

	// Close ONLY the events.subscribe connection(s) while keeping the listener
	// and session.snapshot RPC fully alive.
	fh.mu.Lock()
	for _, c := range fh.subConn {
		_ = c.Close()
	}
	fh.subConn = nil
	fh.mu.Unlock()

	// Wait for the monitor to re-subscribe events.subscribe.
	fh.waitSubscriber(t, 3*time.Second)

	// No "gone" (or any spurious event) may have been emitted across the stream drop.
	select {
	case ev := <-statusCh:
		t.Fatalf("closing only events.subscribe must NOT emit gone or spurious events, got %+v", ev)
	case <-time.After(120 * time.Millisecond):
	}

	// Verify prev was preserved across stream reconnect: transitioning blocked -> working
	// must report From="blocked", To="working".
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "working",
			Agent:       "claude",
			Label:       "stream-drop",
			TerminalID:  "t-stream",
			StateSeq:    3,
		}},
	}, "")

	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.From != "blocked" || ev.To != "working" {
			t.Fatalf("expected blocked->working after stream reconnect, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocked->working after events.subscribe reconnect")
	}
}

// p2c fix6 #4: a transient session.snapshot failure while the socket file still
// exists must NOT emit "gone" or clear prev; on recovery it diffs against prev
// (same blocked seq -> no transition; new blocked seq -> emitted). Continuous
// snapshot failures lasting >= snapshotFailGrace (30 s in prod, shortened here)
// emit "gone" once and reset prev.
func TestHerdrStatusMonitorTransientSnapshotFailureKeepsPrevAndRecovers(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "transient-snap",
			TerminalID:  "t-1",
			StateSeq:    2,
		}},
	})
	fh.mu.Lock()
	fh.screen = "Approve step 2?"
	fh.mu.Unlock()

	val := NewPathValidator(home, uid, procRoot)
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader(procRoot)
	herdrExec := NewHerdrExecutor(uid, rd, val)

	statusCh := make(chan proto.AgentStatusEventData, 16)
	mon := newHerdrStatusMonitor(herdrExec, rd, func(eventName string, data any) (proto.Event, error) {
		if eventName == proto.EventAgentStatus {
			if ev, ok := data.(proto.AgentStatusEventData); ok {
				statusCh <- ev
			}
		}
		return proto.Event{Event: eventName}, nil
	}, nil, nil, 10*time.Millisecond, 15*time.Millisecond)
	mon.snapshotFailGrace = 250 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mon.stopAll()
	}()

	mon.sync(ctx, []string{fh.sockPath})
	fh.waitSubscriber(t, 3*time.Second)

	// 1. Trigger transient session.snapshot failures (socket file remains present,
	// duration well below snapshotFailGrace) -> must NOT emit "gone" and must keep prev.
	fh.mu.Lock()
	fh.failSnapshot = true
	for _, c := range fh.subConn {
		_ = c.Close()
	}
	fh.subConn = nil
	fh.mu.Unlock()

	select {
	case ev := <-statusCh:
		t.Fatalf("transient session.snapshot failure must NOT emit gone or any event, got %+v", ev)
	case <-time.After(70 * time.Millisecond):
	}

	// 2. Recover with the SAME blocked StateSeq=2 -> diff against prev is NO transition.
	fh.mu.Lock()
	fh.failSnapshot = false
	fh.mu.Unlock()
	fh.waitSubscriber(t, 3*time.Second)

	select {
	case ev := <-statusCh:
		t.Fatalf("recovering with same blocked seq=2 must be no transition, got %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}

	// 3. Another transient failure, then recover with a NEW blocked StateSeq=5 ->
	// diff against preserved prev MUST emit the new blocked transition!
	fh.mu.Lock()
	fh.failSnapshot = true
	fh.snap.Panes[0].StateSeq = 5
	fh.screen = "Approve step 5?"
	for _, c := range fh.subConn {
		_ = c.Close()
	}
	fh.subConn = nil
	fh.mu.Unlock()

	time.Sleep(50 * time.Millisecond)
	fh.mu.Lock()
	fh.failSnapshot = false
	fh.mu.Unlock()

	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.To != "blocked" || ev.StateSeq != 5 || !strings.Contains(ev.ScreenText, "Approve step 5?") {
			t.Fatalf("expected new blocked seq=5 transition on recovery, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for new blocked seq=5 transition after transient snapshot recovery")
	}

	// 4. Continuous snapshot failures past snapshotFailGrace MUST emit "gone" once.
	fh.waitSubscriber(t, 3*time.Second)
	fh.mu.Lock()
	fh.failSnapshot = true
	for _, c := range fh.subConn {
		_ = c.Close()
	}
	fh.subConn = nil
	fh.mu.Unlock()

	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.To != "gone" {
			t.Fatalf("expected gone after continuous snapshot failure grace, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for gone after continuous snapshot failure grace")
	}
	select {
	case ev := <-statusCh:
		t.Fatalf("expected gone emitted only once during continuous failure, got extra %+v", ev)
	case <-time.After(120 * time.Millisecond):
	}
}

// p2c fix7 B: once a monitor has a baseline (prev != nil), a newly added pane
// that is already blocked in the next snapshot MUST emit a blocked transition
// (transition from "not there"), while a newly added working pane does not.
func TestHerdrStatusMonitorNewPaneAlreadyBlockedEmitsBlocked(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "working",
			Agent:       "claude",
			Label:       "existing",
			TerminalID:  "t-1",
			StateSeq:    1,
		}},
	})

	val := NewPathValidator(home, uid, procRoot)
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader(procRoot)
	herdrExec := NewHerdrExecutor(uid, rd, val)

	statusCh := make(chan proto.AgentStatusEventData, 16)
	mon := newHerdrStatusMonitor(herdrExec, rd, func(eventName string, data any) (proto.Event, error) {
		if eventName == proto.EventAgentStatus {
			if ev, ok := data.(proto.AgentStatusEventData); ok {
				statusCh <- ev
			}
		}
		return proto.Event{Event: eventName}, nil
	}, nil, nil, 10*time.Millisecond, 15*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mon.stopAll()
	}()

	mon.sync(ctx, []string{fh.sockPath})
	fh.waitSubscriber(t, 3*time.Second)

	// Initial baseline must emit nothing.
	select {
	case ev := <-statusCh:
		t.Fatalf("unexpected baseline event: %+v", ev)
	case <-time.After(60 * time.Millisecond):
	}

	// Add a brand-new pane w1:p2 already in blocked (plus a new working pane w1:p3).
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{
			{ID: "w1:p1", WorkspaceID: "w1", AgentStatus: "working", Agent: "claude", Label: "existing", TerminalID: "t-1", StateSeq: 1},
			{ID: "w1:p2", WorkspaceID: "w1", AgentStatus: "blocked", Agent: "claude", Label: "new-blocked", TerminalID: "t-2", StateSeq: 1},
			{ID: "w1:p3", WorkspaceID: "w1", AgentStatus: "working", Agent: "claude", Label: "new-working", TerminalID: "t-3", StateSeq: 1},
		},
	}, "Approve new pane?")

	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p2" || ev.From != "" || ev.To != "blocked" || ev.StateSeq != 1 || !strings.Contains(ev.ScreenText, "Approve new pane?") {
			t.Fatalf("expected new already-blocked pane w1:p2 to emit blocked, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocked event from newly added already-blocked pane")
	}

	// Newly added working pane w1:p3 must not emit any event.
	select {
	case ev := <-statusCh:
		t.Fatalf("unexpected extra event for new working pane: %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}
}

// p2c fix7 C: after "gone" is emitted due to continuous session.snapshot failure
// reaching the 30 s grace, the first successful recovery snapshot must NOT be
// treated as a silent baseline — panes blocked in it MUST emit blocked.
func TestHerdrStatusMonitorBlockedAfter30sFailureOutageEmitsBlocked(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "working",
			Agent:       "claude",
			Label:       "outage-pane",
			TerminalID:  "t-1",
			StateSeq:    1,
		}},
	})

	val := NewPathValidator(home, uid, procRoot)
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader(procRoot)
	herdrExec := NewHerdrExecutor(uid, rd, val)

	statusCh := make(chan proto.AgentStatusEventData, 16)
	mon := newHerdrStatusMonitor(herdrExec, rd, func(eventName string, data any) (proto.Event, error) {
		if eventName == proto.EventAgentStatus {
			if ev, ok := data.(proto.AgentStatusEventData); ok {
				statusCh <- ev
			}
		}
		return proto.Event{Event: eventName}, nil
	}, nil, nil, 10*time.Millisecond, 15*time.Millisecond)
	mon.snapshotFailGrace = 120 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mon.stopAll()
	}()

	mon.sync(ctx, []string{fh.sockPath})
	fh.waitSubscriber(t, 3*time.Second)

	// Trigger continuous session.snapshot failure until grace expires and gone is emitted.
	fh.mu.Lock()
	fh.failSnapshot = true
	for _, c := range fh.subConn {
		_ = c.Close()
	}
	fh.subConn = nil
	fh.mu.Unlock()

	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.To != "gone" {
			t.Fatalf("expected gone after 30s failure grace, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for gone after continuous snapshot failure")
	}

	// While snapshots were failing, p1 moved to blocked with a new seq=4 (and p2 is working).
	fh.mu.Lock()
	fh.snap = herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{
			{ID: "w1:p1", WorkspaceID: "w1", AgentStatus: "blocked", Agent: "claude", Label: "outage-pane", TerminalID: "t-1", StateSeq: 4},
			{ID: "w1:p2", WorkspaceID: "w1", AgentStatus: "working", Agent: "claude", Label: "other-working", TerminalID: "t-2", StateSeq: 1},
		},
	}
	fh.screen = "Approve after outage?"
	fh.failSnapshot = false
	fh.mu.Unlock()

	// First successful snapshot after the 30s outage MUST emit blocked for p1!
	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.To != "blocked" || ev.StateSeq != 4 || !strings.Contains(ev.ScreenText, "Approve after outage?") {
			t.Fatalf("expected blocked event for p1 on first recovery snapshot after 30s outage, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocked event on first recovery snapshot after 30s failure outage")
	}

	select {
	case ev := <-statusCh:
		t.Fatalf("unexpected extra event for working pane p2 after outage recovery: %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}
}

// review-h #3: if a monitored herdr socket is removed from the watch set while
// its runner is sleeping in the retry backoff after a snapshot failure (before
// the 30s failure grace elapses), the cancellation path must still emit "gone"
// for previously known panes so sent alerts get replaced.
func TestHerdrStatusMonitorSocketRemovedDuringRetryBackoffEmitsAllGone(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "working",
			Agent:       "claude",
			Label:       "backoff-pane",
			TerminalID:  "t-1",
			StateSeq:    1,
		}},
	})

	snapFailedCh := make(chan struct{}, 4)
	fh.mu.Lock()
	fh.onSnapshotFail = func() {
		select {
		case snapFailedCh <- struct{}{}:
		default:
		}
	}
	fh.mu.Unlock()

	val := NewPathValidator(home, uid, procRoot)
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader(procRoot)
	herdrExec := NewHerdrExecutor(uid, rd, val)

	statusCh := make(chan proto.AgentStatusEventData, 16)
	// Long retryBase (5s) and default 30s grace guarantee the runner parks in the
	// retry backoff select well before the 30s grace expires.
	mon := newHerdrStatusMonitor(herdrExec, rd, func(eventName string, data any) (proto.Event, error) {
		if eventName == proto.EventAgentStatus {
			if ev, ok := data.(proto.AgentStatusEventData); ok {
				statusCh <- ev
			}
		}
		return proto.Event{Event: eventName}, nil
	}, nil, nil, 10*time.Millisecond, 5*time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mon.stopAll()
	}()

	mon.sync(ctx, []string{fh.sockPath})
	fh.waitSubscriber(t, 3*time.Second)

	// Transition w1:p1 -> blocked so an alert is active.
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "backoff-pane",
			TerminalID:  "t-1",
			StateSeq:    2,
		}},
	}, "Approve?")
	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.To != "blocked" {
			t.Fatalf("expected blocked event, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocked event")
	}

	// Fail snapshots and drop the event stream so watchOnce returns an error and
	// watchSocket enters the 5s retry backoff timer.
	fh.mu.Lock()
	fh.failSnapshot = true
	for _, c := range fh.subConn {
		_ = c.Close()
	}
	fh.subConn = nil
	fh.mu.Unlock()

	select {
	case <-snapFailedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for snapshot failure")
	}
	// Let watchSocket finish handling the error and enter the 5s backoff select.
	time.Sleep(40 * time.Millisecond)

	// Remove the socket (last process exited) during retry backoff before 30s grace.
	mon.sync(ctx, nil)

	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.From != "blocked" || ev.To != "gone" {
			t.Fatalf("expected gone cleanup event when socket removed during retry backoff, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for gone event after socket removal during retry backoff")
	}
}

// review-h #4: when an already-blocked pane jumps to a newer blocked StateSeq
// (coalescing an intervening working state) and then moves to done (or disappears)
// during pane.read, the post-read recheck cancels the stale blocked event and
// updates baseline to done — it MUST also emit the leave-blocked transition so
// the gateway replaces the old reminder.
func TestHerdrStatusMonitorAbortedBlockedRecheckEmitsLeaveBlocked(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "working",
			Agent:       "claude",
			Label:       "recheck-pane",
			TerminalID:  "t-1",
			StateSeq:    1,
		}},
	})

	val := NewPathValidator(home, uid, procRoot)
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader(procRoot)
	herdrExec := NewHerdrExecutor(uid, rd, val)

	statusCh := make(chan proto.AgentStatusEventData, 16)
	mon := newHerdrStatusMonitor(herdrExec, rd, func(eventName string, data any) (proto.Event, error) {
		if eventName == proto.EventAgentStatus {
			if ev, ok := data.(proto.AgentStatusEventData); ok {
				statusCh <- ev
			}
		}
		return proto.Event{Event: eventName}, nil
	}, nil, nil, 10*time.Millisecond, 15*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mon.stopAll()
	}()

	mon.sync(ctx, []string{fh.sockPath})
	fh.waitSubscriber(t, 3*time.Second)

	// Step 1: w1:p1 becomes blocked(seq=2) -> emitted, baseline prev is blocked(seq=2).
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "recheck-pane",
			TerminalID:  "t-1",
			StateSeq:    2,
		}},
	}, "First approval?")
	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.To != "blocked" || ev.StateSeq != 2 {
			t.Fatalf("expected initial blocked(seq=2), got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial blocked(seq=2)")
	}

	// Step 2: on the next pane.read (for coalesced blocked(seq=4)), transition
	// w1:p1 to done(seq=5) before the post-read recheck snapshot runs.
	var secondReadOnce sync.Once
	fh.mu.Lock()
	fh.onRead = func() {
		secondReadOnce.Do(func() {
			fh.mu.Lock()
			fh.snap.Panes[0].AgentStatus = "done"
			fh.snap.Panes[0].StateSeq = 5
			fh.mu.Unlock()
		})
	}
	fh.mu.Unlock()

	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "recheck-pane",
			TerminalID:  "t-1",
			StateSeq:    4,
		}},
	}, "Stale second approval?")

	// Must NOT emit stale blocked(seq=4); MUST emit leave-blocked -> done(seq=5)!
	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.From != "blocked" || ev.To != "done" || ev.StateSeq != 5 {
			t.Fatalf("expected leave-blocked event (blocked -> done, seq=5) when recheck cancels stale blocked, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for leave-blocked event when recheck cancelled stale blocked")
	}

	// No extra events.
	select {
	case ev := <-statusCh:
		t.Fatalf("unexpected extra event after leave-blocked: %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}

	// Step 3: also verify the pane-disappeared (gone) case on recheck.
	fh.mu.Lock()
	fh.onRead = nil
	fh.mu.Unlock()
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "recheck-pane",
			TerminalID:  "t-1",
			StateSeq:    6,
		}},
	}, "Third approval?")
	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.To != "blocked" || ev.StateSeq != 6 {
			t.Fatalf("expected blocked(seq=6), got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocked(seq=6)")
	}

	var goneReadOnce sync.Once
	fh.mu.Lock()
	fh.onRead = func() {
		goneReadOnce.Do(func() {
			fh.mu.Lock()
			fh.snap.Panes = nil
			fh.mu.Unlock()
		})
	}
	fh.mu.Unlock()
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{{
			ID:          "w1:p1",
			WorkspaceID: "w1",
			AgentStatus: "blocked",
			Agent:       "claude",
			Label:       "recheck-pane",
			TerminalID:  "t-1",
			StateSeq:    8,
		}},
	}, "Stale fourth approval?")
	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.From != "blocked" || ev.To != "gone" {
			t.Fatalf("expected leave-blocked -> gone when pane disappears during recheck, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for gone event when pane disappeared during recheck")
	}
}

// TestHerdrStatusMonitorBlockedIncludesLiveAgentPanes verifies that blocked
// transitions carry the live agent panes from the authoritative snapshot (for
// terminal-consistent parent-liveness lineage checks) and omit closed panes or
// plain shells.
func TestHerdrStatusMonitorBlockedIncludesLiveAgentPanes(t *testing.T) {
	home := t.TempDir()
	procRoot := t.TempDir()
	uid := uint32(os.Geteuid())

	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{
			{ID: "w1:p1", WorkspaceID: "w1", AgentStatus: "working", Agent: "claude", Label: "parent", TerminalID: "t-parent", StateSeq: 1},
			{ID: "w1:p2", WorkspaceID: "w1", AgentStatus: "working", Agent: "claude", Label: "child", TerminalID: "t-child", StateSeq: 1},
			{ID: "w1:p3", WorkspaceID: "w1", AgentStatus: "", Agent: "", Label: "shell", TerminalID: "t-shell"},
		},
	})

	val := NewPathValidator(home, uid, procRoot)
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader(procRoot)
	herdrExec := NewHerdrExecutor(uid, rd, val)

	statusCh := make(chan proto.AgentStatusEventData, 16)
	mon := newHerdrStatusMonitor(herdrExec, rd, func(eventName string, data any) (proto.Event, error) {
		if eventName == proto.EventAgentStatus {
			if ev, ok := data.(proto.AgentStatusEventData); ok {
				statusCh <- ev
			}
		}
		return proto.Event{Event: eventName}, nil
	}, nil, nil, 10*time.Millisecond, 15*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mon.stopAll()
	}()

	mon.sync(ctx, []string{fh.sockPath})
	fh.waitSubscriber(t, 3*time.Second)

	// Child becomes blocked while parent is still alive: LivePanes must contain
	// both w1:p1 and w1:p2, and omit non-agent shell w1:p3.
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{
			{ID: "w1:p1", WorkspaceID: "w1", AgentStatus: "working", Agent: "claude", Label: "parent", TerminalID: "t-parent", StateSeq: 1},
			{ID: "w1:p2", WorkspaceID: "w1", AgentStatus: "blocked", Agent: "claude", Label: "child", TerminalID: "t-child", StateSeq: 2},
			{ID: "w1:p3", WorkspaceID: "w1", AgentStatus: "", Agent: "", Label: "shell", TerminalID: "t-shell"},
		},
	}, "Approve?")

	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p2" || ev.To != "blocked" {
			t.Fatalf("expected w1:p2 blocked, got %+v", ev)
		}
		byPane := make(map[string]proto.AgentLivePane, len(ev.LivePanes))
		for _, lp := range ev.LivePanes {
			byPane[lp.PaneID] = lp
		}
		if len(byPane) != 2 || byPane["w1:p1"].TerminalID != "t-parent" || byPane["w1:p2"].TerminalID != "t-child" {
			t.Fatalf("expected LivePanes={w1:p1(t-parent), w1:p2(t-child)}, got %+v", ev.LivePanes)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for blocked event with live parent")
	}

	// Parent closes and child enters a new blocked round: LivePanes must omit w1:p1.
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "corral"}},
		Panes: []herdrPane{
			{ID: "w1:p2", WorkspaceID: "w1", AgentStatus: "blocked", Agent: "claude", Label: "child", TerminalID: "t-child", StateSeq: 4},
		},
	}, "Approve again?")

	var gotChildBlocked *proto.AgentStatusEventData
	deadline := time.After(3 * time.Second)
	for gotChildBlocked == nil {
		select {
		case ev := <-statusCh:
			if ev.PaneID == "w1:p2" && ev.To == "blocked" && ev.StateSeq == 4 {
				cp := ev
				gotChildBlocked = &cp
			}
		case <-deadline:
			t.Fatal("timed out waiting for orphan blocked(seq=4) event")
		}
	}
	if len(gotChildBlocked.LivePanes) != 1 || gotChildBlocked.LivePanes[0].PaneID != "w1:p2" {
		t.Fatalf("expected LivePanes=[w1:p2] after parent closed, got %+v", gotChildBlocked.LivePanes)
	}
}

func TestP1_11_HerdrWatchRejectsIncompleteSnapshot(t *testing.T) {
	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "ws"}},
		Panes: []herdrPane{
			{ID: "w1:p1", WorkspaceID: "w1", AgentStatus: "working", Agent: "claude"},
		},
	})
	uid := uint32(os.Geteuid())
	val := NewPathValidator(t.TempDir(), uid, "/proc")
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader("/proc")
	exec := NewHerdrExecutor(uid, rd, val)
	mon := newHerdrStatusMonitor(exec, rd, nil, nil, nil, 10*time.Millisecond, 10*time.Millisecond)

	cases := []struct {
		name string
		raw  string
	}{
		{"panes_null", `{"workspaces":[],"panes":null}`},
		{"missing_panes", `{"workspaces":[]}`},
		{"workspaces_null", `{"workspaces":null,"panes":[]}`},
		{"missing_workspaces", `{"panes":[]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fh.mu.Lock()
			fh.rawSnapshot = json.RawMessage(tc.raw)
			fh.mu.Unlock()
			snap, err := mon.fetchSnapshot(context.Background(), fh.sockPath)
			if err == nil {
				t.Fatalf("P1-11: expected error for %s, got snap=%+v", tc.name, snap)
			}
		})
	}

	// Valid empty workspaces + panes must succeed.
	fh.mu.Lock()
	fh.rawSnapshot = json.RawMessage(`{"workspaces":[],"panes":[]}`)
	fh.mu.Unlock()
	snap, err := mon.fetchSnapshot(context.Background(), fh.sockPath)
	if err != nil {
		t.Fatalf("P1-11: valid empty snapshot must succeed, got err=%v", err)
	}
	if snap == nil || snap.Panes == nil || snap.Workspaces == nil {
		t.Fatalf("expected non-nil Panes and Workspaces slices, got %+v", snap)
	}
}

// P1-新8: Repeated incomplete snapshots (missing/null panes or workspaces)
// persisting past snapshotFailGrace (30s) must NEVER trigger emitAllGone; the
// monitor preserves the last trusted snapshot and resumes normal diffing once
// valid snapshots return.
func TestP1New8_RepeatedIncompleteSnapshotsNeverEmitAllGone(t *testing.T) {
	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "sample-project"}},
		Panes: []herdrPane{
			{ID: "w1:p1", WorkspaceID: "w1", AgentStatus: "working", Agent: "claude", Label: "alpha", TerminalID: "t-1", StateSeq: 1},
		},
	})
	uid := uint32(os.Geteuid())
	val := NewPathValidator(t.TempDir(), uid, "/proc")
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader("/proc")
	herdrExec := NewHerdrExecutor(uid, rd, val)

	var clockMu sync.Mutex
	curNow := time.Unix(1700000000, 0)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	statusCh := make(chan proto.AgentStatusEventData, 16)
	mon := newHerdrStatusMonitor(herdrExec, rd, func(eventName string, data any) (proto.Event, error) {
		if eventName == proto.EventAgentStatus {
			if ev, ok := data.(proto.AgentStatusEventData); ok {
				statusCh <- ev
			}
		}
		return proto.Event{Event: eventName}, nil
	}, nil, nowFn, 5*time.Millisecond, 10*time.Millisecond)
	mon.safetyTick = 15 * time.Millisecond
	mon.snapshotFailGrace = 40 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mon.stopAll()
	}()

	mon.sync(ctx, []string{fh.sockPath})
	fh.waitSubscriber(t, 3*time.Second)

	// Switch fake herdr to return incomplete snapshots (missing workspaces) AND
	// close the event stream so both in-loop safetyTick and watchSocket reconnect
	// paths encounter errIncompleteHerdrSnapshot across > 60s of clock time.
	fh.mu.Lock()
	fh.rawSnapshot = json.RawMessage(`{"panes":[]}`)
	for _, c := range fh.subConn {
		_ = c.Close()
	}
	fh.subConn = nil
	fh.mu.Unlock()

	for i := 0; i < 6; i++ {
		time.Sleep(20 * time.Millisecond)
		clockMu.Lock()
		curNow = curNow.Add(15 * time.Second) // total +90s >> 30s default and 40ms custom grace
		clockMu.Unlock()
	}

	// Must NOT have emitted any "gone" event.
	select {
	case ev := <-statusCh:
		t.Fatalf("P1-新8: repeated incomplete snapshots must NOT emit gone/status event, got %+v", ev)
	default:
	}

	// Restore valid snapshot with pane transitioned to blocked: prev was preserved,
	// so the monitor must diff working -> blocked cleanly.
	fh.mu.Lock()
	fh.rawSnapshot = nil
	fh.mu.Unlock()
	fh.update(herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "sample-project"}},
		Panes: []herdrPane{
			{ID: "w1:p1", WorkspaceID: "w1", AgentStatus: "blocked", Agent: "claude", Label: "alpha", TerminalID: "t-1", StateSeq: 2},
		},
	}, "Approve?")

	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:p1" || ev.From != "working" || ev.To != "blocked" {
			t.Fatalf("expected working->blocked after recovery from incomplete snapshots, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for transition after recovery from incomplete snapshots")
	}
}

// Round 4 Item 5.2: A pane or agent entry with ID != "" whose workspace_id is
// empty or missing from snapObj.Workspaces must be rejected as
// errIncompleteHerdrSnapshot (never triggering emitAllGone).
func TestFix4_Item5_EmptyOrMissingWorkspaceIDReturnsIncomplete(t *testing.T) {
	fh := startFakeLocalHerdr(t, herdrSnapshot{
		Workspaces: []herdrWorkspace{{ID: "w1", Label: "sample-project"}},
		Panes:      []herdrPane{},
	})
	uid := uint32(os.Geteuid())
	val := NewPathValidator(t.TempDir(), uid, "/proc")
	val.UpdateHerdrSockets("watch", []string{fh.sockPath})
	rd := newCapReader("/proc")
	herdrExec := NewHerdrExecutor(uid, rd, val)
	mon := newHerdrStatusMonitor(herdrExec, rd, nil, nil, nil, 5*time.Millisecond, 10*time.Millisecond)

	cases := []struct {
		name string
		raw  string
	}{
		{"pane_empty_ws", `{"workspaces":[{"workspace_id":"w1","label":"sample-project"}],"panes":[{"pane_id":"w1:p1","workspace_id":"","agent":"claude","agent_status":"working"}]}`},
		{"pane_unknown_ws", `{"workspaces":[{"workspace_id":"w1","label":"sample-project"}],"panes":[{"pane_id":"w2:p1","workspace_id":"w2","agent":"claude","agent_status":"working"}]}`},
		{"agent_empty_ws", `{"workspaces":[{"workspace_id":"w1","label":"sample-project"}],"panes":[],"agents":[{"pane_id":"w1:p1","workspace_id":"","agent":"claude","agent_status":"working"}]}`},
		{"agent_unknown_ws", `{"workspaces":[{"workspace_id":"w1","label":"sample-project"}],"panes":[],"agents":[{"pane_id":"w2:p1","workspace_id":"w2","agent":"claude","agent_status":"working"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fh.mu.Lock()
			fh.rawSnapshot = json.RawMessage(tc.raw)
			fh.mu.Unlock()
			snap, err := mon.fetchSnapshot(context.Background(), fh.sockPath)
			if err == nil || snap != nil {
				t.Fatalf("Item 5.2 (%s): expected errIncompleteHerdrSnapshot, got snap=%+v err=%v", tc.name, snap, err)
			}
			if !strings.Contains(err.Error(), errIncompleteHerdrSnapshot.Error()) {
				t.Fatalf("Item 5.2 (%s): expected wrapped errIncompleteHerdrSnapshot, got %v", tc.name, err)
			}
		})
	}
}
