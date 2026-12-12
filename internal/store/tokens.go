package store

import (
	"context"
	"database/sql"
	"errors"
)

const (
	TokenScopeRead         = "read"
	TokenScopeWrite        = "write"
	MaxActiveTokensPerUser = 20
)

// ErrTokenLimit is returned when a user already has MaxActiveTokensPerUser active tokens.
var ErrTokenLimit = errors.New("maximum number of active personal access tokens reached")

// PersonalAccessToken is a stored personal access token record. Plaintext tokens
// are never stored or returned after creation.
type PersonalAccessToken struct {
	ID              int64
	UserID          int64
	Username        string
	UserDisplayName string
	Name            string
	TokenHash       string
	Prefix          string
	Scope           string
	CreatedAt       int64
	ExpiresAt       *int64
	LastUsedAt      *int64
	LastUsedIP      string
	RevokedAt       *int64
}

// IsActive reports whether the token has not been revoked and has not expired at now.
func (t *PersonalAccessToken) IsActive(now int64) bool {
	if t == nil || t.RevokedAt != nil {
		return false
	}
	if t.ExpiresAt != nil && *t.ExpiresAt <= now {
		return false
	}
	return true
}

func scanPersonalAccessToken(sc interface{ Scan(...any) error }, withUser bool) (*PersonalAccessToken, error) {
	t := &PersonalAccessToken{}
	var exp, lastUsed, revoked sql.NullInt64
	var err error
	if withUser {
		err = sc.Scan(
			&t.ID, &t.UserID, &t.Username, &t.UserDisplayName,
			&t.Name, &t.TokenHash, &t.Prefix, &t.Scope,
			&t.CreatedAt, &exp, &lastUsed, &t.LastUsedIP, &revoked,
		)
	} else {
		err = sc.Scan(
			&t.ID, &t.UserID,
			&t.Name, &t.TokenHash, &t.Prefix, &t.Scope,
			&t.CreatedAt, &exp, &lastUsed, &t.LastUsedIP, &revoked,
		)
	}
	if err != nil {
		return nil, notFound(err)
	}
	if exp.Valid {
		v := exp.Int64
		t.ExpiresAt = &v
	}
	if lastUsed.Valid {
		v := lastUsed.Int64
		t.LastUsedAt = &v
	}
	if revoked.Valid {
		v := revoked.Int64
		t.RevokedAt = &v
	}
	return t, nil
}

// CreatePersonalAccessToken inserts a new token for userID after enforcing the
// per-user active token limit atomically inside a transaction.
func (s *Store) CreatePersonalAccessToken(ctx context.Context, userID int64, name, tokenHash, prefix, scope string, expiresAt *int64) (*PersonalAccessToken, error) {
	return s.createPersonalAccessToken(ctx, userID, "", nil, name, tokenHash, prefix, scope, expiresAt)
}

// CreatePersonalAccessTokenForLogin inserts a new token for userID inside a
// single transaction that also verifies the account is enabled and the
// initiating login session (loginHash) is still valid under rule. If the
// account was disabled or the login session revoked before this transaction
// commits, ErrNoLogin is returned and no token is inserted.
func (s *Store) CreatePersonalAccessTokenForLogin(ctx context.Context, userID int64, loginHash string, rule LoginRule, name, tokenHash, prefix, scope string, expiresAt *int64) (*PersonalAccessToken, error) {
	return s.createPersonalAccessToken(ctx, userID, loginHash, &rule, name, tokenHash, prefix, scope, expiresAt)
}

func (s *Store) createPersonalAccessToken(ctx context.Context, userID int64, loginHash string, rule *LoginRule, name, tokenHash, prefix, scope string, expiresAt *int64) (*PersonalAccessToken, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := s.unix()
	if rule != nil {
		var uid int64
		err = tx.QueryRowContext(ctx,
			`SELECT ls.user_id `+validLogins+rule.methodCond()+` AND ls.token_hash = ? AND (ls.cookie_expires_at = 0 OR ls.cookie_expires_at > ?)`,
			rule.SeenSince, rule.CreatedSince, loginHash, now,
		).Scan(&uid)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && uid != userID) {
			return nil, ErrNoLogin
		}
		if err != nil {
			return nil, err
		}
	}

	var active int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM personal_access_tokens
		 WHERE user_id = ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`,
		userID, now,
	).Scan(&active); err != nil {
		return nil, err
	}
	if active >= MaxActiveTokensPerUser {
		return nil, ErrTokenLimit
	}

	var exp sql.NullInt64
	if expiresAt != nil {
		exp = sql.NullInt64{Int64: *expiresAt, Valid: true}
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO personal_access_tokens (user_id, name, token_hash, prefix, scope, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		userID, name, tokenHash, prefix, scope, now, exp,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	tok := &PersonalAccessToken{
		ID:        id,
		UserID:    userID,
		Name:      name,
		TokenHash: tokenHash,
		Prefix:    prefix,
		Scope:     scope,
		CreatedAt: now,
	}
	if expiresAt != nil {
		v := *expiresAt
		tok.ExpiresAt = &v
	}
	return tok, nil
}

// PersonalAccessTokenByHash looks up a personal access token by its SHA-256 hex digest.
func (s *Store) PersonalAccessTokenByHash(ctx context.Context, tokenHash string) (*PersonalAccessToken, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, user_id, name, token_hash, prefix, scope, created_at, expires_at, last_used_at, last_used_ip, revoked_at
		 FROM personal_access_tokens WHERE token_hash = ?`, tokenHash)
	return scanPersonalAccessToken(row, false)
}

