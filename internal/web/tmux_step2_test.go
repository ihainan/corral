package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
	"golang.org/x/crypto/ssh"
)

func startIsolatedTmuxForWebTest(t *testing.T) (socketName, tmuxTmpDir, tmuxBin string) {
	t.Helper()
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	socketName = "corral-test-" + hex.EncodeToString(rb[:])
	tmpDir, err := os.MkdirTemp("", "ct-")
	if err != nil {
		t.Fatalf("mktemp TMUX_TMPDIR: %v", err)
	}
	t.Cleanup(func() {
		cmd := exec.Command(bin, "-L", socketName, "kill-server")
		cmd.Env = cleanTmuxEnv(tmpDir)
		_ = cmd.Run()
		_ = os.RemoveAll(tmpDir)
	})
	return socketName, tmpDir, bin
}

func cleanTmuxEnv(tmuxTmpDir string) []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "TMUX=") || strings.HasPrefix(e, "TMUX_PANE=") || strings.HasPrefix(e, "TMUX_TMPDIR=") {
			continue
		}
		env = append(env, e)
	}
	return append(env, "TMUX_TMPDIR="+tmuxTmpDir)
}

func runIsolatedTmuxWeb(t *testing.T, tmuxBin, socketName, tmpDir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(tmuxBin, append([]string{"-L", socketName}, args...)...)
	cmd.Env = cleanTmuxEnv(tmpDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("tmux %v failed: %v (%s)", args, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out))
}

func waitForWebPaneProc(t *testing.T, paneTTY, home, sid string) (int64, int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		entries, _ := os.ReadDir("/proc")
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			pid, err := strconv.ParseInt(e.Name(), 10, 64)
			if err != nil || pid <= 1 {
				continue
			}
			tty, err := os.Readlink(filepath.Join("/proc", e.Name(), "fd", "0"))
			if err != nil || tty != paneTTY {
				continue
			}
			statBytes, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
			if err != nil {
				continue
			}
			s := string(statBytes)
			idx := strings.LastIndex(s, ") ")
			if idx < 0 {
				continue
			}
			fields := strings.Fields(s[idx+2:])
			if len(fields) < 20 || fields[2] != fields[5] {
				continue
			}
			start, err := strconv.ParseInt(fields[19], 10, 64)
			if err != nil || start <= 0 {
				continue
			}
			sessDir := filepath.Join(home, ".claude", "sessions")
			if err := os.MkdirAll(sessDir, 0o755); err != nil {
				t.Fatal(err)
			}
			sessJSON := fmt.Sprintf(`{"sessionId":%q,"procStart":%d,"status":"idle"}`, sid, start)
			if err := os.WriteFile(filepath.Join(sessDir, strconv.FormatInt(pid, 10)+".json"), []byte(sessJSON), 0o644); err != nil {
				t.Fatal(err)
			}
			return pid, start
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("foreground process on %s not found in /proc", paneTTY)
	return 0, 0
}

func runShellWithEnv(t *testing.T, cmdStr, stdin string, env []string) (string, int) {
	t.Helper()
	c := exec.Command("sh", "-c", cmdStr)
	c.Env = env
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	out, err := c.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return string(out), ee.ExitCode()
	}
	t.Fatalf("unexpected shell err: %v (%s)", err, string(out))
	return "", -1
}

// TestTmuxStep2RealTmuxSendScreenAndOwnership exercises real isolated tmux
// servers (`tmux -L corral-test-<rand>`, cleaned up via kill-server) to verify:
//   - sending to an INACTIVE pane succeeds without mutating active pane focus
//   - external `tmux rename-session` followed by send still succeeds (immutable session_id)
//   - screen reads (interactive, joined, notification) succeed while owned
//   - moving the pane via `move-pane` / `break-pane` rejects send, all screen
//     reads, and rewind checks with exit 22 / exit 38 and zero leaked bytes
//   - restarting the tmux server (server PID changes, $0/%0 reused) rejects all ops
func TestTmuxStep2RealTmuxSendScreenAndOwnership(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	socketName, tmpDir, tmuxBin := startIsolatedTmuxForWebTest(t)
	home := t.TempDir()
	xdgDir := t.TempDir()
	shTmp := t.TempDir()
	const sid = "11111111-2222-4333-8444-555555555555"

	runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "new-session", "-d", "-s", "work", "-x", "80", "-y", "24", "/bin/sh", "-c", tmuxParentWatchShell(""), ";", "set-option", "-g", "exit-empty", "on", ";", "set-option", "-g", "remain-on-exit", "off")
	// Inactive pane %1 running `cat` (keeps foreground process & echoes typed keys).
	pane1 := runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "split-window", "-d", "-t", "work", "-P", "-F", "#{pane_id}", "cat")
	runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "new-session", "-d", "-s", "other", "-x", "80", "-y", "24", "/bin/sh", "-c", tmuxParentWatchShell(""))

	pane0 := runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", "work", "#{pane_id}")
	meta := runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", pane1, "#{socket_path} #{pid} #{session_id} #{pane_id} #{pane_pid} #{pane_tty}")
	f := strings.Fields(meta)
	if len(f) < 6 {
		t.Fatalf("unexpected pane1 meta: %q", meta)
	}
	sockPath, srvPID, sessID, pane1PID, pane1TTY := f[0], f[1], f[2], f[4], f[5]
	otherSessID := runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", "other", "#{session_id}")

	pid, start := waitForWebPaneProc(t, pane1TTY, home, sid)
	tid := tmuxTargetID{SessionID: sessID, ServerPID: srvPID, SocketPath: sockPath}
	baseEnv := append(cleanTmuxEnv(tmpDir), "HOME="+home, "XDG_RUNTIME_DIR="+xdgDir, "TMPDIR="+shTmp)

	// 1. Send keys to INACTIVE pane %1 via convoGatedWithTmux -> exit 0, active pane unchanged.
	sendCmd := convoGatedWithTmux("", "tmux", "work", pane1, "", pid, start, sid, "keys", []string{"h", "i"}, 0, tid)
	if out, code := runShellWithEnv(t, sendCmd, "", baseEnv); code != 0 {
		t.Fatalf("inactive pane convoGatedWithTmux failed: code=%d out=%q", code, out)
	}
	if activeNow := runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", sessID, "#{pane_id}"); activeNow != pane0 {
		t.Fatalf("active pane mutated: got %s, want %s", activeNow, pane0)
	}

	// 2. External rename-session -> send using immutable SessionID STILL succeeds!
	runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "rename-session", "-t", sessID, "work-renamed")
	sendAfterRename := convoGatedWithTmux("", "tmux", "work", pane1, "", pid, start, sid, "keys", []string{"!"}, 0, tid)
	if out, code := runShellWithEnv(t, sendAfterRename, "", baseEnv); code != 0 {
		t.Fatalf("send after rename-session failed: code=%d out=%q", code, out)
	}

	// 3. Interactive, joined, notification screen reads & rewind pane query succeed while owned.
	for name, cmdStr := range map[string]string{
		"screen":        convoScreenCommandWithTmux("tmux", pane1, "", tid),
		"screen_joined": convoScreenJoinedCommandWithTmux("tmux", pane1, "", tid),
		"notify_screen": tmuxReadPaneScreenCommand(sessID, srvPID, sockPath, pane1),
		"rewind_pane":   "sh -c " + sshx.QuoteShell(claudeRewindTmuxPaneShWithIdentity(pane1, tid)),
	} {
		if out, code := runShellWithEnv(t, cmdStr, "", baseEnv); code != 0 {
			t.Fatalf("%s before move failed: code=%d out=%q", name, code, out)
		}
	}

	// 4. Move pane1 to "other" session via move-pane -> send, all screen reads,
	//    and rewind checks MUST be rejected with exit 22 (rewind: exit 38) and 0 leaked bytes!
	runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "move-pane", "-d", "-s", pane1, "-t", otherSessID)

	if out, code := runShellWithEnv(t, sendAfterRename, "", baseEnv); code != exitTmuxPaneMoved {
		t.Fatalf("send after move-pane exited %d, want %d (out=%q)", code, exitTmuxPaneMoved, out)
	}
	for name, cmdStr := range map[string]string{
		"screen":        convoScreenCommandWithTmux("tmux", pane1, "", tid),
		"screen_joined": convoScreenJoinedCommandWithTmux("tmux", pane1, "", tid),
		"notify_screen": tmuxReadPaneScreenCommand(sessID, srvPID, sockPath, pane1),
	} {
		out, code := runShellWithEnv(t, cmdStr, "", baseEnv)
		if code != exitTmuxPaneMoved {
			t.Fatalf("%s after move-pane exited %d, want %d (out=%q)", name, code, exitTmuxPaneMoved, out)
		}
		if strings.TrimSpace(out) != "" {
			t.Fatalf("%s after move-pane leaked output: %q", name, out)
		}
	}
	if out, code := runShellWithEnv(t, "sh -c "+sshx.QuoteShell(claudeRewindTmuxPaneShWithIdentity(pane1, tid)), "", baseEnv); code != 38 {
		t.Fatalf("rewind pane query after move-pane exited %d, want 38 (out=%q)", code, out)
	}
	if out, code := runShellWithEnv(t, "sh -c "+sshx.QuoteShell(claudeRewindCheckShWithTmux("tmux", pane1, "", pane1PID, pid, start, sid, tid)), "", baseEnv); code != 38 {
		t.Fatalf("rewind check after move-pane exited %d, want 38 (out=%q)", code, out)
	}

	// 5. Server restart on the SAME socket: kill-server and start a brand-new server
	//    so $0 and %0 are reused with a DIFFERENT server #{pid}. Bound old ServerPID MUST reject!
	runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "kill-server")
	// kill-server is asynchronous: wait for the old tmux server process and its
	// Unix socket to finish tearing down before starting a fresh server on the
	// same socket, otherwise new-session can race the dying server ("server exited unexpectedly").
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		_, procErr := os.Stat(filepath.Join("/proc", srvPID))
		_, sockErr := os.Stat(sockPath)
		if errors.Is(procErr, os.ErrNotExist) && errors.Is(sockErr, os.ErrNotExist) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "new-session", "-d", "-s", "work", "-x", "80", "-y", "24", "/bin/sh", "-c", tmuxParentWatchShell(""), ";", "set-option", "-g", "exit-empty", "on", ";", "set-option", "-g", "remain-on-exit", "off")
	restartedMeta := runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", "work", "#{socket_path} #{pid} #{session_id} #{pane_id}")
	rf := strings.Fields(restartedMeta)
	if len(rf) < 4 || rf[1] == srvPID {
		t.Fatalf("restarted server meta unexpected (old pid=%s): %q", srvPID, restartedMeta)
	}
	staleTarget := tmuxTargetID{SessionID: rf[2], ServerPID: srvPID, SocketPath: rf[0]}
	if out, code := runShellWithEnv(t, convoScreenCommandWithTmux("tmux", rf[3], "", staleTarget), "", baseEnv); code != exitTmuxPaneMoved || strings.TrimSpace(out) != "" {
		t.Fatalf("screen after server restart: code=%d out=%q, want 22 and empty", code, out)
	}
	if out, code := runShellWithEnv(t, tmuxReadPaneScreenCommand(rf[2], srvPID, rf[0], rf[3]), "", baseEnv); code != exitTmuxPaneMoved || strings.TrimSpace(out) != "" {
		t.Fatalf("notify screen after server restart: code=%d out=%q, want 22 and empty", code, out)
	}
	if out, code := runShellWithEnv(t, convoGatedWithTmux("", "tmux", "work", rf[3], "", pid, start, sid, "keys", []string{"x"}, 0, staleTarget), "", baseEnv); code != exitTmuxPaneMoved {
		t.Fatalf("send after server restart: code=%d out=%q, want 22", code, out)
	}
	if out, code := runShellWithEnv(t, "sh -c "+sshx.QuoteShell(claudeRewindTmuxPaneShWithIdentity(rf[3], staleTarget)), "", baseEnv); code != 38 {
		t.Fatalf("rewind after server restart: code=%d out=%q, want 38", code, out)
	}
}

