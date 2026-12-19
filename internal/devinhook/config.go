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

// IsCorralHookCommandForEvent reports whether a Devin hook command string
// verbatim-matches Corral's exact generated command template for eventName
// (P1-09: never matches user-customized commands that merely embed substrings).
func IsCorralHookCommandForEvent(cmd, eventName string) bool {
	var subcmd string
	switch eventName {
	case EventPermissionRequest:
		subcmd = SubcommandPermissionRequest
	case EventPostToolUse:
		subcmd = SubcommandPostToolUse
	default:
		return false
	}
	binPath := extractBinPathFromCommand(cmd)
	if binPath == "" {
		return false
	}
	expected, err := BuildHookCommand(binPath, subcmd)
	if err != nil {
		return false
	}
	return cmd == expected
}

// IsCorralHookCommand reports whether a Devin hook command string verbatim-matches
// Corral's exact generated command template for either PermissionRequest or PostToolUse.
func IsCorralHookCommand(cmd string) bool {
	return IsCorralHookCommandForEvent(cmd, EventPermissionRequest) ||
		IsCorralHookCommandForEvent(cmd, EventPostToolUse)
}

// isStandardOrcaHookPath checks that p is an absolute path ending strictly in
// ~/.orca/agent-hooks/devin-hook.sh under a standard home directory
// (/home/<user>, /Users/<user>, or /root), never an arbitrary user directory (P1-09).
func isStandardOrcaHookPath(p string) bool {
	if !strings.HasSuffix(p, "/.orca/agent-hooks/devin-hook.sh") {
		return false
	}
	home := strings.TrimSuffix(p, "/.orca/agent-hooks/devin-hook.sh")
	if home == "/root" {
		return true
	}
	for _, base := range []string{"/home/", "/Users/"} {
		if strings.HasPrefix(home, base) {
			user := strings.TrimPrefix(home, base)
			if user != "" && !strings.Contains(user, "/") && user != "." && user != ".." {
				return true
			}
		}
	}
	return false
}

