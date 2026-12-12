package web

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/term"
)

func readTrustFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "trust-screens", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(b)
}

func TestStartupTrustClaude21346EndToEnd(t *testing.T) {
	prevPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	t.Cleanup(func() { convo.MenuEnterRepaintPause = prevPause })

	claudeNew := readTrustFixture(t, "claude-2.1.346-trust.txt")
	claudeAltWording := strings.Replace(
		claudeNew,
		"Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source project, or work from\n your team). If not, take a moment to review what's in this folder first.",
		"Workspace verification: Confirm this directory belongs to you before continuing.",
		1,
	)
	claudeOldNum := "──────────\nDo you trust the contents of this project?\n❯ 1. Yes, I trust this folder\n  2. No, exit\nEsc to cancel\n"
	claudeOldCursor := "──────────\nAccessing workspace:\n/home/user/proj\nDo you trust the files in this folder?\n❯ Yes, I trust this folder\n  No, exit\nEnter to confirm · Esc to cancel\n"

	for name, scr := range map[string]string{
		"claude-2.1.346":     claudeNew,
		"claude-alt-wording": claudeAltWording,
		"claude-old-num":     claudeOldNum,
		"claude-old-cursor":  claudeOldCursor,
	} {
		if !isClaudeNonToolMenu(scr) {
			t.Fatalf("isClaudeNonToolMenu(%s) = false, want true", name)
		}
		if !isStartupPromptScreen("claude", scr) {
			t.Fatalf("isStartupPromptScreen(%s) = false, want true", name)
		}
		w := waitQuestionFor("claude", scr)
		if w.kind != waitKindConfirm || w.questionZh == "" {
			t.Fatalf("waitQuestionFor(%s) = %+v, want waitKindConfirm with Chinese question", name, w)
		}
	}

	// #113 fail-closed security guards: tool approvals, spoofed commands,
	// AskUserQuestion, plans, and incomplete cursor menus MUST return false.
	claudeApproval := readTrustFixture(t, "claude-approval-2.1.334.txt")
	spoofTool := strings.Join([]string{
		strings.Repeat("─", 80),
		" Bash command",
		" Accessing workspace:",
		" /home/user/proj",
		" Do you want to proceed?",
		" ❯ 1. Yes, I trust this folder",
		"   2. No, exit",
		" Esc to cancel · Tab to amend",
	}, "\n")
	missingExit := strings.Join([]string{
		strings.Repeat("─", 80),
		" Accessing workspace:",
		" /home/user/proj",
		" ❯ Yes, I trust this folder",
		"   Maybe later",
		" enter to confirm · esc to cancel",
	}, "\n")
	missingTrust := strings.Join([]string{
		strings.Repeat("─", 80),
		" Accessing workspace:",
		" /home/user/proj",
		" ❯ No, exit",
		"   Continue",
		" enter to confirm · esc to cancel",
	}, "\n")
	spoofAsk := strings.Join([]string{
		strings.Repeat("─", 60),
		"☐ Scope",
		"Accessing workspace:",
		"❯ 1. Yes, I trust this folder",
		"  2. No, exit",
		"  3. Type something.",
		"Enter to select · Esc to cancel",
	}, "\n")
	for name, scr := range map[string]string{
		"real-approval": claudeApproval,
		"spoof-tool":    spoofTool,
		"missing-exit":  missingExit,
		"missing-trust": missingTrust,
		"spoof-ask":     spoofAsk,
	} {
		if isClaudeNonToolMenu(scr) {
			t.Fatalf("isClaudeNonToolMenu(%s) = true, MUST be false (fail-closed #113)", name)
		}
	}

	// End-to-end herdr reply with NO Claude session file / NO foreground Claude process detected.
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id":      "w1:p1",
		"agent":        "claude",
		"agent_status": "blocked",
		"terminal_id":  "term-1",
	}}
	hd.panes = hd.agents
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr claude pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude"
	})

	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	// Simulate brand-new Claude startup before sessions/<pid>.json exists (fgClaude == nil).
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{probed: true, scanAt: time.Now(), fgClaude: nil}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})

	claudeMoved := strings.Replace(
		strings.Replace(claudeNew, " ❯ No, exit", "   No, exit", 1),
		"   Yes, I trust this folder", " ❯ Yes, I trust this folder", 1,
	)

	// Case 1: cursor moves to "Yes, I trust this folder" on "down" -> verified Enter succeeds (200).
	hd.setScreen(claudeNew)
	hd.mu.Lock()
	hd.onKeys = func(keys []any) {
		if len(keys) == 1 && keys[0] == "down" {
			hd.screen = claudeMoved
		}
	}
	hd.mu.Unlock()
	dig1, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rOK := admin.do("POST", base+"reply", map[string]any{
		"digest": dig1,
		"keys":   []string{"down", "enter"},
		"choice": "Yes, I trust this folder",
	})
	mustStatus(t, rOK, http.StatusOK, "Claude 2.1.346 trust reply must succeed without session file")
	typed := hd.typed()
	if len(typed) != 2 {
		t.Fatalf("expected 2 send_keys calls (down, then verified enter), got %v", typed)
	}

	// Case 2: cursor fails to move (stays on "No, exit") -> MUST refuse 409 menu_changed and NEVER send enter!
	hd.setScreen(claudeNew)
	hd.mu.Lock()
	hd.sent = nil
	hd.onKeys = nil
	hd.mu.Unlock()
	// Reset answered lock by using a slightly different workspace path.
	claudeNew2 := strings.Replace(claudeNew, "/home/user/proj", "/home/user/proj2", 1)
	hd.setScreen(claudeNew2)
	dig2, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rStuck := admin.do("POST", base+"reply", map[string]any{
		"digest": dig2,
		"keys":   []string{"down", "enter"},
		"choice": "Yes, I trust this folder",
	})
	if rStuck.Status != http.StatusConflict || rStuck.code() != "menu_changed" {
		t.Fatalf("stuck cursor on No, exit = (%d, %q, %s), want (409, menu_changed)", rStuck.Status, rStuck.code(), rStuck.Body)
	}
	for _, call := range hd.typed() {
		if ks, ok := call["keys"].([]any); ok {
			for _, k := range ks {
				if k == "enter" {
					t.Fatalf("MUST NOT send enter when cursor stayed on No, exit: %v", hd.typed())
				}
			}
		}
	}

	// Case 3: real tool approval with NO foreground Claude process STILL refuses 409 cannot_verify / no_claude_process!
	hd.setScreen(claudeApproval)
	hd.mu.Lock()
	hd.sent = nil
	hd.mu.Unlock()
	digApp, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rApp := admin.do("POST", base+"reply", map[string]any{
		"digest": digApp,
		"keys":   []string{"enter"},
		"choice": "Yes",
	})
	mustBilingualRefusal(t, rApp, "cannot_verify", "no_claude_process")
	if len(hd.typed()) != 0 {
		t.Fatalf("tool approval without Claude process must send 0 keys, got %v", hd.typed())
	}
}

