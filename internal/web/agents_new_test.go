package web

import (
	"context"
	"encoding/json"
	"net/http"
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

func TestStartAgentRetriesNotAnAvailableShell(t *testing.T) {
	origMax, origStep := agentShellWaitMax, agentShellRetryStep
	agentShellWaitMax = 2 * time.Second
	agentShellRetryStep = 20 * time.Millisecond
	t.Cleanup(func() {
		agentShellWaitMax = origMax
		agentShellRetryStep = origStep
	})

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
