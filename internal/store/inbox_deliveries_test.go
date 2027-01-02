package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

func TestMergeNonDestructiveDeliveryTitleQualityPriority(t *testing.T) {
	const cwd = "/home/alice/tmp/inboxv2_1798849481/Projects/Corral-Inbox-Core"
	const launchCmd = "cd /home/alice/tmp/inboxv2_1798849481/Projects/Corral-Inbox-Core && exec ag"

	// 1. Short semantic title upgrades long shell launch command regardless of length.
	cur := InboxDelivery{Title: launchCmd, Cwd: cwd}
	merged, changed := mergeNonDestructiveDelivery(cur, InboxDelivery{Title: "修复登录 403"})
	if !changed || merged.Title != "修复登录 403" {
		t.Fatalf("expected short semantic title to replace shell launch title, got changed=%v title=%q", changed, merged.Title)
	}

	// 2. Short semantic title upgrades longer cwd directory fallback regardless of length.
	curDir := InboxDelivery{Title: "Corral-Inbox-Core", Cwd: cwd}
	mergedDir, changedDir := mergeNonDestructiveDelivery(curDir, InboxDelivery{Title: "Fix 403"})
	if !changedDir || mergedDir.Title != "Fix 403" {
		t.Fatalf("expected short semantic title to replace cwd fallback dir, got changed=%v title=%q", changedDir, mergedDir.Title)
	}

	// 3. Shell launch command, cwd fallback, or auto-workspace slug must NOT overwrite a semantic title.
	curGood := InboxDelivery{Title: "Fix 403", Cwd: cwd}
	if m, ch := mergeNonDestructiveDelivery(curGood, InboxDelivery{Title: launchCmd}); ch || m.Title != "Fix 403" {
		t.Fatalf("shell launch command must not overwrite semantic title, got changed=%v title=%q", ch, m.Title)
	}
	if m, ch := mergeNonDestructiveDelivery(curGood, InboxDelivery{Title: "Corral-Inbox-Core"}); ch || m.Title != "Fix 403" {
		t.Fatalf("cwd fallback must not downgrade semantic title, got changed=%v title=%q", ch, m.Title)
	}
	if m, ch := mergeNonDestructiveDelivery(curGood, InboxDelivery{Title: "corral-inbox-core-zkipf"}); ch || m.Title != "Fix 403" {
		t.Fatalf("auto-workspace slug must not downgrade semantic title, got changed=%v title=%q", ch, m.Title)
	}

	// 4. Empty title must never adopt a bare shell launch command.
	if m, ch := mergeNonDestructiveDelivery(InboxDelivery{Cwd: cwd}, InboxDelivery{Title: launchCmd}); ch || m.Title != "" {
		t.Fatalf("empty title must ignore shell launch command, got changed=%v title=%q", ch, m.Title)
	}

	// 5. Two real semantic titles still prefer the longer one.
	curSem := InboxDelivery{Title: "Pool", Cwd: cwd}
	if m, ch := mergeNonDestructiveDelivery(curSem, InboxDelivery{Title: "Refactor connection pool"}); !ch || m.Title != "Refactor connection pool" {
		t.Fatalf("expected longer semantic title to win, got changed=%v title=%q", ch, m.Title)
	}
}

func openInboxV3TestStore(t *testing.T) (*Store, int64, int64) {
	t.Helper()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	if _, err := st.db.ExecContext(ctx, `INSERT INTO users (id, username, display_name, password_hash, role, created_at, password_changed_at) VALUES (1, 'alice', 'Alice', 'hash', 'admin', 1000, 1000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO hosts (id, owner_id, name, address, port, username, auth, persistence, tmux_session, tmux_socket, herdr_session, created_at, updated_at) VALUES (10, 1, 'devbox', '10.0.0.1', 22, 'alice', 'key', 'herdr', '', '', '', 1000, 1000)`); err != nil {
		t.Fatal(err)
	}
	return st, 1, 10
}

