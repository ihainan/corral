package term

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestNewObservedSessionZeroRingZeroQuotaAndGuards(t *testing.T) {
	mgr := NewManager(0, 1) // quota = 1
	defer mgr.Shutdown()

	id1 := ObservedIdentity{
		HostID:      42,
		MuxKind:     "tmux",
		SocketPath:  "/tmp/tmux-1000/default",
		ServerID:    "1234",
		SessionID:   "$0",
		SessionName: "main",
	}
	id2 := ObservedIdentity{
		HostID:      42,
		MuxKind:     "tmux",
		SocketPath:  "/tmp/tmux-1000/custom-ops",
		ServerID:    "5678",
		SessionID:   "$0",
		SessionName: "main",
	}

	s1 := NewObservedSession(ObservedSessionSpec{
		OwnerID:        7,
		HostID:         42,
		HostName:       "dev-box",
		Persistence:    "tmux",
		MuxSession:     "main",
		TmuxSessionID:  "$0",
		TmuxServerPID:  "1234",
		TmuxSocketPath: "/tmp/tmux-1000/default",
		TmuxSocket:     "",
		SourceLabel:    "tmux:main",
		IdentityTuple:  id1,
	})
	s2 := NewObservedSession(ObservedSessionSpec{
		OwnerID:        7,
		HostID:         42,
		HostName:       "dev-box",
		Persistence:    "tmux",
		MuxSession:     "main",
		TmuxSessionID:  "$0",
		TmuxServerPID:  "5678",
		TmuxSocketPath: "/tmp/tmux-1000/custom-ops",
		TmuxSocket:     "/tmp/tmux-1000/custom-ops",
		SourceLabel:    "tmux:main",
		IdentityTuple:  id2,
	})

	// Deterministic obs_<hostID>_<16hex> ID and collision-free across sockets.
	if !strings.HasPrefix(s1.ID, "obs_42_") || len(s1.ID) != len("obs_42_")+16 {
		t.Fatalf("unexpected observed ID format: %q", s1.ID)
	}
	if s1.ID != ObservedSessionID(id1) {
		t.Fatalf("ID not deterministic: %q != %q", s1.ID, ObservedSessionID(id1))
	}
	if s1.ID == s2.ID {
		t.Fatalf("two custom tmux sockets with same session name/id collided: %q", s1.ID)
	}

	// Zero 2 MiB ring buffer allocated.
	if s1.HasRingBuffer() || s2.HasRingBuffer() {
		t.Fatal("observed session must not allocate ring buffer")
	}

	// Zero Manager session quota consumed: user with maxPerUser=1 can still Reserve!
	res, err := mgr.Reserve(7)
	if err != nil {
		t.Fatalf("observed sessions must not consume manager quota: %v", err)
	}
	res.Release()

	// Write, Resize, Attach, Subscribe return ErrObservedSession cleanly.
	if err := s1.Write(context.Background(), []byte("hello")); !errors.Is(err, ErrObservedSession) {
		t.Fatalf("Write error = %v, want ErrObservedSession", err)
	}
	if err := s1.Resize(120, 40); !errors.Is(err, ErrObservedSession) {
		t.Fatalf("Resize error = %v, want ErrObservedSession", err)
	}
	if _, _, _, _, _, err := s1.Attach(0, false); !errors.Is(err, ErrObservedSession) {
		t.Fatalf("Attach error = %v, want ErrObservedSession", err)
	}
	if _, _, _, _, _, err := s1.Subscribe(0, false); !errors.Is(err, ErrObservedSession) {
		t.Fatalf("Subscribe error = %v, want ErrObservedSession", err)
	}

	// Metadata, identity accessors, Info(), SetClient, and Close work cleanly without panicking.
	meta := []byte(`{"t":"tmux","session":"main"}`)
	s1.PublishMeta(meta)
	if string(s1.Meta()) != string(meta) {
		t.Fatalf("Meta = %q, want %q", s1.Meta(), meta)
	}
	if s1.CurrentPersistence() != "tmux" || s1.CurrentMuxSession() != "main" {
		t.Fatalf("persistence/mux = %q/%q", s1.CurrentPersistence(), s1.CurrentMuxSession())
	}
	if s1.BoundTmuxID() != "$0" || s1.BoundTmuxPID() != "1234" || s1.BoundTmuxSock() != "/tmp/tmux-1000/default" {
		t.Fatalf("bound tmux identity mismatch: id=%q pid=%q sock=%q", s1.BoundTmuxID(), s1.BoundTmuxPID(), s1.BoundTmuxSock())
	}
	info := s1.Info()
	if !info.Observed || info.SourceLabel != "tmux:main" || info.IdentityTuple == nil || info.IdentityTuple.SocketPath != "/tmp/tmux-1000/default" {
		t.Fatalf("Info mismatch: %+v", info)
	}
	s1.SetClient(nil)
	s1.Close("gone")
	if s1.State() != StateClosed {
		t.Fatalf("State after Close = %q, want closed", s1.State())
	}

	// Herdr observed session accessors.
	sh := NewObservedSession(ObservedSessionSpec{
		OwnerID:         7,
		HostID:          42,
		HostName:        "dev-box",
		Persistence:     "herdr",
		MuxSession:      "work",
		HerdrSession:    "work",
		HerdrSocketPath: "/run/user/1000/herdr/work.sock",
		HerdrSessionDir: "/run/user/1000/herdr/work",
		SourceLabel:     "herdr:work",
		IdentityTuple: ObservedIdentity{
			HostID:      42,
			MuxKind:     "herdr",
			SocketPath:  "/run/user/1000/herdr/work.sock",
			ServerID:    "srv-abc",
			SessionID:   "work",
			SessionName: "work",
			SessionDir:  "/run/user/1000/herdr/work",
		},
	})
	if sh.BoundHerdrSock() != "/run/user/1000/herdr/work.sock" || sh.BoundHerdrDir() != "/run/user/1000/herdr/work" {
		t.Fatalf("bound herdr identity mismatch: sock=%q dir=%q", sh.BoundHerdrSock(), sh.BoundHerdrDir())
	}
	if sh.CurrentMuxSession() != "work" {
		t.Fatalf("herdr CurrentMuxSession = %q, want work", sh.CurrentMuxSession())
	}
}
