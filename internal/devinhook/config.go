package devinhook

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// HookTimeoutSec is the verified Devin CLI hook timeout in seconds (v5 §1, §3).
	HookTimeoutSec = 720

	// EnvLaunchToken is injected by Corral into Devin's process environment on launch.
	EnvLaunchToken = "CORRAL_DEVIN_LAUNCH"
	// EnvSocketPath is injected by Corral into Devin's process environment on launch.
	EnvSocketPath = "CORRAL_DEVIN_SOCK"

	// SubcommandPermissionRequest is the corrald hook subcommand for Devin PermissionRequest.
	SubcommandPermissionRequest = "devin-permission-request"
	// SubcommandPostToolUse is the corrald hook subcommand for Devin PostToolUse.
	SubcommandPostToolUse = "devin-post-tool-use"

	// EventPermissionRequest is the Devin hook event name for permission requests.
	EventPermissionRequest = "PermissionRequest"
	// EventPostToolUse is the Devin hook event name for post-tool-use notifications.
	EventPostToolUse = "PostToolUse"

	// ConfigRelPath is the user-level Devin CLI configuration path relative to $HOME.
	ConfigRelPath = ".config/devin/config.json"
)

var (
	// ErrInvalidConfig is returned when ~/.config/devin/config.json is not valid JSON
	// or has a non-object root / non-object hooks field. Installation must stop without writing.
	ErrInvalidConfig = errors.New("devin config.json is not valid JSON")
	// ErrInvalidBinPath is returned when corrald binary path is empty, relative, or unsafe.
	ErrInvalidBinPath = errors.New("corrald binary path must be a clean absolute path")
)

// State describes the installation state of Corral's Devin approval hooks in config.json.
type State string

const (
	StateOff     State = "off"
	StateOn      State = "on"
	StatePartial State = "partial"
	StateInvalid State = "invalid"
)

// InspectResult summarizes the parsed state of ~/.config/devin/config.json.
type InspectResult struct {
	State                   State    `json:"state"`
	PermissionRequestHasOwn bool     `json:"permission_request_has_own"`
	PostToolUseHasOwn       bool     `json:"post_tool_use_has_own"`
	HasOrcaHook             bool     `json:"has_orca_hook"`
	HasOtherPermissionHooks bool     `json:"has_other_permission_hooks"`
	OtherPermissionCommands []string `json:"other_permission_commands,omitempty"`
	BinPath                 string   `json:"bin_path,omitempty"`
	ParseError              string   `json:"parse_error,omitempty"`
}

// ValidateBinPath checks that binPath is a clean absolute path with no control
// characters or shell-breaking newlines/NULs.
func ValidateBinPath(binPath string) (string, error) {
	p := strings.TrimSpace(binPath)
	if p == "" || !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\x00\r\n") {
		return "", ErrInvalidBinPath
	}
	cleaned := filepath.Clean(p)
	if cleaned == "/" || !strings.HasPrefix(cleaned, "/") {
		return "", ErrInvalidBinPath
	}
	return cleaned, nil
}

func quotePOSIXSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// BuildHookCommand constructs the POSIX /bin/sh command written into Devin's
// config.json for either PermissionRequest or PostToolUse.
//
// Design invariants (v4 §3 二.6.3, §6.1):
//   - Hardcodes the host user's fixed corrald binary path (never read from env).
//   - Screens on CORRAL_DEVIN_LAUNCH first so non-Corral sessions drain stdin
//     and exit 0 with empty stdout immediately (matching Orca's pattern).
//   - Does not put the launch token into argv (the hook reads /proc/self/environ).
func BuildHookCommand(binPath, subcommand string) (string, error) {
	cleanBin, err := ValidateBinPath(binPath)
	if err != nil {
		return "", err
	}
	if subcommand != SubcommandPermissionRequest && subcommand != SubcommandPostToolUse {
		return "", fmt.Errorf("unsupported devin hook subcommand %q", subcommand)
	}
	qbin := quotePOSIXSingle(cleanBin)
	return fmt.Sprintf(
		`if [ -n "${%s-}" ] && [ -f %s ] && [ -r %s ] && [ -x %s ]; then %s hook %s; else { command -p cat 2>/dev/null || cat; } >/dev/null 2>&1 || :; fi`,
		EnvLaunchToken, qbin, qbin, qbin, qbin, subcommand,
	), nil
}

// IsCorralHookCommand reports whether a Devin hook command string unambiguously
// belongs to Corral's Devin approval integration.
func IsCorralHookCommand(cmd string) bool {
	if !strings.Contains(cmd, EnvLaunchToken) {
		return false
	}
	return strings.Contains(cmd, "hook "+SubcommandPermissionRequest) ||
		strings.Contains(cmd, "hook "+SubcommandPostToolUse)
}

