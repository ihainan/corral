package store

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestSystemSettingsCRUDAndUserDelete(t *testing.T) {
	ctx := context.Background()
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	admin, err := st.CreateUser(ctx, "admin", "Admin", "hash", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	uid := admin.ID

	if err := st.SetSystemSettings(ctx, map[string]string{
		"upload_max_mb": "250",
		"recording":     "true",
	}, &uid); err != nil {
		t.Fatalf("SetSystemSettings: %v", err)
	}

	row, err := st.GetSystemSetting(ctx, "upload_max_mb")
	if err != nil {
		t.Fatalf("GetSystemSetting: %v", err)
	}
	if row.Value != "250" || row.UpdatedBy == nil || *row.UpdatedBy != uid || row.UpdatedByUsername != "admin" {
		t.Fatalf("unexpected row: %+v", row)
	}

	list, err := st.ListSystemSettings(ctx)
	if err != nil {
		t.Fatalf("ListSystemSettings: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(list))
	}

	// Deleting the user must not fail (FK is ON DELETE SET NULL).
	if err := st.SetDisabled(ctx, uid, true); err != nil {
		t.Fatal(err)
	}
	otherAdmin, err := st.CreateUser(ctx, "admin2", "Admin 2", "hash", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DeleteUserGuarded(ctx, uid, otherAdmin.ID); err != nil {
		t.Fatalf("DeleteUserGuarded: %v", err)
	}
	rowAfter, err := st.GetSystemSetting(ctx, "upload_max_mb")
	if err != nil {
		t.Fatalf("GetSystemSetting after user delete: %v", err)
	}
	if rowAfter.UpdatedBy != nil {
		t.Fatalf("expected UpdatedBy to become nil after user deletion, got %v", *rowAfter.UpdatedBy)
	}

	deleted, err := st.DeleteSystemSetting(ctx, "upload_max_mb")
	if err != nil || !deleted {
		t.Fatalf("DeleteSystemSetting existing: deleted=%v err=%v", deleted, err)
	}
	deletedAgain, err := st.DeleteSystemSetting(ctx, "upload_max_mb")
	if err != nil || deletedAgain {
		t.Fatalf("DeleteSystemSetting missing: deleted=%v err=%v", deletedAgain, err)
	}
}

// TestMigration0037OnExistingDatabase simulates upgrading an existing database
// that was already at migration 0036 (with a legacy app_settings corrald_policy
// row) and verifies 0037 applies cleanly and migrates corrald_policy.
func TestMigration0037OnExistingDatabase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "corral.db")
	dsn := "file:" + dbPath + "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"

	rawDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	rawDB.SetMaxOpenConns(1)
	if _, err := rawDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	sort.Strings(names)
	appliedBefore := 0
	for _, name := range names {
		if strings.Contains(name, "0037_") || strings.Contains(name, "0038_") {
			continue
		}
		body, err := migrationFS.ReadFile(name)
		if err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
		for _, stmt := range splitSQL(string(body)) {
			if _, err := rawDB.ExecContext(ctx, stmt); err != nil {
				rawDB.Close()
				t.Fatalf("pre-0037 migration %s: %v", name, err)
			}
		}
		if _, err := rawDB.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES (?, 1000)`, name); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
		appliedBefore++
	}
	if appliedBefore == 0 {
		rawDB.Close()
		t.Fatal("no pre-0037 migrations found")
	}
	// Seed legacy corrald_policy row as an existing deployment would have.
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO app_settings (key, value) VALUES ('corrald_policy', 'disabled')`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Open with store.Open to run migration 0037 on the existing DB.
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open existing db for migration 0037: %v", err)
	}
	defer st.Close()

	row, err := st.GetSystemSetting(ctx, "corrald_enabled")
	if err != nil {
		t.Fatalf("expected migrated corrald_enabled row: %v", err)
	}
	if row.Value != "false" {
		t.Fatalf("expected corrald_enabled='false', got %q", row.Value)
	}

	// Verify migration 0038 added cookie_expires_at to login_sessions.
	admin, err := st.CreateUser(ctx, "admin", "Admin", "hash", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "tok-hash", admin.ID, "127.0.0.1", "test"); err != nil {
		t.Fatalf("CreateLoginSession after 0038: %v", err)
	}
	if err := st.SetLoginCookieMaxAge(ctx, "tok-hash", 3600); err != nil {
		t.Fatalf("SetLoginCookieMaxAge: %v", err)
	}
	ls, err := st.LoginSessionByHash(ctx, "tok-hash")
	if err != nil {
		t.Fatalf("LoginSessionByHash: %v", err)
	}
	if ls.CookieExpiresAt != ls.CreatedAt+3600 {
		t.Fatalf("expected CookieExpiresAt=%d, got %d", ls.CreatedAt+3600, ls.CookieExpiresAt)
	}
}
