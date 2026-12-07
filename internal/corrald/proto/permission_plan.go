package proto

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Canonical Claude Code permission modes accepted in ExitPlanMode setMode
// updatedPermissions entries (always scoped to destination="session").
const (
	PermissionModeDefault           = "default"
	PermissionModeAcceptEdits       = "acceptEdits"
	PermissionModeAuto              = "auto"
	PermissionModeBypassPermissions = "bypassPermissions"

	PermissionDestinationSession = "session"
)

// PermissionUpdateSetMode is one Claude Code PermissionRequest
// updatedPermissions / permission_suggestions setMode entry.
type PermissionUpdateSetMode struct {
	Type        string `json:"type"`
	Mode        string `json:"mode"`
	Destination string `json:"destination"`
}

// NormalizeExitPlanMode canonicalizes a target permission mode for
// ExitPlanMode ("manual" -> "default") and reports whether it is supported.
func NormalizeExitPlanMode(mode string) (string, bool) {
	switch strings.TrimSpace(mode) {
	case PermissionModeDefault, "manual":
		return PermissionModeDefault, true
	case PermissionModeAcceptEdits:
		return PermissionModeAcceptEdits, true
	case PermissionModeAuto:
		return PermissionModeAuto, true
	case PermissionModeBypassPermissions:
		return PermissionModeBypassPermissions, true
	default:
		return "", false
	}
}

// BuildExitPlanSetModePermissions encodes the session-scoped setMode
// updatedPermissions array for an ExitPlanMode allow decision.
func BuildExitPlanSetModePermissions(mode string) (json.RawMessage, error) {
	canon, ok := NormalizeExitPlanMode(mode)
	if !ok {
		return nil, fmt.Errorf("unsupported ExitPlanMode permission mode %q", mode)
	}
	return marshalCompactNoEscape([]PermissionUpdateSetMode{{
		Type:        "setMode",
		Mode:        canon,
		Destination: PermissionDestinationSession,
	}})
}

// ValidateExitPlanUpdatedPermissions strictly validates and canonicalizes
// updatedPermissions for ExitPlanMode allow decisions. Only session-scoped
// setMode entries are permitted so hooks never write user settings files.
func ValidateExitPlanUpdatedPermissions(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] != '[' {
		return nil, fmt.Errorf("updatedPermissions must be a JSON array")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var entries []PermissionUpdateSetMode
	if err := dec.Decode(&entries); err != nil {
		return nil, fmt.Errorf("invalid updatedPermissions: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("invalid updatedPermissions: trailing data")
	}
	if len(entries) == 0 || len(entries) > 4 {
		return nil, fmt.Errorf("updatedPermissions must contain 1..4 setMode entries")
	}
	norm := make([]PermissionUpdateSetMode, 0, len(entries))
	for _, e := range entries {
		if e.Type != "setMode" {
			return nil, fmt.Errorf("ExitPlanMode updatedPermissions only supports setMode entries")
		}
		canon, ok := NormalizeExitPlanMode(e.Mode)
		if !ok {
			return nil, fmt.Errorf("unsupported setMode mode %q", e.Mode)
		}
		if e.Destination != PermissionDestinationSession {
			return nil, fmt.Errorf("ExitPlanMode setMode destination must be %q", PermissionDestinationSession)
		}
		norm = append(norm, PermissionUpdateSetMode{
			Type:        "setMode",
			Mode:        canon,
			Destination: PermissionDestinationSession,
		})
	}
	return marshalCompactNoEscape(norm)
}

// ExtractSuggestedPlanModes extracts deduplicated canonical setMode modes from
// a Claude Code permission_suggestions JSON array.
func ExtractSuggestedPlanModes(raw json.RawMessage) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil
	}
	var entries []struct {
		Type string `json:"type"`
		Mode string `json:"mode"`
	}
	if json.Unmarshal(trimmed, &entries) != nil {
		return nil
	}
	seen := make(map[string]bool, len(entries))
	var modes []string
	for _, e := range entries {
		if e.Type != "setMode" {
			continue
		}
		canon, ok := NormalizeExitPlanMode(e.Mode)
		if !ok || seen[canon] {
			continue
		}
		seen[canon] = true
		modes = append(modes, canon)
	}
	return modes
}

// BuildPermissionHookOutputWithPermissions encodes the verified Claude Code
// PermissionRequest hook stdout JSON for allow/deny decisions.
//   - AskUserQuestion allow requires updatedInput (answers object) and rejects updatedPermissions.
//   - ExitPlanMode allow requires updatedInput (the input object) and accepts validated session-scoped setMode updatedPermissions.
//   - Every other tool and every deny decision rejects updatedInput and updatedPermissions.
func BuildPermissionHookOutputWithPermissions(toolName, behavior, message string, updatedInput, updatedPermissions json.RawMessage) (json.RawMessage, error) {
	behavior = strings.TrimSpace(behavior)
	trimmedInput := bytes.TrimSpace(updatedInput)
	trimmedPerms := bytes.TrimSpace(updatedPermissions)

	switch behavior {
	case PermissionBehaviorAllow:
		d := hookDecisionPayload{Behavior: PermissionBehaviorAllow}
		switch toolName {
		case "AskUserQuestion":
			if len(trimmedInput) == 0 || trimmedInput[0] != '{' || !json.Valid(trimmedInput) {
				return nil, fmt.Errorf("AskUserQuestion allow requires valid updatedInput object")
			}
			if len(trimmedPerms) > 0 {
				return nil, fmt.Errorf("updatedPermissions is only allowed for ExitPlanMode")
			}
			d.UpdatedInput = trimmedInput
		case "ExitPlanMode":
			if len(trimmedInput) == 0 || trimmedInput[0] != '{' || !json.Valid(trimmedInput) {
				return nil, fmt.Errorf("ExitPlanMode allow requires valid updatedInput object")
			}
			d.UpdatedInput = trimmedInput
			if len(trimmedPerms) > 0 {
				cleanPerms, err := ValidateExitPlanUpdatedPermissions(trimmedPerms)
				if err != nil {
					return nil, err
				}
				d.UpdatedPermissions = cleanPerms
			}
		default:
			if len(trimmedInput) > 0 {
				return nil, fmt.Errorf("updatedInput is only allowed for AskUserQuestion and ExitPlanMode")
			}
			if len(trimmedPerms) > 0 {
				return nil, fmt.Errorf("updatedPermissions is only allowed for ExitPlanMode")
			}
		}
		return marshalCompactNoEscape(permissionHookResponse{
			HookSpecificOutput: hookSpecificOutputPayload{
				HookEventName: "PermissionRequest",
				Decision:      d,
			},
		})
	case PermissionBehaviorDeny:
		if len(trimmedInput) > 0 {
			return nil, fmt.Errorf("updatedInput is not allowed for deny")
		}
		if len(trimmedPerms) > 0 {
			return nil, fmt.Errorf("updatedPermissions is not allowed for deny")
		}
		d := hookDecisionPayload{
			Behavior: PermissionBehaviorDeny,
			Message:  strings.TrimSpace(message),
		}
		return marshalCompactNoEscape(permissionHookResponse{
			HookSpecificOutput: hookSpecificOutputPayload{
				HookEventName: "PermissionRequest",
				Decision:      d,
			},
		})
	default:
		return nil, fmt.Errorf("invalid permission behavior %q", behavior)
	}
}

func marshalCompactNoEscape(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")), nil
}
