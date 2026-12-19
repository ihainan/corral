package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/devinhook"
)

const (
	DevinSubmitPending  = "pending"
	DevinSubmitAccepted = "accepted"
	DevinSubmitUnknown  = "unknown"
	DevinSubmitFailed   = "failed"

	DevinDeliveryDelivered = "delivered"
	DevinDeliveryFailed    = "failed"
	DevinDeliveryUnknown   = "unknown"

	DevinOutcomeCompleted     = "completed"
	DevinOutcomeFailed        = "failed"
	DevinOutcomeBackground    = "background"
	DevinOutcomeStateConflict = "state_conflict"
	DevinOutcomeInputMismatch = "input_mismatch"
	DevinOutcomeRejectedWeb   = "rejected_web"
	DevinOutcomeUnknown       = "unknown"

	ReceiptEvidenceDevinHook = "devin_hook"
)

// DevinApprovalSubmission records the web submission audit keyed strictly by
// unified approval instance (host_id, request_id) (P1-10, P1-12, Round 3 §15/§17).
type DevinApprovalSubmission struct {
	ID             int64  `json:"id"`
	SessionID      string `json:"session_id"`
	OwnerID        int64  `json:"owner_id"`
	HostID         int64  `json:"host_id"`
	Pane           string `json:"pane"`
	AgentSession   string `json:"agent_session"`
	PromptID       string `json:"prompt_id,omitempty"`
	RequestID      string `json:"request_id"`
	ToolUseID      string `json:"tool_use_id"`
	LaunchInstance string `json:"launch_instance,omitempty"`
	ToolName       string `json:"tool_name,omitempty"`
	ToolInputHash  string `json:"tool_input_hash,omitempty"`
	CommandSummary string `json:"command_summary,omitempty"`
	Behavior       string `json:"behavior"` // "allow" | "deny"
	SubmitState    string `json:"submit_state,omitempty"`
	DBPath         string `json:"db_path,omitempty"`
	Revision       int64  `json:"revision,omitempty"`
	UserID         int64  `json:"user_id,omitempty"`
	Username       string `json:"username,omitempty"`
	SubmittedAt    int64  `json:"submitted_at"`
}

// DevinApprovalDelivery records the independent post-stdout-close delivery
// confirmation from the Devin hook client (v4 二.4.2).
type DevinApprovalDelivery struct {
	HostID         int64  `json:"host_id"`
	RequestID      string `json:"request_id"`
	AgentSession   string `json:"agent_session,omitempty"`
	ToolUseID      string `json:"tool_use_id,omitempty"`
	LaunchInstance string `json:"launch_instance,omitempty"`
	Status         string `json:"status"` // "delivered" | "failed" | "unknown"
	ErrorDetail    string `json:"error_detail,omitempty"`
	DeliveredAt    int64  `json:"delivered_at"`
}

// DevinApprovalExecution records execution and/or rejection-adoption evidence
// keyed strictly by (host_id, request_id) so distinct approval attempts for the
// same native tool_use_id never cross-attribute (P1-12, P1-13).
type DevinApprovalExecution struct {
	HostID           int64  `json:"host_id"`
	RequestID        string `json:"request_id"`
	AgentSession     string `json:"agent_session,omitempty"`
	ToolUseID        string `json:"tool_use_id,omitempty"`
	Outcome          string `json:"outcome,omitempty"` // completed | failed | background | input_mismatch | rejected_web | unknown
	ExitCode         *int   `json:"exit_code,omitempty"`
	BackgroundID     string `json:"background_id,omitempty"`
	ToolCallState    string `json:"tool_call_state,omitempty"`
	RejectionAdopted bool   `json:"rejection_adopted,omitempty"`
	InputMismatch    bool   `json:"input_mismatch,omitempty"`
	UpdatedAt        int64  `json:"updated_at"`
}

// DevinApprovalRecord is the merged read view across the three separated tables
// for one approval instance (host_id, request_id).
type DevinApprovalRecord struct {
	Submission DevinApprovalSubmission
	Delivery   *DevinApprovalDelivery
	Execution  *DevinApprovalExecution
}

// ToApprovalReceipt synthesizes an ApprovalReceipt strictly obeying v5 §2 & §5
// and P2-09 (input_mismatch highest display priority + monotonic ReceiptVersion):
//   - input_mismatch: ALWAYS highest priority ("input_mismatch"), unattributed.
//   - delivery_failed / delivery_unknown: reported when stdout close failed or not yet confirmed.
//   - Web reject + RejectionAdopted=true -> "rejected_web" attributed to web actor.
//   - Web reject without RejectionAdopted -> "deny_delivered" (unattributed).
//   - Web allow -> "allow_delivered" + execution outcome, NEVER attributed to web operator.
func (r DevinApprovalRecord) ToApprovalReceipt() ApprovalReceipt {
	sub := r.Submission
	delivStatus := DevinDeliveryUnknown
	var latestTs int64 = sub.SubmittedAt
	if r.Delivery != nil {
		if r.Delivery.Status != "" {
			delivStatus = r.Delivery.Status
		}
		if r.Delivery.DeliveredAt > latestTs {
			latestTs = r.Delivery.DeliveredAt
		}
	}
	if r.Execution != nil && r.Execution.UpdatedAt > latestTs {
		latestTs = r.Execution.UpdatedAt
	}

	makeVersion := func(rank int64) int64 {
		// Round 3 §17: Use strictly monotonic DB revision (independent of host
		// clock skew) when persisted; fall back to rank+timestamp for in-memory structs.
		if sub.Revision > 0 {
			return sub.Revision
		}
		return rank*1_000_000_000_000 + latestTs
	}

	rec := ApprovalReceipt{
		ID:             sub.ID,
		SessionID:      sub.SessionID,
		OwnerID:        sub.OwnerID,
		HostID:         sub.HostID,
		Pane:           sub.Pane,
		AgentSession:   sub.AgentSession,
		InstanceID:     sub.RequestID,
		ToolName:       sub.ToolName,
		Command:        sub.CommandSummary,
		CreatedAt:      sub.SubmittedAt,
		EvidenceSource: ReceiptEvidenceDevinHook,
		ActorSource:    ReceiptActorUnknown,
	}

	// P2-09: input_mismatch warning has HIGHEST display priority regardless of
	// delivery_unknown / deny / allow branches.
	if r.Execution != nil && r.Execution.InputMismatch {
		rec.Verdict = DevinOutcomeInputMismatch
		rec.ChoiceKey = DevinOutcomeInputMismatch
		rec.ChoiceLabel = DevinOutcomeInputMismatch
		rec.ReceiptVersion = makeVersion(9)
		return rec
	}

	if delivStatus == DevinDeliveryFailed {
		rec.Verdict = "delivery_failed"
		rec.ChoiceLabel = "delivery_failed"
		rec.ReceiptVersion = makeVersion(2)
		return rec
	}
	if delivStatus != DevinDeliveryDelivered {
		rec.Verdict = "delivery_unknown"
		rec.ChoiceLabel = "delivery_unknown"
		rec.ReceiptVersion = makeVersion(1)
		return rec
	}

	if sub.Behavior == "deny" {
		if r.Execution != nil && r.Execution.RejectionAdopted {
			rec.Verdict = DevinOutcomeRejectedWeb
			rec.ChoiceLabel = DevinOutcomeRejectedWeb
			rec.ActorSource = ReceiptActorRPC
			rec.UserID = sub.UserID
			rec.Username = sub.Username
			rec.ReceiptVersion = makeVersion(5)
			return rec
		}
		rec.Verdict = "deny_delivered"
		rec.ChoiceLabel = "deny_delivered"
		rec.ReceiptVersion = makeVersion(3)
		return rec
	}

	// Web allow: NEVER attributed to web operator (v5 §2, task §3).
	rec.Verdict = "allow_delivered"
	rec.ChoiceLabel = "allow_delivered"
	rec.ReceiptVersion = makeVersion(3)
	if r.Execution != nil {
		switch r.Execution.Outcome {
		case DevinOutcomeBackground:
			rec.ChoiceKey = DevinOutcomeBackground
			rec.ChoiceLabel = "allow_delivered:background"
			rec.ReceiptVersion = makeVersion(5)
		case DevinOutcomeCompleted:
			rec.ChoiceKey = DevinOutcomeCompleted
			rec.ChoiceLabel = "allow_delivered:completed"
			rec.ReceiptVersion = makeVersion(5)
		case DevinOutcomeFailed:
			rec.ChoiceKey = DevinOutcomeFailed
			if r.Execution.ExitCode != nil {
				rec.ChoiceLabel = fmt.Sprintf("allow_delivered:failed:%d", *r.Execution.ExitCode)
			} else {
				rec.ChoiceLabel = "allow_delivered:failed"
			}
			rec.ReceiptVersion = makeVersion(5)
		case DevinOutcomeStateConflict, DevinOutcomeUnknown:
			rec.ChoiceKey = DevinOutcomeUnknown
			rec.ChoiceLabel = "allow_delivered:unknown"
			rec.ReceiptVersion = makeVersion(6)
		}
	}
	return rec
}

