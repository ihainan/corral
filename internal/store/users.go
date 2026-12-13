package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	RoleAdmin  = "admin"
	RoleMember = "member"
)

type User struct {
	ID                int64  `json:"id"`
	Username          string `json:"username"`
	DisplayName       string `json:"display_name"`
	Role              string `json:"role"`
	Disabled          bool   `json:"disabled"`
	CreatedAt         int64  `json:"created_at"`
	PasswordChangedAt int64  `json:"password_changed_at"`
	TOTP              bool   `json:"totp"` // two-step sign-in is on
	// The password was set by an administrator: the account must choose its
	// own before anything else (see the web server's request guard).
	MustChangePassword bool `json:"must_change_password"`
	// AvatarAt: when its picture was last set (unix seconds; 0: none) — the
	// picture's address carries it, so a new one is fetched, an old one cached.
	AvatarAt int64 `json:"avatar_at,omitempty"`

	passwordHash string
	failedLogins int
	lockedUntil  int64
}

func (u *User) PasswordHash() string { return u.passwordHash }
func (u *User) FailedLogins() int    { return u.failedLogins }
func (u *User) LockedUntil() int64   { return u.lockedUntil }
func (u *User) IsAdmin() bool        { return u.Role == RoleAdmin }

var ErrUsernameTaken = errors.New("username taken")

const userCols = `id, username, display_name, password_hash, role, disabled, failed_logins, locked_until, created_at, password_changed_at, totp_ciphertext IS NOT NULL, must_change_password, COALESCE((SELECT updated_at FROM user_avatars WHERE user_id = users.id), 0)`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	u := &User{}
	var disabled, mustChange int
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.passwordHash, &u.Role, &disabled,
		&u.failedLogins, &u.lockedUntil, &u.CreatedAt, &u.PasswordChangedAt, &u.TOTP, &mustChange, &u.AvatarAt)
	if err != nil {
		return nil, notFound(err)
	}
	u.Disabled = disabled != 0
	u.MustChangePassword = mustChange != 0
	return u, nil
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

func (s *Store) CreateUser(ctx context.Context, username, displayName, passwordHash, role string) (*User, error) {
	return s.CreateUserWith(ctx, username, displayName, passwordHash, role, false)
}

// CreateUserWith also says whether the account must choose its own password
// before anything else (an administrator chose this one).
func (s *Store) CreateUserWith(ctx context.Context, username, displayName, passwordHash, role string, mustChange bool) (*User, error) {
	now := s.unix()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users (username, display_name, password_hash, role, created_at, password_changed_at, must_change_password) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		username, displayName, passwordHash, role, now, now, boolInt(mustChange))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, ErrUsernameTaken
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.UserByID(ctx, id)
}

// CreateFirstAdmin atomically creates the first administrator account with a
// password when no users exist yet. Returns ErrAlreadySetup if any user already
// exists.
func (s *Store) CreateFirstAdmin(ctx context.Context, username, displayName, passwordHash string) (int64, error) {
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
	res, err := tx.ExecContext(ctx,
		`INSERT INTO users (username, display_name, password_hash, role, created_at, password_changed_at, must_change_password) VALUES (?, ?, ?, ?, ?, ?, 0)`,
		username, displayName, passwordHash, RoleAdmin, now, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return 0, ErrUsernameTaken
		}
		return 0, err
	}
	id, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) UserByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

func (s *Store) UserByName(ctx context.Context, username string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username = ?`, username))
}

func (s *Store) ListUsers(ctx context.Context) ([]*User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) CountActiveAdmins(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ? AND disabled = 0`, RoleAdmin).Scan(&n)
	return n, err
}

func (s *Store) ListActiveAdminIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM users WHERE role = ? AND disabled = 0 ORDER BY id ASC`, RoleAdmin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RecordLoginFailure increments the failure count atomically and returns the
// new count, so concurrent wrong guesses cannot each think they were the first.
func (s *Store) RecordLoginFailure(ctx context.Context, id int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `UPDATE users SET failed_logins = failed_logins + 1 WHERE id = ? RETURNING failed_logins`, id).Scan(&n)
	return n, err
}

// ExtendLockout pushes the lockout forward, never backward.
func (s *Store) ExtendLockout(ctx context.Context, id, until int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET locked_until = MAX(locked_until, ?) WHERE id = ?`, until, id)
	return err
}

