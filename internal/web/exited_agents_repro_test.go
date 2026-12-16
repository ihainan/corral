package web

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// startIsolatedTmuxServer starts a real tmux server on a unique -L socket name
// inside a private 0700 TMUX_TMPDIR with -f /dev/null and kills that exact
// server PID in t.Cleanup (never using pkill).
func startIsolatedTmuxServer(t *testing.T, extraEnv ...string) (sockPath string, env []string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	tmp := t.TempDir()
	cacheDir := filepath.Join(tmp, "cache")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Short 0700 TMUX_TMPDIR carrying the .corral-go-test marker keeps socket path
	// well under Unix 108-byte sun_path limit while remaining safely identifiable.
	tmuxDir := mkTestTmuxTmpDir(t)
	t.Cleanup(func() { _ = os.RemoveAll(tmuxDir) })

	sockName := fmt.Sprintf("t%d-%d", os.Getpid(), time.Now().UnixNano()%100000)
	baseEnv := os.Environ()
	env = make([]string, 0, len(baseEnv)+3+len(extraEnv))
	for _, kv := range baseEnv {
		if strings.HasPrefix(kv, "TMUX_TMPDIR=") || strings.HasPrefix(kv, "XDG_CACHE_HOME=") || strings.HasPrefix(kv, "HOME=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"TMUX_TMPDIR="+tmuxDir,
		"XDG_CACHE_HOME="+cacheDir,
		"HOME="+tmp,
	)
	env = append(env, extraEnv...)

	boot := exec.Command("tmux", "-L", sockName, "-f", "/dev/null", "new-session", "-d", "-s", "anchor", "/bin/sh", "-c", tmuxParentWatchShell(""), ";", "set-option", "-g", "exit-empty", "on", ";", "set-option", "-g", "remain-on-exit", "off")
	boot.Env = env
	if out, err := boot.CombinedOutput(); err != nil {
		t.Fatalf("bootstrap isolated tmux failed: %v\n%s", err, out)
	}
	infoCmd := exec.Command("tmux", "-L", sockName, "display-message", "-p", "#{pid} #{socket_path}")
	infoCmd.Env = env
	infoOut, err := infoCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("query isolated tmux pid/socket failed: %v\n%s", err, infoOut)
	}
	fields := strings.Fields(strings.TrimSpace(string(infoOut)))
	if len(fields) < 2 {
		t.Fatalf("unexpected tmux display-message output %q", string(infoOut))
	}
	serverPID, err := strconv.Atoi(fields[0])
	if err != nil || serverPID <= 0 {
		t.Fatalf("invalid isolated tmux pid %q: %v", fields[0], err)
	}
	sockPath = fields[1]
	t.Cleanup(func() {
		kill := exec.Command("tmux", "-L", sockName, "kill-server")
		kill.Env = env
		_ = kill.Run()
		if p, perr := os.FindProcess(serverPID); perr == nil {
			_ = p.Kill()
		}
	})
	return sockPath, env
}

