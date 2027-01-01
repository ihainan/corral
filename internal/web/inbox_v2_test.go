package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func createTestHostForInboxV2(t *testing.T, cli *client, name string) int64 {
	t.Helper()
	kr := cli.do("POST", "/api/credentials", map[string]any{"name": "k-" + name, "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create credential")
	credID := int64(kr.json()["id"].(float64))

	rHost := cli.do("POST", "/api/hosts", map[string]any{
		"name": name, "address": "127.0.0.1", "port": 2222, "username": "alice", "auth": "key", "credential_id": credID,
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	return int64(rHost.json()["id"].(float64))
}

type inboxStateV2Resp struct {
	States     []store.InboxSeenState    `json:"states"`
	Deliveries []store.InboxDelivery     `json:"deliveries"`
	Counts     store.InboxDeliveryCounts `json:"counts"`
	Now        int64                     `json:"now"`
}

type inboxDeliveryUpdateResp struct {
	Updated         []store.InboxDeliveryUpdated `json:"updated"`
	SkippedConflict []int64                      `json:"skipped_conflict"`
	SkippedBlocked  []int64                      `json:"skipped_blocked"`
	SkippedNotFound []int64                      `json:"skipped_not_found"`
	Deliveries      []store.InboxDelivery        `json:"deliveries"`
	Counts          store.InboxDeliveryCounts    `json:"counts"`
	Now             int64                        `json:"now"`
}

func TestInboxV2IdempotentDeliveryAndFilteringAndMerge(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "gpu-dev-01")
	ctx := t.Context()

	const herdrSrv = "herdr:/run/user/1000/herdr.sock:default"
	const tmuxSrv = "tmux:/tmp/tmux-1000/default:$0"

	// 1. First-seen plain idle on HostObserver/herdr/tmux MUST only write watermark
	//    and NEVER fabricate a delivery row.
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID:       uid,
		HostID:        hostID,
		Server:        herdrSrv,
		SourceLabel:   "herdr:default",
		SourceKind:    "herdr",
		AllowBaseline: true,
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo", Number: 1,
			Agents: []herdrAgent{
				{PaneID: "p-idle", Agent: "claude", Status: herdr.StatusIdle, Session: "s-idle", Title: "old idle"},
				{PaneID: "p-int", Agent: "claude", Status: herdr.StatusDone, Interrupted: true, Session: "s-int", Mark: "t-int#2"},
				{PaneID: "p-norm-exit", Agent: "claude", Exited: true, ExitAbnormal: false, InstanceID: "inst-norm", Session: "s-norm"},
				// Child worker with living parent: normal done must be filtered out; failed child must be kept!
				{PaneID: "p-parent", Agent: "claude", Status: herdr.StatusWorking, Session: "s-parent"},
				{PaneID: "p-child-ok", Agent: "claude", Status: herdr.StatusDone, Session: "s-cok", ParentPane: "p-parent", Mark: "tc#1"},
				{PaneID: "p-child-fail", Agent: "claude", Status: herdr.StatusDone, Failed: "server_error", Session: "s-cfail", ParentPane: "p-parent", Mark: "tcf#1"},
				// Orphaned child (parent not present): normal done MUST create a delivery!
				{PaneID: "p-child-orphan", Agent: "claude", Status: herdr.StatusDone, Session: "s-corph", ParentPane: "p-gone-parent", Mark: "tco#1"},
			},
		}},
	})

	deliveries, counts, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if counts.PendingDeliveries != 2 || len(deliveries) != 2 {
		t.Fatalf("expected 2 deliveries (failed child + orphaned child), got counts=%+v deliveries=%+v", counts, deliveries)
	}
	byPane := map[string]store.InboxDelivery{}
	for _, d := range deliveries {
		byPane[d.Pane] = d
	}
	if byPane["p-child-fail"].OutcomeKind != store.InboxOutcomeFailed {
		t.Fatalf("expected p-child-fail outcome_kind=failed, got %+v", byPane["p-child-fail"])
	}
	if byPane["p-child-orphan"].OutcomeKind != store.InboxOutcomeDone {
		t.Fatalf("expected p-child-orphan outcome_kind=done, got %+v", byPane["p-child-orphan"])
	}

	// 2. Idempotent recording with deterministic herdr statusMark + non-destructive
	//    enrichment (must NEVER reset created_at, read_at, state, or bump version).
	t0 := time.Now().Add(-2 * time.Minute).UnixMilli()
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID:       uid,
		HostID:        hostID,
		Server:        herdrSrv,
		SourceLabel:   "herdr:default",
		SourceKind:    "herdr",
		AllowBaseline: true,
		NowMs:         t0,
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo", Number: 1,
			Agents: []herdrAgent{
				{PaneID: "p-main", Agent: "claude", Status: herdr.StatusDone, Session: "s-main", Mark: "term1#7", Title: "Pool", Cwd: "/home/dev/corral", Since: t0},
			},
		}},
	})

	// Mark it read so we can verify enrichment does NOT wipe read_at or version.
	list1, _, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	var mainDeliv store.InboxDelivery
	for _, d := range list1 {
		if d.Pane == "p-main" {
			mainDeliv = d
		}
	}
	if mainDeliv.ID == 0 || mainDeliv.TurnMark != "term1#7" || mainDeliv.EventKey != "herdr:"+herdrSrv+":p-main:term1#7" {
		t.Fatalf("unexpected initial main delivery: %+v", mainDeliv)
	}
	if mainDeliv.FilesChanged != nil || mainDeliv.LinesAdded != nil || mainDeliv.LinesRemoved != nil {
		t.Fatalf("expected nullable diff stats to be nil initially, got %+v", mainDeliv)
	}
	if _, err := h.store.UpdateUserInboxDeliveries(ctx, uid, "mark_read", []store.InboxDeliveryUpdateItem{{ID: mainDeliv.ID, ExpectedVersion: mainDeliv.Version}}, 0, t0+1000); err != nil {
		t.Fatal(err)
	}

	// Re-report same turnMark with richer title, summary, branch, rate_limit outcome,
	// even if rawStatus is projected to idle (via RawStatusByPane preserving done).
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID:         uid,
		HostID:          hostID,
		Server:          herdrSrv,
		SourceLabel:     "herdr:default",
		SourceKind:      "herdr",
		AllowBaseline:   true,
		NowMs:           t0 + 5000,
		RawStatusByPane: map[string]string{"p-main": herdr.StatusDone},
		RawMarkByPane:   map[string]string{"p-main": "term1#7"},
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo", Number: 1,
			Agents: []herdrAgent{
				{
					PaneID:      "p-main",
					Agent:       "claude",
					Status:      herdr.StatusIdle, // projected by withSeen
					Failed:      "rate_limit",
					Session:     "s-main",
					Title:       "Refactor multi-host connection pool",
					LastSummary: "Rate limit hit while running pool tests.",
					GitLanded:   &GitLandedInfo{Branch: "feat/pool"},
					Since:       t0 + 5000,
				},
			},
		}},
	})

	byID, err := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{mainDeliv.ID})
	if err != nil {
		t.Fatal(err)
	}
	got := byID[mainDeliv.ID]
	if got.Title != "Refactor multi-host connection pool" || got.Branch != "feat/pool" || got.OutcomeKind != store.InboxOutcomeRateLimit || !strings.Contains(got.Summary, "Rate limit") {
		t.Fatalf("expected non-destructive enrichment, got %+v", got)
	}
	if got.CreatedAt != t0 || got.ReadAt != t0+1000 || got.State != store.InboxDeliveryStatePending || got.Version != 2 {
		t.Fatalf("enrichment must NEVER overwrite created_at/read_at/state/version: got %+v", got)
	}

	// 3. Watermark transition seq when mark is absent (tmux working -> done).
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID:       uid,
		HostID:        hostID,
		Server:        tmuxSrv,
		SourceLabel:   "tmux:main",
		SourceKind:    "tmux",
		AllowBaseline: false,
		Workspaces: []herdrWorkspace{{
			ID: "@1", Label: "dev",
			Agents: []herdrAgent{{PaneID: "%1", Agent: "claude", Status: herdr.StatusWorking, Session: "s-tm1"}},
		}},
	})
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID:       uid,
		HostID:        hostID,
		Server:        tmuxSrv,
		SourceLabel:   "tmux:main",
		SourceKind:    "tmux",
		AllowBaseline: false,
		Workspaces: []herdrWorkspace{{
			ID: "@1", Label: "dev",
			Agents: []herdrAgent{{PaneID: "%1", Agent: "claude", Status: herdr.StatusDone, Session: "s-tm1", Title: "Tmux Round 1"}},
		}},
	})
	// Repeating the same done state MUST stay idempotent (no duplicate card).
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID:       uid,
		HostID:        hostID,
		Server:        tmuxSrv,
		SourceLabel:   "tmux:main",
		SourceKind:    "tmux",
		AllowBaseline: false,
		Workspaces: []herdrWorkspace{{
			ID: "@1", Label: "dev",
			Agents: []herdrAgent{{PaneID: "%1", Agent: "claude", Status: herdr.StatusDone, Session: "s-tm1", Title: "Tmux Round 1"}},
		}},
	})
	list2, _, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	tmuxCount := 0
	for _, d := range list2 {
		if d.Server == tmuxSrv && d.Pane == "%1" {
			tmuxCount++
		}
	}
	if tmuxCount != 1 {
		t.Fatalf("expected exactly 1 tmux delivery after repeated done poll, got %d", tmuxCount)
	}

	// 4. Abnormal exit on same instance_id merges into existing failure card instead of duplicating.
	code := 137
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID:       uid,
		HostID:        hostID,
		Server:        herdrSrv,
		SourceLabel:   "herdr:default",
		SourceKind:    "herdr",
		AllowBaseline: true,
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{{
				PaneID: "p-crash", Agent: "claude", Status: herdr.StatusDone,
				Failed: "server_error", InstanceID: "inst-crash-1", Session: "s-crash", Mark: "tc#9",
			}},
		}},
	})
	h.srv.recordExitedAgentInboxDelivery(store.ExitedAgent{
		OwnerID:      uid,
		HostID:       hostID,
		InstanceID:   "inst-crash-1",
		Backend:      "herdr",
		ServerKey:    herdrSrv,
		MuxSession:   "default",
		PaneID:       "p-crash",
		Agent:        "claude",
		AgentSession: "s-crash",
		ExitCode:     &code,
		ExitSignal:   "SIGKILL",
		ExitAbnormal: true,
		FailKind:     "exit_signal",
		ExitedAt:     time.Now().UnixMilli(),
	})
	// Normal exit via recordExitedAgentInboxDelivery must NOT create any delivery.
	zeroCode := 0
	h.srv.recordExitedAgentInboxDelivery(store.ExitedAgent{
		OwnerID:      uid,
		HostID:       hostID,
		InstanceID:   "inst-clean-exit",
		Backend:      "herdr",
		ServerKey:    herdrSrv,
		MuxSession:   "default",
		PaneID:       "p-clean",
		Agent:        "claude",
		ExitCode:     &zeroCode,
		ExitAbnormal: false,
	})
	list3, _, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	crashCards := 0
	cleanCards := 0
	for _, d := range list3 {
		if d.InstanceID == "inst-crash-1" {
			crashCards++
			if !strings.Contains(d.Summary, "SIGKILL") {
				t.Fatalf("expected merged abnormal exit detail in summary, got %+v", d)
			}
		}
		if d.InstanceID == "inst-clean-exit" {
			cleanCards++
		}
	}
	if crashCards != 1 || cleanCards != 0 {
		t.Fatalf("expected 1 merged crash card and 0 clean exit cards, got crash=%d clean=%d", crashCards, cleanCards)
	}

	// Verify GET /api/inbox/state populates host_name and exact JSON contract (null for unknown diff stats).
	stResp := alice.do("GET", "/api/inbox/state", nil)
	mustStatus(t, stResp, http.StatusOK, "GET /api/inbox/state")
	var parsed inboxStateV2Resp
	if err := json.Unmarshal([]byte(stResp.Body), &parsed); err != nil {
		t.Fatalf("unmarshal /api/inbox/state: %v", err)
	}
	if len(parsed.Deliveries) == 0 || parsed.Deliveries[0].HostName != "gpu-dev-01" {
		t.Fatalf("expected host_name=gpu-dev-01 in deliveries, got %+v", parsed.Deliveries)
	}
	if !strings.Contains(string(stResp.Body), `"files_changed":null`) {
		t.Fatalf("expected nullable files_changed:null in JSON, body=%s", string(stResp.Body))
	}
}