func TestInboxV3SupersedeFiveTurns(t *testing.T) {
	st, uid, hostID := openInboxV3TestStore(t)
	ctx := context.Background()
	const srv = "herdr:/run/herdr/v3.sock:default"
	const pane = "w1:p1"
	const cwd = "/home/alice/Projects/AI"
	base := int64(1798800000000)

	// Turn 1: initial semantic title + summary.
	r1, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-t1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:1", AgentSession: "sess-1",
			Title: "实现 Inbox v3 精简版", Cwd: cwd, Summary: "Turn 1 summary",
			OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000,
		},
	})
	if err != nil || !r1.Created {
		t.Fatalf("turn 1: %+v %v", r1, err)
	}

	// Mark turn 1 read to verify turn 2 resets read_at = 0.
	if _, err := st.UpdateUserInboxDeliveries(ctx, uid, "mark_read",
		[]InboxDeliveryUpdateItem{{ID: r1.ID, ExpectedVersion: 1}}, 0, base+1500); err != nil {
		t.Fatal(err)
	}

	turns := []struct {
		ev      string
		mark    string
		title   string
		summary string
		outcome string
		wantTit string
		wantSum string
		wantVer int64
	}{
		// Turn 2: auto-workspace slug title -> must preserve semantic title!
		{"ev-t2", "tm1:2", "ai-zkipf", "Turn 2 summary", InboxOutcomeDone, "实现 Inbox v3 精简版", "Turn 2 summary", 3},
		// Turn 3: empty title + empty summary -> must preserve semantic title and NOT carry over Turn 2 summary!
		{"ev-t3", "tm1:3", "", "", InboxOutcomeDone, "实现 Inbox v3 精简版", "", 4},
		// Turn 4: shell launch title + failure outcome -> preserve semantic title, replace summary & outcome.
		{"ev-t4", "tm1:4", "cd /home/alice/Projects/AI && exec ag", "Turn 4 failed", InboxOutcomeFailed, "实现 Inbox v3 精简版", "Turn 4 failed", 5},
		// Turn 5: new semantic title + done summary -> replaces title and summary.
		{"ev-t5", "tm1:5", "Inbox v3 最终验收", "Turn 5 completed cleanly", InboxOutcomeDone, "Inbox v3 最终验收", "Turn 5 completed cleanly", 6},
	}

	for i, tc := range turns {
		ts := base + int64((i+2)*1000)
		res, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
			HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: tc.ev,
			Status: tc.outcome, AllowBaselineCreate: true, NowMs: ts,
			Delivery: InboxDelivery{
				Server: srv, Pane: pane, TurnMark: tc.mark, AgentSession: "sess-1",
				Title: tc.title, Cwd: cwd, Summary: tc.summary,
				OutcomeKind: tc.outcome, CreatedAt: ts,
			},
		})
		if err != nil {
			t.Fatalf("turn %d: %v", i+2, err)
		}
		if !res.Created || res.ID != r1.ID || res.TurnMark != tc.mark {
			t.Fatalf("turn %d expected in-place supersede keeping ID=%d, got %+v", i+2, r1.ID, res)
		}

		list, counts, err := st.ListUserInboxDeliveries(ctx, uid, ts, 100)
		if err != nil {
			t.Fatal(err)
		}
		if counts.PendingDeliveries != 1 || len(list) != 1 {
			t.Fatalf("turn %d expected exactly 1 pending row, got counts=%+v list=%+v", i+2, counts, list)
		}
		got := list[0]
		if got.ID != r1.ID || got.Version != tc.wantVer || got.ReadAt != 0 || got.Title != tc.wantTit || got.Summary != tc.wantSum || got.OutcomeKind != tc.outcome || got.EventKey != tc.ev || got.TurnMark != tc.mark {
			t.Fatalf("turn %d mismatch: got %+v", i+2, got)
		}
	}

	// Re-reporting an earlier superseded event_key (ev-t1) MUST be suppressed (no resurrection).
	resOld, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-t1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 9000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:1", AgentSession: "sess-1",
			OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000,
		},
	})
	if err != nil || resOld.Created || !resOld.SuppressedByWatermark {
		t.Fatalf("superseded ev-t1 must not resurrect, got %+v err=%v", resOld, err)
	}
}

