package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

// OIDCIdentity is an account's binding to an identity of a single sign-on
// provider: its issuer and its subject for the person, and what it said of
// them last (for showing only: never for telling who someone is).
type OIDCIdentity struct {
	Issuer       string `json:"issuer"`
	Subject      string `json:"subject"`
	UserID       int64  `json:"user_id"`
	UsernameHint string `json:"username_hint"`
	Email        string `json:"email"`
	Name         string `json:"name"`
	CreatedAt    int64  `json:"created_at"`
	LastLoginAt  int64  `json:"last_login_at"`
}

var (
	// ErrIdentityTaken: the identity is bound to another account.
	ErrIdentityTaken = errors.New("this single sign-on identity belongs to another account")
	// ErrAlreadyLinked: the account is bound to an identity of that provider already.
	ErrAlreadyLinked = errors.New("this account is already linked to that provider")
	// ErrNoPassword: the account has no password, single sign-on being its only way in.
	ErrNoPassword = errors.New("this account has no password")
	// ErrNoWayIn: the account's password may not be used to sign in (CORRAL_LOCAL_LOGIN).
	ErrNoWayIn = errors.New("this account may not sign in with its password")
	// ErrAlreadySetup: at least one account already exists.
	ErrAlreadySetup = errors.New("setup is already complete")
)

const identityCols = `issuer, subject, user_id, username_hint, email, name, created_at, last_login_at`

func scanIdentity(row interface{ Scan(...any) error }) (*OIDCIdentity, error) {
	i := &OIDCIdentity{}
	if err := row.Scan(&i.Issuer, &i.Subject, &i.UserID, &i.UsernameHint, &i.Email, &i.Name, &i.CreatedAt, &i.LastLoginAt); err != nil {
		return nil, notFound(err)
	}
	return i, nil
}

// IdentityBySubject is the binding of the provider's (issuer's) subject, or ErrNotFound.
func (s *Store) IdentityBySubject(ctx context.Context, issuer, subject string) (*OIDCIdentity, error) {
	return scanIdentity(s.db.QueryRowContext(ctx, `SELECT `+identityCols+` FROM oidc_identities WHERE issuer = ? AND subject = ?`, issuer, subject))
}

// IdentitiesOf: an account's bindings.
func (s *Store) IdentitiesOf(ctx context.Context, userID int64) ([]*OIDCIdentity, error) {
	return s.identities(ctx, `SELECT `+identityCols+` FROM oidc_identities WHERE user_id = ? ORDER BY issuer`, userID)
}

// AllIdentities: every account's bindings (the administrators' list of users).
func (s *Store) AllIdentities(ctx context.Context) ([]*OIDCIdentity, error) {
	return s.identities(ctx, `SELECT `+identityCols+` FROM oidc_identities ORDER BY user_id, issuer`)
}

