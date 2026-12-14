package store

import (
	"context"
	"strings"
)

// ApprovalReceipt records one confirmed approval card decision so it stays
// visible in the conversation across page refreshes and syncs to other users
// viewing the same session or underlying server pane.
type ApprovalReceipt struct {
	ID           int64  `json:"id"`
	SessionID    string `json:"session_id"`
	HostID       int64  `json:"host_id,omitempty"`
	ServerKey    string `json:"server_key,omitempty"`
	Pane         string `json:"pane,omitempty"`
	AgentSession string `json:"agent_session,omitempty"`
	InstanceID   string `json:"instance_id,omitempty"`
	ToolName     string `json:"tool_name,omitempty"`
	Command      string `json:"command,omitempty"`
	ChoiceKey    string `json:"choice_key,omitempty"`
	ChoiceLabel  string `json:"choice_label"`
	UserID       int64  `json:"user_id,omitempty"`
	Username     string `json:"username"`
	CreatedAt    int64  `json:"created_at"` // unix ms
}

// CreateApprovalReceipt inserts a confirmed approval receipt and returns the
// persisted record (with ID populated). When a receipt with the same non-empty
// instance_id already exists for the same session/server+pane, returns the
// existing record instead of duplicating it.
func (s *Store) CreateApprovalReceipt(ctx context.Context, r ApprovalReceipt) (ApprovalReceipt, error) {
	if r.CreatedAt <= 0 {
		r.CreatedAt = s.now().UnixMilli()
	}
	if inst := strings.TrimSpace(r.InstanceID); inst != "" {
		var existing ApprovalReceipt
		var rowQuery string
		var args []any
		if strings.TrimSpace(r.ServerKey) != "" {
			rowQuery = `SELECT id, session_id, host_id, server_key, pane, agent_session, instance_id, tool_name, command, choice_key, choice_label, user_id, username, created_at
				FROM approval_receipts
				WHERE instance_id = ? AND pane = ? AND (session_id = ? OR server_key = ?)
				ORDER BY id DESC LIMIT 1`
			args = []any{inst, r.Pane, r.SessionID, r.ServerKey}
		} else {
			rowQuery = `SELECT id, session_id, host_id, server_key, pane, agent_session, instance_id, tool_name, command, choice_key, choice_label, user_id, username, created_at
				FROM approval_receipts
				WHERE instance_id = ? AND pane = ? AND session_id = ?
				ORDER BY id DESC LIMIT 1`
			args = []any{inst, r.Pane, r.SessionID}
		}
		err := s.db.QueryRowContext(ctx, rowQuery, args...).Scan(
			&existing.ID, &existing.SessionID, &existing.HostID, &existing.ServerKey,
			&existing.Pane, &existing.AgentSession, &existing.InstanceID, &existing.ToolName,
			&existing.Command, &existing.ChoiceKey, &existing.ChoiceLabel, &existing.UserID,
			&existing.Username, &existing.CreatedAt,
		)
		if err == nil {
			return existing, nil
		}
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO approval_receipts (session_id, host_id, server_key, pane, agent_session, instance_id, tool_name, command, choice_key, choice_label, user_id, username, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.SessionID, r.HostID, r.ServerKey, r.Pane, r.AgentSession, r.InstanceID,
		r.ToolName, r.Command, r.ChoiceKey, r.ChoiceLabel, r.UserID, r.Username, r.CreatedAt,
	)
	if err != nil {
		return ApprovalReceipt{}, err
	}
	id, err := res.LastInsertId()
	if err == nil {
		r.ID = id
	}
	return r, nil
}

// ListApprovalReceipts returns recent confirmed approval receipts for a
// conversation pane (matching session_id or shared server_key + pane, optionally
// filtered to a specific agent_session when both are known), oldest first so
// callers can render them chronologically.
func (s *Store) ListApprovalReceipts(ctx context.Context, sessionID, serverKey, pane, agentSession string, limit int) ([]ApprovalReceipt, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	var (
		q    string
		args []any
	)
	if strings.TrimSpace(serverKey) != "" {
		q = `SELECT id, session_id, host_id, server_key, pane, agent_session, instance_id, tool_name, command, choice_key, choice_label, user_id, username, created_at
			FROM approval_receipts
			WHERE pane = ? AND (session_id = ? OR server_key = ?)`
		args = append(args, pane, sessionID, serverKey)
	} else {
		q = `SELECT id, session_id, host_id, server_key, pane, agent_session, instance_id, tool_name, command, choice_key, choice_label, user_id, username, created_at
			FROM approval_receipts
			WHERE pane = ? AND session_id = ?`
		args = append(args, pane, sessionID)
	}
	if strings.TrimSpace(agentSession) != "" {
		q += ` AND (agent_session = '' OR agent_session = ?)`
		args = append(args, agentSession)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ApprovalReceipt, 0)
	for rows.Next() {
		var r ApprovalReceipt
		if err := rows.Scan(
			&r.ID, &r.SessionID, &r.HostID, &r.ServerKey, &r.Pane, &r.AgentSession,
			&r.InstanceID, &r.ToolName, &r.Command, &r.ChoiceKey, &r.ChoiceLabel,
			&r.UserID, &r.Username, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Reverse to chronological (oldest -> newest).
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}
