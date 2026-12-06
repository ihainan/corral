package term

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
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
)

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
	mu            sync.Mutex
	sessions      map[string]*Session
	pending       map[int64]int // reserved slots per user (dialing, not yet registered)
	detachTimeout time.Duration
	maxPerUser    int
	OnEnd         func(s *Session, state string, duration time.Duration)
	OnAlert       func(s *Session, a Alert) // bells and notification escapes in output, called from one worker
	// NewRecorder, when set, is asked for a recorder for each new session
	// before its output starts; nil means that session is not recorded.
	NewRecorder func(s *Session) Recorder
	alerts      chan *Session // sessions with an alert waiting
	spillMu     sync.Mutex
	spilled     []*Session // sessions whose alert did not fit in alerts; each at most once
	stop        chan struct{}

	// closing: BeginShutdown was called (under mu): nothing is reserved,
	// started or published after it. ops counts Starts under way (from
	// their admission, under mu, to their session published or ended);
	// ends counts onEnd calls under way (see Session.end).
	closing bool
	ops     sync.WaitGroup
	ends    sync.WaitGroup
}

// alertQueue bounds sessions waiting for the alert worker; alertRetry is how
// often the worker picks up those that did not fit.
var (
	alertQueue = 256
	alertRetry = time.Second
)

