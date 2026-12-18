package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// Item 1: Startup poll must require consecutive non-zombie live observations
// AFTER .cpid appears (not counting from tmux new-session and not treating Z
// zombie processes as live via kill -0).
func TestFix4_Item1_StartupPollRequiresNonZombieCpidConsecutive(t *testing.T) {
	how := agentStart{
		exitTok: "cf400011112222333",
	}
	cmd := agentTmuxCmdWithSocket("dev", "/home/dev/sample-project", "codex", "/home/dev", how, "/tmp/corral-fake.sock")

	if !strings.Contains(cmd, "while [ $i -lt 35 ]; do") {
		t.Fatalf("Item 1: expected startup poll loop ceiling raised to 35, got script without 'while [ $i -lt 35 ]; do'")
	}
	if !strings.Contains(cmd, "_cp_ok=") || !strings.Contains(cmd, `[ "$_cp_ok" -ge 3 ]`) {
		t.Fatalf("Item 1: expected consecutive _cp_ok >= 3 check after .cpid appears")
	}
	if !strings.Contains(cmd, `/proc/$_cp/stat`) || !strings.Contains(cmd, `[ZX]`) {
		t.Fatalf("Item 1: expected /proc/$_cp/stat non-zombie ([ZX]) check before counting _cp_ok")
	}

	// Behavioral verification: a real zombie process (state Z) makes `kill -0`
	// return 0, so the old logic counted it as alive, whereas the /proc/$_cp/stat
	// check must reject Z and keep _cp_ok == 0.
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("/proc not available")
	}
	// Spawn a python3 parent that forks a child exiting immediately without wait()
	// so the child stays in state Z until parent exits, then verify the exact
	// shell check classifies it as NOT alive while `kill -0` succeeds.
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	tmp := t.TempDir()
	zpidFile := filepath.Join(tmp, "zpid")
	doneFile := filepath.Join(tmp, "done")
	pyCode := fmt.Sprintf(`
import os, time
pid = os.fork()
if pid == 0:
    os._exit(7)
# Wait briefly until kernel marks child Z
for _ in range(50):
    try:
        st = open(f"/proc/{pid}/stat").read()
        if ") Z " in st:
            break
    except Exception:
        pass
    time.sleep(0.01)
open(%q, "w").write(str(pid))
for _ in range(200):
    if os.path.exists(%q):
        break
    time.sleep(0.02)
os.waitpid(pid, 0)
`, zpidFile, doneFile)
	pCmd := exec.Command(pyBin, "-c", pyCode)
	if err := pCmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.WriteFile(doneFile, []byte("1"), 0o600)
		_ = pCmd.Wait()
	}()
	deadline := time.Now().Add(3 * time.Second)
	var zpid string
	for time.Now().Before(deadline) {
		if b, rerr := os.ReadFile(zpidFile); rerr == nil && strings.TrimSpace(string(b)) != "" {
			zpid = strings.TrimSpace(string(b))
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if zpid == "" {
		t.Fatal("failed to obtain zombie child pid")
	}
	// Confirm kill -0 sees zombie as 0, proving why kill -0 alone is unsafe.
	if err := exec.Command("sh", "-c", fmt.Sprintf("kill -0 %s", zpid)).Run(); err != nil {
		t.Skipf("kill -0 did not return 0 on zombie %s: %v", zpid, err)
	}
	// Verify the /proc/$_cp/stat Z/X rejection snippet rejects the zombie.
	checkSnippet := fmt.Sprintf(`
_cp=%s
_cp_live=0
if [ -r "/proc/$_cp/stat" ]; then
  _cst=$(tr '\n' ' ' < "/proc/$_cp/stat" 2>/dev/null || true)
  case "$_cst" in
    *') '[ZX]*|*') '|'') ;;
    *') '*) _cp_live=1 ;;
  esac
elif kill -0 "$_cp" 2>/dev/null; then
  _cp_live=1
fi
printf '%%s' "$_cp_live"
`, zpid)
	out, err := exec.Command("sh", "-c", checkSnippet).Output()
	if err != nil {
		t.Fatalf("checkSnippet failed: %v", err)
	}
	if string(out) != "0" {
		t.Fatalf("Item 1: expected zombie pid %s to evaluate _cp_live=0, got %q", zpid, string(out))
	}
}

// Item 2:
//
//	2a. Single list-panes failure MUST NOT invalidate pending launch when wrapper
//	    shell is still alive (so subsequent exit 7 still takes Path R).
//	2b. Failed scan with empty sockServerKeys MUST NOT touch another server's launch.
//	2c. onSessionBeforeClose invalidation MUST persist childPID/childStart when
//	    livePL.childPID == 0 so post-restart recovery still tracks child exit.
func TestFix4_Item2_ListPanesFailureShellAliveAndCrossServerAndCloseChildPID(t *testing.T) {
	t.Run("list_panes_fail_shell_alive_not_invalidated", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.34.2.1")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "f4-2a.sock")
		const tok = "cf42a011112222333"
		const bootID = "boot-f4-2a"

		sess := &term.Session{ID: "tmux-f4-2a", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "920", sock)
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		tr.primed = true
		tr.serverPID, tr.serverStart = "920", "1700000000"
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
			pendingLoaded: true,
		}
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "920:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%1", panePID: 7200, paneStart: 20000, shellPID: 7200, shellStart: 20000,
			childPID: 7201, childStart: 20010, bootID: bootID, state: store.PendingStateBound,
			verifiedKind: string(wrapperBodyNative), agent: "codex", title: "f4-2a-codex",
			cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: now.UnixMilli(),
		})

		// Scan 1: Transient list-panes failure while wrapper shell 7200 (start 20000)
		// AND child 7201 (start 20010, ppid 7200) are BOTH still alive!
		wrapShellAlive := strings.Join([]string{
			fmt.Sprintf("v9\tcpid\t%s\t7201\t20010", tok),
			fmt.Sprintf("v9\tcprobe\t%s\t7201\t7200\t20010\t/home/dev/.local/bin/codex\tcodex\t20000\t%s\t0.118.0", tok, bootID),
		}, "\n") + "\n"
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_err=failed\x00tmuxwrap=%s\x00", now.Unix(), wrapShellAlive)), nil
		}
		w.scanOnce(context.Background())

		pl, ok := h.srv.tmuxWatch.snapshotPendingLaunch(tok)
		if !ok {
			t.Fatal("Item 2.1: pending launch should still exist after transient list-panes failure")
		}
		if pl.invalidated {
			t.Fatalf("Item 2.1: transient list-panes failure MUST NOT invalidate launch while wrapper shell (7200:20000) is still alive")
		}
		rows, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
		if err != nil || len(rows) != 1 || rows[0].Invalidated {
			t.Fatalf("Item 2.1: SQLite row must remain invalidated=false, got %+v err=%v", rows, err)
		}

		// Scan 2: Process genuinely exits with code 7 (survivors=0) -> Path R abnormal exit!
		wrapExit7 := fmt.Sprintf("v9\texit\t%s\t7200\t20000\t%s\t7201\t7\t0\t%d\t20050\t20010\n", tok, bootID, now.Unix()+2)
		h.srv.tmuxWatch.nowFn = func() time.Time { return now.Add(2 * time.Second) }
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_err=failed\x00tmuxwrap=%s\x00", now.Unix()+2, wrapExit7)), nil
		}
		w.scanOnce(context.Background())

		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 || !recs[0].ExitAbnormal || recs[0].ExitCode == nil || *recs[0].ExitCode != 7 || recs[0].Source != "wrapper:path_r" {
			t.Fatalf("Item 2.1: expected Path-R abnormal exit_code=7 after transient list-panes failure, got %+v", recs)
		}
	})

	t.Run("list_panes_fail_empty_sockServerKeys_isolates_other_server", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.34.2.2")
		now := exitedTestNow()
		const tokOther = "cf42b011112222333"
		const bootID = "boot-f4-2b"

		// Session on default socket with NO bound server identity -> sockServerKeys is empty.
		sess := &term.Session{ID: "tmux-f4-2b", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
			pendingLoaded: true,
		}
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }
		// Launch belongs to a DIFFERENT server (999:1700000999).
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "999:1700000999", muxSession: "other", sessionID: "$0",
			paneID: "%1", panePID: 8200, paneStart: 30000, shellPID: 8200, shellStart: 30000,
			childPID: 8201, childStart: 30010, bootID: bootID, state: store.PendingStateBound,
			verifiedKind: string(wrapperBodyNative), agent: "codex", title: "other-codex",
			cwd: "/home/dev/sample-project", exitTok: tokOther, launchedAt: now.UnixMilli(),
		})

		// Failed scan on default socket where child of other server is probed alive with ppid=1 (worst-case).
		wrapOther := strings.Join([]string{
			fmt.Sprintf("v9\tcpid\t%s\t8201\t30010", tokOther),
			fmt.Sprintf("v9\tcprobe\t%s\t8201\t1\t30010\t/home/dev/.local/bin/codex\tcodex\t-\t%s\t0.118.0", tokOther, bootID),
		}, "\n") + "\n"
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_err=failed\x00tmuxwrap=%s\x00", now.Unix(), wrapOther)), nil
		}
		w.scanOnce(context.Background())

		pl, ok := h.srv.tmuxWatch.snapshotPendingLaunch(tokOther)
		if !ok {
			t.Fatal("Item 2.2: other server's launch must not be removed when sockServerKeys is empty")
		}
		if pl.invalidated {
			t.Fatalf("Item 2.2: failed scan with empty sockServerKeys MUST NOT invalidate other server's launch %+v", pl)
		}
	})

	t.Run("close_callback_invalidates_and_persists_child_pid", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		home := t.TempDir()
		sshSrv := h.sshServer(home)
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		sock := filepath.Join(home, "f4-2c.sock")
		const tok = "cf42c011112222333"
		const bootID = "boot-f4-2c"

		hid := mustCreateTestHost(t, me, "devbox", "10.34.2.3")
		sess := &term.Session{ID: "tmux-f4-2c", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "930", sock)
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.serverPID, tr.serverStart, tr.sessionID, tr.sessionName, tr.socketPath = "930", "1700000000", "$1", "dev", sock
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
		}
		h.srv.tmuxWatch.mu.Lock()
		if h.srv.tmuxWatch.sessToHost == nil {
			h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{}
		}
		h.srv.tmuxWatch.sessToHost[sess.ID] = w
		h.srv.tmuxWatch.mu.Unlock()

		// Bound launch BEFORE first Path-R scan: childPID == 0, childStart == 0.
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "930:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%5", panePID: 7500, paneStart: 25000, shellPID: 7500, shellStart: 25000,
			childPID: 0, childStart: 0, bootID: bootID, cacheDir: home,
			state: store.PendingStateBound, agent: "codex", title: "f4-2c-codex",
			cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: exitedNow().UnixMilli(),
		})

		// Close probe confirms pane vanished (liveCheckOK=1, server=930:1700000000)
		// while child 7501 (start 25010, reparented to 1) is still alive!
		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				wrap := strings.Join([]string{
					fmt.Sprintf("v9\tcpid\t%s\t7501\t25010", tok),
					fmt.Sprintf("v9\tcprobe\t%s\t7501\t1\t25010\t/home/dev/.local/bin/codex\tcodex\t-\t%s\t0.118.0", tok, bootID),
				}, "\n") + "\n"
				out := fmt.Sprintf("tmuxlive_ok=1\x00tmuxlive_srv=930:1700000000\x00tmuxlive=\x00tmuxwrap=%s\x00", wrap)
				_, _ = ch.Write([]byte(out))
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		})
		cli, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
			User: "alice", Auth: []ssh.AuthMethod{ssh.Password("alice-pass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		})
		if err != nil {
			t.Fatalf("ssh dial: %v", err)
		}
		defer cli.Close()

		h.srv.onSessionBeforeClose(sess, term.StateExited, cli)

		rows, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
		if err != nil || len(rows) != 1 {
			t.Fatalf("Item 2.3: expected 1 persisted pending launch, got %+v err=%v", rows, err)
		}
		if !rows[0].Invalidated {
			t.Fatalf("Item 2.3: expected persisted Invalidated=true, got %+v", rows[0])
		}
		if rows[0].ChildPID != 7501 || rows[0].ChildStart != 25010 {
			t.Fatalf("Item 2.3: expected persisted ChildPID=7501 ChildStart=25010, got ChildPID=%d ChildStart=%d", rows[0].ChildPID, rows[0].ChildStart)
		}
	})
}

