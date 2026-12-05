package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenRefusesNewerSchemaWithoutWriting(t *testing.T) {
	dir := t.TempDir()

	// Create a valid database at the current schema version first, then close it
	// so WAL is checkpointed into corral.db cleanly.
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open initial: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO schema_migrations (name, applied_at) VALUES ('migrations/9999_future_feature.sql', 1700000000)`); err != nil {
		s.Close()
		t.Fatalf("seed future migration: %v", err)
	}
	// Switch back to DELETE journal mode before closing so we can also prove
	// Open does not even flip the DB header to WAL or create -wal/-shm files.
	if _, err := s.db.Exec(`PRAGMA journal_mode=DELETE`); err != nil {
		s.Close()
		t.Fatalf("reset journal mode: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	dbPath := filepath.Join(dir, "corral.db")
	beforeBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db before: %v", err)
	}
	beforeHash := sha256.Sum256(beforeBytes)

	_, err = Open(dir)
	if err == nil {
		t.Fatal("Open succeeded on a database with a newer migration; want error")
	}
	if !errors.Is(err, ErrDatabaseTooNew) {
		t.Fatalf("err = %v, want errors.Is(ErrDatabaseTooNew)", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "9999_future_feature.sql") ||
		!strings.Contains(msg, "newer version of Corral") ||
		!strings.Contains(msg, "upgrade") ||
		!strings.Contains(msg, "backup") {
		t.Fatalf("unexpected downgrade error message: %q", msg)
	}

	// Verify zero bytes were written and no WAL sidecars were created.
	afterBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db after: %v", err)
	}
	afterHash := sha256.Sum256(afterBytes)
	if !bytes.Equal(beforeHash[:], afterHash[:]) {
		t.Fatal("corral.db was modified despite rejecting a newer schema")
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(dbPath + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected sidecar file %s created on rejected open: err=%v", dbPath+suffix, err)
		}
	}
}

func TestOpenRefusesFiveDigitFutureMigration(t *testing.T) {
	// Numeric prefix comparison must treat 10000 as newer than 0040 even though
	// lexicographically "10000" > "0040" and "9999" > "10000" if compared as text.
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "corral.db")
	raw, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO schema_migrations (name, applied_at) VALUES ('migrations/10000_big_jump.sql', 1700000000)`); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	raw.Close()

	_, err = Open(dir)
	if !errors.Is(err, ErrDatabaseTooNew) {
		t.Fatalf("err = %v, want ErrDatabaseTooNew", err)
	}
}

func TestBackupOnlineAndRefusesOverwrite(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// Keep the store open (simulating a running gateway in WAL mode) and write
	// data that may still live in the WAL file.
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	if err := s.SetAppSetting(ctx, "backup_probe", "live-wal-value"); err != nil {
		t.Fatalf("SetAppSetting: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "corral-backup.db")
	size, err := Backup(ctx, dir, dest)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if size <= 0 {
		t.Fatalf("expected positive backup size, got %d", size)
	}

	info, err := os.Stat(dest)
	if err != nil {
		t.Fatalf("stat backup: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("backup file mode = %#o, want 0600", mode)
	}

	// Verify the standalone backup opens cleanly in a fresh directory (no -wal/-shm)
	// and contains the row written while the source store was open.
	restoreDir := t.TempDir()
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if err := os.WriteFile(filepath.Join(restoreDir, "corral.db"), data, 0o600); err != nil {
		t.Fatalf("stage restored db: %v", err)
	}
	restored, err := Open(restoreDir)
	if err != nil {
		t.Fatalf("Open restored backup: %v", err)
	}
	defer restored.Close()

	got, ok, err := restored.AppSetting(ctx, "backup_probe")
	if err != nil || !ok || got != "live-wal-value" {
		t.Fatalf("restored AppSetting = (%q, %v, %v), want (%q, true, nil)", got, ok, err, "live-wal-value")
	}

	// Refuses to overwrite existing destination file and leaves it intact.
	sentinel := []byte("do-not-overwrite")
	existing := filepath.Join(t.TempDir(), "existing.db")
	if err := os.WriteFile(existing, sentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Backup(ctx, dir, existing); !errors.Is(err, ErrBackupDestExists) {
		t.Fatalf("Backup to existing file: err = %v, want ErrBackupDestExists", err)
	}
	after, err := os.ReadFile(existing)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, sentinel) {
		t.Fatal("existing destination file was modified")
	}
}
