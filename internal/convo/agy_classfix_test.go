package convo

import (
	"fmt"
	"strings"
	"testing"
)

func wrapTextSoft(s string, width int) []string {
	words := strings.Fields(s)
	if len(words) == 0 || width <= 0 {
		return nil
	}
	var out []string
	cur := words[0]
	for _, w := range words[1:] {
		if len([]rune(cur))+1+len([]rune(w)) <= width {
			cur += " " + w
		} else {
			out = append(out, cur)
			cur = w
		}
	}
	out = append(out, cur)
	return out
}

func wrapTextHard(s string, width int) []string {
	runes := []rune(s)
	if len(runes) == 0 || width <= 0 {
		return nil
	}
	var out []string
	for len(runes) > width {
		out = append(out, string(runes[:width]))
		runes = runes[width:]
	}
	if len(runes) > 0 {
		out = append(out, string(runes))
	}
	return out
}

func TestAgyClassFix10ApprovalsSoftAndHardWrapWidths(t *testing.T) {
	widths := []int{36, 37, 38, 39, 40, 41, 42, 43, 44, 45, 46, 47, 48, 60, 80, 120}
	cases := []struct {
		name    string
		header  string
		body    string
		footer  string
		wantCat string
		wantEsc bool
	}{
		{
			name:    "run_command",
			header:  "Run this command?",
			body:    "  echo hello",
			footer:  "Enter confirm · Tab amend · Esc cancel",
			wantCat: "command",
		},
		{
			name:    "sandbox_bypass",
			header:  "Allow sandbox bypass for command execution?",
			body:    "  Confirm the command is safe to run outside the sandbox.\n  curl https://example.com",
			footer:  "Enter confirm · Esc cancel",
			wantCat: "command",
		},
		{
			name:    "admin_elevation",
			header:  "Allow administrator elevation?",
			body:    "  systemctl status nginx",
			footer:  "Enter confirm · Esc cancel",
			wantCat: "command",
		},
		{
			name:    "file_edit_esc_disabled",
			header:  "Accept this file edit?",
			body:    "  Edit: /workspace/demo/main.go",
			footer:  "Esc disabled during file edits — press 1 to accept or 2 to reject.",
			wantCat: "file_edit",
			wantEsc: true,
		},
		{
			name:    "file_create",
			header:  "Allow creation of this file?",
			body:    "  New file: /workspace/demo/new.txt",
			footer:  "Enter confirm · Esc cancel",
			wantCat: "file_edit",
		},
		{
			name:    "file_access",
			header:  "Allow access to this file?",
			body:    "  File: /workspace/demo/secret.env",
			footer:  "Enter confirm · Esc cancel",
			wantCat: "file_access",
		},
		{
			name:    "external_dir_access",
			header:  "Allow external directory access?",
			body:    "  Path: /workspace/shared/config",
			footer:  "Enter confirm · Esc cancel",
			wantCat: "file_access",
		},
		{
			name:    "url_access",
			header:  "Allow access to this URL?",
			body:    "  https://docs.example.org/api/v2",
			footer:  "Enter confirm · Esc cancel",
			wantCat: "url_access",
		},
		{
			name:    "tool_call",
			header:  "Allow calling this tool?",
			body:    "  Server: github\n  Tool: create_issue",
			footer:  "Enter confirm · Esc cancel",
			wantCat: "tool_call",
		},
		{
			name:    "remote_debugging",
			header:  "Allow remote debugging?",
			body:    "  Target: http://127.0.0.1:9222/json",
			footer:  "Enter confirm · Esc cancel",
			wantCat: "remote_debugging",
		},
	}

	for _, tc := range cases {
		for _, mode := range []string{"soft", "hard"} {
			for _, w := range widths {
				t.Run(fmt.Sprintf("%s_%s_%dcol", tc.name, mode, w), func(t *testing.T) {
					wrapFn := wrapTextSoft
					if mode == "hard" {
						wrapFn = wrapTextHard
					}
					rule := strings.Repeat("─", min(w, 60))
					var lines []string
					lines = append(lines, rule)
					lines = append(lines, tc.body)
					lines = append(lines, wrapFn(tc.header, w)...)
					lines = append(lines, "")
					lines = append(lines, "› 1. Yes, allow once")
					lines = append(lines, "  2. No, deny")
					lines = append(lines, "")
					lines = append(lines, wrapFn(tc.footer, w)...)
					scr := strings.Join(lines, "\n")

					rd := CheckDialogReady("agy", scr)
					if !rd.Ready || rd.Menu == nil {
						t.Fatalf("CheckDialogReady failed at %d cols (%s): %+v\nscreen:\n%s", w, mode, rd, scr)
					}
					meta := ParseAgyDialogMeta(scr)
					if !meta.IsPermission || meta.PermCategory != tc.wantCat {
						t.Fatalf("ParseAgyDialogMeta = %+v, want IsPermission=true PermCategory=%q\nscreen:\n%s", meta, tc.wantCat, scr)
					}
					if meta.EscDisabled != tc.wantEsc {
						t.Fatalf("EscDisabled = %v, want %v", meta.EscDisabled, tc.wantEsc)
					}
				})
			}
		}
	}
}

