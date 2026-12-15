package term

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/testutil"
)

// startEnv: a manager, and a way to an SSH connection to a test server.
func startEnv(t *testing.T) (*Manager, *testutil.SSHServer, func() *ssh.Client) {
	t.Helper()
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	dial := func() *ssh.Client {
		c, err := ssh.Dial("tcp", srv.Addr.String(), &ssh.ClientConfig{User: "u", Auth: []ssh.AuthMethod{ssh.Password("p")},
			HostKeyCallback: ssh.FixedHostKey(srv.HostKey), Timeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	return m, srv, dial
}

type ended struct {
	mu   sync.Mutex
	list []string // reason of each session ended
}

func (e *ended) hook(m *Manager) {
	m.OnEnd = func(s *Session, state string, d time.Duration) {
		e.mu.Lock()
		e.list = append(e.list, s.Snapshot().Reason)
		e.mu.Unlock()
	}
}

func (e *ended) reasons() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.list...)
}

// Registered before published: what keeps it sees it, the list does not
// yet; then it is published.
func TestStartRegistersBeforePublishing(t *testing.T) {
	m, _, dial := startEnv(t)
	res, _ := m.Reserve(1)
	var seen int
	s, err := m.Start(context.Background(), res, 1, 9, "h", dial(), StartOptions{Persistence: "none", Register: func(ctx context.Context, s *Session) error {
		seen = len(m.List(1))
		return nil
	}})
	if err != nil || s == nil {
		t.Fatal(err)
	}
	defer s.Close("test")
	if seen != 0 {
		t.Errorf("published before it was registered: %d listed", seen)
	}
	if len(m.List(1)) != 1 {
		t.Errorf("not published after: %+v", m.List(1))
	}
}

// Registering fails: nothing published, no end (nothing was kept).
func TestStartRegisterFails(t *testing.T) {
	m, _, dial := startEnv(t)
	var e ended
	e.hook(m)
	res, _ := m.Reserve(1)
	_, err := m.Start(context.Background(), res, 1, 9, "h", dial(), StartOptions{Persistence: "none", Register: func(context.Context, *Session) error {
		return errors.New("no")
	}})
	if err == nil || len(m.List(1)) != 0 || len(e.reasons()) != 0 {
		t.Errorf("err %v, listed %d, ended %v", err, len(m.List(1)), e.reasons())
	}
}

// The gateway begins to stop while a Start registers: not published, ended
// as the gateway's stop (what keeps it, kept); Start and Reserve refuse after.
func TestStartStoppingAfterRegister(t *testing.T) {
	m, _, dial := startEnv(t)
	var e ended
	e.hook(m)
	res, _ := m.Reserve(1)
	_, err := m.Start(context.Background(), res, 1, 9, "h", dial(), StartOptions{Persistence: "none", Register: func(context.Context, *Session) error {
		m.BeginShutdown()
		return nil
	}})
	if !errors.Is(err, ErrClosing) || len(m.List(1)) != 0 {
		t.Fatalf("err %v, listed %d", err, len(m.List(1)))
	}
	if r := e.reasons(); len(r) != 1 || r[0] != ReasonShutdown {
		t.Errorf("ended as %v", r)
	}
	if _, err := m.Reserve(1); !errors.Is(err, ErrClosing) {
		t.Errorf("reserve after: %v", err)
	}
	if _, err := m.Start(context.Background(), &Reservation{m: m, owner: 1}, 1, 9, "h", dial(), StartOptions{Persistence: "none"}); !errors.Is(err, ErrClosing) {
		t.Errorf("start after: %v", err)
	}
}

// The request given up once registered: not published, ended as given up
// (what keeps it, gone) — not as the gateway's stop.
func TestStartGivenUpAfterRegister(t *testing.T) {
	m, _, dial := startEnv(t)
	var e ended
	e.hook(m)
	ctx, cancel := context.WithCancel(context.Background())
	res, _ := m.Reserve(1)
	_, err := m.Start(ctx, res, 1, 9, "h", dial(), StartOptions{Persistence: "none", Register: func(context.Context, *Session) error {
		cancel()
		return nil
	}})
	if err == nil || len(m.List(1)) != 0 {
		t.Fatalf("err %v, listed %d", err, len(m.List(1)))
	}
	if r := e.reasons(); len(r) != 1 || r[0] == ReasonShutdown {
		t.Errorf("ended as %v", r)
	}
}

// PreExec refuses: nothing is run on the host.
func TestStartPreExecRefuses(t *testing.T) {
	m, srv, dial := startEnv(t)
	res, _ := m.Reserve(1)
	_, err := m.Start(context.Background(), res, 1, 9, "h", dial(), StartOptions{Persistence: "tmux", TmuxSession: "s", PreExec: func(context.Context) error {
		return errors.New("changed")
	}})
	if err == nil {
		t.Fatal("started")
	}
	time.Sleep(100 * time.Millisecond)
	srv.HandleExec(nil)
	if n := len(srv.Execs); n != 0 {
		t.Errorf("ran %d commands: %v", n, srv.Execs)
	}
}

// Attaching only: tmux's exact attach, no shell instead; herdr's with no shell.
func TestAttachOnlyCommands(t *testing.T) {
	tm := TmuxAttachCommand("main")
	if !strings.Contains(tm, `attach-session -t "$cur_id"`) || strings.Contains(tm, "new-session") || strings.Contains(tm, `exec "${SHELL`) || strings.Contains(tm, "corral-fallback") {
		t.Errorf("tmux: %s", tm)
	}
	hd := HerdrAttachCommand("")
	if strings.Contains(hd, `exec "${SHELL`) || strings.Contains(hd, "corral-fallback") || !strings.Contains(hd, "exit 127") {
		t.Errorf("herdr: %s", hd)
	}
	m, srv, dial := startEnv(t)
	res, _ := m.Reserve(1)
	s, err := m.Start(context.Background(), res, 1, 9, "h", dial(), StartOptions{Persistence: "tmux", TmuxSession: "main", AttachOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close("test")
	time.Sleep(100 * time.Millisecond)
	srv.HandleExec(nil)
	if len(srv.Execs) != 1 || !strings.Contains(srv.Execs[0], "attach-session") {
		t.Errorf("ran %v", srv.Execs)
	}
}

// WaitEnds waits for every onEnd under way, of a session another goroutine
// ended too; it does not return while one is held.
func TestWaitEnds(t *testing.T) {
	m, _, dial := startEnv(t)
	hold, entered := make(chan struct{}), make(chan struct{})
	m.OnEnd = func(*Session, string, time.Duration) { close(entered); <-hold }
	res, _ := m.Reserve(1)
	s, err := m.Start(context.Background(), res, 1, 9, "h", dial(), StartOptions{Persistence: "none"})
	if err != nil {
		t.Fatal(err)
	}
	go s.Close("elsewhere")
	<-entered    // (ended by the other goroutine, its onEnd held: review523-4)
	m.Shutdown() // (its Close returns at once: the session ended already)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if m.WaitEnds(ctx) {
		t.Fatal("waited past an onEnd still held")
	}
	close(hold)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	if !m.WaitEnds(ctx2) {
		t.Fatal("did not see it end")
	}
	if !m.WaitStarts(ctx2) {
		t.Fatal("starts")
	}
}

// A session opened again keeps its unattended time.
func TestStartIdleSince(t *testing.T) {
	m, _, dial := startEnv(t)
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	res, _ := m.Reserve(1)
	s, err := m.Start(context.Background(), res, 1, 9, "h", dial(), StartOptions{Persistence: "none", IdleSince: at})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close("test")
	if got := s.Snapshot().IdleSince; !got.Equal(at) {
		t.Errorf("idle since %v, want %v", got, at)
	}
}

// The main terminal session claims 1 SessionTerminal slot in the unified sshx
// ledger for the lifetime of the remote channel and releases it once ended
// (including on setup/register failure).
func TestStartAccountsTerminalInSessionLedger(t *testing.T) {
	m, _, dial := startEnv(t)

	// 1. Normal start + close releases the ledger slot.
	c1 := dial()
	res1, _ := m.Reserve(1)
	s, err := m.Start(context.Background(), res1, 1, 9, "h", c1, StartOptions{Persistence: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if got := sshx.SessionClassInUse(c1, sshx.SessionTerminal); got != 1 {
		t.Fatalf("terminal ledger count while running = %d, want 1", got)
	}
	if got := sshx.SessionInUse(c1); got != 1 {
		t.Fatalf("total ledger count while running = %d, want 1", got)
	}
	s.Close("test")
	for deadline := time.Now().Add(3 * time.Second); sshx.SessionInUse(c1) != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("terminal ledger slot not released after Close: %d", sshx.SessionInUse(c1))
		}
	}

	// 2. Register failure also releases the ledger slot once the channel closes.
	c2 := dial()
	res2, _ := m.Reserve(1)
	if _, err := m.Start(context.Background(), res2, 1, 9, "h", c2, StartOptions{
		Persistence: "none",
		Register:    func(context.Context, *Session) error { return errors.New("boom") },
	}); err == nil {
		t.Fatal("expected register error")
	}
	for deadline := time.Now().Add(3 * time.Second); sshx.SessionInUse(c2) != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("terminal ledger slot leaked after Register failure: %d", sshx.SessionInUse(c2))
		}
	}
}

