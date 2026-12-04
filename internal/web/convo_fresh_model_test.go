package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/convo"
)

func TestClaudeScreenModel(t *testing.T) {
	readFixture := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", rel))
		if err != nil {
			t.Fatalf("read fixture %s: %v", rel, err)
		}
		return string(b)
	}

	emptyInput := "\n" + strings.Repeat("─", 80) + "\n❯ \n" + strings.Repeat("─", 80) + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"

	cases := []struct {
		name   string
		screen string
		want   string
	}{
		{
			name:   "fixture main-busy-queued",
			screen: readFixture("view/main-busy-queued.txt"),
			want:   "Opus 5.5",
		},
		{
			name:   "fixture realCCScreenPostClear",
			screen: realCCScreenPostClear,
			want:   "Opus 5.5",
		},
		{
			name:   "fixture model-picker-effort-120 open dialog skipped",
			screen: readFixture("model-picker-effort-120.txt"),
			want:   "",
		},
		{
			name:   "fixture permission-dialog open dialog skipped",
			screen: readFixture("view/permission-dialog.txt"),
			want:   "",
		},
		{
			name:   "fixture sessions-view ignored",
			screen: readFixture("view/sessions-view.txt"),
			want:   "",
		},
		{
			name:   "fixture main-plain no startup banner",
			screen: readFixture("view/main-plain.txt"),
			want:   "",
		},
		{
			name: "ansi startup banner strips email and org",
			screen: "\x1b[38;5;209m ▐▛███▛█\x1b[0m   Claude Code v2.1.330\n" +
				"\x1b[38;5;209m▝▜██████▀\x1b[0m  Opus 5.5 · Claude Max · alice@example.com · Acme Org\n" +
				" ▝▝   ▝▝   ~/secret/project\n" + emptyInput,
			want: "Opus 5.5",
		},
		{
			name: "boxed startup banner above empty input",
			screen: "╭─── Claude Code v2.1.330 ───╮\n" +
				"│ Opus 5.5 · Claude Max      │\n" +
				"╰────────────────────────────╯\n" + emptyInput,
			want: "Opus 5.5",
		},
		{
			name: "narrow billing truncated after middle dot keeps intact model",
			screen: " ▐▛███▛█   Claude Code v2.1.330\n" +
				"▝▜██████▀  Sonnet 5.5 · Claude…\n" +
				" ▝▝   ▝▝   ~/proj\n" + emptyInput,
			want: "Sonnet 5.5",
		},
		{
			name: "truncated model without middle dot rejected",
			screen: " ▐▛███▛█   Claude Code v2.1.330\n" +
				"▝▜██████▀  Opus 5.…\n" +
				" ▝▝   ▝▝   ~/proj\n" + emptyInput,
			want: "",
		},
		{
			name: "truncated model before middle dot rejected",
			screen: " ▐▛███▛█   Claude Code v2.1.330\n" +
				"▝▜██████▀  Opus 5.… · Claude Max\n" +
				" ▝▝   ▝▝   ~/proj\n" + emptyInput,
			want: "",
		},
		{
			name: "no model line after version rejected",
			screen: " ▐▛███▛█   Claude Code v2.1.330\n" +
				" ▝▝   ▝▝   ~/proj\n" + emptyInput,
			want: "",
		},
		{
			name:   "empty screen",
			screen: "",
			want:   "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := claudeScreenModel(tc.screen)
			if got != tc.want {
				t.Fatalf("claudeScreenModel() = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "@") || strings.Contains(got, "Acme") || strings.Contains(got, "~/") {
				t.Fatalf("unexpected non-model data in output: %q", got)
			}
		})
	}
}

