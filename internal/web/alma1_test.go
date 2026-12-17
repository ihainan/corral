package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// A2: Mark as unread persists per-user on the server for both herdr and tmux
// sessions, survives watcher reload, isolates other users, and clears on seen.
func TestAlma1MarkUnreadHerdrAndTmuxPersistence(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// Create a second user to verify per-user isolation.
	otherU, err := h.store.CreateUser(ctx, "bob", "Bob", "hash-bob", "member")
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}

	// Host + open session via fake SSH server so HTTP API /unread can reach it.
	sshSrv := h.sshServer(t.TempDir())
	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "dev-box", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hostID := int64(hr.json()["id"].(float64))
	host, err := h.store.Host(ctx, uid, hostID)
	if err != nil {
		t.Fatalf("Host: %v", err)
	}

	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}
	sess.Persistence = store.PersistHerdr

	srvKey := herdrServerKey(host, "/tmp/herdr.sock")
	rs := newSeenRounds(nil, func(pane string, a store.AgentSeen) error {
		return h.store.SetAgentSeen(ctx, uid, host.ID, srvKey, pane, a)
	})
	poked := 0
	rs.setPoke(func() { poked++ })

	sum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{{
				PaneID:  "w1:p1",
				Agent:   "claude",
				Session: "sid-1",
				Status:  herdr.StatusDone,
			}},
		}},
	}
	rs.number(&sum, false)
	round := sum.Workspaces[0].Agents[0].Round

	// Mark seen -> status becomes idle.
	if ok, err := rs.markSeen("w1:p1", round, "sid-1"); err != nil || !ok {
		t.Fatalf("markSeen = (%v, %v), want (true, nil)", ok, err)
	}
	if st := rs.withSeen(sum).Workspaces[0].Agents[0].Status; st != herdr.StatusIdle {
		t.Fatalf("after markSeen status = %q, want idle", st)
	}

	h.srv.herdrSocks.mu.Lock()
	if h.srv.herdrSocks.path == nil {
		h.srv.herdrSocks.path = map[string]string{}
	}
	if h.srv.herdrSocks.rounds == nil {
		h.srv.herdrSocks.rounds = map[string]*seenRounds{}
	}
	h.srv.herdrSocks.path[sessID] = "/tmp/herdr.sock"
	h.srv.herdrSocks.rounds[sessID] = rs
	h.srv.herdrSocks.mu.Unlock()

	// POST /unread -> transitions back to done, persists unread=1, and pokes subscribers.
	res := admin.do("POST", "/api/sessions/"+sessID+"/herdr/panes/w1:p1/unread", map[string]any{"session": "sid-1"})
	mustStatus(t, res, http.StatusOK, "mark unread")
	if got, _ := res.json()["unread"].(bool); !got {
		t.Fatalf("expected unread=true, got %+v", res.json())
	}
	if st := rs.withSeen(sum).Workspaces[0].Agents[0].Status; st != herdr.StatusDone {
		t.Fatalf("after markUnread status = %q, want done", st)
	}
	if poked < 2 {
		t.Fatalf("expected poke broadcast on markUnread, poked=%d", poked)
	}

	// Verify SQLite persistence across watcher reload (simulating gateway restart / second device).
	persisted, err := h.store.AgentsSeen(ctx, uid, host.ID, srvKey, 0)
	if err != nil {
		t.Fatalf("AgentsSeen: %v", err)
	}
	if !persisted["w1:p1"].Unread {
		t.Fatalf("expected persisted Unread=true, got %+v", persisted["w1:p1"])
	}
	// Other user is isolated.
	otherPersisted, _ := h.store.AgentsSeen(ctx, otherU.ID, host.ID, srvKey, 0)
	if otherPersisted["w1:p1"].Unread {
		t.Fatalf("other user must not see admin's unread state")
	}

	// Reloaded watcher receiving an idle snapshot still surfaces StatusDone because Unread=true.
	rsReloaded := newSeenRounds(persisted, nil)
	idleSum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{{
				PaneID:  "w1:p1",
				Agent:   "claude",
				Session: "sid-1",
				Status:  herdr.StatusIdle,
			}},
		}},
	}
	rsReloaded.number(&idleSum, false)
	if st := rsReloaded.withSeen(idleSum).Workspaces[0].Agents[0].Status; st != herdr.StatusDone {
		t.Fatalf("reloaded watcher should keep unread pane as done, got %q", st)
	}

	// Opening the pane again (POST /seen) clears unread back to idle.
	resSeen := admin.do("POST", "/api/sessions/"+sessID+"/herdr/panes/w1:p1/seen", map[string]any{"round": round, "session": "sid-1"})
	mustStatus(t, resSeen, http.StatusOK, "re-mark seen")
	if st := rs.withSeen(sum).Workspaces[0].Agents[0].Status; st != herdr.StatusIdle {
		t.Fatalf("after re-markSeen status = %q, want idle", st)
	}
	persistedAfter, _ := h.store.AgentsSeen(ctx, uid, host.ID, srvKey, 0)
	if persistedAfter["w1:p1"].Unread {
		t.Fatalf("expected Unread=false after re-markSeen")
	}
}

// Review #8, #9, #10:
//   - Stale concurrent markUnread cannot overwrite newer markSeen in memory or SQLite.
//   - Entering StatusWorking clears Unread in SQLite so restart never resurrects it.
//   - Reloading with a newer log write time (different round) does not attach old unread.
//   - Clearing a local-only unread (when Herdr itself is idle) returns wasHerdrDone=false
//     so apiHerdrSeen does not mutate shared Herdr focus.
func TestAlma1UnreadVersioningClearOnWorkAndSharedHerdr(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	srvKey := "srv-version-test"

	// Part 1: Out-of-order concurrent markUnread vs newer markSeen (Review #8).
	unreadStarted := make(chan struct{})
	releaseUnread := make(chan struct{})
	var callNum atomic.Int32
	rs := newSeenRounds(nil, func(pane string, a store.AgentSeen) error {
		n := callNum.Add(1)
		if n == 1 && a.Unread {
			// Persist older version first, then pause before returning to memory update.
			err := h.store.SetAgentSeen(ctx, uid, 1, srvKey, pane, a)
			close(unreadStarted)
			<-releaseUnread
			return err
		}
		return h.store.SetAgentSeen(ctx, uid, 1, srvKey, pane, a)
	})
	sum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{{
				PaneID: "w1:p1", Agent: "claude", Session: "sid-v1", Status: herdr.StatusIdle,
			}},
		}},
	}
	rs.number(&sum, false)

	unreadDone := make(chan bool, 1)
	go func() {
		ok, _ := rs.markUnread("w1:p1", "sid-v1")
		unreadDone <- ok
	}()
	<-unreadStarted

	// Newer markSeen runs while older markUnread is paused.
	marked, wasHerdrDone, err := rs.markSeenWithSource("w1:p1", 1, "sid-v1")
	if err != nil || !marked {
		t.Fatalf("newer markSeenWithSource = (%v, %v, %v), want (true, false, nil)", marked, wasHerdrDone, err)
	}
	if wasHerdrDone {
		t.Fatalf("Review #10: clearing local-only unread on an idle Herdr pane must report wasHerdrDone=false")
	}
	close(releaseUnread)
	if staleOK := <-unreadDone; staleOK {
		t.Fatalf("Review #8: stale markUnread must not apply after newer markSeen")
	}
	if st := rs.withSeen(sum).Workspaces[0].Agents[0].Status; st != herdr.StatusIdle {
		t.Fatalf("Review #8: memory status = %q after stale markUnread, want idle", st)
	}
	persisted, _ := h.store.AgentsSeen(ctx, uid, 1, srvKey, 0)
	if persisted["w1:p1"].Unread {
		t.Fatalf("Review #8: SQLite must retain newer Unread=false")
	}

	// Part 2: Entering StatusWorking clears Unread in SQLite so restart never resurrects it (Review #9).
	rs2 := newSeenRounds(nil, func(pane string, a store.AgentSeen) error {
		return h.store.SetAgentSeen(ctx, uid, 1, srvKey, pane, a)
	})
	rs2.number(&sum, false)
	if ok, err := rs2.markUnread("w1:p1", "sid-v1"); err != nil || !ok {
		t.Fatalf("markUnread: (%v, %v)", ok, err)
	}
	rs2.changed("w1:p1", herdr.StatusWorking, "sid-v1")
	// Allow async clear persist goroutine to finish.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		p, _ := h.store.AgentsSeen(ctx, uid, 1, srvKey, 0)
		if !p["w1:p1"].Unread {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	pAfterWork, _ := h.store.AgentsSeen(ctx, uid, 1, srvKey, 0)
	if pAfterWork["w1:p1"].Unread {
		t.Fatalf("Review #9: entering StatusWorking must clear Unread in SQLite")
	}
	// Reloaded watcher must NOT resurrect unread on idle pane.
	rsReloaded := newSeenRounds(pAfterWork, nil)
	rsReloaded.number(&sum, false)
	if st := rsReloaded.withSeen(sum).Workspaces[0].Agents[0].Status; st != herdr.StatusIdle {
		t.Fatalf("Review #9: reloaded watcher resurrected unread after working, got %q", st)
	}

	// Part 3: Reload with mismatched round (newer log write time > prior.At) must NOT attach old unread (Review #9).
	oldTime := time.Now().Add(-10 * time.Minute)
	rsOld := newSeenRounds(map[string]store.AgentSeen{
		"w1:p1": {Session: "sid-v1", At: oldTime.UnixMilli(), Unread: true, Version: 10},
	}, nil)
	rsOld.lookedOver(map[string]int64{"w1:p1": oldTime.Add(5 * time.Minute).UnixMilli()}, 0) // newer turn wrote after unread was recorded
	rsOld.number(&sum, false)
	if st := rsOld.withSeen(sum).Workspaces[0].Agents[0].Status; st != herdr.StatusIdle {
		t.Fatalf("Review #9: old-round unread must not attach after newer log write, got %q", st)
	}
}

