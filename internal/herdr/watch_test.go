package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/testutil"
)

type capturedLog struct {
	Level slog.Level
	Msg   string
	Attrs map[string]slog.Value
}

type logRecorder struct {
	mu      sync.Mutex
	records []capturedLog
	notify  chan struct{}
}

func newLogRecorder() *logRecorder {
	return &logRecorder{notify: make(chan struct{}, 1)}
}

func (r *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *logRecorder) Handle(_ context.Context, rec slog.Record) error {
	attrs := make(map[string]slog.Value, rec.NumAttrs())
	rec.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Resolve()
		return true
	})
	r.mu.Lock()
	r.records = append(r.records, capturedLog{
		Level: rec.Level,
		Msg:   rec.Message,
		Attrs: attrs,
	})
	r.mu.Unlock()
	select {
	case r.notify <- struct{}{}:
	default:
	}
	return nil
}

func (r *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *logRecorder) WithGroup(string) slog.Handler      { return r }

func (r *logRecorder) snapshot() []capturedLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]capturedLog, len(r.records))
	copy(out, r.records)
	return out
}

func (r *logRecorder) waitFor(t *testing.T, timeout time.Duration, pred func([]capturedLog) bool) []capturedLog {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		recs := r.snapshot()
		if pred(recs) {
			return recs
		}
		select {
		case <-r.notify:
		case <-deadline.C:
			t.Fatalf("timed out waiting for log condition; got %d records: %+v", len(recs), recs)
		}
	}
}