// Item 3: npm symlink entrypoints (bin/codex, bin/claude) must normalize via
// meta.RealPath when classifying and deduplicate npm Codex to 1 exit record;
// versions/ directory matching must reject nested archive segments.
func TestFix4_Item3_NpmSymlinkClassificationAndStrictVersionsDepth(t *testing.T) {
	t.Run("npm_symlink_codex_launcher_and_single_exit_dedup", func(t *testing.T) {
		meta := &wrapperChildMetaRecord{
			Resolved: "/usr/local/bin/codex",
			RealPath: "/usr/local/lib/node_modules/@openai/codex/bin/codex.js",
			Magic:    "2321",
			Shebang:  "#!/usr/bin/env node",
			Version:  "0.118.0",
		}
		probe := &wrapperChildLiveProbe{
			ExeReal:    "/usr/bin/node",
			Cmdline:    []string{"node", "/usr/local/bin/codex"},
			PkgVersion: "0.118.0",
		}
		got := verifyWrapperChildBodyWithMeta("codex", probe, meta)
		if got != wrapperBodyLauncher {
			t.Fatalf("Item 3.1: expected wrapperBodyLauncher for symlinked npm bin/codex, got %q", got)
		}

		// End-to-end watcher test WITHOUT manually pre-seeding verifiedKind:
		// Scan 1 probes symlinked node /usr/local/bin/codex + .child realpath ->
		// automatically sets verifiedKind="npm_launcher"; Scan 2 exits -> exactly 1 exit record!
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.34.3.1")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "f4-3a.sock")
		const tok = "cf43a011112222333"
		const bootID = "boot-f4-3a"
		us := "\x1f"
		anchor := strings.Join([]string{sock, "940", "$0", "anchor", "1", "@0", "0", "sh", "1", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us)
		pane1 := strings.Join([]string{sock, "940", "$1", "dev", "1", "@1", "0", "codex", "1", "0", "0", "%1", "0", "7300", "/dev/pts/1", "sh", "/home/dev/sample-project", "1", "0", "0", "devbox", "1700000000", "sh"}, us)

		sess := &term.Session{ID: "tmux-f4-3a", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "940", sock)
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		tr.primed = true
		tr.serverPID, tr.serverStart = "940", "1700000000"
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
			pendingLoaded: true,
		}
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "940:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%1", panePID: 7300, paneStart: 21000, shellPID: 7300, shellStart: 21000,
			bootID: bootID, state: store.PendingStateBound,
			agent: "codex", title: "npm-codex", cwd: "/home/dev/sample-project",
			exitTok: tok, launchedAt: now.UnixMilli(),
		})

		// Scan 1: live sh (7300) -> node /usr/local/bin/codex (7301) -> native codex grandchild (7302)
		procLine := strings.Join([]string{
			"codex", "7302", "21020", "1", "", "", "", "/home/dev/sample-project",
			sock, "940", "%1", "/dev/pts/1", "7301:node,7300:sh,940:tmux",
		}, "\t")
		wrapScan1 := strings.Join([]string{
			fmt.Sprintf("v9\tchild\t%s\t7300\t21000\t%s\tcodex\t/usr/local/bin/codex\t/usr/local/lib/node_modules/@openai/codex/bin/codex.js\t2321\t#!/usr/bin/env node\t0.118.0", tok, bootID),
			fmt.Sprintf("v9\tcpid\t%s\t7301\t21010", tok),
			fmt.Sprintf("v9\tcprobe\t%s\t7301\t7300\t21010\t/usr/bin/node\tnode\x1f/usr/local/bin/codex\t21000\t%s\t0.118.0", tok, bootID),
		}, "\n") + "\n"
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00procs=%s\n\x00tmuxpanes_v2=%s\n%s\x00tmuxwrap=%s\x00", now.Unix(), procLine, anchor, pane1, wrapScan1)), nil
		}
		w.scanOnce(context.Background())

		plAfter, ok := h.srv.tmuxWatch.snapshotPendingLaunch(tok)
		if !ok || plAfter.verifiedKind != string(wrapperBodyLauncher) {
			t.Fatalf("Item 3.1: expected auto-classified verifiedKind=%q without pre-seeding, got ok=%v kind=%q", wrapperBodyLauncher, ok, plAfter.verifiedKind)
		}

		// Scan 2: pane %1 exits with code 1 -> must merge into EXACTLY ONE non-abnormal unknown exit record.
		wrapScan2 := fmt.Sprintf("v9\texit\t%s\t7300\t21000\t%s\t7301\t1\t0\t%d\t21090\t21010\n", tok, bootID, now.Unix()+3)
		h.srv.tmuxWatch.nowFn = func() time.Time { return now.Add(3 * time.Second) }
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxwrap=%s\x00", now.Unix()+3, anchor, wrapScan2)), nil
		}
		w.scanOnce(context.Background())

		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 {
			t.Fatalf("Item 3.1: expected exactly 1 deduplicated exit record for symlinked npm Codex, got %d: %+v", len(recs), recs)
		}
		if recs[0].ExitAbnormal || recs[0].ExitCode != nil {
			t.Fatalf("Item 3.1: expected non-abnormal unknown exit for npm Codex launcher, got %+v", recs[0])
		}
	})

	t.Run("npm_symlink_claude_native", func(t *testing.T) {
		meta := &wrapperChildMetaRecord{
			Resolved: "/usr/local/bin/claude",
			RealPath: "/usr/local/lib/node_modules/@anthropic-ai/claude-code/cli.js",
			Magic:    "2321",
			Shebang:  "#!/usr/bin/env node",
			Version:  "2.1.76",
		}
		probe := &wrapperChildLiveProbe{
			ExeReal:    "/usr/bin/node",
			Cmdline:    []string{"node", "/usr/local/bin/claude"},
			PkgVersion: "2.1.76",
		}
		got := verifyWrapperChildBodyWithMeta("claude", probe, meta)
		if got != wrapperBodyNative {
			t.Fatalf("Item 3.1: expected wrapperBodyNative for symlinked npm bin/claude, got %q", got)
		}
	})

	t.Run("strict_versions_depth_rejects_archive_nesting", func(t *testing.T) {
		rejectCases := []struct {
			agent, exe, ver string
		}{
			{"codex", "/home/dev/.local/share/codex/versions/archive/versions/0.118.0/codex", "0.118.0"},
			{"claude", "/home/dev/.local/share/claude/versions/archive/versions/2.1.76", "2.1.76"},
			{"opencode", "/home/dev/.local/share/opencode/versions/archive/versions/1.0.0/opencode", "1.0.0"},
			{"codex", "/home/dev/.local/share/codex/versions/0.118.0/extra/sub/codex", "0.118.0"},
		}
		for _, tc := range rejectCases {
			got := classifyWrapperChildBody(tc.agent, tc.exe, []string{tc.exe}, tc.ver)
			if got != wrapperBodyUnknown {
				t.Fatalf("Item 3.2: expected wrapperBodyUnknown for nested archive path %q, got %q", tc.exe, got)
			}
		}
		acceptCases := []struct {
			agent, exe, ver string
		}{
			{"codex", "/home/dev/.local/share/codex/versions/0.118.0/codex", "0.118.0"},
			{"codex", "/home/dev/.local/share/codex/versions/0.118.0/bin/codex", "0.118.0"},
			{"claude", "/home/dev/.local/share/claude/versions/2.1.76", "2.1.76"},
			{"claude", "/home/dev/.local/share/claude/versions/2.1.76/claude", "2.1.76"},
			{"opencode", "/home/dev/.local/share/opencode/versions/1.0.0/opencode", "1.0.0"},
			{"opencode", "/home/dev/.local/share/opencode/versions/1.0.0/bin/opencode", "1.0.0"},
		}
		for _, tc := range acceptCases {
			got := classifyWrapperChildBody(tc.agent, tc.exe, []string{tc.exe}, tc.ver)
			if got != wrapperBodyNative {
				t.Fatalf("Item 3.2: expected wrapperBodyNative for valid versions path %q, got %q", tc.exe, got)
			}
		}
	})
}