// Known Issue #1: default tmux launch path deletes the tmux session on agent exit,
// so the exit code / signal must be captured before the pane disappears and cleaned
// up once collected by Corral.
func TestRepro1_TmuxDefaultPathCapturesExitCodeBeforePaneDisappears(t *testing.T) {
	sockPath, baseEnv := startIsolatedTmuxServer(t)
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Build one tiny real ELF fake-agent binary and hardlink it under each agent
	// name so Linux sets /proc/<pid>/comm (and tmux #{pane_current_command}) to the
	// exact agent name rather than "sh", also verifying Review #14/#25 (no sh wrapper).
	fakeSrc := filepath.Join(tmp, "fakeagent.go")
	const fakeAgentCode = `package main
import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)
func main() {
	name := filepath.Base(os.Args[0])
	fifo := os.Getenv("FAKE_FIFO_DIR") + "/go-" + name + ".fifo"
	b, _ := os.ReadFile(fifo)
	act := strings.TrimSpace(string(b))
	if sigStr, ok := strings.CutPrefix(act, "sig:"); ok {
		if sig, err := strconv.Atoi(sigStr); err == nil {
			_ = syscall.Kill(os.Getpid(), syscall.Signal(sig))
			for {}
		}
	}
	code, _ := strconv.Atoi(act)
	os.Exit(code)
}
`
	if err := os.WriteFile(fakeSrc, []byte(fakeAgentCode), 0o600); err != nil {
		t.Fatal(err)
	}
	baseBin := filepath.Join(binDir, "opencode")
	buildCmd := exec.Command("go", "build", "-o", baseBin, fakeSrc)
	if bout, berr := buildCmd.CombinedOutput(); berr != nil {
		t.Fatalf("compile fake agent binary failed: %v\n%s", berr, bout)
	}
	makeFake := func(name string) string {
		fifo := filepath.Join(tmp, "go-"+name+".fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
		if name != "opencode" {
			if err := os.Link(baseBin, filepath.Join(binDir, name)); err != nil {
				t.Fatal(err)
			}
		}
		return fifo
	}
	trigNorm := makeFake("opencode")
	trigCodex := makeFake("codex")
	trigCode143 := makeFake("devin")
	trigClaude := makeFake("claude")
	trigAgy := makeFake("agy")

	var cacheDir string
	env := make([]string, 0, len(baseEnv)+3)
	for _, kv := range baseEnv {
		if strings.HasPrefix(kv, "XDG_CACHE_HOME=") {
			cacheDir = strings.TrimPrefix(kv, "XDG_CACHE_HOME=")
		}
		if strings.HasPrefix(kv, "PATH=") {
			env = append(env, "PATH="+binDir+":"+strings.TrimPrefix(kv, "PATH="))
			continue
		}
		if strings.HasPrefix(kv, "SHELL=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "SHELL=/bin/sh", "FAKE_FIFO_DIR="+tmp)
	// Export FAKE_FIFO_DIR into the isolated tmux server's global environment so
	// new panes inherit it cleanly.
	setEnvCmd := exec.Command("tmux", "-S", sockPath, "set-environment", "-g", "FAKE_FIFO_DIR", tmp)
	setEnvCmd.Env = env
	if sout, serr := setEnvCmd.CombinedOutput(); serr != nil {
		t.Fatalf("tmux set-environment failed: %v\n%s", serr, sout)
	}

	intPtr := func(v int) *int { return &v }
	for _, tc := range []struct {
		sessName string
		kind     string
		trigger  string
		action   string
		wantCode *int
		wantSig  string
	}{
		{"repro-exit0", "opencode", trigNorm, "0", intPtr(0), ""},
		{"repro-exit7", "codex", trigCodex, "7", intPtr(7), ""},
		{"repro-exit143", "devin", trigCode143, "143", intPtr(143), ""},
		{"repro-sigkill", "claude", trigClaude, "sig:9", nil, "SIGKILL"},
		{"repro-sigterm", "agy", trigAgy, "sig:15", nil, "SIGTERM"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			launchStart := time.Now()
			launchCmd := agentTmuxCmdWithSocket(tc.sessName, tmp, tc.kind, "", agentStart{}, sockPath)
			cmd := exec.Command("/bin/sh", "-c", launchCmd)
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("agentTmuxCmdWithSocket failed: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), "started") {
				t.Fatalf("expected started output, got:\n%s", out)
			}
			// Review #25: startup with SHELL=/bin/sh must finish promptly (~2s, not ~11.5s).
			if elapsed := time.Since(launchStart); elapsed > 6*time.Second {
				t.Fatalf("startup took %v with SHELL=/bin/sh (expected <6s, no sh wrapper delay)", elapsed)
			}
			tokInfo, _ := tmuxMadeExitToken(string(out))
			tok := tokInfo.tok
			if tok == "" {
				t.Fatalf("expected exittok in launch output, got:\n%s", out)
			}
			// Verify Review #14/#25: pane_current_command is the fake agent name, NOT sh!
			pCmd := exec.Command("tmux", "-S", sockPath, "display-message", "-p", "-t", tc.sessName+":", "#{pane_current_command}")
			pCmd.Env = env
			curCmdBytes, err := pCmd.CombinedOutput()
			if err != nil {
				t.Fatalf("query pane_current_command failed: %v\n%s", err, curCmdBytes)
			}
			curCmd := strings.TrimSpace(string(curCmdBytes))
			if curCmd == "sh" || curCmd != tc.kind {
				t.Fatalf("pane_current_command = %q, want %q (must NOT be sh wrapper)", curCmd, tc.kind)
			}
			hooksOut, _ := exec.Command("tmux", "-S", sockPath, "show-hooks", "-p", "-t", tc.sessName+":").CombinedOutput()

			// Trigger agent exit by writing its action to its FIFO!
			if err := os.WriteFile(tc.trigger, []byte(tc.action+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			// Wait for the pane-died hook to write the exit file AND kill the pane/session.
			deadline := time.Now().Add(8 * time.Second)
			var stalledSince time.Time
			for time.Now().Before(deadline) {
				chk := exec.Command("tmux", "-S", sockPath, "list-panes", "-t", tc.sessName, "-F", "#{pane_dead}|#{pane_dead_status}|#{pane_dead_signal}")
				chk.Env = env
				b, err := chk.CombinedOutput()
				if err != nil {
					break
				}
				if strings.TrimSpace(string(b)) == "1||" {
					if stalledSince.IsZero() {
						stalledSince = time.Now()
					} else if time.Since(stalledSince) >= 300*time.Millisecond {
						nudge := exec.Command("tmux", "-S", sockPath, "run-shell", ":")
						nudge.Env = env
						_ = nudge.Run()
						stalledSince = time.Now()
					}
				} else {
					stalledSince = time.Time{}
				}
				time.Sleep(100 * time.Millisecond)
			}
			chk := exec.Command("tmux", "-S", sockPath, "has-session", "-t", tc.sessName)
			chk.Env = env
			if chk.Run() == nil {
				t.Fatalf("session %s still exists after agent exit (pane-died hook should clean up); hooks=%q", tc.sessName, string(hooksOut))
			}

			// Token-scoped read WITHOUT deleting yet (#10).
			readCmd := tmuxCheckLiveAndReadExitTokensCommand(sockPath, "", []string{tok}, nil)
			collect := exec.Command("/bin/sh", "-c", readCmd)
			collect.Env = env
			cout, cerr := collect.CombinedOutput()
			if cerr != nil {
				t.Fatalf("tmuxCheckLiveAndReadExitTokensCommand failed: %v\n%s", cerr, cout)
			}
			loc := parseConvoLocate(string(cout))
			if len(loc.tmuxExits) != 1 {
				entries, _ := os.ReadDir(filepath.Join(cacheDir, "corral", "exits"))
				t.Fatalf("expected 1 captured exit record for token %s from %s (entries=%d hooks=%q), got %d raw=%q", tok, cacheDir, len(entries), string(hooksOut), len(loc.tmuxExits), string(cout))
			}
			got := loc.tmuxExits[0]
			if (got.ExitCode == nil) != (tc.wantCode == nil) || (got.ExitCode != nil && *got.ExitCode != *tc.wantCode) || got.Signal != tc.wantSig {
				t.Fatalf("captured exit = %+v (code=%v sig=%q), want code=%v sig=%q", got, got.ExitCode, got.Signal, tc.wantCode, tc.wantSig)
			}
			// Verify file STILL exists before explicit delete (not deleted prematurely before persist!).
			exitsDir := filepath.Join(cacheDir, "corral", "exits")
			if _, statErr := os.Stat(filepath.Join(exitsDir, tok)); statErr != nil {
				t.Fatalf("exit file should remain until explicitly deleted after persistence: %v", statErr)
			}
			// Now delete the persisted token and verify cleanup.
			delCmd := exec.Command("/bin/sh", "-c", tmuxDeleteExitTokensCommand([]string{tok}))
			delCmd.Env = env
			if dout, derr := delCmd.CombinedOutput(); derr != nil {
				t.Fatalf("tmuxDeleteExitTokensCommand failed: %v\n%s", derr, dout)
			}
			if _, statErr := os.Stat(filepath.Join(exitsDir, tok)); !os.IsNotExist(statErr) {
				t.Fatalf("expected token file %s deleted, statErr=%v", tok, statErr)
			}
		})
	}
}

// Known Issue #2: herdr stale /seen (round=1) must not clear a newly occurred abnormal exit (round=2).
func TestRepro2_HerdrStaleSeenDoesNotClearNewAbnormalExit(t *testing.T) {
	srv := &Server{cfg: &config.Config{ExitedAgents: true}, herdrSocks: herdrSockets{path: map[string]string{}}}
	sessID := "sess-repro2"
	rs := &seenRounds{}
	srv.herdrSocks.set(sessID, "/tmp/herdr-repro2.sock")
	srv.herdrSocks.setRounds(sessID, rs)

	times := &agentTimes{at: map[string]agentTime{}}
	// Round 1: Codex completes normally (done).
	snap1 := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusDone, TerminalID: "t1", StateSeq: 1}},
	}
	sum1 := summarize("s", snap1, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sum1)
	rs.number(&sum1, false)
	round1 := sum1.Workspaces[0].Agents[0].Round
	inst1 := sum1.Workspaces[0].Agents[0].InstanceID
	if round1 <= 0 || inst1 == "" {
		t.Fatalf("expected positive round1 and instance_id, got round=%d inst=%q", round1, inst1)
	}

	// Codex then exits abnormally with code 7 and pane is removed.
	srv.noteHerdrPaneEvent(sessID, "pane_exited", json.RawMessage(`{"pane_id":"w1:p1","exit_code":7}`))
	srv.noteHerdrPaneEvent(sessID, "pane_removed", json.RawMessage(`{"pane_id":"w1:p1"}`))
	snapEmpty := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}}, EventSeq: srv.herdrSocks.currentEventSeq(sessID)}
	sum2 := summarize("s", snapEmpty, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sum2)
	rs.number(&sum2, false)
	exitRound := sum2.Workspaces[0].Agents[0].Round
	if exitRound <= round1 {
		t.Fatalf("abnormal exit round %d must be strictly greater than round1 %d", exitRound, round1)
	}

	// Stale /seen request for round 1 arrives late (both with and without instance_id).
	matchedExit, marked, _, err := srv.herdrSocks.markExitSeen(srv, context.Background(), sessID, "w1:p1", inst1, round1, "")
	if err != nil || !matchedExit || marked {
		t.Fatalf("stale round %d markExitSeen = (matched=%v, marked=%v, err=%v), want (true, false, nil)", round1, matchedExit, marked, err)
	}

	// Summary must still show the abnormal exit as unread (done).
	sum3 := summarize("s", snapEmpty, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sum3)
	srv.herdrSocks.applyExitSeen(srv, sessID, &sum3)
	if len(sum3.Workspaces) != 1 || len(sum3.Workspaces[0].Agents) != 1 {
		t.Fatalf("expected retained abnormal exit, got %+v", sum3.Workspaces)
	}
	if ag := sum3.Workspaces[0].Agents[0]; ag.Status != herdr.StatusDone || !ag.ExitAbnormal || ag.Failed != "exit_code:7" {
		t.Fatalf("stale /seen cleared abnormal exit: %+v", ag)
	}

	// Valid /seen with matching instance_id and exitRound succeeds and preserves Failed detail.
	_, marked2, _, err2 := srv.herdrSocks.markExitSeen(srv, context.Background(), sessID, "w1:p1", inst1, exitRound, "")
	if err2 != nil || !marked2 {
		t.Fatalf("valid exitRound %d markExitSeen = (%v, %v), want (true, nil)", exitRound, marked2, err2)
	}
	srv.herdrSocks.applyExitSeen(srv, sessID, &sum3)
	if ag := sum3.Workspaces[0].Agents[0]; ag.Status != herdr.StatusIdle || !ag.ExitAbnormal || ag.Failed != "exit_code:7" {
		t.Fatalf("after valid /seen abnormal exit = %+v, want Status=idle ExitAbnormal=true Failed=exit_code:7", ag)
	}
}