func TestWatcherLogsFailuresAndRecovery(t *testing.T) {
	roomyWatchSlots(t)
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	var attempt atomic.Int32
	subscribed := make(chan struct{})
	var subOnce sync.Once

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		// Script 5 consecutive failures across steps (dial, snapshot, subscribe, subscribe, dial),
		// then succeed on attempt 6. Rate limiting logs warnings on failures 1, 2, 4 only.
		a := attempt.Load()
		if a == 0 || a == 4 {
			attempt.Add(1)
			_ = nc.Reject(ssh.ConnectionFailed, "socket refused")
			return true
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				cur := attempt.Load()
				if cur == 1 {
					attempt.Add(1)
					// Fail snapshot by closing without reply.
					return
				}
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
			case "events.subscribe":
				cur := attempt.Load()
				if cur == 2 || cur == 3 {
					attempt.Add(1)
					// Fail subscribe with transport close (non-APIError so no legacy retry).
					return
				}
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				subOnce.Do(func() { close(subscribed) })
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rec := newLogRecorder()
	var lostCount atomic.Int32
	var sawLostAt atomic.Bool
	w := NewWatcher(c, "/run/herdr/default.sock", nil, nil)
	w.SessionID = "sess-42"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.baseBackoff = 2 * time.Millisecond
	w.maxBackoff = 4 * time.Millisecond
	w.OnLost = func() {
		lostCount.Add(1)
		if !w.LostAt().IsZero() {
			sawLostAt.Store(true)
		}
	}

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	recs := rec.waitFor(t, 4*time.Second, func(list []capturedLog) bool {
		return len(list) >= 4 && list[len(list)-1].Level == slog.LevelInfo
	})
	<-subscribed
	cancel()
	<-done

	if got := lostCount.Load(); got != 5 {
		t.Fatalf("OnLost calls = %d, want 5", got)
	}
	if !sawLostAt.Load() {
		t.Fatal("expected LostAt() to be non-zero during OnLost")
	}
	if !w.LostAt().IsZero() {
		t.Fatalf("expected LostAt() to be cleared after recovery, got %v", w.LostAt())
	}
	if len(recs) != 4 {
		t.Fatalf("expected 4 log records (warns at 1,2,4 + 1 recovery info), got %d: %+v", len(recs), recs)
	}

	wantWarns := []struct {
		failures int64
		step     string
	}{
		{1, stepDial},
		{2, stepSnapshot},
		{4, stepSubscribe},
	}
	for i, want := range wantWarns {
		got := recs[i]
		if got.Level != slog.LevelWarn {
			t.Fatalf("record[%d] level = %v, want WARN", i, got.Level)
		}
		if got.Attrs["session"].String() != "sess-42" {
			t.Fatalf("record[%d] session = %q, want sess-42", i, got.Attrs["session"].String())
		}
		if got.Attrs["server"].String() != "default" {
			t.Fatalf("record[%d] server = %q, want default", i, got.Attrs["server"].String())
		}
		if got.Attrs["socket"].String() != "/run/herdr/default.sock" {
			t.Fatalf("record[%d] socket = %q, want /run/herdr/default.sock", i, got.Attrs["socket"].String())
		}
		if got.Attrs["step"].String() != want.step {
			t.Fatalf("record[%d] step = %q, want %q", i, got.Attrs["step"].String(), want.step)
		}
		if got.Attrs["busy"].Bool() {
			t.Fatalf("record[%d] busy = true, want false", i)
		}
		if got.Attrs["failures"].Int64() != want.failures {
			t.Fatalf("record[%d] failures = %d, want %d", i, got.Attrs["failures"].Int64(), want.failures)
		}
		if _, ok := got.Attrs["down_for"]; !ok {
			t.Fatalf("record[%d] missing down_for attr", i)
		}
		if got.Attrs["err"].String() == "" {
			t.Fatalf("record[%d] expected non-empty err", i)
		}
	}

	info := recs[3]
	if info.Level != slog.LevelInfo {
		t.Fatalf("record[3] level = %v, want INFO", info.Level)
	}
	if info.Attrs["session"].String() != "sess-42" || info.Attrs["server"].String() != "default" || info.Attrs["socket"].String() != "/run/herdr/default.sock" {
		t.Fatalf("recovery attrs mismatch: %+v", info.Attrs)
	}
	if info.Attrs["failures"].Int64() != 5 {
		t.Fatalf("recovery failures = %d, want 5", info.Attrs["failures"].Int64())
	}
	if info.Attrs["down_for"].Duration() < 0 {
		t.Fatalf("recovery down_for = %v, want >= 0", info.Attrs["down_for"].Duration())
	}
}

func TestWatcherLogsBusyOnPostSubscribeRefresh(t *testing.T) {
	oldMax := sshx.MaxWatchPerConn
	sshx.MaxWatchPerConn = 2
	defer func() { sshx.MaxWatchPerConn = oldMax }()

	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	subReady := make(chan struct{}, 4)
	sendEvent := make(chan struct{})

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				select {
				case subReady <- struct{}{}:
				default:
				}
				<-sendEvent
				_, _ = ch.Write([]byte(`{"event":"pane.agent_status_changed","data":{}}` + "\n"))
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rec := newLogRecorder()
	w := NewWatcher(c, "/run/herdr/busy.sock", nil, nil)
	w.SessionID = "sess-busy"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.baseBackoff = 5 * time.Millisecond
	w.maxBackoff = 10 * time.Millisecond
	w.kickSettle = 5 * time.Millisecond
	w.refreshRetryBase = 5 * time.Millisecond
	w.refreshRetryMax = 10 * time.Millisecond
	w.refreshGiveUp = 25 * time.Millisecond

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	// Wait until initial snapshot + subscribe succeeded (holding 1 watch slot).
	<-subReady

	// Occupy the remaining watch slot so the post-subscribe refresh DialWatch hits sshx.ErrBusy.
	// Wait via AwaitSlot for the initial snapshot channel's async guardedConn teardown to
	// release its watch slot before taking the second slot.
	hog, err := sshx.DialVia(ctx, c, "unix", "/run/herdr/busy.sock", sshx.DialOptions{
		Watch:     true,
		AwaitSlot: time.Second,
	})
	if err != nil {
		t.Fatalf("dial watch hog: %v", err)
	}
	defer hog.Close()
	close(sendEvent)

	_ = rec.waitFor(t, 4*time.Second, func(list []capturedLog) bool {
		for _, r := range list {
			if r.Level == slog.LevelWarn {
				return true
			}
		}
		return false
	})
	// Release the hogged watch slot so the watcher can recover cleanly.
	hog.Close()

	recs := rec.waitFor(t, 4*time.Second, func(list []capturedLog) bool {
		return list[len(list)-1].Level == slog.LevelInfo
	})
	cancel()
	<-done

	var debugCount int
	var warnRec *capturedLog
	for i := range recs {
		if recs[i].Level == slog.LevelDebug {
			debugCount++
		}
		if recs[i].Level == slog.LevelWarn && warnRec == nil {
			warnRec = &recs[i]
		}
	}
	if debugCount == 0 {
		t.Fatalf("expected Debug logs during refresh retries, got none: %+v", recs)
	}
	if warnRec == nil {
		t.Fatalf("expected Warn log after refresh give-up: %+v", recs)
	}
	if warnRec.Attrs["step"].String() != stepRefresh {
		t.Fatalf("step = %q, want %q", warnRec.Attrs["step"].String(), stepRefresh)
	}
	if !warnRec.Attrs["busy"].Bool() {
		t.Fatalf("busy = false, want true (err=%q)", warnRec.Attrs["err"].String())
	}
	if warnRec.Attrs["failures"].Int64() != 1 {
		t.Fatalf("failures = %d, want 1", warnRec.Attrs["failures"].Int64())
	}
}

func TestWatcherLogsStreamBreak(t *testing.T) {
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	var subCalls atomic.Int32

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				if subCalls.Add(1) == 1 {
					// Break the first event stream immediately after subscribe.
					return
				}
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rec := newLogRecorder()
	var lostCount atomic.Int32
	w := NewWatcher(c, "/run/herdr/stream.sock", nil, nil)
	w.SessionID = "sess-stream"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.baseBackoff = 2 * time.Millisecond
	w.maxBackoff = 4 * time.Millisecond
	w.OnLost = func() { lostCount.Add(1) }

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	recs := rec.waitFor(t, 4*time.Second, func(list []capturedLog) bool {
		return len(list) >= 2 && list[len(list)-1].Level == slog.LevelInfo
	})
	cancel()
	<-done

	if recs[0].Level != slog.LevelWarn ||
		recs[0].Attrs["step"].String() != stepStream ||
		recs[0].Attrs["busy"].Bool() ||
		recs[0].Attrs["failures"].Int64() != 1 {
		t.Fatalf("unexpected stream break warn: %+v", recs[0])
	}
	// With 2–4ms backoff, an early reconnect may briefly observe ErrBusy while the
	// broken stream's SSH channel finishes async teardown in sshx.guardedConn.
	for i := 1; i < len(recs)-1; i++ {
		r := recs[i]
		wantFailures := int64(1 << i)
		if r.Level != slog.LevelWarn ||
			r.Attrs["step"].String() != stepDial ||
			!r.Attrs["busy"].Bool() ||
			r.Attrs["failures"].Int64() != wantFailures {
			t.Fatalf("unexpected intermediate record[%d]: %+v (all=%+v)", i, r, recs)
		}
	}
	info := recs[len(recs)-1]
	failures := info.Attrs["failures"].Int64()
	lost := int64(lostCount.Load())
	minFailures := int64(1 << (len(recs) - 2))
	maxFailures := int64(1<<(len(recs)-1)) - 1
	if info.Level != slog.LevelInfo || failures != lost || failures < minFailures || failures > maxFailures {
		t.Fatalf("unexpected recovery info: %+v (lost=%d, recs=%+v)", info, lost, recs)
	}
}

func TestWatcherPaneSetChangeDoesNotLog(t *testing.T) {
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	var snapCalls atomic.Int32
	var subCalls atomic.Int32
	secondSub := make(chan struct{})
	var secondOnce sync.Once

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				if snapCalls.Add(1) == 1 {
					_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
				} else {
					_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"},{"pane_id":"w1:p2","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
				}
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				n := subCalls.Add(1)
				if n == 1 {
					// Trigger a post-subscribe refresh that sees a new pane and resubscribes cleanly.
					_, _ = ch.Write([]byte(`{"event":"pane.created","data":{}}` + "\n"))
				} else {
					secondOnce.Do(func() { close(secondSub) })
				}
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rec := newLogRecorder()
	var lostCalls atomic.Int32
	w := NewWatcher(c, "/run/herdr/ok.sock", nil, nil)
	w.SessionID = "sess-ok"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.baseBackoff = 2 * time.Millisecond
	w.maxBackoff = 4 * time.Millisecond
	w.OnLost = func() { lostCalls.Add(1) }

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	select {
	case <-secondSub:
	case <-ctx.Done():
		t.Fatal("timed out waiting for resubscribe after pane set change")
	}
	cancel()
	<-done

	if lostCalls.Load() != 0 {
		t.Fatalf("OnLost called %d times on normal pane set change, want 0", lostCalls.Load())
	}
	if recs := rec.snapshot(); len(recs) != 0 {
		t.Fatalf("expected 0 logs on normal pane set change, got %d: %+v", len(recs), recs)
	}
}

func TestWatcherPaneSetChangeFastBackoffDoesNotLog(t *testing.T) {
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	const rounds = 5
	var desiredPanes atomic.Int32
	desiredPanes.Store(1)
	var subCalls atomic.Int32
	doneSubs := make(chan struct{})
	var doneOnce sync.Once

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				paneCount := int(desiredPanes.Load())
				var b strings.Builder
				b.WriteString(`{"id":"`)
				b.WriteString(req.ID)
				b.WriteString(`","result":{"snapshot":{"version":"0.8.0","panes":[`)
				for i := 1; i <= paneCount; i++ {
					if i > 1 {
						b.WriteByte(',')
					}
					b.WriteString(`{"pane_id":"w1:p`)
					b.WriteString(strconv.Itoa(i))
					b.WriteString(`","workspace_id":"w1","tab_id":"t1"}`)
				}
				b.WriteString(`]}}}` + "\n")
				_, _ = ch.Write([]byte(b.String()))
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				n := int(subCalls.Add(1))
				if n <= rounds {
					desiredPanes.Store(int32(n + 1))
					_, _ = ch.Write([]byte(`{"event":"pane.created","data":{}}` + "\n"))
				} else {
					doneOnce.Do(func() { close(doneSubs) })
				}
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	rec := newLogRecorder()
	var lostCalls atomic.Int32
	var disconnectCalls atomic.Int32
	w := NewWatcher(c, "/run/herdr/fast.sock", nil, nil)
	w.SessionID = "sess-fast"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.baseBackoff = time.Nanosecond
	w.maxBackoff = time.Nanosecond
	w.kickSettle = 50 * time.Millisecond
	w.OnLost = func() { lostCalls.Add(1) }
	w.OnDisconnect = func(string, bool) { disconnectCalls.Add(1) }

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	select {
	case <-doneSubs:
	case <-ctx.Done():
		t.Fatal("timed out waiting for resubscribes after pane set changes")
	}
	cancel()
	<-done

	if lostCalls.Load() != 0 {
		t.Fatalf("OnLost called %d times on normal pane set changes, want 0 (logs=%+v)", lostCalls.Load(), rec.snapshot())
	}
	if disconnectCalls.Load() != 0 {
		t.Fatalf("OnDisconnect called %d times on normal pane set changes, want 0 (logs=%+v)", disconnectCalls.Load(), rec.snapshot())
	}
	if recs := rec.snapshot(); len(recs) != 0 {
		t.Fatalf("expected 0 logs on normal pane set changes, got %d: %+v", len(recs), recs)
	}
}

func TestWatcherPaneSetChangeLegacyFallbackFastBackoffDoesNotLog(t *testing.T) {
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	const rounds = 3
	var desiredPanes atomic.Int32
	desiredPanes.Store(1)
	var acceptedSubs atomic.Int32
	var fallbackRejects atomic.Int32
	doneSubs := make(chan struct{})
	var doneOnce sync.Once

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string          `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				paneCount := int(desiredPanes.Load())
				var b strings.Builder
				b.WriteString(`{"id":"`)
				b.WriteString(req.ID)
				b.WriteString(`","result":{"snapshot":{"version":"0.7.0","panes":[`)
				for i := 1; i <= paneCount; i++ {
					if i > 1 {
						b.WriteByte(',')
					}
					b.WriteString(`{"pane_id":"w1:p`)
					b.WriteString(strconv.Itoa(i))
					b.WriteString(`","workspace_id":"w1","tab_id":"t1"}`)
				}
				b.WriteString(`]}}}` + "\n")
				_, _ = ch.Write([]byte(b.String()))
			case "events.subscribe":
				// Reject newer subscription types on every resubscribe round to
				// exercise the legacy fallback DialWatchWait path.
				if acceptedSubs.Load() >= 1 && strings.Contains(string(req.Params), "pane.moved") {
					fallbackRejects.Add(1)
					_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","error":{"code":"invalid_params","message":"unknown subscription type pane.moved"}}` + "\n"))
					return
				}
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				n := int(acceptedSubs.Add(1))
				if n <= rounds {
					desiredPanes.Store(int32(n + 1))
					_, _ = ch.Write([]byte(`{"event":"pane.created","data":{}}` + "\n"))
				} else {
					doneOnce.Do(func() { close(doneSubs) })
				}
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	rec := newLogRecorder()
	var lostCalls atomic.Int32
	w := NewWatcher(c, "/run/herdr/legacy-fast.sock", nil, nil)
	w.SessionID = "sess-legacy-fast"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.baseBackoff = time.Nanosecond
	w.maxBackoff = time.Nanosecond
	w.kickSettle = 50 * time.Millisecond
	w.OnLost = func() { lostCalls.Add(1) }

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	select {
	case <-doneSubs:
	case <-ctx.Done():
		t.Fatal("timed out waiting for legacy fallback resubscribes after pane set changes")
	}
	cancel()
	<-done

	if fallbackRejects.Load() < rounds {
		t.Fatalf("legacy fallback rejects = %d, want >= %d", fallbackRejects.Load(), rounds)
	}
	if lostCalls.Load() != 0 {
		t.Fatalf("OnLost called %d times on legacy fallback pane set changes, want 0 (logs=%+v)", lostCalls.Load(), rec.snapshot())
	}
	if recs := rec.snapshot(); len(recs) != 0 {
		t.Fatalf("expected 0 logs on legacy fallback pane set changes, got %d: %+v", len(recs), recs)
	}
}

func TestWatcherPaneSetChangeAwaitTimeoutReportsBusy(t *testing.T) {
	oldMax := sshx.MaxWatchPerConn
	sshx.MaxWatchPerConn = 2
	defer func() { sshx.MaxWatchPerConn = oldMax }()

	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	var desiredPanes atomic.Int32
	desiredPanes.Store(1)
	var subCalls atomic.Int32

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				if desiredPanes.Load() == 1 {
					_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
				} else {
					_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"},{"pane_id":"w1:p2","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
				}
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				if subCalls.Add(1) == 1 {
					desiredPanes.Store(2)
					_, _ = ch.Write([]byte(`{"event":"pane.created","data":{}}` + "\n"))
				}
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rec := newLogRecorder()
	paneChanged := make(chan struct{})
	var paneOnce sync.Once
	var discStep string
	var discBusy bool
	var discAt time.Time
	var discMu sync.Mutex
	var lostCalls atomic.Int32

	w := NewWatcher(c, "/run/herdr/await-timeout.sock", func(s *Snapshot) {
		if len(s.Panes) == 2 {
			paneOnce.Do(func() { close(paneChanged) })
		}
	}, nil)
	w.SessionID = "sess-await-timeout"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.baseBackoff = 150 * time.Millisecond
	w.maxBackoff = 150 * time.Millisecond
	w.kickSettle = 50 * time.Millisecond
	w.resubscribeAwait = 150 * time.Millisecond
	w.OnLost = func() { lostCalls.Add(1) }
	w.OnDisconnect = func(step string, busy bool) {
		discMu.Lock()
		discStep = step
		discBusy = busy
		discAt = time.Now()
		discMu.Unlock()
	}

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	select {
	case <-paneChanged:
	case <-ctx.Done():
		t.Fatal("timed out waiting for pane set change")
	}

	// Occupy all watch slots before the resubscribe backoff elapses so the
	// resubscribe dial hits the resubscribeAwait cap and reports ErrBusy.
	hoggedAt := time.Now()
	var hogs []io.Closer
	for i := 0; i < sshx.MaxWatchPerConn; i++ {
		h, err := sshx.DialVia(ctx, c, "unix", "/run/herdr/await-timeout.sock", sshx.DialOptions{
			Watch:     true,
			AwaitSlot: time.Second,
		})
		if err != nil {
			t.Fatalf("hog dial %d: %v", i, err)
		}
		hogs = append(hogs, h)
	}
	defer func() {
		for _, h := range hogs {
			_ = h.Close()
		}
	}()

	_ = rec.waitFor(t, 4*time.Second, func(list []capturedLog) bool {
		for _, r := range list {
			if r.Level == slog.LevelWarn {
				return true
			}
		}
		return false
	})

	// Release the hogged slots so the watcher recovers cleanly.
	for _, h := range hogs {
		_ = h.Close()
	}
	hogs = nil

	recs := rec.waitFor(t, 4*time.Second, func(list []capturedLog) bool {
		return len(list) > 0 && list[len(list)-1].Level == slog.LevelInfo
	})
	cancel()
	<-done

	discMu.Lock()
	gotStep, gotBusy, gotAt := discStep, discBusy, discAt
	discMu.Unlock()
	if gotStep != stepDial || !gotBusy {
		t.Fatalf("OnDisconnect = (%q, %v), want (%q, true)", gotStep, gotBusy, stepDial)
	}
	if waited := gotAt.Sub(hoggedAt); waited < 200*time.Millisecond {
		t.Fatalf("resubscribe failed after %v, expected backoff + resubscribeAwait wait", waited)
	}
	if lostCalls.Load() < 1 {
		t.Fatalf("OnLost calls = %d, want >= 1", lostCalls.Load())
	}
	if recs[0].Level != slog.LevelWarn || recs[0].Attrs["step"].String() != stepDial || !recs[0].Attrs["busy"].Bool() {
		t.Fatalf("unexpected first warn: %+v", recs[0])
	}
}

func TestWatcherPaneSetChangeCancelStopsAwait(t *testing.T) {
	oldMax := sshx.MaxWatchPerConn
	sshx.MaxWatchPerConn = 2
	defer func() { sshx.MaxWatchPerConn = oldMax }()

	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	var desiredPanes atomic.Int32
	desiredPanes.Store(1)
	var subCalls atomic.Int32

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				if desiredPanes.Load() == 1 {
					_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
				} else {
					_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"},{"pane_id":"w1:p2","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
				}
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				if subCalls.Add(1) == 1 {
					desiredPanes.Store(2)
					_, _ = ch.Write([]byte(`{"event":"pane.created","data":{}}` + "\n"))
				}
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rec := newLogRecorder()
	paneChanged := make(chan struct{})
	var paneOnce sync.Once
	var lostCalls atomic.Int32
	var discCalls atomic.Int32

	w := NewWatcher(c, "/run/herdr/await-cancel.sock", func(s *Snapshot) {
		if len(s.Panes) == 2 {
			paneOnce.Do(func() { close(paneChanged) })
		}
	}, nil)
	w.SessionID = "sess-await-cancel"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.baseBackoff = 100 * time.Millisecond
	w.maxBackoff = 100 * time.Millisecond
	w.kickSettle = 50 * time.Millisecond
	w.resubscribeAwait = 5 * time.Second
	w.OnLost = func() { lostCalls.Add(1) }
	w.OnDisconnect = func(string, bool) { discCalls.Add(1) }

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	select {
	case <-paneChanged:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for pane set change")
	}

	var hogs []io.Closer
	hogCtx, hogCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer hogCancel()
	for i := 0; i < sshx.MaxWatchPerConn; i++ {
		h, err := sshx.DialVia(hogCtx, c, "unix", "/run/herdr/await-cancel.sock", sshx.DialOptions{
			Watch:     true,
			AwaitSlot: time.Second,
		})
		if err != nil {
			t.Fatalf("hog dial %d: %v", i, err)
		}
		hogs = append(hogs, h)
	}
	defer func() {
		for _, h := range hogs {
			_ = h.Close()
		}
	}()

	// Wait until Run has entered the resubscribe DialWatchWait slot-wait loop.
	time.Sleep(200 * time.Millisecond)
	cancelAt := time.Now()
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Watcher.Run did not stop promptly when ctx was cancelled during resubscribe slot wait")
	}
	if elapsed := time.Since(cancelAt); elapsed > 500*time.Millisecond {
		t.Fatalf("Watcher.Run took %v after ctx cancel, want prompt exit", elapsed)
	}
	if lostCalls.Load() != 0 {
		t.Fatalf("OnLost called %d times on ctx cancel, want 0", lostCalls.Load())
	}
	if discCalls.Load() != 0 {
		t.Fatalf("OnDisconnect called %d times on ctx cancel, want 0", discCalls.Load())
	}
	if recs := rec.snapshot(); len(recs) != 0 {
		t.Fatalf("expected 0 logs on ctx cancel, got %+v", recs)
	}
}

func TestWatcherReconnectAfterStreamBreakDoesNotAwaitSlot(t *testing.T) {
	oldMax := sshx.MaxWatchPerConn
	sshx.MaxWatchPerConn = 2
	defer func() { sshx.MaxWatchPerConn = oldMax }()

	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	var subCalls atomic.Int32

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				if subCalls.Add(1) == 1 {
					// Break the first event stream immediately.
					return
				}
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rec := newLogRecorder()
	var lostCount atomic.Int32
	var hogsMu sync.Mutex
	var hogs []io.Closer
	var firstLostDoneAt time.Time
	var secondLostAt time.Time
	defer func() {
		hogsMu.Lock()
		for _, h := range hogs {
			_ = h.Close()
		}
		hogsMu.Unlock()
	}()

	w := NewWatcher(c, "/run/herdr/break-busy.sock", nil, nil)
	w.SessionID = "sess-break-busy"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.baseBackoff = 10 * time.Millisecond
	w.maxBackoff = 20 * time.Millisecond
	w.OnLost = func() {
		n := lostCount.Add(1)
		switch n {
		case 1:
			// Right after the real stream break, occupy all watch slots before
			// the reconnect attempt runs. Reconnect must fail immediately with
			// ErrBusy rather than waiting for resubscribeAwaitSlot.
			var acquired []io.Closer
			for i := 0; i < sshx.MaxWatchPerConn; i++ {
				h, err := sshx.DialVia(ctx, c, "unix", "/run/herdr/break-busy.sock", sshx.DialOptions{
					Watch:     true,
					AwaitSlot: time.Second,
				})
				if err != nil {
					t.Errorf("hog dial %d: %v", i, err)
					return
				}
				acquired = append(acquired, h)
			}
			hogsMu.Lock()
			hogs = acquired
			firstLostDoneAt = time.Now()
			hogsMu.Unlock()
		case 2:
			hogsMu.Lock()
			secondLostAt = time.Now()
			for _, h := range hogs {
				_ = h.Close()
			}
			hogs = nil
			hogsMu.Unlock()
		}
	}

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	recs := rec.waitFor(t, 4*time.Second, func(list []capturedLog) bool {
		return len(list) >= 3 && list[len(list)-1].Level == slog.LevelInfo
	})
	cancel()
	<-done

	if recs[0].Level != slog.LevelWarn ||
		recs[0].Attrs["step"].String() != stepStream ||
		recs[0].Attrs["busy"].Bool() ||
		recs[0].Attrs["failures"].Int64() != 1 {
		t.Fatalf("unexpected first warn: %+v", recs[0])
	}
	if recs[1].Level != slog.LevelWarn ||
		recs[1].Attrs["step"].String() != stepDial ||
		!recs[1].Attrs["busy"].Bool() ||
		recs[1].Attrs["failures"].Int64() != 2 {
		t.Fatalf("unexpected second warn (want immediate dial busy): %+v", recs[1])
	}
	hogsMu.Lock()
	elapsed := secondLostAt.Sub(firstLostDoneAt)
	hogsMu.Unlock()
	if elapsed > 500*time.Millisecond {
		t.Fatalf("reconnect after stream break took %v, expected immediate ErrBusy without slot wait", elapsed)
	}
}

// roomyWatchSlots lifts the per-connection watch-channel limit for a test that
// is not about slot accounting. A closed channel hands its slot back only once
// its close has gone out, asynchronously; these tests retry and reconnect within
// milliseconds (production waits 250ms to 1s), so on a loaded machine the
// previous subscription and the last refresh can still hold both default slots
// and the next dial is refused as busy: an extra loss the test did not cause.
func roomyWatchSlots(t *testing.T) {
	t.Helper()
	old := sshx.MaxWatchPerConn
	sshx.MaxWatchPerConn = 64
	t.Cleanup(func() { sshx.MaxWatchPerConn = old })
}

type fakeClock struct {
	mu     sync.Mutex
	cur    time.Time
	waits  []time.Duration
	onWait func(d time.Duration, cur time.Time) <-chan time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{cur: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (f *fakeClock) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cur
}

func (f *fakeClock) newTimer(d time.Duration) (<-chan time.Time, func()) {
	f.mu.Lock()
	f.waits = append(f.waits, d)
	onWait := f.onWait
	cur := f.cur
	if onWait == nil {
		f.cur = f.cur.Add(d)
		ch := make(chan time.Time, 1)
		ch <- f.cur
		f.mu.Unlock()
		return ch, func() {}
	}
	f.mu.Unlock()
	if ch := onWait(d, cur); ch != nil {
		return ch, func() {}
	}
	f.mu.Lock()
	f.cur = f.cur.Add(d)
	out := make(chan time.Time, 1)
	out <- f.cur
	f.mu.Unlock()
	return out, func() {}
}

func (f *fakeClock) recordedWaits() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]time.Duration, len(f.waits))
	copy(out, f.waits)
	return out
}

