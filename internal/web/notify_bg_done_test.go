package web

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestNotifyDoneWithBackgroundRunningAndBgMoved(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	seq := 0
	patch := func(set map[string]any) {
		seq++
		mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
			"user": uid, "writer": "bg-done-notify", "seq": seq, "set": set,
		}), http.StatusOK, "patch settings")
	}

	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	// --- Part A: herdr session ---
	sessID := "bgdone-herdr-1"
	pane := herdr.Pane{
		ID:          "w1:p1",
		WorkspaceID: "w1",
		Agent:       "claude",
		AgentStatus: herdr.StatusDone,
		Label:       "Main Task",
		TerminalID:  "t-main",
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes:      []herdr.Pane{pane},
	}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-bgdone.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv1", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)

	settled := make(chan struct{})
	close(settled)
	bg := newBgProber(nil)
	h.srv.herdrSocks.setBg(sessID, bg)

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// 1. working -> done with 2 background tasks running: sends "done" with bilingual count.
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{state: bgRunning, n: 2, said: "Finished summary.", settled: settled}
	bg.mu.Unlock()
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("working->done (n=2): got %+v, want 1 done note", got)
	}
	if !strings.Contains(got[0].Body, "2 background tasks still running") {
		t.Fatalf("working->done (n=2) Body = %q, want 2 background tasks still running", got[0].Body)
	}
	if !strings.Contains(got[0].BodyZh, "还有 2 个后台任务在运行") {
		t.Fatalf("working->done (n=2) BodyZh = %q, want 还有 2 个后台任务在运行", got[0].BodyZh)
	}
	if !strings.Contains(got[0].Detail, "2 background tasks still running") || !strings.Contains(got[0].DetailZh, "还有 2 个后台任务在运行") {
		t.Fatalf("working->done (n=2) Detail/DetailZh missing bg note: %q / %q", got[0].Detail, got[0].DetailZh)
	}

	// 2. working -> done with 1 background task running: singular English, count 1 Chinese.
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{state: bgRunning, n: 1, said: "Draft ready.", settled: settled}
	bg.mu.Unlock()
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if !strings.Contains(got[0].Body, "1 background task still running") || !strings.Contains(got[0].BodyZh, "还有 1 个后台任务在运行") {
		t.Fatalf("working->done (n=1) Body/BodyZh = %q / %q", got[0].Body, got[0].BodyZh)
	}

	// 3. working -> done with unknown background count (n=0): omits number in both languages.
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{state: bgRunning, n: 0, said: "Output ready.", settled: settled}
	bg.mu.Unlock()
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if !strings.Contains(got[0].Body, "Background tasks still running") || !strings.Contains(got[0].BodyZh, "还有后台任务在运行") {
		t.Fatalf("working->done (n=0) Body/BodyZh = %q / %q", got[0].Body, got[0].BodyZh)
	}

	// 4. blocked -> done (wait alert upgrade path) with bgRunning (n=2): upgrades to "done" with bg note.
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{state: bgRunning, n: 2, said: "Applied changes.", settled: settled}
	bg.mu.Unlock()
	resetNotes()
	blockedPane := pane
	blockedPane.AgentStatus = herdr.StatusBlocked
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: blockedPane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	_ = waitForNotes(t, notes, mu, 1, time.Second)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || !got[0].Replace {
		t.Fatalf("blocked->done (bgRunning): got %+v, want 1 replacement done note", got)
	}
	if !strings.Contains(got[0].Body, "2 background tasks still running") || !strings.Contains(got[0].BodyZh, "还有 2 个后台任务在运行") {
		t.Fatalf("blocked->done (bgRunning) Body/BodyZh = %q / %q", got[0].Body, got[0].BodyZh)
	}

	// 5. NotifyDone=false still suppresses done push even when bgRunning.
	patch(map[string]any{"notifyDone": false})
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("notifyDone=false with bgRunning sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()
	patch(map[string]any{"notifyDone": true})

	// 6. bgMoved (round superseded by newer round in bgProber) suppresses done push.
	rounds := newSeenRounds(nil, nil)
	rounds.changed(pane.ID, herdr.StatusDone, "")
	h.srv.herdrSocks.setRounds(sessID, rounds)
	curRound, ok := rounds.current(pane.ID)
	if !ok || curRound.n <= 0 {
		t.Fatalf("expected active round for %s, got ok=%v cur=%+v", pane.ID, ok, curRound)
	}
	bg.mu.Lock()
	// Mismatched round causes bgProber.await to return bgMoved.
	bg.panes[pane.ID] = &bgPane{round: curRound.n + 1, state: bgRunning, n: 2, settled: settled}
	bg.mu.Unlock()
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("working->done with bgMoved sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()

	// 7. blocked -> done with bgMoved does NOT upgrade to "done" (falls back to handled replacement).
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: blockedPane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	_ = waitForNotes(t, notes, mu, 1, time.Second)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "handled" {
		t.Fatalf("blocked->done with bgMoved: got %+v, want handled replacement only", got)
	}

	// --- Part B: tmux persistence path behaves identically ---
	tmuxSessID := "bgdone-tmux-1"
	tmuxPane := herdr.Pane{
		ID:          "%0",
		WorkspaceID: "main",
		Agent:       "claude",
		AgentStatus: herdr.StatusDone,
		Label:       "Tmux Task",
	}
	tmuxBg := newBgProber(nil)
	tmuxBg.panes[tmuxPane.ID] = &bgPane{state: bgRunning, n: 3, said: "Tmux done.", settled: settled}
	h.srv.herdrSocks.setBg(tmuxSessID, tmuxBg)
	tmuxSess := &term.Session{ID: tmuxSessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistTmux}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(tmuxSess)
		h.srv.notifyWg.Wait()
	})

	resetNotes()
	h.srv.onHerdrTransition(tmuxSess, host, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux working->done (bgRunning): got %+v, want 1 done note", got)
	}
	if !strings.Contains(got[0].Body, "3 background tasks still running") || !strings.Contains(got[0].BodyZh, "还有 3 个后台任务在运行") {
		t.Fatalf("tmux working->done Body/BodyZh = %q / %q", got[0].Body, got[0].BodyZh)
	}

	// tmux blocked -> done with bgRunning also upgrades to "done" with bg note.
	resetNotes()
	tmuxBlocked := tmuxPane
	tmuxBlocked.AgentStatus = herdr.StatusBlocked
	h.srv.onHerdrTransition(tmuxSess, host, herdr.Transition{Pane: tmuxBlocked, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	_ = waitForNotes(t, notes, mu, 1, time.Second)
	resetNotes()
	h.srv.onHerdrTransition(tmuxSess, host, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusBlocked, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || !got[0].Replace {
		t.Fatalf("tmux blocked->done (bgRunning): got %+v, want 1 replacement done note", got)
	}
	if !strings.Contains(got[0].Body, "3 background tasks still running") || !strings.Contains(got[0].BodyZh, "还有 3 个后台任务在运行") {
		t.Fatalf("tmux blocked->done Body/BodyZh = %q / %q", got[0].Body, got[0].BodyZh)
	}
}

func TestNotifyDonePerRoundDedupBgCmdsAndWatchedReplace(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	seq := 0
	patch := func(set map[string]any) {
		seq++
		mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
			"user": uid, "writer": "bg-done-fix1", "seq": seq, "set": set,
		}), http.StatusOK, "patch settings")
	}

	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	// --- Item 2: per-round dedup on bg.setBack replay, while next round still pushes ---
	sessID := "bgdone-dedup-1"
	const claudeSID = "11111111-1111-1111-1111-111111111111"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: claudeSID},
		Label:        "Dedup Task",
		TerminalID:   "t-dedup",
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes:      []herdr.Pane{pane},
	}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-dedup.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-dedup", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)

	rounds := newSeenRounds(nil, nil)
	rounds.changed(pane.ID, herdr.StatusDone, claudeSID)
	r1, ok := rounds.current(pane.ID)
	if !ok || r1.n <= 0 {
		t.Fatalf("expected round 1, got ok=%v r=%+v", ok, r1)
	}
	h.srv.herdrSocks.setRounds(sessID, rounds)

	settled := make(chan struct{})
	close(settled)
	bg := newBgProber(nil)
	bg.panes[pane.ID] = &bgPane{session: claudeSID, round: r1.n, state: bgRunning, n: 2, said: "Turn 1 done.", settled: settled}
	h.srv.herdrSocks.setBg(sessID, bg)

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// First push for round 1 with bgRunning delivers "done".
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || !strings.Contains(got[0].Body, "2 background tasks still running") {
		t.Fatalf("round 1 first push: got %+v", got)
	}

	// Subagents finish without an intermediate working snapshot -> bgProber moves to bgNone
	// and bg.setBack replays working->done for the SAME round 1 -> MUST NOT push a second time.
	bg.mu.Lock()
	bg.panes[pane.ID].state = bgNone
	bg.panes[pane.ID].n = 0
	bg.panes[pane.ID].said = "Subagents back."
	bg.mu.Unlock()
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("bg.setBack replay for same round %d pushed %d duplicate notes: %+v", r1.n, len(*notes), *notes)
	}
	mu.Unlock()

	// Next turn (round 2) finishes normally -> MUST push again.
	rounds.changed(pane.ID, herdr.StatusWorking, claudeSID)
	rounds.changed(pane.ID, herdr.StatusDone, claudeSID)
	r2, ok := rounds.current(pane.ID)
	if !ok || r2.n <= r1.n {
		t.Fatalf("expected round 2 > %d, got ok=%v r=%+v", r1.n, ok, r2)
	}
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{session: claudeSID, round: r2.n, state: bgNone, said: "Turn 2 done.", settled: settled}
	bg.mu.Unlock()
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("round 2 push: got %+v, want 1 done note", got)
	}

	// --- Item 6: background commands only (herdr cmdProber + tmux tmuxCmds) & combined count ---
	// 6a. Herdr session with NO bgRunning subagents, only 2 background commands in cmdProber.
	rounds.changed(pane.ID, herdr.StatusWorking, claudeSID)
	rounds.changed(pane.ID, herdr.StatusDone, claudeSID)
	r3, _ := rounds.current(pane.ID)
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{session: claudeSID, round: r3.n, state: bgNone, said: "Server started.", settled: settled}
	bg.mu.Unlock()

	cp := newCmdProber(nil)
	now := time.Now()
	cp.mu.Lock()
	cp.at = now
	cp.ended[pane.ID] = cmdPane{session: claudeSID, from: now.Add(-time.Second), told: now}
	cp.cmds = map[string][]bgCmd{
		claudeSID: {
			{Task: "t-dev", Title: "pnpm dev", quiet: true},
			{Task: "t-watch", Title: "npm test -- --watch", quiet: true},
		},
	}
	cp.mu.Unlock()
	h.srv.herdrSocks.setCmds(sessID, cp)

	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("herdr bg cmds only: got %+v", got)
	}
	if !strings.Contains(got[0].Body, "2 background tasks still running") || !strings.Contains(got[0].BodyZh, "还有 2 个后台任务在运行") {
		t.Fatalf("herdr bg cmds only Body/BodyZh = %q / %q", got[0].Body, got[0].BodyZh)
	}

	// 6b. Herdr session with BOTH 1 subagent (bgProber) + 2 background cmds (cmdProber) = 3 total.
	rounds.changed(pane.ID, herdr.StatusWorking, claudeSID)
	rounds.changed(pane.ID, herdr.StatusDone, claudeSID)
	r4, _ := rounds.current(pane.ID)
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{session: claudeSID, round: r4.n, state: bgRunning, n: 1, said: "Both running.", settled: settled}
	bg.mu.Unlock()
	// Simulate turn just ended (ended.from > cp.at): quiet background cmds still counted, non-quiet ignored.
	cp.mu.Lock()
	cp.ended[pane.ID] = cmdPane{session: claudeSID, from: now.Add(time.Second), told: now.Add(time.Second)}
	cp.cmds[claudeSID] = []bgCmd{
		{Task: "t-dev", Title: "pnpm dev", quiet: true},
		{Task: "t-watch", Title: "npm test -- --watch", quiet: true},
		{Task: "t-fg", Title: "ls -la", quiet: false},
	}
	cp.mu.Unlock()

	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || !strings.Contains(got[0].Body, "3 background tasks still running") || !strings.Contains(got[0].BodyZh, "还有 3 个后台任务在运行") {
		t.Fatalf("herdr subagent+cmds combined: got Body=%q BodyZh=%q", got[0].Body, got[0].BodyZh)
	}

	// 6c. Real tmux path: NO bgProber, only s.tmuxCmds cmdProber with 1 dev server.
	tmuxSessID := "bgdone-tmux-cmds-1"
	const tmuxSID = "22222222-2222-2222-2222-222222222222"
	tmuxPane := herdr.Pane{
		ID:           "%0",
		WorkspaceID:  "main",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: tmuxSID},
		Label:        "Tmux Dev Server",
	}
	tmuxCP := newCmdProber(nil)
	tmuxCP.mu.Lock()
	tmuxCP.at = now
	tmuxCP.ended[tmuxPane.ID] = cmdPane{session: tmuxSID, from: now.Add(-time.Second), told: now}
	tmuxCP.cmds = map[string][]bgCmd{
		tmuxSID: {{Task: "t-srv", Title: "vite", quiet: true}},
	}
	tmuxCP.mu.Unlock()
	h.srv.tmuxCmds.Store(tmuxSessID, tmuxCP)
	t.Cleanup(func() { h.srv.tmuxCmds.Delete(tmuxSessID) })

	tmuxSess := &term.Session{ID: tmuxSessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistTmux}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(tmuxSess)
		h.srv.notifyWg.Wait()
	})
	resetNotes()
	h.srv.onHerdrTransition(tmuxSess, host, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux cmdProber only: got %+v", got)
	}
	if !strings.Contains(got[0].Body, "1 background task still running") || !strings.Contains(got[0].BodyZh, "还有 1 个后台任务在运行") {
		t.Fatalf("tmux cmdProber only Body/BodyZh = %q / %q", got[0].Body, got[0].BodyZh)
	}

	// --- Item 7: blocked -> done replacement path respects paneWatched (quiet "handled", no done ring) ---
	patch(map[string]any{"notifyDoneSound": true})
	rounds.changed(pane.ID, herdr.StatusWorking, claudeSID)
	rounds.changed(pane.ID, herdr.StatusBlocked, claudeSID)
	blockedPane := pane
	blockedPane.AgentStatus = herdr.StatusBlocked
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: blockedPane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	_ = waitForNotes(t, notes, mu, 1, time.Second)

	// User opens and watches the pane before answering; pane goes blocked -> done with bgRunning.
	h.srv.looks.note(sessID, pane.ID, "watch-1")
	t.Cleanup(func() { h.srv.looks.end(sessID, pane.ID, "watch-1") })
	rounds.changed(pane.ID, herdr.StatusDone, claudeSID)
	r5, _ := rounds.current(pane.ID)
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{session: claudeSID, round: r5.n, state: bgRunning, n: 2, said: "Done while watched.", settled: settled}
	bg.mu.Unlock()

	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "handled" || !got[0].Quiet || !got[0].Replace {
		t.Fatalf("watched blocked->done with bgRunning: got %+v, want quiet handled replacement only", got)
	}
	h.srv.looks.end(sessID, pane.ID, "watch-1")
	patch(map[string]any{"notifyDoneSound": false})
}