func TestInboxV2PruneBoundedHistoryAndNoResurrection(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "prune-box")
	ctx := t.Context()

	base := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	curNow := base
	h.store.SetClock(func() time.Time { return curNow })

	// Create 1 pending + 1 snoozed delivery that MUST NEVER be pruned.
	pRes, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: "s\x00p-keep-pending", EventKey: "ev-keep-pending",
		Status: "done", AllowBaselineCreate: true, NowMs: base.UnixMilli(),
		Delivery: store.InboxDelivery{Server: "s", Pane: "p-keep-pending", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !pRes.Created {
		t.Fatalf("create keep-pending: %+v %v", pRes, err)
	}
	sRes, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: "s\x00p-keep-snoozed", EventKey: "ev-keep-snoozed",
		Status: "done", AllowBaselineCreate: true, NowMs: base.UnixMilli(),
		Delivery: store.InboxDelivery{Server: "s", Pane: "p-keep-snoozed", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !sRes.Created {
		t.Fatalf("create keep-snoozed: %+v %v", sRes, err)
	}
	if _, err := h.store.UpdateUserInboxDeliveries(ctx, uid, "snooze",
		[]store.InboxDeliveryUpdateItem{{ID: sRes.ID, ExpectedVersion: 1}},
		base.Add(20*24*time.Hour).UnixMilli(), base.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	// Create and mark_done 205 deliveries (each with its own scope_key so its watermark retains last_event_key).
	var firstEvKey, firstScopeKey string
	for i := 1; i <= 205; i++ {
		ts := base.Add(time.Duration(i) * time.Second).UnixMilli()
		ek := fmt.Sprintf("ev-done-%03d", i)
		sk := fmt.Sprintf("s\x00p-%03d", i)
		if i == 1 {
			firstEvKey, firstScopeKey = ek, sk
		}
		r, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
			HostID: hostID, ScopeKey: sk, EventKey: ek,
			Status: "done", AllowBaselineCreate: true, NowMs: ts,
			Delivery: store.InboxDelivery{Server: "s", Pane: fmt.Sprintf("p-%03d", i), OutcomeKind: store.InboxOutcomeDone, CreatedAt: ts},
		})
		if err != nil || !r.Created {
			t.Fatalf("create %d: %+v %v", i, r, err)
		}
		if _, err := h.store.UpdateUserInboxDeliveries(ctx, uid, "mark_done",
			[]store.InboxDeliveryUpdateItem{{ID: r.ID, ExpectedVersion: 1}}, 0, ts+500); err != nil {
			t.Fatalf("mark_done %d: %v", i, err)
		}
	}

	deliveries, counts, err := h.store.ListUserInboxDeliveries(ctx, uid, base.Add(300*time.Second).UnixMilli(), 200)
	if err != nil {
		t.Fatal(err)
	}
	if counts.PendingDeliveries != 1 || counts.SnoozedDeliveries != 1 || counts.RecentDone != 200 {
		t.Fatalf("expected 1 pending, 1 snoozed, 200 done after pruning, got counts=%+v", counts)
	}
	for _, d := range deliveries {
		if d.EventKey == firstEvKey {
			t.Fatalf("expected oldest done delivery %q to be pruned", firstEvKey)
		}
	}

	// Re-reporting the pruned event_key MUST be suppressed by inbox_delivery_watermarks (anti-resurrection!).
	resurrect, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: firstScopeKey, EventKey: firstEvKey,
		Status: "done", AllowBaselineCreate: true, NowMs: base.Add(400 * time.Second).UnixMilli(),
		Delivery: store.InboxDelivery{Server: "s", Pane: "p-001", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resurrect.Created || !resurrect.SuppressedByWatermark {
		t.Fatalf("pruned delivery MUST NOT resurrect: got %+v", resurrect)
	}

	// Advancing clock past 14 days prunes old done rows while keeping pending and snoozed rows untouched.
	curNow = base.Add(15 * 24 * time.Hour)
	pruned, err := h.store.PruneUserInboxDeliveries(ctx, uid, curNow.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if pruned != 200 {
		t.Fatalf("expected all 200 expired done rows pruned after 15d, got %d", pruned)
	}
	_, counts2, err := h.store.ListUserInboxDeliveries(ctx, uid, curNow.UnixMilli(), 200)
	if err != nil {
		t.Fatal(err)
	}
	if counts2.PendingDeliveries != 1 || counts2.SnoozedDeliveries != 1 || counts2.RecentDone != 0 {
		t.Fatalf("expected pending=1, snoozed=1, done=0 after 15d prune, got %+v", counts2)
	}
}

func TestInboxV2SeenOnlySetsReadAtAndDoesNotClearNextRound(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "round-box")
	ctx := t.Context()

	// Seed a live herdr session in s.terms with seenRounds so we can test /seen and live dot sync.
	const sockPath = "/run/herdr/default.sock"
	sess := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID:         uid,
		HostID:          hostID,
		HostName:        "round-box",
		Persistence:     store.PersistHerdr,
		MuxSession:      "default",
		HerdrSession:    "default",
		HerdrSocketPath: sockPath,
		SourceLabel:     "herdr:default",
		IdentityTuple: term.ObservedIdentity{
			HostID: hostID, MuxKind: store.PersistHerdr, SocketPath: sockPath, SessionID: "default", SessionName: "default",
		},
	})
	srvKey := sess.Info().InboxServerKey

	rs := newSeenRounds(nil, nil)
	// Round 1 finishes with turn_mark = "term1#10".
	sum1 := herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "app",
			Agents: []herdrAgent{{PaneID: "p1", Agent: "claude", Status: herdr.StatusDone, Session: "s1", Mark: "term1#10"}},
		}},
	}
	rs.number(&sum1, false)
	raw1, _ := json.Marshal(rs.withSeen(sum1))
	sess.PublishMeta(raw1)

	h.srv.herdrSocks.set(sess.ID, sockPath)
	h.srv.herdrSocks.setRounds(sess.ID, rs)
	h.srv.observer.mu.Lock()
	h.srv.observer.bySessID[sess.ID] = sess
	h.srv.observer.sessOwner[sess.ID] = uid
	h.srv.observer.mu.Unlock()

	// Record delivery for round 1 (turn_mark = "term1#10").
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr", AllowBaseline: true,
		Workspaces: sum1.Workspaces, RawMarkByPane: map[string]string{"p1": "term1#10"},
	})

	// 1. Traditional /seen sync MUST ONLY set read_at and NEVER change state to 'done'.
	h.srv.syncInboxDeliveryReadFromSeen(ctx, sess, "p1", "term1#10", "s1", "", false)
	list1, _, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil || len(list1) != 1 {
		t.Fatalf("expected 1 delivery after /seen, got %+v err=%v", list1, err)
	}
	d1 := list1[0]
	if d1.ReadAt <= 0 || d1.State != store.InboxDeliveryStatePending {
		t.Fatalf("viewing via /seen MUST set read_at > 0 while keeping state='pending', got %+v", d1)
	}

	// 2. Agent starts round N+1 (working -> done with turn_mark="term1#12").
	sumWork := herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "app",
			Agents: []herdrAgent{{PaneID: "p1", Agent: "claude", Status: herdr.StatusWorking, Session: "s1", Mark: "term1#11"}},
		}},
	}
	rs.number(&sumWork, false)
	sum2 := herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "app",
			Agents: []herdrAgent{{PaneID: "p1", Agent: "claude", Status: herdr.StatusDone, Session: "s1", Mark: "term1#12"}},
		}},
	}
	rs.number(&sum2, false)
	raw2, _ := json.Marshal(rs.withSeen(sum2))
	sess.PublishMeta(raw2)

	// Record round N+1 delivery as well.
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr", AllowBaseline: true,
		Workspaces: sum2.Workspaces, RawMarkByPane: map[string]string{"p1": "term1#12"},
	})

	// Archiving round N (turn_mark = "term1#10") MUST NOT mark round N+1 ("term1#12") as seen in live seenRounds!
	respN := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "mark_done",
		"items":  []map[string]any{{"id": d1.ID, "expected_version": d1.Version}},
	})
	mustStatus(t, respN, http.StatusOK, "mark_done round N")

	projAfterN := rs.withSeen(sum2)
	if projAfterN.Workspaces[0].Agents[0].Status != herdr.StatusDone {
		t.Fatalf("archiving round N MUST NOT clear round N+1 green dot! got status=%q", projAfterN.Workspaces[0].Agents[0].Status)
	}

	// Verify round N+1 delivery is still pending and unread.
	list2, counts2, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if counts2.PendingDeliveries != 1 || counts2.RecentDone != 1 {
		t.Fatalf("expected 1 pending (N+1) and 1 done (N), got counts=%+v", counts2)
	}
	var d2 store.InboxDelivery
	for _, d := range list2 {
		if d.TurnMark == "term1#12" {
			d2 = d
		}
	}
	if d2.ID == 0 || d2.ReadAt != 0 || d2.State != store.InboxDeliveryStatePending {
		t.Fatalf("round N+1 delivery should remain pending & unread, got %+v", d2)
	}
}

