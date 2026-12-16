package convo

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// requireScreenMatchRepro gates Phase-1 reproduction tests behind a unified
// environment variable so default CI stays green until Phase-2/3 fixes land.
func requireScreenMatchRepro(t *testing.T) {
	t.Helper()
	if os.Getenv("CORRAL_SCREENMATCH_REPRO") != "1" {
		t.Skip("set CORRAL_SCREENMATCH_REPRO=1 to run screen-match/receipt redesign reproduction tests")
	}
}

// 1. Codex: "Questions 9/9" inside the question body is mistaken for the
// question counter header instead of the outer "Questions 2/2" header.
//
// Source version: constructed from recorded Codex CLI v0.177.4
// request_user_input layout (see testdata/codex-width/0.177.4-* and
// testdata/dialog-scope/cases.json).
func TestScreenMatchRepro_CodexQuestionBodyEmbeddedQuestionsHeader(t *testing.T) {
	requireScreenMatchRepro(t)

	screen := strings.Join([]string{
		"  Questions 2/2",
		"  Which heading should we keep?",
		"  Questions 9/9",
		"  Pick one below.",
		"  › 1. Keep it",
		"    2. Use Appendix",
		"  tab to add notes | enter to submit answer",
	}, "\n")

	menu, ok := ParseChoiceMenuFor("codex", screen)
	if !ok || menu == nil {
		t.Fatalf("ParseChoiceMenuFor(codex) failed on valid Codex v0.177.4 2/2 question dialog")
	}
	if !strings.HasPrefix(strings.TrimSpace(menu.Subject), "Questions 2/2") {
		t.Fatalf("ParseChoiceMenuFor(codex) Subject misread embedded body text as header: got %q, want prefix %q", menu.Subject, "Questions 2/2")
	}

	call := CodexInstanceMatch{
		Status: InstanceOK,
		CallID: "call_codex_q_2of2",
		Name:   "request_user_input",
		Questions: []string{
			"Which target host should we use?",
			"Which heading should we keep?\nQuestions 9/9\nPick one below.",
		},
	}
	if !CodexPendingCallMatchesScreen(call, screen) {
		t.Fatalf("CodexPendingCallMatchesScreen rejected valid 2/2 question whose body contains 'Questions 9/9' (parsed subject=%q)", menu.Subject)
	}
}

// 2. Codex: "Questions 9/9" inside a command approval preview causes
// CodexPendingCallMatchesScreen to misclassify the command approval as a
// questionnaire and reject a valid pending exec_command call.
//
// Source version: recorded Codex CLI v0.177.4 command approval shape
// (same shape as codex_exec_preview_with_cursor_and_questions_header in
// testdata/dialog-scope/cases.json).
func TestScreenMatchRepro_CodexCommandPreviewEmbeddedQuestionsHeader(t *testing.T) {
	requireScreenMatchRepro(t)

	cmd := "cat <<'EOF'\n› 1. Example\nQuestions 9/9\nEOF"
	screen := strings.Join([]string{
		"  Would you like to run the following command?",
		"",
		"  $ cat <<'EOF'",
		"  › 1. Example",
		"  Questions 9/9",
		"  EOF",
		"",
		"  › 1. Yes, proceed (y)",
		"    2. No, and tell Codex what to do differently (esc)",
		"",
		"  Press enter to confirm or esc to cancel",
	}, "\n")

	call := CodexInstanceMatch{
		Status: InstanceOK,
		CallID: "call_codex_exec_heredoc",
		Name:   "exec_command",
		Cmd:    cmd,
	}
	if !CodexPendingCallMatchesScreen(call, screen) {
		menu, _ := ParseChoiceMenuFor("codex", screen)
		t.Fatalf("CodexPendingCallMatchesScreen misclassified exec_command preview containing 'Questions 9/9' as a question prompt (subject=%q)", menu.Subject)
	}
}

