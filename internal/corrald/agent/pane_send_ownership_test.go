//go:build linux

package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
)

func startIsolatedTmuxForAgentTest(t *testing.T) (socketName, tmuxTmpDir, tmuxBin string) {
	t.Helper()
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	socketName = "corral-test-" + hex.EncodeToString(rb[:])
	// Use os.MkdirTemp("", "ct-") (under GOTMPDIR/os.TempDir) so the socket path
	// stays short (<104 bytes) and writable even when /tmp is read-only.
	tmpDir, err := os.MkdirTemp("", "ct-")
	if err != nil {
		t.Fatalf("mktemp for TMUX_TMPDIR: %v", err)
	}
	t.Cleanup(func() {
		cmd := exec.Command(bin, "-L", socketName, "kill-server")
		cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+tmpDir)
		_ = cmd.Run()
		_ = os.RemoveAll(tmpDir)
	})
	return socketName, tmpDir, bin
}

func runIsolatedTmux(t *testing.T, tmuxBin, socketName, tmpDir string, args ...string) string {
	t.Helper()
	full := append([]string{"-L", socketName}, args...)
	cmd := exec.Command(tmuxBin, full...)
	env := make([]string, 0, len(os.Environ())+1)
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "TMUX=") || strings.HasPrefix(e, "TMUX_PANE=") || strings.HasPrefix(e, "TMUX_TMPDIR=") {
			continue
		}
		env = append(env, e)
	}
	env = append(env, "TMUX_TMPDIR="+tmpDir)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("tmux %v failed: %v (%s)", args, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out))
}

