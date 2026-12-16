package web

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/store"
)

func runLaunchInfoScriptLocally(t *testing.T, home, dir, backend, tmuxSock, herdrSock string, checkAgents bool, extraEnv []string) (string, AgentLaunchInfo, bool) {
	t.Helper()
	nonce := "deadbeef01234567"
	cmdStr := agentLaunchInfoCommand(dir, backend, tmuxSock, herdrSock, checkAgents, nonce)
	cmd := exec.Command("sh", "-c", cmdStr)
	env := []string{
		"HOME=" + home,
		"PATH=/usr/local/bin:/usr/bin:/bin",
	}
	env = append(env, extraEnv...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("agentLaunchInfoCommand failed: %v\nout=%s", err, string(out))
	}
	info, ok := parseAgentLaunchInfoOutput(string(out), nonce, backend, nil, 1700000000)
	return string(out), info, ok
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAgentConfigParsingAllCLIs(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	t.Run("claude normal, hierarchy override, env override, missing, default omitted", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}

		// User-level only
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{
			"model": "claude-sonnet-5",
			"effortLevel": "medium",
			"env": {
				"ANTHROPIC_AUTH_TOKEN": "sk-ant-super-secret-token-999",
				"ANTHROPIC_BASE_URL": "https://user:pass123@proxy.example.com/v1"
			}
		}`)
		rawOut, info, ok := runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, nil)
		if !ok {
			t.Fatalf("expected parse ok")
		}
		got := info.Models["claude"]
		if got.Model != "claude-sonnet-5" || got.Effort != "medium" || got.Source != "config" {
			t.Fatalf("claude user config: got %+v", got)
		}
		// Secrets must NEVER appear in stdout or parsed output.
		for _, secret := range []string{"sk-ant-super-secret-token-999", "pass123", "proxy.example.com"} {
			if strings.Contains(rawOut, secret) {
				t.Fatalf("secret %q leaked into script output: %s", secret, rawOut)
			}
		}
		// Go parser agrees
		goRes := readLocalAgentConfigs(home, proj, nil)
		if !reflect.DeepEqual(goRes["claude"], got) {
			t.Fatalf("go vs py mismatch: go=%+v py=%+v", goRes["claude"], got)
		}

		// Project settings.json overrides user settings.json
		// (project effortLevel applies to claude-opus-5-5; only user-level effortLevel is ignored)
		writeTestFile(t, filepath.Join(proj, ".claude", "settings.json"), `{
			"model": "claude-opus-5-5",
			"effortLevel": "high"
		}`)
		_, info, _ = runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, nil)
		if info.Models["claude"].Model != "claude-opus-5-5" || info.Models["claude"].Effort != "high" || info.Models["claude"].EffortSource != "config" || info.Models["claude"].ProjectEffort != "high" {
			t.Fatalf("claude project override: got %+v", info.Models["claude"])
		}

		// Project settings.local.json overrides project settings.json
		// (local effortLevel max also applies to claude-opus-5-5)
		writeTestFile(t, filepath.Join(proj, ".claude", "settings.local.json"), `{
			"model": "opus",
			"effortLevel": "max"
		}`)
		_, info, _ = runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, nil)
		if info.Models["claude"].Model != "claude-opus-5-5" || info.Models["claude"].Effort != "max" || info.Models["claude"].EffortSource != "config" || info.Models["claude"].ProjectEffort != "max" {
			t.Fatalf("claude local override: got %+v", info.Models["claude"])
		}
		goRes = readLocalAgentConfigs(home, proj, nil)
		if !reflect.DeepEqual(goRes["claude"], info.Models["claude"]) {
			t.Fatalf("go claude local override mismatch: go=%+v py=%+v", goRes["claude"], info.Models["claude"])
		}

		// Env var ANTHROPIC_MODEL + CLAUDE_CODE_EFFORT_LEVEL overrides all settings files
		_, info, _ = runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, []string{
			"ANTHROPIC_MODEL=claude-opus-5-5",
			"CLAUDE_CODE_EFFORT_LEVEL=low",
		})
		if info.Models["claude"].Model != "claude-opus-5-5" || info.Models["claude"].Effort != "low" || info.Models["claude"].Source != "env" || info.Models["claude"].ModelEnv != "ANTHROPIC_MODEL" || info.Models["claude"].EffortEnv != "CLAUDE_CODE_EFFORT_LEVEL" {
			t.Fatalf("claude env override: got %+v", info.Models["claude"])
		}
		goRes = readLocalAgentConfigs(home, proj, map[string]string{
			"ANTHROPIC_MODEL":          "claude-opus-5-5",
			"CLAUDE_CODE_EFFORT_LEVEL": "low",
		})
		if !reflect.DeepEqual(goRes["claude"], info.Models["claude"]) {
			t.Fatalf("go env override mismatch: go=%+v py=%+v", goRes["claude"], info.Models["claude"])
		}

		// "model": "default" means the same as not set -> resolves to account-type default Opus 5.5
		homeDef := t.TempDir()
		writeTestFile(t, filepath.Join(homeDef, ".claude", "settings.json"), `{"model": "default", "effortLevel": "default"}`)
		_, info, _ = runLaunchInfoScriptLocally(t, homeDef, homeDef, "", "", "", false, nil)
		gotDef := info.Models["claude"]
		if gotDef.Model != "claude-opus-5-5" || gotDef.Source != "default" || gotDef.Effort != "medium" || gotDef.EffortSource != "model" {
			t.Fatalf("default model/effort should resolve to account-type default, got %+v", gotDef)
		}
		if goDef := readLocalAgentConfigs(homeDef, homeDef, nil)["claude"]; !reflect.DeepEqual(goDef, gotDef) {
			t.Fatalf("go parser default mismatch: go=%+v py=%+v", goDef, gotDef)
		}
	})

	t.Run("codex normal, inline profile, separate profile file, secrets filtered", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "api")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}

		// Base config + inline [profiles.deep] + secret key
		writeTestFile(t, filepath.Join(home, ".codex", "config.toml"), `
model = "gpt-6.1-sol"
model_reasoning_effort = "medium"
profile = "deep"
api_key = "sk-proj-very-secret-codex-key-123456"

[profiles.deep]
model = "gpt-6.3-astra"
model_reasoning_effort = "xhigh"
`)
		rawOut, info, ok := runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, nil)
		if !ok {
			t.Fatalf("expected parse ok")
		}
		got := info.Models["codex"]
		if got.Model != "gpt-6.3-astra" || got.Effort != "xhigh" {
			t.Fatalf("codex inline profile: got %+v", got)
		}
		if strings.Contains(rawOut, "sk-proj-very-secret-codex-key-123456") {
			t.Fatalf("codex secret leaked in output")
		}
		goRes := readLocalAgentConfigs(home, proj, nil)
		if !reflect.DeepEqual(goRes["codex"], got) {
			t.Fatalf("go vs py mismatch: go=%+v py=%+v", goRes["codex"], got)
		}

		// Separate ~/.codex/<profile>.config.toml overrides inline
		writeTestFile(t, filepath.Join(home, ".codex", "deep.config.toml"), `
model = "gpt-6.4-nova"
model_reasoning_effort = "high"
`)
		_, info, _ = runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, nil)
		if info.Models["codex"].Model != "gpt-6.4-nova" || info.Models["codex"].Effort != "high" {
			t.Fatalf("codex profile file override: got %+v", info.Models["codex"])
		}
		goRes = readLocalAgentConfigs(home, proj, nil)
		if goRes["codex"].Model != "gpt-6.4-nova" || goRes["codex"].Effort != "high" {
			t.Fatalf("go codex profile file override: got %+v", goRes["codex"])
		}

		// Missing fields
		homeEmpty := t.TempDir()
		writeTestFile(t, filepath.Join(homeEmpty, ".codex", "config.toml"), `approval_policy = "on-request"`)
		_, info, _ = runLaunchInfoScriptLocally(t, homeEmpty, homeEmpty, "", "", "", false, nil)
		if _, exists := info.Models["codex"]; exists {
			t.Fatalf("codex missing model should be omitted, got %+v", info.Models["codex"])
		}
	})

	t.Run("opencode JSONC global + project override + secrets filtered", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "web")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(home, ".config", "opencode", "opencode.jsonc"), `{
			// Global model config
			"model": "openai/gpt-6.2-sol",
			"provider": {
				"openai": { "apiKey": "sk-opencode-secret-0001" }
			},
			"agent": {
				"build": { "variant": "medium", },
			},
		}`)
		rawOut, info, ok := runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, nil)
		if !ok {
			t.Fatalf("expected parse ok")
		}
		if info.Models["opencode"].Model != "openai/gpt-6.2-sol" || info.Models["opencode"].Effort != "medium" {
			t.Fatalf("opencode global: got %+v", info.Models["opencode"])
		}
		if strings.Contains(rawOut, "sk-opencode-secret-0001") {
			t.Fatalf("opencode secret leaked")
		}
		goRes := readLocalAgentConfigs(home, proj, nil)
		if !reflect.DeepEqual(goRes["opencode"], info.Models["opencode"]) {
			t.Fatalf("go vs py mismatch: go=%+v py=%+v", goRes["opencode"], info.Models["opencode"])
		}

		// Project opencode.json overrides global
		writeTestFile(t, filepath.Join(proj, "opencode.json"), `{
			"agent": {
				"build": {
					"model": "anthropic/claude-opus-5-5",
					"variant": "high"
				}
			}
		}`)
		_, info, _ = runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, nil)
		if info.Models["opencode"].Model != "anthropic/claude-opus-5-5" || info.Models["opencode"].Effort != "high" {
			t.Fatalf("opencode project override: got %+v", info.Models["opencode"])
		}
	})

	t.Run("devin normal, project override, effort split, secrets filtered", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "svc")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(home, ".config", "devin", "config.json"), `{
			"agent": { "model": "swe-2-high" },
			"proxy": "https://tok:devin-secret-xyz@proxy.local"
		}`)
		rawOut, info, ok := runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, nil)
		if !ok {
			t.Fatalf("expected parse ok")
		}
		if info.Models["devin"].Model != "swe-2" || info.Models["devin"].Effort != "high" {
			t.Fatalf("devin user config: got %+v", info.Models["devin"])
		}
		if strings.Contains(rawOut, "devin-secret-xyz") {
			t.Fatalf("devin secret leaked")
		}
		goRes := readLocalAgentConfigs(home, proj, nil)
		if !reflect.DeepEqual(goRes["devin"], info.Models["devin"]) {
			t.Fatalf("go vs py mismatch: go=%+v py=%+v", goRes["devin"], info.Models["devin"])
		}

		// Project local override
		writeTestFile(t, filepath.Join(proj, ".devin", "config.local.json"), `{
			"agent": { "model": "adaptive" }
		}`)
		_, info, _ = runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, nil)
		if info.Models["devin"].Model != "adaptive" {
			t.Fatalf("devin project local override: got %+v", info.Models["devin"])
		}
	})

	t.Run("agy normal, trailing effort split, secrets filtered", func(t *testing.T) {
		home := t.TempDir()
		writeTestFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), `{
			"model": "gemini-4-neon-high",
			"apiKey": "AIzaSySecretAgyKey1234567890"
		}`)
		rawOut, info, ok := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		if !ok {
			t.Fatalf("expected parse ok")
		}
		if info.Models["agy"].Model != "gemini-4-neon" || info.Models["agy"].Effort != "high" {
			t.Fatalf("agy config: got %+v", info.Models["agy"])
		}
		if strings.Contains(rawOut, "AIzaSySecretAgyKey") {
			t.Fatalf("agy secret leaked")
		}
		goRes := readLocalAgentConfigs(home, home, nil)
		if !reflect.DeepEqual(goRes["agy"], info.Models["agy"]) {
			t.Fatalf("go vs py mismatch: go=%+v py=%+v", goRes["agy"], info.Models["agy"])
		}

		// Display name with parenthesized effort
		writeTestFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), `{
			"model": "Gemini 3.8 Flash (Medium)"
		}`)
		_, info, _ = runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		if info.Models["agy"].Model != "Gemini 3.8 Flash" || info.Models["agy"].Effort != "medium" {
			t.Fatalf("agy display paren effort: got %+v", info.Models["agy"])
		}
	})
}

func TestAgentConfigSecuritySizeCapAndSymlinks(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	// A real ~/.claude/settings.json with a long permission list was 72 KB and its model went missing.
	t.Run("reads large but ordinary configs for all CLIs", func(t *testing.T) {
		home := t.TempDir()
		rules := strings.Repeat(`"Bash(go test ./internal/web/...)",`, 8000) + `"Read"` // ~280 KB
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"permissions":{"allow":[`+rules+`]},"model":"fable","effortLevel":"high"}`)
		writeTestFile(t, filepath.Join(home, ".codex", "config.toml"), `model = "gpt-6.3-astra"`+"\n"+strings.Repeat("# trusted project\n", 8000))
		writeTestFile(t, filepath.Join(home, ".config", "opencode", "opencode.json"), `{"permissions":[`+rules+`],"model":"openai/gpt-6"}`)
		writeTestFile(t, filepath.Join(home, ".config", "devin", "config.json"), `{"allow":[`+rules+`],"agent":{"model":"swe-2-high"}}`)
		writeTestFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), `{"allow":[`+rules+`],"model":"gemini-4-neon-high"}`)

		_, info, ok := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		if !ok {
			t.Fatalf("expected parse ok")
		}
		if got := info.Models["claude"]; got.Model != "claude-fable-5-2" || got.Effort != "medium" || got.EffortSource != "model" {
			t.Fatalf("claude: %+v", got)
		}
		goRes := readLocalAgentConfigs(home, home, nil)
		for _, kind := range []string{"claude", "codex", "opencode", "devin", "agy"} {
			if info.Models[kind].Model == "" {
				t.Errorf("%s: model missing from a large config: %+v", kind, info.Models)
			}
			if goRes[kind].Model != info.Models[kind].Model {
				t.Errorf("%s: parsers disagree: %+v vs %+v", kind, goRes[kind], info.Models[kind])
			}
		}
	})

	t.Run("rejects files over 1 MiB for all CLIs", func(t *testing.T) {
		home := t.TempDir()
		pad := strings.Repeat(" ", 1<<20)
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"model":"claude-opus-5-5","pad":"`+pad+`"}`)
		writeTestFile(t, filepath.Join(home, ".codex", "config.toml"), `model = "gpt-6.3-astra"`+"\n# "+pad+"\n")
		writeTestFile(t, filepath.Join(home, ".config", "opencode", "opencode.json"), `{"model":"openai/gpt-6","pad":"`+pad+`"}`)
		writeTestFile(t, filepath.Join(home, ".config", "devin", "config.json"), `{"agent":{"model":"swe-2-high"},"pad":"`+pad+`"}`)
		writeTestFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), `{"model":"gemini-4-neon-high","pad":"`+pad+`"}`)

		_, info, ok := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		if !ok {
			t.Fatalf("expected parse ok")
		}
		if len(info.Models) != 0 {
			t.Fatalf("expected all oversized configs skipped, got %+v", info.Models)
		}
		goRes := readLocalAgentConfigs(home, home, nil)
		if len(goRes) != 0 {
			t.Fatalf("go parser expected all oversized configs skipped, got %+v", goRes)
		}
	})

	t.Run("rejects symlinks pointing outside config directory for all CLIs", func(t *testing.T) {
		outside := t.TempDir()
		outClaude := filepath.Join(outside, "claude.json")
		outCodex := filepath.Join(outside, "codex.toml")
		outOC := filepath.Join(outside, "opencode.json")
		outDevin := filepath.Join(outside, "devin.json")
		outAgy := filepath.Join(outside, "agy.json")
		writeTestFile(t, outClaude, `{"model":"claude-opus-5-5","effortLevel":"high"}`)
		writeTestFile(t, outCodex, `model = "gpt-6.3-astra"`+"\n"+`model_reasoning_effort = "high"`+"\n")
		writeTestFile(t, outOC, `{"model":"openai/gpt-6"}`)
		writeTestFile(t, outDevin, `{"agent":{"model":"swe-2-high"}}`)
		writeTestFile(t, outAgy, `{"model":"gemini-4-neon-high"}`)

		home := t.TempDir()
		links := [][2]string{
			{outClaude, filepath.Join(home, ".claude", "settings.json")},
			{outCodex, filepath.Join(home, ".codex", "config.toml")},
			{outOC, filepath.Join(home, ".config", "opencode", "opencode.json")},
			{outDevin, filepath.Join(home, ".config", "devin", "config.json")},
			{outAgy, filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")},
		}
		for _, pair := range links {
			if err := os.MkdirAll(filepath.Dir(pair[1]), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(pair[0], pair[1]); err != nil {
				t.Fatal(err)
			}
		}

		_, info, ok := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		if !ok {
			t.Fatalf("expected parse ok")
		}
		if len(info.Models) != 0 {
			t.Fatalf("expected external symlinks rejected, got %+v", info.Models)
		}
		goRes := readLocalAgentConfigs(home, home, nil)
		if len(goRes) != 0 {
			t.Fatalf("go parser expected external symlinks rejected, got %+v", goRes)
		}
	})

	t.Run("rejects directory symlink escaping project root", func(t *testing.T) {
		outside := t.TempDir()
		writeTestFile(t, filepath.Join(outside, "settings.json"), `{"model":"claude-opus-5-5"}`)
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(proj, ".claude")); err != nil {
			t.Fatal(err)
		}
		_, info, _ := runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, nil)
		if _, exists := info.Models["claude"]; exists {
			t.Fatalf("expected escaping .claude dir symlink rejected, got %+v", info.Models["claude"])
		}
	})

	t.Run("rejects secret-shaped values placed directly in model field", func(t *testing.T) {
		home := t.TempDir()
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{
			"model": "sk-ant-api03-1234567890abcdef",
			"effortLevel": "Bearer secret"
		}`)
		writeTestFile(t, filepath.Join(home, ".codex", "config.toml"), `
model = "https://user:secret@api.example.com/v1"
model_reasoning_effort = "sk-12345"
`)
		rawOut, info, _ := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		if len(info.Models) != 0 {
			t.Fatalf("expected secret-shaped model values rejected, got %+v", info.Models)
		}
		for _, tok := range []string{"sk-ant-api03", "api.example.com", "Bearer"} {
			if strings.Contains(rawOut, tok) {
				t.Fatalf("secret token %q leaked in stdout", tok)
			}
		}
	})
}