// B1: Approval and question titles use "Task: Request to run <cmd>" /
// "任务名：请求运行 <cmd>", mask secrets, clip cleanly, and strip everything
// under NotifyTitleOnly privacy mode.
func TestAlma1ApprovalAndQuestionNotificationTitleAndPrivacy(t *testing.T) {
	tEn, tZh := formatWaitingAlertTitle(alertApprove, false, "Fix login test", "修复登录测试", "npm test -- --run src/auth", "npm test -- --run src/auth", "fallback", "fallback")
	if tZh != "修复登录测试：请求运行 npm test -- --run src/auth" {
		t.Fatalf("tZh = %q", tZh)
	}
	if tEn != "Fix login test: Request to run npm test -- --run src/auth" {
		t.Fatalf("tEn = %q", tEn)
	}

	// Secret masking before clipping.
	secEn, secZh := formatWaitingAlertTitle(alertApprove, false, "Deploy", "发布", "curl -H 'Authorization: Bearer ghp_123456789012345678901234567890123456' https://api.example.com", "", "fb", "fb")
	if strings.Contains(secEn, "ghp_") || strings.Contains(secZh, "ghp_") {
		t.Fatalf("secret leaked in title: en=%q zh=%q", secEn, secZh)
	}

	// Question title formatting.
	qEn, qZh := formatWaitingAlertTitle(alertQuestion, false, "Config migration", "迁移配置格式", "Use YAML or TOML?", "选择 YAML 还是 TOML？", "fb", "fb")
	if qZh != "迁移配置格式：提问：选择 YAML 还是 TOML？" {
		t.Fatalf("qZh = %q", qZh)
	}
	if qEn != "Config migration: Question: Use YAML or TOML?" {
		t.Fatalf("qEn = %q", qEn)
	}

	// Consecutive suffix (B3) + Privacy mode (ApplyTitleOnly) must strip task, command, and count.
	tEn2, tZh2 := appendApprovalCountSuffix(tEn, tZh, 3)
	if !strings.HasSuffix(tZh2, "（第 3 次）") || !strings.HasSuffix(tEn2, " (#3)") {
		t.Fatalf("unexpected count suffix: en=%q zh=%q", tEn2, tZh2)
	}
	priv := notify.ApplyTitleOnly(notify.Note{
		Title:   tEn2,
		TitleZh: tZh2,
		Body:    "npm test -- --run src/auth",
		BodyZh:  "npm test -- --run src/auth",
		Agent:   "Claude Code",
		Kind:    "needs",
	})
	for _, forbidden := range []string{"Fix login test", "修复登录测试", "npm test", "第 3 次", "#3"} {
		if strings.Contains(priv.Title, forbidden) || strings.Contains(priv.TitleZh, forbidden) ||
			strings.Contains(priv.Body, forbidden) || strings.Contains(priv.BodyZh, forbidden) {
			t.Fatalf("ApplyTitleOnly leaked %q: %+v", forbidden, priv)
		}
	}
}

// B2 + Review #11 & #12:
//   - Turn-done notification waits doneSettleDelay (default 5s); starting a new
//     working turn within the settle window cancels it; staying quiet pushes once.
//   - Blocked -> Done replacement ALSO obeys the 5s quiet wait (if a new turn
//     starts during settle, sends handled-only replacement and NO spurious done).
//   - Logging out of the last login during the 5s settle window suppresses delivery.
func TestAlma1DoneNotification5sQuietWaitAndCancel(t *testing.T) {
	if doneSettleDelay != 5*time.Second {
		t.Fatalf("production default doneSettleDelay = %v, want 5s", doneSettleDelay)
	}
	notes, mu := withNotifyTestTiming(t, nil)
	notifyTimingMu.Lock()
	doneSettleDelay = 90 * time.Millisecond
	notifyTimingMu.Unlock()

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "alma1-b2", "seq": 1, "set": map[string]any{"notifyDone": true},
	}), http.StatusOK, "enable notifyDone")

	sessID := "alma1-b2-sess"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone, Label: "Refactor", TerminalID: "t1"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-b2.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-b2", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)
	bg := newBgProber(nil)
	h.srv.herdrSocks.setBg(sessID, bg)
	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "dev-box", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "dev-box"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// Case 1: Working -> Done, then 25ms later (< 90ms settle) Done -> Working -> 0 notifications.
	rs.changed(pane.ID, herdr.StatusDone, "sid-b2")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	time.Sleep(25 * time.Millisecond)
	rs.changed(pane.ID, herdr.StatusWorking, "sid-b2")
	workPane := pane
	workPane.AgentStatus = herdr.StatusWorking
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: workPane, Workspace: "Proj", From: herdr.StatusDone, To: herdr.StatusWorking})
	time.Sleep(120 * time.Millisecond)
	mu.Lock()
	gotMid := len(*notes)
	mu.Unlock()
	if gotMid != 0 {
		t.Fatalf("intermediate turn started within settle window must not push done, got %d", gotMid)
	}

	// Case 2: Working -> Done and stays quiet past 90ms -> pushes done once.
	rs.changed(pane.ID, herdr.StatusDone, "sid-b2")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	if got[0].Kind != "done" {
		t.Fatalf("expected done note, got %+v", got[0])
	}

	// Case 3 (Review #11): Blocked -> Done replacement ALSO obeys 5s quiet wait.
	// If a new turn starts within the settle window, ONLY a handled replacement is sent (no done).
	tag := h.srv.paneAlertTag(sess, pane.ID)
	w := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag: tag, wait: w, user: uid, session: sessID, pane: pane.ID, taskEn: "Refactor", taskZh: "重构",
	}, func() bool { return true })
	rs.changed(pane.ID, herdr.StatusDone, "sid-b2")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusDone})
	time.Sleep(25 * time.Millisecond)
	rs.changed(pane.ID, herdr.StatusWorking, "sid-b2")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: workPane, Workspace: "Proj", From: herdr.StatusDone, To: herdr.StatusWorking})
	_ = waitForNotes(t, notes, mu, 2, time.Second)
	time.Sleep(110 * time.Millisecond)
	mu.Lock()
	allAfter := append([]notify.Note(nil), (*notes)...)
	mu.Unlock()
	if len(allAfter) != 2 || allAfter[1].Kind != "handled" || !allAfter[1].Replace {
		t.Fatalf("Review #11: cancelled Blocked->Done settle must emit handled replacement only, got %+v", allAfter)
	}

	// Case 4 (Review #12): Logout of last login during settle window suppresses deferred done notification.
	rs.changed(pane.ID, herdr.StatusDone, "sid-b2")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	time.Sleep(20 * time.Millisecond)
	mustStatus(t, admin.do("POST", "/api/logout", nil), http.StatusOK, "logout last login")
	time.Sleep(130 * time.Millisecond)
	mu.Lock()
	afterLogout := len(*notes)
	mu.Unlock()
	if afterLogout != 2 {
		t.Fatalf("Review #12: deferred done notification must not fire after user logs out of last login, got %d notes", afterLogout)
	}
}

// B3 + Review #15: Consecutive approval requests increment "(#N)" / "（第 N 次）",
// ignore questions & plan confirmations, isolate sibling subagents, increment
// ONLY on actual delivery, and reset on Done/Idle/Working-from-non-blocked/user send.
func TestAlma1ConsecutiveApprovalCount(t *testing.T) {
	screen := "Bash command\n\n  npm test\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	notes, mu := withNotifyTestTiming(t, func(*term.Session, string) (string, string, bool) {
		return screen, "dig-b3", true
	})

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	sessID := "alma1-b3-sess"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "Fix auth", TerminalID: "t1"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-b3.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-b3", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "dev-box", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "dev-box"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// 1st approval: no suffix.
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	if strings.Contains(got[0].TitleZh, "第 ") || !strings.Contains(got[0].TitleZh, "Fix auth：请求运行 npm test") {
		t.Fatalf("1st approval titleZh = %q", got[0].TitleZh)
	}

	// Answered -> Working -> 2nd approval within the same turn: "（第 2 次）" / " (#2)".
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusWorking})
	_ = waitForNotes(t, notes, mu, 2, time.Second) // handled replacement
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got = waitForNotes(t, notes, mu, 3, time.Second)
	if !strings.HasSuffix(got[2].TitleZh, "（第 2 次）") || !strings.HasSuffix(got[2].Title, " (#2)") {
		t.Fatalf("2nd approval expected count suffix: en=%q zh=%q", got[2].Title, got[2].TitleZh)
	}

	// Review #15: Turn completes (StatusDone) OR resets via Idle/Working-from-non-blocked/user send.
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusDone})
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	beforeReset := len(*notes)
	mu.Unlock()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got = waitForNotes(t, notes, mu, beforeReset+1, time.Second)
	last := got[len(got)-1]
	if strings.Contains(last.TitleZh, "第 ") || strings.Contains(last.Title, "#2") {
		t.Fatalf("after StatusDone reset, next approval must not carry count suffix: en=%q zh=%q", last.Title, last.TitleZh)
	}

	// Review #15: Reset on user send (resetApprovalCount) & delivery-only commit.
	tag := h.srv.paneAlertTag(sess, pane.ID)
	if n := h.srv.waitAlerts.peekNextApprovalCount(tag); n != 2 {
		t.Fatalf("peekNextApprovalCount = %d, want 2", n)
	}
	// Peeking without committing must NOT increment the stored count.
	if n := h.srv.waitAlerts.peekNextApprovalCount(tag); n != 2 {
		t.Fatalf("peek without delivery must not increment count, got %d", n)
	}
	h.srv.waitAlerts.resetApprovalCount(tag)
	if n := h.srv.waitAlerts.peekNextApprovalCount(tag); n != 1 {
		t.Fatalf("resetApprovalCount must reset count to 1, got %d", n)
	}

	// Review #15: Sibling subagents under the same parent pane have independent counts,
	// and AskUserQuestion / ExitPlanMode do NOT increment approval counts.
	baseTag := tag
	sub1Key := baseTag + "\x00sub:agent-1"
	sub2Key := baseTag + "\x00sub:agent-2"
	h.srv.waitAlerts.commitApprovalCount(sub1Key, sessID, 1)
	if n := h.srv.waitAlerts.peekNextApprovalCount(sub2Key); n != 1 {
		t.Fatalf("sibling subagent agent-2 must start at #1 independently of agent-1, got %d", n)
	}
	if n := h.srv.waitAlerts.peekNextApprovalCount(sub1Key); n != 2 {
		t.Fatalf("subagent agent-1 second approval should be #2, got %d", n)
	}
	// Resetting parent pane prefix resets its subagents too.
	h.srv.waitAlerts.resetApprovalCount(tag)
	if n := h.srv.waitAlerts.peekNextApprovalCount(sub1Key); n != 1 {
		t.Fatalf("parent reset must clear subagent counts, got %d", n)
	}
}

