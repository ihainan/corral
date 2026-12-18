package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

func (h *harness) tabs() []*store.OpenTab {
	h.t.Helper()
	all, err := h.store.OpenTabs(context.Background(), 100)
	if err != nil {
		h.t.Fatal(err)
	}
	return all
}

// waitTabs waits for the records to come to n (they change as sessions end,
// on the session's goroutine).
func (h *harness) waitTabs(n int, what string) []*store.OpenTab {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		all := h.tabs()
		if len(all) == n {
			return all
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("%s: %d records, want %d: %+v", what, len(all), n, all)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A tmux terminal opened is kept (a shell is not); closed, it is not.
func TestOpenTabKeptWhileOpen(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "shell"}}), 201, "shell")
	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "tmux")
	sid := r.json()["id"].(string)
	all := h.tabs()
	if len(all) != 1 || all[0].SessionID != sid || all[0].Kind != store.PersistTmux || all[0].Name != "work" || all[0].HostID != int64(id) {
		t.Fatalf("records %+v", all)
	}
	// Opened again from another tab: the same terminal, the same record.
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "work"}}), 200, "reused")
	if all := h.tabs(); len(all) != 1 || all[0].SessionID != sid {
		t.Fatalf("after reuse %+v", all)
	}
	mustStatus(t, admin.do("DELETE", "/api/sessions/"+sid, nil), 200, "close")
	h.waitTabs(0, "closed")
}

// The gateway stopping: the terminal ends as stopped and its record stays,
// with when it was last running and since when nobody looked; opening
// after is refused as restarting, and nothing is kept for it.
func TestOpenTabKeptOverStop(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "tmux")
	before := h.tabs()[0]
	sess, err := h.terms.Get(before.OwnerID, before.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	idle := sess.Snapshot().IdleSince // (nobody has looked since it was opened)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	time.Sleep(1100 * time.Millisecond) // (times are in seconds)
	h.srv.BeginShutdown(ctx)
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "other"}})
	if r.Status != 503 || r.code() != "restarting" {
		t.Fatalf("open while stopping: %d %s", r.Status, r.Body)
	}
	h.terms.Shutdown()
	if !h.terms.WaitEnds(ctx) {
		t.Fatal("ends not recorded")
	}
	all := h.tabs()
	if len(all) != 1 || all[0].SessionID != before.SessionID {
		t.Fatalf("records after the stop %+v", all)
	}
	// As of the stop, and since when nobody looked: kept, not the stop's time.
	if all[0].AliveAt <= before.AliveAt || idle.IsZero() || all[0].IdleSince != idle.Unix() {
		t.Errorf("before %+v (idle since %v) after %+v", before, idle, all[0])
	}
}

// Signing out of the last login takes the records; the terminal stays
// (as it does for sessions shared or open elsewhere).
func TestOpenTabRevoked(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "work"}}), 201, "tmux")
	mustStatus(t, admin.do("POST", "/api/logout", nil), 200, "sign out")
	if all := h.tabs(); len(all) != 0 {
		t.Fatalf("kept after the last sign-out: %+v", all)
	}
}

// The heartbeat records running terminals as running.
func TestOpenTabHeartbeat(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "work"}}), 201, "tmux")
	before := h.tabs()[0]
	time.Sleep(1100 * time.Millisecond)
	h.srv.keepRunningTabs(context.Background())
	if after := h.tabs()[0]; after.AliveAt <= before.AliveAt {
		t.Errorf("not recorded as running: before %d after %d", before.AliveAt, after.AliveAt)
	}
}

// restored: the session.restore outcomes, by the name of what was kept.
func (h *harness) restored() map[string]string {
	h.t.Helper()
	list, err := h.store.ListAudit(context.Background(), storeAuditQuery())
	if err != nil {
		h.t.Fatal(err)
	}
	out := map[string]string{}
	for _, a := range list {
		if a.Action != "session.restore" {
			continue
		}
		var d struct{ Name, Outcome string }
		_ = json.Unmarshal(a.Detail, &d)
		out[d.Name] = d.Outcome
	}
	return out
}

// kept: the records as a start reads them, before anyone connects.
func (h *harness) kept() []*store.OpenTab {
	h.t.Helper()
	all, err := h.store.OpenTabs(context.Background(), RestoreMax)
	if err != nil {
		h.t.Fatal(err)
	}
	return all
}

func (h *harness) restoreNow(kept []*store.OpenTab) {
	h.t.Helper()
	h.srv.StartRestore(kept)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if !h.srv.WaitRestores(ctx) {
		h.t.Fatal("restores did not end")
	}
}

