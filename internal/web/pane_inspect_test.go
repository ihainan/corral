package web

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/askhook"
	"github.com/ihainan/corral/internal/herdr"
)

func TestWorktreeBranchOK(t *testing.T) {
	for _, good := range []string{"", "feat/my-task", "fix_123", "v1.2.3", "user/branch-01"} {
		if !worktreeBranchOK(good) {
			t.Errorf("worktreeBranchOK(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"-flag", "../escape", "a..b", "a//b", "a/", "foo.lock", "bad space", "semi;colon"} {
		if worktreeBranchOK(bad) {
			t.Errorf("worktreeBranchOK(%q) = true, want false", bad)
		}
	}
}

func TestParseHerdrExplain(t *testing.T) {
	raw := json.RawMessage(`{
		"agent": "claude",
		"full_lifecycle_hook_authority": true,
		"screen_detection_skipped": false,
		"evaluated_rules": [
			{"id": "osc_title_working", "matched": true, "state": "working", "region": "osc_title"},
			{"id": "idle_prompt", "matched": false, "state": "idle", "region": "bottom"},
			{"id": "live_turn_working", "matched": true, "state": "working", "region": "bottom_non_empty_lines(12)"}
		]
	}`)
	got := parseHerdrExplain(raw)
	if got == nil || got.Agent != "claude" || got.Authority != "hook" || len(got.MatchedRules) != 2 {
		t.Fatalf("unexpected explain: %+v", got)
	}
	if got.MatchedRules[0].ID != "osc_title_working" || got.MatchedRules[1].ID != "live_turn_working" {
		t.Fatalf("unexpected rules: %+v", got.MatchedRules)
	}
}

func TestParseTmuxPaneInspect(t *testing.T) {
	raw := []byte("pane\t%3|1234|/dev/pts/4|go|1\nproc\t1234 zsh -zsh\nproc\t5678 go go test ./...\n")
	got := parseTmuxPaneInspect(raw)
	if got.Mode != "tmux" || got.Pane != "%3" || got.ShellPID != 1234 || !got.Zoomed {
		t.Fatalf("unexpected tmux inspect header: %+v", got)
	}
	if len(got.Processes) != 2 || got.Processes[1].PID != 5678 || got.Processes[1].Cmdline != "go test ./..." {
		t.Fatalf("unexpected tmux inspect procs: %+v", got.Processes)
	}
}

func TestPaneInspectRedactsLaunchTokens(t *testing.T) {
	tok := "AQIC_SECRET_LAUNCH_TOKEN_0123456789abcdefXYZ"
	permCmd := permissionHookCommand("/home/u/.local/lib/corral/corrald", "/tmp/c.sock", tok)
	settingsJSON := askhook.InlineSettings(false, permCmd, permissionHookTimeoutSec)

	// 1. Tmux pane-inspect redacts --launch, --launch=, and token inside --settings JSON.
	tmuxOut := []byte(
		"pane\t%3|1234|/dev/pts/4|claude|0\n" +
			"proc\t2001 corrald /home/u/.local/lib/corral/corrald hook permission-request --socket /tmp/c.sock --launch " + tok + "\n" +
			"proc\t2002 corrald /home/u/.local/lib/corral/corrald hook permission-request --launch=" + tok + " --timeout 60\n" +
			"proc\t2003 claude claude --settings " + settingsJSON + "\n" +
			"proc\t2004 sh sh -c 'claude --settings '\\''{\"hooks\":{\"PermissionRequest\":[{\"hooks\":[{\"command\":\"/bin/corrald hook permission-request --launch '\\''" + tok + "'\\''\"}]}]}}'\\'''\n" +
			"proc\t2005 app app --launch-mode prod\n",
	)
	gotTmux := parseTmuxPaneInspect(tmuxOut)
	if len(gotTmux.Processes) != 5 {
		t.Fatalf("expected 5 procs, got %d", len(gotTmux.Processes))
	}
	for _, p := range gotTmux.Processes {
		if strings.Contains(p.Cmdline, tok) || strings.Contains(p.Cmdline, "SECRET_LAUNCH_TOKEN") {
			t.Fatalf("tmux pane-inspect leaked launch token in pid %d: %q", p.PID, p.Cmdline)
		}
	}
	if !strings.Contains(gotTmux.Processes[0].Cmdline, "--launch …") {
		t.Fatalf("expected --launch … in proc 2001, got %q", gotTmux.Processes[0].Cmdline)
	}
	if !strings.Contains(gotTmux.Processes[1].Cmdline, "--launch=… --timeout 60") {
		t.Fatalf("expected --launch=… in proc 2002, got %q", gotTmux.Processes[1].Cmdline)
	}
	if !strings.Contains(gotTmux.Processes[2].Cmdline, "--launch '…'") {
		t.Fatalf("expected redacted token inside --settings JSON in proc 2003, got %q", gotTmux.Processes[2].Cmdline)
	}
	if !strings.Contains(gotTmux.Processes[3].Cmdline, "…") {
		t.Fatalf("expected redacted token in nested-quoted proc 2004, got %q", gotTmux.Processes[3].Cmdline)
	}
	if gotTmux.Processes[4].Cmdline != "app --launch-mode prod" {
		t.Fatalf("unrelated --launch-mode flag was altered: %q", gotTmux.Processes[4].Cmdline)
	}

	// 2. Herdr pane-inspect redacts both Cmdline and Argv forms (including when >240 chars).
	herdrProcs := formatHerdrInspectProcs([]herdr.ProcessEntry{
		{PID: 3001, Name: "corrald", Argv: []string{"/bin/corrald", "hook", "permission-request", "--socket", "/tmp/c.sock", "--launch", tok}},
		{PID: 3002, Name: "claude", Cmdline: "claude --settings " + settingsJSON},
		{PID: 3003, Name: "claude", Argv: []string{"claude", "--settings", `{"launch_token":"` + tok + `"}`}},
	})
	if len(herdrProcs) != 3 {
		t.Fatalf("expected 3 herdr procs, got %d", len(herdrProcs))
	}
	for _, p := range herdrProcs {
		if strings.Contains(p.Cmdline, tok) || strings.Contains(p.Cmdline, "SECRET_LAUNCH_TOKEN") {
			t.Fatalf("herdr pane-inspect leaked launch token in pid %d: %q", p.PID, p.Cmdline)
		}
		if !strings.Contains(p.Cmdline, "…") {
			t.Fatalf("expected ellipsis redaction in herdr pid %d: %q", p.PID, p.Cmdline)
		}
	}

	// 3. Background command title and maskSecrets also redact launch tokens.
	if title := cmdTitle("corrald hook permission-request --launch " + tok); strings.Contains(title, "SECRET_LAUNCH_TOKEN") || !strings.Contains(title, "…") {
		t.Fatalf("cmdTitle leaked token: %q", title)
	}
	if masked := maskSecrets("exited: --launch '" + tok + "'"); strings.Contains(masked, "SECRET_LAUNCH_TOKEN") {
		t.Fatalf("maskSecrets leaked token: %q", masked)
	}

	// 4. All Go flag.FlagSet spellings (-launch, -launch=, --launch, --launch=, quoted flag/value,
	// leading-dash tokens) are redacted while unrelated flags/words are left untouched.
	dashTok := "-SECRET_DASH_TOKEN_0123456789"
	redactedCases := []struct {
		name string
		in   string
		want string
	}{
		{"single-dash space", "corrald hook permission-request -launch " + tok + " --timeout 60", "corrald hook permission-request -launch … --timeout 60"},
		{"single-dash equals", "corrald hook permission-request -launch=" + tok + " --timeout 60", "corrald hook permission-request -launch=… --timeout 60"},
		{"single-dash at start", "-launch " + tok, "-launch …"},
		{"single-dash equals at start", "-launch=" + tok, "-launch=…"},
		{"single-dash quoted value", "corrald -launch '" + tok + "'", "corrald -launch '…'"},
		{"single-dash equals quoted value", `corrald -launch="` + tok + `"`, `corrald -launch="…"`},
		{"quoted single-dash flag and value", `corrald "-launch" "` + tok + `"`, `corrald "-launch" "…"`},
		{"quoted double-dash flag and value", `corrald '--launch' '` + tok + `'`, `corrald '--launch' '…'`},
		{"quoted single-dash equals", `corrald '-launch=` + tok + `'`, `corrald '-launch=…'`},
		{"single-dash leading-dash token", "corrald -launch " + dashTok, "corrald -launch …"},
		{"single-dash nested shell quotes", `sh -c 'corrald -launch '\''` + tok + `'\'''`, `sh -c 'corrald -launch '\''…'\'''`},
	}
	for _, tc := range redactedCases {
		got := redactPermLaunchTokens(tc.in)
		if strings.Contains(got, "SECRET_") {
			t.Errorf("%s leaked token: %q", tc.name, got)
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	// Herdr Argv with single-dash -launch / -launch= spellings.
	herdrSingleDash := formatHerdrInspectProcs([]herdr.ProcessEntry{
		{PID: 4001, Name: "corrald", Argv: []string{"/bin/corrald", "hook", "permission-request", "-socket", "/tmp/c.sock", "-launch", tok}},
		{PID: 4002, Name: "corrald", Argv: []string{"/bin/corrald", "hook", "permission-request", "-launch=" + tok}},
	})
	for _, p := range herdrSingleDash {
		if strings.Contains(p.Cmdline, "SECRET_LAUNCH_TOKEN") || !strings.Contains(p.Cmdline, "…") {
			t.Fatalf("herdr single-dash inspect leaked or missed redaction in pid %d: %q", p.PID, p.Cmdline)
		}
	}
	// Unrelated words and flags containing "-launch" must remain unchanged.
	for _, unchanged := range []string{
		"app --launch-mode prod",
		"app -launch-mode prod",
		"script pre-launch foo",
		"script auto-launch=true",
		"app ---launch foo",
	} {
		if got := redactPermLaunchTokens(unchanged); got != unchanged {
			t.Errorf("unrelated string %q was altered to %q", unchanged, got)
		}
	}
}