func TestInboxV2OptimisticLockAndUndoRollback(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	alice := h.member(adm, "alice")
	bob := h.member(adm, "bob")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "lock-box")
	ctx := t.Context()

	r1, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: "s\x00p1", EventKey: "ev-lock-1",
		Status: "done", AllowBaselineCreate: true,
		Delivery: store.InboxDelivery{Server: "s", Pane: "p1", Title: "Lock Test", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !r1.Created {
		t.Fatalf("record delivery: %+v %v", r1, err)
	}

	// Bob MUST NOT be able to mutate Alice's delivery (skipped_not_found).
	bobResp := bob.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "mark_done",
		"items":  []map[string]any{{"id": r1.ID, "expected_version": 1}},
	})
	mustStatus(t, bobResp, http.StatusOK, "bob cross-user update")
	var bobBody inboxDeliveryUpdateResp
	_ = json.Unmarshal([]byte(bobResp.Body), &bobBody)
	if len(bobBody.Updated) != 0 || len(bobBody.SkippedNotFound) != 1 || bobBody.SkippedNotFound[0] != r1.ID {
		t.Fatalf("expected bob skipped_not_found=[%d], got %+v", r1.ID, bobBody)
	}

	// Window A marks done with expected_version=1 -> succeeds and bumps version to 2.
	winA := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "mark_done",
		"items":  []map[string]any{{"id": r1.ID, "expected_version": 1}},
	})
	mustStatus(t, winA, http.StatusOK, "window A mark_done")
	var bodyA inboxDeliveryUpdateResp
	_ = json.Unmarshal([]byte(winA.Body), &bodyA)
	if len(bodyA.Updated) != 1 || bodyA.Updated[0].Version != 2 || bodyA.Updated[0].PrevState != "pending" || bodyA.Updated[0].PrevReadAt != 0 {
		t.Fatalf("unexpected winA updated receipt: %+v", bodyA)
	}

	// Window B tries to snooze with stale expected_version=1 -> skipped_conflict!
	winB := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action":      "snooze",
		"duration_ms": 3600000,
		"items":       []map[string]any{{"id": r1.ID, "expected_version": 1}},
	})
	mustStatus(t, winB, http.StatusOK, "window B stale snooze")
	var bodyB inboxDeliveryUpdateResp
	_ = json.Unmarshal([]byte(winB.Body), &bodyB)
	if len(bodyB.Updated) != 0 || len(bodyB.SkippedConflict) != 1 || bodyB.SkippedConflict[0] != r1.ID {
		t.Fatalf("expected skipped_conflict=[%d], got %+v", r1.ID, bodyB)
	}

	// Undo rollback via reopen using latest version=2 -> back to pending with version=3!
	undo := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "reopen",
		"items":  []map[string]any{{"id": r1.ID, "expected_version": 2}},
	})
	mustStatus(t, undo, http.StatusOK, "undo reopen")
	var bodyUndo inboxDeliveryUpdateResp
	_ = json.Unmarshal([]byte(undo.Body), &bodyUndo)
	if len(bodyUndo.Updated) != 1 || bodyUndo.Updated[0].Version != 3 || bodyUndo.Updated[0].PrevState != "done" || bodyUndo.Counts.PendingDeliveries != 1 {
		t.Fatalf("unexpected undo reopen result: %+v", bodyUndo)
	}

	// Batch > 256 items rejected with 400.
	tooMany := make([]map[string]any, 257)
	for i := range tooMany {
		tooMany[i] = map[string]any{"id": i + 1, "expected_version": 1}
	}
	rMax := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{"action": "mark_read", "items": tooMany})
	mustStatus(t, rMax, http.StatusBadRequest, "reject >256 items")
}

