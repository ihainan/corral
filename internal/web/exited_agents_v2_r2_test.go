package web

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// Review R1 #9: Cleanup command must evaluate dead/pid/ownership/starting and
// kill-pane atomically inside tmux (if-shell -F), never killing a pane respawned
// between check and kill or clearing the new pane's options/hooks.
func TestR2_09_CleanupAtomicNeverKillsRespawnedLivePane(t *testing.T) {
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	sockDir := mkV2TmuxDir(t)
	sockPath := filepath.Join(sockDir, "r2-09.sock")
	baseDir := t.TempDir()
	fakeHome := filepath.Join(baseDir, "home")
	fakeBin := filepath.Join(fakeHome, ".local", "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"HOME=" + fakeHome,
		"PATH=" + fakeBin + ":/usr/local/bin:/usr/bin:/bin",
		"SHELL=/bin/sh",
	}
	startRound3IsolatedTmuxServer(t, sockPath, env)

	const tok = "c9000111122223333"
	mk := exec.Command(realTmux, "-S", sockPath,
		"new-session", "-d", "-P", "-F", "#{session_id} #{pane_id} #{pane_pid}", "-s", "r2-atomic",
		"/bin/sh", "-c", "exit 7",
		";", "set-option", "-p", "@corral_exit_tok", tok,
		";", "set-option", "-pF", "@corral_orig_pid", "#{pane_pid}",
		";", "set-option", "-p", "remain-on-exit", "on")
	mk.Env = env
	out, err := mk.CombinedOutput()
	if err != nil {
		t.Fatalf("create dead pane: %v\n%s", err, out)
	}
	f := strings.Fields(strings.TrimSpace(string(out)))
	paneID := f[1]
	var origPID int64
	fmt.Sscanf(f[2], "%d", &origPID)

	// Wait deterministically until pane is dead=1 with status=7.
	deadWait := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadWait) {
		po, _ := exec.Command(realTmux, "-S", sockPath, "list-panes", "-a", "-F", "#{pane_id} #{pane_dead} #{pane_dead_status}").CombinedOutput()
		if strings.Contains(string(po), paneID+" 1 7") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Build a tmux spy in $HOME/.local/bin that logs every invocation. If the
	// cleanup script separates check (display-message) from kill-pane, the spy
	// respawns the pane right after display-message succeeds, reproducing the race.
	// Also test atomic refusal when the pane has already been respawned before
	// the single if-shell -F runs: new live process + its custom option/hook must survive.
	spyLog := filepath.Join(baseDir, "tmux-spy.log")
	respawnedFlag := filepath.Join(baseDir, "respawned")
	spyScript := fmt.Sprintf(`#!/bin/sh
echo "$*" >> %q
if printf '%%s' "$*" | grep -q "display-message" && [ ! -f %q ]; then
  out=$(%q "$@")
  rc=$?
  : > %q
  %q -S %q respawn-pane -k -t %q /bin/sh -c 'sleep 30' >/dev/null 2>&1
  %q -S %q set-option -p -t %q @user_keep live_ok >/dev/null 2>&1
  printf '%%s\n' "$out"
  exit $rc
fi
exec %q "$@"
`, spyLog, respawnedFlag, realTmux, respawnedFlag, realTmux, sockPath, paneID, realTmux, sockPath, paneID, realTmux)
	if err := os.WriteFile(filepath.Join(fakeBin, "tmux"), []byte(spyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	cleanCmd := tmuxCleanupLeakedDeadPanesCommand(sockPath, []tmuxLeakedDeadPane{{
		PaneID:  paneID,
		PanePID: origPID,
		ExitTok: tok,
	}})
	if cleanCmd == "" {
		t.Fatal("expected non-empty cleanup command")
	}
	// Verify cleanup command does NOT split check (display-message) and kill-pane across commands.
	if strings.Contains(cleanCmd, "display-message") {
		t.Fatalf("Review #9: cleanup command still uses separate display-message check before kill-pane:\n%s", cleanCmd)
	}

	// Respawn the pane into a new live process with a custom user option/hook BEFORE
	// running cleanCmd, then run cleanCmd through the spy and verify BOTH the spy
	// ran AND the live respawned pane + its options/hooks are completely untouched!
	if ro, rerr := exec.Command(realTmux, "-S", sockPath,
		"respawn-pane", "-k", "-t", paneID, "/bin/sh", "-c", "sleep 30",
		";", "set-option", "-p", "-t", paneID, "@user_keep", "live_ok",
		";", "set-hook", "-p", "-t", paneID, "pane-died", "display-message kept").CombinedOutput(); rerr != nil {
		t.Fatalf("respawn-pane failed: %v\n%s", rerr, ro)
	}
	run := exec.Command("/bin/sh", "-c", cleanCmd)
	run.Env = env
	if co, cerr := run.CombinedOutput(); cerr != nil {
		t.Fatalf("cleanup command failed: %v\n%s", cerr, co)
	}
	logBytes, err := os.ReadFile(spyLog)
	if err != nil || len(logBytes) == 0 {
		t.Fatalf("expected tmux spy to be invoked, got err=%v log=%q", err, string(logBytes))
	}
	chk, _ := exec.Command(realTmux, "-S", sockPath, "display-message", "-p", "-t", paneID, "#{pane_dead} #{@user_keep} #{pane_pid}").CombinedOutput()
	got := strings.TrimSpace(string(chk))
	if !strings.HasPrefix(got, "0 live_ok ") {
		t.Fatalf("Review #9: cleanup harmed respawned live pane or wiped its options: %q", got)
	}
	hk, _ := exec.Command(realTmux, "-S", sockPath, "show-hooks", "-p", "-t", paneID, "pane-died").CombinedOutput()
	if !strings.Contains(string(hk), "kept") {
		t.Fatalf("Review #9: cleanup cleared respawned pane's pane-died hook: %q", string(hk))
	}
}

// Review R1 #10: A pane respawned to a different PID (or missing @corral_orig_pid)
// must NEVER attribute its death to the old tracked agent AND must NEVER be cleaned up.
func TestR2_10_RespawnedPaneNotAttributedToOldAgentAndNotCleaned(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.20.10.1")
	now := exitedTestNow()
	sock := filepath.Join(t.TempDir(), "r2-10.sock")

	sess := &term.Session{ID: "tmux-r2-10", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
	sess.SetTmuxIdentity("$1", "900", sock)
	tr := newTmuxSessionTracker()
	tr.exitedAgentsEnabled = true
	tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
	tr.serverPID = "900"
	tr.serverStart = "1700000000"
	tr.sessionID = "$1"
	tr.sessionName = "dev"
	tr.primed = true
	oldInst := tr.computeInstanceID("900", "1700000000", "%1", 605, 20010, 600)
	tr.panes["%1"] = &tmuxPaneState{
		instanceID:  oldInst,
		exitTok:     "c1010101010101010",
		serverPID:   "900",
		serverStart: "1700000000",
		panePID:     600,
		agent:       "codex",
		pid:         605,
		start:       20010,
		status:      herdr.StatusWorking,
		round:       1,
		lastTitle:   "old-codex",
		lastCwd:     "/home/dev/sample-project",
	}

	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch,
		key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
		sessions: map[string]*tmuxWatchedSession{
			sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
		},
	}
	h.srv.tmuxWatch.nowFn = func() time.Time { return now }
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()

	us := "\x1f"
	// Respawned pane PID 701 died with exit code 9 while stale Corral token & orig_pid=600 remain.
	// Also include %2 with missing @corral_orig_pid=0 to confirm missing orig_pid is never matched.
	deadField1 := "1:9::c1010101010101010:600:0:0"
	deadField2 := "1:9::c2020202020202020:0:0:0"
	pane1 := strings.Join([]string{sock, "900", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "701", "/dev/pts/1", "sh", "/home/dev/sample-project", "1", deadField1, "0", "devbox", "1700000000", "respawned"}, us)
	pane2 := strings.Join([]string{sock, "900", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%2", "1", "702", "/dev/pts/2", "sh", "/home/dev/sample-project", "0", deadField2, "0", "devbox", "1700000000", "no-orig"}, us)
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
		return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\n%s\x00", now.Unix(), pane1, pane2)), nil
	}
	var cleanedCmds []string
	h.srv.tmuxWatch.cleanupDeadPanesFn = func(ctx context.Context, client *ssh.Client, cmd string) error {
		cleanedCmds = append(cleanedCmds, cmd)
		return nil
	}

	w.scanOnce(context.Background())

	if len(cleanedCmds) != 0 {
		t.Fatalf("Review #10: must NOT clean up respawned (%s) or missing-orig-pid (%s) panes, got cleanup cmds: %v", "%1", "%2", cleanedCmds)
	}
	for _, r := range h.srv.exitedAgents.listForOwner(context.Background(), uid) {
		if r.InstanceID == oldInst && r.ExitCode != nil && *r.ExitCode == 9 {
			t.Fatalf("Review #10: respawned PID 701's exit_code=9 was misattributed to old child 605 instance %s: %+v", oldInst, r)
		}
	}
}

// Review R1 #11: Fallback cleanup must NEVER run unless the corresponding exit
// instance is positively confirmed persisted in SQLite.
func TestR2_11_FallbackCleanupRequiresPositivePersistenceConfirmation(t *testing.T) {
	t.Run("sqlite_failure_blocks_cleanup_even_with_exit_file", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.20.11.1")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "r2-11a.sock")
		const tok = "c11a11a11a11a11a1"

		sess := &term.Session{ID: "tmux-r2-11a", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "910", sock)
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
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "910:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%1", panePID: 911, paneStart: 1000, agent: "codex", title: "fail-persist",
			cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: now.UnixMilli(),
		})
		// Pre-load exitedAgents so ensureLoadedLocked succeeded before we close SQLite.
		_ = h.srv.exitedAgents.listForOwner(context.Background(), uid)
		// Break SQLite so recordExit fails to persist (unpersisted=true).
		_ = h.srv.store.Close()

		us := "\x1f"
		deadField := fmt.Sprintf("1:7::%s:911:0:0", tok)
		pane := strings.Join([]string{sock, "910", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "911", "/dev/pts/1", "codex", "/home/dev/sample-project", "1", deadField, "0", "devbox", "1700000000", "fail-persist"}, us)
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxexits=v2 %s 910 1700000000 %%1 911 status=7 signal= ts=%d\n\x00", now.Unix(), pane, tok, now.Unix())), nil
		}
		var cleanedCmds []string
		h.srv.tmuxWatch.cleanupDeadPanesFn = func(ctx context.Context, client *ssh.Client, cmd string) error {
			cleanedCmds = append(cleanedCmds, cmd)
			return nil
		}
		w.pendingLoaded = true
		w.scanOnce(context.Background())

		if len(cleanedCmds) != 0 {
			t.Fatalf("Review #11: cleaned up dead pane even though SQLite persistence failed! cmds=%v", cleanedCmds)
		}
	})

	t.Run("unmatched_corral_dead_pane_with_no_record_blocks_cleanup", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.20.11.2")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "r2-11b.sock")

		sess := &term.Session{ID: "tmux-r2-11b", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "912", sock)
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
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }

		us := "\x1f"
		// Dead pane with @corral_exit_tok but NO matching pending launch and NO tracked pane!
		deadField := "1:7::c11b11b11b11b11b1:913:0:0"
		pane := strings.Join([]string{sock, "912", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "913", "/dev/pts/1", "codex", "/home/dev/sample-project", "1", deadField, "0", "devbox", "1700000000", "orphan"}, us)
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00", now.Unix(), pane)), nil
		}
		var cleanedCmds []string
		h.srv.tmuxWatch.cleanupDeadPanesFn = func(ctx context.Context, client *ssh.Client, cmd string) error {
			cleanedCmds = append(cleanedCmds, cmd)
			return nil
		}
		w.pendingLoaded = true
		w.scanOnce(context.Background())

		if len(cleanedCmds) != 0 {
			t.Fatalf("Review #11: cleaned up orphan dead pane with zero exit records saved! cmds=%v", cleanedCmds)
		}
	})
}

