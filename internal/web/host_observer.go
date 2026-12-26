package web

// HostObserver: per-host background multi-instance (herdr + tmux) agent
// auto-discovery, pure-shell diversion, local-only Git landed probing, and
// incremental /api/events/ws delta broadcast — all without opening any remote
// PTY or allocating any 2 MiB terminal ring buffer.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	maxObserverDials            = 3
	observerDialTimeout         = 10 * time.Second
	observerScanTimeout         = 15 * time.Second
	observerIntervalActive      = 5 * time.Second
	observerIntervalIdle        = 15 * time.Second
	observerIntervalNoViewer    = 60 * time.Second
	observerMetaCacheTTL        = 2 * time.Minute
	observerHerdrSnapTimeout    = 8 * time.Second
	observerUserResyncInterval  = 30 * time.Second
	observerMaxDiscoveredShells = 128
)

// DiscoveredShell describes a pure-shell (zero coding agents) persistent
// multiplexer session discovered on a host and diverted to /t Terminal page.
type DiscoveredShell struct {
	HostID            int64  `json:"host_id"`
	HostName          string `json:"host_name"`
	MuxKind           string `json:"mux_kind"` // "herdr" | "tmux"
	SessionName       string `json:"session_name"`
	SessionID         string `json:"session_id,omitempty"`
	SocketPath        string `json:"socket_path,omitempty"`
	ServerID          string `json:"server_id,omitempty"`
	SessionDir        string `json:"session_dir,omitempty"`
	SourceLabel       string `json:"source_label,omitempty"`
	Panes             int    `json:"panes"`
	AttachedSessionID string `json:"attached_session_id,omitempty"`
}

// observerHostEligible enforces the HostObserver admission filter:
// only hosts with AutoDiscoverAgents=true and EvaluateHostAccess.CanDialUnattended=true
// (access_state == "ready" && host_key_trusted && jump host ready) are eligible.
func observerHostEligible(h *store.Host, jump *store.Host) (bool, string) {
	if h == nil {
		return false, "nil_host"
	}
	if !h.AutoDiscoverAgents {
		return false, "auto_discover_disabled"
	}
	dec := EvaluateHostAccess(h, jump)
	if !dec.CanDialUnattended {
		return false, dec.AccessState
	}
	return true, store.AccessReady
}

// observerBackoffDelay returns the exponential retry backoff on observer dial
// or scan failures: 15s -> 1m -> 5m (capped at 5m).
func observerBackoffDelay(failures int) time.Duration {
	switch {
	case failures <= 0:
		return 0
	case failures == 1:
		return 15 * time.Second
	case failures == 2:
		return time.Minute
	default:
		return 5 * time.Minute
	}
}

// observerPollInterval implements the three-tier cadence:
//   - 5s when a viewer is connected and at least one agent is running/blocked
//   - 15s when a viewer is connected and all agents are idle
//   - 60s when no browser viewer is connected
func observerPollInterval(hasViewer, hasActiveOrAttention bool) time.Duration {
	if !hasViewer {
		return observerIntervalNoViewer
	}
	if hasActiveOrAttention {
		return observerIntervalActive
	}
	return observerIntervalIdle
}

type hostMetaCacheEntry struct {
	title     string
	updatedAt int64
	cachedAt  time.Time
}

type hostMetaCache struct {
	mu      sync.Mutex
	entries map[string]hostMetaCacheEntry
}

func (c *hostMetaCache) get(key string, now time.Time) (string, int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return "", 0, false
	}
	e, ok := c.entries[key]
	if !ok || now.Sub(e.cachedAt) >= observerMetaCacheTTL {
		return "", 0, false
	}
	return e.title, e.updatedAt, true
}

func (c *hostMetaCache) put(key, title string, updatedAt int64, now time.Time) {
	if key == "" {
		return
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]hostMetaCacheEntry{}
	}
	c.entries[key] = hostMetaCacheEntry{
		title:     title,
		updatedAt: updatedAt,
		cachedAt:  now,
	}
	c.mu.Unlock()
}

type hostObserverKey struct {
	ownerID int64
	hostID  int64
}

type hostObserver struct {
	mgr     *hostObserverManager
	key     hostObserverKey
	cancel  context.CancelFunc
	wakeCh  chan struct{}
	stopped chan struct{}

	scanMu sync.Mutex // serializes ScanOnce for this host

	mu               sync.Mutex
	host             *store.Host
	hostCfg          string
	ownedClient      *ssh.Client // SSH client dialed by observer itself (nil when borrowing)
	client           *ssh.Client // active SSH client (either ownedClient or borrowed)
	borrowedClient   bool
	hostKeyFrozen    bool
	failCount        int
	backoffUntil     time.Time
	sessions         map[string]*term.Session // obs_* ID -> *term.Session
	shells           []DiscoveredShell
	tmuxTrackers     map[string]*tmuxSessionTracker // identity key -> tracker
	herdrSnaps       map[string]*herdr.Snapshot     // obs_* ID -> latest snapshot
	herdrSnapAt      map[string]time.Time
	herdrTimes       map[string]*agentTimes
	cachedHerdrList  []herdr.SessionInfo
	cachedHerdrAt    time.Time
	prevAgentStatus  map[string]string // obsID+"\x00"+pane -> last status (for completion -> git landed trigger)
	lastEmittedHash  map[string]string // exposed obs_* ID -> canonical Info SHA-256
	lastEmittedShell int
	metaCache        hostMetaCache
	hasActiveAgent   bool
}

type hostObserverManager struct {
	s       *Server
	ctx     context.Context
	cancel  context.CancelFunc
	dialSem chan struct{}
	wg      sync.WaitGroup

	gitLanded gitLandedCache

	mu        sync.Mutex
	closed    bool
	hosts     map[hostObserverKey]*hostObserver
	bySessID  map[string]*term.Session // obs_* ID -> *term.Session
	sessOwner map[string]int64         // obs_* ID -> ownerID
	userSync  map[int64]time.Time

	// Test hooks (nil in production).
	nowFn           func() time.Time
	dialFn          func(ctx context.Context, ownerID, hostID int64, h *store.Host) (*ssh.Client, error)
	probeFn         func(ctx context.Context, client *ssh.Client, configuredTmuxSocket string) ([]byte, error)
	herdrSnapFn     func(ctx context.Context, client *ssh.Client, socketPath string) (*herdr.Snapshot, error)
	gitLandedFn     func(ctx context.Context, client *ssh.Client, dirs []string, now time.Time) (map[string]*GitLandedInfo, error)
	hasActiveLoginF func(ctx context.Context, ownerID int64) bool
}

func newHostObserverManager(s *Server) *hostObserverManager {
	ctx, cancel := context.WithCancel(context.Background())
	return &hostObserverManager{
		s:         s,
		ctx:       ctx,
		cancel:    cancel,
		dialSem:   make(chan struct{}, maxObserverDials),
		hosts:     map[hostObserverKey]*hostObserver{},
		bySessID:  map[string]*term.Session{},
		sessOwner: map[string]int64{},
		userSync:  map[int64]time.Time{},
	}
}

func (m *hostObserverManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *hostObserverManager) Begin() {
	// Observers are spawned on demand per eligible host when users connect or
	// query sessions/hosts so idle or test gateways never dial unprompted.
}

func (m *hostObserverManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.cancel()
	obsList := make([]*hostObserver, 0, len(m.hosts))
	for _, ob := range m.hosts {
		obsList = append(obsList, ob)
	}
	m.hosts = map[hostObserverKey]*hostObserver{}
	m.bySessID = map[string]*term.Session{}
	m.sessOwner = map[string]int64{}
	m.mu.Unlock()

	for _, ob := range obsList {
		ob.cancel()
	}
	m.wg.Wait()
	for _, ob := range obsList {
		ob.closeOwnedClient()
		ob.clearAllObservedLocked()
	}
}

func (m *hostObserverManager) hasViewerForUser(ownerID int64) bool {
	if m == nil || m.s == nil || m.s.events == nil {
		return false
	}
	return m.s.events.HasConnectedUser(ownerID)
}

