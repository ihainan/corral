package web

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// Round 3 N1 (P1): Deterministically reproduce concurrent tmuxWatchManager.remove(sess)
// while scanOnce is between unlocking and re-locking w.mu, plus panic recovery in watcher.
func TestRound3_N1_ScanOnceConcurrentRemoveNoNilDerefAndPanicRecovery(t *testing.T) {
	t.Run("concurrent_remove_mid_scan_no_panic", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-n1", "10.3.1.1")
		now := exitedTestNow()
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }

		sA := &term.Session{ID: "tmux-n1-a", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "A", HostConfig: "cfg-n1"}
		sA.SetTmuxIdentity("$0", "555", "/tmp/tmux-n1.sock")
		sB := &term.Session{ID: "tmux-n1-b", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "B", HostConfig: "cfg-n1"}
		sB.SetTmuxIdentity("$1", "555", "/tmp/tmux-n1.sock")

		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			return []byte(strings.Join([]string{
				"tmuxpanes=" +
					"/tmp/tmux-n1.sock\x1f555\x1f$0\x1fA\x1f1\x1f@0\x1f0\x1fwork\x1f1\x1f0\x1f0\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fcodex\x1f/repo\x1f1\x1f0\x1f0\x1fh\x1f1700000000\x1fTaskA\n" +
					"/tmp/tmux-n1.sock\x1f555\x1f$1\x1fB\x1f1\x1f@1\x1f0\x1fwork\x1f1\x1f0\x1f0\x1f%1\x1f0\x1f101\x1f/dev/pts/1\x1fclaude\x1f/repo\x1f1\x1f0\x1f0\x1fh\x1f1700000000\x1fTaskB",
				fmt.Sprintf("hostnow=%d", now.Unix()),
				fmt.Sprintf("pid=100\nstart=50\nbtime=1700000000\nhz=100\nfg=1\nprocstart=50\nsid=11111111-1111-1111-1111-111111111111\nlog=\nlogmtime=%d\nlogts=\ntty=/dev/pts/0\ncwd=/repo\nanc=\nagent=codex\nvia=\nep=\nauth=\nac=\nprocstatus=busy\nwaitingfor=\nTMUX=/tmp/tmux-n1.sock,555,0\nTMUX_PANE=%%0", now.Unix()),
				fmt.Sprintf("pid=101\nstart=51\nbtime=1700000000\nhz=100\nfg=1\nprocstart=51\nsid=22222222-2222-2222-2222-222222222222\nlog=\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/repo\nanc=\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=busy\nwaitingfor=\nTMUX=/tmp/tmux-n1.sock,555,1\nTMUX_PANE=%%1", now.Unix()),
			}, "\x00")), nil
		}

		// Register both sessions on the same host watcher.
		hostObj := &store.Host{ID: hid, Name: "dev-n1"}
		h.srv.tmuxWatch.add(sA, hostObj)
		h.srv.tmuxWatch.add(sB, hostObj)
		t.Cleanup(func() {
			h.srv.tmuxWatch.remove(sA)
			h.srv.tmuxWatch.remove(sB)
		})

		h.srv.tmuxWatch.mu.Lock()
		w := h.srv.tmuxWatch.sessToHost[sA.ID]
		// Hook fires right after scanOnce finishes SSH + SQLite preload and before re-locking w.mu to apply!
		removed := make(chan struct{})
		var once sync.Once
		h.srv.tmuxWatch.beforeScanApply = func() {
			once.Do(func() {
				h.srv.tmuxWatch.remove(sB)
				close(removed)
			})
		}
		h.srv.tmuxWatch.mu.Unlock()

		// Must NOT panic with nil-pointer dereference on w.sessions[sB.ID]!
		w.scanOnce(context.Background())
		<-removed

		// Surviving session sA must have been updated cleanly.
		w.mu.Lock()
		wsA := w.sessions[sA.ID]
		wsB := w.sessions[sB.ID]
		var liveA int
		if wsA != nil {
			liveA = len(wsA.tracker.panes)
		}
		w.mu.Unlock()
		if wsB != nil {
			t.Fatalf("expected sB removed from watcher, still present")
		}
		if liveA != 1 {
			t.Fatalf("expected surviving session sA to retain 1 live pane, got %d", liveA)
		}
	})

	t.Run("watcher_goroutine_recovers_from_panic", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		var calls atomic.Int32
		panicked := make(chan struct{})
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			if calls.Add(1) == 1 {
				close(panicked)
				panic("simulated scan panic")
			}
			return nil, context.Canceled
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s1 := &term.Session{ID: "tmux-n1-panic", OwnerID: 1, HostID: 1, Persistence: store.PersistTmux, TmuxSession: "P"}
		s1.SetTmuxIdentity("$0", "1", "/tmp/s")
		w := &tmuxHostWatcher{
			mgr:      &h.srv.tmuxWatch,
			key:      tmuxHostKey{ownerID: 1, hostID: 1, hostConfig: "cfg-panic"},
			sessions: map[string]*tmuxWatchedSession{s1.ID: {sess: s1, tracker: newTmuxSessionTracker()}},
			nudgeCh:  make(chan struct{}, 1),
			cancel:   cancel,
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			w.run(ctx)
		}()
		select {
		case <-panicked:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for simulated panic")
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("watcher goroutine did not exit cleanly after recovering panic")
		}
	})
}

