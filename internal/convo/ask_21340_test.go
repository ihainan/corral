package convo

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

const (
	gutterQ1 = "智能体平台的数据，推荐系统用到哪一级？（第1级：用过的能力和技能名称；第2级：自建智能体名称介绍、定时任务标题；第3级：私聊会话标题；第4级：自己发的消息原文。都需要用户在确认框里再同意一次，并且要在智能体平台加一个只读接口。）"
	gutterQ2 = "繁星没有「收藏」功能。要不要新增一个「收藏」（文章页一个按钮，「我的」里能看到收藏列表），并作为推荐信号？"
)

func mustLoadAsk21341Fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "prompt-semantic", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(b)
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
