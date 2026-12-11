package convo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Real "Review your answers" pages (Claude Code 2.1.335 from a production
// refusal on 12-10, 2.1.337 drawn against the stand-in API) draw a vertical
// rule down the left of each question. A question long enough to wrap used to
// reassemble as "…名│ 称介绍…" and never match its own tool_use input, so
// every Submit on such a page was refused as prompt_content_mismatch.

const (
	gutterQ1 = "智能体平台的数据，推荐系统用到哪一级？（第1级：用过的能力和技能名称；第2级：自建智能体名称介绍、定时任务标题；第3级：私聊会话标题；第4级：自己发的消息原文。都需要用户在确认框里再同意一次，并且要在智能体平台加一个只读接口。）"
	gutterQ2 = "繁星没有「收藏」功能。要不要新增一个「收藏」（文章页一个按钮，「我的」里能看到收藏列表），并作为推荐信号？"
)

func askInput(t *testing.T, qs ...string) json.RawMessage {
	t.Helper()
	var list []map[string]any
	for _, q := range qs {
		list = append(list, map[string]any{"question": q})
	}
	b, err := json.Marshal(map[string]any{"questions": list})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReviewWithGutterMatchesWrappedQuestions(t *testing.T) {
	for _, name := range []string{"real-2.1.335-review-gutter-wrapped.txt", "real-2.1.337-review-gutter-wrapped.txt"} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "prompt-semantic", name))
			if err != nil {
				t.Fatal(err)
			}
			sem, ok := ParseClaudePromptSemantic(string(raw))
			if !ok || sem.Kind != PromptKindClaudeReview {
				t.Fatalf("parse: ok=%v kind=%v, want claude_review", ok, sem.Kind)
			}
			if !ClaudeToolInputMatchesPrompt("AskUserQuestion", askInput(t, gutterQ1, gutterQ2), "", sem) {
				t.Fatalf("the page's own two questions do not match it")
			}
			// Still refused when the page is not the one asked.
			changed := strings.Replace(gutterQ1, "定时任务标题", "定时任务内容", 1)
			if ClaudeToolInputMatchesPrompt("AskUserQuestion", askInput(t, changed, gutterQ2), "", sem) {
				t.Fatalf("a question changed in its wrapped middle still matches")
			}
			if ClaudeToolInputMatchesPrompt("AskUserQuestion", askInput(t, gutterQ1, gutterQ2, "第三个问题不在页面上？"), "", sem) {
				t.Fatalf("a question not on the page still matches")
			}
			// The page lists both questions: a tool_use with only one of them is
			// another set of questions.
			if ClaudeToolInputMatchesPrompt("AskUserQuestion", askInput(t, gutterQ2), "", sem) {
				t.Fatalf("one of the page's two questions alone still matches")
			}
		})
	}
}

func TestStripReviewGutterOnlyAtRowStart(t *testing.T) {
	cases := map[string]string{
		" │ ● 问题": "● 问题",
		" │   续行": "续行",
		"│":       "",
		"● a │ b": "● a │ b",
		"   → 答案": "→ 答案",
		"┃ ● Q":   "● Q",
	}
	for in, want := range cases {
		if got := stripReviewGutter(in); got != want {
			t.Errorf("stripReviewGutter(%q) = %q, want %q", in, got, want)
		}
	}
}
