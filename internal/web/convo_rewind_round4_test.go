package web

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
)

// TestClaudeRewindRound4DiffLineDotfilesAndPaths verifies Round 4 Item 2:
// Dotfiles (.gitignore, .env, .github/workflows/ci.yml), paths, and filenames
// with spaces are recognized as diff sub-lines rather than user messages, while
// ordinary messages like "restore foo" or "-flag +2", set off by blank lines as
// Claude Code draws them, are preserved as messages.
func TestClaudeRewindRound4DiffLineDotfilesAndPaths(t *testing.T) {
	for _, diffLine := range []string{
		".gitignore +2 -1",
		".env +1",
		".github/workflows/ci.yml +5 -2",
		"/etc/hosts +1 -1",
		"src/main.go +10 -3",
		"fish and chips.txt +2 -1",
		"my dir/sub dir/file_1.go +1,200 -45",
		"Makefile +1",
		"Dockerfile +2 -1",
		"LICENSE -3",
	} {
		t.Run("diff_"+diffLine, func(t *testing.T) {
			scr := strings.Join([]string{
				ccOverline,
				"  Rewind",
				"",
				"  Restore the code and/or conversation to the point before…",
				"",
				"  ❯ update config",
				"    " + diffLine,
				"",
				"    (current)",
				"",
				"  ↑/↓ to navigate · enter to continue · esc to cancel",
			}, "\n")
			pk, ok := parseRewindPicker(scr)
			if !ok {
				t.Fatalf("parseRewindPicker failed for %q", diffLine)
			}
			steps, globalIdx := pk.position()
			if len(pk.items) != 1 || steps != 1 || globalIdx != 0 {
				t.Fatalf("diffLine %q was counted as message: items=%q steps=%d globalIdx=%d", diffLine, pk.items, steps, globalIdx)
			}
		})
	}
	for _, msgLine := range []string{
		"restore foo",
		"-flag +2",
		"count +2 -1",
	} {
		t.Run("msg_"+msgLine, func(t *testing.T) {
			scr := strings.Join([]string{
				ccOverline,
				"  Rewind",
				"",
				"  Restore the code and/or conversation to the point before…",
				"",
				"  ❯ first message",
				"    No code changes",
				"",
				"    " + msgLine,
				"    No code changes",
				"",
				"    (current)",
				"",
				"  ↑/↓ to navigate · enter to continue · esc to cancel",
			}, "\n")
			pk, ok := parseRewindPicker(scr)
			if !ok {
				t.Fatalf("parseRewindPicker failed for %q", msgLine)
			}
			if len(pk.items) != 2 {
				t.Fatalf("user message %q was falsely eaten as diff line: items=%q", msgLine, pk.items)
			}
		})
	}
}