// Saturating all Aux slots must not block Watcher subscribe or refresh,
// because Watcher uses the separate Watch channel quota.
func TestWatcherNotBlockedWhenAuxQuotaFull(t *testing.T) {
	roomyWatchSlots(t)
	oldMax := sshx.MaxAuxPerConn
	sshx.MaxAuxPerConn = 2
	defer func() { sshx.MaxAuxPerConn = oldMax }()

	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	var snapCalls atomic.Int32
	sendEvent := make(chan struct{})
	subReady := make(chan struct{})
	var subOnce sync.Once

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				status := StatusWorking
				if snapCalls.Add(1) >= 2 {
					status = StatusBlocked
				}
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1","agent_status":"` + status + `"}]}}}` + "\n"))
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				subOnce.Do(func() { close(subReady) })
				<-sendEvent
				_, _ = ch.Write([]byte(`{"event":"pane.agent_status_changed","data":{}}` + "\n"))
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Fill every Aux slot before starting the watcher.
	hog1, err := Dial(ctx, c, "/run/herdr/aux.sock")
	if err != nil {
		t.Fatalf("aux hog1: %v", err)
	}
	defer hog1.Close()
	hog2, err := Dial(ctx, c, "/run/herdr/aux.sock")
	if err != nil {
		t.Fatalf("aux hog2: %v", err)
	}
	defer hog2.Close()
	if _, err := Dial(ctx, c, "/run/herdr/aux.sock"); !errors.Is(err, sshx.ErrBusy) {
		t.Fatalf("expected 3rd Aux Dial to return ErrBusy, got %v", err)
	}

	rec := newLogRecorder()
	var lostCalls atomic.Int32
	refreshed := make(chan *Snapshot, 4)
	w := NewWatcher(c, "/run/herdr/watch.sock", func(s *Snapshot) {
		select {
		case refreshed <- s:
		default:
		}
	}, nil)
	w.Log = slog.New(rec)
	w.kickSettle = 5 * time.Millisecond
	w.OnLost = func() { lostCalls.Add(1) }

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	<-subReady
	close(sendEvent)

	for {
		select {
		case s := <-refreshed:
			if len(s.Panes) == 1 && s.Panes[0].AgentStatus == StatusBlocked {
				cancel()
				<-done
				if lostCalls.Load() != 0 {
					t.Fatalf("OnLost called %d times while Aux full, want 0", lostCalls.Load())
				}
				if recs := rec.snapshot(); len(recs) != 0 {
					t.Fatalf("expected 0 logs while Aux full, got %+v", recs)
				}
				return
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for refreshed snapshot while Aux full")
		}
	}
}

// Consecutive refresh failures lasting 5 seconds while the event subscription
// stays alive must recover without calling OnLost or logging Warn.
func TestWatcherRefreshTransientFailureRecoversWithoutLost(t *testing.T) {
	roomyWatchSlots(t)
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	fc := newFakeClock()
	t0 := fc.now()
	var snapCalls atomic.Int32
	subReady := make(chan struct{})
	sendEvent := make(chan struct{})
	var subOnce sync.Once

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				n := snapCalls.Add(1)
				if n == 1 {
					_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1","agent_status":"working"}]}}}` + "\n"))
					return
				}
				if fc.now().Sub(t0) < 5*time.Second {
					// Fail refresh for the first 5 simulated seconds.
					return
				}
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1","agent_status":"blocked"}]}}}` + "\n"))
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				subOnce.Do(func() { close(subReady) })
				<-sendEvent
				_, _ = ch.Write([]byte(`{"event":"pane.agent_status_changed","data":{}}` + "\n"))
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rec := newLogRecorder()
	var lostCalls atomic.Int32
	var keptPrevSnap atomic.Bool
	recovered := make(chan struct{}, 1)

	w := NewWatcher(c, "/run/herdr/transient.sock", func(s *Snapshot) {
		if len(s.Panes) == 1 && s.Panes[0].AgentStatus == StatusBlocked {
			select {
			case recovered <- struct{}{}:
			default:
			}
		}
	}, nil)
	w.SessionID = "sess-transient"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.kickSettle = 5 * time.Millisecond
	w.nowFunc = fc.now
	w.retryTimerFunc = fc.newTimer
	w.OnLost = func() { lostCalls.Add(1) }

	fc.onWait = func(d time.Duration, cur time.Time) <-chan time.Time {
		if snap := w.Latest(); snap != nil && len(snap.Panes) == 1 && snap.Panes[0].AgentStatus == StatusWorking {
			keptPrevSnap.Store(true)
		}
		// Give the just-closed SSH channel a moment to finish async teardown so
		// the next instant fake-clock retry exercises the server rather than ErrBusy.
		time.Sleep(25 * time.Millisecond)
		return nil // advance fake clock and fire immediately
	}

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	<-subReady
	close(sendEvent)

	select {
	case <-recovered:
	case <-ctx.Done():
		t.Fatal("timed out waiting for refresh recovery after 5s transient failure")
	}
	cancel()
	<-done

	if lostCalls.Load() != 0 {
		t.Fatalf("OnLost called %d times, want 0", lostCalls.Load())
	}
	if !w.LostAt().IsZero() {
		t.Fatalf("LostAt() = %v, want zero", w.LostAt())
	}
	if !keptPrevSnap.Load() {
		t.Fatal("expected previous snapshot to remain available while refresh was failing")
	}
	wantWaits := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second}
	if got := fc.recordedWaits(); !slices.Equal(got, wantWaits) {
		t.Fatalf("retry waits = %v, want %v", got, wantWaits)
	}

	recs := rec.snapshot()
	var debugCount int
	for _, r := range recs {
		if r.Level >= slog.LevelWarn {
			t.Fatalf("unexpected non-debug log during 5s transient failure: %+v", r)
		}
		if r.Level == slog.LevelDebug {
			if r.Attrs["busy"].Bool() {
				t.Fatalf("unexpected busy error during snapshot failure test: %+v", r)
			}
			debugCount++
		}
	}
	if debugCount != 3 {
		t.Fatalf("debug log count = %d, want 3 (recs=%+v)", debugCount, recs)
	}
}