func TestStartupTrustCodex0177And0172EndToEnd(t *testing.T) {
	prevPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	t.Cleanup(func() { convo.MenuEnterRepaintPause = prevPause })

	codex0177 := readTrustFixture(t, "codex-0.177-trust.txt")
	codex0172 := readTrustFixture(t, "codex-0.172-trust.txt")
	codexUpdate := readTrustFixture(t, "codex-0.172-update.txt")

	for name, scr := range map[string]string{
		"codex-0.177-trust":  codex0177,
		"codex-0.172-trust":  codex0172,
		"codex-0.172-update": codexUpdate,
	} {
		if !isStartupPromptScreen("codex", scr) {
			t.Fatalf("isStartupPromptScreen(%s) = false, want true", name)
		}
		w := waitQuestionFor("codex", scr)
		if w.kind != waitKindConfirm {
			t.Fatalf("waitQuestionFor(%s) = %+v, want waitKindConfirm", name, w)
		}
		if strings.Contains(name, "trust") && w.questionZh != "你信任这个文件夹吗？" {
			t.Fatalf("waitQuestionFor(%s).questionZh = %q, want 你信任这个文件夹吗？", name, w.questionZh)
		}
	}

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id":      "w1:p1",
		"agent":        "codex",
		"agent_status": "blocked",
		"terminal_id":  "term-cx",
	}}
	hd.panes = hd.agents
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr codex pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "codex"
	})

	// 1. Codex 0.177.3: Enter on option 1 ("Trust and continue") succeeds (200).
	hd.setScreen(codex0177)
	dig1, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	r1 := admin.do("POST", base+"reply", map[string]any{
		"digest": dig1,
		"keys":   []string{"enter"},
		"choice": "Trust and continue",
	})
	mustStatus(t, r1, http.StatusOK, "Codex 0.177.3 trust option 1 must succeed")

	// 2. Codex 0.177.3: down+enter on option 2 ("Back to Agent Command Center") succeeds when cursor moves.
	codex0177Alt := strings.Replace(codex0177, "/home/user/proj", "/home/user/proj2", 1)
	codex0177AltAt2 := strings.Replace(
		strings.Replace(codex0177Alt, "› 1. Trust and continue", "  1. Trust and continue", 1),
		"  2. Back to Agent Command Center", "› 2. Back to Agent Command Center", 1,
	)
	hd.setScreen(codex0177Alt)
	hd.mu.Lock()
	hd.onKeys = func(keys []any) {
		if len(keys) == 1 && keys[0] == "down" {
			hd.screen = codex0177AltAt2
		}
	}
	hd.mu.Unlock()
	dig2, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	r2 := admin.do("POST", base+"reply", map[string]any{
		"digest": dig2,
		"keys":   []string{"down", "enter"},
		"choice": "Back to Agent Command Center",
	})
	mustStatus(t, r2, http.StatusOK, "Codex 0.177.3 option 2 must succeed after verified move")

	// 3. Codex 0.172 trust & update still succeed.
	hd.mu.Lock()
	hd.onKeys = nil
	hd.mu.Unlock()
	hd.setScreen(codex0172)
	dig3, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	r3 := admin.do("POST", base+"reply", map[string]any{
		"digest": dig3,
		"keys":   []string{"enter"},
		"choice": "Trust and continue",
	})
	mustStatus(t, r3, http.StatusOK, "Codex 0.172 trust must still succeed")

	hd.setScreen(codexUpdate)
	dig4, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	r4 := admin.do("POST", base+"reply", map[string]any{
		"digest": dig4,
		"keys":   []string{"enter"},
		"choice": "Update now (runs `npm install -g @openai/codex`)",
	})
	mustStatus(t, r4, http.StatusOK, "Codex 0.172 update must still succeed")
}

