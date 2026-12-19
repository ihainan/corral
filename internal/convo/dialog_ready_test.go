package convo

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type dialogReadyGoldenChoice struct {
	Key          string `json:"key"`
	Number       int    `json:"number"`
	Label        string `json:"label"`
	RawLabel     string `json:"rawLabel"`
	WrappedLabel string `json:"wrappedLabel"`
}

type dialogReadyGoldenEntry struct {
	Ready    bool                      `json:"ready"`
	Reason   string                    `json:"reason"`
	Selected int                       `json:"selected"`
	Subject  string                    `json:"subject"`
	Choices  []dialogReadyGoldenChoice `json:"choices"`
}

func loadDialogReadyGolden(t *testing.T) map[string]dialogReadyGoldenEntry {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "dialog-scope", "dialog_ready_golden.json"))
	if err != nil {
		t.Fatalf("read dialog_ready_golden.json: %v", err)
	}
	var out map[string]dialogReadyGoldenEntry
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("parse dialog_ready_golden.json: %v", err)
	}
	return out
}

func TestCheckDialogReadyMatchesDialogScopeMatrix(t *testing.T) {
	cases := loadDialogScopeCases(t)
	golden := loadDialogReadyGolden(t)
	if len(golden) != len(cases) {
		t.Fatalf("dialog_ready_golden.json count=%d, cases.json count=%d", len(golden), len(cases))
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			want, ok := golden[tc.Name]
			if !ok {
				t.Fatalf("missing golden entry for %q", tc.Name)
			}
			rd := CheckDialogReady(tc.Agent, tc.Screen)
			if rd.Ready != tc.ExpectOK || rd.Ready != want.Ready {
				t.Fatalf("CheckDialogReady(%q) Ready=%v (reason=%q), want expect_ok=%v golden=%v", tc.Agent, rd.Ready, rd.Reason, tc.ExpectOK, want.Ready)
			}
			if !rd.Ready {
				if rd.Reason == "" || rd.Reason != want.Reason {
					t.Fatalf("CheckDialogReady(%q) Reason=%q, want golden %q", tc.Agent, rd.Reason, want.Reason)
				}
				return
			}
			if rd.Menu == nil {
				t.Fatalf("CheckDialogReady(%q) returned nil Menu on ready screen", tc.Agent)
			}
			if rd.Menu.Selected != tc.Selected || rd.Menu.Selected != want.Selected {
				t.Fatalf("CheckDialogReady(%q) Selected=%d, want tc=%d golden=%d", tc.Agent, rd.Menu.Selected, tc.Selected, want.Selected)
			}
			if rd.Menu.Subject != want.Subject {
				t.Fatalf("CheckDialogReady(%q) Subject=\n%q\nwant golden:\n%q", tc.Agent, rd.Menu.Subject, want.Subject)
			}
			if len(rd.Menu.Options) != len(tc.Labels) || len(rd.Menu.Options) != len(want.Choices) {
				t.Fatalf("CheckDialogReady(%q) options=%d, want tc=%d golden=%d", tc.Agent, len(rd.Menu.Options), len(tc.Labels), len(want.Choices))
			}
			for i, wc := range want.Choices {
				got := rd.Menu.Options[i]
				if got.Number != wc.Number {
					t.Fatalf("CheckDialogReady(%q) opt[%d].Number=%d, want golden %d", tc.Agent, i, got.Number, wc.Number)
				}
				if got.Label != tc.Labels[i] || got.Label != wc.Label {
					t.Fatalf("CheckDialogReady(%q) opt[%d].Label=%q, want tc=%q golden.label=%q", tc.Agent, i, got.Label, tc.Labels[i], wc.Label)
				}
				if tc.Agent == "devin" {
					if got.Target != wc.RawLabel {
						t.Fatalf("CheckDialogReady(devin) opt[%d].Target=%q, want golden.rawLabel=%q", i, got.Target, wc.RawLabel)
					}
				} else if got.Label != wc.RawLabel {
					t.Fatalf("CheckDialogReady(%q) opt[%d].Label=%q, want golden.rawLabel=%q", tc.Agent, i, got.Label, wc.RawLabel)
				}
				if got.WrappedLabel != wc.WrappedLabel {
					t.Fatalf("CheckDialogReady(%q) opt[%d].WrappedLabel=%q, want golden %q", tc.Agent, i, got.WrappedLabel, wc.WrappedLabel)
				}
			}
			for _, bad := range tc.ForbiddenSubstrings {
				if strings.Contains(rd.Menu.Subject, bad) {
					t.Fatalf("CheckDialogReady(%q) Subject leaked %q: %q", tc.Agent, bad, rd.Menu.Subject)
				}
			}
			for _, req := range tc.RequiredSubjectSubstrings {
				if !strings.Contains(rd.Menu.Subject, req) {
					t.Fatalf("CheckDialogReady(%q) Subject missing %q: %q", tc.Agent, req, rd.Menu.Subject)
				}
			}
			if tc.Agent == "claude" && rd.Semantic == nil {
				t.Fatalf("CheckDialogReady(claude) returned nil Semantic on ready Claude prompt")
			}
		})
	}
}

