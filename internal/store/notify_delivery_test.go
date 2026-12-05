package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestWebhookConfigCRUDAndRekey(t *testing.T) {
	ctx := context.Background()
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	// Empty default
	got, err := st.WebhookConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.HasSaved || got.Channel != "generic" {
		t.Fatalf("empty WebhookConfigOf = %+v, want HasSaved=false Channel=generic", got)
	}

	// Save encrypted webhook config (with legacy plaintext webhook present; must be cleared atomically).
	if err := st.SaveUserSettings(ctx, u.ID, `{"theme":"dark","webhook":"https://legacy.example/secret-path"}`); err != nil {
		t.Fatal(err)
	}
	cfg := &WebhookConfig{
		UserID:              u.ID,
		Channel:             "dingtalk",
		DisplayURL:          "https://oapi.dingtalk.com/••••",
		EndpointFingerprint: "v1:kid1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		HasSecret:           true,
		Ciphertext:          []byte("ct-v1"),
		WrappedKey:          []byte("wk-v1"),
		KeyID:               "kid-1",
	}
	if err := st.SaveWebhookConfigVersioned(ctx, cfg, 0); err != nil {
		t.Fatal(err)
	}
	// Legacy plaintext webhook must be removed from user_settings in the same transaction.
	rawSettings, err := st.UserSettings(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains([]byte(rawSettings), []byte("webhook")) || bytes.Contains([]byte(rawSettings), []byte("secret-path")) {
		t.Fatalf("legacy webhook not cleared atomically on save: %s", rawSettings)
	}

	got, err = st.WebhookConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasSaved || got.Channel != "dingtalk" || !got.HasSecret || got.Version != 1 || !bytes.Equal(got.Ciphertext, []byte("ct-v1")) || got.KeyID != "kid-1" {
		t.Fatalf("saved WebhookConfigOf = %+v", got)
	}

	// Version 0 insert must conflict now that a row exists.
	if err := st.SaveWebhookConfigVersioned(ctx, cfg, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for stale version 0, got %v", err)
	}

	// Keep-secret update succeeds when snapshot & version match, bumps version, and preserves ciphertext.
	got.DisplayURL = "https://oapi.dingtalk.com/••••"
	if err := st.SaveWebhookConfigKeepSecret(ctx, got, "dingtalk", cfg.EndpointFingerprint, false, true, 1); err != nil {
		t.Fatalf("SaveWebhookConfigKeepSecret failed: %v", err)
	}
	// Stale version 1 must now conflict.
	if err := st.SaveWebhookConfigKeepSecret(ctx, got, "dingtalk", cfg.EndpointFingerprint, false, true, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for stale version, got %v", err)
	}
	// Conflict when expected fingerprint does not match even with current version 2.
	if err := st.SaveWebhookConfigKeepSecret(ctx, got, "dingtalk", "v1:kid1:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", false, true, 2); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for mismatched fingerprint, got %v", err)
	}

	// Listed in ListAllSealedSecrets and rotated by ReplaceSealedSecret.
	secs, err := st.ListAllSealedSecrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found *SealedSecret
	for i := range secs {
		if secs[i].Table == SealedKindWebhook && secs[i].ID == u.ID {
			found = &secs[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("webhook secret not found in ListAllSealedSecrets: %+v", secs)
	}
	if wantAAD := fmt.Sprintf("webhook:%d", u.ID); string(found.AAD()) != wantAAD {
		t.Fatalf("AAD = %q, want %q", string(found.AAD()), wantAAD)
	}
	ok, err := st.ReplaceSealedSecret(ctx, *found, []byte("ct-v2"), []byte("wk-v2"), "kid-2")
	if err != nil || !ok {
		t.Fatalf("ReplaceSealedSecret = (%v, %v), want (true, nil)", ok, err)
	}
	afterRekey, err := st.WebhookConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterRekey.Ciphertext, []byte("ct-v2")) || afterRekey.KeyID != "kid-2" || afterRekey.Version != 2 {
		t.Fatalf("after rekey = %+v", afterRekey)
	}

	// Versioned delete rejects stale version 1 and version 0 while row has version 2.
	if err := st.DeleteWebhookConfigVersioned(ctx, u.ID, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for stale delete version 1, got %v", err)
	}
	if err := st.DeleteWebhookConfigVersioned(ctx, u.ID, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for delete version 0 when row exists, got %v", err)
	}

	// Delete rolls back completely if clearing legacy user_settings fails (malformed JSON).
	if err := st.SaveUserSettings(ctx, u.ID, "{corrupt-json"); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteWebhookConfigVersioned(ctx, u.ID, 2); err == nil {
		t.Fatal("expected DeleteWebhookConfigVersioned to fail when user_settings JSON is corrupt")
	}
	stillThere, err := st.WebhookConfigOf(ctx, u.ID)
	if err != nil || !stillThere.HasSaved {
		t.Fatalf("expected DeleteWebhookConfigVersioned rollback to keep row intact, got %+v err=%v", stillThere, err)
	}

	// Fix user_settings with a legacy webhook and verify versioned Delete removes both atomically.
	if err := st.SaveUserSettings(ctx, u.ID, `{"theme":"dark","webhook":"https://legacy.example/keep-me-gone"}`); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteWebhookConfigVersioned(ctx, u.ID, 2); err != nil {
		t.Fatal(err)
	}
	gone, err := st.WebhookConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gone.HasSaved {
		t.Fatalf("expected deleted webhook config, got %+v", gone)
	}
	afterDelSettings, err := st.UserSettings(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains([]byte(afterDelSettings), []byte("webhook")) || bytes.Contains([]byte(afterDelSettings), []byte("keep-me-gone")) {
		t.Fatalf("expected legacy webhook cleared in same tx as delete, got: %s", afterDelSettings)
	}

	// Replaying deleted version 2 on delete must conflict now that the row is gone.
	if err := st.DeleteWebhookConfigVersioned(ctx, u.ID, 2); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict deleting already-deleted version 2, got %v", err)
	}

	// Recreating after delete MUST NOT reuse old versions 1 or 2.
	if err := st.SaveWebhookConfigVersioned(ctx, cfg, 0); err != nil {
		t.Fatalf("recreate after delete: %v", err)
	}
	recreated, err := st.WebhookConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !recreated.HasSaved || recreated.Version <= 2 {
		t.Fatalf("expected recreated version > 2 (never reusing old versions), got %+v", recreated)
	}
	// Stale version 1 or 2 must NOT match the recreated row on update or delete.
	if err := st.SaveWebhookConfigVersioned(ctx, cfg, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict updating recreated row with stale version 1, got %v", err)
	}
	if err := st.DeleteWebhookConfigVersioned(ctx, u.ID, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict deleting recreated row with stale version 1, got %v", err)
	}
	if err := st.DeleteWebhookConfigVersioned(ctx, u.ID, 2); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict deleting recreated row with stale version 2, got %v", err)
	}
}

func TestMigration0041FinalSchemaAndDowngradeGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Verify 0041 directly creates the final schema (no plaintext endpoint_base or topic columns).
	rows, err := st.db.QueryContext(ctx, `PRAGMA table_info(user_webhook_config)`)
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			st.Close()
			t.Fatal(err)
		}
		cols[name] = true
	}
	rows.Close()
	if cols["endpoint_base"] || cols["topic"] {
		st.Close()
		t.Fatalf("expected no plaintext endpoint_base or topic columns in 0041, got cols=%v", cols)
	}
	for _, want := range []string{"endpoint_fingerprint", "has_topic", "has_secret", "version"} {
		if !cols[want] {
			st.Close()
			t.Fatalf("expected column %q in user_webhook_config, got cols=%v", want, cols)
		}
	}

	// Verify webhook_config_version_seq exists and 0041 is the highest migration (no 0042).
	var seqTbl string
	if err := st.db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'webhook_config_version_seq'`).Scan(&seqTbl); err != nil {
		st.Close()
		t.Fatalf("missing webhook_config_version_seq table: %v", err)
	}
	var count42 int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE name LIKE '%0042%'`).Scan(&count42); err != nil {
		st.Close()
		t.Fatal(err)
	}
	if count42 != 0 {
		st.Close()
		t.Fatalf("expected no 0042 migration in schema_migrations, got %d", count42)
	}

	// Verify downgrade guard rejects a DB marked with 0042.
	if _, err := st.db.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES ('migrations/0042_future.sql', 1700000000)`); err != nil {
		st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); !errors.Is(err, ErrDatabaseTooNew) {
		t.Fatalf("Open with 0042_future.sql: err = %v, want ErrDatabaseTooNew", err)
	}
}

func TestMigrateLegacyWebhookForUserIdempotent(t *testing.T) {
	ctx := context.Background()
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	u, err := st.CreateUser(ctx, "bob", "Bob", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveUserSettings(ctx, u.ID, `{"theme":"light","webhook":"https://hooks.example.com/secret/tok"}`); err != nil {
		t.Fatal(err)
	}
	migrated, cleaned, err := st.MigrateLegacyWebhookForUser(ctx, u.ID, func(rawURL string) (*WebhookConfig, error) {
		if rawURL != "https://hooks.example.com/secret/tok" {
			t.Fatalf("unexpected rawURL %q", rawURL)
		}
		return &WebhookConfig{
			UserID:              u.ID,
			Channel:             "generic",
			DisplayURL:          "https://hooks.example.com/••••",
			EndpointFingerprint: "v1:k:fp",
			Ciphertext:          []byte("sealed"),
			WrappedKey:          []byte("wk"),
			KeyID:               "k",
		}, nil
	})
	if err != nil || !migrated || !cleaned {
		t.Fatalf("first MigrateLegacyWebhookForUser = (%v, %v, %v), want (true, true, nil)", migrated, cleaned, err)
	}
	raw, _ := st.UserSettings(ctx, u.ID)
	if bytes.Contains([]byte(raw), []byte("webhook")) || bytes.Contains([]byte(raw), []byte("secret")) {
		t.Fatalf("legacy webhook remained in user_settings: %s", raw)
	}
	// Second call is idempotent no-op.
	migrated2, cleaned2, err := st.MigrateLegacyWebhookForUser(ctx, u.ID, func(string) (*WebhookConfig, error) {
		t.Fatal("buildCfg must not be called on repeat migration")
		return nil, nil
	})
	if err != nil || migrated2 || cleaned2 {
		t.Fatalf("second MigrateLegacyWebhookForUser = (%v, %v, %v), want (false, false, nil)", migrated2, cleaned2, err)
	}
}

func TestPushDeliveryRecordPruneAndIsolation(t *testing.T) {
	ctx := context.Background()
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	alice, err := st.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.CreateUser(ctx, "bob", "Bob", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	// Insert 65 deliveries for Alice; auto-prune keeps the newest 50.
	for i := 1; i <= 65; i++ {
		d := &PushDelivery{
			UserID:  alice.ID,
			Channel: "dingtalk",
			Target:  "oapi.dingtalk.com",
			Kind:    "needs",
			Title:   fmt.Sprintf("alert-%02d", i),
			Status:  DeliverySent,
		}
		if err := st.RecordPushDelivery(ctx, d, MaxPushDeliveriesPerUser); err != nil {
			t.Fatalf("RecordPushDelivery #%d: %v", i, err)
		}
	}
	// Insert 3 deliveries for Bob.
	for i := 1; i <= 3; i++ {
		if err := st.RecordPushDelivery(ctx, &PushDelivery{
			UserID:  bob.ID,
			Channel: "webpush",
			Target:  "Chrome",
			Kind:    "done",
			Title:   fmt.Sprintf("bob-%d", i),
			Status:  DeliverySuppressed,
			Reason:  "viewing",
		}, MaxPushDeliveriesPerUser); err != nil {
			t.Fatal(err)
		}
	}

	gotAlice, err := st.ListPushDeliveries(ctx, alice.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotAlice) != MaxPushDeliveriesPerUser {
		t.Fatalf("alice deliveries = %d, want %d", len(gotAlice), MaxPushDeliveriesPerUser)
	}
	if gotAlice[0].Title != "alert-65" || gotAlice[len(gotAlice)-1].Title != "alert-16" {
		t.Fatalf("unexpected ordering/pruning: first=%q last=%q", gotAlice[0].Title, gotAlice[len(gotAlice)-1].Title)
	}

	gotBob, err := st.ListPushDeliveries(ctx, bob.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotBob) != 3 || gotBob[0].Title != "bob-3" || gotBob[0].Reason != "viewing" {
		t.Fatalf("bob deliveries = %+v", gotBob)
	}

	// PrunePushDeliveries trims across users when called with a smaller cap.
	if err := st.PrunePushDeliveries(ctx, 10); err != nil {
		t.Fatal(err)
	}
	gotAlice, err = st.ListPushDeliveries(ctx, alice.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotAlice) != 10 || gotAlice[0].Title != "alert-65" || gotAlice[9].Title != "alert-56" {
		t.Fatalf("after PrunePushDeliveries(10): len=%d first=%q last=%q", len(gotAlice), gotAlice[0].Title, gotAlice[9].Title)
	}
}
