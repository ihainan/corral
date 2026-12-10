package convo

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func mustLoadAsk21341Fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "prompt-semantic", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(b)
}

func ask21341Ask1Input(t *testing.T) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"questions": []map[string]any{
			{
				"header":      "Port",
				"question":    "Which port?",
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "8080", "description": "The usual"},
					{"label": "3000", "description": "Node's"},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ask21341MultiInput(t *testing.T) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"questions": []map[string]any{
			{
				"header":      "Database",
				"question":    "Which database should the service use?",
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "PostgreSQL", "description": "Relational, strong consistency"},
					{"label": "SQLite", "description": "One file, no server"},
					{"label": "Redis", "description": "In memory"},
				},
			},
			{
				"header":      "Features",
				"question":    "Which features should be on at launch?",
				"multiSelect": true,
				"options": []map[string]any{
					{"label": "Search", "description": "Full-text search"},
					{"label": "Export", "description": "CSV and JSON export"},
					{"label": "Webhooks", "description": "Call out on changes"},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ask21341LongAskInput(t *testing.T) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"questions": []map[string]any{
			{
				"header":      "平台数据",
				"question":    gutterQ1,
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "用第 2、3 级", "description": "推荐"},
					{"label": "只用第 1、2 级", "description": "保守"},
					{"label": "用到第 4 级", "description": "全部"},
				},
			},
			{
				"header":      "收藏",
				"question":    gutterQ2,
				"multiSelect": false,
				"options": []map[string]any{
					{"label": "不加，有「有用」就够", "description": "保持现状"},
					{"label": "加收藏", "description": "新增按钮"},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAsk21341FixturesParse(t *testing.T) {
	t.Run("ask1-dialog", func(t *testing.T) {
		raw := mustLoadAsk21341Fixture(t, "real-2.1.341-ask1-dialog.txt")
		sem, ok := ParseClaudePromptSemantic(raw)
		if !ok || sem.Kind != PromptKindClaudeAsk {
			t.Fatalf("parse ok=%v sem=%+v, want claude_ask", ok, sem)
		}
		if sem.HasSubmitTab || len(sem.Tabs) != 1 || sem.Tabs[0].Label != "Port" || sem.Tabs[0].Answered {
			t.Fatalf("tabs=%+v hasSubmit=%v, want [{Port false}] false", sem.Tabs, sem.HasSubmitTab)
		}
		if sem.Question != "Which port?" {
			t.Fatalf("question=%q, want Which port?", sem.Question)
		}
		if len(sem.Options) != 3 || sem.SelectedIndex != 0 {
			t.Fatalf("options=%+v selected=%d", sem.Options, sem.SelectedIndex)
		}
		if sem.Options[0].Label != "8080" || sem.Options[0].Description != "The usual" ||
			sem.Options[1].Label != "3000" || sem.Options[1].Description != "Node's" ||
			sem.Options[2].Label != "Type something else" {
			t.Fatalf("unexpected options: %+v", sem.Options)
		}

		ownRaw := mustLoadAsk21341Fixture(t, "real-2.1.341-ask1-type-else.txt")
		ownSem, ok := ParseClaudePromptSemantic(ownRaw)
		if !ok || ownSem.Kind != PromptKindClaudeAsk {
			t.Fatalf("own parse ok=%v sem=%+v", ok, ownSem)
		}
		if ownSem.SelectedIndex != 2 {
			t.Fatalf("own selected=%d, want 2", ownSem.SelectedIndex)
		}
		if diff := ComparePromptSemantic(sem, ownSem); diff != PromptDiffStateChanged {
			t.Fatalf("ComparePromptSemantic(dialog, type-else) = %s, want state_changed", diff)
		}
	})

	t.Run("askmulti-q1-and-q2", func(t *testing.T) {
		q1Raw := mustLoadAsk21341Fixture(t, "real-2.1.341-askmulti-q1.txt")
		q1, ok := ParseClaudePromptSemantic(q1Raw)
		if !ok || q1.Kind != PromptKindClaudeAsk {
			t.Fatalf("q1 parse ok=%v sem=%+v", ok, q1)
		}
		if !q1.HasSubmitTab || len(q1.Tabs) != 2 ||
			q1.Tabs[0] != (PromptTab{Label: "Database", Answered: false}) ||
			q1.Tabs[1] != (PromptTab{Label: "Features", Answered: false}) {
			t.Fatalf("q1 tabs=%+v hasSubmit=%v", q1.Tabs, q1.HasSubmitTab)
		}
		if q1.Question != "Which database should the service use?" || len(q1.Options) != 4 {
			t.Fatalf("q1 question=%q opts=%d", q1.Question, len(q1.Options))
		}

		q2MultiRaw := mustLoadAsk21341Fixture(t, "real-2.1.341-askmulti-q2-multi.txt")
		q2OwnRaw := mustLoadAsk21341Fixture(t, "real-2.1.341-askmulti-q2-own.txt")
		q2NextRaw := mustLoadAsk21341Fixture(t, "real-2.1.341-askmulti-q2-next.txt")

		q2Multi, ok := ParseClaudePromptSemantic(q2MultiRaw)
		if !ok || q2Multi.Kind != PromptKindClaudeAsk {
			t.Fatalf("q2Multi parse ok=%v sem=%+v", ok, q2Multi)
		}
		if !SamePromptTabSet(q1, q2Multi) {
			t.Fatalf("expected SamePromptTabSet(q1, q2Multi) == true")
		}
		if q2Multi.Tabs[0] != (PromptTab{Label: "Database", Answered: true}) ||
			q2Multi.Tabs[1] != (PromptTab{Label: "Features", Answered: true}) {
			t.Fatalf("q2Multi tabs=%+v", q2Multi.Tabs)
		}
		if !slices.Equal(q2Multi.CheckedSet, []int{1, 3}) {
			t.Fatalf("q2Multi CheckedSet=%v, want [1 3]", q2Multi.CheckedSet)
		}
		if len(q2Multi.Options) != 5 || !q2Multi.Options[4].IsSubmit || q2Multi.Options[4].Label != "Next" || q2Multi.Options[4].Target != "Next" {
			t.Fatalf("q2Multi options=%+v", q2Multi.Options)
		}
		if q2Multi.SelectedIndex != 0 {
			t.Fatalf("q2Multi selected=%d, want 0", q2Multi.SelectedIndex)
		}

		q2Own, ok := ParseClaudePromptSemantic(q2OwnRaw)
		if !ok || q2Own.SelectedIndex != 3 {
			t.Fatalf("q2Own parse ok=%v selected=%d", ok, q2Own.SelectedIndex)
		}
		if ComparePromptSemantic(q2Multi, q2Own) != PromptDiffStateChanged {
			t.Fatalf("expected state_changed between q2Multi and q2Own")
		}

		q2Next, ok := ParseClaudePromptSemantic(q2NextRaw)
		if !ok || q2Next.SelectedIndex != 4 {
			t.Fatalf("q2Next parse ok=%v selected=%d", ok, q2Next.SelectedIndex)
		}
		if tgt, ok := q2Next.SelectedTarget(); !ok || tgt != "Next" {
			t.Fatalf("q2Next SelectedTarget=(%q, %v), want (Next, true)", tgt, ok)
		}
		if ComparePromptSemantic(q2Multi, q2Next) != PromptDiffStateChanged {
			t.Fatalf("expected state_changed between q2Multi and q2Next")
		}
	})

	t.Run("longask-q1-q2-and-reviews", func(t *testing.T) {
		q1, ok := ParseClaudePromptSemantic(mustLoadAsk21341Fixture(t, "real-2.1.341-longask-q1.txt"))
		if !ok || q1.Kind != PromptKindClaudeAsk || q1.Question != gutterQ1 {
			t.Fatalf("longask q1 ok=%v kind=%v q=%q", ok, q1.Kind, q1.Question)
		}
		q2, ok := ParseClaudePromptSemantic(mustLoadAsk21341Fixture(t, "real-2.1.341-longask-q2.txt"))
		if !ok || q2.Kind != PromptKindClaudeAsk || q2.Question != gutterQ2 {
			t.Fatalf("longask q2 ok=%v kind=%v q=%q", ok, q2.Kind, q2.Question)
		}
		if !q2.Tabs[0].Answered || q2.Tabs[1].Answered {
			t.Fatalf("longask q2 tabs=%+v", q2.Tabs)
		}

		revPartial, ok := ParseClaudePromptSemantic(mustLoadAsk21341Fixture(t, "real-2.1.341-longask-review-partial.txt"))
		if !ok || revPartial.Kind != PromptKindClaudeReview {
			t.Fatalf("revPartial ok=%v sem=%+v", ok, revPartial)
		}
		if len(revPartial.ReviewEntries) != 2 ||
			revPartial.ReviewEntries[0] != (PromptReviewEntry{Header: "平台数据", Answer: "Not answered"}) ||
			revPartial.ReviewEntries[1] != (PromptReviewEntry{Header: "收藏", Answer: "不加，有「有用」就够"}) {
			t.Fatalf("revPartial entries=%+v", revPartial.ReviewEntries)
		}
		if revPartial.Tabs[0].Answered || !revPartial.Tabs[1].Answered {
			t.Fatalf("revPartial tabs=%+v", revPartial.Tabs)
		}

		for _, name := range []string{"real-2.1.341-longaskd-review-all.txt", "real-2.1.340-longask-review-all.txt"} {
			revAll, ok := ParseClaudePromptSemantic(mustLoadAsk21341Fixture(t, name))
			if !ok || revAll.Kind != PromptKindClaudeReview {
				t.Fatalf("%s ok=%v sem=%+v", name, ok, revAll)
			}
			if len(revAll.ReviewEntries) != 2 ||
				revAll.ReviewEntries[0] != (PromptReviewEntry{Header: "平台数据", Answer: "用到第 4 级"}) ||
				revAll.ReviewEntries[1] != (PromptReviewEntry{Header: "收藏", Answer: "不加，有「有用」就够"}) {
				t.Fatalf("%s entries=%+v", name, revAll.ReviewEntries)
			}
			if !revAll.Tabs[0].Answered || !revAll.Tabs[1].Answered {
				t.Fatalf("%s tabs=%+v", name, revAll.Tabs)
			}
			if ComparePromptSemantic(revPartial, revAll) != PromptDiffContentChanged {
				t.Fatalf("expected content_changed between partial and full review (%s)", name)
			}
		}
	})

	t.Run("cancelled-screen-rejected", func(t *testing.T) {
		raw := mustLoadAsk21341Fixture(t, "real-2.1.341-longaskd-cancelled.txt")
		if sem, ok := ParseClaudePromptSemantic(raw); ok {
			t.Fatalf("expected cancelled screen rejected, got %+v", sem)
		}
	})
}

func TestAsk21341VerifyMatchingAndRejections(t *testing.T) {
	ask1In := ask21341Ask1Input(t)
	multiIn := ask21341MultiInput(t)
	longIn := ask21341LongAskInput(t)

	// Positive matches for all real fixtures.
	positiveCases := []struct {
		file  string
		input json.RawMessage
	}{
		{"real-2.1.341-ask1-dialog.txt", ask1In},
		{"real-2.1.341-ask1-type-else.txt", ask1In},
		{"real-2.1.341-askmulti-q1.txt", multiIn},
		{"real-2.1.341-askmulti-q2-multi.txt", multiIn},
		{"real-2.1.341-askmulti-q2-own.txt", multiIn},
		{"real-2.1.341-askmulti-q2-next.txt", multiIn},
		{"real-2.1.341-longask-q1.txt", longIn},
		{"real-2.1.341-longask-q2.txt", longIn},
		{"real-2.1.341-longask-review-partial.txt", longIn},
		{"real-2.1.341-longaskd-review-all.txt", longIn},
		{"real-2.1.340-longask-review-all.txt", longIn},
	}
	for _, tc := range positiveCases {
		t.Run("match/"+tc.file, func(t *testing.T) {
			sem, ok := ParseClaudePromptSemantic(mustLoadAsk21341Fixture(t, tc.file))
			if !ok {
				t.Fatalf("failed to parse %s", tc.file)
			}
			if !ClaudeToolInputMatchesPrompt("AskUserQuestion", tc.input, "", sem) {
				t.Fatalf("ClaudeToolInputMatchesPrompt rejected valid fixture %s", tc.file)
			}
		})
	}

	// Positive multi-select compact review (comma-separated option labels).
	t.Run("match/multi-select-review", func(t *testing.T) {
		screen := strings.Join([]string{
			"────────────────────────────────────────────────────────────────────────────────",
			"  Ask  Database ✔   Features ✔   Submit",
			"",
			"  Database:  SQLite",
			"  Features:  Search, Webhooks",
			"",
			"  ❯ 1. Submit answers",
			"    2. Cancel",
			"",
			"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
		}, "\n")
		sem, ok := ParseClaudePromptSemantic(screen)
		if !ok || sem.Kind != PromptKindClaudeReview {
			t.Fatalf("parse multi-select review ok=%v sem=%+v", ok, sem)
		}
		if !ClaudeToolInputMatchesPrompt("AskUserQuestion", multiIn, "", sem) {
			t.Fatalf("expected valid multi-select compact review to match")
		}
		// The user's own words from "Type something else" stand beside the picks.
		ownItem := strings.Replace(screen, "Search, Webhooks", "Search, audit log", 1)
		if sOwn, ok := ParseClaudePromptSemantic(ownItem); !ok || !ClaudeToolInputMatchesPrompt("AskUserQuestion", multiIn, "", sOwn) {
			t.Fatalf("multi-select review with the user's own words must match")
		}
	})

	// The user typed their own answer to question 1 (real 2.1.341 screen: "Database:  MySQL").
	t.Run("own-words-answer-review-matches", func(t *testing.T) {
		raw := mustLoadAsk21341Fixture(t, "real-2.1.341-askmulti-review-own-words.txt")
		sem, ok := ParseClaudePromptSemantic(raw)
		if !ok || sem.Kind != PromptKindClaudeReview || len(sem.ReviewEntries) != 2 || sem.ReviewEntries[0].Answer != "MySQL" {
			t.Fatalf("parse own-words review ok=%v sem=%+v", ok, sem)
		}
		if !ClaudeToolInputMatchesPrompt("AskUserQuestion", multiIn, "", sem) {
			t.Fatalf("a review with the user's own answer must match its tool_use")
		}
		// The headers still tie it to this tool_use: another header is refused.
		bad := strings.Replace(raw, "  Database:  MySQL", "  Datastore:  MySQL", 1)
		if sBad, ok := ParseClaudePromptSemantic(bad); ok && ClaudeToolInputMatchesPrompt("AskUserQuestion", multiIn, "", sBad) {
			t.Fatalf("own-words review under a wrong header must be rejected")
		}
	})

	// Negative cases: compact review tampering must ALWAYS be rejected.
	revAllRaw := mustLoadAsk21341Fixture(t, "real-2.1.341-longaskd-review-all.txt")
	revPartialRaw := mustLoadAsk21341Fixture(t, "real-2.1.341-longask-review-partial.txt")

	// An answer that is no option is the user's own words, shown on the card as on screen (the classic review never
	// compared its answer lines either); refusing it sent every typed answer back to the terminal.
	t.Run("review-own-words-answer-matches", func(t *testing.T) {
		own := strings.Replace(revAllRaw, "用到第 4 级", "先只做到第 2 级", 1)
		sem, ok := ParseClaudePromptSemantic(own)
		if !ok {
			t.Fatalf("expected structurally valid screen to parse")
		}
		if !ClaudeToolInputMatchesPrompt("AskUserQuestion", longIn, "", sem) {
			t.Fatalf("review with the user's own answer must match")
		}
	})

	t.Run("reject/review-wrong-header-summary", func(t *testing.T) {
		tampered := strings.Replace(revAllRaw, "平台数据:", "错误标题:", 1)
		sem, ok := ParseClaudePromptSemantic(tampered)
		if !ok {
			t.Fatalf("expected structurally valid screen to parse")
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", longIn, "", sem) {
			t.Fatalf("review with wrong summary header must be rejected")
		}
	})

	t.Run("reject/review-wrong-header-both", func(t *testing.T) {
		tampered := strings.ReplaceAll(revAllRaw, "平台数据", "错误标题")
		sem, ok := ParseClaudePromptSemantic(tampered)
		if !ok {
			t.Fatalf("expected structurally valid screen to parse")
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", longIn, "", sem) {
			t.Fatalf("review with wrong header in both tab bar and summary must be rejected")
		}
	})

	t.Run("reject/review-extra-question", func(t *testing.T) {
		tampered := strings.Replace(
			revAllRaw,
			"  Ask  平台数据 ✔   收藏 ✔   Submit",
			"  Ask  平台数据 ✔   收藏 ✔   额外题 ✔   Submit",
			1,
		)
		tampered = strings.Replace(
			tampered,
			"  收藏:      不加，有「有用」就够",
			"  收藏:      不加，有「有用」就够\n  额外题:    随便答",
			1,
		)
		sem, ok := ParseClaudePromptSemantic(tampered)
		if !ok {
			t.Fatalf("expected structurally valid screen to parse")
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", longIn, "", sem) {
			t.Fatalf("review with extra question must be rejected")
		}
	})

	t.Run("reject/review-missing-question", func(t *testing.T) {
		tampered := strings.Replace(revAllRaw, "  收藏:      不加，有「有用」就够\n", "", 1)
		sem, ok := ParseClaudePromptSemantic(tampered)
		if !ok {
			t.Fatalf("expected structurally valid screen to parse")
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", longIn, "", sem) {
			t.Fatalf("review with missing question row must be rejected")
		}
	})

	t.Run("reject/review-tab-check-disagrees-with-not-answered", func(t *testing.T) {
		tampered := strings.Replace(revPartialRaw, "  Ask  平台数据   收藏 ✔   Submit", "  Ask  平台数据 ✔   收藏 ✔   Submit", 1)
		sem, ok := ParseClaudePromptSemantic(tampered)
		if !ok {
			t.Fatalf("expected structurally valid screen to parse")
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", longIn, "", sem) {
			t.Fatalf("review where tab says answered but row says Not answered must be rejected")
		}
	})

	t.Run("reject/question-text-changed-one-char", func(t *testing.T) {
		q1Raw := mustLoadAsk21341Fixture(t, "real-2.1.341-longask-q1.txt")
		tampered := strings.Replace(q1Raw, "定时任务标题", "定时任务内容", 1)
		sem, ok := ParseClaudePromptSemantic(tampered)
		if !ok {
			t.Fatalf("expected altered question screen to parse")
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", longIn, "", sem) {
			t.Fatalf("question page with one-word edit must be rejected")
		}

		ask1Raw := mustLoadAsk21341Fixture(t, "real-2.1.341-ask1-dialog.txt")
		tampered1 := strings.Replace(ask1Raw, "Which port?", "Which host?", 1)
		sem1, ok := ParseClaudePromptSemantic(tampered1)
		if !ok {
			t.Fatalf("expected altered ask1 screen to parse")
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", ask1In, "", sem1) {
			t.Fatalf("single-question page with edited text must be rejected")
		}
	})

	t.Run("reject/question-tab-header-altered", func(t *testing.T) {
		q1Raw := mustLoadAsk21341Fixture(t, "real-2.1.341-longask-q1.txt")
		tampered := strings.Replace(q1Raw, "  Ask  平台数据   收藏   Submit", "  Ask  平台数据   伪造标签   Submit", 1)
		sem, ok := ParseClaudePromptSemantic(tampered)
		if !ok {
			t.Fatalf("expected screen to parse")
		}
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", longIn, "", sem) {
			t.Fatalf("question page with mismatched tab header must be rejected")
		}
	})

	t.Run("subagent-released-prompt-matches-and-rejects", func(t *testing.T) {
		rec, ok := ExtractReleasedSubagentPrompt("req-1", "AskUserQuestion", longIn, "/tmp", "agent-1", "Explore", time.Now())
		if !ok {
			t.Fatalf("ExtractReleasedSubagentPrompt failed")
		}
		subRev := strings.Replace(
			revAllRaw,
			"  Ask  平台数据 ✔   收藏 ✔   Submit",
			"  Ask  平台数据 ✔   收藏 ✔   Submit · from the Explore agent",
			1,
		)
		sem, ok := ParseClaudePromptSemantic(subRev)
		if !ok || sem == nil || sem.Kind != PromptKindClaudeReview || sem.AgentType != "Explore" {
			t.Fatalf("subagent compact review parse ok=%v sem=%+v", ok, sem)
		}
		if !rec.MatchesPromptSemantic(sem) {
			t.Fatalf("released subagent prompt should match valid compact review")
		}
		badSubRev := strings.Replace(subRev, "平台数据:  用到第 4 级", "伪造标题:  用到第 4 级", 1) // a header not in tool_use
		badSem, ok := ParseClaudePromptSemantic(badSubRev)
		if ok && rec.MatchesPromptSemantic(badSem) {
			t.Fatalf("released subagent prompt must reject tampered compact review")
		}
	})
}

func TestAsk21341StepSemanticKeyAndEnter(t *testing.T) {
	origSched := SemanticStepPollSchedule
	origPause := MenuEnterRepaintPause
	SemanticStepPollSchedule = []time.Duration{0}
	MenuEnterRepaintPause = 0
	t.Cleanup(func() {
		SemanticStepPollSchedule = origSched
		MenuEnterRepaintPause = origPause
	})

	q2OwnRaw := mustLoadAsk21341Fixture(t, "real-2.1.341-askmulti-q2-own.txt")
	q2NextRaw := mustLoadAsk21341Fixture(t, "real-2.1.341-askmulti-q2-next.txt")
	q1LongRaw := mustLoadAsk21341Fixture(t, "real-2.1.341-longask-q1.txt")
	q2LongRaw := mustLoadAsk21341Fixture(t, "real-2.1.341-longask-q2.txt")
	revAllRaw := mustLoadAsk21341Fixture(t, "real-2.1.341-longaskd-review-all.txt")

	// 1. Stepping down from "4. [ ] Type something else" to "Next", then Enter on "Next".
	cur, ok := ParseClaudePromptSemantic(q2OwnRaw)
	if !ok {
		t.Fatal("parse q2Own")
	}
	live := q2OwnRaw
	nextSem, err := StepSemanticKey(
		context.Background(),
		cur,
		"down",
		nil,
		func(context.Context) (string, error) { return live, nil },
		func(context.Context) error { live = q2NextRaw; return nil },
	)
	if err != nil {
		t.Fatalf("StepSemanticKey down to Next failed: %v", err)
	}
	if nextSem.SelectedIndex != 4 {
		t.Fatalf("SelectedIndex = %d, want 4 (Next)", nextSem.SelectedIndex)
	}

	// PressMenuEnterSemantic verifies "Next" target and rejects mismatched "Submit".
	if _, err := PressMenuEnterSemantic(
		context.Background(),
		nextSem.ContentHash,
		nextSem.StateHash,
		"Submit",
		false,
		nil,
		func(context.Context) (string, error) { return q2NextRaw, nil },
		func(context.Context) error { t.Fatal("must not press Enter on wrong target"); return nil },
	); err != ErrMenuChanged {
		t.Fatalf("expected ErrMenuChanged for Submit on Next row, got %v", err)
	}
	entered := false
	if _, err := PressMenuEnterSemantic(
		context.Background(),
		nextSem.ContentHash,
		nextSem.StateHash,
		"Next",
		false,
		nil,
		func(context.Context) (string, error) { return q2NextRaw, nil },
		func(context.Context) error { entered = true; return nil },
	); err != nil || !entered {
		t.Fatalf("PressMenuEnterSemantic on Next failed: err=%v entered=%v", err, entered)
	}

	// 2. Left/Right while cursor is on "Type something else" does NOT expect a tab switch.
	sentLeft := false
	if _, err := StepSemanticKey(
		context.Background(),
		cur,
		"left",
		nil,
		func(context.Context) (string, error) { return q2OwnRaw, nil },
		func(context.Context) error { sentLeft = true; return nil },
	); err != nil || !sentLeft {
		t.Fatalf("Left on Type something else should succeed without demanding tab switch: err=%v sent=%v", err, sentLeft)
	}

	// 3. Tab / Right switches tabs when cursor is on a normal option (Q1 -> Q2 -> Review).
	q1Sem, ok := ParseClaudePromptSemantic(q1LongRaw)
	if !ok {
		t.Fatal("parse q1Long")
	}
	live = q1LongRaw
	q2Sem, err := StepSemanticKey(
		context.Background(),
		q1Sem,
		"right",
		nil,
		func(context.Context) (string, error) { return live, nil },
		func(context.Context) error { live = q2LongRaw; return nil },
	)
	if err != nil || q2Sem.Question != gutterQ2 {
		t.Fatalf("Right tab switch Q1->Q2 failed: err=%v sem=%+v", err, q2Sem)
	}
	revSem, err := StepSemanticKey(
		context.Background(),
		q2Sem,
		"tab",
		nil,
		func(context.Context) (string, error) { return live, nil },
		func(context.Context) error { live = revAllRaw; return nil },
	)
	if err != nil || revSem.Kind != PromptKindClaudeReview {
		t.Fatalf("Tab switch Q2->Review failed: err=%v sem=%+v", err, revSem)
	}
}
