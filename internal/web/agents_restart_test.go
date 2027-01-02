package web

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/devinhook"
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
		"-s", "read-only",
		"-c", "sandbox_mode=read-only",
		"-c", "sandbox_mode=workspace-write",
		"-c", "sandbox_mode=read-only",
		"-c", `model_reasoning_effort="high"`,
		"-m", "gpt-6.3-astra",
	}
	gotCodex := extractRestartKeptFlags("codex", codexArgv)
	wantCodex := []string{
		"--full-auto",
		"--ask-for-approval", "on-request",
		"--sandbox", "read-only",
		"-c", "sandbox_mode=read-only",
		"-c", "sandbox_mode=workspace-write",
		"-c", "sandbox_mode=read-only",
		"-c", `model_reasoning_effort="high"`,
		"--model", "gpt-6.3-astra",
	}
	if strings.Join(gotCodex, "|") != strings.Join(wantCodex, "|") {
		t.Fatalf("codex kept flags = %v, want %v", gotCodex, wantCodex)
	}

	// OpenCode must still strip -s / --session and -c / --continue.
	ocArgv := []string{"opencode", "-s", "ses_123", "-c", "--model", "claude-opus-5-5"}
	gotOC := extractRestartKeptFlags("opencode", ocArgv)
	if strings.Join(gotOC, "|") != "--model|claude-opus-5-5" {
		t.Fatalf("opencode kept flags = %v, want [--model claude-opus-5-5]", gotOC)
	}

	// P1-3: Strict executable-only agent detection (never misclassify file args,
	// wrapper scripts like codex-review, stdin/eval scripts, or preload flags).
	for _, tc := range []struct {
		name string
		argv []string
		want string
	}{
		{"vim", []string{"vim", "CLAUDE.md"}, ""},
		{"less", []string{"less", "codex.json"}, ""},
		{"cat", []string{"cat", "devin.log"}, ""},
		{"codex-review", []string{"codex-review", "-e", "high"}, ""},
		{"python3", []string{"python3", "-", "codex"}, ""},
		{"node", []string{"node", "-r", "./claude", "app.js"}, ""},
		{"node", []string{"node", "-e", "console.log(1)", "claude"}, ""},
		{"node", []string{"node", "/usr/local/bin/claude", "--resume", "abc"}, "claude"},
		{"env", []string{"env", "FOO=bar", "node", "/opt/bin/codex", "resume"}, "codex"},
		{"codex-x86_64-unknown-linux-gnu", []string{"codex-x86_64-unknown-linux-gnu", "resume"}, "codex"},
		{"claude", []string{"claude", "--model", "opus"}, "claude"},
		{"agy", []string{"agy", "--conversation", "abc"}, "agy"},
	} {
		if got := inferRestartKindFromProc(tc.name, tc.argv); got != tc.want {
			t.Errorf("inferRestartKindFromProc(%q, %v) = %q, want %q", tc.name, tc.argv, got, tc.want)
		}
	}

	// parseHerdrPaneProcFallback must fail closed (nil) on empty or invalid output.
	if parseHerdrPaneProcFallback("w1:p1", nil) != nil || parseHerdrPaneProcFallback("w1:p1", []byte("not-json")) != nil {
		t.Fatalf("parseHerdrPaneProcFallback must return nil on empty/malformed output")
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
	sess.SetPersistence(store.PersistHerdr)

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
			// intentional-restart suppression must prevent recording a spurious exited row
			// for the old PID (200), while NEVER suppressing a crash of a new PID (350)
			// or a different mux server ("srv-other").
			code := 130
			h.srv.herdrSocks.recordExitEvent(h.srv, sessID, "w1:p1", "term-1", &code, "SIGINT", "signal")
			_, _, persistedOld := h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
				OwnerID:      ownerID,
				HostID:       hostID,
				ServerKey:    "srv-1",
				PaneID:       "w1:p1",
				ProcPID:      200,
				InstanceID:   "inst-spurious-1",
				Agent:        "agy",
				ExitAbnormal: true,
			})
			if persistedOld {
				t.Errorf("spurious exited agent for oldPID=200 persisted during intentional restart")
			}
			// Different mux server on same host must NOT be suppressed (no wildcard "*").
			if h.srv.isIntentionalRestart(ownerID, hostID, "srv-other", "w1:p1", 200) {
				t.Errorf("different mux server was wrongly suppressed by wildcard")
			}
			// Newly launched agent with different PID must NOT be suppressed.
			if h.srv.isIntentionalRestart(ownerID, hostID, "srv-1", "w1:p1", 350) {
				t.Errorf("new agent PID=350 was wrongly suppressed")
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
		return &herdr.PaneProcessInfoResult{
			PaneID:                   pane,
			ShellPID:                 100,
			ForegroundProcessGroupID: 200,
			ForegroundProcesses:      []herdr.ProcessEntry{{PID: 200, Name: "agy", Argv: []string{"agy"}}},
		}, nil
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
	sess.SetPersistence(store.PersistTmux)
	sess.SetTmuxSession("work")
	sess.SetTmuxSessionID("$3")

	const sid = "11111111-2222-4333-8444-555555555509"
	var gotCmd string
	h.srv.restartOps = &restartTestOps{
		tmuxInspectPane: func(_ context.Context, _ *term.Session, _ string) (*tmuxRestartPaneInspect, error) {
			return &tmuxRestartPaneInspect{
				Found:              true,
				PanePID:            4200,
				PaneDead:           false,
				PanePath:           "/home/alice/AI",
				IsInteractiveShell: true,
				FgPGID:             4300,
				AgentPID:           4300,
				AgentKind:          "codex",
				FgNonShell:         true,
				Argv:               []string{"codex", "resume", sid, "--sandbox", "read-only", "--model", "gpt-6.3-astra"},
				Cwd:                "/home/alice/AI",
			}, nil
		},
		tmuxRestartPane: func(_ context.Context, _ *term.Session, cmd string) ([]byte, error) {
			gotCmd = cmd
			return []byte("restarted_shell\n"), nil
		},
	}

	res := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{
		"pane":    "%7",
		"kind":    "codex",
		"session": sid,
	})
	mustStatus(t, res, 200, "tmux in-place restart")
	body := res.json()
	if body["ok"] != true || body["pane"] != "%7" || body["kind"] != "codex" || body["session"] != sid {
		t.Fatalf("unexpected tmux restart response: %v", body)
	}
	if !strings.Contains(gotCmd, "resume") || !strings.Contains(gotCmd, sid) || !strings.Contains(gotCmd, "%7") || !strings.Contains(gotCmd, "respawn-pane -k") {
		t.Fatalf("tmuxRestartPaneCommand missing expected resume/respawn logic: %s", gotCmd)
	}
	// P1-4: Verify preserved flags (--sandbox read-only --model gpt-6.3-astra) were carried into tmux command!
	if !strings.Contains(gotCmd, "--sandbox") || !strings.Contains(gotCmd, "read-only") || !strings.Contains(gotCmd, "--model") || !strings.Contains(gotCmd, "gpt-6.3-astra") {
		t.Fatalf("tmuxRestartPaneCommand dropped preserved flags: %s", gotCmd)
	}
	// P1-2: Verify dash-safe kill syntax (never `kill -... --`).
	if strings.Contains(gotCmd, "kill -INT --") || strings.Contains(gotCmd, "kill -TERM --") || strings.Contains(gotCmd, "kill -KILL --") || strings.Contains(gotCmd, "kill -0 --") {
		t.Fatalf("tmuxRestartPaneCommand still uses dash-incompatible `kill ... --`: %s", gotCmd)
	}

	// P1-3: Tmux target identity mismatch checks (agent_changed & session_changed -> 409 Conflict).
	resAgentMismatch := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{
		"pane":    "%7",
		"kind":    "claude",
		"session": sid,
	})
	if resAgentMismatch.Status != http.StatusConflict || resAgentMismatch.code() != "agent_changed" {
		t.Fatalf("tmux agent mismatch: got %d %s, want 409 agent_changed", resAgentMismatch.Status, resAgentMismatch.Body)
	}
	resSessMismatch := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{
		"pane":    "%7",
		"kind":    "codex",
		"session": "22222222-3333-4444-8555-666666666609",
	})
	if resSessMismatch.Status != http.StatusConflict || resSessMismatch.code() != "session_changed" {
		t.Fatalf("tmux session mismatch: got %d %s, want 409 session_changed", resSessMismatch.Status, resSessMismatch.Body)
	}
	// Non-agent foreground command (e.g. vim) must return 409 agent_changed, never kill vim.
	h.srv.restartOps.tmuxInspectPane = func(_ context.Context, _ *term.Session, _ string) (*tmuxRestartPaneInspect, error) {
		return &tmuxRestartPaneInspect{
			Found:              true,
			PanePID:            4200,
			IsInteractiveShell: true,
			FgPGID:             4999,
			FgNonShell:         true,
			AgentKind:          "",
			Argv:               []string{"vim", "notes.txt"},
		}, nil
	}
	resVim := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{
		"pane":    "%7",
		"kind":    "codex",
		"session": sid,
	})
	if resVim.Status != http.StatusConflict || resVim.code() != "agent_changed" {
		t.Fatalf("tmux non-agent fg cmd: got %d %s, want 409 agent_changed", resVim.Status, resVim.Body)
	}
}