func TestCheckDialogReadyStrictFooterAndNegativeCases(t *testing.T) {
	// Codex missing key-hint footer MUST fail closed with codex_missing_footer.
	codexNoFooter := strings.Join([]string{
		"  Would you like to run the following command?",
		"",
		"  $ echo hi",
		"",
		"  › 1. Yes, proceed (y)",
		"    2. No, and tell Codex what to do differently (esc)",
	}, "\n")
	if rd := CheckDialogReady("codex", codexNoFooter); rd.Ready || rd.Reason != "codex_missing_footer" {
		t.Fatalf("CheckDialogReady(codex, no footer) = %+v, want Ready=false reason=codex_missing_footer", rd)
	}

	// Codex with valid footer MUST be ready.
	codexWithFooter := codexNoFooter + "\n\n  Press enter to confirm or esc to cancel\n"
	if rd := CheckDialogReady("codex", codexWithFooter); !rd.Ready || rd.Menu == nil {
		t.Fatalf("CheckDialogReady(codex, with footer) = %+v, want Ready=true", rd)
	}

	// Empty screen fails closed.
	if rd := CheckDialogReady("claude", "   \n\n"); rd.Ready || rd.Reason != "empty_screen" {
		t.Fatalf("CheckDialogReady(empty) = %+v, want Ready=false reason=empty_screen", rd)
	}

	// Devin with plain ASCII "enter confirm" fails closed.
	devinBad := strings.Join([]string{
		" ● Running command",
		" └ $ pwd",
		"  Allow",
		"❭ Deny",
		"↑↓ select · enter confirm · esc cancel",
	}, "\n")
	if rd := CheckDialogReady("devin", devinBad); rd.Ready {
		t.Fatalf("CheckDialogReady(devin, enter confirm) = %+v, want Ready=false", rd)
	}

	// Devin with real "↵ confirm" succeeds.
	devinGood := strings.Replace(devinBad, "enter confirm", "↵ confirm", 1)
	if rd := CheckDialogReady("devin", devinGood); !rd.Ready || rd.Menu == nil || rd.Menu.Selected != 1 {
		t.Fatalf("CheckDialogReady(devin, ↵ confirm) = %+v, want Ready=true Selected=1", rd)
	}

	// Antigravity unfinished preview without footer fails closed.
	agyIncomplete := strings.Join([]string{
		"────────────────",
		" Run this command?",
		"   cat <<'EOF'",
		"   › 1. Preview only",
		"        7. Detail",
		"     2. Cancel",
	}, "\n")
	if rd := CheckDialogReady("agy", agyIncomplete); rd.Ready {
		t.Fatalf("CheckDialogReady(agy, incomplete) = %+v, want Ready=false", rd)
	}

	// OpenCode new card empty sidebar after blank line fails closed, while
	// same-card single blank sidebar row before path footer succeeds.
	ocStale := strings.Join([]string{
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
	if rd := CheckDialogReady("opencode", ocStale); rd.Ready {
		t.Fatalf("CheckDialogReady(opencode, stale above empty bar) = %+v, want Ready=false", rd)
	}
	ocSameCard := strings.Join([]string{
		"  ┃",
		"  ┃  \x1b[33m△ Permission required\x1b[0m",
		"  ┃",
		"  ┃  $ pwd",
		"  ┃",
		"  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm",
		"  ┃",
		"  ┃                                                  ~/sample-project",
	}, "\n")
	if rd := CheckDialogReady("opencode", ocSameCard); !rd.Ready || rd.Menu == nil || rd.Menu.Selected != 0 {
		t.Fatalf("CheckDialogReady(opencode, same-card blank bar) = %+v, want Ready=true Selected=0", rd)
	}
}

func TestScreenMatchRound2Closures(t *testing.T) {
	// P1-01: Codex "• Summary:" followed by blank line or horizontal rule must not
	// let historical "Questions 1/2" override active "Questions 2/2".
	t.Run("P1-01_codex_summary_blank_and_rule", func(t *testing.T) {
		screenBlank := strings.Join([]string{
			"• Summary:",
			"",
			"  Questions 1/2",
			"  Chose dev.",
			"",
			"  Questions 2/2",
			"  Which region?",
			"  › 1. West",
			"    2. East",
			"  tab to add notes | enter to submit answer",
		}, "\n")
		screenRule := strings.Join([]string{
			"• Summary:",
			"  Questions 1/2",
			"  Chose dev.",
			"────────────────────────────────",
			"  Questions 2/2",
			"  Which region?",
			"  › 1. West",
			"    2. East",
			"  tab to add notes | enter to submit answer",
		}, "\n")
		call := CodexInstanceMatch{
			Status:    InstanceOK,
			CallID:    "call_p1_01",
			Name:      "request_user_input",
			Questions: []string{"Which env?", "Which region?"},
		}
		for _, tc := range []struct {
			name string
			scr  string
		}{{"blank_after_summary", screenBlank}, {"rule_above_active_q", screenRule}} {
			rd := CheckDialogReady("codex", tc.scr)
			if !rd.Ready || rd.Menu == nil {
				t.Fatalf("%s: CheckDialogReady failed: %+v", tc.name, rd)
			}
			if !strings.HasPrefix(rd.Menu.Subject, "Questions 2/2\nWhich region?") {
				t.Fatalf("%s: Subject = %q, want prefix 'Questions 2/2\\nWhich region?'", tc.name, rd.Menu.Subject)
			}
			if strings.Contains(rd.Menu.Subject, "Questions 1/2") || strings.Contains(rd.Menu.Subject, "Chose dev.") {
				t.Fatalf("%s: Subject leaked historical summary: %q", tc.name, rd.Menu.Subject)
			}
			if !CodexPendingCallMatchesScreen(call, tc.scr) {
				t.Fatalf("%s: CodexPendingCallMatchesScreen rejected valid 2/2 question", tc.name)
			}
		}
	})

	// P1-02: Codex command/edit approvals with 4-space indent or direct diff --git
	// containing "Questions 9/9" must stay run/edits approvals.
	t.Run("P1-02_codex_4space_and_diff_git", func(t *testing.T) {
		cmd := "cat <<'EOF'\n› 1. Example\nQuestions 9/9\nEOF"
		screen4 := strings.Join([]string{
			"  Would you like to run the following command?",
			"",
			"    $ cat <<'EOF'",
			"    › 1. Example",
			"    Questions 9/9",
			"    EOF",
			"",
			"  › 1. Yes, proceed (y)",
			"    2. No, and tell Codex what to do differently (esc)",
			"",
			"  Press enter to confirm or esc to cancel",
		}, "\n")
		rd4 := CheckDialogReady("codex", screen4)
		if !rd4.Ready || rd4.Menu == nil || !strings.HasPrefix(rd4.Menu.Subject, "Would you like to run the following command?") {
			t.Fatalf("4-space exec: rd=%+v", rd4)
		}
		if !CodexPendingCallMatchesScreen(CodexInstanceMatch{Status: InstanceOK, CallID: "call_4sp", Name: "exec_command", Cmd: cmd}, screen4) {
			t.Fatalf("4-space exec: CodexPendingCallMatchesScreen returned false (subject=%q)", rd4.Menu.Subject)
		}

		screenEdit4 := strings.Join([]string{
			"  Would you like to make the following edits?",
			"",
			"    Description: update section",
			"    Questions 9/9",
			"",
			"  › 1. Yes, proceed (y)",
			"    2. No, and tell Codex what to do differently (esc)",
			"",
			"  Press enter to confirm or esc to cancel",
		}, "\n")
		screenEditDiff := strings.Join([]string{
			"  Would you like to make the following edits?",
			"",
			"  diff --git a/file b/file",
			"  Questions 9/9",
			"",
			"  › 1. Yes, proceed (y)",
			"    2. No, and tell Codex what to do differently (esc)",
			"",
			"  Press enter to confirm or esc to cancel",
		}, "\n")
		patchCall := CodexInstanceMatch{Status: InstanceOK, CallID: "call_patch", Name: "apply_patch"}
		for _, tc := range []struct {
			name string
			scr  string
		}{{"edit_4space", screenEdit4}, {"edit_diff_git", screenEditDiff}} {
			rd := CheckDialogReady("codex", tc.scr)
			if !rd.Ready || rd.Menu == nil || !strings.HasPrefix(rd.Menu.Subject, "Would you like to make the following edits?") {
				t.Fatalf("%s: rd=%+v", tc.name, rd)
			}
			if !CodexPendingCallMatchesScreen(patchCall, tc.scr) {
				t.Fatalf("%s: CodexPendingCallMatchesScreen(apply_patch) returned false (subject=%q)", tc.name, rd.Menu.Subject)
			}
		}
	})

	// P1-03: Codex CheckDialogReady rejects dangling separator footers and headerless bare options.
	t.Run("P1-03_codex_dangling_footer_and_headerless", func(t *testing.T) {
		base := strings.Join([]string{
			"  Questions 1/2",
			"  Which region?",
			"  › 1. West",
			"    2. East",
		}, "\n")
		for _, badTail := range []string{"  |", "  ·", "  or", "  tab to add notes |"} {
			if rd := CheckDialogReady("codex", base+"\n"+badTail); rd.Ready {
				t.Fatalf("bad footer %q unexpectedly ready: %+v", badTail, rd)
			}
		}
		headerless := strings.Join([]string{
			"  › 1. West",
			"    2. East",
			"  tab to add notes | enter to submit answer",
		}, "\n")
		if rd := CheckDialogReady("codex", headerless); rd.Ready {
			t.Fatalf("headerless Codex bare options unexpectedly ready: %+v", rd)
		}
	})

	// P1-04: Claude CheckDialogReady rejects double-cursor options and missing footer (including scrolled-off footer fixture).
	t.Run("P1-04_claude_double_cursor_and_missing_footer", func(t *testing.T) {
		dblCursor := strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			"Bash command",
			"  pwd",
			"",
			"Do you want to proceed?",
			"❯ 1. Yes",
			"  2. No",
			"❯ 3. Always",
			"",
			"Esc to cancel",
		}, "\n")
		if sem, ok := ParseClaudePromptSemantic(dblCursor); ok {
			t.Fatalf("ParseClaudePromptSemantic accepted double-cursor menu: %+v", sem)
		}
		if rd := CheckDialogReady("claude", dblCursor); rd.Ready {
			t.Fatalf("CheckDialogReady(claude) accepted double-cursor menu: %+v", rd)
		}

		noFooter := strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			"Bash command",
			"  pwd",
			"",
			"Do you want to proceed?",
			"❯ 1. Yes",
			"  2. No",
		}, "\n")
		if rd := CheckDialogReady("claude", noFooter); rd.Ready || rd.Reason != "claude_missing_footer" {
			t.Fatalf("CheckDialogReady(claude, no footer) = %+v, want Ready=false reason=claude_missing_footer", rd)
		}

		webfetchRaw, err := os.ReadFile(filepath.Join("testdata", "prompt-wrap", "2.1.334-44x40-webfetch-long-visible.txt"))
		if err != nil {
			t.Fatalf("read webfetch fixture: %v", err)
		}
		if rd := CheckDialogReady("claude", string(webfetchRaw)); rd.Ready || rd.Reason != "claude_missing_footer" {
			t.Fatalf("CheckDialogReady(claude, scrolled-off footer webfetch) = %+v, want Ready=false reason=claude_missing_footer", rd)
		}
	})

	// P1-05: Claude heredoc-aware top rule detection (narrower active rule under wider history rule, AND equal-width rule inside heredoc).
	t.Run("P1-05_claude_shrink_pane_history_and_equal_width_heredoc", func(t *testing.T) {
		narrowActiveUnderWideHistory := strings.Join([]string{
			"● Example:",
			strings.Repeat("─", 72),
			"Bash command",
			"  echo previous",
			"",
			strings.Repeat("─", 44),
			"Bash command",
			"  pwd",
			"",
			"Do you want to proceed?",
			"❯ 1. Yes",
			"  2. No",
			"",
			"Esc to cancel",
		}, "\n")
		sem1, ok1 := ParseClaudePromptSemantic(narrowActiveUnderWideHistory)
		if !ok1 || sem1 == nil || strings.Contains(sem1.Subject, "echo previous") {
			t.Fatalf("narrow active rule under 72-col history leaked previous block: ok=%v sem=%+v", ok1, sem1)
		}
		if !ClaudeToolInputMatchesPromptVersion("Bash", json.RawMessage(`{"command":"pwd"}`), "/work", "2.1.346", sem1) {
			t.Fatalf("narrow active rule under 72-col history rejected valid pwd: subject=%q", sem1.Subject)
		}
		rd1 := CheckDialogReady("claude", narrowActiveUnderWideHistory)
		if !rd1.Ready || rd1.Menu == nil || strings.Contains(rd1.Menu.Subject, "echo previous") {
			t.Fatalf("CheckDialogReady narrow active rule leaked history: %+v", rd1)
		}

		equalWidthHeredoc := strings.Join([]string{
			strings.Repeat("─", 72),
			"Bash command",
			"",
			"  cat <<'EOF'",
			strings.Repeat("─", 72),
			"Bash command",
			"  echo hello",
			"  EOF",
			"",
			"Do you want to proceed?",
			"❯ 1. Yes",
			"  2. No",
			"",
			"Esc to cancel",
		}, "\n")
		sem2, ok2 := ParseClaudePromptSemantic(equalWidthHeredoc)
		if !ok2 || sem2 == nil || !strings.Contains(sem2.Subject, "cat <<'EOF'") || !strings.Contains(sem2.Subject, "echo hello") {
			t.Fatalf("equal-width 72-col heredoc rule truncated preview: ok=%v sem=%+v", ok2, sem2)
		}
		rd2 := CheckDialogReady("claude", equalWidthHeredoc)
		if !rd2.Ready || rd2.Menu == nil || !strings.Contains(rd2.Menu.Subject, "cat <<'EOF'") {
			t.Fatalf("CheckDialogReady equal-width heredoc truncated menu subject: %+v", rd2)
		}
	})

	// P1-06: Claude bottom subagent switcher vs assistant replies.
	t.Run("P1-06_claude_bottom_agent_list_strictness", func(t *testing.T) {
		selectBranchReply := strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			"  Ask  Branch   Submit",
			"",
			"  │ Which action?",
			"",
			"❯ 1. main",
			"  2. release",
			"  3. Select branch",
			"",
			"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
			"",
			"● main",
		}, "\n")
		if _, ok := ParseClaudePromptSemantic(selectBranchReply); ok {
			t.Fatalf("crossed ● main by matching option 'Select branch' above footer")
		}
		if rd := CheckDialogReady("claude", selectBranchReply); rd.Ready {
			t.Fatalf("CheckDialogReady crossed ● main above Select branch option: %+v", rd)
		}

		bgTaskReply := strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			"  Ask  Branch   Submit",
			"",
			"  │ Which branch?",
			"",
			"❯ 1. main",
			"  2. release",
			"",
			"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
			"",
			"● main",
			"  1 background task · ↓ to manage",
		}, "\n")
		if _, ok := ParseClaudePromptSemantic(bgTaskReply); ok {
			t.Fatalf("crossed ● main due to '↓ to manage' background task line")
		}
		if rd := CheckDialogReady("claude", bgTaskReply); rd.Ready {
			t.Fatalf("CheckDialogReady crossed ● main + bg task bar: %+v", rd)
		}

		twoSolidReplies := strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			"  Ask  Branch   Submit",
			"",
			"  │ Which branch?",
			"",
			"❯ 1. main",
			"  2. release",
			"",
			"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
			"",
			"● main",
			"● Done.",
		}, "\n")
		if _, ok := ParseClaudePromptSemantic(twoSolidReplies); ok {
			t.Fatalf("crossed two consecutive solid assistant replies '● main\\n● Done.'")
		}
		if rd := CheckDialogReady("claude", twoSolidReplies); rd.Ready {
			t.Fatalf("CheckDialogReady crossed '● main\\n● Done.': %+v", rd)
		}

		realSwitcher := strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			"  Ask  Branch   Submit",
			"",
			"  │ Which branch?",
			"",
			"❯ 1. main",
			"  2. release",
			"  3. Type something else",
			"",
			"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
			"  ● main",
			"❯ ◯ writer  2s",
		}, "\n")
		rdReal := CheckDialogReady("claude", realSwitcher)
		if !rdReal.Ready || rdReal.Menu == nil || rdReal.Semantic == nil || len(rdReal.Menu.Options) != 3 {
			t.Fatalf("real 2-row subagent switcher must be ready in Go: %+v", rdReal)
		}
	})

	// P1-08: Claude scrolled/truncated option lists (startNum > 1 and ↑/↓ arrows) with wrapped numbered continuation.
	t.Run("P1-08_claude_scrolled_arrows_and_wrapped_cont", func(t *testing.T) {
		scrolledPlain := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Ask  Backup   Submit",
			"",
			"  │ Choose backup policy:",
			"",
			"❯ 2. Keep",
			"  3. Archive",
			"     4. Keep snapshot copies",
			"",
			"  Enter to select · ↑/↓ to navigate · Esc to cancel",
		}, "\n")
		scrolledArrows := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Ask  Backup   Submit",
			"",
			"  │ Choose backup policy:",
			"",
			"↑ 2. Keep",
			"❯ ↓ 3. Archive",
			"     4. Keep snapshot copies",
			"",
			"  Enter to select · ↑/↓ to navigate · Esc to cancel",
		}, "\n")
		for _, tc := range []struct {
			name    string
			scr     string
			wantSel int
		}{{"scrolled_plain", scrolledPlain, 0}, {"scrolled_arrows", scrolledArrows, 1}} {
			rd := CheckDialogReady("claude", tc.scr)
			if !rd.Ready || rd.Menu == nil || rd.Semantic == nil {
				t.Fatalf("%s: CheckDialogReady failed: %+v", tc.name, rd)
			}
			if len(rd.Menu.Options) != 2 || len(rd.Semantic.Options) != 2 {
				t.Fatalf("%s: fabricated option 4: menu=%+v sem=%+v", tc.name, rd.Menu.Options, rd.Semantic.Options)
			}
			if rd.Menu.Selected != tc.wantSel || rd.Semantic.SelectedIndex != tc.wantSel {
				t.Fatalf("%s: selected mismatch menu=%d sem=%d want=%d", tc.name, rd.Menu.Selected, rd.Semantic.SelectedIndex, tc.wantSel)
			}
			if rd.Menu.Options[0].Number != 2 || rd.Menu.Options[1].Number != 3 {
				t.Fatalf("%s: option numbers=%d,%d want 2,3", tc.name, rd.Menu.Options[0].Number, rd.Menu.Options[1].Number)
			}
		}
	})

	// P1-09: OpenCode dual-highlight and shared-bg reverse conflict must fail closed.
	t.Run("P1-09_opencode_ansi_highlight_conflicts", func(t *testing.T) {
		head := "  ┃\n  ┃  \x1b[33m△ Permission required\x1b[0m\n  ┃\n  ┃  $ pwd\n  ┃\n"
		tail := "\n  ┃                                                  ~/sample-project"
		dualBoldRev := head + "  ┃   \x1b[7mAllow once\x1b[0m   \x1b[1;7mAlways allow\x1b[0m   Reject        ctrl+f fullscreen  ⇆ select  enter confirm" + tail
		sharedBgTwoRev := head + "  ┃   \x1b[44;7mAllow once   Always allow\x1b[27m   Reject\x1b[m        ctrl+f fullscreen  ⇆ select  enter confirm" + tail
		for _, tc := range []struct {
			name string
			scr  string
		}{{"dual_rev_bold", dualBoldRev}, {"shared_bg_two_rev", sharedBgTwoRev}} {
			if m, ok := ParseChoiceMenuFor("opencode", tc.scr); ok {
				t.Fatalf("%s: ParseChoiceMenuFor unexpectedly accepted: %+v", tc.name, m)
			}
			if rd := CheckDialogReady("opencode", tc.scr); rd.Ready {
				t.Fatalf("%s: CheckDialogReady unexpectedly ready: %+v", tc.name, rd)
			}
		}
	})

	// P1-10: OpenCode dangling empty bar, non-path output, and path containing "enter confirm".
	t.Run("P1-10_opencode_tail_strictness", func(t *testing.T) {
		base := strings.Join([]string{
			"  ┃",
			"  ┃  \x1b[33m△ Permission required\x1b[0m",
			"  ┃",
			"  ┃  $ pwd",
			"  ┃",
			"  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm",
		}, "\n")
		danglingBar := base + "\n  ┃"
		nonPathOutput := base + "\n  ┃  exit code 0"
		pathNamedEnterConfirm := base + "\n  ┃  ~/enter confirm\n  ┃"
		for _, tc := range []struct {
			name string
			scr  string
		}{
			{"dangling_empty_bar", danglingBar},
			{"non_path_exit_code", nonPathOutput},
			{"path_named_enter_confirm_followed_by_bar", pathNamedEnterConfirm},
		} {
			if m, ok := ParseChoiceMenuFor("opencode", tc.scr); ok {
				t.Fatalf("%s: ParseChoiceMenuFor unexpectedly accepted: %+v", tc.name, m)
			}
			if rd := CheckDialogReady("opencode", tc.scr); rd.Ready {
				t.Fatalf("%s: CheckDialogReady unexpectedly ready: %+v", tc.name, rd)
			}
		}
		// Positive: path named ~/enter confirm with NOTHING below it IS valid.
		validEnterConfirmPath := base + "\n  ┃  ~/enter confirm"
		if rd := CheckDialogReady("opencode", validEnterConfirmPath); !rd.Ready {
			t.Fatalf("valid path ~/enter confirm with no trailing bar must be ready: %+v", rd)
		}
	})

	// P1-11: Antigravity rejects prose footers ("1-3 files copied", "Enter your name") and accepts "↑/↓ Navigate · enter Confirm" & "↑↓ Navigate · enter Confirm".
	t.Run("P1-11_agy_footer_strictness_and_variants", func(t *testing.T) {
		baseIncomplete := strings.Join([]string{
			"────────────────",
			" Run this command?",
			"   cat <<'EOF'",
			"   › 1. Preview only",
			"        7. Detail",
			"     2. Cancel",
		}, "\n")
		for _, fake := range []string{"  1-3 files copied", "  Enter your name"} {
			if m, ok := ParseChoiceMenuFor("agy", baseIncomplete+"\n"+fake); ok {
				t.Fatalf("agy accepted prose line %q as footer: %+v", fake, m)
			}
			if rd := CheckDialogReady("agy", baseIncomplete+"\n"+fake); rd.Ready {
				t.Fatalf("CheckDialogReady(agy) accepted prose line %q as footer: %+v", fake, rd)
			}
		}

		for _, goodFooter := range []string{" ↑/↓ Navigate · enter Confirm", " ↑↓ Navigate · enter Confirm"} {
			scr := strings.Join([]string{
				"────────────────────────────────────────────────────────────",
				" Run this command?",
				"   pwd",
				"",
				" › 1. Yes",
				"   2. No",
				"",
				goodFooter,
			}, "\n")
			rd := CheckDialogReady("agy", scr)
			if !rd.Ready || rd.Menu == nil || len(rd.Menu.Options) != 2 || rd.Menu.Selected != 0 {
				t.Fatalf("agy numbered menu with footer %q failed: %+v", goodFooter, rd)
			}
		}
	})

	// P1-12: Unknown/empty agent fails closed with unsupported_agent; OpenCode rejects cross-agent cursor box.
	t.Run("P1-12_unsupported_agent_and_opencode_no_cursor_fallback", func(t *testing.T) {
		validClaude := "────────────────────────────────────────────────────────────\nBash command\n  pwd\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
		for _, ag := range []string{"", "other", "pi"} {
			rd := CheckDialogReady(ag, validClaude)
			if rd.Ready || rd.Reason != "unsupported_agent" {
				t.Fatalf("CheckDialogReady(%q) = %+v, want Ready=false reason=unsupported_agent", ag, rd)
			}
		}
		agyBoxed, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "agy-boxed-trust.txt"))
		if err != nil {
			t.Fatalf("read agy-boxed-trust.txt: %v", err)
		}
		if m, ok := ParseChoiceMenuFor("opencode", string(agyBoxed)); ok {
			t.Fatalf("ParseChoiceMenuFor(opencode) accepted agy cursor box: %+v", m)
		}
		if rd := CheckDialogReady("opencode", string(agyBoxed)); rd.Ready {
			t.Fatalf("CheckDialogReady(opencode) accepted agy cursor box: %+v", rd)
		}
		if MenuPromptSameFor("opencode", string(agyBoxed), string(agyBoxed)) {
			t.Fatalf("MenuPromptSameFor(opencode) must reject agy cursor box")
		}
	})
}