// Review R1 #12: @corral_start_until is computed on the remote host's clock, so
// startup protection must compare against remote hostnow (and preserve protection
// when hostnow is absent), never the gateway's local clock.
func TestR2_12_StartupGuardUsesRemoteHostClockNotGatewayClock(t *testing.T) {
	for _, tc := range []struct {
		name         string
		hostNowDelta int64 // seconds relative to gateway now; 0 means omit hostnow
		omitHostNow  bool
	}{
		{"remote_clock_120s_behind_gateway", -120, false},
		{"missing_remote_hostnow_preserves_protection", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
			me := h.admin()
			uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
			hid := mustCreateTestHost(t, me, "devbox", "10.20.12.1")
			gwNow := exitedTestNow()
			remoteNowSec := gwNow.Unix() + tc.hostNowDelta
			startUntil := remoteNowSec + 20 // 20s in remote future, but 100s in gateway past!
			if tc.omitHostNow {
				// Even if @corral_start_until appears past gateway clock, missing hostnow must keep protection!
				startUntil = gwNow.Unix() - 10
			}
			sock := filepath.Join(t.TempDir(), "r2-12.sock")
			const tok = "c1212121212121212"

			sess := &term.Session{ID: "tmux-r2-12", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
			sess.SetTmuxIdentity("$1", "920", sock)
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
			h.srv.tmuxWatch.nowFn = func() time.Time { return gwNow }
			h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
				ownerID: uid, hostID: hid, serverKey: "920:1700000000", muxSession: "dev", sessionID: "$1",
				paneID: "%1", panePID: 921, paneStart: 1000, agent: "codex", title: "starting-agent",
				cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: gwNow.UnixMilli(),
			})

			us := "\x1f"
			deadField := fmt.Sprintf("1:7::%s:921:1:%d", tok, startUntil)
			pane := strings.Join([]string{sock, "920", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "921", "/dev/pts/1", "codex", "/home/dev/sample-project", "1", deadField, "0", "devbox", "1700000000", "starting-agent"}, us)
			h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
				if tc.omitHostNow {
					return []byte(fmt.Sprintf("tmuxpanes_v2=%s\x00", pane)), nil
				}
				return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00", remoteNowSec, pane)), nil
			}
			var cleanedCmds []string
			h.srv.tmuxWatch.cleanupDeadPanesFn = func(ctx context.Context, client *ssh.Client, cmd string) error {
				cleanedCmds = append(cleanedCmds, cmd)
				return nil
			}
			w.pendingLoaded = true
			w.scanOnce(context.Background())

			if len(cleanedCmds) != 0 {
				t.Fatalf("Review #12 (%s): cleaned up pane while still within remote startup window! cmds=%v", tc.name, cleanedCmds)
			}
		})
	}
}

