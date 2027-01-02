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
	// Also seed a pre-session (agent_session = '') row + newer initialized-session row sharing the same instance_id
	// on another pane (w63:p1) to verify 0070 collapses the pre-session row and prevents resurrection, PLUS a
	// conflicting /resume shared-instance_id pane (w65:p1: Session A t=1000, Session B t=2000, empty t=3000,
	// Session A t=4000) where the empty-session row MUST be preserved because ownership is ambiguous.
	if _, err := raw.ExecContext(ctx,
		`INSERT INTO inbox_deliveries (owner_id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id, title, summary, outcome_kind, created_at, state, version)
		 VALUES
		   (1, 10, 'exit:inst-1', ?, 'p1', 'exit:inst-1', 'sess-dup', 'inst-1', 'Crash', 'SIGKILL', 'abnormal_exit', 15000, 'pending', 1),
		   (1, 10, 'ev-done-old', ?, 'p1', 'tm1:old', 'sess-dup', 'inst-1', 'Archived', 'old', 'done', 9000, 'done', 1),
		   (1, 10, 'ev-other-sess', ?, 'p1', 'tm1:other', 'sess-other', 'inst-2', 'Other', 'other', 'done', 12000, 'pending', 1),
		   (1, 10, 'ev-pre-empty', ?, 'w63:p1', 'tm63:1', '', 'inst_799c074d', 'Pre Session', 'turn 1', 'done', 11000, 'pending', 1),
		   (1, 10, 'ev-pre-init', ?, 'w63:p1', 'tm63:2', 'aebd57c4-1111-2222-3333-444444444444', 'inst_799c074d', 'Init Session', 'turn 2', 'done', 13000, 'pending', 1),
		   (1, 10, 'ev-res-a1', ?, 'w65:p1', 'tm65:1', 'sess-res-A', 'inst_resume', 'Res A1', 'a1', 'done', 1000, 'pending', 1),
		   (1, 10, 'ev-res-b1', ?, 'w65:p1', 'tm65:2', 'sess-res-B', 'inst_resume', 'Res B1', 'b1', 'done', 2000, 'pending', 1),
		   (1, 10, 'ev-res-emp', ?, 'w65:p1', 'tm65:3', '', 'inst_resume', 'Res Empty', 'emp', 'done', 3000, 'pending', 1),
		   (1, 10, 'ev-res-a2', ?, 'w65:p1', 'tm65:4', 'sess-res-A', 'inst_resume', 'Res A2', 'a2', 'done', 4000, 'pending', 1)`,
		srv, srv, srv, srv, srv, srv, srv, srv, srv,
	); err != nil {
		t.Fatal(err)
	}
	// Apply 0070 alone first on raw DB to verify 0070 itself collapses ev-pre-empty (not only 0071)
	// while preserving ev-res-emp under conflicting /resume sessions on inst_resume.
	body0070, err := migrationFS.ReadFile("migrations/0070_inbox_session_supersede.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range splitSQL(string(body0070)) {
		if _, eerr := raw.ExecContext(ctx, stmt); eerr != nil {
			t.Fatalf("apply 0070: %v", eerr)
		}
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES ('migrations/0070_inbox_session_supersede.sql', ?)`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	var preEmptyCountAfter0070 int
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_deliveries WHERE event_key = 'ev-pre-empty'`).Scan(&preEmptyCountAfter0070); err != nil {
		t.Fatal(err)
	}
	if preEmptyCountAfter0070 != 0 {
		t.Fatalf("expected 0070 alone to delete ev-pre-empty, found %d rows", preEmptyCountAfter0070)
	}
	var resEmptyCountAfter0070 int
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_deliveries WHERE event_key = 'ev-res-emp'`).Scan(&resEmptyCountAfter0070); err != nil {
		t.Fatal(err)
	}
	if resEmptyCountAfter0070 != 1 {
		t.Fatalf("expected 0070 alone to preserve ambiguous /resume row ev-res-emp, found %d rows", resEmptyCountAfter0070)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	// Open runs remaining migrations (0071, idempotent no-op here).
	st, err := Open(dataDir)
	if err != nil {
		t.Fatalf("Store.Open upgrade with 0070/0071 failed: %v", err)
	}
	defer st.Close()

	list, counts, err := st.ListUserInboxDeliveries(ctx, 1, 20000, 100)
	if err != nil {
		t.Fatal(err)
	}
	// Expected surviving rows: ev-dup-20, exit:inst-1, ev-other-sess, ev-pre-init, ev-res-a2, ev-res-b1, ev-res-emp (7 pending) + ev-done-old (1 done).
	if counts.PendingDeliveries != 7 || counts.SnoozedDeliveries != 0 || counts.RecentDone != 1 || len(list) != 8 {
		t.Fatalf("migration 0070 collapse mismatch: counts=%+v list=%+v", counts, list)
	}
	foundWinner := false
	foundPreInit := false
	foundResEmp := false
	for _, d := range list {
		if d.EventKey == "ev-dup-20" {
			foundWinner = true
		}
		if d.EventKey == "ev-pre-init" {
			foundPreInit = true
		}
		if d.EventKey == "ev-res-emp" {
			foundResEmp = true
		}
		if d.EventKey == "ev-pre-empty" {
			t.Fatalf("pre-session duplicate ev-pre-empty should have been deleted by 0070")
		}
		if d.AgentSession == "sess-dup" && d.State != InboxDeliveryStateDone && d.OutcomeKind != InboxOutcomeAbnormalExit && d.EventKey != "ev-dup-20" {
			t.Fatalf("older duplicate row %q should have been deleted by 0070", d.EventKey)
		}
	}
	if !foundWinner || !foundPreInit || !foundResEmp {
		t.Fatalf("expected ev-dup-20, ev-pre-init, and ev-res-emp to survive, got %+v", list)
	}

	// Re-reporting ANY of the 19 deleted event_keys OR ev-pre-empty MUST be suppressed by inbox_delivery_events!
	deletedKeys := make([]string, 0, 20)
	for i := 1; i <= 19; i++ {
		deletedKeys = append(deletedKeys, fmt.Sprintf("ev-dup-%02d", i))
	}
	deletedKeys = append(deletedKeys, "ev-pre-empty")
	for _, ek := range deletedKeys {
		res, err := st.RecordInboxDelivery(ctx, 1, InboxDeliveryRecordInput{
			HostID: 10, ScopeKey: srv + "\x00p1", EventKey: ek,
			Status: "done", AllowBaselineCreate: true, NowMs: 25000,
			Delivery: InboxDelivery{
				Server: srv, Pane: "p1", AgentSession: "sess-dup", InstanceID: "inst-1",
				OutcomeKind: InboxOutcomeDone, CreatedAt: 25000,
			},
		})
		if err != nil {
			t.Fatalf("re-report %s: %v", ek, err)
		}
		if res.Created || !res.SuppressedByWatermark {
			t.Fatalf("deleted %s resurrected! got %+v", ek, res)
		}
	}
}

func TestInboxV3Migration0071InstanceSessionDedup(t *testing.T) {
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
		if name >= "migrations/0071_" {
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

	const srv = "herdr:/run/herdr/m71.sock:default"
	// Simulate a host (like .230) that already ran old 0070 and still has:
	// - older pre-session pending row (ev-86) + newer initialized row (ev-183) on same instance_id
	// - same-timestamp older-id pre-session snoozed row (ev-tie-old) + higher-id initialized row (ev-tie-new)
	// - conflicting /resume shared-instance_id rows (Session A t=1000, Session B t=2000, empty t=3000,
	//   newer Session A t=4000) where empty row MUST survive because ownership between A and B is ambiguous
	// - rows that MUST survive: abnormal_exit with empty session, done row with empty session,
	//   newer empty-session row after initialized row, empty-session row with a different instance_id.
	if _, err := raw.ExecContext(ctx,
		`INSERT INTO inbox_deliveries (id, owner_id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id, title, summary, outcome_kind, created_at, state, snoozed_until, version)
		 VALUES
		   (86,  1, 10, 'ev-86',        ?, 'w63:p1', 'tm63:1', '',            'inst_799c', 'Pre',       'old turn',   'done',          10000, 'pending', 0, 1),
		   (183, 1, 10, 'ev-183',       ?, 'w63:p1', 'tm63:2', 'aebd57c4-1',  'inst_799c', 'Init',      'new turn',   'done',          20000, 'pending', 0, 1),
		   (200, 1, 10, 'ev-tie-old',   ?, 'w64:p1', 'tm64:1', '  ',          ' inst_tie ','Tie Old',   'tie 1',      'done',          15000, 'snoozed', 9999999999999, 1),
		   (201, 1, 10, 'ev-tie-new',   ?, 'w64:p1', 'tm64:2', 'sess-tie-1',  'inst_tie',  'Tie New',   'tie 2',      'done',          15000, 'pending', 0, 1),
		   (210, 1, 10, 'ev-crash',     ?, 'w63:p1', 'exit:1', '',            'inst_799c', 'Crash',     'SIGKILL',    'abnormal_exit',  9000, 'pending', 0, 1),
		   (211, 1, 10, 'ev-done',      ?, 'w63:p1', 'tm63:0', '',            'inst_799c', 'Archived',  'done',       'done',           8000, 'done',    0, 1),
		   (212, 1, 10, 'ev-newer-emp', ?, 'w63:p1', 'tm63:3', '',            'inst_799c', 'Newer Emp', 'later turn', 'done',          25000, 'pending', 0, 1),
		   (213, 1, 10, 'ev-diff-inst', ?, 'w63:p1', 'tm63:4', '',            'inst_other','Diff Inst', 'other',      'done',           9500, 'pending', 0, 1),
		   (220, 1, 10, 'ev-res-a1',    ?, 'w65:p1', 'tm65:1', 'sess-res-A',  'inst_res',  'Res A1',    'a1',         'done',           1000, 'pending', 0, 1),
		   (221, 1, 10, 'ev-res-b1',    ?, 'w65:p1', 'tm65:2', 'sess-res-B',  'inst_res',  'Res B1',    'b1',         'done',           2000, 'pending', 0, 1),
		   (222, 1, 10, 'ev-res-emp',   ?, 'w65:p1', 'tm65:3', '',            'inst_res',  'Res Empty', 'emp',        'done',           3000, 'pending', 0, 1),
		   (223, 1, 10, 'ev-res-a2',    ?, 'w65:p1', 'tm65:4', 'sess-res-A',  'inst_res',  'Res A2',    'a2',         'done',           4000, 'pending', 0, 1)`,
		srv, srv, srv, srv, srv, srv, srv, srv, srv, srv, srv, srv,
	); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(dataDir)
	if err != nil {
		t.Fatalf("Store.Open upgrade with 0071 failed: %v", err)
	}
	defer st.Close()

	list, counts, err := st.ListUserInboxDeliveries(ctx, 1, 30000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if counts.PendingDeliveries != 9 || counts.SnoozedDeliveries != 0 || counts.RecentDone != 1 || len(list) != 10 {
		t.Fatalf("migration 0071 dedup mismatch: counts=%+v list=%+v", counts, list)
	}
	present := make(map[string]bool, len(list))
	for _, d := range list {
		present[d.EventKey] = true
	}
	for _, want := range []string{"ev-183", "ev-tie-new", "ev-crash", "ev-done", "ev-newer-emp", "ev-diff-inst", "ev-res-a1", "ev-res-b1", "ev-res-emp", "ev-res-a2"} {
		if !present[want] {
			t.Fatalf("expected %q to survive 0071, got keys=%v", want, present)
		}
	}
	for _, deleted := range []string{"ev-86", "ev-tie-old"} {
		if present[deleted] {
			t.Fatalf("expected %q to be deleted by 0071", deleted)
		}
		res, err := st.RecordInboxDelivery(ctx, 1, InboxDeliveryRecordInput{
			HostID: 10, ScopeKey: srv + "\x00w63:p1", EventKey: deleted,
			Status: "done", AllowBaselineCreate: true, NowMs: 35000,
			Delivery: InboxDelivery{
				Server: srv, Pane: "w63:p1", AgentSession: "", InstanceID: "inst_799c",
				OutcomeKind: InboxOutcomeDone, CreatedAt: 35000,
			},
		})
		if err != nil {
			t.Fatalf("re-report %s: %v", deleted, err)
		}
		if res.Created || !res.SuppressedByWatermark {
			t.Fatalf("deleted %s resurrected after 0071! got %+v", deleted, res)
		}
	}
}

func TestInboxV3PreSessionToInitializedSessionSameInstanceSupersede(t *testing.T) {
	st, uid, hostID := openInboxV3TestStore(t)
	ctx := context.Background()
	const srv = "herdr:/run/herdr/preinit.sock:default"
	const pane = "w63:p1"
	base := int64(1798800000000)

	// 1. Seed a historical session on the same pane (so paneRowCount > 1) plus a pre-session row
	//    (agent_session = '') for a new instance_id.
	rHist, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-pi-hist",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm:1", AgentSession: "sess-old", InstanceID: "inst-old",
			Title: "Old Session", Summary: "old", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000,
		},
	})
	if err != nil || !rHist.Created {
		t.Fatalf("seed rHist: %+v %v", rHist, err)
	}
	rPre, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-pi-pre",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 2000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm:2", AgentSession: "", InstanceID: "inst-new",
			Title: "Pre Session", Summary: "turn 1", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 2000,
		},
	})
	if err != nil || !rPre.Created || rPre.ID == rHist.ID {
		t.Fatalf("seed rPre: %+v %v", rPre, err)
	}

	// Incoming initialized-session turn with the EXACT same instance_id MUST supersede rPre in-place
	// even though paneRowCount > 1, while leaving rHist untouched!
	rInit, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-pi-init",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 3000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm:3", AgentSession: "sess-new", InstanceID: "inst-new",
			Title: "Init Session", Summary: "turn 2", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 3000,
		},
	})
	if err != nil || !rInit.Created || rInit.ID != rPre.ID {
		t.Fatalf("expected initialized-session turn to supersede rPre (%d) in-place, got %+v err=%v", rPre.ID, rInit, err)
	}
	byID, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rHist.ID, rPre.ID})
	if len(byID) != 2 || byID[rPre.ID].AgentSession != "sess-new" || byID[rHist.ID].AgentSession != "sess-old" {
		t.Fatalf("unexpected rows after pre->init supersede: %+v", byID)
	}

	// 2. If a pre-session orphan AND an initialized row already coexist on the same non-conflicting
	//    instance_id (e.g. legacy pre-dedup state), a subsequent turn for that initialized session
	//    supersedes the initialized row AND cleans up the older pre-session orphan without resurrecting it.
	const paneLegacy = "w63:p2"
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO inbox_deliveries (owner_id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id, title, summary, outcome_kind, created_at, state, version)
		 VALUES
		   (?, ?, 'ev-leg-other', ?, ?, 'tm:0', 'sess-other', 'inst-other', 'Other', 'other', 'done', ?, 'pending', 1),
		   (?, ?, 'ev-leg-pre',   ?, ?, 'tm:1', '',           'inst-leg',   'Pre',   'old',   'done', ?, 'pending', 1),
		   (?, ?, 'ev-leg-init',  ?, ?, 'tm:2', 'sess-leg',   'inst-leg',   'Init',  'mid',   'done', ?, 'pending', 1)`,
		uid, hostID, srv, paneLegacy, base+1000,
		uid, hostID, srv, paneLegacy, base+2000,
		uid, hostID, srv, paneLegacy, base+3000,
	); err != nil {
		t.Fatal(err)
	}
	rNext, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneLegacy, EventKey: "ev-leg-next",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 4000,
		Delivery: InboxDelivery{
			Server: srv, Pane: paneLegacy, TurnMark: "tm:3", AgentSession: "sess-leg", InstanceID: "inst-leg",
			Title: "Init", Summary: "latest", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 4000,
		},
	})
	if err != nil || !rNext.Created {
		t.Fatalf("record rNext: %+v %v", rNext, err)
	}
	var legacyPreCount int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_deliveries WHERE event_key = 'ev-leg-pre'`).Scan(&legacyPreCount); err != nil {
		t.Fatal(err)
	}
	if legacyPreCount != 0 {
		t.Fatalf("expected older pre-session orphan ev-leg-pre to be cleaned up, found %d rows", legacyPreCount)
	}
	var legacyOtherCount int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_deliveries WHERE event_key = 'ev-leg-other'`).Scan(&legacyOtherCount); err != nil {
		t.Fatal(err)
	}
	if legacyOtherCount != 1 {
		t.Fatalf("expected unrelated session ev-leg-other to survive, found %d rows", legacyOtherCount)
	}
	rResurrect, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + paneLegacy, EventKey: "ev-leg-pre",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 5000,
		Delivery: InboxDelivery{
			Server: srv, Pane: paneLegacy, TurnMark: "tm:1", AgentSession: "", InstanceID: "inst-leg",
			OutcomeKind: InboxOutcomeDone, CreatedAt: base + 2000,
		},
	})
	if err != nil || rResurrect.Created || !rResurrect.SuppressedByWatermark {
		t.Fatalf("cleaned-up ev-leg-pre must not resurrect, got %+v err=%v", rResurrect, err)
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

func TestInboxV3SeenAutoArchiveAndPreservationRules(t *testing.T) {
	st, uid, hostID := openInboxV3TestStore(t)
	ctx := context.Background()
	const srv = "herdr:/run/herdr/seen-arch.sock:default"
	base := int64(1798900000000)

	seed := func(ev, pane, mark, outcome string, ts int64) int64 {
		t.Helper()
		r, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
			HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: ev,
			Status: outcome, AllowBaselineCreate: true, NowMs: ts,
			Delivery: InboxDelivery{
				Server: srv, Pane: pane, TurnMark: mark, AgentSession: "sess-" + pane,
				Title: "Task " + pane, OutcomeKind: outcome, CreatedAt: ts,
			},
		})
		if err != nil || !r.Created {
			t.Fatalf("seed %s: %+v %v", ev, r, err)
		}
		return r.ID
	}

	// 1. Exact turnMark on unread pending 'done' -> auto-archives to state='done'.
	idDone := seed("ev-sa-1", "w1:p1", "tm1:1", InboxOutcomeDone, base+1000)
	if n, err := st.MarkInboxDeliveryReadByTurn(ctx, uid, hostID, srv, "w1:p1", "tm1:1", "sess-w1:p1", "", false, true, base+2000); err != nil || n != 1 {
		t.Fatalf("exact /seen done: n=%d err=%v", n, err)
	}
	byID, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{idDone})
	if g := byID[idDone]; g.State != InboxDeliveryStateDone || g.DoneAt != base+2000 || g.ReadAt != base+2000 {
		t.Fatalf("expected auto-archived done row, got %+v", g)
	}

	// 2. Already-previewed (read_at > 0) pending 'done' + exact turnMark -> archives and preserves original read_at!
	idPrev := seed("ev-sa-2", "w1:p2", "tm1:2", InboxOutcomeDone, base+1000)
	if _, err := st.UpdateUserInboxDeliveries(ctx, uid, "mark_read",
		[]InboxDeliveryUpdateItem{{ID: idPrev, ExpectedVersion: 1}}, 0, base+1500); err != nil {
		t.Fatal(err)
	}
	if n, err := st.MarkInboxDeliveryReadByTurn(ctx, uid, hostID, srv, "w1:p2", "tm1:2", "sess-w1:p2", "", false, true, base+2500); err != nil || n != 1 {
		t.Fatalf("previewed /seen done: n=%d err=%v", n, err)
	}
	byID, _ = st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{idPrev})
	if g := byID[idPrev]; g.State != InboxDeliveryStateDone || g.ReadAt != base+1500 || g.DoneAt != base+2500 {
		t.Fatalf("expected previewed pending 'done' archived preserving read_at=%d, got %+v", base+1500, g)
	}

	// 3. failed / rate_limit / abnormal_exit stay pending (with read_at > 0) after exact /seen!
	idFail := seed("ev-sa-3", "w1:p3", "tm1:3", InboxOutcomeFailed, base+1000)
	idRL := seed("ev-sa-4", "w1:p4", "tm1:4", InboxOutcomeRateLimit, base+1000)
	idCrash := seed("exit:inst-c9", "w1:p5", "exit:inst-c9", InboxOutcomeAbnormalExit, base+1000)
	if _, err := st.MarkInboxDeliveryReadByTurn(ctx, uid, hostID, srv, "w1:p3", "tm1:3", "sess-w1:p3", "", false, true, base+3000); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkInboxDeliveryReadByTurn(ctx, uid, hostID, srv, "w1:p4", "tm1:4", "sess-w1:p4", "", false, true, base+3000); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkInboxDeliveryReadByTurn(ctx, uid, hostID, srv, "w1:p5", "", "sess-w1:p5", "inst-c9", true, true, base+3000); err != nil {
		t.Fatal(err)
	}
	byID, _ = st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{idFail, idRL, idCrash})
	for _, id := range []int64{idFail, idRL, idCrash} {
		if g := byID[id]; g.State != InboxDeliveryStatePending || g.ReadAt <= 0 || g.DoneAt != 0 {
			t.Fatalf("failure/crash row %d must remain pending with read_at > 0, got %+v", id, g)
		}
	}

	// 4. Snoozed 'done' row is NEVER archived by exact /seen!
	idSnz := seed("ev-sa-6", "w1:p6", "tm1:6", InboxOutcomeDone, base+1000)
	if _, err := st.UpdateUserInboxDeliveries(ctx, uid, "snooze",
		[]InboxDeliveryUpdateItem{{ID: idSnz, ExpectedVersion: 1}}, base+3600_000, base+1200); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkInboxDeliveryReadByTurn(ctx, uid, hostID, srv, "w1:p6", "tm1:6", "sess-w1:p6", "", false, true, base+3000); err != nil {
		t.Fatal(err)
	}
	byID, _ = st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{idSnz})
	if g := byID[idSnz]; g.State != InboxDeliveryStateSnoozed || g.ReadAt != base+3000 || g.DoneAt != 0 {
		t.Fatalf("snoozed row must NOT be archived by /seen, got %+v", g)
	}

	// 5. Empty turnMark fallback NEVER archives pending 'done' (only sets read_at).
	idEmpty := seed("ev-sa-7", "w1:p7", "tm1:7", InboxOutcomeDone, base+1000)
	if n, err := st.MarkInboxDeliveryReadByTurn(ctx, uid, hostID, srv, "w1:p7", "", "sess-w1:p7", "", false, false, base+3000); err != nil || n != 1 {
		t.Fatalf("empty turnMark /seen: n=%d err=%v", n, err)
	}
	byID, _ = st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{idEmpty})
	if g := byID[idEmpty]; g.State != InboxDeliveryStatePending || g.ReadAt != base+3000 || g.DoneAt != 0 {
		t.Fatalf("empty turnMark fallback must only set read_at and never archive, got %+v", g)
	}

	// 6. Synthesized watermark mark (allowAutoArchive=false) NEVER archives pending 'done'.
	idSynth := seed("ev-sa-8", "w1:p8", "seq:4", InboxOutcomeDone, base+1000)
	if n, err := st.MarkInboxDeliveryReadByTurn(ctx, uid, hostID, srv, "w1:p8", "seq:4", "sess-w1:p8", "", false, false, base+3000); err != nil || n != 1 {
		t.Fatalf("synthesized seq /seen: n=%d err=%v", n, err)
	}
	byID, _ = st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{idSynth})
	if g := byID[idSynth]; g.State != InboxDeliveryStatePending || g.ReadAt != base+3000 || g.DoneAt != 0 {
		t.Fatalf("allowAutoArchive=false with seq:4 must only set read_at and keep state='pending', got %+v", g)
	}
}