// Known Issue #3: new agent started in the same herdr pane must not inherit the previous agent's exit state.
func TestRepro3_HerdrNewAgentInSamePaneDoesNotInheritOldExit(t *testing.T) {
	srv := &Server{cfg: &config.Config{ExitedAgents: true}}
	sessID := "sess-repro3"
	times := &agentTimes{at: map[string]agentTime{}}

	snap1 := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, TerminalID: "t1", StateSeq: 5}},
	}
	sum1 := summarize("s", snap1, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sum1)

	srv.noteHerdrPaneEvent(sessID, "pane_exited", json.RawMessage(`{"pane_id":"w1:p1","exit_code":7}`))
	srv.noteHerdrPaneEvent(sessID, "pane_closed", json.RawMessage(`{"pane_id":"w1:p1"}`))

	// Next snapshot directly contains a new Claude agent in w1:p1 (different TerminalID t2, status idle).
	snap2 := &herdr.Snapshot{
		EventSeq:   srv.herdrSocks.currentEventSeq(sessID),
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusIdle, TerminalID: "t2", StateSeq: 1}},
	}
	sum2 := summarize("s", snap2, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sum2)

	var foundClaude *herdrAgent
	for i := range sum2.Workspaces[0].Agents {
		if sum2.Workspaces[0].Agents[i].Agent == "claude" {
			foundClaude = &sum2.Workspaces[0].Agents[i]
		}
	}
	if foundClaude == nil {
		t.Fatalf("expected live claude agent in summary: %+v", sum2.Workspaces[0].Agents)
	}
	if foundClaude.Exited || foundClaude.ExitAbnormal || foundClaude.Status != herdr.StatusIdle {
		t.Fatalf("new claude agent inherited old exit state: %+v", *foundClaude)
	}
}

