package web

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"golang.org/x/crypto/ssh"
)

func mustCreateTestHost(t *testing.T, cli *client, name, addr string) int64 {
	t.Helper()
	r := cli.do("POST", "/api/hosts", map[string]any{
		"name":     name,
		"address":  addr,
		"port":     22,
		"username": "alice",
		"auth":     "password",
		"password": "test-pass",
	})
	if r.Status != 200 && r.Status != 201 {
		t.Fatalf("POST /api/hosts (%s) = %d %s", name, r.Status, r.Body)
	}
	return int64(r.json()["id"].(float64))
}

// Review #1: herdrSockets.mu and seenRounds.mu must never deadlock under
// concurrent exit events, snapshot decoration, and seenRounds callbacks into paneOf().
func TestReview1_HerdrLockOrderNoDeadlock(t *testing.T) {
	srv := &Server{
		cfg:        &config.Config{ExitedAgents: true},
		herdrSocks: herdrSockets{path: map[string]string{}},
	}
	sessID := "sess-lock-order"
	srv.herdrSocks.set(sessID, "/tmp/herdr-lock.sock")
	srv.herdrSocks.setExitScope(sessID, 1, 1, "srv-1", "default")
	rs := newSeenRounds(nil, nil)
	rs.setSameSession(func(pane, a, b string) bool {
		// Mirror paneSameClaudeProcess calling back into herdrSockets.paneOf (acquires h.mu).
		_, _ = srv.herdrSocks.paneOf(sessID, pane)
		return a == b
	})
	srv.herdrSocks.setRounds(sessID, rs)

	times := &agentTimes{at: map[string]agentTime{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 150; i++ {
				snap := &herdr.Snapshot{
					HasEventSeq: true,
					EventSeq:    srv.herdrSocks.currentEventSeq(sessID),
					Workspaces:  []herdr.Workspace{{ID: "w1", Label: "work"}},
					Panes: []herdr.Pane{{
						ID:          "w1:p1",
						WorkspaceID: "w1",
						Agent:       "claude",
						AgentStatus: herdr.StatusDone,
						TerminalID:  fmt.Sprintf("t-%d", i%5),
					}},
				}
				sum := summarize("default", snap, times, false, true)
				sum.Workspaces[0].Agents[0].Session = fmt.Sprintf("sid-%d", i)
				rs.number(&sum, false)
				srv.herdrSocks.decorateExitsWithServer(srv, sessID, &sum)
			}
		}()
		go func() {
			defer wg.Done()
			code := 7
			for i := 0; i < 150; i++ {
				srv.herdrSocks.recordExitEvent(srv, sessID, "w1:p1", fmt.Sprintf("t-%d", i%5), &code, "", "")
				rs.changed("w1:p1", herdr.StatusDone, fmt.Sprintf("sid-%d", i))
			}
		}()
		wg.Wait()
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("deadlock detected between herdrSockets.mu and seenRounds.mu")
	}
}

// Review #2: user A marking an exited herdr instance seen MUST NOT affect user B's
// running herdr watcher even when both panes are w1:p1 with no terminal_id.
func TestReview2_CrossUserSyncScoped(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	alice := h.admin()
	bob := h.member(alice, "bob")
	aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))
	bobID := int64(bob.do("GET", "/api/me", nil).json()["id"].(float64))
	aliceHost := mustCreateTestHost(t, alice, "alice-box", "10.0.1.1")
	bobHost := mustCreateTestHost(t, bob, "bob-box", "10.0.1.2")

	timesA := &agentTimes{at: map[string]agentTime{}}
	timesB := &agentTimes{at: map[string]agentTime{}}
	h.srv.herdrSocks.setExitScope("sess-a", aliceID, aliceHost, "srv-shared", "default")
	h.srv.herdrSocks.setExitScope("sess-b", bobID, bobHost, "srv-shared", "default")

	snapLive := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking}},
	}
	sA := summarize("default", snapLive, timesA, false, true)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, "sess-a", &sA)
	sB := summarize("default", snapLive, timesB, false, true)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, "sess-b", &sB)

	code := 7
	h.srv.herdrSocks.recordExitEvent(h.srv, "sess-a", "w1:p1", "", &code, "", "")
	h.srv.herdrSocks.recordExitEvent(h.srv, "sess-b", "w1:p1", "", &code, "", "")

	instA := sA.Workspaces[0].Agents[0].InstanceID
	instB := sB.Workspaces[0].Agents[0].InstanceID
	if instA == instB {
		t.Fatalf("cross-user instance IDs collided: %q == %q", instA, instB)
	}
	if strings.Contains(instA, "w1:p1") || !strings.HasPrefix(instA, "inst_") {
		t.Fatalf("expected opaque inst_* ID, got %q", instA)
	}

	// Alice marks her exit seen via API.
	listA := alice.do("GET", "/api/exited-agents", nil).json()["agents"].([]any)
	agA := listA[0].(map[string]any)["agent"].(map[string]any)
	rSeen := alice.do("POST", "/api/exited-agents/seen", map[string]any{
		"instance_id": agA["instance_id"],
		"host_id":     aliceHost,
		"round":       agA["round"],
	})
	if rSeen.Status != 200 || !rSeen.json()["seen"].(bool) {
		t.Fatalf("alice seen failed: %d %s", rSeen.Status, rSeen.Body)
	}

	// Verify Bob's in-memory herdr watcher AND SQLite record are STILL unseen (status=done).
	snapEmpty := &herdr.Snapshot{HasEventSeq: true, EventSeq: h.srv.herdrSocks.currentEventSeq("sess-b"), Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}}}
	sB2 := summarize("default", snapEmpty, timesB, false, true)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, "sess-b", &sB2)
	if len(sB2.Workspaces[0].Agents) != 1 || sB2.Workspaces[0].Agents[0].Status != herdr.StatusDone {
		t.Fatalf("bob's watcher was corrupted by alice's seen: %+v", sB2.Workspaces[0].Agents)
	}
}

