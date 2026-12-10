package web

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/herdr"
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
