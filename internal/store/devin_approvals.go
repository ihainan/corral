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
	DevinDeliveryDelivered = "delivered"
	DevinDeliveryFailed    = "failed"
	DevinDeliveryUnknown   = "unknown"

	DevinOutcomeCompleted     = "completed"
	DevinOutcomeFailed        = "failed"
	DevinOutcomeBackground    = "background"
	DevinOutcomeInputMismatch = "input_mismatch"
	DevinOutcomeRejectedWeb   = "rejected_web"
	DevinOutcomeUnknown       = "unknown"

	ReceiptEvidenceDevinHook = "devin_hook"
)

// DevinApprovalSubmission records the web submission audit and maps Corral's
// request_id, Devin's native tool_use_id, and the hashed launch instance.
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

// DevinApprovalExecution records PostToolUse execution outcomes and read-only
// sessions.db rejection adoption evidence (v5 §2, §5).
type DevinApprovalExecution struct {
	HostID           int64  `json:"host_id"`
	AgentSession     string `json:"agent_session"`
	ToolUseID        string `json:"tool_use_id"`
	RequestID        string `json:"request_id,omitempty"`
	Outcome          string `json:"outcome,omitempty"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	BackgroundID     string `json:"background_id,omitempty"`
	ToolCallState    string `json:"tool_call_state,omitempty"`
	RejectionAdopted bool   `json:"rejection_adopted,omitempty"`
	InputMismatch    bool   `json:"input_mismatch,omitempty"`
	UpdatedAt        int64  `json:"updated_at"`
}

// DevinApprovalRecord is the reconciled lifecycle view across submission,
// delivery confirmation, and execution/adoption evidence for one Devin call.
type DevinApprovalRecord struct {
	Submission DevinApprovalSubmission `json:"submission"`
	Delivery   *DevinApprovalDelivery  `json:"delivery,omitempty"`
	Execution  *DevinApprovalExecution `json:"execution,omitempty"`
}

// ToApprovalReceipt derives the conservative user-facing receipt view strictly
// adhering to v5 §2 and §5:
//   - Reject + delivered + rejection_adopted -> "rejected_web" (attributed to web actor)
//   - Reject + delivered (no adoption record) -> "deny_delivered" (unattributed)
//   - Allow + delivered -> "allow_delivered" + execution outcome (NEVER attributed to web actor)
//   - Delivery failed -> "delivery_failed"
//   - Delivery missing/unknown -> "delivery_unknown" (RPC success alone never creates a delivered receipt)
func (r DevinApprovalRecord) ToApprovalReceipt() ApprovalReceipt {
	sub := r.Submission
	delivStatus := DevinDeliveryUnknown
	if r.Delivery != nil && r.Delivery.Status != "" {
		delivStatus = r.Delivery.Status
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

	if delivStatus == DevinDeliveryFailed {
		rec.Verdict = "delivery_failed"
		rec.ChoiceLabel = "delivery_failed"
		return rec
	}
	if delivStatus != DevinDeliveryDelivered {
		rec.Verdict = "delivery_unknown"
		rec.ChoiceLabel = "delivery_unknown"
		return rec
	}

	if sub.Behavior == "deny" {
		if r.Execution != nil && r.Execution.RejectionAdopted {
			rec.Verdict = "rejected_web"
			rec.ChoiceLabel = "rejected_web"
			rec.ActorSource = ReceiptActorRPC
			rec.UserID = sub.UserID
			rec.Username = sub.Username
			return rec
		}
		rec.Verdict = "deny_delivered"
		rec.ChoiceLabel = "deny_delivered"
		return rec
	}

	// Web allow (v5 §2): NEVER attribute authorization to web operator.
	rec.Verdict = "allow_delivered"
	rec.ChoiceLabel = "allow_delivered"
	if r.Execution != nil {
		switch {
		case r.Execution.InputMismatch || r.Execution.Outcome == DevinOutcomeInputMismatch:
			rec.ChoiceKey = DevinOutcomeInputMismatch
			rec.ChoiceLabel = "input_mismatch"
		case r.Execution.Outcome == DevinOutcomeBackground || r.Execution.BackgroundID != "":
			rec.ChoiceKey = DevinOutcomeBackground
			rec.ChoiceLabel = "allow_delivered:background"
		case r.Execution.Outcome == DevinOutcomeCompleted:
			rec.ChoiceKey = DevinOutcomeCompleted
			rec.ChoiceLabel = "allow_delivered:completed"
		case r.Execution.Outcome == DevinOutcomeFailed:
			rec.ChoiceKey = DevinOutcomeFailed
			if r.Execution.ExitCode != nil {
				rec.ChoiceLabel = fmt.Sprintf("allow_delivered:failed:%d", *r.Execution.ExitCode)
			} else {
				rec.ChoiceLabel = "allow_delivered:failed"
			}
		case r.Execution.Outcome == DevinOutcomeUnknown:
			rec.ChoiceKey = DevinOutcomeUnknown
			rec.ChoiceLabel = "allow_delivered:unknown"
		}
	}
	return rec
}

// HostDevinApprovalState persists per-host Devin structured approval toggle,
// detected CLI version, multi-hook status, and circuit-breaker state.
type HostDevinApprovalState struct {
	OwnerID            int64  `json:"owner_id"`
	HostID             int64  `json:"host_id"`
	Enabled            bool   `json:"enabled"`
	HookInstalled      bool   `json:"hook_installed"`
	DevinVersion       string `json:"devin_version,omitempty"`
	OtherHooksDetected bool   `json:"other_hooks_detected"`
	CircuitBroken      bool   `json:"circuit_broken"`
	CircuitReason      string `json:"circuit_reason,omitempty"`
	CircuitAt          int64  `json:"circuit_at,omitempty"`
	UpdatedAt          int64  `json:"updated_at"`
}

// DevinCapabilityOverride represents one persisted degradation override for a
// specific Devin version + capability item (degrade-only, never auto-opens).
type DevinCapabilityOverride struct {
	DevinVersion string `json:"devin_version"`
	Capability   string `json:"capability"`
	Disabled     bool   `json:"disabled"`
	Reason       string `json:"reason,omitempty"`
	Source       string `json:"source,omitempty"`
	UpdatedAt    int64  `json:"updated_at"`
}

// RecordDevinSubmission idempotently records a Devin web approval submission.
func (s *Store) RecordDevinSubmission(ctx context.Context, sub DevinApprovalSubmission) (DevinApprovalSubmission, bool, error) {
	sub.SessionID = strings.TrimSpace(sub.SessionID)
	sub.Pane = strings.TrimSpace(sub.Pane)
	sub.AgentSession = strings.TrimSpace(sub.AgentSession)
	sub.RequestID = strings.TrimSpace(sub.RequestID)
	sub.ToolUseID = strings.TrimSpace(sub.ToolUseID)
	sub.Behavior = strings.TrimSpace(sub.Behavior)
	if sub.SessionID == "" || sub.HostID <= 0 || sub.AgentSession == "" || sub.RequestID == "" || sub.ToolUseID == "" {
		return DevinApprovalSubmission{}, false, fmt.Errorf("devin submission requires session_id, host_id, agent_session, request_id, and tool_use_id")
	}
	if sub.Behavior != "allow" && sub.Behavior != "deny" {
		return DevinApprovalSubmission{}, false, fmt.Errorf("invalid devin submission behavior %q", sub.Behavior)
	}
	if sub.SubmittedAt <= 0 {
		sub.SubmittedAt = s.now().UnixMilli()
	}

	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO devin_approval_submissions (
			session_id, owner_id, host_id, pane, agent_session, prompt_id,
			request_id, tool_use_id, launch_instance, tool_name, tool_input_hash,
			command_summary, behavior, user_id, username, submitted_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sub.SessionID, sub.OwnerID, sub.HostID, sub.Pane, sub.AgentSession, sub.PromptID,
		sub.RequestID, sub.ToolUseID, sub.LaunchInstance, sub.ToolName, sub.ToolInputHash,
		sub.CommandSummary, sub.Behavior, sub.UserID, sub.Username, sub.SubmittedAt,
	)
	if err != nil {
		return DevinApprovalSubmission{}, false, err
	}
	n, _ := res.RowsAffected()
	if n == 1 {
		if id, err := res.LastInsertId(); err == nil {
			sub.ID = id
		}
		return sub, true, nil
	}
	existing, err := s.getDevinSubmission(ctx, sub.HostID, sub.RequestID, sub.AgentSession, sub.ToolUseID)
	if err != nil {
		return sub, false, err
	}
	return existing, false, nil
}

func (s *Store) getDevinSubmission(ctx context.Context, hostID int64, requestID, agentSession, toolUseID string) (DevinApprovalSubmission, error) {
	var sub DevinApprovalSubmission
	var err error
	if requestID != "" {
		err = s.db.QueryRowContext(ctx,
			`SELECT id, session_id, owner_id, host_id, pane, agent_session, prompt_id,
			        request_id, tool_use_id, launch_instance, tool_name, tool_input_hash,
			        command_summary, behavior, user_id, username, submitted_at
			 FROM devin_approval_submissions
			 WHERE host_id = ? AND request_id = ? LIMIT 1`,
			hostID, requestID,
		).Scan(
			&sub.ID, &sub.SessionID, &sub.OwnerID, &sub.HostID, &sub.Pane, &sub.AgentSession, &sub.PromptID,
			&sub.RequestID, &sub.ToolUseID, &sub.LaunchInstance, &sub.ToolName, &sub.ToolInputHash,
			&sub.CommandSummary, &sub.Behavior, &sub.UserID, &sub.Username, &sub.SubmittedAt,
		)
	} else {
		err = s.db.QueryRowContext(ctx,
			`SELECT id, session_id, owner_id, host_id, pane, agent_session, prompt_id,
			        request_id, tool_use_id, launch_instance, tool_name, tool_input_hash,
			        command_summary, behavior, user_id, username, submitted_at
			 FROM devin_approval_submissions
			 WHERE host_id = ? AND agent_session = ? AND tool_use_id = ? LIMIT 1`,
			hostID, agentSession, toolUseID,
		).Scan(
			&sub.ID, &sub.SessionID, &sub.OwnerID, &sub.HostID, &sub.Pane, &sub.AgentSession, &sub.PromptID,
			&sub.RequestID, &sub.ToolUseID, &sub.LaunchInstance, &sub.ToolName, &sub.ToolInputHash,
			&sub.CommandSummary, &sub.Behavior, &sub.UserID, &sub.Username, &sub.SubmittedAt,
		)
	}
	return sub, err
}

func deliveryStatusRank(status string) int {
	switch status {
	case DevinDeliveryFailed:
		return 3
	case DevinDeliveryDelivered:
		return 2
	case DevinDeliveryUnknown:
		return 1
	default:
		return 0
	}
}

// RecordDevinDelivery persists or upgrades the delivery confirmation status for
// (host_id, request_id). Safe for out-of-order, duplicate, and late arrivals.
func (s *Store) RecordDevinDelivery(ctx context.Context, d DevinApprovalDelivery) error {
	d.RequestID = strings.TrimSpace(d.RequestID)
	d.AgentSession = strings.TrimSpace(d.AgentSession)
	d.ToolUseID = strings.TrimSpace(d.ToolUseID)
	d.Status = strings.TrimSpace(d.Status)
	if d.HostID <= 0 || d.RequestID == "" {
		return fmt.Errorf("devin delivery requires host_id and request_id")
	}
	if deliveryStatusRank(d.Status) == 0 {
		return fmt.Errorf("invalid devin delivery status %q", d.Status)
	}
	if d.DeliveredAt <= 0 {
		d.DeliveredAt = s.now().UnixMilli()
	}

	var curStatus string
	err := s.db.QueryRowContext(ctx,
		`SELECT status FROM devin_approval_deliveries WHERE host_id = ? AND request_id = ?`,
		d.HostID, d.RequestID,
	).Scan(&curStatus)
	if err == sql.ErrNoRows {
		_, err = s.db.ExecContext(ctx,
			`INSERT INTO devin_approval_deliveries (
				host_id, request_id, agent_session, tool_use_id, launch_instance,
				status, error_detail, delivered_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			d.HostID, d.RequestID, d.AgentSession, d.ToolUseID, d.LaunchInstance,
			d.Status, d.ErrorDetail, d.DeliveredAt,
		)
		return err
	}
	if err != nil {
		return err
	}
	// Never downgrade a definitive delivered/failed status with a weaker/stale event.
	if deliveryStatusRank(d.Status) < deliveryStatusRank(curStatus) {
		return nil
	}
	_, err = s.db.ExecContext(ctx,
		`UPDATE devin_approval_deliveries
		 SET agent_session = CASE WHEN ? != '' THEN ? ELSE agent_session END,
		     tool_use_id   = CASE WHEN ? != '' THEN ? ELSE tool_use_id END,
		     launch_instance = CASE WHEN ? != '' THEN ? ELSE launch_instance END,
		     status = ?,
		     error_detail = CASE WHEN ? != '' THEN ? ELSE error_detail END,
		     delivered_at = CASE WHEN ? > delivered_at THEN ? ELSE delivered_at END
		 WHERE host_id = ? AND request_id = ?`,
		d.AgentSession, d.AgentSession,
		d.ToolUseID, d.ToolUseID,
		d.LaunchInstance, d.LaunchInstance,
		d.Status,
		d.ErrorDetail, d.ErrorDetail,
		d.DeliveredAt, d.DeliveredAt,
		d.HostID, d.RequestID,
	)
	return err
}

