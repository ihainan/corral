package term

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/sshx"
)

var (
	ErrNotFound = errors.New("session not found")
	ErrTooMany  = errors.New("too many open sessions")
	// ErrClosing: the gateway is stopping; no session is started any more.
	ErrClosing = errors.New("the gateway is stopping")
	// ErrRemoteSessionGone: Reattach verified that the bound remote tmux/herdr
	// session no longer exists (e.g. identity mismatch or missing multiplexer).
	ErrRemoteSessionGone = errors.New("remote session no longer exists")
	// ErrReconnectExpired: the session's reconnect deadline elapsed before
	// Reattach could install the new transport.
	ErrReconnectExpired = errors.New("reconnect window exceeded")
)

// AttachExitError indicates that a remote attach command exited immediately
// during Reattach verification before the session could be marked running.
type AttachExitError struct {
	Status int
}

func (e *AttachExitError) Error() string {
	return fmt.Sprintf("remote attach exited immediately with status %d", e.Status)
}

// ReattachOptions customizes Manager.Reattach.
type ReattachOptions struct {
	// PreExec, when set, is called right before starting the remote attach
	// command (after PTY setup); an error aborts reattach without running it.
	PreExec func(ctx context.Context) error
	// BeforeInstall, when set, is called right before acquiring Session.sizeMu
	// and Session.mu to install the new client and publish StateRunning. The
	// caller may acquire its own lock (ordered before Session.sizeMu) and
	// re-verify login/config state; release (if non-nil) is invoked immediately
	// after Session.mu is released.
	BeforeInstall func(ctx context.Context) (release func(), err error)
	// HerdrSocketPath and HerdrSessionDir carry the probed herdr instance
	// identity for identity-bound attach (falling back to s.CurrentHerdrIdentity
	// when empty).
	HerdrSocketPath string
	HerdrSessionDir string
	// Now overrides time.Now for deadline checks (tests).
	Now func() time.Time
}

// reattachVerifyWait is how long Reattach waits after starting the remote
// attach command to confirm it does not exit immediately before publishing
// StateRunning. Variable so tests may adjust it.
var reattachVerifyWait = 200 * time.Millisecond

const tmuxAttachIdentityExit = 11

const (
	setupTimeout = 20 * time.Second // PTY + shell request after the SSH handshake
	// fallbackWait bounds how long Start holds back HTTP 201 waiting for a fast
	// PTY mux/fallback marker. On timeout, output is already streaming to the
	// user and muxProbe stays active up to fallbackLateWindow / fallbackLateMaxBytes.
	fallbackWait = 400 * time.Millisecond
	// fallbackLateWindow and fallbackLateMaxBytes cap late fallback detection
	// for hosts whose login files (.bashrc, NFS home, conda/nvm init) delay the
	// wrapper past fallbackWait: 30s and 64 KiB easily cover slow profiles and
	// verbose MOTDs while ensuring marker scanning does not run forever.
	fallbackLateWindow   = 30 * time.Second
	fallbackLateMaxBytes = 64 << 10
	exitedLinger         = 5 * time.Minute // ended sessions stay listed so a returning tab sees why
	keptEndedMax         = 10              // ended sessions kept per user
)

type Manager struct {
	mu              sync.Mutex
	sessions        map[string]*Session
	reservedIDs     map[string]struct{} // session IDs currently being set up in Start
	pending         map[int64]int       // reserved slots per user (dialing, not yet registered)
	detachTimeout   time.Duration
	reconnectWindow time.Duration
	maxPerUser      int
	OnEnd           func(s *Session, state string, duration time.Duration)
	// OnBeforeClose, when set, runs right before closing the SSH client when a
	// session ends in StateExited (remote process exited while transport is live).
	OnBeforeClose func(s *Session, state string, client *ssh.Client)
	// OnLost, when set, is called when a session's SSH transport drops
	// unexpectedly (not a remote exit, not Close/pendingCloseReason, not gateway
	// shutdown). Return true if the caller transitioned the session via
	// s.EnterReconnecting and took over reconnection; return false to end in StateLost.
	OnLost func(s *Session, oldClient *ssh.Client) bool
	// OnReconnectExpired, when set, is called when the reaper ends a
	// StateReconnecting session whose reconnect window has elapsed.
	OnReconnectExpired func(s *Session, disconnectedAt time.Time, attempts int)
	OnAlert            func(s *Session, a Alert) // bells and notification escapes in output, called from one worker
	// NewRecorder, when set, is asked for a recorder for each new session
	// before its output starts; nil means that session is not recorded.
	NewRecorder func(s *Session) Recorder
	alerts      chan *Session // sessions with an alert waiting
	spillMu     sync.Mutex
	spilled     []*Session // sessions whose alert did not fit in alerts; each at most once
	stop        chan struct{}

	// closing: BeginShutdown was called (stored under mu, readable lock-free):
	// nothing is reserved, started, reattached, or published after it. ops
	// counts Starts and Reattaches under way; ends counts onEnd calls under way.
	closing atomic.Bool
	ops     sync.WaitGroup
	ends    sync.WaitGroup

	// Optional test hooks (nil in production).
	beforeReattachInstall func()
}

// alertQueue bounds sessions waiting for the alert worker; alertRetry is how
// often the worker picks up those that did not fit.
var (
	alertQueue = 256
	alertRetry = time.Second
)

func NewManager(detachTimeout time.Duration, maxPerUser int) *Manager {
	m := &Manager{sessions: map[string]*Session{}, reservedIDs: map[string]struct{}{}, pending: map[int64]int{}, detachTimeout: detachTimeout,
		maxPerUser: maxPerUser, alerts: make(chan *Session, alertQueue), stop: make(chan struct{})}
	go m.reap()
	go m.alertWorker(alertRetry)
	return m
}

// SetDetachTimeout updates how long detached sessions are kept before reaping.
func (m *Manager) SetDetachTimeout(d time.Duration) {
	if d <= 0 {
		return
	}
	m.mu.Lock()
	m.detachTimeout = d
	m.mu.Unlock()
}

// SetReconnectWindow sets the fallback maximum duration a StateReconnecting
// session may remain before the reaper terminates it with window_exceeded.
func (m *Manager) SetReconnectWindow(d time.Duration) {
	m.mu.Lock()
	m.reconnectWindow = d
	m.mu.Unlock()
}

// SetMaxPerUser updates the concurrent session limit per user for new sessions.
func (m *Manager) SetMaxPerUser(n int) {
	if n < 1 {
		return
	}
	m.mu.Lock()
	m.maxPerUser = n
	m.mu.Unlock()
}

// DetachTimeout returns the current detach timeout.
func (m *Manager) DetachTimeout() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.detachTimeout
}

// MaxPerUser returns the current per-user concurrent session cap.
func (m *Manager) MaxPerUser() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.maxPerUser
}

// alertWorker delivers terminal alerts one at a time.
func (m *Manager) alertWorker(retry time.Duration) {
	t := time.NewTicker(retry)
	defer t.Stop()
	deliver := func(s *Session) {
		if a := s.takeAlert(); a != nil && s.onAlert != nil {
			s.onAlert(s, *a)
		}
	}
	for {
		select {
		case <-m.stop:
			return
		case s := <-m.alerts:
			deliver(s)
		case <-t.C:
			m.spillMu.Lock()
			spilled := m.spilled
			m.spilled = nil
			m.spillMu.Unlock()
			for _, s := range spilled {
				deliver(s)
			}
		}
	}
}

func (m *Manager) spill(s *Session) {
	m.spillMu.Lock()
	m.spilled = append(m.spilled, s)
	m.spillMu.Unlock()
}