// Review R1 #3: Same-scan upgrade of an inferred normal exit (idle -> pane gone)
// to an explicit abnormal exit (exit_code=7 from token file) must bump round
// and flip watcher summary to unseen (status=done), not leave watcher summary seen!
func TestR2_03_SameScanNormalToAbnormalUpgradeSyncsWatcherUnseen(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.20.3.1")
	now := exitedTestNow()
	sock := filepath.Join(t.TempDir(), "r2-03.sock")
	const tok = "c0303030303030303"

	sess := &term.Session{ID: "tmux-r2-03", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
	sess.SetTmuxIdentity("$1", "930", sock)
	tr := newTmuxSessionTracker()
	tr.exitedAgentsEnabled = true
	tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
	tr.serverPID = "930"
	tr.serverStart = "1700000000"
	tr.sessionID = "$1"
	tr.sessionName = "dev"
	tr.primed = true
	childInst := tr.computeInstanceID("930", "1700000000", "%1", 605, 20010, 600)
	tr.panes["%1"] = &tmuxPaneState{
		instanceID:  childInst,
		serverPID:   "930",
		serverStart: "1700000000",
		panePID:     600,
		agent:       "codex",
		pid:         605,
		start:       20010,
		status:      herdr.StatusIdle, // idle -> inferred exit on pane disappearance is NORMAL (seen=true, round=1)!
		round:       1,
		seenRound:   1,
		lastTitle:   "idle-codex",
		lastCwd:     "/home/dev/sample-project",
	}

	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch,
		key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
		sessions: map[string]*tmuxWatchedSession{
			sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
		},
	}
	h.srv.tmuxWatch.nowFn = func() time.Time { return now }
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()

	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "930:1700000000", muxSession: "dev", sessionID: "$1",
		paneID: "%1", panePID: 600, paneStart: 20000, agent: "codex", title: "idle-codex",
		cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: now.UnixMilli(),
	})

	us := "\x1f"
	anchorPane := strings.Join([]string{sock, "930", "$0", "anchor", "1", "@0", "0", "sh", "1", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us)
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
		return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxexits=v2 %s 930 1700000000 %%1 600 status=7 signal= ts=%d\n\x00", now.Unix()+2, anchorPane, tok, now.Unix()+1)), nil
	}
	w.pendingLoaded = true
	w.scanOnce(context.Background())

	recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
	if len(recs) != 1 || recs[0].ExitCode == nil || *recs[0].ExitCode != 7 || recs[0].Seen {
		t.Fatalf("Review #3: expected 1 unseen exit_code=7 central record, got %+v", recs)
	}
	ex := tr.exited[recs[0].InstanceID]
	if ex == nil {
		t.Fatalf("Review #3: expected watcher exited record %s, got map %+v", recs[0].InstanceID, tr.exited)
	}
	if ex.seen || ex.status != herdr.StatusDone || ex.round <= 1 {
		t.Fatalf("Review #3: watcher summary remained seen/idle or unbumped round after normal->abnormal upgrade: seen=%v status=%s round=%d", ex.seen, ex.status, ex.round)
	}
}

// Review R1 #4: Node parent (panePID=600, start=20000) + Codex child (pid=605, start=20010)
// exiting with BOTH dead_pane status=7 AND hook exit file status=7 in the same scan
// must produce ONE deduplicated record (reusing child 605's instance), not two!
func TestR2_04_NodeParentChildExplicitDeadPaneAndHookDedupSingleRecord(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.20.4.1")
	now := exitedTestNow()
	sock := filepath.Join(t.TempDir(), "r2-04.sock")
	const tok = "c0404040404040404"

	sess := &term.Session{ID: "tmux-r2-04", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
	sess.SetTmuxIdentity("$1", "940", sock)
	tr := newTmuxSessionTracker()
	tr.exitedAgentsEnabled = true
	tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
	tr.serverPID = "940"
	tr.serverStart = "1700000000"
	tr.sessionID = "$1"
	tr.sessionName = "dev"
	tr.primed = true
	childInst := tr.computeInstanceID("940", "1700000000", "%1", 605, 20010, 600)
	tr.panes["%1"] = &tmuxPaneState{
		instanceID:  childInst,
		serverPID:   "940",
		serverStart: "1700000000",
		panePID:     600,
		agent:       "codex",
		pid:         605,
		start:       20010,
		status:      herdr.StatusWorking,
		round:       1,
		lastTitle:   "node-codex",
		lastCwd:     "/home/dev/sample-project",
	}

	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch,
		key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
		sessions: map[string]*tmuxWatchedSession{
			sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
		},
	}
	h.srv.tmuxWatch.nowFn = func() time.Time { return now }
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()

	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "940:1700000000", muxSession: "dev", sessionID: "$1",
		paneID: "%1", panePID: 600, paneStart: 20000, agent: "codex", title: "node-codex",
		cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: now.UnixMilli(),
	})

	us := "\x1f"
	deadField := fmt.Sprintf("1:7::%s:600:0:0", tok)
	deadPane := strings.Join([]string{sock, "940", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "600", "/dev/pts/1", "node", "/home/dev/sample-project", "1", deadField, "0", "devbox", "1700000000", "node-codex"}, us)
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
		return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxexits=v2 %s 940 1700000000 %%1 600 status=7 signal= ts=%d\n\x00", now.Unix()+2, deadPane, tok, now.Unix()+1)), nil
	}
	h.srv.tmuxWatch.cleanupDeadPanesFn = func(ctx context.Context, client *ssh.Client, cmd string) error { return nil }
	w.pendingLoaded = true
	w.scanOnce(context.Background())

	recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
	if len(recs) != 1 {
		t.Fatalf("Review #4: expected 1 deduplicated record for Node parent+child explicit dead_pane+hook, got %d: %+v", len(recs), recs)
	}
	if recs[0].InstanceID != childInst {
		t.Fatalf("Review #4: expected reused child instance %s, got %s", childInst, recs[0].InstanceID)
	}
}

// Review R1 #5: Preload token restoration after restart MUST check start time
// via the shared identity matcher and refuse mismatched PID reuse!
func TestR2_05_PreloadTokenRestoreRejectsStartTimeMismatch(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.20.5.1")
	now := exitedTestNow()
	sock := filepath.Join(t.TempDir(), "r2-05.sock")
	serverKey := tmuxSeenServerKey("devbox", sock, "950")
	const tok = "c0505050505050505"

	// Old inferred record for PID=600 with DIFFERENT start time 20999 (PaneStart=0).
	oldInst := exitedAgentInstanceID(h.srv, uid, hid, store.PersistTmux, "950:1700000000", "%1", "proc:600:20999")
	h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
		OwnerID: uid, HostID: hid, InstanceID: oldInst, Backend: store.PersistTmux,
		ServerKey: serverKey, MuxSession: "dev", SessionID: "$1", PaneID: "%1",
		StablePaneID: "tmux:950:1700000000:%1", ProcPID: 600, ProcStart: 20999, PanePID: 600, PaneStart: 0,
		WorkspaceID: "@1", WorkspaceLabel: "main", Agent: "codex",
		ExitAbnormal: true, FailKind: "exit_unknown", Confidence: exitConfInferred,
		Source: "tmux:inferred", Seq: 1, Round: 1, Seen: false, ExitedAt: now.UnixMilli(),
	})
	// Pending launch for PID=600 with start time 20000 (different process, PID reuse!).
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "950:1700000000", muxSession: "dev", sessionID: "$1",
		paneID: "%1", panePID: 600, paneStart: 20000, agent: "codex", title: "new-run",
		cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: now.UnixMilli(),
	})

	sess := &term.Session{ID: "tmux-r2-05", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
	sess.SetTmuxIdentity("$1", "950", sock)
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
	h.srv.tmuxWatch.nowFn = func() time.Time { return now }
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()

	us := "\x1f"
	anchorPane := strings.Join([]string{sock, "950", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us)
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
		return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxexits=v2 %s 950 1700000000 %%1 600 status=7 signal= ts=%d\n\x00", now.Unix()+2, anchorPane, tok, now.Unix()+1)), nil
	}
	w.pendingLoaded = true
	w.scanOnce(context.Background())

	// Old record (start 20999) MUST NOT receive exit_code=7 or exitTok!
	if ex := tr.exited[oldInst]; ex != nil && (ex.exitTok == tok || (ex.exitCode != nil && *ex.exitCode == 7)) {
		t.Fatalf("Review #5: preloaded old record (start 20999) was hijacked by pending launch (start 20000): %+v", ex)
	}
	for _, r := range h.srv.exitedAgents.listForOwner(context.Background(), uid) {
		if r.InstanceID == oldInst && r.ExitCode != nil && *r.ExitCode == 7 {
			t.Fatalf("Review #5: central old record (start 20999) was overwritten with exit_code=7 from start 20000: %+v", r)
		}
	}
}