func TestInboxV3ReopenAutoArchivedDoneOnLateFailure(t *testing.T) {
	st, uid, hostID := openInboxV3TestStore(t)
	ctx := context.Background()
	const srv = "herdr:/run/herdr/reopen.sock:default"
	const pane = "w1:p1"
	base := int64(1798900000000)

	r1, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-reopen-1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:r1", AgentSession: "sess-reopen",
			Title: "Reopen Task", Summary: "Initial done", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000,
		},
	})
	if err != nil || !r1.Created {
		t.Fatalf("seed r1: %+v %v", r1, err)
	}
	// Auto-archive via Chat Workbench /seen.
	if n, err := st.MarkInboxDeliveryReadByTurn(ctx, uid, hostID, srv, pane, "tm1:r1", "sess-reopen", "", false, true, base+1500); err != nil || n != 1 {
		t.Fatalf("auto-archive: n=%d err=%v", n, err)
	}
	// Late-detected rate_limit on exact same event_key MUST reopen to pending with read_at=0, done_at=0!
	rUp, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-reopen-1",
		Status: "failed", AllowBaselineCreate: true, NowMs: base + 2000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:r1", AgentSession: "sess-reopen",
			Title: "Reopen Task", Summary: "429 quota exceeded", OutcomeKind: InboxOutcomeRateLimit, CreatedAt: base + 2000,
		},
	})
	if err != nil || rUp.Created || !rUp.Enriched || !rUp.WokeSnoozed || rUp.ID != r1.ID {
		t.Fatalf("expected late failure to reopen archived done row, got %+v err=%v", rUp, err)
	}
	byID, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{r1.ID})
	if g := byID[r1.ID]; g.State != InboxDeliveryStatePending || g.DoneAt != 0 || g.ReadAt != 0 || g.OutcomeKind != InboxOutcomeRateLimit || g.Version != 3 {
		t.Fatalf("expected reopened unread pending rate_limit row, got %+v", g)
	}
}