func TestAgentPreflightChecks(t *testing.T) {
	home := t.TempDir()
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Create fake claude and herdr executables (never invoked, only checked via command -v / -x).
	for _, name := range []string{"claude", "herdr"} {
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	okDir := filepath.Join(home, "api")
	if err := os.MkdirAll(okDir, 0o755); err != nil {
		t.Fatal(err)
	}
	notDirFile := filepath.Join(home, "plainfile")
	writeTestFile(t, notDirFile, "hello")

	// 1. Existing dir + installed claude + missing codex
	_, info, ok := runLaunchInfoScriptLocally(t, home, "~/api", "", "", "", true, nil)
	if !ok {
		t.Fatalf("expected parse ok")
	}
	if !info.Preflight.DirOK || info.Preflight.DirError != "" {
		t.Fatalf("expected dir ok, got %+v", info.Preflight)
	}
	if info.Preflight.Agents["claude"] != store.CapInstalled {
		t.Fatalf("expected claude installed, got %+v", info.Preflight.Agents)
	}
	if info.Preflight.Agents["codex"] != store.CapMissing {
		t.Fatalf("expected codex missing, got %+v", info.Preflight.Agents)
	}

	// 2. Missing dir
	_, info, _ = runLaunchInfoScriptLocally(t, home, "~/does-not-exist", "", "", "", false, nil)
	if info.Preflight.DirOK || info.Preflight.DirError != "not_found" {
		t.Fatalf("expected dir not_found, got %+v", info.Preflight)
	}

	// 3. Path is regular file (not a directory)
	_, info, _ = runLaunchInfoScriptLocally(t, home, notDirFile, "", "", "", false, nil)
	if info.Preflight.DirOK || info.Preflight.DirError != "not_dir" {
		t.Fatalf("expected dir not_dir, got %+v", info.Preflight)
	}

	// 4. Unaccessible directory (chmod 0000) when not root
	if os.Geteuid() != 0 {
		lockedDir := filepath.Join(home, "locked")
		if err := os.MkdirAll(lockedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(lockedDir, 0o000); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(lockedDir, 0o755)
		_, info, _ = runLaunchInfoScriptLocally(t, home, lockedDir, "", "", "", false, nil)
		if info.Preflight.DirOK || info.Preflight.DirError != "not_accessible" {
			t.Fatalf("expected dir not_accessible, got %+v", info.Preflight)
		}
	}

	// 5. Backend herdr unavailable when socket path does not exist
	_, info, _ = runLaunchInfoScriptLocally(t, home, okDir, "herdr", "", filepath.Join(home, "no.sock"), false, nil)
	if info.Preflight.BackendOK || info.Preflight.BackendError != "herdr_unavailable" {
		t.Fatalf("expected herdr_unavailable, got %+v", info.Preflight)
	}

	// 6. Backend tmux unavailable when tmux missing on restricted PATH
	_, info, _ = runLaunchInfoScriptLocally(t, home, okDir, "tmux", "corral-nonexistent-sock", "", false, nil)
	if info.Preflight.BackendOK || info.Preflight.BackendError != "tmux_unavailable" {
		t.Fatalf("expected tmux_unavailable, got %+v", info.Preflight)
	}
}

func TestHostAgentCapsFreshness(t *testing.T) {
	now := time.Unix(1700001000, 0)
	full := map[string]string{
		"claude":   store.CapInstalled,
		"codex":    store.CapMissing,
		"opencode": store.CapMissing,
		"agy":      store.CapInstalled,
		"devin":    store.CapMissing,
	}
	if _, fresh := hostAgentCapsFresh(&store.HostCapabilities{Agents: full, CheckedAt: now.Add(-2 * time.Minute).Unix()}, now); !fresh {
		t.Fatalf("expected 2m-old full capabilities to be fresh")
	}
	if _, fresh := hostAgentCapsFresh(&store.HostCapabilities{Agents: full, CheckedAt: now.Add(-10 * time.Minute).Unix()}, now); fresh {
		t.Fatalf("expected 10m-old capabilities to be stale")
	}
	partial := map[string]string{"claude": store.CapInstalled, "codex": store.CapUnknown}
	if _, fresh := hostAgentCapsFresh(&store.HostCapabilities{Agents: partial, CheckedAt: now.Unix()}, now); fresh {
		t.Fatalf("expected partial/unknown capabilities to be stale")
	}
}

func TestAgentLaunchInfoAndPreflightHTTP(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	hd := newFakeHerdr(t)
	root := t.TempDir()
	apiDir := filepath.Join(root, "api")
	if err := os.MkdirAll(apiDir, 0o755); err != nil {
		t.Fatal(err)
	}

	nonceOf := func(cmd string) string {
		idx := strings.Index(cmd, " corral '")
		if idx < 0 {
			return ""
		}
		rest := cmd[idx+len(" corral '"):]
		end := strings.IndexByte(rest, '\'')
		if end <= 0 {
			return ""
		}
		return rest[:end]
	}

	var (
		mu         sync.Mutex
		calls      atomic.Int32
		dirResp    = "ok"
		codexState = "missing"
		failExec   = false
	)
	sessID := herdrExecEnv(t, h, adm, hd, root, func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "raw_dir=$2") {
			calls.Add(1)
			mu.Lock()
			d := dirResp
			cx := codexState
			fail := failExec
			mu.Unlock()
			if fail {
				return sshExecReply("", 1)
			}
			n := nonceOf(cmd)
			var b strings.Builder
			b.WriteString(n + " dir=" + d + "\n")
			b.WriteString(n + " agent_claude=installed\n")
			b.WriteString(n + " agent_codex=" + cx + "\n")
			b.WriteString(n + " agent_opencode=missing\n")
			b.WriteString(n + " agent_agy=installed\n")
			b.WriteString(n + " agent_devin=missing\n")
			b.WriteString(n + " backend=ok\n")
			b.WriteString(n + " model_claude=claude-opus-5-5\n")
			b.WriteString(n + " effort_claude=high\n")
			b.WriteString(n + " src_claude=config\n")
			b.WriteString(n + " done=1\n")
			return sshExecReply(b.String(), 0)
		}
		return nil
	})

	// 1. GET /api/sessions/{id}/agent-launch-info returns models + preflight and caches for 60s
	r := adm.do("GET", "/api/sessions/"+sessID+"/agent-launch-info?dir=%2Fwork%2Fapi", nil)
	mustStatus(t, r, http.StatusOK, "agent-launch-info")
	var got AgentLaunchInfo
	if err := json.Unmarshal(r.Body, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Models["claude"].Model != "claude-opus-5-5" || got.Models["claude"].Effort != "high" {
		t.Fatalf("models = %+v", got.Models)
	}
	if !got.Preflight.DirOK || got.Preflight.Agents["codex"] != "missing" {
		t.Fatalf("preflight = %+v", got.Preflight)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 remote call, got %d", calls.Load())
	}

	// Second call within 60s hits cache (no extra SSH exec)
	r2 := adm.do("GET", "/api/sessions/"+sessID+"/agent-launch-info?dir=%2Fwork%2Fapi", nil)
	mustStatus(t, r2, http.StatusOK, "agent-launch-info cached")
	if calls.Load() != 1 {
		t.Fatalf("expected cached hit (still 1 call), got %d", calls.Load())
	}

	// 2. POST /api/sessions/{id}/agents/preflight reuses cache and blocks missing agent
	pr := adm.do("POST", "/api/sessions/"+sessID+"/agents/preflight", map[string]any{
		"dir":  "/work/api",
		"kind": "codex",
	})
	mustStatus(t, pr, http.StatusOK, "preflight missing codex")
	pj := pr.json()
	if pj["ok"] != false || pj["reason"] != "agent_not_installed" {
		t.Fatalf("expected agent_not_installed, got %+v", pj)
	}

	// Installed agent passes preflight
	prOK := adm.do("POST", "/api/sessions/"+sessID+"/agents/preflight", map[string]any{
		"dir":  "/work/api",
		"kind": "claude",
	})
	mustStatus(t, prOK, http.StatusOK, "preflight ok claude")
	if prOK.json()["ok"] != true {
		t.Fatalf("expected ok=true, got %+v", prOK.json())
	}

	// Missing directory fails preflight with dir_not_found
	mu.Lock()
	dirResp = "not_found"
	mu.Unlock()
	prDir := adm.do("POST", "/api/sessions/"+sessID+"/agents/preflight", map[string]any{
		"dir":     "/work/missing",
		"kind":    "claude",
		"refresh": true,
	})
	mustStatus(t, prDir, http.StatusOK, "preflight missing dir")
	if prDir.json()["ok"] != false || prDir.json()["reason"] != "dir_not_found" {
		t.Fatalf("expected dir_not_found, got %+v", prDir.json())
	}

	// Preflight exec failure degrades gracefully (ok=true, skipped=true) without blocking launch
	mu.Lock()
	failExec = true
	mu.Unlock()
	prFail := adm.do("POST", "/api/sessions/"+sessID+"/agents/preflight", map[string]any{
		"dir":     "/work/neterr",
		"kind":    "claude",
		"refresh": true,
	})
	mustStatus(t, prFail, http.StatusOK, "preflight network failure")
	if prFail.json()["ok"] != true || prFail.json()["skipped"] != true {
		t.Fatalf("expected graceful skip on preflight failure, got %+v", prFail.json())
	}

	// 3. Launching kind="terminal" in herdr creates a workspace in apiDir without starting an agent
	tr := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
		"dir":  apiDir,
		"kind": "terminal",
		"key":  "term-launch-key-0001",
	})
	mustStatus(t, tr, http.StatusOK, "terminal launch")
	tj := tr.json()
	if tj["terminal"] != true || tj["workspace"] == "" || tj["pane"] == "" {
		t.Fatalf("unexpected terminal launch response: %+v", tj)
	}

	// 4. Launching into a missing directory returns 400 bad_folder with reason="not_found"
	missingDir := filepath.Join(root, "does-not-exist-dir")
	mr := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
		"dir":  missingDir,
		"kind": "claude",
		"key":  "missing-dir-key-0001",
	})
	mustStatus(t, mr, http.StatusBadRequest, "missing dir launch")
	mj := mr.json()
	mExtra, _ := mj["extra"].(map[string]any)
	if mj["error"] != "bad_folder" || mExtra["reason"] != "not_found" {
		t.Fatalf("expected bad_folder/not_found, got %+v", mj)
	}

	// 5. Launching into a regular file (not a directory) returns 400 bad_folder with reason="not_dir"
	notDirFile := filepath.Join(root, "not-a-dir.txt")
	if err := os.WriteFile(notDirFile, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	nr := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
		"dir":  notDirFile,
		"kind": "claude",
		"key":  "not-dir-key-0001",
	})
	mustStatus(t, nr, http.StatusBadRequest, "not_dir launch")
	nj := nr.json()
	nExtra, _ := nj["extra"].(map[string]any)
	if nj["error"] != "bad_folder" || nExtra["reason"] != "not_dir" {
		t.Fatalf("expected bad_folder/not_dir, got %+v", nj)
	}
}

