package web

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// readPIDFiles collects all unique positive PIDs recorded across the given files.
func readPIDFiles(paths ...string) []int {
	seen := make(map[int]struct{})
	var out []int
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, tok := range strings.Fields(string(b)) {
			pid, err := strconv.Atoi(tok)
			if err != nil || pid <= 1 {
				continue
			}
			if _, ok := seen[pid]; ok {
				continue
			}
			seen[pid] = struct{}{}
			out = append(out, pid)
		}
	}
	return out
}

// collectDescendantPIDs returns pid plus any live child/descendant PIDs found
// under /proc (best effort on Linux).
func collectDescendantPIDs(roots []int) []int {
	children := make(map[int][]int)
	if entries, err := os.ReadDir("/proc"); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			pid, err := strconv.Atoi(e.Name())
			if err != nil || pid <= 1 {
				continue
			}
			statBytes, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
			if err != nil {
				continue
			}
			// Format: pid (comm) state ppid ...
			rp := bytes.LastIndexByte(statBytes, ')')
			if rp < 0 || rp+2 >= len(statBytes) {
				continue
			}
			fields := strings.Fields(string(statBytes[rp+2:]))
			if len(fields) < 2 {
				continue
			}
			ppid, err := strconv.Atoi(fields[1])
			if err != nil {
				continue
			}
			children[ppid] = append(children[ppid], pid)
		}
	}
	seen := make(map[int]struct{})
	var all []int
	queue := append([]int(nil), roots...)
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if p <= 1 {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		all = append(all, p)
		queue = append(queue, children[p]...)
	}
	return all
}

func pidAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	if _, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pid))); err == nil {
		// Treat zombie processes as already terminated.
		if statBytes, rerr := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")); rerr == nil {
			if rp := bytes.LastIndexByte(statBytes, ')'); rp >= 0 && rp+2 < len(statBytes) {
				fields := strings.Fields(string(statBytes[rp+2:]))
				if len(fields) > 0 && fields[0] == "Z" {
					return false
				}
			}
		}
		return true
	}
	return syscall.Kill(pid, 0) == nil
}

// killAndWaitPIDs kills each PID (and any direct/nested children) and waits
// briefly for all of them to exit.
func killAndWaitPIDs(pids []int, timeout time.Duration) {
	if len(pids) == 0 {
		return
	}
	self := os.Getpid()
	targets := collectDescendantPIDs(pids)
	for _, pid := range targets {
		if pid == self {
			continue
		}
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		anyAlive := false
		for _, pid := range targets {
			if pid != self && pidAlive(pid) {
				anyAlive = true
				break
			}
		}
		if !anyAlive {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Escalate to SIGKILL on any survivors (including newly spawned children).
	targets = collectDescendantPIDs(pids)
	for _, pid := range targets {
		if pid == self {
			continue
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	killDeadline := time.Now().Add(timeout)
	for time.Now().Before(killDeadline) {
		anyAlive := false
		for _, pid := range targets {
			if pid != self && pidAlive(pid) {
				anyAlive = true
				break
			}
		}
		if !anyAlive {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// findProcessesMatching returns ps lines whose command line contains needle,
// excluding the current test process and the ps command itself.
func findProcessesMatching(t *testing.T, needle string) []string {
	t.Helper()
	if needle == "" {
		return nil
	}
	out, err := exec.Command("ps", "-eo", "pid=,args=").Output()
	if err != nil {
		t.Fatalf("ps failed: %v", err)
	}
	selfStr := strconv.Itoa(os.Getpid())
	var leaked []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, needle) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] == selfStr {
			continue
		}
		if len(fields) >= 2 && (fields[1] == "ps" || strings.HasSuffix(fields[1], "/ps")) {
			continue
		}
		leaked = append(leaked, line)
	}
	return leaked
}

func assertNoLeakedProcesses(t *testing.T, needle string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var leaked []string
	for {
		leaked = findProcessesMatching(t, needle)
		if len(leaked) == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(leaked) > 0 {
		t.Fatalf("leaked processes matching %q after cleanup:\n%s", needle, strings.Join(leaked, "\n"))
	}
}

// TestFakeMuxFixtureNoLeakedProcesses verifies that fakeMuxEndHost stops all
// spawned fake tmux/herdr processes before temp directories are removed.
func TestFakeMuxFixtureNoLeakedProcesses(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("no ps")
	}
	var homeDir string
	t.Run("open_without_explicit_end", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		fx := fakeMuxEndHost(t, h, admin)
		homeDir = filepath.Dir(fx.attached)

		// Open both a tmux session and a herdr session and leave them attached
		// when the subtest ends so t.Cleanup is solely responsible for cleanup.
		r1 := admin.do("POST", "/api/sessions", map[string]any{
			"host_id": fx.hostID,
			"open":    map[string]any{"kind": "tmux", "name": "work"},
		})
		mustStatus(t, r1, 201, "open tmux session")

		r2 := admin.do("POST", "/api/sessions", map[string]any{
			"host_id": fx.hostID,
			"open":    map[string]any{"kind": "herdr", "name": "lab"},
		})
		mustStatus(t, r2, 201, "open herdr session")

		// Give fake scripts a moment to enter their sleep loop and write PIDs.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if len(readPIDFiles(filepath.Join(fx.attached, "all.pids"))) >= 2 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	})
	assertNoLeakedProcesses(t, homeDir)
}
