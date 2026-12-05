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

	// Save encrypted webhook config
	cfg := &WebhookConfig{
		UserID:       u.ID,
		Channel:      "dingtalk",
		DisplayURL:   "https://oapi.dingtalk.com/robot/send?access_token=••••1234",
		EndpointBase: "https://oapi.dingtalk.com/robot/send",
		HasSecret:    true,
		Ciphertext:   []byte("ct-v1"),
		WrappedKey:   []byte("wk-v1"),
		KeyID:        "kid-1",
	}
	if err := st.SaveWebhookConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	got, err = st.WebhookConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasSaved || got.Channel != "dingtalk" || !got.HasSecret || !bytes.Equal(got.Ciphertext, []byte("ct-v1")) || got.KeyID != "kid-1" {
		t.Fatalf("saved WebhookConfigOf = %+v", got)
	}

	// Keep-secret update succeeds when snapshot matches and preserves ciphertext.
	got.DisplayURL = "https://oapi.dingtalk.com/robot/send?access_token=••••5678"
	if err := st.SaveWebhookConfigKeepSecret(ctx, got, "dingtalk", "https://oapi.dingtalk.com/robot/send", true); err != nil {
		t.Fatalf("SaveWebhookConfigKeepSecret failed: %v", err)
	}
	// Conflict when expected endpoint_base does not match.
	if err := st.SaveWebhookConfigKeepSecret(ctx, got, "dingtalk", "https://other.example/hook", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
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
	if !bytes.Equal(afterRekey.Ciphertext, []byte("ct-v2")) || afterRekey.KeyID != "kid-2" {
		t.Fatalf("after rekey = %+v", afterRekey)
	}

	// Delete removes the row.
	if err := st.DeleteWebhookConfig(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	gone, err := st.WebhookConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gone.HasSaved {
		t.Fatalf("expected deleted webhook config, got %+v", gone)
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
