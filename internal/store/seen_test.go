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