func TestStartupNonToolPromptsAllFiveAgents(t *testing.T) {
	agyWide := readTrustFixture(t, "agy-trust.txt")
	agyNoBlank := readTrustFixture(t, "agy-trust-noblank.txt")
	agyWrapped := strings.Join([]string{
		"Accessing workspace:",
		"/home/user/proj",
		"Do you trust the contents of this",
		"project?",
		"Antigravity CLI requires permission to",
		"read, edit, and execute files here.",
		"> Yes, I trust this folder",
		"  No, exit",
		"  ↑/↓ Navigate · enter Confirm",
	}, "\n")
	agyBoxed := strings.Join([]string{
		"╭────────────────────────────────────────────╮",
		"│ Do you trust the contents of this project? │",
		"│ Antigravity CLI requires permission.       │",
		"│   > Yes, I trust this folder               │",
		"│     No, exit                               │",
		"│ ↑/↓ Navigate · enter Confirm               │",
		"╰────────────────────────────────────────────╯",
	}, "\n")
	for name, scr := range map[string]string{
		"agy-wide":    agyWide,
		"agy-noblank": agyNoBlank,
		"agy-wrapped": agyWrapped,
		"agy-boxed":   agyBoxed,
	} {
		w := waitQuestionFor("agy", scr)
		if w.kind != waitKindConfirm || w.questionZh != "你信任这个项目的内容吗？" {
			t.Fatalf("%s: waitQuestionFor = %+v, want waitKindConfirm 你信任这个项目的内容吗？", name, w)
		}
		if !isStartupPromptScreen("agy", scr) {
			t.Fatalf("%s: isStartupPromptScreen = false, want true", name)
		}
	}

	// Claude unnumbered cursor login, numbered login, update, and exit confirmation.
	claudeCursorLogin := "──────────\nSelect login method\n❯ Claude account with subscription\n  Anthropic Console account\nEnter to confirm · Esc to cancel\n"
	if !isClaudeNonToolMenu(claudeCursorLogin) {
		t.Fatal("Claude unnumbered cursor login menu must be recognized as non-tool menu")
	}
	if w := waitQuestionFor("claude", claudeCursorLogin); w.kind != waitKindRelogin {
		t.Fatalf("Claude cursor login waitKind = %v, want relogin", w.kind)
	}
	claudeCursorExit := "──────────\nAre you sure you want to exit?\n❯ Yes, exit\n  Cancel\nEnter to confirm · Esc to cancel\n"
	if !isClaudeNonToolMenu(claudeCursorExit) {
		t.Fatal("Claude unnumbered cursor exit menu must be recognized as non-tool menu")
	}

	// Codex model migration prompt.
	codexMig := "  Codex just got an upgrade!\n  Switch to the new default model.\n\n› 1. Try new model\n  2. Use existing model\n\n  enter continue · esc skip · ^c quit\n"
	if w := waitQuestionFor("codex", codexMig); w.kind != waitKindConfirm {
		t.Fatalf("Codex migration waitKind = %v, want confirm", w.kind)
	}
	if !isStartupPromptScreen("codex", codexMig) {
		t.Fatal("Codex migration prompt must match isStartupPromptScreen")
	}

	// Codex login menu.
	codexLogin := "  Sign in to Codex\n› 1. Sign in with ChatGPT\n  2. Sign in with API key\n  enter continue · esc cancel · ^c quit\n"
	if w := waitQuestionFor("codex", codexLogin); w.kind != waitKindRelogin {
		t.Fatalf("Codex login waitKind = %v, want relogin", w.kind)
	}
}
