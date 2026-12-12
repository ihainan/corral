package notify

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/store"
)

func TestNotifierStartsWithDisabledWebPushWhenVAPIDUnreadable(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "alice", "Alice", "hash", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "tok-1", u.ID, "127.0.0.1", "test"); err != nil {
		t.Fatal(err)
	}

	v1 := testVault(t)
	v2 := testVault(t)

	// 1. First start under v1 creates encrypted VAPID keypair.
	n1, err := New(ctx, st, nil, Options{
		Vault:           v1,
		Subscriber:      "https://corral.test",
		WebhookPrefixes: []string{"https://hooks.example.com/"},
	})
	if err != nil {
		t.Fatalf("initial notify.New: %v", err)
	}
	if !n1.PushEnabled() || n1.PublicKey() == "" {
		t.Fatalf("expected Web Push enabled on first start")
	}
	origPub := n1.PublicKey()

	// Seed a push subscription bound to the original VAPID key.
	sealedSub, err := SealPushSubscriptionKeys(v1, u.ID, "https://fcm.googleapis.com/fcm/send/sub-1",
		"BEl62iUYgUivxIkv69yViEuiBIa-Ib9-SkvMeAtA3LFgDzkrxZJjSgSnfckjBJuBkr3qBUYIHBQFLXYp5Nksh8U",
		"tBHItJI5svbpez7KI4CCXg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SavePushSubscription(ctx, &store.PushSubscription{
		UserID: u.ID, LoginHash: "tok-1", Endpoint: "https://fcm.googleapis.com/fcm/send/sub-1",
		KeysCiphertext: sealedSub.Ciphertext, KeysWrappedKey: sealedSub.WrappedKey, KeysKeyID: sealedSub.KeyID,
	}, 10); err != nil {
		t.Fatal(err)
	}

	// 2. Restart with a different master key (v2): must NOT fail startup!
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	n2, err := New(ctx, st, log, Options{
		Vault:           v2,
		Subscriber:      "https://corral.test",
		WebhookPrefixes: []string{"https://hooks.example.com/"},
	})
	if err != nil {
		t.Fatalf("notify.New with mismatched master key must not fail startup, got: %v", err)
	}
	if n2.PushEnabled() {
		t.Fatal("expected PushEnabled()=false when VAPID private key is unreadable")
	}
	if n2.PublicKey() != "" {
		t.Fatalf("expected empty PublicKey() when Web Push disabled, got %q", n2.PublicKey())
	}
	if !n2.WebhooksEnabled() {
		t.Fatal("expected WebhooksEnabled() to remain true when Web Push is disabled")
	}
	if !strings.Contains(logBuf.String(), "corral reset-vapid") || !strings.Contains(logBuf.String(), "CORRAL_MASTER_KEY") {
		t.Fatalf("expected startup log to explain recovery steps, got: %s", logBuf.String())
	}

	// 3. Stored VAPID keys must NOT have been overwritten, so restoring v1 recovers Web Push.
	n1Again, err := New(ctx, st, nil, Options{Vault: v1, Subscriber: "https://corral.test"})
	if err != nil {
		t.Fatalf("restoring original master key failed: %v", err)
	}
	if !n1Again.PushEnabled() || n1Again.PublicKey() != origPub {
		t.Fatalf("restored keypair mismatch: enabled=%v pub=%q want %q", n1Again.PushEnabled(), n1Again.PublicKey(), origPub)
	}

	// 4. Explicit recovery via ResetVAPID under v2 regenerates keys and clears stale subscriptions.
	deleted, err := ResetVAPID(ctx, st, v2)
	if err != nil {
		t.Fatalf("ResetVAPID: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("ResetVAPID deleted = %d subscriptions, want 1", deleted)
	}
	subs, err := st.PushSubscriptions(ctx, u.ID)
	if err != nil || len(subs) != 0 {
		t.Fatalf("PushSubscriptions after ResetVAPID = %d (err=%v), want 0", len(subs), err)
	}
	n2Recovered, err := New(ctx, st, nil, Options{Vault: v2, Subscriber: "https://corral.test"})
	if err != nil {
		t.Fatalf("notify.New after ResetVAPID: %v", err)
	}
	if !n2Recovered.PushEnabled() || n2Recovered.PublicKey() == "" || n2Recovered.PublicKey() == origPub {
		t.Fatalf("expected fresh VAPID keypair after ResetVAPID: enabled=%v pub=%q orig=%q", n2Recovered.PushEnabled(), n2Recovered.PublicKey(), origPub)
	}
}
