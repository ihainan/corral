package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
)

const exitPlanChoiceKeepPlanning = "keep_planning"

// enrichPlanPermissionRequests populates session-observed optional modes
// ("bypassPermissions", "auto") on pending ExitPlanMode requests when the
// Claude session transcript already showed those modes earlier in the session.
// Caller must hold st.mu (same contract as attachConversationPermission).
func enrichPlanPermissionRequests(st *convoState, reqs []convoPermissionRequest) {
	if st == nil || len(reqs) == 0 {
		return
	}
	hasPlan := false
	for i := range reqs {
		if reqs[i].ToolName == "ExitPlanMode" {
			hasPlan = true
			break
		}
	}
	if !hasPlan {
		return
	}
	seen := sessionPlanModes(st)
	if len(seen) == 0 {
		return
	}
	for i := range reqs {
		if reqs[i].ToolName != "ExitPlanMode" {
			continue
		}
		reqs[i].AvailableModes = append([]string(nil), seen...)
	}
}

// sessionPlanModes: the optional modes ("auto", "bypassPermissions") this Claude session has shown it can use (its
// transcript, or the mode it runs in). Caller holds st.mu.
func sessionPlanModes(st *convoState) []string {
	if st == nil {
		return nil
	}
	var seen []string
	if cl, ok := st.parser.(*convo.Claude); ok && cl != nil {
		seen = cl.SeenOptionalModes()
	}
	if len(seen) == 0 {
		if m := st.meta().Mode; m == proto.PermissionModeAuto || m == proto.PermissionModeBypassPermissions {
			seen = []string{m}
		}
	}
	return seen
}

// planModeOffered: whether an approval may switch to canonMode. acceptEdits and default are always on the terminal's
// dialog; auto and bypassPermissions only when Claude Code suggested them for this request or the session has used them,
// so the web never grants a mode the terminal would not have offered.
func planModeOffered(canonMode string, req proto.PermissionRequestInfo, sessionModes []string) bool {
	if canonMode != proto.PermissionModeAuto && canonMode != proto.PermissionModeBypassPermissions {
		return true
	}
	for _, m := range append(proto.ExtractSuggestedPlanModes(req.PermissionSuggestions), sessionModes...) {
		if c, ok := proto.NormalizeExitPlanMode(m); ok && c == canonMode {
			return true
		}
	}
	return false
}

// exitPlanAuditChoice returns the normalized audit choice label for an
// ExitPlanMode decision ("acceptEdits", "default", "auto", "bypassPermissions",
// or "keep_planning"), or "" for other tools or invalid inputs.
func exitPlanAuditChoice(toolName, behavior, mode string) string {
	if toolName != "ExitPlanMode" {
		return ""
	}
	switch strings.TrimSpace(behavior) {
	case proto.PermissionBehaviorDeny:
		return exitPlanChoiceKeepPlanning
	case proto.PermissionBehaviorAllow:
		if canon, ok := proto.NormalizeExitPlanMode(mode); ok {
			return canon
		}
		return ""
	default:
		return ""
	}
}

// formatExitPlanDecision validates an ExitPlanMode answer and builds
// PermissionDecideParams with updatedInput (the original input object) +
// session-scoped setMode updatedPermissions for allow, or deny + optional
// feedback message for keep_planning.
func formatExitPlanDecision(req proto.PermissionRequestInfo, behavior, message, mode string, sessionModes []string) (proto.PermissionDecideParams, string, error) {
	behavior = strings.TrimSpace(behavior)
	switch behavior {
	case proto.PermissionBehaviorDeny:
		if strings.TrimSpace(mode) != "" {
			return proto.PermissionDecideParams{}, "", fmt.Errorf("mode is only allowed for ExitPlanMode allow")
		}
		if !utf8.ValidString(message) {
			return proto.PermissionDecideParams{}, "", fmt.Errorf("invalid message encoding")
		}
		msg := strings.TrimSpace(message)
		if utf8.RuneCountInString(msg) > maxPermDenyMessage {
			return proto.PermissionDecideParams{}, "", fmt.Errorf("deny message too long")
		}
		return proto.PermissionDecideParams{
			ID:       req.ID,
			Behavior: proto.PermissionBehaviorDeny,
			Message:  msg,
		}, exitPlanChoiceKeepPlanning, nil

	case proto.PermissionBehaviorAllow:
		canonMode, ok := proto.NormalizeExitPlanMode(mode)
		if !ok {
			return proto.PermissionDecideParams{}, "", fmt.Errorf("ExitPlanMode allow requires mode (acceptEdits, default, auto, or bypassPermissions)")
		}
		if !planModeOffered(canonMode, req, sessionModes) {
			return proto.PermissionDecideParams{}, "", fmt.Errorf("mode %s is not offered for this plan", canonMode)
		}
		updatedInput := bytes.TrimSpace(req.ToolInput)
		if len(updatedInput) == 0 || bytes.Equal(updatedInput, []byte("null")) {
			updatedInput = json.RawMessage(`{}`)
		} else {
			if updatedInput[0] != '{' || !json.Valid(updatedInput) {
				return proto.PermissionDecideParams{}, "", fmt.Errorf("invalid ExitPlanMode tool_input")
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, updatedInput); err != nil {
				return proto.PermissionDecideParams{}, "", fmt.Errorf("invalid ExitPlanMode tool_input")
			}
			updatedInput = json.RawMessage(compact.Bytes())
		}
		updatedPerms, err := proto.BuildExitPlanSetModePermissions(canonMode)
		if err != nil {
			return proto.PermissionDecideParams{}, "", err
		}
		return proto.PermissionDecideParams{
			ID:                 req.ID,
			Behavior:           proto.PermissionBehaviorAllow,
			UpdatedInput:       updatedInput,
			UpdatedPermissions: updatedPerms,
		}, canonMode, nil

	default:
		return proto.PermissionDecideParams{}, "", fmt.Errorf("behavior must be allow or deny")
	}
}
