package web

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"golang.org/x/crypto/ssh"
)

func mkV2TmuxDir(t *testing.T) string {
	t.Helper()
	d := mkTestTmuxTmpDir(t)
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// Item 1 (R3-2): Verify both sides of @corral_starting:
// (a) While the outer launch script is alive during startup, an immediate agent
//
//	exit must NOT be killed prematurely by pane-died before dead() captures
//	the error output;
//
// (b) If the outer launch script is interrupted (even SIGKILL) after setting
//
//	@corral_starting=1 and before clearing it, the pane-died hook must NOT
//	leave a permanent dead pane behind when the agent later exits.
func TestV2_01_R3_2_LaunchInterruptedDoesNotLeaveDeadPane(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	t.Run("startup_failure_captures_pane_output", func(t *testing.T) {
		subDir := t.TempDir()
		sockDir := mkV2TmuxDir(t)
		sockPath := filepath.Join(sockDir, "r32a.sock")
		cacheDir := filepath.Join(subDir, "cache")
		trigger := filepath.Join(subDir, "trig")
		fakeBin, env := makeRound3FakeEnv(t, subDir, cacheDir, trigger)
		// Fake codex prints a distinct startup error and exits 7 during startup check.
		script := "#!/bin/sh\nprintf 'starting\\nCORRAL_BOOT_ERR_42\\n'\nsleep 0.1\nexit 7\n"
		if err := os.WriteFile(filepath.Join(fakeBin, "codex"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		startRound3IsolatedTmuxServer(t, sockPath, env)

		cmdStr := agentTmuxCmdWithSocket("sess-r32a", subDir, "codex", "", agentStart{}, sockPath)
		run := exec.Command("/bin/sh", "-c", cmdStr)
		run.Env = env
		out, err := run.CombinedOutput()
		if err == nil {
			t.Fatalf("expected startup failure, got success:\n%s", out)
		}
		if !strings.Contains(string(out), "CORRAL_BOOT_ERR_42") {
			t.Fatalf("R3-2: pane-died killed pane prematurely before dead() captured startup error output:\n%s", string(out))
		}
	})
	t.Run("launch_sigkilled_does_not_leave_dead_pane", func(t *testing.T) {
		subDir := t.TempDir()
		sockDir := mkV2TmuxDir(t)
		sockPath := filepath.Join(sockDir, "r32b.sock")
		cacheDir := filepath.Join(subDir, "cache")
		trigger := filepath.Join(subDir, "trig")
		fakeBin, env := makeRound3FakeEnv(t, subDir, cacheDir, trigger)
		buildRound3FakeAgent(t, filepath.Join(fakeBin, "codex"))
		startRound3IsolatedTmuxServer(t, sockPath, env)

		cmdStr := agentTmuxCmdWithSocket("sess-r32b", subDir, "codex", "", agentStart{}, sockPath)
		launch := exec.Command("/bin/sh", "-c", cmdStr)
		launch.Env = env
		launch.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := launch.Start(); err != nil {
			t.Fatalf("start launch: %v", err)
		}
		t.Cleanup(func() {
			if launch.Process != nil {
				_ = syscall.Kill(-launch.Process.Pid, syscall.SIGKILL)
				_, _ = launch.Process.Wait()
			}
		})

		var paneID string
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			out, err := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{session_name} #{pane_id} #{@corral_starting} #{pane_current_command}").CombinedOutput()
			if err == nil {
				for _, ln := range strings.Split(strings.TrimSpace(string(out)), "\n") {
					f := strings.Fields(ln)
					if len(f) >= 4 && f[0] == "sess-r32b" && f[2] == "1" && f[3] == "codex" {
						paneID = f[1]
						break
					}
				}
			}
			if paneID != "" {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if paneID == "" {
			t.Fatalf("timed out waiting for sess-r32b pane with @corral_starting=1")
		}

		// Abruptly SIGKILL the entire launch script process group BEFORE it clears @corral_starting.
		_ = syscall.Kill(-launch.Process.Pid, syscall.SIGKILL)
		_, _ = launch.Process.Wait()

		// Now let the agent exit with code 7.
		if err := os.WriteFile(trigger, []byte("code7\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		goneDeadline := time.Now().Add(10 * time.Second)
		gone := false
		for time.Now().Before(goneDeadline) {
			out, err := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{pane_id}").CombinedOutput()
			if err == nil {
				found := false
				for _, ln := range strings.Split(string(out), "\n") {
					if strings.TrimSpace(ln) == paneID {
						found = true
						break
					}
				}
				if !found {
					gone = true
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !gone {
			diag, _ := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{session_name} #{pane_id} dead=#{pane_dead} status=#{pane_dead_status} starting=#{@corral_starting} sp=#{@corral_starter_pid} su=#{@corral_start_until} pid=#{pane_pid} orig=#{@corral_orig_pid} roe=#{remain-on-exit}").CombinedOutput()
			hks, _ := exec.Command("tmux", "-S", sockPath, "show-hooks", "-p", "-t", paneID, "pane-died").CombinedOutput()
			t.Fatalf("R3-2: interrupted launch left dead pane %s behind:\n%shooks:\n%s", paneID, string(diag), string(hks))
		}
	})
}

// Item 7 (N2): When the user configured remain-on-exit=on or remain-on-exit=failed
// and an agent fails immediately during Corral's startup check, Corral must NOT
// kill the session/window and destroy the user's preserved failure pane.
func TestV2_07_N2_StartupExitPreservesUserRemainOnExit(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	for _, tc := range []struct {
		name           string
		roe            string
		mode           string
		action         string
		wantPreserved  bool
		wantExitStatus int
	}{
		{"remain_on/fail7/new_session", "on", "new_session", "code7", true, 4},
		{"remain_on/fail7/new_window", "on", "new_window", "code7", true, 4},
		{"remain_failed/fail7/new_session", "failed", "new_session", "code7", true, 4},
		{"remain_failed/fail7/new_window", "failed", "new_window", "code7", true, 4},
		{"remain_failed/exit0/new_session", "failed", "new_session", "code0", false, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subDir := t.TempDir()
			sockDir := mkV2TmuxDir(t)
			sockPath := filepath.Join(sockDir, "n2.sock")
			cacheDir := filepath.Join(subDir, "cache")
			trigger := filepath.Join(subDir, "trig")
			// Pre-populate trigger so the agent exits immediately during startup check!
			if err := os.WriteFile(trigger, []byte(tc.action+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			fakeBin, env := makeRound3FakeEnv(t, subDir, cacheDir, trigger)
			buildRound3FakeAgent(t, filepath.Join(fakeBin, "codex"))
			startRound3IsolatedTmuxServer(t, sockPath, env)

			setRoe := exec.Command("tmux", "-S", sockPath, "set-option", "-g", "remain-on-exit", tc.roe)
			setRoe.Env = env
			if out, err := setRoe.CombinedOutput(); err != nil {
				t.Fatalf("set remain-on-exit %s: %v %s", tc.roe, err, out)
			}

			sessName := "sess-n2"
			how := agentStart{}
			if tc.mode == "new_window" {
				sessName = "anchor"
				how = agentStart{inSession: true, targetTmuxSession: "anchor"}
			}
			cmdStr := agentTmuxCmdWithSocket(sessName, subDir, "codex", "", how, sockPath)
			run := exec.Command("/bin/sh", "-c", cmdStr)
			run.Env = env
			out, err := run.CombinedOutput()
			if err == nil {
				t.Fatalf("expected startup failure, got success:\n%s", out)
			}
			if !strings.Contains(string(out), "exited") {
				t.Fatalf("expected 'exited' in startup failure output, got:\n%s", out)
			}
			exitErr, ok := err.(*exec.ExitError)
			if !ok || exitErr.ExitCode() != tc.wantExitStatus {
				t.Fatalf("startup exit code = %v, want %d\nout:\n%s", err, tc.wantExitStatus, out)
			}

			// Inspect remaining panes in tmux.
			lpOut, _ := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{session_name} #{pane_id} #{pane_dead} #{pane_dead_status}").CombinedOutput()
			var foundDead bool
			var gotStatus string
			for _, ln := range strings.Split(strings.TrimSpace(string(lpOut)), "\n") {
				f := strings.Fields(ln)
				if len(f) < 3 {
					continue
				}
				if f[1] == "%0" {
					continue // anchor pane
				}
				if f[2] == "1" {
					foundDead = true
					if len(f) >= 4 {
						gotStatus = f[3]
					}
				}
			}
			if tc.wantPreserved {
				if !foundDead || gotStatus != "7" {
					t.Fatalf("N2: expected user-preserved dead pane with status=7, got foundDead=%v status=%q\npanes:\n%s", foundDead, gotStatus, string(lpOut))
				}
			} else {
				if foundDead {
					t.Fatalf("remain-on-exit=failed + exit0 should close naturally, got panes:\n%s", string(lpOut))
				}
			}
		})
	}
}

// Item 8 (N5): Running `tmux respawn-pane -k` on a live Corral-launched pane
// starts a brand-new process; when that new process exits, the old Corral hook
// must NOT write its exit code into the old launch's exit token file.
func TestV2_08_N5_RespawnPaneKDoesNotReuseOldToken(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	subDir := t.TempDir()
	sockDir := mkV2TmuxDir(t)
	sockPath := filepath.Join(sockDir, "n5.sock")
	cacheDir := filepath.Join(subDir, "cache")
	trigger := filepath.Join(subDir, "trig")
	fakeBin, env := makeRound3FakeEnv(t, subDir, cacheDir, trigger)
	buildRound3FakeAgent(t, filepath.Join(fakeBin, "codex"))
	startRound3IsolatedTmuxServer(t, sockPath, env)

	cmdStr := agentTmuxCmdWithSocket("sess-n5", subDir, "codex", "", agentStart{}, sockPath)
	run := exec.Command("/bin/sh", "-c", cmdStr)
	run.Env = env
	out, err := run.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "started") {
		t.Fatalf("launch failed: %v\n%s", err, out)
	}
	tokInfo, ok := tmuxMadeExitToken(string(out))
	if !ok || tokInfo.tok == "" {
		t.Fatalf("expected exittok, got:\n%s", out)
	}
	var paneID string
	for _, ln := range strings.Split(string(out), "\n") {
		if rest, has := strings.CutPrefix(strings.TrimSpace(ln), "pane "); has {
			if f := strings.Fields(rest); len(f) >= 1 {
				paneID = f[0]
			}
		}
	}
	if paneID == "" {
		t.Fatalf("missing pane ID in:\n%s", out)
	}

	// Replace the live process via respawn-pane -k with a new process that exits 9.
	respawnTrig := filepath.Join(subDir, "respawn-go")
	respawn := exec.Command("tmux", "-S", sockPath, "respawn-pane", "-k", "-t", paneID,
		"/bin/sh", "-c", fmt.Sprintf("while [ ! -f %s ]; do sleep 0.02; done; exit 9", quoteShellFixed(respawnTrig)))
	respawn.Env = env
	if rout, rerr := respawn.CombinedOutput(); rerr != nil {
		t.Fatalf("respawn-pane -k failed: %v\n%s", rerr, rout)
	}

	// Confirm the new respawned process is alive with a different PID.
	pidDeadline := time.Now().Add(5 * time.Second)
	var newPID int64
	for time.Now().Before(pidDeadline) {
		po, perr := exec.Command("tmux", "-S", sockPath, "display-message", "-p", "-t", paneID, "#{pane_dead} #{pane_pid}").CombinedOutput()
		if perr == nil {
			f := strings.Fields(string(po))
			if len(f) == 2 && f[0] == "0" {
				if p, _ := strconv.ParseInt(f[1], 10, 64); p > 0 && p != tokInfo.panePID {
					newPID = p
					break
				}
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	if newPID == 0 {
		t.Fatalf("respawned pane %s did not start a new live PID (orig=%d)", paneID, tokInfo.panePID)
	}

	// Now let the respawned process exit with code 9.
	if err := os.WriteFile(respawnTrig, []byte("go\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Review #10: Wait for the respawned process to die (dead=1, status=9) and
	// confirm Corral's old hook cleared its stale @corral_* metadata without
	// killing the respawned pane and without writing the old exit token file.
	deadDeadline := time.Now().Add(8 * time.Second)
	var lastDiag string
	sawCleared := false
	for time.Now().Before(deadDeadline) {
		diag, _ := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{pane_id} dead=#{pane_dead} status=#{pane_dead_status} pid=#{pane_pid} orig=#{@corral_orig_pid} tok=#{@corral_exit_tok}").CombinedOutput()
		lastDiag = string(diag)
		if strings.Contains(lastDiag, fmt.Sprintf("%s dead=1 status=9 pid=%d orig= tok=", paneID, newPID)) {
			sawCleared = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !sawCleared {
		t.Fatalf("Review #10: expected respawned dead pane %s (pid=%d) preserved with stale @corral_* cleared, got:\n%s", paneID, newPID, lastDiag)
	}

	// Critical N5 assertion: the old launch's exit token file MUST NOT exist!
	tokFile := filepath.Join(cacheDir, "corral", "exits", tokInfo.tok)
	if b, statErr := os.ReadFile(tokFile); statErr == nil {
		t.Fatalf("N5: respawned process reused old token %s and wrote: %q", tokInfo.tok, string(b))
	}
}

// Item 9 (N14): Pending launches must expire 24h after LAST ACTIVITY (last time
// observed alive), NOT 24h after launched_at, so long-running agents survive
// restarts past 24h and still capture their exact exit code.
func TestV2_09_N14_PendingLaunchExpiresByLastActivity(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.0.9.1")

	base := exitedTestNow()
	var testMu sync.Mutex
	now := base
	getNow := func() time.Time {
		testMu.Lock()
		defer testMu.Unlock()
		return now
	}
	setNow := func(t time.Time) {
		testMu.Lock()
		now = t
		testMu.Unlock()
	}
	prevNow := exitedNowFn
	exitedNowFn = getNow
	t.Cleanup(func() { exitedNowFn = prevNow })

	sock := filepath.Join(t.TempDir(), "n14.sock")
	sess := &term.Session{ID: "tmux-v2-n14", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
	sess.SetTmuxIdentity("$1", "8800", sock)
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID:    uid,
		hostID:     hid,
		serverKey:  "8800:1700000000",
		muxSession: "dev",
		sessionID:  "$1",
		paneID:     "%1",
		panePID:    4001,
		paneStart:  10000,
		agent:      "codex",
		title:      "long-task",
		cwd:        "/home/dev/sample-project",
		exitTok:    "c1111222233334444",
		launchedAt: base.UnixMilli(),
	})

	liveScan := func(ts time.Time) []byte {
		us := "\x1f"
		paneLine := strings.Join([]string{
			sock, "8800", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0",
			"%1", "0", "4001", "/dev/pts/1", "codex", "/home/dev/sample-project", "1", "0", "0", "devbox", "1700000000", "long-task",
		}, us)
		procLine := fmt.Sprintf("pid=4001\tstart=10000\tsid=11111111-1111-4111-8111-111111111111\tagent=codex\tTMUX=%s,8800,0\tTMUX_PANE=%%1\ttty=/dev/pts/1\tcwd=/home/dev/sample-project\twrote=%s", sock, ts.UTC().Format(time.RFC3339Nano))
		return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00proc=%s\x00", ts.Unix(), paneLine, procLine))
	}

	var scanPayload []byte
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
		testMu.Lock()
		p := scanPayload
		testMu.Unlock()
		return p, nil
	}
	setNow(base)
	testMu.Lock()
	scanPayload = liveScan(base)
	testMu.Unlock()
	h.srv.tmuxWatch.add(sess, nil)
	t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })
	h.srv.tmuxWatch.mu.Lock()
	w := h.srv.tmuxWatch.sessToHost[sess.ID]
	h.srv.tmuxWatch.mu.Unlock()

	// Keep the agent running and observed alive at 0h, 12h, 23h, and 30h!
	for _, hrs := range []time.Duration{0, 12 * time.Hour, 23 * time.Hour, 30 * time.Hour} {
		ts := base.Add(hrs)
		setNow(ts)
		testMu.Lock()
		scanPayload = liveScan(ts)
		testMu.Unlock()
		w.scanOnce(context.Background())
		h.srv.exitedAgents.pruneAllExpired(context.Background())
	}

	// Simulate a gateway restart at t=30h (past 24h from launched_at, but 0h since last seen alive!).
	h.srv.tmuxWatch.remove(sess)
	h.restart()
	setNow(base.Add(30*time.Hour + 5*time.Minute))
	if !h.srv.tmuxWatch.loadPendingLaunchesFromStore(context.Background(), uid, hid) {
		t.Fatal("loadPendingLaunchesFromStore failed")
	}
	h.srv.tmuxWatch.mu.Lock()
	_, stillPending := h.srv.tmuxWatch.pendingLaunches["c1111222233334444"]
	h.srv.tmuxWatch.mu.Unlock()
	if !stillPending {
		t.Fatalf("N14: long-running pending launch was prematurely expired at 30h despite being observed alive at 30h")
	}

	// Now advance 25 hours with NO observations (stale/abandoned) -> MUST expire!
	setNow(base.Add(56 * time.Hour))
	h.srv.exitedAgents.pruneAllExpired(context.Background())
	rows, err := h.store.ListExitedPendingLaunches(context.Background(), uid, hid)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("expected abandoned pending launch to expire 24h after last activity, still found %d rows", len(rows))
	}
}

// Item 11: Periodic scan fallback when tmux pane-died hook did NOT fire under
// load (pane sits dead=1 with Corral's @corral_exit_tok still set, status and
// signal empty or populated). Periodic scan must record the exit and clean up
// the leaked dead pane, while NEVER killing a user-configured remain-on-exit pane.
func TestV2_11_MissedPaneDiedHookPeriodicFallback(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	subDir := t.TempDir()
	sockDir := mkV2TmuxDir(t)
	sockPath := filepath.Join(sockDir, "fb.sock")
	cacheDir := filepath.Join(subDir, "cache")
	trigger := filepath.Join(subDir, "trig")
	_, env := makeRound3FakeEnv(t, subDir, cacheDir, trigger)
	startRound3IsolatedTmuxServer(t, sockPath, env)

	// Create two dead panes in real tmux:
	// 1. %1: Corral-owned pane (@corral_exit_tok set, remain-on-exit=on, pane-died hook removed/missed)
	// 2. %2: User-owned pane (NO @corral_exit_tok, user remain-on-exit=on)
	mkCorralDead := exec.Command("tmux", "-S", sockPath,
		"new-session", "-d", "-P", "-F", "#{session_id} #{pane_id} #{pane_pid}", "-s", "corral-leaked",
		"/bin/sh", "-c", "exit 7",
		";", "set-option", "-p", "@corral_exit_tok", "cdeadbeef12345678",
		";", "set-option", "-pF", "@corral_orig_pid", "#{pane_pid}",
		";", "set-option", "-p", "remain-on-exit", "on")
	mkCorralDead.Env = env
	cOut, cErr := mkCorralDead.CombinedOutput()
	if cErr != nil {
		t.Fatalf("create corral dead pane: %v\n%s", cErr, cOut)
	}
	cf := strings.Fields(strings.TrimSpace(string(cOut)))
	corralSID, corralPane, corralPIDStr := cf[0], cf[1], cf[2]
	corralPID, _ := strconv.ParseInt(corralPIDStr, 10, 64)

	mkUserDead := exec.Command("tmux", "-S", sockPath,
		"new-session", "-d", "-P", "-F", "#{session_id} #{pane_id} #{pane_pid}", "-s", "user-kept",
		"/bin/sh", "-c", "exit 9",
		";", "set-option", "-p", "remain-on-exit", "on")
	mkUserDead.Env = env
	uOut, uErr := mkUserDead.CombinedOutput()
	if uErr != nil {
		t.Fatalf("create user dead pane: %v\n%s", uErr, uOut)
	}
	uf := strings.Fields(strings.TrimSpace(string(uOut)))
	userPane := uf[1]

	// Wait until both panes are actually dead=1 with status populated in tmux.
	deadWait := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadWait) {
		po, _ := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{pane_id} #{pane_dead} #{pane_dead_status}").CombinedOutput()
		if strings.Contains(string(po), corralPane+" 1 7") && strings.Contains(string(po), userPane+" 1 9") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.0.11.1")

	srvInfoOut, _ := exec.Command("tmux", "-S", sockPath, "display-message", "-p", "#{pid} #{start_time}").CombinedOutput()
	sf := strings.Fields(strings.TrimSpace(string(srvInfoOut)))
	srvPID, srvStart := sf[0], sf[1]

	sess := &term.Session{ID: "tmux-v2-fb", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "corral-leaked", HostConfig: "devbox"}
	sess.SetTmuxIdentity(corralSID, srvPID, sockPath)
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID:    uid,
		hostID:     hid,
		serverKey:  tmuxServerIdentityKey(srvPID, srvStart),
		muxSession: "corral-leaked",
		sessionID:  corralSID,
		paneID:     corralPane,
		panePID:    corralPID,
		agent:      "codex",
		title:      "leaked-agent",
		cwd:        "/home/dev/sample-project",
		exitTok:    "cdeadbeef12345678",
		launchedAt: exitedNow().UnixMilli(),
	})

	// Wire scanFn + cleanupDeadPanesFn to run locally against our isolated real tmux server.
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
		cmd := convoLocateTmuxAllWithSocketAndExitsTokens(sockPath, true, []string{"cdeadbeef12345678"}, nil)
		c := exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
		c.Env = env
		return c.CombinedOutput()
	}
	h.srv.tmuxWatch.cleanupDeadPanesFn = func(ctx context.Context, client *ssh.Client, cmd string) error {
		c := exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
		c.Env = env
		_, err := c.CombinedOutput()
		return err
	}
	h.srv.tmuxWatch.add(sess, nil)
	t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })
	h.srv.tmuxWatch.mu.Lock()
	w := h.srv.tmuxWatch.sessToHost[sess.ID]
	h.srv.tmuxWatch.mu.Unlock()
	w.mu.Lock()
	ws := w.sessions["tmux-v2-fb"]
	ws.tracker.panes[corralPane] = &tmuxPaneState{
		instanceID:  ws.tracker.computeInstanceID(srvPID, srvStart, corralPane, corralPID, 1000, corralPID),
		exitTok:     "cdeadbeef12345678",
		serverPID:   srvPID,
		serverStart: srvStart,
		panePID:     corralPID,
		agent:       "codex",
		pid:         corralPID,
		start:       1000,
		status:      herdr.StatusWorking,
		round:       1,
		lastTitle:   "leaked-agent",
		lastCwd:     "/home/dev/sample-project",
	}
	ws.tracker.primed = true
	w.mu.Unlock()

	// Run periodic scan; fallback must record exit_code=7 AND close corralPane,
	// while preserving userPane!
	w.scanOnce(context.Background())

	recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
	if len(recs) != 1 || recs[0].ExitCode == nil || *recs[0].ExitCode != 7 || !recs[0].ExitAbnormal {
		t.Fatalf("expected 1 persisted exit_code=7 record from fallback, got %+v", recs)
	}

	// Verify corralPane was cleaned up while userPane is still preserved!
	lpOut, _ := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{pane_id} #{pane_dead}").CombinedOutput()
	if strings.Contains(string(lpOut), corralPane+" ") {
		t.Fatalf("Item 11: periodic fallback did NOT clean up leaked Corral dead pane %s:\n%s", corralPane, string(lpOut))
	}
	if !strings.Contains(string(lpOut), userPane+" 1") {
		t.Fatalf("Item 11: periodic fallback wrongly deleted user remain-on-exit pane %s:\n%s", userPane, string(lpOut))
	}

	t.Run("empty_status_and_signal_waits_grace_then_records_and_cleans", func(t *testing.T) {
		h2 := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me2 := h2.admin()
		uid2 := int64(me2.do("GET", "/api/me", nil).json()["id"].(float64))
		hid2 := mustCreateTestHost(t, me2, "devbox", "10.0.11.2")

		var clockMu sync.Mutex
		now := exitedTestNow()
		h2.srv.tmuxWatch.nowFn = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		sock2 := filepath.Join(t.TempDir(), "fb-empty.sock")
		sess2 := &term.Session{ID: "tmux-v2-fb2", OwnerID: uid2, HostID: hid2, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess2.SetTmuxIdentity("$1", "910", sock2)
		tr2 := newTmuxSessionTracker()
		tr2.exitedAgentsEnabled = true
		tr2.ownerID, tr2.hostID, tr2.srv = uid2, hid2, h2.srv
		w2 := &tmuxHostWatcher{
			mgr: &h2.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid2, hostID: hid2, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess2.ID: {sess: sess2, tracker: tr2, removed: make(chan struct{})},
			},
		}
		h2.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid2, hostID: hid2, serverKey: "910:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%4", panePID: 914, paneStart: 1000, agent: "claude", title: "stalled-dead",
			cwd: "/home/dev/sample-project", exitTok: "cfeedface11223344", launchedAt: now.UnixMilli(),
		})
		us := "\x1f"
		// Exact build-server symptom: pane_dead=1, status="", signal="", Corral token attached (column 18 = base+7).
		deadField := "1:::cfeedface11223344:914:0:0"
		h2.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			clockMu.Lock()
			curNow := now
			clockMu.Unlock()
			pane := strings.Join([]string{sock2, "910", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%4", "0", "914", "/dev/pts/4", "claude", "/home/dev/sample-project", "1", deadField, "0", "devbox", "1700000000", "stalled-dead"}, us)
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00", curNow.Unix(), pane)), nil
		}
		var cleanedCmds []string
		h2.srv.tmuxWatch.cleanupDeadPanesFn = func(ctx context.Context, client *ssh.Client, cmd string) error {
			cleanedCmds = append(cleanedCmds, cmd)
			return nil
		}

		// Scan 1 (t=0): within grace period -> must NOT prematurely kill pane before tmux sets PANE_STATUSREADY.
		w2.scanOnce(context.Background())
		if len(cleanedCmds) != 0 {
			t.Fatalf("must wait grace period before cleaning dead pane with empty status/signal, got %v", cleanedCmds)
		}

		// Scan 2 (t > grace): grace elapsed -> must record exit_unknown AND run guarded kill-pane cleanup!
		clockMu.Lock()
		now = now.Add(tmuxDeadHookFallbackGrace + time.Second)
		clockMu.Unlock()
		w2.scanOnce(context.Background())

		recs2 := h2.srv.exitedAgents.listForOwner(context.Background(), uid2)
		if len(recs2) != 1 || !recs2[0].ExitAbnormal || recs2[0].FailKind != "exit_unknown" {
			t.Fatalf("expected 1 exit_unknown record after grace period, got %+v", recs2)
		}
		if len(cleanedCmds) != 1 || !strings.Contains(cleanedCmds[0], "kill-pane") {
			t.Fatalf("expected guarded kill-pane cleanup after grace period, got %v", cleanedCmds)
		}
	})
}

// Item 2 (R3-4): After a gateway restart (or herdr service restart), a new live
// process on the same terminal must NOT be overwritten by a persisted crash from
// a previous lifecycle due to cross-lifecycle eventSeq comparison or missing
// herdr service lifecycle in instance identity.
func TestV2_02_R3_4_HerdrRestartDoesNotShowNewProcessAsOldCrash(t *testing.T) {
	t.Run("gateway_restart_new_live_process_not_masked_by_old_seq", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.0.2.1")

		// 1. Live agent on term-r34 crashes with exit_code=7 (eventSeq >= 1).
		h.srv.herdrSocks.setExitScope("herdr-r34-before", uid, hid, "srv-r34", "default")
		h.srv.peers.replaceHerdrFull("herdr-r34-before", uid, hid, "", time.Now(), map[string]livePaneSlot{
			"w1:p1": {has: true, id: peerProcID{pid: 1001, start: 50000}, entry: livePeerEntry{program: "codex", termID: "term-r34", agentSID: "cx-old"}},
		})
		snapOld := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes: []herdr.Pane{{
				ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking,
				TerminalID: "term-r34", AgentSession: &herdr.AgentSessionInfo{Value: "cx-old"},
			}},
		}
		times1 := &agentTimes{at: map[string]agentTime{}}
		s1 := summarize("default", snapOld, times1, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r34-before", &s1)
		c7 := 7
		h.srv.herdrSocks.recordExitEvent(h.srv, "herdr-r34-before", "w1:p1", "term-r34", &c7, "", "")

		var oldInstID string
		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 || recs[0].ExitCode == nil || *recs[0].ExitCode != 7 {
			t.Fatalf("expected 1 persisted exit_code=7 record before restart, got %+v", recs)
		}
		oldInstID = recs[0].InstanceID

		// 2. Restart gateway; new watcher starts with eventSeq=0 and sees a NEW live
		// working process on the same terminal (new PID, new start, new session).
		h.restart()
		h.srv.herdrSocks.setExitScope("herdr-r34-after", uid, hid, "srv-r34", "default")
		h.srv.peers.replaceHerdrFull("herdr-r34-after", uid, hid, "", time.Now(), map[string]livePaneSlot{
			"w1:p1": {has: true, id: peerProcID{pid: 2002, start: 90000}, entry: livePeerEntry{program: "codex", termID: "term-r34", agentSID: "cx-new"}},
		})
		times2 := &agentTimes{at: map[string]agentTime{}}
		for attempt := 0; attempt < 3; attempt++ {
			snapNew := &herdr.Snapshot{
				Workspaces:  []herdr.Workspace{{ID: "w1", Label: "work"}},
				HasEventSeq: true,
				EventSeq:    0,
				Panes: []herdr.Pane{{
					ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking,
					TerminalID: "term-r34", AgentSession: &herdr.AgentSessionInfo{Value: "cx-new"},
				}},
			}
			sum := summarize("default", snapNew, times2, false, true)
			h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r34-after", &sum)
			var liveFound bool
			for _, a := range sum.Workspaces[0].Agents {
				if !a.Exited && a.Status == herdr.StatusWorking && a.Session == "cx-new" && a.InstanceID != oldInstID {
					liveFound = true
				}
				if a.Exited && a.Session == "cx-new" {
					t.Fatalf("R3-4 attempt %d: new live agent session cx-new was overwritten as old crashed instance %+v", attempt, a)
				}
			}
			if !liveFound {
				t.Fatalf("R3-4 attempt %d: expected new live working agent (distinct from %s), got %+v", attempt, oldInstID, sum.Workspaces[0].Agents)
			}
		}
	})

	t.Run("herdr_service_restart_distinct_lifecycle_identity", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.0.2.2")

		// First herdr service lifecycle "boot-A" crashes with exit_code=7 (no PID/session).
		h.srv.herdrSocks.setExitScope("herdr-bootA", uid, hid, "srv-same-sock", "default")
		snapA := &herdr.Snapshot{
			ServerID:   "boot-A",
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes: []herdr.Pane{{
				ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "t1",
			}},
		}
		sumA := summarize("default", snapA, &agentTimes{at: map[string]agentTime{}}, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-bootA", &sumA)
		idA := sumA.Workspaces[0].Agents[0].InstanceID
		c7 := 7
		h.srv.herdrSocks.recordExitEvent(h.srv, "herdr-bootA", "w1:p1", "t1", &c7, "", "")

		// herdr server restarts with a new service lifecycle "boot-B" reusing pane w1:p1 / term t1.
		h.restart()
		h.srv.herdrSocks.setExitScope("herdr-bootB", uid, hid, "srv-same-sock", "default")
		snapB := &herdr.Snapshot{
			ServerID:    "boot-B",
			HasEventSeq: true,
			EventSeq:    0,
			Workspaces:  []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes: []herdr.Pane{{
				ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "t1",
			}},
		}
		sumB := summarize("default", snapB, &agentTimes{at: map[string]agentTime{}}, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-bootB", &sumB)
		var idB string
		for _, a := range sumB.Workspaces[0].Agents {
			if !a.Exited {
				idB = a.InstanceID
			}
		}
		if idB == "" || idB == idA {
			t.Fatalf("R3-4: new herdr service lifecycle boot-B must produce a distinct instance ID from boot-A (%q), got %q (agents=%+v)", idA, idB, sumB.Workspaces[0].Agents)
		}
	})
}

// Item 3 (R3-5 + N10 + N13 + #4 PID reuse): Process identity stability across
// transient /proc loss, Node parent/child launch races, multiple herdr watchers,
// herdr without PID/session, and short-window PID reuse.
func TestV2_03_R3_5_ProcessIdentityStability(t *testing.T) {
	t.Run("tmux_transient_proc_start_missing_no_spurious_exit", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = 1, 1, h.srv
		now := exitedTestNow()
		pane := tmuxPaneRecord{
			SocketPath: "/home/dev/t.sock", ServerPID: "500", ServerStart: "1700000000",
			SessionID: "$1", SessionName: "dev", WindowID: "@1", WindowIndex: 0, WindowName: "main",
			PaneID: "%1", PaneIndex: 0, PanePID: 5001, PaneTTY: "/dev/pts/1", CurrentCmd: "codex", CurrentPath: "/home/dev/sample-project",
		}
		proc := &convoProc{agent: "codex", pid: 5001, start: 12345, sid: "11111111-1111-4111-8111-111111111111", cwd: "/home/dev/sample-project", wrote: now.UnixMilli()}
		matched := map[string]*convoProc{tmuxPaneMatchKey("500", "%1"): proc}

		// Scan 1: normal live working codex.
		res1 := tr.applyScanFull("dev", "$1", "500", "/home/dev/t.sock", []tmuxPaneRecord{pane}, matched, nil, now.Unix(), now, nil, nil, nil, nil)
		var instID string
		for _, a := range res1.summary.Workspaces[0].Agents {
			if !a.Exited {
				instID = a.InstanceID
			}
		}
		if instID == "" {
			t.Fatalf("expected live instanceID on scan 1")
		}

		// Scan 2: /proc transiently misses start -> matched is empty, but pane is still alive with same panePID!
		res2 := tr.applyScanFull("dev", "$1", "500", "/home/dev/t.sock", []tmuxPaneRecord{pane}, map[string]*convoProc{}, nil, now.Unix()+2, now.Add(2*time.Second), nil, nil, nil, nil)
		// Scan 3: /proc recovers.
		res3 := tr.applyScanFull("dev", "$1", "500", "/home/dev/t.sock", []tmuxPaneRecord{pane}, matched, nil, now.Unix()+4, now.Add(4*time.Second), nil, nil, nil, nil)
		_ = res2
		for _, ws := range res3.summary.Workspaces {
			for _, a := range ws.Agents {
				if a.Exited && a.InstanceID == instID {
					t.Fatalf("R3-5: transient /proc miss created spurious exited record for still-live instance %s: %+v", instID, ws.Agents)
				}
			}
		}
		if len(tr.exited) != 0 {
			t.Fatalf("R3-5: expected 0 exited records after transient /proc miss, got %d", len(tr.exited))
		}
	})

	t.Run("node_parent_child_fast_exit_deduplicated_N10", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.0.3.1")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "n10.sock")
		sess := &term.Session{ID: "tmux-v2-n10", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "900", sock)

		us := "\x1f"
		// Scan 1: watcher discovers child codex (pid=605, start=20010) under Node parent panePID=600
		// BEFORE pending token is registered, using the real newline-delimited parseConvoLocate format
		// including procstart (Review #19).
		scan1 := []byte(fmt.Sprintf(
			"hostnow=%d\x00tmuxpanes_v2=%s\x00%s",
			now.Unix(),
			strings.Join([]string{sock, "900", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "600", "/dev/pts/1", "node", "/home/dev/sample-project", "1", "0", "0", "devbox", "1700000000", "codex"}, us),
			convoRec(
				"pid=605",
				"start=20010",
				"procstart=20010",
				"sid=22222222-2222-4222-8222-222222222222",
				"agent=codex",
				"TMUX="+sock+",900,0",
				"TMUX_PANE=%1",
				"tty=/dev/pts/1",
				"cwd=/home/dev/sample-project",
				fmt.Sprintf("wrote=%d", now.UnixMilli()),
			),
		))
		// Scan 2: pane %1 disappeared (only anchor %0 left) AND exit file arrived for Node parent panePID=600 with status=7.
		scan2 := []byte(fmt.Sprintf(
			"hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxexits=v2 caaaabbbbccccdddd 900 1700000000 %%1 600 status=7 signal= ts=%d\n\x00",
			now.Unix()+2,
			strings.Join([]string{sock, "900", "$0", "anchor", "1", "@0", "0", "sh", "1", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us),
			now.Unix()+1,
		))

		var mu sync.Mutex
		payload := scan1
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			mu.Lock()
			p := payload
			mu.Unlock()
			return p, nil
		}
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
		}
		h.srv.tmuxWatch.mu.Lock()
		h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
		h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
		h.srv.tmuxWatch.mu.Unlock()

		w.scanOnce(context.Background())

		// Review #19: explicitly assert scan 1 discovered the Node child codex (pid=605, start=20010, panePID=600)
		// BEFORE scan 2 runs, so deduplication is genuinely exercised.
		w.mu.Lock()
		stAfterScan1 := tr.panes["%1"]
		var gotChildPID, gotChildStart, gotPanePID int64
		var gotChildInst string
		if stAfterScan1 != nil {
			gotChildPID = stAfterScan1.pid
			gotChildStart = stAfterScan1.start
			gotPanePID = stAfterScan1.panePID
			gotChildInst = stAfterScan1.instanceID
		}
		w.mu.Unlock()
		if stAfterScan1 == nil || gotChildPID != 605 || gotChildStart != 20010 || gotPanePID != 600 || gotChildInst == "" {
			t.Fatalf("Review #19: scan 1 did not discover child codex under Node parent: st=%+v", stAfterScan1)
		}

		// Register pending launch for Node parent (panePID=600, paneStart=20000) AFTER scan 1, then exit before scan 2.
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "900:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%1", panePID: 600, paneStart: 20000, agent: "codex", title: "codex",
			cwd: "/home/dev/sample-project", exitTok: "caaaabbbbccccdddd", launchedAt: now.UnixMilli(),
		})
		mu.Lock()
		payload = scan2
		mu.Unlock()
		w.scanOnce(context.Background())

		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 {
			t.Fatalf("R3-5/N10: expected 1 deduplicated exit record for Node parent+child, got %d: %+v", len(recs), recs)
		}
		if recs[0].ExitCode == nil || *recs[0].ExitCode != 7 {
			t.Fatalf("R3-5/N10: expected exit_code=7 on deduplicated record, got %+v", recs[0])
		}
	})

	t.Run("two_herdr_watchers_one_has_proc_single_record", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.0.3.2")

		// Only s-w1 has /proc PID/start in s.peers; s-w2 watches the SAME herdr server without its own /proc cache.
		h.srv.herdrSocks.setServer("herdr-w1", "srv-shared", uid, nil, nil)
		h.srv.herdrSocks.setServer("herdr-w2", "srv-shared", uid, nil, nil)
		h.srv.herdrSocks.setExitScope("herdr-w1", uid, hid, "srv-shared", "default")
		h.srv.herdrSocks.setExitScope("herdr-w2", uid, hid, "srv-shared", "default")
		h.srv.peers.replaceHerdrFull("herdr-w1", uid, hid, "", time.Now(), map[string]livePaneSlot{
			"w1:p1": {has: true, id: peerProcID{pid: 4242, start: 987654}, entry: livePeerEntry{program: "codex", termID: "t-shared", agentSID: "cx-1"}},
		})

		snap := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes: []herdr.Pane{{
				ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking,
				TerminalID: "t-shared", AgentSession: &herdr.AgentSessionInfo{Value: "cx-1"},
			}},
		}
		s1 := summarize("default", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
		s2 := summarize("default", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-w1", &s1)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-w2", &s2)

		id1 := s1.Workspaces[0].Agents[0].InstanceID
		id2 := s2.Workspaces[0].Agents[0].InstanceID
		if id1 != id2 {
			t.Fatalf("R3-5: two herdr watchers for same server produced different instance IDs (%q vs %q)", id1, id2)
		}
		c7 := 7
		h.srv.herdrSocks.recordExitEvent(h.srv, "herdr-w1", "w1:p1", "t-shared", &c7, "", "")
		h.srv.herdrSocks.recordExitEvent(h.srv, "herdr-w2", "w1:p1", "t-shared", &c7, "", "")
		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 {
			t.Fatalf("R3-5: expected 1 central record across two herdr watchers, got %d: %+v", len(recs), recs)
		}
	})

	t.Run("herdr_no_pid_no_session_second_run_not_swallowed_and_N13", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.0.3.3")

		sess := &term.Session{ID: "herdr-v2-nopid", OwnerID: uid, HostID: hid, Persistence: store.PersistHerdr}
		h.srv.herdrSocks.setExitScope(sess.ID, uid, hid, "srv-nopid", "default")
		times := &agentTimes{at: map[string]agentTime{}}

		// Run 1: claude with NO PID and NO AgentSession -> exits with code 7 -> marked seen.
		snapLive := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "t-np"}},
		}
		sum1 := summarize("default", snapLive, times, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, sess.ID, &sum1)
		inst1 := sum1.Workspaces[0].Agents[0].InstanceID
		c7 := 7
		h.srv.herdrSocks.recordExitEvent(h.srv, sess.ID, "w1:p1", "t-np", &c7, "", "")
		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 {
			t.Fatalf("expected 1 exit record for run 1, got %d", len(recs))
		}
		_, marked, _, merr := h.srv.herdrSocks.markExitSeen(h.srv, context.Background(), sess.ID, "w1:p1", inst1, recs[0].Round, "")
		if merr != nil || !marked {
			t.Fatalf("markExitSeen run 1 failed: marked=%v err=%v", marked, merr)
		}

		// Run 2: same terminal runs claude again (still NO PID, NO AgentSession).
		sum2 := summarize("default", snapLive, times, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, sess.ID, &sum2)
		var inst2 string
		for _, a := range sum2.Workspaces[0].Agents {
			if !a.Exited {
				inst2 = a.InstanceID
			}
		}
		if inst2 == "" || inst2 == inst1 {
			t.Fatalf("R3-5/N13: second run without PID/session must get distinct instanceID from exited run 1 (%q), got %q", inst1, inst2)
		}

		// N13: viewing historical run 1 must NOT take run 2's sentDone notification!
		tag := h.srv.paneAlertTag(sess, "w1:p1")
		h.srv.waitAlerts.mu.Lock()
		if h.srv.waitAlerts.sentDone == nil {
			h.srv.waitAlerts.sentDone = map[string]*waitAlert{}
		}
		h.srv.waitAlerts.sentDone[tag] = &waitAlert{agentInstanceID: inst2, session: sess.ID}
		h.srv.waitAlerts.mu.Unlock()
		if took := h.srv.waitAlerts.takeSentDoneForInstance(tag, inst1, true); took != nil {
			t.Fatalf("N13: viewing historical run 1 (%s) wrongly retracted run 2 (%s) notification", inst1, inst2)
		}

		// Run 2 exits with code 8 -> must create a NEW unread abnormal record, NOT swallowed by run 1!
		c8 := 8
		h.srv.herdrSocks.recordExitEvent(h.srv, sess.ID, "w1:p1", "t-np", &c8, "", "")
		recsAfter := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		var found8 bool
		for _, r := range recsAfter {
			if r.InstanceID == inst2 && r.ExitCode != nil && *r.ExitCode == 8 && !r.Seen && r.ExitAbnormal {
				found8 = true
			}
		}
		if !found8 {
			t.Fatalf("R3-5: run 2 exit_code=8 was swallowed by old seen exit_code=7; records=%+v", recsAfter)
		}
	})

	t.Run("pid_reuse_different_start_time_not_merged", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.0.3.4")
		now := exitedTestNow()

		// Review #19: Record Process A as an INFERRED exit (Confidence=exitConfInferred)
		// so findMatchingRecentForPane actually exercises PID/start-time/server matching
		// instead of skipping early on exitConfExplicit.
		instA := exitedAgentInstanceID(h.srv, uid, hid, store.PersistTmux, "100:1700000000", "%1", tmuxProcIdentityKey(777, 50000, 777, 50000))
		h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: instA, Backend: store.PersistTmux,
			ServerKey: "100:1700000000", PaneID: "%1", StablePaneID: "tmux:100:1700000000:%1",
			ProcPID: 777, ProcStart: 50000, PanePID: 777, PaneStart: 50000,
			Agent: "codex", ExitAbnormal: true, FailKind: "exit_unknown", Confidence: exitConfInferred,
			Source: "tmux:inferred", Seq: 1, Round: 1, Seen: false, ExitedAt: now.UnixMilli(),
		})

		// Positive control (Review #19): SAME server, pane, PID, and start time MUST match instA!
		if matchedID, found := h.srv.exitedAgents.findMatchingRecentForPane(uid, hid, store.PersistTmux, "100:1700000000", "%1", 777, 50000, now.UnixMilli()-5000); !found || matchedID != instA {
			t.Fatalf("Review #19: positive control with identical server/pane/PID/start failed to match %s (got found=%v matchedID=%q)", instA, found, matchedID)
		}

		// Process B reuses PID 777 with a DIFFERENT start time (50500) shortly after -> MUST NOT match!
		if matchedID, found := h.srv.exitedAgents.findMatchingRecentForPane(uid, hid, store.PersistTmux, "100:1700000000", "%1", 777, 50500, now.UnixMilli()-5000); found {
			t.Fatalf("R3-5/#4: PID reuse with different start time (50500 vs 50000) wrongly matched old record %s", matchedID)
		}
		// Different tmux server with same panePID & paneID -> MUST NOT match!
		if matchedID, found := h.srv.exitedAgents.findMatchingRecentForPane(uid, hid, store.PersistTmux, "200:1700000500", "%1", 777, 50000, now.UnixMilli()-5000); found {
			t.Fatalf("R3-5/#4: different tmux server wrongly matched old record %s", matchedID)
		}
	})
}