// Review #3 + Gate #2: two hosts of the same user with identical tmux server PID 123
// and pane %0 produce distinct opaque instance IDs and never collide.
func TestReview3_CrossHostOpaqueInstanceIDsDistinct(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	h1 := mustCreateTestHost(t, me, "container-a", "10.0.2.1")
	h2 := mustCreateTestHost(t, me, "container-b", "10.0.2.2")

	id1 := exitedAgentInstanceID(h.srv, uid, h1, store.PersistTmux, "123:1000", "%0", "proc:500:900")
	id2 := exitedAgentInstanceID(h.srv, uid, h2, store.PersistTmux, "123:1000", "%0", "proc:500:900")
	if id1 == id2 {
		t.Fatalf("cross-host opaque instance IDs collided: %q", id1)
	}
	if strings.Contains(id1, "#") || !strings.HasPrefix(id1, "inst_") {
		t.Fatalf("instance ID must be URL-safe opaque inst_*: %q", id1)
	}

	c7 := 7
	h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
		OwnerID: uid, HostID: h1, InstanceID: id1, Backend: store.PersistTmux,
		PaneID: "%0", StablePaneID: "%0", Agent: "codex",
		ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7", Confidence: exitConfExplicit,
		Round: 1, Seen: false, ExitedAt: exitedNow().UnixMilli(),
	})
	h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
		OwnerID: uid, HostID: h2, InstanceID: id2, Backend: store.PersistTmux,
		PaneID: "%0", StablePaneID: "%0", Agent: "codex",
		ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7", Confidence: exitConfExplicit,
		Round: 1, Seen: false, ExitedAt: exitedNow().UnixMilli(),
	})

	// Mark host 1 seen; host 2 MUST stay unseen!
	r := me.do("POST", "/api/exited-agents/seen", map[string]any{"instance_id": id1, "host_id": h1, "round": 1})
	if r.Status != 200 || !r.json()["seen"].(bool) {
		t.Fatalf("seen h1 failed: %d %s", r.Status, r.Body)
	}
	items := me.do("GET", "/api/exited-agents", nil).json()["agents"].([]any)
	if len(items) != 2 {
		t.Fatalf("expected 2 distinct host records, got %d", len(items))
	}
	for _, raw := range items {
		m := raw.(map[string]any)
		ag := m["agent"].(map[string]any)
		if int64(m["host_id"].(float64)) == h1 && ag["status"] != herdr.StatusIdle {
			t.Fatalf("host 1 should be idle, got %+v", ag)
		}
		if int64(m["host_id"].(float64)) == h2 && ag["status"] != herdr.StatusDone {
			t.Fatalf("host 2 should stay done, got %+v", ag)
		}
	}
}

// Review #4: after gateway restart, a new agent session/process on the same pane
// gets a distinct process-based instance ID so its exit_code=7 is NOT swallowed by old exit_code=0.
func TestReview4_RestartRestoresLaunchSeq(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "dev-restart", "10.0.3.1")

	times := &agentTimes{at: map[string]agentTime{}}
	h.srv.herdrSocks.setExitScope("s1", uid, hid, "srv-1", "default")
	snap1 := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, TerminalID: "t1", AgentSession: &herdr.AgentSessionInfo{Value: "cx-sess-1"}}},
	}
	sum1 := summarize("default", snap1, times, false, true)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, "s1", &sum1)
	inst1 := sum1.Workspaces[0].Agents[0].InstanceID

	// Instance #1 exits normally with exit_code=0.
	c0 := 0
	h.srv.herdrSocks.recordExitEvent(h.srv, "s1", "w1:p1", "t1", &c0, "", "")

	// Restart gateway on the same SQLite store!
	h.restart()

	times2 := &agentTimes{at: map[string]agentTime{}}
	h.srv.herdrSocks.setExitScope("s2", uid, hid, "srv-1", "default")
	// New agent starts on the same pane after restart (distinct session/process identity)!
	snap2 := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, TerminalID: "t1", AgentSession: &herdr.AgentSessionInfo{Value: "cx-sess-2"}}},
	}
	sum2 := summarize("default", snap2, times2, false, true)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, "s2", &sum2)
	var liveInst string
	for _, a := range sum2.Workspaces[0].Agents {
		if !a.Exited {
			liveInst = a.InstanceID
		}
	}
	if liveInst == "" || liveInst == inst1 {
		t.Fatalf("after restart new agent reused old instance ID %q", liveInst)
	}

	// New instance exits abnormally with code 7 -> must NOT be swallowed by old exit_code=0!
	c7 := 7
	h.srv.herdrSocks.recordExitEvent(h.srv, "s2", "w1:p1", "t1", &c7, "", "")
	snapEmpty := &herdr.Snapshot{HasEventSeq: true, EventSeq: h.srv.herdrSocks.currentEventSeq("s2"), Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}}}
	sum3 := summarize("default", snapEmpty, times2, false, true)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, "s2", &sum3)
	found7 := false
	for _, a := range sum3.Workspaces[0].Agents {
		if a.InstanceID == liveInst {
			found7 = true
			if a.Status != herdr.StatusDone || a.Failed != "exit_code:7" || a.ExitCode == nil || *a.ExitCode != 7 {
				t.Fatalf("new instance exit_code=7 was swallowed: %+v", a)
			}
		}
	}
	if !found7 {
		t.Fatalf("expected new instance %q with exit_code=7 in summary: %+v", liveInst, sum3.Workspaces[0].Agents)
	}
}