// HostDevinApprovalState stores per-host Devin approval toggle, hook state,
// detected Devin version, multi-hook flag, and circuit breaker state + generation.
type HostDevinApprovalState struct {
	OwnerID            int64  `json:"owner_id"`
	HostID             int64  `json:"host_id"`
	Enabled            bool   `json:"enabled"`
	HookInstalled      bool   `json:"hook_installed"`
	DevinVersion       string `json:"devin_version"`
	OtherHooksDetected bool   `json:"other_hooks_detected"`
	CircuitBroken      bool   `json:"circuit_broken"`
	CircuitReason      string `json:"circuit_reason"`
	CircuitAt          int64  `json:"circuit_at"`
	CircuitGen         int64  `json:"circuit_gen"`
	UpdatedAt          int64  `json:"updated_at"`
}

// DevinCapabilityOverride represents one persisted degrade-only capability disable entry.
type DevinCapabilityOverride struct {
	DevinVersion string `json:"devin_version"`
	Capability   string `json:"capability"`
	Disabled     bool   `json:"disabled"`
	Reason       string `json:"reason"`
	Source       string `json:"source"`
	UpdatedAt    int64  `json:"updated_at"`
}

// DevinLaunchBindingRecord persists a Corral-launched Devin binding across
// gateway restarts and in-memory cache evictions (P2-04).
type DevinLaunchBindingRecord struct {
	LaunchToken    string `json:"launch_token"`
	OwnerID        int64  `json:"owner_id"`
	HostID         int64  `json:"host_id"`
	Mode           string `json:"mode"`
	HerdrSocket    string `json:"herdr_socket,omitempty"`
	HerdrWorkspace string `json:"herdr_workspace,omitempty"`
	Pane           string `json:"pane,omitempty"`
	TmuxSocket     string `json:"tmux_socket,omitempty"`
	TmuxSessionID  string `json:"tmux_session_id,omitempty"`
	TmuxPane       string `json:"tmux_pane,omitempty"`
	WebSessionID   string `json:"web_session_id,omitempty"`
	DevinVersion   string `json:"devin_version,omitempty"`
	ConfigHash     string `json:"config_hash,omitempty"`
	ProcBound      bool   `json:"proc_bound,omitempty"`
	DevinPID       int    `json:"devin_pid,omitempty"`
	DevinStart     string `json:"devin_start,omitempty"`
	ACPPID         int    `json:"acp_pid,omitempty"`
	ACPStart       string `json:"acp_start,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

// RecordDevinSubmission records a web submission audit row keyed uniquely by
// (host_id, request_id). Distinct request_ids for the same native tool_use_id
// are stored as separate approval instances so actors/evidence never bleed (P1-12).
func (s *Store) RecordDevinSubmission(ctx context.Context, sub DevinApprovalSubmission) (DevinApprovalSubmission, bool, error) {
	if sub.SubmittedAt <= 0 {
		sub.SubmittedAt = time.Now().UnixMilli()
	}
	sub.SessionID = strings.TrimSpace(sub.SessionID)
	sub.Pane = strings.TrimSpace(sub.Pane)
	sub.AgentSession = strings.TrimSpace(sub.AgentSession)
	sub.RequestID = strings.TrimSpace(sub.RequestID)
	sub.ToolUseID = strings.TrimSpace(sub.ToolUseID)
	sub.Behavior = strings.TrimSpace(sub.Behavior)
	sub.SubmitState = strings.TrimSpace(sub.SubmitState)
	if sub.SubmitState == "" {
		sub.SubmitState = DevinSubmitAccepted
	}
	if sub.SessionID == "" || sub.HostID <= 0 || sub.AgentSession == "" || sub.RequestID == "" || sub.ToolUseID == "" {
		return DevinApprovalSubmission{}, false, fmt.Errorf("devin submission missing required fields")
	}
	if sub.Behavior != "allow" && sub.Behavior != "deny" {
		return DevinApprovalSubmission{}, false, fmt.Errorf("invalid devin submission behavior %q", sub.Behavior)
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO devin_approval_submissions
			(session_id, owner_id, host_id, pane, agent_session, prompt_id, request_id, tool_use_id,
			 launch_instance, tool_name, tool_input_hash, command_summary, behavior, submit_state, db_path, revision, user_id, username, submitted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)
	`, sub.SessionID, sub.OwnerID, sub.HostID, sub.Pane, sub.AgentSession, sub.PromptID,
		sub.RequestID, sub.ToolUseID, sub.LaunchInstance, sub.ToolName, sub.ToolInputHash,
		sub.CommandSummary, sub.Behavior, sub.SubmitState, strings.TrimSpace(sub.DBPath), sub.UserID, sub.Username, sub.SubmittedAt)
	if err != nil {
		return DevinApprovalSubmission{}, false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		existing, gerr := s.getDevinSubmissionByReq(ctx, sub.HostID, sub.RequestID)
		if gerr != nil {
			return DevinApprovalSubmission{}, false, gerr
		}
		return existing, false, nil
	}
	id, err := res.LastInsertId()
	if err != nil {
		return DevinApprovalSubmission{}, false, err
	}
	sub.ID = id
	sub.Revision = 1
	return sub, true, nil
}

