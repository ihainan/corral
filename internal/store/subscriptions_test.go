package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestSubscriptionSnapshotsDedupAndOrdering(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	ctx := context.Background()
	u1, err := s.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	u2, err := s.CreateUser(ctx, "bob", "Bob", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	// Host 1 reports Claude account acc-1 at T-10m.
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:      u1.ID,
		Provider:     "claude",
		AccountKey:   "acc-1",
		AccountLabel: "alice@example.com",
		Plan:         "Claude Max 20x",
		HostID:       10,
		HostName:     "dev-box-a",
		QuotaJSON:    json.RawMessage(`{"known":true,"five_hour":{"used":25,"resets_at":1800000000}}`),
		UpdatedAt:    now.Add(-10 * time.Minute).Unix(),
		SeenAt:       now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	// Host 2 reports the SAME Claude account acc-1 with a NEWER reading at T-2m -> deduplicates and updates quota + merges hosts.
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    u1.ID,
		Provider:   "claude",
		AccountKey: "acc-1",
		HostID:     20,
		HostName:   "dev-box-b",
		QuotaJSON:  json.RawMessage(`{"known":true,"five_hour":{"used":42,"resets_at":1800000000}}`),
		UpdatedAt:  now.Add(-2 * time.Minute).Unix(),
		SeenAt:     now.Add(1 * time.Second).Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	// Host 3 reports an OLDER cached reading for acc-1 (T-1h) -> must NOT overwrite newer quota, but DOES merge host into hosts list.
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    u1.ID,
		Provider:   "claude",
		AccountKey: "acc-1",
		HostID:     30,
		HostName:   "dev-box-c",
		QuotaJSON:  json.RawMessage(`{"known":true,"five_hour":{"used":5,"resets_at":1800000000}}`),
		UpdatedAt:  now.Add(-1 * time.Hour).Unix(),
		SeenAt:     now.Add(2 * time.Second).Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	list, err := s.ListSubscriptionSnapshots(ctx, u1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 deduplicated snapshot, got %d", len(list))
	}
	got := list[0]
	if got.HostID != 20 || got.HostName != "dev-box-b" {
		t.Errorf("expected latest host dev-box-b (20), got %s (%d)", got.HostName, got.HostID)
	}
	if got.AccountLabel != "alice@example.com" || got.Plan != "Claude Max 20x" {
		t.Errorf("expected preserved label and plan, got label=%q plan=%q", got.AccountLabel, got.Plan)
	}
	if len(got.Hosts) != 3 {
		t.Fatalf("expected 3 merged hosts, got %+v", got.Hosts)
	}
	if string(got.QuotaJSON) != `{"known":true,"five_hour":{"used":42,"resets_at":1800000000}}` {
		t.Errorf("older snapshot overwrote newer quota: %s", got.QuotaJSON)
	}

	// Cross-user isolation: bob sees nothing and cannot get alice's snapshot.
	bobList, err := s.ListSubscriptionSnapshots(ctx, u2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bobList) != 0 {
		t.Fatalf("expected 0 snapshots for bob, got %d", len(bobList))
	}
	if _, err := s.GetSubscriptionSnapshot(ctx, u2.ID, "claude", "acc-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user get, got %v", err)
	}
}