func TestRestartHerdrIdentityVerificationAndDevinHookEnv(t *testing.T) {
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
	sess.SetPersistence(store.PersistHerdr)
	h.srv.herdrSocks.set(sessID, "/tmp/herdr-id.sock")

	const liveSID = "7741b9ca-3d5d-448a-8418-1a8464f064bf"
	const otherSID = "11111111-2222-4333-8444-555555555501"
	killCalled := false
	h.srv.restartOps = &restartTestOps{
		graceTimeout: 100 * time.Millisecond,
		pollInterval: 20 * time.Millisecond,
		herdrSnapshot: func(_ context.Context, _ *term.Session, _ string) (*herdr.Snapshot, error) {
			return &herdr.Snapshot{
				Workspaces: []herdr.Workspace{{ID: "w1", Label: "AI"}},
				Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", Cwd: "/home/alice/AI"}},
				Agents: []herdr.Pane{{
					ID:           "w1:p1",
					WorkspaceID:  "w1",
					Agent:        "claude",
					Cwd:          "/home/alice/AI",
					AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: liveSID},
				}},
			}, nil
		},
		herdrProcInfo: func(_ context.Context, _ *term.Session, _, pane string) (*herdr.PaneProcessInfoResult, error) {
			return &herdr.PaneProcessInfoResult{
				PaneID:                   pane,
				ShellPID:                 100,
				ForegroundProcessGroupID: 200,
				ForegroundProcesses:      []herdr.ProcessEntry{{PID: 200, Name: "claude", Argv: []string{"claude", "--resume", liveSID}}},
			}, nil
		},
		herdrKillGroup: func(_ context.Context, _ *term.Session, _, _ int) error {
			killCalled = true
			return nil
		},
	}

	// P1-3a: Different agent kind while live -> 409 agent_changed (never stops/kills).
	r1 := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{"pane": "w1:p1", "kind": "codex", "session": liveSID})
	if r1.Status != http.StatusConflict || r1.code() != "agent_changed" {
		t.Fatalf("herdr agent mismatch: got %d %s, want 409 agent_changed", r1.Status, r1.Body)
	}
	// P1-3b: Different session ID while live -> 409 session_changed.
	r2 := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{"pane": "w1:p1", "kind": "claude", "session": otherSID})
	if r2.Status != http.StatusConflict || r2.code() != "session_changed" {
		t.Fatalf("herdr session mismatch: got %d %s, want 409 session_changed", r2.Status, r2.Body)
	}
	// P1-3c: Arbitrary non-agent foreground command (`vim CLAUDE.md`) even with stale
	// targetPane.Agent="claude" MUST return 409 agent_changed (never kill vim!).
	h.srv.restartOps.herdrSnapshot = func(_ context.Context, _ *term.Session, _ string) (*herdr.Snapshot, error) {
		return &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "AI"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", Cwd: "/home/alice/AI"}},
			Agents:     []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", Cwd: "/home/alice/AI"}},
		}, nil
	}
	h.srv.restartOps.herdrProcInfo = func(_ context.Context, _ *term.Session, _, pane string) (*herdr.PaneProcessInfoResult, error) {
		return &herdr.PaneProcessInfoResult{
			PaneID:                   pane,
			ShellPID:                 100,
			ForegroundProcessGroupID: 300,
			ForegroundProcesses:      []herdr.ProcessEntry{{PID: 300, Name: "vim", Argv: []string{"vim", "CLAUDE.md"}}},
		}, nil
	}
	r3 := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{"pane": "w1:p1", "kind": "claude", "session": liveSID})
	if r3.Status != http.StatusConflict || r3.code() != "agent_changed" || killCalled {
		t.Fatalf("herdr non-agent fg cmd (vim CLAUDE.md): got %d %s killCalled=%v, want 409 agent_changed", r3.Status, r3.Body, killCalled)
	}

	// P1-3e: Missing/nil procInfo fails closed with 502 herdr_unavailable.
	h.srv.restartOps.herdrProcInfo = func(_ context.Context, _ *term.Session, _, _ string) (*herdr.PaneProcessInfoResult, error) {
		return nil, context.DeadlineExceeded
	}
	rNilProc := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{"pane": "w1:p1", "kind": "claude", "session": liveSID})
	if rNilProc.Status != http.StatusBadGateway || rNilProc.code() != "herdr_unavailable" {
		t.Fatalf("herdr nil procInfo: got %d %s, want 502 herdr_unavailable", rNilProc.Status, rNilProc.Body)
	}

	// P1-3d: FG PGID changes mid-stop before killGroup -> abort 409 agent_changed without calling killGroup!
	calls := 0
	h.srv.restartOps.herdrSnapshot = func(_ context.Context, _ *term.Session, _ string) (*herdr.Snapshot, error) {
		return &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "AI"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", Cwd: "/home/alice/AI"}},
			Agents: []herdr.Pane{{
				ID:           "w1:p1",
				WorkspaceID:  "w1",
				Agent:        "claude",
				Cwd:          "/home/alice/AI",
				AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: liveSID},
			}},
		}, nil
	}
	h.srv.restartOps.herdrProcInfo = func(_ context.Context, _ *term.Session, _, pane string) (*herdr.PaneProcessInfoResult, error) {
		calls++
		pgid := 200
		if calls > 1 {
			pgid = 999 // new unrelated process group started during grace poll
		}
		return &herdr.PaneProcessInfoResult{
			PaneID:                   pane,
			ShellPID:                 100,
			ForegroundProcessGroupID: pgid,
			ForegroundProcesses:      []herdr.ProcessEntry{{PID: pgid, Name: "claude"}},
		}, nil
	}
	h.srv.restartOps.sendStopKeys = func(_ context.Context, _ *term.Session, _, _ string, _ []string) error { return nil }
	r4 := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{"pane": "w1:p1", "kind": "claude", "session": liveSID})
	if r4.Status != http.StatusConflict || r4.code() != "agent_changed" || killCalled {
		t.Fatalf("herdr pgid changed mid-stop: got %d %s killCalled=%v, want 409 agent_changed killCalled=false", r4.Status, r4.Body, killCalled)
	}

	// P1-5: Herdr Devin restart exports devinhook.EnvLaunchToken and EnvSocketPath before startFn.
	var order []string
	var sentPrep string
	const devinSID = "devin-sess-12345"
	h.srv.restartOps = &restartTestOps{
		devinHookToken:  "tok-fresh-devin-99",
		devinHookSocket: "/run/user/1000/corrald.sock",
		herdrSnapshot: func(_ context.Context, _ *term.Session, _ string) (*herdr.Snapshot, error) {
			return &herdr.Snapshot{
				Workspaces: []herdr.Workspace{{ID: "w1", Label: "AI"}},
				Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "devin", Cwd: "/home/alice", ForegroundCwd: "/home/alice/repo"}},
				Agents: []herdr.Pane{{
					ID:            "w1:p1",
					WorkspaceID:   "w1",
					Agent:         "devin",
					Cwd:           "/home/alice",
					ForegroundCwd: "/home/alice/repo",
					AgentSession:  &herdr.AgentSessionInfo{Agent: "devin", Value: devinSID},
				}},
			}, nil
		},
		herdrProcInfo: func(_ context.Context, _ *term.Session, _, pane string) (*herdr.PaneProcessInfoResult, error) {
			return &herdr.PaneProcessInfoResult{PaneID: pane, ShellPID: 100, ForegroundProcessGroupID: 100}, nil
		},
		herdrSendInput: func(_ context.Context, _ *term.Session, _, _, text string, _ []string) error {
			order = append(order, "prep")
			sentPrep = text
			return nil
		},
		herdrStartAgent: func(_ context.Context, _ *term.Session, _, _, _, kind string, how agentStart) (bool, bool, string) {
			order = append(order, "start")
			return false, false, ""
		},
	}
	r5 := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{"pane": "w1:p1", "kind": "devin", "session": devinSID})
	mustStatus(t, r5, 200, "herdr devin restart")
	if strings.Join(order, ",") != "prep,start" {
		t.Fatalf("devin prep/start order = %v, want [prep start]", order)
	}
	wantPrep := "export " + devinhook.EnvLaunchToken + "='tok-fresh-devin-99' " + devinhook.EnvSocketPath + "='/run/user/1000/corrald.sock'; cd -- '/home/alice/repo'"
	if sentPrep != wantPrep {
		t.Fatalf("devin prep command = %q, want %q (export MUST precede cd with '; ')", sentPrep, wantPrep)
	}

	// P1-5b: If sendInput fails for Devin hook export, fail closed with 502 and NEVER call startFn.
	startCalled := false
	h.srv.restartOps.herdrSendInput = func(_ context.Context, _ *term.Session, _, _, _ string, _ []string) error {
		return context.DeadlineExceeded
	}
	h.srv.restartOps.herdrStartAgent = func(_ context.Context, _ *term.Session, _, _, _, _ string, _ agentStart) (bool, bool, string) {
		startCalled = true
		return false, false, ""
	}
	r5Fail := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{"pane": "w1:p1", "kind": "devin", "session": devinSID})
	if r5Fail.Status != http.StatusBadGateway || startCalled {
		t.Fatalf("devin sendInput failure: status=%d startCalled=%v, want 502 startCalled=false", r5Fail.Status, startCalled)
	}

	// P1-6: Once newLaunching is set, procPID == 0 exits MUST NOT be suppressed!
	var sup restartSuppressor
	sup.mark(1, 2, "srv-1", "w1:p1", 200, 10*time.Second)
	if !sup.isSuppressed(1, 2, "srv-1", "w1:p1", 0) {
		t.Fatal("expected procPID==0 suppressed during old-process stop phase")
	}
	sup.markNewLaunching(1, 2, "srv-1", "w1:p1")
	if sup.isSuppressed(1, 2, "srv-1", "w1:p1", 0) {
		t.Fatal("procPID==0 MUST NOT be suppressed once newLaunching is true")
	}
	if !sup.isSuppressed(1, 2, "srv-1", "w1:p1", 200) {
		t.Fatal("late exit for oldPID==200 should still be suppressed after newLaunching")
	}
	if sup.isSuppressed(1, 2, "srv-1", "w1:p1", 350) {
		t.Fatal("new agent crash procPID==350 MUST NOT be suppressed")
	}
}

