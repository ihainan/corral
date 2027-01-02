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
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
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
	observerTitleProbeEvery     = 2 * time.Minute
	observerTitleProbeOutMax    = 128 << 10
	observerHerdrSnapTimeout    = 8 * time.Second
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

type cachedObsLogTS struct {
	rawMtime  int64
	logTS     int64
	wroteTold bool
}

type hostObserver struct {
	mgr     *hostObserverManager
	key     hostObserverKey
	gen     uint64
	cancel  context.CancelFunc
	wakeCh  chan struct{}
	stopped chan struct{}

	scanMu sync.Mutex // serializes scanOnce for this host

	mu                sync.Mutex
	host              *store.Host
	hostCfg           string
	ownClient         *ssh.Client // dedicated background SSH client owned exclusively by this observer
	hostKeyFrozen     bool
	failCount         int
	backoffUntil      time.Time
	explicitWake      bool
	sessions          map[string]*term.Session // obs_* ID -> *term.Session
	acpSessions       map[string]*term.Session // sid -> observed ACP *term.Session (synced under m.mu -> o.mu)
	shells            []DiscoveredShell
	tmuxTrackers      map[string]*tmuxSessionTracker // identity key -> tracker
	herdrSnaps        map[string]*herdr.Snapshot     // obs_* ID -> latest snapshot
	herdrSnapAt       map[string]time.Time
	herdrTimes        map[string]*agentTimes
	herdrWroteMemo    map[string]map[string]rawAdjWrote // obs_* ID -> pane -> last raw/calibrated wrote ms
	herdrLineage      map[string]*lineageTracker
	cachedHerdrList   []herdr.SessionInfo
	lastTimesLocateAt time.Time
	logTSMemo         map[string]cachedObsLogTS // .jsonl log path -> memoized (rawMtime, logTS)
	prevAgentStatus   map[string]string         // obsID+"\x00"+pane -> last status (for completion -> git landed trigger)
	lastEmittedHash   map[string]string         // exposed obs_* ID -> canonical Info SHA-256
	lastEmittedShell  int
	metaCache         hostMetaCache
	probedTitleSIDs   map[string]time.Time // "agy:"+sid or "codex:"+sid -> last probed at
	knownAgySubagents map[string]time.Time // confirmed AGY invoke_subagent UUID -> last observed at
	lastTitleProbeAt  time.Time
	hasActiveAgent    bool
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
	nextGen   uint64
	hosts     map[hostObserverKey]*hostObserver
	hostEpoch map[hostObserverKey]uint64
	userEpoch map[int64]uint64
	bySessID  map[string]*term.Session // obs_* ID -> *term.Session
	sessOwner map[string]int64         // obs_* ID -> ownerID
	userSync  map[int64]time.Time

	acpByHost  map[hostObserverKey]map[string]*acpObservedEntry
	acpClients map[hostObserverKey]*ssh.Client
	acpGen     atomic.Uint64

	// Test hooks (nil in production).
	nowFn             func() time.Time
	dialFn            func(ctx context.Context, ownerID, hostID int64, h *store.Host) (*ssh.Client, error)
	probeFn           func(ctx context.Context, client *ssh.Client, configuredTmuxSocket string) ([]byte, error)
	herdrSnapFn       func(ctx context.Context, client *ssh.Client, socketPath string) (*herdr.Snapshot, error)
	gitLandedFn       func(ctx context.Context, client *ssh.Client, dirs []string, now time.Time) (map[string]*GitLandedInfo, error)
	obsTitlesFn       func(ctx context.Context, client *ssh.Client, agySIDs, codexSIDs []string) (map[string]string, map[string]string, error)
	hasActiveViewerFn func(ownerID int64) bool
}

