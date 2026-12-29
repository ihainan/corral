package web

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestExtractRestartKeptFlags(t *testing.T) {
	claudeArgv := []string{
		"claude",
		"--dangerously-skip-permissions",
		"--permission-mode", "auto",
		"--model", "claude-opus-5-5",
		"--effort=high",
		"--settings", `{"hooks":{}}`,
		"--resume", "11111111-2222-4333-8444-555555555501",
		"--fork-session",
		"-p", "one-shot prompt",
		"--continue",
	}
	got := extractRestartKeptFlags("claude", claudeArgv)
	want := []string{
		"--dangerously-skip-permissions",
		"--permission-mode", "auto",
		"--model", "claude-opus-5-5",
		"--effort", "high",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("claude kept flags = %v, want %v", got, want)
	}

	codexArgv := []string{
		"codex", "resume", "11111111-2222-4333-8444-555555555501",
		"--full-auto",
		"-a", "on-request",
		"--sandbox", "workspace-write",
		"-m", "gpt-6.3-astra",
	}
	gotCodex := extractRestartKeptFlags("codex", codexArgv)
	wantCodex := []string{
		"--full-auto",
		"--ask-for-approval", "on-request",
		"--sandbox", "workspace-write",
		"--model", "gpt-6.3-astra",
	}
	if strings.Join(gotCodex, "|") != strings.Join(wantCodex, "|") {
		t.Fatalf("codex kept flags = %v, want %v", gotCodex, wantCodex)
	}

	agyArgv := []string{
		"agy",
		"--conversation=7741b9ca-3d5d-448a-8418-1a8464f064bf",
		"--mode", "auto",
		"--effort", "high",
		"--sandbox",
		"-i", "initial prompt",
	}
	gotAgy := extractRestartKeptFlags("agy", agyArgv)
	wantAgy := []string{"--mode", "auto", "--effort", "high", "--sandbox"}
	if strings.Join(gotAgy, "|") != strings.Join(wantAgy, "|") {
		t.Fatalf("agy kept flags = %v, want %v", gotAgy, wantAgy)
	}
}

