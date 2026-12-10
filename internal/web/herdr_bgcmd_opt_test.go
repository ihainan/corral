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
	resetCh  chan struct{}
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
		resetCh:  make(chan struct{}, 1),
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
	select {
	case t.resetCh <- struct{}{}:
	default:
	}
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
	if idx := slices.Index(c.timers, t); idx >= 0 {
		c.timers = slices.Delete(c.timers, idx, idx+1)
	}
	select {
	case <-t.ch:
	default:
	}
	c.cond.Broadcast()
	c.mu.Unlock()
	return was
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

// WaitTimerDeadline blocks until timer idx exists, is armed, and its deadline
// satisfies pred. Waiting on a specific deadline condition prevents an earlier
// unrelated reset from satisfying the wait prematurely.
func (c *fakeCmdClock) WaitTimerDeadline(idx int, pred func(deadline time.Time) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if idx < len(c.timers) {
			t := c.timers[idx]
			if t.armed && !t.stopped && pred(t.deadline) {
				return
			}
		}
		c.cond.Wait()
	}
}

// FireTimerUntil delivers a tick to timer idx (if armed) and waits for done to
// signal. If a competing wake token causes the goroutine to Reset the timer
// before entering the callback, FireTimerUntil re-fires once Reset occurs.
func (c *fakeCmdClock) FireTimerUntil(idx int, done <-chan struct{}) {
	for {
		c.mu.Lock()
		for idx >= len(c.timers) || !c.timers[idx].armed || c.timers[idx].stopped {
			c.cond.Wait()
		}
		t := c.timers[idx]
		select {
		case <-t.resetCh:
		default:
		}
		if t.deadline.After(c.now) {
			c.now = t.deadline
		}
		t.armed = false
		t.ch <- c.now
		c.mu.Unlock()

		select {
		case <-done:
			return
		case <-t.resetCh:
			select {
			case <-done:
				return
			default:
			}
		}
	}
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

// TestCmdScanBgIDTailFallback verifies that:
//   - bgid lookup reads the trailing 256 KiB first (avoiding full-file bgid
//     grep when present near EOF) and falls back to full-file grep when the
//     matching line lies >256 KiB before EOF;
//   - description lookup preserves full-file first-match semantics even when a
//     later line inside the last 256 KiB mentions the same tool_use id with a
//     different description.
func TestCmdScanBgIDTailFallback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	const sessID = "cccccccc-1111-4222-8333-444444444403"

	runCase := func(t *testing.T, padBytes int, trailingDecoy string) (bgIDs map[string]map[string]bool, cmds []bgCmd, grepLog string) {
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
		if trailingDecoy != "" {
			sb.WriteString(trailingDecoy + "\n")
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

	hasFullBgIDGrep := func(grepLog string) bool {
		for _, line := range strings.Split(grepLog, "\n") {
			if strings.Contains(line, `-o "backgroundTaskId":"[A-Za-z0-9_-]*"`) && strings.Contains(line, sessID+".jsonl") {
				return true
			}
		}
		return false
	}

	t.Run("within_256KiB_bgid_uses_tail_without_full_bgid_grep", func(t *testing.T) {
		bgIDs, cmds, grepLog := runCase(t, 0, "")
		if !bgIDs[sessID]["btTail01"] {
			t.Fatalf("expected bgid btTail01, got %+v", bgIDs)
		}
		if len(cmds) != 1 || cmds[0].Desc != "Build release artifacts" {
			t.Fatalf("expected desc 'Build release artifacts', got %+v", cmds)
		}
		if hasFullBgIDGrep(grepLog) {
			t.Fatalf("expected bgid tail-only hit without direct full-file bgid grep on %s.jsonl; grep log:\n%s", sessID, grepLog)
		}
	})

	t.Run("beyond_256KiB_bgid_falls_back_and_desc_preserves_first_match", func(t *testing.T) {
		// Place a later realistic JSONL record inside the last 256 KiB containing
		// literal "id":"toolu_TF1" with a different description; full-file
		// first-match must still return the original description.
		decoy := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_TF1","name":"Bash","input":{"command":"sleep 30","description":"Later decoy description","run_in_background":true}}]}}`
		bgIDs, cmds, grepLog := runCase(t, 300*1024, decoy)
		if !bgIDs[sessID]["btTail01"] {
			t.Fatalf("expected fallback bgid btTail01, got %+v", bgIDs)
		}
		if len(cmds) != 1 || cmds[0].Desc != "Build release artifacts" {
			t.Fatalf("expected first-match desc 'Build release artifacts', got %+v", cmds)
		}
		if !hasFullBgIDGrep(grepLog) {
			t.Fatalf("expected fallback full-file bgid grep on %s.jsonl; grep log:\n%s", sessID, grepLog)
		}
	})
}

func TestCmdProberPerfMetricsRecorded(t *testing.T) {
	const (
		hostID     int64 = 77
		tmuxHostID int64 = 88
		s1               = "11111111-1111-4111-8111-111111111101"
		s2               = "11111111-1111-4111-8111-111111111102"
		s3               = "11111111-1111-4111-8111-111111111103"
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
	type scanCase struct {
		whole bool
		err   error
	}
	cases := []scanCase{
		{whole: true, err: nil},
		{whole: false, err: nil}, // incomplete ("more" or missing /proc) must NOT record as ok
		{whole: false, err: context.DeadlineExceeded},
		{whole: false, err: sshx.ErrBusy},
		{whole: false, err: errScanBudget},
		{whole: false, err: sshx.ErrOutputTooLarge},
		{whole: false, err: errors.New("eof")},
	}
	var call atomic.Int32
	fakeScan := func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
		idx := int(call.Add(1)) - 1
		if idx >= len(cases) {
			return map[string][]bgCmd{}, nil, nil, true, nil
		}
		tc := cases[idx]
		if tc.err != nil {
			return nil, nil, nil, false, tc.err
		}
		return map[string][]bgCmd{s1: {{Task: "b1"}}}, nil, nil, tc.whole, nil
	}

	t0 := time.Now().Truncate(time.Second)
	fc := newFakeCmdClock(t0)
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

	p.consider("w1:p1", "claude", "working", s1)
	p.consider("w1:p2", "claude", "working", s2)
	p.consider("w1:p3", "claude", "done", s3)
	fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(t0) })

	// Call 1 at t=0 (ok), call 2 at t=5s (incomplete), then calls 3..7 at +3m each.
	fc.Advance(6 * time.Second)
	for i := 0; i < 5; i++ {
		fc.Advance(cmdIdleViewerEvery)
	}
	cancel()
	<-done

	if got := call.Load(); got != int32(len(cases)) {
		t.Fatalf("expected %d herdr scans, got %d", len(cases), got)
	}

	// Verify tmux scan wrapper also records bgcmd.scan (including incomplete & busy).
	tmuxCases := []scanCase{
		{whole: true, err: nil},
		{whole: false, err: nil},
		{whole: false, err: sshx.ErrBusy},
	}
	var tmuxIdx int
	tmuxWrapped := s.wrapTmuxBgCmdScan(tmuxHostID, func(_ context.Context) (map[string][]bgCmd, bool, error) {
		tc := tmuxCases[tmuxIdx]
		tmuxIdx++
		return nil, tc.whole, tc.err
	})
	for range tmuxCases {
		_, _, _ = tmuxWrapped(context.Background())
	}

	snap := s.perf.Snapshot()
	op, ok := snap.Ops["bgcmd.scan"]
	if !ok {
		t.Fatalf("missing bgcmd.scan op in perf snapshot: %+v", snap.Ops)
	}
	wantTotal := len(cases) + len(tmuxCases)
	if op.Count != wantTotal {
		t.Fatalf("bgcmd.scan count = %d, want %d", op.Count, wantTotal)
	}
	wantOutcomes := map[string]int{
		"ok":         2, // 1 herdr + 1 tmux
		"incomplete": 2, // 1 herdr + 1 tmux
		"timeout":    1,
		"busy":       2, // 1 herdr + 1 tmux
		"budget":     2, // errScanBudget + sshx.ErrOutputTooLarge
		"error":      1,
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
	if op.ByHost[hostKey].Count != len(cases) {
		t.Errorf("bgcmd.scan by_host[%s] = %+v, want count %d", hostKey, op.ByHost[hostKey], len(cases))
	}
	tmuxHostKey := strconv.FormatInt(tmuxHostID, 10)
	if op.ByHost[tmuxHostKey].Count != len(tmuxCases) {
		t.Errorf("bgcmd.scan by_host[%s] (tmux) = %+v, want count %d", tmuxHostKey, op.ByHost[tmuxHostKey], len(tmuxCases))
	}
	if op.ByBucket["w2s1"].Count != len(cases) {
		t.Errorf("bgcmd.scan by_bucket[w2s1] = %+v, want count %d", op.ByBucket["w2s1"], len(cases))
	}
	if op.ByBucket["w0s0"].Count != len(tmuxCases) {
		t.Errorf("bgcmd.scan by_bucket[w0s0] (tmux) = %+v, want count %d", op.ByBucket["w0s0"], len(tmuxCases))
	}
}

func TestCmdProberViewerAwareCadenceBounds(t *testing.T) {
	const sessID = "22222222-2222-4222-8222-222222222201"
	baseTime := time.Now().Truncate(time.Second)

	t.Run("idle_viewer_10m_bounded_and_eventhub_focus_watch_catches_up_within_debounce", func(t *testing.T) {
		const (
			userID int64 = 11
			hostID int64 = 22
			host2  int64 = 23
		)
		fc := newFakeCmdClock(baseTime)
		evHub := newEventHub(nil)
		defer evHub.Close()
		evHub.SetNowForTest(fc.Now)

		var hostHub cmdHostHub
		hostHub.setClockForTest(fc)
		hostHub.setViewer(evHub.HasActiveHostViewer)
		evHub.SetOnHostViewerActive(hostHub.onViewerActive)
		defer hostHub.close()

		sub := newEventSub(userID)
		evHub.addSub(sub)
		defer evHub.removeSub(sub)
		// Watching hostID while unfocused: not an active viewer yet.
		evHub.handleSubWatch(sub, []int64{hostID})

		var mu sync.Mutex
		var scanTimes []time.Time
		p := newCmdSubProber(nil)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hostHub.attach(ctx, cmdHostKey{ownerID: userID, hostID: hostID, hostConfig: "cfg"}, p, func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			mu.Lock()
			scanTimes = append(scanTimes, fc.Now())
			mu.Unlock()
			return map[string][]bgCmd{sessID: {{Task: "b1", Title: "dev"}}}, nil, map[string]map[string]bool{sessID: {"b1": true}}, true, nil
		}, nil)
		fc.WaitTimersReady(1)

		p.consider("w1:p1", "claude", "working", sessID)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(baseTime) })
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

		// Trigger through real eventHub focus transition (not direct p.onViewerActive).
		arrivedAt := fc.Now()
		evHub.handleSubFocus(sub, true, "")
		wantDue := arrivedAt.Add(cmdViewerDebounce)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return dl.Equal(wantDue) })

		// Upper bound 1.5x cmdViewerDebounce (750ms) distinguishes 500ms debounce from slower delays.
		maxBound := cmdViewerDebounce * 3 / 2
		fc.Advance(maxBound)

		mu.Lock()
		afterCount := len(scanTimes)
		var catchupAt time.Time
		if afterCount > countAt2m {
			catchupAt = scanTimes[countAt2m]
		}
		mu.Unlock()
		if afterCount != countAt2m+1 {
			t.Fatalf("expected 1 catch-up scan within %v of focus event, got %d", maxBound, afterCount-countAt2m)
		}
		delay := catchupAt.Sub(arrivedAt)
		if delay < cmdViewerDebounce || delay > maxBound {
			t.Fatalf("catch-up scan delay = %v, want in [%v, %v]", delay, cmdViewerDebounce, maxBound)
		}

		// A heartbeat focus refresh while already focused (e.g. 30s ping) must NOT trigger early catch-up.
		fc.Advance(20 * time.Second)
		mu.Lock()
		beforePing := len(scanTimes)
		mu.Unlock()
		evHub.handleSubFocus(sub, true, "")
		fc.Advance(2 * time.Second)
		mu.Lock()
		if len(scanTimes) != beforePing {
			mu.Unlock()
			t.Fatalf("repeated focused=true ping triggered spurious catch-up scan")
		}
		mu.Unlock()

		// Adding a newly watched host while focused triggers catch-up on that host via handleSubWatch.
		var scans2 atomic.Int32
		p2 := newCmdSubProber(nil)
		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		hostHub.attach(ctx2, cmdHostKey{ownerID: userID, hostID: host2, hostConfig: "cfg2"}, p2, func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			scans2.Add(1)
			return map[string][]bgCmd{}, nil, nil, true, nil
		}, nil)
		fc.WaitTimersReady(2)
		now2 := fc.Now()
		p2.consider("w2:p1", "claude", "working", sessID)
		fc.WaitTimerDeadline(1, func(dl time.Time) bool { return !dl.After(now2) })
		fc.Advance(20 * time.Second) // past 10s stale window while host2 is unwatched
		beforeWatch2 := scans2.Load()
		watchAt := fc.Now()
		evHub.handleSubWatch(sub, []int64{hostID, host2})
		fc.WaitTimerDeadline(1, func(dl time.Time) bool { return dl.Equal(watchAt.Add(cmdViewerDebounce)) })
		fc.Advance(maxBound)
		if got := scans2.Load() - beforeWatch2; got != 1 {
			t.Fatalf("handleSubWatch adding host2 expected 1 catch-up scan within %v, got %d", maxBound, got)
		}
	})

	t.Run("terminal_visibility_keeps_1m_cadence_and_wakes_on_vis_set", func(t *testing.T) {
		const (
			userID int64 = 15
			hostID int64 = 25
		)
		fc := newFakeCmdClock(baseTime)
		evHub := newEventHub(nil)
		defer evHub.Close()
		evHub.SetNowForTest(fc.Now)

		var vis visibility
		var hostHub cmdHostHub
		hostHub.setClockForTest(fc)
		hostHub.setViewer(evHub.HasActiveHostViewer)
		defer hostHub.close()

		var mu sync.Mutex
		var scanTimes []time.Time
		p := newCmdSubProber(nil)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hostHub.attach(ctx, cmdHostKey{ownerID: userID, hostID: hostID, hostConfig: "cfg"}, p, func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			mu.Lock()
			scanTimes = append(scanTimes, fc.Now())
			mu.Unlock()
			return map[string][]bgCmd{}, nil, nil, true, nil
		}, func() bool {
			return vis.watched("term-sess-1")
		})
		fc.WaitTimersReady(1)

		p.consider("w1:p1", "claude", "working", sessID)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(baseTime) })
		fc.Advance(6 * time.Second)

		// Hidden terminal and no WS: 3m cadence (advance 2m -> 0 scans).
		mu.Lock()
		beforeIdle := len(scanTimes)
		mu.Unlock()
		fc.Advance(2 * time.Minute)
		mu.Lock()
		if len(scanTimes) != beforeIdle {
			mu.Unlock()
			t.Fatalf("expected 0 scans during 2m hidden window, got %d", len(scanTimes)-beforeIdle)
		}
		mu.Unlock()

		// Terminal becomes visible via s.vis.set -> triggers catch-up scan within 1.5x debounce.
		ls := &liveSocket{}
		visAt := fc.Now()
		if vis.set("term-sess-1", ls, true) {
			hostHub.onViewerActive(userID, hostID)
		} else {
			t.Fatal("first visible socket must return becameWatched=true")
		}
		if vis.set("term-sess-1", &liveSocket{}, true) {
			t.Fatal("second visible socket while already watched must return false")
		}
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return dl.Equal(visAt.Add(cmdViewerDebounce)) })
		fc.Advance(cmdViewerDebounce * 3 / 2)
		mu.Lock()
		if len(scanTimes) != beforeIdle+1 {
			mu.Unlock()
			t.Fatalf("expected 1 catch-up scan after terminal visible, got %d", len(scanTimes)-beforeIdle)
		}
		mu.Unlock()

		// While visible without WS, cadence stays 1m (5 scans in 5m).
		mu.Lock()
		beforeVis5m := len(scanTimes)
		mu.Unlock()
		fc.Advance(5 * time.Minute)
		mu.Lock()
		vis5m := len(scanTimes) - beforeVis5m
		mu.Unlock()
		if vis5m != 5 {
			t.Fatalf("visible terminal 5m scans = %d, want 5", vis5m)
		}

		// Hide terminal: returns to 3m cadence.
		vis.drop("term-sess-1", ls)
		// Drop the second socket too by resetting via fresh drop or clearing visibility.
		vis.mu.Lock()
		delete(vis.seen, "term-sess-1")
		vis.mu.Unlock()
		mu.Lock()
		beforeHidden := len(scanTimes)
		mu.Unlock()
		fc.Advance(10 * time.Minute)
		mu.Lock()
		hidden10m := len(scanTimes) - beforeHidden
		mu.Unlock()
		if hidden10m > 4 {
			t.Fatalf("hidden terminal 10m scans = %d, want <= 4", hidden10m)
		}
	})

	t.Run("ws_focus_and_watch_viewer_predicate_strictly_per_host", func(t *testing.T) {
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

		hub.handleSubWatch(sub, []int64{hostA})
		if hub.HasActiveHostViewer(userID, hostA) {
			t.Fatal("unfocused watched host must not count as active viewer")
		}
		hub.handleSubFocus(sub, true, "")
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
	})

	t.Run("standalone_without_hasViewer_keeps_legacy_cadence_and_no_retry", func(t *testing.T) {
		fc := newFakeCmdClock(baseTime)
		var mu sync.Mutex
		var scanTimes []time.Time
		var retErr error
		setErr := func(e error) {
			mu.Lock()
			retErr = e
			mu.Unlock()
		}

		// Mirrors tmuxCmdsOf: newCmdProber with hasViewer == nil.
		p := newCmdProber(func(_ context.Context) (map[string][]bgCmd, bool, error) {
			mu.Lock()
			scanTimes = append(scanTimes, fc.Now())
			err := retErr
			mu.Unlock()
			if err != nil {
				return nil, false, err
			}
			return map[string][]bgCmd{}, true, nil
		})
		p.clock = fc

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.run(ctx)
		}()
		fc.WaitTimersReady(1)

		p.consider("%1", "claude", "idle", sessID)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(baseTime) })
		fc.Advance(6 * time.Second)

		// ErrBusy must NOT trigger a 10s retry when hasViewer is nil.
		setErr(sshx.ErrBusy)
		mu.Lock()
		beforeBusy := len(scanTimes)
		mu.Unlock()
		fc.Advance(cmdEvery) // triggers regular scan at 1m05s
		fc.Advance(30 * time.Second)
		mu.Lock()
		if len(scanTimes) != beforeBusy+1 {
			mu.Unlock()
			t.Fatalf("hasViewer==nil prober must not retry on ErrBusy: got %d scans: %v", len(scanTimes)-beforeBusy, scanTimes[beforeBusy:])
		}
		mu.Unlock()

		// DeadlineExceeded must NOT trigger a 10s retry either.
		setErr(context.DeadlineExceeded)
		mu.Lock()
		beforeTimeout := len(scanTimes)
		mu.Unlock()
		fc.Advance(30 * time.Second) // reaches next 1m tick
		fc.Advance(30 * time.Second)
		mu.Lock()
		if len(scanTimes) != beforeTimeout+1 {
			mu.Unlock()
			t.Fatalf("hasViewer==nil prober must not retry on timeout: got %d scans", len(scanTimes)-beforeTimeout)
		}
		mu.Unlock()

		// onViewerActive must be a no-op when hasViewer is nil.
		mu.Lock()
		beforeWake := len(scanTimes)
		mu.Unlock()
		p.onViewerActive()
		fc.Advance(2 * time.Second)
		mu.Lock()
		if len(scanTimes) != beforeWake {
			mu.Unlock()
			t.Fatalf("hasViewer==nil prober must ignore onViewerActive")
		}
		mu.Unlock()

		cancel()
		<-done
	})

	t.Run("transient_retry_resets_each_normal_scan_and_cancels_when_viewer_leaves", func(t *testing.T) {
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

		p.consider("w1:p1", "claude", "working", sessID)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(baseTime) })
		fc.Advance(6 * time.Second)

		// Normal scan #1 fails with ErrBusy -> retries once at +10s (fails again) -> no second retry.
		setErr(sshx.ErrBusy)
		mu.Lock()
		before1 := len(scanTimes)
		mu.Unlock()
		fc.Advance(cmdEvery) // normal scan #1 at t=1m05s
		mu.Lock()
		if len(scanTimes) != before1+1 {
			mu.Unlock()
			t.Fatalf("expected 1 failed scan, got %d", len(scanTimes)-before1)
		}
		fail1 := scanTimes[before1]
		mu.Unlock()

		fc.Advance(8 * time.Second)
		mu.Lock()
		if len(scanTimes) != before1+1 {
			mu.Unlock()
			t.Fatalf("retry fired too early")
		}
		mu.Unlock()

		fc.Advance(2 * time.Second) // hits +10s retry (fails with ErrBusy too)
		mu.Lock()
		if len(scanTimes) != before1+2 {
			mu.Unlock()
			t.Fatalf("expected 1 retry at +10s, got %d scans", len(scanTimes)-before1)
		}
		retry1 := scanTimes[before1+1]
		mu.Unlock()
		if retry1.Sub(fail1) != cmdRetryDelay {
			t.Fatalf("retry1 delay = %v, want %v", retry1.Sub(fail1), cmdRetryDelay)
		}

		// Advancing 45s after retry1: must NOT retry a second time.
		fc.Advance(45 * time.Second)
		mu.Lock()
		if len(scanTimes) != before1+2 {
			mu.Unlock()
			t.Fatalf("retried more than once in round 1: %v", scanTimes[before1:])
		}
		mu.Unlock()

		// Next normal scan #2 (at retry1 + 1m) ALSO fails with ErrBusy without any intervening
		// success: retryUsed must reset on normal scan #2 so round 2 gets its own 10s retry!
		mu.Lock()
		before2 := len(scanTimes)
		mu.Unlock()
		fc.Advance(15 * time.Second) // reaches retry1 + 1m -> normal scan #2 fails
		mu.Lock()
		if len(scanTimes) != before2+1 {
			mu.Unlock()
			t.Fatalf("expected normal scan #2, got %d", len(scanTimes)-before2)
		}
		fail2 := scanTimes[before2]
		mu.Unlock()

		fc.Advance(cmdRetryDelay) // round 2 retry fires at fail2 + 10s
		mu.Lock()
		if len(scanTimes) != before2+2 {
			mu.Unlock()
			t.Fatalf("normal scan #2 failed to reset retry eligibility: got %d scans: %v", len(scanTimes)-before2, scanTimes[before2:])
		}
		retry2 := scanTimes[before2+1]
		mu.Unlock()
		if retry2.Sub(fail2) != cmdRetryDelay {
			t.Fatalf("retry2 delay = %v, want %v", retry2.Sub(fail2), cmdRetryDelay)
		}

		// Budget error must NOT trigger 10s retry.
		setErr(errScanBudget)
		mu.Lock()
		beforeBudget := len(scanTimes)
		mu.Unlock()
		fc.Advance(cmdEvery + 30*time.Second)
		mu.Lock()
		if len(scanTimes) != beforeBudget+1 {
			mu.Unlock()
			t.Fatalf("budget error must not retry: got %d scans", len(scanTimes)-beforeBudget)
		}
		mu.Unlock()

		// Scheduled retry canceled when viewer leaves BEFORE the 10s retry fires (no wake event).
		setErr(sshx.ErrBusy)
		mu.Lock()
		beforeCancel := len(scanTimes)
		mu.Unlock()
		fc.Advance(35 * time.Second) // hits next normal scan while viewer=true -> schedules retry at +10s
		mu.Lock()
		if len(scanTimes) != beforeCancel+1 {
			mu.Unlock()
			t.Fatalf("expected normal ErrBusy scan before viewer leaves, got %d", len(scanTimes)-beforeCancel)
		}
		failBeforeLeave := scanTimes[beforeCancel]
		mu.Unlock()

		// Viewer leaves passively BEFORE the scheduled +10s retry fires (no wake call).
		if !fc.Now().Before(failBeforeLeave.Add(cmdRetryDelay)) {
			t.Fatalf("test setup error: clock %v already reached retry %v", fc.Now(), failBeforeLeave.Add(cmdRetryDelay))
		}
		viewer.Store(false)

		// Advance past +10s all the way to +2m59s after failBeforeLeave: retry must be canceled!
		fc.Advance(cmdIdleViewerEvery - time.Second - fc.Now().Sub(failBeforeLeave))
		mu.Lock()
		if len(scanTimes) != beforeCancel+1 {
			mu.Unlock()
			t.Fatalf("scheduled retry must be canceled when viewer leaves before firing; got %d scans: %v", len(scanTimes)-beforeCancel, scanTimes[beforeCancel:])
		}
		mu.Unlock()

		// At +3m (normal idle cadence), scan resumes.
		fc.Advance(2 * time.Second)
		mu.Lock()
		if len(scanTimes) != beforeCancel+2 {
			mu.Unlock()
			t.Fatalf("expected normal 3m idle scan after canceled retry, got %d", len(scanTimes)-beforeCancel)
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

		p.consider("w1:p1", "claude", "done", sessID)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(baseTime) })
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
		fc.Advance(4 * time.Minute)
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

	t0 := time.Now().Truncate(time.Second)
	fc := newFakeCmdClock(t0)
	var hub cmdHostHub
	hub.setClockForTest(fc)
	hub.setViewer(func(ownerID, hostID int64) bool { return true })
	defer hub.close()

	keyA := cmdHostKey{ownerID: 1, hostID: 10, hostConfig: "host10-cfg"}
	keyB := cmdHostKey{ownerID: 1, hostID: 20, hostConfig: "host20-cfg"}

	type scanRec struct {
		member  string
		watched []string
	}
	var muA sync.Mutex
	var scansA []scanRec
	var scanErrA error
	var scanRev atomic.Int32
	makeNamedScanA := func(memberName string) cmdScanFunc {
		return func(_ context.Context, watched []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			cp := append([]string(nil), watched...)
			slices.Sort(cp)
			muA.Lock()
			scansA = append(scansA, scanRec{member: memberName, watched: cp})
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

	hub.attach(ctx1, keyA, p1, makeNamedScanA("m1"), nil)
	fc.WaitTimersReady(1)
	hub.attach(ctx2, keyA, p2, makeNamedScanA("m2"), nil)
	hub.attach(ctx3, keyA, p3, makeNamedScanA("m3"), nil)

	p1.consider("w1:p1", "claude", "working", sess1)
	p2.consider("w2:p1", "claude", "working", sess2)
	p3.consider("w3:p1", "claude", "done", sess3)
	fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(t0) })

	// Advance 5 minutes: shared runner should scan <= 6 times (not 18), using m1.
	fc.Advance(5 * time.Minute)

	muA.Lock()
	count5m := len(scansA)
	lastRec := scansA[len(scansA)-1]
	muA.Unlock()
	if count5m == 0 || count5m > 6 {
		t.Fatalf("same-host 3 probers over 5m ran %d scans, want 1..6", count5m)
	}
	if lastRec.member != "m1" {
		t.Fatalf("expected initial scans to use m1, got %q", lastRec.member)
	}
	wantUnion := []string{"s:" + sess3, "w:" + sess1, "w:" + sess2}
	slices.Sort(wantUnion)
	if !slices.Equal(lastRec.watched, wantUnion) {
		t.Fatalf("shared scan watched = %v, want union %v", lastRec.watched, wantUnion)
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
	nowB := fc.Now()
	pOther.consider("w9:p1", "claude", "working", sessOther)
	fc.WaitTimerDeadline(1, func(dl time.Time) bool { return !dl.After(nowB) })
	fc.Advance(2 * time.Minute)
	muB.Lock()
	if len(scansB) == 0 || !slices.Equal(scansB[len(scansB)-1], []string{"w:" + sessOther}) {
		muB.Unlock()
		t.Fatalf("other host scans = %v, want isolated [w:%s]", scansB, sessOther)
	}
	muB.Unlock()

	// Closing p1 (m1) must switch subsequent scans specifically to m2.
	cancel1()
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
	afterRecs := append([]scanRec(nil), scansA[beforeAfterClose:]...)
	muA.Unlock()
	if len(afterRecs) < 2 {
		t.Fatalf("expected p2/p3 to keep scanning after p1 closed, got %d scans", len(afterRecs))
	}
	for _, rec := range afterRecs {
		if rec.member != "m2" {
			t.Fatalf("expected scans after detaching m1 to use m2, got %q", rec.member)
		}
	}
	wantRemaining := []string{"s:" + sess3, "w:" + sess2}
	slices.Sort(wantRemaining)
	if !slices.Equal(afterRecs[len(afterRecs)-1].watched, wantRemaining) {
		t.Fatalf("watched after p1 closed = %v, want %v", afterRecs[len(afterRecs)-1].watched, wantRemaining)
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

	// Non-budget failure across all remaining members clears results on every remaining prober.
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

// TestCmdProberSameHostBatchesOver48Sessions verifies Item A: when merged
// sessions exceed maxWatchedScanned (48), scanning splits into bounded batches,
// merges all results, and fails the whole round if any batch fails.
func TestCmdProberSameHostBatchesOver48Sessions(t *testing.T) {
	t0 := time.Now().Truncate(time.Second)
	fc := newFakeCmdClock(t0)
	var hub cmdHostHub
	hub.setClockForTest(fc)
	hub.setViewer(func(ownerID, hostID int64) bool { return true })
	defer hub.close()

	key := cmdHostKey{ownerID: 1, hostID: 30, hostConfig: "cfg30"}
	p1 := newCmdSubProber(nil)
	p2 := newCmdSubProber(nil)

	var mu sync.Mutex
	var batches [][]string
	var failSecondBatch bool
	scanFn := func(_ context.Context, watched []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
		mu.Lock()
		batches = append(batches, append([]string(nil), watched...))
		batchNum := len(batches)
		fail2 := failSecondBatch
		mu.Unlock()
		if len(watched) > maxWatchedScanned {
			return nil, nil, nil, false, fmt.Errorf("batch exceeded cap: %d > %d", len(watched), maxWatchedScanned)
		}
		if fail2 && batchNum%2 == 0 {
			return nil, nil, nil, false, errors.New("batch 2 failed")
		}
		cmds := map[string][]bgCmd{}
		subs := map[string][]bgAgent{}
		ids := map[string]map[string]bool{}
		for _, w := range watched {
			sid := w[2:]
			cmds[sid] = []bgCmd{{Task: "task-" + sid[len(sid)-4:], Title: "run"}}
			subs[sid] = []bgAgent{{ID: "sub" + sid[len(sid)-4:], What: "work"}}
			if strings.HasPrefix(w, "w:") {
				ids[sid] = map[string]bool{"task-" + sid[len(sid)-4:]: true}
			}
		}
		return cmds, subs, ids, true, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub.attach(ctx, key, p1, scanFn, nil)
	fc.WaitTimersReady(1)
	hub.attach(ctx, key, p2, scanFn, nil)

	const totalPerProber = 30 // 60 total > maxWatchedScanned (48)
	sids1 := make([]string, totalPerProber)
	sids2 := make([]string, totalPerProber)
	for i := 0; i < totalPerProber; i++ {
		sids1[i] = fmt.Sprintf("55555555-5555-4555-8555-55555555%04d", i+1)
		sids2[i] = fmt.Sprintf("66666666-6666-4666-8666-66666666%04d", i+1)
		p1.consider(fmt.Sprintf("w1:p%d", i+1), "claude", "working", sids1[i])
		p2.consider(fmt.Sprintf("w2:p%d", i+1), "claude", "done", sids2[i])
	}
	fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(t0) })
	fc.Advance(0)

	mu.Lock()
	gotBatches := append([][]string(nil), batches...)
	mu.Unlock()
	if len(gotBatches) != 2 {
		t.Fatalf("expected 2 batches for 60 sessions (cap=%d), got %d", maxWatchedScanned, len(gotBatches))
	}
	if len(gotBatches[0]) != maxWatchedScanned || len(gotBatches[1]) != 60-maxWatchedScanned {
		t.Fatalf("unexpected batch sizes: %d, %d", len(gotBatches[0]), len(gotBatches[1]))
	}
	seen := map[string]bool{}
	for _, b := range gotBatches {
		for _, w := range b {
			seen[w] = true
		}
	}
	if len(seen) != 60 {
		t.Fatalf("scanned %d unique sessions, want 60", len(seen))
	}

	// Verify every single session (including those in batch 2) received results on both probers.
	for i, sid := range sids1 {
		sum := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: fmt.Sprintf("w1:p%d", i+1), Agent: "claude", Status: "working", Session: sid}}}}}
		p1.decorate(&sum)
		a := sum.Workspaces[0].Agents[0]
		if a.BgCmds != 1 || len(a.BgAgentList) != 1 {
			t.Fatalf("p1 session #%d (%s) missing merged result: BgCmds=%d subs=%d", i+1, sid, a.BgCmds, len(a.BgAgentList))
		}
	}
	for i, sid := range sids2 {
		sum := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: fmt.Sprintf("w2:p%d", i+1), Agent: "claude", Status: "done", Session: sid, Bg: bgRunning, BgN: 1}}}}}
		p2.decorate(&sum)
		a := sum.Workspaces[0].Agents[0]
		if a.BgCmds != 1 || len(a.BgAgentList) != 1 {
			t.Fatalf("p2 session #%d (%s) missing merged result: BgCmds=%d subs=%d", i+1, sid, a.BgCmds, len(a.BgAgentList))
		}
	}

	// If batch 2 fails, the entire round must fail (do not distribute partial batch 1 results).
	mu.Lock()
	batches = nil
	failSecondBatch = true
	mu.Unlock()
	fc.Advance(6 * time.Second) // triggers soon scan; both batch 1 and batch 2 run and batch 2 fails
	sum1 := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Status: "working", Session: sids1[0]}}}}}
	p1.decorate(&sum1)
	if sum1.Workspaces[0].Agents[0].BgCmds != 0 {
		t.Fatalf("expected failed batch 2 to fail whole round (not apply partial batch 1), got BgCmds=%d", sum1.Workspaces[0].Agents[0].BgCmds)
	}
}