// After a restart: what still runs at the host is opened again, attached
// only, its record now the new terminal's, with its size and unattended
// time; what is no longer there is not, nor what is too old; one opened
// again from a browser first is left to it.
func TestRestoreAfterRestart(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv, id := pickerHost(t, h, admin, true, "password") // (its tmux lists work and other)
	for _, name := range []string{"work", "other", "nothere"} {
		mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "cols": 132, "rows": 40, "open": map[string]any{"kind": "tmux", "name": name}}), 201, name)
	}
	h.restart()
	kept := h.kept()
	byName := map[string]*store.OpenTab{}
	for _, tb := range kept {
		byName[tb.Name] = tb
	}
	// other: opened again from a browser before its turn.
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "other"}}), 201, "other again")
	execsBefore := len(srv.Commands())
	h.restoreNow(kept)

	got := h.restored()
	if got["work"] != "restored" || got["nothere"] != "skipped:not_running" || got["other"] != "" {
		t.Fatalf("outcomes %v", got)
	}
	list := h.terms.List(byName["work"].OwnerID)
	if len(list) != 2 {
		t.Fatalf("running %+v", list)
	}
	var otherID string
	var work string
	for _, in := range list {
		switch in.MuxSession {
		case "work":
			work = in.ID
		case "other":
			otherID = in.ID
		}
	}
	all := h.tabs()
	names := map[string]string{}
	for _, tb := range all {
		names[tb.Name] = tb.SessionID
	}
	if len(all) != 2 || names["work"] != work || work != byName["work"].SessionID || names["other"] != otherID || otherID != byName["other"].SessionID || names["nothere"] != "" {
		t.Fatalf("records %+v (work running as %s, want %s; other running as %s, want %s)", all, work, byName["work"].SessionID, otherID, byName["other"].SessionID)
	}
	for _, tb := range all {
		if tb.Name == "work" && (tb.IdleSince == 0 || tb.IdleSince != byName["work"].IdleSince) {
			t.Errorf("the new record's unattended time %d, the old %d", tb.IdleSince, byName["work"].IdleSince)
		}
	}
	sess, _ := h.terms.Get(byName["work"].OwnerID, work)
	if snap := sess.Snapshot(); snap.Cols != 132 || snap.Rows != 40 || snap.IdleSince.Unix() != byName["work"].IdleSince {
		t.Errorf("size or unattended time not kept: %+v, recorded %+v", snap, byName["work"])
	}
	// Attached only: no command that makes a session or a shell. The shared
	// login-PATH prefix reads $SHELL to resolve PATH; that is not a shell
	// session, so it is cut off before checking.
	for _, c := range srv.Commands()[execsBefore:] {
		body := c
		if i := strings.LastIndex(body, "__CORRAL_PATH_END_"); i >= 0 {
			if j := strings.Index(body[i:], "\nfi\n"); j >= 0 {
				body = body[i+j:]
			}
		}
		if strings.Contains(body, "new-session") || strings.Contains(body, "SHELL") {
			t.Errorf("ran %s", c)
		}
	}
}

// Too old, or its user signed out everywhere: not opened again.
func TestRestoreSkipsStaleAndSignedOut(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "work"}}), 201, "work")
	h.restart()
	tb := h.tabs()[0]
	old := time.Now().Add(-2 * time.Hour).Unix()
	if err := h.store.KeepTabs(context.Background(), []store.TabState{{SessionID: tb.SessionID, OwnerID: tb.OwnerID, AliveAt: old, IdleSince: old, Cols: 80, Rows: 24}}); err != nil {
		t.Fatal(err)
	}
	h.restoreNow(h.kept())
	if got := h.restored()["work"]; got != "skipped:stale" || len(h.tabs()) != 0 || len(h.terms.List(tb.OwnerID)) != 0 {
		t.Fatalf("stale: %q, records %d", got, len(h.tabs()))
	}

	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "other"}}), 201, "other")
	// (The logins outlived as the new gateway counts them: none valid.)
	time.Sleep(1100 * time.Millisecond)
	h.cfg.LoginIdleTimeout = time.Millisecond
	h.restart()
	h.restoreNow(h.kept())
	if got := h.restored()["other"]; got != "skipped:no_login" || len(h.tabs()) != 0 || len(h.terms.List(tb.OwnerID)) != 0 {
		t.Fatalf("signed out: %q, records %d", got, len(h.tabs()))
	}
}

