package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
)

var (
	ErrCannotDeleteSelf = errors.New("cannot delete your own account")
	ErrUserNotDisabled  = errors.New("disable this account before deleting it")
)

// DeletedUserSummary records what DeleteUserGuarded removed from the database
// so the web layer can clean up recording files and write the audit entry.
type DeletedUserSummary struct {
	Username     string
	HostCount    int
	RecordingIDs []string
}

// DeleteUserGuarded atomically deletes a disabled user and all of their owned
// data (cascading FK tables plus non-FK tables recordings, agent_seen,
// agent_lineage, settings_pending) while preserving audit_log and invite
// history (invites.created_by becomes NULL with created_by_username retained).
//
// Guarded in a single transaction against:
// - deleting oneself (ErrCannotDeleteSelf)
// - missing user (ErrNotFound)
// - deleting an enabled user / concurrent re-enable (ErrUserNotDisabled)
// - leaving zero enabled administrators (ErrLastAdmin)
func (s *Store) DeleteUserGuarded(ctx context.Context, id, actorID int64) (*DeletedUserSummary, error) {
	if id == actorID {
		return nil, ErrCannotDeleteSelf
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var username string
	var disabled int
	if err := tx.QueryRowContext(ctx, `SELECT username, disabled FROM users WHERE id = ?`, id).Scan(&username, &disabled); err != nil {
		return nil, notFound(err)
	}
	if disabled == 0 {
		return nil, ErrUserNotDisabled
	}
	var activeAdmins int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ? AND disabled = 0 AND id != ?`, RoleAdmin, id).Scan(&activeAdmins); err != nil {
		return nil, err
	}
	if activeAdmins == 0 {
		return nil, ErrLastAdmin
	}

	var hostCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosts WHERE owner_id = ?`, id).Scan(&hostCount); err != nil {
		return nil, err
	}

	var recIDs []string
	rows, err := tx.QueryContext(ctx, `SELECT id FROM recordings WHERE owner_id = ?`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var rid string
		if err := rows.Scan(&rid); err != nil {
			rows.Close()
			return nil, err
		}
		recIDs = append(recIDs, rid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Preserve original usernames on invites before clearing created_by / deleting user.
	if _, err := tx.ExecContext(ctx, `UPDATE invites SET created_by_username = ?, created_by = NULL WHERE created_by = ?`, username, id); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE invites SET used_by_username = ? WHERE used_by = ?`, username, id); err != nil {
		return nil, err
	}

	// Delete tables that hold user-owned rows without FK cascade to users(id).
	// exited_agents is cleaned unconditionally even when CORRAL_EXITED_AGENTS is off
	// (no-op on an empty table; cleans up historical rows if it was previously enabled).
	for _, stmt := range []string{
		`DELETE FROM recordings WHERE owner_id = ?`,
		`DELETE FROM agent_seen WHERE owner_id = ?`,
		`DELETE FROM agent_lineage WHERE owner_id = ?`,
		`DELETE FROM settings_pending WHERE owner_id = ?`,
		`DELETE FROM exited_agents WHERE owner_id = ?`,
		`DELETE FROM screen_fallback_users WHERE user_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM approval_receipts WHERE owner_id = ? OR user_id = ?`, id, id); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE screen_fallbacks SET last_user_id = 0, last_host_id = 0, last_host_name = '' WHERE last_user_id = ?`,
		id,
	); err != nil {
		return nil, err
	}

	// Clear self-referential jump_host_id links on this user's hosts so the
	// cascading host delete never hits row-order FK issues.
	if _, err := tx.ExecContext(ctx, `UPDATE hosts SET jump_host_id = NULL WHERE owner_id = ?`, id); err != nil {
		return nil, err
	}

	// Conditional delete enforces disabled = 1 atomically against concurrent re-enable.
	res, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ? AND disabled = 1`, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrUserNotDisabled
	}

	// Re-check active admin count after delete inside the same transaction.
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ? AND disabled = 0`, RoleAdmin).Scan(&activeAdmins); err != nil {
		return nil, err
	}
	if activeAdmins == 0 {
		return nil, ErrLastAdmin
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &DeletedUserSummary{
		Username:     username,
		HostCount:    hostCount,
		RecordingIDs: recIDs,
	}, nil
}

// SecurityPolicy represents gateway-wide admin security policies stored in SQLite.
type SecurityPolicy struct {
	RequireTOTP         bool   `json:"require_totp"`
	ForbidSavedPassword bool   `json:"forbid_saved_password"`
	UpdatedAt           int64  `json:"updated_at,omitempty"`
	UpdatedBy           *int64 `json:"-"`
}

func (s *Store) SecurityPolicy(ctx context.Context) (*SecurityPolicy, error) {
	p := &SecurityPolicy{}
	var reqTOTP, forbidPW int
	var updatedBy sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT require_totp, forbid_saved_password, updated_at, updated_by FROM security_policy WHERE id = 1`).
		Scan(&reqTOTP, &forbidPW, &p.UpdatedAt, &updatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return &SecurityPolicy{}, nil
	}
	if err != nil {
		return nil, err
	}
	p.RequireTOTP = reqTOTP != 0
	p.ForbidSavedPassword = forbidPW != 0
	if updatedBy.Valid {
		v := updatedBy.Int64
		p.UpdatedBy = &v
	}
	return p, nil
}

// CountActiveUsersWithoutTOTP returns the number of enabled password-capable
// accounts that do not have two-step sign-in enabled.
func (s *Store) CountActiveUsersWithoutTOTP(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users WHERE disabled = 0 AND password_hash != '' AND totp_ciphertext IS NULL`).Scan(&n)
	return n, err
}

