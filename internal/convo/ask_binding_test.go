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

func TestAskMultiQuestionActivePageAndSingleCharRejections(t *testing.T) {
	// Q2 on a multi-question card must match Q2's own text and options, and
	// reject any single-character change (letter, digit, punctuation, CJK) or
	// cross-question option swap.
	multiIn := string(ask21341MultiInput(t))
	q2Sem, ok := ParseClaudePromptSemantic(mustLoadAsk21341Fixture(t, "real-2.1.341-askmulti-q2-multi.txt"))
	if !ok {
		t.Fatal("failed to parse askmulti-q2-multi")
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(multiIn), "", q2Sem) {
		t.Fatal("Q2 page must match its own multi-question tool_use")
	}
	for name, ch := range map[string][2]string{
		"Q2 English letter changed":     {"at launch?", "at lunch?"},
		"Q2 punctuation changed":        {"at launch?", "at launch!"},
		"Q2 option label changed":       {`"Export"`, `"Exports"`},
		"Q2 option description changed": {"CSV and JSON export", "CSV and YAML export"},
		"tab header changed":            {`"Features"`, `"Feature"`},
	} {
		mut := strings.Replace(multiIn, ch[0], ch[1], 1)
		if mut == multiIn {
			t.Fatalf("mutation %q had no effect", name)
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(mut), "", q2Sem) {
			t.Errorf("%s: mutated input still matches Q2 page", name)
		}
	}

	// CJK multi-question Q2 screen: single CJK char / punctuation mutation rejected.
	longIn := string(ask21341LongAskInput(t))
	longQ2Sem, ok := ParseClaudePromptSemantic(mustLoadAsk21341Fixture(t, "real-2.1.341-longask-q2.txt"))
	if !ok {
		t.Fatal("failed to parse longask-q2")
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(longIn), "", longQ2Sem) {
		t.Fatal("longask Q2 must match its own tool_use")
	}
	for name, ch := range map[string][2]string{
		"CJK char changed":         {"推荐信号", "排序信号"},
		"CJK punctuation changed":  {"推荐信号？", "推荐信号。"},
		"CJK option label changed": {"加收藏", "加关注"},
		"CJK option desc changed":  {"新增按钮", "新增入口"},
	} {
		mut := strings.Replace(longIn, ch[0], ch[1], 1)
		if mut == longIn {
			t.Fatalf("mutation %q had no effect", name)
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(mut), "", longQ2Sem) {
			t.Errorf("%s: mutated input still matches longask Q2", name)
		}
	}

	// Single-question card with header ("Ask · Port"): mismatched header or digit rejected.
	ask1In := string(ask21341Ask1Input(t))
	ask1Sem, ok := ParseClaudePromptSemantic(mustLoadAsk21341Fixture(t, "real-2.1.341-ask1-dialog.txt"))
	if !ok {
		t.Fatal("failed to parse ask1-dialog")
	}
	for name, ch := range map[string][2]string{
		"single-tab header changed": {`"Port"`, `"Host"`},
		"option digit changed":      {`"8080"`, `"8081"`},
		"option desc punctuation":   {"Node's", "Nodes"},
	} {
		mut := strings.Replace(ask1In, ch[0], ch[1], 1)
		if mut == ask1In {
			t.Fatalf("mutation %q had no effect", name)
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", json.RawMessage(mut), "", ask1Sem) {
			t.Errorf("%s: mutated input still matches ask1 page", name)
		}
	}
}

