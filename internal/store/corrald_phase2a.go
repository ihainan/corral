package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// CorraldPerfDailyDelta is a daily per-host/op/via rollup delta for successful
// operations.
type CorraldPerfDailyDelta struct {
	HostID  int64
	Day     string // UTC YYYY-MM-DD
	Op      string // "send", "card"
	Via     string // "ssh", "corrald"
	Count   int64
	TotalUs int64
}

// CorraldPerfTotal aggregates count and total duration in microseconds.
type CorraldPerfTotal struct {
	Count   int64
	TotalUs int64
}

// AddCorraldPerfDailyBatch atomically merges a batch of daily perf deltas into
// corrald_perf_daily. Deltas for hosts that were concurrently deleted are
// silently skipped so they never fail the rest of the batch.
func (s *Store) AddCorraldPerfDailyBatch(ctx context.Context, deltas []CorraldPerfDailyDelta) error {
	if len(deltas) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO corrald_perf_daily (host_id, day, op, via, count, total_us)
		SELECT ?, ?, ?, ?, ?, ?
		WHERE EXISTS (SELECT 1 FROM hosts WHERE id = ?)
		ON CONFLICT(host_id, day, op, via) DO UPDATE SET
			count = corrald_perf_daily.count + excluded.count,
			total_us = corrald_perf_daily.total_us + excluded.total_us`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, d := range deltas {
		if d.HostID <= 0 || d.Day == "" || d.Op == "" || d.Via == "" || d.Count <= 0 {
			continue
		}
		if d.TotalUs < 0 {
			d.TotalUs = 0
		}
		if _, err := stmt.ExecContext(ctx, d.HostID, d.Day, d.Op, d.Via, d.Count, d.TotalUs, d.HostID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PruneCorraldPerfDaily deletes daily perf rows strictly older than cutoffDay
// (UTC YYYY-MM-DD).
func (s *Store) PruneCorraldPerfDaily(ctx context.Context, cutoffDay string) (int64, error) {
	if cutoffDay == "" {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM corrald_perf_daily WHERE day < ?`, cutoffDay)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CorraldPerfDailyTotals sums count and total_us per op for hostID and via
// within [minDay, maxDay] (inclusive; empty bound is unbounded).
func (s *Store) CorraldPerfDailyTotals(ctx context.Context, hostID int64, via, minDay, maxDay string) (map[string]CorraldPerfTotal, error) {
	var conds []string
	args := []any{hostID, via}
	conds = append(conds, `host_id = ?`, `via = ?`)
	if minDay != "" {
		conds = append(conds, `day >= ?`)
		args = append(args, minDay)
	}
	if maxDay != "" {
		conds = append(conds, `day <= ?`)
		args = append(args, maxDay)
	}
	q := `SELECT op, SUM(count), SUM(total_us) FROM corrald_perf_daily WHERE ` + strings.Join(conds, " AND ") + ` GROUP BY op`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]CorraldPerfTotal)
	for rows.Next() {
		var op string
		var tot CorraldPerfTotal
		if err := rows.Scan(&op, &tot.Count, &tot.TotalUs); err != nil {
			return nil, err
		}
		out[op] = tot
	}
	return out, rows.Err()
}

