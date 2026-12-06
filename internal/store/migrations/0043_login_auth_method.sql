-- Record how each login session was established ('password' or 'oidc') so
-- tightening CORRAL_LOCAL_LOGIN or demoting an administrator invalidates
-- existing password-created sessions. Legacy rows without an entry in
-- oidc_logins default to 'password'.
ALTER TABLE login_sessions ADD COLUMN auth_method TEXT NOT NULL DEFAULT 'password';
UPDATE login_sessions SET auth_method = 'oidc'
WHERE token_hash IN (SELECT token_hash FROM oidc_logins);
