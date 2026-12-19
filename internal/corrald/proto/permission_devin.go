package proto

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/devinhook"
)

// Authoritative Devin CLI approval deadline chain counted from hook start
// (v5 §3, v4 §3 二.5):
//
//	600s (web submit) < 630s (registry hold) < 660s (hook wait) < 720s (CLI timeout)
const (
	DevinWebSubmitBudget      = 600 * time.Second
	DevinRegistryHoldBudget   = 630 * time.Second
	DevinHookClientWaitBudget = 660 * time.Second
	DevinCLIHookTimeoutSec    = devinhook.HookTimeoutSec

	// MaxDevinPostToolResponseBytes caps PostToolUse tool_response payloads sent
	// over the local Unix socket to corrald.
	MaxDevinPostToolResponseBytes = 256 << 10

	// DevinPrecheckEventPermissionRequest / PostToolUse identify the Devin hook event.
	DevinEventPermissionRequest = devinhook.EventPermissionRequest
	DevinEventPostToolUse       = devinhook.EventPostToolUse

	// Additional permission resolution reasons specific to Devin lifecycle.
	PermissionReasonBindingLost    = "binding_lost"
	PermissionReasonCircuitBreaker = "circuit_breaker"
	PermissionReasonNoWebClient    = "no_web_client"
	PermissionReasonDuplicateCall  = "duplicate_call"
)

// DevinPrecheckParams is Phase 1 of the two-phase Devin hook handshake (v4 二.6.2).
// It transmits ONLY minimal identity metadata (NEVER tool_input or tool_response).
type DevinPrecheckParams struct {
	EventType   string `json:"event_type"` // "PermissionRequest" or "PostToolUse"
	StartedAtMs int64  `json:"started_at_ms"`
	LaunchToken string `json:"launch_token"`
	SessionID   string `json:"session_id"`
	PromptID    string `json:"prompt_id,omitempty"`
	ToolUseID   string `json:"tool_use_id"`
	ToolName    string `json:"tool_name"`
	CWD         string `json:"cwd,omitempty"`
}

// DevinPrecheckResult is returned by permission.devin_precheck.
// Only when TakeOver is true does the hook proceed to Phase 2 and transmit tool_input.
type DevinPrecheckResult struct {
	TakeOver            bool   `json:"take_over"`
	Reason              string `json:"reason,omitempty"`
	PrecheckToken       string `json:"precheck_token,omitempty"`
	AllowPermitted      bool   `json:"allow_permitted,omitempty"`
	WebSubmitDeadlineMs int64  `json:"web_submit_deadline_ms,omitempty"`
	HoldDeadlineMs      int64  `json:"hold_deadline_ms,omitempty"`
	HookWaitDeadlineMs  int64  `json:"hook_wait_deadline_ms,omitempty"`
}

// DevinRegisterParams is Phase 2 for PermissionRequest after precheck succeeded.
type DevinRegisterParams struct {
	PrecheckToken string          `json:"precheck_token"`
	ToolInput     json.RawMessage `json:"tool_input,omitempty"`
}