// muxProbe strips per-session markers cleanly even when split across 1-byte
// reads and surrounded by MOTD / notice output.
func TestMuxProbeStripsSplitMarkers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker string
		wantFB bool
	}{
		{name: "fallback", marker: "\x1b]777;corral-fallback;deadbeef01234567\x07", wantFB: true},
		{name: "mux_ok", marker: "\x1b]777;corral-mux-ok;deadbeef01234567\x07", wantFB: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			p := newMuxProbe("deadbeef01234567", now)
			input := "MOTD line\r\n" + tc.marker + "[corral] body\r\n"
			var got []byte
			var sawFB bool
			for i := 0; i < len(input); i++ {
				out, fb := p.filter([]byte{input[i]}, now.Add(time.Second))
				got = append(got, out...)
				if fb {
					sawFB = true
				}
			}
			if string(got) != "MOTD line\r\n[corral] body\r\n" {
				t.Fatalf("filtered = %q, want %q", string(got), "MOTD line\r\n[corral] body\r\n")
			}
			if sawFB != tc.wantFB {
				t.Fatalf("filter fellBack = %v, want %v", sawFB, tc.wantFB)
			}
			select {
			case fb := <-p.ch:
				if fb != tc.wantFB {
					t.Fatalf("ch fellBack = %v, want %v", fb, tc.wantFB)
				}
			default:
				t.Fatal("marker was not signaled")
			}
		})
	}
}