// Known Issue #4: event and snapshot arrival order must not overwrite explicit exit codes,
// stale snapshots must not erase newer exit events, and subsequent shell exits must not
// contaminate already-exited agents.
func TestRepro4_HerdrExplicitExitCodeNotOverwritten(t *testing.T) {
	t.Run("empty_event_then_explicit_snapshot", func(t *testing.T) {
		srv := &Server{cfg: &config.Config{ExitedAgents: true}}
		sessID := "sess-repro4a"
		times := &agentTimes{at: map[string]agentTime{}}

		snapLive := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusIdle, TerminalID: "t1"}},
		}
		s1 := summarize("s", snapLive, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s1)

		// Empty pane_exited arrives first, then snapshot carries explicit exit_code=7.
		srv.noteHerdrPaneEvent(sessID, "pane_exited", json.RawMessage(`{"pane_id":"w1:p1"}`))
		snapExit := &herdr.Snapshot{
			EventSeq:   srv.herdrSocks.currentEventSeq(sessID),
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: "exited", Exited: true, ExitCode: intPtr(7), TerminalID: "t1"}},
		}
		s2 := summarize("s", snapExit, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s2)
		ag := s2.Workspaces[0].Agents[0]
		if !ag.ExitAbnormal || ag.Status != herdr.StatusDone || ag.Failed != "exit_code:7" {
			t.Fatalf("explicit snapshot exit_code=7 overwritten by empty event: %+v", ag)
		}
	})

	t.Run("explicit_snapshot_then_pane_disappears", func(t *testing.T) {
		srv := &Server{cfg: &config.Config{ExitedAgents: true}}
		sessID := "sess-repro4b"
		times := &agentTimes{at: map[string]agentTime{}}

		snapLive := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, TerminalID: "t1"}},
		}
		s1 := summarize("s", snapLive, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s1)

		snapExit := &herdr.Snapshot{
			EventSeq:   srv.herdrSocks.currentEventSeq(sessID),
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: "exited", Exited: true, ExitCode: intPtr(7), TerminalID: "t1"}},
		}
		s2 := summarize("s", snapExit, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s2)

		snapEmpty := &herdr.Snapshot{EventSeq: srv.herdrSocks.currentEventSeq(sessID), Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}}}
		s3 := summarize("s", snapEmpty, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s3)
		if len(s3.Workspaces) != 1 || len(s3.Workspaces[0].Agents) != 1 {
			t.Fatalf("expected retained abnormal exit, got %+v", s3.Workspaces)
		}
		ag := s3.Workspaces[0].Agents[0]
		if !ag.ExitAbnormal || ag.Status != herdr.StatusDone || ag.Failed != "exit_code:7" {
			t.Fatalf("explicit snapshot exit_code=7 lost after pane removal: %+v", ag)
		}
	})

	t.Run("stale_working_snapshot_does_not_clear_newer_exit_event", func(t *testing.T) {
		srv := &Server{cfg: &config.Config{ExitedAgents: true}}
		sessID := "sess-repro4-stale"
		times := &agentTimes{at: map[string]agentTime{}}

		snapLive := &herdr.Snapshot{
			EventSeq:   0,
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, TerminalID: "t1"}},
		}
		s1 := summarize("s", snapLive, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s1)

		// Snapshot read starts at eventSeq=1 (still working) while pane_exited(7) arrives at eventSeq=2!
		srv.noteHerdrPaneEvent(sessID, "pane_input", json.RawMessage(`{"pane_id":"w1:p1"}`))
		srv.herdrSocks.mu.Lock()
		tkr := srv.herdrSocks.trackerLocked(sessID)
		tkr.eventSeq++
		staleSeq := tkr.eventSeq
		srv.herdrSocks.mu.Unlock()

		srv.noteHerdrPaneEvent(sessID, "pane_exited", json.RawMessage(`{"pane_id":"w1:p1","exit_code":7}`))
		srv.noteHerdrPaneEvent(sessID, "pane_closed", json.RawMessage(`{"pane_id":"w1:p1"}`))

		// Stale snapshot (captured at staleSeq < exitSeq) arrives late with working status.
		snapStale := &herdr.Snapshot{
			EventSeq:   staleSeq,
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, TerminalID: "t1"}},
		}
		sStale := summarize("s", snapStale, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &sStale)
		ag := sStale.Workspaces[0].Agents[0]
		if !ag.Exited || !ag.ExitAbnormal || ag.Status != herdr.StatusDone || ag.Failed != "exit_code:7" {
			t.Fatalf("stale snapshot cleared newer exit event: %+v", ag)
		}

		// Subsequent empty snapshot preserves exit_code=7.
		snapEmpty := &herdr.Snapshot{EventSeq: srv.herdrSocks.currentEventSeq(sessID), Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}}}
		sAfter := summarize("s", snapEmpty, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &sAfter)
		if ag2 := sAfter.Workspaces[0].Agents[0]; !ag2.ExitAbnormal || ag2.Failed != "exit_code:7" {
			t.Fatalf("exit_code=7 lost on subsequent empty snapshot: %+v", ag2)
		}
	})

	t.Run("subsequent_shell_exit_does_not_contaminate_codex", func(t *testing.T) {
		srv := &Server{cfg: &config.Config{ExitedAgents: true}}
		sessID := "sess-repro4c"
		times := &agentTimes{at: map[string]agentTime{}}

		snapLive := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusIdle, TerminalID: "t1"}},
		}
		s1 := summarize("s", snapLive, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s1)

		// Codex exits cleanly back to shell; pane w1:p1 still exists with Agent=="".
		snapShell := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "", TerminalID: "t1"}},
		}
		s2 := summarize("s", snapShell, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s2)

		// Later, the shell runs `exit 7`.
		srv.noteHerdrPaneEvent(sessID, "pane_exited", json.RawMessage(`{"pane_id":"w1:p1","exit_code":7}`))
		snapGone := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}}}
		s3 := summarize("s", snapGone, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s3)
		if len(s3.Workspaces) != 1 || len(s3.Workspaces[0].Agents) != 1 {
			t.Fatalf("expected retained normal codex exit, got %+v", s3.Workspaces)
		}
		ag := s3.Workspaces[0].Agents[0]
		if ag.ExitAbnormal || ag.Status != herdr.StatusIdle || ag.Failed != "" {
			t.Fatalf("subsequent shell exit 7 contaminated already-exited codex: %+v", ag)
		}
	})
}

