package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"testing"
	"time"
)

func TestReplyRefusalsInsertPruneNotifyCheckAndClear(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC().Truncate(time.Millisecond)
	s.now = func() time.Time { return now }

	const maxAge = 14 * 24 * time.Hour

	// Insert first record for host 10 / prompt_content_mismatch.
	id1, err := s.InsertReplyRefusal(ctx, ReplyRefusalRow{
		CreatedAtMs:   now.UnixMilli(),
		UserID:        7,
		HostID:        10,
		HostName:      "node-a",
		Pane:          "%1",
		Agent:         "claude",
		AgentVersion:  "2.1.346",
		Cols:          90,
		Rows:          40,
		GateType:      "sem",
		Stage:         "pre_submit",
		KeyIndex:      1,
		Reason:        "prompt_content_mismatch",
		ErrorCode:     "prompt_content_mismatch",
		ErrorMessage:  "Card content does not match",
		ParserVersion: 1,
		KeysSent:      0,
		PromptStruct:  `{"kind":"claude_permission"}`,
		PromptRegion:  "Bash command",
		ScreenText:    "full screen 1",
		ScreenSource:  "gateway_cache",
		LogExpected:   `{"tool":"Bash","input":{"command":"echo hi"}}`,
	})
	if err != nil || id1 <= 0 {
		t.Fatalf("InsertReplyRefusal 1 = (%d, %v)", id1, err)
	}
	retained, recentOthers, total, err := s.ReplyRefusalNotifyCheck(ctx, id1, 10, "node-a", "prompt_content_mismatch", now, maxAge, 1000, time.Hour)
	if err != nil || !retained || recentOthers != 0 || total != 1 {
		t.Fatalf("notifyCheck 1 = (retained=%v, recent=%d, total=%d, err=%v), want (true, 0, 1, nil)", retained, recentOthers, total, err)
	}

	// Second record on same host+reason 10m later -> recentOthers=1, total=2.
	now = now.Add(10 * time.Minute)
	id2, err := s.InsertReplyRefusal(ctx, ReplyRefusalRow{
		CreatedAtMs: now.UnixMilli(),
		UserID:      7,
		HostID:      10,
		HostName:    "node-a",
		Pane:        "%2",
		Agent:       "codex",
		GateType:    "creply",
		Stage:       "before_enter",
		Reason:      "prompt_content_mismatch",
		ScreenText:  "full screen 2",
	})
	if err != nil {
		t.Fatalf("InsertReplyRefusal 2: %v", err)
	}
	retained, recentOthers, total, err = s.ReplyRefusalNotifyCheck(ctx, id2, 10, "node-a", "prompt_content_mismatch", now, maxAge, 1000, time.Hour)
	if err != nil || !retained || recentOthers != 1 || total != 2 {
		t.Fatalf("notifyCheck 2 = (retained=%v, recent=%d, total=%d, err=%v), want (true, 1, 2, nil)", retained, recentOthers, total, err)
	}

	// Different host -> recentOthers=0, total=1.
	now = now.Add(time.Minute)
	id3, err := s.InsertReplyRefusal(ctx, ReplyRefusalRow{
		CreatedAtMs: now.UnixMilli(),
		UserID:      8,
		HostID:      11,
		HostName:    "node-b",
		Pane:        "%3",
		Agent:       "codex",
		GateType:    "creply",
		Stage:       "pre_submit",
		Reason:      "menu_unreadable",
		ScreenText:  "full screen 3",
	})
	if err != nil {
		t.Fatalf("InsertReplyRefusal 3: %v", err)
	}
	retained, recentOthers, total, err = s.ReplyRefusalNotifyCheck(ctx, id3, 11, "node-b", "menu_unreadable", now, maxAge, 1000, time.Hour)
	if err != nil || !retained || recentOthers != 0 || total != 1 {
		t.Fatalf("notifyCheck 3 = (retained=%v, recent=%d, total=%d, err=%v), want (true, 0, 1, nil)", retained, recentOthers, total, err)
	}

	// Filter checks: all, by reason, by host, by agent.
	all, err := s.ListReplyRefusals(ctx, ReplyRefusalFilter{}, maxAge)
	if err != nil {
		t.Fatalf("ListReplyRefusals all: %v", err)
	}
	if len(all) != 3 || all[0].ID != id3 || all[2].ID != id1 {
		t.Fatalf("unexpected order/len: %+v", all)
	}
	byReason, err := s.ListReplyRefusals(ctx, ReplyRefusalFilter{Reason: "menu_unreadable"}, maxAge)
	if err != nil || len(byReason) != 1 || byReason[0].ID != id3 {
		t.Fatalf("byReason = (%+v, %v), want [id3]", byReason, err)
	}
	byHost, err := s.ListReplyRefusals(ctx, ReplyRefusalFilter{HostName: "node-a"}, maxAge)
	if err != nil || len(byHost) != 2 {
		t.Fatalf("byHost = (%d, %v), want 2", len(byHost), err)
	}
	byAgent, err := s.ListReplyRefusals(ctx, ReplyRefusalFilter{Agent: "claude"}, maxAge)
	if err != nil || len(byAgent) != 1 || byAgent[0].AgentVersion != "2.1.346" || byAgent[0].Cols != 90 || byAgent[0].Rows != 40 || byAgent[0].ScreenSource != "gateway_cache" {
		t.Fatalf("byAgent = (%+v, %v)", byAgent, err)
	}

	// GetReplyRefusal single lookup.
	got, err := s.GetReplyRefusal(ctx, id1, maxAge)
	if err != nil || got.ScreenText != "full screen 1" || got.UserID != 7 || got.ScreenSource != "gateway_cache" {
		t.Fatalf("GetReplyRefusal = (%+v, %v)", got, err)
	}

	// Advance clock by 15 days -> PruneReplyRefusals removes expired rows without needing a new insert.
	now = now.Add(15 * 24 * time.Hour)
	if _, err := s.GetReplyRefusal(ctx, id1, maxAge); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired GetReplyRefusal err = %v, want ErrNotFound", err)
	}
	removed, err := s.PruneReplyRefusals(ctx, now, maxAge, 1000)
	if err != nil || removed != 3 {
		t.Fatalf("PruneReplyRefusals expired = (%d, %v), want (3, nil)", removed, err)
	}
	// Verify rows are physically gone from SQLite.
	var rawCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM reply_refusals`).Scan(&rawCount); err != nil || rawCount != 0 {
		t.Fatalf("raw row count after prune = (%d, %v), want 0", rawCount, err)
	}

	// Max-rows cap trims oldest rows on PruneReplyRefusals, and an out-of-order
	// older row behind maxRows reports retained=false in ReplyRefusalNotifyCheck.
	base := now
	for i := 0; i < 6; i++ {
		ts := base.Add(time.Duration(i+1) * time.Second)
		if _, err := s.InsertReplyRefusal(ctx, ReplyRefusalRow{
			CreatedAtMs: ts.UnixMilli(),
			HostID:      20,
			HostName:    "cap-host",
			Agent:       "claude",
			Reason:      fmt.Sprintf("r-%d", i),
		}); err != nil {
			t.Fatalf("cap insert %d: %v", i, err)
		}
	}
	// Insert an out-of-order older record that falls behind the 5 newest rows.
	oldID, err := s.InsertReplyRefusal(ctx, ReplyRefusalRow{
		CreatedAtMs: base.UnixMilli(),
		HostID:      20,
		HostName:    "cap-host",
		Agent:       "claude",
		Reason:      "late_old",
	})
	if err != nil {
		t.Fatalf("insert out-of-order old row: %v", err)
	}
	retained, _, _, err = s.ReplyRefusalNotifyCheck(ctx, oldID, 20, "cap-host", "late_old", base.Add(10*time.Second), maxAge, 5, time.Hour)
	if err != nil || retained {
		t.Fatalf("out-of-order row beyond maxRows: retained=%v, err=%v, want false", retained, err)
	}

	removed, err = s.PruneReplyRefusals(ctx, base.Add(10*time.Second), maxAge, 5)
	if err != nil || removed != 2 {
		t.Fatalf("PruneReplyRefusals maxRows = (%d, %v), want (2, nil)", removed, err)
	}
	capped, err := s.ListReplyRefusals(ctx, ReplyRefusalFilter{}, maxAge)
	if err != nil || len(capped) != 5 {
		t.Fatalf("capped len = %d (err=%v), want 5", len(capped), err)
	}
	if capped[0].Reason != "r-5" || capped[4].Reason != "r-1" {
		t.Fatalf("capped bounds = (%q .. %q), want (r-5 .. r-1)", capped[0].Reason, capped[4].Reason)
	}

	// Clear deletes all rows.
	deleted, err := s.ClearReplyRefusals(ctx)
	if err != nil || deleted != 5 {
		t.Fatalf("ClearReplyRefusals = (%d, %v), want (5, nil)", deleted, err)
	}
	empty, err := s.ListReplyRefusals(ctx, ReplyRefusalFilter{}, maxAge)
	if err != nil || len(empty) != 0 {
		t.Fatalf("after clear len = %d (err=%v), want 0", len(empty), err)
	}
}

func TestMigration0051From0050(t *testing.T) {
	ctx := context.Background()
	rawDB, err := sql.Open("sqlite", "file::memory:?cache=shared")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer rawDB.Close()

	if _, err := rawDB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	applied := 0
	for _, name := range names {
		if name >= "migrations/0051_" {
			break
		}
		sqlBytes, err := migrationFS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawDB.ExecContext(ctx, string(sqlBytes)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
		if _, err := rawDB.ExecContext(ctx, `INSERT INTO schema_migrations (name, applied_at) VALUES (?, 1000)`, name); err != nil {
			t.Fatal(err)
		}
		applied++
	}
	if applied == 0 {
		t.Fatal("no pre-0051 migrations applied")
	}

	st := &Store{db: rawDB, now: time.Now}
	if err := st.migrate(ctx); err != nil {
		t.Fatalf("migrate from 0050 to latest: %v", err)
	}
	id, err := st.InsertReplyRefusal(ctx, ReplyRefusalRow{
		HostID:       1,
		HostName:     "upgraded",
		Reason:       "screen_changed",
		ScreenSource: "gateway_cache",
	})
	if err != nil || id <= 0 {
		t.Fatalf("InsertReplyRefusal after 0050->0051 migration = (%d, %v)", id, err)
	}
}

func TestListActiveAdminIDs(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer s.Close()

	a1, err := s.CreateUser(ctx, "admin1", "Admin 1", "h1", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	a2, err := s.CreateUser(ctx, "admin2", "Admin 2", "h2", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, "member1", "Member 1", "h3", RoleMember); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDisabled(ctx, a2.ID, true); err != nil {
		t.Fatal(err)
	}
	ids, err := s.ListActiveAdminIDs(ctx)
	if err != nil {
		t.Fatalf("ListActiveAdminIDs: %v", err)
	}
	if len(ids) != 1 || ids[0] != a1.ID {
		t.Fatalf("ListActiveAdminIDs = %v, want [%d]", ids, a1.ID)
	}
}