func assertDialogOptionsExact(t *testing.T, label string, rd DialogReadiness, wantSelected int, wantSubject string, wantOpts []struct {
	num     int
	label   string
	target  string
	wrapped string
}) {
	t.Helper()
	if !rd.Ready || rd.Menu == nil {
		t.Fatalf("%s: expected Ready=true, got %+v", label, rd)
	}
	if rd.Menu.Selected != wantSelected {
		t.Fatalf("%s: Selected=%d, want %d", label, rd.Menu.Selected, wantSelected)
	}
	if rd.Menu.Subject != wantSubject {
		t.Fatalf("%s: Subject=\n%q\nwant:\n%q", label, rd.Menu.Subject, wantSubject)
	}
	if len(rd.Menu.Options) != len(wantOpts) {
		t.Fatalf("%s: option count=%d, want %d (%+v)", label, len(rd.Menu.Options), len(wantOpts), rd.Menu.Options)
	}
	for i, w := range wantOpts {
		got := rd.Menu.Options[i]
		if got.Number != w.num || got.Label != w.label || got.Target != w.target || got.WrappedLabel != w.wrapped {
			t.Fatalf("%s: opt[%d]=(num=%d label=%q target=%q wrapped=%q), want (num=%d label=%q target=%q wrapped=%q)",
				label, i, got.Number, got.Label, got.Target, got.WrappedLabel, w.num, w.label, w.target, w.wrapped)
		}
	}
}