// TestCmdProberSameHostFallbackAndDetachSafety verifies Item B:
//   - when the first member's scan returns an error, the runner falls back in
//     order to the next member's scan (at most once per member per round) and
//     delivers the healthy result to all attached members;
//   - a member detached mid-scan receives no result, and an error from a
//     detached member is discarded with an immediate rescan instead of wiping
//     healthy members.
func TestCmdProberSameHostFallbackAndDetachSafety(t *testing.T) {
	const (
		sess1 = "77777777-7777-4777-8777-777777777701"
		sess2 = "77777777-7777-4777-8777-777777777702"
	)

	t.Run("fallback_to_next_member_on_error", func(t *testing.T) {
		t0 := time.Now().Truncate(time.Second)
		fc := newFakeCmdClock(t0)
		var hub cmdHostHub
		hub.setClockForTest(fc)
		hub.setViewer(func(ownerID, hostID int64) bool { return true })
		defer hub.close()

		key := cmdHostKey{ownerID: 1, hostID: 40, hostConfig: "cfg40"}
		p1 := newCmdSubProber(nil)
		p2 := newCmdSubProber(nil)

		var calls1, calls2 atomic.Int32
		scan1 := func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			calls1.Add(1)
			return nil, nil, nil, false, errors.New("ssh1 broken")
		}
		scan2 := func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			calls2.Add(1)
			return map[string][]bgCmd{
				sess1: {{Task: "ok-1", Title: "from-m2"}},
				sess2: {{Task: "ok-2", Title: "from-m2"}},
			}, nil, map[string]map[string]bool{sess1: {"ok-1": true}, sess2: {"ok-2": true}}, true, nil
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hub.attach(ctx, key, p1, scan1, nil)
		fc.WaitTimersReady(1)
		hub.attach(ctx, key, p2, scan2, nil)

		p1.consider("w1:p1", "claude", "working", sess1)
		p2.consider("w2:p1", "claude", "working", sess2)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(t0) })
		fc.Advance(0)

		if calls1.Load() != 1 || calls2.Load() != 1 {
			t.Fatalf("expected scan1=1, scan2=1 in one round, got %d, %d", calls1.Load(), calls2.Load())
		}
		readTask := func(p *cmdProber, pane, sid string) string {
			sum := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: pane, Agent: "claude", Status: "working", Session: sid}}}}}
			p.decorate(&sum)
			if len(sum.Workspaces[0].Agents[0].BgCmdList) == 0 {
				return ""
			}
			return sum.Workspaces[0].Agents[0].BgCmdList[0].Task
		}
		if got := readTask(p1, "w1:p1", sess1); got != "ok-1" {
			t.Fatalf("p1 task = %q, want ok-1 from fallback scan2", got)
		}
		if got := readTask(p2, "w2:p1", sess2); got != "ok-2" {
			t.Fatalf("p2 task = %q, want ok-2 from fallback scan2", got)
		}
	})

	t.Run("mid_scan_detach_skips_detached_and_discards_detached_error", func(t *testing.T) {
		t0 := time.Now().Truncate(time.Second)
		fc := newFakeCmdClock(t0)
		var hub cmdHostHub
		hub.setClockForTest(fc)
		hub.setViewer(func(ownerID, hostID int64) bool { return true })
		defer hub.close()

		key := cmdHostKey{ownerID: 1, hostID: 41, hostConfig: "cfg41"}
		p1 := newCmdSubProber(nil)
		p2 := newCmdSubProber(nil)

		var p1Pokes atomic.Int32
		p1.setPoke(func() { p1Pokes.Add(1) })

		scan1Entered := make(chan struct{}, 1)
		scan1Release := make(chan struct{})
		var scan1Calls atomic.Int32
		scan1 := func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			n := scan1Calls.Add(1)
			if n == 1 {
				return map[string][]bgCmd{
					sess1: {{Task: "init-1"}},
					sess2: {{Task: "init-2"}},
				}, nil, map[string]map[string]bool{sess1: {"init-1": true}, sess2: {"init-2": true}}, true, nil
			}
			scan1Entered <- struct{}{}
			<-scan1Release
			return nil, nil, nil, false, errors.New("m1 closed")
		}
		var scan2Calls atomic.Int32
		scan2 := func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			scan2Calls.Add(1)
			return map[string][]bgCmd{
				sess2: {{Task: "fresh-2"}},
			}, nil, map[string]map[string]bool{sess2: {"fresh-2": true}}, true, nil
		}

		ctx1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()
		detach1 := hub.attach(ctx1, key, p1, scan1, nil)
		fc.WaitTimersReady(1)

		p1.consider("w1:p1", "claude", "working", sess1)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(t0) })
		fc.Advance(0) // initial scan #1 succeeds on m1

		// Wait briefly for initial poke on p1 to finish before recording baseline.
		for p1Pokes.Load() == 0 {
			runtime.Gosched()
		}
		pokesBefore := p1Pokes.Load()

		// Trigger scan #2 (at t=5s) on m1 in a goroutine so we can detach m1 mid-scan
		// and attach m2 concurrently (so m2 was not in initial candidates).
		advDone := make(chan struct{})
		go func() {
			defer close(advDone)
			fc.Advance(cmdSoon)
		}()
		<-scan1Entered

		// While m1 is blocked mid-scan: attach p2 (with its own healthy state seeded) and detach p1.
		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		hub.attach(ctx2, key, p2, scan2, nil)
		p2.consider("w2:p1", "claude", "working", sess2)
		detach1()
		// Release m1 to return an error: since m1 detached, the error must be discarded
		// and an immediate rescan must run on m2 without delivering anything to p1.
		close(scan1Release)
		<-advDone

		// Trigger the immediate rescan (deadline <= current clock).
		fc.Advance(0)

		if scan2Calls.Load() == 0 {
			t.Fatal("expected immediate rescan on m2 after detached m1 errored")
		}
		sum2 := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: "w2:p1", Agent: "claude", Status: "working", Session: sess2}}}}}
		p2.decorate(&sum2)
		if len(sum2.Workspaces[0].Agents[0].BgCmdList) != 1 || sum2.Workspaces[0].Agents[0].BgCmdList[0].Task != "fresh-2" {
			t.Fatalf("p2 did not get fresh-2 after m1 detached: %+v", sum2.Workspaces[0].Agents[0].BgCmdList)
		}
		if p1Pokes.Load() != pokesBefore {
			t.Fatalf("detached p1 must not receive further results/pokes (before=%d, after=%d)", pokesBefore, p1Pokes.Load())
		}
	})
}

