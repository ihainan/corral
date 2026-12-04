package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"path/filepath"
	"sort"
	"testing"

	"github.com/ihainan/corral/internal/vault"
)

func TestSystemSecretsCRUDAndRekey(t *testing.T) {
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

	v1, err := vault.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	aad := (SealedSecret{Table: SealedKindSystemSecret, Name: SystemSecretAuxLLMAPIKey}).AAD()
	sealed, err := v1.Seal([]byte("sk-org-initial-1234"), aad)
	if err != nil {
		t.Fatal(err)
	}

	if err := st.SetSystemSecret(ctx, &SystemSecretRow{
		Name:       SystemSecretAuxLLMAPIKey,
		Ciphertext: sealed.Ciphertext,
		WrappedKey: sealed.WrappedKey,
		KeyID:      sealed.KeyID,
		Hint:       "1234",
		UpdatedBy:  &uid,
	}); err != nil {
		t.Fatalf("SetSystemSecret: %v", err)
	}

	got, err := st.GetSystemSecret(ctx, SystemSecretAuxLLMAPIKey)
	if err != nil {
		t.Fatalf("GetSystemSecret: %v", err)
	}
	if got.Hint != "1234" || got.UpdatedBy == nil || *got.UpdatedBy != uid || got.UpdatedByUsername != "admin" {
		t.Fatalf("unexpected secret row: %+v", got)
	}

	// Verify ListAllSealedSecrets + ReplaceSealedSecret works for system_secrets.
	all, err := st.ListAllSealedSecrets(ctx)
	if err != nil {
		t.Fatalf("ListAllSealedSecrets: %v", err)
	}
	if len(all) != 1 || all[0].Table != SealedKindSystemSecret || all[0].Name != SystemSecretAuxLLMAPIKey {
		t.Fatalf("unexpected sealed secrets list: %+v", all)
	}
	plain, err := v1.Open(vault.Sealed{
		Ciphertext: all[0].Ciphertext,
		WrappedKey: all[0].WrappedKey,
		KeyID:      all[0].KeyID,
	}, all[0].AAD())
	if err != nil || string(plain) != "sk-org-initial-1234" {
		t.Fatalf("open before rekey: plain=%q err=%v", plain, err)
	}

	v2, err := vault.New([]byte("fedcba9876543210fedcba9876543210"))
	if err != nil {
		t.Fatal(err)
	}
	reSealed, err := v2.Seal(plain, all[0].AAD())
	if err != nil {
		t.Fatal(err)
	}
	ok, err := st.ReplaceSealedSecret(ctx, all[0], reSealed.Ciphertext, reSealed.WrappedKey, reSealed.KeyID)
	if err != nil || !ok {
		t.Fatalf("ReplaceSealedSecret: ok=%v err=%v", ok, err)
	}

	after, err := st.GetSystemSecret(ctx, SystemSecretAuxLLMAPIKey)
	if err != nil {
		t.Fatalf("GetSystemSecret after rekey: %v", err)
	}
	plain2, err := v2.Open(vault.Sealed{
		Ciphertext: after.Ciphertext,
		WrappedKey: after.WrappedKey,
		KeyID:      after.KeyID,
	}, aad)
	if err != nil || string(plain2) != "sk-org-initial-1234" {
		t.Fatalf("open after rekey: plain=%q err=%v", plain2, err)
	}

	deleted, err := st.DeleteSystemSecret(ctx, SystemSecretAuxLLMAPIKey)
	if err != nil || !deleted {
		t.Fatalf("DeleteSystemSecret: deleted=%v err=%v", deleted, err)
	}
	deletedAgain, err := st.DeleteSystemSecret(ctx, SystemSecretAuxLLMAPIKey)
	if err != nil || deletedAgain {
		t.Fatalf("DeleteSystemSecret missing: deleted=%v err=%v", deletedAgain, err)
	}
}

