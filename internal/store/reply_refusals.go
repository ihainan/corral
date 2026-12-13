package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// ReplyRefusalRow is a persisted sanitized answer-card refusal diagnostic record.
type ReplyRefusalRow struct {
	ID            int64
	CreatedAtMs   int64
	UserID        int64
	HostID        int64
	HostName      string
	Pane          string
	Agent         string
	AgentVersion  string
	Cols          int
	Rows          int
	GateType      string
	Stage         string
	KeyIndex      int
	Reason        string
	ErrorCode     string
	ErrorMessage  string
	ParserVersion int
	KeysSent      int
	PromptStruct  string
	PromptRegion  string
	ScreenText    string
	ScreenSource  string
	LogExpected   string
}

// ReplyRefusalFilter narrows ListReplyRefusals queries.
type ReplyRefusalFilter struct {
	Reason   string
	HostID   int64
	HostName string
	Agent    string
	Limit    int
}

// InsertReplyRefusal persists one refusal record in a single short statement
// (cleanup runs periodically outside the insert path) and returns the new ID.
func (s *Store) InsertReplyRefusal(ctx context.Context, row ReplyRefusalRow) (int64, error) {
	createdAtMs := row.CreatedAtMs
	if createdAtMs <= 0 {
		createdAtMs = s.now().UnixMilli()
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO reply_refusals (
			created_at, user_id, host_id, host_name, pane, agent, agent_version,
			cols, rows, gate_type, stage, key_index, reason, error_code, error_message,
			parser_version, keys_sent, prompt_struct, prompt_region, screen_text, screen_source, log_expected
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		createdAtMs, row.UserID, row.HostID, row.HostName, row.Pane, row.Agent, row.AgentVersion,
		row.Cols, row.Rows, row.GateType, row.Stage, row.KeyIndex, row.Reason, row.ErrorCode, row.ErrorMessage,
		row.ParserVersion, row.KeysSent, row.PromptStruct, row.PromptRegion, row.ScreenText, row.ScreenSource, row.LogExpected,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// PruneReplyRefusals deletes refusal rows older than maxAge relative to now and
// trims rows beyond the newest maxRows, returning the total number of rows removed.
func (s *Store) PruneReplyRefusals(ctx context.Context, now time.Time, maxAge time.Duration, maxRows int) (int64, error) {
	if now.IsZero() {
		now = s.now()
	}
	var removed int64
	if maxAge > 0 {
		cutoff := now.Add(-maxAge).UnixMilli()
		res, err := s.db.ExecContext(ctx, `DELETE FROM reply_refusals WHERE created_at < ?`, cutoff)
		if err != nil {
			return removed, err
		}
		if n, err := res.RowsAffected(); err == nil {
			removed += n
		}
	}
	if maxRows > 0 {
		res, err := s.db.ExecContext(ctx,
			`DELETE FROM reply_refusals
			 WHERE id NOT IN (
				 SELECT id FROM reply_refusals ORDER BY created_at DESC, id DESC LIMIT ?
			 )`, maxRows)
		if err != nil {
			return removed, err
		}
		if n, err := res.RowsAffected(); err == nil {
			removed += n
		}
	}
	return removed, nil
}

// ReplyRefusalNotifyCheck inspects the database after inserting row id to decide
// whether an admin notification should be sent:
//   - retained is true only if row id still exists and falls within both maxAge
//     and the newest maxRows window (so an out-of-order or evicted row never
//     triggers a notification).
//   - recentOthers is the number of OTHER records for the same host and reason
//     within the past cooldown window (notify only when recentOthers == 0).
//   - totalCount is the retained occurrence count for the same host and reason
//     in the database (used for "第 N 次" / "#N").
func (s *Store) ReplyRefusalNotifyCheck(
	ctx context.Context,
	id int64,
	hostID int64,
	hostName, reason string,
	now time.Time,
	maxAge time.Duration,
	maxRows int,
	cooldown time.Duration,
) (retained bool, recentOthers int, totalCount int, err error) {
	if now.IsZero() {
		now = s.now()
	}
	var rowCreatedAt int64
	err = s.db.QueryRowContext(ctx, `SELECT created_at FROM reply_refusals WHERE id = ?`, id).Scan(&rowCreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, 0, 0, nil
		}
		return false, 0, 0, err
	}
	var ageCutoff int64
	if maxAge > 0 {
		ageCutoff = now.Add(-maxAge).UnixMilli()
		if rowCreatedAt < ageCutoff {
			return false, 0, 0, nil
		}
	}
	if maxRows > 0 {
		var newer int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM reply_refusals
			 WHERE created_at >= ? AND (created_at > ? OR (created_at = ? AND id > ?))`,
			ageCutoff, rowCreatedAt, rowCreatedAt, id,
		).Scan(&newer); err != nil {
			return false, 0, 0, err
		}
		if newer >= maxRows {
			return false, 0, 0, nil
		}
	}

	cooldownCutoff := now.Add(-cooldown).UnixMilli()
	if hostID > 0 {
		err = s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM reply_refusals
			 WHERE id != ? AND host_id = ? AND reason = ? AND created_at >= ?`,
			id, hostID, reason, cooldownCutoff,
		).Scan(&recentOthers)
	} else {
		err = s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM reply_refusals
			 WHERE id != ? AND host_id = 0 AND host_name = ? AND reason = ? AND created_at >= ?`,
			id, hostName, reason, cooldownCutoff,
		).Scan(&recentOthers)
	}
	if err != nil {
		return false, 0, 0, err
	}

	if maxRows > 0 {
		if hostID > 0 {
			err = s.db.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM (
					SELECT id, host_id, host_name, reason FROM reply_refusals
					WHERE created_at >= ?
					ORDER BY created_at DESC, id DESC
					LIMIT ?
				) WHERE host_id = ? AND reason = ?`,
				ageCutoff, maxRows, hostID, reason,
			).Scan(&totalCount)
		} else {
			err = s.db.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM (
					SELECT id, host_id, host_name, reason FROM reply_refusals
					WHERE created_at >= ?
					ORDER BY created_at DESC, id DESC
					LIMIT ?
				) WHERE host_id = 0 AND host_name = ? AND reason = ?`,
				ageCutoff, maxRows, hostName, reason,
			).Scan(&totalCount)
		}
	} else if hostID > 0 {
		err = s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM reply_refusals WHERE created_at >= ? AND host_id = ? AND reason = ?`,
			ageCutoff, hostID, reason,
		).Scan(&totalCount)
	} else {
		err = s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM reply_refusals WHERE created_at >= ? AND host_id = 0 AND host_name = ? AND reason = ?`,
			ageCutoff, hostName, reason,
		).Scan(&totalCount)
	}
	if err != nil {
		return false, 0, 0, err
	}
	return true, recentOthers, totalCount, nil
}

// ListReplyRefusals returns retained refusal records ordered newest-first.
func (s *Store) ListReplyRefusals(ctx context.Context, filter ReplyRefusalFilter, maxAge time.Duration) ([]ReplyRefusalRow, error) {
	var where []string
	var args []any
	if maxAge > 0 {
		cutoff := s.now().Add(-maxAge).UnixMilli()
		where = append(where, `created_at >= ?`)
		args = append(args, cutoff)
	}
	if r := strings.TrimSpace(filter.Reason); r != "" {
		where = append(where, `reason = ?`)
		args = append(args, r)
	}
	if filter.HostID > 0 {
		where = append(where, `host_id = ?`)
		args = append(args, filter.HostID)
	} else if h := strings.TrimSpace(filter.HostName); h != "" {
		where = append(where, `host_name = ?`)
		args = append(args, h)
	}
	if a := strings.TrimSpace(filter.Agent); a != "" {
		where = append(where, `agent = ?`)
		args = append(args, a)
	}

	query := `SELECT id, created_at, user_id, host_id, host_name, pane, agent, agent_version,
		cols, rows, gate_type, stage, key_index, reason, error_code, error_message,
		parser_version, keys_sent, prompt_struct, prompt_region, screen_text, screen_source, log_expected
		FROM reply_refusals`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	query += ` ORDER BY created_at DESC, id DESC`
	if filter.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, filter.Limit)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReplyRefusalRow{}
	for rows.Next() {
		var r ReplyRefusalRow
		if err := rows.Scan(
			&r.ID, &r.CreatedAtMs, &r.UserID, &r.HostID, &r.HostName, &r.Pane, &r.Agent, &r.AgentVersion,
			&r.Cols, &r.Rows, &r.GateType, &r.Stage, &r.KeyIndex, &r.Reason, &r.ErrorCode, &r.ErrorMessage,
			&r.ParserVersion, &r.KeysSent, &r.PromptStruct, &r.PromptRegion, &r.ScreenText, &r.ScreenSource, &r.LogExpected,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetReplyRefusal returns a single retained refusal record by ID, or ErrNotFound.
func (s *Store) GetReplyRefusal(ctx context.Context, id int64, maxAge time.Duration) (*ReplyRefusalRow, error) {
	query := `SELECT id, created_at, user_id, host_id, host_name, pane, agent, agent_version,
		cols, rows, gate_type, stage, key_index, reason, error_code, error_message,
		parser_version, keys_sent, prompt_struct, prompt_region, screen_text, screen_source, log_expected
		FROM reply_refusals WHERE id = ?`
	args := []any{id}
	if maxAge > 0 {
		cutoff := s.now().Add(-maxAge).UnixMilli()
		query += ` AND created_at >= ?`
		args = append(args, cutoff)
	}
	var r ReplyRefusalRow
	err := s.db.QueryRowContext(ctx, query, args...).Scan(
		&r.ID, &r.CreatedAtMs, &r.UserID, &r.HostID, &r.HostName, &r.Pane, &r.Agent, &r.AgentVersion,
		&r.Cols, &r.Rows, &r.GateType, &r.Stage, &r.KeyIndex, &r.Reason, &r.ErrorCode, &r.ErrorMessage,
		&r.ParserVersion, &r.KeysSent, &r.PromptStruct, &r.PromptRegion, &r.ScreenText, &r.ScreenSource, &r.LogExpected,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &r, nil
}

// ClearReplyRefusals deletes all persisted refusal records and returns the count deleted.
func (s *Store) ClearReplyRefusals(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM reply_refusals`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