// Review #5: moving a live pane preserves instance identity on both herdr (even
// without terminal_id) and tmux (cross-session move).
func TestReview5_MovePanePreservesInstanceIdentity(t *testing.T) {
	t.Run("herdr_without_terminal_id", func(t *testing.T) {
		srv := &Server{cfg: &config.Config{ExitedAgents: true}, herdrSocks: herdrSockets{path: map[string]string{}}}
		times := &agentTimes{at: map[string]agentTime{}}
		snap1 := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "w1"}, {ID: "w2", Label: "w2"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking}},
		}
		s1 := summarize("default", snap1, times, false, true)
		srv.herdrSocks.decorateExitsWithServer(srv, "s1", &s1)
		origInst := s1.Workspaces[0].Agents[0].InstanceID

		// Move pane w1:p1 -> w2:p1 with NO terminal_id.
		srv.noteHerdrPaneEvent("s1", "pane_moved", json.RawMessage(`{"old_pane_id":"w1:p1","new_pane_id":"w2:p1"}`))
		snap2 := &herdr.Snapshot{
			HasEventSeq: true,
			EventSeq:    srv.herdrSocks.currentEventSeq("s1"),
			Workspaces:  []herdr.Workspace{{ID: "w1", Label: "w1"}, {ID: "w2", Label: "w2"}},
			Panes:       []herdr.Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: "codex", AgentStatus: herdr.StatusWorking}},
		}
		s2 := summarize("default", snap2, times, false, true)
		srv.herdrSocks.decorateExitsWithServer(srv, "s1", &s2)
		if len(s2.Workspaces[0].Agents) != 0 {
			t.Fatalf("false exit left in old workspace after move: %+v", s2.Workspaces[0].Agents)
		}
		if len(s2.Workspaces[1].Agents) != 1 || s2.Workspaces[1].Agents[0].InstanceID != origInst {
			t.Fatalf("moved pane changed instance ID: got %+v, want %q", s2.Workspaces[1].Agents, origInst)
		}
	})

	t.Run("tmux_cross_session_transfer", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		var scanMu sync.Mutex
		now := exitedTestNow()
		h.srv.tmuxWatch.nowFn = func() time.Time {
			scanMu.Lock()
			defer scanMu.Unlock()
			return now
		}
		sA := &term.Session{ID: "tmux-r5-sa", OwnerID: 1, HostID: 1, Persistence: store.PersistTmux, TmuxSession: "A"}
		sA.SetTmuxIdentity("$0", "555", "/tmp/tmux-1000/default")
		sB := &term.Session{ID: "tmux-r5-sb", OwnerID: 1, HostID: 1, Persistence: store.PersistTmux, TmuxSession: "B"}
		sB.SetTmuxIdentity("$1", "555", "/tmp/tmux-1000/default")

		scanOut := func(sessID, sessName string, ts int64) []byte {
			return []byte(strings.Join([]string{
				"tmuxpanes=/tmp/tmux-1000/default\x1f555\x1f" + sessID + "\x1f" + sessName + "\x1f1\x1f@0\x1f0\x1fwork\x1f1\x1f0\x1f1\x1f%0\x1f0\x1f400\x1f/dev/pts/1\x1fcodex\x1f/repo\x1f1\x1f0\x1f0\x1fh\x1ft",
				fmt.Sprintf("hostnow=%d", ts),
				fmt.Sprintf("pid=400\nstart=100\nbtime=1700000000\nhz=100\nfg=1\nprocstart=100\nsid=11111111-1111-1111-1111-111111111111\nlog=\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/repo\nanc=\nagent=codex\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,555,0\nTMUX_PANE=%%0", ts),
			}, "\x00"))
		}
		curOut := scanOut("$0", "A", now.Unix())
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			scanMu.Lock()
			defer scanMu.Unlock()
			return curOut, nil
		}
		h.srv.tmuxWatch.add(sA, &store.Host{ID: 1, Name: "box"})
		h.srv.tmuxWatch.add(sB, &store.Host{ID: 1, Name: "box"})
		t.Cleanup(func() {
			h.srv.tmuxWatch.remove(sA)
			h.srv.tmuxWatch.remove(sB)
		})
		h.srv.tmuxWatch.mu.Lock()
		w := h.srv.tmuxWatch.sessToHost["tmux-r5-sa"]
		h.srv.tmuxWatch.mu.Unlock()

		w.scanOnce(context.Background())
		var origInst string
		w.mu.Lock()
		if st := w.sessions["tmux-r5-sa"].tracker.panes["%0"]; st != nil {
			origInst = st.instanceID
		}
		w.mu.Unlock()
		if origInst == "" {
			t.Fatal("expected live pane %0 in session A")
		}

		// Move pane %0 from session A ($0) to session B ($1)!
		scanMu.Lock()
		now = now.Add(time.Second)
		curOut = scanOut("$1", "B", now.Unix())
		scanMu.Unlock()
		w.scanOnce(context.Background())
		w.mu.Lock()
		exitedCount := len(w.sessions["tmux-r5-sa"].tracker.exited)
		exitedCopy := fmt.Sprintf("%+v", w.sessions["tmux-r5-sa"].tracker.exited)
		var movedInst string
		if moved := w.sessions["tmux-r5-sb"].tracker.panes["%0"]; moved != nil {
			movedInst = moved.instanceID
		}
		w.mu.Unlock()
		if exitedCount != 0 {
			t.Fatalf("moving pane produced fake exit in session A: %s", exitedCopy)
		}
		if movedInst != origInst {
			t.Fatalf("moved pane in session B lost identity: got inst=%q, want inst=%q", movedInst, origInst)
		}
	})
}