// TestCmdProberNonBlockingPokeAndCloseWaits verifies Item F:
//   - a blocking poke callback on one member never blocks result distribution
//     or poke delivery for sibling members on the same host;
//   - cmdHostHub.close() waits for all runner goroutines to exit and distributes
//     no further results after close begins.
func TestCmdProberNonBlockingPokeAndCloseWaits(t *testing.T) {
	const (
		sess1 = "88888888-8888-4888-8888-888888888801"
		sess2 = "88888888-8888-4888-8888-888888888802"
	)

	t.Run("blocking_poke_does_not_block_sibling_distribution", func(t *testing.T) {
		t0 := time.Now().Truncate(time.Second)
		fc := newFakeCmdClock(t0)
		var hub cmdHostHub
		hub.setClockForTest(fc)
		hub.setViewer(func(ownerID, hostID int64) bool { return true })
		defer hub.close()

		key := cmdHostKey{ownerID: 1, hostID: 50, hostConfig: "cfg50"}
		p1 := newCmdSubProber(nil)
		p2 := newCmdSubProber(nil)

		p1InPoke := make(chan struct{}, 1)
		p1Unblock := make(chan struct{})
		defer close(p1Unblock)
		p1.setPoke(func() {
			select {
			case p1InPoke <- struct{}{}:
			default:
			}
			<-p1Unblock
		})
		p2Poked := make(chan struct{}, 1)
		p2.setPoke(func() {
			select {
			case p2Poked <- struct{}{}:
			default:
			}
		})

		scanFn := func(_ context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			return map[string][]bgCmd{
				sess1: {{Task: "t1"}},
				sess2: {{Task: "t2"}},
			}, nil, map[string]map[string]bool{sess1: {"t1": true}, sess2: {"t2": true}}, true, nil
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hub.attach(ctx, key, p1, scanFn, nil)
		fc.WaitTimersReady(1)
		hub.attach(ctx, key, p2, scanFn, nil)

		p1.consider("w1:p1", "claude", "working", sess1)
		p2.consider("w2:p1", "claude", "working", sess2)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(t0) })

		// Advance returns even while p1's poke is blocked, and p2 receives both state and poke.
		fc.Advance(0)
		<-p1InPoke
		<-p2Poked

		sum2 := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: "w2:p1", Agent: "claude", Status: "working", Session: sess2}}}}}
		p2.decorate(&sum2)
		if len(sum2.Workspaces[0].Agents[0].BgCmdList) != 1 || sum2.Workspaces[0].Agents[0].BgCmdList[0].Task != "t2" {
			t.Fatalf("p2 did not receive t2 while p1 poke blocked: %+v", sum2.Workspaces[0].Agents[0].BgCmdList)
		}
	})

	t.Run("close_waits_for_runner_exit_and_blocks_post_close_distribution", func(t *testing.T) {
		t0 := time.Now().Truncate(time.Second)
		fc := newFakeCmdClock(t0)
		var hub cmdHostHub
		hub.setClockForTest(fc)
		hub.setViewer(func(ownerID, hostID int64) bool { return true })

		key := cmdHostKey{ownerID: 1, hostID: 51, hostConfig: "cfg51"}
		p1 := newCmdSubProber(nil)
		var poked atomic.Int32
		p1.setPoke(func() { poked.Add(1) })

		inScan := make(chan struct{})
		scanCtxCanceled := make(chan struct{})
		releaseScan := make(chan struct{})
		scanFn := func(sctx context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			close(inScan)
			<-sctx.Done()
			close(scanCtxCanceled)
			<-releaseScan
			// Deliberately return a successful result even after ctx cancellation
			// to prove the runner distributes nothing after close().
			return map[string][]bgCmd{sess1: {{Task: "late-1"}}}, nil, map[string]map[string]bool{sess1: {"late-1": true}}, true, nil
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hub.attach(ctx, key, p1, scanFn, nil)
		fc.WaitTimersReady(1)

		p1.consider("w1:p1", "claude", "working", sess1)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(t0) })

		fc.FireTimerUntil(0, inScan)

		closeDone := make(chan struct{})
		go func() {
			defer close(closeDone)
			hub.close()
		}()

		// Deterministically wait until close() has marked runner closed and
		// canceled the scan's context; close() must still be blocked waiting
		// on runner exit while scanFn holds on releaseScan.
		<-scanCtxCanceled
		select {
		case <-closeDone:
			t.Fatal("cmdHostHub.close() returned before in-flight runner exited")
		default:
		}

		close(releaseScan)
		<-closeDone

		// No result or poke may be distributed after close.
		sum := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Status: "working", Session: sess1}}}}}
		p1.decorate(&sum)
		if sum.Workspaces[0].Agents[0].BgCmds != 0 {
			t.Fatalf("result was distributed after close(): BgCmds=%d", sum.Workspaces[0].Agents[0].BgCmds)
		}
		if poked.Load() != 0 {
			t.Fatalf("poke fired after close(): count=%d", poked.Load())
		}
	})
}

