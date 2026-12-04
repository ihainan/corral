package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/term"
)

func TestAgentDir(t *testing.T) {
	for in, want := range map[string]string{
		"/home/a/proj": "/home/a/proj", "/home/a/../b/": "/home/b", "~": "~", "~/x/../y": "~/y", "~/../../etc": "~/etc",
		"proj": "", "": "", "~x": "", "/a\nb": "",
	} {
		got, ok := agentDir(in)
		if (want == "") == ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
}

func TestAgentNames(t *testing.T) {
	if l := agentLabel(" a\tb ", "/x/proj"); l != "ab" {
		t.Errorf("label %q", l)
	}
	if l := agentLabel("", "/x/proj"); l != "proj" {
		t.Errorf("label from the folder %q", l)
	}
	for in, want := range map[string]string{"Fix login bug": "fix-login-bug", "修复登录": "claude", "--x--": "x", "a/b": "a-b", "2026-project": "claude-2026-project"} {
		if n := agentNameBase(in, "claude"); n != want {
			t.Errorf("%q: %q", in, n)
		}
	}
	// (herdr's rule: a lowercase letter first, then letters, digits, - and _, at most 32; one each)
	a, b := agentName("2026-project with a very long name indeed", "claude"), agentName("2026-project with a very long name indeed", "claude")
	if a == b || len(a) > 32 || a[0] < 'a' || a[0] > 'z' || strings.Trim(a, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
		t.Errorf("names %q %q", a, b)
	}
	if n := claudeProjectName("/home/a/b_c.d"); n != "-home-a-b-c-d" {
		t.Errorf("project %q", n)
	}
}

func TestReadSessionHead(t *testing.T) {
	head := []byte(`{"type":"permission-mode","permissionMode":"default"}
{"type":"user","isMeta":true,"cwd":"/home/a/p","message":{"role":"user","content":"<local-command-caveat>x"}}
{"type":"user","cwd":"/home/a/p","message":{"role":"user","content":"fix the login page"}}
{"type":"ai-title","aiTitle":"Login fix"}
{"type":"user","cwd":"/home/a/p","message":{"role":"user","content":"and the tests"}}
{"type":"assis`)
	cs, cwd := readSessionHead(head)
	if cwd != "/home/a/p" || cs.First != "fix the login page" || cs.Title != "Login fix" {
		t.Fatalf("%+v %q", cs, cwd)
	}
}

// A request said again (its key) gets the first one's answer; another one
// meanwhile, in the same session, waits for none: it is refused.
func TestNewAgentsOnce(t *testing.T) {
	var a newAgents
	r, first, busy := a.take("s\x00u\x00k1", "s\x00u")
	if !first || busy {
		t.Fatal("the first")
	}
	if _, first, busy := a.take("s\x00u\x00k2", "s\x00u"); first || !busy {
		t.Fatal("another meanwhile: not refused")
	}
	if r2, first, _ := a.take("s\x00u\x00k1", "s\x00u"); first || r2 != r {
		t.Fatal("said again meanwhile: not the same")
	}
	a.finish("s\x00u\x00k1", "s\x00u", r, 200, []byte(`{"pane":"p1"}`))
	if r2, first, _ := a.take("s\x00u\x00k1", "s\x00u"); first || string(r2.body) != `{"pane":"p1"}` {
		t.Fatal("said again after: not its answer")
	}
	if _, first, busy := a.take("s\x00u\x00k3", "s\x00u"); !first || busy {
		t.Fatal("after it: a new one")
	}
}

func TestAgentStartCmdWorktree(t *testing.T) {
	// The agent's own arguments (after herdr's --), each quoted; Claude
	// Code's question hook first (see askhook_test).
	tail := func(c string) string {
		c = strings.TrimSuffix(c, " 2>&1")
		if i := strings.Index(c, " -- "); i >= 0 {
			c = c[i+4:]
			if strings.HasPrefix(c, "'--settings' ") {
				if j := strings.Index(c, "}' "); j >= 0 {
					return c[j+3:]
				}
				return ""
			}
			return c
		}
		return ""
	}
	const id = "0b5d3f0e-1c1a-4f7e-9d1e-2a3b4c5d6e7f"
	cases := []struct {
		kind, resume string
		worktree     bool
		want         string
		fork         bool
	}{
		{"claude", "", false, "", false},
		{"claude", "", true, "'-w'", false},
		{"codex", "", true, "'--worktree'", false},
		{"codex", "", false, "", false},
		{"opencode", "", true, "", false}, // (none of its own)
		{"claude", id, false, "'--resume' '" + id + "'", false},
		// (A copy: Claude Code's own flag; Codex's own subcommand.)
		{"claude", id, false, "'--resume' '" + id + "' '--fork-session'", true},
		{"codex", id, false, "'fork' '" + id + "'", true},
	}
	for _, c := range cases {
		cmd := agentStartCmd("/run/h.sock", "w1:p1", "proj", c.kind, agentStart{resume: c.resume, fork: c.fork, worktree: c.worktree})
		if got := tail(cmd); got != c.want {
			t.Fatalf("%s resume=%q worktree=%v: agent's args %q, want %q (%s)", c.kind, c.resume, c.worktree, got, c.want, cmd)
		}
		if !strings.Contains(cmd, "herdr agent start 'proj' --kind '"+c.kind+"' --pane 'w1:p1'") {
			t.Fatalf("herdr's part changed: %s", cmd)
		}
	}
}

func TestAgentModelValidationAndInjectionRejected(t *testing.T) {
	valid := []struct {
		kind, model string
	}{
		{"claude", ""},
		{"claude", "opus"},
		{"claude", "opus[1m]"},
		{"claude", "claude-opus-5-5"},
		{"claude", "us.anthropic.claude-sonnet-5-5-v1:0"},
		{"claude", "claude-sonnet-5-5@20260101"},
		{"codex", "gpt-5.3-codex"},
		{"opencode", "opencode-go/deepseek-v4-pro"},
		{"opencode", "openrouter/openai/gpt-5:free"},
		{"agy", "gemini-4-neon-high"},
		{"devin", "swe-2-high"},
	}
	for _, tc := range valid {
		if !agentModelOK(tc.kind, tc.model) {
			t.Errorf("agentModelOK(%q, %q) = false, want true", tc.kind, tc.model)
		}
	}

	invalid := []string{
		"-flag",
		"--model=x",
		"opus; rm -rf /",
		"opus$(whoami)",
		"opus`id`",
		"opus | cat /etc/passwd",
		"opus && echo hi",
		"opus' --evil",
		`opus" --evil`,
		"opus\nid",
		"opus\x00id",
		"Opus 5.5",
		strings.Repeat("a", 129),
	}
	for _, bad := range invalid {
		for _, kind := range []string{"claude", "codex", "opencode", "agy", "devin"} {
			if agentModelOK(kind, bad) {
				t.Errorf("agentModelOK(%q, %q) = true, want false", kind, bad)
			}
		}
	}
	if agentModelOK("pi", "gpt-5") {
		t.Errorf("agentModelOK(pi, gpt-5) = true, want false")
	}
}

func TestAgentStartCmdAndTmuxCmdWithModel(t *testing.T) {
	cases := []struct {
		kind   string
		model  string
		prompt string
		want   []string
	}{
		{"claude", "opus[1m]", "", []string{"--model", "opus[1m]"}},
		{"codex", "gpt-5.3-codex", "", []string{"--model", "gpt-5.3-codex"}},
		{"opencode", "opencode-go/deepseek-v4-pro", "", []string{"--model", "opencode-go/deepseek-v4-pro"}},
		{"agy", "gemini-4-neon-high", "", []string{"--model", "gemini-4-neon-high"}},
		{"devin", "swe-2-high", "fix bug", []string{"--model", "swe-2-high", "--", "fix bug"}},
	}
	for _, tc := range cases {
		how := agentStart{model: tc.model, prompt: tc.prompt}
		args := agentArgs(tc.kind, how)
		// Claude prepends --settings <inline>; check suffix matches want.
		got := args
		if tc.kind == "claude" && len(got) >= 2 && got[0] == "--settings" {
			got = got[2:]
		}
		if len(got) != len(tc.want) {
			t.Fatalf("%s args = %q, want %q", tc.kind, got, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Fatalf("%s args[%d] = %q, want %q", tc.kind, i, got[i], tc.want[i])
			}
		}
		// Quoted in both herdr agentStartCmd and tmux agentTmuxCmd.
		hcmd := agentStartCmd("/run/h.sock", "w1:p1", "proj", tc.kind, how)
		if !strings.Contains(hcmd, "'--model' '"+tc.model+"'") {
			t.Fatalf("%s herdr cmd missing quoted --model: %s", tc.kind, hcmd)
		}
		tcmd := agentTmuxCmd("sess", "/work", tc.kind, "", how)
		if !strings.Contains(tcmd, "--model") || !strings.Contains(tcmd, tc.model) {
			t.Fatalf("%s tmux cmd missing --model: %s", tc.kind, tcmd)
		}
	}
	// Unsafe model is dropped even if somehow passed directly to agentArgs.
	if args := agentArgs("codex", agentStart{model: "gpt;rm -rf /"}); len(args) != 0 {
		t.Fatalf("unsafe model leaked into agentArgs: %q", args)
	}
}

func TestAPINewAgentRejectsInvalidModel(t *testing.T) {
	h := newHarness(t)
	a := h.member(h.admin(), "alice")
	r := a.do("POST", "/api/sessions/nonexistent/agents", map[string]any{
		"dir":   "/tmp",
		"kind":  "codex",
		"model": "gpt-5; id",
		"key":   "12345678",
	})
	mustStatus(t, r, http.StatusBadRequest, "reject injection model")
	if r.json()["error"] != "invalid_model" {
		t.Fatalf("got error=%v, want invalid_model", r.json()["error"])
	}
	// Model cannot be combined with resume.
	r = a.do("POST", "/api/sessions/nonexistent/agents", map[string]any{
		"dir":    "/tmp",
		"kind":   "claude",
		"resume": "0b5d3f0e-1c1a-4f7e-9d1e-2a3b4c5d6e7f",
		"model":  "opus",
		"key":    "12345679",
	})
	mustStatus(t, r, http.StatusBadRequest, "reject model with resume")
}

func TestCachedAgentModelsAllKinds(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	const hostID int64 = 777123
	now := time.Now().Unix()

	// Seed Claude host cache.
	claudeRows, _ := json.Marshal([]modelOpt{
		{Label: "Opus 5.5", Desc: "Best for complex work"},
		{Label: "Opus 5.5 (1M context)", Desc: "Long context"},
		{Label: "Sonnet 5.5", Desc: "Balanced"},
	})
	if err := h.srv.store.PutModelList(ctx, claudeHostModelStoreKey(hostID), now, claudeRows); err != nil {
		t.Fatal(err)
	}
	gotClaude := h.srv.cachedAgentModels(ctx, hostID, "claude")
	if len(gotClaude) != 3 || gotClaude[0].Value != "opus" || gotClaude[1].Value != "opus[1m]" || gotClaude[2].Value != "sonnet" {
		t.Fatalf("claude cached models = %+v", gotClaude)
	}

	// Seed Codex cache in SQLite.
	codexRows, _ := json.Marshal([]modelOpt{
		{Label: "GPT-5.3 Codex", Slug: "gpt-5.3-codex", Desc: "Flagship"},
	})
	if err := h.srv.store.PutModelList(ctx, codexModelStoreKey(hostID, "api.openai.com", "key"), now, codexRows); err != nil {
		t.Fatal(err)
	}
	gotCodex := h.srv.cachedAgentModels(ctx, hostID, "codex")
	if len(gotCodex) != 1 || gotCodex[0].Value != "gpt-5.3-codex" {
		t.Fatalf("codex cached models = %+v", gotCodex)
	}

	// Seed OpenCode cache in SQLite.
	ocRaw, _ := json.Marshal(storedOCModelCache{
		Providers: []string{"opencode-go"},
		Models:    []ocModelItem{{ID: "deepseek-v4-pro", ProviderID: "opencode-go", Name: "DeepSeek V4 Pro"}},
	})
	if err := h.srv.store.PutModelList(ctx, ocModelStoreKey(hostID), now, ocRaw); err != nil {
		t.Fatal(err)
	}
	gotOC := h.srv.cachedAgentModels(ctx, hostID, "opencode")
	if len(gotOC) != 1 || gotOC[0].Value != "opencode-go/deepseek-v4-pro" {
		t.Fatalf("opencode cached models = %+v", gotOC)
	}

	// Seed Agy cache in SQLite.
	agyRaw, _ := marshalAgyGroups([]agyModelGroup{{
		baseID: "gemini-4-neon", display: "Gemini 4 Neon",
		variants: []agyModelVariant{
			{id: "gemini-4-neon-high", display: "Gemini 4 Neon (High)", effort: "high"},
		},
	}})
	if err := h.srv.store.PutModelList(ctx, agyModelStoreKey(hostID), now, agyRaw); err != nil {
		t.Fatal(err)
	}
	gotAgy := h.srv.cachedAgentModels(ctx, hostID, "agy")
	if len(gotAgy) != 1 || gotAgy[0].Value != "gemini-4-neon-high" {
		t.Fatalf("agy cached models = %+v", gotAgy)
	}

	// Seed Devin cache in SQLite.
	dvRaw, _ := json.Marshal(devinModelCatalog{
		Source: "cache",
		Groups: []devinModelGroup{{
			Name: "SWE-2", BaseSlug: "swe-2", DefaultSlug: "swe-2-high",
			Variants: []devinModelVariant{
				{Slug: "swe-2-medium", Effort: "medium"},
				{Slug: "swe-2-high", Effort: "high"},
			},
		}},
	})
	if err := h.srv.store.PutModelList(ctx, devinModelStoreKey(hostID), now, dvRaw); err != nil {
		t.Fatal(err)
	}
	gotDevin := h.srv.cachedAgentModels(ctx, hostID, "devin")
	if len(gotDevin) != 2 || gotDevin[0].Value != "swe-2-high" || gotDevin[1].Value != "swe-2-medium" {
		t.Fatalf("devin cached models = %+v", gotDevin)
	}
}

func TestAgentModelPersistenceAcrossRestart(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	const hostID int64 = 888456
	t.Cleanup(func() {
		codexModelsCacheMu.Lock()
		for k := range codexModelsCache {
			if strings.HasPrefix(k, "codex:888456\x00") {
				delete(codexModelsCache, k)
			}
		}
		codexModelsCacheMu.Unlock()
		ocModelCache.mu.Lock()
		delete(ocModelCache.m, hostID)
		ocModelCache.mu.Unlock()
		agyModelsCacheMu.Lock()
		delete(agyModelsCache, hostID)
		agyModelsCacheMu.Unlock()
		devinModelsCacheMu.Lock()
		delete(devinModelsCache, hostID)
		devinModelsCacheMu.Unlock()
	})

	// 1. Write all 5 agent kinds through their persistence layers.
	claudeRows, _ := json.Marshal([]modelOpt{{Label: "Opus 5.5"}, {Label: "Sonnet 5.5"}})
	if err := h.srv.store.PutModelList(ctx, claudeHostModelStoreKey(hostID), time.Now().Unix(), claudeRows); err != nil {
		t.Fatal(err)
	}
	h.srv.noteCodexModels(ctx, hostID, "api.openai.com", "key", []modelOpt{
		{Label: "GPT-5.3 Codex", Slug: "gpt-5.3-codex"},
	})
	ocRaw, _ := json.Marshal(storedOCModelCache{
		Providers: []string{"anthropic"},
		Models:    []ocModelItem{{ID: "claude-sonnet-4", ProviderID: "anthropic", Name: "Claude Sonnet 4"}},
	})
	if err := h.srv.store.PutModelList(ctx, ocModelStoreKey(hostID), time.Now().Unix(), ocRaw); err != nil {
		t.Fatal(err)
	}
	agyRaw, _ := marshalAgyGroups([]agyModelGroup{{
		baseID: "gemini-4-neon", display: "Gemini 4 Neon",
		variants: []agyModelVariant{{id: "gemini-4-neon-high", display: "Gemini 4 Neon (High)", effort: "high"}},
	}})
	if err := h.srv.store.PutModelList(ctx, agyModelStoreKey(hostID), time.Now().Unix(), agyRaw); err != nil {
		t.Fatal(err)
	}
	// Devin DB-derived catalog must also persist across restart when no richer catalog exists.
	h.srv.storeDevinCatalog(ctx, hostID, devinModelCatalog{
		Source: "db",
		Groups: []devinModelGroup{{
			Name: "Claude Opus", BaseSlug: "claude-opus", DefaultSlug: "claude-opus-high",
			Variants: []devinModelVariant{{Slug: "claude-opus-high", Effort: "high"}},
		}},
	})

	// 2. Simulate gateway restart by clearing every in-memory model cache.
	codexModelsCacheMu.Lock()
	for k := range codexModelsCache {
		if strings.HasPrefix(k, "codex:888456\x00") {
			delete(codexModelsCache, k)
		}
	}
	codexModelsCacheMu.Unlock()
	ocModelCache.mu.Lock()
	delete(ocModelCache.m, hostID)
	ocModelCache.mu.Unlock()
	agyModelsCacheMu.Lock()
	delete(agyModelsCache, hostID)
	agyModelsCacheMu.Unlock()
	devinModelsCacheMu.Lock()
	delete(devinModelsCache, hostID)
	devinModelsCacheMu.Unlock()

	// 3. Verify all 5 kinds reload cleanly from SQLite with inferred providers.
	if got := h.srv.cachedAgentModels(ctx, hostID, "claude"); len(got) != 2 || got[0].Value != "opus" || got[0].Provider != "anthropic" {
		t.Fatalf("claude after restart = %+v", got)
	}
	if got := h.srv.cachedAgentModels(ctx, hostID, "codex"); len(got) != 1 || got[0].Value != "gpt-5.3-codex" || got[0].Provider != "openai" {
		t.Fatalf("codex after restart = %+v", got)
	}
	if got := h.srv.cachedAgentModels(ctx, hostID, "opencode"); len(got) != 1 || got[0].Value != "anthropic/claude-sonnet-4" || got[0].Provider != "anthropic" {
		t.Fatalf("opencode after restart = %+v", got)
	}
	if got := h.srv.cachedAgentModels(ctx, hostID, "agy"); len(got) != 1 || got[0].Value != "gemini-4-neon-high" || got[0].Provider != "gemini" {
		t.Fatalf("agy after restart = %+v", got)
	}
	if got := h.srv.cachedAgentModels(ctx, hostID, "devin"); len(got) != 1 || got[0].Value != "claude-opus-high" || got[0].Provider != "anthropic" {
		t.Fatalf("devin (db source) after restart = %+v", got)
	}

	// 4. Storing a richer cache catalog for Devin supersedes db, and a later db write must NOT downgrade it.
	h.srv.storeDevinCatalog(ctx, hostID, devinModelCatalog{
		Source: "cache",
		Groups: []devinModelGroup{{
			Name: "SWE-2", BaseSlug: "swe-2", DefaultSlug: "swe-2-high",
			Variants: []devinModelVariant{{Slug: "swe-2-high", Effort: "high"}},
		}},
	})
	h.srv.storeDevinCatalog(ctx, hostID, devinModelCatalog{
		Source: "db",
		Groups: []devinModelGroup{{
			Name: "Old DB Model", BaseSlug: "old-db", DefaultSlug: "old-db",
			Variants: []devinModelVariant{{Slug: "old-db"}},
		}},
	})
	devinModelsCacheMu.Lock()
	delete(devinModelsCache, hostID)
	devinModelsCacheMu.Unlock()
	if got := h.srv.cachedAgentModels(ctx, hostID, "devin"); len(got) != 1 || got[0].Value != "swe-2-high" {
		t.Fatalf("devin richer cache should not be downgraded by db write, got %+v", got)
	}
}

func TestFallbackAgentModels(t *testing.T) {
	claude := fallbackAgentModels("claude")
	if len(claude) < 3 {
		t.Fatalf("expected built-in Claude aliases, got %+v", claude)
	}
	wantClaude := map[string]bool{"opus": false, "sonnet": false, "haiku": false}
	for _, m := range claude {
		if !agentModelOK("claude", m.Value) {
			t.Errorf("fallback claude model invalid: %q", m.Value)
		}
		if m.Provider != "anthropic" {
			t.Errorf("fallback claude model %q provider = %q, want anthropic", m.Value, m.Provider)
		}
		if _, ok := wantClaude[m.Value]; ok {
			wantClaude[m.Value] = true
		}
	}
	for k, seen := range wantClaude {
		if !seen {
			t.Errorf("missing built-in Claude alias %q", k)
		}
	}

	devin := fallbackAgentModels("devin")
	if len(devin) == 0 {
		t.Fatalf("expected built-in Devin short names, got empty")
	}
	for _, m := range devin {
		if !agentModelOK("devin", m.Value) {
			t.Errorf("fallback devin model invalid: %q", m.Value)
		}
	}

	// Kinds without stable built-in aliases must not fabricate slugs.
	for _, kind := range []string{"codex", "opencode", "agy", "pi"} {
		if got := fallbackAgentModels(kind); len(got) != 0 {
			t.Errorf("fallbackAgentModels(%q) = %+v, want empty", kind, got)
		}
	}
	if !agentKindCanSFTPRefresh("codex") || !agentKindCanSFTPRefresh("devin") {
		t.Fatalf("expected codex and devin to support SFTP refresh")
	}
	for _, kind := range []string{"claude", "opencode", "agy", "pi"} {
		if agentKindCanSFTPRefresh(kind) {
			t.Errorf("agentKindCanSFTPRefresh(%q) = true, want false", kind)
		}
	}
}

func TestInferModelProvider(t *testing.T) {
	cases := []struct {
		value string
		label string
		want  string
	}{
		{"opus", "Opus", "anthropic"},
		{"opus[1m]", "Opus (1M)", "anthropic"},
		{"sonnet", "Sonnet", "anthropic"},
		{"haiku", "Haiku", "anthropic"},
		{"opusplan", "OpusPlan", "anthropic"},
		{"claude-opus-5-5", "Claude Opus 5.5", "anthropic"},
		{"us.anthropic.claude-sonnet-5-5-v1:0", "", "anthropic"},
		{"openrouter/anthropic/claude-sonnet-4", "", "anthropic"},
		{"gpt-5.3-codex", "GPT-5.3 Codex", "openai"},
		{"gpt-4.1", "GPT-4.1", "openai"},
		{"o1", "o1", "openai"},
		{"o3-mini", "o3-mini", "openai"},
		{"o4-mini", "o4-mini", "openai"},
		{"codex", "Codex", "openai"},
		{"openrouter/openai/gpt-5", "", "openai"},
		{"gemini-4-neon-high", "Gemini 4 Neon (High)", "gemini"},
		{"gemini-2.5-pro", "Gemini 2.5 Pro", "gemini"},
		{"gemma-3-27b", "Gemma 3", "gemini"},
		{"opencode-go/deepseek-v4-pro", "DeepSeek V4 Pro", "deepseek"},
		{"deepseek-reasoner", "", "deepseek"},
		{"kimi-k2", "Kimi K2", "moonshot"},
		{"openrouter/moonshotai/kimi-k2", "", "moonshot"},
		{"glm-4.7-flash", "GLM-4.7 Flash", "zhipu"},
		{"z-ai/glm-5", "", "zhipu"},
		{"qwen3-coder", "Qwen3 Coder", "bailian"},
		// Unrecognized or non-matching identifiers must return "" (no false positives).
		{"swe-2-high", "SWE-2 · high", ""},
		{"fusion", "Fusion", ""},
		{"adaptive", "Adaptive", ""},
		{"llama-3.3-70b", "Llama 3.3 70B", ""},
		{"foo3", "", ""},
		{"go1", "", ""},
		{"custom-model", "My Model", ""},
		{"", "", ""},
	}
	for _, tc := range cases {
		if got := inferModelProvider(tc.value, tc.label); got != tc.want {
			t.Errorf("inferModelProvider(%q, %q) = %q, want %q", tc.value, tc.label, got, tc.want)
		}
	}
}

func TestParseCodexModelsCacheLenient(t *testing.T) {
	// Stale (>12h) cache with supported_in_api=false is rejected by live TUI parser,
	// but leniently parsed for New Agent startup suggestions.
	stale := []byte(`{
		"fetched_at": "2025-01-01T00:00:00Z",
		"models": [
			{"slug":"gpt-5.3-codex","display_name":"GPT-5.3 Codex","description":"Flagship","visibility":"list","priority":2,"supported_in_api":false},
			{"slug":"hidden-model","display_name":"Hidden","visibility":"hide","priority":0},
			{"slug":"gpt-5.4","display_name":"GPT-5.4","description":"Fast","visibility":"list","priority":1,"supported_in_api":true}
		]
	}`)
	opts, _, ok := parseCodexModelsCacheLenient(stale)
	if !ok || len(opts) != 2 {
		t.Fatalf("parseCodexModelsCacheLenient = (%+v, %v), want 2 visible models", opts, ok)
	}
	if opts[0].Slug != "gpt-5.4" || opts[1].Slug != "gpt-5.3-codex" {
		t.Fatalf("priority order mismatch: %+v", opts)
	}
}

func TestParseDevinModelConfigsBin(t *testing.T) {
	// Reuses protobuf builders from convo_devin_model_test.go.
	var payload []byte
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry(
		"Claude Opus 4.6", "claude-opus-4-6-high", true, true,
		pbGroup("Claude Opus 4.6", true, pbAttr("Reasoning Effort", 3, "High", 1)),
	))...)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry(
		"Claude Opus 4.6", "claude-opus-4-6-medium", false, false,
		pbGroup("Claude Opus 4.6", false, pbAttr("Reasoning Effort", 2, "Medium", 1)),
	))...)
	raw, _ := json.Marshal(map[string]any{
		"fetched_at_secs": time.Now().Unix(),
		"payload":         base64.StdEncoding.EncodeToString(payload),
	})
	groups, ok := parseDevinModelConfigsBin(raw)
	if !ok || len(groups) != 1 {
		t.Fatalf("parseDevinModelConfigsBin = (%+v, %v), want 1 group", groups, ok)
	}
	g := groups[0]
	if g.Name != "Claude Opus 4.6" || g.DefaultSlug != "claude-opus-4-6-high" || !g.Recommended || len(g.Variants) != 2 {
		t.Fatalf("unexpected parsed devin group: %+v", g)
	}
	if g.Variants[0].Effort != "medium" || g.Variants[1].Effort != "high" {
		t.Fatalf("unexpected devin variant order: %+v", g.Variants)
	}
	if _, ok := parseDevinModelConfigsBin([]byte(`{"payload":"!!!not-base64!!!"}`)); ok {
		t.Fatalf("expected invalid base64 to fail")
	}
}

