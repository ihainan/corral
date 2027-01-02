package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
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
	wantMainMark := opaqueTurnMark("term1#7")
	if mainDeliv.ID == 0 || mainDeliv.TurnMark != wantMainMark || mainDeliv.EventKey != "herdr:"+herdrSrv+":p-main:"+wantMainMark {
		t.Fatalf("unexpected initial main delivery: %+v", mainDeliv)
	}
	if mainDeliv.FilesChanged != nil || mainDeliv.LinesAdded != nil || mainDeliv.LinesRemoved != nil {
		t.Fatalf("expected nullable diff stats to be nil initially, got %+v", mainDeliv)
	}
	if _, err := h.store.UpdateUserInboxDeliveries(ctx, uid, "mark_read", []store.InboxDeliveryUpdateItem{{ID: mainDeliv.ID, ExpectedVersion: mainDeliv.Version}}, 0, t0+1000); err != nil {
		t.Fatal(err)
	}

	// First re-report same turnMark with richer metadata ONLY (same outcome_kind=done):
	// must NOT overwrite created_at/read_at/state/version.
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID:         uid,
		HostID:          hostID,
		Server:          herdrSrv,
		SourceLabel:     "herdr:default",
		SourceKind:      "herdr",
		AllowBaseline:   true,
		NowMs:           t0 + 4000,
		RawStatusByPane: map[string]string{"p-main": herdr.StatusDone},
		RawMarkByPane:   map[string]string{"p-main": "term1#7"},
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo", Number: 1,
			Agents: []herdrAgent{
				{
					PaneID:      "p-main",
					Agent:       "claude",
					Status:      herdr.StatusIdle, // projected by withSeen
					Session:     "s-main",
					Title:       "Refactor multi-host connection pool",
					LastSummary: "Pool tests finished.",
					GitLanded:   &GitLandedInfo{Branch: "feat/pool"},
					Since:       t0 + 4000,
				},
			},
		}},
	})
	byIDMeta, err := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{mainDeliv.ID})
	if err != nil {
		t.Fatal(err)
	}
	gotMeta := byIDMeta[mainDeliv.ID]
	if gotMeta.Title != "Refactor multi-host connection pool" || gotMeta.Branch != "feat/pool" || gotMeta.Version != 2 {
		t.Fatalf("metadata-only enrichment must preserve version=2, got %+v", gotMeta)
	}

	// Next re-report with rate_limit severity upgrade: MUST preserve created_at/read_at/state
	// AND increment version (2 -> 3) so stale optimistic locks notice the upgrade.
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
	if got.CreatedAt != t0 || got.ReadAt != t0+1000 || got.State != store.InboxDeliveryStatePending || got.Version != 3 {
		t.Fatalf("severity upgrade must preserve created_at/read_at/state and bump version to 3: got %+v", got)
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

	// 1. Exact-turnMark /seen sync on normal 'done' auto-archives into Recent (state='done', read_at > 0).
	h.srv.syncInboxDeliveryReadFromSeen(ctx, sess, "p1", "term1#10", "s1", "", false, true)
	list1, _, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil || len(list1) != 1 {
		t.Fatalf("expected 1 delivery after /seen, got %+v err=%v", list1, err)
	}
	d1 := list1[0]
	if d1.ReadAt <= 0 || d1.DoneAt <= 0 || d1.State != store.InboxDeliveryStateDone {
		t.Fatalf("viewing normal 'done' via exact-turnMark /seen MUST archive to state='done' with read_at > 0, got %+v", d1)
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

	// Record round N+1 delivery: round N is already archived in Recent, so round N+1
	// creates a fresh unread pending delivery with turn_mark = term1#12.
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr", AllowBaseline: true,
		Workspaces: sum2.Workspaces, RawMarkByPane: map[string]string{"p1": "term1#12"},
	})

	// Stale client trying to archive round N (stale version 1) gets skipped_conflict
	// and MUST NOT mark round N+1 ("term1#12") as seen in live seenRounds!
	respN := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "mark_done",
		"items":  []map[string]any{{"id": d1.ID, "expected_version": 1}},
	})
	mustStatus(t, respN, http.StatusOK, "stale mark_done round N")
	var respNBody inboxDeliveryUpdateResp
	_ = json.Unmarshal([]byte(respN.Body), &respNBody)
	if len(respNBody.SkippedConflict) != 1 || respNBody.SkippedConflict[0] != d1.ID {
		t.Fatalf("expected stale version after archive to return skipped_conflict=[%d], got %+v", d1.ID, respNBody)
	}

	projAfterN := rs.withSeen(sum2)
	if projAfterN.Workspaces[0].Agents[0].Status != herdr.StatusDone {
		t.Fatalf("stale archive of round N MUST NOT clear round N+1 green dot! got status=%q", projAfterN.Workspaces[0].Agents[0].Status)
	}

	// Verify round N stays archived in Recent and round N+1 is pending & unread.
	list2, counts2, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if counts2.PendingDeliveries != 1 || counts2.RecentDone != 1 || len(list2) != 2 {
		t.Fatalf("expected 1 pending delivery (N+1) and 1 done (N), got counts=%+v list=%+v", counts2, list2)
	}
	wantMark2 := opaqueTurnMark("term1#12")
	var d2 *store.InboxDelivery
	for i := range list2 {
		if list2[i].TurnMark == wantMark2 {
			d2 = &list2[i]
			break
		}
	}
	if d2 == nil || d2.ReadAt != 0 || d2.State != store.InboxDeliveryStatePending {
		t.Fatalf("round N+1 delivery should be pending & unread, got %+v", list2)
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

	// 4. New done delivery on a snoozed conversation supersedes in-place while
	//    respecting active snooze (stays snoozed until expiry, live blocked, or failure).
	rWakeByNew, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-rl", EventKey: "ev-rl-2", Status: "done", AllowBaselineCreate: true, NowMs: curNow.Add(time.Minute).UnixMilli(),
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-rl", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !rWakeByNew.Created || rWakeByNew.WokeSnoozed || rWakeByNew.ID != rRL.ID {
		t.Fatalf("expected new done delivery on snoozed pane to supersede in-place without waking snooze, got %+v err=%v", rWakeByNew, err)
	}
	byID2, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rRL.ID})
	if byID2[rRL.ID].State != store.InboxDeliveryStateSnoozed || byID2[rRL.ID].SnoozedUntil != until3d || byID2[rRL.ID].EventKey != "ev-rl-2" {
		t.Fatalf("expected superseded snoozed delivery to stay snoozed until expiry, got %+v", byID2[rRL.ID])
	}
	_, countsBeforeExp, err := h.store.ListUserInboxDeliveries(ctx, uid, curNow.Add(2*time.Minute).UnixMilli(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if countsBeforeExp.PendingDeliveries != 2 || countsBeforeExp.SnoozedDeliveries != 1 {
		t.Fatalf("expected pending=2 snoozed=1 before expiry, got counts=%+v", countsBeforeExp)
	}

	// 5. Advancing clock 4 days past snoozed_until auto-wakes p-rl on GET /api/inbox/state!
	curNow = curNow.Add(4 * 24 * time.Hour)
	stResp := alice.do("GET", "/api/inbox/state", nil)
	mustStatus(t, stResp, http.StatusOK, "GET /api/inbox/state after expiry")
	var stBody inboxStateV2Resp
	_ = json.Unmarshal([]byte(stResp.Body), &stBody)
	if stBody.Counts.SnoozedDeliveries != 0 || stBody.Counts.PendingDeliveries != 3 {
		t.Fatalf("expected expired snooze auto-woken to pending=3 snoozed=0, got counts=%+v", stBody.Counts)
	}
	byID3, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rRL.ID})
	if byID3[rRL.ID].State != store.InboxDeliveryStatePending || byID3[rRL.ID].SnoozedUntil != 0 {
		t.Fatalf("expected rRL woken to pending after expiry, got %+v", byID3[rRL.ID])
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

	wantMarked := opaqueTurnMark("termA#9")
	rawH, err := json.Marshal(wsHerdr[0].Agents)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawH), "termA#9") {
		t.Fatalf("raw terminal mark MUST NOT leak in serialized JSON, got %s", string(rawH))
	}
	if !strings.Contains(string(rawH), `"turn_mark":"`+wantMarked+`"`) || !strings.Contains(string(rawH), `"turn_mark":"seq:1"`) {
		t.Fatalf("expected serialized opaque turn_mark (%q) and seq:1 for herdr agents, got %s", wantMarked, string(rawH))
	}
	deliveries, _, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	byPane := map[string]store.InboxDelivery{}
	for _, d := range deliveries {
		byPane[d.Pane] = d
	}
	if byPane["p-marked"].TurnMark != wantMarked || byPane["p-seq"].TurnMark != "seq:1" {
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
	if len(deliveries) != 1 || deliveries[0].TurnMark != "seq:2" || deliveries[0].Version != 2 {
		t.Fatalf("expected single superseded seq:2 delivery at version=2, got %+v", deliveries)
	}
	dCur := deliveries[0]

	// 1. Stale client archiving round 1 (version=1) while live pane is at round 2 (seq:2, version=2)
	//    gets skipped_conflict and MUST NOT clear round 2 green dot!
	respStale := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "mark_done",
		"items":  []map[string]any{{"id": dCur.ID, "expected_version": int64(1)}},
	})
	mustStatus(t, respStale, http.StatusOK, "stale mark_done version 1")
	proj := rs.withSeen(sumD2)
	if proj.Workspaces[0].Agents[0].Status != herdr.StatusDone {
		t.Fatalf("stale archive MUST NOT clear seq:2 live green dot; got %q", proj.Workspaces[0].Agents[0].Status)
	}

	// 2. Archiving a distinct older session's delivery (seq:1) on the same pane
	//    while live pane is at round 2 (seq:2) ALSO MUST NOT clear seq:2 green dot!
	rOther, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p1:s0", EventKey: "herdr:" + srvKey + ":p1:s0:seq1",
		Status: "done", AllowBaselineCreate: true,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p1", TurnMark: "seq:1", AgentSession: "s0", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !rOther.Created {
		t.Fatalf("seed distinct session seq:1: %+v %v", rOther, err)
	}
	resp := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "mark_done",
		"items":  []map[string]any{{"id": rOther.ID, "expected_version": int64(1)}},
	})
	mustStatus(t, resp, http.StatusOK, "mark_done distinct session seq:1")
	proj2 := rs.withSeen(sumD2)
	if proj2.Workspaces[0].Agents[0].Status != herdr.StatusDone {
		t.Fatalf("archiving seq:1 MUST NOT clear seq:2 live green dot; got %q", proj2.Workspaces[0].Agents[0].Status)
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

	wantLegacyMark := opaqueTurnMark("term1#3")
	obs := seedObservedHerdrSession(h, uid, hostID, "legacy-sweep-box", "default", herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{{PaneID: "p1", Agent: "claude", Status: herdr.StatusDone, Session: "s1", TurnMark: wantLegacyMark}},
		}},
	})
	srvKey := obs.Info().InboxServerKey

	baseMs := time.Now().Add(-5 * time.Minute).UnixMilli()
	// Insert 3 pending deliveries from distinct sessions on the same pane: "", term1#2, and term1#3.
	legSessions := []string{"s-old-1", "s-old-2", "s1"}
	for i, tm := range []string{"", opaqueTurnMark("term1#2"), wantLegacyMark} {
		_, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
			HostID: hostID, ScopeKey: srvKey + "\x00p1", EventKey: fmt.Sprintf("ev-leg-%d", i+1),
			Status: "done", AllowBaselineCreate: true, NowMs: baseMs + int64(i*1000),
			Delivery: store.InboxDelivery{
				Server: srvKey, Pane: "p1", TurnMark: tm, AgentSession: legSessions[i],
				OutcomeKind: store.InboxOutcomeDone, CreatedAt: baseMs + int64(i*1000),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Legacy mark-outcomes-read with empty mark should resolve info.liveTurnMark (wantLegacyMark)
	// and archive ONLY wantLegacyMark, leaving both "" and term1#2 pending!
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
		if d.TurnMark == wantLegacyMark && d.State != store.InboxDeliveryStateDone {
			t.Fatalf("expected %q archived, got %+v", wantLegacyMark, d)
		}
		if d.TurnMark != wantLegacyMark && d.State != store.InboxDeliveryStatePending {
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
	wantOpaqueTok := opaqueTurnMark(watchTok)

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
	if obsTok != wantOpaqueTok {
		t.Fatalf("HostObserver turn_mark %q != tmux_watch opaque turn_mark %q", obsTok, wantOpaqueTok)
	}
	if sumObs.Workspaces[0].Agents[0].TurnMark != wantOpaqueTok {
		t.Fatalf("expected HostObserver herdrAgent.TurnMark=%q, got %q", wantOpaqueTok, sumObs.Workspaces[0].Agents[0].TurnMark)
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
	wm, had, _, err := h.store.ObserveInboxScopeStatus(ctx, uid, hostID, sameScope, "done", curNow.UnixMilli())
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
	_, _, _, err = h.store.ObserveInboxScopeStatus(ctx, uid, hostID, srv+"\x00p-b", herdr.StatusWorking, time.Now().UnixMilli())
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

// P1-R2-01 + unmarked dual-observer dedup:
//   - Multiple unmarked tmux_watch rounds (working -> done -> repeated scans ->
//     working -> done) MUST emit seq:1 for round 1 and seq:2 for round 2 without
//     mutating tmuxPaneState or leaking seq:1 into round 2!
//   - HostObserver and tmux_watch reporting the same unmarked pane (even with
//     different InstanceID/TerminalID) MUST deduplicate to a single delivery.
func TestInboxV2TmuxUnmarkedMultiRoundAndDualObserverDedup(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "tmux-unmarked-box")
	ctx := t.Context()

	sess := &term.Session{
		ID: "tmux-unm-sess", OwnerID: uid, HostID: hostID, HostName: "tmux-unmarked-box", HostConfig: "cfg-unm",
		Persistence: store.PersistTmux, TmuxSession: "dev",
	}
	sess.SetTmuxIdentity("$0", "900", "/tmp/tmux-1000/default")
	srvKey := sess.Info().InboxServerKey
	ws := &tmuxWatchedSession{sess: sess, tracker: newTmuxSessionTracker()}

	pubTmux := func(seq uint64, status, title, instID, termID string) tmuxSummary {
		raw, err := json.Marshal(tmuxSummary{
			T: "tmux", Session: "dev", SessionID: "$0", ServerPID: "900", SocketPath: "/tmp/tmux-1000/default",
			Workspaces: []herdrWorkspace{{
				ID: "@1", Label: "work",
				Agents: []herdrAgent{{
					PaneID: "%1", Agent: "claude", Status: status, Title: title,
					Session: "s-unm", InstanceID: instID, TerminalID: termID,
				}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		ws.publishMeta(seq, raw, h.srv.events)
		var out tmuxSummary
		if err := json.Unmarshal(sess.Info().Meta, &out); err != nil {
			t.Fatalf("unmarshal published meta: %v", err)
		}
		return out
	}

	// Round 1: working -> done (published meta gets turn_mark="seq:1").
	mW1 := pubTmux(1, herdr.StatusWorking, "Working 1", "inst-w", "900:%1:100:1")
	if mW1.Workspaces[0].Agents[0].TurnMark != "" {
		t.Fatalf("active working unmarked pane should not emit stale seq turn_mark, got %q", mW1.Workspaces[0].Agents[0].TurnMark)
	}
	mD1 := pubTmux(2, herdr.StatusDone, "Done 1", "inst-w", "900:%1:100:1")
	if mD1.Workspaces[0].Agents[0].TurnMark != "seq:1" {
		t.Fatalf("expected round 1 published turn_mark=seq:1, got %q", mD1.Workspaces[0].Agents[0].TurnMark)
	}
	// Repeated scan + HostObserver reporting same round with different InstanceID/TerminalID MUST NOT duplicate!
	mD1Again := pubTmux(3, herdr.StatusDone, "Done 1", "inst-w", "900:%1:100:1")
	if mD1Again.Workspaces[0].Agents[0].TurnMark != "seq:1" {
		t.Fatalf("expected repeated done scan to keep turn_mark=seq:1, got %q", mD1Again.Workspaces[0].Agents[0].TurnMark)
	}
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "tmux:dev", SourceKind: "tmux", AllowBaseline: false,
		Workspaces: []herdrWorkspace{{
			ID: "@1", Label: "work",
			Agents: []herdrAgent{{PaneID: "%1", Agent: "claude", Status: herdr.StatusDone, Session: "s-unm", InstanceID: "", TerminalID: "obs-term"}},
		}},
	})
	// Feeding back a previously resolved "seq:1" as TurnMark on round 2 MUST NEVER reuse seq:1!
	_ = pubTmux(4, herdr.StatusWorking, "Working 2", "inst-w", "900:%1:100:1")
	mD2 := pubTmux(5, herdr.StatusDone, "Done 2", "inst-w", "900:%1:100:1")
	if mD2.Workspaces[0].Agents[0].TurnMark != "seq:2" {
		t.Fatalf("expected round 2 published turn_mark=seq:2 (not reusing seq:1), got %q", mD2.Workspaces[0].Agents[0].TurnMark)
	}

	deliveries, counts, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if counts.PendingDeliveries != 1 || len(deliveries) != 1 {
		t.Fatalf("expected 1 superseded delivery (seq:2) for same conversation, got counts=%+v deliveries=%+v", counts, deliveries)
	}
	wantKey2 := "tmux:" + srvKey + ":%1:seq2"
	if deliveries[0].EventKey != wantKey2 || deliveries[0].TurnMark != "seq:2" || deliveries[0].Version != 2 {
		t.Fatalf("expected superseded seq:2 delivery with watcher-independent event_key %q and version=2, got %+v", wantKey2, deliveries[0])
	}
}

// P1-R2-02: heterogeneous ExitedAgent.ServerKey ("tmux\x00cfg\x00sock\x00pid")
// crashing during round N+1 (while round N snoozed failure exists under canonical
// server "tmux:/sock:$0") MUST NOT merge into round N's snoozed failure!
func TestInboxV2AbnormalExitHeterogeneousServerKeyNextRoundNoMerge(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "hetero-exit-box")
	ctx := t.Context()

	const sock = "/tmp/tmux-1000/default"
	const canonSrv = "tmux:" + sock + ":$0"
	nowMs := h.store.Now().UnixMilli()

	// Round N fails and user snoozes it.
	rFail, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: canonSrv + "\x00%1", EventKey: "tmux:" + canonSrv + ":%1:seq1",
		Status: "failed", AllowBaselineCreate: true, NowMs: nowMs,
		Delivery: store.InboxDelivery{
			Server: canonSrv, Pane: "%1", TurnMark: "seq:1",
			InstanceID: "inst-het-1", AgentSession: "sess-het", OutcomeKind: store.InboxOutcomeFailed,
		},
	})
	if err != nil || !rFail.Created {
		t.Fatalf("create round N fail: %+v %v", rFail, err)
	}
	if _, err := h.store.UpdateUserInboxDeliveries(ctx, uid, "snooze",
		[]store.InboxDeliveryUpdateItem{{ID: rFail.ID, ExpectedVersion: 1}},
		nowMs+3600_000, nowMs); err != nil {
		t.Fatal(err)
	}

	// Round N+1 starts working under canonical server watermark.
	if _, _, _, err := h.store.ObserveInboxScopeStatus(ctx, uid, hostID, canonSrv+"\x00%1", herdr.StatusWorking, nowMs+1000); err != nil {
		t.Fatal(err)
	}

	// Now process crashes with heterogeneous internal ServerKey ("tmux\x00cfg\x00<sock>\x001001").
	code := 137
	h.srv.recordExitedAgentInboxDelivery(store.ExitedAgent{
		OwnerID: uid, HostID: hostID, InstanceID: "inst-het-1",
		Backend: store.PersistTmux, ServerKey: tmuxSeenServerKey("cfg-1", sock, "1001"),
		MuxSession: "main", SessionID: "$0", PaneID: "%1", Agent: "claude", AgentSession: "sess-het",
		ExitCode: &code, ExitSignal: "SIGKILL", ExitAbnormal: true, FailKind: "exit_signal",
	})

	list, counts, err := h.store.ListUserInboxDeliveries(ctx, uid, nowMs+2000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if counts.PendingDeliveries != 1 || counts.SnoozedDeliveries != 1 || len(list) != 2 {
		t.Fatalf("expected brand-new pending abnormal_exit while older snoozed failure stays snoozed (pending=1 snoozed=1), got counts=%+v list=%+v", counts, list)
	}
	foundNewExit := false
	for _, d := range list {
		if d.EventKey == "exit:inst-het-1" {
			foundNewExit = true
			if d.Server != canonSrv {
				t.Fatalf("expected canonical server %q on exited delivery, got %q", canonSrv, d.Server)
			}
		}
	}
	if !foundNewExit {
		t.Fatalf("expected standalone exit:inst-het-1 card, got %+v", list)
	}
}

// P1-R2-03: when a same-turn abnormal exit merges into an existing unarchived
// failure delivery, its turn_mark becomes "exit:<inst>" so /exited-agents/seen
// and /exited-agents/unread bidirectionally sync read_at without touching earlier turns.
func TestInboxV2MergedAbnormalExitSeenUnreadBidirectionalSync(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "merged-ex-sync-box")
	ctx := t.Context()

	const srv = "herdr:/run/herdr/ms.sock:default"
	// Older failure from an earlier session on the same pane (must NOT be touched!).
	rOld, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00p1", EventKey: "herdr:" + srv + ":p1:old1", Status: "failed", AllowBaselineCreate: true,
		Delivery: store.InboxDelivery{Server: srv, Pane: "p1", TurnMark: opaqueTurnMark("old1"), InstanceID: "inst-merge-sync", AgentSession: "s0", OutcomeKind: store.InboxOutcomeFailed},
	})
	if err != nil || !rOld.Created {
		t.Fatalf("create old fail: %+v %v", rOld, err)
	}
	// Current turn fails (still pending, latest event_key on scope).
	rCur, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00p1", EventKey: "herdr:" + srv + ":p1:cur2", Status: "failed", AllowBaselineCreate: true,
		Delivery: store.InboxDelivery{Server: srv, Pane: "p1", TurnMark: opaqueTurnMark("cur2"), InstanceID: "inst-merge-sync", AgentSession: "s1", OutcomeKind: store.InboxOutcomeFailed},
	})
	if err != nil || !rCur.Created {
		t.Fatalf("create cur fail: %+v %v", rCur, err)
	}

	// Same-turn abnormal exit merges into rCur and updates rCur.TurnMark -> "exit:inst-merge-sync".
	code := 137
	mergedEx, _, persisted := h.srv.exitedAgents.recordExit(ctx, store.ExitedAgent{
		OwnerID: uid, HostID: hostID, InstanceID: "inst-merge-sync", Backend: "herdr", ServerKey: srv,
		MuxSession: "default", PaneID: "p1", Agent: "claude", AgentSession: "s1",
		ExitCode: &code, ExitSignal: "SIGKILL", ExitAbnormal: true, FailKind: "exit_signal", Round: 1,
	})
	if !persisted {
		t.Fatal("expected exited agent persisted")
	}

	byID0, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rOld.ID, rCur.ID})
	if byID0[rCur.ID].TurnMark != "exit:inst-merge-sync" {
		t.Fatalf("expected merged failure card turn_mark=exit:inst-merge-sync, got %+v", byID0[rCur.ID])
	}

	// Mark exited agent seen -> rCur.ReadAt > 0 while rOld.ReadAt remains 0!
	mustStatus(t, alice.do("POST", "/api/exited-agents/seen", map[string]any{
		"instance_id": mergedEx.InstanceID, "host_id": hostID, "round": mergedEx.Round, "session": mergedEx.AgentSession,
	}), http.StatusOK, "exited seen on merged card")
	byID1, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rOld.ID, rCur.ID})
	if byID1[rCur.ID].ReadAt <= 0 || byID1[rOld.ID].ReadAt != 0 {
		t.Fatalf("expected ONLY merged card read_at > 0 and old card untouched, got old=%+v cur=%+v", byID1[rOld.ID], byID1[rCur.ID])
	}

	// Mark exited agent unread -> rCur.ReadAt resets to 0!
	mustStatus(t, alice.do("POST", "/api/exited-agents/unread", map[string]any{
		"instance_id": mergedEx.InstanceID, "host_id": hostID, "round": mergedEx.Round, "session": mergedEx.AgentSession,
	}), http.StatusOK, "exited unread on merged card")
	byID2, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rCur.ID})
	if byID2[rCur.ID].ReadAt != 0 {
		t.Fatalf("expected merged card read_at reset to 0 on /exited-agents/unread, got %+v", byID2[rCur.ID])
	}
}

