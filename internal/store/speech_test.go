package store

import (
	"bytes"
	"context"
	"testing"
)

func TestSpeechConfigAndQuotaStore(t *testing.T) {
	ctx := context.Background()
	st, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// Defaults when no row exists.
	cfg, err := st.SpeechConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatalf("SpeechConfigOf: %v", err)
	}
	if cfg.HasSaved || cfg.Language != SpeechLangAuto || cfg.Source != "" || cfg.Terms != "" {
		t.Fatalf("unexpected default cfg: %+v", cfg)
	}

	// Save full config with sealed key.
	cfg.Source = SpeechSourceUser
	cfg.BaseURL = "https://api.openai.com/v1"
	cfg.Model = "gpt-transcribe"
	cfg.Ciphertext = []byte("ct-v1")
	cfg.WrappedKey = []byte("wk-v1")
	cfg.KeyID = "k1"
	cfg.Language = SpeechLangZh
	cfg.Terms = "pnpm, WebSocket"
	if err := st.SaveSpeechConfig(ctx, cfg); err != nil {
		t.Fatalf("SaveSpeechConfig: %v", err)
	}

	// SaveSpeechPrefsKeepKey must preserve sealed key and connection.
	if err := st.SaveSpeechPrefsKeepKey(ctx, u.ID, SpeechLangEn, "Kubernetes, Docker"); err != nil {
		t.Fatalf("SaveSpeechPrefsKeepKey: %v", err)
	}
	got, err := st.SpeechConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatalf("SpeechConfigOf after prefs: %v", err)
	}
	if !got.HasSaved || got.Language != SpeechLangEn || got.Terms != "Kubernetes, Docker" {
		t.Fatalf("prefs not updated: %+v", got)
	}
	if !bytes.Equal(got.Ciphertext, []byte("ct-v1")) || got.BaseURL != "https://api.openai.com/v1" {
		t.Fatalf("connection or key clobbered: %+v", got)
	}

	// Rekey integration: ListAllSealedSecrets includes user_speech_config and system_secrets speech key.
	if err := st.SetSystemSecret(ctx, &SystemSecretRow{
		Name:       SystemSecretSpeechAPIKey,
		Ciphertext: []byte("org-ct-1"),
		WrappedKey: []byte("org-wk-1"),
		KeyID:      "k1",
		Hint:       "1234",
	}); err != nil {
		t.Fatalf("SetSystemSecret: %v", err)
	}

	secrets, err := st.ListAllSealedSecrets(ctx)
	if err != nil {
		t.Fatalf("ListAllSealedSecrets: %v", err)
	}
	var userSpeechSec, orgSpeechSec *SealedSecret
	for i := range secrets {
		s := &secrets[i]
		if s.Table == SealedKindSpeech && s.ID == u.ID {
			userSpeechSec = s
		}
		if s.Table == SealedKindSystemSecret && s.Name == SystemSecretSpeechAPIKey {
			orgSpeechSec = s
		}
	}
	if userSpeechSec == nil || orgSpeechSec == nil {
		t.Fatalf("missing speech secrets in ListAllSealedSecrets: user=%v org=%v", userSpeechSec, orgSpeechSec)
	}
	ok, err := st.ReplaceSealedSecret(ctx, *userSpeechSec, []byte("ct-v2"), []byte("wk-v2"), "k2")
	if err != nil || !ok {
		t.Fatalf("ReplaceSealedSecret user speech: ok=%v err=%v", ok, err)
	}
	got2, err := st.SpeechConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatalf("SpeechConfigOf after rekey: %v", err)
	}
	if !bytes.Equal(got2.Ciphertext, []byte("ct-v2")) || got2.KeyID != "k2" {
		t.Fatalf("rekeyed speech secret mismatch: %+v", got2)
	}

	// ClearUserSpeechConnection clears URL/model/key but keeps language & terms.
	if err := st.ClearUserSpeechConnection(ctx, u.ID); err != nil {
		t.Fatalf("ClearUserSpeechConnection: %v", err)
	}
	got3, err := st.SpeechConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatalf("SpeechConfigOf after clear: %v", err)
	}
	if got3.BaseURL != "" || got3.Model != "" || len(got3.Ciphertext) != 0 || got3.Source != "" {
		t.Fatalf("connection not cleared: %+v", got3)
	}
	if got3.Language != SpeechLangEn || got3.Terms != "Kubernetes, Docker" {
		t.Fatalf("prefs lost after clear: %+v", got3)
	}

	// Daily quota metering tests.
	used, allowed, err := st.ConsumeOrgSpeechQuota(ctx, u.ID, "2026-12-04", 30, 60)
	if err != nil || !allowed || used != 30 {
		t.Fatalf("first consume: used=%d allowed=%v err=%v", used, allowed, err)
	}
	used, allowed, err = st.ConsumeOrgSpeechQuota(ctx, u.ID, "2026-12-04", 30, 60)
	if err != nil || !allowed || used != 60 {
		t.Fatalf("second consume (exact limit): used=%d allowed=%v err=%v", used, allowed, err)
	}
	used, allowed, err = st.ConsumeOrgSpeechQuota(ctx, u.ID, "2026-12-04", 1, 60)
	if err != nil || allowed || used != 60 {
		t.Fatalf("over limit should be rejected: used=%d allowed=%v err=%v", used, allowed, err)
	}
	// Next day starts fresh.
	used, allowed, err = st.ConsumeOrgSpeechQuota(ctx, u.ID, "2026-12-05", 45, 60)
	if err != nil || !allowed || used != 45 {
		t.Fatalf("next day consume: used=%d allowed=%v err=%v", used, allowed, err)
	}
	// Limit 0 means unlimited.
	used, allowed, err = st.ConsumeOrgSpeechQuota(ctx, u.ID, "2026-12-04", 500, 0)
	if err != nil || !allowed || used != 560 {
		t.Fatalf("unlimited consume: used=%d allowed=%v err=%v", used, allowed, err)
	}
	gotUsed, err := st.GetOrgSpeechUsedSeconds(ctx, u.ID, "2026-12-04")
	if err != nil || gotUsed != 560 {
		t.Fatalf("GetOrgSpeechUsedSeconds: %d, %v", gotUsed, err)
	}
}
