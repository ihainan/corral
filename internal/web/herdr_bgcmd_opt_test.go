package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/perf"
	"github.com/ihainan/corral/internal/sshx"
)

// fakeCmdClock is a deterministic cmdClock for unit tests. Advance steps
// through armed timer deadlines in chronological order and waits for each
// woken goroutine to re-arm or stop its timer, avoiding any time.Sleep.
type fakeCmdClock struct {
	mu     sync.Mutex
	cond   *sync.Cond
	now    time.Time
	timers []*fakeCmdTimer
}

type fakeCmdTimer struct {
	clk      *fakeCmdClock
	ch       chan time.Time
	deadline time.Time
	armed    bool
	stopped  bool
	resetSeq uint64
}

func newFakeCmdClock(start time.Time) *fakeCmdClock {
	c := &fakeCmdClock{now: start}
	c.cond = sync.NewCond(&c.mu)
	return c
}

func (c *fakeCmdClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeCmdClock) NewTimer(d time.Duration) cmdTimer {
	c.mu.Lock()
	t := &fakeCmdTimer{
		clk:      c,
		ch:       make(chan time.Time, 1),
		deadline: c.now.Add(d),
		armed:    true,
	}
	c.timers = append(c.timers, t)
	c.cond.Broadcast()
	c.mu.Unlock()
	return t
}

func (t *fakeCmdTimer) C() <-chan time.Time { return t.ch }

func (t *fakeCmdTimer) Reset(d time.Duration) bool {
	c := t.clk
	c.mu.Lock()
	was := t.armed
	select {
	case <-t.ch:
	default:
	}
	t.stopped = false
	t.armed = true
	t.deadline = c.now.Add(d)
	t.resetSeq++
	c.cond.Broadcast()
	c.mu.Unlock()
	return was
}

func (t *fakeCmdTimer) Stop() bool {
	c := t.clk
	c.mu.Lock()
	was := t.armed
	t.armed = false
	t.stopped = true
	select {
	case <-t.ch:
	default:
	}
	c.cond.Broadcast()
	c.mu.Unlock()
	return was
}

func (c *fakeCmdClock) totalResetsLocked() uint64 {
	var sum uint64
	for _, t := range c.timers {
		sum += t.resetSeq
	}
	return sum
}

// WaitTimersReady blocks until at least n timers exist and have each called Reset once.
func (c *fakeCmdClock) WaitTimersReady(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		ready := 0
		for _, t := range c.timers {
			if t.resetSeq > 0 || t.stopped {
				ready++
			}
		}
		if ready >= n {
			return
		}
		c.cond.Wait()
	}
}

// DoAndWaitReset executes fn and waits for at least one timer Reset to occur.
func (c *fakeCmdClock) DoAndWaitReset(fn func()) {
	c.mu.Lock()
	before := c.totalResetsLocked()
	c.mu.Unlock()
	fn()
	c.mu.Lock()
	for c.totalResetsLocked() == before {
		c.cond.Wait()
	}
	c.mu.Unlock()
}

// Advance moves the fake clock forward by d, firing every due timer in order
// and waiting for its consumer to re-arm or stop the timer before continuing.
func (c *fakeCmdClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	target := c.now.Add(d)
	for {
		var next *fakeCmdTimer
		for _, t := range c.timers {
			if !t.armed || t.stopped {
				continue
			}
			if !t.deadline.After(target) {
				if next == nil || t.deadline.Before(next.deadline) {
					next = t
				}
			}
		}
		if next == nil {
			c.now = target
			return
		}
		if next.deadline.After(c.now) {
			c.now = next.deadline
		}
		next.armed = false
		seqBefore := next.resetSeq
		next.ch <- c.now
		for next.resetSeq == seqBefore && !next.stopped {
			c.cond.Wait()
		}
	}
}