// BeginShutdown stops new sessions: Reserve and Start refuse (ErrClosing)
// from now on, and a Start under way does not publish its session (it ends
// it as the gateway's stop: ReasonShutdown).
func (m *Manager) BeginShutdown() {
	m.mu.Lock()
	m.closing.Store(true)
	m.mu.Unlock()
}

// Closing is true once BeginShutdown was called. Safe to call under any lock.
func (m *Manager) Closing() bool {
	return m.closing.Load()
}

// WaitStarts waits for the Starts under way to publish or end their
// sessions (after BeginShutdown, no more begin); false if ctx ended first.
func (m *Manager) WaitStarts(ctx context.Context) bool { return waitCtx(ctx, &m.ops) }

// WaitEnds waits for the onEnd calls under way, of every session that has
// ended (by Shutdown or before it); false if ctx ended first. After Shutdown
// and WaitStarts, none begins any more.
func (m *Manager) WaitEnds(ctx context.Context) bool { return waitCtx(ctx, &m.ends) }

func waitCtx(ctx context.Context, wg *sync.WaitGroup) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *Manager) Shutdown() {
	m.BeginShutdown()
	select {
	case <-m.stop:
	default:
		close(m.stop)
	}
	m.mu.Lock()
	all := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		all = append(all, s)
	}
	m.mu.Unlock()
	for _, s := range all {
		s.Close(ReasonShutdown)
	}
}

// Recorder keeps a session's output (see package record). Its methods must
// not block: they are called while the session's lock is held.
type Recorder interface {
	Output(p []byte)
	Resize(cols, rows int)
	Close()
	Active() bool // still keeping output (not stopped at its size limit)
}

// StartOptions describes what to run once the SSH connection is up.
type StartOptions struct {
	// SessionID, when non-empty, requests preserving a previously generated
	// random session ID (e.g. when restoring an open_tabs record after a
	// gateway restart). Ignored if malformed or already in use/reserved.
	SessionID       string
	Cols, Rows      int
	Persistence     string // "none", "tmux" or "herdr"
	TmuxSession     string // validated by the caller: 1..256 UTF-8 bytes, no control chars
	TmuxSessionID   string // optional immutable tmux #{session_id} (e.g. "$0")
	TmuxServerPID   string // optional verified tmux server #{pid} for AttachByIdentity
	TmuxSocketPath  string // optional verified tmux runtime #{socket_path} for AttachByIdentity
	TmuxSocket      string // optional host tmux socket (-L name or -S /abs/path; "" = default)
	HerdrSession    string // validated by the caller; "" attaches herdr's default session
	HerdrSocketPath string // optional verified herdr socket path for AttachByIdentity
	HerdrSessionDir string // optional verified herdr session directory for AttachByIdentity
	DisplayName     string // optional Corral display name (e.g. saved herdr alias)
	// AttachByIdentity, combined with AttachOnly, uses the identity-verified
	// attach command (TmuxAttachByIDCommand / HerdrAttachByIdentityCommand) so
	// attaching an observed session fails cleanly if the original remote
	// instance vanished instead of spawning a new session.
	AttachByIdentity bool
	// TmuxNew starts TmuxSession as a new session: it fails if one of that
	// name exists, instead of attaching it.
	TmuxNew bool
	// NoMux records that this plain shell was opened because tmux/herdr is not
	// installed on the host.
	NoMux bool
	// Ephemeral marks non-saved-host terminal sessions excluded from agent discovery (retained for struct/API compatibility).
	Ephemeral bool
	// HostConfig fingerprints the host settings the connection was made with,
	// so a session is only reused while the host still describes it.
	HostConfig string
	// AttachOnly attaches a tmux or herdr session that is there and starts
	// none: tmux's attach-session (exact name) fails where the session is
	// not, and neither falls back to a shell where the program is missing.
	// (herdr has no way to attach only: its attach starts a session that is
	// not running; the caller looks first.)
	AttachOnly bool
	// PreExec, when set, is called once the terminal is set up and right
	// before the remote command is sent; an error gives up, nothing run.
	PreExec func(ctx context.Context) error
	// Register, when set, is called once the remote command runs and before
	// the session is published (none of its ends can come before it): what
	// keeps it (the web package's open_tabs). An error gives up: the
	// connection is closed, the session never published.
	Register func(ctx context.Context, s *Session) error
	// AutoFallback, when set (auto_new), falls back to the next available
	// multiplexer (FallbackTmuxSession when starting herdr) and finally to a
	// plain login shell if the remote mux command fails to create or start.
	AutoFallback           bool
	FallbackTmuxSession    string
	FallbackTmuxSocket     string
	FallbackTmuxHostConfig string
	// OnFallback, when set, is called asynchronously if a tmux/herdr session
	// emits its plain-shell fallback marker after Start's initial fallbackWait
	// (so callers can drop any open_tabs entry and notify connected viewers).
	OnFallback func(s *Session)
	// OnFallbackTmux, when set, is called asynchronously if an auto_new herdr
	// session falls back to tmux after Start's initial fallbackWait.
	OnFallbackTmux func(s *Session)
	// IdleSince, when not zero, is since when nobody has looked at the
	// session (a session opened again keeps its unattended time).
	IdleSince time.Time
}

// Reservation holds one of a user's session slots while a connection is being
// set up, so concurrent requests cannot exceed the limit.
type Reservation struct {
	m     *Manager
	owner int64
	once  sync.Once
}

func (r *Reservation) Release() {
	r.once.Do(func() {
		r.m.mu.Lock()
		r.m.pending[r.owner]--
		if r.m.pending[r.owner] <= 0 {
			delete(r.m.pending, r.owner)
		}
		r.m.mu.Unlock()
	})
}

// Reserve claims a slot before dialing; call Release on every exit path
// (Start releases it itself once the session is registered or has failed).
func (m *Manager) Reserve(owner int64) (*Reservation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing.Load() {
		return nil, ErrClosing
	}
	if m.countRunning(owner)+m.pending[owner] >= m.maxPerUser {
		return nil, ErrTooMany
	}
	m.pending[owner]++
	return &Reservation{m: m, owner: owner}, nil
}

func (m *Manager) countRunning(owner int64) int {
	n := 0
	for _, s := range m.sessions {
		if s.OwnerID == owner && IsActiveState(s.State()) {
			n++
		}
	}
	return n
}