func TestInboxV3SnoozedSupersedeAndOutOfOrderGuard(t *testing.T) {
	st, uid, hostID := openInboxV3TestStore(t)
	ctx := context.Background()
	const srv = "herdr:/run/herdr/snz.sock:default"
	const pane = "w1:p1"
	base := int64(1798800000000)
	snoozeUntil := base + 3600_000

	r1, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-s1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:1", AgentSession: "sess-snz",
			Title: "Snooze task", Summary: "Round 1", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 2000,
		},
	})
	if err != nil || !r1.Created {
		t.Fatalf("seed snooze: %+v %v", r1, err)
	}
	if _, err := st.UpdateUserInboxDeliveries(ctx, uid, "snooze",
		[]InboxDeliveryUpdateItem{{ID: r1.ID, ExpectedVersion: 1}}, snoozeUntil, base+2100); err != nil {
		t.Fatal(err)
	}

	// Out-of-order late arrival with older created_at (base+1000 < base+2000) MUST be suppressed!
	rLate, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-late-old",
		Status: "failed", AllowBaselineCreate: true, NowMs: base + 2200,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:0", AgentSession: "sess-snz",
			Summary: "Stale older turn", OutcomeKind: InboxOutcomeFailed, CreatedAt: base + 1000,
		},
	})
	if err != nil || rLate.Created || !rLate.SuppressedByWatermark || rLate.ID != r1.ID || rLate.TurnMark != "tm1:1" {
		t.Fatalf("older created_at must be suppressed returning target ID/TurnMark, got %+v err=%v", rLate, err)
	}

	// Newer done turn on snoozed conversation MUST preserve active snooze.
	r2, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-s2",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 3000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:2", AgentSession: "sess-snz",
			Summary: "Round 2 done", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 3000,
		},
	})
	if err != nil || !r2.Created || r2.ID != r1.ID || r2.WokeSnoozed {
		t.Fatalf("done turn on snoozed conversation must keep snooze, got %+v err=%v", r2, err)
	}
	byID2, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{r1.ID})
	if byID2[r1.ID].State != InboxDeliveryStateSnoozed || byID2[r1.ID].SnoozedUntil != snoozeUntil || byID2[r1.ID].Summary != "Round 2 done" {
		t.Fatalf("expected active snooze preserved with updated turn, got %+v", byID2[r1.ID])
	}

	// Newer rate_limit turn on snoozed conversation MUST wake snooze immediately!
	r3, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-s3",
		Status: "failed", AllowBaselineCreate: true, NowMs: base + 4000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:3", AgentSession: "sess-snz",
			Summary: "Hit 429 quota", OutcomeKind: InboxOutcomeRateLimit, CreatedAt: base + 4000,
		},
	})
	if err != nil || !r3.Created || r3.ID != r1.ID || !r3.WokeSnoozed {
		t.Fatalf("rate_limit turn on snoozed conversation must wake immediately, got %+v err=%v", r3, err)
	}
	byID3, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{r1.ID})
	if byID3[r1.ID].State != InboxDeliveryStatePending || byID3[r1.ID].SnoozedUntil != 0 || byID3[r1.ID].OutcomeKind != InboxOutcomeRateLimit {
		t.Fatalf("expected woken pending rate_limit row, got %+v", byID3[r1.ID])
	}
}

func TestInboxV3DistinctSessionAndAbnormalExitNotOverwritten(t *testing.T) {
	st, uid, hostID := openInboxV3TestStore(t)
	ctx := context.Background()
	const srv = "herdr:/run/herdr/iso.sock:default"
	const pane = "w1:p1"
	base := int64(1798800000000)

	rS1, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-iso-s1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{Server: srv, Pane: pane, TurnMark: "tm1:1", AgentSession: "sess-A", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000},
	})
	if err != nil || !rS1.Created {
		t.Fatalf("rS1: %+v %v", rS1, err)
	}
	// Distinct agent_session in the same pane MUST NOT overwrite sess-A.
	rS2, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-iso-s2",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 2000,
		Delivery: InboxDelivery{Server: srv, Pane: pane, TurnMark: "tm1:2", AgentSession: "sess-B", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 2000},
	})
	if err != nil || !rS2.Created || rS2.ID == rS1.ID {
		t.Fatalf("distinct session must create new row, got rS1=%d rS2=%+v err=%v", rS1.ID, rS2, err)
	}
	// Abnormal exit in same pane MUST NOT overwrite sess-A or sess-B.
	rCrash, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: "exit\x00inst-c1", EventKey: "exit:inst-c1",
		Status: "exited", AllowBaselineCreate: true, NowMs: base + 3000,
		Delivery: InboxDelivery{Server: srv, Pane: pane, TurnMark: "exit:inst-c1", AgentSession: "sess-A", InstanceID: "inst-c1", OutcomeKind: InboxOutcomeAbnormalExit, CreatedAt: base + 3000},
	})
	if err != nil || !rCrash.Created || rCrash.ID == rS1.ID || rCrash.ID == rS2.ID {
		t.Fatalf("abnormal_exit must stay distinct, got %+v err=%v", rCrash, err)
	}
	// Subsequent normal turn for sess-A supersedes rS1 ONLY (leaving rS2 and rCrash untouched).
	rS1Next, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-iso-s1-2",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 4000,
		Delivery: InboxDelivery{Server: srv, Pane: pane, TurnMark: "tm1:3", AgentSession: "sess-A", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 4000},
	})
	if err != nil || !rS1Next.Created || rS1Next.ID != rS1.ID {
		t.Fatalf("sess-A turn 2 must supersede rS1 only, got %+v err=%v", rS1Next, err)
	}
	_, counts, err := st.ListUserInboxDeliveries(ctx, uid, base+5000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if counts.PendingDeliveries != 3 {
		t.Fatalf("expected 3 pending rows (sess-A, sess-B, abnormal_exit), got %+v", counts)
	}
}

