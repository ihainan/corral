package convo

import (
	"bytes"
	"strings"
	"testing"
)

// Item 1: Rewritten, truncated, or rolling-window logs MUST fail closed (not
// confirm via trailing anchor matching).
func TestRound3Item1_CursorRejectsRewriteAndRollingWindow(t *testing.T) {
	lineP := `{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"x","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	lineF := `{"type":"response_item","payload":{"type":"function_call_output","call_id":"x","output":"ok"}}` + "\n"

	// Rewritten log where leading "{}\n" disappeared.
	baseline := []byte("{}\n" + lineP)
	rewritten := []byte(lineP + lineF)
	if off, ok := ComputePostCursorOffset(baseline, rewritten); ok {
		t.Fatalf("Item 1: rewritten log must fail closed, got offset=%d", off)
	}

	// Rolling 512 KiB window: front shifted off, P at end, F appended.
	pad := bytes.Repeat([]byte("a"), 512*1024-len(lineP))
	pad[len(pad)-1] = '\n'
	base512 := append(pad, []byte(lineP)...)
	rolled := append(append([]byte(nil), base512[len(lineF):]...), []byte(lineF)...)
	if off, ok := ComputePostCursorOffset(base512, rolled); ok {
		t.Fatalf("Item 1: rolling 512 KiB window must fail closed, got offset=%d", off)
	}
}

// Item 2: A cursor in the middle of a JSONL line must skip the spanning first
// record, and any trailing line without a terminating '\n' must NOT be parsed.
func TestRound3Item2_HalfLineMidCursorAndUnterminatedTrailingLine(t *testing.T) {
	lineP := `{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"x","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	lineFNoNL := `{"type":"response_item","payload":{"type":"function_call_output","call_id":"x","output":"ok"}}`
	lineCNoNL := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x","content":"ok"}]}}`

	// 1. Mid-line cursor inside {"wrapper": + nested F (no trailing \n and even WITH trailing \n).
	midBase := lineP + `{"wrapper":`
	if out := CheckCodexCallOutcomeAfter([]byte(midBase+lineFNoNL), "x", len(midBase)); out.Resolved {
		t.Fatalf("Item 2: Codex mid-line nested object without newline must not resolve: %+v", out)
	}
	if out := CheckCodexCallOutcomeAfter([]byte(midBase+lineFNoNL+"}\n"), "x", len(midBase)); out.Resolved {
		t.Fatalf("Item 2: Codex mid-line spanning record must be skipped: %+v", out)
	}
	claudeMidBase := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"x","name":"Bash","input":{"command":"pwd"}}]}}` + "\n" + `{"wrapper":`
	if out := CheckClaudeToolResultAfter([]byte(claudeMidBase+lineCNoNL), "x", len(claudeMidBase)); out.Resolved {
		t.Fatalf("Item 2: Claude mid-line nested object must not resolve: %+v", out)
	}

	// 2. Clean cursor at line boundary, but appended F / C lacks terminating '\n'.
	if out := CheckCodexCallOutcomeAfter([]byte(lineP+lineFNoNL), "x", len(lineP)); out.Resolved {
		t.Fatalf("Item 2: Codex unterminated trailing line (missing \\n) must not resolve: %+v", out)
	}
	claudeBase := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"x","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	if out := CheckClaudeToolResultAfter([]byte(claudeBase+lineCNoNL), "x", len(claudeBase)); out.Resolved {
		t.Fatalf("Item 2: Claude unterminated trailing line (missing \\n) must not resolve: %+v", out)
	}
}

// Item 3: When an abort/turn-end event appears BEFORE a matching result in the
// same read batch, scanning must stop immediately and return Aborted=true,
// Resolved=false.
func TestRound3Item3_AbortBeforeResultStopsImmediately(t *testing.T) {
	codexBase := `{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"x","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	codexAfter := `{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"function_call_output","call_id":"x","output":"ok"}}` + "\n"
	if out := CheckCodexCallOutcomeAfter([]byte(codexBase+codexAfter), "x", len(codexBase)); out.Resolved || !out.Aborted {
		t.Fatalf("Item 3: Codex turn_aborted before output must stop with Aborted=true, Resolved=false; got %+v", out)
	}

	claudeBase := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"x","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	claudeAfter := `{"type":"system","subtype":"turn_duration","durationMs":1200}` + "\n" +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x","content":"ok"}]}}` + "\n"
	if out := CheckClaudeToolResultAfter([]byte(claudeBase+claudeAfter), "x", len(claudeBase)); out.Resolved || !out.Aborted {
		t.Fatalf("Item 3: Claude turn_duration before tool_result must stop with Aborted=true, Resolved=false; got %+v", out)
	}
}

// Item 4: Real Codex user-cancellation outputs ("aborted by user after 6.7s")
// both directly and via a wait chain MUST be treated as canceled (Aborted=true,
// Resolved=false) so no receipt or audit is written.
func TestRound3Item4_CodexAbortedByUserDirectAndWaitChain(t *testing.T) {
	execCall := `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"x","input":"await tools.exec_command({cmd:'pwd'})"}}` + "\n"

	for _, tc := range []struct {
		name string
		out  string
	}{
		{
			"direct_string",
			`{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"x","output":"aborted by user after 6.7s"}}` + "\n",
		},
		{
			"direct_input_text_block",
			`{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"x","output":[{"type":"input_text","text":"aborted by user after 6.7s"}]}}` + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := CheckCodexCallOutcomeAfter([]byte(execCall+tc.out), "x", len(execCall))
			if out.Resolved || !out.Aborted {
				t.Fatalf("Item 4 (%s): aborted-by-user output must return Resolved=false, Aborted=true; got %+v", tc.name, out)
			}
		})
	}

	// Wait-chained cancellation (same shape as codex_instance_test.go:440-443).
	yieldOut := `{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"x","output":[{"type":"input_text","text":"Script running with cell ID g4:1\nWall time 30.0 seconds\nOutput:\n"}]}}` + "\n"
	waitAbort := `{"timestamp":"2026-01-01T00:00:03Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"call_wait_abort","arguments":"{\"cell_id\":\"g4:1\"}"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_abort","output":"aborted by user after 6.7s"}}` + "\n"
	base := execCall + yieldOut
	if out := CheckCodexCallOutcomeAfter([]byte(base+waitAbort), "x", len(base)); out.Resolved || !out.Aborted {
		t.Fatalf("Item 4 (wait_chain): wait aborted-by-user must return Resolved=false, Aborted=true; got %+v", out)
	}
}

// Item 5: A Claude Bash tool_result that begins with "Exit code N" proves the
// command actually executed and MUST be classified as allowed even when the
// command's stderr/stdout contains phrases like "rejected by user".
func TestRound3Item5_ClaudeExitCodeWithRejectedTextIsAllowed(t *testing.T) {
	base := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"x","name":"Bash","input":{"command":"./check.sh"}}]}}` + "\n"
	res := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x","is_error":true,"content":"Exit code 1\nrejected by user"}]}}` + "\n"
	out := CheckClaudeToolResultAfter([]byte(base+res), "x", len(base))
	if !out.Resolved || out.Verdict != ReceiptVerdictAllowed || !out.IsError {
		t.Fatalf("Item 5: executed command with Exit code 1 + 'rejected by user' stderr must be allowed, got %+v", out)
	}

	// Genuine Claude rejection message (no Exit code prefix) must still be denied.
	genuine := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x","is_error":true,"content":"The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to SAS)."}]}}` + "\n"
	outDenied := CheckClaudeToolResultAfter([]byte(base+genuine), "x", len(base))
	if !outDenied.Resolved || outDenied.Verdict != ReceiptVerdictDenied {
		t.Fatalf("Item 5: genuine Claude rejection must remain denied, got %+v", outDenied)
	}
}