// herdr: the default session opened again as herdr's default (not one
// named "default"), a named one by its name; one stopped since, not.
func TestRestoreHerdr(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	list := `{"sessions":[{"name":"default","default":true,"running":true},{"name":"work","default":false,"running":true},{"name":"gone","default":false,"running":false}]}`
	srv, id := pickerHost(t, h, admin, false, "password", list)
	for _, name := range []string{"", "work", "gone"} {
		mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "herdr", "name": name}}), 201, "herdr "+name)
	}
	if all := h.tabs(); len(all) != 3 {
		t.Fatalf("records %+v", all)
	}
	beforeByName := map[string]string{}
	for _, tb := range h.tabs() {
		beforeByName[tb.Name] = tb.SessionID
	}
	h.restart()
	before := len(srv.Commands())
	h.restoreNow(h.kept())
	got := h.restored()
	if got["default"] != "restored" || got["work"] != "restored" || got["gone"] != "skipped:not_running" {
		t.Fatalf("outcomes %v", got)
	}
	var attach []string
	for _, c := range srv.Commands()[before:] {
		if strings.Contains(c, "exit 127") {
			attach = append(attach, c)
		}
	}
	if len(attach) != 2 || !slices.ContainsFunc(attach, func(c string) bool { return strings.HasSuffix(c, " corral ''") }) ||
		!slices.ContainsFunc(attach, func(c string) bool { return strings.HasSuffix(c, " corral 'work'") }) {
		t.Errorf("attached with %q", attach)
	}
	all := h.tabs()
	if len(all) != 2 {
		t.Errorf("records after %+v", all)
	}
	for _, tb := range all {
		if tb.HerdrDefault != (tb.Name == "default") {
			t.Errorf("default as recorded? %+v", tb)
		}
		if tb.SessionID != beforeByName[tb.Name] {
			t.Errorf("herdr %q session id changed on restore: got %q, want %q", tb.Name, tb.SessionID, beforeByName[tb.Name])
		}
	}
}

// Over the user's terminals: the rest kept, for later (Reserve counts
// what is pending: it may be only for now).
func TestRestoreQuotaKeeps(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	for _, name := range []string{"work", "other"} {
		mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": name}}), 201, name)
	}
	h.cfg.MaxSessionsPerUser = 1
	h.restart()
	h.restoreNow(h.kept())
	got := h.restored()
	if !(got["work"] == "restored" && got["other"] == "cancelled:quota" || got["other"] == "restored" && got["work"] == "cancelled:quota") {
		t.Fatalf("outcomes %v", got)
	}
	if all := h.tabs(); len(all) != 2 {
		t.Errorf("records %+v", all)
	}
}

// The gateway stopping while an open asks the host (here, the names of its
// tmux sessions for a new one): restarting, not the host failing.
func TestOpenCancelledByStop(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv := h.sshServer(t.TempDir())
	asked, block := make(chan struct{}), make(chan struct{})
	defer close(block)
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if !strings.Contains(cmd, "list-sessions") {
			return nil
		}
		return func(ch ssh.Channel) {
			close(asked)
			<-block
		}
	})
	r := admin.do("POST", "/api/hosts", map[string]any{"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port, "username": "alice", "auth": "password", "password": "alice-pass"})
	mustStatus(t, r, 201, "host")
	id := r.json()["id"].(float64)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		<-asked
		h.srv.BeginShutdown(ctx)
	}()
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux_new"}})
	if r.Status != 503 || r.code() != "restarting" {
		t.Fatalf("open cancelled by the stop: %d %s", r.Status, r.Body)
	}
	if len(h.tabs()) != 0 {
		t.Errorf("kept %+v", h.tabs())
	}
}