func TestAgentPreflightWithoutPython3(t *testing.T) {
	home := t.TempDir()
	fakeBin := t.TempDir()
	projDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	notDirFile := filepath.Join(home, "file.txt")
	if err := os.WriteFile(notDirFile, []byte("plain"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Write a valid Claude settings file so we prove models are omitted when python3 is absent.
	writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"model":"claude-opus-5-5","effortLevel":"high"}`)

	// Symlink POSIX sh into fakeBin so `sh -c ...` runs with PATH containing ONLY fakeBin (no python3).
	if err := os.Symlink("/bin/sh", filepath.Join(fakeBin, "sh")); err != nil {
		t.Fatal(err)
	}
	// Fake executable binaries for claude and herdr only; NO python3 in PATH.
	for _, name := range []string{"claude", "herdr"} {
		p := filepath.Join(fakeBin, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Fake login shell that prints only our restricted PATH (so host /usr/bin/python3 is never added).
	fakeShell := filepath.Join(fakeBin, "fake-login-sh")
	if err := os.WriteFile(fakeShell, []byte("#!/bin/sh\necho '"+fakeBin+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Ensure /usr/local/bin/python3 is not shadowing our no-python3 test on hosts that install it there.
	if _, err := os.Stat("/usr/local/bin/python3"); err == nil {
		t.Skip("host has /usr/local/bin/python3 which agentSupplementPathBody appends")
	}

	runNoPy := func(dir, backend, hsock string) AgentLaunchInfo {
		t.Helper()
		const nonce = "nopy9988"
		cmdStr := agentLaunchInfoCommand(dir, backend, "", hsock, true, nonce)
		// Run with /bin/sh directly and PATH containing ONLY fakeBin (no python3).
		c := exec.Command("/bin/sh", "-c", "PATH="+fakeBin+"; export PATH; "+cmdStr)
		c.Env = []string{
			"HOME=" + home,
			"PATH=" + fakeBin,
			"SHELL=" + fakeShell,
		}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("agentLaunchInfoCommand without python3 failed: %v\nout=%s", err, string(out))
		}
		info, ok := parseAgentLaunchInfoOutput(string(out), nonce, backend, nil, 1700000100)
		if !ok {
			t.Fatalf("parseAgentLaunchInfoOutput returned ok=false, out=%s", string(out))
		}
		return info
	}

	// 1. Existing dir + installed claude + missing others + herdr available (without socket check)
	info := runNoPy(projDir, "herdr", "")
	if info.Preflight.PreflightFailed {
		t.Fatalf("preflight should succeed without python3, got %+v", info.Preflight)
	}
	if !info.Preflight.DirOK || info.Preflight.DirError != "" {
		t.Fatalf("expected dir ok without python3, got %+v", info.Preflight)
	}
	if !info.Preflight.BackendOK || info.Preflight.BackendError != "" {
		t.Fatalf("expected herdr backend ok without python3, got %+v", info.Preflight)
	}
	if info.Preflight.Agents["claude"] != store.CapInstalled {
		t.Fatalf("expected claude installed without python3, got %+v", info.Preflight.Agents)
	}
	for _, missing := range []string{"codex", "opencode", "agy", "devin"} {
		if info.Preflight.Agents[missing] != store.CapMissing {
			t.Fatalf("expected %s missing without python3, got %+v", missing, info.Preflight.Agents)
		}
	}
	if len(info.Models) != 0 {
		t.Fatalf("expected models silently omitted without python3, got %+v", info.Models)
	}

	// 2. Missing directory detected without python3
	miss := runNoPy(filepath.Join(home, "no-such-dir"), "herdr", "")
	if miss.Preflight.DirOK || miss.Preflight.DirError != "not_found" {
		t.Fatalf("expected dir not_found without python3, got %+v", miss.Preflight)
	}

	// 3. Regular file (not a directory) detected without python3
	nd := runNoPy(notDirFile, "herdr", "")
	if nd.Preflight.DirOK || nd.Preflight.DirError != "not_dir" {
		t.Fatalf("expected dir not_dir without python3, got %+v", nd.Preflight)
	}

	// 4. Missing tmux backend detected without python3
	noTmux := runNoPy(projDir, "tmux", "")
	if noTmux.Preflight.BackendOK || noTmux.Preflight.BackendError != "tmux_unavailable" {
		t.Fatalf("expected tmux_unavailable without python3, got %+v", noTmux.Preflight)
	}
}

func TestReview4Finding2StaleCapsPreflightFailedDoesNotBlock(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	hd := newFakeHerdr(t)
	root := t.TempDir()

	sessID := herdrExecEnv(t, h, adm, hd, root, func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "raw_dir=$2") {
			// Simulate SSH timeout / exec failure
			return sshExecReply("", 1)
		}
		return nil
	})
	rHosts := adm.do("GET", "/api/hosts", nil)
	mustStatus(t, rHosts, http.StatusOK, "list hosts")
	var hostList []struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(rHosts.Body, &hostList); err != nil || len(hostList) == 0 {
		t.Fatalf("hosts list: %v (%s)", err, string(rHosts.Body))
	}
	hostID := hostList[0].ID
	rMe := adm.do("GET", "/api/me", nil)
	mustStatus(t, rMe, http.StatusOK, "me")
	ownerID := int64(rMe.json()["id"].(float64))
	// Persist stale host capabilities (>5m old) marking codex as missing.
	staleAt := time.Now().Add(-10 * time.Minute).Unix()
	staleCaps := &store.HostCapabilities{
		Herdr:     store.CapInstalled,
		CheckedAt: staleAt,
		Agents: map[string]string{
			"claude":   store.CapInstalled,
			"codex":    store.CapMissing,
			"opencode": store.CapMissing,
			"agy":      store.CapInstalled,
			"devin":    store.CapMissing,
		},
	}
	if err := h.srv.store.SaveHostCapabilities(t.Context(), ownerID, hostID, staleCaps); err != nil {
		t.Fatal(err)
	}

	// GET /agent-launch-info fails -> must NOT return stale missing agents!
	r := adm.do("GET", "/api/sessions/"+sessID+"/agent-launch-info?dir=%2Fwork%2Fapi", nil)
	mustStatus(t, r, http.StatusOK, "stale caps + preflight fail")
	var got AgentLaunchInfo
	if err := json.Unmarshal(r.Body, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !got.Preflight.PreflightFailed {
		t.Fatalf("expected PreflightFailed=true, got %+v", got.Preflight)
	}
	if got.Preflight.Agents["codex"] == store.CapMissing {
		t.Fatalf("stale cached missing agent leaked on failed preflight: %+v", got.Preflight.Agents)
	}

	// POST /agents/preflight must also degrade gracefully (ok=true, skipped=true)
	pr := adm.do("POST", "/api/sessions/"+sessID+"/agents/preflight", map[string]any{
		"dir":  "/work/api",
		"kind": "codex",
	})
	mustStatus(t, pr, http.StatusOK, "preflight codex degraded")
	if pr.json()["ok"] != true || pr.json()["skipped"] != true {
		t.Fatalf("expected ok=true skipped=true, got %+v", pr.json())
	}
}

func TestReview4Finding3PartialPreflightNotCached(t *testing.T) {
	// 1. Direct parser test: output with dir=ok but missing done=1 must return ok=false
	const nonce = "part1234"
	if info, ok := parseAgentLaunchInfoOutput(nonce+" dir=ok\n", nonce, "herdr", nil, 1700000000); ok {
		t.Fatalf("expected ok=false for truncated output without done=1, got %+v", info)
	}

	// 2. HTTP test: truncated SSH output must return PreflightFailed=true and MUST NOT cache
	h := newHarness(t)
	adm := h.admin()
	hd := newFakeHerdr(t)
	root := t.TempDir()

	var calls atomic.Int32
	sessID := herdrExecEnv(t, h, adm, hd, root, func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "raw_dir=$2") {
			calls.Add(1)
			idx := strings.Index(cmd, " corral '")
			n := ""
			if idx >= 0 {
				rest := cmd[idx+len(" corral '"):]
				if end := strings.IndexByte(rest, '\''); end > 0 {
					n = rest[:end]
				}
			}
			// Truncated output before backend=... and done=1
			return sshExecReply(n+" dir=ok\n", 0)
		}
		return nil
	})

	r1 := adm.do("GET", "/api/sessions/"+sessID+"/agent-launch-info?dir=%2Fwork%2Fapi", nil)
	mustStatus(t, r1, http.StatusOK, "truncated launch info 1")
	var got1 AgentLaunchInfo
	if err := json.Unmarshal(r1.Body, &got1); err != nil {
		t.Fatal(err)
	}
	if !got1.Preflight.PreflightFailed {
		t.Fatalf("expected PreflightFailed=true on truncated output, got %+v", got1.Preflight)
	}

	// Second call must NOT hit cache (calls must become 2)
	r2 := adm.do("GET", "/api/sessions/"+sessID+"/agent-launch-info?dir=%2Fwork%2Fapi", nil)
	mustStatus(t, r2, http.StatusOK, "truncated launch info 2")
	if calls.Load() != 2 {
		t.Fatalf("truncated preflight output was cached! expected 2 SSH calls, got %d", calls.Load())
	}
}

func TestReview4Finding4PlainShellSessionPreflight(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	root := t.TempDir()
	srv := h.sshServer(root)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "raw_dir=$2") {
			idx := strings.Index(cmd, " corral '")
			n := ""
			if idx >= 0 {
				rest := cmd[idx+len(" corral '"):]
				if end := strings.IndexByte(rest, '\''); end > 0 {
					n = rest[:end]
				}
			}
			return sshExecReply(n+" dir=ok\n"+n+" agent_claude=installed\n"+n+" done=1\n", 0)
		}
		return nil
	})

	rHost := adm.do("POST", "/api/hosts", map[string]any{
		"name": "plain-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create plain host")
	hostID := int64(rHost.json()["id"].(float64))

	rSess := adm.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID, "cols": 80, "rows": 24,
		"open": map[string]any{"kind": "shell"},
	})
	mustStatus(t, rSess, http.StatusCreated, "open plain shell session")
	sessID := rSess.json()["id"].(string)

	// GET /agent-launch-info on plain shell must report BackendOK=false (no_mux)
	ri := adm.do("GET", "/api/sessions/"+sessID+"/agent-launch-info?dir=%2Fwork", nil)
	mustStatus(t, ri, http.StatusOK, "launch info on plain shell")
	var got AgentLaunchInfo
	if err := json.Unmarshal(ri.Body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Preflight.BackendOK || got.Preflight.BackendError != "no_mux" {
		t.Fatalf("expected BackendOK=false BackendError=no_mux on plain shell, got %+v", got.Preflight)
	}

	// POST /agents/preflight for claude on plain shell must report ok=false, reason=no_mux
	rp := adm.do("POST", "/api/sessions/"+sessID+"/agents/preflight", map[string]any{
		"dir":  "/work",
		"kind": "claude",
	})
	mustStatus(t, rp, http.StatusOK, "preflight claude on plain shell")
	pj := rp.json()
	if pj["ok"] != false || pj["reason"] != "no_mux" {
		t.Fatalf("expected ok=false reason=no_mux on plain shell, got %+v", pj)
	}
}

func TestReview4Finding7HerdrTerminalIdempotentReplay(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	hd := newFakeHerdr(t)
	root := t.TempDir()
	apiDir := filepath.Join(root, "api")
	if err := os.MkdirAll(apiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessID := herdrExecEnv(t, h, adm, hd, root, nil)

	const idemKey = "herdr-term-replay-key-0001"
	r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
		"dir":  apiDir,
		"kind": "terminal",
		"key":  idemKey,
	})
	mustStatus(t, r1, http.StatusOK, "initial terminal launch")
	j1 := r1.json()
	if j1["terminal"] != true || j1["pane"] == "" {
		t.Fatalf("unexpected initial response: %+v", j1)
	}

	// Simulate the created plain-shell pane living in herdr (agent == "").
	hd.mu.Lock()
	hd.panes = append(hd.panes, map[string]any{
		"pane_id": j1["pane"], "workspace_id": j1["workspace"], "terminal_id": "t9", "agent": "", "cwd": apiDir,
	})
	hd.mu.Unlock()

	// Replay with same idempotency key while plain shell pane (Agent == "") is still alive in herdr
	r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
		"dir":  apiDir,
		"kind": "terminal",
		"key":  idemKey,
	})
	mustStatus(t, r2, http.StatusOK, "idempotent replay of live herdr terminal must return 200 not 410 gone")
	j2 := r2.json()
	if j2["terminal"] != true || j2["pane"] != j1["pane"] {
		t.Fatalf("replay payload mismatch: got %+v, want pane=%v", j2, j1["pane"])
	}

	// /agents/check with the same key must also report status="found"
	rc := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{"key": idemKey})
	mustStatus(t, rc, http.StatusOK, "agents/check live herdr terminal")
	if rc.json()["status"] != "found" {
		t.Fatalf("expected status=found, got %+v", rc.json())
	}

	// Once the shell pane actually exits, replay must return 410 gone
	hd.mu.Lock()
	hd.panes = nil
	hd.mu.Unlock()
	r3 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
		"dir":  apiDir,
		"kind": "terminal",
		"key":  idemKey,
	})
	mustStatus(t, r3, http.StatusGone, "idempotent replay after terminal pane exits must return 410 gone")
}

func TestReview4Finding13LoginShellClaudeEnvOverride(t *testing.T) {
	home := t.TempDir()
	fakeBin := t.TempDir()
	projDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"model":"claude-opus-5-5","effortLevel":"medium"}`)

	// Fake login shell simulating ~/.bash_profile exporting ANTHROPIC_MODEL & CLAUDE_CODE_EFFORT_LEVEL
	// when invoked with -lc (which non-login SSH exec does NOT inherit in its parent environment).
	fakeBash := filepath.Join(fakeBin, "bash")
	fakeBashScript := `#!/bin/sh
export ANTHROPIC_MODEL="claude-sonnet-4-6"
export CLAUDE_CODE_EFFORT_LEVEL="max"
shift
exec /bin/sh -c "$1"
`
	if err := os.WriteFile(fakeBash, []byte(fakeBashScript), 0o755); err != nil {
		t.Fatal(err)
	}

	const nonce = "envlogin1234"
	cmdStr := agentLaunchInfoCommand(projDir, "herdr", "", "", false, nonce)
	c := exec.Command("/bin/sh", "-c", cmdStr)
	// Parent SSH environment intentionally does NOT contain ANTHROPIC_MODEL or CLAUDE_CODE_EFFORT_LEVEL.
	c.Env = []string{
		"HOME=" + home,
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"SHELL=" + fakeBash,
	}
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("cmd failed: %v\nout=%s", err, string(out))
	}
	info, ok := parseAgentLaunchInfoOutput(string(out), nonce, "herdr", nil, 1700000200)
	if !ok {
		t.Fatalf("parse failed, out=%s", string(out))
	}
	got := info.Models["claude"]
	if got.Model != "claude-sonnet-4-6" || got.Effort != "max" || got.Source != "env" {
		t.Fatalf("expected login-shell Claude env override (claude-sonnet-4-6 / max / env), got %+v\nout=%s", got, string(out))
	}
}

func TestReview6P3_5SingleLoginShellAndSlowProfileFallback(t *testing.T) {
	t.Run("merges PATH and Claude env into one login shell so 1.6s profile finishes within 3s", func(t *testing.T) {
		home := t.TempDir()
		fakeBin := t.TempDir()
		loginExtraBin := t.TempDir()
		projDir := filepath.Join(home, "proj")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"model":"claude-opus-5-5","effortLevel":"medium"}`)
		if err := os.WriteFile(filepath.Join(loginExtraBin, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		countFile := filepath.Join(home, "shell_calls.log")
		fakeBash := filepath.Join(fakeBin, "bash")
		fakeBashScript := "#!/bin/sh\n" +
			"echo call >> " + countFile + "\n" +
			"sleep 1.2\n" +
			"export PATH=\"" + loginExtraBin + ":$PATH\"\n" +
			"export ANTHROPIC_MODEL=\"claude-sonnet-4-6\"\n" +
			"export CLAUDE_CODE_EFFORT_LEVEL=\"high\"\n" +
			"shift\n" +
			"exec /bin/sh -c \"$1\"\n"
		if err := os.WriteFile(fakeBash, []byte(fakeBashScript), 0o755); err != nil {
			t.Fatal(err)
		}

		const nonce = "p35single123"
		cmdStr := agentLaunchInfoCommand(projDir, "herdr", "", "", true, nonce)
		ctx, cancel := context.WithTimeout(t.Context(), 2300*time.Millisecond)
		defer cancel()
		c := exec.CommandContext(ctx, "/bin/sh", "-c", cmdStr)
		c.Env = []string{
			"HOME=" + home,
			"PATH=/usr/local/bin:/usr/bin:/bin",
			"SHELL=" + fakeBash,
		}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("merged single login shell should finish within 2.3s (1.2s profile), got err=%v\nout=%s", err, string(out))
		}
		rawCalls, _ := os.ReadFile(countFile)
		calls := len(strings.Fields(string(rawCalls)))
		if calls != 1 {
			t.Fatalf("expected exactly 1 login shell invocation, got %d", calls)
		}
		info, ok := parseAgentLaunchInfoOutput(string(out), nonce, "herdr", nil, 1700000300)
		if !ok {
			t.Fatalf("parse failed: out=%s", string(out))
		}
		if !info.Preflight.DirOK || info.Preflight.Agents["claude"] != store.CapInstalled {
			t.Fatalf("expected dir ok and claude installed via login PATH, got %+v", info.Preflight)
		}
		got := info.Models["claude"]
		if got.Model != "claude-sonnet-4-6" || got.Effort != "high" || got.Source != "env" {
			t.Fatalf("expected login-shell Claude env override, got %+v", got)
		}
	})

	t.Run("timed-out login shell preserves dir/CLI/backend checks and marks Claude env unknown", func(t *testing.T) {
		home := t.TempDir()
		fakeBin := t.TempDir()
		projDir := filepath.Join(home, "proj")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"model":"claude-opus-5-5","effortLevel":"medium"}`)
		fakeBash := filepath.Join(fakeBin, "bash")
		// Simulate a hung/very slow login profile (5s) that exceeds login shell timeout.
		fakeBashScript := "#!/bin/sh\nsleep 5\nshift\nexec /bin/sh -c \"$1\"\n"
		if err := os.WriteFile(fakeBash, []byte(fakeBashScript), 0o755); err != nil {
			t.Fatal(err)
		}

		const nonce = "p35slow12345"
		cmdStr := agentLaunchInfoCommand(projDir, "herdr", "", "", true, nonce)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, "/bin/sh", "-c", cmdStr)
		c.Env = []string{
			"HOME=" + home,
			"PATH=/usr/local/bin:/usr/bin:/bin",
			"SHELL=" + fakeBash,
			// Parent env has stale value; on login-shell timeout it must NOT be treated as authoritative.
			"ANTHROPIC_MODEL=stale-parent-model",
		}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("command should complete within 3s even with 5s hung login shell, got err=%v\nout=%s", err, string(out))
		}
		info, ok := parseAgentLaunchInfoOutput(string(out), nonce, "herdr", nil, 1700000301)
		if !ok || info.Preflight.PreflightFailed || !info.Preflight.DirOK {
			t.Fatalf("expected completed dir/CLI/backend checks preserved on login-shell timeout, got ok=%v info=%+v\nout=%s", ok, info, string(out))
		}
		if !info.ClaudeEnvUnknown || !strings.Contains(string(out), nonce+" claude_env_unknown=1") {
			t.Fatalf("expected ClaudeEnvUnknown=true when login shell timed out, info=%+v out=%s", info, string(out))
		}
		if info.Models["claude"].Model == "stale-parent-model" {
			t.Fatalf("must not leak stale parent ANTHROPIC_MODEL when login shell timed out: %+v", info.Models["claude"])
		}
	})
}

