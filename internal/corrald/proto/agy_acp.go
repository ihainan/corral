package proto

import "encoding/json"

// Worker-internal Unix socket method names used between corrald's AgyACPBridge
// and each detached `corrald agy-acp-worker` process.
const (
	AgyACPWorkerMethodSubscribe        = "subscribe"
	AgyACPWorkerMethodGet              = "get"
	AgyACPWorkerMethodPrompt           = "prompt"
	AgyACPWorkerMethodCancel           = "cancel"
	AgyACPWorkerMethodSetModel         = "set_model"
	AgyACPWorkerMethodSetMode          = "set_mode"
	AgyACPWorkerMethodSetEffort        = "set_effort"
	AgyACPWorkerMethodRetryAuth        = "retry_auth"
	AgyACPWorkerMethodDecidePermission = "decide_permission"
	AgyACPWorkerMethodClose            = "close"
)

// Sandbox states reported on AgyACPSessionSnap.
const (
	AgyACPSandboxEnabled  = "enabled"
	AgyACPSandboxDisabled = "disabled"
	AgyACPSandboxUnknown  = "unknown"
)

// Session lifecycle phases reported on AgyACPSessionSnap / AgyACPLiveTurn.
const (
	AgyACPPhaseIdle      = "idle"
	AgyACPPhaseStreaming = "streaming"
	AgyACPPhaseDraining  = "draining"
	AgyACPPhaseClosed    = "closed"
)

// AgyACPWorkerRecord is persisted atomically (mode 0600) by each detached
// `corrald agy-acp-worker` at <state-dir>/acp/sessions/<sid>.json so corrald
// discovers and reconnects to live workers across restarts and handoffs.
type AgyACPWorkerRecord struct {
	SID              string `json:"sid"`
	WorkerInstanceID string `json:"worker_instance_id"`
	PID              int    `json:"pid"`
	StartTicks       string `json:"start_ticks"`
	CWD              string `json:"cwd"`
	SockPath         string `json:"sock_path"`
	Sandbox          bool   `json:"sandbox"`
	Label            string `json:"label,omitempty"`
	CreatedAtMs      int64  `json:"created_at_ms"`
}