func TestAgyClassFixWrappedSecurityWarningAndFooterBoundaries(t *testing.T) {
	widths := []int{36, 38, 40, 42, 44, 48}
	for _, mode := range []string{"soft", "hard"} {
		wrapFn := wrapTextSoft
		if mode == "hard" {
			wrapFn = wrapTextHard
		}
		for _, w := range widths {
			lines := []string{
				strings.Repeat("─", w),
				"  curl https://example.org",
			}
			lines = append(lines, wrapFn("Allow sandbox bypass for command execution?", w)...)
			lines = append(lines, wrapFn("Confirm the command is safe to run outside the sandbox.", w)...)
			lines = append(lines, "› 1. Yes, allow once", "  2. No, deny", "Enter confirm · Esc cancel")
			warn := ExtractAgySecurityWarning(strings.Join(lines, "\n"))
			if !strings.Contains(warn, "Allow sandbox bypass for command execution?") {
				t.Fatalf("%s %dcol missing bypass header in warning: %q", mode, w, warn)
			}
			if !strings.Contains(warn, "Confirm the command is safe to run outside the sandbox.") {
				t.Fatalf("%s %dcol missing sandbox safety note in warning: %q", mode, w, warn)
			}
		}
	}

	// Never join across numbered options, input prompts, code fences, or turn boundaries.
	crossFence := strings.Join([]string{
		"```",
		"Allow sandbox bypass for",
		"command execution?",
		"```",
		"Run this command?",
		"› 1. Allow",
		"  2. Deny",
		"Enter confirm · Esc cancel",
	}, "\n")
	if _, _, _, ok := MatchAgyDialogHeaderAt([]string{"Allow sandbox bypass for", "```"}, 0); ok {
		t.Fatalf("header reflow must not cross code fence")
	}
	if _, _, _, ok := MatchAgyDialogHeaderAt([]string{"Allow sandbox bypass for", "› 1. Allow"}, 0); ok {
		t.Fatalf("header reflow must not cross numbered option")
	}
	if _, _, _, ok := MatchAgyDialogHeaderAt([]string{"Allow sandbox bypass for", "> command execution?"}, 0); ok {
		t.Fatalf("header reflow must not cross input prompt")
	}
	if _, _, _, ok := MatchAgyDialogHeaderAt([]string{"Allow sandbox bypass for", "● command execution?"}, 0); ok {
		t.Fatalf("header reflow must not cross turn boundary")
	}
	_ = crossFence

	// File-edit footer must NOT swallow arbitrary prose between prefix and suffix.
	proseBody := []string{
		"Esc disabled during file edits —",
		"some random prose line that should never be matched",
		"press 1 to accept or 2 to reject.",
	}
	if _, _, ok := MatchWrappedAgyEscDisabledFooter(proseBody, len(proseBody)-1); ok {
		t.Fatalf("MatchWrappedAgyEscDisabledFooter greedily swallowed arbitrary prose")
	}

	// AskQuestion Esc Later + 6-line wrapped Ask key-hint regression.
	escLaterScr := strings.Join([]string{
		"Question 1/2: Pick target?",
		"› 1. Staging",
		"  2. Production",
		"Enter Select · Esc Later",
	}, "\n")
	rd := CheckDialogReady("agy", escLaterScr)
	if !rd.Ready || rd.Menu == nil {
		t.Fatalf("Esc Later screen failed CheckDialogReady: %+v", rd)
	}
	meta := ParseAgyDialogMeta(escLaterScr)
	if !meta.IsAskQuestion {
		t.Fatalf("Esc Later screen should classify as AskQuestion: %+v", meta)
	}

	sixLineHint := []string{
		"Enter to",
		"select",
		"·",
		"↑/↓ to",
		"navigate ·",
		"Esc to cancel",
	}
	st, joined, ok := JoinWrappedAskKeyHint(sixLineHint, len(sixLineHint)-1)
	if !ok || st != 0 || !strings.Contains(joined, "Esc to cancel") {
		t.Fatalf("6-line JoinWrappedAskKeyHint regression: st=%d joined=%q ok=%v", st, joined, ok)
	}
}

