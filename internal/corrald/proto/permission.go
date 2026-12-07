package proto

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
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

// Permission decision behaviors for Claude Code PermissionRequest hooks and
// OpenCode 2.x permission/form replies.
const (
	PermissionBehaviorAllow = "allow"
	PermissionBehaviorDeny  = "deny"

	// OpenCode 2.x permission reply decisions (exact wire values).
	PermissionBehaviorOnce   = "once"
	PermissionBehaviorAlways = "always"
	PermissionBehaviorReject = "reject"

	// OpenCode 2.x form reply/cancel decisions.
	PermissionBehaviorAnswer = "answer"
	PermissionBehaviorCancel = "cancel"
)

// Agent kinds and structured request kinds carried over the permission pipeline.
const (
	PermissionAgentClaude   = "claude"
	PermissionAgentOpenCode = "opencode"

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
	ID             string          `json:"id"`
	AgentKind      string          `json:"agent_kind,omitempty"`
	Kind           string          `json:"kind,omitempty"`
	LaunchToken    string          `json:"launch_token,omitempty"`
	SessionID      string          `json:"session_id"`
	TranscriptPath string          `json:"transcript_path,omitempty"`
	CWD            string          `json:"cwd,omitempty"`
	PromptID       string          `json:"prompt_id,omitempty"`
	PermissionMode string          `json:"permission_mode,omitempty"`
	ToolName       string          `json:"tool_name"`
	ToolInput      json.RawMessage `json:"tool_input,omitempty"`
	AgentID        string          `json:"agent_id,omitempty"`
	AgentType      string          `json:"agent_type,omitempty"`
	CreatedAtMs    int64           `json:"created_at_ms"`
	ExpiresAtMs    int64           `json:"expires_at_ms"`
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
	ID           string          `json:"id"`
	Behavior     string          `json:"behavior"` // claude: "allow"|"deny"; opencode: "once"|"always"|"reject"|"answer"|"cancel"
	Message      string          `json:"message,omitempty"`
	UpdatedInput json.RawMessage `json:"updated_input,omitempty"`
	Answer       json.RawMessage `json:"answer,omitempty"` // opencode form answer object
}

// PermissionDecideResult is returned by permission.decide on success.
type PermissionDecideResult struct {
	OK         bool   `json:"ok"`
	ID         string `json:"id"`
	ResolvedBy string `json:"resolved_by,omitempty"`
}

// PermissionReleaseParams are sent by the gateway to release a pending
// PermissionRequest immediately so Claude Code falls back to its terminal dialog.
type PermissionReleaseParams struct {
	ID string `json:"id"`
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
	ToolName       string `json:"tool_name,omitempty"`
	AgentID        string `json:"agent_id,omitempty"`
	AgentType      string `json:"agent_type,omitempty"`
	Reason         string `json:"reason"`
	Behavior       string `json:"behavior,omitempty"`
}

type hookDecisionPayload struct {
	Behavior     string          `json:"behavior"`
	Message      string          `json:"message,omitempty"`
	UpdatedInput json.RawMessage `json:"updatedInput,omitempty"`
}

type hookSpecificOutputPayload struct {
	HookEventName string              `json:"hookEventName"`
	Decision      hookDecisionPayload `json:"decision"`
}

type permissionHookResponse struct {
	HookSpecificOutput hookSpecificOutputPayload `json:"hookSpecificOutput"`
}

// BuildPermissionHookOutput encodes the verified Claude Code PermissionRequest
// hook stdout JSON for allow/deny decisions. updatedInput is accepted ONLY for
// AskUserQuestion allow decisions (carrying the user's answers) and rejected
// for every other tool and for deny decisions.
func BuildPermissionHookOutput(toolName, behavior, message string, updatedInput json.RawMessage) (json.RawMessage, error) {
	behavior = strings.TrimSpace(behavior)
	trimmedInput := bytes.TrimSpace(updatedInput)
	switch behavior {
	case PermissionBehaviorAllow:
		d := hookDecisionPayload{Behavior: PermissionBehaviorAllow}
		if toolName == "AskUserQuestion" {
			if len(trimmedInput) == 0 || trimmedInput[0] != '{' || !json.Valid(trimmedInput) {
				return nil, fmt.Errorf("AskUserQuestion allow requires valid updatedInput object")
			}
			d.UpdatedInput = trimmedInput
		} else if len(trimmedInput) > 0 {
			return nil, fmt.Errorf("updatedInput is only allowed for AskUserQuestion")
		}
		b, err := json.Marshal(permissionHookResponse{
			HookSpecificOutput: hookSpecificOutputPayload{
				HookEventName: "PermissionRequest",
				Decision:      d,
			},
		})
		if err != nil {
			return nil, err
		}
		return json.RawMessage(b), nil
	case PermissionBehaviorDeny:
		if len(trimmedInput) > 0 {
			return nil, fmt.Errorf("updatedInput is not allowed for deny")
		}
		d := hookDecisionPayload{
			Behavior: PermissionBehaviorDeny,
			Message:  strings.TrimSpace(message),
		}
		b, err := json.Marshal(permissionHookResponse{
			HookSpecificOutput: hookSpecificOutputPayload{
				HookEventName: "PermissionRequest",
				Decision:      d,
			},
		})
		if err != nil {
			return nil, err
		}
		return json.RawMessage(b), nil
	default:
		return nil, fmt.Errorf("invalid permission behavior %q", behavior)
	}
}