// Start takes ownership of an established SSH client and runs the shell. The
// client is closed on every failure path.
// Cancelling ctx (access revoked, request gone) aborts setup before anything
// runs on the host.
func (m *Manager) Start(ctx context.Context, res *Reservation, owner, hostID int64, hostName string, client *ssh.Client, opt StartOptions) (*Session, error) {
	defer res.Release()
	// (Admitted, and counted, in one: a stop begun after this waits for it.)
	m.mu.Lock()
	if m.closing.Load() {
		m.mu.Unlock()
		client.Close()
		return nil, ErrClosing
	}
	if m.reservedIDs == nil {
		m.reservedIDs = map[string]struct{}{}
	}
	sessionID := ""
	if isValidSessionID(opt.SessionID) {
		if _, exists := m.sessions[opt.SessionID]; !exists {
			if _, taken := m.reservedIDs[opt.SessionID]; !taken {
				sessionID = opt.SessionID
			}
		}
	}
	if sessionID == "" {
		for {
			cand := newID()
			if _, exists := m.sessions[cand]; !exists {
				if _, taken := m.reservedIDs[cand]; !taken {
					sessionID = cand
					break
				}
			}
		}
	}
	m.reservedIDs[sessionID] = struct{}{}
	m.ops.Add(1)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.reservedIDs, sessionID)
		m.mu.Unlock()
		m.ops.Done()
	}()
	cols, rows := clamp(opt.Cols, 20, 1000, 80), clamp(opt.Rows, 5, 500, 24)

	releaseTerm, err := sshx.AcquireSession(ctx, client, sshx.SessionTerminal, true, 0)
	if err != nil {
		client.Close()
		return nil, err
	}

	type setup struct {
		sess     *ssh.Session
		s        *Session
		pumps    *sync.WaitGroup
		stdin    io.WriteCloser
		input    chan *inputItem
		connStop chan struct{}
		err      error
	}
	done := make(chan setup, 1)
	go func() {
		sess, err := client.NewSession()
		if err != nil {
			releaseTerm()
			done <- setup{err: err}
			return
		}
		fail := func(err error) {
			sess.Close()
			// Start closes client on every failure path; release the ledger
			// slot once the SSH transport has actually ended.
			go func() {
				_ = client.Wait()
				releaseTerm()
			}()
			done <- setup{err: err}
		}
		modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 115200, ssh.TTY_OP_OSPEED: 115200}
		_ = sess.Setenv("COLORTERM", "truecolor") // servers often refuse custom env; that is fine
		if err := sess.RequestPty("xterm-256color", rows, cols, modes); err != nil {
			fail(fmt.Errorf("cannot allocate terminal: %w", err))
			return
		}
		stdin, err := sess.StdinPipe()
		if err != nil {
			fail(err)
			return
		}
		stdout, err := sess.StdoutPipe()
		if err != nil {
			fail(err)
			return
		}
		stderr, err := sess.StderrPipe()
		if err != nil {
			fail(err)
			return
		}
		if ctx.Err() != nil {
			fail(ctx.Err())
			return
		}
		if opt.PreExec != nil {
			if err := opt.PreExec(ctx); err != nil {
				fail(err)
				return
			}
		}
		var fallbackNonce string
		if !opt.AttachOnly && (opt.Persistence == "tmux" || opt.Persistence == "herdr") {
			fallbackNonce = newFallbackNonce()
		}
		switch opt.Persistence {
		case "tmux":
			if opt.AttachOnly && opt.AttachByIdentity && opt.TmuxSessionID != "" {
				err = sess.Start(TmuxAttachByIDCommand(opt.TmuxSessionID, opt.TmuxServerPID, opt.TmuxSocketPath, opt.TmuxSocket))
			} else if opt.AttachOnly {
				err = sess.Start(tmuxAttachStartCommand(opt.TmuxSession, opt.TmuxSessionID, opt.TmuxSocket))
			} else if opt.TmuxNew && opt.AutoFallback {
				err = sess.Start(tmuxAutoNewStartCommand(opt.TmuxSession, fallbackNonce, opt.TmuxSocket))
			} else if opt.TmuxNew {
				err = sess.Start(tmuxNewStartCommand(opt.TmuxSession, fallbackNonce, opt.TmuxSocket))
			} else {
				err = sess.Start(tmuxStartCommand(opt.TmuxSession, opt.TmuxSessionID, fallbackNonce, opt.TmuxSocket))
			}
		case "herdr":
			if opt.AttachOnly && opt.AttachByIdentity && opt.HerdrSocketPath != "" {
				err = sess.Start(HerdrAttachByIdentityCommand(opt.HerdrSession, opt.HerdrSocketPath, opt.HerdrSessionDir))
			} else if opt.AttachOnly {
				err = sess.Start(HerdrAttachCommand(opt.HerdrSession))
			} else if opt.AutoFallback {
				err = sess.Start(herdrAutoStartCommand(opt.HerdrSession, opt.FallbackTmuxSession, fallbackNonce, opt.FallbackTmuxSocket))
			} else {
				err = sess.Start(herdrStartCommand(opt.HerdrSession, fallbackNonce))
			}
		default:
			err = sess.Shell()
		}
		if err != nil {
			fail(fmt.Errorf("cannot start shell: %w", err))
			return
		}
		connStop := make(chan struct{})
		input := make(chan *inputItem, inputQueue)
		pumps := &sync.WaitGroup{}
		s := &Session{
			ID: sessionID, BufEpoch: newID()[:16], OwnerID: owner, HostID: hostID, HostName: hostName, Created: time.Now(), HostConfig: opt.HostConfig,
			Persistence: opt.Persistence, TmuxSession: opt.TmuxSession, TmuxSessionID: opt.TmuxSessionID, TmuxServerPID: opt.TmuxServerPID, TmuxSocketPath: opt.TmuxSocketPath, TmuxSocket: opt.TmuxSocket, HerdrSession: opt.HerdrSession, HerdrSocketPath: opt.HerdrSocketPath, HerdrSessionDir: opt.HerdrSessionDir, DisplayName: opt.DisplayName, NoMux: opt.NoMux, Ephemeral: opt.Ephemeral,
			client: client, ssh: sess, stdin: stdin, input: input,
			buf: newRing(ringSize), subs: map[*Sub]struct{}{}, state: StateRunning, connGen: 1, connStop: connStop,
			cols: cols, rows: rows, ptySize: [2]int{cols, rows}, winch: sess.WindowChange, idleSince: time.Now(), finished: make(chan struct{}), uploads: make(chan struct{}, 2),
			onAlert: m.OnAlert, alertq: m.alerts, spill: m.spill, ends: &m.ends,
			mux: newMuxProbe(fallbackNonce, time.Now()), onFallback: opt.OnFallback, onFallbackTmux: opt.OnFallbackTmux,
			fallbackTmuxSession: opt.FallbackTmuxSession, fallbackTmuxSocket: opt.FallbackTmuxSocket, fallbackTmuxHostConfig: opt.FallbackTmuxHostConfig,
		}
		if !opt.IdleSince.IsZero() {
			s.idleSince = opt.IdleSince
		}
		s.lastActivity.Store(s.Created.Unix())
		if m.NewRecorder != nil {
			rec := m.NewRecorder(s)
			s.mu.Lock()
			s.rec = rec
			s.mu.Unlock()
		}
		pumps.Add(2)
		go s.pumpStream(stdout, pumps, 1, true)
		go s.pumpStream(stderr, pumps, 1, false)
		done <- setup{sess: sess, s: s, pumps: pumps, stdin: stdin, input: input, connStop: connStop}
	}()

	// abandon drops a session set up after we gave up on it, recording included.
	abandon := func(st setup) {
		var rec Recorder
		if st.s != nil {
			st.s.mu.Lock()
			st.s.finishMuxProbeLocked()
			rec = st.s.rec
			st.s.mu.Unlock()
		}
		if st.sess != nil {
			go func() {
				_ = st.sess.Wait()
				releaseTerm()
			}()
		}
		if rec != nil {
			rec.Close()
		}
	}
	var st setup
	select {
	case st = <-done:
	case <-ctx.Done():
		client.Close() // unblocks the setup goroutine
		abandon(<-done)
		return nil, ctx.Err()
	case <-time.After(setupTimeout):
		client.Close()
		abandon(<-done)
		return nil, errors.New("the host did not start a terminal in time")
	}
	if st.err != nil {
		client.Close()
		return nil, st.err
	}
	s := st.s
	earlyFallback := false
	tmuxMismatch := false
	if s.mux != nil {
		wait := fallbackWait
		if opt.Persistence == "tmux" && opt.TmuxSessionID != "" && wait < 2*time.Second {
			wait = 2 * time.Second
		}
		select {
		case <-s.mux.ch:
		case <-time.After(wait):
		case <-ctx.Done():
		}
		s.mu.Lock()
		if s.mux.mismatch {
			tmuxMismatch = true
		} else if s.Persistence == "none" && s.NoMux {
			earlyFallback = true
		} else if !s.mux.done {
			// Timeout only releases Start so output streams to the user; keep
			// muxProbe alive until fallbackLateWindow / fallbackLateMaxBytes.
			if rem := time.Until(s.mux.deadline); rem <= 0 {
				s.finishMuxProbeLocked()
			} else {
				s.mux.timer = time.AfterFunc(rem, s.expireMuxProbe)
			}
		}
		s.mu.Unlock()
	}
	if tmuxMismatch {
		client.Close()
		abandon(st)
		return nil, ErrTmuxSessionMismatch
	}
	if m.OnBeforeClose != nil {
		s.onBeforeClose = m.OnBeforeClose
	}
	s.onEnd = func(s *Session) {
		m.trimEnded(s.OwnerID)
		if m.OnEnd != nil {
			m.OnEnd(s, s.State(), time.Since(s.Created))
		}
	}
	// Registered before it is published: its exit is not watched yet, so
	// none of its ends comes before what keeps it. Failing, nothing was kept.
	if opt.Register != nil {
		if err := opt.Register(ctx, s); err != nil {
			client.Close()
			abandon(st)
			return nil, err
		}
	}
	// Published, or (the gateway stopping, or the request given up since it
	// was registered) ended: as the gateway's stop, what keeps it kept; else
	// as given up, what keeps it gone. Not ended under mu: its onEnd takes it.
	// (Decided once, under mu: published, a stop or a cancel after is the
	// stop's to end. review523-1)
	m.mu.Lock()
	closing, gaveUp := m.closing.Load(), ctx.Err()
	if !closing && gaveUp == nil {
		m.sessions[s.ID] = s
	}
	m.mu.Unlock()
	switch {
	case closing:
		s.end(StateClosed, 0, ReasonShutdown)
		go func() {
			_ = st.sess.Wait()
			releaseTerm()
		}()
		return nil, ErrClosing
	case gaveUp != nil:
		s.end(StateClosed, 0, "given up")
		go func() {
			_ = st.sess.Wait()
			releaseTerm()
		}()
		return nil, gaveUp
	}
	var lateFallback func(*Session)
	s.mu.Lock()
	s.published = true
	if s.mux != nil && !earlyFallback && s.Persistence == "none" && s.NoMux && s.onFallback != nil {
		lateFallback = s.onFallback
	}
	s.mu.Unlock()
	if lateFallback != nil {
		go lateFallback(s)
	}

	waitDone := make(chan error, 1)
	go func() {
		err := st.sess.Wait()
		releaseTerm()
		waitDone <- err
	}()
	go s.writer(st.stdin, st.input, st.connStop)
	m.watchTransport(s, 1, client, waitDone, st.pumps)
	return s, nil
}

