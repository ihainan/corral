package web

import (
	"strings"
	"testing"
)

func TestNotifyDialogScopeActiveDialogAndAgyHeader(t *testing.T) {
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

	// Item 4: Antigravity notification header scan must not cross the active
	// dialog's "Requesting permission for:" header into an earlier approval's command.
	agyDouble := strings.Join([]string{
		strings.Repeat("─", 60),
		"Requesting permission for:",
		"  echo old_cmd_leak",
		"Run this command?",
		"> 1. Yes, run command",
		"  2. No, cancel",
		"esc to cancel",
		"",
		"Requesting permission for:",
		"  pwd",
		"Run this command?",
		"> 1. Yes, run command",
		"  2. No, cancel",
		"esc to cancel",
	}, "\n")

	wa := waitQuestionFor("agy", agyDouble)
	if wa.kind != waitKindApprove {
		t.Fatalf("waitQuestionFor(agy double approval) kind = %q, want %q (question=%q)", wa.kind, waitKindApprove, wa.question)
	}
	if !strings.Contains(wa.command, "pwd") && !strings.Contains(wa.question, "pwd") {
		t.Fatalf("waitQuestionFor(agy double approval) missing active command pwd: q=%q cmd=%q", wa.question, wa.command)
	}
	if strings.Contains(wa.command, "echo old_cmd_leak") || strings.Contains(wa.question, "echo old_cmd_leak") ||
		strings.Contains(wa.command, "Yes, run command") || strings.Contains(wa.question, "Yes, run command") {
		t.Fatalf("waitQuestionFor(agy double approval) leaked previous approval: q=%q cmd=%q", wa.question, wa.command)
	}
}

func TestDedupDialogScopeCodexSummaryAndUnreadableScreen(t *testing.T) {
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
	if hBase != "codex-q:2/2:submit" || hHist != "codex-q:2/2:submit" {
		t.Fatalf("codexDedupStateHash = (base=%q, hist=%q), want codex-q:2/2:submit", hBase, hHist)
	}

	// Item 5a: standalone "Questions 1/2" inside a "• Summary:" block directly
	// above "Questions 2/2" must NOT pollute the dedup token.
	summaryAboveQ2 := strings.Join([]string{
		"• Summary:",
		"  Questions 1/2",
		"  Chose dev.",
		"",
		"  Questions 2/2",
		"  Which region?",
		"  › 1. West",
		"    2. East",
		"  tab to add notes | enter to submit answer",
	}, "\n")
	if got := codexDedupStateHash(summaryAboveQ2, []string{"enter"}, ""); got != "codex-q:2/2:submit" {
		t.Fatalf("codexDedupStateHash(summaryAboveQ2) = %q, want codex-q:2/2:submit", got)
	}

	// Item 5b: when menu parsing fails (e.g. finished turn or unreadable screen),
	// codexDedupStateHash must NEVER fall back to scanning raw screen text.
	unreadableWithOldHeader := strings.Join([]string{
		"• Summary:",
		"  Questions 1/2",
		"  Chose dev.",
		"  All done.",
	}, "\n")
	if got := codexDedupStateHash(unreadableWithOldHeader, []string{"enter"}, ""); got != "codex:submit" {
		t.Fatalf("codexDedupStateHash(unreadableWithOldHeader) = %q, want codex:submit (must not scan raw screen)", got)
	}
}