func (m *hostObserverManager) hasActiveLogin(ctx context.Context, ownerID int64) bool {
	if m == nil {
		return false
	}
	if m.hasActiveLoginF != nil {
		return m.hasActiveLoginF(ctx, ownerID)
	}
	if m.hasViewerForUser(ownerID) {
		return true
	}
	if m.s == nil || m.s.store == nil {
		return false
	}
	// If the user has running sessions or active viewer, keep observing.
	if len(m.s.terms.List(ownerID)) > 0 {
		return true
	}
	return false
}

// EnsureUserObserved reconciles all eligible auto-discover hosts for ownerID
// and starts/wakes per-host observer loops asynchronously.
func (m *hostObserverManager) EnsureUserObserved(ownerID int64) {
	if m == nil || m.s == nil || m.s.store == nil || ownerID <= 0 {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	last := m.userSync[ownerID]
	now := m.now()
	if !last.IsZero() && now.Sub(last) < 2*time.Second {
		m.mu.Unlock()
		return
	}
	m.userSync[ownerID] = now
	m.mu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
		defer cancel()
		m.SyncUserHosts(ctx, ownerID)
	}()
}

// SyncUserHosts loads ownerID's hosts from SQLite, evaluates admission rules,
// stops observers for deleted/ineligible hosts, and starts/wakes observers for
// eligible hosts.
func (m *hostObserverManager) SyncUserHosts(ctx context.Context, ownerID int64) {
	if m == nil || m.s == nil || m.s.store == nil || ownerID <= 0 {
		return
	}
	hosts, err := m.s.store.ListHosts(ctx, ownerID)
	if err != nil {
		return
	}
	m.s.enrichHosts(ctx, ownerID, hosts...)
	byID := make(map[int64]*store.Host, len(hosts))
	for _, h := range hosts {
		byID[h.ID] = h
	}
	eligible := make(map[int64]*store.Host, len(hosts))
	for _, h := range hosts {
		var jump *store.Host
		if h.JumpHostID != nil {
			jump = byID[*h.JumpHostID]
		}
		if ok, _ := observerHostEligible(h, jump); ok {
			eligible[h.ID] = h
		}
	}

	var toStop []*hostObserver
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	for k, ob := range m.hosts {
		if k.ownerID != ownerID {
			continue
		}
		if _, ok := eligible[k.hostID]; !ok {
			delete(m.hosts, k)
			toStop = append(toStop, ob)
		}
	}
	for hid, h := range eligible {
		k := hostObserverKey{ownerID: ownerID, hostID: hid}
		cfg := hostConfig(h)
		if ob, ok := m.hosts[k]; ok {
			ob.mu.Lock()
			cfgChanged := ob.hostCfg != cfg
			ob.host = h
			ob.hostCfg = cfg
			ob.mu.Unlock()
			if cfgChanged {
				ob.resetConnectionAndBackoff()
			}
			ob.wake()
			continue
		}
		octx, ocancel := context.WithCancel(m.ctx)
		ob := &hostObserver{
			mgr:             m,
			key:             k,
			cancel:          ocancel,
			wakeCh:          make(chan struct{}, 1),
			stopped:         make(chan struct{}),
			host:            h,
			hostCfg:         cfg,
			sessions:        map[string]*term.Session{},
			tmuxTrackers:    map[string]*tmuxSessionTracker{},
			herdrSnaps:      map[string]*herdr.Snapshot{},
			herdrSnapAt:     map[string]time.Time{},
			herdrTimes:      map[string]*agentTimes{},
			prevAgentStatus: map[string]string{},
			lastEmittedHash: map[string]string{},
		}
		m.hosts[k] = ob
		m.wg.Add(1)
		go func(obs *hostObserver, runCtx context.Context) {
			defer m.wg.Done()
			defer close(obs.stopped)
			obs.ObserveLoop(runCtx)
		}(ob, octx)
	}
	m.mu.Unlock()

	for _, ob := range toStop {
		ob.cancel()
		ob.closeOwnedClient()
		ob.removeAllAndBroadcast()
	}
}

// WakeHost resets backoff and nudges an immediate scan for (ownerID, hostID).
func (m *hostObserverManager) WakeHost(ownerID, hostID int64) {
	if m == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	m.mu.Lock()
	ob := m.hosts[hostObserverKey{ownerID: ownerID, hostID: hostID}]
	m.mu.Unlock()
	if ob != nil {
		ob.mu.Lock()
		ob.failCount = 0
		ob.backoffUntil = time.Time{}
		ob.mu.Unlock()
		ob.wake()
		return
	}
	m.EnsureUserObserved(ownerID)
}

// WakeUserViewers wakes all active observers for ownerID (called when a
// browser connects to /api/events/ws or changes watched hosts).
func (m *hostObserverManager) WakeUserViewers(ownerID int64) {
	if m == nil || ownerID <= 0 {
		return
	}
	m.mu.Lock()
	var list []*hostObserver
	for k, ob := range m.hosts {
		if k.ownerID == ownerID {
			list = append(list, ob)
		}
	}
	delete(m.userSync, ownerID)
	m.mu.Unlock()
	for _, ob := range list {
		ob.wake()
	}
	m.EnsureUserObserved(ownerID)
}

// InvalidateHost stops observing (ownerID, hostID), drops its cached SSH
// transport, observed sessions, and git landed cache, and forces re-evaluation
// on next sync (called on host edit/delete/key rotation/policy clear).
func (m *hostObserverManager) InvalidateHost(ownerID, hostID int64) {
	if m == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	m.gitLanded.forgetHost(ownerID, hostID)
	m.mu.Lock()
	k := hostObserverKey{ownerID: ownerID, hostID: hostID}
	ob := m.hosts[k]
	delete(m.hosts, k)
	delete(m.userSync, ownerID)
	m.mu.Unlock()
	if ob != nil {
		ob.cancel()
		ob.closeOwnedClient()
		ob.removeAllAndBroadcast()
	}
}

// ForgetUser tears down all observers and cached observed sessions for ownerID.
func (m *hostObserverManager) ForgetUser(ownerID int64) {
	if m == nil || ownerID <= 0 {
		return
	}
	m.gitLanded.forgetUser(ownerID)
	m.mu.Lock()
	delete(m.userSync, ownerID)
	var list []*hostObserver
	for k, ob := range m.hosts {
		if k.ownerID == ownerID {
			delete(m.hosts, k)
			list = append(list, ob)
		}
	}
	m.mu.Unlock()
	for _, ob := range list {
		ob.cancel()
		ob.closeOwnedClient()
		ob.removeAllAndBroadcast()
	}
}

// NotifyAttached reconciles deduplication after a real *term.Session opens or
// closes on (ownerID, hostID) and emits a host_agents_delta if visibility changed.
func (m *hostObserverManager) NotifyAttached(ownerID, hostID int64) {
	if m == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	m.mu.Lock()
	ob := m.hosts[hostObserverKey{ownerID: ownerID, hostID: hostID}]
	m.mu.Unlock()
	if ob != nil {
		ob.reconcileAndBroadcast()
	}
}

// GetSession returns an observed *term.Session belonging to ownerID, or term.ErrNotFound.
func (m *hostObserverManager) GetSession(ownerID int64, sessionID string) (*term.Session, error) {
	if m == nil || ownerID <= 0 || !strings.HasPrefix(sessionID, "obs_") {
		return nil, term.ErrNotFound
	}
	m.mu.Lock()
	sess := m.bySessID[sessionID]
	owner := m.sessOwner[sessionID]
	m.mu.Unlock()
	if sess == nil || owner != ownerID {
		return nil, term.ErrNotFound
	}
	return sess, nil
}

