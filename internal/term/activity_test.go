package term

import (
	"testing"
	"time"
)

func TestSessionLastActivityAndAdminEndReason(t *testing.T) {
	created := time.Now().Add(-10 * time.Second)
	s := &Session{
		ID:       "sess-1",
		OwnerID:  1,
		HostName: "dev",
		Created:  created,
		buf:      newRing(ringSize),
		subs:     map[*Sub]struct{}{},
		state:    StateRunning,
		finished: make(chan struct{}),
	}
	s.lastActivity.Store(created.Unix())
	if got := s.LastActivityAt(); got != created.Unix() {
		t.Fatalf("initial LastActivityAt = %d, want %d", got, created.Unix())
	}

	s.mu.Lock()
	s.writeOutputLocked([]byte("hello"))
	s.mu.Unlock()
	if got := s.LastActivityAt(); got < created.Unix()+5 {
		t.Fatalf("LastActivityAt did not advance on output: got %d, created %d", got, created.Unix())
	}

	sub, _, _, _, _, err := s.Attach(0, false)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	s.Close(ReasonAdminEnded)
	select {
	case ev := <-sub.Events:
		if ev.State != StateClosed || ev.Reason != ReasonAdminEnded {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for admin-ended event")
	}
}