// FinalizeDevinSubmission updates a pre-RPC pending submission to accepted,
// unknown (indeterminate RPC outcome), or failed, bumping revision monotonically (P1-10, Round 3 §8/§17).
func (s *Store) FinalizeDevinSubmission(ctx context.Context, hostID int64, requestID, state string) error {
	requestID = strings.TrimSpace(requestID)
	if hostID <= 0 || requestID == "" {
		return fmt.Errorf("host_id and request_id are required")
	}
	if state != DevinSubmitAccepted && state != DevinSubmitUnknown && state != DevinSubmitFailed && state != DevinSubmitPending {
		return fmt.Errorf("invalid submit_state %q", state)
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE devin_approval_submissions
		   SET submit_state = ?,
		       revision = revision + 1
		 WHERE host_id = ? AND request_id = ?
	`, state, hostID, requestID)
	return err
}

// DeletePendingDevinSubmission removes a pre-RPC pending draft when the RPC
// failed with a deterministic business error (already_resolved/not_found/invalid)
// and no delivery exists (P1-10, Round 3 §8).
func (s *Store) DeletePendingDevinSubmission(ctx context.Context, hostID int64, requestID string) error {
	requestID = strings.TrimSpace(requestID)
	if hostID <= 0 || requestID == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM devin_approval_submissions
		 WHERE host_id = ? AND request_id = ? AND submit_state = 'pending'
		   AND NOT EXISTS (
		       SELECT 1 FROM devin_approval_deliveries d
		        WHERE d.host_id = devin_approval_submissions.host_id
		          AND d.request_id = devin_approval_submissions.request_id
		   )
	`, hostID, requestID)
	return err
}