// CorraldPerfDailyRows returns all stored daily perf rows for hostID (ordered
// by day, op, via).
func (s *Store) CorraldPerfDailyRows(ctx context.Context, hostID int64) ([]CorraldPerfDailyDelta, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT host_id, day, op, via, count, total_us
		FROM corrald_perf_daily
		WHERE host_id = ?
		ORDER BY day ASC, op ASC, via ASC`, hostID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CorraldPerfDailyDelta
	for rows.Next() {
		var d CorraldPerfDailyDelta
		if err := rows.Scan(&d.HostID, &d.Day, &d.Op, &d.Via, &d.Count, &d.TotalUs); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// CorraldUpdateNotice records one host's update outcome (success or rolled-back
// failure) waiting to be shown to an enabled user.
type CorraldUpdateNotice struct {
	ID         int64    `json:"id"`
	UserID     int64    `json:"-"`
	HostID     int64    `json:"host_id"`
	HostName   string   `json:"host_name"`
	OldVersion string   `json:"old_version"`
	NewVersion string   `json:"new_version"`
	NewRelease int64    `json:"new_release"`
	Success    bool     `json:"success"`
	AddedScope []string `json:"added_scope,omitempty"`
	CreatedAt  int64    `json:"created_at"`
	SeenAt     int64    `json:"-"`
}

// RecordCorraldUpdateNotices inserts pending update notices in a single
// transaction. Rows whose user or host no longer exists are skipped safely.
func (s *Store) RecordCorraldUpdateNotices(ctx context.Context, entries []CorraldUpdateNotice) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO corrald_update_notices (user_id, host_id, old_version, new_version, new_release, success, added_scope_json, created_at, seen_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, 0
		WHERE EXISTS (SELECT 1 FROM users WHERE id = ?) AND EXISTS (SELECT 1 FROM hosts WHERE id = ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	now := s.unix()
	for _, e := range entries {
		if e.UserID <= 0 || e.HostID <= 0 {
			continue
		}
		ts := e.CreatedAt
		if ts <= 0 {
			ts = now
		}
		succ := 0
		if e.Success {
			succ = 1
		}
		addedJSON := "[]"
		if len(e.AddedScope) > 0 {
			if b, merr := json.Marshal(e.AddedScope); merr == nil {
				addedJSON = string(b)
			}
		}
		if _, err := stmt.ExecContext(ctx, e.UserID, e.HostID, e.OldVersion, e.NewVersion, e.NewRelease, succ, addedJSON, ts, e.UserID, e.HostID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListUnseenCorraldUpdateNotices returns all unseen update notices for userID,
// joined with each host's display name.
func (s *Store) ListUnseenCorraldUpdateNotices(ctx context.Context, userID int64) ([]CorraldUpdateNotice, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT n.id, n.user_id, n.host_id, COALESCE(h.name, ''), n.old_version, n.new_version, n.new_release, n.success, n.added_scope_json, n.created_at, n.seen_at
		FROM corrald_update_notices n
		JOIN hosts h ON h.id = n.host_id
		WHERE n.user_id = ? AND n.seen_at = 0
		ORDER BY n.created_at ASC, n.id ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []CorraldUpdateNotice
	for rows.Next() {
		var n CorraldUpdateNotice
		var succ int
		var addedJSON string
		if err := rows.Scan(&n.ID, &n.UserID, &n.HostID, &n.HostName, &n.OldVersion, &n.NewVersion, &n.NewRelease, &succ, &addedJSON, &n.CreatedAt, &n.SeenAt); err != nil {
			return nil, err
		}
		n.Success = succ != 0
		if addedJSON != "" && addedJSON != "[]" {
			_ = json.Unmarshal([]byte(addedJSON), &n.AddedScope)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// MarkCorraldUpdateNoticesSeen marks the specified notice IDs belonging to
// userID as seen.
func (s *Store) MarkCorraldUpdateNoticesSeen(ctx context.Context, userID int64, ids []int64) error {
	if userID <= 0 || len(ids) == 0 {
		return nil
	}
	placeholders := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids)+2)
	args = append(args, s.unix(), userID)
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}
	if len(placeholders) == 0 {
		return nil
	}
	q := `UPDATE corrald_update_notices SET seen_at = ? WHERE user_id = ? AND seen_at = 0 AND id IN (` + strings.Join(placeholders, ",") + `)`
	_, err := s.db.ExecContext(ctx, q, args...)
	return err
}

// CorraldChangelogSeen tracks the last corrald version whose changelog a user viewed.
type CorraldChangelogSeen struct {
	LastVersion string
	LastRelease int64
	SeenAt      int64
}

// GetCorraldChangelogSeen returns the user's changelog cursor, or nil if never viewed.
func (s *Store) GetCorraldChangelogSeen(ctx context.Context, userID int64) (*CorraldChangelogSeen, error) {
	var c CorraldChangelogSeen
	err := s.db.QueryRowContext(ctx,
		`SELECT last_version, last_release, seen_at FROM corrald_changelog_seen WHERE user_id = ?`, userID).
		Scan(&c.LastVersion, &c.LastRelease, &c.SeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// SetCorraldChangelogSeen records the latest version whose changelog userID viewed.
func (s *Store) SetCorraldChangelogSeen(ctx context.Context, userID int64, version string, release int64) error {
	if userID <= 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO corrald_changelog_seen (user_id, last_version, last_release, seen_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			last_version = excluded.last_version,
			last_release = excluded.last_release,
			seen_at = excluded.seen_at`,
		userID, version, release, s.unix())
	return err
}