// watchTransport monitors a session's active SSH session and client for generation
// gen. Remaining output is drained first, and an explicit exit status wins over
// "connection lost".
func (m *Manager) watchTransport(s *Session, gen uint64, client *ssh.Client, waitDone <-chan error, pumps *sync.WaitGroup) {
	exited := make(chan struct{})
	go func() {
		err := <-waitDone
		var exit *ssh.ExitError
		switch {
		case err == nil:
			waitPumps(pumps, 3*time.Second)
			s.endForGen(gen, StateExited, 0, "", "")
		case errors.As(err, &exit):
			waitPumps(pumps, 3*time.Second)
			s.endForGen(gen, StateExited, exit.ExitStatus(), "", "")
		default:
			waitPumps(pumps, 3*time.Second)
			m.handleLost(s, gen, client)
		}
		close(exited)
	}()
	go func() {
		_ = client.Wait()
		waitPumps(pumps, 3*time.Second)
		select {
		case <-exited:
		case <-time.After(500 * time.Millisecond):
		}
		m.handleLost(s, gen, client)
	}()
}

func (m *Manager) handleLost(s *Session, gen uint64, oldClient *ssh.Client) {
	if !s.beginLost(gen) {
		return
	}
	if m.OnLost != nil && !m.Closing() {
		if m.OnLost(s, oldClient) {
			return
		}
	}
	s.endForGen(gen, StateLost, -1, "connection lost", "")
}

// isPositiveDigits reports whether s consists of ASCII digits representing a positive integer.
func isPositiveDigits(s string) bool {
	if len(s) == 0 {
		return false
	}
	nonZero := false
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
		if s[i] != '0' {
			nonZero = true
		}
	}
	return nonZero
}