// TestTmuxStep2MultiKeyStopsWhenPaneMovedMidSequence verifies that BOTH
// convoGatedWithTmux and claudeRewindPressShWithTmux re-verify tmux ownership
// immediately before EVERY key in a multi-key sequence and stop without sending
// key 2 if the pane moves to another session after key 1.
func TestTmuxStep2MultiKeyStopsWhenPaneMovedMidSequence(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	const sid = "33333333-4444-4555-8666-777777777777"
	tid := tmuxTargetID{SessionID: "$0", ServerPID: "504"}

	t.Run("convoGated_multi_key", func(t *testing.T) {
		binDir := t.TempDir()
		home := t.TempDir()
		keyLog := filepath.Join(t.TempDir(), "keys.log")
		movedFlag := filepath.Join(t.TempDir(), "moved")

		// Spawn a real sleeping child with clean tmux env and fake Claude session file.
		proc := exec.Command("sleep", "30")
		proc.Env = append(cleanTmuxEnv(t.TempDir()), "TMUX=/tmp/tmux-1000/default,504,0", "TMUX_PANE=%1")
		if err := proc.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = proc.Process.Kill()
			_ = proc.Wait()
		})
		pid := int64(proc.Process.Pid)
		statBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			t.Fatal(err)
		}
		s := string(statBytes)
		fields := strings.Fields(s[strings.LastIndex(s, ") ")+2:])
		start, _ := strconv.ParseInt(fields[19], 10, 64)
		ttyPath, _ := os.Readlink(fmt.Sprintf("/proc/%d/fd/0", pid))
		sessDir := filepath.Join(home, ".claude", "sessions")
		_ = os.MkdirAll(sessDir, 0o755)
		_ = os.WriteFile(filepath.Join(sessDir, fmt.Sprintf("%d.json", pid)), []byte(fmt.Sprintf(`{"sessionId":%q,"procStart":%d,"status":"idle"}`, sid, start)), 0o644)

		tmuxStub := fmt.Sprintf(`#!/bin/sh
if [ "$1" = -u ]; then shift; fi
case "$1" in
  display-message)
    case "$*" in
      *pane_tty*) printf '%%s\n' %q ;;
      *session_id*)
        if [ -f %q ]; then printf '%%s\n' '504 $9 %%1'; else printf '%%s\n' '504 $0 %%1'; fi ;;
    esac
    exit 0 ;;
  send-keys)
    printf '%%s\n' "$*" >> %q
    printf moved > %q
    exit 0 ;;
esac
exit 0
`, ttyPath, movedFlag, keyLog, movedFlag)
		if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(tmuxStub), 0o755); err != nil {
			t.Fatal(err)
		}

		// Use gate "enter" and patch foreground check via fake stat only if pgrp!=tpgid.
		// If sleep is not foreground on this test runner's tty, fall back to selfPID which
		// always has a valid stat; verify pgrp==tpgid first.
		if fields[2] != fields[5] {
			t.Skip("child process is not foreground on test tty")
		}
		cmd := convoGatedWithTmux("", "tmux", "work", "%1", "", pid, start, sid, "keys", []string{"Up", "Down", "Enter"}, 0, tid)
		env := append(cleanTmuxEnv(t.TempDir()), "PATH="+binDir+":"+os.Getenv("PATH"), "HOME="+home, "XDG_RUNTIME_DIR="+t.TempDir(), "TMPDIR="+t.TempDir())
		_, code := runShellWithEnv(t, cmd, "", env)
		if code != exitTmuxPaneMoved {
			t.Fatalf("expected exit %d when pane moved between keys, got %d", exitTmuxPaneMoved, code)
		}
		loggedBytes, _ := os.ReadFile(keyLog)
		lines := strings.Split(strings.TrimSpace(string(loggedBytes)), "\n")
		if len(lines) != 1 || !strings.Contains(lines[0], "Up") {
			t.Fatalf("expected only 1st key 'Up' before move, got: %q", string(loggedBytes))
		}
	})

	t.Run("rewind_press_multi_key", func(t *testing.T) {
		const pid = int64(4242)
		const start = int64(987654)
		binDir, homeDir, fakeProc, _ := setupFakeRewindHost(t, pid, start, sid, "%1", "")
		keyLog := filepath.Join(t.TempDir(), "keys.log")
		movedFlag := filepath.Join(t.TempDir(), "moved")

		stub := "#!/bin/sh\n" +
			"case \"$1\" in -u) shift ;; esac\n" +
			"case \"$1\" in\n" +
			"  display-message)\n" +
			"    if [ -f " + sshx.QuoteShell(movedFlag) + " ]; then echo '504 $9 %1 9001 0 /dev/pts/9'; else echo '504 $0 %1 9001 0 /dev/pts/9'; fi ;;\n" +
			"  send-keys)\n" +
			"    echo \"$*\" >> " + sshx.QuoteShell(keyLog) + "\n" +
			"    printf moved > " + sshx.QuoteShell(movedFlag) + " ;;\n" +
			"esac\n"
		if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}

		sh, err := claudeRewindPressShWithTmux("tmux", "%1", "", "9001", pid, start, sid, []string{"esc", "esc"}, tid)
		if err != nil {
			t.Fatal(err)
		}
		_, code := runRewindSh(t, sh, binDir, homeDir, fakeProc)
		if code != 38 {
			t.Fatalf("rewind press mid-sequence move exited %d, want 38 (pane_moved)", code)
		}
		loggedBytes, _ := os.ReadFile(keyLog)
		lines := strings.Split(strings.TrimSpace(string(loggedBytes)), "\n")
		if len(lines) != 1 || !strings.Contains(lines[0], "Escape") {
			t.Fatalf("expected only 1st Escape before pane moved, got %q", string(loggedBytes))
		}
	})
}

// TestTmuxStep2CorraldProtocolCompat verifies protocol compatibility between
// gateway and old vs new corrald daemons:
//   - Old corrald (lacking FeatureTmuxPaneOwnership): BOTH runGated and
//     tryCorraldLocate MUST fall back to SSH (never skip ownership checks).
//   - New corrald (advertising FeatureTmuxPaneOwnership): runGated sends
//     pane.send with SessionID & ServerPID (mapping exit 22 to ExitError{22}),
//     and tryCorraldLocate sends agent.locate with TmuxSessionID & TmuxServerPID.
func TestTmuxStep2CorraldProtocolCompat(t *testing.T) {
	newCompatEnv := func(t *testing.T, features []string, onRPC func(conn net.Conn, req proto.Request)) (*Server, *term.Session, *atomic.Int32) {
		t.Helper()
		sockDir, err := os.MkdirTemp("", "cd-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sockPath := filepath.Join(sockDir, "d.sock")
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })

		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					for {
						var req proto.Request
						if err := proto.ReadJSON(c, &req); err != nil {
							return
						}
						switch req.Method {
						case proto.MethodDaemonHello:
							resBytes, _ := json.Marshal(proto.HelloResult{
								Version:  "0.4.0",
								Release:  2000,
								Protocol: proto.Protocol,
								Epoch:    "ep-1",
								PID:      os.Getpid(),
								Manifest: proto.DefaultManifest(),
								State:    proto.StateRunning,
								Features: features,
							})
							_ = proto.WriteJSON(c, proto.Response{ID: req.ID, Result: resBytes})
							continue
						case proto.MethodDaemonHealth:
							resBytes, _ := json.Marshal(proto.HealthResult{
								Caps: map[string]string{
									"locate": "ok", "tails": "ok", "watch": "ok",
									"pane.send": "ok", "pane.answer": "ok",
								},
							})
							_ = proto.WriteJSON(c, proto.Response{ID: req.ID, Result: resBytes})
							continue
						}
						onRPC(c, req)
					}
				}(conn)
			}
		}()

		st, err := store.OpenMemory()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		ctx := context.Background()
		u, err := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
		if err != nil {
			t.Fatal(err)
		}
		h, err := st.CreateHost(ctx, &store.Host{
			OwnerID: u.ID, Name: "box", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
		})
		if err != nil {
			t.Fatal(err)
		}
		manifestBytes, err := proto.MarshalManifest(proto.DefaultManifest())
		if err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID:           h.ID,
			State:            gw.StateRunning,
			BoundFingerprint: "fp-compat",
			BoundUsername:    "alice",
			BoundGateway:     "gw-compat",
			ManifestJSON:     string(manifestBytes),
			Version:          "0.4.0",
			Release:          2000,
		}); err != nil {
			t.Fatal(err)
		}
		_ = st.RecordSSHVerified(ctx, h.ID, "fp-compat", "alice")

		var sshCount atomic.Int32
		sshSrv := testutil.StartSSHServer(t, "alice", "pass", t.TempDir())
		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "corral-send-") {
					_, _ = io.Copy(io.Discard, ch)
					sshCount.Add(1)
					_, _ = ch.Write([]byte("ssh-fallback-ok\n"))
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		sshSrv.HandleChannel(func(nc ssh.NewChannel) bool {
			if nc.ChannelType() != "direct-streamlocal@openssh.com" {
				return false
			}
			var payload struct {
				SocketPath string
				Reserved0  string
				Reserved1  uint32
			}
			if err := ssh.Unmarshal(nc.ExtraData(), &payload); err != nil {
				_ = nc.Reject(ssh.ConnectionFailed, "bad payload")
				return true
			}
			uconn, err := net.Dial("unix", payload.SocketPath)
			if err != nil {
				_ = nc.Reject(ssh.ConnectionFailed, err.Error())
				return true
			}
			ch, reqs, err := nc.Accept()
			if err != nil {
				_ = uconn.Close()
				return true
			}
			go ssh.DiscardRequests(reqs)
			go func() { defer ch.Close(); defer uconn.Close(); _, _ = io.Copy(uconn, ch) }()
			go func() { defer ch.Close(); defer uconn.Close(); _, _ = io.Copy(ch, uconn) }()
			return true
		})

		sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
			User: "alice", Auth: []ssh.AuthMethod{ssh.Password("pass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sshClient.Close() })

		mgr := gw.NewManager(gw.ManagerConfig{
			Store:               st,
			SSH:                 &testGatedSSHProvider{client: sshClient, fp: "fp-compat", user: "alice"},
			Dist:                &gw.Dist{Version: "0.4.0", Release: 2000, Manifest: proto.DefaultManifest(), ManifestHash: "mh"},
			GatewayID:           "gw-compat",
			GatewayVersion:      "0.4.0",
			CapFailureThreshold: 3,
			ProbeOverride: func(ctx context.Context, c *ssh.Client) (*gw.HostProbe, error) {
				return &gw.HostProbe{
					OS:           "Linux",
					Arch:         runtime.GOARCH,
					MachineID:    "aabbccddeeff",
					Home:         sockDir,
					UID:          strconv.Itoa(os.Geteuid()),
					HomeWritable: true,
					LibDir:       sockDir,
					StateDir:     sockDir,
					SocketPath:   sockPath,
					HasSymlink:   true,
					HasInstall:   true,
				}, nil
			},
		})
		t.Cleanup(func() { mgr.Close() })

		mgr.OnHostConnected(ctx, u.ID, h.ID, "alice", "fp-compat", "alice", sshClient)
		if _, ok := mgr.ClientForCap(u.ID, h.ID, "pane.send"); !ok {
			t.Fatal("expected corrald client to be connected for pane.send")
		}
		tm := term.NewManager(time.Hour, 10)
		t.Cleanup(func() { tm.Shutdown() })
		res, err := tm.Reserve(u.ID)
		if err != nil {
			t.Fatal(err)
		}
		sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
		defer scancel()
		sess, err := tm.Start(sctx, res, u.ID, h.ID, "box", sshClient, term.StartOptions{
			Cols: 80, Rows: 24,
		})
		if err != nil {
			t.Fatal(err)
		}
		sess.SetPersistence(store.PersistTmux)
		sess.TmuxSession = "work"
		sess.SetTmuxIdentity("$0", "504", "/tmp/tmux-1000/default")
		srv := &Server{store: st}
		srv.setCorraldManager(mgr)
		return srv, sess, &sshCount
	}

	t.Run("old_corrald_without_feature_falls_back_to_ssh", func(t *testing.T) {
		var sendOrLocateRPC atomic.Int32
		srv, sess, sshCount := newCompatEnv(t, []string{proto.FeatureConditionalShutdown}, func(conn net.Conn, req proto.Request) {
			if req.Method == proto.MethodPaneSend || req.Method == proto.MethodAgentLocate {
				sendOrLocateRPC.Add(1)
			}
		})
		out, err := srv.runGated(context.Background(), sess, gatedReq{
			Gate: "enter", Mode: "tmux", Session: "work", Pane: "%1",
			PID: 100, Start: 200, SID: "11111111-1111-4111-8111-111111111111",
			Keys: []string{"Up"}, What: "reply",
		})
		if err != nil || string(out) != "ssh-fallback-ok\n" {
			t.Fatalf("old corrald runGated = (%q, %v), want ssh fallback ok", string(out), err)
		}
		if sendOrLocateRPC.Load() != 0 || sshCount.Load() != 1 {
			t.Fatalf("old corrald must fall back to SSH without calling pane.send: rpc=%d ssh=%d", sendOrLocateRPC.Load(), sshCount.Load())
		}
		if _, ok := srv.tryCorraldLocate(context.Background(), sess, proto.AgentLocateParams{
			Mode: "tmux", TmuxName: "work", TmuxPane: "%1", TmuxSessionID: "$0", TmuxServerPID: "504",
		}); ok {
			t.Fatal("old corrald tryCorraldLocate must return false (fallback to SSH) for tmux pane target")
		}
		if sendOrLocateRPC.Load() != 0 {
			t.Fatalf("old corrald must not invoke agent.locate for tmux pane target: rpc=%d", sendOrLocateRPC.Load())
		}
	})

	t.Run("new_corrald_with_feature_passes_identity_and_maps_exit_22", func(t *testing.T) {
		var gotSend proto.PaneSendParams
		var gotLocate proto.AgentLocateParams
		srv, sess, sshCount := newCompatEnv(t, proto.DefaultFeatures(), func(conn net.Conn, req proto.Request) {
			switch req.Method {
			case proto.MethodPaneSend:
				_ = json.Unmarshal(req.Params, &gotSend)
				resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: exitTmuxPaneMoved})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			case proto.MethodAgentLocate:
				_ = json.Unmarshal(req.Params, &gotLocate)
				resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte("tmux=%0 504 /dev/pts/1\x00paneother=1\x00")})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			}
		})
		_, err := srv.runGated(context.Background(), sess, gatedReq{
			Gate: "enter", Mode: "tmux", Session: "work", Pane: "%1",
			PID: 100, Start: 200, SID: "11111111-1111-4111-8111-111111111111",
			Keys: []string{"Up"}, What: "reply",
		})
		if !isPaneMovedExit(err) {
			t.Fatalf("new corrald exit 22 err = %v, want isPaneMovedExit", err)
		}
		if gotSend.SessionID != "$0" || gotSend.ServerPID != "504" {
			t.Fatalf("pane.send missing identity: %+v", gotSend)
		}
		if sshCount.Load() != 0 {
			t.Fatalf("new corrald must not fall back to SSH on exit 22: ssh=%d", sshCount.Load())
		}
		locOut, ok := srv.tryCorraldLocate(context.Background(), sess, proto.AgentLocateParams{
			Mode: "tmux", TmuxName: "work", TmuxPane: "%1",
		})
		if !ok {
			t.Fatal("new corrald tryCorraldLocate expected ok=true")
		}
		if gotLocate.TmuxSessionID != "$0" || gotLocate.TmuxServerPID != "504" {
			t.Fatalf("agent.locate missing auto-populated identity: %+v", gotLocate)
		}
		if parsed := parseConvoLocate(string(locOut)); !parsed.paneOther {
			t.Fatalf("expected parsed.paneOther=true, got %+v", parsed)
		}
	})

	t.Run("non_default_socket_falls_back_to_ssh_without_feature", func(t *testing.T) {
		var rpcCount atomic.Int32
		feats := make([]string, 0, len(proto.DefaultFeatures()))
		for _, f := range proto.DefaultFeatures() {
			if f != proto.FeatureTmuxCustomSocket {
				feats = append(feats, f)
			}
		}
		srv, sess, sshCount := newCompatEnv(t, feats, func(conn net.Conn, req proto.Request) {
			if req.Method == proto.MethodPaneSend || req.Method == proto.MethodAgentLocate {
				rpcCount.Add(1)
			}
		})
		out, err := srv.runGated(context.Background(), sess, gatedReq{
			Gate: "enter", Mode: "tmux", Session: "work",
			TmuxSessionID: "$0", TmuxServerPID: "504", TmuxSocket: "/tmp/tmux-1000/custom",
			Pane: "%1", PID: 100, Start: 200, SID: "11111111-1111-4111-8111-111111111111",
			Keys: []string{"Up"}, What: "reply",
		})
		if err != nil || string(out) != "ssh-fallback-ok\n" {
			t.Fatalf("custom socket runGated = (%q, %v), want ssh fallback ok", string(out), err)
		}
		if rpcCount.Load() != 0 || sshCount.Load() != 1 {
			t.Fatalf("custom socket without feature must fall back to SSH: rpc=%d ssh=%d", rpcCount.Load(), sshCount.Load())
		}
	})

	t.Run("non_default_socket_uses_corrald_with_feature", func(t *testing.T) {
		var gotSend proto.PaneSendParams
		var gotLocate proto.AgentLocateParams
		srv, sess, sshCount := newCompatEnv(t, proto.DefaultFeatures(), func(conn net.Conn, req proto.Request) {
			switch req.Method {
			case proto.MethodPaneSend:
				_ = json.Unmarshal(req.Params, &gotSend)
				resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, Out: []byte("corrald-sock-ok\n")})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			case proto.MethodAgentLocate:
				_ = json.Unmarshal(req.Params, &gotLocate)
				resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte("tmux=%1 504 /dev/pts/1\x00panetty=/dev/pts/1\x00")})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			}
		})
		out, err := srv.runGated(context.Background(), sess, gatedReq{
			Gate: "enter", Mode: "tmux", Session: "work",
			TmuxSessionID: "$0", TmuxServerPID: "504", TmuxSocket: "/tmp/tmux-1000/custom",
			Pane: "%1", PID: 100, Start: 200, SID: "11111111-1111-4111-8111-111111111111",
			Keys: []string{"Up"}, What: "reply",
		})
		if err != nil || string(out) != "corrald-sock-ok\n" {
			t.Fatalf("custom socket corrald runGated = (%q, %v), want corrald-sock-ok", string(out), err)
		}
		if gotSend.TmuxSocket != "/tmp/tmux-1000/custom" || sshCount.Load() != 0 {
			t.Fatalf("pane.send socket=%q ssh=%d, want /tmp/tmux-1000/custom and 0", gotSend.TmuxSocket, sshCount.Load())
		}
		if _, ok := srv.tryCorraldLocate(context.Background(), sess, proto.AgentLocateParams{
			Mode: "tmux", TmuxName: "work", TmuxPane: "%1", TmuxSocket: "/tmp/tmux-1000/custom",
		}); !ok {
			t.Fatal("tryCorraldLocate with custom socket feature expected ok=true")
		}
		if gotLocate.TmuxSocket != "/tmp/tmux-1000/custom" {
			t.Fatalf("agent.locate socket = %q, want /tmp/tmux-1000/custom", gotLocate.TmuxSocket)
		}
	})
}