func (s *Store) getDevinSubmissionByReq(ctx context.Context, hostID int64, requestID string) (DevinApprovalSubmission, error) {
	var sub DevinApprovalSubmission
	err := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, owner_id, host_id, pane, agent_session, prompt_id, request_id, tool_use_id,
		       launch_instance, tool_name, tool_input_hash, command_summary, behavior, submit_state, db_path, revision, user_id, username, submitted_at
		  FROM devin_approval_submissions
		 WHERE host_id = ? AND request_id = ?
	`, hostID, requestID).Scan(
		&sub.ID, &sub.SessionID, &sub.OwnerID, &sub.HostID, &sub.Pane, &sub.AgentSession, &sub.PromptID,
		&sub.RequestID, &sub.ToolUseID, &sub.LaunchInstance, &sub.ToolName, &sub.ToolInputHash,
		&sub.CommandSummary, &sub.Behavior, &sub.SubmitState, &sub.DBPath, &sub.Revision, &sub.UserID, &sub.Username, &sub.SubmittedAt,
	)
	return sub, err
}

// RecordDevinDelivery atomically records or monotonically upgrades the hook
// delivery confirmation for (host_id, request_id) via SQL ON CONFLICT and
// bumps the approval instance's monotonic DB revision (P1-13, Round 3 §17).
// Precedence: delivered (3) > failed (2) > unknown (1).
func (s *Store) RecordDevinDelivery(ctx context.Context, d DevinApprovalDelivery) error {
	if d.DeliveredAt <= 0 {
		d.DeliveredAt = time.Now().UnixMilli()
	}
	d.RequestID = strings.TrimSpace(d.RequestID)
	d.Status = strings.TrimSpace(d.Status)
	if d.HostID <= 0 || d.RequestID == "" {
		return fmt.Errorf("devin delivery missing host_id or request_id")
	}
	if d.Status != DevinDeliveryDelivered && d.Status != DevinDeliveryFailed && d.Status != DevinDeliveryUnknown {
		return fmt.Errorf("invalid devin delivery status %q", d.Status)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO devin_approval_deliveries
			(host_id, request_id, agent_session, tool_use_id, launch_instance, status, error_detail, delivered_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(host_id, request_id) DO UPDATE SET
			agent_session = CASE WHEN devin_approval_deliveries.agent_session = '' THEN excluded.agent_session ELSE devin_approval_deliveries.agent_session END,
			tool_use_id = CASE WHEN devin_approval_deliveries.tool_use_id = '' THEN excluded.tool_use_id ELSE devin_approval_deliveries.tool_use_id END,
			launch_instance = CASE WHEN devin_approval_deliveries.launch_instance = '' THEN excluded.launch_instance ELSE devin_approval_deliveries.launch_instance END,
			status = CASE
				WHEN (CASE excluded.status WHEN 'delivered' THEN 3 WHEN 'failed' THEN 2 ELSE 1 END)
				   > (CASE devin_approval_deliveries.status WHEN 'delivered' THEN 3 WHEN 'failed' THEN 2 ELSE 1 END)
				THEN excluded.status
				ELSE devin_approval_deliveries.status
			END,
			error_detail = CASE
				WHEN (CASE excluded.status WHEN 'delivered' THEN 3 WHEN 'failed' THEN 2 ELSE 1 END)
				   > (CASE devin_approval_deliveries.status WHEN 'delivered' THEN 3 WHEN 'failed' THEN 2 ELSE 1 END)
				THEN excluded.error_detail
				WHEN excluded.status = devin_approval_deliveries.status AND excluded.delivered_at >= devin_approval_deliveries.delivered_at
				THEN excluded.error_detail
				ELSE devin_approval_deliveries.error_detail
			END,
			delivered_at = CASE
				WHEN (CASE excluded.status WHEN 'delivered' THEN 3 WHEN 'failed' THEN 2 ELSE 1 END)
				   > (CASE devin_approval_deliveries.status WHEN 'delivered' THEN 3 WHEN 'failed' THEN 2 ELSE 1 END)
				THEN excluded.delivered_at
				WHEN excluded.status = devin_approval_deliveries.status AND excluded.delivered_at >= devin_approval_deliveries.delivered_at
				THEN excluded.delivered_at
				ELSE devin_approval_deliveries.delivered_at
			END
	`, d.HostID, d.RequestID, d.AgentSession, d.ToolUseID, d.LaunchInstance, d.Status, d.ErrorDetail, d.DeliveredAt)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
		UPDATE devin_approval_submissions
		   SET revision = revision + 1
		 WHERE host_id = ? AND request_id = ?
	`, d.HostID, d.RequestID); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertDevinExecution atomically merges execution and/or rejection-adoption
// evidence for one approval instance (host_id, request_id) via SQL ON CONFLICT
// and bumps the instance's monotonic DB revision (P1-12, P1-13, Round 3 §10/§17):
//   - input_mismatch & rejection_adopted are monotonically preserved via MAX.
//   - Outcome precedence: input_mismatch (9) > state_conflict (7) >
//     background/completed/failed/rejected_web (5) > unknown (1) > ” (0).
//   - Only a winning event (higher rank OR same rank with updated_at >= existing)
//     replaces the grouped (outcome, exit_code, background_id, tool_call_state, updated_at).
//   - Losing low-rank events NEVER advance updated_at and NEVER graft mismatched tool_call_state.
//   - Same-rank input_mismatch events preserve MAX(updated_at) without timestamp regression.
func (s *Store) UpsertDevinExecution(ctx context.Context, e DevinApprovalExecution) error {
	if e.UpdatedAt <= 0 {
		e.UpdatedAt = time.Now().UnixMilli()
	}
	e.RequestID = strings.TrimSpace(e.RequestID)
	e.AgentSession = strings.TrimSpace(e.AgentSession)
	e.ToolUseID = strings.TrimSpace(e.ToolUseID)
	e.Outcome = strings.TrimSpace(e.Outcome)
	if e.HostID <= 0 || e.RequestID == "" {
		return fmt.Errorf("devin execution missing host_id or request_id")
	}
	if e.InputMismatch {
		e.Outcome = DevinOutcomeInputMismatch
	}

	var exitCode any
	if e.ExitCode != nil {
		exitCode = *e.ExitCode
	}
	rejInt := 0
	if e.RejectionAdopted {
		rejInt = 1
	}
	misInt := 0
	if e.InputMismatch {
		misInt = 1
	}

	const newRank = `(CASE excluded.outcome WHEN 'input_mismatch' THEN 9 WHEN 'state_conflict' THEN 7 WHEN 'background' THEN 5 WHEN 'completed' THEN 5 WHEN 'failed' THEN 5 WHEN 'rejected_web' THEN 5 WHEN 'unknown' THEN 1 ELSE 0 END)`
	const oldRank = `(CASE devin_approval_executions.outcome WHEN 'input_mismatch' THEN 9 WHEN 'state_conflict' THEN 7 WHEN 'background' THEN 5 WHEN 'completed' THEN 5 WHEN 'failed' THEN 5 WHEN 'rejected_web' THEN 5 WHEN 'unknown' THEN 1 ELSE 0 END)`
	const incomingWins = `(
		(excluded.input_mismatch = 1 AND (devin_approval_executions.input_mismatch = 0 OR excluded.updated_at >= devin_approval_executions.updated_at))
		OR (
			excluded.input_mismatch = 0
			AND devin_approval_executions.input_mismatch = 0
			AND excluded.outcome != ''
			AND (
				` + newRank + ` > ` + oldRank + `
				OR (` + newRank + ` = ` + oldRank + ` AND excluded.updated_at >= devin_approval_executions.updated_at)
			)
		)
	)`

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	q := `
		INSERT INTO devin_approval_executions
			(host_id, request_id, agent_session, tool_use_id, outcome, exit_code, background_id,
			 tool_call_state, rejection_adopted, input_mismatch, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(host_id, request_id) DO UPDATE SET
			agent_session = CASE WHEN devin_approval_executions.agent_session = '' THEN excluded.agent_session ELSE devin_approval_executions.agent_session END,
			tool_use_id = CASE WHEN devin_approval_executions.tool_use_id = '' THEN excluded.tool_use_id ELSE devin_approval_executions.tool_use_id END,
			rejection_adopted = MAX(devin_approval_executions.rejection_adopted, excluded.rejection_adopted),
			input_mismatch = MAX(devin_approval_executions.input_mismatch, excluded.input_mismatch),
			outcome = CASE WHEN ` + incomingWins + ` THEN excluded.outcome ELSE devin_approval_executions.outcome END,
			exit_code = CASE WHEN ` + incomingWins + ` THEN excluded.exit_code ELSE devin_approval_executions.exit_code END,
			background_id = CASE WHEN ` + incomingWins + ` THEN excluded.background_id ELSE devin_approval_executions.background_id END,
			tool_call_state = CASE
				WHEN ` + incomingWins + ` THEN CASE WHEN excluded.tool_call_state != '' THEN excluded.tool_call_state ELSE devin_approval_executions.tool_call_state END
				ELSE devin_approval_executions.tool_call_state
			END,
			updated_at = CASE
				WHEN ` + incomingWins + ` THEN excluded.updated_at
				WHEN excluded.input_mismatch = 1 AND devin_approval_executions.input_mismatch = 1 THEN MAX(devin_approval_executions.updated_at, excluded.updated_at)
				ELSE devin_approval_executions.updated_at
			END
	`
	if _, err = tx.ExecContext(ctx, q,
		e.HostID, e.RequestID, e.AgentSession, e.ToolUseID, e.Outcome, exitCode,
		e.BackgroundID, e.ToolCallState, rejInt, misInt, e.UpdatedAt); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
		UPDATE devin_approval_submissions
		   SET revision = revision + 1
		 WHERE host_id = ? AND request_id = ?
	`, e.HostID, e.RequestID); err != nil {
		return err
	}
	return tx.Commit()
}

// GetDevinApprovalRecord fetches the merged view strictly for one approval
// instance (host_id, request_id) (P1-12, P2-05).
func (s *Store) GetDevinApprovalRecord(ctx context.Context, hostID int64, requestID, agentSession, toolUseID string) (*DevinApprovalRecord, error) {
	requestID = strings.TrimSpace(requestID)
	if hostID <= 0 || requestID == "" {
		return nil, nil
	}
	sub, err := s.getDevinSubmissionByReq(ctx, hostID, requestID)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if agentSession != "" && sub.AgentSession != agentSession {
		return nil, nil
	}
	if toolUseID != "" && sub.ToolUseID != toolUseID {
		return nil, nil
	}
	if sub.SubmitState == DevinSubmitFailed {
		return nil, nil
	}

	rec := &DevinApprovalRecord{Submission: sub}

	var d DevinApprovalDelivery
	derr := s.db.QueryRowContext(ctx, `
		SELECT host_id, request_id, agent_session, tool_use_id, launch_instance, status, error_detail, delivered_at
		  FROM devin_approval_deliveries
		 WHERE host_id = ? AND request_id = ?
		   AND (agent_session = '' OR agent_session = ?)
		   AND (tool_use_id = '' OR tool_use_id = ?)
	`, hostID, sub.RequestID, sub.AgentSession, sub.ToolUseID).Scan(
		&d.HostID, &d.RequestID, &d.AgentSession, &d.ToolUseID, &d.LaunchInstance, &d.Status, &d.ErrorDetail, &d.DeliveredAt,
	)
	if derr == nil {
		rec.Delivery = &d
	} else if derr != sql.ErrNoRows {
		return nil, derr
	}

	var e DevinApprovalExecution
	var exitCode sql.NullInt64
	var rejInt, misInt int
	eerr := s.db.QueryRowContext(ctx, `
		SELECT host_id, request_id, agent_session, tool_use_id, outcome, exit_code, background_id,
		       tool_call_state, rejection_adopted, input_mismatch, updated_at
		  FROM devin_approval_executions
		 WHERE host_id = ? AND request_id = ?
		   AND (agent_session = '' OR agent_session = ?)
		   AND (tool_use_id = '' OR tool_use_id = ?)
	`, hostID, sub.RequestID, sub.AgentSession, sub.ToolUseID).Scan(
		&e.HostID, &e.RequestID, &e.AgentSession, &e.ToolUseID, &e.Outcome, &exitCode,
		&e.BackgroundID, &e.ToolCallState, &rejInt, &misInt, &e.UpdatedAt,
	)
	if eerr == nil {
		if exitCode.Valid {
			v := int(exitCode.Int64)
			e.ExitCode = &v
		}
		e.RejectionAdopted = rejInt != 0
		e.InputMismatch = misInt != 0
		rec.Execution = &e
	} else if eerr != sql.ErrNoRows {
		return nil, eerr
	}
	return rec, nil
}