func TestInboxV3Migration0070CollapseAndAntiResurrection(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "corral.db")

	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `CREATE TABLE schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	for _, name := range names {
		if name >= "migrations/0070_" {
			break
		}
		body, rerr := migrationFS.ReadFile(name)
		if rerr != nil {
			t.Fatal(rerr)
		}
		for _, stmt := range splitSQL(string(body)) {
			if _, eerr := raw.ExecContext(ctx, stmt); eerr != nil {
				t.Fatalf("apply %s: %v", name, eerr)
			}
		}
		if _, ierr := raw.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)`, name, time.Now().Unix()); ierr != nil {
			t.Fatal(ierr)
		}
	}

	if _, err := raw.ExecContext(ctx, `INSERT INTO users (id, username, display_name, password_hash, role, created_at, password_changed_at) VALUES (1, 'alice', 'Alice', 'hash', 'admin', 1000, 1000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO hosts (id, owner_id, name, address, port, username, auth, persistence, tmux_session, tmux_socket, herdr_session, created_at, updated_at) VALUES (10, 1, 'devbox', '10.0.0.1', 22, 'alice', 'key', 'herdr', '', '', '', 1000, 1000)`); err != nil {
		t.Fatal(err)
	}

	const srv = "herdr:/run/herdr/m70.sock:default"
	// Seed 20 duplicate pending/snoozed turns for (p1, sess-dup) WITHOUT pre-populating inbox_delivery_events!
	for i := 1; i <= 20; i++ {
		stVal := "pending"
		if i%3 == 0 {
			stVal = "snoozed"
		}
		if _, err := raw.ExecContext(ctx,
			`INSERT INTO inbox_deliveries (owner_id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id, title, summary, outcome_kind, created_at, state, snoozed_until, version)
			 VALUES (1, 10, ?, ?, 'p1', ?, 'sess-dup', 'inst-1', 'Dup Conv', ?, 'done', ?, ?, ?, 1)`,
			fmt.Sprintf("ev-dup-%02d", i), srv, fmt.Sprintf("tm1:%02d", i), fmt.Sprintf("turn %d", i), int64(10000+i*100), stVal, int64(9999999999999),
		); err != nil {
			t.Fatal(err)
		}
	}
	// Seed 1 abnormal_exit on same pane, 1 done row on same session, and 1 distinct session row (all MUST survive).
	if _, err := raw.ExecContext(ctx,
		`INSERT INTO inbox_deliveries (owner_id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id, title, summary, outcome_kind, created_at, state, version)
		 VALUES
		   (1, 10, 'exit:inst-1', ?, 'p1', 'exit:inst-1', 'sess-dup', 'inst-1', 'Crash', 'SIGKILL', 'abnormal_exit', 15000, 'pending', 1),
		   (1, 10, 'ev-done-old', ?, 'p1', 'tm1:old', 'sess-dup', 'inst-1', 'Archived', 'old', 'done', 9000, 'done', 1),
		   (1, 10, 'ev-other-sess', ?, 'p1', 'tm1:other', 'sess-other', 'inst-2', 'Other', 'other', 'done', 12000, 'pending', 1)`,
		srv, srv, srv,
	); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	// Open runs migration 0070.
	st, err := Open(dataDir)
	if err != nil {
		t.Fatalf("Store.Open upgrade with 0070 failed: %v", err)
	}
	defer st.Close()

	list, counts, err := st.ListUserInboxDeliveries(ctx, 1, 20000, 100)
	if err != nil {
		t.Fatal(err)
	}
	// Expected surviving rows: ev-dup-20 (newest of 20), exit:inst-1, ev-other-sess (3 pending) + ev-done-old (1 done).
	if counts.PendingDeliveries != 3 || counts.SnoozedDeliveries != 0 || counts.RecentDone != 1 || len(list) != 4 {
		t.Fatalf("migration 0070 collapse mismatch: counts=%+v list=%+v", counts, list)
	}
	foundWinner := false
	for _, d := range list {
		if d.EventKey == "ev-dup-20" {
			foundWinner = true
		}
		if d.AgentSession == "sess-dup" && d.State != InboxDeliveryStateDone && d.OutcomeKind != InboxOutcomeAbnormalExit && d.EventKey != "ev-dup-20" {
			t.Fatalf("older duplicate row %q should have been deleted by 0070", d.EventKey)
		}
	}
	if !foundWinner {
		t.Fatalf("expected newest duplicate ev-dup-20 to win, got %+v", list)
	}

	// Re-reporting ANY of the 19 deleted event_keys MUST be suppressed by inbox_delivery_events!
	for i := 1; i <= 19; i++ {
		res, err := st.RecordInboxDelivery(ctx, 1, InboxDeliveryRecordInput{
			HostID: 10, ScopeKey: srv + "\x00p1", EventKey: fmt.Sprintf("ev-dup-%02d", i),
			Status: "done", AllowBaselineCreate: true, NowMs: 25000,
			Delivery: InboxDelivery{
				Server: srv, Pane: "p1", AgentSession: "sess-dup", InstanceID: "inst-1",
				OutcomeKind: InboxOutcomeDone, CreatedAt: 25000,
			},
		})
		if err != nil {
			t.Fatalf("re-report ev-dup-%02d: %v", i, err)
		}
		if res.Created || !res.SuppressedByWatermark {
			t.Fatalf("deleted ev-dup-%02d resurrected! got %+v", i, res)
		}
	}
}

