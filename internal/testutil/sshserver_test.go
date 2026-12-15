package testutil

import (
	"bufio"
	"bytes"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func procState(pid int) (string, bool) {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", false
	}
	rp := bytes.LastIndexByte(b, ')')
	if rp < 0 || rp+2 >= len(b) {
		return "?", true
	}
	fields := strings.Fields(string(b[rp+2:]))
	if len(fields) == 0 {
		return "?", true
	}
	return fields[0], true
}

func pidLive(pid int) bool {
	if st, ok := procState(pid); ok {
		return st != "Z" && st != "X"
	}
	return syscall.Kill(pid, 0) == nil
}

func pgidLive(pgid int) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return syscall.Kill(-pgid, 0) == nil
	}
	want := strconv.Itoa(pgid)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		rp := bytes.LastIndexByte(b, ')')
		if rp < 0 || rp+2 >= len(b) {
			continue
		}
		// Fields after ") ": state(0) ppid(1) pgrp(2) ...
		fields := strings.Fields(string(b[rp+2:]))
		if len(fields) >= 3 && fields[2] == want && fields[0] != "Z" && fields[0] != "X" {
			return true
		}
	}
	return false
}

// TestShellExecCloseKillsProcessGroup verifies that closing an SSHServer kills
// the entire process group (outer sh and nested child processes) spawned by
// ShellExec, even when ShellExec is wrapped in a custom HandleExec callback.
func TestShellExecCloseKillsProcessGroup(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	home := t.TempDir()
	srv := StartSSHServer(t, "alice", "alice-pass", home)
	shell := ShellExec(home, func(string) bool { return true })
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		return shell(cmd)
	})

	client, err := ssh.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.Addr.Port)), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("ssh dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	stdout, err := sess.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	// Spawn an inner sh and a grandchild sleep in the same process group, report
	// outer PID (= PGID), inner sh PID, and grandchild sleep PID, then block.
	if err := sess.Start(`outer=$$; sh -c 'sleep 60 & child=$!; printf "%d %d %d\n" "$1" $$ "$child"; wait' _ "$outer"`); err != nil {
		t.Fatalf("start remote cmd: %v", err)
	}

	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		line, rerr := bufio.NewReader(stdout).ReadString('\n')
		if rerr != nil {
			errCh <- rerr
			return
		}
		lineCh <- strings.TrimSpace(line)
	}()

	var line string
	select {
	case line = <-lineCh:
	case rerr := <-errCh:
		t.Fatalf("reading pids: %v", rerr)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for spawned command pids")
	}

	fields := strings.Fields(line)
	if len(fields) != 3 {
		t.Fatalf("unexpected pid line %q", line)
	}
	outerPID, err1 := strconv.Atoi(fields[0])
	innerPID, err2 := strconv.Atoi(fields[1])
	childPID, err3 := strconv.Atoi(fields[2])
	if err1 != nil || err2 != nil || err3 != nil || outerPID <= 1 || innerPID <= 1 || childPID <= 1 {
		t.Fatalf("invalid pids in %q", line)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-outerPID, syscall.SIGKILL)
		_ = syscall.Kill(innerPID, syscall.SIGKILL)
		_ = syscall.Kill(childPID, syscall.SIGKILL)
	})

	// Confirm the nested processes are alive before closing the server.
	if err := syscall.Kill(innerPID, 0); err != nil {
		t.Fatalf("inner pid %d not alive before Close: %v", innerPID, err)
	}
	if err := syscall.Kill(childPID, 0); err != nil {
		t.Fatalf("child pid %d not alive before Close: %v", childPID, err)
	}

	srv.Close()

	// Outer sh, inner sh, grandchild, and entire process group must be non-live once Close returns.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !pidLive(outerPID) && !pidLive(innerPID) && !pidLive(childPID) && !pgidLive(outerPID) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	s1, _ := procState(outerPID)
	s2, _ := procState(innerPID)
	s3, _ := procState(childPID)
	t.Fatalf("survived SSHServer.Close: outer %d (state=%q), inner %d (state=%q), child %d (state=%q), pgidLive=%v",
		outerPID, s1, innerPID, s2, childPID, s3, pgidLive(outerPID))
}