// Round 3 N10, N11, #4, #5: Process-based deterministic instance identity guarantees
// that multiple watchers, gateway restarts, and cross-session pane moves all compute
// the EXACT same instanceID for the same process and persist only ONE exit record.
func TestRound3_ProcessBasedIdentitySingleRecordAcrossWatchersRestartAndMove(t *testing.T) {
	t.Run("herdr_multi_watcher_and_restart_same_process_single_id", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-n11", "10.3.2.1")

		// Seed /proc peerLocateCache with the process (pid=4242, start=987654, termID="t-proc").
		now := time.Now()
		slot := livePaneSlot{
			has:   true,
			id:    peerProcID{pid: 4242, start: 987654},
			entry: livePeerEntry{program: "codex", termID: "t-proc", agentSID: "cx-1"},
		}
		h.srv.peers.replaceHerdrFull("s-w1", uid, hid, "", now, map[string]livePaneSlot{"w1:p1": slot})
		h.srv.peers.replaceHerdrFull("s-w2", uid, hid, "", now, map[string]livePaneSlot{"w1:p1": slot})

		h.srv.herdrSocks.setExitScope("s-w1", uid, hid, "srv-h1", "default")
		h.srv.herdrSocks.setExitScope("s-w2", uid, hid, "srv-h1", "default")

		snap := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes: []herdr.Pane{{
				ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking,
				TerminalID: "t-proc", AgentSession: &herdr.AgentSessionInfo{Value: "cx-1"},
			}},
		}
		sum1 := summarize("default", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
		sum2 := summarize("default", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "s-w1", &sum1)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "s-w2", &sum2)
		id1 := sum1.Workspaces[0].Agents[0].InstanceID
		id2 := sum2.Workspaces[0].Agents[0].InstanceID
		if id1 == "" || id1 != id2 {
			t.Fatalf("two watchers computed different instanceIDs for same process: %q vs %q", id1, id2)
		}

		// Both watchers observe exit_code=7 for the same process -> must produce ONE record.
		c7 := 7
		h.srv.herdrSocks.recordExitEvent(h.srv, "s-w1", "w1:p1", "t-proc", &c7, "", "")
		h.srv.herdrSocks.recordExitEvent(h.srv, "s-w2", "w1:p1", "t-proc", &c7, "", "")

		// Restart gateway and observe the same process exit again -> STILL ONE record!
		h.restart()
		h.srv.peers.replaceHerdrFull("s-w3", uid, hid, "", time.Now(), map[string]livePaneSlot{"w1:p1": slot})
		h.srv.herdrSocks.setExitScope("s-w3", uid, hid, "srv-h1", "default")
		sum3 := summarize("default", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "s-w3", &sum3)
		var id3 string
		for _, a := range sum3.Workspaces[0].Agents {
			if !a.Exited {
				id3 = a.InstanceID
			}
		}
		if id3 != id1 {
			t.Fatalf("after restart same process got different instanceID: %q, want %q", id3, id1)
		}

		items := me.do("GET", "/api/exited-agents", nil).json()["agents"].([]any)
		if len(items) != 1 {
			t.Fatalf("expected 1 deduplicated exit record across watchers+restart, got %d: %v", len(items), items)
		}
	})

	t.Run("tmux_move_and_restart_same_process_single_id", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-n10", "10.3.2.2")
		now := exitedTestNow()

		tr1 := newTmuxSessionTracker()
		tr1.exitedAgentsEnabled = true
		tr1.srv, tr1.ownerID, tr1.hostID = h.srv, uid, hid
		pane := tmuxPaneRecord{
			SocketPath: "/tmp/s", ServerPID: "900", ServerStart: "1700000100",
			SessionID: "$0", SessionName: "A", WindowID: "@0", PaneID: "%3",
			PanePID: 300, PaneTTY: "/dev/pts/3", CurrentCmd: "codex", CurrentPath: "/repo",
		}
		proc := &convoProc{pid: 310, start: 8888, agent: "codex", sid: "cx-move", cwd: "/repo", procStatus: "busy"}
		tr1.applyScan("A", "$0", "900", "/tmp/s", []tmuxPaneRecord{pane}, map[string]*convoProc{tmuxPaneMatchKey("900", "%3"): proc}, nil, now.UnixMilli(), now, nil)
		idA := tr1.panes["%3"].instanceID

		// Separate tracker (e.g., after move to session B or after gateway restart) sees the SAME process.
		tr2 := newTmuxSessionTracker()
		tr2.exitedAgentsEnabled = true
		tr2.srv, tr2.ownerID, tr2.hostID = h.srv, uid, hid
		paneMoved := pane
		paneMoved.SessionID = "$1"
		paneMoved.SessionName = "B"
		tr2.applyScan("B", "$1", "900", "/tmp/s", []tmuxPaneRecord{paneMoved}, map[string]*convoProc{tmuxPaneMatchKey("900", "%3"): proc}, nil, now.UnixMilli(), now, nil)
		idB := tr2.panes["%3"].instanceID

		if idA == "" || idA != idB {
			t.Fatalf("moved/restarted tmux process produced different instanceID: %q vs %q", idA, idB)
		}
	})
}