// Reattach attaches a new SSH client to an existing StateReconnecting tmux or
// herdr session in place, preserving its session ID, output ring, and viewers.
// On every failure path client is closed.
func (m *Manager) Reattach(ctx context.Context, s *Session, client *ssh.Client, opts ...ReattachOptions) error {
	if client == nil {
		return sshx.ErrNilClient
	}
	var opt ReattachOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	m.mu.Lock()
	if m.closing.Load() {
		m.mu.Unlock()
		client.Close()
		return ErrClosing
	}
	m.ops.Add(1)
	m.mu.Unlock()
	defer m.ops.Done()

	nowFn := opt.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	s.mu.Lock()
	state, deadline := s.state, s.reconnectDeadline
	s.mu.Unlock()
	if state != StateReconnecting {
		client.Close()
		return ErrClosed
	}
	if !deadline.IsZero() && !nowFn().Before(deadline) {
		client.Close()
		return ErrReconnectExpired
	}
	persistence, muxName := s.MuxSnapshot()
	if persistence != "tmux" && persistence != "herdr" {
		client.Close()
		return errors.New("session is not recoverable")
	}
	boundID := sanitizeTmuxSessionID(s.CurrentTmuxSessionID())
	boundPID, boundSock := s.CurrentTmuxServerIdentity()
	if !isPositiveDigits(boundPID) {
		boundPID = ""
	}
	tmuxSocket := s.CurrentTmuxSocket()
	herdrSock, herdrDir := opt.HerdrSocketPath, opt.HerdrSessionDir
	if herdrSock == "" && herdrDir == "" {
		herdrSock, herdrDir = s.CurrentHerdrIdentity()
	}
	if persistence == "tmux" && boundID == "" {
		client.Close()
		return ErrRemoteSessionGone
	}
	if persistence == "herdr" && herdrSock == "" {
		client.Close()
		return ErrRemoteSessionGone
	}
	cols, rows := s.Size()
	cols, rows = clamp(cols, 20, 1000, 80), clamp(rows, 5, 500, 24)

	releaseTerm, err := sshx.AcquireSession(ctx, client, sshx.SessionTerminal, true, 0)
	if err != nil {
		client.Close()
		return err
	}

	type setup struct {
		sess   *ssh.Session
		stdin  io.WriteCloser
		stdout io.Reader
		stderr io.Reader
		err    error
	}
	done := make(chan setup, 1)
	go func() {
		sess, err := client.NewSession()
		if err != nil {
			releaseTerm()
			done <- setup{err: err}
			return
		}
		fail := func(err error) {
			sess.Close()
			go func() {
				_ = client.Wait()
				releaseTerm()
			}()
			done <- setup{err: err}
		}
		modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 115200, ssh.TTY_OP_OSPEED: 115200}
		_ = sess.Setenv("COLORTERM", "truecolor")
		if err := sess.RequestPty("xterm-256color", rows, cols, modes); err != nil {
			fail(fmt.Errorf("cannot allocate terminal: %w", err))
			return
		}
		stdin, err := sess.StdinPipe()
		if err != nil {
			fail(err)
			return
		}
		stdout, err := sess.StdoutPipe()
		if err != nil {
			fail(err)
			return
		}
		stderr, err := sess.StderrPipe()
		if err != nil {
			fail(err)
			return
		}
		if ctx.Err() != nil {
			fail(ctx.Err())
			return
		}
		if opt.PreExec != nil {
			if err := opt.PreExec(ctx); err != nil {
				fail(err)
				return
			}
		}
		switch persistence {
		case "tmux":
			err = sess.Start(TmuxAttachByIDCommand(boundID, boundPID, boundSock, tmuxSocket))
		case "herdr":
			err = sess.Start(HerdrAttachByIdentityCommand(muxName, herdrSock, herdrDir))
		}
		if err != nil {
			fail(fmt.Errorf("cannot start shell: %w", err))
			return
		}
		done <- setup{sess: sess, stdin: stdin, stdout: stdout, stderr: stderr}
	}()

	var st setup
	select {
	case st = <-done:
	case <-ctx.Done():
		client.Close()
		st = <-done
		if st.sess != nil {
			go func() {
				_ = st.sess.Wait()
				releaseTerm()
			}()
		}
		return ctx.Err()
	case <-time.After(setupTimeout):
		client.Close()
		st = <-done
		if st.sess != nil {
			go func() {
				_ = st.sess.Wait()
				releaseTerm()
			}()
		}
		return errors.New("the host did not start a terminal in time")
	}
	if st.err != nil {
		client.Close()
		return st.err
	}

	// Single waiter for st.sess.Wait() that also releases the session quota slot.
	waitDone := make(chan error, 1)
	go func() {
		err := st.sess.Wait()
		releaseTerm()
		waitDone <- err
	}()

	classifyAttachExit := func(werr error) error {
		var exitErr *ssh.ExitError
		if errors.As(werr, &exitErr) {
			if exitErr.ExitStatus() == tmuxAttachIdentityExit || exitErr.ExitStatus() == 127 {
				return fmt.Errorf("%w: exit status %d", ErrRemoteSessionGone, exitErr.ExitStatus())
			}
			return &AttachExitError{Status: exitErr.ExitStatus()}
		}
		if werr != nil {
			return fmt.Errorf("remote attach exited: %w", werr)
		}
		return &AttachExitError{Status: 0}
	}

	// Confirm the remote attach process is actually running (did not exit
	// immediately because the remote session disappeared or mismatched) before
	// publishing StateRunning and allowing the caller to audit session.reconnect.
	if wait := reattachVerifyWait; wait > 0 {
		verifyTimer := time.NewTimer(wait)
		select {
		case werr := <-waitDone:
			verifyTimer.Stop()
			client.Close()
			return classifyAttachExit(werr)
		case <-ctx.Done():
			verifyTimer.Stop()
			client.Close()
			st.sess.Close()
			return ctx.Err()
		case <-verifyTimer.C:
		}
	}

	if hook := m.beforeReattachInstall; hook != nil {
		hook()
	}

	var releaseInstall func()
	if opt.BeforeInstall != nil {
		var ierr error
		releaseInstall, ierr = opt.BeforeInstall(ctx)
		if ierr != nil {
			client.Close()
			st.sess.Close()
			return ierr
		}
	}

	// Acquire only Session.sizeMu -> Session.mu (never Manager.mu; Closing() is lock-free).
	s.sizeMu.Lock()
	s.mu.Lock()
	select {
	case werr := <-waitDone:
		s.mu.Unlock()
		s.sizeMu.Unlock()
		if releaseInstall != nil {
			releaseInstall()
		}
		client.Close()
		return classifyAttachExit(werr)
	default:
	}
	closing := m.closing.Load()
	expired := !s.reconnectDeadline.IsZero() && !nowFn().Before(s.reconnectDeadline)
	if s.state != StateReconnecting || closing || expired || ctx.Err() != nil {
		s.mu.Unlock()
		s.sizeMu.Unlock()
		if releaseInstall != nil {
			releaseInstall()
		}
		client.Close()
		st.sess.Close()
		if closing {
			return ErrClosing
		}
		if expired {
			return ErrReconnectExpired
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrClosed
	}
	s.connGen++
	gen := s.connGen
	s.lostHandling = false
	connStop := make(chan struct{})
	input := make(chan *inputItem, inputQueue)
	s.connStop = connStop
	s.input = input
	s.client = client
	s.ssh = st.sess
	s.stdin = st.stdin
	s.winch = st.sess.WindowChange
	s.ptySize = [2]int{cols, rows}
	wantCols, wantRows := s.cols, s.rows
	s.state = StateRunning
	s.reason = ""
	s.reasonCode = ""
	s.reconnectAttempt = 0
	s.nextRetryAt = 0
	s.disconnectedAt = time.Time{}
	s.reconnectDeadline = time.Time{}
	s.touchActivity()
	pumps := &sync.WaitGroup{}
	pumps.Add(2)
	go s.pumpStream(st.stdout, pumps, gen, false)
	go s.pumpStream(st.stderr, pumps, gen, false)
	s.broadcastEventLocked(Event{State: StateRunning, Offset: s.buf.end(), ConnGen: gen}, false)
	s.mu.Unlock()
	if releaseInstall != nil {
		releaseInstall()
	}

	// Re-apply the latest confirmed terminal size (or active Roomy override)
	// while still holding sizeMu so any resize confirmed during StateReconnecting
	// reaches the new PTY immediately.
	if s.roomy != ([2]int{}) {
		if s.roomy != [2]int{cols, rows} {
			_ = s.sendSize(s.roomy[0], s.roomy[1])
		}
	} else if wantCols >= 2 && wantRows >= 1 && (wantCols != cols || wantRows != rows) {
		_ = s.sendSize(wantCols, wantRows)
	}
	s.sizeMu.Unlock()

	go s.writer(st.stdin, input, connStop)
	m.watchTransport(s, gen, client, waitDone, pumps)
	return nil
}

// Fallback notices printed in the terminal when a requested multiplexer is
// missing on the host and Corral falls back to a plain login shell.
const (
	TmuxFallbackNotice  = "\r\n[corral] 这台主机未安装 tmux，已改用普通终端。(tmux is not installed on this host; starting a plain shell.)\r\n"
	HerdrFallbackNotice = "\r\n[corral] 这台主机未安装 herdr，已改用普通终端。(herdr is not installed on this host; starting a plain shell.)\r\n"
)

func newFallbackNonce() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var (
	tmuxSocketNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	tmuxSessionIDRE  = regexp.MustCompile(`^\$[0-9]+$`)
)

const maxTmuxSocketPathBytes = 100

// sanitizeTmuxSocket validates a tmux socket specification ("" = default,
// absolute path without control chars, '\', or ',' up to 100 bytes for -S
// to stay within sockaddr_un.sun_path on Linux/macOS, or socket name
// matching [A-Za-z0-9_.-]{1,64} without leading '-' or '.'/'..' for -L).
// Invalid values are cleared to "" as a defense-in-depth guard.
func sanitizeTmuxSocket(s string) string {
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "/") {
		if len(s) > maxTmuxSocketPathBytes || !utf8.ValidString(s) {
			return ""
		}
		for _, r := range s {
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == '\\' || r == ',' {
				return ""
			}
		}
		return s
	}
	if s == "." || s == ".." || strings.HasPrefix(s, "-") || !tmuxSocketNameRE.MatchString(s) {
		return ""
	}
	return s
}

func sanitizeTmuxSessionID(id string) string {
	if tmuxSessionIDRE.MatchString(id) {
		return id
	}
	return ""
}

// tmuxExecHelperSh defines tcmd (for non-exec probes) and exec_tmux (for exec)
// using $tsock: "" = default socket, /* = -S "$tsock", otherwise -L "$tsock".
const tmuxExecHelperSh = `tcmd() { case "$tsock" in '') tmux -u "$@" ;; /*) tmux -u -S "$tsock" "$@" ;; *) tmux -u -L "$tsock" "$@" ;; esac; }; ` +
	`exec_tmux() { case "$tsock" in '') exec tmux -u "$@" ;; /*) exec tmux -u -S "$tsock" "$@" ;; *) exec tmux -u -L "$tsock" "$@" ;; esac; }; `

