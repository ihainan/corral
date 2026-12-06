package store

import (
	"context"
)

// Well-known names in system_secrets.
const (
	SystemSecretAuxLLMAPIKey = "aux_llm_api_key"
	SystemSecretSpeechAPIKey = "speech_api_key"
	SystemSecretVAPIDPrivate = "vapid_private"
)

// SystemSecretRow is one vault-sealed organization-level secret.
type SystemSecretRow struct {
	Name              string
	Ciphertext        []byte
	WrappedKey        []byte
	KeyID             string
	Hint              string
	UpdatedBy         *int64
	UpdatedByUsername string
	UpdatedAt         int64
}

// GetSystemSecret returns the sealed secret for name, or ErrNotFound.
func (s *Store) GetSystemSecret(ctx context.Context, name string) (*SystemSecretRow, error) {
	r := &SystemSecretRow{}
	err := s.db.QueryRowContext(ctx,
		`SELECT s.name, s.ciphertext, s.wrapped_key, s.key_id, s.hint, s.updated_by, COALESCE(u.username, ''), s.updated_at
		 FROM system_secrets s
		 LEFT JOIN users u ON u.id = s.updated_by
		 WHERE s.name = ?`, name).
		Scan(&r.Name, &r.Ciphertext, &r.WrappedKey, &r.KeyID, &r.Hint, &r.UpdatedBy, &r.UpdatedByUsername, &r.UpdatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return r, nil
}

// SetSystemSecret inserts or replaces one vault-sealed organization secret.
func (s *Store) SetSystemSecret(ctx context.Context, r *SystemSecretRow) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO system_secrets (name, ciphertext, wrapped_key, key_id, hint, updated_by, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET
		     ciphertext = excluded.ciphertext,
		     wrapped_key = excluded.wrapped_key,
		     key_id = excluded.key_id,
		     hint = excluded.hint,
		     updated_by = excluded.updated_by,
		     updated_at = excluded.updated_at`,
		r.Name, r.Ciphertext, r.WrappedKey, r.KeyID, r.Hint, r.UpdatedBy, s.unix())
	return err
}

// SetSystemSecretOnce inserts a vault-sealed organization secret only if no row
// with the same name exists yet, returning whether the row was inserted.
func (s *Store) SetSystemSecretOnce(ctx context.Context, r *SystemSecretRow) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO system_secrets (name, ciphertext, wrapped_key, key_id, hint, updated_by, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(name) DO NOTHING`,
		r.Name, r.Ciphertext, r.WrappedKey, r.KeyID, r.Hint, r.UpdatedBy, s.unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// DeleteSystemSecret removes one organization secret and reports whether it existed.
func (s *Store) DeleteSystemSecret(ctx context.Context, name string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM system_secrets WHERE name = ?`, name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
