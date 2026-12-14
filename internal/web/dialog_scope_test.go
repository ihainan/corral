package web

import (
	"strings"
	"testing"
)

func TestWaitQuestionScopesToActiveDialog(t *testing.T) {
	claudeAsk := strings.Join([]string{
		"❯ 1. HISTORY_LEAK_1 默认配额设得太高了。",
		"  2. HISTORY_LEAK_2 保留周期改成 30 天。",
		"",
		"  ⎿  5 skills available",
		"",
		strings.Repeat("─", 100),
		"  Ask  默认配额   保留周期   Submit",
		"",
		"  │ 项目的默认存储上限应该设为多少？",
		"",
		"❯ 1. 方案甲 — 16GB (Recommended)",
		"     适合大多数轻量研发任务。",
		"  2. 方案乙 — 32GB",
		"     留有更多本地构建缓存余量。",
		"  3. Type something else",
		"",
		"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
	}, "\n")

	w := waitQuestionFor("claude", claudeAsk)
	if w.kind != waitKindQuestion {
		t.Fatalf("waitQuestionFor(claude ask) kind = %q, want %q (question=%q)", w.kind, waitKindQuestion, w.question)
	}
	if !strings.Contains(w.question, "默认存储上限") {
		t.Fatalf("waitQuestionFor(claude ask) question = %q, want bottom dialog question", w.question)
	}
	if strings.Contains(w.question, "HISTORY_LEAK") {
		t.Fatalf("waitQuestionFor(claude ask) leaked chat history: %q", w.question)
	}

	codexApproval := strings.Join([]string{
		"› 1. CODEX_HISTORY_1 check quotas",
		"  2. CODEX_HISTORY_2 inspect ttl",
		"",
		"• Let me inspect the config file.",
		"",
		"  Would you like to run the following command?",
		"",
		"  $ cat config.yaml",
		"",
		"  › 1. Yes, proceed (y)",
		"    2. No, and tell Codex what to do differently (esc)",
		"",
		"  Press enter to confirm or esc to cancel",
	}, "\n")

	wc := waitQuestionFor("codex", codexApproval)
	if wc.kind != waitKindApprove {
		t.Fatalf("waitQuestionFor(codex approval) kind = %q, want %q (question=%q)", wc.kind, waitKindApprove, wc.question)
	}
	if strings.Contains(wc.question, "CODEX_HISTORY") {
		t.Fatalf("waitQuestionFor(codex approval) leaked chat history: %q", wc.question)
	}
}

func TestCodexDedupStateHashIgnoresChatHistoryQuestionHeader(t *testing.T) {
	bottom := strings.Join([]string{
		"  Questions 2/2",
		"  Which branch should we target?",
		"",
		"  › 1. main (Recommended)",
		"    2. release",
		"    3. Type something else",
		"",
		"  tab to add notes | enter to submit answer",
	}, "\n")
	withHistory := strings.Join([]string{
		"› Earlier it said Question 1/3 in chat history.",
		"• Noted, moving to the next question.",
		"",
		bottom,
	}, "\n")

	hBase := codexDedupStateHash(bottom, []string{"enter"}, "")
	hHist := codexDedupStateHash(withHistory, []string{"enter"}, "")
	if hBase == "" || hHist == "" {
		t.Fatalf("codexDedupStateHash returned empty hash: base=%q hist=%q", hBase, hHist)
	}
	if hBase != hHist {
		t.Fatalf("codexDedupStateHash polluted by chat history Question 1/3: base=%q hist=%q", hBase, hHist)
	}
}