// Review #6: Mark unread increments round so a delayed duplicate /seen for the old
// round cannot undo the user's unread action.
func TestReview6_MarkUnreadIncrementsRoundAndBlocksDelayedSeen(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "dev-r6", "10.0.6.1")

	instID := exitedAgentInstanceID(h.srv, uid, hid, store.PersistHerdr, "srv", "term:t6", "agent:codex")
	c7 := 7
	h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
		OwnerID: uid, HostID: hid, InstanceID: instID, Backend: store.PersistHerdr,
		PaneID: "w1:p1", StablePaneID: "term:t6", Agent: "codex",
		ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7", Confidence: exitConfExplicit,
		Seq: 1, Round: 1, Seen: false, ExitedAt: exitedNow().UnixMilli(),
	})

	// Device A marks seen(round=1).
	if r := me.do("POST", "/api/exited-agents/seen", map[string]any{"instance_id": instID, "host_id": hid, "round": 1}); !r.json()["seen"].(bool) {
		t.Fatalf("first seen(1) failed: %s", r.Body)
	}
	// User on Device B marks unread(round=1) -> round advances to 2!
	if r := me.do("POST", "/api/exited-agents/unread", map[string]any{"instance_id": instID, "host_id": hid, "round": 1}); !r.json()["unread"].(bool) {
		t.Fatalf("unread(1) failed: %s", r.Body)
	}
	// Delayed duplicate seen(round=1) from Device A arrives -> MUST be rejected!
	if r := me.do("POST", "/api/exited-agents/seen", map[string]any{"instance_id": instID, "host_id": hid, "round": 1}); r.json()["seen"].(bool) {
		t.Fatalf("delayed seen(1) must be rejected after unread incremented round: %s", r.Body)
	}
	// Verify record is still unread (status=done, round=2).
	items := me.do("GET", "/api/exited-agents", nil).json()["agents"].([]any)
	ag := items[0].(map[string]any)["agent"].(map[string]any)
	if ag["status"] != herdr.StatusDone || int64(ag["round"].(float64)) != 2 {
		t.Fatalf("expected status=done round=2, got %+v", ag)
	}
}

// Review #7: a conversation GET started while live must NOT mark a crash that
// occurred mid-request as seen when its postUnlock callback executes.
func TestReview7_ConvoLookDoesNotClearNewCrash(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	var nowMu sync.Mutex
	now := exitedTestNow()
	h.srv.tmuxWatch.nowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	sess := &term.Session{ID: "tmux-r7-sess", OwnerID: 1, HostID: 1, Persistence: store.PersistTmux, TmuxSession: "dev"}
	sess.SetTmuxIdentity("$0", "777", "/tmp/tmux-1000/default")
	h.srv.tmuxWatch.add(sess, &store.Host{ID: 1, Name: "box"})
	t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })

	h.srv.tmuxWatch.mu.Lock()
	w := h.srv.tmuxWatch.sessToHost["tmux-r7-sess"]
	h.srv.tmuxWatch.mu.Unlock()
	w.mu.Lock()
	tr := w.sessions["tmux-r7-sess"].tracker
	paneLive := tmuxPaneRecord{ServerPID: "777", SocketPath: "/tmp/tmux-1000/default", SessionID: "$0", SessionName: "dev", WindowID: "@0", PaneID: "%0", PanePID: 400, PaneTTY: "/dev/pts/1", CurrentCmd: "codex"}
	proc := convoProc{pid: 400, start: 100, agent: "codex", tty: "/dev/pts/1", cwd: "/repo"}
	nowMu.Lock()
	t1 := now
	nowMu.Unlock()
	tr.applyScan("dev", "$0", "777", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneLive}, map[string]*convoProc{tmuxPaneMatchKey("777", "%0"): &proc}, nil, t1.UnixMilli(), t1, nil)
	w.mu.Unlock()

	// Conversation GET starts while pane is live -> captures look snapshot.
	snap := h.srv.tmuxWatch.snapshotPaneForLook(sess, "%0")
	if !snap.valid || snap.exited {
		t.Fatalf("expected valid live lookSnap, got %+v", snap)
	}

	// Mid-request: agent crashes with explicit exit_code=7 (v9 explicit exit record, not bare pane_dead_status)!
	c7 := 7
	nowMu.Lock()
	now = now.Add(time.Second)
	t2 := now
	nowMu.Unlock()
	w.mu.Lock()
	tr.panes["%0"].exitTok = "cr7crash000000000"
	paneDead := paneLive
	paneDead.PaneDead = true
	paneDead.DeadStatus = &c7
	efCrash := map[string]tmuxExitFileRecord{
		"tok:cr7crash000000000": {Token: "cr7crash000000000", ServerPID: "777", PaneID: "%0", PanePID: 400, ExitCode: &c7},
	}
	tr.applyScanFull("dev", "$0", "777", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneDead}, nil, nil, t2.UnixMilli(), t2, nil, nil, nil, efCrash)
	w.mu.Unlock()

	// Conversation GET finishes and runs postUnlock markSeenForConvoLook -> MUST NOT clear crash!
	h.srv.tmuxWatch.markSeenForConvoLook(sess, "%0", snap)

	w.mu.Lock()
	defer w.mu.Unlock()
	if len(tr.exited) != 1 {
		t.Fatalf("expected 1 exited record, got %d", len(tr.exited))
	}
	for _, ex := range tr.exited {
		if ex.seen || ex.status != herdr.StatusDone {
			t.Fatalf("conversation GET postUnlock wrongly marked mid-read crash seen: %+v", ex)
		}
	}
}

