package convo

import (
	"strings"
	"testing"
)

// TestRound4N2_ClaudeReceiptStrictAnsweredRules verifies that Claude receipt
// verdict classification ONLY returns ReceiptVerdictAnswered when
// is_error == false AND top-level toolUseResult.answers is non-empty.
//   - Repro A: Bash outputting "User has answered your questions: demo" with no
//     toolUseResult.answers MUST classify as ReceiptVerdictAllowed.
//   - Repro B: AskUserQuestion returning is_error=true, content="internal error"
//     MUST classify as ReceiptVerdictAllowed (not answered).
//   - Valid: is_error=false with non-empty toolUseResult.answers classifies as
//     ReceiptVerdictAnswered.
func TestRound4N2_ClaudeReceiptStrictAnsweredRules(t *testing.T) {
	t.Run("bash_text_prefix_without_toolUseResult_is_allowed", func(t *testing.T) {
		pending := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"x","name":"Bash","input":{"command":"echo demo"}}]}}` + "\n"
		res := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x","content":"User has answered your questions: demo"}]}}` + "\n"
		out := CheckClaudeToolResultAfter([]byte(pending+res), "x", len(pending))
		if !out.Resolved || out.Verdict != ReceiptVerdictAllowed {
			t.Fatalf("Bash output starting with 'User has answered your questions:' without toolUseResult.answers = %+v, want Resolved=true Verdict=allowed", out)
		}
	})

	t.Run("ask_user_question_non_rejection_error_is_allowed", func(t *testing.T) {
		pending := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"q","name":"AskUserQuestion","input":{"questions":[{"question":"Pick?"}]}}]}}` + "\n"
		res := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"q","is_error":true,"content":"internal error"}]}}` + "\n"
		out := CheckClaudeToolResultAfter([]byte(pending+res), "q", len(pending))
		if !out.Resolved || out.Verdict != ReceiptVerdictAllowed || !out.IsError {
			t.Fatalf("non-rejection error on AskUserQuestion = %+v, want Resolved=true Verdict=allowed IsError=true", out)
		}
	})

	t.Run("top_level_toolUseResult_answers_non_empty_is_answered", func(t *testing.T) {
		pending := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"q2","name":"AskUserQuestion","input":{"questions":[{"question":"Pick?"}]}}]}}` + "\n"
		res := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"q2","content":"ok"}]},"toolUseResult":{"answers":{"Pick?":"No"}}}` + "\n"
		out := CheckClaudeToolResultAfter([]byte(pending+res), "q2", len(pending))
		if !out.Resolved || out.Verdict != ReceiptVerdictAnswered || out.IsError {
			t.Fatalf("non-error with top-level toolUseResult.answers = %+v, want Resolved=true Verdict=answered IsError=false", out)
		}
	})
}

// TestRound4N3_NormalClaudeConversationKeepsLegacyRejectedBehavior verifies
// that normal Claude conversation parsing keeps b2267e81 Tool.Rejected=true for
// "Exit code 1\nrejected by user", while the v2 receipt verdict path still
// classifies Exit code N as ReceiptVerdictAllowed.
func TestRound4N3_NormalClaudeConversationKeepsLegacyRejectedBehavior(t *testing.T) {
	lines := strings.Join([]string{
		`{"type":"user","uuid":"u1","timestamp":"2026-12-14T10:00:00Z","message":{"role":"user","content":"run cmd"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-12-14T10:00:02Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"make test"}}]}}`,
		`{"type":"user","uuid":"u2","timestamp":"2026-12-14T10:00:05Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","is_error":true,"content":"Exit code 1\nrejected by user"}]}}`,
	}, "\n") + "\n"

	p := New("claude")
	p.Feed([]byte(lines))
	var gotTool *Tool
	for _, e := range p.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool != nil && pt.Tool.ID == "tu1" {
				gotTool = pt.Tool
			}
		}
	}
	if gotTool == nil || !gotTool.Done || !gotTool.Error || !gotTool.Rejected {
		t.Fatalf("normal Claude conversation parser must keep b2267e81 Tool.Rejected=true, got %+v", gotTool)
	}

	// Meanwhile the v2 receipt verifier must still classify Exit code N as Allowed.
	preEnd := strings.Index(lines, `{"type":"user","uuid":"u2"`)
	out := CheckClaudeToolResultAfter([]byte(lines), "tu1", preEnd)
	if !out.Resolved || out.Verdict != ReceiptVerdictAllowed {
		t.Fatalf("receipt verdict for Exit code 1 must remain allowed, got %+v", out)
	}
}

// TestRound4N5_CodexSeededCellSurvivesLargeNoiseBeforeCursor verifies that
// FindActiveCodexCellID extracts the active cell_id before a 65536-byte
// event_msg noise record, and CheckCodexCallOutcomeAfterWithSeed resolves a
// post-cursor wait(cell_7) terminal output even when the pre-cursor snapshot
// window only contains the noise line.
func TestRound4N5_CodexSeededCellSurvivesLargeNoiseBeforeCursor(t *testing.T) {
	execCall := `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"x","input":"await tools.exec_command({cmd:'ls /home/dev/sample-project'})"}}` + "\n"
	execYield := `{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"x","output":[{"type":"input_text","text":"Script running with cell ID cell_7\nWall time 10.0 seconds\nOutput:\n"}]}}` + "\n"
	noise := `{"timestamp":"2026-01-01T00:00:03Z","type":"event_msg","payload":{"type":"agent_reasoning","text":"` + strings.Repeat("a", 65536) + `"}}` + "\n"
	fullPre := execCall + execYield + noise

	cid, tool := FindActiveCodexCellID([]byte(fullPre), "x")
	if cid != "cell_7" || tool != "exec" {
		t.Fatalf("FindActiveCodexCellID = (%q, %q), want (\"cell_7\", \"exec\")", cid, tool)
	}

	post := `{"timestamp":"2026-01-01T00:00:04Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"w","arguments":"{\"cell_id\":\"cell_7\"}"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"w","output":"Script completed"}}` + "\n"

	// Even when only the post-noise tail + post-cursor delta is passed, the seeded
	// active cell resolves wait(cell_7) -> allowed.
	combined := []byte(noise + post)
	out := CheckCodexCallOutcomeAfterWithSeed(combined, "x", len(noise), cid, tool)
	if !out.Resolved || out.Verdict != ReceiptVerdictAllowed {
		t.Fatalf("CheckCodexCallOutcomeAfterWithSeed = %+v, want Resolved=true Verdict=allowed", out)
	}
}