// HostOwnerID returns the owner_id for hostID (internal gateway use).
func (s *Store) HostOwnerID(ctx context.Context, hostID int64) (int64, error) {
	var ownerID int64
	err := s.db.QueryRowContext(ctx, `SELECT owner_id FROM hosts WHERE id = ?`, hostID).Scan(&ownerID)
	if err != nil {
		return 0, notFound(err)
	}
	return ownerID, nil
}

// HostMeta returns (ownerID, name) for hostID (internal gateway use).
func (s *Store) HostMeta(ctx context.Context, hostID int64) (int64, string, error) {
	var ownerID int64
	var name string
	err := s.db.QueryRowContext(ctx, `SELECT owner_id, COALESCE(name, '') FROM hosts WHERE id = ?`, hostID).Scan(&ownerID, &name)
	if err != nil {
		return 0, "", notFound(err)
	}
	return ownerID, name, nil
}

// CorraldAutoAddedScope records one automatic low-risk scope extension on a
// host so the host page can list auto-added read items with dates.
type CorraldAutoAddedScope struct {
	ID          int64    `json:"id,omitempty"`
	HostID      int64    `json:"-"`
	FromVersion string   `json:"from_version,omitempty"`
	ToVersion   string   `json:"version,omitempty"`
	Added       []string `json:"added"`
	CreatedAt   int64    `json:"at"`
}

// RecordCorraldAutoAddedScope appends a low-risk scope auto-extension entry
// for hostID. Skips safely if hostID no longer exists or added is empty.
func (s *Store) RecordCorraldAutoAddedScope(ctx context.Context, hostID int64, fromVersion, toVersion string, added []string) error {
	if hostID <= 0 || len(added) == 0 {
		return nil
	}
	b, err := json.Marshal(added)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO corrald_scope_auto_added (host_id, from_version, to_version, added_json, created_at)
		SELECT ?, ?, ?, ?, ?
		WHERE EXISTS (SELECT 1 FROM hosts WHERE id = ?)`,
		hostID, fromVersion, toVersion, string(b), s.unix(), hostID)
	return err
}

// ListCorraldAutoAddedScopes returns recorded low-risk scope auto-extensions
// for hostID, newest first.
func (s *Store) ListCorraldAutoAddedScopes(ctx context.Context, hostID int64) ([]CorraldAutoAddedScope, error) {
	if hostID <= 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, host_id, from_version, to_version, added_json, created_at
		FROM corrald_scope_auto_added
		WHERE host_id = ?
		ORDER BY created_at DESC, id DESC
		LIMIT 50`, hostID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CorraldAutoAddedScope
	for rows.Next() {
		var e CorraldAutoAddedScope
		var addedJSON string
		if err := rows.Scan(&e.ID, &e.HostID, &e.FromVersion, &e.ToVersion, &addedJSON, &e.CreatedAt); err != nil {
			return nil, err
		}
		if addedJSON != "" {
			_ = json.Unmarshal([]byte(addedJSON), &e.Added)
		}
		if len(e.Added) > 0 {
			out = append(out, e)
		}
	}
	return out, rows.Err()
}