func waitForPaneClaudeProc(t *testing.T, paneTTY, home, sid string) (int64, int64) {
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
			if len(fields) < 20 {
				continue
			}
			// Foreground check: pgrp == tpgid
			if fields[2] != fields[5] {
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

func TestPaneSenderAndLocatorTmuxOwnershipRealServer(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	socketName, tmpDir, tmuxBin := startIsolatedTmuxForAgentTest(t)
	home := t.TempDir()
	defer daemon.SetTrustedTmuxCheckRootForTest(home)()
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{home, filepath.Join(home, ".local"), binDir} {
		_ = os.Chmod(d, 0o700)
	}
	// Copy real tmux binary under home so OpenTrustedTmuxBinary works even inside
	// a user-namespace sandbox where /usr is mapped to overflowuid.
	localTmux := filepath.Join(binDir, "tmux")
	if rawBin, err := os.ReadFile(tmuxBin); err != nil {
		t.Fatalf("read tmux binary: %v", err)
	} else if err := os.WriteFile(localTmux, rawBin, 0o755); err != nil {
		t.Fatalf("write local tmux copy: %v", err)
	}
	uid := uint32(os.Geteuid())
	const sid = "11111111-2222-4333-8444-555555555555"

	// Create session "work" with active pane %0 and inactive pane %1, plus "other".
	runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "new-session", "-d", "-s", "work", "-x", "80", "-y", "24", "sleep 60")
	// Split window with -d so %0 remains active and %1 is inactive.
	pane1 := runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "split-window", "-d", "-t", "work", "-P", "-F", "#{pane_id}", "cat")
	runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "new-session", "-d", "-s", "other", "-x", "80", "-y", "24", "sleep 60")

	pane0 := runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", "work", "#{pane_id}")
	idLine := runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", pane1, "#{pid} #{session_id} #{pane_id} #{pane_tty}")
	parts := strings.Fields(idLine)
	if len(parts) < 4 {
		t.Fatalf("unexpected pane1 identity: %q", idLine)
	}
	srvPID, sessID, pane1TTY := parts[0], parts[1], parts[3]
	otherSessID := runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", "other", "#{session_id}")

	pid, start := waitForPaneClaudeProc(t, pane1TTY, home, sid)

	tmuxExec := NewTmuxExecutorWithPath(home, localTmux, uid)
	tmuxExec.SetSocketForTest(socketName, tmpDir)
	if gp, gs, gpane, err := tmuxExec.QueryPaneIdentity(context.Background(), pane1); err != nil {
		t.Fatalf("QueryPaneIdentity(%s) failed: %v (got %q %q %q)", pane1, err, gp, gs, gpane)
	}
	val := NewPathValidator(home, uid, "/proc")
	loc, err := NewLocator(LocatorOptions{ProcRoot: "/proc", Home: home, UID: &uid, Tmux: tmuxExec})
	if err != nil {
		t.Fatal(err)
	}
	ps := NewPaneSender(loc, val, tmuxExec, NewHerdrExecutor(uid, newCapReader("/proc"), val))
	ps.SetRuntimeDirForTest(t.TempDir())
	ps.sleepFn = func(context.Context, time.Duration) error { return nil }

	// 1. Sending to INACTIVE pane %1 succeeds without switching active pane %0.
	res := ps.Send(context.Background(), proto.PaneSendParams{
		OpID:      proto.NewOpID(time.Now()),
		Mode:      "tmux",
		Session:   "work",
		SessionID: sessID,
		ServerPID: srvPID,
		Pane:      pane1,
		PID:       pid,
		Start:     start,
		SID:       sid,
		LenSpec:   "keys",
		Keys:      []string{"a", "b"},
		Gate:      "",
	})
	if res.Exit != 0 {
		t.Fatalf("inactive pane send failed: exit=%d", res.Exit)
	}
	if activeNow := runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", sessID, "#{pane_id}"); activeNow != pane0 {
		t.Fatalf("active pane mutated: got %s, want %s", activeNow, pane0)
	}

	// 2. External rename-session: sending with immutable SessionID still succeeds!
	runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "rename-session", "-t", sessID, "work-renamed")
	res = ps.Send(context.Background(), proto.PaneSendParams{
		OpID:      proto.NewOpID(time.Now()),
		Mode:      "tmux",
		Session:   "work", // stale session name
		SessionID: sessID,
		ServerPID: srvPID,
		Pane:      pane1,
		PID:       pid,
		Start:     start,
		SID:       sid,
		LenSpec:   "keys",
		Keys:      []string{"c"},
		Gate:      "",
	})
	if res.Exit != 0 {
		t.Fatalf("send after rename-session failed: exit=%d, want 0", res.Exit)
	}
	// Locator also succeeds with immutable SessionID after rename-session.
	locOut := string(loc.Locate(context.Background(), proto.AgentLocateParams{
		Mode:          "tmux",
		TmuxName:      "work",
		TmuxPane:      pane1,
		TmuxSessionID: sessID,
		TmuxServerPID: srvPID,
	}))
	if !strings.Contains(locOut, "panetty="+pane1TTY+"\x00") {
		t.Fatalf("locator after rename-session did not return pane1 TTY: %q", locOut)
	}

	// 3. Move pane1 to "other" session -> PaneSender MUST reject with exit 22, Locator MUST return pane_other.
	runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "move-pane", "-d", "-s", pane1, "-t", otherSessID)
	res = ps.Send(context.Background(), proto.PaneSendParams{
		OpID:      proto.NewOpID(time.Now()),
		Mode:      "tmux",
		Session:   "work-renamed",
		SessionID: sessID,
		ServerPID: srvPID,
		Pane:      pane1,
		PID:       pid,
		Start:     start,
		SID:       sid,
		LenSpec:   "keys",
		Keys:      []string{"x"},
		Gate:      "",
	})
	if res.Exit != exitTmuxPaneMoved {
		t.Fatalf("send after move-pane exited %d, want %d (pane_moved)", res.Exit, exitTmuxPaneMoved)
	}
	locMoved := string(loc.Locate(context.Background(), proto.AgentLocateParams{
		Mode:          "tmux",
		TmuxName:      "work-renamed",
		TmuxPane:      pane1,
		TmuxSessionID: sessID,
		TmuxServerPID: srvPID,
	}))
	if !strings.Contains(locMoved, "paneother=1\x00") {
		t.Fatalf("locator after move-pane expected paneother=1, got: %q", locMoved)
	}

	// 4. Server PID mismatch (simulating tmux server restart reusing $0/%0) -> exit 22 and pane_other.
	res = ps.Send(context.Background(), proto.PaneSendParams{
		OpID:      proto.NewOpID(time.Now()),
		Mode:      "tmux",
		Session:   "other",
		SessionID: otherSessID,
		ServerPID: "999999",
		Pane:      pane1,
		PID:       pid,
		Start:     start,
		SID:       sid,
		LenSpec:   "keys",
		Keys:      []string{"y"},
		Gate:      "",
	})
	if res.Exit != exitTmuxPaneMoved {
		t.Fatalf("send with stale server PID exited %d, want %d", res.Exit, exitTmuxPaneMoved)
	}
	locRestart := string(loc.Locate(context.Background(), proto.AgentLocateParams{
		Mode:          "tmux",
		TmuxName:      "other",
		TmuxPane:      pane1,
		TmuxSessionID: otherSessID,
		TmuxServerPID: "999999",
	}))
	if !strings.Contains(locRestart, "paneother=1\x00") {
		t.Fatalf("locator with stale server PID expected paneother=1, got: %q", locRestart)
	}
}