func TestInboxV3AgyInstEmptyDriftGuardAndCorrection(t *testing.T) {
	// 1. mergeNonDestructiveDelivery: inst != "" upgrades inst == "" and updates AgentSession.
	cur := InboxDelivery{InstanceID: "", AgentSession: "subagent-wrong", AgentKind: "agy"}
	merged, changed := mergeNonDestructiveDelivery(cur, InboxDelivery{InstanceID: "inst-auth", AgentSession: "parent-real", AgentKind: "agy"})
	if !changed || merged.InstanceID != "inst-auth" || merged.AgentSession != "parent-real" {
		t.Fatalf("expected inst!='' to upgrade both InstanceID and AgentSession, got changed=%v %+v", changed, merged)
	}

	st, uid, hostID := openInboxV3TestStore(t)
	ctx := context.Background()
	const srv = "herdr:/run/herdr/agy-drift.sock:default"
	const pane = "w1:p1"
	base := int64(1798900000000)

	// 2. Authoritative AGY row exists -> low-confidence inst='' AGY done drift row is suppressed without poisoning events.
	rAuth, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-agy-auth-1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:a1", AgentSession: "sess-parent", InstanceID: "inst-agy-1",
			AgentKind: "agy", Title: "Parent Task", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000,
		},
	})
	if err != nil || !rAuth.Created {
		t.Fatalf("seed auth agy: %+v %v", rAuth, err)
	}
	rDrift, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane, EventKey: "ev-agy-drift-1",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1500,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane, TurnMark: "tm1:d1", AgentSession: "sess-subagent", InstanceID: "",
			AgentKind: "agy", Title: "Drifted", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1500,
		},
	})
	if err != nil || rDrift.Created || !rDrift.SuppressedByWatermark {
		t.Fatalf("low-confidence inst='' AGY drift must be suppressed, got %+v err=%v", rDrift, err)
	}
	// Verify inbox_delivery_events was NOT poisoned by ev-agy-drift-1.
	var evCnt int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_delivery_events WHERE event_key = 'ev-agy-drift-1'`).Scan(&evCnt); err != nil {
		t.Fatal(err)
	}
	if evCnt != 0 {
		t.Fatalf("suppressed inst='' drift must not poison inbox_delivery_events, found %d", evCnt)
	}

	// 3. Reverse order on pane w1:p2: legacy inst='' AGY pending 'done' drift row + snoozed + failed + claude inst=''
	//    coexist -> authoritative AGY (inst != '') archives ONLY the pending 'done' AGY inst='' drift row!
	const pane2 = "w1:p2"
	rLegacyDrift, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane2, EventKey: "ev-p2-drift",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane2, TurnMark: "tm2:1", AgentSession: "sess-drift", InstanceID: "",
			AgentKind: "agy", Title: "Legacy Drift", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1000,
		},
	})
	if err != nil || !rLegacyDrift.Created {
		t.Fatalf("seed legacy drift: %+v %v", rLegacyDrift, err)
	}
	rSnzDrift, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane2, EventKey: "ev-p2-snz",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1100,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane2, TurnMark: "tm2:2", AgentSession: "sess-snz", InstanceID: "",
			AgentKind: "agy", Title: "Snoozed AGY", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1100,
		},
	})
	if err != nil || !rSnzDrift.Created {
		t.Fatalf("seed snz drift: %+v %v", rSnzDrift, err)
	}
	if _, err := st.UpdateUserInboxDeliveries(ctx, uid, "snooze",
		[]InboxDeliveryUpdateItem{{ID: rSnzDrift.ID, ExpectedVersion: 1}}, base+3600_000, base+1150); err != nil {
		t.Fatal(err)
	}
	rFailDrift, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane2, EventKey: "ev-p2-fail",
		Status: "failed", AllowBaselineCreate: true, NowMs: base + 1200,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane2, TurnMark: "tm2:3", AgentSession: "sess-fail", InstanceID: "",
			AgentKind: "agy", Title: "Failed AGY", OutcomeKind: InboxOutcomeFailed, CreatedAt: base + 1200,
		},
	})
	if err != nil || !rFailDrift.Created {
		t.Fatalf("seed fail drift: %+v %v", rFailDrift, err)
	}
	rClaude, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane2, EventKey: "ev-p2-claude",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 1300,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane2, TurnMark: "tm2:4", AgentSession: "sess-claude", InstanceID: "",
			AgentKind: "claude", Title: "Claude Row", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 1300,
		},
	})
	if err != nil || !rClaude.Created {
		t.Fatalf("seed claude row: %+v %v", rClaude, err)
	}

	// Authoritative AGY arrival with inst != '':
	rAuth2, err := st.RecordInboxDelivery(ctx, uid, InboxDeliveryRecordInput{
		HostID: hostID, ScopeKey: srv + "\x00" + pane2, EventKey: "ev-p2-auth",
		Status: "done", AllowBaselineCreate: true, NowMs: base + 2000,
		Delivery: InboxDelivery{
			Server: srv, Pane: pane2, TurnMark: "tm2:5", AgentSession: "sess-real-p2", InstanceID: "inst-agy-2",
			AgentKind: "agy", Title: "Real AGY", OutcomeKind: InboxOutcomeDone, CreatedAt: base + 2000,
		},
	})
	if err != nil || !rAuth2.Created {
		t.Fatalf("seed auth2: %+v %v", rAuth2, err)
	}

	byID, _ := st.GetUserInboxDeliveriesByIDs(ctx, uid, []int64{rLegacyDrift.ID, rSnzDrift.ID, rFailDrift.ID, rClaude.ID, rAuth2.ID})
	if byID[rLegacyDrift.ID].State != InboxDeliveryStateDone {
		t.Fatalf("legacy inst='' AGY pending 'done' drift row should be archived, got %+v", byID[rLegacyDrift.ID])
	}
	if byID[rSnzDrift.ID].State != InboxDeliveryStateSnoozed {
		t.Fatalf("snoozed AGY row must NOT be archived, got %+v", byID[rSnzDrift.ID])
	}
	if byID[rFailDrift.ID].State != InboxDeliveryStatePending {
		t.Fatalf("failed AGY row must NOT be archived, got %+v", byID[rFailDrift.ID])
	}
	if byID[rClaude.ID].State != InboxDeliveryStatePending {
		t.Fatalf("non-agy claude row must NOT be archived, got %+v", byID[rClaude.ID])
	}
	if byID[rAuth2.ID].State != InboxDeliveryStatePending {
		t.Fatalf("new authoritative AGY row must be pending, got %+v", byID[rAuth2.ID])
	}
}

func TestInboxV3Migration0072AgyDriftAndViewedDone(t *testing.T) {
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
		if name >= "migrations/0072_" {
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

	const srv = "herdr:/run/herdr/m72.sock:default"
	if _, err := raw.ExecContext(ctx,
		`INSERT INTO inbox_deliveries (id, owner_id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id, agent_kind, title, outcome_kind, created_at, read_at, state, snoozed_until, done_at, version)
		 VALUES
		   -- Pane p1: authoritative AGY row (unread) + AGY inst='' drift row (unread) -> drift row archived, auth survives!
		   (1, 1, 10, 'ev-m72-auth',       ?, 'p1', 'tm:1', 's-auth',  'inst-1', 'agy',    'Auth AGY',     'done',          10000, 0,     'pending', 0,             0, 1),
		   (2, 1, 10, 'ev-m72-drift',      ?, 'p1', 'tm:2', 's-drift', '',       'agy',    'Drift AGY',    'done',          11000, 0,     'pending', 0,             0, 1),
		   -- Pane p2: AGY inst='' unread WITHOUT any auth row -> survives!
		   (3, 1, 10, 'ev-m72-solo-agy',   ?, 'p2', 'tm:3', 's-solo',  '',       'agy',    'Solo AGY',     'done',          12000, 0,     'pending', 0,             0, 1),
		   -- Pane p3: already-read pending 'done' -> archived (done_at = read_at)!
		   (4, 1, 10, 'ev-m72-read-done',  ?, 'p3', 'tm:4', 's-read',  'inst-3', 'claude', 'Read Done',    'done',          13000, 13500, 'pending', 0,             0, 1),
		   -- Pane p4: snoozed 'done' with read_at > 0 -> survives!
		   (5, 1, 10, 'ev-m72-snz-read',   ?, 'p4', 'tm:5', 's-snz',   'inst-4', 'agy',    'Snoozed Read', 'done',          14000, 14500, 'snoozed', 9999999999999, 0, 1),
		   -- Pane p5: read failed / rate_limit / abnormal_exit -> all survive!
		   (6, 1, 10, 'ev-m72-read-fail',  ?, 'p5', 'tm:6', 's-fail',  'inst-5', 'agy',    'Read Fail',    'failed',        15000, 15500, 'pending', 0,             0, 1),
		   (7, 1, 10, 'ev-m72-read-rl',    ?, 'p5', 'tm:7', 's-rl',    'inst-6', 'agy',    'Read RL',      'rate_limit',    16000, 16500, 'pending', 0,             0, 1),
		   (8, 1, 10, 'exit:inst-7',       ?, 'p5', 'exit:inst-7', 's-cr', 'inst-7', 'agy','Read Crash',   'abnormal_exit', 17000, 17500, 'pending', 0,             0, 1),
		   -- Pane p1: claude inst='' unread on same pane -> survives!
		   (9, 1, 10, 'ev-m72-claude',     ?, 'p1', 'tm:9', 's-cl',    '',       'claude', 'Claude Empty', 'done',          18000, 0,     'pending', 0,             0, 1)`,
		srv, srv, srv, srv, srv, srv, srv, srv, srv,
	); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(dataDir)
	if err != nil {
		t.Fatalf("Store.Open with 0072 failed: %v", err)
	}
	defer st.Close()

	byID, err := st.GetUserInboxDeliveriesByIDs(ctx, 1, []int64{1, 2, 3, 4, 5, 6, 7, 8, 9})
	if err != nil {
		t.Fatal(err)
	}
	if len(byID) != 9 {
		t.Fatalf("migration 0072 must be non-destructive (0 deletes), got %d rows", len(byID))
	}
	if byID[2].State != InboxDeliveryStateDone || byID[2].DoneAt != 11000 || byID[2].ReadAt != 11000 || byID[2].Version != 2 {
		t.Fatalf("id=2 AGY inst='' drift row must be archived by 0072, got %+v", byID[2])
	}
	if byID[4].State != InboxDeliveryStateDone || byID[4].DoneAt != 13500 || byID[4].Version != 2 {
		t.Fatalf("id=4 read pending 'done' row must be archived by 0072, got %+v", byID[4])
	}
	for _, keepPending := range []int64{1, 3, 6, 7, 8, 9} {
		if byID[keepPending].State != InboxDeliveryStatePending {
			t.Fatalf("id=%d must remain pending after 0072, got %+v", keepPending, byID[keepPending])
		}
	}
	if byID[5].State != InboxDeliveryStateSnoozed {
		t.Fatalf("id=5 snoozed row must remain snoozed after 0072, got %+v", byID[5])
	}
}

func TestInboxV3Migration0073HistoricalAgyDriftAndContinueCleanup(t *testing.T) {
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
		if name >= "migrations/0073_" {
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

	const srv = "herdr:/run/herdr/m73.sock:default"
	// Seed post-0072 host state (mirroring .230 w62:p1 id=331 & id=430):
	// - id=331: AGY inst='' pending 'done' drift row (created_at=10000)
	// - id=430: authoritative AGY inst='inst_6983' ALREADY archived state='done' (created_at=15000 >= 10000)
	// - id=500: AGY inst='' pending 'done' (created_at=20000) on pane p2 whose only auth row is OLDER done (created_at=5000 < 20000) -> MUST survive 0073!
	if _, err := raw.ExecContext(ctx,
		`INSERT INTO inbox_deliveries (id, owner_id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id, agent_kind, title, outcome_kind, created_at, read_at, state, snoozed_until, done_at, version)
		 VALUES
		   (331, 1, 10, 'ev-m73-331', ?, 'w62:p1', 'tm:331', 's-drift', '',          'agy', 'ai-rrlgi', 'done', 10000, 0,     'pending', 0, 0,     1),
		   (430, 1, 10, 'ev-m73-430', ?, 'w62:p1', 'tm:430', 's-auth',  'inst_6983', 'agy', 'Real AGY', 'done', 15000, 15500, 'done',    0, 15500, 2),
		   (500, 1, 10, 'ev-m73-500', ?, 'w63:p1', 'tm:500', 's-new',   '',          'agy', 'Newer',    'done', 20000, 0,     'pending', 0, 0,     1),
		   (501, 1, 10, 'ev-m73-501', ?, 'w63:p1', 'tm:501', 's-old',   'inst_old',  'agy', 'Older',    'done',  5000,  5500, 'done',    0,  5500, 2)`,
		srv, srv, srv, srv,
	); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(dataDir)
	if err != nil {
		t.Fatalf("Store.Open with 0073 failed: %v", err)
	}
	defer st.Close()

	byID, err := st.GetUserInboxDeliveriesByIDs(ctx, 1, []int64{331, 430, 500, 501})
	if err != nil {
		t.Fatal(err)
	}
	if byID[331].State != InboxDeliveryStateDone || byID[331].DoneAt != 10000 {
		t.Fatalf("id=331 historical AGY drift row must be archived by 0073, got %+v", byID[331])
	}
	if byID[500].State != InboxDeliveryStatePending {
		t.Fatalf("id=500 newer AGY row after older done auth row must survive 0073, got %+v", byID[500])
	}

	// R2-P1-4: AutoCompletePendingDeliveriesOnContinue MUST NOT archive newer unread
	// distinct-session AGY inst='' row id=500 (created_at=20000 > id=501's 5000) when
	// another session (s-old) continues working (neither with requireRead=true nor false)!
	if n, err := st.AutoCompletePendingDeliveriesOnContinue(ctx, 1, 10, srv, "w63:p1", "s-old", true, 25000, 25000); err != nil || n != 0 {
		t.Fatalf("R2-P1-4: requireRead=true must not archive newer unread distinct-session id=500, got n=%d err=%v", n, err)
	}
	if n, err := st.AutoCompletePendingDeliveriesOnContinue(ctx, 1, 10, srv, "w63:p1", "s-old", false, 25000, 25000); err != nil || n != 0 {
		t.Fatalf("R2-P1-4: requireRead=false must not archive newer distinct-session id=500 based on older done id=501, got n=%d err=%v", n, err)
	}
	byID500, _ := st.GetUserInboxDeliveriesByIDs(ctx, 1, []int64{500})
	if byID500[500].State != InboxDeliveryStatePending {
		t.Fatalf("expected id=500 to stay pending, got %+v", byID500[500])
	}

	// Now seed a genuine older AGY inst='' drift row on w64:p1 (created_at=10000) alongside
	// a newer active/done authoritative AGY row (created_at=15000, agent_session='s-auth64').
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO inbox_deliveries (id, owner_id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id, agent_kind, title, outcome_kind, created_at, read_at, state, snoozed_until, done_at, version)
		 VALUES
		   (600, 1, 10, 'ev-m73-600', ?, 'w64:p1', 'tm:600', 's-drift64', '',           'agy', 'Drift64', 'done', 10000, 0,     'pending', 0, 0,     1),
		   (601, 1, 10, 'ev-m73-601', ?, 'w64:p1', 'tm:601', 's-auth64',  'inst_auth64','agy', 'Auth64',  'done', 15000, 15500, 'done',    0, 15500, 2)`,
		srv, srv,
	); err != nil {
		t.Fatal(err)
	}
	// Unread drift row id=600 MUST NOT be archived when requireRead=true!
	if n, err := st.AutoCompletePendingDeliveriesOnContinue(ctx, 1, 10, srv, "w64:p1", "s-auth64", true, 25000, 25000); err != nil || n != 0 {
		t.Fatalf("R2-P1-4: requireRead=true must not archive unread drift row id=600, got n=%d err=%v", n, err)
	}
	// A different unrelated session continuing on w64:p1 MUST NOT archive id=600!
	if n, err := st.AutoCompletePendingDeliveriesOnContinue(ctx, 1, 10, srv, "w64:p1", "s-other", false, 25000, 25000); err != nil || n != 0 {
		t.Fatalf("R2-P1-4: unrelated session must not archive id=600, got n=%d err=%v", n, err)
	}
	// Direct send (requireRead=false) for s-auth64 DOES archive older drift row id=600!
	if n, err := st.AutoCompletePendingDeliveriesOnContinue(ctx, 1, 10, srv, "w64:p1", "s-auth64", false, 25000, 25000); err != nil || n != 1 {
		t.Fatalf("direct send for s-auth64 should archive older drift row id=600 (n=1), got n=%d err=%v", n, err)
	}
	byID600, _ := st.GetUserInboxDeliveriesByIDs(ctx, 1, []int64{600})
	if byID600[600].State != InboxDeliveryStateDone {
		t.Fatalf("expected id=600 archived on direct continue for s-auth64, got %+v", byID600[600])
	}
}