// ClearCorraldAutoAddedScopes removes recorded auto-added scope entries for
// hostID (called on fresh install or removal).
func (s *Store) ClearCorraldAutoAddedScopes(ctx context.Context, hostID int64) error {
	if hostID <= 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM corrald_scope_auto_added WHERE host_id = ?`, hostID)
	return err
}

// ClaimCorraldScopeNotification atomically records that a Web Push / webhook
// notification for (userID, hostID, kind, targetVersion, manifestHash) is being
// sent. Returns true on the first call and false on subsequent duplicates.
// Callers must call ReleaseCorraldScopeNotification if delivery fails or is
// dropped so a later check can retry.
func (s *Store) ClaimCorraldScopeNotification(ctx context.Context, userID, hostID int64, kind, targetVersion, manifestHash string) (bool, error) {
	if userID <= 0 || hostID <= 0 || kind == "" || targetVersion == "" {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO corrald_scope_notifications (user_id, host_id, kind, target_version, manifest_hash, sent_at)
		SELECT ?, ?, ?, ?, ?, ?
		WHERE EXISTS (SELECT 1 FROM users WHERE id = ?) AND EXISTS (SELECT 1 FROM hosts WHERE id = ?)`,
		userID, hostID, kind, targetVersion, manifestHash, s.unix(), userID, hostID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReleaseCorraldScopeNotification removes a previously claimed notification
// dedup record when delivery was dropped or failed, allowing a subsequent
// check to retry.
func (s *Store) ReleaseCorraldScopeNotification(ctx context.Context, userID, hostID int64, kind, targetVersion, manifestHash string) error {
	if userID <= 0 || hostID <= 0 || kind == "" || targetVersion == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM corrald_scope_notifications
		WHERE user_id = ? AND host_id = ? AND kind = ? AND target_version = ? AND manifest_hash = ?`,
		userID, hostID, kind, targetVersion, manifestHash)
	return err
}

// CorraldAutoScopeExtendParams describes an atomic low-risk scope auto-extension
// that updates corrald_hosts.manifest_json, records the system audit entry, and
// inserts the corrald_scope_auto_added history row in a single transaction.
type CorraldAutoScopeExtendParams struct {
	HostID               int64
	HostName             string
	ExpectedManifestJSON string
	NextManifestJSON     string
	BoundFingerprint     string
	BoundUsername        string
	BoundGateway         string
	AllowedOpID          string // optional; when empty requires active_op_id = ''
	FromVersion          string
	ToVersion            string
	Added                []string
}

// ApplyCorraldAutoScopeExtension atomically updates manifest_json (ONLY when
// manifest_json, binding triple, and state still match and host is not in
// off/removing/remove_pending/rebind) AND inserts the system
// corrald.scope_auto_extended audit row AND the corrald_scope_auto_added
// history row in one SQLite transaction.
func (s *Store) ApplyCorraldAutoScopeExtension(ctx context.Context, p CorraldAutoScopeExtendParams) (bool, error) {
	if p.HostID <= 0 || p.NextManifestJSON == "" || len(p.Added) == 0 ||
		p.BoundFingerprint == "" || p.BoundUsername == "" || p.BoundGateway == "" {
		return false, nil
	}
	addedJSON, err := json.Marshal(p.Added)
	if err != nil {
		return false, err
	}
	auditDetail, err := json.Marshal(map[string]any{
		"host":         p.HostName,
		"from_version": p.FromVersion,
		"to_version":   p.ToVersion,
		"added":        p.Added,
	})
	if err != nil {
		return false, err
	}

	now := s.unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE corrald_hosts
		SET manifest_json = ?, updated_at = ?
		WHERE host_id = ?
		  AND manifest_json = ?
		  AND bound_fingerprint = ?
		  AND bound_username = ?
		  AND bound_gateway = ?
		  AND state NOT IN ('off', 'removing', 'remove_pending', 'rebind')
		  AND (active_op_id = '' OR (? != '' AND active_op_id = ?))`,
		p.NextManifestJSON, now,
		p.HostID, p.ExpectedManifestJSON,
		p.BoundFingerprint, p.BoundUsername, p.BoundGateway,
		p.AllowedOpID, p.AllowedOpID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO audit_log (ts, user_id, username, action, target, ip, detail) VALUES (?, NULL, 'system', 'corrald.scope_auto_extended', ?, '', ?)`,
		now, p.HostName, string(auditDetail)); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO corrald_scope_auto_added (host_id, from_version, to_version, added_json, created_at)
		SELECT ?, ?, ?, ?, ?
		WHERE EXISTS (SELECT 1 FROM hosts WHERE id = ?)`,
		p.HostID, p.FromVersion, p.ToVersion, string(addedJSON), now, p.HostID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// UpdateCorraldManifestIfMatch atomically updates manifest_json on hostID ONLY
// when manifest_json and binding still match, no op is active, and the host is
// not off/removing/remove_pending/rebind.
func (s *Store) UpdateCorraldManifestIfMatch(ctx context.Context, hostID int64, expectedManifestJSON, nextManifestJSON, boundFingerprint, boundUsername, boundGateway string) (bool, error) {
	if hostID <= 0 || nextManifestJSON == "" || boundFingerprint == "" || boundUsername == "" || boundGateway == "" {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE corrald_hosts
		SET manifest_json = ?, updated_at = ?
		WHERE host_id = ?
		  AND manifest_json = ?
		  AND bound_fingerprint = ?
		  AND bound_username = ?
		  AND bound_gateway = ?
		  AND active_op_id = ''
		  AND state NOT IN ('off', 'removing', 'remove_pending', 'rebind')`,
		nextManifestJSON, s.unix(), hostID, expectedManifestJSON, boundFingerprint, boundUsername, boundGateway)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// MarkCorraldHostsRemovePending transitions the given host IDs (and any non-off
// peers sharing fingerprint+username) to remove_pending so the host's files are
// cleaned up on next SSH connection or immediate cleanup.
func (s *Store) MarkCorraldHostsRemovePending(ctx context.Context, hostIDs []int64, fingerprint, username string) error {
	return s.MarkCorraldHostsRemovePendingIfOp(ctx, hostIDs, fingerprint, username, "")
}

// MarkCorraldHostsRemovePendingIfOp conditionally transitions idle rows (or rows
// owned by allowedOpID) to remove_pending without clobbering a concurrent new
// install/update operation's active_op_id.
func (s *Store) MarkCorraldHostsRemovePendingIfOp(ctx context.Context, hostIDs []int64, fingerprint, username, allowedOpID string) error {
	now := s.unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	acctKey := CorraldAccountKey(fingerprint, username)
	for _, id := range hostIDs {
		if id <= 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE corrald_hosts
			SET state = 'remove_pending', active_op_id = '',
			    pending_remove_account = CASE
			        WHEN ? != '' THEN ?
			        WHEN bound_fingerprint != '' AND bound_username != '' THEN bound_fingerprint || char(0) || bound_username
			        ELSE pending_remove_account
			    END,
			    updated_at = ?
			WHERE host_id = ? AND state NOT IN ('off')
			  AND ((active_op_id = '' AND state NOT IN ('installing')) OR (? != '' AND active_op_id = ?))`,
			acctKey, acctKey, now, id, allowedOpID, allowedOpID); err != nil {
			return err
		}
	}
	if fingerprint != "" && username != "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE corrald_hosts
			SET state = 'remove_pending', active_op_id = '', pending_remove_account = ?, updated_at = ?
			WHERE bound_fingerprint = ? AND bound_username = ? AND state NOT IN ('off')
			  AND ((active_op_id = '' AND state NOT IN ('installing')) OR (? != '' AND active_op_id = ?))`,
			acctKey, now, fingerprint, username, allowedOpID, allowedOpID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MarkCorraldHostsStopped transitions active hosts for a disconnected account
// to stopped without downgrading hosts that are already in remove_pending or
// removing (transient check/cleanup failures must keep remove_pending for retry).
func (s *Store) MarkCorraldHostsStopped(ctx context.Context, hostIDs []int64, fingerprint, username string) error {
	return s.MarkCorraldHostsStoppedIfOp(ctx, hostIDs, fingerprint, username, "")
}

// MarkCorraldHostsStoppedIfOp conditionally transitions idle active rows (or
// rows owned by allowedOpID) to stopped without touching remove_pending/removing
// or any concurrent new operation.
func (s *Store) MarkCorraldHostsStoppedIfOp(ctx context.Context, hostIDs []int64, fingerprint, username, allowedOpID string) error {
	now := s.unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, id := range hostIDs {
		if id <= 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE corrald_hosts
			SET state = 'stopped', active_op_id = '', updated_at = ?
			WHERE host_id = ? AND state IN ('running', 'lost', 'updating', 'incompatible')
			  AND (active_op_id = '' OR (? != '' AND active_op_id = ?))`,
			now, id, allowedOpID, allowedOpID); err != nil {
			return err
		}
	}
	if fingerprint != "" && username != "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE corrald_hosts
			SET state = 'stopped', active_op_id = '', updated_at = ?
			WHERE bound_fingerprint = ? AND bound_username = ? AND state IN ('running', 'lost', 'updating', 'incompatible')
			  AND (active_op_id = '' OR (? != '' AND active_op_id = ?))`,
			now, fingerprint, username, allowedOpID, allowedOpID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MarkCorraldHostsPreservedOtherGateway transitions active OR remove_pending /
// removing hosts to stopped ONLY when another gateway is confirmed to be using
// corrald (or an older daemon cannot support safe conditional shutdown/uninstall).
func (s *Store) MarkCorraldHostsPreservedOtherGateway(ctx context.Context, hostIDs []int64, fingerprint, username string) error {
	return s.MarkCorraldHostsPreservedOtherGatewayIfOp(ctx, hostIDs, fingerprint, username, "")
}

// MarkCorraldHostsPreservedOtherGatewayIfOp conditionally marks hosts stopped
// when another gateway is confirmed, without clobbering a different active op.
func (s *Store) MarkCorraldHostsPreservedOtherGatewayIfOp(ctx context.Context, hostIDs []int64, fingerprint, username, allowedOpID string) error {
	now := s.unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, id := range hostIDs {
		if id <= 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE corrald_hosts
			SET state = 'stopped', active_op_id = '', pending_remove_account = '', updated_at = ?
			WHERE host_id = ? AND (
				(state IN ('running', 'lost', 'updating', 'incompatible', 'remove_pending', 'removing') AND active_op_id = '')
				OR (? != '' AND active_op_id = ?)
			)`, now, id, allowedOpID, allowedOpID); err != nil {
			return err
		}
	}
	if fingerprint != "" && username != "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE corrald_hosts
			SET state = 'stopped', active_op_id = '', pending_remove_account = '', updated_at = ?
			WHERE bound_fingerprint = ? AND bound_username = ? AND (
				(state IN ('running', 'lost', 'updating', 'incompatible', 'remove_pending', 'removing') AND active_op_id = '')
				OR (? != '' AND active_op_id = ?)
			)`, now, fingerprint, username, allowedOpID, allowedOpID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CorraldHostWithOwner pairs a corrald_hosts row with its owning Corral user.
type CorraldHostWithOwner struct {
	HostID     int64
	OwnerID    int64
	CorralUser string
	Host       *CorraldHost
}

// ListCorraldHostsByStates returns all corrald_hosts rows whose state is in
// states, joined with hosts and users.
func (s *Store) ListCorraldHostsByStates(ctx context.Context, states ...string) ([]CorraldHostWithOwner, error) {
	if len(states) == 0 {
		return nil, nil
	}
	placeholders := make([]string, 0, len(states))
	args := make([]any, 0, len(states))
	for _, st := range states {
		if st == "" {
			continue
		}
		placeholders = append(placeholders, "?")
		args = append(args, st)
	}
	if len(placeholders) == 0 {
		return nil, nil
	}
	q := `
		SELECT h.owner_id, COALESCE(u.username, ''), ` + corraldHostQualifiedCols + `
		FROM corrald_hosts ch
		JOIN hosts h ON h.id = ch.host_id
		LEFT JOIN users u ON u.id = h.owner_id
		WHERE ch.state IN (` + strings.Join(placeholders, ",") + `)
		ORDER BY ch.host_id ASC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []CorraldHostWithOwner
	for rows.Next() {
		var ownerID int64
		var corralUser string
		ch := &CorraldHost{}
		var consentBy sql.NullInt64
		var filesJSON, pausedJSON, failedJSON string
		if err := rows.Scan(
			&ownerID, &corralUser,
			&ch.HostID, &ch.State, &consentBy, &ch.ConsentAt,
			&ch.BoundFingerprint, &ch.BoundUsername, &ch.BoundGateway,
			&ch.ManifestJSON, &ch.Version, &ch.Release,
			&ch.MachineID, &ch.SocketPath, &filesJSON, &pausedJSON, &failedJSON,
			&ch.ActiveOpID, &ch.PendingRemoveAccount, &ch.InstanceID, &ch.UpdatedFromVer, &ch.UpdatedFromRel, &ch.UpdatedFromTarget,
			&ch.UpdateTargetVer, &ch.UpdateTargetRel, &ch.UpdateReadyAt, &ch.UpdateCrashCount,
			&ch.LastOKAt, &ch.LastError, &ch.RestartCount, &ch.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if consentBy.Valid {
			v := consentBy.Int64
			ch.ConsentBy = &v
		}
		if filesJSON != "" {
			_ = json.Unmarshal([]byte(filesJSON), &ch.Files)
		}
		if ch.Files == nil {
			ch.Files = []string{}
		}
		if pausedJSON != "" {
			_ = json.Unmarshal([]byte(pausedJSON), &ch.PausedUsers)
		}
		if ch.PausedUsers == nil {
			ch.PausedUsers = []int64{}
		}
		if failedJSON != "" {
			_ = json.Unmarshal([]byte(failedJSON), &ch.FailedReleases)
		}
		if ch.FailedReleases == nil {
			ch.FailedReleases = []int64{}
		}
		out = append(out, CorraldHostWithOwner{
			HostID:     ch.HostID,
			OwnerID:    ownerID,
			CorralUser: corralUser,
			Host:       ch,
		})
	}
	return out, rows.Err()
}