func TestReview6P3_6LoginShellExportedAndUnsetSemantics(t *testing.T) {
	t.Run("unexported shell variable in login profile is ignored", func(t *testing.T) {
		home := t.TempDir()
		fakeBin := t.TempDir()
		projDir := filepath.Join(home, "proj")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"model":"claude-opus-5-5","effortLevel":"medium"}`)
		fakeBash := filepath.Join(fakeBin, "bash")
		// Sets ANTHROPIC_MODEL WITHOUT export — child processes like `claude` never see it.
		fakeBashScript := `#!/bin/sh
shift
exec /bin/sh -c 'ANTHROPIC_MODEL="unexported-only"; CLAUDE_CODE_EFFORT_LEVEL="max"; '"$1"
`
		if err := os.WriteFile(fakeBash, []byte(fakeBashScript), 0o755); err != nil {
			t.Fatal(err)
		}

		const nonce = "p36unexp1234"
		cmdStr := agentLaunchInfoCommand(projDir, "herdr", "", "", false, nonce)
		c := exec.Command("/bin/sh", "-c", cmdStr)
		c.Env = []string{"HOME=" + home, "PATH=/usr/local/bin:/usr/bin:/bin", "SHELL=" + fakeBash}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("cmd failed: %v\nout=%s", err, string(out))
		}
		info, ok := parseAgentLaunchInfoOutput(string(out), nonce, "herdr", nil, 1700000302)
		if !ok {
			t.Fatalf("parse failed: %s", string(out))
		}
		got := info.Models["claude"]
		if got.Model != "claude-opus-5-5" || got.Effort != "medium" || got.Source != "config" {
			t.Fatalf("unexported shell vars must NOT override config (want claude-opus-5-5/medium/config), got %+v\nout=%s", got, string(out))
		}
	})

	t.Run("login profile unset clears inherited ANTHROPIC_MODEL and CLAUDE_CODE_EFFORT_LEVEL", func(t *testing.T) {
		home := t.TempDir()
		fakeBin := t.TempDir()
		projDir := filepath.Join(home, "proj")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"model":"claude-opus-5-5","effortLevel":"medium"}`)
		fakeBash := filepath.Join(fakeBin, "bash")
		// Login profile explicitly unsets inherited variables.
		fakeBashScript := `#!/bin/sh
unset ANTHROPIC_MODEL
unset CLAUDE_CODE_EFFORT_LEVEL
shift
exec /bin/sh -c "$1"
`
		if err := os.WriteFile(fakeBash, []byte(fakeBashScript), 0o755); err != nil {
			t.Fatal(err)
		}

		const nonce = "p36unset1234"
		cmdStr := agentLaunchInfoCommand(projDir, "herdr", "", "", false, nonce)
		c := exec.Command("/bin/sh", "-c", cmdStr)
		c.Env = []string{
			"HOME=" + home,
			"PATH=/usr/local/bin:/usr/bin:/bin",
			"SHELL=" + fakeBash,
			"ANTHROPIC_MODEL=inherited-stale-model",
			"CLAUDE_CODE_EFFORT_LEVEL=max",
		}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("cmd failed: %v\nout=%s", err, string(out))
		}
		info, ok := parseAgentLaunchInfoOutput(string(out), nonce, "herdr", nil, 1700000303)
		if !ok {
			t.Fatalf("parse failed: %s", string(out))
		}
		got := info.Models["claude"]
		if got.Model != "claude-opus-5-5" || got.Effort != "medium" || got.Source != "config" {
			t.Fatalf("login profile unset must clear inherited env (want claude-opus-5-5/medium/config), got %+v\nout=%s", got, string(out))
		}
	})
}

func TestReview6P3_7TmuxInSessionClosedPaneReplayAndCheck(t *testing.T) {
	// Part A: Execute the generated pane-resolution shell script against a stub
	// tmux binary to verify live pane -> exit 0, dead/missing pane -> exit 11.
	t.Run("pane resolve script checks exact pane_id and pane_dead", func(t *testing.T) {
		binDir := t.TempDir()
		fakeTmux := filepath.Join(binDir, "tmux")
		script := `#!/bin/sh
[ "$1" = -u ] && shift
case "$1" in -S|-L) shift 2 ;; esac
case "$1" in
  list-panes)
    printf '%s\n' "$FAKE_TMUX_PANES"
    exit 0
    ;;
  display-message)
    case "$*" in
      *socket_path*) echo "999 /tmp/tmux-1000/default" ;;
      *session_name*) echo "main" ;;
    esac
    exit 0
    ;;
esac
exit 0
`
		if err := os.WriteFile(fakeTmux, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		fakeShell := filepath.Join(binDir, "fakeshell")
		if err := os.WriteFile(fakeShell, []byte("#!/bin/sh\n[ \"$1\" = -lc ] && exec /bin/sh -c \"$2\"\nexec /bin/sh \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		resolveCmd := tmuxResolvePaneInSessionCommandWithSocket("%5", "$1", "main", "")
		runProbe := func(panes string) (string, int) {
			c := exec.Command("/bin/sh", "-c", resolveCmd)
			c.Env = []string{
				"PATH=" + binDir + ":/usr/bin:/bin",
				"HOME=" + binDir,
				"SHELL=" + fakeShell,
				"FAKE_TMUX_PANES=" + panes,
			}
			out, err := c.CombinedOutput()
			code := 0
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					code = ee.ExitCode()
				} else {
					code = -1
				}
			}
			return strings.TrimSpace(string(out)), code
		}
		if out, code := runProbe("%1\t$1\t0\tmain\n%5\t$1\t0\tmain"); code != 0 || !strings.HasPrefix(out, "$1 999 /tmp/tmux-1000/default") {
			t.Fatalf("live pane %%5: code=%d out=%q", code, out)
		}
		// Other pane %1 still alive in $1, but %5 closed -> exit 11 missing.
		if out, code := runProbe("%1\t$1\t0\tmain"); code != 11 || out != "missing" {
			t.Fatalf("closed pane %%5 with live session $1: want exit 11 missing, got code=%d out=%q", code, out)
		}
		// Pane %5 marked pane_dead=1 -> exit 11 missing.
		if out, code := runProbe("%1\t$1\t0\tmain\n%5\t$1\t1\tmain"); code != 11 || out != "missing" {
			t.Fatalf("dead pane %%5: want exit 11 missing, got code=%d out=%q", code, out)
		}
	})

	// Part B: Full HTTP /api/sessions/{id}/agents (in_session=true) + /agents/check + replay.
	h := newHarness(t)
	adm := h.admin()
	projDir := t.TempDir()

	paneAlive := true
	srv := h.sshServer(projDir)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "tcmd new-window") {
			return sshExecReply("session $1\npane %5 4321\nstarted\n", 0)
		}
		// Pane-level check verifies %5 specifically.
		if strings.Contains(cmd, "list-panes -a -F") && strings.Contains(cmd, "'%5'") {
			if paneAlive {
				return sshExecReply("$1 999 /tmp/tmux-1000/default\nmain\n", 0)
			}
			return sshExecReply("missing\n", 11)
		}
		// Session-only check (if called without pane check) always sees session $1 alive.
		if strings.Contains(cmd, "cur_id=$(tcmd display-message") {
			return sshExecReply("$1 999 /tmp/tmux-1000/default\nmain\n", 0)
		}
		return nil
	})

	hostResp := adm.do("POST", "/api/hosts", map[string]any{
		"name": "tmux-pane-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "tmux",
	})
	mustStatus(t, hostResp, http.StatusCreated, "create tmux host")
	sessResp := adm.do("POST", "/api/sessions", map[string]any{
		"host_id": int64(hostResp.json()["id"].(float64)),
	})
	mustStatus(t, sessResp, http.StatusCreated, "open tmux session")
	sessID := sessResp.json()["id"].(string)
	rMe := adm.do("GET", "/api/me", nil)
	mustStatus(t, rMe, http.StatusOK, "me")
	ownerID := int64(rMe.json()["id"].(float64))
	ts, err := h.srv.terms.Get(ownerID, sessID)
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}
	ts.SetTmuxIdentity("$1", "999", "/tmp/tmux-1000/default")

	const idemKey = "tmux-in-sess-term-pane-0001"
	r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
		"dir":        projDir,
		"kind":       "terminal",
		"in_session": true,
		"key":        idemKey,
	})
	mustStatus(t, r1, http.StatusOK, "initial in_session tmux terminal launch")
	if r1.json()["pane"] != "%5" || r1.json()["in_session"] != true {
		t.Fatalf("unexpected initial launch response: %+v", r1.json())
	}

	// While pane %5 is alive, /agents/check reports found.
	rc1 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{"key": idemKey})
	mustStatus(t, rc1, http.StatusOK, "check while pane alive")
	if rc1.json()["status"] != "found" {
		t.Fatalf("expected status=found while pane alive, got %+v", rc1.json())
	}

	// Now pane %5 closes while tmux session $1 and its other windows stay alive!
	paneAlive = false
	rc2 := adm.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{"key": idemKey})
	mustStatus(t, rc2, http.StatusOK, "check after pane closed")
	if rc2.json()["status"] != "gone" {
		t.Fatalf("expected status=gone when in_session pane %%5 closed even though session $1 lives, got %+v", rc2.json())
	}

	// Replay with same key must return 410 gone, not 200 with dead pane %5.
	r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
		"dir":        projDir,
		"kind":       "terminal",
		"in_session": true,
		"key":        idemKey,
	})
	mustStatus(t, r2, http.StatusGone, "replay after in_session pane closed must return 410 gone")
}

