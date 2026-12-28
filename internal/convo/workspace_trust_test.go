package convo

import (
	"strings"
	"testing"
)

func TestParseWorkspaceTrustAllAgents(t *testing.T) {
	t.Run("claude_21316_unnumbered_no_exit_first", func(t *testing.T) {
		scr := strings.Join([]string{
			strings.Repeat("─", 80),
			" Accessing workspace:",
			"",
			" /home/ihainan/tmp/corral-v2-real-e2e-repo",
			"",
			" Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source project, or work from",
			" your team). If not, take a moment to review what's in this folder first.",
			"",
			" Claude Code'll be able to read, edit, and execute files here.",
			"",
			" Security guide",
			"",
			" ❯ No, exit",
			"   Yes, I trust this folder",
			"",
			" Enter to confirm · Esc to cancel",
		}, "\n")
		rd := CheckDialogReady("claude", scr)
		if !rd.Ready {
			t.Fatalf("CheckDialogReady(claude 2.1.316) = %+v, want Ready=true", rd)
		}
		info, ok := ParseWorkspaceTrust("claude", scr)
		if !ok {
			t.Fatal("ParseWorkspaceTrust(claude 2.1.316) = false, want true")
		}
		if info.Agent != "claude" || info.WorkspacePath != "/home/ihainan/tmp/corral-v2-real-e2e-repo" {
			t.Fatalf("unexpected info: %+v", info)
		}
		if info.SelectedRow != 0 || info.ExitRow != 0 || info.TrustRow != 1 {
			t.Fatalf("rows = sel:%d trust:%d exit:%d, want sel:0 trust:1 exit:0", info.SelectedRow, info.TrustRow, info.ExitRow)
		}
		if len(info.Digest) != 16 {
			t.Fatalf("Digest = %q, want 16-hex", info.Digest)
		}

		// Moving cursor down to row 1 keeps Digest identical and updates SelectedRow=1.
		scrMoved := strings.Replace(scr, " ❯ No, exit\n   Yes, I trust this folder", "   No, exit\n ❯ Yes, I trust this folder", 1)
		info2, ok2 := ParseWorkspaceTrust("claude", scrMoved)
		if !ok2 {
			t.Fatal("ParseWorkspaceTrust(claude moved) = false, want true")
		}
		if info2.SelectedRow != 1 || info2.Digest != info.Digest {
			t.Fatalf("after move: sel=%d digest=%q (want sel=1 digest=%q)", info2.SelectedRow, info2.Digest, info.Digest)
		}
	})

	t.Run("claude_legacy_numbered_yes_proceed_with_trust_question", func(t *testing.T) {
		scr := strings.Join([]string{
			strings.Repeat("─", 60),
			" Do you trust the files in this folder?",
			"",
			" /home/user/proj",
			"",
			" Claude Code may read files in this folder.",
			"",
			" ❯ 1. Yes, proceed",
			"   2. No, exit",
			"",
			" Enter to confirm · Esc to exit",
		}, "\n")
		info, ok := ParseWorkspaceTrust("claude", scr)
		if !ok {
			t.Fatal("expected legacy claude trust screen with explicit question to parse")
		}
		if info.WorkspacePath != "/home/user/proj" || info.SelectedRow != 0 || info.TrustRow != 0 || info.ExitRow != 1 {
			t.Fatalf("unexpected legacy info: %+v", info)
		}
	})

	t.Run("claude_narrow_wrapped_path", func(t *testing.T) {
		scr := strings.Join([]string{
			"Accessing workspace:",
			"",
			"/home/ihainan/tmp/corral-v2-",
			"real-e2e-repo",
			"",
			" ❯ No, exit",
			"   Yes, I trust",
			"   this folder",
			"",
			"Enter to confirm · Esc to cancel",
		}, "\n")
		info, ok := ParseWorkspaceTrust("claude", scr)
		if !ok {
			t.Fatal("expected narrow wrapped claude trust screen to parse")
		}
		if info.WorkspacePath != "/home/ihainan/tmp/corral-v2-real-e2e-repo" || info.TrustRow != 1 {
			t.Fatalf("unexpected narrow info: %+v", info)
		}
	})

	t.Run("codex_0163_folder_access", func(t *testing.T) {
		scr := strings.Join([]string{
			"Folder access",
			"/home/ihainan/tmp/corral-v2-real-e2e-repo",
			"",
			"Trust this folder? Codex can read, edit, and run files here, subject to your permission settings. Folder settings can run code automatically, even without a model request. Continue only if you trust these files. Your trust decision will be saved.",
			"",
			"> 1. Trust and continue",
			"  2. Back to Agent Command Center",
			"",
			"  enter continue · esc back · ^c quit",
		}, "\n")
		rd := CheckDialogReady("codex", scr)
		if !rd.Ready {
			t.Fatalf("CheckDialogReady(codex 0.163) = %+v, want Ready=true", rd)
		}
		info, ok := ParseWorkspaceTrust("codex", scr)
		if !ok {
			t.Fatal("ParseWorkspaceTrust(codex 0.163) = false, want true")
		}
		if info.Agent != "codex" || info.WorkspacePath != "/home/ihainan/tmp/corral-v2-real-e2e-repo" {
			t.Fatalf("unexpected codex info: %+v", info)
		}
		if info.SelectedRow != 0 || info.TrustRow != 0 || info.ExitRow != 1 {
			t.Fatalf("rows = sel:%d trust:%d exit:%d, want 0/0/1", info.SelectedRow, info.TrustRow, info.ExitRow)
		}
		// Move cursor to row 1 -> Digest unchanged.
		scr2 := strings.Replace(scr, "> 1. Trust and continue\n  2. Back to Agent Command Center", "  1. Trust and continue\n> 2. Back to Agent Command Center", 1)
		info2, ok2 := ParseWorkspaceTrust("codex", scr2)
		if !ok2 || info2.SelectedRow != 1 || info2.Digest != info.Digest {
			t.Fatalf("codex moved: ok=%v info=%+v want sel=1 digest=%q", ok2, info2, info.Digest)
		}
	})

	t.Run("codex_older_you_are_in_directory", func(t *testing.T) {
		scr := strings.Join([]string{
			"> You are in /home/user/proj",
			"",
			"  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk.",
			"",
			"› 1. Yes, continue",
			"  2. No, quit",
			"",
			"  Press enter to continue",
		}, "\n")
		info, ok := ParseWorkspaceTrust("codex", scr)
		if !ok {
			t.Fatal("expected older codex trust screen to parse")
		}
		if info.WorkspacePath != "/home/user/proj" || info.TrustRow != 0 || info.ExitRow != 1 || info.SelectedRow != 0 {
			t.Fatalf("unexpected older codex info: %+v", info)
		}
	})

	t.Run("agy_delegates_exact_digest", func(t *testing.T) {
		scr := strings.Join([]string{
			"Accessing workspace: /workspace/demo",
			"",
			"Do you trust the contents of this project?",
			"",
			"  > Yes, I trust this folder",
			"    No, exit",
			"",
			"↑/↓ Navigate · enter Confirm",
		}, "\n")
		agyInfo, okA := ParseAgyWorkspaceTrust(scr)
		wsInfo, okW := ParseWorkspaceTrust("agy", scr)
		if !okA || !okW {
			t.Fatalf("okA=%v okW=%v", okA, okW)
		}
		if wsInfo.Digest != agyInfo.Digest || wsInfo.WorkspacePath != agyInfo.WorkspacePath || wsInfo.SelectedRow != agyInfo.SelectedIndex {
			t.Fatalf("agy delegation mismatch: %+v vs %+v", wsInfo, agyInfo)
		}
	})

	t.Run("reject_113_spoofs_and_malformed_screens", func(t *testing.T) {
		badCases := []struct {
			name  string
			agent string
			scr   string
		}{
			{
				name:  "claude_spoof_tool_bash",
				agent: "claude",
				scr: strings.Join([]string{
					strings.Repeat("─", 80),
					" Bash command",
					" Accessing workspace:",
					" /home/user/proj",
					" Do you want to proceed?",
					" ❯ 1. Yes, I trust this folder",
					"   2. No, exit",
					" Enter to confirm · Esc to cancel · Tab to amend",
				}, "\n"),
			},
			{
				name:  "claude_spoof_edit_file",
				agent: "claude",
				scr: strings.Join([]string{
					" Edit file /home/user/proj/a.go",
					" Accessing workspace:",
					" /home/user/proj",
					" ❯ Yes, I trust this folder",
					"   No, exit",
					" Enter to confirm · Esc to cancel",
				}, "\n"),
			},
			{
				name:  "claude_spoof_ask_user_question",
				agent: "claude",
				scr: strings.Join([]string{
					"☐ Scope",
					"Accessing workspace:",
					"/home/user/proj",
					"❯ 1. Yes, I trust this folder",
					"  2. No, exit",
					"  3. Type something.",
					"Enter to confirm · Esc to cancel",
				}, "\n"),
			},
			{
				name:  "claude_workspace_without_trust_q_yes_proceed",
				agent: "claude",
				scr: strings.Join([]string{
					" Accessing workspace:",
					" /home/user/proj",
					" ❯ 1. Yes, proceed",
					"   2. No, exit",
					" Enter to confirm · Esc to cancel",
				}, "\n"),
			},
			{
				name:  "claude_assistant_turn_marker_above",
				agent: "claude",
				scr: strings.Join([]string{
					"● Here is a mockup of the trust screen:",
					" Accessing workspace:",
					" /home/user/proj",
					" ❯ No, exit",
					"   Yes, I trust this folder",
					" Enter to confirm · Esc to cancel",
				}, "\n"),
			},
			{
				name:  "claude_missing_path_with_accessing",
				agent: "claude",
				scr: strings.Join([]string{
					" Accessing workspace:",
					" Quick safety check: Is this a project you trust?",
					" ❯ No, exit",
					"   Yes, I trust this folder",
					" Enter to confirm · Esc to cancel",
				}, "\n"),
			},
			{
				name:  "claude_trailing_non_status_line",
				agent: "claude",
				scr: strings.Join([]string{
					" Accessing workspace:",
					" /home/user/proj",
					" ❯ No, exit",
					"   Yes, I trust this folder",
					" Enter to confirm · Esc to cancel",
					" extra trailing output",
				}, "\n"),
			},
			{
				name:  "codex_spoof_tool_command",
				agent: "codex",
				scr: strings.Join([]string{
					"Would you like to run the following command?",
					"  $ printf 'Folder access'",
					"Folder access",
					"/home/user/proj",
					"Trust this folder?",
					"> 1. Trust and continue",
					"  2. Back to Agent Command Center",
					"  enter continue · esc back",
				}, "\n"),
			},
			{
				name:  "codex_turn_marker_above",
				agent: "codex",
				scr: strings.Join([]string{
					"• Printed trust dialog:",
					"Folder access",
					"/home/user/proj",
					"Trust this folder?",
					"> 1. Trust and continue",
					"  2. Back to Agent Command Center",
					"  enter continue · esc back",
				}, "\n"),
			},
			{
				name:  "codex_missing_path",
				agent: "codex",
				scr: strings.Join([]string{
					"Folder access",
					"Trust this folder?",
					"> 1. Trust and continue",
					"  2. Back to Agent Command Center",
					"  enter continue · esc back",
				}, "\n"),
			},
			{
				name:  "codex_trailing_non_status",
				agent: "codex",
				scr: strings.Join([]string{
					"Folder access",
					"/home/user/proj",
					"Trust this folder?",
					"> 1. Trust and continue",
					"  2. Back to Agent Command Center",
					"  enter continue · esc back",
					"  unexpected trailing text",
				}, "\n"),
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				if info, ok := ParseWorkspaceTrust(tc.agent, tc.scr); ok {
					t.Fatalf("ParseWorkspaceTrust(%s) = true (%+v), MUST fail closed", tc.name, info)
				}
			})
		}
	})
}

