package store

import (
	"context"
	"testing"
)

// What was looked at: by owner, host and server; a look noted out of order
// does not undo a later one; the old are let go.
func TestAgentsSeen(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.SetAgentSeen(ctx, 1, 2, "a", "w1:p1", AgentSeen{Session: "s1", At: 2000}))
	must(s.SetAgentSeen(ctx, 1, 2, "a", "w1:p1", AgentSeen{Session: "s0", At: 1500})) // (late, older)
	must(s.SetAgentSeen(ctx, 1, 2, "a", "w1:p2", AgentSeen{Session: "s2", At: 100}))
	must(s.SetAgentSeen(ctx, 1, 2, "b", "w1:p1", AgentSeen{Session: "x", At: 2000}))
	must(s.SetAgentSeen(ctx, 9, 2, "a", "w1:p1", AgentSeen{Session: "y", At: 2000}))
	got, err := s.AgentsSeen(ctx, 1, 2, "a", 1000)
	must(err)
	if len(got) != 1 || got["w1:p1"] != (AgentSeen{Session: "s1", At: 2000}) {
		t.Fatalf("got %+v", got)
	}
	must(s.SetAgentSeen(ctx, 1, 2, "a", "w1:p1", AgentSeen{Session: "s9", At: 2000})) // (one millisecond: the first stands)
	if got, _ := s.AgentsSeen(ctx, 1, 2, "a", 0); got["w1:p1"].Session != "s1" {
		t.Fatalf("same millisecond: %+v", got)
	}
	must(s.SetAgentSeen(ctx, 1, 2, "a", "w1:p1", AgentSeen{Session: "s3", At: 3000, Mark: "term_1#7"}))
	if got, _ := s.AgentsSeen(ctx, 1, 2, "a", 0); got["w1:p1"] != (AgentSeen{Session: "s3", At: 3000, Mark: "term_1#7"}) || len(got) != 1 {
		t.Fatalf("later: %+v", got)
	}
	if got, _ := s.AgentsSeen(ctx, 1, 2, "b", 0); got["w1:p1"].Session != "x" {
		t.Fatalf("another server: %+v", got)
	}

	// Mark as unread: persists per-user without affecting other users, respects
	// monotonic version ordering against stale concurrent writes, and is cleared
	// when the user marks seen with a higher version.
	must(s.SetAgentUnread(ctx, 1, 2, "a", "w1:p1", AgentSeen{Session: "s3", At: 3000, Mark: "term_1#7", Unread: true, Version: 100}))
	if got, _ := s.AgentsSeen(ctx, 1, 2, "a", 0); !got["w1:p1"].Unread || got["w1:p1"].Version != 100 {
		t.Fatalf("expected Unread=true Version=100 after SetAgentUnread, got %+v", got["w1:p1"])
	}
	if gotOther, _ := s.AgentsSeen(ctx, 9, 2, "a", 0); gotOther["w1:p1"].Unread {
		t.Fatalf("other user must stay unaffected, got %+v", gotOther["w1:p1"])
	}
	must(s.SetAgentSeen(ctx, 1, 2, "a", "w1:p1", AgentSeen{Session: "s3", At: 3001, Mark: "term_1#7", Unread: false, Version: 200}))
	if got, _ := s.AgentsSeen(ctx, 1, 2, "a", 0); got["w1:p1"].Unread || got["w1:p1"].Version != 200 {
		t.Fatalf("expected Unread=false Version=200 after SetAgentSeen, got %+v", got["w1:p1"])
	}
	// Stale concurrent unread (Version=150 < 200) must NOT overwrite v200.
	must(s.SetAgentUnread(ctx, 1, 2, "a", "w1:p1", AgentSeen{Session: "s3", At: 3002, Mark: "term_1#7", Unread: true, Version: 150}))
	if got, _ := s.AgentsSeen(ctx, 1, 2, "a", 0); got["w1:p1"].Unread || got["w1:p1"].Version != 200 {
		t.Fatalf("stale v150 overwrote newer v200: %+v", got["w1:p1"])
	}
	// PruneAgentSeen preserves explicitly unread rows.
	must(s.SetAgentUnread(ctx, 1, 2, "a", "w1:p1", AgentSeen{Session: "s3", At: 3000, Mark: "term_1#7", Unread: true, Version: 300}))
	must(s.PruneAgentSeen(ctx, 999999))
	if got, _ := s.AgentsSeen(ctx, 1, 2, "a", 0); !got["w1:p1"].Unread {
		t.Fatalf("PruneAgentSeen deleted explicit unread row: %+v", got)
	}
}