// SavedPasswordUserImpact summarizes how many hosts with saved passwords belong
// to one user.
type SavedPasswordUserImpact struct {
	UserID      int64  `json:"user_id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Count       int    `json:"count"`
}

// SavedPasswordJumpHostImpact describes a jump host that currently uses a saved
// password and has downstream hosts routed through it.
type SavedPasswordJumpHostImpact struct {
	HostID           int64    `json:"host_id"`
	HostName         string   `json:"host_name"`
	OwnerID          int64    `json:"owner_id"`
	OwnerUsername    string   `json:"owner_username"`
	OwnerDisplayName string   `json:"owner_display_name"`
	DependentCount   int      `json:"dependent_count"`
	DependentNames   []string `json:"dependent_names"`
}

// SavedPasswordImpact is the preview of what enabling forbid_saved_password
// will clear.
type SavedPasswordImpact struct {
	TotalHosts             int                           `json:"total_hosts"`
	DownstreamBlockedCount int                           `json:"downstream_blocked_count"`
	ActiveSessionCount     int                           `json:"active_session_count"`
	ByUser                 []SavedPasswordUserImpact     `json:"by_user"`
	JumpHosts              []SavedPasswordJumpHostImpact `json:"jump_hosts"`
	AffectedHosts          []HostOwnerRef                `json:"-"`
	DownstreamHosts        []HostOwnerRef                `json:"-"`
}

// HostOwnerRef identifies an affected host and its owner for post-commit cache
// and connection cleanup.
type HostOwnerRef struct {
	OwnerID int64
	HostID  int64
}

// ClearedPasswordsSummary reports what was cleared when forbid_saved_password
// was turned on.
type ClearedPasswordsSummary struct {
	HostsCleared         int                           `json:"hosts_cleared"`
	CredentialsDeleted   int                           `json:"credentials_deleted"`
	DisconnectedSessions int                           `json:"disconnected_sessions,omitempty"`
	JumpHosts            []SavedPasswordJumpHostImpact `json:"jump_hosts,omitempty"`
	AffectedHosts        []HostOwnerRef                `json:"-"`
	DownstreamHosts      []HostOwnerRef                `json:"-"`
}

type rowsQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func previewSavedPasswordImpact(ctx context.Context, q rowsQueryer) (*SavedPasswordImpact, []HostOwnerRef, error) {
	impact := &SavedPasswordImpact{
		ByUser:    []SavedPasswordUserImpact{},
		JumpHosts: []SavedPasswordJumpHostImpact{},
	}

	// Affected password-authenticated hosts.
	rows, err := q.QueryContext(ctx, `
		SELECT h.id, h.owner_id, u.username, u.display_name
		FROM hosts h
		JOIN users u ON u.id = h.owner_id
		WHERE h.auth = ?
		ORDER BY u.username COLLATE NOCASE, h.id`, AuthPassword)
	if err != nil {
		return nil, nil, err
	}
	var refs []HostOwnerRef
	pwHostIDs := map[int64]bool{}
	byUserIdx := map[int64]int{}
	for rows.Next() {
		var hid, uid int64
		var uname, dname string
		if err := rows.Scan(&hid, &uid, &uname, &dname); err != nil {
			rows.Close()
			return nil, nil, err
		}
		refs = append(refs, HostOwnerRef{OwnerID: uid, HostID: hid})
		pwHostIDs[hid] = true
		impact.TotalHosts++
		if idx, ok := byUserIdx[uid]; ok {
			impact.ByUser[idx].Count++
		} else {
			byUserIdx[uid] = len(impact.ByUser)
			impact.ByUser = append(impact.ByUser, SavedPasswordUserImpact{
				UserID:      uid,
				Username:    uname,
				DisplayName: dname,
				Count:       1,
			})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	impact.AffectedHosts = refs

	// Compute distinct non-password hosts that route directly or transitively
	// through a password-authenticated jump host and will enter jump_unavailable.
	if len(pwHostIDs) > 0 {
		type edge struct {
			id      int64
			ownerID int64
			auth    string
			jumpID  int64
		}
		erows, err := q.QueryContext(ctx, `SELECT id, owner_id, auth, jump_host_id FROM hosts WHERE jump_host_id IS NOT NULL`)
		if err != nil {
			return nil, nil, err
		}
		parentOf := map[int64]int64{}
		var edges []edge
		for erows.Next() {
			var e edge
			if err := erows.Scan(&e.id, &e.ownerID, &e.auth, &e.jumpID); err != nil {
				erows.Close()
				return nil, nil, err
			}
			parentOf[e.id] = e.jumpID
			edges = append(edges, e)
		}
		erows.Close()
		if err := erows.Err(); err != nil {
			return nil, nil, err
		}
		seenDownstream := map[int64]bool{}
		for _, e := range edges {
			if e.auth == AuthPassword || seenDownstream[e.id] {
				continue
			}
			cur := e.jumpID
			visited := map[int64]bool{e.id: true}
			blocked := false
			for cur != 0 && !visited[cur] {
				visited[cur] = true
				if pwHostIDs[cur] {
					blocked = true
					break
				}
				cur = parentOf[cur]
			}
			if blocked {
				seenDownstream[e.id] = true
				impact.DownstreamBlockedCount++
				impact.DownstreamHosts = append(impact.DownstreamHosts, HostOwnerRef{OwnerID: e.ownerID, HostID: e.id})
			}
		}
	}

	// Jump hosts that currently use a saved password and have downstream hosts.
	jrows, err := q.QueryContext(ctx, `
		SELECT j.id, j.name, j.owner_id, u.username, u.display_name, d.name
		FROM hosts j
		JOIN hosts d ON d.owner_id = j.owner_id AND d.jump_host_id = j.id
		JOIN users u ON u.id = j.owner_id
		WHERE j.auth = ?
		ORDER BY u.username COLLATE NOCASE, j.name COLLATE NOCASE, d.name COLLATE NOCASE`, AuthPassword)
	if err != nil {
		return nil, nil, err
	}
	jumpIdx := map[int64]int{}
	for jrows.Next() {
		var jid, uid int64
		var jname, uname, dname, depName string
		if err := jrows.Scan(&jid, &jname, &uid, &uname, &dname, &depName); err != nil {
			jrows.Close()
			return nil, nil, err
		}
		if idx, ok := jumpIdx[jid]; ok {
			impact.JumpHosts[idx].DependentNames = append(impact.JumpHosts[idx].DependentNames, depName)
			impact.JumpHosts[idx].DependentCount++
		} else {
			jumpIdx[jid] = len(impact.JumpHosts)
			impact.JumpHosts = append(impact.JumpHosts, SavedPasswordJumpHostImpact{
				HostID:           jid,
				HostName:         jname,
				OwnerID:          uid,
				OwnerUsername:    uname,
				OwnerDisplayName: dname,
				DependentCount:   1,
				DependentNames:   []string{depName},
			})
		}
	}
	jrows.Close()
	if err := jrows.Err(); err != nil {
		return nil, nil, err
	}

	sort.Slice(impact.ByUser, func(i, j int) bool {
		if impact.ByUser[i].Count != impact.ByUser[j].Count {
			return impact.ByUser[i].Count > impact.ByUser[j].Count
		}
		return impact.ByUser[i].Username < impact.ByUser[j].Username
	})

	return impact, refs, nil
}

// PreviewSavedPasswordImpact returns which hosts and jump hosts will be
// affected when forbid_saved_password is enabled.
func (s *Store) PreviewSavedPasswordImpact(ctx context.Context) (*SavedPasswordImpact, error) {
	impact, _, err := previewSavedPasswordImpact(ctx, s.db)
	return impact, err
}

// UpdateSecurityPolicy atomically updates the security policy singleton row.
// When forbidSavedPassword is set to true, it converts all auth='password'
// hosts to auth='ask' (clearing credential_id and bumping version/conn_version
// on affected hosts and their downstream jump-dependent hosts) and permanently
// deletes all password credential rows (kind='password') from credentials
// while leaving private_key credentials untouched.
func (s *Store) UpdateSecurityPolicy(ctx context.Context, actorID int64, requireTOTP, forbidSavedPassword *bool) (*SecurityPolicy, *ClearedPasswordsSummary, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()

	var curReq, curForbid int
	err = tx.QueryRowContext(ctx, `SELECT require_totp, forbid_saved_password FROM security_policy WHERE id = 1`).Scan(&curReq, &curForbid)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO security_policy (id, require_totp, forbid_saved_password, updated_at) VALUES (1, 0, 0, 0)`); err != nil {
			return nil, nil, err
		}
	} else if err != nil {
		return nil, nil, err
	}

	nextReq := curReq != 0
	if requireTOTP != nil {
		nextReq = *requireTOTP
	}
	nextForbid := curForbid != 0
	if forbidSavedPassword != nil {
		nextForbid = *forbidSavedPassword
	}
	now := s.unix()

	if _, err := tx.ExecContext(ctx,
		`UPDATE security_policy SET require_totp = ?, forbid_saved_password = ?, updated_at = ?, updated_by = ? WHERE id = 1`,
		boolInt(nextReq), boolInt(nextForbid), now, actorID); err != nil {
		return nil, nil, err
	}

	var cleared *ClearedPasswordsSummary
	if forbidSavedPassword != nil && *forbidSavedPassword {
		impact, refs, err := previewSavedPasswordImpact(ctx, tx)
		if err != nil {
			return nil, nil, err
		}
		// Bump conn_version on hosts routed through any password-auth jump host
		// before clearing auth='password' on those jump hosts.
		if _, err := tx.ExecContext(ctx, `
			UPDATE hosts
			SET conn_version = conn_version + 1
			WHERE jump_host_id IN (SELECT id FROM hosts WHERE auth = ?)`, AuthPassword); err != nil {
			return nil, nil, err
		}
		hres, err := tx.ExecContext(ctx, `
			UPDATE hosts
			SET auth = ?, credential_id = NULL, access_reason = ?, conn_version = conn_version + 1, version = version + 1, updated_at = ?
			WHERE auth = ?`, AuthAsk, AccessReasonPasswordPolicy, now, AuthPassword)
		if err != nil {
			return nil, nil, err
		}
		hostsCleared, _ := hres.RowsAffected()

		// Permanently remove all saved password credential ciphertexts (kind='password' only;
		// private_key credentials and any stored key passphrases remain untouched).
		cres, err := tx.ExecContext(ctx, `DELETE FROM credentials WHERE kind = ?`, CredPassword)
		if err != nil {
			return nil, nil, err
		}
		credsDeleted, _ := cres.RowsAffected()

		cleared = &ClearedPasswordsSummary{
			HostsCleared:       int(hostsCleared),
			CredentialsDeleted: int(credsDeleted),
			JumpHosts:          impact.JumpHosts,
			AffectedHosts:      refs,
			DownstreamHosts:    impact.DownstreamHosts,
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	uid := actorID
	return &SecurityPolicy{
		RequireTOTP:         nextReq,
		ForbidSavedPassword: nextForbid,
		UpdatedAt:           now,
		UpdatedBy:           &uid,
	}, cleared, nil
}
