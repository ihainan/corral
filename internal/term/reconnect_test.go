package term

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/testutil"
)

func dialTestSSH(t *testing.T, srv *testutil.SSHServer) *ssh.Client {
	t.Helper()
	guard := netguard.New([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}, nil)
	res, err := sshx.Dial(context.Background(), guard, sshx.Target{
		Address:  "127.0.0.1",
		Port:     srv.Addr.Port,
		User:     "u",
		Password: "p",
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	return res.Client
}

func TestSessionReconnectingAndReattach(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	defer m.Shutdown()

	lostCh := make(chan *Session, 1)
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(2*time.Second).UnixMilli()) {
			return false
		}
		select {
		case lostCh <- s:
		default:
		}
		return true
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := m.Start(context.Background(), res, 1, 10, "box", dialTestSSH(t, srv), StartOptions{
		Cols:        80,
		Rows:        24,
		Persistence: "tmux",
		TmuxSession: "work",
		AttachOnly:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sess.SetTmuxSessionID("$0")

	sub, _, _, _, ev, err := sess.Attach(0, false)
	if err != nil || ev != nil {
		t.Fatalf("Attach: err=%v ev=%+v", err, ev)
	}
	defer sess.Detach(sub)

	// Drop the active SSH transport.
	srv.DropConnections()

	select {
	case got := <-lostCh:
		if got.ID != sess.ID {
			t.Fatalf("OnLost session = %q, want %q", got.ID, sess.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnLost")
	}

	// Viewer stays attached and receives a non-final reconnecting event.
	select {
	case e := <-sub.Events:
		if e.State != StateReconnecting || e.Attempt != 1 || e.NextRetryAt == 0 {
			t.Fatalf("reconnecting event = %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing reconnecting event")
	}
	select {
	case <-sub.Done():
		t.Fatal("sub closed while reconnecting")
	default:
	}

	// Writing while reconnecting returns ErrReconnecting cleanly.
	if err := sess.Write(context.Background(), []byte("x")); err != ErrReconnecting {
		t.Fatalf("Write while reconnecting = %v, want ErrReconnecting", err)
	}

	// UpdateReconnect notifies viewer of attempt 2.
	nextAt := time.Now().Add(5 * time.Second).UnixMilli()
	if !sess.UpdateReconnect(2, nextAt) {
		t.Fatal("UpdateReconnect returned false")
	}
	select {
	case e := <-sub.Events:
		if e.State != StateReconnecting || e.Attempt != 2 || e.NextRetryAt != nextAt {
			t.Fatalf("update event = %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing update event")
	}

	// Reattach in-place with a new SSH client.
	if err := m.Reattach(context.Background(), sess, dialTestSSH(t, srv)); err != nil {
		t.Fatalf("Reattach: %v", err)
	}
	if sess.State() != StateRunning {
		t.Fatalf("state after Reattach = %q, want running", sess.State())
	}
	select {
	case e := <-sub.Events:
		if e.State != StateRunning {
			t.Fatalf("running event = %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing running event")
	}

	// New input/output flows over the same session and viewer subscription.
	if err := sess.Write(context.Background(), []byte("after-reattach\n")); err != nil {
		t.Fatalf("Write after reattach: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var seen []byte
	for !bytes.Contains(seen, []byte("after-reattach")) {
		select {
		case ch := <-sub.C:
			seen = append(seen, ch.Data...)
		case <-time.After(time.Until(deadline)):
			t.Fatalf("did not receive echoed output after reattach; got %q", string(seen))
		}
	}
}

func TestSessionReconnectFailClosesSub(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	defer m.Shutdown()

	entered := make(chan struct{}, 1)
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli()) {
			return false
		}
		entered <- struct{}{}
		return true
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := m.Start(context.Background(), res, 1, 10, "box", dialTestSSH(t, srv), StartOptions{
		Cols:        80,
		Rows:        24,
		Persistence: "tmux",
		TmuxSession: "work",
		AttachOnly:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	sub, _, _, _, _, err := sess.Attach(0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Detach(sub)

	srv.DropConnections()
	<-entered
	<-sub.Events // reconnecting

	sess.FailReconnect("authentication failed", "auth_failed")
	select {
	case e := <-sub.Events:
		if e.State != StateLost || e.Reason != "authentication failed" || e.ReasonCode != "auth_failed" {
			t.Fatalf("final event = %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing final lost event")
	}
	select {
	case <-sub.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("sub not closed on FailReconnect")
	}
}

func TestReattachKeepsNonNilClientWhileReconnecting(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	defer m.Shutdown()

	entered := make(chan struct{}, 1)
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli()) {
			return false
		}
		entered <- struct{}{}
		return true
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	oldClient := dialTestSSH(t, srv)
	sess, err := m.Start(context.Background(), res, 1, 10, "box", oldClient, StartOptions{
		Cols: 80, Rows: 24, Persistence: "tmux", TmuxSession: "work", AttachOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sess.SetTmuxSessionID("$0")

	srv.DropConnections()
	<-entered

	// Client stays non-nil (pointing at the closed old client) during StateReconnecting.
	c := sess.Client()
	if c == nil {
		t.Fatal("sess.Client() is nil while reconnecting; want old closed client retained")
	}
	if c != oldClient {
		t.Fatal("sess.Client() changed unexpectedly before Reattach")
	}
	// Side-channel calls on the closed client must return an error, never panic.
	if _, err := sshx.Output(context.Background(), c, "echo hi", 1024); err == nil {
		t.Fatal("sshx.Output on closed client unexpectedly succeeded")
	}
	if _, err := sshx.DialVia(context.Background(), c, "tcp", "127.0.0.1:80", sshx.DialOptions{Aux: true}); err == nil {
		t.Fatal("sshx.DialVia on closed client unexpectedly succeeded")
	}

	// Reattach atomically replaces the client pointer.
	newClient := dialTestSSH(t, srv)
	if err := m.Reattach(context.Background(), sess, newClient); err != nil {
		t.Fatalf("Reattach: %v", err)
	}
	if sess.Client() != newClient {
		t.Fatal("sess.Client() was not atomically replaced on Reattach")
	}

	// Closing keeps Client() non-nil too.
	sess.Close(ReasonUserClosed)
	if sess.Client() == nil {
		t.Fatal("sess.Client() became nil after Close")
	}
}

func TestReattachAndReserveNoDeadlock(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 10)
	defer m.Shutdown()

	entered := make(chan struct{}, 1)
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli()) {
			return false
		}
		entered <- struct{}{}
		return true
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := m.Start(context.Background(), res, 1, 10, "box", dialTestSSH(t, srv), StartOptions{
		Cols: 80, Rows: 24, Persistence: "tmux", TmuxSession: "work", AttachOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sess.SetTmuxSessionID("$0")

	srv.DropConnections()
	<-entered

	atInstall := make(chan struct{})
	proceedInstall := make(chan struct{})
	m.beforeReattachInstall = func() {
		close(atInstall)
		<-proceedInstall
	}

	reattachDone := make(chan error, 1)
	go func() {
		reattachDone <- m.Reattach(context.Background(), sess, dialTestSSH(t, srv))
	}()

	<-atInstall

	// Run concurrent Reserve calls while Reattach acquires Session.sizeMu -> Session.mu
	// and reads m.Closing() (must not acquire Manager.mu).
	reserveDone := make(chan struct{})
	go func() {
		defer close(reserveDone)
		for range 50 {
			r, rerr := m.Reserve(1)
			if rerr != nil {
				t.Errorf("Reserve failed: %v", rerr)
				return
			}
			r.Release()
		}
	}()
	close(proceedInstall)

	select {
	case err := <-reattachDone:
		if err != nil {
			t.Fatalf("Reattach: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock between Reattach and Reserve")
	}
	select {
	case <-reserveDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Reserve goroutine hung")
	}
}

func TestEnterReconnectingWithPendingCloseDoesNotInvokeCallback(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	defer m.Shutdown()

	var callerMu sync.Mutex
	onEndCalled := make(chan string, 1)
	m.OnEnd = func(s *Session, state string, _ time.Duration) {
		// Re-acquiring callerMu here would self-deadlock if EnterReconnecting
		// invoked s.end synchronously while callerMu was held.
		callerMu.Lock()
		//lint:ignore SA2001 intentionally acquires callerMu to detect synchronous self-deadlock
		callerMu.Unlock()
		onEndCalled <- state
	}
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		// Simulate pendingCloseReason set between beginLost and EnterReconnecting.
		s.SetPendingCloseReason(ReasonUserClosed)
		callerMu.Lock()
		ok := s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli())
		callerMu.Unlock()
		return ok
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := m.Start(context.Background(), res, 1, 10, "box", dialTestSSH(t, srv), StartOptions{
		Cols: 80, Rows: 24, Persistence: "tmux", TmuxSession: "work", AttachOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	srv.DropConnections()

	select {
	case st := <-onEndCalled:
		if st != StateClosed {
			t.Fatalf("final state = %q, want closed", st)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnEnd (possible self-deadlock)")
	}
	if sess.Snapshot().Reason != ReasonUserClosed {
		t.Fatalf("reason = %q, want %q", sess.Snapshot().Reason, ReasonUserClosed)
	}
}

func TestReaperEndsStuckReconnectingSession(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	m.SetReconnectWindow(10 * time.Minute)
	defer m.Shutdown()

	baseNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	entered := make(chan struct{}, 1)
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		if !s.EnterReconnecting(baseNow, 3, baseNow.Add(time.Minute).UnixMilli()) {
			return false
		}
		s.SetReconnectDeadline(baseNow.Add(10 * time.Minute))
		entered <- struct{}{}
		return true
	}

	var expiredCalls atomic.Int32
	m.OnReconnectExpired = func(s *Session, disconnectedAt time.Time, attempts int) {
		expiredCalls.Add(1)
		if !disconnectedAt.Equal(baseNow) || attempts != 3 {
			t.Errorf("OnReconnectExpired got disconnectedAt=%v attempts=%d", disconnectedAt, attempts)
		}
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := m.Start(context.Background(), res, 1, 10, "box", dialTestSSH(t, srv), StartOptions{
		Cols: 80, Rows: 24, Persistence: "tmux", TmuxSession: "work", AttachOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	srv.DropConnections()
	<-entered

	// Before deadline: stays reconnecting.
	m.reapOnce(baseNow.Add(5 * time.Minute))
	if sess.State() != StateReconnecting {
		t.Fatalf("state before deadline = %q, want reconnecting", sess.State())
	}

	// Past deadline: reaper terminates with window_exceeded and fires callback once.
	m.reapOnce(baseNow.Add(11 * time.Minute))
	ev := sess.StateEvent()
	if ev.State != StateLost || ev.ReasonCode != "window_exceeded" {
		t.Fatalf("state after reap = %+v, want lost/window_exceeded", ev)
	}
	if expiredCalls.Load() != 1 {
		t.Fatalf("OnReconnectExpired calls = %d, want 1", expiredCalls.Load())
	}
}

type blockingWriteCloser struct {
	started chan struct{}
	unblock chan struct{}
	mu      sync.Mutex
	writes  [][]byte
	once    sync.Once
}

func (b *blockingWriteCloser) Write(p []byte) (int, error) {
	cp := append([]byte(nil), p...)
	b.mu.Lock()
	b.writes = append(b.writes, cp)
	b.mu.Unlock()
	b.once.Do(func() { close(b.started) })
	<-b.unblock
	return len(p), nil
}

func (b *blockingWriteCloser) Close() error { return nil }

func TestWriteAndWriterIsolatedAcrossGenerations(t *testing.T) {
	oldStop := make(chan struct{})
	oldInput := make(chan *inputItem, 1)
	oldStdin := &blockingWriteCloser{started: make(chan struct{}), unblock: make(chan struct{})}

	s := &Session{
		ID:       "gen-iso",
		state:    StateRunning,
		connGen:  1,
		connStop: oldStop,
		input:    oldInput,
		stdin:    oldStdin,
		buf:      newRing(ringSize),
		subs:     map[*Sub]struct{}{},
		finished: make(chan struct{}),
	}
	oldWriterDone := make(chan struct{})
	go func() {
		defer close(oldWriterDone)
		s.writer(oldStdin, oldInput, oldStop)
	}()

	// 1. First write is picked up by old writer and blocks inside oldStdin.Write.
	if err := s.Write(context.Background(), []byte("first")); err != nil {
		t.Fatalf("first Write: %v", err)
	}
	<-oldStdin.started
	// 2. Fill the 1-slot oldInput buffer so a subsequent Write takes the slow path.
	if err := s.Write(context.Background(), []byte("fill")); err != nil {
		t.Fatalf("fill Write: %v", err)
	}

	// 3. Start a slow-path Write on gen 1 that blocks waiting for space in oldInput.
	slowDone := make(chan error, 1)
	go func() {
		slowDone <- s.Write(context.Background(), []byte("stale-gen1-input"))
	}()
	// Wait briefly until slow Write is blocked on oldInput (cannot be enqueued yet).
	time.Sleep(20 * time.Millisecond)

	// 4. Transition to StateReconnecting (closes oldStop, nils s.input) and
	// install gen 2 with a fresh queue and stdin.
	if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli()) {
		t.Fatal("EnterReconnecting failed")
	}

	// Slow Write from gen 1 must fail with ErrReconnecting (never land in gen 2).
	select {
	case err := <-slowDone:
		if !errors.Is(err, ErrReconnecting) {
			t.Fatalf("slow gen-1 Write err = %v, want ErrReconnecting", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("slow gen-1 Write did not unblock on EnterReconnecting")
	}

	newStop := make(chan struct{})
	newInput := make(chan *inputItem, inputQueue)
	var newBuf bytes.Buffer
	var newMu sync.Mutex
	newGot := make(chan struct{}, 4)
	newStdin := &recordingWriteCloser{
		onWrite: func(p []byte) {
			newMu.Lock()
			newBuf.Write(p)
			newMu.Unlock()
			newGot <- struct{}{}
		},
	}

	s.mu.Lock()
	s.connGen = 2
	s.connStop = newStop
	s.input = newInput
	s.stdin = newStdin
	s.state = StateRunning
	s.mu.Unlock()

	newWriterDone := make(chan struct{})
	go func() {
		defer close(newWriterDone)
		s.writer(newStdin, newInput, newStop)
	}()

	// 5. Write gen-2 input while old writer is still alive (unblocking it right now).
	if err := s.Write(context.Background(), []byte("fresh-gen2")); err != nil {
		t.Fatalf("gen-2 Write: %v", err)
	}
	close(oldStdin.unblock)

	select {
	case <-oldWriterDone:
	case <-time.After(2 * time.Second):
		t.Fatal("old writer did not exit after stop")
	}
	select {
	case <-newGot:
	case <-time.After(2 * time.Second):
		t.Fatal("new writer did not receive gen-2 input")
	}

	newMu.Lock()
	gotNew := newBuf.String()
	newMu.Unlock()
	if gotNew != "fresh-gen2" {
		t.Fatalf("new stdin received %q, want %q", gotNew, "fresh-gen2")
	}
	oldStdin.mu.Lock()
	for _, w := range oldStdin.writes {
		if bytes.Contains(w, []byte("fresh-gen2")) {
			t.Fatalf("old writer stole gen-2 input: %q", string(w))
		}
	}
	oldStdin.mu.Unlock()

	close(newStop)
	<-newWriterDone
}

type recordingWriteCloser struct {
	onWrite func([]byte)
}

func (r *recordingWriteCloser) Write(p []byte) (int, error) {
	r.onWrite(p)
	return len(p), nil
}
func (r *recordingWriteCloser) Close() error { return nil }

type chanReader struct {
	ch chan []byte
}

func (r *chanReader) Read(p []byte) (int, error) {
	b, ok := <-r.ch
	if !ok {
		return 0, io.EOF
	}
	return copy(p, b), nil
}

func TestStalePumpBytesDroppedAfterReattach(t *testing.T) {
	s := &Session{
		ID:       "stale-pump",
		state:    StateRunning,
		connGen:  1,
		buf:      newRing(ringSize),
		subs:     map[*Sub]struct{}{},
		finished: make(chan struct{}),
	}
	oldR := &chanReader{ch: make(chan []byte, 2)}
	var oldWG sync.WaitGroup
	oldWG.Add(1)
	go s.pumpWG(oldR, &oldWG, 1)

	oldR.ch <- []byte("gen1-ok")
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.Lock()
		all, _, _ := s.buf.all()
		s.mu.Unlock()
		if bytes.Contains(all, []byte("gen1-ok")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for gen1-ok")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Simulate reconnect advancing to gen 2 and emitting new output.
	s.mu.Lock()
	s.connGen = 2
	s.writeOutputLocked([]byte("|gen2-new"))
	s.mu.Unlock()

	// Late bytes arrive from gen 1's reader: must be dropped and pump must exit.
	oldR.ch <- []byte("|STALE-GEN1")
	oldWG.Wait()

	s.mu.Lock()
	all, _, _ := s.buf.all()
	s.mu.Unlock()
	if string(all) != "gen1-ok|gen2-new" {
		t.Fatalf("ring buffer = %q, want %q (stale bytes leaked!)", string(all), "gen1-ok|gen2-new")
	}
}

func TestResizeConfirmedDuringReconnectingAppliedOnReattach(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	defer m.Shutdown()

	entered := make(chan struct{}, 1)
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli()) {
			return false
		}
		entered <- struct{}{}
		return true
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := m.Start(context.Background(), res, 1, 10, "box", dialTestSSH(t, srv), StartOptions{
		Cols: 80, Rows: 24, Persistence: "tmux", TmuxSession: "work", AttachOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sess.SetTmuxSessionID("$0")
	sub, _, _, _, _, err := sess.AttachAs("win1", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Detach(sub)

	srv.DropConnections()
	<-entered

	// Pause Reattach right after RequestPty(80x24) succeeded and before installing.
	atInstall := make(chan struct{})
	proceedInstall := make(chan struct{})
	m.beforeReattachInstall = func() {
		close(atInstall)
		<-proceedInstall
	}

	reattachDone := make(chan error, 1)
	go func() {
		reattachDone <- m.Reattach(context.Background(), sess, dialTestSSH(t, srv))
	}()

	<-atInstall

	// Browser confirms a new size (132x43) while still in StateReconnecting.
	if err := sess.ResizeFrom(sub, 1, true, 132, 43); err != nil {
		t.Fatalf("ResizeFrom: %v", err)
	}
	close(proceedInstall)

	if err := <-reattachDone; err != nil {
		t.Fatalf("Reattach: %v", err)
	}

	// Verify ptySize on the newly installed connection was updated to 132x43.
	sess.sizeMu.Lock()
	gotPTY := sess.ptySize
	sess.sizeMu.Unlock()
	if gotPTY != [2]int{132, 43} {
		t.Fatalf("ptySize after Reattach = %v, want [132 43]", gotPTY)
	}
}

func TestReattachImmediateExitNotPublishedRunning(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	defer m.Shutdown()

	entered := make(chan struct{}, 1)
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli()) {
			return false
		}
		entered <- struct{}{}
		return true
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := m.Start(context.Background(), res, 1, 10, "box", dialTestSSH(t, srv), StartOptions{
		Cols: 80, Rows: 24, Persistence: "tmux", TmuxSession: "work", AttachOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sess.SetTmuxSessionID("$0")
	sub, _, _, _, _, err := sess.Attach(0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Detach(sub)

	srv.DropConnections()
	<-entered
	<-sub.Events // reconnecting

	// Next attach exec exits immediately with status 1 (simulating vanished tmux session).
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		return func(ch ssh.Channel) {
			_, _ = ch.Write([]byte("can't find session: work\n"))
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
		}
	})

	err = m.Reattach(context.Background(), sess, dialTestSSH(t, srv))
	var attachErr *AttachExitError
	if !errors.As(err, &attachErr) || attachErr.Status != 1 {
		t.Fatalf("Reattach err = %v, want *AttachExitError{Status: 1}", err)
	}
	if sess.State() != StateReconnecting {
		t.Fatalf("state after failed Reattach = %q, want reconnecting", sess.State())
	}
	select {
	case ev := <-sub.Events:
		t.Fatalf("unexpected event published on failed Reattach: %+v", ev)
	default:
	}
}

func TestFailReconnectReturnsFalseWhenAlreadyClosed(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	defer m.Shutdown()

	entered := make(chan struct{}, 1)
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli()) {
			return false
		}
		entered <- struct{}{}
		return true
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := m.Start(context.Background(), res, 1, 10, "box", dialTestSSH(t, srv), StartOptions{
		Cols: 80, Rows: 24, Persistence: "tmux", TmuxSession: "work", AttachOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	srv.DropConnections()
	<-entered

	sess.Close(ReasonUserClosed)
	if sess.FailReconnect("window exceeded", "window_exceeded") {
		t.Fatal("FailReconnect returned true on already-closed session")
	}
	if sess.State() != StateClosed {
		t.Fatalf("state = %q, want closed", sess.State())
	}
}

func TestMultiChunkWritePinnedToSingleGeneration(t *testing.T) {
	oldStop := make(chan struct{})
	oldInput := make(chan *inputItem, 1)
	oldStdin := &blockingWriteCloser{
		started: make(chan struct{}),
		unblock: make(chan struct{}),
	}
	s := &Session{
		ID:       "multi-chunk-gen",
		state:    StateRunning,
		connGen:  1,
		connStop: oldStop,
		input:    oldInput,
		stdin:    oldStdin,
		buf:      newRing(ringSize),
		subs:     map[*Sub]struct{}{},
		finished: make(chan struct{}),
	}
	oldWriterDone := make(chan struct{})
	go func() {
		defer close(oldWriterDone)
		s.writer(oldStdin, oldInput, oldStop)
	}()

	// Block old writer inside oldStdin.Write so oldInput (cap 1) accepts chunk 1
	// and blocks on chunk 2.
	if err := s.Write(context.Background(), []byte("hold")); err != nil {
		t.Fatalf("hold Write: %v", err)
	}
	<-oldStdin.started

	payload := make([]byte, inputChunk+128)
	for i := range inputChunk {
		payload[i] = 'A'
	}
	copy(payload[inputChunk:], "SECOND-CHUNK-MUST-NOT-LEAK")

	type res struct {
		sent int
		err  error
	}
	writeDone := make(chan res, 1)
	go func() {
		n, err := s.WriteFrom(context.Background(), nil, 1, payload)
		writeDone <- res{sent: n, err: err}
	}()

	// Wait until chunk 1 is queued in oldInput (cap 1) and chunk 2 is blocked.
	deadline := time.Now().Add(2 * time.Second)
	for len(oldInput) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("chunk 1 did not enqueue into oldInput")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)

	// Transition through reconnecting directly to gen 2 BEFORE chunk 2 can enqueue.
	if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli()) {
		t.Fatal("EnterReconnecting failed")
	}
	newStop := make(chan struct{})
	newInput := make(chan *inputItem, inputQueue)
	var newMu sync.Mutex
	var newBuf bytes.Buffer
	newStdin := &recordingWriteCloser{
		onWrite: func(p []byte) {
			newMu.Lock()
			newBuf.Write(p)
			newMu.Unlock()
		},
	}
	s.mu.Lock()
	s.connGen = 2
	s.connStop = newStop
	s.input = newInput
	s.stdin = newStdin
	s.state = StateRunning
	s.mu.Unlock()
	newWriterDone := make(chan struct{})
	go func() {
		defer close(newWriterDone)
		s.writer(newStdin, newInput, newStop)
	}()

	select {
	case r := <-writeDone:
		if !errors.Is(r.err, ErrStaleGeneration) && !errors.Is(r.err, ErrReconnecting) {
			t.Fatalf("WriteFrom err = %v, want ErrStaleGeneration or ErrReconnecting", r.err)
		}
		if r.sent != inputChunk {
			t.Fatalf("WriteFrom sent = %d, want %d", r.sent, inputChunk)
		}
		unsent := payload[r.sent:]
		if !bytes.HasPrefix(unsent, []byte("SECOND-CHUNK-MUST-NOT-LEAK")) {
			t.Fatalf("unexpected unsent suffix: %q", string(unsent))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WriteFrom did not unblock on generation change")
	}

	// Gen 2 must have received zero bytes from the gen-1 multi-chunk message.
	time.Sleep(30 * time.Millisecond)
	newMu.Lock()
	gotNew := newBuf.String()
	newMu.Unlock()
	if gotNew != "" {
		t.Fatalf("gen 2 received leaked bytes from gen 1 message: %q", gotNew)
	}

	close(oldStdin.unblock)
	<-oldWriterDone
	close(newStop)
	<-newWriterDone
}

type failingWriteCloser struct {
	mu      sync.Mutex
	failErr error
	started chan struct{}
	unblock chan struct{}
}

func (f *failingWriteCloser) Write(p []byte) (int, error) {
	select {
	case f.started <- struct{}{}:
	default:
	}
	<-f.unblock
	f.mu.Lock()
	defer f.mu.Unlock()
	return 0, f.failErr
}
func (f *failingWriteCloser) Close() error { return nil }

func TestQueuedAndFailedStdinWriteEmitInputRejected(t *testing.T) {
	t.Run("queued_input_discarded_on_enter_reconnecting", func(t *testing.T) {
		oldStop := make(chan struct{})
		oldInput := make(chan *inputItem, 4)
		oldStdin := &blockingWriteCloser{
			started: make(chan struct{}),
			unblock: make(chan struct{}),
		}
		s := &Session{
			ID:       "queued-drop",
			state:    StateRunning,
			connGen:  1,
			connStop: oldStop,
			input:    oldInput,
			stdin:    oldStdin,
			buf:      newRing(ringSize),
			subs:     map[*Sub]struct{}{},
			finished: make(chan struct{}),
		}
		sub, _, _, _, _, err := s.Attach(0, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Detach(sub)

		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			s.writer(oldStdin, oldInput, oldStop)
		}()

		// First write enters stdin.Write and blocks; second write succeeds (returns nil / "sent")
		// while sitting in oldInput.
		if _, err := s.WriteFrom(context.Background(), sub, 1, []byte("inflight")); err != nil {
			t.Fatal(err)
		}
		<-oldStdin.started
		if _, err := s.WriteFrom(context.Background(), sub, 1, []byte("rm -rf /tmp/queued\r")); err != nil {
			t.Fatal(err)
		}

		if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli()) {
			t.Fatal("EnterReconnecting failed")
		}

		select {
		case rej := <-sub.InputRejected:
			if rej.Reason != "reconnecting" {
				t.Fatalf("reason = %q, want reconnecting", rej.Reason)
			}
			if string(rej.Unsent) != "rm -rf /tmp/queued\r" || rej.Bytes != len("rm -rf /tmp/queued\r") {
				t.Fatalf("unsent = %q (%d bytes), want %q", string(rej.Unsent), rej.Bytes, "rm -rf /tmp/queued\r")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("expected InputRejected for queued input discarded on EnterReconnecting")
		}

		close(oldStdin.unblock)
		<-writerDone
	})

	t.Run("stdin_write_failure_notifies_sender", func(t *testing.T) {
		stop := make(chan struct{})
		in := make(chan *inputItem, 4)
		fstdin := &failingWriteCloser{
			failErr: io.ErrClosedPipe,
			started: make(chan struct{}, 2),
			unblock: make(chan struct{}),
		}
		s := &Session{
			ID:       "stdin-fail",
			state:    StateRunning,
			connGen:  1,
			connStop: stop,
			input:    in,
			stdin:    fstdin,
			buf:      newRing(ringSize),
			subs:     map[*Sub]struct{}{},
			finished: make(chan struct{}),
		}
		sub, _, _, _, _, err := s.Attach(0, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Detach(sub)

		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			s.writer(fstdin, in, stop)
		}()

		// Both writes succeed into the queue ("sent"), then stdin.Write fails on the first.
		if _, err := s.WriteFrom(context.Background(), sub, 1, []byte("cmd-one\r")); err != nil {
			t.Fatal(err)
		}
		<-fstdin.started
		if _, err := s.WriteFrom(context.Background(), sub, 1, []byte("cmd-two\r")); err != nil {
			t.Fatal(err)
		}
		close(fstdin.unblock)
		<-writerDone

		var got []byte
		deadline := time.After(2 * time.Second)
		for len(got) < len("cmd-one\rcmd-two\r") {
			select {
			case rej := <-sub.InputRejected:
				if rej.Reason != "write_failed" {
					t.Fatalf("reason = %q, want write_failed", rej.Reason)
				}
				got = append(got, rej.Unsent...)
			case <-deadline:
				t.Fatalf("timed out waiting for InputRejected; got %q", string(got))
			}
		}
		if string(got) != "cmd-one\rcmd-two\r" {
			t.Fatalf("rejected bytes = %q, want %q", string(got), "cmd-one\rcmd-two\r")
		}
	})
}

func TestReattachRejectsExpiredDeadlineBeforeInstall(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	defer m.Shutdown()

	entered := make(chan struct{}, 1)
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli()) {
			return false
		}
		entered <- struct{}{}
		return true
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := m.Start(context.Background(), res, 1, 10, "box", dialTestSSH(t, srv), StartOptions{
		Cols: 80, Rows: 24, Persistence: "tmux", TmuxSession: "work", AttachOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sess.SetTmuxSessionID("$0")

	srv.DropConnections()
	<-entered

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	sess.SetReconnectDeadline(curNow.Add(5 * time.Minute))

	atInstall := make(chan struct{})
	proceedInstall := make(chan struct{})
	m.beforeReattachInstall = func() {
		close(atInstall)
		<-proceedInstall
	}

	done := make(chan error, 1)
	go func() {
		done <- m.Reattach(context.Background(), sess, dialTestSSH(t, srv), ReattachOptions{
			Now: func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return curNow
			},
		})
	}()

	<-atInstall
	// Advance clock past deadline AFTER dial/exec and RIGHT BEFORE install.
	clockMu.Lock()
	curNow = curNow.Add(6 * time.Minute)
	clockMu.Unlock()
	close(proceedInstall)

	if err := <-done; !errors.Is(err, ErrReconnectExpired) {
		t.Fatalf("Reattach err = %v, want ErrReconnectExpired", err)
	}
	if sess.State() != StateReconnecting {
		t.Fatalf("state = %q, want reconnecting (must not publish running)", sess.State())
	}
}

func TestHerdrAttachByIdentityCommandRefusesExitedInstance(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	binDir := filepath.Join(dir, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	spawnMarker := filepath.Join(dir, "spawned")
	// Fake herdr: `workspace list` fails (server exited), while bare attach would touch spawnMarker.
	fakeHerdr := "#!/bin/sh\n" +
		"if [ \"$1\" = workspace ] && [ \"$2\" = list ]; then exit 1; fi\n" +
		"touch " + spawnMarker + "\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "herdr"), []byte(fakeHerdr), 0o755); err != nil {
		t.Fatal(err)
	}

	// Case 1: socket file was removed when herdr exited.
	missingSock := filepath.Join(dir, "missing.sock")
	cmd := exec.Command("sh", "-c", HerdrAttachByIdentityCommand("dev", missingSock, dir))
	cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin"}
	err := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != tmuxAttachIdentityExit {
		t.Fatalf("missing socket exit = %v, want exit 11", err)
	}
	if _, statErr := os.Stat(spawnMarker); statErr == nil {
		t.Fatal("HerdrAttachByIdentityCommand spawned a new herdr session when socket was missing")
	}

	// Case 2: socket file exists on disk, but server is not responding to `herdr workspace list`.
	// Use a short prefix in TempDir (avoiding the long test name from t.TempDir)
	// so the Unix socket path stays well below Linux's 108-byte sun_path limit.
	sockDir, err := os.MkdirTemp("", "hr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	staleSock := filepath.Join(sockDir, "s.sock")
	ln, err := net.Listen("unix", staleSock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	cmd2 := exec.Command("sh", "-c", HerdrAttachByIdentityCommand("dev", staleSock, dir))
	cmd2.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin"}
	err = cmd2.Run()
	if !errors.As(err, &ee) || ee.ExitCode() != tmuxAttachIdentityExit {
		t.Fatalf("dead server exit = %v, want exit 11", err)
	}
	if _, statErr := os.Stat(spawnMarker); statErr == nil {
		t.Fatal("HerdrAttachByIdentityCommand spawned a new herdr session when server exited")
	}
}
