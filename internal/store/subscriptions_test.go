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