// When the startup probe encounters sshx.ErrBusy (transient session channel
// pressure), restore must keep the persisted tab record (cancelled:busy) rather
// than deleting it as failed:probe; and at the minimum valid config cap (4),
// restore succeeds on an empty connection.
func TestRestoreBusyKeepsRecordAndMinCapRestores(t *testing.T) {
	oldCap := sshx.GetMaxSessionChannels()
	t.Cleanup(func() { sshx.SetMaxSessionChannelsForTest(oldCap) })

	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{
		"host_id": id,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	}), 201, "tmux work")
	h.restart()

	// Force muxRunning's background probe to hit sshx.ErrBusy (cap < 1+1+2).
	sshx.SetMaxSessionChannelsForTest(3)
	h.restoreNow(h.kept())
	if got := h.restored()["work"]; got != "cancelled:busy" {
		t.Fatalf("outcome on ErrBusy probe = %q, want cancelled:busy", got)
	}
	all := h.tabs()
	if len(all) != 1 || all[0].Name != "work" {
		t.Fatalf("persisted tab record was deleted on ErrBusy: %+v", all)
	}
	ownerID := all[0].OwnerID
	if running := h.terms.List(ownerID); len(running) != 0 {
		t.Fatalf("expected 0 running sessions after ErrBusy, got %+v", running)
	}

	// At the minimum valid CORRAL_SSH_MAX_SESSIONS (4), the kept record restores cleanly.
	sshx.SetMaxSessionChannels(sshx.MinMaxSessionChannels)
	h.restoreNow(h.kept())
	running := h.terms.List(ownerID)
	if len(running) != 1 || running[0].MuxSession != "work" {
		t.Fatalf("expected work restored at min cap (%d), running=%+v", sshx.MinMaxSessionChannels, running)
	}
	// Check the newest session.restore audit entry (ListAudit returns newest first).
	entries, err := h.store.ListAudit(context.Background(), storeAuditQuery())
	if err != nil {
		t.Fatal(err)
	}
	newestOutcome := ""
	for _, a := range entries {
		if a.Action == "session.restore" {
			var d struct{ Name, Outcome string }
			_ = json.Unmarshal(a.Detail, &d)
			if d.Name == "work" {
				newestOutcome = d.Outcome
				break
			}
		}
	}
	if newestOutcome != "restored" {
		t.Fatalf("newest restore outcome at min cap (%d) = %q, want restored", sshx.MinMaxSessionChannels, newestOutcome)
	}
	if after := h.tabs(); len(after) != 1 || after[0].SessionID != running[0].ID {
		t.Fatalf("records after restore at min cap: %+v (running %s)", after, running[0].ID)
	}
}

// Restoring a record whose persisted session_id is malformed (not a 32-hex
// random ID) or already occupied in term.Manager allocates a fresh random ID
// instead of reusing the colliding/invalid one.
func TestRestoreRegeneratesSessionIDOnInvalidOrConflict(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": id,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "tmux work")
	origTab := h.tabs()[0]
	h.restart()

	// Replace stored session_id with a non-random/short value: restore must mint a fresh 32-hex ID.
	badTab := *origTab
	badTab.SessionID = "short-non-random"
	if err := h.store.ReplaceTab(context.Background(), origTab.SessionID, &badTab, h.srv.auth.LoginRule(), func(*store.Host) bool { return true }); err != nil {
		t.Fatalf("ReplaceTab bad id: %v", err)
	}
	h.restoreNow(h.kept())
	if got := h.restored()["work"]; got != "restored" {
		t.Fatalf("restore bad id outcome = %q, want restored", got)
	}
	afterBad := h.tabs()
	if len(afterBad) != 1 || afterBad[0].SessionID == badTab.SessionID || len(afterBad[0].SessionID) != 32 {
		t.Fatalf("expected fresh 32-hex ID on invalid stored ID, got %+v", afterBad)
	}

	// Simulate an ID conflict: another user's open session already holds the
	// same ID in term.Manager, so restore must NOT reuse or overwrite it.
	validID := afterBad[0].SessionID
	h.restart()
	bob := h.member(admin, "bob")
	_, bobHostID := pickerHost(t, h, bob, true, "password")
	bobOpen := bob.do("POST", "/api/sessions", map[string]any{
		"host_id": bobHostID,
		"open":    map[string]any{"kind": "shell"},
	})
	mustStatus(t, bobOpen, 201, "bob shell")
	bobSessID := bobOpen.json()["id"].(string)

	// Point admin's persisted open_tab to bob's live session ID to force a manager collision.
	conflictTab := *afterBad[0]
	conflictTab.SessionID = bobSessID
	if err := h.store.ReplaceTab(context.Background(), validID, &conflictTab, h.srv.auth.LoginRule(), func(*store.Host) bool { return true }); err != nil {
		t.Fatalf("ReplaceTab conflict id: %v", err)
	}
	h.restoreNow(h.kept())
	adminRunning := h.terms.List(origTab.OwnerID)
	if len(adminRunning) != 1 {
		t.Fatalf("expected 1 restored admin session, got %+v", adminRunning)
	}
	if adminRunning[0].ID == bobSessID || len(adminRunning[0].ID) != 32 {
		t.Fatalf("expected fresh 32-hex ID on conflict with %q, got %q", bobSessID, adminRunning[0].ID)
	}
	// Bob's session must remain untouched under bobSessID.
	bobUID := int64(bob.do("GET", "/api/me", nil).json()["id"].(float64))
	if _, err := h.terms.Get(bobUID, bobSessID); err != nil {
		t.Fatalf("bob session %q clobbered by conflict restore: %v", bobSessID, err)
	}
}