func TestInboxV2SnoozeRulesAndAutoWake(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "snooze-v2-box")
	ctx := t.Context()

	base := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	curNow := base
	h.store.SetClock(func() time.Time { return curNow })

	obs := seedObservedHerdrSession(h, uid, hostID, "snooze-v2-box", "default", herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{
				{PaneID: "p-blocked", Agent: "claude", Status: herdr.StatusBlocked, Session: "s-b"},
				{PaneID: "p-rl", Agent: "claude", Status: herdr.StatusDone, Failed: "rate_limit", Session: "s-rl"},
				{PaneID: "p-done", Agent: "claude", Status: herdr.StatusDone, Session: "s-d"},
			},
		}},
	})
	srvKey := obs.Info().InboxServerKey

	rBlocked, _ := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-blocked", EventKey: "ev-b-1", Status: "done", AllowBaselineCreate: true, NowMs: curNow.UnixMilli(),
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-blocked", OutcomeKind: store.InboxOutcomeDone},
	})
	rRL, _ := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-rl", EventKey: "ev-rl-1", Status: "failed", AllowBaselineCreate: true, NowMs: curNow.UnixMilli(),
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-rl", OutcomeKind: store.InboxOutcomeRateLimit},
	})
	rDone, _ := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-done", EventKey: "ev-d-1", Status: "done", AllowBaselineCreate: true, NowMs: curNow.UnixMilli(),
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-done", OutcomeKind: store.InboxOutcomeDone},
	})

	// 1. > 7 days snooze rejected with 400.
	rTooLong := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action":      "snooze",
		"duration_ms": int64(8 * 24 * 60 * 60 * 1000),
		"items":       []map[string]any{{"id": rDone.ID, "expected_version": 1}},
	})
	mustStatus(t, rTooLong, http.StatusBadRequest, "reject >7d snooze")

	// 2. Snoozing p-blocked (live StatusBlocked) -> skipped_blocked,
	//    while snoozing p-rl (rate_limit delivery!) and p-done for 3 days -> allowed!
	until3d := curNow.Add(3 * 24 * time.Hour).UnixMilli()
	rSnooze := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action":   "snooze",
		"until_ms": until3d,
		"items": []map[string]any{
			{"id": rBlocked.ID, "expected_version": 1},
			{"id": rRL.ID, "expected_version": 1},
			{"id": rDone.ID, "expected_version": 1},
		},
	})
	mustStatus(t, rSnooze, http.StatusOK, "snooze batch with blocked + rate_limit + done")
	var snBody inboxDeliveryUpdateResp
	_ = json.Unmarshal([]byte(rSnooze.Body), &snBody)
	if len(snBody.SkippedBlocked) != 1 || snBody.SkippedBlocked[0] != rBlocked.ID {
		t.Fatalf("expected skipped_blocked=[%d], got %+v", rBlocked.ID, snBody)
	}
	if len(snBody.Updated) != 2 || snBody.Counts.SnoozedDeliveries != 2 || snBody.Counts.PendingDeliveries != 1 {
		t.Fatalf("expected rate_limit and done snoozed (2), blocked still pending (1), got %+v", snBody)
	}

	ws, _, err := dialEventsWS(t, h, alice, h.ts.URL)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	// 3. When snoozed pane p-done enters live StatusBlocked, autoWakeSnoozedIfHardAsk wakes its snoozed delivery!
	nextSum := herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{{PaneID: "p-done", Agent: "claude", Status: herdr.StatusBlocked, Session: "s-d"}},
		}},
	}
	h.srv.autoWakeSnoozedIfHardAsk(uid, hostID, srvKey, nextSum.Workspaces)
	readWSInboxEvent(t, ws, "auto_wake")

	byID, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rDone.ID, rRL.ID})
	if byID[rDone.ID].State != store.InboxDeliveryStatePending || byID[rDone.ID].SnoozedUntil != 0 {
		t.Fatalf("expected p-done snoozed delivery woken on live blocked, got %+v", byID[rDone.ID])
	}
	if byID[rRL.ID].State != store.InboxDeliveryStateSnoozed {
		t.Fatalf("expected p-rl to remain snoozed, got %+v", byID[rRL.ID])
	}

	// 4. New delivery on a snoozed pane wakes the earlier snoozed delivery automatically!
	rWakeByNew, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-rl", EventKey: "ev-rl-2", Status: "done", AllowBaselineCreate: true, NowMs: curNow.Add(time.Minute).UnixMilli(),
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-rl", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !rWakeByNew.Created || !rWakeByNew.WokeSnoozed {
		t.Fatalf("expected new delivery on snoozed pane to wake older snoozed delivery, got %+v err=%v", rWakeByNew, err)
	}
	byID2, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rRL.ID})
	if byID2[rRL.ID].State != store.InboxDeliveryStatePending || byID2[rRL.ID].SnoozedUntil != 0 {
		t.Fatalf("expected older snoozed delivery woken by new delivery, got %+v", byID2[rRL.ID])
	}

	// Re-snooze rRL with new version to verify time-based expiry auto-wake on GET /api/inbox/state!
	rReSnooze := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action":   "snooze",
		"until_ms": until3d,
		"items":    []map[string]any{{"id": rRL.ID, "expected_version": byID2[rRL.ID].Version}},
	})
	mustStatus(t, rReSnooze, http.StatusOK, "re-snooze rRL for expiry check")

	// 5. Advancing clock past snoozed_until auto-wakes p-rl on GET /api/inbox/state!
	curNow = curNow.Add(4 * 24 * time.Hour)
	stResp := alice.do("GET", "/api/inbox/state", nil)
	mustStatus(t, stResp, http.StatusOK, "GET /api/inbox/state after expiry")
	var stBody inboxStateV2Resp
	_ = json.Unmarshal([]byte(stResp.Body), &stBody)
	if stBody.Counts.SnoozedDeliveries != 0 || stBody.Counts.PendingDeliveries != 4 {
		t.Fatalf("expected expired snooze auto-woken to pending=4 snoozed=0, got counts=%+v", stBody.Counts)
	}
}

