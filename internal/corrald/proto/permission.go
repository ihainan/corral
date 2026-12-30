package proto

import (
	"encoding/json"
)

// Permission hook limits shared across corrald, hook client, and gateway.
const (
	// MaxPermissionToolInputBytes caps a single PermissionRequest's tool_input
	// JSON payload (256 KiB). Requests over this cap fall back immediately to
	// Claude Code's terminal dialog without spawning a handler or reading logs.
	MaxPermissionToolInputBytes = 256 << 10

	// MaxPermissionRegisterParamsBytes caps the entire permission.register JSON
	// params payload (256 KiB tool_input + 32 KiB metadata headroom).
	MaxPermissionRegisterParamsBytes = MaxPermissionToolInputBytes + (32 << 10)

	// MaxPermissionSuggestionsBytes caps validated permission_suggestions JSON
	// forwarded on PermissionRequestInfo (16 KiB).
	MaxPermissionSuggestionsBytes = 16 << 10

	// MaxPermissionToolNameBytes caps validated tool names logged by corrald.
	MaxPermissionToolNameBytes = 128

	// MaxPermissionLaunchTokenBytes caps URL-safe launch tokens.
	MaxPermissionLaunchTokenBytes = 256

	// MaxPermissionListFrameBytes caps the serialized payload of a single
	// permission.list page well below MaxFrameSize (4 MiB).
	MaxPermissionListFrameBytes = 3 << 20

	// MaxPermissionAgentIDBytes caps validated subagent agent_id values.
	MaxPermissionAgentIDBytes = 128

	// MaxPermissionAgentTypeBytes caps validated subagent agent_type labels.
	MaxPermissionAgentTypeBytes = 128

	// DefaultPermissionSubagentHoldSec is the default hold duration for subagent
	// PermissionRequest hooks before releasing to the terminal dialog.
	DefaultPermissionSubagentHoldSec = 30

	// MaxPermissionSubagentHoldSec is the maximum hold duration for subagent
	// PermissionRequest hooks (10 minutes).
	MaxPermissionSubagentHoldSec = 600
)

// ValidPermissionToolName reports whether name is a safe, bounded tool name
// suitable for logging and auditing (ASCII [A-Za-z0-9_][A-Za-z0-9_.:/-]*,
// length 1..128).
func ValidPermissionToolName(name string) bool {
	if len(name) == 0 || len(name) > MaxPermissionToolNameBytes {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isAlnum && c != '_' {
				return false
			}
			continue
		}
		if !isAlnum && c != '_' && c != '-' && c != '.' && c != ':' && c != '/' {
			return false
		}
	}
	return true
}