// AgyACPModelOption describes one selectable model reported by `agy acp`.
type AgyACPModelOption struct {
	ModelID     string `json:"model_id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// AgyACPModeOption describes one selectable mode reported by `agy acp`.
type AgyACPModeOption struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// AgyACPThoughtLevelOption describes one selectable `thought_level` config option.
type AgyACPThoughtLevelOption struct {
	Value       string `json:"value"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// AgyACPLiveTool describes an active or recently updated tool call in the
// current ACP turn.
type AgyACPLiveTool struct {
	ToolCallID string   `json:"tool_call_id"`
	Name       string   `json:"name"`
	Title      string   `json:"title,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	Status     string   `json:"status"`
	Locations  []string `json:"locations,omitempty"`
}

// AgyACPLiveTurn carries live streaming state for an in-flight ACP turn.
type AgyACPLiveTurn struct {
	WorkerInstanceID string           `json:"worker_instance_id"`
	TurnID           string           `json:"turn_id"`
	Revision         uint64           `json:"revision"`
	Phase            string           `json:"phase"` // "streaming" | "draining"
	Thought          string           `json:"thought,omitempty"`
	Text             string           `json:"text,omitempty"`
	Tools            []AgyACPLiveTool `json:"tools,omitempty"`
}

// AgyACPPermissionOption describes one choice presented by `session/request_permission`.
type AgyACPPermissionOption struct {
	OptionID string `json:"option_id"`
	Name     string `json:"name"`
	Kind     string `json:"kind,omitempty"`
}

// AgyACPPendingPermission describes one pending `session/request_permission` or
// `elicitation/create` request held by an ACP worker.
type AgyACPPendingPermission struct {
	RequestID             string                   `json:"request_id"`
	Kind                  string                   `json:"kind"` // "permission" | "form"
	ToolCallID            string                   `json:"tool_call_id,omitempty"`
	ToolName              string                   `json:"tool_name"`
	ToolInput             json.RawMessage          `json:"tool_input,omitempty"`
	PermissionSuggestions []AgyACPPermissionOption `json:"permission_suggestions,omitempty"`
	CreatedAtMs           int64                    `json:"created_at_ms"`
}

// AgyACPSessionSnap is the full state snapshot for a single detached ACP worker.
type AgyACPSessionSnap struct {
	SID                string                     `json:"sid"`
	WorkerInstanceID   string                     `json:"worker_instance_id"`
	PID                int                        `json:"pid"`
	StartTicks         string                     `json:"start_ticks,omitempty"`
	CWD                string                     `json:"cwd"`
	Label              string                     `json:"label,omitempty"`
	Title              string                     `json:"title,omitempty"`
	Sandbox            string                     `json:"sandbox"` // "enabled" | "disabled" | "unknown"
	Phase              string                     `json:"phase"`   // "idle" | "streaming" | "draining" | "closed"
	Revision           uint64                     `json:"revision"`
	CurrentModelID     string                     `json:"current_model_id,omitempty"`
	AvailableModels    []AgyACPModelOption        `json:"available_models,omitempty"`
	CurrentModeID      string                     `json:"current_mode_id,omitempty"`
	AvailableModes     []AgyACPModeOption         `json:"available_modes,omitempty"`
	ThoughtLevel       string                     `json:"thought_level,omitempty"`
	ThoughtLevels      []AgyACPThoughtLevelOption `json:"thought_levels,omitempty"`
	AuthRequired       bool                       `json:"auth_required,omitempty"`
	LastStopReason     string                     `json:"last_stop_reason,omitempty"`
	LastError          string                     `json:"last_error,omitempty"`
	LastTurnStartedMs  int64                      `json:"last_turn_started_ms,omitempty"`
	LastTurnEndedMs    int64                      `json:"last_turn_ended_ms,omitempty"`
	CreatedAtMs        int64                      `json:"created_at_ms,omitempty"`
	UpdatedAtMs        int64                      `json:"updated_at_ms,omitempty"`
	Live               *AgyACPLiveTurn            `json:"live,omitempty"`
	PendingPermissions []AgyACPPendingPermission  `json:"pending_permissions,omitempty"`
}

// AgyACPPromptBlock is one content block in an `agy_acp.prompt` request.
// For image blocks sent from the gateway, prefer ImagePath so large image bytes
// are read and base64-encoded locally by the host ACP worker instead of crossing
// corrald's 4 MiB control frame limit.
type AgyACPPromptBlock struct {
	Type      string `json:"type"` // "text" | "image"
	Text      string `json:"text,omitempty"`
	Data      string `json:"data,omitempty"`
	ImagePath string `json:"image_path,omitempty"`
	MimeType  string `json:"mime_type,omitempty"`
}

// AgyACPListResult is returned by `agy_acp.list`.
type AgyACPListResult struct {
	Sessions []AgyACPSessionSnap `json:"sessions"`
}

// AgyACPGetParams are the parameters for `agy_acp.get`.
type AgyACPGetParams struct {
	SID string `json:"sid"`
}

// AgyACPPromptParams are the parameters for `agy_acp.prompt`.
type AgyACPPromptParams struct {
	SID              string              `json:"sid"`
	ExpectedInstance string              `json:"expected_instance,omitempty"`
	OperationID      string              `json:"operation_id"`
	PromptBlocks     []AgyACPPromptBlock `json:"prompt_blocks"`
}

// AgyACPPromptResult is returned by `agy_acp.prompt`.
type AgyACPPromptResult struct {
	OK           bool   `json:"ok"`
	TurnID       string `json:"turn_id,omitempty"`
	Steered      bool   `json:"steered,omitempty"`
	AuthRequired bool   `json:"auth_required,omitempty"`
}

// AgyACPCancelParams are the parameters for `agy_acp.cancel`.
type AgyACPCancelParams struct {
	SID              string `json:"sid"`
	ExpectedInstance string `json:"expected_instance,omitempty"`
}

// AgyACPCancelResult is returned by `agy_acp.cancel`.
type AgyACPCancelResult struct {
	OK bool `json:"ok"`
}

// AgyACPSetModelParams are the parameters for `agy_acp.set_model`.
type AgyACPSetModelParams struct {
	SID     string `json:"sid"`
	ModelID string `json:"model_id"`
}

// AgyACPSetModelResult is returned by `agy_acp.set_model`.
type AgyACPSetModelResult struct {
	OK             bool   `json:"ok"`
	CurrentModelID string `json:"current_model_id,omitempty"`
}

// AgyACPSetModeParams are the parameters for `agy_acp.set_mode`.
type AgyACPSetModeParams struct {
	SID    string `json:"sid"`
	ModeID string `json:"mode_id"`
}

// AgyACPSetModeResult is returned by `agy_acp.set_mode`.
type AgyACPSetModeResult struct {
	OK            bool   `json:"ok"`
	CurrentModeID string `json:"current_mode_id,omitempty"`
}

// AgyACPSetEffortParams are the parameters for `agy_acp.set_effort`.
type AgyACPSetEffortParams struct {
	SID    string `json:"sid"`
	Effort string `json:"effort"`
}

// AgyACPSetEffortResult is returned by `agy_acp.set_effort`.
type AgyACPSetEffortResult struct {
	OK           bool   `json:"ok"`
	ThoughtLevel string `json:"thought_level,omitempty"`
}

// AgyACPRetryAuthParams are the parameters for `agy_acp.retry_auth`.
type AgyACPRetryAuthParams struct {
	SID string `json:"sid"`
}

// AgyACPRetryAuthResult is returned by `agy_acp.retry_auth`.
type AgyACPRetryAuthResult struct {
	OK           bool `json:"ok"`
	AuthRequired bool `json:"auth_required"`
}

// AgyACPCloseParams are the parameters for `agy_acp.close`.
type AgyACPCloseParams struct {
	SID              string `json:"sid"`
	ExpectedInstance string `json:"expected_instance,omitempty"`
	ForceCancel      bool   `json:"force_cancel,omitempty"`
	RequireIdle      bool   `json:"require_idle,omitempty"`
}

// AgyACPCloseResult is returned by `agy_acp.close`.
type AgyACPCloseResult struct {
	OK bool `json:"ok"`
}

// AgyACPUpdatedEvent is pushed via `agy_acp.updated` when a worker session
// snapshot changes or is removed.
type AgyACPUpdatedEvent struct {
	SID              string             `json:"sid"`
	WorkerInstanceID string             `json:"worker_instance_id,omitempty"`
	Removed          bool               `json:"removed,omitempty"`
	Session          *AgyACPSessionSnap `json:"session,omitempty"`
}

// AgyACPWorkerDecideParams is sent over the local worker Unix socket by
// AgyACPBridge to settle a pending permission or elicitation request.
type AgyACPWorkerDecideParams struct {
	RequestID string          `json:"request_id"`
	Behavior  string          `json:"behavior"`
	OptionID  string          `json:"option_id,omitempty"`
	Answer    json.RawMessage `json:"answer,omitempty"`
}

// AgyACPWorkerDecideResult is returned by the worker socket after confirming
// the JSON-RPC 2.0 response was written to `agy acp`.
type AgyACPWorkerDecideResult struct {
	OK bool `json:"ok"`
}