// P1-R2-05: action="restore" targeting state="snoozed" MUST automatically
// downgrade to state="pending", snoozed_until=0 when the live pane is currently blocked.
func TestInboxV2RestoreSnoozedDowngradesWhenLiveBlocked(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "restore-blk-box")
	ctx := t.Context()

	obs := seedObservedHerdrSession(h, uid, hostID, "restore-blk-box", "default", herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{{PaneID: "p-blk", Agent: "claude", Status: herdr.StatusDone, Session: "s1"}},
		}},
	})
	srvKey := obs.Info().InboxServerKey
	nowMs := h.store.Now().UnixMilli()
	untilMs := nowMs + 2*3600_000

	r, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-blk", EventKey: "ev-res-blk", Status: "done", AllowBaselineCreate: true, NowMs: nowMs,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-blk", TurnMark: "seq:1", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !r.Created {
		t.Fatalf("create delivery: %+v %v", r, err)
	}
	// Snooze then archive.
	mustStatus(t, alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "snooze", "until_ms": untilMs,
		"items": []map[string]any{{"id": r.ID, "expected_version": 1}},
	}), http.StatusOK, "snooze before block")
	mustStatus(t, alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "mark_done",
		"items":  []map[string]any{{"id": r.ID, "expected_version": 2}},
	}), http.StatusOK, "mark_done")

	// Live pane transitions to StatusBlocked!
	rawBlk, _ := json.Marshal(herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{{PaneID: "p-blk", Agent: "claude", Status: herdr.StatusBlocked, Session: "s1"}},
		}},
	})
	obs.PublishMeta(rawBlk)

	// Undo tries to restore state="snoozed" -> MUST downgrade to state="pending", snoozed_until=0!
	resp := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "restore",
		"items": []map[string]any{{
			"id": r.ID, "expected_version": 3,
			"restore_state": "snoozed", "restore_snoozed_until": untilMs, "restore_read_at": 0,
		}},
	})
	mustStatus(t, resp, http.StatusOK, "restore snoozed while blocked")

	byID, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{r.ID})
	if byID[r.ID].State != store.InboxDeliveryStatePending || byID[r.ID].SnoozedUntil != 0 {
		t.Fatalf("restore of snoozed item while live pane is blocked MUST downgrade to pending/0, got %+v", byID[r.ID])
	}
}

// P1-R2-07: repeated legacy POST /api/inbox/mark-outcomes-read retries with
// empty mark (e.g. offline host) and identical read_cursor MUST be idempotent
// and NEVER consume older pending deliveries on subsequent retries.
func TestInboxV2LegacyMarkOutcomesReadEmptyMarkRetryIdempotent(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "retry-idem-box")
	ctx := t.Context()

	const srv = "herdr:/run/herdr/offline.sock:default"
	baseMs := time.Now().Add(-5 * time.Minute).UnixMilli()
	// Host has NO live observed session (offline) and 3 historical pending deliveries from distinct instances on p1.
	for i := 1; i <= 3; i++ {
		_, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
			HostID: hostID, ScopeKey: srv + "\x00p1", EventKey: fmt.Sprintf("ev-retry-%d", i),
			Status: "done", AllowBaselineCreate: true, NowMs: baseMs + int64(i*1000),
			Delivery: store.InboxDelivery{
				Server: srv, Pane: "p1", TurnMark: fmt.Sprintf("seq:%d", i), InstanceID: fmt.Sprintf("inst-retry-%d", i),
				OutcomeKind: store.InboxOutcomeDone, CreatedAt: baseMs + int64(i*1000),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	reqBody := map[string]any{
		"items": []map[string]any{
			{"host_id": hostID, "server": srv, "pane": "p1", "session": "s1", "mark": "", "read_cursor": "s1:cursor-3"},
		},
	}
	// First call archives ONLY the newest single pending delivery (seq:3).
	mustStatus(t, alice.do("POST", "/api/inbox/mark-outcomes-read", reqBody), http.StatusOK, "first legacy call")
	// Duplicate retry with identical read_cursor MUST NOT archive seq:2!
	mustStatus(t, alice.do("POST", "/api/inbox/mark-outcomes-read", reqBody), http.StatusOK, "duplicate legacy retry")

	_, counts, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if counts.RecentDone != 1 || counts.PendingDeliveries != 2 {
		t.Fatalf("duplicate empty-mark retry MUST NOT consume older pending turns; want done=1 pending=2, got %+v", counts)
	}
}

// P1-R3-01: when an unmarked pane completes round 1 (seq:1), starts round 2
// (working), and is interrupted/aborted back to idle without creating a new
// delivery, the watermark seq MUST advance to 2 so round 2 NEVER reuses seq:1
// (even after the interrupted flag clears back to plain idle).
func TestInboxV2R3InterruptedRoundAdvancesSeqAndNeverReusesPriorMark(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "r3-int-box")

	const srv = "tmux:/tmp/tmux-1000/r3:$0"
	// Round 1: working -> done (gets seq:1).
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srv, SourceLabel: "tmux:dev", SourceKind: "tmux",
		Workspaces: []herdrWorkspace{{ID: "@1", Agents: []herdrAgent{{PaneID: "%1", Agent: "claude", Status: herdr.StatusWorking, Session: "s1"}}}},
	})
	m1 := h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srv, SourceLabel: "tmux:dev", SourceKind: "tmux",
		Workspaces: []herdrWorkspace{{ID: "@1", Agents: []herdrAgent{{PaneID: "%1", Agent: "claude", Status: herdr.StatusDone, Session: "s1"}}}},
	})
	if m1["%1"] != "seq:1" {
		t.Fatalf("expected round 1 turn_mark=seq:1, got %q", m1["%1"])
	}

	// Round 2: working -> interrupted (no delivery) -> plain idle.
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srv, SourceLabel: "tmux:dev", SourceKind: "tmux",
		Workspaces: []herdrWorkspace{{ID: "@1", Agents: []herdrAgent{{PaneID: "%1", Agent: "claude", Status: herdr.StatusWorking, Session: "s1"}}}},
	})
	mInt := h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srv, SourceLabel: "tmux:dev", SourceKind: "tmux",
		Workspaces: []herdrWorkspace{{ID: "@1", Agents: []herdrAgent{{PaneID: "%1", Agent: "claude", Status: herdr.StatusIdle, Interrupted: true, Session: "s1"}}}},
	})
	if mInt["%1"] == "seq:1" {
		t.Fatalf("interrupted round 2 MUST NOT reuse round 1 seq:1, got %q", mInt["%1"])
	}
	mIdle := h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srv, SourceLabel: "tmux:dev", SourceKind: "tmux",
		Workspaces: []herdrWorkspace{{ID: "@1", Agents: []herdrAgent{{PaneID: "%1", Agent: "claude", Status: herdr.StatusIdle, Session: "s1"}}}},
	})
	if mIdle["%1"] != "seq:2" {
		t.Fatalf("idle after interrupted round 2 MUST stay at seq:2 (never reverting to seq:1), got %q", mIdle["%1"])
	}
}

