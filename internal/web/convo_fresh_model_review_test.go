package web

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
)

func runFreshProcCmdForTest(t *testing.T, agent string, pid, start int64, sshHome string) (string, *convo.Meta) {
	t.Helper()
	cmdStr := freshProcModelCommand(agent, pid, start)
	c := exec.Command("sh", "-c", cmdStr)
	c.Env = []string{"HOME=" + sshHome, "PATH=" + os.Getenv("PATH")}
	out, err := c.Output()
	if err != nil {
		t.Fatalf("freshProcModelCommand failed: %v (out=%q)", err, string(out))
	}
	return string(out), parseFreshProcModelOutput(agent, out)
}

// Review: drafts in input box must disable screen model parsing, and Claude
// banner must be recognized only structurally above the input box.
func TestFreshModelReview_ScreenDraftsAndClaudeBanner(t *testing.T) {
	codexMultiDraft := strings.Join([]string{
		"› first line of draft",
		"",
		"  GPT-FAKE · 示例",
	}, "\n")
	if m, e := codexScreenModelEffort(codexMultiDraft); m != "" || e != "" {
		t.Fatalf("codex multi-line draft misparsed as model: (%q, %q)", m, e)
	}

	codexSingleDraft := strings.Join([]string{
		"\x1b[1m›\x1b[0m hello unsent draft",
		"",
		"  GPT-6.1-Sol high · ~/proj",
		"  ← for agents · ? for shortcuts",
	}, "\n")
	if m, e := codexScreenModelEffort(codexSingleDraft); m != "" || e != "" {
		t.Fatalf("codex screen with draft must not parse model: (%q, %q)", m, e)
	}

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

// Review: cmdline parser must skip values of known value-taking options.
func TestFreshModelReview_CmdlineSkipsOptionValues(t *testing.T) {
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
		"--system-prompt", "--append-system-prompt", "--settings", "--setting-sources",
		"--mcp-config", "--add-dir", "--allowedTools", "--disallowedTools",
		"--permission-mode", "--session-id", "--output-format", "--input-format",
		"-n", "--name", "--agent", "--agents", "--fallback-model",
		"--system-prompt-file", "--append-system-prompt-file",
		"--allowed-tools", "--disallowed-tools", "--tools",
		"--permission-prompt-tool", "--json-schema", "--effort",
		"--max-turns", "--max-budget-usd", "--betas", "--plugin-dir",
		"--file", "--debug-file", "--teammate-mode",
	}
	for _, flag := range claudeFlags {
		t.Run("claude skip "+flag, func(t *testing.T) {
			pid, st, done := spawnDummyProc(t, cwd, env, flag, "--model=gpt-5.2-codex")
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, home)
			if raw != "" || meta != nil {
				t.Fatalf("claude %s value misparsed as model: raw=%q meta=%+v", flag, raw, meta)
			}
		})
	}

	codexFlags := []string{"-p", "--profile", "-C", "--cd", "-s", "--sandbox", "-a", "--ask-for-approval", "-i", "--image", "--add-dir", "--local-provider"}
	for _, flag := range codexFlags {
		t.Run("codex skip "+flag, func(t *testing.T) {
			pid, st, done := spawnDummyProc(t, cwd, env, flag, "--model=gpt-5.2-codex")
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "codex", int64(pid), st, home)
			if raw != "" || meta != nil {
				t.Fatalf("codex %s value misparsed as model: raw=%q meta=%+v", flag, raw, meta)
			}
		})
	}

	t.Run("codex -c non-model ignored", func(t *testing.T) {
		pid, st, done := spawnDummyProc(t, cwd, env, "-c", "note=--model=gpt-5.2-codex")
		defer done()
		raw, meta := runFreshProcCmdForTest(t, "codex", int64(pid), st, home)
		if raw != "" || meta != nil {
			t.Fatalf("codex -c non-model misparsed: raw=%q meta=%+v", raw, meta)
		}
	})
}

// Review: cache key includes session ID, screen TTL is 4s, and Corral model
// switch invalidates the process's cache immediately.
func TestFreshModelReview_CacheKeyTTLAndInvalidation(t *testing.T) {
	if freshMetaTTL != 4*time.Second {
		t.Fatalf("freshMetaTTL = %v, want 4s", freshMetaTTL)
	}
	b1 := &convoBind{Agent: "claude", PID: 100, Start: 200, Session: "11111111-1111-4111-8111-111111111111"}
	b2 := &convoBind{Agent: "claude", PID: 100, Start: 200, Session: "22222222-2222-4222-8222-222222222222"}

	st := &convoState{}
	t0 := time.Now()
	st.setFreshMeta(b1, t0, &convo.Meta{Model: "Opus 5.5", ModelSource: "screen"})

	if got, ok := st.cachedFreshMeta(b1, t0.Add(3*time.Second)); !ok || got == nil || got.Model != "Opus 5.5" {
		t.Fatalf("expected cache hit for same session within 4s, got (%+v, %v)", got, ok)
	}
	if got, ok := st.cachedFreshMeta(b2, t0.Add(1*time.Second)); ok {
		t.Fatalf("expected cache miss on new session ID, got (%+v, %v)", got, ok)
	}
	if got, ok := st.cachedFreshMeta(b1, t0.Add(5*time.Second)); ok {
		t.Fatalf("expected screen cache to expire after 4s, got (%+v, %v)", got, ok)
	}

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
