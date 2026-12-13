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

// InsertReplyRefusal persists one refusal record and enforces retention bounds
// (maxAge and maxRows) atomically in a single transaction, returning the new ID
// and the retained occurrence count for the same host and reason.
func (s *Store) InsertReplyRefusal(ctx context.Context, row ReplyRefusalRow, maxAge time.Duration, maxRows int) (int64, int, error) {
	now := s.now()
	createdAtMs := row.CreatedAtMs
	if createdAtMs <= 0 {
		createdAtMs = now.UnixMilli()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`INSERT INTO reply_refusals (
			created_at, user_id, host_id, host_name, pane, agent, agent_version,
			cols, rows, gate_type, stage, key_index, reason, error_code, error_message,
			parser_version, keys_sent, prompt_struct, prompt_region, screen_text, log_expected
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		createdAtMs, row.UserID, row.HostID, row.HostName, row.Pane, row.Agent, row.AgentVersion,
		row.Cols, row.Rows, row.GateType, row.Stage, row.KeyIndex, row.Reason, row.ErrorCode, row.ErrorMessage,
		row.ParserVersion, row.KeysSent, row.PromptStruct, row.PromptRegion, row.ScreenText, row.LogExpected,
	)
	if err != nil {
		return 0, 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, 0, err
	}

	if maxAge > 0 {
		cutoff := now.Add(-maxAge).UnixMilli()
		if _, err := tx.ExecContext(ctx, `DELETE FROM reply_refusals WHERE created_at < ?`, cutoff); err != nil {
			return 0, 0, err
		}
	}
	if maxRows > 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM reply_refusals
			 WHERE id NOT IN (
				 SELECT id FROM reply_refusals ORDER BY created_at DESC, id DESC LIMIT ?
			 )`, maxRows); err != nil {
			return 0, 0, err
		}
	}

	var count int
	if row.HostID > 0 {
		err = tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM reply_refusals WHERE host_id = ? AND reason = ?`,
			row.HostID, row.Reason).Scan(&count)
	} else {
		err = tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM reply_refusals WHERE host_id = 0 AND host_name = ? AND reason = ?`,
			row.HostName, row.Reason).Scan(&count)
	}
	if err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return id, count, nil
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
		parser_version, keys_sent, prompt_struct, prompt_region, screen_text, log_expected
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
			&r.ParserVersion, &r.KeysSent, &r.PromptStruct, &r.PromptRegion, &r.ScreenText, &r.LogExpected,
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
		parser_version, keys_sent, prompt_struct, prompt_region, screen_text, log_expected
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
		&r.ParserVersion, &r.KeysSent, &r.PromptStruct, &r.PromptRegion, &r.ScreenText, &r.LogExpected,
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
