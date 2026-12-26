package store

import (
	"context"
	"database/sql"
)

const (
	InstallKeyStateInFlight        = "in_flight"
	InstallKeyStateKeySaved        = "key_saved"
	InstallKeyStateRemoteInstalled = "remote_installed"
	InstallKeyStateVerified        = "verified"
	InstallKeyStateBound           = "bound"
	InstallKeyStateFailed          = "failed"
)

// HostInstallKeyOp records idempotent state for POST /api/hosts/install-key
// keyed by (owner_id, operation_id). It never stores install passwords or
// private key plaintext.
type HostInstallKeyOp struct {
	OperationID  string
	OwnerID      int64
	HostID       int64
	Target       string
	RequestHash  string
	State        string
	CredentialID *int64
	PublicKeyFP  string
	ResultJSON   string
	CreatedAt    int64
	UpdatedAt    int64
}

func (s *Store) GetInstallKeyOp(ctx context.Context, ownerID int64, operationID string) (*HostInstallKeyOp, error) {
	op := &HostInstallKeyOp{}
	var credID sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT operation_id, owner_id, host_id, target, request_hash, state, credential_id, public_key_fp, result_json, created_at, updated_at
		 FROM host_install_key_ops
		 WHERE owner_id = ? AND operation_id = ?`,
		ownerID, operationID,
	).Scan(
		&op.OperationID, &op.OwnerID, &op.HostID, &op.Target, &op.RequestHash,
		&op.State, &credID, &op.PublicKeyFP, &op.ResultJSON, &op.CreatedAt, &op.UpdatedAt,
	)
	if err != nil {
		return nil, notFound(err)
	}
	if credID.Valid {
		v := credID.Int64
		op.CredentialID = &v
	}
	return op, nil
}

// ClaimInstallKeyOp atomically claims (ownerID, opID) for execution inside a
// SQLite transaction before any Ed25519 key generation or SSH dial.
//
//   - If no row exists, inserts state='in_flight' and returns (true, nil, nil).
//   - If a row exists with a mismatched request_hash, returns (false, existing, nil).
//   - If a row exists with state='in_flight', 'verified', or 'bound', returns
//     (false, existing, nil) so concurrent requests cannot race or duplicate keys.
//   - If a row exists with a retryable state ('failed', 'key_saved', 'remote_installed')
//     and matching request_hash, atomically transitions it to 'in_flight' and returns
//     (true, existing, nil) so the caller can reuse existing.CredentialID.
func (s *Store) ClaimInstallKeyOp(ctx context.Context, ownerID int64, opID string, hostID int64, target, reqHash string) (bool, *HostInstallKeyOp, error) {
	now := s.unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, nil, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`INSERT INTO host_install_key_ops (operation_id, owner_id, host_id, target, request_hash, state, credential_id, public_key_fp, result_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, NULL, '', '', ?, ?)
		 ON CONFLICT(owner_id, operation_id) DO NOTHING`,
		opID, ownerID, hostID, target, reqHash, InstallKeyStateInFlight, now, now,
	)
	if err != nil {
		return false, nil, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		if err := tx.Commit(); err != nil {
			return false, nil, err
		}
		return true, nil, nil
	}

	existing := &HostInstallKeyOp{}
	var credID sql.NullInt64
	err = tx.QueryRowContext(ctx,
		`SELECT operation_id, owner_id, host_id, target, request_hash, state, credential_id, public_key_fp, result_json, created_at, updated_at
		 FROM host_install_key_ops
		 WHERE owner_id = ? AND operation_id = ?`,
		ownerID, opID,
	).Scan(
		&existing.OperationID, &existing.OwnerID, &existing.HostID, &existing.Target, &existing.RequestHash,
		&existing.State, &credID, &existing.PublicKeyFP, &existing.ResultJSON, &existing.CreatedAt, &existing.UpdatedAt,
	)
	if err != nil {
		return false, nil, notFound(err)
	}
	if credID.Valid {
		v := credID.Int64
		existing.CredentialID = &v
	}

	if existing.RequestHash != reqHash {
		return false, existing, nil
	}
	switch existing.State {
	case InstallKeyStateInFlight, InstallKeyStateBound, InstallKeyStateVerified:
		return false, existing, nil
	case InstallKeyStateFailed, InstallKeyStateKeySaved, InstallKeyStateRemoteInstalled:
		if _, err := tx.ExecContext(ctx,
			`UPDATE host_install_key_ops
			 SET host_id = ?, target = ?, state = ?, updated_at = ?
			 WHERE owner_id = ? AND operation_id = ?`,
			hostID, target, InstallKeyStateInFlight, now, ownerID, opID,
		); err != nil {
			return false, nil, err
		}
		if err := tx.Commit(); err != nil {
			return false, nil, err
		}
		return true, existing, nil
	default:
		return false, existing, nil
	}
}

// SaveInstallKeyProgress records intermediate credential_id and public_key_fp
// for an active in_flight operation without transitioning state away from
// 'in_flight', so concurrent callers with the same operation_id continue to
// receive 409 operation_in_flight until the active request finishes or exits.
func (s *Store) SaveInstallKeyProgress(ctx context.Context, ownerID int64, opID string, credID *int64, fp string) error {
	now := s.unix()
	_, err := s.db.ExecContext(ctx,
		`UPDATE host_install_key_ops
		 SET credential_id = COALESCE(?, credential_id),
		     public_key_fp = CASE WHEN ? <> '' THEN ? ELSE public_key_fp END,
		     updated_at = ?
		 WHERE owner_id = ? AND operation_id = ?`,
		credID, fp, fp, now, ownerID, opID,
	)
	return err
}

func (s *Store) UpsertInstallKeyOp(ctx context.Context, op *HostInstallKeyOp) error {
	now := s.unix()
	createdAt := op.CreatedAt
	if createdAt == 0 {
		createdAt = now
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO host_install_key_ops (operation_id, owner_id, host_id, target, request_hash, state, credential_id, public_key_fp, result_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(owner_id, operation_id) DO UPDATE SET
		   host_id = excluded.host_id,
		   target = excluded.target,
		   state = excluded.state,
		   credential_id = excluded.credential_id,
		   public_key_fp = excluded.public_key_fp,
		   result_json = excluded.result_json,
		   updated_at = excluded.updated_at`,
		op.OperationID, op.OwnerID, op.HostID, op.Target, op.RequestHash,
		op.State, op.CredentialID, op.PublicKeyFP, op.ResultJSON, createdAt, now,
	)
	if err == nil {
		op.CreatedAt = createdAt
		op.UpdatedAt = now
	}
	return err
}

func (s *Store) PruneInstallKeyOps(ctx context.Context, olderThanUnix int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM host_install_key_ops WHERE updated_at < ?`, olderThanUnix)
	return err
}