// IsKnownNonRewritingHookCommand reports whether a third-party PermissionRequest
// hook command verbatim-matches Orca's verified read-only devin-hook.sh template
// (P1-09: rejects any modified, chained, or non-standard-path script so web Allow
// is never opened alongside potentially input-rewriting hooks).
func IsKnownNonRewritingHookCommand(cmd string) bool {
	const prefix = `if [ -n "${ORCA_PANE_KEY-}${ORCA_AGENT_PANE-}" ] && [ -f `
	if !strings.HasPrefix(cmd, prefix) {
		return false
	}
	rest := cmd[len(prefix):]
	if len(rest) == 0 || rest[0] != '\'' {
		return false
	}
	// Extract single-quoted POSIX path.
	end := strings.Index(rest[1:], "' ]")
	if end <= 0 {
		return false
	}
	rawQuoted := rest[:end+2]
	hookPath := strings.ReplaceAll(rest[1:end+1], `'\''`, `'`)
	cleanPath, err := ValidateBinPath(hookPath)
	if err != nil {
		return false
	}
	if !isStandardOrcaHookPath(cleanPath) {
		return false
	}
	if quotePOSIXSingle(cleanPath) != rawQuoted {
		return false
	}
	expected := fmt.Sprintf(
		`if [ -n "${ORCA_PANE_KEY-}${ORCA_AGENT_PANE-}" ] && [ -f %s ] && [ -r %s ] && [ -x %s ]; then /bin/sh %s; else { command -p cat 2>/dev/null || cat; } >/dev/null 2>&1 || :; fi`,
		rawQuoted, rawQuoted, rawQuoted, rawQuoted,
	)
	return cmd == expected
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
// unknown keys verbatim. When exists is false and raw is empty/nil, returns an
// empty object; when exists is true and raw is empty/whitespace, returns
// ErrInvalidConfig (P2-02: never silently overwrite a truncated/empty existing file).
func parseRootObject(raw []byte, exists bool) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if exists {
			return nil, fmt.Errorf("%w: existing config.json is empty", ErrInvalidConfig)
		}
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

func parseHookItem(rawItem json.RawMessage) (hookType, cmd string, timeout int, ok bool) {
	var item struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	if err := json.Unmarshal(rawItem, &item); err != nil {
		return "", "", 0, false
	}
	// Strict raw type match without TrimSpace (Round 3 §7 / P1-09).
	return item.Type, item.Command, item.Timeout, true
}

// isConfirmedCorralItem unifies Inspect, Install, and Uninstall ownership checks:
// requires raw type == "command", verbatim BuildHookCommand match, AND standard
// timeout == HookTimeoutSec (720) so customized entries are preserved and treated
// as unknown hooks (Round 3 §7 / P1-09).
func isConfirmedCorralItem(rawItem json.RawMessage, eventName string) (cmd string, timeout int, ok bool) {
	ht, c, to, parsed := parseHookItem(rawItem)
	if !parsed || ht != "command" || to != HookTimeoutSec {
		return "", 0, false
	}
	if !IsCorralHookCommandForEvent(c, eventName) {
		return "", 0, false
	}
	return c, to, true
}

// Inspect reads raw config.json bytes (nil means file does not exist; non-nil
// empty/whitespace bytes means an existing empty file and returns StateInvalid).
func Inspect(raw []byte) InspectResult {
	return InspectFile(raw, raw != nil)
}

// InspectFile reads raw config.json bytes with explicit file-existence flag and
// reports Corral hook installation state, Orca coexistence, and whether any
// other potentially input-rewriting PermissionRequest hooks exist (v4 二.7, P1-09, P2-02).
func InspectFile(raw []byte, exists bool) InspectResult {
	root, err := parseRootObject(raw, exists)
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
			if cmd, _, isOwn := isConfirmedCorralItem(item, EventPermissionRequest); isOwn {
				res.PermissionRequestHasOwn = true
				if res.BinPath == "" {
					res.BinPath = extractBinPathFromCommand(cmd)
				}
				continue
			}
			ht, cmd, _, ok := parseHookItem(item)
			if !ok || ht != "command" {
				// Non-command or unparseable PermissionRequest hook fails closed (P1-09).
				res.HasOtherPermissionHooks = true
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
			if _, _, isOwn := isConfirmedCorralItem(item, EventPostToolUse); isOwn {
				res.PostToolUseHasOwn = true
				continue
			}
			ht, cmd, _, ok := parseHookItem(item)
			if !ok || ht != "command" {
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

// filterOutCorralFromEvent removes ONLY confirmed Corral hook entries (exact
// template match + type=="command") for eventName while preserving all user,
// customized, and Orca entries verbatim (P1-09).
func filterOutCorralFromEvent(groups []json.RawMessage, eventName string) ([]json.RawMessage, bool, error) {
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
			if _, _, isOwn := isConfirmedCorralItem(item, eventName); isOwn {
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

func isExactCorralEntryPresent(groups []json.RawMessage, eventName, wantCmd string) (exactCount int, otherCorralCount int) {
	for _, rawGrp := range groups {
		grpMap, inner, ok := extractGroupHooks(rawGrp)
		if !ok {
			continue
		}
		for _, item := range inner {
			cmd, timeout, isOwn := isConfirmedCorralItem(item, eventName)
			if !isOwn {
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
// ~/.config/devin/config.json bytes (nil means file does not exist; non-nil
// empty/whitespace bytes fails with ErrInvalidConfig).
func Install(raw []byte, binPath string) (out []byte, changed bool, err error) {
	return InstallFile(raw, raw != nil, binPath)
}

// InstallFile merges Corral's PermissionRequest and PostToolUse hooks with an
// explicit file-existence flag (P2-02).
func InstallFile(raw []byte, exists bool, binPath string) (out []byte, changed bool, err error) {
	prCmd, err := BuildHookCommand(binPath, SubcommandPermissionRequest)
	if err != nil {
		return nil, false, err
	}
	ptCmd, err := BuildHookCommand(binPath, SubcommandPostToolUse)
	if err != nil {
		return nil, false, err
	}

	root, err := parseRootObject(raw, exists)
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

	prExact, prOther := isExactCorralEntryPresent(prGroups, EventPermissionRequest, prCmd)
	ptExact, ptOther := isExactCorralEntryPresent(ptGroups, EventPostToolUse, ptCmd)
	if prExact == 1 && prOther == 0 && ptExact == 1 && ptOther == 0 {
		return raw, false, nil
	}

	prClean, _, err := filterOutCorralFromEvent(prGroups, EventPermissionRequest)
	if err != nil {
		return nil, false, err
	}
	ptClean, _, err := filterOutCorralFromEvent(ptGroups, EventPostToolUse)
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
// ~/.config/devin/config.json bytes (nil means file does not exist; non-nil
// empty/whitespace bytes fails with ErrInvalidConfig).
func Uninstall(raw []byte) (out []byte, changed bool, err error) {
	return UninstallFile(raw, raw != nil)
}

// UninstallFile removes ONLY confirmed Corral hook entries with an explicit
// file-existence flag (P2-02).
func UninstallFile(raw []byte, exists bool) (out []byte, changed bool, err error) {
	if !exists && len(bytes.TrimSpace(raw)) == 0 {
		return raw, false, nil
	}
	root, err := parseRootObject(raw, exists)
	if err != nil {
		return nil, false, err
	}
	hooks, err := parseHooksObject(root)
	if err != nil {
		return nil, false, err
	}

	anyRemoved := false
	for _, ev := range []string{EventPermissionRequest, EventPostToolUse} {
		rawEv, hasEv := hooks[ev]
		if !hasEv {
			continue
		}
		groups, err := parseEventGroups(rawEv)
		if err != nil {
			return nil, false, err
		}
		kept, removed, err := filterOutCorralFromEvent(groups, ev)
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