// HasCorraldHostsInStates reports whether any corrald_hosts row currently has
// one of the given states.
func (s *Store) HasCorraldHostsInStates(ctx context.Context, states ...string) (bool, error) {
	if len(states) == 0 {
		return false, nil
	}
	placeholders := make([]string, 0, len(states))
	args := make([]any, 0, len(states))
	for _, st := range states {
		if st == "" {
			continue
		}
		placeholders = append(placeholders, "?")
		args = append(args, st)
	}
	if len(placeholders) == 0 {
		return false, nil
	}
	var one int
	q := `SELECT 1 FROM corrald_hosts WHERE state IN (` + strings.Join(placeholders, ",") + `) LIMIT 1`
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ResetCorraldHostOff resets a single corrald_hosts row to 'off' after cleanup.
func (s *Store) ResetCorraldHostOff(ctx context.Context, hostID int64) error {
	return s.ResetCorraldHostOffIfIdle(ctx, hostID, "")
}

// SetCorraldHostInstanceID records the non-secret verified daemon instance
// fingerprint on hostID so remove_pending cleanup can match sibling records of
// the exact same instance without colliding across clones (Review #11).
func (s *Store) SetCorraldHostInstanceID(ctx context.Context, hostID int64, instanceID string) error {
	if hostID <= 0 || instanceID == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE corrald_hosts SET instance_id = ? WHERE host_id = ?`, instanceID, hostID)
	return err
}

// ResetCorraldHostOffIfIdle conditionally resets hostID to 'off' ONLY when the
// row is idle (not actively installing/updating) or owned by allowedOpID.
func (s *Store) ResetCorraldHostOffIfIdle(ctx context.Context, hostID int64, allowedOpID string) error {
	if hostID <= 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE corrald_hosts
		SET state = 'off', version = '', release = 0, socket_path = '', files_json = '[]',
		    paused_users_json = '[]', failed_releases_json = '[]', active_op_id = '',
		    pending_remove_account = '', instance_id = '',
		    updated_from_ver = '', updated_from_rel = 0, updated_from_target = '',
		    update_target_ver = '', update_target_rel = 0, update_ready_at = 0, update_crash_count = 0,
		    last_error = '', restart_count = 0, updated_at = ?
		WHERE host_id = ?
		  AND ((active_op_id = '' AND state NOT IN ('installing', 'updating')) OR (? != '' AND active_op_id = ?))`,
		s.unix(), hostID, allowedOpID, allowedOpID)
	return err
}