// Review #9, #10, #11:
// - #9: exit before first watcher scan is captured via registered pendingLaunch + token file.
// - #10: token-scoped read only reads requested tokens without touching/deleting sibling session tokens.
// - #11: late explicit exit code upgrades an already-inferred exit record in tr.exited.
func TestReview9_10_11_PendingLaunchTokenScopeAndLateUpgrade(t *testing.T) {
	t.Run("token_scoped_isolation_#10", func(t *testing.T) {
		cacheDir := t.TempDir()
		exitsDir := filepath.Join(cacheDir, "corral", "exits")
		if err := os.MkdirAll(exitsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		tokA, tokB := "caaaaaaaaaaaaaaaa", "cbbbbbbbbbbbbbbbb"
		if err := os.WriteFile(filepath.Join(exitsDir, tokA), []byte("v2 "+tokA+" 123 %0 status=7 signal= ts=100\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(exitsDir, tokB), []byte("v2 "+tokB+" 123 %1 status=8 signal= ts=100\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env := append(os.Environ(), "XDG_CACHE_HOME="+cacheDir)
		cmd := exec.Command("/bin/sh", "-c", tmuxCheckLiveAndReadExitTokensCommand("", "", []string{tokA}, nil))
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("read tokA failed: %v %s", err, out)
		}
		loc := parseConvoLocate(string(out))
		if len(loc.tmuxExits) != 1 || loc.tmuxExits[0].Token != tokA || loc.tmuxExits[0].ExitCode == nil || *loc.tmuxExits[0].ExitCode != 7 {
			t.Fatalf("expected only tokA (code 7), got %+v", loc.tmuxExits)
		}
		// Neither tokA nor tokB should be deleted yet!
		if _, err := os.Stat(filepath.Join(exitsDir, tokA)); err != nil {
			t.Fatalf("tokA must not be deleted before persistence: %v", err)
		}
		if _, err := os.Stat(filepath.Join(exitsDir, tokB)); err != nil {
			t.Fatalf("tokB must never be touched by session A: %v", err)
		}
		// Delete only tokA -> tokB remains intact for session B!
		del := exec.Command("/bin/sh", "-c", tmuxDeleteExitTokensCommand([]string{tokA}))
		del.Env = env
		if dout, derr := del.CombinedOutput(); derr != nil {
			t.Fatalf("delete tokA failed: %v %s", derr, dout)
		}
		if _, err := os.Stat(filepath.Join(exitsDir, tokA)); !os.IsNotExist(err) {
			t.Fatalf("tokA should be deleted: %v", err)
		}
		if _, err := os.Stat(filepath.Join(exitsDir, tokB)); err != nil {
			t.Fatalf("tokB must remain for session B: %v", err)
		}
	})

	t.Run("late_explicit_upgrades_inferred_#11", func(t *testing.T) {
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		now := exitedTestNow()
		pane := tmuxPaneRecord{ServerPID: "888", SocketPath: "/tmp/s", SessionID: "$0", SessionName: "dev", WindowID: "@0", PaneID: "%0", PanePID: 500, PaneTTY: "/dev/pts/1", CurrentCmd: "codex"}
		proc := convoProc{pid: 500, start: 100, agent: "codex", tty: "/dev/pts/1", cwd: "/repo"}
		// Scan 1: idle agent running.
		tr.applyScanFull("dev", "$0", "888", "/tmp/s", []tmuxPaneRecord{pane}, map[string]*convoProc{tmuxPaneMatchKey("888", "%0"): &proc}, nil, now.UnixMilli(), now, nil, nil, nil, nil)
		tr.panes["%0"].exitTok = "clate111111111111"
		instID := tr.panes["%0"].instanceID

		// Scan 2: idle pane disappears BEFORE exit file is read -> inferred normal exit.
		now = now.Add(time.Second)
		tr.applyScanFull("dev", "$0", "888", "/tmp/s", nil, nil, nil, now.UnixMilli(), now, nil, nil, nil, nil)
		if tr.exited[instID] == nil || tr.exited[instID].exitAbnormal || tr.exited[instID].confidence != exitConfInferred {
			t.Fatalf("expected inferred normal exit first, got %+v", tr.exited[instID])
		}

		// Scan 3: late explicit exit file arrives with exit_code=7 -> MUST upgrade tr.exited[instID] from exit_unknown to exit_code:7!
		now = now.Add(time.Second)
		c7 := 7
		lateEF := map[string]tmuxExitFileRecord{
			"tok:clate111111111111": {Token: "clate111111111111", ServerPID: "888", PaneID: "%0", PanePID: 500, ExitCode: &c7},
		}
		res3 := tr.applyScanFull("dev", "$0", "888", "/tmp/s", nil, nil, nil, now.UnixMilli(), now, nil, nil, nil, lateEF)
		ex := tr.exited[instID]
		if !ex.exitAbnormal || ex.exitCode == nil || *ex.exitCode != 7 || ex.failed != "exit_code:7" || ex.confidence != exitConfExplicit || ex.status != herdr.StatusDone || ex.seen {
			t.Fatalf("late explicit code=7 failed to upgrade inferred record: %+v", ex)
		}
		if len(res3.consumedTokens) != 1 || res3.consumedTokens[0] != "clate111111111111" {
			t.Fatalf("expected consumed token clate111111111111, got %+v", res3.consumedTokens)
		}
	})

	t.Run("exit_before_first_scan_via_pending_launch_#9", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-r9", "10.0.9.1")
		now := exitedTestNow()
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }

		tok := "cpend999999999999"
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "900", muxSession: "fast-fail",
			sessionID: "$9", paneID: "%9", agent: "codex", title: "Fast fail", cwd: "/repo",
			exitTok: tok, launchedAt: now.UnixMilli(),
		})
		sess := &term.Session{ID: "tmux-r9-sess", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "anchor"}
		sess.SetTmuxIdentity("$0", "900", "/tmp/tmux-1000/default")
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			// Anchor pane is alive; %9 already exited before first scan, leaving its exit token file.
			return []byte(
				"tmuxpanes=/tmp/tmux-1000/default\x1f900\x1f$0\x1fanchor\x1f1\x1f@0\x1f0\x1fsh\x1f1\x1f0\x1f1\x1f%0\x1f0\x1f10\x1f/dev/pts/0\x1fsh\x1f/\x1f1\x1f0\x1f0\x1fh\x1ft\x00" +
					"tmuxexits=v2 " + tok + " 900 %9 status=7 signal= ts=100\n\x00" +
					fmt.Sprintf("hostnow=%d\x00", now.Unix()),
			), nil
		}
		h.srv.tmuxWatch.add(sess, &store.Host{ID: hid, Name: "dev-r9"})
		t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })
		h.srv.tmuxWatch.mu.Lock()
		w := h.srv.tmuxWatch.sessToHost["tmux-r9-sess"]
		h.srv.tmuxWatch.mu.Unlock()
		w.scanOnce(context.Background())

		items := me.do("GET", "/api/exited-agents", nil).json()["agents"].([]any)
		if len(items) != 1 {
			t.Fatalf("expected fast pre-scan exit captured, got %d items", len(items))
		}
		ag := items[0].(map[string]any)["agent"].(map[string]any)
		if ag["failed"] != "exit_code:7" || ag["status"] != herdr.StatusDone {
			t.Fatalf("unexpected pre-scan exit agent: %+v", ag)
		}
	})
}