func TestSubscriptionRefreshCooldown(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	ctx := context.Background()
	u, err := s.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    u.ID,
		Provider:   "claude",
		AccountKey: "acc-1",
		HostID:     1,
		HostName:   "box",
		QuotaJSON:  json.RawMessage(`{"known":true}`),
		UpdatedAt:  now.Unix(),
		SeenAt:     now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	const cooldown = 300
	allowed, retry, nextAt, err := s.TryClaimSubscriptionRefresh(ctx, u.ID, "claude", "acc-1", cooldown)
	if err != nil || !allowed || retry != 0 || nextAt != now.Unix()+cooldown {
		t.Fatalf("first claim: allowed=%v retry=%d nextAt=%d err=%v", allowed, retry, nextAt, err)
	}

	// 2 minutes later: still blocked with 180s remaining.
	now = now.Add(2 * time.Minute)
	allowed, retry, nextAt, err = s.TryClaimSubscriptionRefresh(ctx, u.ID, "claude", "acc-1", cooldown)
	if err != nil || allowed || retry != 180 {
		t.Fatalf("second claim at +2m: allowed=%v retry=%d nextAt=%d err=%v", allowed, retry, nextAt, err)
	}

	// 4m59s after first claim: still blocked with 1s remaining.
	now = now.Add(2*time.Minute + 59*time.Second)
	allowed, retry, _, err = s.TryClaimSubscriptionRefresh(ctx, u.ID, "claude", "acc-1", cooldown)
	if err != nil || allowed || retry != 1 {
		t.Fatalf("third claim at +4m59s: allowed=%v retry=%d err=%v", allowed, retry, err)
	}

	// Exactly 5 minutes after first claim: allowed again.
	now = now.Add(1 * time.Second)
	allowed, retry, nextAt, err = s.TryClaimSubscriptionRefresh(ctx, u.ID, "claude", "acc-1", cooldown)
	if err != nil || !allowed || retry != 0 || nextAt != now.Unix()+cooldown {
		t.Fatalf("fourth claim at +5m: allowed=%v retry=%d nextAt=%d err=%v", allowed, retry, nextAt, err)
	}

	// ResetSubscriptionRefresh rolls back when claimedAt matches, and ignores mismatched claimedAt.
	claimedAt := nextAt - cooldown
	if err := s.ResetSubscriptionRefresh(ctx, u.ID, "claude", "acc-1", claimedAt-1, 0); err != nil {
		t.Fatal(err)
	}
	sn, err := s.GetSubscriptionSnapshot(ctx, u.ID, "claude", "acc-1")
	if err != nil || sn.LastRefreshAt != claimedAt {
		t.Fatalf("mismatched claimedAt should not reset: %+v err=%v", sn, err)
	}
	if err := s.ResetSubscriptionRefresh(ctx, u.ID, "claude", "acc-1", claimedAt, 0); err != nil {
		t.Fatal(err)
	}
	sn, err = s.GetSubscriptionSnapshot(ctx, u.ID, "claude", "acc-1")
	if err != nil || sn.LastRefreshAt != 0 {
		t.Fatalf("matching claimedAt should reset to 0: %+v err=%v", sn, err)
	}
	allowed, _, _, err = s.TryClaimSubscriptionRefresh(ctx, u.ID, "claude", "acc-1", cooldown)
	if err != nil || !allowed {
		t.Fatalf("claim immediately after reset should succeed: allowed=%v err=%v", allowed, err)
	}
}

