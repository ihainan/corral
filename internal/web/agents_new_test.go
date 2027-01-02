package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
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
		{"devin", "swe-2-high", "fix bug", []string{"--model", "swe-2-high"}},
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

func TestAgentEffortValidationAndLaunchArgs(t *testing.T) {
	// Valid efforts for claude and codex (including unknown lowercase levels like ultra/persistent).
	for _, kind := range []string{"claude", "codex"} {
		for _, eff := range []string{"", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"} {
			if !agentEffortOK(kind, eff) {
				t.Errorf("agentEffortOK(%q, %q) = false, want true", kind, eff)
			}
		}
	}
	// Valid efforts for agy (strict allowlist).
	for _, eff := range []string{"", "none", "low", "medium", "high", "xhigh", "max"} {
		if !agentEffortOK("agy", eff) {
			t.Errorf("agentEffortOK(\"agy\", %q) = false, want true", eff)
		}
	}
	// Rejected characters / lengths / unknown agy levels / unsupported agent kinds.
	badEfforts := []string{"HIGH", "high;id", "high low", "123", "x-high", "a_b", `"high"`, strings.Repeat("a", 33)}
	for _, bad := range badEfforts {
		for _, kind := range []string{"claude", "codex", "agy"} {
			if agentEffortOK(kind, bad) {
				t.Errorf("agentEffortOK(%q, %q) = true, want false", kind, bad)
			}
		}
	}
	if agentEffortOK("agy", "ultra") {
		t.Errorf("agentEffortOK(\"agy\", \"ultra\") = true, want false")
	}
	for _, kind := range []string{"devin", "opencode", "terminal", "pi"} {
		if agentEffortOK(kind, "high") {
			t.Errorf("agentEffortOK(%q, \"high\") = true, want false", kind)
		}
	}

	// Claude: effort alone (model follows host config) and model + effort, on both herdr and tmux.
	claudeCases := []struct {
		how      agentStart
		wantArgs []string
		wantSub  []string
	}{
		{
			how:      agentStart{effort: "high"},
			wantArgs: []string{"--effort", "high"},
			wantSub:  []string{"'--effort' 'high'"},
		},
		{
			how:      agentStart{model: "opus", effort: "max"},
			wantArgs: []string{"--model", "opus", "--effort", "max"},
			wantSub:  []string{"'--model' 'opus'", "'--effort' 'max'"},
		},
	}
	for _, tc := range claudeCases {
		got := agentArgs("claude", tc.how)
		if len(got) >= 2 && got[0] == "--settings" {
			got = got[2:]
		}
		if strings.Join(got, "|") != strings.Join(tc.wantArgs, "|") {
			t.Fatalf("claude agentArgs(%+v) = %q, want %q", tc.how, got, tc.wantArgs)
		}
		hcmd := agentStartCmd("/run/h.sock", "w1:p1", "proj", "claude", tc.how)
		tcmd := agentTmuxCmd("sess", "/work", "claude", "", tc.how)
		for _, sub := range tc.wantSub {
			if !strings.Contains(hcmd, sub) {
				t.Fatalf("claude herdr cmd missing %s: %s", sub, hcmd)
			}
		}
		if !strings.Contains(tcmd, "--effort") || !strings.Contains(tcmd, tc.how.effort) {
			t.Fatalf("claude tmux cmd missing effort: %s", tcmd)
		}
	}

	// Codex: -c model_reasoning_effort="<level>" (including unknown level "ultra"), on both herdr and tmux.
	codexCases := []struct {
		how      agentStart
		wantArgs []string
	}{
		{
			how:      agentStart{effort: "ultra"},
			wantArgs: []string{"-c", `model_reasoning_effort="ultra"`},
		},
		{
			how:      agentStart{model: "gpt-6.3-astra", effort: "persistent"},
			wantArgs: []string{"--model", "gpt-6.3-astra", "-c", `model_reasoning_effort="persistent"`},
		},
	}
	for _, tc := range codexCases {
		got := agentArgs("codex", tc.how)
		if strings.Join(got, "|") != strings.Join(tc.wantArgs, "|") {
			t.Fatalf("codex agentArgs(%+v) = %q, want %q", tc.how, got, tc.wantArgs)
		}
		hcmd := agentStartCmd("/run/h.sock", "w1:p1", "proj", "codex", tc.how)
		wantQuoted := `'-c' 'model_reasoning_effort="` + tc.how.effort + `"'`
		if !strings.Contains(hcmd, wantQuoted) {
			t.Fatalf("codex herdr cmd missing %s: %s", wantQuoted, hcmd)
		}
		tcmd := agentTmuxCmd("sess", "/work", "codex", "", tc.how)
		if !strings.Contains(tcmd, `model_reasoning_effort="`+tc.how.effort+`"`) {
			t.Fatalf("codex tmux cmd missing reasoning effort: %s", tcmd)
		}
	}

	// Antigravity (agy): --effort <level> alone and combined with --model, on both herdr and tmux.
	agyCases := []struct {
		how      agentStart
		wantArgs []string
		wantSub  []string
	}{
		{
			how:      agentStart{effort: "high"},
			wantArgs: []string{"--effort", "high"},
			wantSub:  []string{"'--effort' 'high'"},
		},
		{
			how:      agentStart{model: "gemini-2.5-pro", effort: "xhigh"},
			wantArgs: []string{"--model", "gemini-2.5-pro", "--effort", "xhigh"},
			wantSub:  []string{"'--model' 'gemini-2.5-pro'", "'--effort' 'xhigh'"},
		},
	}
	for _, tc := range agyCases {
		got := agentArgs("agy", tc.how)
		if strings.Join(got, "|") != strings.Join(tc.wantArgs, "|") {
			t.Fatalf("agy agentArgs(%+v) = %q, want %q", tc.how, got, tc.wantArgs)
		}
		hcmd := agentStartCmd("/run/h.sock", "w1:p1", "proj", "agy", tc.how)
		tcmd := agentTmuxCmd("sess", "/work", "agy", "", tc.how)
		for _, sub := range tc.wantSub {
			if !strings.Contains(hcmd, sub) {
				t.Fatalf("agy herdr cmd missing %s: %s", sub, hcmd)
			}
		}
		if !strings.Contains(tcmd, "--effort") || !strings.Contains(tcmd, tc.how.effort) {
			t.Fatalf("agy tmux cmd missing effort: %s", tcmd)
		}
		if tc.how.model != "" && (!strings.Contains(tcmd, "--model") || !strings.Contains(tcmd, tc.how.model)) {
			t.Fatalf("agy tmux cmd missing model: %s", tcmd)
		}
	}

	// Unsafe effort or unsupported kind never leaks into agentArgs.
	if args := agentArgs("codex", agentStart{effort: `high";rm -rf /`}); len(args) != 0 {
		t.Fatalf("unsafe effort leaked into codex agentArgs: %q", args)
	}
	if args := agentArgs("agy", agentStart{effort: "ultra"}); len(args) != 0 {
		t.Fatalf("unknown effort leaked into agy agentArgs: %q", args)
	}
	if args := agentArgs("devin", agentStart{effort: "high"}); len(args) != 0 {
		t.Fatalf("devin must not emit effort flag: %q", args)
	}

	// API rejects invalid_effort with 400.
	h := newHarness(t)
	a := h.member(h.admin(), "alice")
	for i, payload := range []map[string]any{
		{"dir": "/tmp", "kind": "claude", "effort": "HIGH", "key": "effortbad1"},
		{"dir": "/tmp", "kind": "codex", "effort": "high;id", "key": "effortbad2"},
		{"dir": "/tmp", "kind": "opencode", "effort": "high", "key": "effortbad3"},
		{"dir": "/tmp", "kind": "devin", "effort": "high", "key": "effortbad4"},
		{"dir": "/tmp", "kind": "agy", "effort": "ultra", "key": "effortbad5"},
		{"dir": "/tmp", "kind": "claude", "resume": "0b5d3f0e-1c1a-4f7e-9d1e-2a3b4c5d6e7f", "effort": "high", "key": "effortbad6"},
		{"dir": "/tmp", "kind": "agy", "resume": "0b5d3f0e-1c1a-4f7e-9d1e-2a3b4c5d6e7f", "effort": "high", "key": "effortbad7"},
	} {
		r := a.do("POST", "/api/sessions/nonexistent/agents", payload)
		mustStatus(t, r, http.StatusBadRequest, "reject invalid effort case "+strconv.Itoa(i))
		if r.json()["error"] != "invalid_effort" {
			t.Fatalf("case %d error=%v, want invalid_effort", i, r.json()["error"])
		}
	}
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

	// Seed Agy cache in SQLite with multiple effort variants -> grouped into 1 choice.
	agyRaw, _ := marshalAgyGroups([]agyModelGroup{{
		baseID: "gemini-4-neon", display: "Gemini 4 Neon",
		variants: []agyModelVariant{
			{id: "gemini-4-neon-low", display: "Gemini 4 Neon (Low)", effort: "low"},
			{id: "gemini-4-neon-high", display: "Gemini 4 Neon (High)", effort: "high"},
		},
	}})
	if err := h.srv.store.PutModelList(ctx, agyModelStoreKey(hostID), now, agyRaw); err != nil {
		t.Fatal(err)
	}
	gotAgy := h.srv.cachedAgentModels(ctx, hostID, "agy")
	if len(gotAgy) != 1 || gotAgy[0].Value != "gemini-4-neon-high" || gotAgy[0].Label != "Gemini 4 Neon" || gotAgy[0].DefaultEffort != "high" || len(gotAgy[0].Efforts) != 2 {
		t.Fatalf("agy cached models = %+v", gotAgy)
	}

	// Seed Devin cache in SQLite -> 1 grouped choice with 2 efforts, not flattened.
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
	if len(gotDevin) != 1 || gotDevin[0].Value != "swe-2-high" || gotDevin[0].Label != "SWE-2" || gotDevin[0].DefaultEffort != "high" || len(gotDevin[0].Efforts) != 2 {
		t.Fatalf("devin cached models = %+v", gotDevin)
	}
	if gotDevin[0].Efforts[0].Level != "medium" || gotDevin[0].Efforts[0].Value != "swe-2-medium" ||
		gotDevin[0].Efforts[1].Level != "high" || gotDevin[0].Efforts[1].Value != "swe-2-high" {
		t.Fatalf("devin cached efforts = %+v", gotDevin[0].Efforts)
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
		if m.Value == "haiku" {
			if len(m.Efforts) != 0 {
				t.Errorf("fallback claude haiku must have no efforts, got %+v", m.Efforts)
			}
		} else {
			if len(m.Efforts) != len(effortLevels) {
				t.Errorf("fallback claude %q efforts = %+v, want %d levels", m.Value, m.Efforts, len(effortLevels))
			}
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
	if !agentKindCanExecRefresh("opencode") || !agentKindCanExecRefresh("agy") {
		t.Fatalf("expected opencode and agy to support exec refresh")
	}
	for _, kind := range []string{"claude", "codex", "devin", "pi"} {
		if agentKindCanExecRefresh(kind) {
			t.Errorf("agentKindCanExecRefresh(%q) = true, want false", kind)
		}
	}
	for _, kind := range []string{"codex", "devin", "opencode", "agy"} {
		if !agentKindCanRefresh(kind) {
			t.Errorf("agentKindCanRefresh(%q) = false, want true", kind)
		}
	}
	if agentKindCanRefresh("claude") || agentKindCanRefresh("pi") {
		t.Errorf("expected claude and pi not to support refresh")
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
		// OpenCode provider/model prefix mappings.
		{"anthropic/custom-alias", "", "anthropic"},
		{"google-vertex-anthropic/custom-alias", "", "anthropic"},
		{"azure-openai/custom-alias", "", "openai"},
		{"google-vertex/custom-alias", "", "gemini"},
		{"google-generative-ai/custom-alias", "", "gemini"},
		{"moonshotai-cn/custom-alias", "", "moonshot"},
		{"kimi-for-coding/custom-alias", "", "moonshot"},
		{"zai-coding-plan/custom-alias", "", "zhipu"},
		{"zhipuai-coding-plan/custom-alias", "", "zhipu"},
		{"alibaba-cn/custom-alias", "", "bailian"},
		{"alibaba-coding-plan-cn/custom-alias", "", "bailian"},
		{"groq/llama-3.3-70b-versatile", "", "groq"},
		{"groq/deepseek-r1-distill-llama-70b", "", "deepseek"},
		{"siliconflow/meta-llama/Llama-3.3-70B", "", "siliconflow"},
		{"siliconflow/Qwen/Qwen3-Coder", "", "bailian"},
		{"ollama/llama3.3", "", "ollama"},
		{"ollama/qwen3:8b", "", "bailian"},
		{"openrouter/meta-llama/llama-3.3-70b", "", "openrouter"},
		{"openrouter/google/custom-alias", "", "gemini"},
		{"opencode/big-pickle", "Big Pickle", ""},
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
	// but leniently parsed for New Agent startup suggestions, including
	// supported_reasoning_levels (with unknown levels preserved) and default_reasoning_level.
	stale := []byte(`{
		"fetched_at": "2025-01-01T00:00:00Z",
		"models": [
			{
				"slug":"gpt-5.3-codex",
				"display_name":"GPT-5.3 Codex",
				"description":"Flagship",
				"visibility":"list",
				"priority":2,
				"supported_in_api":false,
				"default_reasoning_level":"medium",
				"supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"},{"effort":"ultra"},{"effort":"persistent"}]
			},
			{"slug":"hidden-model","display_name":"Hidden","visibility":"hide","priority":0},
			{
				"slug":"gpt-5.4",
				"display_name":"GPT-5.4",
				"description":"Fast",
				"visibility":"list",
				"priority":1,
				"supported_in_api":true,
				"default_reasoning_level":"high",
				"supported_reasoning_levels":["low","high"]
			}
		]
	}`)
	opts, _, ok := parseCodexModelsCacheLenient(stale)
	if !ok || len(opts) != 2 {
		t.Fatalf("parseCodexModelsCacheLenient = (%+v, %v), want 2 visible models", opts, ok)
	}
	if opts[0].Slug != "gpt-5.4" || opts[1].Slug != "gpt-5.3-codex" {
		t.Fatalf("priority order mismatch: %+v", opts)
	}
	if opts[0].DefaultEffort != "high" || strings.Join(opts[0].Efforts, ",") != "low,high" {
		t.Fatalf("gpt-5.4 efforts mismatch: %+v", opts[0])
	}
	if opts[1].DefaultEffort != "medium" || strings.Join(opts[1].Efforts, ",") != "low,medium,high,ultra,persistent" {
		t.Fatalf("gpt-5.3-codex efforts mismatch: %+v", opts[1])
	}
	choices := codexChoicesFromOpts(opts)
	if len(choices) != 2 || choices[1].DefaultEffort != "medium" || len(choices[1].Efforts) != 5 || choices[1].Efforts[3].Level != "ultra" || choices[1].Efforts[4].Level != "persistent" {
		t.Fatalf("codexChoicesFromOpts efforts mismatch: %+v", choices)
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
	groups, err := parseDevinModelConfigsBin(context.Background(), raw)
	if err != nil || len(groups) != 1 {
		t.Fatalf("parseDevinModelConfigsBin = (%+v, %v), want 1 group", groups, err)
	}
	g := groups[0]
	if g.Name != "Claude Opus 4.6" || g.DefaultSlug != "claude-opus-4-6-high" || !g.Recommended || len(g.Variants) != 2 {
		t.Fatalf("unexpected parsed devin group: %+v", g)
	}
	if g.Variants[0].Effort != "medium" || g.Variants[1].Effort != "high" {
		t.Fatalf("unexpected devin variant order: %+v", g.Variants)
	}
	if _, err := parseDevinModelConfigsBin(context.Background(), []byte(`{"payload":"!!!not-base64!!!"}`)); err == nil {
		t.Fatalf("expected invalid base64 to fail")
	}
}

func TestParseDevinModelConfigsBinRejectsTruncatedAndMalformed(t *testing.T) {
	validEntry := dvPBFieldBytes(1, pbModelEntry(
		"Claude Opus 4.6", "claude-opus-4-6-high", true, true,
		pbGroup("Claude Opus 4.6", true, pbAttr("Reasoning Effort", 3, "High", 1)),
	))
	wrap := func(pb []byte) []byte {
		raw, _ := json.Marshal(map[string]any{
			"fetched_at_secs": time.Now().Unix(),
			"payload":         base64.StdEncoding.EncodeToString(pb),
		})
		return raw
	}

	cases := []struct {
		name string
		pb   []byte
	}{
		{"truncated length-delimited field", append(append([]byte(nil), validEntry...), (1<<3)|2, 50, 'a', 'b')},
		{"truncated varint tag", append(append([]byte(nil), validEntry...), 0x80)},
		{"truncated varint value", append(append([]byte(nil), validEntry...), 11<<3, 0x80)},
		{"truncated fixed64", append(append([]byte(nil), validEntry...), (9<<3)|1, 1, 2, 3)},
		{"truncated fixed32", append(append([]byte(nil), validEntry...), (9<<3)|5, 1, 2)},
		{"zero field number", append(append([]byte(nil), validEntry...), 0x00, 0x01)},
		{"unsupported wire type 3", append(append([]byte(nil), validEntry...), (9<<3)|3)},
		{"truncated inner entry message", append(append([]byte(nil), validEntry...), dvPBFieldBytes(1, []byte{(22 << 3) | 2, 20, 'x', 'y'})...)},
		{"truncated inner group message", append(append([]byte(nil), validEntry...), dvPBFieldBytes(1, pbModelEntry("Bad", "bad-slug", true, true, []byte{(1 << 3) | 2, 10, 'g'}))...)},
		{"truncated inner attr message", append(append([]byte(nil), validEntry...), dvPBFieldBytes(1, pbModelEntry("Bad", "bad-slug", true, true, pbGroup("Bad", true, []byte{(1 << 3) | 2, 10, 'k'})))...)},
	}
	for _, tc := range cases {
		if groups, err := parseDevinModelConfigsBin(context.Background(), wrap(tc.pb)); err == nil || len(groups) != 0 {
			t.Errorf("%s: expected error and nil groups, got groups=%+v err=%v", tc.name, groups, err)
		}
	}
}

func TestParseDevinModelConfigsBinDedupLimitsAndCancel(t *testing.T) {
	grp := pbGroup("Big Group", true, pbAttr("Reasoning Effort", 2, "High", 1))
	buildPayload := func(n int, withDups bool) []byte {
		var pb []byte
		for i := 0; i < n; i++ {
			idx := i
			if withDups && i%2 == 1 {
				idx = i - 1
			}
			slug := "big-model-" + string(rune('a'+(idx/17576)%26)) + string(rune('a'+(idx/676)%26)) + string(rune('a'+(idx/26)%26)) + string(rune('a'+idx%26))
			pb = append(pb, dvPBFieldBytes(1, pbModelEntry("Big Group", slug, i == 0, i == 0, grp))...)
		}
		raw, _ := json.Marshal(map[string]any{
			"fetched_at_secs": time.Now().Unix(),
			"payload":         base64.StdEncoding.EncodeToString(pb),
		})
		return raw
	}

	// 1. Within limit: 3000 entries with duplicates deduplicate linearly and quickly.
	rawWithin := buildPayload(3000, true)
	start := time.Now()
	groups, err := parseDevinModelConfigsBin(context.Background(), rawWithin)
	elapsed := time.Since(start)
	if err != nil || len(groups) != 1 || len(groups[0].Variants) != 1 {
		t.Fatalf("within-limit parse = (%+v, %v)", groups, err)
	}
	// 1500 unique slugs: 1 primary + 1499 deduplicated alts.
	if got := len(groups[0].Variants[0].Alts); got != 1499 {
		t.Fatalf("expected 1499 deduplicated alts, got %d", got)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("linear alias dedup took unexpectedly long: %v", elapsed)
	}

	// 2. Exceeding entry limit fails with error.
	rawTooMany := buildPayload(devinModelMaxEntries+1, false)
	if _, err := parseDevinModelConfigsBin(context.Background(), rawTooMany); err == nil {
		t.Fatalf("expected error for %d entries (> limit %d)", devinModelMaxEntries+1, devinModelMaxEntries)
	}

	// 3. Canceled context aborts parsing immediately.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := parseDevinModelConfigsBin(cctx, rawWithin); err == nil {
		t.Fatalf("expected canceled context to abort parse")
	}
}

func TestAPIAgentModelsCodexCorruptPreservesExistingCache(t *testing.T) {
	e := newFileEnv(t)
	sess, err := e.h.terms.GetAny(e.sess)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		codexModelsCacheMu.Lock()
		clear(codexModelsCache)
		codexModelsCacheMu.Unlock()
	})
	e.h.srv.noteCodexModels(context.Background(), sess.HostID, "api.openai.com", "key", []modelOpt{
		{Label: "GPT-5.3 Codex", Slug: "gpt-5.3-codex"},
	})

	codexDir := filepath.Join(e.root, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// 1. Truncated JSON -> refreshed=false, refresh_error=parse_failed, existing cache preserved.
	if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), []byte(`{"fetched_at":"2026-12-04T00:00:00Z","models":[{"slug":"gpt-cut"`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "codex truncated json")
	body := r.json()
	if body["refreshed"] != false || body["refresh_error"] != "parse_failed" {
		t.Fatalf("truncated codex refresh = %+v, want refreshed=false parse_failed", body)
	}
	models := body["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["value"] != "gpt-5.3-codex" {
		t.Fatalf("expected existing codex cache preserved, got %+v", models)
	}

	// 2. Valid JSON containing only unsafe slugs -> refreshed=false, existing cache preserved.
	if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), []byte(`{"fetched_at":"2026-12-04T00:00:00Z","models":[{"slug":"bad; rm -rf /","display_name":"Bad","visibility":"list"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r = e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "codex unsafe-only models")
	body = r.json()
	if body["refreshed"] != false {
		t.Fatalf("unsafe-only codex refresh = %+v, want refreshed=false", body)
	}
	models = body["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["value"] != "gpt-5.3-codex" {
		t.Fatalf("expected existing codex cache preserved after unsafe-only file, got %+v", models)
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

func TestAPIAgentModelsDevinTruncatedPreservesExistingCache(t *testing.T) {
	e := newFileEnv(t)
	sess, err := e.h.terms.GetAny(e.sess)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		devinModelsCacheMu.Lock()
		delete(devinModelsCache, sess.HostID)
		devinModelsCacheMu.Unlock()
	})

	// Seed an existing complete Devin catalog in memory + SQLite.
	e.h.srv.storeDevinCatalog(context.Background(), sess.HostID, devinModelCatalog{
		Source: "cache",
		Groups: []devinModelGroup{
			{
				Name: "Claude Opus 4.6", BaseSlug: "claude-opus-4-6", DefaultSlug: "claude-opus-4-6-high",
				Variants: []devinModelVariant{{Slug: "claude-opus-4-6-high", Effort: "high"}},
			},
			{
				Name: "SWE-2", BaseSlug: "swe-2", DefaultSlug: "swe-2-high",
				Variants: []devinModelVariant{{Slug: "swe-2-high", Effort: "high"}},
			},
		},
	})

	// Write a truncated protobuf (valid first model + truncated length-delimited field).
	devinDir := filepath.Join(e.root, ".cache", "devin", "cli")
	if err := os.MkdirAll(devinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var payload []byte
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry(
		"Partial Only", "partial-only-high", true, true,
		pbGroup("Partial Only", true, pbAttr("Reasoning Effort", 2, "High", 1)),
	))...)
	// Append field 1 (wire 2) declaring 100 bytes with only 3 bytes present.
	payload = append(payload, (1<<3)|2, 100, 'a', 'b', 'c')
	dvBin, _ := json.Marshal(map[string]any{
		"fetched_at_secs": time.Now().Unix(),
		"payload":         base64.StdEncoding.EncodeToString(payload),
	})
	if err := os.WriteFile(filepath.Join(devinDir, "model_configs_v7.trunc.bin"), dvBin, 0o600); err != nil {
		t.Fatal(err)
	}

	r := e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=devin&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "refresh truncated devin")
	body := r.json()
	if body["refreshed"] != false {
		t.Fatalf("expected refreshed=false for truncated devin payload, got %+v", body)
	}
	if body["refresh_error"] == nil || body["refresh_error"] == "" {
		t.Fatalf("expected non-empty refresh_error for truncated devin payload, got %+v", body)
	}
	// Existing complete list must be preserved in response, memory, and SQLite.
	models := body["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("expected existing 2 models preserved, got %+v", models)
	}
	devinModelsCacheMu.Lock()
	delete(devinModelsCache, sess.HostID)
	devinModelsCacheMu.Unlock()
	reloaded := e.h.srv.cachedAgentModels(context.Background(), sess.HostID, "devin")
	if len(reloaded) != 2 {
		t.Fatalf("expected SQLite cache preserved after truncated refresh, got %+v", reloaded)
	}
}

func TestAPIAgentModelsDevinEntryLimitRejected(t *testing.T) {
	e := newFileEnv(t)
	sess, err := e.h.terms.GetAny(e.sess)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		devinModelsCacheMu.Lock()
		delete(devinModelsCache, sess.HostID)
		devinModelsCacheMu.Unlock()
	})
	e.h.srv.storeDevinCatalog(context.Background(), sess.HostID, devinModelCatalog{
		Source: "cache",
		Groups: []devinModelGroup{{
			Name: "Existing", BaseSlug: "existing", DefaultSlug: "existing-high",
			Variants: []devinModelVariant{{Slug: "existing-high", Effort: "high"}},
		}},
	})

	devinDir := filepath.Join(e.root, ".cache", "devin", "cli")
	if err := os.MkdirAll(devinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Build > 4096 entries in the same group and effort.
	var payload []byte
	grp := pbGroup("Big Group", true, pbAttr("Reasoning Effort", 2, "High", 1))
	for i := 0; i < 4097; i++ {
		slug := "big-model-" + string(rune('a'+(i/17576)%26)) + string(rune('a'+(i/676)%26)) + string(rune('a'+(i/26)%26)) + string(rune('a'+i%26))
		payload = append(payload, dvPBFieldBytes(1, pbModelEntry("Big Group", slug, i == 0, i == 0, grp))...)
	}
	dvBin, _ := json.Marshal(map[string]any{
		"fetched_at_secs": time.Now().Unix(),
		"payload":         base64.StdEncoding.EncodeToString(payload),
	})
	if err := os.WriteFile(filepath.Join(devinDir, "model_configs_v7.big.bin"), dvBin, 0o600); err != nil {
		t.Fatal(err)
	}

	r := e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=devin&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "refresh oversized entry count devin")
	body := r.json()
	if body["refreshed"] != false {
		t.Fatalf("expected refreshed=false when entry count exceeds limit, got %+v", body)
	}
	models := body["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["value"] != "existing-high" {
		t.Fatalf("expected existing cache preserved on limit error, got %+v", models)
	}
}

type sftpPacketTap struct {
	dst      io.Writer
	onPacket func(typ byte, body []byte)
	buf      []byte
}

func (w *sftpPacketTap) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for len(w.buf) >= 5 {
		n := binary.BigEndian.Uint32(w.buf[:4])
		if len(w.buf) < int(4+n) {
			break
		}
		pkt := w.buf[:4+n]
		if w.onPacket != nil && n >= 1 {
			w.onPacket(pkt[4], pkt[5:])
		}
		if _, err := w.dst.Write(pkt); err != nil {
			return 0, err
		}
		w.buf = w.buf[4+n:]
	}
	return len(p), nil
}

func serveTappedSFTP(t *testing.T, root string, onPacket func(typ byte, body []byte)) *sftplite.Client {
	t.Helper()
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	srv, err := sftp.NewServer(struct {
		io.Reader
		io.WriteCloser
	}{sr, sw}, sftp.WithServerWorkingDirectory(root))
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	tap := &sftpPacketTap{dst: cw, onPacket: onPacket}
	c, err := sftplite.New(cr, tap, func() {
		cw.Close()
		cr.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); srv.Close() })
	return c
}

func TestReadAgentModelsSFTPRejectsSymlinkSwapRace(t *testing.T) {
	const (
		fxpOpen  = 3
		fxpRead  = 5
		fxpFstat = 8
	)

	// 1. Codex: file swapped to symlink right before FXP_OPEN must be rejected without reading outside target.
	t.Run("codex file symlink swap before open", func(t *testing.T) {
		root, other := t.TempDir(), t.TempDir()
		codexDir := filepath.Join(root, ".codex")
		if err := os.MkdirAll(codexDir, 0o700); err != nil {
			t.Fatal(err)
		}
		cache := filepath.Join(codexDir, "models_cache.json")
		outside := filepath.Join(other, "outside.json")
		if err := os.WriteFile(cache, []byte(`{"models":[{"slug":"gpt-inside"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outside, []byte(`{"models":[{"slug":"gpt-outside-secret"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		sawRead := false
		c := serveTappedSFTP(t, root, func(typ byte, _ []byte) {
			if typ == fxpOpen && !swapped {
				swapped = true
				_ = os.Remove(cache)
				_ = os.Symlink(outside, cache)
			}
			if typ == fxpRead {
				sawRead = true
			}
		})
		got, err := readAgentModelsSFTP(c, "codex")
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected fs.ErrNotExist on symlink swap, got data=%q err=%v", string(got), err)
		}
		if sawRead {
			t.Fatalf("expected FXP_READ not to be issued after symlink swap detected")
		}
	})

	// 2. Codex: parent directory swapped to symlink right before FXP_OPEN must be rejected.
	t.Run("codex parent dir symlink swap before open", func(t *testing.T) {
		root, other := t.TempDir(), t.TempDir()
		codexDir := filepath.Join(root, ".codex")
		if err := os.MkdirAll(codexDir, 0o700); err != nil {
			t.Fatal(err)
		}
		cache := filepath.Join(codexDir, "models_cache.json")
		if err := os.WriteFile(cache, []byte(`{"models":[{"slug":"gpt-inside"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, "models_cache.json"), []byte(`{"models":[{"slug":"gpt-outside"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		c := serveTappedSFTP(t, root, func(typ byte, _ []byte) {
			if typ == fxpOpen && !swapped {
				swapped = true
				_ = os.RemoveAll(codexDir)
				_ = os.Symlink(other, codexDir)
			}
		})
		if got, err := readAgentModelsSFTP(c, "codex"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected fs.ErrNotExist on parent dir symlink swap, got data=%q err=%v", string(got), err)
		}
	})

	// 3. Devin: cache file swapped to symlink between ReadDirLimit and FXP_OPEN must be rejected.
	t.Run("devin file symlink swap before open", func(t *testing.T) {
		root, other := t.TempDir(), t.TempDir()
		devinDir := filepath.Join(root, ".cache", "devin", "cli")
		if err := os.MkdirAll(devinDir, 0o700); err != nil {
			t.Fatal(err)
		}
		cache := filepath.Join(devinDir, "model_configs_v7.test.bin")
		outside := filepath.Join(other, "outside.bin")
		if err := os.WriteFile(cache, []byte(`{"payload":"inside"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outside, []byte(`{"payload":"outside"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		sawRead := false
		c := serveTappedSFTP(t, root, func(typ byte, _ []byte) {
			if typ == fxpOpen && !swapped {
				swapped = true
				_ = os.Remove(cache)
				_ = os.Symlink(outside, cache)
			}
			if typ == fxpRead {
				sawRead = true
			}
		})
		if got, err := readAgentModelsSFTP(c, "devin"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected fs.ErrNotExist on devin symlink swap, got data=%q err=%v", string(got), err)
		}
		if sawRead {
			t.Fatalf("expected FXP_READ not to be issued after devin symlink swap detected")
		}
	})

	// 4. Devin: parent directory swapped to symlink between ReadDirLimit and FXP_OPEN must be rejected.
	t.Run("devin parent dir symlink swap before open", func(t *testing.T) {
		root, other := t.TempDir(), t.TempDir()
		devinDir := filepath.Join(root, ".cache", "devin", "cli")
		if err := os.MkdirAll(devinDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(devinDir, "model_configs_v7.test.bin"), []byte(`{"payload":"inside"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, "model_configs_v7.test.bin"), []byte(`{"payload":"outside"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		c := serveTappedSFTP(t, root, func(typ byte, _ []byte) {
			if typ == fxpOpen && !swapped {
				swapped = true
				_ = os.RemoveAll(devinDir)
				_ = os.Symlink(other, devinDir)
			}
		})
		if got, err := readAgentModelsSFTP(c, "devin"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected fs.ErrNotExist on devin parent dir symlink swap, got data=%q err=%v", string(got), err)
		}
	})

	// 5. Normal read uses FXP_OPEN followed by FXP_FSTAT before any FXP_READ.
	t.Run("uses open then fstat before read", func(t *testing.T) {
		root := t.TempDir()
		codexDir := filepath.Join(root, ".codex")
		if err := os.MkdirAll(codexDir, 0o700); err != nil {
			t.Fatal(err)
		}
		want := `{"models":[{"slug":"gpt-5.3-codex"}]}`
		if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), []byte(want), 0o600); err != nil {
			t.Fatal(err)
		}
		var order []byte
		c := serveTappedSFTP(t, root, func(typ byte, _ []byte) {
			if typ == fxpOpen || typ == fxpFstat || typ == fxpRead {
				order = append(order, typ)
			}
		})
		got, err := readAgentModelsSFTP(c, "codex")
		if err != nil || string(got) != want {
			t.Fatalf("normal codex sftp read = (%q, %v), want %q", string(got), err, want)
		}
		openIdx, fstatIdx, readIdx := -1, -1, -1
		for i, typ := range order {
			if typ == fxpOpen && openIdx < 0 {
				openIdx = i
			}
			if typ == fxpFstat && fstatIdx < 0 {
				fstatIdx = i
			}
			if typ == fxpRead && readIdx < 0 {
				readIdx = i
			}
		}
		if openIdx < 0 || fstatIdx < 0 || readIdx < 0 || !(openIdx < fstatIdx && fstatIdx < readIdx) {
			t.Fatalf("expected FXP_OPEN -> FXP_FSTAT -> FXP_READ sequence, got packet types %v", order)
		}
	})

	// 6. Oversized file is rejected by FSTAT before any FXP_READ is sent.
	t.Run("oversized rejected by fstat without read", func(t *testing.T) {
		root := t.TempDir()
		codexDir := filepath.Join(root, ".codex")
		if err := os.MkdirAll(codexDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), make([]byte, codexSFTPCap+1), 0o600); err != nil {
			t.Fatal(err)
		}
		sawFstat := false
		sawRead := false
		c := serveTappedSFTP(t, root, func(typ byte, _ []byte) {
			if typ == fxpFstat {
				sawFstat = true
			}
			if typ == fxpRead {
				sawRead = true
			}
		})
		if _, err := readAgentModelsSFTP(c, "codex"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected fs.ErrNotExist for oversized file, got %v", err)
		}
		if !sawFstat || sawRead {
			t.Fatalf("expected FSTAT=true READ=false, got FSTAT=%v READ=%v", sawFstat, sawRead)
		}
	})

	// 7. File swapped to symlink mid-read (right before FXP_READ) is caught by post-read verification.
	t.Run("codex file symlink swap before read", func(t *testing.T) {
		root, other := t.TempDir(), t.TempDir()
		codexDir := filepath.Join(root, ".codex")
		if err := os.MkdirAll(codexDir, 0o700); err != nil {
			t.Fatal(err)
		}
		cache := filepath.Join(codexDir, "models_cache.json")
		outside := filepath.Join(other, "outside.json")
		if err := os.WriteFile(cache, []byte(`{"models":[{"slug":"gpt-inside"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outside, []byte(`{"models":[{"slug":"gpt-outside"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		c := serveTappedSFTP(t, root, func(typ byte, _ []byte) {
			if typ == fxpRead && !swapped {
				swapped = true
				_ = os.Remove(cache)
				_ = os.Symlink(outside, cache)
			}
		})
		if got, err := readAgentModelsSFTP(c, "codex"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected fs.ErrNotExist on mid-read symlink swap, got data=%q err=%v", string(got), err)
		}
	})
}

func TestAPIAgentModelsCodexCacheRecencyAndRefreshReturn(t *testing.T) {
	e := newFileEnv(t)
	sess, err := e.h.terms.GetAny(e.sess)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		codexModelsCacheMu.Lock()
		clear(codexModelsCache)
		codexModelsCacheMu.Unlock()
	})

	now := time.Now().UTC().Truncate(time.Second)
	// 1. Seed a 1-hour-old normal Codex TUI cache (both in memory and SQLite).
	e.h.srv.noteCodexModelsAt(context.Background(), sess.HostID, "api.openai.com", "key", []modelOpt{
		{Label: "GPT Old", Slug: "gpt-old"},
	}, now.Add(-time.Hour))

	// 2. Write a fresh models_cache.json containing supported_in_api=false -> writes codex-host.
	codexDir := filepath.Join(e.root, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	freshRaw := `{"fetched_at":"` + now.Format(time.RFC3339) + `","models":[{"slug":"gpt-new","display_name":"GPT New","visibility":"list","supported_in_api":false}]}`
	if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), []byte(freshRaw), 0o600); err != nil {
		t.Fatal(err)
	}

	// Refresh must succeed and return the freshly read list (gpt-new), NOT gpt-old.
	r := e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "codex lenient refresh")
	body := r.json()
	if body["refreshed"] != true {
		t.Fatalf("expected refreshed=true, got %+v", body)
	}
	models := body["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["value"] != "gpt-new" {
		t.Fatalf("refresh=1 returned stale models %+v, want gpt-new", models)
	}

	// 3. Subsequent non-refresh read (with older in-memory normal cache still present) must pick newer codex-host.
	r = e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex", nil)
	mustStatus(t, r, http.StatusOK, "codex cached read with memory present")
	models = r.json()["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["value"] != "gpt-new" {
		t.Fatalf("cached read returned %+v, want newer codex-host gpt-new", models)
	}

	// 4. After simulated restart (memory cleared), SQLite recency must still pick codex-host (gpt-new).
	codexModelsCacheMu.Lock()
	clear(codexModelsCache)
	codexModelsCacheMu.Unlock()
	r = e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex", nil)
	mustStatus(t, r, http.StatusOK, "codex cached read after restart")
	models = r.json()["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["value"] != "gpt-new" {
		t.Fatalf("cached read after restart returned %+v, want newer codex-host gpt-new", models)
	}

	// 5. A newer normal TUI cache must win over older codex-host (both in-memory and after restart).
	e.h.srv.noteCodexModelsAt(context.Background(), sess.HostID, "api.openai.com", "key", []modelOpt{
		{Label: "GPT Live Newer", Slug: "gpt-live-newer"},
	}, now.Add(10*time.Second))
	r = e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex", nil)
	mustStatus(t, r, http.StatusOK, "codex newer normal cache in memory")
	models = r.json()["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["value"] != "gpt-live-newer" {
		t.Fatalf("expected newer normal cache gpt-live-newer, got %+v", models)
	}
	codexModelsCacheMu.Lock()
	clear(codexModelsCache)
	codexModelsCacheMu.Unlock()
	r = e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex", nil)
	mustStatus(t, r, http.StatusOK, "codex newer normal cache after restart")
	models = r.json()["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["value"] != "gpt-live-newer" {
		t.Fatalf("expected newer normal cache gpt-live-newer after restart, got %+v", models)
	}

	// 6. Explicit refresh=1 returning a stale-timestamp disk file still returns the just-read list.
	staleRaw := `{"fetched_at":"2025-01-01T00:00:00Z","models":[{"slug":"gpt-disk-refreshed","display_name":"GPT Disk","visibility":"list","supported_in_api":false}]}`
	if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), []byte(staleRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	r = e.c.do("GET", "/api/sessions/"+e.sess+"/agent-models?kind=codex&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "codex explicit refresh returns just-read list")
	body = r.json()
	if body["refreshed"] != true {
		t.Fatalf("expected refreshed=true, got %+v", body)
	}
	models = body["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["value"] != "gpt-disk-refreshed" {
		t.Fatalf("explicit refresh=1 returned %+v, want just-read gpt-disk-refreshed", models)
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

func TestAPIAgentModelsAgyExecRefreshErrorsAndSingleflight(t *testing.T) {
	origTimeout := agyModelsFetchTimeout
	agyModelsFetchTimeout = 180 * time.Millisecond
	t.Cleanup(func() { agyModelsFetchTimeout = origTimeout })

	h := newHarness(t)
	adm := h.admin()
	hd := newFakeHerdr(t)

	var (
		mu       sync.Mutex
		handler  func(ch ssh.Channel)
		execSeen atomic.Int32
	)
	setHandler := func(fn func(ch ssh.Channel)) {
		mu.Lock()
		handler = fn
		mu.Unlock()
	}

	sessID := herdrExecEnv(t, h, adm, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
		if cmd == agyModelsCommand {
			execSeen.Add(1)
			mu.Lock()
			fn := handler
			mu.Unlock()
			return fn
		}
		return nil
	})
	sess, err := h.terms.GetAny(sessID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		agyModelsCacheMu.Lock()
		delete(agyModelsCache, sess.HostID)
		delete(agyModelsFlight, sess.HostID)
		agyModelsCacheMu.Unlock()
	})

	// 1. Cold cache non-refresh GET must NOT run remote command, reports source=none & can_refresh=true.
	r := adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy", nil)
	mustStatus(t, r, http.StatusOK, "cold agy")
	body := r.json()
	if body["source"] != "none" || body["can_refresh"] != true || execSeen.Load() != 0 {
		t.Fatalf("cold agy = %+v execSeen=%d", body, execSeen.Load())
	}

	// 2. Command not found (exit 127) -> command_not_found, does not write cache.
	setHandler(sshExecReply("", 127))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "agy exit 127")
	body = r.json()
	if body["refreshed"] != false || body["refresh_error"] != "command_not_found" || body["source"] != "none" {
		t.Fatalf("agy exit 127 = %+v", body)
	}
	if got := h.srv.cachedAgentModels(context.Background(), sess.HostID, "agy"); len(got) != 0 {
		t.Fatalf("expected empty cache after exit 127, got %+v", got)
	}

	// 3. Timeout -> timeout, does not write cache.
	releaseHang := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseHang:
		default:
			close(releaseHang)
		}
	})
	setHandler(func(ch ssh.Channel) {
		select {
		case <-releaseHang:
		case <-time.After(2 * time.Second):
		}
		_ = ch.CloseWrite()
		_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
	})
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "agy timeout")
	body = r.json()
	if body["refreshed"] != false || body["refresh_error"] != "timeout" {
		t.Fatalf("agy timeout = %+v", body)
	}
	close(releaseHang)

	// 4. Empty output -> empty, does not write cache.
	setHandler(sshExecReply("   \n", 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "agy empty")
	body = r.json()
	if body["refreshed"] != false || body["refresh_error"] != "empty" {
		t.Fatalf("agy empty = %+v", body)
	}

	// 5. Unparseable non-empty output -> parse_failed, does not write cache.
	setHandler(sshExecReply("not-a-tsv-line\n", 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "agy parse failed")
	body = r.json()
	if body["refreshed"] != false || body["refresh_error"] != "parse_failed" {
		t.Fatalf("agy parse failed = %+v", body)
	}

	// 6. Success -> returns parsed models, writes memory + SQLite cache.
	agyTSV := "gemini-4-neon-high\tGemini 4 Neon (High)\nclaude-opus-5-5-medium\tClaude Opus 5.5 (Medium)\n"
	setHandler(sshExecReply(agyTSV, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "agy refresh ok")
	body = r.json()
	if body["refreshed"] != true || body["source"] != "detected" {
		t.Fatalf("agy refresh ok = %+v", body)
	}
	models := body["models"].([]any)
	if len(models) != 2 || models[0].(map[string]any)["value"] != "gemini-4-neon-high" || models[0].(map[string]any)["provider"] != "gemini" ||
		models[1].(map[string]any)["value"] != "claude-opus-5-5-medium" || models[1].(map[string]any)["provider"] != "anthropic" {
		t.Fatalf("unexpected agy models = %+v", models)
	}

	// Simulate restart: clear memory cache, verify SQLite still serves detected list without SSH.
	beforeRestart := execSeen.Load()
	agyModelsCacheMu.Lock()
	delete(agyModelsCache, sess.HostID)
	agyModelsCacheMu.Unlock()
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy", nil)
	mustStatus(t, r, http.StatusOK, "agy after restart")
	body = r.json()
	if body["source"] != "detected" || len(body["models"].([]any)) != 2 || execSeen.Load() != beforeRestart {
		t.Fatalf("agy after restart = %+v execSeen=%d (want %d)", body, execSeen.Load(), beforeRestart)
	}

	// 7. Subsequent failing refresh (parse_failed) must NOT overwrite existing cache.
	setHandler(sshExecReply("broken-output\n", 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "agy fail preserves cache")
	body = r.json()
	if body["refreshed"] != false || body["refresh_error"] != "parse_failed" || len(body["models"].([]any)) != 2 {
		t.Fatalf("expected existing 2 agy models preserved, got %+v", body)
	}

	// 8. Concurrent refresh deduplication (singleflight): two requests trigger only 1 `agy models`.
	beforeSF := execSeen.Load()
	started := make(chan struct{}, 2)
	gate := make(chan struct{})
	setHandler(func(ch ssh.Channel) {
		started <- struct{}{}
		<-gate
		sshExecReply("gemini-4-flash-high\tGemini 4 Flash (High)\n", 0)(ch)
	})
	var wg sync.WaitGroup
	results := make([]map[string]any, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp := adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
			if resp.Status != http.StatusOK {
				t.Errorf("concurrent agy[%d] status=%d", idx, resp.Status)
				return
			}
			results[idx] = resp.json()
		}(i)
	}
	<-started
	time.Sleep(40 * time.Millisecond)
	close(gate)
	wg.Wait()
	if got := execSeen.Load() - beforeSF; got != 1 {
		t.Fatalf("expected 1 singleflight agy exec for 2 concurrent requests, got %d", got)
	}
	for i, res := range results {
		if res["refreshed"] != true || len(res["models"].([]any)) != 1 {
			t.Fatalf("concurrent agy[%d] = %+v", i, res)
		}
	}
}

func TestAPIAgentModelsAgyStrictSubsetGuard(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	hd := newFakeHerdr(t)

	var (
		mu       sync.Mutex
		handlers []func(ch ssh.Channel)
		execSeen atomic.Int32
	)
	queueHandlers := func(fns ...func(ch ssh.Channel)) {
		mu.Lock()
		handlers = append(handlers[:0], fns...)
		mu.Unlock()
	}

	sessID := herdrExecEnv(t, h, adm, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
		if cmd == agyModelsCommand {
			execSeen.Add(1)
			mu.Lock()
			var fn func(ssh.Channel)
			if len(handlers) > 0 {
				fn = handlers[0]
				handlers = handlers[1:]
			}
			mu.Unlock()
			if fn == nil {
				return sshExecReply("", 1)
			}
			return fn
		}
		return nil
	})
	sess, err := h.terms.GetAny(sessID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		agyModelsCacheMu.Lock()
		delete(agyModelsCache, sess.HostID)
		delete(agyModelsFlight, sess.HostID)
		agyModelsCacheMu.Unlock()
	})

	makeTSV := func(nums ...int) string {
		var sb strings.Builder
		for _, n := range nums {
			sb.WriteString("agy-model-")
			sb.WriteString(strconv.Itoa(n))
			sb.WriteString("\tAgy Model ")
			sb.WriteString(strconv.Itoa(n))
			sb.WriteByte('\n')
		}
		return sb.String()
	}
	full13 := makeTSV(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13)
	sub10A := makeTSV(1, 2, 3, 4, 5, 6, 7, 8, 9, 10)
	sub10B := makeTSV(4, 5, 6, 7, 8, 9, 10, 11, 12, 13)
	withNew11 := makeTSV(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 14)

	waitRecheck := func() {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			agyModelsCacheMu.Lock()
			done := agyModelsRecheckDone[sess.HostID]
			agyModelsCacheMu.Unlock()
			if done == nil {
				return
			}
			select {
			case <-done:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
		t.Fatal("timed out waiting for background agy model recheck")
	}

	// 1. Cold cache (first fetch): adopts result directly without a recheck.
	queueHandlers(sshExecReply(full13, 0))
	r := adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "cold fetch 13")
	if got := len(r.json()["models"].([]any)); got != 13 {
		t.Fatalf("cold fetch models = %d, want 13", got)
	}
	if r.json()["refreshed"] != true {
		t.Fatalf("cold fetch refreshed = %v, want true", r.json()["refreshed"])
	}
	if execSeen.Load() != 1 {
		t.Fatalf("cold fetch execSeen = %d, want 1", execSeen.Load())
	}

	// Pin an older cached_at (20h ago) to verify honest cached_at / stale reporting.
	oldAt := time.Now().Add(-20 * time.Hour).Truncate(time.Second)
	setCachedAt := func(at time.Time) {
		agyModelsCacheMu.Lock()
		ent := agyModelsCache[sess.HostID]
		ent.at = at
		agyModelsCache[sess.HostID] = ent
		agyModelsCacheMu.Unlock()
		if raw, merr := marshalAgyGroups(ent.groups); merr == nil {
			_ = h.srv.store.PutModelList(context.Background(), agyModelStoreKey(sess.HostID), at.Unix(), raw)
		}
	}

	// 2. Explicit refresh (fresh=true): subset A then full 13 -> synchronous recheck returns full 13 and marks refreshed.
	setCachedAt(oldAt)
	before := execSeen.Load()
	queueHandlers(sshExecReply(sub10A, 0), sshExecReply(full13, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "subset then full")
	body := r.json()
	if got := len(body["models"].([]any)); got != 13 {
		t.Fatalf("explicit refresh subset+full models = %d, want 13", got)
	}
	if body["refreshed"] != true {
		t.Fatalf("explicit refresh subset+full refreshed = %v, want true", body["refreshed"])
	}
	if got := int64(body["cached_at"].(float64)); got <= oldAt.Unix() {
		t.Fatalf("explicit refresh subset+full cached_at = %d, want > %d", got, oldAt.Unix())
	}
	if got := execSeen.Load() - before; got != 2 {
		t.Fatalf("explicit refresh subset+full exec count = %d, want 2", got)
	}

	// 3. Explicit refresh: subset A then different subset B -> returns original cached 13 with original cached_at (NOT refreshed).
	setCachedAt(oldAt)
	before = execSeen.Load()
	queueHandlers(sshExecReply(sub10A, 0), sshExecReply(sub10B, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "different subsets")
	body = r.json()
	if got := len(body["models"].([]any)); got != 13 {
		t.Fatalf("different subsets models = %d, want 13", got)
	}
	if body["refreshed"] != false {
		t.Fatalf("different subsets refreshed = %v, want false", body["refreshed"])
	}
	if got := int64(body["cached_at"].(float64)); got != oldAt.Unix() {
		t.Fatalf("different subsets cached_at = %d, want original %d", got, oldAt.Unix())
	}
	if body["stale"] != true {
		t.Fatalf("different subsets stale = %v, want true", body["stale"])
	}
	if got := execSeen.Load() - before; got != 2 {
		t.Fatalf("different subsets exec count = %d, want 2", got)
	}

	// 4. Explicit refresh: subset A then failure -> returns original cached 13 with original cached_at (NOT refreshed).
	setCachedAt(oldAt)
	before = execSeen.Load()
	queueHandlers(sshExecReply(sub10A, 0), sshExecReply("", 1))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "subset then failure")
	body = r.json()
	if got := len(body["models"].([]any)); got != 13 {
		t.Fatalf("subset+fail models = %d, want 13", got)
	}
	if body["refreshed"] != false {
		t.Fatalf("subset+fail refreshed = %v, want false", body["refreshed"])
	}
	if got := int64(body["cached_at"].(float64)); got != oldAt.Unix() {
		t.Fatalf("subset+fail cached_at = %d, want original %d", got, oldAt.Unix())
	}
	if body["stale"] != true {
		t.Fatalf("subset+fail stale = %v, want true", body["stale"])
	}
	if got := execSeen.Load() - before; got != 2 {
		t.Fatalf("subset+fail exec count = %d, want 2", got)
	}

	// 5. Explicit refresh: total duration cap prevents slow second fetch from doubling timeout.
	origTimeout := agyModelsFetchTimeout
	agyModelsFetchTimeout = 160 * time.Millisecond
	t.Cleanup(func() { agyModelsFetchTimeout = origTimeout })
	setCachedAt(oldAt)
	hangRelease := make(chan struct{})
	t.Cleanup(func() { close(hangRelease) })
	queueHandlers(
		func(ch ssh.Channel) {
			time.Sleep(80 * time.Millisecond)
			sshExecReply(sub10A, 0)(ch)
		},
		func(ch ssh.Channel) {
			select {
			case <-hangRelease:
			case <-time.After(2 * time.Second):
			}
			ch.Close()
		},
	)
	capStart := time.Now()
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	capElapsed := time.Since(capStart)
	agyModelsFetchTimeout = origTimeout
	mustStatus(t, r, http.StatusOK, "subset then slow timeout")
	body = r.json()
	if got := len(body["models"].([]any)); got != 13 {
		t.Fatalf("timeout recheck models = %d, want 13", got)
	}
	if body["refreshed"] != false {
		t.Fatalf("timeout recheck refreshed = %v, want false", body["refreshed"])
	}
	if got := int64(body["cached_at"].(float64)); got != oldAt.Unix() {
		t.Fatalf("timeout recheck cached_at = %d, want original %d", got, oldAt.Unix())
	}
	if capElapsed > 600*time.Millisecond {
		t.Fatalf("explicit refresh exceeded total duration cap: took %v", capElapsed)
	}

	// 6. Explicit refresh: subset A twice -> synchronously adopts, caches, and returns shorter 10-model list.
	setCachedAt(oldAt)
	before = execSeen.Load()
	queueHandlers(sshExecReply(sub10A, 0), sshExecReply(sub10A, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "confirmed same subset")
	body = r.json()
	if got := len(body["models"].([]any)); got != 10 {
		t.Fatalf("explicit refresh confirmed subset models = %d, want 10 synchronously", got)
	}
	if body["refreshed"] != true {
		t.Fatalf("explicit refresh confirmed subset refreshed = %v, want true", body["refreshed"])
	}
	if got := int64(body["cached_at"].(float64)); got <= oldAt.Unix() {
		t.Fatalf("explicit refresh confirmed subset cached_at = %d, want > %d", got, oldAt.Unix())
	}
	if got := execSeen.Load() - before; got != 2 {
		t.Fatalf("explicit refresh confirmed subset exec count = %d, want 2", got)
	}
	// Verify SQLite also persisted the confirmed 10-model list.
	agyModelsCacheMu.Lock()
	delete(agyModelsCache, sess.HostID)
	agyModelsCacheMu.Unlock()
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy", nil)
	if got := len(r.json()["models"].([]any)); got != 10 {
		t.Fatalf("SQLite cache after confirmed subset = %d, want 10", got)
	}

	// 7. Non-explicit refresh (fresh=false, e.g. expired cache lookup): keeps background recheck
	// so UI returns cached 13 immediately without waiting for the second fetch.
	queueHandlers(sshExecReply(full13, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "re-seed 13 for non-fresh test")
	setCachedAt(oldAt) // expire TTL so fetchAgyModels(fresh=false) triggers a fetch
	recheckStarted := make(chan struct{}, 1)
	recheckGate := make(chan struct{})
	queueHandlers(
		sshExecReply(sub10A, 0),
		func(ch ssh.Channel) {
			recheckStarted <- struct{}{}
			<-recheckGate
			sshExecReply(sub10A, 0)(ch)
		},
	)
	groups, err := h.srv.fetchAgyModels(context.Background(), sess, false)
	if err != nil {
		t.Fatalf("non-fresh fetchAgyModels error: %v", err)
	}
	if got := len(groups); got != 13 {
		t.Fatalf("non-fresh fetch should return cached 13 immediately, got %d", got)
	}
	select {
	case <-recheckStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("expected background recheck to start for non-fresh strict subset")
	}
	close(recheckGate)
	waitRecheck()
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy", nil)
	if got := len(r.json()["models"].([]any)); got != 10 {
		t.Fatalf("cache after non-fresh background recheck = %d, want 10", got)
	}

	// 8. Seed 13 again, then refresh returns 11 with a NEW model (not a strict subset).
	// Must adopt immediately in 1 exec without recheck.
	queueHandlers(sshExecReply(full13, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "re-seed 13")
	before = execSeen.Load()
	queueHandlers(sshExecReply(withNew11, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "non-subset with new model")
	if got := len(r.json()["models"].([]any)); got != 11 {
		t.Fatalf("non-subset with new model = %d, want 11", got)
	}
	if got := execSeen.Load() - before; got != 1 {
		t.Fatalf("non-subset exec count = %d, want 1 (no recheck)", got)
	}
}

func TestAPIAgentModelsOpenCodeExecRefreshErrorsAndSingleflight(t *testing.T) {
	origTimeout := ocModelsFetchTimeout
	ocModelsFetchTimeout = 180 * time.Millisecond
	t.Cleanup(func() { ocModelsFetchTimeout = origTimeout })

	h := newHarness(t)
	adm := h.admin()
	hd := newFakeHerdr(t)

	modelCmd := ocAPICommand("GET", "/api/model", "")
	provCmd := ocAPICommand("GET", "/api/provider", "")

	var (
		mu         sync.Mutex
		modelFn    func(ch ssh.Channel)
		provFn     func(ch ssh.Channel)
		modelCalls atomic.Int32
		provCalls  atomic.Int32
	)
	setHandlers := func(mfn, pfn func(ch ssh.Channel)) {
		mu.Lock()
		modelFn, provFn = mfn, pfn
		mu.Unlock()
	}

	sessID := herdrExecEnv(t, h, adm, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
		switch cmd {
		case modelCmd:
			modelCalls.Add(1)
			mu.Lock()
			fn := modelFn
			mu.Unlock()
			return fn
		case provCmd:
			provCalls.Add(1)
			mu.Lock()
			fn := provFn
			mu.Unlock()
			return fn
		}
		return nil
	})
	sess, err := h.terms.GetAny(sessID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ocModelCache.mu.Lock()
		delete(ocModelCache.m, sess.HostID)
		delete(ocModelCache.flight, sess.HostID)
		ocModelCache.mu.Unlock()
	})

	// 1. Cold cache non-refresh GET must NOT run remote command, reports source=none & can_refresh=true.
	r := adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode", nil)
	mustStatus(t, r, http.StatusOK, "cold opencode")
	body := r.json()
	if body["source"] != "none" || body["can_refresh"] != true || modelCalls.Load() != 0 {
		t.Fatalf("cold opencode = %+v modelCalls=%d", body, modelCalls.Load())
	}

	// 2. Command not found (exit 127) -> command_not_found, does not call /api/provider or write cache.
	setHandlers(sshExecReply("", 127), sshExecReply(`{"data":[]}`, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "opencode exit 127")
	body = r.json()
	if body["refreshed"] != false || body["refresh_error"] != "command_not_found" || provCalls.Load() != 0 {
		t.Fatalf("opencode exit 127 = %+v provCalls=%d", body, provCalls.Load())
	}

	// 3. Timeout -> timeout, does not write cache.
	releaseHang := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseHang:
		default:
			close(releaseHang)
		}
	})
	setHandlers(func(ch ssh.Channel) {
		select {
		case <-releaseHang:
		case <-time.After(2 * time.Second):
		}
		_ = ch.CloseWrite()
		_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
	}, sshExecReply(`{"data":[]}`, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "opencode timeout")
	body = r.json()
	if body["refreshed"] != false || body["refresh_error"] != "timeout" {
		t.Fatalf("opencode timeout = %+v", body)
	}
	close(releaseHang)

	// 4. Empty output and empty data array -> empty, does not write cache.
	setHandlers(sshExecReply("", 0), sshExecReply(`{"data":[]}`, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "opencode blank output")
	if body := r.json(); body["refreshed"] != false || body["refresh_error"] != "empty" {
		t.Fatalf("opencode blank output = %+v", body)
	}

	setHandlers(sshExecReply(`{"data":[]}`, 0), sshExecReply(`{"data":[]}`, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "opencode empty data")
	if body := r.json(); body["refreshed"] != false || body["refresh_error"] != "empty" {
		t.Fatalf("opencode empty data = %+v", body)
	}

	// 5. Parse failures (corrupt JSON / missing data field) -> parse_failed, does not write cache.
	setHandlers(sshExecReply(`{"data":[`, 0), sshExecReply(`{"data":[]}`, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "opencode truncated json")
	if body := r.json(); body["refreshed"] != false || body["refresh_error"] != "parse_failed" {
		t.Fatalf("opencode truncated json = %+v", body)
	}

	setHandlers(sshExecReply(`{"error":"not ready"}`, 0), sshExecReply(`{"data":[]}`, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "opencode missing data")
	if body := r.json(); body["refreshed"] != false || body["refresh_error"] != "parse_failed" {
		t.Fatalf("opencode missing data = %+v", body)
	}

	// 6. Success -> filters by connected providers, infers provider icons, writes memory + SQLite cache.
	modelsJSON := `{"data":[
		{"id":"deepseek-v4-pro","providerID":"opencode-go","name":"DeepSeek V4 Pro"},
		{"id":"llama-3.3-70b-versatile","providerID":"groq","name":"Llama 3.3 70B"},
		{"id":"ignored-model","providerID":"disconnected","name":"Ignored"}
	]}`
	provsJSON := `{"data":[{"id":"opencode-go","name":"OpenCode Go"},{"id":"groq","name":"Groq"}]}`
	setHandlers(sshExecReply(modelsJSON, 0), sshExecReply(provsJSON, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "opencode refresh ok")
	body = r.json()
	if body["refreshed"] != true || body["source"] != "detected" {
		t.Fatalf("opencode refresh ok = %+v", body)
	}
	models := body["models"].([]any)
	if len(models) != 2 ||
		models[0].(map[string]any)["value"] != "opencode-go/deepseek-v4-pro" || models[0].(map[string]any)["provider"] != "deepseek" ||
		models[1].(map[string]any)["value"] != "groq/llama-3.3-70b-versatile" || models[1].(map[string]any)["provider"] != "groq" {
		t.Fatalf("unexpected opencode models = %+v", models)
	}

	// Simulate restart: clear memory cache, verify SQLite (opencode:<hostID>) still serves detected list without SSH.
	beforeRestart := modelCalls.Load()
	ocModelCache.mu.Lock()
	delete(ocModelCache.m, sess.HostID)
	ocModelCache.mu.Unlock()
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode", nil)
	mustStatus(t, r, http.StatusOK, "opencode after restart")
	body = r.json()
	if body["source"] != "detected" || len(body["models"].([]any)) != 2 || modelCalls.Load() != beforeRestart {
		t.Fatalf("opencode after restart = %+v modelCalls=%d (want %d)", body, modelCalls.Load(), beforeRestart)
	}

	// 7. Subsequent failing refresh (empty) must NOT overwrite existing cache.
	setHandlers(sshExecReply(`{"data":[]}`, 0), sshExecReply(`{"data":[]}`, 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "opencode empty preserves cache")
	body = r.json()
	if body["refreshed"] != false || body["refresh_error"] != "empty" || len(body["models"].([]any)) != 2 {
		t.Fatalf("expected existing 2 opencode models preserved, got %+v", body)
	}

	// 8. Concurrent refresh deduplication (singleflight): two requests trigger only 1 /api/model + 1 /api/provider.
	beforeModelSF := modelCalls.Load()
	beforeProvSF := provCalls.Load()
	started := make(chan struct{}, 2)
	gate := make(chan struct{})
	setHandlers(func(ch ssh.Channel) {
		started <- struct{}{}
		<-gate
		sshExecReply(`{"data":[{"id":"claude-opus-5-5","providerID":"anthropic","name":"Claude Opus 5.5"}]}`, 0)(ch)
	}, sshExecReply(`{"data":[{"id":"anthropic","name":"Anthropic"}]}`, 0))
	var wg sync.WaitGroup
	results := make([]map[string]any, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp := adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
			if resp.Status != http.StatusOK {
				t.Errorf("concurrent opencode[%d] status=%d", idx, resp.Status)
				return
			}
			results[idx] = resp.json()
		}(i)
	}
	<-started
	time.Sleep(40 * time.Millisecond)
	close(gate)
	wg.Wait()
	if gotM, gotP := modelCalls.Load()-beforeModelSF, provCalls.Load()-beforeProvSF; gotM != 1 || gotP != 1 {
		t.Fatalf("expected 1 singleflight opencode model+provider exec, got model=%d prov=%d", gotM, gotP)
	}
	for i, res := range results {
		if res["refreshed"] != true || len(res["models"].([]any)) != 1 {
			t.Fatalf("concurrent opencode[%d] = %+v", i, res)
		}
	}
}

func TestAPIAgentModelsOpenCodeCLIFallbackOnColdV25(t *testing.T) {
	// Unit-check parseOpenCodeModelsCLI edge cases (blank/ANSI/non-ref/dedup/empty).
	if _, _, err := parseOpenCodeModelsCLI([]byte("  \n\x1b[2Kloading...\nnot-a-model\nhttps://opencode.ai/docs\n/usr/local/bin\n")); !errors.Is(err, errOCModelsEmpty) {
		t.Fatalf("parseOpenCodeModelsCLI non-refs err = %v, want errOCModelsEmpty", err)
	}
	parsed, provs, err := parseOpenCodeModelsCLI([]byte("\n\x1b[32mopencode-go/deepseek-v4.1-flash\x1b[0m\n\x1b[2Kbad/line\nplain heading\nopencode-go/deepseek-v4.1-flash\ngoogle-ai-plan/gemini-4-carbon\n"))
	if err != nil {
		t.Fatalf("parseOpenCodeModelsCLI valid err = %v", err)
	}
	if len(parsed) != 2 ||
		parsed[0].ProviderID != "opencode-go" || parsed[0].ID != "deepseek-v4.1-flash" || parsed[0].Name != "deepseek-v4.1-flash" ||
		parsed[1].ProviderID != "google-ai-plan" || parsed[1].ID != "gemini-4-carbon" || parsed[1].Name != "gemini-4-carbon" ||
		!provs["opencode-go"] || !provs["google-ai-plan"] || len(provs) != 2 {
		t.Fatalf("parseOpenCodeModelsCLI = models:%+v provs:%+v", parsed, provs)
	}

	modelCmd := ocAPICommand("GET", "/api/model", "")
	provCmd := ocAPICommand("GET", "/api/provider", "")
	cliCmd := ocModelsCLICommand()

	t.Run("empty_api_data_falls_back_to_cli", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)

		var (
			modelCalls atomic.Int32
			provCalls  atomic.Int32
			cliCalls   atomic.Int32
		)
		sessID := herdrExecEnv(t, h, adm, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
			switch cmd {
			case modelCmd:
				modelCalls.Add(1)
				return sshExecReply(`{"location":{"directory":"/home/dev"},"data":[]}`, 0)
			case provCmd:
				provCalls.Add(1)
				return sshExecReply(`{"data":[]}`, 0)
			case cliCmd:
				cliCalls.Add(1)
				return sshExecReply("opencode-go/deepseek-v4.1-flash\ngoogle-ai-plan/gemini-4-carbon\n", 0)
			}
			return nil
		})
		sess, err := h.terms.GetAny(sessID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ocModelCache.mu.Lock()
			delete(ocModelCache.m, sess.HostID)
			delete(ocModelCache.flight, sess.HostID)
			ocModelCache.mu.Unlock()
		})

		r := adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
		mustStatus(t, r, http.StatusOK, "opencode cold empty fallback")
		body := r.json()
		if body["refreshed"] != true || body["source"] != "detected" {
			t.Fatalf("cold empty fallback = %+v", body)
		}
		if modelCalls.Load() != 1 || cliCalls.Load() != 1 || provCalls.Load() != 0 {
			t.Fatalf("exec counts model=%d cli=%d prov=%d, want 1/1/0", modelCalls.Load(), cliCalls.Load(), provCalls.Load())
		}
		models := body["models"].([]any)
		if len(models) != 2 ||
			models[0].(map[string]any)["value"] != "opencode-go/deepseek-v4.1-flash" ||
			models[1].(map[string]any)["value"] != "google-ai-plan/gemini-4-carbon" {
			t.Fatalf("unexpected fallback models = %+v", models)
		}

		// Verify in-memory cache populated.
		ocModelCache.mu.Lock()
		ent, ok := ocModelCache.m[sess.HostID]
		ocModelCache.mu.Unlock()
		if !ok || len(ent.models) != 2 || !ent.providers["opencode-go"] || !ent.providers["google-ai-plan"] {
			t.Fatalf("in-memory cache after fallback = ok:%v ent:%+v", ok, ent)
		}

		// Verify SQLite cache survives clearing memory cache without new SSH execs.
		ocModelCache.mu.Lock()
		delete(ocModelCache.m, sess.HostID)
		ocModelCache.mu.Unlock()
		r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode", nil)
		mustStatus(t, r, http.StatusOK, "opencode fallback cached in sqlite")
		body = r.json()
		if body["source"] != "detected" || len(body["models"].([]any)) != 2 || modelCalls.Load() != 1 || cliCalls.Load() != 1 {
			t.Fatalf("sqlite cache after fallback = %+v modelCalls=%d cliCalls=%d", body, modelCalls.Load(), cliCalls.Load())
		}
	})

	t.Run("api_sub_timeout_falls_back_to_cli", func(t *testing.T) {
		origFetch := ocModelsFetchTimeout
		origSub := ocModelsAPISubTimeout
		ocModelsFetchTimeout = 500 * time.Millisecond
		ocModelsAPISubTimeout = 40 * time.Millisecond
		t.Cleanup(func() {
			ocModelsFetchTimeout = origFetch
			ocModelsAPISubTimeout = origSub
		})

		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)

		releaseHang := make(chan struct{})
		t.Cleanup(func() {
			select {
			case <-releaseHang:
			default:
				close(releaseHang)
			}
		})

		var (
			modelCalls atomic.Int32
			provCalls  atomic.Int32
			cliCalls   atomic.Int32
		)
		sessID := herdrExecEnv(t, h, adm, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
			switch cmd {
			case modelCmd:
				modelCalls.Add(1)
				return func(ch ssh.Channel) {
					select {
					case <-releaseHang:
					case <-time.After(2 * time.Second):
					}
					_ = ch.CloseWrite()
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
				}
			case provCmd:
				provCalls.Add(1)
				return sshExecReply(`{"data":[]}`, 0)
			case cliCmd:
				cliCalls.Add(1)
				return sshExecReply("opencode-go/deepseek-v4.1-flash\ngoogle-ai-plan/gemini-4-carbon\n", 0)
			}
			return nil
		})
		sess, err := h.terms.GetAny(sessID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ocModelCache.mu.Lock()
			delete(ocModelCache.m, sess.HostID)
			delete(ocModelCache.flight, sess.HostID)
			ocModelCache.mu.Unlock()
		})

		r := adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
		mustStatus(t, r, http.StatusOK, "opencode api sub-timeout fallback")
		body := r.json()
		if body["refreshed"] != true || body["source"] != "detected" {
			t.Fatalf("api sub-timeout fallback = %+v", body)
		}
		if modelCalls.Load() != 1 || cliCalls.Load() != 1 || provCalls.Load() != 0 {
			t.Fatalf("exec counts model=%d cli=%d prov=%d, want 1/1/0", modelCalls.Load(), cliCalls.Load(), provCalls.Load())
		}
		models := body["models"].([]any)
		if len(models) != 2 ||
			models[0].(map[string]any)["value"] != "opencode-go/deepseek-v4.1-flash" ||
			models[1].(map[string]any)["value"] != "google-ai-plan/gemini-4-carbon" {
			t.Fatalf("unexpected sub-timeout fallback models = %+v", models)
		}
		close(releaseHang)
	})
}

func TestOpenCodeLongModelRefConversationPreservedNewAgentFiltered(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	hd := newFakeHerdr(t)

	longID := strings.Repeat("m", 120)
	fullRef := "team-gateway/" + longID // 133 chars: valid for conversation picker (<=64 + / + <=120), >128 for startup CLI
	if _, _, ok := splitOpenCodeModelRef(fullRef); !ok {
		t.Fatalf("expected %q (len=%d) to pass conversation validation", fullRef, len(fullRef))
	}
	if agentModelOK("opencode", fullRef) {
		t.Fatalf("expected %q (len=%d) to exceed startup CLI limit", fullRef, len(fullRef))
	}

	rawModels, _ := json.Marshal(map[string]any{
		"data": []any{
			map[string]any{"id": longID, "providerID": "team-gateway", "name": "Long Gateway Model"},
		},
	})
	rawProvs := `{"data":[{"id":"team-gateway","name":"Team Gateway"}]}`
	modelCmd := ocAPICommand("GET", "/api/model", "")
	provCmd := ocAPICommand("GET", "/api/provider", "")

	sessID := herdrExecEnv(t, h, adm, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
		switch cmd {
		case modelCmd:
			return sshExecReply(string(rawModels), 0)
		case provCmd:
			return sshExecReply(rawProvs, 0)
		}
		return nil
	})
	sess, err := h.terms.GetAny(sessID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ocModelCache.mu.Lock()
		delete(ocModelCache.m, sess.HostID)
		delete(ocModelCache.flight, sess.HostID)
		ocModelCache.mu.Unlock()
	})

	// 1. Conversation model listing & caching must succeed for >128-char conversation-valid refs.
	rec := httptest.NewRecorder()
	var outcome, reason string
	h.srv.convoOpenCodeModels(rec, context.Background(), sess, "", convoNoSession, "", &outcome, &reason, func() {})
	if rec.Code != http.StatusOK {
		t.Fatalf("convoOpenCodeModels status=%d body=%s", rec.Code, rec.Body.String())
	}
	var convoResp struct {
		Models []modelOpt `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &convoResp); err != nil {
		t.Fatalf("decode convo response: %v", err)
	}
	if len(convoResp.Models) != 1 || convoResp.Models[0].Label != fullRef {
		t.Fatalf("conversation models = %+v, want [%s]", convoResp.Models, fullRef)
	}
	if _, raw, found, err := h.srv.store.ModelList(context.Background(), ocModelStoreKey(sess.HostID)); err != nil || !found || !bytes.Contains(raw, []byte(longID)) {
		t.Fatalf("expected SQLite cache to keep conversation model, found=%v err=%v", found, err)
	}

	// 2. New Agent dialog refresh filters via startup validation and reports empty without breaking conversation cache.
	r := adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "new-agent opencode long ref refresh")
	body := r.json()
	if body["refreshed"] != false || body["refresh_error"] != "empty" || body["source"] != "none" || len(body["models"].([]any)) != 0 {
		t.Fatalf("new-agent long ref refresh = %+v, want refreshed=false refresh_error=empty", body)
	}

	// Conversation cache must still serve the long model ref.
	models, provs, _ := h.srv.ocCachedModels(context.Background(), sess.HostID)
	opts := ocModelOpts(models, provs, ocSessionRef{})
	if len(opts) != 1 || opts[0].Label != fullRef {
		t.Fatalf("conversation cache broken after new-agent refresh: %+v", opts)
	}
}

func TestAPIAgentModelsOpenCodeProviderFailurePreservesCache(t *testing.T) {
	origTimeout := ocModelsFetchTimeout
	ocModelsFetchTimeout = 180 * time.Millisecond
	t.Cleanup(func() { ocModelsFetchTimeout = origTimeout })

	h := newHarness(t)
	adm := h.admin()
	hd := newFakeHerdr(t)

	modelCmd := ocAPICommand("GET", "/api/model", "")
	provCmd := ocAPICommand("GET", "/api/provider", "")

	var (
		mu      sync.Mutex
		modelFn func(ch ssh.Channel)
		provFn  func(ch ssh.Channel)
	)
	setHandlers := func(mfn, pfn func(ch ssh.Channel)) {
		mu.Lock()
		modelFn, provFn = mfn, pfn
		mu.Unlock()
	}

	sessID := herdrExecEnv(t, h, adm, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
		switch cmd {
		case modelCmd:
			mu.Lock()
			fn := modelFn
			mu.Unlock()
			return fn
		case provCmd:
			mu.Lock()
			fn := provFn
			mu.Unlock()
			return fn
		}
		return nil
	})
	sess, err := h.terms.GetAny(sessID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ocModelCache.mu.Lock()
		delete(ocModelCache.m, sess.HostID)
		delete(ocModelCache.flight, sess.HostID)
		ocModelCache.mu.Unlock()
	})

	modelsJSON := `{"data":[
		{"id":"deepseek-v4-pro","providerID":"opencode-go","name":"DeepSeek V4 Pro"},
		{"id":"ignored-model","providerID":"disconnected","name":"Ignored Model"}
	]}`
	provsJSON := `{"data":[{"id":"opencode-go","name":"OpenCode Go"}]}`

	// 1. Seed valid cache with provider filter active.
	setHandlers(sshExecReply(modelsJSON, 0), sshExecReply(provsJSON, 0))
	r := adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "seed opencode cache")
	body := r.json()
	if body["refreshed"] != true || len(body["models"].([]any)) != 1 || body["models"].([]any)[0].(map[string]any)["value"] != "opencode-go/deepseek-v4-pro" {
		t.Fatalf("seed opencode refresh = %+v", body)
	}
	ocModelCache.mu.Lock()
	seedAt := ocModelCache.m[sess.HostID].at
	ocModelCache.mu.Unlock()
	seedAtUnix, seedRaw, seedFound, err := h.srv.store.ModelList(context.Background(), ocModelStoreKey(sess.HostID))
	if err != nil || !seedFound {
		t.Fatalf("expected seeded SQLite cache: found=%v err=%v", seedFound, err)
	}

	assertCacheUnchanged := func(label string, resp map[string]any, wantErr string) {
		t.Helper()
		if resp["refreshed"] != false || resp["refresh_error"] != wantErr {
			t.Fatalf("%s: got refreshed=%v refresh_error=%v, want false / %q (%+v)", label, resp["refreshed"], resp["refresh_error"], wantErr, resp)
		}
		gotModels := resp["models"].([]any)
		if len(gotModels) != 1 || gotModels[0].(map[string]any)["value"] != "opencode-go/deepseek-v4-pro" {
			t.Fatalf("%s: expected cached filtered model preserved, got %+v", label, gotModels)
		}
		ocModelCache.mu.Lock()
		ent := ocModelCache.m[sess.HostID]
		ocModelCache.mu.Unlock()
		if !ent.at.Equal(seedAt) || !ent.providers["opencode-go"] || len(ent.providers) != 1 {
			t.Fatalf("%s: in-memory cache was overwritten: at=%v providers=%+v", label, ent.at, ent.providers)
		}
		gotUnix, gotRaw, gotFound, gerr := h.srv.store.ModelList(context.Background(), ocModelStoreKey(sess.HostID))
		if gerr != nil || !gotFound || gotUnix != seedAtUnix || !bytes.Equal(gotRaw, seedRaw) {
			t.Fatalf("%s: SQLite cache was overwritten: unix=%d (want %d) raw=%s", label, gotUnix, seedAtUnix, string(gotRaw))
		}
	}

	// 2. /api/provider non-zero exit -> exec_failed, cache untouched.
	setHandlers(sshExecReply(modelsJSON, 0), sshExecReply("provider error\n", 1))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "provider exit 1")
	assertCacheUnchanged("provider exit 1", r.json(), "exec_failed")

	// 3. /api/provider timeout -> timeout, cache untouched.
	releaseHang := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseHang:
		default:
			close(releaseHang)
		}
	})
	setHandlers(sshExecReply(modelsJSON, 0), func(ch ssh.Channel) {
		select {
		case <-releaseHang:
		case <-time.After(2 * time.Second):
		}
		_ = ch.CloseWrite()
		_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
	})
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "provider timeout")
	assertCacheUnchanged("provider timeout", r.json(), "timeout")
	close(releaseHang)

	// 4. /api/provider malformed JSON, missing data field, and empty stdout -> parse_failed, cache untouched.
	for _, tc := range []struct {
		name string
		out  string
	}{
		{"truncated json", `{"data":[`},
		{"missing data", `{"error":"not ready"}`},
		{"empty stdout", "  \n"},
	} {
		setHandlers(sshExecReply(modelsJSON, 0), sshExecReply(tc.out, 0))
		r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=opencode&refresh=1", nil)
		mustStatus(t, r, http.StatusOK, "provider "+tc.name)
		assertCacheUnchanged("provider "+tc.name, r.json(), "parse_failed")
	}
}

func TestAPIAgentModelsAgyRejectsPlainTextAndPreservesCache(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	hd := newFakeHerdr(t)

	var (
		mu      sync.Mutex
		handler func(ch ssh.Channel)
	)
	setHandler := func(fn func(ch ssh.Channel)) {
		mu.Lock()
		handler = fn
		mu.Unlock()
	}

	sessID := herdrExecEnv(t, h, adm, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
		if cmd == agyModelsCommand {
			mu.Lock()
			fn := handler
			mu.Unlock()
			return fn
		}
		return nil
	})
	sess, err := h.terms.GetAny(sessID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		agyModelsCacheMu.Lock()
		delete(agyModelsCache, sess.HostID)
		delete(agyModelsFlight, sess.HostID)
		agyModelsCacheMu.Unlock()
	})

	// 1. Plain error text / headers with exit 0 on cold cache -> parse_failed, nothing cached.
	for _, tc := range []struct {
		name string
		out  string
	}{
		{"plain error prose", "Error fetching models\n"},
		{"tabbed error word", "Error\tfetching models\n"},
		{"lowercase error word", "error  fetching models\n"},
		{"table header", "ID\tDisplay Name\n"},
		{"numeric status", "404  Not Found\n"},
		{"flag help line", "--help  Show help\n"},
	} {
		setHandler(sshExecReply(tc.out, 0))
		r := adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
		mustStatus(t, r, http.StatusOK, tc.name)
		body := r.json()
		if body["refreshed"] != false || body["refresh_error"] != "parse_failed" || body["source"] != "none" || len(body["models"].([]any)) != 0 {
			t.Fatalf("%s: got %+v, want refreshed=false parse_failed source=none", tc.name, body)
		}
		if _, _, found, err := h.srv.store.ModelList(context.Background(), agyModelStoreKey(sess.HostID)); err != nil || found {
			t.Fatalf("%s: must not write SQLite cache, found=%v err=%v", tc.name, found, err)
		}
	}

	// 2. Valid TSV output populates cache.
	setHandler(sshExecReply("gemini-4-neon-high\tGemini 4 Neon (High)\n", 0))
	r := adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "seed agy cache")
	if body := r.json(); body["refreshed"] != true || len(body["models"].([]any)) != 1 {
		t.Fatalf("seed agy refresh = %+v", body)
	}
	_, seedRaw, seedFound, err := h.srv.store.ModelList(context.Background(), agyModelStoreKey(sess.HostID))
	if err != nil || !seedFound {
		t.Fatalf("expected seeded agy SQLite cache: found=%v err=%v", seedFound, err)
	}

	// 3. Subsequent exit-0 plain error text must NOT overwrite valid cache.
	setHandler(sshExecReply("Error fetching models\n", 0))
	r = adm.do("GET", "/api/sessions/"+sessID+"/agent-models?kind=agy&refresh=1", nil)
	mustStatus(t, r, http.StatusOK, "agy error prose preserves cache")
	body := r.json()
	if body["refreshed"] != false || body["refresh_error"] != "parse_failed" {
		t.Fatalf("agy error prose = %+v, want refreshed=false parse_failed", body)
	}
	models := body["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["value"] != "gemini-4-neon-high" {
		t.Fatalf("expected existing agy cache preserved, got %+v", models)
	}
	_, gotRaw, gotFound, err := h.srv.store.ModelList(context.Background(), agyModelStoreKey(sess.HostID))
	if err != nil || !gotFound || !bytes.Equal(gotRaw, seedRaw) {
		t.Fatalf("agy SQLite cache was overwritten: %s", string(gotRaw))
	}
}

func TestDevinInitialPromptNotInCmdline(t *testing.T) {
	const secret = "top-secret-prompt-token-98765"
	how := agentStart{model: "swe-2-high", prompt: secret}
	if args := agentArgs("devin", how); strings.Contains(strings.Join(args, " "), secret) {
		t.Fatalf("agentArgs leaked Devin prompt into CLI args: %q", args)
	}
	if cmd := agentStartCmd("/run/herdr.sock", "w1:p1", "devin-a", "devin", how); strings.Contains(cmd, secret) {
		t.Fatalf("agentStartCmd leaked Devin prompt into command line: %s", cmd)
	}
	if cmd := agentTmuxCmd("devin-a", "/w", "devin", "", how); strings.Contains(cmd, secret) {
		t.Fatalf("agentTmuxCmd leaked Devin prompt into command line: %s", cmd)
	}

	// Syntax check devinPaneProcCmd under sh, dash, and busybox sh.
	for _, cmd := range []string{
		devinPaneProcCmd("herdr", "w1:p1", "/run/herdr.sock", tmuxTargetID{}),
		devinPaneProcCmd("tmux", "%3", "", tmuxTargetID{SessionID: "$1", SocketPath: "/tmp/tmux-1000/default"}),
	} {
		chk := exec.Command("sh", "-n")
		chk.Stdin = strings.NewReader(cmd)
		if out, err := chk.CombinedOutput(); err != nil {
			t.Fatalf("devinPaneProcCmd sh -n failed: %v\n%s", err, out)
		}
		if p, err := exec.LookPath("busybox"); err == nil {
			bchk := exec.Command(p, "sh", "-n")
			bchk.Stdin = strings.NewReader(cmd)
			if out, err := bchk.CombinedOutput(); err != nil {
				t.Fatalf("devinPaneProcCmd busybox sh -n failed: %v\n%s", err, out)
			}
		}
	}

	// parseDevinPaneProc validates pid, start, and sid (convoNoSession or devinSessionID).
	if pid, st, sid, ok := parseDevinPaneProc([]byte("1234 56789 " + convoNoSession + "\n")); !ok || pid != 1234 || st != 56789 || sid != convoNoSession {
		t.Fatalf("parseDevinPaneProc fresh = (%d, %d, %q, %v)", pid, st, sid, ok)
	}
	if pid, st, sid, ok := parseDevinPaneProc([]byte("1234 56789 cuddly-dime\n")); !ok || pid != 1234 || st != 56789 || sid != "cuddly-dime" {
		t.Fatalf("parseDevinPaneProc locked = (%d, %d, %q, %v)", pid, st, sid, ok)
	}
	if _, _, _, ok := parseDevinPaneProc([]byte("1234 56789 BAD_SID\n")); ok {
		t.Fatal("parseDevinPaneProc must reject invalid sid")
	}

	idleScreen := string(readDevinScreenFixture(t, "01-start.txt"))
	approveScreen := string(readDevinScreenFixture(t, "04-approve-exec.txt"))
	wantDigest, ok := convo.DevinBoxDigest([]byte(idleScreen))
	if !ok {
		t.Fatal("expected box digest for 01-start.txt")
	}

	// 1. Waits through non-idle startup, retries once on pre-send exit 3, then delivers via gated paste.
	var procCalls, sendCalls int
	var gotPrompt, gotDigest, gotSID string
	resSent := deliverDevinInitialPrompt(context.Background(), secret, devinInitialPromptIO{
		findProc: func(context.Context) (int64, int64, string, bool) {
			procCalls++
			if procCalls == 1 {
				return 0, 0, "", false
			}
			if procCalls == 2 {
				return 42, 9001, convoNoSession, true
			}
			return 42, 9001, "cuddly-dime", true
		},
		screen: func(context.Context) (string, error) {
			return idleScreen, nil
		},
		send: func(_ context.Context, pid, start int64, sid, boxDigest, prompt string) error {
			sendCalls++
			if sendCalls == 1 {
				return &sshx.ExitError{Status: 3} // pre-send refusal (e.g. session lock just appeared)
			}
			gotPrompt, gotDigest, gotSID = prompt, boxDigest, sid
			return nil
		},
	}, 2*time.Second, 5*time.Millisecond)
	if resSent != promptSucceeded || sendCalls != 2 || gotPrompt != secret || gotDigest != wantDigest || gotSID != "cuddly-dime" {
		t.Fatalf("deliverDevinInitialPrompt: res=%v sendCalls=%d prompt=%q digest=%q sid=%q", resSent, sendCalls, gotPrompt, gotDigest, gotSID)
	}

	// 2. Non-idle (approval/picker) screen never pastes and returns promptNotRun on timeout.
	sendCalls = 0
	resSent = deliverDevinInitialPrompt(context.Background(), secret, devinInitialPromptIO{
		findProc: func(context.Context) (int64, int64, string, bool) {
			return 42, 9001, convoNoSession, true
		},
		screen: func(context.Context) (string, error) {
			return approveScreen, nil
		},
		send: func(context.Context, int64, int64, string, string, string) error {
			sendCalls++
			return nil
		},
	}, 30*time.Millisecond, 5*time.Millisecond)
	if resSent != promptNotRun || sendCalls != 0 {
		t.Fatalf("non-idle screen must not send: res=%v sendCalls=%d", resSent, sendCalls)
	}

	// 3. Uncertain / post-send error stops immediately without retrying and returns promptUnknown.
	sendCalls = 0
	resSent = deliverDevinInitialPrompt(context.Background(), secret, devinInitialPromptIO{
		findProc: func(context.Context) (int64, int64, string, bool) {
			return 42, 9001, convoNoSession, true
		},
		screen: func(context.Context) (string, error) {
			return idleScreen, nil
		},
		send: func(context.Context, int64, int64, string, string, string) error {
			sendCalls++
			return errors.New("connection dropped after paste")
		},
	}, 200*time.Millisecond, 5*time.Millisecond)
	if resSent != promptUnknown || sendCalls != 1 {
		t.Fatalf("uncertain error must not retry and return promptUnknown: res=%v sendCalls=%d", resSent, sendCalls)
	}
}

func TestHerdrSessionWaitReadyAndDone(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if cmd == herdr.DiscoverCommand {
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte(`{"sessions":[]}`))
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				ch.Close()
			}
		}
		return nil
	})
	hostID := h.hostFor(admin, srv.Addr.Port)
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "herdr_new", "name": "wait-test"},
	})
	mustStatus(t, r, 201, "open herdr_new")
	sessID := r.json()["id"].(string)
	uid := h.userID(admin)
	u := &store.User{ID: uid}
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}

	// Cancel any background watch from openSession and reset socket to test deterministic wait.
	h.srv.herdrSocks.cancelWatch(sessID)
	h.srv.herdrSocks.set(sessID, "")

	// 1. Register watch, call herdrSessionWait concurrently, then set socket after 30ms -> succeeds.
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	wh1 := h.srv.herdrSocks.registerWatch(sessID, cancel1)
	go func() {
		time.Sleep(30 * time.Millisecond)
		h.srv.herdrSocks.setIfWatching(sessID, wh1, "/run/herdr-ready.sock")
	}()
	req1 := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sessID+"/agents", nil)
	req1.SetPathValue("id", sessID)
	req1 = req1.WithContext(context.WithValue(ctx1, userKey, u))
	rec1 := httptest.NewRecorder()
	gotSess, gotSock := h.srv.herdrSessionWait(rec1, req1, 2*time.Second)
	if gotSess != sess || gotSock != "/run/herdr-ready.sock" {
		t.Fatalf("herdrSessionWait ready: got sess=%v sock=%q status=%d", gotSess, gotSock, rec1.Code)
	}
	h.srv.herdrSocks.clearWatch(sessID, wh1)

	// 2. Watch exits without finding a socket -> herdrSessionWait returns 409 quickly instead of timing out.
	h.srv.herdrSocks.set(sessID, "")
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	wh2 := h.srv.herdrSocks.registerWatch(sessID, cancel2)
	go func() {
		time.Sleep(30 * time.Millisecond)
		h.srv.herdrSocks.clearWatch(sessID, wh2)
	}()
	req2 := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sessID+"/agents", nil)
	req2.SetPathValue("id", sessID)
	req2 = req2.WithContext(context.WithValue(ctx2, userKey, u))
	rec2 := httptest.NewRecorder()
	start := time.Now()
	gotSess2, gotSock2 := h.srv.herdrSessionWait(rec2, req2, 3*time.Second)
	elapsed := time.Since(start)
	if gotSess2 != nil || gotSock2 != "" || rec2.Code != http.StatusConflict {
		t.Fatalf("herdrSessionWait done: got sess=%v sock=%q status=%d body=%s", gotSess2, gotSock2, rec2.Code, rec2.Body.String())
	}
	if elapsed > time.Second {
		t.Fatalf("herdrSessionWait should return immediately when watch exits, took %v", elapsed)
	}
}