func TestPaneSenderStopsMidKeySequenceWhenPaneMoves(t *testing.T) {
	home := t.TempDir()
	defer daemon.SetTrustedTmuxCheckRootForTest(home)()
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{home, filepath.Join(home, ".local"), binDir} {
		_ = os.Chmod(d, 0o700)
	}
	uid := uint32(os.Geteuid())
	const sid = "22222222-3333-4444-8555-666666666666"
	const pid = 4242
	const start = int64(987654)
	const fakeTTY = "/dev/pts/88"

	procRoot := t.TempDir()
	pidDir := filepath.Join(procRoot, strconv.Itoa(pid))
	if err := os.MkdirAll(filepath.Join(pidDir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pidDir, "comm"), []byte("claude\n"), 0o644)
	// stat: ppid=1 pgrp=4242 sid=4242 tty_nr=0 tpgid=4242 ... start=987654 (field 20 after ') ')
	statLine := fmt.Sprintf("%d (claude) S 1 %d %d 0 %d 0 0 0 0 0 0 0 0 0 0 0 1 0 %d 0 0\n", pid, pid, pid, pid, start)
	_ = os.WriteFile(filepath.Join(pidDir, "stat"), []byte(statLine), 0o644)
	_ = os.WriteFile(filepath.Join(pidDir, "environ"), []byte("TMUX=/tmp/tmux-1000/default,504,0\x00TMUX_PANE=%1\x00"), 0o644)
	_ = os.Symlink(fakeTTY, filepath.Join(pidDir, "fd", "0"))
	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(sessDir, strconv.Itoa(pid)+".json"), []byte(fmt.Sprintf(`{"sessionId":%q,"procStart":%d,"status":"idle"}`, sid, start)), 0o644)

	keyLog := filepath.Join(t.TempDir(), "keys.log")
	movedFlag := filepath.Join(t.TempDir(), "moved")
	fakeTmux := filepath.Join(binDir, "tmux")
	tmuxSrc := filepath.Join(t.TempDir(), "tmux.go")
	tmuxGo := fmt.Sprintf(`package main
import (
	"fmt"
	"os"
	"strings"
)
func main() {
	joined := strings.Join(os.Args[1:], " ")
	switch {
	case strings.Contains(joined, "#{pane_tty}"):
		fmt.Println(%q)
	case strings.Contains(joined, "#{session_id}"):
		if _, err := os.Stat(%q); err == nil {
			fmt.Println("504 $9 %%1")
		} else {
			fmt.Println("504 $0 %%1")
		}
	case strings.Contains(joined, "send-keys"):
		last := os.Args[len(os.Args)-1]
		f, _ := os.OpenFile(%q, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		_, _ = f.WriteString(last + "\n")
		_ = f.Close()
		// Move pane to $9 right after the first key is sent!
		_ = os.WriteFile(%q, []byte("1"), 0o600)
	}
}
`, fakeTTY, movedFlag, keyLog, movedFlag)
	if err := os.WriteFile(tmuxSrc, []byte(tmuxGo), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", fakeTmux, tmuxSrc).CombinedOutput(); err != nil {
		t.Fatalf("build fake tmux: %v %s", err, out)
	}
	_ = os.Chmod(fakeTmux, 0o755)

	tmuxExec := NewTmuxExecutorWithPath(home, fakeTmux, uid)
	if gp, gs, gpane, err := tmuxExec.QueryPaneIdentity(context.Background(), "%1"); err != nil {
		t.Fatalf("fake tmux QueryPaneIdentity failed: %v (got %q %q %q)", err, gp, gs, gpane)
	}
	val := NewPathValidator(home, uid, procRoot)
	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid, Tmux: tmuxExec})
	if err != nil {
		t.Fatal(err)
	}
	ps := NewPaneSender(loc, val, tmuxExec, NewHerdrExecutor(uid, newCapReader(procRoot), val))
	ps.SetRuntimeDirForTest(t.TempDir())
	ps.sleepFn = func(context.Context, time.Duration) error { return nil }

	res := ps.Send(context.Background(), proto.PaneSendParams{
		OpID:      proto.NewOpID(time.Now()),
		Mode:      "tmux",
		Session:   "work",
		SessionID: "$0",
		ServerPID: "504",
		Pane:      "%1",
		PID:       pid,
		Start:     start,
		SID:       sid,
		LenSpec:   "keys",
		Keys:      []string{"Up", "Down", "Enter"},
		Gate:      "",
	})
	if res.Exit != exitTmuxPaneMoved {
		t.Fatalf("mid-sequence move exited %d, want %d", res.Exit, exitTmuxPaneMoved)
	}
	loggedBytes, _ := os.ReadFile(keyLog)
	lines := strings.Fields(string(loggedBytes))
	if len(lines) != 1 || lines[0] != "Up" {
		t.Fatalf("expected only 1st key 'Up' before pane moved, got %v", lines)
	}
}