func TestCodexScreenModelEffort(t *testing.T) {
	readFixture := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", rel))
		if err != nil {
			t.Fatalf("read fixture %s: %v", rel, err)
		}
		return string(b)
	}

	cases := []struct {
		name       string
		screen     string
		wantModel  string
		wantEffort string
	}{
		{
			name:       "fixture codex-shapes default",
			screen:     readFixture("codex-shapes/default.empty.ansi"),
			wantModel:  "GPT-6.1-Sol",
			wantEffort: "high",
		},
		{
			name:       "fixture codex-shapes fast",
			screen:     readFixture("codex-shapes/fast.empty.ansi"),
			wantModel:  "GPT-6.1-Sol",
			wantEffort: "high",
		},
		{
			name:       "fixture codex-shapes misc no effort",
			screen:     readFixture("codex-shapes/misc.empty.ansi"),
			wantModel:  "GPT-6.1-Sol",
			wantEffort: "",
		},
		{
			name:       "fixture codex-shapes narrow trailing ellipsis",
			screen:     readFixture("codex-shapes/narrow.empty.ansi"),
			wantModel:  "GPT-6.1-Sol",
			wantEffort: "high",
		},
		{
			name:       "fixture codex-shapes nocolor",
			screen:     readFixture("codex-shapes/nocolor.empty.ansi"),
			wantModel:  "GPT-6.1-Sol",
			wantEffort: "high",
		},
		{
			name:       "fixture codex-shapes user full status line",
			screen:     readFixture("codex-shapes/user.empty.ansi"),
			wantModel:  "GPT-6.1-Sol",
			wantEffort: "high",
		},
		{
			name:       "fixture codex modelset plain text skipped (no ANSI color)",
			screen:     readFixture("codex/modelset.txt"),
			wantModel:  "",
			wantEffort: "",
		},
		{
			name: "fixture codex modelset with ANSI dim placeholder",
			screen: strings.Replace(
				readFixture("codex/modelset.txt"),
				"› Ask Codex to do anything",
				"\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m",
				1,
			),
			wantModel:  "GPT-6-Sol",
			wantEffort: "high",
		},
		{
			name:       "fixture codex-shapes empty no model",
			screen:     readFixture("codex-shapes/empty.empty.ansi"),
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "fixture codex-shapes gitbranch no model",
			screen:     readFixture("codex-shapes/gitbranch.empty.ansi"),
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "fixture codex-shapes limits no model",
			screen:     readFixture("codex-shapes/limits.empty.ansi"),
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "fixture codex-shapes threadid no model",
			screen:     readFixture("codex-shapes/threadid.empty.ansi"),
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "multi-word model display name",
			screen:     "\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m\n\n  GPT-6.1 Terra medium · ~/proj\n  ← for agents · ? for shortcuts\n",
			wantModel:  "GPT-6.1 Terra",
			wantEffort: "medium",
		},
		{
			name:       "truncated model line without dot rejected",
			screen:     "\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m\n\n  GPT-6.1-So…\n  ← for agents · ? for shortcuts\n",
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "truncated model segment before dot rejected",
			screen:     "\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m\n\n  GPT-6.1-So… · ~/proj\n  ← for agents · ? for shortcuts\n",
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "truncated effort before dot rejected",
			screen:     "\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m\n\n  GPT-6.1-Sol hi… · ~/proj\n  ← for agents · ? for shortcuts\n",
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "non-model path first in status bar rejected",
			screen:     "\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m\n\n  ~/proj · Context 100% left\n  ← for agents · ? for shortcuts\n",
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "non-model status first rejected",
			screen:     "\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m\n\n  Ready · 0.167.2\n  ← for agents · ? for shortcuts\n",
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "no input box rejected",
			screen:     "user@host:~$ ls\nREADME.md\n",
			wantModel:  "",
			wantEffort: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotM, gotE := codexScreenModelEffort(tc.screen)
			if gotM != tc.wantModel || gotE != tc.wantEffort {
				t.Fatalf("codexScreenModelEffort() = (%q, %q), want (%q, %q)", gotM, gotE, tc.wantModel, tc.wantEffort)
			}
			if strings.Contains(gotM, "~/") || strings.Contains(gotM, "cxreal") {
				t.Fatalf("unexpected path leak in model: %q", gotM)
			}
		})
	}
}

func TestAgyScreenModelEffort(t *testing.T) {
	rule := strings.Repeat("─", 80)
	full := strings.Join([]string{
		rule, "> ", rule,
		"? for shortcuts                                         auto · Gemini 4 Neon · high",
	}, "\n")
	if m, e := agyScreenModelEffort(full); m != "Gemini 4 Neon" || e != "high" {
		t.Fatalf("full agy screen = (%q, %q), want (Gemini 4 Neon, high)", m, e)
	}
	trunc := strings.Join([]string{
		rule, "> ", rule,
		"? for shortcuts   auto · Gemini 4 Ne… · high",
	}, "\n")
	if m, e := agyScreenModelEffort(trunc); m != "" || e != "" {
		t.Fatalf("truncated agy screen = (%q, %q), want empty", m, e)
	}
	if m, e := agyScreenModelEffort("plain shell output\n"); m != "" || e != "" {
		t.Fatalf("no status bar = (%q, %q), want empty", m, e)
	}
}