// Item 4:
//
//	4a. onSessionBeforeClose legacy hasEF branch must check endPendingLaunchScoped
//	    and NOT delete remote evidence files if SQLite tombstone write fails.
//	4b. endedDirtyToks must be included in activeKeepTokens / keepTokens so 7-day
//	    orphan cleanup never deletes pending retry tokens.
func TestFix4_Item4_LegacyHasEFTombstoneFailureAndEndedDirtyKeep(t *testing.T) {
	t.Run("close_hasEF_tombstone_db_failure_keeps_remote_files", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		home := t.TempDir()
		sshSrv := h.sshServer(home)
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		sock := filepath.Join(home, "f4-4a.sock")
		const tok = "cf44a011112222333"

		hid := mustCreateTestHost(t, me, "devbox", "10.34.4.1")
		sess := &term.Session{ID: "tmux-f4-4a", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "950", sock)
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.serverPID, tr.serverStart, tr.sessionID, tr.sessionName, tr.socketPath = "950", "1700000000", "$1", "dev", sock
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
		}
		h.srv.tmuxWatch.mu.Lock()
		if h.srv.tmuxWatch.sessToHost == nil {
			h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{}
		}
		h.srv.tmuxWatch.sessToHost[sess.ID] = w
		h.srv.tmuxWatch.mu.Unlock()
		// Seed tracker with an active pane carrying legacy exitTok.
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "950:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%1", panePID: 7400, paneStart: 24000, shellPID: 7400, shellStart: 24000,
			cacheDir: home, state: store.PendingStateBound, agent: "codex", title: "legacy-ef",
			cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: exitedNow().UnixMilli(),
		})

		// Point tmuxWatch.s at a closed store so recordExit (via h.srv.exitedAgents)
		// succeeds while MarkExitedPendingLaunchEnded (via h.srv.tmuxWatch) fails!
		closedSt, err := store.OpenMemory()
		if err != nil {
			t.Fatal(err)
		}
		_ = closedSt.Close()
		origWatchSrv := h.srv.tmuxWatch.s
		h.srv.tmuxWatch.s = &Server{cfg: h.cfg, store: closedSt}
		t.Cleanup(func() { h.srv.tmuxWatch.s = origWatchSrv })

		var mu sync.Mutex
		var execCmds []string
		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				mu.Lock()
				execCmds = append(execCmds, cmd)
				mu.Unlock()
				if strings.Contains(cmd, "tmuxlive_ok=1") {
					// Return legacy tmuxexits= record (hasEF=true) with pane vanished.
					efLine := fmt.Sprintf("v2\t%s\t950\t%%1\t1\t0\t1700000100\t1\n", tok)
					out := fmt.Sprintf("tmuxlive_ok=1\x00tmuxlive_srv=950:1700000000\x00tmuxlive=\x00tmuxexits=%s\x00", efLine)
					_, _ = ch.Write([]byte(out))
				}
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		})
		cli, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
			User: "alice", Auth: []ssh.AuthMethod{ssh.Password("alice-pass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		})
		if err != nil {
			t.Fatalf("ssh dial: %v", err)
		}
		defer cli.Close()

		h.srv.onSessionBeforeClose(sess, term.StateExited, cli)

		mu.Lock()
		cmds := append([]string(nil), execCmds...)
		mu.Unlock()
		for _, c := range cmds {
			if strings.Contains(c, "rm -f") && strings.Contains(c, tok) {
				t.Fatalf("Item 4.1: MUST NOT delete remote files for %s when endPendingLaunchScoped fails; cmds=%v", tok, cmds)
			}
		}
		h.srv.tmuxWatch.mu.Lock()
		_, dirty := h.srv.tmuxWatch.endedDirtyToks[tok]
		h.srv.tmuxWatch.mu.Unlock()
		if !dirty {
			t.Fatalf("Item 4.1: expected %s recorded in endedDirtyToks after SQLite tombstone failure", tok)
		}
	})

	t.Run("ended_dirty_toks_exempt_from_7day_orphan_cleanup", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		home := t.TempDir()
		sshSrv := h.sshServer(home)
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		sock := filepath.Join(home, "f4-4b.sock")
		const dirtyTok = "cf44b011112222333"
		const liveTok = "cf44b099998888777"

		// Part 1: verify onSessionBeforeClose _corral_keep protects endedDirtyTok
		// using a plain session + ssh.Dial (no background watcher goroutine).
		hid := mustCreateTestHost(t, me, "devbox", "10.34.4.2")
		sess := &term.Session{ID: "tmux-f4-4b", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "951", sock)
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		tr.serverPID, tr.serverStart, tr.sessionID, tr.sessionName, tr.socketPath = "951", "1700000000", "$1", "dev", sock
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
			pendingLoaded: true,
		}
		h.srv.tmuxWatch.mu.Lock()
		if h.srv.tmuxWatch.sessToHost == nil {
			h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{}
		}
		h.srv.tmuxWatch.sessToHost[sess.ID] = w
		h.srv.tmuxWatch.mu.Unlock()

		// Seed a live launch AND seed dirtyTok in endedDirtyToks (NOT in pendingLaunches).
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "951:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%1", panePID: 7450, paneStart: 24500, shellPID: 7450, shellStart: 24500,
			cacheDir: home, state: store.PendingStateBound, agent: "codex", title: "live-tok",
			cwd: "/home/dev/sample-project", exitTok: liveTok, launchedAt: exitedNow().UnixMilli(),
		})
		h.srv.tmuxWatch.mu.Lock()
		if h.srv.tmuxWatch.endedDirtyToks == nil {
			h.srv.tmuxWatch.endedDirtyToks = map[string]endedTombstone{}
		}
		h.srv.tmuxWatch.endedDirtyToks[dirtyTok] = endedTombstone{ownerID: uid, hostID: hid, endedAtMs: exitedNow().UnixMilli()}
		h.srv.tmuxWatch.mu.Unlock()

		// Simulate SQLite failure so flushEndedDirtyToks cannot persist dirtyTok
		// and must retain it in endedDirtyToks (safe: no background watcher running).
		closedSt, err := store.OpenMemory()
		if err != nil {
			t.Fatal(err)
		}
		_ = closedSt.Close()
		origWatchSrv := h.srv.tmuxWatch.s
		h.srv.tmuxWatch.s = &Server{cfg: h.cfg, store: closedSt}
		t.Cleanup(func() { h.srv.tmuxWatch.s = origWatchSrv })

		var mu sync.Mutex
		var capturedCloseCmd string
		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				mu.Lock()
				if capturedCloseCmd == "" && strings.Contains(cmd, "tmuxlive_ok=1") && strings.Contains(cmd, "_corral_keep=") {
					capturedCloseCmd = cmd
				}
				mu.Unlock()
				out := "tmuxlive_ok=1\x00tmuxlive_srv=951:1700000000\x00tmuxlive=%1\t0\t\t\t7450\n\x00"
				_, _ = ch.Write([]byte(out))
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		})
		cli, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
			User: "alice", Auth: []ssh.AuthMethod{ssh.Password("alice-pass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		})
		if err != nil {
			t.Fatalf("ssh dial: %v", err)
		}
		defer cli.Close()

		h.srv.onSessionBeforeClose(sess, term.StateExited, cli)

		mu.Lock()
		gotCloseCmd := capturedCloseCmd
		mu.Unlock()
		if !strings.Contains(gotCloseCmd, dirtyTok) {
			t.Fatalf("Item 4.2: expected onSessionBeforeClose _corral_keep to protect endedDirtyTok %s; cmd=%s", dirtyTok, gotCloseCmd)
		}

		// Restore h.srv.tmuxWatch.s before opening a real session for Part 2 so the
		// background watcher uses the real Server without any data race.
		h.srv.tmuxWatch.s = origWatchSrv

		// Part 2: verify watcher scanOnce builds activeKeepTokens containing endedDirtyTok
		// using a fresh SSH server + isolated tmuxWatchManager backed by closedSt.
		sshSrv2 := h.sshServer(home)
		hid2, sessID2 := fix3OpenTmuxSession(t, h, me, sshSrv2.Addr.Port, uid, "$1", "951", sock)
		sess2, err := h.srv.terms.Get(uid, sessID2)
		if err != nil {
			t.Fatalf("get session: %v", err)
		}
		h.srv.tmuxWatch.remove(sess2)
		var capturedScanCmd string
		var seenScanCmds int
		sshSrv2.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				mu.Lock()
				seenScanCmds++
				if capturedScanCmd == "" && strings.Contains(cmd, "_corral_keep=") && strings.Contains(cmd, liveTok) {
					capturedScanCmd = cmd
				}
				mu.Unlock()
				_, _ = ch.Write([]byte("hostnow=1700000000\x00tmuxpanes_err=failed\x00"))
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		})
		mgr2 := &tmuxWatchManager{
			s: &Server{cfg: h.cfg, store: closedSt},
			pendingLaunches: map[string]*tmuxPendingLaunch{
				liveTok: {
					ownerID: uid, hostID: hid2, serverKey: "951:1700000000", muxSession: "dev", sessionID: "$1",
					paneID: "%1", panePID: 7450, paneStart: 24500, shellPID: 7450, shellStart: 24500,
					cacheDir: home, state: store.PendingStateBound, agent: "codex", title: "live-tok",
					cwd: "/home/dev/sample-project", exitTok: liveTok, launchedAt: exitedNow().UnixMilli(),
				},
			},
			endedDirtyToks: map[string]endedTombstone{
				dirtyTok: {ownerID: uid, hostID: hid2, endedAtMs: exitedNow().UnixMilli()},
			},
		}
		tr2 := newTmuxSessionTracker()
		tr2.exitedAgentsEnabled = true
		tr2.ownerID, tr2.hostID, tr2.srv = uid, hid2, mgr2.s
		w2 := &tmuxHostWatcher{
			mgr: mgr2,
			key: tmuxHostKey{ownerID: uid, hostID: hid2, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess2.ID: {sess: sess2, tracker: tr2, removed: make(chan struct{})},
			},
			pendingLoaded: true,
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			w2.scanOnce(context.Background())
			mu.Lock()
			got := capturedScanCmd
			mu.Unlock()
			if got != "" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}

		mu.Lock()
		gotScanCmd := capturedScanCmd
		nSeen := seenScanCmds
		mu.Unlock()
		if !strings.Contains(gotScanCmd, dirtyTok) {
			t.Fatalf("Item 4.2: expected scanOnce _corral_keep to protect endedDirtyTok %s (state=%s client=%v seenCmds=%d); cmd=%s", dirtyTok, sess2.State(), sess2.Client() != nil, nSeen, gotScanCmd)
		}
	})
}