// Items 6 & 9: Verbatim mode preserves leading/trailing whitespace on call IDs
// in Claude & Codex pending parsers; baseline (default-off) mode preserves
// b2267e81 normalization (TrimSpace / 128-byte clip) so default-off behavior
// is unchanged.
func TestRound3Item6And9_VerbatimVsDefaultNormalizedPendingIDs(t *testing.T) {
	// Baseline Codex (default-off): trims " x " -> "x" just like b2267e81.
	codexPadded := `{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":" x ","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	if m := FindPendingCodexCall([]byte(codexPadded)); m.Status != InstanceOK || m.CallID != "x" {
		t.Fatalf("Item 9: baseline FindPendingCodexCall must preserve b2267e81 trimmed CallID 'x', got %+v", m)
	}
	// Verbatim Codex (enabled): preserves " x " verbatim.
	if m := FindPendingCodexCallVerbatim([]byte(codexPadded)); m.Status != InstanceOK || m.CallID != " x " {
		t.Fatalf("Item 6: FindPendingCodexCallVerbatim must preserve ' x ' verbatim, got %+v", m)
	}
	if v := VerifyCodexCallPendingVerbatim([]byte(codexPadded), "x"); v.Status == InstanceOK {
		t.Fatalf("Item 6: VerifyCodexCallPendingVerbatim('x') must not match ' x ', got %+v", v)
	}

	// Verbatim Claude (enabled): preserves " x " verbatim and does NOT match result for "x".
	claudePadded := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":" x ","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	if m := FindPendingClaudeToolUseVerbatim([]byte(claudePadded), PromptKindClaudePermission, "Bash"); m.Status != InstanceOK || m.ID != " x " {
		t.Fatalf("Item 6: FindPendingClaudeToolUseVerbatim must preserve ' x ' verbatim, got %+v", m)
	}
	claudeWithOtherResult := claudePadded + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x","content":"ok"}]}}` + "\n"
	if v := VerifyClaudeToolUsePendingVerbatim([]byte(claudeWithOtherResult), " x ", PromptKindClaudePermission, "Bash"); v.Status != InstanceOK {
		t.Fatalf("Item 6: VerifyClaudeToolUsePendingVerbatim(' x ') must remain pending when only 'x' answered, got %+v", v)
	}
}

