package convo

import (
	"bytes"
	"strings"
	"testing"
)

func TestComputePostCursorOffset(t *testing.T) {
	base := []byte(strings.Repeat(`{"line":"alpha-beta-gamma-delta"}`+"\n", 4))
	extra := []byte(`{"line":"post-submit"}` + "\n")

	// Normal prefix growth.
	off, ok := ComputePostCursorOffset(base, append(append([]byte(nil), base...), extra...))
	if !ok || off != len(base) {
		t.Fatalf("prefix growth = (%d, %v), want (%d, true)", off, ok, len(base))
	}

	// Rolling tail window: drop first 32 bytes from front of base, append extra.
	rolled := append(append([]byte(nil), base[32:]...), extra...)
	off, ok = ComputePostCursorOffset(base, rolled)
	if !ok || !bytes.Equal(rolled[off:], extra) {
		t.Fatalf("rolling window = (%d, %v, tail=%q), want tail=%q", off, ok, string(rolled[off:]), string(extra))
	}

	// Truncated / rewritten log must fail closed.
	if off, ok := ComputePostCursorOffset(base, []byte(`{"line":"unrelated"}`+"\n")); ok {
		t.Fatalf("rewritten log unexpectedly aligned at offset %d", off)
	}
}

func TestCheckClaudeToolResultAfter(t *testing.T) {
	pending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_c1","name":"Bash","input":{"command":"ls"}}]}}` + "\n"

	// 1. Pre-cursor tool_result must NEVER confirm a later submit.
	preResult := pending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_c1","content":"ok","is_error":false}]}}` + "\n"
	if out := CheckClaudeToolResultAfter([]byte(preResult), "toolu_c1", len(preResult)); out.Resolved {
		t.Fatalf("pre-cursor tool_result must not resolve: %+v", out)
	}
	if out := CheckClaudeToolResultAfter([]byte(preResult+`{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}`+"\n"), "toolu_c1", len(preResult)); out.Resolved {
		t.Fatalf("pre-cursor tool_result with trailing assistant line must not resolve: %+v", out)
	}

	// 2. Post-cursor allowed result (normal success).
	allowedLog := pending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_c1","content":"README.md","is_error":false}]}}` + "\n"
	out := CheckClaudeToolResultAfter([]byte(allowedLog), "toolu_c1", len(pending))
	if !out.Resolved || out.Verdict != ReceiptVerdictAllowed || out.IsError {
		t.Fatalf("allowed result = %+v, want resolved+allowed", out)
	}

	// 3. Post-cursor runtime error (command exited 1, NOT rejected by user) -> verdict is still allowed!
	cmdErrLog := pending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_c1","content":"Exit code 1\nfile not found","is_error":true}]}}` + "\n"
	out = CheckClaudeToolResultAfter([]byte(cmdErrLog), "toolu_c1", len(pending))
	if !out.Resolved || out.Verdict != ReceiptVerdictAllowed || !out.IsError {
		t.Fatalf("runtime error result = %+v, want resolved+allowed+isError", out)
	}

	// 4. Post-cursor user rejection -> verdict is denied!
	deniedLog := pending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_c1","content":"The user doesn't want to proceed with this tool use.","is_error":true}]}}` + "\n"
	out = CheckClaudeToolResultAfter([]byte(deniedLog), "toolu_c1", len(pending))
	if !out.Resolved || out.Verdict != ReceiptVerdictDenied {
		t.Fatalf("denied result = %+v, want resolved+denied", out)
	}

	// 5. Post-cursor AskUserQuestion answered -> verdict is answered!
	askPending := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_ask1","name":"AskUserQuestion","input":{"questions":[{"question":"Pick one"}]}}]}}` + "\n"
	askAnswered := askPending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_ask1","content":"answered","is_error":false}]},"toolUseResult":{"answers":{"Pick one":"Option A"}}}` + "\n"
	out = CheckClaudeToolResultAfter([]byte(askAnswered), "toolu_ask1", len(askPending))
	if !out.Resolved || out.Verdict != ReceiptVerdictAnswered {
		t.Fatalf("answered ask result = %+v, want resolved+answered", out)
	}

	// 6. Post-cursor turn abort / interrupt with no tool_result -> Aborted=true, Resolved=false.
	for _, abortLine := range []string{
		`{"type":"system","subtype":"turn_duration","durationMs":1200}` + "\n",
		`{"type":"user","message":{"content":"[Request interrupted by user for tool use]"}}` + "\n",
		`{"type":"assistant","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"stopped"}]}}` + "\n",
	} {
		out = CheckClaudeToolResultAfter([]byte(pending+abortLine), "toolu_c1", len(pending))
		if out.Resolved || !out.Aborted {
			t.Fatalf("abort line %s = %+v, want resolved=false aborted=true", abortLine, out)
		}
	}
}