func outcomePrecedence(outcome string) int {
	switch outcome {
	case DevinOutcomeInputMismatch:
		return 5
	case DevinOutcomeRejectedWeb:
		return 4
	case DevinOutcomeBackground, DevinOutcomeCompleted, DevinOutcomeFailed:
		return 3
	case DevinOutcomeUnknown:
		return 1
	default:
		return 0
	}
}

// UpsertDevinExecution stores or monotonically merges execution/adoption evidence
// for (host_id, agent_session, tool_use_id). Handles duplicate, out-of-order,
// and late updates without losing prior stronger evidence.
func (s *Store) UpsertDevinExecution(ctx context.Context, e DevinApprovalExecution) error {
	e.AgentSession = strings.TrimSpace(e.AgentSession)
	e.ToolUseID = strings.TrimSpace(e.ToolUseID)
	e.RequestID = strings.TrimSpace(e.RequestID)
	e.Outcome = strings.TrimSpace(e.Outcome)
	if e.HostID <= 0 || e.AgentSession == "" || e.ToolUseID == "" {
		return fmt.Errorf("devin execution requires host_id, agent_session, and tool_use_id")
	}
	if e.UpdatedAt <= 0 {
		e.UpdatedAt = s.now().UnixMilli()
	}
	if e.InputMismatch {
		e.Outcome = DevinOutcomeInputMismatch
	} else if e.RejectionAdopted && e.Outcome == "" {
		e.Outcome = DevinOutcomeRejectedWeb
	}

	var (
		curReqID    string
		curOutcome  string
		curExit     sql.NullInt64
		curBg       string
		curState    string
		curRej      int
		curMismatch int
		curUpdated  int64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT request_id, outcome, exit_code, background_id, tool_call_state,
		        rejection_adopted, input_mismatch, updated_at
		 FROM devin_approval_executions
		 WHERE host_id = ? AND agent_session = ? AND tool_use_id = ?`,
		e.HostID, e.AgentSession, e.ToolUseID,
	).Scan(&curReqID, &curOutcome, &curExit, &curBg, &curState, &curRej, &curMismatch, &curUpdated)

	var exitParam any
	if e.ExitCode != nil {
		exitParam = *e.ExitCode
	}
	rejInt := 0
	if e.RejectionAdopted {
		rejInt = 1
	}
	misInt := 0
	if e.InputMismatch {
		misInt = 1
	}

	if err == sql.ErrNoRows {
		_, err = s.db.ExecContext(ctx,
			`INSERT INTO devin_approval_executions (
				host_id, agent_session, tool_use_id, request_id, outcome,
				exit_code, background_id, tool_call_state, rejection_adopted,
				input_mismatch, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			e.HostID, e.AgentSession, e.ToolUseID, e.RequestID, e.Outcome,
			exitParam, e.BackgroundID, e.ToolCallState, rejInt, misInt, e.UpdatedAt,
		)
		return err
	}
	if err != nil {
		return err
	}

	// Merge monotonically so sticky safety flags and stronger outcomes are never lost.
	mergedReqID := curReqID
	if mergedReqID == "" {
		mergedReqID = e.RequestID
	}
	mergedMismatch := curMismatch == 1 || e.InputMismatch
	mergedRej := curRej == 1 || e.RejectionAdopted
	mergedBg := curBg
	if mergedBg == "" {
		mergedBg = e.BackgroundID
	}
	mergedState := curState
	if e.ToolCallState != "" {
		mergedState = e.ToolCallState
	}
	var mergedExit any
	if e.ExitCode != nil {
		mergedExit = *e.ExitCode
	} else if curExit.Valid {
		mergedExit = curExit.Int64
	}
	mergedOutcome := curOutcome
	if mergedMismatch {
		mergedOutcome = DevinOutcomeInputMismatch
	} else if mergedRej {
		mergedOutcome = DevinOutcomeRejectedWeb
	} else if outcomePrecedence(e.Outcome) >= outcomePrecedence(curOutcome) && e.Outcome != "" {
		mergedOutcome = e.Outcome
	}
	mergedUpdated := curUpdated
	if e.UpdatedAt > mergedUpdated {
		mergedUpdated = e.UpdatedAt
	}
	mRejInt := 0
	if mergedRej {
		mRejInt = 1
	}
	mMisInt := 0
	if mergedMismatch {
		mMisInt = 1
	}

	_, err = s.db.ExecContext(ctx,
		`UPDATE devin_approval_executions
		 SET request_id = ?, outcome = ?, exit_code = ?, background_id = ?,
		     tool_call_state = ?, rejection_adopted = ?, input_mismatch = ?, updated_at = ?
		 WHERE host_id = ? AND agent_session = ? AND tool_use_id = ?`,
		mergedReqID, mergedOutcome, mergedExit, mergedBg,
		mergedState, mRejInt, mMisInt, mergedUpdated,
		e.HostID, e.AgentSession, e.ToolUseID,
	)
	return err
}