func readProcStartTime(t *testing.T, pid int) int64 {
	t.Helper()
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatalf("read /proc/%d/stat: %v", pid, err)
	}
	s := string(b)
	r := strings.LastIndexByte(s, ')')
	if r < 0 {
		t.Fatalf("unexpected stat: %q", s)
	}
	fields := strings.Fields(s[r+2:])
	if len(fields) <= 19 {
		t.Fatalf("short stat: %q", s)
	}
	v, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		t.Fatalf("parse start time: %v", err)
	}
	return v
}

func spawnDummyProc(t *testing.T, cwd string, env []string, extraArgs ...string) (pid int, start int64, cleanup func()) {
	t.Helper()
	args := append([]string{"-I", "-c", "import time; time.sleep(30)"}, extraArgs...)
	cmd := exec.Command("python3", args...)
	cmd.Dir = cwd
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatalf("start dummy proc: %v", err)
	}
	p := cmd.Process.Pid
	st := readProcStartTime(t, p)
	return p, st, func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

func TestFreshProcModelCommandCmdlineOnly(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}

	runHostCmd := func(agent string, pid, start int64, home string) (raw string, meta *convo.Meta) {
		t.Helper()
		cmdStr := freshProcModelCommand(agent, pid, start)
		if !strings.Contains(cmdStr, "python3 -I -c ") {
			t.Fatalf("expected python3 -I in command: %s", cmdStr)
		}
		if strings.Contains(freshProcModelScript, "environ") || strings.Contains(freshProcModelScript, "settings.json") || strings.Contains(freshProcModelScript, "config.toml") {
			t.Fatalf("freshProcModelScript must never read environ or config files")
		}
		c := exec.Command("sh", "-c", cmdStr)
		c.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
		out, err := c.Output()
		if err != nil {
			t.Fatalf("freshProcModelCommand failed: %v (out=%q)", err, string(out))
		}
		if len(out) > 256 {
			t.Fatalf("output exceeded 256 bytes: %d", len(out))
		}
		return string(out), parseFreshProcModelOutput(agent, out)
	}

	home := t.TempDir()
	cwd := t.TempDir()
	baseEnv := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}

	// Write valid config files for all agents to prove none are ever read.
	for _, f := range []struct{ path, body string }{
		{filepath.Join(home, ".claude", "settings.json"), `{"model":"claude-opus-4-5","apiKey":"sk-secret"}`},
		{filepath.Join(home, ".codex", "config.toml"), "model = \"gpt-5.2-codex\"\n"},
		{filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), `{"model":"gemini-4-neon-high"}`},
	} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path, []byte(f.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("cmdline flags", func(t *testing.T) {
		cases := []struct {
			name       string
			agent      string
			args       []string
			wantModel  string
			wantEffort string
		}{
			{"--model x", "claude", []string{"--model", "claude-sonnet-5-5"}, "claude-sonnet-5-5", ""},
			{"--model=x", "claude", []string{"--model=claude-opus-5-5"}, "claude-opus-5-5", ""},
			{"-m x", "codex", []string{"-m", "gpt-6.1-sol"}, "gpt-6.1-sol", ""},
			{"-c model=quoted", "codex", []string{"-c", `model="gpt-6-astra"`, "-c", `model_reasoning_effort="xhigh"`}, "gpt-6-astra", "xhigh"},
			{"-c model=single-quoted", "codex", []string{"-c", `model='gpt-6-sol'`}, "gpt-6-sol", ""},
			{"agy -m derives effort", "agy", []string{"-m", "gemini-4-neon-high"}, "gemini-4-neon-high", "high"},
			{"--model after -- ignored", "claude", []string{"--", "--model", "opus"}, "", ""},
			{"claude no flag ignores settings.json", "claude", nil, "", ""},
			{"codex no flag ignores config.toml", "codex", nil, "", ""},
			{"agy no flag ignores settings.json", "agy", nil, "", ""},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				pid, st, done := spawnDummyProc(t, cwd, baseEnv, tc.args...)
				defer done()
				raw, meta := runHostCmd(tc.agent, int64(pid), st, home)
				if tc.wantModel == "" {
					if raw != "" || meta != nil {
						t.Fatalf("got raw=%q meta=%+v, want empty", raw, meta)
					}
					return
				}
				if meta == nil || meta.Model != tc.wantModel || meta.ModelSource != "cmdline" || meta.Effort != tc.wantEffort {
					t.Fatalf("got %+v (raw=%q), want model=%q src=cmdline effort=%q", meta, raw, tc.wantModel, tc.wantEffort)
				}
			})
		}

		// Start-time mismatch must refuse to read PID.
		pid, st, done := spawnDummyProc(t, cwd, baseEnv, "--model", "claude-opus-5-5")
		defer done()
		if raw, meta := runHostCmd("claude", int64(pid), st+999999, home); meta != nil || raw != "" {
			t.Fatalf("mismatched start time should return empty, got raw=%q meta=%+v", raw, meta)
		}
	})

	t.Run("Go parser rejects config source", func(t *testing.T) {
		if got := parseFreshProcModelOutput("claude", []byte("config\topus\n")); got != nil {
			t.Fatalf("config source must be rejected, got %+v", got)
		}
	})

	t.Run("oversized model > 64 chars rejected", func(t *testing.T) {
		longModel := "claude-" + strings.Repeat("a", 60)
		pid, st, done := spawnDummyProc(t, cwd, baseEnv, "--model", longModel)
		defer done()
		raw, meta := runHostCmd("claude", int64(pid), st, home)
		if meta != nil || raw != "" {
			t.Fatalf("model > 64 chars should be rejected, got raw=%q meta=%+v", raw, meta)
		}
	})

	t.Run("devin and opencode cmdline flags", func(t *testing.T) {
		cases := []struct {
			name       string
			agent      string
			args       []string
			wantModel  string
			wantEffort string
		}{
			{"devin swe-2-high", "devin", []string{"--model", "swe-2-high"}, "swe-2-high", "high"},
			{"devin adaptive", "devin", []string{"--model", "adaptive"}, "adaptive", ""},
			{"devin skips value flag", "devin", []string{"--prompt-file", "--model=swe-2-high", "--model", "swe-1.5"}, "swe-1.5", ""},
			{"devin skips secret", "devin", []string{"--model", "sk-secret123456"}, "", ""},
			{"opencode provider/id", "opencode", []string{"--model", "opencode-go/deepseek-v4-pro"}, "opencode-go/deepseek-v4-pro", ""},
			{"opencode rejects bare word", "opencode", []string{"--model", "notaprovider"}, "", ""},
			{"opencode rejects secret", "opencode", []string{"--model", "sk-abc/model"}, "", ""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				pid, st, done := spawnDummyProc(t, cwd, baseEnv, tc.args...)
				defer done()
				raw, meta := runHostCmd(tc.agent, int64(pid), st, home)
				if tc.wantModel == "" {
					if meta != nil || raw != "" {
						t.Fatalf("got raw=%q meta=%+v, want empty", raw, meta)
					}
					return
				}
				if meta == nil || meta.Model != tc.wantModel || meta.Effort != tc.wantEffort || meta.ModelSource != "cmdline" {
					t.Fatalf("got meta=%+v raw=%q, want model=%q effort=%q source=cmdline", meta, raw, tc.wantModel, tc.wantEffort)
				}
			})
		}
	})
}