func TestInboxV2AgentSummariesSanitization(t *testing.T) {
	// ANSI CSI/OSC, fenced code block, long text, and secret token must all be stripped/masked & bounded <= 220 runes.
	raw := "\x1b[32mCompleted\x1b[0m ```go\nfmt.Println(\"ok\")\n``` with token sk-1234567890abcdefghijklmnopqrstuvwxyz1234567890 " + strings.Repeat("details ", 40)
	got := sanitizeInboxSummary(raw)
	if got == "" {
		t.Fatal("expected non-empty sanitized summary")
	}
	if strings.Contains(got, "\x1b") || strings.Contains(got, "```") || strings.Contains(got, "sk-1234567890") {
		t.Fatalf("sanitized summary leaked ANSI, fence, or secret: %q", got)
	}
	if utf8.RuneCountInString(got) > inboxSummaryMaxRunes {
		t.Fatalf("expected <= %d runes, got %d (%q)", inboxSummaryMaxRunes, utf8.RuneCountInString(got), got)
	}

	// Verify waitKindTracker decorates WaitSummary and bgProber decorates LastSummary.
	wt := newWaitKindTracker()
	wt.setWithSummary("p1", waitKindApprove, "\x1b[1mrm -rf ./dist\x1b[0m")
	bp := &bgProber{
		panes: map[string]*bgPane{
			"p2": {session: "s2", state: bgNone, said: "All unit tests passed across 4 packages."},
		},
	}
	sum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{
				{PaneID: "p1", Status: herdr.StatusBlocked},
				{PaneID: "p2", Status: herdr.StatusDone, Session: "s2"},
			},
		}},
	}
	wt.decorate(&sum)
	bp.decorate(&sum)
	if sum.Workspaces[0].Agents[0].WaitSummary != "rm -rf ./dist" {
		t.Fatalf("expected WaitSummary populated, got %q", sum.Workspaces[0].Agents[0].WaitSummary)
	}
	if sum.Workspaces[0].Agents[1].LastSummary != "All unit tests passed across 4 packages." {
		t.Fatalf("expected LastSummary populated, got %q", sum.Workspaces[0].Agents[1].LastSummary)
	}
}

// P0-01: verify public JSON turn_mark is populated consistently across herdr
// (with and without statusMark), tmux, host_observer, and exited_agents.
func TestInboxV2TurnMarkPropagationAcrossAllPaths(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "tm-prop-box")
	ctx := t.Context()

	// 1. herdr with statusMark AND herdr without statusMark (fallback seq:<N>).
	const herdrSrv = "herdr:/run/herdr/tm.sock:default"
	wsHerdr := []herdrWorkspace{{
		ID: "w1", Label: "app",
		Agents: []herdrAgent{
			{PaneID: "p-marked", Agent: "claude", Status: herdr.StatusDone, Session: "s1", Mark: "termA#9", TurnMark: "termA#9"},
			{PaneID: "p-seq", Agent: "claude", Status: herdr.StatusDone, Session: "s2"},
		},
	}}
	resolved := h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: herdrSrv, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true, Workspaces: wsHerdr,
	})
	applyResolvedTurnMarksToWorkspaces(wsHerdr, resolved)

	rawH, err := json.Marshal(wsHerdr[0].Agents)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawH), `"turn_mark":"termA#9"`) || !strings.Contains(string(rawH), `"turn_mark":"seq:1"`) {
		t.Fatalf("expected serialized turn_mark for both marked and seq herdr agents, got %s", string(rawH))
	}
	deliveries, _, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	byPane := map[string]store.InboxDelivery{}
	for _, d := range deliveries {
		byPane[d.Pane] = d
	}
	if byPane["p-marked"].TurnMark != "termA#9" || byPane["p-seq"].TurnMark != "seq:1" {
		t.Fatalf("expected DB turn_mark to match serialized herdrAgent.TurnMark, got %+v", byPane)
	}

	// 2. exited_agents sets TurnMark = "exit:<instanceID>" both in herdrAgent JSON and DB.
	code := 1
	exRec := store.ExitedAgent{
		OwnerID: uid, HostID: hostID, InstanceID: "inst-tm-1", Backend: "herdr", ServerKey: herdrSrv,
		MuxSession: "default", PaneID: "p-ex", Agent: "claude", ExitCode: &code, ExitAbnormal: true, FailKind: "exit_code",
	}
	exAg := exitedRecordToHerdrAgent(exRec)
	if exAg.TurnMark != "exit:inst-tm-1" {
		t.Fatalf("expected exitedRecordToHerdrAgent TurnMark=exit:inst-tm-1, got %q", exAg.TurnMark)
	}
	h.srv.recordExitedAgentInboxDelivery(exRec)
	deliveries2, _, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	foundEx := false
	for _, d := range deliveries2 {
		if d.EventKey == "exit:inst-tm-1" {
			foundEx = true
			if d.TurnMark != "exit:inst-tm-1" {
				t.Fatalf("expected exited delivery turn_mark=exit:inst-tm-1, got %+v", d)
			}
		}
	}
	if !foundEx {
		t.Fatal("expected exited delivery record for inst-tm-1")
	}
}

// P1-01: fail-closed live-dot sync for tmux/herdr panes without codexTurnMark:
// when round N (seq:1) and round N+1 (seq:2) have both completed, archiving
// round N (or any legacy row with empty turn_mark) MUST NOT clear round N+1's green dot.
func TestInboxV2FailClosedSyncDoesNotClearNextRoundWithoutCodexMark(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "fail-closed-box")
	ctx := t.Context()

	const sockPath = "/run/herdr/fc.sock"
	sess := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID: uid, HostID: hostID, HostName: "fail-closed-box",
		Persistence: store.PersistHerdr, MuxSession: "default", HerdrSession: "default",
		HerdrSocketPath: sockPath, SourceLabel: "herdr:default",
		IdentityTuple: term.ObservedIdentity{
			HostID: hostID, MuxKind: store.PersistHerdr, SocketPath: sockPath, SessionID: "default", SessionName: "default",
		},
	})
	srvKey := sess.Info().InboxServerKey

	// Register in h.srv.terms (using seenRounds with empty herdr mark, simulating
	// a pane with no native statusMark / no codexTurnMark).
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.set(sess.ID, sockPath)
	h.srv.herdrSocks.setRounds(sess.ID, rs)
	h.srv.observer.mu.Lock()
	h.srv.observer.bySessID[sess.ID] = sess
	h.srv.observer.sessOwner[sess.ID] = uid
	h.srv.observer.mu.Unlock()

	// Round 1: working -> done (no native mark -> watermark assigns turn_mark="seq:1").
	sumW1 := herdrSummary{T: "herdr", Session: "default", Workspaces: []herdrWorkspace{{ID: "w1", Agents: []herdrAgent{{PaneID: "p1", Agent: "claude", Status: herdr.StatusWorking, Session: "s1"}}}}}
	rs.number(&sumW1, false)
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true, Workspaces: sumW1.Workspaces,
	})
	sumD1 := herdrSummary{T: "herdr", Session: "default", Workspaces: []herdrWorkspace{{ID: "w1", Agents: []herdrAgent{{PaneID: "p1", Agent: "claude", Status: herdr.StatusDone, Session: "s1"}}}}}
	rs.number(&sumD1, false)
	res1 := h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true, Workspaces: sumD1.Workspaces,
	})
	applyResolvedTurnMarksToWorkspaces(sumD1.Workspaces, res1)

	// Round 2: working -> done (watermark assigns turn_mark="seq:2").
	sumW2 := herdrSummary{T: "herdr", Session: "default", Workspaces: []herdrWorkspace{{ID: "w1", Agents: []herdrAgent{{PaneID: "p1", Agent: "claude", Status: herdr.StatusWorking, Session: "s1"}}}}}
	rs.number(&sumW2, false)
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true, Workspaces: sumW2.Workspaces,
	})
	sumD2 := herdrSummary{T: "herdr", Session: "default", Workspaces: []herdrWorkspace{{ID: "w1", Agents: []herdrAgent{{PaneID: "p1", Agent: "claude", Status: herdr.StatusDone, Session: "s1"}}}}}
	rs.number(&sumD2, false)
	res2 := h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true, Workspaces: sumD2.Workspaces,
	})
	applyResolvedTurnMarksToWorkspaces(sumD2.Workspaces, res2)
	rawD2, _ := json.Marshal(rs.withSeen(sumD2))
	sess.PublishMeta(rawD2)

	if sumD1.Workspaces[0].Agents[0].TurnMark != "seq:1" || sumD2.Workspaces[0].Agents[0].TurnMark != "seq:2" {
		t.Fatalf("expected seq:1 and seq:2 turn_marks, got %q and %q", sumD1.Workspaces[0].Agents[0].TurnMark, sumD2.Workspaces[0].Agents[0].TurnMark)
	}

	deliveries, _, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	var d1 store.InboxDelivery
	for _, d := range deliveries {
		if d.TurnMark == "seq:1" {
			d1 = d
		}
	}
	if d1.ID == 0 {
		t.Fatalf("expected seq:1 delivery in store, got %+v", deliveries)
	}

	// Archiving round 1 (seq:1) while live pane is at round 2 (seq:2) MUST NOT clear round 2 green dot!
	resp := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "mark_done",
		"items":  []map[string]any{{"id": d1.ID, "expected_version": d1.Version}},
	})
	mustStatus(t, resp, http.StatusOK, "mark_done seq:1")
	proj := rs.withSeen(sumD2)
	if proj.Workspaces[0].Agents[0].Status != herdr.StatusDone {
		t.Fatalf("archiving seq:1 MUST NOT clear seq:2 live green dot; got %q", proj.Workspaces[0].Agents[0].Status)
	}
}

