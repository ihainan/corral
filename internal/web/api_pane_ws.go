package web

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/sshx"
)

const (
	paneOutWindow     = 4 << 20  // 4 MiB max unacked output bytes to xterm
	maxPaneHubViewers = 8        // max concurrent WebSocket viewers sharing one live pane attach
	paneHubReplayCap  = 64 << 10 // 64 KiB recent output replay ring for late-joining viewers
	paneViewerQueue   = 256      // bounded per-viewer outbound message queue
)

var (
	paneSetupTimeout = 10 * time.Second
	// paneSlotWait bounds how long an interactive single-pane live terminal queues
	// for a slot in the per-connection SSH session ledger before reporting busy.
	paneSlotWait = 2 * time.Second
)

// RFC 4254 Section 6.2.
type panePTYRequestMsg struct {
	Term     string
	Columns  uint32
	Rows     uint32
	Width    uint32
	Height   uint32
	Modelist string
}

// RFC 4254 Section 6.7.
type paneWindowChangeMsg struct {
	Columns uint32
	Rows    uint32
	Width   uint32
	Height  uint32
}

// paneSSHSignals matches golang.org/x/crypto/ssh's RFC 4254 signal-to-number
// table so exit-signal maps to 128 + signal (e.g. TERM -> 143, KILL -> 137).
var paneSSHSignals = map[ssh.Signal]int{
	ssh.SIGABRT: 6,
	ssh.SIGALRM: 14,
	ssh.SIGFPE:  8,
	ssh.SIGHUP:  1,
	ssh.SIGILL:  4,
	ssh.SIGINT:  2,
	ssh.SIGKILL: 9,
	ssh.SIGPIPE: 13,
	ssh.SIGQUIT: 3,
	ssh.SIGSEGV: 11,
	ssh.SIGTERM: 15,
}

func encodeTerminalModes(modes ssh.TerminalModes) string {
	var tm []byte
	for k, v := range modes {
		kv := struct {
			Key byte
			Val uint32
		}{k, v}
		tm = append(tm, ssh.Marshal(&kv)...)
	}
	tm = append(tm, 0) // RFC 4254 TTY_OP_END
	return string(tm)
}