// DevinRegisterResult extends PermissionRegisterResult with the RequestID needed
// for the independent delivery confirmation event (v4 二.4.2).
type DevinRegisterResult struct {
	Action    string          `json:"action"` // "decision" or "release"
	RequestID string          `json:"request_id,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
	Reason    string          `json:"reason,omitempty"`
}

// DevinDeliveredParams is sent by the hook client AFTER writing and closing stdout
// (v4 二.4.2), confirming whether the decision actually left the hook process.
type DevinDeliveredParams struct {
	RequestID   string `json:"request_id"`
	ToolUseID   string `json:"tool_use_id"`
	LaunchToken string `json:"launch_token"`
	SessionID   string `json:"session_id"`
	Delivered   bool   `json:"delivered"`
	Error       string `json:"error,omitempty"`
}

// DevinDeliveredResult acknowledges receipt of DevinDeliveredParams.
type DevinDeliveredResult struct {
	OK bool `json:"ok"`
}

// DevinPostToolUseParams is Phase 2 for PostToolUse after precheck verified this
// is a Corral-owned managed Devin approval instance (P1-01, P1-14).
type DevinPostToolUseParams struct {
	PrecheckToken     string          `json:"precheck_token"`
	ToolInput         json.RawMessage `json:"tool_input,omitempty"`
	ToolInputSHA      string          `json:"tool_input_sha,omitempty"`
	ToolResponse      json.RawMessage `json:"tool_response,omitempty"`
	ResponseTruncated bool            `json:"response_truncated,omitempty"`
}

// DevinPostToolUseResult acknowledges processing of a Devin PostToolUse hook.
type DevinPostToolUseResult struct {
	OK            bool `json:"ok"`
	InputMismatch bool `json:"input_mismatch,omitempty"`
}

// DevinBindParams registers (or unregisters when Unbind=true) an authoritative
// launch-token binding inside corrald when Corral launches a Devin session in a
// herdr or tmux pane (v4 二.6.1, P1-05, P1-07).
type DevinBindParams struct {
	LaunchToken       string `json:"launch_token"`
	Scope             string `json:"scope,omitempty"`
	GatewayInstanceID string `json:"gateway_instance_id,omitempty"`
	Unbind            bool   `json:"unbind,omitempty"`
	PinNow            bool   `json:"pin_now,omitempty"`
	RequirePinned     bool   `json:"require_pinned,omitempty"`
	PinnedDevinPID    int    `json:"pinned_devin_pid,omitempty"`
	PinnedDevinStart  string `json:"pinned_devin_start,omitempty"`
	PinnedACPPID      int    `json:"pinned_acp_pid,omitempty"`
	PinnedACPStart    string `json:"pinned_acp_start,omitempty"`
	Mode              string `json:"mode,omitempty"` // "herdr" or "tmux"
	HerdrSocket       string `json:"herdr_socket,omitempty"`
	HerdrWorkspace    string `json:"herdr_workspace,omitempty"`
	Pane              string `json:"pane,omitempty"`
	TmuxSocket        string `json:"tmux_socket,omitempty"`
	TmuxSessionID     string `json:"tmux_session_id,omitempty"`
	TmuxPane          string `json:"tmux_pane,omitempty"`
	WebSessionID      string `json:"web_session_id,omitempty"`
	DevinVersion      string `json:"devin_version,omitempty"`
	ConfigHash        string `json:"config_hash,omitempty"`
}

// DevinBindResult acknowledges launch binding registration and returns any
// newly pinned or verified process identity so the gateway can persist it (Round 3 §3).
type DevinBindResult struct {
	OK         bool   `json:"ok"`
	ProcBound  bool   `json:"proc_bound,omitempty"`
	DevinPID   int    `json:"devin_pid,omitempty"`
	DevinStart string `json:"devin_start,omitempty"`
	ACPPID     int    `json:"acp_pid,omitempty"`
	ACPStart   string `json:"acp_start,omitempty"`
}

// DevinManagedDecision carries minimal non-sensitive metadata for an in-flight
// web-allowed Devin tool call synchronized back to corrald after daemon restart
// so PostToolUse still passes Phase 1 and verifies tool_input_sha (Round 3 §11).
type DevinManagedDecision struct {
	RequestID     string `json:"request_id"`
	LaunchToken   string `json:"launch_token"`
	SessionID     string `json:"session_id"`
	ToolUseID     string `json:"tool_use_id"`
	ToolName      string `json:"tool_name"`
	ToolInputHash string `json:"tool_input_hash"`
	Behavior      string `json:"behavior"`
}

// DevinPolicyParams pushes scoped host-level Devin structured approval policy,
// online web client presence, effective capability set, and circuit-breaker
// state from gateway to corrald (P1-06, P1-07, P1-15, Round 3 §4/§6/§11).
type DevinPolicyParams struct {
	Scope             string                  `json:"scope,omitempty"`
	GatewayInstanceID string                  `json:"gateway_instance_id,omitempty"`
	PolicySeq         uint64                  `json:"policy_seq,omitempty"`
	Enabled           bool                    `json:"enabled"`
	WebOnline         bool                    `json:"web_online"`
	DevinVersion      string                  `json:"devin_version,omitempty"`
	VersionAdmitted   bool                    `json:"version_admitted"`
	AllowPermitted    bool                    `json:"allow_permitted"`
	Capabilities      devinhook.CapabilitySet `json:"capabilities"`
	CircuitBroken     bool                    `json:"circuit_broken"`
	CircuitGen        int64                   `json:"circuit_gen,omitempty"`
	RevokeReason      string                  `json:"revoke_reason,omitempty"`
	ManagedDecisions  []DevinManagedDecision  `json:"managed_decisions,omitempty"`
}

// DevinPolicyResult returns corrald's current scoped Devin runtime state after applying policy.
type DevinPolicyResult struct {
	OK            bool   `json:"ok"`
	PolicyGen     uint64 `json:"policy_gen,omitempty"`
	CircuitBroken bool   `json:"circuit_broken"`
	RevokedCount  int    `json:"revoked_count,omitempty"`
}

// PermissionDeliveredEventData is pushed to gateways when a Devin hook confirms
// (or reports failure of) stdout write+close delivery (v4 二.4.2).
type PermissionDeliveredEventData struct {
	ID          string `json:"id"`
	Scope       string `json:"scope,omitempty"`
	AgentKind   string `json:"agent_kind"`
	LaunchToken string `json:"launch_token,omitempty"`
	SessionID   string `json:"session_id"`
	ToolUseID   string `json:"tool_use_id"`
	Delivered   bool   `json:"delivered"`
	Error       string `json:"error,omitempty"`
	AtMs        int64  `json:"at_ms"`
}

// PermissionPostToolUseEventData is pushed to gateways when a Corral-owned Devin
// session finishes a managed tool call and fires PostToolUse.
type PermissionPostToolUseEventData struct {
	ID                string          `json:"id,omitempty"`
	Scope             string          `json:"scope,omitempty"`
	AgentKind         string          `json:"agent_kind"`
	LaunchToken       string          `json:"launch_token,omitempty"`
	SessionID         string          `json:"session_id"`
	PromptID          string          `json:"prompt_id,omitempty"`
	ToolUseID         string          `json:"tool_use_id"`
	ToolName          string          `json:"tool_name"`
	ToolInput         json.RawMessage `json:"tool_input,omitempty"`
	ToolInputSHA      string          `json:"tool_input_sha,omitempty"`
	InputMismatch     bool            `json:"input_mismatch,omitempty"`
	OutcomeKind       string          `json:"outcome_kind"` // "completed" | "failed" | "background" | "unknown"
	ExitCode          *int            `json:"exit_code,omitempty"`
	BackgroundID      string          `json:"background_id,omitempty"`
	ResponseTruncated bool            `json:"response_truncated,omitempty"`
	AtMs              int64           `json:"at_ms"`
}

// DevinCircuitBreakEventData is pushed to gateways when corrald trips the host
// Devin structured-approval circuit breaker (e.g. PostToolUse tool_input mismatch).
type DevinCircuitBreakEventData struct {
	Scope       string `json:"scope,omitempty"`
	LaunchToken string `json:"launch_token,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	ToolUseID   string `json:"tool_use_id,omitempty"`
	Reason      string `json:"reason"`
	AtMs        int64  `json:"at_ms"`
}