// ValidPermissionLaunchToken reports whether tok is a syntactically valid
// URL-safe launch token (ASCII [A-Za-z0-9_-], length 16..128).
func ValidPermissionLaunchToken(tok string) bool {
	if len(tok) < 16 || len(tok) > MaxPermissionLaunchTokenBytes {
		return false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlnum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// Permission hook actions returned by permission.register.
const (
	PermissionActionDecision = "decision"
	PermissionActionRelease  = "release"
)

// Permission decision behaviors for structured approval and form requests.
// Claude Code hooks use allow / deny; Codex app-server requests also use
// allow_session (acceptForSession / session scope) and cancel (cancel turn);
// OpenCode 2.x uses once / always / reject for permissions and answer / cancel
// for forms.
const (
	PermissionBehaviorAllow        = "allow"
	PermissionBehaviorAllowSession = "allow_session"
	PermissionBehaviorDeny         = "deny"
	PermissionBehaviorCancel       = "cancel"

	// OpenCode 2.x permission reply decisions (exact wire values).
	PermissionBehaviorOnce   = "once"
	PermissionBehaviorAlways = "always"
	PermissionBehaviorReject = "reject"

	// OpenCode 2.x form reply decision.
	PermissionBehaviorAnswer = "answer"

	// Antigravity ACP permission and elicitation decisions.
	PermissionBehaviorSelectOption = "select_option"
	PermissionBehaviorDecline      = "decline"
)

// OpenCode, Devin, and Antigravity ACP agent kinds and structured request kinds
// carried over the permission pipeline (PermissionAgentClaude and
// PermissionAgentCodex live in codex_app_server.go).
const (
	PermissionAgentOpenCode = "opencode"
	PermissionAgentDevin    = "devin"
	PermissionAgentAgyACP   = "agy_acp"

	PermissionKindPermission = "permission"
	PermissionKindForm       = "form"
)

// Permission resolution reasons emitted in permission.resolved events.
const (
	PermissionReasonCorral       = "corral"
	PermissionReasonTerminal     = "terminal"
	PermissionReasonToTerminal   = "to_terminal"
	PermissionReasonTimeout      = "timeout"
	PermissionReasonClosed       = "closed"
	PermissionReasonShutdown     = "shutdown"
	PermissionReasonDisconnected = "disconnected"
)

// PermissionRegisterParams are sent by `corrald hook permission-request` over
// the local Unix socket to register a pending Claude Code PermissionRequest
// (main agent or subagent) and wait for a decision or release.
type PermissionRegisterParams struct {
	LaunchToken           string          `json:"launch_token,omitempty"`
	SessionID             string          `json:"session_id"`
	TranscriptPath        string          `json:"transcript_path,omitempty"`
	CWD                   string          `json:"cwd,omitempty"`
	PromptID              string          `json:"prompt_id,omitempty"`
	PermissionMode        string          `json:"permission_mode,omitempty"`
	ToolUseID             string          `json:"tool_use_id,omitempty"`
	ToolName              string          `json:"tool_name"`
	ToolInput             json.RawMessage `json:"tool_input,omitempty"`
	PermissionSuggestions json.RawMessage `json:"permission_suggestions,omitempty"`
	PlanTruncated         bool            `json:"plan_truncated,omitempty"`
	AgentID               string          `json:"agent_id,omitempty"`
	AgentType             string          `json:"agent_type,omitempty"`
	HoldSeconds           int             `json:"hold_seconds,omitempty"`
}

// PermissionRegisterResult is returned to the hook process when a pending
// request is decided or released.
type PermissionRegisterResult struct {
	Action string          `json:"action"` // "decision" or "release"
	Output json.RawMessage `json:"output,omitempty"`
	Reason string          `json:"reason,omitempty"`
}

// PermissionRequestInfo describes one pending structured permission or form
// request tracked by corrald (returned in permission.list and pushed in
// permission.request events). Empty AgentKind means Claude Code ("claude").
type PermissionRequestInfo struct {
	ID                    string          `json:"id"`
	AgentKind             string          `json:"agent_kind,omitempty"`
	Kind                  string          `json:"kind,omitempty"`
	Scope                 string          `json:"scope,omitempty"`
	GatewayInstanceID     string          `json:"gateway_instance_id,omitempty"`
	LaunchToken           string          `json:"launch_token,omitempty"`
	SessionID             string          `json:"session_id"`
	TranscriptPath        string          `json:"transcript_path,omitempty"`
	CWD                   string          `json:"cwd,omitempty"`
	PromptID              string          `json:"prompt_id,omitempty"`
	PermissionMode        string          `json:"permission_mode,omitempty"`
	ToolUseID             string          `json:"tool_use_id,omitempty"`
	ToolName              string          `json:"tool_name"`
	ToolInput             json.RawMessage `json:"tool_input,omitempty"`
	PermissionSuggestions json.RawMessage `json:"permission_suggestions,omitempty"`
	PlanTruncated         bool            `json:"plan_truncated,omitempty"`
	AllowDisabled         bool            `json:"allow_disabled,omitempty"`
	AgentID               string          `json:"agent_id,omitempty"`
	AgentType             string          `json:"agent_type,omitempty"`
	CreatedAtMs           int64           `json:"created_at_ms"`
	ExpiresAtMs           int64           `json:"expires_at_ms"`
	WebSubmitDeadlineMs   int64           `json:"web_submit_deadline_ms,omitempty"`
	RemainingSubmitMs     int64           `json:"remaining_submit_ms,omitempty"`
	HasSubmitDeadline     bool            `json:"has_submit_deadline,omitempty"`
	WebSubmitExpired      bool            `json:"web_submit_expired,omitempty"`
}

// PermissionListParams optionally paginates permission.list so no single wire
// frame ever exceeds MaxFrameSize even when all pending requests carry maximal
// tool_input payloads.
type PermissionListParams struct {
	Cursor   string `json:"cursor,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

// PermissionListResult is returned by permission.list.
type PermissionListResult struct {
	Requests   []PermissionRequestInfo `json:"requests"`
	NextCursor string                  `json:"next_cursor,omitempty"`
}

// PermissionDecideParams are sent by the gateway to answer a pending
// structured permission or form request.
type PermissionDecideParams struct {
	ID                 string          `json:"id"`
	Behavior           string          `json:"behavior"` // claude: allow|deny; codex: allow|allow_session|deny|cancel; opencode: once|always|reject|answer|cancel; agy_acp: select_option|answer|decline|cancel
	OptionID           string          `json:"option_id,omitempty"`
	Message            string          `json:"message,omitempty"`
	UpdatedInput       json.RawMessage `json:"updated_input,omitempty"`
	UpdatedPermissions json.RawMessage `json:"updated_permissions,omitempty"`
	Answer             json.RawMessage `json:"answer,omitempty"` // opencode / agy_acp form answer object
}

// PermissionDecideResult is returned by permission.decide on success.
type PermissionDecideResult struct {
	OK           bool   `json:"ok"`
	ID           string `json:"id"`
	ResolvedBy   string `json:"resolved_by,omitempty"`
	RejectMarker string `json:"reject_marker,omitempty"`
}

// PermissionReleaseParams are sent by the gateway to release a pending
// PermissionRequest immediately so Claude Code falls back to its terminal dialog.
type PermissionReleaseParams struct {
	ID                string `json:"id"`
	Scope             string `json:"scope,omitempty"`
	GatewayInstanceID string `json:"gateway_instance_id,omitempty"`
}

// PermissionReleaseResult is returned by permission.release on success.
type PermissionReleaseResult struct {
	OK         bool   `json:"ok"`
	ID         string `json:"id"`
	ResolvedBy string `json:"resolved_by,omitempty"`
}

// PermissionResolvedEventData is pushed in permission.resolved events.
type PermissionResolvedEventData struct {
	ID             string `json:"id"`
	AgentKind      string `json:"agent_kind,omitempty"`
	Kind           string `json:"kind,omitempty"`
	LaunchToken    string `json:"launch_token,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	TranscriptPath string `json:"transcript_path,omitempty"`
	ToolUseID      string `json:"tool_use_id,omitempty"`
	ToolName       string `json:"tool_name,omitempty"`
	AgentID        string `json:"agent_id,omitempty"`
	AgentType      string `json:"agent_type,omitempty"`
	Reason         string `json:"reason"`
	Behavior       string `json:"behavior,omitempty"`
}

type hookDecisionPayload struct {
	Behavior           string          `json:"behavior"`
	Message            string          `json:"message,omitempty"`
	UpdatedInput       json.RawMessage `json:"updatedInput,omitempty"`
	UpdatedPermissions json.RawMessage `json:"updatedPermissions,omitempty"`
}

type hookSpecificOutputPayload struct {
	HookEventName string              `json:"hookEventName"`
	Decision      hookDecisionPayload `json:"decision"`
}

type permissionHookResponse struct {
	HookSpecificOutput hookSpecificOutputPayload `json:"hookSpecificOutput"`
}

// BuildPermissionHookOutput encodes the verified Claude Code PermissionRequest
// hook stdout JSON for allow/deny decisions without updatedPermissions.
func BuildPermissionHookOutput(toolName, behavior, message string, updatedInput json.RawMessage) (json.RawMessage, error) {
	return BuildPermissionHookOutputWithPermissions(toolName, behavior, message, updatedInput, nil)
}
