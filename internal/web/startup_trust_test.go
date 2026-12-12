package web

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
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
	claudeLegacyYesProceed := strings.Join([]string{
		strings.Repeat("─", 60),
		" Do you trust the files in this folder?",
		"",
		" /home/user/proj",
		"",
		" Claude Code may read files in this folder. Reading untrusted files may lead Claude Code to behave in unexpected ways.",
		"",
		" With your permission Claude Code may execute files in this folder. Executing untrusted code is unsafe.",
		"",
		" ❯ 1. Yes, proceed",
		"   2. No, exit",
		"",
		" Enter to confirm · Esc to exit",
	}, "\n")

	for name, scr := range map[string]string{
		"claude-2.1.346":          claudeNew,
		"claude-alt-wording":      claudeAltWording,
		"claude-old-num":          claudeOldNum,
		"claude-old-cursor":       claudeOldCursor,
		"claude-legacy-yes-procd": claudeLegacyYesProceed,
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
	workspaceWithoutTrustQ := strings.Join([]string{
		strings.Repeat("─", 80),
		" Accessing workspace:",
		" /home/user/proj",
		" ❯ 1. Yes, proceed",
		"   2. No, exit",
		" enter to confirm · esc to cancel",
	}, "\n")
	for name, scr := range map[string]string{
		"real-approval":          claudeApproval,
		"spoof-tool":             spoofTool,
		"missing-exit":           missingExit,
		"missing-trust":          missingTrust,
		"workspace-no-trust-opt": workspaceWithoutTrustQ,
		"spoof-ask":              spoofAsk,
	} {
		if isClaudeNonToolMenu(scr) {
			t.Fatalf("isClaudeNonToolMenu(%s) = true, MUST be false (fail-closed #113)", name)
		}
	}

	// End-to-end herdr reply with foreground Claude process verified by /proc
	// identity (NO sessions/<pid>.json file yet) vs spoofed cat/less/shell pane.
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

	var probeMode atomic.Int32
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	// probeMode:
	//   0 = brand-new foreground Claude WITHOUT sessions/<pid>.json (fgClaude == nil, fgClaudeNoSess != nil)
	//   1 = spoofed foreground program (cat/less/shell): NO foreground Claude process (both nil)
	//   2 = non-/proc host (macOS/BSD): probe.noProc == true
	//   3 = foreground Claude present on 1st probe, exits before final Enter re-check
	var probeCalls atomic.Int32
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		n := probeCalls.Add(1)
		switch probeMode.Load() {
		case 1:
			return herdrClaudeProbeResult{probed: true, scanAt: time.Now(), bootID: "11111111-1111-4111-8111-111111111111"}, true
		case 2:
			return herdrClaudeProbeResult{probed: true, noProc: true, scanAt: time.Now()}, true
		case 3:
			if n == 1 {
				return herdrClaudeProbeResult{
					probed:         true,
					scanAt:         time.Now(),
					bootID:         "11111111-1111-4111-8111-111111111111",
					fgClaudeNoSess: &convoProc{pid: 2407724, start: 99001, fg: true, agent: "claude", herdrPane: pane, herdrSocket: sock},
				}, true
			}
			return herdrClaudeProbeResult{probed: true, scanAt: time.Now(), bootID: "11111111-1111-4111-8111-111111111111"}, true
		default:
			return herdrClaudeProbeResult{
				probed:         true,
				scanAt:         time.Now(),
				bootID:         "11111111-1111-4111-8111-111111111111",
				fgClaudeNoSess: &convoProc{pid: 2407724, start: 99001, fg: true, agent: "claude", herdrPane: pane, herdrSocket: sock},
			}, true
		}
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

	// Case 0 (Review2 P1): foreground program is cat/less/shell showing a spoofed
	// Claude trust screen -> MUST refuse 409 cannot_verify / no_claude_process and send 0 keys!
	probeMode.Store(1)
	hd.setScreen(claudeNew)
	digSpoof, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rSpoof := admin.do("POST", base+"reply", map[string]any{
		"digest": digSpoof,
		"keys":   []string{"down", "enter"},
		"choice": "Yes, I trust this folder",
	})
	mustBilingualRefusal(t, rSpoof, "cannot_verify", "no_claude_process")
	if len(hd.typed()) != 0 {
		t.Fatalf("spoofed trust screen under cat/less/shell must send 0 keys, got %v", hd.typed())
	}

	// Case 0b (Review2 P1, non-/proc host fail-closed): macOS/BSD without pane.process_info
	// or with cat/zsh in foreground -> MUST refuse; with claude in pane.process_info -> succeeds.
	probeMode.Store(2)
	rNoProcNoInfo := admin.do("POST", base+"reply", map[string]any{
		"digest": digSpoof,
		"keys":   []string{"down", "enter"},
		"choice": "Yes, I trust this folder",
	})
	mustBilingualRefusal(t, rNoProcNoInfo, "cannot_verify", "no_claude_process")
	hd.mu.Lock()
	hd.procInfo = map[string]herdr.PaneProcessInfoResult{
		"w1:p1": {
			PaneID: "w1:p1",
			ForegroundProcesses: []herdr.ProcessEntry{
				{PID: 5501, Name: "cat", Argv: []string{"cat", "claude-trust.txt"}},
			},
		},
	}
	hd.mu.Unlock()
	rNoProcCat := admin.do("POST", base+"reply", map[string]any{
		"digest": digSpoof,
		"keys":   []string{"down", "enter"},
		"choice": "Yes, I trust this folder",
	})
	mustBilingualRefusal(t, rNoProcCat, "cannot_verify", "no_claude_process")
	if len(hd.typed()) != 0 {
		t.Fatalf("non-/proc host with cat in foreground must send 0 keys, got %v", hd.typed())
	}
	hd.mu.Lock()
	hd.procInfo = map[string]herdr.PaneProcessInfoResult{
		"w1:p1": {
			PaneID: "w1:p1",
			ForegroundProcesses: []herdr.ProcessEntry{
				{PID: 5502, Name: "claude", Argv: []string{"claude"}},
			},
		},
	}
	hd.onKeys = func(keys []any) {
		if len(keys) == 1 && keys[0] == "down" {
			hd.screen = claudeMoved
		}
	}
	hd.mu.Unlock()
	claudeNoProc := strings.Replace(claudeNew, "/home/user/proj", "/home/user/proj-mac", 1)
	claudeNoProcMoved := strings.Replace(claudeMoved, "/home/user/proj", "/home/user/proj-mac", 1)
	hd.setScreen(claudeNoProc)
	hd.mu.Lock()
	hd.onKeys = func(keys []any) {
		if len(keys) == 1 && keys[0] == "down" {
			hd.screen = claudeNoProcMoved
		}
	}
	hd.mu.Unlock()
	digMac, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rNoProcOK := admin.do("POST", base+"reply", map[string]any{
		"digest": digMac,
		"keys":   []string{"down", "enter"},
		"choice": "Yes, I trust this folder",
	})
	mustStatus(t, rNoProcOK, http.StatusOK, "non-/proc host with verified foreground claude via pane.process_info must succeed")

	// Case 1: Linux /proc foreground Claude WITHOUT session file, cursor moves to
	// "Yes, I trust this folder" on "down" -> verified Enter succeeds (200).
	probeMode.Store(0)
	hd.mu.Lock()
	hd.sent = nil
	hd.procInfo = nil
	hd.onKeys = func(keys []any) {
		if len(keys) == 1 && keys[0] == "down" {
			hd.screen = claudeMoved
		}
	}
	hd.mu.Unlock()
	hd.setScreen(claudeNew)
	dig1, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rOK := admin.do("POST", base+"reply", map[string]any{
		"digest": dig1,
		"keys":   []string{"down", "enter"},
		"choice": "Yes, I trust this folder",
	})
	mustStatus(t, rOK, http.StatusOK, "Claude 2.1.346 trust reply must succeed with foreground Claude process and no session file")
	typed := hd.typed()
	if len(typed) != 2 {
		t.Fatalf("expected 2 send_keys calls (down, then verified enter), got %v", typed)
	}

	// Case 1b (Review2 P1): foreground Claude exits between Down and Enter ->
	// final re-verification MUST refuse and NEVER send Enter!
	probeMode.Store(3)
	probeCalls.Store(0)
	claudeExitRace := strings.Replace(claudeNew, "/home/user/proj", "/home/user/proj-exit", 1)
	claudeExitRaceMoved := strings.Replace(claudeMoved, "/home/user/proj", "/home/user/proj-exit", 1)
	hd.setScreen(claudeExitRace)
	hd.mu.Lock()
	hd.sent = nil
	hd.onKeys = func(keys []any) {
		if len(keys) == 1 && keys[0] == "down" {
			hd.screen = claudeExitRaceMoved
		}
	}
	hd.mu.Unlock()
	digExitRace, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rExitRace := admin.do("POST", base+"reply", map[string]any{
		"digest": digExitRace,
		"keys":   []string{"down", "enter"},
		"choice": "Yes, I trust this folder",
	})
	mustBilingualRefusal(t, rExitRace, "cannot_verify", "instance_changed")
	for _, call := range hd.typed() {
		if ks, ok := call["keys"].([]any); ok {
			for _, k := range ks {
				if k == "enter" {
					t.Fatalf("MUST NOT send enter when foreground Claude exited before final check: %v", hd.typed())
				}
			}
		}
	}

	// Case 1c (Review2 P2 #5): Legacy Claude trust prompt ("Do you trust the files
	// in this folder?" + "1. Yes, proceed" / "2. No, exit") succeeds at startup.
	probeMode.Store(0)
	hd.mu.Lock()
	hd.sent = nil
	hd.onKeys = nil
	hd.mu.Unlock()
	hd.setScreen(claudeLegacyYesProceed)
	digLegacy, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rLegacy := admin.do("POST", base+"reply", map[string]any{
		"digest": digLegacy,
		"keys":   []string{"enter"},
		"choice": "Yes, proceed",
	})
	mustStatus(t, rLegacy, http.StatusOK, "legacy Claude trust prompt with Yes, proceed must succeed at startup")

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

	// Case 3: real tool approval STILL refuses 409 cannot_verify / no_claude_process
	// even when fgClaudeNoSess is present (tool approvals still require sessions/<pid>.json + pending tool_use)!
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
		t.Fatalf("tool approval without sessionful Claude process must send 0 keys, got %v", hd.typed())
	}
}