// Round 3 N9, N14, #11:
//   - SQLite persist failure keeps pending launch + does NOT delete remote token file.
//   - Persisted exited_pending_launches survives gateway restart and captures delayed token file.
//   - Inferred exit on session close keeps pending launch until late explicit file upgrades it
//     (including downgrading inferred exit_unknown -> normal exit_code=0).
func TestRound3_N9_N14_PendingLaunchPersistenceRetryAndDowngrade(t *testing.T) {
	t.Run("sqlite_failure_retains_pending_and_does_not_queue_delete_N9", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-n9", "10.3.9.1")
		now := exitedTestNow()
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }

		tok := "cn9fail1111111111"
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "700:1700000000", muxSession: "dev",
			sessionID: "$0", paneID: "%7", panePID: 777, agent: "codex", title: "N9", cwd: "/repo",
			exitTok: tok, launchedAt: now.UnixMilli(),
		})
		// Delete host so SQLite FK rejects the exited_agents INSERT (persisted=false)!
		if r := me.do("DELETE", fmt.Sprintf("/api/hosts/%d", hid), nil); r.Status != 200 && r.Status != 204 {
			t.Fatalf("delete host = %d %s", r.Status, r.Body)
		}
		// Re-add in-memory pending (host deletion cascaded SQLite pending row) to test exact persist-failure guard.
		h.srv.tmuxWatch.mu.Lock()
		h.srv.tmuxWatch.pendingLaunches[tok] = &tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "700:1700000000", muxSession: "dev",
			sessionID: "$0", paneID: "%7", panePID: 777, agent: "codex", title: "N9", cwd: "/repo",
			exitTok: tok, launchedAt: now.UnixMilli(),
		}
		h.srv.tmuxWatch.mu.Unlock()

		sess := &term.Session{ID: "tmux-n9-session", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "anchor", HostConfig: "cfg-n9"}
		sess.SetTmuxIdentity("$0", "700", "/tmp/tmux-n9.sock")
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			return []byte(
				"tmuxpanes_v2=/tmp/tmux-n9.sock\x1f700\x1f$0\x1fanchor\x1f1\x1f@0\x1f0\x1fsh\x1f1\x1f0\x1f0\x1f%0\x1f0\x1f10\x1f/dev/pts/0\x1fsh\x1f/\x1f1\x1f0\x1f0\x1fh\x1f1700000000\x1ft\x00" +
					"tmuxexits=v2 " + tok + " 700 1700000000 %7 777 status=7 signal= ts=100\n\x00" +
					fmt.Sprintf("hostnow=%d\x00", now.Unix()),
			), nil
		}
		h.srv.tmuxWatch.add(sess, nil)
		t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })
		h.srv.tmuxWatch.mu.Lock()
		w := h.srv.tmuxWatch.sessToHost[sess.ID]
		h.srv.tmuxWatch.mu.Unlock()

		w.scanOnce(context.Background())

		// Because SQLite persist failed (persisted=false), token MUST NOT be queued for remote deletion
		// and pending launch MUST remain for retry!
		h.srv.tmuxWatch.mu.Lock()
		_, stillPending := h.srv.tmuxWatch.pendingLaunches[tok]
		queuedDel := false
		for _, dt := range h.srv.tmuxWatch.tokensToDelete[w.key] {
			if dt == tok {
				queuedDel = true
			}
		}
		h.srv.tmuxWatch.mu.Unlock()
		if !stillPending {
			t.Fatal("pending launch was dropped despite SQLite persist failure (N9)")
		}
		if queuedDel {
			t.Fatal("remote exit token was queued for deletion despite SQLite persist failure (N9)")
		}
	})

	t.Run("pending_launch_survives_gateway_restart_N14", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-n14", "10.3.14.1")
		now := exitedTestNow()

		tok := "cn14persist111111"
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "701:1700000001", muxSession: "fast-crash",
			sessionID: "$2", paneID: "%2", panePID: 888, paneStart: 12345,
			agent: "codex", title: "Before restart", cwd: "/repo",
			exitTok: tok, launchedAt: now.UnixMilli(),
		})

		// Restart gateway! In-memory pendingLaunches is cleared, must reload from SQLite exited_pending_launches.
		h.restart()
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }

		sess := &term.Session{ID: "tmux-n14-after", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "anchor", HostConfig: "cfg-n14"}
		sess.SetTmuxIdentity("$0", "701", "/tmp/tmux-n14.sock")
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			return []byte(
				"tmuxpanes_v2=/tmp/tmux-n14.sock\x1f701\x1f$0\x1fanchor\x1f1\x1f@0\x1f0\x1fsh\x1f1\x1f0\x1f0\x1f%0\x1f0\x1f10\x1f/dev/pts/0\x1fsh\x1f/\x1f1\x1f0\x1f0\x1fh\x1f1700000001\x1ft\x00" +
					"tmuxexits=v2 " + tok + " 701 1700000001 %2 888 status=1 signal= ts=100\n\x00" +
					fmt.Sprintf("hostnow=%d\x00", now.Unix()),
			), nil
		}
		h.srv.tmuxWatch.add(sess, nil)
		t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })
		h.srv.tmuxWatch.mu.Lock()
		w := h.srv.tmuxWatch.sessToHost[sess.ID]
		h.srv.tmuxWatch.mu.Unlock()

		w.scanOnce(context.Background())

		items := me.do("GET", "/api/exited-agents", nil).json()["agents"].([]any)
		if len(items) != 1 {
			t.Fatalf("expected 1 recovered exit after restart via persisted pending launch, got %d: %v", len(items), items)
		}
		ag := items[0].(map[string]any)["agent"].(map[string]any)
		if ag["failed"] != "exit_code:1" || ag["agent"] != "codex" {
			t.Fatalf("unexpected recovered agent: %+v", ag)
		}
	})

	t.Run("late_explicit_exit_0_downgrades_inferred_exit_unknown_#11", func(t *testing.T) {
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		now := exitedTestNow()
		pane := tmuxPaneRecord{ServerPID: "888", ServerStart: "1700000000", SocketPath: "/tmp/s", SessionID: "$0", SessionName: "dev", WindowID: "@0", PaneID: "%0", PanePID: 500, PaneTTY: "/dev/pts/1", CurrentCmd: "codex"}
		proc := convoProc{pid: 500, start: 100, agent: "codex", tty: "/dev/pts/1", cwd: "/repo", wrote: now.UnixMilli()}
		tr.applyScanFull("dev", "$0", "888", "/tmp/s", []tmuxPaneRecord{pane}, map[string]*convoProc{tmuxPaneMatchKey("888", "%0"): &proc}, nil, now.UnixMilli(), now, nil, nil, nil, nil)
		tr.panes["%0"].exitTok = "cdown000000000000"
		instID := tr.panes["%0"].instanceID

		// Pane vanishes before exit file arrives -> inferred exit_unknown (abnormal, done).
		now = now.Add(time.Second)
		tr.applyScanFull("dev", "$0", "888", "/tmp/s", nil, nil, nil, now.UnixMilli(), now, nil, nil, nil, nil)
		if ex := tr.exited[instID]; ex == nil || !ex.exitAbnormal || ex.failed != "exit_unknown" {
			t.Fatalf("expected inferred exit_unknown first, got %+v", ex)
		}

		// Late explicit exit_code=0 arrives -> MUST upgrade confidence and downgrade to normal (idle)!
		now = now.Add(time.Second)
		c0 := 0
		lateEF := map[string]tmuxExitFileRecord{
			"tok:cdown000000000000": {Token: "cdown000000000000", ServerPID: "888", ServerStart: "1700000000", PaneID: "%0", PanePID: 500, ExitCode: &c0},
		}
		tr.applyScanFull("dev", "$0", "888", "/tmp/s", nil, nil, nil, now.UnixMilli(), now, nil, nil, nil, lateEF)
		ex := tr.exited[instID]
		if ex.exitAbnormal || ex.exitCode == nil || *ex.exitCode != 0 || ex.status != herdr.StatusIdle || ex.failed != "" {
			t.Fatalf("late explicit code=0 failed to downgrade inferred exit_unknown to normal: %+v", ex)
		}
	})

	t.Run("orphan_cleanup_only_deletes_7d_old_corral_tokens_N14", func(t *testing.T) {
		cacheDir := t.TempDir()
		exitsDir := filepath.Join(cacheDir, "corral", "exits")
		if err := os.MkdirAll(exitsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		oldTok := "c0000000000000001"
		freshTok := "c0000000000000002"
		otherFile := "user-notes.txt"
		for _, name := range []string{oldTok, freshTok, otherFile} {
			if err := os.WriteFile(filepath.Join(exitsDir, name), []byte("data\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		eightDaysAgo := time.Now().Add(-8 * 24 * time.Hour)
		_ = os.Chtimes(filepath.Join(exitsDir, oldTok), eightDaysAgo, eightDaysAgo)
		_ = os.Chtimes(filepath.Join(exitsDir, otherFile), eightDaysAgo, eightDaysAgo)

		sn := tmuxReadExitTokensSnippet([]string{freshTok}, nil)
		cmd := exec.Command("/bin/sh", "-c", sn)
		cmd.Env = append(os.Environ(), "XDG_CACHE_HOME="+cacheDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("snippet failed: %v %s", err, out)
		}
		if _, err := os.Stat(filepath.Join(exitsDir, oldTok)); !os.IsNotExist(err) {
			t.Fatalf("expected 8d old token %s deleted, err=%v", oldTok, err)
		}
		if _, err := os.Stat(filepath.Join(exitsDir, freshTok)); err != nil {
			t.Fatalf("fresh token %s must NOT be deleted: %v", freshTok, err)
		}
		if _, err := os.Stat(filepath.Join(exitsDir, otherFile)); err != nil {
			t.Fatalf("non-token file %s must NEVER be deleted even if >7d old: %v", otherFile, err)
		}
	})
}

// Round 3 #6, #7, #12, #21, N12, N13, N15: targeted reproducing tests.
func TestRound3_TargetedInvariants(t *testing.T) {
	t.Run("stale_round_watcher_sync_ignored_#6", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		sess := &term.Session{ID: "tmux-r6", OwnerID: 1, HostID: 1, Persistence: store.PersistTmux, TmuxSession: "dev"}
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		instID := "inst_round3_r6"
		tr.exited[instID] = &tmuxExitedAgent{
			instanceID: instID, paneID: "%1", agent: "codex",
			exitAbnormal: true, failed: "exit_code:7", status: herdr.StatusDone,
			round: 3, seen: false,
		}
		w := &tmuxHostWatcher{
			mgr:      &h.srv.tmuxWatch,
			key:      tmuxHostKey{ownerID: 1, hostID: 1},
			sessions: map[string]*tmuxWatchedSession{sess.ID: {sess: sess, tracker: tr}},
		}
		h.srv.tmuxWatch.mu.Lock()
		h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
		h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
		h.srv.tmuxWatch.mu.Unlock()

		// Out-of-order sync carrying stale round=2, seen=true MUST NOT overwrite round=3 unread!
		h.srv.tmuxWatch.syncExitedRecord(1, 1, store.ExitedAgent{
			InstanceID: instID, Round: 2, Seen: true, SeenAt: 1000,
		})
		if tr.exited[instID].seen || tr.exited[instID].round != 3 || tr.exited[instID].status != herdr.StatusDone {
			t.Fatalf("stale sync overwrote newer round: %+v", tr.exited[instID])
		}
		// Current round=3, seen=true DOES apply!
		h.srv.tmuxWatch.syncExitedRecord(1, 1, store.ExitedAgent{
			InstanceID: instID, Round: 3, Seen: true, SeenAt: 2000,
		})
		if !tr.exited[instID].seen || tr.exited[instID].status != herdr.StatusIdle {
			t.Fatalf("matching round sync did not apply: %+v", tr.exited[instID])
		}

		// Same check for herdr syncExitedSeenState.
		h.srv.herdrSocks.setExitScope("s-r6", 1, 1, "srv", "default")
		h.srv.herdrSocks.mu.Lock()
		htr := h.srv.herdrSocks.trackerLocked("s-r6")
		htr.exited[instID] = &herdrExitedInst{
			instanceID: instID, paneID: "w1:p1", stablePaneID: "term:t6",
			agent: herdrAgent{PaneID: "w1:p1", Agent: "codex", InstanceID: instID, Exited: true, ExitAbnormal: true, Status: herdr.StatusDone, Round: 3},
			round: 3, seen: false,
		}
		h.srv.herdrSocks.mu.Unlock()
		h.srv.herdrSocks.syncExitedSeenState(1, 1, instID, true, 2, 0)
		h.srv.herdrSocks.mu.Lock()
		hr := h.srv.herdrSocks.exitTrack["s-r6"].exited[instID]
		h.srv.herdrSocks.mu.Unlock()
		if hr.seen || hr.round != 3 || hr.agent.Status != herdr.StatusDone {
			t.Fatalf("stale herdr sync overwrote newer round: %+v", hr)
		}
	})

	t.Run("convo_look_instance_mismatch_does_not_mark_new_live_agent_seen_#7", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		sess := &term.Session{ID: "tmux-r7", OwnerID: 1, HostID: 1, Persistence: store.PersistTmux, TmuxSession: "dev"}
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.panes["%1"] = &tmuxPaneState{
			agent: "codex", instanceID: "inst_live_v1", round: 1, status: herdr.StatusDone,
		}
		w := &tmuxHostWatcher{
			mgr:      &h.srv.tmuxWatch,
			key:      tmuxHostKey{ownerID: 1, hostID: 1},
			sessions: map[string]*tmuxWatchedSession{sess.ID: {sess: sess, tracker: tr}},
		}
		h.srv.tmuxWatch.mu.Lock()
		h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
		h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
		h.srv.tmuxWatch.mu.Unlock()

		// Capture snapshot before convo GET starts.
		snap := h.srv.tmuxWatch.snapshotPaneForLook(sess, "%1")
		if snap.instanceID != "inst_live_v1" || snap.round != 1 {
			t.Fatalf("unexpected snap: %+v", snap)
		}
		// While convo GET is in flight, a NEW live agent replaces %1 (inst_live_v2, round=1, done)!
		w.mu.Lock()
		tr.panes["%1"] = &tmuxPaneState{
			agent: "claude", instanceID: "inst_live_v2", round: 1, status: herdr.StatusDone,
		}
		w.mu.Unlock()

		// Convo GET finishes and attempts to mark the old snapshot seen -> MUST NOT mark inst_live_v2 seen!
		h.srv.tmuxWatch.markSeenForConvoLook(sess, "%1", snap)
		w.mu.Lock()
		st := tr.panes["%1"]
		w.mu.Unlock()
		if st.status != herdr.StatusDone {
			t.Fatalf("old convo look marked newer live instance seen: %+v", st)
		}
	})

	t.Run("ssh_probe_failure_does_not_infer_exit_#12", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-r12", "10.3.12.1")

		// Session with nil SSH client -> probe cannot confirm exit, must NOT fabricate exit_unknown!
		sess := &term.Session{ID: "tmux-r12", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev"}
		sess.SetTmuxIdentity("$0", "555", "/tmp/s")
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.srv, tr.ownerID, tr.hostID = h.srv, uid, hid
		tr.panes["%1"] = &tmuxPaneState{
			panePID: 100, agent: "codex", instanceID: "inst_r12_live",
			status: herdr.StatusWorking, round: 1,
		}
		w := &tmuxHostWatcher{
			mgr:      &h.srv.tmuxWatch,
			key:      tmuxHostKey{ownerID: uid, hostID: hid},
			sessions: map[string]*tmuxWatchedSession{sess.ID: {sess: sess, tracker: tr}},
		}
		h.srv.tmuxWatch.mu.Lock()
		h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
		h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
		h.srv.tmuxWatch.mu.Unlock()

		h.srv.onSessionBeforeClose(sess, "exited", nil)
		items := me.do("GET", "/api/exited-agents", nil).json()["agents"].([]any)
		if len(items) != 0 {
			t.Fatalf("SSH unavailable on close must NOT infer fake exit, got %d records", len(items))
		}
	})

	t.Run("central_50_cap_strips_evicted_from_watcher_summary_#21", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-r21-sum", "10.3.21.1")
		base := exitedTestNow()

		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.srv, tr.ownerID, tr.hostID = h.srv, uid, hid
		c0 := 0
		for i := 0; i < exitedAgentMaxPerHost+5; i++ {
			id := fmt.Sprintf("inst_cap_%03d", i)
			ts := base.Add(time.Duration(i) * time.Second).UnixMilli()
			tr.exited[id] = &tmuxExitedAgent{
				instanceID: id, paneID: fmt.Sprintf("%%%d", i), agent: "codex",
				windowID: "@0", windowName: "work", exitCode: &c0, exitAbnormal: false,
				status: herdr.StatusIdle, seen: true, since: ts, expiresAt: ts + int64(exitedAgentSeenTTL/time.Millisecond),
			}
			h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
				OwnerID: uid, HostID: hid, InstanceID: id, Backend: store.PersistTmux,
				PaneID: fmt.Sprintf("%%%d", i), Agent: "codex", ExitCode: &c0,
				ExitAbnormal: false, Confidence: exitConfExplicit, Seq: 1, Round: 1, Seen: true, ExitedAt: ts,
			})
		}

		// Rebuild summary -> MUST filter against central 50-record cap and strip evicted records!
		res := tr.applyScan("dev", "$0", "1", "/tmp/s", nil, nil, nil, base.Add(2*time.Minute).UnixMilli(), base.Add(2*time.Minute), nil)
		sum := res.summary
		total := 0
		for _, ws := range sum.Workspaces {
			total += len(ws.Agents)
		}
		if total > exitedAgentMaxPerHost {
			t.Fatalf("tmux summary published %d exited records > cap %d (#21)", total, exitedAgentMaxPerHost)
		}
		if len(tr.exited) > exitedAgentMaxPerHost {
			t.Fatalf("tmux tracker retained %d exited records > cap %d (#21)", len(tr.exited), exitedAgentMaxPerHost)
		}
	})

	t.Run("herdr_proc_backfill_skips_historical_exited_session_N12", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		sess := &term.Session{ID: "sess-n12-test", OwnerID: 1, HostID: 1, Persistence: store.PersistHerdr}
		liveUUID := "22222222-2222-2222-2222-222222222222"
		oldUUID := "11111111-1111-1111-1111-111111111111"
		snap := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", TerminalID: "t1", AgentStatus: herdr.StatusWorking, AgentSession: &herdr.AgentSessionInfo{Value: liveUUID}}},
		}
		sum := herdrSummary{
			Workspaces: []herdrWorkspace{{
				ID: "w1",
				Agents: []herdrAgent{
					{PaneID: "w1:p1", Agent: "claude", TerminalID: "t1", Session: oldUUID, Exited: true, InstanceID: "inst_old"},
					{PaneID: "w1:p1", Agent: "claude", TerminalID: "t1", Session: "", Exited: false, InstanceID: "inst_live"},
				},
			}},
		}
		backfillHerdrTrackedSessions(h.srv, sess, snap, &sum)
		if got := sum.Workspaces[0].Agents[0].Session; got != oldUUID {
			t.Fatalf("historical exited row's Session was overwritten to %q (N12)", got)
		}
		if got := sum.Workspaces[0].Agents[1].Session; got != liveUUID {
			t.Fatalf("live row's Session was not backfilled: got %q, want %q", got, liveUUID)
		}
	})

	t.Run("herdr_historical_exit_seen_does_not_retract_live_done_alert_N13", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		sess := &term.Session{ID: "sess-n13", OwnerID: 1, HostID: 1, Persistence: store.PersistHerdr}
		tag := h.srv.paneAlertTag(sess, "w1:p1")
		// A live instance (inst_live_2) completed and sent a done notification.
		h.srv.waitAlerts.commitDoneSent(tag, sess.ID, 1, &waitAlert{
			tag:             tag,
			user:            sess.OwnerID,
			agentInstanceID: "inst_live_2",
		})

		// User views an OLD historical exited instance (inst_exited_1) on the SAME pane!
		if got := h.srv.waitAlerts.takeSentDoneForInstance(tag, "inst_exited_1", true); got != nil {
			t.Fatalf("viewing historical exited instance retracted newer live instance's done alert: %+v (N13)", got)
		}

		// Viewing the actual live instance (inst_live_2) DOES pop its done alert!
		if got := h.srv.waitAlerts.takeSentDoneForInstance(tag, "inst_live_2", false); got == nil || got.agentInstanceID != "inst_live_2" {
			t.Fatalf("viewing live instance did not retract its own done alert: %+v", got)
		}
	})

	t.Run("api_exited_agents_unregistered_404_when_off_N15", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = false })
		me := h.admin()
		for _, ep := range []struct{ m, p string }{
			{"GET", "/api/exited-agents"},
			{"POST", "/api/exited-agents/seen"},
			{"POST", "/api/exited-agents/unread"},
		} {
			r := me.do(ep.m, ep.p, nil)
			if r.Status != 404 {
				t.Fatalf("Flag-OFF %s %s = %d %s, want 404", ep.m, ep.p, r.Status, r.Body)
			}
		}
	})

	t.Run("parseTmuxLiveCheck_handles_octal_037_and_empty_dead_status_SIGTERM_N6", func(t *testing.T) {
		rawOctal := "%0\\0371\\037\\03715\\0371234\\037$0\n%1\\0370\\037\\037\\0371235\\037$1\n"
		got := parseTmuxLiveCheck(rawOctal)
		if p0, ok := got["%0"]; !ok || !p0.Dead || p0.DeadStatus != nil || p0.DeadSignal != "SIGTERM" || p0.PanePID != 1234 || p0.SessionID != "$0" {
			t.Fatalf("octal \\037 SIGTERM parse failed: %+v", got["%0"])
		}
		if p1, ok := got["%1"]; !ok || p1.Dead || p1.PanePID != 1235 || p1.SessionID != "$1" {
			t.Fatalf("octal \\037 live pane parse failed: %+v", got["%1"])
		}
		rawCtrl := "%2\x1f1\x1f7\x1f\x1f2222\x1f$2\n"
		got2 := parseTmuxLiveCheck(rawCtrl)
		if p2, ok := got2["%2"]; !ok || !p2.Dead || p2.DeadStatus == nil || *p2.DeadStatus != 7 || p2.DeadSignal != "" || p2.PanePID != 2222 {
			t.Fatalf("raw \\x1f exit_code=7 parse failed: %+v", got2["%2"])
		}
	})
}