// TestTmuxStep2ReadEndpointsRejectMovedPaneAndRevokeState verifies that once a
// tmux pane is moved to another session, EVERY per-pane read endpoint
// (conversation, turns, image, subagent, subagents, side, rewind) refuses
// access with pane_not_in_session / pane_moved and revokes derived caches and
// active looks.
func TestTmuxStep2ReadEndpointsRejectMovedPaneAndRevokeState(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	dir := t.TempDir()
	const sid = "11111111-2222-4333-8444-555555555501"
	const msgUUID = "22222222-3333-4444-8555-666666666602"
	logPath := filepath.Join(dir, sid+".jsonl")
	_ = os.WriteFile(logPath, []byte(`{"type":"user","uuid":"`+msgUUID+`","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)

	var moved atomic.Bool
	srv := h.sshServer(dir)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case cmd == tmuxResolveSessionIDCommand("dev"):
			return sshExecReply("$0 504 /tmp/tmux-1000/default\n", 0)
		case strings.Contains(cmd, "corral 'tmux_all'"):
			sessForPane1 := "$0\x1fdev"
			if moved.Load() {
				sessForPane1 = "$1\x1fother"
			}
			row0 := "/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fclaude\x1f/w\x1f1\x1f0\x1f0\x1fmain"
			row1 := "/tmp/tmux-1000/default\x1f504\x1f" + sessForPane1 + "\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%1\x1f1\x1f101\x1f/dev/pts/1\x1fclaude\x1f/w\x1f0\x1f0\x1f0\x1fother"
			out := fmt.Sprintf("tmuxpanes=%s\n%s\x00hostnow=%d\x00pid=201\nstart=999\nbtime=1000\nhz=100\nfg=1\nprocstart=999\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/w\nanc=101:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,504,0\nTMUX_PANE=%%1\x00",
				row0, row1, time.Now().Unix(), sid, logPath, time.Now().Unix())
			return sshExecReply(out, 0)
		case strings.Contains(cmd, "#{pid} #{session_id} #{pane_id} #{pane_tty} #{pane_title}"):
			if moved.Load() {
				return sshExecReply("paneother=1\x00", 0)
			}
			return sshExecReply("panetty=/dev/pts/1\x00panetitle=work\x00", 0)
		case strings.Contains(cmd, "#{pid} #{session_id} #{pane_id} #{pane_pid} #{pane_dead} #{pane_tty}"):
			if moved.Load() {
				return sshExecReply("", 38)
			}
			return sshExecReply("504 101 0 /dev/pts/1\n", 0)
		case strings.Contains(cmd, "paneother=1"):
			if moved.Load() {
				return sshExecReply("tmux=%0 504 /dev/pts/0\x00paneother=1\x00", 0)
			}
			return sshExecReply("tmux=%0 504 /dev/pts/0\x00panetty=/dev/pts/1\x00", 0)
		}
		return nil
	})

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "tmux", "tmux_session": "dev",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(hr.json()["id"].(float64))})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)

	// Open pane %1 while it belongs to $0 (populates cached convo state + look).
	look := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	rOK := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251&look=%s", sessID, look), nil)
	mustStatus(t, rOK, http.StatusOK, "open pane %1 before move")
	if avail, _ := rOK.json()["available"].(bool); !avail {
		t.Fatalf("expected pane %%1 conversation available before move, got %s", rOK.Body)
	}
	if !h.srv.looks.recent(sessID, "%1") {
		t.Fatal("expected look registered for %1 before move")
	}

	// Seed derived caches (turns, images, subScans) for %1 to prove they get revoked.
	key := sessID + "\x00%1"
	subScanKey := logPath + "\x00false\x00" + sessID
	h.srv.turns.get(key)
	h.srv.subScans.put(subScanKey, []subScanAgent{{ID: "a1"}}, time.Now())
	imgKey := imageKey{sess: sessID, log: logPath, uuid: msgUUID}
	_, _ = images.of(context.Background(), imgKey, func(context.Context) (*imagePics, error) {
		return &imagePics{pics: [][]byte{[]byte("png")}, kinds: []string{"image/png"}}, nil
	})

	// Now move pane %1 to session $1 and invalidate watcher freshness so verifyTmuxPaneAccess runs!
	moved.Store(true)
	h.srv.tmuxWatch.invalidate(sessID)

	// 1. GET /conversation?pane=%251&look=... -> 403 pane_not_in_session, revokes state & look, never registers new look!
	look2 := "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"
	rConvo := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251&look=%s", sessID, look2), nil)
	if rConvo.Status != http.StatusForbidden || rConvo.code() != "pane_not_in_session" {
		t.Fatalf("GET /conversation after move = %d %s, want 403 pane_not_in_session", rConvo.Status, rConvo.Body)
	}
	if h.srv.looks.recent(sessID, "%1") {
		t.Fatal("look must be cleared and never re-registered after pane moved")
	}
	if st := h.srv.convos.peek(key); st != nil {
		st.mu.Lock()
		hasBind := st.bind != nil || st.log != ""
		st.mu.Unlock()
		if hasBind {
			t.Fatal("cached convo bind/log was not revoked after pane moved")
		}
	}
	images.mu.Lock()
	_, imgKept := images.kept[imgKey]
	images.mu.Unlock()
	if imgKept {
		t.Fatal("image cache was not revoked after pane moved")
	}
	if _, ok := h.srv.subScans.get(subScanKey, time.Minute, time.Now()); ok {
		t.Fatal("subScan cache was not revoked after pane moved")
	}

	// 2. All other per-pane read endpoints MUST also reject with 403 pane_not_in_session!
	for _, ep := range []struct {
		name string
		path string
	}{
		{"turns", fmt.Sprintf("/api/sessions/%s/conversation/turns?pane=%%251", sessID)},
		{"image", fmt.Sprintf("/api/sessions/%s/conversation/image?pane=%%251&from=%s.0", sessID, msgUUID)},
		{"subagent", fmt.Sprintf("/api/sessions/%s/conversation/subagent?pane=%%251&agent=1234567", sessID)},
		{"subagents", fmt.Sprintf("/api/sessions/%s/conversation/subagents?pane=%%251", sessID)},
	} {
		r := admin.do("GET", ep.path, nil)
		if r.Status != http.StatusForbidden || r.code() != "pane_not_in_session" {
			t.Fatalf("%s after move = %d %s, want 403 pane_not_in_session", ep.name, r.Status, r.Body)
		}
	}

	// 3. POST /conversation/side -> 403 pane_not_in_session.
	rSide := admin.do("POST", fmt.Sprintf("/api/sessions/%s/conversation/side", sessID), map[string]any{
		"pane": "%1", "pid": 201, "start": 999, "session": sid, "question": "what?",
	})
	if rSide.Status != http.StatusForbidden || rSide.code() != "pane_not_in_session" {
		t.Fatalf("POST /conversation/side after move = %d %s, want 403 pane_not_in_session", rSide.Status, rSide.Body)
	}

	// 4. POST /conversation/rewind -> 409 pane_moved.
	rRewind := admin.do("POST", fmt.Sprintf("/api/sessions/%s/conversation/rewind", sessID), map[string]any{
		"pane": "%1", "pid": 201, "start": 999, "session": sid, "message_id": msgUUID,
	})
	if rRewind.Status != http.StatusConflict || rRewind.code() != "pane_moved" {
		t.Fatalf("POST /conversation/rewind after move = %d %s, want 409 pane_moved", rRewind.Status, rRewind.Body)
	}
}

// TestTmuxStep2SeenPersistenceAcrossGatewayRestart verifies that marking a
// "done" tmux pane seen via POST /api/sessions/{id}/herdr/panes/%250/seen
// persists into SQLite agent_seen, survives a gateway restart (fresh Server &
// tmuxWatchManager over the same DB even when the pane is scanned within the 8s
// active write window), and still allows genuinely new turns to become "done".
func TestTmuxStep2SeenPersistenceAcrossGatewayRestart(t *testing.T) {
	dataDir := t.TempDir()
	st1, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	u, err := st1.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	if err != nil {
		t.Fatal(err)
	}
	host, err := st1.CreateHost(ctx, &store.Host{
		OwnerID: u.ID, Name: "box", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	userID, hostID := u.ID, host.ID
	const sid = "aaaaaaaa-1111-4222-8333-444444444444"
	baseSec := int64(1700000100)

	makeScanOut := func(hostNowSec, logMtimeSec int64, status string) []byte {
		row := "/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fclaude\x1f/w\x1f1\x1f0\x1f0\x1fwork"
		proc := fmt.Sprintf("pid=200\nstart=777\nbtime=1000\nhz=100\nfg=1\nprocstart=777\nsid=%s\nlog=/w/s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/0\ncwd=/w\nanc=100:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,504,0\nTMUX_PANE=%%0",
			sid, logMtimeSec, status)
		return []byte(fmt.Sprintf("tmuxpanes=%s\x00hostnow=%d\x00%s\x00", row, hostNowSec, proc))
	}

	// Gateway instance 1: working -> done -> markSeenRound persists to SQLite.
	srv1 := &Server{store: st1}
	srv1.tmuxWatch = tmuxWatchManager{s: srv1}
	now1 := time.Unix(baseSec+20, 0)
	srv1.tmuxWatch.nowFn = func() time.Time { return now1 }

	var scanPayload atomic.Value
	scanPayload.Store(makeScanOut(baseSec, baseSec, "busy"))
	srv1.tmuxWatch.scanFn = func(context.Context, *ssh.Client) ([]byte, error) {
		return scanPayload.Load().([]byte), nil
	}
	sess1 := &term.Session{ID: "tmux-seen-0001", OwnerID: userID, HostID: hostID, HostName: "box", HostConfig: hostConfig(host), Persistence: store.PersistTmux, TmuxSession: "dev"}
	sess1.SetTmuxIdentity("$0", "504", "/tmp/tmux-1000/default")
	w1 := attachTmuxWatcherNoLoop(&srv1.tmuxWatch, sess1, host)
	defer srv1.tmuxWatch.remove(sess1)
	w1.scanOnce(ctx) // scan 1: working
	scanPayload.Store(makeScanOut(baseSec+10, baseSec, "idle"))
	w1.scanOnce(ctx) // scan 2: working -> done

	round, status, _, ok := srv1.tmuxWatch.currentRound(sess1.ID, "%0")
	if !ok || status != herdr.StatusDone {
		t.Fatalf("before seen: ok=%v status=%q, want done", ok, status)
	}
	marked, err := srv1.tmuxWatch.markSeenRound(ctx, sess1, "%0", round, sid)
	if err != nil || !marked {
		t.Fatalf("markSeenRound = (%v, %v), want (true, nil)", marked, err)
	}
	_, statusAfter, _, _ := srv1.tmuxWatch.currentRound(sess1.ID, "%0")
	if statusAfter != herdr.StatusIdle {
		t.Fatalf("after seen: status=%q, want idle", statusAfter)
	}
	srv1.tmuxWatch.remove(sess1)
	_ = st1.Close()

	// Simulate gateway restart: reopen the SAME SQLite file with a brand-new Server & watcher!
	st2, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()

	srv2 := &Server{store: st2}
	srv2.tmuxWatch = tmuxWatchManager{s: srv2}
	srv2.tmuxWatch.nowFn = func() time.Time { return time.Unix(baseSec+25, 0) }
	// On scan 1 after restart, simulate no explicit status and hostNow within 8s of baseSec
	// (so inferTmuxRawStatus initially infers working), then on scan 2 hostNow > baseSec+8s (idle)
	// with the EXACT same logMtime == baseSec!
	var scanPayload2 atomic.Value
	scanPayload2.Store(makeScanOut(baseSec+3, baseSec, ""))
	srv2.tmuxWatch.scanFn = func(context.Context, *ssh.Client) ([]byte, error) {
		return scanPayload2.Load().([]byte), nil
	}
	sess2 := &term.Session{ID: "tmux-seen-0002", OwnerID: userID, HostID: hostID, HostName: "box", HostConfig: hostConfig(host), Persistence: store.PersistTmux, TmuxSession: "dev"}
	sess2.SetTmuxIdentity("$0", "504", "/tmp/tmux-1000/default")
	w2 := attachTmuxWatcherNoLoop(&srv2.tmuxWatch, sess2, host)
	defer srv2.tmuxWatch.remove(sess2)
	w2.scanOnce(ctx) // loads agent_seen from SQLite; sees working within 8s window
	scanPayload2.Store(makeScanOut(baseSec+15, baseSec, "idle"))
	w2.scanOnce(ctx) // same turn finishes -> MUST stay idle (NOT done!)

	_, statusAfterRestart, _, ok := srv2.tmuxWatch.currentRound(sess2.ID, "%0")
	if !ok || statusAfterRestart != herdr.StatusIdle {
		t.Fatalf("after restart for already-seen turn: status=%q, want idle", statusAfterRestart)
	}

	// Now a genuinely NEW turn writes the log at baseSec+40 -> working -> idle MUST become done!
	scanPayload2.Store(makeScanOut(baseSec+40, baseSec+40, "busy"))
	w2.scanOnce(ctx)
	scanPayload2.Store(makeScanOut(baseSec+50, baseSec+40, "idle"))
	w2.scanOnce(ctx)
	_, statusNewTurn, _, _ := srv2.tmuxWatch.currentRound(sess2.ID, "%0")
	if statusNewTurn != herdr.StatusDone {
		t.Fatalf("new turn after restart: status=%q, want done", statusNewTurn)
	}
}

// TestTmuxStep2SeenEndpointAndLookUnlook tests the HTTP routes:
//   - POST /api/sessions/{id}/herdr/panes/%250/seen clears done -> idle for tmux
//   - GET /conversation?pane=%250&look=<id> registers look
//   - POST /conversation/unlook clears look for tmux panes
func TestTmuxStep2SeenEndpointAndLookUnlook(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	dir := t.TempDir()
	const sid = "55555555-6666-4777-8888-999999999999"
	logPath := filepath.Join(dir, sid+".jsonl")
	_ = os.WriteFile(logPath, []byte(`{"type":"user","uuid":"u1","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)

	var procStatus atomic.Value
	procStatus.Store("busy")
	srv := h.sshServer(dir)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case cmd == tmuxResolveSessionIDCommand("dev"):
			return sshExecReply("$0 504 /tmp/tmux-1000/default\n", 0)
		case strings.Contains(cmd, "corral 'tmux_all'"):
			row0 := "/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fclaude\x1f/w\x1f1\x1f0\x1f0\x1fmain"
			out := fmt.Sprintf("tmuxpanes=%s\x00hostnow=%d\x00pid=200\nstart=999\nbtime=1000\nhz=100\nfg=1\nprocstart=999\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/0\ncwd=/w\nanc=100:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,504,0\nTMUX_PANE=%%0\x00",
				row0, time.Now().Unix(), sid, logPath, time.Now().Unix(), procStatus.Load().(string))
			return sshExecReply(out, 0)
		case strings.Contains(cmd, "#{pid} #{session_id} #{pane_id} #{pane_tty} #{pane_title}"):
			return sshExecReply("panetty=/dev/pts/0\x00panetitle=main\x00", 0)
		}
		return nil
	})

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "tmux", "tmux_session": "dev",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(hr.json()["id"].(float64))})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)

	eventually(t, "initial working scan", func() bool {
		_, st, _, ok := h.srv.tmuxWatch.currentRound(sessID, "%0")
		return ok && st == herdr.StatusWorking
	})

	// Transition working -> done and verify POST .../herdr/panes/%250/seen clears it.
	procStatus.Store("idle")
	h.srv.tmuxWatch.nudge(sessID)
	var doneRound int64
	eventually(t, "done transition", func() bool {
		rn, st, _, ok := h.srv.tmuxWatch.currentRound(sessID, "%0")
		if ok && st == herdr.StatusDone {
			doneRound = rn
			return true
		}
		return false
	})

	rSeen := admin.do("POST", fmt.Sprintf("/api/sessions/%s/herdr/panes/%%250/seen", sessID), map[string]any{
		"round": doneRound, "session": sid,
	})
	mustStatus(t, rSeen, http.StatusOK, "POST tmux seen")
	if seen, _ := rSeen.json()["seen"].(bool); !seen {
		t.Fatalf("POST tmux seen = %s, want {\"seen\":true}", rSeen.Body)
	}
	if _, st, _, _ := h.srv.tmuxWatch.currentRound(sessID, "%0"); st != herdr.StatusIdle {
		t.Fatalf("after POST seen: status=%q, want idle", st)
	}

	// Verify look and unlook for tmux pane %0.
	const look = "cccccccc-dddd-4eee-8fff-111111111111"
	rLook := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%250&look=%s", sessID, look), nil)
	mustStatus(t, rLook, http.StatusOK, "GET conversation with look")
	if !h.srv.looks.recent(sessID, "%0") {
		t.Fatal("expected look to be active after GET /conversation?pane=%250&look=...")
	}
	rUnlook := admin.do("POST", fmt.Sprintf("/api/sessions/%s/conversation/unlook", sessID), map[string]any{
		"pane": "%0", "look": look,
	})
	mustStatus(t, rUnlook, http.StatusNoContent, "POST unlook tmux pane")
	if h.srv.looks.recent(sessID, "%0") {
		t.Fatal("expected look to be cleared after POST /conversation/unlook")
	}
}