func TestScreenMatchRound3Closures(t *testing.T) {
	// P1-01: Historical approval header in summary or historical Questions 1/2 without blank line must not overwrite active Questions 2/2.
	t.Run("P1-01_codex_summary_edits_and_noblank_q12", func(t *testing.T) {
		summaryEdits := strings.Join([]string{
			"• Summary:",
			"",
			"  Would you like to make the following edits?",
			"",
			"  Questions 2/2",
			"  Which region?",
			"  › 1. West",
			"    2. East",
			"  tab to add notes | enter to submit answer",
		}, "\n")
		noBlankQ12 := strings.Join([]string{
			"• Summary:",
			"",
			"  Questions 1/2",
			"  Chose dev.",
			"  Questions 2/2",
			"  Which region?",
			"  › 1. West",
			"    2. East",
			"  tab to add notes | enter to submit answer",
		}, "\n")
		wantOpts := []struct {
			num     int
			label   string
			target  string
			wrapped string
		}{
			{1, "West", "1. West", "West"},
			{2, "East", "2. East", "East"},
		}
		qCall := CodexInstanceMatch{
			Status:    InstanceOK,
			CallID:    "call_r3_p1_01",
			Name:      "request_user_input",
			Questions: []string{"Which env?", "Which region?"},
		}
		for _, tc := range []struct {
			name string
			scr  string
		}{{"summary_edits_above_q22", summaryEdits}, {"noblank_q12_above_q22", noBlankQ12}} {
			rd := CheckDialogReady("codex", tc.scr)
			assertDialogOptionsExact(t, tc.name, rd, 0, "Questions 2/2\nWhich region?", wantOpts)
			if !CodexPendingCallMatchesScreen(qCall, tc.scr) {
				t.Fatalf("%s: CodexPendingCallMatchesScreen rejected valid 2/2 question", tc.name)
			}
		}
		// Keep Repro #1 working even when preceded by "• Assistant intro:\n\n".
		embeddedWithBullet := strings.Join([]string{
			"• Assistant intro:",
			"",
			"  Questions 2/2",
			"  Which heading should we keep?",
			"  Questions 9/9",
			"  Pick one below.",
			"",
			"  › 1. Keep outer heading",
			"    2. Keep inner heading",
			"  tab to add notes | enter to submit answer",
		}, "\n")
		rdEmb := CheckDialogReady("codex", embeddedWithBullet)
		assertDialogOptionsExact(t, "embedded_q99_under_bullet", rdEmb, 0,
			"Questions 2/2\nWhich heading should we keep?\nQuestions 9/9\nPick one below.",
			[]struct {
				num     int
				label   string
				target  string
				wrapped string
			}{
				{1, "Keep outer heading", "1. Keep outer heading", "Keep outer heading"},
				{2, "Keep inner heading", "2. Keep inner heading", "Keep inner heading"},
			},
		)
	})

	// P1-02: "• Checking the project.\n────" directly above Codex approval header (no blank line) must not detach header.
	t.Run("P1-02_codex_rule_directly_after_turn_bullet", func(t *testing.T) {
		prefix := "• Checking the project.\n────────────────────────────────\n"
		pwdScr := prefix + strings.Join([]string{
			"  Would you like to run the following command?",
			"",
			"  $ pwd",
			"",
			"  › 1. Yes, proceed (y)",
			"    2. No, and tell Codex what to do differently (esc)",
			"",
			"  Press enter to confirm or esc to cancel",
		}, "\n")
		wantApprovalOpts := []struct {
			num     int
			label   string
			target  string
			wrapped string
		}{
			{1, "Yes, proceed (y)", "1. Yes, proceed (y)", "Yes, proceed (y)"},
			{2, "No, and tell Codex what to do differently (esc)", "2. No, and tell Codex what to do differently (esc)", "No, and tell Codex what to do differently (esc)"},
		}
		assertDialogOptionsExact(t, "bullet_rule_pwd", CheckDialogReady("codex", pwdScr), 0,
			"Would you like to run the following command?\n$ pwd", wantApprovalOpts)
		if !CodexPendingCallMatchesScreen(CodexInstanceMatch{Status: InstanceOK, CallID: "call_pwd", Name: "exec_command", Cmd: "pwd"}, pwdScr) {
			t.Fatalf("bullet_rule_pwd: CodexPendingCallMatchesScreen returned false")
		}

		cmd4 := "cat <<'EOF'\n› 1. Example\nQuestions 9/9\nEOF"
		screen4 := prefix + strings.Join([]string{
			"  Would you like to run the following command?",
			"",
			"    $ cat <<'EOF'",
			"    › 1. Example",
			"    Questions 9/9",
			"    EOF",
			"",
			"  › 1. Yes, proceed (y)",
			"    2. No, and tell Codex what to do differently (esc)",
			"",
			"  Press enter to confirm or esc to cancel",
		}, "\n")
		assertDialogOptionsExact(t, "bullet_rule_screen4", CheckDialogReady("codex", screen4), 0,
			"Would you like to run the following command?\n$ cat <<'EOF'\n› 1. Example\nQuestions 9/9\nEOF", wantApprovalOpts)
		if !CodexPendingCallMatchesScreen(CodexInstanceMatch{Status: InstanceOK, CallID: "call_4", Name: "exec_command", Cmd: cmd4}, screen4) {
			t.Fatalf("bullet_rule_screen4: CodexPendingCallMatchesScreen returned false")
		}

		screenEdit4 := prefix + strings.Join([]string{
			"  Would you like to make the following edits?",
			"",
			"    Description: update section",
			"    Questions 9/9",
			"",
			"  › 1. Yes, proceed (y)",
			"    2. No, and tell Codex what to do differently (esc)",
			"",
			"  Press enter to confirm or esc to cancel",
		}, "\n")
		screenEditDiff := prefix + strings.Join([]string{
			"  Would you like to make the following edits?",
			"",
			"  diff --git a/file b/file",
			"  Questions 9/9",
			"",
			"  › 1. Yes, proceed (y)",
			"    2. No, and tell Codex what to do differently (esc)",
			"",
			"  Press enter to confirm or esc to cancel",
		}, "\n")
		patchCall := CodexInstanceMatch{Status: InstanceOK, CallID: "call_patch_r3", Name: "apply_patch"}
		assertDialogOptionsExact(t, "bullet_rule_edit4", CheckDialogReady("codex", screenEdit4), 0,
			"Would you like to make the following edits?\nDescription: update section\nQuestions 9/9", wantApprovalOpts)
		if !CodexPendingCallMatchesScreen(patchCall, screenEdit4) {
			t.Fatalf("bullet_rule_edit4: CodexPendingCallMatchesScreen returned false")
		}
		assertDialogOptionsExact(t, "bullet_rule_editDiff", CheckDialogReady("codex", screenEditDiff), 0,
			"Would you like to make the following edits?\ndiff --git a/file b/file\nQuestions 9/9", wantApprovalOpts)
		if !CodexPendingCallMatchesScreen(patchCall, screenEditDiff) {
			t.Fatalf("bullet_rule_editDiff: CodexPendingCallMatchesScreen returned false")
		}
	})

	// P1-03: Headerless Codex options below "• Previous\n────" must not borrow historical content as subject.
	t.Run("P1-03_codex_headerless_below_rule", func(t *testing.T) {
		scr := strings.Join([]string{
			"• Previous",
			"────────────────────────────────",
			"  › 1. West",
			"    2. East",
			"  tab to add notes | enter to submit answer",
		}, "\n")
		rd := CheckDialogReady("codex", scr)
		if rd.Ready || rd.Reason != "codex_missing_subject" {
			t.Fatalf("headerless Codex below rule = %+v, want Ready=false reason=codex_missing_subject", rd)
		}
	})

	// P1-04: Claude side-by-side preview truncated before footer must fail closed; full fixture must succeed.
	t.Run("P1-04_claude_beside_preview_truncated_vs_full", func(t *testing.T) {
		fullBytes, err := os.ReadFile(filepath.Join("..", "..", "testdata", "screens", "ask-preview-truncated-opt2.txt"))
		if err != nil {
			t.Fatalf("read ask-preview-truncated-opt2.txt: %v", err)
		}
		full := string(fullBytes)
		lines := strings.Split(full, "\n")
		head8 := strings.Join(lines[:8], "\n")
		rdTrunc := CheckDialogReady("claude", head8)
		if rdTrunc.Ready || rdTrunc.Reason != "claude_missing_footer" {
			t.Fatalf("head -n 8 beside preview = %+v, want Ready=false reason=claude_missing_footer", rdTrunc)
		}
		rdFull := CheckDialogReady("claude", full)
		assertDialogOptionsExact(t, "full_beside_preview", rdFull, 1,
			"←  ☐ Database  ☐ Features  ✔ Submit  →\nWhich database should the service use?",
			[]struct {
				num     int
				label   string
				target  string
				wrapped string
			}{
				{1, "PostgreSQL", "1. PostgreSQL", "PostgreSQL"},
				{2, "SQLite", "2. SQLite", "SQLite"},
				{3, "Redis", "3. Redis", "Redis"},
			},
		)
	})

	// P1-05: Heredoc internal rule without inner Bash header & heredoc with "1. First" above inner Bash header.
	t.Run("P1-05_claude_heredoc_no_inner_head_and_numbered_line", func(t *testing.T) {
		heredocNoInnerHead := strings.Join([]string{
			strings.Repeat("─", 72),
			"Bash command",
			"",
			"  cat <<'EOF'",
			strings.Repeat("─", 72),
			"  echo hello",
			"  EOF",
			"",
			"Do you want to proceed?",
			"❯ 1. Yes",
			"  2. No",
			"",
			"Esc to cancel",
		}, "\n")
		heredocWithNum := strings.Join([]string{
			strings.Repeat("─", 72),
			"Bash command",
			"",
			"  cat <<'EOF'",
			"  1. First",
			strings.Repeat("─", 72),
			"Bash command",
			"  echo hello",
			"  EOF",
			"",
			"Do you want to proceed?",
			"❯ 1. Yes",
			"  2. No",
			"",
			"Esc to cancel",
		}, "\n")
		wcScreen := strings.Replace(heredocNoInnerHead, "cat <<'EOF'", "wc -l <<'EOF'", 1)
		wcNumScreen := strings.Replace(heredocWithNum, "cat <<'EOF'", "wc -l <<'EOF'", 1)
		yesNoOpts := []struct {
			num     int
			label   string
			target  string
			wrapped string
		}{
			{1, "Yes", "1. Yes", "Yes"},
			{2, "No", "2. No", "No"},
		}
		rdA := CheckDialogReady("claude", heredocNoInnerHead)
		assertDialogOptionsExact(t, "heredoc_no_inner_head", rdA, 0,
			"Bash command\ncat <<'EOF'\necho hello\nEOF\nDo you want to proceed?", yesNoOpts)
		if MenuPromptSameFor("claude", heredocNoInnerHead, wcScreen) {
			t.Fatalf("MenuPromptSameFor(claude, cat, wc) on heredoc without inner header must be false")
		}

		rdB := CheckDialogReady("claude", heredocWithNum)
		assertDialogOptionsExact(t, "heredoc_with_num1", rdB, 0,
			"Bash command\ncat <<'EOF'\n1. First\nBash command\necho hello\nEOF\nDo you want to proceed?", yesNoOpts)
		if MenuPromptSameFor("claude", heredocWithNum, wcNumScreen) {
			t.Fatalf("MenuPromptSameFor(claude, cat, wc) on heredoc with 1. First must be false")
		}
	})

	// P1-06: Column-0 assistant replies above real switcher or containing "❯" in prose must fail closed.
	t.Run("P1-06_claude_col0_reply_above_switcher_and_prose_cursor", func(t *testing.T) {
		replyAboveSwitcher := strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			"  Ask  Branch   Submit",
			"",
			"  │ Which branch?",
			"",
			"❯ 1. main",
			"  2. release",
			"",
			"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
			"● The branch is main.",
			"  ● main",
			"❯ ◯ writer  2s",
		}, "\n")
		proseCursor := strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			"  Ask  Branch   Submit",
			"",
			"  │ Which branch?",
			"",
			"❯ 1. main",
			"  2. release",
			"",
			"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
			"",
			"● main",
			"● Run this from the ❯ prompt.",
		}, "\n")
		for _, tc := range []struct {
			name string
			scr  string
		}{{"reply_above_switcher", replyAboveSwitcher}, {"prose_cursor_reply", proseCursor}} {
			if _, ok := ParseClaudePromptSemantic(tc.scr); ok {
				t.Fatalf("%s: ParseClaudePromptSemantic unexpectedly accepted stale dialog", tc.name)
			}
			if rd := CheckDialogReady("claude", tc.scr); rd.Ready {
				t.Fatalf("%s: CheckDialogReady unexpectedly ready: %+v", tc.name, rd)
			}
		}
	})

	// P1-08 + P2-02: Scrolled arrows with cursor moved to option 2 AND gutter-stripped subject parity.
	t.Run("P1-08_claude_scrolled_arrows_cursor_on_opt2", func(t *testing.T) {
		scr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Ask  Backup   Submit",
			"",
			"  │ Choose backup policy:",
			"",
			"❯ ↑ 2. Keep",
			"↓ 3. Archive",
			"     4. Keep snapshot copies",
			"",
			"  Enter to select · ↑/↓ to navigate · Esc to cancel",
		}, "\n")
		rd := CheckDialogReady("claude", scr)
		assertDialogOptionsExact(t, "scrolled_arrows_opt2", rd, 0,
			"Ask  Backup   Submit\nChoose backup policy:",
			[]struct {
				num     int
				label   string
				target  string
				wrapped string
			}{
				{2, "Keep", "2. Keep", "Keep"},
				{3, "Archive", "3. Archive", "Archive"},
			},
		)
		if rd.Semantic == nil || len(rd.Semantic.Options) != 2 || rd.Semantic.Options[1].Description != "4. Keep snapshot copies" {
			t.Fatalf("scrolled_arrows_opt2: semantic options = %+v, want opt[1].Description='4. Keep snapshot copies'", rd.Semantic)
		}
	})

	// P1-09: OpenCode mixed SGR 7 + SGR 44 conflict & bold-only rejection.
	t.Run("P1-09_opencode_mixed_rev_bg_and_bold_only", func(t *testing.T) {
		head := "  ┃\n  ┃  \x1b[33m△ Permission required\x1b[0m\n  ┃\n  ┃  $ pwd\n  ┃\n"
		tail := "\n  ┃                                                  ~/sample-project"
		mixedRevBg := head + "  ┃   \x1b[7mAllow once\x1b[0m   \x1b[44mAlways allow\x1b[0m   Reject        ctrl+f fullscreen  ⇆ select  enter confirm" + tail
		boldOnly := head + "  ┃   \x1b[1mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm" + tail
		for _, tc := range []struct {
			name string
			scr  string
		}{{"mixed_rev_bg", mixedRevBg}, {"bold_only", boldOnly}} {
			if m, ok := ParseChoiceMenuFor("opencode", tc.scr); ok {
				t.Fatalf("%s: ParseChoiceMenuFor unexpectedly accepted: %+v", tc.name, m)
			}
			if rd := CheckDialogReady("opencode", tc.scr); rd.Ready {
				t.Fatalf("%s: CheckDialogReady unexpectedly ready: %+v", tc.name, rd)
			}
		}
	})

	// P1-10: 2-line button bar + ~/enter confirm without Permission required header or row hint must fail closed.
	t.Run("P1-10_opencode_2line_path_named_enter_confirm", func(t *testing.T) {
		twoLine := "  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject\n  ┃  ~/enter confirm"
		if m, ok := ParseChoiceMenuFor("opencode", twoLine); ok {
			t.Fatalf("2-line ~/enter confirm unexpectedly accepted: %+v", m)
		}
		if rd := CheckDialogReady("opencode", twoLine); rd.Ready {
			t.Fatalf("CheckDialogReady(opencode, 2-line ~/enter confirm) unexpectedly ready: %+v", rd)
		}
	})

	// P1-11: Antigravity rejects truncated second segment and prose after "Enter to confirm", accepts comma & 2-space footers.
	t.Run("P1-11_agy_truncated_and_prose_vs_comma_and_2space_footers", func(t *testing.T) {
		baseIncomplete := strings.Join([]string{
			"────────────────",
			" Run this command?",
			"   cat <<'EOF'",
			"   › 1. Preview only",
			"        7. Detail",
			"     2. Cancel",
		}, "\n")
		for _, bad := range []string{"  Enter to select · esc to", "  Enter to confirm your name"} {
			if m, ok := ParseChoiceMenuFor("agy", baseIncomplete+"\n"+bad); ok {
				t.Fatalf("agy accepted invalid footer %q: %+v", bad, m)
			}
			if rd := CheckDialogReady("agy", baseIncomplete+"\n"+bad); rd.Ready {
				t.Fatalf("CheckDialogReady(agy) accepted invalid footer %q: %+v", bad, rd)
			}
		}
		yesNoOpts := []struct {
			num     int
			label   string
			target  string
			wrapped string
		}{
			{1, "Yes", "1. Yes", "Yes"},
			{2, "No", "2. No", "No"},
		}
		for _, good := range []string{" enter confirm, esc cancel", " enter confirm  esc cancel", " ↑/↓ Navigate · enter Confirm", " ↑↓ Navigate · enter Confirm"} {
			scr := strings.Join([]string{
				"────────────────────────────────────────────────────────────",
				" Run this command?",
				"   pwd",
				"",
				" › 1. Yes",
				"   2. No",
				"",
				good,
			}, "\n")
			assertDialogOptionsExact(t, "agy_good_"+strings.TrimSpace(good), CheckDialogReady("agy", scr), 0,
				"Run this command?\npwd", yesNoOpts)
		}
	})
}