func TestClaudeLaunchModelAndEffortMatrix(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	type tc struct {
		name         string
		global       string
		project      string
		local        string
		shellEnv     map[string]string
		wantModel    string
		wantEff      string
		wantSrc      string
		wantModelEnv string
		wantEffSrc   string
		wantEffEnv   string
	}

	cases := []tc{
		{
			name:       "1. model opus + top effortLevel high -> claude-opus-5-5 medium",
			global:     `{"model":"opus","effortLevel":"high"}`,
			wantModel:  "claude-opus-5-5",
			wantEff:    "medium",
			wantSrc:    "config",
			wantEffSrc: "model",
		},
		{
			name:       "2. model opus + modelSettings.claude-opus-5-5 low",
			global:     `{"model":"opus","effortLevel":"high","modelSettings":{"claude-opus-5-5":{"effortLevel":"low"}}}`,
			wantModel:  "claude-opus-5-5",
			wantEff:    "low",
			wantSrc:    "config",
			wantEffSrc: "config",
		},
		{
			name:       "3. model fable + modelSettings.claude-fable-5-2 high",
			global:     `{"model":"fable","effortLevel":"high","modelSettings":{"claude-fable-5-2":{"effortLevel":"high"}}}`,
			wantModel:  "claude-fable-5-2",
			wantEff:    "high",
			wantSrc:    "config",
			wantEffSrc: "config",
		},
		{
			name:       "4. model fable + modelSettings.fable high",
			global:     `{"model":"fable","effortLevel":"high","modelSettings":{"fable":{"effortLevel":"high"}}}`,
			wantModel:  "claude-fable-5-2",
			wantEff:    "high",
			wantSrc:    "config",
			wantEffSrc: "config",
		},
		{
			name:       "5. model fable + modelSettings.fable low beats claude-fable-5-2 max",
			global:     `{"model":"fable","modelSettings":{"fable":{"effortLevel":"low"},"claude-fable-5-2":{"effortLevel":"max"}}}`,
			wantModel:  "claude-fable-5-2",
			wantEff:    "low",
			wantSrc:    "config",
			wantEffSrc: "config",
		},
		{
			name:         "6. settings env DEFAULT_FABLE beats shell DEFAULT_FABLE",
			global:       `{"model":"fable","effortLevel":"high","env":{"ANTHROPIC_DEFAULT_FABLE_MODEL":"claude-sonnet-5-5"}}`,
			shellEnv:     map[string]string{"ANTHROPIC_DEFAULT_FABLE_MODEL": "claude-opus-5-5"},
			wantModel:    "claude-sonnet-5-5",
			wantEff:      "medium",
			wantSrc:      "env",
			wantModelEnv: "ANTHROPIC_DEFAULT_FABLE_MODEL",
			wantEffSrc:   "model",
		},
		{
			name:         "7. shell DEFAULT_FABLE non-5.5 model uses top effortLevel high",
			global:       `{"model":"fable","effortLevel":"high"}`,
			shellEnv:     map[string]string{"ANTHROPIC_DEFAULT_FABLE_MODEL": "gpt-6.3-astra"},
			wantModel:    "gpt-6.3-astra",
			wantEff:      "high",
			wantSrc:      "env",
			wantModelEnv: "ANTHROPIC_DEFAULT_FABLE_MODEL",
			wantEffSrc:   "config",
		},
		{
			name:         "8. shell ANTHROPIC_MODEL=fable + DEFAULT_FABLE=claude-sonnet-5-5",
			global:       `{"model":"opus","effortLevel":"high"}`,
			shellEnv:     map[string]string{"ANTHROPIC_MODEL": "fable", "ANTHROPIC_DEFAULT_FABLE_MODEL": "claude-sonnet-5-5"},
			wantModel:    "claude-sonnet-5-5",
			wantEff:      "medium",
			wantSrc:      "env",
			wantModelEnv: "ANTHROPIC_DEFAULT_FABLE_MODEL",
			wantEffSrc:   "model",
		},
		{
			name:       "9. shell CLAUDE_CODE_EFFORT_LEVEL=low overrides fable default",
			global:     `{"model":"fable","effortLevel":"high"}`,
			shellEnv:   map[string]string{"CLAUDE_CODE_EFFORT_LEVEL": "low"},
			wantModel:  "claude-fable-5-2",
			wantEff:    "low",
			wantSrc:    "config",
			wantEffSrc: "env",
			wantEffEnv: "CLAUDE_CODE_EFFORT_LEVEL",
		},
		{
			name:       "10. settings env CLAUDE_CODE_EFFORT_LEVEL=max beats shell low",
			global:     `{"model":"fable","env":{"CLAUDE_CODE_EFFORT_LEVEL":"max"}}`,
			shellEnv:   map[string]string{"CLAUDE_CODE_EFFORT_LEVEL": "low"},
			wantModel:  "claude-fable-5-2",
			wantEff:    "max",
			wantSrc:    "config",
			wantEffSrc: "env",
			wantEffEnv: "CLAUDE_CODE_EFFORT_LEVEL",
		},
		{
			name:         "11. settings env ANTHROPIC_MODEL=sonnet beats shell haiku",
			global:       `{"model":"opus","effortLevel":"high","env":{"ANTHROPIC_MODEL":"sonnet"}}`,
			shellEnv:     map[string]string{"ANTHROPIC_MODEL": "haiku"},
			wantModel:    "claude-sonnet-5-5",
			wantEff:      "medium",
			wantSrc:      "env",
			wantModelEnv: "ANTHROPIC_MODEL",
			wantEffSrc:   "model",
		},
		{
			name:       "12. full model claude-fable-5-2 unaffected by DEFAULT_FABLE",
			global:     `{"model":"claude-fable-5-2","effortLevel":"high"}`,
			shellEnv:   map[string]string{"ANTHROPIC_DEFAULT_FABLE_MODEL": "claude-opus-5-5"},
			wantModel:  "claude-fable-5-2",
			wantEff:    "medium",
			wantSrc:    "config",
			wantEffSrc: "model",
		},
		{
			name:         "13. model opus[1m] + DEFAULT_OPUS=minimax-m4 preserves [1m] and top effort",
			global:       `{"model":"opus[1m]","effortLevel":"high"}`,
			shellEnv:     map[string]string{"ANTHROPIC_DEFAULT_OPUS_MODEL": "minimax-m4"},
			wantModel:    "minimax-m4[1m]",
			wantEff:      "high",
			wantSrc:      "env",
			wantModelEnv: "ANTHROPIC_DEFAULT_OPUS_MODEL",
			wantEffSrc:   "config",
		},
		{
			name:         "14. modelSettings.fable beats modelSettings.claude-opus-5-5 after DEFAULT_FABLE remap",
			global:       `{"model":"fable","modelSettings":{"fable":{"effortLevel":"low"},"claude-opus-5-5":{"effortLevel":"max"}}}`,
			shellEnv:     map[string]string{"ANTHROPIC_DEFAULT_FABLE_MODEL": "claude-opus-5-5"},
			wantModel:    "claude-opus-5-5",
			wantEff:      "low",
			wantSrc:      "env",
			wantModelEnv: "ANTHROPIC_DEFAULT_FABLE_MODEL",
			wantEffSrc:   "config",
		},
		{
			name:       "15. model claude-opus-5 uses top effortLevel low",
			global:     `{"model":"claude-opus-5","effortLevel":"low"}`,
			wantModel:  "claude-opus-5",
			wantEff:    "low",
			wantSrc:    "config",
			wantEffSrc: "config",
		},
		{
			name:         "16. prefixed devin/claude-opus-5-5 counts as Opus 5.5 -> medium",
			global:       `{"model":"fable","effortLevel":"low"}`,
			shellEnv:     map[string]string{"ANTHROPIC_DEFAULT_FABLE_MODEL": "devin/claude-opus-5-5"},
			wantModel:    "devin/claude-opus-5-5",
			wantEff:      "medium",
			wantSrc:      "env",
			wantModelEnv: "ANTHROPIC_DEFAULT_FABLE_MODEL",
			wantEffSrc:   "model",
		},
		{
			name:       "opusplan is kept as-is and not mapped by DEFAULT_OPUS",
			global:     `{"model":"opusplan","effortLevel":"high"}`,
			shellEnv:   map[string]string{"ANTHROPIC_DEFAULT_OPUS_MODEL": "gpt-6.3-astra"},
			wantModel:  "opusplan",
			wantEff:    "high",
			wantSrc:    "config",
			wantEffSrc: "config",
		},
		{
			name:         "multi-file settings merge env per-var and modelSettings per-model before resolving",
			global:       `{"model":"fable","effortLevel":"high","env":{"ANTHROPIC_DEFAULT_FABLE_MODEL":"claude-opus-5-5","ANTHROPIC_DEFAULT_OPUS_MODEL":"gpt-6.3-astra"},"modelSettings":{"fable":{"effortLevel":"low"},"claude-opus-5-5":{"effortLevel":"max"}}}`,
			project:      `{"model":"opus","modelSettings":{"claude-opus-5-5":{"effortLevel":"xhigh"}}}`,
			local:        `{"env":{"ANTHROPIC_DEFAULT_FABLE_MODEL":"claude-sonnet-5-5"}}`,
			wantModel:    "gpt-6.3-astra",
			wantEff:      "high",
			wantSrc:      "env",
			wantModelEnv: "ANTHROPIC_DEFAULT_OPUS_MODEL",
			wantEffSrc:   "config",
		},
		{
			// Real-host case: no model configured -> account-type default Opus 5.5,
			// with modelSettings["claude-opus-5-5"] overriding user effortLevel.
			name:       "no model configured resolves to Opus 5.5 default with modelSettings effort",
			global:     `{"effortLevel":"high","modelSettings":{"claude-opus-5-5":{"effortLevel":"low"}}}`,
			wantModel:  "claude-opus-5-5",
			wantEff:    "low",
			wantSrc:    "default",
			wantEffSrc: "config",
		},
		{
			name:       "no model configured keeps the level of the environment variable on Opus 5.5 default",
			global:     `{"effortLevel":"high"}`,
			shellEnv:   map[string]string{"CLAUDE_CODE_EFFORT_LEVEL": "max"},
			wantModel:  "claude-opus-5-5",
			wantEff:    "max",
			wantSrc:    "default",
			wantEffSrc: "env",
			wantEffEnv: "CLAUDE_CODE_EFFORT_LEVEL",
		},
		{
			name:       "no model configured resolves default Opus 5.5 while preserving alias map",
			global:     `{"env":{"ANTHROPIC_DEFAULT_FABLE_MODEL":"claude-opus-5-5"}}`,
			wantModel:  "claude-opus-5-5",
			wantEff:    "medium",
			wantSrc:    "default",
			wantEffSrc: "model",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			proj := filepath.Join(home, "proj")
			if err := os.MkdirAll(proj, 0o755); err != nil {
				t.Fatal(err)
			}
			if c.global != "" {
				writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), c.global)
			}
			if c.project != "" {
				writeTestFile(t, filepath.Join(proj, ".claude", "settings.json"), c.project)
			}
			if c.local != "" {
				writeTestFile(t, filepath.Join(proj, ".claude", "settings.local.json"), c.local)
			}
			var extraEnv []string
			for k, v := range c.shellEnv {
				extraEnv = append(extraEnv, k+"="+v)
			}
			// Also inject an unrelated secret env var to verify it never leaks.
			extraEnv = append(extraEnv, "MY_SECRET_TOKEN=super-secret-value-99999")
			rawOut, info, ok := runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, extraEnv)
			if !ok {
				t.Fatalf("expected script parse ok")
			}
			if strings.Contains(rawOut, "MY_SECRET_TOKEN") || strings.Contains(rawOut, "super-secret-value-99999") {
				t.Fatalf("unrelated env var leaked in script output: %s", rawOut)
			}
			got := info.Models["claude"]
			if got.Model != c.wantModel || got.Effort != c.wantEff || got.Source != c.wantSrc ||
				got.ModelEnv != c.wantModelEnv || got.EffortSource != c.wantEffSrc || got.EffortEnv != c.wantEffEnv {
				t.Fatalf("script mismatch: got %+v, want model=%q effort=%q src=%q modelEnv=%q effSrc=%q effEnv=%q",
					got, c.wantModel, c.wantEff, c.wantSrc, c.wantModelEnv, c.wantEffSrc, c.wantEffEnv)
			}
			goRes := readLocalAgentConfigs(home, proj, c.shellEnv)
			goGot := goRes["claude"]
			if !reflect.DeepEqual(goGot, got) {
				t.Fatalf("go ref vs script mismatch:\ngo=%+v\npy=%+v", goGot, got)
			}
		})
	}

	t.Run("login shell unset clears inherited ANTHROPIC_DEFAULT_*_MODEL vars", func(t *testing.T) {
		home := t.TempDir()
		fakeBin := t.TempDir()
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"model":"fable","effortLevel":"high"}`)
		fakeBash := filepath.Join(fakeBin, "bash")
		fakeBashScript := `#!/bin/sh
unset ANTHROPIC_DEFAULT_FABLE_MODEL
unset ANTHROPIC_DEFAULT_OPUS_MODEL
unset ANTHROPIC_DEFAULT_SONNET_MODEL
unset ANTHROPIC_DEFAULT_HAIKU_MODEL
shift
exec /bin/sh -c "$1"
`
		if err := os.WriteFile(fakeBash, []byte(fakeBashScript), 0o755); err != nil {
			t.Fatal(err)
		}
		const nonce = "unsetdef9988"
		cmdStr := agentLaunchInfoCommand(proj, "herdr", "", "", false, nonce)
		c := exec.Command("/bin/sh", "-c", cmdStr)
		c.Env = []string{
			"HOME=" + home,
			"PATH=/usr/local/bin:/usr/bin:/bin",
			"SHELL=" + fakeBash,
			"ANTHROPIC_DEFAULT_FABLE_MODEL=stale-inherited-fable",
			"ANTHROPIC_DEFAULT_OPUS_MODEL=stale-inherited-opus",
		}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("cmd failed: %v\nout=%s", err, string(out))
		}
		info, ok := parseAgentLaunchInfoOutput(string(out), nonce, "herdr", nil, 1700000400)
		if !ok {
			t.Fatalf("parse failed: %s", string(out))
		}
		got := info.Models["claude"]
		if got.Model != "claude-fable-5-2" || got.Source != "config" || got.ModelEnv != "" || len(got.AliasModels) != 0 {
			t.Fatalf("expected inherited DEFAULT_*_MODEL cleared by login shell unset, got %+v", got)
		}
	})
}

func runConfigPyWithManagedDir(t *testing.T, home, dir, managedDir string, extraEnv []string) (string, AgentLaunchInfo, bool) {
	t.Helper()
	nonce := "managedtest98765"
	pySrc := strings.Replace(agentConfigReadPy, "CLAUDE_MANAGED_DIR = '/etc/claude-code'", "CLAUDE_MANAGED_DIR = "+strconvQuotePy(managedDir), 1)
	cmd := exec.Command("python3", "-I", "-c", pySrc, nonce, dir)
	env := []string{
		"HOME=" + home,
		"PATH=/usr/local/bin:/usr/bin:/bin",
	}
	env = append(env, extraEnv...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python3 -I failed: %v\nout=%s", err, string(out))
	}
	fullOut := nonce + " dir=ok\n" + string(out) + "\n" + nonce + " done=1\n"
	info, ok := parseAgentLaunchInfoOutput(fullOut, nonce, "", nil, 1700000500)
	return string(out), info, ok
}

func strconvQuotePy(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestClaudeEffortSharedTable(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "claude_effort_cases.json"))
	if err != nil {
		t.Fatalf("read shared effort table: %v", err)
	}
	var cases []struct {
		Name           string            `json:"name"`
		Model          string            `json:"model"`
		EnvEffort      string            `json:"env_effort"`
		ModelEfforts   map[string]string `json:"model_efforts"`
		ProjectEffort  string            `json:"project_effort"`
		UserEffort     string            `json:"user_effort"`
		MaxEffort      string            `json:"max_effort"`
		AliasModels    map[string]string `json:"alias_models"`
		WantHostEffort string            `json:"want_host_effort"`
		WantHostOrigin string            `json:"want_host_origin"`
		WantEffort     string            `json:"want_effort"`
		WantOrigin     string            `json:"want_origin"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("unmarshal shared effort table: %v", err)
	}
	if len(cases) < 20 {
		t.Fatalf("expected rich shared effort table, got %d cases", len(cases))
	}

	aliasEnvMap := map[string]string{
		"fable":  "ANTHROPIC_DEFAULT_FABLE_MODEL",
		"opus":   "ANTHROPIC_DEFAULT_OPUS_MODEL",
		"sonnet": "ANTHROPIC_DEFAULT_SONNET_MODEL",
		"haiku":  "ANTHROPIC_DEFAULT_HAIKU_MODEL",
	}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			home := t.TempDir()
			proj := filepath.Join(home, "proj")
			if err := os.MkdirAll(proj, 0o755); err != nil {
				t.Fatal(err)
			}
			userDoc := map[string]any{"model": c.Model}
			if c.UserEffort != "" {
				userDoc["effortLevel"] = c.UserEffort
			}
			if len(c.ModelEfforts) > 0 {
				ms := map[string]any{}
				for mk, me := range c.ModelEfforts {
					ms[mk] = map[string]any{"effortLevel": me}
				}
				userDoc["modelSettings"] = ms
			}
			ub, _ := json.Marshal(userDoc)
			writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), string(ub))

			if c.ProjectEffort != "" || c.MaxEffort != "" {
				pdoc := map[string]any{}
				if c.ProjectEffort != "" {
					pdoc["effortLevel"] = c.ProjectEffort
				}
				if c.MaxEffort != "" {
					pdoc["maxEffortLevel"] = c.MaxEffort
				}
				pb, _ := json.Marshal(pdoc)
				writeTestFile(t, filepath.Join(proj, ".claude", "settings.json"), string(pb))
			}

			shellEnv := map[string]string{}
			var extraEnv []string
			if c.EnvEffort != "" {
				shellEnv["CLAUDE_CODE_EFFORT_LEVEL"] = c.EnvEffort
				extraEnv = append(extraEnv, "CLAUDE_CODE_EFFORT_LEVEL="+c.EnvEffort)
			}
			for ak, av := range c.AliasModels {
				if ek, ok := aliasEnvMap[ak]; ok {
					shellEnv[ek] = av
					extraEnv = append(extraEnv, ek+"="+av)
				}
			}

			_, info, ok := runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, extraEnv)
			if !ok {
				t.Fatalf("script parse failed")
			}
			got := info.Models["claude"]
			wantEff := c.WantEffort
			if c.WantHostEffort != "" {
				wantEff = c.WantHostEffort
			}
			wantOrg := c.WantOrigin
			if c.WantHostOrigin != "" {
				wantOrg = c.WantHostOrigin
			}
			if got.Effort != wantEff || got.EffortSource != wantOrg {
				t.Fatalf("py mismatch: got effort=%q origin=%q, want effort=%q origin=%q (full=%+v)",
					got.Effort, got.EffortSource, wantEff, wantOrg, got)
			}
			goGot := readLocalAgentConfigs(home, proj, shellEnv)["claude"]
			if !reflect.DeepEqual(goGot, got) {
				t.Fatalf("go ref vs py mismatch:\ngo=%+v\npy=%+v", goGot, got)
			}
		})
	}
}