// IsKnownNonRewritingHookCommand reports whether a third-party PermissionRequest
// hook command is a known read-only/non-rewriting hook (currently Orca's
// devin-hook.sh, which observes events without modifying tool_input).
func IsKnownNonRewritingHookCommand(cmd string) bool {
	if strings.Contains(cmd, "ORCA_PANE_KEY") && strings.Contains(cmd, "devin-hook.sh") {
		return true
	}
	if strings.Contains(cmd, "ORCA_AGENT_PANE") && strings.Contains(cmd, "devin-hook.sh") {
		return true
	}
	return false
}

// Snippet returns the human-readable JSON snippet shown in the consent dialog.
func Snippet(binPath string) (string, error) {
	prCmd, err := BuildHookCommand(binPath, SubcommandPermissionRequest)
	if err != nil {
		return "", err
	}
	ptCmd, err := BuildHookCommand(binPath, SubcommandPostToolUse)
	if err != nil {
		return "", err
	}
	doc := map[string]any{
		"hooks": map[string]any{
			EventPermissionRequest: []map[string]any{
				{
					"hooks": []map[string]any{
						{
							"type":    "command",
							"command": prCmd,
							"timeout": HookTimeoutSec,
						},
					},
				},
			},
			EventPostToolUse: []map[string]any{
				{
					"hooks": []map[string]any{
						{
							"type":    "command",
							"command": ptCmd,
							"timeout": HookTimeoutSec,
						},
					},
				},
			},
		},
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// parseRootObject parses raw config.json into a top-level map while preserving
// unknown keys verbatim. Empty or nil raw means no file exists yet (empty object).
func parseRootObject(raw []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return make(map[string]json.RawMessage), nil
	}
	if trimmed[0] != '{' {
		return nil, fmt.Errorf("%w: root must be a JSON object", ErrInvalidConfig)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	if root == nil {
		return nil, fmt.Errorf("%w: root is null", ErrInvalidConfig)
	}
	return root, nil
}

func parseHooksObject(root map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	rawHooks, ok := root["hooks"]
	if !ok || len(bytes.TrimSpace(rawHooks)) == 0 {
		return make(map[string]json.RawMessage), nil
	}
	trimmed := bytes.TrimSpace(rawHooks)
	if bytes.Equal(trimmed, []byte("null")) {
		return make(map[string]json.RawMessage), nil
	}
	if trimmed[0] != '{' {
		return nil, fmt.Errorf("%w: hooks must be a JSON object", ErrInvalidConfig)
	}
	var hooks map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &hooks); err != nil {
		return nil, fmt.Errorf("%w: invalid hooks object: %v", ErrInvalidConfig, err)
	}
	if hooks == nil {
		hooks = make(map[string]json.RawMessage)
	}
	return hooks, nil
}

func parseEventGroups(rawEvent json.RawMessage) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(rawEvent)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] != '[' {
		return nil, fmt.Errorf("%w: hook event value must be an array", ErrInvalidConfig)
	}
	var groups []json.RawMessage
	if err := json.Unmarshal(trimmed, &groups); err != nil {
		return nil, fmt.Errorf("%w: invalid hook event array: %v", ErrInvalidConfig, err)
	}
	return groups, nil
}

func extractGroupHooks(rawGroup json.RawMessage) (map[string]json.RawMessage, []json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(rawGroup)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, nil, false
	}
	var grp map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &grp); err != nil || grp == nil {
		return nil, nil, false
	}
	rawInner, ok := grp["hooks"]
	if !ok {
		return grp, nil, false
	}
	var inner []json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(rawInner), &inner); err != nil {
		return grp, nil, false
	}
	return grp, inner, true
}

func parseHookCommand(rawItem json.RawMessage) (string, int, bool) {
	var item struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	if err := json.Unmarshal(rawItem, &item); err != nil {
		return "", 0, false
	}
	return item.Command, item.Timeout, true
}