func TestParseStartupUpdatePrompt(t *testing.T) {
	t.Run("codex_0163_update_available", func(t *testing.T) {
		scr := strings.Join([]string{
			"Update available! 0.163.0 -> 0.180.0",
			"",
			"› 1. Update now (runs `npm install -g @openai/codex`)",
			"  2. Skip",
			"  3. Skip until next version",
			"",
			"enter continue · esc skip",
		}, "\n")
		rd := CheckDialogReady("codex", scr)
		if !rd.Ready {
			t.Fatalf("CheckDialogReady(codex update) = %+v, want Ready=true", rd)
		}
		info, ok := ParseStartupUpdatePrompt("codex", scr)
		if !ok {
			t.Fatal("ParseStartupUpdatePrompt(codex) = false, want true")
		}
		if info.SelectedRow != 0 || info.SkipRow != 1 || !strings.Contains(info.Title, "0.163.0") || len(info.Digest) != 16 {
			t.Fatalf("unexpected update info: %+v", info)
		}

		// Moving cursor to Skip preserves Digest and sets SelectedRow=1.
		scr2 := strings.Replace(scr, "› 1. Update now", "  1. Update now", 1)
		scr2 = strings.Replace(scr2, "  2. Skip", "› 2. Skip", 1)
		info2, ok2 := ParseStartupUpdatePrompt("codex", scr2)
		if !ok2 || info2.SelectedRow != 1 || info2.Digest != info.Digest {
			t.Fatalf("after move: ok=%v info=%+v want sel=1 digest=%q", ok2, info2, info.Digest)
		}
	})

	t.Run("codex_0172_dot_arrow_update", func(t *testing.T) {
		scr := strings.Join([]string{
			"Update available · 0.172.0 → 0.173.0",
			"",
			"› 1. Update now (runs `npm install -g @openai/codex`)",
			"  2. Skip",
			"  3. Skip until next version",
			"",
			"enter continue · esc skip",
		}, "\n")
		info, ok := ParseStartupUpdatePrompt("codex", scr)
		if !ok || info.SkipRow != 1 || info.SelectedRow != 0 {
			t.Fatalf("codex 0.172 update: ok=%v info=%+v", ok, info)
		}
	})

	t.Run("claude_update_available", func(t *testing.T) {
		scr := strings.Join([]string{
			"Update available: 2.1.316 -> 2.1.320",
			"",
			"❯ 1. Update now",
			"  2. Skip",
			"  3. Skip until next version",
			"",
			"Enter to confirm · Esc to cancel",
		}, "\n")
		info, ok := ParseStartupUpdatePrompt("claude", scr)
		if !ok || info.SkipRow != 1 || info.SelectedRow != 0 {
			t.Fatalf("claude update: ok=%v info=%+v", ok, info)
		}
	})

	t.Run("anti_spoof_negative_cases", func(t *testing.T) {
		badCases := []struct {
			name  string
			agent string
			scr   string
		}{
			{
				name:  "update_inside_tool_command",
				agent: "codex",
				scr: strings.Join([]string{
					"Would you like to run the following command?",
					"  $ echo 'Update available! 0.163.0 -> 0.180.0'",
					"› 1. Update now",
					"  2. Skip",
					"enter continue · esc skip",
				}, "\n"),
			},
			{
				name:  "update_not_first_header_line",
				agent: "codex",
				scr: strings.Join([]string{
					"Run command:",
					"Update available! 0.163.0 -> 0.180.0",
					"› 1. Update now",
					"  2. Skip",
					"enter continue · esc skip",
				}, "\n"),
			},
			{
				name:  "claude_bash_command_spoof",
				agent: "claude",
				scr: strings.Join([]string{
					"Bash command",
					"Update available: 2.1.316 -> 2.1.320",
					"❯ 1. Update now",
					"  2. Skip",
					"Enter to confirm · Esc to cancel",
				}, "\n"),
			},
			{
				name:  "missing_skip_option",
				agent: "codex",
				scr: strings.Join([]string{
					"Update available! 0.163.0 -> 0.180.0",
					"› 1. Update now",
					"  2. View changelog",
					"enter continue · esc skip",
				}, "\n"),
			},
			{
				name:  "turn_marker_spoof",
				agent: "codex",
				scr: strings.Join([]string{
					"• Update available! 0.163.0 -> 0.180.0",
					"› 1. Update now",
					"  2. Skip",
					"enter continue · esc skip",
				}, "\n"),
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				if info, ok := ParseStartupUpdatePrompt(tc.agent, tc.scr); ok {
					t.Fatalf("ParseStartupUpdatePrompt(%s) = true (%+v), MUST fail closed", tc.name, info)
				}
			})
		}
	})
}