func TestInboxSnoozeAndOutcomeCursors(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	nowMs := s.now().UnixMilli()
	futureSnooze := nowMs + 2*60*60*1000
	pastSnooze := nowMs - 10_000

	// SetAgentSnooze persists active snooze and respects monotonic version.
	must(s.SetAgentSnooze(ctx, 1, 10, "herdr:default", "p1", "sess-1", futureSnooze, 100))
	must(s.SetAgentSnooze(ctx, 1, 10, "herdr:default", "p1", "sess-1", 0, 50)) // stale version ignored
	must(s.SetAgentSnooze(ctx, 1, 10, "herdr:default", "p2", "sess-2", pastSnooze, 100))

	states, err := s.ListUserInboxSeenStates(ctx, 1, nowMs)
	must(err)
	if len(states) != 2 {
		t.Fatalf("expected 2 states, got %+v", states)
	}
	byPane := map[string]InboxSeenState{}
	for _, st := range states {
		byPane[st.Pane] = st
	}
	if byPane["p1"].SnoozedUntil != futureSnooze || byPane["p1"].Version != 100 {
		t.Fatalf("p1 snooze state mismatch: %+v", byPane["p1"])
	}
	if byPane["p2"].SnoozedUntil != 0 {
		t.Fatalf("expired p2 snooze should normalize to 0, got %+v", byPane["p2"])
	}

	// PruneAgentSeen preserves rows with snoozed_until > now even when seen_at < olderThan.
	must(s.PruneAgentSeen(ctx, nowMs+10_000))
	got, err := s.AgentsSeen(ctx, 1, 10, "herdr:default", nowMs+10_000)
	must(err)
	if _, ok := got["p1"]; !ok || got["p1"].SnoozedUntil != futureSnooze {
		t.Fatalf("PruneAgentSeen/AgentsSeen must preserve actively snoozed p1, got %+v", got)
	}
	if _, ok := got["p2"]; ok {
		t.Fatalf("expired p2 should have been pruned, got %+v", got)
	}

	// ClearAgentSnooze wakes actively snoozed pane and reports changed=true once.
	woke, err := s.ClearAgentSnooze(ctx, 1, 10, "herdr:default", "p1", 200)
	must(err)
	if !woke {
		t.Fatal("expected ClearAgentSnooze to report changed=true")
	}
	wokeAgain, err := s.ClearAgentSnooze(ctx, 1, 10, "herdr:default", "p1", 201)
	must(err)
	if wokeAgain {
		t.Fatal("expected second ClearAgentSnooze to report changed=false")
	}

	// BatchMarkOutcomesRead clears unread=0 and stores read_cursor atomically.
	must(s.SetAgentUnread(ctx, 1, 10, "herdr:default", "p3", AgentSeen{Session: "sess-3", At: nowMs, Mark: "m1", Unread: true, Version: 10}))
	marked, err := s.BatchMarkOutcomesRead(ctx, 1, []OutcomeReadItem{
		{HostID: 10, Server: "herdr:default", Pane: "p3", Session: "sess-3", Mark: "m1", ReadCursor: "sess-3:m1", At: nowMs + 1, Version: 20},
		{HostID: 10, Server: "tmux:work", Pane: "%1", Session: "sess-4", Mark: "m2", ReadCursor: "sess-4:m2", At: nowMs + 2, Version: 21},
	})
	must(err)
	if marked != 2 {
		t.Fatalf("expected marked=2, got %d", marked)
	}
	after, err := s.ListUserInboxSeenStates(ctx, 1, nowMs)
	must(err)
	afterByPane := map[string]InboxSeenState{}
	for _, st := range after {
		afterByPane[st.Pane] = st
	}
	if afterByPane["p3"].Unread || afterByPane["p3"].ReadCursor != "sess-3:m1" {
		t.Fatalf("p3 outcome cursor mismatch: %+v", afterByPane["p3"])
	}
	if afterByPane["%1"].Unread || afterByPane["%1"].ReadCursor != "sess-4:m2" {
		t.Fatalf("%%1 outcome cursor mismatch: %+v", afterByPane["%1"])
	}
}
