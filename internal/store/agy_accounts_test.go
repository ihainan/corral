package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestAgyAccountsStoreLifecycle(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	ctx := context.Background()

	u1, err := s.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	u2, err := s.CreateUser(ctx, "bob", "Bob", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	owner1, owner2 := u1.ID, u2.ID

	// 1. Host auth state uses baseline verified_since=1 on initial discovery,
	//    preserves verified_since when email unchanged, resets to now on real
	//    switch (upgrading prior unknown session rows) or sign-out->sign-in,
	//    and self-heals single-account verified_since > 1 back to 1.
	st1, err := s.UpsertAgyHostAuthState(ctx, owner1, 10, "Alice@Example.com", false, "sig-a")
	if err != nil {
		t.Fatal(err)
	}
	if st1.ActiveEmail != "Alice@Example.com" || st1.SignedOut || st1.VerifiedSince != 1 {
		t.Fatalf("unexpected initial host auth state (want verified_since=1): %+v", st1)
	}
	firstVerified := st1.VerifiedSince

	now = now.Add(5 * time.Minute)
	st2, err := s.UpsertAgyHostAuthState(ctx, owner1, 10, "alice@example.com", false, "")
	if err != nil {
		t.Fatal(err)
	}
	if st2.VerifiedSince != firstVerified || st2.TokenSig != "sig-a" {
		t.Fatalf("expected verified_since=%d and preserved token_sig=sig-a, got %+v", firstVerified, st2)
	}

	// Seed an unknown session row before switching Alice -> Bob; switch must
	// upgrade it to confirmed Alice@Example.com and set verified_since=now.
	const preSwitchSID = "99999999-9999-4999-8999-999999999999"
	if err := s.UpsertAgySessionAccount(ctx, AgySessionAccount{
		OwnerID: owner1, HostID: 10, SID: preSwitchSID, AuthPID: 500, StartTicks: 50, State: "unknown",
	}); err != nil {
		t.Fatal(err)
	}

	now = now.Add(2 * time.Minute)
	st3, err := s.UpsertAgyHostAuthState(ctx, owner1, 10, "bob@example.com", false, "sig-b")
	if err != nil {
		t.Fatal(err)
	}
	if st3.ActiveEmail != "bob@example.com" || st3.VerifiedSince != now.Unix() || st3.TokenSig != "sig-b" {
		t.Fatalf("expected reset verified_since on switch to bob, got %+v", st3)
	}
	upgraded, err := s.GetAgySessionAccount(ctx, owner1, 10, preSwitchSID)
	if err != nil || upgraded.State != "confirmed" || upgraded.AccountEmail != "alice@example.com" {
		t.Fatalf("expected pre-switch unknown row upgraded to confirmed alice@example.com, got rec=%+v err=%v", upgraded, err)
	}
	_ = s.DeleteAgySessionAccount(ctx, owner1, 10, preSwitchSID)

	// Self-healing: when only Bob (no other acct:* snapshot) exists, repeating
	// Bob heals verified_since > 1 back to baseline 1.
	now = now.Add(1 * time.Minute)
	stHeal, err := s.UpsertAgyHostAuthState(ctx, owner1, 10, "bob@example.com", false, "sig-b2")
	if err != nil {
		t.Fatal(err)
	}
	if stHeal.VerifiedSince != 1 {
		t.Fatalf("expected single-account self-heal verified_since=1, got %+v", stHeal)
	}

	// Transition A -> signed_out -> B upgrades pre-signout unknown rows to A
	// AND preserves verified_since > 1 even without subscription_snapshots for A.
	const preSignOutSID = "88888888-8888-4888-8888-888888888888"
	if err := s.UpsertAgySessionAccount(ctx, AgySessionAccount{
		OwnerID: owner1, HostID: 10, SID: preSignOutSID, AuthPID: 600, StartTicks: 60, State: "unknown",
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(1 * time.Minute)
	st4, err := s.UpsertAgyHostAuthState(ctx, owner1, 10, "", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if !st4.SignedOut || st4.ActiveEmail != "" || st4.VerifiedSince != 0 {
		t.Fatalf("expected signed_out state, got %+v", st4)
	}
	upgradedSO, err := s.GetAgySessionAccount(ctx, owner1, 10, preSignOutSID)
	if err != nil || upgradedSO.State != "confirmed" || upgradedSO.AccountEmail != "bob@example.com" {
		t.Fatalf("expected pre-signout unknown row upgraded to confirmed bob@example.com, got rec=%+v err=%v", upgradedSO, err)
	}

	// Transition from signed_out -> signed_in (carol) resets verified_since to now,
	// and repeating carol must NOT self-heal to 1 while confirmed bob session exists.
	now = now.Add(1 * time.Minute)
	st5, err := s.UpsertAgyHostAuthState(ctx, owner1, 10, "carol@example.com", false, "sig-c1")
	if err != nil {
		t.Fatal(err)
	}
	if st5.SignedOut || st5.VerifiedSince != now.Unix() {
		t.Fatalf("expected signed_out->signed_in verified_since=%d, got %+v", now.Unix(), st5)
	}
	carolVerified := st5.VerifiedSince
	if hasOther, err := s.HasOtherConfirmedAgySessionEmail(ctx, owner1, 10, "carol@example.com"); err != nil || !hasOther {
		t.Fatalf("expected HasOtherConfirmedAgySessionEmail=true, got %v err=%v", hasOther, err)
	}
	now = now.Add(1 * time.Minute)
	st5Repeat, err := s.UpsertAgyHostAuthState(ctx, owner1, 10, "carol@example.com", false, "sig-c2")
	if err != nil {
		t.Fatal(err)
	}
	if st5Repeat.VerifiedSince != carolVerified {
		t.Fatalf("expected verified_since=%d preserved (not self-healed to 1) while confirmed bob session exists, got %+v", carolVerified, st5Repeat)
	}
	_ = s.DeleteAgySessionAccount(ctx, owner1, 10, preSignOutSID)

	// Sign out again so the ListAgyHostAuthStates assertion below matches.
	now = now.Add(1 * time.Minute)
	_, err = s.UpsertAgyHostAuthState(ctx, owner1, 10, "", true, "")
	if err != nil {
		t.Fatal(err)
	}

	allAuth, err := s.ListAgyHostAuthStates(ctx, owner1)
	if err != nil || len(allAuth) != 1 || !allAuth[10].SignedOut {
		t.Fatalf("ListAgyHostAuthStates: err=%v map=%+v", err, allAuth)
	}

	// 2. Session accounts CRUD + owner isolation.
	if err := s.UpsertAgySessionAccount(ctx, AgySessionAccount{
		OwnerID:      owner1,
		HostID:       10,
		SID:          "11111111-1111-4111-8111-111111111111",
		AuthPID:      4200,
		StartTicks:   998877,
		AccountEmail: "alice@example.com",
		State:        "confirmed",
		SharedServer: true,
	}); err != nil {
		t.Fatal(err)
	}
	gotSess, err := s.GetAgySessionAccount(ctx, owner1, 10, "11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	if gotSess.AuthPID != 4200 || gotSess.StartTicks != 998877 || gotSess.AccountEmail != "alice@example.com" || gotSess.State != "confirmed" || !gotSess.SharedServer {
		t.Fatalf("unexpected session account: %+v", gotSess)
	}
	if _, err := s.GetAgySessionAccount(ctx, owner2, 10, "11111111-1111-4111-8111-111111111111"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected cross-owner ErrNotFound, got %v", err)
	}
	if err := s.DeleteAgySessionAccount(ctx, owner1, 10, "11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAgySessionAccount(ctx, owner1, 10, "11111111-1111-4111-8111-111111111111"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}

	// 3. Per-account cooldown + max 3 distinct accounts per host per 15 minutes.
	const cd int64 = 900
	for i, key := range []string{"acct:a@example.com", "acct:b@example.com", "acct:c@example.com"} {
		now = now.Add(10 * time.Second)
		ok, retry, _, err := s.TryClaimAgyAccountRefresh(ctx, owner1, 10, key, cd, 3)
		if err != nil || !ok || retry != 0 {
			t.Fatalf("claim #%d (%s) failed: ok=%v retry=%d err=%v", i+1, key, ok, retry, err)
		}
	}
	// Repeating a@example.com within 15m is blocked.
	ok, retry, _, err := s.TryClaimAgyAccountRefresh(ctx, owner1, 10, "acct:a@example.com", cd, 3)
	if err != nil || ok || retry <= 0 {
		t.Fatalf("expected repeat claim blocked, got ok=%v retry=%d err=%v", ok, retry, err)
	}
	// 4th distinct account within 15m is blocked by maxDistinct=3.
	ok, retry, nextAt, err := s.TryClaimAgyAccountRefresh(ctx, owner1, 10, "acct:d@example.com", cd, 3)
	if err != nil || ok || retry <= 0 || nextAt <= now.Unix() {
		t.Fatalf("expected 4th distinct account blocked, got ok=%v retry=%d nextAt=%d err=%v", ok, retry, nextAt, err)
	}
	capNext, err := s.GetAgyHostDistinctRefreshCapNextAt(ctx, owner1, 10, "acct:d@example.com", cd, 3)
	if err != nil || capNext != nextAt {
		t.Fatalf("capNext=%d want=%d err=%v", capNext, nextAt, err)
	}
	// After oldest expires (>15m), 4th distinct account is allowed.
	now = now.Add(16 * time.Minute)
	ok, _, _, err = s.TryClaimAgyAccountRefresh(ctx, owner1, 10, "acct:d@example.com", cd, 3)
	if err != nil || !ok {
		t.Fatalf("expected 4th account allowed after window expiry, got ok=%v err=%v", ok, err)
	}

	// 4. PruneAgyHostPlaceholder deletes host:<id> but preserves acct:<email>.
	for _, k := range []string{"host:10", "acct:alice@example.com"} {
		if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
			OwnerID: owner1, Provider: "agy", AccountKey: k, HostID: 10, HostName: "box",
			QuotaJSON: json.RawMessage(`{"known":true}`), UpdatedAt: now.Unix(), SeenAt: now.Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	pruned, err := s.PruneAgyHostPlaceholder(ctx, owner1, 10)
	if err != nil || !pruned {
		t.Fatalf("PruneAgyHostPlaceholder: pruned=%v err=%v", pruned, err)
	}
	if _, err := s.GetSubscriptionSnapshot(ctx, owner1, "agy", "host:10"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected host:10 deleted, got %v", err)
	}
	if _, err := s.GetSubscriptionSnapshot(ctx, owner1, "agy", "acct:alice@example.com"); err != nil {
		t.Fatalf("expected acct:alice@example.com preserved, got %v", err)
	}
}
