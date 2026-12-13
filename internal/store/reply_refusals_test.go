package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestReplyRefusalsInsertFilterRetentionAndClear(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC().Truncate(time.Millisecond)
	s.now = func() time.Time { return now }

	const maxAge = 14 * 24 * time.Hour

	// Insert first record for host 10 / prompt_content_mismatch -> count 1.
	id1, cnt1, err := s.InsertReplyRefusal(ctx, ReplyRefusalRow{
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
		LogExpected:   `{"tool":"Bash","input":{"command":"echo hi"}}`,
	}, maxAge, 1000)
	if err != nil {
		t.Fatalf("InsertReplyRefusal 1: %v", err)
	}
	if id1 <= 0 || cnt1 != 1 {
		t.Fatalf("insert 1 = (id=%d, cnt=%d), want (>0, 1)", id1, cnt1)
	}

	// Second record on same host+reason -> count 2.
	now = now.Add(time.Minute)
	_, cnt2, err := s.InsertReplyRefusal(ctx, ReplyRefusalRow{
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
	}, maxAge, 1000)
	if err != nil {
		t.Fatalf("InsertReplyRefusal 2: %v", err)
	}
	if cnt2 != 2 {
		t.Fatalf("cnt2 = %d, want 2", cnt2)
	}

	// Different host -> count 1.
	now = now.Add(time.Minute)
	id3, cnt3, err := s.InsertReplyRefusal(ctx, ReplyRefusalRow{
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
	}, maxAge, 1000)
	if err != nil {
		t.Fatalf("InsertReplyRefusal 3: %v", err)
	}
	if cnt3 != 1 {
		t.Fatalf("cnt3 = %d, want 1", cnt3)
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
	if err != nil || len(byAgent) != 1 || byAgent[0].AgentVersion != "2.1.346" || byAgent[0].Cols != 90 || byAgent[0].Rows != 40 {
		t.Fatalf("byAgent = (%+v, %v)", byAgent, err)
	}

	// GetReplyRefusal single lookup.
	got, err := s.GetReplyRefusal(ctx, id1, maxAge)
	if err != nil || got.ScreenText != "full screen 1" || got.UserID != 7 {
		t.Fatalf("GetReplyRefusal = (%+v, %v)", got, err)
	}

	// Advance clock by 15 days -> older rows expire on next insert and read.
	now = now.Add(15 * 24 * time.Hour)
	if _, err := s.GetReplyRefusal(ctx, id1, maxAge); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired GetReplyRefusal err = %v, want ErrNotFound", err)
	}
	freshID, freshCnt, err := s.InsertReplyRefusal(ctx, ReplyRefusalRow{
		CreatedAtMs: now.UnixMilli(),
		HostID:      10,
		HostName:    "node-a",
		Agent:       "claude",
		Reason:      "prompt_content_mismatch",
	}, maxAge, 1000)
	if err != nil {
		t.Fatalf("InsertReplyRefusal fresh: %v", err)
	}
	if freshCnt != 1 {
		t.Fatalf("freshCnt after 15d expiry = %d, want 1", freshCnt)
	}
	afterExp, err := s.ListReplyRefusals(ctx, ReplyRefusalFilter{}, maxAge)
	if err != nil || len(afterExp) != 1 || afterExp[0].ID != freshID {
		t.Fatalf("afterExp = (%+v, %v), want [freshID]", afterExp, err)
	}

	// Max-rows cap trims oldest rows.
	for i := 0; i < 6; i++ {
		now = now.Add(time.Second)
		if _, _, err := s.InsertReplyRefusal(ctx, ReplyRefusalRow{
			CreatedAtMs: now.UnixMilli(),
			HostID:      20,
			HostName:    "cap-host",
			Agent:       "claude",
			Reason:      fmt.Sprintf("r-%d", i),
		}, maxAge, 5); err != nil {
			t.Fatalf("cap insert %d: %v", i, err)
		}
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
