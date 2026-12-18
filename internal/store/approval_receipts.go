package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

const (
	ReceiptEvidenceLegacy    = "legacy"
	ReceiptEvidenceLogResult = "log_result"
	ReceiptEvidenceRPC       = "rpc"

	ReceiptVerdictAllowed  = "allowed"
	ReceiptVerdictDenied   = "denied"
	ReceiptVerdictAnswered = "answered"

	ReceiptActorRPC      = "rpc"
	ReceiptActorWebKey   = "web_key"
	ReceiptActorExternal = "external"
	ReceiptActorUnknown  = "unknown"
)

// ApprovalReceipt records one server-verified approval card decision scoped
// strictly to a single Corral session + pane + agent_session so it stays
// visible across page refreshes and syncs to authorized viewers of that same
// session.
type ApprovalReceipt struct {
	ID             int64  `json:"id"`
	SessionID      string `json:"session_id"`
	OwnerID        int64  `json:"owner_id,omitempty"`
	HostID         int64  `json:"host_id,omitempty"`
	Pane           string `json:"pane,omitempty"`
	AgentSession   string `json:"agent_session,omitempty"`
	InstanceID     string `json:"instance_id,omitempty"`
	ToolName       string `json:"tool_name,omitempty"`
	Command        string `json:"command,omitempty"`
	ChoiceKey      string `json:"choice_key,omitempty"`
	ChoiceLabel    string `json:"choice_label"`
	UserID         int64  `json:"user_id,omitempty"`
	Username       string `json:"username"`
	CreatedAt      int64  `json:"created_at"` // unix ms
	EvidenceSource string `json:"evidence_source,omitempty"`
	Verdict        string `json:"verdict,omitempty"`
	ActorSource    string `json:"actor_source,omitempty"`
	ReceiptVersion int64  `json:"receipt_version,omitempty"`
}

func validReceiptEvidenceSource(src string) bool {
	return src == ReceiptEvidenceLogResult || src == ReceiptEvidenceRPC
}

func validReceiptVerdict(v string) bool {
	switch v {
	case ReceiptVerdictAllowed, ReceiptVerdictDenied, ReceiptVerdictAnswered:
		return true
	default:
		return false
	}
}

func validReceiptActorSource(src string) bool {
	switch src {
	case ReceiptActorRPC, ReceiptActorWebKey, ReceiptActorExternal, ReceiptActorUnknown:
		return true
	default:
		return false
	}
}