// Known Issue #5: moving a running pane must not generate a fake exit record.
func TestRepro5_MovedPaneDoesNotGenerateFakeExit(t *testing.T) {
	t.Run("herdr_pane_moved", func(t *testing.T) {
		srv := &Server{cfg: &config.Config{ExitedAgents: true}}
		sessID := "sess-repro5h"
		times := &agentTimes{at: map[string]agentTime{}}

		snap1 := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "one"}, {ID: "w2", Label: "two"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, TerminalID: "t1"}},
		}
		s1 := summarize("s", snap1, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s1)
		instBefore := s1.Workspaces[0].Agents[0].InstanceID

		srv.noteHerdrPaneEvent(sessID, "pane_moved", json.RawMessage(`{"type":"pane_moved","previous_pane_id":"w1:p1","pane":{"pane_id":"w2:p1","terminal_id":"t1"}}`))
		snap2 := &herdr.Snapshot{
			EventSeq:   srv.herdrSocks.currentEventSeq(sessID),
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "one"}, {ID: "w2", Label: "two"}},
			Panes:      []herdr.Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: "codex", AgentStatus: herdr.StatusWorking, TerminalID: "t1"}},
		}
		s2 := summarize("s", snap2, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s2)

		for _, ws := range s2.Workspaces {
			for _, ag := range ws.Agents {
				if ag.Exited {
					t.Fatalf("pane move generated fake exited record: %+v", ag)
				}
			}
		}
		if gotInst := s2.Workspaces[1].Agents[0].InstanceID; gotInst != instBefore {
			t.Fatalf("pane move changed instance_id: got %q, want %q", gotInst, instBefore)
		}
	})

	t.Run("tmux_pane_moved_between_sessions", func(t *testing.T) {
		now := exitedTestNow()
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true

		pane5InS0 := tmuxPaneRecord{
			SocketPath: "/tmp/tmux-1000/default", ServerPID: "1234", SessionID: "$0", SessionName: "s0",
			WindowID: "@0", WindowIndex: 0, WindowName: "work", WindowActive: true,
			PaneID: "%5", PaneIndex: 0, PanePID: 100, PaneTTY: "/dev/pts/5", CurrentCmd: "codex", CurrentPath: "/repo",
		}
		pane6InS0 := tmuxPaneRecord{
			SocketPath: "/tmp/tmux-1000/default", ServerPID: "1234", SessionID: "$0", SessionName: "s0",
			WindowID: "@0", WindowIndex: 0, WindowName: "work", WindowActive: true,
			PaneID: "%6", PaneIndex: 1, PanePID: 101, PaneTTY: "/dev/pts/6", CurrentCmd: "bash", CurrentPath: "/repo",
		}
		proc5 := &convoProc{pid: 200, start: 50, agent: "codex", sid: "cx1", cwd: "/repo", procStatus: "busy"}
		tr.applyScan("s0", "$0", "1234", "/tmp/tmux-1000/default",
			[]tmuxPaneRecord{pane5InS0, pane6InS0},
			map[string]*convoProc{tmuxPaneMatchKey("1234", "%5"): proc5}, nil, now.UnixMilli(), now, nil)

		// Move %5 from $0 to $1 while still running.
		pane5InS1 := pane5InS0
		pane5InS1.SessionID = "$1"
		pane5InS1.SessionName = "s1"
		pane5InS1.WindowID = "@1"
		now = now.Add(2 * time.Second)
		res := tr.applyScan("s0", "$0", "1234", "/tmp/tmux-1000/default",
			[]tmuxPaneRecord{pane6InS0, pane5InS1},
			map[string]*convoProc{tmuxPaneMatchKey("1234", "%5"): proc5}, nil, now.UnixMilli(), now, nil)

		for _, ws := range res.summary.Workspaces {
			for _, ag := range ws.Agents {
				if ag.Exited {
					t.Fatalf("moving tmux pane %%5 to $1 generated fake exit in $0: %+v", ag)
				}
			}
		}
	})
}

