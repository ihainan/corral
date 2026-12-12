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
