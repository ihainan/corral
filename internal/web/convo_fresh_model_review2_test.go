package web

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Round 2 Review #1 (P1): known model family allowlist, cross-validated
// identically between the host Python script and Go isValidProcModel.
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
		// Valid OpenAI / Codex
		{"gpt-5.2-codex", true},
		{"gpt-5.1-codex-max", true},
		{"gpt-6.1-sol", true},
		{"o3", true},
		{"o4-mini", true},
		{"codex-mini-latest", true},
		// Valid Gemini
		{"gemini-3-pro-preview", true},
		{"gemini-4-neon-high", true},
		// Valid provider-prefixed forms
		{"openrouter/anthropic/claude-sonnet-4.5", true},
		{"openrouter/openai/gpt-5.2-codex", true},
		{"openrouter/google/gemini-3-pro-preview", true},
		{"anthropic/claude-opus-4-5", true},
		{"openai/gpt-5.2-codex", true},
		{"google/gemini-3-pro-preview", true},

		// Rejected: Round 2 review adversarial strings
		{"ab12CD34ef56GH78", false},
		{"db-prod.corp.internal", false},
		{"alice", false},
		{"root:s3cr3t", false},
		{"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-3-5-sonnet-20241022-v2:0", false},
		{"arn:aws:bedrock:us-east-1:123456789012:model/anthropic.claude", false},
		// Rejected: Round 1 fake keys, URLs, emails, long/unknown strings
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
		{"gemini-", false},
		{"o", false},
		{strings.Repeat("a", 200), false},
	}

	home := t.TempDir()
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}

	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			goOK := isValidProcModel(tc.model)
			if goOK != tc.want {
				t.Errorf("Go isValidProcModel(%q) = %v, want %v", tc.model, goOK, tc.want)
			}

			// Cross-check host Python script on the exact same sample via config file.
			cfgBytes, err := json.Marshal(map[string]string{"model": tc.model})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), cfgBytes, 0o600); err != nil {
				t.Fatal(err)
			}
			pid, st, done := spawnDummyProc(t, cwd, env)
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, cwd, home)
			pyOK := raw != ""
			if pyOK != tc.want {
				t.Errorf("Python host script(%q) accepted=%v (raw=%q), want %v", tc.model, pyOK, raw, tc.want)
			}
			if goOK != pyOK {
				t.Errorf("Go/Python mismatch for %q: go=%v py=%v (raw=%q)", tc.model, goOK, pyOK, raw)
			}
			if tc.want {
				if meta == nil || meta.Model != tc.model {
					t.Errorf("expected parsed meta.Model=%q, got %+v (raw=%q)", tc.model, meta, raw)
				}
			} else {
				if raw != "" || meta != nil {
					t.Errorf("rejected value %q leaked or parsed: raw=%q meta=%+v", tc.model, raw, meta)
				}
			}
		})
	}
}