func TestNotifyDoneRoundDedupReconnectAndReset(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	sessID := "bgdone-reconnect-1"
	const claudeSID = "33333333-3333-3333-3333-333333333333"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: claudeSID},
		Label:        "Reconnect Task",
		TerminalID:   "t-reconnect",
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes:      []herdr.Pane{pane},
	}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-reconnect.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-reconnect", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	settled := make(chan struct{})
	close(settled)
	bg := newBgProber(nil)
	h.srv.herdrSocks.setBg(sessID, bg)

	// 1. Watcher #1 advances pane to a high round (round 5) and sends done;
	// same-round replay is suppressed.
	base := time.Now()
	rounds1 := newSeenRounds(nil, nil)
	rounds1.changed(pane.ID, herdr.StatusWorking, claudeSID)
	rounds1.changed(pane.ID, herdr.StatusDone, claudeSID)
	rounds1.changed(pane.ID, herdr.StatusWorking, claudeSID)
	rounds1.changed(pane.ID, herdr.StatusDone, claudeSID)
	rounds1.changed(pane.ID, herdr.StatusWorking, claudeSID)
	rounds1.changed(pane.ID, herdr.StatusDone, claudeSID)
	rounds1.mu.Lock()
	rounds1.turnAt[pane.ID] = base.Add(-30 * time.Second).UnixMilli()
	rounds1.mu.Unlock()
	rOld, ok := rounds1.current(pane.ID)
	if !ok || rOld.n < 5 {
		t.Fatalf("expected high initial round >= 5, got ok=%v r=%+v", ok, rOld)
	}
	h.srv.herdrSocks.setRounds(sessID, rounds1)
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{session: claudeSID, round: rOld.n, state: bgRunning, n: 1, said: "Old turn done.", settled: settled}
	bg.mu.Unlock()

	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("watcher #1 round %d: got %+v, want 1 done note", rOld.n, got)
	}

	// Same-round replay on watcher #1 must still be suppressed.
	bg.mu.Lock()
	bg.panes[pane.ID].state = bgNone
	bg.panes[pane.ID].n = 0
	bg.mu.Unlock()
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("watcher #1 same-round replay sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()

	// 2. Simulate watcher rebuild (reconnect / corrald restart): new seenRounds
	// resets round numbering back to 1 with a different turnStart -> MUST push.
	rounds2 := newSeenRounds(nil, nil)
	rounds2.changed(pane.ID, herdr.StatusDone, claudeSID)
	rounds2.mu.Lock()
	rounds2.turnAt[pane.ID] = base.Add(-10 * time.Second).UnixMilli()
	rounds2.mu.Unlock()
	rReset, ok := rounds2.current(pane.ID)
	if !ok || rReset.n != 1 {
		t.Fatalf("expected rebuilt watcher round 1, got ok=%v r=%+v", ok, rReset)
	}
	h.srv.herdrSocks.setRounds(sessID, rounds2)
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{session: claudeSID, round: rReset.n, state: bgNone, said: "After reconnect round 1.", settled: settled}
	bg.mu.Unlock()

	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("rebuilt watcher round 1 (was %d): got %+v, want 1 done note", rOld.n, got)
	}

	// Same-round replay on rebuilt watcher #2 round 1 is still suppressed.
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("rebuilt watcher round 1 replay sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()

	// 3. Round returns to the exact same number (1) as previously recorded,
	// with a different turnStart -> MUST push.
	rounds3 := newSeenRounds(nil, nil)
	rounds3.changed(pane.ID, herdr.StatusDone, claudeSID)
	rounds3.mu.Lock()
	rounds3.turnAt[pane.ID] = base.UnixMilli()
	rounds3.mu.Unlock()
	rSameNum, ok := rounds3.current(pane.ID)
	if !ok || rSameNum.n != rReset.n {
		t.Fatalf("expected round %d, got ok=%v r=%+v", rReset.n, ok, rSameNum)
	}
	h.srv.herdrSocks.setRounds(sessID, rounds3)
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{session: claudeSID, round: rSameNum.n, state: bgNone, said: "Same round num, new turnStart.", settled: settled}
	bg.mu.Unlock()

	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("same round number %d with new turnStart: got %+v, want 1 done note", rSameNum.n, got)
	}

	// 4. Direct unit checks for claimDoneNotifyRound without watcherID (tmux path)
	// and zero-turnStart fallback (exact equality, never >=).
	t1 := base.Add(-20 * time.Second)
	t2 := base.Add(-5 * time.Second)
	t3 := base.Add(5 * time.Second)

	// High round claimed, same-round replay rejected.
	if !h.srv.claimDoneNotifyRound("tmux-s", "%0", 0, 57, t1) {
		t.Fatal("initial claim (round=57, t1) should succeed")
	}
	if h.srv.claimDoneNotifyRound("tmux-s", "%0", 0, 57, t1) {
		t.Fatal("replay claim (round=57, t1) should be rejected")
	}
	// Tracker rebuild resets round to 1 with new turnStart -> allowed.
	if !h.srv.claimDoneNotifyRound("tmux-s", "%0", 0, 1, t2) {
		t.Fatal("reset claim (round=1, t2) after round=57 should succeed")
	}
	// Same round number (1) with a different turnStart (t3) on same watcherID=0 -> allowed.
	if !h.srv.claimDoneNotifyRound("tmux-s", "%0", 0, 1, t3) {
		t.Fatal("same round number (round=1) with different turnStart t3 should succeed")
	}
	// Replay of (round=1, t3) -> rejected.
	if h.srv.claimDoneNotifyRound("tmux-s", "%0", 0, 1, t3) {
		t.Fatal("replay claim (round=1, t3) should be rejected")
	}

	// Zero turnStart fallback: compares round equality, not >=.
	if !h.srv.claimDoneNotifyRound("tmux-zero", "%0", 0, 10, time.Time{}) {
		t.Fatal("initial zero-turnStart claim (round=10) should succeed")
	}
	if h.srv.claimDoneNotifyRound("tmux-zero", "%0", 0, 10, time.Time{}) {
		t.Fatal("same-round zero-turnStart replay (round=10) should be rejected")
	}
	if !h.srv.claimDoneNotifyRound("tmux-zero", "%0", 0, 1, time.Time{}) {
		t.Fatal("lower-round zero-turnStart claim (round=1 after 10) should succeed")
	}

	// Distinct watcherID distinguishes rebuilt herdr watcher even if round and turnStart collide.
	if !h.srv.claimDoneNotifyRound("herdr-collide", "w1:p1", 101, 1, t1) {
		t.Fatal("watcher 101 claim should succeed")
	}
	if !h.srv.claimDoneNotifyRound("herdr-collide", "w1:p1", 102, 1, t1) {
		t.Fatal("rebuilt watcher 102 with colliding (round=1, t1) should succeed")
	}
}