// Item 5 (R3-7): Once exited records exceed the 50-record per-host cap and an
// older seen record is evicted, subsequent herdr snapshots still reporting all
// 51 dead panes must NOT recreate the evicted record as unread with advancing rounds.
func TestV2_05_R3_7_EvictedRecordsNotRecreatedBySubsequentSnapshots(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.0.5.1")

	base := exitedTestNow()
	now := base
	prevNow := exitedNowFn
	exitedNowFn = func() time.Time { return now }
	t.Cleanup(func() { exitedNowFn = prevNow })

	h.srv.herdrSocks.setExitScope("herdr-r37", uid, hid, "srv-r37", "default")
	times := &agentTimes{at: map[string]agentTime{}}

	// Build 51 exited panes: pane 0 is abnormal exit_code=7 (which we mark seen),
	// panes 1..50 are abnormal exit_code=1 (unseen) so pane 0 is the exact eviction target.
	c7 := 7
	c1 := 1
	panes := make([]herdr.Pane, 51)
	for i := 0; i < 51; i++ {
		code := &c1
		if i == 0 {
			code = &c7
		}
		panes[i] = herdr.Pane{
			ID: fmt.Sprintf("w1:p%d", i), WorkspaceID: "w1",
			Agent: "codex", AgentStatus: "exited", Exited: true, ExitCode: code,
			TerminalID: fmt.Sprintf("t-r37-%02d", i),
		}
	}

	// First snapshot with just pane 0 so we can mark it seen cleanly.
	snap0 := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}}, Panes: panes[:1]}
	sum0 := summarize("default", snap0, times, false, true)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r37", &sum0)
	inst0 := sum0.Workspaces[0].Agents[0].InstanceID
	round0 := sum0.Workspaces[0].Agents[0].Round
	if _, marked, _, err := h.srv.herdrSocks.markExitSeen(h.srv, context.Background(), "herdr-r37", "w1:p0", inst0, round0, ""); err != nil || !marked {
		t.Fatalf("mark pane 0 seen failed: marked=%v err=%v", marked, err)
	}

	// Now feed all 51 dead panes across 3 consecutive snapshots!
	var maxRoundAfter1 int64
	for scan := 1; scan <= 3; scan++ {
		now = base.Add(time.Duration(scan) * time.Second)
		snapAll := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}}, Panes: panes}
		sum := summarize("default", snapAll, times, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r37", &sum)

		central := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(central) > exitedAgentMaxPerHost {
			t.Fatalf("scan %d: central records = %d > %d", scan, len(central), exitedAgentMaxPerHost)
		}
		var sumCount int
		var maxRound int64
		for _, ws := range sum.Workspaces {
			for _, a := range ws.Agents {
				if a.Exited {
					sumCount++
					if a.InstanceID == inst0 {
						t.Fatalf("R3-7 scan %d: evicted seen record %s reappeared in summary (status=%s round=%d)", scan, inst0, a.Status, a.Round)
					}
					if a.Round > maxRound {
						maxRound = a.Round
					}
				}
			}
		}
		if sumCount > exitedAgentMaxPerHost {
			t.Fatalf("scan %d: summary exited count = %d > %d", scan, sumCount, exitedAgentMaxPerHost)
		}
		for _, r := range central {
			if r.InstanceID == inst0 {
				t.Fatalf("R3-7 scan %d: evicted seen record %s reappeared in central manager (seen=%v round=%d)", scan, inst0, r.Seen, r.Round)
			}
		}
		if scan == 1 {
			maxRoundAfter1 = maxRound
		} else if maxRound > maxRoundAfter1 {
			t.Fatalf("R3-7 scan %d: rounds kept advancing (%d -> %d) due to eviction/recreation loop", scan, maxRoundAfter1, maxRound)
		}
	}
}

