package term

import "testing"

// Ending a session must not act on a mode/name pair torn by a late plain-shell
// fallback: the snapshot is read under one lock, and StillMux turns false once
// the fallback has rewritten the session.
func TestMuxSnapshotAndStillMuxAcrossFallback(t *testing.T) {
	s := &Session{Persistence: "herdr", HerdrSession: "work"}
	p, name := s.MuxSnapshot()
	if p != "herdr" || name != "work" {
		t.Fatalf("snapshot = %q %q", p, name)
	}
	if !s.StillMux("herdr", "work") {
		t.Fatal("StillMux false before fallback")
	}
	s.mu.Lock()
	s.Persistence, s.HerdrSession = "none", ""
	s.mu.Unlock()
	if s.StillMux("herdr", "work") {
		t.Fatal("StillMux true after fallback")
	}
	// An empty herdr name means herdr's default session; it must not match a
	// plain shell either.
	if s.StillMux("herdr", "") {
		t.Fatal("StillMux matched the default herdr session on a plain shell")
	}
	if p, name := s.MuxSnapshot(); p != "none" || name != "" {
		t.Fatalf("snapshot after fallback = %q %q", p, name)
	}
}
