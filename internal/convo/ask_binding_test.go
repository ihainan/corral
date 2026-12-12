package convo

import (
	"encoding/json"
	"os"
	"path/filepath"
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

// Regression for review #8 (example 2): Go and TS must share the exact Bun
// character width table so 40-col wrapped emoji, CJK, and combining-mark
// option labels pass consistently without false rejections.
func TestAskWideEmojiCJKCombiningWrapOptionMatch(t *testing.T) {
	rule40 := strings.Repeat("─", 40)
	makeCall := func(label, desc string) json.RawMessage {
		b, err := json.Marshal(map[string]any{
			"questions": []map[string]any{{
				"header":      "Check",
				"question":    "Pick an option?",
				"multiSelect": false,
				"options": []map[string]any{
					{"label": label, "description": desc},
					{"label": "Cancel", "description": "Skip"},
				},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	makeScreen := func(optRow1, optRow2, descRow string) string {
		return strings.Join([]string{
			rule40,
			"  Ask · Check",
			"",
			"  Pick an option?",
			"  ❯ 1. " + optRow1,
			"       " + optRow2,
			"       " + descRow,
			"    2. Cancel",
			"       Skip",
			"    3. Type something else",
			"",
			"  enter to select · esc to cancel",
		}, "\n")
	}

	// (1) 40 cols: 16 ✅ (each width 2). Prefix "  ❯ 1. " = 7 cols; 15*2=30 -> col 37,
	// next ✅ (+2=39) wraps onto row 2 at col 7.
	emoji15 := strings.Repeat("✅", 15)
	emojiScreen := makeScreen(emoji15, "✅", "All checks green")
	sem, ok := ParseClaudePromptSemantic(emojiScreen)
	if !ok {
		t.Fatal("failed to parse 40-col emoji option screen")
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall(emoji15+"✅", "All checks green"), "", sem) {
		t.Fatal("40-col 16-emoji wrapped option label must match")
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall(emoji15, "✅ All checks green"), "", sem) {
		t.Fatal("shifted boundary on 16-emoji label must be rejected")
	}

	// (2) 40 cols: 16 CJK chars (15 on row 1, 1 on row 2).
	cjk15 := strings.Repeat("中", 15)
	cjkScreen := makeScreen(cjk15, "文", "中文说明")
	sem, ok = ParseClaudePromptSemantic(cjkScreen)
	if !ok {
		t.Fatal("failed to parse 40-col CJK option screen")
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall(cjk15+"文", "中文说明"), "", sem) {
		t.Fatal("40-col CJK wrapped option label must match")
	}

	// (3) 40 cols: combining marks (e + U+0301 is 1 column each; 31 on row 1 -> col 38, 1 on row 2).
	comb31 := strings.Repeat("e\u0301", 31)
	combScreen := makeScreen(comb31, "e\u0301", "Combining accents")
	sem, ok = ParseClaudePromptSemantic(combScreen)
	if !ok {
		t.Fatal("failed to parse 40-col combining-mark option screen")
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall(comb31+"e\u0301", "Combining accents"), "", sem) {
		t.Fatal("40-col combining-mark wrapped option label must match")
	}
	// Short combining label (10 cols) wrapped prematurely onto row 2 must be rejected.
	shortCombScreen := makeScreen(strings.Repeat("e\u0301", 10), "e\u0301", "Combining accents")
	sem, ok = ParseClaudePromptSemantic(shortCombScreen)
	if !ok {
		t.Fatal("failed to parse short combining-mark screen")
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall(strings.Repeat("e\u0301", 11), "Combining accents"), "", sem) {
		t.Fatal("prematurely wrapped combining-mark label must be rejected")
	}
}

// Regression for review #6: tab headers must check intra-line spaces verbatim
// (no folding) and Go must verify multiSelect parity with screen checkboxes.
func TestAskHeaderIntraLineSpacesAndMultiSelect(t *testing.T) {
	makeCall := func(header string, multi bool) json.RawMessage {
		b, err := json.Marshal(map[string]any{
			"questions": []map[string]any{{
				"header":      header,
				"question":    "Proceed with QA?",
				"multiSelect": multi,
				"options": []map[string]any{
					{"label": "Yes", "description": "Run now"},
					{"label": "No", "description": "Wait"},
				},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// (1) New single-tab header "Ask · QA  验收" (two spaces) must NOT match "QA 验收".
	singleTwoSpace := strings.Join([]string{
		"────────────────────────────────────────────────",
		"  Ask · QA  验收",
		"",
		"  Proceed with QA?",
		"  ❯ 1. Yes",
		"       Run now",
		"    2. No",
		"       Wait",
		"    3. Type something else",
		"",
		"  enter to select · esc to cancel",
	}, "\n")
	sem, ok := ParseClaudePromptSemantic(singleTwoSpace)
	if !ok {
		t.Fatal("failed to parse singleTwoSpace")
	}
	if len(sem.Tabs) != 1 || sem.Tabs[0].Label != "QA  验收" {
		t.Fatalf("expected raw tab label 'QA  验收', got %+v", sem.Tabs)
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall("QA  验收", false), "", sem) {
		t.Fatal("exact two-space header 'QA  验收' must match")
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall("QA 验收", false), "", sem) {
		t.Fatal("'Ask · QA  验收' must NOT match single-space header 'QA 验收'")
	}

	// (2) Single-select screen must reject multiSelect=true.
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall("QA  验收", true), "", sem) {
		t.Fatal("single-select screen must reject multiSelect=true")
	}

	// (3) Legacy single-tab header "☐ QA  验收" must NOT match "QA 验收".
	legacyTwoSpace := strings.Replace(singleTwoSpace, "  Ask · QA  验收", "  ☐ QA  验收", 1)
	semLeg, ok := ParseClaudePromptSemantic(legacyTwoSpace)
	if !ok {
		t.Fatal("failed to parse legacyTwoSpace")
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall("QA  验收", false), "", semLeg) {
		t.Fatal("legacy two-space header must match verbatim")
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall("QA 验收", false), "", semLeg) {
		t.Fatal("legacy '☐ QA  验收' must NOT match 'QA 验收'")
	}

	// (4) Multi-select screen with checkboxes must accept multiSelect=true and reject multiSelect=false.
	multiScreen := strings.Join([]string{
		"────────────────────────────────────────────────",
		"  Ask · QA 验收",
		"",
		"  Proceed with QA?",
		"  ❯ 1. [ ] Yes",
		"           Run now",
		"    2. [ ] No",
		"           Wait",
		"    3. Type something else",
		"    Submit",
		"",
		"  space to toggle · enter to submit · esc to cancel",
	}, "\n")
	semMulti, ok := ParseClaudePromptSemantic(multiScreen)
	if !ok {
		t.Fatal("failed to parse multiScreen")
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall("QA 验收", true), "", semMulti) {
		t.Fatal("multi-select screen must match multiSelect=true")
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", makeCall("QA 验收", false), "", semMulti) {
		t.Fatal("multi-select screen with checkboxes must reject multiSelect=false")
	}

	// (5) Real testdata fixtures: flipping multiSelect must be rejected.
	for _, tc := range []struct {
		tag       string
		origMulti bool
	}{
		{"2.1.345-40x40-ask-mixed-a", false},
		{"2.1.345-40x40-ask-mixed-b", true},
	} {
		inBytes, err := os.ReadFile(filepath.Join("testdata", "prompt-wrap", tc.tag+"-input.json"))
		if err != nil {
			t.Fatal(err)
		}
		visBytes, err := os.ReadFile(filepath.Join("testdata", "prompt-wrap", tc.tag+"-visible.txt"))
		if err != nil {
			t.Fatal(err)
		}
		var c wrapMatrixCase
		if err := json.Unmarshal(inBytes, &c); err != nil {
			t.Fatal(err)
		}
		fSem, ok := ParseClaudePromptSemantic(string(visBytes))
		if !ok {
			t.Fatalf("%s: failed to parse", tc.tag)
		}
		if !ClaudeToolInputMatchesPromptVersion(c.Tool, c.Input, "", c.Version, fSem) {
			t.Fatalf("%s: genuine input must match", tc.tag)
		}
		var raw map[string]any
		if err := json.Unmarshal(c.Input, &raw); err != nil {
			t.Fatal(err)
		}
		qs := raw["questions"].([]any)
		q0 := qs[0].(map[string]any)
		q0["multiSelect"] = !tc.origMulti
		flipped, _ := json.Marshal(raw)
		if ClaudeToolInputMatchesPromptVersion(c.Tool, flipped, "", c.Version, fSem) {
			t.Fatalf("%s: flipping multiSelect (%v -> %v) must be rejected", tc.tag, tc.origMulti, !tc.origMulti)
		}
	}
}

// Regression for review #1: PromptSemantic.ContentHash must preserve intra-line
// whitespace in questions, headers, and options while ignoring wrap-break diffs.
func TestPromptSemanticContentHashPreservesIntraLineSpaces(t *testing.T) {
	makeAsk := func(header, qLines, opt1, desc1 string) string {
		return strings.Join([]string{
			"────────────────────────────────────────────────",
			header,
			"",
			qLines,
			"  ❯ 1. " + opt1,
			"       " + desc1,
			"    2. Beta",
			"       Second choice",
			"    3. Type something else",
			"",
			"  enter to select · esc to cancel",
		}, "\n")
	}

	base, ok := ParseClaudePromptSemantic(makeAsk("  Ask · QA 验收", "  Use a part?", "Alpha one", "First choice"))
	if !ok {
		t.Fatal("failed to parse base")
	}
	// Intra-line space change in question MUST change ContentHash.
	qSpace, ok := ParseClaudePromptSemantic(makeAsk("  Ask · QA 验收", "  Use  a part?", "Alpha one", "First choice"))
	if !ok {
		t.Fatal("failed to parse qSpace")
	}
	if base.ContentHash == qSpace.ContentHash {
		t.Fatal("ContentHash must change when question intra-line spaces change ('Use a part?' vs 'Use  a part?')")
	}
	// Wrap break in question MUST keep the same ContentHash.
	qWrap, ok := ParseClaudePromptSemantic(makeAsk("  Ask · QA 验收", "  Use a\n  part?", "Alpha one", "First choice"))
	if !ok {
		t.Fatal("failed to parse qWrap")
	}
	if base.ContentHash != qWrap.ContentHash {
		t.Fatal("ContentHash should ignore row-wrap break in question ('Use a part?' vs 'Use a\\npart?')")
	}
	// Intra-line space change in option label MUST change ContentHash.
	optLblSpace, ok := ParseClaudePromptSemantic(makeAsk("  Ask · QA 验收", "  Use a part?", "Alpha  one", "First choice"))
	if !ok {
		t.Fatal("failed to parse optLblSpace")
	}
	if base.ContentHash == optLblSpace.ContentHash {
		t.Fatal("ContentHash must change when option label intra-line spaces change")
	}
	// Intra-line space change in option description MUST change ContentHash.
	optDescSpace, ok := ParseClaudePromptSemantic(makeAsk("  Ask · QA 验收", "  Use a part?", "Alpha one", "First  choice"))
	if !ok {
		t.Fatal("failed to parse optDescSpace")
	}
	if base.ContentHash == optDescSpace.ContentHash {
		t.Fatal("ContentHash must change when option description intra-line spaces change")
	}
	// Wrap break in option description MUST keep the same ContentHash.
	optDescWrap, ok := ParseClaudePromptSemantic(makeAsk("  Ask · QA 验收", "  Use a part?", "Alpha one", "First\n       choice"))
	if !ok {
		t.Fatal("failed to parse optDescWrap")
	}
	if base.ContentHash != optDescWrap.ContentHash {
		t.Fatal("ContentHash should ignore row-wrap break in option description")
	}
	// Intra-line space change in tab header MUST change ContentHash.
	hdrSpace, ok := ParseClaudePromptSemantic(makeAsk("  Ask · QA  验收", "  Use a part?", "Alpha one", "First choice"))
	if !ok {
		t.Fatal("failed to parse hdrSpace")
	}
	if base.ContentHash == hdrSpace.ContentHash {
		t.Fatal("ContentHash must change when tab header intra-line spaces change")
	}
}
