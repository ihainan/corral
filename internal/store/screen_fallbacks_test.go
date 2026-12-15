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

	base := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	now := base
	s.now = func() time.Time { return now }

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
			DailyDeltas:   map[string]int64{"2026-12-14": 3},
			Users:         map[int64]int64{1: base.Add(-24 * time.Hour).UnixMilli()},
			LastUserID:    1,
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
	if err := s.UpdateScreenFallbackNotifiedMilestones(ctx, map[string]int64{"aaaa000000000001": 1}); err != nil {
		t.Fatalf("UpdateScreenFallbackNotifiedMilestones: %v", err)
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
			DailyDeltas:   map[string]int64{"2026-12-15": 7},
			Users:         map[int64]int64{2: base.UnixMilli()},
			LastUserID:    2,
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
			DailyDeltas:   map[string]int64{"2026-12-13": 1},
			Users:         map[int64]int64{1: olderTs.UnixMilli()},
			LastUserID:    1,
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
	if got.HitCount != 11 || got.UserCount != 2 || got.LastUserID != 2 || got.LastHostName != "gpu-02" || got.AgentVersion != "2.1.345" {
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
	if daily[11].Day != "2026-12-13" || daily[11].Count != 1 || daily[12].Day != "2026-12-14" || daily[12].Count != 3 || daily[13].Day != "2026-12-15" || daily[13].Count != 7 {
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
	list, err := s.ListScreenFallbacks(ctx, ScreenFallbackFilter{Limit: 100}, maxAge)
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
	after, err := s.ListScreenFallbacks(ctx, ScreenFallbackFilter{Limit: 100}, maxAge)
	if err != nil || len(after) != 0 {
		t.Fatalf("after clear = (%d, %v), want empty", len(after), err)
	}
}