// Review R1 #6: Resuming the same AgentSession on herdr without /proc PID must
// allocate a new instance ID so a stale /seen from Crash 1 never swallows Crash 2!
func TestR2_06_HerdrResumeSameSessionWithoutPIDCreatesNewInstance(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.20.6.1")

	h.srv.herdrSocks.setExitScope("herdr-r2-06", uid, hid, "srv-r2-06", "default")
	times := &agentTimes{at: map[string]agentTime{}}
	liveSnap := &herdr.Snapshot{
		ServerID:   "boot-r2-06",
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes: []herdr.Pane{{
			ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking,
			TerminalID: "term-r2-06", AgentSession: &herdr.AgentSessionInfo{Value: "cx-resume-same"},
		}},
	}
	// Run 1: live -> crashes with exit_code=7.
	s1 := summarize("default", liveSnap, times, false, true)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r2-06", &s1)
	c7 := 7
	h.srv.herdrSocks.recordExitEvent(h.srv, "herdr-r2-06", "w1:p1", "term-r2-06", &c7, "", "")
	recs1 := h.srv.exitedAgents.listForOwner(context.Background(), uid)
	if len(recs1) != 1 || recs1[0].ExitCode == nil || *recs1[0].ExitCode != 7 {
		t.Fatalf("expected 1 exit_code=7 record after run 1, got %+v", recs1)
	}
	inst1, round1 := recs1[0].InstanceID, recs1[0].Round

	// Run 2: resume the EXACT SAME Codex session on the same terminal (no /proc PID) -> crashes with exit_code=8!
	s2 := summarize("default", liveSnap, times, false, true)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r2-06", &s2)
	c8 := 8
	h.srv.herdrSocks.recordExitEvent(h.srv, "herdr-r2-06", "w1:p1", "term-r2-06", &c8, "", "")

	// Delayed /seen for Crash 1 arrives now!
	_, _, _, _ = h.srv.herdrSocks.markExitSeen(h.srv, context.Background(), "herdr-r2-06", "w1:p1", inst1, round1, "cx-resume-same")

	recs2 := h.srv.exitedAgents.listForOwner(context.Background(), uid)
	var found8 bool
	for _, r := range recs2 {
		if r.ExitCode != nil && *r.ExitCode == 8 {
			found8 = true
			if r.InstanceID == inst1 {
				t.Fatalf("Review #6: resumed run reused exited instance ID %s", inst1)
			}
			if r.Seen {
				t.Fatalf("Review #6: delayed /seen for crash 1 cleared crash 2! rec=%+v", r)
			}
		}
	}
	if !found8 {
		t.Fatalf("Review #6: second crash (exit_code=8) was lost! recs=%+v", recs2)
	}
}

// Review R1 #7: Herdr service lifecycle consistency across (a) gateway restart +
// new service first-snapshot crash, (b) ServerID change on same watcher without
// PID/session, and (c) two watchers where only one has host bootID.
func TestR2_07_HerdrServiceLifecycleConsistency(t *testing.T) {
	t.Run("restart_new_service_first_snapshot_crash_not_swallowed", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.20.7.1")

		// Service A crashes with exit_code=7 and user marks it seen.
		h.srv.herdrSocks.setExitScope("herdr-r2-7a-old", uid, hid, "srv-r2-7a", "default")
		c7 := 7
		snapA := &herdr.Snapshot{
			ServerID:   "svc-A",
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes: []herdr.Pane{{
				ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", TerminalID: "term-7a",
				Exited: true, ExitCode: &c7,
			}},
		}
		sA := summarize("default", snapA, &agentTimes{at: map[string]agentTime{}}, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r2-7a-old", &sA)
		recsA := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recsA) != 1 {
			t.Fatalf("expected 1 record for svc-A, got %+v", recsA)
		}
		_, _, _ = h.srv.exitedAgents.markSeen(context.Background(), uid, hid, recsA[0].InstanceID, recsA[0].Round, "")

		// Gateway restarts; Service B's FIRST snapshot reports exit_code=9 on the same terminal!
		h.restart()
		h.srv.herdrSocks.setExitScope("herdr-r2-7a-new", uid, hid, "srv-r2-7a", "default")
		c9 := 9
		snapB := &herdr.Snapshot{
			ServerID:   "svc-B",
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes: []herdr.Pane{{
				ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", TerminalID: "term-7a",
				Exited: true, ExitCode: &c9,
			}},
		}
		sB := summarize("default", snapB, &agentTimes{at: map[string]agentTime{}}, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r2-7a-new", &sB)

		recsB := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		var foundB bool
		for _, r := range recsB {
			if r.ExitCode != nil && *r.ExitCode == 9 && !r.Seen {
				foundB = true
			}
		}
		if !foundB {
			t.Fatalf("Review #7a: svc-B first-snapshot crash (exit_code=9) was swallowed by svc-A seen record: %+v", recsB)
		}
	})

	t.Run("same_watcher_different_server_id_without_pid_distinct_instance", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.20.7.2")

		h.srv.herdrSocks.setExitScope("herdr-r2-7b", uid, hid, "srv-r2-7b", "default")
		times := &agentTimes{at: map[string]agentTime{}}
		snap1 := &herdr.Snapshot{
			ServerID:   "svc-1",
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "term-7b"}},
		}
		s1 := summarize("default", snap1, times, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r2-7b", &s1)
		inst1 := s1.Workspaces[0].Agents[0].InstanceID

		snap2 := &herdr.Snapshot{
			ServerID:   "svc-2",
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "term-7b"}},
		}
		s2 := summarize("default", snap2, times, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r2-7b", &s2)
		inst2 := s2.Workspaces[0].Agents[0].InstanceID

		if inst1 == "" || inst2 == "" || inst1 == inst2 {
			t.Fatalf("Review #7b: different ServerIDs (svc-1 vs svc-2) on same watcher produced identical instanceID %q", inst1)
		}
	})

	t.Run("two_watchers_one_has_boot_id_single_central_record", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.20.7.3")

		h.srv.herdrSocks.setServer("herdr-r2-7c-1", "srv-7c", uid, nil, nil)
		h.srv.herdrSocks.setServer("herdr-r2-7c-2", "srv-7c", uid, nil, nil)
		h.srv.herdrSocks.setExitScope("herdr-r2-7c-1", uid, hid, "srv-7c", "default")
		h.srv.herdrSocks.setExitScope("herdr-r2-7c-2", uid, hid, "srv-7c", "default")
		// Only watcher 1 has host bootID!
		h.srv.herdrSocks.mu.Lock()
		if h.srv.herdrSocks.bootID == nil {
			h.srv.herdrSocks.bootID = map[string]string{}
		}
		h.srv.herdrSocks.bootID["herdr-r2-7c-1"] = "11111111-1111-4111-8111-111111111111"
		h.srv.herdrSocks.mu.Unlock()
		h.srv.peers.replaceHerdrFull("herdr-r2-7c-1", uid, hid, "", time.Now(), map[string]livePaneSlot{
			"w1:p1": {has: true, id: peerProcID{pid: 7777, start: 88888}, entry: livePeerEntry{program: "codex", termID: "term-7c", agentSID: "cx-7c"}},
		})

		snap := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes: []herdr.Pane{{
				ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking,
				TerminalID: "term-7c", AgentSession: &herdr.AgentSessionInfo{Value: "cx-7c"},
			}},
		}
		s1 := summarize("default", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
		s2 := summarize("default", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r2-7c-1", &s1)
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r2-7c-2", &s2)

		c7 := 7
		h.srv.herdrSocks.recordExitEvent(h.srv, "herdr-r2-7c-1", "w1:p1", "term-7c", &c7, "", "")
		h.srv.herdrSocks.recordExitEvent(h.srv, "herdr-r2-7c-2", "w1:p1", "term-7c", &c7, "", "")

		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 {
			t.Fatalf("Review #7c: two watchers (one with bootID) created %d central records instead of 1: %+v", len(recs), recs)
		}
	})
}

