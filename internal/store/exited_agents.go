package store

import (
	"context"
	"database/sql"
	"strings"
)

// ExitedAgent is a persisted exited-agent record keyed by (OwnerID, HostID, InstanceID).
type ExitedAgent struct {
	OwnerID        int64
	HostID         int64
	InstanceID     string
	Backend        string // "herdr" | "tmux"
	ServerKey      string
	MuxSession     string
	SessionID      string // tmux $N or herdr session name
	PaneID         string
	StablePaneID   string
	LaunchSeq      int
	WorkspaceID    string
	WorkspaceLabel string
	WorkspaceNum   int
	PaneIndex      *int // nil if unset (stored as -1)
	Agent          string
	Name           string
	Title          string
	ThreadTitle    string
	Cwd            string
	AgentSession   string
	TerminalID     string
	ExitCode       *int
	ExitSignal     string
	ExitReason     string
	ExitAbnormal   bool
	FailKind       string
	Confidence     int
	Source         string
	Seq            int64
	Round          int64
	Seen           bool
	SeenAt         int64
	ExitedAt       int64
	ExpiresAt      int64
	UpdatedAt      int64
}

// UpsertExitedAgent inserts or updates one exited-agent record.
func (s *Store) UpsertExitedAgent(ctx context.Context, r ExitedAgent) error {
	var exitCode any
	if r.ExitCode != nil {
		exitCode = *r.ExitCode
	}
	paneIdx := -1
	if r.PaneIndex != nil && *r.PaneIndex >= 0 {
		paneIdx = *r.PaneIndex
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO exited_agents (
		   owner_id, host_id, instance_id, backend, server_key, mux_session, session_id,
		   pane_id, stable_pane_id, launch_seq, workspace_id, workspace_label, workspace_num, pane_index,
		   agent, name, title, thread_title, cwd, agent_session, terminal_id,
		   exit_code, exit_signal, exit_reason, exit_abnormal, fail_kind,
		   confidence, source, seq, round, seen, seen_at, exited_at, expires_at, updated_at
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(owner_id, host_id, instance_id) DO UPDATE SET
		   backend = excluded.backend,
		   server_key = excluded.server_key,
		   mux_session = excluded.mux_session,
		   session_id = excluded.session_id,
		   pane_id = excluded.pane_id,
		   stable_pane_id = excluded.stable_pane_id,
		   launch_seq = CASE WHEN excluded.launch_seq > exited_agents.launch_seq THEN excluded.launch_seq ELSE exited_agents.launch_seq END,
		   workspace_id = excluded.workspace_id,
		   workspace_label = excluded.workspace_label,
		   workspace_num = excluded.workspace_num,
		   pane_index = excluded.pane_index,
		   agent = excluded.agent,
		   name = excluded.name,
		   title = excluded.title,
		   thread_title = excluded.thread_title,
		   cwd = excluded.cwd,
		   agent_session = excluded.agent_session,
		   terminal_id = excluded.terminal_id,
		   exit_code = excluded.exit_code,
		   exit_signal = excluded.exit_signal,
		   exit_reason = excluded.exit_reason,
		   exit_abnormal = excluded.exit_abnormal,
		   fail_kind = excluded.fail_kind,
		   confidence = excluded.confidence,
		   source = excluded.source,
		   seq = excluded.seq,
		   round = excluded.round,
		   seen = excluded.seen,
		   seen_at = excluded.seen_at,
		   exited_at = excluded.exited_at,
		   expires_at = excluded.expires_at,
		   updated_at = excluded.updated_at
		 WHERE excluded.seq > exited_agents.seq
		    OR (excluded.seq = exited_agents.seq AND excluded.confidence > exited_agents.confidence)
		    OR (excluded.seq = exited_agents.seq AND excluded.confidence = exited_agents.confidence AND excluded.round >= exited_agents.round)`,
		r.OwnerID, r.HostID, r.InstanceID, r.Backend, r.ServerKey, r.MuxSession, r.SessionID,
		r.PaneID, r.StablePaneID, r.LaunchSeq, r.WorkspaceID, r.WorkspaceLabel, r.WorkspaceNum, paneIdx,
		r.Agent, r.Name, r.Title, r.ThreadTitle, r.Cwd, r.AgentSession, r.TerminalID,
		exitCode, r.ExitSignal, r.ExitReason, boolToInt(r.ExitAbnormal), r.FailKind,
		r.Confidence, r.Source, r.Seq, r.Round, boolToInt(r.Seen), r.SeenAt, r.ExitedAt, r.ExpiresAt, r.UpdatedAt,
	)
	return err
}

// ListExitedAgents returns all non-expired exited-agent records for ownerID,
// pruning expired entries for that owner first.
func (s *Store) ListExitedAgents(ctx context.Context, ownerID int64, nowMs int64) ([]ExitedAgent, error) {
	if nowMs > 0 {
		_, _ = s.db.ExecContext(ctx,
			`DELETE FROM exited_agents WHERE owner_id = ? AND expires_at > 0 AND expires_at <= ?`,
			ownerID, nowMs,
		)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT owner_id, host_id, instance_id, backend, server_key, mux_session, session_id,
		        pane_id, stable_pane_id, launch_seq, workspace_id, workspace_label, workspace_num, pane_index,
		        agent, name, title, thread_title, cwd, agent_session, terminal_id,
		        exit_code, exit_signal, exit_reason, exit_abnormal, fail_kind,
		        confidence, source, seq, round, seen, seen_at, exited_at, expires_at, updated_at
		 FROM exited_agents
		 WHERE owner_id = ? AND (expires_at = 0 OR expires_at > ?)
		 ORDER BY exited_at DESC, instance_id ASC`,
		ownerID, nowMs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExitedAgent
	for rows.Next() {
		var r ExitedAgent
		var paneIdx int
		var exitCode sql.NullInt64
		var abnormalInt, seenInt int
		if err := rows.Scan(
			&r.OwnerID, &r.HostID, &r.InstanceID, &r.Backend, &r.ServerKey, &r.MuxSession, &r.SessionID,
			&r.PaneID, &r.StablePaneID, &r.LaunchSeq, &r.WorkspaceID, &r.WorkspaceLabel, &r.WorkspaceNum, &paneIdx,
			&r.Agent, &r.Name, &r.Title, &r.ThreadTitle, &r.Cwd, &r.AgentSession, &r.TerminalID,
			&exitCode, &r.ExitSignal, &r.ExitReason, &abnormalInt, &r.FailKind,
			&r.Confidence, &r.Source, &r.Seq, &r.Round, &seenInt, &r.SeenAt, &r.ExitedAt, &r.ExpiresAt, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if paneIdx >= 0 {
			v := paneIdx
			r.PaneIndex = &v
		}
		if exitCode.Valid {
			v := int(exitCode.Int64)
			r.ExitCode = &v
		}
		r.ExitAbnormal = abnormalInt != 0
		r.Seen = seenInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkExitedAgentSeen marks a persisted exited-agent record as seen only when round matches.
func (s *Store) MarkExitedAgentSeen(ctx context.Context, ownerID, hostID int64, instanceID string, round, seenAtMs, expiresAtMs, updatedAtMs int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE exited_agents
		 SET seen = 1, seen_at = ?, expires_at = ?, updated_at = ?
		 WHERE owner_id = ? AND host_id = ? AND instance_id = ? AND round = ? AND seen = 0`,
		seenAtMs, expiresAtMs, updatedAtMs, ownerID, hostID, instanceID, round,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// MarkExitedAgentUnread marks a persisted exited-agent record as unread and
// advances its round monotonically so delayed /seen requests for the prior round
// cannot undo the user's unread action. When expectedRound > 0, the update only
// applies if the persisted round still matches expectedRound.
func (s *Store) MarkExitedAgentUnread(ctx context.Context, ownerID, hostID int64, instanceID string, expectedRound, nextRound, expiresAtMs, updatedAtMs int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE exited_agents
		 SET seen = 0, seen_at = 0,
		     round = CASE WHEN round < ? THEN ? ELSE round + 1 END,
		     expires_at = ?, updated_at = ?
		 WHERE owner_id = ? AND host_id = ? AND instance_id = ?
		   AND (? <= 0 OR round = ?)`,
		nextRound, nextRound, expiresAtMs, updatedAtMs, ownerID, hostID, instanceID, expectedRound, expectedRound,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// DeleteExitedAgents removes specific instance records for (ownerID, hostID).
func (s *Store) DeleteExitedAgents(ctx context.Context, ownerID, hostID int64, instanceIDs []string) error {
	if len(instanceIDs) == 0 {
		return nil
	}
	placeholders := strings.Repeat("?,", len(instanceIDs))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, 0, len(instanceIDs)+2)
	args = append(args, ownerID, hostID)
	for _, id := range instanceIDs {
		args = append(args, id)
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM exited_agents WHERE owner_id = ? AND host_id = ? AND instance_id IN (`+placeholders+`)`,
		args...,
	)
	return err
}

// PruneExitedAgents deletes all expired exited-agent records across all owners.
func (s *Store) PruneExitedAgents(ctx context.Context, nowMs int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM exited_agents WHERE expires_at > 0 AND expires_at <= ?`, nowMs)
	return err
}