// Consecutive refresh failures exceeding 20 seconds while subscribed must
// trigger OnLost and log Warn with step=refresh.
func TestWatcherRefreshFailsPast20sTriggersLost(t *testing.T) {
	roomyWatchSlots(t)
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	fc := newFakeClock()
	var snapCalls atomic.Int32
	var lostCalls atomic.Int32
	var subCount atomic.Int32
	sendEvent := make(chan struct{})

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				n := snapCalls.Add(1)
				if n == 1 || lostCalls.Load() > 0 {
					_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
					return
				}
				// Keep failing refresh until OnLost has fired.
				return
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				if subCount.Add(1) == 1 {
					<-sendEvent
					_, _ = ch.Write([]byte(`{"event":"pane.agent_status_changed","data":{}}` + "\n"))
				}
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rec := newLogRecorder()
	var prematureLost atomic.Bool
	w := NewWatcher(c, "/run/herdr/giveup.sock", nil, nil)
	w.SessionID = "sess-giveup"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.baseBackoff = 5 * time.Millisecond
	w.maxBackoff = 10 * time.Millisecond
	w.kickSettle = 5 * time.Millisecond
	w.nowFunc = fc.now
	w.retryTimerFunc = fc.newTimer
	w.OnLost = func() { lostCalls.Add(1) }

	fc.onWait = func(d time.Duration, cur time.Time) <-chan time.Time {
		if lostCalls.Load() != 0 {
			prematureLost.Store(true)
		}
		time.Sleep(25 * time.Millisecond)
		return nil
	}

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	close(sendEvent)
	recs := rec.waitFor(t, 4*time.Second, func(list []capturedLog) bool {
		return len(list) > 0 && list[len(list)-1].Level == slog.LevelInfo
	})
	cancel()
	<-done

	if prematureLost.Load() {
		t.Fatal("OnLost fired before 20s refresh retry window elapsed")
	}
	if lostCalls.Load() != 1 {
		for _, r := range recs {
			t.Logf("log: %s %s %v", r.Level, r.Msg, r.Attrs)
		}
		t.Fatalf("OnLost calls = %d, want 1", lostCalls.Load())
	}
	wantWaits := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 5 * time.Second}
	if got := fc.recordedWaits(); !slices.Equal(got, wantWaits) {
		t.Fatalf("retry waits = %v, want %v", got, wantWaits)
	}

	var debugCount int
	var warnRec *capturedLog
	for i := range recs {
		switch recs[i].Level {
		case slog.LevelDebug:
			debugCount++
		case slog.LevelWarn:
			if warnRec == nil {
				warnRec = &recs[i]
			}
		}
	}
	if debugCount != 5 {
		t.Fatalf("debug log count = %d, want 5 (recs=%+v)", debugCount, recs)
	}
	if warnRec == nil {
		t.Fatalf("expected Warn log after 20s give-up: %+v", recs)
	}
	if warnRec.Attrs["step"].String() != stepRefresh {
		t.Fatalf("step = %q, want %q", warnRec.Attrs["step"].String(), stepRefresh)
	}
	if warnRec.Attrs["busy"].Bool() {
		t.Fatalf("busy = true, want false (err=%q)", warnRec.Attrs["err"].String())
	}
	if warnRec.Attrs["session"].String() != "sess-giveup" || warnRec.Attrs["server"].String() != "default" {
		t.Fatalf("unexpected warn attrs: %+v", warnRec.Attrs)
	}
	if warnRec.Attrs["failures"].Int64() != 1 {
		t.Fatalf("failures = %d, want 1", warnRec.Attrs["failures"].Int64())
	}
	if warnRec.Attrs["err"].String() == "" {
		t.Fatal("expected non-empty err in warn log")
	}
}