func TestDevinScreenModelEffort(t *testing.T) {
	readFix := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "devin-screens", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return string(b)
	}
	for _, f := range []string{"01-start.txt", "01-start.ansi", "06-done.txt", "11-after-esc-picker.txt", "13-interrupted.txt"} {
		m, eff := devinScreenModelEffort(readFix(f))
		if m != "SWE-2" || eff != "high" {
			t.Errorf("%s: got (%q, %q), want (SWE-2, high)", f, m, eff)
		}
	}
	for _, f := range []string{"02-draft.txt", "03-working.txt", "04-approve-exec.txt", "10-model-picker.txt"} {
		m, eff := devinScreenModelEffort(readFix(f))
		if m != "" || eff != "" {
			t.Errorf("%s: non-idle screen must return empty, got (%q, %q)", f, m, eff)
		}
	}
	// Synthetic idle status lines with different model/effort shapes.
	rule := strings.Repeat("─", 80)
	mkIdle := func(status string) string {
		return rule + "\n❭ Ask Devin to build features, fix bugs, or work on your code\n" + rule + "\n" + status + "\n"
	}
	for _, tc := range []struct {
		status, wantM, wantE string
	}{
		{"Adaptive                                                  Use /bug to report", "Adaptive", ""},
		{"Claude Opus 5.5 Max                                       Context: 0 / 200k", "Claude Opus 5.5", "max"},
		{"Gemini 4 Neon No Thinking                                 ctrl+o to expand", "Gemini 4 Neon", "none"},
		{"SWE-2 High Fast                                           Use /bug to report", "SWE-2", "high"},
		{"SWE-2 Flash Medium · alt+m                                Use /bug to report", "SWE-2 Flash", "medium"},
	} {
		m, eff := devinScreenModelEffort(mkIdle(tc.status))
		if m != tc.wantM || eff != tc.wantE {
			t.Errorf("status %q: got (%q, %q), want (%q, %q)", tc.status, m, eff, tc.wantM, tc.wantE)
		}
	}
}