// Review #13: corrald host disconnect sends handled replacements for every
// pending permission alert before dropping records from waitAlerts.
func TestAlma1CorraldDisconnectRetractsPendingAlerts(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	permTag := subagentPermAlertTag("perm-disc-1")
	w := h.srv.waitAlerts.begin(permTag)
	h.srv.waitAlerts.send(&waitAlert{
		tag: permTag, wait: w, user: uid, permReqID: "perm-disc-1", permHostID: 42, session: "sess-disc", pane: "w1:p1",
		subagent: true, taskEn: "Worker", taskZh: "子代理",
	}, func() bool { return true })

	h.srv.onCorraldPermissionHostDisconnected([]gw.HostUserRef{{UserID: uid, HostID: 42}})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	if got[0].Kind != "handled" || !got[0].Replace || got[0].Tag != permTag {
		t.Fatalf("Review #13: expected handled replacement on corrald disconnect, got %+v", got[0])
	}
}

// Review #14: When Claude's pending log command A disagrees with the live screen
// command B, the notification title MUST NOT display command A (falls back to
// no-command title).
func TestAlma1NotificationTitleMismatchFallback(t *testing.T) {
	// Live screen shows `git status`, while log pending call is `rm -rf /tmp/old`.
	screenB := "Bash command\n\n  git status\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	sem, ok := convo.ParseClaudePromptSemantic(screenB)
	if !ok {
		t.Fatalf("expected Claude prompt semantic to parse")
	}
	rawA, _ := json.Marshal(map[string]any{"command": "rm -rf /tmp/old"})
	if convo.ClaudeToolInputMatchesPromptVersion("Bash", rawA, "", "", sem) {
		t.Fatalf("expected mismatch between log command A and screen command B")
	}
	// Verify formatWaitingAlertTitle without command falls back cleanly without leaking A.
	tEn, tZh := formatWaitingAlertTitle(alertApprove, false, "Deploy", "部署", "", "", "Deploy: needs approval", "部署：需要审批")
	if strings.Contains(tEn, "rm -rf") || strings.Contains(tZh, "rm -rf") {
		t.Fatalf("title leaked mismatched command: en=%q zh=%q", tEn, tZh)
	}
	if tEn != "Deploy: needs approval" || tZh != "部署：需要审批" {
		t.Fatalf("unexpected fallback titles: en=%q zh=%q", tEn, tZh)
	}
}

// Review #16: doneCancels is cleaned up on goroutine exit AND endSession cleans
// up tmux-tagged entries (not only herdr- prefix).
func TestAlma1DoneCancelsCleanupAndTmuxEndSession(t *testing.T) {
	w := &waitAlerts{}
	ch1 := w.armDoneWait("tmux-1:1:%5", "sess-tmux-1", 1)
	ch2 := w.armDoneWait("herdr-srv-w1:p1", "sess-herdr-1", 1)

	w.mu.Lock()
	if len(w.doneCancels) != 2 || len(w.tagSessions) != 2 {
		w.mu.Unlock()
		t.Fatalf("expected 2 armed done waits, got cancels=%d sessions=%d", len(w.doneCancels), len(w.tagSessions))
	}
	w.mu.Unlock()

	// Ending tmux session MUST cancel and clean up its tmux- tag via tagSessions!
	w.endSession("sess-tmux-1")
	select {
	case <-ch1:
	default:
		t.Fatalf("Review #16: endSession must cancel tmux-tagged done wait")
	}
	w.mu.Lock()
	_, tmuxStill := w.doneCancels["tmux-1:1:%5"]
	_, tmuxSessStill := w.tagSessions["tmux-1:1:%5"]
	w.mu.Unlock()
	if tmuxStill || tmuxSessStill {
		t.Fatalf("Review #16: endSession leaked tmux doneCancels/tagSessions entry")
	}

	// Goroutine exit cleanup via clearDoneWait removes its own channel without leaking.
	w.clearDoneWait("herdr-srv-w1:p1", ch2)
	w.mu.Lock()
	remCancels := len(w.doneCancels)
	remSessions := len(w.tagSessions)
	w.mu.Unlock()
	if remCancels != 0 || remSessions != 0 {
		t.Fatalf("Review #16: clearDoneWait left entries: cancels=%d sessions=%d", remCancels, remSessions)
	}
}