// P2-3: When a browser client reconnects and reopens a tmux/herdr session
// after a gateway restart before StartRestore gets to it, the session must
// still inherit the persisted SessionID so old /t/<id> links, notification
// deep links, and approval_receipts remain attached to the same session.
func TestBrowserTakeoverBeforeRestorePreservesSessionIDAndReceipts(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": id,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "initial tmux work")
	origID := r.json()["id"].(string)
	ownerID := h.tabs()[0].OwnerID

	// Record an approval receipt tied to origID before restart.
	if _, _, err := h.store.CreateApprovalReceipt(context.Background(), store.ApprovalReceipt{
		SessionID:      origID,
		OwnerID:        ownerID,
		HostID:         int64(id),
		Pane:           "%0",
		AgentSession:   "agent-sid-p23",
		InstanceID:     "inst-p23",
		ToolName:       "Bash",
		ChoiceKey:      "1",
		ChoiceLabel:    "Allowed",
		UserID:         ownerID,
		Username:       "admin",
		EvidenceSource: store.ReceiptEvidenceLogResult,
		Verdict:        store.ReceiptVerdictAllowed,
		ActorSource:    store.ReceiptActorWebKey,
	}); err != nil {
		t.Fatalf("CreateApprovalReceipt: %v", err)
	}

	h.restart()
	h.srv.approvalReceiptsEnabled = true
	kept := h.kept()

	// Browser beats StartRestore by calling POST /api/sessions for the same tmux session.
	reopen := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": id,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, reopen, 201, "browser takeover before restore")
	gotID := reopen.json()["id"].(string)
	if gotID != origID {
		t.Fatalf("browser takeover minted new session ID %q, want preserved %q", gotID, origID)
	}

	h.restoreNow(kept)

	// Approval receipts queried against the session must still be present.
	rc := admin.do("GET", "/api/sessions/"+gotID+"/approval-receipts?pane=%250&agent_session=agent-sid-p23", nil)
	mustStatus(t, rc, 200, "list approval receipts")
	rawList, _ := rc.json()["receipts"].([]any)
	if len(rawList) != 1 {
		t.Fatalf("approval receipts after browser takeover = %+v, want 1", rawList)
	}
}

// statefulTmuxHost creates a test SSH host with a fake tmux binary whose
// reported session_id, server_pid, socket_path, and attach banner can be
// switched via state files between gateway restarts.
func statefulTmuxHost(t *testing.T, h *harness, admin *client) (hostID float64, setState func(sid, pid, sock, banner string)) {
	t.Helper()
	home := t.TempDir()
	stateFile := filepath.Join(home, "tmux-state.env")
	setState = func(sid, pid, sock, banner string) {
		body := fmt.Sprintf("SID='%s'\nPID='%s'\nSOCK='%s'\nBANNER='%s'\n", sid, pid, sock, banner)
		if err := os.WriteFile(stateFile, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setState("$0", "1001", "/tmp/tmux-stateful/default", "GEN1-HELLO-WORLD")

	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
. "` + stateFile + `"
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      case "$*" in
        *session_windows*)
          printf '%s\0371\0371\037%s\037%s\037work\n' "$SID" "$PID" "$SOCK" ;;
        *)
          printf '%s\037work\n' "$SID" ;;
      esac
      exit 0
      ;;
    display-message)
      for b in "$@"; do
        case "$b" in
          *'#{session_id}'*'#{pid}'*'#{socket_path}'*) printf '%s\037%s\037%s\n' "$SID" "$PID" "$SOCK"; exit 0 ;;
          *'#{session_id}'*) printf '%s\n' "$SID"; exit 0 ;;
          *'#{pid}'*) printf '%s %s\n' "$PID" "$SOCK"; exit 0 ;;
          *'#{session_name}'*) printf 'work\n'; exit 0 ;;
        esac
      done
      exit 0
      ;;
    attach-session|new-session)
      printf '%s\n' "$BANNER"
      while IFS= read -r _line; do :; done
      exit 0
      ;;
  esac