// Review R1 #8: Evicting a PID-based herdr exit record must also suppress
// subsequent PID-less dead-pane snapshots for that same dead terminal until
// a new live process starts there!
func TestR2_08_HerdrPIDTombstoneSuppressesPIDlessDeadSnapshot(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.20.8.1")
	now := exitedTestNow()

	h.srv.herdrSocks.setExitScope("herdr-r2-08", uid, hid, "srv-r2-08", "default")
	h.srv.peers.replaceHerdrFull("herdr-r2-08", uid, hid, "", time.Now(), map[string]livePaneSlot{
		"w1:p1": {has: true, id: peerProcID{pid: 1001, start: 50000}, entry: livePeerEntry{program: "codex", termID: "term-r2-08", agentSID: "cx-r2-08"}},
	})
	liveSnap := &herdr.Snapshot{
		ServerID:   "svc-r2-08",
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes: []herdr.Pane{{
			ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking,
			TerminalID: "term-r2-08", AgentSession: &herdr.AgentSessionInfo{Value: "cx-r2-08"},
		}},
	}
	s1 := summarize("default", liveSnap, &agentTimes{at: map[string]agentTime{}}, false, true)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r2-08", &s1)

	c7 := 7
	h.srv.herdrSocks.recordExitEvent(h.srv, "herdr-r2-08", "w1:p1", "term-r2-08", &c7, "", "")
	recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
	if len(recs) != 1 {
		t.Fatalf("expected 1 exit record, got %+v", recs)
	}
	origInst := recs[0].InstanceID
	if _, updated, _ := h.srv.exitedAgents.markSeen(context.Background(), uid, hid, origInst, recs[0].Round, ""); updated != nil {
		h.srv.syncExitedRecordStateToWatchers(uid, *updated)
	}

	// Add 50 unread abnormal records on the same host to evict origInst!
	for i := 0; i < exitedAgentMaxPerHost; i++ {
		c1 := 1
		h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: fmt.Sprintf("fill-r2-08-%02d", i),
			Backend: store.PersistHerdr, ServerKey: "srv-r2-08", MuxSession: "default", SessionID: "default",
			PaneID: fmt.Sprintf("w1:fill-%d", i), StablePaneID: fmt.Sprintf("herdr:fill-%d", i),
			Agent: "codex", ExitCode: &c1, ExitAbnormal: true, FailKind: "exit_code:1",
			Confidence: exitConfExplicit, Source: "herdr:event", Seq: 1, Round: 1, Seen: false,
			ExitedAt: now.UnixMilli() + int64(i+1),
		})
	}
	if !h.srv.exitedAgents.isEvicted(uid, hid, origInst) {
		t.Fatalf("expected origInst %s to be evicted", origInst)
	}

	// Now herdr continues sending dead-pane snapshots (without /proc PID)!
	deadSnap := &herdr.Snapshot{
		ServerID:   "svc-r2-08",
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes: []herdr.Pane{{
			ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", TerminalID: "term-r2-08",
			AgentSession: &herdr.AgentSessionInfo{Value: "cx-r2-08"}, Exited: true, ExitCode: &c7,
		}},
	}
	sDead := summarize("default", deadSnap, &agentTimes{at: map[string]agentTime{}}, false, true)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, "herdr-r2-08", &sDead)

	for _, ws := range sDead.Workspaces {
		for _, a := range ws.Agents {
			if a.PaneID == "w1:p1" && a.Exited {
				t.Fatalf("Review #8: evicted PID-based dead pane was recreated under fallback ID %s! agent=%+v", a.InstanceID, a)
			}
		}
	}
}

// Review R1 #1: Background SQLite retry in pruneAllExpired must re-read current
// record + unpersisted state AFTER acquiring writeMu, and SQLite upsert must
// never revert seen=true back to seen=false at equal (seq, confidence, round).
func TestR2_01_BackgroundRetryNeverOverwritesSeenInSQLite(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.20.1.1")
	now := exitedTestNow()

	c7 := 7
	rec := store.ExitedAgent{
		OwnerID: uid, HostID: hid, InstanceID: "inst-r2-01", Backend: store.PersistHerdr,
		ServerKey: "srv-r2-01", MuxSession: "default", SessionID: "default",
		PaneID: "w1:p1", StablePaneID: "term:term-r2-01", Agent: "codex",
		ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7",
		Confidence: exitConfExplicit, Source: "herdr:event", Seq: 1, Round: 1, Seen: false,
		ExitedAt: now.UnixMilli(),
	}
	// Step 1: persist record initially, then simulate unpersisted=true while
	// pruneAllExpired has copied the stale unseen record and is waiting on writeMu.
	_, _, persisted := h.srv.exitedAgents.recordExit(context.Background(), rec)
	if !persisted {
		t.Fatal("expected initial recordExit to persist")
	}
	h.srv.exitedAgents.mu.Lock()
	h.srv.exitedAgents.setUnpersistedLocked(uid, hid, rec.InstanceID, true)
	h.srv.exitedAgents.mu.Unlock()

	// Hold writeMu so pruneAllExpired copies retryPersist (seen=false) BEFORE writeMu,
	// then blocks waiting for writeMu while markSeen runs!
	h.srv.exitedAgents.writeMu.Lock()
	pruneDone := make(chan struct{})
	go func() {
		defer close(pruneDone)
		h.srv.exitedAgents.pruneAllExpired(context.Background())
	}()
	// Wait briefly until pruneAllExpired has passed its pre-writeMu snapshot (if any).
	time.Sleep(50 * time.Millisecond)

	// While still holding writeMu, simulate a successful retry + markSeen directly in store & memory,
	// matching the exact interleaving in Review #1!
	seenAt := now.UnixMilli() + 100
	expiresAt := seenAt + exitedAgentSeenTTL.Milliseconds()
	if _, err := h.srv.store.MarkExitedAgentSeen(context.Background(), uid, hid, rec.InstanceID, 1, seenAt, expiresAt, seenAt); err != nil {
		h.srv.exitedAgents.writeMu.Unlock()
		t.Fatalf("MarkExitedAgentSeen failed: %v", err)
	}
	h.srv.exitedAgents.mu.Lock()
	r := h.srv.exitedAgents.records[uid][hid][rec.InstanceID]
	r.Seen = true
	r.SeenAt = seenAt
	r.ExpiresAt = expiresAt
	r.UpdatedAt = seenAt
	h.srv.exitedAgents.setUnpersistedLocked(uid, hid, rec.InstanceID, false)
	h.srv.exitedAgents.mu.Unlock()

	// Release writeMu so pruneAllExpired runs!
	h.srv.exitedAgents.writeMu.Unlock()
	<-pruneDone

	// Verify SQLite STILL has seen=true (not reverted to seen=false by stale retry)!
	rows, err := h.srv.store.ListExitedAgents(context.Background(), uid, now.UnixMilli())
	if err != nil {
		t.Fatalf("ListExitedAgents failed: %v", err)
	}
	if len(rows) != 1 || !rows[0].Seen {
		t.Fatalf("Review #1: background retry reverted SQLite seen=true back to seen=false! rows=%+v", rows)
	}
}