// If the event subscription stream breaks while refresh is waiting to retry,
// the watcher must report stream loss immediately rather than waiting 20s.
func TestWatcherStreamBreakDuringRefreshRetryTriggersLostImmediately(t *testing.T) {
	roomyWatchSlots(t)
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	fc := newFakeClock()
	var snapCalls atomic.Int32
	var subCalls atomic.Int32
	breakStream := make(chan struct{})
	retryWaiting := make(chan struct{})
	var waitOnce sync.Once

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				n := snapCalls.Add(1)
				if n == 2 {
					// Fail the first post-subscribe refresh so watcher enters retry wait.
					return
				}
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				if subCalls.Add(1) == 1 {
					_, _ = ch.Write([]byte(`{"event":"pane.agent_status_changed","data":{}}` + "\n"))
					<-breakStream
					return
				}
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rec := newLogRecorder()
	var lostCalls atomic.Int32
	w := NewWatcher(c, "/run/herdr/streambreak.sock", nil, nil)
	w.SessionID = "sess-streambreak"
	w.ServerName = "default"
	w.Log = slog.New(rec)
	w.baseBackoff = 5 * time.Millisecond
	w.maxBackoff = 10 * time.Millisecond
	w.kickSettle = 5 * time.Millisecond
	w.nowFunc = fc.now
	w.retryTimerFunc = fc.newTimer
	w.OnLost = func() { lostCalls.Add(1) }

	// Block the retry timer indefinitely: only stream break can wake the watcher.
	fc.onWait = func(d time.Duration, cur time.Time) <-chan time.Time {
		waitOnce.Do(func() { close(retryWaiting) })
		return make(chan time.Time)
	}

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	select {
	case <-retryWaiting:
	case <-ctx.Done():
		t.Fatal("timed out waiting for watcher to enter refresh retry wait")
	}
	close(breakStream)

	recs := rec.waitFor(t, 4*time.Second, func(list []capturedLog) bool {
		return len(list) > 0 && list[len(list)-1].Level == slog.LevelInfo
	})
	cancel()
	<-done

	if lostCalls.Load() != 1 {
		t.Fatalf("OnLost calls = %d, want 1", lostCalls.Load())
	}
	var warnRec *capturedLog
	for i := range recs {
		if recs[i].Level == slog.LevelWarn {
			warnRec = &recs[i]
			break
		}
	}
	if warnRec == nil {
		t.Fatalf("expected Warn log on stream break: %+v", recs)
	}
	if warnRec.Attrs["step"].String() != stepStream {
		t.Fatalf("step = %q, want %q", warnRec.Attrs["step"].String(), stepStream)
	}
}

