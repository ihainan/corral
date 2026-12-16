package web

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// Gateway-side continuous reconnection for recoverable (tmux / herdr) sessions
// whose SSH transport dropped unexpectedly (network outage, host sleep, or SSH
// keepalive timeout). All dropped recoverable sessions for the same (user, host)
// share a single reconnect loop with exponential backoff (2s, 5s, 10s, 30s, then
// 60s with jitter) so a sleeping host is never hammered by per-session dials.
//
// Preconditions mirror restore.go: signed-in active user, saved host credential,
// pinned host key, and CORRAL_RECONNECT_WINDOW > 0. Plain shells and hosts that
// do not meet the preconditions keep the existing immediate StateLost behavior.

const (
	reconnectAttemptTimeout = 25 * time.Second
	reconnectPrecheckTime   = 5 * time.Second

	// Machine-readable stop reason codes reported in session events and audit logs.
	ReconnectReasonAuthFailed       = "auth_failed"
	ReconnectReasonHostKeyMismatch  = "host_key_mismatch"
	ReconnectReasonSessionNotFound  = "session_not_found"
	ReconnectReasonIdentityUnbound  = "identity_unbound"
	ReconnectReasonAttachExited     = "attach_exited"
	ReconnectReasonWindowExceeded   = "window_exceeded"
	ReconnectReasonHostGone         = "host_gone"
	ReconnectReasonHostChanged      = "host_changed"
	ReconnectReasonNoCredential     = "no_credential"
	ReconnectReasonNoHostKey        = "no_host_key"
	ReconnectReasonJumpFailed       = "jump_failed"
	ReconnectReasonUserDisabled     = "user_disabled"
	ReconnectReasonNoLogin          = "no_login"
	ReconnectReasonNetworkForbidden = "network_forbidden"
)

const defaultReconnectAuditStableWait = 2 * time.Second

var defaultReconnectBackoffs = []time.Duration{
	2 * time.Second,
	5 * time.Second,
	10 * time.Second,
	30 * time.Second,
	60 * time.Second,
}

var (
	errReconnectNoLogin      = errors.New("signed out")
	errReconnectUserDisabled = errors.New("account is disabled")
	errReconnectHostChanged  = errors.New("host configuration changed")
	errReconnectHostGone     = errors.New("host was deleted")
)

type reconnectManager struct {
	mu      sync.Mutex
	ctx     context.Context
	stop    context.CancelFunc
	stopped bool
	hosts   map[[2]int64]*hostReconnect
	wg      sync.WaitGroup

	// Optional test hooks (nil in production).
	backoffs             []time.Duration
	jitterFn             func(time.Duration) time.Duration
	nowFn                func() time.Time
	auditStableWait      time.Duration
	onLoopNew            func(ownerID, hostID int64)
	beforeAcquireGate    func(ownerID, hostID int64)
	afterDial            func(ownerID, hostID int64)
	beforeReattach       func(sess *term.Session)
	beforeInstall        func(sess *term.Session)
	afterReattachSuccess func(sess *term.Session)
	beforeLoopExit       func(hr *hostReconnect)
}

type hostReconnect struct {
	key      [2]int64
	ctx      context.Context
	cancel   context.CancelFunc
	wake     chan struct{}
	sessions map[string]*reconnectEntry
	attempt  int   // upcoming 1-based attempt number
	nextAt   int64 // unix ms of next scheduled attempt (0 while attempting)
	exiting  bool  // set under rm.mu atomically with removing from rm.hosts
}

type reconnectEntry struct {
	sess            *term.Session
	connGen         uint64 // session connGen at disconnect; scopes removal & failure
	disconnectedAt  time.Time
	deadline        time.Time
	attempts        int
	jumpConfig      string // hostConfig of jump host at disconnect, if any
	connVersion     int64  // target host ConnVersion at disconnect (bumped on target or jump edits)
	hostTmuxSocket  string // target host TmuxSocket at disconnect
	herdrSocketPath string // discovered herdr socket path for identity-bound attach
	herdrSessionDir string // discovered herdr session directory for identity-bound attach
}

func (rm *reconnectManager) stableWait() time.Duration {
	rm.mu.Lock()
	d := rm.auditStableWait
	rm.mu.Unlock()
	if d > 0 {
		return d
	}
	return defaultReconnectAuditStableWait
}