// 3. Claude Code: a quoted column-0 "──── / Bash command / echo previous" block
// in the prior assistant message above the real permission top rule gets merged
// into the active permission preview, breaking tool-input matching for "pwd".
//
// Source version: constructed from recorded Claude Code v2.1.346 Bash
// permission prompt layout (see testdata/prompt-wrap/2.1.346-140x40-bash-short-visible.txt).
func TestScreenMatchRepro_ClaudeQuotedBashCommandHeaderMergedIntoPreview(t *testing.T) {
	requireScreenMatchRepro(t)

	screen := strings.Join([]string{
		"● Example:",
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"  echo previous",
		"",
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"  pwd",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"",
		"Esc to cancel",
	}, "\n")

	sem, ok := ParseClaudePromptSemanticWithJoined(screen, screen)
	if !ok || sem == nil {
		t.Fatalf("ParseClaudePromptSemanticWithJoined failed on valid Claude v2.1.346 Bash permission screen")
	}
	if strings.Contains(sem.Subject, "echo previous") {
		t.Fatalf("Claude semantic parser crossed real top rule and merged quoted history into Subject: %q", sem.Subject)
	}
	rawInput := json.RawMessage(`{"command":"pwd"}`)
	if !ClaudeToolInputMatchesPromptVersion("Bash", rawInput, "/home/dev/sample-project", "2.1.346", sem) {
		t.Fatalf("ClaudeToolInputMatchesPromptVersion rejected valid 'pwd' call due to merged preview: subject=%q", sem.Subject)
	}
}

// 4. Claude Code: a single-line assistant reply "● main" below a finished
// AskUserQuestion dialog is indistinguishable from the subagent switcher list
// ("● main"), so findBottomPromptMenu skips it and reads the stale dialog above.
//
// Source version: constructed from recorded Claude Code v2.1.341
// AskUserQuestion + assistant reply layout (see testdata/dialog-scope/cases.json).
func TestScreenMatchRepro_ClaudeSingleLineBulletMainReplyCrossed(t *testing.T) {
	requireScreenMatchRepro(t)

	screen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"  Ask  Branch   Submit",
		"",
		"  │ Which branch should we check?",
		"",
		"❯ 1. main",
		"  2. release",
		"  3. Type something else",
		"",
		"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
		"",
		"● main",
	}, "\n")

	if sem, ok := ParseClaudePromptSemanticWithJoined(screen, screen); ok {
		t.Fatalf("ParseClaudePromptSemanticWithJoined crossed single-line assistant reply '● main' and parsed stale dialog: kind=%q options=%+v", sem.Kind, sem.Options)
	}
}

// 5. Claude Code: in a narrow pane, an option's wrapped continuation line that
// starts with a numbered prefix ("     1. Keep snapshot copies" or
// "     3. Keep snapshot copies") sits directly above the key-hint footer (no
// option below it to establish optDigitCol). ParseChoiceMenuFor rejects the
// valid dialog on "1. ...", while ParseClaudePromptSemanticWithJoined mistakes
// "3. ..." for a fabricated option 3.
//
// Source version: constructed from recorded Claude Code v2.1.341 narrow-pane
// AskUserQuestion layout (see testdata/prompt-wrap/2.1.334-44x40-ask-long-visible.txt
// and claude_ask_narrow_wrapped_option_starting_with_numbered_token in
// testdata/dialog-scope/cases.json).
func TestScreenMatchRepro_ClaudeNarrowWrappedNumberedContinuationBeforeFooter(t *testing.T) {
	requireScreenMatchRepro(t)

	screenNum1 := strings.Join([]string{
		"────────────────────────────────────────────",
		"  Ask  Backup   Submit",
		"",
		"  │ Choose backup policy:",
		"",
		"❯ 1. Keep live volumes",
		"     Standard retention mode.",
		"  2. Archive old snapshots, including",
		"     1. Keep snapshot copies",
		"",
		"  Enter to select · ↑/↓ to navigate · Esc to cancel",
	}, "\n")

	if menu, ok := ParseChoiceMenuFor("claude", screenNum1); !ok || menu == nil || len(menu.Options) != 2 {
		t.Errorf("ParseChoiceMenuFor(claude) failed on valid narrow-pane dialog with '     1. Keep snapshot copies' before footer: ok=%v menu=%+v", ok, menu)
	}

	screenNum3 := strings.Join([]string{
		"────────────────────────────────────────────",
		"  Ask  Backup   Submit",
		"",
		"  │ Choose backup policy:",
		"",
		"❯ 1. Keep live volumes",
		"     Standard retention mode.",
		"  2. Archive old snapshots, including",
		"     3. Keep snapshot copies",
		"",
		"  Enter to select · ↑/↓ to navigate · Esc to cancel",
	}, "\n")

	sem, ok := ParseClaudePromptSemanticWithJoined(screenNum3, screenNum3)
	if !ok || sem == nil {
		t.Fatalf("ParseClaudePromptSemanticWithJoined rejected valid narrow-pane Claude v2.1.341 dialog")
	}
	if len(sem.Options) != 2 {
		t.Fatalf("ParseClaudePromptSemanticWithJoined mistook indented continuation '     3. Keep snapshot copies' before footer for a fake option: got %d options (%+v), want 2", len(sem.Options), sem.Options)
	}
}

