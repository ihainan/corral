//go:build linux

package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/agent"
	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/perf"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

const fakeTUIAgentSrc = `package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func isParentGone(pid int, wantStart string) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		if os.IsNotExist(err) {
			return true
		}
		return syscall.Kill(pid, 0) != nil
	}
	j := strings.LastIndex(string(b), ") ")
	if j < 0 {
		return true
	}
	f := strings.Fields(string(b)[j+2:])
	if len(f) <= 19 {
		return true
	}
	if f[0] == "Z" || f[0] == "X" || f[0] == "x" {
		return true
	}
	if wantStart != "" && f[19] != wantStart {
		return true
	}
	return false
}

func setRaw(fd uintptr) {
	var t syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&t))); errno != 0 {
		return
	}
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	t.Oflag &^= syscall.OPOST
	t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cflag &^= syscall.CSIZE | syscall.PARENB
	t.Cflag |= syscall.CS8
	t.Cc[syscall.VMIN] = 1
	t.Cc[syscall.VTIME] = 0
	syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&t)))
}

func drawScreen(content []byte, title []byte) {
	var buf bytes.Buffer
	buf.WriteString("\x1b[2J\x1b[H")
	// Convert bare LF to CRLF for raw tty rendering.
	s := strings.ReplaceAll(string(content), "\r\n", "\n")
	buf.WriteString(strings.ReplaceAll(s, "\n", "\r\n"))
	if len(title) > 0 {
		buf.WriteString("\x1b]2;")
		buf.Write(bytes.TrimRight(title, "\r\n"))
		buf.WriteString("\x07")
	}
	_, _ = os.Stdout.Write(buf.Bytes())
}

func main() {
	if parentPID, err := strconv.Atoi(strings.TrimSpace(os.Getenv("FAKE_PARENT_PID"))); err == nil && parentPID > 1 {
		parentStart := strings.TrimSpace(os.Getenv("FAKE_PARENT_START"))
		tmuxBinEnv := os.Getenv("FAKE_TMUX_BIN")
		tmuxSockEnv := os.Getenv("FAKE_TMUX_SOCKET")
		tmuxTmpEnv := os.Getenv("FAKE_TMUX_TMPDIR")
		go func() {
			for {
				if isParentGone(parentPID, parentStart) {
					if tmuxBinEnv != "" && tmuxSockEnv != "" {
						ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
						cmd := exec.CommandContext(ctx, tmuxBinEnv, "-L", tmuxSockEnv, "kill-server")
						if tmuxTmpEnv != "" {
							cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+tmuxTmpEnv)
						}
						_ = cmd.Run()
						cancel()
					}
					os.Exit(0)
				}
				time.Sleep(150 * time.Millisecond)
			}
		}()
	}

	setRaw(os.Stdin.Fd())
	// Enable bracketed paste mode so tmux paste-buffer -p wraps pasted text.
	_, _ = os.Stdout.WriteString("\x1b[?2004h")

	var opened []*os.File
	if files := os.Getenv("FAKE_OPEN_FILES"); files != "" {
		for _, p := range strings.Split(files, ",") {
			if p == "" {
				continue
			}
			if f, err := os.Open(p); err == nil {
				opened = append(opened, f)
			}
		}
	}
	defer func() {
		for _, f := range opened {
			_ = f.Close()
		}
	}()

	stateDir := os.Getenv("FAKE_STATE_DIR")
	screenPath := filepath.Join(stateDir, "screen.txt")
	titlePath := filepath.Join(stateDir, "title.txt")
	inputLogPath := filepath.Join(stateDir, "input.log")
	readyPath := filepath.Join(stateDir, "ready")
	pidPath := filepath.Join(stateDir, "pid")
	genPath := filepath.Join(stateDir, "gen")
	sessPath := os.Getenv("FAKE_CLAUDE_SESS_FILE")
	if sessPath == "" {
		cfg := os.Getenv("CLAUDE_CONFIG_DIR")
		if cfg == "" {
			cfg = filepath.Join(os.Getenv("HOME"), ".claude")
		}
		sessPath = filepath.Join(cfg, "sessions", strconv.Itoa(os.Getpid())+".json")
	}

	_ = writeAtomic(pidPath, []byte(strconv.Itoa(os.Getpid())))

	var refreshMu sync.Mutex
	var lastScreen, lastTitle []byte
	var flickerN int
	flickerPath := filepath.Join(stateDir, "flicker")
	refresh := func() {
		refreshMu.Lock()
		defer refreshMu.Unlock()
		sc, _ := os.ReadFile(screenPath)
		ti, _ := os.ReadFile(titlePath)
		if _, ferr := os.Stat(flickerPath); ferr == nil {
			flickerN++
			sc = append(append([]byte(nil), sc...), []byte("\nframe-"+strconv.Itoa(flickerN)+"\n")...)
		}
		if !bytes.Equal(sc, lastScreen) || !bytes.Equal(ti, lastTitle) {
			lastScreen = append([]byte(nil), sc...)
			lastTitle = append([]byte(nil), ti...)
			drawScreen(sc, ti)
		}
	}
	refresh()
	_ = writeAtomic(readyPath, []byte("ok"))

	go func() {
		for {
			time.Sleep(40 * time.Millisecond)
			refresh()
		}
	}()

	buf := make([]byte, 4096)
	var acc []byte
	for {
		n, err := os.Stdin.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			f, oerr := os.OpenFile(inputLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if oerr == nil {
				_, _ = f.Write(chunk)
				_ = f.Close()
			}
			acc = append(acc, chunk...)

			// Hook 1: bracketed paste completed.
			if bytes.Contains(acc, []byte("\x1b[201~")) {
				onPaste := filepath.Join(stateDir, "on_paste.screen")
				if b, rerr := os.ReadFile(onPaste); rerr == nil {
					_ = os.Remove(onPaste)
					delayMs := 0
					if db, derr := os.ReadFile(filepath.Join(stateDir, "on_paste.delay_ms")); derr == nil {
						delayMs, _ = strconv.Atoi(strings.TrimSpace(string(db)))
						_ = os.Remove(filepath.Join(stateDir, "on_paste.delay_ms"))
					}
					statusPath := filepath.Join(stateDir, "on_paste.status_json")
					statusBytes, hasStatus := os.ReadFile(statusPath)
					if hasStatus == nil {
						_ = os.Remove(statusPath)
					}
					genBefore, _ := os.ReadFile(genPath)
					if delayMs > 0 {
						go func(nextScreen []byte, d int, st []byte, applySt bool, wantGen []byte) {
							time.Sleep(time.Duration(d) * time.Millisecond)
							if curGen, _ := os.ReadFile(genPath); !bytes.Equal(curGen, wantGen) {
								return
							}
							if applySt && sessPath != "" {
								_ = writeAtomic(sessPath, st)
							}
							_ = writeAtomic(screenPath, nextScreen)
							refresh()
						}(b, delayMs, statusBytes, hasStatus == nil, genBefore)
					} else {
						if hasStatus == nil && sessPath != "" {
							_ = writeAtomic(sessPath, statusBytes)
						}
						_ = writeAtomic(screenPath, b)
						refresh()
					}
				}
				acc = nil
			}

			// Hook 2: standalone Escape (not part of CSI sequence).
			if bytes.Equal(chunk, []byte{0x1b}) {
				onEsc := filepath.Join(stateDir, "on_esc.screen")
				if b, rerr := os.ReadFile(onEsc); rerr == nil {
					_ = os.Remove(onEsc)
					delayMs := 0
					if db, derr := os.ReadFile(filepath.Join(stateDir, "on_esc.delay_ms")); derr == nil {
						delayMs, _ = strconv.Atoi(strings.TrimSpace(string(db)))
						_ = os.Remove(filepath.Join(stateDir, "on_esc.delay_ms"))
					}
					statusPath := filepath.Join(stateDir, "on_esc.status_json")
					statusBytes, hasStatus := os.ReadFile(statusPath)
					if hasStatus == nil {
						_ = os.Remove(statusPath)
					}
					genBefore, _ := os.ReadFile(genPath)
					if delayMs > 0 {
						go func(nextScreen []byte, d int, st []byte, applySt bool, wantGen []byte) {
							time.Sleep(time.Duration(d) * time.Millisecond)
							if curGen, _ := os.ReadFile(genPath); !bytes.Equal(curGen, wantGen) {
								return
							}
							if applySt && sessPath != "" {
								_ = writeAtomic(sessPath, st)
							}
							_ = writeAtomic(screenPath, nextScreen)
							refresh()
						}(b, delayMs, statusBytes, hasStatus == nil, genBefore)
					} else {
						if hasStatus == nil && sessPath != "" {
							_ = writeAtomic(sessPath, statusBytes)
						}
						_ = writeAtomic(screenPath, b)
						refresh()
					}
				}
			}

			// Hook 3: Enter key (\r).
			if bytes.ContainsRune(chunk, '\r') {
				onEnter := filepath.Join(stateDir, "on_enter.screen")
				if b, rerr := os.ReadFile(onEnter); rerr == nil {
					onEnter2 := filepath.Join(stateDir, "on_enter2.screen")
					if b2, rerr2 := os.ReadFile(onEnter2); rerr2 == nil {
						_ = os.Remove(onEnter2)
						_ = writeAtomic(onEnter, b2)
					} else {
						_ = os.Remove(onEnter)
					}
					_ = writeAtomic(screenPath, b)
					refresh()
				}
			}
		}
		if err != nil {
			return
		}
	}
}
`

var (
	fakeTUIBinOnce sync.Once
	fakeTUIBinPath string
	fakeTUIBinErr  error
)

func buildFakeTUIAgent(t *testing.T) string {
	t.Helper()
	fakeTUIBinOnce.Do(func() {
		dir, err := sharedTestDir("corral-fake-tui-*")
		if err != nil {
			fakeTUIBinErr = err
			return
		}
		src := filepath.Join(dir, "main.go")
		if err := os.WriteFile(src, []byte(fakeTUIAgentSrc), 0o600); err != nil {
			fakeTUIBinErr = err
			return
		}
		bin := filepath.Join(dir, "faketui")
		cmd := exec.Command("go", "build", "-o", bin, src)
		if out, err := cmd.CombinedOutput(); err != nil {
			fakeTUIBinErr = fmt.Errorf("build fake tui: %v\n%s", err, out)
			return
		}
		fakeTUIBinPath = bin
	})
	if fakeTUIBinErr != nil {
		t.Fatal(fakeTUIBinErr)
	}
	return fakeTUIBinPath
}

type isolatedTmuxHarness struct {
	t          *testing.T
	home       string
	tmuxTmpDir string
	socketName string
	tmuxBin    string
	wrapperDir string
	session    string
	sessionID  string
	serverPID  string
	paneID     string
	stateDir   string
	agentPID   int64
	agentStart int64
	sessFile   string
	sender     *agent.PaneSender
	locator    *agent.Locator
	screenGen  int
}