func TestRestartHerdrAgentInPlaceAndExitSuppression(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv := h.sshServer(t.TempDir())

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))

	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session")
	sessID := r.json()["id"].(string)

	me := admin.do("GET", "/api/me", nil)
	ownerID := int64(me.json()["id"].(float64))
	sess, err := h.srv.resolveWorkSession(ownerID, sessID)
	if err != nil {
		t.Fatal(err)
	}
	sess.Persistence = store.PersistHerdr

	const sid = "7741b9ca-3d5d-448a-8418-1a8464f064bf"
	const sock = "/tmp/herdr-unit.sock"
	h.srv.herdrSocks.set(sessID, sock)
	h.srv.herdrSocks.setExitScope(sessID, ownerID, hostID, "srv-1", "default")

	// Seed a stale convo PID binding to verify restart clears bind.PID while keeping sid.
	st := h.srv.convos.get(sessID + "\x00w1:p1")
	st.mu.Lock()
	st.agent = "agy"
	st.sid = sid
	st.bind = &convoBind{PID: 9999, Start: 12345}
	st.mu.Unlock()
	st.done()

	var mu sync.Mutex
	var sentKeys [][]string
	var startedKind string
	var startedHow agentStart
	procCalls := 0

	h.srv.restartOps = &restartTestOps{
		graceTimeout: 300 * time.Millisecond,
		pollInterval: 20 * time.Millisecond,
		herdrSnapshot: func(_ context.Context, _ *term.Session, _ string) (*herdr.Snapshot, error) {
			return &herdr.Snapshot{
				Workspaces: []herdr.Workspace{{ID: "w1", Label: "AI"}},
				Panes: []herdr.Pane{{
					ID:            "w1:p1",
					WorkspaceID:   "w1",
					Agent:         "agy",
					Cwd:           "/home/alice/AI",
					ForegroundCwd: "/home/alice/AI",
					Label:         "ag-main",
				}},
				Agents: []herdr.Pane{{
					ID:            "w1:p1",
					WorkspaceID:   "w1",
					Agent:         "agy",
					AgentStatus:   herdr.StatusIdle,
					Cwd:           "/home/alice/AI",
					ForegroundCwd: "/home/alice/AI",
					Label:         "ag-main",
				}},
			}, nil
		},
		herdrProcInfo: func(_ context.Context, _ *term.Session, _, pane string) (*herdr.PaneProcessInfoResult, error) {
			mu.Lock()
			procCalls++
			call := procCalls
			mu.Unlock()
			if call == 1 {
				return &herdr.PaneProcessInfoResult{
					PaneID:                   pane,
					ShellPID:                 100,
					ForegroundProcessGroupID: 200,
					ForegroundProcesses: []herdr.ProcessEntry{{
						PID:  200,
						Name: "agy",
						Argv: []string{"agy", "--conversation=" + sid, "--mode", "auto", "--effort", "high"},
						Cwd:  "/home/alice/AI",
					}},
				}, nil
			}
			// Simulate graceful exit back to shell on poll after esc + ctrl+c.
			return &herdr.PaneProcessInfoResult{
				PaneID:                   pane,
				ShellPID:                 100,
				ForegroundProcessGroupID: 100,
			}, nil
		},
		sendStopKeys: func(_ context.Context, _ *term.Session, _, _ string, keys []string) error {
			mu.Lock()
			sentKeys = append(sentKeys, append([]string(nil), keys...))
			mu.Unlock()
			// Simulate herdr firing an exit event while stopping the old process:
			// intentional-restart suppression must prevent recording a spurious exited row.
			code := 130
			h.srv.herdrSocks.recordExitEvent(h.srv, sessID, "w1:p1", "term-1", &code, "SIGINT", "signal")
			_, _, persisted := h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
				OwnerID:      ownerID,
				HostID:       hostID,
				ServerKey:    "srv-1",
				PaneID:       "w1:p1",
				InstanceID:   "inst-spurious-1",
				Agent:        "agy",
				ExitAbnormal: true,
			})
			if persisted {
				t.Errorf("spurious exited agent persisted during intentional restart")
			}
			return nil
		},
		herdrStartAgent: func(_ context.Context, _ *term.Session, _, _, _, kind string, how agentStart) (bool, bool, string) {
			mu.Lock()
			startedKind = kind
			startedHow = how
			mu.Unlock()
			return false, false, ""
		},
	}

	res := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{"pane": "w1:p1"})
	mustStatus(t, res, 200, "herdr in-place restart")
	body := res.json()
	if body["ok"] != true || body["pane"] != "w1:p1" || body["kind"] != "agy" || body["session"] != sid {
		t.Fatalf("unexpected restart response: %v", body)
	}
	if startedKind != "agy" || startedHow.resume != sid {
		t.Fatalf("startAgent called with kind=%q resume=%q, want agy/%s", startedKind, startedHow.resume, sid)
	}
	if strings.Join(startedHow.extraFlags, " ") != "--mode auto --effort high" {
		t.Fatalf("preserved flags = %v, want [--mode auto --effort high]", startedHow.extraFlags)
	}
	if len(sentKeys) < 3 || sentKeys[0][0] != "esc" || sentKeys[1][0] != "ctrl+c" || sentKeys[2][0] != "ctrl+c" {
		t.Fatalf("expected esc + ctrl+c + ctrl+c stop sequence, got %v", sentKeys)
	}

	// Verify old PID binding was cleared while sid stayed intact.
	stCheck := h.srv.convos.peek(sessID + "\x00w1:p1")
	stCheck.mu.Lock()
	gotBind := stCheck.bind
	gotSID := stCheck.sid
	stCheck.mu.Unlock()
	if gotBind != nil || gotSID != sid {
		t.Fatalf("convo state after restart: bind=%v sid=%q, want nil/%s", gotBind, gotSID, sid)
	}

	// Verify 409 no_agent_session when agent has no resumable session yet.
	h.srv.restartOps.herdrProcInfo = func(_ context.Context, _ *term.Session, _, pane string) (*herdr.PaneProcessInfoResult, error) {
		return &herdr.PaneProcessInfoResult{PaneID: pane, ShellPID: 100, ForegroundProcessGroupID: 200}, nil
	}
	stCheck.mu.Lock()
	stCheck.sid = ""
	stCheck.mu.Unlock()
	resNoSess := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{"pane": "w1:p1"})
	if resNoSess.Status != http.StatusConflict || resNoSess.code() != "no_agent_session" {
		t.Fatalf("expected 409 no_agent_session, got %d %s", resNoSess.Status, resNoSess.Body)
	}

	// Verify 422 unsupported_agent for pi / terminal.
	for _, badKind := range []string{"pi", "terminal", "gemini"} {
		resBad := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{"pane": "w1:p1", "kind": badKind})
		if resBad.Status != http.StatusUnprocessableEntity || resBad.code() != "unsupported_agent" {
			t.Fatalf("kind %q: expected 422 unsupported_agent, got %d %s", badKind, resBad.Status, resBad.Body)
		}
	}
}