// 6. OpenCode: when a newer permission card below an old answered card has only
// painted its empty left sidebar ("  ┃") after a blank line, the horizontal
// menu scanner still returns the stale buttons from the old card above.
//
// Source version: constructed from recorded OpenCode v2.2.6+ horizontal ANSI
// permission card layout (see opencode_ansi_previous_answered_dialog in
// testdata/dialog-scope/cases.json).
func TestScreenMatchRepro_OpenCodeNewCardEmptySidebarReadsStaleButtons(t *testing.T) {
	requireScreenMatchRepro(t)

	screen := strings.Join([]string{
		"  ┃",
		"  ┃  \x1b[33m△ Permission required\x1b[0m",
		"  ┃",
		"  ┃  $ echo old",
		"  ┃",
		"  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm",
		"  ┃                                                  ~/sample-project",
		"",
		"  ┃",
	}, "\n")

	if menu, ok := ParseChoiceMenuFor("opencode", screen); ok {
		t.Fatalf("ParseChoiceMenuFor(opencode) returned stale buttons above a newly started empty '┃' card: selected=%d options=%+v", menu.Selected, menu.Options)
	}
}

// 7. OpenCode: an incomplete permission card whose command preview contains
// "[Reject]" (with no ANSI highlight and no real action bar rendered yet) has
// its bracketed text mistaken for the focused option.
//
// Source version: constructed from recorded OpenCode v2.2.6+ permission card
// layout (see testdata/dialog-scope/cases.json).
func TestScreenMatchRepro_OpenCodeBracketRejectInPreviewReadAsFocus(t *testing.T) {
	requireScreenMatchRepro(t)

	screen := strings.Join([]string{
		"  ┃  △ Permission required",
		"  ┃  $ cat <<'EOF'",
		"  ┃   Allow once   Always allow   [Reject]",
	}, "\n")

	if menu, ok := ParseChoiceMenuFor("opencode", screen); ok {
		t.Fatalf("ParseChoiceMenuFor(opencode) mistook '[Reject]' in unfinished command preview for focused button: selected=%d options=%+v", menu.Selected, menu.Options)
	}
}

// 8. OpenCode: inserting a blank sidebar row ("  ┃") between the active ANSI
// button bar and the same card's "~/sample-project" path line causes the parser
// to treat it as a gap before a new card and reject a valid active menu.
//
// Source version: constructed from recorded OpenCode v2.2.6+ horizontal ANSI
// permission card layout (see opencode_ansi_previous_answered_dialog in
// testdata/dialog-scope/cases.json).
func TestScreenMatchRepro_OpenCodeSameCardBlankSidebarRowRejected(t *testing.T) {
	requireScreenMatchRepro(t)

	screen := strings.Join([]string{
		"  ┃",
		"  ┃  \x1b[33m△ Permission required\x1b[0m",
		"  ┃",
		"  ┃  $ pwd",
		"  ┃",
		"  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm",
		"  ┃",
		"  ┃                                                  ~/sample-project",
	}, "\n")

	menu, ok := ParseChoiceMenuFor("opencode", screen)
	if !ok || menu == nil {
		t.Fatalf("ParseChoiceMenuFor(opencode) rejected valid OpenCode v2.2.6+ card with blank '┃' row before path footer")
	}
	if menu.Selected != 0 || len(menu.Options) != 3 {
		t.Fatalf("unexpected parsed menu: selected=%d options=%+v", menu.Selected, menu.Options)
	}
}

