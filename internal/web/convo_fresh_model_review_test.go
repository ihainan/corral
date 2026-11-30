package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
)

func runFreshProcCmdForTest(t *testing.T, agent string, pid, start int64, cwd, sshHome string) (string, *convo.Meta) {
	t.Helper()
	cmdStr := freshProcModelCommand(agent, pid, start, cwd)
	c := exec.Command("sh", "-c", cmdStr)
	c.Env = []string{"HOME=" + sshHome, "PATH=" + os.Getenv("PATH")}
	out, err := c.Output()
	if err != nil {
		t.Fatalf("freshProcModelCommand failed: %v (out=%q)", err, string(out))
	}
	return string(out), parseFreshProcModelOutput(agent, out)
}

// Review #1 (P1): strict model whitelist on both host Python script and Go side.
func TestFreshModelReview1_Whitelist(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}

	validModels := []string{
		"claude-opus-4-5",
		"claude-sonnet-4-5[1m]",
		"opus",
		"sonnet",
		"gpt-5.2-codex",
		"gpt-5.1-codex-max",
		"o3",
		"gemini-3-pro-preview",
		"openrouter/anthropic/claude-sonnet-4.5",
	}
	for _, m := range validModels {
		if got := parseFreshProcModelOutput("claude", []byte("config\t"+m+"\n")); got == nil || got.Model != m {
			t.Errorf("Go side rejected valid model %q: got %+v", m, got)
		}
	}

	rejectedValues := []struct {
		name string
		val  string
	}{
		{"sk- key", "sk-ant-api03-secret123456"},
		{"sk_ key", "sk_live_secret123456"},
		{"ghp_ key", "ghp_secret1234567890"},
		{"github_pat_ key", "github_pat_11AA22BB33CC"},
		{"xox key", "xoxb-12345-67890"},
		{"AKIA key", "AKIAIOSFODNN7EXAMPLE"},
		{"AIza key", "AIzaSyDummyKey123456"},
		{"JWT eyJ", "eyJhbGciOiJIUzI1NiJ9.payload"},
		{"token URL", "https://api.example.com/v1?token=secret"},
		{"cred URL", "http://user:pass@relay.local/v1"},
		{"email", "alice@example.com"},
		{"random 24-char alnum", "AbCdEfGhIjKlMnOpQrStUvWx"},
		{"random 24-char segment", "custom-0123456789abcdef01234567"},
		{"whitespace", "gpt 5 codex"},
		{"no letter", "12345.6"},
		{"over 64 chars", strings.Repeat("a", 65)},
		{"200 chars", strings.Repeat("m", 200)},
	}

	home := t.TempDir()
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}

	for _, tc := range rejectedValues {
		t.Run("Go reject "+tc.name, func(t *testing.T) {
			if got := parseFreshProcModelOutput("claude", []byte("config\t"+tc.val+"\n")); got != nil {
				t.Fatalf("Go side accepted disallowed value %q: got %+v", tc.val, got)
			}
		})
		t.Run("host script reject config "+tc.name, func(t *testing.T) {
			cfg := `{"model":` + `"` + tc.val + `"` + `}`
			if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			pid, st, done := spawnDummyProc(t, cwd, env)
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, cwd, home)
			if raw != "" || meta != nil {
				t.Fatalf("host script leaked/accepted %s: raw=%q meta=%+v", tc.name, raw, meta)
			}
		})
	}

	// Host script must accept all 9 real models via --model.
	for _, m := range validModels {
		t.Run("host script accept "+m, func(t *testing.T) {
			pid, st, done := spawnDummyProc(t, cwd, env, "--model", m)
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, cwd, home)
			if meta == nil || meta.Model != m || meta.ModelSource != "cmdline" {
				t.Fatalf("host script rejected valid model %q: raw=%q meta=%+v", m, raw, meta)
			}
		})
	}
}