// CorraldResetByBindingIfIdle conditionally resets corrald_hosts rows for
// (fingerprint, username) or pending removal for that account to 'off' ONLY
// when idle (not actively installing or updating) or owned by allowedOpID, so
// a concurrent install on a peer host is never clobbered.
func (s *Store) CorraldResetByBindingIfIdle(ctx context.Context, fingerprint, username, allowedOpID string) error {
	if fingerprint == "" || username == "" {
		return nil
	}
	acctKey := CorraldAccountKey(fingerprint, username)
	_, err := s.db.ExecContext(ctx, `
		UPDATE corrald_hosts
		SET state = 'off', version = '', release = 0, socket_path = '', files_json = '[]',
		    paused_users_json = '[]', failed_releases_json = '[]', active_op_id = '',
		    pending_remove_account = '',
		    updated_from_ver = '', updated_from_rel = 0, updated_from_target = '',
		    update_target_ver = '', update_target_rel = 0, update_ready_at = 0, update_crash_count = 0,
		    last_error = '', restart_count = 0, updated_at = ?
		WHERE ((bound_fingerprint = ? AND bound_username = ?) OR pending_remove_account = ?)
		  AND ((active_op_id = '' AND state NOT IN ('installing', 'updating')) OR (? != '' AND active_op_id = ?))`,
		s.unix(), fingerprint, username, acctKey, allowedOpID, allowedOpID)
	return err
}