// CreateApprovalReceipt atomically inserts a server-verified approval receipt.
// InstanceID is preserved verbatim (never trimmed or truncated). Requires
// non-empty session_id, agent_session, instance_id, and a valid v2
// evidence_source ('log_result' or 'rpc'). When the same
// (session_id, pane, agent_session, instance_id) already exists, the partial
// UNIQUE index prevents duplicates: inserted is false and the existing row is
// returned without overwriting it.
func (s *Store) CreateApprovalReceipt(ctx context.Context, r ApprovalReceipt) (ApprovalReceipt, bool, error) {
	if r.CreatedAt <= 0 {
		r.CreatedAt = s.now().UnixMilli()
	}
	r.SessionID = strings.TrimSpace(r.SessionID)
	r.Pane = strings.TrimSpace(r.Pane)
	r.AgentSession = strings.TrimSpace(r.AgentSession)
	// Preserve r.InstanceID verbatim: do not TrimSpace or truncate.
	if r.SessionID == "" || r.Pane == "" || r.AgentSession == "" || r.InstanceID == "" {
		return ApprovalReceipt{}, false, fmt.Errorf("approval receipt requires non-empty session_id, pane, agent_session, and instance_id")
	}
	if !validReceiptEvidenceSource(r.EvidenceSource) {
		return ApprovalReceipt{}, false, fmt.Errorf("approval receipt requires valid evidence_source (log_result or rpc), got %q", r.EvidenceSource)
	}
	if r.Verdict != "" && !validReceiptVerdict(r.Verdict) {
		return ApprovalReceipt{}, false, fmt.Errorf("approval receipt has invalid verdict %q", r.Verdict)
	}
	if r.ActorSource != "" && !validReceiptActorSource(r.ActorSource) {
		return ApprovalReceipt{}, false, fmt.Errorf("approval receipt has invalid actor_source %q", r.ActorSource)
	}
	if r.ActorSource == ReceiptActorExternal || r.ActorSource == ReceiptActorUnknown {
		r.UserID = 0
		r.Username = ""
	}

	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO approval_receipts (
			session_id, owner_id, host_id, pane, agent_session, instance_id,
			tool_name, command, choice_key, choice_label, user_id, username, created_at,
			evidence_source, verdict, actor_source
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.SessionID, r.OwnerID, r.HostID, r.Pane, r.AgentSession, r.InstanceID,
		r.ToolName, r.Command, r.ChoiceKey, r.ChoiceLabel, r.UserID, r.Username, r.CreatedAt,
		r.EvidenceSource, r.Verdict, r.ActorSource,
	)
	if err != nil {
		return ApprovalReceipt{}, false, err
	}
	n, _ := res.RowsAffected()
	if n == 1 {
		if id, err := res.LastInsertId(); err == nil {
			r.ID = id
		}
		return r, true, nil
	}
	var existing ApprovalReceipt
	err = s.db.QueryRowContext(ctx,
		`SELECT id, session_id, owner_id, host_id, pane, agent_session, instance_id,
		        tool_name, command, choice_key, choice_label, user_id, username, created_at,
		        evidence_source, verdict, actor_source
		 FROM approval_receipts
		 WHERE session_id = ? AND pane = ? AND agent_session = ? AND instance_id = ?
		   AND evidence_source IN ('log_result', 'rpc')
		 LIMIT 1`,
		r.SessionID, r.Pane, r.AgentSession, r.InstanceID,
	).Scan(
		&existing.ID, &existing.SessionID, &existing.OwnerID, &existing.HostID,
		&existing.Pane, &existing.AgentSession, &existing.InstanceID, &existing.ToolName,
		&existing.Command, &existing.ChoiceKey, &existing.ChoiceLabel, &existing.UserID,
		&existing.Username, &existing.CreatedAt,
		&existing.EvidenceSource, &existing.Verdict, &existing.ActorSource,
	)
	if err == nil {
		return existing, false, nil
	}
	if err != sql.ErrNoRows {
		return ApprovalReceipt{}, false, err
	}
	return r, false, nil
}

// ListApprovalReceipts returns recent confirmed v2 approval receipts strictly
// for a single Corral session + pane + non-empty agent_session, ordered
// chronologically (oldest first). Legacy rows (evidence_source='legacy') and
// queries with empty agent_session always return an empty slice.
func (s *Store) ListApprovalReceipts(ctx context.Context, sessionID, pane, agentSession string, limit int) ([]ApprovalReceipt, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	as := strings.TrimSpace(agentSession)
	if strings.TrimSpace(sessionID) == "" || as == "" {
		return make([]ApprovalReceipt, 0), nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, session_id, owner_id, host_id, pane, agent_session, instance_id,
		        tool_name, command, choice_key, choice_label, user_id, username, created_at,
		        evidence_source, verdict, actor_source
		 FROM approval_receipts
		 WHERE session_id = ? AND pane = ? AND agent_session = ?
		   AND instance_id != ''
		   AND evidence_source IN ('log_result', 'rpc')
		 ORDER BY created_at DESC, id DESC LIMIT ?`,
		strings.TrimSpace(sessionID), strings.TrimSpace(pane), as, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ApprovalReceipt, 0)
	for rows.Next() {
		var r ApprovalReceipt
		if err := rows.Scan(
			&r.ID, &r.SessionID, &r.OwnerID, &r.HostID, &r.Pane, &r.AgentSession,
			&r.InstanceID, &r.ToolName, &r.Command, &r.ChoiceKey, &r.ChoiceLabel,
			&r.UserID, &r.Username, &r.CreatedAt,
			&r.EvidenceSource, &r.Verdict, &r.ActorSource,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// PruneApprovalReceipts deletes receipts older than maxAge relative to now.
func (s *Store) PruneApprovalReceipts(ctx context.Context, now time.Time, maxAge time.Duration) (int64, error) {
	if maxAge <= 0 {
		return 0, nil
	}
	cutoff := now.Add(-maxAge).UnixMilli()
	res, err := s.db.ExecContext(ctx, `DELETE FROM approval_receipts WHERE created_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// DeleteApprovalReceiptsBySession removes all approval receipts belonging to
// a Corral session when that session is closed/deleted.
func (s *Store) DeleteApprovalReceiptsBySession(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM approval_receipts WHERE session_id = ?`, sessionID)
	return err
}