// DevinScopeKey builds the canonical per-host-record policy scope key shared
// between gateway and corrald so distinct host records sharing one remote
// corrald daemon never clobber each other's policy or online state (P1-07).
func DevinScopeKey(ownerID, hostID int64) string {
	return fmt.Sprintf("u:%d:h:%d", ownerID, hostID)
}

type devinApproveOutput struct {
	Decision string `json:"decision"`
}

type devinBlockOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

// BuildDevinPermissionHookOutput encodes the verified Devin CLI PermissionRequest
// hook stdout JSON:
//   - allow -> {"decision":"approve"}
//   - deny  -> {"decision":"block","reason":"<reason> [corral:<marker>]"}
//
// Reject marker must be >= 128 bits (32+ hex chars) and is never logged by Corral.
func BuildDevinPermissionHookOutput(behavior, reason, marker string) (json.RawMessage, error) {
	switch strings.TrimSpace(behavior) {
	case PermissionBehaviorAllow:
		b, err := json.Marshal(devinApproveOutput{Decision: "approve"})
		return json.RawMessage(b), err
	case PermissionBehaviorDeny:
		if len(strings.TrimSpace(marker)) < 32 {
			return nil, fmt.Errorf("devin block decision requires >=128-bit reject marker")
		}
		fullReason := devinhook.FormatRejectReason(reason, marker)
		b, err := json.Marshal(devinBlockOutput{
			Decision: "block",
			Reason:   fullReason,
		})
		return json.RawMessage(b), err
	default:
		return nil, fmt.Errorf("unsupported devin permission behavior %q", behavior)
	}
}