// Known Issue #6: exit records must have a bounded cap (<=50, evicting oldest seen first)
// and TTL expiration (24h seen, 7d unseen abnormal), and unsampled orphan events stay bounded.
func TestRepro6_ExitRecordsBoundedCapAndExpiry(t *testing.T) {
	now := exitedTestNow()
	prevNow := exitedNowFn
	exitedNowFn = func() time.Time { return now }
	t.Cleanup(func() { exitedNowFn = prevNow })

	srv := &Server{cfg: &config.Config{ExitedAgents: true}}
	sessID := "sess-repro6"
	times := &agentTimes{at: map[string]agentTime{}}

	for i := 0; i < 80; i++ {
		pid := fmt.Sprintf("w1:p%d", i+1)
		tid := fmt.Sprintf("t-%d", i+1)
		snap := &herdr.Snapshot{
			EventSeq:   srv.herdrSocks.currentEventSeq(sessID),
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: pid, WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, TerminalID: tid}},
		}
		sum := summarize("s", snap, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &sum)
		srv.noteHerdrPaneEvent(sessID, "pane_exited", json.RawMessage(fmt.Sprintf(`{"pane_id":%q,"exit_code":7}`, pid)))
		srv.noteHerdrPaneEvent(sessID, "pane_closed", json.RawMessage(fmt.Sprintf(`{"pane_id":%q}`, pid)))
		now = now.Add(time.Second)
	}
	// Also flood 250 unsampled orphan pane_exited events (Review 2 #7).
	for i := 0; i < 250; i++ {
		pid := fmt.Sprintf("w9:p%d", i+1)
		srv.noteHerdrPaneEvent(sessID, "pane_exited", json.RawMessage(fmt.Sprintf(`{"pane_id":%q,"exit_code":7}`, pid)))
		srv.noteHerdrPaneEvent(sessID, "pane_closed", json.RawMessage(fmt.Sprintf(`{"pane_id":%q}`, pid)))
	}
	snapEmpty := &herdr.Snapshot{EventSeq: srv.herdrSocks.currentEventSeq(sessID), Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}}}
	sumAfter := summarize("s", snapEmpty, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sumAfter)
	if len(sumAfter.Workspaces) == 0 || len(sumAfter.Workspaces[0].Agents) != exitedAgentMaxPerHost {
		t.Fatalf("expected exited records capped at %d, got %+v", exitedAgentMaxPerHost, sumAfter.Workspaces)
	}
	srv.herdrSocks.mu.Lock()
	pendingCount := len(srv.herdrSocks.exitTrack[sessID].pending)
	srv.herdrSocks.mu.Unlock()
	if pendingCount > exitedPendingEventMaxPerSession {
		t.Fatalf("unsampled pending events leaked: %d > %d", pendingCount, exitedPendingEventMaxPerSession)
	}

	// Unseen abnormal exits must expire after 7 days.
	now = now.Add(exitedAgentUnseenAbnormalTTL + time.Minute)
	sumExpired := summarize("s", snapEmpty, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sumExpired)
	if len(sumExpired.Workspaces) > 0 && len(sumExpired.Workspaces[0].Agents) != 0 {
		t.Fatalf("expected unseen abnormal exits pruned after 7 days, still had %d", len(sumExpired.Workspaces[0].Agents))
	}
}

// Known Issue #7: mark as unread must work on exited records (both tmux and herdr).
func TestRepro7_MarkUnreadWorksOnExitedRecords(t *testing.T) {
	now := exitedTestNow()
	prevNow := exitedNowFn
	exitedNowFn = func() time.Time { return now }
	t.Cleanup(func() { exitedNowFn = prevNow })

	t.Run("tmux", func(t *testing.T) {
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		paneLive := tmuxPaneRecord{
			SocketPath: "/tmp/tmux-1000/default", ServerPID: "1234", SessionID: "$0", SessionName: "dev",
			WindowID: "@0", WindowIndex: 0, WindowName: "work", WindowActive: true,
			PaneID: "%5", PaneIndex: 0, PanePID: 100, PaneTTY: "/dev/pts/5", CurrentCmd: "codex", CurrentPath: "/repo",
		}
		proc := &convoProc{pid: 200, start: 50, agent: "codex", sid: "cx1", cwd: "/repo", procStatus: "busy"}
		tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneLive}, map[string]*convoProc{tmuxPaneMatchKey("1234", "%5"): proc}, nil, now.UnixMilli(), now, nil)
		paneDead := paneLive
		paneDead.PaneDead = true
		paneDead.DeadStatus = intPtr(7)
		now = now.Add(time.Second)
		tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneDead}, nil, nil, now.UnixMilli(), now, nil)
		now = now.Add(time.Second)
		resGone := tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", nil, nil, nil, now.UnixMilli(), now, nil)
		instID := resGone.summary.Workspaces[0].Agents[0].InstanceID

		if _, changed := tr.markSeenInst("%5", instID); !changed {
			t.Fatal("markSeenInst on exited tmux pane failed")
		}
		if tr.exited[instID].status != herdr.StatusIdle {
			t.Fatalf("after seen status = %q, want idle", tr.exited[instID].status)
		}
		if _, changed := tr.markUnreadInst("%5", instID, 0); !changed {
			t.Fatal("markUnreadInst on removed exited tmux pane must succeed")
		}
		if tr.exited[instID].status != herdr.StatusDone {
			t.Fatalf("after unread status = %q, want done", tr.exited[instID].status)
		}
	})

	t.Run("herdr", func(t *testing.T) {
		srv := &Server{cfg: &config.Config{ExitedAgents: true}, herdrSocks: herdrSockets{path: map[string]string{}}}
		sessID := "sess-repro7h"
		times := &agentTimes{at: map[string]agentTime{}}
		snap1 := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "t1"}},
		}
		s1 := summarize("s", snap1, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s1)
		srv.noteHerdrPaneEvent(sessID, "pane_exited", json.RawMessage(`{"pane_id":"w1:p1","exit_code":7}`))
		srv.noteHerdrPaneEvent(sessID, "pane_removed", json.RawMessage(`{"pane_id":"w1:p1"}`))
		snapEmpty := &herdr.Snapshot{EventSeq: srv.herdrSocks.currentEventSeq(sessID), Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}}}
		s2 := summarize("s", snapEmpty, times, false, true)
		srv.herdrSocks.decorateExits(sessID, &s2)
		ag := s2.Workspaces[0].Agents[0]

		_, seenOK, _, err := srv.herdrSocks.markExitSeen(srv, context.Background(), sessID, "w1:p1", ag.InstanceID, ag.Round, "")
		if err != nil || !seenOK {
			t.Fatalf("markExitSeen = (%v, %v)", seenOK, err)
		}
		srv.herdrSocks.applyExitSeen(srv, sessID, &s2)
		if s2.Workspaces[0].Agents[0].Status != herdr.StatusIdle {
			t.Fatalf("expected idle after seen, got %+v", s2.Workspaces[0].Agents[0])
		}

		// Mark unread -> applyExitSeen MUST keep it done (not force back to idle!).
		_, unreadOK, err := srv.herdrSocks.markExitUnread(srv, context.Background(), sessID, "w1:p1", ag.InstanceID, 0, "")
		if err != nil || !unreadOK {
			t.Fatalf("markExitUnread = (%v, %v)", unreadOK, err)
		}
		srv.herdrSocks.applyExitSeen(srv, sessID, &s2)
		if got := s2.Workspaces[0].Agents[0]; got.Status != herdr.StatusDone || got.Failed != "exit_code:7" {
			t.Fatalf("after markExitUnread + applyExitSeen got %+v, want Status=done Failed=exit_code:7", got)
		}
	})
}

