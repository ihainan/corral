package term

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func newSortTestSession(id string, owner int64, created time.Time, state string) *Session {
	return &Session{
		ID:       id,
		OwnerID:  owner,
		HostID:   1,
		HostName: "box",
		Created:  created,
		buf:      newRing(64),
		subs:     map[*Sub]struct{}{},
		state:    state,
		finished: make(chan struct{}),
	}
}

func TestManagerListDeterministicOrder(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	m := &Manager{sessions: make(map[string]*Session)}
	ids := []string{"sess-h", "sess-b", "sess-f", "sess-a", "sess-e", "sess-c", "sess-g", "sess-d"}
	for _, id := range ids {
		m.sessions[id] = newSortTestSession(id, 42, now, StateRunning)
	}
	m.sessions["sess-newest"] = newSortTestSession("sess-newest", 42, now.Add(time.Second), StateRunning)
	m.sessions["sess-oldest"] = newSortTestSession("sess-oldest", 42, now.Add(-time.Second), StateRunning)

	want := []string{
		"sess-newest",
		"sess-a", "sess-b", "sess-c", "sess-d", "sess-e", "sess-f", "sess-g", "sess-h",
		"sess-oldest",
	}
	for round := 0; round < 50; round++ {
		got := m.List(42)
		gotIDs := make([]string, len(got))
		for i, info := range got {
			gotIDs[i] = info.ID
		}
		if !slices.Equal(gotIDs, want) {
			t.Fatalf("round %d: List() order = %v, want %v", round, gotIDs, want)
		}
	}
}

func TestManagerSharedWithDeterministicOrder(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	m := &Manager{sessions: make(map[string]*Session)}
	ids := []string{"sh-e", "sh-b", "sh-d", "sh-a", "sh-c", "sh-f"}
	for _, id := range ids {
		s := newSortTestSession(id, 1, now, StateRunning)
		s.Grant(2)
		m.sessions[id] = s
	}
	want := []string{"sh-a", "sh-b", "sh-c", "sh-d", "sh-e", "sh-f"}
	for round := 0; round < 50; round++ {
		got := m.SharedWith(2)
		gotIDs := make([]string, len(got))
		for i, s := range got {
			gotIDs[i] = s.ID
		}
		if !slices.Equal(gotIDs, want) {
			t.Fatalf("round %d: SharedWith() order = %v, want %v", round, gotIDs, want)
		}
	}
}

func TestManagerTrimEndedDeterministicOrder(t *testing.T) {
	endedAt := time.Now().Truncate(time.Second)
	wantKept := make([]string, keptEndedMax)
	for i := 0; i < keptEndedMax; i++ {
		wantKept[i] = fmt.Sprintf("end-%02d", i)
	}
	for round := 0; round < 30; round++ {
		m := &Manager{sessions: make(map[string]*Session)}
		for i := keptEndedMax + 3; i >= 0; i-- {
			id := fmt.Sprintf("end-%02d", i)
			s := newSortTestSession(id, 7, endedAt, StateClosed)
			s.endedAt = endedAt
			m.sessions[id] = s
		}
		m.trimEnded(7)
		var got []string
		for id := range m.sessions {
			got = append(got, id)
		}
		slices.Sort(got)
		if !slices.Equal(got, wantKept) {
			t.Fatalf("round %d: kept ended sessions = %v, want %v", round, got, wantKept)
		}
	}
}