// P1-R3-02: when latest delivery seq:3 is already read (read_at > 0) and older
// delivery seq:2 is still unread (read_at == 0), calling /seen on the pane MUST
// NOT skip seq:3 and mark seq:2 as read!
func TestInboxV2R3SeenDoesNotSkipReadLatestTurnToMarkOlderTurn(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "r3-seen-box")
	ctx := t.Context()

	sess := &term.Session{
		ID: "tmux-r3-seen", OwnerID: uid, HostID: hostID, HostName: "r3-seen-box", HostConfig: "cfg-r3",
		Persistence: store.PersistTmux, TmuxSession: "dev",
	}
	sess.SetTmuxIdentity("$0", "901", "/tmp/tmux-1000/r3s")
	srv := sess.Info().InboxServerKey

	baseMs := h.store.Now().UnixMilli() - 10_000
	r2, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00%1", EventKey: "tmux:" + srv + ":%1:seq2", Status: "done", AllowBaselineCreate: true, NowMs: baseMs,
		Delivery: store.InboxDelivery{Server: srv, Pane: "%1", TurnMark: "seq:2", InstanceID: "inst-old", OutcomeKind: store.InboxOutcomeDone, CreatedAt: baseMs},
	})
	if err != nil || !r2.Created {
		t.Fatalf("create seq:2: %+v %v", r2, err)
	}
	// Advance watermark through working -> done for seq:3 (new instance/session on same pane).
	_, _, _, _ = h.store.ObserveInboxScopeStatus(ctx, uid, hostID, srv+"\x00%1", herdr.StatusWorking, baseMs+1000)
	r3, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00%1", EventKey: "", EventKeyPrefix: "tmux:" + srv + ":%1", Status: "done", AllowBaselineCreate: true, NowMs: baseMs + 2000,
		Delivery: store.InboxDelivery{Server: srv, Pane: "%1", AgentSession: "s1", InstanceID: "inst-new", OutcomeKind: store.InboxOutcomeDone, CreatedAt: baseMs + 2000},
	})
	if err != nil || !r3.Created {
		t.Fatalf("create seq:3: %+v %v", r3, err)
	}

	// Mark latest (r3) read once via /seen with empty turnMark, then call /seen AGAIN
	// (both via watermark resolution AND direct empty-turnMark store fallback).
	// P1-6: empty turnMark synthesizing seq:3 MUST only set read_at and NEVER archive r3!
	h.srv.syncInboxDeliveryReadFromSeen(ctx, sess, "%1", "", "s1", "", false, true)
	h.srv.syncInboxDeliveryReadFromSeen(ctx, sess, "%1", "", "s1", "", false, true)
	if _, err := h.store.MarkInboxDeliveryReadByTurn(ctx, uid, hostID, srv, "%1", "", "s1", "", false, false, baseMs+5000); err != nil {
		t.Fatal(err)
	}

	byID, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{r2.ID, r3.ID})
	if byID[r3.ID].ReadAt <= 0 || byID[r3.ID].State != store.InboxDeliveryStatePending {
		t.Fatalf("expected latest delivery r3 marked read while staying state='pending' on empty-turnMark /seen, got %+v", byID[r3.ID])
	}
	if byID[r2.ID].ReadAt != 0 || byID[r2.ID].State != store.InboxDeliveryStatePending {
		t.Fatalf("older unread delivery r2 MUST NOT be marked read when latest r3 is already read, got %+v", byID[r2.ID])
	}
}

// P1-R3-03: duplicate empty-mark items inside the SAME POST /api/inbox/mark-outcomes-read
// batch MUST atomically deduplicate and archive ONLY 1 newest pending delivery.
func TestInboxV2R3LegacyMarkOutcomesReadSameBatchDedup(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "r3-batch-dedup-box")
	ctx := t.Context()

	const srv = "herdr:/run/herdr/offline-r3.sock:default"
	baseMs := time.Now().Add(-5 * time.Minute).UnixMilli()
	for i := 1; i <= 3; i++ {
		_, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
			HostID: hostID, ScopeKey: srv + "\x00p1", EventKey: fmt.Sprintf("ev-bdup-%d", i),
			Status: "done", AllowBaselineCreate: true, NowMs: baseMs + int64(i*1000),
			Delivery: store.InboxDelivery{
				Server: srv, Pane: "p1", TurnMark: fmt.Sprintf("seq:%d", i), InstanceID: fmt.Sprintf("inst-bdup-%d", i),
				OutcomeKind: store.InboxOutcomeDone, CreatedAt: baseMs + int64(i*1000),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Send TWO identical empty-mark items for the same pane in ONE request batch!
	resp := alice.do("POST", "/api/inbox/mark-outcomes-read", map[string]any{
		"items": []map[string]any{
			{"host_id": hostID, "server": srv, "pane": "p1", "session": "s1", "mark": "", "read_cursor": "s1:same-batch"},
			{"host_id": hostID, "server": srv, "pane": "p1", "session": "s1", "mark": "", "read_cursor": "s1:same-batch"},
		},
	})
	mustStatus(t, resp, http.StatusOK, "same-batch duplicate legacy items")

	_, counts, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if counts.RecentDone != 1 || counts.PendingDeliveries != 2 {
		t.Fatalf("same-batch duplicate empty-mark items MUST archive ONLY 1 newest pending row; want done=1 pending=2, got %+v", counts)
	}
}

// Live-host defect 1: herdr emits working -> idle (never StatusDone) for its
// internal FocusedPane. Verify:
//   - initial static idle NEVER creates a delivery
//   - two consecutive working -> idle rounds (StateSeq 10 and 12) create 2
//     distinct pending deliveries with distinct opaque turn_marks
//   - when the pane is actively watched in a browser, read_at is set while
//     state remains pending
//   - an interrupted working -> idle round NEVER creates a delivery
func TestInboxV2FocusedPaneWorkingToIdleRecordsDeliveries(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "fg-pane-box")
	ctx := t.Context()

	const sockPath = "/run/herdr/fg.sock"
	sess := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID: uid, HostID: hostID, HostName: "fg-pane-box",
		Persistence: store.PersistHerdr, MuxSession: "default", HerdrSession: "default",
		HerdrSocketPath: sockPath, SourceLabel: "herdr:default",
		IdentityTuple: term.ObservedIdentity{
			HostID: hostID, MuxKind: store.PersistHerdr, SocketPath: sockPath, SessionID: "default", SessionName: "default",
		},
	})
	srvKey := sess.Info().InboxServerKey
	rs := newSeenRounds(nil, nil)
	focusedDone := newHerdrFocusedDoneTracker()

	runStep := func(pane herdr.Pane, interrupted bool, tr *herdr.Transition) map[string]string {
		if tr != nil {
			focusedDone.recordTransition(*tr)
			rs.changed(tr.Pane.ID, tr.To, agentSession(tr.Pane))
		}
		sum := herdrSummary{
			T: "herdr", Session: "default",
			Workspaces: []herdrWorkspace{{
				ID: "w1", Label: "app",
				Agents: []herdrAgent{{
					PaneID:      pane.ID,
					Agent:       pane.Agent,
					Status:      pane.AgentStatus,
					Session:     agentSession(pane),
					Title:       pane.Title,
					Mark:        statusMark(pane),
					TurnMark:    opaqueTurnMark(statusMark(pane)),
					Interrupted: interrupted,
				}},
			}},
		}
		rs.number(&sum, false)
		rawStatusByPane := map[string]string{pane.ID: pane.AgentStatus}
		rawMarkByPane := map[string]string{}
		if m := statusMark(pane); m != "" {
			rawMarkByPane[pane.ID] = opaqueTurnMark(m)
		}
		told := rs.withSeen(sum)
		told.Workspaces[0].Agents[0].Interrupted = interrupted
		var focusedCompleted map[string]string
		for _, ws := range told.Workspaces {
			for _, ag := range ws.Agents {
				if ag.Status == herdr.StatusIdle {
					if mk, ok := focusedDone.consume(ag.PaneID); ok {
						if !ag.Interrupted && !rs.isPriorSeenOrSuppressed(ag.PaneID, ag.Round, ag.Session, ag.Mark) {
							rawStatusByPane[ag.PaneID] = herdr.StatusDone
							if mk != "" && mk != "__wm__" && rawMarkByPane[ag.PaneID] == "" {
								rawMarkByPane[ag.PaneID] = mk
							}
							focusedCompleted = map[string]string{ag.PaneID: ag.Session}
						}
					}
				}
			}
		}
		resolved := h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
			OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
			AllowBaseline: true, Workspaces: told.Workspaces, RawStatusByPane: rawStatusByPane, RawMarkByPane: rawMarkByPane,
		})
		for pid, agSess := range focusedCompleted {
			if h.srv.paneWatched(sess.ID, pid) {
				h.srv.syncInboxDeliveryReadFromSeen(ctx, sess, pid, resolved[pid], agSess, "", false, false)
			}
		}
		return resolved
	}

	sessInfo := &herdr.AgentSessionInfo{Value: "s-agy"}

	// 1. Initial static idle -> MUST NOT create any delivery.
	runStep(herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusIdle, AgentSession: sessInfo, TerminalID: "term_fg", StateSeq: 5}, false, nil)
	_, c0, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if c0.PendingDeliveries != 0 {
		t.Fatalf("initial static idle MUST NOT fabricate delivery, got %+v", c0)
	}

	// 2. Round 1: working -> idle (FocusedPane skips StatusDone), unwatched.
	pWork1 := herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusWorking, AgentSession: sessInfo, TerminalID: "term_fg", StateSeq: 9}
	runStep(pWork1, false, &herdr.Transition{Pane: pWork1, From: herdr.StatusIdle, To: herdr.StatusWorking})
	pIdle1 := herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusIdle, AgentSession: sessInfo, TerminalID: "term_fg", StateSeq: 10, Title: "Round 1"}
	runStep(pIdle1, false, &herdr.Transition{Pane: pIdle1, From: herdr.StatusWorking, To: herdr.StatusIdle})

	// 3. Round 2: working -> idle while user IS watching the pane (paneWatched == true) ->
	//    R2-P1-2: focusedCompletedPanes passes allowAutoArchive=false so it sets read_at > 0
	//    while keeping state='pending' (since /inbox split-pane preview also sets paneWatched!).
	h.srv.looks.note(sess.ID, "w1:p1", "look-test-1234")
	pWork2 := herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusWorking, AgentSession: sessInfo, TerminalID: "term_fg", StateSeq: 11}
	runStep(pWork2, false, &herdr.Transition{Pane: pWork2, From: herdr.StatusIdle, To: herdr.StatusWorking})
	pIdle2 := herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusIdle, AgentSession: sessInfo, TerminalID: "term_fg", StateSeq: 12, Title: "Round 2"}
	runStep(pIdle2, false, &herdr.Transition{Pane: pIdle2, From: herdr.StatusWorking, To: herdr.StatusIdle})

	wantM2 := opaqueTurnMark("term_fg#12")
	listMid, countsMid, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if countsMid.PendingDeliveries != 1 || countsMid.RecentDone != 0 || len(listMid) != 1 {
		t.Fatalf("R2-P1-2: watched focusedCompletedPanes must keep round 2 pending (read_at > 0), got counts=%+v list=%+v", countsMid, listMid)
	}
	if listMid[0].TurnMark != wantM2 || listMid[0].ReadAt <= 0 || listMid[0].DoneAt != 0 || listMid[0].State != store.InboxDeliveryStatePending || listMid[0].Version < 3 {
		t.Fatalf("R2-P1-2: expected watched round 2 pending with read_at > 0, got %+v", listMid[0])
	}

	// 4. Round 3: working -> idle with Interrupted=true -> MUST NOT create a new delivery!
	//    Entering working auto-completes the already-read watched round 2.
	pWork3 := herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusWorking, AgentSession: sessInfo, TerminalID: "term_fg", StateSeq: 13}
	runStep(pWork3, false, &herdr.Transition{Pane: pWork3, From: herdr.StatusIdle, To: herdr.StatusWorking})
	pInt3 := herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusIdle, AgentSession: sessInfo, TerminalID: "term_fg", StateSeq: 14, Title: "Interrupted"}
	runStep(pInt3, true, &herdr.Transition{Pane: pInt3, From: herdr.StatusWorking, To: herdr.StatusIdle})

	list, counts, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if counts.PendingDeliveries != 0 || counts.RecentDone != 1 || len(list) != 1 {
		t.Fatalf("expected 0 pending and 1 done (watched round 2 auto-completed on round 3 working, interrupted round 3 ignored), got counts=%+v list=%+v", counts, list)
	}
	if list[0].TurnMark != wantM2 || list[0].ReadAt <= 0 || list[0].State != store.InboxDeliveryStateDone {
		t.Fatalf("expected watched round 2 auto-completed to done on next working turn, got %+v", list[0])
	}
}