// writeArgLoggingWrapper creates a POSIX sh wrapper in dir/<name> that logs
// every invocation's arguments to logFile and execs the real binary.
func writeArgLoggingWrapper(t *testing.T, dir, name, logFile string) {
	t.Helper()
	realBin, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("no %s binary", name)
	}
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\t%%s\\n' %s \"$*\" >> %s\nexec %s \"$@\"\n",
		sshx.QuoteShell(name), sshx.QuoteShell(logFile), sshx.QuoteShell(realBin))
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestCmdScanBgIDOnlyGrepsMatchedSession verifies that when session A has an
// open task output file and session B does not, cmdScanCommand does not read
// session B's .jsonl log with grep or tail.
func TestCmdScanBgIDOnlyGrepsMatchedSession(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	const (
		sessA = "aaaaaaaa-1111-4222-8333-444444444401"
		sessB = "bbbbbbbb-1111-4222-8333-444444444402"
	)
	home := t.TempDir()
	proj := filepath.Join(home, ".claude", "projects", "-home-u-proj")
	tasksA := filepath.Join(home, "tmp", "claude-1000", "-home-u-proj", sessA, "tasks")
	binDir := filepath.Join(home, "bin")
	stubDir := filepath.Join(home, "stub")
	for _, d := range []string{proj, tasksA, binDir, stubDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	logA := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_A1","name":"Bash","input":{"command":"sleep 30","description":"Session A task","run_in_background":true}}]}}`,
		`{"type":"user","message":{"content":[{"tool_use_id":"toolu_A1","type":"tool_result","content":"Command running in background with ID: btA0001."}]},"toolUseResult":{"backgroundTaskId":"btA0001"}}`,
	}, "\n") + "\n"
	logB := `{"type":"user","message":{"content":[{"tool_use_id":"toolu_B1","type":"tool_result","content":"old"}]},"toolUseResult":{"backgroundTaskId":"btB9999"}}` + "\n"
	logAPath := filepath.Join(proj, sessA+".jsonl")
	logBPath := filepath.Join(proj, sessB+".jsonl")
	if err := os.WriteFile(logAPath, []byte(logA), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logBPath, []byte(logB), 0o644); err != nil {
		t.Fatal(err)
	}

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	claude := filepath.Join(binDir, "claude")
	if err := os.Symlink(sh, claude); err != nil {
		t.Fatal(err)
	}
	outA := filepath.Join(tasksA, "btA0001.output")
	fake := exec.Command(claude, "-c", `sleep 30 > "$1" & wait`, "claude", outA)
	if err := fake.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fake.Process.Kill(); _ = fake.Wait() }()

	writeStubPgrep(t, stubDir)
	argLog := filepath.Join(home, "reads.log")
	writeArgLoggingWrapper(t, stubDir, "grep", argLog)
	writeArgLoggingWrapper(t, stubDir, "tail", argLog)

	// Wait for the child sleep process to open tasks/btA0001.output.
	fakeProc := filepath.Join(home, "proc")
	if err := os.MkdirAll(fakeProc, 0o755); err != nil {
		t.Fatal(err)
	}
	var out []byte
	var found bool
	for i := 0; i < 40; i++ {
		_ = os.Remove(argLog)
		cmd := exec.Command("sh", "-c", isolateCmdScanProc(t, cmdScanCommand("w:"+sessA, "w:"+sessB), fakeProc))
		cmd.Env = append(os.Environ(),
			"HOME="+home,
			"PATH="+stubDir+":"+os.Getenv("PATH"),
			fmt.Sprintf("CORRAL_TEST_CLAUDE_PIDS=%d", fake.Process.Pid),
		)
		out, err = cmd.Output()
		if err != nil {
			t.Fatalf("cmdScanCommand failed: %v", err)
		}
		all, _ := parseCmdScan(string(out))
		if len(all[sessA]) > 0 {
			found = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !found {
		t.Fatalf("expected session A task to be discovered, output:\n%s", out)
	}
	bgIDs := parseBgIDs(string(out))
	if !bgIDs[sessA]["btA0001"] {
		t.Fatalf("expected bgid for session A btA0001, got %+v\noutput:\n%s", bgIDs, out)
	}
	logged, err := os.ReadFile(argLog)
	if err != nil {
		t.Fatalf("read arg log: %v", err)
	}
	if strings.Contains(string(logged), sessB+".jsonl") {
		t.Fatalf("cmdScanCommand must not grep/tail unmatched session B log %s; calls:\n%s", logBPath, logged)
	}
}

// TestCmdScanBgIDTailFallback verifies that bgid and description lookups read
// the trailing 256 KiB first (avoiding full-file grep when present near EOF)
// and fall back to full-file grep when the matching lines lie >256 KiB before
// EOF.
func TestCmdScanBgIDTailFallback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	const sessID = "cccccccc-1111-4222-8333-444444444403"

	runCase := func(t *testing.T, padBytes int) (bgIDs map[string]map[string]bool, cmds []bgCmd, grepLog string) {
		t.Helper()
		home := t.TempDir()
		proj := filepath.Join(home, ".claude", "projects", "-home-u-proj")
		tasks := filepath.Join(home, "tmp", "claude-1000", "-home-u-proj", sessID, "tasks")
		binDir := filepath.Join(home, "bin")
		stubDir := filepath.Join(home, "stub")
		fakeProc := filepath.Join(home, "proc")
		for _, d := range []string{proj, tasks, binDir, stubDir, fakeProc} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		var sb strings.Builder
		sb.WriteString(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_TF1","name":"Bash","input":{"command":"sleep 30","description":"Build release artifacts","run_in_background":true}}]}}` + "\n")
		sb.WriteString(`{"type":"user","message":{"content":[{"tool_use_id":"toolu_TF1","type":"tool_result","content":"Command running in background with ID: btTail01."}]},"toolUseResult":{"backgroundTaskId":"btTail01"}}` + "\n")
		if padBytes > 0 {
			padLine := `{"type":"assistant","message":{"content":[{"type":"text","text":"` + strings.Repeat("x", 1000) + `"}]}}` + "\n"
			for n := 0; n < padBytes; n += len(padLine) {
				sb.WriteString(padLine)
			}
		}
		logPath := filepath.Join(proj, sessID+".jsonl")
		if err := os.WriteFile(logPath, []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}

		sh, err := exec.LookPath("sh")
		if err != nil {
			t.Skip("no sh")
		}
		claude := filepath.Join(binDir, "claude")
		if err := os.Symlink(sh, claude); err != nil {
			t.Fatal(err)
		}
		fake := exec.Command(claude, "-c", `sleep 30 > "$1" & wait`, "claude", filepath.Join(tasks, "btTail01.output"))
		if err := fake.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = fake.Process.Kill(); _ = fake.Wait() }()

		writeStubPgrep(t, stubDir)
		argLog := filepath.Join(home, "reads.log")
		writeArgLoggingWrapper(t, stubDir, "grep", argLog)

		var out []byte
		for i := 0; i < 40; i++ {
			_ = os.Remove(argLog)
			cmd := exec.Command("sh", "-c", isolateCmdScanProc(t, cmdScanCommand("w:"+sessID), fakeProc))
			cmd.Env = append(os.Environ(),
				"HOME="+home,
				"PATH="+stubDir+":"+os.Getenv("PATH"),
				fmt.Sprintf("CORRAL_TEST_CLAUDE_PIDS=%d", fake.Process.Pid),
			)
			out, err = cmd.Output()
			if err != nil {
				t.Fatalf("cmdScanCommand failed: %v", err)
			}
			all, _ := parseCmdScan(string(out))
			if len(all[sessID]) > 0 {
				rawLog, _ := os.ReadFile(argLog)
				return parseBgIDs(string(out)), all[sessID], string(rawLog)
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("task not found in scan output:\n%s", out)
		return nil, nil, ""
	}

	t.Run("within_256KiB_uses_tail_without_full_grep", func(t *testing.T) {
		bgIDs, cmds, grepLog := runCase(t, 0)
		if !bgIDs[sessID]["btTail01"] {
			t.Fatalf("expected bgid btTail01, got %+v", bgIDs)
		}
		if len(cmds) != 1 || cmds[0].Desc != "Build release artifacts" {
			t.Fatalf("expected desc 'Build release artifacts', got %+v", cmds)
		}
		if strings.Contains(grepLog, sessID+".jsonl") {
			t.Fatalf("expected tail-only hit without direct full-file grep on %s.jsonl; grep log:\n%s", sessID, grepLog)
		}
	})

	t.Run("beyond_256KiB_falls_back_to_full_grep", func(t *testing.T) {
		bgIDs, cmds, grepLog := runCase(t, 300*1024)
		if !bgIDs[sessID]["btTail01"] {
			t.Fatalf("expected fallback bgid btTail01, got %+v", bgIDs)
		}
		if len(cmds) != 1 || cmds[0].Desc != "Build release artifacts" {
			t.Fatalf("expected fallback desc 'Build release artifacts', got %+v", cmds)
		}
		if !strings.Contains(grepLog, sessID+".jsonl") {
			t.Fatalf("expected fallback full-file grep on %s.jsonl; grep log:\n%s", sessID, grepLog)
		}
	})
}

func TestCmdProberPerfMetricsRecorded(t *testing.T) {
	const (
		hostID int64 = 77
		s1           = "11111111-1111-4111-8111-111111111101"
		s2           = "11111111-1111-4111-8111-111111111102"
		s3           = "11111111-1111-4111-8111-111111111103"
	)

	// Verify bucket bounding ("w2s1", "9+" over 9).
	if got := bgCmdWatchedBucket([]string{"w:" + s1, "w:" + s2, "s:" + s3}); got != "w2s1" {
		t.Fatalf("bgCmdWatchedBucket(2w,1s) = %q, want w2s1", got)
	}
	many := make([]string, 0, 22)
	for i := 0; i < 10; i++ {
		many = append(many, fmt.Sprintf("w:11111111-1111-4111-8111-1111111111%02d", i))
	}
	for i := 0; i < 12; i++ {
		many = append(many, fmt.Sprintf("s:22222222-2222-4222-8222-2222222222%02d", i))
	}
	if got := bgCmdWatchedBucket(many); got != "w9+s9+" {
		t.Fatalf("bgCmdWatchedBucket(10w,12s) = %q, want w9+s9+", got)
	}

	s := &Server{perf: perf.New(perf.Options{})}
	outcomes := []error{
		nil,
		context.DeadlineExceeded,
		sshx.ErrBusy,
		errScanBudget,
		sshx.ErrOutputTooLarge,
		errors.New("eof"),
	}
	var call atomic.Int32
	fakeScan := func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
		idx := int(call.Add(1)) - 1
		if idx >= len(outcomes) {
			return map[string][]bgCmd{}, nil, nil, true, nil
		}
		err := outcomes[idx]
		if err != nil {
			return nil, nil, nil, false, err
		}
		return map[string][]bgCmd{s1: {{Task: "b1"}}}, nil, nil, true, nil
	}

	fc := newFakeCmdClock(time.Now().Truncate(time.Second))
	p := newCmdSubProber(s.wrapBgCmdScan(hostID, fakeScan))
	p.clock = fc
	p.hasViewer = func() bool { return false } // disable retry so each advance triggers exactly 1 scan

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.run(ctx)
	}()
	fc.WaitTimersReady(1)

	fc.DoAndWaitReset(func() {
		p.consider("w1:p1", "claude", "working", s1)
		p.consider("w1:p2", "claude", "working", s2)
		p.consider("w1:p3", "claude", "done", s3)
	})
	// Call 1 at t=0 (ok), call 2 at t=5s (timeout), then calls 3..6 at +3m each.
	fc.Advance(6 * time.Second)
	for i := 0; i < 4; i++ {
		fc.Advance(cmdIdleViewerEvery)
	}
	cancel()
	<-done

	if got := call.Load(); got != int32(len(outcomes)) {
		t.Fatalf("expected %d scans, got %d", len(outcomes), got)
	}
	snap := s.perf.Snapshot()
	op, ok := snap.Ops["bgcmd.scan"]
	if !ok {
		t.Fatalf("missing bgcmd.scan op in perf snapshot: %+v", snap.Ops)
	}
	if op.Count != len(outcomes) {
		t.Fatalf("bgcmd.scan count = %d, want %d", op.Count, len(outcomes))
	}
	wantOutcomes := map[string]int{
		"ok":      1,
		"timeout": 1,
		"busy":    1,
		"budget":  2, // errScanBudget + sshx.ErrOutputTooLarge
		"error":   1,
	}
	for k, want := range wantOutcomes {
		if got := op.Outcomes[k]; got != want {
			t.Errorf("bgcmd.scan outcome[%q] = %d, want %d (all=%+v)", k, got, want, op.Outcomes)
		}
	}
	if op.P50Ms == nil {
		t.Errorf("expected bgcmd.scan to record latency percentiles")
	}
	hostKey := strconv.FormatInt(hostID, 10)
	if op.ByHost[hostKey].Count != len(outcomes) {
		t.Errorf("bgcmd.scan by_host[%s] = %+v, want count %d", hostKey, op.ByHost[hostKey], len(outcomes))
	}
	if op.ByBucket["w2s1"].Count != len(outcomes) {
		t.Errorf("bgcmd.scan by_bucket[w2s1] = %+v, want count %d", op.ByBucket["w2s1"], len(outcomes))
	}
}