// Known Issue #8: tmux pane removed while /seen SQLite write is in flight must not lose seen state.
func TestRepro8_TmuxPaneRemovedDuringSeenWriteStillMarksSeen(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	now := exitedTestNow()
	h.srv.tmuxWatch.nowFn = func() time.Time { return now }

	sess := &term.Session{ID: "sess-repro8", OwnerID: 1, HostID: 1, Persistence: store.PersistTmux, TmuxSession: "dev"}
	sess.SetTmuxIdentity("$0", "1234", "/tmp/tmux-1000/default")

	tr := newTmuxSessionTracker()
	tr.exitedAgentsEnabled = true
	paneLive := tmuxPaneRecord{
		SocketPath: "/tmp/tmux-1000/default", ServerPID: "1234", SessionID: "$0", SessionName: "dev",
		WindowID: "@0", WindowIndex: 0, WindowName: "work", WindowActive: true,
		PaneID: "%5", PaneIndex: 0, PanePID: 100, PaneTTY: "/dev/pts/5", CurrentCmd: "codex", CurrentPath: "/repo",
	}
	paneAnchor := tmuxPaneRecord{
		SocketPath: "/tmp/tmux-1000/default", ServerPID: "1234", SessionID: "$0", SessionName: "dev",
		WindowID: "@0", WindowIndex: 0, WindowName: "work", WindowActive: true,
		PaneID: "%6", PaneIndex: 1, PanePID: 101, PaneTTY: "/dev/pts/6", CurrentCmd: "bash", CurrentPath: "/repo",
	}
	proc := &convoProc{pid: 200, start: 50, agent: "codex", sid: "cx1", cwd: "/repo", procStatus: "busy"}
	tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneLive, paneAnchor}, map[string]*convoProc{tmuxPaneMatchKey("1234", "%5"): proc}, nil, now.UnixMilli(), now, nil)
	paneDead := paneLive
	paneDead.PaneDead = true
	paneDead.DeadStatus = intPtr(7)
	now = now.Add(time.Second)
	resDead := tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneDead, paneAnchor}, nil, nil, now.UnixMilli(), now, nil)
	targetRound := resDead.summary.Workspaces[0].Agents[0].Round
	targetInst := resDead.summary.Workspaces[0].Agents[0].InstanceID

	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch,
		key: tmuxHostKey{ownerID: 1, hostID: 1, hostConfig: "cfg"},
		sessions: map[string]*tmuxWatchedSession{
			sess.ID: {sess: sess, tracker: tr},
		},
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
	// Deterministically remove %5 (panes -> exited) right while markSeenRound is persisting to SQLite!
	h.srv.tmuxWatch.beforeSeenPersist = func() {
		w.mu.Lock()
		now = now.Add(time.Second)
		tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneAnchor}, nil, nil, now.UnixMilli(), now, nil)
		w.mu.Unlock()
	}
	h.srv.tmuxWatch.mu.Unlock()

	marked, _, _, err := h.srv.tmuxWatch.markSeenRoundInst(context.Background(), sess, "%5", targetRound, "cx1", targetInst)
	if err != nil || !marked {
		t.Fatalf("markSeenRoundInst during pane removal = (%v, %v), want (true, nil)", marked, err)
	}
	w.mu.Lock()
	ex := tr.exited[targetInst]
	w.mu.Unlock()
	if ex == nil || !ex.seen || ex.status != herdr.StatusIdle {
		t.Fatalf("expected migrated exited instance marked seen/idle, got %+v", ex)
	}
}