func TestNotifyDoneDropRollbackAndTmuxFgExcluded(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)

	// Allow toggling SendDropped on demand via sendAlertHook returning false.
	var dropDone atomic.Bool
	notifyTimingMu.Lock()
	sendAlertHook = func(_ int64, n notify.Note) bool {
		if n.Kind == "done" && dropDone.Load() {
			return false
		}
		mu.Lock()
		*notes = append(*notes, n)
		mu.Unlock()
		return true
	}
	notifyTimingMu.Unlock()

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	// --- Fix3 Item 4: rollback round claim when send returns SendDropped ---
	sessID := "bgdone-drop-1"
	const claudeSID = "44444444-4444-4444-4444-444444444444"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: claudeSID},
		Label:        "Drop Rollback Task",
		TerminalID:   "t-drop",
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes:      []herdr.Pane{pane},
	}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-drop.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-drop", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)

	rounds := newSeenRounds(nil, nil)
	rounds.changed(pane.ID, herdr.StatusDone, claudeSID)
	r1, ok := rounds.current(pane.ID)
	if !ok || r1.n <= 0 {
		t.Fatalf("expected active round, got ok=%v r=%+v", ok, r1)
	}
	h.srv.herdrSocks.setRounds(sessID, rounds)

	settled := make(chan struct{})
	close(settled)
	bg := newBgProber(nil)
	bg.panes[pane.ID] = &bgPane{session: claudeSID, round: r1.n, state: bgRunning, n: 1, said: "Turn 1 done.", settled: settled}
	h.srv.herdrSocks.setBg(sessID, bg)

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// 4a. working -> done: first attempt returns SendDropped -> claim must be rolled back,
	// so a same-round bg.setBack replay succeeds once quota allows delivery.
	dropDone.Store(true)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("dropped working->done unexpectedly delivered %+v", *notes)
	}
	mu.Unlock()

	dropDone.Store(false)
	bg.mu.Lock()
	bg.panes[pane.ID].state = bgNone
	bg.panes[pane.ID].n = 0
	bg.mu.Unlock()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("same-round replay after SendDropped: got %+v, want 1 done note", got)
	}

	// Once actually delivered, a subsequent replay for the SAME round is deduped.
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("replay after successful delivery sent %d duplicate notes", len(*notes))
	}
	mu.Unlock()

	// 4b. blocked -> done replacement upgrade: if SendDropped, claim is rolled back so
	// same-round replay can still deliver done.
	rounds.changed(pane.ID, herdr.StatusWorking, claudeSID)
	rounds.changed(pane.ID, herdr.StatusBlocked, claudeSID)
	blockedPane := pane
	blockedPane.AgentStatus = herdr.StatusBlocked
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: blockedPane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	_ = waitForNotes(t, notes, mu, 1, time.Second)

	rounds.changed(pane.ID, herdr.StatusDone, claudeSID)
	r2, _ := rounds.current(pane.ID)
	bg.mu.Lock()
	bg.panes[pane.ID] = &bgPane{session: claudeSID, round: r2.n, state: bgRunning, n: 1, said: "Upgrade done.", settled: settled}
	bg.mu.Unlock()

	dropDone.Store(true)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("dropped blocked->done upgrade delivered %+v", *notes)
	}
	mu.Unlock()

	dropDone.Store(false)
	bg.mu.Lock()
	bg.panes[pane.ID].state = bgNone
	bg.panes[pane.ID].n = 0
	bg.mu.Unlock()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("same-round replay after dropped blocked->done upgrade: got %+v, want 1 done note", got)
	}

	// 4c. releaseDoneNotifyRound only deletes if stored entry still matches exact identity.
	base := time.Now()
	if !h.srv.claimDoneNotifyRound("rel-s", "p1", 7, 1, base.Add(-5*time.Second)) {
		t.Fatal("claim round 1 should succeed")
	}
	if !h.srv.claimDoneNotifyRound("rel-s", "p1", 7, 2, base) {
		t.Fatal("claim round 2 should succeed")
	}
	// Stale release for round 1 must NOT delete round 2's claim.
	h.srv.releaseDoneNotifyRound("rel-s", "p1", 7, 1, base.Add(-5*time.Second))
	if h.srv.claimDoneNotifyRound("rel-s", "p1", 7, 2, base) {
		t.Fatal("round 2 claim must remain intact after stale round 1 release")
	}
	// Matching release for round 2 deletes it so round 2 can be claimed again.
	h.srv.releaseDoneNotifyRound("rel-s", "p1", 7, 2, base)
	if !h.srv.claimDoneNotifyRound("rel-s", "p1", 7, 2, base) {
		t.Fatal("round 2 should be re-claimable after matching release")
	}

	// --- Fix3 Item 5: tmux done push never counts finished foreground commands ---
	tmuxSessID := "bgdone-tmux-fg-1"
	const tmuxSID = "55555555-5555-5555-5555-555555555555"
	tmuxPane := herdr.Pane{
		ID:           "%0",
		WorkspaceID:  "main",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: tmuxSID},
		Label:        "Tmux Fg Cmd",
	}
	tmuxCP := newCmdProber(nil)
	now := time.Now()
	// Simulate tmux watcher seeing working->done without refreshing ended.from:
	// ended.from is older than p.at, and p.cmds holds a foreground command (quiet=false, not in bgIDs)
	// captured during the working turn.
	tmuxCP.mu.Lock()
	tmuxCP.at = now
	tmuxCP.ended[tmuxPane.ID] = cmdPane{session: tmuxSID, from: now.Add(-10 * time.Second), told: now.Add(-10 * time.Second)}
	tmuxCP.cmds = map[string][]bgCmd{
		tmuxSID: {
			{Task: "fg-test", Title: "go test ./...", quiet: false},
		},
	}
	tmuxCP.mu.Unlock()
	h.srv.tmuxCmds.Store(tmuxSessID, tmuxCP)
	t.Cleanup(func() { h.srv.tmuxCmds.Delete(tmuxSessID) })

	tmuxSess := &term.Session{ID: tmuxSessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistTmux}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(tmuxSess)
		h.srv.notifyWg.Wait()
	})

	// 5a. Foreground-only command MUST NOT produce a "background task still running" note.
	resetNotes()
	h.srv.onHerdrTransition(tmuxSess, host, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux fg-only: got %+v, want 1 done note", got)
	}
	if strings.Contains(got[0].Body, "background task") || strings.Contains(got[0].BodyZh, "后台任务") {
		t.Fatalf("tmux fg-only miscounted foreground command as background: Body=%q BodyZh=%q", got[0].Body, got[0].BodyZh)
	}

	// 5b. Mix of 1 foreground cmd + 1 bgIDs cmd + 1 CLI subagent -> counts ONLY the 2 background tasks.
	tmuxCP.mu.Lock()
	tmuxCP.bgIDs = map[string]map[string]bool{
		tmuxSID: {"bg-dev": true},
	}
	tmuxCP.cmds = map[string][]bgCmd{
		tmuxSID: {
			{Task: "fg-test", Title: "go test ./...", quiet: false},
			{Task: "bg-dev", Title: "pnpm dev", quiet: false},
			{Task: "t-cli", Title: "codex exec", quiet: false, clis: []bgCLI{{Agent: "codex", Session: "66666666-6666-6666-6666-666666666666"}}},
		},
	}
	tmuxCP.mu.Unlock()

	resetNotes()
	h.srv.onHerdrTransition(tmuxSess, host, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux fg+bgIDs+cli: got %+v, want 1 done note", got)
	}
	if !strings.Contains(got[0].Body, "2 background tasks still running") || !strings.Contains(got[0].BodyZh, "还有 2 个后台任务在运行") {
		t.Fatalf("tmux fg+bgIDs+cli Body/BodyZh = %q / %q, want count 2", got[0].Body, got[0].BodyZh)
	}
}