func TestAgyClassFixSubagentAndWorkspaceTrustIsolation(t *testing.T) {
	parentLog := `{"step_index":10,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}` + "\n"

	subagentScreens := []struct {
		name string
		scr  string
	}{
		{
			name: "subagent_detail_wide",
			scr: strings.Join([]string{
				"Trajectory — Codebase Researcher (12 steps)",
				"  1. Read /workspace/demo/main.go",
				"  2. Search symbols",
				"",
				"Read-only trajectory view · use /bots to return",
			}, "\n"),
		},
		{
			name: "subagent_detail_36col_wrapped",
			scr: strings.Join([]string{
				"Trajectory — Codebase Researcher",
				"(12 steps)",
				"  1. Read /workspace/demo/main.go",
				"  2. Search symbols",
				"Read-only trajectory",
				"view · use /bots to",
				"return",
			}, "\n"),
		},
		{
			name: "viewing_subagent_banner_36col",
			scr: strings.Join([]string{
				"Viewing subagent: Diff Reviewer",
				"› 1. Step one",
				"  2. Step two",
				"Esc back · use /bots to return",
			}, "\n"),
		},
	}

	for _, tc := range subagentScreens {
		t.Run(tc.name, func(t *testing.T) {
			rd := CheckDialogReady("agy", tc.scr)
			if rd.Ready || rd.Reason != "agy_subagent_view" {
				t.Fatalf("CheckDialogReady = %+v, want Ready=false Reason=agy_subagent_view", rd)
			}
			m, _ := ResolveAgyCallV2Scoped([]byte(parentLog), "sess-1", tc.scr)
			if m.Status != InstanceNotFound {
				t.Fatalf("ResolveAgyCallV2Scoped bound parent call in subagent view: %+v", m)
			}
		})
	}

	// Historical scrollback containing Viewing subagent followed by a complete
	// parent PromptModel input box MUST NOT lock out an active parent approval!
	historicalSubagentThenActivePerm := strings.Join([]string{
		"Trajectory — Codebase Researcher (4 steps)",
		"Read-only trajectory view · use /bots to return",
		"Viewing subagent: Researcher",
		"────────────────────────────────────────────",
		"> go test ./...",
		"────────────────────────────────────────────",
		"Requesting permission for:",
		"  go test ./...",
		"Run this command?",
		"› 1. Yes, allow once",
		"  2. No, deny",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n")
	rdActive := CheckDialogReady("agy", historicalSubagentThenActivePerm)
	if !rdActive.Ready || rdActive.Menu == nil {
		t.Fatalf("historical subagent scrollback locked out active dialog: %+v", rdActive)
	}
	mActive, _ := ResolveAgyCallV2Scoped([]byte(parentLog), "sess-1", historicalSubagentThenActivePerm)
	if mActive.Status != InstanceOK {
		t.Fatalf("active parent dialog after historical subagent scrollback failed to bind: %+v", mActive)
	}

	// P0-1 Round 2 counterexample 1: prose "echo back to parent session" inside
	// a subagent command preview MUST NEVER count as a parent-return boundary.
	t.Run("subagent_command_preview_back_to_parent_session_rejected", func(t *testing.T) {
		backLog := `{"step_index":12,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo back to parent session"}}]}` + "\n"
		scr := strings.Join([]string{
			"Viewing subagent: Researcher",
			"Requesting permission for:",
			"  echo back to parent session",
			"Run this command?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		rd := CheckDialogReady("agy", scr)
		if rd.Ready || rd.Reason != "agy_subagent_view" {
			t.Fatalf("CheckDialogReady(echo back to parent session) = %+v, want Ready=false Reason=agy_subagent_view", rd)
		}
		if m, _ := ResolveAgyCallV2Scoped([]byte(backLog), "sess-1", scr); m.Status != InstanceNotFound {
			t.Fatalf("ResolveAgyCallV2Scoped bound parent call via prose back to parent session: %+v", m)
		}
	})

	// P0-1 Round 2 counterexample 2: 51-line trajectory between subagent marker
	// and embedded approval menu MUST still be isolated across the full capture.
	t.Run("subagent_51_line_trajectory_embedded_approval_rejected", func(t *testing.T) {
		echoLog := `{"step_index":13,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo test"}}]}` + "\n"
		var lines []string
		lines = append(lines, "Viewing subagent: Researcher")
		for i := 1; i <= 51; i++ {
			lines = append(lines, fmt.Sprintf("  step %02d: inspecting files", i))
		}
		lines = append(lines,
			"Requesting permission for:",
			"  echo test",
			"Run this command?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		)
		scr := strings.Join(lines, "\n")
		rd := CheckDialogReady("agy", scr)
		if rd.Ready || rd.Reason != "agy_subagent_view" {
			t.Fatalf("CheckDialogReady(51-line subagent) = %+v, want Ready=false Reason=agy_subagent_view", rd)
		}
		if m, _ := ResolveAgyCallV2Scoped([]byte(echoLog), "sess-1", scr); m.Status != InstanceNotFound {
			t.Fatalf("ResolveAgyCallV2Scoped bound parent call past 50-line window: %+v", m)
		}
	})

	// P0-1 regression: Subagent view embedding an approval menu MUST stay
	// isolated (Ready=false, Reason=agy_subagent_view) and NEVER bind a parent
	// session pending run_command call!
	t.Run("subagent_embedded_approval_menu_rejects_parent_binding", func(t *testing.T) {
		echoLog := `{"step_index":11,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo test"}}]}` + "\n"
		embeddedScr := strings.Join([]string{
			"Viewing subagent: Researcher",
			"Requesting permission for:",
			"  echo test",
			"Run this command?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		rd := CheckDialogReady("agy", embeddedScr)
		if rd.Ready || rd.Reason != "agy_subagent_view" {
			t.Fatalf("CheckDialogReady(subagent embedded menu) = %+v, want Ready=false Reason=agy_subagent_view", rd)
		}
		m, _ := ResolveAgyCallV2Scoped([]byte(echoLog), "sess-1", embeddedScr)
		if m.Status != InstanceNotFound {
			t.Fatalf("ResolveAgyCallV2Scoped bound parent call inside subagent approval: %+v", m)
		}
		// Compute the parent's real call_id from a clean parent screen and verify
		// VerifyAgyCallPendingV2Scoped strictly rejects the subagent-embedded screen.
		parentOnlyScr := strings.Join([]string{
			"Requesting permission for:",
			"  echo test",
			"Run this command?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		parentMatch, _ := ResolveAgyCallV2Scoped([]byte(echoLog), "sess-1", parentOnlyScr)
		if parentMatch.Status != InstanceOK || parentMatch.CallID == "" {
			t.Fatalf("baseline parent match failed: %+v", parentMatch)
		}
		vm, _ := VerifyAgyCallPendingV2Scoped([]byte(echoLog), "sess-1", parentMatch.CallID, embeddedScr)
		if vm.Status != InstanceNotFound {
			t.Fatalf("VerifyAgyCallPendingV2Scoped accepted subagent-embedded screen: %+v", vm)
		}

		// Explicit parent PromptModel input box (──── / > ... / ────) below a
		// historical subagent view DOES prove we returned to the parent session.
		afterPromptBox := strings.Join([]string{
			"Viewing subagent: Researcher",
			"Read-only trajectory view · use /bots to return",
			"────────────────────────────────────────────",
			"> echo test please",
			"────────────────────────────────────────────",
			"Requesting permission for:",
			"  echo test",
			"Run this command?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		rdBack := CheckDialogReady("agy", afterPromptBox)
		if !rdBack.Ready {
			t.Fatalf("parent dialog after PromptModel box should be ready: %+v", rdBack)
		}
		mBack, _ := ResolveAgyCallV2Scoped([]byte(echoLog), "sess-1", afterPromptBox)
		if mBack.Status != InstanceOK || mBack.CallID != parentMatch.CallID {
			t.Fatalf("parent dialog after PromptModel box failed to bind: %+v", mBack)
		}
	})

	// WorkspaceTrustModel at 36-48 cols (both soft and hard wraps) MUST return
	// Ready=true (consistent with TS & dialog_ready_golden.json), be recognized
	// by IsAgyWorkspaceTrustDialog, and NEVER bind to a tool call_id.
	trustHeaders := []string{
		"Do you trust the contents of this project?",
		"Do you trust the files in this folder?",
	}
	for _, hdr := range trustHeaders {
		for _, mode := range []string{"soft", "hard"} {
			wrapFn := wrapTextSoft
			if mode == "hard" {
				wrapFn = wrapTextHard
			}
			for _, w := range []int{36, 38, 40, 42, 48, 80} {
				lines := []string{strings.Repeat("─", w)}
				lines = append(lines, wrapFn(hdr, w)...)
				lines = append(lines, "  /workspace/demo", "", "  > Yes, I trust this folder", "    No, exit", "", "↑/↓ Navigate · enter Confirm")
				scr := strings.Join(lines, "\n")
				rd := CheckDialogReady("agy", scr)
				if !rd.Ready || !IsAgyWorkspaceTrustDialog(rd) {
					t.Fatalf("trust %q %s %dcol = (Ready=%v, Reason=%q, trust=%v), want Ready=true IsAgyWorkspaceTrustDialog=true", hdr, mode, w, rd.Ready, rd.Reason, IsAgyWorkspaceTrustDialog(rd))
				}
				m, _ := ResolveAgyCallV2Scoped([]byte(parentLog), "sess-1", scr)
				if m.Status != InstanceNotFound {
					t.Fatalf("trust %q %s %dcol bound unexpectedly: %+v", hdr, mode, w, m)
				}
				vm, _ := VerifyAgyCallPendingV2Scoped([]byte(parentLog), "sess-1", "agy:10:0:Bash:0000000000000000", scr)
				if vm.Status != InstanceNotFound {
					t.Fatalf("trust %q %s %dcol verified unexpectedly: %+v", hdr, mode, w, vm)
				}
			}
		}
	}
}

func TestAgyClassFixStrictPositiveEvidenceForNewPermClasses(t *testing.T) {
	t.Run("url_access_positive_and_fail_closed", func(t *testing.T) {
		urlLog := `{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/guides/auth"}}]}` + "\n"
		goodScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  https://docs.example.org/guides/auth",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlLog), goodScr); m.Status != InstanceOK || m.ToolName != "WebFetch" {
			t.Fatalf("url_access positive match failed: %+v", m)
		}

		// Wrapped URL across 36 cols.
		wrappedURLScr := strings.Join([]string{
			"────────────────────────────────────",
			"  https://docs.example.org/guides/",
			"  auth",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlLog), wrappedURLScr); m.Status != InstanceOK {
			t.Fatalf("url_access wrapped match failed: %+v", m)
		}

		// Missing URL evidence -> single candidate MUST fail closed!
		missingScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlLog), missingScr); m.Status != InstanceNotFound {
			t.Fatalf("url_access missing preview must fail closed, got %+v", m)
		}

		// Contradictory host -> fail closed!
		wrongHostScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  https://evil.example.net/guides/auth",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlLog), wrongHostScr); m.Status != InstanceNotFound {
			t.Fatalf("url_access contradictory host must fail closed, got %+v", m)
		}

		// Truncated host -> fail closed!
		truncHostScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  https://docs.exam...",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlLog), truncHostScr); m.Status != InstanceNotFound {
			t.Fatalf("url_access truncated host must fail closed, got %+v", m)
		}

		// Incompatible tool (Bash) -> fail closed!
		bashLog := `{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"curl https://docs.example.org/guides/auth"}}]}` + "\n"
		if m, _ := ResolveAgyCallV2([]byte(bashLog), goodScr); m.Status != InstanceNotFound {
			t.Fatalf("url_access must reject Bash tool, got %+v", m)
		}
	})

	t.Run("tool_call_positive_and_fail_closed", func(t *testing.T) {
		mcpLog := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"notion","ToolName":"search_pages","Arguments":{"query":"plan"}}}]}` + "\n"
		goodScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Server: notion",
			"  Tool: search_pages",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), goodScr); m.Status != InstanceOK || m.ToolName != "mcp__notion__search_pages" {
			t.Fatalf("tool_call positive match failed: %+v", m)
		}

		// Missing tool preview -> single candidate MUST fail closed!
		missingScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), missingScr); m.Status != InstanceNotFound {
			t.Fatalf("tool_call missing preview must fail closed, got %+v", m)
		}

		// Contradictory server -> fail closed!
		wrongServerScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Server: jira",
			"  Tool: search_pages",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), wrongServerScr); m.Status != InstanceNotFound {
			t.Fatalf("tool_call contradictory server must fail closed, got %+v", m)
		}

		// Contradictory tool -> fail closed!
		wrongToolScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Server: notion",
			"  Tool: delete_page",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), wrongToolScr); m.Status != InstanceNotFound {
			t.Fatalf("tool_call contradictory tool must fail closed, got %+v", m)
		}

		// Builtin file/command tool must NOT bind to Allow calling this tool?
		readLog := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file","args":{"Path":"/workspace/demo/search_pages.go"}}]}` + "\n"
		if m, _ := ResolveAgyCallV2([]byte(readLog), goodScr); m.Status != InstanceNotFound {
			t.Fatalf("tool_call must reject builtin Read tool, got %+v", m)
		}
	})

	t.Run("remote_debugging_positive_and_fail_closed", func(t *testing.T) {
		dbgLog := `{"step_index":3,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"browser_attach_cdp","args":{"Endpoint":"http://127.0.0.1:9222/json"}}]}` + "\n"
		goodScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Endpoint: http://127.0.0.1:9222/json",
			"Allow remote debugging?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(dbgLog), goodScr); m.Status != InstanceOK {
			t.Fatalf("remote_debugging positive match failed: %+v", m)
		}

		// Missing target preview -> single candidate MUST fail closed!
		missingScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"Allow remote debugging?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(dbgLog), missingScr); m.Status != InstanceNotFound {
			t.Fatalf("remote_debugging missing target must fail closed, got %+v", m)
		}

		// Contradictory port -> fail closed!
		wrongPortScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Endpoint: http://127.0.0.1:9333/json",
			"Allow remote debugging?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(dbgLog), wrongPortScr); m.Status != InstanceNotFound {
			t.Fatalf("remote_debugging contradictory port must fail closed, got %+v", m)
		}
	})
}