// TestTmuxStep2ApprovalCardScreenParityAndRenameSSH reproduces both E2E bugs on
// a real isolated tmux server (SSH path):
//  1. Card screen read (convoScreenJoinedCommandWithTmux) and pre-send screen
//     read (convoScreenCommandWithTmux / convoGatedWithTmux reply:/screen:/panel:
//     gates) MUST agree byte-for-byte on a static inactive pane with trailing
//     blank rows, and approval menu reply MUST succeed (not exit 10 screen_changed).
//  2. After external `tmux rename-session -t '=dev:' dev-renamed`, inactive pane
//     send (text paste + Enter), screen read, approval reply, locate (both with
//     and without pane), and CWD/foreground queries MUST all succeed using
//     immutable session_id / pane_id even when passed the stale name "dev".
func TestTmuxStep2ApprovalCardScreenParityAndRenameSSH(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	socketName, tmpDir, tmuxBin := startIsolatedTmuxForWebTest(t)
	home := t.TempDir()
	xdgDir := t.TempDir()
	shTmp := t.TempDir()
	const sidA = "11111111-1111-4111-8111-111111111111"
	const sidC = "22222222-2222-4222-8222-222222222222"

	// Mirror e2e-scene.sh layout:
	//   Window 0 ("backend"):
	//     - paneA: static approval prompt (INACTIVE)
	//     - paneB: plain sleep (ACTIVE)
	//   Window 1 ("frontend"):
	//     - paneC: static idle prompt + cat (INACTIVE)
	promptCmd := `printf '[Claude-API] status=waiting\n────────────────────────────────────────\nBash command\n  Approve DB migration\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n'; exec cat`
	idleCmd := `printf '[Claude-Web] status=idle\n────────────────────────────────────────\n❯ \n────────────────────────────────────────\n'; IFS= read -r line; printf '\033[2J\033[HECHO:%s\n' "$line"; exec sleep 60`

	runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "new-session", "-d", "-s", "dev", "-n", "backend", "-x", "80", "-y", "24", "sh", "-c", promptCmd)
	paneA := runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "list-panes", "-t", "dev:backend", "-F", "#{pane_id}")
	paneB := runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "split-window", "-t", "dev:backend", "-h", "-P", "-F", "#{pane_id}", "sleep 60")
	paneC := runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "new-window", "-t", "dev", "-n", "frontend", "-P", "-F", "#{pane_id}", "sh", "-c", idleCmd)
	runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "select-window", "-t", "dev:backend")
	runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "select-pane", "-t", paneB)

	metaA := strings.Fields(runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", paneA, "#{socket_path} #{pid} #{session_id} #{pane_id} #{pane_tty}"))
	metaC := strings.Fields(runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", paneC, "#{socket_path} #{pid} #{session_id} #{pane_id} #{pane_tty}"))
	if len(metaA) < 5 || len(metaC) < 5 {
		t.Fatalf("unexpected pane metadata: A=%v C=%v", metaA, metaC)
	}
	sockPath, srvPID, sessID, ttyA, ttyC := metaA[0], metaA[1], metaA[2], metaA[4], metaC[4]
	tid := tmuxTargetID{SessionID: sessID, ServerPID: srvPID, SocketPath: sockPath}
	baseEnv := append(cleanTmuxEnv(tmpDir), "HOME="+home, "XDG_RUNTIME_DIR="+xdgDir, "TMPDIR="+shTmp)

	pidA, startA := waitForWebPaneProc(t, ttyA, home, sidA)
	pidC, startC := waitForWebPaneProc(t, ttyC, home, sidC)

	// Mark paneA as waiting for permission prompt (so reply:<digest> gate runs).
	writeSessionStatus := func(pid, start int64, sid, status, wf string) {
		t.Helper()
		p := filepath.Join(home, ".claude", "sessions", strconv.FormatInt(pid, 10)+".json")
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":%d,"status":%q,"waitingFor":%q}`, pid, sid, start, status, wf)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeSessionStatus(pidA, startA, sidA, "waiting", "permission prompt")
	writeSessionStatus(pidC, startC, sidC, "idle", "")

	// Wait until paneA and paneC finish printing their initial static screens.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		outA, rcA := runShellWithEnv(t, convoScreenCommandWithTmux("tmux", paneA, "", tid), "", baseEnv)
		outC, rcC := runShellWithEnv(t, convoScreenCommandWithTmux("tmux", paneC, "", tid), "", baseEnv)
		if rcA == 0 && strings.Contains(outA, "❯ 1. Yes") && rcC == 0 && strings.Contains(outC, "❯") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 1. Byte-for-byte parity between card read (convoScreenJoinedCommandWithTmux)
	//    and pre-send read (convoScreenCommandWithTmux) on static inactive paneA.
	joinedOut, rc := runShellWithEnv(t, convoScreenJoinedCommandWithTmux("tmux", paneA, "", tid), "", baseEnv)
	if rc != 0 {
		t.Fatalf("convoScreenJoinedCommandWithTmux failed: rc=%d out=%q", rc, joinedOut)
	}
	shown, _, ok := screenJoined([]byte(joinedOut))
	if !ok {
		t.Fatalf("screenJoined failed to parse framed output: %q", joinedOut)
	}
	plainOut, rc := runShellWithEnv(t, convoScreenCommandWithTmux("tmux", paneA, "", tid), "", baseEnv)
	if rc != 0 {
		t.Fatalf("convoScreenCommandWithTmux failed: rc=%d out=%q", rc, plainOut)
	}
	if !bytes.Equal(shown, []byte(plainOut)) {
		t.Fatalf("card screen bytes != pre-send screen bytes:\nshown len=%d %q\nplain len=%d %q", len(shown), string(shown), len(plainOut), plainOut)
	}
	if trailing := len(shown) - len(bytes.TrimRight(shown, "\n")); trailing < 5 {
		t.Fatalf("expected static 24-row tmux pane to include trailing blank rows, got only %d trailing newlines", trailing)
	}

	_, cardDigest, _ := screenOf(shown)
	_, plainDigest, _ := screenOf([]byte(plainOut))
	if cardDigest != plainDigest {
		t.Fatalf("cardDigest=%s != plainDigest=%s", cardDigest, plainDigest)
	}
	wantTarget, code, msg, ok := replyMenuTargetForScreen("claude", []byte(plainOut), cardDigest, []string{"enter"}, "")
	if !ok || !strings.Contains(wantTarget, "Yes") {
		t.Fatalf("replyMenuTargetForScreen = (%q, %q, %q, %v), want Yes target", wantTarget, code, msg, ok)
	}

	// 2. SSH reply:<cardDigest> gate MUST pass and send key to inactive paneA
	//    (previously failed with exit 10 because bs=$(...) stripped trailing newlines).
	replyCmd := convoGatedWithTmux("reply:"+cardDigest, "tmux", "dev", paneA, "", pidA, startA, sidA, "keys", []string{"Enter"}, 0, tid)
	if out, code := runShellWithEnv(t, replyCmd, "", baseEnv); code != 0 {
		t.Fatalf("reply:<digest> gate on static inactive paneA failed: code=%d out=%q", code, out)
	}
	// Verify active pane stayed paneB (never mutated tmux focus).
	if activeNow := runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", sessID, "#{pane_id}"); activeNow != paneB {
		t.Fatalf("active pane mutated after reply: got %s, want %s", activeNow, paneB)
	}

	// 3. Also verify screen:<digest> and panel:<digest> gates preserve trailing newlines!
	screenC, rc := runShellWithEnv(t, convoScreenCommandWithTmux("tmux", paneC, "", tid), "", baseEnv)
	if rc != 0 {
		t.Fatalf("screenC failed: rc=%d", rc)
	}
	_, digestC, _ := screenOf([]byte(screenC))
	screenGateCmd := convoGatedWithTmux("screen:"+digestC, "tmux", "dev", paneC, "", pidC, startC, sidC, "keys", []string{}, 0, tid)
	if out, code := runShellWithEnv(t, screenGateCmd, "", baseEnv); code != 0 {
		t.Fatalf("screen:<digest> gate on static inactive paneC failed: code=%d out=%q", code, out)
	}

	writeSessionStatus(pidA, startA, sidA, "waiting", "dialog open")
	colorA, rc := runShellWithEnv(t, convoColorScreenCommandWithTmux("tmux", paneA, "", tid), "", baseEnv)
	if rc != 0 {
		t.Fatalf("colorA failed: rc=%d", rc)
	}
	pDigestA := panelDigest([]byte(colorA))
	panelGateCmd := convoGatedWithTmux("panel:"+pDigestA, "tmux", "dev", paneA, "", pidA, startA, sidA, "keys", []string{}, 0, tid)
	if out, code := runShellWithEnv(t, panelGateCmd, "", baseEnv); code != 0 {
		t.Fatalf("panel:<digest> gate on static inactive paneA failed: code=%d out=%q", code, out)
	}
	writeSessionStatus(pidA, startA, sidA, "waiting", "permission prompt")

	// 4. External `tmux rename-session -t '=dev:' dev-renamed`:
	//    All operations using stale session name "dev" + immutable SessionID MUST succeed!
	runIsolatedTmuxWeb(t, tmuxBin, socketName, tmpDir, "rename-session", "-t", "=dev:", "dev-renamed")

	// 4a. Locate (both with paneC and without pane) succeeds via session_id.
	locWithPane, rc := runShellWithEnv(t, convoLocateTmuxWithIdentity("dev", sessID, srvPID, sockPath, paneC), "", baseEnv)
	if rc != 0 {
		t.Fatalf("convoLocateTmuxWithIdentity(paneC) after rename failed: rc=%d", rc)
	}
	parsedLoc := parseConvoLocate(locWithPane)
	if parsedLoc.paneOther || parsedLoc.paneMissing || parsedLoc.paneTTY != ttyC || parsedLoc.tmuxPID != srvPID {
		t.Fatalf("locate(paneC) after rename unexpected: %+v (want tty=%s pid=%s)", parsedLoc, ttyC, srvPID)
	}
	locNoPane, rc := runShellWithEnv(t, convoLocateTmuxWithIdentity("dev", sessID, srvPID, sockPath, ""), "", baseEnv)
	if rc != 0 {
		t.Fatalf("convoLocateTmuxWithIdentity(no pane) after rename failed: rc=%d", rc)
	}
	if parsedNoPane := parseConvoLocate(locNoPane); parsedNoPane.tmuxPID != srvPID || parsedNoPane.tmuxActive == "" {
		t.Fatalf("locate(no pane) after rename missing tmux active info: %+v", parsedNoPane)
	}

	// 4b. CWD & foreground commands target session_id after rename.
	for name, cmdStr := range map[string]string{
		"cwd":      tmuxCwdCommandWithIdentity("dev", tid),
		"pane_cwd": tmuxPaneCwdCommandWithIdentity("dev", paneC, tid),
		"fg":       tmuxForegroundCommandWithIdentity("dev", tid),
	} {
		out, rc := runShellWithEnv(t, cmdStr, "", baseEnv)
		if rc != 0 || strings.TrimSpace(out) == "" {
			t.Fatalf("%s after rename failed: rc=%d out=%q", name, rc, out)
		}
	}

	// 4c. Screen read + approval reply on inactive paneA after rename.
	joinedAfter, rc := runShellWithEnv(t, convoScreenJoinedCommandWithTmux("tmux", paneA, "", tid), "", baseEnv)
	if rc != 0 {
		t.Fatalf("screen joined after rename failed: rc=%d", rc)
	}
	shownAfter, _, ok := screenJoined([]byte(joinedAfter))
	if !ok {
		t.Fatalf("screenJoined after rename failed")
	}
	_, digestAfter, _ := screenOf(shownAfter)
	replyAfterCmd := convoGatedWithTmux("reply:"+digestAfter, "tmux", "dev", paneA, "", pidA, startA, sidA, "keys", []string{"Enter"}, 0, tid)
	if out, code := runShellWithEnv(t, replyAfterCmd, "", baseEnv); code != 0 {
		t.Fatalf("approval reply after rename failed: code=%d out=%q", code, out)
	}

	// 4d. Sending text (full paste-buffer + Enter) to inactive paneC after rename succeeds & lands on paneC!
	msgText := "e2e-hello-two"
	pasteCmd := convoGatedWithTmux("free", "tmux", "dev", paneC, "", pidC, startC, sidC, strconv.Itoa(len(msgText)), nil, 0, tid)
	if out, code := runShellWithEnv(t, pasteCmd, msgText, baseEnv); code != 0 {
		t.Fatalf("text send to inactive paneC after rename failed: code=%d out=%q", code, out)
	}
	// Verify both pasted text AND Enter arrived (echoed by read loop).
	deadline = time.Now().Add(3 * time.Second)
	var afterSend string
	for time.Now().Before(deadline) {
		afterSend, rc = runShellWithEnv(t, convoScreenCommandWithTmux("tmux", paneC, "", tid), "", baseEnv)
		if rc == 0 && strings.Contains(afterSend, "ECHO:"+msgText) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if rc != 0 || !strings.Contains(afterSend, "ECHO:"+msgText) {
		t.Fatalf("expected ECHO:%s in paneC screen after send, got rc=%d screen=%q", msgText, rc, afterSend)
	}
}

// TestTmuxStep2WatcherUpdatesDisplayNameOnExternalRename verifies that when a
// tmux session is externally renamed (`tmux rename-session`), the read-only
// watcher keeps all panes intact via immutable session_id, updates the session's
// display name (CurrentTmuxSession / MuxSession) and open_tabs row, and never
// mutates remote tmux state.
func TestTmuxStep2WatcherUpdatesDisplayNameOnExternalRename(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	dir := t.TempDir()
	const sid = "66666666-7777-4888-8999-aaaaaaaaaaaa"
	logPath := filepath.Join(dir, sid+".jsonl")
	_ = os.WriteFile(logPath, []byte(`{"type":"user","uuid":"u1","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)

	var sessName atomic.Value
	sessName.Store("dev")
	var sawMutatingTmux atomic.Bool
	srv := h.sshServer(dir)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		// Exclude `set-option` in the initial session startup command (`new-session ... \; set-option ... mouse on`);
		// watcher commands must never invoke any mutating tmux command.
		isStartup := strings.Contains(cmd, "new-session")
		if strings.Contains(cmd, "rename-session") || (!isStartup && strings.Contains(cmd, "set-option")) || strings.Contains(cmd, "select-pane") || strings.Contains(cmd, "select-window") {
			sawMutatingTmux.Store(true)
		}
		switch {
		case cmd == tmuxResolveSessionIDCommand("dev"):
			return sshExecReply("$0 504 /tmp/tmux-1000/default\n", 0)
		case strings.Contains(cmd, "corral 'tmux_all'"):
			curName := sessName.Load().(string)
			row0 := fmt.Sprintf("/tmp/tmux-1000/default\x1f504\x1f$0\x1f%s\x1f1\x1f@0\x1f0\x1fbackend\x1f1\x1f0\x1f0\x1f%%0\x1f0\x1f100\x1f/dev/pts/0\x1fbash\x1f/w\x1f1\x1f0\x1f0\x1fbox\x1fbash", curName)
			row2 := fmt.Sprintf("/tmp/tmux-1000/default\x1f504\x1f$0\x1f%s\x1f1\x1f@1\x1f1\x1ffrontend\x1f0\x1f0\x1f0\x1f%%2\x1f0\x1f102\x1f/dev/pts/2\x1fclaude\x1f/w\x1f0\x1f0\x1f0\x1fbox\x1fRefactor nav bar", curName)
			out := fmt.Sprintf("tmuxpanes=%s\n%s\x00hostnow=%d\x00pid=202\nstart=999\nbtime=1000\nhz=100\nfg=1\nprocstart=999\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/2\ncwd=/w\nanc=102:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,504,0\nTMUX_PANE=%%2\x00",
				row0, row2, time.Now().Unix(), sid, logPath, time.Now().Unix())
			return sshExecReply(out, 0)
		}
		return nil
	})

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "tmux", "tmux_session": "dev",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(hr.json()["id"].(float64))})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)

	sess, err := h.terms.Get(h.userID(admin), sessID)
	if err != nil {
		t.Fatalf("session missing: %v", err)
	}
	eventually(t, "initial watcher scan sees dev + %2", func() bool {
		_, st, _, found := h.srv.tmuxWatch.currentRound(sessID, "%2")
		return found && st == herdr.StatusIdle && sess.CurrentTmuxSession() == "dev"
	})

	// Simulate external `tmux rename-session -t '=dev:' dev-renamed`.
	sessName.Store("dev-renamed")
	h.srv.tmuxWatch.nudge(sessID)

	// The watcher sets the name, then renames the open tab, then publishes meta: wait for all three
	// before asserting, or a check can land between the steps (12-11 race-web-3 flake).
	eventually(t, "watcher syncs gateway display name, open tab and meta to dev-renamed", func() bool {
		if sess.CurrentTmuxSession() != "dev-renamed" || sess.Info().MuxSession != "dev-renamed" {
			return false
		}
		var m tmuxSummary
		if json.Unmarshal(sess.Info().Meta, &m) != nil || m.Session != "dev-renamed" {
			return false
		}
		tab, err := h.srv.store.OpenTabByID(context.Background(), sess.OwnerID, sessID)
		return err == nil && tab.Name == "dev-renamed"
	})

	// Pane %2 must remain tracked and bound session_id must remain $0.
	if _, st, _, found := h.srv.tmuxWatch.currentRound(sessID, "%2"); !found || st != herdr.StatusIdle {
		t.Fatalf("pane %%2 lost or status changed after external rename: found=%v status=%q", found, st)
	}
	if got := sess.CurrentTmuxSessionID(); got != "$0" {
		t.Fatalf("bound session_id changed: got %q, want $0", got)
	}
	var meta tmuxSummary
	if err := json.Unmarshal(sess.Info().Meta, &meta); err != nil {
		t.Fatalf("unmarshal session meta: %v", err)
	}
	if meta.Session != "dev-renamed" || meta.SessionID != "$0" {
		t.Fatalf("meta after external rename = %+v, want session=dev-renamed session_id=$0", meta)
	}
	tab, err := h.srv.store.OpenTabByID(context.Background(), sess.OwnerID, sessID)
	if err != nil {
		t.Fatalf("OpenTabByID: %v", err)
	}
	if tab.Name != "dev-renamed" {
		t.Fatalf("open_tabs.name after external rename = %q, want dev-renamed", tab.Name)
	}
	if sawMutatingTmux.Load() {
		t.Fatal("watcher must remain read-only and never invoke mutating tmux commands")
	}
}

// TestTmuxWatchStaleScanCannotOverwriteInvalidatedSnapshot uses a controllable
// fake scan executor to force the exact interleaving:
//  1. Scan #2 begins before the pane moves and captures pre-move panes (%1 in $0).
//  2. Pane %1 moves to $1 and invalidation occurs (GET /conversation detects
//     paneother=1, revokes state, and invalidates/nudges the watcher).
//  3. Stale Scan #2 returns AFTER the move/invalidation.
//
// The stale scan must NOT overwrite the invalidated snapshot as fresh or seed
// convoScans; readers observe a cache miss (falling back to live check -> 403
// pane_not_in_session, never 409 not_located), and the invalidation's nudge
// triggers a follow-up scan #3 that records the moved pane as forbidden.
func TestTmuxWatchStaleScanCannotOverwriteInvalidatedSnapshot(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	dir := t.TempDir()
	const sid = "11111111-2222-4333-8444-555555555511"
	const msgUUID = "22222222-3333-4444-8555-666666666612"
	logPath := filepath.Join(dir, sid+".jsonl")
	_ = os.WriteFile(logPath, []byte(`{"type":"user","uuid":"`+msgUUID+`","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)

	buildTmuxAllOut := func(pane1Moved bool) []byte {
		sessForPane1 := "$0\x1fdev"
		if pane1Moved {
			sessForPane1 = "$1\x1fother"
		}
		row0 := "/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fclaude\x1f/w\x1f1\x1f0\x1f0\x1fmain"
		row1 := "/tmp/tmux-1000/default\x1f504\x1f" + sessForPane1 + "\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%1\x1f1\x1f101\x1f/dev/pts/1\x1fclaude\x1f/w\x1f0\x1f0\x1f0\x1fother"
		return []byte(fmt.Sprintf("tmuxpanes=%s\n%s\x00hostnow=%d\x00pid=201\nstart=999\nbtime=1000\nhz=100\nfg=1\nprocstart=999\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/w\nanc=101:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,504,0\nTMUX_PANE=%%1\x00",
			row0, row1, time.Now().Unix(), sid, logPath, time.Now().Unix()))
	}

	var moved atomic.Bool
	var scanCount atomic.Int32
	scan2Started := make(chan struct{})
	releaseScan2 := make(chan struct{})
	scan3Started := make(chan struct{})
	releaseScan3 := make(chan struct{})
	var scan3Once sync.Once
	var scan2Applied atomic.Bool
	var activeScanNum atomic.Int32

	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.nudgeDebounce = 2 * time.Second
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		n := scanCount.Add(1)
		activeScanNum.Store(n)
		if n == 2 {
			// Capture pre-move snapshot BEFORE blocking so this scan represents
			// a scan that read old tmux state before the pane moved.
			staleOut := buildTmuxAllOut(false)
			close(scan2Started)
			select {
			case <-releaseScan2:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return staleOut, nil
		}
		if n == 3 {
			scan3Once.Do(func() { close(scan3Started) })
			select {
			case <-releaseScan3:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return buildTmuxAllOut(moved.Load()), nil
	}
	h.srv.tmuxWatch.beforeScanApply = func() {
		if activeScanNum.Load() == 2 {
			scan2Applied.Store(true)
		}
	}
	h.srv.tmuxWatch.mu.Unlock()
	var releaseScan3Once sync.Once
	release3 := func() { releaseScan3Once.Do(func() { close(releaseScan3) }) }
	defer release3()

	var liveCheckCount atomic.Int32
	srv := h.sshServer(dir)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case cmd == tmuxResolveSessionIDCommand("dev"):
			return sshExecReply("$0 504 /tmp/tmux-1000/default\n", 0)
		case strings.Contains(cmd, "corral 'tmux_all'"):
			return sshExecReply(string(buildTmuxAllOut(moved.Load())), 0)
		case strings.Contains(cmd, "#{pid} #{session_id} #{pane_id} #{pane_tty} #{pane_title}"):
			liveCheckCount.Add(1)
			if moved.Load() {
				return sshExecReply("paneother=1\x00", 0)
			}
			return sshExecReply("panetty=/dev/pts/1\x00panetitle=work\x00", 0)
		case strings.Contains(cmd, "paneother=1"):
			liveCheckCount.Add(1)
			if moved.Load() {
				return sshExecReply("tmux=%0 504 /tmp/tmux-1000/default\x00paneother=1\x00", 0)
			}
			return sshExecReply("tmux=%0 504 /tmp/tmux-1000/default\x00panetty=/dev/pts/1\x00", 0)
		}
		return nil
	})

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "tmux", "tmux_session": "dev",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(hr.json()["id"].(float64))})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)

	// Wait for scan #1 so the watcher is active and has cached pre-move state.
	eventually(t, "initial scan #1 completes", func() bool {
		return scanCount.Load() >= 1
	})

	// Open pane %1 before move to populate cached conversation state.
	rOK := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251", sessID), nil)
	mustStatus(t, rOK, http.StatusOK, "open pane %1 before move")
	if avail, _ := rOK.json()["available"].(bool); !avail {
		t.Fatalf("expected pane %%1 conversation available before move, got %s", rOK.Body)
	}

	// Start scan #2 BEFORE pane %1 moves and hold it inside scanFn.
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.nudgeDebounce = time.Millisecond
	h.srv.tmuxWatch.mu.Unlock()
	h.srv.tmuxWatch.nudge(sessID)
	select {
	case <-scan2Started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for scan #2 to start")
	}

	// Move pane %1 to $1 and clear snapshot freshness so GET /conversation
	// hits checkTmuxPaneLive -> detects paneother=1 -> revokes state & invalidates watcher.
	moved.Store(true)
	h.srv.tmuxWatch.mu.Lock()
	if w := h.srv.tmuxWatch.sessToHost[sessID]; w != nil {
		w.mu.Lock()
		w.lastSnapAt = time.Time{}
		w.mu.Unlock()
	}
	h.srv.tmuxWatch.mu.Unlock()

	rConvo := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%251", sessID), nil)
	if rConvo.Status != http.StatusForbidden || rConvo.code() != "pane_not_in_session" {
		t.Fatalf("GET /conversation after move = %d %s, want 403 pane_not_in_session", rConvo.Status, rConvo.Body)
	}

	// Now let stale scan #2 (which began BEFORE move) finish!
	// Scan #3 (triggered by invalidation's nudge) is held on releaseScan3 so we verify:
	// (a) stale scan #2 is discarded without overwriting lastSnapAt or seeding convoScans,
	// (b) recentPane returns tmuxCacheMiss (never tmuxCacheHit from stale scan #2), and
	// (c) read endpoints fall back to live check and return 403 pane_not_in_session (never 409 not_located).
	close(releaseScan2)
	select {
	case <-scan3Started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for nudge-triggered scan #3 after stale scan #2")
	}

	sess, err := h.terms.Get(h.userID(admin), sessID)
	if err != nil {
		t.Fatalf("session missing: %v", err)
	}
	if _, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL); state != tmuxCacheMiss {
		t.Fatalf("recentPane before scan #3 finishes = %v, want tmuxCacheMiss (must not serve stale scan #2)", state)
	}
	if _, _, _, ok := h.srv.convoScans.lastSince(sess, convoLocateTmuxAllWithSocketAndExits("", h.srv.exitedAgentsEnabled()), time.Time{}); ok {
		t.Fatal("stale scan #2 must not seed convoScans after invalidation")
	}

	endpoints := []struct {
		name string
		path string
	}{
		{"subagent", fmt.Sprintf("/api/sessions/%s/conversation/subagent?pane=%%251&agent=1234567", sessID)},
		{"subagents", fmt.Sprintf("/api/sessions/%s/conversation/subagents?pane=%%251", sessID)},
		{"turns", fmt.Sprintf("/api/sessions/%s/conversation/turns?pane=%%251", sessID)},
		{"image", fmt.Sprintf("/api/sessions/%s/conversation/image?pane=%%251&from=%s.0", sessID, msgUUID)},
	}
	for _, ep := range endpoints {
		r := admin.do("GET", ep.path, nil)
		if r.Status != http.StatusForbidden || r.code() != "pane_not_in_session" {
			t.Fatalf("%s while scan #3 pending = %d %s, want 403 pane_not_in_session", ep.name, r.Status, r.Body)
		}
	}
	if liveCheckCount.Load() == 0 {
		t.Fatal("expected readers to fall back to live pane check while snapshot is invalidated")
	}
	if scan2Applied.Load() {
		t.Fatal("stale pre-move scan #2 must be discarded before applying")
	}

	// Let scan #3 complete: watcher snapshot now reports %1 as forbidden.
	release3()
	eventually(t, "scan #3 records moved %1 as forbidden", func() bool {
		_, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL)
		return state == tmuxCacheForbidden
	})
}