func (s *Store) ResetLoginFailures(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET failed_logins = 0, locked_until = 0 WHERE id = ?`, id)
	return err
}

func (s *Store) SetPassword(ctx context.Context, id int64, hash string) error {
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, password_changed_at = ?, failed_logins = 0, locked_until = 0, must_change_password = 0 WHERE id = ?`, hash, s.unix(), id))
}

// ChangePasswordIf replaces the password only if it is still the one the
// caller verified and the caller's login still exists, and signs out every
// other login in the same transaction. A slow change request can therefore
// not undo an administrator's reset that happened meanwhile.
func (s *Store) ChangePasswordIf(ctx context.Context, userID int64, verifiedHash, newHash, keepSession string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM login_sessions WHERE token_hash = ? AND user_id = ?`, keepSession, userID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	now := s.unix()
	if err := affectedOrNotFound(tx.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, password_changed_at = ?, failed_logins = 0, locked_until = 0, must_change_password = 0
		 WHERE id = ? AND password_hash = ? AND disabled = 0`, newHash, now, userID, verifiedHash)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_sessions WHERE user_id = ? AND token_hash != ?`, userID, keepSession); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE personal_access_tokens SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`, now, userID); err != nil {
		return err
	}
	// The browser that changed the password stays signed in; its login counts
	// as created now so it passes the "older than the password" check.
	if _, err := tx.ExecContext(ctx, `UPDATE login_sessions SET created_at = ? WHERE token_hash = ?`, now, keepSession); err != nil {
		return err
	}
	return tx.Commit()
}

// ResetPasswordTx sets a new password and removes every login of the user in
// one transaction (the admin reset path); mustChange: the account must then
// choose its own.
func (s *Store) ResetPasswordTx(ctx context.Context, userID int64, hash string, mustChange bool) error {
	return s.resetPasswordTx(ctx, userID, hash, mustChange, nil)
}

// ResetPasswordWithAuditTx sets a new password, revokes every login and
// personal access token, clears saved tabs, and inserts an audit_log entry in
// the same SQLite transaction. If audit insertion fails, the entire reset is
// rolled back.
func (s *Store) ResetPasswordWithAuditTx(ctx context.Context, userID int64, hash string, mustChange bool, audit AuditRecord) error {
	return s.resetPasswordTx(ctx, userID, hash, mustChange, &audit)
}