// observedMatchesRealSession reports whether an observed session and a real
// attached *term.Session refer to the exact same remote multiplexer session.
func observedMatchesRealSession(obs *term.Session, real *term.Session) bool {
	if obs == nil || real == nil || obs.HostID != real.HostID {
		return false
	}
	pObs := obs.CurrentPersistence()
	pReal := real.CurrentPersistence()
	if pObs != pReal {
		return false
	}
	switch pObs {
	case store.PersistTmux:
		obsID := obs.BoundTmuxID()
		realID := real.BoundTmuxID()
		obsSock := obs.BoundTmuxSock()
		realSock := real.BoundTmuxSock()
		if obsSock == "" {
			obsSock = obs.CurrentTmuxSocket()
		}
		if realSock == "" {
			realSock = real.CurrentTmuxSocket()
		}
		if obsID != "" && realID != "" {
			if obsID != realID {
				return false
			}
			if obsSock != "" && realSock != "" && obsSock != realSock {
				return false
			}
			return true
		}
		return obs.CurrentTmuxSession() != "" && obs.CurrentTmuxSession() == real.CurrentTmuxSession() && obsSock == realSock
	case store.PersistHerdr:
		obsSock := obs.BoundHerdrSock()
		realSock := real.BoundHerdrSock()
		if obsSock != "" && realSock != "" {
			return obsSock == realSock
		}
		return normalizeHerdrSessionName(obs.CurrentHerdrSession()) == normalizeHerdrSessionName(real.CurrentHerdrSession())
	default:
		return false
	}
}

func normalizeHerdrSessionName(name string) string {
	n := strings.TrimSpace(name)
	if n == "" || n == "default" {
		return "default"
	}
	return n
}

func (m *hostObserverManager) isDeduplicated(ownerID int64, obs *term.Session) bool {
	if m == nil || m.s == nil || m.s.terms == nil || obs == nil {
		return false
	}
	for _, rs := range m.s.terms.Active(ownerID, obs.HostID) {
		if observedMatchesRealSession(obs, rs) {
			return true
		}
	}
	return false
}

