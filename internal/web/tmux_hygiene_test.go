package web

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// tmuxParentWatchShell returns a POSIX /bin/sh script that optionally runs
// prefix and then polls the current go test process PID, exiting as soon as it
// is gone so tmux's exit-empty ends the isolated test server even if go test
// is killed by its timeout (when t.Cleanup does not run).
// When execPrefix is non-empty (e.g. "export FOO=bar"), it runs execPrefix and
// then `exec /bin/sh -c ...` so exported variables appear in /proc/<pane_pid>/environ.
func tmuxParentWatchShell(execPrefix string) string {
	pid := os.Getpid()
	loop := fmt.Sprintf("while kill -0 %d 2>/dev/null; do sleep 0.2; done", pid)
	if execPrefix == "" {
		return loop
	}
	return fmt.Sprintf("%s; exec /bin/sh -c '%s'", execPrefix, loop)
}

const testTmuxDirMarker = ".corral-go-test"

// mkTestTmuxTmpDir creates an isolated 0700 TMUX_TMPDIR carrying the current
// go test process PID (ctm-p<pid>-*) and a marker file (.corral-go-test) so
// startup cleanup only ever touches directories created by our own tests.
func mkTestTmuxTmpDir(t *testing.T) string {
	t.Helper()
	prefix := fmt.Sprintf("ctm-p%d-*", os.Getpid())
	dir, err := os.MkdirTemp("/tmp", prefix)
	if err != nil {
		dir, err = os.MkdirTemp("", prefix)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	marker := filepath.Join(dir, testTmuxDirMarker)
	if err := os.WriteFile(marker, []byte(fmt.Sprintf("pid=%d\n", os.Getpid())), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	return dir
}

// parseTestTmuxDirOwnerPID extracts the owner go test PID from a test
// TMUX_TMPDIR name (ctm-p<pid>-<rand>). Returns (0, false) for any other name.
func parseTestTmuxDirOwnerPID(name string) (int, bool) {
	if !strings.HasPrefix(name, "ctm-p") {
		return 0, false
	}
	rest := strings.TrimPrefix(name, "ctm-p")
	digits := rest
	if idx := strings.IndexByte(rest, '-'); idx >= 0 {
		digits = rest[:idx]
	}
	if digits == "" {
		return 0, false
	}
	pid, err := strconv.Atoi(digits)
	if err != nil || pid <= 1 {
		return 0, false
	}
	return pid, true
}

func isTestOwnerPIDAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		if j := strings.LastIndex(string(b), ") "); j >= 0 {
			f := strings.Fields(string(b)[j+2:])
			if len(f) > 0 && (f[0] == "Z" || f[0] == "X" || f[0] == "x") {
				return false
			}
			return true
		}
	} else if os.IsNotExist(err) {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func killTmuxSocketBestEffort(tmuxBin, sockPath string) {
	if tmuxBin == "" || sockPath == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, tmuxBin, "-S", sockPath, "kill-server").Run()
}

// cleanupStaleTestTmuxSockets removes the ctm-* test TMUX_TMPDIRs (and the test
// tmux servers inside) left behind in /tmp (and os.TempDir()) by previous go test runs
// whose owner PID is no longer alive. Never touches sockets owned by live PIDs
// or non-test sockets.
func cleanupStaleTestTmuxSockets() {
	bases := []string{"/tmp"}
	if td := os.TempDir(); td != "" && td != "/tmp" {
		bases = append(bases, td)
	}
	tmuxBin, _ := exec.LookPath("tmux")
	uid := os.Geteuid()
	for _, base := range bases {
		cleanupStaleTestTmuxInBase(base, uid, tmuxBin, isTestOwnerPIDAlive)
	}
}

func cleanupStaleTestTmuxInBase(base string, uid int, tmuxBin string, pidAlive func(int) bool) {
	tmuxSub := fmt.Sprintf("tmux-%d", uid)

	// The shared socket directory <base>/tmux-<uid>/ holds the user's own tmux
	// servers too, and their names are free-form: never touch it. Test servers
	// live in their own ctm-p<pid>-* TMUX_TMPDIR, cleaned below.

	// Clean stale ctm-p<pid>-* test TMUX_TMPDIRs in <base>/ ONLY when our
	// marker file (.corral-go-test) is present AND the owner PID is dead.
	// Unmarked ctm-* directories are never touched or signaled.
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() {
			continue
		}
		pid, ok := parseTestTmuxDirOwnerPID(name)
		if !ok {
			continue
		}
		dirPath := filepath.Join(base, name)
		fi, lerr := os.Lstat(filepath.Join(dirPath, testTmuxDirMarker))
		if lerr != nil || !fi.Mode().IsRegular() {
			continue
		}
		if pidAlive(pid) {
			continue
		}
		// Kill any lingering server on sockets inside before removing.
		if socks, serr := os.ReadDir(filepath.Join(dirPath, tmuxSub)); serr == nil {
			for _, s := range socks {
				killTmuxSocketBestEffort(tmuxBin, filepath.Join(dirPath, tmuxSub, s.Name()))
			}
		}
		_ = os.RemoveAll(dirPath)
	}
}