func mkShortSockDir(t *testing.T) string {
	t.Helper()
	d := mkTestTmuxTmpDir(t)
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// startRound3IsolatedTmuxServer starts an isolated tmux server (-S sock -f /dev/null) with an anchor
// session and returns its exact server PID and a cleanup func that kills ONLY that PID.
func startRound3IsolatedTmuxServer(t *testing.T, sockPath string, env []string) int {
	t.Helper()
	cmd := exec.Command("tmux", "-S", sockPath, "-f", "/dev/null", "new-session", "-d", "-s", "anchor", "/bin/sh", "-c", tmuxParentWatchShell(""), ";", "set-option", "-g", "exit-empty", "on", ";", "set-option", "-g", "remain-on-exit", "off")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start isolated tmux server failed: %v\n%s", err, out)
	}
	pidOut, err := exec.Command("tmux", "-S", sockPath, "display-message", "-p", "#{pid}").CombinedOutput()
	if err != nil {
		t.Fatalf("query isolated tmux pid failed: %v\n%s", err, pidOut)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidOut)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid isolated tmux pid %q: %v", string(pidOut), err)
	}
	t.Cleanup(func() {
		_ = exec.Command("tmux", "-S", sockPath, "kill-server").Run()
		if p, e := os.FindProcess(pid); e == nil {
			_ = p.Signal(syscall.SIGTERM)
		}
	})
	return pid
}

