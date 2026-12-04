package store_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/ihainan/corral/internal/store"
)

func TestTranslateStoreConfigAndCache(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u1, err := st.CreateUser(ctx, "alice", "Alice", "hash1", "admin")
	if err != nil {
		t.Fatal(err)
	}
	u2, err := st.CreateUser(ctx, "bob", "Bob", "hash2", "member")
	if err != nil {
		t.Fatal(err)
	}

	// Default config when nothing saved yet.
	c, err := st.TranslateConfigOf(ctx, u1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Enabled || c.TargetLang != store.DefaultTranslateLang || c.Model != store.DefaultTranslateModel || len(c.Ciphertext) != 0 {
		t.Fatalf("default config = %+v", c)
	}

	// Save and reload config.
	c.Enabled = true
	c.TargetLang = "ja"
	c.BaseURL = "https://example.test/v1"
	c.Model = "deepseek-flash"
	c.Ciphertext = []byte("ct")
	c.WrappedKey = []byte("wk")
	c.KeyID = "k1"
	if err := st.SaveTranslateConfig(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, err := st.TranslateConfigOf(ctx, u1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.TargetLang != "ja" || got.BaseURL != "https://example.test/v1" || string(got.Ciphertext) != "ct" {
		t.Fatalf("saved config = %+v", got)
	}

	// Cache isolation between users and languages.
	if err := st.PutThoughtTranslation(ctx, u1.ID, "h1", "zh-CN", "已翻译"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutThoughtTranslation(ctx, u1.ID, "h1", "ja", "翻訳済み"); err != nil {
		t.Fatal(err)
	}
	m1, err := st.CachedThoughtTranslations(ctx, u1.ID, "zh-CN", []string{"h1", "h2"})
	if err != nil || len(m1) != 1 || m1["h1"] != "已翻译" {
		t.Fatalf("alice zh-CN cache = %v err=%v", m1, err)
	}
	m2, err := st.CachedThoughtTranslations(ctx, u2.ID, "zh-CN", []string{"h1"})
	if err != nil || len(m2) != 0 {
		t.Fatalf("bob cache should be isolated, got %v err=%v", m2, err)
	}
}

func TestSaveTranslateConfigKeepKeyConditional(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "bob", "Bob", "hash", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	const urlA = "https://aux-a.example.com/v1"
	const urlB = "https://aux-b.example.com/v1"

	// 1. Insert when no row exists succeeds; duplicate !expectHasSaved insert conflicts.
	if err := st.SaveTranslateConfigKeepKey(ctx, &store.TranslateConfig{
		UserID:     u.ID,
		Enabled:    true,
		Mode:       "translate",
		TargetLang: "zh-CN",
		AuxSource:  store.AuxSourceUser,
		BaseURL:    urlA,
		Model:      "m1",
	}, false, store.DefaultTranslateBaseURL, false); err != nil {
		t.Fatalf("initial keep-key insert: %v", err)
	}
	if err := st.SaveTranslateConfigKeepKey(ctx, &store.TranslateConfig{
		UserID:     u.ID,
		Enabled:    true,
		Mode:       "translate",
		TargetLang: "zh-CN",
		AuxSource:  store.AuxSourceUser,
		BaseURL:    urlB,
		Model:      "m2",
	}, false, store.DefaultTranslateBaseURL, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate !expectHasSaved insert, got %v", err)
	}

	// 2. Concurrent key save on urlA causes stale keep-key write (expecting no key) to conflict.
	if err := st.SaveTranslateConfig(ctx, &store.TranslateConfig{
		UserID:     u.ID,
		Enabled:    true,
		Mode:       "translate",
		TargetLang: "zh-CN",
		AuxSource:  store.AuxSourceUser,
		BaseURL:    urlA,
		Model:      "m1",
		Ciphertext: []byte("ct-A"),
		WrappedKey: []byte("wk-A"),
		KeyID:      "k1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTranslateConfigKeepKey(ctx, &store.TranslateConfig{
		UserID:     u.ID,
		Enabled:    true,
		Mode:       "translate",
		TargetLang: "zh-CN",
		AuxSource:  store.AuxSourceUser,
		BaseURL:    urlB,
		Model:      "m2",
	}, true, urlA, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict when key was added concurrently, got %v", err)
	}

	// 3. Rekey rotation on same URL allows keep-key update and preserves rekeyed key.
	secrets, err := st.ListAllSealedSecrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := st.ReplaceSealedSecret(ctx, secrets[0], []byte("ct-A-rekeyed"), []byte("wk-A-rekeyed"), "k2")
	if err != nil || !ok {
		t.Fatalf("ReplaceSealedSecret: ok=%v err=%v", ok, err)
	}
	if err := st.SaveTranslateConfigKeepKey(ctx, &store.TranslateConfig{
		UserID:     u.ID,
		Enabled:    true,
		Mode:       "summarize",
		TargetLang: "zh-CN",
		AuxSource:  store.AuxSourceUser,
		BaseURL:    urlA,
		Model:      "m2-after-rekey",
	}, true, urlA, true); err != nil {
		t.Fatalf("keep-key update after rekey should succeed: %v", err)
	}
	got, err := st.TranslateConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "m2-after-rekey" || !bytes.Equal(got.Ciphertext, []byte("ct-A-rekeyed")) || got.KeyID != "k2" {
		t.Fatalf("rekeyed key not preserved: %+v", got)
	}

	// 4. Concurrent switch to (urlB, keyB) rejects stale keep-key write for urlA.
	if err := st.SaveTranslateConfig(ctx, &store.TranslateConfig{
		UserID:     u.ID,
		Enabled:    true,
		Mode:       "translate",
		TargetLang: "zh-CN",
		AuxSource:  store.AuxSourceUser,
		BaseURL:    urlB,
		Model:      "m-b",
		Ciphertext: []byte("ct-B"),
		WrappedKey: []byte("wk-B"),
		KeyID:      "k2",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTranslateConfigKeepKey(ctx, &store.TranslateConfig{
		UserID:     u.ID,
		Enabled:    true,
		Mode:       "summarize",
		TargetLang: "zh-CN",
		AuxSource:  store.AuxSourceUser,
		BaseURL:    urlA,
		Model:      "m-stale",
	}, true, urlA, true); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict when base_url changed concurrently, got %v", err)
	}
	got2, err := st.TranslateConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got2.BaseURL != urlB || got2.Model != "m-b" || !bytes.Equal(got2.Ciphertext, []byte("ct-B")) {
		t.Fatalf("conflict write corrupted stored row: %+v", got2)
	}
}
