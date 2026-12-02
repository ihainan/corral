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
	if len(values) == 0 {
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
	return tx.Commit()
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
