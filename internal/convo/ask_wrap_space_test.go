package convo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A real AskUserQuestion page (Claude Code 2.1.337 against the stand-in API,
// 12-10) where the question wraps at spaces: "约 10-15⏎分钟", "不开⏎pool/on".
// The rows joined back lose those spaces, so the page never matched its own
// tool_use question and every answer from the card was refused.

const wrapSpaceQ = "今晚的范围：窗口一前做整库备份（出问题停写、恢复整库、回滚到现版本，中断约 10-15 分钟，丢失备份后的写入但可补录），" +
	"今晚做窗口一、二、三和窗口四到 pool/off（白名单只观察），不开 pool/on；动手前先用真实备份演练一遍，演练不过就顺延。这样可以吗？"

func TestAskWrappedAtSpacesMatchesItsQuestion(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "prompt-semantic", "real-2.1.337-ask-wrap-at-space.txt"))
	if err != nil {
		t.Fatal(err)
	}
	sem, ok := ParseClaudePromptSemantic(string(raw))
	if !ok || sem.Kind != PromptKindClaudeAsk {
		t.Fatalf("parse: ok=%v kind=%v, want claude_ask", ok, sem.Kind)
	}
	other := "以下变化写死在这一版代码里，部署后普通用户会看到什么？"
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", askInput(t, wrapSpaceQ, other), "", sem) {
		t.Fatalf("the page's own question does not match it; parsed %q", sem.Question)
	}
	for _, bad := range []string{
		strings.Replace(wrapSpaceQ, "10-15", "10-25", 1),
		strings.Replace(wrapSpaceQ, "pool/on", "pool/in", 1),
		strings.Replace(wrapSpaceQ, "不开", "要开", 1),
	} {
		if ClaudeToolInputMatchesPrompt("AskUserQuestion", askInput(t, bad, other), "", sem) {
			t.Fatalf("a changed question still matches: %q", bad)
		}
	}
}

func TestAskRowsMatchBreakOnlyWhitespace(t *testing.T) {
	for _, c := range []struct {
		rows []string
		want string
		ok   bool
	}{
		// Cross-row whitespace: 1 space dropped, 0 spaces (CJK/mid-word), multiple spaces split, or explicit newline.
		{[]string{"约 10-15", "分钟"}, "约 10-15 分钟", true},
		{[]string{"约 10-15", "分钟"}, "约 10-15分钟", true},
		{[]string{"Is it a", "part?"}, "Is it apart?", true},
		{[]string{"foo", "bar"}, "foo   bar", true},
		{[]string{"foo ", "  bar"}, "foo   bar", true},
		{[]string{"a  b", " c"}, "a  b  c", true},
		{[]string{"Use PostgreSQL", "or SQLite?"}, "Use PostgreSQL\nor SQLite?", true},
		{[]string{"Para 1.", "Para 2."}, "Para 1.\n\nPara 2.", true},
		// Trailing whitespace on a screen row is ignored.
		{[]string{"Use a part?   "}, "Use a part?", true},
		// Intra-line character and whitespace differences must be rejected.
		{[]string{"Is it apart?"}, "Is it a part?", false},
		{[]string{"Is it a part?"}, "Is it apart?", false},
		{[]string{"Use a part?"}, "Use apart?", false},
		{[]string{"Use  a part?"}, "Use a part?", false},
		{[]string{"Use a part?"}, "Use  a part?", false},
		{[]string{"a b\tc"}, "a b c", false},
		{[]string{"a  b", " c"}, "a b  c", false},
		{[]string{"Use PostgreSQL or SQLite?"}, "Use PostgreSQL\nor SQLite?", false},
		// Single-character mutations must be rejected.
		{[]string{"10-15"}, "10-25", false},
		{[]string{"Is it a part?"}, "Is it a part!", false},
		{[]string{"Is it a part?"}, "Is it a port?", false},
		{[]string{"约 10-15 分钟。"}, "约 10-15 分钟？", false},
		{[]string{"约 10-15 分钟"}, "约 10-15 秒钟", false},
		// Truncation rules.
		{[]string{"Which database"}, "Which database should we use?", false},
		{[]string{"Which database sho…"}, "Which database should we use?", true},
		{[]string{"Which…"}, "Which database should we use?", false},
		{[]string{"Which database"}, "Which database", true},
	} {
		if got := askRowsMatch(c.rows, c.want); got != c.ok {
			t.Errorf("askRowsMatch(%q, %q) = %v, want %v", c.rows, c.want, got, c.ok)
		}
	}
}