func TestPartADefaultModelResolution(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	t.Run("Claude measured real-host case: no model + modelSettings high + user effortLevel high", func(t *testing.T) {
		home := t.TempDir()
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{
			"effortLevel": "high",
			"modelSettings": {
				"claude-opus-5-5": { "effortLevel": "high" }
			}
		}`)
		_, info, ok := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		got := info.Models["claude"]
		if got.Model != "claude-opus-5-5" || got.Source != "default" || got.Effort != "high" || got.EffortSource != "config" {
			t.Fatalf("real-host case mismatch: got %+v", got)
		}
		if goGot := readLocalAgentConfigs(home, home, nil)["claude"]; !reflect.DeepEqual(goGot, got) {
			t.Fatalf("go vs py mismatch: go=%+v py=%+v", goGot, got)
		}
	})

	t.Run("Claude project model=default clears user model and falls back to account default", func(t *testing.T) {
		home := t.TempDir()
		proj := filepath.Join(home, "proj")
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"model":"sonnet"}`)
		writeTestFile(t, filepath.Join(proj, ".claude", "settings.json"), `{"model":"default"}`)
		_, info, ok := runLaunchInfoScriptLocally(t, home, proj, "", "", "", false, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		got := info.Models["claude"]
		if got.Model != "claude-opus-5-5" || got.Source != "default" || got.Effort != "medium" || got.EffortSource != "model" {
			t.Fatalf("project model=default mismatch: got %+v", got)
		}
		if goGot := readLocalAgentConfigs(home, proj, nil)["claude"]; !reflect.DeepEqual(goGot, got) {
			t.Fatalf("go vs py mismatch: go=%+v py=%+v", goGot, got)
		}
	})

	t.Run("Claude ANTHROPIC_DEFAULT_MODEL precedence, settings env win, and ignored values", func(t *testing.T) {
		home := t.TempDir()
		installFakeClaudeVersion(t, home, "2.1.348")
		// Shell ANTHROPIC_DEFAULT_MODEL applies when no model in settings
		_, info, _ := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, []string{
			"ANTHROPIC_DEFAULT_MODEL=claude-sonnet-5",
		})
		got := info.Models["claude"]
		if got.Model != "claude-sonnet-5" || got.Source != "env" || got.ModelEnv != "ANTHROPIC_DEFAULT_MODEL" || got.Effort != "high" || got.EffortSource != "model" {
			t.Fatalf("ANTHROPIC_DEFAULT_MODEL shell mismatch: got %+v", got)
		}

		// Settings env ANTHROPIC_DEFAULT_MODEL beats shell env
		writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{
			"env": {"ANTHROPIC_DEFAULT_MODEL": "sonnet"}
		}`)
		_, info, _ = runLaunchInfoScriptLocally(t, home, home, "", "", "", false, []string{
			"ANTHROPIC_DEFAULT_MODEL=claude-opus-4-7",
		})
		got = info.Models["claude"]
		if got.Model != "claude-sonnet-5-5" || got.Source != "env" || got.ModelEnv != "ANTHROPIC_DEFAULT_MODEL" || got.Effort != "medium" {
			t.Fatalf("ANTHROPIC_DEFAULT_MODEL settings env mismatch: got %+v", got)
		}

		// Ignored values (default, inherit, opusplan, haiku) fall back to account default Opus 5.5
		for _, ignored := range []string{"default", "inherit", "opusplan", "haiku", "haiku[1m]"} {
			h2 := t.TempDir()
			installFakeClaudeVersion(t, h2, "2.1.348")
			_, info2, _ := runLaunchInfoScriptLocally(t, h2, h2, "", "", "", false, []string{
				"ANTHROPIC_DEFAULT_MODEL=" + ignored,
			})
			g2 := info2.Models["claude"]
			if g2.Model != "claude-opus-5-5" || g2.Source != "default" || g2.ModelEnv != "" {
				t.Fatalf("ANTHROPIC_DEFAULT_MODEL=%q should be ignored and fall back to Opus 5.5 default, got %+v", ignored, g2)
			}
		}
	})

	t.Run("Claude Microsoft Foundry and ANTHROPIC_DEFAULT_OPUS/SONNET_MODEL", func(t *testing.T) {
		home := t.TempDir()
		installFakeClaudeVersion(t, home, "2.1.348")
		_, info, _ := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, []string{
			"CLAUDE_CODE_USE_FOUNDRY=1",
		})
		got := info.Models["claude"]
		if got.Model != "claude-sonnet-5-5" || got.Source != "default" || got.Effort != "medium" || got.EffortSource != "model" {
			t.Fatalf("Foundry default mismatch: got %+v", got)
		}

		// Foundry + ANTHROPIC_DEFAULT_SONNET_MODEL
		_, info, _ = runLaunchInfoScriptLocally(t, home, home, "", "", "", false, []string{
			"CLAUDE_CODE_USE_FOUNDRY=1",
			"ANTHROPIC_DEFAULT_SONNET_MODEL=claude-sonnet-5",
		})
		got = info.Models["claude"]
		if got.Model != "claude-sonnet-5" || got.Source != "env" || got.ModelEnv != "ANTHROPIC_DEFAULT_SONNET_MODEL" {
			t.Fatalf("Foundry + DEFAULT_SONNET mismatch: got %+v", got)
		}

		// Standard account + ANTHROPIC_DEFAULT_OPUS_MODEL
		_, info, _ = runLaunchInfoScriptLocally(t, home, home, "", "", "", false, []string{
			"ANTHROPIC_DEFAULT_OPUS_MODEL=claude-opus-4-7",
		})
		got = info.Models["claude"]
		if got.Model != "claude-opus-4-7" || got.Source != "env" || got.ModelEnv != "ANTHROPIC_DEFAULT_OPUS_MODEL" || got.Effort != "xhigh" || got.EffortSource != "model" {
			t.Fatalf("Standard + DEFAULT_OPUS mismatch: got %+v", got)
		}
	})

	t.Run("state files grown past 1 MiB are still read", func(t *testing.T) {
		home := t.TempDir()
		pad := strings.Repeat("x", 2<<20)
		writeTestFile(t, filepath.Join(home, ".claude.json"), `{"orgModelDefaultCache": null, "history": "`+pad+`"}`)
		writeTestFile(t, filepath.Join(home, ".codex", "models_cache.json"), `{"models":[{"slug":"gpt-6.3-astra","visibility":"list","priority":1,"default_reasoning_level":"medium","base_instructions":"`+pad+`"}]}`)
		_, info, ok := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		if !ok {
			t.Fatal("parse failed")
		}
		if got := info.Models["claude"]; got.Model != "claude-opus-5-5" || got.Source != "default" {
			t.Fatalf("claude with a 2 MiB state file: got %+v", got)
		}
		if got := info.Models["codex"]; got.Model != "gpt-6.3-astra" || got.Source != "default" {
			t.Fatalf("codex with a 2 MiB models cache: got %+v", got)
		}
	})

	t.Run("Claude ~/.claude.json orgModelDefaultCache guard and zero secret leakage", func(t *testing.T) {
		// null orgModelDefaultCache on personal account -> shows default, never leaks account fields
		homeNull := t.TempDir()
		writeTestFile(t, filepath.Join(homeNull, ".claude.json"), `{
			"orgModelDefaultCache": null,
			"oauthAccount": {
				"accountUuid": "acct-secret-uuid-999",
				"emailAddress": "private-user@example.com",
				"organizationUuid": "org-secret-123"
			}
		}`)
		rawOut, info, ok := runLaunchInfoScriptLocally(t, homeNull, homeNull, "", "", "", false, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		for _, secret := range []string{"acct-secret-uuid-999", "private-user@example.com", "org-secret-123", "oauthAccount", "orgModelDefaultCache"} {
			if strings.Contains(rawOut, secret) {
				t.Fatalf("~/.claude.json secret %q leaked to stdout: %s", secret, rawOut)
			}
		}
		if got := info.Models["claude"]; got.Model != "claude-opus-5-5" || got.Source != "default" {
			t.Fatalf("personal null orgModelDefaultCache should show Opus 5.5 default, got %+v", got)
		}

		// non-null orgModelDefaultCache -> do not guess (Follow host config), blocks ANTHROPIC_DEFAULT_MODEL too
		homeOrg := t.TempDir()
		writeTestFile(t, filepath.Join(homeOrg, ".claude.json"), `{
			"orgModelDefaultCache": {"model": "claude-org-secret-9", "fetchedAt": 1700000000},
			"oauthAccount": {"emailAddress": "enterprise-secret@corp.example"}
		}`)
		rawOut, info, ok = runLaunchInfoScriptLocally(t, homeOrg, homeOrg, "", "", "", false, []string{
			"ANTHROPIC_DEFAULT_MODEL=claude-opus-4-7",
		})
		if !ok {
			t.Fatalf("parse failed")
		}
		for _, secret := range []string{"enterprise-secret@corp.example", "orgModelDefaultCache", "claude-org-secret-9"} {
			if strings.Contains(rawOut, secret) {
				t.Fatalf("~/.claude.json org data %q leaked to stdout: %s", secret, rawOut)
			}
		}
		if got := info.Models["claude"]; got.Model != "" || got.Effort != "" {
			t.Fatalf("non-null orgModelDefaultCache must not guess model, got %+v", got)
		}
		if goGot := readLocalAgentConfigs(homeOrg, homeOrg, map[string]string{"ANTHROPIC_DEFAULT_MODEL": "claude-opus-4-7"})["claude"]; goGot.Model != "" {
			t.Fatalf("go ref non-null orgModelDefaultCache must not guess model, got %+v", goGot)
		}

		// Explicit model in settings still works even when orgModelDefaultCache is non-null
		writeTestFile(t, filepath.Join(homeOrg, ".claude", "settings.json"), `{"model":"sonnet"}`)
		_, info, _ = runLaunchInfoScriptLocally(t, homeOrg, homeOrg, "", "", "", false, nil)
		if got := info.Models["claude"]; got.Model != "claude-sonnet-5-5" || got.Source != "config" {
			t.Fatalf("explicit settings model should still apply with orgModelDefaultCache, got %+v", got)
		}
	})

	t.Run("Claude managed-settings.json availableModels + enforceAvailableModels and managed effortLevel", func(t *testing.T) {
		home := t.TempDir()
		managedDir := t.TempDir()
		writeTestFile(t, filepath.Join(managedDir, "managed-settings.json"), `{
			"availableModels": ["sonnet", "haiku"],
			"enforceAvailableModels": true
		}`)
		_, info, ok := runConfigPyWithManagedDir(t, home, home, managedDir, []string{"ANTHROPIC_DEFAULT_MODEL=claude-sonnet-5"})
		if !ok {
			t.Fatalf("parse failed")
		}
		if got := info.Models["claude"]; got.Model != "" {
			t.Fatalf("enforced availableModels must keep Follow host config, got %+v", got)
		}
		goRes := readLocalAgentConfigs(home, home, map[string]string{
			"__TEST_CLAUDE_MANAGED_DIR": managedDir,
			"ANTHROPIC_DEFAULT_MODEL":   "claude-sonnet-5",
		})
		if goRes["claude"].Model != "" {
			t.Fatalf("go ref enforced availableModels must keep Follow host config, got %+v", goRes["claude"])
		}

		// Without enforceAvailableModels: true, default still shows, and managed effortLevel applies to Opus 5.5
		writeTestFile(t, filepath.Join(managedDir, "managed-settings.json"), `{
			"availableModels": ["sonnet", "haiku"],
			"effortLevel": "low"
		}`)
		_, info, ok = runConfigPyWithManagedDir(t, home, home, managedDir, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		got := info.Models["claude"]
		if got.Model != "claude-opus-5-5" || got.Source != "default" || got.Effort != "low" || got.EffortSource != "config" || got.ProjectEffort != "low" {
			t.Fatalf("managed effortLevel without enforce mismatch: got %+v", got)
		}
		goRes = readLocalAgentConfigs(home, home, map[string]string{"__TEST_CLAUDE_MANAGED_DIR": managedDir})
		if !reflect.DeepEqual(goRes["claude"], got) {
			t.Fatalf("go vs py managed mismatch: go=%+v py=%+v", goRes["claude"], got)
		}
	})

	t.Run("Claude version check from symlink and npm package.json without running claude", func(t *testing.T) {
		// Symlink target 2.1.279 (< 2.1.280) -> do not claim default
		homeOld := t.TempDir()
		oldBin := filepath.Join(homeOld, ".local", "share", "claude", "versions", "2.1.279")
		writeTestFile(t, oldBin, "#!/bin/sh\nexit 99\n")
		if err := os.MkdirAll(filepath.Join(homeOld, ".local", "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(oldBin, filepath.Join(homeOld, ".local", "bin", "claude")); err != nil {
			t.Fatal(err)
		}
		_, infoOld, ok := runLaunchInfoScriptLocally(t, homeOld, homeOld, "", "", "", false, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		if got := infoOld.Models["claude"]; got.Model != "" {
			t.Fatalf("Claude < 2.1.280 must not claim account default, got %+v", got)
		}

		// Symlink target 2.1.280 -> claims default Opus 5.5
		homeNew := t.TempDir()
		newBin := filepath.Join(homeNew, ".local", "share", "claude", "versions", "2.1.280")
		writeTestFile(t, newBin, "#!/bin/sh\nexit 99\n")
		if err := os.MkdirAll(filepath.Join(homeNew, ".local", "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(newBin, filepath.Join(homeNew, ".local", "bin", "claude")); err != nil {
			t.Fatal(err)
		}
		_, infoNew, _ := runLaunchInfoScriptLocally(t, homeNew, homeNew, "", "", "", false, nil)
		if got := infoNew.Models["claude"]; got.Model != "claude-opus-5-5" || got.Source != "default" {
			t.Fatalf("Claude 2.1.280 should claim Opus 5.5 default, got %+v", got)
		}

		// npm package.json 2.1.279 -> do not claim; 2.1.348 -> claim
		for _, tc := range []struct {
			ver       string
			wantModel string
		}{
			{"2.1.279", ""},
			{"2.1.348", "claude-opus-5-5"},
		} {
			hNpm := t.TempDir()
			pkgDir := filepath.Join(hNpm, "npm", "node_modules", "@anthropic-ai", "claude-code")
			cliJS := filepath.Join(pkgDir, "cli.js")
			writeTestFile(t, cliJS, "#!/usr/bin/env node\nprocess.exit(99)\n")
			writeTestFile(t, filepath.Join(pkgDir, "package.json"), `{"name":"@anthropic-ai/claude-code","version":"`+tc.ver+`"}`)
			if err := os.MkdirAll(filepath.Join(hNpm, ".local", "bin"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(cliJS, filepath.Join(hNpm, ".local", "bin", "claude")); err != nil {
				t.Fatal(err)
			}
			_, inf, _ := runLaunchInfoScriptLocally(t, hNpm, hNpm, "", "", "", false, nil)
			if got := inf.Models["claude"]; got.Model != tc.wantModel {
				t.Fatalf("npm version %s: got model %q, want %q", tc.ver, got.Model, tc.wantModel)
			}
		}
	})

	t.Run("Codex models_cache.json default by priority and visibility=list", func(t *testing.T) {
		home := t.TempDir()
		writeTestFile(t, filepath.Join(home, ".codex", "models_cache.json"), `{
			"fetched_at": "2026-12-16T00:00:00Z",
			"models": [
				{"slug": "gpt-hidden-0", "visibility": "hide", "priority": 0, "default_reasoning_level": "high"},
				{"slug": "gpt-6.1-sol", "visibility": "list", "priority": 5, "default_reasoning_level": "low"},
				{"slug": "gpt-6.3-astra", "visibility": "list", "priority": 1, "default_reasoning_level": "medium"},
				{"slug": "gpt-6.3-tie", "visibility": "list", "priority": 1, "default_reasoning_level": "high"}
			]
		}`)
		_, info, ok := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		got := info.Models["codex"]
		if got.Model != "gpt-6.3-astra" || got.Source != "default" || got.Effort != "medium" || got.EffortSource != "model" {
			t.Fatalf("codex models_cache default mismatch: got %+v", got)
		}
		if goGot := readLocalAgentConfigs(home, home, nil)["codex"]; !reflect.DeepEqual(goGot, got) {
			t.Fatalf("go vs py codex mismatch: go=%+v py=%+v", goGot, got)
		}

		// config.toml effort without model keeps config effort while taking models_cache default model
		writeTestFile(t, filepath.Join(home, ".codex", "config.toml"), "model_reasoning_effort = \"xhigh\"\n")
		_, info, _ = runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		got = info.Models["codex"]
		if got.Model != "gpt-6.3-astra" || got.Source != "default" || got.Effort != "xhigh" || got.EffortSource != "config" {
			t.Fatalf("codex effort override with models_cache default mismatch: got %+v", got)
		}
	})

	t.Run("OpenCode model.json recent[0] + variant and XDG_STATE_HOME", func(t *testing.T) {
		home := t.TempDir()
		writeTestFile(t, filepath.Join(home, ".local", "state", "opencode", "model.json"), `{
			"recent": [
				{"providerID": "anthropic", "modelID": "claude-sonnet-5-5"},
				{"providerID": "openai", "modelID": "gpt-6.1-sol"}
			],
			"variant": {
				"anthropic/claude-sonnet-5-5": "high"
			}
		}`)
		_, info, ok := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		got := info.Models["opencode"]
		if got.Model != "anthropic/claude-sonnet-5-5" || got.Source != "recent" || got.Effort != "high" || got.EffortSource != "recent" {
			t.Fatalf("opencode recent[0] mismatch: got %+v", got)
		}
		if goGot := readLocalAgentConfigs(home, home, nil)["opencode"]; !reflect.DeepEqual(goGot, got) {
			t.Fatalf("go vs py opencode mismatch: go=%+v py=%+v", goGot, got)
		}

		// XDG_STATE_HOME overrides ~/.local/state
		xdgState := t.TempDir()
		writeTestFile(t, filepath.Join(xdgState, "opencode", "model.json"), `{
			"recent": [{"providerID": "opencode-go", "modelID": "kimi-k3"}],
			"variant": {"opencode-go/kimi-k3": "medium"}
		}`)
		_, info, _ = runLaunchInfoScriptLocally(t, home, home, "", "", "", false, []string{"XDG_STATE_HOME=" + xdgState})
		got = info.Models["opencode"]
		if got.Model != "opencode-go/kimi-k3" || got.Source != "recent" || got.Effort != "medium" || got.EffortSource != "recent" {
			t.Fatalf("opencode XDG_STATE_HOME mismatch: got %+v", got)
		}
		if goGot := readLocalAgentConfigs(home, home, map[string]string{"XDG_STATE_HOME": xdgState})["opencode"]; !reflect.DeepEqual(goGot, got) {
			t.Fatalf("go vs py opencode XDG mismatch: go=%+v py=%+v", goGot, got)
		}

		// Explicit opencode.json model beats model.json
		writeTestFile(t, filepath.Join(home, ".config", "opencode", "opencode.json"), `{"model":"openai/gpt-6.3-astra"}`)
		_, info, _ = runLaunchInfoScriptLocally(t, home, home, "", "", "", false, []string{"XDG_STATE_HOME=" + xdgState})
		got = info.Models["opencode"]
		if got.Model != "openai/gpt-6.3-astra" || got.Source != "config" {
			t.Fatalf("opencode config model should beat recent[0], got %+v", got)
		}
	})

	t.Run("Antigravity without model in settings.json stays omitted (Follow host config)", func(t *testing.T) {
		home := t.TempDir()
		writeTestFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), `{"colorScheme":"dark"}`)
		_, info, ok := runLaunchInfoScriptLocally(t, home, home, "", "", "", false, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		if _, exists := info.Models["agy"]; exists {
			t.Fatalf("agy without model should remain omitted, got %+v", info.Models["agy"])
		}
	})
}

func runConfigPyNoTomllib(t *testing.T, home, dir string, extraEnv []string) (string, AgentLaunchInfo, bool) {
	t.Helper()
	nonce := "deadbeef76543210"
	patchedPy := strings.Replace(agentConfigReadPy, "import tomllib\nexcept Exception:\n    tomllib = None", "import tomllib\nexcept Exception:\n    tomllib = None\ntomllib = None", 1)
	if patchedPy == agentConfigReadPy {
		t.Fatalf("failed to patch tomllib = None in agentConfigReadPy")
	}
	cmd := exec.Command("python3", "-I", "-c", patchedPy, nonce, dir)
	env := []string{
		"HOME=" + home,
		"PATH=/usr/local/bin:/usr/bin:/bin",
	}
	env = append(env, extraEnv...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python3 no-tomllib failed: %v\nout=%s", err, string(out))
	}
	full := string(out) + "\n" + nonce + " dir=ok\n" + nonce + " done=1\n"
	info, ok := parseAgentLaunchInfoOutput(full, nonce, "", nil, 1700000000)
	return string(out), info, ok
}

func installFakeClaudeVersion(t *testing.T, home, ver string) {
	t.Helper()
	vBin := filepath.Join(home, ".local", "share", "claude", "versions", ver)
	writeTestFile(t, vBin, "#!/bin/sh\n")
	if err := os.Chmod(vBin, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(home, ".local", "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(linkPath)
	if err := os.Symlink(vBin, linkPath); err != nil {
		t.Fatal(err)
	}
}

func TestRound2ReviewFindings(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	// Finding 5: Codex fallback parser (without tomllib) must reject anything it cannot understand
	// (inline tables, dotted keys, multi-line/unterminated strings, missing profile table, odd lines)
	// and never fall back to models_cache.json.
	t.Run("Finding 5: Codex fallback parser without tomllib never guesses", func(t *testing.T) {
		cacheJSON := `{"models":[{"slug":"gpt-cache-top","visibility":"list","priority":0,"default_reasoning_level":"medium"}]}`
		badConfigs := []struct {
			name string
			toml string
		}{
			{
				name: "inline profile table via dotted key",
				toml: "profile = \"work\"\nprofiles.work = { model = \"gpt-5\", model_reasoning_effort = \"high\" }\n",
			},
			{
				name: "inline profile table under [profiles]",
				toml: "profile = \"work\"\n[profiles]\nwork = { model = \"gpt-5\", model_reasoning_effort = \"high\" }\n",
			},
			{
				name: "dotted key profiles.work.model",
				toml: "profile = \"work\"\nprofiles.work.model = \"gpt-5\"\n",
			},
			{
				name: "profile table not found anywhere",
				toml: "profile = \"work\"\napproval_policy = \"on-request\"\n",
			},
			{
				name: "unterminated string on model",
				toml: "model = \"truncated\n",
			},
			{
				name: "multi-line basic string",
				toml: "description = \"\"\"\nline 2\n\"\"\"\n",
			},
			{
				name: "multi-line literal string",
				toml: "description = '''\nline 2\n'''\n",
			},
			{
				name: "odd line without equals at top level",
				toml: "something_weird_without_equals\n",
			},
			{
				name: "odd line inside profile table",
				toml: "profile = \"work\"\n[profiles.work]\nweird_line\n",
			},
			{
				name: "trailing garbage after quoted string",
				toml: "model = \"gpt-5\" trailing_junk\n",
			},
		}
		for _, tc := range badConfigs {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				writeTestFile(t, filepath.Join(home, ".codex", "models_cache.json"), cacheJSON)
				writeTestFile(t, filepath.Join(home, ".codex", "config.toml"), tc.toml)
				_, info, ok := runConfigPyNoTomllib(t, home, home, nil)
				if !ok {
					t.Fatalf("parse failed")
				}
				if got, exists := info.Models["codex"]; exists && (got.Model != "" || got.Effort != "") {
					t.Fatalf("no-tomllib %s must emit no guess, got %+v", tc.name, got)
				}
			})
		}

		// Also with real tomllib: malformed unterminated string must NOT fall back to models_cache.json
		homeBad := t.TempDir()
		writeTestFile(t, filepath.Join(homeBad, ".codex", "models_cache.json"), cacheJSON)
		writeTestFile(t, filepath.Join(homeBad, ".codex", "config.toml"), "model = \"truncated\n")
		_, infoBad, ok := runLaunchInfoScriptLocally(t, homeBad, homeBad, "", "", "", false, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		if got, exists := infoBad.Models["codex"]; exists && (got.Model != "" || got.Effort != "") {
			t.Fatalf("tomllib unterminated string must emit no guess, got %+v", got)
		}

		// Sanity: valid simple config with [projects."..."] and [profiles.work] STILL works without tomllib
		homeOk := t.TempDir()
		writeTestFile(t, filepath.Join(homeOk, ".codex", "models_cache.json"), cacheJSON)
		writeTestFile(t, filepath.Join(homeOk, ".codex", "config.toml"), `
approval_policy = "on-request"
profile = "work" # active profile

[projects."/home/dev/repo"]
trust_level = "trusted"

[profiles.work]
model = "gpt-5"
model_reasoning_effort = "high"
`)
		_, infoOk, ok := runConfigPyNoTomllib(t, homeOk, homeOk, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		if got := infoOk.Models["codex"]; got.Model != "gpt-5" || got.Effort != "high" {
			t.Fatalf("no-tomllib valid profile config mismatch: got %+v", got)
		}
	})

	// Finding 6: Claude Code version threshold table (ANTHROPIC_DEFAULT_MODEL >= 2.1.236,
	// Foundry default & sonnet/opus aliases >= 2.1.332, unknown version -> no model for either,
	// fable >= 2.1.321, sonnet >= 2.1.284, haiku >= 2.1.293, opus >= 2.1.280).
	t.Run("Finding 6: Claude Code version threshold table", func(t *testing.T) {
		// Foundry on 2.1.300 (< 2.1.332) -> no model
		h300 := t.TempDir()
		installFakeClaudeVersion(t, h300, "2.1.300")
		_, inf, _ := runLaunchInfoScriptLocally(t, h300, h300, "", "", "", false, []string{"CLAUDE_CODE_USE_FOUNDRY=1"})
		if got := inf.Models["claude"]; got.Model != "" || got.Effort != "" {
			t.Fatalf("Foundry 2.1.300 default must emit no model/effort, got %+v", got)
		}

		// Foundry on unknown version (None) -> no model (both default and sonnet/opus aliases)
		hNone := t.TempDir()
		_, inf, _ = runLaunchInfoScriptLocally(t, hNone, hNone, "", "", "", false, []string{"CLAUDE_CODE_USE_FOUNDRY=1"})
		if got := inf.Models["claude"]; got.Model != "" {
			t.Fatalf("Foundry unknown version default must emit no model, got %+v", got)
		}
		writeTestFile(t, filepath.Join(hNone, ".claude", "settings.json"), `{"model":"sonnet"}`)
		_, inf, _ = runLaunchInfoScriptLocally(t, hNone, hNone, "", "", "", false, []string{"CLAUDE_CODE_USE_FOUNDRY=1"})
		if got := inf.Models["claude"]; got.Model != "" {
			t.Fatalf("Foundry unknown version sonnet alias must emit no model, got %+v", got)
		}
		writeTestFile(t, filepath.Join(hNone, ".claude", "settings.json"), `{"model":"opus"}`)
		_, inf, _ = runLaunchInfoScriptLocally(t, hNone, hNone, "", "", "", false, []string{"CLAUDE_CODE_USE_FOUNDRY=1"})
		if got := inf.Models["claude"]; got.Model != "" {
			t.Fatalf("Foundry unknown version opus alias must emit no model, got %+v", got)
		}

		// Foundry on 2.1.332 -> Sonnet 5.5 default, Opus 5.5 for opus alias
		h332 := t.TempDir()
		installFakeClaudeVersion(t, h332, "2.1.332")
		_, inf, _ = runLaunchInfoScriptLocally(t, h332, h332, "", "", "", false, []string{"CLAUDE_CODE_USE_FOUNDRY=1"})
		if got := inf.Models["claude"]; got.Model != "claude-sonnet-5-5" || got.Source != "default" || got.Effort != "medium" {
			t.Fatalf("Foundry 2.1.332 default mismatch: got %+v", got)
		}

		// ANTHROPIC_DEFAULT_MODEL on 2.1.235 (< 2.1.236) and unknown version -> no model
		h235 := t.TempDir()
		installFakeClaudeVersion(t, h235, "2.1.235")
		_, inf, _ = runLaunchInfoScriptLocally(t, h235, h235, "", "", "", false, []string{"ANTHROPIC_DEFAULT_MODEL=sonnet"})
		if got := inf.Models["claude"]; got.Model != "" {
			t.Fatalf("ANTHROPIC_DEFAULT_MODEL on 2.1.235 must emit no model, got %+v", got)
		}
		hAdmNone := t.TempDir()
		_, inf, _ = runLaunchInfoScriptLocally(t, hAdmNone, hAdmNone, "", "", "", false, []string{"ANTHROPIC_DEFAULT_MODEL=claude-sonnet-5"})
		if got := inf.Models["claude"]; got.Model != "" {
			t.Fatalf("ANTHROPIC_DEFAULT_MODEL on unknown version must emit no model, got %+v", got)
		}

		// ANTHROPIC_DEFAULT_MODEL on 2.1.236 with explicit ID -> works
		h236 := t.TempDir()
		installFakeClaudeVersion(t, h236, "2.1.236")
		_, inf, _ = runLaunchInfoScriptLocally(t, h236, h236, "", "", "", false, []string{"ANTHROPIC_DEFAULT_MODEL=claude-sonnet-5"})
		if got := inf.Models["claude"]; got.Model != "claude-sonnet-5" || got.ModelEnv != "ANTHROPIC_DEFAULT_MODEL" {
			t.Fatalf("ANTHROPIC_DEFAULT_MODEL on 2.1.236 mismatch: got %+v", got)
		}

		// fable alias on 2.1.320 (< 2.1.321) -> no guess; on 2.1.321 -> claude-fable-5-2
		h320 := t.TempDir()
		installFakeClaudeVersion(t, h320, "2.1.320")
		writeTestFile(t, filepath.Join(h320, ".claude", "settings.json"), `{"model":"fable"}`)
		_, inf, _ = runLaunchInfoScriptLocally(t, h320, h320, "", "", "", false, nil)
		if got := inf.Models["claude"]; got.Model != "" {
			t.Fatalf("fable on 2.1.320 must emit no model, got %+v", got)
		}
		h321 := t.TempDir()
		installFakeClaudeVersion(t, h321, "2.1.321")
		writeTestFile(t, filepath.Join(h321, ".claude", "settings.json"), `{"model":"fable"}`)
		_, inf, _ = runLaunchInfoScriptLocally(t, h321, h321, "", "", "", false, nil)
		if got := inf.Models["claude"]; got.Model != "claude-fable-5-2" || got.Effort != "medium" {
			t.Fatalf("fable on 2.1.321 mismatch: got %+v", got)
		}
	})

	// Finding 7: best alias == opus from 2.1.321 (including ANTHROPIC_DEFAULT_OPUS_MODEL); older -> no guess.
	t.Run("Finding 7: Claude best alias", func(t *testing.T) {
		h348 := t.TempDir()
		installFakeClaudeVersion(t, h348, "2.1.348")
		_, inf, _ := runLaunchInfoScriptLocally(t, h348, h348, "", "", "", false, []string{"ANTHROPIC_DEFAULT_MODEL=best"})
		if got := inf.Models["claude"]; got.Model != "claude-opus-5-5" || got.Effort != "medium" || got.Source != "env" || got.ModelEnv != "ANTHROPIC_DEFAULT_MODEL" {
			t.Fatalf("ANTHROPIC_DEFAULT_MODEL=best on 2.1.348 mismatch: got %+v", got)
		}

		// best + ANTHROPIC_DEFAULT_OPUS_MODEL on 2.1.321
		h321 := t.TempDir()
		installFakeClaudeVersion(t, h321, "2.1.321")
		writeTestFile(t, filepath.Join(h321, ".claude", "settings.json"), `{"model":"best"}`)
		_, inf, _ = runLaunchInfoScriptLocally(t, h321, h321, "", "", "", false, []string{"ANTHROPIC_DEFAULT_OPUS_MODEL=claude-opus-4-7"})
		if got := inf.Models["claude"]; got.Model != "claude-opus-4-7" || got.Effort != "xhigh" || got.ModelEnv != "ANTHROPIC_DEFAULT_OPUS_MODEL" {
			t.Fatalf("best + ANTHROPIC_DEFAULT_OPUS_MODEL on 2.1.321 mismatch: got %+v", got)
		}

		// best on 2.1.320 (< 2.1.321) -> no guess even with ANTHROPIC_DEFAULT_OPUS_MODEL
		h320 := t.TempDir()
		installFakeClaudeVersion(t, h320, "2.1.320")
		writeTestFile(t, filepath.Join(h320, ".claude", "settings.json"), `{"model":"best"}`)
		_, inf, _ = runLaunchInfoScriptLocally(t, h320, h320, "", "", "", false, []string{"ANTHROPIC_DEFAULT_OPUS_MODEL=claude-opus-4-7"})
		if got := inf.Models["claude"]; got.Model != "" {
			t.Fatalf("best on 2.1.320 must emit no model, got %+v", got)
		}
	})

	// Finding 8: managed maxEffortLevel and settings env CLAUDE_CODE_EFFORT_LEVEL=auto|unset
	t.Run("Finding 8: managed maxEffortLevel and settings env auto/unset", func(t *testing.T) {
		home := t.TempDir()
		managedDir := t.TempDir()
		installFakeClaudeVersion(t, home, "2.1.348")
		writeTestFile(t, filepath.Join(managedDir, "managed-settings.json"), `{"maxEffortLevel":"low"}`)
		_, inf, ok := runConfigPyWithManagedDir(t, home, home, managedDir, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		if got := inf.Models["claude"]; got.Model != "claude-opus-5-5" || got.Effort != "medium" || got.MaxEffort != "low" {
			t.Fatalf("managed maxEffortLevel=low must emit raw effort=medium + max_effort=low, got %+v", got)
		}

		// settings env CLAUDE_CODE_EFFORT_LEVEL=auto overrides user modelSettings and shell effort
		hAuto := t.TempDir()
		installFakeClaudeVersion(t, hAuto, "2.1.348")
		writeTestFile(t, filepath.Join(hAuto, ".claude", "settings.json"), `{
			"modelSettings": {"claude-opus-5-5": {"effortLevel": "high"}},
			"env": {"CLAUDE_CODE_EFFORT_LEVEL": "auto"}
		}`)
		_, inf, _ = runLaunchInfoScriptLocally(t, hAuto, hAuto, "", "", "", false, []string{"CLAUDE_CODE_EFFORT_LEVEL=xhigh"})
		if got := inf.Models["claude"]; got.Model != "claude-opus-5-5" || got.Effort != "" {
			t.Fatalf("settings env CLAUDE_CODE_EFFORT_LEVEL=auto must suppress effort, got %+v", got)
		}
	})

	// Finding 9: fallbackAgentModels("claude") JSON omits efforts on haiku (unknown),
	// whereas confirmed unsupported Haiku 4.5 serializes explicit "efforts":[] and Haiku 5.5 gets 5 levels.
	t.Run("Finding 9: agentModelChoice JSON distinguishes missing vs empty efforts", func(t *testing.T) {
		fb := fallbackAgentModels("claude")
		var haikuRaw map[string]any
		for _, m := range fb {
			if m.Value == "haiku" {
				b, err := json.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(b, &haikuRaw); err != nil {
					t.Fatal(err)
				}
			}
		}
		if haikuRaw == nil {
			t.Fatalf("expected haiku in fallbackAgentModels")
		}
		if _, hasKey := haikuRaw["efforts"]; hasKey {
			t.Fatalf("fallback haiku must omit efforts (unknown), got %v", haikuRaw)
		}

		// Explicitly empty efforts must serialize as "efforts":[]
		unsupported := agentModelChoice{Value: "claude-haiku-4-5", Label: "Haiku 4.5", Efforts: []agentModelEffort{}}
		b, err := json.Marshal(unsupported)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `"efforts":[]`) {
			t.Fatalf("explicitly empty efforts must serialize as \"efforts\":[], got %s", string(b))
		}
	})
}

// TestRound3ReviewFindings covers all Go/script findings from Round 3 (.brief/review2.md & .brief/round3.md).
// A cached answer that repeats an earlier check of the installed agents expires with that check.
func TestAgentLaunchInfoCacheEndsWithReusedCheck(t *testing.T) {
	now := time.Unix(1_750_000_000, 0)
	var c agentLaunchMetaCache
	put := func(dir string, checkedAt time.Time) agentLaunchCacheKey {
		k := agentLaunchCacheKey{ownerID: 1, hostID: 2, sessID: "s", dir: dir}
		info := AgentLaunchInfo{}
		info.Preflight.CheckedAt = checkedAt.Unix()
		info.Preflight.Agents = map[string]string{"codex": "missing"}
		c.put(k, info, now)
		return k
	}
	reused := put("~/a", now.Add(-agentCapReuseTTL+10*time.Second))
	fresh := put("~/b", now)
	if _, ok := c.get(reused, now.Add(9*time.Second)); !ok {
		t.Fatal("the reused check is still valid, its answer must be too")
	}
	if _, ok := c.get(reused, now.Add(11*time.Second)); ok {
		t.Fatal("the reused check has expired, its answer must not be served")
	}
	if _, ok := c.get(fresh, now.Add(agentLaunchInfoCacheTTL-time.Second)); !ok {
		t.Fatal("a fresh check keeps the normal cache time")
	}
}

func TestRound3ReviewFindings(t *testing.T) {
	// Finding 2: reusing cached host capabilities must preserve the host cache's real CheckedAt,
	// never stamping now.Unix() and prolonging the 5-minute TTL.
	t.Run("Finding 2: reused cached caps keep real CheckedAt", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		root := t.TempDir()

		sessID := herdrExecEnv(t, h, adm, hd, root, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "raw_dir=$2") {
				idx := strings.Index(cmd, " corral '")
				n := ""
				if idx >= 0 {
					rest := cmd[idx+len(" corral '"):]
					if end := strings.IndexByte(rest, '\''); end > 0 {
						n = rest[:end]
					}
				}
				return sshExecReply(n+" dir=ok\n"+n+" backend=ok\n"+n+" done=1\n", 0)
			}
			return nil
		})
		rHosts := adm.do("GET", "/api/hosts", nil)
		mustStatus(t, rHosts, http.StatusOK, "hosts")
		var hostList []struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(rHosts.Body, &hostList); err != nil || len(hostList) == 0 {
			t.Fatalf("hosts list: %v", err)
		}
		hostID := hostList[0].ID
		rMe := adm.do("GET", "/api/me", nil)
		mustStatus(t, rMe, http.StatusOK, "me")
		ownerID := int64(rMe.json()["id"].(float64))

		cachedAt := time.Now().Add(-290 * time.Second).Unix()
		caps := &store.HostCapabilities{
			Herdr:     store.CapInstalled,
			CheckedAt: cachedAt,
			Agents: map[string]string{
				"claude":   store.CapInstalled,
				"codex":    store.CapMissing,
				"opencode": store.CapMissing,
				"agy":      store.CapMissing,
				"devin":    store.CapMissing,
			},
		}
		if err := h.srv.store.SaveHostCapabilities(t.Context(), ownerID, hostID, caps); err != nil {
			t.Fatal(err)
		}

		r := adm.do("GET", "/api/sessions/"+sessID+"/agent-launch-info?dir=%2Fwork", nil)
		mustStatus(t, r, http.StatusOK, "reused caps launch-info")
		var got AgentLaunchInfo
		if err := json.Unmarshal(r.Body, &got); err != nil {
			t.Fatal(err)
		}
		if got.Preflight.PreflightFailed {
			t.Fatalf("expected non-failed preflight, got %+v", got.Preflight)
		}
		if got.Preflight.CheckedAt != cachedAt {
			t.Fatalf("reused cached caps must keep CheckedAt=%d, got %d (diff=%ds)", cachedAt, got.Preflight.CheckedAt, got.Preflight.CheckedAt-cachedAt)
		}
	})

	// Finding 4: small Codex TOML fallback parser (no tomllib) must skip multi-line
	// arrays on unrelated keys (respecting strings, nested brackets, comments), and
	// mark read_failed if an array never closes.
	t.Run("Finding 4: Codex fallback parser multi-line TOML arrays", func(t *testing.T) {
		cacheJSON := `{"models":[{"slug":"gpt-6.3-astra","visibility":"list","priority":1,"default_reasoning_level":"medium"}]}`
		home := t.TempDir()
		writeTestFile(t, filepath.Join(home, ".codex", "models_cache.json"), cacheJSON)
		writeTestFile(t, filepath.Join(home, ".codex", "config.toml"), `
model = "gpt-5"
model_reasoning_effort = "high"

notify = [ # opening comment
  "python3", # comment with ] inside
  "/opt/[weird]/notify.py",
  ["nested", 'single ] quote'],
]

[mcp_servers.x]
command = "node"
args = [
  "-y",
  "[profiles.fake]",
]

[projects."/path"]
trust_level = "trusted"
`)
		_, info, ok := runConfigPyNoTomllib(t, home, home, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		if got := info.Models["codex"]; got.Model != "gpt-5" || got.Effort != "high" {
			t.Fatalf("no-tomllib multi-line array config must parse gpt-5/high, got %+v", got)
		}

		// Unclosed multi-line array -> must fail (read_failed, no guess from models_cache.json)
		homeUnclosed := t.TempDir()
		writeTestFile(t, filepath.Join(homeUnclosed, ".codex", "models_cache.json"), cacheJSON)
		writeTestFile(t, filepath.Join(homeUnclosed, ".codex", "config.toml"), `
model = "gpt-5"
notify = [
  "python3",
  "/opt/notify.py",
`)
		_, infoBad, ok := runConfigPyNoTomllib(t, homeUnclosed, homeUnclosed, nil)
		if !ok {
			t.Fatalf("parse failed")
		}
		if got, exists := infoBad.Models["codex"]; exists && (got.Model != "" || got.Effort != "") {
			t.Fatalf("unclosed multi-line array must emit no guess, got %+v", got)
		}
	})

	// Finding 5: host script sends raw configured effort + max_effort cap (NOT lowered
	// for the default model); lowering happens in one place on the page.
	t.Run("Finding 5: host sends raw effort without lowering for default model", func(t *testing.T) {
		h := t.TempDir()
		installFakeClaudeVersion(t, h, "2.1.348")
		writeTestFile(t, filepath.Join(h, ".claude", "settings.json"), `{"model":"claude-opus-4-6"}`)
		_, inf, _ := runLaunchInfoScriptLocally(t, h, h, "", "", "", false, []string{"CLAUDE_CODE_EFFORT_LEVEL=xhigh"})
		got := inf.Models["claude"]
		if got.Model != "claude-opus-4-6" || got.Effort != "xhigh" || got.EffortSource != "env" || got.EffortEnv != "CLAUDE_CODE_EFFORT_LEVEL" {
			t.Fatalf("host must send raw effort=xhigh (not lowered to high), got %+v", got)
		}
	})

	// Finding 6: host emits alias_target_claude_haiku=claude-haiku-4-5 on Foundry 2.1.348.
	t.Run("Finding 6: Foundry haiku alias target is claude-haiku-4-5", func(t *testing.T) {
		h := t.TempDir()
		installFakeClaudeVersion(t, h, "2.1.348")
		raw, inf, _ := runLaunchInfoScriptLocally(t, h, h, "", "", "", false, []string{"CLAUDE_CODE_USE_FOUNDRY=1"})
		if !strings.Contains(raw, " alias_target_claude_haiku=claude-haiku-4-5\n") {
			t.Fatalf("expected alias_target_claude_haiku=claude-haiku-4-5 in output, got:\n%s", raw)
		}
		if got := inf.Models["claude"].AliasTargets["haiku"]; got != "claude-haiku-4-5" {
			t.Fatalf("parsed AliasTargets[haiku]=%q, want claude-haiku-4-5", got)
		}
	})

	// Finding 7: host emits alias_target_claude_best=unknown on Claude Code 2.1.320.
	t.Run("Finding 7: Claude 2.1.320 best alias target is unknown", func(t *testing.T) {
		h := t.TempDir()
		installFakeClaudeVersion(t, h, "2.1.320")
		raw, inf, _ := runLaunchInfoScriptLocally(t, h, h, "", "", "", false, nil)
		if !strings.Contains(raw, " alias_target_claude_best=unknown\n") {
			t.Fatalf("expected alias_target_claude_best=unknown in output, got:\n%s", raw)
		}
		if got := inf.Models["claude"].AliasTargets["best"]; got != "unknown" {
			t.Fatalf("parsed AliasTargets[best]=%q, want unknown", got)
		}
	})

	// Finding 8: ANTHROPIC_DEFAULT_OPUS_MODEL / ANTHROPIC_DEFAULT_SONNET_MODEL must NEVER
	// decide which family is the account default when the version threshold fails.
	t.Run("Finding 8: family env override does not override account default version gate", func(t *testing.T) {
		h270 := t.TempDir()
		installFakeClaudeVersion(t, h270, "2.1.270")
		_, inf, _ := runLaunchInfoScriptLocally(t, h270, h270, "", "", "", false, []string{"ANTHROPIC_DEFAULT_OPUS_MODEL=claude-opus-4-6"})
		if got := inf.Models["claude"]; got.Model != "" || got.AliasTargets["default"] != "unknown" || got.AliasTargets["opus"] != "claude-opus-4-6" {
			t.Fatalf("2.1.270 Pro + ANTHROPIC_DEFAULT_OPUS_MODEL mismatch, got %+v", got)
		}

		hF331 := t.TempDir()
		installFakeClaudeVersion(t, hF331, "2.1.331")
		_, inf, _ = runLaunchInfoScriptLocally(t, hF331, hF331, "", "", "", false, []string{
			"CLAUDE_CODE_USE_FOUNDRY=1",
			"ANTHROPIC_DEFAULT_SONNET_MODEL=claude-sonnet-4-6",
		})
		if got := inf.Models["claude"]; got.Model != "" || got.AliasTargets["default"] != "unknown" || got.AliasTargets["sonnet"] != "claude-sonnet-4-6" {
			t.Fatalf("Foundry 2.1.331 + ANTHROPIC_DEFAULT_SONNET_MODEL mismatch, got %+v", got)
		}
	})
}

// TestClaudeLaunchMatrixSharedJSON runs the shared cross-layer JSON matrix
// (version x provider x override x alias x level) through both the host Python
// script and the Go reference parser; the web test runs the exact same JSON
// through the host script + newAgentPolicy.ts.
func TestClaudeLaunchMatrixSharedJSON(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "claude_launch_matrix.json"))
	if err != nil {
		t.Fatalf("read claude_launch_matrix.json: %v", err)
	}
	var cases []struct {
		Name            string            `json:"name"`
		Version         string            `json:"version"`
		Provider        string            `json:"provider"`
		Env             map[string]string `json:"env"`
		UserSettings    map[string]any    `json:"user_settings"`
		ProjectSettings map[string]any    `json:"project_settings"`
		ManagedSettings map[string]any    `json:"managed_settings"`
		OrgDefaultCache any               `json:"org_default_cache"`
		WantHost        struct {
			Model        string            `json:"model"`
			Source       string            `json:"source"`
			ModelEnv     string            `json:"model_env"`
			Effort       string            `json:"effort"`
			EffortSource string            `json:"effort_source"`
			MaxEffort    string            `json:"max_effort"`
			EffortUnset  bool              `json:"effort_unset"`
			AliasTargets map[string]string `json:"alias_targets"`
		} `json:"want_host"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("unmarshal claude_launch_matrix.json: %v", err)
	}
	if len(cases) < 15 {
		t.Fatalf("expected >= 15 matrix cases, got %d", len(cases))
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			home := t.TempDir()
			proj := filepath.Join(home, "proj")
			managed := t.TempDir()
			if err := os.MkdirAll(proj, 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.Version != "" {
				installFakeClaudeVersion(t, home, tc.Version)
			}
			if tc.UserSettings != nil {
				b, _ := json.Marshal(tc.UserSettings)
				writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), string(b))
			}
			if tc.ProjectSettings != nil {
				b, _ := json.Marshal(tc.ProjectSettings)
				writeTestFile(t, filepath.Join(proj, ".claude", "settings.json"), string(b))
			}
			if tc.ManagedSettings != nil {
				b, _ := json.Marshal(tc.ManagedSettings)
				writeTestFile(t, filepath.Join(managed, "managed-settings.json"), string(b))
			}
			if tc.OrgDefaultCache != nil {
				b, _ := json.Marshal(map[string]any{"orgModelDefaultCache": tc.OrgDefaultCache})
				writeTestFile(t, filepath.Join(home, ".claude.json"), string(b))
			}
			var extraEnv []string
			shellEnv := map[string]string{}
			if tc.Provider == "foundry" {
				extraEnv = append(extraEnv, "CLAUDE_CODE_USE_FOUNDRY=1")
				shellEnv["CLAUDE_CODE_USE_FOUNDRY"] = "1"
			}
			for k, v := range tc.Env {
				extraEnv = append(extraEnv, k+"="+v)
				shellEnv[k] = v
			}

			_, info, ok := runConfigPyWithManagedDir(t, home, proj, managed, extraEnv)
			if !ok {
				t.Fatalf("python script failed")
			}
			got := info.Models["claude"]
			if got.Model != tc.WantHost.Model {
				t.Fatalf("model=%q, want %q (full=%+v)", got.Model, tc.WantHost.Model, got)
			}
			if tc.WantHost.Source != "" && got.Source != tc.WantHost.Source {
				t.Fatalf("source=%q, want %q (full=%+v)", got.Source, tc.WantHost.Source, got)
			}
			if tc.WantHost.ModelEnv != "" && got.ModelEnv != tc.WantHost.ModelEnv {
				t.Fatalf("model_env=%q, want %q (full=%+v)", got.ModelEnv, tc.WantHost.ModelEnv, got)
			}
			if got.Effort != tc.WantHost.Effort {
				t.Fatalf("effort=%q, want %q (full=%+v)", got.Effort, tc.WantHost.Effort, got)
			}
			if tc.WantHost.EffortSource != "" && got.EffortSource != tc.WantHost.EffortSource {
				t.Fatalf("effort_source=%q, want %q (full=%+v)", got.EffortSource, tc.WantHost.EffortSource, got)
			}
			if tc.WantHost.MaxEffort != "" && got.MaxEffort != tc.WantHost.MaxEffort {
				t.Fatalf("max_effort=%q, want %q (full=%+v)", got.MaxEffort, tc.WantHost.MaxEffort, got)
			}
			if tc.WantHost.EffortUnset && !got.EffortUnset {
				t.Fatalf("expected effort_unset=true, got %+v", got)
			}
			for ak, wantT := range tc.WantHost.AliasTargets {
				if got.AliasTargets[ak] != wantT {
					t.Fatalf("alias_targets[%q]=%q, want %q (all=%+v)", ak, got.AliasTargets[ak], wantT, got.AliasTargets)
				}
			}

			// Verify Go reference parser matches Python script when no managed dir override is used.
			if tc.ManagedSettings == nil {
				goGot := readLocalAgentConfigs(home, proj, shellEnv)["claude"]
				if !reflect.DeepEqual(goGot, got) {
					t.Fatalf("go ref vs py mismatch:\ngo=%+v\npy=%+v", goGot, got)
				}
			}
		})
	}
}