func TestAPIAgentModelsFallbackAndSFTPRefresh(t *testing.T) {
	e := newFileEnv(t)

	// 1. Cold Claude returns built-in fallback aliases, can_refresh=false.
	r := e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=claude", nil)
	mustStatus(t, r, http.StatusOK, "cold claude models")
	body := r.json()
	if body["source"] != "fallback" || body["can_refresh"] != false {
		t.Fatalf("cold claude meta = %+v", body)
	}
	claudeModels := body["models"].([]any)
	if len(claudeModels) < 3 {
		t.Fatalf("expected fallback claude models, got %+v", claudeModels)
	}

	// 2. Cold Codex returns source=none, can_refresh=true.
	r = e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex", nil)
	mustStatus(t, r, http.StatusOK, "cold codex models")
	body = r.json()
	if body["source"] != "none" || body["can_refresh"] != true {
		t.Fatalf("cold codex meta = %+v", body)
	}

	// 3. Refresh Codex when file missing -> refreshed=false, refresh_error=not_found.
	r = e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "refresh codex missing")
	body = r.json()
	if body["refreshed"] != false || body["refresh_error"] != "not_found" {
		t.Fatalf("codex missing refresh = %+v", body)
	}

	// 4. Write ~/.codex/models_cache.json -> SFTP refresh populates cache + SQLite.
	codexDir := filepath.Join(e.root, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	codexCache := `{"fetched_at":"` + time.Now().UTC().Format(time.RFC3339) + `","models":[{"slug":"gpt-5.3-codex","display_name":"GPT-5.3 Codex","visibility":"list","priority":1}]}`
	if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), []byte(codexCache), 0o600); err != nil {
		t.Fatal(err)
	}
	r = e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "refresh codex via sftp")
	body = r.json()
	if body["refreshed"] != true || body["source"] != "detected" {
		t.Fatalf("codex sftp refresh = %+v", body)
	}
	codexModels := body["models"].([]any)
	if len(codexModels) != 1 || codexModels[0].(map[string]any)["value"] != "gpt-5.3-codex" || codexModels[0].(map[string]any)["provider"] != "openai" {
		t.Fatalf("codex sftp models = %+v", codexModels)
	}

	// Simulate gateway restart: clear in-memory codex cache, verify SQLite still serves detected models.
	codexModelsCacheMu.Lock()
	clear(codexModelsCache)
	codexModelsCacheMu.Unlock()
	r = e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex", nil)
	mustStatus(t, r, http.StatusOK, "codex after restart")
	if r.json()["source"] != "detected" {
		t.Fatalf("expected detected after restart, got %+v", r.json())
	}

	// 5. Write ~/.cache/devin/cli/model_configs_v7.test.bin -> SFTP refresh parses protobuf in pure Go.
	devinDir := filepath.Join(e.root, ".cache", "devin", "cli")
	if err := os.MkdirAll(devinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var payload []byte
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry(
		"SWE-2", "swe-2-high", true, true,
		pbGroup("SWE-2", true, pbAttr("Reasoning Effort", 2, "High", 1)),
	))...)
	dvBin, _ := json.Marshal(map[string]any{
		"fetched_at_secs": time.Now().Unix(),
		"payload":         base64.StdEncoding.EncodeToString(payload),
	})
	if err := os.WriteFile(filepath.Join(devinDir, "model_configs_v7.test.bin"), dvBin, 0o600); err != nil {
		t.Fatal(err)
	}
	r = e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=devin&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "refresh devin via sftp")
	body = r.json()
	if body["refreshed"] != true || body["source"] != "detected" {
		t.Fatalf("devin sftp refresh = %+v", body)
	}
	devinModels := body["models"].([]any)
	if len(devinModels) != 1 || devinModels[0].(map[string]any)["value"] != "swe-2-high" {
		t.Fatalf("devin sftp models = %+v", devinModels)
	}
}

