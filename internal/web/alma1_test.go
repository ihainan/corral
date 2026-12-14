package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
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

// B2: Turn-done notification waits doneSettleDelay (default 5s); starting a new
// working turn within the settle window cancels it; staying quiet pushes once.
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

	// Case 1: Working -> Done, then 25ms later (< 90ms settle) Done -> Working.
	// Intermediate done must be cancelled and produce 0 notifications.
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
}

// B3: Consecutive approval requests increment "(#N)" / "（第 N 次）" and reset
// after the turn completes (StatusDone).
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

	// Turn completes (StatusDone) -> streak resets to 1 on next turn's approval.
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
}

// B4 + C1 + C4: Confirmed approval receipt writes DB + audit_log, retracts
// lingering notifications across devices, survives reload, and broadcasts over
// /api/events/ws to another user attached to the same remote server pane.
func TestAlma1ApprovalReceiptsAuditRetractAndMultiUserSync(t *testing.T) {
	ctx := context.Background()
	notes, mu := withNotifyTestTiming(t, nil)

	h := newHarness(t)
	alice := h.admin()
	aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))

	// Create second user Bob and connect both Alice and Bob to the SAME remote server.
	bob := h.member(alice, "bob")
	bobID := int64(bob.do("GET", "/api/me", nil).json()["id"].(float64))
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

	// Register a pending waitAlert for Alice's pane to verify B4 retraction on receipt confirmation.
	tag := h.srv.paneAlertTag(aliceSess, "w1:p1")
	wait := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag: tag, wait: wait, user: aliceID, session: aliceSess.ID, pane: "w1:p1", taskEn: "Fix auth", taskZh: "修复认证",
	}, func() bool { return true })

	// Attach a mock /api/events/ws subscriber for Bob to capture C4 real-time push.
	bobSub := &eventSub{userID: bobID, sendCh: make(chan []byte, 8)}
	h.srv.events.mu.Lock()
	if h.srv.events.byUser[bobID] == nil {
		h.srv.events.byUser[bobID] = map[*eventSub]struct{}{}
	}
	h.srv.events.byUser[bobID][bobSub] = struct{}{}
	h.srv.events.mu.Unlock()
	t.Cleanup(func() {
		h.srv.events.mu.Lock()
		delete(h.srv.events.byUser[bobID], bobSub)
		h.srv.events.mu.Unlock()
	})

	// Alice confirms the approval receipt after screen verification.
	res := alice.do("POST", "/api/sessions/"+aliceSess.ID+"/approval-receipts", map[string]any{
		"pane":          "w1:p1",
		"agent_session": "claude-sid-99",
		"instance_id":   "toolu_99",
		"tool_name":     "Bash",
		"command":       "npm test",
		"choice_key":    "1",
		"choice_label":  "Yes",
	})
	mustStatus(t, res, http.StatusOK, "create approval receipt")

	// 1. Verify B4: waitAlert retracted with handled replacement.
	gotNotes := waitForNotes(t, notes, mu, 1, time.Second)
	if gotNotes[0].Kind != "handled" || !gotNotes[0].Replace || gotNotes[0].Tag != tag {
		t.Fatalf("expected handled replacement for tag %q, got %+v", tag, gotNotes[0])
	}

	// 2. Verify C1 audit_log written with username, session, pane, choice, confirmed=true.
	audits, err := h.store.ListAudit(ctx, store.AuditQuery{Limit: 20})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	foundAudit := false
	for _, a := range audits {
		if a.Action == "approval.confirmed" {
			var d map[string]any
			_ = json.Unmarshal(a.Detail, &d)
			if d["session"] == aliceSess.ID && d["pane"] == "w1:p1" && d["choice"] == "Yes" && d["confirmed"] == true && a.Username != "" {
				foundAudit = true
			}
		}
	}
	if !foundAudit {
		t.Fatalf("expected approval.confirmed audit log entry, got %+v", audits)
	}

	// 3. Verify C4: Bob receives live approval_receipt over /api/events/ws showing Alice as approver.
	select {
	case raw := <-bobSub.sendCh:
		var msg struct {
			T       string                `json:"t"`
			Receipt store.ApprovalReceipt `json:"receipt"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatalf("unmarshal bob ws msg: %v", err)
		}
		if msg.T != "approval_receipt" || msg.Receipt.ChoiceLabel != "Yes" || msg.Receipt.Username == "" || msg.Receipt.Pane != "w1:p1" {
			t.Fatalf("unexpected bob ws receipt: %+v", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for Bob's approval_receipt WS push")
	}

	// 4. Verify C1 reload persistence via GET /approval-receipts.
	listRes := alice.do("GET", "/api/sessions/"+aliceSess.ID+"/approval-receipts?pane=w1:p1&agent_session=claude-sid-99", nil)
	mustStatus(t, listRes, http.StatusOK, "list approval receipts")
	rawList, _ := listRes.json()["receipts"].([]any)
	if len(rawList) != 1 {
		t.Fatalf("expected 1 persisted receipt on reload, got %+v", listRes.json())
	}

	// 5. Verify B4 structured permission retraction (clearSubagentPermAlert sends handled replacement).
	permTag := subagentPermAlertTag("perm-req-42")
	pw := h.srv.waitAlerts.begin(permTag)
	h.srv.waitAlerts.send(&waitAlert{
		tag: permTag, wait: pw, user: aliceID, session: aliceSess.ID, pane: "w1:p1", subagent: true, taskEn: "Sub", taskZh: "子任务",
	}, func() bool { return true })
	h.srv.clearSubagentPermAlert("perm-req-42")
	gotNotes = waitForNotes(t, notes, mu, 2, time.Second)
	if gotNotes[1].Kind != "handled" || !gotNotes[1].Replace || gotNotes[1].Tag != permTag {
		t.Fatalf("clearSubagentPermAlert must send handled replacement, got %+v", gotNotes[1])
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
