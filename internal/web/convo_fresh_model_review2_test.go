package web

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Known model family allowlist cross-validated identically between Go
// isValidProcModel and the host Python script (via cmdline --model), including
// Round 3 additions (OpenRouter colon suffixes, chatgpt- family, strict ASCII).
func TestFreshModelReview2_1_KnownModelFamilyAllowlistCrossCheck(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}

	cases := []struct {
		model string
		want  bool
	}{
		// Valid Claude aliases & IDs (case-insensitive, optional [1m])
		{"opus", true},
		{"Opus", true},
		{"sonnet", true},
		{"haiku", true},
		{"opusplan", true},
		{"default", true},
		{"opus[1m]", true},
		{"claude-opus-4-5", true},
		{"claude-sonnet-4-5[1m]", true},
		{"claude-3-5-sonnet-20241022", true},
		{"claude-opus-5-5", true},
		// Valid Bedrock & Vertex styles (NO ARN)
		{"us.anthropic.claude-3-5-sonnet-20241022-v2:0", true},
		{"eu.anthropic.claude-sonnet-4-5-v1:0", true},
		{"apac.anthropic.claude-3-7-sonnet-20250219-v1:0", true},
		{"global.anthropic.claude-opus-4-5-v1:0", true},
		{"anthropic.claude-3-5-sonnet-20241022-v2:0", true},
		{"claude-3-5-sonnet@20241022", true},
		{"claude-sonnet-4-5@20250929[1m]", true},
		// Valid OpenAI / Codex (including chatgpt-*)
		{"gpt-5.2-codex", true},
		{"gpt-5.1-codex-max", true},
		{"gpt-6.1-sol", true},
		{"chatgpt-4o-latest", true},
		{"o3", true},
		{"o4-mini", true},
		{"codex-mini-latest", true},
		// Valid Gemini
		{"gemini-3-pro-preview", true},
		{"gemini-4-neon-high", true},
		// Valid provider-prefixed forms + allowlisted OpenRouter colon suffixes
		{"openrouter/anthropic/claude-sonnet-4.5", true},
		{"openrouter/anthropic/claude-3.7-sonnet:thinking", true},
		{"openrouter/google/gemini-2.0-flash-exp:free", true},
		{"openrouter/openai/gpt-5.2-codex:online", true},
		{"openrouter/openai/chatgpt-4o-latest:nitro", true},
		{"openrouter/anthropic/claude-opus-4-5:beta", true},
		{"openrouter/anthropic/claude-opus-4-5:extended", true},
		{"openrouter/openai/gpt-5.2-codex:floor", true},
		{"anthropic/claude-opus-4-5", true},
		{"openai/gpt-5.2-codex", true},
		{"google/gemini-3-pro-preview", true},

		// Rejected: non-family strings, secrets, URLs, emails, ARNs, bad colon suffixes
		{"ab12CD34ef56GH78", false},
		{"db-prod.corp.internal", false},
		{"alice", false},
		{"root:s3cr3t", false},
		{"gpt-4o:secret", false},
		{"openrouter/openai/gpt-4o:custom", false},
		{"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-3-5-sonnet-20241022-v2:0", false},
		{"arn:aws:bedrock:us-east-1:123456789012:model/anthropic.claude", false},
		{"sk-ant-api03-secret123456", false},
		{"sk_live_secret123456", false},
		{"ghp_secret1234567890", false},
		{"github_pat_11AA22BB33CC", false},
		{"xoxb-12345-67890", false},
		{"AKIAIOSFODNN7EXAMPLE", false},
		{"AIzaSyDummyKey123456", false},
		{"eyJhbGciOiJIUzI1NiJ9.payload", false},
		{"https://api.example.com/v1?token=secret", false},
		{"alice@example.com", false},
		{"gpt-AbCdEfGhIjKlMnOpQrStUvWx", false},
		{"evil/claude-opus-4-5", false},
		{"anthropic/openai/gpt-5.2", false},
		{"claude-", false},
		{"gpt-", false},
		{"chatgpt-", false},
		{"gemini-", false},
		{"o", false},
		{strings.Repeat("a", 200), false},
		// Rejected: non-ASCII Unicode (e.g. Kelvin sign U+212A)
		{"gpt-" + strings.Repeat("\u212a", 23) + "-" + strings.Repeat("\u212a", 23), false},
		{"claude-opus-4-5\u212a", false},
	}

	home := t.TempDir()
	cwd := t.TempDir()
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}

	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			goOK := isValidProcModel(tc.model)
			if goOK != tc.want {
				t.Errorf("Go isValidProcModel(%q) = %v, want %v", tc.model, goOK, tc.want)
			}

			pid, st, done := spawnDummyProc(t, cwd, env, "--model", tc.model)
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, home)
			pyOK := raw != ""
			if pyOK != tc.want {
				t.Errorf("Python host script(%q) accepted=%v (raw=%q), want %v", tc.model, pyOK, raw, tc.want)
			}
			if goOK != pyOK {
				t.Errorf("Go/Python mismatch for %q: go=%v py=%v (raw=%q)", tc.model, goOK, pyOK, raw)
			}
			if tc.want {
				if meta == nil || meta.Model != tc.model || meta.ModelSource != "cmdline" {
					t.Errorf("expected parsed meta.Model=%q/cmdline, got %+v (raw=%q)", tc.model, meta, raw)
				}
			} else if raw != "" || meta != nil {
				t.Errorf("rejected value %q leaked or parsed: raw=%q meta=%+v", tc.model, raw, meta)
			}
		})
	}
}