// GetDevinApprovalRecord fetches the joined submission + delivery + execution
// record by (hostID, requestID) or (hostID, agentSession, toolUseID).
func (s *Store) GetDevinApprovalRecord(ctx context.Context, hostID int64, requestID, agentSession, toolUseID string) (*DevinApprovalRecord, error) {
	sub, err := s.getDevinSubmission(ctx, hostID, strings.TrimSpace(requestID), strings.TrimSpace(agentSession), strings.TrimSpace(toolUseID))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec := &DevinApprovalRecord{Submission: sub}

	var d DevinApprovalDelivery
	err = s.db.QueryRowContext(ctx,
		`SELECT host_id, request_id, agent_session, tool_use_id, launch_instance, status, error_detail, delivered_at
		 FROM devin_approval_deliveries
		 WHERE host_id = ? AND request_id = ? LIMIT 1`,
		sub.HostID, sub.RequestID,
	).Scan(&d.HostID, &d.RequestID, &d.AgentSession, &d.ToolUseID, &d.LaunchInstance, &d.Status, &d.ErrorDetail, &d.DeliveredAt)
	if err == nil {
		rec.Delivery = &d
	} else if err != sql.ErrNoRows {
		return nil, err
	}

	var (
		ex     DevinApprovalExecution
		exExit sql.NullInt64
		exRej  int
		exMis  int
	)
	err = s.db.QueryRowContext(ctx,
		`SELECT host_id, agent_session, tool_use_id, request_id, outcome, exit_code,
		        background_id, tool_call_state, rejection_adopted, input_mismatch, updated_at
		 FROM devin_approval_executions
		 WHERE host_id = ? AND agent_session = ? AND tool_use_id = ? LIMIT 1`,
		sub.HostID, sub.AgentSession, sub.ToolUseID,
	).Scan(&ex.HostID, &ex.AgentSession, &ex.ToolUseID, &ex.RequestID, &ex.Outcome, &exExit,
		&ex.BackgroundID, &ex.ToolCallState, &exRej, &exMis, &ex.UpdatedAt)
	if err == nil {
		if exExit.Valid {
			v := int(exExit.Int64)
			ex.ExitCode = &v
		}
		ex.RejectionAdopted = exRej == 1
		ex.InputMismatch = exMis == 1
		rec.Execution = &ex
	} else if err != sql.ErrNoRows {
		return nil, err
	}

	return rec, nil
}