// Review #2 & #3 (P2): drafts in input box must disable screen model parsing,
// and Claude banner must be recognized only structurally above the input box.
func TestFreshModelReview2_ScreenDraftsAndClaudeBanner(t *testing.T) {
	// Codex multi-line draft with blank line + "  GPT-FAKE · 示例" (no footer hints).
	codexMultiDraft := strings.Join([]string{
		"› first line of draft",
		"",
		"  GPT-FAKE · 示例",
	}, "\n")
	if m, e := codexScreenModelEffort(codexMultiDraft); m != "" || e != "" {
		t.Fatalf("codex multi-line draft misparsed as model: (%q, %q)", m, e)
	}

	// Codex single-line draft even with real footer visible below.
	codexSingleDraft := strings.Join([]string{
		"› hello unsent draft",
		"",
		"  GPT-6.1-Sol high · ~/proj",
		"  ← for agents · ? for shortcuts",
	}, "\n")
	if m, e := codexScreenModelEffort(codexSingleDraft); m != "" || e != "" {
		t.Fatalf("codex screen with draft must not parse model: (%q, %q)", m, e)
	}

	// Claude multi-line draft inside input box mimicking version + model line.
	rule := strings.Repeat("─", 80)
	claudeDraftMimic := strings.Join([]string{
		rule,
		"❯ Claude Code v2.1.330",
		"  GPT-FAKE · 示例",
		rule,
		"  ⏵⏵ auto mode on (shift+tab to cycle)",
	}, "\n")
	if got := claudeScreenModel(claudeDraftMimic); got != "" {
		t.Fatalf("claude draft mimicking banner misparsed as %q", got)
	}

	// Claude real banner above, but input box has an unsent draft.
	claudeWithDraft := strings.Join([]string{
		" ▐▛███▛█   Claude Code v2.1.330",
		"▝▜██████▀  Opus 5.5 · Claude Max",
		" ▝▝   ▝▝   ~/proj",
		"",
		rule,
		"❯ unsent draft text",
		rule,
		"  ⏵⏵ auto mode on (shift+tab to cycle)",
	}, "\n")
	if got := claudeScreenModel(claudeWithDraft); got != "" {
		t.Fatalf("claude screen with unsent draft must not parse model, got %q", got)
	}

	// Claude unframed plain text above an empty input box (not a banner frame).
	claudeUnframed := strings.Join([]string{
		"Someone pasted Claude Code v2.1.330 in logs",
		"GPT-FAKE · 示例",
		"",
		rule,
		"❯ ",
		rule,
		"  ⏵⏵ auto mode on (shift+tab to cycle)",
	}, "\n")
	if got := claudeScreenModel(claudeUnframed); got != "" {
		t.Fatalf("claude unframed plain text misparsed as %q", got)
	}

	// Antigravity screen with unsent draft in input box.
	agyWithDraft := strings.Join([]string{
		rule,
		"> unsent draft in agy",
		rule,
		"? for shortcuts                                         auto · Gemini 4 Neon · high",
	}, "\n")
	if m, e := agyScreenModelEffort(agyWithDraft); m != "" || e != "" {
		t.Fatalf("agy screen with unsent draft must not parse model, got (%q, %q)", m, e)
	}
}