func TestAgentTmuxCmdInSession(t *testing.T) {
	// Default mode uses new-session + kill-session.
	defCmd := agentTmuxCmdWithSocket("claude-abc", "/tmp", "claude", "", agentStart{}, "")
	if !strings.Contains(defCmd, "tcmd new-session") || !strings.Contains(defCmd, "tcmd kill-session") {
		t.Fatalf("default mode must use new-session/kill-session: %s", defCmd)
	}

	// inSession mode uses new-window targeting the existing session + kill-window on dead.
	inSessCmd := agentTmuxCmdWithSocket("claude-abc", "/tmp", "claude", "", agentStart{
		inSession:         true,
		targetTmuxSession: "$7",
	}, "")
	if !strings.Contains(inSessCmd, "tcmd new-window") || strings.Contains(inSessCmd, "tcmd new-session") {
		t.Fatalf("inSession mode must use new-window instead of new-session: %s", inSessCmd)
	}
	if !strings.Contains(inSessCmd, "tcmd kill-window") || strings.Contains(inSessCmd, "tcmd kill-session") {
		t.Fatalf("inSession mode must kill-window instead of kill-session on early exit: %s", inSessCmd)
	}

	// Execute the generated POSIX shell command against a stub tmux binary to
	// verify window/session/pane output parsing end-to-end.
	binDir := t.TempDir()
	fakeTmux := filepath.Join(binDir, "tmux")
	script := `#!/bin/sh
[ "$1" = -u ] && shift
case "$1" in -S|-L) shift 2 ;; esac
case "$1" in
  new-window)
    echo '@9 $7 %12 4321'
    exit 0
    ;;
  list-panes)
    case "$*" in
      *pane_dead*) echo 0 ;;
      *pane_current_command*) echo claude ;;
    esac
    exit 0
    ;;
  set-option)
    exit 0
    ;;
esac
exit 0
`
	if err := os.WriteFile(fakeTmux, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake tmux: %v", err)
	}
	fakeShell := filepath.Join(binDir, "fakeshell")
	if err := os.WriteFile(fakeShell, []byte("#!/bin/sh\n[ \"$1\" = -lc ] && exec /bin/sh -c \"$2\"\nexec /bin/sh \"$@\"\n"), 0o755); err != nil {
		t.Fatalf("write fake shell: %v", err)
	}
	cmd := exec.Command("/bin/sh", "-c", inSessCmd)
	cmd.Env = []string{"PATH=" + binDir + ":/usr/bin:/bin", "HOME=" + binDir, "SHELL=" + fakeShell}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("inSession script failed: %v\n%s", err, string(out))
	}
	outStr := string(out)
	if got := tmuxMadeSessionID(outStr); got != "$7" {
		t.Fatalf("tmuxMadeSessionID = %q, want $7 (out=%q)", got, outStr)
	}
	if !strings.Contains(outStr, "pane %12 4321") || !strings.HasSuffix(strings.TrimSpace(outStr), "started") {
		t.Fatalf("unexpected inSession output: %q", outStr)
	}
}