func TestSubscriptionSnapshotsConcurrentUpsert(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return base }

	ctx := context.Background()
	u, err := s.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	const nHosts = 16
	const newestIdx = 9 // middle index so older & newer updates interleave freely
	newestUpdated := base.Unix() + 1000
	newestQuota := `{"known":true,"five_hour":{"used":88,"resets_at":1900000000}}`

	start := make(chan struct{})
	errCh := make(chan error, nHosts)
	var wg sync.WaitGroup
	wg.Add(nHosts)
	for i := 0; i < nHosts; i++ {
		go func(idx int) {
			defer wg.Done()
			<-start
			updatedAt := base.Unix() + int64(idx*10)
			quota := fmt.Sprintf(`{"known":true,"five_hour":{"used":%d,"resets_at":1900000000}}`, idx+1)
			label := ""
			plan := ""
			if idx == newestIdx {
				updatedAt = newestUpdated
				quota = newestQuota
				label = "newest@example.com"
				plan = "Claude Max 20x"
			}
			errCh <- s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
				OwnerID:      u.ID,
				Provider:     "claude",
				AccountKey:   "acc-concurrent",
				AccountLabel: label,
				Plan:         plan,
				HostID:       int64(100 + idx),
				HostName:     fmt.Sprintf("host-%02d", idx),
				QuotaJSON:    json.RawMessage(quota),
				UpdatedAt:    updatedAt,
				SeenAt:       base.Unix() + int64(idx),
			})
		}(i)
	}
	close(start)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent upsert failed: %v", err)
		}
	}

	got, err := s.GetSubscriptionSnapshot(ctx, u.ID, "claude", "acc-concurrent")
	if err != nil {
		t.Fatal(err)
	}
	if got.UpdatedAt != newestUpdated {
		t.Errorf("updated_at = %d, want newest %d", got.UpdatedAt, newestUpdated)
	}
	if string(got.QuotaJSON) != newestQuota {
		t.Errorf("quota = %s, want newest %s", got.QuotaJSON, newestQuota)
	}
	if got.HostID != int64(100+newestIdx) || got.HostName != fmt.Sprintf("host-%02d", newestIdx) {
		t.Errorf("primary host = %s (%d), want host-%02d (%d)", got.HostName, got.HostID, newestIdx, 100+newestIdx)
	}
	if got.AccountLabel != "newest@example.com" || got.Plan != "Claude Max 20x" {
		t.Errorf("label/plan = %q/%q, want newest@example.com / Claude Max 20x", got.AccountLabel, got.Plan)
	}
	if len(got.Hosts) != nHosts {
		t.Fatalf("expected all %d hosts merged without loss, got %d: %+v", nHosts, len(got.Hosts), got.Hosts)
	}
	seenHost := map[int64]bool{}
	for _, h := range got.Hosts {
		seenHost[h.HostID] = true
	}
	for i := 0; i < nHosts; i++ {
		if !seenHost[int64(100+i)] {
			t.Errorf("host %d was lost during concurrent merge", 100+i)
		}
	}
}