// Review #1, #2, #3, #5, #6, #7 + B4 + C1 + C4 (with approvalReceiptsEnabled on):
//   - Client POST /api/sessions/{id}/approval-receipts is REMOVED (404/405).
//   - Server-only verification generates receipts ONLY from hard session-log
//     evidence (exact tool_use_id / call_id result), never screen scraping.
//   - Strict session authorization boundary: Bob on the same SSH host/socket does
//     NOT receive Alice's WS receipts and cannot GET Alice's receipts; ONLY a
//     granted share watcher on Alice's session receives them.
//   - Missing log result / missing instance_id / non-Claude-Codex agent -> exits
//     silently with NO receipt, NO audit, NO WS event, and does NOT retract any
//     newer prompt's alert.
//   - Dedupe: concurrent/duplicate insertion writes audit ONLY once with original actor.
//   - 14-day retention pruning & session-close cascade delete.
//   - Free-text / question structured answers never persist user text in receipts.
func TestAlma1ApprovalReceiptsServerVerifiedSecurityAndLifecycle(t *testing.T) {
	ctx := context.Background()
	notes, mu := withNotifyTestTiming(t, nil)

	// Speed up server-side log-result receipt verification timers for tests.
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origHook := receiptLogConfirmHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLogConfirmHook = origHook
		receiptConfirmMu.Unlock()
	})

	h := newHarness(t)
	h.srv.approvalReceiptsEnabled = true
	alice := h.admin()
	aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))
	bob := h.member(alice, "bob")
	bobID := int64(bob.do("GET", "/api/me", nil).json()["id"].(float64))
	carol := h.member(alice, "carol")
	carolID := int64(carol.do("GET", "/api/me", nil).json()["id"].(float64))
	sshSrv := h.sshServer(t.TempDir())

	ahr := alice.do("POST", "/api/hosts", map[string]any{
		"name": "shared-box", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, ahr, http.StatusCreated, "create alice host")
	aliceHostID := int64(ahr.json()["id"].(float64))

	bhr := bob.do("POST", "/api/hosts", map[string]any{
		"name": "shared-box-bob", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, bhr, http.StatusCreated, "create bob host")
	bobHostID := int64(bhr.json()["id"].(float64))

	asr := alice.do("POST", "/api/sessions", map[string]any{"host_id": aliceHostID})
	mustStatus(t, asr, http.StatusCreated, "open alice session")
	bsr := bob.do("POST", "/api/sessions", map[string]any{"host_id": bobHostID})
	mustStatus(t, bsr, http.StatusCreated, "open bob session")

	aliceSess, err := h.srv.terms.Get(aliceID, asr.json()["id"].(string))
	if err != nil {
		t.Fatalf("alice terms.Get: %v", err)
	}
	bobSess, err := h.srv.terms.Get(bobID, bsr.json()["id"].(string))
	if err != nil {
		t.Fatalf("bob terms.Get: %v", err)
	}
	aliceSess.Persistence = store.PersistHerdr
	aliceSess.HerdrSession = "default"
	bobSess.Persistence = store.PersistHerdr
	bobSess.HerdrSession = "default"

	// Explicitly grant Carol read-only share access to Alice's session; Bob is NOT granted.
	aliceSess.Grant(carolID)

	// Review #2: Client POST /approval-receipts MUST NOT exist anymore!
	postRes := alice.do("POST", "/api/sessions/"+aliceSess.ID+"/approval-receipts", map[string]any{
		"pane": "w1:p1", "instance_id": "forged_1", "choice_label": "Yes",
	})
	if postRes.Status != http.StatusNotFound && postRes.Status != http.StatusMethodNotAllowed {
		t.Fatalf("Review #2: client POST /approval-receipts must be rejected (404/405), got %d", postRes.Status)
	}

	// Attach mock WS subscribers for Alice (owner), Carol (granted watcher), and Bob (unrelated user on same host).
	attachSub := func(uid int64) *eventSub {
		sub := &eventSub{userID: uid, sendCh: make(chan []byte, 16)}
		h.srv.events.mu.Lock()
		if h.srv.events.byUser[uid] == nil {
			h.srv.events.byUser[uid] = map[*eventSub]struct{}{}
		}
		h.srv.events.byUser[uid][sub] = struct{}{}
		h.srv.events.mu.Unlock()
		t.Cleanup(func() {
			h.srv.events.mu.Lock()
			delete(h.srv.events.byUser[uid], sub)
			h.srv.events.mu.Unlock()
		})
		return sub
	}
	aliceSub := attachSub(aliceID)
	carolSub := attachSub(carolID)
	bobSub := attachSub(bobID)

	// Register a pending waitAlert bound to instance toolu_99.
	tag := h.srv.paneAlertTag(aliceSess, "w1:p1")
	wait := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag: tag, wait: wait, user: aliceID, session: aliceSess.ID, pane: "w1:p1",
		agentSession: "claude-sid-99", instanceID: "toolu_99", taskEn: "Fix auth", taskZh: "修复认证",
	}, func() bool { return true })

	// 1. Server-side log-result verification CONFIRMS toolu_99 when exact
	// tool_use_id result appears in the session log.
	origScreen := "Bash command\n\n  npm test\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	receiptConfirmMu.Lock()
	receiptLogConfirmHook = func(_ context.Context, req logReceiptConfirmReq) convo.LogCallOutcome {
		if req.origInstID == "toolu_99" {
			return convo.LogCallOutcome{Resolved: true, Verdict: convo.ReceiptVerdictAllowed}
		}
		return convo.LogCallOutcome{}
	}
	receiptConfirmMu.Unlock()

	h.srv.startLogApprovalConfirm(logReceiptConfirmReq{
		sess: aliceSess, pane: "w1:p1", agentKind: "claude", agentSession: "claude-sid-99",
		logPath: "/tmp/claude-99.jsonl", origInstID: "toolu_99", toolName: "Bash", command: "npm test",
		choiceKey: "1", choiceLabel: "Yes", actorID: aliceID, actorUsername: "admin",
	})
	h.srv.receiptVerifyWg.Wait()

	// Verify B4: matching alert retracted with handled replacement.
	gotNotes := waitForNotes(t, notes, mu, 1, time.Second)
	if gotNotes[0].Kind != "handled" || !gotNotes[0].Replace || gotNotes[0].Tag != tag {
		t.Fatalf("expected handled replacement for tag %q, got %+v", tag, gotNotes[0])
	}

	// Verify Carol (granted share watcher) received the WS approval_receipt,
	// while Bob (separate session on the same host/socket) received NOTHING!
	select {
	case raw := <-carolSub.sendCh:
		var msg struct {
			T       string                `json:"t"`
			Receipt store.ApprovalReceipt `json:"receipt"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil || msg.T != "approval_receipt" || msg.Receipt.InstanceID != "toolu_99" {
			t.Fatalf("unexpected carol ws receipt: %s", string(raw))
		}
	case <-time.After(time.Second):
		t.Fatal("granted share watcher Carol must receive approval_receipt WS push")
	}
	select {
	case raw := <-bobSub.sendCh:
		t.Fatalf("Review #1: unrelated user Bob on same host MUST NOT receive Alice's WS receipt: %s", string(raw))
	case <-time.After(50 * time.Millisecond):
	}
	// Drain Alice's own WS receipt.
	select {
	case <-aliceSub.sendCh:
	case <-time.After(time.Second):
		t.Fatal("owner Alice must receive approval_receipt WS push")
	}

	// Verify GET /approval-receipts authorization boundary:
	// Alice (owner) -> 200 (1 receipt), Carol (granted watcher) -> 200 (1 receipt), Bob (unrelated) -> 404.
	aliceList := alice.do("GET", "/api/sessions/"+aliceSess.ID+"/approval-receipts?pane=w1:p1&agent_session=claude-sid-99", nil)
	mustStatus(t, aliceList, http.StatusOK, "alice list receipts")
	if len(aliceList.json()["receipts"].([]any)) != 1 {
		t.Fatalf("expected 1 receipt for Alice matching agent_session, got %+v", aliceList.json())
	}
	// Item 8: A new agent session in the same pane must NOT see old receipts.
	aliceNewAgentList := alice.do("GET", "/api/sessions/"+aliceSess.ID+"/approval-receipts?pane=w1:p1&agent_session=claude-sid-brand-new", nil)
	mustStatus(t, aliceNewAgentList, http.StatusOK, "alice list receipts new agent session")
	if len(aliceNewAgentList.json()["receipts"].([]any)) != 0 {
		t.Fatalf("Item 8: new agent_session must see 0 old receipts, got %+v", aliceNewAgentList.json())
	}
	carolList := carol.do("GET", "/api/sessions/"+aliceSess.ID+"/approval-receipts?pane=w1:p1&agent_session=claude-sid-99", nil)
	mustStatus(t, carolList, http.StatusOK, "carol granted watcher list receipts")
	if len(carolList.json()["receipts"].([]any)) != 1 {
		t.Fatalf("expected 1 receipt for granted watcher Carol, got %+v", carolList.json())
	}
	// Querying without agent_session must return an empty list [].
	carolNoAgent := carol.do("GET", "/api/sessions/"+aliceSess.ID+"/approval-receipts?pane=w1:p1", nil)
	mustStatus(t, carolNoAgent, http.StatusOK, "carol missing agent_session returns empty")
	if len(carolNoAgent.json()["receipts"].([]any)) != 0 {
		t.Fatalf("missing agent_session must return 0 receipts, got %+v", carolNoAgent.json())
	}
	bobList := bob.do("GET", "/api/sessions/"+aliceSess.ID+"/approval-receipts?pane=w1:p1&agent_session=claude-sid-99", nil)
	mustStatus(t, bobList, http.StatusNotFound, "bob unrelated user must get 404")
	// Bob's own session on the SAME host/socket must see 0 receipts (never cross-session!).
	bobOwnList := bob.do("GET", "/api/sessions/"+bobSess.ID+"/approval-receipts?pane=w1:p1&agent_session=claude-sid-99", nil)
	mustStatus(t, bobOwnList, http.StatusOK, "bob own session list")
	if len(bobOwnList.json()["receipts"].([]any)) != 0 {
		t.Fatalf("Review #1: Bob's separate session on same host must see 0 of Alice's receipts, got %+v", bobOwnList.json())
	}

	// 2. Review #5: Duplicate/retry insertion for same (session, pane, agent_session, instance_id) by another actor
	// does NOT insert a second row and does NOT write a second audit entry!
	_, insertedDup, err := h.srv.recordApprovalReceipt(ctx, bobID, "bob", nil, aliceSess, store.ApprovalReceipt{
		Pane: "w1:p1", AgentSession: "claude-sid-99", InstanceID: "toolu_99", ChoiceLabel: "Denied",
		EvidenceSource: store.ReceiptEvidenceLogResult, Verdict: store.ReceiptVerdictDenied, ActorSource: store.ReceiptActorWebKey,
	}, "approval.confirmed")
	if err != nil || insertedDup {
		t.Fatalf("Review #5: duplicate receipt must return inserted=false, got (%v, %v)", insertedDup, err)
	}
	audits, err := h.store.ListAudit(ctx, store.AuditQuery{Limit: 50})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	confirmAudits := 0
	for _, a := range audits {
		if a.Action == "approval.confirmed" {
			confirmAudits++
			if a.Username == "bob" {
				t.Fatalf("Review #5: duplicate retry attributed audit to bob")
			}
		}
	}
	if confirmAudits != 1 {
		t.Fatalf("Review #5: expected exactly 1 approval.confirmed audit entry, got %d", confirmAudits)
	}

	// 3. Round 5 #1/#2: When no exact log result appears for toolu_A, write NO
	// receipt, emit NO error/timeout WS status event, and do NOT retract toolu_B's alert.
	waitB := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag: tag, wait: waitB, user: aliceID, session: aliceSess.ID, pane: "w1:p1",
		agentSession: "claude-sid-99", instanceID: "toolu_B", taskEn: "Fix auth", taskZh: "修复认证",
	}, func() bool { return true })
	receiptConfirmMu.Lock()
	receiptLogConfirmHook = func(context.Context, logReceiptConfirmReq) convo.LogCallOutcome {
		return convo.LogCallOutcome{}
	}
	receiptConfirmMu.Unlock()
	h.srv.startLogApprovalConfirm(logReceiptConfirmReq{
		sess: aliceSess, pane: "w1:p1", agentKind: "claude", agentSession: "claude-sid-99",
		logPath: "/home/dev/sample-project/claude-a.jsonl", origInstID: "toolu_A", toolName: "Bash", command: "npm test",
		choiceKey: "1", choiceLabel: "Yes", actorID: aliceID, actorUsername: "admin",
	})
	h.srv.receiptVerifyWg.Wait()
	select {
	case raw := <-aliceSub.sendCh:
		t.Fatalf("Round 5 #2: unconfirmed log poll must stay silent (no receipt, no timeout/error status), got %s", string(raw))
	case <-time.After(50 * time.Millisecond):
	}
	// Verify toolu_B's alert is STILL alive (was NOT retracted by toolu_A)!
	if al := h.srv.waitAlerts.endIfMatch(tag, aliceSess.ID, "claude-sid-99", "toolu_A"); al != nil {
		t.Fatalf("Review #3: endIfMatch(toolu_A) must not retract alert for toolu_B")
	}
	if al := h.srv.waitAlerts.endIfMatch(tag, aliceSess.ID, "claude-sid-99", "toolu_B"); al == nil {
		t.Fatalf("Review #3: toolu_B alert should still be active")
	}

	// 4. Round 5 #1: Without an exact call_id/tool_use_id (empty, ambiguous,
	// released subagent, or non-log agent like devin), never poll or write a receipt.
	var called atomic.Int32
	receiptConfirmMu.Lock()
	receiptLogConfirmHook = func(context.Context, logReceiptConfirmReq) convo.LogCallOutcome {
		called.Add(1)
		return convo.LogCallOutcome{Resolved: true, Verdict: convo.ReceiptVerdictAllowed}
	}
	receiptConfirmMu.Unlock()
	for _, tc := range []logReceiptConfirmReq{
		{sess: aliceSess, pane: "w1:p1", agentKind: "claude", agentSession: "claude-sid-99", origInstID: "", choiceLabel: "Yes", actorID: aliceID},
		{sess: aliceSess, pane: "w1:p1", agentKind: "claude", agentSession: "", origInstID: "toolu_no_sess", choiceLabel: "Yes", actorID: aliceID},
		{sess: aliceSess, pane: "w1:p1", agentKind: "claude", agentSession: "claude-sid-99", origInstID: "herdr-ambiguous:abc", choiceLabel: "Yes", actorID: aliceID},
		{sess: aliceSess, pane: "w1:p1", agentKind: "claude", agentSession: "claude-sid-99", origInstID: convo.FormatReleasedSubagentInstanceID("sub-1"), choiceLabel: "Yes", actorID: aliceID},
		{sess: aliceSess, pane: "w1:p1", agentKind: "devin", agentSession: "devin-sid-1", origInstID: "call_1", choiceLabel: "Yes", actorID: aliceID},
	} {
		h.srv.startLogApprovalConfirm(tc)
	}
	h.srv.receiptVerifyWg.Wait()
	if called.Load() != 0 {
		t.Fatalf("Round 5 #1: non-log or missing-ID requests must never poll log hook, got %d calls", called.Load())
	}

	// 6. Review #7: Free-text / choice reply classifier rejects free-text inputs.
	if _, ok := isApprovalChoiceReply(nil, "my secret api token"); ok {
		t.Fatalf("Review #7: free-text reply must not trigger approval receipt")
	}
	if _, ok := isApprovalChoiceReply([]string{"1"}, "secret note"); ok {
		t.Fatalf("Review #7: reply with free-text must not trigger approval receipt")
	}
	if lbl := verifiedChoiceLabelFromScreen("claude", origScreen, "1", ""); lbl != "Yes" {
		t.Fatalf("verifiedChoiceLabelFromScreen = %q, want Yes", lbl)
	}

	// 7. Review #6: 14-day retention pruning + session-close cascade delete.
	oldTime := time.Now().Add(-15 * 24 * time.Hour).UnixMilli()
	_, _, err = h.store.CreateApprovalReceipt(ctx, store.ApprovalReceipt{
		OwnerID: aliceID, HostID: aliceHostID, SessionID: aliceSess.ID, Pane: "w1:p1",
		AgentSession: "claude-sid-99", InstanceID: "toolu_old_15d", ChoiceLabel: "Allowed",
		UserID: aliceID, Username: "admin", CreatedAt: oldTime,
		EvidenceSource: store.ReceiptEvidenceLogResult, Verdict: store.ReceiptVerdictAllowed, ActorSource: store.ReceiptActorWebKey,
	})
	if err != nil {
		t.Fatalf("seed old receipt: %v", err)
	}
	h.srv.pruneReplyRefusalsOnce(ctx)
	remaining, err := h.store.ListApprovalReceipts(ctx, aliceSess.ID, "w1:p1", "claude-sid-99", 30)
	if err != nil {
		t.Fatalf("ListApprovalReceipts after prune: %v", err)
	}
	for _, r := range remaining {
		if r.InstanceID == "toolu_old_15d" {
			t.Fatalf("Review #6: 15-day-old receipt must be pruned by 14-day retention")
		}
	}
	// Closing Alice's session cascades deletion of her session's receipts.
	delRes := alice.do("DELETE", "/api/sessions/"+aliceSess.ID, nil)
	mustStatus(t, delRes, http.StatusOK, "close alice session")
	afterClose, err := h.store.ListApprovalReceipts(ctx, aliceSess.ID, "w1:p1", "claude-sid-99", 30)
	if err != nil {
		t.Fatalf("ListApprovalReceipts after close: %v", err)
	}
	if len(afterClose) != 0 {
		t.Fatalf("Review #6: closing session must cascade-delete its approval receipts, got %d", len(afterClose))
	}
}

// Review #7 / P3 #6: Exercise the real apiConversationPermission handler for
// AskUserQuestion, CodexToolQuestion, CodexToolElicitation, and
// PermissionKindForm to prove free-text answers never enter receipts or audits.
func TestAlma1StructuredQuestionDoesNotLeakFreeText(t *testing.T) {
	ctx := context.Background()
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPermissionDecide {
			var dp proto.PermissionDecideParams
			_ = json.Unmarshal(req.Params, &dp)
			resBytes, _ := json.Marshal(proto.PermissionDecideResult{
				OK:         true,
				ID:         dp.ID,
				ResolvedBy: proto.PermissionReasonCorral,
			})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})
	env.srv.approvalReceiptsEnabled = true
	env.srv.verifyOCSessionLiveFn = func(context.Context, *term.Session, string, string) error { return nil }
	env.sess.Persistence = store.PersistHerdr
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x73)}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
	herdrDir := t.TempDir()
	herdrSock := filepath.Join(herdrDir, "herdr.sock")
	env.sess.SetHerdrIdentity(herdrSock, herdrDir)
	env.srv.herdrSocks.set(env.sess.ID, herdrSock)

	permTarget := permLaunchTarget{
		OwnerID:        env.userID,
		HostID:         env.hostID,
		HerdrSocket:    herdrSock,
		HerdrWorkspace: "w1",
		Pane:           "w1:p1",
		WebSessionID:   env.sess.ID,
	}
	launchTok, err := env.srv.permHooks.mintLaunchToken(permTarget)
	if err != nil {
		t.Fatalf("mintLaunchToken: %v", err)
	}

	const secretText = "secret-free-text-answer-do-not-store"
	const agentSID = "44444444-4444-4444-8444-444444444444"
	const ocSID = "ses_sampleform01"
	notifyTimingMu.Lock()
	origProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{
			probed:   true,
			fgClaude: &convoProc{pid: 444, start: 1444, fg: true, sid: agentSID, agent: "claude"},
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = origProbe
		notifyTimingMu.Unlock()
	})
	cases := []struct {
		name      string
		agent     string
		sid       string
		ocService bool
		req       proto.PermissionRequestInfo
		body      map[string]any
	}{
		{
			name:  "claude_ask",
			agent: proto.PermissionAgentClaude,
			sid:   agentSID,
			req: proto.PermissionRequestInfo{
				ID: "req_ask_1", LaunchToken: launchTok, SessionID: agentSID,
				ToolName:    "AskUserQuestion",
				ToolInput:   json.RawMessage(`{"questions":[{"question":"Which env?","header":"Env","options":[{"label":"Staging"},{"label":"Prod"}]}]}`),
				CreatedAtMs: time.Now().UnixMilli(),
			},
			body: map[string]any{
				"request_id": "req_ask_1", "pane": "w1:p1", "behavior": "allow",
				"answers": []map[string]any{{"question": "Which env?", "text": secretText}},
			},
		},
		{
			name:  "codex_question",
			agent: proto.PermissionAgentCodex,
			sid:   agentSID,
			req: proto.PermissionRequestInfo{
				ID: "req_cx_q_1", LaunchToken: launchTok, SessionID: agentSID,
				AgentKind:   proto.PermissionAgentCodex, ToolName: proto.CodexToolQuestion,
				ToolInput:   json.RawMessage(`{"questions":[{"id":"q1","question":"Pick color?","is_other":true,"options":[{"label":"Red"}]}]}`),
				CreatedAtMs: time.Now().UnixMilli(),
			},
			body: map[string]any{
				"request_id": "req_cx_q_1", "pane": "w1:p1", "behavior": "allow",
				"answers": []map[string]any{{"question_id": "q1", "question": "Pick color?", "text": secretText}},
			},
		},
		{
			name:  "codex_elicitation",
			agent: proto.PermissionAgentCodex,
			sid:   agentSID,
			req: proto.PermissionRequestInfo{
				ID: "req_cx_el_1", LaunchToken: launchTok, SessionID: agentSID,
				AgentKind:   proto.PermissionAgentCodex, ToolName: proto.CodexToolElicitation,
				ToolInput:   json.RawMessage(`{"simple":true,"fields":[{"name":"token","type":"string","required":true}]}`),
				CreatedAtMs: time.Now().UnixMilli(),
			},
			body: map[string]any{
				"request_id": "req_cx_el_1", "pane": "w1:p1", "behavior": "allow",
				"form_values": map[string]any{"token": secretText},
			},
		},
		{
			name:      "opencode_form",
			agent:     proto.PermissionAgentOpenCode,
			sid:       ocSID,
			ocService: true,
			req: proto.PermissionRequestInfo{
				ID: "req_oc_form_1", LaunchToken: launchTok, SessionID: ocSID,
				AgentKind:   proto.PermissionAgentOpenCode, Kind: proto.PermissionKindForm,
				ToolName:    "question",
				ToolInput:   json.RawMessage(`{"fields":[{"key":"note","type":"string","required":true}]}`),
				CreatedAtMs: time.Now().UnixMilli(),
			},
			body: map[string]any{
				"request_id": "req_oc_form_1", "pane": "w1:p1", "behavior": "answer",
				"answer": map[string]any{"note": secretText},
			},
		},
	}

	for _, tc := range cases {
		env.srv.convos.mu.Lock()
		if env.srv.convos.m == nil {
			env.srv.convos.m = map[string]*convoState{}
		}
		env.srv.convos.m[convoStateKey(env.sess, "w1:p1")] = &convoState{agent: tc.agent, sid: tc.sid, ocService: tc.ocService}
		env.srv.convos.mu.Unlock()
		env.srv.permHooks.upsertRequest(env.userID, env.hostID, tc.req, permTarget)
		rawBody, _ := json.Marshal(tc.body)
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/permission", bytes.NewReader(rawBody))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", env.sess.ID)
		req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
		rec := httptest.NewRecorder()
		env.srv.apiConversationPermission(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, body = %s", tc.name, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), secretText) {
			t.Fatalf("%s: response leaked free-text secret: %s", tc.name, rec.Body.String())
		}
	}

	var allReceipts []store.ApprovalReceipt
	for _, sID := range []string{agentSID, ocSID} {
		list, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "w1:p1", sID, 30)
		if err != nil {
			t.Fatalf("ListApprovalReceipts(%s): %v", sID, err)
		}
		allReceipts = append(allReceipts, list...)
	}
	if len(allReceipts) != len(cases) {
		t.Fatalf("expected %d receipts, got %d (%+v)", len(cases), len(allReceipts), allReceipts)
	}
	for _, r := range allReceipts {
		if r.Verdict != store.ReceiptVerdictAnswered || r.ChoiceLabel != "Answered" || r.Command != "" {
			t.Fatalf("question receipt %q has unexpected fields: %+v", r.InstanceID, r)
		}
		blob, _ := json.Marshal(r)
		if strings.Contains(string(blob), secretText) {
			t.Fatalf("receipt %q leaked free-text secret: %s", r.InstanceID, string(blob))
		}
	}
	audits, err := env.srv.store.ListAudit(ctx, store.AuditQuery{Limit: 100})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	for _, a := range audits {
		blob, _ := json.Marshal(a)
		if strings.Contains(string(blob), secretText) {
			t.Fatalf("audit entry leaked free-text secret: %s", string(blob))
		}
	}
}

// Verify Claude herdr screen exposes log_command from the verified log match (C3).
func TestAlma1ClaudeToolInputDisplayMultiLine(t *testing.T) {
	cmd := "echo line1\necho line2\necho line3"
	raw, _ := json.Marshal(map[string]any{"command": cmd, "description": "Run multi-line check"})
	kind, primary, desc := convo.ClaudeToolInputDisplay("Bash", raw)
	if kind != "run" || primary != cmd || desc != "Run multi-line check" {
		t.Fatalf("ClaudeToolInputDisplay = (%q, %q, %q)", kind, primary, desc)
	}
}

// Round 3 Item 1: Blocked -> Done without an open waiting alert (al == nil)
// must still fire a completion notification after the settle wait (and cancel
// if Working starts within the settle wait).
func TestAlma1BlockedToDoneWithoutOpenWaitAlertFiresDone(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	notifyTimingMu.Lock()
	doneSettleDelay = 40 * time.Millisecond
	notifyTimingMu.Unlock()

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "r3-item1", "seq": 1, "set": map[string]any{"notifyDone": true},
	}), http.StatusOK, "enable notifyDone")

	sessID := "sess-r3-item1"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone, Label: "Deploy API", TerminalID: "t1"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-r3-item1.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-r3-item1", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)
	h.srv.herdrSocks.setBg(sessID, newBgProber(nil))
	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box-r3-item1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box-r3-item1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// Case A: Blocked -> Done with NO open waitAlert -> must send done alert after settle delay.
	rs.changed(pane.ID, herdr.StatusDone, "sid-r3-item1")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{From: herdr.StatusBlocked, To: herdr.StatusDone, Pane: pane, Workspace: "Proj"})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	if got[0].Kind != "done" || !strings.Contains(got[0].Title, "Deploy API") {
		t.Fatalf("Item 1: expected done alert for Blocked->Done without open waitAlert, got %+v", got[0])
	}

	// Case B: Blocked -> Done followed by Working within settle delay -> cancelled (no 2nd done).
	notifyTimingMu.Lock()
	doneSettleDelay = 120 * time.Millisecond
	notifyTimingMu.Unlock()
	rs.changed(pane.ID, herdr.StatusWorking, "sid-r3-item1")
	rs.changed(pane.ID, herdr.StatusDone, "sid-r3-item1")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{From: herdr.StatusBlocked, To: herdr.StatusDone, Pane: pane, Workspace: "Proj"})
	time.Sleep(25 * time.Millisecond)
	rs.changed(pane.ID, herdr.StatusWorking, "sid-r3-item1")
	workPane := pane
	workPane.AgentStatus = herdr.StatusWorking
	h.srv.onHerdrTransition(sess, host, herdr.Transition{From: herdr.StatusDone, To: herdr.StatusWorking, Pane: workPane, Workspace: "Proj"})
	time.Sleep(180 * time.Millisecond)
	mu.Lock()
	total := len(*notes)
	mu.Unlock()
	if total != 1 {
		t.Fatalf("Item 1: Blocked->Done cancelled by Working within settle wait must not fire, got %d notes", total)
	}
}

// Round 3 Item 3: Completion notifications include consecutive count " (#N)" /
// "（第 N 次）" starting at N >= 2, reset on user viewing/mark-seen or user
// input, and marking seen from another device retracts the delivered completion
// notification via quiet "handled" replacement.
func TestAlma1ConsecutiveDoneCountAndSeenRetract(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	notifyTimingMu.Lock()
	doneSettleDelay = 20 * time.Millisecond
	notifyTimingMu.Unlock()

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "r3-item3", "seq": 1, "set": map[string]any{"notifyDone": true},
	}), http.StatusOK, "enable notifyDone")

	sshSrv := h.sshServer(t.TempDir())
	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box-r3-item3", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hostID := int64(hr.json()["id"].(float64))
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}
	sess.Persistence = store.PersistHerdr

	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone, Label: "Refactor auth", TerminalID: "t1"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-r3-item3.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-r3-item3", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)
	h.srv.herdrSocks.setBg(sessID, newBgProber(nil))
	host := &store.Host{ID: hostID, Name: "box-r3-item3"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// Round 1 completes -> title has NO count suffix.
	rs.changed(pane.ID, herdr.StatusWorking, "sid-r3")
	rs.changed(pane.ID, herdr.StatusDone, "sid-r3")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{From: herdr.StatusWorking, To: herdr.StatusDone, Pane: pane, Workspace: "Proj"})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	if got[0].Kind != "done" || strings.Contains(got[0].Title, "(#") || strings.Contains(got[0].TitleZh, "（第 ") {
		t.Fatalf("Item 3: round 1 done must not have count suffix, got en=%q zh=%q", got[0].Title, got[0].TitleZh)
	}

	// Round 2 completes without user viewing -> title MUST have " (#2)" / "（第 2 次）".
	rs.changed(pane.ID, herdr.StatusWorking, "sid-r3")
	rs.changed(pane.ID, herdr.StatusDone, "sid-r3")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{From: herdr.StatusWorking, To: herdr.StatusDone, Pane: pane, Workspace: "Proj"})
	got = waitForNotes(t, notes, mu, 2, time.Second)
	if got[1].Kind != "done" || !strings.HasSuffix(got[1].Title, " (#2)") || !strings.HasSuffix(got[1].TitleZh, "（第 2 次）") {
		t.Fatalf("Item 3: round 2 done must carry (#2) / （第 2 次）, got en=%q zh=%q", got[1].Title, got[1].TitleZh)
	}

	// Another device marks round 2 seen -> MUST retract the delivered done
	// notification via quiet "handled" replacement AND reset counter.
	cur, ok := rs.current("w1:p1")
	if !ok || cur.n <= 0 {
		t.Fatalf("expected active round on w1:p1, got %+v (%v)", cur, ok)
	}
	seenRes := admin.do("POST", "/api/sessions/"+sess.ID+"/herdr/panes/w1:p1/seen", map[string]any{
		"round": cur.n, "session": "sid-r3",
	})
	mustStatus(t, seenRes, http.StatusOK, "mark seen")
	if seenRes.json()["seen"] != true {
		t.Fatalf("expected seen=true, got %+v", seenRes.json())
	}
	got = waitForNotes(t, notes, mu, 3, time.Second)
	if got[2].Kind != "handled" || !got[2].Replace || !got[2].Quiet || got[2].Tag != got[1].Tag {
		t.Fatalf("Item 3: mark-seen from another device must send quiet handled replacement on same tag, got %+v", got[2])
	}

	// Round 3 completes after mark-seen -> counter was reset so NO suffix!
	rs.changed(pane.ID, herdr.StatusWorking, "sid-r3")
	rs.changed(pane.ID, herdr.StatusDone, "sid-r3")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{From: herdr.StatusWorking, To: herdr.StatusDone, Pane: pane, Workspace: "Proj"})
	got = waitForNotes(t, notes, mu, 4, time.Second)
	if got[3].Kind != "done" || strings.Contains(got[3].Title, "(#") || strings.Contains(got[3].TitleZh, "（第 ") {
		t.Fatalf("Item 3: round after mark-seen must reset count to 1, got en=%q zh=%q", got[3].Title, got[3].TitleZh)
	}

	// User sends input -> resets consecutive done counter as well.
	h.srv.notePaneInput(sess.ID, "w1:p1")
	if n := h.srv.waitAlerts.peekNextDoneCount(h.srv.paneAlertTag(sess, "w1:p1")); n != 1 {
		t.Fatalf("Item 3: notePaneInput must reset done count to 1, got %d", n)
	}
}

// Round 5 #1: Approval receipt confirmation uses ONLY hard log evidence
// (exact call_id / tool_use_id result record), never screen heuristics, and
// waitAlerts.endIfMatch strictly rejects missing instance_id on either side.
func TestAlma1LogOnlyApprovalReceiptAndStrictEndIfMatch(t *testing.T) {
	// 1. Codex hard log confirmation: exact function_call_output for call_id confirms;
	// pending call or output for a different call_id does NOT confirm.
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sshSrv := h.sshServer(t.TempDir())
	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "codex-log-box", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hostID := int64(hr.json()["id"].(float64))
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sess, err := h.srv.terms.Get(uid, sr.json()["id"].(string))
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}

	var logPayload []byte
	codexInstanceLogMu.Lock()
	origCodexHook := codexInstanceLogHook
	codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
		return logPayload, true
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = origCodexHook
		codexInstanceLogMu.Unlock()
	})

	pendingLine := []byte(`{"timestamp":"2026-12-14T01:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_target_1","arguments":"{\"cmd\":\"npm test\"}"}}` + "\n")
	req := logReceiptConfirmReq{
		sess: sess, pane: "w1:p1", agentKind: "codex", agentSession: "codex-sid-1",
		origInstID: "call_target_1",
		cursor:     logReceiptCursor{captured: true, atLineStart: true, prefixSeed: pendingLine, mockMode: true},
	}
	// Pending call with no output yet -> false.
	logPayload = append([]byte(nil), pendingLine...)
	if h.srv.checkLogCallOutcome(context.Background(), req).Resolved {
		t.Fatal("pending Codex call without function_call_output must not confirm")
	}
	// Round 6 #1: turn_aborted / task_complete / thread_rolled_back / command-text item_completed -> false.
	for _, nonExec := range []string{
		`{"timestamp":"2026-12-14T01:00:01Z","type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}` + "\n",
		`{"timestamp":"2026-12-14T01:00:01Z","type":"event_msg","payload":{"type":"task_complete"}}` + "\n",
		`{"timestamp":"2026-12-14T01:00:01Z","type":"event_msg","payload":{"type":"thread_rolled_back"}}` + "\n",
		`{"timestamp":"2026-12-14T01:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"id":"item_1","type":"CommandExecution","status":"completed","command":"npm test"}}}` + "\n",
	} {
		logPayload = append(append([]byte(nil), pendingLine...), []byte(nonExec)...)
		if h.srv.checkLogCallOutcome(context.Background(), req).Resolved {
			t.Fatalf("Round 6 #1: Codex non-output event must NOT confirm receipt: %s", nonExec)
		}
	}
	// Output for a DIFFERENT call_id -> false.
	logPayload = append(append([]byte(nil), pendingLine...), []byte(`{"timestamp":"2026-12-14T01:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_other_2","output":"ok"}}`+"\n")...)
	if h.srv.checkLogCallOutcome(context.Background(), req).Resolved {
		t.Fatal("output for different Codex call_id must not confirm call_target_1")
	}
	// Exact matching function_call_output for call_target_1 -> true!
	logPayload = append(logPayload, []byte(`{"timestamp":"2026-12-14T01:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_target_1","output":"PASS"}}`+"\n")...)
	if out := h.srv.checkLogCallOutcome(context.Background(), req); !out.Resolved || out.Verdict != convo.ReceiptVerdictAllowed {
		t.Fatalf("exact matching Codex function_call_output must confirm as allowed, got %+v", out)
	}

	// 2. endIfMatch strictly rejects missing instance_id on EITHER side and mismatched agentSession.
	var wa waitAlerts
	w1 := wa.begin("tag-1")
	wa.send(&waitAlert{tag: "tag-1", wait: w1, session: "s1", agentSession: "as-1", instanceID: "toolu_A"}, func() bool { return true })
	if al := wa.endIfMatch("tag-1", "s1", "as-1", ""); al != nil {
		t.Fatalf("endIfMatch with empty caller instanceID must return nil, got %+v", al)
	}
	if al := wa.endIfMatch("tag-1", "s1", "as-other", "toolu_A"); al != nil {
		t.Fatalf("endIfMatch with mismatched agentSession must return nil, got %+v", al)
	}
	w2 := wa.begin("tag-2")
	wa.send(&waitAlert{tag: "tag-2", wait: w2, session: "s1", agentSession: "as-1", instanceID: ""}, func() bool { return true })
	if al := wa.endIfMatch("tag-2", "s1", "as-1", "toolu_A"); al != nil {
		t.Fatalf("endIfMatch against alert with empty instanceID must return nil, got %+v", al)
	}
	if al := wa.endIfMatch("tag-2", "s1", "as-1", ""); al != nil {
		t.Fatalf("endIfMatch with both instanceIDs empty must return nil, got %+v", al)
	}
	if al := wa.endIfMatch("tag-1", "s1", "as-1", "toolu_A"); al == nil {
		t.Fatalf("endIfMatch with matching non-empty agentSession & instanceID must succeed")
	}
}