// CorraldResetHostsIfIdle conditionally resets ONLY the specified hostIDs (plus
// any row explicitly holding allowedOpID when non-empty, or any
// removing/remove_pending row matching the verified instanceID when non-empty)
// to 'off' when idle or owned by allowedOpID. Independent clones sharing
// (fingerprint, username) or pending_remove_account are never modified (Review #11).
func (s *Store) CorraldResetHostsIfIdle(ctx context.Context, hostIDs []int64, allowedOpID, instanceID string) error {
	now := s.unix()
	seen := make(map[int64]struct{}, len(hostIDs))
	for _, hid := range hostIDs {
		if hid <= 0 {
			continue
		}
		if _, dup := seen[hid]; dup {
			continue
		}
		seen[hid] = struct{}{}
		if err := s.ResetCorraldHostOffIfIdle(ctx, hid, allowedOpID); err != nil {
			return err
		}
	}
	if allowedOpID != "" {
		if _, err := s.db.ExecContext(ctx, `
			UPDATE corrald_hosts
			SET state = 'off', version = '', release = 0, socket_path = '', files_json = '[]',
			    paused_users_json = '[]', failed_releases_json = '[]', active_op_id = '',
			    pending_remove_account = '', instance_id = '',
			    updated_from_ver = '', updated_from_rel = 0, updated_from_target = '',
			    update_target_ver = '', update_target_rel = 0, update_ready_at = 0, update_crash_count = 0,
			    last_error = '', restart_count = 0, updated_at = ?
			WHERE active_op_id = ?`,
			now, allowedOpID); err != nil {
			return err
		}
	}
	if instanceID != "" {
		if _, err := s.db.ExecContext(ctx, `
			UPDATE corrald_hosts
			SET state = 'off', version = '', release = 0, socket_path = '', files_json = '[]',
			    paused_users_json = '[]', failed_releases_json = '[]', active_op_id = '',
			    pending_remove_account = '', instance_id = '',
			    updated_from_ver = '', updated_from_rel = 0, updated_from_target = '',
			    update_target_ver = '', update_target_rel = 0, update_ready_at = 0, update_crash_count = 0,
			    last_error = '', restart_count = 0, updated_at = ?
			WHERE instance_id = ?
			  AND state IN ('removing', 'remove_pending')
			  AND (active_op_id = '' OR (? != '' AND active_op_id = ?))`,
			now, instanceID, allowedOpID, allowedOpID); err != nil {
			return err
		}
	}
	return nil
}
