package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/store"
)

func TestRunBackupCLI(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	// Seed a database and keep it open to exercise online WAL backup.
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	if err := st.SetAppSetting(ctx, "cli_backup_key", "hello"); err != nil {
		t.Fatalf("SetAppSetting: %v", err)
	}

	t.Setenv("CORRAL_DATA_DIR", dataDir)

	// Missing argument returns usage error.
	var out bytes.Buffer
	if err := runBackup(ctx, nil, &out); err == nil || !strings.Contains(err.Error(), "usage: corral backup") {
		t.Fatalf("missing arg err = %v, want usage error", err)
	}

	// Valid backup succeeds and reminds user to back up the master key separately.
	dest := filepath.Join(t.TempDir(), "corral.backup.db")
	out.Reset()
	if err := runBackup(ctx, []string{dest}, &out); err != nil {
		t.Fatalf("runBackup: %v", err)
	}
	output := out.String()
	for _, want := range []string{dest, "CORRAL_MASTER_KEY", "CORRAL_MASTER_KEY_FILE"} {
		if !strings.Contains(output, want) {
			t.Errorf("backup output missing %q:\n%s", want, output)
		}
	}

	// Re-running to the same destination refuses to overwrite.
	if err := runBackup(ctx, []string{dest}, &out); !errors.Is(err, store.ErrBackupDestExists) {
		t.Fatalf("overwrite err = %v, want ErrBackupDestExists", err)
	}

	// Verify restored database contains seeded setting.
	restoreDir := t.TempDir()
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restoreDir, "corral.db"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err := store.Open(restoreDir)
	if err != nil {
		t.Fatalf("Open restored: %v", err)
	}
	defer restored.Close()
	got, ok, err := restored.AppSetting(ctx, "cli_backup_key")
	if err != nil || !ok || got != "hello" {
		t.Fatalf("restored AppSetting = (%q, %v, %v), want (%q, true, nil)", got, ok, err, "hello")
	}
}