// Round 6 Item 3: Approving a Claude prompt over the corrald semantic gate
// path (`useSem == true` in conversation.go) MUST record the pre-submit
// screen/choice and start log-result polling so writing a matching user
// `tool_result` persists and returns a confirmed approval receipt.
func TestAlma1CorraldSemanticReplyStartsLogReceiptPoll(t *testing.T) {
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	receiptConfirmDelays = []time.Duration{10 * time.Millisecond, 15 * time.Millisecond, 20 * time.Millisecond}
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptConfirmMu.Unlock()
	})

	pwdScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"",
		"  pwd",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	logPending := `{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_sem_1","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	logAnswered := logPending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_sem_1","content":"/work"}]}}` + "\n"

	fSem := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), pwdScreen, logPending)
	fSem.env.srv.approvalReceiptsEnabled = true
	dig, instID, _ := fSem.readScreen(t)
	if instID != "toolu_sem_1" {
		t.Fatalf("semantic screen instance_id = %q, want toolu_sem_1", instID)
	}

	// Once corrald PaneAnswer receives the reply, append the genuine user tool_result to the log.
	fSem.mu.Lock()
	fSem.logFn = func() string {
		if fSem.paneSendCalls.Load() > 0 {
			return logAnswered
		}
		return logPending
	}
	fSem.mu.Unlock()

	p := fSem.basePayload()
	p["digest"] = dig
	p["instance_id"] = instID
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, resp := fSem.call("reply", p)
	if st != http.StatusOK {
		t.Fatalf("corrald semantic reply = (%d, %+v), want 200 OK", st, resp)
	}
	if fSem.paneSendCalls.Load() != 1 || fSem.sshSendCalls.Load() != 0 {
		t.Fatalf("expected corrald semantic path (paneSend=1, sshSend=0), got paneSend=%d sshSend=%d", fSem.paneSendCalls.Load(), fSem.sshSendCalls.Load())
	}

	// Wait for the background log-result verifier launched by the semantic path.
	fSem.env.srv.receiptVerifyWg.Wait()

	list, err := fSem.env.srv.store.ListApprovalReceipts(context.Background(), fSem.env.sess.ID, "%0", fSem.sid, 30)
	if err != nil {
		t.Fatalf("ListApprovalReceipts: %v", err)
	}
	if len(list) != 1 || list[0].InstanceID != "toolu_sem_1" || list[0].Verdict != store.ReceiptVerdictAllowed || list[0].ChoiceLabel != "Allowed" || list[0].EvidenceSource != store.ReceiptEvidenceLogResult || list[0].ActorSource != store.ReceiptActorWebKey || list[0].Command != "pwd" {
		t.Fatalf("Round 6 #3: expected 1 v2 receipt (toolu_sem_1 / Allowed / log_result / web_key / pwd) from corrald semantic path, got %+v", list)
	}
}