// ListDevinApprovalReceipts returns synthesized ApprovalReceipts for a conversation
// strictly joining all three tables on unified (host_id, request_id) with
// identity cross-checks (P1-12, P2-05).
func (s *Store) ListDevinApprovalReceipts(ctx context.Context, sessionID, pane, agentSession string, limit int) ([]ApprovalReceipt, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	sessionID = strings.TrimSpace(sessionID)
	pane = strings.TrimSpace(pane)
	agentSession = strings.TrimSpace(agentSession)
	if sessionID == "" || pane == "" || agentSession == "" {
		return []ApprovalReceipt{}, nil
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT
			s.id, s.session_id, s.owner_id, s.host_id, s.pane, s.agent_session, s.prompt_id,
			s.request_id, s.tool_use_id, s.launch_instance, s.tool_name, s.tool_input_hash,
			s.command_summary, s.behavior, s.submit_state, s.db_path, s.revision, s.user_id, s.username, s.submitted_at,
			d.status, d.error_detail, d.delivered_at,
			e.outcome, e.exit_code, e.background_id, e.tool_call_state, e.rejection_adopted, e.input_mismatch, e.updated_at
		FROM devin_approval_submissions s
		LEFT JOIN devin_approval_deliveries d
			ON d.host_id = s.host_id AND d.request_id = s.request_id
			AND (d.agent_session = '' OR d.agent_session = s.agent_session)
			AND (d.tool_use_id = '' OR d.tool_use_id = s.tool_use_id)
		LEFT JOIN devin_approval_executions e
			ON e.host_id = s.host_id AND e.request_id = s.request_id
			AND (e.agent_session = '' OR e.agent_session = s.agent_session)
			AND (e.tool_use_id = '' OR e.tool_use_id = s.tool_use_id)
		WHERE s.session_id = ? AND s.pane = ? AND s.agent_session = ?
		  AND s.submit_state != 'failed'
		ORDER BY s.submitted_at DESC, s.id DESC
		LIMIT ?
	`, sessionID, pane, agentSession, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ApprovalReceipt
	for rows.Next() {
		var (
			sub                     DevinApprovalSubmission
			dStatus, dErr           sql.NullString
			dAt                     sql.NullInt64
			eOutcome, eBg, eTCState sql.NullString
			eExit, eRej, eMis, eAt  sql.NullInt64
		)
		if err := rows.Scan(
			&sub.ID, &sub.SessionID, &sub.OwnerID, &sub.HostID, &sub.Pane, &sub.AgentSession, &sub.PromptID,
			&sub.RequestID, &sub.ToolUseID, &sub.LaunchInstance, &sub.ToolName, &sub.ToolInputHash,
			&sub.CommandSummary, &sub.Behavior, &sub.SubmitState, &sub.DBPath, &sub.Revision, &sub.UserID, &sub.Username, &sub.SubmittedAt,
			&dStatus, &dErr, &dAt,
			&eOutcome, &eExit, &eBg, &eTCState, &eRej, &eMis, &eAt,
		); err != nil {
			return nil, err
		}
		// Only surface pending/unknown submissions once delivery or execution evidence arrives.
		if (sub.SubmitState == DevinSubmitPending || sub.SubmitState == DevinSubmitUnknown) && !dStatus.Valid && !eOutcome.Valid {
			continue
		}
		rec := DevinApprovalRecord{Submission: sub}
		if dStatus.Valid {
			rec.Delivery = &DevinApprovalDelivery{
				HostID:      sub.HostID,
				RequestID:   sub.RequestID,
				Status:      dStatus.String,
				ErrorDetail: dErr.String,
				DeliveredAt: dAt.Int64,
			}
		}
		if eOutcome.Valid || eRej.Valid || eMis.Valid {
			ex := &DevinApprovalExecution{
				HostID:           sub.HostID,
				RequestID:        sub.RequestID,
				AgentSession:     sub.AgentSession,
				ToolUseID:        sub.ToolUseID,
				Outcome:          eOutcome.String,
				BackgroundID:     eBg.String,
				ToolCallState:    eTCState.String,
				RejectionAdopted: eRej.Int64 != 0,
				InputMismatch:    eMis.Int64 != 0,
				UpdatedAt:        eAt.Int64,
			}
			if eExit.Valid {
				v := int(eExit.Int64)
				ex.ExitCode = &v
			}
			rec.Execution = ex
		}
		out = append(out, rec.ToApprovalReceipt())
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// GetHostDevinApprovalState returns the persisted Devin approval state for (owner_id, host_id).
func (s *Store) GetHostDevinApprovalState(ctx context.Context, ownerID, hostID int64) (HostDevinApprovalState, bool, error) {
	var st HostDevinApprovalState
	var en, hi, oh, cb int
	err := s.db.QueryRowContext(ctx, `
		SELECT owner_id, host_id, enabled, hook_installed, devin_version, other_hooks_detected,
		       circuit_broken, circuit_reason, circuit_at, circuit_gen, updated_at
		  FROM host_devin_approval_state
		 WHERE owner_id = ? AND host_id = ?
	`, ownerID, hostID).Scan(
		&st.OwnerID, &st.HostID, &en, &hi, &st.DevinVersion, &oh,
		&cb, &st.CircuitReason, &st.CircuitAt, &st.CircuitGen, &st.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return HostDevinApprovalState{OwnerID: ownerID, HostID: hostID}, false, nil
	}
	if err != nil {
		return HostDevinApprovalState{}, false, err
	}
	st.Enabled = en != 0
	st.HookInstalled = hi != 0
	st.OtherHooksDetected = oh != 0
	st.CircuitBroken = cb != 0
	return st, true, nil
}

// UpdateHostDevinProbeState updates ONLY live probe columns (hook_installed,
// devin_version, other_hooks_detected, updated_at). It NEVER touches enabled,
// circuit_broken, circuit_reason, circuit_at, or circuit_gen (P1-08), and it
// explicitly clears devin_version when empty so failed probes never reuse stale
// versions (P1-02).
func (s *Store) UpdateHostDevinProbeState(ctx context.Context, ownerID, hostID int64, devinVersion string, hookInstalled, otherHooks bool) error {
	now := time.Now().UnixMilli()
	hi, oh := 0, 0
	if hookInstalled {
		hi = 1
	}
	if otherHooks {
		oh = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO host_devin_approval_state
			(owner_id, host_id, enabled, hook_installed, devin_version, other_hooks_detected,
			 circuit_broken, circuit_reason, circuit_at, circuit_gen, updated_at)
		VALUES (?, ?, 0, ?, ?, ?, 0, '', 0, 0, ?)
		ON CONFLICT(owner_id, host_id) DO UPDATE SET
			hook_installed = excluded.hook_installed,
			devin_version = excluded.devin_version,
			other_hooks_detected = excluded.other_hooks_detected,
			updated_at = excluded.updated_at
	`, ownerID, hostID, hi, strings.TrimSpace(devinVersion), oh, now)
	return err
}