func (s *Store) resetPasswordTx(ctx context.Context, userID int64, hash string, mustChange bool, audit *AuditRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.unix()
	if err := affectedOrNotFound(tx.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, password_changed_at = ?, failed_logins = 0, locked_until = 0, must_change_password = ? WHERE id = ?`, hash, now, boolInt(mustChange), userID)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_sessions WHERE user_id = ?`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE personal_access_tokens SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`, now, userID); err != nil {
		return err
	}
	// (Nothing of theirs opened again after a restart: with the logins, at once.)
	if err := deleteUserTabs(ctx, tx, userID); err != nil {
		return err
	}
	if audit != nil {
		if err := insertAudit(ctx, tx, now, audit.UserID, audit.Username, audit.Action, audit.Target, audit.IP, audit.Detail); err != nil {
			return fmt.Errorf("write audit record: %w", err)
		}
	}
	return tx.Commit()
}

var ErrLastAdmin = errors.New("at least one active administrator must remain")

// UpdateUserGuarded changes role and/or disabled state in one transaction and
// refuses a change that would leave no active administrator.
func (s *Store) UpdateUserGuarded(ctx context.Context, id int64, role *string, disabled *bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if role != nil {
		if err := affectedOrNotFound(tx.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ?`, *role, id)); err != nil {
			return err
		}
	}
	if disabled != nil {
		v := 0
		if *disabled {
			v = 1
		}
		if err := affectedOrNotFound(tx.ExecContext(ctx, `UPDATE users SET disabled = ? WHERE id = ?`, v, id)); err != nil {
			return err
		}
		if *disabled {
			now := s.unix()
			if _, err := tx.ExecContext(ctx, `DELETE FROM login_sessions WHERE user_id = ?`, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE personal_access_tokens SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`, now, id); err != nil {
				return err
			}
			// (Nothing of theirs opened again after a restart: with the logins, at once.)
			if err := deleteUserTabs(ctx, tx, id); err != nil {
				return err
			}
		}
	}
	var admins int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ? AND disabled = 0`, RoleAdmin).Scan(&admins); err != nil {
		return err
	}
	if admins == 0 {
		return ErrLastAdmin
	}
	return tx.Commit()
}

func (s *Store) SetDisabled(ctx context.Context, id int64, disabled bool) error {
	v := 0
	if disabled {
		v = 1
	}
	return affectedOrNotFound(s.db.ExecContext(ctx, `UPDATE users SET disabled = ? WHERE id = ?`, v, id))
}

func (s *Store) SetRole(ctx context.Context, id int64, role string) error {
	return affectedOrNotFound(s.db.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ?`, role, id))
}

func (s *Store) SetDisplayName(ctx context.Context, id int64, name string) error {
	return affectedOrNotFound(s.db.ExecContext(ctx, `UPDATE users SET display_name = ? WHERE id = ?`, name, id))
}

// Login sessions -----------------------------------------------------------

const (
	LoginMethodPassword = "password"
	LoginMethodOIDC     = "oidc"
)

type LoginSession struct {
	TokenHash       string
	UserID          int64
	CreatedAt       int64
	LastSeenAt      int64
	CookieExpiresAt int64
	IP              string
	UserAgent       string
	AuthMethod      string
}

func (s *Store) CreateLoginSession(ctx context.Context, tokenHash string, userID int64, ip, ua string) error {
	now := s.unix()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO login_sessions (token_hash, user_id, created_at, last_seen_at, ip, user_agent, auth_method) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		tokenHash, userID, now, now, ip, ua, LoginMethodPassword)
	return err
}

// CreateLoginSessionIfCurrent creates a login only if the account still has the
// password hash we verified and is not disabled. A sign-in that started before
// a password change or a disable therefore cannot complete after it.
// passwordOnly: also only if two-step sign-in is (still) off, so a password
// checked just before it was turned on cannot skip the code.
// adminOnly: only while the account is an administrator (CORRAL_LOCAL_LOGIN=admins:
// not one made an ordinary user since its password was checked).
func (s *Store) CreateLoginSessionIfCurrent(ctx context.Context, tokenHash string, userID int64, verifiedHash, ip, ua string, passwordOnly, adminOnly bool) error {
	now := s.unix()
	cond := ""
	if passwordOnly {
		cond = " AND totp_ciphertext IS NULL"
	}
	if adminOnly {
		cond += " AND role = '" + RoleAdmin + "'"
	}
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`INSERT INTO login_sessions (token_hash, user_id, created_at, last_seen_at, ip, user_agent, auth_method)
		 SELECT ?, id, ?, ?, ?, ?, ? FROM users WHERE id = ? AND password_hash = ? AND disabled = 0`+cond,
		tokenHash, now, now, ip, ua, LoginMethodPassword, userID, verifiedHash))
}

func (s *Store) LoginSessionByHash(ctx context.Context, tokenHash string) (*LoginSession, error) {
	ls := &LoginSession{}
	err := s.db.QueryRowContext(ctx,
		`SELECT token_hash, user_id, created_at, last_seen_at, cookie_expires_at, ip, user_agent, auth_method FROM login_sessions WHERE token_hash = ?`, tokenHash).
		Scan(&ls.TokenHash, &ls.UserID, &ls.CreatedAt, &ls.LastSeenAt, &ls.CookieExpiresAt, &ls.IP, &ls.UserAgent, &ls.AuthMethod)
	if err != nil {
		return nil, notFound(err)
	}
	return ls, nil
}

// SetLoginCookieExpiresAt records the unix expiry timestamp last issued in a
// Set-Cookie header for this login session.
func (s *Store) SetLoginCookieExpiresAt(ctx context.Context, tokenHash string, expiresAt int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE login_sessions SET cookie_expires_at = ? WHERE token_hash = ?`, expiresAt, tokenHash)
	return err
}

// SetLoginCookieMaxAge records cookie_expires_at relative to the session's
// stored created_at timestamp when a fresh session cookie is issued.
func (s *Store) SetLoginCookieMaxAge(ctx context.Context, tokenHash string, maxAgeSeconds int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE login_sessions SET cookie_expires_at = created_at + ? WHERE token_hash = ?`, maxAgeSeconds, tokenHash)
	return err
}

func (s *Store) TouchLoginSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE login_sessions SET last_seen_at = ? WHERE token_hash = ?`, s.unix(), tokenHash)
	return err
}