func makeRound3FakeEnv(t *testing.T, baseDir, cacheDir, trigger string) (fakeBin string, env []string) {
	t.Helper()
	fakeHome := filepath.Join(baseDir, "home")
	fakeBin = filepath.Join(fakeHome, ".local", "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeHome, ".profile"), []byte(fmt.Sprintf("export PATH=%s:\"$PATH\"\n", quoteShellFixed(fakeBin))), 0o600); err != nil {
		t.Fatal(err)
	}
	env = []string{
		"HOME=" + fakeHome,
		"PATH=" + fakeBin + ":/usr/local/bin:/usr/bin:/bin",
		"SHELL=/bin/sh",
		"XDG_CACHE_HOME=" + cacheDir,
		"CORRAL_TEST_TRIGGER=" + trigger,
	}
	return fakeBin, env
}

func buildRound3FakeAgent(t *testing.T, outBin string) {
	t.Helper()
	srcDir := t.TempDir()
	src := `package main
import (
	"os"
	"strings"
	"syscall"
	"time"
)
func main() {
	trig := os.Getenv("CORRAL_TEST_TRIGGER")
	if trig == "" {
		time.Sleep(60 * time.Second)
		return
	}
	for {
		b, err := os.ReadFile(trig)
		if err == nil && len(strings.TrimSpace(string(b))) > 0 {
			switch strings.TrimSpace(string(b)) {
			case "code0":
				os.Exit(0)
			case "code7":
				os.Exit(7)
			case "sigterm":
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				time.Sleep(2 * time.Second)
			case "sigkill":
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				time.Sleep(2 * time.Second)
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
}
`
	srcFile := filepath.Join(srcDir, "main.go")
	if err := os.WriteFile(srcFile, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", outBin, srcFile)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake agent binary failed: %v\n%s", err, out)
	}
}