// SetHostDevinEnabled updates the user opt-in toggle and latest verified config
// columns without ever clobbering circuit_broken / circuit_gen (P1-08).
func (s *Store) SetHostDevinEnabled(ctx context.Context, ownerID, hostID int64, enabled, hookInstalled, otherHooks bool, devinVersion string) error {
	now := time.Now().UnixMilli()
	en, hi, oh := 0, 0, 0
	if enabled {
		en = 1
	}
	if hookInstalled {
		hi = 1
	}
	if otherHooks {
		oh = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO host_devin_approval_state
			(owner_id, host_id, enabled, hook_installed, devin_version, other_hooks_detected,
			 circuit_broken, circuit_reason, circuit_at, circuit_gen, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 0, '', 0, 0, ?)
		ON CONFLICT(owner_id, host_id) DO UPDATE SET
			enabled = excluded.enabled,
			hook_installed = excluded.hook_installed,
			devin_version = excluded.devin_version,
			other_hooks_detected = excluded.other_hooks_detected,
			updated_at = excluded.updated_at
	`, ownerID, hostID, en, hi, strings.TrimSpace(devinVersion), oh, now)
	return err
}

// UpsertHostDevinApprovalState inserts or updates a full host state row (used
// primarily in tests; production paths use column-specific helpers above).
func (s *Store) UpsertHostDevinApprovalState(ctx context.Context, st HostDevinApprovalState) error {
	if st.UpdatedAt <= 0 {
		st.UpdatedAt = time.Now().UnixMilli()
	}
	en, hi, oh, cb := 0, 0, 0, 0
	if st.Enabled {
		en = 1
	}
	if st.HookInstalled {
		hi = 1
	}
	if st.OtherHooksDetected {
		oh = 1
	}
	if st.CircuitBroken {
		cb = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO host_devin_approval_state
			(owner_id, host_id, enabled, hook_installed, devin_version, other_hooks_detected,
			 circuit_broken, circuit_reason, circuit_at, circuit_gen, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(owner_id, host_id) DO UPDATE SET
			enabled = excluded.enabled,
			hook_installed = excluded.hook_installed,
			devin_version = excluded.devin_version,
			other_hooks_detected = excluded.other_hooks_detected,
			circuit_broken = excluded.circuit_broken,
			circuit_reason = excluded.circuit_reason,
			circuit_at = excluded.circuit_at,
			circuit_gen = MAX(host_devin_approval_state.circuit_gen, excluded.circuit_gen),
			updated_at = excluded.updated_at
	`, st.OwnerID, st.HostID, en, hi, strings.TrimSpace(st.DevinVersion), oh, cb, st.CircuitReason, st.CircuitAt, st.CircuitGen, st.UpdatedAt)
	return err
}

// TripHostDevinCircuitBreaker atomically trips the host circuit breaker and
// increments circuit_gen so concurrent stale resets or GET refreshes cannot
// silently clear a newly tripped breaker (P1-08).
func (s *Store) TripHostDevinCircuitBreaker(ctx context.Context, ownerID, hostID int64, reason string) error {
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO host_devin_approval_state
			(owner_id, host_id, enabled, hook_installed, devin_version, other_hooks_detected,
			 circuit_broken, circuit_reason, circuit_at, circuit_gen, updated_at)
		VALUES (?, ?, 0, 0, '', 0, 1, ?, ?, 1, ?)
		ON CONFLICT(owner_id, host_id) DO UPDATE SET
			circuit_broken = 1,
			circuit_reason = excluded.circuit_reason,
			circuit_at = excluded.circuit_at,
			circuit_gen = host_devin_approval_state.circuit_gen + 1,
			updated_at = excluded.updated_at
	`, ownerID, hostID, strings.TrimSpace(reason), now, now)
	return err
}

// ResetHostDevinCircuitBreaker clears circuit_broken ONLY if expectedGen > 0,
// circuit_broken = 1, AND circuit_gen = expectedGen (Round 3 §6 / P1-08).
// Never performs an unconditional reset when expectedGen <= 0.
func (s *Store) ResetHostDevinCircuitBreaker(ctx context.Context, ownerID, hostID, expectedGen int64) (reset bool, currentGen int64, err error) {
	if expectedGen <= 0 {
		st, _, gerr := s.GetHostDevinApprovalState(ctx, ownerID, hostID)
		if gerr != nil {
			return false, 0, gerr
		}
		return false, st.CircuitGen, fmt.Errorf("positive expected_gen is required to reset circuit breaker")
	}
	now := time.Now().UnixMilli()
	res, err := s.db.ExecContext(ctx, `
		UPDATE host_devin_approval_state
		   SET circuit_broken = 0, circuit_reason = '', circuit_at = 0, updated_at = ?
		 WHERE owner_id = ? AND host_id = ? AND circuit_broken = 1 AND circuit_gen = ?
	`, now, ownerID, hostID, expectedGen)
	if err != nil {
		return false, 0, err
	}
	n, _ := res.RowsAffected()
	st, _, gerr := s.GetHostDevinApprovalState(ctx, ownerID, hostID)
	if gerr != nil {
		return n > 0, 0, gerr
	}
	return n > 0, st.CircuitGen, nil
}

// DisableDevinCapability persists a degrade-only capability disable entry for
// a whitelisted Devin CLI version (task §4, v4 二.9).
func (s *Store) DisableDevinCapability(ctx context.Context, devinVersion, capability, reason, source string) error {
	ver := strings.TrimSpace(devinVersion)
	capName := strings.TrimSpace(capability)
	if !devinhook.IsVersionWhitelisted(ver) {
		return fmt.Errorf("version %q is not in exact whitelist", ver)
	}
	if !devinhook.ValidCapability(capName) {
		return fmt.Errorf("unknown devin capability %q", capName)
	}
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO devin_capability_overrides (devin_version, capability, disabled, reason, source, updated_at)
		VALUES (?, ?, 1, ?, ?, ?)
		ON CONFLICT(devin_version, capability) DO UPDATE SET
			disabled = 1,
			reason = excluded.reason,
			source = excluded.source,
			updated_at = excluded.updated_at
	`, ver, capName, strings.TrimSpace(reason), strings.TrimSpace(source), now)
	return err
}