// LastSeenByUser: of each account with a sign-in still kept, when it was
// last used (unix seconds) — the users page's "last active".
func (s *Store) LastSeenByUser(ctx context.Context) (map[int64]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, MAX(last_seen_at) FROM login_sessions GROUP BY user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var id, at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}

func (s *Store) DeleteLoginSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM login_sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DeleteUserLoginSessions removes all of a user's logins, optionally keeping one.
func (s *Store) DeleteUserLoginSessions(ctx context.Context, userID int64, keepHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM login_sessions WHERE user_id = ? AND token_hash != ?`, userID, keepHash)
	return err
}

// DeleteUserPasswordLogins removes all non-OIDC login sessions for userID and
// returns their token hashes so open connections bound to them can be closed.
func (s *Store) DeleteUserPasswordLogins(ctx context.Context, userID int64) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT token_hash FROM login_sessions WHERE user_id = ? AND auth_method != ?`, userID, LoginMethodOIDC)
	if err != nil {
		return nil, err
	}
	var hashes []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return nil, err
		}
		hashes = append(hashes, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(hashes) == 0 {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_sessions WHERE user_id = ? AND auth_method != ?`, userID, LoginMethodOIDC); err != nil {
		return nil, err
	}
	return hashes, tx.Commit()
}

func (s *Store) PruneLoginSessions(ctx context.Context, idleBefore, createdBefore int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM login_sessions WHERE last_seen_at < ? OR created_at < ?`, idleBefore, createdBefore)
	return err
}

// Invites ------------------------------------------------------------------

var ErrInviteNotActive = errors.New("invite is no longer active")

type Invite struct {
	ID                   string `json:"id"`
	TokenHash            string `json:"-"`
	Role                 string `json:"role"`
	Note                 string `json:"note"`
	CreatedBy            int64  `json:"created_by"`
	CreatedByUsername    string `json:"created_by_username,omitempty"`
	CreatedByDisplayName string `json:"created_by_display_name,omitempty"`
	CreatedAt            int64  `json:"created_at"`
	ExpiresAt            int64  `json:"expires_at"`
	UsedAt               int64  `json:"used_at"`
	UsedBy               *int64 `json:"used_by,omitempty"`
	UsedByUsername       string `json:"used_by_username,omitempty"`
	RevokedAt            int64  `json:"revoked_at"`
}