func startIsolatedTmuxAgent(t *testing.T, agentComm, claudeCfgSubdir string, extraEnv []string, openFiles []string) *isolatedTmuxHarness {
	t.Helper()
	sysTmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	for _, p := range []string{"sh", "awk", "sha256sum"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("missing " + p)
		}
	}
	tuiBin := buildFakeTUIAgent(t)

	home := t.TempDir()
	// Copy the system tmux binary into a 0755 directory inside home and pin
	// daemon's trusted-tmux root there so tests never depend on host directory
	// permissions or user-namespace UID mapping outside t.TempDir().
	trustedRoot := filepath.Join(home, "trusted-tmux")
	if err := os.MkdirAll(trustedRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(trustedRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	tmuxBin := filepath.Join(trustedRoot, "tmux")
	if rawTmux, err := os.ReadFile(sysTmuxBin); err != nil {
		t.Fatalf("read tmux binary: %v", err)
	} else if err := os.WriteFile(tmuxBin, rawTmux, 0o755); err != nil {
		t.Fatalf("copy tmux binary: %v", err)
	}
	if err := os.Chmod(tmuxBin, 0o755); err != nil {
		t.Fatal(err)
	}
	restoreTmuxRoot := daemon.SetTrustedTmuxCheckRootForTest(trustedRoot)
	t.Cleanup(restoreTmuxRoot)
	tmuxTmpDir := mkTestTmuxTmpDir(t)
	t.Cleanup(func() { _ = os.RemoveAll(tmuxTmpDir) })
	stateDir := filepath.Join(home, "tui-state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(home, "agent-bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	agentExec := filepath.Join(binDir, agentComm)
	if err := os.Symlink(tuiBin, agentExec); err != nil {
		t.Fatal(err)
	}

	socketName := fmt.Sprintf("p%d-%d", os.Getpid(), time.Now().UnixNano()%1000000)
	sessionName := "p1b_sess"

	// Wrapper `tmux` binary in wrapperDir so the original convoGated shell script
	// automatically targets the exact isolated `-L socketName` tmux server.
	wrapperDir := filepath.Join(home, "shim-bin")
	if err := os.MkdirAll(wrapperDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shim := fmt.Sprintf("#!/bin/sh\nTMUX_TMPDIR=%q exec %q -L %q \"$@\"\n", tmuxTmpDir, tmuxBin, socketName)
	if err := os.WriteFile(filepath.Join(wrapperDir, "tmux"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}

	clcfg := filepath.Join(home, ".claude")
	if claudeCfgSubdir != "" {
		clcfg = filepath.Join(home, claudeCfgSubdir)
	}
	if err := os.MkdirAll(filepath.Join(clcfg, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Build tmux new-session command launching our fake agent directly as pane PID.
	parentPID := os.Getpid()
	parentStart := waitForProcStart(t, parentPID)
	envArgs := []string{
		"HOME=" + home,
		"FAKE_STATE_DIR=" + stateDir,
		"FAKE_OPEN_FILES=" + strings.Join(openFiles, ","),
		"FAKE_PARENT_PID=" + strconv.Itoa(parentPID),
		"FAKE_PARENT_START=" + parentStart,
		"FAKE_TMUX_BIN=" + tmuxBin,
		"FAKE_TMUX_SOCKET=" + socketName,
		"FAKE_TMUX_TMPDIR=" + tmuxTmpDir,
	}
	if claudeCfgSubdir != "" {
		envArgs = append(envArgs, "CLAUDE_CONFIG_DIR="+clcfg)
	}
	envArgs = append(envArgs, extraEnv...)

	var shellCmd strings.Builder
	shellCmd.WriteString("exec env")
	for _, kv := range envArgs {
		shellCmd.WriteString(" ")
		shellCmd.WriteString(strconv.Quote(kv))
	}
	shellCmd.WriteString(" ")
	shellCmd.WriteString(strconv.Quote(agentExec))

	mkCmd := exec.Command(
		tmuxBin, "-f", "/dev/null", "-L", socketName,
		"new-session", "-d", "-x", "100", "-y", "30", "-s", sessionName, shellCmd.String(),
		";", "set-option", "-g", "exit-empty", "on",
		";", "set-option", "-g", "remain-on-exit", "off",
	)
	mkCmd.Env = append(os.Environ(), "TMUX_TMPDIR="+tmuxTmpDir)
	if out, err := mkCmd.CombinedOutput(); err != nil {
		t.Fatalf("tmux new-session failed: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		killCmd := exec.Command(tmuxBin, "-L", socketName, "kill-server")
		killCmd.Env = append(os.Environ(), "TMUX_TMPDIR="+tmuxTmpDir)
		_ = killCmd.Run()
	})

	// Wait for agent to start and draw initial frame.
	waitForFile(t, filepath.Join(stateDir, "ready"))
	pidBytes := waitForFile(t, filepath.Join(stateDir, "pid"))
	agentPID, err := strconv.ParseInt(strings.TrimSpace(pidBytes), 10, 64)
	if err != nil {
		t.Fatalf("parse agent pid: %v", err)
	}
	t.Cleanup(func() {
		if p, perr := os.FindProcess(int(agentPID)); perr == nil {
			_ = p.Kill()
		}
		killCmd := exec.Command(tmuxBin, "-L", socketName, "kill-server")
		killCmd.Env = append(os.Environ(), "TMUX_TMPDIR="+tmuxTmpDir)
		_ = killCmd.Run()
		procPath := filepath.Join("/proc", strconv.FormatInt(agentPID, 10))
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			if _, serr := os.Stat(procPath); serr != nil {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
	})
	startStr := waitForProcStart(t, int(agentPID))
	agentStart, err := strconv.ParseInt(startStr, 10, 64)
	if err != nil {
		t.Fatalf("parse agent start: %v", err)
	}

	// Query immutable session_id, server PID, and pane ID from isolated tmux server.
	qCmd := exec.Command(tmuxBin, "-L", socketName, "display-message", "-p", "-t", "="+sessionName+":", "#{session_id} #{pid} #{pane_id}")
	qCmd.Env = append(os.Environ(), "TMUX_TMPDIR="+tmuxTmpDir)
	metaOut, err := qCmd.Output()
	if err != nil {
		t.Fatalf("query tmux identity: %v", err)
	}
	metaFields := strings.Fields(strings.TrimSpace(string(metaOut)))
	if len(metaFields) != 3 {
		t.Fatalf("unexpected tmux identity output %q", string(metaOut))
	}
	sessionID, serverPID, paneID := metaFields[0], metaFields[1], metaFields[2]
	if srvPID, perr := strconv.Atoi(serverPID); perr == nil && srvPID > 1 {
		t.Cleanup(func() {
			killCmd := exec.Command(tmuxBin, "-L", socketName, "kill-server")
			killCmd.Env = append(os.Environ(), "TMUX_TMPDIR="+tmuxTmpDir)
			_ = killCmd.Run()
			killAndWaitPIDs([]int{int(agentPID), srvPID}, 2*time.Second)
		})
	}

	sessFile := filepath.Join(clcfg, "sessions", fmt.Sprintf("%d.json", agentPID))

	// Configure Go agent.PaneSender against the exact same isolated tmux server.
	uid := uint32(os.Geteuid())
	tmuxExec := agent.NewTmuxExecutorWithPath(home, tmuxBin, uid)
	tmuxExec.SetSocketForTest(socketName, tmuxTmpDir)
	val := agent.NewPathValidator(home, uid, "/proc")
	loc, err := agent.NewLocator(agent.LocatorOptions{
		Home: home,
		UID:  &uid,
		Tmux: tmuxExec,
	})
	if err != nil {
		t.Fatalf("NewLocator: %v", err)
	}
	sender := agent.NewPaneSender(loc, val, tmuxExec, nil)
	// Isolate lock directories inside home so parity tests never touch host /run/user/<uid>.
	missingSys := filepath.Join(home, "no-sys-run")
	stateRun := filepath.Join(home, ".local", "state", "corral", "run")
	if err := os.MkdirAll(stateRun, 0o700); err != nil {
		t.Fatal(err)
	}
	sender.SetLockDirsForTest(missingSys, stateRun)
	origSysRunBase := convoSystemRunBase
	convoSystemRunBase = missingSys
	t.Cleanup(func() { convoSystemRunBase = origSysRunBase })

	return &isolatedTmuxHarness{
		t:          t,
		home:       home,
		tmuxTmpDir: tmuxTmpDir,
		socketName: socketName,
		tmuxBin:    tmuxBin,
		wrapperDir: wrapperDir,
		session:    sessionName,
		sessionID:  sessionID,
		serverPID:  serverPID,
		paneID:     paneID,
		stateDir:   stateDir,
		agentPID:   agentPID,
		agentStart: agentStart,
		sessFile:   sessFile,
		sender:     sender,
		locator:    loc,
	}
}

func writeAtomicTestFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func (h *isolatedTmuxHarness) setClaudeSession(sid, status, waitingFor string) {
	h.t.Helper()
	body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":"%d","status":%q,"waitingFor":%q}`,
		h.agentPID, sid, h.agentStart, status, waitingFor)
	if err := writeAtomicTestFile(h.sessFile, []byte(body)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *isolatedTmuxHarness) setScreen(screen, title string) {
	h.t.Helper()
	h.screenGen++
	_ = writeAtomicTestFile(filepath.Join(h.stateDir, "gen"), []byte(strconv.Itoa(h.screenGen)))
	_ = os.Remove(filepath.Join(h.stateDir, "on_paste.screen"))
	_ = os.Remove(filepath.Join(h.stateDir, "on_paste.delay_ms"))
	_ = os.Remove(filepath.Join(h.stateDir, "on_paste.status_json"))
	_ = os.Remove(filepath.Join(h.stateDir, "on_esc.screen"))
	_ = os.Remove(filepath.Join(h.stateDir, "on_esc.delay_ms"))
	_ = os.Remove(filepath.Join(h.stateDir, "on_esc.status_json"))
	_ = os.Remove(filepath.Join(h.stateDir, "on_enter.screen"))
	_ = os.Remove(filepath.Join(h.stateDir, "on_enter2.screen"))
	_ = writeAtomicTestFile(filepath.Join(h.stateDir, "screen.txt"), []byte(screen))
	_ = writeAtomicTestFile(filepath.Join(h.stateDir, "title.txt"), []byte(title))
	// Wait for the tmux pane to reflect the updated frame and title. A fixed 60ms
	// sleep was not enough on the loaded build server (gate alma3g3: the next
	// capture still showed the previous frame, so ocBoxDigest failed), so poll
	// until every non-empty line of the frame and the title are visible. The wait
	// is soft: callers whose fake agent rewrites the frame still proceed.
	h.waitScreenShown(screen, title, 5*time.Second)
}

func (h *isolatedTmuxHarness) waitScreenShown(screen, title string, limit time.Duration) {
	h.t.Helper()
	var want []string
	for _, line := range strings.Split(screen, "\n") {
		if l := strings.TrimRight(line, " \t\r"); strings.TrimSpace(l) != "" {
			want = append(want, strings.TrimSpace(l))
		}
	}
	deadline := time.Now().Add(limit)
	for {
		time.Sleep(20 * time.Millisecond)
		cmd := exec.Command(h.tmuxBin, "-L", h.socketName, "-u", "display-message", "-p", "-t", h.paneID, "#{pane_title}")
		cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+h.tmuxTmpDir)
		gotTitle, _ := cmd.Output()
		cmd = exec.Command(h.tmuxBin, "-L", h.socketName, "-u", "capture-pane", "-p", "-t", h.paneID)
		cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+h.tmuxTmpDir)
		pane, _ := cmd.Output()
		ok := title == "" || strings.TrimSpace(string(gotTitle)) == strings.TrimSpace(title)
		for _, w := range want {
			if !ok {
				break
			}
			ok = strings.Contains(string(pane), w)
		}
		if ok || time.Now().After(deadline) {
			return
		}
	}
}

func (h *isolatedTmuxHarness) capture(ansi bool) []byte {
	h.t.Helper()
	args := []string{"-L", h.socketName, "-u", "capture-pane", "-p"}
	if ansi {
		args = append(args, "-e")
	}
	args = append(args, "-t", h.paneID)
	cmd := exec.Command(h.tmuxBin, args...)
	cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+h.tmuxTmpDir)
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("capture-pane: %v", err)
	}
	return out
}

func (h *isolatedTmuxHarness) resetInputLog() {
	_ = os.Remove(filepath.Join(h.stateDir, "input.log"))
}

func (h *isolatedTmuxHarness) readInputLog() []byte {
	const (
		pollEvery = 20 * time.Millisecond
		stableFor = 250 * time.Millisecond
		maxWait   = 5 * time.Second
	)
	path := filepath.Join(h.stateDir, "input.log")
	start := time.Now()
	last, _ := os.ReadFile(path)
	lastChange := start
	for {
		time.Sleep(pollEvery)
		now := time.Now()
		cur, _ := os.ReadFile(path)
		if !bytes.Equal(cur, last) {
			last = cur
			lastChange = now
		}
		if now.Sub(lastChange) >= stableFor || now.Sub(start) >= maxWait {
			return cur
		}
	}
}

func (h *isolatedTmuxHarness) readInputLogMatching(want []byte) []byte {
	const (
		pollEvery = 20 * time.Millisecond
		maxWait   = 5 * time.Second
	)
	path := filepath.Join(h.stateDir, "input.log")
	time.Sleep(40 * time.Millisecond)
	cur, _ := os.ReadFile(path)
	if bytes.Equal(cur, want) {
		return cur
	}
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		time.Sleep(pollEvery)
		cur, _ = os.ReadFile(path)
		if bytes.Equal(cur, want) {
			return cur
		}
	}
	return cur
}

func (h *isolatedTmuxHarness) targetIdentity(session string) (sessionID, serverPID string) {
	if session == h.session {
		return h.sessionID, h.serverPID
	}
	return session, h.serverPID
}

func (h *isolatedTmuxHarness) runShell(gate, session, pane string, pid, start int64, sid, lenSpec string, keys []string, read int, text string) (int, []byte) {
	h.t.Helper()
	sessionID, serverPID := h.targetIdentity(session)
	cmdStr := convoGatedWithTmux(gate, "tmux", session, pane, "", pid, start, sid, lenSpec, keys, read, tmuxTargetID{
		SessionID: sessionID,
		ServerPID: serverPID,
	})
	c := exec.Command("sh", "-c", cmdStr)
	c.Env = append(os.Environ(),
		"HOME="+h.home,
		"PATH="+h.wrapperDir+":"+os.Getenv("PATH"),
		"XDG_RUNTIME_DIR="+h.home,
	)
	if lenSpec != "keys" {
		c.Stdin = strings.NewReader(text)
	}
	out, err := c.Output()
	if err == nil {
		return 0, out
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), out
	}
	h.t.Fatalf("shell exec unexpected error: %v", err)
	return -1, nil
}

func (h *isolatedTmuxHarness) runGo(gate, session, pane string, pid, start int64, sid, lenSpec string, keys []string, read int, text string) (int, []byte) {
	h.t.Helper()
	sessionID, serverPID := h.targetIdentity(session)
	p := proto.PaneSendParams{
		OpID:      proto.NewOpID(time.Now()),
		Mode:      "tmux",
		Session:   session,
		SessionID: sessionID,
		ServerPID: serverPID,
		Pane:      pane,
		PID:       pid,
		Start:     start,
		SID:       sid,
		LenSpec:   lenSpec,
		Keys:      keys,
		Read:      read,
		Gate:      gate,
	}
	if lenSpec != "keys" {
		p.Text = []byte(text)
	}
	res := h.sender.Send(context.Background(), p)
	return res.Exit, res.Out
}

func (h *isolatedTmuxHarness) assertParity(name string, setup func(), gate, session, pane string, pid, start int64, sid, lenSpec string, keys []string, read int, text string, wantExit int) {
	h.t.Helper()
	h.t.Run(name, func(t *testing.T) {
		// Run original shell script first.
		setup()
		h.resetInputLog()
		shExit, shOut := h.runShell(gate, session, pane, pid, start, sid, lenSpec, keys, read, text)
		shIn := h.readInputLog()

		// Reset and run Go implementation.
		setup()
		h.resetInputLog()
		goExit, goOut := h.runGo(gate, session, pane, pid, start, sid, lenSpec, keys, read, text)
		goIn := h.readInputLogMatching(shIn)

		if shExit != wantExit || goExit != wantExit {
			t.Fatalf("exit mismatch: shell=%d go=%d want=%d (shOut=%q goOut=%q)", shExit, goExit, wantExit, shOut, goOut)
		}
		if !bytes.Equal(shOut, goOut) {
			t.Fatalf("stdout mismatch:\nshell: %q\ngo:    %q", shOut, goOut)
		}
		if !bytes.Equal(shIn, goIn) {
			t.Fatalf("pane input mismatch:\nshell: %q\ngo:    %q", shIn, goIn)
		}
	})
}

const (
	claudeMainIdleScreen = "● Previous reply\n\n" +
		"────────────────────────────────────────────────────────\n" +
		"❯ \n" +
		"────────────────────────────────────────────────────────\n" +
		"  ⏵⏵ auto mode on (shift+tab to cycle)\n"

	claudeMainIdleSuggestionScreen = "● Previous reply\n\n" +
		"────────────────────────────────────────────────────────\n" +
		"❯ Try \"explain this codebase\"\n" +
		"────────────────────────────────────────────────────────\n" +
		"  ⏵⏵ auto mode on (shift+tab to cycle)\n"

	claudeMainPastedScreen = "● Previous reply\n\n" +
		"────────────────────────────────────────────────────────\n" +
		"❯ hello world\n" +
		"────────────────────────────────────────────────────────\n" +
		"  ⏵⏵ auto mode on (shift+tab to cycle)\n"

	claudeMainSlashPastedScreen = "● Previous reply\n\n" +
		"────────────────────────────────────────────────────────\n" +
		"❯ /compact\n" +
		"────────────────────────────────────────────────────────\n" +
		"  ⏵⏵ auto mode on (shift+tab to cycle)\n"

	claudeMainSlashHintScreen = "● Previous reply\n\n" +
		"────────────────────────────────────────────────────────\n" +
		"❯ /compact [instructions]\n" +
		"────────────────────────────────────────────────────────\n" +
		"  ⏵⏵ auto mode on (shift+tab to cycle)\n"

	claudeMainSlashAngleHintScreen = "● Previous reply\n\n" +
		"────────────────────────────────────────────────────────\n" +
		"❯ /compact <instructions>\n" +
		"────────────────────────────────────────────────────────\n" +
		"  ⏵⏵ auto mode on (shift+tab to cycle)\n"

	claudeMainSlashAppendedScreen = "● Previous reply\n\n" +
		"────────────────────────────────────────────────────────\n" +
		"❯ /compact focus on other topic\n" +
		"────────────────────────────────────────────────────────\n" +
		"  ⏵⏵ auto mode on (shift+tab to cycle)\n"

	claudeSubagentScreen = "────────────────────────────────────────────────────────\n" +
		"❯ Message @worker…\n" +
		"────────────────────────────────────────────────────────\n" +
		"  ◯ main\n" +
		"  ● worker  doing work\n"

	claudeListScreen = "────────────────────────────────────────────────────────\n" +
		"❯ \n" +
		"────────────────────────────────────────────────────────\n" +
		"  ❯ ● main\n" +
		"  ↑/↓ to select · Enter to switch\n"

	claudeNoBoxScreen = "Some output without any prompt box at all\n"

	claudeDialogScreen = "Select a model\n\n" +
		"  ❯ 1. Sonnet\n" +
		"    2. Opus\n\n" +
		"Enter to confirm · Esc to cancel\n"

	claudeQuestionScreen = "Do you want to run `ls`?\n\n" +
		"  ❯ 1. Yes\n" +
		"    2. No\n"

	claudeCardScreen = "✦ Heads up · Remember to run tests\n" +
		"  1: Learn more   2: Knew this already   0: Dismiss\n" +
		"────────────────────────────────────────────────────────\n" +
		"❯ \n" +
		"────────────────────────────────────────────────────────\n" +
		"  ⏵⏵ auto mode on\n"

	claudePaletteScreen = "  /compact   Compact conversation\n" +
		"  /clear     Clear conversation\n"
)

func TestConvoGatedTmuxParityClaude(t *testing.T) {
	sid := "11111111-1111-4111-8111-111111111111"
	h := startIsolatedTmuxAgent(t, "claude", "", nil, nil)

	// Normal send with paste->box update->Enter->box cleared transition.
	h.assertParity("claude_free_send", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudeMainPastedScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, sid, "11", nil, 0, "hello world", 0)

	// Send with read > 0 (captures non-blank tail lines).
	h.assertParity("claude_nogate_send_read", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudeMainPastedScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, "", h.session, h.paneID, h.agentPID, h.agentStart, sid, "11", nil, 4, "hello world", 0)

	// Waiting -> exit 9.
	h.assertParity("claude_free_waiting_9", func() {
		h.setClaudeSession(sid, "waiting", "permission prompt")
		h.setScreen(claudeQuestionScreen, "")
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, sid, "2", nil, 0, "hi", 9)

	// Owner refusals: subagent (13), list (14), no box (15).
	h.assertParity("claude_free_subagent_13", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeSubagentScreen, "")
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, sid, "2", nil, 0, "hi", 13)

	h.assertParity("claude_free_list_14", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeListScreen, "")
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, sid, "2", nil, 0, "hi", 14)

	h.assertParity("claude_free_nobox_15", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeNoBoxScreen, "")
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, sid, "2", nil, 0, "hi", 15)

	// Stop gate: main ok (0), dialog without ◯ main ok (0), subagent ◯ main -> 13.
	h.assertParity("claude_stop_main_0", func() {
		h.setClaudeSession(sid, "busy", "")
		h.setScreen(claudeMainIdleScreen, "")
	}, "stop", h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"Escape"}, 0, "", 0)

	h.assertParity("claude_stop_nobox_0", func() {
		h.setClaudeSession(sid, "busy", "")
		h.setScreen(claudeNoBoxScreen, "")
	}, "stop", h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"Escape"}, 0, "", 0)

	h.assertParity("claude_stop_subagent_13", func() {
		h.setClaudeSession(sid, "busy", "")
		h.setScreen(claudeSubagentScreen, "")
	}, "stop", h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"Escape"}, 0, "", 13)

	// Idle gate: idle -> 0, busy -> 12.
	h.assertParity("claude_idle_ok_0", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudeMainPastedScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, "idle", h.session, h.paneID, h.agentPID, h.agentStart, sid, "11", nil, 0, "hello world", 0)

	h.assertParity("claude_idle_busy_12", func() {
		h.setClaudeSession(sid, "busy", "")
		h.setScreen(claudeMainIdleScreen, "")
	}, "idle", h.session, h.paneID, h.agentPID, h.agentStart, sid, "2", nil, 0, "hi", 12)

	// Dialog & panel:<digest> gates.
	h.setClaudeSession(sid, "waiting", "dialog open")
	h.setScreen(claudeDialogScreen, "")
	pDig := panelDigest(h.capture(true))
	h.assertParity("claude_dialog_open_0", func() {
		h.setClaudeSession(sid, "waiting", "dialog open")
		h.setScreen(claudeDialogScreen, "")
	}, "dialog", h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"Escape"}, 0, "", 0)

	h.assertParity("claude_dialog_perm_9", func() {
		h.setClaudeSession(sid, "waiting", "permission prompt")
		h.setScreen(claudeQuestionScreen, "")
	}, "dialog", h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"Escape"}, 0, "", 9)

	h.assertParity("claude_panel_match_0", func() {
		h.setClaudeSession(sid, "waiting", "dialog open")
		h.setScreen(claudeDialogScreen, "")
	}, "panel:"+pDig, h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"Enter"}, 0, "", 0)

	h.assertParity("claude_panel_changed_10", func() {
		h.setClaudeSession(sid, "waiting", "dialog open")
		h.setScreen(claudeDialogScreen, "")
	}, "panel:"+strings.Repeat("0", 64), h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"Enter"}, 0, "", 10)

	// Look & look:<digest>.
	h.setScreen(claudeDialogScreen, "")
	lDig := lookDigest(h.capture(true))
	h.assertParity("claude_look_match_0", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeDialogScreen, "")
	}, "look:"+lDig, h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"Down"}, 0, "", 0)

	h.assertParity("claude_look_changed_10", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeDialogScreen, "")
	}, "look:"+strings.Repeat("f", 64), h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"Down"}, 0, "", 10)

	// Reply:<digest>.
	h.setScreen(claudeQuestionScreen, "")
	_, qDig, _ := screenOf(h.capture(false))
	h.assertParity("claude_reply_match_0", func() {
		h.setClaudeSession(sid, "waiting", "permission prompt")
		h.setScreen(claudeQuestionScreen, "")
	}, "reply:"+qDig, h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"1"}, 0, "", 0)

	h.assertParity("claude_reply_changed_10", func() {
		h.setClaudeSession(sid, "waiting", "permission prompt")
		h.setScreen(claudeQuestionScreen, "")
	}, "reply:"+strings.Repeat("a", 64), h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"1"}, 0, "", 10)

	h.assertParity("claude_reply_not_waiting_9", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeQuestionScreen, "")
	}, "reply:"+qDig, h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"1"}, 0, "", 9)

	// Reply fill (length ending "-"): pastes only, no Enter, reads screen.
	h.assertParity("claude_reply_fill_0", func() {
		h.setClaudeSession(sid, "waiting", "input needed")
		h.setScreen(claudeQuestionScreen, "")
	}, "reply:"+qDig, h.session, h.paneID, h.agentPID, h.agentStart, sid, "6-", nil, 3, "mynote", 0)

	// Card:<digest>.
	h.setScreen(claudeCardScreen, "")
	card := cardOf(string(h.capture(true)))
	if card == nil || card.digest == "" {
		t.Fatalf("failed to parse test card from tmux capture")
	}
	h.assertParity("claude_card_match_0", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeCardScreen, "")
	}, "card:"+card.digest, h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"1"}, 0, "", 0)

	h.assertParity("claude_card_changed_10", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeCardScreen, "")
	}, "card:"+strings.Repeat("b", 64), h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"1"}, 0, "", 10)

	// Box:<digest>.
	h.setScreen(claudeMainPastedScreen, "")
	bDig := boxDigest(string(h.capture(false)))
	h.assertParity("claude_box_match_0", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainPastedScreen, "")
	}, "box:"+bDig, h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"Enter"}, 0, "", 0)

	h.assertParity("claude_box_changed_10", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
	}, "box:"+bDig, h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"Enter"}, 0, "", 10)

	// Slash command palette dismissal before Enter.
	h.assertParity("claude_slash_palette_escape", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeMainSlashPastedScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, sid, "8", nil, 0, "/compact", 0)

	// Slash command palette dismissal taking 600ms after Escape (exceeds the old 300ms fixed sleep).
	h.assertParity("claude_slash_palette_escape_delayed_600ms", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeMainSlashPastedScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.delay_ms"), []byte("600"), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, sid, "8", nil, 0, "/compact", 0)

	// Screen switches to subagent after paste -> exit 16 (typed, Enter held back).
	h.assertParity("claude_owner_changed_after_paste_16", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudeSubagentScreen), 0o600)
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, sid, "5", nil, 0, "hello", 16)

	// Picture path (@) two-step [Image #1] transition -> retries Enter and succeeds (0).
	picBox := strings.Replace(claudeMainPastedScreen, "hello world", "[Image #1] see this", 1)
	h.assertParity("claude_haspic_twostep_0", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(picBox), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(strings.Replace(picBox, "[Image #1]", "[Image #2]", 1)), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter2.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, sid, "12@", nil, 0, "/tmp/a.png x", 0)

	// Keys with pause and empty keys read-only screen.
	h.assertParity("claude_keys_pause_0", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
	}, "enter", h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"BTab", "pause", "Enter"}, 0, "", 0)

	h.assertParity("claude_empty_keys_read_0", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
	}, "", h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{}, 3, "", 0)

	// Process identity checks: PID reuse (wrong start), wrong sid, wrong tmux session, bad lenSpec, unknown gate.
	h.assertParity("pid_reuse_start_mismatch_3", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart+1, sid, "2", nil, 0, "hi", 3)

	h.assertParity("sid_mismatch_3", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, "22222222-2222-4222-8222-222222222222", "2", nil, 0, "hi", 3)

	h.assertParity("tmux_session_mismatch_22", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
	}, "", "$999999", h.paneID, h.agentPID, h.agentStart, sid, "2", nil, 0, "hi", exitTmuxPaneMoved)

	h.assertParity("tmux_session_missing_id_22", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
	}, "", "other_sess", h.paneID, h.agentPID, h.agentStart, sid, "2", nil, 0, "hi", exitTmuxPaneMoved)

	h.assertParity("length_mismatch_4", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, sid, "99", nil, 0, "hi", 4)

	h.assertParity("unknown_gate_4", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
	}, "bogus", h.session, h.paneID, h.agentPID, h.agentStart, sid, "2", nil, 0, "hi", 4)

	// Bare panel & look gates (read-only digest output on stdout) + unstable screen (exit 11) + taken timeout (exit 18).
	h.assertParity("claude_panel_bare_0", func() {
		h.setClaudeSession(sid, "waiting", "dialog open")
		h.setScreen(claudeDialogScreen, "")
	}, "panel", h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{}, 0, "", 0)

	h.assertParity("claude_look_bare_0", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeDialogScreen, "")
	}, "look", h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{}, 0, "", 0)

	h.assertParity("claude_screen_unstable_10", func() {
		h.setClaudeSession(sid, "waiting", "permission prompt")
		h.setScreen(claudeQuestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "flicker"), []byte("1"), 0o600)
		t.Cleanup(func() { _ = os.Remove(filepath.Join(h.stateDir, "flicker")) })
		// (The fake redraws on its own tick: start only once the pane shows a
		// flicker frame, or a run on a loaded machine sees the old, matching
		// screen and exits 0.)
		for deadline := time.Now().Add(5 * time.Second); !bytes.Contains(h.capture(false), []byte("frame-")); {
			if time.Now().After(deadline) {
				t.Fatal("flicker frame never reached the pane")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}, "reply:"+qDig, h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{"1"}, 0, "", 10)
	_ = os.Remove(filepath.Join(h.stateDir, "flicker"))

	h.assertParity("claude_taken_timeout_18", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
		// Paste enters box, Enter leaves it stuck in box -> taken() times out -> exit 18.
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudeMainPastedScreen), 0o600)
	}, "free", h.session, h.paneID, h.agentPID, h.agentStart, sid, "11", nil, 0, "hello world", 18)

	// Per-pane lock contention -> exit 7.
	t.Run("pane_lock_contention_7", func(t *testing.T) {
		h.sender.SetLockTimeoutForTest(150 * time.Millisecond)
		t.Cleanup(func() { h.sender.SetLockTimeoutForTest(10 * time.Second) })
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")

		// Hold the pane lock via a concurrent read=1 call (sleeps 700ms).
		done := make(chan int, 1)
		go func() {
			rc, _ := h.runGo("", h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{}, 1, "")
			done <- rc
		}()
		time.Sleep(40 * time.Millisecond)
		rc2, _ := h.runGo("", h.session, h.paneID, h.agentPID, h.agentStart, sid, "keys", []string{}, 0, "")
		if rc2 != 7 {
			t.Fatalf("contended pane lock exit = %d, want 7", rc2)
		}
		if rc1 := <-done; rc1 != 0 {
			t.Fatalf("first lock holder exit = %d, want 0", rc1)
		}
	})
}

