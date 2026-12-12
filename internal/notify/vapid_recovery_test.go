package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

func TestDisabledWebPushSkipsSubscriptionsWithoutDeleting(t *testing.T) {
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

	// Seed VAPID keys and a push subscription under v1.
	if _, err := New(ctx, st, nil, Options{Vault: v1, Subscriber: "https://corral.test"}); err != nil {
		t.Fatalf("initial notify.New: %v", err)
	}
	sealedSub, err := SealPushSubscriptionKeys(v1, u.ID, "https://fcm.googleapis.com/fcm/send/sub-keep",
		"BEl62iUYgUivxIkv69yViEuiBIa-Ib9-SkvMeAtA3LFgDzkrxZJjSgSnfckjBJuBkr3qBUYIHBQFLXYp5Nksh8U",
		"tBHItJI5svbpez7KI4CCXg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SavePushSubscription(ctx, &store.PushSubscription{
		UserID: u.ID, LoginHash: "tok-1", Endpoint: "https://fcm.googleapis.com/fcm/send/sub-keep",
		KeysCiphertext: sealedSub.Ciphertext, KeysWrappedKey: sealedSub.WrappedKey, KeysKeyID: sealedSub.KeyID,
	}, 10); err != nil {
		t.Fatal(err)
	}

	// Start under v2 so Web Push is disabled (VAPID private key unreadable).
	var pushHTTPCalls atomic.Int32
	n2, err := New(ctx, st, nil, Options{
		Vault:      v2,
		Subscriber: "https://corral.test",
		RateMax:    50,
		LoginValid: func(ctx context.Context, hash string) (bool, error) {
			return hash == "tok-1", nil
		},
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			pushHTTPCalls.Add(1)
			return nil, errors.New("unexpected push transport call while Web Push is disabled")
		}),
	})
	if err != nil {
		t.Fatalf("degraded notify.New: %v", err)
	}
	defer n2.Stop()
	if n2.PushEnabled() {
		t.Fatal("expected PushEnabled()=false")
	}

	deliveredCh := make(chan struct{}, 10)
	n2.SetInPageAlert(func(userID int64, note Note) map[string]struct{} {
		deliveredCh <- struct{}{}
		return nil
	})

	// Send 6 consecutive notifications (exceeding the 5-failure auto-delete threshold).
	for i := 0; i < 6; i++ {
		if ok := n2.Send(ctx, u.ID, Note{
			Title:    "Agent waiting",
			Body:     "Needs input",
			Tag:      fmt.Sprintf("tag-%d", i),
			Kind:     "needs",
			Distinct: true,
		}); !ok {
			t.Fatalf("Send #%d returned false", i+1)
		}
	}
	for i := 0; i < 6; i++ {
		select {
		case <-deliveredCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for delivery #%d", i+1)
		}
	}
	// Give the drain goroutine a brief moment to finish any post-callback work.
	time.Sleep(50 * time.Millisecond)

	// Test push targeting webpush or all (no webhook) must report push_disabled
	// without calling push or touching subscriptions.
	resWebPush := n2.SendTest(ctx, u.ID, TestTargetWebPush, "", Note{Title: "Test", Kind: "test"})
	if len(resWebPush) != 1 || resWebPush[0].Channel != "webpush" || resWebPush[0].Status != store.DeliveryFailed || resWebPush[0].Reason != "push_disabled" {
		t.Fatalf("SendTest(webpush) = %+v, want failed/push_disabled", resWebPush)
	}
	resAll := n2.SendTest(ctx, u.ID, TestTargetAll, "", Note{Title: "Test", Kind: "test"})
	if len(resAll) != 1 || resAll[0].Status != store.DeliveryFailed || resAll[0].Reason != "push_disabled" {
		t.Fatalf("SendTest(all) = %+v, want failed/push_disabled", resAll)
	}

	if got := pushHTTPCalls.Load(); got != 0 {
		t.Fatalf("push transport was called %d time(s), want 0", got)
	}
	subs, err := st.PushSubscriptions(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 1 {
		t.Fatalf("PushSubscriptions after 6 notifications + test pushes = %d, want 1", len(subs))
	}
	// Verify failures counter is still 0: 4 subsequent failures must still keep
	// the subscription (only the 5th failure deletes it).
	for i := 0; i < 4; i++ {
		if err := st.MarkPushResult(ctx, subs[0].ID, subs[0].Version, false); err != nil {
			t.Fatal(err)
		}
	}
	subsAfter4, err := st.PushSubscriptions(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(subsAfter4) != 1 {
		t.Fatalf("subscription was deleted before 5 real failures (failures counter had been incremented while disabled)")
	}
}