func TestInboxV3EnrichActiveInboxDeliveryFromConvo(t *testing.T) {
	st, uid, hostID := openInboxV3TestStore(t)
	ctx := context.Background()
	const srv = "herdr:/run/herdr/enr.sock:default"
	const pane = "w1:p1"
	const cwd = "/home/alice/Projects/AI"
	base := int64(1798800000000)

	// Record a delivery with auto-workspace slug title (normalized to "AI"), empty summary, empty session.
	r1, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-enr-1",
		Status: "done", AllowBaselineCreate: true, NowMs: base,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:1", Title: "ai-zkipf", Cwd: cwd,
			OutcomeKind: InboxOutcomeDone, CreatedAt: base,
		},
	})
	if err != nil || !r1.Created {
		t.Fatalf("seed: %+v %v", r1, err)
	}
	byID0, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{r1.ID})
	if byID0[r1.ID].Title != "AI" {
		t.Fatalf("expected auto-workspace slug normalized to AI, got %q", byID0[r1.ID].Title)
	}

	// Enrich from convo upgrades title, fills empty summary (when turnMark matches), fills empty session, WITHOUT bumping version!
	updated, err := st.EnrichActiveInboxDeliveryFromConvo(ctx, uid, hostID, srv, pane, "sess-resolved", "tm1:1", cwd, "修复多主机同步延迟", "已完成全部修复并跑通测试。", base+500, base)
	if err != nil || !updated {
		t.Fatalf("expected EnrichActiveInboxDeliveryFromConvo updated=true, got %v err=%v", updated, err)
	}
	byID1, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{r1.ID})
	got := byID1[r1.ID]
	if got.Title != "修复多主机同步延迟" || got.Summary != "已完成全部修复并跑通测试。" || got.AgentSession != "sess-resolved" || got.Version != 1 {
		t.Fatalf("unexpected enriched row: %+v", got)
	}

	// Second call must NOT overwrite existing semantic title or non-empty summary -> updated=false.
	updated2, err := st.EnrichActiveInboxDeliveryFromConvo(ctx, uid, hostID, srv, pane, "sess-resolved", "tm1:1", cwd, "另一个标题", "另一段摘要", base+600, base)
	if err != nil || updated2 {
		t.Fatalf("expected no-op second enrichment, got updated=%v err=%v", updated2, err)
	}

	// Mismatched turnMark MUST NOT backfill stale summary onto a newer turn with empty summary!
	r2, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-enr-2",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:2", AgentSession: "sess-resolved",
			Title: "AI", Cwd: cwd, Summary: "", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000,
		},
	})
	if err != nil || !r2.Created {
		t.Fatalf("seed turn 2: %+v %v", r2, err)
	}
	updatedMismatch, err := st.EnrichActiveInboxDeliveryFromConvo(ctx, uid, hostID, srv, pane, "sess-resolved", "tm1:1", cwd, "", "Turn 1 stale summary", base+2000, base+1000)
	if err != nil || updatedMismatch {
		t.Fatalf("mismatched turnMark must not write stale summary, got updated=%v err=%v", updatedMismatch, err)
	}
	// Stale snapshot (curCreatedAt > snapAtMs) or old reply timestamp (replyAtMs + 15000 < curCreatedAt) MUST NOT write summary even when turnMark matches!
	updatedStaleSnap, err := st.EnrichActiveInboxDeliveryFromConvo(ctx, uid, hostID, srv, pane, "sess-resolved", "tm1:2", cwd, "", "Stale snapshot summary", base+500, base+1000)
	if err != nil || updatedStaleSnap {
		t.Fatalf("stale snapAtMs < curCreatedAt must not write summary, got updated=%v err=%v", updatedStaleSnap, err)
	}
	updatedOldReply, err := st.EnrichActiveInboxDeliveryFromConvo(ctx, uid, hostID, srv, pane, "sess-resolved", "tm1:2", cwd, "", "Old reply summary", base+2000, base-20000)
	if err != nil || updatedOldReply {
		t.Fatalf("old replyAtMs (>15s before curCreatedAt) must not write summary, got updated=%v err=%v", updatedOldReply, err)
	}
	byID2, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{r2.ID})
	if byID2[r2.ID].Summary != "" {
		t.Fatalf("expected Turn 2 summary to stay empty on turnMark/freshness mismatch, got %q", byID2[r2.ID].Summary)
	}

	// Empty/missing turnMark MUST refuse agent_session AND title upgrade (R2 #4)!
	const paneNoTM = "w1:p-notm"
	rNoTM, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneNoTM, EventKey: "ev-notm-1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{
			Server: srv, Pane: paneNoTM, TurnMark: "tm1:99", AgentSession: "",
			Title: "AI", Cwd: cwd, Summary: "ok", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000,
		},
	})
	if err != nil || !rNoTM.Created {
		t.Fatalf("seed rNoTM: %+v %v", rNoTM, err)
	}
	updatedNoTM, err := st.EnrichActiveInboxDeliveryFromConvo(ctx, uid, hostID, srv, paneNoTM, "sess-new", "", cwd, "Semantic Title", "", base+2000, 0)
	if err != nil || updatedNoTM {
		t.Fatalf("empty turnMark must refuse agent_session and title upgrade, got updated=%v err=%v", updatedNoTM, err)
	}
	byIDNoTM, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rNoTM.ID})
	if byIDNoTM[rNoTM.ID].AgentSession != "" || byIDNoTM[rNoTM.ID].Title != "AI" {
		t.Fatalf("rNoTM agent_session and title must remain untouched without matching turnMark, got %+v", byIDNoTM[rNoTM.ID])
	}

	// Empty agent_session row MUST NOT upgrade to a session already owned by another active row in the same pane!
	const paneDup = "w1:p-dup"
	rOwned, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneDup + ":1", EventKey: "ev-owned-1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{
			Server: srv, Pane: paneDup, TurnMark: "tm1:10", AgentSession: "sess-owned", InstanceID: "inst-a",
			Title: "Owned Row", Cwd: cwd, Summary: "ok", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000,
		},
	})
	if err != nil || !rOwned.Created {
		t.Fatalf("seed rOwned: %+v %v", rOwned, err)
	}
	rUnowned, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneDup + ":2", EventKey: "ev-unowned-1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 2000,
		Delivery: InboxDelivery{
			Server: srv, Pane: paneDup, TurnMark: "tm1:11", AgentSession: "", InstanceID: "inst-b",
			Title: "Unowned Row", Cwd: cwd, Summary: "ok", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 2000,
		},
	})
	if err != nil || !rUnowned.Created || rUnowned.ID == rOwned.ID {
		t.Fatalf("seed rUnowned: %+v %v", rUnowned, err)
	}
	updatedDup, err := st.EnrichActiveInboxDeliveryFromConvo(ctx, uid, hostID, srv, paneDup, "sess-owned", "tm1:11", cwd, "", "", base+3000, 0)
	if err != nil || updatedDup {
		t.Fatalf("must not upgrade empty agent_session to a session already owned by another active row, got updated=%v err=%v", updatedDup, err)
	}
	byIDDup, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rUnowned.ID})
	if byIDDup[rUnowned.ID].AgentSession != "" {
		t.Fatalf("rUnowned agent_session must remain empty, got %q", byIDDup[rUnowned.ID].AgentSession)
	}
}