// Live-host defect 2: even when prefs.NotifyDone == false and the pane is
// actively watched (paneWatched == true), completing a turn MUST populate
// inbox_deliveries.summary (both via post-INSERT async backfill and GitLandedByCwd branch).
func TestInboxV2SummaryBackfillWithoutNotifyPrefsAndWatchedPane(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "summary-bf-box")
	ctx := t.Context()

	// Explicitly disable NotifyDone in user settings and mark pane as actively watched.
	mustStatus(t, alice.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "inbox-v2-bf", "seq": 1, "set": map[string]any{"notifyDone": false},
	}), http.StatusOK, "disable notifyDone")

	origDelay := inboxSummaryBackfillDelay
	inboxSummaryBackfillDelay = 10 * time.Millisecond
	t.Cleanup(func() { inboxSummaryBackfillDelay = origDelay })

	const sockPath = "/run/herdr/bf.sock"
	sess := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID: uid, HostID: hostID, HostName: "summary-bf-box",
		Persistence: store.PersistHerdr, MuxSession: "default", HerdrSession: "default",
		HerdrSocketPath: sockPath, SourceLabel: "herdr:default",
		IdentityTuple: term.ObservedIdentity{
			HostID: hostID, MuxKind: store.PersistHerdr, SocketPath: sockPath, SessionID: "default", SessionName: "default",
		},
	})
	srvKey := sess.Info().InboxServerKey
	h.srv.looks.note(sess.ID, "w1:p1", "look-bf-123456")

	// Simulate creating the delivery BEFORE the conversation cache has the final
	// assistant text, triggering post-INSERT async backfill!
	mark := opaqueTurnMark("term_bf#3")
	turnDoneAt := time.Date(2027, 1, 1, 16, 30, 0, 0, time.UTC)
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true,
		GitLandedByCwd: map[string]*GitLandedInfo{
			"/home/alice/repo": {State: GitLandedAhead, Branch: "feat/live-summary"},
		},
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{{
				PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusDone,
				Session: "sess-bf-1", Cwd: "/home/alice/repo", Since: turnDoneAt.UnixMilli(),
				Mark: "term_bf#3", TurnMark: mark,
			}},
		}},
		OnCreatedWithoutSummary: func(ag herdrAgent, resolvedTurnMark string) {
			// Populate in-memory parsed conversation state right after INSERT so
			// the delayed async backfill picks it up without SSH!
			parser := convo.New("claude")
			parser.Feed([]byte(`{"type":"assistant","timestamp":"2027-01-01T16:30:00Z","message":{"role":"assistant","content":[{"type":"text","text":"Implemented Inbox v2 summary backfill and verified all 29 Go tests."}]}}` + "\n"))
			st := h.srv.convos.get(convoStateKey(sess, ag.PaneID))
			st.mu.Lock()
			st.agent = "claude"
			st.sid = "sess-bf-1"
			st.bind = &convoBind{Session: "sess-bf-1", cwd: "/home/alice/repo"}
			st.grewAt = turnDoneAt
			st.parser = parser
			st.mu.Unlock()
			st.done()
			h.srv.scheduleInboxDeliverySummaryBackfill(sess, ag, resolvedTurnMark)
		},
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list, _, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) == 1 && strings.Contains(list[0].Summary, "Implemented Inbox v2 summary backfill") {
			if list[0].Branch != "feat/live-summary" {
				t.Fatalf("expected branch from GitLandedByCwd, got %+v", list[0])
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	list, _, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	t.Fatalf("timed out waiting for async summary backfill; got deliveries=%+v", list)
}

func TestInboxV2ShellLaunchTitleCleaningAndDynamicUpgrade(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "title-clean-box")
	ctx := t.Context()

	const herdrSrv = "herdr:/run/herdr/title.sock:default"
	const projectCwd = "/home/alice/tmp/inboxv2_1798849481/Projects/Corral-Inbox-Core"
	const launchCmd = "cd /home/alice/tmp/inboxv2_1798849481/Projects/Corral-Inbox-Core && exec ag"

	// 1. inboxTitleForAgent strips shell launch commands and falls back to cwd basename,
	//    while excluding pure home directories like /home/alice.
	if got := inboxTitleForAgent(herdrAgent{Agent: "agy", Title: launchCmd, Cwd: projectCwd}, ""); got != "Corral-Inbox-Core" {
		t.Fatalf("inboxTitleForAgent launch cmd fallback = %q, want Corral-Inbox-Core", got)
	}
	if got := inboxTitleForAgent(herdrAgent{Agent: "agy", Title: launchCmd, Cwd: "/home/alice"}, ""); got != "" {
		t.Fatalf("inboxTitleForAgent pure home dir should return empty, got %q", got)
	}
	if got := inboxTitleForAgent(herdrAgent{Agent: "claude", Title: "Fix exec timeout in runner", Cwd: projectCwd}, ""); got != "Fix exec timeout in runner" {
		t.Fatalf("inboxTitleForAgent must preserve normal semantic title, got %q", got)
	}

	// 2. Recording a delivery whose raw Title is a shell launch command persists
	//    the clean cwd project fallback (never "cd ... && exec ag").
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: herdrSrv, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true,
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "",
			Agents: []herdrAgent{{
				PaneID: "p-title", Agent: "agy", Status: herdr.StatusDone,
				Session: "s-title", Title: launchCmd, Cwd: projectCwd, Mark: "termT#1",
			}},
		}},
	})
	list1, _, err := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	if err != nil || len(list1) != 1 {
		t.Fatalf("expected 1 delivery, got list=%+v err=%v", list1, err)
	}
	if list1[0].Title != "Corral-Inbox-Core" {
		t.Fatalf("expected clean cwd fallback title Corral-Inbox-Core, got %q", list1[0].Title)
	}

	// 3. Also verify recordExitedAgentInboxDelivery cleans launch command titles.
	exitCode := 1
	h.srv.recordExitedAgentInboxDelivery(store.ExitedAgent{
		OwnerID: uid, HostID: hostID, InstanceID: "inst-launch-exit",
		Backend: "herdr", ServerKey: herdrSrv, MuxSession: "default",
		PaneID: "p-exit-title", Agent: "agy", Title: launchCmd, Cwd: projectCwd,
		ExitCode: &exitCode, ExitAbnormal: true, FailKind: "exit_code",
	})
	listExit, _, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	var foundExit store.InboxDelivery
	for _, d := range listExit {
		if d.InstanceID == "inst-launch-exit" {
			foundExit = d
		}
	}
	if foundExit.Title != "Corral-Inbox-Core" {
		t.Fatalf("exited agent launch cmd title must fall back to Corral-Inbox-Core, got %q", foundExit.Title)
	}

	// 4. Empty/NO_SESSION must NEVER cross-match and upgrade a delivery owned by session "s-title"!
	if n, err := h.store.UpgradePendingDeliveryTitle(ctx, uid, hostID, herdrSrv, "p-title", "", "误跨会话标题"); err != nil || n != 0 {
		t.Fatalf("empty agentSession must not upgrade non-empty session row, got n=%d err=%v", n, err)
	}
	if n, err := h.store.UpgradePendingDeliveryTitle(ctx, uid, hostID, herdrSrv, "p-title", "NO_SESSION", "误跨会话标题"); err != nil || n != 0 {
		t.Fatalf("NO_SESSION must not upgrade non-empty session row, got n=%d err=%v", n, err)
	}

	// 5. When agyTitler resolves a shorter semantic ThreadTitle later on a non-delivery
	//    idle poll for the SAME session "s-title", UpgradePendingDeliveryTitle upgrades
	//    the delivery title regardless of length!
	ws, _, err := dialEventsWS(t, h, alice, h.ts.URL)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: herdrSrv, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true,
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "",
			Agents: []herdrAgent{{
				PaneID: "p-title", Agent: "agy", Status: herdr.StatusIdle,
				Session: "s-title", Title: launchCmd, ThreadTitle: "修复登录 403", Cwd: projectCwd, Mark: "termT#1",
			}},
		}},
	})
	readWSInboxEvent(t, ws, "delivery_recorded")

	byID, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{list1[0].ID})
	if byID[list1[0].ID].Title != "修复登录 403" {
		t.Fatalf("expected dynamic ThreadTitle upgrade to \"修复登录 403\", got %q", byID[list1[0].ID].Title)
	}
}

func TestInboxV2AutoCompletePendingDeliveriesOnContinue(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "auto-done-box")
	ctx := t.Context()

	const sockPath = "/run/herdr/cont.sock"
	sess := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID: uid, HostID: hostID, HostName: "auto-done-box",
		Persistence: store.PersistHerdr, MuxSession: "default", HerdrSession: "default",
		HerdrSocketPath: sockPath, SourceLabel: "herdr:default",
		IdentityTuple: term.ObservedIdentity{
			HostID: hostID, MuxKind: store.PersistHerdr, SocketPath: sockPath, SessionID: "default", SessionName: "default",
		},
	})
	srvKey := sess.Info().InboxServerKey
	nowMs := h.store.Now().UnixMilli()

	// Seed 4 pending deliveries across p1 and p2:
	//  - dRead: pane p1, session s1, done, read_at > 0 -> SHOULD auto-complete on working (requireRead=true)
	//  - dUnread: pane p2, session s1, done, read_at == 0 -> MUST stay pending on working (requireRead=true)
	//  - dCrash: pane p1, session s1, abnormal_exit, read_at > 0 -> MUST NEVER auto-complete
	//  - dOtherSess: pane p1, session s2, done, read_at > 0 -> MUST NOT be touched by s1
	mk := func(pane, ev, agSess, outcome string, read bool) int64 {
		r, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
			HostID: hostID, ScopeKey: srvKey + "\x00" + pane + ":" + ev, EventKey: ev,
			Status: "done", AllowBaselineCreate: true, NowMs: nowMs,
			Delivery: store.InboxDelivery{
				Server: srvKey, Pane: pane, AgentSession: agSess,
				OutcomeKind: outcome, Title: ev, CreatedAt: nowMs,
			},
		})
		if err != nil || !r.Created {
			t.Fatalf("seed %s: %+v %v", ev, r, err)
		}
		if read {
			if _, err := h.store.UpdateUserInboxDeliveries(ctx, uid, "mark_read",
				[]store.InboxDeliveryUpdateItem{{ID: r.ID, ExpectedVersion: 1}}, 0, nowMs+100); err != nil {
				t.Fatalf("mark_read %s: %v", ev, err)
			}
		}
		return r.ID
	}
	idRead := mk("p1", "ev-cont-read", "s1", store.InboxOutcomeDone, true)
	idUnread := mk("p2", "ev-cont-unread", "s1", store.InboxOutcomeDone, false)
	idCrash := mk("p1", "ev-cont-crash", "s1", store.InboxOutcomeAbnormalExit, true)
	idOther := mk("p1", "ev-cont-other", "s2", store.InboxOutcomeDone, true)

	// 1. External/CLI working turn transition on p1 & p2 (session s1, requireRead=true):
	//    auto-completes ONLY idRead; keeps idUnread, idCrash, and idOther pending!
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true, NowMs: nowMs + 1000,
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{
				{PaneID: "p1", Agent: "claude", Status: herdr.StatusWorking, Session: "s1"},
				{PaneID: "p2", Agent: "claude", Status: herdr.StatusWorking, Session: "s1"},
			},
		}},
	})
	got1, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{idRead, idUnread, idCrash, idOther})
	if got1[idRead].State != store.InboxDeliveryStateDone || got1[idRead].DoneAt <= 0 {
		t.Fatalf("read pending delivery must auto-complete on working, got %+v", got1[idRead])
	}
	if got1[idUnread].State != store.InboxDeliveryStatePending {
		t.Fatalf("unread pending delivery must stay pending on working (requireRead=true), got %+v", got1[idUnread])
	}
	if got1[idCrash].State != store.InboxDeliveryStatePending {
		t.Fatalf("abnormal_exit delivery must never auto-complete, got %+v", got1[idCrash])
	}
	if got1[idOther].State != store.InboxDeliveryStatePending {
		t.Fatalf("other session delivery must not be affected, got %+v", got1[idOther])
	}

	// 1b. P1-2: While the SAME working turn is still running on p2, user opens idUnread
	//     (marking read_at > 0). Steady-state working heartbeats MUST NOT
	//     auto-complete idUnread because watermark did NOT transition into working!
	if _, err := h.store.UpdateUserInboxDeliveries(ctx, uid, "mark_read",
		[]store.InboxDeliveryUpdateItem{{ID: idUnread, ExpectedVersion: got1[idUnread].Version}}, 0, nowMs+1200); err != nil {
		t.Fatalf("mark_read idUnread during steady working: %v", err)
	}
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true, NowMs: nowMs + 1500,
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{{PaneID: "p2", Agent: "claude", Status: herdr.StatusWorking, Session: "s1"}},
		}},
	})
	gotSteady, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{idUnread})
	if gotSteady[idUnread].State != store.InboxDeliveryStatePending {
		t.Fatalf("steady-state working heartbeat must NOT auto-complete delivery opened mid-turn, got %+v", gotSteady[idUnread])
	}

	// 1c. P1-1: Empty / NO_SESSION continue on the same pane MUST NOT sweep rows
	//     owned by named session s1, and maxCreatedAt MUST protect newer rows.
	if nEmpty := h.srv.autoCompleteDeliveriesOnUserContinue(ctx, sess, "p2", "", false, nowMs+2000); nEmpty != 0 {
		t.Fatalf("empty agentSession must not auto-complete named session s1, got n=%d", nEmpty)
	}
	if nNoSess := h.srv.autoCompleteDeliveriesOnUserContinue(ctx, sess, "p2", "NO_SESSION", false, nowMs+2000); nNoSess != 0 {
		t.Fatalf("NO_SESSION must not auto-complete named session s1, got n=%d", nNoSess)
	}
	if nBefore := h.srv.autoCompleteDeliveriesOnUserContinue(ctx, sess, "p2", "s1", false, nowMs-1); nBefore != 0 {
		t.Fatalf("maxCreatedAt before row created_at must not sweep newer row, got n=%d", nBefore)
	}

	// 2. Direct user send in Corral UI (requireRead=false) for session s1 on p2:
	//    immediately auto-completes idUnread + broadcasts WS event,
	//    while direct continue on p1 still preserves abnormal_exit idCrash and other session idOther!
	ws, _, err := dialEventsWS(t, h, alice, h.ts.URL)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	n := h.srv.autoCompleteDeliveriesOnUserContinue(ctx, sess, "p2", "s1", false, nowMs+2000)
	if n != 1 {
		t.Fatalf("expected autoCompleteDeliveriesOnUserContinue to complete 1 row (idUnread), got %d", n)
	}
	readWSInboxEvent(t, ws, "auto_done_on_continue")
	if nP1 := h.srv.autoCompleteDeliveriesOnUserContinue(ctx, sess, "p1", "s1", false, nowMs+2000); nP1 != 0 {
		t.Fatalf("direct user continue on p1 must not touch abnormal_exit or other session, got %d", nP1)
	}

	got2, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{idUnread, idCrash, idOther})
	if got2[idUnread].State != store.InboxDeliveryStateDone || got2[idUnread].ReadAt <= 0 || got2[idUnread].DoneAt <= 0 {
		t.Fatalf("direct user continue must complete pending delivery and preserve read_at, got %+v", got2[idUnread])
	}
	if got2[idCrash].State != store.InboxDeliveryStatePending {
		t.Fatalf("direct user continue must keep abnormal_exit pending, got %+v", got2[idCrash])
	}
	if got2[idOther].State != store.InboxDeliveryStatePending {
		t.Fatalf("direct user continue must not affect other session, got %+v", got2[idOther])
	}
}