func TestCheckCodexCallOutcomeAfterYieldChainAndVerdicts(t *testing.T) {
	execCall := `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"call_exec_1","input":"await tools.exec_command({cmd:'ls /home/dev/sample-project'})"}}` + "\n"
	preYield := `{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_exec_1","output":[{"type":"input_text","text":"Script running with cell ID cell_7\nWall time 10.0 seconds\nOutput:\n"}]}}` + "\n"
	baseline := execCall + preYield

	// 1. Pre-submit Script running must NOT resolve.
	if out := CheckCodexCallOutcomeAfter([]byte(baseline), "call_exec_1", 0); out.Resolved {
		t.Fatalf("pre-submit Script running must not resolve: %+v", out)
	}

	// 2. Post-submit wait that yields AGAIN with a new cell ID must still NOT resolve.
	wait1 := `{"timestamp":"2026-01-01T00:00:03Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"call_wait_1","arguments":"{\"cell_id\":\"cell_7\"}"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_1","output":[{"type":"input_text","text":"Script running with cell ID cell_8\nWall time 10.0 seconds\nOutput:\n"}]}}` + "\n"
	if out := CheckCodexCallOutcomeAfter([]byte(baseline+wait1), "call_exec_1", len(baseline)); out.Resolved || out.Aborted {
		t.Fatalf("re-yielded wait output must not resolve or abort: %+v", out)
	}

	// 3. Subsequent wait(cell_8) returning Script completed -> resolves as allowed!
	wait2Allowed := `{"timestamp":"2026-01-01T00:00:05Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"call_wait_2","arguments":"{\"cell_id\":\"cell_8\"}"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:06Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_2","output":[{"type":"input_text","text":"Script completed\nWall time 2.0 seconds\nOutput:\n"},{"type":"input_text","text":"{\"chunk_id\":\"c1\",\"exit_code\":0,\"output\":\"ok\"}"}]}}` + "\n"
	out := CheckCodexCallOutcomeAfter([]byte(baseline+wait1+wait2Allowed), "call_exec_1", len(baseline))
	if !out.Resolved || out.Verdict != ReceiptVerdictAllowed {
		t.Fatalf("chained wait Script completed = %+v, want resolved+allowed", out)
	}

	// 4. Subsequent wait(cell_8) returning Script failed with rejection text -> resolves as denied!
	wait2Denied := `{"timestamp":"2026-01-01T00:00:05Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"call_wait_2","arguments":"{\"cell_id\":\"cell_8\"}"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:06Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_2","output":[{"type":"input_text","text":"Script failed\nWall time 0.1 seconds\nOutput:\nError: exec command rejected by user"}]}}` + "\n"
	out = CheckCodexCallOutcomeAfter([]byte(baseline+wait1+wait2Denied), "call_exec_1", len(baseline))
	if !out.Resolved || out.Verdict != ReceiptVerdictDenied {
		t.Fatalf("chained wait Script failed rejected = %+v, want resolved+denied", out)
	}

	// 5. Turn abort / task_complete / thread_rolled_back after baseline -> Aborted=true, Resolved=false.
	for _, ev := range []string{
		`{"timestamp":"2026-01-01T00:00:07Z","type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}` + "\n",
		`{"timestamp":"2026-01-01T00:00:07Z","type":"event_msg","payload":{"type":"task_complete"}}` + "\n",
		`{"timestamp":"2026-01-01T00:00:07Z","type":"event_msg","payload":{"type":"thread_rolled_back"}}` + "\n",
	} {
		out = CheckCodexCallOutcomeAfter([]byte(baseline+ev), "call_exec_1", len(baseline))
		if out.Resolved || !out.Aborted {
			t.Fatalf("codex abort event %s = %+v, want resolved=false aborted=true", ev, out)
		}
	}

	// 6. Direct function_call_output for request_user_input -> verdict is answered!
	qCall := `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"function_call","name":"request_user_input","call_id":"call_q_1","arguments":"{\"questions\":[{\"id\":\"q1\",\"question\":\"Proceed?\"}]}"}}` + "\n"
	qOut := `{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_q_1","output":"{\"answers\":{\"q1\":\"Yes\"}}"}}` + "\n"
	out = CheckCodexCallOutcomeAfter([]byte(qCall+qOut), "call_q_1", len(qCall))
	if !out.Resolved || out.Verdict != ReceiptVerdictAnswered {
		t.Fatalf("request_user_input output = %+v, want resolved+answered", out)
	}

	// 7. Pre-cursor terminal output must NOT resolve a later submit.
	fullQ := qCall + qOut
	if out = CheckCodexCallOutcomeAfter([]byte(fullQ+`{"timestamp":"2026-01-01T00:00:03Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_other","output":"ok"}}`+"\n"), "call_q_1", len(fullQ)); out.Resolved {
		t.Fatalf("pre-cursor terminal Codex output must not resolve: %+v", out)
	}
}