func TestInboxV3NoWildcardCrossSessionDeletion(t *testing.T) {
	st, uid, hostID := openInboxV3TestStore(t)
	ctx := context.Background()
	const srv = "herdr:/run/herdr/wild.sock:default"
	const pane = "w1:p1"
	base := int64(1798800000000)

	// 1. Two distinct active sessions in the same pane.
	rA, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-w-a",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{Server: srv, Pane: pane, TurnMark: "tm1:a", AgentSession: "sess-A", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000},
	})
	if err != nil || !rA.Created {
		t.Fatalf("seed rA: %+v %v", rA, err)
	}
	rB, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-w-b",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 2000,
		Delivery: InboxDelivery{Server: srv, Pane: pane, TurnMark: "tm1:b", AgentSession: "sess-B", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 2000},
	})
	if err != nil || !rB.Created || rB.ID == rA.ID {
		t.Fatalf("seed rB: %+v %v", rB, err)
	}

	// Incomplete identity (empty agent_session AND empty instance_id) MUST NOT
	// wildcard-match or delete sess-A / sess-B when len(paneRows) > 1!
	rWild, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-w-empty",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 3000,
		Delivery: InboxDelivery{Server: srv, Pane: pane, TurnMark: "tm1:empty", AgentSession: "", InstanceID: "", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 3000},
	})
	if err != nil || !rWild.Created {
		t.Fatalf("record incomplete identity: %+v %v", rWild, err)
	}
	if rWild.ID == rA.ID || rWild.ID == rB.ID {
		t.Fatalf("incomplete identity must NOT overwrite sess-A or sess-B when pane has >1 active rows, got %+v", rWild)
	}
	byID, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rA.ID, rB.ID, rWild.ID})
	if len(byID) != 3 {
		t.Fatalf("all 3 rows (sess-A, sess-B, incomplete) must survive without wildcard cross-session deletion, got %+v", byID)
	}

	// 2. When a pane has ONLY 1 active row, incomplete identity still supersedes it in-place.
	const paneSolo = "w1:p-solo"
	rSolo1, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneSolo, EventKey: "ev-solo-1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{Server: srv, Pane: paneSolo, TurnMark: "tm1:s1", AgentSession: "sess-solo", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000},
	})
	if err != nil || !rSolo1.Created {
		t.Fatalf("seed solo1: %+v %v", rSolo1, err)
	}
	rSolo2, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneSolo, EventKey: "ev-solo-2",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 2000,
		Delivery: InboxDelivery{Server: srv, Pane: paneSolo, TurnMark: "tm1:s2", AgentSession: "", InstanceID: "", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 2000},
	})
	if err != nil || !rSolo2.Created || rSolo2.ID != rSolo1.ID {
		t.Fatalf("sole active row in pane should supersede in-place, got %+v err=%v", rSolo2, err)
	}

	// 3. Shared instance_id across Session A & Session B (e.g. /resume in same process):
	//    an incoming empty-session event with the same instance_id MUST NOT overwrite either session!
	const paneResume = "w1:p-resume"
	rResA, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneResume, EventKey: "ev-res-a",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{Server: srv, Pane: paneResume, TurnMark: "tm1:ra", AgentSession: "sess-res-A", InstanceID: "inst-shared", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000},
	})
	if err != nil || !rResA.Created {
		t.Fatalf("seed rResA: %+v %v", rResA, err)
	}
	rResB, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneResume, EventKey: "ev-res-b",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 2000,
		Delivery: InboxDelivery{Server: srv, Pane: paneResume, TurnMark: "tm1:rb", AgentSession: "sess-res-B", InstanceID: "inst-shared", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 2000},
	})
	if err != nil || !rResB.Created || rResB.ID == rResA.ID {
		t.Fatalf("seed rResB: %+v %v", rResB, err)
	}
	rResEmpty, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneResume, EventKey: "ev-res-empty",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 3000,
		Delivery: InboxDelivery{Server: srv, Pane: paneResume, TurnMark: "tm1:rempty", AgentSession: "", InstanceID: "inst-shared", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 3000},
	})
	if err != nil || !rResEmpty.Created {
		t.Fatalf("record empty-session shared instance_id: %+v %v", rResEmpty, err)
	}
	if rResEmpty.ID == rResA.ID || rResEmpty.ID == rResB.ID {
		t.Fatalf("empty-session event with shared instance_id MUST NOT overwrite Session A or Session B, got %+v", rResEmpty)
	}
	byIDRes, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rResA.ID, rResB.ID, rResEmpty.ID})
	if len(byIDRes) != 3 {
		t.Fatalf("all 3 rows (sess-res-A, sess-res-B, empty) must survive, got %+v", byIDRes)
	}

	// 4. R3 #1: Follow-up A -> B -> empty -> A on shared instance_id MUST supersede exact
	//    Session A (rResA.ID) instead of mixing in or overwriting rResEmpty!
	rResA2, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneResume, EventKey: "ev-res-a2",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 4000,
		Delivery: InboxDelivery{Server: srv, Pane: paneResume, TurnMark: "tm1:ra2", AgentSession: "sess-res-A", InstanceID: "inst-shared", Summary: "A turn 2", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 4000},
	})
	if err != nil || !rResA2.Created || rResA2.ID != rResA.ID {
		t.Fatalf("exact Session A turn 2 MUST supersede rResA (%d) directly, got %+v err=%v", rResA.ID, rResA2, err)
	}
	// And a brand-new Session C sharing inst-shared MUST NOT claim rResEmpty while Session A/B exist!
	rResC, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneResume, EventKey: "ev-res-c1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 5000,
		Delivery: InboxDelivery{Server: srv, Pane: paneResume, TurnMark: "tm1:rc1", AgentSession: "sess-res-C", InstanceID: "inst-shared", Summary: "C turn 1", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 5000},
	})
	if err != nil || !rResC.Created || rResC.ID == rResEmpty.ID || rResC.ID == rResA.ID || rResC.ID == rResB.ID {
		t.Fatalf("new Session C with conflicting shared instance_id MUST NOT claim empty row, got %+v err=%v", rResC, err)
	}
	byIDRes4, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rResA.ID, rResB.ID, rResEmpty.ID, rResC.ID})
	if len(byIDRes4) != 4 || byIDRes4[rResA.ID].Summary != "A turn 2" || byIDRes4[rResEmpty.ID].AgentSession != "" {
		t.Fatalf("expected all 4 rows intact with A superseded in place and empty row untouched, got %+v", byIDRes4)
	}
}