// muxProbe stops scanning and flushes any held trailing partial ESC bytes once
// either its byte budget or late time window expires.
func TestMuxProbeBoundsByBytesAndTime(t *testing.T) {
	t.Run("byte_limit", func(t *testing.T) {
		now := time.Now()
		p := newMuxProbe("deadbeef01234567", now)
		p.maxBytes = 16
		out1, fb1 := p.filter([]byte("hello\x1b]777;"), now)
		if fb1 || string(out1) != "hello" {
			t.Fatalf("chunk1 = (%q, %v), want (\"hello\", false)", string(out1), fb1)
		}
		out2, fb2 := p.filter([]byte("more output past cap"), now)
		if fb2 || !p.done || string(out2) != "\x1b]777;more output past cap" {
			t.Fatalf("chunk2 = (%q, %v, done=%v), want flushed buffer & done=true", string(out2), fb2, p.done)
		}
	})

	t.Run("time_limit", func(t *testing.T) {
		now := time.Now()
		p := newMuxProbe("deadbeef01234567", now)
		out1, fb1 := p.filter([]byte("banner\x1b]777;"), now.Add(time.Second))
		if fb1 || p.done || string(out1) != "banner" {
			t.Fatalf("at +1s = (%q, %v, done=%v), want active probe past 400ms", string(out1), fb1, p.done)
		}
		out2, fb2 := p.filter([]byte("tail"), now.Add(fallbackLateWindow+time.Second))
		if fb2 || !p.done || string(out2) != "\x1b]777;tail" {
			t.Fatalf("past deadline = (%q, %v, done=%v), want flushed buffer & done=true", string(out2), fb2, p.done)
		}
	})
}