// Review #4 (P2): cmdline parser must skip values of known value-taking options.
func TestFreshModelReview3_CmdlineSkipsOptionValues(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}

	home := t.TempDir()
	cwd := t.TempDir()
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}

	claudeFlags := []string{
		"--system-prompt", "--append-system-prompt", "--settings", "--mcp-config",
		"--add-dir", "--allowedTools", "--disallowedTools", "--permission-mode",
		"--resume", "-r", "--session-id", "--output-format", "--input-format",
	}
	for _, flag := range claudeFlags {
		t.Run("claude skip "+flag, func(t *testing.T) {
			pid, st, done := spawnDummyProc(t, cwd, env, flag, "--model=GPT-FAKE")
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, cwd, home)
			if raw != "" || meta != nil {
				t.Fatalf("claude %s value misparsed as model: raw=%q meta=%+v", flag, raw, meta)
			}
		})
	}

	codexFlags := []string{"-p", "--profile", "-C", "--cd", "-s", "--sandbox", "-a", "--ask-for-approval", "-i", "--image"}
	for _, flag := range codexFlags {
		t.Run("codex skip "+flag, func(t *testing.T) {
			pid, st, done := spawnDummyProc(t, cwd, env, flag, "--model=GPT-FAKE")
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "codex", int64(pid), st, cwd, home)
			if raw != "" || meta != nil {
				t.Fatalf("codex %s value misparsed as model: raw=%q meta=%+v", flag, raw, meta)
			}
		})
	}

	// Codex -c with non-model key whose value looks like --model=... must be ignored.
	t.Run("codex -c non-model ignored", func(t *testing.T) {
		pid, st, done := spawnDummyProc(t, cwd, env, "-c", "note=--model=GPT-FAKE")
		defer done()
		raw, meta := runFreshProcCmdForTest(t, "codex", int64(pid), st, cwd, home)
		if raw != "" || meta != nil {
			t.Fatalf("codex -c non-model misparsed: raw=%q meta=%+v", raw, meta)
		}
	})

	// Explicit --model with disallowed secret value must return empty (NOT fall back to config).
	t.Run("invalid --model does not fall back to config", func(t *testing.T) {
		if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"model":"claude-opus-4-5"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		pid, st, done := spawnDummyProc(t, cwd, env, "--model", "sk-secret-do-not-leak")
		defer done()
		raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, cwd, home)
		if raw != "" || meta != nil {
			t.Fatalf("invalid --model should yield empty (no leak, no config fallback), got raw=%q meta=%+v", raw, meta)
		}
	})
}

// Review #5 (P2): Claude --settings / --setting-sources disables config fallback.
func TestFreshModelReview4_ClaudeSettingsFlagsDisableConfig(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}

	home := t.TempDir()
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"model":"claude-opus-4-5"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"--settings file", []string{"--settings", "/tmp/alt.json"}},
		{"--settings=json", []string{`--settings={"model":"sonnet"}`}},
		{"--setting-sources arg", []string{"--setting-sources", "user"}},
		{"--setting-sources=arg", []string{"--setting-sources=local"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pid, st, done := spawnDummyProc(t, cwd, env, tc.args...)
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, cwd, home)
			if raw != "" || meta != nil {
				t.Fatalf("claude %v should skip config fallback, got raw=%q meta=%+v", tc.args, raw, meta)
			}
		})
	}

	// Explicit --model still takes effect even alongside --settings.
	t.Run("--settings with explicit --model uses cmdline", func(t *testing.T) {
		pid, st, done := spawnDummyProc(t, cwd, env, "--settings", "/tmp/alt.json", "--model", "claude-sonnet-4-5")
		defer done()
		raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, cwd, home)
		if meta == nil || meta.Model != "claude-sonnet-4-5" || meta.ModelSource != "cmdline" {
			t.Fatalf("expected cmdline model despite --settings, got raw=%q meta=%+v", raw, meta)
		}
	})
}

