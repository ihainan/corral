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

// SystemSecretOp describes one secret write or clear in SetSystemSettingsAndSecrets.
type SystemSecretOp struct {
	Op  string // "set" or "clear"
	Row *SystemSecretRow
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
	var ops map[string]SystemSecretOp
	if secretOp != "" {
		ops = map[string]SystemSecretOp{
			secretName: {Op: secretOp, Row: secret},
		}
	}
	return s.SetSystemSettingsAndSecrets(ctx, values, ops, updatedBy)
}

// SystemKeyURLGuard enforces that a keep-key system settings update only commits
// when the database's current URLKey row and paired SecretName secret presence
// still match the snapshot validated by the caller.
type SystemKeyURLGuard struct {
	URLKey          string
	SecretName      string
	ExpectHasURLRow bool
	ExpectURLValue  string
	ExpectHasSecret bool
}

// SetSystemSettingsAndSecrets atomically writes system_settings overrides and any
// number of system_secrets upserts ("set") or deletions ("clear") in one transaction.
func (s *Store) SetSystemSettingsAndSecrets(
	ctx context.Context,
	values map[string]string,
	secretOps map[string]SystemSecretOp,
	updatedBy *int64,
) error {
	return s.SetSystemSettingsAndSecretsGuarded(ctx, values, secretOps, nil, updatedBy)
}