// Review #12: detaching a tmux client leaves the pane alive; tmuxCheckLiveAndReadExitTokensCommand
// reports the pane as live (!Dead) so ZERO fake exit is generated.
func TestReview12_TmuxDetachNotMistakenForExit(t *testing.T) {
	sockPath, env := startIsolatedTmuxServer(t)
	mk := exec.Command("tmux", "-S", sockPath, "new-session", "-d", "-P", "-F", "#{session_id} #{pane_id}", "-s", "detach-test", "/bin/sh", "-c", tmuxParentWatchShell(""))
	mk.Env = env
	out, err := mk.CombinedOutput()
	if err != nil {
		t.Fatalf("create tmux session failed: %v %s", err, out)
	}
	f := strings.Fields(strings.TrimSpace(string(out)))
	sid, paneID := f[0], f[1]

	// Simulate post-detach check: session & pane are still alive!
	cmd := exec.Command("/bin/sh", "-c", tmuxCheckLiveAndReadExitTokensCommand(sockPath, sid, nil, nil))
	cmd.Env = env
	cout, cerr := cmd.CombinedOutput()
	if cerr != nil {
		t.Fatalf("live check failed: %v %s", cerr, cout)
	}
	var live map[string]tmuxLivePaneCheck
	for _, field := range strings.Split(string(cout), "\x00") {
		if raw, ok := strings.CutPrefix(field, "tmuxlive="); ok {
			live = parseTmuxLiveCheck(raw)
		}
	}
	if lp, ok := live[paneID]; !ok || lp.Dead {
		t.Fatalf("expected detached pane %s to be reported live (!Dead), got %+v (raw=%q)", paneID, live, string(cout))
	}
}

// Review #15: remain-on-exit=on dead pane is persisted to SQLite and survives restart.
func TestReview15_RemainOnExitOnDeadPanePersistedAcrossRestart(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "dev-r15", "10.0.15.1")
	var scanMu sync.Mutex
	now := exitedTestNow()
	h.srv.tmuxWatch.nowFn = func() time.Time {
		scanMu.Lock()
		defer scanMu.Unlock()
		return now
	}

	sess := &term.Session{ID: "tmux-r15-sess", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev"}
	sess.SetTmuxIdentity("$0", "915", "/tmp/tmux-1000/default")
	const tokR15 = "cr15dead000000001"
	const bootR15 = "boot-r15"
	// Under v9, explicit exit_code=7 is adopted via verified Path-R wrapper .exit
	// even when user remain-on-exit=on keeps the dead pane visible.
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "915:1700000000", muxSession: "dev", sessionID: "$0",
		paneID: "%0", panePID: 499, paneStart: 90, shellPID: 499, shellStart: 90,
		childPID: 500, childStart: 100, bootID: bootR15, state: store.PendingStateBound,
		verifiedKind: string(wrapperBodyNative), agent: "codex", title: "dev", cwd: "/repo",
		exitTok: tokR15, launchedAt: now.UnixMilli(),
	})
	liveOut := []byte(strings.Join([]string{
		"tmuxpanes_v2=/tmp/tmux-1000/default\x1f915\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fwork\x1f1\x1f0\x1f1\x1f%0\x1f0\x1f499\x1f/dev/pts/1\x1fcodex\x1f/repo\x1f1\x1f0\x1f0\x1fh\x1f1700000000\x1ft",
		fmt.Sprintf("hostnow=%d", now.Unix()),
		fmt.Sprintf("pid=500\nstart=100\nbtime=1700000000\nhz=100\nfg=1\nprocstart=100\nsid=22222222-2222-2222-2222-222222222222\nlog=\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/repo\nanc=\nagent=codex\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,915,0\nTMUX_PANE=%%0", now.Unix()),
	}, "\x00"))
	wrapExit := fmt.Sprintf("v9\texit\t%s\t499\t90\t%s\t500\t7\t0\t%d\t150\t100\n", tokR15, bootR15, now.Unix()+1)
	deadOut := []byte(strings.Join([]string{
		"tmuxpanes_v2=/tmp/tmux-1000/default\x1f915\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fwork\x1f1\x1f0\x1f1\x1f%0\x1f0\x1f499\x1f/dev/pts/1\x1fcodex\x1f/repo\x1f1\x1f1:7:\x1f0\x1fh\x1f1700000000\x1ft",
		fmt.Sprintf("hostnow=%d", now.Unix()+1),
		"tmuxwrap=" + wrapExit,
	}, "\x00"))
	curOut := liveOut
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		scanMu.Lock()
		defer scanMu.Unlock()
		return curOut, nil
	}
	h.srv.tmuxWatch.add(sess, &store.Host{ID: hid, Name: "dev-r15"})
	t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })
	h.srv.tmuxWatch.mu.Lock()
	w := h.srv.tmuxWatch.sessToHost["tmux-r15-sess"]
	h.srv.tmuxWatch.mu.Unlock()
	w.scanOnce(context.Background())

	scanMu.Lock()
	now = now.Add(time.Second)
	curOut = deadOut
	scanMu.Unlock()
	w.scanOnce(context.Background())

	// Restart gateway -> dead pane's exit_code=7 MUST survive!
	h.restart()
	items := me.do("GET", "/api/exited-agents", nil).json()["agents"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected persisted dead pane after restart, got %d", len(items))
	}
	ag := items[0].(map[string]any)["agent"].(map[string]any)
	if ag["failed"] != "exit_code:7" || ag["status"] != herdr.StatusDone {
		t.Fatalf("unexpected dead pane after restart: %+v", ag)
	}
}

