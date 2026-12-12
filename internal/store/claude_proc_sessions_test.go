package store

import (
	"context"
	"testing"
	"time"
)

func TestClaudeProcSessionsRecordAndExactBinding(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ctx := context.Background()
	u, err := s.CreateUser(ctx, "alice", "Alice", "hash", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	h, err := s.CreateHost(ctx, &Host{
		OwnerID:     u.ID,
		Name:        "devbox",
		Address:     "10.0.0.10",
		Port:        22,
		Username:    "dev",
		Auth:        AuthKey,
		Persistence: PersistHerdr,
	})
	if err != nil {
		t.Fatal(err)
	}

	base := ClaudeProcSession{
		OwnerID:       u.ID,
		HostID:        h.ID,
		HostConfig:    "cfg-host-a",
		BootID:        "11111111-1111-4111-8111-111111111111",
		HerdrInstance: "/run/herdr/default.sock\x00/tmp/herdr-inst-a",
		TerminalID:    "term-1",
		PID:           1234,
		ProcStart:     567890,
		SessionID:     "aaaaaaaa-1111-4111-8111-111111111111",
		ObservedAt:    time.Now().UnixMilli(),
	}
	if err := s.RecordClaudeProcSession(ctx, base); err != nil {
		t.Fatalf("RecordClaudeProcSession: %v", err)
	}

	ok, err := s.HasClaudeProcSession(ctx, base)
	if err != nil || !ok {
		t.Fatalf("exact match = (%v, %v), want (true, nil)", ok, err)
	}

	// Case-insensitive UUID normalization on lookup.
	upper := base
	upper.BootID = "11111111-1111-4111-8111-111111111111"
	upper.SessionID = "AAAAAAAA-1111-4111-8111-111111111111"
	if ok, err := s.HasClaudeProcSession(ctx, upper); err != nil || !ok {
		t.Fatalf("case-insensitive UUID match = (%v, %v), want (true, nil)", ok, err)
	}

	// Changing ANY binding field must fail closed (return false).
	cases := []struct {
		name string
		mut  func(*ClaudeProcSession)
	}{
		{"host_config", func(c *ClaudeProcSession) { c.HostConfig = "cfg-host-b" }},
		{"boot_id", func(c *ClaudeProcSession) { c.BootID = "22222222-2222-4222-8222-222222222222" }},
		{"herdr_instance", func(c *ClaudeProcSession) { c.HerdrInstance = "/run/herdr/default.sock\x00/tmp/herdr-inst-b" }},
		{"terminal_id", func(c *ClaudeProcSession) { c.TerminalID = "term-2" }},
		{"pid", func(c *ClaudeProcSession) { c.PID = 1235 }},
		{"proc_start", func(c *ClaudeProcSession) { c.ProcStart = 567891 }},
		{"session_id", func(c *ClaudeProcSession) { c.SessionID = "bbbbbbbb-2222-4222-8222-222222222222" }},
		{"empty_boot_id", func(c *ClaudeProcSession) { c.BootID = "" }},
		{"empty_terminal_id", func(c *ClaudeProcSession) { c.TerminalID = "" }},
	}
	for _, tc := range cases {
		cand := base
		tc.mut(&cand)
		if ok, err := s.HasClaudeProcSession(ctx, cand); err != nil || ok {
			t.Errorf("mismatch %s: got (%v, %v), want (false, nil)", tc.name, ok, err)
		}
	}
}