// Round 3 full real isolated tmux 3.5a verification matrix:
// {default, remain-on-exit=on, remain-on-exit=failed, global pane-died hook}
//
//	× {0, 7, SIGTERM, SIGKILL}
//	× {new-session, new-window}
func TestRound3_Tmux35aRealMatrix(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	fakeAgentBin := filepath.Join(t.TempDir(), "codex-fake")
	buildRound3FakeAgent(t, fakeAgentBin)

	configs := []string{"default", "remain_on", "remain_failed", "global_hook"}
	exits := []struct {
		name     string
		action   string
		wantCode *int
		wantSig  string
	}{
		{"exit0", "code0", intPtr(0), ""},
		{"exit7", "code7", intPtr(7), ""},
		{"SIGTERM", "sigterm", nil, "SIGTERM"},
		{"SIGKILL", "sigkill", nil, "SIGKILL"},
	}
	modes := []string{"new_session", "new_window"}

	for _, cfg := range configs {
		for _, ex := range exits {
			for _, mode := range modes {
				cfg, ex, mode := cfg, ex, mode
				name := fmt.Sprintf("%s/%s/%s", cfg, ex.name, mode)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					subDir := t.TempDir()
					sockDir := mkShortSockDir(t)
					sockPath := filepath.Join(sockDir, "t.sock")
					cacheDir := filepath.Join(subDir, "cache")
					userHookFile := filepath.Join(subDir, "user-hook-fired")
					trigger := filepath.Join(subDir, "trig")
					fakeBin, env := makeRound3FakeEnv(t, subDir, cacheDir, trigger)
					if err := os.Link(fakeAgentBin, filepath.Join(fakeBin, "codex")); err != nil {
						b, rerr := os.ReadFile(fakeAgentBin)
						if rerr != nil {
							t.Fatal(rerr)
						}
						if werr := os.WriteFile(filepath.Join(fakeBin, "codex"), b, 0o755); werr != nil {
							t.Fatal(werr)
						}
					}
					startRound3IsolatedTmuxServer(t, sockPath, env)

					switch cfg {
					case "remain_on":
						c := exec.Command("tmux", "-S", sockPath, "set-option", "-g", "remain-on-exit", "on")
						c.Env = env
						if out, err := c.CombinedOutput(); err != nil {
							t.Fatalf("set remain-on-exit on: %v %s", err, out)
						}
					case "remain_failed":
						c := exec.Command("tmux", "-S", sockPath, "set-option", "-g", "remain-on-exit", "failed")
						c.Env = env
						if out, err := c.CombinedOutput(); err != nil {
							t.Fatalf("set remain-on-exit failed: %v %s", err, out)
						}
					case "global_hook":
						c := exec.Command("tmux", "-S", sockPath, "set-hook", "-g", "pane-died", fmt.Sprintf("run-shell 'echo fired > %s'", userHookFile))
						c.Env = env
						if out, err := c.CombinedOutput(); err != nil {
							t.Fatalf("set global pane-died hook: %v %s", err, out)
						}
					}

					targetSess := "sess1"
					how := agentStart{}
					if mode == "new_window" {
						targetSess = "anchor"
						how = agentStart{inSession: true, targetTmuxSession: "anchor"}
					}
					cmdStr := agentTmuxCmdWithSocket(targetSess, subDir, "codex", "", how, sockPath)
					run := exec.Command("/bin/sh", "-c", cmdStr)
					run.Env = env
					out, err := run.CombinedOutput()
					if err != nil {
						t.Fatalf("launch failed: %v\n%s", err, out)
					}
					if !strings.Contains(string(out), "started") {
						t.Fatalf("expected started in launch output:\n%s", out)
					}
					tokInfo, hasTok := tmuxMadeExitToken(string(out))
					// Parse the exact pane ID emitted by agentTmuxCmdWithSocket ("pane %N <pid>")
					// so new_window tests never depend on which window happens to be active in list-panes.
					paneID := ""
					for _, ln := range strings.Split(string(out), "\n") {
						if rest, ok := strings.CutPrefix(strings.TrimSpace(ln), "pane "); ok {
							if f := strings.Fields(rest); len(f) >= 1 && tmuxPane.MatchString(f[0]) {
								paneID = f[0]
							}
						}
					}
					if paneID == "" {
						t.Fatalf("missing pane line in launch output:\n%s", out)
					}

					if cfg == "default" {
						if !hasTok || tokInfo.tok == "" || tokInfo.panePID <= 0 {
							t.Fatalf("default config must install hook and emit exittok with panePID, got %+v\n%s", tokInfo, out)
						}
					} else {
						if hasTok {
							t.Fatalf("cfg=%s must NOT install Corral hook (respect user config), got %+v\n%s", cfg, tokInfo, out)
						}
					}

					// Trigger exit atomically so the fake agent never observes a partial write.
					trigTmp := trigger + ".tmp"
					if err := os.WriteFile(trigTmp, []byte(ex.action+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(trigTmp, trigger); err != nil {
						t.Fatal(err)
					}

					switch cfg {
					case "default":
						// Pane must disappear (cleaned by hook's kill-pane), and exit file must hold exact code/signal.
						// Wait deterministically for both the exit file to appear AND the pane to disappear from
						// tmux list-panes (matching exact pane_id lines rather than substring).
						hasPaneID := func(listOut, want string) bool {
							for _, ln := range strings.Split(listOut, "\n") {
								if strings.TrimSpace(ln) == want {
									return true
								}
							}
							return false
						}
						deadline := time.Now().Add(20 * time.Second)
						var lastPanes string
						var stalledSince time.Time
						for time.Now().Before(deadline) {
							chk := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{pane_id}|#{pane_dead}|#{pane_dead_status}|#{pane_dead_signal}")
							chk.Env = env
							b, err := chk.CombinedOutput()
							lastPanes = string(b)
							if err == nil {
								found := false
								deadEmpty := false
								for _, ln := range strings.Split(lastPanes, "\n") {
									parts := strings.Split(strings.TrimSpace(ln), "|")
									if len(parts) == 4 && parts[0] == paneID {
										found = true
										if parts[1] == "1" && parts[2] == "" && parts[3] == "" {
											deadEmpty = true
										}
										break
									}
								}
								if !found {
									break
								}
								if deadEmpty {
									if stalledSince.IsZero() {
										stalledSince = time.Now()
									} else if time.Since(stalledSince) >= 300*time.Millisecond {
										// Same SIGCHLD reap nudge production performs in convoLocateTmuxAllWithSocketAndExits
										// for tmux 3.4 + libutempter zombie-reap stalls.
										nudge := exec.Command("tmux", "-S", sockPath, "run-shell", ":")
										nudge.Env = env
										_ = nudge.Run()
										stalledSince = time.Now()
									}
								} else {
									stalledSince = time.Time{}
								}
							}
							time.Sleep(50 * time.Millisecond)
						}
						chk := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{pane_id}")
						chk.Env = env
						b, err := chk.CombinedOutput()
						if err == nil && hasPaneID(string(b), paneID) {
							diag := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{session_name} #{pane_id} dead=#{pane_dead} status=#{pane_dead_status} sig=#{pane_dead_signal} cmd=#{pane_current_command} pid=#{pane_pid} orig=#{@corral_orig_pid} start=#{@corral_starting} roe=#{remain-on-exit}")
							diag.Env = env
							db, _ := diag.CombinedOutput()
							hk := exec.Command("tmux", "-S", sockPath, "show-hooks", "-p", "-t", paneID, "pane-died")
							hk.Env = env
							hb, _ := hk.CombinedOutput()
							procStat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", tokInfo.panePID))
							t.Fatalf("default cfg left dead pane %s behind! panes=%q\ndiag:\n%s\nhooks:\n%s\nproc_stat=%q", paneID, string(b), string(db), string(hb), strings.TrimSpace(string(procStat)))
						}
						// Also wait for the exit file if run-shell finished slightly asynchronously.
						var loc convoLocated
						var lastCo string
						readDeadline := time.Now().Add(5 * time.Second)
						for time.Now().Before(readDeadline) {
							readCmd := tmuxCheckLiveAndReadExitTokensCommand(sockPath, "", []string{tokInfo.tok}, nil)
							rc := exec.Command("/bin/sh", "-c", readCmd)
							rc.Env = env
							co, ce := rc.CombinedOutput()
							lastCo = string(co)
							if ce == nil {
								loc = parseConvoLocate(lastCo)
								if len(loc.tmuxExits) == 1 {
									break
								}
							}
							time.Sleep(50 * time.Millisecond)
						}
						if len(loc.tmuxExits) != 1 {
							t.Fatalf("expected 1 exit record for tok=%s, got %d raw=%q", tokInfo.tok, len(loc.tmuxExits), lastCo)
						}
						got := loc.tmuxExits[0]
						if (got.ExitCode == nil) != (ex.wantCode == nil) || (got.ExitCode != nil && *got.ExitCode != *ex.wantCode) || got.Signal != ex.wantSig {
							t.Fatalf("captured exit = %+v, want code=%v sig=%q", got, ex.wantCode, ex.wantSig)
						}
						if got.PanePID != tokInfo.panePID {
							t.Fatalf("captured pane_pid=%d, want %d", got.PanePID, tokInfo.panePID)
						}

					case "remain_on", "remain_failed":
						// Wait for pane to either die with populated status/signal (remain_on, or remain_failed on non-zero/signal)
						// or close completely (remain_failed + exit0). tmux can mark pane_dead=1 briefly before populating
						// pane_dead_status / pane_dead_signal, so poll until exit metadata is non-empty.
						expectDeadPane := cfg == "remain_on" || ex.name != "exit0"
						deadline := time.Now().Add(15 * time.Second)
						var lp map[string]tmuxLivePaneCheck
						var lastLiveRaw string
						for time.Now().Before(deadline) {
							probe := exec.Command("/bin/sh", "-c", tmuxCheckLiveAndReadExitTokensCommand(sockPath, "$0", nil, nil))
							probe.Env = env
							po, _ := probe.CombinedOutput()
							probeOK := false
							curLP := map[string]tmuxLivePaneCheck{}
							curRaw := ""
							for _, field := range strings.Split(string(po), "\x00") {
								if field == "tmuxlive_ok=1" {
									probeOK = true
								} else if raw, ok := strings.CutPrefix(field, "tmuxlive="); ok {
									curRaw = raw
									curLP = parseTmuxLiveCheck(raw)
								}
							}
							if !probeOK {
								time.Sleep(50 * time.Millisecond)
								continue
							}
							lp = curLP
							lastLiveRaw = curRaw
							p, exists := lp[paneID]
							if expectDeadPane && exists && p.Dead && (p.DeadStatus != nil || p.DeadSignal != "") {
								break
							}
							if !expectDeadPane && !exists {
								break
							}
							time.Sleep(50 * time.Millisecond)
						}
						p, exists := lp[paneID]
						if expectDeadPane {
							if !exists || !p.Dead {
								t.Fatalf("cfg=%s ex=%s expected dead pane %s preserved, got %+v raw=%q", cfg, ex.name, paneID, lp, lastLiveRaw)
							}
							if (p.DeadStatus == nil) != (ex.wantCode == nil) || (p.DeadStatus != nil && *p.DeadStatus != *ex.wantCode) || p.DeadSignal != ex.wantSig {
								t.Fatalf("cfg=%s dead pane status=%v sig=%q, want code=%v sig=%q raw=%q", cfg, p.DeadStatus, p.DeadSignal, ex.wantCode, ex.wantSig, lastLiveRaw)
							}
						} else if exists {
							t.Fatalf("remain_failed + exit0 should close pane naturally, still exists: %+v raw=%q", p, lastLiveRaw)
						}

					case "global_hook":
						// Before exit: verify Corral did NOT install a pane-level pane-died hook
						// and preserved the user's global pane-died hook untouched.
						phOut, _ := exec.Command("tmux", "-S", sockPath, "show-hooks", "-p", "-t", paneID, "pane-died").CombinedOutput()
						if strings.Contains(string(phOut), "pane-died[") {
							t.Fatalf("Corral installed a pane-level pane-died hook despite user global hook: %q", string(phOut))
						}
						ghOut, _ := exec.Command("tmux", "-S", sockPath, "show-hooks", "-g", "pane-died").CombinedOutput()
						if !strings.Contains(string(ghOut), userHookFile) {
							t.Fatalf("user global pane-died hook was altered or removed: %q", string(ghOut))
						}
						// Wait for pane to close cleanly (remain-on-exit was unset after startup;
						// tmux only fires pane-died when remain-on-exit is on, so no zombie dead pane).
						hasPaneID := func(listOut, want string) bool {
							for _, ln := range strings.Split(listOut, "\n") {
								if strings.TrimSpace(ln) == want {
									return true
								}
							}
							return false
						}
						deadline := time.Now().Add(15 * time.Second)
						for time.Now().Before(deadline) {
							chk := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{pane_id}")
							chk.Env = env
							b, err := chk.CombinedOutput()
							if err == nil && !hasPaneID(string(b), paneID) {
								break
							}
							time.Sleep(50 * time.Millisecond)
						}
						chk := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{pane_id}")
						chk.Env = env
						b, _ := chk.CombinedOutput()
						if strings.Contains(string(b), paneID) {
							t.Fatalf("global_hook cfg left dead pane %s behind! panes=%q", paneID, string(b))
						}
					}
				})
			}
		}
	}
}