// Requirement #8: Server restart recovery via SQLite + /api/exited-agents endpoints +
// all 5 agents (claude, codex, devin, opencode, agy) including unknown exit reason while active.
func TestExitedAgentsRestartRecoveryAnd5Agents(t *testing.T) {
	now := exitedTestNow()
	prevNow := exitedNowFn
	exitedNowFn = func() time.Time { return now }
	t.Cleanup(func() { exitedNowFn = prevNow })

	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hostResp := me.do("POST", "/api/hosts", map[string]any{
		"name":     "dev-box",
		"address":  "10.0.0.1",
		"port":     22,
		"username": "alice",
		"auth":     "ask",
	})
	if hostResp.Status != 201 && hostResp.Status != 200 {
		t.Fatalf("create host = %d %s", hostResp.Status, hostResp.Body)
	}
	hid := int64(hostResp.json()["id"].(float64))

	agents := []string{"claude", "codex", "devin", "opencode", "agy"}
	for idx, ag := range agents {
		code := idx + 1
		rec := store.ExitedAgent{
			OwnerID:        uid,
			HostID:         hid,
			InstanceID:     fmt.Sprintf("tmux:999:%%%d#1", idx),
			Backend:        store.PersistTmux,
			MuxSession:     "dev-" + ag,
			PaneID:         fmt.Sprintf("%%%d", idx),
			StablePaneID:   fmt.Sprintf("tmux:999:%%%d", idx),
			WorkspaceID:    "@0",
			WorkspaceLabel: "work",
			Agent:          ag,
			Title:          "Task for " + ag,
			Cwd:            "/repo",
			ExitCode:       &code,
			ExitAbnormal:   true,
			FailKind:       fmt.Sprintf("exit_code:%d", code),
			Confidence:     exitConfExplicit,
			Source:         "tmux:hook",
			Seq:            1,
			Round:          2,
			Seen:           false,
			ExitedAt:       now.UnixMilli(),
		}
		h.srv.exitedAgents.recordExit(context.Background(), rec)
	}
	// Also record an unknown-reason abnormal exit (active agent killed without exit metadata).
	h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
		OwnerID:        uid,
		HostID:         hid,
		InstanceID:     "herdr:term:t-unk#1",
		Backend:        store.PersistHerdr,
		MuxSession:     "default",
		PaneID:         "w1:p9",
		StablePaneID:   "term:t-unk",
		WorkspaceID:    "w1",
		WorkspaceLabel: "work",
		Agent:          "codex",
		Title:          "Killed mid-turn",
		Cwd:            "/repo",
		ExitAbnormal:   true,
		FailKind:       "exit_unknown",
		Confidence:     exitConfInferred,
		Source:         "herdr:event",
		Seq:            1,
		Round:          3,
		Seen:           false,
		ExitedAt:       now.UnixMilli(),
	})

	// Mark claude seen via API before restart; stale round 1 must be rejected.
	rStale := me.do("POST", "/api/exited-agents/seen", map[string]any{"instance_id": "tmux:999:%0#1", "round": 1})
	if rStale.Status != 200 || rStale.json()["seen"].(bool) {
		t.Fatalf("stale round seen should be false: %d %s", rStale.Status, rStale.Body)
	}
	rSeen := me.do("POST", "/api/exited-agents/seen", map[string]any{"instance_id": "tmux:999:%0#1", "round": 2})
	if rSeen.Status != 200 || !rSeen.json()["seen"].(bool) {
		t.Fatalf("valid round seen should be true: %d %s", rSeen.Status, rSeen.Body)
	}

	// Restart gateway on the same SQLite store!
	h.restart()

	// Verify all 6 records survived restart with exact seen/unseen state and failure reasons!
	listResp := me.do("GET", "/api/exited-agents", nil)
	if listResp.Status != 200 {
		t.Fatalf("GET /api/exited-agents = %d %s", listResp.Status, listResp.Body)
	}
	rawList := listResp.json()["agents"].([]any)
	if len(rawList) != 6 {
		t.Fatalf("expected 6 recovered exited agents after restart, got %d: %s", len(rawList), listResp.Body)
	}
	byInst := map[string]map[string]any{}
	for _, it := range rawList {
		m := it.(map[string]any)
		ag := m["agent"].(map[string]any)
		byInst[ag["instance_id"].(string)] = ag
	}
	if cl := byInst["tmux:999:%0#1"]; cl["status"] != herdr.StatusIdle || cl["failed"] != "exit_code:1" {
		t.Fatalf("recovered seen claude = %+v, want status=idle failed=exit_code:1", cl)
	}
	if unk := byInst["herdr:term:t-unk#1"]; unk["status"] != herdr.StatusDone || unk["failed"] != "exit_unknown" {
		t.Fatalf("recovered unknown abnormal = %+v, want status=done failed=exit_unknown", unk)
	}

	// Mark seen claude as unread after restart -> switches back to done!
	rUnread := me.do("POST", "/api/exited-agents/unread", map[string]any{"instance_id": "tmux:999:%0#1"})
	if rUnread.Status != 200 || !rUnread.json()["unread"].(bool) {
		t.Fatalf("POST /api/exited-agents/unread = %d %s", rUnread.Status, rUnread.Body)
	}
	listResp2 := me.do("GET", "/api/exited-agents", nil)
	for _, it := range listResp2.json()["agents"].([]any) {
		ag := it.(map[string]any)["agent"].(map[string]any)
		if ag["instance_id"] == "tmux:999:%0#1" && ag["status"] != herdr.StatusDone {
			t.Fatalf("after unread expected status=done, got %+v", ag)
		}
	}

	// Cross-user isolation: another user cannot list, mark seen, or mark unread user A's exited records.
	other := h.member(me, "bob")
	bobList := other.do("GET", "/api/exited-agents", nil)
	if bobList.Status != 200 {
		t.Fatalf("bob GET /api/exited-agents = %d %s", bobList.Status, bobList.Body)
	}
	if got := bobList.json()["agents"].([]any); len(got) != 0 {
		t.Fatalf("bob should see 0 of alice's exited agents, got %d", len(got))
	}
	bobSeen := other.do("POST", "/api/exited-agents/seen", map[string]any{"instance_id": "herdr:term:t-unk#1", "round": 3})
	if bobSeen.Status != 200 || bobSeen.json()["seen"].(bool) {
		t.Fatalf("bob POST /api/exited-agents/seen should return seen=false, got %d %s", bobSeen.Status, bobSeen.Body)
	}
	bobUnread := other.do("POST", "/api/exited-agents/unread", map[string]any{"instance_id": "tmux:999:%0#1"})
	if bobUnread.Status != 200 || bobUnread.json()["unread"].(bool) {
		t.Fatalf("bob POST /api/exited-agents/unread should return unread=false, got %d %s", bobUnread.Status, bobUnread.Body)
	}
	// Verify alice's unseen unknown-reason record is still unseen (status=done).
	aliceAfter := me.do("GET", "/api/exited-agents", nil)
	for _, it := range aliceAfter.json()["agents"].([]any) {
		ag := it.(map[string]any)["agent"].(map[string]any)
		if ag["instance_id"] == "herdr:term:t-unk#1" && ag["status"] != herdr.StatusDone {
			t.Fatalf("bob's seen attempt must not mutate alice's record: %+v", ag)
		}
	}
}
