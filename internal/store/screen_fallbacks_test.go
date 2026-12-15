package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestScreenFallbacksUpsertDailyUsersPruneAndClear(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer s.Close()

	base := time.Now().UTC().Truncate(24 * time.Hour).Add(10 * time.Hour)
	now := base
	s.now = func() time.Time { return now }
	day0 := base.Format("2006-01-02")
	dayMinus1 := base.Add(-24 * time.Hour).Format("2006-01-02")
	dayMinus2 := base.Add(-48 * time.Hour).Format("2006-01-02")

	u1, err := s.CreateUser(ctx, "u1", "User 1", "hash1", RoleAdmin)
	if err != nil {
		t.Fatalf("CreateUser u1: %v", err)
	}
	u2, err := s.CreateUser(ctx, "u2", "User 2", "hash2", RoleMember)
	if err != nil {
		t.Fatalf("CreateUser u2: %v", err)
	}

	const maxAge = 90 * 24 * time.Hour

	// 1. First upsert creates a new shape with fail_index, daily count, and user count.
	res, err := s.RecordScreenFallbacks(ctx, []ScreenFallbackUpsert{
		{
			ShapeHash:     "aaaa000000000001",
			Agent:         "claude",
			AgentVersion:  "2.1.340",
			Rule:          "review_bad_tail",
			FailLine:      9,
			FailIndex:     1,
			FailShape:     "AAAA AAAA 9999",
			ShapesJSON:    `["❯ 9# AAAAAA AAAAAAA","AAAA AAAA 9999"]`,
			Lines:         10,
			FirstSeenAtMs: base.Add(-24 * time.Hour).UnixMilli(),
			LastSeenAtMs:  base.Add(-24 * time.Hour).UnixMilli(),
			DeltaCount:    3,
			DailyDeltas:   map[string]int64{dayMinus1: 3},
			Users:         map[int64]int64{u1.ID: base.Add(-24 * time.Hour).UnixMilli()},
			LastUserID:    u1.ID,
			LastHostID:    10,
			LastHostName:  "gpu-01",
		},
	})
	if err != nil {
		t.Fatalf("RecordScreenFallbacks 1: %v", err)
	}
	if len(res) != 1 || !res[0].WasNew || res[0].HitCount != 3 || res[0].NotifiedMilestone != 0 {
		t.Fatalf("res1 = %+v, want WasNew=true HitCount=3 NotifiedMilestone=0", res)
	}

	// ListPendingScreenFallbackAlerts returns unnotified rows.
	pend, err := s.ListPendingScreenFallbackAlerts(ctx, now, maxAge)
	if err != nil || len(pend) != 1 || pend[0].ShapeHash != "aaaa000000000001" || pend[0].HitCount != 3 {
		t.Fatalf("ListPendingScreenFallbackAlerts = (%+v, %v)", pend, err)
	}

	// Update notified milestone to 1 -> no longer pending.
	updated, err := s.UpdateScreenFallbackNotifiedMilestones(ctx, map[string]int64{"aaaa000000000001": 1})
	if err != nil || !updated["aaaa000000000001"] {
		t.Fatalf("UpdateScreenFallbackNotifiedMilestones = (%+v, %v)", updated, err)
	}
	// Re-updating to the same milestone affects 0 rows.
	updatedAgain, err := s.UpdateScreenFallbackNotifiedMilestones(ctx, map[string]int64{"aaaa000000000001": 1})
	if err != nil || len(updatedAgain) != 0 {
		t.Fatalf("idempotent milestone update = (%+v, %v), want empty map", updatedAgain, err)
	}
	pend, err = s.ListPendingScreenFallbackAlerts(ctx, now, maxAge)
	if err != nil || len(pend) != 0 {
		t.Fatalf("after milestone=1, pending = (%+v, %v), want empty", pend, err)
	}

	// 2. Second upsert on next day by another user updates ALL sample fields atomically
	// (fail_line, fail_index, fail_shape, shapes_json, lines) while preserving first_seen_at.
	res2, err := s.RecordScreenFallbacks(ctx, []ScreenFallbackUpsert{
		{
			ShapeHash:     "aaaa000000000001",
			Agent:         "claude",
			AgentVersion:  "2.1.345",
			Rule:          "review_bad_tail",
			FailLine:      14,
			FailIndex:     2,
			FailShape:     "AAAAAA 99",
			ShapesJSON:    `["❯ 9# AAAA","  9# AAAA","AAAAAA 99"]`,
			Lines:         15,
			FirstSeenAtMs: base.UnixMilli(),
			LastSeenAtMs:  base.UnixMilli(),
			DeltaCount:    7,
			DailyDeltas:   map[string]int64{day0: 7},
			Users:         map[int64]int64{u2.ID: base.UnixMilli()},
			LastUserID:    u2.ID,
			LastHostID:    11,
			LastHostName:  "gpu-02",
		},
	})
	if err != nil {
		t.Fatalf("RecordScreenFallbacks 2: %v", err)
	}
	if len(res2) != 1 || res2[0].WasNew || res2[0].HitCount != 10 || res2[0].NotifiedMilestone != 1 {
		t.Fatalf("res2 = %+v, want WasNew=false HitCount=10 NotifiedMilestone=1", res2)
	}

	// Out-of-order older report increments count & updates first_seen_at,
	// but MUST NOT overwrite the newer sample fields!
	olderTs := base.Add(-48 * time.Hour)
	_, err = s.RecordScreenFallbacks(ctx, []ScreenFallbackUpsert{
		{
			ShapeHash:     "aaaa000000000001",
			Agent:         "claude",
			Rule:          "review_bad_tail",
			FailLine:      1,
			FailIndex:     0,
			FailShape:     "STALE",
			ShapesJSON:    `["STALE"]`,
			Lines:         2,
			FirstSeenAtMs: olderTs.UnixMilli(),
			LastSeenAtMs:  olderTs.UnixMilli(),
			DeltaCount:    1,
			DailyDeltas:   map[string]int64{dayMinus2: 1},
			Users:         map[int64]int64{u1.ID: olderTs.UnixMilli()},
			LastUserID:    u1.ID,
			LastHostID:    9,
			LastHostName:  "stale-host",
		},
	})
	if err != nil {
		t.Fatalf("RecordScreenFallbacks older: %v", err)
	}

	// Verify GetScreenFallback returns coherent latest sample + 14-day zero-filled breakdown + 2 users.
	got, daily, err := s.GetScreenFallback(ctx, "aaaa000000000001", maxAge, 14, now)
	if err != nil {
		t.Fatalf("GetScreenFallback: %v", err)
	}
	if got.HitCount != 11 || got.UserCount != 2 || got.LastUserID != u2.ID || got.LastHostName != "gpu-02" || got.AgentVersion != "2.1.345" {
		t.Fatalf("GetScreenFallback metadata = %+v", got)
	}
	if got.FailLine != 14 || got.FailIndex != 2 || got.FailShape != "AAAAAA 99" || got.Lines != 15 || got.ShapesJSON != `["❯ 9# AAAA","  9# AAAA","AAAAAA 99"]` {
		t.Fatalf("GetScreenFallback sample fields mixed or stale: %+v", got)
	}
	if got.FirstSeenAtMs != olderTs.UnixMilli() || got.LastSeenAtMs != base.UnixMilli() {
		t.Fatalf("timestamps = (%d, %d), want (%d, %d)", got.FirstSeenAtMs, got.LastSeenAtMs, olderTs.UnixMilli(), base.UnixMilli())
	}
	if len(daily) != 14 {
		t.Fatalf("len(daily) = %d, want 14", len(daily))
	}
	if daily[11].Day != dayMinus2 || daily[11].Count != 1 || daily[12].Day != dayMinus1 || daily[12].Count != 3 || daily[13].Day != day0 || daily[13].Count != 7 {
		t.Fatalf("unexpected tail daily = %+v", daily[11:])
	}

	// GetScreenFallbackCounts returns live counts for escalation check.
	cnts, err := s.GetScreenFallbackCounts(ctx, []string{"aaaa000000000001", "missing000000000"})
	if err != nil || len(cnts) != 1 || cnts["aaaa000000000001"].HitCount != 11 || cnts["aaaa000000000001"].NotifiedMilestone != 1 {
		t.Fatalf("GetScreenFallbackCounts = (%+v, %v)", cnts, err)
	}

	// ListPendingScreenFallbackAlerts now detects milestone 10 > 1.
	pend, err = s.ListPendingScreenFallbackAlerts(ctx, now, maxAge)
	if err != nil || len(pend) != 1 || pend[0].HitCount != 11 {
		t.Fatalf("pending at hit 11 = (%+v, %v)", pend, err)
	}

	// 3. PruneScreenFallbacks removes rows older than 90 days and evicts least-recently-seen beyond maxShapes.
	oldTime := base.Add(-91 * 24 * time.Hour)
	_, err = s.RecordScreenFallbacks(ctx, []ScreenFallbackUpsert{
		{
			ShapeHash:     "dead000000000001",
			Agent:         "codex",
			Rule:          "codex_plan_bad_tail",
			FailIndex:     -1,
			FirstSeenAtMs: oldTime.UnixMilli(),
			LastSeenAtMs:  oldTime.UnixMilli(),
			DeltaCount:    1,
			DailyDeltas:   map[string]int64{oldTime.Format("2006-01-02"): 1},
			Users:         map[int64]int64{1: oldTime.UnixMilli()},
		},
	})
	if err != nil {
		t.Fatalf("insert expired: %v", err)
	}
	for i := 0; i < 5; i++ {
		ts := base.Add(-time.Duration(10-i) * time.Hour)
		_, err = s.RecordScreenFallbacks(ctx, []ScreenFallbackUpsert{
			{
				ShapeHash:     fmt.Sprintf("bbbb00000000000%d", i),
				Agent:         "claude",
				Rule:          "ask_bad_tail",
				FailIndex:     -1,
				FirstSeenAtMs: ts.UnixMilli(),
				LastSeenAtMs:  ts.UnixMilli(),
				DeltaCount:    1,
				DailyDeltas:   map[string]int64{ts.Format("2006-01-02"): 1},
				Users:         map[int64]int64{1: ts.UnixMilli()},
			},
		})
		if err != nil {
			t.Fatalf("insert cap item %d: %v", i, err)
		}
	}

	removed, err := s.PruneScreenFallbacks(ctx, now, maxAge, 3)
	if err != nil {
		t.Fatalf("PruneScreenFallbacks: %v", err)
	}
	if removed != 4 { // 1 expired + 3 oldest beyond cap 3 (total 6 retained -> keep 3)
		t.Fatalf("removed = %d, want 4", removed)
	}
	list, err := s.ListScreenFallbacks(ctx, ScreenFallbackFilter{Limit: 100}, maxAge, now)
	if err != nil {
		t.Fatalf("ListScreenFallbacks: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("len(list) = %d, want 3", len(list))
	}
	if list[0].ShapeHash != "aaaa000000000001" || list[1].ShapeHash != "bbbb000000000004" || list[2].ShapeHash != "bbbb000000000003" {
		t.Fatalf("unexpected retained order: %+v", []string{list[0].ShapeHash, list[1].ShapeHash, list[2].ShapeHash})
	}
	if _, _, err := s.GetScreenFallback(ctx, "dead000000000001", maxAge, 14, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired shape should be ErrNotFound, got %v", err)
	}

	// 4. ClearScreenFallbacks empties everything.
	deleted, err := s.ClearScreenFallbacks(ctx)
	if err != nil {
		t.Fatalf("ClearScreenFallbacks: %v", err)
	}
	if deleted != 3 {
		t.Fatalf("deleted = %d, want 3", deleted)
	}
	after, err := s.ListScreenFallbacks(ctx, ScreenFallbackFilter{Limit: 100}, maxAge, now)
	if err != nil || len(after) != 0 {
		t.Fatalf("after clear = (%d, %v), want empty", len(after), err)
	}
}

func TestScreenFallbackUsersPruneByOwnLastSeenIndexAndUserDelete(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	maxAge := 90 * 24 * time.Hour

	admin, err := s.CreateUser(ctx, "admin1", "Admin 1", "hash1", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	uOld, err := s.CreateUser(ctx, "bob_old", "Bob Old", "hash2", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	uFresh, err := s.CreateUser(ctx, "carol_fresh", "Carol Fresh", "hash3", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	// Verify 0057 migration creates an index on screen_fallback_users(last_seen_at).
	var idxCount int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'screen_fallback_users' AND sql LIKE '%last_seen_at%'`,
	).Scan(&idxCount); err != nil {
		t.Fatalf("check sqlite_master index: %v", err)
	}
	if idxCount == 0 {
		t.Fatalf("expected index on screen_fallback_users(last_seen_at) in migration 0057")
	}

	oldMs := now.Add(-100 * 24 * time.Hour).UnixMilli()
	freshMs := now.Add(-1 * time.Hour).UnixMilli()
	if _, err := s.RecordScreenFallbacks(ctx, []ScreenFallbackUpsert{
		{
			ShapeHash:     "userprune0000001",
			Agent:         "claude",
			Rule:          "ask_bad_tail",
			FailLine:      1,
			FailIndex:     0,
			FailShape:     "AAA",
			ShapesJSON:    `["AAA"]`,
			Lines:         2,
			FirstSeenAtMs: oldMs,
			LastSeenAtMs:  freshMs,
			DeltaCount:    2,
			DailyDeltas:   map[string]int64{now.UTC().Format("2006-01-02"): 2},
			Users:         map[int64]int64{uOld.ID: oldMs, uFresh.ID: freshMs},
			LastUserID:    uFresh.ID,
		},
	}); err != nil {
		t.Fatalf("RecordScreenFallbacks: %v", err)
	}

	// Shape itself is fresh (1h ago), but uOld's association is 100 days old -> must be pruned!
	if _, err := s.PruneScreenFallbacks(ctx, now, maxAge, 1000); err != nil {
		t.Fatalf("PruneScreenFallbacks: %v", err)
	}
	row, _, err := s.GetScreenFallback(ctx, "userprune0000001", maxAge, 14, now)
	if err != nil {
		t.Fatalf("GetScreenFallback: %v", err)
	}
	if row.UserCount != 1 {
		t.Fatalf("after 90d user prune, UserCount = %d, want 1 (expired user row must be removed)", row.UserCount)
	}
	var oldUserRows int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM screen_fallback_users WHERE shape_hash = ? AND user_id = ?`,
		"userprune0000001", uOld.ID,
	).Scan(&oldUserRows); err != nil {
		t.Fatal(err)
	}
	if oldUserRows != 0 {
		t.Fatalf("expired screen_fallback_users row survived PruneScreenFallbacks")
	}

	// Deleting uFresh via DeleteUserGuarded must remove their screen_fallback_users row
	// AND clear last_user_id / last_host_id / last_host_name on screen_fallbacks in the same tx.
	if _, err := s.RecordScreenFallbacks(ctx, []ScreenFallbackUpsert{
		{
			ShapeHash:     "userprune0000001",
			Agent:         "claude",
			Rule:          "ask_bad_tail",
			FailLine:      1,
			FailIndex:     0,
			FailShape:     "AAA",
			ShapesJSON:    `["AAA"]`,
			Lines:         2,
			FirstSeenAtMs: freshMs,
			LastSeenAtMs:  freshMs + 1000,
			DeltaCount:    1,
			DailyDeltas:   map[string]int64{now.UTC().Format("2006-01-02"): 1},
			Users:         map[int64]int64{uFresh.ID: freshMs + 1000},
			LastUserID:    uFresh.ID,
			LastHostID:    77,
			LastHostName:  "fresh-host.internal",
		},
	}); err != nil {
		t.Fatalf("seed host metadata before delete: %v", err)
	}
	if err := s.SetDisabled(ctx, uFresh.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteUserGuarded(ctx, uFresh.ID, admin.ID); err != nil {
		t.Fatalf("DeleteUserGuarded: %v", err)
	}
	var remaining int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM screen_fallback_users WHERE user_id = ?`,
		uFresh.ID,
	).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("screen_fallback_users rows survived DeleteUserGuarded: got %d", remaining)
	}
	rowAfterDel, _, err := s.GetScreenFallback(ctx, "userprune0000001", maxAge, 14, now)
	if err != nil {
		t.Fatalf("GetScreenFallback after DeleteUserGuarded: %v", err)
	}
	if rowAfterDel.LastUserID != 0 || rowAfterDel.LastHostID != 0 || rowAfterDel.LastHostName != "" {
		t.Fatalf("DeleteUserGuarded must clear main-table identity/host fields, got %+v", rowAfterDel)
	}

	// A delayed batch referencing the already-deleted user alongside an active user
	// must NOT fail or re-insert the deleted user; counts still accumulate and active user is kept.
	if _, err := s.RecordScreenFallbacks(ctx, []ScreenFallbackUpsert{
		{
			ShapeHash:     "userprune0000001",
			Agent:         "claude",
			Rule:          "ask_bad_tail",
			FailLine:      1,
			FailIndex:     0,
			FailShape:     "AAA",
			ShapesJSON:    `["AAA"]`,
			Lines:         2,
			FirstSeenAtMs: freshMs + 2000,
			LastSeenAtMs:  freshMs + 2000,
			DeltaCount:    2,
			DailyDeltas:   map[string]int64{now.UTC().Format("2006-01-02"): 2},
			Users:         map[int64]int64{uFresh.ID: freshMs + 2000, admin.ID: freshMs + 2000},
			LastUserID:    uFresh.ID,
			LastHostID:    88,
			LastHostName:  "ghost-host",
		},
	}); err != nil {
		t.Fatalf("delayed batch with deleted user must succeed without rolling back: %v", err)
	}
	var ghostRows int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM screen_fallback_users WHERE user_id = ?`,
		uFresh.ID,
	).Scan(&ghostRows); err != nil {
		t.Fatal(err)
	}
	if ghostRows != 0 {
		t.Fatalf("delayed batch re-inserted deleted user into screen_fallback_users: got %d", ghostRows)
	}
	rowDelayed, _, err := s.GetScreenFallback(ctx, "userprune0000001", maxAge, 14, now)
	if err != nil {
		t.Fatalf("GetScreenFallback after delayed batch: %v", err)
	}
	if rowDelayed.HitCount != 5 || rowDelayed.UserCount != 1 || rowDelayed.LastUserID != 0 || rowDelayed.LastHostID != 0 || rowDelayed.LastHostName != "" {
		t.Fatalf("delayed batch with deleted user: got %+v (want HitCount=5 UserCount=1 cleared identity/host)", rowDelayed)
	}
}

func TestScreenFallbackLatestSnapshotOverwritesMissingFields(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	t1 := now.Add(-2 * time.Minute).UnixMilli()
	t2 := now.Add(-1 * time.Minute).UnixMilli()

	uA, err := s.CreateUser(ctx, "snap_a", "Snap A", "hashA", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	uB, err := s.CreateUser(ctx, "snap_b", "Snap B", "hashB", RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	// Report 1 has full user/host/version metadata.
	if _, err := s.RecordScreenFallbacks(ctx, []ScreenFallbackUpsert{
		{
			ShapeHash:     "snap000000000001",
			Agent:         "claude",
			AgentVersion:  "2.1.341",
			Rule:          "review_bad_tail",
			FailLine:      5,
			FailIndex:     1,
			FailShape:     "AAA",
			ShapesJSON:    `["X","AAA"]`,
			Lines:         6,
			FirstSeenAtMs: t1,
			LastSeenAtMs:  t1,
			DeltaCount:    1,
			DailyDeltas:   map[string]int64{now.UTC().Format("2006-01-02"): 1},
			Users:         map[int64]int64{uA.ID: t1},
			LastUserID:    uA.ID,
			LastHostID:    20,
			LastHostName:  "prod-1",
		},
	}); err != nil {
		t.Fatalf("first upsert: %v", err)
	}

	// Report 2 is newer, has user uB, but NO host/version metadata -> must overwrite missing fields to empty/0!
	if _, err := s.RecordScreenFallbacks(ctx, []ScreenFallbackUpsert{
		{
			ShapeHash:     "snap000000000001",
			Agent:         "claude",
			AgentVersion:  "",
			Rule:          "review_bad_tail",
			FailLine:      3,
			FailIndex:     0,
			FailShape:     "BBB",
			ShapesJSON:    `["BBB"]`,
			Lines:         4,
			FirstSeenAtMs: t2,
			LastSeenAtMs:  t2,
			DeltaCount:    1,
			DailyDeltas:   map[string]int64{now.UTC().Format("2006-01-02"): 1},
			Users:         map[int64]int64{uB.ID: t2},
			LastUserID:    uB.ID,
			LastHostID:    0,
			LastHostName:  "",
		},
	}); err != nil {
		t.Fatalf("second upsert: %v", err)
	}

	row, _, err := s.GetScreenFallback(ctx, "snap000000000001", 90*24*time.Hour, 14, now)
	if err != nil {
		t.Fatalf("GetScreenFallback: %v", err)
	}
	if row.LastUserID != uB.ID || row.LastHostID != 0 || row.LastHostName != "" || row.AgentVersion != "" || row.FailShape != "BBB" {
		t.Fatalf("latest snapshot mixed stale metadata from earlier report: %+v", row)
	}
}