func TestClaudeScreenModelEffortAndFallbacks(t *testing.T) {
	rule := strings.Repeat("─", 80)
	emptyInput := "\n" + rule + "\n❯ \n" + rule + "\n"

	// 1. Claude Code 2.1.334 banner splits "Sonnet 5.5 with high effort" into model + effort.
	banner := " ▐▛███▛█   Claude Code v2.1.334\n" +
		"▝▜██████▀  Sonnet 5.5 with high effort · Claude Max\n" +
		" ▝▝   ▝▝   ~/proj\n" + emptyInput
	if m, eff := claudeScreenModelEffort(banner); m != "Sonnet 5.5" || eff != "high" {
		t.Fatalf("banner with effort = (%q, %q), want (Sonnet 5.5, high)", m, eff)
	}

	// 2. After /model + Esc scrolled the banner off, footer "Sonnet 5.5·H" still resolves.
	scrolled := "❯ /model\n  ⎿  Kept model as Sonnet 5.5 (default)\n" + emptyInput + "  Sonnet 5.5 · H │ Ctx 0%\n"
	if m, eff := claudeScreenModelEffort(scrolled); m != "Sonnet 5.5" || eff != "high" {
		t.Fatalf("after /model kept = (%q, %q), want (Sonnet 5.5, high)", m, eff)
	}

	// 3. Footer-only fallback when startup banner scrolled off without Kept/Set line.
	footerOnly := "Some output\n" + emptyInput + "  Sonnet 5.5·H │ Ctx 0%\n"
	if m, eff := claudeScreenModelEffort(footerOnly); m != "Sonnet 5.5" || eff != "high" {
		t.Fatalf("footer only = (%q, %q), want (Sonnet 5.5, high)", m, eff)
	}

	// 4. convoState preserves last confirmed fresh model across transient unreadable screens.
	st := &convoState{}
	b := &convoBind{Agent: "claude", PID: 42, Start: 99, Session: "sid-1"}
	st.setFreshMeta(b, st.freshMetaAt, &convo.Meta{Model: "Sonnet 5.5", ModelSource: "screen", Effort: "high"})
	fb := st.fallbackFreshKnown(b)
	if fb == nil || fb.Model != "Sonnet 5.5" || fb.Effort != "high" {
		t.Fatalf("fallbackFreshKnown = %+v, want Sonnet 5.5 / high", fb)
	}
	// Different bind must not inherit stale known model.
	if fb2 := st.fallbackFreshKnown(&convoBind{Agent: "claude", PID: 43, Start: 99, Session: "sid-1"}); fb2 != nil {
		t.Fatalf("different PID got stale fallback: %+v", fb2)
	}
}

