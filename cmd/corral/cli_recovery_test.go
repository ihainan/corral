package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	_ "modernc.org/sqlite"
)

func TestRunGenkeyRefusesOverwrite(t *testing.T) {
	// Default stdout mode still prints a 32-byte base64 key.
	var out bytes.Buffer
	if err := runGenkey(nil, &out); err != nil {
		t.Fatalf("runGenkey(): %v", err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out.String()))
	if err != nil || len(raw) != 32 {
		t.Fatalf("stdout key invalid: len=%d err=%v", len(raw), err)
	}

	// -o creates mode 0600 key file and refuses to overwrite on second run.
	keyPath := filepath.Join(t.TempDir(), "corral.key")
	out.Reset()
	if err := runGenkey([]string{"-o", keyPath}, &out); err != nil {
		t.Fatalf("runGenkey(-o): %v", err)
	}
	firstBytes, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("key file mode = %o, want 0600", mode)
	}
	if decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(firstBytes))); err != nil || len(decoded) != 32 {
		t.Fatalf("file key invalid: len=%d err=%v", len(decoded), err)
	}

	out.Reset()
	err = runGenkey([]string{"-o", keyPath}, &out)
	if err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("second runGenkey(-o) = %v, want overwrite refusal", err)
	}
	afterBytes, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstBytes, afterBytes) {
		t.Fatal("existing master key file was modified")
	}
}

