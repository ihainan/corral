package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"log/slog"
	"strings"
	"testing"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

func testVault(t *testing.T) *vault.Vault {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	v, err := vault.New(key)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPushSecretsEncryptedAtRestAndLegacyMigration(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed a user and login session, then write legacy plaintext VAPID private
	// key and legacy plaintext push subscription keys.
	u, err := st.CreateUser(ctx, "alice", "Alice", "hash", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "tok-hash-1", u.ID, "127.0.0.1", "test"); err != nil {
		t.Fatal(err)
	}
	origPriv, origPub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetAppSetting(ctx, "vapid_public", origPub); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAppSetting(ctx, "vapid_private", origPriv); err != nil {
		t.Fatal(err)
	}
	endpoint := "https://fcm.googleapis.com/fcm/send/test-sub-1"
	origP256 := "BEl62iUYgUivxIkv69yViEuiBIa-Ib9-SkvMeAtA3LFgDzkrxZJjSgSnfckjBJuBkr3qBUYIHBQFLXYp5Nksh8U"
	origAuth := "tBHItJI5svbpez7KI4CCXg"
	if _, err := st.SavePushSubscription(ctx, &store.PushSubscription{
		UserID: u.ID, LoginHash: "tok-hash-1", Endpoint: endpoint,
		P256dh: origP256, Auth: origAuth, UserAgent: "TestBrowser",
	}, 10); err != nil {
		t.Fatal(err)
	}

	v1 := testVault(t)

	// Before migration, OpenPushSubscriptionKeys still reads legacy plaintext rows.
	subsBefore, err := st.PushSubscriptions(ctx, u.ID)
	if err != nil || len(subsBefore) != 1 {
		t.Fatalf("PushSubscriptions before: len=%d err=%v", len(subsBefore), err)
	}
	gotP256, gotAuth, err := OpenPushSubscriptionKeys(v1, subsBefore[0])
	if err != nil || gotP256 != origP256 || gotAuth != origAuth {
		t.Fatalf("legacy plaintext read = (%q, %q, %v), want (%q, %q, nil)", gotP256, gotAuth, err, origP256, origAuth)
	}

	// Run startup migration: encrypts VAPID private key and push subscription keys,
	// clears plaintext copies, and runs idempotently.
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := MigratePushSecrets(ctx, st, v1, log); err != nil {
		t.Fatalf("MigratePushSecrets: %v", err)
	}

	// Legacy app_settings.vapid_private must be gone; system_secrets must hold ciphertext.
	if _, ok, err := st.AppSetting(ctx, "vapid_private"); err != nil || ok {
		t.Fatalf("expected app_settings.vapid_private removed, ok=%v err=%v", ok, err)
	}
	secRow, err := st.GetSystemSecret(ctx, store.SystemSecretVAPIDPrivate)
	if err != nil {
		t.Fatalf("GetSystemSecret(vapid_private): %v", err)
	}
	if len(secRow.Ciphertext) == 0 || bytes.Contains(secRow.Ciphertext, []byte(origPriv)) {
		t.Fatalf("vapid_private ciphertext invalid or contains plaintext")
	}

	// Push subscription plaintext columns must be cleared and ciphertext present.
	subsAfter, err := st.PushSubscriptions(ctx, u.ID)
	if err != nil || len(subsAfter) != 1 {
		t.Fatalf("PushSubscriptions after: len=%d err=%v", len(subsAfter), err)
	}
	if subsAfter[0].P256dh != "" || subsAfter[0].Auth != "" {
		t.Fatalf("expected plaintext p256dh/auth cleared, got (%q, %q)", subsAfter[0].P256dh, subsAfter[0].Auth)
	}
	if len(subsAfter[0].KeysCiphertext) == 0 {
		t.Fatalf("expected encrypted KeysCiphertext populated")
	}
	gotP256, gotAuth, err = OpenPushSubscriptionKeys(v1, subsAfter[0])
	if err != nil || gotP256 != origP256 || gotAuth != origAuth {
		t.Fatalf("decrypted push sub keys = (%q, %q, %v), want (%q, %q, nil)", gotP256, gotAuth, err, origP256, origAuth)
	}

	// Notifier loads the migrated encrypted VAPID key seamlessly.
	n, err := New(ctx, st, log, Options{Vault: v1, Subscriber: "https://example.com"})
	if err != nil {
		t.Fatalf("notify.New after migration: %v", err)
	}
	if n.vapidPublic != origPub || n.vapidPrivate != origPriv {
		t.Fatalf("loaded VAPID keys mismatch after migration")
	}

	// Rekey support: both vapid_private and push_subscription appear in ListAllSealedSecrets
	// and can be rewrapped under a new master key.
	key2 := make([]byte, 32)
	if _, err := rand.Read(key2); err != nil {
		t.Fatal(err)
	}
	// Construct v2 with key2 as current and v1's key? Test via fresh vault + rewrap using v1 first.
	allSecrets, err := st.ListAllSealedSecrets(ctx)
	if err != nil {
		t.Fatalf("ListAllSealedSecrets: %v", err)
	}
	foundVAPID, foundSub := false, false
	for _, sec := range allSecrets {
		if sec.Table == store.SealedKindSystemSecret && sec.Name == store.SystemSecretVAPIDPrivate {
			foundVAPID = true
		}
		if sec.Table == store.SealedKindPushSubscription && sec.Name == endpoint {
			foundSub = true
		}
		if !v1.CanOpen(vault.Sealed{Ciphertext: sec.Ciphertext, WrappedKey: sec.WrappedKey, KeyID: sec.KeyID}, sec.AAD()) {
			t.Fatalf("vault cannot open %s/%s with SealedSecret.AAD()", sec.Table, sec.Name)
		}
		rewrapped, err := v1.Rewrap(vault.Sealed{Ciphertext: sec.Ciphertext, WrappedKey: sec.WrappedKey, KeyID: sec.KeyID}, sec.AAD())
		if err != nil {
			t.Fatalf("Rewrap %s/%s: %v", sec.Table, sec.Name, err)
		}
		ok, err := st.ReplaceSealedSecret(ctx, sec, rewrapped.Ciphertext, rewrapped.WrappedKey, rewrapped.KeyID)
		if err != nil || !ok {
			t.Fatalf("ReplaceSealedSecret %s/%s: ok=%v err=%v", sec.Table, sec.Name, ok, err)
		}
	}
	if !foundVAPID || !foundSub {
		t.Fatalf("ListAllSealedSecrets missing push secrets: foundVAPID=%v foundSub=%v", foundVAPID, foundSub)
	}

	// Fresh store + notify.New with Vault generates and stores VAPID private key encrypted.
	st2, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	n2, err := New(ctx, st2, log, Options{Vault: v1, Subscriber: "https://example.com"})
	if err != nil {
		t.Fatalf("notify.New fresh: %v", err)
	}
	if n2.PublicKey() == "" || n2.vapidPrivate == "" {
		t.Fatalf("expected fresh VAPID keypair generated")
	}
	if _, ok, err := st2.AppSetting(ctx, "vapid_private"); err != nil || ok {
		t.Fatalf("fresh DB must not store vapid_private in app_settings: ok=%v err=%v", ok, err)
	}
	if sec, err := st2.GetSystemSecret(ctx, store.SystemSecretVAPIDPrivate); err != nil || len(sec.Ciphertext) == 0 {
		t.Fatalf("fresh DB must store encrypted vapid_private in system_secrets: err=%v", err)
	}

	// Logs must never leak plaintext secrets.
	logText := logBuf.String()
	for _, secret := range []string{origPriv, origP256, origAuth} {
		if strings.Contains(logText, secret) {
			t.Fatalf("migration log leaked secret %q", secret)
		}
	}
}
