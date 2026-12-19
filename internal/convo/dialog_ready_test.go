package convo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckDialogReadyMatchesDialogScopeMatrix(t *testing.T) {
	cases := loadDialogScopeCases(t)
	for _, tc := range cases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			rd := CheckDialogReady(tc.Agent, tc.Screen)
			if tc.ExpectOK {
				if !rd.Ready {
					t.Fatalf("CheckDialogReady(%q) Ready=false (reason=%q), want Ready=true", tc.Agent, rd.Reason)
				}
				if rd.Menu == nil {
					t.Fatalf("CheckDialogReady(%q) returned nil Menu on ready screen", tc.Agent)
				}
				if rd.Menu.Selected != tc.Selected {
					t.Fatalf("CheckDialogReady(%q) Selected=%d, want %d", tc.Agent, rd.Menu.Selected, tc.Selected)
				}
				if len(rd.Menu.Options) != len(tc.Labels) {
					t.Fatalf("CheckDialogReady(%q) options=%d, want %d", tc.Agent, len(rd.Menu.Options), len(tc.Labels))
				}
				for i, want := range tc.Labels {
					if rd.Menu.Options[i].Label != want {
						t.Fatalf("CheckDialogReady(%q) opt[%d].Label=%q, want %q", tc.Agent, i, rd.Menu.Options[i].Label, want)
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
			} else {
				if rd.Ready {
					t.Fatalf("CheckDialogReady(%q) unexpectedly Ready=true: menu=%+v sem=%+v", tc.Agent, rd.Menu, rd.Semantic)
				}
				if rd.Reason == "" {
					t.Fatalf("CheckDialogReady(%q) returned empty Reason when Ready=false", tc.Agent)
				}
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
	})
}