func TestCmdProberViewerAwareCadenceBounds(t *testing.T) {
	const sessID = "22222222-2222-4222-8222-222222222201"
	baseTime := time.Now().Truncate(time.Second)

	t.Run("idle_viewer_10m_bounded_and_viewer_arrival_catches_up_within_1s", func(t *testing.T) {
		fc := newFakeCmdClock(baseTime)
		var viewer atomic.Bool
		var mu sync.Mutex
		var scanTimes []time.Time

		p := newCmdSubProber(func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			mu.Lock()
			scanTimes = append(scanTimes, fc.Now())
			mu.Unlock()
			return map[string][]bgCmd{sessID: {{Task: "b1", Title: "dev"}}}, nil, map[string]map[string]bool{sessID: {"b1": true}}, true, nil
		})
		p.clock = fc
		p.hasViewer = viewer.Load

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.run(ctx)
		}()
		fc.WaitTimersReady(1)

		// Enter working while no viewer is watching; settle startup (t=0 + soon=5s).
		fc.DoAndWaitReset(func() {
			p.consider("w1:p1", "claude", "working", sessID)
		})
		fc.Advance(6 * time.Second)

		mu.Lock()
		baseCount := len(scanTimes)
		mu.Unlock()

		// Advance 10 minutes with no viewer: 3m cadence yields <= 4 scans (1m cadence would be 10).
		fc.Advance(10 * time.Minute)
		mu.Lock()
		idleScans := len(scanTimes) - baseCount
		lastBeforeArrival := scanTimes[len(scanTimes)-1]
		mu.Unlock()
		if idleScans > 4 || idleScans < 3 {
			t.Fatalf("idle 10m scan count = %d, want 3..4 (scans=%v)", idleScans, scanTimes)
		}

		// Advance until exactly 2m after the last idle scan (1m before next 3m scan).
		sinceLast := fc.Now().Sub(lastBeforeArrival)
		if sinceLast < 2*time.Minute {
			fc.Advance(2*time.Minute - sinceLast)
		}
		mu.Lock()
		countAt2m := len(scanTimes)
		mu.Unlock()

		// Flip viewer flag and deliver viewer-active event -> must scan within 1s (500ms debounce).
		arrivedAt := fc.Now()
		viewer.Store(true)
		fc.DoAndWaitReset(func() {
			p.onViewerActive()
		})
		fc.Advance(time.Second)

		mu.Lock()
		afterCount := len(scanTimes)
		var catchupAt time.Time
		if afterCount > countAt2m {
			catchupAt = scanTimes[countAt2m]
		}
		mu.Unlock()
		if afterCount != countAt2m+1 {
			t.Fatalf("expected 1 catch-up scan within 1s of viewer arrival, got %d", afterCount-countAt2m)
		}
		delay := catchupAt.Sub(arrivedAt)
		if delay < cmdViewerDebounce || delay > time.Second {
			t.Fatalf("catch-up scan delay = %v, want in [%v, 1s]", delay, cmdViewerDebounce)
		}

		cancel()
		<-done
	})

	t.Run("sessions_poll_10s_fallback_keeps_1m_cadence_without_ws", func(t *testing.T) {
		const (
			userID int64 = 11
			hostID int64 = 22
		)
		fc := newFakeCmdClock(baseTime)
		hub := newEventHub(nil)
		defer hub.Close()
		hub.SetNowForTest(fc.Now)

		if hub.HasActiveHostViewer(userID, hostID) {
			t.Fatal("expected HasActiveHostViewer=false before any WS or poll")
		}

		var scans atomic.Int32
		p := newCmdSubProber(func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			scans.Add(1)
			return map[string][]bgCmd{}, nil, nil, true, nil
		})
		p.clock = fc
		p.hasViewer = func() bool { return hub.HasActiveHostViewer(userID, hostID) }

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.run(ctx)
		}()
		fc.WaitTimersReady(1)

		hub.NoteSessionsPoll(userID)
		if !hub.HasActiveHostViewer(userID, hostID) {
			t.Fatal("expected HasActiveHostViewer=true right after GET /api/sessions poll")
		}

		fc.DoAndWaitReset(func() {
			p.consider("w1:p1", "claude", "working", sessID)
		})
		fc.Advance(6 * time.Second)
		before := scans.Load()

		// Keep polling every 5s (simulating active foreground tab without WS) for 5 minutes.
		for step := 0; step < 60; step++ {
			hub.NoteSessionsPoll(userID)
			fc.Advance(5 * time.Second)
		}
		got := scans.Load() - before
		if got != 5 {
			t.Fatalf("with 10s /api/sessions heartbeat and no WS, 5m scan count = %d, want 5", got)
		}

		// Stop polling for 11s: hidden tab (30s poll) must not count as active.
		fc.Advance(11 * time.Second)
		if hub.HasActiveHostViewer(userID, hostID) {
			t.Fatal("expected HasActiveHostViewer=false after 11s without /api/sessions poll")
		}

		cancel()
		<-done
	})

	t.Run("ws_focus_and_watch_viewer_predicate", func(t *testing.T) {
		const (
			userID int64 = 3
			hostA  int64 = 10
			hostB  int64 = 20
		)
		fc := newFakeCmdClock(baseTime)
		hub := newEventHub(nil)
		defer hub.Close()
		hub.SetNowForTest(fc.Now)

		sub := newEventSub(userID)
		hub.addSub(sub)
		defer hub.removeSub(sub)

		sub.mu.Lock()
		sub.watchedHosts[hostA] = struct{}{}
		sub.mu.Unlock()

		if hub.HasActiveHostViewer(userID, hostA) {
			t.Fatal("unfocused watched host must not count as active viewer")
		}
		sub.setFocused(true, "", fc.Now(), hub.getFocusTTL())
		if !hub.HasActiveHostViewer(userID, hostA) {
			t.Fatal("focused watched hostA must count as active viewer")
		}
		if hub.HasActiveHostViewer(userID, hostB) {
			t.Fatal("unwatched hostB must not count as active viewer")
		}
		if hub.HasActiveHostViewer(userID+1, hostA) {
			t.Fatal("other user must not inherit hostA viewer state")
		}
		fc.Advance(DefaultEventFocusTTL + time.Second)
		if hub.HasActiveHostViewer(userID, hostA) {
			t.Fatal("expired focus must not count as active viewer")
		}

		// Verify visibility.set reports false->true transitions only.
		var vis visibility
		s1, s2 := &liveSocket{}, &liveSocket{}
		if !vis.set("sess-1", s1, true) {
			t.Fatal("first visible socket must report becameWatched=true")
		}
		if vis.set("sess-1", s2, true) {
			t.Fatal("second visible socket while already watched must report false")
		}
		vis.set("sess-1", s1, false)
		vis.set("sess-1", s2, false)
		if !vis.set("sess-1", s1, true) {
			t.Fatal("returning to visible from hidden must report becameWatched=true")
		}

		// Verify eventHub callback invokes cmdHostHub.onViewerActive.
		var gotUser, gotHost int64
		hub.SetOnHostViewerActive(func(uid, hid int64) {
			gotUser, gotHost = uid, hid
		})
		hub.notifyHostViewersActive(userID, []int64{hostA})
		if gotUser != userID || gotHost != hostA {
			t.Fatalf("notifyHostViewersActive delivered (%d, %d), want (%d, %d)", gotUser, gotHost, userID, hostA)
		}
	})

	t.Run("transient_error_retries_once_at_10s_only_when_viewed", func(t *testing.T) {
		fc := newFakeCmdClock(baseTime)
		var viewer atomic.Bool
		viewer.Store(true)
		var mu sync.Mutex
		var retErr error
		var scanTimes []time.Time
		setErr := func(e error) {
			mu.Lock()
			retErr = e
			mu.Unlock()
		}

		p := newCmdSubProber(func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			mu.Lock()
			scanTimes = append(scanTimes, fc.Now())
			err := retErr
			mu.Unlock()
			if err != nil {
				return nil, nil, nil, false, err
			}
			return map[string][]bgCmd{}, nil, nil, true, nil
		})
		p.clock = fc
		p.hasViewer = viewer.Load

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.run(ctx)
		}()
		fc.WaitTimersReady(1)

		// First start with a successful scan + settle soon=5s so we test cleanly from steady state.
		setErr(nil)
		fc.DoAndWaitReset(func() {
			p.consider("w1:p1", "claude", "working", sessID)
		})
		fc.Advance(6 * time.Second)

		// Next regular scan at +59s (t=1m05s) fails with ErrBusy.
		setErr(sshx.ErrBusy)
		mu.Lock()
		beforeBusy := len(scanTimes)
		mu.Unlock()

		fc.Advance(60 * time.Second) // reaches t=1m06s: 1 failed scan at 1m05s, retry scheduled for 1m15s
		mu.Lock()
		if len(scanTimes) != beforeBusy+1 {
			mu.Unlock()
			t.Fatalf("expected 1 failed scan, got %d", len(scanTimes)-beforeBusy)
		}
		failAt := scanTimes[beforeBusy]
		mu.Unlock()

		// 8s after failure: retry must not have fired yet.
		fc.Advance(8 * time.Second)
		mu.Lock()
		if len(scanTimes) != beforeBusy+1 {
			mu.Unlock()
			t.Fatalf("retry fired too early: %v", scanTimes[beforeBusy:])
		}
		mu.Unlock()

		// At +10s after failure: single retry fires (and also fails with ErrBusy).
		fc.Advance(2 * time.Second)
		mu.Lock()
		if len(scanTimes) != beforeBusy+2 {
			mu.Unlock()
			t.Fatalf("expected 1 retry at +10s, got %d scans: %v", len(scanTimes)-beforeBusy, scanTimes[beforeBusy:])
		}
		retryAt := scanTimes[beforeBusy+1]
		mu.Unlock()
		if retryAt.Sub(failAt) != cmdRetryDelay {
			t.Fatalf("retry delay = %v, want %v", retryAt.Sub(failAt), cmdRetryDelay)
		}

		// Advancing another 45s (total 55s after retry): must NOT retry a second time!
		fc.Advance(45 * time.Second)
		mu.Lock()
		if len(scanTimes) != beforeBusy+2 {
			mu.Unlock()
			t.Fatalf("retried more than once: %v", scanTimes[beforeBusy:])
		}
		mu.Unlock()

		// Succeed once so retryUsed resets, then test context.DeadlineExceeded retries once too.
		setErr(nil)
		fc.Advance(20 * time.Second) // hits regular scan at retryAt + 1m
		setErr(context.DeadlineExceeded)
		mu.Lock()
		beforeTimeout := len(scanTimes)
		mu.Unlock()
		fc.Advance(60 * time.Second) // 1 timeout scan
		fc.Advance(10 * time.Second) // 1 retry at +10s
		fc.Advance(40 * time.Second) // no second retry
		mu.Lock()
		if len(scanTimes) != beforeTimeout+2 {
			mu.Unlock()
			t.Fatalf("timeout error expected 1 scan + 1 retry, got %d: %v", len(scanTimes)-beforeTimeout, scanTimes[beforeTimeout:])
		}
		mu.Unlock()

		// Succeed once so retryUsed resets, then test errScanBudget does NOT retry.
		setErr(nil)
		fc.Advance(25 * time.Second) // hits regular scan
		setErr(errScanBudget)
		mu.Lock()
		beforeBudget := len(scanTimes)
		mu.Unlock()
		fc.Advance(60 * time.Second) // 1 budget scan
		fc.Advance(30 * time.Second) // no retry at +10s
		mu.Lock()
		if len(scanTimes) != beforeBudget+1 {
			mu.Unlock()
			t.Fatalf("budget error must not trigger 10s retry: got %d scans", len(scanTimes)-beforeBudget)
		}
		mu.Unlock()

		// Switch to no viewer: ErrBusy must NOT retry at +10s (waits full 3m idle cadence).
		setErr(nil)
		fc.Advance(35 * time.Second) // regular scan succeeds, resets retryUsed
		viewer.Store(false)
		setErr(sshx.ErrBusy)
		mu.Lock()
		beforeIdleBusy := len(scanTimes)
		mu.Unlock()
		// Trigger the next scheduled scan (fails with ErrBusy while viewer=false).
		fc.Advance(cmdEvery)
		mu.Lock()
		if len(scanTimes) != beforeIdleBusy+1 {
			mu.Unlock()
			t.Fatalf("expected 1 idle ErrBusy scan, got %d", len(scanTimes)-beforeIdleBusy)
		}
		idleFailAt := scanTimes[beforeIdleBusy]
		mu.Unlock()
		// Advance 2m59s after the idle failure: must be 0 retries.
		fc.Advance(cmdIdleViewerEvery - time.Second - fc.Now().Sub(idleFailAt))
		mu.Lock()
		if len(scanTimes) != beforeIdleBusy+1 {
			mu.Unlock()
			t.Fatalf("idle viewer ErrBusy must not retry, got %d scans: %v", len(scanTimes)-beforeIdleBusy, scanTimes[beforeIdleBusy:])
		}
		mu.Unlock()

		cancel()
		<-done
	})

	t.Run("idle_kept_relaxed_prevents_expiry_between_3m_scans", func(t *testing.T) {
		fc := newFakeCmdClock(baseTime)
		var viewer atomic.Bool
		var mode atomic.Int32 // 0=ok, 1=errScanBudget (preserves p.at)

		p := newCmdSubProber(func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			if mode.Load() == 1 {
				return nil, nil, nil, false, errScanBudget
			}
			return map[string][]bgCmd{sessID: {{Task: "b1", Title: "server"}}}, nil, nil, true, nil
		})
		p.clock = fc
		p.hasViewer = viewer.Load

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.run(ctx)
		}()
		fc.WaitTimersReady(1)

		fc.DoAndWaitReset(func() {
			p.consider("w1:p1", "claude", "done", sessID)
		})
		fc.Advance(6 * time.Second)

		readCount := func() int {
			sum := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Status: "done", Session: sessID}}}}}
			p.decorate(&sum)
			return sum.Workspaces[0].Agents[0].BgCmds
		}
		if got := readCount(); got != 1 {
			t.Fatalf("initial BgCmds = %d, want 1", got)
		}

		// Subsequent scans hit budget overflow so p.at remains at t=5s.
		mode.Store(1)
		// Advance 4 minutes (> active cmdKept=3m, < cmdIdleViewerKept=7m): must NOT expire.
		fc.Advance(4 * time.Minute)
		if got := readCount(); got != 1 {
			t.Fatalf("idle kept expired prematurely at +4m (cmdKept=%v, cmdIdleViewerKept=%v): BgCmds = %d", cmdKept, cmdIdleViewerKept, got)
		}

		// Returning viewer before catch-up scan completes must not flash empty either.
		viewer.Store(true)
		if got := readCount(); got != 1 {
			t.Fatalf("switching from idle to active flashed empty before catch-up scan: BgCmds = %d", got)
		}

		// Still failing with budget past 7m01s from p.at: expires naturally.
		viewer.Store(false)
		fc.Advance(4 * time.Minute) // total > 8m since p.at
		if got := readCount(); got != 0 {
			t.Fatalf("expected stale result to expire past idleKept (%v), got BgCmds = %d", cmdIdleViewerKept, got)
		}

		cancel()
		<-done
	})
}