func TestConvoScansGenerationInvalidation(t *testing.T) {
	now := time.Unix(1700000000, 0)
	var cs convoScans
	cs.now = func() time.Time { return now }

	sess := &term.Session{ID: "sess-1", OwnerID: 1, HostID: 2, Persistence: store.PersistTmux, TmuxSession: "dev"}
	cmd := convoLocateTmuxAllWithSocketAndExits("", false)

	gen0 := cs.currentGen(sess)
	cs.seed(sess, cmd, []byte("gen0-scan"), now, now, gen0)
	if out, _, _, ok := cs.lastSince(sess, cmd, time.Time{}); !ok || string(out) != "gen0-scan" {
		t.Fatalf("lastSince at gen0 = (%q, %v), want gen0-scan", string(out), ok)
	}

	// Invalidation bumps generation, drops gen0 cache entries, and rejects stale gen0 seeds.
	now = now.Add(time.Second)
	cs.invalidate(sess, "")
	if _, _, _, ok := cs.lastSince(sess, cmd, time.Time{}); ok {
		t.Fatal("gen0 scan must not be readable after invalidate")
	}
	cs.seed(sess, cmd, []byte("stale-seed"), now.Add(time.Millisecond), now, gen0)
	if _, _, _, ok := cs.lastSince(sess, cmd, time.Time{}); ok {
		t.Fatal("stale gen0 seed must not populate convoScans after invalidate")
	}
	out, _, _, shared2, _, err := cs.runWithGate(context.Background(), sess, cmd, time.Time{}, func(context.Context) ([]byte, bool) {
		return []byte("post-invalidate-scan"), true
	}, nil)
	if err != nil {
		t.Fatalf("runWithGate after invalidate: %v", err)
	}
	if shared2 || string(out) != "post-invalidate-scan" {
		t.Fatalf("expected fresh post-invalidate scan, got shared=%v out=%q", shared2, string(out))
	}
}