// Item 5 (web side): Single pane or agent with empty or unknown workspace_id
// must mark summarize(..., true).incompleteSnap = true and prevent false exits.
func TestFix4_Item5_HerdrEmptyOrMissingWorkspaceIDIsIncomplete(t *testing.T) {
	t.Run("pane_empty_workspace_id_marks_incomplete", func(t *testing.T) {
		snap := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "sample-project"}},
			Panes: []herdr.Pane{
				{ID: "p1", WorkspaceID: "", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "t1"},
			},
		}
		sum := summarize("sess-1", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
		if !sum.incompleteSnap {
			t.Fatalf("Item 5.1: expected incompleteSnap=true when pane p1 has empty WorkspaceID")
		}
	})

	t.Run("agent_empty_workspace_id_marks_incomplete_and_prevents_false_exit", func(t *testing.T) {
		var hs herdrSockets
		// Seed active agent p1 in w1.
		snap1 := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "sample-project"}},
			Panes:      []herdr.Pane{{ID: "p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "t1"}},
			Agents:     []herdr.Pane{{ID: "p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "t1"}},
		}
		times := &agentTimes{at: map[string]agentTime{}}
		sum1 := summarize("sess-1", snap1, times, false, true)
		hs.decorateExits("sess-1", &sum1)
		hs.mu.Lock()
		actCount1 := len(hs.trackerLocked("sess-1").active)
		hs.mu.Unlock()
		if actCount1 != 1 {
			t.Fatalf("expected 1 active agent, got %d", actCount1)
		}

		// Snapshot 2: Agents entry p1 has empty WorkspaceID (partial snapshot) ->
		// must set incompleteSnap=true and MUST NOT infer p1 exited!
		snap2 := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "sample-project"}},
			Panes:      []herdr.Pane{},
			Agents:     []herdr.Pane{{ID: "p1", WorkspaceID: "", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "t1"}},
		}
		sum2 := summarize("sess-1", snap2, times, false, true)
		if !sum2.incompleteSnap {
			t.Fatalf("Item 5.1: expected incompleteSnap=true when agent p1 has empty WorkspaceID")
		}
		hs.decorateExits("sess-1", &sum2)
		hs.mu.Lock()
		tr := hs.trackerLocked("sess-1")
		exCount := len(tr.exited)
		actCount2 := len(tr.active)
		hs.mu.Unlock()
		if exCount != 0 {
			t.Fatalf("Item 5.1: incomplete snapshot with empty WorkspaceID must NOT mark p1 exited, got %d", exCount)
		}
		if actCount2 != 1 {
			t.Fatalf("Item 5.1: active agent p1 must remain tracked after incomplete snapshot, got %d", actCount2)
		}
	})
}