// herdrTermID validates a herdr terminal_id before passing it to `herdr terminal attach`.
var herdrTermID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,100}$`)

// paneAttachKey uniquely identifies a live direct terminal attach on a shared SSH client.
type paneAttachKey struct {
	client *ssh.Client
	termID string
}

var (
	errPaneDuplicate      = errors.New("pane already has an active direct terminal")
	errPaneTooManyViewers = errors.New("pane already has maximum concurrent viewers")
)

type paneHubFrame struct {
	binary bool
	data   []byte
	final  bool
}

type paneHubViewer struct {
	id        uint64
	readonlyQ bool
	state     string // "control", "readonly", "replaced"
	flow      *paneFlow
	out       chan paneHubFrame
	cancel    context.CancelFunc
	closed    atomic.Bool
}

func newPaneHubViewer(id uint64, readonlyQ bool, cancel context.CancelFunc) *paneHubViewer {
	return &paneHubViewer{
		id:        id,
		readonlyQ: readonlyQ,
		state:     "readonly",
		flow:      newPaneFlow(),
		out:       make(chan paneHubFrame, paneViewerQueue),
		cancel:    cancel,
	}
}

func (v *paneHubViewer) enqueue(f paneHubFrame) bool {
	if v.closed.Load() {
		return false
	}
	select {
	case v.out <- f:
		return true
	default:
		// Slow viewer queue overflow: disconnect only this viewer so it never
		// blocks the shared SSH read loop or the active controller.
		v.cancel()
		return false
	}
}

func marshalLeaseMsg(state string, hasController bool) []byte {
	b, _ := json.Marshal(map[string]any{
		"t":              "lease",
		"state":          state,
		"has_controller": hasController,
	})
	return b
}

// paneAttachHub multiplexes a single remote `herdr terminal attach` SSH PTY
// across up to maxPaneHubViewers concurrent WebSocket viewers while enforcing
// single-controller lease semantics (control / readonly / replaced) on the server.
type paneAttachHub struct {
	key        paneAttachKey
	slots      *paneAttachSlots
	releaseKey func()

	readyCh  chan struct{}
	setupErr error
	busyErr  bool

	mu         sync.Mutex
	viewers    map[*paneHubViewer]struct{}
	controller *paneHubViewer
	ring       []byte
	ch         ssh.Channel
	closeSSH   func()
	closed     bool
	exitCode   int
	sentBytes  atomic.Int64
	nextID     atomic.Uint64
	cols       int
	rows       int
}

func (h *paneAttachHub) appendRingLocked(p []byte) {
	if len(p) == 0 {
		return
	}
	if len(p) >= paneHubReplayCap {
		h.ring = append(h.ring[:0], p[len(p)-paneHubReplayCap:]...)
		return
	}
	if len(h.ring)+len(p) > paneHubReplayCap {
		drop := len(h.ring) + len(p) - paneHubReplayCap
		copy(h.ring, h.ring[drop:])
		h.ring = h.ring[:len(h.ring)-drop]
	}
	h.ring = append(h.ring, p...)
}

func (h *paneAttachHub) addViewer(v *paneHubViewer) (ok bool, replay []byte, state string, hasCtrl bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || len(h.viewers) >= maxPaneHubViewers {
		return false, nil, "", false
	}
	if !v.readonlyQ && h.controller == nil {
		h.controller = v
		v.state = "control"
	} else {
		v.state = "readonly"
	}
	h.viewers[v] = struct{}{}
	hasCtrl = h.controller != nil
	if len(h.ring) > 0 {
		replay = append([]byte(nil), h.ring...)
	}
	// If this viewer became controller while other readonly viewers were waiting
	// without a controller, notify those existing viewers that a controller is now active.
	if h.controller == v {
		for other := range h.viewers {
			if other == v {
				continue
			}
			other.enqueue(paneHubFrame{binary: false, data: marshalLeaseMsg(other.state, true)})
		}
	}
	return true, replay, v.state, hasCtrl
}

func (h *paneAttachHub) isController(v *paneHubViewer) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.closed && h.controller == v && h.ch != nil
}

func (h *paneAttachHub) writeInput(v *paneHubViewer, data []byte) error {
	h.mu.Lock()
	if h.closed || h.controller != v || h.ch == nil {
		h.mu.Unlock()
		return nil
	}
	ch := h.ch
	h.mu.Unlock()
	_, err := ch.Write(data)
	return err
}

func (h *paneAttachHub) sendResize(v *paneHubViewer, cols, rows int) {
	h.mu.Lock()
	if h.closed || h.controller != v || h.ch == nil {
		h.mu.Unlock()
		return
	}
	nc := clampPaneDim(strconv.Itoa(cols), h.cols, 20, 400)
	nr := clampPaneDim(strconv.Itoa(rows), h.rows, 6, 200)
	h.cols = nc
	h.rows = nr
	ch := h.ch
	h.mu.Unlock()
	wreq := paneWindowChangeMsg{
		Columns: uint32(nc),
		Rows:    uint32(nr),
		Width:   uint32(nc * 8),
		Height:  uint32(nr * 8),
	}
	_, _ = ch.SendRequest("window-change", false, ssh.Marshal(&wreq))
}

func (h *paneAttachHub) takeover(v *paneHubViewer, cols, rows int) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	if _, exists := h.viewers[v]; !exists {
		h.mu.Unlock()
		return
	}
	prev := h.controller
	h.controller = v
	v.state = "control"
	if prev != nil && prev != v {
		prev.state = "replaced"
	}
	for other := range h.viewers {
		other.enqueue(paneHubFrame{binary: false, data: marshalLeaseMsg(other.state, true)})
	}
	ch := h.ch
	var applyResize bool
	var nc, nr int
	if ch != nil && cols > 0 && rows > 0 {
		nc = clampPaneDim(strconv.Itoa(cols), h.cols, 20, 400)
		nr = clampPaneDim(strconv.Itoa(rows), h.rows, 6, 200)
		h.cols = nc
		h.rows = nr
		applyResize = true
	}
	h.mu.Unlock()
	if applyResize {
		wreq := paneWindowChangeMsg{
			Columns: uint32(nc),
			Rows:    uint32(nr),
			Width:   uint32(nc * 8),
			Height:  uint32(nr * 8),
		}
		_, _ = ch.SendRequest("window-change", false, ssh.Marshal(&wreq))
	}
}

func (h *paneAttachHub) releaseControl(v *paneHubViewer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.controller != v {
		return
	}
	h.controller = nil
	v.state = "readonly"
	for other := range h.viewers {
		other.enqueue(paneHubFrame{binary: false, data: marshalLeaseMsg(other.state, false)})
	}
}

func (h *paneAttachHub) broadcastOutput(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	h.sentBytes.Add(int64(len(chunk)))
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.appendRingLocked(chunk)
	cp := append([]byte(nil), chunk...)
	for v := range h.viewers {
		v.enqueue(paneHubFrame{binary: true, data: cp})
	}
	h.mu.Unlock()
}

func (h *paneAttachHub) finishRemote(exitCode int) {
	h.slots.detachHub(h)
	h.mu.Lock()
	h.closed = true
	h.exitCode = exitCode
	b, _ := json.Marshal(map[string]any{"t": "exit", "code": exitCode, "bytes": h.sentBytes.Load()})
	for v := range h.viewers {
		if !v.enqueue(paneHubFrame{binary: false, data: b, final: true}) {
			v.cancel()
		}
	}
	h.mu.Unlock()
}

func (h *paneAttachHub) removeViewer(v *paneHubViewer) {
	v.closed.Store(true)
	var closeRemote func()
	h.mu.Lock()
	delete(h.viewers, v)
	wasCtrl := h.controller == v
	if wasCtrl {
		h.controller = nil
	}
	remaining := len(h.viewers)
	if remaining > 0 && wasCtrl && !h.closed {
		for other := range h.viewers {
			other.enqueue(paneHubFrame{binary: false, data: marshalLeaseMsg(other.state, false)})
		}
	}
	if remaining == 0 && !h.closed {
		h.closed = true
		closeRemote = h.closeSSH
	}
	h.mu.Unlock()
	if remaining == 0 {
		h.slots.detachHub(h)
		if closeRemote != nil {
			closeRemote()
		}
	}
}

// paneAttachSlots enforces two invariants:
//  1. At most one underlying live direct SSH attach per (ssh.Client, terminal_id),
//     shared cleanly across up to maxPaneHubViewers concurrent viewers with
//     single-controller lease control.
//  2. Per-client and total SSH session channel caps are enforced through the
//     unified sshx session ledger (sshx.SessionPane, up to sshx.MaxPanePerConn
//     and sshx.MaxSessionChannels), released only when the remote channel
//     actually ends.
type paneAttachSlots struct {
	mu     sync.Mutex
	active map[paneAttachKey]struct{}
	hubs   map[paneAttachKey]*paneAttachHub
}

func (p *paneAttachSlots) claimKey(client *ssh.Client, termID string) (release func(), ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active == nil {
		p.active = map[paneAttachKey]struct{}{}
	}
	k := paneAttachKey{client: client, termID: termID}
	if _, dup := p.active[k]; dup {
		return nil, false
	}
	p.active[k] = struct{}{}
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			delete(p.active, k)
		})
	}, true
}

func (p *paneAttachSlots) detachHub(h *paneAttachHub) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hubs != nil && p.hubs[h.key] == h {
		delete(p.hubs, h.key)
	}
}

// joinOrCreateHub either returns an existing live hub for (client, termID) so
// additional viewers share the single remote SSH channel, or atomically claims
// the key and creates a new hub whose caller must perform the remote SSH setup.
func (p *paneAttachSlots) joinOrCreateHub(client *ssh.Client, termID string, cols, rows int) (hub *paneAttachHub, created bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active == nil {
		p.active = map[paneAttachKey]struct{}{}
	}
	if p.hubs == nil {
		p.hubs = map[paneAttachKey]*paneAttachHub{}
	}
	k := paneAttachKey{client: client, termID: termID}
	if existing, ok := p.hubs[k]; ok {
		existing.mu.Lock()
		closed := existing.closed
		full := len(existing.viewers) >= maxPaneHubViewers
		existing.mu.Unlock()
		if !closed {
			if full {
				return nil, false, errPaneTooManyViewers
			}
			return existing, false, nil
		}
		delete(p.hubs, k)
	}
	if _, dup := p.active[k]; dup {
		return nil, false, errPaneDuplicate
	}
	p.active[k] = struct{}{}
	var once sync.Once
	relKey := func() {
		once.Do(func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			delete(p.active, k)
		})
	}
	h := &paneAttachHub{
		key:        k,
		slots:      p,
		releaseKey: relKey,
		readyCh:    make(chan struct{}),
		viewers:    map[*paneHubViewer]struct{}{},
		cols:       cols,
		rows:       rows,
	}
	p.hubs[k] = h
	return h, true, nil
}

// acquire claims both the unique (client, termID) key and a SessionPane slot
// from the unified sshx session ledger, waiting up to await for a channel slot.
func (p *paneAttachSlots) acquire(ctx context.Context, client *ssh.Client, termID string, await time.Duration) (release func(), err error) {
	relKey, ok := p.claimKey(client, termID)
	if !ok {
		return nil, errPaneDuplicate
	}
	relChan, err := sshx.AcquireSession(ctx, client, sshx.SessionPane, true, await)
	if err != nil {
		relKey()
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			relChan()
			relKey()
		})
	}, nil
}

// herdrTerminalAttachCommand attaches directly to a single herdr pane's live
// terminal stream without changing herdr's focused workspace/pane or layout.
// --takeover replaces any stale direct terminal attach for the same terminal_id
// (e.g. from a refreshed browser tab) while leaving herdr's TUI clients intact.
func herdrTerminalAttachCommand(socket, terminalID string) string {
	return `sh -c 'PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`unset HERDR_ENV HERDR_PANE_ID HERDR_TAB_ID HERDR_WORKSPACE_ID; ` +
		`export HERDR_SOCKET_PATH="$1"; exec herdr terminal attach "$2" --takeover' corral ` +
		sshx.QuoteShell(socket) + " " + sshx.QuoteShell(terminalID)
}