func (rm *reconnectManager) now() time.Time {
	rm.mu.Lock()
	fn := rm.nowFn
	rm.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (rm *reconnectManager) delayForLocked(idx int) time.Duration {
	schedule := rm.backoffs
	jitter := rm.jitterFn
	if len(schedule) == 0 {
		schedule = defaultReconnectBackoffs
	}
	if idx < 0 {
		idx = 0
	}
	if idx >= len(schedule) {
		idx = len(schedule) - 1
	}
	base := schedule[idx]
	if base <= 0 {
		return 0
	}
	if jitter != nil {
		d := jitter(base)
		if d < 0 {
			return 0
		}
		return d
	}
	// ±20% uniform jitter.
	factor := 0.8 + rand.Float64()*0.4
	d := time.Duration(float64(base) * factor)
	if d < time.Millisecond {
		d = time.Millisecond
	}
	return d
}

// initReconnects initializes the reconnect manager's lifecycle context.
func (s *Server) initReconnects() {
	s.reconnects.ctx, s.reconnects.stop = context.WithCancel(context.Background())
	s.reconnects.hosts = map[[2]int64]*hostReconnect{}
}

// stopReconnects stops all active host reconnect loops and prevents new ones.
func (s *Server) stopReconnects() {
	rm := &s.reconnects
	rm.mu.Lock()
	rm.stopped = true
	for k, hr := range rm.hosts {
		hr.exiting = true
		delete(rm.hosts, k)
		hr.cancel()
	}
	stop := rm.stop
	rm.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// cancelReconnects cancels reconnect loops for a user (all hosts when host == 0).
func (s *Server) cancelReconnects(owner, host int64) {
	rm := &s.reconnects
	rm.mu.Lock()
	for k, hr := range rm.hosts {
		if k[0] == owner && (host == 0 || k[1] == host) {
			hr.exiting = true
			delete(rm.hosts, k)
			hr.cancel()
		}
	}
	rm.mu.Unlock()
}

// detachReconnectsNoLogin cancels and detaches all reconnect loops for owner
// and returns the waiting entries so callers can fail them after releasing any
// outer login-revocation lock.
func (s *Server) detachReconnectsNoLogin(owner int64) []*reconnectEntry {
	s.waitAlerts.cancelUserDoneWaits(owner)
	rm := &s.reconnects
	var pending []*reconnectEntry
	rm.mu.Lock()
	for k, hr := range rm.hosts {
		if k[0] == owner {
			for _, e := range hr.sessions {
				pending = append(pending, e)
			}
			clear(hr.sessions)
			hr.exiting = true
			delete(rm.hosts, k)
			hr.cancel()
		}
	}
	rm.mu.Unlock()
	return pending
}

// cancelReconnectsNoLogin cancels all reconnect loops for a user whose last
// active login just ended (logout or admin sign-out-all) and terminates any
// waiting StateReconnecting sessions with ReconnectReasonNoLogin. Running
// sessions are untouched.
func (s *Server) cancelReconnectsNoLogin(owner int64) {
	for _, e := range s.detachReconnectsNoLogin(owner) {
		s.failReconnectEntry(e, nil, nil, "signed out", ReconnectReasonNoLogin)
	}
}

// WaitReconnects waits for active reconnect loops to exit (after stopReconnects).
func (s *Server) WaitReconnects(ctx context.Context) bool {
	done := make(chan struct{})
	go func() {
		s.reconnects.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

// removeReconnectingSession removes a session from its host reconnect loop when
// it ends externally (e.g., user closed it). If it was the last session in that
// host's loop, the loop is atomically marked exiting, removed from rm.hosts,
// and cancelled under rm.mu.
func (s *Server) removeReconnectingSession(sess *term.Session) {
	if sess == nil {
		return
	}
	rm := &s.reconnects
	key := [2]int64{sess.OwnerID, sess.HostID}
	ended := !term.IsActiveState(sess.State())
	gen := sess.ConnGen()
	rm.mu.Lock()
	if hr := rm.hosts[key]; hr != nil {
		if cur := hr.sessions[sess.ID]; cur != nil && (ended || cur.connGen == gen) {
			delete(hr.sessions, sess.ID)
		}
		if len(hr.sessions) == 0 {
			hr.exiting = true
			delete(rm.hosts, key)
			hr.cancel()
		}
	}
	rm.mu.Unlock()
}

// retryReconnectNow wakes the host's reconnect loop to attempt immediately.
func (s *Server) retryReconnectNow(ownerID, hostID int64) bool {
	rm := &s.reconnects
	key := [2]int64{ownerID, hostID}
	rm.mu.Lock()
	hr := rm.hosts[key]
	if hr != nil && (hr.exiting || hr.ctx.Err() != nil) {
		hr = nil
	}
	rm.mu.Unlock()
	if hr == nil {
		return false
	}
	select {
	case hr.wake <- struct{}{}:
	default:
	}
	return true
}

// broadcastSessionState pushes a session's current state to /api/events/ws
// for the owner and any users currently granted watch access (without leaking
// the owner's private host ID to watchers).
func (s *Server) broadcastSessionState(sess *term.Session) {
	if s == nil || s.events == nil || sess == nil {
		return
	}
	ev := sess.StateEvent()
	s.events.BroadcastSessionState(sess.OwnerID, sess.HostID, sess.ID, ev)
	for uid := range sess.Watchers() {
		if uid > 0 && uid != sess.OwnerID {
			s.events.BroadcastSessionState(uid, 0, sess.ID, ev)
		}
	}
}

// broadcastSessionShare notifies the owner and the affected watcher when a
// session's read-only share grant is added or revoked.
func (s *Server) broadcastSessionShare(sess *term.Session, watcherUID int64, granted bool) {
	if s == nil || s.events == nil || sess == nil {
		return
	}
	ev := sess.StateEvent()
	s.events.BroadcastSessionState(sess.OwnerID, sess.HostID, sess.ID, ev)
	if watcherUID > 0 && watcherUID != sess.OwnerID {
		if granted {
			s.events.BroadcastSessionState(watcherUID, 0, sess.ID, ev)
		} else {
			s.events.BroadcastSessionState(watcherUID, 0, sess.ID, term.Event{State: term.StateClosed})
		}
	}
}

// canAutoReconnect checks restore.go-equivalent preconditions for a dropped
// session and returns the jump host's current hostConfig (if any), the target
// host's ConnVersion, and whether a tmux session was ineligible solely because
// its remote session identity was never bound.
func (s *Server) canAutoReconnect(ctx context.Context, sess *term.Session) (eligible bool, jumpCfg string, connVersion int64, hostTmuxSock string, unboundTmux bool) {
	if s.closed.Load() || s.terms.Closing() {
		return false, "", 0, "", false
	}
	if s.cfg.EffectiveReconnectWindow() <= 0 {
		return false, "", 0, "", false
	}
	persistence, muxName := sess.MuxSnapshot()
	if persistence != store.PersistTmux && persistence != store.PersistHerdr {
		return false, "", 0, "", false
	}
	if persistence == store.PersistTmux && !validTmuxSessionName(muxName) {
		return false, "", 0, "", false
	}
	u, err := s.store.UserByID(ctx, sess.OwnerID)
	if err != nil || u.Disabled || u.MustChangePassword {
		return false, "", 0, "", false
	}
	ok, err := s.auth.HasLogin(ctx, sess.OwnerID)
	if err != nil || !ok {
		return false, "", 0, "", false
	}
	h, err := s.store.Host(ctx, sess.OwnerID, sess.HostID)
	if err != nil || hostConfigFor(h, persistence, h.TmuxSocket) != sess.HostConfig {
		return false, "", 0, "", false
	}
	if h.Auth == store.AuthAsk || h.CredentialID == nil {
		return false, "", 0, "", false
	}
	if _, err := s.store.HostKey(ctx, sess.OwnerID, sess.HostID); err != nil {
		return false, "", 0, "", false
	}
	if h.JumpHostID != nil {
		jh, err := s.store.Host(ctx, sess.OwnerID, *h.JumpHostID)
		if err != nil || jh.JumpHostID != nil || jh.Auth == store.AuthAsk || jh.CredentialID == nil {
			return false, "", 0, "", false
		}
		if _, err := s.store.HostKey(ctx, sess.OwnerID, jh.ID); err != nil {
			return false, "", 0, "", false
		}
		jumpCfg = hostConfig(jh)
	}
	if persistence == store.PersistTmux && !tmuxSessionIDRE.MatchString(sess.CurrentTmuxSessionID()) {
		return false, "", 0, "", true
	}
	return true, jumpCfg, h.ConnVersion, h.TmuxSocket, false
}

// onSessionLost is wired to term.Manager.OnLost. When a recoverable tmux/herdr
// session loses its SSH transport and meets reconnect preconditions, it moves
// the session to StateReconnecting and joins (or starts) the per-host loop.
func (s *Server) onSessionLost(sess *term.Session, oldClient *ssh.Client) bool {
	pctx, cancel := context.WithTimeout(s.reconnects.ctx, reconnectPrecheckTime)
	eligible, jumpCfg, connVer, hostTmuxSock, unboundTmux := s.canAutoReconnect(pctx, sess)
	cancel()
	if unboundTmux {
		sess.FailLost("cannot verify remote session identity", ReconnectReasonIdentityUnbound)
		s.broadcastSessionState(sess)
		return true
	}
	if !eligible {
		return false
	}

	window := s.cfg.EffectiveReconnectWindow()
	if window <= 0 {
		return false
	}
	rm := &s.reconnects
	now := rm.now()
	deadline := now.Add(window)
	key := [2]int64{sess.OwnerID, sess.HostID}

	rm.mu.Lock()
	if rm.stopped || s.terms.Closing() {
		rm.mu.Unlock()
		return false
	}
	hr := rm.hosts[key]
	if hr != nil && (hr.exiting || hr.ctx.Err() != nil) {
		delete(rm.hosts, key)
		hr = nil
	}
	var attempt int
	var nextAt int64
	var initialDelay time.Duration
	starting := false
	if hr != nil {
		attempt = max(1, hr.attempt)
		nextAt = hr.nextAt
	} else {
		initialDelay = rm.delayForLocked(0)
		if initialDelay > window {
			initialDelay = window
		}
		attempt = 1
		nextAt = now.Add(initialDelay).UnixMilli()
		starting = true
	}

	// EnterReconnecting never invokes callbacks (even when pendingCloseReason
	// is set, it simply returns false so Manager.handleLost finishes ending the
	// session outside rm.mu).
	if !sess.EnterReconnecting(now, attempt, nextAt) {
		rm.mu.Unlock()
		return false
	}
	sess.SetReconnectDeadline(deadline)
	entry := &reconnectEntry{
		sess:           sess,
		connGen:        sess.ConnGen(),
		disconnectedAt: now,
		deadline:       deadline,
		jumpConfig:     jumpCfg,
		connVersion:    connVer,
		hostTmuxSocket: hostTmuxSock,
	}
	if starting {
		hctx, hcancel := context.WithCancel(rm.ctx)
		hr = &hostReconnect{
			key:      key,
			ctx:      hctx,
			cancel:   hcancel,
			wake:     make(chan struct{}, 1),
			sessions: map[string]*reconnectEntry{sess.ID: entry},
			attempt:  attempt,
			nextAt:   nextAt,
		}
		rm.hosts[key] = hr
		rm.wg.Add(1)
		onNew := rm.onLoopNew
		rm.mu.Unlock()
		if onNew != nil {
			onNew(key[0], key[1])
		}
		go s.runHostReconnect(hr, initialDelay)
	} else {
		hr.sessions[sess.ID] = entry
		rm.mu.Unlock()
	}

	sshx.SetBusyObserver(oldClient, nil)
	s.onSessionEndedForCorrald(sess)
	s.stopHerdrWatch(sess)
	s.stopTmuxWatch(sess)
	s.broadcastSessionState(sess)
	return true
}

func (s *Server) runHostReconnect(hr *hostReconnect, initialDelay time.Duration) {
	rm := &s.reconnects
	defer func() {
		rm.mu.Lock()
		beforeExit := rm.beforeLoopExit
		hr.exiting = true
		if rm.hosts[hr.key] == hr {
			delete(rm.hosts, hr.key)
		}
		rm.mu.Unlock()
		if beforeExit != nil {
			beforeExit(hr)
		}
		hr.cancel()
		rm.wg.Done()
	}()

	backoffIdx := 0
	delay := initialDelay
	for {
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-hr.ctx.Done():
				timer.Stop()
				return
			case <-hr.wake:
				timer.Stop()
			case <-timer.C:
			}
		} else {
			select {
			case <-hr.ctx.Done():
				return
			default:
			}
		}
		// Drain any pending wake so it doesn't immediately double-fire after this attempt.
		select {
		case <-hr.wake:
		default:
		}

		entries, expired, attemptNum := s.prepareReconnectAttempt(hr)
		for _, e := range expired {
			s.failReconnectEntry(e, nil, nil, "reconnect window exceeded", ReconnectReasonWindowExceeded)
		}
		if len(entries) == 0 {
			return
		}

		s.attemptHostReconnect(hr, entries, attemptNum)

		// Check whether any sessions still need reconnection and schedule next wait.
		nextDelay, expiredAfter, more := s.scheduleNextReconnect(hr, backoffIdx+1)
		for _, e := range expiredAfter {
			s.failReconnectEntry(e, nil, nil, "reconnect window exceeded", ReconnectReasonWindowExceeded)
		}
		if !more {
			return
		}
		backoffIdx++
		delay = nextDelay
	}
}

func (s *Server) prepareReconnectAttempt(hr *hostReconnect) (active []*reconnectEntry, expired []*reconnectEntry, attemptNum int) {
	rm := &s.reconnects
	now := rm.now()
	rm.mu.Lock()
	if rm.stopped || hr.exiting || hr.ctx.Err() != nil {
		hr.exiting = true
		if rm.hosts[hr.key] == hr {
			delete(rm.hosts, hr.key)
		}
		rm.mu.Unlock()
		return nil, nil, 0
	}
	for id, e := range hr.sessions {
		if e.sess.State() != term.StateReconnecting || e.sess.ConnGen() != e.connGen {
			delete(hr.sessions, id)
			continue
		}
		if !now.Before(e.deadline) {
			delete(hr.sessions, id)
			expired = append(expired, e)
			continue
		}
		e.attempts++
		active = append(active, e)
	}
	attemptNum = max(1, hr.attempt)
	if len(active) == 0 {
		// Atomically mark exiting and remove from rm.hosts while holding rm.mu
		// so a concurrent drop cannot join a loop that has decided to exit.
		hr.exiting = true
		if rm.hosts[hr.key] == hr {
			delete(rm.hosts, hr.key)
		}
		rm.mu.Unlock()
		return nil, expired, 0
	}
	hr.nextAt = 0
	rm.mu.Unlock()

	// Sort deterministically by session creation time (oldest first).
	slices.SortFunc(active, func(a, b *reconnectEntry) int {
		if a.sess.Created.Before(b.sess.Created) {
			return -1
		}
		if a.sess.Created.After(b.sess.Created) {
			return 1
		}
		if a.sess.ID < b.sess.ID {
			return -1
		}
		if a.sess.ID > b.sess.ID {
			return 1
		}
		return 0
	})
	for _, e := range active {
		if e.sess.UpdateReconnect(attemptNum, 0) {
			s.broadcastSessionState(e.sess)
		}
	}
	return active, expired, attemptNum
}

func (s *Server) scheduleNextReconnect(hr *hostReconnect, nextBackoffIdx int) (delay time.Duration, expired []*reconnectEntry, more bool) {
	rm := &s.reconnects
	now := rm.now()
	rm.mu.Lock()
	if rm.stopped || hr.exiting || hr.ctx.Err() != nil {
		hr.exiting = true
		if rm.hosts[hr.key] == hr {
			delete(rm.hosts, hr.key)
		}
		rm.mu.Unlock()
		return 0, nil, false
	}
	var remaining []*reconnectEntry
	var earliest time.Time
	for id, e := range hr.sessions {
		if e.sess.State() != term.StateReconnecting || e.sess.ConnGen() != e.connGen {
			delete(hr.sessions, id)
			continue
		}
		if !now.Before(e.deadline) {
			delete(hr.sessions, id)
			expired = append(expired, e)
			continue
		}
		remaining = append(remaining, e)
		if earliest.IsZero() || e.deadline.Before(earliest) {
			earliest = e.deadline
		}
	}
	if len(remaining) == 0 {
		// Atomically mark exiting and remove from rm.hosts while holding rm.mu.
		hr.exiting = true
		if rm.hosts[hr.key] == hr {
			delete(rm.hosts, hr.key)
		}
		rm.mu.Unlock()
		return 0, expired, false
	}
	d := rm.delayForLocked(nextBackoffIdx)
	if until := earliest.Sub(now); until < d {
		d = max(0, until)
	}
	nextAt := now.Add(d).UnixMilli()
	hr.attempt++
	attemptNum := hr.attempt
	hr.nextAt = nextAt
	still := make([]*term.Session, 0, len(remaining))
	for _, e := range remaining {
		still = append(still, e.sess)
	}
	rm.mu.Unlock()

	for _, sess := range still {
		if sess.UpdateReconnect(attemptNum, nextAt) {
			s.broadcastSessionState(sess)
		}
	}
	return d, expired, true
}

// removeEntryFromHost deletes e from hr.sessions only if the slot still holds
// the same (session ID, connection generation) entry, so an older attempt's
// cleanup can never erase a newly registered re-drop of the same session.
func (s *Server) removeEntryFromHost(hr *hostReconnect, entries ...*reconnectEntry) {
	rm := &s.reconnects
	rm.mu.Lock()
	for _, e := range entries {
		if e == nil || e.sess == nil {
			continue
		}
		if cur := hr.sessions[e.sess.ID]; cur == e || (cur != nil && cur.connGen == e.connGen) {
			delete(hr.sessions, e.sess.ID)
		}
	}
	rm.mu.Unlock()
}

func (s *Server) failAllEntries(hr *hostReconnect, entries []*reconnectEntry, u *store.User, h *store.Host, reason, code string) {
	s.removeEntryFromHost(hr, entries...)
	for _, e := range entries {
		s.failReconnectEntry(e, u, h, reason, code)
	}
}

func (s *Server) failReconnectEntry(e *reconnectEntry, u *store.User, h *store.Host, reason, code string) {
	if !e.sess.FailReconnectForGen(e.connGen, reason, code) {
		return
	}
	s.auditReconnectFailed(e, u, h, reason, code)
}

func (s *Server) checkReconnectLogin(ctx context.Context, ownerID int64) (*store.User, error) {
	u, err := s.store.UserByID(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	if u.Disabled || u.MustChangePassword {
		return u, errReconnectUserDisabled
	}
	loggedIn, err := s.auth.HasLogin(ctx, ownerID)
	if err != nil {
		return u, err
	}
	if !loggedIn {
		return u, errReconnectNoLogin
	}
	return u, nil
}

func (s *Server) checkReconnectHostVersion(ctx context.Context, ownerID, hostID, wantConnVersion int64, wantCfg, wantTmuxSocket string) error {
	cur, err := s.store.Host(ctx, ownerID, hostID)
	if errors.Is(err, store.ErrNotFound) {
		return errReconnectHostGone
	}
	if err != nil {
		return err
	}
	if cur.ConnVersion != wantConnVersion || hostConfig(cur) != wantCfg || cur.TmuxSocket != wantTmuxSocket {
		return errReconnectHostChanged
	}
	return nil
}

func (s *Server) attemptHostReconnect(hr *hostReconnect, entries []*reconnectEntry, _ int) {
	ownerID, hostID := hr.key[0], hr.key[1]
	ctx, cancel := context.WithTimeout(hr.ctx, reconnectAttemptTimeout)
	defer cancel()

	s.reconnects.mu.Lock()
	beforeGate := s.reconnects.beforeAcquireGate
	afterDial := s.reconnects.afterDial
	beforeReattach := s.reconnects.beforeReattach
	beforeInstall := s.reconnects.beforeInstall
	afterReattach := s.reconnects.afterReattachSuccess
	s.reconnects.mu.Unlock()
	if beforeGate != nil {
		beforeGate(ownerID, hostID)
	}

	// Acquire host gate BEFORE reading host configuration so concurrent host
	// edits (address, port, username, credential, jump host) cannot interleave
	// with reading and dialing stale settings.
	releaseGate, err := s.hostGate.acquire(ctx, [2]int64{ownerID, hostID})
	if err != nil {
		return // busy or cancelled; retry next cycle
	}
	defer releaseGate()

	// 1. Verify user is still active and signed in.
	u, err := s.checkReconnectLogin(ctx, ownerID)
	if err != nil {
		switch {
		case errors.Is(err, errReconnectUserDisabled):
			s.failAllEntries(hr, entries, u, nil, "account is disabled", ReconnectReasonUserDisabled)
		case errors.Is(err, errReconnectNoLogin):
			s.failAllEntries(hr, entries, u, nil, "signed out", ReconnectReasonNoLogin)
		}
		return
	}

	// 2. Read fresh host configuration inside the host gate.
	h, err := s.store.Host(ctx, ownerID, hostID)
	if errors.Is(err, store.ErrNotFound) {
		s.failAllEntries(hr, entries, u, nil, "host was deleted", ReconnectReasonHostGone)
		return
	}
	if err != nil {
		return
	}
	curCfg := hostConfig(h)
	dialConnVer := h.ConnVersion
	dialTmuxSock := h.TmuxSocket
	var matching []*reconnectEntry
	for _, e := range entries {
		p, _ := e.sess.MuxSnapshot()
		wantCfg := hostConfigFor(h, p, dialTmuxSock)
		if e.sess.HostConfig != wantCfg || dialTmuxSock != e.hostTmuxSocket || (e.connVersion > 0 && dialConnVer != e.connVersion) {
			s.removeEntryFromHost(hr, e)
			s.failReconnectEntry(e, u, h, "host configuration changed", ReconnectReasonHostChanged)
			continue
		}
		matching = append(matching, e)
	}
	entries = matching
	if len(entries) == 0 {
		return
	}
	if h.Auth == store.AuthAsk || h.CredentialID == nil {
		s.failAllEntries(hr, entries, u, h, "no saved credentials for this host", ReconnectReasonNoCredential)
		return
	}
	hostKey, err := s.store.HostKey(ctx, ownerID, hostID)
	if errors.Is(err, store.ErrNotFound) {
		s.failAllEntries(hr, entries, u, h, "host key is not pinned", ReconnectReasonNoHostKey)
		return
	}
	if err != nil {
		return
	}

	for !s.opening.acquire(ownerID) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	defer s.opening.release(ownerID)

	target, jumpCfg, err := s.storedTargetWithJumpConfig(ctx, h)
	if err != nil {
		switch {
		case ctx.Err() != nil, errors.Is(err, errGateBusy):
			return
		case errors.Is(err, store.ErrNotFound):
			s.failAllEntries(hr, entries, u, h, "no saved credentials for this host", ReconnectReasonNoCredential)
		case errors.Is(err, errJumpGone), errors.Is(err, errJumpChained), errors.Is(err, errJumpNoCredential), errors.Is(err, errJumpNotTrusted):
			s.failAllEntries(hr, entries, u, h, jumpReason(err), ReconnectReasonJumpFailed)
		}
		return
	}
	if jumpCfg != "" {
		var jumpMatching []*reconnectEntry
		for _, e := range entries {
			if e.jumpConfig != "" && e.jumpConfig != jumpCfg {
				s.removeEntryFromHost(hr, e)
				s.failReconnectEntry(e, u, h, "host configuration changed", ReconnectReasonHostChanged)
				continue
			}
			jumpMatching = append(jumpMatching, e)
		}
		entries = jumpMatching
		if len(entries) == 0 {
			return
		}
	}

	// 3. Dial the host ONCE for all sessions in this host group.
	dialed, err := sshx.Dial(ctx, s.guard, *target)
	if err != nil {
		if hr.ctx.Err() != nil {
			return
		}
		if reason, code, permanent := classifyReconnectDialError(err); permanent {
			s.failAllEntries(hr, entries, u, h, reason, code)
		}
		return
	}
	probeClient := dialed.Client
	defer func() {
		if probeClient != nil {
			probeClient.Close()
		}
	}()

	if afterDial != nil {
		afterDial(ownerID, hostID)
	}

	// Re-verify target host ConnVersion after dial (a jump host edit commits
	// under the jump host's gate and increments the target host's ConnVersion).
	if verr := s.checkReconnectHostVersion(ctx, ownerID, hostID, dialConnVer, curCfg, dialTmuxSock); verr != nil {
		switch {
		case errors.Is(verr, errReconnectHostGone):
			s.failAllEntries(hr, entries, u, nil, "host was deleted", ReconnectReasonHostGone)
		case errors.Is(verr, errReconnectHostChanged):
			s.failAllEntries(hr, entries, u, h, "host configuration changed", ReconnectReasonHostChanged)
		}
		return
	}

	// Drop any entries whose reconnect window expired while dialing.
	nowAfterDial := s.reconnects.now()
	var liveEntries []*reconnectEntry
	for _, e := range entries {
		if !nowAfterDial.Before(e.deadline) {
			s.removeEntryFromHost(hr, e)
			s.failReconnectEntry(e, u, h, "reconnect window exceeded", ReconnectReasonWindowExceeded)
			continue
		}
		liveEntries = append(liveEntries, e)
	}
	entries = liveEntries
	if len(entries) == 0 {
		return
	}

	// 4. Probe remote tmux / herdr sessions once per multiplexer kind on probeClient.
	needTmux, needHerdr := false, false
	for _, e := range entries {
		p, _ := e.sess.MuxSnapshot()
		if p == store.PersistTmux {
			needTmux = true
		} else if p == store.PersistHerdr {
			needHerdr = true
		}
	}
	var tmuxInstalled bool
	var tmuxList []tmuxSession
	if needTmux {
		pctx, pcancel := context.WithTimeout(ctx, probeTimeout)
		var terr error
		tmuxInstalled, tmuxList, terr = tmuxSessions(pctx, probeClient, dialTmuxSock)
		pcancel()
		if terr != nil {
			return // transient probe failure; retry next cycle
		}
	}
	tmuxListHasIDs := slices.ContainsFunc(tmuxList, func(m tmuxSession) bool { return m.ID != "" })

	var herdrInstalled bool
	var herdrList []herdr.SessionInfo
	if needHerdr {
		pctx, pcancel := context.WithTimeout(ctx, probeTimeout)
		var herr error
		herdrList, herr = herdr.Discover(pctx, probeClient)
		pcancel()
		switch {
		case errors.Is(herr, herdr.ErrNotInstalled):
			herdrInstalled = false
		case herr != nil:
			return // transient probe failure; retry next cycle
		default:
			herdrInstalled = true
		}
	}

	// Partition into still-present vs gone on the host (verifying bound identity).
	var present []*reconnectEntry
	for _, e := range entries {
		if e.sess.State() != term.StateReconnecting || e.sess.ConnGen() != e.connGen {
			s.removeEntryFromHost(hr, e)
			continue
		}
		p, muxName := e.sess.MuxSnapshot()
		exists := false
		switch p {
		case store.PersistTmux:
			if tmuxInstalled {
				boundID := e.sess.CurrentTmuxSessionID()
				boundPID, boundSock := e.sess.CurrentTmuxServerIdentity()
				switch {
				case !tmuxSessionIDRE.MatchString(boundID):
					// Unbound tmux sessions must never fall back to name-only matching.
					exists = false
				case tmuxListHasIDs:
					for _, m := range tmuxList {
						if m.ID != boundID {
							continue
						}
						if boundPID != "" && m.ServerPID != boundPID {
							continue
						}
						if boundSock != "" && m.SocketPath != boundSock {
							continue
						}
						exists = true
						if m.Name != "" && m.Name != muxName {
							e.sess.SetTmuxSession(m.Name)
						}
						break
					}
				default:
					// Legacy/mock list-sessions without IDs: if the name is present,
					// verify its #{session_id} explicitly before reattaching.
					if slices.ContainsFunc(tmuxList, func(m tmuxSession) bool { return m.Name == muxName }) {
						rctx, rcancel := context.WithTimeout(ctx, probeTimeout)
						idRes, ierr := sshx.Exec(rctx, probeClient, tmuxResolveSessionByIDCommandWithSocket(boundID, tmuxSocketOf(e.sess)), 256, sshx.ExecOptions{})
						rcancel()
						if ierr != nil {
							var xe *sshx.ExitError
							out := strings.TrimSpace(string(idRes.Out))
							if errors.As(ierr, &xe) && (xe.Status == 11 || out == "missing") {
								exists = false
							} else {
								return // transient or ambiguous probe error; retry next cycle
							}
						} else {
							rid, rpid, rsock, rname := parseTmuxSessionIdentityWithName(string(idRes.Out))
							exists = rid == boundID &&
								(boundPID == "" || rpid == boundPID) &&
								(boundSock == "" || rsock == boundSock)
							if exists && rname != "" && rname != muxName {
								e.sess.SetTmuxSession(rname)
							}
						}
					}
				}
			}
		case store.PersistHerdr:
			if herdrInstalled {
				isDef := muxName == "" || muxName == "default"
				boundSock, boundDir := e.sess.CurrentHerdrIdentity()
				for _, m := range herdrList {
					if !m.Running || !((isDef && m.Default) || (!isDef && !m.Default && m.Name == muxName)) {
						continue
					}
					if m.SocketPath == "" {
						continue
					}
					// Any bound field missing from the new probe is treated as a mismatch.
					if boundSock != "" && m.SocketPath != boundSock {
						continue
					}
					if boundDir != "" && m.SessionDir != boundDir {
						continue
					}
					e.herdrSocketPath = m.SocketPath
					e.herdrSessionDir = m.SessionDir
					exists = true
					break
				}
			}
		}
		if !exists {
			s.removeEntryFromHost(hr, e)
			s.failReconnectEntry(e, u, h, "session no longer exists on host", ReconnectReasonSessionNotFound)
			continue
		}
		present = append(present, e)
	}
	if len(present) == 0 {
		return
	}

	// 5. Reattach each surviving session sequentially. The first reuses probeClient;
	// additional sessions open their own SSH transport now that the host is known up.
	for i, e := range present {
		if hr.ctx.Err() != nil {
			return
		}
		if e.sess.State() != term.StateReconnecting || e.sess.ConnGen() != e.connGen {
			s.removeEntryFromHost(hr, e)
			continue
		}
		if !s.reconnects.now().Before(e.deadline) {
			s.removeEntryFromHost(hr, e)
			s.failReconnectEntry(e, u, h, "reconnect window exceeded", ReconnectReasonWindowExceeded)
			continue
		}
		if beforeReattach != nil {
			beforeReattach(e.sess)
		}
		// Re-check login, account status, and host ConnVersion right before
		// dialing/reattaching.
		if u2, lerr := s.checkReconnectLogin(ctx, ownerID); lerr != nil {
			switch {
			case errors.Is(lerr, errReconnectUserDisabled):
				s.failAllEntries(hr, present[i:], u2, h, "account is disabled", ReconnectReasonUserDisabled)
			case errors.Is(lerr, errReconnectNoLogin):
				s.failAllEntries(hr, present[i:], u2, h, "signed out", ReconnectReasonNoLogin)
			}
			return
		}
		if verr := s.checkReconnectHostVersion(ctx, ownerID, hostID, dialConnVer, curCfg, dialTmuxSock); verr != nil {
			switch {
			case errors.Is(verr, errReconnectHostGone):
				s.failAllEntries(hr, present[i:], u, nil, "host was deleted", ReconnectReasonHostGone)
			case errors.Is(verr, errReconnectHostChanged):
				s.failAllEntries(hr, present[i:], u, h, "host configuration changed", ReconnectReasonHostChanged)
			}
			return
		}

		var client *ssh.Client
		if probeClient != nil {
			client = probeClient
			probeClient = nil
		} else {
			dctx, dcancel := context.WithTimeout(hr.ctx, reconnectAttemptTimeout)
			nextDial, derr := sshx.Dial(dctx, s.guard, *target)
			dcancel()
			if derr != nil {
				if hr.ctx.Err() != nil {
					return
				}
				if reason, code, permanent := classifyReconnectDialError(derr); permanent {
					s.failAllEntries(hr, present[i:], u, h, reason, code)
				}
				return
			}
			client = nextDial.Client
			if verr := s.checkReconnectHostVersion(ctx, ownerID, hostID, dialConnVer, curCfg, dialTmuxSock); verr != nil {
				client.Close()
				switch {
				case errors.Is(verr, errReconnectHostGone):
					s.failAllEntries(hr, present[i:], u, nil, "host was deleted", ReconnectReasonHostGone)
				case errors.Is(verr, errReconnectHostChanged):
					s.failAllEntries(hr, present[i:], u, h, "host configuration changed", ReconnectReasonHostChanged)
				}
				return
			}
		}

		s.observeSSHBusy(client, hostID)
		rctx, rcancel := context.WithTimeout(hr.ctx, reconnectAttemptTimeout)
		rerr := s.terms.Reattach(rctx, e.sess, client, term.ReattachOptions{
			HerdrSocketPath: e.herdrSocketPath,
			HerdrSessionDir: e.herdrSessionDir,
			Now:             s.reconnects.now,
			PreExec: func(pctx context.Context) error {
				if _, err := s.checkReconnectLogin(pctx, ownerID); err != nil {
					return err
				}
				return s.checkReconnectHostVersion(pctx, ownerID, hostID, dialConnVer, curCfg, dialTmuxSock)
			},
			BeforeInstall: func(ictx context.Context) (func(), error) {
				if beforeInstall != nil {
					beforeInstall(e.sess)
				}
				s.loginRevokeMu.RLock()
				if _, err := s.checkReconnectLogin(ictx, ownerID); err != nil {
					s.loginRevokeMu.RUnlock()
					return nil, err
				}
				if err := s.checkReconnectHostVersion(ictx, ownerID, hostID, dialConnVer, curCfg, dialTmuxSock); err != nil {
					s.loginRevokeMu.RUnlock()
					return nil, err
				}
				if hr.ctx.Err() != nil {
					s.loginRevokeMu.RUnlock()
					return nil, hr.ctx.Err()
				}
				return s.loginRevokeMu.RUnlock, nil
			},
		})
		rcancel()
		if rerr != nil {
			sshx.SetBusyObserver(client, nil)
			switch {
			case errors.Is(rerr, errReconnectNoLogin):
				s.failAllEntries(hr, present[i:], u, h, "signed out", ReconnectReasonNoLogin)
				return
			case errors.Is(rerr, errReconnectUserDisabled):
				s.failAllEntries(hr, present[i:], u, h, "account is disabled", ReconnectReasonUserDisabled)
				return
			case errors.Is(rerr, errReconnectHostChanged):
				s.failAllEntries(hr, present[i:], u, h, "host configuration changed", ReconnectReasonHostChanged)
				return
			case errors.Is(rerr, errReconnectHostGone):
				s.failAllEntries(hr, present[i:], u, nil, "host was deleted", ReconnectReasonHostGone)
				return
			case errors.Is(rerr, term.ErrReconnectExpired):
				s.removeEntryFromHost(hr, e)
				s.failReconnectEntry(e, u, h, "reconnect window exceeded", ReconnectReasonWindowExceeded)
				continue
			case errors.Is(rerr, term.ErrRemoteSessionGone):
				s.removeEntryFromHost(hr, e)
				s.failReconnectEntry(e, u, h, "session no longer exists on host", ReconnectReasonSessionNotFound)
				continue
			case errors.Is(rerr, term.ErrClosed), errors.Is(rerr, term.ErrClosing):
				s.removeEntryFromHost(hr, e)
				continue
			}
			return // transient attach error or immediate exit; keep remaining sessions in loop
		}

		newGen := e.sess.ConnGen()
		if afterReattach != nil {
			afterReattach(e.sess)
		}
		s.removeEntryFromHost(hr, e)
		s.broadcastSessionState(e.sess)

		// Post-reattach hooks (mirroring restore.go).
		switch e.sess.CurrentPersistence() {
		case store.PersistHerdr:
			s.startHerdrWatch(e.sess, h)
		case store.PersistTmux:
			s.bindTmuxSessionIDOnAttach(hr.ctx, e.sess)
			s.readTmuxPrefixOnAttach(hr.ctx, e.sess)
			s.startTmuxWatch(e.sess, h)
		}
		s.notifyCorraldConnected(ownerID, hostID, u.Username, h.Username, hostKey.Fingerprint, e.sess.Client())
		go e.sess.Redraw()

		// Keep open_tabs fresh.
		snap := e.sess.Snapshot()
		var idle int64
		if !snap.IdleSince.IsZero() {
			idle = snap.IdleSince.Unix()
		}
		kctx, kcancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = s.store.KeepTabs(kctx, []store.TabState{{
			SessionID: e.sess.ID,
			OwnerID:   ownerID,
			AliveAt:   time.Now().Unix(),
			IdleSince: idle,
			Cols:      snap.Cols,
			Rows:      snap.Rows,
		}})
		kcancel()

		s.scheduleReconnectAudit(e, newGen, u, h)
	}
}

// scheduleReconnectAudit defers session.reconnect until the newly attached
// process runs stably for stableWait (default 2s). If the process exits early
// (delayed failure after the 200ms pre-publish check), it audits
// session.reconnect_failed instead of session.reconnect.
func (s *Server) scheduleReconnectAudit(e *reconnectEntry, newGen uint64, u *store.User, h *store.Host) {
	rm := &s.reconnects
	stableWait := rm.stableWait()
	stopCh := e.sess.ConnStop(newGen)
	rm.wg.Add(1)
	go func() {
		defer rm.wg.Done()
		timer := time.NewTimer(stableWait)
		defer timer.Stop()
		select {
		case <-timer.C:
			if e.sess.State() == term.StateRunning && e.sess.ConnGen() == newGen {
				s.auditReconnectSuccess(e, u, h)
			}
		case <-stopCh:
			ev := e.sess.StateEvent()
			if ev.State == term.StateExited || ev.State == term.StateLost {
				reason := ev.Reason
				code := ev.ReasonCode
				if ev.State == term.StateExited {
					if ev.ExitCode == 11 || ev.ExitCode == 127 {
						reason = "session no longer exists on host"
						code = ReconnectReasonSessionNotFound
					} else {
						reason = fmt.Sprintf("remote attach exited with status %d", ev.ExitCode)
						code = ReconnectReasonAttachExited
					}
				} else {
					if reason == "" {
						reason = "connection lost"
					}
					if code == "" {
						code = "connection_lost"
					}
				}
				s.auditReconnectFailed(e, u, h, reason, code)
			}
		case <-rm.ctx.Done():
			return
		}
	}()
}

func classifyReconnectDialError(err error) (reason, code string, permanent bool) {
	var hk *sshx.HostKeyChangedError
	if errors.As(err, &hk) {
		var je *sshx.JumpError
		if errors.As(err, &je) {
			return "jump host key mismatch", ReconnectReasonHostKeyMismatch, true
		}
		return "host key mismatch", ReconnectReasonHostKeyMismatch, true
	}
	if errors.Is(err, sshx.ErrAuthFailed) {
		var je *sshx.JumpError
		if errors.As(err, &je) {
			return "jump host authentication failed", ReconnectReasonAuthFailed, true
		}
		return "authentication failed", ReconnectReasonAuthFailed, true
	}
	if errors.Is(err, netguard.ErrForbidden) {
		return "host address is not allowed", ReconnectReasonNetworkForbidden, true
	}
	return "", "", false
}

func (s *Server) auditReconnectSuccess(e *reconnectEntry, u *store.User, h *store.Host) {
	ctx, cancel := s.endCtx()
	defer cancel()
	uid := e.sess.OwnerID
	uname := ""
	if u != nil {
		uname = u.Username
	}
	target := fmt.Sprintf("host %d", e.sess.HostID)
	if h != nil {
		target = hostTarget(h)
	}
	persistence, muxName := e.sess.MuxSnapshot()
	dur := max(0, s.reconnects.now().Sub(e.disconnectedAt))
	detail := map[string]any{
		"session":         e.sess.ID,
		"kind":            persistence,
		"name":            muxName,
		"attempts":        e.attempts,
		"disconnected_ms": dur.Milliseconds(),
	}
	if err := s.store.Audit(ctx, &uid, uname, "session.reconnect", target, "", detail); err != nil {
		s.log.Error("audit write failed", "action", "session.reconnect", "err", err)
	}
}

func (s *Server) auditReconnectFailed(e *reconnectEntry, u *store.User, h *store.Host, reason, code string) {
	ctx, cancel := s.endCtx()
	defer cancel()
	uid := e.sess.OwnerID
	if u == nil {
		u, _ = s.store.UserByID(ctx, uid)
	}
	uname := ""
	if u != nil {
		uname = u.Username
	}
	target := fmt.Sprintf("host %d", e.sess.HostID)
	if h != nil {
		target = hostTarget(h)
	} else if e.sess.HostName != "" {
		target = e.sess.HostName
	}
	persistence, muxName := e.sess.MuxSnapshot()
	dur := max(0, s.reconnects.now().Sub(e.disconnectedAt))
	detail := map[string]any{
		"session":         e.sess.ID,
		"kind":            persistence,
		"name":            muxName,
		"attempts":        e.attempts,
		"disconnected_ms": dur.Milliseconds(),
		"reason":          code,
		"detail":          reason,
	}
	if err := s.store.Audit(ctx, &uid, uname, "session.reconnect_failed", target, "", detail); err != nil {
		s.log.Error("audit write failed", "action", "session.reconnect_failed", "err", err)
	}
}

// POST /api/sessions/{id}/reconnect triggers an immediate reconnect attempt for
// a session currently in StateReconnecting (sharing the host's reconnect loop).
func (s *Server) apiReconnectSession(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := r.PathValue("id")
	sess, err := s.terms.Get(u.ID, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	st := sess.State()
	if st == term.StateRunning {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": st})
		return
	}
	if st != term.StateReconnecting {
		writeError(w, http.StatusConflict, "not_reconnecting", "session is not reconnecting")
		return
	}
	if !s.retryReconnectNow(u.ID, sess.HostID) {
		writeError(w, http.StatusConflict, "not_reconnecting", "session is not reconnecting")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": st})
}
