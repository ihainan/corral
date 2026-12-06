package web

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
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

var defaultReconnectBackoffs = []time.Duration{
	2 * time.Second,
	5 * time.Second,
	10 * time.Second,
	30 * time.Second,
	60 * time.Second,
}

type reconnectManager struct {
	mu      sync.Mutex
	ctx     context.Context
	stop    context.CancelFunc
	stopped bool
	hosts   map[[2]int64]*hostReconnect
	wg      sync.WaitGroup

	// Optional test hooks (nil in production).
	backoffs  []time.Duration
	jitterFn  func(time.Duration) time.Duration
	nowFn     func() time.Time
	onLoopNew func(ownerID, hostID int64)
}

type hostReconnect struct {
	key      [2]int64
	ctx      context.Context
	cancel   context.CancelFunc
	wake     chan struct{}
	sessions map[string]*reconnectEntry
	attempt  int   // upcoming 1-based attempt number
	nextAt   int64 // unix ms of next scheduled attempt (0 while attempting)
}

type reconnectEntry struct {
	sess           *term.Session
	disconnectedAt time.Time
	deadline       time.Time
	attempts       int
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

func (rm *reconnectManager) delayFor(idx int) time.Duration {
	rm.mu.Lock()
	d := rm.delayForLocked(idx)
	rm.mu.Unlock()
	return d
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
	for _, hr := range rm.hosts {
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
			hr.cancel()
		}
	}
	rm.mu.Unlock()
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
// host's loop, the loop is cancelled.
func (s *Server) removeReconnectingSession(sess *term.Session) {
	if sess == nil {
		return
	}
	rm := &s.reconnects
	key := [2]int64{sess.OwnerID, sess.HostID}
	rm.mu.Lock()
	if hr := rm.hosts[key]; hr != nil {
		delete(hr.sessions, sess.ID)
		if len(hr.sessions) == 0 {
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

// broadcastSessionState pushes a session's current state to /api/events/ws.
func (s *Server) broadcastSessionState(sess *term.Session) {
	if s == nil || s.events == nil || sess == nil {
		return
	}
	s.events.BroadcastSessionState(sess.OwnerID, sess.HostID, sess.ID, sess.StateEvent())
}

// canAutoReconnect checks restore.go-equivalent preconditions for a dropped session.
func (s *Server) canAutoReconnect(ctx context.Context, sess *term.Session) bool {
	if s.closed.Load() || s.terms.Closing() {
		return false
	}
	if s.cfg.EffectiveReconnectWindow() <= 0 {
		return false
	}
	persistence, muxName := sess.MuxSnapshot()
	if persistence != store.PersistTmux && persistence != store.PersistHerdr {
		return false
	}
	if persistence == store.PersistTmux && !tmuxNameRE.MatchString(muxName) {
		return false
	}
	u, err := s.store.UserByID(ctx, sess.OwnerID)
	if err != nil || u.Disabled || u.MustChangePassword {
		return false
	}
	ok, err := s.auth.HasLogin(ctx, sess.OwnerID)
	if err != nil || !ok {
		return false
	}
	h, err := s.store.Host(ctx, sess.OwnerID, sess.HostID)
	if err != nil || hostConfig(h) != sess.HostConfig {
		return false
	}
	if h.Auth == store.AuthAsk || h.CredentialID == nil {
		return false
	}
	if _, err := s.store.HostKey(ctx, sess.OwnerID, sess.HostID); err != nil {
		return false
	}
	if h.JumpHostID != nil {
		jh, err := s.store.Host(ctx, sess.OwnerID, *h.JumpHostID)
		if err != nil || jh.JumpHostID != nil || jh.Auth == store.AuthAsk || jh.CredentialID == nil {
			return false
		}
		if _, err := s.store.HostKey(ctx, sess.OwnerID, jh.ID); err != nil {
			return false
		}
	}
	return true
}

// onSessionLost is wired to term.Manager.OnLost. When a recoverable tmux/herdr
// session loses its SSH transport and meets reconnect preconditions, it moves
// the session to StateReconnecting and joins (or starts) the per-host loop.
func (s *Server) onSessionLost(sess *term.Session, oldClient *ssh.Client) bool {
	pctx, cancel := context.WithTimeout(s.reconnects.ctx, reconnectPrecheckTime)
	eligible := s.canAutoReconnect(pctx, sess)
	cancel()
	if !eligible {
		return false
	}

	window := s.cfg.EffectiveReconnectWindow()
	if window <= 0 {
		return false
	}
	rm := &s.reconnects
	now := rm.now()
	key := [2]int64{sess.OwnerID, sess.HostID}

	rm.mu.Lock()
	if rm.stopped || s.terms.Closing() {
		rm.mu.Unlock()
		return false
	}
	hr := rm.hosts[key]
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

	if !sess.EnterReconnecting(now, attempt, nextAt) {
		rm.mu.Unlock()
		return false
	}

	entry := &reconnectEntry{
		sess:           sess,
		disconnectedAt: now,
		deadline:       now.Add(window),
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
		hr.cancel()
		rm.mu.Lock()
		if rm.hosts[hr.key] == hr {
			delete(rm.hosts, hr.key)
		}
		rm.mu.Unlock()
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
	for id, e := range hr.sessions {
		if e.sess.State() != term.StateReconnecting {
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
	if len(active) > 0 {
		hr.nextAt = 0
	}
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
	if rm.stopped || hr.ctx.Err() != nil {
		rm.mu.Unlock()
		return 0, nil, false
	}
	var remaining []*reconnectEntry
	var earliest time.Time
	for id, e := range hr.sessions {
		if e.sess.State() != term.StateReconnecting {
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
		rm.mu.Unlock()
		return 0, expired, false
	}
	rm.mu.Unlock()

	d := rm.delayFor(nextBackoffIdx)
	if until := earliest.Sub(now); until < d {
		d = max(0, until)
	}
	nextAt := now.Add(d).UnixMilli()

	rm.mu.Lock()
	hr.attempt++
	attemptNum := hr.attempt
	hr.nextAt = nextAt
	still := make([]*term.Session, 0, len(hr.sessions))
	for _, e := range hr.sessions {
		if e.sess.State() == term.StateReconnecting {
			still = append(still, e.sess)
		}
	}
	rm.mu.Unlock()

	for _, sess := range still {
		if sess.UpdateReconnect(attemptNum, nextAt) {
			s.broadcastSessionState(sess)
		}
	}
	return d, expired, len(still) > 0
}

func (s *Server) removeEntriesFromHost(hr *hostReconnect, ids ...string) {
	rm := &s.reconnects
	rm.mu.Lock()
	for _, id := range ids {
		delete(hr.sessions, id)
	}
	rm.mu.Unlock()
}

func (s *Server) failAllEntries(hr *hostReconnect, entries []*reconnectEntry, u *store.User, h *store.Host, reason, code string) {
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		ids = append(ids, e.sess.ID)
	}
	s.removeEntriesFromHost(hr, ids...)
	for _, e := range entries {
		s.failReconnectEntry(e, u, h, reason, code)
	}
}

func (s *Server) failReconnectEntry(e *reconnectEntry, u *store.User, h *store.Host, reason, code string) {
	if e.sess.State() != term.StateReconnecting {
		return
	}
	e.sess.FailReconnect(reason, code)
	s.auditReconnectFailed(e, u, h, reason, code)
}

func (s *Server) attemptHostReconnect(hr *hostReconnect, entries []*reconnectEntry, _ int) {
	ownerID, hostID := hr.key[0], hr.key[1]
	ctx, cancel := context.WithTimeout(hr.ctx, reconnectAttemptTimeout)
	defer cancel()

	// 1. Verify user is still active and signed in.
	u, err := s.store.UserByID(ctx, ownerID)
	if err != nil {
		return // transient DB or cancelled
	}
	if u.Disabled || u.MustChangePassword {
		s.failAllEntries(hr, entries, u, nil, "account is disabled", ReconnectReasonUserDisabled)
		return
	}
	loggedIn, err := s.auth.HasLogin(ctx, ownerID)
	if err != nil {
		return
	}
	if !loggedIn {
		s.failAllEntries(hr, entries, u, nil, "signed out", ReconnectReasonNoLogin)
		return
	}

	// 2. Verify host, credentials, and host key.
	h, err := s.store.Host(ctx, ownerID, hostID)
	if errors.Is(err, store.ErrNotFound) {
		s.failAllEntries(hr, entries, u, nil, "host was deleted", ReconnectReasonHostGone)
		return
	}
	if err != nil {
		return
	}
	curCfg := hostConfig(h)
	var matching []*reconnectEntry
	for _, e := range entries {
		if e.sess.HostConfig != curCfg {
			s.removeEntriesFromHost(hr, e.sess.ID)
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

	// Acquire host gate and user open slot for dialing (same ordering as restore.go).
	releaseGate, err := s.hostGate.acquire(ctx, [2]int64{ownerID, hostID})
	if err != nil {
		return // busy or cancelled; retry next cycle
	}
	defer releaseGate()

	for !s.opening.acquire(ownerID) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	defer s.opening.release(ownerID)

	target, err := s.storedTarget(ctx, h)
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
		tmuxInstalled, tmuxList, terr = tmuxSessions(pctx, probeClient)
		pcancel()
		if terr != nil {
			return // transient probe failure; retry next cycle
		}
	}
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

	// Partition into still-present vs gone on the host.
	var present []*reconnectEntry
	for _, e := range entries {
		if e.sess.State() != term.StateReconnecting {
			s.removeEntriesFromHost(hr, e.sess.ID)
			continue
		}
		p, muxName := e.sess.MuxSnapshot()
		exists := false
		switch p {
		case store.PersistTmux:
			exists = tmuxInstalled && slices.ContainsFunc(tmuxList, func(m tmuxSession) bool { return m.Name == muxName })
		case store.PersistHerdr:
			isDef := muxName == "" || muxName == "default"
			exists = herdrInstalled && slices.ContainsFunc(herdrList, func(m herdr.SessionInfo) bool {
				return m.Running && ((isDef && m.Default) || (!isDef && !m.Default && m.Name == muxName))
			})
		}
		if !exists {
			s.removeEntriesFromHost(hr, e.sess.ID)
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
		if e.sess.State() != term.StateReconnecting {
			s.removeEntriesFromHost(hr, e.sess.ID)
			continue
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
		}

		s.observeSSHBusy(client, hostID)
		rctx, rcancel := context.WithTimeout(hr.ctx, reconnectAttemptTimeout)
		rerr := s.terms.Reattach(rctx, e.sess, client)
		rcancel()
		if rerr != nil {
			sshx.SetBusyObserver(client, nil)
			if errors.Is(rerr, term.ErrClosed) || errors.Is(rerr, term.ErrClosing) {
				s.removeEntriesFromHost(hr, e.sess.ID)
				continue
			}
			return // transient attach error; keep remaining sessions in loop
		}

		s.removeEntriesFromHost(hr, e.sess.ID)
		s.broadcastSessionState(e.sess)

		// Post-reattach hooks (mirroring restore.go).
		switch e.sess.CurrentPersistence() {
		case store.PersistHerdr:
			go s.watchHerdr(e.sess, h)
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

		s.auditReconnectSuccess(e, u, h)
	}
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
	s.retryReconnectNow(u.ID, sess.HostID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": st})
}