func NewManager(detachTimeout time.Duration, maxPerUser int) *Manager {
	m := &Manager{sessions: map[string]*Session{}, pending: map[int64]int{}, detachTimeout: detachTimeout,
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
	m.closing = true
	m.mu.Unlock()
}

// Closing is true once BeginShutdown was called.
func (m *Manager) Closing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closing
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
	Cols, Rows   int
	Persistence   string // "none", "tmux" or "herdr"
	TmuxSession   string // validated by the caller: 1..256 UTF-8 bytes, no control chars
	TmuxSessionID string // optional immutable tmux #{session_id} (e.g. "$0")
	TmuxSocket    string // optional host tmux socket (-L name or -S /abs/path; "" = default)
	HerdrSession  string // validated by the caller; "" attaches herdr's default session
	DisplayName  string // optional Corral display name (e.g. saved herdr alias)
	// TmuxNew starts TmuxSession as a new session: it fails if one of that
	// name exists, instead of attaching it.
	TmuxNew bool
	// NoMux records that this plain shell was opened because tmux/herdr is not
	// installed on the host.
	NoMux bool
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
	// OnFallback, when set, is called asynchronously if a tmux/herdr session
	// emits its plain-shell fallback marker after Start's initial fallbackWait
	// (so callers can drop any open_tabs entry and notify connected viewers).
	OnFallback func(s *Session)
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
	if m.closing {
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
		if s.OwnerID == owner && s.State() == StateRunning {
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
	if m.closing {
		m.mu.Unlock()
		client.Close()
		return nil, ErrClosing
	}
	m.ops.Add(1)
	m.mu.Unlock()
	defer m.ops.Done()
	cols, rows := clamp(opt.Cols, 20, 1000, 80), clamp(opt.Rows, 5, 500, 24)

	releaseTerm, err := sshx.AcquireSession(ctx, client, sshx.SessionTerminal, true, 0)
	if err != nil {
		client.Close()
		return nil, err
	}

	type setup struct {
		sess *ssh.Session
		s    *Session
		err  error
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
			if opt.AttachOnly {
				err = sess.Start(tmuxAttachStartCommand(opt.TmuxSession, opt.TmuxSessionID, opt.TmuxSocket))
			} else if opt.TmuxNew {
				err = sess.Start(tmuxNewStartCommand(opt.TmuxSession, fallbackNonce, opt.TmuxSocket))
			} else {
				err = sess.Start(tmuxStartCommand(opt.TmuxSession, opt.TmuxSessionID, fallbackNonce, opt.TmuxSocket))
			}
		case "herdr":
			if opt.AttachOnly {
				err = sess.Start(HerdrAttachCommand(opt.HerdrSession))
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
		s := &Session{
			ID: newID(), OwnerID: owner, HostID: hostID, HostName: hostName, Created: time.Now(), HostConfig: opt.HostConfig,
			Persistence: opt.Persistence, TmuxSession: opt.TmuxSession, TmuxSessionID: opt.TmuxSessionID, TmuxSocket: opt.TmuxSocket, HerdrSession: opt.HerdrSession, DisplayName: opt.DisplayName, NoMux: opt.NoMux,
			client: client, ssh: sess, stdin: stdin, input: make(chan []byte, inputQueue),
			buf: newRing(ringSize), subs: map[*Sub]struct{}{}, state: StateRunning,
			cols: cols, rows: rows, ptySize: [2]int{cols, rows}, winch: sess.WindowChange, idleSince: time.Now(), finished: make(chan struct{}), uploads: make(chan struct{}, 2),
			onAlert: m.OnAlert, alertq: m.alerts, spill: m.spill, ends: &m.ends,
			mux: newMuxProbe(fallbackNonce, time.Now()), onFallback: opt.OnFallback,
		}
		if !opt.IdleSince.IsZero() {
			s.idleSince = opt.IdleSince
		}
		s.lastActivity.Store(s.Created.Unix())
		if m.NewRecorder != nil {
			s.rec = m.NewRecorder(s)
		}
		s.pumps.Add(2)
		go s.pump(stdout)
		go s.pump(stderr)
		done <- setup{sess: sess, s: s}
	}()

	// abandon drops a session set up after we gave up on it, recording included.
	abandon := func(st setup) {
		if st.s != nil {
			st.s.mu.Lock()
			st.s.finishMuxProbeLocked()
			st.s.mu.Unlock()
		}
		if st.sess != nil {
			go func() {
				_ = st.sess.Wait()
				releaseTerm()
			}()
		}
		if st.s != nil && st.s.rec != nil {
			st.s.rec.Close()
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
	closing, gaveUp := m.closing, ctx.Err()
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

	go s.writer()
	// Both the program exiting and the connection dropping end the session.
	// Either way, remaining output is read first, and an exit status that
	// arrived wins over "connection lost".
	exited := make(chan struct{})
	go func() {
		err := st.sess.Wait()
		releaseTerm()
		var exit *ssh.ExitError
		switch {
		case err == nil:
			s.waitPumps(3 * time.Second)
			s.end(StateExited, 0, "")
		case errors.As(err, &exit):
			s.waitPumps(3 * time.Second)
			s.end(StateExited, exit.ExitStatus(), "")
		default:
			s.waitPumps(3 * time.Second)
			s.end(StateLost, -1, "connection lost")
		}
		close(exited)
	}()
	go func() {
		_ = client.Wait()
		s.waitPumps(3 * time.Second)
		select {
		case <-exited:
		case <-time.After(500 * time.Millisecond):
		}
		s.end(StateLost, -1, "connection lost")
	}()
	return s, nil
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
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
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
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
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

// HerdrAttachCommand is HerdrCommand with no shell where herdr is missing.
// (herdr's attach starts a session that is not running: the caller looked
// for it first.)
func HerdrAttachCommand(name string) string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`command -v herdr >/dev/null 2>&1 || exit 127; if [ -n "$1" ]; then exec herdr --session "$1"; else exec herdr; fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name)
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
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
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

// HerdrCommand attaches to herdr (its default session, or a named one),
// falling back to a login shell when herdr is missing. Fixed script; the only
// variable part is the validated, quoted session name.
func HerdrCommand(name string) string { return herdrStartCommand(name, "") }

func herdrStartCommand(name, nonce string) string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`if command -v herdr >/dev/null 2>&1; then ` +
		`[ -n "$2" ] && printf '\033]777;corral-mux-ok;%s\007' "$2"; ` +
		`if [ -n "$1" ]; then exec herdr --session "$1"; else exec herdr; fi; ` +
		`else printf '\r\n[corral] 这台主机未安装 herdr，已改用普通终端。(herdr is not installed on this host; starting a plain shell.)\r\n'; ` +
		`[ -n "$2" ] && printf '\033]777;corral-fallback;%s\007' "$2"; ` +
		`exec "${SHELL:-/bin/sh}" -l; fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name) + " " + sshx.QuoteShell(nonce)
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
		if s.OwnerID != user && s.Granted(user) && s.State() == StateRunning {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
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
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

// Running returns a user's live sessions to a host (used for side channels).
func (m *Manager) Running(owner, hostID int64) []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Session
	for _, s := range m.sessions {
		if s.OwnerID == owner && s.HostID == hostID && s.State() == StateRunning {
			out = append(out, s)
		}
	}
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
			if s.State() == StateRunning {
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
		if s.OwnerID == owner && s.State() != StateRunning {
			ended = append(ended, s)
		}
	}
	if len(ended) <= keptEndedMax {
		return
	}
	sort.Slice(ended, func(i, j int) bool { return ended[i].endedAtTime().After(ended[j].endedAtTime()) })
	for _, s := range ended[keptEndedMax:] {
		delete(m.sessions, s.ID)
	}
}

func (s *Session) endedAtTime() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.endedAt
}

// reap closes sessions nobody has looked at for detachTimeout and forgets
// finished ones after a short grace period.
func (m *Manager) reap() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
		}
		now := time.Now()
		var idle []*Session
		m.mu.Lock()
		for id, s := range m.sessions {
			s.mu.Lock()
			state, idleSince, endedAt := s.state, s.idleSince, s.endedAt
			s.mu.Unlock()
			if state != StateRunning {
				if now.Sub(endedAt) > exitedLinger {
					delete(m.sessions, id)
				}
				continue
			}
			if !idleSince.IsZero() && now.Sub(idleSince) > m.detachTimeout {
				idle = append(idle, s)
			}
		}
		m.mu.Unlock()
		for _, s := range idle {
			s.Close("no viewer for too long")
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