// SetSystemSettingsAndSecretsGuarded atomically verifies all SystemKeyURLGuard
// preconditions and applies system_settings / system_secrets mutations in one
// SQLite transaction. Returns ErrConflict (rolling back the entire batch) if
// any guarded URL row or secret presence changed concurrently.
func (s *Store) SetSystemSettingsAndSecretsGuarded(
	ctx context.Context,
	values map[string]string,
	secretOps map[string]SystemSecretOp,
	guards []SystemKeyURLGuard,
	updatedBy *int64,
) error {
	if len(values) == 0 && len(secretOps) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.unix()
	guardedKeys := make(map[string]bool, len(guards))
	for _, g := range guards {
		expectSecFlag := 0
		if g.ExpectHasSecret {
			expectSecFlag = 1
		}
		newVal, hasWrite := values[g.URLKey]
		if hasWrite {
			guardedKeys[g.URLKey] = true
			var res sql.Result
			if !g.ExpectHasURLRow {
				res, err = tx.ExecContext(ctx,
					`INSERT INTO system_settings (key, value, updated_by, updated_at)
					 SELECT ?, ?, ?, ?
					 WHERE NOT EXISTS (SELECT 1 FROM system_settings WHERE key = ?)
					   AND (CASE WHEN EXISTS (SELECT 1 FROM system_secrets WHERE name = ? AND ciphertext IS NOT NULL AND length(ciphertext) > 0) THEN 1 ELSE 0 END) = ?`,
					g.URLKey, newVal, updatedBy, now, g.URLKey, g.SecretName, expectSecFlag)
			} else {
				res, err = tx.ExecContext(ctx,
					`UPDATE system_settings
					 SET value = ?, updated_by = ?, updated_at = ?
					 WHERE key = ?
					   AND value = ?
					   AND (CASE WHEN EXISTS (SELECT 1 FROM system_secrets WHERE name = ? AND ciphertext IS NOT NULL AND length(ciphertext) > 0) THEN 1 ELSE 0 END) = ?`,
					newVal, updatedBy, now, g.URLKey, g.ExpectURLValue, g.SecretName, expectSecFlag)
			}
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				return ErrConflict
			}
			continue
		}
		// URLKey was validated as unchanged (not in values), still verify in-tx
		// that both the URL row and paired secret presence still match.
		if g.ExpectHasURLRow {
			res, err := tx.ExecContext(ctx,
				`UPDATE system_settings
				 SET value = value
				 WHERE key = ?
				   AND value = ?
				   AND (CASE WHEN EXISTS (SELECT 1 FROM system_secrets WHERE name = ? AND ciphertext IS NOT NULL AND length(ciphertext) > 0) THEN 1 ELSE 0 END) = ?`,
				g.URLKey, g.ExpectURLValue, g.SecretName, expectSecFlag)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				return ErrConflict
			}
		} else {
			var ok int
			if err := tx.QueryRowContext(ctx,
				`SELECT CASE
				   WHEN NOT EXISTS (SELECT 1 FROM system_settings WHERE key = ?)
				    AND (CASE WHEN EXISTS (SELECT 1 FROM system_secrets WHERE name = ? AND ciphertext IS NOT NULL AND length(ciphertext) > 0) THEN 1 ELSE 0 END) = ?
				   THEN 1 ELSE 0 END`,
				g.URLKey, g.SecretName, expectSecFlag).Scan(&ok); err != nil {
				return err
			}
			if ok == 0 {
				return ErrConflict
			}
		}
	}
	for k, v := range values {
		if guardedKeys[k] {
			continue
		}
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
	for secretName, sop := range secretOps {
		switch sop.Op {
		case "set":
			if sop.Row == nil {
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
				sop.Row.Name, sop.Row.Ciphertext, sop.Row.WrappedKey, sop.Row.KeyID, sop.Row.Hint, sop.Row.UpdatedBy, now); err != nil {
				return err
			}
		case "clear":
			if _, err := tx.ExecContext(ctx, `DELETE FROM system_secrets WHERE name = ?`, secretName); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// ListSystemSettingsAndSecret reads all system_settings overrides and one optional
// system_secrets row inside a single read transaction so both reflect the same snapshot.
func (s *Store) ListSystemSettingsAndSecret(ctx context.Context, secretName string) ([]*SystemSettingRow, *SystemSecretRow, error) {
	rows, secrets, err := s.ListSystemSettingsAndSecrets(ctx)
	if err != nil {
		return nil, nil, err
	}
	return rows, secrets[secretName], nil
}

// ListSystemSettingsAndSecrets reads all system_settings overrides and all
// system_secrets rows inside a single read transaction so every snapshot is consistent.
func (s *Store) ListSystemSettingsAndSecrets(ctx context.Context) ([]*SystemSettingRow, map[string]*SystemSecretRow, error) {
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

	secrets := map[string]*SystemSecretRow{}
	srows, err := tx.QueryContext(ctx,
		`SELECT s.name, s.ciphertext, s.wrapped_key, s.key_id, s.hint, s.updated_by, COALESCE(u.username, ''), s.updated_at
		 FROM system_secrets s
		 LEFT JOIN users u ON u.id = s.updated_by
		 ORDER BY s.name ASC`)
	if err != nil {
		return nil, nil, err
	}
	for srows.Next() {
		r := &SystemSecretRow{}
		if err := srows.Scan(&r.Name, &r.Ciphertext, &r.WrappedKey, &r.KeyID, &r.Hint, &r.UpdatedBy, &r.UpdatedByUsername, &r.UpdatedAt); err != nil {
			srows.Close()
			return nil, nil, err
		}
		secrets[r.Name] = r
	}
	if err := srows.Err(); err != nil {
		srows.Close()
		return nil, nil, err
	}
	srows.Close()
	return out, secrets, nil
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

// DeleteSystemSettingAndSecret atomically deletes a system_settings row and its
// paired system_secrets row inside one transaction, reporting whether either existed.
func (s *Store) DeleteSystemSettingAndSecret(ctx context.Context, key, secretName string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	resKey, err := tx.ExecContext(ctx, `DELETE FROM system_settings WHERE key = ?`, key)
	if err != nil {
		return false, err
	}
	nKey, err := resKey.RowsAffected()
	if err != nil {
		return false, err
	}
	var nSec int64
	if secretName != "" {
		resSec, err := tx.ExecContext(ctx, `DELETE FROM system_secrets WHERE name = ?`, secretName)
		if err != nil {
			return false, err
		}
		nSec, err = resSec.RowsAffected()
		if err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return nKey > 0 || nSec > 0, nil
}

// DeleteAppSetting removes a key from app_settings (idempotent).
func (s *Store) DeleteAppSetting(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM app_settings WHERE key = ?`, key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}