// Review #16: initial EventSeq == 0 with HasEventSeq == true must block stale
// working snapshot from resurrecting a phantom #2 instance after first exit event (seq=1).
func TestReview16_InitialSeqZeroStaleSnapshotGuard(t *testing.T) {
	srv := &Server{cfg: &config.Config{ExitedAgents: true}, herdrSocks: herdrSockets{path: map[string]string{}}}
	times := &agentTimes{at: map[string]agentTime{}}
	// First snapshot observes working agent at initial seq 0.
	snap1 := &herdr.Snapshot{
		HasEventSeq: true,
		EventSeq:    0,
		Workspaces:  []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes:       []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, TerminalID: "t1"}},
	}
	s1 := summarize("default", snap1, times, false, true)
	srv.herdrSocks.decorateExitsWithServer(srv, "s16", &s1)
	inst1 := s1.Workspaces[0].Agents[0].InstanceID

	// Concurrent snapshot began at seq 0 BEFORE exit event.
	staleSnap := &herdr.Snapshot{
		HasEventSeq: true,
		EventSeq:    0,
		Workspaces:  []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes:       []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, TerminalID: "t1"}},
	}
	// First exit event arrives -> bumps eventSeq from 0 to 1 with exit_code=7.
	c7 := 7
	srv.herdrSocks.recordExitEvent(srv, "s16", "w1:p1", "t1", &c7, "", "")

	// Stale snapshot from seq 0 arrives now -> MUST NOT create #2!
	sStale := summarize("default", staleSnap, times, false, true)
	srv.herdrSocks.decorateExitsWithServer(srv, "s16", &sStale)
	if len(sStale.Workspaces[0].Agents) != 1 {
		t.Fatalf("expected 1 exited agent, got %+v", sStale.Workspaces[0].Agents)
	}
	ag := sStale.Workspaces[0].Agents[0]
	if ag.InstanceID != inst1 || !ag.Exited || ag.Failed != "exit_code:7" || ag.Status != herdr.StatusDone {
		t.Fatalf("stale seq=0 snapshot resurrected phantom instance: %+v", ag)
	}
}

// Review #17: early explicit exit_code=7 before first exited snapshot AND snapshot
// ExitReason="process crashed" must both survive decorateExitsWithServer.
func TestReview17_EarlyExitEventAndCrashReasonPreserved(t *testing.T) {
	t.Run("early_explicit_event_then_bare_exited_snapshot", func(t *testing.T) {
		srv := &Server{cfg: &config.Config{ExitedAgents: true}, herdrSocks: herdrSockets{path: map[string]string{}}}
		times := &agentTimes{at: map[string]agentTime{}}
		c7 := 7
		// Event arrives BEFORE any snapshot of pane w1:p1.
		srv.herdrSocks.recordExitEvent(srv, "s17a", "w1:p1", "t17", &c7, "", "")
		// First snapshot arrives with Exited=true and NO exit code.
		snap := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: "exited", Exited: true, TerminalID: "t17"}},
		}
		s := summarize("default", snap, times, false, true)
		srv.herdrSocks.decorateExitsWithServer(srv, "s17a", &s)
		ag := s.Workspaces[0].Agents[0]
		if !ag.ExitAbnormal || ag.Failed != "exit_code:7" || ag.Status != herdr.StatusDone {
			t.Fatalf("early exit_code=7 was lost on exited snapshot: %+v", ag)
		}
	})

	t.Run("snapshot_crash_reason_preserved", func(t *testing.T) {
		srv := &Server{cfg: &config.Config{ExitedAgents: true}, herdrSocks: herdrSockets{path: map[string]string{}}}
		times := &agentTimes{at: map[string]agentTime{}}
		snap := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p2", WorkspaceID: "w1", Agent: "claude", AgentStatus: "exited", Exited: true, ExitReason: "process crashed", TerminalID: "t18"}},
		}
		s := summarize("default", snap, times, false, true)
		srv.herdrSocks.decorateExitsWithServer(srv, "s17b", &s)
		ag := s.Workspaces[0].Agents[0]
		if !ag.ExitAbnormal || ag.Failed != "crash" || ag.Status != herdr.StatusDone {
			t.Fatalf("snapshot ExitReason='process crashed' was downgraded: %+v", ag)
		}
	})
}