func TestInboxV2UpdateAtomicOnlyOutcomeDoneAndEnrichedBroadcast(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "atomic-box")
	ctx := t.Context()

	obs := seedObservedHerdrSession(h, uid, hostID, "atomic-box", "default", herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{
				{PaneID: "p-ok", Agent: "claude", Status: herdr.StatusDone, Session: "s-ok"},
				{PaneID: "p-blk", Agent: "claude", Status: herdr.StatusBlocked, Session: "s-blk"},
			},
		}},
	})
	srvKey := obs.Info().InboxServerKey
	nowMs := h.store.Now().UnixMilli()

	rDone1, _ := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-ok:1", EventKey: "ev-at-1", Status: "done", AllowBaselineCreate: true, NowMs: nowMs,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-ok", TurnMark: "tm1:1", AgentSession: "s-ok-1", OutcomeKind: store.InboxOutcomeDone, Title: "Done 1"},
	})
	rDone2, _ := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-ok:2", EventKey: "ev-at-2", Status: "done", AllowBaselineCreate: true, NowMs: nowMs,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-ok", TurnMark: "tm1:2", AgentSession: "s-ok-2", OutcomeKind: store.InboxOutcomeDone, Title: "Done 2"},
	})
	rFail, _ := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-ok:3", EventKey: "ev-at-3", Status: "failed", AllowBaselineCreate: true, NowMs: nowMs,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-ok", TurnMark: "tm1:3", AgentSession: "s-ok-3", OutcomeKind: store.InboxOutcomeFailed, Title: "Fail 1"},
	})
	rBlk, _ := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-blk:1", EventKey: "ev-at-4", Status: "done", AllowBaselineCreate: true, NowMs: nowMs,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-blk", TurnMark: "tm1:4", AgentSession: "s-blk", OutcomeKind: store.InboxOutcomeDone, Title: "Blocked 1"},
	})

	// 1. only_outcome_done + atomic: rFail has outcome_kind='failed', so the entire batch
	//    rolls back (rDone1 MUST remain pending at version 1, updated=[] and skipped_conflict=[rFail.ID]).
	resp1 := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action":            "mark_done",
		"only_outcome_done": true,
		"atomic":            true,
		"items": []map[string]any{
			{"id": rDone1.ID, "expected_version": 1},
			{"id": rFail.ID, "expected_version": 1},
		},
	})
	mustStatus(t, resp1, http.StatusOK, "atomic mark_done with only_outcome_done conflict")
	var body1 inboxDeliveryUpdateResp
	_ = json.Unmarshal([]byte(resp1.Body), &body1)
	if len(body1.Updated) != 0 || len(body1.SkippedConflict) != 1 || body1.SkippedConflict[0] != rFail.ID {
		t.Fatalf("expected atomic rollback with skipped_conflict=[%d], got %+v", rFail.ID, body1)
	}
	check1, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rDone1.ID, rFail.ID})
	if check1[rDone1.ID].State != store.InboxDeliveryStatePending || check1[rDone1.ID].Version != 1 {
		t.Fatalf("atomic rollback MUST leave rDone1 untouched, got %+v", check1[rDone1.ID])
	}

	// 2. atomic + skipped_blocked on snooze: rBlk is live blocked -> whole batch rolls back,
	//    rDone1 MUST stay pending!
	resp2 := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action":      "snooze",
		"atomic":      true,
		"duration_ms": int64(3600_000),
		"items": []map[string]any{
			{"id": rDone1.ID, "expected_version": 1},
			{"id": rBlk.ID, "expected_version": 1},
		},
	})
	mustStatus(t, resp2, http.StatusOK, "atomic snooze with blocked item")
	var body2 inboxDeliveryUpdateResp
	_ = json.Unmarshal([]byte(resp2.Body), &body2)
	if len(body2.Updated) != 0 || len(body2.SkippedBlocked) != 1 || body2.SkippedBlocked[0] != rBlk.ID {
		t.Fatalf("expected atomic rollback on skipped_blocked=[%d], got %+v", rBlk.ID, body2)
	}
	check2, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rDone1.ID})
	if check2[rDone1.ID].State != store.InboxDeliveryStatePending || check2[rDone1.ID].Version != 1 {
		t.Fatalf("atomic snooze rollback MUST leave rDone1 pending, got %+v", check2[rDone1.ID])
	}

	// 3. atomic + skipped_not_found: invalid/unknown ID rolls back rDone1 as well!
	resp3 := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action": "mark_done",
		"atomic": true,
		"items": []map[string]any{
			{"id": rDone1.ID, "expected_version": 1},
			{"id": int64(999999), "expected_version": 1},
		},
	})
	mustStatus(t, resp3, http.StatusOK, "atomic mark_done with not_found")
	var body3 inboxDeliveryUpdateResp
	_ = json.Unmarshal([]byte(resp3.Body), &body3)
	if len(body3.Updated) != 0 || len(body3.SkippedNotFound) != 1 || body3.SkippedNotFound[0] != 999999 {
		t.Fatalf("expected atomic rollback on skipped_not_found=[999999], got %+v", body3)
	}
	check3, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rDone1.ID})
	if check3[rDone1.ID].State != store.InboxDeliveryStatePending || check3[rDone1.ID].Version != 1 {
		t.Fatalf("atomic not_found rollback MUST leave rDone1 pending, got %+v", check3[rDone1.ID])
	}

	// 4. atomic happy path: both rDone1 and rDone2 are outcome_kind='done' -> both commit together!
	resp4 := alice.do("POST", "/api/inbox/deliveries/update", map[string]any{
		"action":            "mark_done",
		"only_outcome_done": true,
		"atomic":            true,
		"items": []map[string]any{
			{"id": rDone1.ID, "expected_version": 1},
			{"id": rDone2.ID, "expected_version": 1},
		},
	})
	mustStatus(t, resp4, http.StatusOK, "atomic mark_done happy path")
	var body4 inboxDeliveryUpdateResp
	_ = json.Unmarshal([]byte(resp4.Body), &body4)
	if len(body4.Updated) != 2 || len(body4.SkippedConflict) != 0 || len(body4.SkippedNotFound) != 0 {
		t.Fatalf("expected 2 atomically updated rows, got %+v", body4)
	}

	// 5. Enriched broadcast + severity upgrade version bump on recordInboxDeliveriesFromWorkspaces.
	ws, _, err := dialEventsWS(t, h, alice, h.ts.URL)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true,
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{{
				PaneID: "p-enr", Agent: "claude", Status: herdr.StatusDone,
				Session: "s-enr", Mark: "termE#1", Title: "Initial",
			}},
		}},
	})
	readWSInboxEvent(t, ws, "delivery_recorded")

	// Re-report same turn with rate_limit upgrade -> res.Enriched==true MUST broadcast WS event
	// AND bump version (1 -> 2)!
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true,
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "repo",
			Agents: []herdrAgent{{
				PaneID: "p-enr", Agent: "claude", Status: herdr.StatusDone, Failed: "rate_limit",
				Session: "s-enr", Mark: "termE#1", Title: "Initial",
			}},
		}},
	})
	readWSInboxEvent(t, ws, "delivery_recorded")

	listEnr, _, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 100)
	var enr store.InboxDelivery
	for _, d := range listEnr {
		if d.Pane == "p-enr" {
			enr = d
		}
	}
	if enr.OutcomeKind != store.InboxOutcomeRateLimit || enr.Version != 2 {
		t.Fatalf("expected enriched severity upgrade outcome=rate_limit version=2, got %+v", enr)
	}
}

func TestInboxV2SummaryBackfillSkipsCacheWhenTurnAdvanced(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "bf-guard-box")
	ctx := t.Context()

	origDelay := inboxSummaryBackfillDelay
	inboxSummaryBackfillDelay = 15 * time.Millisecond
	t.Cleanup(func() { inboxSummaryBackfillDelay = origDelay })

	const sockPath = "/run/herdr/bf-guard.sock"
	sess := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID: uid, HostID: hostID, HostName: "bf-guard-box",
		Persistence: store.PersistHerdr, MuxSession: "default", HerdrSession: "default",
		HerdrSocketPath: sockPath, SourceLabel: "herdr:default",
		IdentityTuple: term.ObservedIdentity{
			HostID: hostID, MuxKind: store.PersistHerdr, SocketPath: sockPath, SessionID: "default", SessionName: "default",
		},
	})
	srvKey := sess.Info().InboxServerKey

	seedCache := func(pane, sid, replyText string) {
		parser := convo.New("claude")
		parser.Feed([]byte(fmt.Sprintf(`{"type":"assistant","timestamp":"2027-01-01T17:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`+"\n", replyText)))
		st := h.srv.convos.get(convoStateKey(sess, pane))
		st.mu.Lock()
		st.agent = "claude"
		st.sid = sid
		st.parser = parser
		st.mu.Unlock()
		st.done()
	}

	// Case A: pane transitions to working within the 15ms backfill delay -> MUST NOT bleed cached text!
	markA := opaqueTurnMark("termA#1")
	rA, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-work", EventKey: "ev-bf-work", Status: "done", AllowBaselineCreate: true,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-work", TurnMark: markA, AgentSession: "sA", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !rA.Created {
		t.Fatalf("seed rA: %+v %v", rA, err)
	}
	rawWork, _ := json.Marshal(herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Agents: []herdrAgent{{PaneID: "p-work", Agent: "claude", Status: herdr.StatusWorking, Session: "sA", Round: 2}},
		}},
	})
	sess.PublishMeta(rawWork)
	seedCache("p-work", "sA", "Round 2 in-progress reply that must NOT leak to round 1")
	h.srv.scheduleInboxDeliverySummaryBackfill(sess, herdrAgent{
		PaneID: "p-work", Agent: "claude", Status: herdr.StatusDone, Session: "sA", Round: 1, Mark: "termA#1", TurnMark: markA,
	}, markA)

	// Case B: pane already finished a newer turn (different TurnMark + Round) -> MUST NOT bleed round 2 reply into round 1!
	markB1 := opaqueTurnMark("termB#1")
	markB2 := opaqueTurnMark("termB#2")
	rB, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-mark", EventKey: "ev-bf-mark", Status: "done", AllowBaselineCreate: true,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-mark", TurnMark: markB1, AgentSession: "sB", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !rB.Created {
		t.Fatalf("seed rB: %+v %v", rB, err)
	}
	rawNewMark, _ := json.Marshal(herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Agents: []herdrAgent{
				{PaneID: "p-work", Agent: "claude", Status: herdr.StatusWorking, Session: "sA", Round: 2},
				{PaneID: "p-mark", Agent: "claude", Status: herdr.StatusDone, Session: "sB", Round: 2, TurnMark: markB2},
			},
		}},
	})
	sess.PublishMeta(rawNewMark)
	seedCache("p-mark", "sB", "Round 2 final reply that must NOT overwrite round 1")
	h.srv.scheduleInboxDeliverySummaryBackfill(sess, herdrAgent{
		PaneID: "p-mark", Agent: "claude", Status: herdr.StatusDone, Session: "sB", Round: 1, Mark: "termB#1", TurnMark: markB1,
	}, markB1)

	time.Sleep(100 * time.Millisecond)

	byID, err := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rA.ID, rB.ID})
	if err != nil {
		t.Fatal(err)
	}
	if byID[rA.ID].Summary != "" {
		t.Fatalf("working pane MUST NOT bleed cached summary into previous round, got %q", byID[rA.ID].Summary)
	}
	if byID[rB.ID].Summary != "" {
		t.Fatalf("advanced mark/round pane MUST NOT bleed round 2 cached summary into round 1, got %q", byID[rB.ID].Summary)
	}
}

func TestInboxV2R2SyntheticBgWorkingAndPreInsertCacheFreshnessGuards(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "r2-guards-box")
	ctx := t.Context()

	const sockPath = "/run/herdr/r2-guard.sock"
	sess := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID: uid, HostID: hostID, HostName: "r2-guards-box",
		Persistence: store.PersistHerdr, MuxSession: "default", HerdrSession: "default",
		HerdrSocketPath: sockPath, SourceLabel: "herdr:default",
		IdentityTuple: term.ObservedIdentity{
			HostID: hostID, MuxKind: store.PersistHerdr, SocketPath: sockPath, SessionID: "default", SessionName: "default",
		},
	})
	srvKey := sess.Info().InboxServerKey
	nowMs := h.store.Now().UnixMilli()

	// P1-R2-03: Synthetic working watermark produced by ag.Status=="done" + ag.Bg==bgRunning
	// MUST NOT auto-complete an already-read pending delivery!
	rDone, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-bg", EventKey: "ev-bg-1",
		Status: "done", AllowBaselineCreate: true, NowMs: nowMs,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-bg", AgentSession: "s-bg", OutcomeKind: store.InboxOutcomeDone, CreatedAt: nowMs},
	})
	if err != nil || !rDone.Created {
		t.Fatalf("seed rDone: %+v %v", rDone, err)
	}
	if _, err := h.store.UpdateUserInboxDeliveries(ctx, uid, "mark_read",
		[]store.InboxDeliveryUpdateItem{{ID: rDone.ID, ExpectedVersion: 1}}, 0, nowMs+100); err != nil {
		t.Fatal(err)
	}
	h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
		AllowBaseline: true, NowMs: nowMs + 500,
		Workspaces: []herdrWorkspace{{
			ID: "w1", Agents: []herdrAgent{{
				PaneID: "p-bg", Agent: "claude", Status: herdr.StatusDone, Bg: bgRunning, Session: "s-bg",
			}},
		}},
	})
	byIDBg, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rDone.ID})
	if byIDBg[rDone.ID].State != store.InboxDeliveryStatePending {
		t.Fatalf("synthetic bgRunning working watermark MUST NOT auto-complete read delivery, got %+v", byIDBg[rDone.ID])
	}

	// P1-R2-05: collectCachedConvoSummaries MUST fail closed unless st.bind exists,
	// session matches ag.Session, AND cache/reply timestamp is >= ag.Since.
	seedSt := func(pane string, bind *convoBind, sid string, grewAt time.Time, replyTS, replyText string) {
		parser := convo.New("claude")
		parser.Feed([]byte(fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`+"\n", replyTS, replyText)))
		st := h.srv.convos.get(convoStateKey(sess, pane))
		st.mu.Lock()
		st.agent = "claude"
		st.sid = sid
		st.bind = bind
		st.grewAt = grewAt
		st.parser = parser
		st.mu.Unlock()
		st.done()
	}

	t1 := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(30 * time.Second)

	// (a) st.bind == nil -> skipped
	seedSt("p-nobind", nil, "s1", t2, t2.Format(time.RFC3339), "No bind text")
	// (b) session mismatch -> skipped
	seedSt("p-wrong-sess", &convoBind{Session: "s-old"}, "s-old", t2, t2.Format(time.RFC3339), "Old session text")
	// (c) stale cache (t1 < ag.Since=t2) -> skipped
	seedSt("p-stale", &convoBind{Session: "s-stale"}, "s-stale", t1, t1.Format(time.RFC3339), "Round 1 stale text")
	// (d) fresh matching cache (t2 >= ag.Since=t2) -> accepted!
	seedSt("p-fresh", &convoBind{Session: "s-fresh"}, "s-fresh", t2, t2.Format(time.RFC3339), "Round 2 fresh verified reply")

	gotSums := h.srv.collectCachedConvoSummaries(sess, []herdrWorkspace{{
		ID: "w1",
		Agents: []herdrAgent{
			{PaneID: "p-nobind", Agent: "claude", Status: herdr.StatusDone, Session: "s1", Since: t2.UnixMilli()},
			{PaneID: "p-wrong-sess", Agent: "claude", Status: herdr.StatusDone, Session: "s-new", Since: t2.UnixMilli()},
			{PaneID: "p-stale", Agent: "claude", Status: herdr.StatusDone, Session: "s-stale", Since: t2.UnixMilli()},
			{PaneID: "p-fresh", Agent: "claude", Status: herdr.StatusDone, Session: "s-fresh", Since: t2.UnixMilli()},
		},
	}})
	if gotSums["p-nobind"] != "" || gotSums["p-wrong-sess"] != "" || gotSums["p-stale"] != "" {
		t.Fatalf("collectCachedConvoSummaries MUST skip unbound/mismatched/stale cache, got %+v", gotSums)
	}
	if !strings.Contains(gotSums["p-fresh"], "Round 2 fresh verified reply") {
		t.Fatalf("collectCachedConvoSummaries MUST accept fresh matching cache, got %+v", gotSums)
	}
}

func TestInboxV2R3AsyncBackfillStrictCacheFreshnessAndEmptySessionGuard(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "r3-backfill-box")
	ctx := t.Context()

	origDelay := inboxSummaryBackfillDelay
	inboxSummaryBackfillDelay = 10 * time.Millisecond
	t.Cleanup(func() { inboxSummaryBackfillDelay = origDelay })

	const sockPath = "/run/herdr/r3-bf.sock"
	sess := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID: uid, HostID: hostID, HostName: "r3-backfill-box",
		Persistence: store.PersistHerdr, MuxSession: "default", HerdrSession: "default",
		HerdrSocketPath: sockPath, SourceLabel: "herdr:default",
		IdentityTuple: term.ObservedIdentity{
			HostID: hostID, MuxKind: store.PersistHerdr, SocketPath: sockPath, SessionID: "default", SessionName: "default",
		},
	})
	srvKey := sess.Info().InboxServerKey

	seedSt := func(pane string, bind *convoBind, sid string, grewAt time.Time, replyTS, replyText string) {
		parser := convo.New("claude")
		parser.Feed([]byte(fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`+"\n", replyTS, replyText)))
		st := h.srv.convos.get(convoStateKey(sess, pane))
		st.mu.Lock()
		st.agent = "claude"
		st.sid = sid
		st.bind = bind
		st.grewAt = grewAt
		st.parser = parser
		st.mu.Unlock()
		st.done()
	}

	t1 := time.Date(2027, 1, 2, 11, 0, 0, 0, time.UTC)
	t2 := t1.Add(45 * time.Second)

	// 1. Direct strict cache check: empty ag.Session MUST NOT reuse a named cached session.
	seedSt("p-empty-want", &convoBind{Session: "sess-named", cwd: "/home/alice/repo"}, "sess-named", t2, t2.Format(time.RFC3339), "Named session reply that must not leak to unknown session")
	if sum, branch := h.srv.latestCachedConvoSummaryForAgent(sess, herdrAgent{
		PaneID: "p-empty-want", Agent: "claude", Status: herdr.StatusDone, Session: "", Since: t2.UnixMilli(),
	}, true); sum != "" || branch != "" {
		t.Fatalf("empty ag.Session with named cached bind must return empty in strict mode, got sum=%q branch=%q", sum, branch)
	}

	// 2. Async backfill MUST skip stale in-memory cache (grewAt/replyTime < ag.Since)
	//    even when !turnAdvanced and session matches.
	markStale := opaqueTurnMark("termR3#stale")
	rStale, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-bf-stale", EventKey: "ev-r3-stale",
		Status: "done", AllowBaselineCreate: true,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-bf-stale", TurnMark: markStale, AgentSession: "s-bf-stale", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !rStale.Created {
		t.Fatalf("seed rStale: %+v %v", rStale, err)
	}
	seedSt("p-bf-stale", &convoBind{Session: "s-bf-stale", cwd: "/home/alice/repo"}, "s-bf-stale", t1, t1.Format(time.RFC3339), "Round 1 stale reply must be skipped by async backfill")
	h.srv.scheduleInboxDeliverySummaryBackfill(sess, herdrAgent{
		PaneID: "p-bf-stale", Agent: "claude", Status: herdr.StatusDone,
		Session: "s-bf-stale", Cwd: "/home/alice/repo", Since: t2.UnixMilli(), Round: 2,
		Mark: "termR3#stale", TurnMark: markStale,
	}, markStale)

	// 3. Async backfill MUST skip named cached session when ag.Session is empty.
	markEmpty := opaqueTurnMark("termR3#empty")
	rEmpty, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-bf-empty", EventKey: "ev-r3-empty",
		Status: "done", AllowBaselineCreate: true,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-bf-empty", TurnMark: markEmpty, AgentSession: "", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !rEmpty.Created {
		t.Fatalf("seed rEmpty: %+v %v", rEmpty, err)
	}
	seedSt("p-bf-empty", &convoBind{Session: "sess-old-named", cwd: "/home/alice/repo"}, "sess-old-named", t2, t2.Format(time.RFC3339), "Old named session reply must not backfill empty-session delivery")
	h.srv.scheduleInboxDeliverySummaryBackfill(sess, herdrAgent{
		PaneID: "p-bf-empty", Agent: "claude", Status: herdr.StatusDone,
		Session: "", Cwd: "/home/alice/repo", Since: t2.UnixMilli(), Round: 1,
		Mark: "termR3#empty", TurnMark: markEmpty,
	}, markEmpty)

	// 4. Async backfill MUST accept fresh matching cache (grewAt/replyTime >= ag.Since).
	markFresh := opaqueTurnMark("termR3#fresh")
	rFresh, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00p-bf-fresh", EventKey: "ev-r3-fresh",
		Status: "done", AllowBaselineCreate: true,
		Delivery: store.InboxDelivery{Server: srvKey, Pane: "p-bf-fresh", TurnMark: markFresh, AgentSession: "s-bf-fresh", OutcomeKind: store.InboxOutcomeDone},
	})
	if err != nil || !rFresh.Created {
		t.Fatalf("seed rFresh: %+v %v", rFresh, err)
	}
	seedSt("p-bf-fresh", &convoBind{Session: "s-bf-fresh", cwd: "/home/alice/repo"}, "s-bf-fresh", t2, t2.Format(time.RFC3339), "Round 2 fresh reply accepted by async backfill")
	h.srv.scheduleInboxDeliverySummaryBackfill(sess, herdrAgent{
		PaneID: "p-bf-fresh", Agent: "claude", Status: herdr.StatusDone,
		Session: "s-bf-fresh", Cwd: "/home/alice/repo", Since: t2.UnixMilli(), Round: 2,
		Mark: "termR3#fresh", TurnMark: markFresh,
	}, markFresh)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		byID, err := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rFresh.ID})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(byID[rFresh.ID].Summary, "Round 2 fresh reply accepted") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)

	byID, err := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rStale.ID, rEmpty.ID, rFresh.ID})
	if err != nil {
		t.Fatal(err)
	}
	if byID[rStale.ID].Summary != "" {
		t.Fatalf("stale cache MUST be skipped by async backfill, got %q", byID[rStale.ID].Summary)
	}
	if byID[rEmpty.ID].Summary != "" {
		t.Fatalf("named cached session MUST be skipped when ag.Session is empty, got %q", byID[rEmpty.ID].Summary)
	}
	if !strings.Contains(byID[rFresh.ID].Summary, "Round 2 fresh reply accepted") {
		t.Fatalf("fresh matching cache MUST backfill summary, got %+v", byID[rFresh.ID])
	}
}