func TestRunGenkeyOutputPathHandling(t *testing.T) {
	// Empty or whitespace-only -o / --out must return an error without writing to stdout.
	for _, args := range [][]string{
		{"-o", ""},
		{"-o", "   "},
		{"--out", ""},
		{"--out", "\t \n"},
	} {
		var out bytes.Buffer
		if err := runGenkey(args, &out); err == nil {
			t.Fatalf("runGenkey(%q): expected error, got nil (stdout=%q)", args, out.String())
		}
		if out.Len() != 0 {
			t.Fatalf("runGenkey(%q): wrote unexpected stdout %q", args, out.String())
		}
	}

	// Paths with leading/trailing spaces must be used verbatim without trimming.
	dir := t.TempDir()
	spacedPath := filepath.Join(dir, " corral.key ")
	trimmedPath := filepath.Join(dir, "corral.key")
	var out bytes.Buffer
	if err := runGenkey([]string{"-o", spacedPath}, &out); err != nil {
		t.Fatalf("runGenkey(-o %q): %v", spacedPath, err)
	}
	info, err := os.Stat(spacedPath)
	if err != nil {
		t.Fatalf("expected verbatim file %q to exist: %v", spacedPath, err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("verbatim key file mode = %o, want 0600", mode)
	}
	if _, err := os.Stat(trimmedPath); !os.IsNotExist(err) {
		t.Fatalf("trimmed path %q should not have been created (err=%v)", trimmedPath, err)
	}
}

func TestRunResetPassword(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	t.Setenv("CORRAL_DATA_DIR", dataDir)

	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	origHash, err := auth.HashPassword("original-secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	u, err := st.CreateUser(ctx, "admin", "Admin", origHash, store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "sess-hash-1", u.ID, "127.0.0.1", "ua"); err != nil {
		t.Fatal(err)
	}
	st.Close()

	// 1. Default mode: generates temporary password, forces change, revokes sessions, writes audit.
	var out bytes.Buffer
	if err := runResetPassword(ctx, []string{"admin"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("runResetPassword(default): %v", err)
	}
	var tempPW string
	for _, line := range strings.Split(out.String(), "\n") {
		if pw, ok := strings.CutPrefix(line, "Temporary password: "); ok {
			tempPW = strings.TrimSpace(pw)
		}
	}
	if len(tempPW) < 12 {
		t.Fatalf("expected temporary password in output, got:\n%s", out.String())
	}

	st, err = store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	uAfter, err := st.UserByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if !uAfter.MustChangePassword {
		t.Fatal("expected MustChangePassword=true after default reset")
	}
	if ok, err := auth.CheckPassword(tempPW, uAfter.PasswordHash()); err != nil || !ok {
		t.Fatalf("generated temp password did not verify: ok=%v err=%v", ok, err)
	}
	if _, err := st.LoginSessionByHash(ctx, "sess-hash-1"); err == nil {
		t.Fatal("expected existing login session to be revoked")
	}
	entries, err := st.ListAudit(ctx, store.AuditQuery{Heads: []string{"user"}, Limit: 10})
	if err != nil || len(entries) != 1 || entries[0].Action != "user.cli_password_reset" {
		t.Fatalf("audit entries = %+v (err=%v), want 1 user.cli_password_reset", entries, err)
	}
	if strings.Contains(string(entries[0].Detail), tempPW) {
		t.Fatal("audit entry leaked temporary password")
	}
	st.Close()

	// 2. --password-stdin --no-must-change sets password without echoing it.
	out.Reset()
	const chosen = "new-Admin-pass-2026!"
	if err := runResetPassword(ctx, []string{"--password-stdin", "--no-must-change", "admin"}, strings.NewReader(chosen+"\n"), &out); err != nil {
		t.Fatalf("runResetPassword(--password-stdin): %v", err)
	}
	if strings.Contains(out.String(), chosen) {
		t.Fatalf("--password-stdin echoed password to stdout: %s", out.String())
	}
	st, err = store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	uAfter2, err := st.UserByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if uAfter2.MustChangePassword {
		t.Fatal("expected MustChangePassword=false with --no-must-change")
	}
	if ok, err := auth.CheckPassword(chosen, uAfter2.PasswordHash()); err != nil || !ok {
		t.Fatalf("stdin password did not verify: ok=%v err=%v", ok, err)
	}
	st.Close()

	// 3. Rejects short password and unknown user.
	if err := runResetPassword(ctx, []string{"--password-stdin", "admin"}, strings.NewReader("short\n"), &out); err == nil {
		t.Fatal("expected weak password rejection")
	}
	if err := runResetPassword(ctx, []string{"nobody"}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown user err = %v, want not found", err)
	}
}

func TestRunResetPasswordAuditFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	t.Setenv("CORRAL_DATA_DIR", dataDir)

	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	origHash, err := auth.HashPassword("original-secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	u, err := st.CreateUser(ctx, "admin", "Admin", origHash, store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "sess-keep-1", u.ID, "127.0.0.1", "ua"); err != nil {
		t.Fatal(err)
	}
	st.Close()

	// Force audit_log inserts to fail via a SQLite trigger.
	rawDB, err := sql.Open("sqlite", filepath.Join(dataDir, "corral.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `CREATE TRIGGER block_audit_insert BEFORE INSERT ON audit_log BEGIN SELECT RAISE(ABORT, 'audit write blocked'); END;`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	rawDB.Close()

	var out bytes.Buffer
	err = runResetPassword(ctx, []string{"admin"}, strings.NewReader(""), &out)
	if err == nil {
		t.Fatalf("expected error when audit insert fails, got nil (stdout=%q)", out.String())
	}
	if out.Len() != 0 {
		t.Fatalf("expected no stdout on rolled-back reset, got %q", out.String())
	}

	// Verify the entire reset rolled back: original password and session remain intact.
	st, err = store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	uAfter, err := st.UserByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := auth.CheckPassword("original-secret-pass", uAfter.PasswordHash()); err != nil || !ok {
		t.Fatalf("original password should remain valid after rolled-back reset: ok=%v err=%v", ok, err)
	}
	if _, err := st.LoginSessionByHash(ctx, "sess-keep-1"); err != nil {
		t.Fatalf("login session should remain intact after rolled-back reset: %v", err)
	}
}

func TestRunResetVAPID(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	key1 := randomMasterKey(t)
	key2 := randomMasterKey(t)
	t.Setenv("CORRAL_DATA_DIR", dataDir)
	t.Setenv("CORRAL_MASTER_KEY_FILE", "")
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS", "")
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS_FILE", "")

	// Seed VAPID under key1.
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	raw1, _ := base64.StdEncoding.DecodeString(key1)
	v1, err := newVault(raw1, nil)
	if err != nil {
		t.Fatal(err)
	}
	n1, err := notify.New(ctx, st, nil, notify.Options{Vault: v1, Subscriber: "https://corral.test"})
	if err != nil {
		t.Fatal(err)
	}
	origPub := n1.PublicKey()
	st.Close()

	// Switch to key2 and run `corral reset-vapid`.
	t.Setenv("CORRAL_MASTER_KEY", key2)
	var out bytes.Buffer
	if err := runResetVAPID(ctx, nil, &out); err != nil {
		t.Fatalf("runResetVAPID: %v", err)
	}
	if !strings.Contains(out.String(), "Regenerated Web Push VAPID keypair") {
		t.Fatalf("unexpected output: %s", out.String())
	}

	// Verify Notifier starts with PushEnabled under key2 and has a new public key.
	st, err = store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	raw2, _ := base64.StdEncoding.DecodeString(key2)
	v2, err := newVault(raw2, nil)
	if err != nil {
		t.Fatal(err)
	}
	n2, err := notify.New(ctx, st, nil, notify.Options{Vault: v2, Subscriber: "https://corral.test"})
	if err != nil {
		t.Fatalf("notify.New after reset-vapid: %v", err)
	}
	if !n2.PushEnabled() || n2.PublicKey() == "" || n2.PublicKey() == origPub {
		t.Fatalf("VAPID not regenerated under key2: enabled=%v pub=%q orig=%q", n2.PushEnabled(), n2.PublicKey(), origPub)
	}
}