// Review R1 #2: Normal TTL expiration (even when total records <= 50 cap, or
// via markSeen/markUnread) MUST create a tombstone, clear unpersisted, and
// prevent subsequent recordExit from recreating the expired instance!
func TestR2_02_NormalExpiryCreatesTombstoneAndPreventsRecreation(t *testing.T) {
	t.Run("pruneAndCap_single_record_expiry_creates_tombstone", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.20.2.1")
		curNow := exitedTestNow()
		prevNow := exitedNowFn
		exitedNowFn = func() time.Time { return curNow }
		t.Cleanup(func() { exitedNowFn = prevNow })

		c0 := 0
		rec := store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: "inst-r2-02a", Backend: store.PersistTmux,
			ServerKey: "srv-r2-02", MuxSession: "dev", SessionID: "$1", PaneID: "%1",
			Agent: "codex", ExitCode: &c0, ExitAbnormal: false,
			Confidence: exitConfExplicit, Source: "tmux:hook", Seq: 1, Round: 1, Seen: true,
			ExitedAt: curNow.UnixMilli(),
		}
		h.srv.exitedAgents.recordExit(context.Background(), rec)

		// Advance past 24h TTL and prune (only 1 record, well below 50 cap!).
		curNow = curNow.Add(exitedAgentSeenTTL + time.Minute)
		h.srv.exitedAgents.pruneAllExpired(context.Background())

		if !h.srv.exitedAgents.isEvicted(uid, hid, rec.InstanceID) {
			t.Fatalf("Review #2: expired single record %s did NOT get an eviction tombstone", rec.InstanceID)
		}
		// Re-submitting the same expired instance must be rejected by the tombstone!
		h.srv.exitedAgents.recordExit(context.Background(), rec)
		if recs := h.srv.exitedAgents.listForOwner(context.Background(), uid); len(recs) != 0 {
			t.Fatalf("Review #2: expired instance was recreated after TTL expiry! recs=%+v", recs)
		}
	})

	t.Run("markSeen_and_markUnread_expiry_creates_tombstone", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.20.2.2")
		curNow := exitedTestNow()
		prevNow := exitedNowFn
		exitedNowFn = func() time.Time { return curNow }
		t.Cleanup(func() { exitedNowFn = prevNow })

		c7 := 7
		r1 := store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: "inst-r2-02b-seen", Backend: store.PersistHerdr,
			ServerKey: "srv-r2-02b", MuxSession: "default", SessionID: "default", PaneID: "w1:p1",
			Agent: "claude", ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7",
			Confidence: exitConfExplicit, Source: "herdr:event", Seq: 1, Round: 1, Seen: false,
			ExitedAt: curNow.UnixMilli(),
		}
		r2 := r1
		r2.InstanceID = "inst-r2-02b-unread"
		r2.PaneID = "w1:p2"
		h.srv.exitedAgents.recordExit(context.Background(), r1)
		h.srv.exitedAgents.recordExit(context.Background(), r2)

		// Advance past 7d unseen TTL; trigger expiry via markSeen on r1 and markUnread on r2.
		curNow = curNow.Add(exitedAgentUnseenAbnormalTTL + time.Minute)
		_, _, _ = h.srv.exitedAgents.markSeen(context.Background(), uid, hid, r1.InstanceID, 1, "")
		_, _, _ = h.srv.exitedAgents.markUnread(context.Background(), uid, hid, r2.InstanceID, 1, "")

		if !h.srv.exitedAgents.isEvicted(uid, hid, r1.InstanceID) {
			t.Fatalf("Review #2: markSeen expiry did NOT create tombstone for %s", r1.InstanceID)
		}
		if !h.srv.exitedAgents.isEvicted(uid, hid, r2.InstanceID) {
			t.Fatalf("Review #2: markUnread expiry did NOT create tombstone for %s", r2.InstanceID)
		}
	})
}

// Review R1 #13: Truncated/malformed lines in tmux list-panes AND repeated
// noproc (/proc unreadable) scans must NEVER be inferred as agent exits.
func TestR2_13_PartialScanAndNoProcNeverInferExit(t *testing.T) {
	t.Run("truncated_list_panes_line_never_infers_exit", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.20.13.1")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "r2-13a.sock")

		sess := &term.Session{ID: "tmux-r2-13a", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "960", sock)
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		tr.serverPID = "960"
		tr.serverStart = "1700000000"
		tr.sessionID = "$1"
		tr.sessionName = "dev"
		tr.primed = true
		tr.panes["%1"] = &tmuxPaneState{
			instanceID:  tr.computeInstanceID("960", "1700000000", "%1", 611, 10000, 611),
			serverPID:   "960",
			serverStart: "1700000000",
			panePID:     611,
			agent:       "codex",
			pid:         611,
			start:       10000,
			status:      herdr.StatusWorking,
			round:       1,
			lastTitle:   "working-agent",
			lastCwd:     "/home/dev/sample-project",
		}
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
		}
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }

		us := "\x1f"
		goodPane0 := strings.Join([]string{sock, "960", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%0", "0", "610", "/dev/pts/0", "sh", "/home/dev", "0", "0", "0", "devbox", "1700000000", "sh"}, us)
		// Truncated %1 line (only a few columns).
		truncatedPane1 := strings.Join([]string{sock, "960", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "611"}, us)
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\n%s\x00", now.Unix(), goodPane0, truncatedPane1)), nil
		}
		w.pendingLoaded = true
		w.scanOnce(context.Background())

		if recs := h.srv.exitedAgents.listForOwner(context.Background(), uid); len(recs) != 0 {
			t.Fatalf("Review #13a: truncated list-panes line wrongly inferred exit! recs=%+v", recs)
		}
		if tr.panes["%1"] == nil {
			t.Fatalf("Review #13a: live pane %%1 was dropped from tracker on truncated scan!")
		}
	})

	t.Run("repeated_noproc_keeps_node_child_alive_without_exit", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.20.13.2")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "r2-13b.sock")

		sess := &term.Session{ID: "tmux-r2-13b", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "961", sock)
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		tr.serverPID = "961"
		tr.serverStart = "1700000000"
		tr.sessionID = "$1"
		tr.sessionName = "dev"
		tr.primed = true
		tr.panes["%1"] = &tmuxPaneState{
			instanceID:  tr.computeInstanceID("961", "1700000000", "%1", 605, 20010, 600),
			serverPID:   "961",
			serverStart: "1700000000",
			panePID:     600, // Node parent
			agent:       "codex",
			pid:         605, // Codex child
			start:       20010,
			status:      herdr.StatusWorking,
			round:       1,
			lastTitle:   "node-codex",
			lastCwd:     "/home/dev/sample-project",
		}
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
		}
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }

		us := "\x1f"
		nodePane := strings.Join([]string{sock, "961", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "600", "/dev/pts/1", "node", "/home/dev/sample-project", "1", "0", "0", "devbox", "1700000000", "node-codex"}, us)
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("tmuxpanes_v2=%s\x00noproc\x00", nodePane)), nil
		}
		w.pendingLoaded = true
		// Run 4 consecutive noproc scans: Node child MUST stay live, NEVER inferred exited!
		for i := 0; i < 4; i++ {
			w.scanOnce(context.Background())
		}
		if recs := h.srv.exitedAgents.listForOwner(context.Background(), uid); len(recs) != 0 {
			t.Fatalf("Review #13b: repeated noproc wrongly inferred exit for live Node child! recs=%+v", recs)
		}
		if tr.panes["%1"] == nil {
			t.Fatalf("Review #13b: live Node child pane %%1 was dropped after repeated noproc!")
		}
	})
}