func TestCmdProberSameHostDedup(t *testing.T) {
	const (
		sess1     = "33333333-3333-4333-8333-333333333301"
		sess2     = "33333333-3333-4333-8333-333333333302"
		sess3     = "33333333-3333-4333-8333-333333333303"
		sessOther = "44444444-4444-4444-8444-444444444401"
	)

	fc := newFakeCmdClock(time.Now().Truncate(time.Second))
	var hub cmdHostHub
	hub.setClockForTest(fc)
	hub.setViewer(func(ownerID, hostID int64) bool { return true })
	defer hub.close()

	keyA := cmdHostKey{ownerID: 1, hostID: 10, hostConfig: "host10-cfg"}
	keyB := cmdHostKey{ownerID: 1, hostID: 20, hostConfig: "host20-cfg"}

	var muA sync.Mutex
	var scansA [][]string
	var scanErrA error
	var scanRev atomic.Int32
	makeScanA := func() cmdScanFunc {
		return func(_ context.Context, watched []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			cp := append([]string(nil), watched...)
			slices.Sort(cp)
			muA.Lock()
			scansA = append(scansA, cp)
			err := scanErrA
			muA.Unlock()
			if err != nil {
				return nil, nil, nil, false, err
			}
			rev := scanRev.Load()
			return map[string][]bgCmd{
					sess1: {{Task: fmt.Sprintf("t1-%d", rev), Title: "cmd1"}},
					sess2: {{Task: fmt.Sprintf("t2-%d", rev), Title: "cmd2"}},
					sess3: {{Task: fmt.Sprintf("t3-%d", rev), Title: "cmd3"}},
				},
				nil,
				map[string]map[string]bool{
					sess1: {fmt.Sprintf("t1-%d", rev): true},
					sess2: {fmt.Sprintf("t2-%d", rev): true},
				},
				true,
				nil
		}
	}

	p1 := newCmdSubProber(nil)
	p2 := newCmdSubProber(nil)
	p3 := newCmdSubProber(nil)

	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel1()
	defer cancel2()
	defer cancel3()

	hub.attach(ctx1, keyA, p1, makeScanA(), nil)
	fc.WaitTimersReady(1)
	hub.attach(ctx2, keyA, p2, makeScanA(), nil)
	hub.attach(ctx3, keyA, p3, makeScanA(), nil)

	// Each prober watches a different session on the same host.
	fc.DoAndWaitReset(func() {
		p1.consider("w1:p1", "claude", "working", sess1)
		p2.consider("w2:p1", "claude", "working", sess2)
		p3.consider("w3:p1", "claude", "done", sess3)
	})

	// Advance 5 minutes: shared runner should scan <= 6 times (not 18).
	fc.Advance(5 * time.Minute)

	muA.Lock()
	count5m := len(scansA)
	lastWatched := scansA[len(scansA)-1]
	muA.Unlock()
	if count5m == 0 || count5m > 6 {
		t.Fatalf("same-host 3 probers over 5m ran %d scans, want 1..6", count5m)
	}
	wantUnion := []string{"s:" + sess3, "w:" + sess1, "w:" + sess2}
	slices.Sort(wantUnion)
	if !slices.Equal(lastWatched, wantUnion) {
		t.Fatalf("shared scan watched = %v, want union %v", lastWatched, wantUnion)
	}

	readTask := func(p *cmdProber, pane, status, sid string) string {
		sum := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: pane, Agent: "claude", Status: status, Session: sid}}}}}
		p.decorate(&sum)
		if len(sum.Workspaces[0].Agents[0].BgCmdList) == 0 {
			return ""
		}
		return sum.Workspaces[0].Agents[0].BgCmdList[0].Task
	}
	if got := readTask(p1, "w1:p1", "working", sess1); got != "t1-0" {
		t.Fatalf("p1 task = %q, want t1-0", got)
	}
	if got := readTask(p2, "w2:p1", "working", sess2); got != "t2-0" {
		t.Fatalf("p2 task = %q, want t2-0", got)
	}
	if got := readTask(p3, "w3:p1", "done", sess3); got != "t3-0" {
		t.Fatalf("p3 task = %q, want t3-0", got)
	}

	// Different host must NOT share with keyA.
	var muB sync.Mutex
	var scansB [][]string
	pOther := newCmdSubProber(nil)
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	hub.attach(ctxB, keyB, pOther, func(_ context.Context, watched []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
		muB.Lock()
		scansB = append(scansB, append([]string(nil), watched...))
		muB.Unlock()
		return map[string][]bgCmd{sessOther: {{Task: "other-1"}}}, nil, map[string]map[string]bool{sessOther: {"other-1": true}}, true, nil
	}, nil)
	fc.WaitTimersReady(2)
	fc.DoAndWaitReset(func() {
		pOther.consider("w9:p1", "claude", "working", sessOther)
	})
	fc.Advance(2 * time.Minute)
	muB.Lock()
	if len(scansB) == 0 || !slices.Equal(scansB[len(scansB)-1], []string{"w:" + sessOther}) {
		muB.Unlock()
		t.Fatalf("other host scans = %v, want isolated [w:%s]", scansB, sessOther)
	}
	muB.Unlock()

	// Closing p1 (the first attached prober whose scan func was being used)
	// must NOT break scanning for p2 and p3.
	cancel1()
	// Wait deterministically for p1's detach goroutine to remove it from keyA's runner.
	for {
		hub.mu.Lock()
		r := hub.hosts[keyA]
		n := 0
		if r != nil {
			r.mu.Lock()
			n = len(r.members)
			r.mu.Unlock()
		}
		hub.mu.Unlock()
		if n == 2 {
			break
		}
		runtime.Gosched()
	}

	scanRev.Store(1)
	muA.Lock()
	beforeAfterClose := len(scansA)
	muA.Unlock()
	fc.Advance(2 * time.Minute)
	muA.Lock()
	afterCloseCount := len(scansA) - beforeAfterClose
	afterCloseWatched := scansA[len(scansA)-1]
	muA.Unlock()
	if afterCloseCount < 2 {
		t.Fatalf("expected p2/p3 to keep scanning after p1 closed, got %d scans", afterCloseCount)
	}
	wantRemaining := []string{"s:" + sess3, "w:" + sess2}
	slices.Sort(wantRemaining)
	if !slices.Equal(afterCloseWatched, wantRemaining) {
		t.Fatalf("watched after p1 closed = %v, want %v", afterCloseWatched, wantRemaining)
	}
	if got := readTask(p2, "w2:p1", "working", sess2); got != "t2-1" {
		t.Fatalf("p2 task after p1 closed = %q, want t2-1", got)
	}
	if got := readTask(p3, "w3:p1", "done", sess3); got != "t3-1" {
		t.Fatalf("p3 task after p1 closed = %q, want t3-1", got)
	}

	// Budget error preserves previous results on every remaining prober.
	muA.Lock()
	scanErrA = errScanBudget
	muA.Unlock()
	fc.Advance(time.Minute)
	if got := readTask(p2, "w2:p1", "working", sess2); got != "t2-1" {
		t.Fatalf("errScanBudget wiped p2: got %q, want t2-1", got)
	}
	if got := readTask(p3, "w3:p1", "done", sess3); got != "t3-1" {
		t.Fatalf("errScanBudget wiped p3: got %q, want t3-1", got)
	}

	// Non-budget failure clears results on every remaining prober.
	muA.Lock()
	scanErrA = errors.New("ssh error")
	muA.Unlock()
	fc.Advance(time.Minute)
	if got := readTask(p2, "w2:p1", "working", sess2); got != "" {
		t.Fatalf("non-budget error should clear p2: got %q", got)
	}
	if got := readTask(p3, "w3:p1", "done", sess3); got != "" {
		t.Fatalf("non-budget error should clear p3: got %q", got)
	}
}