// 9. Antigravity: an unfinished command approval whose preview ends on a
// heredoc containing "› 1. Preview only / 7. Detail / 2. Cancel" (real buttons
// and "Esc to cancel" footer not yet drawn) is parsed as a 2-option menu.
//
// Source version: constructed from recorded Antigravity CLI ruled command
// approval layout (see testdata/menu-parity/agy-narrow-60-col0-wrap.txt and
// testdata/dialog-scope/cases.json).
func TestScreenMatchRepro_AgyIncompleteApprovalPreviewReadAsOptions(t *testing.T) {
	requireScreenMatchRepro(t)

	screen := strings.Join([]string{
		"────────────────",
		" Run this command?",
		"   cat <<'EOF'",
		"   › 1. Preview only",
		"        7. Detail",
		"     2. Cancel",
	}, "\n")

	if menu, ok := ParseChoiceMenuFor("agy", screen); ok {
		t.Fatalf("ParseChoiceMenuFor(agy) parsed unfinished command preview (missing real options/footer) as clickable menu: selected=%d options=%+v", menu.Selected, menu.Options)
	}
}

// 10. Devin: display text ending with "↑↓ select · enter confirm · esc cancel"
// (plain ASCII "enter confirm" instead of real Devin CLI's "↵ confirm") is
// accepted as an active approval prompt.
//
// Source version: contrasted against recorded Devin CLI v3000.15.14 and
// v3000.16.11 fixtures (testdata/devin-screens/04-approve-exec.txt and
// 10-approve-exec-3000.16.11.txt), both of which render "↵ confirm".
func TestScreenMatchRepro_DevinEnterConfirmDisplayTextReadAsApproval(t *testing.T) {
	requireScreenMatchRepro(t)

	screen := strings.Join([]string{
		" ● Running command",
		" └ $ pwd",
		"  Allow",
		"❭ Deny",
		"↑↓ select · enter confirm · esc cancel",
	}, "\n")

	if ds := ParseDevinScreen(screen); ds.State == DevinStateApproval || ds.Approval != nil {
		t.Fatalf("ParseDevinScreen accepted display text with 'enter confirm' as active approval: state=%q approval=%+v", ds.State, ds.Approval)
	}
	if menu, ok := ParseChoiceMenuFor("devin", screen); ok {
		t.Fatalf("ParseChoiceMenuFor(devin) accepted display text with 'enter confirm' as active menu: selected=%d options=%+v", menu.Selected, menu.Options)
	}
}

// --- Additional Direction #3 receipt contract repros ---

// 11. Codex receipt contract: intermediate "Script running with cell ID ..."
// custom_tool_call_output (written while still waiting for approval past
// yield_time_ms) MUST NOT be treated as a final execution output for receipts.
//
// Source version: Codex CLI v0.167.2+ / v0.177.x code-mode rollout JSONL
// (see codex_bg_test.go and codex_instance_test.go).
func TestScreenMatchRepro_CodexScriptRunningIntermediateOutputAcceptedAsFinalReceipt(t *testing.T) {
	requireScreenMatchRepro(t)

	rollout := strings.Join([]string{
		`{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"call_exec_yield_1","input":"await tools.exec_command({cmd:'ls /home/dev/sample-project'})"}}`,
		`{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_exec_yield_1","output":"Script running with cell ID cell_99"}}`,
	}, "\n") + "\n"

	if HasStrictCodexCallOutput([]byte(rollout), "call_exec_yield_1") {
		t.Fatalf("HasStrictCodexCallOutput accepted intermediate 'Script running with cell ID' output as final approval receipt evidence")
	}
}

// 12. Verbatim call ID matching: neither Claude's ContainsStrictToolResult nor
// Codex's HasStrictCodexCallOutput may trim surrounding whitespace or truncate
// IDs to 128 bytes when matching final result records.
//
// Source version: Claude Code v2.1.34x JSONL & Codex CLI v0.177.x rollout JSONL.
func TestScreenMatchRepro_VerbatimCallIDMismatchWithWhitespaceAccepted(t *testing.T) {
	requireScreenMatchRepro(t)

	claudeLog := `{"type":"user","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":" toolu_exact_1 ","content":"ok","is_error":false}]}}` + "\n"
	if ContainsStrictToolResult([]byte(claudeLog), "toolu_exact_1") {
		t.Errorf("ContainsStrictToolResult matched padded tool_use_id instead of requiring verbatim equality")
	}

	prefix := strings.Repeat("a", 128)
	codexLog := `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"` + prefix + `_other","output":"ok"}}` + "\n"
	if HasStrictCodexCallOutput([]byte(codexLog), prefix+"_target") {
		t.Errorf("HasStrictCodexCallOutput matched distinct >128-byte call_id due to truncation instead of verbatim equality")
	}
}