// Review R1 #14: In onSessionBeforeClose probe, when list-panes fails,
// list-sessions succeeds and lists $1, and has-session returns non-zero (read error),
// the script MUST NOT emit tmuxlive_ok=1! When $1 is genuinely absent from
// list-sessions, it MUST emit tmuxlive_ok=1.
func TestR2_14_CloseProbeFailedHasSessionNeverEmitsLiveOK(t *testing.T) {
	runWithFakeTmux := func(t *testing.T, listSessionsOut string) (string, string) {
		t.Helper()
		base := t.TempDir()
		fakeHome := filepath.Join(base, "home")
		fakeBin := filepath.Join(fakeHome, ".local", "bin")
		if err := os.MkdirAll(fakeBin, 0o755); err != nil {
			t.Fatal(err)
		}
		spyLog := filepath.Join(base, "tmux.log")
		script := fmt.Sprintf(`#!/bin/sh
echo "$*" >> %q
for arg in "$@"; do
  case "$arg" in
    list-panes) echo "transient pane error" >&2; exit 1 ;;
    list-sessions) printf '%%s\n' %s; exit 0 ;;
    has-session) echo "transient read error" >&2; exit 1 ;;
  esac
done
exit 1
`, spyLog, quoteShellFixed(listSessionsOut))
		if err := os.WriteFile(filepath.Join(fakeBin, "tmux"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := tmuxCheckLiveAndReadExitTokensCommand(filepath.Join(base, "s.sock"), "$1", nil, nil)
		c := exec.Command("/bin/sh", "-c", cmd)
		c.Env = []string{"HOME=" + fakeHome, "PATH=" + fakeBin + ":/usr/bin:/bin", "SHELL=/bin/sh"}
		out, _ := c.CombinedOutput()
		logBytes, _ := os.ReadFile(spyLog)
		return string(out), string(logBytes)
	}

	// Negative case: $1 IS listed by list-sessions -> must NOT emit tmuxlive_ok=1!
	outPresent, logPresent := runWithFakeTmux(t, "$0\n$1")
	if len(logPresent) == 0 {
		t.Fatal("Review #14: fake tmux spy was never invoked")
	}
	if strings.Contains(outPresent, "tmuxlive_ok=1") {
		t.Fatalf("Review #14: emitted tmuxlive_ok=1 even though $1 was present in list-sessions! out=%q log=%q", outPresent, logPresent)
	}

	// Positive case: only $0 is listed by list-sessions ($1 genuinely gone) -> MUST emit tmuxlive_ok=1!
	outAbsent, logAbsent := runWithFakeTmux(t, "$0")
	if len(logAbsent) == 0 {
		t.Fatal("Review #14: fake tmux spy was never invoked for positive case")
	}
	if !strings.Contains(outAbsent, "tmuxlive_ok=1") {
		t.Fatalf("Review #14: expected tmuxlive_ok=1 when list-sessions confirmed $1 is absent! out=%q log=%q", outAbsent, logAbsent)
	}
}

// Review R1 #15 (and stress-r1 68x "launch failed: exit status 3"): If reading
// #{pane_dead} during startup check transiently fails and returns empty output,
// dead() MUST NOT treat empty output as dead or kill the healthy new session!
func TestR2_15_StartupCheckEmptyPaneDeadNeverKillsSession(t *testing.T) {
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	sockDir := mkV2TmuxDir(t)
	sockPath := filepath.Join(sockDir, "r2-15.sock")
	base := t.TempDir()
	cacheDir := filepath.Join(base, "cache")
	fakeBin, env := makeRound3FakeEnv(t, base, cacheDir, "")
	fakeAgentBin := filepath.Join(base, "codex-r2-15")
	buildRound3FakeAgent(t, fakeAgentBin)
	if err := os.Link(fakeAgentBin, filepath.Join(fakeBin, "codex")); err != nil {
		b, _ := os.ReadFile(fakeAgentBin)
		_ = os.WriteFile(filepath.Join(fakeBin, "codex"), b, 0o755)
	}
	startRound3IsolatedTmuxServer(t, sockPath, env)

	// Install a tmux spy in $HOME/.local/bin that fails ONLY the FIRST
	// `list-panes ... #{pane_dead}` call (returning empty output + exit 1) and
	// delegates everything else to real tmux.
	spyLog := filepath.Join(base, "tmux-r2-15.log")
	failedOnce := filepath.Join(base, "failed-once")
	spyScript := fmt.Sprintf(`#!/bin/sh
echo "$*" >> %q
case "$*" in
  *"list-panes"*"pane_dead"*)
    if [ ! -f %q ]; then
      : > %q
      exit 1
    fi
    ;;
esac
exec %q "$@"
`, spyLog, failedOnce, failedOnce, realTmux)
	if err := os.WriteFile(filepath.Join(fakeBin, "tmux"), []byte(spyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	cmdStr := agentTmuxCmdWithSocket("r2-15-sess", base, "codex", "", agentStart{}, sockPath)
	run := exec.Command("/bin/sh", "-c", cmdStr)
	run.Env = env
	out, rerr := run.CombinedOutput()
	if _, statErr := os.Stat(failedOnce); statErr != nil {
		t.Fatalf("Review #15: tmux spy did not intercept list-panes pane_dead! out=%s", out)
	}
	if rerr != nil || !strings.Contains(string(out), "started") {
		t.Fatalf("Review #15: transient empty pane_dead killed healthy new session! err=%v out=%s", rerr, out)
	}
	if chkErr := exec.Command(realTmux, "-S", sockPath, "has-session", "-t", "r2-15-sess").Run(); chkErr != nil {
		t.Fatalf("Review #15: session r2-15-sess was killed despite being healthy!")
	}
}

// Stress-R1 production check: When tmux marks pane_dead=1 before populating
// pane_dead_status/pane_dead_signal (tmux 3.4/3.5a PTY-EOF vs SIGCHLD race),
// applyScanFull must wait until status arrives (or grace elapses) instead of
// immediately classifying as exit_unknown on the first scan!
func TestR2_Stress_DeadPaneWaitsForStatusReadyBeforeUnknown(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	now := exitedTestNow()
	tr := newTmuxSessionTracker()
	tr.exitedAgentsEnabled = true
	tr.ownerID, tr.hostID, tr.srv = 1, 1, h.srv
	tr.serverPID, tr.serverStart = "970", "1700000000"
	tr.sessionID, tr.sessionName = "$1", "dev"
	tr.primed = true
	inst := tr.computeInstanceID("970", "1700000000", "%1", 971, 10000, 971)
	tr.panes["%1"] = &tmuxPaneState{
		instanceID:  inst,
		serverPID:   "970",
		serverStart: "1700000000",
		panePID:     971,
		agent:       "codex",
		pid:         971,
		start:       10000,
		status:      herdr.StatusWorking,
		round:       1,
		lastTitle:   "wait-status",
		lastCwd:     "/home/dev/sample-project",
	}

	// Scan 1 (t=0): pane_dead=1, DeadStatus=nil, DeadSignal="" (PANE_STATUSREADY not ready yet!).
	deadNoMeta := tmuxPaneRecord{
		SocketPath: "/home/dev/t.sock", ServerPID: "970", ServerStart: "1700000000",
		SessionID: "$1", SessionName: "dev", WindowID: "@1", WindowIndex: 0, WindowName: "main",
		PaneID: "%1", PaneIndex: 0, PanePID: 971, PaneTTY: "/dev/pts/1", CurrentCmd: "codex",
		CurrentPath: "/home/dev/sample-project", PaneDead: true,
	}
	tr.applyScanFull("dev", "$1", "970", "/home/dev/t.sock", []tmuxPaneRecord{deadNoMeta}, map[string]*convoProc{}, nil, now.UnixMilli(), now, nil, nil, nil, nil)
	if ex := tr.exited[inst]; ex != nil {
		t.Fatalf("Stress-R1: dead pane with empty status/signal was prematurely classified as %+v before grace/status arrived!", ex)
	}

	// Scan 2 (t=+1s): PANE_STATUSREADY arrives with DeadStatus=0 (normal exit!).
	c0 := 0
	deadWithCode0 := deadNoMeta
	deadWithCode0.DeadStatus = &c0
	t2 := now.Add(time.Second)
	tr.applyScanFull("dev", "$1", "970", "/home/dev/t.sock", []tmuxPaneRecord{deadWithCode0}, map[string]*convoProc{}, nil, t2.UnixMilli(), t2, nil, nil, nil, nil)
	ex := tr.exited[inst]
	if ex == nil || ex.exitCode == nil || *ex.exitCode != 0 || ex.exitAbnormal {
		t.Fatalf("Stress-R1: expected clean exit_code=0 once PANE_STATUSREADY arrived, got %+v", ex)
	}
}

// Review R1 #18 (watcher end-to-end): A pre-upgrade pending launch (25h old,
// NeedsProbe=true from migration 0059) survives startup pruneAllExpired and
// loadPendingLaunchesFromStore, then gets one live probe on the first scan:
// if alive it is renewed; if gone with no exit file it is expired and deleted.
func TestR2_18_MigratedOldPendingLaunchGetsOneProbeBeforeExpiry(t *testing.T) {
	now := exitedTestNow()
	old25hMs := now.Add(-25 * time.Hour).UnixMilli()
	us := "\x1f"

	t.Run("alive_on_first_scan_renewed", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.0.18.1")
		sock := filepath.Join(t.TempDir(), "r18a.sock")
		tok := "c18a1111222233334"

		if err := h.srv.store.UpsertExitedPendingLaunch(context.Background(), store.ExitedPendingLaunch{
			ExitTok: tok, OwnerID: uid, HostID: hid, ServerKey: "980:1700000000",
			MuxSession: "dev", SessionID: "$1", PaneID: "%1", PanePID: 981, PaneStart: 10000,
			Agent: "codex", Title: "long-task", Cwd: "/home/dev/sample-project",
			LaunchedAt: old25hMs, LastSeenAt: old25hMs, NeedsProbe: true,
		}); err != nil {
			t.Fatal(err)
		}

		// Background pruner runs BEFORE the first scan -> MUST NOT delete needs_probe row!
		h.srv.exitedAgents.pruneAllExpired(context.Background())
		rows, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
		if err != nil || len(rows) != 1 || rows[0].ExitTok != tok || !rows[0].NeedsProbe {
			t.Fatalf("Review #18: pruneAllExpired deleted pre-upgrade pending launch before first probe! rows=%+v err=%v", rows, err)
		}

		// First watcher scan observes pane %1 STILL ALIVE!
		sess := &term.Session{ID: "tmux-r18a", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "980", sock)
		paneLine := strings.Join([]string{sock, "980", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "981", "/dev/pts/1", "codex", "/home/dev/sample-project", "1", "0", "0", "devbox", "1700000000", "codex"}, us)
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00", now.Unix(), paneLine)), nil
		}
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		w := &tmuxHostWatcher{
			mgr:      &h.srv.tmuxWatch,
			key:      tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})}},
		}
		w.scanOnce(context.Background())

		// Row must now be renewed (last_seen_at refreshed, needs_probe=false) and survive subsequent prune!
		h.srv.exitedAgents.pruneAllExpired(context.Background())
		rows, err = h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
		if err != nil || len(rows) != 1 || rows[0].NeedsProbe || rows[0].LastSeenAt <= old25hMs {
			t.Fatalf("Review #18: expected alive pre-upgrade pending launch to be renewed and survive prune, got rows=%+v err=%v", rows, err)
		}
	})

	t.Run("gone_on_first_scan_expired", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.0.18.2")
		sock := filepath.Join(t.TempDir(), "r18b.sock")
		tok := "c18b1111222233334"

		if err := h.srv.store.UpsertExitedPendingLaunch(context.Background(), store.ExitedPendingLaunch{
			ExitTok: tok, OwnerID: uid, HostID: hid, ServerKey: "982:1700000000",
			MuxSession: "dev", SessionID: "$1", PaneID: "%1", PanePID: 983, PaneStart: 10000,
			Agent: "codex", Title: "old-gone", Cwd: "/home/dev/sample-project",
			LaunchedAt: old25hMs, LastSeenAt: old25hMs, NeedsProbe: true,
		}); err != nil {
			t.Fatal(err)
		}

		// First watcher scan only sees unrelated anchor %0 (pane %1 is gone, no exit file).
		sess := &term.Session{ID: "tmux-r18b", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "anchor", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$0", "982", sock)
		anchorLine := strings.Join([]string{sock, "982", "$0", "anchor", "1", "@0", "0", "sh", "1", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us)
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00", now.Unix(), anchorLine)), nil
		}
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		w := &tmuxHostWatcher{
			mgr:      &h.srv.tmuxWatch,
			key:      tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})}},
		}
		w.scanOnce(context.Background())

		// After the single probe confirmed pane %1 is gone and >24h old, pending launch must be expired & deleted.
		rows, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
		if err != nil || len(rows) != 0 {
			t.Fatalf("Review #18: expected gone 25h-old pending launch to expire after its single recovery probe, got rows=%+v err=%v", rows, err)
		}
	})
}
