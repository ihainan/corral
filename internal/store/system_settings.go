package store

import (
	"context"
	"database/sql"
	"errors"
)

// SystemSettingRow is one administrator-saved override in system_settings.
type SystemSettingRow struct {
	Key               string
	Value             string
	UpdatedBy         *int64
	UpdatedByUsername string
	UpdatedAt         int64
}

// ListSystemSettings returns all persisted system_settings overrides.
func (s *Store) ListSystemSettings(ctx context.Context) ([]*SystemSettingRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT s.key, s.value, s.updated_by, COALESCE(u.username, ''), s.updated_at
		 FROM system_settings s
		 LEFT JOIN users u ON u.id = s.updated_by
		 ORDER BY s.key ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*SystemSettingRow{}
	for rows.Next() {
		r := &SystemSettingRow{}
		if err := rows.Scan(&r.Key, &r.Value, &r.UpdatedBy, &r.UpdatedByUsername, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetSystemSetting returns the persisted override for key, or ErrNotFound.
func (s *Store) GetSystemSetting(ctx context.Context, key string) (*SystemSettingRow, error) {
	r := &SystemSettingRow{}
	err := s.db.QueryRowContext(ctx,
		`SELECT s.key, s.value, s.updated_by, COALESCE(u.username, ''), s.updated_at
		 FROM system_settings s
		 LEFT JOIN users u ON u.id = s.updated_by
		 WHERE s.key = ?`, key).
		Scan(&r.Key, &r.Value, &r.UpdatedBy, &r.UpdatedByUsername, &r.UpdatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return r, nil
}

// SetSystemSetting inserts or updates one system_settings override.
func (s *Store) SetSystemSetting(ctx context.Context, key, value string, updatedBy *int64) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO system_settings (key, value, updated_by, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET
		     value = excluded.value,
		     updated_by = excluded.updated_by,
		     updated_at = excluded.updated_at`,
		key, value, updatedBy, s.unix())
	return err
}

// SetSystemSettings atomically upserts multiple system_settings overrides in one transaction.
func (s *Store) SetSystemSettings(ctx context.Context, values map[string]string, updatedBy *int64) error {
	return s.SetSystemSettingsAndSecret(ctx, values, "", nil, "", updatedBy)
}

// SetSystemSettingsAndSecret atomically writes system_settings overrides and an optional
// system_secrets upsert ("set") or deletion ("clear") inside a single SQLite transaction.
// If any statement fails, the entire transaction is rolled back.
func (s *Store) SetSystemSettingsAndSecret(
	ctx context.Context,
	values map[string]string,
	secretOp string,
	secret *SystemSecretRow,
	secretName string,
	updatedBy *int64,
) error {
	if len(values) == 0 && secretOp == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.unix()
	for k, v := range values {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO system_settings (key, value, updated_by, updated_at)
			 VALUES (?, ?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET
			     value = excluded.value,
			     updated_by = excluded.updated_by,
			     updated_at = excluded.updated_at`,
			k, v, updatedBy, now); err != nil {
			return err
		}
	}
	switch secretOp {
	case "set":
		if secret == nil {
			return errors.New("secret row is required for set operation")
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO system_secrets (name, ciphertext, wrapped_key, key_id, hint, updated_by, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(name) DO UPDATE SET
			     ciphertext = excluded.ciphertext,
			     wrapped_key = excluded.wrapped_key,
			     key_id = excluded.key_id,
			     hint = excluded.hint,
			     updated_by = excluded.updated_by,
			     updated_at = excluded.updated_at`,
			secret.Name, secret.Ciphertext, secret.WrappedKey, secret.KeyID, secret.Hint, secret.UpdatedBy, now); err != nil {
			return err
		}
	case "clear":
		if _, err := tx.ExecContext(ctx, `DELETE FROM system_secrets WHERE name = ?`, secretName); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListSystemSettingsAndSecret reads all system_settings overrides and one optional
// system_secrets row inside a single read transaction so both reflect the same snapshot.
func (s *Store) ListSystemSettingsAndSecret(ctx context.Context, secretName string) ([]*SystemSettingRow, *SystemSecretRow, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx,
		`SELECT s.key, s.value, s.updated_by, COALESCE(u.username, ''), s.updated_at
		 FROM system_settings s
		 LEFT JOIN users u ON u.id = s.updated_by
		 ORDER BY s.key ASC`)
	if err != nil {
		return nil, nil, err
	}
	out := []*SystemSettingRow{}
	for rows.Next() {
		r := &SystemSettingRow{}
		if err := rows.Scan(&r.Key, &r.Value, &r.UpdatedBy, &r.UpdatedByUsername, &r.UpdatedAt); err != nil {
			rows.Close()
			return nil, nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}
	rows.Close()

	var sec *SystemSecretRow
	if secretName != "" {
		r := &SystemSecretRow{}
		err := tx.QueryRowContext(ctx,
			`SELECT s.name, s.ciphertext, s.wrapped_key, s.key_id, s.hint, s.updated_by, COALESCE(u.username, ''), s.updated_at
			 FROM system_secrets s
			 LEFT JOIN users u ON u.id = s.updated_by
			 WHERE s.name = ?`, secretName).
			Scan(&r.Name, &r.Ciphertext, &r.WrappedKey, &r.KeyID, &r.Hint, &r.UpdatedBy, &r.UpdatedByUsername, &r.UpdatedAt)
		if err == nil {
			sec = r
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, err
		}
	}
	return out, sec, nil
}

// DeleteSystemSetting deletes one system_settings override and reports whether
// a row existed and was removed.
func (s *Store) DeleteSystemSetting(ctx context.Context, key string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = ?`, key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// DeleteAppSetting removes a key from app_settings (idempotent).
func (s *Store) DeleteAppSetting(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM app_settings WHERE key = ?`, key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}