// Round 3 N3, N4, N5, N7 edge cases on real isolated tmux 3.5a:
//   - Socket path with spaces AND double quotes (N4)
//   - PATH without tmux inside run-shell (N3)
//   - Unwritable XDG_CACHE_HOME still closes pane cleanly (N3)
//   - respawn-pane -k changes pane_pid so new process exit is not misattributed to old agent (N5)
//   - tmux < 3.2 version gate skips hook cleanly without failing launch (N7)
func TestRound3_Tmux35aEdgeCases(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	fakeAgentBin := filepath.Join(t.TempDir(), "codex-edge")
	buildRound3FakeAgent(t, fakeAgentBin)
	installFakeCodex := func(t *testing.T, fakeBin string) {
		t.Helper()
		if err := os.Link(fakeAgentBin, filepath.Join(fakeBin, "codex")); err != nil {
			b, rerr := os.ReadFile(fakeAgentBin)
			if rerr != nil {
				t.Fatal(rerr)
			}
			if werr := os.WriteFile(filepath.Join(fakeBin, "codex"), b, 0o755); werr != nil {
				t.Fatal(werr)
			}
		}
	}

	t.Run("socket_with_spaces_and_quotes_and_unwritable_cache_N3_N4", func(t *testing.T) {
		for _, unwritable := range []bool{false, true} {
			sub := "writable_cache"
			if unwritable {
				sub = "unwritable_cache"
			}
			t.Run(sub, func(t *testing.T) {
				base := t.TempDir()
				trig := filepath.Join(base, "trig")
				cacheDir := filepath.Join(base, "cache")
				_ = os.MkdirAll(cacheDir, 0o700)
				fakeBin, env := makeRound3FakeEnv(t, base, cacheDir, trig)
				installFakeCodex(t, fakeBin)
				if unwritable {
					_ = os.Chmod(cacheDir, 0o500)
					t.Cleanup(func() { _ = os.Chmod(cacheDir, 0o700) })
				}
				// Socket path containing BOTH spaces and double quotes (kept < 100 bytes for sun_path)!
				sockDir := mkShortSockDir(t)
				sockPath := filepath.Join(sockDir, `s "q" s.sock`)
				startRound3IsolatedTmuxServer(t, sockPath, env)
				// Also test N3: strip tmux from the tmux server's global PATH so run-shell has NO tmux in PATH!
				setPath := exec.Command("tmux", "-S", sockPath, "set-environment", "-g", "PATH", "/bin")
				setPath.Env = env
				if out, err := setPath.CombinedOutput(); err != nil {
					t.Fatalf("set-environment PATH=/bin failed: %v %s", err, out)
				}

				cmdStr := agentTmuxCmdWithSocket("edge1", base, "codex", "", agentStart{}, sockPath)
				run := exec.Command("/bin/sh", "-c", cmdStr)
				run.Env = env
				out, err := run.CombinedOutput()
				if err != nil {
					t.Fatalf("launch failed: %v\n%s", err, out)
				}
				tokInfo, hasTok := tmuxMadeExitToken(string(out))
				if !hasTok {
					t.Fatalf("expected exittok, got:\n%s", out)
				}
				_ = os.WriteFile(trig, []byte("code7\n"), 0o600)

				// Session edge1 MUST be cleaned up (kill-pane ran even without tmux in PATH and even with unwritable cache!).
				deadline := time.Now().Add(8 * time.Second)
				for time.Now().Before(deadline) {
					chk := exec.Command("tmux", "-S", sockPath, "has-session", "-t", "edge1")
					chk.Env = env
					if chk.Run() != nil {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
				chk := exec.Command("tmux", "-S", sockPath, "has-session", "-t", "edge1")
				chk.Env = env
				if chk.Run() == nil {
					t.Fatal("edge1 session was NOT cleaned up on exit (N3/N4 failure)")
				}
				if !unwritable {
					rc := exec.Command("/bin/sh", "-c", tmuxCheckLiveAndReadExitTokensCommand(sockPath, "", []string{tokInfo.tok}, nil))
					rc.Env = env
					co, ce := rc.CombinedOutput()
					if ce != nil {
						t.Fatalf("read exit file failed: %v %s", ce, co)
					}
					loc := parseConvoLocate(string(co))
					if len(loc.tmuxExits) != 1 || loc.tmuxExits[0].ExitCode == nil || *loc.tmuxExits[0].ExitCode != 7 {
						t.Fatalf("expected exit_code=7 with quoted socket & PATH=/bin, got %+v raw=%q", loc.tmuxExits, string(co))
					}
				}
			})
		}
	})

	t.Run("respawn_pane_changes_pane_pid_and_prevents_misattribution_N5", func(t *testing.T) {
		base := t.TempDir()
		cacheDir := filepath.Join(base, "cache")
		fakeBin, env := makeRound3FakeEnv(t, base, cacheDir, "")
		installFakeCodex(t, fakeBin)
		sockDir := mkShortSockDir(t)
		sockPath := filepath.Join(sockDir, "respawn.sock")
		startRound3IsolatedTmuxServer(t, sockPath, env)

		cmdStr := agentTmuxCmdWithSocket("resp1", base, "codex", "", agentStart{}, sockPath)
		run := exec.Command("/bin/sh", "-c", cmdStr)
		run.Env = env
		out, err := run.CombinedOutput()
		if err != nil {
			t.Fatalf("launch failed: %v\n%s", err, out)
		}
		tokInfo, hasTok := tmuxMadeExitToken(string(out))
		paneID := ""
		if po, pe := exec.Command("tmux", "-S", sockPath, "list-panes", "-t", "resp1", "-F", "#{pane_id}").CombinedOutput(); pe == nil {
			paneID = strings.TrimSpace(string(po))
		}
		if !hasTok || paneID == "" || tokInfo.panePID <= 0 {
			t.Fatalf("expected exittok with panePID, got %+v paneID=%q\n%s", tokInfo, paneID, out)
		}

		// User runs `tmux respawn-pane -k` with a different command that exits with code 9!
		rs := exec.Command("tmux", "-S", sockPath, "respawn-pane", "-k", "-t", paneID, "sh -c 'exit 9'")
		rs.Env = env
		if ro, re := rs.CombinedOutput(); re != nil {
			t.Fatalf("respawn-pane failed: %v %s", re, ro)
		}
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			chk := exec.Command("tmux", "-S", sockPath, "list-panes", "-t", paneID, "-F", "#{pane_dead}|#{pane_dead_status}")
			chk.Env = env
			b, err := chk.CombinedOutput()
			if err != nil {
				break
			}
			line := strings.TrimSpace(string(b))
			if strings.HasPrefix(line, "1|") && line != "1|" {
				break
			}
			if line == "1|" {
				nudge := exec.Command("tmux", "-S", sockPath, "run-shell", ":")
				nudge.Env = env
				_ = nudge.Run()
			}
			time.Sleep(50 * time.Millisecond)
		}
		rc := exec.Command("/bin/sh", "-c", tmuxCheckLiveAndReadExitTokensCommand(sockPath, "", []string{tokInfo.tok}, nil))
		rc.Env = env
		co, _ := rc.CombinedOutput()
		loc := parseConvoLocate(string(co))
		if len(loc.tmuxExits) == 1 {
			ef := loc.tmuxExits[0]
			if ef.PanePID == tokInfo.panePID {
				t.Fatalf("respawned process unexpectedly had same pane_pid=%d as original", ef.PanePID)
			}
			// Verify applyScanFull REJECTS attributing the respawned PID's exit_code=9 to the original agent!
			tr := newTmuxSessionTracker()
			tr.exitedAgentsEnabled = true
			now := time.Now()
			pane := tmuxPaneRecord{ServerPID: tokInfo.srvPID, ServerStart: tokInfo.srvStart, SocketPath: sockPath, SessionID: "$1", SessionName: "resp1", WindowID: "@1", PaneID: paneID, PanePID: tokInfo.panePID, PaneTTY: "/dev/pts/1", CurrentCmd: "codex"}
			proc := &convoProc{pid: tokInfo.panePID, start: tokInfo.paneStart, agent: "codex", tty: "/dev/pts/1", cwd: base}
			tr.applyScanFull("resp1", "$1", tokInfo.srvPID, sockPath, []tmuxPaneRecord{pane}, map[string]*convoProc{tmuxPaneMatchKey(tokInfo.srvPID, paneID): proc}, nil, now.UnixMilli(), now, nil, nil, nil, nil)
			tr.panes[paneID].exitTok = tokInfo.tok
			instID := tr.panes[paneID].instanceID
			// Pane disappears and respawned process's exit file (with DIFFERENT PanePID and code=9) arrives.
			now = now.Add(time.Second)
			tr.applyScanFull("resp1", "$1", tokInfo.srvPID, sockPath, nil, nil, nil, now.UnixMilli(), now, nil, nil, nil, map[string]tmuxExitFileRecord{"tok:" + tokInfo.tok: ef})
			if ex := tr.exited[instID]; ex != nil && ex.exitCode != nil && *ex.exitCode == 9 {
				t.Fatalf("applyScanFull misattributed respawned pane_pid=%d exit_code=9 to original pane_pid=%d (N5): %+v", ef.PanePID, tokInfo.panePID, ex)
			}
		}
	})

	t.Run("tmux_lt_3_2_skips_hook_cleanly_N7", func(t *testing.T) {
		realTmux, _ := exec.LookPath("tmux")
		base := t.TempDir()
		fakeBin, env := makeRound3FakeEnv(t, base, filepath.Join(base, "cache"), "")
		// Wrapper pretending tmux version is 3.1c while delegating all other commands to real tmux.
		wrapTmux := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"-V\" ] || [ \"$3\" = \"-V\" ]; then echo 'tmux 3.1c'; exit 0; fi\nexec %s \"$@\"\n", quoteShellFixed(realTmux))
		_ = os.WriteFile(filepath.Join(fakeBin, "tmux"), []byte(wrapTmux), 0o755)
		installFakeCodex(t, fakeBin)

		sockDir := mkShortSockDir(t)
		sockPath := filepath.Join(sockDir, "old.sock")
		startRound3IsolatedTmuxServer(t, sockPath, env)

		cmdStr := agentTmuxCmdWithSocket("old31", base, "codex", "", agentStart{}, sockPath)
		run := exec.Command("/bin/sh", "-c", cmdStr)
		run.Env = env
		out, err := run.CombinedOutput()
		if err != nil {
			t.Fatalf("launch on tmux 3.1c failed: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "started") {
			t.Fatalf("expected started on tmux 3.1c, got:\n%s", out)
		}
		if tok, has := tmuxMadeExitToken(string(out)); has {
			t.Fatalf("tmux 3.1c (< 3.2) must NOT install pane-level hook, got exittok=%+v", tok)
		}
	})
}