func clampPaneDim(raw string, def, lo, hi int) int {
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

type paneFlow struct {
	mu      sync.Mutex
	unacked int64
	wake    chan struct{}
}

func newPaneFlow() *paneFlow {
	return &paneFlow{wake: make(chan struct{}, 1)}
}

func (f *paneFlow) waitRoom(ctx context.Context, n int64) bool {
	for {
		f.mu.Lock()
		if f.unacked < paneOutWindow {
			f.unacked += n
			f.mu.Unlock()
			return true
		}
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			return false
		case <-f.wake:
		}
	}
}

func (f *paneFlow) ack(n int64) {
	if n <= 0 {
		return
	}
	f.mu.Lock()
	f.unacked -= n
	if f.unacked < 0 {
		f.unacked = 0
	}
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// GET /api/sessions/{id}/pane-ws?pane=<pane>&cols=<c>&rows=<r>&readonly=<0|1>
//
// Streams a single herdr pane directly over a live SSH PTY (`herdr terminal
// attach <terminal_id> --takeover`), multiplexed across up to maxPaneHubViewers
// concurrent WebSocket viewers with server-enforced single-controller lease
// semantics (control / readonly / replaced). Non-controller input and resize
// frames are strictly dropped by the server.
func (s *Server) apiPaneSocket(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	sess, err := s.resolveWorkSession(u.ID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	if sess.CurrentPersistence() == persistACP {
		writeACPNoTerminal(w)
		return
	}
	pane := r.URL.Query().Get("pane")
	if !herdrPaneID.MatchString(pane) {
		writeError(w, http.StatusBadRequest, "bad_pane", "invalid pane id")
		return
	}
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" {
		writeError(w, http.StatusConflict, "attach_unavailable", "direct pane attach is not available for this session")
		return
	}
	hp, ok := s.herdrSocks.paneOf(sess.ID, pane)
	if !ok || !herdrTermID.MatchString(hp.TerminalID) {
		writeError(w, http.StatusConflict, "attach_unavailable", "pane terminal id is not available")
		return
	}
	client := sess.Client()
	if client == nil {
		writeError(w, http.StatusConflict, "attach_unavailable", "session connection is closed")
		return
	}

	cols := clampPaneDim(r.URL.Query().Get("cols"), 80, 20, 400)
	rows := clampPaneDim(r.URL.Query().Get("rows"), 24, 6, 200)
	readonlyReq := r.URL.Query().Get("readonly") == "1" || r.URL.Query().Get("readonly") == "true"

	hash := loginHash(r)
	if _, err := s.auth.LoginExpiry(r.Context(), hash); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	ctx, cancel, _ := s.withDynamicLoginExpiry(context.WithoutCancel(r.Context()), hash)
	defer cancel()
	me := &liveSocket{loginHash: hash, cancel: cancel}
	untrack, ok := s.trackSocket(u.ID, me)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "too_many_windows", "too many open terminal windows")
		return
	}
	defer untrack()
	if _, err := s.auth.CheckLogin(ctx, hash); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}

	hub, created, jerr := s.paneAttaches.joinOrCreateHub(client, hp.TerminalID, cols, rows)
	if jerr != nil {
		if errors.Is(jerr, errPaneTooManyViewers) {
			writeError(w, http.StatusTooManyRequests, "too_many_viewers", "too many viewers on this pane")
			return
		}
		writeError(w, http.StatusConflict, "attach_unavailable", "pane already has an active direct terminal")
		return
	}

	// Accept the WebSocket BEFORE queueing for a session channel or running
	// any remote SSH command (--takeover) so plain HTTP GET / cross-site
	// navigation can never cause side effects, and so channel-busy errors can
	// be delivered to the browser as a structured message.
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		if created {
			hub.setupErr = err
			hub.mu.Lock()
			hub.closed = true
			hub.mu.Unlock()
			s.paneAttaches.detachHub(hub)
			hub.releaseKey()
			close(hub.readyCh)
		}
		return
	}
	c.SetReadLimit(1 << 20)
	defer c.Close(websocket.StatusNormalClosure, "")

	var writeMu sync.Mutex
	writeText := func(b []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
		defer wcancel()
		return c.Write(wctx, websocket.MessageText, b)
	}
	writeJSON := func(v any) error {
		b, _ := json.Marshal(v)
		return writeText(b)
	}
	writeBin := func(p []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
		defer wcancel()
		return c.Write(wctx, websocket.MessageBinary, p)
	}

	if created {
		// Reserve a SessionPane slot from the unified SSH session ledger,
		// briefly queueing so transient background/panel churn does not reject
		// an interactive open unnecessarily.
		releaseChan, serr := sshx.AcquireSession(ctx, client, sshx.SessionPane, true, paneSlotWait)
		if serr != nil {
			hub.setupErr = serr
			hub.busyErr = errors.Is(serr, sshx.ErrBusy)
			hub.mu.Lock()
			hub.closed = true
			hub.mu.Unlock()
			s.paneAttaches.detachHub(hub)
			hub.releaseKey()
			close(hub.readyCh)
			if errors.Is(serr, sshx.ErrBusy) {
				_ = writeJSON(map[string]any{"t": "error", "code": "ssh_channels_busy"})
				c.Close(statusTooManyViewers, "ssh_channels_busy")
			}
			return
		}
		var releaseOnce sync.Once
		releaseSlot := func() {
			releaseOnce.Do(func() {
				releaseChan()
				hub.releaseKey()
			})
		}

		// Open the SSH session channel directly (rather than ssh.Session) so we
		// observe the channel's incoming request stream (reqs). reqs closes ONLY
		// once the remote peer replies SSH_MSG_CHANNEL_CLOSE or the underlying
		// *ssh.Client transport ends, ensuring every success, failure, and timeout
		// path holds its ledger slot until the remote channel has really ended.
		type setupRes struct {
			ch      ssh.Channel
			reqDone <-chan int
			err     error
		}
		setupDone := make(chan setupRes, 1)
		setupCtx, setupCancel := context.WithTimeout(ctx, paneSetupTimeout)
		defer setupCancel()

		abandonChannel := func(ch ssh.Channel, reqDone <-chan int, sendHUP bool) {
			go func() {
				if sendHUP {
					_ = ch.CloseWrite()
					_, _ = ch.SendRequest("signal", false, ssh.Marshal(&struct{ Signal string }{string(ssh.SIGHUP)}))
				}
				_ = ch.Close()
				var drainWG sync.WaitGroup
				drainWG.Add(2)
				go func() { defer drainWG.Done(); _, _ = io.Copy(io.Discard, ch) }()
				go func() { defer drainWG.Done(); _, _ = io.Copy(io.Discard, ch.Stderr()) }()
				<-reqDone
				drainWG.Wait()
				releaseSlot()
			}()
		}

		go func() {
			defer close(setupDone)
			ch, reqs, serr := client.OpenChannel("session", nil)
			if serr != nil {
				releaseSlot()
				setupDone <- setupRes{err: serr}
				return
			}
			reqDone := make(chan int, 1)
			go func() {
				exitStatus := -1
				exitSignal := ""
				for req := range reqs {
					switch req.Type {
					case "exit-status":
						if len(req.Payload) >= 4 {
							exitStatus = int(binary.BigEndian.Uint32(req.Payload))
						}
					case "exit-signal":
						var sigval struct {
							Signal     string
							CoreDumped bool
							Error      string
							Lang       string
						}
						if ssh.Unmarshal(req.Payload, &sigval) == nil {
							exitSignal = sigval.Signal
						}
					}
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
				}
				exitCode := exitStatus
				if exitCode < 0 && exitSignal != "" {
					exitCode = 128
					if num, ok := paneSSHSignals[ssh.Signal(exitSignal)]; ok {
						exitCode += num
					}
				}
				reqDone <- exitCode
				close(reqDone)
			}()

			stopEarly := context.AfterFunc(setupCtx, func() { _ = ch.Close() })
			defer stopEarly()

			modes := ssh.TerminalModes{
				ssh.ECHO:          1,
				ssh.TTY_OP_ISPEED: 14400,
				ssh.TTY_OP_OSPEED: 14400,
			}
			ptyReq := panePTYRequestMsg{
				Term:     "xterm-256color",
				Columns:  uint32(cols),
				Rows:     uint32(rows),
				Width:    uint32(cols * 8),
				Height:   uint32(rows * 8),
				Modelist: encodeTerminalModes(modes),
			}
			ptyOK, serr := ch.SendRequest("pty-req", true, ssh.Marshal(&ptyReq))
			if serr == nil && !ptyOK {
				serr = errors.New("ssh: pty-req failed")
			}
			if serr != nil {
				abandonChannel(ch, reqDone, false)
				setupDone <- setupRes{err: serr}
				return
			}
			execOK, serr := ch.SendRequest("exec", true, ssh.Marshal(&struct{ Command string }{herdrTerminalAttachCommand(socket, hp.TerminalID)}))
			if serr == nil && !execOK {
				serr = errors.New("ssh: exec failed")
			}
			if serr != nil {
				abandonChannel(ch, reqDone, false)
				setupDone <- setupRes{err: serr}
				return
			}
			if !stopEarly() {
				abandonChannel(ch, reqDone, true)
				setupDone <- setupRes{err: setupCtx.Err()}
				return
			}
			setupDone <- setupRes{ch: ch, reqDone: reqDone}
		}()

		var res setupRes
		select {
		case res = <-setupDone:
		case <-setupCtx.Done():
			go func() {
				if late := <-setupDone; late.ch != nil {
					abandonChannel(late.ch, late.reqDone, true)
				}
			}()
			hub.setupErr = setupCtx.Err()
			hub.mu.Lock()
			hub.closed = true
			hub.mu.Unlock()
			s.paneAttaches.detachHub(hub)
			close(hub.readyCh)
			_ = writeJSON(map[string]any{"t": "exit", "code": 1, "bytes": 0})
			return
		}
		if res.err != nil {
			hub.setupErr = res.err
			hub.mu.Lock()
			hub.closed = true
			hub.mu.Unlock()
			s.paneAttaches.detachHub(hub)
			close(hub.readyCh)
			_ = writeJSON(map[string]any{"t": "exit", "code": 1, "bytes": 0})
			return
		}

		ch, reqDone := res.ch, res.reqDone
		var closeOnce sync.Once
		closeSSH := func() {
			closeOnce.Do(func() {
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("signal", false, ssh.Marshal(&struct{ Signal string }{string(ssh.SIGHUP)}))
				_ = ch.Close()
			})
		}

		hub.mu.Lock()
		hub.ch = ch
		hub.closeSSH = closeSSH
		hub.mu.Unlock()

		// Register the creator viewer BEFORE starting output pumps and exit watcher
		// so a fast-exiting remote process delivers its exact exit code and output.
		creatorViewer := newPaneHubViewer(hub.nextID.Add(1), readonlyReq, cancel)
		added, replay, initialState, initialHasCtrl := hub.addViewer(creatorViewer)
		if !added {
			closeSSH()
			_ = writeJSON(map[string]any{"t": "exit", "code": 1, "bytes": 0})
			return
		}

		var outWG sync.WaitGroup
		pump := func(rd io.Reader) {
			defer outWG.Done()
			buf := make([]byte, 32<<10)
			for {
				n, rerr := rd.Read(buf)
				if n > 0 {
					hub.broadcastOutput(buf[:n])
				}
				if rerr != nil {
					return
				}
			}
		}
		outWG.Add(2)
		go pump(ch)
		go pump(ch.Stderr())

		// Wait for remote channel close; release the per-client slot ONLY after
		// reqs has closed (peer replied CHANNEL_CLOSE or transport ended) and both
		// output pumps have exited.
		go func() {
			defer releaseSlot()
			exitCode := <-reqDone
			outWG.Wait()
			code := exitCode
			if code < 0 {
				code = 1
			}
			hub.finishRemote(code)
		}()

		close(hub.readyCh)
		s.servePaneViewer(ctx, cancel, c, hub, creatorViewer, replay, initialState, initialHasCtrl, hash, &writeMu, writeText, writeJSON, writeBin)
		return
	} else {
		select {
		case <-hub.readyCh:
		case <-ctx.Done():
			return
		}
		if hub.setupErr != nil {
			if hub.busyErr {
				_ = writeJSON(map[string]any{"t": "error", "code": "ssh_channels_busy"})
				c.Close(statusTooManyViewers, "ssh_channels_busy")
				return
			}
			_ = writeJSON(map[string]any{"t": "exit", "code": 1, "bytes": 0})
			return
		}
	}

	viewer := newPaneHubViewer(hub.nextID.Add(1), readonlyReq, cancel)
	added, replay, initialState, initialHasCtrl := hub.addViewer(viewer)
	if !added {
		hub.mu.Lock()
		code := hub.exitCode
		hub.mu.Unlock()
		if code <= 0 {
			code = 1
		}
		_ = writeJSON(map[string]any{"t": "exit", "code": code, "bytes": hub.sentBytes.Load()})
		return
	}
	s.servePaneViewer(ctx, cancel, c, hub, viewer, replay, initialState, initialHasCtrl, hash, &writeMu, writeText, writeJSON, writeBin)
}