// Item 4 (R3-6): Entering the dead-pane branch in tmux must allocate a fresh
// monotonic round and reset seenRound, so a stale /seen request for the prior
// live turn (or an already-viewed live turn) can NEVER clear a brand-new crash.
func TestV2_04_R3_6_StaleSeenDoesNotClearNewDeadPaneCrash(t *testing.T) {
	for _, preSeen := range []bool{false, true} {
		name := "unseen_live_turn"
		if preSeen {
			name = "already_seen_live_turn"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
			me := h.admin()
			uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
			hid := mustCreateTestHost(t, me, "devbox", "10.0.4.1")
			now := exitedTestNow()
			sock := filepath.Join(t.TempDir(), "r36.sock")

			sess := &term.Session{ID: "tmux-v2-r36", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
			sess.SetTmuxIdentity("$1", "600", sock)
			tr := newTmuxSessionTracker()
			tr.exitedAgentsEnabled = true
			tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
			tr.sessionID = "$1"
			tr.serverPID = "600"
			tr.socketPath = sock

			w := &tmuxHostWatcher{
				mgr: &h.srv.tmuxWatch,
				key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
				sessions: map[string]*tmuxWatchedSession{
					sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
				},
			}
			h.srv.tmuxWatch.mu.Lock()
			if h.srv.tmuxWatch.hosts == nil {
				h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{}
			}
			if h.srv.tmuxWatch.sessToHost == nil {
				h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{}
			}
			h.srv.tmuxWatch.hosts[w.key] = w
			h.srv.tmuxWatch.sessToHost[sess.ID] = w
			h.srv.tmuxWatch.mu.Unlock()

			alloc := func(srv, pane string) int64 {
				w.physRoundSeq++
				return w.physRoundSeq
			}

			livePane := tmuxPaneRecord{
				SocketPath: sock, ServerPID: "600", ServerStart: "1700000000",
				SessionID: "$1", SessionName: "dev", WindowID: "@1", WindowIndex: 0, WindowName: "main",
				PaneID: "%1", PaneIndex: 0, PanePID: 6001, PaneTTY: "/dev/pts/1", CurrentCmd: "codex", CurrentPath: "/home/dev/sample-project",
			}
			procWorking := &convoProc{agent: "claude", pid: 6001, start: 10000, sid: "33333333-3333-4333-8333-333333333333", cwd: "/home/dev/sample-project", wrote: now.UnixMilli()}
			procIdle := &convoProc{agent: "claude", pid: 6001, start: 10000, sid: "33333333-3333-4333-8333-333333333333", cwd: "/home/dev/sample-project", wrote: now.Add(-time.Minute).UnixMilli()}

			// Scan 1: working -> Scan 2: live turn completes (status=done, round=liveRound).
			tr.applyScanFull("dev", "$1", "600", sock, []tmuxPaneRecord{livePane}, map[string]*convoProc{tmuxPaneMatchKey("600", "%1"): procWorking}, nil, now.UnixMilli(), now, alloc, nil, nil, nil)
			tr.applyScanFull("dev", "$1", "600", sock, []tmuxPaneRecord{livePane}, map[string]*convoProc{tmuxPaneMatchKey("600", "%1"): procIdle}, nil, now.Add(20*time.Second).UnixMilli(), now.Add(20*time.Second), alloc, nil, nil, nil)

			liveState := tr.panes["%1"]
			if liveState == nil || liveState.status != herdr.StatusDone {
				t.Fatalf("expected live pane done before crash, got %+v", liveState)
			}
			liveRound := liveState.round
			instID := liveState.instanceID

			if preSeen {
				if _, changed := tr.markSeenInst("%1", instID); !changed {
					t.Fatalf("failed to mark live turn seen")
				}
			}

			// Scan 3: pane becomes dead with exit code 7!
			c7 := 7
			deadPane := livePane
			deadPane.PaneDead = true
			deadPane.DeadStatus = &c7
			resDead := tr.applyScanFull("dev", "$1", "600", sock, []tmuxPaneRecord{deadPane}, map[string]*convoProc{}, nil, now.Unix()+25, now.Add(25*time.Second), alloc, nil, nil, nil)
			if len(resDead.exitedPersists) != 1 {
				t.Fatalf("expected 1 exited persist from dead pane, got %d", len(resDead.exitedPersists))
			}
			ex := tr.exited[instID]
			if ex == nil {
				t.Fatalf("expected exited record for %s", instID)
			}
			if ex.round <= liveRound {
				t.Fatalf("R3-6: dead-pane crash reused live turn round=%d (must allocate round > %d)", ex.round, liveRound)
			}
			if ex.seen || ex.status != herdr.StatusDone {
				t.Fatalf("R3-6: new dead-pane crash must start unseen/done, got seen=%v status=%s round=%d", ex.seen, ex.status, ex.round)
			}

			// Stale /seen request carrying the OLD live turn round MUST be rejected!
			marked, _, _, err := h.srv.tmuxWatch.markSeenRoundInst(context.Background(), sess, "%1", liveRound, "", instID)
			if err != nil {
				t.Fatal(err)
			}
			if marked {
				t.Fatalf("R3-6: stale /seen for live round=%d wrongly cleared new dead-pane crash round=%d", liveRound, ex.round)
			}
			if ex.seen || ex.status != herdr.StatusDone {
				t.Fatalf("R3-6: crash state mutated by stale /seen: seen=%v status=%s", ex.seen, ex.status)
			}

			// Matching /seen with the new crash round MUST succeed!
			marked2, _, _, err := h.srv.tmuxWatch.markSeenRoundInst(context.Background(), sess, "%1", ex.round, "", instID)
			if err != nil || !marked2 || !ex.seen || ex.status != herdr.StatusIdle {
				t.Fatalf("expected matching /seen (round=%d) to mark crash seen, got marked=%v err=%v seen=%v status=%s", ex.round, marked2, err, ex.seen, ex.status)
			}
		})
	}
}