func TestWatcherDisconnectAndReconnectHooks(t *testing.T) {
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	var attempts atomic.Int32
	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		if attempts.Add(1) <= 2 {
			_ = nc.Reject(ssh.ConnectionFailed, "temporary outage")
			return true
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				_, _ = io.Copy(io.Discard, r)
			}
		}()
		return true
	})

	c, err := ssh.Dial("tcp", srv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var (
		mu          sync.Mutex
		discSteps   []string
		discBusies  []bool
		reconnDurs  []time.Duration
		reconnFails []int
	)
	reconnected := make(chan struct{}, 1)

	w := NewWatcher(c, "/run/herdr/hooks.sock", nil, nil)
	w.baseBackoff = 15 * time.Millisecond
	w.maxBackoff = 30 * time.Millisecond
	w.OnDisconnect = func(step string, busy bool) {
		mu.Lock()
		discSteps = append(discSteps, step)
		discBusies = append(discBusies, busy)
		mu.Unlock()
	}
	w.OnReconnect = func(downFor time.Duration, failures int) {
		mu.Lock()
		reconnDurs = append(reconnDurs, downFor)
		reconnFails = append(reconnFails, failures)
		mu.Unlock()
		select {
		case reconnected <- struct{}{}:
		default:
		}
	}

	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	select {
	case <-reconnected:
	case <-ctx.Done():
		t.Fatal("timed out waiting for OnReconnect")
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(discSteps) != 1 || discSteps[0] != stepDial || discBusies[0] {
		t.Fatalf("OnDisconnect = (%v, %v), want ([dial], [false])", discSteps, discBusies)
	}
	if len(reconnFails) != 1 || reconnFails[0] != 2 {
		t.Fatalf("OnReconnect failures = %v, want [2]", reconnFails)
	}
	if reconnDurs[0] <= 0 {
		t.Fatalf("OnReconnect downFor = %v, want > 0", reconnDurs[0])
	}
}

func TestWatcherLatestAtUsesSnapshotStartTime(t *testing.T) {
	roomyWatchSlots(t)
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	startTime := time.Unix(1700000100, 0)
	var curNow atomic.Int64
	curNow.Store(startTime.UnixNano())

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			if req.Method == "session.snapshot" {
				// Advance the clock while Snapshot RPC is in flight.
				curNow.Store(startTime.Add(5 * time.Second).UnixNano())
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	w := NewWatcher(c, "/run/herdr/start-time.sock", nil, nil)
	w.nowFunc = func() time.Time { return time.Unix(0, curNow.Load()) }

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := w.refresh(ctx, 0); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	snap, at := w.LatestAt()
	if snap == nil {
		t.Fatal("expected snapshot")
	}
	if !at.Equal(startTime) {
		t.Fatalf("LatestAt() = %v, want scan start time %v (not completion time)", at, startTime)
	}
}