// TestConvoScansCrossSessionInvalidationAndWaiterRedo proves:
//  1. Two sessions A and B on the same (OwnerID, HostID) with multi-\x00 HostConfig:
//     while B's shared scan is in flight, A invalidates -> B's stale result must
//     NOT be written to c.last, must NOT be reused, and an already-joined waiter
//     on B's scan must NOT receive the stale result (retries at most once).
//  2. If invalidated a second time during the retry, the waiter stops (no loop)
//     and returns an error instead of stale data.
func TestConvoScansCrossSessionInvalidationAndWaiterRedo(t *testing.T) {
	now := time.Unix(1700000000, 0)
	var cs convoScans
	cs.now = func() time.Time { return now }

	sessA := &term.Session{ID: "sess-a", OwnerID: 7, HostID: 42, HostConfig: "cfg-host", Persistence: store.PersistTmux, TmuxSession: "dev-a"}
	sessB := &term.Session{ID: "sess-b", OwnerID: 7, HostID: 42, HostConfig: "cfg-host", Persistence: store.PersistTmux, TmuxSession: "dev-b"}
	cmd := convoLocateTmuxAllWithSocketAndExits("", false)

	scan1Started := make(chan struct{})
	releaseScan1 := make(chan struct{})
	var callNum atomic.Int32
	tryAlt := func(ctx context.Context) ([]byte, bool) {
		n := callNum.Add(1)
		if n == 1 {
			close(scan1Started)
			<-releaseScan1
			return []byte("stale-from-B"), true
		}
		return []byte("fresh-after-A-invalidate"), true
	}

	type res struct {
		out    []byte
		shared bool
		err    error
	}
	resB := make(chan res, 1)
	go func() {
		out, _, _, shared, _, err := cs.runWithGate(context.Background(), sessB, cmd, time.Time{}, tryAlt, nil)
		resB <- res{out, shared, err}
	}()

	<-scan1Started
	// A second waiter joins B's in-flight scan before A invalidates.
	resWaiter := make(chan res, 1)
	go func() {
		out, _, _, shared, _, err := cs.runWithGate(context.Background(), sessB, cmd, time.Time{}, tryAlt, nil)
		resWaiter <- res{out, shared, err}
	}()
	time.Sleep(25 * time.Millisecond)

	// Session A invalidates host scans while B's scan #1 is still in flight.
	cs.invalidate(sessA, "")
	close(releaseScan1)

	r1 := <-resB
	r2 := <-resWaiter
	for label, r := range map[string]res{"starter": r1, "waiter": r2} {
		if r.err != nil {
			t.Fatalf("%s returned error %v, want fresh redo result", label, r.err)
		}
		if string(r.out) != "fresh-after-A-invalidate" {
			t.Fatalf("%s received stale output %q after cross-session invalidation, want fresh-after-A-invalidate", label, string(r.out))
		}
	}
	if _, _, _, ok := cs.lastSince(sessB, cmd, time.Time{}); !ok {
		t.Fatal("expected fresh post-invalidation scan cached in lastSince")
	}
	// Verify stale scan #1 was not what got cached.
	lastOut, _, _, ok := cs.lastSince(sessA, cmd, time.Time{})
	if !ok || string(lastOut) != "fresh-after-A-invalidate" {
		t.Fatalf("lastSince(sessA) = (%q, %v), want fresh-after-A-invalidate", string(lastOut), ok)
	}

	// Second invalidation during the retry itself must stop after at most 1 redo (no loop) and fail closed.
	var cs2 convoScans
	cs2.now = func() time.Time { return now }
	var calls2 atomic.Int32
	_, _, _, _, _, err2 := cs2.runWithGate(context.Background(), sessB, cmd, time.Time{}, func(ctx context.Context) ([]byte, bool) {
		n := calls2.Add(1)
		cs2.invalidate(sessA, "") // invalidate during every scan
		return []byte(fmt.Sprintf("stale-%d", n)), true
	}, nil)
	if err2 == nil {
		t.Fatal("expected error when scan is invalidated again during retry (must not return stale data)")
	}
	if got := calls2.Load(); got != 2 {
		t.Fatalf("expected at most 2 scan attempts (initial + 1 redo), got %d", got)
	}
}