func TestConvoGatedTmuxParityCodexOpenCodeAgy(t *testing.T) {
	// 1. Codex: cfree, creply, cscreen, preply, parts (+), queue (~).
	codexSID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	codexHomeDir := t.TempDir()
	rolloutDir := filepath.Join(codexHomeDir, "sessions", "2026", "11", "27")
	if err := os.MkdirAll(rolloutDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutFile := filepath.Join(rolloutDir, "rollout-2026-11-27T10-00-00-"+codexSID+".jsonl")
	if err := os.WriteFile(rolloutFile, []byte(`{"type":"session_meta","payload":{"id":"`+codexSID+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cx := startIsolatedTmuxAgent(t, "codex", "", []string{"CODEX_HOME=" + codexHomeDir}, []string{rolloutFile})

	cx.assertParity("codex_cfree_normal_0", func() {
		cx.setScreen("› \n", "codex | proj")
	}, "cfree", cx.session, cx.paneID, cx.agentPID, cx.agentStart, codexSID, "5", nil, 0, "hello", 0)

	cx.assertParity("codex_cfree_waiting_9", func() {
		cx.setScreen("Approve?\n1. Yes\n", "[ ! ] Action Required | proj")
	}, "cfree", cx.session, cx.paneID, cx.agentPID, cx.agentStart, codexSID, "5", nil, 0, "hello", 9)

	cx.assertParity("codex_parts_paste_0", func() {
		cx.setScreen("› \n", "codex | proj")
	}, "cfree", cx.session, cx.paneID, cx.agentPID, cx.agentStart, codexSID, "3+4+3", nil, 0, "aaabbbbccc", 0)

	cx.assertParity("codex_parts_bad_4", func() {
		cx.setScreen("› \n", "codex | proj")
	}, "cfree", cx.session, cx.paneID, cx.agentPID, cx.agentStart, codexSID, "0+3", nil, 0, "abc", 4)

	cx.assertParity("codex_queue_tab_0", func() {
		cx.setScreen("› \n", "codex | proj")
	}, "cfree", cx.session, cx.paneID, cx.agentPID, cx.agentStart, codexSID, "5~", nil, 0, "later", 0)

	cx.assertParity("codex_parts_queue_tab_0", func() {
		cx.setScreen("› \n", "codex | proj")
	}, "cfree", cx.session, cx.paneID, cx.agentPID, cx.agentStart, codexSID, "2+3~", nil, 0, "ab123", 0)

	cxAsk := "Approve tool?\n› 1. Yes\n  2. No\nPress enter to confirm or esc to cancel\n"
	cx.setScreen(cxAsk, "[ . ] Action Required | proj")
	_, cxDig, _ := screenOf(cx.capture(false))
	cx.assertParity("codex_creply_match_0", func() {
		cx.setScreen(cxAsk, "[ . ] Action Required | proj")
	}, "creply:"+cxDig, cx.session, cx.paneID, cx.agentPID, cx.agentStart, codexSID, "keys", []string{"1"}, 0, "", 0)

	cx.assertParity("codex_creply_not_waiting_9", func() {
		cx.setScreen(cxAsk, "codex | proj")
	}, "creply:"+cxDig, cx.session, cx.paneID, cx.agentPID, cx.agentStart, codexSID, "keys", []string{"1"}, 0, "", 9)

	cx.assertParity("codex_preply_match_0", func() {
		cx.setScreen(cxAsk, "codex | proj")
	}, "preply:"+cxDig, cx.session, cx.paneID, cx.agentPID, cx.agentStart, codexSID, "keys", []string{"1"}, 0, "", 0)

	cx.assertParity("codex_cscreen_match_0", func() {
		cx.setScreen(cxAsk, "codex | proj")
	}, "cscreen:"+cxDig, cx.session, cx.paneID, cx.agentPID, cx.agentStart, codexSID, "keys", []string{"Escape"}, 0, "", 0)

	cx.assertParity("codex_cscreen_changed_10", func() {
		cx.setScreen(cxAsk, "codex | proj")
	}, "cscreen:"+strings.Repeat("1", 64), cx.session, cx.paneID, cx.agentPID, cx.agentStart, codexSID, "keys", []string{"Escape"}, 0, "", 10)

	// 2. OpenCode: ofree:<digest> (match -> 0, draft -> 17, missing box -> 9).
	oc := startIsolatedTmuxAgent(t, "opencode", "", nil, nil)
	ocEmpty := "  ┃ Ask anything...\n  ┃ Build  GPT-5\n  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀\n"
	ocDraft := "  ┃ draft words\n  ┃ Build  GPT-5\n  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀\n"
	oc.setScreen(ocEmpty, "")
	ocDig, ok := ocBoxDigest(oc.capture(false))
	if !ok {
		t.Fatal("failed to compute ocBoxDigest")
	}
	oc.assertParity("opencode_ofree_match_0", func() {
		oc.setScreen(ocEmpty, "")
	}, "ofree:"+ocDig, oc.session, oc.paneID, oc.agentPID, oc.agentStart, "00000000-0000-0000-0000-000000000000", "4", nil, 0, "ping", 0)

	oc.assertParity("opencode_ofree_draft_17", func() {
		oc.setScreen(ocDraft, "")
	}, "ofree:"+ocDig, oc.session, oc.paneID, oc.agentPID, oc.agentStart, "00000000-0000-0000-0000-000000000000", "4", nil, 0, "ping", 17)

	oc.assertParity("opencode_ofree_waiting_9", func() {
		oc.setScreen("Permission required?\n", "")
	}, "ofree:"+ocDig, oc.session, oc.paneID, oc.agentPID, oc.agentStart, "00000000-0000-0000-0000-000000000000", "4", nil, 0, "ping", 9)

	// 3. Antigravity CLI (agy): afree:<digest>, immediate (!), amode, areply:<digest>.
	agySID := "33333333-3333-4333-8333-333333333333"
	agyBase := t.TempDir()
	presDir := filepath.Join(agyBase, "presence")
	if err := os.MkdirAll(presDir, 0o755); err != nil {
		t.Fatal(err)
	}
	presLock := filepath.Join(presDir, agySID+".lock")
	if err := os.WriteFile(presLock, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	ag := startIsolatedTmuxAgent(t, "agy", "", nil, []string{presLock})
	agyRule := strings.Repeat("─", 100)
	agyEmpty := agyRule + "\n> Ask anything...\n" + agyRule + "\n  auto · Gemini\n"
	agyDraft := agyRule + "\n> unsent text\n" + agyRule + "\n  auto · Gemini\n"
	agyAsk := "Allow command?\n› 1. Allow\n  2. Deny\nEsc to cancel\n"

	ag.setScreen(agyEmpty, "")
	agyDig, ok := agyBoxDigestWithCols(ag.capture(false), 100)
	if !ok {
		t.Fatal("failed to compute agyBoxDigest")
	}
	ag.assertParity("agy_afree_immediate_0", func() {
		ag.setScreen(agyEmpty, "")
		_ = writeAtomicTestFile(filepath.Join(ag.stateDir, "on_paste.screen"), []byte(strings.Replace(agyEmpty, "> Ask anything...", "> now", 1)))
	}, "afree:"+agyDig, ag.session, ag.paneID, ag.agentPID, ag.agentStart, agySID, "3!", nil, 0, "now", 0)

	// DingTalk live bug: ActiveItemsModel with "12m11s" between Rule 2 and Rule 3 must match empty box digest and succeed!
	agyActiveItems := agyRule + "\n> Ask anything...\n" + agyRule + "\n  ● Agent(research: Diff Reviewer) · Gemini 4 Carbon  Running command · 12m11s\n" + agyRule + "\n  auto · Gemini 4 Neon · xhigh\n"
	ag.assertParity("agy_afree_active_items_0", func() {
		ag.setScreen(agyActiveItems, "")
		_ = writeAtomicTestFile(filepath.Join(ag.stateDir, "on_paste.screen"), []byte(strings.Replace(agyActiveItems, "> Ask anything...", "> ok", 1)))
	}, "afree:"+agyDig, ag.session, ag.paneID, ag.agentPID, ag.agentStart, agySID, "2", nil, 0, "ok", 0)

	// History separators (60 cols in 100-col pane) without active PromptModel must refuse (exit 9).
	agyHistoryOnly := strings.Repeat("─", 60) + "\n> old prompt\n" + strings.Repeat("─", 60) + "\n  auto · Gemini\n"
	ag.assertParity("agy_afree_history_only_9", func() {
		ag.setScreen(agyHistoryOnly, "")
	}, "afree:"+agyDig, ag.session, ag.paneID, ag.agentPID, ag.agentStart, agySID, "2", nil, 0, "ok", 9)

	ag.assertParity("agy_afree_draft_17", func() {
		ag.setScreen(agyDraft, "")
	}, "afree:"+agyDig, ag.session, ag.paneID, ag.agentPID, ag.agentStart, agySID, "3", nil, 0, "now", 17)

	ag.assertParity("agy_amode_digest_present_0", func() {
		ag.setScreen(agyEmpty, "")
	}, "amode:"+agyDig, ag.session, ag.paneID, ag.agentPID, ag.agentStart, agySID, "keys", []string{"BTab"}, 0, "", 0)

	ag.assertParity("agy_amode_digest_absent_9", func() {
		ag.setScreen(agyAsk, "")
	}, "amode:"+agyDig, ag.session, ag.paneID, ag.agentPID, ag.agentStart, agySID, "keys", []string{"BTab"}, 0, "", 9)

	ag.assertParity("agy_amode_bare_retired_4", func() {
		ag.setScreen(agyEmpty, "")
	}, "amode", ag.session, ag.paneID, ag.agentPID, ag.agentStart, agySID, "keys", []string{"BTab"}, 0, "", 4)

	ag.setScreen(agyAsk, "")
	_, agAskDig, _ := screenOf(ag.capture(false))
	ag.assertParity("agy_areply_disabled_28", func() {
		ag.setScreen(agyAsk, "")
	}, "areply:"+agAskDig, ag.session, ag.paneID, ag.agentPID, ag.agentStart, agySID, "keys", []string{"1"}, 0, "", 28)

	ag.assertParity("agy_areply_box_present_disabled_28", func() {
		ag.setScreen(agyEmpty, "")
	}, "areply:"+agAskDig, ag.session, ag.paneID, ag.agentPID, ag.agentStart, agySID, "keys", []string{"1"}, 0, "", 28)
}

type recordedHerdrRPC struct {
	Method string
	Params map[string]any
}

// corraldOwnExits lists the cases where corrald says more than the shell script, which hosts
// without it keep using: a lookup that failed is "could not be checked" (24), not an unread
// title; and once Enter has gone out a refusal is "possibly submitted" (27).
var corraldOwnExits = map[string]int{
	"herdr_codex_title_unread_11":                      24,
	"taken_retry_palette_reopened_no_second_escape_16": 27,
}

// TestConvoGatedHerdrParity runs both the original convoGated shell script
// (through a thin CLI-to-JSON-RPC shim talking to a fake herdr Unix socket
// server) and Go agent.PaneSender (talking directly to the same Unix socket)
// and verifies identical exit codes, stdout bytes, and recorded RPC sequences.
func TestConvoGatedHerdrParity(t *testing.T) {
	for _, p := range []string{"sh", "python3", "awk", "sha256sum"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("missing " + p)
		}
	}

	home := t.TempDir()
	sockDir, err := os.MkdirTemp("", "corral-hdp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "h.sock")

	var mu sync.Mutex
	var recorded []recordedHerdrRPC
	screen := ""
	nextAfterPaste := ""
	nextAfterEnter := ""
	title := ""
	rejectAltM := false
	failPaneGet := false

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	selfPID := os.Getpid()
	selfUID := uint32(os.Geteuid())
	isTestPeer := func(conn net.Conn) bool {
		uc, ok := conn.(*net.UnixConn)
		if !ok {
			return false
		}
		_, peerPID, err := daemon.CheckPeerCred(uc, selfUID)
		if err != nil || peerPID <= 0 {
			return false
		}
		cur := peerPID
		for i := 0; i < 16; i++ {
			if cur == selfPID {
				return true
			}
			if cur <= 1 {
				return false
			}
			b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", cur))
			if err != nil {
				return false
			}
			idx := bytes.LastIndexByte(b, ')')
			if idx < 0 || idx+2 >= len(b) {
				return false
			}
			fields := strings.Fields(string(b[idx+2:]))
			if len(fields) < 2 {
				return false
			}
			ppid, err := strconv.Atoi(fields[1])
			if err != nil || ppid == cur {
				return false
			}
			cur = ppid
		}
		return false
	}

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				// Ignore connections from external host processes (for example a live
				// corrald daemon whose /proc scan discovered our test HERDR_SOCKET_PATH
				// and dialed in with session.snapshot / events.subscribe).
				if !isTestPeer(conn) {
					return
				}
				sc := bufio.NewScanner(conn)
				if !sc.Scan() {
					return
				}
				var req struct {
					ID     string         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal(sc.Bytes(), &req) != nil {
					return
				}
				mu.Lock()
				recorded = append(recorded, recordedHerdrRPC{Method: req.Method, Params: req.Params})
				var resp map[string]any
				switch req.Method {
				case "pane.read":
					resp = map[string]any{"id": req.ID, "result": map[string]any{"read": map[string]any{"text": screen}}}
				case "pane.process_info":
					resp = map[string]any{"id": req.ID, "error": map[string]any{"code": "unknown_method", "message": "not supported"}}
				case "pane.get":
					if failPaneGet {
						resp = map[string]any{"id": req.ID, "error": map[string]any{"code": "not_found", "message": "pane unavailable"}}
					} else {
						resp = map[string]any{"id": req.ID, "result": map[string]any{"pane": map[string]any{"pane_id": req.Params["pane_id"], "terminal_title": title}}}
					}
				case "pane.send_text":
					if nextAfterPaste != "" {
						screen = nextAfterPaste
						nextAfterPaste = ""
					}
					resp = map[string]any{"id": req.ID, "result": map[string]any{"ok": true}}
				case "pane.send_keys":
					keys, _ := req.Params["keys"].([]any)
					if rejectAltM && len(keys) == 1 && keys[0] == "alt+m" {
						resp = map[string]any{"id": req.ID, "error": map[string]any{"code": "invalid_key", "message": "alt+m unsupported"}}
					} else {
						if len(keys) == 1 && keys[0] == "enter" && nextAfterEnter != "" {
							screen = nextAfterEnter
							nextAfterEnter = ""
						}
						resp = map[string]any{"id": req.ID, "result": map[string]any{"ok": true}}
					}
				default:
					resp = map[string]any{"id": req.ID, "result": map[string]any{"ok": true}}
				}
				mu.Unlock()
				b, _ := json.Marshal(resp)
				_, _ = conn.Write(append(b, '\n'))
			}(c)
		}
	}()

	// Write a tiny python3 `herdr` CLI shim in $HOME/.local/bin so it precedes
	// /opt/homebrew/bin and /usr/local/bin in convoGated's PATH (avoiding any
	// real herdr installed on the host) and translates `herdr pane ...` into
	// the exact same Unix socket JSON-RPC messages.
	shimDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	herdrShim := `#!/usr/bin/env python3
import json, os, socket, sys
sock = os.environ["HERDR_SOCKET_PATH"]
args = sys.argv[1:]
assert args[0] == "pane"
sub = args[1]
pane = args[2]
if sub == "read":
    params = {"pane_id": pane, "source": "visible"}
    fmt_ansi = False
    i = 3
    while i < len(args):
        if args[i] == "--source":
            params["source"] = args[i+1]; i += 2
        elif args[i] == "--lines":
            params["lines"] = int(args[i+1]); i += 2
        elif args[i] == "--format" and args[i+1] == "ansi":
            params["format"] = "ansi"; fmt_ansi = True; i += 2
        else:
            i += 1
    if not fmt_ansi:
        params["strip_ansi"] = True
    req = {"id": "1", "method": "pane.read", "params": params}
elif sub == "get":
    req = {"id": "1", "method": "pane.get", "params": {"pane_id": pane}}
elif sub == "send-text":
    req = {"id": "1", "method": "pane.send_text", "params": {"pane_id": pane, "text": args[3]}}
elif sub == "send-keys":
    req = {"id": "1", "method": "pane.send_keys", "params": {"pane_id": pane, "keys": args[3:]}}
else:
    sys.exit(2)
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.connect(sock)
s.sendall((json.dumps(req) + "\n").encode())
data = b""
while b"\n" not in data:
    chunk = s.recv(65536)
    if not chunk: break
    data += chunk
s.close()
resp = json.loads(data.decode())
if resp.get("error"):
    sys.stderr.write(json.dumps(resp["error"]) + "\n")
    sys.exit(1)
if sub == "read":
    sys.stdout.write(resp["result"]["read"]["text"])
elif sub == "get":
    sys.stdout.write(json.dumps(resp))
`
	if err := os.WriteFile(filepath.Join(shimDir, "herdr"), []byte(herdrShim), 0o755); err != nil {
		t.Fatal(err)
	}

	// Start a foreground pseudo-terminal child with HERDR_PANE_ID & HERDR_SOCKET_PATH.
	paneID := "w1:p1"
	sid := "44444444-4444-4444-8444-444444444444"
	helper := exec.Command("python3", "-c", fmt.Sprintf(`import pty, os, time
pid, fd = pty.fork()
if pid == 0:
    os.environ["HERDR_PANE_ID"] = %q
    os.environ["HERDR_SOCKET_PATH"] = %q
    os.execvp("sleep", ["sleep", "60"])
print(pid, flush=True)
time.sleep(60)`, paneID, sockPath))
	outPipe, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = helper.Process.Kill()
		_, _ = helper.Process.Wait()
	})
	var pid int64
	if _, err := fmt.Fscan(outPipe, &pid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		killAndWaitPIDs([]int{int(pid)}, 2*time.Second)
	})
	time.Sleep(100 * time.Millisecond)
	startStr := waitForProcStart(t, int(pid))
	start, err := strconv.ParseInt(startStr, 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(home, ".claude", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	sessFile := filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", pid))
	setSess := func(status, wf string) {
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":"%d","status":%q,"waitingFor":%q}`, pid, sid, start, status, wf)
		if err := os.WriteFile(sessFile, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	uid := uint32(os.Geteuid())
	val := agent.NewPathValidator(home, uid, "/proc")
	loc, err := agent.NewLocator(agent.LocatorOptions{
		Home: home,
		UID:  &uid,
		OnHerdrSockets: func(scope string, sockets []string) {
			val.UpdateHerdrSockets(scope, sockets)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Discover herdr socket via real Locate so HerdrExecutor accepts sockPath!
	setSess("idle", "")
	_ = loc.Locate(context.Background(), proto.AgentLocateParams{Mode: "herdr"})
	if !val.HasHerdrSocket(sockPath) {
		t.Fatalf("Locator did not discover herdr socket %q", sockPath)
	}

	herdrExec := agent.NewHerdrExecutorForTest(uid, "/proc", val)
	sender := agent.NewPaneSender(loc, val, agent.NewTmuxExecutor(home), herdrExec)
	missingSys := filepath.Join(home, "no-sys-run")
	stateRun := filepath.Join(home, ".local", "state", "corral", "run")
	if err := os.MkdirAll(stateRun, 0o700); err != nil {
		t.Fatal(err)
	}
	sender.SetLockDirsForTest(missingSys, stateRun)
	origSysRunBase := convoSystemRunBase
	convoSystemRunBase = missingSys
	t.Cleanup(func() { convoSystemRunBase = origSysRunBase })

	runPair := func(name string, setup func(), gate, lenSpec string, keys []string, read int, text string, wantExit int) {
		t.Run(name, func(t *testing.T) {
			// 1. Shell script run.
			setup()
			mu.Lock()
			recorded = nil
			mu.Unlock()
			cmdStr := convoGated(gate, "herdr", "", paneID, sockPath, pid, start, sid, lenSpec, keys, read)
			c := exec.Command("sh", "-c", cmdStr)
			c.Env = append(os.Environ(), "HOME="+home, "PATH="+shimDir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+home)
			if lenSpec != "keys" {
				c.Stdin = strings.NewReader(text)
			}
			shOut, shErr := c.Output()
			shExit := 0
			if shErr != nil {
				var ee *exec.ExitError
				if errors.As(shErr, &ee) {
					shExit = ee.ExitCode()
				} else {
					t.Fatalf("shell err: %v", shErr)
				}
			}
			mu.Lock()
			shReqs := append([]recordedHerdrRPC(nil), recorded...)
			mu.Unlock()

			// 2. Go PaneSender run.
			setup()
			mu.Lock()
			recorded = nil
			mu.Unlock()
			p := proto.PaneSendParams{
				OpID:    proto.NewOpID(time.Now()),
				Mode:    "herdr",
				Pane:    paneID,
				Socket:  sockPath,
				PID:     pid,
				Start:   start,
				SID:     sid,
				LenSpec: lenSpec,
				Keys:    keys,
				Read:    read,
				Gate:    gate,
			}
			if lenSpec != "keys" {
				p.Text = []byte(text)
			}
			goRes := sender.Send(context.Background(), p)
			mu.Lock()
			goReqs := append([]recordedHerdrRPC(nil), recorded...)
			mu.Unlock()

			wantGo := wantExit
			if v, ok := corraldOwnExits[name]; ok {
				wantGo = v
			}
			if shExit != wantExit || goRes.Exit != wantGo {
				t.Fatalf("exit mismatch: sh=%d go=%d want sh=%d go=%d", shExit, goRes.Exit, wantExit, wantGo)
			}
			if !bytes.Equal(shOut, goRes.Out) {
				t.Fatalf("stdout mismatch: sh=%q go=%q", shOut, goRes.Out)
			}
			if !reflect.DeepEqual(shReqs, goReqs) {
				t.Fatalf("herdr RPC sequence mismatch:\nshell: %+v\ngo:    %+v", shReqs, goReqs)
			}
		})
	}

	runPair("herdr_send_free", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleScreen
		nextAfterPaste = claudeMainPastedScreen
		nextAfterEnter = claudeMainIdleScreen
		rejectAltM = false
		mu.Unlock()
	}, "free", "11", nil, 0, "hello world", 0)

	runPair("herdr_keys_shifttab_and_pause", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleScreen
		mu.Unlock()
	}, "free", "keys", []string{"shift+tab", "pause", "enter"}, 3, "", 0)

	runPair("herdr_parts_and_queue", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleScreen
		mu.Unlock()
	}, "", "2+3~", nil, 0, "ab123", 0)

	runPair("herdr_immediate_altm_fallback", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleScreen
		nextAfterPaste = ""
		nextAfterEnter = ""
		rejectAltM = true
		mu.Unlock()
	}, "", "3!", nil, 0, "now", 0)

	_, qDig, _ := screenOf([]byte(claudeQuestionScreen))
	runPair("herdr_reply_match", func() {
		setSess("waiting", "permission prompt")
		mu.Lock()
		screen = claudeQuestionScreen
		mu.Unlock()
	}, "reply:"+qDig, "keys", []string{"1"}, 0, "", 0)

	cDig := cardOf(claudeCardScreen).digest
	runPair("herdr_card_match", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeCardScreen
		mu.Unlock()
	}, "card:"+cDig, "keys", []string{"1"}, 0, "", 0)

	runPair("herdr_codex_cfree_waiting_9", func() {
		setSess("idle", "")
		mu.Lock()
		title = "[ ! ] Action Required | perm"
		mu.Unlock()
	}, "cfree", "2", nil, 0, "hi", 9)

	runPair("herdr_codex_cfree_normal_0", func() {
		setSess("idle", "")
		mu.Lock()
		title = "codex | proj"
		failPaneGet = false
		mu.Unlock()
	}, "cfree", "2", nil, 0, "hi", 0)

	runPair("herdr_codex_title_unread_11", func() {
		setSess("idle", "")
		mu.Lock()
		failPaneGet = true
		mu.Unlock()
	}, "cfree", "2", nil, 0, "hi", 11)
}

// TestConvoGatedHerdrParityAgyPhase1 verifies exact exit code and herdr RPC
// parity between convoGated (shell) and corrald PaneSender (Go) for Antigravity
// CLI Phase 1 behaviors: empty "!" / ":" auto-recovery, post-paste "!" Bash
// mode refusal (exit 27), and two-stage agy_clear_draft (default Stage 1, Vim
// Stage 2 ggdG, and stuck draft exit 11).
func TestConvoGatedHerdrParityAgyPhase1(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only parity test")
	}
	for _, bin := range []string{"sh", "python3", "awk", "sha256sum"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("missing " + bin)
		}
	}
	home := t.TempDir()
	uid := uint32(os.Getuid())
	paneID := "w1:p9"
	agySID := "44444444-4444-4444-8444-444444444444"
	presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(presDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(presDir, agySID+".lock")
	if err := os.WriteFile(lockPath, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("", "chp-agy-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "h.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var (
		mu           sync.Mutex
		screen       string
		nextScr      string
		simMode      string
		postPasteSeq []string
		recorded     []recordedHerdrRPC
	)
	myPID := os.Getpid()
	isTestPeer := func(conn net.Conn) bool {
		uc, ok := conn.(*net.UnixConn)
		if !ok {
			return false
		}
		raw, err := uc.SyscallConn()
		if err != nil {
			return false
		}
		var peerPID int
		_ = raw.Control(func(fd uintptr) {
			if cred, cerr := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED); cerr == nil {
				peerPID = int(cred.Pid)
			}
		})
		cur := peerPID
		for depth := 0; depth < 16 && cur > 1; depth++ {
			if cur == myPID {
				return true
			}
			b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", cur))
			if err != nil {
				return false
			}
			idx := bytes.LastIndexByte(b, ')')
			if idx < 0 || idx+2 >= len(b) {
				return false
			}
			fields := strings.Fields(string(b[idx+2:]))
			if len(fields) < 2 {
				return false
			}
			ppid, err := strconv.Atoi(fields[1])
			if err != nil || ppid == cur {
				return false
			}
			cur = ppid
		}
		return false
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				if !isTestPeer(conn) {
					return
				}
				sc := bufio.NewScanner(conn)
				if !sc.Scan() {
					return
				}
				var req struct {
					ID     string         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal(sc.Bytes(), &req) != nil {
					return
				}
				mu.Lock()
				recorded = append(recorded, recordedHerdrRPC{Method: req.Method, Params: req.Params})
				var resp map[string]any
				switch req.Method {
				case "pane.read":
					readScr := screen
					if simMode == "post_paste_seq" && len(postPasteSeq) > 0 {
						readScr = postPasteSeq[0]
						if len(postPasteSeq) > 1 {
							postPasteSeq = postPasteSeq[1:]
						}
					}
					resp = map[string]any{"id": req.ID, "result": map[string]any{"read": map[string]any{"text": readScr}}}
				case "pane.layout":
					resp = map[string]any{"id": req.ID, "result": map[string]any{
						"type": "pane_layout",
						"layout": map[string]any{
							"panes": []map[string]any{
								{"pane_id": req.Params["pane_id"], "focused": true, "rect": map[string]any{"x": 0, "y": 0, "width": 48, "height": 24}},
							},
						},
					}}
				case "pane.process_info":
					resp = map[string]any{"id": req.ID, "error": map[string]any{"code": "unknown_method", "message": "not supported"}}
				case "pane.get":
					resp = map[string]any{"id": req.ID, "result": map[string]any{"pane": map[string]any{"pane_id": req.Params["pane_id"], "cols": 48}}}
				case "pane.send_text":
					txt, _ := req.Params["text"].(string)
					if simMode == "default_clear" && strings.Contains(txt, "\x15\x7f") && nextScr != "" {
						screen = nextScr
						nextScr = ""
					} else if simMode == "folded_clear" && strings.Contains(txt, "\x15\x7f") {
						// Clear only after accumulating >= 35 pairs of Ctrl+U+BSpace.
						pairs := 0
						for _, r := range recorded {
							if r.Method == "pane.send_text" {
								if s, _ := r.Params["text"].(string); s != "" {
									pairs += strings.Count(s, "\x15\x7f")
								}
							}
						}
						if pairs >= 35 && nextScr != "" {
							screen = nextScr
							nextScr = ""
						}
					} else if simMode == "insert_shrink" && strings.Contains(txt, "\x15\x7f") {
						// Pass 1 shrinks draft (proving Insert mode); Pass 2 clears completely.
						if strings.Contains(screen, "line two") {
							screen = strings.Replace(screen, "\n  line two", "", 1)
						} else if nextScr != "" {
							screen = nextScr
							nextScr = ""
						}
					} else if simMode == "colon_bspace_clear" && strings.Contains(txt, "\x15\x7f") && nextScr != "" {
						screen = nextScr
						nextScr = ""
					} else if simMode == "vim_clear" && txt == "ggdG" && nextScr != "" {
						screen = nextScr
						nextScr = ""
					} else if simMode == "bang_flip" && strings.HasPrefix(txt, "\x1b[200~") && nextScr != "" {
						screen = nextScr
						nextScr = ""
					} else if simMode == "post_paste_seq_arm" && strings.HasPrefix(txt, "\x1b[200~") {
						simMode = "post_paste_seq"
					} else if simMode == "recover_survey" && (txt == "0" || txt == "1" || txt == "2" || txt == "3") && nextScr != "" {
						screen = nextScr
						nextScr = ""
					} else if (simMode == "recover_bang" || simMode == "recover_colon" || simMode == "recover_survey" || simMode == "paste_echo") && strings.HasPrefix(txt, "\x1b[200~") && strings.HasSuffix(txt, "\x1b[201~") {
						pastedTxt := strings.TrimSuffix(strings.TrimPrefix(txt, "\x1b[200~"), "\x1b[201~")
						screen = strings.Replace(screen, "\n> \n", "\n> "+pastedTxt+"\n", 1)
					}
					resp = map[string]any{"id": req.ID, "result": map[string]any{"ok": true}}
				case "pane.send_keys":
					keys, _ := req.Params["keys"].([]any)
					if simMode == "recover_bang" && len(keys) == 1 && keys[0] == "backspace" && nextScr != "" {
						screen = nextScr
						nextScr = ""
					} else if simMode == "recover_colon" && len(keys) == 1 && keys[0] == "esc" && nextScr != "" {
						screen = nextScr
						nextScr = ""
					} else if simMode == "trust_confirm" && len(keys) == 1 {
						if keys[0] == "up" {
							screen = strings.Replace(screen, "    Yes, I trust this folder\n  > No, exit", "  > Yes, I trust this folder\n    No, exit", 1)
						} else if (keys[0] == "enter" || keys[0] == "esc") && nextScr != "" {
							screen = nextScr
							nextScr = ""
						}
					}
					resp = map[string]any{"id": req.ID, "result": map[string]any{"ok": true}}
				default:
					resp = map[string]any{"id": req.ID, "result": map[string]any{"ok": true}}
				}
				mu.Unlock()
				b, _ := json.Marshal(resp)
				_, _ = conn.Write(append(b, '\n'))
			}(c)
		}
	}()

	shimDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	herdrShim := `#!/usr/bin/env python3
import json, os, socket, sys
sock = os.environ["HERDR_SOCKET_PATH"]
args = sys.argv[1:]
sub = args[1]
if sub == "layout":
    pane = args[3] if len(args) >= 4 and args[2] == "--pane" else args[2]
    req = {"id": "1", "method": "pane.layout", "params": {"pane_id": pane}}
elif sub == "process-info":
    pane = args[3] if len(args) >= 4 and args[2] == "--pane" else args[2]
    req = {"id": "1", "method": "pane.process_info", "params": {"pane_id": pane}}
elif sub == "read":
    pane = args[2]
    params = {"pane_id": pane, "source": "visible"}
    fmt_ansi = False
    i = 3
    while i < len(args):
        if args[i] == "--source":
            params["source"] = args[i+1]; i += 2
        elif args[i] == "--lines":
            params["lines"] = int(args[i+1]); i += 2
        elif args[i] == "--format" and args[i+1] == "ansi":
            params["format"] = "ansi"; fmt_ansi = True; i += 2
        else:
            i += 1
    if not fmt_ansi:
        params["strip_ansi"] = True
    req = {"id": "1", "method": "pane.read", "params": params}
elif sub == "get":
    pane = args[2]
    req = {"id": "1", "method": "pane.get", "params": {"pane_id": pane}}
elif sub == "send-text":
    pane = args[2]
    req = {"id": "1", "method": "pane.send_text", "params": {"pane_id": pane, "text": args[3]}}
elif sub == "send-keys":
    pane = args[2]
    req = {"id": "1", "method": "pane.send_keys", "params": {"pane_id": pane, "keys": args[3:]}}
else:
    sys.exit(2)
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.connect(sock)
s.sendall((json.dumps(req) + "\n").encode())
data = b""
while b"\n" not in data:
    chunk = s.recv(65536)
    if not chunk: break
    data += chunk
s.close()
resp = json.loads(data.decode())
if resp.get("error"):
    sys.stderr.write(json.dumps(resp["error"]) + "\n")
    sys.exit(1)
if sub == "read":
    sys.stdout.write(resp["result"]["read"]["text"])
elif sub in ("get", "layout", "process-info"):
    sys.stdout.write(json.dumps(resp))
`
	if err := os.WriteFile(filepath.Join(shimDir, "herdr"), []byte(herdrShim), 0o755); err != nil {
		t.Fatal(err)
	}

	child := exec.Command("python3", "-c", `
import ctypes, os, pty, signal, sys, time
m, s = pty.openpty()
pid = os.fork()
if pid == 0:
    os.setsid()
    import fcntl, termios
    fcntl.ioctl(s, termios.TIOCSCTTY, 0)
    os.dup2(s, 0); os.dup2(s, 1); os.dup2(s, 2)
    os.close(m); os.close(s)
    libc = ctypes.CDLL("libc.so.6")
    libc.prctl(15, b"agy\x00", 0, 0, 0)
    lock_fd = os.open(sys.argv[1], os.O_RDONLY)
    os.write(3, f"{os.getpid()}\n".encode())
    os.close(3)
    while True:
        time.sleep(10)
os.close(s)
signal.signal(signal.SIGTERM, lambda *_: (os.kill(pid, signal.SIGTERM), sys.exit(0)))
while True:
    time.sleep(10)
`, lockPath)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	child.ExtraFiles = []*os.File{pw}
	child.Env = append(os.Environ(), "HERDR_PANE_ID="+paneID, "HERDR_SOCKET_PATH="+sockPath, "HOME="+home)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	buf := make([]byte, 32)
	n, err := pr.Read(buf)
	pr.Close()
	if err != nil {
		t.Fatal(err)
	}
	pidInt, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pidInt, syscall.SIGKILL) })
	statBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pidInt))
	if err != nil {
		t.Skip("no /proc")
	}
	rest := strings.Fields(string(statBytes)[strings.LastIndex(string(statBytes), ") ")+2:])
	start, err := strconv.ParseInt(rest[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	pid := int64(pidInt)

	val := agent.NewPathValidator(home, uid, "/proc")
	loc, err := agent.NewLocator(agent.LocatorOptions{
		Home: home,
		UID:  &uid,
		OnHerdrSockets: func(scope string, sockets []string) {
			val.UpdateHerdrSockets(scope, sockets)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = loc.Locate(context.Background(), proto.AgentLocateParams{Mode: "herdr"})
	if !val.HasHerdrSocket(sockPath) {
		t.Fatalf("Locator did not discover herdr socket %q", sockPath)
	}
	herdrExec := agent.NewHerdrExecutorForTest(uid, "/proc", val)
	sender := agent.NewPaneSender(loc, val, agent.NewTmuxExecutor(home), herdrExec)
	missingSys := filepath.Join(home, "no-sys-run")
	stateRun := filepath.Join(home, ".local", "state", "corral", "run")
	if err := os.MkdirAll(stateRun, 0o700); err != nil {
		t.Fatal(err)
	}
	sender.SetLockDirsForTest(missingSys, stateRun)
	origSysRunBase := convoSystemRunBase
	convoSystemRunBase = missingSys
	t.Cleanup(func() { convoSystemRunBase = origSysRunBase })

	runPair := func(name string, setup func(), gate, lenSpec string, keys []string, text string, wantExit int) {
		t.Run(name, func(t *testing.T) {
			setup()
			mu.Lock()
			recorded = nil
			mu.Unlock()
			cmdStr := convoGated(gate, "herdr", "", paneID, sockPath, pid, start, agySID, lenSpec, keys, 0)
			c := exec.Command("sh", "-c", cmdStr)
			c.Env = append(os.Environ(), "HOME="+home, "PATH="+shimDir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+home)
			if lenSpec != "keys" {
				c.Stdin = strings.NewReader(text)
			}
			_, shErr := c.Output()
			shExit := 0
			if shErr != nil {
				var ee *exec.ExitError
				if errors.As(shErr, &ee) {
					shExit = ee.ExitCode()
				} else {
					t.Fatalf("shell err: %v", shErr)
				}
			}
			mu.Lock()
			shReqs := append([]recordedHerdrRPC(nil), recorded...)
			mu.Unlock()

			setup()
			mu.Lock()
			recorded = nil
			mu.Unlock()
			p := proto.PaneSendParams{
				OpID:    proto.NewOpID(time.Now()),
				Mode:    "herdr",
				Pane:    paneID,
				Socket:  sockPath,
				PID:     pid,
				Start:   start,
				SID:     agySID,
				LenSpec: lenSpec,
				Keys:    keys,
				Gate:    gate,
			}
			if lenSpec != "keys" {
				p.Text = []byte(text)
			}
			goRes := sender.Send(context.Background(), p)
			mu.Lock()
			goReqs := append([]recordedHerdrRPC(nil), recorded...)
			mu.Unlock()

			if shExit != wantExit || goRes.Exit != wantExit {
				t.Fatalf("exit mismatch: sh=%d go=%d want=%d", shExit, goRes.Exit, wantExit)
			}
			if !reflect.DeepEqual(shReqs, goReqs) {
				t.Fatalf("herdr RPC sequence mismatch:\nshell: %+v\ngo:    %+v", shReqs, goReqs)
			}
		})
	}

	r48 := strings.Repeat("─", 48)
	emptyScr := r48 + "\n> \n" + r48 + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	draftScr := r48 + "\n> line one\n  line two\n" + r48 + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	vimVisScr := r48 + "\n> line one\n  line two\n" + r48 + "\n-- VISUAL --   auto · Gemini 4 Neon · high\n"
	emptyBangScr := r48 + "\n! \n" + r48 + "\nbash mode   auto · Gemini 4 Neon · high\n"
	emptyColonScr := r48 + "\n: \n" + r48 + "\nreverse-i-search   auto · Gemini 4 Neon · high\n"
	flippedBangScr := r48 + "\n! important\n" + r48 + "\nbash mode   auto · Gemini 4 Neon · high\n"

	dEmpty, _ := agyBoxDigestWithCols([]byte(emptyScr), 48)
	dDraft, _ := agyBoxDigestWithCols([]byte(draftScr), 48)
	dVim, _ := agyBoxDigestWithCols([]byte(vimVisScr), 48)
	dBang, _ := agyBoxDigestWithCols([]byte(emptyBangScr), 48)
	dColon, _ := agyBoxDigestWithCols([]byte(emptyColonScr), 48)
	dFlippedBang, _ := agyBoxDigestWithCols([]byte(flippedBangScr), 48)

	runPair("agy_clear_default_stage1_0", func() {
		mu.Lock()
		screen, nextScr, simMode = draftScr, emptyScr, "default_clear"
		mu.Unlock()
	}, "abox:"+dDraft, "keys", []string{"agy_clear_draft"}, "", 0)

	runPair("agy_clear_vim_visual_stage2_0", func() {
		mu.Lock()
		screen, nextScr, simMode = vimVisScr, emptyScr, "vim_clear"
		mu.Unlock()
	}, "abox:"+dVim, "keys", []string{"agy_clear_draft"}, "", 0)

	runPair("agy_clear_stuck_refuse_11", func() {
		mu.Lock()
		screen, nextScr, simMode = draftScr, "", "stuck"
		mu.Unlock()
	}, "abox:"+dDraft, "keys", []string{"agy_clear_draft"}, "", 11)

	runPair("agy_recover_empty_bang_0", func() {
		mu.Lock()
		screen, nextScr, simMode = emptyBangScr, emptyScr, "recover_bang"
		mu.Unlock()
	}, "afree:"+dBang, "5", nil, "hello", 0)

	runPair("agy_recover_empty_colon_0", func() {
		mu.Lock()
		screen, nextScr, simMode = emptyColonScr, emptyScr, "recover_colon"
		mu.Unlock()
	}, "afree:"+dColon, "5", nil, "hello", 0)

	runPair("agy_post_paste_bang_guard_27", func() {
		mu.Lock()
		screen, nextScr, simMode = emptyScr, flippedBangScr, "bang_flip"
		mu.Unlock()
	}, "afree:"+dEmpty, "10", nil, "!important", exitCheckFailedTyped)

	// P1-1: 35-line Insert-mode draft showing "↑ 25 more lines" + 10 visible lines:
	// Stage 1 sends >= 37 batched Ctrl+U+BSpace pairs and clears without ever sending "ggdG".
	foldedLines := []string{r48, "  ↑ 25 more lines", "> line 26"}
	for i := 27; i <= 35; i++ {
		foldedLines = append(foldedLines, fmt.Sprintf("  line %d", i))
	}
	foldedLines = append(foldedLines, r48, "? for shortcuts   auto · Gemini 4 Neon · high")
	foldedScr := strings.Join(foldedLines, "\n") + "\n"
	dFolded, okFolded := agyBoxDigestWithCols([]byte(foldedScr), 48)
	if !okFolded {
		t.Fatal("dFolded failed")
	}
	runPair("agy_clear_folded_35_lines_stage1_0", func() {
		mu.Lock()
		screen, nextScr, simMode = foldedScr, emptyScr, "folded_clear"
		mu.Unlock()
	}, "abox:"+dFolded, "keys", []string{"agy_clear_draft"}, "", 0)
	mu.Lock()
	for _, r := range recorded {
		if r.Method == "pane.send_text" {
			if s, _ := r.Params["text"].(string); strings.Contains(s, "ggdG") {
				mu.Unlock()
				t.Fatalf("folded_clear must never send ggdG, got %+v", recorded)
			}
		}
	}
	mu.Unlock()

	// P0-8: Insert-mode partial shrink (Stage 1 leaves residual text without Vim
	// footer marker): MUST stop immediately after Stage 1 with exit 11 and NEVER
	// send a second deletion pass or literal "ggdG" into Insert mode.
	runPair("agy_clear_insert_shrink_refuse_11", func() {
		mu.Lock()
		screen, nextScr, simMode = draftScr, emptyScr, "insert_shrink"
		mu.Unlock()
	}, "abox:"+dDraft, "keys", []string{"agy_clear_draft"}, "", 11)
	mu.Lock()
	for _, r := range recorded {
		if r.Method == "pane.send_text" {
			if s, _ := r.Params["text"].(string); strings.Contains(s, "ggdG") {
				mu.Unlock()
				t.Fatalf("insert_shrink must never send ggdG, got %+v", recorded)
			}
		}
	}
	mu.Unlock()

	// P1-2: ":" search-mode draft cleared back to ">" during Stage-1 BSpace sends ZERO Escape keys.
	colonDraftScr := r48 + "\n: search query\n" + r48 + "\nreverse-i-search   auto · Gemini 4 Neon · high\n"
	dColonDraft, okColonDraft := agyBoxDigestWithCols([]byte(colonDraftScr), 48)
	if !okColonDraft {
		t.Fatal("dColonDraft failed")
	}
	runPair("agy_clear_colon_stage1_bspace_no_esc_0", func() {
		mu.Lock()
		screen, nextScr, simMode = colonDraftScr, emptyScr, "colon_bspace_clear"
		mu.Unlock()
	}, "abox:"+dColonDraft, "keys", []string{"agy_clear_draft"}, "", 0)
	mu.Lock()
	for _, r := range recorded {
		if r.Method == "pane.send_keys" {
			if ks, _ := r.Params["keys"].([]any); len(ks) > 0 && ks[0] == "esc" {
				mu.Unlock()
				t.Fatalf("colon_bspace_clear must send zero Escape keys, got %+v", recorded)
			}
		}
	}
	mu.Unlock()

	// P0-5: amode:<digest> refuses Enter (exit 11) when chevron is "!" (Bash mode),
	// while still allowing Shift+Tab mode cycling.
	runPair("agy_amode_enter_refused_on_bang_11", func() {
		mu.Lock()
		screen, nextScr, simMode = flippedBangScr, "", ""
		mu.Unlock()
	}, "amode:"+dFlippedBang, "keys", []string{"enter"}, "", 11)

	// R1 P1 counterexample: literal non-grey "> ↑ 2 more lines\n  tail" digest MUST
	// be rejected with exit 10 and 0 delete keys when screen transitions to SGR-90 grey inline fold.
	litArrowScr := r48 + "\n\x1b[94m>\x1b[39m ↑ 2 more lines\n  tail\n" + r48 + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	greyArrowScr := r48 + "\n\x1b[94m>\x1b[39m \x1b[90m↑ 2 more lines\x1b[39m\n  tail\n" + r48 + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	dLitArrow, okLitArrow := agyBoxDigestWithCols([]byte(litArrowScr), 48)
	if !okLitArrow {
		t.Fatal("dLitArrow failed")
	}
	runPair("agy_r1_p1_literal_digest_refused_on_grey_inline_fold_10", func() {
		mu.Lock()
		screen, nextScr, simMode = greyArrowScr, emptyScr, "default_clear"
		mu.Unlock()
	}, "abox:"+dLitArrow, "keys", []string{"agy_clear_draft"}, "", 10)
	mu.Lock()
	for _, r := range recorded {
		if r.Method == "pane.send_text" || r.Method == "pane.send_keys" {
			mu.Unlock()
			t.Fatalf("R1 P1 must send 0 delete keys on grey inline fold mismatch, got %+v", recorded)
		}
	}
	mu.Unlock()

	// R1 P2-1 counterexample: literal non-grey "> ↑ 2 more lines\n  tail" in Vim
	// NORMAL mode MUST allow stage-2 Esc + ggdG clear (exit 0) on BOTH SSH and corrald.
	vimLitArrowScr := r48 + "\n\x1b[94m>\x1b[39m ↑ 2 more lines\n  tail\n" + r48 + "\n-- NORMAL --   auto · Gemini 4 Neon · high\n"
	dVimLitArrow, okVimLitArrow := agyBoxDigestWithCols([]byte(vimLitArrowScr), 48)
	if !okVimLitArrow {
		t.Fatal("dVimLitArrow failed")
	}
	runPair("agy_r1_p2_1_literal_arrow_vim_normal_stage2_0", func() {
		mu.Lock()
		screen, nextScr, simMode = vimLitArrowScr, emptyScr, "vim_clear"
		mu.Unlock()
	}, "abox:"+dVimLitArrow, "keys", []string{"agy_clear_draft"}, "", 0)

	// R1 P2-2 counterexample: post-paste model picker MUST return exit 27 (0 Enter keys)
	// and post-paste approval prompt MUST return exit 5 (0 Enter keys) on BOTH SSH and corrald.
	modelPickerScr := "Select model...\n> 1. Gemini Carbon\n  2. Gemini Neon\n↑/↓ Navigate · Enter Select · Esc to close\n"
	approvalPromptScr := "Run this command?\n› 1. Allow once\n  2. Deny\nEnter confirm · Esc cancel\n"
	runPair("agy_r1_p2_2_post_paste_picker_27", func() {
		mu.Lock()
		screen, nextScr, simMode = emptyScr, modelPickerScr, "bang_flip"
		mu.Unlock()
	}, "afree:"+dEmpty, "5", nil, "hello", exitCheckFailedTyped)
	mu.Lock()
	for _, r := range recorded {
		if r.Method == "pane.send_keys" {
			mu.Unlock()
			t.Fatalf("R1 P2-2 post-paste model picker must send 0 Enter keys, got %+v", recorded)
		}
	}
	mu.Unlock()

	runPair("agy_r1_p2_2_post_paste_approval_5", func() {
		mu.Lock()
		screen, nextScr, simMode, postPasteSeq = emptyScr, approvalPromptScr, "bang_flip", nil
		mu.Unlock()
	}, "afree:"+dEmpty, "5", nil, "hello", 5)
	mu.Lock()
	for _, r := range recorded {
		if r.Method == "pane.send_keys" {
			mu.Unlock()
			t.Fatalf("R1 P2-2 post-paste approval prompt must send 0 Enter keys, got %+v", recorded)
		}
	}
	mu.Unlock()

	// Fix 2 parity tests:
	// 1) Transient mid-redraw frame (partial top rule + "> 执行完毕" without bottom
	//    rule yet) on post-paste read 1 followed by full valid "> 执行完毕" box on
	//    read 2 MUST recover and submit (exit 0 + Enter) on BOTH SSH and corrald.
	midRedrawScr := r48 + "\n> 执行完毕\n"
	renderedCjkScr := r48 + "\n> 执行完毕\n" + r48 + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	runPair("agy_post_paste_mid_redraw_then_draft_0", func() {
		mu.Lock()
		screen, nextScr, simMode = emptyScr, "", "post_paste_seq_arm"
		postPasteSeq = []string{midRedrawScr, renderedCjkScr}
		mu.Unlock()
	}, "afree:"+dEmpty, "12", nil, "执行完毕", 0)
	mu.Lock()
	var sawEnterMidRedraw bool
	for _, r := range recorded {
		if r.Method == "pane.send_keys" {
			if ks, _ := r.Params["keys"].([]any); len(ks) == 1 && ks[0] == "enter" {
				sawEnterMidRedraw = true
			}
		}
	}
	mu.Unlock()
	if !sawEnterMidRedraw {
		t.Fatalf("agy_post_paste_mid_redraw_then_draft_0 did not press enter: %+v", recorded)
	}

	// 2) Empty ">" box whose grey placeholder / digest changed from dEmpty
	//    (r.st == "screen_changed" in corrald, st == "draft" with empty ">" box
	//    in SSH) on read 1 followed by rendered "> 执行完毕" on read 2 MUST retry
	//    and succeed (exit 0 + Enter) on BOTH SSH and corrald.
	changedEmptyScr := r48 + "\n> \x1b[90mType a message...\x1b[39m\n" + r48 + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	runPair("agy_post_paste_screen_changed_empty_then_draft_0", func() {
		mu.Lock()
		screen, nextScr, simMode = emptyScr, "", "post_paste_seq_arm"
		postPasteSeq = []string{changedEmptyScr, renderedCjkScr}
		mu.Unlock()
	}, "afree:"+dEmpty, "12", nil, "执行完毕", 0)

	// 3) Permanently stuck partial mid-redraw frame across all 6 transient retries
	//    MUST fail closed with exit 27 and ZERO Enter keys on BOTH SSH and corrald.
	runPair("agy_post_paste_stuck_mid_redraw_refuses_27", func() {
		mu.Lock()
		screen, nextScr, simMode = emptyScr, "", "post_paste_seq_arm"
		postPasteSeq = []string{midRedrawScr}
		mu.Unlock()
	}, "afree:"+dEmpty, "12", nil, "执行完毕", exitCheckFailedTyped)
	mu.Lock()
	for _, r := range recorded {
		if r.Method == "pane.send_keys" {
			mu.Unlock()
			t.Fatalf("stuck mid-redraw must send 0 Enter keys, got %+v", recorded)
		}
	}
	mu.Unlock()

	// 4) Subagent read-only trajectory view on post-paste frame 1 MUST fail closed
	//    immediately with exit 27 and ZERO Enter keys on BOTH SSH and corrald (even
	//    if frame 2 would have been a valid draft box).
	subagentViewScr := "Viewing subagent · Read-only trajectory view\nUse /bots to return\n"
	runPair("agy_post_paste_subagent_view_27", func() {
		mu.Lock()
		screen, nextScr, simMode = emptyScr, "", "post_paste_seq_arm"
		postPasteSeq = []string{subagentViewScr, renderedCjkScr}
		mu.Unlock()
	}, "afree:"+dEmpty, "12", nil, "执行完毕", exitCheckFailedTyped)
	mu.Lock()
	for _, r := range recorded {
		if r.Method == "pane.send_keys" {
			mu.Unlock()
			t.Fatalf("post-paste subagent view must send 0 Enter keys, got %+v", recorded)
		}
	}
	postPasteSeq = nil
	mu.Unlock()

	runPair("agy_amode_shift_tab_allowed_on_bang_0", func() {
		mu.Lock()
		screen, nextScr, simMode = flippedBangScr, "", ""
		mu.Unlock()
	}, "amode:"+dFlippedBang, "keys", []string{"shift+tab"}, "", 0)

	// ProactiveFeedbackModel survey ("?" virtual box): afree:<surveyDigest> sends
	// literal '0', verifies restored empty ">" box, then pastes and submits.
	survey80Scr := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good   [2] Fine   [3] Bad   [0] Skip",
		"",
		"? for shortcuts           auto · Gemini Carbon · high",
	}, "\n") + "\n"
	survey48Scr := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us",
		"improve:",
		"[1] Good   [2] Fine",
		"[3] Bad   [0] Skip",
		"",
		"? for shortcuts   auto · Gemini Carbon · high",
	}, "\n") + "\n"
	// Retired: agyBoxDigestWithCols MUST NOT emit a virtual '?' box for surveys.
	if _, okS80 := agyBoxDigestWithCols([]byte(survey80Scr), 48); okS80 {
		t.Fatalf("survey80Scr must not produce a virtual box digest")
	}
	if _, okS48 := agyBoxDigestWithCols([]byte(survey48Scr), 48); okS48 {
		t.Fatalf("survey48Scr must not produce a virtual box digest")
	}

	// Ordinary afree:, amode:<digest>, and astop MUST refuse surveys with 0 keys on BOTH SSH and corrald!
	assertZeroKeys := func(label string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		for _, r := range recorded {
			if r.Method == "pane.send_text" || r.Method == "pane.send_keys" {
				t.Fatalf("%s sent key/text %+v, want 0 keys sent", label, r)
			}
		}
	}
	runPair("agy_retired_afree_on_idle_survey_zero_keys_9", func() {
		mu.Lock()
		screen, nextScr, simMode = survey80Scr, emptyScr, "recover_survey"
		mu.Unlock()
	}, "afree:"+dEmpty, "5", nil, "hello", 9)
	assertZeroKeys("afree on idle survey")

	runPair("agy_retired_bare_amode_bad_gate_4", func() {
		mu.Lock()
		screen, nextScr, simMode = emptyScr, "", "noop"
		mu.Unlock()
	}, "amode", "keys", []string{"shift+tab"}, "", 4)
	assertZeroKeys("bare amode")

	runPair("agy_amode_digest_succeeds_on_matching_box_0", func() {
		mu.Lock()
		screen, nextScr, simMode = emptyScr, "", "noop"
		mu.Unlock()
	}, "amode:"+dEmpty, "keys", []string{"shift+tab"}, "", 0)

	runPair("agy_amode_digest_refuses_survey_zero_keys_9", func() {
		mu.Lock()
		screen, nextScr, simMode = survey80Scr, emptyScr, "recover_survey"
		mu.Unlock()
	}, "amode:"+dEmpty, "keys", []string{"shift+tab"}, "", 9)
	assertZeroKeys("amode:<digest> on survey")

	runPair("agy_astop_refuses_idle_survey_zero_keys_10", func() {
		mu.Lock()
		screen, nextScr, simMode = survey80Scr, emptyScr, "recover_survey"
		mu.Unlock()
	}, "astop", "keys", []string{"esc"}, "", 10)
	assertZeroKeys("astop on idle survey")

	// Explicit asurvey:<16-hex> dismisses BOTH idle survey and esc-to-cancel survey with single '0' across SSH and corrald!
	survey80Dig16 := agyScreenDigest16([]byte(survey80Scr))
	runPair("agy_asurvey_80col_explicit_0", func() {
		mu.Lock()
		screen, nextScr, simMode = survey80Scr, emptyScr, "recover_survey"
		mu.Unlock()
	}, "asurvey:"+survey80Dig16, "keys", []string{"0"}, "", 0)

	survey48Dig16 := agyScreenDigest16([]byte(survey48Scr))
	runPair("agy_asurvey_48col_explicit_0", func() {
		mu.Lock()
		screen, nextScr, simMode = survey48Scr, emptyScr, "recover_survey"
		mu.Unlock()
	}, "asurvey:"+survey48Dig16, "keys", []string{"0"}, "", 0)

	// Accept explicit rating choices '1'/'2'/'3' on asurvey: with exact key parity across SSH and corrald!
	for _, choice := range []string{"1", "2", "3"} {
		runPair("agy_asurvey_80col_explicit_"+choice, func() {
			mu.Lock()
			screen, nextScr, simMode = survey80Scr, emptyScr, "recover_survey"
			mu.Unlock()
		}, "asurvey:"+survey80Dig16, "keys", []string{choice}, "", 0)
	}

	// Reject out-of-range / non-choice keys ('4', 'Enter', multi-key) on asurvey: (exit 4, 0 keys).
	for _, tc := range []struct {
		name string
		keys []string
	}{
		{"agy_asurvey_rejects_key_4", []string{"4"}},
		{"agy_asurvey_rejects_key_Enter", []string{"Enter"}},
		{"agy_asurvey_rejects_multi_key", []string{"0", "0"}},
	} {
		runPair(tc.name, func() {
			mu.Lock()
			screen, nextScr, simMode = survey80Scr, emptyScr, "recover_survey"
			mu.Unlock()
		}, "asurvey:"+survey80Dig16, "keys", tc.keys, "", 4)
		assertZeroKeys(tc.name)
	}

	// Fail closed with exit 5 if pressing '0' fails to dismiss the survey.
	runPair("agy_asurvey_stuck_fail_5", func() {
		mu.Lock()
		screen, nextScr, simMode = survey80Scr, "", "recover_survey"
		mu.Unlock()
	}, "asurvey:"+survey80Dig16, "keys", []string{"0"}, "", 5)

	// Busy "esc to cancel" + agent badge survey: afree/amode/astop refuse with 0 keys,
	// while explicit asurvey:<16-hex> dismisses with single '0'!
	runningAgentBadgeSurveyScr := strings.Join([]string{
		"● Running command...",
		"",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"esc to cancel      ⚑ 1 needs you · alt+[ agents",
	}, "\n") + "\n"
	runPair("agy_busy_survey_afree_zero_keys_9", func() {
		mu.Lock()
		screen, nextScr, simMode = runningAgentBadgeSurveyScr, emptyScr, "recover_survey"
		mu.Unlock()
	}, "afree:"+dEmpty, "5", nil, "hello", 9)
	assertZeroKeys("afree on busy survey")

	runPair("agy_busy_survey_astop_zero_keys_10", func() {
		mu.Lock()
		screen, nextScr, simMode = runningAgentBadgeSurveyScr, emptyScr, "recover_survey"
		mu.Unlock()
	}, "astop", "keys", []string{"esc"}, "", 10)
	assertZeroKeys("astop on busy survey")

	busySurveyDig16 := agyScreenDigest16([]byte(runningAgentBadgeSurveyScr))
	runPair("agy_busy_survey_asurvey_explicit_0", func() {
		mu.Lock()
		screen, nextScr, simMode = runningAgentBadgeSurveyScr, emptyScr, "recover_survey"
		mu.Unlock()
	}, "asurvey:"+busySurveyDig16, "keys", []string{"0"}, "", 0)

	// Subagent view quoting survey text MUST NOT match as a survey on ANY gate (0 keys).
	subagentSurveyQuoteScr := strings.Join([]string{
		"Viewing subagent (research-1)",
		"● Example:",
		"  How's the CLI experience so far? Help us improve:",
		"  [1] Good  [2] Fine  [3] Bad  [0] Skip",
		"esc to return · ctrl+o",
	}, "\n") + "\n"
	subQuoteDig16 := agyScreenDigest16([]byte(subagentSurveyQuoteScr))
	for _, tc := range []struct {
		name     string
		gate     string
		lenSpec  string
		keys     []string
		text     string
		wantExit int
	}{
		{"afree_subagent_quoting_survey_zero_keys_9", "afree:" + dEmpty, "5", nil, "hello", 9},
		{"amode_subagent_quoting_survey_zero_keys_9", "amode:" + dEmpty, "keys", []string{"shift+tab"}, "", 9},
		{"asurvey_subagent_quoting_survey_zero_keys_10", "asurvey:" + subQuoteDig16, "keys", []string{"0"}, "", 10},
	} {
		runPair(tc.name, func() {
			mu.Lock()
			screen, nextScr, simMode = subagentSurveyQuoteScr, emptyScr, "recover_survey"
			mu.Unlock()
		}, tc.gate, tc.lenSpec, tc.keys, tc.text, tc.wantExit)
		assertZeroKeys(tc.name)
	}

	// WorkspaceTrustModel atrust:<16-hex>:<trust|exit> SSH & corrald parity!
	trustScr0 := strings.Join([]string{
		"Accessing workspace: /workspace/demo",
		"",
		"Do you trust the contents of this project?",
		"",
		"  > Yes, I trust this folder",
		"    No, exit",
		"",
		"↑/↓ Navigate · enter Confirm",
	}, "\n") + "\n"
	trustScr1 := strings.Join([]string{
		"Accessing workspace: /workspace/demo",
		"",
		"Do you trust the contents of this project?",
		"",
		"    Yes, I trust this folder",
		"  > No, exit",
		"",
		"↑/↓ Navigate · enter Confirm",
	}, "\n") + "\n"
	trustInfo, okTrust := convo.ParseAgyWorkspaceTrust(trustScr0)
	if !okTrust {
		t.Fatal("expected ParseAgyWorkspaceTrust on trustScr0")
	}
	runPair("agy_atrust_wrong_digest_10", func() {
		mu.Lock()
		screen, nextScr, simMode = trustScr0, emptyScr, "noop"
		mu.Unlock()
	}, "atrust:0000000000000000:trust", "keys", []string{}, "", 10)
	assertZeroKeys("atrust wrong digest")

	runPair("agy_atrust_sel0_trust_enter_0", func() {
		mu.Lock()
		screen, nextScr, simMode = trustScr0, emptyScr, "trust_confirm"
		mu.Unlock()
	}, "atrust:"+trustInfo.Digest+":trust", "keys", []string{}, "", 0)

	runPair("agy_atrust_sel1_trust_up_then_enter_0", func() {
		mu.Lock()
		screen, nextScr, simMode = trustScr1, emptyScr, "trust_confirm"
		mu.Unlock()
	}, "atrust:"+trustInfo.Digest+":trust", "keys", []string{}, "", 0)

	runPair("agy_atrust_exit_esc_0", func() {
		mu.Lock()
		screen, nextScr, simMode = trustScr0, emptyScr, "trust_confirm"
		mu.Unlock()
	}, "atrust:"+trustInfo.Digest+":exit", "keys", []string{}, "", 0)

	// subagentApprovalCard MUST be rejected with exit 9 and 0 keys across look, look:<digest>, aescp:<16-hex>, astop on BOTH SSH and corrald!
	subApprScr := "Subagent Researcher wants to run shell command\n  rm -rf /tmp/x\n↑/↓ navigate · 1-3 select · enter confirm · esc deny\n"
	subApprLook64 := lookDigest([]byte(subApprScr))
	subApprDig16 := agyScreenDigest16([]byte(subApprScr))
	for _, tc := range []struct {
		name string
		gate string
		keys []string
	}{
		{"subagent_appr_look_zero_keys_9", "look", []string{"1"}},
		{"subagent_appr_look_digest_enter_zero_keys_9", "look:" + subApprLook64, []string{"enter"}},
		{"subagent_appr_aescp16_zero_keys_9", "aescp:" + subApprDig16, []string{"esc"}},
		{"subagent_appr_astop_zero_keys_9", "astop", []string{"esc"}},
	} {
		runPair(tc.name, func() {
			mu.Lock()
			screen, nextScr, simMode = subApprScr, "", "noop"
			mu.Unlock()
		}, tc.gate, "keys", tc.keys, "", 9)
		assertZeroKeys(tc.name)
	}

	// Narrow-pane truncated ActiveItemsModel "  ● Agent(...) ..." footer MUST pass afree on BOTH SSH and corrald.
	truncAgentScr := strings.Join([]string{
		"● Ran (git -C /home/dev/projects/app/...)",
		"● Spawned 1 subagent",
		"○ Scheduling 1 timer (ctrl+o to expand)",
		"",
		"  正在等待子智能体完成 corpId: null",
		"  归一化修复与回归单测。",
		"",
		r48,
		"> ",
		r48,
		"  ● [20:38:04] 4m timer running",
		"  ● Agent(self: DingTalk Null CorpId Normalizer) ...",
		"",
		"? for shortcuts   auto · Gemini Carbon · high",
	}, "\n") + "\n"
	dTruncAgent, okTruncAgent := agyBoxDigestWithCols([]byte(truncAgentScr), 48)
	if !okTruncAgent {
		t.Fatal("dTruncAgent failed")
	}
	runPair("agy_afree_truncated_active_agent_row_0", func() {
		mu.Lock()
		screen, nextScr, simMode = truncAgentScr, "", "paste_echo"
		mu.Unlock()
	}, "afree:"+dTruncAgent, "5", nil, "hello", 0)
}

