package store

import (
	"context"
	"errors"
	"testing"
)

func TestDeleteCredentialAtomicAndUpdateHostRequiresCredential(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateUser(ctx, "root", "", "x", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser(ctx, "alice", "", "x", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	pwCredID, err := s.ReserveCredential(ctx, u.ID, "pw", CredPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	keyCredID, err := s.ReserveCredential(ctx, u.ID, "k1", CredPrivateKey, "ssh-ed25519 AAAA")
	if err != nil {
		t.Fatal(err)
	}
	h, err := s.CreateHost(ctx, &Host{
		OwnerID: u.ID, Name: "box", Address: "10.0.0.1", Port: 22, Username: "alice",
		Auth: AuthPassword, CredentialID: &pwCredID, Persistence: PersistTmux,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Switch host to keyCredID.
	h.Auth = AuthKey
	h.CredentialID = &keyCredID
	if err := s.UpdateHost(ctx, h, true); err != nil {
		t.Fatalf("UpdateHost to key: %v", err)
	}

	// Deleting keyCredID while referenced must fail atomically with ErrInUse.
	if err := s.DeleteCredential(ctx, u.ID, keyCredID); !errors.Is(err, ErrInUse) {
		t.Fatalf("DeleteCredential(in-use) = %v, want ErrInUse", err)
	}
	users, err := s.HostsUsingCredential(ctx, u.ID, keyCredID)
	if err != nil || len(users) != 1 || users[0] != "box" {
		t.Fatalf("HostsUsingCredential = %v (%v), want [box]", users, err)
	}
	// Host and credential remain intact.
	gotHost, err := s.Host(ctx, u.ID, h.ID)
	if err != nil || gotHost.Auth != AuthKey || gotHost.CredentialID == nil || *gotHost.CredentialID != keyCredID {
		t.Fatalf("host after refused delete: %+v (%v)", gotHost, err)
	}

	// Delete another unused key, then try to point host to it -> ErrCredentialMissing.
	key2ID, err := s.ReserveCredential(ctx, u.ID, "k2", CredPrivateKey, "ssh-ed25519 BBBB")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCredential(ctx, u.ID, key2ID); err != nil {
		t.Fatalf("DeleteCredential(unused): %v", err)
	}
	if err := s.DeleteCredential(ctx, u.ID, key2ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteCredential(already gone) = %v, want ErrNotFound", err)
	}
	gotHost.Auth = AuthKey
	gotHost.CredentialID = &key2ID
	if err := s.UpdateHost(ctx, gotHost, true); !errors.Is(err, ErrCredentialMissing) {
		t.Fatalf("UpdateHost with deleted key = %v, want ErrCredentialMissing", err)
	}
	// Host still points to keyCredID.
	stillHost, _ := s.Host(ctx, u.ID, h.ID)
	if stillHost.CredentialID == nil || *stillHost.CredentialID != keyCredID {
		t.Fatalf("host changed after ErrCredentialMissing: %+v", stillHost)
	}
}