func TestInboxV3ExactEventKeySeverityUpgradeWakesSnoozed(t *testing.T) {
	st, uid, hostID := openInboxV3TestStore(t)
	ctx := context.Background()
	const srv = "herdr:/run/herdr/sev.sock:default"
	const pane = "w1:p1"
	base := int64(1798800000000)
	snoozeUntil := base + 3600_000

	r1, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-sev-same",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:1", AgentSession: "sess-sev",
			Title: "Sev Task", Summary: "Initial done", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000,
		},
	})
	if err != nil || !r1.Created {
		t.Fatalf("seed r1: %+v %v", r1, err)
	}
	// Mark read + snooze the delivery.
	if _, err := st.UpdateUserInboxDeliveries(ctx, uid, "mark_read",
		[]InboxDeliveryUpdateItem{{ID: r1.ID, ExpectedVersion: 1}}, 0, base+1100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateUserInboxDeliveries(ctx, uid, "snooze",
		[]InboxDeliveryUpdateItem{{ID: r1.ID, ExpectedVersion: 2}}, snoozeUntil, base+1200); err != nil {
		t.Fatal(err)
	}

	// Re-report EXACT same event_key upgraded from done -> rate_limit: MUST wake snoozed row!
	rUp, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-sev-same",
		Status: "failed", AllowBaselineCreate: true, NowMs: base + 2000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:1", AgentSession: "sess-sev",
			Title: "Sev Task", Summary: "Upgraded to 429 rate limit", OutcomeKind: InboxOutcomeRateLimit, CreatedAt: base + 2000,
		},
	})
	if err != nil || rUp.Created || !rUp.Enriched || !rUp.WokeSnoozed || rUp.ID != r1.ID {
		t.Fatalf("exact event_key severity upgrade must wake snoozed row, got %+v err=%v", rUp, err)
	}
	byID, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{r1.ID})
	got := byID[r1.ID]
	if got.State != InboxDeliveryStatePending || got.SnoozedUntil != 0 || got.ReadAt != 0 || got.OutcomeKind != InboxOutcomeRateLimit || got.Version != 4 {
		t.Fatalf("expected woken unread pending rate_limit at version=4, got %+v", got)
	}
}