// TestClaudeRewindRound4LastMessageDown1MoreDisambiguation verifies Round 4 Item 3:
// When the last user message (Steps=1, NextDisplay="") has a truncated prefix
// colliding with an earlier scrolled-off message, and the real picker shows
// "↓ 1 more" (representing only "(current)"), disambiguation MUST succeed.
// "↓ 2 more" when NextDisplay=="" MUST still be rejected.
func TestClaudeRewindRound4LastMessageDown1MoreDisambiguation(t *testing.T) {
	const shared = "Investigate the intermittent timeout in service "
	earlier := shared + "alpha under heavy concurrency"
	lastMsg := shared + "beta under heavy concurrency"
	trunc := "Investigate the intermittent timeout in s…"

	var entries []convo.Entry
	for i := 1; i <= 23; i++ {
		text := fmt.Sprintf("turn-%02d", i)
		if i == 2 {
			text = earlier
		} else if i == 23 {
			text = lastMsg
		}
		entries = append(entries,
			convo.Entry{ID: fmt.Sprintf("u%02d", i), Role: convo.RoleUser, Parts: []convo.Part{{Kind: convo.KindText, Text: text}}},
			convo.Entry{ID: fmt.Sprintf("a%02d", i), Role: convo.RoleAssistant, Parts: []convo.Part{{Kind: convo.KindText, Text: fmt.Sprintf("reply-%02d", i)}}},
		)
	}
	plan, perr := buildClaudeRewindPlan(entries, "u23", lastMsg)
	if perr != nil {
		t.Fatalf("buildClaudeRewindPlan: %v", perr)
	}
	if plan.Steps != 1 || plan.TargetIndex != 22 || plan.NextDisplay != "" {
		t.Fatalf("unexpected plan: %+v", plan)
	}

	scrDown1 := strings.Join([]string{
		ccOverline,
		"  Rewind",
		"",
		"  Restore the code and/or conversation to",
		"  the point before…",
		"",
		"    ↑ 19 more",
		"    turn-20",
		"    ⚠ No code restore",
		"",
		"    turn-21",
		"    ⚠ No code restore",
		"",
		"    turn-22",
		"    ⚠ No code restore",
		"",
		"  ❯ " + trunc,
		"    ⚠ No code restore",
		"",
		"    ↓ 1 more",
		"",
		"  enter to continue · esc to cancel",
	}, "\n")
	pk, ok := parseRewindPicker(scrDown1)
	if !ok {
		t.Fatal("parseRewindPicker(scrDown1) failed")
	}
	matched, isAmb, posOK := verifyPickerTarget(pk, plan, plan.displayTexts())
	if !matched || isAmb || !posOK {
		t.Fatalf("last message with '↓ 1 more' was falsely rejected: matched=%v amb=%v posOK=%v", matched, isAmb, posOK)
	}

	// "↓ 2 more" means another message lies below -> MUST reject for NextDisplay == "".
	scrDown2 := strings.Replace(scrDown1, "↓ 1 more", "↓ 2 more", 1)
	pk2, ok := parseRewindPicker(scrDown2)
	if !ok {
		t.Fatal("parseRewindPicker(scrDown2) failed")
	}
	if matched2, _, _ := verifyPickerTarget(pk2, plan, plan.displayTexts()); matched2 {
		t.Fatalf("last message with '↓ 2 more' must be rejected")
	}
}