// ListDevinApprovalReceipts returns recent reconciled Devin approval receipts
// for (sessionID, pane, agentSession) ordered chronologically (oldest first).
func (s *Store) ListDevinApprovalReceipts(ctx context.Context, sessionID, pane, agentSession string, limit int) ([]ApprovalReceipt, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	sid := strings.TrimSpace(sessionID)
	as := strings.TrimSpace(agentSession)
	if sid == "" || as == "" {
		return make([]ApprovalReceipt, 0), nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT s.id, s.session_id, s.owner_id, s.host_id, s.pane, s.agent_session, s.prompt_id,
		        s.request_id, s.tool_use_id, s.launch_instance, s.tool_name, s.tool_input_hash,
		        s.command_summary, s.behavior, s.user_id, s.username, s.submitted_at,
		        COALESCE(d.status, ''), COALESCE(d.error_detail, ''), COALESCE(d.delivered_at, 0),
		        COALESCE(e.outcome, ''), e.exit_code, COALESCE(e.background_id, ''),
		        COALESCE(e.tool_call_state, ''), COALESCE(e.rejection_adopted, 0),
		        COALESCE(e.input_mismatch, 0), COALESCE(e.updated_at, 0)
		 FROM devin_approval_submissions s
		 LEFT JOIN devin_approval_deliveries d
		   ON d.host_id = s.host_id AND d.request_id = s.request_id
		 LEFT JOIN devin_approval_executions e
		   ON e.host_id = s.host_id AND e.agent_session = s.agent_session AND e.tool_use_id = s.tool_use_id
		 WHERE s.session_id = ? AND s.pane = ? AND s.agent_session = ?
		 ORDER BY s.submitted_at DESC, s.id DESC LIMIT ?`,
		sid, strings.TrimSpace(pane), as, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ApprovalReceipt, 0)
	for rows.Next() {
		var (
			rec      DevinApprovalRecord
			dStatus  string
			dErr     string
			dAt      int64
			eOutcome string
			eExit    sql.NullInt64
			eBg      string
			eState   string
			eRej     int
			eMis     int
			eUpdated int64
		)
		if err := rows.Scan(
			&rec.Submission.ID, &rec.Submission.SessionID, &rec.Submission.OwnerID, &rec.Submission.HostID,
			&rec.Submission.Pane, &rec.Submission.AgentSession, &rec.Submission.PromptID,
			&rec.Submission.RequestID, &rec.Submission.ToolUseID, &rec.Submission.LaunchInstance,
			&rec.Submission.ToolName, &rec.Submission.ToolInputHash, &rec.Submission.CommandSummary,
			&rec.Submission.Behavior, &rec.Submission.UserID, &rec.Submission.Username, &rec.Submission.SubmittedAt,
			&dStatus, &dErr, &dAt,
			&eOutcome, &eExit, &eBg, &eState, &eRej, &eMis, &eUpdated,
		); err != nil {
			return nil, err
		}
		if dStatus != "" {
			rec.Delivery = &DevinApprovalDelivery{
				HostID:      rec.Submission.HostID,
				RequestID:   rec.Submission.RequestID,
				Status:      dStatus,
				ErrorDetail: dErr,
				DeliveredAt: dAt,
			}
		}
		if eOutcome != "" || eExit.Valid || eBg != "" || eRej == 1 || eMis == 1 {
			ex := &DevinApprovalExecution{
				HostID:           rec.Submission.HostID,
				AgentSession:     rec.Submission.AgentSession,
				ToolUseID:        rec.Submission.ToolUseID,
				RequestID:        rec.Submission.RequestID,
				Outcome:          eOutcome,
				BackgroundID:     eBg,
				ToolCallState:    eState,
				RejectionAdopted: eRej == 1,
				InputMismatch:    eMis == 1,
				UpdatedAt:        eUpdated,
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

// GetHostDevinApprovalState returns the persisted Devin approval state for (ownerID, hostID).
func (s *Store) GetHostDevinApprovalState(ctx context.Context, ownerID, hostID int64) (HostDevinApprovalState, bool, error) {
	var (
		st         HostDevinApprovalState
		en, inst   int
		other, brk int
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT owner_id, host_id, enabled, hook_installed, devin_version,
		        other_hooks_detected, circuit_broken, circuit_reason, circuit_at, updated_at
		 FROM host_devin_approval_state
		 WHERE owner_id = ? AND host_id = ?`,
		ownerID, hostID,
	).Scan(&st.OwnerID, &st.HostID, &en, &inst, &st.DevinVersion,
		&other, &brk, &st.CircuitReason, &st.CircuitAt, &st.UpdatedAt)
	if err == sql.ErrNoRows {
		return HostDevinApprovalState{OwnerID: ownerID, HostID: hostID}, false, nil
	}
	if err != nil {
		return HostDevinApprovalState{}, false, err
	}
	st.Enabled = en == 1
	st.HookInstalled = inst == 1
	st.OtherHooksDetected = other == 1
	st.CircuitBroken = brk == 1
	return st, true, nil
}