// Item 6:
//
//	6a. exited_fast HTTP response must adopt mergedRec when watcher already
//	    persisted higher-confidence Path-R abnormal exit before HTTP returned.
//	6b. verifyCompletedNewAgentRun for unconfirmed tmux launch must verify
//	    pane_pid == run.panePID so a respawned pane is NEVER returned as "found".
//	6c. registerPendingLaunch must keep prev untouched on shell identity conflict
//	    instead of merging verifiedKind from a conflicting shell.
func TestFix4_Item6_ExitedFastMergedRecUnconfirmedCheckAndRegisterConflict(t *testing.T) {
	tokRe := regexp.MustCompile(`c[0-9a-f]{16}`)

	t.Run("exited_fast_uses_merged_path_r_record", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		home := t.TempDir()
		proj := filepath.Join(home, "sample-project")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		sshSrv := h.sshServer(home)
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		sock := filepath.Join(home, "f4-6a.sock")
		const bootID = "boot-f4-6a"
		hid, sessID := fix3OpenTmuxSession(t, h, me, sshSrv.Addr.Port, uid, "$1", "960", sock)

		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "---CORRAL-PROTO-BEGIN-") {
					tok := tokRe.FindString(cmd)
					if tok != "" {
						// Simulate watcher ALREADY having persisted Path-R abnormal exit (code 7)
						// and ended pendingLaunch BEFORE HTTP returns exited_fast!
						instID := exitedAgentInstanceID(
							h.srv, uid, hid, store.PersistTmux,
							"960:1700000000", "%5", tmuxProcIdentityKey(0, 0, 5600, 26000),
						)
						code7 := 7
						h.srv.exitedAgents.recordExit(context.Background(), store.ExitedAgent{
							InstanceID:   instID,
							OwnerID:      uid,
							HostID:       hid,
							Backend:      store.PersistTmux,
							ServerKey:    "960:1700000000",
							PaneID:       "%5",
							Agent:        "codex",
							Title:        "f4-6a-codex",
							Cwd:          proj,
							ExitCode:     &code7,
							ExitAbnormal: true,
							FailKind:     "exit_code:7",
							Confidence:   exitConfExplicit,
							Source:       "wrapper:path_r",
							Seq:          1,
							Round:        1,
							Seen:         false,
							ExitedAt:     exitedNow().UnixMilli(),
						})
						nowSec := exitedNow().Unix()
						proto := fmt.Sprintf(
							"---CORRAL-PROTO-BEGIN-%s---\n"+
								"outcome exited_fast\n"+
								"created v9\tcreated\t%s\t%%5\t5600\t26000\t%s\t960\t1700000000\t25990\t%d\t%s\n"+
								"claimed v9\tclaimed\t%s\t5600\t26000\n"+
								"exit v9\texit\t%s\t5600\t26000\t%s\t5601\t7\t0\t%d\t26050\t26010\n"+
								"session $1\n"+
								"pane %%5 5600\n"+
								"---CORRAL-PROTO-END-%s---\n"+
								"exited_fast\n",
							tok, tok, bootID, nowSec, home, tok, tok, bootID, nowSec+1, tok,
						)
						_, _ = ch.Write([]byte(proto))
					}
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					return
				}
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		})

		resp := me.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir": proj, "kind": "codex", "label": "f4-6a-codex", "key": "f4-6a-merged-rec",
		})
		if resp.Status != http.StatusOK {
			t.Fatalf("Item 6.1: expected 200 OK, got %d body=%s", resp.Status, string(resp.Body))
		}
		j := resp.json()
		if j["exited"] != true || j["exit_abnormal"] != true {
			t.Fatalf("Item 6.1: expected HTTP response to reflect merged Path-R exit_abnormal=true, got %+v", j)
		}
		if code, ok := j["exit_code"].(float64); !ok || int(code) != 7 {
			t.Fatalf("Item 6.1: expected exit_code=7 from mergedRec, got %+v", j)
		}
		if j["exit_unknown"] == true {
			t.Fatalf("Item 6.1: merged Path-R exit must NOT report exit_unknown=true: %+v", j)
		}
	})

	t.Run("unconfirmed_check_rejects_respawned_pane_pid", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		home := t.TempDir()
		proj := filepath.Join(home, "sample-project")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		sshSrv := h.sshServer(home)
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		sock := filepath.Join(home, "f4-6b.sock")
		const bootID = "boot-f4-6b"
		_, sessID := fix3OpenTmuxSession(t, h, me, sshSrv.Addr.Port, uid, "$1", "961", sock)

		var mu sync.Mutex
		var checkCmds []string
		// Remote pane %5 was respawned to a DIFFERENT pane_pid (9999 instead of 5700)!
		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "---CORRAL-PROTO-BEGIN-") {
					tok := tokRe.FindString(cmd)
					nowSec := exitedNow().Unix()
					proto := fmt.Sprintf(
						"---CORRAL-PROTO-BEGIN-%s---\n"+
							"outcome unconfirmed\n"+
							"created v9\tcreated\t%s\t%%5\t5700\t27000\t%s\t961\t1700000000\t26990\t%d\t%s\n"+
							"session $1\n"+
							"pane %%5 5700\n"+
							"---CORRAL-PROTO-END-%s---\n"+
							"unconfirmed\n",
						tok, tok, bootID, nowSec, home, tok,
					)
					_, _ = ch.Write([]byte(proto))
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					return
				}
				// Handle checkTmuxSessionLive command: simulate tmux list-panes where
				// %5 exists in $1, is NOT dead, but now has pane_pid=9999 (respawned!).
				mu.Lock()
				checkCmds = append(checkCmds, cmd)
				mu.Unlock()
				if strings.Contains(cmd, "5700") && strings.Contains(cmd, "pane_pid") {
					// Command verifies pane_pid against 5700 -> mismatch -> missing (exit 11)
					_, _ = ch.Write([]byte("missing\n"))
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 11})
					return
				}
				// Old command does NOT check pane_pid -> returns $1 found!
				_, _ = ch.Write([]byte("$1 961 " + sock + "\ndev\n"))
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		})

		// 1. POST /agents returns unconfirmed with created.PanePID=5700.
		resp := me.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir": proj, "kind": "codex", "label": "f4-6b-codex", "key": "f4-6b-respawn-check",
		})
		if resp.Status != http.StatusOK || resp.json()["unconfirmed"] != true {
			t.Fatalf("Item 6.2: expected unconfirmed 200 OK, got %d %s", resp.Status, string(resp.Body))
		}

		// 2. POST /agents/check must verify pane_pid == 5700 and return "gone" (NOT "found")!
		chk := me.do("POST", "/api/sessions/"+sessID+"/agents/check", map[string]any{"key": "f4-6b-respawn-check"})
		if chk.Status != http.StatusOK {
			t.Fatalf("Item 6.2: expected check 200 OK, got %d %s", chk.Status, string(chk.Body))
		}
		var cj map[string]any
		if err := json.Unmarshal(chk.Body, &cj); err != nil {
			t.Fatal(err)
		}
		if cj["status"] != "gone" {
			t.Fatalf("Item 6.2: respawned pane (pane_pid 9999 != 5700) MUST return status='gone', NOT 'found'; got %+v", cj)
		}
		cmdMatch := tmuxResolvePaneInSessionWithPIDCommandWithSocket("%5", "$1", "dev", sock, 5700)
		if !strings.Contains(cmdMatch, "#{pane_pid}") || !strings.Contains(cmdMatch, "5700") {
			t.Fatalf("Item 6.2: expected #{pane_pid} and 5700 in tmuxResolvePaneInSessionWithPIDCommandWithSocket")
		}
	})

	t.Run("register_pending_launch_shell_conflict_keeps_prev", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.34.6.3")
		const tok = "cf46c011112222333"
		now := exitedNow().UnixMilli()

		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "962:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%1", panePID: 5000, paneStart: 10000, shellPID: 5000, shellStart: 10000,
			bootID: "boot-a", state: store.PendingStateBound, verifiedKind: "",
			agent: "codex", exitTok: tok, launchedAt: now,
		})
		// Second registration for same exitTok with CONFLICTING shell identity (6000:20000)
		// trying to smuggle childPID=6001 and verifiedKind="native"!
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "962:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%1", panePID: 6000, paneStart: 20000, shellPID: 6000, shellStart: 20000,
			childPID: 6001, childStart: 20001, bootID: "boot-a", state: store.PendingStateBound,
			verifiedKind: string(wrapperBodyNative), agent: "codex", exitTok: tok, launchedAt: now + 100,
		})

		pl, ok := h.srv.tmuxWatch.snapshotPendingLaunch(tok)
		if !ok {
			t.Fatal("expected pending launch to exist")
		}
		if pl.shellPID != 5000 || pl.shellStart != 10000 {
			t.Fatalf("Item 6.3: expected prev shell 5000:10000 preserved, got %d:%d", pl.shellPID, pl.shellStart)
		}
		if pl.childPID != 0 || pl.childStart != 0 || pl.verifiedKind != "" {
			t.Fatalf("Item 6.3: conflicting shell MUST NOT merge childPID/verifiedKind into prev, got child=%d:%d kind=%q", pl.childPID, pl.childStart, pl.verifiedKind)
		}
	})
}