func TestCleanupStaleTestTmuxInBase(t *testing.T) {
	base := t.TempDir()
	uid := os.Geteuid()
	tmuxSub := fmt.Sprintf("tmux-%d", uid)
	livePID := os.Getpid()
	deadPID := 99999991

	mustWrite := func(rel string) string {
		p := filepath.Join(base, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	deadSock := mustWrite(filepath.Join(tmuxSub, fmt.Sprintf("p%d-100", deadPID)))
	liveSock := mustWrite(filepath.Join(tmuxSub, fmt.Sprintf("p%d-100", livePID)))
	userSock := mustWrite(filepath.Join(tmuxSub, "default"))

	// Marked test dirs (created by mkTestTmuxTmpDir): dead owner is reaped, live owner is kept.
	deadDir := filepath.Join(base, fmt.Sprintf("ctm-p%d-aaa", deadPID))
	_ = mustWrite(filepath.Join(fmt.Sprintf("ctm-p%d-aaa", deadPID), ".corral-go-test"))
	deadDirSock := mustWrite(filepath.Join(fmt.Sprintf("ctm-p%d-aaa", deadPID), tmuxSub, fmt.Sprintf("p%d-200", deadPID)))

	_ = mustWrite(filepath.Join(fmt.Sprintf("ctm-p%d-bbb", livePID), ".corral-go-test"))
	liveDirSock := mustWrite(filepath.Join(fmt.Sprintf("ctm-p%d-bbb", livePID), tmuxSub, fmt.Sprintf("p%d-400", livePID)))

	// Unmarked directories that happen to share our prefix must NEVER be touched or killed.
	unmarkedBackup := mustWrite(filepath.Join(fmt.Sprintf("ctm-p%d-backup", deadPID), "important.txt"))
	unmarkedWorkSock := mustWrite(filepath.Join("ctm-work", tmuxSub, fmt.Sprintf("t%d-build", deadPID)))

	// Record any tmux kill-server invocations via a fake tmux binary so we also
	// prove unmarked sockets are never signaled.
	killLog := filepath.Join(base, "tmux-kills.log")
	fakeTmux := filepath.Join(base, "fake-tmux")
	if err := os.WriteFile(fakeTmux, []byte(fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %q\n", killLog)), 0o700); err != nil {
		t.Fatal(err)
	}

	cleanupStaleTestTmuxInBase(base, uid, fakeTmux, func(pid int) bool {
		return pid == livePID
	})

	if _, err := os.Stat(deadDir); !os.IsNotExist(err) {
		t.Fatalf("expected marked stale dir %s to be removed, err=%v", deadDir, err)
	}
	// A test-looking name in the shared socket directory or an unmarked ctm-* dir may belong to the user.
	for _, kept := range []string{deadSock, liveSock, userSock, liveDirSock, unmarkedBackup, unmarkedWorkSock} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected non-test/live path %s to be preserved, err=%v", kept, err)
		}
	}
	killsBytes, err := os.ReadFile(killLog)
	if err != nil {
		t.Fatalf("expected fake tmux kill log to record dead marked socket: %v", err)
	}
	kills := string(killsBytes)
	if !strings.Contains(kills, deadDirSock) {
		t.Fatalf("expected marked dead socket %s to be killed, log=%q", deadDirSock, kills)
	}
	if strings.Contains(kills, unmarkedWorkSock) {
		t.Fatalf("unmarked socket %s must never be killed, log=%q", unmarkedWorkSock, kills)
	}
}

func TestTmuxParentWatchExitsWhenOwnerDies(t *testing.T) {
	// Spawn a short-lived dummy process, then run a watcher polling its PID and
	// verify the watcher exits promptly once the dummy process is gone.
	dummy := exec.Command("/bin/sh", "-c", "sleep 30")
	if err := dummy.Start(); err != nil {
		t.Fatal(err)
	}
	dummyPID := dummy.Process.Pid

	watch := exec.Command("/bin/sh", "-c", fmt.Sprintf("while kill -0 %d 2>/dev/null; do sleep 0.05; done", dummyPID))
	if err := watch.Start(); err != nil {
		_ = dummy.Process.Kill()
		_ = dummy.Wait()
		t.Fatal(err)
	}

	_ = dummy.Process.Kill()
	_ = dummy.Wait()

	done := make(chan error, 1)
	go func() { done <- watch.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watcher exited with error: %v", err)
		}
	case <-time.After(2 * time.Second):
		_ = watch.Process.Kill()
		t.Fatal("watcher did not exit promptly after owner PID died")
	}
}