// P1-02: legacy POST /api/inbox/mark-outcomes-read MUST ONLY archive the single
// exact matching turn (or newest single row when mark is empty) and NEVER sweep
// older pending deliveries on the same pane.
func TestInboxV2LegacyMarkOutcomesReadDoesNotSweepOlderTurns(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "legacy-sweep-box")
	ctx := t.Context()

	obs := seedObservedHerdrSession(h, uid, hostID, "legacy-sweep-box", "default", herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{{PaneID: "p1", Agent: "claude", Status: herdr.StatusDone, Session: "s1", TurnMark: "term1#3"}},
		}},
	})
	srvKey := obs.Info().InboxServerKey

	baseMs := time.Now().Add(-5 * time.Minute).UnixMilli()
	// Insert 3 pending turns on the same pane: one with empty turn_mark, one term1#2, one term1#3.
	for i, tm := range []string{"", "term1#2", "term1#3"} {
		_, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
			HostID: hostID, ScopeKey: srvKey + "\x00p1", EventKey: fmt.Sprintf("ev-leg-%d", i+1),
			Status: "done", AllowBaselineCreate: true, NowMs: baseMs + int64(i*1000),
			Delivery: store.InboxDelivery{
				Server: srvKey, Pane: "p1", TurnMark: tm, AgentSession: "s1",
				OutcomeKind: store.InboxOutcomeDone, CreatedAt: baseMs + int64(i*1000),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Legacy mark-outcomes-read with empty mark should resolve info.liveTurnMark ("term1#3")
	// and archive ONLY term1#3, leaving both "" and "term1#2" pending!
	resp := alice.do("POST", "/api/inbox/mark-outcomes-read", map[string]any{
		"items": []map[string]any{
			{"host_id": hostID, "server": srvKey, "pane": "p1", "session": "s1", "mark": "", "read_cursor": "s1:term1#3"},
		},
	})
	mustStatus(t, resp, http.StatusOK, "legacy mark-outcomes-read")

	list, counts, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if counts.RecentDone != 1 || counts.PendingDeliveries != 2 {
		t.Fatalf("expected ONLY 1 delivery archived and 2 older turns still pending, got counts=%+v list=%+v", counts, list)
	}
	for _, d := range list {
		if d.TurnMark == "term1#3" && d.State != store.InboxDeliveryStateDone {
			t.Fatalf("expected term1#3 archived, got %+v", d)
		}
		if d.TurnMark != "term1#3" && d.State != store.InboxDeliveryStatePending {
			t.Fatalf("older turn %q MUST NOT be swept by legacy mark-outcomes-read, got %+v", d.TurnMark, d)
		}
	}
}

// P1-03: HostObserver and tmux_watch MUST produce byte-identical canonical
// process identity, turn_mark, and event_key for the same tmux process, and
// HostObserver MUST reset pane state when a new process reuses the pane.
func TestInboxV2HostObserverAndTmuxWatchUnifiedIdentityAndReuse(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "dual-tmux-box")
	ctx := t.Context()

	proc1 := &convoProc{agent: "codex", pid: 4242, start: 987654321, sid: "sess-c1", cwd: "/work", codexTurnState: "complete", codexTurnMark: "turn-abc"}
	paneRec := tmuxPaneRecord{
		SocketPath: "/tmp/tmux-1000/default", ServerPID: "1001", SessionID: "$0", SessionName: "main",
		WindowID: "@1", WindowName: "dev", WindowIndex: 0, PaneID: "%1", PaneIndex: 0,
	}

	// Verify canonical token from tmux_watch matches HostObserver's buildObservedTmuxSummary!
	watchTok := tmuxDeliveryTurnToken(tmuxCanonicalProcIdentity(proc1, paneRec.ServerPID, paneRec.PaneID), proc1.codexTurnMark)
	if watchTok != "4242:987654321#turn-abc" {
		t.Fatalf("unexpected canonical tmux turn token: %q", watchTok)
	}

	obs := &hostObserver{}
	tr := newTmuxSessionTracker()
	now := time.Now()
	matched := map[string]*convoProc{tmuxPaneMatchKey(paneRec.ServerPID, paneRec.PaneID): proc1}

	// Tick 1 (working) -> Tick 2 (complete) on HostObserver.
	proc1Working := *proc1
	proc1Working.codexTurnState = "working"
	proc1Working.codexTurnMark = "turn-prev"
	matchedW := map[string]*convoProc{tmuxPaneMatchKey(paneRec.ServerPID, paneRec.PaneID): &proc1Working}
	_ = obs.buildObservedTmuxSummary(tr, "main", "$0", "1001", paneRec.SocketPath, "box", []tmuxPaneRecord{paneRec}, matchedW, convoLocated{}, now)

	sumObs := obs.buildObservedTmuxSummary(tr, "main", "$0", "1001", paneRec.SocketPath, "box", []tmuxPaneRecord{paneRec}, matched, convoLocated{}, now.Add(2*time.Second))
	obsTok := sumObs.inboxRawMarks["%1"]
	if obsTok != watchTok {
		t.Fatalf("HostObserver turn_mark %q != tmux_watch turn_mark %q", obsTok, watchTok)
	}
	if sumObs.Workspaces[0].Agents[0].TurnMark != watchTok {
		t.Fatalf("expected HostObserver herdrAgent.TurnMark=%q, got %q", watchTok, sumObs.Workspaces[0].Agents[0].TurnMark)
	}

	// Feed BOTH HostObserver and tmux_watch into unified delivery pipeline -> MUST deduplicate to 1 card!
	const tmuxSrv = "tmux:/tmp/tmux-1000/default:$0"
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: tmuxSrv, SourceLabel: "tmux:main", SourceKind: "tmux",
		AllowBaseline: false, Workspaces: sumObs.Workspaces, RawStatusByPane: sumObs.inboxRawStatus, RawMarkByPane: sumObs.inboxRawMarks,
	})
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: tmuxSrv, SourceLabel: "tmux:main", SourceKind: "tmux",
		AllowBaseline: true,
		Workspaces: []herdrWorkspace{{
			ID: "@1", Label: "dev",
			Agents: []herdrAgent{{PaneID: "%1", Agent: "codex", Status: herdr.StatusDone, Session: "sess-c1", Mark: watchTok, TurnMark: watchTok}},
		}},
	})
	deliveries, counts, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if counts.PendingDeliveries != 1 || len(deliveries) != 1 {
		t.Fatalf("dual HostObserver + tmux_watch MUST produce exactly 1 deduplicated delivery, got counts=%+v deliveries=%+v", counts, deliveries)
	}

	// Pane reuse: new process (pid 5555, start 999999999, no codexTurnMark) replaces proc1 in pane %1.
	// HostObserver MUST reset stale occupantID & stale codexTurnMark immediately!
	proc2 := &convoProc{agent: "claude", pid: 5555, start: 999999999, sid: "sess-new", cwd: "/work"}
	matched2 := map[string]*convoProc{tmuxPaneMatchKey(paneRec.ServerPID, paneRec.PaneID): proc2}
	sumReused := obs.buildObservedTmuxSummary(tr, "main", "$0", "1001", paneRec.SocketPath, "box", []tmuxPaneRecord{paneRec}, matched2, convoLocated{}, now.Add(5*time.Second))
	if sumReused.inboxRawMarks["%1"] != "" {
		t.Fatalf("reused pane with new process MUST NOT retain stale codexTurnMark from old process, got %q", sumReused.inboxRawMarks["%1"])
	}
	if tr.panes["%1"].occupantID != tmuxOccupantID(proc2) {
		t.Fatalf("expected refreshed occupantID %q, got %q", tmuxOccupantID(proc2), tr.panes["%1"].occupantID)
	}
}