func (s *Store) identities(ctx context.Context, q string, args ...any) ([]*OIDCIdentity, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*OIDCIdentity
	for rows.Next() {
		i, err := scanIdentity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// CreateSSOUser makes an enabled account for an identity signing in the first
// time (no password: single sign-on its way in) and binds it, in one
// transaction. Its user name is base, or base-2, base-3 … — the first no
// account has: never one taken, an existing account's whoever it is.
// ErrIdentityTaken where the identity was bound meanwhile.
func (s *Store) CreateSSOUser(ctx context.Context, id *OIDCIdentity, base, displayName, role string) (*User, error) {
	return s.CreateSSOUserWith(ctx, id, base, displayName, role, false)
}

// CreateSSOUserWith is CreateSSOUser with an explicit disabled flag. When
// disabled is true (pending administrator approval), last_login_at is left at 0
// until the account is enabled and signs in.
func (s *Store) CreateSSOUserWith(ctx context.Context, id *OIDCIdentity, base, displayName, role string, disabled bool) (*User, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := s.unix()
	var uid int64
	for n := 1; n <= 100 && uid == 0; n++ {
		name := base
		if n > 1 {
			suffix := "-" + strconv.Itoa(n)
			name = trimTo(base, 32-len(suffix)) + suffix
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO users (username, display_name, password_hash, role, disabled, created_at, password_changed_at, must_change_password) VALUES (?, ?, '', ?, ?, ?, ?, 0)`,
			name, displayName, role, boolInt(disabled), now, now)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				continue
			}
			return nil, err
		}
		uid, _ = res.LastInsertId()
	}
	if uid == 0 {
		return nil, ErrUsernameTaken
	}
	lastLoginAt := now
	if disabled {
		lastLoginAt = 0
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO oidc_identities (`+identityCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id.Issuer, id.Subject, uid, id.UsernameHint, id.Email, id.Name, now, lastLoginAt); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, ErrIdentityTaken
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.UserByID(ctx, uid)
}

// CreateFirstSSOAdmin atomically creates the first administrator account bound
// to an OIDC identity when no users exist yet (used when CORRAL_LOCAL_LOGIN=off).
// Returns the newly created user ID once committed, or ErrAlreadySetup if any
// user already exists.
func (s *Store) CreateFirstSSOAdmin(ctx context.Context, id *OIDCIdentity, base, displayName string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return 0, err
	}
	if count > 0 {
		return 0, ErrAlreadySetup
	}
	now := s.unix()
	name := trimTo(base, 32)
	res, err := tx.ExecContext(ctx,
		`INSERT INTO users (username, display_name, password_hash, role, disabled, created_at, password_changed_at, must_change_password) VALUES (?, ?, '', ?, 0, ?, ?, 0)`,
		name, displayName, RoleAdmin, now, now)
	if err != nil {
		return 0, err
	}
	uid, _ := res.LastInsertId()
	if _, err := tx.ExecContext(ctx, `INSERT INTO oidc_identities (`+identityCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id.Issuer, id.Subject, uid, id.UsernameHint, id.Email, id.Name, now, now); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return uid, nil
}

// trimTo cuts s to at most n bytes, not inside a character.
func trimTo(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// LinkIdentity binds an identity to an account that asked for it (signed
// in, and signed in at the provider as it). ErrIdentityTaken: another
// account's; ErrAlreadyLinked: this one has an identity of that provider.
func (s *Store) LinkIdentity(ctx context.Context, userID int64, id *OIDCIdentity) error {
	return s.linkIdentity(ctx, userID, "", id)
}

func (s *Store) linkIdentity(ctx context.Context, userID int64, loginHash string, id *OIDCIdentity) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if loginHash != "" {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM login_sessions l JOIN users u ON u.id = l.user_id
			WHERE l.token_hash = ? AND l.user_id = ? AND u.disabled = 0`, loginHash, userID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
	}
	var owner int64
	switch err := tx.QueryRowContext(ctx, `SELECT user_id FROM oidc_identities WHERE issuer = ? AND subject = ?`, id.Issuer, id.Subject).Scan(&owner); {
	case err == nil && owner == userID:
		return nil // (already this one's)
	case err == nil:
		return ErrIdentityTaken
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM oidc_identities WHERE user_id = ? AND issuer = ?`, userID, id.Issuer).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrAlreadyLinked
	}
	now := s.unix()
	if _, err := tx.ExecContext(ctx, `INSERT INTO oidc_identities (`+identityCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id.Issuer, id.Subject, userID, id.UsernameHint, id.Email, id.Name, now, now); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrIdentityTaken
		}
		return err
	}
	return tx.Commit()
}

// LinkIdentityForLogin is LinkIdentity for an account that asked from login
// loginHash: only while that login is still signed in and the account is
// not disabled, checked in the same transaction (ErrNotFound where not) —
// a login signed out, or ended by a password reset, meanwhile links nothing.
func (s *Store) LinkIdentityForLogin(ctx context.Context, userID int64, loginHash string, id *OIDCIdentity) error {
	return s.linkIdentity(ctx, userID, loginHash, id)
}

// UnlinkIdentity removes an account's binding to the provider (issuer), and
// ends the logins made by it. ErrNoPassword where the account has no
// password (it would have no way in left); ErrNotFound where it had none.
// It gives back the logins ended.
// usable says, of the account's role as it is in the transaction, whether
// its password may be used to sign in (CORRAL_LOCAL_LOGIN): where not,
// ErrNoWayIn — unlinked, it would have none.
func (s *Store) UnlinkIdentity(ctx context.Context, userID int64, issuer string, usable func(role string) bool) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var hash, role string
	if err := tx.QueryRowContext(ctx, `SELECT password_hash, role FROM users WHERE id = ?`, userID).Scan(&hash, &role); err != nil {
		return nil, notFound(err)
	}
	if hash == "" {
		return nil, ErrNoPassword
	}
	if usable != nil && !usable(role) {
		return nil, ErrNoWayIn
	}
	var subject string
	if err := tx.QueryRowContext(ctx, `SELECT subject FROM oidc_identities WHERE user_id = ? AND issuer = ?`, userID, issuer).Scan(&subject); err != nil {
		return nil, notFound(err)
	}
	ended, err := endOIDCLogins(ctx, tx, issuer, subject, "")
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM oidc_identities WHERE user_id = ? AND issuer = ?`, userID, issuer); err != nil {
		return nil, err
	}
	return ended, tx.Commit()
}

// TouchIdentity notes a sign-in by the identity, and what the provider said
// of the person this time.
func (s *Store) TouchIdentity(ctx context.Context, id *OIDCIdentity) error {
	_, err := s.db.ExecContext(ctx, `UPDATE oidc_identities SET username_hint = ?, email = ?, name = ?, last_login_at = ? WHERE issuer = ? AND subject = ?`,
		id.UsernameHint, id.Email, id.Name, s.unix(), id.Issuer, id.Subject)
	return err
}

// CreateSSOLogin makes a login single sign-on let in, noted as made by it
// (the identity, the provider's session sid), in one transaction: only
// while the account is not disabled, still has the password it had
// (verifiedHash; "" for none), and is still bound to that identity — not
// one unlinked or disabled meanwhile. ErrNotFound where it is not so.
func (s *Store) CreateSSOLogin(ctx context.Context, tokenHash string, userID int64, verifiedHash, ip, ua, issuer, subject, sid string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.unix()
	if err := affectedOrNotFound(tx.ExecContext(ctx,
		`INSERT INTO login_sessions (token_hash, user_id, created_at, last_seen_at, ip, user_agent, auth_method)
		 SELECT ?, id, ?, ?, ?, ?, ? FROM users WHERE id = ? AND password_hash = ? AND disabled = 0
		   AND EXISTS (SELECT 1 FROM oidc_identities WHERE issuer = ? AND subject = ? AND user_id = users.id)`,
		tokenHash, now, now, ip, ua, LoginMethodOIDC, userID, verifiedHash, issuer, subject)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO oidc_logins (token_hash, issuer, subject, sid) VALUES (?, ?, ?, ?)`, tokenHash, issuer, subject, sid); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordOIDCLogin notes that a login was made by single sign-on as the