// TestCorraldGatedLatencyComparison measures end-to-end latency on a real
// isolated tmux server + real SSH server + real corrald daemon over SSH
// direct-streamlocal for Claude Code normal send (`free`) and answer card
// (`card:<digest>`).
func TestCorraldGatedLatencyComparison(t *testing.T) {
	sid := "55555555-5555-4555-8555-555555555555"
	h := startIsolatedTmuxAgent(t, "claude", "", nil, nil)

	// Start a real corrald daemon + agent Service bound to the same isolated tmux server.
	sockDir, err := os.MkdirTemp("/tmp", "corrald-bench-")
	if err != nil {
		sockDir, err = os.MkdirTemp("", "cb-")
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	uid := uint32(os.Geteuid())
	layout, err := daemon.ResolveLayout(daemon.PathOptions{
		Home:      h.home,
		MachineID: "aabbccddeeff",
		TmpBase:   sockDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.EnsureStateDir(); err != nil {
		t.Fatal(err)
	}

	dSrv, err := daemon.NewServer(daemon.ServerConfig{
		Layout:      layout,
		Build:       proto.BuildInfo{Version: "bench", Release: 2000},
		Gateway:     "gw-bench",
		IdleTimeout: 5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	tmuxExec := agent.NewTmuxExecutorWithPath(h.home, h.tmuxBin, uid)
	tmuxExec.SetSocketForTest(h.socketName, h.tmuxTmpDir)
	if _, err := agent.Register(dSrv, agent.ServiceOptions{
		LocatorOpts: agent.LocatorOptions{
			Home: h.home,
			UID:  &uid,
			Tmux: tmuxExec,
		},
	}); err != nil {
		t.Fatal(err)
	}

	dCtx, dCancel := context.WithCancel(context.Background())
	dDone := make(chan error, 1)
	go func() { dDone <- dSrv.Serve(dCtx) }()
	t.Cleanup(func() {
		dCancel()
		<-dDone
	})
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if c, derr := net.Dial("unix", layout.SocketPath); derr == nil {
			_ = c.Close()
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Start real SSH server running real shell scripts (with PATH containing our
	// isolated tmux shim) AND forwarding direct-streamlocal to corrald.sock.
	sshSrv := testutil.StartSSHServer(t, "alice", "pass", h.home)
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			c := exec.Command("sh", "-c", cmd)
			c.Env = append(os.Environ(),
				"HOME="+h.home,
				"PATH="+h.wrapperDir+":"+os.Getenv("PATH"),
				"XDG_RUNTIME_DIR="+h.home,
			)
			c.Stdin = ch
			c.Stdout = ch
			c.Stderr = ch.Stderr()
			rc := uint32(0)
			if err := c.Run(); err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					rc = uint32(ee.ExitCode())
				} else {
					rc = 1
				}
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{rc}))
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
			_ = nc.Reject(ssh.ConnectionFailed, "bad")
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
		go func() {
			defer ch.Close()
			defer uconn.Close()
			buf := make([]byte, 32<<10)
			for {
				n, rerr := ch.Read(buf)
				if n > 0 {
					if _, werr := uconn.Write(buf[:n]); werr != nil {
						return
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
		go func() {
			defer ch.Close()
			defer uconn.Close()
			buf := make([]byte, 32<<10)
			for {
				n, rerr := uconn.Read(buf)
				if n > 0 {
					if _, werr := ch.Write(buf[:n]); werr != nil {
						return
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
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

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	u, _ := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	hostRec, _ := st.CreateHost(ctx, &store.Host{OwnerID: u.ID, Name: "box", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password"})
	mb, _ := proto.MarshalManifest(proto.DefaultManifest())
	_ = st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hostRec.ID, State: gw.StateRunning, BoundFingerprint: "fp-b",
		BoundUsername: "alice", BoundGateway: "gw-bench", ManifestJSON: string(mb),
		Version: "bench", Release: 2000,
	})
	_ = st.RecordSSHVerified(ctx, hostRec.ID, "fp-b", "alice")

	mgr := gw.NewManager(gw.ManagerConfig{
		Store:     st,
		SSH:       &testGatedSSHProvider{client: sshClient, fp: "fp-b", user: "alice"},
		Dist:      &gw.Dist{Version: "bench", Release: 2000, Manifest: proto.DefaultManifest(), ManifestHash: "mh"},
		GatewayID: "gw-bench", GatewayVersion: "bench",
		ProbeOverride: func(ctx context.Context, c *ssh.Client) (*gw.HostProbe, error) {
			return &gw.HostProbe{
				OS: "Linux", Arch: runtime.GOARCH, MachineID: "aabbccddeeff", Home: h.home, UID: strconv.Itoa(int(uid)),
				HomeWritable: true, LibDir: sockDir, StateDir: sockDir, SocketPath: layout.SocketPath,
				HasSymlink: true, HasInstall: true,
			}, nil
		},
	})
	t.Cleanup(func() { mgr.Close() })
	mgr.OnHostConnected(ctx, u.ID, hostRec.ID, "alice", "fp-b", "alice", sshClient)

	sess := newTestTermSession(t, u.ID, hostRec.ID, "tmux", sshClient)
	sess.SetPersistence("tmux")
	sess.TmuxSession = h.session
	sess.SetTmuxIdentity(h.sessionID, h.serverPID, "")

	srvCorrald := &Server{store: st, perf: perf.New(perf.Options{})}
	srvCorrald.setCorraldManager(mgr)
	srvSSH := &Server{store: st, perf: perf.New(perf.Options{})}

	const iters = 5
	measure := func(label string, srv *Server, setup func(), req gatedReq) (avgMs, p50Ms float64) {
		durs := make([]time.Duration, 0, iters)
		for i := 0; i < iters; i++ {
			setup()
			t0 := time.Now()
			if _, err := srv.runGated(ctx, sess, req); err != nil {
				t.Fatalf("%s iter %d failed: %v", label, i, err)
			}
			durs = append(durs, time.Since(t0))
		}
		var sum time.Duration
		for _, d := range durs {
			sum += d
		}
		slices.Sort(durs)
		avg := float64(sum/time.Duration(iters)) / float64(time.Millisecond)
		p50 := float64(durs[iters/2]) / float64(time.Millisecond)
		t.Logf("%-28s avg=%.2fms p50=%.2fms samples=%v", label, avg, p50, durs)
		return avg, p50
	}

	sendSetup := func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudeMainPastedScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}
	sendReq := gatedReq{
		Gate: "free", Mode: "tmux", Session: h.session, Pane: h.paneID,
		PID: h.agentPID, Start: h.agentStart, SID: sid, Text: "hello world", What: "send",
	}
	measure("claude_send (corrald)", srvCorrald, sendSetup, sendReq)
	measure("claude_send (ssh)", srvSSH, sendSetup, sendReq)

	h.setScreen(claudeCardScreen, "")
	card := cardOf(string(h.capture(true)))
	cardSetup := func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeCardScreen, "")
	}
	cardReq := gatedReq{
		Gate: "card:" + card.digest, Mode: "tmux", Session: h.session, Pane: h.paneID,
		PID: h.agentPID, Start: h.agentStart, SID: sid, Keys: []string{"1"}, What: "card",
	}
	measure("claude_card (corrald)", srvCorrald, cardSetup, cardReq)
	measure("claude_card (ssh)", srvSSH, cardSetup, cardReq)

	// Confirm perf tracker distinguishes buckets.
	snapC := srvCorrald.perf.Snapshot()
	snapS := srvSSH.perf.Snapshot()
	if snapC.Ops["gated.send"].ByBucket["corrald"].Count != iters || snapC.Ops["gated.card"].ByBucket["corrald"].Count != iters {
		t.Fatalf("unexpected corrald perf counts: %+v", snapC.Ops)
	}
	if snapS.Ops["gated.send"].ByBucket["ssh"].Count != iters || snapS.Ops["gated.card"].ByBucket["ssh"].Count != iters {
		t.Fatalf("unexpected ssh perf counts: %+v", snapS.Ops)
	}
}

func TestIsolatedTmuxAgentNoOrphanOnSIGKILL(t *testing.T) {
	type orphanMeta struct {
		SocketName string `json:"socket_name"`
		TmuxTmpDir string `json:"tmux_tmp_dir"`
		ServerPID  int    `json:"server_pid"`
		AgentPID   int    `json:"agent_pid"`
	}

	if os.Getenv("CORRAL_TEST_SIGKILL_TMUX_HELPER") == "1" {
		metaPath := os.Getenv("CORRAL_TEST_SIGKILL_TMUX_META")
		h := startIsolatedTmuxAgent(t, "claude", "", nil, nil)
		srvPID, err := strconv.Atoi(h.serverPID)
		if err != nil {
			t.Fatalf("parse server pid %q: %v", h.serverPID, err)
		}
		raw, err := json.Marshal(orphanMeta{
			SocketName: h.socketName,
			TmuxTmpDir: h.tmuxTmpDir,
			ServerPID:  srvPID,
			AgentPID:   int(h.agentPID),
		})
		if err != nil {
			t.Fatalf("marshal orphan meta: %v", err)
		}
		tmp := metaPath + ".tmp"
		if err := os.WriteFile(tmp, raw, 0o600); err != nil {
			t.Fatalf("write meta tmp: %v", err)
		}
		if err := os.Rename(tmp, metaPath); err != nil {
			t.Fatalf("rename meta: %v", err)
		}
		// Block until killed with SIGKILL so t.Cleanup never runs.
		select {}
	}

	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	metaPath := filepath.Join(t.TempDir(), "orphan-meta.json")
	cmd := exec.Command(exe, "-test.run=^TestIsolatedTmuxAgentNoOrphanOnSIGKILL$")
	cmd.Env = append(os.Environ(),
		"CORRAL_TEST_SIGKILL_TMUX_HELPER=1",
		"CORRAL_TEST_SIGKILL_TMUX_META="+metaPath,
	)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper test: %v", err)
	}
	helperPID := cmd.Process.Pid
	var meta orphanMeta
	t.Cleanup(func() {
		if helperPID > 1 && pidAlive(helperPID) {
			_ = syscall.Kill(helperPID, syscall.SIGKILL)
			_ = cmd.Wait()
		}
		var pids []int
		if meta.AgentPID > 1 {
			pids = append(pids, meta.AgentPID)
		}
		if meta.ServerPID > 1 {
			pids = append(pids, meta.ServerPID)
		}
		if len(pids) > 0 {
			killAndWaitPIDs(pids, 2*time.Second)
		}
		if meta.TmuxTmpDir != "" {
			_ = os.RemoveAll(meta.TmuxTmpDir)
		}
	})

	// Wait for helper to launch tmux + fake agent and write metadata.
	deadline := time.Now().Add(20 * time.Second)
	for {
		if raw, rerr := os.ReadFile(metaPath); rerr == nil && len(raw) > 0 {
			if uerr := json.Unmarshal(raw, &meta); uerr != nil {
				t.Fatalf("unmarshal meta: %v", uerr)
			}
			break
		}
		if !pidAlive(helperPID) {
			_ = cmd.Wait()
			t.Fatalf("helper exited prematurely:\n%s", out.String())
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for helper meta:\n%s", out.String())
		}
		time.Sleep(25 * time.Millisecond)
	}

	if !pidAlive(meta.AgentPID) || !pidAlive(meta.ServerPID) {
		t.Fatalf("expected agent (%d) and tmux server (%d) alive before SIGKILL", meta.AgentPID, meta.ServerPID)
	}

	// Simulate go test timeout hard-kill: SIGKILL the helper so t.Cleanup cannot run.
	if err := syscall.Kill(helperPID, syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL helper %d: %v", helperPID, err)
	}
	_ = cmd.Wait()
	helperPID = 0

	// Both fake agent and isolated tmux server must exit on their own within 10s.
	exitDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(exitDeadline) {
		if !pidAlive(meta.AgentPID) && !pidAlive(meta.ServerPID) && len(findProcessesMatching(t, meta.SocketName)) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf(
		"orphan processes survived >10s after SIGKILL: agentPID=%d alive=%v serverPID=%d alive=%v matching=%v",
		meta.AgentPID, pidAlive(meta.AgentPID),
		meta.ServerPID, pidAlive(meta.ServerPID),
		findProcessesMatching(t, meta.SocketName),
	)
}

// TestConvoGatedTmuxPaletteWaitParity cross-validates the shell (convoGatedWithTmux)
// and Go (agent.PaneSender) slash-command palette dismissal polling on tmux:
// 0ms and 600ms delays succeed with 1 Escape + 1 Enter; never-closing palette
// and approval/question prompts appearing mid-wait refuse with 1 Escape and 0 Enters.
func TestConvoGatedTmuxPaletteWaitParity(t *testing.T) {
	sid := "11111111-1111-4111-8111-111111111199"
	h := startIsolatedTmuxAgent(t, "claude", "", nil, nil)

	postPaste := func(t *testing.T, raw []byte) []byte {
		t.Helper()
		endMarker := []byte("\x1b[201~")
		idx := bytes.Index(raw, endMarker)
		if idx < 0 {
			t.Fatalf("bracketed paste end marker missing in pane input %q", raw)
		}
		return raw[idx+len(endMarker):]
	}

	assertPaletteGateCase := func(name, gate string, setup func(), wantExit int, wantPostPaste []byte) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			setup()
			h.resetInputLog()
			shExit, shOut := h.runShell(gate, h.session, h.paneID, h.agentPID, h.agentStart, sid, "8", nil, 0, "/compact")
			shIn := h.readInputLog()

			setup()
			h.resetInputLog()
			goExit, goOut := h.runGo(gate, h.session, h.paneID, h.agentPID, h.agentStart, sid, "8", nil, 0, "/compact")
			goIn := h.readInputLogMatching(shIn)

			if shExit != wantExit || goExit != wantExit {
				t.Fatalf("exit mismatch: shell=%d go=%d want=%d (shOut=%q goOut=%q)", shExit, goExit, wantExit, shOut, goOut)
			}
			if !bytes.Equal(shOut, goOut) {
				t.Fatalf("stdout mismatch:\nshell: %q\ngo:    %q", shOut, goOut)
			}
			if !bytes.Equal(shIn, goIn) {
				t.Fatalf("pane input mismatch:\nshell: %q\ngo:    %q", shIn, goIn)
			}
			gotPost := postPaste(t, shIn)
			if !bytes.Equal(gotPost, wantPostPaste) {
				t.Fatalf("post-paste keys = %q, want %q (full input=%q)", gotPost, wantPostPaste, shIn)
			}
		})
	}
	assertPaletteCase := func(name string, setup func(), wantExit int, wantPostPaste []byte) {
		t.Helper()
		assertPaletteGateCase(name, "free", setup, wantExit, wantPostPaste)
	}

	assertPaletteCase("delay_0ms_succeeds", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeMainSlashPastedScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, 0, []byte("\x1b\r"))

	assertPaletteCase("delay_600ms_succeeds", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeMainSlashPastedScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.delay_ms"), []byte("600"), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, 0, []byte("\x1b\r"))

	assertPaletteCase("greyed_arg_hint_succeeds", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeMainSlashHintScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, 0, []byte("\x1b\r"))

	assertPaletteCase("angle_bracket_arg_hint_succeeds", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeMainSlashAngleHintScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, 0, []byte("\x1b\r"))

	assertPaletteCase("user_appended_text_after_escape_refuses_16_no_enter", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeMainSlashAppendedScreen), 0o600)
	}, 16, []byte("\x1b"))

	assertPaletteCase("box_modified_after_escape_refuses_16_no_enter", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeMainPastedScreen), 0o600)
	}, 16, []byte("\x1b"))

	assertPaletteCase("never_closes_refuses_16_no_enter", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
	}, 16, []byte("\x1b"))

	approvalSessJSON := fmt.Sprintf(
		`{"pid":%d,"sessionId":%q,"procStart":"%d","status":"waiting","waitingFor":"permission prompt"}`,
		h.agentPID, sid, h.agentStart,
	)
	assertPaletteCase("approval_prompt_during_wait_refuses_5_no_enter", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeQuestionScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.delay_ms"), []byte("200"), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.status_json"), []byte(approvalSessJSON), 0o600)
	}, 5, []byte("\x1b"))

	assertPaletteCase("question_screen_only_during_wait_refuses_16_no_enter", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeQuestionScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.delay_ms"), []byte("200"), 0o600)
	}, 16, []byte("\x1b"))

	assertPaletteGateCase("idle_gate_delay_0ms_succeeds", "idle", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeMainSlashPastedScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, 0, []byte("\x1b\r"))

	assertPaletteGateCase("idle_gate_delay_600ms_succeeds", "idle", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.screen"), []byte(claudeMainSlashPastedScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_esc.delay_ms"), []byte("600"), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_enter.screen"), []byte(claudeMainIdleScreen), 0o600)
	}, 0, []byte("\x1b\r"))

	busySessJSON := fmt.Sprintf(
		`{"pid":%d,"sessionId":%q,"procStart":"%d","status":"busy","waitingFor":""}`,
		h.agentPID, sid, h.agentStart,
	)
	assertPaletteGateCase("idle_gate_busy_after_paste_refuses_5_no_escape", "idle", func() {
		h.setClaudeSession(sid, "idle", "")
		h.setScreen(claudeMainIdleSuggestionScreen, "")
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.screen"), []byte(claudePaletteScreen), 0o600)
		_ = os.WriteFile(filepath.Join(h.stateDir, "on_paste.status_json"), []byte(busySessJSON), 0o600)
	}, 5, []byte(""))
}

