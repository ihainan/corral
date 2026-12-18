package store

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// Promoted from Phase 1 repro #13 (runs unconditionally in CI now).
// Approval receipts DB unique index must include agent_session so two distinct
// agent sessions running sequentially in the same (session_id, pane) do not
// collide when an instance_id is reused. Also verifies InstanceID is preserved
// verbatim without TrimSpace.
func TestScreenMatchRepro_ApprovalReceiptUniqueKeyMissingAgentSession(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	alice, err := st.CreateUser(ctx, "alice", "Alice", "hash-alice", RoleMember)
	if err != nil {
		t.Fatalf("CreateUser alice: %v", err)
	}
	host, err := st.CreateHost(ctx, &Host{
		OwnerID:  alice.ID,
		Name:     "devbox",
		Address:  "127.0.0.1",
		Port:     22,
		Username: "dev",
		Auth:     AuthPassword,
	})
	if err != nil {
		t.Fatalf("CreateHost: %v", err)
	}

	now := time.Now()
	_, ins1, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-sample-1",
		OwnerID:        alice.ID,
		HostID:         host.ID,
		Pane:           "w1:p1",
		AgentSession:   "agent-session-alpha",
		InstanceID:     "call_reused_1",
		ToolName:       "Bash",
		Command:        "ls /home/dev/sample-project",
		ChoiceKey:      "1",
		ChoiceLabel:    "Allowed",
		UserID:         alice.ID,
		Username:       alice.Username,
		CreatedAt:      now.Add(-5 * time.Second).UnixMilli(),
		EvidenceSource: ReceiptEvidenceLogResult,
		Verdict:        ReceiptVerdictAllowed,
		ActorSource:    ReceiptActorWebKey,
	})
	if err != nil || !ins1 {
		t.Fatalf("first CreateApprovalReceipt failed: ins=%v err=%v", ins1, err)
	}

	saved2, ins2, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-sample-1",
		OwnerID:        alice.ID,
		HostID:         host.ID,
		Pane:           "w1:p1",
		AgentSession:   "agent-session-beta",
		InstanceID:     "call_reused_1",
		ToolName:       "Bash",
		Command:        "pwd",
		ChoiceKey:      "2",
		ChoiceLabel:    "Denied",
		UserID:         alice.ID,
		Username:       alice.Username,
		CreatedAt:      now.UnixMilli(),
		EvidenceSource: ReceiptEvidenceLogResult,
		Verdict:        ReceiptVerdictDenied,
		ActorSource:    ReceiptActorWebKey,
	})
	if err != nil {
		t.Fatalf("second CreateApprovalReceipt err: %v", err)
	}
	if !ins2 || saved2.AgentSession != "agent-session-beta" {
		t.Fatalf("expected distinct agent_session receipt to insert independently, got inserted=%v saved.AgentSession=%q", ins2, saved2.AgentSession)
	}

	// Same (session_id, pane, agent_session, instance_id) must still deduplicate.
	dup, insDup, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-sample-1",
		OwnerID:        alice.ID,
		HostID:         host.ID,
		Pane:           "w1:p1",
		AgentSession:   "agent-session-beta",
		InstanceID:     "call_reused_1",
		ChoiceLabel:    "Allowed",
		UserID:         alice.ID,
		Username:       alice.Username,
		CreatedAt:      now.Add(time.Second).UnixMilli(),
		EvidenceSource: ReceiptEvidenceLogResult,
		Verdict:        ReceiptVerdictAllowed,
		ActorSource:    ReceiptActorWebKey,
	})
	if err != nil || insDup || dup.ID != saved2.ID {
		t.Fatalf("same (session,pane,agent_session,instance_id) must deduplicate to id=%d, got ins=%v id=%d err=%v", saved2.ID, insDup, dup.ID, err)
	}

	// InstanceID must be stored verbatim without TrimSpace.
	savedPadded, insPadded, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-sample-1",
		OwnerID:        alice.ID,
		HostID:         host.ID,
		Pane:           "w1:p1",
		AgentSession:   "agent-session-beta",
		InstanceID:     " call_reused_1 ",
		ChoiceLabel:    "Allowed",
		UserID:         alice.ID,
		Username:       alice.Username,
		CreatedAt:      now.Add(2 * time.Second).UnixMilli(),
		EvidenceSource: ReceiptEvidenceLogResult,
		Verdict:        ReceiptVerdictAllowed,
		ActorSource:    ReceiptActorWebKey,
	})
	if err != nil || !insPadded || savedPadded.InstanceID != " call_reused_1 " {
		t.Fatalf("expected padded instance_id to remain verbatim and distinct, got ins=%v id=%q err=%v", insPadded, savedPadded.InstanceID, err)
	}
}