// UpsertHostDevinApprovalState persists host-level Devin approval configuration & status.
func (s *Store) UpsertHostDevinApprovalState(ctx context.Context, st HostDevinApprovalState) error {
	if st.OwnerID <= 0 || st.HostID <= 0 {
		return fmt.Errorf("owner_id and host_id required")
	}
	if st.UpdatedAt <= 0 {
		st.UpdatedAt = s.now().UnixMilli()
	}
	b2i := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO host_devin_approval_state (
			owner_id, host_id, enabled, hook_installed, devin_version,
			other_hooks_detected, circuit_broken, circuit_reason, circuit_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(owner_id, host_id) DO UPDATE SET
			enabled = excluded.enabled,
			hook_installed = excluded.hook_installed,
			devin_version = CASE WHEN excluded.devin_version != '' THEN excluded.devin_version ELSE host_devin_approval_state.devin_version END,
			other_hooks_detected = excluded.other_hooks_detected,
			circuit_broken = excluded.circuit_broken,
			circuit_reason = excluded.circuit_reason,
			circuit_at = excluded.circuit_at,
			updated_at = excluded.updated_at`,
		st.OwnerID, st.HostID, b2i(st.Enabled), b2i(st.HookInstalled), strings.TrimSpace(st.DevinVersion),
		b2i(st.OtherHooksDetected), b2i(st.CircuitBroken), strings.TrimSpace(st.CircuitReason), st.CircuitAt, st.UpdatedAt,
	)
	return err
}

// TripHostDevinCircuitBreaker marks (ownerID, hostID) circuit-broken so Devin web approval halts immediately.
func (s *Store) TripHostDevinCircuitBreaker(ctx context.Context, ownerID, hostID int64, reason string) error {
	now := s.now().UnixMilli()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO host_devin_approval_state (
			owner_id, host_id, enabled, hook_installed, devin_version,
			other_hooks_detected, circuit_broken, circuit_reason, circuit_at, updated_at
		) VALUES (?, ?, 0, 0, '', 0, 1, ?, ?, ?)
		ON CONFLICT(owner_id, host_id) DO UPDATE SET
			circuit_broken = 1,
			circuit_reason = excluded.circuit_reason,
			circuit_at = excluded.circuit_at,
			updated_at = excluded.updated_at`,
		ownerID, hostID, strings.TrimSpace(reason), now, now,
	)
	return err
}