// Item 10 (#6, #9, #11, #12):
//   - #6: initial preload must NOT overwrite concurrent seen/unread updates;
//   - #9: scan must still process exit files when tmux server vanished, and a new
//     server reusing %0 must NOT block processing an old server's pending file;
//   - #11: after gateway restart, tracker restores pending token and late exit file
//     upgrades BOTH central record AND watcher summary from exit_unknown;
//   - #12: unresolved session ID or failed tmux probe must be treated as "unknown",
//     never as "exited".
func TestV2_10_PreloadServerLossRecoveryAndProbeSafety(t *testing.T) {
	t.Run("preload_does_not_overwrite_concurrent_seen_#6", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.0.10.1")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "n6.sock")
		serverKey := tmuxSeenServerKey("devbox", sock, "700")
		instID := exitedAgentInstanceID(h.srv, uid, hid, store.PersistTmux, "700:1700000000", "%2", "proc:7002:10000")
		c7 := 7
		h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: instID, Backend: store.PersistTmux,
			ServerKey: serverKey, MuxSession: "dev", SessionID: "$1", PaneID: "%2",
			StablePaneID: "tmux:700:1700000000:%2", ProcPID: 7002, ProcStart: 10000, PanePID: 7002,
			WorkspaceID: "@1", WorkspaceLabel: "main", Agent: "codex",
			ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7", Confidence: exitConfExplicit,
			Source: "tmux:hook", Seq: 1, Round: 2, Seen: false, ExitedAt: now.UnixMilli(),
		})

		sess := &term.Session{ID: "tmux-v2-n6", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "700", sock)
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
		}
		h.srv.tmuxWatch.mu.Lock()
		h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
		h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
		h.srv.tmuxWatch.mu.Unlock()

		us := "\x1f"
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			pane := strings.Join([]string{sock, "700", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "7001", "/dev/pts/1", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us)
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00", now.Unix(), pane)), nil
		}

		// Right after scanOnce preloads {round:2, seen:false} and before it applies
		// under w.mu, concurrently mark seen (round=2, seen=true) and then unread (round=3, seen=false)
		// or simply mark seen (round=2, seen=true)!
		called := false
		h.srv.tmuxWatch.beforeScanApply = func() {
			if called {
				return
			}
			called = true
			marked, rec, err := h.srv.exitedAgents.markSeen(context.Background(), uid, hid, instID, 2, "")
			if err != nil || !marked || rec == nil {
				t.Errorf("concurrent markSeen failed: marked=%v err=%v", marked, err)
				return
			}
			h.srv.syncExitedRecordStateToWatchers(uid, *rec)
		}

		w.scanOnce(context.Background())

		ex := tr.exited[instID]
		if ex == nil {
			t.Fatalf("expected preloaded exited record %s in tracker", instID)
		}
		if !ex.seen || ex.status != herdr.StatusIdle {
			t.Fatalf("#6: initial preload overwrote concurrent seen update! got seen=%v status=%s round=%d", ex.seen, ex.status, ex.round)
		}
	})

	t.Run("server_disappeared_and_new_server_reusing_pane0_#9", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.0.10.2")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "n9.sock")

		sess := &term.Session{ID: "tmux-v2-n9", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$0", "700", sock)
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
		}
		h.srv.tmuxWatch.mu.Lock()
		h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
		h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
		h.srv.tmuxWatch.mu.Unlock()

		// Case 1: tmux server vanished (tmuxpanes_err=failed) while exit file arrived!
		tok1 := "c9999000011112222"
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "700:1700000000", muxSession: "dev", sessionID: "$0",
			paneID: "%0", panePID: 701, paneStart: 1000, agent: "codex", title: "solo",
			cwd: "/home/dev/sample-project", exitTok: tok1, launchedAt: now.UnixMilli(),
		})
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_err=failed\x00tmuxexits=v2 %s 700 1700000000 %%0 701 status=7 signal= ts=%d\n\x00", now.Unix(), tok1, now.Unix())), nil
		}
		w.scanOnce(context.Background())

		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 || recs[0].ExitCode == nil || *recs[0].ExitCode != 7 {
			t.Fatalf("#9 (server vanished): expected exit_code=7 recorded despite tmuxpanes_err=failed, got %+v", recs)
		}

		// Case 2: New tmux server (800:1700000900) started and reused %0 (live!),
		// while old server (700:1700000000) pending exit file for %0 arrives!
		tok2 := "c9999000033334444"
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "700:1700000000", muxSession: "old", sessionID: "$0",
			paneID: "%0", panePID: 702, paneStart: 2000, agent: "claude", title: "old-run",
			cwd: "/home/dev/sample-project", exitTok: tok2, launchedAt: now.UnixMilli(),
		})
		us := "\x1f"
		newServerPane0 := strings.Join([]string{sock, "800", "$0", "fresh", "1", "@0", "0", "sh", "1", "0", "0", "%0", "0", "801", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000900", "sh"}, us)
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxexits=v2 %s 700 1700000000 %%0 702 status=9 signal= ts=%d\n\x00", now.Unix(), newServerPane0, tok2, now.Unix())), nil
		}
		w.scanOnce(context.Background())

		recs2 := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		var found9 bool
		for _, r := range recs2 {
			if r.ExitCode != nil && *r.ExitCode == 9 {
				found9 = true
			}
		}
		if !found9 {
			t.Fatalf("#9 (new server reusing %%0): old server exit file was blocked by new server's %%0; recs=%+v", recs2)
		}
	})

	t.Run("restored_tracker_gets_token_and_upgrades_summary_#11", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.0.10.3")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "n11.sock")
		tok := "c1111aaaa2222bbbb"
		serverKey := tmuxSeenServerKey("devbox", sock, "750")
		instID := exitedAgentInstanceID(h.srv, uid, hid, store.PersistTmux, "750:1700000000", "%5", "proc:755:10000")

		// Seed inferred exit_unknown + pending launch (simulating close-callback before restart).
		h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: instID, Backend: store.PersistTmux,
			ServerKey: serverKey, MuxSession: "dev", SessionID: "$1", PaneID: "%5",
			StablePaneID: "tmux:750:1700000000:%5", ProcPID: 755, ProcStart: 10000, PanePID: 755,
			WorkspaceID: "@1", WorkspaceLabel: "main", Agent: "codex",
			ExitAbnormal: true, FailKind: "exit_unknown", Confidence: exitConfInferred,
			Source: "tmux:session_exit", Seq: 1, Round: 1, Seen: false, ExitedAt: now.UnixMilli(),
		})
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "750:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%5", panePID: 755, paneStart: 10000, agent: "codex", title: "late",
			cwd: "/home/dev/sample-project", exitTok: tok, instanceID: instID, launchedAt: now.UnixMilli(), inferredAt: now.UnixMilli(),
		})

		// Restart gateway!
		h.restart()

		sess := &term.Session{ID: "tmux-v2-n11", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "750", sock)
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
		}
		h.srv.tmuxWatch.mu.Lock()
		h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
		h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
		h.srv.tmuxWatch.mu.Unlock()

		us := "\x1f"
		anchorPane := strings.Join([]string{sock, "750", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "751", "/dev/pts/1", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us)
		// Scan 1: preload occurs, late exit file arrives with status=7!
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxexits=v2 %s 750 1700000000 %%5 755 status=7 signal= ts=%d\n\x00", now.Unix()+2, anchorPane, tok, now.Unix()+1)), nil
		}
		w.scanOnce(context.Background())
		// Scan 2: subsequent normal scan without exit file.
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00", now.Unix()+4, anchorPane)), nil
		}
		w.scanOnce(context.Background())

		ex := tr.exited[instID]
		if ex == nil || ex.exitCode == nil || *ex.exitCode != 7 || ex.failed != "exit_code:7" {
			t.Fatalf("#11: restored tracker summary did NOT upgrade from exit_unknown to exit_code:7: %+v", ex)
		}
	})

	t.Run("unresolved_sid_or_failed_probe_never_marks_exited_#12", func(t *testing.T) {
		// Part 1: empty sid must STILL probe list-panes -a!
		cmdEmptySID := tmuxCheckLiveAndReadExitTokensCommand("/home/dev/t.sock", "", nil, nil)
		if !strings.Contains(cmdEmptySID, "list-panes -a") {
			t.Fatalf("#12: empty sid skipped list-panes -a probe:\n%s", cmdEmptySID)
		}
		// Part 2: when tmux binary fails with non-server-gone error (e.g. missing binary / permission denied),
		// command MUST NOT emit tmuxlive_ok=1!
		// Review #19: place the spy inside isolated $HOME/.local/bin so agentExtraPathSh
		// always resolves it ahead of /usr/bin/tmux regardless of login shell PATH ordering,
		// and explicitly assert the spy was invoked.
		fakeHome := t.TempDir()
		fakeBin := filepath.Join(fakeHome, ".local", "bin")
		if err := os.MkdirAll(fakeBin, 0o755); err != nil {
			t.Fatal(err)
		}
		spyLog := filepath.Join(fakeHome, "tmux-spy.log")
		brokenTmux := filepath.Join(fakeBin, "tmux")
		spyScript := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\necho 'permission denied' >&2\nexit 1\n", spyLog)
		if err := os.WriteFile(brokenTmux, []byte(spyScript), 0o755); err != nil {
			t.Fatal(err)
		}
		cmdProbe := tmuxCheckLiveAndReadExitTokensCommand(filepath.Join(fakeHome, "s.sock"), "$1", nil, nil)
		run := exec.Command("/bin/sh", "-c", cmdProbe)
		run.Env = []string{"PATH=" + fakeBin + ":/usr/bin:/bin", "HOME=" + fakeHome, "SHELL=/bin/sh"}
		out, _ := run.CombinedOutput()
		logBytes, _ := os.ReadFile(spyLog)
		if len(strings.TrimSpace(string(logBytes))) == 0 {
			t.Fatalf("Review #19: fake tmux spy at %s was never invoked! out=%q", brokenTmux, string(out))
		}
		if strings.Contains(string(out), "tmuxlive_ok=1") {
			t.Fatalf("#12: failed tmux probe ('permission denied') wrongly emitted tmuxlive_ok=1:\n%s", string(out))
		}
	})
}