// Regression for review issue #1: intra-line space differences must be rejected,
// and a multi-question AskUserQuestion screen must bind its question and options
// to the same question AND match the active tab when identified by the tab bar.
func TestAskActiveTabAndIntraLineSpaceBinding(t *testing.T) {
	toolIn, err := json.Marshal(map[string]any{
		"questions": []map[string]any{
			{
				"header":      "First",
				"question":    "Use a part?",
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "Alpha", "description": "First choice"},
					{"label": "Beta", "description": "Second choice"},
				},
			},
			{
				"header":      "Second",
				"question":    "Use apart?",
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "Gamma", "description": "Third choice"},
					{"label": "Delta", "description": "Fourth choice"},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	makeScreen := func(tabBar, question, opt1, desc1, opt2, desc2 string) string {
		return strings.Join([]string{
			"────────────────────────────────────────────────",
			tabBar,
			"",
			"  " + question,
			"  ❯ 1. " + opt1,
			"       " + desc1,
			"    2. " + opt2,
			"       " + desc2,
			"    3. Type something else",
			"",
			"  enter to select · esc to cancel",
		}, "\n")
	}

	// (1) Arrow single-tab showing Second, Q1 text ("Use a part?"), Q2 options -> MUST REJECT.
	arrowMixed := makeScreen("← ☐ Second →", "Use a part?", "Gamma", "Third choice", "Delta", "Fourth choice")
	sem, ok := ParseClaudePromptSemantic(arrowMixed)
	if !ok {
		t.Fatal("failed to parse arrowMixed")
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", toolIn, "", sem) {
		t.Fatal("arrow tab Second with Q1 text 'Use a part?' and Q2 options must not match Q2 'Use apart?'")
	}

	// (2) Multi-tab bar with ANSI highlight on Second, Q1 text ("Use a part?"), Q2 options -> MUST REJECT.
	ansiMixed := makeScreen("  Ask  First   \x1b[7mSecond\x1b[0m   Submit", "Use a part?", "Gamma", "Third choice", "Delta", "Fourth choice")
	sem, ok = ParseClaudePromptSemantic(ansiMixed)
	if !ok || !sem.HasActiveTab || sem.ActiveTab != 1 {
		t.Fatalf("expected activeTab=1 for ansiMixed, got ok=%v has=%v idx=%d", ok, sem.HasActiveTab, sem.ActiveTab)
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", toolIn, "", sem) {
		t.Fatal("active tab Second with Q1 text 'Use a part?' and Q2 options must be rejected")
	}

	// (3) Multi-tab bar with ANSI highlight on Second, but showing Q1's own text AND Q1's own options -> MUST REJECT.
	ansiWrongTab := makeScreen("  Ask  First   \x1b[7mSecond\x1b[0m   Submit", "Use a part?", "Alpha", "First choice", "Beta", "Second choice")
	sem, ok = ParseClaudePromptSemantic(ansiWrongTab)
	if !ok || !sem.HasActiveTab || sem.ActiveTab != 1 {
		t.Fatalf("expected activeTab=1 for ansiWrongTab, got ok=%v has=%v idx=%d", ok, sem.HasActiveTab, sem.ActiveTab)
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", toolIn, "", sem) {
		t.Fatal("active tab Second showing Q1 text and Q1 options must be rejected")
	}

	// (4) Multi-tab bar with 24-bit background color on Second, showing Q1 -> MUST REJECT; showing Q2 -> MUST ACCEPT.
	bgWrong := makeScreen("  Ask  First   \x1b[48;2;40;80;160mSecond\x1b[0m   Submit", "Use a part?", "Alpha", "First choice", "Beta", "Second choice")
	sem, ok = ParseClaudePromptSemantic(bgWrong)
	if !ok || !sem.HasActiveTab || sem.ActiveTab != 1 {
		t.Fatalf("expected activeTab=1 for bgWrong, got ok=%v has=%v idx=%d", ok, sem.HasActiveTab, sem.ActiveTab)
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", toolIn, "", sem) {
		t.Fatal("bg-highlighted tab Second showing Q1 must be rejected")
	}
	bgRight := makeScreen("  Ask  First   \x1b[48;2;40;80;160mSecond\x1b[0m   Submit", "Use apart?", "Gamma", "Third choice", "Delta", "Fourth choice")
	sem, ok = ParseClaudePromptSemantic(bgRight)
	if !ok || !sem.HasActiveTab || sem.ActiveTab != 1 {
		t.Fatalf("expected activeTab=1 for bgRight, got ok=%v has=%v idx=%d", ok, sem.HasActiveTab, sem.ActiveTab)
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", toolIn, "", sem) {
		t.Fatal("bg-highlighted tab Second showing Q2 must match")
	}

	// (5) Genuine Q1 on active tab First -> MUST ACCEPT.
	ansiQ1 := makeScreen("  Ask  \x1b[7mFirst\x1b[0m   Second   Submit", "Use a part?", "Alpha", "First choice", "Beta", "Second choice")
	sem, ok = ParseClaudePromptSemantic(ansiQ1)
	if !ok || !sem.HasActiveTab || sem.ActiveTab != 0 {
		t.Fatalf("expected activeTab=0 for ansiQ1, got ok=%v has=%v idx=%d", ok, sem.HasActiveTab, sem.ActiveTab)
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", toolIn, "", sem) {
		t.Fatal("active tab First showing Q1 must match")
	}

	// (6) Submit tab highlighted on a question screen -> MUST REJECT.
	ansiSubmit := makeScreen("  Ask  First   Second   \x1b[7mSubmit\x1b[0m", "Use apart?", "Gamma", "Third choice", "Delta", "Fourth choice")
	sem, ok = ParseClaudePromptSemantic(ansiSubmit)
	if !ok || !sem.HasActiveTab || sem.ActiveTab != 2 {
		t.Fatalf("expected activeTab=2 for ansiSubmit, got ok=%v has=%v idx=%d", ok, sem.HasActiveTab, sem.ActiveTab)
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", toolIn, "", sem) {
		t.Fatal("question screen with Submit tab highlighted must be rejected")
	}

	// (7) Plain text multi-tab bar (no ANSI), Q1 text + Q2 options -> MUST REJECT; genuine Q2 -> MUST ACCEPT.
	plainMixed := makeScreen("  Ask  First   Second   Submit", "Use a part?", "Gamma", "Third choice", "Delta", "Fourth choice")
	sem, ok = ParseClaudePromptSemantic(plainMixed)
	if !ok || sem.HasActiveTab {
		t.Fatalf("expected plainMixed parsed with HasActiveTab=false, got ok=%v has=%v", ok, sem.HasActiveTab)
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", toolIn, "", sem) {
		t.Fatal("plain multi-tab with Q1 text 'Use a part?' and Q2 options must be rejected")
	}
	plainQ2 := makeScreen("  Ask  First   Second   Submit", "Use apart?", "Gamma", "Third choice", "Delta", "Fourth choice")
	sem, ok = ParseClaudePromptSemantic(plainQ2)
	if !ok {
		t.Fatal("failed to parse plainQ2")
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", toolIn, "", sem) {
		t.Fatal("plain multi-tab showing genuine Q2 must match")
	}
}
