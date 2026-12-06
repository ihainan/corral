package proto

import (
	"encoding/json"
	"fmt"
	"strings"
)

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
	SessionID             string          `json:"session_id"`
	TranscriptPath        string          `json:"transcript_path,omitempty"`
	CWD                   string          `json:"cwd,omitempty"`
	PromptID              string          `json:"prompt_id,omitempty"`
	PermissionMode        string          `json:"permission_mode,omitempty"`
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

// PermissionListResult is returned by permission.list.
type PermissionListResult struct {
	Requests []PermissionRequestInfo `json:"requests"`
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
// hook stdout JSON for allow/deny decisions (with optional updatedInput for
// AskUserQuestion or message for deny).
func BuildPermissionHookOutput(toolName, behavior, message string, updatedInput json.RawMessage) (json.RawMessage, error) {
	behavior = strings.TrimSpace(behavior)
	switch behavior {
	case PermissionBehaviorAllow:
		d := hookDecisionPayload{Behavior: PermissionBehaviorAllow}
		if toolName == "AskUserQuestion" {
			if len(updatedInput) == 0 || !json.Valid(updatedInput) {
				return nil, fmt.Errorf("AskUserQuestion allow requires valid updatedInput")
			}
			d.UpdatedInput = updatedInput
		} else if len(updatedInput) > 0 {
			if !json.Valid(updatedInput) {
				return nil, fmt.Errorf("invalid updatedInput JSON")
			}
			d.UpdatedInput = updatedInput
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
