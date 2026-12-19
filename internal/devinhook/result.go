package devinhook

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// RejectMarkerPrefix / RejectMarkerSuffix frame the >=128-bit per-request
// rejection marker appended to Devin block reasons (v5 §2).
const (
	RejectMarkerPrefix = "[corral:"
	RejectMarkerSuffix = "]"

	// RejectionMessagePrefix is the exact prefix Devin CLI writes to
	// message_nodes (role=tool) when a PermissionRequest hook returns block (v5 §1.3).
	RejectionMessagePrefix = "Tool execution was rejected: "
)

var (
	// rejectMarkerRE matches one or more internal [corral:<hex>] markers (>= 128-bit = 32 hex chars)
	// using horizontal whitespace only so multi-line messages keep their line breaks (P3-02).
	rejectMarkerRE = regexp.MustCompile(`[ \t]*\[corral:[0-9a-fA-F]{32,128}\]`)

	// backgroundOutputRE matches Devin CLI's verified background exec PostToolUse
	// output: "Command running in background with ID: <shell id>" (v5 §5.1).
	backgroundOutputRE = regexp.MustCompile(`^Command running in background with ID:\s*([^\s\r\n]+)$`)

	// trailingExitCodeRE matches Devin CLI's verified trailing exit code line at
	// the end of PostToolUse tool_response.output (v5 §1.3).
	trailingExitCodeRE = regexp.MustCompile(`(?:^|\n\n)Exit code:\s*(-?\d+)\s*$`)
)

// FormatRejectReason appends the internal [corral:<marker>] tag to the model-visible
// rejection reason. The caller must ensure marker is >= 128 bits (32+ hex chars)
// and is never written to Corral logs.
func FormatRejectReason(reason, marker string) string {
	base := strings.TrimSpace(reason)
	if base == "" {
		base = "Rejected by user in Corral"
	}
	base = StripRejectMarker(base)
	if base == "" {
		base = "Rejected by user in Corral"
	}
	m := strings.TrimSpace(marker)
	if m == "" {
		return base
	}
	return base + " " + RejectMarkerPrefix + m + RejectMarkerSuffix
}

// StripRejectMarker removes any [corral:<hex>] internal rejection marker from s
// for safe display in web cards, receipts, and conversation logs.
func StripRejectMarker(s string) string {
	if !strings.Contains(s, RejectMarkerPrefix) {
		return s
	}
	return strings.TrimSpace(rejectMarkerRE.ReplaceAllString(s, ""))
}

// MatchesRejectionRecord checks the strict v5 §2 adoption rule against a
// message_nodes row content (role=tool, matching tool_call_id):
//   - content must start with "Tool execution was rejected: "
//   - content must contain "[corral:<marker>]" for this exact request's marker
//     (minimum 32 hex chars = 128 bits).
func MatchesRejectionRecord(content, marker string) bool {
	if len(marker) < 32 {
		return false
	}
	if !strings.HasPrefix(content, RejectionMessagePrefix) {
		return false
	}
	tag := RejectMarkerPrefix + marker + RejectMarkerSuffix
	return strings.Contains(content, tag)
}

// PostToolUseOutcome represents the parsed result of a Devin PostToolUse
// tool_response payload. The tool_response.success boolean is deliberately
// NOT used as evidence of command success (v5 §1.3).
type PostToolUseOutcome struct {
	Kind         string `json:"kind"` // "completed" | "failed" | "background" | "unknown"
	ExitCode     *int   `json:"exit_code,omitempty"`
	BackgroundID string `json:"background_id,omitempty"`
}

