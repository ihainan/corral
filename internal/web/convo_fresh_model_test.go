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
			screen:     "› Ask Codex to do anything\n\n  GPT-6.1-So…\n  ← for agents · ? for shortcuts\n",
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "truncated model segment before dot rejected",
			screen:     "› Ask Codex to do anything\n\n  GPT-6.1-So… · ~/proj\n  ← for agents · ? for shortcuts\n",
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "truncated effort before dot rejected",
			screen:     "› Ask Codex to do anything\n\n  GPT-6.1-Sol hi… · ~/proj\n  ← for agents · ? for shortcuts\n",
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "non-model path first in status bar rejected",
			screen:     "› Ask Codex to do anything\n\n  ~/proj · Context 100% left\n  ← for agents · ? for shortcuts\n",
			wantModel:  "",
			wantEffort: "",
		},
		{
			name:       "non-model status first rejected",
			screen:     "› Ask Codex to do anything\n\n  Ready · 0.167.2\n  ← for agents · ? for shortcuts\n",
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

func TestFreshProcModelCommandCmdlineAndConfig(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}

	runHostCmd := func(agent string, pid, start int64, cwd, home string) (raw string, meta *convo.Meta) {
		t.Helper()
		cmdStr := freshProcModelCommand(agent, pid, start, cwd)
		if !strings.Contains(cmdStr, "python3 -I -c ") {
			t.Fatalf("expected python3 -I in command: %s", cmdStr)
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

	t.Run("cmdline flags", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		baseEnv := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}

		// Put a conflicting valid model in settings.json to prove cmdline wins.
		if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"model":"claude-haiku-3-5","apiKey":"sk-secret"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name       string
			agent      string
			args       []string
			wantModel  string
			wantEffort string
			wantSrc    string
		}{
			{"--model x", "claude", []string{"--model", "claude-sonnet-5-5"}, "claude-sonnet-5-5", "", "cmdline"},
			{"--model=x", "claude", []string{"--model=claude-opus-5-5"}, "claude-opus-5-5", "", "cmdline"},
			{"-m x", "codex", []string{"-m", "gpt-6.1-sol"}, "gpt-6.1-sol", "", "cmdline"},
			{"-c model=quoted", "codex", []string{"-c", `model="gpt-6-astra"`, "-c", `model_reasoning_effort="xhigh"`}, "gpt-6-astra", "xhigh", "cmdline"},
			{"-c model=single-quoted", "codex", []string{"-c", `model='gpt-6-sol'`}, "gpt-6-sol", "", "cmdline"},
			{"--model after -- ignored", "claude", []string{"--", "--model", "opus"}, "claude-haiku-3-5", "", "config"},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				pid, st, done := spawnDummyProc(t, cwd, baseEnv, tc.args...)
				defer done()
				raw, meta := runHostCmd(tc.agent, int64(pid), st, cwd, home)
				if meta == nil {
					t.Fatalf("got nil meta (raw=%q), want model=%q src=%q", raw, tc.wantModel, tc.wantSrc)
				}
				if meta.Model != tc.wantModel || meta.ModelSource != tc.wantSrc || meta.Effort != tc.wantEffort {
					t.Fatalf("got %+v (raw=%q), want model=%q src=%q effort=%q", meta, raw, tc.wantModel, tc.wantSrc, tc.wantEffort)
				}
				if strings.Contains(raw, "sk-secret") {
					t.Fatalf("secret leaked in output: %q", raw)
				}
			})
		}

		// Start-time mismatch must refuse to read PID.
		pid, st, done := spawnDummyProc(t, cwd, baseEnv, "--model", "claude-opus-5-5")
		defer done()
		if raw, meta := runHostCmd("claude", int64(pid), st+999999, cwd, home); meta != nil || raw != "" {
			t.Fatalf("mismatched start time should return empty, got raw=%q meta=%+v", raw, meta)
		}
	})

	t.Run("claude CLAUDE_CONFIG_DIR and secret isolation", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		customCfg := filepath.Join(t.TempDir(), "custom-claude-secret-dir")
		if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(customCfg, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"model":"claude-haiku-3-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(customCfg, "settings.json"), []byte(`{
			"apiKey": "sk-ant-FAKE-DO-NOT-LEAK",
			"env": {"ANTHROPIC_AUTH_TOKEN": "tok-FAKE-SECRET"},
			"model": "claude-opus-5-5"
		}`), 0o600); err != nil {
			t.Fatal(err)
		}

		env := []string{
			"HOME=" + home,
			"PATH=" + os.Getenv("PATH"),
			"CLAUDE_CONFIG_DIR=" + customCfg,
			"ANTHROPIC_API_KEY=sk-env-FAKE-SECRET",
		}
		pid, st, done := spawnDummyProc(t, cwd, env)
		defer done()

		raw, meta := runHostCmd("claude", int64(pid), st, cwd, home)
		if meta == nil || meta.Model != "claude-opus-5-5" || meta.ModelSource != "config" {
			t.Fatalf("got meta=%+v raw=%q, want claude-opus-5-5/config", meta, raw)
		}
		for _, secret := range []string{"sk-ant-FAKE", "tok-FAKE", "sk-env-FAKE", "custom-claude-secret-dir", "wrong-home-model"} {
			if strings.Contains(raw, secret) {
				t.Fatalf("output leaked %q: %q", secret, raw)
			}
		}
	})

	t.Run("codex CODEX_HOME, profile, and secret isolation", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		customCodex := filepath.Join(t.TempDir(), "custom-codex-home")
		if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(customCodex, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte("model = \"gpt-4o-mini\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		tomlDoc := `
apiKey = "sk-openai-FAKE-SECRET"
profile = "work"
model = "gpt-5.6-sol"
model_reasoning_effort = "medium"

[profiles.work]
model = "gpt-6.1-sol"
model_reasoning_effort = "high"

[profiles."team.alt"]
model = "gpt-6-astra"
model_reasoning_effort = "xhigh"

[profiles.effort_only]
model_reasoning_effort = "low"
`
		if err := os.WriteFile(filepath.Join(customCodex, "config.toml"), []byte(tomlDoc), 0o600); err != nil {
			t.Fatal(err)
		}

		env := []string{
			"HOME=" + home,
			"PATH=" + os.Getenv("PATH"),
			"CODEX_HOME=" + customCodex,
			"OPENAI_API_KEY=sk-env-codex-FAKE",
		}

		// Default profile from config.toml ("work").
		pid1, st1, done1 := spawnDummyProc(t, cwd, env)
		defer done1()
		raw1, meta1 := runHostCmd("codex", int64(pid1), st1, cwd, home)
		if meta1 == nil || meta1.Model != "gpt-6.1-sol" || meta1.Effort != "high" || meta1.ModelSource != "config" {
			t.Fatalf("codex profile=work: got meta=%+v raw=%q", meta1, raw1)
		}
		for _, secret := range []string{"sk-openai-FAKE", "sk-env-codex", "custom-codex-home", "wrong-home-codex"} {
			if strings.Contains(raw1, secret) {
				t.Fatalf("codex output leaked %q: %q", secret, raw1)
			}
		}

		// CLI --profile overrides config.toml profile (including dotted quoted profile name).
		pid2, st2, done2 := spawnDummyProc(t, cwd, env, "--profile", "team.alt")
		defer done2()
		raw2, meta2 := runHostCmd("codex", int64(pid2), st2, cwd, home)
		if meta2 == nil || meta2.Model != "gpt-6-astra" || meta2.Effort != "xhigh" || meta2.ModelSource != "config" {
			t.Fatalf("codex --profile team.alt: got meta=%+v raw=%q", meta2, raw2)
		}

		// Profile with only effort falls back to top-level model.
		pid3, st3, done3 := spawnDummyProc(t, cwd, env, "-p", "effort_only")
		defer done3()
		raw3, meta3 := runHostCmd("codex", int64(pid3), st3, cwd, home)
		if meta3 == nil || meta3.Model != "gpt-5.6-sol" || meta3.Effort != "low" || meta3.ModelSource != "config" {
			t.Fatalf("codex -p effort_only: got meta=%+v raw=%q", meta3, raw3)
		}
	})

	t.Run("agy settings.json config and effort suffix", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(agyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agyDir, "settings.json"), []byte(`{"model":"gemini-4-neon-high","apiKey":"sk-agy-FAKE"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		pid, st, done := spawnDummyProc(t, cwd, []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")})
		defer done()
		raw, meta := runHostCmd("agy", int64(pid), st, cwd, home)
		if meta == nil || meta.Model != "gemini-4-neon-high" || meta.Effort != "high" || meta.ModelSource != "config" {
			t.Fatalf("agy config: got meta=%+v raw=%q", meta, raw)
		}
		if strings.Contains(raw, "sk-agy-FAKE") {
			t.Fatalf("agy output leaked secret: %q", raw)
		}
	})

	t.Run("oversized model > 200 chars rejected", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		longModel := strings.Repeat("a", 205)
		pid, st, done := spawnDummyProc(t, cwd, []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}, "--model", longModel)
		defer done()
		raw, meta := runHostCmd("claude", int64(pid), st, cwd, home)
		if meta != nil || raw != "" {
			t.Fatalf("model > 200 chars should be rejected, got raw=%q meta=%+v", raw, meta)
		}
	})
}