func TestHerdrSpawnPathInjectedAndCached(t *testing.T) {
	t.Run("injected_and_cached", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		const wantPath = "/home/user/.nvm/versions/node/v24.21.0/bin:/usr/bin"
		var pathCalls atomic.Int32
		sessID := herdrExecEnv(t, h, adm, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
			if cmd == herdrSpawnPathCommand {
				pathCalls.Add(1)
				return sshExecReply(herdrSpawnPathMarker+wantPath+"\n", 0)
			}
			if strings.Contains(cmd, "herdr agent start") {
				return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
			}
			return nil
		})

		r1 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  "/tmp",
			"kind": "opencode",
			"key":  "herdr-path-1111",
		})
		mustStatus(t, r1, http.StatusOK, "first herdr opencode launch")

		r2 := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  "/tmp",
			"kind": "opencode",
			"key":  "herdr-path-2222",
		})
		mustStatus(t, r2, http.StatusOK, "second herdr opencode launch")

		if got := pathCalls.Load(); got != 1 {
			t.Fatalf("herdrSpawnPathCommand exec count = %d, want 1 (cached across launches)", got)
		}

		var creates []map[string]any
		for _, ev := range hd.typed() {
			if ev["method"] == "workspace.create" {
				creates = append(creates, ev)
			}
		}
		if len(creates) != 2 {
			t.Fatalf("workspace.create count = %d, want 2", len(creates))
		}
		for i, c := range creates {
			envMap, _ := c["env"].(map[string]any)
			if envMap == nil || envMap["PATH"] != wantPath {
				t.Fatalf("workspace.create[%d] env = %+v, want PATH=%q", i, c["env"], wantPath)
			}
		}
	})

	t.Run("unhandled_exec_gracefully_omits_path", func(t *testing.T) {
		h := newHarness(t)
		adm := h.admin()
		hd := newFakeHerdr(t)
		sessID := herdrExecEnv(t, h, adm, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "herdr agent start") {
				return sshExecReply(`{"result":{"ok":true}}`+"\n", 0)
			}
			return nil
		})

		r := adm.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir":  "/tmp",
			"kind": "opencode",
			"key":  "herdr-path-3333",
		})
		mustStatus(t, r, http.StatusOK, "herdr launch when spawn path exec is unhandled")

		var creates []map[string]any
		for _, ev := range hd.typed() {
			if ev["method"] == "workspace.create" {
				creates = append(creates, ev)
			}
		}
		if len(creates) != 1 {
			t.Fatalf("workspace.create count = %d, want 1", len(creates))
		}
		if envMap, ok := creates[0]["env"].(map[string]any); ok {
			if _, hasPath := envMap["PATH"]; hasPath {
				t.Fatalf("expected no PATH in workspace.create env when exec unhandled, got %+v", envMap)
			}
		}
	})
}