// TestTmuxWatchDiscardedStaleScanPreservesTransitions verifies that when an
// in-flight scan is discarded due to a concurrent invalidation (snapGen bump),
// the subsequent nudge-triggered scan still detects working->done transitions
// and pane exits exactly once (neither missed nor duplicated).
func TestTmuxWatchDiscardedStaleScanPreservesTransitions(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	dir := t.TempDir()
	const sid0 = "33333333-1111-4222-8333-444444444400"
	const sid1 = "33333333-1111-4222-8333-444444444401"
	log0 := filepath.Join(dir, sid0+".jsonl")
	log1 := filepath.Join(dir, sid1+".jsonl")
	_ = os.WriteFile(log0, []byte(`{"type":"user","uuid":"u0","message":{"role":"user","content":"work"}}`+"\n"), 0o644)
	_ = os.WriteFile(log1, []byte(`{"type":"user","uuid":"u1","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)

	var pane0Status atomic.Value
	pane0Status.Store("working")
	var pane1Moved atomic.Bool

	buildOut := func(p0Status string, p1Moved bool) []byte {
		p1Sess := "$0\x1fdev"
		if p1Moved {
			p1Sess = "$1\x1fother"
		}
		row0 := "/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fclaude\x1f/w\x1f1\x1f0\x1f0\x1fmain"
		row1 := "/tmp/tmux-1000/default\x1f504\x1f" + p1Sess + "\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%1\x1f1\x1f101\x1f/dev/pts/1\x1fclaude\x1f/w\x1f0\x1f0\x1f0\x1fother"
		nowUnix := time.Now().Unix()
		return []byte(fmt.Sprintf(
			"tmuxpanes=%s\n%s\x00hostnow=%d\x00"+
				"pid=200\nstart=998\nbtime=1000\nhz=100\nfg=1\nprocstart=998\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/0\ncwd=/w\nanc=100:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,504,0\nTMUX_PANE=%%0\x00"+
				"pid=201\nstart=999\nbtime=1000\nhz=100\nfg=1\nprocstart=999\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/w\nanc=101:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,504,0\nTMUX_PANE=%%1\x00",
			row0, row1, nowUnix, sid0, log0, nowUnix, p0Status, sid1, log1, nowUnix,
		))
	}

	var scanCount atomic.Int32
	scan2Started := make(chan struct{})
	releaseScan2 := make(chan struct{})
	var scan2Once sync.Once

	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.nudgeDebounce = 10 * time.Millisecond
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		n := scanCount.Add(1)
		if n == 2 {
			// Scan #2 sees %0 already idle (done) AND stale pre-move %1 in $0.
			out := buildOut("idle", false)
			scan2Once.Do(func() { close(scan2Started) })
			select {
			case <-releaseScan2:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return out, nil
		}
		return buildOut(pane0Status.Load().(string), pane1Moved.Load()), nil
	}
	h.srv.tmuxWatch.mu.Unlock()

	srv := h.sshServer(dir)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if cmd == tmuxResolveSessionIDCommand("dev") {
			return sshExecReply("$0 504 /tmp/tmux-1000/default\n", 0)
		}
		return nil
	})

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "tmux", "tmux_session": "dev",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(hr.json()["id"].(float64))})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)
	sess, err := h.terms.Get(h.userID(admin), sessID)
	if err != nil {
		t.Fatalf("session missing: %v", err)
	}

	// Wait for scan #1 to record %0 as working.
	eventually(t, "scan #1 records %0 working", func() bool {
		_, st, _, ok := h.srv.tmuxWatch.currentRound(sessID, "%0")
		return ok && st == herdr.StatusWorking
	})
	r0Before, _, _, _ := h.srv.tmuxWatch.currentRound(sessID, "%0")

	// %0 completes work while scan #2 starts; hold scan #2 before it applies.
	pane0Status.Store("idle")
	h.srv.tmuxWatch.nudge(sessID)
	select {
	case <-scan2Started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for scan #2")
	}

	// %1 moves to $1 and invalidates watcher while scan #2 is in flight.
	pane1Moved.Store(true)
	h.srv.tmuxWatch.invalidate(sessID)

	// Release stale scan #2 -> must be discarded; nudge triggers scan #3.
	close(releaseScan2)

	// Scan #3 must transition %0 working -> done exactly once (strictly newer round) and drop %1.
	var r0Done int64
	eventually(t, "scan #3 records %0 done and drops moved %1", func() bool {
		r0, st0, _, ok0 := h.srv.tmuxWatch.currentRound(sessID, "%0")
		_, _, _, ok1 := h.srv.tmuxWatch.currentRound(sessID, "%1")
		if ok0 && st0 == herdr.StatusDone && r0 > r0Before && !ok1 {
			r0Done = r0
			return true
		}
		return false
	})

	// Run another scan #4 with no further state changes: round must NOT increment again.
	before4 := scanCount.Load()
	h.srv.tmuxWatch.nudge(sessID)
	eventually(t, "scan #4 completes", func() bool {
		return scanCount.Load() > before4
	})
	r0After, st0After, _, ok0After := h.srv.tmuxWatch.currentRound(sessID, "%0")
	if !ok0After || st0After != herdr.StatusDone || r0After != r0Done {
		t.Fatalf("after scan #4: ok=%v status=%q round=%d, want done round=%d", ok0After, st0After, r0After, r0Done)
	}
	if _, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL); state != tmuxCacheForbidden {
		t.Fatalf("recentPane(%%1) = %v, want tmuxCacheForbidden", state)
	}
}

// TestTmuxRepeatedMissingPaneDoesNotStarveHostScan reproduces the starvation bug:
// a scan takes 3s (simulated with controllable clock + gate, no real sleeping)
// while a page stuck on a missing/moved pane polls every 1s.
//  1. First miss on (sessA, %1) invalidates once (discarding pre-move scan).
//  2. Repeated misses on (sessA, %1) during the next 3s scan must NOT bump
//     snapGen/convoGen again, so the scan publishes and sessB's %2 working->done
//     transition is observed.
//  3. Same holds when both sessA (%1) and sessB (%9) on the same host have
//     missing panes polled repeatedly during an in-flight scan.
func TestTmuxRepeatedMissingPaneDoesNotStarveHostScan(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	dir := t.TempDir()
	const sidA = "44444444-1111-4222-8333-444444444401"
	const sidB = "44444444-1111-4222-8333-444444444402"
	logA := filepath.Join(dir, sidA+".jsonl")
	logB := filepath.Join(dir, sidB+".jsonl")
	_ = os.WriteFile(logA, []byte(`{"type":"user","uuid":"u-a","message":{"role":"user","content":"a"}}`+"\n"), 0o644)
	_ = os.WriteFile(logB, []byte(`{"type":"user","uuid":"u-b","message":{"role":"user","content":"b"}}`+"\n"), 0o644)

	var clockMu sync.Mutex
	curTime := time.Unix(1700000000, 0)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	var pane1Missing atomic.Bool
	var pane9Missing atomic.Bool
	var pane2Status atomic.Value
	pane2Status.Store("working")

	buildOut := func(p1Missing bool, p2Status string) []byte {
		nowUnix := nowFn().Unix()
		rows := []string{
			"/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev-a\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fbash\x1f/w\x1f1\x1f0\x1f0\x1fmain",
			"/tmp/tmux-1000/default\x1f504\x1f$2\x1fdev-b\x1f1\x1f@2\x1f0\x1fwork\x1f1\x1f%2\x1f0\x1f102\x1f/dev/pts/2\x1fclaude\x1f/w\x1f1\x1f0\x1f0\x1fwork",
		}
		if !p1Missing {
			rows = append(rows, "/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev-a\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%1\x1f1\x1f101\x1f/dev/pts/1\x1fclaude\x1f/w\x1f0\x1f0\x1f0\x1fother")
		}
		return []byte(fmt.Sprintf(
			"tmuxpanes=%s\x00hostnow=%d\x00"+
				"pid=202\nstart=999\nbtime=1000\nhz=100\nfg=1\nprocstart=999\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/2\ncwd=/w\nanc=102:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,504,2\nTMUX_PANE=%%2\x00",
			strings.Join(rows, "\n"), nowUnix, sidB, logB, nowUnix, p2Status,
		))
	}

	var gateMu sync.Mutex
	holdNext := false
	blockAfter := false
	scanHeld := make(chan struct{}, 8)
	var releaseHeld chan struct{}
	var releaseAfter chan struct{}
	var scanCount atomic.Int32

	armHold := func() (release func(), unblockAfter func()) {
		gateMu.Lock()
		rel := make(chan struct{})
		aft := make(chan struct{})
		releaseHeld = rel
		releaseAfter = aft
		holdNext = true
		blockAfter = true
		gateMu.Unlock()
		var relOnce, aftOnce sync.Once
		unblock := func() {
			aftOnce.Do(func() {
				gateMu.Lock()
				blockAfter = false
				gateMu.Unlock()
				close(aft)
			})
		}
		t.Cleanup(func() {
			relOnce.Do(func() { close(rel) })
			unblock()
		})
		return func() { relOnce.Do(func() { close(rel) }) }, unblock
	}

	h.srv.convoScans.now = nowFn
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.nowFn = nowFn
	h.srv.tmuxWatch.nudgeDebounce = 5 * time.Millisecond
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		scanCount.Add(1)
		out := buildOut(pane1Missing.Load(), pane2Status.Load().(string))
		gateMu.Lock()
		shouldHold := holdNext
		rel := releaseHeld
		shouldBlockAfter := !shouldHold && blockAfter
		aft := releaseAfter
		if shouldHold {
			holdNext = false
		}
		gateMu.Unlock()
		if shouldHold {
			scanHeld <- struct{}{}
			select {
			case <-rel:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else if shouldBlockAfter {
			select {
			case <-aft:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return out, nil
	}
	h.srv.tmuxWatch.mu.Unlock()

	srv := h.sshServer(dir)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case cmd == tmuxResolveSessionIDCommand("dev-a"):
			return sshExecReply("$0 504 /tmp/tmux-1000/default\n", 0)
		case cmd == tmuxResolveSessionIDCommand("dev-b"):
			return sshExecReply("$2 504 /tmp/tmux-1000/default\n", 0)
		case strings.Contains(cmd, "corral 'tmux_all'"):
			return sshExecReply(string(buildOut(pane1Missing.Load(), pane2Status.Load().(string))), 0)
		case strings.Contains(cmd, "paneother=1") || strings.Contains(cmd, "#{pid} #{session_id} #{pane_id} #{pane_tty} #{pane_title}"):
			if strings.Contains(cmd, "%1") && pane1Missing.Load() {
				return sshExecReply("paneother=1\x00", 0)
			}
			if strings.Contains(cmd, "%9") && pane9Missing.Load() {
				return sshExecReply("panemissing=1\x00", 0)
			}
			return sshExecReply("panetty=/dev/pts/1\x00panetitle=work\x00", 0)
		}
		return nil
	})

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "tmux", "tmux_session": "dev-a",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hostID := int64(hr.json()["id"].(float64))

	srA := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "dev-a"}})
	mustStatus(t, srA, http.StatusCreated, "open session A")
	sessIDA := srA.json()["id"].(string)
	sessA, err := h.terms.Get(h.userID(admin), sessIDA)
	if err != nil {
		t.Fatalf("session A missing: %v", err)
	}

	srB := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "dev-b"}})
	mustStatus(t, srB, http.StatusCreated, "open session B")
	sessIDB := srB.json()["id"].(string)
	sessB, err := h.terms.Get(h.userID(admin), sessIDB)
	if err != nil {
		t.Fatalf("session B missing: %v", err)
	}

	snapAt := func() time.Time {
		h.srv.tmuxWatch.mu.Lock()
		w := h.srv.tmuxWatch.sessToHost[sessIDB]
		h.srv.tmuxWatch.mu.Unlock()
		if w == nil {
			return time.Time{}
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.lastSnapAt
	}

	eventually(t, "initial scan records sessB %2 working", func() bool {
		_, st, _, ok := h.srv.tmuxWatch.currentRound(sessIDB, "%2")
		return ok && st == herdr.StatusWorking
	})

	// Step 1: %1 moves/closes on sessA; first read triggers invalidation once.
	gen0 := h.srv.convoScans.currentGen(sessA)
	pane1Missing.Store(true)
	advanceClock(tmuxRecentSnapTTL + time.Second)
	r1 := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation/turns?pane=%%251", sessIDA), nil)
	if r1.Status != http.StatusForbidden || r1.code() != "pane_not_in_session" {
		t.Fatalf("first read of moved %%1 = %d %s, want 403 pane_not_in_session", r1.Status, r1.Body)
	}
	gen1 := h.srv.convoScans.currentGen(sessA)
	if gen1 != gen0+1 {
		t.Fatalf("first miss on (sessA, %%1) gen = %d, want %d", gen1, gen0+1)
	}
	eventually(t, "post-r1 invalidation scan settles", func() bool {
		return !snapAt().IsZero()
	})

	// Arm a slow (3s) scan while %2 becomes idle (done); block any follow-up scan
	// so only the held scan itself can publish the update.
	pane2Status.Store("idle")
	rel1, unblock1 := armHold()
	h.srv.tmuxWatch.nudge(sessIDB)
	select {
	case <-scanHeld:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for held slow scan")
	}

	// Simulate a 3s scan while a page stuck on (sessA, %1) polls every 1s (3 polls during the scan).
	for sec := 1; sec <= 3; sec++ {
		advanceClock(time.Second)
		r := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation/turns?pane=%%251", sessIDA), nil)
		if r.Status != http.StatusForbidden || r.code() != "pane_not_in_session" {
			t.Fatalf("repeated poll #%d on %%1 = %d %s, want 403 pane_not_in_session", sec, r.Status, r.Body)
		}
		if got := h.srv.convoScans.currentGen(sessA); got != gen1 {
			t.Fatalf("repeated poll #%d bumped convoScans gen from %d to %d", sec, gen1, got)
		}
	}

	// Release the 3s scan: THAT exact scan MUST publish (not discarded!) and sessB %2 MUST transition working -> done.
	rel1()
	eventually(t, "slow scan publishes itself despite repeated missing-pane polls and sessB %2 becomes done", func() bool {
		_, st, _, ok := h.srv.tmuxWatch.currentRound(sessIDB, "%2")
		return !snapAt().IsZero() && ok && st == herdr.StatusDone
	})
	unblock1()

	// Step 2: Two sessions on the same host BOTH have missing panes (%1 on sessA, %9 on sessB).
	pane9Missing.Store(true)
	advanceClock(tmuxRecentSnapTTL + time.Second)
	// First miss on (sessB, %9) invalidates once.
	rB1 := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation/turns?pane=%%259", sessIDB), nil)
	if rB1.Status == http.StatusOK {
		t.Fatalf("first read of missing %%9 unexpectedly succeeded: %s", rB1.Body)
	}
	gen2 := h.srv.convoScans.currentGen(sessB)
	if gen2 != gen1+1 {
		t.Fatalf("first miss on (sessB, %%9) gen = %d, want %d", gen2, gen1+1)
	}
	eventually(t, "post-rB1 invalidation scan settles", func() bool {
		return !snapAt().IsZero()
	})

	// Arm another slow 3s scan with %2 resuming working; repeatedly poll BOTH (sessA, %1) and (sessB, %9).
	pane2Status.Store("working")
	rel2, unblock2 := armHold()
	h.srv.tmuxWatch.nudge(sessIDB)
	select {
	case <-scanHeld:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for second held slow scan")
	}
	for sec := 1; sec <= 3; sec++ {
		advanceClock(time.Second)
		rA := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation/turns?pane=%%251", sessIDA), nil)
		if rA.Status != http.StatusForbidden || rA.code() != "pane_not_in_session" {
			t.Fatalf("two-session poll #%d on sessA %%1 = %d %s, want 403", sec, rA.Status, rA.Body)
		}
		rB := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation/turns?pane=%%259", sessIDB), nil)
		if rB.Status == http.StatusOK {
			t.Fatalf("two-session poll #%d on sessB %%9 unexpectedly succeeded: %s", sec, rB.Body)
		}
		if got := h.srv.convoScans.currentGen(sessB); got != gen2 {
			t.Fatalf("two-session poll #%d bumped convoScans gen from %d to %d", sec, gen2, got)
		}
	}
	rel2()
	eventually(t, "second slow scan publishes itself with both sessions polling missing panes", func() bool {
		_, st, _, ok := h.srv.tmuxWatch.currentRound(sessIDB, "%2")
		return !snapAt().IsZero() && ok && st == herdr.StatusWorking
	})
	unblock2()
	_ = scanCount.Load()
}

// TestTmuxReturnedPaneMovedAgainDiscardsStaleScan proves that once a new
// snapshot shows a previously invalidated pane back in its session, moving it
// away a second time MUST invalidate again and discard a scan begun before the
// second move.
func TestTmuxReturnedPaneMovedAgainDiscardsStaleScan(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	dir := t.TempDir()
	const sid = "55555555-1111-4222-8333-555555555501"
	logPath := filepath.Join(dir, sid+".jsonl")
	_ = os.WriteFile(logPath, []byte(`{"type":"user","uuid":"u-ret","message":{"role":"user","content":"hi"}}`+"\n"), 0o644)

	var moved atomic.Bool
	buildOut := func(isMoved bool) []byte {
		p1Sess := "$0\x1fdev"
		if isMoved {
			p1Sess = "$1\x1fother"
		}
		row0 := "/tmp/tmux-1000/default\x1f504\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fbash\x1f/w\x1f1\x1f0\x1f0\x1fmain"
		row1 := "/tmp/tmux-1000/default\x1f504\x1f" + p1Sess + "\x1f1\x1f@0\x1f0\x1fmain\x1f1\x1f%1\x1f1\x1f101\x1f/dev/pts/1\x1fclaude\x1f/w\x1f0\x1f0\x1f0\x1fother"
		nowUnix := time.Now().Unix()
		return []byte(fmt.Sprintf(
			"tmuxpanes=%s\n%s\x00hostnow=%d\x00pid=201\nstart=999\nbtime=1000\nhz=100\nfg=1\nprocstart=999\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/w\nanc=101:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,504,0\nTMUX_PANE=%%1\x00",
			row0, row1, nowUnix, sid, logPath, nowUnix,
		))
	}

	var gateMu sync.Mutex
	holdNext := false
	blockAfter := false
	scanHeld := make(chan struct{}, 4)
	afterBlocked := make(chan struct{}, 4)
	var releaseHeld chan struct{}
	var releaseAfter chan struct{}

	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.nudgeDebounce = 5 * time.Millisecond
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		out := buildOut(moved.Load())
		gateMu.Lock()
		shouldHold := holdNext
		rel := releaseHeld
		shouldBlockAfter := !shouldHold && blockAfter
		aft := releaseAfter
		if shouldHold {
			holdNext = false
		}
		gateMu.Unlock()
		if shouldHold {
			scanHeld <- struct{}{}
			select {
			case <-rel:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else if shouldBlockAfter {
			select {
			case afterBlocked <- struct{}{}:
			default:
			}
			select {
			case <-aft:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return out, nil
	}
	h.srv.tmuxWatch.mu.Unlock()

	srv := h.sshServer(dir)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case cmd == tmuxResolveSessionIDCommand("dev"):
			return sshExecReply("$0 504 /tmp/tmux-1000/default\n", 0)
		case strings.Contains(cmd, "corral 'tmux_all'"):
			return sshExecReply(string(buildOut(moved.Load())), 0)
		case strings.Contains(cmd, "paneother=1") || strings.Contains(cmd, "#{pid} #{session_id} #{pane_id} #{pane_tty} #{pane_title}"):
			if moved.Load() {
				return sshExecReply("paneother=1\x00", 0)
			}
			return sshExecReply("panetty=/dev/pts/1\x00panetitle=work\x00", 0)
		}
		return nil
	})

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "tmux", "tmux_session": "dev",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(hr.json()["id"].(float64))})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)
	sess, err := h.terms.Get(h.userID(admin), sessID)
	if err != nil {
		t.Fatalf("session missing: %v", err)
	}

	eventually(t, "initial scan sees %1 in $0", func() bool {
		_, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL)
		return state == tmuxCacheHit
	})

	// Move #1: %1 leaves $0, trigger invalidation via live check.
	moved.Store(true)
	h.srv.tmuxWatch.mu.Lock()
	if w := h.srv.tmuxWatch.sessToHost[sessID]; w != nil {
		w.mu.Lock()
		w.lastSnapAt = time.Time{}
		w.mu.Unlock()
	}
	h.srv.tmuxWatch.mu.Unlock()
	r1 := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation/turns?pane=%%251", sessID), nil)
	if r1.Status != http.StatusForbidden || r1.code() != "pane_not_in_session" {
		t.Fatalf("move #1 read = %d %s, want 403 pane_not_in_session", r1.Status, r1.Body)
	}
	eventually(t, "watcher observes move #1", func() bool {
		_, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL)
		return state == tmuxCacheForbidden
	})

	// Return: %1 comes back to $0, watcher snapshot shows %1 back in $0 (must clear invalidation dedup).
	moved.Store(false)
	h.srv.tmuxWatch.nudge(sessID)
	eventually(t, "watcher observes %1 returned to $0", func() bool {
		_, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL)
		return state == tmuxCacheHit
	})

	// Start a scan BEFORE move #2 (captures %1 in $0) and hold it; block any follow-up scan
	// so once the follow-up scan enters scanFn we know the pre-move-#2 scanOnce has exited.
	rel := make(chan struct{})
	aft := make(chan struct{})
	var relOnce, aftOnce sync.Once
	t.Cleanup(func() {
		relOnce.Do(func() { close(rel) })
		aftOnce.Do(func() {
			gateMu.Lock()
			blockAfter = false
			gateMu.Unlock()
			close(aft)
		})
	})
	gateMu.Lock()
	releaseHeld = rel
	releaseAfter = aft
	holdNext = true
	blockAfter = true
	gateMu.Unlock()
	h.srv.tmuxWatch.nudge(sessID)
	select {
	case <-scanHeld:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for pre-move-#2 scan")
	}

	// Move #2: %1 leaves $0 again while pre-move-#2 scan is in flight!
	moved.Store(true)
	h.srv.tmuxWatch.mu.Lock()
	if w := h.srv.tmuxWatch.sessToHost[sessID]; w != nil {
		w.mu.Lock()
		w.lastSnapAt = time.Time{}
		w.mu.Unlock()
	}
	h.srv.tmuxWatch.mu.Unlock()
	r2 := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation/turns?pane=%%251", sessID), nil)
	if r2.Status != http.StatusForbidden || r2.code() != "pane_not_in_session" {
		t.Fatalf("move #2 read = %d %s, want 403 pane_not_in_session", r2.Status, r2.Body)
	}

	// Release pre-move-#2 scan; wait for the post-invalidation rescan to enter scanFn
	// (proving the pre-move-#2 scanOnce has completely returned).
	relOnce.Do(func() { close(rel) })
	select {
	case <-afterBlocked:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for post-move-#2 rescan to start")
	}
	// If the pre-move-#2 scan had NOT been discarded, recentPane would return tmuxCacheHit!
	if _, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL); state != tmuxCacheMiss {
		t.Fatalf("after stale pre-move-#2 scan returned, recentPane(%%1) = %v, want tmuxCacheMiss (stale scan must be discarded)", state)
	}

	// Unblock the fresh post-move-#2 scan and verify it records tmuxCacheForbidden.
	aftOnce.Do(func() {
		gateMu.Lock()
		blockAfter = false
		gateMu.Unlock()
		close(aft)
	})
	eventually(t, "post-move-#2 fresh scan observes %1 forbidden", func() bool {
		_, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%1", tmuxRecentSnapTTL)
		return state == tmuxCacheForbidden
	})
}

// TestTmuxRepeatedMissingPaneWithoutWatcherDoesNotStarveConvoScans verifies
// requirement #3: even for a tmux session with NO tmuxHostWatcher entry in
// sessToHost, repeated misses on the same (session, pane) do not keep bumping
// convoScans.gen and starving in-flight shared scans / waiters; seeing the pane
// live again re-enables invalidation; and session cleanup removes the record.
func TestTmuxRepeatedMissingPaneWithoutWatcherDoesNotStarveConvoScans(t *testing.T) {
	h := newHarness(t)
	srv := h.srv
	sess := &term.Session{ID: "no-watcher-sess", OwnerID: 9, HostID: 77, HostConfig: "cfg-nw", Persistence: store.PersistTmux, TmuxSession: "dev"}
	cmd := convoLocateTmuxAllWithSocketAndExits("", false)

	// Confirm session has no watcher in sessToHost.
	srv.tmuxWatch.mu.Lock()
	_, hasWatcher := srv.tmuxWatch.sessToHost[sess.ID]
	srv.tmuxWatch.mu.Unlock()
	if hasWatcher {
		t.Fatal("expected session not to have a watcher in sessToHost")
	}

	// First move/missing invalidates once (gen 0 -> 1).
	srv.revokeTmuxPaneMoved(sess, "%1")
	genAfterFirst := srv.convoScans.currentGen(sess)
	if genAfterFirst != 1 {
		t.Fatalf("gen after first revokeTmuxPaneMoved = %d, want 1", genAfterFirst)
	}

	// Start an in-flight shared scan + concurrent waiter on the same host;
	// repeated revokeTmuxPaneMoved for the same missing (sess, %1) must NOT bump
	// gen or cause either caller to redo.
	scanStarted := make(chan struct{})
	releaseScan := make(chan struct{})
	var calls atomic.Int32
	tryAlt := func(ctx context.Context) ([]byte, bool) {
		n := calls.Add(1)
		if n == 1 {
			close(scanStarted)
			<-releaseScan
		}
		return []byte(fmt.Sprintf("scan-%d", n)), true
	}
	res1 := make(chan string, 1)
	go func() {
		out, _, _, _, _, err := srv.convoScans.runWithGate(context.Background(), sess, cmd, time.Time{}, tryAlt, nil)
		if err != nil {
			res1 <- "ERR:" + err.Error()
			return
		}
		res1 <- string(out)
	}()
	<-scanStarted
	res2 := make(chan string, 1)
	go func() {
		out, _, _, _, _, err := srv.convoScans.runWithGate(context.Background(), sess, cmd, time.Time{}, tryAlt, nil)
		if err != nil {
			res2 <- "ERR:" + err.Error()
			return
		}
		res2 <- string(out)
	}()
	eventually(t, "waiter joins in-flight scan", func() bool {
		srv.convoScans.mu.Lock()
		defer srv.convoScans.mu.Unlock()
		return len(srv.convoScans.m) == 1
	})

	for i := 0; i < 4; i++ {
		srv.revokeTmuxPaneMoved(sess, "%1")
	}
	if got := srv.convoScans.currentGen(sess); got != genAfterFirst {
		t.Fatalf("repeated revokeTmuxPaneMoved on same missing pane bumped gen from %d to %d", genAfterFirst, got)
	}
	close(releaseScan)
	if got := <-res1; got != "scan-1" {
		t.Fatalf("starter result = %q, want scan-1 (must not redo)", got)
	}
	if got := <-res2; got != "scan-1" {
		t.Fatalf("waiter result = %q, want scan-1 (must not redo)", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 scan attempt, got %d", calls.Load())
	}

	// Pane returns (seen live at genAfterFirst) -> subsequent move #2 MUST invalidate again (gen 1 -> 2).
	srv.convoScans.clearInvalidPane(sess, genAfterFirst, "%1")
	srv.revokeTmuxPaneMoved(sess, "%1")
	genAfterSecond := srv.convoScans.currentGen(sess)
	if genAfterSecond != 2 {
		t.Fatalf("gen after return + second revokeTmuxPaneMoved = %d, want 2", genAfterSecond)
	}

	// Stale clearInvalidPane from older gen must NOT clear the newer invalidation.
	srv.convoScans.clearInvalidPane(sess, genAfterFirst, "%1")
	srv.revokeTmuxPaneMoved(sess, "%1")
	if got := srv.convoScans.currentGen(sess); got != genAfterSecond {
		t.Fatalf("stale clearInvalidPane allowed gen bump from %d to %d", genAfterSecond, got)
	}

	// Session cleanup removes invalidPanes entry for sess.ID.
	srv.convoScans.clearInvalidPane(sess, 0, "")
	srv.convoScans.mu.Lock()
	_, stillTracked := srv.convoScans.invalidPanes[sess.ID]
	srv.convoScans.mu.Unlock()
	if stillTracked {
		t.Fatal("expected session cleanup to remove invalidPanes record")
	}
}