// tmuxFindByNameSh resolves $1 (an exact session name) to its immutable
// #{session_id} by listing sessions instead of constructing a "=$1:" target
// (which breaks on names starting with '$', containing ':', '.', etc.).
// Handles both tmux 3.5a+ octal/backslash escaping and older raw-byte output.
const tmuxFindByNameSh = `us=$(printf '\037'); ` +
	`esc="$1"; case "$esc" in *\\*) r="$1"; esc=""; while :; do case "$r" in *\\*) esc="${esc}${r%%\\*}\\\\"; r="${r#*\\}" ;; *) esc="${esc}${r}"; break ;; esac; done ;; esac; ` +
	`cur_id=""; ` +
	`while IFS= read -r line; do ` +
	`case "$line" in ` +
	`*"$us"*) id=${line%%"$us"*}; nm=${line#*"$us"}; [ "$nm" = "$1" ] && { cur_id="$id"; break; } ;; ` +
	`*'\037'*) id=${line%%'\037'*}; nm=${line#*'\037'}; [ "$nm" = "$esc" ] && { cur_id="$id"; break; } ;; ` +
	`esac; ` +
	`done <<EOF
$(tcmd ls -F "#{session_id}${us}#{session_name}" 2>/dev/null)
EOF
`

// TmuxCommand attaches to (or creates) a named tmux session, falling back to a
// login shell when tmux is missing. The script is fixed text; the only variable
// parts are validated and shell-quoted positional arguments.
func TmuxCommand(name string) string { return tmuxStartCommand(name, "", "", "") }

// TmuxCommandWithSocket is TmuxCommand targeting an optional tmux socket (-L name
// or -S /abs/path) and optional immutable #{session_id} ($N).
func TmuxCommandWithSocket(name, sessionID, sock string) string {
	return tmuxStartCommand(name, sessionID, "", sock)
}

func tmuxStartCommand(name, sessionID, nonce, sock string) string {
	sock = sanitizeTmuxSocket(sock)
	sessionID = sanitizeTmuxSessionID(sessionID)
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$3"; tid="$4"; ` +
		tmuxExecHelperSh +
		`if command -v tmux >/dev/null 2>&1; then ` +
		`if [ -n "$tid" ]; then ` +
		`if [ -n "$1" ]; then ` +
		`cur_nm=$(tcmd display-message -p -t "$tid" '#{session_name}' 2>/dev/null) || { [ -n "$2" ] && printf '\033]777;corral-mux-mismatch;%s\007' "$2"; exit 1; }; ` +
		`[ "$cur_nm" = "$1" ] || { [ -n "$2" ] && printf '\033]777;corral-mux-mismatch;%s\007' "$2"; exit 1; }; ` +
		`fi; ` +
		`tcmd has-session -t "$tid" >/dev/null 2>&1 || { [ -n "$2" ] && printf '\033]777;corral-mux-mismatch;%s\007' "$2"; exit 1; }; ` +
		`[ -n "$2" ] && printf '\033]777;corral-mux-ok;%s\007' "$2"; ` +
		`tcmd set-option -t "$tid" -q mouse on; exec_tmux attach-session -t "$tid"; ` +
		`fi; ` +
		`[ -n "$2" ] && printf '\033]777;corral-mux-ok;%s\007' "$2"; ` +
		tmuxFindByNameSh +
		`if [ -n "$cur_id" ]; then ` +
		`tcmd set-option -t "$cur_id" -q mouse on; exec_tmux attach-session -t "$cur_id"; ` +
		`fi; ` +
		`case "$1" in *'#'*|*';') exit 1 ;; esac; ` +
		`exec_tmux new-session -A -s "$1" \; set-option -q mouse on; ` +
		`else printf '\r\n[corral] 这台主机未安装 tmux，已改用普通终端。(tmux is not installed on this host; starting a plain shell.)\r\n'; ` +
		`[ -n "$2" ] && printf '\033]777;corral-fallback;%s\007' "$2"; ` +
		`exec "${SHELL:-/bin/sh}" -l; fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name) + " " + sshx.QuoteShell(nonce) + " " + sshx.QuoteShell(sock) + " " + sshx.QuoteShell(sessionID)
}

// TmuxAttachCommand attaches the tmux session of exactly that name (no
// prefix match), and fails where there is none or tmux is missing: no
// session is started and no shell runs instead. Fixed script; all variable
// parts are validated, shell-quoted positional arguments.
// It deliberately leaves the session's mouse option alone: an attached session is
// usually the user's own, and turning tmux mouse mode on would change how their
// other terminals select text. The browser blocks wheel-to-arrow translation instead.
func TmuxAttachCommand(name string) string {
	return tmuxAttachStartCommand(name, "", "")
}

// TmuxAttachCommandWithSocket attaches a tmux session by immutable #{session_id}
// (preferred) or exact session name lookup on the optional socket.
func TmuxAttachCommandWithSocket(name, sessionID, sock string) string {
	return tmuxAttachStartCommand(name, sessionID, sock)
}

func tmuxAttachStartCommand(name, sessionID, sock string) string {
	sock = sanitizeTmuxSocket(sock)
	sessionID = sanitizeTmuxSessionID(sessionID)
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$2"; tid="$3"; ` +
		tmuxExecHelperSh +
		`command -v tmux >/dev/null 2>&1 || exit 127; ` +
		`if [ -n "$tid" ]; then ` +
		`if [ -n "$1" ]; then cur_nm=$(tcmd display-message -p -t "$tid" '#{session_name}' 2>/dev/null) || exit 1; [ "$cur_nm" = "$1" ] || exit 1; fi; ` +
		`exec_tmux attach-session -t "$tid"; fi; ` +
		tmuxFindByNameSh +
		`[ -n "$cur_id" ] || exit 1; ` +
		`exec_tmux attach-session -t "$cur_id"`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name) + " " + sshx.QuoteShell(sock) + " " + sshx.QuoteShell(sessionID)
}

// TmuxAttachByIDCommand verifies that tmux's immutable #{session_id} (and
// #{pid} / #{socket_path} when bound) still match the session originally
// attached on tmuxSocket (-L name, -S /abs/path, or "" for default) before
// exec'ing `attach-session -t "$sessionID"`. Exits 11 on mismatch or
// disappearance, 127 when tmux is missing; never starts a new session or falls
// back to a shell. Fixed script with validated, shell-quoted arguments.
func TmuxAttachByIDCommand(sessionID, serverPID, socketPath, tmuxSocket string) string {
	sessionID = sanitizeTmuxSessionID(sessionID)
	if !isPositiveDigits(serverPID) {
		serverPID = ""
	}
	tmuxSocket = sanitizeTmuxSocket(tmuxSocket)
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$4"; ` +
		tmuxExecHelperSh +
		`command -v tmux >/dev/null 2>&1 || exit 127; ` +
		`[ -n "$1" ] || exit 11; ` +
		`us=$(printf '\037'); ` +
		`cur=$(tcmd display-message -p -t "$1" "#{session_id}${us}#{pid}${us}#{socket_path}" 2>/dev/null || true); ` +
		`case "$cur" in ` +
		`*"$us"*"$us"*) cid=${cur%%"$us"*}; rest=${cur#*"$us"}; cpid=${rest%%"$us"*}; csock=${rest#*"$us"} ;; ` +
		`*'\037'*'\037'*) cid=${cur%%'\037'*}; rest=${cur#*'\037'}; cpid=${rest%%'\037'*}; csock=${rest#*'\037'} ;; ` +
		`*) exit 11 ;; ` +
		`esac; ` +
		`[ "$cid" = "$1" ] || exit 11; ` +
		`if [ -n "$2" ] && [ "$cpid" != "$2" ]; then exit 11; fi; ` +
		`if [ -n "$3" ] && [ "$csock" != "$3" ]; then exit 11; fi; ` +
		`exec_tmux attach-session -t "$1"`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(sessionID) + " " + sshx.QuoteShell(serverPID) + " " + sshx.QuoteShell(socketPath) + " " + sshx.QuoteShell(tmuxSocket)
}