func newInviteID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *Store) CreateInvite(ctx context.Context, tokenHash, role, note string, createdBy, expiresAt int64) (string, error) {
	id, err := newInviteID()
	if err != nil {
		return "", err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO invites (id, token_hash, role, note, created_by, created_by_username, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, COALESCE((SELECT username FROM users WHERE id = ?), ''), ?, ?)`,
		id, tokenHash, role, note, createdBy, createdBy, s.unix(), expiresAt)
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) InviteByHash(ctx context.Context, tokenHash string) (*Invite, error) {
	inv := &Invite{TokenHash: tokenHash}
	err := s.db.QueryRowContext(ctx,
		`SELECT id, role, note, COALESCE(created_by, 0), created_by_username, created_at, expires_at, used_at, used_by, used_by_username, revoked_at FROM invites WHERE token_hash = ?`, tokenHash).
		Scan(&inv.ID, &inv.Role, &inv.Note, &inv.CreatedBy, &inv.CreatedByUsername, &inv.CreatedAt, &inv.ExpiresAt, &inv.UsedAt, &inv.UsedBy, &inv.UsedByUsername, &inv.RevokedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return inv, nil
}

func (s *Store) InviteByID(ctx context.Context, id string) (*Invite, error) {
	inv := &Invite{}
	err := s.db.QueryRowContext(ctx,
		`SELECT i.id, i.role, i.note, COALESCE(i.created_by, 0), COALESCE(c.username, i.created_by_username, ''), COALESCE(c.display_name, ''), i.created_at, i.expires_at, i.used_at, i.used_by, COALESCE(u.username, i.used_by_username, ''), i.revoked_at
		 FROM invites i
		 LEFT JOIN users c ON c.id = i.created_by
		 LEFT JOIN users u ON u.id = i.used_by
		 WHERE i.id = ?`, id).
		Scan(&inv.ID, &inv.Role, &inv.Note, &inv.CreatedBy, &inv.CreatedByUsername, &inv.CreatedByDisplayName, &inv.CreatedAt, &inv.ExpiresAt, &inv.UsedAt, &inv.UsedBy, &inv.UsedByUsername, &inv.RevokedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return inv, nil
}

type InviteQuery struct {
	Status string // "", "unused", "used", "expired", "revoked"
	Limit  int    // <= 0 defaults to 500; clamped to 500 max
}

// ListInvites returns matching invites (newest first, capped at q.Limit, max 500)
// without token_hash.
func (s *Store) ListInvites(ctx context.Context, q InviteQuery) ([]*Invite, error) {
	limit := q.Limit
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	sqlq := `SELECT i.id, i.role, i.note, COALESCE(i.created_by, 0), COALESCE(c.username, i.created_by_username, ''), COALESCE(c.display_name, ''), i.created_at, i.expires_at, i.used_at, i.used_by, COALESCE(u.username, i.used_by_username, ''), i.revoked_at
		 FROM invites i
		 LEFT JOIN users c ON c.id = i.created_by
		 LEFT JOIN users u ON u.id = i.used_by
		 WHERE 1 = 1`
	var args []any
	now := s.unix()
	switch q.Status {
	case "":
	case "unused":
		sqlq += ` AND i.used_at = 0 AND i.revoked_at = 0 AND i.expires_at > ?`
		args = append(args, now)
	case "used":
		sqlq += ` AND i.used_at > 0`
	case "revoked":
		sqlq += ` AND i.used_at = 0 AND i.revoked_at > 0`
	case "expired":
		sqlq += ` AND i.used_at = 0 AND i.revoked_at = 0 AND i.expires_at <= ?`
		args = append(args, now)
	}
	sqlq += ` ORDER BY i.created_at DESC, i.rowid DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, sqlq, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Invite{}
	for rows.Next() {
		inv := &Invite{}
		if err := rows.Scan(&inv.ID, &inv.Role, &inv.Note, &inv.CreatedBy, &inv.CreatedByUsername, &inv.CreatedByDisplayName, &inv.CreatedAt, &inv.ExpiresAt, &inv.UsedAt, &inv.UsedBy, &inv.UsedByUsername, &inv.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

// RevokeInvite atomically revokes an unused, unexpired, unrevoked invite.
// Returns ErrNotFound if id does not exist, or ErrInviteNotActive if already
// used, expired, or revoked.
func (s *Store) RevokeInvite(ctx context.Context, id string) (*Invite, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := s.unix()
	inv := &Invite{}
	err = tx.QueryRowContext(ctx,
		`SELECT id, role, note, COALESCE(created_by, 0), created_by_username, created_at, expires_at, used_at, used_by, used_by_username, revoked_at FROM invites WHERE id = ?`, id).
		Scan(&inv.ID, &inv.Role, &inv.Note, &inv.CreatedBy, &inv.CreatedByUsername, &inv.CreatedAt, &inv.ExpiresAt, &inv.UsedAt, &inv.UsedBy, &inv.UsedByUsername, &inv.RevokedAt)
	if err != nil {
		return nil, notFound(err)
	}
	if inv.UsedAt != 0 || inv.RevokedAt != 0 || inv.ExpiresAt <= now {
		return nil, ErrInviteNotActive
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE invites SET revoked_at = ? WHERE id = ? AND used_at = 0 AND revoked_at = 0 AND expires_at > ?`,
		now, id, now)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrInviteNotActive
	}
	inv.RevokedAt = now
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return inv, nil
}

// RedeemInvite atomically marks an invite used and creates the user.
func (s *Store) RedeemInvite(ctx context.Context, tokenHash, username, displayName, passwordHash string) (*User, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := s.unix()
	var role string
	err = tx.QueryRowContext(ctx, `SELECT role FROM invites WHERE token_hash = ? AND used_at = 0 AND revoked_at = 0 AND expires_at > ?`, tokenHash, now).Scan(&role)
	if err != nil {
		return nil, notFound(err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO users (username, display_name, password_hash, role, created_at, password_changed_at) VALUES (?, ?, ?, ?, ?, ?)`,
		username, displayName, passwordHash, role, now, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, ErrUsernameTaken
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	if _, err := tx.ExecContext(ctx, `UPDATE invites SET used_at = ?, used_by = ?, used_by_username = ? WHERE token_hash = ?`, now, id, username, tokenHash); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.UserByID(ctx, id)
}

// Settings -----------------------------------------------------------------

func (s *Store) UserSettings(ctx context.Context, userID int64) (string, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM user_settings WHERE user_id = ?`, userID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return "{}", nil
	}
	return data, err
}

// MergeUserSettings reads, changes and writes a user's settings in one
// transaction, so concurrent patches cannot lose each other's fields.
func (s *Store) MergeUserSettings(ctx context.Context, userID int64, merge func(old string) (string, error)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	old := "{}"
	err = tx.QueryRowContext(ctx, `SELECT data FROM user_settings WHERE user_id = ?`, userID).Scan(&old)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	data, err := merge(old)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO user_settings (user_id, data) VALUES (?, ?) ON CONFLICT(user_id) DO UPDATE SET data = excluded.data`, userID, data); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SaveUserSettings(ctx context.Context, userID int64, data string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_settings (user_id, data) VALUES (?, ?) ON CONFLICT(user_id) DO UPDATE SET data = excluded.data`, userID, data)
	return err
}

// Two-step sign-in --------------------------------------------------------

// TOTPSecret is a user's sealed authenticator secret.
type TOTPSecret struct {
	Ciphertext, WrappedKey []byte
	KeyID                  string
	LastStep               int64
}

// UserTOTP returns the user's secret, or ErrNotFound when two-step sign-in is off.
func (s *Store) UserTOTP(ctx context.Context, userID int64) (*TOTPSecret, error) {
	t := &TOTPSecret{}
	err := s.db.QueryRowContext(ctx, `SELECT totp_ciphertext, totp_wrapped_key, totp_key_id, totp_last_step FROM users
		WHERE id = ? AND totp_ciphertext IS NOT NULL`, userID).Scan(&t.Ciphertext, &t.WrappedKey, &t.KeyID, &t.LastStep)
	if err != nil {
		return nil, notFound(err)
	}
	return t, nil
}

// Changes a user makes to their own two-step sign-in apply only if, at that
// moment, the password they confirmed is still theirs and the login they
// made the request with still exists: an admin reset or sign-out in between
// stops them.
const ownChange = ` AND password_hash = ? AND EXISTS (SELECT 1 FROM login_sessions WHERE token_hash = ? AND user_id = users.id)`

// EnableTOTP turns two-step sign-in on with a fresh set of recovery codes;
// t.LastStep is the step the confirming code used. ErrNotFound: it is on
// already, or the account changed (see ownChange).
func (s *Store) EnableTOTP(ctx context.Context, userID int64, t TOTPSecret, codeHashes []string, verifiedHash, sessionHash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE users SET totp_ciphertext = ?, totp_wrapped_key = ?, totp_key_id = ?, totp_last_step = ?
		WHERE id = ? AND totp_ciphertext IS NULL`+ownChange,
		t.Ciphertext, t.WrappedKey, t.KeyID, t.LastStep, userID, verifiedHash, sessionHash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := replaceRecovery(ctx, tx, userID, codeHashes); err != nil {
		return err
	}
	return tx.Commit()
}

func replaceRecovery(ctx context.Context, tx *sql.Tx, userID int64, hashes []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, h := range hashes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes (user_id, code_hash) VALUES (?, ?)`, userID, h); err != nil {
			return err
		}
	}
	return nil
}

// OwnChange is what a user's own change to their two-step sign-in was
// authorised with: it applies only while the password, the login and the
// set-up (the sealed secret the code was checked against) are all unchanged.
// The zero value is an admin's change.
type OwnChange struct {
	PasswordHash, SessionHash string
	Ciphertext                []byte
}

func (o OwnChange) cond() (string, []any) {
	if o.SessionHash == "" {
		return "", nil
	}
	return ownChange + ` AND totp_ciphertext = ?`, []any{o.PasswordHash, o.SessionHash, o.Ciphertext}
}

// DisableTOTP turns two-step sign-in off and drops the recovery codes;
// ErrNotFound means the account changed since the user's change was
// authorised (see OwnChange).
func (s *Store) DisableTOTP(ctx context.Context, userID int64, own OwnChange) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cond, args := own.cond()
	res, err := tx.ExecContext(ctx, `UPDATE users SET totp_ciphertext = NULL, totp_wrapped_key = NULL, totp_key_id = '', totp_last_step = 0
		WHERE id = ?`+cond, append([]any{userID}, args...)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 && own.SessionHash != "" {
		return ErrNotFound
	}
	if err := replaceRecovery(ctx, tx, userID, nil); err != nil {
		return err
	}
	return tx.Commit()
}

// ReplaceRecoveryCodes swaps the recovery codes, if two-step sign-in is on
// and the account did not change (see OwnChange).
func (s *Store) ReplaceRecoveryCodes(ctx context.Context, userID int64, hashes []string, own OwnChange) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	cond, args := own.cond()
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE id = ? AND totp_ciphertext IS NOT NULL`+cond,
		append([]any{userID}, args...)...).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if err := replaceRecovery(ctx, tx, userID, hashes); err != nil {
		return err
	}
	return tx.Commit()
}

// UseTOTPStep records step as used if it is newer than the last one used
// with the same secret; false means it was used already (or the secret
// changed meanwhile).
func (s *Store) UseTOTPStep(ctx context.Context, userID int64, ciphertext []byte, step int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step < ? AND totp_ciphertext = ?`,
		step, userID, step, ciphertext)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// UseRecoveryCode consumes a recovery code; false if it is not (or no longer) one.
func (s *Store) UseRecoveryCode(ctx context.Context, userID int64, hash string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ? AND code_hash = ?
		AND EXISTS (SELECT 1 FROM users WHERE id = ? AND totp_ciphertext IS NOT NULL)`, userID, hash, userID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (s *Store) CountRecoveryCodes(ctx context.Context, userID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM recovery_codes WHERE user_id = ?`, userID).Scan(&n)
	return n, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Avatars -------------------------------------------------------------------

// MaxAvatarBytes: what a picture may weigh once the browser has made it small
// (256 square, JPEG: tens of kilobytes); more is refused, not shrunk here.
const MaxAvatarBytes = 200 << 10

// SetAvatar keeps the picture (its type already checked by the caller) and
// returns its version: when it was set, in milliseconds, and always past the
// one before — it names the picture's address, so two set within the same
// moment must not share one (review of 11-24: by the second, the second
// picture kept the first's address, and the browser the first picture).
func (s *Store) SetAvatar(ctx context.Context, userID int64, mime string, image []byte) (int64, error) {
	var at int64
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO user_avatars (user_id, mime, image, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET mime = excluded.mime, image = excluded.image,
		   updated_at = MAX(excluded.updated_at, user_avatars.updated_at + 1)
		 RETURNING updated_at`,
		userID, mime, image, s.now().UnixMilli()).Scan(&at)
	return at, err
}

// Avatar: the picture and its type; ErrNotFound where there is none.
func (s *Store) Avatar(ctx context.Context, userID int64) (mime string, image []byte, updatedAt int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT mime, image, updated_at FROM user_avatars WHERE user_id = ?`, userID).Scan(&mime, &image, &updatedAt)
	return mime, image, updatedAt, notFound(err)
}

func (s *Store) DeleteAvatar(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM user_avatars WHERE user_id = ?`, userID)
	return err
}
