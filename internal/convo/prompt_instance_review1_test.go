package convo

import (
	"strings"
	"testing"
)

func TestVerifyClaudePromptAgainstLogAmbiguousAllCandidatesMatch(t *testing.T) {
	screen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"",
		"  echo hello-world",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	sem, ok := ParseClaudePromptSemantic(screen)
	if !ok {
		t.Fatal("failed to parse Claude bash prompt semantic")
	}

	// 1. Two identical pending Bash calls matching screen -> Ambiguous with AllCandidatesMatch=true, mismatch=false.
	sameLog := []byte(
		`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"echo hello-world"}}]}}` + "\n" +
			`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"echo hello-world"}}]}}` + "\n",
	)
	mSame, misSame := VerifyClaudePromptAgainstLog(sameLog, sem)
	if misSame || mSame.Status != InstanceAmbiguous || !mSame.AllCandidatesMatch || len(mSame.Candidates) != 2 {
		t.Fatalf("identical candidates: got (%+v, mismatch=%v), want InstanceAmbiguous AllCandidatesMatch=true mismatch=false", mSame, misSame)
	}

	// 2. Two pending Bash calls where one matches and one is different -> Ambiguous with AllCandidatesMatch=false.
	mixedLog := []byte(
		`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"echo hello-world"}}]}}` + "\n" +
			`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"rm -rf /work/important"}}]}}` + "\n",
	)
	mMixed, misMixed := VerifyClaudePromptAgainstLog(mixedLog, sem)
	if misMixed || mMixed.Status != InstanceAmbiguous || mMixed.AllCandidatesMatch {
		t.Fatalf("mixed candidates: got (%+v, mismatch=%v), want InstanceAmbiguous AllCandidatesMatch=false", mMixed, misMixed)
	}

	// 3. Two pending Bash calls where NEITHER matches -> Ambiguous with mismatch=true and AllCandidatesMatch=false.
	noneLog := []byte(
		`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"rm -rf /work/a"}}]}}` + "\n" +
			`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"rm -rf /work/b"}}]}}` + "\n",
	)
	mNone, misNone := VerifyClaudePromptAgainstLog(noneLog, sem)
	if !misNone || mNone.Status != InstanceAmbiguous || mNone.AllCandidatesMatch {
		t.Fatalf("disjoint candidates: got (%+v, mismatch=%v), want InstanceAmbiguous AllCandidatesMatch=false mismatch=true", mNone, misNone)
	}
}

// Round 6 Item 2: ContainsStrictToolResult parses each complete JSONL line
// (ignoring incomplete trailing lines) and requires a non-sidechain type="user"
// message containing a content block with exact type=="tool_result" and exact
// tool_use_id match; raw byte matches in prose/assistant/truncated lines fail.
func TestPromptInstanceContainsStrictToolResult(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{
			"raw_bytes_in_assistant_text",
			`{"type":"assistant","message":{"content":[{"type":"text","text":"{\"type\":\"tool_result\",\"tool_use_id\":\"toolu_strict_1\"}"}]}}` + "\n",
		},
		{
			"raw_bytes_in_user_plain_string",
			`{"type":"user","message":{"content":"please inspect \"tool_use_id\":\"toolu_strict_1\""}}` + "\n",
		},
		{
			"sidechain_user_tool_result",
			`{"type":"user","isSidechain":true,"message":{"content":[{"type":"tool_result","tool_use_id":"toolu_strict_1","content":"ok"}]}}` + "\n",
		},
		{
			"server_tool_result_not_exact_tool_result",
			`{"type":"user","message":{"content":[{"type":"web_search_tool_result","tool_use_id":"toolu_strict_1","content":"ok"}]}}` + "\n",
		},
		{
			"different_tool_use_id",
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_other_2","content":"ok"}]}}` + "\n",
		},
		{
			"incomplete_trailing_json_line",
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_strict_1","content":"trunc`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ContainsStrictToolResult([]byte(tc.raw), "toolu_strict_1") {
				t.Fatalf("ContainsStrictToolResult(%s) = true, want false", tc.name)
			}
		})
	}

	valid := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_strict_1","name":"Bash","input":{"command":"npm test"}}]}}` + "\n" +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_strict_1","content":"PASS"}]}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"text","text":"incomplete trailing`
	if !ContainsStrictToolResult([]byte(valid), "toolu_strict_1") {
		t.Fatal("ContainsStrictToolResult must return true for complete user tool_result with exact tool_use_id")
	}
}