// HerdrAttachCommand is HerdrCommand with no shell where herdr is missing.
// (herdr's attach starts a session that is not running: the caller looked
// for it first.)
func HerdrAttachCommand(name string) string {
	script := sshx.LoginShellPathSh +
		`command -v herdr >/dev/null 2>&1 || exit 127; if [ -n "$1" ]; then exec herdr --session "$1"; else exec herdr; fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name)
}

// HerdrAttachByIdentityCommand verifies that the discovered herdr server is
// still listening on socketPath (and sessionDir still exists when known) before
// exec'ing herdr bound to HERDR_SOCKET_PATH. If the original instance exited
// between discovery and attach, it exits 11 instead of starting a new session.
func HerdrAttachByIdentityCommand(name, socketPath, sessionDir string) string {
	script := sshx.LoginShellPathSh +
		`command -v herdr >/dev/null 2>&1 || exit 127; ` +
		`[ -n "$2" ] && [ -S "$2" ] || exit 11; ` +
		`if [ -n "$3" ]; then [ -d "$3" ] || exit 11; fi; ` +
		`HERDR_SOCKET_PATH="$2" herdr workspace list >/dev/null 2>&1 || exit 11; ` +
		`export HERDR_SOCKET_PATH="$2"; ` +
		`if [ -n "$1" ]; then exec herdr --session "$1"; else exec herdr; fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name) + " " + sshx.QuoteShell(socketPath) + " " + sshx.QuoteShell(sessionDir)
}

// TmuxNewCommand starts a new tmux session of that name, and fails (saying
// so) if there is one already rather than attaching it. Fixed script; all
// variable parts are validated, shell-quoted positional arguments.
func TmuxNewCommand(name string) string { return tmuxNewStartCommand(name, "", "") }

// TmuxNewCommandWithSocket is TmuxNewCommand targeting an optional tmux socket.
func TmuxNewCommandWithSocket(name, sock string) string {
	return tmuxNewStartCommand(name, "", sock)
}

func tmuxNewStartCommand(name, nonce, sock string) string {
	sock = sanitizeTmuxSocket(sock)
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$3"; ` +
		tmuxExecHelperSh +
		`if command -v tmux >/dev/null 2>&1; then ` +
		`[ -n "$2" ] && printf '\033]777;corral-mux-ok;%s\007' "$2"; ` +
		`exec_tmux new-session -s "$1" \; set-option -q mouse on; ` +
		`else printf '\r\n[corral] 这台主机未安装 tmux，已改用普通终端。(tmux is not installed on this host; starting a plain shell.)\r\n'; ` +
		`[ -n "$2" ] && printf '\033]777;corral-fallback;%s\007' "$2"; ` +
		`exec "${SHELL:-/bin/sh}" -l; fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name) + " " + sshx.QuoteShell(nonce) + " " + sshx.QuoteShell(sock)
}

// tmuxAutoNewStartCommand starts a new tmux session for auto_new and falls back
// to a plain login shell if tmux is missing or fails to start.
func tmuxAutoNewStartCommand(name, nonce, sock string) string {
	sock = sanitizeTmuxSocket(sock)
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$3"; ` +
		tmuxExecHelperSh +
		`if command -v tmux >/dev/null 2>&1; then ` +
		`t0=$(date +%s 2>/dev/null || echo 0); ` +
		`tcmd new-session -s "$1" \; set-option -q mouse on; ` +
		`rc=$?; [ "$rc" = 0 ] && exit 0; ` +
		`t1=$(date +%s 2>/dev/null || echo 0); ` +
		`case "$t0:$t1" in ''|*[!0-9:]*|:|*:) ;; *) [ $((t1 - t0)) -gt 5 ] && exit "$rc" ;; esac; ` +
		`fi; ` +
		`printf '\r\n[corral] 无法启动 tmux，已改用普通终端。(Could not start tmux; starting a plain shell.)\r\n'; ` +
		`[ -n "$2" ] && printf '\033]777;corral-fallback;%s\007' "$2"; ` +
		`exec "${SHELL:-/bin/sh}" -l`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name) + " " + sshx.QuoteShell(nonce) + " " + sshx.QuoteShell(sock)
}

// HerdrCommand attaches to herdr (its default session, or a named one),
// falling back to a login shell when herdr is missing. Fixed script; the only
// variable part is the validated, quoted session name.
func HerdrCommand(name string) string { return herdrStartCommand(name, "") }

func herdrStartCommand(name, nonce string) string {
	script := sshx.LoginShellPathSh +
		`if command -v herdr >/dev/null 2>&1; then ` +
		`[ -n "$2" ] && printf '\033]777;corral-mux-ok;%s\007' "$2"; ` +
		`if [ -n "$1" ]; then exec herdr --session "$1"; else exec herdr; fi; ` +
		`else printf '\r\n[corral] 这台主机未安装 herdr，已改用普通终端。(herdr is not installed on this host; starting a plain shell.)\r\n'; ` +
		`[ -n "$2" ] && printf '\033]777;corral-fallback;%s\007' "$2"; ` +
		`exec "${SHELL:-/bin/sh}" -l; fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name) + " " + sshx.QuoteShell(nonce)
}

// herdrAutoStartCommand starts a new herdr session for auto_new, falling back
// to tmux (when tmuxName is non-empty and tmux starts cleanly) and finally to
// a plain login shell if herdr fails to create or start the session.
func herdrAutoStartCommand(herdrName, tmuxName, nonce, sock string) string {
	sock = sanitizeTmuxSocket(sock)
	script := sshx.LoginShellPathSh +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$4"; ` +
		tmuxExecHelperSh +
		`if command -v herdr >/dev/null 2>&1; then ` +
		`t0=$(date +%s 2>/dev/null || echo 0); ` +
		`if [ -n "$1" ]; then herdr --session "$1"; else herdr; fi; ` +
		`rc=$?; [ "$rc" = 0 ] && exit 0; ` +
		`t1=$(date +%s 2>/dev/null || echo 0); ` +
		`case "$t0:$t1" in ''|*[!0-9:]*|:|*:) ;; *) [ $((t1 - t0)) -gt 5 ] && exit "$rc" ;; esac; ` +
		`fi; ` +
		`if [ -n "$3" ] && command -v tmux >/dev/null 2>&1; then ` +
		`printf '\r\n[corral] herdr 启动失败，已改用 tmux。(herdr failed to start; falling back to tmux.)\r\n'; ` +
		`[ -n "$2" ] && printf '\033]777;corral-fallback-tmux;%s\007' "$2"; ` +
		`t0=$(date +%s 2>/dev/null || echo 0); ` +
		`tcmd new-session -s "$3" \; set-option -q mouse on; ` +
		`rc=$?; [ "$rc" = 0 ] && exit 0; ` +
		`t1=$(date +%s 2>/dev/null || echo 0); ` +
		`case "$t0:$t1" in ''|*[!0-9:]*|:|*:) ;; *) [ $((t1 - t0)) -gt 5 ] && exit "$rc" ;; esac; ` +
		`fi; ` +
		`printf '\r\n[corral] 无法启动 herdr 或 tmux，已改用普通终端。(Could not start herdr or tmux; starting a plain shell.)\r\n'; ` +
		`[ -n "$2" ] && printf '\033]777;corral-fallback;%s\007' "$2"; ` +
		`exec "${SHELL:-/bin/sh}" -l`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(herdrName) + " " + sshx.QuoteShell(nonce) + " " + sshx.QuoteShell(tmuxName) + " " + sshx.QuoteShell(sock)
}