func TestRestartTmuxAgentInPlace(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv := h.sshServer(t.TempDir())

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))

	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session")
	sessID := r.json()["id"].(string)

	me := admin.do("GET", "/api/me", nil)
	ownerID := int64(me.json()["id"].(float64))
	sess, err := h.srv.resolveWorkSession(ownerID, sessID)
	if err != nil {
		t.Fatal(err)
	}
	sess.Persistence = store.PersistTmux
	sess.SetTmuxSession("work")
	sess.SetTmuxSessionID("$3")

	const sid = "11111111-2222-4333-8444-555555555509"
	var gotCmd string
	h.srv.restartOps = &restartTestOps{
		tmuxRestartPane: func(_ context.Context, _ *term.Session, cmd string) ([]byte, error) {
			gotCmd = cmd
			return []byte("restarted_shell\n"), nil
		},
	}

	res := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{
		"pane":    "%7",
		"kind":    "claude",
		"session": sid,
	})
	mustStatus(t, res, 200, "tmux in-place restart")
	body := res.json()
	if body["ok"] != true || body["pane"] != "%7" || body["kind"] != "claude" || body["session"] != sid {
		t.Fatalf("unexpected tmux restart response: %v", body)
	}
	if !strings.Contains(gotCmd, "--resume") || !strings.Contains(gotCmd, sid) || !strings.Contains(gotCmd, "%7") || !strings.Contains(gotCmd, "respawn-pane -k") {
		t.Fatalf("tmuxRestartPaneCommand missing expected resume/respawn logic: %s", gotCmd)
	}
}

