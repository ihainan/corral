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

func seedObservedTmuxSession(h *harness, uid, hostID int64, hostName, socketPath, serverPID, sessionID, sessionName string, sum tmuxSummary) *term.Session {
	idTuple := term.ObservedIdentity{
		HostID:      hostID,
		MuxKind:     store.PersistTmux,
		SocketPath:  socketPath,
		ServerID:    serverPID,
		SessionID:   sessionID,
		SessionName: sessionName,
	}
	obs := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID:        uid,
		HostID:         hostID,
		HostName:       hostName,
		Persistence:    store.PersistTmux,
		MuxSession:     sessionName,
		TmuxSessionID:  sessionID,
		TmuxServerPID:  serverPID,
		TmuxSocketPath: socketPath,
		TmuxSocket:     socketPath,
		SourceLabel:    "tmux:" + sessionName,
		IdentityTuple:  idTuple,
	})
	raw, _ := json.Marshal(sum)
	obs.PublishMeta(raw)

	h.srv.observer.mu.Lock()
	h.srv.observer.bySessID[obs.ID] = obs
	h.srv.observer.sessOwner[obs.ID] = uid
	h.srv.observer.mu.Unlock()
	return obs
}

func TestInboxMultiSocketTmuxIsolationAndPositiveLiveStateChecks(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)

	kr := alice.do("POST", "/api/credentials", map[string]any{"name": "inbox-ms", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	credID := int64(kr.json()["id"].(float64))

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "multi-sock-box", "address": "127.0.0.1", "port": 2222, "username": "alice", "auth": "key", "credential_id": credID,
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	// Two custom tmux sockets on the SAME hostID both having session $0 ("main") and pane %1!
	const sockA = "/tmp/tmux-1000/sockA"
	const sockB = "/tmp/tmux-1000/sockB"
	obsA := seedObservedTmuxSession(h, uid, hostID, "multi-sock-box", sockA, "1001", "$0", "main", tmuxSummary{
		T: "tmux", Session: "main", SessionID: "$0", ServerPID: "1001", SocketPath: sockA,
		Workspaces: []herdrWorkspace{{
			ID: "@1", Label: "workA", Number: 0,
			Agents: []herdrAgent{
				{PaneID: "%1", Agent: "claude", Status: herdr.StatusWorking, Session: "sess-A1"},
				{PaneID: "%2", Agent: "claude", Status: herdr.StatusDone, Session: "sess-A2", Mark: "mA2"},
			},
		}},
	})
	obsB := seedObservedTmuxSession(h, uid, hostID, "multi-sock-box", sockB, "2002", "$0", "main", tmuxSummary{
		T: "tmux", Session: "main", SessionID: "$0", ServerPID: "2002", SocketPath: sockB,
		Workspaces: []herdrWorkspace{{
			ID: "@1", Label: "workB", Number: 0,
			Agents: []herdrAgent{
				{PaneID: "%1", Agent: "claude", Status: herdr.StatusWorking, Session: "sess-B1"},
				{PaneID: "%2", Agent: "claude", Status: herdr.StatusDone, Session: "sess-B2", Mark: "mB2"},
			},
		}},
	})

	keyA := obsA.Info().InboxServerKey
	keyB := obsB.Info().InboxServerKey
	if keyA != "tmux:"+sockA+":$0" || keyB != "tmux:"+sockB+":$0" || keyA == keyB {
		t.Fatalf("expected distinct canonical keys, got keyA=%q keyB=%q", keyA, keyB)
	}

	// 1. Snooze pane %1 on BOTH socketA and socketB using canonical InboxServerKey.
	mustStatus(t, alice.do("POST", "/api/inbox/snooze", map[string]any{
		"host_id": hostID, "server": keyA, "pane": "%1", "session": "sess-A1", "duration_ms": 3600000,
	}), http.StatusOK, "snooze socketA %1")
	mustStatus(t, alice.do("POST", "/api/inbox/snooze", map[string]any{
		"host_id": hostID, "server": keyB, "pane": "%1", "session": "sess-B1", "duration_ms": 3600000,
	}), http.StatusOK, "snooze socketB %1")

	// 2. Ambiguous blank server or legacy "tmux:main" MUST NOT match either socket on a multi-socket host!
	rBlank := alice.do("POST", "/api/inbox/snooze", map[string]any{
		"host_id": hostID, "server": "", "pane": "%1", "duration_ms": 3600000,
	})
	mustStatus(t, rBlank, http.StatusConflict, "blank server on multi-socket host rejected")
	if rBlank.code() != "target_not_running" {
		t.Fatalf("expected target_not_running for blank server on multi-socket host, got %s", rBlank.Body)
	}

	// 3. Positive live-state check: snoozing an idle/done pane (%2) or non-existent pane (%99) returns 409 target_not_running!
	rDone := alice.do("POST", "/api/inbox/snooze", map[string]any{
		"host_id": hostID, "server": keyA, "pane": "%2", "duration_ms": 3600000,
	})
	mustStatus(t, rDone, http.StatusConflict, "snooze done pane rejected")
	if rDone.code() != "target_not_running" {
		t.Fatalf("expected target_not_running for done pane, got %s", rDone.Body)
	}
	rMissing := alice.do("POST", "/api/inbox/snooze", map[string]any{
		"host_id": hostID, "server": keyA, "pane": "%99", "duration_ms": 3600000,
	})
	mustStatus(t, rMissing, http.StatusConflict, "snooze missing pane rejected")
	if rMissing.code() != "target_not_running" {
		t.Fatalf("expected target_not_running for missing pane, got %s", rMissing.Body)
	}
	// Unsnoozing (duration_ms == 0) is ALWAYS allowed even for a missing/done pane.
	mustStatus(t, alice.do("POST", "/api/inbox/snooze", map[string]any{
		"host_id": hostID, "server": keyA, "pane": "%99", "duration_ms": 0,
	}), http.StatusOK, "unsnooze always allowed")

	// 4. Auto-wake on socketA (%1 enters StatusBlocked) MUST wake socketA ONLY and NEVER touch socketB!
	blockedA := tmuxSummary{
		T: "tmux", Session: "main", SessionID: "$0", ServerPID: "1001", SocketPath: sockA,
		Workspaces: []herdrWorkspace{{
			ID: "@1", Label: "workA", Number: 0,
			Agents: []herdrAgent{
				{PaneID: "%1", Agent: "claude", Status: herdr.StatusBlocked, Session: "sess-A1"},
				{PaneID: "%2", Agent: "claude", Status: herdr.StatusDone, Session: "sess-A2", Mark: "mA2"},
			},
		}},
	}
	rawA, _ := json.Marshal(blockedA)
	obsA.PublishMeta(rawA)
	h.srv.autoWakeSnoozedIfHardAsk(uid, hostID, keyA, blockedA.Workspaces)

	states, err := h.store.ListUserInboxSeenStates(t.Context(), uid, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	snoozeByServer := map[string]int64{}
	for _, st := range states {
		if st.Pane == "%1" {
			snoozeByServer[st.Server] = st.SnoozedUntil
		}
	}
	if snoozeByServer[keyA] != 0 {
		t.Fatalf("expected socketA %%1 snooze auto-woken, got %d", snoozeByServer[keyA])
	}
	if snoozeByServer[keyB] <= time.Now().UnixMilli() {
		t.Fatalf("socketB %%1 snooze MUST NOT be touched when socketA %%1 woke, got %d", snoozeByServer[keyB])
	}

	// 5. Mark-outcomes-read on socketA %2 (done) and socketB %1 (working):
	//    - socketA %2 is archived ONLY under keyA (never touches socketB %2)
	//    - socketB %1 is SKIPPED because it is currently actively 'working'!
	mr := alice.do("POST", "/api/inbox/mark-outcomes-read", map[string]any{
		"items": []map[string]any{
			{"host_id": hostID, "server": keyA, "pane": "%2", "session": "sess-A2", "mark": "mA2", "read_cursor": "sess-A2:mA2"},
			{"host_id": hostID, "server": keyB, "pane": "%1", "session": "sess-B1", "mark": "mB1", "read_cursor": "sess-B1:mB1"},
		},
	})
	mustStatus(t, mr, http.StatusOK, "mark-outcomes-read multi-socket + working guard")
	var mrBody struct {
		Marked         int                    `json:"marked"`
		SkippedRunning []string               `json:"skipped_running"`
		States         []store.InboxSeenState `json:"states"`
	}
	if err := json.Unmarshal([]byte(mr.Body), &mrBody); err != nil {
		t.Fatal(err)
	}
	if mrBody.Marked != 1 {
		t.Fatalf("expected marked=1 (only socketA %%2), got %d (%s)", mrBody.Marked, mr.Body)
	}
	if len(mrBody.SkippedRunning) != 1 || mrBody.SkippedRunning[0] != "%1" {
		t.Fatalf("expected skipped_running=[%%1], got %+v (%s)", mrBody.SkippedRunning, mr.Body)
	}
	for _, st := range mrBody.States {
		if st.Server == keyB && st.Pane == "%2" && st.ReadCursor != "" {
			t.Fatalf("socketB %%2 must NOT be marked read when socketA %%2 was marked read: %+v", st)
		}
		if st.Server == keyB && st.Pane == "%1" && st.ReadCursor != "" {
			t.Fatalf("actively working socketB %%1 must NOT be archived by mark-outcomes-read: %+v", st)
		}
	}
}

func TestM4InboxR2SnoozeChildAndClearSnoozeAndStaleRound(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	ctx := t.Context()

	kr := alice.do("POST", "/api/credentials", map[string]any{"name": "inbox-r2", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	credID := int64(kr.json()["id"].(float64))

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "r2-inbox-box", "address": "127.0.0.1", "port": 2222, "username": "alice", "auth": "key", "credential_id": credID,
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	obs := seedObservedHerdrSession(h, uid, hostID, "r2-inbox-box", "default", herdrSummary{
		T:       "herdr",
		Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo", Number: 1,
			Agents: []herdrAgent{
				{PaneID: "p-parent", Agent: "claude", Status: herdr.StatusWorking, Session: "s-parent"},
				{PaneID: "p-child", Agent: "claude", Status: herdr.StatusWorking, Session: "s-child", ParentPane: "p-parent"},
				{PaneID: "p-round", Agent: "claude", Status: herdr.StatusDone, Session: "s-round", Round: 5, Mark: "t#5"},
			},
		}},
	})
	srvKey := obs.Info().InboxServerKey

	// 1. R2-11: Snoozing a child worker returns 409 target_not_parent.
	rChild := alice.do("POST", "/api/inbox/snooze", map[string]any{
		"host_id": hostID, "server": srvKey, "pane": "p-child", "session": "s-child", "duration_ms": 3600000,
	})
	mustStatus(t, rChild, http.StatusConflict, "reject snoozing child worker")
	if rChild.code() != "target_not_parent" {
		t.Fatalf("expected target_not_parent, got %q (%s)", rChild.code(), rChild.Body)
	}

	// 2. R2-11: mark-outcomes-read skips stale round 4 when live round is 5, and accepts round 5.
	rStale := alice.do("POST", "/api/inbox/mark-outcomes-read", map[string]any{
		"items": []map[string]any{
			{"host_id": hostID, "server": srvKey, "pane": "p-round", "session": "s-round", "round": 4, "mark": "t#4", "read_cursor": "s-round:t#4"},
		},
	})
	mustStatus(t, rStale, http.StatusOK, "stale round mark-outcomes-read")
	if int(rStale.json()["marked"].(float64)) != 0 {
		t.Fatalf("expected stale round 4 skipped (marked=0), got %s", rStale.Body)
	}

	rFresh := alice.do("POST", "/api/inbox/mark-outcomes-read", map[string]any{
		"items": []map[string]any{
			{"host_id": hostID, "server": srvKey, "pane": "p-round", "session": "s-round", "round": 5, "mark": "t#5", "read_cursor": "s-round:t#5"},
		},
	})
	mustStatus(t, rFresh, http.StatusOK, "matching round mark-outcomes-read")
	if int(rFresh.json()["marked"].(float64)) != 1 {
		t.Fatalf("expected matching round 5 marked=1, got %s", rFresh.Body)
	}

	// 3. R2-07: ClearAgentSnooze with server == "" MUST only clear server='' rows and never clear canonical server rows.
	futureMs := time.Now().Add(time.Hour).UnixMilli()
	if err := h.store.SetAgentSnooze(ctx, uid, hostID, "tmux:/tmp/sockA:$0", "%1", "sA", futureMs, 10); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetAgentSnooze(ctx, uid, hostID, "", "%1", "sLegacy", futureMs, 10); err != nil {
		t.Fatal(err)
	}
	cleared, err := h.store.ClearAgentSnooze(ctx, uid, hostID, "", "%1", 20)
	if err != nil || !cleared {
		t.Fatalf("expected legacy empty-server row cleared, cleared=%v err=%v", cleared, err)
	}
	states, err := h.store.ListUserInboxSeenStates(ctx, uid, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	bySrv := map[string]int64{}
	for _, st := range states {
		if st.Pane == "%1" {
			bySrv[st.Server] = st.SnoozedUntil
		}
	}
	if bySrv[""] != 0 {
		t.Fatalf("expected legacy server='' row cleared, got %d", bySrv[""])
	}
	if bySrv["tmux:/tmp/sockA:$0"] <= time.Now().UnixMilli() {
		t.Fatalf("canonical server snooze MUST NOT be cleared by empty-server ClearAgentSnooze, got %d", bySrv["tmux:/tmp/sockA:$0"])
	}
}