func TestEnsureSubscriptionHostPlaceholderAndPreserveExisting(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	u, err := s.CreateUser(ctx, "eve", "Eve", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.EnsureSubscriptionHost(ctx, u.ID, "opencode", "host:10", 10, "box-1"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSubscriptionSnapshot(ctx, u.ID, "opencode", "host:10")
	if err != nil {
		t.Fatal(err)
	}
	if got.UpdatedAt != 0 || string(got.QuotaJSON) != `{"known":false}` || got.HostName != "box-1" || len(got.Hosts) != 1 {
		t.Fatalf("unexpected placeholder: %+v", got)
	}

	// Upserting a real snapshot upgrades the placeholder cleanly.
	now = now.Add(2 * time.Minute)
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:      u.ID,
		Provider:     "opencode",
		AccountKey:   "host:10",
		AccountLabel: "Default",
		Plan:         "OpenCode Go",
		HostID:       10,
		HostName:     "box-1",
		QuotaJSON:    json.RawMessage(`{"known":true,"weekly":{"used":36,"resets_at":1795996800}}`),
		UpdatedAt:    now.Unix(),
		SeenAt:       now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	// Subsequent EnsureSubscriptionHost must not overwrite quota or updated_at, while still merging hosts.
	now = now.Add(5 * time.Minute)
	if err := s.EnsureSubscriptionHost(ctx, u.ID, "opencode", "host:10", 11, "box-2"); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetSubscriptionSnapshot(ctx, u.ID, "opencode", "host:10")
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != "OpenCode Go" || got.UpdatedAt == 0 || len(got.Hosts) != 2 {
		t.Fatalf("EnsureSubscriptionHost clobbered existing snapshot: %+v", got)
	}

	// Workspace-keyed snapshot referencing host 20 prevents EnsureSubscriptionHost("host:20") from recreating a placeholder.
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:      u.ID,
		Provider:     "opencode",
		AccountKey:   "ws:0123456789abcdef",
		AccountLabel: "box-20",
		Plan:         "OpenCode Go",
		HostID:       20,
		HostName:     "box-20",
		QuotaJSON:    json.RawMessage(`{"known":true,"weekly":{"used":12,"resets_at":1795996800}}`),
		UpdatedAt:    now.Unix(),
		SeenAt:       now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureSubscriptionHost(ctx, u.ID, "opencode", "host:20", 20, "box-20"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSubscriptionSnapshot(ctx, u.ID, "opencode", "host:20"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected no host:20 placeholder when ws:* already owns host 20, got err=%v", err)
	}
	if err := s.DeleteSubscriptionSnapshot(ctx, u.ID, "opencode", "host:10"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSubscriptionSnapshot(ctx, u.ID, "opencode", "host:10"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected host:10 deleted, got err=%v", err)
	}
}

// Fix2 Item 5 [P1]: Per-(user, host, provider) durable cooldown claim in SQLite.
// Fails on 0f4911c.
func TestSubscriptionHostCooldownClaim(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	u1, err := s.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	u2, err := s.CreateUser(ctx, "bob", "Bob", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	// First claim succeeds.
	ok, retry, nextAt, err := s.TryClaimSubscriptionHostRefresh(ctx, u1.ID, 10, "opencode", 300)
	if err != nil || !ok || retry != 0 || nextAt != now.Unix()+300 {
		t.Fatalf("first host claim: ok=%v retry=%d next=%d err=%v", ok, retry, nextAt, err)
	}
	// Second claim on same (user, host, provider) within cooldown is blocked.
	now = now.Add(60 * time.Second)
	ok, retry, nextAt, err = s.TryClaimSubscriptionHostRefresh(ctx, u1.ID, 10, "opencode", 300)
	if err != nil || ok || retry != 240 || nextAt != now.Unix()+240 {
		t.Fatalf("second host claim should be blocked: ok=%v retry=%d next=%d err=%v", ok, retry, nextAt, err)
	}
	// Different host or different user is independent.
	if ok, _, _, err := s.TryClaimSubscriptionHostRefresh(ctx, u1.ID, 11, "opencode", 300); err != nil || !ok {
		t.Fatalf("different host should be allowed: ok=%v err=%v", ok, err)
	}
	if ok, _, _, err := s.TryClaimSubscriptionHostRefresh(ctx, u2.ID, 10, "opencode", 300); err != nil || !ok {
		t.Fatalf("different user should be allowed: ok=%v err=%v", ok, err)
	}
	// After cooldown elapses, claim succeeds again.
	now = now.Add(240 * time.Second)
	if ok, _, _, err := s.TryClaimSubscriptionHostRefresh(ctx, u1.ID, 10, "opencode", 300); err != nil || !ok {
		t.Fatalf("after cooldown should be allowed: ok=%v err=%v", ok, err)
	}
}

func TestMergeSubscriptionHostsDeterministicTieBreak(t *testing.T) {
	seenAt := time.Now().Unix()
	existing := []SubscriptionHost{
		{HostID: 40, HostName: "same-box", SeenAt: seenAt},
		{HostID: 10, HostName: "same-box", SeenAt: seenAt},
		{HostID: 30, HostName: "same-box", SeenAt: seenAt},
		{HostID: 20, HostName: "same-box", SeenAt: seenAt},
	}
	wantIDs := []int64{10, 20, 30, 40, 50}
	for round := 0; round < 30; round++ {
		got := mergeSubscriptionHosts(existing, 50, "same-box", seenAt)
		if len(got) != len(wantIDs) {
			t.Fatalf("round %d: len=%d, want %d", round, len(got), len(wantIDs))
		}
		for i, want := range wantIDs {
			if got[i].HostID != want {
				t.Fatalf("round %d: host[%d].HostID=%d, want %d (full=%+v)", round, i, got[i].HostID, want, got)
			}
		}
	}
}

func TestSubscriptionHiddenPersistenceAndIsolation(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	alice, err := s.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := s.CreateUser(ctx, "bob", "Bob", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    alice.ID,
		Provider:   "claude",
		AccountKey: "acc-hide-1",
		HostID:     10,
		HostName:   "dev-1",
		QuotaJSON:  json.RawMessage(`{"known":true,"five_hour":{"used":20,"resets_at":1900000000}}`),
		UpdatedAt:  now.Unix(),
		SeenAt:     now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	// Cross-user isolation: bob cannot hide alice's snapshot.
	if _, err := s.SetSubscriptionHidden(ctx, bob.ID, "claude", "acc-hide-1", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob hiding alice's snapshot: got %v, want ErrNotFound", err)
	}
	// Missing snapshot returns ErrNotFound.
	if _, err := s.SetSubscriptionHidden(ctx, alice.ID, "claude", "missing", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hiding missing snapshot: got %v, want ErrNotFound", err)
	}

	// Hide alice's snapshot.
	now = now.Add(30 * time.Second)
	hiddenAt := now.Unix()
	updated, err := s.SetSubscriptionHidden(ctx, alice.ID, "claude", "acc-hide-1", true)
	if err != nil {
		t.Fatal(err)
	}
	if updated.HiddenAt != hiddenAt {
		t.Fatalf("HiddenAt = %d, want %d", updated.HiddenAt, hiddenAt)
	}

	// Subsequent UpsertSubscriptionSnapshot and EnsureSubscriptionHost MUST preserve hidden_at.
	now = now.Add(60 * time.Second)
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    alice.ID,
		Provider:   "claude",
		AccountKey: "acc-hide-1",
		HostID:     10,
		HostName:   "dev-1",
		QuotaJSON:  json.RawMessage(`{"known":true,"five_hour":{"used":55,"resets_at":1900000000}}`),
		UpdatedAt:  now.Unix(),
		SeenAt:     now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureSubscriptionHost(ctx, alice.ID, "claude", "acc-hide-1", 10, "dev-1"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "claude", "acc-hide-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.HiddenAt != hiddenAt {
		t.Fatalf("upsert/ensure reset HiddenAt: got %d, want %d", got.HiddenAt, hiddenAt)
	}
	if string(got.QuotaJSON) != `{"known":true,"five_hour":{"used":55,"resets_at":1900000000}}` {
		t.Fatalf("quota was not updated while preserving hidden_at: %s", got.QuotaJSON)
	}

	// ListSubscriptionSnapshots also populates HiddenAt.
	list, err := s.ListSubscriptionSnapshots(ctx, alice.ID)
	if err != nil || len(list) != 1 || list[0].HiddenAt != hiddenAt {
		t.Fatalf("ListSubscriptionSnapshots hidden_at mismatch: list=%+v err=%v", list, err)
	}

	// Unhide restores HiddenAt to 0 and strictly increments HiddenUpdatedAt even within the same second.
	firstRev := updated.HiddenUpdatedAt
	if firstRev <= 0 {
		t.Fatalf("expected positive HiddenUpdatedAt on hide, got %d", firstRev)
	}
	unhidden, err := s.SetSubscriptionHidden(ctx, alice.ID, "claude", "acc-hide-1", false)
	if err != nil {
		t.Fatal(err)
	}
	if unhidden.HiddenAt != 0 {
		t.Fatalf("unhidden HiddenAt = %d, want 0", unhidden.HiddenAt)
	}
	if unhidden.HiddenUpdatedAt <= firstRev {
		t.Fatalf("unhide HiddenUpdatedAt = %d, want > %d", unhidden.HiddenUpdatedAt, firstRev)
	}
	rehidden, err := s.SetSubscriptionHidden(ctx, alice.ID, "claude", "acc-hide-1", true)
	if err != nil {
		t.Fatal(err)
	}
	if rehidden.HiddenUpdatedAt <= unhidden.HiddenUpdatedAt {
		t.Fatalf("rehide HiddenUpdatedAt = %d, want > %d", rehidden.HiddenUpdatedAt, unhidden.HiddenUpdatedAt)
	}
}

func TestSubscriptionPromotePlaceholderAndSignedOutWatermark(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	alice, err := s.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Placeholder hidden during first refresh -> promoted ws:* inherits hidden state.
	if err := s.EnsureSubscriptionHost(ctx, alice.ID, "opencode", "host:10", 10, "box-1"); err != nil {
		t.Fatal(err)
	}
	hid, err := s.SetSubscriptionHidden(ctx, alice.ID, "opencode", "host:10", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    alice.ID,
		Provider:   "opencode",
		AccountKey: "ws:abc",
		HostID:     10,
		HostName:   "box-1",
		QuotaJSON:  json.RawMessage(`{"known":true}`),
		UpdatedAt:  now.Unix(),
		SeenAt:     now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.PromoteSubscriptionPlaceholder(ctx, alice.ID, "opencode", "host:10", "ws:abc"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "opencode", "host:10"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("host:10 placeholder must be deleted after promotion, got err=%v", err)
	}
	ws, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "opencode", "ws:abc")
	if err != nil {
		t.Fatal(err)
	}
	if ws.HiddenAt != hid.HiddenAt || ws.HiddenUpdatedAt != hid.HiddenUpdatedAt {
		t.Fatalf("promoted ws:abc lost hidden state: got (%d,%d), want (%d,%d)", ws.HiddenAt, ws.HiddenUpdatedAt, hid.HiddenAt, hid.HiddenUpdatedAt)
	}

	// 2. Untouched placeholder must NOT clobber an already-hidden ws:abc.
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    alice.ID,
		Provider:   "opencode",
		AccountKey: "host:10",
		HostID:     10,
		HostName:   "box-1",
		QuotaJSON:  json.RawMessage(`{"known":false}`),
		UpdatedAt:  0,
		SeenAt:     now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.PromoteSubscriptionPlaceholder(ctx, alice.ID, "opencode", "host:10", "ws:abc"); err != nil {
		t.Fatal(err)
	}
	ws2, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "opencode", "ws:abc")
	if err != nil {
		t.Fatal(err)
	}
	if ws2.HiddenAt != hid.HiddenAt || ws2.HiddenUpdatedAt != hid.HiddenUpdatedAt {
		t.Fatalf("untouched placeholder clobbered hidden ws:abc: got (%d,%d), want (%d,%d)", ws2.HiddenAt, ws2.HiddenUpdatedAt, hid.HiddenAt, hid.HiddenUpdatedAt)
	}

	// 3. Per-host signed_out_at persists alongside last_refresh_at without clobbering it.
	allowed, _, _, err := s.TryClaimSubscriptionHostRefresh(ctx, alice.ID, 10, "codex", 300)
	if err != nil || !allowed {
		t.Fatalf("TryClaimSubscriptionHostRefresh failed: allowed=%v err=%v", allowed, err)
	}
	refreshAt, err := s.GetSubscriptionHostRefreshAt(ctx, alice.ID, 10, "codex")
	if err != nil || refreshAt != now.Unix() {
		t.Fatalf("GetSubscriptionHostRefreshAt = %d, want %d (err=%v)", refreshAt, now.Unix(), err)
	}
	if err := s.SetSubscriptionHostSignedOutAt(ctx, alice.ID, 10, "codex", now.Unix()+50); err != nil {
		t.Fatal(err)
	}
	wm, err := s.GetSubscriptionHostSignedOutAt(ctx, alice.ID, 10, "codex")
	if err != nil || wm != now.Unix()+50 {
		t.Fatalf("GetSubscriptionHostSignedOutAt = %d, want %d (err=%v)", wm, now.Unix()+50, err)
	}
	refreshAtAfter, err := s.GetSubscriptionHostRefreshAt(ctx, alice.ID, 10, "codex")
	if err != nil || refreshAtAfter != refreshAt {
		t.Fatalf("SetSubscriptionHostSignedOutAt clobbered last_refresh_at: got %d, want %d", refreshAtAfter, refreshAt)
	}
	if err := s.SetSubscriptionHostSignedOutAt(ctx, alice.ID, 10, "codex", 0); err != nil {
		t.Fatal(err)
	}
	wmCleared, err := s.GetSubscriptionHostSignedOutAt(ctx, alice.ID, 10, "codex")
	if err != nil || wmCleared != 0 {
		t.Fatalf("cleared signed_out_at = %d, want 0 (err=%v)", wmCleared, err)
	}
}

func TestPruneSubscriptionHostSingleAndMultiHost(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	alice, err := s.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := s.CreateUser(ctx, "bob", "Bob", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	// Single-host Claude snapshot on host 10.
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    alice.ID,
		Provider:   "claude",
		AccountKey: "single-host-acc",
		HostID:     10,
		HostName:   "gpu-1",
		QuotaJSON:  json.RawMessage(`{"known":true}`),
		UpdatedAt:  now.Unix(),
		SeenAt:     now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	// Multi-host Claude snapshot seen on host 20 (primary) and host 30.
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    alice.ID,
		Provider:   "claude",
		AccountKey: "multi-host-acc",
		HostID:     30,
		HostName:   "gpu-3",
		QuotaJSON:  json.RawMessage(`{"known":true}`),
		UpdatedAt:  now.Add(-5 * time.Minute).Unix(),
		SeenAt:     now.Add(-5 * time.Minute).Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    alice.ID,
		Provider:   "claude",
		AccountKey: "multi-host-acc",
		HostID:     20,
		HostName:   "gpu-2",
		QuotaJSON:  json.RawMessage(`{"known":true}`),
		UpdatedAt:  now.Unix(),
		SeenAt:     now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	// Another provider (codex) on host 10 must not be touched by pruning claude.
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    alice.ID,
		Provider:   "codex",
		AccountKey: "host:10",
		HostID:     10,
		HostName:   "gpu-1",
		QuotaJSON:  json.RawMessage(`{"known":true}`),
		UpdatedAt:  now.Unix(),
		SeenAt:     now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	// Pruning host 10 for bob does nothing and leaves alice intact.
	changed, err := s.PruneSubscriptionHost(ctx, bob.ID, "claude", 10)
	if err != nil || changed {
		t.Fatalf("bob prune should not change anything: changed=%v err=%v", changed, err)
	}

	// Pruning host 10 for alice/claude deletes single-host-acc, keeps codex and multi-host-acc.
	changed, err = s.PruneSubscriptionHost(ctx, alice.ID, "claude", 10)
	if err != nil || !changed {
		t.Fatalf("prune host 10: changed=%v err=%v", changed, err)
	}
	if _, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "claude", "single-host-acc"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("single-host-acc should be deleted, got err=%v", err)
	}
	if _, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "codex", "host:10"); err != nil {
		t.Fatalf("codex on host 10 should remain intact, got err=%v", err)
	}

	// Pruning primary host 20 from multi-host-acc keeps row and promotes host 30 (gpu-3).
	changed, err = s.PruneSubscriptionHost(ctx, alice.ID, "claude", 20)
	if err != nil || !changed {
		t.Fatalf("prune host 20: changed=%v err=%v", changed, err)
	}
	multi, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "claude", "multi-host-acc")
	if err != nil {
		t.Fatalf("multi-host-acc should survive pruning host 20: %v", err)
	}
	if multi.HostID != 30 || multi.HostName != "gpu-3" {
		t.Fatalf("expected promoted host 30/gpu-3, got %d/%q", multi.HostID, multi.HostName)
	}
	if len(multi.Hosts) != 1 || multi.Hosts[0].HostID != 30 {
		t.Fatalf("expected only host 30 remaining, got %+v", multi.Hosts)
	}

	// Pruning the last remaining host 30 deletes multi-host-acc.
	changed, err = s.PruneSubscriptionHost(ctx, alice.ID, "claude", 30)
	if err != nil || !changed {
		t.Fatalf("prune host 30: changed=%v err=%v", changed, err)
	}
	if _, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "claude", "multi-host-acc"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("multi-host-acc should be deleted after pruning last host, got err=%v", err)
	}
}

func TestPruneCodexHostOnSignOutBlocksStaleUpsert(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	alice, err := s.CreateUser(ctx, "alice", "Alice", "hash", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	snapUpdated := now.Unix() + 25
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    alice.ID,
		Provider:   "codex",
		AccountKey: "host:10",
		HostID:     10,
		HostName:   "codex-10",
		QuotaJSON:  json.RawMessage(`{"known":true,"weekly":{"used":40,"resets_at":1900000000}}`),
		UpdatedAt:  snapUpdated,
		SeenAt:     now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	// Another host's Codex snapshot must stay untouched.
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    alice.ID,
		Provider:   "codex",
		AccountKey: "host:20",
		HostID:     20,
		HostName:   "codex-20",
		QuotaJSON:  json.RawMessage(`{"known":true,"weekly":{"used":10,"resets_at":1900000000}}`),
		UpdatedAt:  now.Unix(),
		SeenAt:     now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	// Atomically prune host 10 and persist watermark = max(nowUnix, maxUpdatedAt).
	wm, pruned, err := s.PruneCodexHostOnSignOut(ctx, alice.ID, 10, now.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if !pruned {
		t.Fatalf("expected pruned=true for host 10")
	}
	if wm != snapUpdated {
		t.Fatalf("watermark = %d, want max(now=%d, snapUpdated=%d) = %d", wm, now.Unix(), snapUpdated, snapUpdated)
	}
	if _, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "codex", "host:10"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("host:10 should be deleted after PruneCodexHostOnSignOut, got err=%v", err)
	}
	if _, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "codex", "host:20"); err != nil {
		t.Fatalf("host:20 must remain intact: %v", err)
	}

	// Simulate an interleaved stale poll that already passed in-memory checks
	// before sign-out and now enters UpsertSubscriptionSnapshot concurrently.
	var wg sync.WaitGroup
	staleTimestamps := []int64{snapUpdated - 100, snapUpdated - 1, snapUpdated}
	for _, ts := range staleTimestamps {
		wg.Add(1)
		go func(u int64) {
			defer wg.Done()
			if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
				OwnerID:    alice.ID,
				Provider:   "codex",
				AccountKey: "host:10",
				HostID:     10,
				HostName:   "codex-10",
				QuotaJSON:  json.RawMessage(`{"known":true,"weekly":{"used":40,"resets_at":1900000000}}`),
				UpdatedAt:  u,
				SeenAt:     now.Unix(),
			}); err != nil {
				t.Errorf("stale upsert(%d) returned error: %v", u, err)
			}
		}(ts)
	}
	wg.Wait()

	if _, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "codex", "host:10"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale UpsertSubscriptionSnapshot resurrected pruned codex snapshot: err=%v", err)
	}
	gotWM, err := s.GetSubscriptionHostSignedOutAt(ctx, alice.ID, 10, "codex")
	if err != nil || gotWM != wm {
		t.Fatalf("signed_out_at = %d, want %d (err=%v)", gotWM, wm, err)
	}

	// A strictly newer post-relogin snapshot clears signed_out_at and writes atomically.
	newerTS := wm + 1
	if err := s.UpsertSubscriptionSnapshot(ctx, SubscriptionSnapshot{
		OwnerID:    alice.ID,
		Provider:   "codex",
		AccountKey: "host:10",
		HostID:     10,
		HostName:   "codex-10",
		QuotaJSON:  json.RawMessage(`{"known":true,"weekly":{"used":5,"resets_at":1900000000}}`),
		UpdatedAt:  newerTS,
		SeenAt:     newerTS,
	}); err != nil {
		t.Fatal(err)
	}
	restored, err := s.GetSubscriptionSnapshot(ctx, alice.ID, "codex", "host:10")
	if err != nil {
		t.Fatalf("expected restored snapshot after relogin: %v", err)
	}
	if restored.UpdatedAt != newerTS {
		t.Fatalf("restored UpdatedAt = %d, want %d", restored.UpdatedAt, newerTS)
	}
	clearedWM, err := s.GetSubscriptionHostSignedOutAt(ctx, alice.ID, 10, "codex")
	if err != nil || clearedWM != 0 {
		t.Fatalf("signed_out_at after relogin = %d, want 0 (err=%v)", clearedWM, err)
	}
}