done
printf '%s\0371\0371\037%s\037%s\037work\n' "$SID" "$PID" "$SOCK"
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sys := filepath.Join(t.TempDir(), "sys")
	if err := os.MkdirAll(sys, 0o755); err != nil {
		t.Fatal(err)
	}
	if sh, err := exec.LookPath("sh"); err == nil {
		_ = os.Symlink(sh, filepath.Join(sys, "sh"))
	}
	srv := h.sshServer(home)
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "list-sessions") || strings.Contains(cmd, "display-message") || strings.Contains(cmd, "attach-session")
	}, "PATH="+sys, "SHELL=/nonexistent/shell"))
	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "stateful-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "stateful host")
	return r.json()["id"].(float64), setState
}

func dialTerminalWSWithQuery(t *testing.T, h *harness, c *client, sid, rawQuery string) *websocket.Conn {
	t.Helper()
	wsURL := strings.Replace(h.ts.URL, "http://", "ws://", 1) + "/api/sessions/" + sid + "/ws"
	if rawQuery != "" {
		wsURL += "?" + rawQuery
	}
	hdr := http.Header{
		"Cookie": []string{h.srv.cookieName() + "=" + c.cookie},
		"Origin": []string{h.cfg.Origin()},
	}
	conn, _, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("dial terminal ws (%s): %v", rawQuery, err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn
}

// P2-4: After a gateway restart/crash that preserves SessionID, the restored
// session's ring buffer starts at offset 0. A client reconnecting with a stale
// offset from before the restart (with an old epoch or no epoch) MUST receive
// reset=true and the full new buffer rather than resuming mid-stream.
func TestSocketResumeEpochMismatchForcesReset(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hostID, setState := statefulTmuxHost(t, h, admin)

	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)

	// Connect before restart and read hello + initial output to obtain epoch1 & offset.
	ws1 := dialTerminalWSWithQuery(t, h, admin, sid, "")
	hello1 := readJSONUntil(t, ws1, 3*time.Second, func(m map[string]any) bool { return m["t"] == "hello" })
	epoch1, _ := hello1["epoch"].(string)
	if epoch1 == "" {
		t.Fatalf("hello before restart missing non-empty epoch: %+v", hello1)
	}
	_ = ws1.CloseNow()

	// Wait until the session has produced the Gen1 banner so its offset > 0.
	ownerID := h.tabs()[0].OwnerID
	waitBuf := func(minBytes uint64) {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if sess, err := h.terms.Get(ownerID, sid); err == nil {
				if sub, backlog, start, _, _, aerr := sess.Attach(0, false); aerr == nil {
					sess.Detach(sub)
					if start+uint64(len(backlog)) >= minBytes {
						return
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("session %s buffer never reached %d bytes", sid, minBytes)
	}
	waitBuf(10)

	// Restart gateway with a longer Gen2 banner so old offset (10) <= new total (>24).
	setState("$0", "1001", "/tmp/tmux-stateful/default", "GEN2-FRESH-OUTPUT-LONGER-LINE")
	h.restart()
	h.restoreNow(h.kept())
	waitBuf(20)

	// Reconnect with the stale pre-restart offset and stale epoch1: must force reset=true and new epoch.
	ws2 := dialTerminalWSWithQuery(t, h, admin, sid, fmt.Sprintf("offset=10&epoch=%s", epoch1))
	hello2 := readJSONUntil(t, ws2, 3*time.Second, func(m map[string]any) bool { return m["t"] == "hello" })
	epoch2, _ := hello2["epoch"].(string)
	reset2, _ := hello2["reset"].(bool)
	if !reset2 || epoch2 == "" || epoch2 == epoch1 {
		t.Fatalf("reconnect with stale epoch got hello=%+v, want reset=true and new epoch != %q", hello2, epoch1)
	}
	_ = ws2.CloseNow()

	// Reconnect with stale offset and NO epoch (e.g. legacy client): must also force reset=true.
	ws3 := dialTerminalWSWithQuery(t, h, admin, sid, "offset=10")
	hello3 := readJSONUntil(t, ws3, 3*time.Second, func(m map[string]any) bool { return m["t"] == "hello" })
	reset3, _ := hello3["reset"].(bool)
	if !reset3 {
		t.Fatalf("reconnect with offset=10 and missing epoch got hello=%+v, want reset=true", hello3)
	}
	_ = ws3.CloseNow()

	// Reconnect with matching epoch2 and valid offset=10: incremental resume succeeds (reset=false).
	ws4 := dialTerminalWSWithQuery(t, h, admin, sid, fmt.Sprintf("offset=10&epoch=%s", epoch2))
	hello4 := readJSONUntil(t, ws4, 3*time.Second, func(m map[string]any) bool { return m["t"] == "hello" })
	reset4, _ := hello4["reset"].(bool)
	if reset4 {
		t.Fatalf("reconnect with matching epoch=%q and offset=10 got reset=true, want false: %+v", epoch2, hello4)
	}
}

// P2-6: If a remote tmux session was destroyed and recreated under the same
// name while the gateway was down (different tmux #{session_id} or restarted
// tmux server PID), restoring it must NOT inherit the old Corral SessionID.
func TestRestoreRecreatedRemoteSessionGetsNewID(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hostID, setState := statefulTmuxHost(t, h, admin)

	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux work")
	origID := r.json()["id"].(string)

	// Wait briefly for tmux attach/identity binding to persist remote_id / remote_server.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tabs := h.tabs()
		if len(tabs) == 1 && tabs[0].SessionID == origID {
			if sess, err := h.terms.Get(tabs[0].OwnerID, origID); err == nil && sess.CurrentTmuxSessionID() == "$0" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Simulate remote tmux session "work" being killed and recreated as "$9" while gateway is down.
	h.restart()
	setState("$9", "1001", "/tmp/tmux-stateful/default", "RECREATED-WORK")
	h.restoreNow(h.kept())

	if got := h.restored()["work"]; got != "restored" {
		t.Fatalf("restore outcome for recreated work = %q, want restored", got)
	}
	after := h.tabs()
	if len(after) != 1 {
		t.Fatalf("tabs after restore = %+v, want 1", after)
	}
	if after[0].SessionID == origID {
		t.Fatalf("recreated remote tmux session ($0 -> $9) erroneously inherited old Corral SessionID %q", origID)
	}

	// Now verify restarted tmux server (same $9, server PID 1001 -> 2002) also mints a new Corral SessionID.
	recreatedID := after[0].SessionID
	h.restart()
	setState("$9", "2002", "/tmp/tmux-stateful/default", "RESTARTED-SERVER")
	h.restoreNow(h.kept())
	afterSrv := h.tabs()
	if len(afterSrv) != 1 || afterSrv[0].SessionID == recreatedID {
		t.Fatalf("restarted tmux server (pid 1001 -> 2002) erroneously inherited Corral SessionID %q: %+v", recreatedID, afterSrv)
	}
}

// P2-2 (backend): GET /api/sessions must return X-Corral-Instance matching the
// running gateway instance so TerminalTabs detects a deploy even when every
// session restored under its preserved SessionID before the next poll.
func TestListSessionsReturnsInstanceHeader(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	getSessionsInst := func() string {
		req, err := http.NewRequest("GET", h.ts.URL+"/api/sessions", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", h.srv.cookieName()+"="+admin.cookie)
		res, err := h.ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("GET /api/sessions status = %d, want 200", res.StatusCode)
		}
		return res.Header.Get("X-Corral-Instance")
	}
	boot1 := admin.do("GET", "/api/bootstrap", nil).json()["instance"].(string)
	if got := getSessionsInst(); got == "" || got != boot1 {
		t.Fatalf("GET /api/sessions X-Corral-Instance = %q, want %q", got, boot1)
	}
	// Simulate a new gateway process instance value (package var instance is per-process).
	prevInst := instance
	t.Cleanup(func() { instance = prevInst })
	instance = "restarted-instance-2"
	boot2 := admin.do("GET", "/api/bootstrap", nil).json()["instance"].(string)
	if got := getSessionsInst(); got == "" || got != boot2 || got == boot1 {
		t.Fatalf("after restart X-Corral-Instance = %q, want %q (different from %q)", got, boot2, boot1)
	}
}

// P2-4: If a browser already restored a persisted session and that session
// entered StateReconnecting before StartRestore reaches the same record,
// restoreOne must recognize the active StateReconnecting session and NOT
// spawn a duplicate terminal under a second ID.
func TestRestoreSkipsSessionCurrentlyReconnecting(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": id,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "initial tmux work")
	origID := r.json()["id"].(string)
	ownerID := h.tabs()[0].OwnerID

	h.restart()
	kept := h.kept()

	// Browser takes over before StartRestore runs, preserving origID.
	reopen := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": id,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, reopen, 201, "browser takeover")
	sess, err := h.terms.Get(ownerID, origID)
	if err != nil {
		t.Fatalf("terms.Get(%q): %v", origID, err)
	}
	if !sess.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Minute).Unix()) {
		t.Fatalf("EnterReconnecting returned false")
	}

	// Now StartRestore runs while origID is in StateReconnecting.
	h.restoreNow(kept)

	list := h.terms.List(ownerID)
	if len(list) != 1 || list[0].ID != origID {
		t.Fatalf("expected single active session %q while reconnecting, got %+v", origID, list)
	}
}

// P2-5: A pre-0055 open_tabs row with empty remote_id/remote_server cannot prove
// the remote session was not destroyed and recreated during upgrade, so when
// the remote mux reports an instance identity, restore must mint a fresh ID
// (and persist the probed remote identity on the new row).
func TestRestoreLegacyEmptyRemoteIdentityMintsNewID(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hostID, setState := statefulTmuxHost(t, h, admin)

	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux work")
	origTab := h.tabs()[0]
	h.restart()

	// Replace with an empty-remote-identity row (simulating a pre-0055 DB upgrade).
	legacyTab := *origTab
	legacyTab.RemoteID = ""
	legacyTab.RemoteServer = ""
	if err := h.store.ReplaceTab(context.Background(), origTab.SessionID, &legacyTab, h.srv.auth.LoginRule(), func(*store.Host) bool { return true }); err != nil {
		t.Fatalf("ReplaceTab legacy: %v", err)
	}

	// Remote session was recreated during upgrade ($0 -> $9).
	setState("$9", "1001", "/tmp/tmux-stateful/default", "UPGRADE-RECREATED")
	h.restoreNow(h.kept())

	after := h.tabs()
	if len(after) != 1 {
		t.Fatalf("tabs after legacy restore = %+v, want 1", after)
	}
	if after[0].SessionID == origTab.SessionID {
		t.Fatalf("legacy empty-identity row erroneously inherited old SessionID %q across upgrade", origTab.SessionID)
	}
	if after[0].RemoteID != "$9" || after[0].RemoteServer == "" {
		t.Fatalf("restored row missing persisted remote identity: %+v", after[0])
	}
}

// P2-6: Browser takeover before StartRestore must respect DetachTimeout just
// like StartRestore: if the persisted tab's IdleSince exceeded DetachTimeout,
// reopening must mint a fresh SessionID rather than inheriting the expired one.
func TestBrowserTakeoverRespectsDetachTimeout(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": id,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "initial tmux work")
	origTab := h.tabs()[0]

	h.restart()
	// AliveAt stays fresh (within 1h restoreFresh), but IdleSince is older than DetachTimeout.
	expiredIdle := time.Now().Add(-h.srv.sysSettings.DetachTimeout() - 5*time.Minute).Unix()
	if err := h.store.KeepTabs(context.Background(), []store.TabState{{
		SessionID:    origTab.SessionID,
		OwnerID:      origTab.OwnerID,
		AliveAt:      time.Now().Unix(),
		IdleSince:    expiredIdle,
		Cols:         80,
		Rows:         24,
		RemoteID:     origTab.RemoteID,
		RemoteServer: origTab.RemoteServer,
	}}); err != nil {
		t.Fatalf("KeepTabs expired idle: %v", err)
	}

	reopen := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": id,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, reopen, 201, "reopen after idle timeout")
	gotID := reopen.json()["id"].(string)
	if gotID == origTab.SessionID {
		t.Fatalf("browser takeover inherited idle-expired SessionID %q (should mint fresh ID)", origTab.SessionID)
	}
}

// P2-10: Opening an existing tmux session with only session_id (omitting name)
// before StartRestore must resolve the tmux session name, preserve the persisted
// SessionID, and avoid leaving an empty-name open_tabs row.
func TestBrowserTakeoverByTmuxSessionIDOnlyPreservesSessionID(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": id,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "initial tmux work")
	origID := r.json()["id"].(string)

	h.restart()
	kept := h.kept()

	// Reopen with ONLY session_id="$0" and empty name.
	reopen := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": id,
		"open":    map[string]any{"kind": "tmux", "session_id": "$0"},
	})
	mustStatus(t, reopen, 201, "browser takeover by tmux session_id only")
	if gotID := reopen.json()["id"].(string); gotID != origID {
		t.Fatalf("session_id-only open minted %q, want preserved %q", gotID, origID)
	}
	if gotMux := reopen.json()["mux_session"].(string); gotMux != "work" {
		t.Fatalf("session_id-only open mux_session = %q, want %q", gotMux, "work")
	}
	h.restoreNow(kept)
	tabs := h.tabs()
	if len(tabs) != 1 || tabs[0].SessionID != origID || tabs[0].Name != "work" {
		t.Fatalf("tabs after session_id-only takeover = %+v, want single work tab %q", tabs, origID)
	}
}