// TestCmdProberScanRoundTimeoutBounded verifies that a single scan round
// (across all candidate connections and all batches) shares a 20s total timeout
// while capping each individual scan call at 15s (or remaining round budget).
func TestCmdProberScanRoundTimeoutBounded(t *testing.T) {
	const sessID = "99999999-9999-4999-8999-999999999901"

	t.Run("three_candidates_blocking_until_timeout_finish_within_round_timeout", func(t *testing.T) {
		t0 := time.Now().Truncate(time.Second)
		fc := newFakeCmdClock(t0)
		var hub cmdHostHub
		hub.setClockForTest(fc)
		hub.setViewer(func(ownerID, hostID int64) bool { return true })
		defer hub.close()

		key := cmdHostKey{ownerID: 1, hostID: 60, hostConfig: "cfg60"}
		p1 := newCmdSubProber(nil)
		p1.soonBy = 0
		p2 := newCmdSubProber(nil)
		p3 := newCmdSubProber(nil)

		entered := [3]chan struct{}{
			make(chan struct{}, 1),
			make(chan struct{}, 1),
			make(chan struct{}, 1),
		}
		var mu sync.Mutex
		var durations [3]time.Duration
		var calls [3]int

		makeBlockingScan := func(idx int) cmdScanFunc {
			return func(sctx context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
				start := fc.Now()
				mu.Lock()
				calls[idx]++
				mu.Unlock()
				entered[idx] <- struct{}{}
				<-sctx.Done()
				mu.Lock()
				durations[idx] = fc.Now().Sub(start)
				mu.Unlock()
				return nil, nil, nil, false, sctx.Err()
			}
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hub.attach(ctx, key, p1, makeBlockingScan(0), nil)
		fc.WaitTimersReady(1)
		hub.attach(ctx, key, p2, makeBlockingScan(1), nil)
		hub.attach(ctx, key, p3, makeBlockingScan(2), nil)

		p1.consider("w1:p1", "claude", "working", sessID)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return !dl.After(t0) })

		// Start the round at t0; candidate 1 runs for 15s (cmdScanCallTimeout), then times out.
		fc.FireTimerUntil(0, entered[0])
		fc.Advance(cmdScanCallTimeout)

		// Candidate 2 runs with only 5s remaining (20s - 15s), then times out.
		<-entered[1]
		fc.Advance(cmdScanRoundTimeout - cmdScanCallTimeout)

		// Round must now finish within 20s and re-arm runner's timer without calling candidate 3.
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return dl.After(t0.Add(cmdScanRoundTimeout)) })
		roundElapsed := fc.Now().Sub(t0)

		mu.Lock()
		gotCalls := calls
		gotDurs := durations
		mu.Unlock()

		if roundElapsed > cmdScanRoundTimeout {
			t.Fatalf("round elapsed %v exceeded cmdScanRoundTimeout (%v)", roundElapsed, cmdScanRoundTimeout)
		}
		if gotCalls[0] != 1 || gotCalls[1] != 1 || gotCalls[2] != 0 {
			t.Fatalf("candidate calls = %v, want [1 1 0] (3rd skipped once 20s round timeout expired)", gotCalls)
		}
		if gotDurs[0] != cmdScanCallTimeout {
			t.Fatalf("candidate 1 duration = %v, want %v", gotDurs[0], cmdScanCallTimeout)
		}
		wantRem := cmdScanRoundTimeout - cmdScanCallTimeout
		if gotDurs[1] != wantRem {
			t.Fatalf("candidate 2 duration = %v, want remaining round budget %v", gotDurs[1], wantRem)
		}
	})

	t.Run("standalone_batched_scan_shares_round_timeout", func(t *testing.T) {
		t0 := time.Now().Truncate(time.Second)
		fc := newFakeCmdClock(t0)

		batch1Entered := make(chan struct{}, 1)
		batch1Release := make(chan struct{})
		batch2Entered := make(chan struct{}, 1)
		var mu sync.Mutex
		var batchNum int
		var batch2Dur time.Duration

		p := newCmdSubProber(func(sctx context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			mu.Lock()
			batchNum++
			n := batchNum
			mu.Unlock()
			if n == 1 {
				batch1Entered <- struct{}{}
				<-batch1Release
				return map[string][]bgCmd{}, nil, nil, true, nil
			}
			start := fc.Now()
			batch2Entered <- struct{}{}
			<-sctx.Done()
			mu.Lock()
			batch2Dur = fc.Now().Sub(start)
			mu.Unlock()
			return nil, nil, nil, false, sctx.Err()
		})
		p.clock = fc
		p.soonBy = 0

		// 60 sessions => 2 batches (48 + 12) in one standalone round.
		// Seed before starting p.run and drain p.wake so FireTimer(0) cannot race
		// with a queued wake token.
		for i := 0; i < 60; i++ {
			sid := fmt.Sprintf("99999999-9999-4999-8999-99999999%04d", i+1)
			p.consider(fmt.Sprintf("w1:p%d", i+1), "claude", "working", sid)
		}
		select {
		case <-p.wake:
		default:
		}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.run(ctx)
		}()
		fc.WaitTimersReady(1)

		fc.FireTimerUntil(0, batch1Entered)
		// Simulate batch 1 taking 14s before succeeding.
		fc.Advance(14 * time.Second)
		close(batch1Release)

		// Batch 2 must only receive the remaining 6s (20s - 14s), not a fresh 15s.
		<-batch2Entered
		fc.Advance(6 * time.Second)
		fc.WaitTimerDeadline(0, func(dl time.Time) bool { return dl.After(t0.Add(cmdScanRoundTimeout)) })

		mu.Lock()
		gotBatch2Dur := batch2Dur
		mu.Unlock()
		if gotBatch2Dur != 6*time.Second {
			t.Fatalf("standalone batch 2 duration = %v, want remaining round budget 6s", gotBatch2Dur)
		}

		cancel()
		<-done
	})
}