// TestConvoGatedHerdrPaletteWaitParity cross-validates the shell (convoGated
// herdr mode) and Go (agent.PaneSender herdr mode) slash-command palette
// dismissal polling across the same scenarios as the tmux parity test.
func TestConvoGatedHerdrPaletteWaitParity(t *testing.T) {
	for _, p := range []string{"sh", "python3", "awk", "sha256sum"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("missing " + p)
		}
	}

	home := t.TempDir()
	sockDir, err := os.MkdirTemp("", "corral-hdp-pal-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "h.sock")

	paneID := "w1:p1"
	sid := "44444444-4444-4444-8444-444444444499"
	helper := exec.Command("python3", "-c", fmt.Sprintf(`import pty, os, time
pid, fd = pty.fork()
if pid == 0:
    os.environ["HERDR_PANE_ID"] = %q
    os.environ["HERDR_SOCKET_PATH"] = %q
    os.execvp("sleep", ["sleep", "60"])
print(pid, flush=True)
time.sleep(60)`, paneID, sockPath))
	outPipe, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = helper.Process.Kill()
		_, _ = helper.Process.Wait()
	})
	var pid int64
	if _, err := fmt.Fscan(outPipe, &pid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		killAndWaitPIDs([]int{int(pid)}, 2*time.Second)
	})
	startStr := waitForProcStart(t, int(pid))
	start, err := strconv.ParseInt(startStr, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	// Wait until /proc/<pid>/environ exposes HERDR_PANE_ID (after execvp).
	envPath := fmt.Sprintf("/proc/%d/environ", pid)
	for deadline := time.Now().Add(5 * time.Second); ; {
		if b, rerr := os.ReadFile(envPath); rerr == nil && bytes.Contains(b, []byte("HERDR_PANE_ID="+paneID)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child process did not expose HERDR_PANE_ID in time")
		}
		time.Sleep(15 * time.Millisecond)
	}

	if err := os.MkdirAll(filepath.Join(home, ".claude", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	sessFile := filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", pid))
	setSess := func(status, wf string) {
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":"%d","status":%q,"waitingFor":%q}`, pid, sid, start, status, wf)
		if err := os.WriteFile(sessFile, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var recorded []recordedHerdrRPC
	screen := ""
	nextAfterPaste := ""
	nextAfterPasteStatus := ""
	nextAfterPasteWF := ""
	nextAfterEsc := ""
	nextAfterEscDelay := time.Duration(0)
	nextAfterEscStatus := ""
	nextAfterEscWF := ""
	nextAfterEnter := ""
	retryAfterEnterScreen := ""
	pasteSeen := false
	readsAfterPaste := 0
	nextAfterPasteTornScreen := ""
	enterSeen := false
	readsAfterEnter := 0
	runGen := 0

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	selfPID := os.Getpid()
	selfUID := uint32(os.Geteuid())
	isTestPeer := func(conn net.Conn) bool {
		uc, ok := conn.(*net.UnixConn)
		if !ok {
			return false
		}
		_, peerPID, err := daemon.CheckPeerCred(uc, selfUID)
		if err != nil || peerPID <= 0 {
			return false
		}
		cur := peerPID
		for i := 0; i < 16; i++ {
			if cur == selfPID {
				return true
			}
			if cur <= 1 {
				return false
			}
			b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", cur))
			if err != nil {
				return false
			}
			idx := bytes.LastIndexByte(b, ')')
			if idx < 0 || idx+2 >= len(b) {
				return false
			}
			fields := strings.Fields(string(b[idx+2:]))
			if len(fields) < 2 {
				return false
			}
			ppid, err := strconv.Atoi(fields[1])
			if err != nil || ppid == cur {
				return false
			}
			cur = ppid
		}
		return false
	}

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				if !isTestPeer(conn) {
					return
				}
				sc := bufio.NewScanner(conn)
				if !sc.Scan() {
					return
				}
				var req struct {
					ID     string         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal(sc.Bytes(), &req) != nil {
					return
				}
				mu.Lock()
				recorded = append(recorded, recordedHerdrRPC{Method: req.Method, Params: req.Params})
				var resp map[string]any
				switch req.Method {
				case "pane.read":
					if pasteSeen && nextAfterPasteTornScreen != "" {
						readsAfterPaste++
						// Read 1 is pasted(), read 2 is gate_enter frame 1 (torn); read 3 flips to full palette.
						if readsAfterPaste == 3 {
							screen = nextAfterPasteTornScreen
							nextAfterPasteTornScreen = ""
						}
					}
					if enterSeen && retryAfterEnterScreen != "" {
						readsAfterEnter++
						if readsAfterEnter >= 12 {
							screen = retryAfterEnterScreen
						}
					}
					resp = map[string]any{"id": req.ID, "result": map[string]any{"read": map[string]any{"text": screen}}}
				case "pane.send_text":
					pasteSeen = true
					readsAfterPaste = 0
					if nextAfterPaste != "" {
						screen = nextAfterPaste
						nextAfterPaste = ""
					}
					if nextAfterPasteStatus != "" {
						setSess(nextAfterPasteStatus, nextAfterPasteWF)
						nextAfterPasteStatus = ""
						nextAfterPasteWF = ""
					}
					resp = map[string]any{"id": req.ID, "result": map[string]any{"ok": true}}
				case "pane.send_keys":
					keys, _ := req.Params["keys"].([]any)
					if len(keys) == 1 && keys[0] == "esc" && (nextAfterEsc != "" || nextAfterEscStatus != "") {
						nextSc := nextAfterEsc
						nextSt := nextAfterEscStatus
						nextWF := nextAfterEscWF
						delay := nextAfterEscDelay
						gen := runGen
						nextAfterEsc = ""
						nextAfterEscStatus = ""
						nextAfterEscWF = ""
						nextAfterEscDelay = 0
						if delay > 0 {
							go func() {
								time.Sleep(delay)
								mu.Lock()
								defer mu.Unlock()
								if runGen != gen {
									return
								}
								if nextSt != "" {
									setSess(nextSt, nextWF)
								}
								if nextSc != "" {
									screen = nextSc
								}
							}()
						} else {
							if nextSt != "" {
								setSess(nextSt, nextWF)
							}
							if nextSc != "" {
								screen = nextSc
							}
						}
					}
					if len(keys) == 1 && keys[0] == "enter" {
						enterSeen = true
						if nextAfterEnter != "" {
							screen = nextAfterEnter
							nextAfterEnter = ""
						}
					}
					resp = map[string]any{"id": req.ID, "result": map[string]any{"ok": true}}
				default:
					resp = map[string]any{"id": req.ID, "result": map[string]any{"ok": true}}
				}
				mu.Unlock()
				b, _ := json.Marshal(resp)
				_, _ = conn.Write(append(b, '\n'))
			}(c)
		}
	}()

	shimDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	herdrShim := `#!/usr/bin/env python3
import json, os, socket, sys
sock = os.environ["HERDR_SOCKET_PATH"]
args = sys.argv[1:]
assert args[0] == "pane"
sub = args[1]
pane = args[2]
if sub == "read":
    params = {"pane_id": pane, "source": "visible", "strip_ansi": True}
    i = 3
    while i < len(args):
        if args[i] == "--source":
            params["source"] = args[i+1]; i += 2
        elif args[i] == "--lines":
            params["lines"] = int(args[i+1]); i += 2
        elif args[i] == "--format" and args[i+1] == "ansi":
            params["format"] = "ansi"; params.pop("strip_ansi", None); i += 2
        else:
            i += 1
    req = {"id": "1", "method": "pane.read", "params": params}
elif sub == "send-text":
    req = {"id": "1", "method": "pane.send_text", "params": {"pane_id": pane, "text": args[3]}}
elif sub == "send-keys":
    req = {"id": "1", "method": "pane.send_keys", "params": {"pane_id": pane, "keys": args[3:]}}
else:
    sys.exit(2)
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.connect(sock)
s.sendall((json.dumps(req) + "\n").encode())
data = b""
while b"\n" not in data:
    chunk = s.recv(65536)
    if not chunk: break
    data += chunk
s.close()
resp = json.loads(data.decode())
if resp.get("error"):
    sys.stderr.write(json.dumps(resp["error"]) + "\n")
    sys.exit(1)
if sub == "read":
    sys.stdout.write(resp["result"]["read"]["text"])
`
	if err := os.WriteFile(filepath.Join(shimDir, "herdr"), []byte(herdrShim), 0o755); err != nil {
		t.Fatal(err)
	}

	uid := uint32(os.Geteuid())
	val := agent.NewPathValidator(home, uid, "/proc")
	loc, err := agent.NewLocator(agent.LocatorOptions{
		Home: home,
		UID:  &uid,
		OnHerdrSockets: func(scope string, sockets []string) {
			val.UpdateHerdrSockets(scope, sockets)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	setSess("idle", "")
	_ = loc.Locate(context.Background(), proto.AgentLocateParams{Mode: "herdr"})
	if !val.HasHerdrSocket(sockPath) {
		t.Fatalf("Locator did not discover herdr socket %q", sockPath)
	}

	herdrExec := agent.NewHerdrExecutorForTest(uid, "/proc", val)
	sender := agent.NewPaneSender(loc, val, agent.NewTmuxExecutor(home), herdrExec)
	missingSys := filepath.Join(home, "no-sys-run")
	stateRun := filepath.Join(home, ".local", "state", "corral", "run")
	if err := os.MkdirAll(stateRun, 0o700); err != nil {
		t.Fatal(err)
	}
	sender.SetLockDirsForTest(missingSys, stateRun)
	origSysRunBase := convoSystemRunBase
	convoSystemRunBase = missingSys
	t.Cleanup(func() { convoSystemRunBase = origSysRunBase })

	writeRPCsOnly := func(all []recordedHerdrRPC) []recordedHerdrRPC {
		var out []recordedHerdrRPC
		for _, r := range all {
			if r.Method == "pane.send_text" || r.Method == "pane.send_keys" {
				out = append(out, r)
			}
		}
		return out
	}

	runGateReadCase := func(name, gate string, read int, setup func(), wantExit int, wantWrites []recordedHerdrRPC) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			// 1. Shell script run.
			mu.Lock()
			runGen++
			recorded = nil
			nextAfterPasteStatus = ""
			nextAfterPasteWF = ""
			retryAfterEnterScreen = ""
			pasteSeen = false
			readsAfterPaste = 0
			nextAfterPasteTornScreen = ""
			enterSeen = false
			readsAfterEnter = 0
			mu.Unlock()
			setup()
			cmdStr := convoGated(gate, "herdr", "", paneID, sockPath, pid, start, sid, "8", nil, read)
			c := exec.Command("sh", "-c", cmdStr)
			c.Env = append(os.Environ(), "HOME="+home, "PATH="+shimDir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+home)
			c.Stdin = strings.NewReader("/compact")
			shOut, shErr := c.Output()
			shExit := 0
			if shErr != nil {
				var ee *exec.ExitError
				if errors.As(shErr, &ee) {
					shExit = ee.ExitCode()
				} else {
					t.Fatalf("shell err: %v", shErr)
				}
			}
			mu.Lock()
			shWrites := writeRPCsOnly(recorded)
			mu.Unlock()

			// 2. Go PaneSender run.
			mu.Lock()
			runGen++
			recorded = nil
			nextAfterPasteStatus = ""
			nextAfterPasteWF = ""
			retryAfterEnterScreen = ""
			pasteSeen = false
			readsAfterPaste = 0
			nextAfterPasteTornScreen = ""
			enterSeen = false
			readsAfterEnter = 0
			mu.Unlock()
			setup()
			goRes := sender.Send(context.Background(), proto.PaneSendParams{
				OpID:    proto.NewOpID(time.Now()),
				Mode:    "herdr",
				Pane:    paneID,
				Socket:  sockPath,
				PID:     pid,
				Start:   start,
				SID:     sid,
				LenSpec: "8",
				Read:    read,
				Text:    []byte("/compact"),
				Gate:    gate,
			})
			mu.Lock()
			goWrites := writeRPCsOnly(recorded)
			mu.Unlock()

			wantGo := wantExit
			if v, ok := corraldOwnExits[name]; ok {
				wantGo = v
			}
			if shExit != wantExit || goRes.Exit != wantGo {
				t.Fatalf("exit mismatch: sh=%d go=%d want sh=%d go=%d", shExit, goRes.Exit, wantExit, wantGo)
			}
			if !bytes.Equal(shOut, goRes.Out) {
				t.Fatalf("stdout mismatch: sh=%q go=%q", shOut, goRes.Out)
			}
			if read > 0 && wantExit == 0 && len(shOut) == 0 {
				t.Fatalf("expected non-empty final screen output when read=%d and exit=0", read)
			}
			if !reflect.DeepEqual(shWrites, wantWrites) {
				t.Fatalf("shell write RPCs mismatch:\ngot:  %+v\nwant: %+v", shWrites, wantWrites)
			}
			if !reflect.DeepEqual(goWrites, wantWrites) {
				t.Fatalf("go write RPCs mismatch:\ngot:  %+v\nwant: %+v", goWrites, wantWrites)
			}
		})
	}
	runGateCase := func(name, gate string, setup func(), wantExit int, wantWrites []recordedHerdrRPC) {
		t.Helper()
		runGateReadCase(name, gate, 0, setup, wantExit, wantWrites)
	}
	runCase := func(name string, setup func(), wantExit int, wantWrites []recordedHerdrRPC) {
		t.Helper()
		runGateCase(name, "free", setup, wantExit, wantWrites)
	}

	pasteRPC := recordedHerdrRPC{Method: "pane.send_text", Params: map[string]any{"pane_id": paneID, "text": "\x1b[200~/compact\x1b[201~"}}
	escRPC := recordedHerdrRPC{Method: "pane.send_keys", Params: map[string]any{"pane_id": paneID, "keys": []any{"esc"}}}
	enterRPC := recordedHerdrRPC{Method: "pane.send_keys", Params: map[string]any{"pane_id": paneID, "keys": []any{"enter"}}}

	runCase("torn_frame_before_palette_succeeds", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = "\n\n────────────────────────────────────────────────────────\n"
		nextAfterPasteTornScreen = claudePaletteScreen
		nextAfterEsc = claudeMainSlashPastedScreen
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = claudeMainIdleScreen
		mu.Unlock()
	}, 0, []recordedHerdrRPC{pasteRPC, escRPC, enterRPC})

	runCase("delay_0ms_succeeds", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeMainSlashPastedScreen
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = claudeMainIdleScreen
		mu.Unlock()
	}, 0, []recordedHerdrRPC{pasteRPC, escRPC, enterRPC})

	runCase("delay_600ms_succeeds", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeMainSlashPastedScreen
		nextAfterEscDelay = 600 * time.Millisecond
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = claudeMainIdleScreen
		mu.Unlock()
	}, 0, []recordedHerdrRPC{pasteRPC, escRPC, enterRPC})

	runCase("greyed_arg_hint_succeeds", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeMainSlashHintScreen
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = claudeMainIdleScreen
		mu.Unlock()
	}, 0, []recordedHerdrRPC{pasteRPC, escRPC, enterRPC})

	runCase("angle_bracket_arg_hint_succeeds", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeMainSlashAngleHintScreen
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = claudeMainIdleScreen
		mu.Unlock()
	}, 0, []recordedHerdrRPC{pasteRPC, escRPC, enterRPC})

	runCase("user_appended_text_after_escape_refuses_16_no_enter", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeMainSlashAppendedScreen
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = ""
		mu.Unlock()
	}, 16, []recordedHerdrRPC{pasteRPC, escRPC})

	runCase("box_modified_after_escape_refuses_16_no_enter", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeMainPastedScreen
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = ""
		mu.Unlock()
	}, 16, []recordedHerdrRPC{pasteRPC, escRPC})

	runCase("never_closes_refuses_16_no_enter", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = ""
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = ""
		mu.Unlock()
	}, 16, []recordedHerdrRPC{pasteRPC, escRPC})

	runCase("approval_prompt_during_wait_refuses_5_no_enter", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeQuestionScreen
		nextAfterEscDelay = 200 * time.Millisecond
		nextAfterEscStatus = "waiting"
		nextAfterEscWF = "permission prompt"
		nextAfterEnter = ""
		mu.Unlock()
	}, 5, []recordedHerdrRPC{pasteRPC, escRPC})

	runCase("question_screen_only_during_wait_refuses_16_no_enter", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeQuestionScreen
		nextAfterEscDelay = 200 * time.Millisecond
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = ""
		mu.Unlock()
	}, 16, []recordedHerdrRPC{pasteRPC, escRPC})

	runGateCase("idle_gate_delay_0ms_succeeds", "idle", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeMainSlashPastedScreen
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = claudeMainIdleScreen
		mu.Unlock()
	}, 0, []recordedHerdrRPC{pasteRPC, escRPC, enterRPC})

	runGateCase("idle_gate_delay_600ms_succeeds", "idle", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeMainSlashPastedScreen
		nextAfterEscDelay = 600 * time.Millisecond
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = claudeMainIdleScreen
		mu.Unlock()
	}, 0, []recordedHerdrRPC{pasteRPC, escRPC, enterRPC})

	runGateCase("idle_gate_busy_after_paste_refuses_5_no_escape", "idle", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterPasteStatus = "busy"
		nextAfterPasteWF = ""
		nextAfterEsc = ""
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = ""
		mu.Unlock()
	}, 5, []recordedHerdrRPC{pasteRPC})

	runCase("taken_retry_palette_reopened_no_second_escape_16", func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeMainSlashPastedScreen
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = ""
		retryAfterEnterScreen = claudePaletteScreen
		mu.Unlock()
	}, 16, []recordedHerdrRPC{pasteRPC, escRPC, enterRPC})

	runGateReadCase("taken_retry_box_changed_treated_as_taken_0", "free", 2, func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeMainSlashPastedScreen
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = ""
		retryAfterEnterScreen = claudeMainPastedScreen
		mu.Unlock()
	}, 0, []recordedHerdrRPC{pasteRPC, escRPC, enterRPC})

	runGateReadCase("taken_retry_box_cleared_treated_as_taken_0", "free", 2, func() {
		setSess("idle", "")
		mu.Lock()
		screen = claudeMainIdleSuggestionScreen
		nextAfterPaste = claudePaletteScreen
		nextAfterEsc = claudeMainSlashPastedScreen
		nextAfterEscDelay = 0
		nextAfterEscStatus = ""
		nextAfterEscWF = ""
		nextAfterEnter = ""
		retryAfterEnterScreen = claudeMainIdleScreen
		mu.Unlock()
	}, 0, []recordedHerdrRPC{pasteRPC, escRPC, enterRPC})
}