// Get returns a session only if it belongs to owner.
func (m *Manager) Get(owner int64, id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok || s.OwnerID != owner {
		return nil, ErrNotFound
	}
	return s, nil
}

// GetAny returns a session by id regardless of owner. Intended strictly for
// administrator metadata and session termination — never use it to expose
// terminal streams, output buffers, or previews.
func (m *Manager) GetAny(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, ErrNotFound
	}
	return s, nil
}

// GetShared returns a running or ended session another user may watch.
func (m *Manager) GetShared(user int64, id string) (*Session, error) {
	m.mu.Lock()
	s, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok || s.OwnerID == user || !s.Granted(user) {
		return nil, ErrNotFound
	}
	return s, nil
}

// SharedWith lists the running sessions the user may watch.
func (m *Manager) SharedWith(user int64) []*Session {
	m.mu.Lock()
	var all []*Session
	for _, s := range m.sessions {
		all = append(all, s)
	}
	m.mu.Unlock()
	var out []*Session
	for _, s := range all {
		if s.OwnerID != user && s.Granted(user) && IsActiveState(s.State()) {
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Created.Equal(out[j].Created) {
			return out[i].Created.After(out[j].Created)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (m *Manager) List(owner int64) []Info {
	m.mu.Lock()
	var mine []*Session
	for _, s := range m.sessions {
		if s.OwnerID == owner {
			mine = append(mine, s)
		}
	}
	m.mu.Unlock()
	out := make([]Info, 0, len(mine))
	for _, s := range mine {
		out = append(out, s.Info())
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Running returns a user's live sessions to a host (used for side channels and
// host open pickers) in the same deterministic order as List (CreatedAt desc,
// then ID asc).
func (m *Manager) Running(owner, hostID int64) []*Session {
	m.mu.Lock()
	var out []*Session
	for _, s := range m.sessions {
		if s.OwnerID == owner && s.HostID == hostID && s.State() == StateRunning {
			out = append(out, s)
		}
	}
	m.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool {
		ci, cj := out[i].Created.Unix(), out[j].Created.Unix()
		if ci != cj {
			return ci > cj
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// RunningAll returns every live session.
func (m *Manager) RunningAll() []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Session
	for _, s := range m.sessions {
		if s.State() == StateRunning {
			out = append(out, s)
		}
	}
	return out
}

// Active returns a user's running or reconnecting sessions to a host.
func (m *Manager) Active(owner, hostID int64) []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Session
	for _, s := range m.sessions {
		if s.OwnerID == owner && s.HostID == hostID && IsActiveState(s.State()) {
			out = append(out, s)
		}
	}
	return out
}

// ActiveAll returns every running or reconnecting session.
func (m *Manager) ActiveAll() []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Session
	for _, s := range m.sessions {
		if IsActiveState(s.State()) {
			out = append(out, s)
		}
	}
	return out
}

// DropUser closes every session owned by owner and removes all of owner's
// sessions (running and already closed) from gateway memory. It returns the IDs
// of sessions that were still running when dropped.
func (m *Manager) DropUser(owner int64, reason string) []string {
	m.mu.Lock()
	var hit []*Session
	var runningIDs []string
	for id, s := range m.sessions {
		if s.OwnerID == owner {
			hit = append(hit, s)
			if IsActiveState(s.State()) {
				runningIDs = append(runningIDs, id)
			}
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range hit {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Close(reason)
		}()
	}
	wg.Wait()
	return runningIDs
}

func (m *Manager) closeMatching(match func(*Session) bool, reason string) {
	m.mu.Lock()
	var hit []*Session
	for _, s := range m.sessions {
		if match(s) {
			hit = append(hit, s)
		}
	}
	m.mu.Unlock()
	// In parallel: one host that is slow to close must not hold up the others.
	var wg sync.WaitGroup
	for _, s := range hit {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Close(reason)
		}()
	}
	wg.Wait()
}

// CloseUser ends every session a user owns, used when access is revoked.
func (m *Manager) CloseUser(owner int64, reason string) {
	m.closeMatching(func(s *Session) bool { return s.OwnerID == owner }, reason)
}

// CloseHost ends sessions to a host, used when the host entry is deleted.
func (m *Manager) CloseHost(owner, hostID int64, reason string) {
	m.closeMatching(func(s *Session) bool { return s.OwnerID == owner && s.HostID == hostID }, reason)
}

func (m *Manager) Remove(owner int64, id string) error {
	s, err := m.Get(owner, id)
	if err != nil {
		return err
	}
	s.Close(ReasonUserClosed)
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
	return nil
}

// trimEnded keeps only the most recent ended sessions of a user.
func (m *Manager) trimEnded(owner int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ended []*Session
	for _, s := range m.sessions {
		if s.OwnerID == owner && !IsActiveState(s.State()) {
			ended = append(ended, s)
		}
	}
	if len(ended) <= keptEndedMax {
		return
	}
	sort.SliceStable(ended, func(i, j int) bool {
		ti, tj := ended[i].endedAtTime(), ended[j].endedAtTime()
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return ended[i].ID < ended[j].ID
	})
	for _, s := range ended[keptEndedMax:] {
		delete(m.sessions, s.ID)
	}
}

func (s *Session) endedAtTime() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.endedAt
}

// reap closes sessions nobody has looked at for detachTimeout, ends any
// StateReconnecting session that exceeded its reconnect window (safety net in
// case a reconnect loop exited unexpectedly), and forgets finished ones after
// a short grace period.
func (m *Manager) reap() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
		}
		m.reapOnce(time.Now())
	}
}

// ReapAt runs one reaper pass as of now (used by the background loop and tests).
func (m *Manager) ReapAt(now time.Time) { m.reapOnce(now) }

func (m *Manager) reapOnce(now time.Time) {
	type expiredReconn struct {
		s              *Session
		gen            uint64
		disconnectedAt time.Time
		attempts       int
	}
	var idle []*Session
	var expired []expiredReconn
	m.mu.Lock()
	detachTimeout := m.detachTimeout
	reconnectWindow := m.reconnectWindow
	for id, s := range m.sessions {
		s.mu.Lock()
		state, idleSince, endedAt := s.state, s.idleSince, s.endedAt
		connGen, disconnectedAt, deadline, attempts := s.connGen, s.disconnectedAt, s.reconnectDeadline, s.reconnectAttempt
		s.mu.Unlock()
		if state == StateReconnecting {
			over := (!deadline.IsZero() && !now.Before(deadline)) ||
				(deadline.IsZero() && reconnectWindow > 0 && !disconnectedAt.IsZero() && !now.Before(disconnectedAt.Add(reconnectWindow)))
			if over {
				expired = append(expired, expiredReconn{s: s, gen: connGen, disconnectedAt: disconnectedAt, attempts: attempts})
			}
			continue
		}
		if state != StateRunning {
			if now.Sub(endedAt) > exitedLinger {
				delete(m.sessions, id)
			}
			continue
		}
		if !idleSince.IsZero() && now.Sub(idleSince) > detachTimeout {
			idle = append(idle, s)
		}
	}
	m.mu.Unlock()
	for _, s := range idle {
		s.Close("no viewer for too long")
	}
	for _, item := range expired {
		if item.s.FailReconnectForGen(item.gen, "reconnect window exceeded", "window_exceeded") {
			if m.OnReconnectExpired != nil {
				m.OnReconnectExpired(item.s, item.disconnectedAt, item.attempts)
			}
		}
	}
}

func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// isValidSessionID reports whether id has the exact format produced by newID
// (32 lowercase hex characters = 128 bits of randomness).
func isValidSessionID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func clamp(v, lo, hi, def int) int {
	if v == 0 {
		return def
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