// identity, in the provider's session sid ("" where it gave none).
func (s *Store) RecordOIDCLogin(ctx context.Context, tokenHash, issuer, subject, sid string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO oidc_logins (token_hash, issuer, subject, sid) VALUES (?, ?, ?, ?)`, tokenHash, issuer, subject, sid); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE login_sessions SET auth_method = ? WHERE token_hash = ?`, LoginMethodOIDC, tokenHash); err != nil {
		return err
	}
	return tx.Commit()
}

// OIDCLoginOf: the identity a login was made by single sign-on as (ok false:
// not by single sign-on).
func (s *Store) OIDCLoginOf(ctx context.Context, tokenHash string) (issuer, subject, sid string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT issuer, subject, sid FROM oidc_logins WHERE token_hash = ?`, tokenHash).Scan(&issuer, &subject, &sid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", false, nil
	}
	return issuer, subject, sid, err == nil, err
}

// EndOIDCLogins ends the logins single sign-on made — for back-channel
// logout: those of the provider's session sid where one is given (and, with
// it, of subject where that is given too), else all of subject's. Logins
// made with a password are not among them. It gives back the logins ended,
// with their accounts.
func (s *Store) EndOIDCLogins(ctx context.Context, issuer, subject, sid string) (map[string]int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := `SELECT l.token_hash, s.user_id FROM oidc_logins l JOIN login_sessions s ON s.token_hash = l.token_hash WHERE l.issuer = ?`
	args := []any{issuer}
	if sid != "" {
		q += ` AND l.sid = ?`
		args = append(args, sid)
	}
	if subject != "" {
		q += ` AND l.subject = ?`
		args = append(args, subject)
	}
	if sid == "" && subject == "" {
		return nil, errors.New("neither a subject nor a session")
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for rows.Next() {
		var h string
		var uid int64
		if err := rows.Scan(&h, &uid); err != nil {
			rows.Close()
			return nil, err
		}
		out[h] = uid
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for h := range out {
		if _, err := tx.ExecContext(ctx, `DELETE FROM login_sessions WHERE token_hash = ?`, h); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit()
}

// endOIDCLogins: EndOIDCLogins of subject in a transaction of the caller's.
func endOIDCLogins(ctx context.Context, tx *sql.Tx, issuer, subject, sid string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT token_hash FROM oidc_logins WHERE issuer = ? AND subject = ?`, issuer, subject)
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, h)
	}
	rows.Close()
	for _, h := range out {
		if _, err := tx.ExecContext(ctx, `DELETE FROM login_sessions WHERE token_hash = ?`, h); err != nil {
			return nil, err
		}
	}
	return out, rows.Err()
}

// SyncSSORole sets the role single sign-on's groups give an account (want),
// once its login (tokenHash) is made: only while that login still stands and
// the identity is still bound to the account, in one transaction — a sign-in
// refused or undone meanwhile changes no role — and never leaving no
// enabled administrator (kept true: left as it was). It gives back the role
// it had.
func (s *Store) SyncSSORole(ctx context.Context, tokenHash string, userID int64, issuer, subject, want string) (was string, kept bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `SELECT u.role FROM users u
		JOIN login_sessions l ON l.user_id = u.id AND l.token_hash = ?
		JOIN oidc_identities i ON i.user_id = u.id AND i.issuer = ? AND i.subject = ?
		WHERE u.id = ? AND u.disabled = 0`, tokenHash, issuer, subject, userID).Scan(&was); err != nil {
		return "", false, notFound(err)
	}
	if was == want {
		return was, false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ?`, want, userID); err != nil {
		return "", false, err
	}
	var admins int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ? AND disabled = 0`, RoleAdmin).Scan(&admins); err != nil {
		return "", false, err
	}
	if admins == 0 {
		return was, true, nil // (rolled back: the last one stays one)
	}
	return was, false, tx.Commit()
}

// HasPassword: the account has a password (not single sign-on alone).
func (u *User) HasPassword() bool { return u.passwordHash != "" }
