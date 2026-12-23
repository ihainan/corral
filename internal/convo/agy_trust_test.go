package convo

import (
	"strings"
	"testing"
)

func TestParseAgyWorkspaceTrust(t *testing.T) {
	t.Run("standard_80col_selected_0", func(t *testing.T) {
		scr := strings.Join([]string{
			"Accessing workspace: /home/ihainan/shared/Projects/AI/corral",
			"",
			"Do you trust the contents of this project?",
			"",
			"  > Yes, I trust this folder",
			"    No, exit",
			"",
			"↑/↓ Navigate · enter Confirm",
		}, "\n")
		info, ok := ParseAgyWorkspaceTrust(scr)
		if !ok {
			t.Fatal("expected ParseAgyWorkspaceTrust to succeed")
		}
		if info.WorkspacePath != "/home/ihainan/shared/Projects/AI/corral" {
			t.Fatalf("WorkspacePath = %q", info.WorkspacePath)
		}
		if info.SelectedIndex != 0 {
			t.Fatalf("SelectedIndex = %d, want 0", info.SelectedIndex)
		}
		if len(info.Digest) != 16 {
			t.Fatalf("Digest len = %d (%q), want 16", len(info.Digest), info.Digest)
		}

		// Cursor moved to 1 must produce the SAME Digest (path + options bound) and SelectedIndex == 1.
		scr1 := strings.Replace(scr, "  > Yes, I trust this folder\n    No, exit", "    Yes, I trust this folder\n  > No, exit", 1)
		info1, ok1 := ParseAgyWorkspaceTrust(scr1)
		if !ok1 {
			t.Fatal("expected ParseAgyWorkspaceTrust(sel=1) to succeed")
		}
		if info1.SelectedIndex != 1 {
			t.Fatalf("SelectedIndex = %d, want 1", info1.SelectedIndex)
		}
		if info1.Digest != info.Digest {
			t.Fatalf("Digest changed when cursor moved: %q vs %q", info1.Digest, info.Digest)
		}
	})

	t.Run("narrow_48col_wrapped_path_and_header", func(t *testing.T) {
		scr := strings.Join([]string{
			strings.Repeat("─", 48),
			"Accessing workspace: /home/ihainan/shared/Projec",
			"ts/AI/very-long-workspace-name",
			"",
			"Do you trust the contents of this proj",
			"ect?",
			"  > Yes, I trust",
			"    this folder",
			"    No, exit",
			"↑/↓ Navigate · enter Confirm",
		}, "\n")
		info, ok := ParseAgyWorkspaceTrust(scr)
		if !ok {
			t.Fatal("expected wrapped narrow trust screen to parse")
		}
		if info.WorkspacePath != "/home/ihainan/shared/Projects/AI/very-long-workspace-name" {
			t.Fatalf("WorkspacePath = %q", info.WorkspacePath)
		}
		if info.SelectedIndex != 0 {
			t.Fatalf("SelectedIndex = %d, want 0", info.SelectedIndex)
		}
	})

	t.Run("path_below_question_and_numbered_variant", func(t *testing.T) {
		scr := strings.Join([]string{
			strings.Repeat("─", 36),
			"Do you trust the files in this",
			"folder?",
			"  /workspace/demo",
			"› 1. Yes, trust this folder",
			"  2. No, exit",
			"Enter confirm · Esc cancel",
		}, "\n")
		info, ok := ParseAgyWorkspaceTrust(scr)
		if !ok {
			t.Fatal("expected path-below-question trust screen to parse")
		}
		if info.WorkspacePath != "/workspace/demo" {
			t.Fatalf("WorkspacePath = %q", info.WorkspacePath)
		}
		if info.SelectedIndex != 0 {
			t.Fatalf("SelectedIndex = %d, want 0", info.SelectedIndex)
		}
	})

	t.Run("fail_closed_cases", func(t *testing.T) {
		badCases := []struct {
			name string
			scr  string
		}{
			{
				name: "missing_path",
				scr:  "Do you trust the contents of this project?\n  > Yes, I trust this folder\n    No, exit\n↑/↓ Navigate · enter Confirm\n",
			},
			{
				name: "elided_path",
				scr:  "Accessing workspace: /home/ihainan/…/corral\nDo you trust the contents of this project?\n  > Yes, I trust this folder\n    No, exit\n↑/↓ Navigate · enter Confirm\n",
			},
			{
				name: "missing_no_exit_option",
				scr:  "Accessing workspace: /workspace/demo\nDo you trust the contents of this project?\n  > Yes, I trust this folder\n↑/↓ Navigate · enter Confirm\n",
			},
			{
				name: "missing_footer",
				scr:  "Accessing workspace: /workspace/demo\nDo you trust the contents of this project?\n  > Yes, I trust this folder\n    No, exit\n",
			},
			{
				name: "no_cursor",
				scr:  "Accessing workspace: /workspace/demo\nDo you trust the contents of this project?\n    Yes, I trust this folder\n    No, exit\n↑/↓ Navigate · enter Confirm\n",
			},
			{
				name: "subagent_approval_card_below",
				scr:  "Accessing workspace: /workspace/demo\nDo you trust the contents of this project?\n  > Yes, I trust this folder\n    No, exit\n↑/↓ navigate · 1-3 select · enter confirm · esc deny\n",
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				if info, ok := ParseAgyWorkspaceTrust(tc.scr); ok {
					t.Fatalf("expected fail-closed for %s, got %+v", tc.name, info)
				}
			})
		}
	})
}