// PersonalAccessTokenByID looks up a personal access token by its primary key.
func (s *Store) PersonalAccessTokenByID(ctx context.Context, id int64) (*PersonalAccessToken, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT t.id, t.user_id, COALESCE(u.username, ''), COALESCE(u.display_name, ''),
		        t.name, t.token_hash, t.prefix, t.scope, t.created_at, t.expires_at, t.last_used_at, t.last_used_ip, t.revoked_at
		 FROM personal_access_tokens t
		 LEFT JOIN users u ON u.id = t.user_id
		 WHERE t.id = ?`, id)
	return scanPersonalAccessToken(row, true)
}

// ListPersonalAccessTokensByUser returns all personal access tokens owned by userID.
func (s *Store) ListPersonalAccessTokensByUser(ctx context.Context, userID int64) ([]*PersonalAccessToken, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, name, token_hash, prefix, scope, created_at, expires_at, last_used_at, last_used_ip, revoked_at
		 FROM personal_access_tokens
		 WHERE user_id = ?
		 ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*PersonalAccessToken{}
	for rows.Next() {
		t, err := scanPersonalAccessToken(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListAllPersonalAccessTokens returns all personal access tokens across users
// (or filtered to userID when userID > 0), for the administrator console.
func (s *Store) ListAllPersonalAccessTokens(ctx context.Context, userID int64) ([]*PersonalAccessToken, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if userID > 0 {
		rows, err = s.db.QueryContext(ctx,
			`SELECT t.id, t.user_id, COALESCE(u.username, ''), COALESCE(u.display_name, ''),
			        t.name, t.token_hash, t.prefix, t.scope, t.created_at, t.expires_at, t.last_used_at, t.last_used_ip, t.revoked_at
			 FROM personal_access_tokens t
			 LEFT JOIN users u ON u.id = t.user_id
			 WHERE t.user_id = ?
			 ORDER BY t.created_at DESC, t.id DESC`, userID)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT t.id, t.user_id, COALESCE(u.username, ''), COALESCE(u.display_name, ''),
			        t.name, t.token_hash, t.prefix, t.scope, t.created_at, t.expires_at, t.last_used_at, t.last_used_ip, t.revoked_at
			 FROM personal_access_tokens t
			 LEFT JOIN users u ON u.id = t.user_id
			 ORDER BY t.created_at DESC, t.id DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*PersonalAccessToken{}
	for rows.Next() {
		t, err := scanPersonalAccessToken(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokePersonalAccessToken marks a user's token revoked. Returns ErrNotFound if
// the token does not exist or belongs to another user. The bool reports whether
// the token was newly revoked (false if it was already revoked).
func (s *Store) RevokePersonalAccessToken(ctx context.Context, userID, id int64) (*PersonalAccessToken, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx,
		`SELECT id, user_id, name, token_hash, prefix, scope, created_at, expires_at, last_used_at, last_used_ip, revoked_at
		 FROM personal_access_tokens WHERE id = ? AND user_id = ?`, id, userID)
	tok, err := scanPersonalAccessToken(row, false)
	if err != nil {
		return nil, false, err
	}
	if tok.RevokedAt != nil {
		return tok, false, tx.Commit()
	}
	now := s.unix()
	if _, err := tx.ExecContext(ctx,
		`UPDATE personal_access_tokens SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL`,
		now, id, userID); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	tok.RevokedAt = &now
	return tok, true, nil
}

// AdminRevokePersonalAccessToken marks any user's token revoked.
func (s *Store) AdminRevokePersonalAccessToken(ctx context.Context, id int64) (*PersonalAccessToken, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx,
		`SELECT t.id, t.user_id, COALESCE(u.username, ''), COALESCE(u.display_name, ''),
		        t.name, t.token_hash, t.prefix, t.scope, t.created_at, t.expires_at, t.last_used_at, t.last_used_ip, t.revoked_at
		 FROM personal_access_tokens t
		 LEFT JOIN users u ON u.id = t.user_id
		 WHERE t.id = ?`, id)
	tok, err := scanPersonalAccessToken(row, true)
	if err != nil {
		return nil, false, err
	}
	if tok.RevokedAt != nil {
		return tok, false, tx.Commit()
	}
	now := s.unix()
	if _, err := tx.ExecContext(ctx,
		`UPDATE personal_access_tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		now, id); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	tok.RevokedAt = &now
	return tok, true, nil
}

// TouchPersonalAccessToken updates last_used_at and last_used_ip for a token.
func (s *Store) TouchPersonalAccessToken(ctx context.Context, id int64, ip string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE personal_access_tokens SET last_used_at = ?, last_used_ip = ? WHERE id = ?`,
		s.unix(), ip, id)
	return err
}

// CountActivePersonalAccessTokens returns the number of non-revoked, non-expired
// personal access tokens owned by userID.
func (s *Store) CountActivePersonalAccessTokens(ctx context.Context, userID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM personal_access_tokens
		 WHERE user_id = ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`,
		userID, s.unix(),
	).Scan(&n)
	return n, err
}
