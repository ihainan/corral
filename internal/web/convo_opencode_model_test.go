package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenCodeModelsParsingAndRanking(t *testing.T) {
	rawModels := []byte(`{"data":[
		{"id":"gpt-6-sol","providerID":"openrouter","name":"GPT 6 Sol","variants":[{"id":"low"},{"id":"high"}]},
		{"id":"deepseek-v4-pro","providerID":"opencode-go","name":"DeepSeek V4 Pro","variants":[{"id":"low"},{"id":"medium"},{"id":"max"}]},
		{"id":"claude-opus-5-5","providerID":"devin","name":"Claude Opus 5.5","variants":[{"id":"low"},{"id":"high"}]}
	]}`)
	rawProvs := []byte(`{"data":[{"id":"opencode-go"},{"id":"openrouter"}]}`)

	models := parseOpenCodeModels(rawModels)
	provs := parseOpenCodeProviders(rawProvs)
	cur := ocSessionRef{Agent: "build", ProviderID: "devin", ModelID: "claude-opus-5-5", Variant: "high"}
	opts := ocModelOpts(models, provs, cur)

	if len(opts) != 2 {
		t.Fatalf("expected 2 filtered models (devin + opencode-go, excluding openrouter), got %d: %+v", len(opts), opts)
	}
	if opts[0].Label != "devin/claude-opus-5-5" || !opts[0].Current || len(opts[0].Efforts) != 2 {
		t.Fatalf("opts[0] = %+v", opts[0])
	}
	if opts[1].Label != "opencode-go/deepseek-v4-pro" || opts[1].Current || len(opts[1].Efforts) != 3 {
		t.Fatalf("opts[1] = %+v", opts[1])
	}

	p, id, ok := splitOpenCodeModelRef("opencode-go/deepseek-v4-pro")
	if !ok || p != "opencode-go" || id != "deepseek-v4-pro" {
		t.Fatalf("splitOpenCodeModelRef failed: %q %q %v", p, id, ok)
	}
	if _, _, ok := splitOpenCodeModelRef("bad-no-slash"); ok {
		t.Fatalf("expected false for missing slash")
	}
}

func TestOpenCodeDefaultModelCommand(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	// Command quotes cwd safely and uses python3 -I.
	cmdQuoted := ocDefaultModelCommand("/tmp/my proj's dir")
	if !strings.Contains(cmdQuoted, "python3 -I -c ") || !strings.Contains(cmdQuoted, `'/tmp/my proj'\''s dir'`) {
		t.Fatalf("unexpected ocDefaultModelCommand: %s", cmdQuoted)
	}

	runCmd := func(cwd, xdg string) string {
		t.Helper()
		c := exec.Command("sh", "-c", ocDefaultModelCommand(cwd))
		c.Env = append(os.Environ(), "XDG_CONFIG_HOME="+xdg, "HOME="+xdg)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("ocDefaultModelCommand failed: %v (out=%q)", err, string(out))
		}
		if len(out) > 256 {
			t.Fatalf("output exceeded 256 bytes: %d", len(out))
		}
		return strings.TrimSpace(string(out))
	}

	// 1. Project JSONC with apiKey secret and agent.build.model fallback:
	//    only the model ref is printed, never apiKey or other config fields.
	proj := t.TempDir()
	xdg := t.TempDir()
	jsonc := `{
		// default config with secret
		"provider": { "custom": { "options": { "apiKey": "sk-secret-DO-NOT-LEAK", "baseURL": "https://example.com/v1" } } },
		/* block comment */
		"agent": {
			"build": { "model": "devin/claude-opus-5-5", },
		},
	}`
	if err := os.WriteFile(filepath.Join(proj, "opencode.jsonc"), []byte(jsonc), 0o600); err != nil {
		t.Fatal(err)
	}
	got := runCmd(proj, xdg)
	if got != "devin/claude-opus-5-5" {
		t.Fatalf("jsonc fallback got %q", got)
	}
	if strings.Contains(got, "sk-secret") {
		t.Fatalf("secret leaked in output: %q", got)
	}

	// 2. Top-level model takes precedence over agent.build.model.
	if err := os.WriteFile(filepath.Join(proj, "opencode.json"), []byte(`{"model":"opencode-go/deepseek-v4-pro","provider":{"x":{"apiKey":"sk-top"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runCmd(proj, xdg); got != "opencode-go/deepseek-v4-pro" {
		t.Fatalf("top-level model got %q", got)
	}

	// 3. Invalid model without provider/id yields empty output.
	emptyProj := t.TempDir()
	if err := os.WriteFile(filepath.Join(emptyProj, "opencode.json"), []byte(`{"model":"no-slash","apiKey":"sk-never"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runCmd(emptyProj, xdg); got != "" {
		t.Fatalf("invalid model should yield empty output, got %q", got)
	}
}

func TestParseCodexConfigDefault(t *testing.T) {
	toml := `
# comment
model = "gpt-6-sol"
model_reasoning_effort = "High"

[profiles.fast]
model = "gpt-6-mini"
`
	m, e := parseCodexConfigDefault([]byte(toml))
	if m != "gpt-6-sol" || e != "high" {
		t.Fatalf("got model=%q effort=%q", m, e)
	}
}