// Inspect reads raw config.json bytes (nil/empty if file does not exist) and
// reports Corral hook installation state, Orca coexistence, and whether any
// other potentially input-rewriting PermissionRequest hooks exist (v4 二.7).
func Inspect(raw []byte) InspectResult {
	root, err := parseRootObject(raw)
	if err != nil {
		return InspectResult{State: StateInvalid, ParseError: err.Error()}
	}
	hooks, err := parseHooksObject(root)
	if err != nil {
		return InspectResult{State: StateInvalid, ParseError: err.Error()}
	}

	res := InspectResult{State: StateOff}

	prGroups, err := parseEventGroups(hooks[EventPermissionRequest])
	if err != nil {
		return InspectResult{State: StateInvalid, ParseError: err.Error()}
	}
	for _, rawGrp := range prGroups {
		_, inner, ok := extractGroupHooks(rawGrp)
		if !ok {
			// Unknown structure inside PermissionRequest counts as other hook (fail closed).
			res.HasOtherPermissionHooks = true
			continue
		}
		for _, item := range inner {
			cmd, _, ok := parseHookCommand(item)
			if !ok {
				res.HasOtherPermissionHooks = true
				continue
			}
			if IsCorralHookCommand(cmd) {
				res.PermissionRequestHasOwn = true
				if res.BinPath == "" {
					res.BinPath = extractBinPathFromCommand(cmd)
				}
				continue
			}
			if IsKnownNonRewritingHookCommand(cmd) {
				res.HasOrcaHook = true
				continue
			}
			if strings.TrimSpace(cmd) != "" {
				res.HasOtherPermissionHooks = true
				if len(res.OtherPermissionCommands) < 8 {
					res.OtherPermissionCommands = append(res.OtherPermissionCommands, clipCmdSummary(cmd, 120))
				}
			}
		}
	}

	ptGroups, err := parseEventGroups(hooks[EventPostToolUse])
	if err != nil {
		return InspectResult{State: StateInvalid, ParseError: err.Error()}
	}
	for _, rawGrp := range ptGroups {
		_, inner, ok := extractGroupHooks(rawGrp)
		if !ok {
			continue
		}
		for _, item := range inner {
			cmd, _, ok := parseHookCommand(item)
			if !ok {
				continue
			}
			if IsCorralHookCommand(cmd) {
				res.PostToolUseHasOwn = true
				continue
			}
			if IsKnownNonRewritingHookCommand(cmd) {
				res.HasOrcaHook = true
			}
		}
	}

	switch {
	case res.PermissionRequestHasOwn && res.PostToolUseHasOwn:
		res.State = StateOn
	case res.PermissionRequestHasOwn || res.PostToolUseHasOwn:
		res.State = StatePartial
	default:
		res.State = StateOff
	}
	return res
}

func extractBinPathFromCommand(cmd string) string {
	// Expected pattern: ... && [ -f '<bin>' ] ...
	const marker = "[ -f '"
	idx := strings.Index(cmd, marker)
	if idx < 0 {
		return ""
	}
	rest := cmd[idx+len(marker):]
	end := strings.Index(rest, "' ]")
	if end <= 0 {
		return ""
	}
	return strings.ReplaceAll(rest[:end], `'\''`, `'`)
}