// TestPaneSenderApprovalCardParityAndRenameRealTmux verifies on a real isolated
// tmux server (corrald path):
//  1. Raw capture-pane bytes and steady/panel digests match byte-for-byte between
//     tmux CLI (what SSH card screen read returns) and TmuxExecutor.CapturePane
//     (what corrald PaneSender compares), including all trailing blank rows.
//  2. Approval menu reply (reply:<digest>:<hexTarget> with Enter) succeeds on a
//     static inactive pane without mutating active pane focus.
//  3. After external `tmux rename-session -t '=dev:' dev-renamed`, text paste
//     send, locate (with and without pane), screen capture, and approval reply
//     all succeed using immutable SessionID + ServerPID even when passed the
//     stale Session/TmuxName "dev".
func TestPaneSenderApprovalCardParityAndRenameRealTmux(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	socketName, tmpDir, tmuxBin := startIsolatedTmuxForAgentTest(t)
	home := t.TempDir()
	defer daemon.SetTrustedTmuxCheckRootForTest(home)()
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{home, filepath.Join(home, ".local"), binDir} {
		_ = os.Chmod(d, 0o700)
	}
	localTmux := filepath.Join(binDir, "tmux")
	if rawBin, err := os.ReadFile(tmuxBin); err != nil {
		t.Fatalf("read tmux binary: %v", err)
	} else if err := os.WriteFile(localTmux, rawBin, 0o755); err != nil {
		t.Fatalf("write local tmux copy: %v", err)
	}
	uid := uint32(os.Geteuid())
	const sidA = "11111111-1111-4111-8111-111111111111"
	const sidC = "22222222-2222-4222-8222-222222222222"

	promptCmd := `printf '[Claude-API] status=waiting\n────────────────────────────────────────\nBash command\n  Approve DB migration\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n'; exec cat`
	idleCmd := `printf '[Claude-Web] status=idle\n────────────────────────────────────────\n❯ \n────────────────────────────────────────\n'; IFS= read -r line; printf '\033[2J\033[HECHO:%s\n' "$line"; exec sleep 60`

	runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "new-session", "-d", "-s", "dev", "-n", "backend", "-x", "80", "-y", "24", "sh", "-c", promptCmd)
	paneA := runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "list-panes", "-t", "dev:backend", "-F", "#{pane_id}")
	paneB := runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "split-window", "-t", "dev:backend", "-h", "-P", "-F", "#{pane_id}", "sleep 60")
	paneC := runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "new-window", "-t", "dev", "-n", "frontend", "-P", "-F", "#{pane_id}", "sh", "-c", idleCmd)
	runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "select-window", "-t", "dev:backend")
	runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "select-pane", "-t", paneB)

	metaA := strings.Fields(runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", paneA, "#{pid} #{session_id} #{pane_id} #{pane_tty}"))
	metaC := strings.Fields(runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", paneC, "#{pid} #{session_id} #{pane_id} #{pane_tty}"))
	if len(metaA) < 4 || len(metaC) < 4 {
		t.Fatalf("unexpected pane metadata: A=%v C=%v", metaA, metaC)
	}
	srvPID, sessID, ttyA, ttyC := metaA[0], metaA[1], metaA[3], metaC[3]

	pidA, startA := waitForPaneClaudeProc(t, ttyA, home, sidA)
	pidC, startC := waitForPaneClaudeProc(t, ttyC, home, sidC)
	writeSess := func(pid, start int64, sid, status, wf string) {
		t.Helper()
		p := filepath.Join(home, ".claude", "sessions", strconv.FormatInt(pid, 10)+".json")
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":%d,"status":%q,"waitingFor":%q}`, pid, sid, start, status, wf)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeSess(pidA, startA, sidA, "waiting", "permission prompt")
	writeSess(pidC, startC, sidC, "idle", "")

	tmuxExec := NewTmuxExecutorWithPath(home, localTmux, uid)
	tmuxExec.SetSocketForTest(socketName, tmpDir)
	val := NewPathValidator(home, uid, "/proc")
	loc, err := NewLocator(LocatorOptions{ProcRoot: "/proc", Home: home, UID: &uid, Tmux: tmuxExec})
	if err != nil {
		t.Fatal(err)
	}
	ps := NewPaneSender(loc, val, tmuxExec, NewHerdrExecutor(uid, newCapReader("/proc"), val))
	ps.SetRuntimeDirForTest(t.TempDir())
	ps.sleepFn = func(context.Context, time.Duration) error { return nil }

	rawCLICapture := func(pane string, ansi bool) []byte {
		t.Helper()
		args := []string{"-L", socketName, "-u", "capture-pane", "-p"}
		if ansi {
			args = append(args, "-e")
		}
		args = append(args, "-t", pane)
		cmd := exec.Command(tmuxBin, args...)
		env := make([]string, 0, len(os.Environ())+1)
		for _, e := range os.Environ() {
			if strings.HasPrefix(e, "TMUX=") || strings.HasPrefix(e, "TMUX_PANE=") || strings.HasPrefix(e, "TMUX_TMPDIR=") {
				continue
			}
			env = append(env, e)
		}
		cmd.Env = append(env, "TMUX_TMPDIR="+tmpDir)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("raw capture-pane %s failed: %v", pane, err)
		}
		return out
	}

	// Wait until static screens render.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		bA, errA := tmuxExec.CapturePane(context.Background(), paneA, false)
		bC, errC := tmuxExec.CapturePane(context.Background(), paneC, false)
		if errA == nil && strings.Contains(string(bA), "❯ 1. Yes") && errC == nil && strings.Contains(string(bC), "❯") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 1. Byte-for-byte parity between CLI capture (card read) and corrald TmuxExecutor.CapturePane.
	cliPlain := rawCLICapture(paneA, false)
	corraldPlain, err := tmuxExec.CapturePane(context.Background(), paneA, false)
	if err != nil {
		t.Fatalf("CapturePane(plain) failed: %v", err)
	}
	if !bytes.Equal(cliPlain, corraldPlain) {
		t.Fatalf("CLI capture != corrald CapturePane (plain): cli=%d corrald=%d", len(cliPlain), len(corraldPlain))
	}
	if trailing := len(corraldPlain) - len(bytes.TrimRight(corraldPlain, "\n")); trailing < 5 {
		t.Fatalf("expected trailing blank rows in 24-row tmux capture, got %d", trailing)
	}
	cliANSI := rawCLICapture(paneA, true)
	corraldANSI, err := tmuxExec.CapturePane(context.Background(), paneA, true)
	if err != nil {
		t.Fatalf("CapturePane(ansi) failed: %v", err)
	}
	if !bytes.Equal(cliANSI, corraldANSI) {
		t.Fatalf("CLI capture != corrald CapturePane (ansi): cli=%d corrald=%d", len(cliANSI), len(corraldANSI))
	}
	if steadyDigest(cliPlain) != steadyDigest(corraldPlain) || panelDigest(cliANSI) != panelDigest(corraldANSI) {
		t.Fatal("steady/panel digests diverged between CLI capture and corrald CapturePane")
	}

	// 2. Approval menu reply (reply:<digest>:<hexTarget> + Enter) on inactive paneA via corrald.
	cardDigest := steadyDigest(cliPlain)
	wantTarget, err := convo.ResolveMenuEnterTarget("claude", string(cliPlain), []string{"enter"}, "")
	if err != nil || !strings.Contains(wantTarget, "Yes") {
		t.Fatalf("ResolveMenuEnterTarget = (%q, %v), want Yes", wantTarget, err)
	}
	replyGate := "reply:" + cardDigest + ":" + hex.EncodeToString([]byte(wantTarget))
	res := ps.Send(context.Background(), proto.PaneSendParams{
		OpID:      proto.NewOpID(time.Now()),
		Mode:      "tmux",
		Session:   "dev",
		SessionID: sessID,
		ServerPID: srvPID,
		Pane:      paneA,
		PID:       pidA,
		Start:     startA,
		SID:       sidA,
		LenSpec:   "keys",
		Keys:      []string{"Enter"},
		Gate:      replyGate,
	})
	if res.Exit != 0 {
		t.Fatalf("corrald approval reply on inactive paneA failed: exit=%d", res.Exit)
	}
	if activeNow := runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "display-message", "-p", "-t", sessID, "#{pane_id}"); activeNow != paneB {
		t.Fatalf("active pane mutated after corrald approval reply: got %s, want %s", activeNow, paneB)
	}

	// 3. External `tmux rename-session -t '=dev:' dev-renamed`:
	//    Locate (with and without pane), text send to inactive paneC, and approval
	//    reply to inactive paneA MUST all succeed with stale Session/TmuxName="dev".
	runIsolatedTmux(t, tmuxBin, socketName, tmpDir, "rename-session", "-t", "=dev:", "dev-renamed")

	locWithPane := string(loc.Locate(context.Background(), proto.AgentLocateParams{
		Mode:          "tmux",
		TmuxName:      "dev", // stale session name
		TmuxPane:      paneC,
		TmuxSessionID: sessID,
		TmuxServerPID: srvPID,
	}))
	if !strings.Contains(locWithPane, "panetty="+ttyC+"\x00") || !strings.Contains(locWithPane, "panetitle=") {
		t.Fatalf("corrald locate(paneC) after rename missing panetty/panetitle: %q", locWithPane)
	}
	locNoPane := string(loc.Locate(context.Background(), proto.AgentLocateParams{
		Mode:          "tmux",
		TmuxName:      "dev", // stale session name
		TmuxSessionID: sessID,
		TmuxServerPID: srvPID,
	}))
	if !strings.Contains(locNoPane, "tmux="+paneB+" "+srvPID+" ") {
		t.Fatalf("corrald locate(no pane) after rename missing tmux active pane: %q", locNoPane)
	}

	// Send text to inactive paneC after external rename (full paste-buffer + Enter).
	msgText := "e2e-hello-two"
	res = ps.Send(context.Background(), proto.PaneSendParams{
		OpID:      proto.NewOpID(time.Now()),
		Mode:      "tmux",
		Session:   "dev", // stale session name
		SessionID: sessID,
		ServerPID: srvPID,
		Pane:      paneC,
		PID:       pidC,
		Start:     startC,
		SID:       sidC,
		LenSpec:   strconv.Itoa(len(msgText)),
		Text:      []byte(msgText),
		Gate:      "free",
	})
	if res.Exit != 0 {
		t.Fatalf("corrald text send to inactive paneC after rename failed: exit=%d", res.Exit)
	}
	deadline = time.Now().Add(3 * time.Second)
	var afterSend []byte
	for time.Now().Before(deadline) {
		afterSend, err = tmuxExec.CapturePane(context.Background(), paneC, false)
		if err == nil && strings.Contains(string(afterSend), "ECHO:"+msgText) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil || !strings.Contains(string(afterSend), "ECHO:"+msgText) {
		t.Fatalf("expected ECHO:%s in paneC after corrald send, err=%v screen=%q", msgText, err, string(afterSend))
	}

	// Approval reply on inactive paneA after external rename.
	afterPlain := rawCLICapture(paneA, false)
	replyGateAfter := "reply:" + steadyDigest(afterPlain) + ":" + hex.EncodeToString([]byte(wantTarget))
	res = ps.Send(context.Background(), proto.PaneSendParams{
		OpID:      proto.NewOpID(time.Now()),
		Mode:      "tmux",
		Session:   "dev", // stale session name
		SessionID: sessID,
		ServerPID: srvPID,
		Pane:      paneA,
		PID:       pidA,
		Start:     startA,
		SID:       sidA,
		LenSpec:   "keys",
		Keys:      []string{"Enter"},
		Gate:      replyGateAfter,
	})
	if res.Exit != 0 {
		t.Fatalf("corrald approval reply on inactive paneA after rename failed: exit=%d", res.Exit)
	}
}
