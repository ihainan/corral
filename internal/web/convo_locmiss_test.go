package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/agent"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
)

type captureLogRecord struct {
	Level slog.Level
	Msg   string
	Attrs map[string]string
	Raw   string
}

type captureSlogHandler struct {
	mu      sync.Mutex
	records []captureLogRecord
}

func (h *captureSlogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureSlogHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]string{}
	var buf bytes.Buffer
	buf.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		val := fmt.Sprint(a.Value.Any())
		attrs[a.Key] = val
		fmt.Fprintf(&buf, " %s=%s", a.Key, val)
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, captureLogRecord{
		Level: r.Level,
		Msg:   r.Message,
		Attrs: attrs,
		Raw:   buf.String(),
	})
	h.mu.Unlock()
	return nil
}

func (h *captureSlogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureSlogHandler) WithGroup(string) slog.Handler      { return h }

func (h *captureSlogHandler) snapshot() []captureLogRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]captureLogRecord, len(h.records))
	copy(out, h.records)
	return out
}

// spawnFakeClaudeWithSubprocesses starts a real process tree:
//
//	herdr (sh symlink) -> sh (shellPID) -> fake claude (claudePID)
//	                                          ├─ bash child (bashPID)
//	                                          └─ monitor child (monitorPID)
//
// mimicking Claude Code running a foreground/background shell command and a
// background Monitor subprocess in the same herdr pane.
func spawnFakeClaudeWithSubprocesses(t *testing.T, workDir, home, pane, socket string) (shellPID, claudePID, bashPID, monitorPID int, claudeStart string) {
	t.Helper()
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		bashPath = shPath
	}
	binDir := t.TempDir()
	herdrBin := filepath.Join(binDir, "herdr")
	if err := os.Symlink(shPath, herdrBin); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(binDir, "pids.txt")

	claudeScript := fmt.Sprintf(`
echo "claude=$$" >> %s
%s -c 'exec sleep 60' &
echo "bash=$!" >> %s
sh -c 'exec sleep 60' &
echo "monitor=$!" >> %s
echo "done" >> %s
wait
`, strconv.Quote(pidFile), shellSingleQuote(bashPath), strconv.Quote(pidFile), strconv.Quote(pidFile), strconv.Quote(pidFile))

	shellScript := fmt.Sprintf(`
export HERDR_PANE_ID=%s
export HERDR_SOCKET_PATH=%s
echo "shell=$$" > %s
%s -c %s &
wait
`, shellSingleQuote(pane), shellSingleQuote(socket), strconv.Quote(pidFile), shellSingleQuote(shPath), shellSingleQuote(claudeScript))

	outer := exec.Command(herdrBin, "-c", shPath+" -c "+shellSingleQuote(shellScript)+" & wait")
	outer.Dir = workDir
	outer.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home}
	if err := outer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, p := range []int{bashPID, monitorPID, claudePID, shellPID} {
			if p > 0 {
				if pr, err := os.FindProcess(p); err == nil {
					_ = pr.Kill()
				}
			}
		}
		_ = outer.Process.Kill()
		_ = outer.Wait()
	})

	for i := 0; i < 150; i++ {
		if b, err := os.ReadFile(pidFile); err == nil && strings.Contains(string(b), "done\n") {
			for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
				k, v, ok := strings.Cut(line, "=")
				if !ok {
					continue
				}
				n, _ := strconv.Atoi(v)
				switch k {
				case "shell":
					shellPID = n
				case "claude":
					claudePID = n
				case "bash":
					bashPID = n
				case "monitor":
					monitorPID = n
				}
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if shellPID <= 0 || claudePID <= 0 || bashPID <= 0 || monitorPID <= 0 {
		t.Fatalf("failed to spawn fake claude tree: shell=%d claude=%d bash=%d monitor=%d", shellPID, claudePID, bashPID, monitorPID)
	}
	for try := 0; try < 100 && claudeStart == ""; try++ {
		if b, err := os.ReadFile("/proc/" + strconv.Itoa(claudePID) + "/stat"); err == nil {
			if j := strings.LastIndex(string(b), ") "); j >= 0 {
				if f := strings.Fields(string(b)[j+2:]); len(f) > 19 {
					claudeStart = f[19]
				}
			}
		}
		if claudeStart == "" {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if claudeStart == "" {
		t.Fatalf("could not read /proc/%d/stat", claudePID)
	}
	return shellPID, claudePID, bashPID, monitorPID, claudeStart
}

// TestClaudeLocateSubprocessTreeBashAndMonitor verifies how locate handles a
// running Claude Code with child bash and background monitor subprocesses:
//  1. When herdr pane.process_info reports the child bash/monitor PID(s) as
//     foreground (not claude itself), both the shell script and corrald Locator
//     still discover claude via the shellPID subtree.
//  2. When a short-lived bash child exits between pane.process_info and
//     locateTree, fast locate emits fast_incomplete=1 (falling back to full
//     scan), and a full scan still picks claude.
//  3. When sessions/<pid>.json is mid-rewrite (0 bytes), both fast and full
//     scans miss claude (reproducing the transient p == nil path); once
//     restored, full scan finds claude again.
func TestClaudeLocateSubprocessTreeBashAndMonitor(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	home := t.TempDir()
	work := filepath.Join(home, "work")
	sessDir := filepath.Join(home, ".claude", "sessions")
	projDir := filepath.Join(home, ".claude", "projects", "-work")
	for _, d := range []string{work, sessDir, projDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sock := "/run/herdr.sock"
	shellPID, claudePID, bashPID, monitorPID, claudeStart := spawnFakeClaudeWithSubprocesses(t, work, home, "w1:p1", sock)

	logPath := filepath.Join(projDir, sidA+".jsonl")
	if err := os.WriteFile(logPath, []byte(`{"type":"user"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sessFile := filepath.Join(sessDir, strconv.Itoa(claudePID)+".json")
	validSessJSON := []byte(`{"pid":` + strconv.Itoa(claudePID) + `,"sessionId":"` + sidA + `","procStart":"` + claudeStart + `","status":"busy"}`)
	if err := os.WriteFile(sessFile, validSessJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. herdr pane.process_info reports ONLY the child bash (and/or monitor)
	// in ForegroundProcesses — not claude itself.
	pi := &herdr.PaneProcessInfoResult{
		PaneID:   "w1:p1",
		ShellPID: shellPID,
		ForegroundProcesses: []herdr.ProcessEntry{
			{PID: bashPID, Name: "bash"},
			{PID: monitorPID, Name: "sleep"},
		},
	}
	hp := herdr.Pane{ID: "w1:p1", Agent: "claude", AgentStatus: herdr.StatusWorking}
	plan := planHerdrFastLocate(pi, "w1:p1", hp, true)
	if plan.mode != herdrFastPIDs || plan.shellPID != shellPID {
		t.Fatalf("planHerdrFastLocate = %+v, want herdrFastPIDs with shellPID=%d", plan, shellPID)
	}

	// Shell fast-locate script must find claude inside the shellPID subtree.
	cFast := exec.Command(sh, "-c", convoLocatePidsCommand(plan.shellPID, plan.pids))
	cFast.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	fastOut, err := cFast.Output()
	if err != nil {
		t.Fatalf("convoLocatePidsCommand failed: %v", err)
	}
	fastLoc := parseConvoLocate(string(fastOut))
	if fastLoc.fastIncomplete {
		t.Fatalf("fast tree locate with bash+monitor children unexpectedly fastIncomplete: %+v", fastLoc)
	}
	if p, ok := fastLocateAccept(fastLoc, "w1:p1", sock, ""); !ok || p == nil || p.pid != int64(claudePID) {
		t.Fatalf("shell fastLocateAccept(bash+monitor fg) = (%+v, %v), want claude pid %d", p, ok, claudePID)
	}

	// Corrald Go Locator fast-locate must also find claude identically.
	loc, err := agent.NewLocator(agent.LocatorOptions{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	corraldFastOut := loc.Locate(context.Background(), proto.AgentLocateParams{
		Mode:     "herdr",
		ShellPID: plan.shellPID,
		PIDs:     plan.pids,
	})
	corraldFastLoc := parseConvoLocate(string(corraldFastOut))
	if corraldFastLoc.fastIncomplete {
		t.Fatalf("corrald fast tree locate with bash+monitor children unexpectedly fastIncomplete: %+v", corraldFastLoc)
	}
	if p, ok := fastLocateAccept(corraldFastLoc, "w1:p1", sock, ""); !ok || p == nil || p.pid != int64(claudePID) {
		t.Fatalf("corrald fastLocateAccept(bash+monitor fg) = (%+v, %v), want claude pid %d", p, ok, claudePID)
	}

	// 2. Short-lived bash child exits between pane.process_info and locateTree:
	// fast path marks fast_incomplete=1 (so locateScan falls back to full scan),
	// and full scan still picks claude.
	if pr, err := os.FindProcess(bashPID); err == nil {
		_ = pr.Kill()
	}
	for i := 0; i < 100; i++ {
		if _, err := os.Stat("/proc/" + strconv.Itoa(bashPID)); err != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	staleFastOut := loc.Locate(context.Background(), proto.AgentLocateParams{
		Mode:     "herdr",
		ShellPID: plan.shellPID,
		PIDs:     plan.pids, // still contains exited bashPID
	})
	staleFastLoc := parseConvoLocate(string(staleFastOut))
	if !staleFastLoc.fastIncomplete {
		t.Fatalf("exited fg bash PID should trigger fast_incomplete=1, got %+v", staleFastLoc)
	}
	if _, ok := fastLocateAccept(staleFastLoc, "w1:p1", sock, ""); ok {
		t.Fatal("fastLocateAccept must reject fast_incomplete scan so full scan runs")
	}
	fullOut := loc.Locate(context.Background(), proto.AgentLocateParams{Mode: "herdr"})
	fullLoc := parseConvoLocate(string(fullOut))
	if p := pickConvoProc(fullLoc.procs, "herdr", "w1:p1", sock, "", "", ""); p == nil || p.pid != int64(claudePID) {
		t.Fatalf("full scan after bash exit picked %+v, want claude pid %d", p, claudePID)
	}

	// 3. Repro: transient 0-byte sessions/<pid>.json rewrite causes both fast
	// and full scans to miss the live claude process (p == nil); once the file
	// is written back, full scan finds claude again.
	if err := os.WriteFile(sessFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	truncFull := parseConvoLocate(string(loc.Locate(context.Background(), proto.AgentLocateParams{Mode: "herdr"})))
	if p := pickConvoProc(truncFull.procs, "herdr", "w1:p1", sock, "", "", ""); p != nil {
		t.Fatalf("expected p == nil during 0-byte session file rewrite, got %+v", p)
	}
	if err := os.WriteFile(sessFile, validSessJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	recoveredFull := parseConvoLocate(string(loc.Locate(context.Background(), proto.AgentLocateParams{Mode: "herdr"})))
	if p := pickConvoProc(recoveredFull.procs, "herdr", "w1:p1", sock, "", "", ""); p == nil || p.pid != int64(claudePID) {
		t.Fatalf("full scan after session file rewrite completed picked %+v, want claude pid %d", p, claudePID)
	}

	// 4. Repro: pane moved (HERDR_PANE_ID mismatch) or broken ancestor chain
	// (no herdr ancestor) yields p == nil in pickConvoProc.
	if p := pickConvoProc(recoveredFull.procs, "herdr", "w2:p9", sock, "", "", ""); p != nil {
		t.Fatalf("mismatched pane ID should return nil, got %+v", p)
	}
	orphaned := append([]convoProc(nil), recoveredFull.procs...)
	for i := range orphaned {
		orphaned[i].anc = []convoAnc{{pid: int64(shellPID), comm: "sh"}}
	}
	if p := pickConvoProc(orphaned, "herdr", "w1:p1", sock, "", "", ""); p != nil {
		t.Fatalf("process without herdr ancestor should return nil, got %+v", p)
	}
}

// TestHerdrClaudeActiveRescanRecovers verifies that when herdr reports Claude
// Code as working/blocked/done and the initial (shared cached) scan misses the
// process, locateScan immediately runs an uncached full rescan and succeeds
// when the rescan finds the process.
func TestHerdrClaudeActiveRescanRecovers(t *testing.T) {
	for _, status := range []string{herdr.StatusWorking, herdr.StatusBlocked, herdr.StatusDone} {
		t.Run(status, func(t *testing.T) {
			h := newHarness(t)
			capLog := &captureSlogHandler{}
			h.srv.log = slog.New(capLog)
			admin := h.admin()
			hd := newFakeHerdr(t)
			hd.setSnapshot(
				[]any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": status, "cwd": "/work"}},
				[]any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": status, "cwd": "/work"}},
			)
			hd.procInfo = map[string]herdr.PaneProcessInfoResult{
				"w1:p1": {
					PaneID:   "w1:p1",
					ShellPID: 50,
					ForegroundProcesses: []herdr.ProcessEntry{
						{PID: 201, Name: "bash", Argv: []string{"bash", "-c", "SECRET_ARG=1"}, Cmdline: "bash -c SECRET_ARG=1"},
					},
				},
			}

			sftpRoot := t.TempDir()
			logRel := filepath.Join("home", "u", ".claude", "projects", "-w", sidA+".jsonl")
			logAbs := filepath.Join(sftpRoot, logRel)
			if err := os.MkdirAll(filepath.Dir(logAbs), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(logAbs, []byte(`{"type":"user","uuid":"u1","timestamp":"2026-11-30T12:00:00Z","message":{"role":"user","content":"hi"}}`+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			fullFoundOut := convoRec(
				"pid=100", "start=500", "fg=1", "procstart=500", "sid="+sidA,
				"log="+logAbs,
				"anc=50:zsh,40:herdr,", "agent=claude",
				"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hd.path,
			)

			var fullCalls atomic.Int32
			sessID := herdrExecEnv(t, h, admin, hd, sftpRoot, func(cmd string) func(ssh.Channel) {
				if strings.Contains(cmd, "'tree:50:201'") {
					// Simulate short-lived bash exiting so fast locate falls back to full scan.
					return sshExecReply("fast_incomplete=1\x00", 0)
				}
				if strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
					fullCalls.Add(1)
					return sshExecReply(fullFoundOut, 0)
				}
				return nil
			})
			eventually(t, "herdr pane snapshot ready", func() bool {
				p, ok := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
				return ok && p.Agent == "claude" && p.AgentStatus == status
			})

			// Seed a fresh (<5s) stale shared scan in convoScans with NO claude process.
			fullCmd := convoLocateCommand("herdr", "", "")
			staleAt := time.Now().Add(-1500 * time.Millisecond)
			stale := &convoScan{done: make(chan struct{}), out: []byte("hostnow=1700000000\x00"), at: staleAt, began: staleAt}
			close(stale.done)
			h.srv.convoScans.mu.Lock()
			if h.srv.convoScans.m == nil {
				h.srv.convoScans.m = map[string]*convoScan{}
			}
			h.srv.convoScans.m[sessID+"\x00"+fullCmd] = stale
			h.srv.convoScans.mu.Unlock()

			r := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane=w1:p1&gen=0&rev=0", nil)
			mustStatus(t, r, 200, "conversation rescan recovery")
			var ans convoAnswer
			if err := json.Unmarshal([]byte(r.Body), &ans); err != nil {
				t.Fatalf("decode answer: %v (body=%s)", err, r.Body)
			}
			if !ans.Available || ans.Reason != "" || ans.Bind == nil || ans.Bind.PID != 100 {
				t.Fatalf("expected recovered conversation bind pid=100, got available=%v reason=%q bind=%+v", ans.Available, ans.Reason, ans.Bind)
			}
			if fullCalls.Load() != 1 {
				t.Fatalf("expected exactly 1 uncached full rescan call, got %d", fullCalls.Load())
			}

			recs := capLog.snapshot()
			if len(recs) != 1 || recs[0].Level != slog.LevelWarn {
				t.Fatalf("expected 1 WARN log, got %+v", recs)
			}
			if recs[0].Attrs["scan_mode"] != "shared" || recs[0].Attrs["rescan"] != "recovered" || recs[0].Attrs["pane"] != "w1:p1" || recs[0].Attrs["session"] != sessID {
				t.Fatalf("unexpected WARN attrs: %+v", recs[0].Attrs)
			}
			if strings.Contains(recs[0].Raw, "SECRET_ARG") || strings.Contains(recs[0].Raw, "-c") {
				t.Fatalf("WARN log leaked cmdline/args: %s", recs[0].Raw)
			}
		})
	}
}

// TestHerdrClaudeActiveRescanStillMissingReturnsLocating verifies that when
// herdr reports working/blocked/done and the uncached full scan finds no
// process, the API returns reason="locating" (never "no_agent"), honors the 3s
// locating TTL and 10s forced-rescan cooldown, and recovers once the process
// appears after cooldown.
func TestHerdrClaudeActiveRescanStillMissingReturnsLocating(t *testing.T) {
	h := newHarness(t)
	now := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	h.srv.setLocateClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work"}},
		[]any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work"}},
	)
	hd.procInfo = map[string]herdr.PaneProcessInfoResult{
		"w1:p1": {
			PaneID:              "w1:p1",
			ShellPID:            50,
			ForegroundProcesses: []herdr.ProcessEntry{{PID: 201, Name: "bash"}},
		},
	}

	sftpRoot := t.TempDir()
	logRel := filepath.Join("home", "u", ".claude", "projects", "-w", sidA+".jsonl")
	logAbs := filepath.Join(sftpRoot, logRel)
	if err := os.MkdirAll(filepath.Dir(logAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logAbs, []byte(`{"type":"user","uuid":"u1","timestamp":"2026-11-30T12:00:00Z","message":{"role":"user","content":"hi"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fullFoundOut := convoRec(
		"pid=100", "start=500", "fg=1", "procstart=500", "sid="+sidA,
		"log="+logAbs,
		"anc=50:zsh,40:herdr,", "agent=claude",
		"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hd.path,
	)

	var allowFind atomic.Bool
	var fullCalls atomic.Int32
	sessID := herdrExecEnv(t, h, admin, hd, sftpRoot, func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "'tree:50:201'") {
			return sshExecReply("fast_incomplete=1\x00", 0)
		}
		if strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
			fullCalls.Add(1)
			if allowFind.Load() {
				return sshExecReply(fullFoundOut, 0)
			}
			return sshExecReply("hostnow=1700000000\x00", 0)
		}
		return nil
	})
	eventually(t, "herdr pane snapshot ready", func() bool {
		p, ok := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
		return ok && p.Agent == "claude" && p.AgentStatus == herdr.StatusWorking
	})

	// First request: cold cache runs 1 uncached full scan (no redundant 2nd scan) -> reason="locating".
	r1 := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane=w1:p1&gen=0&rev=0", nil)
	mustStatus(t, r1, 200, "conversation locating")
	var ans1 convoAnswer
	if err := json.Unmarshal([]byte(r1.Body), &ans1); err != nil {
		t.Fatal(err)
	}
	if ans1.Available || ans1.Reason != convoLocating {
		t.Fatalf("first poll: got available=%v reason=%q, want available=false reason=%q", ans1.Available, ans1.Reason, convoLocating)
	}
	if fullCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 uncached full scan on first miss, got %d", fullCalls.Load())
	}

	// Within 3s locating TTL: returns cached locating without scanning.
	advance(2 * time.Second)
	rMid := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane=w1:p1&gen=0&rev=0", nil)
	mustStatus(t, rMid, 200, "conversation cached locating")
	if fullCalls.Load() != 1 {
		t.Fatalf("expected 0 extra full scans within 3s locating TTL, got %d total", fullCalls.Load())
	}

	// After 10s forced-rescan cooldown, the process appears -> next poll scans and recovers.
	allowFind.Store(true)
	advance(9 * time.Second) // total 11s
	r2 := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane=w1:p1&gen=0&rev=0", nil)
	mustStatus(t, r2, 200, "conversation recover after locating")
	var ans2 convoAnswer
	if err := json.Unmarshal([]byte(r2.Body), &ans2); err != nil {
		t.Fatal(err)
	}
	if !ans2.Available || ans2.Reason != "" || ans2.Bind == nil || ans2.Bind.PID != 100 {
		t.Fatalf("recovery poll: expected pid=100, got available=%v reason=%q bind=%+v", ans2.Available, ans2.Reason, ans2.Bind)
	}
}

// TestHerdrClaudeLocatingThrottleAndNotFoundRecovery verifies:
//  1. Across 10 consecutive 2-second polls while Claude stays missing, full
//     scans are rate-limited to at most 2 (10s per-pane cooldown + 3s locating TTL).
//  2. Staying continuously in locating for >= 60s escalates to reason="not_found".
//  3. In not_found, normal 10s TTL applies (no scans within 10s), and once the
//     process appears on a later scan, the conversation recovers normally.
func TestHerdrClaudeLocatingThrottleAndNotFoundRecovery(t *testing.T) {
	h := newHarness(t)
	now := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	h.srv.setLocateClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work"}},
		[]any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work"}},
	)
	hd.procInfo = map[string]herdr.PaneProcessInfoResult{
		"w1:p1": {
			PaneID:              "w1:p1",
			ShellPID:            50,
			ForegroundProcesses: []herdr.ProcessEntry{{PID: 201, Name: "bash"}},
		},
	}

	sftpRoot := t.TempDir()
	logRel := filepath.Join("home", "u", ".claude", "projects", "-w", sidA+".jsonl")
	logAbs := filepath.Join(sftpRoot, logRel)
	if err := os.MkdirAll(filepath.Dir(logAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logAbs, []byte(`{"type":"user","uuid":"u1","timestamp":"2026-11-30T12:00:00Z","message":{"role":"user","content":"hi"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fullFoundOut := convoRec(
		"pid=100", "start=500", "fg=1", "procstart=500", "sid="+sidA,
		"log="+logAbs,
		"anc=50:zsh,40:herdr,", "agent=claude",
		"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hd.path,
	)

	var allowFind atomic.Bool
	var fullCalls atomic.Int32
	sessID := herdrExecEnv(t, h, admin, hd, sftpRoot, func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "'tree:50:201'") {
			return sshExecReply("fast_incomplete=1\x00", 0)
		}
		if strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
			fullCalls.Add(1)
			if allowFind.Load() {
				return sshExecReply(fullFoundOut, 0)
			}
			return sshExecReply("hostnow=1700000000\x00", 0)
		}
		return nil
	})
	eventually(t, "herdr pane snapshot ready", func() bool {
		p, ok := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
		return ok && p.Agent == "claude" && p.AgentStatus == herdr.StatusWorking
	})

	// Seed a stale shared scan from 1s earlier so Poll 1 exercises the forced uncached rescan path.
	fullCmd := convoLocateCommand("herdr", "", "")
	staleAt := now.Add(-time.Second)
	stale := &convoScan{done: make(chan struct{}), out: []byte("hostnow=1700000000\x00"), at: staleAt, began: staleAt}
	close(stale.done)
	h.srv.convoScans.mu.Lock()
	if h.srv.convoScans.m == nil {
		h.srv.convoScans.m = map[string]*convoScan{}
	}
	h.srv.convoScans.m[sessID+"\x00"+fullCmd] = stale
	h.srv.convoScans.mu.Unlock()

	poll := func(label string) convoAnswer {
		t.Helper()
		r := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane=w1:p1&gen=0&rev=0", nil)
		mustStatus(t, r, 200, label)
		var ans convoAnswer
		if err := json.Unmarshal([]byte(r.Body), &ans); err != nil {
			t.Fatalf("%s: decode: %v", label, err)
		}
		return ans
	}

	// 1. 10 consecutive polls spaced 2 seconds apart (T=0..18s): full scans must be <= 2.
	for i := 0; i < 10; i++ {
		if i > 0 {
			advance(2 * time.Second)
		}
		ans := poll(fmt.Sprintf("poll %d", i+1))
		if ans.Available || ans.Reason != convoLocating {
			t.Fatalf("poll %d: got available=%v reason=%q, want locating", i+1, ans.Available, ans.Reason)
		}
	}
	if got := fullCalls.Load(); got > 2 || got < 1 {
		t.Fatalf("10 consecutive polls ran %d full scans, want 1..2", got)
	}

	// 2. Advance to T=61s (>= 60s continuous locating): transitions to reason="not_found".
	advance(43 * time.Second) // 18s + 43s = 61s
	ansNF := poll("poll after 60s")
	if ansNF.Available || ansNF.Reason != convoNotFound {
		t.Fatalf("after 60s: got available=%v reason=%q, want %q", ansNF.Available, ansNF.Reason, convoNotFound)
	}

	// 3. Within normal 10s TTL after not_found, no new full scan runs.
	callsAtNF := fullCalls.Load()
	advance(5 * time.Second) // T=66s
	ansNF2 := poll("poll within not_found TTL")
	if ansNF2.Available || ansNF2.Reason != convoNotFound {
		t.Fatalf("within not_found TTL: got available=%v reason=%q, want %q", ansNF2.Available, ansNF2.Reason, convoNotFound)
	}
	if fullCalls.Load() != callsAtNF {
		t.Fatalf("expected 0 extra full scans within not_found 10s TTL, got +%d", fullCalls.Load()-callsAtNF)
	}

	// 4. Process reappears and normal 10s TTL expires -> recovers cleanly.
	allowFind.Store(true)
	advance(6 * time.Second) // T=72s (11s since not_found scan at T=61s)
	ansRec := poll("poll recover from not_found")
	if !ansRec.Available || ansRec.Reason != "" || ansRec.Bind == nil || ansRec.Bind.PID != 100 {
		t.Fatalf("recovery from not_found: got available=%v reason=%q bind=%+v, want pid=100", ansRec.Available, ansRec.Reason, ansRec.Bind)
	}
}

// TestLocateThrottlePrunesExpired verifies per-host isolation, 10s cooldown,
// and expired-entry cleanup in locateThrottle.
func TestLocateThrottlePrunesExpired(t *testing.T) {
	now := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	th := &locateThrottle{now: func() time.Time { return now }}
	for i := 0; i < 260; i++ {
		if !th.allow(fmt.Sprintf("host-%d", i)) {
			t.Fatalf("host %d should be allowed initially", i)
		}
	}
	if th.allow("host-0") {
		t.Fatal("same host should be rate-limited within 10s")
	}
	if !th.limited("host-0") {
		t.Fatal("limited should report true within 10s")
	}
	now = now.Add(convoForceRescanInterval)
	if th.limited("host-0") {
		t.Fatal("limited should report false after 10s")
	}
	if !th.allow("host-new") {
		t.Fatal("new host after expiry should be allowed")
	}
	th.mu.Lock()
	n := len(th.last)
	th.mu.Unlock()
	if n != 1 {
		t.Fatalf("expired entries should have been pruned, remaining=%d", n)
	}
}

// TestHerdrFivePanesConcurrentLocatingCoalescesScans verifies P1:
// 5 active Claude panes in the same session concurrently missing over 10s of
// polling coalesce onto shared scans and stay <= 2 total full host scans.
func TestHerdrFivePanesConcurrentLocatingCoalescesScans(t *testing.T) {
	h := newHarness(t)
	now := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	h.srv.setLocateClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	admin := h.admin()
	hd := newFakeHerdr(t)
	panes := []string{"w1:p1", "w1:p2", "w1:p3", "w1:p4", "w1:p5"}
	var snapList []any
	hd.procInfo = map[string]herdr.PaneProcessInfoResult{}
	for i, pid := range panes {
		snapList = append(snapList, map[string]any{
			"pane_id": pid, "tab_id": "t1", "workspace_id": "w1",
			"agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work",
		})
		hd.procInfo[pid] = herdr.PaneProcessInfoResult{
			PaneID:              pid,
			ShellPID:            50 + i,
			ForegroundProcesses: []herdr.ProcessEntry{{PID: 200 + i, Name: "bash"}},
		}
	}
	hd.setSnapshot(snapList, snapList)

	var fullCalls atomic.Int32
	sessID := herdrExecEnv(t, h, admin, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "'tree:") {
			return sshExecReply("fast_incomplete=1\x00", 0)
		}
		if strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
			return func(ch ssh.Channel) {
				fullCalls.Add(1)
				time.Sleep(25 * time.Millisecond)
				sshExecReply("hostnow=1700000000\x00", 0)(ch)
			}
		}
		return nil
	})
	eventually(t, "all 5 herdr panes ready", func() bool {
		for _, pid := range panes {
			p, ok := h.srv.herdrSocks.paneOf(sessID, pid)
			if !ok || p.Agent != "claude" || p.AgentStatus != herdr.StatusWorking {
				return false
			}
		}
		return true
	})

	// Seed a stale shared scan from 1s ago so all 5 panes enter the forced-rescan
	// path concurrently on the first wave.
	sess, err := h.terms.Get(1, sessID)
	if err != nil {
		t.Fatal(err)
	}
	fullCmd := convoLocateCommand("herdr", "", "")
	staleAt := now.Add(-time.Second)
	stale := &convoScan{done: make(chan struct{}), out: []byte("hostnow=1700000000\x00"), at: staleAt, began: staleAt}
	close(stale.done)
	h.srv.convoScans.mu.Lock()
	if h.srv.convoScans.m == nil {
		h.srv.convoScans.m = map[string]*convoScan{}
	}
	h.srv.convoScans.m["host:"+convoClaimHostKey(sess)+"\x00"+fullCmd] = stale
	h.srv.convoScans.mu.Unlock()

	// Poll all 5 panes concurrently every 2s across 10s (T=0, 2, 4, 6, 8, 10s -> 30 requests).
	for wave := 0; wave <= 5; wave++ {
		if wave > 0 {
			advance(2 * time.Second)
		}
		var wg sync.WaitGroup
		errs := make(chan error, len(panes))
		for _, pid := range panes {
			wg.Add(1)
			go func(pane string) {
				defer wg.Done()
				r := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane="+pane+"&gen=0&rev=0", nil)
				if r.Status != 200 {
					errs <- fmt.Errorf("wave %d pane %s: status=%d body=%s", wave, pane, r.Status, r.Body)
					return
				}
				var ans convoAnswer
				if err := json.Unmarshal([]byte(r.Body), &ans); err != nil {
					errs <- fmt.Errorf("wave %d pane %s: decode: %v", wave, pane, err)
					return
				}
				if ans.Available || ans.Reason != convoLocating {
					errs <- fmt.Errorf("wave %d pane %s: got available=%v reason=%q, want locating", wave, pane, ans.Available, ans.Reason)
				}
			}(pid)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	}
	if got := fullCalls.Load(); got > 2 || got < 1 {
		t.Fatalf("5 panes polling concurrently over 10s ran %d full scans, want 1..2", got)
	}
}

// TestHerdrTwoSessionsSameHostCoalescesScans verifies P1:
// two separate herdr sessions connected to the same host share both the
// host-level full scan cache and the 10s forced-rescan throttle (total full
// scans <= 2 over 10s of concurrent polling).
func TestHerdrTwoSessionsSameHostCoalescesScans(t *testing.T) {
	h := newHarness(t)
	now := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	h.srv.setLocateClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	admin := h.admin()
	hd := newFakeHerdr(t)
	paneSnap := []any{map[string]any{
		"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1",
		"agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work",
	}}
	hd.setSnapshot(paneSnap, paneSnap)
	hd.procInfo = map[string]herdr.PaneProcessInfoResult{
		"w1:p1": {
			PaneID:              "w1:p1",
			ShellPID:            50,
			ForegroundProcesses: []herdr.ProcessEntry{{PID: 201, Name: "bash"}},
		},
	}

	var fullCalls atomic.Int32
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if cmd == herdr.KeysCommand {
			return noHerdrConfig
		}
		if cmd == herdr.DiscoverCommand {
			return func(ch ssh.Channel) {
				b, _ := json.Marshal(map[string]any{"sessions": []any{
					map[string]any{"name": "s1", "default": true, "running": true, "socket_path": hd.path},
					map[string]any{"name": "s2", "default": false, "running": true, "socket_path": hd.path},
				}})
				_, _ = ch.Write(b)
				_ = ch.CloseWrite()
				time.Sleep(25 * time.Millisecond)
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		if strings.Contains(cmd, "'tree:") {
			return sshExecReply("fast_incomplete=1\x00", 0)
		}
		if strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
			return func(ch ssh.Channel) {
				fullCalls.Add(1)
				time.Sleep(25 * time.Millisecond)
				sshExecReply("hostnow=1700000000\x00", 0)(ch)
			}
		}
		return nil
	})
	rHost := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box-shared", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "herdr",
	})
	mustStatus(t, rHost, 201, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	rS1 := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "herdr", "name": "s1"}})
	mustStatus(t, rS1, 201, "open herdr session 1")
	sessID1 := rS1.json()["id"].(string)

	rS2 := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "herdr", "name": "s2"}})
	mustStatus(t, rS2, 201, "open herdr session 2")
	sessID2 := rS2.json()["id"].(string)
	if sessID1 == sessID2 {
		t.Fatalf("expected two distinct sessions, got same id %q", sessID1)
	}

	for _, id := range []string{sessID1, sessID2} {
		eventually(t, "herdr session "+id+" ready", func() bool {
			if h.srv.herdrSocks.get(id) != hd.path {
				return false
			}
			p, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
			return ok && p.Agent == "claude" && p.AgentStatus == herdr.StatusWorking
		})
	}

	// Verify both sessions map to the same hostKey.
	s1, err := h.terms.Get(1, sessID1)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := h.terms.Get(1, sessID2)
	if err != nil {
		t.Fatal(err)
	}
	if convoClaimHostKey(s1) != convoClaimHostKey(s2) {
		t.Fatalf("expected identical hostKey for both sessions: %q vs %q", convoClaimHostKey(s1), convoClaimHostKey(s2))
	}

	// Seed a stale shared scan from 1s ago so both sessions miss and trigger
	// forced rescan concurrently on wave 0.
	fullCmd := convoLocateCommand("herdr", "", "")
	staleAt := now.Add(-time.Second)
	stale := &convoScan{done: make(chan struct{}), out: []byte("hostnow=1700000000\x00"), at: staleAt, began: staleAt}
	close(stale.done)
	h.srv.convoScans.mu.Lock()
	if h.srv.convoScans.m == nil {
		h.srv.convoScans.m = map[string]*convoScan{}
	}
	h.srv.convoScans.m["host:"+convoClaimHostKey(s1)+"\x00"+fullCmd] = stale
	h.srv.convoScans.mu.Unlock()

	// Poll both sessions concurrently across 10s (T=0, 2, 4, 6, 8, 10s).
	for wave := 0; wave <= 5; wave++ {
		if wave > 0 {
			advance(2 * time.Second)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for _, id := range []string{sessID1, sessID2} {
			wg.Add(1)
			go func(sid string) {
				defer wg.Done()
				r := admin.do("GET", "/api/sessions/"+sid+"/conversation?pane=w1:p1&gen=0&rev=0", nil)
				if r.Status != 200 {
					errs <- fmt.Errorf("wave %d sess %s: status=%d body=%s", wave, sid, r.Status, r.Body)
					return
				}
				var ans convoAnswer
				if err := json.Unmarshal([]byte(r.Body), &ans); err != nil {
					errs <- fmt.Errorf("wave %d sess %s: decode: %v", wave, sid, err)
					return
				}
				if ans.Available || ans.Reason != convoLocating {
					errs <- fmt.Errorf("wave %d sess %s: got available=%v reason=%q, want locating", wave, sid, ans.Available, ans.Reason)
				}
			}(id)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	}
	if got := fullCalls.Load(); got > 2 || got < 1 {
		t.Fatalf("2 sessions on same host polling concurrently over 10s ran %d full scans, want 1..2", got)
	}
}

// TestHerdrLocatingSinceClearedOnCodexFastBind verifies P3:
// after a pane enters Claude locating, then binds Codex via locateCodexFast,
// and >60s later runs Claude again with a miss, the first miss returns
// "locating" (not "not_found") because locatingSince was cleared on bind.
func TestHerdrLocatingSinceClearedOnCodexFastBind(t *testing.T) {
	h := newHarness(t)
	now := time.Now().Truncate(time.Second)
	var clockMu sync.Mutex
	h.srv.setLocateClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	admin := h.admin()
	hd := newFakeHerdr(t)
	claudeSnap := []any{map[string]any{
		"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1",
		"agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work",
	}}
	hd.setSnapshot(claudeSnap, claudeSnap)

	sftpRoot := t.TempDir()
	codexLog := filepath.Join(sftpRoot, ".codex", "sessions", "2026", "11", "30", "rollout-2026-11-30T12-00-00-"+sidA+".jsonl")
	if err := os.MkdirAll(filepath.Dir(codexLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexLog, []byte(`{"timestamp":"2026-11-30T12:00:00Z","type":"session_meta","payload":{"id":"`+sidA+`","cwd":"/work"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sessID := herdrExecEnv(t, h, admin, hd, sftpRoot, func(cmd string) func(ssh.Channel) {
		if strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
			return sshExecReply("hostnow=1700000000\x00", 0)
		}
		return nil
	})
	eventually(t, "herdr claude snapshot ready", func() bool {
		p, ok := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
		return ok && p.Agent == "claude" && p.AgentStatus == herdr.StatusWorking
	})

	poll := func(label string) convoAnswer {
		t.Helper()
		r := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane=w1:p1&gen=0&rev=0", nil)
		mustStatus(t, r, 200, label)
		var ans convoAnswer
		if err := json.Unmarshal([]byte(r.Body), &ans); err != nil {
			t.Fatalf("%s: decode: %v", label, err)
		}
		return ans
	}

	// 1. T=0s: Claude misses -> enters locating (locatingSince = T=0s).
	ans1 := poll("initial claude locating")
	if ans1.Available || ans1.Reason != convoLocating {
		t.Fatalf("step 1: got available=%v reason=%q, want locating", ans1.Available, ans1.Reason)
	}

	// 2. Switch pane to Codex and bind via locateCodexFast (no full scan).
	codexSnap := []any{map[string]any{
		"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1",
		"agent": "codex", "agent_status": herdr.StatusIdle, "cwd": "/work", "terminal_title_stripped": "work",
	}}
	hd.setSnapshot(codexSnap, codexSnap)
	h.srv.herdrSocks.poke(sessID)
	eventually(t, "herdr codex snapshot ready", func() bool {
		p, ok := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
		return ok && p.Agent == "codex"
	})

	done := make(chan struct{})
	close(done)
	h.srv.codexPanes.mu.Lock()
	if h.srv.codexPanes.by == nil {
		h.srv.codexPanes.by = map[string]*codexPaneLook{}
	}
	h.srv.codexPanes.by[sessID] = &codexPaneLook{
		at:   time.Now(),
		done: done,
		got: map[string]codexPane{
			"w1:p1": {
				PID: 200, Start: 600, Started: 1700000000000,
				Cwd: "/work", Thread: sidA, Path: codexLog, Src: "fd", FG: true,
			},
		},
	}
	h.srv.codexPanes.mu.Unlock()

	advance(15 * time.Second)
	ans2 := poll("codex fast bind")
	if !ans2.Available || ans2.Bind == nil || ans2.Bind.Agent != "codex" || ans2.Bind.PID != 200 {
		t.Fatalf("step 2: expected codex fast bind pid=200, got available=%v reason=%q bind=%+v", ans2.Available, ans2.Reason, ans2.Bind)
	}

	// Confirm locatingSince was cleared immediately by the Codex fast bind.
	st := h.srv.convos.peek(sessID + "\x00w1:p1")
	if st == nil {
		t.Fatal("expected convoState to exist")
	}
	st.mu.Lock()
	sinceZero := st.locatingSince.IsZero()
	st.mu.Unlock()
	if !sinceZero {
		t.Fatal("locatingSince should be cleared after Codex fast bind")
	}

	// 3. Advance >60s (total 80s from step 1) and switch back to active Claude missing.
	// First miss MUST return "locating", NOT "not_found"!
	hd.setSnapshot(claudeSnap, claudeSnap)
	h.srv.herdrSocks.poke(sessID)
	eventually(t, "herdr back to claude snapshot", func() bool {
		p, ok := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
		return ok && p.Agent == "claude" && p.AgentStatus == herdr.StatusWorking
	})

	advance(65 * time.Second)
	// While previously bound cleanly to Codex, the first due poll kicks off
	// background relocateLater; wait for it to finish, then read the relocated state.
	_ = poll("trigger relocate after codex")
	eventually(t, "background relocate to finish", func() bool {
		return !st.relocating.Load() && func() bool {
			st.mu.Lock()
			defer st.mu.Unlock()
			return st.reason != ""
		}()
	})
	ans3 := poll("second claude locating after codex")
	if ans3.Available || ans3.Reason != convoLocating {
		t.Fatalf("step 3: first Claude miss after Codex fast bind got available=%v reason=%q, want %q (not %q)", ans3.Available, ans3.Reason, convoLocating, convoNotFound)
	}
}

// TestHerdrClaudeNoActiveStatusReturnsNoAgent verifies that when herdr has no
// active status (empty, idle, unknown, or no agent reported), locate does NOT
// perform an uncached rescan and still returns reason="no_agent".
func TestHerdrClaudeNoActiveStatusReturnsNoAgent(t *testing.T) {
	cases := []struct {
		name   string
		agent  string
		status string
	}{
		{"empty_status", "claude", ""},
		{"idle_status", "claude", herdr.StatusIdle},
		{"unknown_status", "claude", herdr.StatusUnknown},
		{"no_agent_in_herdr", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			admin := h.admin()
			hd := newFakeHerdr(t)
			paneObj := map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "cwd": "/work"}
			if tc.agent != "" {
				paneObj["agent"] = tc.agent
			}
			if tc.status != "" {
				paneObj["agent_status"] = tc.status
			}
			var agents []any
			if tc.agent != "" {
				agents = []any{paneObj}
			}
			hd.setSnapshot([]any{paneObj}, agents)

			var fullCalls atomic.Int32
			sessID := herdrExecEnv(t, h, admin, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
				if strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
					fullCalls.Add(1)
					return sshExecReply("hostnow=1700000000\x00", 0)
				}
				return nil
			})
			eventually(t, "herdr pane snapshot ready", func() bool {
				p, ok := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
				return ok && p.Agent == tc.agent && p.AgentStatus == tc.status
			})

			// Pre-populate a cached full scan missing the pane; inactive status must NOT force an uncached rescan.
			fullCmd := convoLocateCommand("herdr", "", "")
			cached := &convoScan{done: make(chan struct{}), out: []byte("hostnow=1700000000\x00"), at: time.Now(), began: time.Now()}
			close(cached.done)
			h.srv.convoScans.mu.Lock()
			if h.srv.convoScans.m == nil {
				h.srv.convoScans.m = map[string]*convoScan{}
			}
			h.srv.convoScans.m[sessID+"\x00"+fullCmd] = cached
			h.srv.convoScans.mu.Unlock()

			r := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane=w1:p1&gen=0&rev=0", nil)
			mustStatus(t, r, 200, "conversation no_agent")
			var ans convoAnswer
			if err := json.Unmarshal([]byte(r.Body), &ans); err != nil {
				t.Fatal(err)
			}
			if ans.Available || ans.Reason != convoNoAgent {
				t.Fatalf("got available=%v reason=%q, want available=false reason=%q", ans.Available, ans.Reason, convoNoAgent)
			}
			if fullCalls.Load() != 0 {
				t.Fatalf("inactive status should not trigger uncached rescan, got %d full calls", fullCalls.Load())
			}
		})
	}
}

// TestClaudeLocateMissWarnRateLimitAndSanitization verifies that:
//  1. A WARN log is emitted at most once per minute per pane.
//  2. A different pane in the same session logs independently.
//  3. After 1 minute elapses, the same pane may log again.
//  4. Log entries include session, pane, scan_mode, scan_age, procs, shell_pid,
//     and pane_procs (pid:name only), and NEVER leak argv, cmdline, or env vars.
func TestClaudeLocateMissWarnRateLimitAndSanitization(t *testing.T) {
	h := newHarness(t)
	capLog := &captureSlogHandler{}
	h.srv.log = slog.New(capLog)
	now := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	h.srv.locateMissLogs.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setSnapshot(
		[]any{
			map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusIdle, "cwd": "/work"},
			map[string]any{"pane_id": "w1:p2", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusIdle, "cwd": "/work"},
		},
		[]any{
			map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusIdle, "cwd": "/work"},
			map[string]any{"pane_id": "w1:p2", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusIdle, "cwd": "/work"},
		},
	)
	hd.procInfo = map[string]herdr.PaneProcessInfoResult{
		"w1:p1": {
			PaneID:   "w1:p1",
			ShellPID: 50,
			ForegroundProcesses: []herdr.ProcessEntry{
				{
					PID:     202,
					Name:    "/usr/bin/bash --secret-flag",
					Argv:    []string{"bash", "-c", "ANTHROPIC_API_KEY=sk-top-secret curl https://example.com"},
					Cmdline: "bash -c ANTHROPIC_API_KEY=sk-top-secret",
					Cwd:     "/private/secret/cwd",
				},
			},
		},
		"w1:p2": {
			PaneID:              "w1:p2",
			ShellPID:            60,
			ForegroundProcesses: []herdr.ProcessEntry{{PID: 303, Name: "node"}},
		},
	}

	sessID := herdrExecEnv(t, h, admin, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "'tree:") {
			return sshExecReply("fast_incomplete=1\x00", 0)
		}
		if strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
			return sshExecReply("hostnow=1700000000\x00", 0)
		}
		return nil
	})
	eventually(t, "herdr pane snapshots ready", func() bool {
		_, ok1 := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
		_, ok2 := h.srv.herdrSocks.paneOf(sessID, "w1:p2")
		return ok1 && ok2
	})
	sess, err := h.terms.Get(1, sessID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. First miss on w1:p1 logs 1 WARN.
	st1 := &convoState{}
	if err := h.srv.locateScan(context.Background(), sess, st1, "w1:p1", true, nil); err != nil {
		t.Fatal(err)
	}
	recs := capLog.snapshot()
	if len(recs) != 1 {
		t.Fatalf("after 1st miss on w1:p1: got %d logs, want 1", len(recs))
	}
	r := recs[0]
	if r.Level != slog.LevelWarn {
		t.Fatalf("expected WARN level, got %v", r.Level)
	}
	if r.Attrs["session"] != sessID || r.Attrs["pane"] != "w1:p1" || r.Attrs["scan_mode"] != "full" || r.Attrs["procs"] != "0" || r.Attrs["shell_pid"] != "50" || r.Attrs["pane_procs"] != "[202:bash]" {
		t.Fatalf("unexpected log attrs: %+v", r.Attrs)
	}
	if _, ok := r.Attrs["scan_age"]; !ok {
		t.Fatalf("expected scan_age attr, got %+v", r.Attrs)
	}
	for _, secret := range []string{"sk-top-secret", "ANTHROPIC_API_KEY", "--secret-flag", "curl", "example.com", "/private/secret/cwd"} {
		if strings.Contains(r.Raw, secret) {
			t.Fatalf("WARN log leaked sensitive value %q: %s", secret, r.Raw)
		}
	}

	// 2. Second miss on w1:p1 30s later is rate-limited (still 1 log total).
	advance(30 * time.Second)
	if err := h.srv.locateScan(context.Background(), sess, st1, "w1:p1", true, nil); err != nil {
		t.Fatal(err)
	}
	if got := len(capLog.snapshot()); got != 1 {
		t.Fatalf("2nd miss within 1m should be suppressed, got %d logs", got)
	}

	// 3. Miss on a different pane w1:p2 in the same minute logs independently (2 logs total).
	st2 := &convoState{}
	if err := h.srv.locateScan(context.Background(), sess, st2, "w1:p2", true, nil); err != nil {
		t.Fatal(err)
	}
	recs = capLog.snapshot()
	if len(recs) != 2 || recs[1].Attrs["pane"] != "w1:p2" || recs[1].Attrs["pane_procs"] != "[303:node]" {
		t.Fatalf("expected 2nd WARN for w1:p2, got %+v", recs)
	}

	// 4. Advance another 31s (total 61s since w1:p1's first log) -> w1:p1 logs again (3 logs total).
	advance(31 * time.Second)
	if err := h.srv.locateScan(context.Background(), sess, st1, "w1:p1", true, nil); err != nil {
		t.Fatal(err)
	}
	if got := len(capLog.snapshot()); got != 3 {
		t.Fatalf("miss after 1m cooldown should log again, got %d logs", got)
	}
}