func TestAgyClassFixRound2BindingHardeningCounterexamples(t *testing.T) {
	// P0-2: Structured URL & remote_debugging exact verification counterexamples.
	t.Run("P0_2_url_and_remote_debugging_strict_target_matching", func(t *testing.T) {
		// 1. Different query string (?x=1 vs ?x=2) MUST reject.
		logQ1 := `{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/a?x=1"}}]}` + "\n"
		scrQ2 := strings.Join([]string{
			"────────────────────────────────────────────",
			"  https://docs.example.org/a?x=2",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(logQ1), scrQ2); m.Status != InstanceNotFound {
			t.Fatalf("query mismatch (?x=1 vs ?x=2) must fail closed, got %+v", m)
		}
		scrQ1 := strings.Replace(scrQ2, "?x=2", "?x=1", 1)
		mQ1, _ := ResolveAgyCallV2([]byte(logQ1), scrQ1)
		if mQ1.Status != InstanceOK {
			t.Fatalf("exact query match failed: %+v", mQ1)
		}
		if vm, _ := VerifyAgyCallPendingV2([]byte(logQ1), mQ1.CallID, scrQ2); vm.Status != InstanceNotFound {
			t.Fatalf("VerifyAgyCallPendingV2 accepted mismatched query: %+v", vm)
		}

		// 2. Different scheme, explicit port, case-sensitive path, or parent path MUST reject.
		logAB := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/a/b"}}]}` + "\n"
		badURLScreens := map[string]string{
			"scheme_port_case_parent": "  http://docs.example.org:8080/A",
			"scheme_only_diff":        "  http://docs.example.org/a/b",
			"port_only_diff":          "  https://docs.example.org:8443/a/b",
			"case_path_diff":          "  https://docs.example.org/A/b",
			"parent_path_untruncated": "  https://docs.example.org/a",
			"truncated_before_slash":  "  https://docs.example.org...",
			"short_ellipsis_lt36":     "  https://docs.example.org/a/...",
		}
		for name, line := range badURLScreens {
			scr := strings.Join([]string{
				"────────────────────────────────────────────",
				line,
				"Allow access to this URL?",
				"› 1. Allow once",
				"  2. Deny",
				"Enter confirm · Esc cancel",
			}, "\n")
			if m, _ := ResolveAgyCallV2([]byte(logAB), scr); m.Status != InstanceNotFound {
				t.Fatalf("url_access %s must fail closed, got %+v", name, m)
			}
		}
		// Default port normalization (https == https:443) succeeds.
		defaultPortScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  https://docs.example.org:443/a/b",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(logAB), defaultPortScr); m.Status != InstanceOK {
			t.Fatalf("url_access default_https_port should succeed, got %+v", m)
		}
		// Controlled post-slash ellipsis truncation requires >= 36 chars before "...".
		longURLLog := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/api/v2/resources/items/detail"}}]}` + "\n"
		longTruncScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  https://docs.example.org/api/v2/resources/items/...",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(longURLLog), longTruncScr); m.Status != InstanceOK {
			t.Fatalf("url_access controlled_truncation (>=36 chars) should succeed, got %+v", m)
		}
		// Short (< 36 chars before "...") URL ending in "..." must match literally,
		// NEVER prefix-matching a different query/path like ?x=123.
		shortQ123Log := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/a?x=123"}}]}` + "\n"
		shortQ123GoodScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  https://docs.example.org/a?x=123",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		mQ123, _ := ResolveAgyCallV2([]byte(shortQ123Log), shortQ123GoodScr)
		if mQ123.Status != InstanceOK {
			t.Fatalf("url_access exact ?x=123 baseline should succeed, got %+v", mQ123)
		}
		shortDotsScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  https://docs.example.org/a?x=1...",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(shortQ123Log), shortDotsScr); m.Status != InstanceNotFound {
			t.Fatalf("url_access short <36 char ellipsis must NOT prefix-match ?x=123, got %+v", m)
		}
		if vm, _ := VerifyAgyCallPendingV2([]byte(shortQ123Log), mQ123.CallID, shortDotsScr); vm.Status != InstanceNotFound {
			t.Fatalf("url_access verify short <36 char ellipsis must NOT prefix-match ?x=123, got %+v", vm)
		}
		shortDotsLitLog := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/a?x=1..."}}]}` + "\n"
		if m, _ := ResolveAgyCallV2([]byte(shortDotsLitLog), shortDotsScr); m.Status != InstanceOK {
			t.Fatalf("url_access short <36 char ellipsis should match literal candidate, got %+v", m)
		}

		// 3. Remote debugging bare endpoint boundary (127.0.0.1:9222 vs 127.0.0.10:9222) MUST reject!
		dbgLog := `{"step_index":3,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"browser_attach_cdp","args":{"Endpoint":"http://127.0.0.1:9222/json"}}]}` + "\n"
		badIPScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Target: 127.0.0.10:9222",
			"Allow remote debugging?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(dbgLog), badIPScr); m.Status != InstanceNotFound {
			t.Fatalf("remote_debugging 127.0.0.10:9222 must NOT match 127.0.0.1:9222, got %+v", m)
		}
		exactBareScr := strings.Replace(badIPScr, "127.0.0.10:9222", "127.0.0.1:9222", 1)
		if m, _ := ResolveAgyCallV2([]byte(dbgLog), exactBareScr); m.Status != InstanceOK {
			t.Fatalf("remote_debugging exact bare 127.0.0.1:9222 should match, got %+v", m)
		}
		wrongPathDbgScr := strings.Replace(badIPScr, "Target: 127.0.0.10:9222", "Target: 127.0.0.1:9222/other", 1)
		if m, _ := ResolveAgyCallV2([]byte(dbgLog), wrongPathDbgScr); m.Status != InstanceNotFound {
			t.Fatalf("remote_debugging wrong path /other must fail closed, got %+v", m)
		}
	})

	// P0-3: MCP server/tool exact identifier matching and call_mcp_tool wrapper ban.
	t.Run("P0_3_mcp_server_exact_and_no_wrapper_fallback", func(t *testing.T) {
		mcpLog := `{"step_index":4,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"notion","ToolName":"search_pages","Arguments":{"query":"plan"}}}]}` + "\n"

		// Counterexample 1: Server: notion-dev MUST NOT match ServerName="notion"!
		srvPrefixScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Server: notion-dev",
			"  Tool: search_pages",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), srvPrefixScr); m.Status != InstanceNotFound {
			t.Fatalf("MCP Server: notion-dev must NOT bind notion/search_pages, got %+v", m)
		}

		// Counterexample 2: Tool: call_mcp_tool MUST NOT serve as positive evidence!
		wrapperOnlyScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Tool: call_mcp_tool",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), wrapperOnlyScr); m.Status != InstanceNotFound {
			t.Fatalf("MCP generic wrapper Tool: call_mcp_tool must fail closed, got %+v", m)
		}

		// Counterexample 3: Missing server evidence when candidate carries a server name MUST fail closed!
		noServerScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Tool: search_pages",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), noServerScr); m.Status != InstanceNotFound {
			t.Fatalf("MCP missing server evidence must fail closed, got %+v", m)
		}

		// Positive: composite "notion/search_pages" succeeds.
		compositeScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Tool: notion/search_pages",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), compositeScr); m.Status != InstanceOK {
			t.Fatalf("MCP composite Tool: notion/search_pages should match, got %+v", m)
		}

		// P0-3 Round 2 counterexamples: exact case, leading/trailing underscore, and paired composite structure.
		underscoreLog := `{"step_index":4,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"notion","ToolName":"_search_pages"}}]}` + "\n"
		if m, _ := ResolveAgyCallV2([]byte(underscoreLog), compositeScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-3: notion/_search_pages must NOT match notion/search_pages, got %+v", m)
		}
		upperToolScr := strings.Replace(compositeScr, "notion/search_pages", "notion/Search_Pages", 1)
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), upperToolScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-3: notion/search_pages must NOT match notion/Search_Pages, got %+v", m)
		}
		upperSrvLog := `{"step_index":4,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"Notion","ToolName":"search_pages"}}]}` + "\n"
		if m, _ := ResolveAgyCallV2([]byte(upperSrvLog), compositeScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-3: Notion/search_pages must NOT match notion/search_pages, got %+v", m)
		}
		stitchedScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  notion/update_pages",
			"  Source: search_pages",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), stitchedScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-3: notion/update_pages + Source: search_pages must NOT bind notion/search_pages, got %+v", m)
		}

		// P0-2 Round 2 counterexamples: preserve trailing "!" and balanced ")" in URLs.
		urlBangCand := `{"step_index":9,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/a?x=1"}}]}` + "\n"
		urlBangScr := strings.Join([]string{
			"URL: https://docs.example.org/a?x=1!",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlBangCand), urlBangScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-2: ?x=1 must NOT match ?x=1!, got %+v", m)
		}
		urlParenCand := `{"step_index":10,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/wiki/Go_(programming_language)"}}]}` + "\n"
		urlUnclosedParenScr := strings.Join([]string{
			"URL: https://docs.example.org/wiki/Go_(programming_language",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlParenCand), urlUnclosedParenScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-2: Go_(programming_language) must NOT match truncated Go_(programming_language, got %+v", m)
		}
		urlWrappedParenScr := strings.Join([]string{
			"Target: (https://docs.example.org/wiki/Go_(programming_language))",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlParenCand), urlWrappedParenScr); m.Status != InstanceOK {
			t.Fatalf("P0-2: outer-parenthesized balanced URL should still match, got %+v", m)
		}

		// P0-2 Round 3 counterexamples: NEVER strip trailing ',', ';', '.', '!', ')' or one-sided wrappers;
		// allow only paired outer wrappers and single trailing '?' on "Allow fetching <url>?" title lines.
		urlX1GoodScr := strings.Join([]string{
			"URL: https://docs.example.org/a?x=1",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		mX1Good, _ := ResolveAgyCallV2([]byte(urlBangCand), urlX1GoodScr)
		if mX1Good.Status != InstanceOK {
			t.Fatalf("P0-2 R3: exact ?x=1 baseline should bind, got %+v", mX1Good)
		}
		for name, badToken := range map[string]string{
			"trailing_bang":   "https://docs.example.org/a?x=1!",
			"trailing_comma":  "https://docs.example.org/a?x=1,",
			"trailing_semi":   "https://docs.example.org/a?x=1;",
			"trailing_dot":    "https://docs.example.org/a?x=1.",
			"trailing_rparen": "https://docs.example.org/a?x=1)",
			"one_sided_quote": `"https://docs.example.org/a?x=1`,
		} {
			badScr := strings.Join([]string{
				"URL: " + badToken,
				"Allow access to this URL?",
				"› 1. Allow once",
				"  2. Deny",
				"Enter confirm · Esc cancel",
			}, "\n")
			if m, _ := ResolveAgyCallV2([]byte(urlBangCand), badScr); m.Status != InstanceNotFound {
				t.Fatalf("P0-2 R3 %s: first bind must fail closed (not_found), got %+v", name, m)
			}
			if vm, _ := VerifyAgyCallPendingV2([]byte(urlBangCand), mX1Good.CallID, badScr); vm.Status != InstanceNotFound {
				t.Fatalf("P0-2 R3 %s: pre-submit verify must fail closed (not_found), got %+v", name, vm)
			}
		}
		for name, goodToken := range map[string]string{
			"paired_parens": "(https://docs.example.org/a?x=1)",
			"paired_angles": "<https://docs.example.org/a?x=1>",
			"paired_quotes": `"https://docs.example.org/a?x=1"`,
		} {
			goodScr := strings.Join([]string{
				"URL: " + goodToken,
				"Allow access to this URL?",
				"› 1. Allow once",
				"  2. Deny",
				"Enter confirm · Esc cancel",
			}, "\n")
			if m, _ := ResolveAgyCallV2([]byte(urlBangCand), goodScr); m.Status != InstanceOK {
				t.Fatalf("P0-2 R3 %s: paired wrapper should bind, got %+v", name, m)
			}
		}
		urlParenDirectScr := strings.Join([]string{
			"URL: https://docs.example.org/wiki/Go_(programming_language)",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlParenCand), urlParenDirectScr); m.Status != InstanceOK {
			t.Fatalf("P0-2 R3: balanced Wikipedia paren URL should bind, got %+v", m)
		}
		urlNoQueryLog := `{"step_index":11,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/a"}}]}` + "\n"
		allowFetchTitleScr := strings.Join([]string{
			"Allow fetching https://docs.example.org/a?",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlNoQueryLog), allowFetchTitleScr); m.Status != InstanceOK {
			t.Fatalf("P0-2 R3: Allow fetching <url>? title line should strip trailing sentence '?', got %+v", m)
		}
		structuredTrailingQScr := strings.Join([]string{
			"URL: https://docs.example.org/a?",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlNoQueryLog), structuredTrailingQScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-2 R3: structured URL: line must NOT strip trailing '?', got %+v", m)
		}
		// URL truncation threshold must count Unicode runes (not UTF-8 bytes):
		// "https://docs.example.org/中文测试?x=1" is 33 runes (41 bytes) < 36 runes,
		// so trailing "..." MUST NOT enter truncated prefix matching for "?x=123".
		urlCJKLog := `{"step_index":11,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/中文测试?x=123"}}]}` + "\n"
		urlCJKShortEllipsisScr := strings.Join([]string{
			"URL: https://docs.example.org/中文测试?x=1...",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlCJKLog), urlCJKShortEllipsisScr); m.Status != InstanceNotFound {
			t.Fatalf("URL truncation threshold must count runes (<36 runes CJK must NOT prefix-match), got %+v", m)
		}
		urlCJKLongLog := `{"step_index":11,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/中文测试路径长?x=12345"}}]}` + "\n"
		urlCJKLongEllipsisScr := strings.Join([]string{
			"URL: https://docs.example.org/中文测试路径长?x=1...",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(urlCJKLongLog), urlCJKLongEllipsisScr); m.Status != InstanceOK {
			t.Fatalf("URL truncation >=36 runes CJK should prefix-match, got %+v", m)
		}

		// P0-3 Round 3 counterexamples: unlabelled mcp__<server>__<tool> structured pairing & no "__" word-boundary split.
		mcpUnlabelledGoodScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  mcp__notion__search_pages",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		mMCPGood, _ := ResolveAgyCallV2([]byte(mcpLog), mcpUnlabelledGoodScr)
		if mMCPGood.Status != InstanceOK {
			t.Fatalf("P0-3 R3: unlabelled mcp__notion__search_pages should bind notion/search_pages, got %+v", mMCPGood)
		}
		mcpStitchedScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  mcp__notion__update_pages",
			"  Source: search_pages",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), mcpStitchedScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-3 R3: mcp__notion__update_pages + Source: search_pages must NOT bind notion/search_pages, got %+v", m)
		}
		if vm, _ := VerifyAgyCallPendingV2([]byte(mcpLog), mMCPGood.CallID, mcpStitchedScr); vm.Status != InstanceNotFound {
			t.Fatalf("P0-3 R3: verify must reject mcp__notion__update_pages + Source: search_pages, got %+v", vm)
		}
		mcpSuffixListScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  mcp__notion__search_pages__list",
			"Allow calling this tool?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(mcpLog), mcpSuffixListScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-3 R3: mcp__notion__search_pages__list must NOT bind notion/search_pages, got %+v", m)
		}
		if vm, _ := VerifyAgyCallPendingV2([]byte(mcpLog), mMCPGood.CallID, mcpSuffixListScr); vm.Status != InstanceNotFound {
			t.Fatalf("P0-3 R3: verify must reject mcp__notion__search_pages__list, got %+v", vm)
		}
		// Standalone tool (wantServer == "") must also refuse conflicting unlabelled composite pairs.
		bareToolLog := `{"step_index":12,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"search_pages","args":{"query":"plan"}}]}` + "\n"
		if m, _ := ResolveAgyCallV2([]byte(bareToolLog), mcpStitchedScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-3 R3: bare tool search_pages must NOT stitch across mcp__notion__update_pages, got %+v", m)
		}
		if m, _ := ResolveAgyCallV2([]byte(bareToolLog), mcpSuffixListScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-3 R3: bare tool search_pages must NOT match mcp__notion__search_pages__list, got %+v", m)
		}

		// Multi-composite token conflicts on a single line (single-space separated) and
		// both-server-and-tool-different tokens MUST fail closed on bind and verify.
		for name, line := range map[string]string{
			"same_line_single_space_conflict": "  notion/search_pages notion/update_pages",
			"same_line_both_diff":             "  notion/search_pages other/other_tool",
			"same_line_mcp_both_diff":         "  mcp__notion__search_pages mcp__other__other_tool",
			"same_line_colon_conflict":        "  notion:search_pages notion:update_pages",
		} {
			scr := strings.Join([]string{
				"────────────────────────────────────────────",
				line,
				"Allow calling this tool?",
				"› 1. Allow once",
				"  2. Deny",
				"Enter confirm · Esc cancel",
			}, "\n")
			if m, _ := ResolveAgyCallV2([]byte(mcpLog), scr); m.Status != InstanceNotFound {
				t.Fatalf("P0-3 multi-composite %s must fail closed on bind, got %+v", name, m)
			}
			if vm, _ := VerifyAgyCallPendingV2([]byte(mcpLog), mMCPGood.CallID, scr); vm.Status != InstanceNotFound {
				t.Fatalf("P0-3 multi-composite %s must fail closed on verify, got %+v", name, vm)
			}
		}
	})

	// P0-4: file_access explicit tool allowlist, mandatory explicit-path verification, and conflicting header rejection.
	t.Run("P0_4_file_access_allowlist_path_enforcement_and_conflict_headers", func(t *testing.T) {
		cmdLog := `{"step_index":5,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo test"}}]}` + "\n"
		for _, hdr := range []string{"Allow access to this file?", "Allow external directory access?"} {
			scr := strings.Join([]string{
				"File: /workspace/unrelated.txt",
				hdr,
				"› 1. Allow once",
				"  2. Deny",
				"Enter confirm · Esc cancel",
			}, "\n")
			if m, _ := ResolveAgyCallV2([]byte(cmdLog), scr); m.Status != InstanceNotFound {
				t.Fatalf("%s must reject run_command, got %+v", hdr, m)
			}
			if vm, _ := VerifyAgyCallPendingV2([]byte(cmdLog), "agy:5:0:Bash:0000000000000000", scr); vm.Status != InstanceNotFound {
				t.Fatalf("%s VerifyAgyCallPendingV2 must reject run_command, got %+v", hdr, vm)
			}
		}

		// Single file tool with mismatched explicit path MUST fail closed even when !strict!
		readLog := `{"step_index":6,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file","args":{"Path":"/workspace/target.go"}}]}` + "\n"
		wrongFileScr := strings.Join([]string{
			"File: /workspace/unrelated.txt",
			"Allow access to this file?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(readLog), wrongFileScr); m.Status != InstanceNotFound {
			t.Fatalf("file_access mismatched explicit path must fail closed, got %+v", m)
		}
		goodFileScr := strings.Replace(wrongFileScr, "/workspace/unrelated.txt", "/workspace/target.go", 1)
		if m, _ := ResolveAgyCallV2([]byte(readLog), goodFileScr); m.Status != InstanceOK {
			t.Fatalf("file_access matching explicit path failed: %+v", m)
		}

		// Directory tool (list_dir / grep_search) with external directory access.
		dirLog := `{"step_index":7,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"list_dir","args":{"DirectoryPath":"/workspace/shared"}}]}` + "\n"
		goodDirScr := strings.Join([]string{
			"Directory: /workspace/shared",
			"Allow external directory access?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(dirLog), goodDirScr); m.Status != InstanceOK {
			t.Fatalf("file_access matching external directory failed: %+v", m)
		}
		wrongDirScr := strings.Replace(goodDirScr, "/workspace/shared", "/workspace/other", 1)
		if m, _ := ResolveAgyCallV2([]byte(dirLog), wrongDirScr); m.Status != InstanceNotFound {
			t.Fatalf("file_access mismatched external directory must fail closed, got %+v", m)
		}

		// Conflicting top-level approval headers in the same active block MUST fail closed!
		urlLog := `{"step_index":8,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_url_content","args":{"Url":"https://docs.example.org/a"}}]}` + "\n"
		conflictScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"Run this command?",
			"  https://docs.example.org/a",
			"Allow access to this URL?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(cmdLog), conflictScr); m.Status != InstanceNotFound {
			t.Fatalf("conflicting headers must reject Bash, got %+v", m)
		}
		if m, _ := ResolveAgyCallV2([]byte(urlLog), conflictScr); m.Status != InstanceNotFound {
			t.Fatalf("conflicting headers must fail closed for URL too, got %+v", m)
		}

		// P0-4 Round 2 counterexamples: grep_search Query and read_file Cwd MUST NEVER bind file_access!
		grepQueryLog := `{"step_index":9,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"grep_search","args":{"SearchPath":"/work/app","Query":"/work/other"}}]}` + "\n"
		otherDirScr := strings.Join([]string{
			"Directory: /work/other",
			"Allow external directory access?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(grepQueryLog), otherDirScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-4: grep_search Query=/work/other must NOT bind Directory: /work/other, got %+v", m)
		}
		appDirScr := strings.Replace(otherDirScr, "/work/other", "/work/app", 1)
		if m, _ := ResolveAgyCallV2([]byte(grepQueryLog), appDirScr); m.Status != InstanceOK {
			t.Fatalf("P0-4: grep_search SearchPath=/work/app should bind Directory: /work/app, got %+v", m)
		}

		readCwdLog := `{"step_index":10,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file","args":{"Path":"/work/app/a.txt","Cwd":"/work/other"}}]}` + "\n"
		otherFileScr := strings.Join([]string{
			"File: /work/other",
			"Allow access to this file?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n")
		if m, _ := ResolveAgyCallV2([]byte(readCwdLog), otherFileScr); m.Status != InstanceNotFound {
			t.Fatalf("P0-4: read_file Cwd=/work/other must NOT bind File: /work/other, got %+v", m)
		}
		appFileScr := strings.Replace(otherFileScr, "/work/other", "/work/app/a.txt", 1)
		if m, _ := ResolveAgyCallV2([]byte(readCwdLog), appFileScr); m.Status != InstanceOK {
			t.Fatalf("P0-4: read_file Path=/work/app/a.txt should bind File: /work/app/a.txt, got %+v", m)
		}
	})
}

func TestAgyClassFixReal230Narrow47ColDefaultFooterAndRightClippedHints(t *testing.T) {
	// 1. Real .230 47-col WorkspaceTrustModel with default-mode status bar
	//    ("                      Gemini Hydrogen · medium").
	trustScr := strings.Join([]string{
		"Accessing workspace:",
		"",
		"/tmp/agy-dbg-1797844692",
		"",
		"Do you trust the contents of this project?",
		"",
		"Antigravity CLI requires permission to read,",
		"edit, and execute files here.",
		"",
		"> Yes, I trust this folder",
		"  No, exit",
		"",
		"  ↑/↓ Navigate · enter Confirm",
		"                      Gemini Hydrogen · medium",
	}, "\n")
	rdTrust := CheckDialogReady("agy", trustScr)
	if !rdTrust.Ready || rdTrust.Menu == nil {
		t.Fatalf("real .230 WorkspaceTrustModel failed CheckDialogReady: %+v", rdTrust)
	}
	if !IsAgyWorkspaceTrustDialog(rdTrust) {
		t.Fatalf("real .230 WorkspaceTrustModel not recognized by IsAgyWorkspaceTrustDialog: %+v", rdTrust)
	}
	if len(rdTrust.Menu.Options) != 2 || rdTrust.Menu.Selected != 0 {
		t.Fatalf("real .230 WorkspaceTrustModel options=%+v selected=%d", rdTrust.Menu.Options, rdTrust.Menu.Selected)
	}

	// Also verify 2-line wrapped default-mode status bar pair and colon model name.
	trustWrappedStatus := strings.Replace(trustScr, "                      Gemini Hydrogen · medium", "                      Gemini Hydrogen ·\n  medium", 1)
	if rd := CheckDialogReady("agy", trustWrappedStatus); !rd.Ready || !IsAgyWorkspaceTrustDialog(rd) {
		t.Fatalf("2-line wrapped default-mode status pair failed: %+v", rd)
	}
	trustColonModel := strings.Replace(trustScr, "                      Gemini Hydrogen · medium", "                  gemini-api:v1beta · none", 1)
	if rd := CheckDialogReady("agy", trustColonModel); !rd.Ready || !IsAgyWorkspaceTrustDialog(rd) {
		t.Fatalf("colon model name default-mode status failed: %+v", rd)
	}

	// 2. Real .230 47-col command approval (`sleep 25`) with lipgloss right-clipped
	//    key hint ("  ↑/↓ Navigate · tab Amend · ctrl+g edit/expan") and unindented
	//    col-0 option continuations on options 2 and 3.
	cmdScr := strings.Join([]string{
		"Command",
		"──────────────────────────────────────────────",
		"",
		"Requesting permission for:",
		"   sleep 25",
		"",
		"Run this command?",
		"> 1. Yes, run command",
		"  2. Yes, and always allow in this",
		"conversation for commands that start with",
		"'sleep'",
		"  3. Yes, and always allow for commands that",
		"start with 'sleep' (Persist to",
		"settings.json)",
		"  4. No, cancel",
		"",
		"  ↑/↓ Navigate · tab Amend · ctrl+g edit/expan",
		"esc to cancel     ⚑ 1 needs you · alt+[ agents",
	}, "\n")
	rdCmd := CheckDialogReady("agy", cmdScr)
	if !rdCmd.Ready || rdCmd.Menu == nil {
		t.Fatalf("real .230 47-col sleep 25 approval failed CheckDialogReady: %+v", rdCmd)
	}
	metaCmd := ParseAgyDialogMeta(cmdScr)
	if !metaCmd.IsPermission || metaCmd.PermCategory != "command" {
		t.Fatalf("real .230 sleep 25 ParseAgyDialogMeta = %+v, want IsPermission=true PermCategory=command", metaCmd)
	}
	if len(rdCmd.Menu.Options) != 4 || rdCmd.Menu.Selected != 0 {
		t.Fatalf("real .230 sleep 25 options=%d selected=%d (%+v)", len(rdCmd.Menu.Options), rdCmd.Menu.Selected, rdCmd.Menu.Options)
	}
	wantLabels := []string{
		"Yes, run command",
		"Yes, and always allow in this conversation for commands that start with 'sleep'",
		"Yes, and always allow for commands that start with 'sleep' (Persist to settings.json)",
		"No, cancel",
	}
	for i, want := range wantLabels {
		if rdCmd.Menu.Options[i].Label != want {
			t.Fatalf("option[%d].Label = %q, want %q", i, rdCmd.Menu.Options[i].Label, want)
		}
	}

	// Narrower right-clipped variants (including clip directly on trailing '·').
	for _, clipped := range []string{
		"  ↑/↓ Navigate · tab Amend · ctrl+g edit/ex",
		"  ↑/↓ Navigate · tab Amend · ctrl+g",
		"  ↑/↓ Navigate · tab Amend ·",
		"  ↑/↓ Navigate · enter Select · esc Sk",
	} {
		scr := strings.Replace(cmdScr, "  ↑/↓ Navigate · tab Amend · ctrl+g edit/expan", clipped, 1)
		if rd := CheckDialogReady("agy", scr); !rd.Ready || rd.Menu == nil || len(rd.Menu.Options) != 4 {
			t.Fatalf("clipped hint %q failed CheckDialogReady: %+v", clipped, rd)
		}
	}

	// 3. Right-clipped 66-col file-edit Esc-disabled footer.
	fileEditClippedScr := strings.Join([]string{
		"──────────────────────────────────────────────",
		"  Edit: /workspace/demo/main.go",
		"Accept this file edit?",
		"> 1. Yes, accept",
		"  2. No, reject",
		"",
		"  Esc disabled during file edits — press 1 to ",
	}, "\n")
	rdEdit := CheckDialogReady("agy", fileEditClippedScr)
	if !rdEdit.Ready || rdEdit.Menu == nil {
		t.Fatalf("right-clipped file-edit footer failed CheckDialogReady: %+v", rdEdit)
	}
	metaEdit := ParseAgyDialogMeta(fileEditClippedScr)
	if !metaEdit.IsPermission || metaEdit.PermCategory != "file_edit" || !metaEdit.EscDisabled {
		t.Fatalf("right-clipped file-edit ParseAgyDialogMeta = %+v, want IsPermission=true file_edit EscDisabled=true", metaEdit)
	}
}