// DisableDevinCapability persists a degrade-only capability disable entry for
// (devinVersion, capability). It can ONLY disable capabilities — never open an
// unwhitelisted version or auto-enable a capability.
func (s *Store) DisableDevinCapability(ctx context.Context, devinVersion, capability, reason, source string) error {
	ver := strings.TrimSpace(devinVersion)
	capName := strings.TrimSpace(capability)
	if ver == "" || !devinhook.ValidCapability(capName) {
		return fmt.Errorf("invalid devin version %q or capability %q", ver, capName)
	}
	now := s.now().UnixMilli()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO devin_capability_overrides (devin_version, capability, disabled, reason, source, updated_at)
		 VALUES (?, ?, 1, ?, ?, ?)
		 ON CONFLICT(devin_version, capability) DO UPDATE SET
		     disabled = 1,
		     reason = excluded.reason,
		     source = excluded.source,
		     updated_at = excluded.updated_at`,
		ver, capName, strings.TrimSpace(reason), strings.TrimSpace(source), now,
	)
	return err
}

// ListDisabledDevinCapabilities returns the set of capabilities disabled for devinVersion.
func (s *Store) ListDisabledDevinCapabilities(ctx context.Context, devinVersion string) (map[string]bool, error) {
	ver := strings.TrimSpace(devinVersion)
	if ver == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT capability FROM devin_capability_overrides WHERE devin_version = ? AND disabled = 1`,
		ver,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out[c] = true
	}
	return out, rows.Err()
}