func TestScreenMatchRound4Closures(t *testing.T) {
	// P1-1: isRuleInsideHeredoc must not stop on key-hint-like or question lines inside a heredoc.
	t.Run("P1-1_heredoc_key_hint_lines_inside_body", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			hint []string
		}{
			{"indented_comma_hint", []string{"  enter confirm, esc cancel"}},
			{"unindented_hint_and_confirm_q", []string{"enter confirm, esc cancel", "Do you want to proceed?"}},
		} {
			lines := []string{
				"────────────────",
				"Bash command",
				"  cat <<'EOF'",
			}
			lines = append(lines, tc.hint...)
			lines = append(lines,
				"────────────────",
				"Bash command",
				"  echo hello",
				"  EOF",
				"Do you want to proceed?",
				"❯ 1. Yes",
				"  2. No",
				"Esc to cancel",
			)
			catScr := strings.Join(lines, "\n")
			wcScr := strings.Replace(catScr, "cat <<'EOF'", "wc -l <<'EOF'", 1)
			rd := CheckDialogReady("claude", catScr)
			if !rd.Ready || rd.Menu == nil || rd.Semantic == nil {
				t.Fatalf("%s: CheckDialogReady failed: %+v", tc.name, rd)
			}
			if !strings.Contains(rd.Menu.Subject, "cat <<'EOF'") || !strings.Contains(rd.Semantic.Subject, "cat <<'EOF'") {
				t.Fatalf("%s: heredoc truncated: menu=%q sem=%q", tc.name, rd.Menu.Subject, rd.Semantic.Subject)
			}
			if MenuPromptSameFor("claude", catScr, wcScr) {
				t.Fatalf("%s: MenuPromptSameFor(claude, cat, wc) must be false", tc.name)
			}
			origPause := MenuEnterRepaintPause
			MenuEnterRepaintPause = 0
			sent := 0
			err := PressMenuEnterFor(
				t.Context(),
				"claude",
				catScr,
				"1. Yes",
				false,
				func(ctx context.Context) (string, error) { return wcScr, nil },
				func(ctx context.Context) error { sent++; return nil },
			)
			MenuEnterRepaintPause = origPause
			if !errors.Is(err, ErrMenuChanged) || sent != 0 {
				t.Fatalf("%s: PressMenuEnterFor(cat -> wc) = (err=%v, sent=%d), want (ErrMenuChanged, 0)", tc.name, err, sent)
			}
		}
	})

	// P1-2: Two-space indented "  ↓ 3. Archive" below "❯ ↑ 2. Keep" must not fabricate option 4.
	t.Run("P1-2_scrolled_arrows_two_space_indent", func(t *testing.T) {
		scr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Ask  Backup   Submit",
			"",
			"  │ Choose backup policy:",
			"",
			"❯ ↑ 2. Keep",
			"  ↓ 3. Archive",
			"     4. Keep snapshot copies",
			"",
			"  Enter to select · ↑/↓ to navigate · Esc to cancel",
		}, "\n")
		rd := CheckDialogReady("claude", scr)
		assertDialogOptionsExact(t, "scrolled_arrows_two_space_down", rd, 0,
			"Ask  Backup   Submit\nChoose backup policy:",
			[]struct {
				num     int
				label   string
				target  string
				wrapped string
			}{
				{2, "Keep", "2. Keep", "Keep"},
				{3, "Archive", "3. Archive", "Archive"},
			},
		)
		if rd.Semantic == nil || len(rd.Semantic.Options) != 2 || rd.Semantic.Options[1].Description != "4. Keep snapshot copies" {
			t.Fatalf("scrolled_arrows_two_space_down: semantic options = %+v", rd.Semantic)
		}
	})

	// P1-3: OpenCode cross-channel foreground conflicts (SGR 7 + SGR 32, SGR 44 + SGR 32) must fail closed.
	t.Run("P1-3_opencode_cross_channel_fg_conflicts", func(t *testing.T) {
		head := "  ┃\n  ┃  \x1b[33m△ Permission required\x1b[0m\n  ┃\n  ┃  $ pwd\n  ┃\n"
		tail := "\n  ┃                                                  ~/sample-project"
		revFg := head + "  ┃   \x1b[7mAllow once\x1b[0m   \x1b[32mAlways allow\x1b[0m   Reject        ⇆ select  enter confirm" + tail
		bgFg := head + "  ┃   \x1b[44mAllow once\x1b[0m   \x1b[32mAlways allow\x1b[0m   Reject        ⇆ select  enter confirm" + tail
		for _, tc := range []struct {
			name string
			scr  string
		}{{"rev_plus_green_fg", revFg}, {"blue_bg_plus_green_fg", bgFg}} {
			if m, ok := ParseChoiceMenuFor("opencode", tc.scr); ok {
				t.Fatalf("%s: ParseChoiceMenuFor unexpectedly accepted: %+v", tc.name, m)
			}
			if rd := CheckDialogReady("opencode", tc.scr); rd.Ready {
				t.Fatalf("%s: CheckDialogReady unexpectedly ready: %+v", tc.name, rd)
			}
			if _, err := ResolveMenuEnterTarget("opencode", tc.scr, []string{"enter"}, ""); !errors.Is(err, ErrMenuUnreadable) {
				t.Fatalf("%s: ResolveMenuEnterTarget err=%v, want ErrMenuUnreadable", tc.name, err)
			}
		}
	})

	// P3: Unnumbered cursor-menu footer rejects prose ("Enter to confirm your name").
	t.Run("P3_cursor_menu_rejects_prose_footer", func(t *testing.T) {
		agyBoxed, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "agy-boxed-trust.txt"))
		if err != nil {
			t.Fatalf("read agy-boxed-trust.txt: %v", err)
		}
		proseBox := strings.Replace(string(agyBoxed), "↑/↓ Navigate · enter Confirm", "Enter to confirm your name", 1)
		if m, ok := ParseChoiceMenuFor("agy", proseBox); ok {
			t.Fatalf("cursor menu accepted prose footer: %+v", m)
		}
		if rd := CheckDialogReady("agy", proseBox); rd.Ready {
			t.Fatalf("CheckDialogReady(agy) accepted prose cursor footer: %+v", rd)
		}
	})
}