func (s *Server) servePaneViewer(
	ctx context.Context,
	cancel context.CancelFunc,
	c *websocket.Conn,
	hub *paneAttachHub,
	viewer *paneHubViewer,
	replay []byte,
	initialState string,
	initialHasCtrl bool,
	hash string,
	writeMu *sync.Mutex,
	writeText func([]byte) error,
	writeJSON func(any) error,
	writeBin func([]byte) error,
) {
	defer hub.removeViewer(viewer)

	// Send initial lease state and bounded replay buffer before live frames.
	if err := writeText(marshalLeaseMsg(initialState, initialHasCtrl)); err != nil {
		return
	}
	if len(replay) > 0 {
		if err := writeJSON(map[string]any{"t": "replay_start"}); err != nil {
			return
		}
		if !viewer.flow.waitRoom(ctx, int64(len(replay))) {
			return
		}
		if err := writeBin(replay); err != nil {
			return
		}
		if err := writeJSON(map[string]any{"t": "replay_end"}); err != nil {
			return
		}
	}

	// Drain queued live frames to this WebSocket with per-viewer flow control.
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		for {
			select {
			case <-ctx.Done():
				// Drain any final queued exit text frame quickly if present.
				for {
					select {
					case f := <-viewer.out:
						if !f.binary {
							wctx, wcancel := context.WithTimeout(context.Background(), time.Second)
							writeMu.Lock()
							_ = c.Write(wctx, websocket.MessageText, f.data)
							writeMu.Unlock()
							wcancel()
						}
					default:
						return
					}
				}
			case f := <-viewer.out:
				if f.binary {
					if !viewer.flow.waitRoom(ctx, int64(len(f.data))) {
						return
					}
					if err := writeBin(f.data); err != nil {
						cancel()
						return
					}
				} else {
					if err := writeText(f.data); err != nil {
						cancel()
						return
					}
					if f.final {
						cancel()
						return
					}
				}
			}
		}
	}()

	// Periodic login recheck matching serveTerminal.
	go func() {
		tick := time.NewTicker(loginRecheck)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if _, err := s.auth.CheckLogin(ctx, hash); err != nil {
					cancel()
					return
				}
			}
		}
	}()

	// Read WebSocket frames (binary -> PTY stdin only for controller, text -> control/resize/ping/ack).
	for {
		typ, data, rerr := c.Read(ctx)
		if rerr != nil {
			cancel()
			<-writeDone
			return
		}
		if typ == websocket.MessageBinary {
			if len(data) > 0 && hub.isController(viewer) {
				if werr := hub.writeInput(viewer, data); werr != nil {
					cancel()
					<-writeDone
					return
				}
			}
			continue
		}
		var msg struct {
			T    string `json:"t"`
			Cols int    `json:"cols"`
			Rows int    `json:"rows"`
			N    int64  `json:"n"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.T {
		case "resize":
			hub.sendResize(viewer, msg.Cols, msg.Rows)
		case "takeover":
			hub.takeover(viewer, msg.Cols, msg.Rows)
		case "release":
			hub.releaseControl(viewer)
		case "ack":
			viewer.flow.ack(msg.N)
		case "ping":
			viewer.enqueue(paneHubFrame{binary: false, data: []byte(`{"t":"pong"}`)})
		}
	}
}