func newHostObserverManager(s *Server) *hostObserverManager {
	ctx, cancel := context.WithCancel(context.Background())
	return &hostObserverManager{
		s:          s,
		ctx:        ctx,
		cancel:     cancel,
		dialSem:    make(chan struct{}, maxObserverDials),
		hosts:      map[hostObserverKey]*hostObserver{},
		hostEpoch:  map[hostObserverKey]uint64{},
		userEpoch:  map[int64]uint64{},
		bySessID:   map[string]*term.Session{},
		sessOwner:  map[string]int64{},
		userSync:   map[int64]time.Time{},
		acpByHost:  map[hostObserverKey]map[string]*acpObservedEntry{},
		acpClients: map[hostObserverKey]*ssh.Client{},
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
	var acpSessions []*term.Session
	for _, hostMap := range m.acpByHost {
		for _, ent := range hostMap {
			if ent.sess != nil {
				acpSessions = append(acpSessions, ent.sess)
			}
		}
	}
	var acpClients []*ssh.Client
	for _, c := range m.acpClients {
		if c != nil {
			acpClients = append(acpClients, c)
		}
	}
	m.hosts = map[hostObserverKey]*hostObserver{}
	m.acpByHost = map[hostObserverKey]map[string]*acpObservedEntry{}
	m.acpClients = map[hostObserverKey]*ssh.Client{}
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
	for _, s := range acpSessions {
		s.Close("observer stopped")
	}
	for _, c := range acpClients {
		_ = c.Close()
	}
}

func (m *hostObserverManager) hasViewerForUser(ownerID int64) bool {
	if m == nil {
		return false
	}
	if m.hasActiveViewerFn != nil {
		return m.hasActiveViewerFn(ownerID)
	}
	if m.s == nil || m.s.events == nil {
		return false
	}
	return m.s.events.HasConnectedUser(ownerID)
}

func (m *hostObserverManager) isCurrentObserverLocked(o *hostObserver) bool {
	if m == nil || o == nil || m.closed {
		return false
	}
	cur := m.hosts[o.key]
	return cur == o && cur.gen == o.gen
}

func (m *hostObserverManager) isCurrentObserver(o *hostObserver) bool {
	if m == nil || o == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isCurrentObserverLocked(o)
}

// EnsureUserObservedExplicit reconciles eligible hosts for ownerID and wakes
// matching observers for an explicit one-shot discovery scan (used by
// GET /api/discovered-shells and GET /api/hosts/{id}/discovered-sessions even
// when no /api/events/ws browser viewer is currently attached).
func (m *hostObserverManager) EnsureUserObservedExplicit(ownerID, hostID int64) {
	if m == nil || m.s == nil || m.s.store == nil || ownerID <= 0 {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.wg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
		defer cancel()
		m.SyncUserHosts(ctx, ownerID)
		m.mu.Lock()
		var list []*hostObserver
		for k, ob := range m.hosts {
			if k.ownerID == ownerID && (hostID == 0 || k.hostID == hostID) {
				list = append(list, ob)
			}
		}
		m.mu.Unlock()
		for _, ob := range list {
			ob.wakeExplicit()
		}
	}()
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
	m.wg.Add(1)
	m.mu.Unlock()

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
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	startUserEpoch := m.userEpoch[ownerID]
	startHostEpochs := make(map[int64]uint64)
	for k, ep := range m.hostEpoch {
		if k.ownerID == ownerID {
			startHostEpochs[k.hostID] = ep
		}
	}
	m.mu.Unlock()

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
	if m.closed || m.userEpoch[ownerID] != startUserEpoch {
		m.mu.Unlock()
		return
	}
	for k, ob := range m.hosts {
		if k.ownerID != ownerID {
			continue
		}
		if m.hostEpoch[k] != startHostEpochs[k.hostID] {
			continue
		}
		if _, ok := eligible[k.hostID]; !ok {
			delete(m.hosts, k)
			toStop = append(toStop, ob)
		}
	}
	for hid, h := range eligible {
		k := hostObserverKey{ownerID: ownerID, hostID: hid}
		if m.hostEpoch[k] != startHostEpochs[hid] {
			continue
		}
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
		m.nextGen++
		acpCopy := make(map[string]*term.Session, len(m.acpByHost[k]))
		for sid, ent := range m.acpByHost[k] {
			if ent != nil && ent.sess != nil {
				acpCopy[sid] = ent.sess
			}
		}
		ob := &hostObserver{
			mgr:             m,
			key:             k,
			gen:             m.nextGen,
			cancel:          ocancel,
			wakeCh:          make(chan struct{}, 1),
			stopped:         make(chan struct{}),
			host:            h,
			hostCfg:         cfg,
			sessions:        map[string]*term.Session{},
			acpSessions:     acpCopy,
			tmuxTrackers:    map[string]*tmuxSessionTracker{},
			herdrSnaps:      map[string]*herdr.Snapshot{},
			herdrSnapAt:     map[string]time.Time{},
			herdrTimes:      map[string]*agentTimes{},
			herdrWroteMemo:  map[string]map[string]rawAdjWrote{},
			herdrLineage:    map[string]*lineageTracker{},
			logTSMemo:       map[string]cachedObsLogTS{},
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
	m.hostEpoch[k]++
	ob := m.hosts[k]
	delete(m.hosts, k)
	delete(m.userSync, ownerID)
	acpSess, acpClient := m.clearACPHostLocked(ownerID, hostID)
	m.mu.Unlock()
	if ob != nil {
		ob.cancel()
		ob.closeOwnedClient()
		ob.removeAllAndBroadcast()
	}
	for _, sess := range acpSess {
		sess.Close("host invalidated")
	}
	if acpClient != nil {
		_ = acpClient.Close()
	}
}

// ForgetUser tears down all observers and cached observed sessions for ownerID.
func (m *hostObserverManager) ForgetUser(ownerID int64) {
	if m == nil || ownerID <= 0 {
		return
	}
	m.gitLanded.forgetUser(ownerID)
	m.mu.Lock()
	m.userEpoch[ownerID]++
	delete(m.userSync, ownerID)
	var list []*hostObserver
	for k, ob := range m.hosts {
		if k.ownerID == ownerID {
			delete(m.hosts, k)
			list = append(list, ob)
		}
	}
	acpSess, acpClients := m.clearACPUserLocked(ownerID)
	m.mu.Unlock()
	for _, ob := range list {
		ob.cancel()
		ob.closeOwnedClient()
		ob.removeAllAndBroadcast()
	}
	for _, sess := range acpSess {
		sess.Close("user forgotten")
	}
	for _, c := range acpClients {
		_ = c.Close()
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

// hasActiveReadyWatcher reports whether ownerID already has a live, running
// real terminal session matching obs so HostObserver skips raw inst=” Inbox
// delivery recording while the attached watcher owns the session.
func (m *hostObserverManager) hasActiveReadyWatcher(ownerID int64, obs *term.Session) bool {
	if m == nil || m.s == nil || m.s.terms == nil || obs == nil {
		return false
	}
	for _, rs := range m.s.terms.Active(ownerID, obs.HostID) {
		if rs == nil || rs.Observed || !observedMatchesRealSession(obs, rs) {
			continue
		}
		if rs.State() != term.StateRunning {
			continue
		}
		if rs.Client() != nil {
			return true
		}
		if obs.CurrentPersistence() == store.PersistHerdr && m.s.herdrSocks.get(rs.ID) != "" {
			return true
		}
		if len(rs.Meta()) > 0 {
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
		if m.s != nil && m.s.store != nil {
			if h, err := m.s.store.Host(ctx, ownerID, hostID); err == nil && h != nil {
				m.ReconcileACPHost(ctx, ownerID, hostID, h.Name, nil)
			}
		}
		return nil
	}
	ob.mu.Lock()
	ob.failCount = 0
	ob.backoffUntil = time.Time{}
	ob.mu.Unlock()
	ob.scanOnce(ctx, true)
	return nil
}

// hostObserver internals ---------------------------------------------------

func (o *hostObserver) wake() {
	select {
	case o.wakeCh <- struct{}{}:
	default:
	}
}

func (o *hostObserver) wakeExplicit() {
	o.mu.Lock()
	o.explicitWake = true
	o.mu.Unlock()
	o.wake()
}

func (o *hostObserver) hasExplicitWake() bool {
	o.mu.Lock()
	v := o.explicitWake
	o.mu.Unlock()
	return v
}

func (o *hostObserver) consumeExplicitWake() bool {
	o.mu.Lock()
	v := o.explicitWake
	o.explicitWake = false
	o.mu.Unlock()
	return v
}

func (o *hostObserver) closeOwnedClient() {
	// Strictly acquire only o.mu (never o.mgr.mu) so callers already holding
	// m.mu (e.g. SyncUserHosts -> resetConnectionAndBackoff) cannot self-deadlock (P0-1).
	o.mu.Lock()
	c := o.ownClient
	o.ownClient = nil
	if c != nil {
		for _, sess := range o.acpSessions {
			if sess != nil && sess.Client() == c {
				sess.SetClient(nil)
			}
		}
	}
	o.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

func (o *hostObserver) resetConnectionAndBackoff() {
	o.closeOwnedClient()
	o.mu.Lock()
	o.hostKeyFrozen = false
	o.failCount = 0
	o.backoffUntil = time.Time{}
	o.cachedHerdrList = nil
	o.mu.Unlock()
}

func (o *hostObserver) ObserveLoop(ctx context.Context) {
	defer o.closeOwnedClient()
	if o.mgr.hasViewerForUser(o.key.ownerID) || o.hasExplicitWake() {
		o.scanOnce(ctx, o.consumeExplicitWake())
	}
	for {
		if !o.mgr.hasViewerForUser(o.key.ownerID) && !o.hasExplicitWake() {
			// Pause background automatic scans when no browser client is connected
			// to /api/events/ws; WakeUserViewers or explicit discovery endpoints
			// wake the loop immediately.
			select {
			case <-ctx.Done():
				return
			case <-o.wakeCh:
				explicit := o.consumeExplicitWake()
				if explicit || o.mgr.hasViewerForUser(o.key.ownerID) {
					o.scanOnce(ctx, explicit)
				}
			}
			continue
		}
		delay := o.nextWaitDuration()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-o.wakeCh:
			timer.Stop()
			explicit := o.consumeExplicitWake()
			if explicit || o.mgr.hasViewerForUser(o.key.ownerID) {
				o.scanOnce(ctx, explicit)
			}
		case <-timer.C:
			if o.mgr.hasViewerForUser(o.key.ownerID) {
				o.scanOnce(ctx, false)
			}
		}
	}
}

func (o *hostObserver) nextWaitDuration() time.Duration {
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
	return observerPollInterval(hasViewer, hasActive)
}

func (o *hostObserver) acquireClient(ctx context.Context, h *store.Host) (*ssh.Client, error) {
	o.mu.Lock()
	if o.hostKeyFrozen {
		o.mu.Unlock()
		return nil, errors.New("host key changed; observer frozen")
	}
	cur := o.ownClient
	o.mu.Unlock()

	if cur != nil {
		return cur, nil
	}

	// Always dial a dedicated background *ssh.Client owned exclusively by this
	// observer; NEVER borrow an interactive *term.Session's client (which would
	// consume sshx.SessionInUse slots on user terminal connections).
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

	// Stale-generation fence: if this observer was invalidated or cancelled
	// while dialing, immediately close the newly dialed client without storing it.
	o.mgr.mu.Lock()
	stale := !o.mgr.isCurrentObserverLocked(o) || ctx.Err() != nil
	if stale {
		o.mgr.mu.Unlock()
		if client != nil {
			_ = client.Close()
		}
		return nil, context.Canceled
	}
	o.mu.Lock()
	oldOwned := o.ownClient
	o.ownClient = client
	for _, sess := range o.sessions {
		sess.SetClient(client)
	}
	for _, sess := range o.acpSessions {
		if sess != nil {
			sess.SetClient(client)
		}
	}
	o.mu.Unlock()
	for _, ent := range o.mgr.acpByHost[o.key] {
		if ent != nil && ent.sess != nil && ent.sess.Client() != client {
			ent.sess.SetClient(client)
		}
	}
	o.mgr.mu.Unlock()
	if oldOwned != nil && oldOwned != client {
		_ = oldOwned.Close()
	}
	return client, nil
}

func (o *hostObserver) recordFailure() {
	now := o.mgr.now()
	o.closeOwnedClient()
	o.mu.Lock()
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

func mergeHerdrSessionsFromProcs(cached []herdr.SessionInfo, procs []convoProc) []herdr.SessionInfo {
	bySock := make(map[string]herdr.SessionInfo, len(cached))
	out := make([]herdr.SessionInfo, 0, len(cached))
	for _, hi := range cached {
		if hi.SocketPath == "" {
			continue
		}
		if _, dup := bySock[hi.SocketPath]; dup {
			continue
		}
		bySock[hi.SocketPath] = hi
		out = append(out, hi)
	}
	for _, p := range procs {
		if p.herdrSocket == "" {
			continue
		}
		if _, exists := bySock[p.herdrSocket]; exists {
			continue
		}
		base := strings.TrimSuffix(path.Base(p.herdrSocket), ".sock")
		dir := path.Dir(p.herdrSocket)
		dirBase := path.Base(dir)
		name := base
		if name == "" || name == "herdr" || name == "socket" {
			name = dirBase
		}
		isDefault := name == "" || name == "default"
		if isDefault {
			name = "default"
		}
		hi := herdr.SessionInfo{
			Name:       name,
			Default:    isDefault,
			Running:    true,
			SocketPath: p.herdrSocket,
			SessionDir: dir,
		}
		bySock[p.herdrSocket] = hi
		out = append(out, hi)
	}
	return out
}

func (o *hostObserver) scanOnce(ctx context.Context, explicit bool) {
	o.scanMu.Lock()
	defer o.scanMu.Unlock()
	if ctx.Err() != nil || !o.mgr.isCurrentObserver(o) {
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
	if !explicit && !backoffUntil.IsZero() && now.Before(backoffUntil) {
		return
	}
	if !explicit && !o.mgr.hasViewerForUser(o.key.ownerID) {
		return
	}

	// Zero-periodic-exec corrald fast path: when corrald is healthy and running
	// on hostID with agent.locate capability, skip periodic SSH exec
	// hostObserveProbeCommand unless corrald locate is unavailable/degraded.
	var located convoLocated
	var herdrList []herdr.SessionInfo
	usedCorrald := false
	if o.mgr.probeFn == nil && o.mgr.s != nil {
		if cc, ok := o.mgr.s.CorraldClient(o.key.ownerID, o.key.hostID, "agent.locate"); ok && cc != nil {
			o.mu.Lock()
			wantTimes := o.lastTimesLocateAt.IsZero() || now.Sub(o.lastTimesLocateAt) >= 60*time.Second
			o.mu.Unlock()
			lctx, lcancel := context.WithTimeout(ctx, observerScanTimeout)
			raw, lerr := cc.Locate(lctx, proto.AgentLocateParams{Mode: "tmux_all", Times: wantTimes, TmuxSocket: h.TmuxSocket})
			lcancel()
			if lerr == nil && len(raw) > 0 {
				parsed := parseConvoLocate(string(raw))
				if parsed.hasTmuxPanes {
					if !wantTimes {
						needTimes := false
						o.mu.Lock()
						for _, p := range parsed.procs {
							if p.log == "" || !strings.HasSuffix(p.log, ".jsonl") || p.wroteTold {
								continue
							}
							memo, ok := o.logTSMemo[p.log]
							if !ok || memo.rawMtime != p.rawMtime {
								needTimes = true
								break
							}
						}
						o.mu.Unlock()
						if needTimes {
							lctx2, lcancel2 := context.WithTimeout(ctx, observerScanTimeout)
							raw2, lerr2 := cc.Locate(lctx2, proto.AgentLocateParams{Mode: "tmux_all", Times: true, TmuxSocket: h.TmuxSocket})
							lcancel2()
							if lerr2 == nil && len(raw2) > 0 {
								if parsed2 := parseConvoLocate(string(raw2)); parsed2.hasTmuxPanes {
									parsed = parsed2
									wantTimes = true
								}
							}
						}
					}

					o.mu.Lock()
					if wantTimes {
						o.lastTimesLocateAt = now
						nextMemo := make(map[string]cachedObsLogTS)
						for _, p := range parsed.procs {
							if p.log == "" || !strings.HasSuffix(p.log, ".jsonl") {
								continue
							}
							if p.wroteTold && p.wrote > 0 {
								nextMemo[p.log] = cachedObsLogTS{rawMtime: p.rawMtime, logTS: p.wrote, wroteTold: true}
							} else {
								nextMemo[p.log] = cachedObsLogTS{rawMtime: p.rawMtime, logTS: p.wrote, wroteTold: false}
							}
						}
						o.logTSMemo = nextMemo
					} else {
						liveJSONL := make(map[string]struct{})
						for i := range parsed.procs {
							p := &parsed.procs[i]
							if p.log == "" || !strings.HasSuffix(p.log, ".jsonl") {
								continue
							}
							liveJSONL[p.log] = struct{}{}
							if p.wroteTold && p.wrote > 0 {
								if o.logTSMemo == nil {
									o.logTSMemo = map[string]cachedObsLogTS{}
								}
								o.logTSMemo[p.log] = cachedObsLogTS{rawMtime: p.rawMtime, logTS: p.wrote, wroteTold: true}
							} else if memo, ok := o.logTSMemo[p.log]; ok && memo.rawMtime == p.rawMtime && memo.wroteTold && memo.logTS > 0 {
								p.wrote = memo.logTS
								p.wroteTold = true
							}
						}
						for k := range o.logTSMemo {
							if _, keep := liveJSONL[k]; !keep {
								delete(o.logTSMemo, k)
							}
						}
					}
					cachedHerdr := append([]herdr.SessionInfo(nil), o.cachedHerdrList...)
					o.mu.Unlock()

					located = parsed
					herdrList = mergeHerdrSessionsFromProcs(cachedHerdr, located.procs)
					usedCorrald = true
				}
			}
		}
	}

	var client *ssh.Client
	var err error
	needSSHClient := !usedCorrald || len(herdrList) > 0 || o.mgr.dialFn != nil
	if needSSHClient {
		client, err = o.acquireClient(ctx, h)
		if err != nil {
			if ctx.Err() == nil && o.mgr.isCurrentObserver(o) {
				o.recordFailure()
			}
			return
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
			if errors.Is(err, sshx.ErrBusy) || ctx.Err() != nil || !o.mgr.isCurrentObserver(o) {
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
		o.mu.Unlock()
	}

	if ctx.Err() != nil || !o.mgr.isCurrentObserver(o) {
		return
	}
	o.recordSuccess()

	// Process herdr instances sequentially (respecting MaxWatchPerConn = 2) +
	// multi-socket tmux sessions from the single merged probe.
	nextSessions := map[string]*term.Session{}
	var nextShells []DiscoveredShell
	distinctCwds := map[string]struct{}{}
	forceGitCwds := map[string]struct{}{}
	hasActive := false

	// Pre-index candidate log last-write timestamps by session UUID once for all
	// observed herdr instances (zero extra SSH calls).
	candWroteBySID := map[string]int64{}
	for _, c := range located.cands {
		if c.wrote <= 0 {
			continue
		}
		if sid := candLogSessionID(c.log); sid != "" && c.wrote > candWroteBySID[sid] {
			candWroteBySID[sid] = c.wrote
		}
	}

	// 1. Herdr instances.
	type herdrBuild struct {
		sess    *term.Session
		sum     herdrSummary
		snap    *herdr.Snapshot
		socket  string
		lineage *lineageTracker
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

		// Backfill missing Session IDs on observed herdr panes strictly from
		// located /proc lp.sid matching canonicalAgentKind(lp.agent) (never argv
		// resumeOf, which can go stale after in-process /new, and never a child
		// process of another agent kind sharing HERDR_PANE_ID) so cold-start
		// SQLite seeding and batch title lookup match the live session.
		procSIDByPane := map[string]string{}
		rawAt := map[string]int64{}
		for _, lp := range located.procs {
			if !herdrPane.MatchString(lp.herdrPane) {
				continue
			}
			if lp.herdrSocket != "" && lp.herdrSocket != hi.SocketPath {
				continue
			}
			hasLiveSID := lp.sid != "" && !isZeroSessionUUID(lp.sid)
			if hasLiveSID {
				if k := procSIDPaneAgentKey(lp.herdrPane, lp.agent); k != "" {
					if _, exists := procSIDByPane[k]; !exists {
						procSIDByPane[k] = lp.sid
					}
				}
			}
			// Timestamp priority:
			// 1) direct open log mtime (lp.wrote)
			// 2) exact live lp.sid match in located.cands
			// 3) same-cwd post-start candidate heuristic (procWrote)
			// 4) timestamp-only fallback via argv resumeOf (never assigned to ag.Session)
			w := lp.wrote
			if w == 0 && hasLiveSID {
				w = candWroteBySID[strings.ToLower(lp.sid)]
			}
			if w == 0 {
				w = procWrote(lp, located.cands)
			}
			if w == 0 {
				if rsid := located.resumeOf[lp.pid]; rsid != "" && !isZeroSessionUUID(rsid) {
					w = candWroteBySID[strings.ToLower(rsid)]
				}
			}
			if w > rawAt[lp.herdrPane] {
				rawAt[lp.herdrPane] = w
			}
		}
		liveSnapPanes := map[string]struct{}{}
		for _, list := range [][]herdr.Pane{snap.Panes, snap.Agents} {
			for _, p := range list {
				if p.ID == "" {
					continue
				}
				liveSnapPanes[p.ID] = struct{}{}
				if rawAt[p.ID] > 0 {
					continue
				}
				sid := agentSession(p)
				if sid == "" {
					sid = procSIDByPane[procSIDPaneAgentKey(p.ID, p.Agent)]
				}
				if sid != "" && !isZeroSessionUUID(sid) {
					if w := candWroteBySID[strings.ToLower(sid)]; w > 0 {
						rawAt[p.ID] = w
					}
				}
			}
		}
		if len(rawAt) > 0 {
			at := make(map[string]int64, len(rawAt))
			nowMs := now.UnixMilli()
			hasHostNow := located.hostNow > 0
			var clockOff int64
			if hasHostNow {
				clockOff = located.hostNow - nowMs
			}
			o.mu.Lock()
			if o.herdrWroteMemo == nil {
				o.herdrWroteMemo = map[string]map[string]rawAdjWrote{}
			}
			memo := o.herdrWroteMemo[obsID]
			if memo == nil {
				memo = map[string]rawAdjWrote{}
				o.herdrWroteMemo[obsID] = memo
			}
			for pane := range memo {
				if _, ok := liveSnapPanes[pane]; !ok {
					if _, inRaw := rawAt[pane]; !inRaw {
						delete(memo, pane)
					}
				}
			}
			for pane, rawW := range rawAt {
				if rawW <= 0 {
					continue
				}
				prev, hasPrev := memo[pane]
				if hasPrev && prev.raw == rawW && prev.adj > 0 {
					at[pane] = prev.adj
					continue
				}
				adj := rawW
				if hasHostNow {
					adj = rawW - clockOff
					if adj <= 0 {
						adj = 1
					}
					if adj > nowMs {
						adj = nowMs
					}
				}
				if hasPrev && prev.adj > 0 && rawW > prev.raw && adj < prev.adj {
					adj = prev.adj
				}
				memo[pane] = rawAdjWrote{raw: rawW, adj: adj}
				at[pane] = adj
			}
			o.mu.Unlock()
			if len(at) > 0 {
				times.found(at, now)
			}
		}

		sum := summarize(muxSession, snap, times, false, false)
		times.prime()

		applyObservedHerdrProcSIDs(&sum, procSIDByPane)

		agentCount := 0
		for wi := range sum.Workspaces {
			for ai := range sum.Workspaces[wi].Agents {
				ag := &sum.Workspaces[wi].Agents[ai]
				agentCount++
				if ag.Status == herdr.StatusWorking || ag.Status == herdr.StatusBlocked {
					hasActive = true
				}
				normalizeObservedAgentTitle(ag, "")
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

		// Apply herdr parent-child lineage decoration (snapshot metadata tokens,
		// persisted agent_lineage rows, and /proc CORRAL_PARENT_* env linkage)
		// BEFORE PublishMeta and autoWakeSnoozedIfHardAsk so observed sessions
		// match interactive herdr.Watcher lineage identically.
		var lt *lineageTracker
		if o.mgr.s != nil && o.mgr.s.store != nil {
			srvKey := herdrServerKey(h, hi.SocketPath)
			o.mu.Lock()
			if o.herdrLineage == nil {
				o.herdrLineage = map[string]*lineageTracker{}
			}
			lt = o.herdrLineage[obsID]
			if lt == nil || lt.server != srvKey || lt.sess != sess {
				lt = o.mgr.s.newLineageTracker(sess, srvKey, hi.SocketPath, muxSession)
				o.herdrLineage[obsID] = lt
			}
			o.mu.Unlock()
			lt.OnSnapshot(ctx, snap)
			for _, p := range located.procs {
				if !herdrPane.MatchString(p.herdrPane) {
					continue
				}
				if p.herdrSocket != "" && p.herdrSocket != hi.SocketPath {
					continue
				}
				if p.corralParentPane != "" && herdrPaneID.MatchString(p.corralParentPane) && p.corralParentPane != p.herdrPane {
					childInfo, _ := lt.liveOf(p.herdrPane)
					lt.RecordCorralSpawn(ctx, p.herdrPane, childInfo.TerminalID, p.corralParentPane, p.corralParentTerm, p.corralParentSession, "proc-env:"+p.corralParentPane+":"+p.herdrPane)
				} else if p.corralParentSession != "" {
					lt.RecordEnvLink(ctx, p.herdrPane, p.corralParentSession)
				}
				if p.log != "" && !isZeroSessionUUID(p.sid) {
					lt.notePaneLog(p.herdrPane, p.agent, p.sid, p.log)
				}
			}
			lt.decorate(&sum)
		}

		nextSessions[sess.ID] = sess
		herdrBuilds = append(herdrBuilds, herdrBuild{
			sess:    sess,
			sum:     sum,
			snap:    snap,
			socket:  hi.SocketPath,
			lineage: lt,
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

	// 2b. Seed bare observed agy/codex titles from SQLite (0 SSH cost) and run a
	// throttled lightweight read-only batch lookup for any remaining bare SIDs so
	// obs_* cold-start sidebars immediately show real conversation topics.
	var obsWorkspaces [][]herdrWorkspace
	for i := range herdrBuilds {
		obsWorkspaces = append(obsWorkspaces, herdrBuilds[i].sum.Workspaces)
	}
	for i := range tmuxBuilds {
		obsWorkspaces = append(obsWorkspaces, tmuxBuilds[i].sum.Workspaces)
	}
	if len(obsWorkspaces) > 0 {
		o.enrichObservedTitles(ctx, client, obsWorkspaces, now)
	}

	// 3. Throttled (20s) local-only Git landed probe across distinct agent cwds.
	gitByCwd := o.refreshGitLanded(ctx, client, distinctCwds, forceGitCwds, now)

	// 4. Prepare serialized Meta before acquiring the commit lock.
	herdrMeta := make([][]byte, len(herdrBuilds))
	for i := range herdrBuilds {
		b := &herdrBuilds[i]
		b.sum.GitLandedByCwd = attachGitLandedToWorkspaces(b.sum.Workspaces, gitByCwd)
		if raw, merr := json.Marshal(b.sum); merr == nil {
			herdrMeta[i] = raw
		}
	}
	tmuxMeta := make([][]byte, len(tmuxBuilds))
	for i := range tmuxBuilds {
		b := &tmuxBuilds[i]
		b.sum.GitLandedByCwd = attachGitLandedToWorkspaces(b.sum.Workspaces, gitByCwd)
		if raw, merr := json.Marshal(b.sum); merr == nil {
			tmuxMeta[i] = raw
		}
	}

	// 5. Stale-generation fenced atomic swap of active observed sessions & shells.
	// Lock order strictly follows m.mu -> o.mu.
	type removedSess struct {
		id   string
		sess *term.Session
	}
	var removed []removedSess

	o.mgr.mu.Lock()
	if !o.mgr.isCurrentObserverLocked(o) || ctx.Err() != nil {
		o.mgr.mu.Unlock()
		// Discard stale scan results without resurrecting any obs_* sessions.
		o.mu.Lock()
		existing := make(map[string]*term.Session, len(o.sessions))
		for id, s := range o.sessions {
			existing[id] = s
		}
		o.mu.Unlock()
		for id, sess := range nextSessions {
			if existing[id] != sess {
				sess.Close("observer stale scan discarded")
			}
		}
		return
	}
	o.mu.Lock()
	for id, old := range o.sessions {
		if _, keep := nextSessions[id]; !keep {
			removed = append(removed, removedSess{id: id, sess: old})
			delete(o.herdrSnaps, id)
			delete(o.herdrSnapAt, id)
			delete(o.herdrTimes, id)
			delete(o.herdrWroteMemo, id)
			delete(o.herdrLineage, id)
			delete(o.tmuxTrackers, id)
		}
	}
	o.sessions = nextSessions
	o.shells = nextShells
	o.hasActiveAgent = hasActive
	o.mu.Unlock()

	for _, rm := range removed {
		if o.mgr.bySessID[rm.id] == rm.sess {
			delete(o.mgr.bySessID, rm.id)
			delete(o.mgr.sessOwner, rm.id)
		}
	}
	for id, sess := range nextSessions {
		o.mgr.bySessID[id] = sess
		o.mgr.sessOwner[id] = o.key.ownerID
	}
	o.mgr.mu.Unlock()

	// 6. Record Inbox v2 deliveries (resolving canonical TurnMarks), publish Meta,
	//    register herdrSocks, clean up removed sessions, and wake snoozed hard-asks.
	for i := range herdrBuilds {
		if !o.mgr.isCurrentObserver(o) {
			break
		}
		b := &herdrBuilds[i]
		info := b.sess.Info()
		rawMeta := herdrMeta[i]
		if o.mgr.s != nil && !o.mgr.hasActiveReadyWatcher(o.key.ownerID, b.sess) {
			resolved := o.mgr.s.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
				OwnerID:        o.key.ownerID,
				HostID:         h.ID,
				Server:         info.InboxServerKey,
				SourceLabel:    info.SourceLabel,
				SourceKind:     "herdr",
				AllowBaseline:  true,
				Workspaces:     b.sum.Workspaces,
				GitLandedByCwd: b.sum.GitLandedByCwd,
			})
			if applyResolvedTurnMarksToWorkspaces(b.sum.Workspaces, resolved) {
				if updated, merr := json.Marshal(b.sum); merr == nil {
					rawMeta = updated
				}
			}
		}
		if len(rawMeta) > 0 {
			b.sess.PublishMeta(rawMeta)
		}
		if o.mgr.isCurrentObserver(o) {
			o.registerObservedHerdrSocks(b.sess, h, b.socket, b.snap, b.lineage, now)
			if o.mgr.s != nil {
				o.mgr.s.autoWakeSnoozedIfHardAsk(o.key.ownerID, h.ID, info.InboxServerKey, b.sum.Workspaces)
			}
		}
	}
	for i := range tmuxBuilds {
		if !o.mgr.isCurrentObserver(o) {
			break
		}
		b := &tmuxBuilds[i]
		info := b.sess.Info()
		rawMeta := tmuxMeta[i]
		if o.mgr.s != nil && !o.mgr.hasActiveReadyWatcher(o.key.ownerID, b.sess) {
			resolved := o.mgr.s.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
				OwnerID:         o.key.ownerID,
				HostID:          h.ID,
				Server:          info.InboxServerKey,
				SourceLabel:     info.SourceLabel,
				SourceKind:      "tmux",
				AllowBaseline:   false,
				Workspaces:      b.sum.Workspaces,
				RawStatusByPane: b.sum.inboxRawStatus,
				RawMarkByPane:   b.sum.inboxRawMarks,
				GitLandedByCwd:  b.sum.GitLandedByCwd,
			})
			if applyResolvedTurnMarksToWorkspaces(b.sum.Workspaces, resolved) {
				if updated, merr := json.Marshal(b.sum); merr == nil {
					rawMeta = updated
				}
			}
		}
		if len(rawMeta) > 0 {
			b.sess.PublishMeta(rawMeta)
		}
		if o.mgr.isCurrentObserver(o) && o.mgr.s != nil {
			o.mgr.s.autoWakeSnoozedIfHardAsk(o.key.ownerID, h.ID, info.InboxServerKey, b.sum.Workspaces)
		}
	}

	for _, rm := range removed {
		rm.sess.Close("observed session ended")
		if o.mgr.s != nil {
			o.mgr.s.herdrSocks.set(rm.id, "")
		}
	}

	// 7. Reconcile Antigravity ACP workers on this host via corrald (race-free
	// against direct UpsertACPSession calls because ACP entries live outside o.sessions).
	if o.mgr.isCurrentObserver(o) {
		o.mgr.ReconcileACPHost(ctx, o.key.ownerID, o.key.hostID, h.Name, client)
	}

	if o.mgr.isCurrentObserver(o) {
		o.reconcileAndBroadcast()
	}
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

func normalizeObservedAgentTitle(ag *herdrAgent, hostShort string) {
	if ag == nil {
		return
	}
	if hostShort != "" && isTmuxDefaultHostTitle(ag.Title, hostShort) {
		ag.Title = ""
		ag.BareTitle = true
	}
	if isCodexAgent(ag.Agent) {
		thread, bare := codexTitleParts(ag.Agent, ag.Title, ag.Cwd)
		if thread == "" && codexTitleWaits(ag.Title) {
			bare = true
		}
		if thread != "" && ag.ThreadTitle == "" {
			ag.ThreadTitle = truncate(thread, 120)
		}
		if bare {
			ag.BareTitle = true
		}
		return
	}
	if isAgyAgent(ag.Agent) {
		thread, bare := agyTitleParts(ag.Agent, ag.Title, ag.Cwd)
		if thread != "" && ag.ThreadTitle == "" {
			ag.ThreadTitle = truncate(thread, 120)
		}
		if bare {
			ag.BareTitle = true
		}
		return
	}
	cleaned, bare := convo.CleanTerminalAgentTitle(ag.Agent, ag.Title)
	if bare {
		ag.BareTitle = true
	} else if cleaned != "" && ag.ThreadTitle == "" && !strings.EqualFold(cleaned, strings.TrimSpace(ag.Title)) {
		ag.ThreadTitle = truncate(cleaned, 120)
	}
}

func (o *hostObserver) applyHostMetaCache(ag *herdrAgent, now time.Time) {
	if ag == nil {
		return
	}
	cacheKey := ag.Agent + "\x00" + ag.Session
	if ag.Session == "" {
		cacheKey = ag.Agent + "\x00" + ag.Cwd + "\x00" + ag.PaneID
	}
	if ag.ThreadTitle != "" && !convo.IsGenericGeneratedTitle(ag.ThreadTitle) {
		o.metaCache.put(cacheKey, ag.ThreadTitle, ag.Since, now)
		return
	}
	if ag.Title != "" && !ag.BareTitle {
		if cleaned, isBare := convo.CleanTerminalAgentTitle(ag.Agent, ag.Title); !isBare && cleaned != "" && !convo.IsGenericGeneratedTitle(cleaned) {
			o.metaCache.put(cacheKey, cleaned, ag.Since, now)
			return
		}
		ag.BareTitle = true
	}
	if title, ts, ok := o.metaCache.get(cacheKey, now); ok {
		if ag.ThreadTitle == "" && title != "" && !convo.IsGenericGeneratedTitle(title) {
			ag.ThreadTitle = title
		}
		if ag.Since == 0 && ts > 0 {
			ag.Since = ts
		}
	}
}

func (o *hostObserver) enrichObservedTitles(ctx context.Context, client *ssh.Client, groups [][]herdrWorkspace, now time.Time) {
	if o == nil || o.mgr == nil {
		return
	}
	// Step 1: Collect bare agy/codex panes missing ThreadTitle (and live agy
	// panes with UUID sessions for subagent transcript filtering) and seed from
	// SQLite at 0 SSH cost.
	agyKeys := map[string]struct{}{}
	codexKeys := map[string]struct{}{}
	for _, wsList := range groups {
		for wi := range wsList {
			for ai := range wsList[wi].Agents {
				ag := &wsList[wi].Agents[ai]
				if ag.Exited || ag.Session == "" {
					continue
				}
				sid := strings.ToLower(strings.TrimSpace(ag.Session))
				if !sessionUUID.MatchString(sid) {
					continue
				}
				if isAgyAgent(ag.Agent) {
					agyKeys[sid] = struct{}{}
				} else if ag.BareTitle && ag.ThreadTitle == "" && isCodexAgent(ag.Agent) {
					codexKeys[sid] = struct{}{}
				}
			}
		}
	}
	if len(agyKeys) == 0 && len(codexKeys) == 0 {
		return
	}

	agyTitles := map[string]string{}
	codexTitles := map[string]string{}
	if o.mgr.s != nil && o.mgr.s.store != nil && o.key.ownerID > 0 {
		keys := make([]string, 0, len(agyKeys)+len(codexKeys))
		for sid := range agyKeys {
			keys = append(keys, "agy-sid:"+sid)
		}
		for sid := range codexKeys {
			keys = append(keys, "codex-sid:"+sid)
		}
		sctx, scancel := context.WithTimeout(ctx, 2*time.Second)
		cached, err := o.mgr.s.store.CachedThoughtTranslations(sctx, o.key.ownerID, "_", keys)
		scancel()
		if err == nil && len(cached) > 0 {
			for k, v := range cached {
				v = strings.TrimSpace(v)
				if v == "" || convo.IsGenericGeneratedTitle(v) {
					continue
				}
				if sid, ok := strings.CutPrefix(k, "agy-sid:"); ok {
					agyTitles[sid] = v
				} else if sid, ok := strings.CutPrefix(k, "codex-sid:"); ok {
					codexTitles[sid] = v
				}
			}
		}
	}

	// Step 2: Determine remaining uncached bare SIDs that are due for a
	// throttled lightweight read-only host lookup.
	var missingAgy, missingCodex []string
	o.mu.Lock()
	if o.probedTitleSIDs == nil {
		o.probedTitleSIDs = map[string]time.Time{}
	}
	if o.knownAgySubagents == nil {
		o.knownAgySubagents = map[string]time.Time{}
	}
	// Prune stale probe entries.
	for k, ts := range o.probedTitleSIDs {
		if now.Sub(ts) >= observerTitleProbeEvery*2 {
			delete(o.probedTitleSIDs, k)
		}
	}
	for k, ts := range o.knownAgySubagents {
		if now.Sub(ts) >= observerTitleProbeEvery*2 {
			delete(o.knownAgySubagents, k)
		}
	}
	for sid := range agyKeys {
		if agyTitles[sid] != "" {
			continue
		}
		if ts := o.probedTitleSIDs["agy:"+sid]; ts.IsZero() || now.Sub(ts) >= observerTitleProbeEvery {
			missingAgy = append(missingAgy, sid)
		}
	}
	for sid := range codexKeys {
		if codexTitles[sid] != "" {
			continue
		}
		if ts := o.probedTitleSIDs["codex:"+sid]; ts.IsZero() || now.Sub(ts) >= observerTitleProbeEvery {
			missingCodex = append(missingCodex, sid)
		}
	}
	sort.Strings(missingAgy)
	sort.Strings(missingCodex)
	if len(missingAgy) > 32 {
		missingAgy = missingAgy[:32]
	}
	if len(missingCodex) > 32 {
		missingCodex = missingCodex[:32]
	}
	if len(missingAgy) > 0 || len(missingCodex) > 0 {
		for _, sid := range missingAgy {
			o.probedTitleSIDs["agy:"+sid] = now
		}
		for _, sid := range missingCodex {
			o.probedTitleSIDs["codex:"+sid] = now
		}
		o.lastTitleProbeAt = now
	}
	o.mu.Unlock()

	if (len(missingAgy) > 0 || len(missingCodex) > 0) && (client != nil || o.mgr.obsTitlesFn != nil) {
		pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
		var probedAgy, probedCodex map[string]string
		var probedSubagents map[string]bool
		var err error
		if o.mgr.obsTitlesFn != nil {
			probedAgy, probedCodex, err = o.mgr.obsTitlesFn(pctx, client, missingAgy, missingCodex)
		} else {
			probedAgy, probedCodex, probedSubagents, err = probeObservedTitlesBatchDetail(pctx, client, missingAgy, missingCodex)
		}
		pcancel()
		if err == nil {
			if len(probedSubagents) > 0 {
				o.mu.Lock()
				if o.knownAgySubagents == nil {
					o.knownAgySubagents = map[string]time.Time{}
				}
				for sid := range probedSubagents {
					o.knownAgySubagents[sid] = now
				}
				o.mu.Unlock()
			}
			for sid, title := range probedAgy {
				if probedSubagents[sid] {
					continue
				}
				if title != "" && !convo.IsGenericGeneratedTitle(title) {
					agyTitles[sid] = title
					if o.mgr.s != nil && o.mgr.s.store != nil && o.key.ownerID > 0 {
						sctx, scancel := context.WithTimeout(ctx, 2*time.Second)
						_ = o.mgr.s.store.PutThoughtTranslation(sctx, o.key.ownerID, "agy-sid:"+sid, "_", title)
						scancel()
					}
				}
			}
			for sid, title := range probedCodex {
				if title != "" && !convo.IsGenericGeneratedTitle(title) {
					codexTitles[sid] = title
					if o.mgr.s != nil && o.mgr.s.store != nil && o.key.ownerID > 0 {
						sctx, scancel := context.WithTimeout(ctx, 2*time.Second)
						_ = o.mgr.s.store.PutThoughtTranslation(sctx, o.key.ownerID, "codex-sid:"+sid, "_", title)
						scancel()
					}
				}
			}
		}
	}

	o.mu.Lock()
	subagentsSnap := make(map[string]bool, len(o.knownAgySubagents))
	for sid := range o.knownAgySubagents {
		subagentsSnap[sid] = true
	}
	o.mu.Unlock()

	// Step 3: Clear confirmed AGY subagent session IDs and populate ThreadTitle
	// and metaCache on all matching panes.
	for _, wsList := range groups {
		for wi := range wsList {
			for ai := range wsList[wi].Agents {
				ag := &wsList[wi].Agents[ai]
				if ag.Exited || ag.Session == "" {
					continue
				}
				sid := strings.ToLower(strings.TrimSpace(ag.Session))
				if isAgyAgent(ag.Agent) && subagentsSnap[sid] {
					ag.Session = ""
					continue
				}
				if !ag.BareTitle || ag.ThreadTitle != "" {
					continue
				}
				var title string
				if isAgyAgent(ag.Agent) {
					title = agyTitles[sid]
				} else if isCodexAgent(ag.Agent) {
					title = codexTitles[sid]
				}
				if title != "" {
					ag.ThreadTitle = truncate(title, 120)
					cacheKey := ag.Agent + "\x00" + ag.Session
					o.metaCache.put(cacheKey, ag.ThreadTitle, ag.Since, now)
				}
			}
		}
	}
}

func observedTitlesCommand(agySIDs, codexSIDs []string) string {
	var safeAgy, safeCodex []string
	for _, sid := range agySIDs {
		sid = strings.ToLower(strings.TrimSpace(sid))
		if sessionUUID.MatchString(sid) {
			safeAgy = append(safeAgy, sid)
		}
	}
	for _, sid := range codexSIDs {
		sid = strings.ToLower(strings.TrimSpace(sid))
		if sessionUUID.MatchString(sid) {
			safeCodex = append(safeCodex, sid)
		}
	}
	aj, _ := json.Marshal(safeAgy)
	cj, _ := json.Marshal(safeCodex)
	return `command -v python3 >/dev/null 2>&1 || exit 0
exec python3 -I -c ` + sshx.QuoteShell(observedTitlesScript) + ` ` + sshx.QuoteShell(string(aj)) + ` ` + sshx.QuoteShell(string(cj))
}

const observedTitlesScript = `import glob, json, os, re, sqlite3, sys, urllib.parse

agy_sids = json.loads(sys.argv[1]) if len(sys.argv) > 1 else []
codex_sids = json.loads(sys.argv[2]) if len(sys.argv) > 2 else []
user_req_re = re.compile(r'<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>', re.S)

def extract_req(content):
    m = user_req_re.search(content)
    if m:
        return m.group(1).strip()[:400]
    if '<USER_REQUEST>' in content:
        return content.split('<USER_REQUEST>', 1)[1].strip()[:400]
    if '<CONTEXT_SUMMARY>' in content or '<SYSTEM_MESSAGE>' in content:
        return ''
    return content.strip()[:400]

agy_out = {}
if agy_sids:
    base = os.environ.get('ANTIGRAVITY_CLI_HOME') or os.path.expanduser('~/.gemini/antigravity-cli')
    meta_map = {}
    meta_mtime = 0.0
    mpath = os.path.join(base, 'cache', 'conversation_metadata.json')
    if os.path.isfile(mpath):
        try:
            meta_mtime = os.path.getmtime(mpath)
            raw = json.loads(open(mpath, 'rb').read(4 * 1024 * 1024).decode('utf-8', 'replace'))
            if isinstance(raw, dict):
                if isinstance(raw.get('conversations'), list):
                    for item in raw['conversations']:
                        if isinstance(item, dict):
                            cid = (item.get('conversation_id') or item.get('id') or '').lower()
                            if cid:
                                meta_map[cid] = item
                else:
                    for k, v in raw.items():
                        if isinstance(v, dict):
                            meta_map[k.lower()] = v
            elif isinstance(raw, list):
                for item in raw:
                    if isinstance(item, dict):
                        cid = (item.get('conversation_id') or item.get('id') or '').lower()
                        if cid:
                            meta_map[cid] = item
        except Exception:
            pass
    con = None
    db_mtime = 0.0
    db_path = os.path.join(base, 'conversation_summaries.db')
    if os.path.isfile(db_path):
        try:
            db_mtime = os.path.getmtime(db_path)
            con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
        except Exception:
            con = None
    for sid in agy_sids:
        db_title, db_preview = '', ''
        if con is not None:
            try:
                row = con.execute('SELECT title, preview FROM conversation_summaries WHERE conversation_id = ?', (sid,)).fetchone()
                if row:
                    db_title = (row[0] or '')[:200]
                    db_preview = (row[1] or '')[:200]
            except Exception:
                pass
        m_title, m_preview, m_ts = '', '', 0.0
        entry = meta_map.get(sid)
        if isinstance(entry, dict):
            m_title = str(entry.get('title') or entry.get('summary') or entry.get('name') or '')[:200]
            m_preview = str(entry.get('preview') or entry.get('last_message') or '')[:200]
            try:
                m_ts = float(entry.get('updated_at') or entry.get('updatedAt') or entry.get('last_modified') or meta_mtime)
            except Exception:
                m_ts = meta_mtime
        stitle = m_title if (m_title.strip() and (not db_title.strip() or m_ts > db_mtime)) else (db_title or m_title)
        preview = m_preview or db_preview
        first = ''
        is_subagent = False
        logs_dir = os.path.join(base, 'brain', sid, '.system_generated', 'logs')
        tpath = os.path.join(logs_dir, 'transcript.jsonl')
        if not os.path.isfile(tpath):
            tpath = os.path.join(logs_dir, 'transcript_full.jsonl')
        if os.path.isfile(tpath):
            try:
                sz = os.path.getsize(tpath)
                if sz > 0:
                    first_type = ''
                    first_has_user_req = False
                    has_user_input = False
                    head_cap = 256 * 1024
                    with open(tpath, 'rb') as f:
                        head = f.read(head_cap)
                        for line in head.splitlines():
                            if not line.strip():
                                continue
                            if first_type and b'"USER_INPUT"' not in line:
                                continue
                            try:
                                o = json.loads(line)
                            except Exception:
                                continue
                            if not isinstance(o, dict):
                                continue
                            ot = o.get('type') or ''
                            if not first_type and ot:
                                first_type = ot
                                c = o.get('content')
                                if isinstance(c, str) and '<USER_REQUEST>' in c:
                                    first_has_user_req = True
                            if ot == 'USER_INPUT':
                                has_user_input = True
                                if not first and not stitle.strip() and isinstance(o.get('content'), str):
                                    txt = extract_req(o['content'])
                                    if txt:
                                        first = txt
                                if first or stitle.strip():
                                    break
                        if not has_user_input and sz > head_cap:
                            tail_cap = 512 * 1024
                            seek_pos = max(head_cap, sz - tail_cap)
                            f.seek(seek_pos)
                            if seek_pos > head_cap:
                                f.readline()
                            for line in f:
                                if b'"USER_INPUT"' not in line:
                                    continue
                                try:
                                    o = json.loads(line)
                                    if isinstance(o, dict) and o.get('type') == 'USER_INPUT':
                                        has_user_input = True
                                        break
                                except Exception:
                                    pass
                    if not has_user_input and first_type == 'SYSTEM_MESSAGE' and not first_has_user_req:
                        is_subagent = True
            except Exception:
                pass
        row_out = {'summary_title': '' if is_subagent else stitle, 'preview': '' if is_subagent else preview, 'first': '' if is_subagent else first}
        if is_subagent:
            row_out['subagent'] = True
        agy_out[sid] = row_out
    if con is not None:
        try:
            con.close()
        except Exception:
            pass

codex_out = {}
if codex_sids:
    want = set(codex_sids)
    homes = []
    ch = os.environ.get('CODEX_HOME')
    if ch:
        homes.append(ch)
    homes.append(os.path.expanduser('~/.codex'))
    seen_h = set()
    for h in homes:
        if not h or h in seen_h or not os.path.isdir(h):
            continue
        seen_h.add(h)
        idx_path = os.path.join(h, 'session_index.jsonl')
        if os.path.isfile(idx_path):
            try:
                with open(idx_path, 'rb') as f:
                    for line in f:
                        try:
                            o = json.loads(line)
                            tid = str(o.get('id') or '').lower()
                            if tid in want:
                                name = str(o.get('thread_name') or '').strip()[:200]
                                if name:
                                    codex_out.setdefault(tid, {})['name'] = name
                        except Exception:
                            pass
            except Exception:
                pass
        dbs = sorted(glob.glob(os.path.join(h, 'state_*.sqlite')), reverse=True)
        for dbp in dbs[:2]:
            try:
                con = sqlite3.connect('file:' + urllib.parse.quote(dbp) + '?mode=ro', uri=True, timeout=2)
                for tid in list(want):
                    row = con.execute('SELECT title, first_user_message FROM threads WHERE id = ?', (tid,)).fetchone()
                    if row:
                        rec = codex_out.setdefault(tid, {})
                        if row[0] and not rec.get('title'):
                            rec['title'] = str(row[0])[:200]
                        if row[1] and not rec.get('first'):
                            rec['first'] = str(row[1])[:400]
                con.close()
            except Exception:
                pass

sys.stdout.write(json.dumps({'agy': agy_out, 'codex': codex_out}))
`

func probeObservedTitlesBatch(ctx context.Context, client *ssh.Client, agySIDs, codexSIDs []string) (map[string]string, map[string]string, error) {
	agy, codex, _, err := probeObservedTitlesBatchDetail(ctx, client, agySIDs, codexSIDs)
	return agy, codex, err
}

func probeObservedTitlesBatchDetail(ctx context.Context, client *ssh.Client, agySIDs, codexSIDs []string) (map[string]string, map[string]string, map[string]bool, error) {
	if client == nil || (len(agySIDs) == 0 && len(codexSIDs) == 0) {
		return nil, nil, nil, nil
	}
	res, err := sshx.Exec(ctx, client, observedTitlesCommand(agySIDs, codexSIDs), observerTitleProbeOutMax, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
	if err != nil {
		return nil, nil, nil, err
	}
	return parseObservedTitlesBatch(res.Out), parseObservedCodexTitlesBatch(res.Out), parseObservedAgySubagentsBatch(res.Out), nil
}

func parseObservedTitlesBatch(raw []byte) map[string]string {
	var parsed struct {
		Agy map[string]struct {
			SummaryTitle string `json:"summary_title"`
			Preview      string `json:"preview"`
			First        string `json:"first"`
			Subagent     bool   `json:"subagent"`
		} `json:"agy"`
	}
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.Agy) == 0 {
		return nil
	}
	out := make(map[string]string, len(parsed.Agy))
	for sid, row := range parsed.Agy {
		if row.Subagent {
			continue
		}
		sid = strings.ToLower(strings.TrimSpace(sid))
		if !sessionUUID.MatchString(sid) {
			continue
		}
		if t := agyFallbackTitle(agyPaneTitleInfo{
			SID:          sid,
			SummaryTitle: row.SummaryTitle,
			Preview:      row.Preview,
			First:        row.First,
		}); t != "" {
			out[sid] = t
		}
	}
	return out
}

func parseObservedAgySubagentsBatch(raw []byte) map[string]bool {
	var parsed struct {
		Agy map[string]struct {
			Subagent bool `json:"subagent"`
		} `json:"agy"`
	}
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.Agy) == 0 {
		return nil
	}
	var out map[string]bool
	for sid, row := range parsed.Agy {
		if !row.Subagent {
			continue
		}
		sid = strings.ToLower(strings.TrimSpace(sid))
		if !sessionUUID.MatchString(sid) {
			continue
		}
		if out == nil {
			out = make(map[string]bool)
		}
		out[sid] = true
	}
	return out
}

func parseObservedCodexTitlesBatch(raw []byte) map[string]string {
	var parsed struct {
		Codex map[string]struct {
			Name  string `json:"name"`
			Title string `json:"title"`
			First string `json:"first"`
		} `json:"codex"`
	}
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.Codex) == 0 {
		return nil
	}
	out := make(map[string]string, len(parsed.Codex))
	for sid, row := range parsed.Codex {
		sid = strings.ToLower(strings.TrimSpace(sid))
		if !sessionUUID.MatchString(sid) {
			continue
		}
		if t := codexName(row.Name, row.Title, row.First); t != "" {
			out[sid] = t
		}
	}
	return out
}

func procSIDPaneAgentKey(paneID, agent string) string {
	paneID = strings.TrimSpace(paneID)
	kind := canonicalAgentKind(agent)
	if paneID == "" || kind == "" {
		return ""
	}
	return paneID + "\x00" + kind
}

// applyObservedHerdrProcSIDs binds authoritative /proc session IDs (matched by
// both pane ID and canonicalAgentKind so a child codex/claude process never
// overwrites an agy pane's session) and enforces cross-pane AGY SID exclusivity.
func applyObservedHerdrProcSIDs(sum *herdrSummary, procSIDByPane map[string]string) {
	if sum == nil {
		return
	}
	authAgySIDOwner := map[string]string{}
	authAgyPane := map[string]bool{}
	for wi := range sum.Workspaces {
		for ai := range sum.Workspaces[wi].Agents {
			ag := &sum.Workspaces[wi].Agents[ai]
			if ag.Exited {
				continue
			}
			if isAgyAgent(ag.Agent) {
				if pinnedSID := extractPinnedAgyConversationFromTitle(ag.Title); pinnedSID != "" {
					ag.Session = pinnedSID
					if ns := normalizeSessionID(pinnedSID); ns != "" {
						authAgySIDOwner[ns] = ag.PaneID
					}
					authAgyPane[ag.PaneID] = true
					continue
				}
				if psid := procSIDByPane[procSIDPaneAgentKey(ag.PaneID, ag.Agent)]; psid != "" {
					ag.Session = psid
					if ns := normalizeSessionID(psid); ns != "" {
						authAgySIDOwner[ns] = ag.PaneID
					}
					authAgyPane[ag.PaneID] = true
				}
				continue
			}
			if ag.Session == "" {
				if psid := procSIDByPane[procSIDPaneAgentKey(ag.PaneID, ag.Agent)]; psid != "" {
					ag.Session = psid
				}
			}
		}
	}
	if len(authAgySIDOwner) > 0 {
		for wi := range sum.Workspaces {
			for ai := range sum.Workspaces[wi].Agents {
				ag := &sum.Workspaces[wi].Agents[ai]
				if ag.Exited || !isAgyAgent(ag.Agent) || authAgyPane[ag.PaneID] {
					continue
				}
				if ns := normalizeSessionID(ag.Session); ns != "" {
					if ownerPane, owned := authAgySIDOwner[ns]; owned && ownerPane != ag.PaneID {
						ag.Session = ""
					}
				}
			}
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
		// Never serve stale cached "landed" state forever when a due probe fails
		// or omits a cwd: overwrite/expire it conservatively to "unknown".
		for _, dir := range due {
			if err != nil || probed[dir] == nil {
				unk := &GitLandedInfo{State: GitLandedUnknown, CheckedAt: now.Unix()}
				o.mgr.gitLanded.put(o.key.ownerID, o.key.hostID, dir, unk, now)
				out[dir] = cloneGitLanded(unk)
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

func (o *hostObserver) registerObservedHerdrSocks(sess *term.Session, h *store.Host, socket string, snap *herdr.Snapshot, lt *lineageTracker, now time.Time) {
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
	if lt != nil {
		o.mgr.s.herdrSocks.setLineage(sess.ID, lt)
	}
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
		occID := tmuxOccupantID(p)
		procID := tmuxCanonicalProcIdentity(p, pane.ServerPID, pane.PaneID)
		termID := tmuxTerminalID(pane.ServerPID, pane.PaneID, p)

		prev := tr.panes[pane.PaneID]
		// Reset pane state immediately when a new process reuses the same pane
		// (pid:start / agent changed) so stale occupantID/status/codexTurnMark
		// never leak into the new occupant.
		if prev != nil && prev.occupantID != "" && prev.occupantID != occID {
			prev = nil
		}
		hadPrev := prev != nil
		prevStatus := ""
		prevCodexMark := ""
		if prev != nil {
			prevStatus = prev.status
			prevCodexMark = prev.codexTurnMark
		}
		inf := inferTmuxRawStatus(pane, p, located.cands, located.now(), prev, now)
		status := inf.status
		if status == "" {
			status = herdr.StatusIdle
		}
		if prev == nil {
			prev = &tmuxPaneState{
				occupantID: occID,
				serverPID:  pane.ServerPID,
				agent:      p.agent,
				pid:        p.pid,
				start:      p.start,
				sid:        p.sid,
			}
			tr.panes[pane.PaneID] = prev
		} else {
			prev.occupantID = occID
			prev.serverPID = pane.ServerPID
			prev.agent = p.agent
			prev.pid = p.pid
			prev.start = p.start
			prev.sid = p.sid
		}
		if prev.status != status {
			prev.status = status
			prev.since = now.UnixMilli()
		}
		if inf.codexTurnMark != "" {
			prev.codexTurnMark = inf.codexTurnMark
		}
		turnTok := tmuxDeliveryTurnToken(procID, prev.codexTurnMark)
		pubTurnMark := opaqueTurnMark(turnTok)
		if pubTurnMark != "" {
			if sum.inboxRawMarks == nil {
				sum.inboxRawMarks = map[string]string{}
			}
			sum.inboxRawMarks[pane.PaneID] = pubTurnMark
		}
		if hadPrev && status == herdr.StatusIdle && !inf.aborted {
			transitionedDone := (prevStatus == herdr.StatusWorking || prevStatus == herdr.StatusBlocked) ||
				(inf.explicitComplete && inf.codexTurnMark != "" && prevCodexMark != "" && inf.codexTurnMark != prevCodexMark)
			if transitionedDone {
				if sum.inboxRawStatus == nil {
					sum.inboxRawStatus = map[string]string{}
				}
				sum.inboxRawStatus[pane.PaneID] = herdr.StatusDone
			}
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
		hostBare := isTmuxDefaultHostTitle(title, hostShort)
		if hostBare {
			title = ""
		}
		if title == "" && p.sessionName != "" {
			title = p.sessionName
		}
		thread, bare := codexTitleParts(p.agent, title, cwd)
		if isCodexAgent(p.agent) && thread == "" && codexTitleWaits(title) {
			bare = true
		}
		if isAgyAgent(p.agent) {
			agThread, agBare := agyTitleParts(p.agent, title, cwd)
			if agThread != "" && thread == "" {
				thread = agThread
			}
			if agBare {
				bare = true
			}
		}
		if !isCodexAgent(p.agent) && !isAgyAgent(p.agent) {
			cleaned, isBare := convo.CleanTerminalAgentTitle(p.agent, title)
			if isBare {
				bare = true
			} else if cleaned != "" && thread == "" && !strings.EqualFold(cleaned, strings.TrimSpace(title)) {
				thread = cleaned
			}
		}
		if hostBare && thread == "" {
			bare = true
		}
		ag := herdrAgent{
			PaneID:      pane.PaneID,
			Agent:       p.agent,
			Status:      status,
			Title:       title,
			ThreadTitle: truncate(thread, 120),
			BareTitle:   bare,
			Cwd:         cwd,
			Session:     p.sid,
			Since:       since,
			Mark:        turnTok,
			TurnMark:    pubTurnMark,
			WaitKind:    inf.waitKind,
			Interrupted: inf.abortedInterrupted,
			TerminalID:  termID,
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

func (o *hostObserver) clearAllObservedLocked() map[string]*term.Session {
	o.mu.Lock()
	removed := make(map[string]*term.Session, len(o.sessions))
	for id, sess := range o.sessions {
		removed[id] = sess
		sess.Close("observer stopped")
	}
	o.sessions = map[string]*term.Session{}
	o.shells = nil
	o.herdrSnaps = map[string]*herdr.Snapshot{}
	o.herdrSnapAt = map[string]time.Time{}
	o.herdrTimes = map[string]*agentTimes{}
	o.herdrWroteMemo = map[string]map[string]rawAdjWrote{}
	o.herdrLineage = map[string]*lineageTracker{}
	o.tmuxTrackers = map[string]*tmuxSessionTracker{}
	o.lastTimesLocateAt = time.Time{}
	o.logTSMemo = map[string]cachedObsLogTS{}
	o.mu.Unlock()
	return removed
}

func (o *hostObserver) removeAllAndBroadcast() {
	removed := o.clearAllObservedLocked()
	o.mgr.mu.Lock()
	for id, sess := range removed {
		if o.mgr.bySessID[id] == sess {
			delete(o.mgr.bySessID, id)
			delete(o.mgr.sessOwner, id)
		}
	}
	o.mgr.mu.Unlock()
	if o.mgr.s != nil {
		for id := range removed {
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
		s.observer.EnsureUserObservedExplicit(u.ID, 0)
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
		s.observer.EnsureUserObservedExplicit(u.ID, h.ID)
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
	if obs.CurrentPersistence() == persistACP {
		writeACPNoTerminal(w)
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

// rawAdjWrote memoizes the last raw remote log write timestamp and its
// gateway-calibrated value per pane so unchanged logs keep exact 0ms drift
// across polls despite integer-second remote hostNow jitter.
type rawAdjWrote struct {
	raw int64
	adj int64
}

// candLogSessionID extracts the lowercased session UUID from a candidate log
// path (Codex rollout-*.jsonl or Claude/AGY <uuid>.jsonl).
func candLogSessionID(log string) string {
	if sid := convoSessionOf(log); sid != "" {
		return strings.ToLower(sid)
	}
	base := log[strings.LastIndexByte(log, '/')+1:]
	if stem, ok := strings.CutSuffix(base, ".jsonl"); ok && convoUUID.MatchString(stem) {
		return strings.ToLower(stem)
	}
	return ""
}