func TestInboxV3AutoWorkspaceSlugTitleCleaning(t *testing.T) {
	if got := cleanInboxTitleCandidates("agy", "/home/alice/Projects/AI", "ai-zkipf"); got != "AI" {
		t.Fatalf("expected ai-zkipf to fall back to AI, got %q", got)
	}
	if got := cleanInboxTitleCandidates("claude", "/home/alice/Projects/Corral", "corral-wbdrs"); got != "Corral" {
		t.Fatalf("expected corral-wbdrs to fall back to Corral, got %q", got)
	}
	if got := cleanInboxTitleCandidates("claude", "/home/alice/Projects/api", "api-fixes"); got != "api-fixes" {
		t.Fatalf("expected common dev word api-fixes preserved, got %q", got)
	}
	if got := inboxTitleForAgent(herdrAgent{Agent: "agy", Title: "corral-wbdrs", Cwd: "/home/alice/Projects/Corral"}, "corral-wbdrs"); got != "Corral" {
		t.Fatalf("expected inboxTitleForAgent to clean workspace slug to Corral, got %q", got)
	}
}

func TestInboxV3ApiConversationPostUnlockEnrichment(t *testing.T) {
	sftpRoot := t.TempDir()
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", sftpRoot)
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "message_nodes") {
				_, _ = ch.Write([]byte("{\"k\":\"s\",\"tip\":3}\n{\"k\":\"cur\",\"tip\":3}\n"))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	client, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	h := newHarness(t)
	admin := h.admin()
	uid := h.userID(admin)
	hostID := createTestHostForInboxV2(t, admin, "convo-enrich-box")
	ctx := t.Context()

	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := h.terms.Start(context.Background(), resv, uid, hostID, "convo-enrich-box", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	sess.SetPersistence("herdr")
	sess.SetHerdrIdentity("/run/herdr/enrich.sock", "")
	srvKey := sess.Info().InboxServerKey

	publishMeta := func(turnMark, status, session string) {
		raw, err := json.Marshal(herdrSummary{
			T: "herdr", Session: "default",
			Workspaces: []herdrWorkspace{{
				ID: "w1", Label: "AI",
				Agents: []herdrAgent{{
					PaneID: "w1:p1", Agent: "devin", Status: status,
					Session: session, TurnMark: turnMark,
				}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		sess.PublishMeta(raw)
	}

	const cwd = "/home/alice/Projects/AI"
	nowMs := h.store.Now().UnixMilli()
	rec, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00w1:p1", EventKey: "ev-convo-enr-1",
		Status: "done", AllowBaselineCreate: true, NowMs: nowMs,
		Delivery: store.InboxDelivery{
			Server: srvKey, Pane: "w1:p1", TurnMark: "tm1:1",
			Title: "ai-zkipf", Cwd: cwd, Summary: "",
			OutcomeKind: store.InboxOutcomeDone, CreatedAt: nowMs,
		},
	})
	if err != nil || !rec.Created {
		t.Fatalf("seed delivery: %+v %v", rec, err)
	}

	d := convo.NewDevin()
	d.Feed([]byte("{\"k\":\"u\",\"n\":1,\"id\":\"u1\",\"c\":\"优化 Inbox v3 渲染性能\"}\n{\"k\":\"a\",\"n\":2,\"id\":\"a1\",\"c\":\"已完成卡片去重并减少 DOM 重绘。\"}\n"))
	st := h.srv.convos.get(sess.ID + "\x00w1:p1")
	st.bind = &convoBind{Pane: "w1:p1", PID: 10, Start: 20, Session: "sess-devin-1", Agent: "devin", cwd: cwd}
	st.agent, st.sid, st.log, st.parser, st.status = "devin", "sess-devin-1", "/tmp/devin.db", d, "idle"
	st.located, st.dvTip, st.size, st.pane = time.Now(), 3, 0, "w1:p1"
	st.done()

	publishMeta("tm1:1", herdr.StatusDone, "sess-devin-1")

	ws, _, err := dialEventsWS(t, h, admin, h.ts.URL)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	// 1. Happy path: idle + matching turn_mark ("tm1:1") enriches title, summary, and session.
	r := admin.do("GET", "/api/sessions/"+sess.ID+"/conversation?pane=w1:p1", nil)
	mustStatus(t, r, http.StatusOK, "GET conversation triggers postUnlock enrichment")
	readWSInboxEvent(t, ws, "delivery_enriched")

	byID, err := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rec.ID})
	if err != nil {
		t.Fatal(err)
	}
	got := byID[rec.ID]
	if got.Title != "优化 Inbox v3 渲染性能" || got.Summary != "已完成卡片去重并减少 DOM 重绘。" || got.AgentSession != "sess-devin-1" || got.Version != 1 {
		t.Fatalf("expected postUnlock enrichment of title/summary/session with version=1, got %+v", got)
	}

	// 2. Sub-case (a): turn_mark mismatch (DB superseded to tm1:2 with empty summary while
	//    live meta still holds tm1:1) MUST NOT write stale Turn 1 summary onto Turn 2!
	rec2, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00w1:p1", EventKey: "ev-convo-enr-2",
		Status: "done", AllowBaselineCreate: true, NowMs: nowMs + 1000,
		Delivery: store.InboxDelivery{
			Server: srvKey, Pane: "w1:p1", TurnMark: "tm1:2", AgentSession: "sess-devin-1",
			Title: "优化 Inbox v3 渲染性能", Cwd: cwd, Summary: "",
			OutcomeKind: store.InboxOutcomeDone, CreatedAt: nowMs + 1000,
		},
	})
	if err != nil || !rec2.Created || rec2.ID != rec.ID {
		t.Fatalf("supersede to tm1:2: %+v %v", rec2, err)
	}
	publishMeta("tm1:1", herdr.StatusDone, "sess-devin-1")
	rMismatch := admin.do("GET", "/api/sessions/"+sess.ID+"/conversation?pane=w1:p1", nil)
	mustStatus(t, rMismatch, http.StatusOK, "GET conversation with mismatched turn_mark")
	byIDMismatch, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rec.ID})
	if byIDMismatch[rec.ID].Summary != "" {
		t.Fatalf("turn_mark mismatch MUST NOT write stale summary onto tm1:2, got %q", byIDMismatch[rec.ID].Summary)
	}

	// 3. Sub-case (b): waiting status (paused mid-turn for user approval/input) MUST NOT
	//    extract or write mid-turn summary even when turn_mark matches!
	publishMeta("tm1:2", herdr.StatusDone, "sess-devin-1")
	st.mu.Lock()
	st.dvWait = true
	st.dvWaitFor = "w1:p1\x0010\x0020\x00sess-devin-1"
	st.dvWaitAt = time.Now()
	st.located = time.Now()
	st.mu.Unlock()
	rWaiting := admin.do("GET", "/api/sessions/"+sess.ID+"/conversation?pane=w1:p1", nil)
	mustStatus(t, rWaiting, http.StatusOK, "GET conversation while waiting")
	var waitAns convoAnswer
	if err := json.Unmarshal([]byte(rWaiting.Body), &waitAns); err != nil {
		t.Fatalf("unmarshal waiting answer: %v", err)
	}
	if waitAns.AgentStatus != "waiting" {
		t.Fatalf("expected agent_status=waiting for sub-case (b), got %q", waitAns.AgentStatus)
	}
	byIDWait, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rec.ID})
	if byIDWait[rec.ID].Summary != "" {
		t.Fatalf("waiting status MUST NOT write mid-turn summary, got %q", byIDWait[rec.ID].Summary)
	}

	// 4. Sub-case (c): live meta showing pane switched to a different session MUST abort enrichment.
	publishMeta("tm1:2", herdr.StatusDone, "sess-other-switched")
	st.mu.Lock()
	st.dvWait = false
	st.dvWaitFor = ""
	st.dvWaitAt = time.Time{}
	st.status = "idle"
	st.located = time.Now()
	st.mu.Unlock()
	rSwitched := admin.do("GET", "/api/sessions/"+sess.ID+"/conversation?pane=w1:p1", nil)
	mustStatus(t, rSwitched, http.StatusOK, "GET conversation after session switch")
	byIDSwitched, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rec.ID})
	if byIDSwitched[rec.ID].Summary != "" {
		t.Fatalf("switched session in live meta MUST abort summary enrichment, got %q", byIDSwitched[rec.ID].Summary)
	}

	// 5. Sub-case (d): stale parser snapshot (curCreatedAt > snapAtMs OR old rep.Time > 15s before curCreatedAt)
	//    MUST NOT write summary even when turn_mark matches and agent is idle!
	fixedNow := time.UnixMilli(nowMs + 5000)
	h.store.SetClock(func() time.Time { return fixedNow })
	recFuture, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00w1:p1", EventKey: "ev-convo-enr-future",
		Status: "done", AllowBaselineCreate: true, NowMs: nowMs + 60_000,
		Delivery: store.InboxDelivery{
			Server: srvKey, Pane: "w1:p1", TurnMark: "tm1:3", AgentSession: "sess-devin-1",
			Title: "优化 Inbox v3 渲染性能", Cwd: cwd, Summary: "",
			OutcomeKind: store.InboxOutcomeDone, CreatedAt: nowMs + 60_000,
		},
	})
	if err != nil || !recFuture.Created || recFuture.ID != rec.ID {
		t.Fatalf("supersede to future tm1:3: %+v %v", recFuture, err)
	}
	publishMeta("tm1:3", herdr.StatusDone, "sess-devin-1")
	rStaleSnap := admin.do("GET", "/api/sessions/"+sess.ID+"/conversation?pane=w1:p1", nil)
	mustStatus(t, rStaleSnap, http.StatusOK, "GET conversation with stale snapAtMs < curCreatedAt")
	byIDStaleSnap, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rec.ID})
	if byIDStaleSnap[rec.ID].Summary != "" {
		t.Fatalf("stale snapAtMs < curCreatedAt MUST NOT write summary, got %q", byIDStaleSnap[rec.ID].Summary)
	}

	// Advance clock past curCreatedAt, but give the parser a reply whose rep.Time is 60s BEFORE curCreatedAt!
	fixedNow = time.UnixMilli(nowMs + 65_000)
	oldReplyTS := time.UnixMilli(nowMs).UTC().Format(time.RFC3339)
	dOld := convo.NewDevin()
	dOld.Feed([]byte(fmt.Sprintf("{\"k\":\"u\",\"n\":1,\"id\":\"u1\",\"c\":\"优化 Inbox v3 渲染性能\"}\n{\"k\":\"a\",\"n\":2,\"id\":\"a1\",\"c\":\"Old Turn 1 reply\",\"t\":%q}\n", oldReplyTS)))
	st.mu.Lock()
	st.parser = dOld
	st.status = "idle"
	st.located = time.Now()
	st.mu.Unlock()
	rOldReply := admin.do("GET", "/api/sessions/"+sess.ID+"/conversation?pane=w1:p1", nil)
	mustStatus(t, rOldReply, http.StatusOK, "GET conversation with old rep.Time")
	byIDOldReply, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rec.ID})
	if byIDOldReply[rec.ID].Summary != "" {
		t.Fatalf("old rep.Time (>15s before curCreatedAt) MUST NOT write summary, got %q", byIDOldReply[rec.ID].Summary)
	}

	// 6. Sub-case (e): ans.More == true (partial chunk read from >2 MiB log) MUST skip post-unlock enrichment!
	const morePane = "w1:p-more"
	bigLog := filepath.Join(sftpRoot, "big-claude.jsonl")
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"重构日志分片读取"}}`+"\n", time.UnixMilli(nowMs+60_000).UTC().Format(time.RFC3339)))
	sb.WriteString(fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":"Partial chunk reply that must not enrich while more=true"}]}}`+"\n", time.UnixMilli(nowMs+60_000).UTC().Format(time.RFC3339)))
	padLine := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":"%s"}]}}`+"\n", time.UnixMilli(nowMs+60_000).UTC().Format(time.RFC3339), strings.Repeat("x", 4096))
	for sb.Len() < convoStep+16384 {
		sb.WriteString(padLine)
	}
	if err := os.WriteFile(bigLog, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	recMore, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00" + morePane, EventKey: "ev-convo-more-1",
		Status: "done", AllowBaselineCreate: true, NowMs: nowMs + 60_000,
		Delivery: store.InboxDelivery{
			Server: srvKey, Pane: morePane, TurnMark: "tm1:more",
			Title: "ai-zkipf", Cwd: cwd, Summary: "",
			OutcomeKind: store.InboxOutcomeDone, CreatedAt: nowMs + 60_000,
		},
	})
	if err != nil || !recMore.Created {
		t.Fatalf("seed recMore: %+v %v", recMore, err)
	}
	rawMoreMeta, _ := json.Marshal(herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "AI",
			Agents: []herdrAgent{
				{PaneID: "w1:p1", Agent: "devin", Status: herdr.StatusDone, Session: "sess-devin-1", TurnMark: "tm1:3"},
				{PaneID: morePane, Agent: "claude", Status: herdr.StatusDone, Session: "sess-more-1", TurnMark: "tm1:more"},
			},
		}},
	})
	sess.PublishMeta(rawMoreMeta)
	stMore := h.srv.convos.get(sess.ID + "\x00" + morePane)
	stMore.mu.Lock()
	stMore.bind = &convoBind{Pane: morePane, PID: 11, Start: 21, Session: "sess-more-1", Agent: "claude", cwd: cwd}
	stMore.agent, stMore.sid, stMore.log, stMore.parser, stMore.status = "claude", "sess-more-1", bigLog, convo.NewClaude(), "idle"
	stMore.located, stMore.offset, stMore.size, stMore.pane = time.Now(), 0, 0, morePane
	stMore.mu.Unlock()
	stMore.done()

	rMore := admin.do("GET", "/api/sessions/"+sess.ID+"/conversation?pane="+morePane, nil)
	mustStatus(t, rMore, http.StatusOK, "GET conversation with ans.More=true")
	var moreAns convoAnswer
	if err := json.Unmarshal([]byte(rMore.Body), &moreAns); err != nil {
		t.Fatalf("unmarshal more answer: %v", err)
	}
	if !moreAns.More {
		t.Fatalf("expected ans.More=true for >2MiB incremental read")
	}
	byIDMore, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{recMore.ID})
	if byIDMore[recMore.ID].Summary != "" || byIDMore[recMore.ID].AgentSession != "" || byIDMore[recMore.ID].Title != "AI" {
		t.Fatalf("ans.More=true MUST skip post-unlock enrichment, got %+v", byIDMore[recMore.ID])
	}

	// 7. Sub-case (f): empty/missing turn_mark in live meta MUST refuse agent_session upgrade!
	const noTMPane = "w1:p-notm"
	recNoTM, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00" + noTMPane, EventKey: "ev-convo-notm-1",
		Status: "done", AllowBaselineCreate: true, NowMs: nowMs + 60_000,
		Delivery: store.InboxDelivery{
			Server: srvKey, Pane: noTMPane, TurnMark: "tm1:notm", AgentSession: "",
			Title: "Already Semantic", Cwd: cwd, Summary: "already filled",
			OutcomeKind: store.InboxOutcomeDone, CreatedAt: nowMs + 60_000,
		},
	})
	if err != nil || !recNoTM.Created {
		t.Fatalf("seed recNoTM: %+v %v", recNoTM, err)
	}
	rawNoTMMeta, _ := json.Marshal(herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "AI",
			Agents: []herdrAgent{
				{PaneID: noTMPane, Agent: "devin", Status: herdr.StatusDone, Session: "sess-notm-1", TurnMark: ""},
			},
		}},
	})
	sess.PublishMeta(rawNoTMMeta)
	stNoTM := h.srv.convos.get(sess.ID + "\x00" + noTMPane)
	stNoTM.mu.Lock()
	stNoTM.bind = &convoBind{Pane: noTMPane, PID: 12, Start: 22, Session: "sess-notm-1", Agent: "devin", cwd: cwd}
	stNoTM.agent, stNoTM.sid, stNoTM.log, stNoTM.parser, stNoTM.status = "devin", "sess-notm-1", "/tmp/devin.db", d, "idle"
	stNoTM.located, stNoTM.dvTip, stNoTM.size, stNoTM.pane = time.Now(), 3, 0, noTMPane
	stNoTM.mu.Unlock()
	stNoTM.done()

	rNoTM := admin.do("GET", "/api/sessions/"+sess.ID+"/conversation?pane="+noTMPane, nil)
	mustStatus(t, rNoTM, http.StatusOK, "GET conversation with missing turn_mark")
	byIDNoTM, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{recNoTM.ID})
	if byIDNoTM[recNoTM.ID].AgentSession != "" {
		t.Fatalf("missing turn_mark MUST refuse agent_session upgrade, got %q", byIDNoTM[recNoTM.ID].AgentSession)
	}

	// 8. Sub-case (g): trailing user prompt after last assistant entry blocks stale reply extraction.
	if !hasTrailingUserEntry([]convo.Entry{
		{Role: convo.RoleAssistant, Parts: []convo.Part{{Kind: convo.KindText, Text: "Turn 1 done"}}},
		{Role: convo.RoleUser, Parts: []convo.Part{{Kind: convo.KindText, Text: "Turn 2 prompt"}}},
	}) {
		t.Fatal("hasTrailingUserEntry must return true when a non-gone user entry follows the last assistant entry")
	}
	if hasTrailingUserEntry([]convo.Entry{
		{Role: convo.RoleUser, Parts: []convo.Part{{Kind: convo.KindText, Text: "Turn 1 prompt"}}},
		{Role: convo.RoleAssistant, Parts: []convo.Part{{Kind: convo.KindText, Text: "Turn 1 done"}}},
	}) {
		t.Fatal("hasTrailingUserEntry must return false when the latest non-gone entry is assistant")
	}

	// 9. Sub-case (h): latestCachedConvoSummaryForAgent MUST skip paginated partial cache (st.more == true).
	stMore.mu.Lock()
	stMore.more = true
	stMore.grewAt = time.UnixMilli(nowMs + 60_000)
	stMore.mu.Unlock()
	if sum, _ := h.srv.latestCachedConvoSummaryForAgent(sess, herdrAgent{
		PaneID: morePane, Agent: "claude", Status: herdr.StatusDone, Session: "sess-more-1", Since: nowMs + 60_000,
	}, true); sum != "" {
		t.Fatalf("paginated partial cache (st.more=true) MUST NOT return cached summary, got %q", sum)
	}
	if sum, _ := h.srv.latestCachedConvoSummaryForAgent(sess, herdrAgent{
		PaneID: morePane, Agent: "claude", Status: herdr.StatusDone, Session: "sess-more-1", Since: nowMs + 60_000,
	}, false); sum != "" {
		t.Fatalf("paginated partial cache (st.more=true, non-strict) MUST NOT return cached summary, got %q", sum)
	}
	stMore.mu.Lock()
	stMore.more = false
	stMore.mu.Unlock()
	if sum, _ := h.srv.latestCachedConvoSummaryForAgent(sess, herdrAgent{
		PaneID: morePane, Agent: "claude", Status: herdr.StatusDone, Session: "sess-more-1", Since: nowMs + 60_000,
	}, true); sum == "" {
		t.Fatal("complete cache (st.more=false) should return cached summary")
	}
}