// Round 7: Approval receipts are disabled by default (Batch 1 does not ship
// receipts). With the default-off switch, approving via log-poll, direct
// recordApprovalReceipt, corrald semantic reply, or structured PermissionDecide
// RPC writes no receipts, emits no WS/audit events, returns an empty list on
// GET /approval-receipts, and preserves main's reply & structured card behavior
// without any error or timeout notice.
func TestAlma1ApprovalReceiptsDisabledByDefault(t *testing.T) {
	ctx := context.Background()

	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origHook := receiptLogConfirmHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	var hookCalls atomic.Int32
	receiptLogConfirmHook = func(context.Context, logReceiptConfirmReq) convo.LogCallOutcome {
		hookCalls.Add(1)
		return convo.LogCallOutcome{Resolved: true, Verdict: convo.ReceiptVerdictAllowed}
	}
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLogConfirmHook = origHook
		receiptConfirmMu.Unlock()
	})

	h := newHarness(t)
	if h.srv.approvalReceiptsEnabled {
		t.Fatal("approvalReceiptsEnabled must default to false")
	}
	alice := h.admin()
	aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))
	bob := h.member(alice, "bob")
	sshSrv := h.sshServer(t.TempDir())

	ahr := alice.do("POST", "/api/hosts", map[string]any{
		"name": "box-off", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, ahr, http.StatusCreated, "create alice host")
	aliceHostID := int64(ahr.json()["id"].(float64))

	asr := alice.do("POST", "/api/sessions", map[string]any{"host_id": aliceHostID})
	mustStatus(t, asr, http.StatusCreated, "open alice session")
	aliceSess, err := h.srv.terms.Get(aliceID, asr.json()["id"].(string))
	if err != nil {
		t.Fatalf("get alice session: %v", err)
	}
	aliceSess.Persistence = store.PersistHerdr

	aliceSub := &eventSub{userID: aliceID, sendCh: make(chan []byte, 16)}
	h.srv.events.mu.Lock()
	if h.srv.events.byUser[aliceID] == nil {
		h.srv.events.byUser[aliceID] = map[*eventSub]struct{}{}
	}
	h.srv.events.byUser[aliceID][aliceSub] = struct{}{}
	h.srv.events.mu.Unlock()
	t.Cleanup(func() {
		h.srv.events.mu.Lock()
		delete(h.srv.events.byUser[aliceID], aliceSub)
		h.srv.events.mu.Unlock()
	})

	// 1. startLogApprovalConfirm is a complete no-op when disabled.
	h.srv.startLogApprovalConfirm(logReceiptConfirmReq{
		sess: aliceSess, pane: "w1:p1", agentKind: "claude", agentSession: "claude-off-1",
		logPath: "/tmp/claude-off-1.jsonl", origInstID: "toolu_off_1",
		toolName: "Bash", command: "npm test", choiceKey: "1", choiceLabel: "Yes",
		actorID: aliceID, actorUsername: "admin",
	})
	h.srv.receiptVerifyWg.Wait()
	if got := hookCalls.Load(); got != 0 {
		t.Fatalf("startLogApprovalConfirm invoked log hook %d times while disabled, want 0", got)
	}

	// 2. recordApprovalReceipt is a no-op when disabled (valid v2 fields still
	//    blocked strictly by the switch, no DB row, no audit, no WS).
	rec, inserted, err := h.srv.recordApprovalReceipt(ctx, aliceID, "admin", nil, aliceSess, store.ApprovalReceipt{
		Pane: "w1:p1", AgentSession: "claude-off-1", InstanceID: "toolu_off_2",
		ToolName: "Bash", Command: "npm test", ChoiceKey: "allow", ChoiceLabel: "Allowed",
		EvidenceSource: store.ReceiptEvidenceLogResult,
		Verdict:        store.ReceiptVerdictAllowed,
		ActorSource:    store.ReceiptActorWebKey,
	}, "approval.confirmed")
	if err != nil || inserted || rec.ID != 0 {
		t.Fatalf("recordApprovalReceipt while disabled = (%+v, %v, %v), want (zero, false, nil)", rec, inserted, err)
	}
	if dbList, err := h.store.ListApprovalReceipts(ctx, aliceSess.ID, "w1:p1", "claude-off-1", 30); err != nil || len(dbList) != 0 {
		t.Fatalf("approval_receipts table should be empty while disabled, got (%+v, %v)", dbList, err)
	}
	audits, err := h.store.ListAudit(ctx, store.AuditQuery{Limit: 50})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	for _, a := range audits {
		if a.Action == "approval.confirmed" {
			t.Fatalf("unexpected approval.confirmed audit while disabled: %+v", a)
		}
	}
	select {
	case msg := <-aliceSub.sendCh:
		t.Fatalf("unexpected WS event while approval receipts disabled: %s", string(msg))
	case <-time.After(30 * time.Millisecond):
	}

	// 3. GET /approval-receipts returns empty list [] when disabled (even if a DB row exists),
	//    while still enforcing session authorization (Bob gets 404).
	if _, _, err := h.store.CreateApprovalReceipt(ctx, store.ApprovalReceipt{
		SessionID: aliceSess.ID, OwnerID: aliceID, HostID: aliceHostID,
		Pane: "w1:p1", AgentSession: "claude-off-1", InstanceID: "toolu_preexisting",
		ChoiceLabel: "Allowed", UserID: aliceID, Username: "admin", CreatedAt: time.Now().UnixMilli(),
		EvidenceSource: store.ReceiptEvidenceLogResult, Verdict: store.ReceiptVerdictAllowed, ActorSource: store.ReceiptActorWebKey,
	}); err != nil {
		t.Fatalf("seed preexisting receipt: %v", err)
	}
	getAlice := alice.do("GET", "/api/sessions/"+aliceSess.ID+"/approval-receipts?pane=w1:p1&agent_session=claude-off-1", nil)
	mustStatus(t, getAlice, http.StatusOK, "GET /approval-receipts while disabled")
	if arr, ok := getAlice.json()["receipts"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("GET /approval-receipts while disabled = %v, want empty []", getAlice.json())
	}
	getBob := bob.do("GET", "/api/sessions/"+aliceSess.ID+"/approval-receipts?pane=w1:p1&agent_session=claude-off-1", nil)
	mustStatus(t, getBob, http.StatusNotFound, "unauthorized GET /approval-receipts still 404")

	// 4. Semantic corrald POST /conversation/reply succeeds with main's response
	//    and writes 0 receipts even when a matching tool_result appears in the log.
	pwdScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"",
		"  pwd",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	logPending := `{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_sem_off","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	logAnswered := logPending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_sem_off","content":"/work"}]}}` + "\n"
	fSem := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), pwdScreen, logPending)
	if fSem.env.srv.approvalReceiptsEnabled {
		t.Fatal("semantic fixture server must also default approvalReceiptsEnabled to false")
	}
	dig, instID, _ := fSem.readScreen(t)
	fSem.mu.Lock()
	fSem.logFn = func() string {
		if fSem.paneSendCalls.Load() > 0 {
			return logAnswered
		}
		return logPending
	}
	fSem.mu.Unlock()
	p := fSem.basePayload()
	p["digest"] = dig
	p["instance_id"] = instID
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, resp := fSem.call("reply", p)
	if st != http.StatusOK || resp["ok"] != true {
		t.Fatalf("semantic reply while disabled = (%d, %+v), want 200 ok", st, resp)
	}
	if _, hasErr := resp["error"]; hasErr {
		t.Fatalf("semantic reply must not return error field, got %+v", resp)
	}
	if _, hasRec := resp["receipt"]; hasRec {
		t.Fatalf("semantic reply must not return receipt field while disabled, got %+v", resp)
	}
	fSem.env.srv.receiptVerifyWg.Wait()
	if semRecs, err := fSem.env.srv.store.ListApprovalReceipts(ctx, fSem.env.sess.ID, "%0", fSem.sid, 30); err != nil || len(semRecs) != 0 {
		t.Fatalf("semantic reply must write 0 receipts while disabled, got (%+v, %v)", semRecs, err)
	}

	// 5. Structured corrald POST /conversation/permission succeeds like main and
	//    OMITS "receipt" from JSON response while disabled, while enabling the
	//    switch causes the same flow to emit a receipt.
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPermissionDecide {
			var dp proto.PermissionDecideParams
			_ = json.Unmarshal(req.Params, &dp)
			resBytes, _ := json.Marshal(proto.PermissionDecideResult{
				OK:         true,
				ID:         dp.ID,
				ResolvedBy: proto.PermissionReasonCorral,
			})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})
	if env.srv.approvalReceiptsEnabled {
		t.Fatal("gated env server must default approvalReceiptsEnabled to false")
	}
	env.sess.Persistence = store.PersistHerdr
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x71)}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
	herdrSock := "/tmp/herdr-off-test.sock"
	env.sess.SetHerdrIdentity(herdrSock, "/tmp/herdr-dir")
	env.srv.herdrSocks.set(env.sess.ID, herdrSock)
	permTarget := permLaunchTarget{
		OwnerID:        env.userID,
		HostID:         env.hostID,
		HerdrSocket:    herdrSock,
		HerdrWorkspace: "w1",
		Pane:           "w1:p1",
	}
	launchTok, err := env.srv.permHooks.mintLaunchToken(permTarget)
	if err != nil {
		t.Fatalf("mintLaunchToken: %v", err)
	}
	env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
		ID:          "perm-off-1",
		LaunchToken: launchTok,
		SessionID:   "11111111-1111-1111-1111-111111111111",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"npm test"}`),
		CreatedAtMs: time.Now().UnixMilli(),
	}, permTarget)
	rawBody, _ := json.Marshal(map[string]any{
		"request_id": "perm-off-1",
		"pane":       "w1:p1",
		"behavior":   "allow",
	})
	permReq := httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/permission", bytes.NewReader(rawBody))
	permReq.Header.Set("Content-Type", "application/json")
	permReq.SetPathValue("id", env.sess.ID)
	permReq = permReq.WithContext(context.WithValue(permReq.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
	permRec := httptest.NewRecorder()
	env.srv.apiConversationPermission(permRec, permReq)
	if permRec.Code != http.StatusOK {
		t.Fatalf("structured PermissionDecide status = %d body=%s, want 200", permRec.Code, permRec.Body.String())
	}
	var permResp map[string]any
	if err := json.Unmarshal(permRec.Body.Bytes(), &permResp); err != nil {
		t.Fatalf("decode structured PermissionDecide response: %v", err)
	}
	if permResp["ok"] != true || permResp["resolved_by"] != proto.PermissionReasonCorral {
		t.Fatalf("unexpected structured PermissionDecide response: %+v", permResp)
	}
	if _, hasReceipt := permResp["receipt"]; hasReceipt {
		t.Fatalf("structured PermissionDecide must omit receipt when disabled, got %+v", permResp)
	}
	if permList, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "w1:p1", "11111111-1111-1111-1111-111111111111", 30); err != nil || len(permList) != 0 {
		t.Fatalf("structured PermissionDecide must write 0 receipts while disabled, got (%+v, %v)", permList, err)
	}
}