// Review #6 (P2): default config paths use target process's HOME from /proc/<pid>/environ.
func TestFreshModelReview5_TargetProcessHOME(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}

	sshHome := t.TempDir()
	procHome := t.TempDir()
	cwd := t.TempDir()

	// Populate conflicting configs in SSH HOME vs target process HOME.
	for _, p := range []struct {
		path, body string
	}{
		{filepath.Join(sshHome, ".claude", "settings.json"), `{"model":"wrong-ssh-claude"}`},
		{filepath.Join(procHome, ".claude", "settings.json"), `{"model":"claude-opus-4-5"}`},
		{filepath.Join(sshHome, ".codex", "config.toml"), "model = \"wrong-ssh-codex\"\n"},
		{filepath.Join(procHome, ".codex", "config.toml"), "model = \"gpt-5.2-codex\"\n"},
		{filepath.Join(sshHome, ".gemini", "antigravity-cli", "settings.json"), `{"model":"wrong-ssh-agy"}`},
		{filepath.Join(procHome, ".gemini", "antigravity-cli", "settings.json"), `{"model":"gemini-3-pro-preview"}`},
	} {
		if err := os.MkdirAll(filepath.Dir(p.path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p.path, []byte(p.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	procEnv := []string{"HOME=" + procHome, "PATH=" + os.Getenv("PATH")}
	for _, tc := range []struct {
		agent, want string
	}{
		{"claude", "claude-opus-4-5"},
		{"codex", "gpt-5.2-codex"},
		{"agy", "gemini-3-pro-preview"},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			pid, st, done := spawnDummyProc(t, cwd, procEnv)
			defer done()
			raw, meta := runFreshProcCmdForTest(t, tc.agent, int64(pid), st, cwd, sshHome)
			if meta == nil || meta.Model != tc.want || meta.ModelSource != "config" {
				t.Fatalf("%s with proc HOME=%s (ssh HOME=%s): got raw=%q meta=%+v, want %q", tc.agent, procHome, sshHome, raw, meta, tc.want)
			}
			if strings.Contains(raw, procHome) || strings.Contains(raw, sshHome) {
				t.Fatalf("HOME path leaked in output: %q", raw)
			}
		})
	}
}

// Review #7 (P2): cache key includes session ID, screen TTL is 4s, and Corral
// model switch invalidates the process's cache immediately.
func TestFreshModelReview6_CacheKeyTTLAndInvalidation(t *testing.T) {
	if freshMetaTTL != 4*time.Second {
		t.Fatalf("freshMetaTTL = %v, want 4s", freshMetaTTL)
	}
	b1 := &convoBind{Agent: "claude", PID: 100, Start: 200, Session: "11111111-1111-4111-8111-111111111111"}
	b2 := &convoBind{Agent: "claude", PID: 100, Start: 200, Session: "22222222-2222-4222-8222-222222222222"}

	st := &convoState{}
	t0 := time.Now()
	st.setFreshMeta(b1, t0, &convo.Meta{Model: "Opus 5.5", ModelSource: "screen"})

	// Same session within 4s -> cache hit.
	if got, ok := st.cachedFreshMeta(b1, t0.Add(3*time.Second)); !ok || got == nil || got.Model != "Opus 5.5" {
		t.Fatalf("expected cache hit for same session within 4s, got (%+v, %v)", got, ok)
	}
	// Different session ID on same process (/new) -> cache miss.
	if got, ok := st.cachedFreshMeta(b2, t0.Add(1*time.Second)); ok {
		t.Fatalf("expected cache miss on new session ID, got (%+v, %v)", got, ok)
	}
	// Screen source after 4s -> cache miss (must NOT stay cached 30s).
	if got, ok := st.cachedFreshMeta(b1, t0.Add(5*time.Second)); ok {
		t.Fatalf("expected screen cache to expire after 4s, got (%+v, %v)", got, ok)
	}

	// Invalidation via convoStates (as Corral does after model/effort switch)
	// must expire the entry immediately for both the triggering pane and any
	// peer state watching the same (pid, start).
	var cs convoStates
	stA := cs.get("sess1\x00w1:p1")
	defer stA.done()
	stB := cs.get("sess2\x00w1:p1")
	defer stB.done()
	now := time.Now()
	stA.setFreshMeta(b1, now, &convo.Meta{Model: "Opus 5.5", ModelSource: "screen"})
	stB.setFreshMeta(b1, now, &convo.Meta{Model: "Opus 5.5", ModelSource: "screen"})
	if _, ok := stA.cachedFreshMeta(b1, now); !ok {
		t.Fatal("expected hit on stA before invalidation")
	}
	if _, ok := stB.cachedFreshMeta(b1, now); !ok {
		t.Fatal("expected hit on stB before invalidation")
	}
	cs.invalidateFreshMeta("sess1", "w1:p1", b1.PID, b1.Start)
	if got, ok := stA.cachedFreshMeta(b1, time.Now()); ok {
		t.Fatalf("expected cache miss on stA immediately after invalidation, got (%+v, %v)", got, ok)
	}
	if got, ok := stB.cachedFreshMeta(b1, time.Now()); ok {
		t.Fatalf("expected cache miss on peer stB immediately after invalidation, got (%+v, %v)", got, ok)
	}
}