func TestOpenCodeScreenModelEffort(t *testing.T) {
	idle := strings.Join([]string{
		"  OpenCode v2.2.6",
		"",
		"  ┃                                                                   ",
		"  ┃  Ask anything… \"Fix a TODO in the codebase\"                      ",
		"  ┃                                                                   ",
		"  ┃  Build · DeepSeek V4.1 Flash 1017 OpenCode Go · high              ",
		"  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀ ",
		"  ~/proj                                        tab agents · ctrl+p   ",
	}, "\n")
	mode, rawModel, eff := ocScreenModelEffort(idle)
	if mode != "build" || rawModel != "DeepSeek V4.1 Flash 1017 OpenCode Go" || eff != "high" {
		t.Fatalf("ocScreenModelEffort = (%q, %q, %q)", mode, rawModel, eff)
	}
	catalog := []ocModelItem{
		{ID: "deepseek-v4.1-flash-1017", ProviderID: "opencode-go", Name: "DeepSeek V4.1 Flash 1017"},
		{ID: "claude-opus-5-5", ProviderID: "devin", Name: "Claude Opus 5.5"},
	}
	provs := map[string]bool{"opencode-go": true}
	if m, ok := ocMatchScreenModel(rawModel, catalog, provs); !ok || m.ProviderID != "opencode-go" || m.ID != "deepseek-v4.1-flash-1017" {
		t.Fatalf("ocMatchScreenModel = (%+v, %v)", m, ok)
	}
	if clean := ocCleanScreenModel(rawModel); clean != "DeepSeek V4.1 Flash 1017" {
		t.Fatalf("ocCleanScreenModel = %q", clean)
	}
	// Draft in input box must return empty.
	draft := strings.Replace(idle, `Ask anything… "Fix a TODO in the codebase"`, "half typed message", 1)
	if m, mod, e := ocScreenModelEffort(draft); m != "" || mod != "" || e != "" {
		t.Fatalf("draft should return empty, got (%q, %q, %q)", m, mod, e)
	}
}

func TestFreshKnownSwitchedAndModeResetOnBindChange(t *testing.T) {
	st := &convoState{}
	ocBind := &convoBind{Agent: "opencode", PID: 101, Start: 500, Session: ""}
	st.setFreshMeta(ocBind, st.freshMetaAt, &convo.Meta{
		Model:       "opencode-go/deepseek-v4.1-flash-1017",
		ModelSource: "screen",
		Effort:      "high",
		Mode:        "plan",
	})
	if st.hasSwitchedFreshModel(ocBind) {
		t.Fatalf("initial screen read should not mark switched")
	}

	// Simulate an explicit fresh-session switch (e.g., started with --model A, switched to B).
	st.rememberFreshModelFor(ocBind, "opencode-go/kimi-k3", "medium")
	if !st.hasSwitchedFreshModel(ocBind) {
		t.Fatalf("expected hasSwitchedFreshModel=true after rememberFreshModelFor")
	}
	fb := st.fallbackFreshKnown(ocBind)
	if fb == nil || fb.Model != "opencode-go/kimi-k3" || fb.Effort != "medium" || fb.Mode != "plan" {
		t.Fatalf("fallbackFreshKnown after switch = %+v, want kimi-k3/medium/plan", fb)
	}

	// Switching the pane bind to a different agent (OpenCode Plan -> Claude Code)
	// must clear freshKnownMode, freshKnownModel, freshKnownEffort, and freshKnownSwitched
	// so OpenCode's Plan mode never leaks onto Claude Code.
	ccBind := &convoBind{Agent: "claude", PID: 202, Start: 600, Session: ""}
	st.setFreshMeta(ccBind, st.freshMetaAt, &convo.Meta{
		Model:       "Sonnet 5.5",
		ModelSource: "screen",
		Effort:      "high",
	})
	if st.hasSwitchedFreshModel(ccBind) {
		t.Fatalf("new bind must not inherit freshKnownSwitched")
	}
	fbCC := st.fallbackFreshKnown(ccBind)
	if fbCC == nil || fbCC.Model != "Sonnet 5.5" || fbCC.Mode != "" {
		t.Fatalf("new bind inherited stale mode or wrong model: %+v", fbCC)
	}

	// Even when the new bind produces nil meta, stale mode from the previous bind must be wiped.
	codexBind := &convoBind{Agent: "codex", PID: 303, Start: 700, Session: ""}
	st.setFreshMeta(codexBind, st.freshMetaAt, nil)
	if fbEmpty := st.fallbackFreshKnown(codexBind); fbEmpty != nil {
		t.Fatalf("expected nil fallback for new bind with nil meta, got %+v", fbEmpty)
	}
}