// P1-04: when 205 deliveries occur on the SAME scope_key and the oldest event A
// is pruned past the 200-done cap, re-reporting A MUST be suppressed by
// inbox_delivery_events AND MUST NOT regress inbox_delivery_watermarks.
func TestInboxV2SameScopePrunedDeliveryNoResurrectionAndNoWatermarkRegress(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "same-scope-box")
	ctx := t.Context()

	base := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	curNow := base
	h.store.SetClock(func() time.Time { return curNow })

	const sameScope = "herdr:/sock:default\x00p1"
	for i := 1; i <= 205; i++ {
		ts := base.Add(time.Duration(i) * time.Second).UnixMilli()
		curNow = time.UnixMilli(ts)
		ek := fmt.Sprintf("herdr:s:p1:term1#%03d", i)
		r, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
			HostID: hostID, ScopeKey: sameScope, EventKey: ek, Status: "done", AllowBaselineCreate: true, NowMs: ts,
			Delivery: store.InboxDelivery{Server: "herdr:/sock:default", Pane: "p1", TurnMark: fmt.Sprintf("term1#%03d", i), OutcomeKind: store.InboxOutcomeDone, CreatedAt: ts},
		})
		if err != nil || !r.Created {
			t.Fatalf("create %d: %+v %v", i, r, err)
		}
		if _, err := h.store.UpdateUserInboxDeliveries(ctx, uid, "mark_done",
			[]store.InboxDeliveryUpdateItem{{ID: r.ID, ExpectedVersion: 1}}, 0, ts+100); err != nil {
			t.Fatalf("mark_done %d: %v", i, err)
		}
	}

	// Advance past 60s Undo grace window and prune so ev #001..#005 are deleted.
	curNow = base.Add(5 * time.Minute)
	if _, err := h.store.PruneUserInboxDeliveries(ctx, uid, curNow.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	_, counts, _ := h.store.ListUserInboxDeliveries(ctx, uid, curNow.UnixMilli(), 200)
	if counts.RecentDone != 200 {
		t.Fatalf("expected 200 done rows remaining, got %+v", counts)
	}

	// Slow observer re-reports pruned event #001 on the SAME scope (watermark is at #205!).
	resurrect, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: sameScope, EventKey: "herdr:s:p1:term1#001", Status: "done", AllowBaselineCreate: true, NowMs: curNow.UnixMilli(),
		Delivery: store.InboxDelivery{Server: "herdr:/sock:default", Pane: "p1", TurnMark: "term1#001", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resurrect.Created || !resurrect.SuppressedByWatermark {
		t.Fatalf("same-scope pruned event #001 MUST NOT resurrect, got %+v", resurrect)
	}

	// Also verify re-reporting an existing older event (#100) does NOT regress
	// watermark away from #205.
	_, err = h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: sameScope, EventKey: "herdr:s:p1:term1#100", Status: "done", AllowBaselineCreate: true, NowMs: curNow.UnixMilli(),
		Delivery: store.InboxDelivery{Server: "herdr:/sock:default", Pane: "p1", TurnMark: "term1#100", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil {
		t.Fatal(err)
	}
	wm, had, err := h.store.ObserveInboxScopeStatus(ctx, uid, hostID, sameScope, "done", curNow.UnixMilli())
	if err != nil || !had || wm.LastEventKey != "herdr:s:p1:term1#205" {
		t.Fatalf("watermark MUST remain at term1#205 without regression, got had=%v wm=%+v err=%v", had, wm, err)
	}
}

// P1-05 & P1-06:
//   - P1-05: abnormal exit after a previously archived failure OR after a new
//     working turn N+1 MUST create a fresh pending abnormal_exit delivery
//     (never silently merging into the old done/earlier failure!).
//   - P1-06: POST /api/exited-agents/seen marks ONLY exit:<inst> read_at > 0,
//     and POST /api/exited-agents/unread resets exit:<inst> read_at = 0!
func TestInboxV2AbnormalExitNoMergeIntoDoneOrNextRoundAndExitedUnread(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "exit-merge-box")
	ctx := t.Context()

	const srv = "herdr:/run/herdr/ex.sock:default"
	code := 137

	// Case A: Round 1 fails and user archives it (state='done'); later the same
	// instance crashes abnormally -> MUST create a new pending abnormal_exit card!
	rFail1, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00p-a", EventKey: "herdr:" + srv + ":p-a:tA#1", Status: "failed", AllowBaselineCreate: true,
		Delivery: store.InboxDelivery{Server: srv, Pane: "p-a", TurnMark: "tA#1", InstanceID: "inst-a", AgentSession: "sess-a", OutcomeKind: store.InboxOutcomeFailed},
	})
	if err != nil || !rFail1.Created {
		t.Fatalf("create round1 fail: %+v %v", rFail1, err)
	}
	if _, err := h.store.UpdateUserInboxDeliveries(ctx, uid, "mark_done",
		[]store.InboxDeliveryUpdateItem{{ID: rFail1.ID, ExpectedVersion: 1}}, 0, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	// Record abnormal exit via exitedAgentManager so we can also test /api/exited-agents/seen & /unread!
	exRecA := store.ExitedAgent{
		OwnerID: uid, HostID: hostID, InstanceID: "inst-a", Backend: "herdr", ServerKey: srv,
		MuxSession: "default", PaneID: "p-a", Agent: "claude", AgentSession: "sess-a",
		ExitCode: &code, ExitSignal: "SIGKILL", ExitAbnormal: true, FailKind: "exit_signal", Round: 1,
	}
	mergedExA, _, persisted := h.srv.exitedAgents.recordExit(ctx, exRecA)
	if !persisted {
		t.Fatal("expected exited agent persisted")
	}

	// Case B: Round 1 fails (still pending), then pane starts Round 2 (working),
	// then crashes abnormally -> MUST NOT merge into Round 1 failure; must create new pending card!
	_, err = h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00p-b", EventKey: "herdr:" + srv + ":p-b:tB#1", Status: "failed", AllowBaselineCreate: true,
		Delivery: store.InboxDelivery{Server: srv, Pane: "p-b", TurnMark: "tB#1", InstanceID: "inst-b", AgentSession: "sess-b", OutcomeKind: store.InboxOutcomeFailed},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = h.store.ObserveInboxScopeStatus(ctx, uid, hostID, srv+"\x00p-b", herdr.StatusWorking, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	h.srv.recordExitedAgentInboxDelivery(store.ExitedAgent{
		OwnerID: uid, HostID: hostID, InstanceID: "inst-b", Backend: "herdr", ServerKey: srv,
		MuxSession: "default", PaneID: "p-b", Agent: "claude", AgentSession: "sess-b",
		ExitCode: &code, ExitSignal: "SIGKILL", ExitAbnormal: true, FailKind: "exit_signal",
	})

	list, counts, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	// Expected: p-a has 1 done (rFail1) + 1 pending (exit:inst-a); p-b has 2 pending (tB#1 + exit:inst-b).
	if counts.RecentDone != 1 || counts.PendingDeliveries != 3 {
		t.Fatalf("expected 1 done + 3 pending deliveries (new abnormal exits not swallowed), got counts=%+v list=%+v", counts, list)
	}
	var exDelivA store.InboxDelivery
	for _, d := range list {
		if d.EventKey == "exit:inst-a" {
			exDelivA = d
		}
	}
	if exDelivA.ID == 0 || exDelivA.State != store.InboxDeliveryStatePending || exDelivA.ReadAt != 0 {
		t.Fatalf("expected fresh pending unread exit:inst-a delivery, got %+v", exDelivA)
	}

	// P1-06: POST /api/exited-agents/seen sets read_at > 0 on exit:inst-a ONLY (never state='done'),
	// then POST /api/exited-agents/unread resets read_at = 0 on exit:inst-a!
	rSeen := alice.do("POST", "/api/exited-agents/seen", map[string]any{
		"instance_id": mergedExA.InstanceID, "host_id": hostID, "round": mergedExA.Round, "session": mergedExA.AgentSession,
	})
	mustStatus(t, rSeen, http.StatusOK, "POST /api/exited-agents/seen")
	byID1, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{exDelivA.ID})
	if byID1[exDelivA.ID].ReadAt <= 0 || byID1[exDelivA.ID].State != store.InboxDeliveryStatePending {
		t.Fatalf("expected exit:inst-a read_at > 0 and state=pending after /exited-agents/seen, got %+v", byID1[exDelivA.ID])
	}

	rUnread := alice.do("POST", "/api/exited-agents/unread", map[string]any{
		"instance_id": mergedExA.InstanceID, "host_id": hostID, "round": mergedExA.Round, "session": mergedExA.AgentSession,
	})
	mustStatus(t, rUnread, http.StatusOK, "POST /api/exited-agents/unread")
	byID2, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{exDelivA.ID})
	if byID2[exDelivA.ID].ReadAt != 0 || byID2[exDelivA.ID].State != store.InboxDeliveryStatePending {
		t.Fatalf("expected exit:inst-a read_at == 0 after /exited-agents/unread, got %+v", byID2[exDelivA.ID])
	}
	if byID2[exDelivA.ID].Version <= byID1[exDelivA.ID].Version {
		t.Fatalf("expected version incremented on unread, got %d -> %d", byID1[exDelivA.ID].Version, byID2[exDelivA.ID].Version)
	}
}

