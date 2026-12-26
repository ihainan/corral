package web

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func seedObservedHerdrSession(h *harness, uid, hostID int64, hostName, sourceLabel string, sum herdrSummary) *term.Session {
	idTuple := term.ObservedIdentity{
		HostID:      hostID,
		MuxKind:     store.PersistHerdr,
		SocketPath:  "/run/herdr/" + sourceLabel + ".sock",
		ServerID:    "srv-" + sourceLabel,
		SessionID:   sourceLabel,
		SessionName: sourceLabel,
	}
	obs := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID:         uid,
		HostID:          hostID,
		HostName:        hostName,
		Persistence:     store.PersistHerdr,
		MuxSession:      sourceLabel,
		HerdrSession:    sourceLabel,
		HerdrSocketPath: idTuple.SocketPath,
		SourceLabel:     sourceLabel,
		IdentityTuple:   idTuple,
	})
	raw, _ := json.Marshal(sum)
	obs.PublishMeta(raw)

	h.srv.observer.mu.Lock()
	h.srv.observer.bySessID[obs.ID] = obs
	h.srv.observer.sessOwner[obs.ID] = uid
	h.srv.observer.mu.Unlock()
	return obs
}

func readWSInboxEvent(t *testing.T, ws *websocket.Conn, wantReason string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Until(deadline))
		_, raw, err := ws.Read(ctx)
		cancel()
		if err != nil {
			t.Fatalf("waiting for inbox_state_changed(%s): %v", wantReason, err)
		}
		var ev struct {
			T      string `json:"t"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(raw, &ev) == nil && ev.T == "inbox_state_changed" {
			if wantReason == "" || ev.Reason == wantReason {
				return
			}
		}
	}
	t.Fatalf("timed out waiting for inbox_state_changed(%s)", wantReason)
}

func TestInboxSnoozeRejectsBlockedParentAndChildBlockedAndAutoWakes(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)

	kr := alice.do("POST", "/api/credentials", map[string]any{"name": "inbox-k1", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	credID := int64(kr.json()["id"].(float64))

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "dev-inbox", "address": "127.0.0.1", "port": 2222, "username": "alice", "auth": "key", "credential_id": credID,
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	// Seed observed herdr session with:
	// - p-run: healthy running parent (can be snoozed!)
	// - p-blocked: parent directly in StatusBlocked (must be rejected with 409 cannot_snooze_blocked!)
	// - p-parent-child-blocked: running parent whose child Worker p-child is StatusBlocked (must ALSO be rejected with 409!)
	obs := seedObservedHerdrSession(h, uid, hostID, "dev-inbox", "herdr:default", herdrSummary{
		T:       "herdr",
		Session: "default",
		Workspaces: []herdrWorkspace{
			{
				ID: "w1", Label: "app", Number: 1,
				Agents: []herdrAgent{
					{PaneID: "p-run", Agent: "claude", Status: herdr.StatusWorking, Session: "s-run"},
					{PaneID: "p-blocked", Agent: "claude", Status: herdr.StatusBlocked, Session: "s-blocked"},
					{PaneID: "p-parent-cb", Agent: "claude", Status: herdr.StatusWorking, Session: "s-parent-cb"},
					{PaneID: "p-child-b", Agent: "claude", Status: herdr.StatusBlocked, Session: "s-child-b", ParentPane: "p-parent-cb"},
				},
			},
		},
	})

	ws, _, err := dialEventsWS(t, h, alice, h.ts.URL)
	if err != nil {
		t.Fatalf("dial /api/events/ws: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	// 1. Snoozing healthy running parent p-run succeeds and broadcasts inbox_state_changed.
	resOK := alice.do("POST", "/api/inbox/snooze", map[string]any{
		"host_id": hostID, "server": "herdr:default", "pane": "p-run", "session": "s-run", "duration_ms": 7200000,
	})
	mustStatus(t, resOK, http.StatusOK, "snooze running parent")
	if int64(resOK.json()["snoozed_until"].(float64)) <= time.Now().UnixMilli() {
		t.Fatalf("expected future snoozed_until, got %s", resOK.Body)
	}
	readWSInboxEvent(t, ws, "snooze")

	// Verify GET /api/inbox/state returns the persisted snooze.
	stRes := alice.do("GET", "/api/inbox/state", nil)
	mustStatus(t, stRes, http.StatusOK, "GET /api/inbox/state")
	var stBody struct {
		States []store.InboxSeenState `json:"states"`
	}
	if err := json.Unmarshal([]byte(stRes.Body), &stBody); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	foundRun := false
	for _, st := range stBody.States {
		if st.Pane == "p-run" && st.SnoozedUntil > time.Now().UnixMilli() {
			foundRun = true
		}
	}
	if !foundRun {
		t.Fatalf("expected p-run snoozed in GET /api/inbox/state, got %+v", stBody.States)
	}

	// 2. Snoozing directly blocked parent p-blocked returns 409 cannot_snooze_blocked.
	resBlocked := alice.do("POST", "/api/inbox/snooze", map[string]any{
		"host_id": hostID, "server": "herdr:default", "pane": "p-blocked", "session": "s-blocked", "duration_ms": 7200000,
	})
	mustStatus(t, resBlocked, http.StatusConflict, "reject blocked parent snooze")
	if resBlocked.code() != "cannot_snooze_blocked" {
		t.Fatalf("expected cannot_snooze_blocked, got %q (%s)", resBlocked.code(), resBlocked.Body)
	}

	// 3. Snoozing parent whose child Worker is blocked ALSO returns 409 cannot_snooze_blocked.
	resChildBlocked := alice.do("POST", "/api/inbox/snooze", map[string]any{
		"host_id": hostID, "server": "herdr:default", "pane": "p-parent-cb", "session": "s-parent-cb", "duration_ms": 7200000,
	})
	mustStatus(t, resChildBlocked, http.StatusConflict, "reject child-blocked parent snooze")
	if resChildBlocked.code() != "cannot_snooze_blocked" {
		t.Fatalf("expected cannot_snooze_blocked for child-blocked parent, got %q (%s)", resChildBlocked.code(), resChildBlocked.Body)
	}

	// 4. Auto-wake: when snoozed p-run (or a child Worker of p-run) transitions to StatusBlocked,
	//    autoWakeSnoozedIfHardAsk clears snoozed_until=0 in SQLite and broadcasts auto_wake.
	nextSum := herdrSummary{
		T:       "herdr",
		Session: "default",
		Workspaces: []herdrWorkspace{
			{
				ID: "w1", Label: "app", Number: 1,
				Agents: []herdrAgent{
					{PaneID: "p-run", Agent: "claude", Status: herdr.StatusWorking, Session: "s-run"},
					{PaneID: "p-run-child", Agent: "claude", Status: herdr.StatusBlocked, Session: "s-run-c", ParentPane: "p-run"},
				},
			},
		},
	}
	raw, _ := json.Marshal(nextSum)
	obs.PublishMeta(raw)
	h.srv.autoWakeSnoozedIfHardAsk(uid, hostID, "herdr:default", nextSum.Workspaces)
	readWSInboxEvent(t, ws, "auto_wake")

	stRes2 := alice.do("GET", "/api/inbox/state", nil)
	mustStatus(t, stRes2, http.StatusOK, "GET /api/inbox/state after auto-wake")
	var stBody2 struct {
		States []store.InboxSeenState `json:"states"`
	}
	_ = json.Unmarshal([]byte(stRes2.Body), &stBody2)
	for _, st := range stBody2.States {
		if st.Pane == "p-run" && st.SnoozedUntil != 0 {
			t.Fatalf("expected p-run snoozed_until == 0 after child-triggered auto-wake, got %+v", st)
		}
	}
}

func TestInboxMarkOutcomesReadPreservesAsksAndBroadcastsWS(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)

	kr := alice.do("POST", "/api/credentials", map[string]any{"name": "inbox-k2", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	credID := int64(kr.json()["id"].(float64))

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "dev-outcomes", "address": "127.0.0.1", "port": 2222, "username": "alice", "auth": "key", "credential_id": credID,
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	seedObservedHerdrSession(h, uid, hostID, "dev-outcomes", "herdr:default", herdrSummary{
		T:       "herdr",
		Session: "default",
		Workspaces: []herdrWorkspace{
			{
				ID: "w1", Label: "repo", Number: 1,
				Agents: []herdrAgent{
					{PaneID: "p-done-1", Agent: "claude", Status: herdr.StatusDone, Session: "s-d1", Mark: "term1#10"},
					{PaneID: "p-ask-1", Agent: "claude", Status: herdr.StatusBlocked, Session: "s-a1", Mark: "term2#20"},
				},
			},
		},
	})

	ws, _, err := dialEventsWS(t, h, alice, h.ts.URL)
	if err != nil {
		t.Fatalf("dial /api/events/ws: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	// Send both an outcome item and a blocked ask item to mark-outcomes-read:
	// Server MUST archive p-done-1 via read_cursor while skipping p-ask-1!
	resp := alice.do("POST", "/api/inbox/mark-outcomes-read", map[string]any{
		"items": []map[string]any{
			{"host_id": hostID, "server": "herdr:default", "pane": "p-done-1", "session": "s-d1", "mark": "term1#10", "read_cursor": "s-d1:term1#10"},
			{"host_id": hostID, "server": "herdr:default", "pane": "p-ask-1", "session": "s-a1", "mark": "term2#20", "read_cursor": "s-a1:term2#20"},
		},
	})
	mustStatus(t, resp, http.StatusOK, "POST /api/inbox/mark-outcomes-read")
	var body struct {
		Marked         int                    `json:"marked"`
		SkippedBlocked []string               `json:"skipped_blocked"`
		States         []store.InboxSeenState `json:"states"`
	}
	if err := json.Unmarshal([]byte(resp.Body), &body); err != nil {
		t.Fatalf("unmarshal mark-outcomes-read: %v", err)
	}
	if body.Marked != 1 {
		t.Fatalf("expected marked=1, got %d (%s)", body.Marked, resp.Body)
	}
	if len(body.SkippedBlocked) != 1 || body.SkippedBlocked[0] != "p-ask-1" {
		t.Fatalf("expected skipped_blocked=[p-ask-1], got %+v", body.SkippedBlocked)
	}
	readWSInboxEvent(t, ws, "mark_outcomes_read")

	// Confirm read_cursor persisted for p-done-1 and absent for p-ask-1.
	byPane := map[string]store.InboxSeenState{}
	for _, st := range body.States {
		byPane[st.Pane] = st
	}
	if byPane["p-done-1"].ReadCursor != "s-d1:term1#10" || byPane["p-done-1"].Unread {
		t.Fatalf("p-done-1 should be archived with read_cursor, got %+v", byPane["p-done-1"])
	}
	if _, exists := byPane["p-ask-1"]; exists {
		t.Fatalf("p-ask-1 hard ask must never be touched by mark-outcomes-read, got %+v", byPane["p-ask-1"])
	}
}