// ParsePostToolUseResponse extracts execution semantics from Devin's PostToolUse
// tool_response JSON strictly according to v5 §1.3 & §5.1:
//   - If output (trimmed of trailing CR/LF) is exactly
//     "Command running in background with ID: <id>" -> Kind = "background".
//   - Else if output ends with "\n\nExit code: N" (or is "Exit code: N") ->
//     ExitCode = N; N == 0 -> "completed", N != 0 -> "failed".
//   - Otherwise -> Kind = "unknown".
//   - tool_response.success is NEVER treated as execution success evidence.
func ParsePostToolUseResponse(raw json.RawMessage) PostToolUseOutcome {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return PostToolUseOutcome{Kind: "unknown"}
	}
	var obj struct {
		Output json.RawMessage `json:"output"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return PostToolUseOutcome{Kind: "unknown"}
	}
	var output string
	if len(obj.Output) > 0 && obj.Output[0] == '"' {
		_ = json.Unmarshal(obj.Output, &output)
	}
	output = strings.ReplaceAll(output, "\r\n", "\n")
	trimmedOut := strings.TrimRight(output, "\n")

	// Check background execution first (v5 §5.1):
	// Output is strictly "Command running in background with ID: <id>" with no Exit code.
	if m := backgroundOutputRE.FindStringSubmatch(strings.TrimSpace(trimmedOut)); len(m) == 2 {
		return PostToolUseOutcome{
			Kind:         "background",
			BackgroundID: m[1],
		}
	}

	// Check trailing Exit code: N (v5 §1.3).
	if m := trailingExitCodeRE.FindStringSubmatch(trimmedOut); len(m) == 2 {
		if code, err := strconv.Atoi(m[1]); err == nil {
			kind := "completed"
			if code != 0 {
				kind = "failed"
			}
			return PostToolUseOutcome{
				Kind:     kind,
				ExitCode: &code,
			}
		}
	}

	return PostToolUseOutcome{Kind: "unknown"}
}

// ReconcileOutcomeWithToolCallState cross-checks a PostToolUseOutcome against
// Devin sessions.db's tool_call_state column (v5 §1.3, §2).
//   - Background stays "background".
//   - If tool_call_state is "canceled" / "cancelled" / "failed" while PostToolUse
//     had no exit code, keep "unknown" or "failed" rather than falsely claiming completed.
//   - If PostToolUse parsed Exit code: 0 and tool_call_state is "failed" / "canceled",
//     downgrade to "unknown" (evidence conflict).
//   - If PostToolUse parsed Exit code: N (N != 0), keep "failed" with ExitCode=N
//     (v5 §1.3 verified tool_call_state is "completed" even when exit code is 2!).
func ReconcileOutcomeWithToolCallState(parsed PostToolUseOutcome, toolCallState string) PostToolUseOutcome {
	state := strings.ToLower(strings.TrimSpace(toolCallState))
	if state == "" {
		return parsed
	}
	if parsed.Kind == "background" {
		return parsed
	}
	if parsed.Kind == "completed" {
		if state == "failed" || state == "canceled" || state == "cancelled" || state == "rejected" {
			// Round 3 §10: explicit conflict state with higher priority than completed
			// so authoritative sessions.db failure/cancel revokes an earlier completed claim.
			return PostToolUseOutcome{Kind: "state_conflict"}
		}
		return parsed
	}
	return parsed
}

// CanonicalJSON normalizes a JSON value with deterministic sorted object keys
// and compact formatting so two semantically identical tool_input objects
// compare equal regardless of key ordering or whitespace.
func CanonicalJSON(raw json.RawMessage) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte("{}"), nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := writeCanonical(&buf, val); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeCanonical(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if x {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		buf.WriteString(x.String())
	case string:
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		buf.Write(b)
	case []any:
		buf.WriteByte('[')
		for i, elem := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonical(buf, elem); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, err := json.Marshal(k)
			if err != nil {
				return err
			}
			buf.Write(kb)
			buf.WriteByte(':')
			if err := writeCanonical(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		buf.Write(b)
	}
	return nil
}

// ToolInputMatches reports whether two tool_input JSON payloads are semantically
// identical (canonicalized key order and formatting). Fails closed (false) on invalid JSON.
func ToolInputMatches(expected, actual json.RawMessage) bool {
	ce, err := CanonicalJSON(expected)
	if err != nil {
		return false
	}
	ca, err := CanonicalJSON(actual)
	if err != nil {
		return false
	}
	return bytes.Equal(ce, ca)
}

// ToolInputSHA256 returns the lowercase hex SHA-256 of the canonicalized tool_input JSON.
func ToolInputSHA256(raw json.RawMessage) string {
	c, err := CanonicalJSON(raw)
	if err != nil {
		c = bytes.TrimSpace(raw)
	}
	sum := sha256.Sum256(c)
	return hex.EncodeToString(sum[:])
}
