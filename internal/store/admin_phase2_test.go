package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestDeleteUserGuardedAndInviteHistory(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })

	admin1, err := s.CreateUser(ctx, "admin1", "Admin One", "hash1", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	admin2, err := s.CreateUser(ctx, "admin2", "Admin Two", "hash2", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}

	// admin2 creates an invite redeemed by carol, and another unused invite.
	invUsedID, err := s.CreateInvite(ctx, "tok-used", RoleMember, "for carol", admin2.ID, now.Add(time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	carol, err := s.RedeemInvite(ctx, "tok-used", "carol", "Carol", "hash3")
	if err != nil {
		t.Fatal(err)
	}
	invUnusedID, err := s.CreateInvite(ctx, "tok-unused", RoleMember, "spare", admin2.ID, now.Add(time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}

	// Self-delete is refused.
	if _, err := s.DeleteUserGuarded(ctx, admin1.ID, admin1.ID); !errors.Is(err, ErrCannotDeleteSelf) {
		t.Fatalf("self delete: got %v, want ErrCannotDeleteSelf", err)
	}
	// Enabled user cannot be deleted.
	if _, err := s.DeleteUserGuarded(ctx, admin2.ID, admin1.ID); !errors.Is(err, ErrUserNotDisabled) {
		t.Fatalf("enabled delete: got %v, want ErrUserNotDisabled", err)
	}

	// Give admin2 hosts (including a jump host), credentials, settings, recordings, audit.
	jumpHost, err := s.CreateHost(ctx, &Host{
		OwnerID: admin2.ID, Name: "bastion", Address: "10.0.0.1", Port: 22, Username: "u",
		Auth: AuthPassword, CredentialID: ptrInt64(mustCred(t, s, admin2.ID, CredPassword)),
		Persistence: PersistNone, TmuxSession: "corral",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateHost(ctx, &Host{
		OwnerID: admin2.ID, Name: "inner", Address: "10.0.0.2", Port: 22, Username: "u",
		Auth: AuthAsk, JumpHostID: &jumpHost.ID, Persistence: PersistNone, TmuxSession: "corral",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveUserSettings(ctx, admin2.ID, `{"theme":"dark"}`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRecording(ctx, &Recording{
		ID: "rec12345678", OwnerID: admin2.ID, OwnerName: admin2.Username,
		HostID: jumpHost.ID, HostName: jumpHost.Name, StartedAt: now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Audit(ctx, &admin2.ID, admin2.Username, "login.success", admin2.Username, "198.51.100.7", nil); err != nil {
		t.Fatal(err)
	}

	// Deleting when no enabled admin would remain is refused with ErrLastAdmin.
	if err := s.SetDisabled(ctx, admin1.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDisabled(ctx, admin2.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteUserGuarded(ctx, admin2.ID, admin1.ID); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("delete leaving zero active admins: got %v, want ErrLastAdmin", err)
	}
	if err := s.SetDisabled(ctx, admin1.ID, false); err != nil {
		t.Fatal(err)
	}

	// Disable admin2, then delete admin2.
	disabled := true
	if err := s.UpdateUserGuarded(ctx, admin2.ID, nil, &disabled); err != nil {
		t.Fatal(err)
	}
	summary, err := s.DeleteUserGuarded(ctx, admin2.ID, admin1.ID)
	if err != nil {
		t.Fatalf("delete admin2: %v", err)
	}
	if summary.Username != "admin2" || summary.HostCount != 2 || len(summary.RecordingIDs) != 1 || summary.RecordingIDs[0] != "rec12345678" {
		t.Fatalf("unexpected summary: %+v", summary)
	}

	// Invites created by admin2 survive with created_by_username preserved and created_by cleared.
	inv1, err := s.InviteByID(ctx, invUsedID)
	if err != nil {
		t.Fatalf("InviteByID used: %v", err)
	}
	if inv1.CreatedBy != 0 || inv1.CreatedByUsername != "admin2" || inv1.UsedByUsername != carol.Username {
		t.Fatalf("used invite mismatch: %+v", inv1)
	}
	inv2, err := s.InviteByID(ctx, invUnusedID)
	if err != nil {
		t.Fatalf("InviteByID unused: %v", err)
	}
	if inv2.CreatedBy != 0 || inv2.CreatedByUsername != "admin2" {
		t.Fatalf("unused invite mismatch: %+v", inv2)
	}

	// Owned rows are gone.
	if n, _ := s.CountHosts(ctx, admin2.ID); n != 0 {
		t.Fatalf("expected 0 hosts, got %d", n)
	}
	if creds, _ := s.ListCredentials(ctx, admin2.ID); len(creds) != 0 {
		t.Fatalf("expected 0 credentials, got %d", len(creds))
	}
	if n, _ := s.CountRecordings(ctx, admin2.ID); n != 0 {
		t.Fatalf("expected 0 recordings, got %d", n)
	}

	// Audit log entry survives and is flagged user_deleted=true, even after recreating "admin2".
	now = now.Add(time.Minute)
	newAdmin2, err := s.CreateUser(ctx, "admin2", "New Admin Two", "hash-new", RoleMember)
	if err != nil {
		t.Fatalf("recreate admin2: %v", err)
	}
	if newAdmin2.ID == admin2.ID {
		t.Fatalf("expected fresh autoincrement ID, got same %d", newAdmin2.ID)
	}
	entries, err := s.ListAudit(ctx, AuditQuery{})
	if err != nil || len(entries) != 1 {
		t.Fatalf("ListAudit: len=%d err=%v", len(entries), err)
	}
	if !entries[0].UserDeleted || entries[0].Username != "admin2" || entries[0].UserID == nil || *entries[0].UserID != admin2.ID {
		t.Fatalf("expected deleted-user audit entry pointing to old ID %d, got %+v", admin2.ID, entries[0])
	}
	// Filtering by new admin2 must NOT return old admin2's records.
	filtered, err := s.ListAudit(ctx, AuditQuery{UserID: &newAdmin2.ID, SignInAs: newAdmin2.Username, SignInSince: newAdmin2.CreatedAt})
	if err != nil || len(filtered) != 0 {
		t.Fatalf("expected 0 audit entries for recreated user, got %+v err=%v", filtered, err)
	}
}

func TestDeleteVsReEnableRaceStore(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	admin, err := s.CreateUser(ctx, "admin", "Admin", "h", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	for iter := 0; iter < 20; iter++ {
		u, err := s.CreateUser(ctx, "target-"+string(rune('a'+iter)), "", "h", RoleMember)
		if err != nil {
			t.Fatal(err)
		}
		dis := true
		if err := s.UpdateUserGuarded(ctx, u.ID, nil, &dis); err != nil {
			t.Fatal(err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		var delErr, enErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, delErr = s.DeleteUserGuarded(ctx, u.ID, admin.ID)
		}()
		go func() {
			defer wg.Done()
			<-start
			en := false
			enErr = s.UpdateUserGuarded(ctx, u.ID, nil, &en)
		}()
		close(start)
		wg.Wait()

		if (delErr == nil) == (enErr == nil) {
			t.Fatalf("iter %d: expected exactly one winner, got delErr=%v enErr=%v", iter, delErr, enErr)
		}
		if delErr == nil {
			// Delete won: user must not exist and re-enable must have failed with ErrNotFound.
			if !errors.Is(enErr, ErrNotFound) {
				t.Fatalf("iter %d: delete won but re-enable got %v (want ErrNotFound)", iter, enErr)
			}
			if _, err := s.UserByID(ctx, u.ID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("iter %d: deleted user still exists: %v", iter, err)
			}
		} else {
			// Re-enable won: delete must have failed with ErrUserNotDisabled and user must be enabled.
			if !errors.Is(delErr, ErrUserNotDisabled) {
				t.Fatalf("iter %d: re-enable won but delete got %v (want ErrUserNotDisabled)", iter, delErr)
			}
			got, err := s.UserByID(ctx, u.ID)
			if err != nil || got.Disabled {
				t.Fatalf("iter %d: expected enabled user, got %+v err=%v", iter, got, err)
			}
		}
	}
}

func TestSecurityPolicyClearsPasswordCiphertextsAndKeepsKeys(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	admin, _ := s.CreateUser(ctx, "admin", "Admin", "h", RoleAdmin)
	bob, _ := s.CreateUser(ctx, "bob", "Bob", "h", RoleMember)

	pwCred1 := mustCred(t, s, bob.ID, CredPassword)
	pwCred2 := mustCred(t, s, bob.ID, CredPassword)
	keyCred := mustCred(t, s, bob.ID, CredPrivateKey)

	jump, err := s.CreateHost(ctx, &Host{
		OwnerID: bob.ID, Name: "jump-pw", Address: "10.0.0.1", Port: 22, Username: "u",
		Auth: AuthPassword, CredentialID: &pwCred1, Persistence: PersistNone, TmuxSession: "corral",
	})
	if err != nil {
		t.Fatal(err)
	}
	inner, err := s.CreateHost(ctx, &Host{
		OwnerID: bob.ID, Name: "inner", Address: "10.0.0.2", Port: 22, Username: "u",
		Auth: AuthPassword, CredentialID: &pwCred2, JumpHostID: &jump.ID, Persistence: PersistNone, TmuxSession: "corral",
	})
	if err != nil {
		t.Fatal(err)
	}
	keyHost, err := s.CreateHost(ctx, &Host{
		OwnerID: bob.ID, Name: "key-box", Address: "10.0.0.3", Port: 22, Username: "u",
		Auth: AuthKey, CredentialID: &keyCred, Persistence: PersistNone, TmuxSession: "corral",
	})
	if err != nil {
		t.Fatal(err)
	}

	impact, err := s.PreviewSavedPasswordImpact(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if impact.TotalHosts != 2 || len(impact.ByUser) != 1 || impact.ByUser[0].Count != 2 {
		t.Fatalf("unexpected impact: %+v", impact)
	}
	if len(impact.JumpHosts) != 1 || impact.JumpHosts[0].HostID != jump.ID || impact.JumpHosts[0].DependentCount != 1 {
		t.Fatalf("unexpected jump impact: %+v", impact.JumpHosts)
	}

	on := true
	pol, cleared, err := s.UpdateSecurityPolicy(ctx, admin.ID, nil, &on)
	if err != nil {
		t.Fatal(err)
	}
	if !pol.ForbidSavedPassword || cleared == nil || cleared.HostsCleared != 2 || cleared.CredentialsDeleted != 2 {
		t.Fatalf("unexpected update result: pol=%+v cleared=%+v", pol, cleared)
	}

	// Verify password rows are physically deleted from credentials table while private_key remains.
	var pwRows, keyRows int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM credentials WHERE kind = ?`, CredPassword).Scan(&pwRows)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM credentials WHERE kind = ?`, CredPrivateKey).Scan(&keyRows)
	if pwRows != 0 || keyRows != 1 {
		t.Fatalf("credentials after clear: password=%d private_key=%d (want 0, 1)", pwRows, keyRows)
	}

	// Verify affected hosts became auth='ask' with credential_id=NULL, inner keeps jump_host_id, keyHost untouched.
	gotJump, _ := s.Host(ctx, bob.ID, jump.ID)
	gotInner, _ := s.Host(ctx, bob.ID, inner.ID)
	gotKey, _ := s.Host(ctx, bob.ID, keyHost.ID)
	if gotJump.Auth != AuthAsk || gotJump.CredentialID != nil {
		t.Fatalf("jump host not cleared: %+v", gotJump)
	}
	if gotInner.Auth != AuthAsk || gotInner.CredentialID != nil || gotInner.JumpHostID == nil || *gotInner.JumpHostID != jump.ID {
		t.Fatalf("inner host mismatch: %+v", gotInner)
	}
	if gotKey.Auth != AuthKey || gotKey.CredentialID == nil || *gotKey.CredentialID != keyCred {
		t.Fatalf("key host should be untouched: %+v", gotKey)
	}

	// Store-level atomic guard rejects new password hosts while policy is on.
	if _, err := s.CreateHost(ctx, &Host{
		OwnerID: bob.ID, Name: "blocked", Address: "10.0.0.4", Port: 22, Username: "u",
		Auth: AuthPassword, Persistence: PersistNone, TmuxSession: "corral",
	}); !errors.Is(err, ErrSavedPasswordForbidden) {
		t.Fatalf("CreateHost password under policy: got %v, want ErrSavedPasswordForbidden", err)
	}
}

func mustCred(t *testing.T, s *Store, ownerID int64, kind string) int64 {
	t.Helper()
	id, err := s.ReserveCredential(context.Background(), ownerID, "c", kind, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FillCredential(context.Background(), ownerID, id, []byte("secret-ciphertext"), []byte("wrapped"), "k1"); err != nil {
		t.Fatal(err)
	}
	return id
}

func ptrInt64(v int64) *int64 { return &v }