// TestClaudeRewindRound4SymlinkBothMtimesChecked verifies Round 4 Item 4:
// For a symlinked image, BOTH the symlink's own mtime AND the dereferenced
// target file's mtime must be <= msgTime + slack; if either is newer (target
// overwritten OR symlink repointed to an older unrelated file), reject it.
func TestClaudeRewindRound4SymlinkBothMtimesChecked(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found")
	}
	dir := t.TempDir()
	msgTime := time.Now().UTC().Truncate(time.Second).Add(-5 * time.Minute)
	oldTime := msgTime.Add(-30 * time.Second)
	newTime := msgTime.Add(2 * time.Minute) // > msgTime + 10s slack

	// 1) Symlink old, target overwritten later -> REJECT.
	targetNew := filepath.Join(dir, "target-new.png")
	if err := os.WriteFile(targetNew, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkTargetNew := filepath.Join(dir, "link-target-new.png")
	if err := os.Symlink(targetNew, linkTargetNew); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("touch", "-h", "-d", "@"+fmt.Sprint(oldTime.Unix()), linkTargetNew).Run(); err != nil {
		t.Skipf("touch -h unavailable: %v", err)
	}
	if err := os.Chtimes(targetNew, newTime, newTime); err != nil {
		t.Fatal(err)
	}

	// 2) Symlink repointed later (newTime) to an older existing file B (oldTime) -> REJECT!
	targetOldB := filepath.Join(dir, "old-b.png")
	if err := os.WriteFile(targetOldB, []byte("old-b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(targetOldB, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	linkRepointed := filepath.Join(dir, "link-repointed.png")
	if err := os.Symlink(targetOldB, linkRepointed); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("touch", "-h", "-d", "@"+fmt.Sprint(newTime.Unix()), linkRepointed).Run(); err != nil {
		t.Skipf("touch -h unavailable: %v", err)
	}

	// 3) Both symlink and target untouched (both oldTime <= msgTime) -> ACCEPT!
	targetStable := filepath.Join(dir, "stable.png")
	if err := os.WriteFile(targetStable, []byte("stable"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(targetStable, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	linkStable := filepath.Join(dir, "link-stable.png")
	if err := os.Symlink(targetStable, linkStable); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("touch", "-h", "-d", "@"+fmt.Sprint(oldTime.Unix()), linkStable).Run(); err != nil {
		t.Skipf("touch -h unavailable: %v", err)
	}

	paths := []string{linkTargetNew, linkRepointed, linkStable}
	out, err := exec.Command(shPath, "-c", claudeRewindCheckImagesSh(paths)).CombinedOutput()
	if err != nil {
		t.Fatalf("claudeRewindCheckImagesSh failed: %v (%s)", err, string(out))
	}
	got := parseRewindCheckImagesOut(out, paths, msgTime)
	if len(got) != 1 || got[0] != linkStable {
		t.Fatalf("parseRewindCheckImagesOut = %q, want [%q] (out=%q)", got, linkStable, string(out))
	}

	// 4) BSD stat fallback on symlink checks both `stat -L -f %m` (target) and `stat -f %m` (link).
	fakeBin := t.TempDir()
	fakeStat := filepath.Join(fakeBin, "stat")
	bsdScript := "#!/bin/sh\n" +
		"if [ \"$1\" = '-L' ] && [ \"$2\" = '-f' ] && [ \"$3\" = '%m' ]; then printf '%s\\n' '" + fmt.Sprint(oldTime.Unix()) + "'; exit 0; fi\n" +
		"if [ \"$1\" = '-f' ] && [ \"$2\" = '%m' ]; then printf '%s\\n' '" + fmt.Sprint(newTime.Unix()) + "'; exit 0; fi\n" +
		"exit 1\n"
	if err := os.WriteFile(fakeStat, []byte(bsdScript), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(shPath, "-c", claudeRewindCheckImagesSh([]string{linkStable}))
	cmd.Env = []string{"PATH=" + fakeBin + ":" + os.Getenv("PATH")}
	bsdOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("BSD stat fallback failed: %v (%s)", err, string(bsdOut))
	}
	if gotBSD := parseRewindCheckImagesOut(bsdOut, []string{linkStable}, msgTime); len(gotBSD) != 0 {
		t.Fatalf("BSD symlink with newer link mtime must be rejected, got=%q out=%q", gotBSD, string(bsdOut))
	}
}

// TestClaudeRewindRound4PickerAnchorResize verifies Round 4 Item 6:
// Real wide (c347-01-pick.txt) and narrow (narrow-01-pick.txt) captures of the
// exact same selected message have identical (selected, steps, globalIdx,
// prevItem, nextItem) despite different moreAbove and selIdx, so sameAnchor
// MUST return true across terminal resize and false when moving to step 2.
func TestClaudeRewindRound4PickerAnchorResize(t *testing.T) {
	wideRaw, err := os.ReadFile(filepath.Join("testdata", "claude-rewind", "kinds", "c347-01-pick.txt"))
	if err != nil {
		t.Fatal(err)
	}
	narrowRaw, err := os.ReadFile(filepath.Join("testdata", "claude-rewind", "narrow", "narrow-01-pick.txt"))
	if err != nil {
		t.Fatal(err)
	}
	step2Raw, err := os.ReadFile(filepath.Join("testdata", "claude-rewind", "kinds", "c347-02-pick.txt"))
	if err != nil {
		t.Fatal(err)
	}
	widePk, ok := parseRewindPicker(string(wideRaw))
	if !ok {
		t.Fatal("parseRewindPicker(c347-01-pick.txt) failed")
	}
	narrowPk, ok := parseRewindPicker(string(narrowRaw))
	if !ok {
		t.Fatal("parseRewindPicker(narrow-01-pick.txt) failed")
	}
	step2Pk, ok := parseRewindPicker(string(step2Raw))
	if !ok {
		t.Fatal("parseRewindPicker(c347-02-pick.txt) failed")
	}
	if widePk.moreAbove == narrowPk.moreAbove || widePk.selIdx == narrowPk.selIdx {
		t.Fatalf("expected different viewport offsets: wide=(%d,%d) narrow=(%d,%d)",
			widePk.moreAbove, widePk.selIdx, narrowPk.moreAbove, narrowPk.selIdx)
	}
	anchor := makePickerAnchor(widePk)
	if !narrowPk.sameAnchor(anchor) {
		t.Fatalf("sameAnchor rejected same item after terminal resize: wide=%+v narrow=%+v", anchor, makePickerAnchor(narrowPk))
	}
	if step2Pk.sameAnchor(anchor) {
		t.Fatalf("sameAnchor falsely accepted different step 2 item")
	}
}

// TestInputClearMatrixCodexAndClaude verifies Round 4 Items 1 & 7:
// Matrix: {single_para, multi_para, with_image, literal_token, soft_wrapped, trailing_newline}
//
//	× {unedited, edit_first, edit_later, delete_para, add_para, folded_pasted}
//	× {known_footer, no_footer, custom_status}
//	× {new_frontend, old_frontend}
//
// Asserts ONLY "unedited && fully verifiable" sends Ctrl+C for both Codex and Claude.
func TestInputClearMatrixCodexAndClaude(t *testing.T) {
	type shapeCase struct {
		name       string
		rawAt      string
		wantImages int // attached images (Codex at_images; for Claude, raw already contains [Image #N])
		claudeRaw  string
		// Screen input lines (without leading "› " / "  " or "❯ ") for each mutation.
		screens map[string][]string
	}
	shapes := []shapeCase{
		{
			name:      "single_para",
			rawAt:     "检查日志并修复",
			claudeRaw: "检查日志并修复",
			screens: map[string][]string{
				"unedited":      {"检查日志并修复"},
				"edit_first":    {"检查日志"},
				"edit_later":    {"检查日志并修复 额外"},
				"delete_para":   {"检查"},
				"add_para":      {"检查日志并修复", "", "新增段落"},
				"folded_pasted": {"[Pasted text #1 +5 lines]"},
			},
		},
		{
			name:      "multi_para",
			rawAt:     "检查日志\n\n日志里有错误",
			claudeRaw: "检查日志\n\n日志里有错误",
			screens: map[string][]string{
				"unedited":      {"检查日志", "", "日志里有错误"},
				"edit_first":    {"检查", "", "日志里有错误"},
				"edit_later":    {"检查日志", "", "日志里没错误"},
				"delete_para":   {"检查日志"},
				"add_para":      {"检查日志", "", "日志里有错误", "", "补充一段"},
				"folded_pasted": {"[Pasted text #1 +3 lines]"},
			},
		},
		{
			name:       "with_image",
			rawAt:      "说明图片内容",
			wantImages: 1,
			claudeRaw:  "[Image #12] 说明图片内容",
			screens: map[string][]string{
				"unedited":      {"[Image #1] 说明图片内容"},
				"edit_first":    {"[Image #1] 说明"},
				"edit_later":    {"[Image #1] 说明图片内容 改了"},
				"delete_para":   {"[Image #1]"},
				"add_para":      {"[Image #1] 说明图片内容", "", "额外段落"},
				"folded_pasted": {"[Image #1] [Pasted text #1 +4 lines]"},
			},
		},
		{
			name:      "literal_token",
			rawAt:     "检查 [Image #1]\n\n不要提交",
			claudeRaw: "检查 [Image #1]\n\n不要提交",
			screens: map[string][]string{
				"unedited":      {"检查 [Image #1]", "", "不要提交"},
				"edit_first":    {"检查", "", "不要提交"},
				"edit_later":    {"检查 [Image #1]", "", "提交"},
				"delete_para":   {"检查 [Image #1]"},
				"add_para":      {"检查 [Image #1]", "", "不要提交", "", "附加"},
				"folded_pasted": {"[Pasted text #1 +3 lines]"},
			},
		},
		{
			name:      "soft_wrapped",
			rawAt:     "alpha beta gamma delta epsilon zeta",
			claudeRaw: "alpha beta gamma delta epsilon zeta",
			screens: map[string][]string{
				"unedited":      {"alpha beta gamma", "delta epsilon zeta"},
				"edit_first":    {"alpha beta", "delta epsilon zeta"},
				"edit_later":    {"alpha beta gamma", "delta epsilon"},
				"delete_para":   {"alpha beta gamma"},
				"add_para":      {"alpha beta gamma", "delta epsilon zeta", "", "extra"},
				"folded_pasted": {"[Pasted text #1 +2 lines]"},
			},
		},
		{
			name:      "trailing_newline",
			rawAt:     "第一段内容\n\n第二段内容\n",
			claudeRaw: "第一段内容\n\n第二段内容\n",
			screens: map[string][]string{
				"unedited":      {"第一段内容", "", "第二段内容"},
				"edit_first":    {"第一段", "", "第二段内容"},
				"edit_later":    {"第一段内容", "", "第二段改了"},
				"delete_para":   {"第一段内容"},
				"add_para":      {"第一段内容", "", "第二段内容", "", "第三段"},
				"folded_pasted": {"[Pasted text #1 +3 lines]"},
			},
		},
	}

	type footerKind struct {
		name      string
		idleFoot  string
		draftFoot string
	}
	footers := []footerKind{
		{
			name:      "known_footer",
			idleFoot:  "  GPT-6.1-Sol high · ~/proj\n  ? for shortcuts",
			draftFoot: "  GPT-6.1-Sol high · ~/proj",
		},
		{
			name:      "no_footer",
			idleFoot:  "  ? for shortcuts",
			draftFoot: "",
		},
		{
			name:      "custom_status",
			idleFoot:  "  01a1dea3-0000-7000-8000-000000000000\n  ? for shortcuts",
			draftFoot: "  01a1dea3-0000-7000-8000-000000000000",
		},
	}

	mutations := []string{"unedited", "edit_first", "edit_later", "delete_para", "add_para", "folded_pasted"}

	buildCodexScreen := func(lines []string, foot string) string {
		var b strings.Builder
		for i, l := range lines {
			if i == 0 {
				b.WriteString("› " + l + "\n")
			} else if l == "" {
				b.WriteString("\n")
			} else {
				b.WriteString("  " + l + "\n")
			}
		}
		if foot != "" {
			b.WriteString("\n" + foot + "\n")
		}
		return b.String()
	}

	// --- 1) Codex matrix ---
	for _, sh := range shapes {
		for _, mut := range mutations {
			for _, ft := range footers {
				for _, newFE := range []bool{true, false} {
					feName := "old_fe"
					if newFE {
						feName = "new_fe"
					}
					t.Run(fmt.Sprintf("codex/%s/%s/%s/%s", sh.name, mut, ft.name, feName), func(t *testing.T) {
						idleScr := "› Ask Codex to do anything\n\n" + ft.idleFoot + "\n"
						status := codexRestStatus(idleScr)
						scr := buildCodexScreen(sh.screens[mut], ft.draftFoot)

						wantClear := mut == "unedited" && (newFE || sh.wantImages == 0)
						gotClear := codexInputExactForClear(scr, sh.rawAt, sh.wantImages, newFE, status)
						if gotClear != wantClear {
							t.Fatalf("codexInputExactForClear=%v, want %v\nraw=%q\nscr=%q\nstatus=%q",
								gotClear, wantClear, sh.rawAt, scr, status)
						}
					})
				}
			}
		}
	}

	// Codex end-to-end verification:
	// - Old frontend pure-text unedited -> clears (rewound=true, cleared=true, sends ctrl+c)
	// - Old frontend image-bearing (`› [Image #1]\n\n  说明`) -> lands without clearing (rewound=true, cleared=false, NO ctrl+c)
	// - New frontend edited multi-para (`› 检查\n\n  日志里有错误`) -> NO ctrl+c!
	t.Run("codex_e2e_old_fe_pure_text_clears", func(t *testing.T) {
		fp := &fakeCodexRewindPane{
			screens: []string{
				"› Ask Codex to do anything\n\n  ? for shortcuts\n",
				"› Ask Codex to do anything\n\n  esc again to edit previous message\n",
				"  Browsing transcript\n",
				"› 继续\n",
				"› Ask Codex to do anything\n\n  ? for shortcuts\n",
			},
		}
		rewound, cleared := codexRewind(context.Background(), fp, 1, "继续", 0, false, true)
		if !rewound || !cleared {
			t.Fatalf("old_fe pure text: rewound=%v cleared=%v, want true,true (keys=%v)", rewound, cleared, fp.sentKeys)
		}
	})
	t.Run("codex_e2e_old_fe_image_blankline_lands_without_clear", func(t *testing.T) {
		fp := &fakeCodexRewindPane{
			screens: []string{
				"› Ask Codex to do anything\n\n  ? for shortcuts\n",
				"› Ask Codex to do anything\n\n  esc again to edit previous message\n",
				"  Browsing transcript\n",
				"› [Image #1]\n\n  说明\n",
			},
		}
		rewound, cleared := codexRewind(context.Background(), fp, 1, "说明", 0, false, true)
		if !rewound || cleared {
			t.Fatalf("old_fe image blank-line: rewound=%v cleared=%v, want true,false (keys=%v)", rewound, cleared, fp.sentKeys)
		}
		for _, k := range fp.sentKeys {
			if k == "ctrl+c" {
				t.Fatalf("old_fe image message must not send ctrl+c")
			}
		}
	})
	t.Run("codex_e2e_edited_first_para_no_ctrlc", func(t *testing.T) {
		fp := &fakeCodexRewindPane{
			screens: []string{
				"› Ask Codex to do anything\n\n  ? for shortcuts\n",
				"› Ask Codex to do anything\n\n  esc again to edit previous message\n",
				"  Browsing transcript\n",
				"› 检查\n\n  日志里有错误\n",
			},
		}
		rctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, cleared := codexRewind(rctx, fp, 1, "检查日志\n\n日志里有错误", 0, true, true)
		if cleared {
			t.Fatalf("edited first paragraph must not clear")
		}
		for _, k := range fp.sentKeys {
			if k == "ctrl+c" {
				t.Fatalf("edited first paragraph must NOT send ctrl+c")
			}
		}
	})

	// --- 2) Claude matrix: exact same {shapes} × {mutations} ---
	buildClaudeBox := func(lines []string) string {
		var b strings.Builder
		b.WriteString("──────────────────────────────────────────────\n")
		for i, l := range lines {
			if i == 0 {
				b.WriteString("❯ " + l + "\n")
			} else if l == "" {
				b.WriteString("\n")
			} else {
				b.WriteString("  " + l + "\n")
			}
		}
		b.WriteString("──────────────────────────────────────────────\n")
		return b.String()
	}

	for _, sh := range shapes {
		for _, mut := range mutations {
			t.Run(fmt.Sprintf("claude/%s/%s", sh.name, mut), func(t *testing.T) {
				scr := buildClaudeBox(sh.screens[mut])
				_, box, hasBox := screenAboveAndBox(scr)
				if !hasBox {
					t.Fatalf("screenAboveAndBox found no box for %q", scr)
				}
				wantClear := mut == "unedited"
				gotClear := matchInputRefill(box, sh.claudeRaw)
				if gotClear != wantClear {
					t.Fatalf("Claude matchInputRefill=%v, want %v\nraw=%q\nbox=%q",
						gotClear, wantClear, sh.claudeRaw, box)
				}
			})
		}
	}
}
