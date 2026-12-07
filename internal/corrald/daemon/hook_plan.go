//go:build linux

package daemon

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/corrald/proto"
)

// maxExitPlanHookStdinBytes bounds stdin for ExitPlanMode hooks so oversized
// plans (>256 KiB tool_input) can still register their head for Corral while
// keeping memory bounded and restoring the original tool_input on approval.
const maxExitPlanHookStdinBytes = 2 << 20

const maxExitPlanFilePathBytes = 4096

func isExitPlanToolInputValid(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return true
	}
	return trimmed[0] == '{' && json.Valid(trimmed)
}

type exitPlanWireInput struct {
	Plan         string `json:"plan,omitempty"`
	PlanFilePath string `json:"planFilePath,omitempty"`
}

func encodeExitPlanWireInput(plan, planFilePath string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(exitPlanWireInput{
		Plan:         plan,
		PlanFilePath: planFilePath,
	}); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// prepareExitPlanToolInput validates ExitPlanMode tool_input and, if it exceeds
// limit (256 KiB), truncates tool_input.plan to a clean UTF-8 head that fits
// within limit while returning the original compact tool_input so the hook can
// restore it into updatedInput if the user approves.
func prepareExitPlanToolInput(raw json.RawMessage, limit int) (wireInput json.RawMessage, origInput json.RawMessage, truncated bool, ok bool) {
	if limit <= 0 {
		return nil, nil, false, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		empty := json.RawMessage(`{}`)
		return empty, empty, false, true
	}
	if trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, nil, false, false
	}
	origCompact := compactRaw(trimmed)
	if len(origCompact) <= limit {
		return origCompact, origCompact, false, true
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(origCompact, &fields); err != nil {
		return nil, nil, false, false
	}
	var plan string
	if rawPlan, exists := fields["plan"]; exists {
		if err := json.Unmarshal(rawPlan, &plan); err != nil {
			return nil, nil, false, false
		}
	}
	if plan == "" {
		return nil, nil, false, false
	}
	var planFilePath string
	if rawPath, exists := fields["planFilePath"]; exists {
		var p string
		if err := json.Unmarshal(rawPath, &p); err == nil && len(p) <= maxExitPlanFilePathBytes {
			planFilePath = p
		}
	}

	// Ensure at least the wrapper fits within limit.
	base, err := encodeExitPlanWireInput("", planFilePath)
	if err != nil || len(base) > limit {
		planFilePath = ""
		base, err = encodeExitPlanWireInput("", "")
		if err != nil || len(base) > limit {
			return nil, nil, false, false
		}
	}

	// Binary search the longest byte prefix of plan whose JSON encoding fits.
	lo, hi := 0, len(plan)
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		cutIdx := trimUTF8PrefixEnd(plan, mid)
		b, encErr := encodeExitPlanWireInput(plan[:cutIdx], planFilePath)
		if encErr == nil && len(b) <= limit {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	cutIdx := trimUTF8PrefixEnd(plan, lo)
	if cutIdx <= 0 {
		return nil, nil, false, false
	}
	// Prefer ending on a newline near the cut so Markdown lines stay intact.
	if nl := strings.LastIndexByte(plan[:cutIdx], '\n'); nl > cutIdx/2 && cutIdx-nl <= 256 {
		cutIdx = nl
	}
	out, err := encodeExitPlanWireInput(plan[:cutIdx], planFilePath)
	if err != nil || len(out) > limit {
		return nil, nil, false, false
	}
	return json.RawMessage(out), origCompact, true, true
}

func trimUTF8PrefixEnd(s string, maxBytes int) int {
	if maxBytes <= 0 {
		return 0
	}
	if maxBytes >= len(s) {
		return len(s)
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return maxBytes
}

// restoreExitPlanUpdatedInput replaces hookSpecificOutput.decision.updatedInput
// with origToolInput when an oversized ExitPlanMode request was approved, so
// Claude Code receives the unmodified plan input object.
func restoreExitPlanUpdatedInput(hookOutput, origToolInput json.RawMessage) json.RawMessage {
	orig := bytes.TrimSpace(origToolInput)
	if len(orig) == 0 || orig[0] != '{' || !json.Valid(orig) {
		return hookOutput
	}
	var resp struct {
		HookSpecificOutput struct {
			HookEventName string `json:"hookEventName"`
			Decision      struct {
				Behavior           string          `json:"behavior"`
				Message            string          `json:"message,omitempty"`
				UpdatedInput       json.RawMessage `json:"updatedInput,omitempty"`
				UpdatedPermissions json.RawMessage `json:"updatedPermissions,omitempty"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(hookOutput, &resp); err != nil {
		return hookOutput
	}
	if resp.HookSpecificOutput.Decision.Behavior != proto.PermissionBehaviorAllow {
		return hookOutput
	}
	resp.HookSpecificOutput.Decision.UpdatedInput = orig
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(resp); err != nil {
		return hookOutput
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n"))
}

func boundedPermissionSuggestions(raw json.RawMessage) json.RawMessage {
	c := compactRaw(raw)
	if len(c) == 0 || len(c) > proto.MaxPermissionSuggestionsBytes || !json.Valid(c) {
		return nil
	}
	return c
}