// Item 11 + P3 cell gap: Each Codex call only resolves via its LATEST active
// cell ID. Once cell_7 re-yields cell_8, a late/stale wait(cell_7) output or
// unrelated concurrent cell must NOT resolve call_exec_1.
func TestRound3Item11_CodexOnlyLatestActiveCellResolves(t *testing.T) {
	exec1 := `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"x","input":"await tools.exec_command({cmd:'ls /home/dev/sample-project'})"}}` + "\n"
	yield7 := `{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"x","output":[{"type":"input_text","text":"Script running with cell ID cell_7\nWall time 10.0 seconds\nOutput:\n"}]}}` + "\n"
	// Another concurrent exec call y yielding cell_other.
	execOther := `{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"y","input":"await tools.exec_command({cmd:'date'})"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"y","output":[{"type":"input_text","text":"Script running with cell ID cell_other\nWall time 1.0 seconds\nOutput:\n"}]}}` + "\n"
	base := exec1 + yield7 + execOther

	// Post-submit: wait(cell_7) re-yields cell_8; then an unrelated wait(cell_other)
	// completes, and a STALE wait(cell_7) returns Script completed. Neither may resolve x!
	reYield8 := `{"timestamp":"2026-01-01T00:00:03Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"w1","arguments":"{\"cell_id\":\"cell_7\"}"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"w1","output":[{"type":"input_text","text":"Script running with cell ID cell_8\nWall time 10.0 seconds\nOutput:\n"}]}}` + "\n"
	otherDone := `{"timestamp":"2026-01-01T00:00:05Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"w_other","arguments":"{\"cell_id\":\"cell_other\"}"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:06Z","type":"response_item","payload":{"type":"function_call_output","call_id":"w_other","output":[{"type":"input_text","text":"Script completed\nWall time 1.0 seconds\nOutput:\n"}]}}` + "\n"
	staleCell7Done := `{"timestamp":"2026-01-01T00:00:07Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"w_stale","arguments":"{\"cell_id\":\"cell_7\"}"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:08Z","type":"response_item","payload":{"type":"function_call_output","call_id":"w_stale","output":[{"type":"input_text","text":"Script completed\nWall time 1.0 seconds\nOutput:\n"}]}}` + "\n"

	if out := CheckCodexCallOutcomeAfter([]byte(base+reYield8+otherDone+staleCell7Done), "x", len(base)); out.Resolved {
		t.Fatalf("Item 11: stale cell_7 / unrelated cell_other must NOT resolve x once cell_8 became active; got %+v", out)
	}

	// Only wait(cell_8) completing resolves x!
	latestCell8Done := `{"timestamp":"2026-01-01T00:00:09Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"w_latest","arguments":"{\"cell_id\":\"cell_8\"}"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:10Z","type":"response_item","payload":{"type":"function_call_output","call_id":"w_latest","output":[{"type":"input_text","text":"Script completed\nWall time 2.0 seconds\nOutput:\n"}]}}` + "\n"
	out := CheckCodexCallOutcomeAfter([]byte(base+reYield8+otherDone+staleCell7Done+latestCell8Done), "x", len(base))
	if !out.Resolved || out.Verdict != ReceiptVerdictAllowed {
		t.Fatalf("Item 11: latest active cell_8 must resolve x as allowed, got %+v", out)
	}
	_ = strings.TrimSpace // keep imports tidy if needed
}