// ListAllDevinCapabilityOverrides returns all persisted Devin capability degradation records.
func (s *Store) ListAllDevinCapabilityOverrides(ctx context.Context) ([]DevinCapabilityOverride, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT devin_version, capability, disabled, reason, source, updated_at
		 FROM devin_capability_overrides
		 ORDER BY devin_version, capability`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DevinCapabilityOverride
	for rows.Next() {
		var (
			o   DevinCapabilityOverride
			dis int
		)
		if err := rows.Scan(&o.DevinVersion, &o.Capability, &dis, &o.Reason, &o.Source, &o.UpdatedAt); err != nil {
			return nil, err
		}
		o.Disabled = dis == 1
		out = append(out, o)
	}
	return out, rows.Err()
}

// ListEnabledHostDevinStates returns all host_devin_approval_state rows with enabled=1.
func (s *Store) ListEnabledHostDevinStates(ctx context.Context) ([]HostDevinApprovalState, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT owner_id, host_id, enabled, hook_installed, devin_version,
		        other_hooks_detected, circuit_broken, circuit_reason, circuit_at, updated_at
		 FROM host_devin_approval_state
		 WHERE enabled = 1`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HostDevinApprovalState
	for rows.Next() {
		var (
			st         HostDevinApprovalState
			en, inst   int
			other, brk int
		)
		if err := rows.Scan(&st.OwnerID, &st.HostID, &en, &inst, &st.DevinVersion,
			&other, &brk, &st.CircuitReason, &st.CircuitAt, &st.UpdatedAt); err != nil {
			return nil, err
		}
		st.Enabled = en == 1
		st.HookInstalled = inst == 1
		st.OtherHooksDetected = other == 1
		st.CircuitBroken = brk == 1
		out = append(out, st)
	}
	return out, rows.Err()
}

// PruneDevinApprovals removes old Devin approval lifecycle rows past maxAge.
func (s *Store) PruneDevinApprovals(ctx context.Context, now time.Time, maxAge time.Duration) error {
	if maxAge <= 0 {
		return nil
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
	return nil
}
