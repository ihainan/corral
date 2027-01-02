// Package term owns live terminal sessions.
//
// The gateway, not the browser, holds the SSH connection. Browsers come and go
// (phones suspend tabs within seconds of locking); a session keeps running and
// keeps a window of recent output so a returning browser can catch up exactly.
//
// Lock order within package term (strictly acyclic; never invert):
//
//	Manager.mu -> Session.sizeMu -> Session.mu -> Manager.spillMu
//
// No path acquires Manager.mu while holding Session.sizeMu or Session.mu, and
// external callbacks (OnEnd, OnLost, OnAlert, OnFallback, OnReconnectExpired)
// are never invoked while holding any of these locks.
package term

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/sshx"
)

const (
	ringSize          = 2 << 20 // recent output kept per session
	subBuffer         = 64      // queued chunks per viewer (≤ 2 MiB) before it is dropped as too slow
	readChunk         = 32 << 10
	inputQueue        = 64       // pending input chunks per session
	inputChunk        = 32 << 10 // so the queue holds at most ~2 MiB
	inputWait         = 10 * time.Second
	maxViewers        = 8 // open sockets per session, of its owner
	maxWatchers       = 4 // and of others watching
	StateRunning      = "running"
	StateReconnecting = "reconnecting"
	StateExited       = "exited" // the remote program ended normally
	StateLost         = "lost"   // the SSH connection dropped
	StateClosed       = "closed" // closed by the user or an administrator
	// The reason of sessions closed because the gateway is stopping (an
	// update): the browser opens tmux and herdr sessions again by itself.
	ReasonShutdown = "server shutting down"
	// The reason of sessions closed or ended by their owner.
	ReasonUserClosed = "closed by user"
	// The reason of sessions ended by an administrator from the admin page.
	ReasonAdminEnded = "ended by administrator"
)

var (
	ErrClosed              = errors.New("session closed")
	ErrReconnecting        = errors.New("session reconnecting")
	ErrStaleGeneration     = errors.New("input belongs to a previous connection generation")
	ErrInputBusy           = errors.New("the host is not reading input")
	ErrTooManyViewers      = errors.New("too many open windows for this session")
	ErrTmuxSessionMismatch = errors.New("tmux session changed before attach")
	ErrObservedSession     = errors.New("session is observed-only; attach terminal first")
)