// Round 2 Review #5 (P2): rejected model in higher-priority source MUST stop
// immediately and NEVER fall back to a lower-priority config/top-level model.
func TestFreshModelReview2_2_NoFallbackOnRejectedHigherPriorityModel(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}

	const bedrockARN = "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-3-5-sonnet-20241022-v2:0"

	t.Run("claude project ARN stops fallback to user settings", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(cwd, ".claude"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"model":"sonnet"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, ".claude", "settings.json"), []byte(`{"model":"`+bedrockARN+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		pid, st, done := spawnDummyProc(t, cwd, []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")})
		defer done()
		raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, cwd, home)
		if raw != "" || meta != nil {
			t.Fatalf("project ARN should stop without falling back to user sonnet, got raw=%q meta=%+v", raw, meta)
		}
	})

	t.Run("claude settings.local rejected stops fallback to settings.json", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".claude", "settings.local.json"), []byte(`{"model":"alice"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"model":"opus"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		pid, st, done := spawnDummyProc(t, cwd, []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")})
		defer done()
		raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, cwd, home)
		if raw != "" || meta != nil {
			t.Fatalf("settings.local rejected value should not fall back to settings.json, got raw=%q meta=%+v", raw, meta)
		}
	})

	t.Run("codex profile rejected stops fallback to top-level model", func(t *testing.T) {
		home := t.TempDir()
		cwd := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
			t.Fatal(err)
		}
		tomlDoc := `
profile = "work"
model = "gpt-5.2-codex"

[profiles.work]
model = "db-prod.corp.internal"
`
		if err := os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte(tomlDoc), 0o600); err != nil {
			t.Fatal(err)
		}
		pid, st, done := spawnDummyProc(t, cwd, []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")})
		defer done()
		raw, meta := runFreshProcCmdForTest(t, "codex", int64(pid), st, cwd, home)
		if raw != "" || meta != nil {
			t.Fatalf("codex rejected profile model must not fall back to top-level model, got raw=%q meta=%+v", raw, meta)
		}
	})
}

// Round 2 Review #4 (P2): Codex screen parsing requires ANSI grey/dim
// placeholder and rejects plain text or uncolored draft mimicking placeholder.
func TestFreshModelReview2_3_CodexScreenRequiresANSIGreyPlaceholder(t *testing.T) {
	// Exact 4-line spoofed draft from review #4 (first line NOT grey/dim).
	reviewDraft := strings.Join([]string{
		"› Ask Codex to do anything",
		"",
		"  GPT-FAKE · 示例",
		"  ? for shortcuts",
	}, "\n")
	if m, e := codexScreenModelEffort(reviewDraft); m != "" || e != "" {
		t.Fatalf("uncolored 4-line review draft must be rejected, got (%q, %q)", m, e)
	}

	// Same 4-line spoofed draft with normal white/bold ANSI (still NOT grey/dim).
	reviewDraftColored := strings.Join([]string{
		"\x1b[1m›\x1b[0m Ask Codex to do anything",
		"",
		"  \x1b[38;5;223mGPT-FAKE\x1b[39m · 示例",
		"  \x1b[1m?\x1b[0m for shortcuts",
	}, "\n")
	if m, e := codexScreenModelEffort(reviewDraftColored); m != "" || e != "" {
		t.Fatalf("non-grey typed 'Ask Codex to do anything' must be rejected, got (%q, %q)", m, e)
	}

	// Real idle screen with dim SGR 2 placeholder must pass.
	realIdleDim := strings.Join([]string{
		"\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m",
		"",
		"  \x1b[38;5;223mGPT-6.1-Sol high\x1b[39m · \x1b[38;5;151m~/cxreal/proj\x1b[39m",
		"  \x1b[1m←\x1b[0m for agents · \x1b[1m?\x1b[0m for shortcuts",
	}, "\n")
	if m, e := codexScreenModelEffort(realIdleDim); m != "GPT-6.1-Sol" || e != "high" {
		t.Fatalf("real idle dim screen should pass, got (%q, %q)", m, e)
	}

	// Real idle screen with SGR 90 grey placeholder must pass.
	realIdleGrey90 := strings.Join([]string{
		"› \x1b[90mAsk Codex to do anything\x1b[0m",
		"",
		"  GPT-6-Sol medium · ~/proj",
		"  ? for shortcuts",
	}, "\n")
	if m, e := codexScreenModelEffort(realIdleGrey90); m != "GPT-6-Sol" || e != "medium" {
		t.Fatalf("real idle SGR 90 grey screen should pass, got (%q, %q)", m, e)
	}

	// Plain text (no color available) must be skipped.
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

// Round 2 Review #2 & #3 (P2): --resume/-r optional values & expanded skip list.
func TestFreshModelReview2_4_CmdlineOptionalResumeAndExpandedFlags(t *testing.T) {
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
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{"model":"opus"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}

	// Review #3: --resume / -r without value must NOT swallow following --model or --settings.
	for _, tc := range []struct {
		name      string
		args      []string
		wantModel string
		wantSrc   string
	}{
		{"--resume --model sonnet", []string{"--resume", "--model", "sonnet"}, "sonnet", "cmdline"},
		{"-r --model haiku", []string{"-r", "--model", "haiku"}, "haiku", "cmdline"},
		{"--resume --settings disables config", []string{"--resume", "--settings", "/custom.json"}, "", ""},
		{"-r --setting-sources disables config", []string{"-r", "--setting-sources", "user"}, "", ""},
		{"--resume <id> --model sonnet", []string{"--resume", "sess-123", "--model", "sonnet"}, "sonnet", "cmdline"},
		{"--debug --model sonnet (optional value)", []string{"--debug", "--model", "sonnet"}, "sonnet", "cmdline"},
		{"--worktree --model haiku (optional value)", []string{"--worktree", "--model", "haiku"}, "haiku", "cmdline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pid, st, done := spawnDummyProc(t, cwd, env, tc.args...)
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, cwd, home)
			if tc.wantModel == "" {
				if raw != "" || meta != nil {
					t.Fatalf("claude %v: want empty, got raw=%q meta=%+v", tc.args, raw, meta)
				}
			} else if meta == nil || meta.Model != tc.wantModel || meta.ModelSource != tc.wantSrc {
				t.Fatalf("claude %v: got raw=%q meta=%+v, want %q/%q", tc.args, raw, meta, tc.wantModel, tc.wantSrc)
			}
		})
	}

	// Review #2: --name, --agent, --agents, --fallback-model and other value flags must skip their values.
	for _, flag := range []string{
		"--name", "--agent", "--agents", "--fallback-model",
		"--system-prompt-file", "--append-system-prompt-file",
		"--allowed-tools", "--disallowed-tools", "--tools",
		"--permission-prompt-tool", "--json-schema", "--effort",
		"--max-turns", "--max-budget-usd", "--betas", "--plugin-dir",
		"--file", "--debug-file", "--teammate-mode",
	} {
		t.Run("skip "+flag, func(t *testing.T) {
			pid, st, done := spawnDummyProc(t, cwd, env, flag, "--model=gpt-5.2-codex")
			defer done()
			raw, meta := runFreshProcCmdForTest(t, "claude", int64(pid), st, cwd, home)
			if meta == nil || meta.Model != "opus" || meta.ModelSource != "config" {
				t.Fatalf("claude %s '--model=gpt-5.2-codex' should skip value and use config opus, got raw=%q meta=%+v", flag, raw, meta)
			}
		})
	}
}