// ListDisabledDevinCapabilities returns the map of disabled capability names for devinVersion.
func (s *Store) ListDisabledDevinCapabilities(ctx context.Context, devinVersion string) (map[string]bool, error) {
	ver := strings.TrimSpace(devinVersion)
	if ver == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT capability
		  FROM devin_capability_overrides
		 WHERE devin_version = ? AND disabled = 1
	`, ver)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

// ListAllDevinCapabilityOverrides returns all persisted degrade overrides for admin inspection.
func (s *Store) ListAllDevinCapabilityOverrides(ctx context.Context) ([]DevinCapabilityOverride, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT devin_version, capability, disabled, reason, source, updated_at
		  FROM devin_capability_overrides
		 ORDER BY devin_version, capability
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DevinCapabilityOverride
	for rows.Next() {
		var o DevinCapabilityOverride
		var dis int
		if err := rows.Scan(&o.DevinVersion, &o.Capability, &dis, &o.Reason, &o.Source, &o.UpdatedAt); err != nil {
			return nil, err
		}
		o.Disabled = dis != 0
		out = append(out, o)
	}
	return out, rows.Err()
}

// ListEnabledHostDevinStates returns all host records that have Devin structured
// approval enabled (used when syncing policy / revoking cards after capability degradation).
func (s *Store) ListEnabledHostDevinStates(ctx context.Context) ([]HostDevinApprovalState, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT owner_id, host_id, enabled, hook_installed, devin_version, other_hooks_detected,
		       circuit_broken, circuit_reason, circuit_at, circuit_gen, updated_at
		  FROM host_devin_approval_state
		 WHERE enabled = 1
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HostDevinApprovalState
	for rows.Next() {
		var st HostDevinApprovalState
		var en, hi, oh, cb int
		if err := rows.Scan(
			&st.OwnerID, &st.HostID, &en, &hi, &st.DevinVersion, &oh,
			&cb, &st.CircuitReason, &st.CircuitAt, &st.CircuitGen, &st.UpdatedAt,
		); err != nil {
			return nil, err
		}
		st.Enabled = en != 0
		st.HookInstalled = hi != 0
		st.OtherHooksDetected = oh != 0
		st.CircuitBroken = cb != 0
		out = append(out, st)
	}
	return out, rows.Err()
}

// SaveDevinLaunchBinding persists a Corral-launched Devin binding (and optional
// pinned process identity) for recovery across gateway/corrald restarts (P2-04, Round 3 §3).
func (s *Store) SaveDevinLaunchBinding(ctx context.Context, b DevinLaunchBindingRecord) error {
	now := time.Now().UnixMilli()
	if b.CreatedAt <= 0 {
		b.CreatedAt = now
	}
	if b.UpdatedAt <= 0 {
		b.UpdatedAt = now
	}
	b.LaunchToken = strings.TrimSpace(b.LaunchToken)
	if b.LaunchToken == "" || b.OwnerID <= 0 || b.HostID <= 0 || b.Mode == "" {
		return fmt.Errorf("invalid devin launch binding")
	}
	pbInt := 0
	if b.ProcBound {
		pbInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO devin_launch_bindings
			(launch_token, owner_id, host_id, mode, herdr_socket, herdr_workspace, pane,
			 tmux_socket, tmux_session_id, tmux_pane, web_session_id, devin_version, config_hash,
			 proc_bound, devin_pid, devin_start, acp_pid, acp_start, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(launch_token) DO UPDATE SET
			mode = excluded.mode,
			herdr_socket = excluded.herdr_socket,
			herdr_workspace = excluded.herdr_workspace,
			pane = excluded.pane,
			tmux_socket = excluded.tmux_socket,
			tmux_session_id = excluded.tmux_session_id,
			tmux_pane = excluded.tmux_pane,
			web_session_id = excluded.web_session_id,
			devin_version = CASE WHEN excluded.devin_version != '' THEN excluded.devin_version ELSE devin_launch_bindings.devin_version END,
			config_hash = CASE WHEN excluded.config_hash != '' THEN excluded.config_hash ELSE devin_launch_bindings.config_hash END,
			proc_bound = CASE WHEN excluded.proc_bound = 1 THEN 1 ELSE devin_launch_bindings.proc_bound END,
			devin_pid = CASE WHEN excluded.proc_bound = 1 THEN excluded.devin_pid ELSE devin_launch_bindings.devin_pid END,
			devin_start = CASE WHEN excluded.proc_bound = 1 THEN excluded.devin_start ELSE devin_launch_bindings.devin_start END,
			acp_pid = CASE WHEN excluded.proc_bound = 1 THEN excluded.acp_pid ELSE devin_launch_bindings.acp_pid END,
			acp_start = CASE WHEN excluded.proc_bound = 1 THEN excluded.acp_start ELSE devin_launch_bindings.acp_start END,
			updated_at = excluded.updated_at
	`, b.LaunchToken, b.OwnerID, b.HostID, b.Mode, b.HerdrSocket, b.HerdrWorkspace, b.Pane,
		b.TmuxSocket, b.TmuxSessionID, b.TmuxPane, b.WebSessionID, b.DevinVersion, b.ConfigHash,
		pbInt, b.DevinPID, strings.TrimSpace(b.DevinStart), b.ACPPID, strings.TrimSpace(b.ACPStart),
		b.CreatedAt, b.UpdatedAt)
	return err
}

// UpdateDevinLaunchBindingProc persists the pinned (DevinPID, DevinStart, ACPPID, ACPStart)
// identity once corrald locks onto the newly launched Devin process (Round 3 §3).
func (s *Store) UpdateDevinLaunchBindingProc(ctx context.Context, launchToken string, devinPID int, devinStart string, acpPID int, acpStart string) error {
	tok := strings.TrimSpace(launchToken)
	if tok == "" || devinPID <= 0 || strings.TrimSpace(devinStart) == "" || acpPID <= 0 || strings.TrimSpace(acpStart) == "" {
		return nil
	}
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `
		UPDATE devin_launch_bindings
		   SET proc_bound = 1,
		       devin_pid = ?,
		       devin_start = ?,
		       acp_pid = ?,
		       acp_start = ?,
		       updated_at = ?
		 WHERE launch_token = ?
	`, devinPID, strings.TrimSpace(devinStart), acpPID, strings.TrimSpace(acpStart), now, tok)
	return err
}

