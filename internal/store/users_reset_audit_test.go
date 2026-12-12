package store

import (
	"context"
	"strings"
	"testing"
)

func TestResetPasswordWithAuditTxAtomic(t *testing.T) {
	ctx := context.Background()
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "alice", "Alice", "hash-v1", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "login-1", u.ID, "127.0.0.1", "ua"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePersonalAccessToken(ctx, u.ID, "ci", "pat-hash-1", "crl_abc", "read", nil); err != nil {
		t.Fatal(err)
	}

	// 1. Force audit insertion failure: the entire password reset must roll back.
	if _, err := st.db.ExecContext(ctx, `CREATE TRIGGER block_audit_test BEFORE INSERT ON audit_log BEGIN SELECT RAISE(ABORT, 'audit blocked'); END;`); err != nil {
		t.Fatal(err)
	}
	err = st.ResetPasswordWithAuditTx(ctx, u.ID, "hash-v2", true, AuditRecord{
		Action: "user.cli_password_reset",
		Target: u.Username,
		Detail: map[string]any{"must_change": true},
	})
	if err == nil || !strings.Contains(err.Error(), "write audit record") {
		t.Fatalf("ResetPasswordWithAuditTx with failing audit = %v, want write audit record error", err)
	}

	uAfterFail, err := st.UserByID(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if uAfterFail.PasswordHash() != "hash-v1" || uAfterFail.MustChangePassword {
		t.Fatalf("user row mutated despite rollback: hash=%q mustChange=%v", uAfterFail.PasswordHash(), uAfterFail.MustChangePassword)
	}
	if _, err := st.LoginSessionByHash(ctx, "login-1"); err != nil {
		t.Fatalf("login session removed despite rollback: %v", err)
	}
	patAfterFail, err := st.PersonalAccessTokenByHash(ctx, "pat-hash-1")
	if err != nil || patAfterFail.RevokedAt != nil {
		t.Fatalf("PAT revoked despite rollback: pat=%+v err=%v", patAfterFail, err)
	}

	// 2. Drop the trigger: reset and audit commit atomically together.
	if _, err := st.db.ExecContext(ctx, `DROP TRIGGER block_audit_test;`); err != nil {
		t.Fatal(err)
	}
	if err := st.ResetPasswordWithAuditTx(ctx, u.ID, "hash-v2", true, AuditRecord{
		Action: "user.cli_password_reset",
		Target: u.Username,
		Detail: map[string]any{"must_change": true},
	}); err != nil {
		t.Fatalf("ResetPasswordWithAuditTx: %v", err)
	}

	uAfterOK, err := st.UserByID(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if uAfterOK.PasswordHash() != "hash-v2" || !uAfterOK.MustChangePassword {
		t.Fatalf("user row not updated: hash=%q mustChange=%v", uAfterOK.PasswordHash(), uAfterOK.MustChangePassword)
	}
	if _, err := st.LoginSessionByHash(ctx, "login-1"); err == nil {
		t.Fatal("expected login session to be revoked")
	}
	patAfterOK, err := st.PersonalAccessTokenByHash(ctx, "pat-hash-1")
	if err != nil || patAfterOK.RevokedAt == nil {
		t.Fatalf("expected PAT to be revoked: pat=%+v err=%v", patAfterOK, err)
	}
	entries, err := st.ListAudit(ctx, AuditQuery{Heads: []string{"user"}, Limit: 10})
	if err != nil || len(entries) != 1 || entries[0].Action != "user.cli_password_reset" || entries[0].Target != "alice" {
		t.Fatalf("audit entries = %+v (err=%v), want 1 user.cli_password_reset for alice", entries, err)
	}
}
