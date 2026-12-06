package store

import (
	"context"
	"testing"
)

func TestLoginAuthMethodMigrationAndBackfill(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	admin, err := st.CreateUser(ctx, "admin", "Admin", "hash-a", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	member, err := st.CreateUser(ctx, "member", "Member", "hash-m", RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.LinkIdentity(ctx, member.ID, &OIDCIdentity{Issuer: "https://idp.example", Subject: "sub-m"}); err != nil {
		t.Fatal(err)
	}

	// Password session records LoginMethodPassword.
	if err := st.CreateLoginSession(ctx, "pw-1", member.ID, "127.0.0.1", "ua"); err != nil {
		t.Fatal(err)
	}
	ls, err := st.LoginSessionByHash(ctx, "pw-1")
	if err != nil || ls.AuthMethod != LoginMethodPassword {
		t.Fatalf("password session auth_method = %q, err=%v", ls.AuthMethod, err)
	}

	// SSO session records LoginMethodOIDC.
	if err := st.CreateSSOLogin(ctx, "sso-1", member.ID, "hash-m", "127.0.0.1", "ua", "https://idp.example", "sub-m", "sid-1"); err != nil {
		t.Fatal(err)
	}
	ls, err = st.LoginSessionByHash(ctx, "sso-1")
	if err != nil || ls.AuthMethod != LoginMethodOIDC {
		t.Fatalf("sso session auth_method = %q, err=%v", ls.AuthMethod, err)
	}

	// RecordOIDCLogin also updates auth_method to oidc.
	if err := st.CreateLoginSession(ctx, "sso-2", admin.ID, "127.0.0.1", "ua"); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordOIDCLogin(ctx, "sso-2", "https://idp.example", "sub-a", ""); err != nil {
		t.Fatal(err)
	}
	ls, err = st.LoginSessionByHash(ctx, "sso-2")
	if err != nil || ls.AuthMethod != LoginMethodOIDC {
		t.Fatalf("RecordOIDCLogin auth_method = %q, err=%v", ls.AuthMethod, err)
	}

	// Simulate pre-migration backfill behavior: inserting an oidc_logins row on a
	// password-defaulted session and running the backfill statement updates only SSO rows.
	if err := st.CreateLoginSession(ctx, "legacy-pw", admin.ID, "127.0.0.1", "ua"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLoginSession(ctx, "legacy-sso", member.ID, "127.0.0.1", "ua"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO oidc_logins (token_hash, issuer, subject, sid) VALUES ('legacy-sso', 'https://idp.example', 'sub-m', '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE login_sessions SET auth_method = 'oidc' WHERE token_hash IN (SELECT token_hash FROM oidc_logins)`); err != nil {
		t.Fatal(err)
	}
	if ls, err := st.LoginSessionByHash(ctx, "legacy-pw"); err != nil || ls.AuthMethod != LoginMethodPassword {
		t.Fatalf("legacy-pw auth_method = %q, err=%v", ls.AuthMethod, err)
	}
	if ls, err := st.LoginSessionByHash(ctx, "legacy-sso"); err != nil || ls.AuthMethod != LoginMethodOIDC {
		t.Fatalf("legacy-sso auth_method = %q, err=%v", ls.AuthMethod, err)
	}

	// LoginRule respects LocalLogin for HasLogin.
	now := st.unix()
	if err := st.DeleteLoginSession(ctx, "sso-1"); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteLoginSession(ctx, "legacy-sso"); err != nil {
		t.Fatal(err)
	}
	// Now member has only password session "pw-1".
	ok, err := st.HasLogin(ctx, member.ID, LoginRule{SeenSince: now - 60, CreatedSince: now - 60, LocalLogin: "all"})
	if err != nil || !ok {
		t.Fatalf("HasLogin(all) = %v, %v; want true", ok, err)
	}
	ok, err = st.HasLogin(ctx, member.ID, LoginRule{SeenSince: now - 60, CreatedSince: now - 60, LocalLogin: "admins"})
	if err != nil || ok {
		t.Fatalf("HasLogin(admins) for member password session = %v, %v; want false", ok, err)
	}
	ok, err = st.HasLogin(ctx, admin.ID, LoginRule{SeenSince: now - 60, CreatedSince: now - 60, LocalLogin: "admins"})
	if err != nil || !ok {
		t.Fatalf("HasLogin(admins) for admin = %v, %v; want true", ok, err)
	}
	// Delete admin's SSO session so admin only has legacy-pw, then off rejects it.
	if err := st.DeleteLoginSession(ctx, "sso-2"); err != nil {
		t.Fatal(err)
	}
	ok, err = st.HasLogin(ctx, admin.ID, LoginRule{SeenSince: now - 60, CreatedSince: now - 60, LocalLogin: "off"})
	if err != nil || ok {
		t.Fatalf("HasLogin(off) for admin password session = %v, %v; want false", ok, err)
	}
}