func TestStartAgentRetriesNotAnAvailableShell(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	hd := newFakeHerdr(t)
	var startCalls atomic.Int32
	sessID := herdrExecEnv(t, h, adm, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "herdr agent start") {
			n := startCalls.Add(1)
			if n <= 2 {
				return sshExecReply(`{"error":{"code":"invalid_state","message":"agent target pane w1:p1 is not an available shell"}}`+"\n", 1)
			}
			return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
		}
		return nil
	})
	resp := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
		"dir":  "/tmp",
		"kind": "claude",
		"key":  "retry-shell-1234",
	})
	if resp.Status != http.StatusOK {
		t.Fatalf("expected retry to succeed once shell is ready: status=%d body=%s", resp.Status, resp.Body)
	}
	if got := startCalls.Load(); got != 3 {
		t.Fatalf("expected 3 herdr agent start attempts (2 shell-not-ready + 1 success), got %d", got)
	}
}

func TestConvoBoundBoundedWait(t *testing.T) {
	origWait := convoBoundWait
	convoBoundWait = 250 * time.Millisecond
	t.Cleanup(func() { convoBoundWait = origWait })

	h := newHarness(t)
	sess := &term.Session{ID: "sess-bound-test", Persistence: "herdr"}
	const pane = "w1:p1"
	key := sess.ID + "\x00" + pane
	st := h.srv.convos.get(key)
	st.bind = &convoBind{Agent: "codex", PID: 777, Start: 888, Pane: pane}
	st.log = "/home/u/.codex/sessions/rollout.jsonl"
	st.sid = "11111111-2222-4333-8444-555555555501"
	st.done()

	// 1. Background read holds st.mu briefly (< convoBoundWait): convoBound waits and succeeds.
	st.mu.Lock()
	go func() {
		time.Sleep(60 * time.Millisecond)
		st.mu.Unlock()
	}()
	logPath, sid, why := h.srv.convoBound(context.Background(), sess, pane, 777, 888)
	if why != "" || logPath != st.log || sid != st.sid {
		t.Fatalf("convoBound after brief lock = (%q, %q, %q), want (%q, %q, \"\")", logPath, sid, why, st.log, st.sid)
	}

	// 2. Lock held past convoBoundWait: returns "busy" cleanly instead of hanging.
	st.mu.Lock()
	defer st.mu.Unlock()
	_, _, why2 := h.srv.convoBound(context.Background(), sess, pane, 777, 888)
	if why2 != "busy" {
		t.Fatalf("convoBound when lock held past deadline = %q, want busy", why2)
	}
}