func TestSetSystemSettingsAndSecretAtomicRollback(t *testing.T) {
	ctx := context.Background()
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed initial URL + secret.
	if err := st.SetSystemSettingsAndSecret(ctx,
		map[string]string{"aux_llm_base_url": "https://old.example.com/v1"},
		"set",
		&SystemSecretRow{
			Name:       SystemSecretAuxLLMAPIKey,
			Ciphertext: []byte("old-ct"),
			WrappedKey: []byte("old-wk"),
			KeyID:      "k1",
			Hint:       "1111",
		},
		SystemSecretAuxLLMAPIKey,
		nil,
	); err != nil {
		t.Fatalf("seed SetSystemSettingsAndSecret: %v", err)
	}

	// Inject a failure on system_secrets writes using a SQLite trigger.
	if _, err := st.db.ExecContext(ctx, `
		CREATE TRIGGER fail_secret_write
		BEFORE INSERT ON system_secrets
		BEGIN
			SELECT RAISE(ABORT, 'injected secret write failure');
		END;
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	// Attempt to update both base_url and secret in one atomic call -> must fail and roll back base_url.
	err = st.SetSystemSettingsAndSecret(ctx,
		map[string]string{"aux_llm_base_url": "https://new.example.com/v1"},
		"set",
		&SystemSecretRow{
			Name:       SystemSecretAuxLLMAPIKey,
			Ciphertext: []byte("new-ct"),
			WrappedKey: []byte("new-wk"),
			KeyID:      "k1",
			Hint:       "2222",
		},
		SystemSecretAuxLLMAPIKey,
		nil,
	)
	if err == nil {
		t.Fatal("expected SetSystemSettingsAndSecret to fail when secret write fails")
	}

	rows, sec, err := st.ListSystemSettingsAndSecret(ctx, SystemSecretAuxLLMAPIKey)
	if err != nil {
		t.Fatalf("ListSystemSettingsAndSecret: %v", err)
	}
	if len(rows) != 1 || rows[0].Value != "https://old.example.com/v1" {
		t.Fatalf("base_url was not rolled back on secret write failure: %+v", rows)
	}
	if sec == nil || string(sec.Ciphertext) != "old-ct" || sec.Hint != "1111" {
		t.Fatalf("secret row changed unexpectedly: %+v", sec)
	}
}

func TestMigration0039PreservesPersonalConfigs(t *testing.T) {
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
	for _, name := range names {
		if name >= "migrations/0039_" {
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
				t.Fatalf("pre-0039 migration %s: %v", name, err)
			}
		}
		if _, err := rawDB.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES (?, 1000)`, name); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
	}

	// Seed 3 users and their pre-0039 personal translation configs.
	for i, uname := range []string{"keyuser", "customurl", "defaultonly"} {
		if _, err := rawDB.ExecContext(ctx,
			`INSERT INTO users (id, username, display_name, password_hash, role, created_at, password_changed_at) VALUES (?, ?, ?, 'hash', 'member', 1000, 1000)`,
			i+1, uname, uname); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
	}
	// User 1: default DeepSeek URL/model, but has a personal sealed API key.
	if _, err := rawDB.ExecContext(ctx,
		`INSERT INTO user_translate_config (user_id, enabled, mode, target_lang, base_url, model, ciphertext, wrapped_key, key_id, updated_at)
		 VALUES (1, 1, 'translate', 'zh-CN', 'https://api.deepseek.com/v1', 'deepseek-flash', X'AABBCC', X'112233', 'k1', 1000)`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	// User 2: custom URL/model without an API key (e.g. local endpoint).
	if _, err := rawDB.ExecContext(ctx,
		`INSERT INTO user_translate_config (user_id, enabled, mode, target_lang, base_url, model, ciphertext, wrapped_key, key_id, updated_at)
		 VALUES (2, 1, 'summarize', 'en', 'https://my-llm.example.com/v1', 'qwen-fast', NULL, NULL, '', 1000)`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	// User 3: default URL/model and no key (only changed mode).
	if _, err := rawDB.ExecContext(ctx,
		`INSERT INTO user_translate_config (user_id, enabled, mode, target_lang, base_url, model, ciphertext, wrapped_key, key_id, updated_at)
		 VALUES (3, 0, 'summarize', 'ja', 'https://api.deepseek.com/v1', 'deepseek-flash', NULL, NULL, '', 1000)`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Open with store.Open to apply migration 0039.
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open existing db for migration 0039: %v", err)
	}
	defer st.Close()

	c1, err := st.TranslateConfigOf(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !c1.HasSaved || c1.AuxSource != AuxSourceUser || !c1.Enabled || len(c1.Ciphertext) != 3 || c1.KeyID != "k1" {
		t.Fatalf("user 1 (personal key) not preserved as user override: %+v", c1)
	}

	c2, err := st.TranslateConfigOf(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !c2.HasSaved || c2.AuxSource != AuxSourceUser || c2.BaseURL != "https://my-llm.example.com/v1" || c2.Model != "qwen-fast" || c2.Mode != "summarize" {
		t.Fatalf("user 2 (custom url) not preserved as user override: %+v", c2)
	}

	c3, err := st.TranslateConfigOf(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !c3.HasSaved || c3.AuxSource != "" || c3.Mode != "summarize" || c3.TargetLang != "ja" {
		t.Fatalf("user 3 (no personal connection) should follow default: %+v", c3)
	}
}

func TestSetSystemSettingsAndSecretsGuardedConflict(t *testing.T) {
	ctx := context.Background()
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	for _, tc := range []struct {
		name     string
		urlKey   string
		modelKey string
		secName  string
	}{
		{"speech", "speech_base_url", "speech_model", SystemSecretSpeechAPIKey},
		{"aux_llm", "aux_llm_base_url", "aux_llm_model", SystemSecretAuxLLMAPIKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const urlA = "https://a.example.com/v1"
			const urlB = "https://b.example.com/v1"

			// Seed (urlB, keyB).
			if err := st.SetSystemSettingsAndSecret(ctx,
				map[string]string{tc.urlKey: urlB, tc.modelKey: "m-b"},
				"set",
				&SystemSecretRow{
					Name:       tc.secName,
					Ciphertext: []byte("ct-B"),
					WrappedKey: []byte("wk-B"),
					KeyID:      "k1",
					Hint:       "2222",
				},
				tc.secName,
				nil,
			); err != nil {
				t.Fatalf("seed B+keyB: %v", err)
			}

			// Guard expecting empty URL row (no secret) -> ErrConflict + rollback modelKey too.
			err := st.SetSystemSettingsAndSecretsGuarded(ctx,
				map[string]string{tc.urlKey: urlA, tc.modelKey: "m-stale-1"},
				nil,
				[]SystemKeyURLGuard{{
					URLKey:          tc.urlKey,
					SecretName:      tc.secName,
					ExpectHasURLRow: false,
					ExpectHasSecret: false,
				}},
				nil,
			)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("expected ErrConflict on stale empty guard, got %v", err)
			}

			// Guard expecting urlA with key -> ErrConflict + rollback modelKey too.
			err = st.SetSystemSettingsAndSecretsGuarded(ctx,
				map[string]string{tc.urlKey: urlA, tc.modelKey: "m-stale-2"},
				nil,
				[]SystemKeyURLGuard{{
					URLKey:          tc.urlKey,
					SecretName:      tc.secName,
					ExpectHasURLRow: true,
					ExpectURLValue:  urlA,
					ExpectHasSecret: true,
				}},
				nil,
			)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("expected ErrConflict on stale urlA guard, got %v", err)
			}

			// Guard expecting urlB with NO key -> ErrConflict because secret exists.
			err = st.SetSystemSettingsAndSecretsGuarded(ctx,
				map[string]string{tc.urlKey: urlA, tc.modelKey: "m-stale-3"},
				nil,
				[]SystemKeyURLGuard{{
					URLKey:          tc.urlKey,
					SecretName:      tc.secName,
					ExpectHasURLRow: true,
					ExpectURLValue:  urlB,
					ExpectHasSecret: false,
				}},
				nil,
			)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("expected ErrConflict when secret presence mismatches, got %v", err)
			}

			// Verify DB still has (urlB, m-b, ct-B).
			uRow, err := st.GetSystemSetting(ctx, tc.urlKey)
			if err != nil || uRow.Value != urlB {
				t.Fatalf("url corrupted: row=%+v err=%v", uRow, err)
			}
			mRow, err := st.GetSystemSetting(ctx, tc.modelKey)
			if err != nil || mRow.Value != "m-b" {
				t.Fatalf("model was not rolled back on conflict: row=%+v err=%v", mRow, err)
			}
			sec, err := st.GetSystemSecret(ctx, tc.secName)
			if err != nil || !bytes.Equal(sec.Ciphertext, []byte("ct-B")) {
				t.Fatalf("secret corrupted: sec=%+v err=%v", sec, err)
			}

			// Rekey secret in-place, then guarded keep-key update matching (urlB, hasSecret=true) MUST succeed.
			all, err := st.ListAllSealedSecrets(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var target SealedSecret
			for _, s := range all {
				if s.Table == SealedKindSystemSecret && s.Name == tc.secName {
					target = s
					break
				}
			}
			ok, err := st.ReplaceSealedSecret(ctx, target, []byte("ct-B-rekeyed"), []byte("wk-B-rekeyed"), "k2")
			if err != nil || !ok {
				t.Fatalf("ReplaceSealedSecret: ok=%v err=%v", ok, err)
			}
			if err := st.SetSystemSettingsAndSecretsGuarded(ctx,
				map[string]string{tc.modelKey: "m-b2"},
				nil,
				[]SystemKeyURLGuard{{
					URLKey:          tc.urlKey,
					SecretName:      tc.secName,
					ExpectHasURLRow: true,
					ExpectURLValue:  urlB,
					ExpectHasSecret: true,
				}},
				nil,
			); err != nil {
				t.Fatalf("guarded keep-key update after rekey should succeed: %v", err)
			}
			mRow2, err := st.GetSystemSetting(ctx, tc.modelKey)
			if err != nil || mRow2.Value != "m-b2" {
				t.Fatalf("model not updated: row=%+v err=%v", mRow2, err)
			}
			sec2, err := st.GetSystemSecret(ctx, tc.secName)
			if err != nil || !bytes.Equal(sec2.Ciphertext, []byte("ct-B-rekeyed")) || sec2.KeyID != "k2" {
				t.Fatalf("rekeyed secret not preserved: sec=%+v err=%v", sec2, err)
			}
		})
	}
}