func TestInboxV3BgCmdsDefersDoneAndDeliversOnDropToZero(t *testing.T) {
	// 1. Unit check on classifyAgentDelivery: BgCmds > 0 defers normal 'done' (wmStatus='working'),
	//    while failures still deliver immediately!
	if k, ok, wm := classifyAgentDelivery(herdrAgent{PaneID: "w1:p1", Status: herdr.StatusDone, BgCmds: 1}, herdr.StatusDone); ok || k != "" || wm != herdr.StatusWorking {
		t.Fatalf("BgCmds:1 on StatusDone must defer with wmStatus=working, got (%q, %v, %q)", k, ok, wm)
	}
	if k, ok, _ := classifyAgentDelivery(herdrAgent{PaneID: "w1:p1", Status: herdr.StatusDone, BgCmds: 1, Failed: "rate_limit"}, herdr.StatusDone); !ok || k != store.InboxOutcomeRateLimit {
		t.Fatalf("rate_limit with BgCmds:1 must still deliver immediately, got (%q, %v)", k, ok)
	}

	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "bg-defer-box")
	ctx := t.Context()

	const sockPath = "/run/herdr/bg-defer.sock"
	sess := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID: uid, HostID: hostID, HostName: "bg-defer-box",
		Persistence: store.PersistHerdr, MuxSession: "default", HerdrSession: "default",
		HerdrSocketPath: sockPath, SourceLabel: "herdr:default",
		IdentityTuple: term.ObservedIdentity{
			HostID: hostID, MuxKind: store.PersistHerdr, SocketPath: sockPath, SessionID: "default", SessionName: "default",
		},
	})
	srvKey := sess.Info().InboxServerKey

	rs := newSeenRounds(nil, nil)
	focusedDone := newHerdrFocusedDoneTracker()
	deferredBg := make(map[string]deferredBgCompletion)

	step := func(ag herdrAgent, tr *herdr.Transition, cmdsFresh bool, extraAgents ...herdrAgent) herdrAgent {
		if tr != nil {
			focusedDone.recordTransition(*tr)
			rs.changed(tr.Pane.ID, tr.To, agentSession(tr.Pane))
		}
		agents := append([]herdrAgent{ag}, extraAgents...)
		sum := herdrSummary{
			T: "herdr", Session: "default",
			Workspaces: []herdrWorkspace{{ID: "w1", Label: "AI", Agents: agents}},
		}
		rs.number(&sum, false)
		rawStatus := map[string]string{ag.PaneID: ag.Status}
		rawMark := map[string]string{}
		if ag.Mark != "" {
			rawMark[ag.PaneID] = opaqueTurnMark(ag.Mark)
		}
		told := rs.withSeen(sum)
		told.Workspaces[0].Agents[0].BgCmds = ag.BgCmds
		told.Workspaces[0].Agents[0].Bg = ag.Bg
		focusedCompleted := applyHerdrFocusedAndDeferredBgCompletions(
			told.Workspaces, rawStatus, rawMark, nil, rs, focusedDone, deferredBg, cmdsFresh,
		)
		resolved := h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
			OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
			AllowBaseline: true, Workspaces: told.Workspaces, RawStatusByPane: rawStatus, RawMarkByPane: rawMark,
		})
		for pid, agSess := range focusedCompleted {
			if resolved[pid] != "" && h.srv.paneWatched(sess.ID, pid) {
				h.srv.syncInboxDeliveryReadFromSeen(ctx, sess, pid, resolved[pid], agSess, "", false, false)
			}
		}
		return told.Workspaces[0].Agents[0]
	}

	// Scenario A: Non-focused pane finishes turn with BgCmds=1 (e.g. schedule timer),
	// survives a coexisting historical Exited row on the same PaneID (P1-3), survives
	// a transient cmdProber error while STILL in StatusDone (P1-2) AND in StatusIdle,
	// then delivers ONCE when BgCmds drops 1 -> 0 with cmdsFresh=true!
	histExited := herdrAgent{PaneID: "w1:p1", TerminalID: "t1", Agent: "agy", Exited: true, InstanceID: "inst-old-exit", Status: herdr.StatusIdle}
	step(herdrAgent{PaneID: "w1:p1", TerminalID: "t1", Agent: "agy", Status: herdr.StatusDone, Session: "s1", Mark: "t1#10", BgCmds: 1}, nil, true, histExited)
	if _, c, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 50); c.PendingDeliveries != 0 {
		t.Fatalf("done with BgCmds=1 must defer delivery, got %+v", c)
	}
	if _, ok := deferredBg["w1:p1"]; !ok {
		t.Fatal("P1-3 regression: historical Exited row on same PaneID wiped live deferredBg entry")
	}
	// P1-2 + R2-P1-1: Transient SSH error on cmdProber (cmdsFresh=false) while pane is STILL StatusDone
	// (including Claude-style Bg="none" when 0 native subagents are running):
	// MUST hold delivery (rawStatusByPane overridden to working), set ag.Bg = bgChecking on published Meta,
	// and NOT deliver prematurely!
	agErr := step(herdrAgent{PaneID: "w1:p1", TerminalID: "t1", Agent: "agy", Status: herdr.StatusDone, Session: "s1", Mark: "t1#10", Bg: "none", BgCmds: 0}, nil, false, histExited)
	if agErr.Bg != bgChecking {
		t.Fatalf("R2-P1-1 regression: expected ag.Bg=%q on published Meta during !cmdsFresh hold (even from Bg='none'), got %q", bgChecking, agErr.Bg)
	}
	if _, c, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 50); c.PendingDeliveries != 0 {
		t.Fatalf("P1-2 regression: non-focused StatusDone during !cmdsFresh delivered prematurely, got %+v", c)
	}
	step(herdrAgent{PaneID: "w1:p1", TerminalID: "t1", Agent: "agy", Status: herdr.StatusIdle, Session: "s1", Mark: "t1#11", BgCmds: 1}, nil, true, histExited)
	if _, c, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 50); c.PendingDeliveries != 0 {
		t.Fatalf("idle with BgCmds=1 must stay deferred, got %+v", c)
	}
	// Transient SSH error on cmdProber (cmdsFresh=false) while idle: must NOT prematurely fire!
	step(herdrAgent{PaneID: "w1:p1", TerminalID: "t1", Agent: "agy", Status: herdr.StatusIdle, Session: "s1", Mark: "t1#11", BgCmds: 0}, nil, false, histExited)
	if _, c, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 50); c.PendingDeliveries != 0 {
		t.Fatalf("transient cmdProber failure (cmdsFresh=false) must NOT prematurely deliver, got %+v", c)
	}
	// Confirmed BgCmds 1 -> 0 (cmdsFresh=true) while staying idle -> delivers ONCE!
	step(herdrAgent{PaneID: "w1:p1", TerminalID: "t1", Agent: "agy", Status: herdr.StatusIdle, Session: "s1", Mark: "t1#11", BgCmds: 0}, nil, true, histExited)
	listA, cA, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 50)
	if cA.PendingDeliveries != 1 || len(listA) != 1 || listA[0].TurnMark != opaqueTurnMark("t1#10") {
		t.Fatalf("expected 1 deferred delivery on BgCmds 1->0 with original mark, got counts=%+v list=%+v", cA, listA)
	}
	// Subsequent idle frame produces no duplicate.
	step(herdrAgent{PaneID: "w1:p1", TerminalID: "t1", Agent: "agy", Status: herdr.StatusIdle, Session: "s1", Mark: "t1#11", BgCmds: 0}, nil, true)
	if _, cA2, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 50); cA2.PendingDeliveries != 1 {
		t.Fatalf("steady idle after deferred delivery must not duplicate, got %+v", cA2)
	}

	// Scenario B: Focused pane working -> idle with BgCmds=1, then timer wakes agent
	// into working -> deferred intermediate completion is discarded, only final turn delivers!
	pWorkB1 := herdr.Pane{ID: "w1:p2", TerminalID: "t2", Agent: "agy", AgentStatus: herdr.StatusWorking, AgentSession: &herdr.AgentSessionInfo{Value: "s2"}, StateSeq: 1}
	step(herdrAgent{PaneID: "w1:p2", TerminalID: "t2", Agent: "agy", Status: herdr.StatusWorking, Session: "s2", Mark: "t2#1"}, &herdr.Transition{Pane: pWorkB1, From: herdr.StatusIdle, To: herdr.StatusWorking}, true)
	pIdleB1 := herdr.Pane{ID: "w1:p2", TerminalID: "t2", Agent: "agy", AgentStatus: herdr.StatusIdle, AgentSession: &herdr.AgentSessionInfo{Value: "s2"}, StateSeq: 2}
	step(herdrAgent{PaneID: "w1:p2", TerminalID: "t2", Agent: "agy", Status: herdr.StatusIdle, Session: "s2", Mark: "t2#2", BgCmds: 1}, &herdr.Transition{Pane: pIdleB1, From: herdr.StatusWorking, To: herdr.StatusIdle}, true)
	if _, exists := deferredBg["w1:p2"]; !exists {
		t.Fatal("expected focused working->idle with BgCmds=1 to enter deferredBg")
	}
	// Timer wakes pane into working -> clears deferredBg!
	pWorkB2 := herdr.Pane{ID: "w1:p2", TerminalID: "t2", Agent: "agy", AgentStatus: herdr.StatusWorking, AgentSession: &herdr.AgentSessionInfo{Value: "s2"}, StateSeq: 3}
	step(herdrAgent{PaneID: "w1:p2", TerminalID: "t2", Agent: "agy", Status: herdr.StatusWorking, Session: "s2", Mark: "t2#3"}, &herdr.Transition{Pane: pWorkB2, From: herdr.StatusIdle, To: herdr.StatusWorking}, true)
	if _, exists := deferredBg["w1:p2"]; exists {
		t.Fatal("waking into StatusWorking must clear deferredBg entry")
	}
	// Final turn completes with BgCmds=0 -> delivers final mark t2#4!
	pIdleB2 := herdr.Pane{ID: "w1:p2", TerminalID: "t2", Agent: "agy", AgentStatus: herdr.StatusIdle, AgentSession: &herdr.AgentSessionInfo{Value: "s2"}, StateSeq: 4}
	step(herdrAgent{PaneID: "w1:p2", TerminalID: "t2", Agent: "agy", Status: herdr.StatusIdle, Session: "s2", Mark: "t2#4", BgCmds: 0}, &herdr.Transition{Pane: pIdleB2, From: herdr.StatusWorking, To: herdr.StatusIdle}, true)
	listB, cB, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 50)
	if cB.PendingDeliveries != 2 {
		t.Fatalf("expected 2 total pending deliveries (p1 + p2 final), got counts=%+v list=%+v", cB, listB)
	}
	var gotP2 *store.InboxDelivery
	for i := range listB {
		if listB[i].Pane == "w1:p2" {
			gotP2 = &listB[i]
		}
	}
	if gotP2 == nil || gotP2.TurnMark != opaqueTurnMark("t2#4") {
		t.Fatalf("expected p2 final mark t2#4, got %+v", gotP2)
	}
}