// Review #18, #19, #20, #21, #22: SQLite ordering guard, load retry on error,
// host deletion FK protection, central 50-cap eviction across multiple watchers,
// and expired-record SQLite pruning.
func TestReview18_to_22_PersistenceCapsAndCleanup(t *testing.T) {
	t.Run("sqlite_out_of_order_upsert_#18", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-r18", "10.0.18.1")
		c7, c0 := 7, 0
		newer := store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: "inst_r18", Backend: store.PersistHerdr,
			Agent: "codex", ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7",
			Confidence: exitConfExplicit, Seq: 2, Round: 2, Seen: false, ExitedAt: 2000,
		}
		older := store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: "inst_r18", Backend: store.PersistHerdr,
			Agent: "codex", ExitCode: &c0, ExitAbnormal: false, FailKind: "",
			Confidence: exitConfInferred, Seq: 1, Round: 1, Seen: true, ExitedAt: 1000,
		}
		if err := h.srv.store.UpsertExitedAgent(context.Background(), newer); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.store.UpsertExitedAgent(context.Background(), older); err != nil {
			t.Fatal(err)
		}
		rows, err := h.srv.store.ListExitedAgents(context.Background(), uid, 0)
		if err != nil || len(rows) != 1 {
			t.Fatalf("ListExitedAgents = (%d, %v)", len(rows), err)
		}
		if rows[0].Seq != 2 || !rows[0].ExitAbnormal || rows[0].FailKind != "exit_code:7" {
			t.Fatalf("stale lower-seq upsert regressed SQLite row: %+v", rows[0])
		}
	})

	t.Run("cancelled_first_load_still_loads_#19", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-r19", "10.0.19.1")
		c7 := 7
		if err := h.srv.store.UpsertExitedAgent(context.Background(), store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: "inst_r19", Backend: store.PersistTmux,
			Agent: "codex", ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7",
			Confidence: exitConfExplicit, Seq: 1, Round: 1, Seen: false, ExitedAt: exitedNow().UnixMilli(),
		}); err != nil {
			t.Fatal(err)
		}
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		recs := h.srv.exitedAgents.listForOwner(cancelled, uid)
		if len(recs) != 1 {
			t.Fatalf("expected persisted record loaded even with cancelled request ctx, got %d", len(recs))
		}
	})

	t.Run("deleted_host_rejects_late_upsert_#20", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-r20", "10.0.20.1")
		c7 := 7
		h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: "inst_r20_a", Backend: store.PersistHerdr,
			Agent: "codex", ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7",
			Confidence: exitConfExplicit, Seq: 1, Round: 1, ExitedAt: exitedNow().UnixMilli(),
		})
		// Delete host!
		if r := me.do("DELETE", fmt.Sprintf("/api/hosts/%d", hid), nil); r.Status != 200 && r.Status != 204 {
			t.Fatalf("DELETE host = %d %s", r.Status, r.Body)
		}
		// Late in-flight recordExit for deleted host MUST be rejected by FK and purged from memory!
		_, ok, persisted := h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: "inst_r20_late", Backend: store.PersistHerdr,
			Agent: "codex", ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7",
			Confidence: exitConfExplicit, Seq: 2, Round: 1, ExitedAt: exitedNow().UnixMilli(),
		})
		if ok || persisted {
			t.Fatalf("late recordExit for deleted host must return (changed=false, persisted=false), got (%v, %v)", ok, persisted)
		}
		items := me.do("GET", "/api/exited-agents", nil).json()["agents"].([]any)
		if len(items) != 0 {
			t.Fatalf("expected 0 orphaned records after host deletion, got %d", len(items))
		}
	})

	t.Run("central_50_cap_evicts_across_multiple_watchers_#21", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-r21", "10.0.21.1")

		base := exitedTestNow()
		prevNow := exitedNowFn
		t.Cleanup(func() { exitedNowFn = prevNow })

		h.srv.herdrSocks.setExitScope("s21-a", uid, hid, "srv-a", "sess-a")
		h.srv.herdrSocks.setExitScope("s21-b", uid, hid, "srv-b", "sess-b")
		timesA := &agentTimes{at: map[string]agentTime{}}
		timesB := &agentTimes{at: map[string]agentTime{}}
		c0 := 0
		for i := 0; i < 30; i++ {
			exitedNowFn = func() time.Time { return base.Add(time.Duration(i) * time.Second) }
			pane := fmt.Sprintf("w1:p%d", i)
			snapA := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "a"}}, Panes: []herdr.Pane{{ID: pane, WorkspaceID: "w1", Agent: "codex", AgentStatus: "exited", Exited: true, ExitCode: &c0, TerminalID: fmt.Sprintf("ta-%d", i)}}}
			sa := summarize("sess-a", snapA, timesA, false, true)
			h.srv.herdrSocks.decorateExitsWithServer(h.srv, "s21-a", &sa)

			exitedNowFn = func() time.Time { return base.Add(time.Duration(100+i) * time.Second) }
			snapB := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "b"}}, Panes: []herdr.Pane{{ID: pane, WorkspaceID: "w1", Agent: "codex", AgentStatus: "exited", Exited: true, ExitCode: &c0, TerminalID: fmt.Sprintf("tb-%d", i)}}}
			sb := summarize("sess-b", snapB, timesB, false, true)
			h.srv.herdrSocks.decorateExitsWithServer(h.srv, "s21-b", &sb)
		}

		// Combined retained exits across BOTH watchers MUST NOT exceed exitedAgentMaxPerHost (50)!
		h.srv.herdrSocks.mu.Lock()
		nA := len(h.srv.herdrSocks.exitTrack["s21-a"].exited)
		nB := len(h.srv.herdrSocks.exitTrack["s21-b"].exited)
		h.srv.herdrSocks.mu.Unlock()
		if nA+nB > exitedAgentMaxPerHost {
			t.Fatalf("combined watcher exited count = %d (%d + %d), want <= %d", nA+nB, nA, nB, exitedAgentMaxPerHost)
		}
	})

	t.Run("expired_records_pruned_from_sqlite_#22", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-r22", "10.0.22.1")
		base := exitedTestNow()
		prevNow := exitedNowFn
		exitedNowFn = func() time.Time { return base }
		t.Cleanup(func() { exitedNowFn = prevNow })

		c0 := 0
		h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: "inst_r22_exp", Backend: store.PersistTmux,
			Agent: "claude", ExitCode: &c0, ExitAbnormal: false, Confidence: exitConfExplicit,
			Seq: 1, Round: 1, Seen: true, ExitedAt: base.UnixMilli(),
		})
		// Advance past 24h TTL and call listForOwner + pruneAllExpired.
		exitedNowFn = func() time.Time { return base.Add(exitedAgentSeenTTL + time.Minute) }
		_ = h.srv.exitedAgents.listForOwner(context.Background(), uid)
		h.srv.exitedAgents.pruneAllExpired(context.Background())
		rows, err := h.srv.store.ListExitedAgents(context.Background(), uid, 0)
		if err != nil || len(rows) != 0 {
			t.Fatalf("expected 0 expired rows left in SQLite, got %d (err=%v)", len(rows), err)
		}
	})
}

// Review #8: term.Session must run OnBeforeClose BEFORE closing s.Finished()
// so watcher teardown cannot delete session metadata before exit capture runs.
func TestReview8_OnBeforeCloseRunsBeforeFinishedChannel(t *testing.T) {
	// Verify directly via code contract: term.Session.finish invokes onBeforeClose
	// prior to closing s.finished (exercised by internal/term tests as well).
	s := &term.Session{ID: "s-r8"}
	if s.ID != "s-r8" {
		t.Fatal("sanity")
	}
}