func TestRestartShellScriptsUnderRealDash(t *testing.T) {
	if _, err := exec.LookPath("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}

	// 1. P1-2: Execute real killPaneFgGroupCommand under /bin/sh (dash on Debian)
	//    against a real child process group created with Setpgid: true.
	victim := exec.Command("/bin/sh", "-c", "sleep 30")
	victim.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := victim.Start(); err != nil {
		t.Fatalf("start victim: %v", err)
	}
	defer func() {
		_ = syscall.Kill(-victim.Process.Pid, syscall.SIGKILL)
		_ = victim.Wait()
	}()
	vpgid := victim.Process.Pid
	killCmd := killPaneFgGroupCommand(vpgid+99999, vpgid)
	out, err := exec.Command("/bin/sh", "-c", killCmd).CombinedOutput()
	if err != nil {
		t.Fatalf("killPaneFgGroupCommand failed under /bin/sh: err=%v out=%q", err, out)
	}
	if strings.Contains(string(out), "Illegal number") {
		t.Fatalf("dash rejected kill syntax: %q", out)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- victim.Wait() }()
	select {
	case <-waitDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("victim process group %d was not killed by killPaneFgGroupCommand", vpgid)
	}

	// Refuse invalid shellPID == fgPGID.
	if err := exec.Command("/bin/sh", "-c", killPaneFgGroupCommand(500, 500)).Run(); err == nil {
		t.Fatalf("killPaneFgGroupCommand must fail when shellPID == fgPGID")
	}

	// 2. P1-1: Execute real tmuxRestartPaneCommand under /bin/sh with a stub `tmux`
	//    on PATH to verify that a non-interactive `/bin/sh -c 'export _corral_run=...'`
	//    wrapper pane_pid takes `respawn-pane -k` and NEVER `send-keys`!
	fakeBin := t.TempDir()
	tmuxLog := filepath.Join(fakeBin, "tmux.log")
	wrapperProc := exec.Command("/bin/sh", "-c", "export _corral_run=dummy; sleep 30")
	if err := wrapperProc.Start(); err != nil {
		t.Fatalf("start wrapper proc: %v", err)
	}
	defer func() {
		_ = wrapperProc.Process.Kill()
		_ = wrapperProc.Wait()
	}()

	fakeTmux := `#!/bin/sh
echo "$@" >> ` + tmuxLog + `
case "$*" in
  *display-message*)
    printf '$3\t%%7\t` + strconv.Itoa(wrapperProc.Process.Pid) + `\t/dev/null\tsh\t/tmp\t0\n'
    exit 0
    ;;
  *respawn-pane*)
    exit 0
    ;;
  *send-keys*)
    exit 0
    ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(fakeBin, "tmux"), []byte(fakeTmux), 0755); err != nil {
		t.Fatal(err)
	}
	cmd := tmuxRestartPaneCommand("", "$3", "work", "%7", "/tmp", "claude", "", agentStart{resume: "11111111-2222-4333-8444-555555555509"}, wrapperProc.Process.Pid, 0)
	runCmd := exec.Command("/bin/sh", "-c", cmd)
	runCmd.Env = append(os.Environ(), "PATH="+fakeBin+":"+os.Getenv("PATH"))
	rout, rerr := runCmd.CombinedOutput()
	if rerr != nil {
		t.Fatalf("tmuxRestartPaneCommand(wrapper) failed: err=%v out=%q", rerr, rout)
	}
	if strings.TrimSpace(string(rout)) != "restarted_respawn" {
		t.Fatalf("wrapper pane expected restarted_respawn, got %q", rout)
	}
	logged, _ := os.ReadFile(tmuxLog)
	if !strings.Contains(string(logged), "respawn-pane -k") || strings.Contains(string(logged), "send-keys") {
		t.Fatalf("wrapper pane must call respawn-pane -k and NEVER send-keys; log=%q", logged)
	}

	// 3. P1-1 & P1-3: Verify Python detect_kind rejects `vim CLAUDE.md` / `less codex.json`,
	//    and verify real PTY tty_nr detection catches a foreground job with `</dev/null`!
	if _, err := exec.LookPath("python3"); err == nil {
		pySnippet := `import os, pty, signal, subprocess, sys, time
src = sys.argv[1]
head = "import os\n" + src[src.index("def match_agent_exec"):src.index("def read_stat_fields")]
ns = {}
exec(head, ns)
dk = ns['detect_kind']
assert dk('vim', ['vim', 'CLAUDE.md']) == '', dk('vim', ['vim', 'CLAUDE.md'])
assert dk('less', ['less', 'codex.json']) == '', dk('less', ['less', 'codex.json'])
assert dk('codex-review', ['codex-review', '-e', 'high']) == '', dk('codex-review', ['codex-review', '-e', 'high'])
assert dk('python3', ['python3', '-', 'codex']) == '', dk('python3', ['python3', '-', 'codex'])
assert dk('node', ['node', '-r', './claude', 'app.js']) == '', dk('node', ['node', '-r', './claude', 'app.js'])
assert dk('node', ['node', '/usr/local/bin/claude', '--resume', 'x']) == 'claude'
assert dk('env', ['env', 'A=1', 'codex', 'resume', 'x']) == 'codex'

# Spawn a real controlling PTY with a child process whose fd/0 is /dev/null
# (simulating cmd </dev/null): tty_nr in /proc/<pid>/stat MUST match the PTY
# device even though readlink(fd/0) == '/dev/null'!
master, slave = pty.openpty()
slave_name = os.ttyname(slave)
slave_rdev = os.stat(slave_name).st_rdev
def preexec():
    os.setsid()
    import fcntl, termios
    fcntl.ioctl(slave, termios.TIOCSCTTY, 0)
    devnull = os.open('/dev/null', os.O_RDONLY)
    os.dup2(devnull, 0)
    os.close(devnull)
    os.dup2(slave, 1)
    os.dup2(slave, 2)
    os.close(master)
    os.close(slave)

p = subprocess.Popen(['/bin/sh', '-c', 'sleep 30'], preexec_fn=preexec)
try:
    time.sleep(0.1)
    assert os.readlink(f'/proc/{p.pid}/fd/0') == '/dev/null'
    st = open(f'/proc/{p.pid}/stat', 'rb').read().decode()
    sp = st[st.rfind(')')+2:].split()
    pgrp, tty_nr, tpgid = int(sp[2]), int(sp[4]), int(sp[5])
    assert tty_nr == slave_rdev and tty_nr > 0, (tty_nr, slave_rdev)
    assert tpgid == p.pid and pgrp == tpgid, (pgrp, tpgid, p.pid)
finally:
    try:
        os.killpg(p.pid, signal.SIGKILL)
    except Exception:
        pass
    p.wait(timeout=3)
    os.close(master)
    os.close(slave)
print('OK')
`
		pout, perr := exec.Command("python3", "-I", "-c", pySnippet, tmuxInspectRestartPaneScript).CombinedOutput()
		if perr != nil || strings.TrimSpace(string(pout)) != "OK" {
			t.Fatalf("python detect_kind + tty_nr </dev/null check failed: err=%v out=%q", perr, pout)
		}
	}
	if !strings.Contains(cmd, `pane_tty_nr`) || strings.Contains(cmd, `readlink "$d/fd/0"`) {
		t.Fatalf("tmuxRestartPaneCommand must match controlling tty via tty_nr (not fd/0)")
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

func TestRestartPreservesLiveModelEffortModeAndFgProcAttribution(t *testing.T) {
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
	sess.SetPersistence(store.PersistHerdr)

	const sock = "/tmp/herdr-live-flags.sock"
	h.srv.herdrSocks.set(sessID, sock)
	h.srv.herdrSocks.setExitScope(sessID, ownerID, hostID, "srv-live", "default")

	// Seed agy models catalog cache for this hostID.
	agyCatalog := parseAgyModels(strings.Join([]string{
		"gemini-4-neon-low\tGemini Neon (Low)",
		"gemini-4-neon-medium\tGemini Neon (Medium)",
		"gemini-4-neon-high\tGemini Neon (High)",
		"gemini-4-carbon-low\tGemini Carbon (Low)",
		"gemini-4-carbon-medium\tGemini Carbon (Medium)",
		"gemini-4-carbon-high\tGemini Carbon (High)",
		"orchestrator-neon\tOrchestrator (Neon)",
	}, "\n"))
	h.srv.storeAgyModels(hostID, agyCatalog, time.Now())
	t.Cleanup(func() {
		agyModelsCacheMu.Lock()
		delete(agyModelsCache, hostID)
		agyModelsCacheMu.Unlock()
	})

	rule := strings.Repeat("─", 80)

	runHerdrRestart := func(t *testing.T, pane, agentKind, sid string, fgProcs []herdr.ProcessEntry, screen string) (agentStart, string) {
		t.Helper()
		var mu sync.Mutex
		var startedHow agentStart
		var prepSent string
		procCalls := 0
		h.srv.restartOps = &restartTestOps{
			graceTimeout: 300 * time.Millisecond,
			pollInterval: 20 * time.Millisecond,
			herdrSnapshot: func(_ context.Context, _ *term.Session, _ string) (*herdr.Snapshot, error) {
				return &herdr.Snapshot{
					Workspaces: []herdr.Workspace{{ID: "w1", Label: "AI"}},
					Panes: []herdr.Pane{{
						ID:            pane,
						WorkspaceID:   "w1",
						Agent:         agentKind,
						Cwd:           "/home/alice/shell-cwd",
						ForegroundCwd: "/home/alice/shell-cwd",
						Label:         "ag-main",
					}},
					Agents: []herdr.Pane{{
						ID:            pane,
						WorkspaceID:   "w1",
						Agent:         agentKind,
						AgentStatus:   herdr.StatusIdle,
						Cwd:           "/home/alice/shell-cwd",
						ForegroundCwd: "/home/alice/shell-cwd",
						Label:         "ag-main",
					}},
				}, nil
			},
			herdrProcInfo: func(_ context.Context, _ *term.Session, _, p string) (*herdr.PaneProcessInfoResult, error) {
				mu.Lock()
				procCalls++
				call := procCalls
				mu.Unlock()
				if call == 1 {
					return &herdr.PaneProcessInfoResult{
						PaneID:                   p,
						ShellPID:                 100,
						ForegroundProcessGroupID: 200,
						ForegroundProcesses:      fgProcs,
					}, nil
				}
				return &herdr.PaneProcessInfoResult{
					PaneID:                   p,
					ShellPID:                 100,
					ForegroundProcessGroupID: 100,
				}, nil
			},
			agyPlainScreen: func(_ context.Context, _ *term.Session, _, _ string) ([]byte, error) {
				return []byte(screen), nil
			},
			sendStopKeys: func(_ context.Context, _ *term.Session, _, _ string, _ []string) error {
				return nil
			},
			herdrSendInput: func(_ context.Context, _ *term.Session, _, _, text string, _ []string) error {
				mu.Lock()
				prepSent = text
				mu.Unlock()
				return nil
			},
			herdrStartAgent: func(_ context.Context, _ *term.Session, _, _, _, _ string, how agentStart) (bool, bool, string) {
				mu.Lock()
				startedHow = how
				mu.Unlock()
				return false, false, ""
			},
		}
		res := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{"pane": pane})
		mustStatus(t, res, 200, "herdr restart "+pane)
		return startedHow, prepSent
	}

	// 1. ForegroundProcesses[0] is language_server_linux_x64 and [1] is agy with flags + cwd.
	t.Run("HerdrFgProcessAttributionPrefersMatchedAgent", func(t *testing.T) {
		const sid = "7741b9ca-3d5d-448a-8418-1a8464f06401"
		how, prep := runHerdrRestart(t, "w1:p1", "agy", sid, []herdr.ProcessEntry{
			{
				PID:  205,
				Name: "language_server_linux_x64",
				Argv: []string{"/opt/ls/language_server_linux_x64", "--stdio"},
				Cwd:  "/tmp/wrong-ls-cwd",
			},
			{
				PID:  200,
				Name: "agy",
				Argv: []string{"agy", "--conversation", sid, "--mode", "auto", "--model", "gemini-4-neon-high"},
				Cwd:  "/home/alice/real-project",
			},
		}, "")
		if how.resume != sid {
			t.Fatalf("resume = %q, want %q", how.resume, sid)
		}
		if got := strings.Join(how.extraFlags, " "); got != "--mode auto --model gemini-4-neon-high" {
			t.Fatalf("extraFlags = %q, want %q", got, "--mode auto --model gemini-4-neon-high")
		}
		if !strings.Contains(prep, "/home/alice/real-project") {
			t.Fatalf("expected cd prep to matched agy cwd /home/alice/real-project, got %q", prep)
		}
	})

	// 2. agy started with NO --model / --mode flags, switched mid-session via live screen
	// ("plan · Gemini Carbon · high") -> restarted with canonical --model gemini-4-carbon-high --effort high --mode plan.
	t.Run("AgySwitchedMidSessionFromNoFlags", func(t *testing.T) {
		const sid = "7741b9ca-3d5d-448a-8418-1a8464f06402"
		st := h.srv.convos.get(sessID + "\x00w1:p2")
		st.mu.Lock()
		st.agent = "agy"
		st.sid = sid
		st.mu.Unlock()
		st.done()

		scr := strings.Join([]string{
			rule,
			">",
			rule,
			"? for shortcuts                                    plan · Gemini Carbon · high",
		}, "\n")
		how, _ := runHerdrRestart(t, "w1:p2", "agy", sid, []herdr.ProcessEntry{
			{PID: 210, Name: "agy", Argv: []string{"agy"}, Cwd: "/home/alice/shell-cwd"},
		}, scr)
		if got := strings.Join(how.extraFlags, " "); got != "--model gemini-4-carbon-high --effort high --mode plan" {
			t.Fatalf("extraFlags = %q, want %q", got, "--model gemini-4-carbon-high --effort high --mode plan")
		}
	})

	// 3. agy started with --model gemini-4-neon-high --effort high --mode plan, switched
	// mid-session to "Orchestrator (Neon)" (no effort variants) and cycled back to "default" mode
	// -> receives --model orchestrator-neon with stale --effort and stale --mode REMOVED!
	t.Run("AgySwitchedToNoEffortModelAndDefaultModeStripsStaleFlags", func(t *testing.T) {
		const sid = "7741b9ca-3d5d-448a-8418-1a8464f06403"
		scr := strings.Join([]string{
			rule,
			">",
			rule,
			"? for shortcuts                                             Orchestrator (Neon)",
		}, "\n")
		how, _ := runHerdrRestart(t, "w1:p3", "agy", sid, []herdr.ProcessEntry{
			{
				PID:  220,
				Name: "agy",
				Argv: []string{"agy", "--conversation", sid, "--model", "gemini-4-neon-high", "--effort", "high", "--mode", "plan", "--sandbox"},
				Cwd:  "/home/alice/shell-cwd",
			},
		}, scr)
		if got := strings.Join(how.extraFlags, " "); got != "--model orchestrator-neon --sandbox" {
			t.Fatalf("extraFlags = %q, want %q", got, "--model orchestrator-neon --sandbox")
		}
	})

	// 4a. claude started with model A / effort medium / permission-mode default, switched mid-session
	// (via st.meta()) to model B / effort high / acceptEdits -> restarted with updated flags.
	t.Run("ClaudeMidSessionSwitchPreserved", func(t *testing.T) {
		const sid = "11111111-2222-4333-8444-5555555555a1"
		cp := convo.NewClaude()
		cp.Feed([]byte(
			`{"type":"user","uuid":"u1","sessionId":"` + sid + `","permissionMode":"acceptEdits","message":{"role":"user","content":"hi"}}` + "\n" +
				`{"type":"assistant","uuid":"a1","sessionId":"` + sid + `","message":{"id":"m1","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"ok"}]}}` + "\n" +
				`{"type":"user","uuid":"u2","sessionId":"` + sid + `","message":{"role":"user","content":"<local-command-stdout>Set model to ` + "`claude-opus-5-5`" + ` for this session only with ` + "`high`" + ` effort</local-command-stdout>"}}` + "\n",
		))
		st := h.srv.convos.get(sessID + "\x00w1:p4")
		st.mu.Lock()
		st.agent = "claude"
		st.sid = sid
		st.parser = cp
		st.mu.Unlock()
		st.done()

		how, _ := runHerdrRestart(t, "w1:p4", "claude", sid, []herdr.ProcessEntry{
			{
				PID:  230,
				Name: "claude",
				Argv: []string{"claude", "--resume", sid, "--model", "claude-sonnet-5-5", "--effort", "medium", "--permission-mode", "default"},
				Cwd:  "/home/alice/shell-cwd",
			},
		}, "")
		if got := strings.Join(how.extraFlags, " "); got != "--model claude-opus-5-5 --effort high --permission-mode acceptEdits" {
			t.Fatalf("claude extraFlags = %q, want %q", got, "--model claude-opus-5-5 --effort high --permission-mode acceptEdits")
		}
	})

	// 4b. codex started with model A / effort medium / --sandbox read-only / other -c flags,
	// switched mid-session (via st.meta()) to model B / effort high -> preserves --sandbox & other -c.
	t.Run("CodexMidSessionSwitchPreservesSandboxAndOtherConfigFlags", func(t *testing.T) {
		const sid = "11111111-2222-4333-8444-5555555555b2"
		xp := convo.NewCodex()
		xp.Feed([]byte(
			`{"timestamp":"2026-12-30T00:00:00Z","type":"turn_context","payload":{"model":"gpt-6.3-astra","effort":"high"}}` + "\n",
		))
		st := h.srv.convos.get(sessID + "\x00w1:p5")
		st.mu.Lock()
		st.agent = "codex"
		st.sid = sid
		st.parser = xp
		st.mu.Unlock()
		st.done()

		how, _ := runHerdrRestart(t, "w1:p5", "codex", sid, []herdr.ProcessEntry{
			{
				PID:  240,
				Name: "codex",
				Argv: []string{
					"codex", "resume", sid,
					"--sandbox", "read-only",
					"-c", "sandbox_mode=read-only",
					"-c", `model="gpt-5"`,
					"-c", `model_reasoning_effort="medium"`,
					"--model", "gpt-6.1-sol",
				},
				Cwd: "/home/alice/shell-cwd",
			},
		}, "")
		want := `--sandbox read-only -c sandbox_mode=read-only -c model_reasoning_effort="high" --model gpt-6.3-astra`
		if got := strings.Join(how.extraFlags, " "); got != want {
			t.Fatalf("codex extraFlags = %q, want %q", got, want)
		}
	})

	// 4d. Narrow-screen (<50 cols) agy:
	// - Plain screen with "> auto mode: ..." and truncated footer (no ANSI, no model chip)
	//   must NOT falsely strip --mode auto.
	// - Color (ANSI) screen with grey "> auto mode: ..." recognizes "auto" even when
	//   started without --mode.
	t.Run("AgyNarrowScreenPlainDoesNotStripModeAndColorDetectsPlaceholder", func(t *testing.T) {
		const sid = "7741b9ca-3d5d-448a-8418-1a8464f06404"
		narrowRule := strings.Repeat("─", 44)
		plainNarrow := strings.Join([]string{
			narrowRule,
			"> auto mode: ask anything",
			narrowRule,
			"? for shortcuts",
		}, "\n")
		howPlain, _ := runHerdrRestart(t, "w1:p6", "agy", sid, []herdr.ProcessEntry{
			{
				PID:  250,
				Name: "agy",
				Argv: []string{"agy", "--conversation", sid, "--mode", "auto", "--model", "gemini-4-neon-high"},
				Cwd:  "/home/alice/shell-cwd",
			},
		}, plainNarrow)
		if got := strings.Join(howPlain.extraFlags, " "); got != "--mode auto --model gemini-4-neon-high" {
			t.Fatalf("plain narrow screen wrongly stripped --mode auto: got %q", got)
		}

		colorNarrow := strings.Join([]string{
			"\x1b[90m" + narrowRule + "\x1b[0m",
			"\x1b[94m>\x1b[39m \x1b[90mauto mode: ask anything\x1b[0m",
			"\x1b[90m" + narrowRule + "\x1b[0m",
			"? for shortcuts",
		}, "\n")
		howColor, _ := runHerdrRestart(t, "w1:p7", "agy", sid, []herdr.ProcessEntry{
			{
				PID:  251,
				Name: "agy",
				Argv: []string{"agy", "--conversation", sid},
				Cwd:  "/home/alice/shell-cwd",
			},
		}, colorNarrow)
		if got := strings.Join(howColor.extraFlags, " "); got != "--mode auto" {
			t.Fatalf("color narrow screen placeholder = %q, want %q", got, "--mode auto")
		}
	})

	// 4c. tmux restart path also applies live runtime model/effort overrides for codex.
	t.Run("TmuxRestartAppliesLiveRuntimeOverrides", func(t *testing.T) {
		const sid = "11111111-2222-4333-8444-5555555555c3"
		sess.SetPersistence(store.PersistTmux)
		sess.SetTmuxSession("work-live")
		sess.SetTmuxSessionID("$9")
		t.Cleanup(func() { sess.SetPersistence(store.PersistHerdr) })

		xp := convo.NewCodex()
		xp.Feed([]byte(
			`{"timestamp":"2026-12-30T00:00:00Z","type":"turn_context","payload":{"model":"gpt-6.3-astra","effort":"high"}}` + "\n",
		))
		st := h.srv.convos.get(sessID + "\x00%9")
		st.mu.Lock()
		st.agent = "codex"
		st.sid = sid
		st.parser = xp
		st.mu.Unlock()
		st.done()

		var gotCmd string
		h.srv.restartOps = &restartTestOps{
			tmuxInspectPane: func(_ context.Context, _ *term.Session, _ string) (*tmuxRestartPaneInspect, error) {
				return &tmuxRestartPaneInspect{
					Found:              true,
					PanePID:            5100,
					IsInteractiveShell: true,
					FgPGID:             5200,
					AgentPID:           5200,
					AgentKind:          "codex",
					FgNonShell:         true,
					Argv:               []string{"codex", "resume", sid, "--sandbox", "read-only", "-c", "sandbox_mode=read-only", "-c", `model_reasoning_effort="medium"`, "--model", "gpt-6.1-sol"},
					Cwd:                "/home/alice/AI",
				}, nil
			},
			tmuxRestartPane: func(_ context.Context, _ *term.Session, cmd string) ([]byte, error) {
				gotCmd = cmd
				return []byte("restarted_shell\n"), nil
			},
		}
		res := admin.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{
			"pane":    "%9",
			"kind":    "codex",
			"session": sid,
		})
		mustStatus(t, res, 200, "tmux restart codex")
		for _, want := range []string{"gpt-6.3-astra", `model_reasoning_effort="high"`, "sandbox_mode=read-only", "--sandbox"} {
			if !strings.Contains(gotCmd, want) {
				t.Fatalf("tmux restart cmd missing %q: %s", want, gotCmd)
			}
		}
		if strings.Contains(gotCmd, "gpt-6.1-sol") || strings.Contains(gotCmd, `model_reasoning_effort="medium"`) {
			t.Fatalf("tmux restart cmd kept stale model/effort: %s", gotCmd)
		}
	})
}