func TestClaudeForegroundProcessIdentityVerification(t *testing.T) {
	// Verify strict process identity matching for /proc (Linux) and pane.process_info (macOS/BSD).
	cliCases := []struct {
		name string
		comm string
		exe  string
		argv string
		want bool
	}{
		{"native binary", "claude", "/usr/local/bin/claude", "claude\x01", true},
		{"native symlink to versions", "claude", "/home/user/.local/share/claude/versions/2.1.346", "/home/user/.local/bin/claude\x01", true},
		{"versioned native binary", "2.1.346", "/home/user/.local/share/claude/versions/2.1.346", "claude\x01", true},
		{"versioned native binary deleted", "2.1.346", "/home/user/.local/share/claude/versions/2.1.346 (deleted)", "/home/user/.local/share/claude/versions/2.1.346\x01", true},
		{"versioned native with claude comm", "claude", "/home/user/.local/share/claude/versions/2.1.346", "claude\x01", true},
		{"npm claude comm with /usr/bin/node", "claude", "/usr/bin/node", "claude\x01", true},
		{"npm claude comm with nvm node 22", "claude", "/home/user/.nvm/versions/node/v22.14.0/bin/node", "claude\x01", true},
		{"npm claude comm with nvm node 24", "claude", "/home/user/.nvm/versions/node/v24.22.0/bin/node", "claude\x01", true},
		{"npm node claude-code", "node", "/usr/bin/node", "node\x01/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js\x01", true},
		{"bun claude wrapper", "bun", "/home/user/.bun/bin/bun", "bun\x01/home/user/.local/bin/claude\x01", true},
		{"sh wrapper named claude", "claude", "/bin/sh", "sh\x01/usr/local/bin/claude\x01", true},
		{"custom dir versioned binary rejected", "2.1.346", "/opt/custom/2.1.346", "/opt/custom/2.1.346\x01", false},
		{"node 24 MainThread rejected", "MainThread", "/home/user/.nvm/versions/node/v24.22.0/bin/node", "node\x01/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js\x01", false},
		{"node claude-code/client.js prefix spoof rejected", "node", "/usr/bin/node", "node\x01/tmp/claude-code/client.js\x01", false},
		{"non-claude comm with claude exe rejected", "other", "/usr/local/bin/claude", "other\x01", false},
		{"cat spoofing trust screen", "cat", "/usr/bin/cat", "cat\x01claude-trust.txt\x01", false},
		{"less spoofing trust screen", "less", "/usr/bin/less", "less\x01claude-trust.txt\x01", false},
		{"bash shell", "bash", "/bin/bash", "bash\x01", false},
		{"bash -c cat claude", "bash", "/bin/bash", "bash\x01-c\x01cat claude-trust.txt\x01", false},
		{"bash running claude script rejected", "bash", "/bin/bash", "bash\x01/usr/local/bin/claude\x01", false},
		{"exec -a claude cat", "cat", "/usr/bin/cat", "claude\x01trust.txt\x01", false},
		{"node -e mentioning claude", "node", "/usr/bin/node", "node\x01-e\x01/* claude */ console.log('trust')\x01", false},
		{"node arbitrary script with claude arg", "node", "/usr/bin/node", "node\x01/tmp/spoof.js\x01claude\x01", false},
		{"empty exe fails closed", "claude", "", "claude\x01", false},
	}
	for _, tc := range cliCases {
		if got := isClaudeCLIProcess(tc.comm, tc.exe, tc.argv); got != tc.want {
			t.Fatalf("isClaudeCLIProcess(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	entryCases := []struct {
		name  string
		entry herdr.ProcessEntry
		want  bool
	}{
		{"claude native", herdr.ProcessEntry{PID: 100, Name: "claude", Argv: []string{"claude"}}, true},
		{"claude versioned", herdr.ProcessEntry{PID: 101, Name: "2.1.346", Argv: []string{"/Users/user/.local/share/claude/versions/2.1.346"}}, true},
		{"claude versioned via symlink", herdr.ProcessEntry{PID: 101, Name: "2.1.346", Argv: []string{"/Users/user/.local/bin/claude"}}, true},
		{"npm claude comm with node argv0", herdr.ProcessEntry{PID: 102, Name: "claude", Argv: []string{"/usr/bin/node"}}, true},
		{"node claude-code", herdr.ProcessEntry{PID: 102, Name: "node", Argv: []string{"node", "/opt/homebrew/lib/node_modules/@anthropic-ai/claude-code/cli.js"}}, true},
		{"bun claude wrapper", herdr.ProcessEntry{PID: 102, Name: "bun", Argv: []string{"bun", "/Users/user/.local/bin/claude"}}, true},
		{"empty name with claude argv0", herdr.ProcessEntry{PID: 102, Name: "", Argv: []string{"/opt/homebrew/bin/claude"}}, true},
		{"claude without argv rejected", herdr.ProcessEntry{PID: 103, Name: "claude"}, false},
		{"claude with empty argv0 rejected", herdr.ProcessEntry{PID: 103, Name: "claude", Argv: []string{""}}, false},
		{"custom dir versioned rejected", herdr.ProcessEntry{PID: 103, Name: "2.1.346", Argv: []string{"/opt/custom/2.1.346"}}, false},
		{"bash wrapper rejected", herdr.ProcessEntry{PID: 103, Name: "bash", Argv: []string{"bash", "/usr/local/bin/claude"}}, false},
		{"exec -a claude cat rejected", herdr.ProcessEntry{PID: 103, Name: "cat", Argv: []string{"claude", "trust.txt"}}, false},
		{"node claude-code/client.js rejected", herdr.ProcessEntry{PID: 103, Name: "node", Argv: []string{"node", "/tmp/claude-code/client.js"}}, false},
		{"MainThread rejected", herdr.ProcessEntry{PID: 103, Name: "MainThread", Argv: []string{"node", "/opt/homebrew/lib/node_modules/@anthropic-ai/claude-code/cli.js"}}, false},
		{"cat trust file", herdr.ProcessEntry{PID: 103, Name: "cat", Argv: []string{"cat", "claude-trust.txt"}}, false},
		{"less trust file", herdr.ProcessEntry{PID: 104, Name: "less", Argv: []string{"less", "claude-trust.txt"}}, false},
		{"zsh shell", herdr.ProcessEntry{PID: 105, Name: "zsh", Argv: []string{"-zsh"}}, false},
		{"node -e claude", herdr.ProcessEntry{PID: 106, Name: "node", Argv: []string{"node", "-e", "/* claude */"}}, false},
		{"zero pid rejected", herdr.ProcessEntry{PID: 0, Name: "claude", Argv: []string{"claude"}}, false},
	}
	for _, tc := range entryCases {
		if got := isClaudeProcessEntry(tc.entry); got != tc.want {
			t.Fatalf("isClaudeProcessEntry(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Verify parseHerdrClaudeProbe parses fgclaude records and rejects spoofed records.
	rawProbe := "CORRAL_REPLY_PROBE=1\x00" +
		"bootid=11111111-1111-4111-8111-111111111111\x00" +
		"btime=1700000000\x00hz=100\x00" +
		"fgclaude\npid=2407724\nstart=99001\ncomm=claude\nexe=/home/user/.local/share/claude/versions/2.1.346\nargv=claude\x01\nanc=500:bash,100:herdr,\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=/tmp/herdr.sock\x00" +
		"fgclaude\npid=2407799\nstart=99005\ncomm=cat\nexe=/usr/bin/cat\nargv=cat\x01trust.txt\x01\nanc=500:bash,100:herdr,\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=/tmp/herdr.sock\x00"
	parsed := parseHerdrClaudeProbe([]byte(rawProbe), "/tmp/herdr.sock", "w1:p1", "", time.Now())
	if !parsed.probed || parsed.fgClaude != nil {
		t.Fatalf("expected probed=true, fgClaude=nil; got %+v", parsed)
	}
	if parsed.fgClaudeNoSess == nil || parsed.fgClaudeNoSess.pid != 2407724 || parsed.fgClaudeNoSess.start != 99001 {
		t.Fatalf("expected fgClaudeNoSess pid=2407724, got %+v", parsed.fgClaudeNoSess)
	}

	// Verify unknown-agent pane (agent == "") with spoofed cat showing trust screen also refuses!
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id":      "w1:p1",
		"agent":        "",
		"agent_status": "blocked",
		"terminal_id":  "term-unk",
	}}
	hd.panes = hd.agents
	base, _ := herdrReplyEnv(t, h, admin, hd)
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{probed: true, scanAt: time.Now()}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})
	hd.setScreen(readTrustFixture(t, "claude-2.1.346-trust.txt"))
	dig, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rUnk := admin.do("POST", base+"reply", map[string]any{
		"digest": dig,
		"keys":   []string{"down", "enter"},
		"choice": "Yes, I trust this folder",
	})
	mustBilingualRefusal(t, rUnk, "cannot_verify", "no_claude_process")
	if len(hd.typed()) != 0 {
		t.Fatalf("unknown-agent pane with cat displaying trust prompt must send 0 keys, got %v", hd.typed())
	}

	// Verify herdrReplyClaudeProbeCommand executes cleanly under POSIX sh.
	if sh, err := exec.LookPath("sh"); err == nil {
		out, err := exec.Command(sh, "-c", herdrReplyClaudeProbeCommand("/tmp/no-such-herdr.sock", "w1:p1", "", 4096)).CombinedOutput()
		if err != nil {
			t.Fatalf("herdrReplyClaudeProbeCommand failed under sh: %v (%s)", err, out)
		}
		if !strings.Contains(string(out), "CORRAL_REPLY_PROBE=1\x00") {
			t.Fatalf("herdrReplyClaudeProbeCommand missing sentinel: %q", out)
		}
	}
}

func TestClaudeForegroundProbeShellAndGoAlignment(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh available")
	}

	const (
		sock = "/tmp/herdr-probe-test.sock"
		pane = "w1:p1"
	)
	paneEnv := []byte("HERDR_PANE_ID=" + pane + "\x00HERDR_SOCKET_PATH=" + sock + "\x00")

	statLine := func(pid int, comm string, ppid, pgrp, tpgid int, start int64) string {
		return fmt.Sprintf("%d (%s) S %d %d %d 0 %d 0 0 0 0 0 0 0 0 0 0 0 0 0 %d 0 0\n",
			pid, comm, ppid, pgrp, pgrp, tpgid, start)
	}

	addFakeProc := func(t *testing.T, procDir string, pid int, comm string, ppid, pgrp, tpgid int, start int64, exeTarget string, cmdline, env []byte) {
		t.Helper()
		dir := filepath.Join(procDir, fmt.Sprintf("%d", pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644); err != nil {
			t.Fatalf("write comm: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(statLine(pid, comm, ppid, pgrp, tpgid, start)), 0o644); err != nil {
			t.Fatalf("write stat: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), cmdline, 0o644); err != nil {
			t.Fatalf("write cmdline: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "environ"), env, 0o644); err != nil {
			t.Fatalf("write environ: %v", err)
		}
		if exeTarget != "" {
			if err := os.Symlink(exeTarget, filepath.Join(dir, "exe")); err != nil {
				t.Fatalf("symlink exe: %v", err)
			}
		}
	}

	runFixture := func(t *testing.T, setup func(procDir string)) herdrClaudeProbeResult {
		t.Helper()
		root := t.TempDir()
		home := filepath.Join(root, "home")
		procDir := filepath.Join(root, "proc")
		if err := os.MkdirAll(filepath.Join(procDir, "self"), 0o755); err != nil {
			t.Fatalf("mkdir proc/self: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(procDir, "sys", "kernel", "random"), 0o755); err != nil {
			t.Fatalf("mkdir proc/sys: %v", err)
		}
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatalf("mkdir home: %v", err)
		}
		if err := os.WriteFile(filepath.Join(procDir, "self", "stat"), []byte(statLine(10, "sh", 1, 10, 10, 100)), 0o644); err != nil {
			t.Fatalf("write self/stat: %v", err)
		}
		if err := os.WriteFile(filepath.Join(procDir, "stat"), []byte("btime 1700000000\n"), 0o644); err != nil {
			t.Fatalf("write proc/stat: %v", err)
		}
		if err := os.WriteFile(filepath.Join(procDir, "sys", "kernel", "random", "boot_id"), []byte("11111111-1111-4111-8111-111111111111\n"), 0o644); err != nil {
			t.Fatalf("write boot_id: %v", err)
		}
		setup(procDir)
		rawCmd := herdrReplyClaudeProbeCommand(sock, pane, "", 4096)
		cmdStr := strings.ReplaceAll(rawCmd, "/proc/", procDir+"/")
		cmd := exec.Command(sh, "-c", cmdStr)
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("probe sh failed: %v (%q)", err, out)
		}
		res := parseHerdrClaudeProbe(out, sock, pane, "", time.Now())
		if !res.probed {
			t.Fatalf("probe output missing sentinel: %q", out)
		}
		return res
	}

	cases := []struct {
		name      string
		comm      string
		exe       string
		cmdline   []byte
		wantMatch bool
		wantOther string
	}{
		{
			name:      "npm claude with /usr/bin/node",
			comm:      "claude",
			exe:       "/usr/bin/node",
			cmdline:   []byte("claude\x00"),
			wantMatch: true,
		},
		{
			name:      "npm claude with nvm node 24",
			comm:      "claude",
			exe:       "/home/user/.nvm/versions/node/v24.22.0/bin/node",
			cmdline:   []byte("claude\x00"),
			wantMatch: true,
		},
		{
			name:      "native symlink to claude versions",
			comm:      "claude",
			exe:       "/home/user/.local/share/claude/versions/2.1.346",
			cmdline:   []byte("/home/user/.local/bin/claude\x00"),
			wantMatch: true,
		},
		{
			name:      "native direct versioned binary",
			comm:      "2.1.346",
			exe:       "/home/user/.local/share/claude/versions/2.1.346",
			cmdline:   []byte("/home/user/.local/share/claude/versions/2.1.346\x00"),
			wantMatch: true,
		},
		{
			name:      "custom dir versioned binary rejected",
			comm:      "2.1.346",
			exe:       "/opt/custom/2.1.346",
			cmdline:   []byte("/opt/custom/2.1.346\x00"),
			wantMatch: false,
		},
		{
			name:      "node 24 MainThread rejected",
			comm:      "MainThread",
			exe:       "/home/user/.nvm/versions/node/v24.22.0/bin/node",
			cmdline:   []byte("node\x00/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js\x00"),
			wantMatch: false,
		},
		{
			name:      "cat spoofing trust screen rejected",
			comm:      "cat",
			exe:       "/usr/bin/cat",
			cmdline:   []byte("cat\x00claude-trust.txt\x00"),
			wantMatch: false,
		},
		{
			name:      "less spoofing trust screen rejected",
			comm:      "less",
			exe:       "/usr/bin/less",
			cmdline:   []byte("less\x00claude-trust.txt\x00"),
			wantMatch: false,
		},
		{
			name:      "bash shell spoofing trust screen rejected",
			comm:      "bash",
			exe:       "/bin/bash",
			cmdline:   []byte("bash\x00-c\x00cat claude-trust.txt\x00"),
			wantMatch: false,
		},
		{
			name:      "codex foreground under herdr launched by outer claude",
			comm:      "codex",
			exe:       "/usr/local/bin/codex",
			cmdline:   []byte("codex\x00"),
			wantMatch: false,
			wantOther: "codex",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runFixture(t, func(procDir string) {
				// Outer claude outside herdr -> herdr -> bash -> foreground proc.
				addFakeProc(t, procDir, 50, "claude", 1, 50, 50, 1000, "/usr/local/bin/claude", []byte("claude\x00"), nil)
				addFakeProc(t, procDir, 100, "herdr", 50, 100, 100, 2000, "/usr/local/bin/herdr", []byte("herdr\x00"), nil)
				addFakeProc(t, procDir, 200, "bash", 100, 200, 300, 3000, "/bin/bash", []byte("bash\x00"), paneEnv)
				addFakeProc(t, procDir, 300, tc.comm, 200, 300, 300, 4000, tc.exe, tc.cmdline, paneEnv)
			})
			gotMatch := res.fgClaudeNoSess != nil && res.fgClaudeNoSess.pid == 300
			if gotMatch != tc.wantMatch {
				t.Fatalf("fgClaudeNoSess matched=%v (%+v), want %v", gotMatch, res.fgClaudeNoSess, tc.wantMatch)
			}
			if tc.wantOther != "" && res.otherFGAgent != tc.wantOther {
				t.Fatalf("otherFGAgent = %q, want %q", res.otherFGAgent, tc.wantOther)
			}
		})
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