// Item 001: Corral enables tmux mouse support strictly per-session (never -g)
// so wheel and touch scrolling enter tmux copy-mode instead of sending Up/Down
// arrow keys to the shell prompt.
func TestTmuxStartCommandsEnableSessionMouse(t *testing.T) {
	if cmd := TmuxAttachCommand("work"); strings.Contains(cmd, "mouse") {
		t.Fatalf("attaching to an existing session must not change its mouse option: %s", cmd)
	}
	cases := []struct {
		name string
		cmd  string
		want string
	}{
		{"attach_or_create", TmuxCommand("work"), `new-session -A -s "$1" \; set-option -q mouse on`},
		{"new_only", TmuxNewCommand("work"), `new-session -s "$1" \; set-option -q mouse on`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.cmd, tc.want) {
				t.Fatalf("command missing per-session mouse option:\ngot:  %s\nwant: %s", tc.cmd, tc.want)
			}
			if strings.Contains(tc.cmd, "set-option -g") || strings.Contains(tc.cmd, "set-option -gq") {
				t.Fatalf("command must not modify global tmux config: %s", tc.cmd)
			}
		})
	}
}

type noopRecorder struct{}

func (noopRecorder) Output([]byte)   {}
func (noopRecorder) Resize(int, int) {}
func (noopRecorder) Close()          {}
func (noopRecorder) Active() bool    { return true }

// NewRecorder may spawn a goroutine that calls s.Info() immediately (as
// internal/record.New's open hook does) while Start is still assigning s.rec.
func TestStartNewRecorderConcurrentInfo(t *testing.T) {
	m, _, dial := startEnv(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	m.NewRecorder = func(s *Session) Recorder {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				_ = s.Info()
				select {
				case <-stop:
					return
				default:
				}
			}
		}()
		// Yield so the spawned goroutine races with Start's write to s.rec.
		time.Sleep(5 * time.Millisecond)
		return noopRecorder{}
	}
	res, err := m.Reserve(1)
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	s, err := m.Start(context.Background(), res, 1, 9, "h", dial(), StartOptions{Persistence: "none"})
	close(stop)
	wg.Wait()
	if err != nil || s == nil {
		t.Fatalf("Start: %v", err)
	}
	defer s.Close("test")
	if !s.Info().Recording {
		t.Fatal("expected Recording=true")
	}
}

func TestStartPreservesRequestedSessionIDAndRejectsConflict(t *testing.T) {
	m, _, dial := startEnv(t)
	wantID := newID()

	res1, err := m.Reserve(1)
	if err != nil {
		t.Fatalf("Reserve 1: %v", err)
	}
	s1, err := m.Start(context.Background(), res1, 1, 9, "h", dial(), StartOptions{
		SessionID:   wantID,
		Persistence: "none",
	})
	if err != nil {
		t.Fatalf("Start 1: %v", err)
	}
	defer s1.Close("test")
	if s1.ID != wantID {
		t.Fatalf("Start 1 ID = %q, want %q", s1.ID, wantID)
	}

	// Conflicting SessionID must NOT reuse or overwrite the existing session.
	res2, err := m.Reserve(1)
	if err != nil {
		t.Fatalf("Reserve 2: %v", err)
	}
	s2, err := m.Start(context.Background(), res2, 1, 9, "h", dial(), StartOptions{
		SessionID:   wantID,
		Persistence: "none",
	})
	if err != nil {
		t.Fatalf("Start 2: %v", err)
	}
	defer s2.Close("test")
	if s2.ID == wantID || !isValidSessionID(s2.ID) {
		t.Fatalf("Start 2 conflict ID = %q, want fresh 32-hex ID != %q", s2.ID, wantID)
	}
	if got, err := m.Get(1, wantID); err != nil || got != s1 {
		t.Fatalf("existing session %q disturbed: got=%v err=%v", wantID, got, err)
	}

	// Malformed/non-random SessionID must be rejected in favor of a fresh random ID.
	res3, err := m.Reserve(1)
	if err != nil {
		t.Fatalf("Reserve 3: %v", err)
	}
	s3, err := m.Start(context.Background(), res3, 1, 9, "h", dial(), StartOptions{
		SessionID:   "predictable-id",
		Persistence: "none",
	})
	if err != nil {
		t.Fatalf("Start 3: %v", err)
	}
	defer s3.Close("test")
	if s3.ID == "predictable-id" || !isValidSessionID(s3.ID) {
		t.Fatalf("Start 3 invalid ID = %q, want fresh 32-hex ID", s3.ID)
	}
}