// ObservedIdentity is the unique internal identity tuple for a remotely
// observed multiplexer session (host_id, mux_kind, socket_path, server_id,
// session_id, session_name, session_dir) so two custom tmux sockets both
// having a "main" session never collide.
type ObservedIdentity struct {
	HostID      int64  `json:"host_id"`
	MuxKind     string `json:"mux_kind"`
	SocketPath  string `json:"socket_path,omitempty"`
	ServerID    string `json:"server_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	SessionName string `json:"session_name,omitempty"`
	SessionDir  string `json:"session_dir,omitempty"`
}

// ObservedSessionSpec describes an observed-only multiplexer session discovered
// by HostObserver without opening a remote PTY or allocating a 2 MiB ring buffer.
type ObservedSessionSpec struct {
	OwnerID         int64
	HostID          int64
	HostName        string
	HostConfig      string
	Persistence     string // "herdr" or "tmux"
	MuxSession      string
	TmuxSessionID   string
	TmuxServerPID   string
	TmuxSocketPath  string
	TmuxSocket      string
	HerdrSession    string
	HerdrSocketPath string
	HerdrSessionDir string
	SourceLabel     string
	DisplayName     string
	IdentityTuple   ObservedIdentity
	Client          *ssh.Client
}

// ObservedSessionID derives the deterministic session ID (`obs_<hostID>_<16hex>`)
// from the canonical 5-tuple (hostID, muxKind, socketPath, serverID, sessionID).
func ObservedSessionID(id ObservedIdentity) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s\x00%s\x00%s",
		id.HostID, id.MuxKind, id.SocketPath, id.ServerID, id.SessionID)))
	return fmt.Sprintf("obs_%d_%s", id.HostID, hex.EncodeToString(sum[:8]))
}

// NewObservedSession creates an observed-only *Session that carries ZERO
// 2 MiB ring buffer, ZERO remote PTY, and ZERO Manager session quota.
// Calling Write, Resize, Attach, or Subscribe on it returns ErrObservedSession.
func NewObservedSession(spec ObservedSessionSpec) *Session {
	idTuple := spec.IdentityTuple
	if idTuple.HostID == 0 {
		idTuple.HostID = spec.HostID
	}
	if idTuple.MuxKind == "" {
		idTuple.MuxKind = spec.Persistence
	}
	if idTuple.SessionName == "" {
		idTuple.SessionName = spec.MuxSession
	}
	idCopy := idTuple
	now := time.Now()
	s := &Session{
		ID:              ObservedSessionID(idTuple),
		OwnerID:         spec.OwnerID,
		HostID:          spec.HostID,
		HostName:        spec.HostName,
		Created:         now,
		HostConfig:      spec.HostConfig,
		Persistence:     spec.Persistence,
		TmuxSession:     spec.MuxSession,
		TmuxSessionID:   spec.TmuxSessionID,
		TmuxServerPID:   spec.TmuxServerPID,
		TmuxSocketPath:  spec.TmuxSocketPath,
		TmuxSocket:      spec.TmuxSocket,
		HerdrSession:    spec.HerdrSession,
		HerdrSocketPath: spec.HerdrSocketPath,
		HerdrSessionDir: spec.HerdrSessionDir,
		DisplayName:     spec.DisplayName,
		Observed:        true,
		SourceLabel:     spec.SourceLabel,
		IdentityTuple:   &idCopy,
		client:          spec.Client,
		buf:             nil,
		subs:            map[*Sub]struct{}{},
		state:           StateRunning,
		finished:        make(chan struct{}),
		uploads:         make(chan struct{}, 2),
	}
	if spec.Persistence == "herdr" {
		s.TmuxSession = ""
		if s.HerdrSession == "" && spec.MuxSession != "" && spec.MuxSession != "default" {
			s.HerdrSession = spec.MuxSession
		}
	} else if spec.Persistence == "acp" {
		s.TmuxSession = "acp"
		if s.SourceLabel == "" && idTuple.SessionID != "" {
			short := idTuple.SessionID
			if len(short) > 8 {
				short = short[:8]
			}
			s.SourceLabel = "acp:" + short
		}
	}
	s.lastActivity.Store(now.Unix())
	return s
}

const maxInputRejectPreview = 512

// InputRejection reports that previously accepted or in-flight terminal input
// was not delivered to the remote host (e.g. due to disconnect, generation
// switch, or stdin.Write failure).
type InputRejection struct {
	Reason     string
	Unsent     []byte
	Bytes      int
	FGRejected bool
}

type inputItem struct {
	data     []byte
	from     *Sub
	written  atomic.Bool
	reported atomic.Bool
}

var closedChan = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

// IsActiveState reports whether state is a live (non-final) session state.
func IsActiveState(state string) bool {
	return state == StateRunning || state == StateReconnecting
}

// Chunk is a piece of output and the absolute offset where it starts.
type Chunk struct {
	Offset uint64
	Data   []byte
}

// Event is a state change pushed to viewers after all output before it.
// Non-final events (StateReconnecting, StateRunning) leave subscriptions open;
// final events (StateExited, StateLost, StateClosed) close them.
type Event struct {
	State       string
	ExitCode    int
	Reason      string
	ReasonCode  string
	Offset      uint64 // total output; a viewer has everything once it reached this
	ConnGen     uint64 // SSH transport generation associated with this event
	Attempt     int    // 1-based reconnect attempt while StateReconnecting
	NextRetryAt int64  // unix ms of next scheduled reconnect attempt (0 while attempting)
}

// Sub is one attached viewer.
type Sub struct {
	C             chan Chunk
	Events        chan Event
	InputRejected chan InputRejection
	Meta          chan []byte // side information (e.g. herdr state); only the latest matters
	// The terminal size whenever it or the viewer that set it changes (and
	// once on subscribing); only the latest matters. Viewers of another size
	// follow it until they take the terminal over by sending their own size.
	Size chan SizeNote
	done chan struct{}
	once sync.Once
	// The browser window this is (one window reconnecting has a new Sub with
	// the same viewer), and the last of this Sub's resize requests handled;
	// both under Session.mu.
	viewer string
	ack    int64
	// watcher is the user watching through this Sub (read-only, by the
	// owner's leave), or 0 for one of the owner's own viewers.
	watcher int64
	leave   *grant // the watcher's leave this Sub was opened under
	first   bool   // the first Sub opened under it

	// InitEvent is the session's state snapshot captured atomically when this
	// Sub registered under Session.mu.
	InitEvent Event

	// Prelude goes before a full replay that does not start with the
	// session's first output: the terminal modes set before it.
	Prelude []byte
}

// grant is one leave to watch. Taking it back closes done, which every
// socket opened under it waits on (whether or not its Sub is still attached).
type grant struct {
	done    chan struct{}
	watched bool // a Sub was opened under it
}

// Revoked is closed once the leave this watcher's Sub was opened under is
// taken back; nil for the owner's own viewers.
func (s *Sub) Revoked() <-chan struct{} {
	if s.leave == nil {
		return nil
	}
	return s.leave.done
}

// FirstWatch reports whether this Sub is the watcher's first under their
// current leave (for the audit log: not every reconnect).
func (s *Sub) FirstWatch() bool { return s.first }

// SizeNote is the terminal size as told to one viewer: whether that viewer
// set it, and how many of its own resize requests had been applied, so a
// note older than the viewer's latest request can be recognised and ignored.
type SizeNote struct {
	Cols, Rows int
	Own        bool
	Ack        int64
}

func (s *Sub) Done() <-chan struct{} { return s.done }
func (s *Sub) close()                { s.once.Do(func() { close(s.done) }) }

type Info struct {
	ID        string `json:"id"`
	HostID    int64  `json:"host_id"`
	HostName  string `json:"host_name"`
	State     string `json:"state"`
	CreatedAt int64  `json:"created_at"`
	Viewers   int    `json:"viewers"`
	Cols      int    `json:"cols"`
	Rows      int    `json:"rows"`
	Title     string `json:"title"`
	Recording bool   `json:"recording"` // its output is being recorded
	// What it runs in: "none" (a plain shell), "tmux" or "herdr", and the
	// tmux or herdr session it is attached to ("" for herdr's default).
	Persistence string `json:"persistence"`
	MuxSession  string `json:"mux_session"`
	// Immutable tmux #{session_id} ($N) when bound, and the actual tmux socket
	// recorded for this terminal (always explicit for tmux, including "" for default).
	TmuxSessionID string  `json:"tmux_session_id,omitempty"`
	TmuxSocket    *string `json:"tmux_socket,omitempty"`
	// NoMux is true when a plain shell was opened because tmux/herdr is
	// missing on the host (rather than chosen on a host that has them).
	NoMux bool `json:"no_mux,omitempty"`
	// Ephemeral marks non-saved-host terminal sessions excluded from agent
	// discovery (retained for JSON/struct compatibility).
	Ephemeral bool `json:"ephemeral,omitempty"`
	// Observed is true for lightweight HostObserver sessions (zero PTY, zero ring buffer).
	Observed bool `json:"observed,omitempty"`
	// SourceLabel is a human-readable multiplexer instance label (e.g. "herdr:default", "tmux:main").
	SourceLabel string `json:"source_label,omitempty"`
	// InboxServerKey is the deterministic, collision-free multiplexer identity
	// ("herdr:<socket_path_or_session>" or "tmux:<socket_path>:<session_id_or_name>")
	// used by Focus Inbox snooze/wake/read-state matching across multi-socket hosts.
	InboxServerKey string `json:"inbox_server_key,omitempty"`
	// IdentityTuple carries the verified remote multiplexer identity for on-demand PTY attach.
	IdentityTuple *ObservedIdentity `json:"identity_tuple,omitempty"`
	// Optional Corral display name (used when the remote multiplexer does not
	// support renaming sessions, e.g. herdr, or for plain shells).
	DisplayName string `json:"display_name,omitempty"`
	// Effective tmux prefix key (e.g. "C-a", "M-a"), when detected for a tmux session.
	TmuxPrefix string `json:"tmux_prefix,omitempty"`
	Watching   int    `json:"watching"` // windows of other users watching, read-only
	// Side information such as the herdr summary, as last published.
	Meta json.RawMessage `json:"meta,omitempty"`
	// Counts the previews sent (see Preview); 0 if none yet.
	PreviewRev int64 `json:"preview_rev,omitempty"`
	// Reconnect state, populated while State == StateReconnecting (and final
	// failure reason/code when ended due to reconnect failure or disconnect).
	ReconnectAttempt int    `json:"reconnect_attempt,omitempty"`
	NextRetryAt      int64  `json:"next_retry_at,omitempty"`
	Reason           string `json:"reason,omitempty"`
	ReasonCode       string `json:"reason_code,omitempty"`
}

// Preview is the screen as one of the owner's windows last showed it, as
// text: for the session list, which shows it in small. It is sent by the
// browser (the gateway keeps no screen of its own) and kept in memory only.
type Preview struct {
	Cols  int      `json:"cols"`
	Lines []string `json:"lines"`
	At    int64    `json:"at"`  // unix seconds
	Rev   int64    `json:"rev"` // as PreviewRev in the list
}

type Session struct {
	ID       string
	BufEpoch string // random per-process ring-buffer incarnation; changes on restore even when ID is preserved
	OwnerID  int64
	HostID   int64
	HostName string
	Created  time.Time
	// The host configuration the session was opened with (see StartOptions).
	HostConfig string
	// What the shell runs in, as in StartOptions; TmuxSession, TmuxSessionID,
	// and DisplayName may be updated under mu when the session binds or renames.
	Persistence     string
	TmuxSession     string
	TmuxSessionID   string
	TmuxServerPID   string
	TmuxSocketPath  string
	TmuxSocket      string // configured host tmux socket (-L name or -S /abs/path; "" = default)
	TmuxPrefix      string
	HerdrSession    string
	HerdrSocketPath string
	HerdrSessionDir string
	DisplayName     string
	NoMux           bool
	Ephemeral       bool
	Observed        bool
	SourceLabel     string
	IdentityTuple   *ObservedIdentity

	client *ssh.Client
	ssh    *ssh.Session
	stdin  io.WriteCloser
	input  chan *inputItem // replaced on each connection generation; guarded by mu
	pumps  sync.WaitGroup  // kept for unit tests calling pump directly; Start/Reattach use per-generation WaitGroups

	// sizeMu puts changes of the remote terminal size in one order: it is
	// held from recording a size until it was sent, so the host always ends
	// up at the size recorded last. Taken before mu, never while holding it.
	sizeMu  sync.Mutex
	ptySize [2]int                     // cols, rows the host was last sent; under sizeMu
	roomy   [2]int                     // the size held by Roomy, or zero; under sizeMu
	winch   func(rows, cols int) error // sends a size to the host (ssh.Session.WindowChange); under mu

	mu                 sync.Mutex
	buf                *ring
	subs               map[*Sub]struct{}
	state              string
	exitCode           int
	reason             string
	reasonCode         string
	pendingCloseReason string        // if non-empty, remote exit/drop ends as StateClosed with this reason
	connGen            uint64        // increments on Start and each Reattach
	connStop           chan struct{} // closed when current transport drops or session ends
	lostHandling       bool          // guards OnLost so Wait() goroutines handle a drop once
	reconnectAttempt   int           // 1-based attempt number while StateReconnecting
	nextRetryAt        int64         // unix ms of next scheduled reconnect attempt
	disconnectedAt     time.Time     // when current reconnect cycle began
	reconnectDeadline  time.Time     // deadline after which the reaper ends a stuck reconnecting session
	cols               int
	rows               int
	sizeBy             string                 // the viewer (window) in charge of the size; "" if none, or it left
	viewers            map[string]*viewerSize // per-viewer reported size and handover priority (owner viewers only)
	sizeRank           uint64                 // monotonic order for viewer attach, input and size control
	subSeq             int                    // numbers viewers that did not name themselves
	idleSince          time.Time              // when the last viewer left; zero while viewed
	endedAt            time.Time
	title              string
	finished           chan struct{}    // closed when the session reached a final state
	grants             map[int64]*grant // users the owner let watch, read-only

	onBeforeClose          func(*Session, string, *ssh.Client) // called before closing client when ending in StateExited
	onEnd                  func(*Session)
	ends                   *sync.WaitGroup // the manager's: counts onEnd calls under way (see Manager.WaitEnds); nil in tests
	rec                    Recorder        // nil when the session is not recorded; guarded by mu, fixed before output starts
	uploads                chan struct{}   // limits concurrent file transfers on this connection
	meta                   []byte          // latest side information, replayed to new viewers
	preview                *Preview        // what a window last showed; nil until one sent it
	prevRev                int64           // previews kept so far
	winSeqs                []winSeq        // the windows that sent previews (the latest last), and their numbers for them
	alerts                 alertScanner
	onAlert                func(*Session, Alert) // from Manager.OnAlert, fixed before output starts
	alertq                 chan<- *Session       // the manager's alert queue
	spill                  func(*Session)        // the manager's overflow list, for when alertq is full
	alert                  *Alert                // waiting for the alert worker; later alerts merge into it
	queued                 bool                  // the session is in alertq
	mux                    *muxProbe             // startup mux-vs-fallback detector (non-AttachOnly tmux/herdr)
	published              bool                  // true once Manager.Start registered & published the session (under mu)
	onFallback             func(*Session)        // called asynchronously if plain fallback is detected after publish
	onFallbackTmux         func(*Session)        // called asynchronously if auto_new herdr->tmux fallback is detected after publish
	fallbackTmuxSession    string                // auto_new fallback tmux session name when starting herdr
	fallbackTmuxSocket     string                // auto_new fallback tmux socket when starting herdr
	fallbackTmuxHostConfig string                // auto_new fallback HostConfig when transitioning herdr->tmux
	lastActivity           atomic.Int64          // unix seconds of last input, output or owner attach
	fgInputSeq             atomic.Uint64         // monotonic count of browser inputs that may change the foreground program
}

// CurrentHostConfig returns the session's current HostConfig under mu.
func (s *Session) CurrentHostConfig() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.HostConfig
}

// NoteForegroundInput records a browser input frame that may change the
// foreground program (Enter, Ctrl+C, Ctrl+D, Ctrl+Z) and returns the new
// monotonic sequence number.
func (s *Session) NoteForegroundInput() uint64 {
	return s.fgInputSeq.Add(1)
}

// ForegroundInputSeq returns the latest foreground-changing input sequence
// recorded for this session.
func (s *Session) ForegroundInputSeq() uint64 {
	return s.fgInputSeq.Load()
}

// LastActivityAt returns the unix timestamp (seconds) of the last observed
// activity (output, input, or owner attach), falling back to Created.
func (s *Session) LastActivityAt() int64 {
	if v := s.lastActivity.Load(); v > 0 {
		return v
	}
	return s.Created.Unix()
}

func (s *Session) touchActivity() {
	s.lastActivity.Store(time.Now().Unix())
}

// muxProbe watches the PTY's initial output for the per-session random nonce
// marker emitted by tmuxStartCommand / tmuxNewStartCommand / herdrStartCommand.
// The marker is stripped before bytes reach the ring buffer, recorder or viewers.
//
// Detection continues past Manager.Start's initial fallbackWait (400ms) so that
// hosts with slow login profiles (.bashrc / NFS home / conda init) still get
// downgraded cleanly when their delayed fallback marker arrives. Scanning stops
// as soon as either marker is matched, or once fallbackLateWindow (time) or
// fallbackLateMaxBytes (output bytes) is reached, whichever comes first.
type muxProbe struct {
	okMarker     []byte
	fbMarker     []byte
	fbTmuxMarker []byte
	mmMarker     []byte
	hold         []byte
	done         bool
	mismatch     bool
	fbTmux       bool
	seen         int
	maxBytes     int
	deadline     time.Time
	timer        *time.Timer
	ch           chan bool
}

func newMuxProbe(nonce string, now time.Time) *muxProbe {
	if nonce == "" {
		return nil
	}
	return &muxProbe{
		okMarker:     []byte("\x1b]777;corral-mux-ok;" + nonce + "\x07"),
		fbMarker:     []byte("\x1b]777;corral-fallback;" + nonce + "\x07"),
		fbTmuxMarker: []byte("\x1b]777;corral-fallback-tmux;" + nonce + "\x07"),
		mmMarker:     []byte("\x1b]777;corral-mux-mismatch;" + nonce + "\x07"),
		maxBytes:     fallbackLateMaxBytes,
		deadline:     now.Add(fallbackLateWindow),
		ch:           make(chan bool, 1),
	}
}

func (p *muxProbe) takeTmuxFallback() bool {
	if p == nil || !p.fbTmux {
		return false
	}
	p.fbTmux = false
	return true
}

func (p *muxProbe) stopTimer() {
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
}

// filter strips the per-session mux/fallback/mismatch marker from in while
// detection is active, holding back only a trailing partial prefix of a marker
// across read boundaries. It returns the bytes to forward and whether a
// fallback marker was matched. Called with Session.mu held.
func (p *muxProbe) filter(in []byte, now time.Time) ([]byte, bool) {
	if p == nil || p.done || len(in) == 0 {
		return in, false
	}
	buf := in
	if len(p.hold) > 0 {
		buf = make([]byte, 0, len(p.hold)+len(in))
		buf = append(buf, p.hold...)
		buf = append(buf, in...)
		p.hold = nil
	}
	if idx := bytes.Index(buf, p.mmMarker); idx >= 0 {
		out := make([]byte, 0, len(buf)-len(p.mmMarker))
		out = append(out, buf[:idx]...)
		out = append(out, buf[idx+len(p.mmMarker):]...)
		p.done = true
		p.mismatch = true
		p.stopTimer()
		select {
		case p.ch <- false:
		default:
		}
		return out, false
	}
	if idx := bytes.Index(buf, p.fbTmuxMarker); idx >= 0 {
		out := make([]byte, 0, len(buf)-len(p.fbTmuxMarker))
		out = append(out, buf[:idx]...)
		out = append(out, buf[idx+len(p.fbTmuxMarker):]...)
		buf = out
		p.fbTmux = true
	}
	if idx := bytes.Index(buf, p.fbMarker); idx >= 0 {
		out := make([]byte, 0, len(buf)-len(p.fbMarker))
		out = append(out, buf[:idx]...)
		out = append(out, buf[idx+len(p.fbMarker):]...)
		p.done = true
		p.fbTmux = false
		p.stopTimer()
		select {
		case p.ch <- true:
		default:
		}
		return out, true
	}
	if idx := bytes.Index(buf, p.okMarker); idx >= 0 {
		out := make([]byte, 0, len(buf)-len(p.okMarker))
		out = append(out, buf[:idx]...)
		out = append(out, buf[idx+len(p.okMarker):]...)
		p.done = true
		p.stopTimer()
		select {
		case p.ch <- false:
		default:
		}
		return out, false
	}
	p.seen += len(in)
	if (p.maxBytes > 0 && p.seen >= p.maxBytes) || (!p.deadline.IsZero() && !now.Before(p.deadline)) {
		p.done = true
		p.stopTimer()
		select {
		case p.ch <- false:
		default:
		}
		return buf, false
	}
	// Hold back a trailing partial match of any marker (always starts with ESC).
	keep := 0
	maxPre := max(len(p.okMarker), max(len(p.fbMarker), max(len(p.fbTmuxMarker), len(p.mmMarker)))) - 1
	start := max(0, len(buf)-maxPre)
	for i := start; i < len(buf); i++ {
		if buf[i] != 0x1b {
			continue
		}
		tail := buf[i:]
		if bytes.HasPrefix(p.okMarker, tail) || bytes.HasPrefix(p.fbMarker, tail) || bytes.HasPrefix(p.fbTmuxMarker, tail) || bytes.HasPrefix(p.mmMarker, tail) {
			keep = len(tail)
			break
		}
	}
	if keep > 0 {
		p.hold = append([]byte(nil), buf[len(buf)-keep:]...)
		return buf[:len(buf)-keep], false
	}
	return buf, false
}

// finishMuxProbeLocked ends startup marker watching and flushes any held
// trailing partial bytes into the session stream. Called with Session.mu held.
func (s *Session) finishMuxProbeLocked() {
	if s.mux == nil || s.mux.done {
		return
	}
	s.mux.done = true
	s.mux.stopTimer()
	rem := s.mux.hold
	s.mux.hold = nil
	select {
	case s.mux.ch <- false:
	default:
	}
	if len(rem) > 0 {
		s.writeOutputLocked(rem)
	}
}

// expireMuxProbe runs when fallbackLateWindow elapses without a marker so any
// held trailing ESC prefix is flushed even if the remote host went silent.
func (s *Session) expireMuxProbe() {
	s.mu.Lock()
	s.finishMuxProbeLocked()
	s.mu.Unlock()
}

// writeOutputLocked records and fans out remote output bytes. Called with mu held.
func (s *Session) writeOutputLocked(p []byte) {
	if len(p) == 0 {
		return
	}
	s.touchActivity()
	off := s.buf.end()
	s.buf.write(p)
	if s.rec != nil {
		s.rec.Output(p)
	}
	s.scanTitle(p)
	if s.onAlert != nil {
		s.alerts.feed(p, s.noteAlert)
		s.queueAlert()
	}
	lostController := false
	for sub := range s.subs {
		chunk := Chunk{Offset: off, Data: append([]byte(nil), p...)}
		select {
		case sub.C <- chunk:
		default:
			// Too slow to keep up: drop it; the browser reconnects from its offset.
			if s.removeSub(sub) {
				lostController = true
			}
		}
	}
	if lostController {
		go s.handoverSize()
	}
}

// noteAlert merges an alert into the one waiting; called with mu held. A
// notification with text wins over a plain bell.
func (s *Session) noteAlert(a Alert) {
	if s.alert == nil || a.Message != "" {
		s.alert = &a
	}
}

// queueAlert hands a waiting alert to the manager's worker; called with mu
// held. A session is queued at most once, so a program ringing the bell in a
// loop costs one queue slot, not a goroutine per bell. When the queue is full
// the session goes on the manager's overflow list (also at most once), which
// the worker drains on a timer, so a last alert is not lost to a busy moment.
func (s *Session) queueAlert() {
	if s.alert == nil || s.queued || s.alertq == nil {
		return
	}
	s.queued = true
	select {
	case s.alertq <- s:
	default:
		s.spill(s)
	}
}

// takeAlert is the worker's side of the hand-off.
func (s *Session) takeAlert() *Alert {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.alert
	s.alert, s.queued = nil, false
	return a
}

// PublishMeta replaces the session's side information and offers it to every
// viewer. A viewer that has not picked up the previous value gets the newer
// one instead (state, not a log: dropping intermediate values is fine).
func (s *Session) PublishMeta(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.meta = b
	for sub := range s.subs {
		select {
		case <-sub.Meta:
		default:
		}
		select {
		case sub.Meta <- b:
		default:
		}
	}
}

// CurrentMeta returns a copy of the session's latest published side metadata.
func (s *Session) CurrentMeta() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.meta) == 0 {
		return nil
	}
	return append([]byte(nil), s.meta...)
}

// UploadSlot reserves one of the session's transfer slots.
func (s *Session) UploadSlot() (release func(), ok bool) {
	select {
	case s.uploads <- struct{}{}:
		return func() { <-s.uploads }, true
	default:
		return nil, false
	}
}

// CanonicalMuxServerKey derives a deterministic, collision-free server
// identity for a multiplexer session so multiple custom tmux/herdr sockets
// on the same host with identical session names or pane IDs never collide:
//   - herdr: "herdr:<socket_path>" (falling back to "herdr:<session_name_or_default>")
//   - tmux:  "tmux:<socket_path>:<session_id_or_name>"
func CanonicalMuxServerKey(persistence, socketPath, muxSession, tmuxSessionID, tmuxSocket string) string {
	switch persistence {
	case "herdr":
		if socketPath != "" {
			return "herdr:" + socketPath
		}
		name := muxSession
		if name == "" {
			name = "default"
		}
		return "herdr:" + name
	case "tmux":
		sock := socketPath
		if sock == "" {
			sock = tmuxSocket
		}
		sid := tmuxSessionID
		if sid == "" {
			sid = muxSession
		}
		if sock == "" && sid == "" {
			return ""
		}
		return "tmux:" + sock + ":" + sid
	case "acp":
		sid := tmuxSessionID
		if sid == "" {
			sid = muxSession
		}
		if sid == "" {
			return ""
		}
		return "acp:" + sid
	default:
		return ""
	}
}

func (s *Session) inboxServerKeyLocked() string {
	switch s.Persistence {
	case "herdr":
		sock := s.HerdrSocketPath
		if sock == "" && s.IdentityTuple != nil {
			sock = s.IdentityTuple.SocketPath
		}
		return CanonicalMuxServerKey("herdr", sock, s.HerdrSession, "", "")
	case "tmux":
		sock := s.TmuxSocketPath
		if sock == "" && s.IdentityTuple != nil {
			sock = s.IdentityTuple.SocketPath
		}
		sid := s.TmuxSessionID
		if sid == "" && s.IdentityTuple != nil {
			sid = s.IdentityTuple.SessionID
		}
		return CanonicalMuxServerKey("tmux", sock, s.TmuxSession, sid, s.TmuxSocket)
	case "acp":
		sid := ""
		if s.IdentityTuple != nil {
			sid = s.IdentityTuple.SessionID
		}
		if sid == "" {
			sid = s.TmuxSession
		}
		return CanonicalMuxServerKey("acp", "", s.TmuxSession, sid, "")
	default:
		return ""
	}
}

func (s *Session) Info() Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	own, watching := 0, 0
	for sub := range s.subs {
		if sub.watcher == 0 {
			own++
		} else {
			watching++
		}
	}
	info := Info{ID: s.ID, HostID: s.HostID, HostName: s.HostName, State: s.state, CreatedAt: s.Created.Unix(),
		Viewers: own, Watching: watching, Cols: s.cols, Rows: s.rows, Title: s.title, Recording: s.rec != nil && s.rec.Active(),
		Persistence: s.Persistence, MuxSession: s.muxSession(), NoMux: s.NoMux, Ephemeral: s.Ephemeral,
		Observed: s.Observed, SourceLabel: s.SourceLabel, InboxServerKey: s.inboxServerKeyLocked(), DisplayName: s.DisplayName,
		TmuxPrefix: s.TmuxPrefix, Meta: append(json.RawMessage(nil), s.meta...), PreviewRev: s.prevRev,
		ReconnectAttempt: s.reconnectAttempt, NextRetryAt: s.nextRetryAt, Reason: s.reason, ReasonCode: s.reasonCode}
	if s.IdentityTuple != nil {
		cp := *s.IdentityTuple
		info.IdentityTuple = &cp
	}
	if s.Persistence == "tmux" {
		info.TmuxSessionID = s.TmuxSessionID
		sock := s.TmuxSocket
		info.TmuxSocket = &sock
	}
	return info
}

// Meta returns a copy of the session's latest published side metadata.
func (s *Session) Meta() []byte {
	return s.CurrentMeta()
}

// HasRingBuffer reports whether this session allocated a terminal ring buffer.
func (s *Session) HasRingBuffer() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf != nil
}

func (s *Session) bufEndLocked() uint64 {
	if s.buf == nil {
		return 0
	}
	return s.buf.end()
}

// SetClient updates the underlying SSH client pointer safely under mu without
// closing the previous client (used by HostObserver when its shared SSH
// transport reconnects).
func (s *Session) SetClient(c *ssh.Client) {
	s.mu.Lock()
	s.client = c
	s.mu.Unlock()
}

// CurrentMuxSession returns the session's active multiplexer session name safely.
func (s *Session) CurrentMuxSession() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.muxSession()
}

// BoundTmuxID returns the bound immutable tmux #{session_id}, if known.
func (s *Session) BoundTmuxID() string { return s.CurrentTmuxSessionID() }

// BoundTmuxPID returns the bound tmux server PID, if known.
func (s *Session) BoundTmuxPID() string {
	pid, _ := s.CurrentTmuxServerIdentity()
	return pid
}

// BoundTmuxSock returns the bound tmux runtime socket path, if known.
func (s *Session) BoundTmuxSock() string {
	_, sock := s.CurrentTmuxServerIdentity()
	return sock
}

// BoundHerdrSock returns the bound herdr socket path, if known.
func (s *Session) BoundHerdrSock() string {
	sock, _ := s.CurrentHerdrIdentity()
	return sock
}

// BoundHerdrDir returns the bound herdr session directory, if known.
func (s *Session) BoundHerdrDir() string {
	_, dir := s.CurrentHerdrIdentity()
	return dir
}

type winSeq struct {
	win string
	seq int64
}

// The windows remembered per session for ordering previews.
const maxPreviewWindows = 16

// SetPreview keeps p (already checked by the caller) as the latest preview,
// unless its window already sent one after it: a window numbers its
// previews (seq), and requests can arrive out of order. Previews of
// different windows are kept in the order they arrive. It reports whether p
// was kept.
func (s *Session) SetPreview(p Preview, win string, seq int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if win != "" {
		i := slices.IndexFunc(s.winSeqs, func(w winSeq) bool { return w.win == win })
		if i >= 0 {
			if seq <= s.winSeqs[i].seq {
				return false
			}
			s.winSeqs = slices.Delete(s.winSeqs, i, i+1)
		}
		if len(s.winSeqs) >= maxPreviewWindows {
			s.winSeqs = slices.Delete(s.winSeqs, 0, 1)
		}
		s.winSeqs = append(s.winSeqs, winSeq{win, seq})
	}
	s.prevRev++
	p.At, p.Rev = time.Now().Unix(), s.prevRev
	s.preview = &p
	return true
}

// Preview returns the latest preview, or nil.
func (s *Session) Preview() *Preview {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.preview == nil {
		return nil
	}
	p := *s.preview
	return &p
}

// Client exposes the SSH connection for side channels (file upload, herdr).
func (s *Session) Client() *ssh.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

// StateEvent returns a snapshot of the session's current state and reconnect metadata.
func (s *Session) StateEvent() Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stateEventLocked()
}

func (s *Session) stateEventLocked() Event {
	return Event{
		State:       s.state,
		ExitCode:    s.exitCode,
		Reason:      s.reason,
		ReasonCode:  s.reasonCode,
		Offset:      s.bufEndLocked(),
		ConnGen:     s.connGen,
		Attempt:     s.reconnectAttempt,
		NextRetryAt: s.nextRetryAt,
	}
}

// Finished is closed when the session ends.
func (s *Session) Finished() <-chan struct{} { return s.finished }

// Snapshot is what is kept of a session (see the web package's open_tabs),
// read at once: its state, why it ended, since when no viewer of its owner
// has looked (zero while one does), when it ended, its size.
type Snapshot struct {
	State     string
	Reason    string
	IdleSince time.Time
	EndedAt   time.Time
	Cols      int
	Rows      int
}

func (s *Session) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Snapshot{State: s.state, Reason: s.reason, IdleSince: s.idleSince, EndedAt: s.endedAt, Cols: s.cols, Rows: s.rows}
}

func (s *Session) State() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// ConnGen returns the current SSH transport generation counter of the session.
func (s *Session) ConnGen() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connGen
}

// ConnStop returns a channel that closes when generation gen stops (drops or
// ends). If the session is no longer on gen or has no active stop channel, an
// already-closed channel is returned.
func (s *Session) ConnStop(gen uint64) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.connGen != gen || s.connStop == nil {
		return closedChan
	}
	return s.connStop
}

// SetReconnectDeadline records the latest time a StateReconnecting session may
// keep waiting before the manager's reaper terminates it with window_exceeded.
func (s *Session) SetReconnectDeadline(deadline time.Time) {
	s.mu.Lock()
	if s.state == StateReconnecting {
		s.reconnectDeadline = deadline
	}
	s.mu.Unlock()
}

// pump copies remote output into the ring and fans it out to viewers.
func (s *Session) pump(r io.Reader) { s.pumpWG(r, &s.pumps, 0) }

func (s *Session) pumpWG(r io.Reader, wg *sync.WaitGroup, gen uint64) {
	s.pumpStream(r, wg, gen, true)
}

// pumpStream copies one remote output stream into the ring and fans it out to
// viewers. Only the primary stdout/PTY stream passes probeMux=true: startup
// mux/fallback/mismatch markers are only emitted on stdout, so stderr must not
// share muxProbe's partial-prefix buffer or finish muxProbe early on EOF.
func (s *Session) pumpStream(r io.Reader, wg *sync.WaitGroup, gen uint64, probeMux bool) {
	defer wg.Done()
	buf := make([]byte, readChunk)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			var notifyFallback func(*Session)
			s.mu.Lock()
			if gen != 0 && (s.connGen != gen || s.state != StateRunning) {
				s.mu.Unlock()
				return
			}
			data := buf[:n]
			if probeMux && s.mux != nil && !s.mux.done {
				var fellBack bool
				data, fellBack = s.mux.filter(data, time.Now())
				if fellBack {
					first := s.Persistence != "none" || !s.NoMux
					s.Persistence = "none"
					s.TmuxSession = ""
					s.TmuxSessionID = ""
					s.TmuxServerPID = ""
					s.TmuxSocketPath = ""
					s.TmuxSocket = ""
					s.TmuxPrefix = ""
					s.HerdrSession = ""
					s.HerdrSocketPath = ""
					s.HerdrSessionDir = ""
					s.NoMux = true
					if first && s.published && s.onFallback != nil {
						notifyFallback = s.onFallback
					}
				} else if s.mux.takeTmuxFallback() && s.fallbackTmuxSession != "" {
					first := s.Persistence != "tmux"
					s.Persistence = "tmux"
					s.TmuxSession = s.fallbackTmuxSession
					s.TmuxSessionID = ""
					s.TmuxServerPID = ""
					s.TmuxSocketPath = ""
					s.TmuxSocket = s.fallbackTmuxSocket
					s.TmuxPrefix = ""
					s.HerdrSession = ""
					s.HerdrSocketPath = ""
					s.HerdrSessionDir = ""
					s.NoMux = false
					if s.fallbackTmuxHostConfig != "" {
						s.HostConfig = s.fallbackTmuxHostConfig
					}
					if first && s.published && s.onFallbackTmux != nil {
						notifyFallback = s.onFallbackTmux
					}
				}
			}
			s.writeOutputLocked(data)
			s.mu.Unlock()
			if notifyFallback != nil {
				go notifyFallback(s)
			}
		}
		if err != nil {
			if probeMux {
				s.mu.Lock()
				if gen == 0 || (s.connGen == gen && s.state == StateRunning) {
					s.finishMuxProbeLocked()
				}
				s.mu.Unlock()
			}
			return
		}
	}
}

// writer is the only goroutine that writes to the remote stdin for one
// connection generation, so a host that stops reading input blocks this
// goroutine instead of request handlers. Each connection generation owns its
// own input channel and stop channel, so an older writer can never consume
// input queued for a newer connection. Any queued or failed input that was
// previously accepted by Write/WriteFrom is reported back to viewers via
// Sub.InputRejected.
func (s *Session) writer(stdin io.WriteCloser, input <-chan *inputItem, stop <-chan struct{}) {
	rejectReason := func() string {
		if s.State() == StateReconnecting {
			return "reconnecting"
		}
		return "write_failed"
	}
	drain := func(first *inputItem, reason string) {
		var batch []*inputItem
		if first != nil && !first.reported.Swap(true) {
			batch = append(batch, first)
		}
		for {
			select {
			case rem := <-input:
				if rem != nil && !rem.reported.Swap(true) {
					batch = append(batch, rem)
				}
			default:
				goto send
			}
		}
	send:
		if len(batch) > 0 {
			s.mu.Lock()
			s.notifyRejectedItemsLocked(batch, reason)
			s.mu.Unlock()
		}
	}
	for {
		select {
		case <-s.finished:
			drain(nil, rejectReason())
			return
		case <-stop:
			drain(nil, rejectReason())
			return
		default:
		}
		select {
		case <-s.finished:
			drain(nil, rejectReason())
			return
		case <-stop:
			drain(nil, rejectReason())
			return
		case item := <-input:
			if item == nil {
				continue
			}
			select {
			case <-s.finished:
				drain(item, rejectReason())
				return
			case <-stop:
				drain(item, rejectReason())
				return
			default:
			}
			item.written.Store(true)
			n, err := stdin.Write(item.data)
			if err != nil {
				reason := rejectReason()
				if !item.reported.Swap(true) {
					rem := item.data
					if n > 0 && n < len(item.data) {
						rem = item.data[n:]
					} else if n >= len(item.data) {
						rem = nil
					}
					if len(rem) > 0 {
						s.mu.Lock()
						s.notifyInputRejectedLocked(item.from, reason, rem)
						s.mu.Unlock()
					}
				}
				drain(nil, reason)
				return
			}
		}
	}
}

func pushInputRejectedLocked(sub *Sub, rej InputRejection) {
	if sub == nil || sub.InputRejected == nil {
		return
	}
	select {
	case sub.InputRejected <- rej:
		return
	default:
	}
	select {
	case <-sub.InputRejected:
	default:
	}
	select {
	case sub.InputRejected <- rej:
	default:
	}
}

// notifyInputRejectedLocked pushes an InputRejection to the sending viewer (or
// all owner viewers when from is nil). Called with s.mu held.
func (s *Session) notifyInputRejectedLocked(from *Sub, reason string, unsent []byte) {
	if len(unsent) == 0 {
		return
	}
	preview := unsent
	if len(preview) > maxInputRejectPreview {
		preview = preview[:maxInputRejectPreview]
	}
	rej := InputRejection{
		Reason: reason,
		Unsent: append([]byte(nil), preview...),
		Bytes:  len(unsent),
	}
	if from != nil {
		delivered := false
		for sub := range s.subs {
			if sub == from || (sub.watcher == 0 && sub.viewer == from.viewer) {
				pushInputRejectedLocked(sub, rej)
				delivered = true
			}
		}
		if delivered {
			return
		}
	}
	for sub := range s.subs {
		if sub.watcher == 0 {
			pushInputRejectedLocked(sub, rej)
		}
	}
}

// notifyRejectedItemsLocked coalesces consecutive rejected items from the same
// sender into one InputRejection per sender run. Called with s.mu held.
func (s *Session) notifyRejectedItemsLocked(items []*inputItem, reason string) {
	if len(items) == 0 {
		return
	}
	var curFrom *Sub
	var curBytes []byte
	flush := func() {
		if len(curBytes) > 0 {
			s.notifyInputRejectedLocked(curFrom, reason, curBytes)
			curBytes = nil
		}
	}
	for i, it := range items {
		if it == nil || len(it.data) == 0 {
			continue
		}
		if i > 0 && len(curBytes) > 0 && it.from != curFrom {
			flush()
		}
		curFrom = it.from
		curBytes = append(curBytes, it.data...)
	}
	flush()
}

// drainInputQueueLocked drains any queued items from in and notifies viewers
// that they were not sent. Called with s.mu held.
func (s *Session) drainInputQueueLocked(in <-chan *inputItem, reason string) {
	if in == nil {
		return
	}
	var batch []*inputItem
	for {
		select {
		case item := <-in:
			if item != nil && !item.reported.Swap(true) {
				batch = append(batch, item)
			}
		default:
			if len(batch) > 0 {
				s.notifyRejectedItemsLocked(batch, reason)
			}
			return
		}
	}
}

// Attach registers a viewer. It returns the output the viewer is missing and
// whether that output is a full replay (the viewer must clear its screen first).
func (s *Session) Attach(fromOffset uint64, haveOffset bool) (sub *Sub, backlog []byte, start uint64, reset bool, ev *Event, err error) {
	return s.AttachAs("", fromOffset, haveOffset)
}

// Subscribe is an alias for Attach. Calling it on an Observed session returns
// ErrObservedSession.
func (s *Session) Subscribe(fromOffset uint64, haveOffset bool) (sub *Sub, backlog []byte, start uint64, reset bool, ev *Event, err error) {
	return s.Attach(fromOffset, haveOffset)
}

// AttachAs is Attach for the browser window named viewer (the same name on
// each of its connections); "" stands for a viewer of its own.
func (s *Session) AttachAs(viewer string, fromOffset uint64, haveOffset bool) (sub *Sub, backlog []byte, start uint64, reset bool, ev *Event, err error) {
	return s.attach(viewer, 0, fromOffset, haveOffset)
}

// AttachWatcher is Attach for a user the owner let watch. Such a viewer
// never sets the size and does not keep the session from detaching; the
// caller passes it no input. It fails once the user may no longer watch.
func (s *Session) AttachWatcher(user int64, fromOffset uint64, haveOffset bool) (sub *Sub, backlog []byte, start uint64, reset bool, ev *Event, err error) {
	return s.attach("", user, fromOffset, haveOffset)
}

func (s *Session) attach(viewer string, watcher int64, fromOffset uint64, haveOffset bool) (sub *Sub, backlog []byte, start uint64, reset bool, ev *Event, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Observed || s.buf == nil {
		return nil, nil, 0, false, nil, ErrObservedSession
	}
	var g *grant
	if watcher != 0 {
		if g = s.grants[watcher]; g == nil {
			return nil, nil, 0, false, nil, ErrNotFound
		}
	}
	// Watchers have room of their own: they never crowd out the owner.
	if IsActiveState(s.state) {
		n := 0
		for x := range s.subs {
			if (x.watcher != 0) == (watcher != 0) {
				n++
			}
		}
		if (watcher == 0 && n >= maxViewers) || (watcher != 0 && n >= maxWatchers) {
			return nil, nil, 0, false, nil, ErrTooManyViewers
		}
	}
	if haveOffset {
		if b, ok := s.buf.since(fromOffset); ok {
			backlog, start = b, fromOffset
		} else {
			reset = true
		}
	} else {
		reset = true
	}
	var prelude []byte
	if reset {
		backlog, start, prelude = s.buf.all()
	}
	if viewer == "" {
		s.subSeq++
		viewer = "#" + strconv.Itoa(s.subSeq) // cannot clash with a named one (see the web layer)
	}
	sub = &Sub{C: make(chan Chunk, subBuffer), Events: make(chan Event, 4), InputRejected: make(chan InputRejection, 16), Meta: make(chan []byte, 1), Size: make(chan SizeNote, 1), done: make(chan struct{}), viewer: viewer, watcher: watcher, leave: g, InitEvent: s.stateEventLocked(), Prelude: prelude}
	if g != nil {
		sub.first = !g.watched
		g.watched = true
	}
	sub.Size <- SizeNote{Cols: s.cols, Rows: s.rows, Own: s.sizeBy == viewer}
	if s.meta != nil {
		sub.Meta <- s.meta
	}
	if !IsActiveState(s.state) {
		e := s.stateEventLocked()
		ev = &e
		sub.close()
		return
	}
	s.subs[sub] = struct{}{}
	if watcher == 0 {
		v := s.viewerInfo(viewer)
		s.sizeRank++
		v.attachSeq = s.sizeRank
		s.idleSince = time.Time{}
		s.touchActivity()
	}
	return
}

// Grant lets a user watch the session, read-only.
func (s *Session) Grant(user int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.grants == nil {
		s.grants = map[int64]*grant{}
	}
	if s.grants[user] == nil {
		s.grants[user] = &grant{done: make(chan struct{})}
	}
}

// Revoke ends a user's leave to watch, and closes what they have open.
func (s *Session) Revoke(user int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.grants[user]; g != nil {
		close(g.done)
		delete(s.grants, user)
	}
	for sub := range s.subs {
		if sub.watcher == user {
			s.removeSub(sub)
		}
	}
}

// Granted reports whether the user may watch.
func (s *Session) Granted(user int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grants[user] != nil
}

// Watchers lists the users who may watch, with how many windows each has
// open on the session.
func (s *Session) Watchers() map[int64]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[int64]int, len(s.grants))
	for u := range s.grants {
		out[u] = 0
	}
	for sub := range s.subs {
		if sub.watcher != 0 {
			out[sub.watcher]++
		}
	}
	return out
}

type viewerSize struct {
	cols, rows     int
	lastControlSeq uint64
	lastInputSeq   uint64
	attachSeq      uint64
}

func (s *Session) viewerInfo(viewer string) *viewerSize {
	if s.viewers == nil {
		s.viewers = map[string]*viewerSize{}
	}
	v := s.viewers[viewer]
	if v == nil {
		v = &viewerSize{}
		s.viewers[viewer] = v
	}
	return v
}

// NoteInput records that viewer sub produced user input, used to pick the next
// size controller when the current controller disconnects.
func (s *Session) NoteInput(sub *Sub) {
	if sub == nil || sub.watcher != 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.subs[sub]; !ok {
		return
	}
	v := s.viewerInfo(sub.viewer)
	s.sizeRank++
	v.lastInputSeq = s.sizeRank
}

func (s *Session) Detach(sub *Sub) {
	if sub == nil {
		return
	}
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	s.mu.Lock()
	if _, ok := s.subs[sub]; !ok {
		s.mu.Unlock()
		return
	}
	lostController := s.removeSub(sub)
	var cols, rows int
	var shouldSend bool
	if lostController {
		cols, rows, shouldSend = s.handoverSizeLocked()
	}
	s.mu.Unlock()
	if shouldSend && s.roomy == ([2]int{}) && s.ptySize != [2]int{cols, rows} {
		_ = s.sendSize(cols, rows)
	}
}

// removeSub ends a viewer's subscription; called with mu held. Returns true if
// sub was the last connection of the active size controller.
func (s *Session) removeSub(sub *Sub) bool {
	delete(s.subs, sub)
	sub.close()
	// Detached once none of the owner's viewers is left (watchers do not count).
	if sub.watcher == 0 && s.idleSince.IsZero() {
		owned := false
		for other := range s.subs {
			owned = owned || other.watcher == 0
		}
		if !owned {
			s.idleSince = time.Now()
		}
	}
	stillConnected := false
	for other := range s.subs {
		if other.viewer == sub.viewer && other.watcher == 0 {
			stillConnected = true
			break
		}
	}
	if !stillConnected && sub.watcher == 0 {
		delete(s.viewers, sub.viewer)
	}
	if s.sizeBy != sub.viewer {
		return false
	}
	if stillConnected {
		return false
	}
	s.sizeBy = ""
	return true
}

// handoverSize hands size control to the most recently active remaining owner
// viewer when no controller is active (used after slow-viewer drop under mu).
func (s *Session) handoverSize() {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	s.mu.Lock()
	cols, rows, shouldSend := s.handoverSizeLocked()
	s.mu.Unlock()
	if shouldSend && s.roomy == ([2]int{}) && s.ptySize != [2]int{cols, rows} {
		_ = s.sendSize(cols, rows)
	}
}

// handoverSizeLocked transfers size control to the remaining owner viewer that
// most recently controlled the size or produced input (falling back to a
// remaining viewer with a known size, then most recently attached) and updates
// s.cols/s.rows/s.sizeBy and notifies all remaining viewers. Called with sizeMu
// and mu held.
func (s *Session) handoverSizeLocked() (cols, rows int, shouldSend bool) {
	if s.sizeBy != "" {
		return 0, 0, false
	}
	bestViewer := ""
	var bestActive uint64
	var bestHasSize bool
	var bestAttach uint64
	seen := map[string]struct{}{}
	for sub := range s.subs {
		if sub.watcher != 0 {
			continue
		}
		if _, dup := seen[sub.viewer]; dup {
			continue
		}
		seen[sub.viewer] = struct{}{}
		var active, attach uint64
		var hasSize bool
		if v := s.viewers[sub.viewer]; v != nil {
			active = max(v.lastControlSeq, v.lastInputSeq)
			attach = v.attachSeq
			hasSize = v.cols >= 2 && v.rows >= 1 && v.cols <= maxCols && v.rows <= maxRows
		}
		better := false
		switch {
		case bestViewer == "":
			better = true
		case active != bestActive:
			better = active > bestActive
		case hasSize != bestHasSize:
			better = hasSize
		case attach != bestAttach:
			better = attach > bestAttach
		default:
			better = sub.viewer < bestViewer
		}
		if better {
			bestViewer, bestActive, bestHasSize, bestAttach = sub.viewer, active, hasSize, attach
		}
	}
	if bestViewer == "" {
		return 0, 0, false
	}
	nextCols, nextRows := s.cols, s.rows
	if v := s.viewers[bestViewer]; v != nil && v.cols >= 2 && v.rows >= 1 && v.cols <= maxCols && v.rows <= maxRows {
		nextCols, nextRows = v.cols, v.rows
	}
	s.cols, s.rows, s.sizeBy = nextCols, nextRows, bestViewer
	v := s.viewerInfo(bestViewer)
	s.sizeRank++
	v.lastControlSeq = s.sizeRank
	s.broadcastSizeLocked(nil, true)
	return nextCols, nextRows, s.state == StateRunning && s.winch != nil
}

func (s *Session) broadcastSizeLocked(from *Sub, changed bool) {
	for sub := range s.subs {
		if !changed && sub != from {
			continue
		}
		note := SizeNote{Cols: s.cols, Rows: s.rows, Own: s.sizeBy != "" && sub.viewer == s.sizeBy, Ack: sub.ack}
		select {
		case <-sub.Size:
		default:
		}
		select {
		case sub.Size <- note:
		default:
		}
	}
}

// Write queues input for the currently active connection generation. When the
// host is slow to read, it waits (which pauses reading from the browser, i.e.
// back-pressure) for up to inputWait, then fails loudly: silently dropping
// keystrokes could turn a command into another.
//
// An entire Write call belongs to a single connection generation pinned at the
// start of the call; if the generation changes mid-message, the remaining bytes
// are not written to the new generation.
func (s *Session) Write(ctx context.Context, p []byte) error {
	_, err := s.WriteFrom(ctx, nil, 0, p)
	return err
}

// WriteFrom queues p as a single message bound to one SSH connection
// generation. When expectedGen > 0 and s.connGen != expectedGen, p is rejected
// immediately with ErrStaleGeneration. Otherwise the generation active at the
// start of WriteFrom is pinned for every 32 KiB chunk; if the generation
// changes or the transport drops before all chunks are queued, WriteFrom stops
// and returns (sent, err) so the caller knows the exact unsent suffix p[sent:].
func (s *Session) WriteFrom(ctx context.Context, from *Sub, expectedGen uint64, p []byte) (int, error) {
	s.mu.Lock()
	if s.Observed {
		s.mu.Unlock()
		return 0, ErrObservedSession
	}
	if s.state == StateReconnecting {
		s.mu.Unlock()
		return 0, ErrReconnecting
	}
	if s.state != StateRunning || s.input == nil {
		s.mu.Unlock()
		return 0, ErrClosed
	}
	if expectedGen != 0 && s.connGen != expectedGen {
		s.mu.Unlock()
		return 0, ErrStaleGeneration
	}
	pinnedGen := s.connGen
	in, stop := s.input, s.connStop
	s.mu.Unlock()

	if len(p) == 0 {
		return 0, nil
	}

	classifyStop := func() error {
		s.mu.Lock()
		st, gen := s.state, s.connGen
		s.mu.Unlock()
		if st == StateReconnecting {
			return ErrReconnecting
		}
		if st == StateRunning && gen != pinnedGen {
			return ErrStaleGeneration
		}
		return ErrClosed
	}

	sent := 0
	for sent < len(p) {
		n := min(len(p)-sent, inputChunk)
		item := &inputItem{
			data: append([]byte(nil), p[sent:sent+n]...),
			from: from,
		}

		s.mu.Lock()
		if s.connGen != pinnedGen || s.state != StateRunning || s.input != in {
			st, gen := s.state, s.connGen
			s.mu.Unlock()
			if st == StateReconnecting {
				return sent, ErrReconnecting
			}
			if st == StateRunning && gen != pinnedGen {
				return sent, ErrStaleGeneration
			}
			return sent, ErrClosed
		}
		select {
		case in <- item:
			s.mu.Unlock()
			s.touchActivity()
			sent += n
			continue
		default:
		}
		s.mu.Unlock()

		t := time.NewTimer(inputWait)
		select {
		case in <- item:
			t.Stop()
			// If this generation stopped concurrently before the writer began
			// writing item, mark it reported and fail so the caller gets the
			// exact unsent remainder without double notification.
			if stop != nil {
				select {
				case <-stop:
					if !item.written.Load() {
						item.reported.Store(true)
						return sent, classifyStop()
					}
				default:
				}
			}
			s.touchActivity()
		case <-stop:
			t.Stop()
			return sent, classifyStop()
		case <-s.finished:
			t.Stop()
			return sent, ErrClosed
		case <-ctx.Done():
			t.Stop()
			return sent, ctx.Err()
		case <-t.C:
			return sent, ErrInputBusy
		}
		sent += n
	}
	return sent, nil
}

// Resize records a size set by no particular viewer (see ResizeFrom).
func (s *Session) Resize(cols, rows int) error { return s.ResizeFrom(nil, 0, true, cols, rows) }

const maxCols, maxRows = 1000, 500 // the largest size accepted

// ResizeFrom handles request number seq of viewer from: its size. With take
// (the user acted in that viewer) the size is taken over; without (its
// window changed size) it applies only while that viewer set the size, or
// nobody did. The size is sent to the host and every viewer hears of a change
// of size or of the viewer that set it; the asking viewer always hears back,
// so it knows its request was handled and whether it is the one in charge.
// An invalid size changes nothing, but is answered like any request.
func (s *Session) ResizeFrom(from *Sub, seq int64, take bool, cols, rows int) error {
	if s.Observed {
		return ErrObservedSession
	}
	valid := cols >= 2 && rows >= 1 && cols <= maxCols && rows <= maxRows
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	s.mu.Lock()
	by := ""
	if from != nil {
		if _, ok := s.subs[from]; !ok { // it left while this request waited
			s.mu.Unlock()
			return nil
		}
		if seq > from.ack {
			from.ack = seq
		}
		by = from.viewer
		if valid && from.watcher == 0 {
			v := s.viewerInfo(by)
			v.cols, v.rows = cols, rows
		}
	}
	setter := by
	if !valid || (from != nil && from.watcher != 0) || (!take && s.sizeBy != "" && s.sizeBy != by) {
		cols, rows, setter = s.cols, s.rows, s.sizeBy // the size stays as it is
	} else if from != nil && from.watcher == 0 && (s.sizeBy != by || take) {
		v := s.viewerInfo(by)
		s.sizeRank++
		v.lastControlSeq = s.sizeRank
	}
	changed := s.cols != cols || s.rows != rows || s.sizeBy != setter
	s.cols, s.rows, s.sizeBy = cols, rows, setter
	running := s.state == StateRunning && s.winch != nil
	s.broadcastSizeLocked(from, changed)
	s.mu.Unlock()
	if !valid {
		return errors.New("invalid size")
	}
	// Compared with what the host was sent, not with what was recorded: a
	// size whose sending failed is sent again when it is reported again.
	// (Held larger for a while: recorded, and sent once that is over.)
	if !running || s.roomy != ([2]int{}) || s.ptySize == [2]int{cols, rows} {
		return nil
	}
	return s.sendSize(cols, rows)
}

// Roomy has the host's terminal at least cols by rows for a while, the size
// the viewers set and are told staying what it is: for a screen read off
// the host that a narrow terminal breaks up (Claude Code's model picker on
// a phone's 47 columns loses its keys line, and rows with it). back puts
// the host at the viewers' size as it is by then — one set meanwhile is
// recorded and only sent then. ok is false, and nothing was done, where it
// is already that large, another holds it, or the size could not be sent.
func (s *Session) Roomy(cols, rows int) (back func(), ok bool) {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	s.mu.Lock()
	c, r, running := s.cols, s.rows, s.state == StateRunning
	s.mu.Unlock()
	if !running || s.roomy != ([2]int{}) || (c >= cols && r >= rows) {
		return func() {}, false
	}
	want := [2]int{max(c, cols), max(r, rows)}
	if err := s.sendSize(want[0], want[1]); err != nil {
		return func() {}, false
	}
	s.roomy = want
	var once sync.Once
	return func() {
		once.Do(func() {
			s.sizeMu.Lock()
			defer s.sizeMu.Unlock()
			s.roomy = [2]int{}
			s.mu.Lock()
			c, r, running := s.cols, s.rows, s.state == StateRunning
			s.mu.Unlock()
			if running && s.ptySize != [2]int{c, r} {
				_ = s.sendSize(c, r)
			}
		})
	}, true
}

// Size is the terminal size the viewers set.
func (s *Session) Size() (cols, rows int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cols, s.rows
}

// sendSize sends a size to the host; called with sizeMu held.
func (s *Session) sendSize(cols, rows int) error {
	s.mu.Lock()
	winch := s.winch
	running := s.state == StateRunning
	s.mu.Unlock()
	if !running || winch == nil {
		return nil
	}
	// Recorded before the host hears of it, so output drawn at the new size
	// comes after the size in the recording; put back if it was not sent.
	s.recordSize(cols, rows)
	if err := winch(rows, cols); err != nil {
		s.recordSize(s.ptySize[0], s.ptySize[1])
		return err
	}
	s.ptySize = [2]int{cols, rows}
	return nil
}

// recordSize notes a size in the recording, in order with output (both
// under mu).
func (s *Session) recordSize(cols, rows int) {
	s.mu.Lock()
	if s.rec != nil {
		s.rec.Resize(cols, rows)
	}
	s.mu.Unlock()
}

// Redraw nudges full-screen programs (tmux, vim) to repaint by briefly changing
// the window size. Used after a full replay, whose head may be incomplete.
// It holds the size for its whole run, so a resize asked for meanwhile is
// applied after it and is never undone by it.
func (s *Session) Redraw() {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	s.mu.Lock()
	cols, rows, running := s.cols, s.rows, s.state == StateRunning
	s.mu.Unlock()
	if !running || cols < 3 || s.roomy != ([2]int{}) { // (held larger: not shrunk under what reads it)
		return
	}
	_ = s.sendSize(cols-1, rows)
	time.Sleep(60 * time.Millisecond)
	_ = s.sendSize(cols, rows)
}

// pushEventLocked delivers ev to sub.Events without blocking. Final events
// displace queued non-final events so terminal closure is never dropped behind
// reconnect progress ticks. Called with s.mu held.
func pushEventLocked(sub *Sub, ev Event, final bool) {
	if final {
		for {
			select {
			case <-sub.Events:
			default:
				goto send
			}
		}
	}
send:
	select {
	case sub.Events <- ev:
		return
	default:
	}
	select {
	case <-sub.Events:
	default:
	}
	select {
	case sub.Events <- ev:
	default:
	}
}

func (s *Session) broadcastEventLocked(ev Event, final bool) {
	for sub := range s.subs {
		pushEventLocked(sub, ev, final)
		if final {
			sub.close()
		}
	}
}

// beginLost claims drop handling for connGen once. If pendingCloseReason was
// already set, it ends the session in StateClosed and returns false.
func (s *Session) beginLost(gen uint64) bool {
	s.mu.Lock()
	if s.state != StateRunning || (gen != 0 && s.connGen != gen) || s.lostHandling {
		s.mu.Unlock()
		return false
	}
	if s.pendingCloseReason != "" {
		reason := s.pendingCloseReason
		s.mu.Unlock()
		s.endForGen(gen, StateClosed, 0, reason, "")
		return false
	}
	s.lostHandling = true
	s.mu.Unlock()
	return true
}

// EnterReconnecting moves a running session whose transport dropped into
// StateReconnecting, keeping viewers subscribed, the ring buffer intact, and
// the old (closed) SSH client pointer in place until Reattach swaps in a new
// one so concurrent side-channel callers receive clean transport errors instead
// of a nil pointer.
//
// Returns false without invoking callbacks if the session was already closed,
// transitioned, or has a pendingCloseReason (the caller or Manager.handleLost
// finishes ending it outside any caller-held locks).
func (s *Session) EnterReconnecting(disconnectedAt time.Time, attempt int, nextRetryAt int64) bool {
	s.mu.Lock()
	if s.state != StateRunning || s.pendingCloseReason != "" {
		s.mu.Unlock()
		return false
	}
	s.state = StateReconnecting
	s.disconnectedAt = disconnectedAt
	s.reconnectDeadline = time.Time{}
	s.reconnectAttempt = attempt
	s.nextRetryAt = nextRetryAt
	s.reason = "connection lost"
	s.reasonCode = ""
	s.finishMuxProbeLocked()
	// Retain s.client pointing at the closed transport until Reattach replaces
	// it atomically so side-channel callers never observe a nil *ssh.Client.
	oldClient, oldSSH, oldInput := s.client, s.ssh, s.input
	s.ssh, s.stdin, s.input, s.winch = nil, nil, nil, nil
	if s.connStop != nil {
		close(s.connStop)
		s.connStop = nil
	}
	s.drainInputQueueLocked(oldInput, "reconnecting")
	ev := Event{
		State:       StateReconnecting,
		Reason:      s.reason,
		Offset:      s.buf.end(),
		ConnGen:     s.connGen,
		Attempt:     attempt,
		NextRetryAt: nextRetryAt,
	}
	s.broadcastEventLocked(ev, false)
	s.mu.Unlock()
	if oldClient != nil {
		sshx.SetBusyObserver(oldClient, nil)
		oldClient.Close()
	}
	if oldSSH != nil {
		oldSSH.Close()
	}
	return true
}

// UpdateReconnect updates the attempt number and next retry timestamp while in
// StateReconnecting and notifies subscribed viewers.
func (s *Session) UpdateReconnect(attempt int, nextRetryAt int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StateReconnecting {
		return false
	}
	s.reconnectAttempt = attempt
	s.nextRetryAt = nextRetryAt
	ev := Event{
		State:       StateReconnecting,
		Reason:      s.reason,
		Offset:      s.buf.end(),
		ConnGen:     s.connGen,
		Attempt:     attempt,
		NextRetryAt: nextRetryAt,
	}
	s.broadcastEventLocked(ev, false)
	return true
}

// FailLost terminates a live session in StateLost with an explicit reason and
// machine-readable reason code (used e.g. when a tmux session cannot enter
// automatic reconnect because its remote identity was never bound).
func (s *Session) FailLost(reason, reasonCode string) bool {
	return s.endForGen(s.ConnGen(), StateLost, -1, reason, reasonCode)
}

// FailReconnect terminates a reconnecting session in StateLost with an explicit
// reason and machine-readable reason code. Returns true only if this call
// transitioned the session from StateReconnecting to StateLost.
func (s *Session) FailReconnect(reason, reasonCode string) bool {
	return s.FailReconnectForGen(0, reason, reasonCode)
}

// FailReconnectForGen is FailReconnect scoped to connection generation gen (0
// matches any generation). Returns true only if this call transitioned the
// session from StateReconnecting to StateLost (false if already closed, running,
// on a newer generation, or superseded by pendingCloseReason).
func (s *Session) FailReconnectForGen(gen uint64, reason, reasonCode string) bool {
	return s.endWithOptions(gen, true, StateLost, -1, reason, reasonCode)
}

// end moves the session to a final state once and tells every viewer. When the
// remote side ended on its own, the caller waits for the output pumps first so
// the final event follows the last byte.
func (s *Session) end(state string, code int, reason string) {
	s.endForGen(0, state, code, reason, "")
}

func (s *Session) endForGen(gen uint64, state string, code int, reason, reasonCode string) bool {
	return s.endWithOptions(gen, false, state, code, reason, reasonCode)
}

func (s *Session) endWithOptions(gen uint64, onlyReconnecting bool, state string, code int, reason, reasonCode string) bool {
	s.mu.Lock()
	if !IsActiveState(s.state) {
		s.mu.Unlock()
		return false
	}
	if onlyReconnecting && s.state != StateReconnecting {
		s.mu.Unlock()
		return false
	}
	if gen != 0 && s.connGen != gen {
		s.mu.Unlock()
		return false
	}
	superseded := false
	if state != StateClosed && s.pendingCloseReason != "" {
		state, code, reason, reasonCode = StateClosed, 0, s.pendingCloseReason, ""
		superseded = true
	}
	s.state, s.exitCode, s.reason, s.reasonCode, s.endedAt = state, code, reason, reasonCode, time.Now()
	s.reconnectAttempt = 0
	s.nextRetryAt = 0
	s.reconnectDeadline = time.Time{}
	s.finishMuxProbeLocked()
	// Keep s.client non-nil (closed below) so concurrent side-channel callers
	// never observe a nil *ssh.Client while the session is tearing down.
	oldClient, oldSSH, oldInput := s.client, s.ssh, s.input
	s.ssh, s.stdin, s.input, s.winch = nil, nil, nil, nil
	if s.connStop != nil {
		close(s.connStop)
		s.connStop = nil
	}
	if state == StateLost {
		s.drainInputQueueLocked(oldInput, "write_failed")
	}
	// (Counted where the final state is set: one who sees it ended knows its
	// onEnd is counted, done or under way.)
	ends := s.onEnd != nil && s.ends != nil
	if ends {
		s.ends.Add(1)
	}
	ev := Event{State: state, ExitCode: code, Reason: reason, ReasonCode: reasonCode, Offset: s.bufEndLocked(), ConnGen: s.connGen}
	s.broadcastEventLocked(ev, true)
	s.subs = map[*Sub]struct{}{}
	if s.rec != nil {
		s.rec.Close() // output after this point reaches nobody
	}
	observed := s.Observed
	s.mu.Unlock()
	// Before closing s.finished (which triggers watcher teardown) and closing the
	// SSH client on a clean remote exit (StateExited), give the gateway a brief
	// chance to inspect live tmux panes and read any session-owned exit-status
	// token files over the still-open transport.
	if !observed && state == StateExited && oldClient != nil && s.onBeforeClose != nil {
		s.onBeforeClose(s, state, oldClient)
	}
	close(s.finished)
	// The connection first: closing it cannot block, and it makes the channel
	// close below fail fast instead of waiting on a stalled transport.
	// Observed sessions borrow a shared HostObserver client and must never close it.
	if !observed && oldClient != nil {
		sshx.SetBusyObserver(oldClient, nil)
		oldClient.Close()
	}
	if oldSSH != nil {
		oldSSH.Close()
	}
	if s.onEnd != nil {
		s.onEnd(s)
	}
	if ends {
		s.ends.Done()
	}
	return !superseded
}

func (s *Session) Close(reason string) { s.end(StateClosed, 0, reason) }

// SetPendingCloseReason records an intentional close reason before waiting for
// a remote stop command to terminate the session. If the remote process exits
// or the SSH connection drops before Close is called, the session ends in
// StateClosed with this reason instead of StateExited/StateLost. Explicit Close
// calls (such as gateway shutdown) keep their own reason.
func (s *Session) SetPendingCloseReason(reason string) {
	if reason == "" {
		return
	}
	s.mu.Lock()
	if IsActiveState(s.state) && s.pendingCloseReason == "" {
		s.pendingCloseReason = reason
	}
	s.mu.Unlock()
}

// waitPumps waits (briefly) for remaining output to be read after the remote
// program exited.
func waitPumps(wg *sync.WaitGroup, limit time.Duration) {
	if wg == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(limit):
	}
}

// scanTitle picks up OSC 0/2 window titles so the session list can show what is
// running. It only looks within a single chunk, which is enough for titles.
func (s *Session) scanTitle(p []byte) {
	for i := 0; i+3 < len(p); i++ {
		if p[i] != 0x1b || p[i+1] != ']' || (p[i+2] != '0' && p[i+2] != '2') || p[i+3] != ';' {
			continue
		}
		j := i + 4
		for j < len(p) && p[j] != 0x07 && !(p[j] == 0x1b && j+1 < len(p) && p[j+1] == '\\') {
			j++
		}
		if j < len(p) && j-(i+4) <= 200 {
			s.title = string(p[i+4 : j])
		}
		i = j
	}
}

// CurrentPersistence returns the session's active persistence mode ("none",
// "tmux", or "herdr") safely under mu.
func (s *Session) CurrentPersistence() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Persistence
}

// SetPersistence updates the session's active persistence mode safely under mu.
func (s *Session) SetPersistence(p string) {
	s.mu.Lock()
	s.Persistence = p
	s.mu.Unlock()
}

// CurrentNoMux reports whether the session fell back to (or was opened as) a
// plain shell because tmux/herdr is unavailable on the host.
func (s *Session) CurrentNoMux() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.NoMux
}

// CurrentHerdrSession returns the session's active herdr session name safely.
func (s *Session) CurrentHerdrSession() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.HerdrSession
}

// CurrentHerdrIdentity returns the bound herdr socket path and session directory, if known.
func (s *Session) CurrentHerdrIdentity() (socketPath, sessionDir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.HerdrSocketPath, s.HerdrSessionDir
}

// SetHerdrIdentity CAS-binds the herdr session's socket path and session
// directory. Already-bound non-empty fields are never overwritten with a
// different value; returns true if the identity matches.
func (s *Session) SetHerdrIdentity(socketPath, sessionDir string) bool {
	if socketPath == "" && sessionDir == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.HerdrSocketPath != "" && socketPath != "" && s.HerdrSocketPath != socketPath {
		return false
	}
	if s.HerdrSessionDir != "" && sessionDir != "" && s.HerdrSessionDir != sessionDir {
		return false
	}
	if socketPath != "" {
		s.HerdrSocketPath = socketPath
	}
	if sessionDir != "" {
		s.HerdrSessionDir = sessionDir
	}
	return true
}

// MuxSnapshot returns the persistence mode and the mux session it is attached
// to, read under one lock, so a late plain-shell fallback cannot fall between
// the two reads (a herdr mode with the name already cleared).
func (s *Session) MuxSnapshot() (persistence, muxName string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Persistence, s.muxSession()
}

// StillMux reports whether the session is still in persistence mode p and
// attached to mux session name; checked again right before a destructive
// action on the host.
func (s *Session) StillMux(p, name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Persistence == p && s.muxSession() == name
}

// muxSession is the tmux or herdr session the shell is attached to; called with mu held.
func (s *Session) muxSession() string {
	switch s.Persistence {
	case "tmux":
		return s.TmuxSession
	case "herdr":
		return s.HerdrSession
	case "acp":
		return "acp"
	}
	return ""
}

// CurrentTmuxSession returns the session's current tmux session name safely.
func (s *Session) CurrentTmuxSession() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.TmuxSession
}

// SetTmuxSession updates the session's tmux session name after a remote rename.
func (s *Session) SetTmuxSession(name string) {
	s.mu.Lock()
	s.TmuxSession = name
	s.mu.Unlock()
}

// CurrentTmuxSessionID returns the bound tmux session ID (e.g. "$0"), if known.
func (s *Session) CurrentTmuxSessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.TmuxSessionID
}

// SetTmuxSessionID records tmux's immutable session ID (e.g. "$0") for this
// session only if no ID is bound yet. It never replaces an already-bound ID
// and reports whether the session is now bound to id.
func (s *Session) SetTmuxSessionID(id string) bool {
	return s.SetTmuxIdentity(id, "", "")
}

// CurrentTmuxSocket returns the configured host tmux socket (-L name or -S path), or "".
func (s *Session) CurrentTmuxSocket() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.TmuxSocket
}

// CurrentTmuxServerIdentity returns the bound tmux server PID and socket path,
// if known.
func (s *Session) CurrentTmuxServerIdentity() (serverPID, socketPath string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.TmuxServerPID, s.TmuxSocketPath
}

// SetTmuxIdentity CAS-binds the tmux session ID and server identity (server PID
// and socket path) atomically. Already-bound non-empty fields are never silently
// overwritten with a different value; returns true if the session matches id
// (and serverPID when both are non-empty).
func (s *Session) SetTmuxIdentity(id, serverPID, socketPath string) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.TmuxSessionID != "" && s.TmuxSessionID != id {
		return false
	}
	if s.TmuxServerPID != "" && serverPID != "" && s.TmuxServerPID != serverPID {
		return false
	}
	if s.TmuxSocketPath != "" && socketPath != "" && s.TmuxSocketPath != socketPath {
		return false
	}
	s.TmuxSessionID = id
	if serverPID != "" {
		s.TmuxServerPID = serverPID
	}
	if socketPath != "" {
		s.TmuxSocketPath = socketPath
	}
	return true
}

// ClearTmuxIdentity resets the bound tmux session ID and server identity after
// a tmux server restart so stale $N bindings cannot be reused on a new server.
func (s *Session) ClearTmuxIdentity() {
	s.mu.Lock()
	s.TmuxSessionID = ""
	s.TmuxServerPID = ""
	s.TmuxSocketPath = ""
	s.mu.Unlock()
}

// CurrentTmuxPrefix returns the detected tmux prefix key (e.g. "C-a"), or "".
func (s *Session) CurrentTmuxPrefix() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.TmuxPrefix
}

// SetTmuxPrefix records the validated tmux prefix key for this session.
func (s *Session) SetTmuxPrefix(prefix string) {
	s.mu.Lock()
	s.TmuxPrefix = prefix
	s.mu.Unlock()
}

// CurrentDisplayName returns the session's Corral display name override, if any.
func (s *Session) CurrentDisplayName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.DisplayName
}

// SetDisplayName updates the session's Corral display name override.
func (s *Session) SetDisplayName(name string) {
	s.mu.Lock()
	s.DisplayName = name
	s.mu.Unlock()
}