// TestHerdrCooldownReusesSharedScanAndRecoversPaneA verifies fix3:
// During the 10s host cooldown, a pane in locating must still inspect the
// host-level shared full-scan cache in convoScans read-only without starting a
// new scan. Following the review timeline:
//   - T=0: pane A misses and enters locating.
//   - T=1: pane A becomes visible in full scan output; pane B remains missing.
//   - B polls every 4s from T=4 (launching full scans at T=12, 24, 36, 48, 60
//     and refreshing host cooldown each time).
//   - A polls every 4s at T=4.1, 8.1, 12.1...
//
// A must bind immediately at T=12.1 from B's T=12 shared scan (with zero extra
// scans) and never starve into not_found.
func TestHerdrCooldownSparsePollsReadKeptScan(t *testing.T) {
	h := newHarness(t)
	base := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	now := base
	var clockMu sync.Mutex
	h.srv.setLocateClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})
	setTime := func(offset time.Duration) {
		clockMu.Lock()
		now = base.Add(offset)
		clockMu.Unlock()
	}

	admin := h.admin()
	hd := newFakeHerdr(t)
	panesSnap := []any{
		map[string]any{"pane_id": "w1:pA", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work"},
		map[string]any{"pane_id": "w1:pB", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work"},
	}
	hd.setSnapshot(panesSnap, panesSnap)
	hd.procInfo = map[string]herdr.PaneProcessInfoResult{
		"w1:pA": {
			PaneID:              "w1:pA",
			ShellPID:            50,
			ForegroundProcesses: []herdr.ProcessEntry{{PID: 201, Name: "bash"}},
		},
		"w1:pB": {
			PaneID:              "w1:pB",
			ShellPID:            60,
			ForegroundProcesses: []herdr.ProcessEntry{{PID: 202, Name: "bash"}},
		},
	}

	sftpRoot := t.TempDir()
	logRel := filepath.Join("home", "u", ".claude", "projects", "-w", sidA+".jsonl")
	logAbs := filepath.Join(sftpRoot, logRel)
	if err := os.MkdirAll(filepath.Dir(logAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logAbs, []byte(`{"type":"user","uuid":"u1","timestamp":"2026-11-30T12:00:00Z","message":{"role":"user","content":"hi"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paneAFoundOut := convoRec(
		"pid=101", "start=500", "fg=1", "procstart=500", "sid="+sidA,
		"log="+logAbs,
		"anc=50:zsh,40:herdr,", "agent=claude",
		"HERDR_PANE_ID=w1:pA", "HERDR_SOCKET_PATH="+hd.path,
	)

	var paneAVisible atomic.Bool
	var fullCalls atomic.Int32
	sessID := herdrExecEnv(t, h, admin, hd, sftpRoot, func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "'tree:") {
			return sshExecReply("fast_incomplete=1\x00", 0)
		}
		if strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
			fullCalls.Add(1)
			if paneAVisible.Load() {
				return sshExecReply(paneAFoundOut, 0)
			}
			return sshExecReply("hostnow=1700000000\x00", 0)
		}
		return nil
	})
	eventually(t, "herdr pane snapshots ready", func() bool {
		pA, okA := h.srv.herdrSocks.paneOf(sessID, "w1:pA")
		pB, okB := h.srv.herdrSocks.paneOf(sessID, "w1:pB")
		return okA && okB && pA.Agent == "claude" && pA.AgentStatus == herdr.StatusWorking && pB.Agent == "claude" && pB.AgentStatus == herdr.StatusWorking
	})

	poll := func(pane, label string) convoAnswer {
		t.Helper()
		r := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane="+pane+"&gen=0&rev=0", nil)
		mustStatus(t, r, 200, label)
		var ans convoAnswer
		if err := json.Unmarshal([]byte(r.Body), &ans); err != nil {
			t.Fatalf("%s: decode: %v", label, err)
		}
		return ans
	}

	// T=0: A misses and enters locating (full scan #1).
	setTime(0)
	if ans := poll("w1:pA", "T=0 pane A"); ans.Available || ans.Reason != convoLocating {
		t.Fatalf("T=0 pane A: got available=%v reason=%q, want locating", ans.Available, ans.Reason)
	}
	setTime(1 * time.Second)
	paneAVisible.Store(true)

	// B polls every 4s; it launches full scans at T=12, 24, 36, 48, 60, each
	// of which finds A and starts the host cooldown again. A only looks at
	// T=18, 30, 42, 54, 66: every time, the scan that found it ended 6s ago
	// (past convoScanShared) and the host is in cooldown.
	aAt := map[int]bool{18: true, 30: true, 42: true, 54: true, 66: true}
	bound := false
	for ms := 4000; ms <= 66000; ms += 1000 {
		sec := ms / 1000
		if sec%4 == 0 && sec <= 64 {
			setTime(time.Duration(sec) * time.Second)
			poll("w1:pB", fmt.Sprintf("T=%d pane B", sec))
		}
		if aAt[sec] {
			setTime(time.Duration(sec)*time.Second + 100*time.Millisecond)
			before := fullCalls.Load()
			ans := poll("w1:pA", fmt.Sprintf("T=%d.1 pane A", sec))
			if ans.Reason == convoNotFound {
				t.Fatalf("T=%d.1 pane A: reported not_found while the host's scans keep finding it", sec)
			}
			if sec == 18 {
				if !ans.Available || ans.Bind == nil || ans.Bind.PID != 101 {
					t.Fatalf("T=18.1 pane A: expected bind pid=101 from the kept T=12 scan, got available=%v reason=%q bind=%+v", ans.Available, ans.Reason, ans.Bind)
				}
				if got := fullCalls.Load(); got != before {
					t.Fatalf("T=18.1 pane A started a scan during the cooldown (%d -> %d)", before, got)
				}
			}
			bound = bound || (ans.Available && ans.Bind != nil && ans.Bind.PID == 101)
		}
	}
	if !bound {
		t.Fatal("pane A never bound")
	}
}

func TestHerdrCooldownReusesSharedScanAndRecoversPaneA(t *testing.T) {
	h := newHarness(t)
	base := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	now := base
	var clockMu sync.Mutex
	h.srv.setLocateClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})
	setTime := func(offset time.Duration) {
		clockMu.Lock()
		now = base.Add(offset)
		clockMu.Unlock()
	}

	admin := h.admin()
	hd := newFakeHerdr(t)
	panesSnap := []any{
		map[string]any{"pane_id": "w1:pA", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work"},
		map[string]any{"pane_id": "w1:pB", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work"},
	}
	hd.setSnapshot(panesSnap, panesSnap)
	hd.procInfo = map[string]herdr.PaneProcessInfoResult{
		"w1:pA": {
			PaneID:              "w1:pA",
			ShellPID:            50,
			ForegroundProcesses: []herdr.ProcessEntry{{PID: 201, Name: "bash"}},
		},
		"w1:pB": {
			PaneID:              "w1:pB",
			ShellPID:            60,
			ForegroundProcesses: []herdr.ProcessEntry{{PID: 202, Name: "bash"}},
		},
	}

	sftpRoot := t.TempDir()
	logRel := filepath.Join("home", "u", ".claude", "projects", "-w", sidA+".jsonl")
	logAbs := filepath.Join(sftpRoot, logRel)
	if err := os.MkdirAll(filepath.Dir(logAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logAbs, []byte(`{"type":"user","uuid":"u1","timestamp":"2026-11-30T12:00:00Z","message":{"role":"user","content":"hi"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paneAFoundOut := convoRec(
		"pid=101", "start=500", "fg=1", "procstart=500", "sid="+sidA,
		"log="+logAbs,
		"anc=50:zsh,40:herdr,", "agent=claude",
		"HERDR_PANE_ID=w1:pA", "HERDR_SOCKET_PATH="+hd.path,
	)

	var paneAVisible atomic.Bool
	var fullCalls atomic.Int32
	sessID := herdrExecEnv(t, h, admin, hd, sftpRoot, func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "'tree:") {
			return sshExecReply("fast_incomplete=1\x00", 0)
		}
		if strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
			fullCalls.Add(1)
			if paneAVisible.Load() {
				return sshExecReply(paneAFoundOut, 0)
			}
			return sshExecReply("hostnow=1700000000\x00", 0)
		}
		return nil
	})
	eventually(t, "herdr pane snapshots ready", func() bool {
		pA, okA := h.srv.herdrSocks.paneOf(sessID, "w1:pA")
		pB, okB := h.srv.herdrSocks.paneOf(sessID, "w1:pB")
		return okA && okB && pA.Agent == "claude" && pA.AgentStatus == herdr.StatusWorking && pB.Agent == "claude" && pB.AgentStatus == herdr.StatusWorking
	})

	poll := func(pane, label string) convoAnswer {
		t.Helper()
		r := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane="+pane+"&gen=0&rev=0", nil)
		mustStatus(t, r, 200, label)
		var ans convoAnswer
		if err := json.Unmarshal([]byte(r.Body), &ans); err != nil {
			t.Fatalf("%s: decode: %v", label, err)
		}
		return ans
	}

	// T=0: A misses -> enters locating (full scan #1, cooldown stamped at T=0).
	setTime(0)
	ans := poll("w1:pA", "T=0 pane A initial miss")
	if ans.Available || ans.Reason != convoLocating {
		t.Fatalf("T=0 pane A: got available=%v reason=%q, want locating", ans.Available, ans.Reason)
	}
	if got := fullCalls.Load(); got != 1 {
		t.Fatalf("T=0: got %d full scans, want 1", got)
	}

	// T=1: A becomes scannable; B stays missing forever.
	setTime(1 * time.Second)
	paneAVisible.Store(true)

	// T=4: B polls (reuses T=0 scan -> misses -> rescan rate-limited -> locating).
	setTime(4 * time.Second)
	ans = poll("w1:pB", "T=4 pane B")
	if ans.Available || ans.Reason != convoLocating {
		t.Fatalf("T=4 pane B: got available=%v reason=%q, want locating", ans.Available, ans.Reason)
	}
	// T=4.1: A polls during cooldown; only T=0 scan exists (not newer than A's miss) -> stays locating.
	setTime(4*time.Second + 100*time.Millisecond)
	ans = poll("w1:pA", "T=4.1 pane A")
	if ans.Available || ans.Reason != convoLocating {
		t.Fatalf("T=4.1 pane A: got available=%v reason=%q, want locating", ans.Available, ans.Reason)
	}

	// T=8 / T=8.1: still within T=0 cooldown; no new scan launched.
	setTime(8 * time.Second)
	ans = poll("w1:pB", "T=8 pane B")
	if ans.Available || ans.Reason != convoLocating {
		t.Fatalf("T=8 pane B: got available=%v reason=%q, want locating", ans.Available, ans.Reason)
	}
	setTime(8*time.Second + 100*time.Millisecond)
	ans = poll("w1:pA", "T=8.1 pane A")
	if ans.Available || ans.Reason != convoLocating {
		t.Fatalf("T=8.1 pane A: got available=%v reason=%q, want locating", ans.Available, ans.Reason)
	}
	if got := fullCalls.Load(); got != 1 {
		t.Fatalf("T=8.1: expected still 1 full scan during cooldown, got %d", got)
	}

	// T=12: B's cooldown expired -> launches full scan #2 (contains A, misses B, refreshes cooldown at T=12).
	setTime(12 * time.Second)
	ans = poll("w1:pB", "T=12 pane B")
	if ans.Available || ans.Reason != convoLocating {
		t.Fatalf("T=12 pane B: got available=%v reason=%q, want locating", ans.Available, ans.Reason)
	}
	if got := fullCalls.Load(); got != 2 {
		t.Fatalf("T=12: expected 2 full scans after B's scan, got %d", got)
	}

	// T=12.1: A polls during B's fresh cooldown -> MUST reuse B's T=12 shared scan and bind immediately!
	setTime(12*time.Second + 100*time.Millisecond)
	ans = poll("w1:pA", "T=12.1 pane A")
	if !ans.Available || ans.Reason != "" || ans.Bind == nil || ans.Bind.PID != 101 {
		t.Fatalf("T=12.1 pane A: expected immediate bind pid=101 from shared scan, got available=%v reason=%q bind=%+v", ans.Available, ans.Reason, ans.Bind)
	}
	if got := fullCalls.Load(); got != 2 {
		t.Fatalf("T=12.1: pane A should reuse shared scan without starting a new scan, got %d full scans", got)
	}

	// Verify pane A's locating timers were cleared on bind.
	stA := h.srv.convos.peek(sessID + "\x00w1:pA")
	if stA == nil {
		t.Fatal("expected convoState for w1:pA")
	}
	stA.mu.Lock()
	sinceZero := stA.locatingSince.IsZero()
	missZero := stA.locatingMissBegan.IsZero()
	stA.mu.Unlock()
	if !sinceZero || !missZero {
		t.Fatalf("pane A locating state not cleared after bind: locatingSinceZero=%v locatingMissBeganZero=%v", sinceZero, missZero)
	}

	// Continue B's 4s polling through T=64 (scans at T=24, 36, 48, 60) while A
	// continues polling; B transitions to not_found after 60s (at T=64), while
	// A remains bound and never degrades to not_found.
	for sec := 16; sec <= 64; sec += 4 {
		setTime(time.Duration(sec) * time.Second)
		ansB := poll("w1:pB", fmt.Sprintf("T=%d pane B", sec))
		if sec < 64 {
			if ansB.Available || ansB.Reason != convoLocating {
				t.Fatalf("T=%d pane B: got available=%v reason=%q, want locating", sec, ansB.Available, ansB.Reason)
			}
		} else {
			if ansB.Available || ansB.Reason != convoNotFound {
				t.Fatalf("T=%d pane B: got available=%v reason=%q, want not_found", sec, ansB.Available, ansB.Reason)
			}
		}
		setTime(time.Duration(sec)*time.Second + 100*time.Millisecond)
		ansA := poll("w1:pA", fmt.Sprintf("T=%d.1 pane A", sec))
		if !ansA.Available || ansA.Reason != "" || ansA.Bind == nil || ansA.Bind.PID != 101 {
			t.Fatalf("T=%d.1 pane A: expected bound pid=101, got available=%v reason=%q bind=%+v", sec, ansA.Available, ansA.Reason, ansA.Bind)
		}
	}
	// Full scans: T=0 (A), T=12, 24, 36, 48, 60 (B) = 6 scans total (A never needed extra scans).
	if got := fullCalls.Load(); got != 6 {
		t.Fatalf("expected 6 full scans across T=0..64 timeline, got %d", got)
	}
}

// TestHerdrCooldownWaitsForInFlightSharedScan verifies that a locating pane
// polling during host cooldown waits for an in-flight shared full scan begun
// after its last miss, binds immediately when it finishes, and launches no
// extra scan.
func TestHerdrCooldownWaitsForInFlightSharedScan(t *testing.T) {
	h := newHarness(t)
	base := time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC)
	now := base
	var clockMu sync.Mutex
	h.srv.setLocateClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})
	setTime := func(offset time.Duration) {
		clockMu.Lock()
		now = base.Add(offset)
		clockMu.Unlock()
	}

	admin := h.admin()
	hd := newFakeHerdr(t)
	panesSnap := []any{
		map[string]any{"pane_id": "w1:pA", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work"},
		map[string]any{"pane_id": "w1:pB", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": herdr.StatusWorking, "cwd": "/work"},
	}
	hd.setSnapshot(panesSnap, panesSnap)
	hd.procInfo = map[string]herdr.PaneProcessInfoResult{
		"w1:pA": {
			PaneID:              "w1:pA",
			ShellPID:            50,
			ForegroundProcesses: []herdr.ProcessEntry{{PID: 201, Name: "bash"}},
		},
		"w1:pB": {
			PaneID:              "w1:pB",
			ShellPID:            60,
			ForegroundProcesses: []herdr.ProcessEntry{{PID: 202, Name: "bash"}},
		},
	}

	sftpRoot := t.TempDir()
	logRel := filepath.Join("home", "u", ".claude", "projects", "-w", sidA+".jsonl")
	logAbs := filepath.Join(sftpRoot, logRel)
	if err := os.MkdirAll(filepath.Dir(logAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logAbs, []byte(`{"type":"user","uuid":"u1","timestamp":"2026-11-30T12:00:00Z","message":{"role":"user","content":"hi"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paneAFoundOut := convoRec(
		"pid=101", "start=500", "fg=1", "procstart=500", "sid="+sidA,
		"log="+logAbs,
		"anc=50:zsh,40:herdr,", "agent=claude",
		"HERDR_PANE_ID=w1:pA", "HERDR_SOCKET_PATH="+hd.path,
	)

	var fullCalls atomic.Int32
	scan2Started := make(chan struct{})
	releaseScan2 := make(chan struct{})
	sessID := herdrExecEnv(t, h, admin, hd, sftpRoot, func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "'tree:") {
			return sshExecReply("fast_incomplete=1\x00", 0)
		}
		if strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
			call := fullCalls.Add(1)
			if call == 1 {
				return sshExecReply("hostnow=1700000000\x00", 0)
			}
			return func(ch ssh.Channel) {
				if call == 2 {
					close(scan2Started)
					<-releaseScan2
				}
				sshExecReply(paneAFoundOut, 0)(ch)
			}
		}
		return nil
	})
	eventually(t, "herdr pane snapshots ready", func() bool {
		pA, okA := h.srv.herdrSocks.paneOf(sessID, "w1:pA")
		pB, okB := h.srv.herdrSocks.paneOf(sessID, "w1:pB")
		return okA && okB && pA.Agent == "claude" && pA.AgentStatus == herdr.StatusWorking && pB.Agent == "claude" && pB.AgentStatus == herdr.StatusWorking
	})

	poll := func(pane string) (convoAnswer, error) {
		r := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane="+pane+"&gen=0&rev=0", nil)
		if r.Status != 200 {
			return convoAnswer{}, fmt.Errorf("pane %s: status=%d body=%s", pane, r.Status, r.Body)
		}
		var ans convoAnswer
		if err := json.Unmarshal([]byte(r.Body), &ans); err != nil {
			return convoAnswer{}, fmt.Errorf("pane %s: decode: %v", pane, err)
		}
		return ans, nil
	}

	// T=0: A misses -> enters locating (full scan #1).
	setTime(0)
	ansA0, err := poll("w1:pA")
	if err != nil {
		t.Fatal(err)
	}
	if ansA0.Available || ansA0.Reason != convoLocating {
		t.Fatalf("T=0 pane A: got available=%v reason=%q, want locating", ansA0.Available, ansA0.Reason)
	}

	// T=4: B polls -> enters locating from cached T=0 scan.
	setTime(4 * time.Second)
	ansB0, err := poll("w1:pB")
	if err != nil {
		t.Fatal(err)
	}
	if ansB0.Available || ansB0.Reason != convoLocating {
		t.Fatalf("T=4 pane B: got available=%v reason=%q, want locating", ansB0.Available, ansB0.Reason)
	}

	// T=12: B starts full scan #2 (stamping cooldown and inserting in-flight entry).
	setTime(12 * time.Second)
	type pollRes struct {
		ans convoAnswer
		err error
	}
	bDone := make(chan pollRes, 1)
	go func() {
		ans, err := poll("w1:pB")
		bDone <- pollRes{ans, err}
	}()
	<-scan2Started

	// While scan #2 is still in-flight (and host cooldown is already active),
	// A polls at T=12.1 -> must wait for scan #2 and bind cleanly!
	setTime(12*time.Second + 100*time.Millisecond)
	aDone := make(chan pollRes, 1)
	go func() {
		ans, err := poll("w1:pA")
		aDone <- pollRes{ans, err}
	}()

	// Give A a brief moment to block on the in-flight scan before releasing it.
	select {
	case res := <-aDone:
		t.Fatalf("pane A returned early instead of waiting for in-flight scan: ans=%+v err=%v", res.ans, res.err)
	case <-time.After(40 * time.Millisecond):
	}

	close(releaseScan2)
	resB := <-bDone
	if resB.err != nil {
		t.Fatal(resB.err)
	}
	if resB.ans.Available || resB.ans.Reason != convoLocating {
		t.Fatalf("T=12 pane B: got available=%v reason=%q, want locating", resB.ans.Available, resB.ans.Reason)
	}
	resA := <-aDone
	if resA.err != nil {
		t.Fatal(resA.err)
	}
	if !resA.ans.Available || resA.ans.Reason != "" || resA.ans.Bind == nil || resA.ans.Bind.PID != 101 {
		t.Fatalf("T=12.1 pane A: expected bind pid=101 from in-flight shared scan, got available=%v reason=%q bind=%+v", resA.ans.Available, resA.ans.Reason, resA.ans.Bind)
	}
	if got := fullCalls.Load(); got != 2 {
		t.Fatalf("expected exactly 2 full scans total, got %d", got)
	}
}
