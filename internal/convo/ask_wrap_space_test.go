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

func TestAskTextKeyIgnoresOnlySpaces(t *testing.T) {
	if askTextKey("约 10-15 分钟") != askTextKey("约 10-15分钟") || askTextKey("a b\tc") != "abc" {
		t.Fatal("spaces are not ignored")
	}
	if askTextKey("10-15") == askTextKey("10-25") {
		t.Fatal("text differences are ignored")
	}
}