// P1-09: batch archiving 205 items (including unread pending + snoozed items)
// keeps all 205 rows intact within the 60s Undo grace window, and action="restore"
// restores 100% of original state, read_at (including 0), and snoozed_until.
func TestInboxV2Batch205UndoGraceAndExactRestore(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "restore-205-box")
	ctx := t.Context()

	base := time.Date(2027, 1, 1, 15, 0, 0, 0, time.UTC)
	curNow := base
	h.store.SetClock(func() time.Time { return curNow })

	const total = 205
	ids := make([]int64, 0, total)
	snoozeTargetUntil := base.Add(4 * time.Hour).UnixMilli()
	var snoozedID int64

	for i := 1; i <= total; i++ {
		r, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
			HostID: hostID, ScopeKey: fmt.Sprintf("s\x00p-%03d", i), EventKey: fmt.Sprintf("ev-res-%03d", i),
			Status: "done", AllowBaselineCreate: true, NowMs: base.UnixMilli() + int64(i),
			Delivery: store.InboxDelivery{Server: "s", Pane: fmt.Sprintf("p-%03d", i), TurnMark: fmt.Sprintf("t#%d", i), OutcomeKind: store.InboxOutcomeDone, CreatedAt: base.UnixMilli() + int64(i)},
		})
		if err != nil || !r.Created {
			t.Fatalf("create %d: %+v %v", i, r, err)
		}
		ids = append(ids, r.ID)
		if i == 1 {
			snoozedID = r.ID
			if _, err := h.store.UpdateUserInboxDeliveries(ctx, uid, "snooze",
				[]store.InboxDeliveryUpdateItem{{ID: r.ID, ExpectedVersion: 1}}, snoozeTargetUntil, base.UnixMilli()); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Archive all 205 items in one batch (within same second, inside 60s Undo grace window).
	markItems := make([]map[string]any, 0, total)
	for _, id := range ids {
		ver := int64(1)
		if id == snoozedID {
			ver = 2
		}
		markItems = append(markItems, map[string]any{"id": id, "expected_version": ver})
	}
	rDoneAll := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "mark_done",
		"items":  markItems,
	})
	mustStatus(t, rDoneAll, http.StatusOK, "batch mark_done 205 items")
	var doneBody inboxDeliveryUpdateResp
	if err := json.Unmarshal([]byte(rDoneAll.Body), &doneBody); err != nil {
		t.Fatal(err)
	}
	if len(doneBody.Updated) != total || doneBody.Counts.RecentDone != total {
		t.Fatalf("60s Undo grace MUST preserve all %d recently-done rows, got updated=%d counts=%+v", total, len(doneBody.Updated), doneBody.Counts)
	}

	// 3 seconds later (inside 5s Undo window), send action="restore" with exact previous snapshots.
	curNow = base.Add(3 * time.Second)
	restoreItems := make([]map[string]any, 0, len(doneBody.Updated))
	for _, u := range doneBody.Updated {
		restoreItems = append(restoreItems, map[string]any{
			"id":                    u.ID,
			"expected_version":      u.Version,
			"restore_state":         u.PrevState,
			"restore_snoozed_until": u.PrevSnoozedUntil,
			"restore_read_at":       u.PrevReadAt,
		})
	}
	rRestore := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "restore",
		"items":  restoreItems,
	})
	mustStatus(t, rRestore, http.StatusOK, "exact restore 205 items")
	var restoreBody inboxDeliveryUpdateResp
	if err := json.Unmarshal([]byte(rRestore.Body), &restoreBody); err != nil {
		t.Fatal(err)
	}
	if len(restoreBody.Updated) != total || restoreBody.Counts.PendingDeliveries != total-1 || restoreBody.Counts.SnoozedDeliveries != 1 || restoreBody.Counts.RecentDone != 0 {
		t.Fatalf("expected all 205 items restored (204 pending + 1 snoozed), got updated=%d counts=%+v", len(restoreBody.Updated), restoreBody.Counts)
	}

	// Verify unread read_at == 0 and snoozed_until were restored with 100% fidelity.
	allRestored, err := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(allRestored) != total {
		t.Fatalf("expected %d rows in DB after restore, got %d", total, len(allRestored))
	}
	for _, id := range ids {
		d := allRestored[id]
		if d.ReadAt != 0 || d.DoneAt != 0 {
			t.Fatalf("expected restored row %d to have read_at=0 and done_at=0, got %+v", id, d)
		}
		if id == snoozedID {
			if d.State != store.InboxDeliveryStateSnoozed || d.SnoozedUntil != snoozeTargetUntil {
				t.Fatalf("expected snoozed row %d restored with until=%d, got %+v", id, snoozeTargetUntil, d)
			}
		} else if d.State != store.InboxDeliveryStatePending {
			t.Fatalf("expected pending row %d restored, got %+v", id, d)
		}
	}
}
