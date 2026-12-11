package convo

import (
	"encoding/json"
	"strings"
	"testing"
)

// The page shows one question and the choices under it. A tool_use matches only
// when one of its questions is that text and has those choices: the same
// questions with their option lists swapped, or with a choice renamed, are a
// different prompt.
func TestAskQuestionBoundToItsOwnOptions(t *testing.T) {
	m := loadWrapMatrix(t)
	n := 0
	for tag, c := range m {
		if !strings.Contains(tag, "-ask-two") {
			continue
		}
		sem := wrapMatrixSem(t, tag)
		if sem == nil {
			t.Fatalf("%s: no prompt", tag)
		}
		if !ClaudeToolInputMatchesPromptVersion("AskUserQuestion", c.Input, "", c.Version, sem) {
			t.Fatalf("%s: own input does not match", tag)
		}
		var in map[string][]map[string]any
		if err := json.Unmarshal(c.Input, &in); err != nil {
			t.Fatal(err)
		}
		qs := in["questions"]
		if len(qs) != 2 {
			t.Fatalf("%s: want two questions", tag)
		}
		swapped := []map[string]any{{}, {}}
		for k, v := range qs[0] {
			swapped[0][k] = v
		}
		for k, v := range qs[1] {
			swapped[1][k] = v
		}
		swapped[0]["options"], swapped[1]["options"] = qs[1]["options"], qs[0]["options"]
		b, _ := json.Marshal(map[string]any{"questions": swapped})
		if ClaudeToolInputMatchesPromptVersion("AskUserQuestion", b, "", c.Version, sem) {
			t.Fatalf("%s: options swapped between questions still match", tag)
		}
		renamed := []map[string]any{{}, qs[1]}
		for k, v := range qs[0] {
			renamed[0][k] = v
		}
		opts, _ := json.Marshal(qs[0]["options"])
		var list []map[string]any
		_ = json.Unmarshal(opts, &list)
		list[1]["label"] = "Slack"
		renamed[0]["options"] = list
		b, _ = json.Marshal(map[string]any{"questions": renamed})
		if ClaudeToolInputMatchesPromptVersion("AskUserQuestion", b, "", c.Version, sem) {
			t.Fatalf("%s: a renamed choice still matches", tag)
		}
		n++
	}
	if n == 0 {
		t.Fatal("no ask-two cases")
	}
}
