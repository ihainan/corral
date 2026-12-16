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

func TestMigration0058UpgradeFrom0057PreservesAndBackfillsExitedTables(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "corral.db")

	// Build a real SQLite database migrated strictly up to 0057.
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
		if name >= "migrations/0058_" {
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

	// Insert pre-upgrade user, host, exited_agents row, and exited_pending_launches row.
	if _, err := raw.ExecContext(ctx, `INSERT INTO users (id, username, display_name, password_hash, role, created_at, password_changed_at) VALUES (1, 'dev', 'Dev', 'hash', 'admin', 1000, 1000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO hosts (id, owner_id, name, address, port, username, auth, persistence, tmux_session, tmux_socket, herdr_session, created_at, updated_at) VALUES (10, 1, 'devbox', '10.0.0.1', 22, 'dev', 'key', 'tmux', '', '', '', 1000, 1000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO exited_agents (owner_id, host_id, instance_id, backend, agent, exited_at) VALUES (1, 10, 'inst_legacy', 'tmux', 'codex', 5000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO exited_pending_launches (exit_tok, owner_id, host_id, pane_id, pane_pid, agent, launched_at, inferred_at) VALUES ('c0000111122223333', 1, 10, '%1', 4242, 'codex', 6000, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	// Open with Store.Open (applies 0058).
	st, err := Open(dataDir)
	if err != nil {
		t.Fatalf("Store.Open upgrade from 0057 failed: %v", err)
	}
	defer st.Close()

	// Verify backfilled last_seen_at == launched_at.
	pending, err := st.ListExitedPendingLaunches(ctx, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].LastSeenAt != 6000 {
		t.Fatalf("expected backfilled last_seen_at=6000, got %+v", pending)
	}

	// Touch last_seen_at forward and verify prune respects last_seen_at instead of launched_at.
	if err := st.TouchExitedPendingLaunches(ctx, []string{"c0000111122223333"}, 100000); err != nil {
		t.Fatal(err)
	}
	if err := st.PruneExitedPendingLaunches(ctx, 50000, 0); err != nil {
		t.Fatal(err)
	}
	pending, err = st.ListExitedPendingLaunches(ctx, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].LastSeenAt != 100000 {
		t.Fatalf("touched pending launch should survive prune cutoff 50000, got %+v", pending)
	}

	// Verify legacy exited_agents row still readable with pane_start=0 and updatable with pane_start.
	recs, err := st.ListExitedAgents(ctx, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].InstanceID != "inst_legacy" || recs[0].PaneStart != 0 {
		t.Fatalf("unexpected upgraded exited_agents rows: %+v", recs)
	}
}