// Migration 0059 upgrade test: constructs a pre-0059 SQLite database containing
// legacy approval_receipts rows (both with agent_session and with empty
// agent_session), upgrades via Store.Open, re-opens (applying migrations twice),
// verifies no unique-index conflicts, confirms legacy rows default to
// evidence_source='legacy' and are hidden from ListApprovalReceipts, and
// confirms new v2 rows isolate by agent_session and coexist cleanly.
func TestMigration0059ApprovalReceiptsV2UpgradeAndIdempotency(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "corral.db")

	// 1. Seed a pre-0059 database by applying every migration strictly before 0059.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		t.Fatalf("glob migrations: %v", err)
	}
	sort.Strings(names)
	now := time.Now()
	for _, name := range names {
		if name >= "migrations/0059_" {
			continue
		}
		body, err := migrationFS.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, stmt := range splitSQL(string(body)) {
			if _, err := rawDB.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("apply pre-0059 %s: %v", name, err)
			}
		}
		if _, err := rawDB.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)`, name, now.Unix()); err != nil {
			t.Fatalf("record %s: %v", name, err)
		}
	}

	// Insert pre-0059 legacy rows: one with agent_session, one with empty agent_session,
	// and TWO duplicate rows with empty instance_id (valid under 0053 partial unique index).
	legacyTime := now.Add(-1 * time.Hour).UnixMilli()
	oldLegacyTime := now.Add(-15 * 24 * time.Hour).UnixMilli()
	for _, q := range []struct {
		sess, pane, agentSess, inst, choice string
		ts                                  int64
	}{
		{"sess-upgrade", "w1:p1", "agent-sid-1", "toolu_legacy_1", "Yes", legacyTime},
		{"sess-upgrade", "w1:p1", "", "toolu_legacy_untagged", "Yes", legacyTime + 1},
		{"sess-upgrade", "w1:p1", "agent-sid-1", "", "Yes", oldLegacyTime},
		{"sess-upgrade", "w1:p1", "agent-sid-1", "", "Yes", legacyTime + 2},
	} {
		if _, err := rawDB.ExecContext(ctx,
			`INSERT INTO approval_receipts (
				session_id, owner_id, host_id, pane, agent_session, instance_id,
				tool_name, command, choice_key, choice_label, user_id, username, created_at
			) VALUES (?, 1, 1, ?, ?, ?, 'Bash', 'ls', '1', ?, 1, 'alice', ?)`,
			q.sess, q.pane, q.agentSess, q.inst, q.choice, q.ts,
		); err != nil {
			t.Fatalf("seed pre-0059 row %q: %v", q.inst, err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close rawDB: %v", err)
	}

	// 2. First Open upgrades DB with 0059 without unique-index conflicts.
	st1, err := Open(dir)
	if err != nil {
		t.Fatalf("first Open (upgrade to 0059): %v", err)
	}
	if err := st1.Close(); err != nil {
		t.Fatalf("close st1: %v", err)
	}

	// 3. Second Open runs migrate again (idempotency check).
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("second Open (re-run migrations): %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })

	// 4. Verify all pre-existing rows received evidence_source='legacy'.
	var legacyCount int
	if err := st2.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_receipts WHERE evidence_source = 'legacy'`).Scan(&legacyCount); err != nil {
		t.Fatalf("count legacy rows: %v", err)
	}
	if legacyCount != 4 {
		t.Fatalf("expected 4 legacy rows after 0059 upgrade, got %d", legacyCount)
	}

	// 5. ListApprovalReceipts must hide all legacy rows.
	got, err := st2.ListApprovalReceipts(ctx, "sess-upgrade", "w1:p1", "agent-sid-1", 30)
	if err != nil {
		t.Fatalf("ListApprovalReceipts after upgrade: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 visible receipts (legacy rows must be hidden), got %+v", got)
	}

	// 6. New v2 receipts for a second agent_session reusing toolu_legacy_1 must succeed
	// without colliding with the legacy row from agent-sid-1.
	savedNew, insNew, err := st2.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-upgrade",
		OwnerID:        1,
		HostID:         1,
		Pane:           "w1:p1",
		AgentSession:   "agent-sid-2",
		InstanceID:     "toolu_legacy_1",
		ToolName:       "Bash",
		Command:        "ls /home/dev/sample-project",
		ChoiceKey:      "1",
		ChoiceLabel:    "Allowed",
		UserID:         1,
		Username:       "alice",
		CreatedAt:      now.UnixMilli(),
		EvidenceSource: ReceiptEvidenceLogResult,
		Verdict:        ReceiptVerdictAllowed,
		ActorSource:    ReceiptActorWebKey,
	})
	if err != nil || !insNew {
		t.Fatalf("insert v2 receipt on new agent_session reusing legacy instance_id: ins=%v err=%v", insNew, err)
	}
	got2, err := st2.ListApprovalReceipts(ctx, "sess-upgrade", "w1:p1", "agent-sid-2", 30)
	if err != nil {
		t.Fatalf("ListApprovalReceipts agent-sid-2: %v", err)
	}
	if len(got2) != 1 || got2[0].ID != savedNew.ID || got2[0].EvidenceSource != ReceiptEvidenceLogResult || got2[0].Verdict != ReceiptVerdictAllowed || got2[0].ActorSource != ReceiptActorWebKey {
		t.Fatalf("unexpected v2 receipt list: %+v", got2)
	}

	// 7. 14-day retention prune still cleans up expired legacy rows.
	pruned, err := st2.PruneApprovalReceipts(ctx, now, 14*24*time.Hour)
	if err != nil || pruned != 1 {
		t.Fatalf("PruneApprovalReceipts = (%d, %v), want (1, nil)", pruned, err)
	}
}