// TouchDevinLaunchBinding refreshes updated_at for a live Devin launch binding
// so sessions running >24 hours are not pruned (Round 3 §13).
func (s *Store) TouchDevinLaunchBinding(ctx context.Context, launchToken string) error {
	tok := strings.TrimSpace(launchToken)
	if tok == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE devin_launch_bindings SET updated_at = ? WHERE launch_token = ?
	`, time.Now().UnixMilli(), tok)
	return err
}

// GetDevinLaunchBinding recovers a persisted launch binding by token (P2-04).
func (s *Store) GetDevinLaunchBinding(ctx context.Context, launchToken string) (*DevinLaunchBindingRecord, error) {
	tok := strings.TrimSpace(launchToken)
	if tok == "" {
		return nil, nil
	}
	var b DevinLaunchBindingRecord
	var pbInt int
	err := s.db.QueryRowContext(ctx, `
		SELECT launch_token, owner_id, host_id, mode, herdr_socket, herdr_workspace, pane,
		       tmux_socket, tmux_session_id, tmux_pane, web_session_id, devin_version, config_hash,
		       proc_bound, devin_pid, devin_start, acp_pid, acp_start, created_at, updated_at
		  FROM devin_launch_bindings
		 WHERE launch_token = ?
	`, tok).Scan(
		&b.LaunchToken, &b.OwnerID, &b.HostID, &b.Mode, &b.HerdrSocket, &b.HerdrWorkspace, &b.Pane,
		&b.TmuxSocket, &b.TmuxSessionID, &b.TmuxPane, &b.WebSessionID, &b.DevinVersion, &b.ConfigHash,
		&pbInt, &b.DevinPID, &b.DevinStart, &b.ACPPID, &b.ACPStart, &b.CreatedAt, &b.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b.ProcBound = pbInt != 0
	return &b, nil
}

// DeleteDevinLaunchBinding removes a launch binding when launch fails or ends (P1-05).
func (s *Store) DeleteDevinLaunchBinding(ctx context.Context, launchToken string) error {
	tok := strings.TrimSpace(launchToken)
	if tok == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM devin_launch_bindings WHERE launch_token = ?`, tok)
	return err
}

// ListDevinLaunchBindingsForHost lists persisted bindings for (owner_id, host_id)
// without a small 128-row cap so long-running hosts recover all active sessions
// across corrald reconnects (P2-04, Round 3 §13).
func (s *Store) ListDevinLaunchBindingsForHost(ctx context.Context, ownerID, hostID int64, maxAge time.Duration) ([]DevinLaunchBindingRecord, error) {
	if maxAge <= 0 {
		maxAge = 7 * 24 * time.Hour
	}
	cutoff := time.Now().Add(-maxAge).UnixMilli()
	rows, err := s.db.QueryContext(ctx, `
		SELECT launch_token, owner_id, host_id, mode, herdr_socket, herdr_workspace, pane,
		       tmux_socket, tmux_session_id, tmux_pane, web_session_id, devin_version, config_hash,
		       proc_bound, devin_pid, devin_start, acp_pid, acp_start, created_at, updated_at
		  FROM devin_launch_bindings
		 WHERE owner_id = ? AND host_id = ? AND updated_at >= ?
		 ORDER BY updated_at DESC
		 LIMIT 4096
	`, ownerID, hostID, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DevinLaunchBindingRecord
	for rows.Next() {
		var b DevinLaunchBindingRecord
		var pbInt int
		if err := rows.Scan(
			&b.LaunchToken, &b.OwnerID, &b.HostID, &b.Mode, &b.HerdrSocket, &b.HerdrWorkspace, &b.Pane,
			&b.TmuxSocket, &b.TmuxSessionID, &b.TmuxPane, &b.WebSessionID, &b.DevinVersion, &b.ConfigHash,
			&pbInt, &b.DevinPID, &b.DevinStart, &b.ACPPID, &b.ACPStart, &b.CreatedAt, &b.UpdatedAt,
		); err != nil {
			return nil, err
		}
		b.ProcBound = pbInt != 0
		out = append(out, b)
	}
	return out, rows.Err()
}

// ListInFlightDevinSubmissionsForHost returns recent web-allowed submissions
// that have not yet recorded a PostToolUse execution outcome so corrald can
// re-hydrate its managed decision index after a daemon restart (Round 3 §11).
func (s *Store) ListInFlightDevinSubmissionsForHost(ctx context.Context, ownerID, hostID int64, sinceMs int64, limit int) ([]DevinApprovalSubmission, error) {
	if limit <= 0 || limit > 2048 {
		limit = 512
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, s.session_id, s.owner_id, s.host_id, s.pane, s.agent_session, s.prompt_id,
		       s.request_id, s.tool_use_id, s.launch_instance, s.tool_name, s.tool_input_hash,
		       s.command_summary, s.behavior, s.submit_state, s.db_path, s.revision, s.user_id, s.username, s.submitted_at
		  FROM devin_approval_submissions s
		  LEFT JOIN devin_approval_executions e
		    ON e.host_id = s.host_id AND e.request_id = s.request_id
		 WHERE s.owner_id = ? AND s.host_id = ?
		   AND s.behavior = 'allow'
		   AND s.submit_state IN ('accepted', 'unknown')
		   AND s.submitted_at >= ?
		   AND s.tool_input_hash != ''
		   AND (e.outcome IS NULL OR e.outcome = '')
		 ORDER BY s.submitted_at DESC
		 LIMIT ?
	`, ownerID, hostID, sinceMs, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DevinApprovalSubmission
	for rows.Next() {
		var sub DevinApprovalSubmission
		if err := rows.Scan(
			&sub.ID, &sub.SessionID, &sub.OwnerID, &sub.HostID, &sub.Pane, &sub.AgentSession, &sub.PromptID,
			&sub.RequestID, &sub.ToolUseID, &sub.LaunchInstance, &sub.ToolName, &sub.ToolInputHash,
			&sub.CommandSummary, &sub.Behavior, &sub.SubmitState, &sub.DBPath, &sub.Revision, &sub.UserID, &sub.Username, &sub.SubmittedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

// PruneDevinApprovals removes old Devin approval lifecycle rows and stale launch
// bindings older than maxAge (P3-03, Round 3 §13: retains active pinned bindings up to 7d).
func (s *Store) PruneDevinApprovals(ctx context.Context, now time.Time, maxAge time.Duration) error {
	if maxAge <= 0 {
		maxAge = 14 * 24 * time.Hour
	}
	cutoff := now.Add(-maxAge).UnixMilli()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM devin_approval_submissions WHERE submitted_at < ?`, cutoff); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM devin_approval_deliveries WHERE delivered_at < ?`, cutoff); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM devin_approval_executions WHERE updated_at < ?`, cutoff); err != nil {
		return err
	}
	bindingCutoff := now.Add(-7 * 24 * time.Hour).UnixMilli()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM devin_launch_bindings WHERE updated_at < ?`, bindingCutoff); err != nil {
		return err
	}
	return nil
}