func clipCmdSummary(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

func buildCorralGroup(cmd string) (json.RawMessage, error) {
	grp := map[string]any{
		"hooks": []map[string]any{
			{
				"type":    "command",
				"command": cmd,
				"timeout": HookTimeoutSec,
			},
		},
	}
	b, err := json.Marshal(grp)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

// filterOutCorralFromEvent removes ONLY confirmed Corral hook entries from an
// event's group list while preserving all user and Orca entries verbatim.
func filterOutCorralFromEvent(groups []json.RawMessage) ([]json.RawMessage, bool, error) {
	out := make([]json.RawMessage, 0, len(groups))
	removedAny := false
	for _, rawGrp := range groups {
		grpMap, inner, ok := extractGroupHooks(rawGrp)
		if !ok {
			out = append(out, rawGrp)
			continue
		}
		keptInner := make([]json.RawMessage, 0, len(inner))
		groupModified := false
		for _, item := range inner {
			cmd, _, itemOK := parseHookCommand(item)
			if itemOK && IsCorralHookCommand(cmd) {
				removedAny = true
				groupModified = true
				continue
			}
			keptInner = append(keptInner, item)
		}
		if !groupModified {
			out = append(out, rawGrp)
			continue
		}
		// If the group had only Corral hooks and no other keys, drop the whole group.
		if len(keptInner) == 0 && len(grpMap) == 1 {
			continue
		}
		newInner, err := json.Marshal(keptInner)
		if err != nil {
			return nil, false, err
		}
		grpMap["hooks"] = json.RawMessage(newInner)
		newGrp, err := marshalOrderedMap(grpMap)
		if err != nil {
			return nil, false, err
		}
		out = append(out, newGrp)
	}
	return out, removedAny, nil
}

func isExactCorralEntryPresent(groups []json.RawMessage, wantCmd string) (exactCount int, otherCorralCount int) {
	for _, rawGrp := range groups {
		grpMap, inner, ok := extractGroupHooks(rawGrp)
		if !ok {
			continue
		}
		for _, item := range inner {
			cmd, timeout, itemOK := parseHookCommand(item)
			if !itemOK || !IsCorralHookCommand(cmd) {
				continue
			}
			if cmd == wantCmd && timeout == HookTimeoutSec && len(grpMap) == 1 && len(inner) == 1 {
				exactCount++
			} else {
				otherCorralCount++
			}
		}
	}
	return exactCount, otherCorralCount
}

// Install merges Corral's PermissionRequest and PostToolUse hooks into raw
// ~/.config/devin/config.json bytes.
//
// Invariants:
//   - Fails with ErrInvalidConfig if raw is non-empty and unparseable.
//   - Preserves all unrelated top-level keys and all user/Orca hook entries.
//   - Idempotent: returns changed=false when the exact Corral entries are already present.
func Install(raw []byte, binPath string) (out []byte, changed bool, err error) {
	prCmd, err := BuildHookCommand(binPath, SubcommandPermissionRequest)
	if err != nil {
		return nil, false, err
	}
	ptCmd, err := BuildHookCommand(binPath, SubcommandPostToolUse)
	if err != nil {
		return nil, false, err
	}

	root, err := parseRootObject(raw)
	if err != nil {
		return nil, false, err
	}
	hooks, err := parseHooksObject(root)
	if err != nil {
		return nil, false, err
	}

	prGroups, err := parseEventGroups(hooks[EventPermissionRequest])
	if err != nil {
		return nil, false, err
	}
	ptGroups, err := parseEventGroups(hooks[EventPostToolUse])
	if err != nil {
		return nil, false, err
	}

	prExact, prOther := isExactCorralEntryPresent(prGroups, prCmd)
	ptExact, ptOther := isExactCorralEntryPresent(ptGroups, ptCmd)
	if prExact == 1 && prOther == 0 && ptExact == 1 && ptOther == 0 {
		return raw, false, nil
	}

	prClean, _, err := filterOutCorralFromEvent(prGroups)
	if err != nil {
		return nil, false, err
	}
	ptClean, _, err := filterOutCorralFromEvent(ptGroups)
	if err != nil {
		return nil, false, err
	}

	prCorral, err := buildCorralGroup(prCmd)
	if err != nil {
		return nil, false, err
	}
	ptCorral, err := buildCorralGroup(ptCmd)
	if err != nil {
		return nil, false, err
	}

	prClean = append(prClean, prCorral)
	ptClean = append(ptClean, ptCorral)

	prBytes, err := json.Marshal(prClean)
	if err != nil {
		return nil, false, err
	}
	ptBytes, err := json.Marshal(ptClean)
	if err != nil {
		return nil, false, err
	}
	hooks[EventPermissionRequest] = json.RawMessage(prBytes)
	hooks[EventPostToolUse] = json.RawMessage(ptBytes)

	hooksBytes, err := marshalOrderedMap(hooks)
	if err != nil {
		return nil, false, err
	}
	root["hooks"] = hooksBytes

	pretty, err := formatRootJSON(root)
	if err != nil {
		return nil, false, err
	}
	return pretty, true, nil
}

// Uninstall removes ONLY confirmed Corral hook entries from raw
// ~/.config/devin/config.json bytes, preserving all user and Orca entries and
// all unrelated top-level keys. Returns changed=false when no Corral entry existed.
func Uninstall(raw []byte) (out []byte, changed bool, err error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return raw, false, nil
	}
	root, err := parseRootObject(raw)
	if err != nil {
		return nil, false, err
	}
	hooks, err := parseHooksObject(root)
	if err != nil {
		return nil, false, err
	}

	anyRemoved := false
	for _, ev := range []string{EventPermissionRequest, EventPostToolUse} {
		rawEv, exists := hooks[ev]
		if !exists {
			continue
		}
		groups, err := parseEventGroups(rawEv)
		if err != nil {
			return nil, false, err
		}
		kept, removed, err := filterOutCorralFromEvent(groups)
		if err != nil {
			return nil, false, err
		}
		if !removed {
			continue
		}
		anyRemoved = true
		if len(kept) == 0 {
			delete(hooks, ev)
		} else {
			b, err := json.Marshal(kept)
			if err != nil {
				return nil, false, err
			}
			hooks[ev] = json.RawMessage(b)
		}
	}

	if !anyRemoved {
		return raw, false, nil
	}

	if len(hooks) == 0 {
		delete(root, "hooks")
	} else {
		hooksBytes, err := marshalOrderedMap(hooks)
		if err != nil {
			return nil, false, err
		}
		root["hooks"] = hooksBytes
	}

	pretty, err := formatRootJSON(root)
	if err != nil {
		return nil, false, err
	}
	return pretty, true, nil
}

func marshalOrderedMap(m map[string]json.RawMessage) (json.RawMessage, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		v := bytes.TrimSpace(m[k])
		if len(v) == 0 {
			v = []byte("null")
		}
		buf.Write(v)
	}
	buf.WriteByte('}')
	return json.RawMessage(buf.Bytes()), nil
}

func formatRootJSON(root map[string]json.RawMessage) ([]byte, error) {
	raw, err := marshalOrderedMap(root)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}
