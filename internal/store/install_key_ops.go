package store

import (
	"context"
	"database/sql"
)

const (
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