func TestM2ObserverSkipsInboxDeliveryWhenRealWatcherActive(t *testing.T) {
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial test ssh: %v", err)
	}
	t.Cleanup(func() { _ = sshClient.Close() })

	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "obs-dedup-box")

	const sockPath = "/run/herdr/dedup.sock"
	obs := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID: uid, HostID: hostID, HostName: "obs-dedup-box",
		Persistence: store.PersistHerdr, MuxSession: "default", HerdrSession: "default",
		HerdrSocketPath: sockPath, SourceLabel: "herdr:default",
		IdentityTuple: term.ObservedIdentity{
			HostID: hostID, MuxKind: store.PersistHerdr, SocketPath: sockPath, SessionID: "default", SessionName: "default",
		},
	})

	// Without any real attached watcher, hasActiveReadyWatcher is false.
	if h.srv.observer.hasActiveReadyWatcher(uid, obs) {
		t.Fatal("expected hasActiveReadyWatcher=false when no real session is attached")
	}

	// Register a real running herdr session matching sockPath in s.terms.
	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve term slot: %v", err)
	}
	realSess, err := h.terms.Start(t.Context(), resv, uid, hostID, "obs-dedup-box", sshClient, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start real session: %v", err)
	}
	t.Cleanup(func() { realSess.Close("test cleanup") })
	realSess.SetPersistence(store.PersistHerdr)
	realSess.SetHerdrIdentity(sockPath, "")
	h.srv.herdrSocks.set(realSess.ID, sockPath)

	if !h.srv.observer.hasActiveReadyWatcher(uid, obs) {
		t.Fatal("expected hasActiveReadyWatcher=true when matching real running herdr session is attached")
	}

	// Closing the real session flips hasActiveReadyWatcher back to false so HostObserver can take over.
	realSess.Close("detached")
	if h.srv.observer.hasActiveReadyWatcher(uid, obs) {
		t.Fatal("expected hasActiveReadyWatcher=false after real session closed")
	}
}

func TestInboxV3AgyFirstFrameBgCheckingHoldAndPostScanPromotion(t *testing.T) {
	const (
		sid1 = "11111111-1111-4111-8111-111111111111"
		sid2 = "22222222-2222-4222-8222-222222222222"
	)
	t0 := time.Date(2027, 1, 2, 14, 0, 0, 0, time.UTC)
	fc := newFakeCmdClock(t0)

	// Active cmdProber (p.scan != nil) simulates live watcher loop.
	poked := make(chan struct{}, 8)
	p := newCmdSubProber(func(context.Context, []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
		return map[string][]bgCmd{}, nil, nil, true, nil
	})
	p.clock = fc
	p.setPoke(func() {
		select {
		case poked <- struct{}{}:
		default:
		}
	})

	// Initial working scan completes at t0 (empty cmds).
	p.consider("w1:p1", "agy", herdr.StatusWorking, sid1)
	p.consider("w1:p2", "agy", herdr.StatusWorking, sid2)
	p.applyScanResult(t0, map[string][]bgCmd{}, nil, nil, true, nil, false, true)
	select {
	case <-poked:
	default:
	}

	// Both AGY panes transition working -> done at t0 + 2s (so p.at < e.from).
	fc.Advance(2 * time.Second)
	p.consider("w1:p1", "agy", herdr.StatusDone, sid1)
	p.consider("w1:p2", "agy", herdr.StatusDone, sid2)

	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "agy-first-frame-box")
	ctx := t.Context()
	const srvKey = "herdr:/run/herdr/agy-ff.sock:default"

	deferredBg := map[string]deferredBgCompletion{}
	runFrame := func(status1, status2 string) {
		sum := herdrSummary{
			T: "herdr", Session: "default",
			Workspaces: []herdrWorkspace{{
				ID: "w1", Label: "AI",
				Agents: []herdrAgent{
					{PaneID: "w1:p1", TerminalID: "t1", Agent: "agy", Status: status1, Session: sid1, Mark: "t1#1"},
					{PaneID: "w1:p2", TerminalID: "t2", Agent: "agy", Status: status2, Session: sid2, Mark: "t2#1"},
				},
			}},
		}
		p.decorate(&sum)
		rawStatus := map[string]string{"w1:p1": status1, "w1:p2": status2}
		rawMark := map[string]string{"w1:p1": opaqueTurnMark("t1#1"), "w1:p2": opaqueTurnMark("t2#1")}
		applyHerdrFocusedAndDeferredBgCompletions(sum.Workspaces, rawStatus, rawMark, nil, nil, nil, deferredBg, p.hasFreshScan())
		h.srv.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
			OwnerID: uid, HostID: hostID, Server: srvKey, SourceLabel: "herdr:default", SourceKind: "herdr",
			AllowBaseline: true, Workspaces: sum.Workspaces, RawStatusByPane: rawStatus, RawMarkByPane: rawMark,
		})
	}

	// Frame 1 (immediately after working -> done, p.at < e.from):
	// decorate MUST set a.Bg = bgChecking, holding BOTH panes so 0 premature cards are created!
	checkSum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{
				{PaneID: "w1:p1", Agent: "agy", Status: herdr.StatusDone, Session: sid1},
				{PaneID: "w1:p2", Agent: "agy", Status: herdr.StatusDone, Session: sid2},
			},
		}},
	}
	p.decorate(&checkSum)
	if checkSum.Workspaces[0].Agents[0].Bg != bgChecking || checkSum.Workspaces[0].Agents[1].Bg != bgChecking {
		t.Fatalf("P1-1: expected first-frame bgChecking on both AGY panes while p.at < e.from, got %+v", checkSum.Workspaces[0].Agents)
	}
	runFrame(herdr.StatusDone, herdr.StatusDone)
	if _, c0, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 50); c0.PendingDeliveries != 0 {
		t.Fatalf("P1-1: first frame before post-end cmdProber scan must not deliver prematurely, got %+v", c0)
	}

	// Post-end scan completes at t0 + 3s: p1 has a running schedule timer (BgCmds=1), p2 has 0 bg cmds!
	fc.Advance(1 * time.Second)
	p.applyScanResult(fc.Now(), map[string][]bgCmd{
		sid1: {{Task: "timer-1", Title: "schedule 4m"}},
	}, nil, nil, true, nil, false, true)
	select {
	case <-poked:
	case <-time.After(time.Second):
		t.Fatal("expected cmdProber to poke watchHerdr after post-end scan cleared bgChecking")
	}

	// Frame 2 (after post-end scan): p1 stays deferred (BgCmds=1), p2 promotes and delivers cleanly!
	runFrame(herdr.StatusIdle, herdr.StatusIdle)
	list2, c2, _ := h.store.ListUserInboxDeliveries(ctx, uid, 0, 50)
	if c2.PendingDeliveries != 1 || len(list2) != 1 || list2[0].Pane != "w1:p2" {
		t.Fatalf("expected only w1:p2 (0 bg cmds) to deliver while w1:p1 (BgCmds=1) stays deferred, got counts=%+v list=%+v", c2, list2)
	}

	// Also verify synchronous unit-test prober (p.scan == nil, p.host == nil) does NOT stall in bgChecking.
	syncP := newCmdSubProber(nil)
	syncP.clock = fc
	syncP.consider("w1:p3", "agy", herdr.StatusDone, sid1)
	syncSum := herdrSummary{Workspaces: []herdrWorkspace{{ID: "w1", Agents: []herdrAgent{{PaneID: "w1:p3", Agent: "agy", Status: herdr.StatusDone, Session: sid1}}}}}
	syncP.decorate(&syncSum)
	if syncSum.Workspaces[0].Agents[0].Bg != "" {
		t.Fatalf("inactive/synchronous cmdProber without scan loop must not synthesize bgChecking, got %q", syncSum.Workspaces[0].Agents[0].Bg)
	}
}

func TestM2ObserverProcSIDRequiresMatchingAgentKind(t *testing.T) {
	const (
		codexSID = "11111111-1111-4111-8111-111111111111"
		agySID   = "22222222-2222-4222-8222-222222222222"
	)

	// 1. A codex /proc entry on w1:p1 MUST NEVER bind onto an agy pane on w1:p1.
	sum1 := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{
				{PaneID: "w1:p1", Agent: "agy", Title: "agy", Status: herdr.StatusDone, Session: ""},
			},
		}},
	}
	applyObservedHerdrProcSIDs(&sum1, map[string]string{
		procSIDPaneAgentKey("w1:p1", "codex"): codexSID,
	})
	if got := sum1.Workspaces[0].Agents[0].Session; got != "" {
		t.Fatalf("P1-4 regression: codex /proc SID bound onto agy pane w1:p1: got %q", got)
	}

	// 2. A matching agy /proc entry on w1:p1 DOES bind onto agy pane w1:p1 AND
	//    enforces cross-pane exclusivity clearing unverified w1:p2!
	sum2 := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{
				{PaneID: "w1:p1", Agent: "agy", Title: "agy", Status: herdr.StatusDone, Session: codexSID},
				{PaneID: "w1:p2", Agent: "agy", Title: "agy", Status: herdr.StatusDone, Session: agySID},
			},
		}},
	}
	applyObservedHerdrProcSIDs(&sum2, map[string]string{
		procSIDPaneAgentKey("w1:p1", "codex"): codexSID,
		procSIDPaneAgentKey("w1:p1", "agy"):   agySID,
	})
	if got := sum2.Workspaces[0].Agents[0].Session; got != agySID {
		t.Fatalf("expected matching agy /proc SID %q on w1:p1, got %q", agySID, got)
	}
	if got := sum2.Workspaces[0].Agents[1].Session; got != "" {
		t.Fatalf("expected cross-pane exclusivity to clear w1:p2's unverified duplicate agySID, got %q", got)
	}
}

func TestInboxV3R2HerdrSeenSeqFallbackDoesNotAutoArchive(t *testing.T) {
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial test ssh: %v", err)
	}
	t.Cleanup(func() { _ = sshClient.Close() })

	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	hostID := createTestHostForInboxV2(t, alice, "r2-seen-seq-box")
	ctx := t.Context()

	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	sess, err := h.terms.Start(ctx, resv, uid, hostID, "r2-seen-seq-box", sshClient, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { sess.Close("cleanup") })
	const sockPath = "/run/herdr/r2-seq.sock"
	sess.SetPersistence(store.PersistHerdr)
	sess.SetHerdrIdentity(sockPath, "")
	srvKey := sess.Info().InboxServerKey

	rs := newSeenRounds(nil, nil)
	// Pane w1:p1 has NO native cur.mark (empty Mark), only watermark-synthesized TurnMark="seq:1" in Meta!
	sum1 := herdrSummary{
		T: "herdr", Session: "default",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "app",
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "agy", Status: herdr.StatusDone, Session: "s-seq", Mark: "", TurnMark: "seq:1"}},
		}},
	}
	rs.number(&sum1, false)
	told := rs.withSeen(sum1)
	told.Workspaces[0].Agents[0].TurnMark = "seq:1"
	rawMeta, _ := json.Marshal(told)
	sess.PublishMeta(rawMeta)

	h.srv.herdrSocks.set(sess.ID, sockPath)
	h.srv.herdrSocks.setRounds(sess.ID, rs)

	rec, err := h.store.RecordInboxDelivery(ctx, uid, store.InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srvKey + "\x00w1:p1", EventKey: "herdr:" + srvKey + ":w1:p1:seq1",
		Status: "done", AllowBaselineCreate: true, NowMs: h.store.Now().UnixMilli(),
		Delivery: store.InboxDelivery{
			Server: srvKey, Pane: "w1:p1", TurnMark: "seq:1", AgentSession: "s-seq",
			AgentKind: "agy", Title: "Seq Fallback Task", OutcomeKind: store.InboxOutcomeDone,
		},
	})
	if err != nil || !rec.Created {
		t.Fatalf("seed delivery: %+v %v", rec, err)
	}

	// POST /api/sessions/{id}/herdr/panes/w1:p1/seen with round=1:
	// Because cur.mark is empty and Meta fallback TurnMark is watermark-synthesized "seq:1",
	// R2-P1-3 MUST only set read_at > 0 and NEVER auto-archive to state='done'!
	resp := alice.do("POST", "/api/sessions/"+sess.ID+"/herdr/panes/w1:p1/seen", map[string]any{
		"round":   told.Workspaces[0].Agents[0].Round,
		"session": "s-seq",
	})
	mustStatus(t, resp, http.StatusOK, "herdr seen with seq fallback")
	byID, _ := h.store.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rec.ID})
	if g := byID[rec.ID]; g.ReadAt <= 0 || g.State != store.InboxDeliveryStatePending || g.DoneAt != 0 {
		t.Fatalf("R2-P1-3 regression: seq:1 meta fallback must only set read_at > 0 and stay pending, got %+v", g)
	}
}
