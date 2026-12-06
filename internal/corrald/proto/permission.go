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

// Permission decision behaviors for Claude Code PermissionRequest hooks.
const (
	PermissionBehaviorAllow = "allow"
	PermissionBehaviorDeny  = "deny"
)

// Permission resolution reasons emitted in permission.resolved events.
const (
	PermissionReasonCorral       = "corral"
	PermissionReasonTerminal     = "terminal"
	PermissionReasonTimeout      = "timeout"
	PermissionReasonClosed       = "closed"
	PermissionReasonShutdown     = "shutdown"
	PermissionReasonDisconnected = "disconnected"
)

// PermissionRegisterParams are sent by `corrald hook permission-request` over
// the local Unix socket to register a pending main-agent Claude Code
// PermissionRequest and wait for a decision or release.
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
}

// PermissionRegisterResult is returned to the hook process when a pending
// request is decided or released.
type PermissionRegisterResult struct {
	Action string          `json:"action"` // "decision" or "release"
	Output json.RawMessage `json:"output,omitempty"`
	Reason string          `json:"reason,omitempty"`
}

// PermissionRequestInfo describes one pending Claude Code PermissionRequest
// tracked by corrald (returned in permission.list and pushed in
// permission.request events).
type PermissionRequestInfo struct {
	ID             string          `json:"id"`
	LaunchToken    string          `json:"launch_token,omitempty"`
	SessionID      string          `json:"session_id"`
	TranscriptPath string          `json:"transcript_path,omitempty"`
	CWD            string          `json:"cwd,omitempty"`
	PromptID       string          `json:"prompt_id,omitempty"`
	PermissionMode string          `json:"permission_mode,omitempty"`
	ToolName       string          `json:"tool_name"`
	ToolInput      json.RawMessage `json:"tool_input,omitempty"`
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
// PermissionRequest.
type PermissionDecideParams struct {
	ID           string          `json:"id"`
	Behavior     string          `json:"behavior"` // "allow" or "deny"
	Message      string          `json:"message,omitempty"`
	UpdatedInput json.RawMessage `json:"updated_input,omitempty"`
}

// PermissionDecideResult is returned by permission.decide on success.
type PermissionDecideResult struct {
	OK         bool   `json:"ok"`
	ID         string `json:"id"`
	ResolvedBy string `json:"resolved_by,omitempty"`
}

// PermissionResolvedEventData is pushed in permission.resolved events.
type PermissionResolvedEventData struct {
	ID             string `json:"id"`
	LaunchToken    string `json:"launch_token,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	TranscriptPath string `json:"transcript_path,omitempty"`
	ToolName       string `json:"tool_name,omitempty"`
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