// Codex screen parsing requires ANSI grey/dim placeholder and rejects plain
// text or uncolored draft mimicking placeholder.
func TestFreshModelReview2_3_CodexScreenRequiresANSIGreyPlaceholder(t *testing.T) {
	reviewDraft := strings.Join([]string{
		"› Ask Codex to do anything",
		"",
		"  GPT-FAKE · 示例",
		"  ? for shortcuts",
	}, "\n")
	if m, e := codexScreenModelEffort(reviewDraft); m != "" || e != "" {
		t.Fatalf("uncolored 4-line review draft must be rejected, got (%q, %q)", m, e)
	}

	reviewDraftColored := strings.Join([]string{
		"\x1b[1m›\x1b[0m Ask Codex to do anything",
		"",
		"  \x1b[38;5;223mGPT-FAKE\x1b[39m · 示例",
		"  \x1b[1m?\x1b[0m for shortcuts",
	}, "\n")
	if m, e := codexScreenModelEffort(reviewDraftColored); m != "" || e != "" {
		t.Fatalf("non-grey typed 'Ask Codex to do anything' must be rejected, got (%q, %q)", m, e)
	}

	realIdleDim := strings.Join([]string{
		"\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m",
		"",
		"  \x1b[38;5;223mGPT-6.1-Sol high\x1b[39m · \x1b[38;5;151m~/cxreal/proj\x1b[39m",
		"  \x1b[1m←\x1b[0m for agents · \x1b[1m?\x1b[0m for shortcuts",
	}, "\n")
	if m, e := codexScreenModelEffort(realIdleDim); m != "GPT-6.1-Sol" || e != "high" {
		t.Fatalf("real idle dim screen should pass, got (%q, %q)", m, e)
	}

	realIdleGrey90 := strings.Join([]string{
		"› \x1b[90mAsk Codex to do anything\x1b[0m",
		"",
		"  GPT-6-Sol medium · ~/proj",
		"  ? for shortcuts",
	}, "\n")
	if m, e := codexScreenModelEffort(realIdleGrey90); m != "GPT-6-Sol" || e != "medium" {
		t.Fatalf("real idle SGR 90 grey screen should pass, got (%q, %q)", m, e)
	}

	plainIdle := strings.Join([]string{
		"› Ask Codex to do anything",
		"",
		"  GPT-6.1-Sol high · ~/proj",
		"  ← for agents · ? for shortcuts",
	}, "\n")
	if m, e := codexScreenModelEffort(plainIdle); m != "" || e != "" {
		t.Fatalf("plain-text codex screen (no ANSI color) must be skipped, got (%q, %q)", m, e)
	}
}

// Optional-value flags (--resume/-r/--debug/-d/--worktree/-w) and short -n flag.
func TestFreshModelReview2_4_CmdlineOptionalResumeAndShortNameFlag(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}

	home := t.TempDir()
	cwd := t.TempDir()
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}

	for _, tc := range []struct {
		name      string
		args      []string
		wantModel string
	}{
		{"--resume --model sonnet", []string{"--resume", "--model", "sonnet"}, "sonnet"},
		{"-r --model haiku", []string{"-r", "--model", "haiku"}, "haiku"},
		{"--resume <id> --model sonnet", []string{"--resume", "sess-123", "--model", "sonnet"}, "sonnet"},
		{"--debug --model sonnet", []string{"--debug", "--model", "sonnet"}, "sonnet"},
		{"-d --model sonnet", []string{"-d", "--model", "sonnet"}, "sonnet"},
		{"--worktree --model haiku", []string{"--worktree", "--model", "haiku"}, "haiku"},
		{"-w --model haiku", []string{"-w", "--model", "haiku"}, "haiku"},
		{"-n short name flag skips value", []string{"-n", "--model=gpt-5.2-codex"}, ""},
		{"-n followed by real --model", []string{"-n", "--model=gpt-5.2-codex", "--model", "sonnet"}, "sonnet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pid, st, done := spawnDummyProc(t, cwd, env, tc.args...)
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, home)
			if tc.wantModel == "" {
				if raw != "" || meta != nil {
					t.Fatalf("claude %v: want empty, got raw=%q meta=%+v", tc.args, raw, meta)
				}
			} else if meta == nil || meta.Model != tc.wantModel || meta.ModelSource != "cmdline" {
				t.Fatalf("claude %v: got raw=%q meta=%+v, want %q/cmdline", tc.args, raw, meta, tc.wantModel)
			}
		})
	}
}