// ListObservedInfos returns all active observed sessions for ownerID,
// deduplicated against live attached *term.Session entries in s.terms.
func (m *hostObserverManager) ListObservedInfos(ownerID int64) []term.Info {
	if m == nil || ownerID <= 0 {
		return nil
	}
	m.mu.Lock()
	var cands []*term.Session
	for id, sess := range m.bySessID {
		if m.sessOwner[id] == ownerID && sess != nil {
			cands = append(cands, sess)
		}
	}
	m.mu.Unlock()
	if len(cands) == 0 {
		return nil
	}
	out := make([]term.Info, 0, len(cands))
	for _, sess := range cands {
		if m.isDeduplicated(ownerID, sess) {
			continue
		}
		out = append(out, sess.Info())
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].HostID != out[j].HostID {
			return out[i].HostID < out[j].HostID
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ListDiscoveredShells returns discovered pure-shell sessions for ownerID
// (or filtered to hostID when hostID > 0), annotating AttachedSessionID when a
// real terminal tab is already attached to that shell.
func (m *hostObserverManager) ListDiscoveredShells(ownerID, hostID int64) []DiscoveredShell {
	if m == nil || ownerID <= 0 {
		return []DiscoveredShell{}
	}
	m.mu.Lock()
	var obsList []*hostObserver
	for k, ob := range m.hosts {
		if k.ownerID == ownerID && (hostID == 0 || k.hostID == hostID) {
			obsList = append(obsList, ob)
		}
	}
	m.mu.Unlock()

	var out []DiscoveredShell
	for _, ob := range obsList {
		ob.mu.Lock()
		shells := append([]DiscoveredShell(nil), ob.shells...)
		ob.mu.Unlock()
		for i := range shells {
			sh := shells[i]
			if m.s != nil && m.s.terms != nil {
				for _, rs := range m.s.terms.Active(ownerID, sh.HostID) {
					if shellMatchesRealSession(sh, rs) {
						sh.AttachedSessionID = rs.ID
						break
					}
				}
			}
			out = append(out, sh)
			if len(out) >= observerMaxDiscoveredShells {
				break
			}
		}
		if len(out) >= observerMaxDiscoveredShells {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].HostID != out[j].HostID {
			return out[i].HostID < out[j].HostID
		}
		if out[i].MuxKind != out[j].MuxKind {
			return out[i].MuxKind < out[j].MuxKind
		}
		if out[i].SessionName != out[j].SessionName {
			return out[i].SessionName < out[j].SessionName
		}
		return out[i].SocketPath < out[j].SocketPath
	})
	if out == nil {
		return []DiscoveredShell{}
	}
	return out
}

func shellMatchesRealSession(sh DiscoveredShell, rs *term.Session) bool {
	if rs == nil || rs.HostID != sh.HostID || rs.CurrentPersistence() != sh.MuxKind {
		return false
	}
	switch sh.MuxKind {
	case store.PersistTmux:
		if sh.SessionID != "" && rs.BoundTmuxID() != "" {
			if sh.SessionID != rs.BoundTmuxID() {
				return false
			}
			rsSock := rs.BoundTmuxSock()
			if sh.SocketPath != "" && rsSock != "" && sh.SocketPath != rsSock {
				return false
			}
			return true
		}
		return sh.SessionName != "" && sh.SessionName == rs.CurrentTmuxSession()
	case store.PersistHerdr:
		if sh.SocketPath != "" && rs.BoundHerdrSock() != "" {
			return sh.SocketPath == rs.BoundHerdrSock()
		}
		return normalizeHerdrSessionName(sh.SessionName) == normalizeHerdrSessionName(rs.CurrentHerdrSession())
	default:
		return false
	}
}

// ObserveHostOnce performs a single synchronous observation pass for (ownerID, hostID).
// Useful for manual refresh probes and deterministic unit tests.
func (m *hostObserverManager) ObserveHostOnce(ctx context.Context, ownerID, hostID int64) error {
	if m == nil || ownerID <= 0 || hostID <= 0 {
		return errors.New("invalid observer target")
	}
	m.SyncUserHosts(ctx, ownerID)
	m.mu.Lock()
	ob := m.hosts[hostObserverKey{ownerID: ownerID, hostID: hostID}]
	m.mu.Unlock()
	if ob == nil {
		return nil
	}
	ob.mu.Lock()
	ob.failCount = 0
	ob.backoffUntil = time.Time{}
	ob.mu.Unlock()
	ob.ScanOnce(ctx)
	return nil
}

// hostObserver internals ---------------------------------------------------

func (o *hostObserver) wake() {
	select {
	case o.wakeCh <- struct{}{}:
	default:
	}
}

func (o *hostObserver) closeOwnedClient() {
	o.mu.Lock()
	c := o.ownedClient
	o.ownedClient = nil
	if !o.borrowedClient {
		o.client = nil
	}
	o.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

func (o *hostObserver) resetConnectionAndBackoff() {
	o.closeOwnedClient()
	o.mu.Lock()
	o.client = nil
	o.borrowedClient = false
	o.hostKeyFrozen = false
	o.failCount = 0
	o.backoffUntil = time.Time{}
	o.cachedHerdrList = nil
	o.cachedHerdrAt = time.Time{}
	o.mu.Unlock()
}

func (o *hostObserver) ObserveLoop(ctx context.Context) {
	// Immediate initial scan when started.
	o.ScanOnce(ctx)
	for {
		delay := o.nextWaitDuration(ctx)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-o.wakeCh:
			timer.Stop()
			o.ScanOnce(ctx)
		case <-timer.C:
			o.ScanOnce(ctx)
		}
	}
}

func (o *hostObserver) nextWaitDuration(ctx context.Context) time.Duration {
	now := o.mgr.now()
	o.mu.Lock()
	frozen := o.hostKeyFrozen
	backoffUntil := o.backoffUntil
	hasActive := o.hasActiveAgent
	o.mu.Unlock()

	if frozen {
		return 5 * time.Minute
	}
	if !backoffUntil.IsZero() && backoffUntil.After(now) {
		return backoffUntil.Sub(now)
	}
	hasViewer := o.mgr.hasViewerForUser(o.key.ownerID)
	if !hasViewer && !o.mgr.hasActiveLogin(ctx, o.key.ownerID) {
		// Pause polling when the user has neither connected viewers nor active sessions;
		// WakeUserViewers / EnsureUserObserved wakes the loop immediately.
		return 5 * time.Minute
	}
	return observerPollInterval(hasViewer, hasActive)
}

func (o *hostObserver) acquireClient(ctx context.Context, h *store.Host) (*ssh.Client, error) {
	o.mu.Lock()
	if o.hostKeyFrozen {
		o.mu.Unlock()
		return nil, errors.New("host key changed; observer frozen")
	}
	cur := o.client
	borrowed := o.borrowedClient
	cfg := o.hostCfg
	o.mu.Unlock()

	// Prefer reusing an existing running terminal's SSH transport when settings match.
	if o.mgr.s != nil && o.mgr.s.terms != nil && o.mgr.dialFn == nil {
		for _, rs := range o.mgr.s.terms.Running(o.key.ownerID, o.key.hostID) {
			if baseHostConfig(rs.HostConfig) == cfg && rs.Client() != nil {
				if cur != rs.Client() {
					o.closeOwnedClient()
					o.mu.Lock()
					o.client = rs.Client()
					o.borrowedClient = true
					o.mu.Unlock()
				}
				return rs.Client(), nil
			}
		}
	}
	if cur != nil && !borrowed {
		return cur, nil
	}
	// Borrowed session went away; clear pointer and dial dedicated low-priority observer client.
	if borrowed {
		o.mu.Lock()
		o.client = nil
		o.borrowedClient = false
		o.mu.Unlock()
	}

	// Acquire bounded low-priority dial semaphore (separate from interactive s.opening).
	select {
	case o.mgr.dialSem <- struct{}{}:
		defer func() { <-o.mgr.dialSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	dctx, dcancel := context.WithTimeout(ctx, observerDialTimeout)
	defer dcancel()

	var client *ssh.Client
	var err error
	if o.mgr.dialFn != nil {
		client, err = o.mgr.dialFn(dctx, o.key.ownerID, o.key.hostID, h)
	} else {
		t, terr := o.mgr.s.storedTarget(dctx, h)
		if terr != nil {
			return nil, terr
		}
		var dialed *sshx.Result
		dialed, err = sshx.Dial(dctx, o.mgr.s.guard, *t)
		if err == nil && dialed != nil {
			client = dialed.Client
			if dialed.SeenKey != nil && o.mgr.s.store != nil {
				_ = o.mgr.s.store.RecordSSHVerified(dctx, h.ID, dialed.SeenKey.Fingerprint, h.Username)
			}
		}
	}
	if err != nil {
		var hkChanged *sshx.HostKeyChangedError
		if errors.As(err, &hkChanged) {
			o.mu.Lock()
			o.hostKeyFrozen = true
			o.mu.Unlock()
			var je *sshx.JumpError
			if errors.As(err, &je) && h.JumpHostID != nil {
				o.mgr.s.freezeCorraldOnHostKeyChanged(ctx, o.key.ownerID, *h.JumpHostID)
			} else {
				o.mgr.s.freezeCorraldOnHostKeyChanged(ctx, o.key.ownerID, h.ID)
			}
		}
		return nil, err
	}

	o.mu.Lock()
	oldOwned := o.ownedClient
	o.ownedClient = client
	o.client = client
	o.borrowedClient = false
	for _, sess := range o.sessions {
		sess.SetClient(client)
	}
	o.mu.Unlock()
	if oldOwned != nil && oldOwned != client {
		_ = oldOwned.Close()
	}
	return client, nil
}

func (o *hostObserver) recordFailure() {
	now := o.mgr.now()
	o.closeOwnedClient()
	o.mu.Lock()
	o.client = nil
	o.borrowedClient = false
	o.failCount++
	o.backoffUntil = now.Add(observerBackoffDelay(o.failCount))
	o.mu.Unlock()
}

func (o *hostObserver) recordSuccess() {
	o.mu.Lock()
	o.failCount = 0
	o.backoffUntil = time.Time{}
	o.mu.Unlock()
}

// hostObserveExec runs the single merged read-only host observation script.
// Registered in security_test.go.
func hostObserveExec(ctx context.Context, client *ssh.Client, configuredTmuxSocket string) ([]byte, error) {
	res, err := sshx.Exec(ctx, client, hostObserveProbeCommand(configuredTmuxSocket), tmuxWatchMaxOutput+65536, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
	return res.Out, err
}

func (o *hostObserver) ScanOnce(ctx context.Context) {
	o.scanMu.Lock()
	defer o.scanMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	o.mu.Lock()
	h := o.host
	frozen := o.hostKeyFrozen
	backoffUntil := o.backoffUntil
	o.mu.Unlock()
	if h == nil || frozen {
		return
	}
	now := o.mgr.now()
	if !backoffUntil.IsZero() && now.Before(backoffUntil) {
		return
	}
	if !o.mgr.hasViewerForUser(o.key.ownerID) && !o.mgr.hasActiveLogin(ctx, o.key.ownerID) {
		return
	}

	client, err := o.acquireClient(ctx, h)
	if err != nil {
		o.recordFailure()
		return
	}

	// Zero-periodic-exec corrald fast path when corrald is healthy and herdr list is fresh.
	var located convoLocated
	var herdrList []herdr.SessionInfo
	usedCorrald := false
	if o.mgr.probeFn == nil && o.mgr.s != nil {
		if cc, ok := o.mgr.s.CorraldClient(o.key.ownerID, o.key.hostID, "agent.locate"); ok && cc != nil {
			o.mu.Lock()
			cachedHerdr := append([]herdr.SessionInfo(nil), o.cachedHerdrList...)
			herdrFresh := !o.cachedHerdrAt.IsZero() && now.Sub(o.cachedHerdrAt) < observerMetaCacheTTL
			o.mu.Unlock()
			if herdrFresh {
				lctx, lcancel := context.WithTimeout(ctx, observerScanTimeout)
				raw, lerr := cc.Locate(lctx, proto.AgentLocateParams{Mode: "tmux_all", TmuxSocket: h.TmuxSocket})
				lcancel()
				if lerr == nil && len(raw) > 0 {
					located = parseConvoLocate(string(raw))
					herdrList = cachedHerdr
					usedCorrald = true
				}
			}
		}
	}

	if !usedCorrald {
		sctx, scancel := context.WithTimeout(ctx, observerScanTimeout)
		var out []byte
		if o.mgr.probeFn != nil {
			out, err = o.mgr.probeFn(sctx, client, h.TmuxSocket)
		} else {
			out, err = hostObserveExec(sctx, client, h.TmuxSocket)
		}
		scancel()
		if err != nil {
			if errors.Is(err, sshx.ErrBusy) {
				return
			}
			o.recordFailure()
			return
		}
		located = parseConvoLocate(string(out))
		if located.obsHerdrRaw != "" {
			var parsed struct {
				Sessions []herdr.SessionInfo `json:"sessions"`
			}
			if json.Unmarshal([]byte(located.obsHerdrRaw), &parsed) == nil {
				herdrList = parsed.Sessions
			} else {
				_ = json.Unmarshal([]byte(located.obsHerdrRaw), &herdrList)
			}
		}
		o.mu.Lock()
		o.cachedHerdrList = append([]herdr.SessionInfo(nil), herdrList...)
		o.cachedHerdrAt = now
		o.mu.Unlock()
	}

	o.recordSuccess()

	// Process herdr instances sequentially (respecting MaxWatchPerConn = 2) +
	// multi-socket tmux sessions from the single merged probe.
	nextSessions := map[string]*term.Session{}
	var nextShells []DiscoveredShell
	distinctCwds := map[string]struct{}{}
	forceGitCwds := map[string]struct{}{}
	hasActive := false

	// 1. Herdr instances.
	type herdrBuild struct {
		sess   *term.Session
		sum    herdrSummary
		snap   *herdr.Snapshot
		socket string
	}
	var herdrBuilds []herdrBuild
	for _, hi := range herdrList {
		if !hi.Running || hi.SocketPath == "" {
			continue
		}
		var snap *herdr.Snapshot
		var serr error
		hctx, hcancel := context.WithTimeout(ctx, observerHerdrSnapTimeout)
		if o.mgr.herdrSnapFn != nil {
			snap, serr = o.mgr.herdrSnapFn(hctx, client, hi.SocketPath)
		} else {
			hc, derr := herdr.DialWatch(hctx, client, hi.SocketPath)
			if derr != nil {
				hc, derr = herdr.Dial(hctx, client, hi.SocketPath)
			}
			if derr != nil {
				serr = derr
			} else {
				snap, serr = hc.Snapshot(hctx)
				_ = hc.Close()
			}
		}
		hcancel()
		if serr != nil || snap == nil {
			continue
		}

		herdrName := hi.Name
		if hi.Default || herdrName == "" {
			herdrName = "default"
		}
		muxSession := hi.Name
		if hi.Default {
			muxSession = ""
		}
		serverID := snap.ServerID
		if serverID == "" {
			serverID = hi.SessionDir
		}
		idTuple := term.ObservedIdentity{
			HostID:      h.ID,
			MuxKind:     store.PersistHerdr,
			SocketPath:  hi.SocketPath,
			ServerID:    serverID,
			SessionID:   herdrName,
			SessionName: herdrName,
			SessionDir:  hi.SessionDir,
		}
		obsID := term.ObservedSessionID(idTuple)

		o.mu.Lock()
		times := o.herdrTimes[obsID]
		if times == nil {
			times = &agentTimes{at: map[string]agentTime{}}
			o.herdrTimes[obsID] = times
		}
		o.mu.Unlock()

		sum := summarize(muxSession, snap, times, false, false)
		times.prime()

		agentCount := 0
		for wi := range sum.Workspaces {
			for ai := range sum.Workspaces[wi].Agents {
				ag := &sum.Workspaces[wi].Agents[ai]
				agentCount++
				if ag.Status == herdr.StatusWorking || ag.Status == herdr.StatusBlocked {
					hasActive = true
				}
				o.applyHostMetaCache(ag, now)
				if ag.Cwd != "" {
					if norm, ok := normalizeAgentWorktreeDir(ag.Cwd); ok {
						distinctCwds[norm] = struct{}{}
						if o.noteTransitionToDone(obsID, ag.PaneID, ag.Status) {
							forceGitCwds[norm] = struct{}{}
						}
					}
				}
			}
		}

		if agentCount == 0 {
			nextShells = append(nextShells, DiscoveredShell{
				HostID:      h.ID,
				HostName:    h.Name,
				MuxKind:     store.PersistHerdr,
				SessionName: herdrName,
				SessionID:   herdrName,
				SocketPath:  hi.SocketPath,
				ServerID:    serverID,
				SessionDir:  hi.SessionDir,
				SourceLabel: "herdr:" + herdrName,
				Panes:       len(snap.Panes),
			})
			continue
		}

		sess := o.getOrCreateObserved(term.ObservedSessionSpec{
			OwnerID:         o.key.ownerID,
			HostID:          h.ID,
			HostName:        h.Name,
			HostConfig:      hostConfig(h),
			Persistence:     store.PersistHerdr,
			MuxSession:      muxSession,
			HerdrSession:    muxSession,
			HerdrSocketPath: hi.SocketPath,
			HerdrSessionDir: hi.SessionDir,
			SourceLabel:     "herdr:" + herdrName,
			IdentityTuple:   idTuple,
			Client:          client,
		})
		nextSessions[sess.ID] = sess
		herdrBuilds = append(herdrBuilds, herdrBuild{
			sess:   sess,
			sum:    sum,
			snap:   snap,
			socket: hi.SocketPath,
		})
	}

	// 2. Multi-socket tmux sessions.
	type tmuxBuild struct {
		sess *term.Session
		sum  tmuxSummary
	}
	var tmuxBuilds []tmuxBuild
	if located.hasTmuxPanes && located.tmuxPanesErr == "" && strings.TrimSpace(located.tmuxPanesRaw) != "" {
		allPanes, _ := parseTmuxListPanesOptsChecked(located.tmuxPanesRaw, true, located.tmuxPanesV2)
		matched := matchTmuxPaneProcs(allPanes, located.procs)

		type tmuxGroupKey struct {
			socketPath string
			serverPID  string
			sessionID  string
		}
		grouped := map[tmuxGroupKey][]tmuxPaneRecord{}
		var groupOrder []tmuxGroupKey
		for _, p := range allPanes {
			gk := tmuxGroupKey{socketPath: p.SocketPath, serverPID: p.ServerPID, sessionID: p.SessionID}
			if _, exists := grouped[gk]; !exists {
				groupOrder = append(groupOrder, gk)
			}
			grouped[gk] = append(grouped[gk], p)
		}
		for _, gk := range groupOrder {
			panes := grouped[gk]
			if len(panes) == 0 {
				continue
			}
			sessionName := panes[0].SessionName
			hostShort := panes[0].HostShort
			idTuple := term.ObservedIdentity{
				HostID:      h.ID,
				MuxKind:     store.PersistTmux,
				SocketPath:  gk.socketPath,
				ServerID:    gk.serverPID,
				SessionID:   gk.sessionID,
				SessionName: sessionName,
			}
			obsID := term.ObservedSessionID(idTuple)

			o.mu.Lock()
			tr := o.tmuxTrackers[obsID]
			if tr == nil {
				tr = newTmuxSessionTracker()
				o.tmuxTrackers[obsID] = tr
			}
			o.mu.Unlock()

			sum := o.buildObservedTmuxSummary(tr, sessionName, gk.sessionID, gk.serverPID, gk.socketPath, hostShort, panes, matched, located, now)
			agentCount := 0
			for wi := range sum.Workspaces {
				for ai := range sum.Workspaces[wi].Agents {
					ag := &sum.Workspaces[wi].Agents[ai]
					agentCount++
					if ag.Status == herdr.StatusWorking || ag.Status == herdr.StatusBlocked {
						hasActive = true
					}
					o.applyHostMetaCache(ag, now)
					if ag.Cwd != "" {
						if norm, ok := normalizeAgentWorktreeDir(ag.Cwd); ok {
							distinctCwds[norm] = struct{}{}
							if o.noteTransitionToDone(obsID, ag.PaneID, ag.Status) {
								forceGitCwds[norm] = struct{}{}
							}
						}
					}
				}
			}

			if agentCount == 0 {
				nextShells = append(nextShells, DiscoveredShell{
					HostID:      h.ID,
					HostName:    h.Name,
					MuxKind:     store.PersistTmux,
					SessionName: sessionName,
					SessionID:   gk.sessionID,
					SocketPath:  gk.socketPath,
					ServerID:    gk.serverPID,
					SourceLabel: "tmux:" + sessionName,
					Panes:       len(panes),
				})
				continue
			}

			tmuxSockArg := h.TmuxSocket
			if gk.socketPath != "" && isValidTmuxSocketPath(gk.socketPath) {
				tmuxSockArg = gk.socketPath
			}
			sess := o.getOrCreateObserved(term.ObservedSessionSpec{
				OwnerID:        o.key.ownerID,
				HostID:         h.ID,
				HostName:       h.Name,
				HostConfig:     withTmuxConfig(hostConfig(h), store.PersistTmux, tmuxSockArg),
				Persistence:    store.PersistTmux,
				MuxSession:     sessionName,
				TmuxSessionID:  gk.sessionID,
				TmuxServerPID:  gk.serverPID,
				TmuxSocketPath: gk.socketPath,
				TmuxSocket:     tmuxSockArg,
				SourceLabel:    "tmux:" + sessionName,
				IdentityTuple:  idTuple,
				Client:         client,
			})
			sess.SetTmuxSession(sessionName)
			nextSessions[sess.ID] = sess
			tmuxBuilds = append(tmuxBuilds, tmuxBuild{
				sess: sess,
				sum:  sum,
			})
		}
	}

	// 3. Throttled (20s) local-only Git landed probe across distinct agent cwds.
	gitByCwd := o.refreshGitLanded(ctx, client, distinctCwds, forceGitCwds, now)

	// 4. Attach git_landed metadata, publish Meta, and register herdrSocks.
	for i := range herdrBuilds {
		b := &herdrBuilds[i]
		b.sum.GitLandedByCwd = attachGitLandedToWorkspaces(b.sum.Workspaces, gitByCwd)
		if raw, merr := json.Marshal(b.sum); merr == nil {
			b.sess.PublishMeta(raw)
		}
		o.registerObservedHerdrSocks(b.sess, h, b.socket, b.snap, now)
		if o.mgr.s != nil {
			o.mgr.s.autoWakeSnoozedIfHardAsk(o.key.ownerID, h.ID, b.sess.Info().SourceLabel, b.sum.Workspaces)
		}
	}
	for i := range tmuxBuilds {
		b := &tmuxBuilds[i]
		b.sum.GitLandedByCwd = attachGitLandedToWorkspaces(b.sum.Workspaces, gitByCwd)
		if raw, merr := json.Marshal(b.sum); merr == nil {
			b.sess.PublishMeta(raw)
		}
		if o.mgr.s != nil {
			o.mgr.s.autoWakeSnoozedIfHardAsk(o.key.ownerID, h.ID, b.sess.Info().SourceLabel, b.sum.Workspaces)
		}
	}

	// 5. Swap active observed sessions and shells, clean up removed ones, and emit delta.
	var removedIDs []string
	o.mu.Lock()
	for id, old := range o.sessions {
		if _, keep := nextSessions[id]; !keep {
			removedIDs = append(removedIDs, id)
			delete(o.herdrSnaps, id)
			delete(o.herdrSnapAt, id)
			delete(o.herdrTimes, id)
			delete(o.tmuxTrackers, id)
			old.Close("observed session ended")
		}
	}
	o.sessions = nextSessions
	o.shells = nextShells
	o.hasActiveAgent = hasActive
	o.mu.Unlock()

	o.mgr.mu.Lock()
	for _, id := range removedIDs {
		delete(o.mgr.bySessID, id)
		delete(o.mgr.sessOwner, id)
	}
	for id, sess := range nextSessions {
		o.mgr.bySessID[id] = sess
		o.mgr.sessOwner[id] = o.key.ownerID
	}
	o.mgr.mu.Unlock()

	if o.mgr.s != nil {
		for _, id := range removedIDs {
			o.mgr.s.herdrSocks.set(id, "")
		}
	}

	o.reconcileAndBroadcast()
}

func (o *hostObserver) getOrCreateObserved(spec term.ObservedSessionSpec) *term.Session {
	id := term.ObservedSessionID(spec.IdentityTuple)
	o.mu.Lock()
	existing := o.sessions[id]
	o.mu.Unlock()
	if existing != nil {
		existing.SetClient(spec.Client)
		return existing
	}
	return term.NewObservedSession(spec)
}

func (o *hostObserver) applyHostMetaCache(ag *herdrAgent, now time.Time) {
	if ag == nil {
		return
	}
	cacheKey := ag.Agent + "\x00" + ag.Session
	if ag.Session == "" {
		cacheKey = ag.Agent + "\x00" + ag.Cwd + "\x00" + ag.PaneID
	}
	if ag.ThreadTitle != "" {
		o.metaCache.put(cacheKey, ag.ThreadTitle, ag.Since, now)
		return
	}
	if ag.Title != "" && !ag.BareTitle {
		o.metaCache.put(cacheKey, ag.Title, ag.Since, now)
		return
	}
	if title, ts, ok := o.metaCache.get(cacheKey, now); ok {
		if ag.ThreadTitle == "" && title != "" {
			ag.ThreadTitle = title
		}
		if ag.Since == 0 && ts > 0 {
			ag.Since = ts
		}
	}
}

func (o *hostObserver) noteTransitionToDone(obsID, paneID, status string) bool {
	key := obsID + "\x00" + paneID
	o.mu.Lock()
	prev := o.prevAgentStatus[key]
	o.prevAgentStatus[key] = status
	o.mu.Unlock()
	wasBusy := prev == herdr.StatusWorking || prev == herdr.StatusBlocked
	nowDone := status == herdr.StatusDone || status == herdr.StatusIdle
	return wasBusy && nowDone
}

func (o *hostObserver) refreshGitLanded(ctx context.Context, client *ssh.Client, cwds, force map[string]struct{}, now time.Time) map[string]*GitLandedInfo {
	if len(cwds) == 0 {
		return nil
	}
	out := make(map[string]*GitLandedInfo, len(cwds))
	var due []string
	for dir := range cwds {
		_, forced := force[dir]
		if cached, fresh := o.mgr.gitLanded.getFresh(o.key.ownerID, o.key.hostID, dir, now); cached != nil {
			out[dir] = cached
			if fresh && !forced {
				continue
			}
		}
		due = append(due, dir)
	}
	sort.Strings(due)
	if len(due) > 0 && (client != nil || o.mgr.gitLandedFn != nil) {
		var probed map[string]*GitLandedInfo
		var err error
		if o.mgr.gitLandedFn != nil {
			probed, err = o.mgr.gitLandedFn(ctx, client, due, now)
		} else {
			probed, err = probeGitLandedBatch(ctx, client, due, now)
		}
		if err == nil && len(probed) > 0 {
			for dir, info := range probed {
				o.mgr.gitLanded.put(o.key.ownerID, o.key.hostID, dir, info, now)
				out[dir] = cloneGitLanded(info)
			}
		}
	}
	return out
}

func attachGitLandedToWorkspaces(workspaces []herdrWorkspace, gitByCwd map[string]*GitLandedInfo) map[string]*GitLandedInfo {
	if len(gitByCwd) == 0 {
		return nil
	}
	var used map[string]*GitLandedInfo
	for wi := range workspaces {
		for ai := range workspaces[wi].Agents {
			ag := &workspaces[wi].Agents[ai]
			if ag.Cwd == "" {
				continue
			}
			norm, ok := normalizeAgentWorktreeDir(ag.Cwd)
			if !ok {
				continue
			}
			if info, found := gitByCwd[norm]; found && info != nil {
				ag.GitLanded = cloneGitLanded(info)
				if used == nil {
					used = map[string]*GitLandedInfo{}
				}
				used[norm] = cloneGitLanded(info)
			}
		}
	}
	return used
}

func (o *hostObserver) registerObservedHerdrSocks(sess *term.Session, h *store.Host, socket string, snap *herdr.Snapshot, now time.Time) {
	if o.mgr.s == nil || sess == nil || socket == "" || snap == nil {
		return
	}
	o.mu.Lock()
	o.herdrSnaps[sess.ID] = snap
	o.herdrSnapAt[sess.ID] = now
	o.mu.Unlock()

	srvKey := herdrServerKey(h, socket)
	o.mgr.s.herdrSocks.set(sess.ID, socket)
	o.mgr.s.herdrSocks.setServer(sess.ID, srvKey, o.key.ownerID, func() (*herdr.Snapshot, time.Time) {
		o.mu.Lock()
		defer o.mu.Unlock()
		return o.herdrSnaps[sess.ID], o.herdrSnapAt[sess.ID]
	}, func() {
		o.wake()
	})
	o.mgr.s.herdrSocks.setSids(sess.ID, snap)
	o.mgr.s.herdrSocks.setView(sess.ID, snap)
}

// buildObservedTmuxSummary converts one discovered tmux session's panes +
// matched /proc coding-agent processes into a tmuxSummary using the same
// status inference and workspace layout as tmux_watch.go.
func (o *hostObserver) buildObservedTmuxSummary(
	tr *tmuxSessionTracker,
	sessionName, sessionID, serverPID, socketPath, hostShort string,
	panes []tmuxPaneRecord,
	matched map[string]*convoProc,
	located convoLocated,
	now time.Time,
) tmuxSummary {
	sum := tmuxSummary{
		T:          "tmux",
		Session:    sessionName,
		SessionID:  sessionID,
		ServerPID:  serverPID,
		SocketPath: socketPath,
		HostShort:  hostShort,
		Workspaces: []herdrWorkspace{},
	}

	wsIdx := map[string]int{}
	for _, pane := range panes {
		if pane.PaneDead {
			continue
		}
		p := matched[tmuxPaneMatchKey(pane.ServerPID, pane.PaneID)]
		if p == nil {
			continue
		}
		prev := tr.panes[pane.PaneID]
		inf := inferTmuxRawStatus(pane, p, located.cands, located.now(), prev, now)
		status := inf.status
		if status == "" {
			status = herdr.StatusIdle
		}
		if prev == nil {
			prev = &tmuxPaneState{}
			tr.panes[pane.PaneID] = prev
		}
		if prev.status != status {
			prev.status = status
			prev.since = now.UnixMilli()
		}
		since := prev.since
		if since == 0 {
			since = p.wrote
		}

		idx, ok := wsIdx[pane.WindowID]
		if !ok {
			idx = len(sum.Workspaces)
			wsIdx[pane.WindowID] = idx
			var ar *bool
			if pane.WindowAutoRenameSet {
				v := pane.WindowAutoRename
				ar = &v
			}
			sum.Workspaces = append(sum.Workspaces, herdrWorkspace{
				ID:         pane.WindowID,
				Label:      pane.WindowName,
				Number:     pane.WindowIndex,
				Status:     status,
				Focused:    pane.WindowActive,
				AutoRename: ar,
				Agents:     []herdrAgent{},
			})
		} else {
			sum.Workspaces[idx].Status = higherAgentStatus(sum.Workspaces[idx].Status, status)
		}

		pIdx := pane.PaneIndex
		cwd := p.cwd
		if cwd == "" {
			cwd = pane.CurrentPath
		}
		title := pane.PaneTitle
		if isTmuxDefaultHostTitle(title, hostShort) {
			title = ""
		}
		if title == "" && p.sessionName != "" {
			title = p.sessionName
		}
		ag := herdrAgent{
			PaneID:      pane.PaneID,
			Agent:       p.agent,
			Status:      status,
			Title:       title,
			Cwd:         cwd,
			Session:     p.sid,
			Since:       since,
			WaitKind:    inf.waitKind,
			Interrupted: inf.abortedInterrupted,
			TerminalID:  tmuxTerminalID(pane.ServerPID, pane.PaneID, p),
			PaneIndex:   &pIdx,
			CurrentCmd:  pane.CurrentCmd,
		}
		sum.Workspaces[idx].Agents = append(sum.Workspaces[idx].Agents, ag)
		if status == herdr.StatusBlocked {
			sum.Waiting++
		}
		if pane.WindowActive && pane.PaneActive {
			sum.FocusedWindow = pane.WindowID
			sum.FocusedPane = pane.PaneID
			sum.FocusedAgent = p.agent
			sum.FocusedCmd = pane.CurrentCmd
		}
	}
	return sum
}

func hashTermInfo(info term.Info) string {
	b, _ := json.Marshal(info)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (o *hostObserver) reconcileAndBroadcast() {
	o.mu.Lock()
	sessList := make([]*term.Session, 0, len(o.sessions))
	for _, sess := range o.sessions {
		sessList = append(sessList, sess)
	}
	shellCount := len(o.shells)
	o.mu.Unlock()

	curHashes := make(map[string]string, len(sessList))
	curInfos := make(map[string]term.Info, len(sessList))
	for _, sess := range sessList {
		if o.mgr.isDeduplicated(o.key.ownerID, sess) {
			continue
		}
		info := sess.Info()
		curInfos[info.ID] = info
		curHashes[info.ID] = hashTermInfo(info)
	}

	var upserts []term.Info
	var removed []string
	o.mu.Lock()
	prev := o.lastEmittedHash
	prevShell := o.lastEmittedShell
	for id, h := range curHashes {
		if prev[id] != h {
			upserts = append(upserts, curInfos[id])
		}
	}
	for id := range prev {
		if _, ok := curHashes[id]; !ok {
			removed = append(removed, id)
		}
	}
	shellChanged := prevShell != shellCount
	o.lastEmittedHash = curHashes
	o.lastEmittedShell = shellCount
	o.mu.Unlock()

	if len(upserts) == 0 && len(removed) == 0 && !shellChanged {
		return
	}
	sort.Slice(upserts, func(i, j int) bool { return upserts[i].ID < upserts[j].ID })
	sort.Strings(removed)
	if o.mgr.s != nil && o.mgr.s.events != nil {
		o.mgr.s.events.BroadcastHostAgentsDelta(o.key.ownerID, o.key.hostID, upserts, removed, shellCount)
	}
}

func (o *hostObserver) clearAllObservedLocked() []string {
	o.mu.Lock()
	ids := make([]string, 0, len(o.sessions))
	for id, sess := range o.sessions {
		ids = append(ids, id)
		sess.Close("observer stopped")
	}
	o.sessions = map[string]*term.Session{}
	o.shells = nil
	o.herdrSnaps = map[string]*herdr.Snapshot{}
	o.herdrSnapAt = map[string]time.Time{}
	o.herdrTimes = map[string]*agentTimes{}
	o.tmuxTrackers = map[string]*tmuxSessionTracker{}
	o.mu.Unlock()
	return ids
}

func (o *hostObserver) removeAllAndBroadcast() {
	ids := o.clearAllObservedLocked()
	o.mgr.mu.Lock()
	for _, id := range ids {
		delete(o.mgr.bySessID, id)
		delete(o.mgr.sessOwner, id)
	}
	o.mgr.mu.Unlock()
	if o.mgr.s != nil {
		for _, id := range ids {
			o.mgr.s.herdrSocks.set(id, "")
		}
	}
	o.reconcileAndBroadcast()
}

// Server helpers & HTTP handlers for M2 ------------------------------------

// resolveWorkSession resolves sessionID from live attached *term.Session first,
// falling back to HostObserver's obs_* sessions when sessionID starts with "obs_".
func (s *Server) resolveWorkSession(ownerID int64, sessionID string) (*term.Session, error) {
	sess, err := s.terms.Get(ownerID, sessionID)
	if err == nil {
		return sess, nil
	}
	if errors.Is(err, term.ErrNotFound) && strings.HasPrefix(sessionID, "obs_") && s.observer != nil {
		return s.observer.GetSession(ownerID, sessionID)
	}
	return nil, err
}

// resolveWorkSessionShared checks resolveWorkSession first, then s.terms.GetShared.
func (s *Server) resolveWorkSessionShared(userID int64, sessionID string) (*term.Session, error) {
	sess, err := s.resolveWorkSession(userID, sessionID)
	if err == nil {
		return sess, nil
	}
	return s.terms.GetShared(userID, sessionID)
}

// listMergedSessions returns real attached sessions plus deduplicated observed
// sessions for ownerID.
func (s *Server) listMergedSessions(ownerID int64) []term.Info {
	live := s.terms.List(ownerID)
	if s.observer == nil {
		return live
	}
	obs := s.observer.ListObservedInfos(ownerID)
	if len(obs) == 0 {
		return live
	}
	out := make([]term.Info, 0, len(live)+len(obs))
	out = append(out, live...)
	out = append(out, obs...)
	return out
}

// GET /api/discovered-shells
func (s *Server) apiListDiscoveredShells(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if s.observer != nil {
		s.observer.EnsureUserObserved(u.ID)
	}
	shells := []DiscoveredShell{}
	if s.observer != nil {
		shells = s.observer.ListDiscoveredShells(u.ID, 0)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"shells": shells,
	})
}

// GET /api/hosts/{id}/discovered-sessions
func (s *Server) apiHostDiscoveredSessions(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	u := currentUser(r)
	if s.observer != nil {
		s.observer.EnsureUserObserved(u.ID)
	}
	var agentSessions []term.Info
	if s.observer != nil {
		for _, info := range s.observer.ListObservedInfos(u.ID) {
			if info.HostID == h.ID {
				agentSessions = append(agentSessions, info)
			}
		}
	}
	if agentSessions == nil {
		agentSessions = []term.Info{}
	}
	shells := []DiscoveredShell{}
	if s.observer != nil {
		shells = s.observer.ListDiscoveredShells(u.ID, h.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"host_id":        h.ID,
		"agent_sessions": agentSessions,
		"shell_sessions": shells,
	})
}

type attachObservedBody struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// POST /api/sessions/{id}/attach
// Verified on-demand full PTY attach for an observed session (obs_*), or
// idempotent return of an already-attached real *term.Session.
func (s *Server) apiAttachSession(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := r.PathValue("id")
	var b attachObservedBody
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	// Already an attached real session -> return immediately.
	if live, err := s.terms.Get(u.ID, id); err == nil {
		writeJSON(w, http.StatusOK, struct {
			term.Info
			Reused bool `json:"reused"`
		}{live.Info(), true})
		return
	}
	if !strings.HasPrefix(id, "obs_") || s.observer == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	obs, err := s.observer.GetSession(u.ID, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such observed session")
		return
	}
	// If a matching real session is already attached, return it idempotently.
	for _, rs := range s.terms.Active(u.ID, obs.HostID) {
		if observedMatchesRealSession(obs, rs) {
			if s.observer != nil {
				s.observer.NotifyAttached(u.ID, obs.HostID)
			}
			writeJSON(w, http.StatusOK, struct {
				term.Info
				Reused bool `json:"reused"`
			}{rs.Info(), true})
			return
		}
	}

	expiry, err := s.auth.LoginExpiry(r.Context(), loginHash(r))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), expiry)
	defer cancel()
	untrack := s.trackPending(u.ID, &liveSocket{loginHash: loginHash(r), hostID: obs.HostID, cancel: cancel, opens: true})
	defer untrack()

	resp, gerr := s.underHostGate(ctx, u.ID, obs.HostID, func(w http.ResponseWriter) {
		s.attachObservedUnderGate(ctx, w, r, obs, b.Cols, b.Rows)
	})
	switch {
	case errors.Is(gerr, errGateBusy):
		writeError(w, http.StatusTooManyRequests, "busy", "this host is already being opened; try again in a moment")
	case gerr != nil && r.Context().Err() == nil:
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
	case gerr == nil:
		resp.writeTo(w)
	}
}

func (s *Server) attachObservedUnderGate(ctx context.Context, w http.ResponseWriter, r *http.Request, obs *term.Session, cols, rows int) {
	u := currentUser(r)
	if ok, err := s.auth.LoginValid(ctx, loginHash(r)); err != nil || !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	// Re-check inside host gate for concurrent attach deduplication.
	for _, rs := range s.terms.Active(u.ID, obs.HostID) {
		if observedMatchesRealSession(obs, rs) {
			if s.observer != nil {
				s.observer.NotifyAttached(u.ID, obs.HostID)
			}
			writeJSON(w, http.StatusOK, struct {
				term.Info
				Reused bool `json:"reused"`
			}{rs.Info(), true})
			return
		}
	}
	h, err := s.store.Host(ctx, u.ID, obs.HostID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such host")
		return
	}
	if !s.opening.acquire(u.ID) {
		writeError(w, http.StatusTooManyRequests, "busy", "too many hosts are being opened at once; try again in a moment")
		return
	}
	defer s.opening.release(u.ID)

	res, err := s.terms.Reserve(u.ID)
	if err != nil {
		if errors.Is(err, term.ErrTooMany) {
			writeError(w, http.StatusTooManyRequests, "too_many_sessions", "too many open sessions")
			return
		}
		writeError(w, http.StatusServiceUnavailable, "restarting", "the gateway is restarting; try again in a moment")
		return
	}
	defer res.Release()

	target, err := s.storedTarget(ctx, h)
	if err != nil {
		writeError(w, http.StatusConflict, "needs_credential", "host cannot be dialed automatically; open from Hosts")
		return
	}
	dialed, err := sshx.Dial(ctx, s.guard, *target)
	if err != nil {
		var hk *sshx.HostKeyChangedError
		if errors.As(err, &hk) {
			s.freezeCorraldOnHostKeyChanged(ctx, u.ID, h.ID)
			writeError(w, http.StatusConflict, "host_key_changed", "the host key changed")
			return
		}
		writeError(w, http.StatusBadGateway, "dial_failed", "cannot connect to host")
		return
	}

	sshCfg := hostConfig(h)
	opts := term.StartOptions{
		Cols:             cols,
		Rows:             rows,
		Persistence:      obs.CurrentPersistence(),
		AttachOnly:       true,
		AttachByIdentity: true,
		HostConfig:       sshCfg,
		PreExec: func(pctx context.Context) error {
			if ok, err := s.auth.LoginValid(pctx, loginHash(r)); err != nil || !ok {
				return errors.New("signed out")
			}
			return nil
		},
	}
	var sessionCfg, remoteID, remoteServer string
	explicitSock := false
	switch obs.CurrentPersistence() {
	case store.PersistTmux:
		opts.TmuxSession = obs.CurrentTmuxSession()
		opts.TmuxSessionID = obs.BoundTmuxID()
		opts.TmuxServerPID = obs.BoundTmuxPID()
		opts.TmuxSocketPath = obs.BoundTmuxSock()
		opts.TmuxSocket = obs.CurrentTmuxSocket()
		if opts.TmuxSocket == "" && opts.TmuxSocketPath != "" && isValidTmuxSocketPath(opts.TmuxSocketPath) {
			opts.TmuxSocket = opts.TmuxSocketPath
		}
		if opts.TmuxSocket != h.TmuxSocket {
			explicitSock = true
		}
		sessionCfg = withTmuxConfig(sshCfg, store.PersistTmux, opts.TmuxSocket)
		opts.HostConfig = sessionCfg
		remoteID = opts.TmuxSessionID
		remoteServer = formatTmuxRemoteServer(opts.TmuxSocketPath, opts.TmuxServerPID)
	case store.PersistHerdr:
		opts.HerdrSession = obs.CurrentHerdrSession()
		opts.HerdrSocketPath = obs.BoundHerdrSock()
		opts.HerdrSessionDir = obs.BoundHerdrDir()
		opts.DisplayName = obs.CurrentDisplayName()
		sessionCfg = sshCfg
		remoteID = opts.HerdrSessionDir
		remoteServer = opts.HerdrSocketPath
	default:
		_ = dialed.Client.Close()
		writeError(w, http.StatusConflict, "unsupported_mux", "cannot attach observed session")
		return
	}
	opts.Register = s.registerOpened(u.ID, h.ID, sessionCfg, loginHash(r), explicitSock, remoteID, remoteServer)

	s.observeSSHBusy(dialed.Client, h.ID)
	live, err := s.startTermSession(ctx, res, u, h, dialed.Client, opts)
	if err != nil {
		sshx.SetBusyObserver(dialed.Client, nil)
		writeError(w, http.StatusConflict, "attach_failed", "remote session is no longer available")
		return
	}
	s.broadcastSessionState(live)
	if live.CurrentPersistence() == store.PersistHerdr {
		s.startHerdrWatch(live, h)
	}
	if live.CurrentPersistence() == store.PersistTmux {
		s.bindTmuxSessionIDOnAttach(ctx, live)
		s.bindTmuxPermissionLaunches(live)
		s.readTmuxPrefixOnAttach(ctx, live)
		s.startTmuxWatch(live, h)
	}
	if s.observer != nil {
		s.observer.NotifyAttached(u.ID, obs.HostID)
	}
	s.audit(r, "session.attach_observed", hostTarget(h), map[string]any{
		"observed_id": obs.ID,
		"session_id":  live.ID,
		"persistence": live.CurrentPersistence(),
	})
	writeJSON(w, http.StatusCreated, live.Info())
}