func TestConvoTitleCommandSupportsAITitleAndCustomTitle(t *testing.T) {
	const sid = "11111111-2222-4333-8444-555555555501"
	aiOnly := `{"type":"ai-title","aiTitle":"Auto Generated Topic","sessionId":"` + sid + `"}` + "\n"
	if l := customTitleLine([]byte(aiOnly), sid); !strings.Contains(string(l), `"Auto Generated Topic"`) {
		t.Fatalf("customTitleLine(ai-title only) = %q", l)
	}
	both := aiOnly + `{"type":"custom-title","customTitle":"User Named Topic","sessionId":"` + sid + `"}` + "\n" +
		`{"type":"ai-title","aiTitle":"Later AI Topic","sessionId":"` + sid + `"}` + "\n"
	if l := customTitleLine([]byte(both), sid); !strings.Contains(string(l), `"User Named Topic"`) {
		t.Fatalf("customTitleLine(custom + ai) = %q, want custom-title to win", l)
	}
	// Run the actual shell pipeline from convoTitleCommand on a local temp file.
	if _, err := exec.LookPath("sh"); err == nil {
		tmp := filepath.Join(t.TempDir(), "session.jsonl")
		content := strings.Join([]string{
			`{"type":"user","uuid":"u1","sessionId":"` + sid + `","message":{"role":"user","content":"hello"}}`,
			`{"type":"ai-title","aiTitle":"First AI Title","sessionId":"` + sid + `"}`,
			`{"type":"ai-title","aiTitle":"Second AI Title","sessionId":"` + sid + `"}`,
		}, "\n") + "\n"
		if err := os.WriteFile(tmp, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := convoTitleCommand(tmp, sid, int64(len(content)))
		out, err := exec.Command("sh", "-c", cmd).Output()
		if err != nil {
			t.Fatalf("convoTitleCommand failed: %v", err)
		}
		l := customTitleLine(out, sid)
		if !strings.Contains(string(l), `"Second AI Title"`) {
			t.Fatalf("convoTitleCommand ai-title output = %q -> %q", out, l)
		}
		c := convo.NewClaude()
		c.EarlierTitle(l)
		if c.Title() != "Second AI Title" {
			t.Fatalf("Claude.EarlierTitle(ai-title) = %q", c.Title())
		}
	}
}

func TestAgyTitlesScriptUserRequestAfterLargeContextSummaryAndArgvPriority(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	tmpBase := t.TempDir()
	const sid = "6490c7d4-0626-4ed8-a158-da789586d5b1"
	logsDir := filepath.Join(tmpBase, "brain", sid, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0755); err != nil {
		t.Fatal(err)
	}
	// Write a >20KB <CONTEXT_SUMMARY> followed by <USER_REQUEST> inside the same USER_INPUT row.
	bigSummary := strings.Repeat("Compacted history details line. ", 700) // ~22KB
	row := map[string]any{
		"step_index": 1,
		"type":       "USER_INPUT",
		"content":    "<CONTEXT_SUMMARY>\n" + bigSummary + "\n</CONTEXT_SUMMARY>\n<USER_REQUEST>\n修复大模型路由 502 问题\n</USER_REQUEST>",
	}
	b, _ := json.Marshal(row)
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), append(b, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	// Also test observedTitlesScript reading conversation_metadata.json & transcript head.
	pyTest := `
import json, os, sys
os.environ['ANTIGRAVITY_CLI_HOME'] = sys.argv[1]
sys.argv = ['script', json.dumps([sys.argv[2]]), json.dumps([])]
` + observedTitlesScript
	out, err := exec.Command("python3", "-I", "-c", pyTest, tmpBase, sid).CombinedOutput()
	if err != nil {
		t.Fatalf("observedTitlesScript failed: %v\n%s", err, out)
	}
	parsed := parseObservedTitlesBatch(out)
	if got := parsed[sid]; got != "修复大模型路由 502 问题" {
		t.Fatalf("observedTitlesScript extracted %q, want %q (raw=%s)", got, "修复大模型路由 502 问题", out)
	}

	// Verify conversation_metadata.json is picked when present.
	cacheDir := filepath.Join(tmpBase, "cache")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
	metaJSON := `{"` + sid + `":{"title":"Metadata Summary Title","updated_at":9999999999}}`
	if err := os.WriteFile(filepath.Join(cacheDir, "conversation_metadata.json"), []byte(metaJSON), 0600); err != nil {
		t.Fatal(err)
	}
	out2, err := exec.Command("python3", "-I", "-c", pyTest, tmpBase, sid).CombinedOutput()
	if err != nil {
		t.Fatalf("observedTitlesScript metadata failed: %v\n%s", err, out2)
	}
	parsed2 := parseObservedTitlesBatch(out2)
	if got := parsed2[sid]; got != "Metadata Summary Title" {
		t.Fatalf("observedTitlesScript metadata extracted %q, want %q", got, "Metadata Summary Title")
	}

	// Verify conv_from_argv in agyTitlesScript parses --conversation=<uuid> and --conversation <uuid>.
	if !strings.Contains(agyTitlesScript, "conv_from_argv") || !strings.Contains(agyTitlesScript, "256 * 1024") {
		t.Fatalf("agyTitlesScript missing expected conv_from_argv or 256KiB head window")
	}
}

func TestHostObserverTitleParityAndColdStartEnrichment(t *testing.T) {
	h := newHarness(t)
	o := &hostObserver{
		mgr: h.srv.observer,
		key: hostObserverKey{ownerID: 1, hostID: 1},
	}
	now := time.Now()
	tr := newTmuxSessionTracker()

	const agySID = "7741b9ca-3d5d-448a-8418-1a8464f064bf"
	const codexSID = "11111111-2222-4333-8444-555555555501"
	panes := []tmuxPaneRecord{
		{WindowID: "@1", WindowName: "w1", WindowIndex: 0, PaneID: "%1", PaneIndex: 0, PaneTitle: "Antigravity CLI · Fix OAuth Redirect", CurrentPath: "/home/u/AI", ServerPID: "10", SessionID: "$1", SessionName: "main"},
		{WindowID: "@1", WindowName: "w1", WindowIndex: 0, PaneID: "%2", PaneIndex: 1, PaneTitle: "agy", CurrentPath: "/home/u/AI", ServerPID: "10", SessionID: "$1", SessionName: "main"},
		{WindowID: "@1", WindowName: "w1", WindowIndex: 0, PaneID: "%3", PaneIndex: 2, PaneTitle: "✳ Claude Code", CurrentPath: "/home/u/AI", ServerPID: "10", SessionID: "$1", SessionName: "main"},
		{WindowID: "@1", WindowName: "w1", WindowIndex: 0, PaneID: "%4", PaneIndex: 3, PaneTitle: "OC | Greeting", CurrentPath: "/home/u/AI", ServerPID: "10", SessionID: "$1", SessionName: "main"},
		{WindowID: "@1", WindowName: "w1", WindowIndex: 0, PaneID: "%5", PaneIndex: 4, PaneTitle: "AI", CurrentPath: "/home/u/AI", ServerPID: "10", SessionID: "$1", SessionName: "main"},
	}
	matched := map[string]*convoProc{
		tmuxPaneMatchKey("10", "%1"): {agent: "agy", sid: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee1", cwd: "/home/u/AI"},
		tmuxPaneMatchKey("10", "%2"): {agent: "agy", sid: agySID, cwd: "/home/u/AI"},
		tmuxPaneMatchKey("10", "%3"): {agent: "claude", sid: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee3", cwd: "/home/u/AI"},
		tmuxPaneMatchKey("10", "%4"): {agent: "opencode", sid: "ses_abc", cwd: "/home/u/AI"},
		tmuxPaneMatchKey("10", "%5"): {agent: "codex", sid: codexSID, cwd: "/home/u/AI"},
	}

	sum := o.buildObservedTmuxSummary(tr, "main", "$1", "10", "/tmp/tmux-1000/default", "devbox", panes, matched, convoLocated{}, now)
	agents := sum.Workspaces[0].Agents
	if len(agents) != 5 {
		t.Fatalf("got %d agents, want 5", len(agents))
	}
	// %1: Antigravity CLI · Fix OAuth Redirect -> ThreadTitle="Fix OAuth Redirect", BareTitle=false
	if agents[0].ThreadTitle != "Fix OAuth Redirect" || agents[0].BareTitle {
		t.Fatalf("pane %%1 = %+v, want ThreadTitle='Fix OAuth Redirect' BareTitle=false", agents[0])
	}
	// %2: bare agy -> BareTitle=true
	if !agents[1].BareTitle || agents[1].ThreadTitle != "" {
		t.Fatalf("pane %%2 = %+v, want BareTitle=true", agents[1])
	}
	// %3: ✳ Claude Code -> BareTitle=true, must NOT poison metaCache
	if !agents[2].BareTitle {
		t.Fatalf("pane %%3 (✳ Claude Code) should be BareTitle=true: %+v", agents[2])
	}
	// %4: OC | Greeting -> BareTitle=true, must NOT poison metaCache
	if !agents[3].BareTitle {
		t.Fatalf("pane %%4 (OC | Greeting) should be BareTitle=true: %+v", agents[3])
	}
	// %5: bare codex -> BareTitle=true
	if !agents[4].BareTitle {
		t.Fatalf("pane %%5 (codex AI) should be BareTitle=true: %+v", agents[4])
	}

	// applyHostMetaCache must not cache bare titles.
	for i := range agents {
		o.applyHostMetaCache(&agents[i], now)
	}
	if title, _, ok := o.metaCache.get("claude\x00aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee3", now); ok && title != "" {
		t.Fatalf("bare Claude Code title poisoned metaCache: %q", title)
	}
	if title, _, ok := o.metaCache.get("opencode\x00ses_abc", now); ok && title != "" {
		t.Fatalf("OC | Greeting poisoned metaCache: %q", title)
	}

	// Cold-start enrichment populates bare agy + codex panes via obsTitlesFn.
	probeCalls := 0
	h.srv.observer.obsTitlesFn = func(_ context.Context, _ *ssh.Client, agySIDs, codexSIDs []string) (map[string]string, map[string]string, error) {
		probeCalls++
		return map[string]string{agySID: "冷启动 AGY 真实标题"}, map[string]string{codexSID: "冷启动 Codex 真实标题"}, nil
	}
	o.enrichObservedTitles(context.Background(), nil, [][]herdrWorkspace{sum.Workspaces}, now)
	if probeCalls != 1 {
		t.Fatalf("probeCalls = %d, want 1", probeCalls)
	}
	if sum.Workspaces[0].Agents[1].ThreadTitle != "冷启动 AGY 真实标题" {
		t.Fatalf("agy cold-start ThreadTitle = %q", sum.Workspaces[0].Agents[1].ThreadTitle)
	}
	if sum.Workspaces[0].Agents[4].ThreadTitle != "冷启动 Codex 真实标题" {
		t.Fatalf("codex cold-start ThreadTitle = %q", sum.Workspaces[0].Agents[4].ThreadTitle)
	}
}

func TestSeekTailForLargeLogAgyCodexPi(t *testing.T) {
	c := sftpOf(t)
	dir := t.TempDir()
	padSize := int64(convoTail) + 1024

	// 1. AGY: <CONTEXT_SUMMARY> >20KB before first <USER_REQUEST>, read via 256KiB head window.
	agyPath := filepath.Join(dir, "agy.jsonl")
	bigCS := strings.Repeat("Compacted summary line. ", 900) // ~21KB (beyond old 16KB window!)
	agyHeadRow, _ := json.Marshal(map[string]any{
		"step_index": 1,
		"source":     "USER_EXPLICIT",
		"type":       "USER_INPUT",
		"status":     "DONE",
		"created_at": "2026-12-29T00:00:00Z",
		"content":    "<CONTEXT_SUMMARY>\n" + bigCS + "\n</CONTEXT_SUMMARY>\n<USER_REQUEST>\nAGY 256K 头部标题\n</USER_REQUEST>",
	})
	agyBuf := append(agyHeadRow, '\n')
	if int64(len(agyBuf)) < padSize {
		agyBuf = append(agyBuf, []byte(strings.Repeat(" ", int(padSize-int64(len(agyBuf)))))...)
	}
	if err := os.WriteFile(agyPath, agyBuf, 0600); err != nil {
		t.Fatal(err)
	}
	agySt := &convoState{agent: "agy", log: agyPath, parser: convo.NewAgy()}
	agySt.seekTailForLargeLog(nil, c, nil, int64(len(agyBuf)))
	if agySt.parser.Title() != "AGY 256K 头部标题" {
		t.Fatalf("agy seekTailForLargeLog title = %q, want %q", agySt.parser.Title(), "AGY 256K 头部标题")
	}

	// 2. Codex: >4MiB log sets title from head (skipping terse follow-up "做吧").
	codexPath := filepath.Join(dir, "codex.jsonl")
	codexHead := `{"timestamp":"2026-12-29T00:00:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"做吧"}]}}}` + "\n" +
		`{"timestamp":"2026-12-29T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"Codex 头部大日志标题"}]}}}` + "\n"
	codexBuf := []byte(codexHead)
	if int64(len(codexBuf)) < padSize {
		codexBuf = append(codexBuf, []byte(strings.Repeat(" ", int(padSize-int64(len(codexBuf)))))...)
	}
	if err := os.WriteFile(codexPath, codexBuf, 0600); err != nil {
		t.Fatal(err)
	}
	cxSt := &convoState{agent: "codex", log: codexPath, parser: convo.NewCodex()}
	cxSt.seekTailForLargeLog(nil, c, nil, int64(len(codexBuf)))
	if cxSt.parser.Title() != "Codex 头部大日志标题" {
		t.Fatalf("codex seekTailForLargeLog title = %q, want %q", cxSt.parser.Title(), "Codex 头部大日志标题")
	}

	// 3. Pi: >4MiB log sets title from head AND survives subsequent tail Feed().
	piPath := filepath.Join(dir, "pi.jsonl")
	piHead := `{"type":"session","id":"s1"}` + "\n" +
		`{"type":"message","id":"u1","parentId":null,"message":{"role":"user","content":"Pi 头部大日志标题"}}` + "\n"
	piBuf := []byte(piHead)
	if int64(len(piBuf)) < padSize {
		piBuf = append(piBuf, []byte(strings.Repeat(" ", int(padSize-int64(len(piBuf)))))...)
	}
	if err := os.WriteFile(piPath, piBuf, 0600); err != nil {
		t.Fatal(err)
	}
	piSt := &convoState{agent: "pi", log: piPath, parser: convo.NewPi()}
	piSt.seekTailForLargeLog(nil, c, nil, int64(len(piBuf)))
	piSt.parser.Feed([]byte(`{"type":"message","id":"u99","parentId":"u98","message":{"role":"user","content":"做吧"}}` + "\n"))
	if piSt.parser.Title() != "Pi 头部大日志标题" {
		t.Fatalf("pi seekTailForLargeLog title after tail Feed = %q, want %q", piSt.parser.Title(), "Pi 头部大日志标题")
	}
}
