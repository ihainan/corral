package gw

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
)

// DefaultUninstallCmd is shown when manual cleanup on the host is needed.
const DefaultUninstallCmd = "~/.local/lib/corral/corrald uninstall"

var (
	// ErrUnavailable is returned when corrald binaries are not loaded on the gateway.
	ErrUnavailable = errors.New("corrald is not available on this gateway")
	// ErrAdminDisabled is returned when the administrator has disabled corrald.
	ErrAdminDisabled = errors.New("corrald is disabled by administrator")
	// ErrManifestRequired is returned when manifest_hash is missing on install/update.
	ErrManifestRequired = errors.New("manifest_hash is required")
	// ErrManifestChanged is returned when the manifest_hash submitted by the user
	// does not match the current corrald manifest.
	ErrManifestChanged = errors.New("corrald manifest changed; review details again")
	// ErrCannotCancel is returned when attempting to cancel an install that is not
	// active or has already reached the start phase.
	ErrCannotCancel = errors.New("operation cannot be cancelled")
	// ErrInvalidState is returned when an action is not valid in the host's state.
	ErrInvalidState = errors.New("action not valid in current corrald state")
	// ErrNotConnected is returned when no SSH connection can be obtained to reach the host.
	ErrNotConnected = errors.New("cannot connect to host")
)

// SSHProvider supplies SSH connections and host/user metadata to Manager.
type SSHProvider interface {
	// AcquireSSH returns an active or freshly dialed SSH client for (ownerID, hostID),
	// along with a release callback, the host key fingerprint, and SSH username.
	AcquireSSH(ctx context.Context, ownerID, hostID int64) (client *ssh.Client, release func(), fingerprint, sshUser string, err error)
	// HostBinding returns the current SSH username and pinned host key fingerprint
	// (empty string if not yet pinned) for (ownerID, hostID).
	HostBinding(ctx context.Context, ownerID, hostID int64) (sshUser, fingerprint string, err error)
	// UserLabel returns the display/username label for a Corral user ID.
	UserLabel(ctx context.Context, userID int64) string
}

// ManagerConfig configures a corrald gateway Manager.
type ManagerConfig struct {
	Store          *store.Store
	Dist           *Dist
	GatewayID      string
	GatewayVersion string
	AdminDisabled  bool
	Log            *slog.Logger
	SSH            SSHProvider

	// Tunables (optional; defaults apply when zero).
	HealthInterval        time.Duration
	RestartBackoffs       []time.Duration
	CrashWindow           time.Duration
	CrashThreshold        int
	ProtoMin              int
	ProtoMax              int
	BusyRetryInterval     time.Duration
	BusyMaxRetries        int
	CapFailureThreshold   int
	HandoffTimeout        time.Duration
	WatchUnsubscribeDelay time.Duration
	WatchRPCTimeout       time.Duration

	// Callbacks (optional; can also be set via SetWatchCallbacks / SetAgentStatusCallbacks).
	OnAgentChanged        func(hostIDs []int64, ev proto.AgentChangedEventData)
	OnCoverageChanged     func(hostIDs []int64)
	OnAgentStatus         func(refs []HostUserRef, ev proto.AgentStatusEventData)
	OnHostDisconnected    func(refs []HostUserRef)
	OnPermissionRequest   func(refs []HostUserRef, req proto.PermissionRequestInfo)
	OnPermissionResolved  func(refs []HostUserRef, ev proto.PermissionResolvedEventData)
	OnPermissionSyncBegin func() uint64
	OnPermissionSync      func(refs []HostUserRef, reqs []proto.PermissionRequestInfo, syncSeq uint64)
	HasNotifyDemand       func(userID, hostID int64) bool
	PerfCompare           func(ctx context.Context, hostID, consentAt int64) []PerfCompareItem

	// Test hooks (nil in production).
	ProbeOverride            func(ctx context.Context, c *ssh.Client) (*HostProbe, error)
	ManifestOverride         func(ctx context.Context, c *ssh.Client, binPath string) (proto.Manifest, error)
	InstanceTokenOverride    func(ctx context.Context, c *ssh.Client, tokenPath string) (string, error)
	HostRuntimeIDOverride    func(ctx context.Context, c *ssh.Client) (bootID, hostname string, err error)
	VerifySHA256Hook         func(actual string) string
	OnEvent                  func(fingerprint, sshUser string, ev proto.Event)
	OnResync                 func(fingerprint, sshUser string)
	BeforeInstallStart       func(hostID int64, opID string)
	AfterCancelRequested     func(hostID int64, opID string)
	BeforeUpdateStage        func(hostID int64, opID string)
	BeforeRebindMark         func(hostID int64, source string)
	AfterScopeClaim          func(hostID int64, opID string)
	AfterAttachHello         func(hostID int64)
	AfterAttachConnsInsert   func(hostID int64)
	BeforeAdminDisableCheck  func(hostID int64)
	BeforePendingCleanupSSH  func(hostID int64)
	BeforeCleanupUserDBReset func(hostID int64)
	AfterInstallServe        func(hostID int64, opID string)
	AfterInstallOpCreate     func(hostID int64)
	AfterRetryOpCreate       func(hostID int64)
	AfterLiveAttachHello     func(hostID int64)
	AfterConnectOpCheck      func(hostID int64)
	AfterRollbackReconnect   func(fp, sshUser string)
	BeforeRecoveryDefer      func(fp, sshUser string)
	AfterDisconnectReturn    func(fp, sshUser string, c *Client)
	BeforeManifestReview     func(fp, sshUser string, hello *proto.HelloResult)
	AfterManifestReview      func(fp, sshUser string, hello *proto.HelloResult)
	OnLaneWait               func(fp, sshUser string)
}

// API view types matching web/src/corraldLogic.ts.

type RunningInfo struct {
	PID     int   `json:"pid"`
	UptimeS int64 `json:"uptime_s"`
	RSSKB   int64 `json:"rss_kb"`
}

type UsersInfo struct {
	Count  int      `json:"count"`
	Others []string `json:"others"`
}

type ConsentInfo struct {
	By string `json:"by"`
	At int64  `json:"at"`
}

type ScopeChangeInfo struct {
	TargetVersion    string   `json:"target_version,omitempty"`
	Added            []string `json:"added"`
	Summary          string   `json:"summary,omitempty"`
	ManifestHash     string   `json:"manifest_hash,omitempty"`
	BaseManifestHash string   `json:"base_manifest_hash,omitempty"`
}

type AutoAddedScopeEntry struct {
	Version string   `json:"version,omitempty"`
	Added   []string `json:"added"`
	At      int64    `json:"at"`
}

type PendingScopeChange struct {
	HostID           int64    `json:"host_id"`
	HostName         string   `json:"host_name"`
	TargetVersion    string   `json:"target_version"`
	Added            []string `json:"added"`
	Summary          string   `json:"summary,omitempty"`
	ManifestHash     string   `json:"manifest_hash,omitempty"`
	BaseManifestHash string   `json:"base_manifest_hash,omitempty"`
	CanConsent       bool     `json:"can_consent"`
}

type OpView struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	State       string     `json:"state"`
	Step        string     `json:"step"`
	Steps       []string   `json:"steps,omitempty"`
	Cancellable bool       `json:"cancellable"`
	ErrorCode   string     `json:"error_code,omitempty"`
	Detail      string     `json:"detail,omitempty"`
	Result      string     `json:"result,omitempty"`
	Left        []LeftItem `json:"left,omitempty"`
	PID         int        `json:"pid,omitempty"`
	HostInfo    string     `json:"host_info,omitempty"`
}

// opDetailPayload is stored in corrald_ops.detail as JSON for structured fields.
type opDetailPayload struct {
	Message  string     `json:"message,omitempty"`
	Result   string     `json:"result,omitempty"`
	Left     []LeftItem `json:"left,omitempty"`
	PID      int        `json:"pid,omitempty"`
	HostInfo string     `json:"host_info,omitempty"`
}

type StatusResponse struct {
	State                 string                `json:"state"`
	Version               string                `json:"version,omitempty"`
	Release               int64                 `json:"release,omitempty"`
	GatewayVersion        string                `json:"gateway_version,omitempty"`
	ManifestHash          string                `json:"manifest_hash,omitempty"`
	EstimatedSizeMB       int                   `json:"estimated_size_mb,omitempty"`
	AgentsCount           *int                  `json:"agents_count,omitempty"`
	LastOKAt              int64                 `json:"last_ok_at,omitempty"`
	Running               *RunningInfo          `json:"running"`
	Users                 *UsersInfo            `json:"users"`
	Consent               *ConsentInfo          `json:"consent"`
	Op                    *OpView               `json:"op"`
	Caps                  map[string]string     `json:"caps"`
	ScopeChange           *ScopeChangeInfo      `json:"scope_change"`
	Error                 *OpFailure            `json:"error"`
	AdminDisabled         bool                  `json:"admin_disabled"`
	Files                 []string              `json:"files"`
	CanReplaceWithGateway bool                  `json:"can_replace_with_gateway,omitempty"`
	MachineID             string                `json:"machine_id,omitempty"`
	PerfComparison        []PerfCompareItem     `json:"perf_comparison,omitempty"`
	AutoAddedScopes       []AutoAddedScopeEntry `json:"auto_added_scopes,omitempty"`
}

// DeleteCorraldOutcome is returned inside DELETE /api/hosts/{id}.
type DeleteCorraldOutcome struct {
	State        string     `json:"state"`
	Left         []LeftItem `json:"left,omitempty"`
	PID          int        `json:"pid,omitempty"`
	Error        string     `json:"error,omitempty"`
	UninstallCmd string     `json:"uninstall_cmd,omitempty"`
}

type accountKey struct {
	Fingerprint string
	Username    string
}

func (k accountKey) valid() bool {
	return k.Fingerprint != "" && k.Username != ""
}

// connKey identifies a corrald gateway connection in Manager.conns.
// Connections are shared across host records ONLY when both the user's own SSH
// connection (reading <stateDir>/instance-token) and the daemon's HelloResult
// report the exact same non-empty runtime instance token (SharedID > 0 and
// IsolatedHostID == 0). Whenever either side's token is missing/unreadable
// (including legacy daemons without instance_token) or they disagree, the
// connection is isolated per host record via IsolatedHostID.
type connKey struct {
	Fingerprint    string
	Username       string
	SharedID       uint64
	IsolatedHostID int64
}

func (k connKey) shareable() bool {
	return k.Fingerprint != "" && k.Username != "" && k.SharedID > 0 && k.IsolatedHostID == 0
}

func (k connKey) account() accountKey {
	return accountKey{Fingerprint: k.Fingerprint, Username: k.Username}
}

func isolatedConnKey(fp, sshUser string, hostID int64) connKey {
	return connKey{
		Fingerprint:    fp,
		Username:       sshUser,
		IsolatedHostID: hostID,
	}
}

type hostRef struct {
	HostID     int64
	OwnerID    int64
	CorralUser string
}

type runningOp struct {
	opID           string
	hostID         int64
	acct           accountKey
	pendingAcct    accountKey
	startRemoveSeq uint64
	kind           string
	step           string
	cancel         context.CancelFunc
	cancelled      bool
	done           chan struct{}
}

// sshOwnership transfers ownership of an AcquireSSH release callback so an
// operation's deferred cleanup will not close a freshly dialed SSH connection
// that was adopted by a live sharedConn.
type sshOwnership struct {
	mu      sync.Mutex
	release func()
}

func newSSHOwnership(rel func()) *sshOwnership {
	if rel == nil {
		return nil
	}
	return &sshOwnership{release: rel}
}

func (o *sshOwnership) take() func() {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	r := o.release
	o.release = nil
	return r
}

func (o *sshOwnership) releaseIfOwned() {
	if r := o.take(); r != nil {
		r()
	}
}

type sharedConn struct {
	key connKey
	// eventMu serializes daemon event delivery, connection-loss notification resets,
	// and post-(re)connect pane snapshots on this shared connection so only one
	// client's events are delivered at a time (lock order: eventMu -> mu).
	eventMu sync.Mutex

	mu               sync.Mutex
	client           *Client
	pendingClient    *Client
	pendingHello     *proto.HelloResult
	sshClient        *ssh.Client
	sshRelease       func()
	socketPath       string
	machineID        string
	arch             string
	instanceToken    string
	runtimeTokenPath string
	bootID           string
	hostname         string
	homeDir          string
	uid              int64
	libDir           string
	stateDir         string
	hello            *proto.HelloResult
	health           *proto.HealthResult
	epoch            string
	lastSeq          uint64
	hostRefs         map[int64]*hostRef

	// Cached failed releases observed from host failed.json or local failures.
	failedReleases []int64

	// Unacknowledged mutating RPC op_id -> epoch sent in (T1 epoch-scoped dedup).
	unackedWrites map[string]string

	// Hot-update tracking & 30-min crash-loop rollback state (also persisted in DB).
	updatedAt        time.Time
	updateTargetVer  string
	updateTargetRel  int64
	updateCrashCount int
	prevVersion      string
	prevRelease      int64
	prevRelTarget    string

	// Per-capability consecutive failure tracking & local degradation (spec §9).
	capFailures map[string]int
	capDegraded map[string]bool

	// agent.watch subscription state for this shared connection.
	// Mutated ONLY through Manager.mutateWatchState.
	watchRemoteActive   bool
	watchHealthy        bool
	watchClient         *Client
	watchLogsSig        string
	watchCoveredHosts   map[int64]struct{}
	watchUnsubCancel    chan struct{}
	watchUnsubDue       bool
	watchReconciling    bool
	watchReconcileAgain bool

	// Codex app-server watched threads merged across all host records sharing
	// this corrald connection (versioned per connection).
	codexMu         sync.Mutex
	codexByHost     map[int64][]proto.CodexWatchThread
	codexSeq        uint64
	codexLastAckSeq uint64
	codexLastClient *Client
	codexLastSent   []proto.CodexWatchThread

	// Lifecycle coordination.
	intentionalClose bool
	reconnecting     bool
	updating         bool
	recovering       bool
	permSyncRunning  bool
	permSyncPending  bool
	permSyncClient   *Client
	permSyncHello    *proto.HelloResult
	stopCh           chan struct{}
	stopOnce         sync.Once
}

func newSharedConn(key connKey) *sharedConn {
	return &sharedConn{
		key:               key,
		uid:               -1,
		hostRefs:          make(map[int64]*hostRef),
		unackedWrites:     make(map[string]string),
		capFailures:       make(map[string]int),
		capDegraded:       make(map[string]bool),
		watchCoveredHosts: make(map[int64]struct{}),
		codexByHost:       make(map[int64][]proto.CodexWatchThread),
		stopCh:            make(chan struct{}),
	}
}

func (sc *sharedConn) stop() {
	sc.stopOnce.Do(func() { close(sc.stopCh) })
}

func (sc *sharedConn) addFailedReleasesLocked(rels []int64) {
	for _, r := range rels {
		if r > 0 && !slices.Contains(sc.failedReleases, r) {
			sc.failedReleases = append(sc.failedReleases, r)
		}
	}
}

// Manager coordinates all corrald connections, operations, auto-updates, health
// monitoring, and fallbacks on the gateway.
type Manager struct {
	cfg                    ManagerConfig
	store                  *store.Store
	log                    *slog.Logger
	ssh                    SSHProvider
	gatewayID              string
	gatewayVersion         string
	adminDisabled          atomic.Bool
	policyMu               sync.RWMutex
	policyGen              atomic.Uint64
	pendingFlagMu          sync.Mutex
	pendingFlagGen         uint64
	hasPendingCleanup      atomic.Bool
	pendingRetryMu         sync.Mutex
	pendingRetryAt         map[int64]time.Time
	pendingRetryActive     map[int64]bool
	pendingRetryAcctAt     map[accountKey]time.Time
	pendingRetryAcctActive map[accountKey]bool
	peerAttachMu           sync.Mutex
	peerAttachAt           map[int64]time.Time
	peerAttachActive       map[int64]bool
	hostConnectInFlight    map[int64]int
	bgCtx                  context.Context
	bgCancel               context.CancelFunc
	healthInterval         time.Duration
	restartBackoffs        []time.Duration
	crashWindow            time.Duration
	crashThreshold         int
	protoMin               int
	protoMax               int
	busyRetry              BusyRetryPolicy
	capFailureThreshold    int
	handoffTimeout         time.Duration
	watchUnsubDelay        time.Duration
	watchRPCTimeout        time.Duration

	distMu sync.RWMutex
	dist   *Dist

	watchCbMu             sync.RWMutex
	onAgentChanged        func(hostIDs []int64, ev proto.AgentChangedEventData)
	onCoverageChanged     func(hostIDs []int64)
	onAgentStatus         func(refs []HostUserRef, ev proto.AgentStatusEventData)
	onHostDisconnected    func(refs []HostUserRef)
	onPermissionRequest   func(refs []HostUserRef, req proto.PermissionRequestInfo)
	onPermissionResolved  func(refs []HostUserRef, ev proto.PermissionResolvedEventData)
	onPermissionSyncBegin func() uint64
	onPermissionSync      func(refs []HostUserRef, reqs []proto.PermissionRequestInfo, syncSeq uint64)
	hasNotifyDemand       func(userID, hostID int64) bool
	onScopeAutoExtended   func(userID, hostID int64, hostName, fromVer, toVer, manifestHash string, added []string)
	onScopeConsentNeeded  func(userID, hostID int64, hostName, targetVer, manifestHash string, added []string)

	mu               sync.Mutex
	nextSharedID     uint64
	conns            map[connKey]*sharedConn
	hostConn         map[int64]connKey
	pendingColdStart map[int64]*coldStartPending
	watchers         map[any]*watchRegistration
	hostExtraLogs    map[int64]map[string]struct{}
	opsByHost        map[int64]*runningOp
	opsByAcct        map[accountKey]*runningOp
	acctRemoveSeq    uint64
	acctRemovedSeq   map[accountKey]uint64
	closed           bool
	wg               sync.WaitGroup
}

// NewManager creates a corrald gateway Manager.
func NewManager(cfg ManagerConfig) *Manager {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.HealthInterval <= 0 {
		cfg.HealthInterval = 30 * time.Second
	}
	if len(cfg.RestartBackoffs) == 0 {
		cfg.RestartBackoffs = []time.Duration{2 * time.Second, 6 * time.Second, 18 * time.Second}
	}
	if cfg.CrashWindow <= 0 {
		cfg.CrashWindow = 30 * time.Minute
	}
	if cfg.CrashThreshold <= 0 {
		cfg.CrashThreshold = 2
	}
	if cfg.ProtoMin <= 0 {
		cfg.ProtoMin = proto.ProtoMin
	}
	if cfg.ProtoMax <= 0 {
		cfg.ProtoMax = proto.ProtoMax
	}
	if cfg.GatewayVersion == "" {
		cfg.GatewayVersion = "dev"
	}
	busyPolicy := DefaultBusyRetryPolicy
	if cfg.BusyRetryInterval > 0 {
		busyPolicy.Interval = cfg.BusyRetryInterval
	}
	if cfg.BusyMaxRetries > 0 {
		busyPolicy.MaxRetries = cfg.BusyMaxRetries
	}
	capThreshold := cfg.CapFailureThreshold
	if capThreshold <= 0 {
		capThreshold = 3
	}
	handoffTO := cfg.HandoffTimeout
	if handoffTO <= 0 {
		handoffTO = DefaultHandoffTimeout
	}
	watchUnsubDelay := cfg.WatchUnsubscribeDelay
	if watchUnsubDelay <= 0 {
		watchUnsubDelay = DefaultWatchUnsubscribeDelay
	}
	watchRPCTO := cfg.WatchRPCTimeout
	if watchRPCTO <= 0 {
		watchRPCTO = defaultWatchRPCTimeout
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	mgr := &Manager{
		cfg:                    cfg,
		store:                  cfg.Store,
		dist:                   cfg.Dist,
		log:                    cfg.Log,
		ssh:                    cfg.SSH,
		gatewayID:              cfg.GatewayID,
		gatewayVersion:         cfg.GatewayVersion,
		bgCtx:                  bgCtx,
		bgCancel:               bgCancel,
		pendingRetryAt:         make(map[int64]time.Time),
		pendingRetryActive:     make(map[int64]bool),
		pendingRetryAcctAt:     make(map[accountKey]time.Time),
		pendingRetryAcctActive: make(map[accountKey]bool),
		peerAttachAt:           make(map[int64]time.Time),
		peerAttachActive:       make(map[int64]bool),
		hostConnectInFlight:    make(map[int64]int),
		healthInterval:         cfg.HealthInterval,
		restartBackoffs:        cfg.RestartBackoffs,
		crashWindow:            cfg.CrashWindow,
		crashThreshold:         cfg.CrashThreshold,
		protoMin:               cfg.ProtoMin,
		protoMax:               cfg.ProtoMax,
		busyRetry:              busyPolicy,
		capFailureThreshold:    capThreshold,
		handoffTimeout:         handoffTO,
		watchUnsubDelay:        watchUnsubDelay,
		watchRPCTimeout:        watchRPCTO,
		onAgentChanged:         cfg.OnAgentChanged,
		onCoverageChanged:      cfg.OnCoverageChanged,
		onAgentStatus:          cfg.OnAgentStatus,
		onHostDisconnected:     cfg.OnHostDisconnected,
		onPermissionRequest:    cfg.OnPermissionRequest,
		onPermissionResolved:   cfg.OnPermissionResolved,
		onPermissionSyncBegin:  cfg.OnPermissionSyncBegin,
		onPermissionSync:       cfg.OnPermissionSync,
		hasNotifyDemand:        cfg.HasNotifyDemand,
		conns:                  make(map[connKey]*sharedConn),
		hostConn:               make(map[int64]connKey),
		pendingColdStart:       make(map[int64]*coldStartPending),
		watchers:               make(map[any]*watchRegistration),
		hostExtraLogs:          make(map[int64]map[string]struct{}),
		opsByHost:              make(map[int64]*runningOp),
		opsByAcct:              make(map[accountKey]*runningOp),
		acctRemovedSeq:         make(map[accountKey]uint64),
	}
	mgr.adminDisabled.Store(cfg.AdminDisabled)
	// Startup sweep (Fix15): this gateway owns this SQLite DB exclusively, so
	// every pending/running corrald_ops row at startup was left by a dead
	// process. Finish them all in one atomic transaction before any host
	// connects, marking interrupted removes remove_pending across all peer rows.
	if cfg.Store != nil {
		_, _ = cfg.Store.RecoverCrashedCorraldOps(context.Background())
		if has, err := cfg.Store.HasCorraldHostsInStates(context.Background(), StateRemovePending, StateRemoving); err == nil && has {
			mgr.hasPendingCleanup.Store(true)
		}
	}
	return mgr
}

// DefaultHandoffTimeout bounds daemon.handoff RPCs above the daemon's 60s
// lifecycle lock wait so real lock contention returns `busy` cleanly (C-7).
var DefaultHandoffTimeout = 75 * time.Second

// Available reports whether corrald binaries are loaded on this gateway.
func (m *Manager) Available() bool {
	return m.Dist() != nil
}

// Dist returns the currently loaded distribution (may be nil).
func (m *Manager) Dist() *Dist {
	m.distMu.RLock()
	defer m.distMu.RUnlock()
	return m.dist
}

// SetDist replaces the loaded distribution (used in tests for upgrade/scope-change scenarios).
func (m *Manager) SetDist(d *Dist) {
	m.distMu.Lock()
	m.dist = d
	m.distMu.Unlock()
}

// SetProtoRange overrides the supported protocol range (used in tests for incompatible version checks).
func (m *Manager) SetProtoRange(minP, maxP int) {
	m.mu.Lock()
	m.protoMin, m.protoMax = minP, maxP
	m.mu.Unlock()
}

// Close shuts down all active corrald connections and waits for background work.
func (m *Manager) Close() {
	m.policyMu.Lock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return
	}
	m.closed = true
	if m.bgCancel != nil {
		m.bgCancel()
	}
	for _, op := range m.opsByHost {
		if op.cancel != nil {
			op.cancel()
		}
	}
	for _, op := range m.opsByAcct {
		if op.cancel != nil {
			op.cancel()
		}
	}
	conns := make([]*sharedConn, 0, len(m.conns))
	for _, sc := range m.conns {
		conns = append(conns, sc)
	}
	m.conns = make(map[connKey]*sharedConn)
	m.hostConn = make(map[int64]connKey)
	m.mu.Unlock()
	m.policyMu.Unlock()

	for _, sc := range conns {
		m.closeSharedConn(sc, false)
	}
	m.wg.Wait()
}

// ClientForCap is the unified fallback entrypoint (spec §9) used by stage 1
// features (T3) to decide whether a host capability should use corrald or fall
// back to the existing SSH path. Enforces both per-capability health degradation
// and consented manifest scope boundaries.
func (m *Manager) ClientForCap(userID, hostID int64, capName string) (*Client, bool) {
	client, _, ok := m.clientAndConnForCap(userID, hostID, capName)
	return client, ok
}

func (m *Manager) clientAndConnForCap(userID, hostID int64, capName string) (*Client, *sharedConn, bool) {
	if m == nil || m.AdminDisabled() || !m.Available() {
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch, err := m.store.CorraldHostByID(ctx, hostID)
	if err != nil {
		return nil, nil, false
	}
	if EffectiveUserState(toSnapshot(ch), userID) != StateRunning {
		return nil, nil, false
	}
	m.mu.Lock()
	key, ok := m.hostConn[hostID]
	var sc *sharedConn
	if ok {
		sc = m.conns[key]
	}
	m.mu.Unlock()
	if sc == nil {
		return nil, nil, false
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.client == nil || sc.client.Closed() {
		return nil, nil, false
	}
	// Enforce consented manifest scope against actual running daemon manifest (Item 6).
	if sc.hello != nil {
		consented, hasConsented := parseManifestJSON(ch.ManifestJSON)
		isCodexCap := capName == proto.MethodCodexWatchThreads || capName == proto.ReadCodexAppServer
		isOpenCodeCap := capName == proto.ReadOpenCodeService || capName == proto.EgressOpenCodeLocal
		if hasConsented {
			if !CapAllowedByScope(consented, sc.hello.Manifest, capName) {
				return nil, nil, false
			}
			if isCodexCap && !manifestHasCodexAppServer(consented) {
				return nil, nil, false
			}
			if isOpenCodeCap && !manifestHasOpenCodeService(consented) {
				return nil, nil, false
			}
		} else if isCodexCap || isOpenCodeCap {
			// Missing or unparseable consented manifest must never silently
			// authorize Codex app-server or OpenCode local service capabilities.
			return nil, nil, false
		}
	}
	if capName != "" {
		if sc.capDegraded[capName] || (capName == proto.MethodCodexWatchThreads && sc.capDegraded[proto.ActionAnswerCard]) {
			return nil, nil, false
		}
		if sc.health != nil && sc.health.Caps != nil {
			if st, exists := sc.health.Caps[capName]; exists && st != "ok" {
				return nil, nil, false
			}
			if capName == proto.MethodCodexWatchThreads {
				if st, exists := sc.health.Caps[proto.ActionAnswerCard]; exists && st != "ok" {
					return nil, nil, false
				}
			}
		}
	}
	return sc.client, sc, true
}

// ReportCapSuccess resets the consecutive failure counter for capName on hostID
// ONLY if client still matches the current live connection generation (C-8).
func (m *Manager) ReportCapSuccess(hostID int64, client *Client, capName string) {
	if m == nil || capName == "" {
		return
	}
	sc := m.sharedConnForHost(hostID, "", "")
	if sc == nil {
		return
	}
	sc.mu.Lock()
	if client != nil && sc.client != client {
		sc.mu.Unlock()
		return
	}
	delete(sc.capFailures, capName)
	sc.mu.Unlock()
}

// ReportCapFailure records a runtime failure of capName on hostID ONLY if
// client still matches the current live connection generation (C-8).
// Consecutive failures reaching CapFailureThreshold (default 3), or an explicit
// method_not_found/not_supported response, mark only capName as degraded so
// subsequent calls fall back to the SSH path while other capabilities remain
// active. Caller-initiated context cancellations are ignored.
func (m *Manager) ReportCapFailure(hostID int64, client *Client, capName string, err error) {
	if m == nil || capName == "" || err == nil {
		return
	}
	if errors.Is(err, context.Canceled) {
		return
	}
	sc := m.sharedConnForHost(hostID, "", "")
	if sc == nil {
		return
	}
	immediate := false
	var rpcErr *proto.RPCError
	if errors.As(err, &rpcErr) && (rpcErr.Code == proto.ErrMethodNotFound || rpcErr.Code == proto.ErrNotSupported) {
		immediate = true
	}
	m.mutateWatchState(sc, nil, func() {
		if client != nil && sc.client != client {
			return
		}
		if immediate {
			sc.capDegraded[capName] = true
		} else {
			sc.capFailures[capName]++
			if sc.capFailures[capName] >= m.capFailureThreshold {
				sc.capDegraded[capName] = true
			}
		}
	})
}

// CallMutating executes a mutating RPC (e.g. pane.send / pane.answer) with T1's
// protocol conventions:
//   - Generates op_id via proto.NewOpID if opID is empty.
//   - Refuses to resend an unacknowledged op_id across a changed daemon epoch
//     (returning ErrUnknownResult -> HTTP 409 corrald_unknown_result).
//   - Treats op_expired, op_unknown, and mid-flight disconnects as ErrUnknownResult.
func (m *Manager) CallMutating(
	ctx context.Context,
	userID, hostID int64,
	capName, method, opID string,
	buildParams func(opID string) any,
	dst any,
) (string, error) {
	if opID == "" {
		opID = NewWriteOpID()
	}
	client, sc, ok := m.clientAndConnForCap(userID, hostID, capName)
	if !ok {
		return opID, ErrNotConnected
	}

	sc.mu.Lock()
	curEpoch := sc.epoch
	if curEpoch == "" && sc.hello != nil {
		curEpoch = sc.hello.Epoch
	}
	if prevEpoch, seen := sc.unackedWrites[opID]; seen && prevEpoch != "" && prevEpoch != curEpoch {
		sc.mu.Unlock()
		return opID, fmt.Errorf("%w: daemon epoch changed (%s -> %s)", ErrUnknownResult, prevEpoch, curEpoch)
	}
	if len(sc.unackedWrites) >= 512 {
		// Evict entries when table grows large to bound memory.
		for k := range sc.unackedWrites {
			delete(sc.unackedWrites, k)
			if len(sc.unackedWrites) < 256 {
				break
			}
		}
	}
	sc.unackedWrites[opID] = curEpoch
	sc.mu.Unlock()

	var params any
	if buildParams != nil {
		params = buildParams(opID)
	}
	err := client.CallMutating(ctx, method, params, dst)
	if err == nil || !errors.Is(err, ErrUnknownResult) {
		sc.mu.Lock()
		delete(sc.unackedWrites, opID)
		sc.mu.Unlock()
	}
	return opID, err
}

// Readme returns the bilingual documentation text (identical source to README.txt)
// along with the current manifest hash.
func (m *Manager) Readme() (content, manifestHash string, err error) {
	dist := m.Dist()
	if dist == nil {
		return "", "", ErrUnavailable
	}
	text := proto.RenderReadme(proto.ReadmeData{
		Version:         dist.Version,
		Release:         dist.Release,
		Gateway:         m.gatewayID,
		EstimatedSizeMB: dist.EstimatedSizeMB(),
	})
	return text, dist.ManifestHash, nil
}

// ReadmeLocalized returns clean single-language Markdown documentation for the
// web UI detail dialog, using the same binary size estimate as the consent prompt.
func (m *Manager) ReadmeLocalized(lang string) (content, manifestHash string, err error) {
	dist := m.Dist()
	if dist == nil {
		return "", "", ErrUnavailable
	}
	text := proto.RenderReadmeMarkdown(proto.ReadmeData{
		Version:         dist.Version,
		Release:         dist.Release,
		Gateway:         m.gatewayID,
		EstimatedSizeMB: dist.EstimatedSizeMB(),
	}, lang)
	return text, dist.ManifestHash, nil
}

// Status returns the full REST status snapshot for GET /api/hosts/{id}/corrald.
func (m *Manager) Status(ctx context.Context, userID, hostID int64) (*StatusResponse, error) {
	dist := m.Dist()
	if dist == nil {
		return nil, ErrUnavailable
	}
	res := &StatusResponse{
		State:           StateOff,
		GatewayVersion:  dist.Version,
		ManifestHash:    dist.ManifestHash,
		EstimatedSizeMB: dist.EstimatedSizeMB(),
		AdminDisabled:   m.AdminDisabled(),
		Files:           []string{},
	}

	sshUser, fp, _ := m.ssh.HostBinding(ctx, userID, hostID)
	sshVerified := m.store.IsSSHVerified(ctx, hostID, fp, sshUser)
	ch, err := m.store.CorraldHost(ctx, userID, hostID)
	if errors.Is(err, store.ErrNotFound) {
		// Never adopt a peer's corrald_hosts row without verifying the remote
		// host over this user's own SSH connection and attaching hostID to a
		// live connection first. If this host record has completed SSH
		// authentication and an adoptable peer exists for (fp, sshUser), kick
		// off verified background attachment and keep reporting StateOff until
		// attachment succeeds.
		if sshVerified && fp != "" && sshUser != "" && !m.AdminDisabled() &&
			!m.hasRunningOp(hostID, accountKey{Fingerprint: fp, Username: sshUser}) &&
			m.hasAdoptablePeer(ctx, hostID, fp, sshUser) {
			m.triggerPeerAttachAsync(userID, hostID, fp, sshUser)
		}
		// Still attach latest op if a previous install failed/cancelled cleanly.
		if op, oerr := m.store.LatestCorraldOp(ctx, hostID); oerr == nil {
			res.Op = m.toOpView(op)
			if op.Kind == OpInstall && op.State == OpFailed && op.ErrorCode != "" {
				res.Error = &OpFailure{Code: op.ErrorCode, Detail: extractDetailMessage(op.Detail)}
			}
		}
		return res, nil
	}
	if err != nil {
		return nil, err
	}

	// Enforce authorization binding (fingerprint, username, gateway) via atomic
	// CAS SQL comparing the row's current binding against the read snapshot so
	// neither a concurrent reinstall nor a stale observed identity can clobber
	// a newer binding.
	if ch.State != StateOff && ch.State != StateRemoving && ch.State != StateRemovePending && ch.State != StateInstalling && ch.State != StateRebind {
		if !CheckBinding(toSnapshot(ch), fp, sshUser, m.gatewayID) {
			if m.markRebindIfMismatch(ctx, hostID, ch.BoundFingerprint, ch.BoundUsername, ch.BoundGateway, fp, sshUser, false, "status") {
				ch.State = StateRebind
			} else if fresh, ferr := m.store.CorraldHost(ctx, userID, hostID); ferr == nil {
				ch = fresh
			}
		}
	}

	if ch.State == StateRemovePending || ch.State == StateRemoving {
		if fp != "" && sshUser != "" && !m.pendingRemoveMatchesBinding(ch, fp, sshUser) {
			if m.dropPendingRemoveOnBindingChange(ctx, hostID, ch) {
				if fresh, ferr := m.store.CorraldHostByID(ctx, hostID); ferr == nil {
					ch = fresh
				}
			}
		} else {
			m.markPendingCleanup()
			m.MaybeRetryPendingCleanup(userID, hostID, "", nil)
		}
	}
	res.State = EffectiveUserState(toSnapshot(ch), userID)
	res.Version = ch.Version
	res.Release = ch.Release
	res.LastOKAt = ch.LastOKAt
	res.MachineID = ch.MachineID

	// Latest operation.
	if op, oerr := m.store.LatestCorraldOp(ctx, hostID); oerr == nil {
		res.Op = m.toOpView(op)
	}
	if ch.LastError != "" {
		res.Error = decodeLastError(ch.LastError)
	}
	if res.State == StateIncompatible {
		res.CanReplaceWithGateway = true
	}

	// Shared metadata (files, consent_by, users, live running metrics) is ONLY
	// shown once this host record has completed a real SSH authentication for
	// its current (fingerprint, username) pair (C-3: consent_by never bypasses).
	canSeeShared := sshVerified
	if !canSeeShared && res.State != StateOff && res.State != StateInstalling && res.State != StateRebind && res.State != StateRemoving && res.State != StateRemovePending {
		res.State = StateOff
		res.Version = ""
		res.Release = 0
		res.LastOKAt = 0
		res.MachineID = ""
		return res, nil
	}

	if canSeeShared && res.State != StateOff {
		if len(ch.Files) > 0 {
			res.Files = append([]string(nil), ch.Files...)
		}
		if ch.ConsentBy != nil && *ch.ConsentBy > 0 {
			res.Consent = &ConsentInfo{
				By: m.ssh.UserLabel(ctx, *ch.ConsentBy),
				At: ch.ConsentAt,
			}
		}
	}

	// Live connection details (running metrics, caps, users).
	var liveHello *proto.HelloResult
	var scFailed []int64
	var scArch string
	var liveConn bool
	if canSeeShared && res.State != StateOff && res.State != StateRebind {
		sc := m.sharedConnForHost(hostID, fp, sshUser)
		if sc != nil {
			sc.mu.Lock()
			if sc.client != nil && !sc.client.Closed() {
				liveConn = true
				if sc.health != nil {
					res.Running = &RunningInfo{
						PID:     sc.health.PID,
						UptimeS: sc.health.UptimeS,
						RSSKB:   sc.health.RSSKB,
					}
					if len(sc.health.Caps) > 0 || len(sc.capDegraded) > 0 {
						res.Caps = make(map[string]string, len(sc.health.Caps)+len(sc.capDegraded))
						for k, v := range sc.health.Caps {
							res.Caps[k] = v
						}
						for k, deg := range sc.capDegraded {
							if deg {
								res.Caps[k] = "degraded"
							}
						}
					}
				} else if sc.hello != nil {
					res.Running = &RunningInfo{PID: sc.hello.PID}
				}
				if sc.hello != nil {
					cp := *sc.hello
					liveHello = &cp
				}
			}
			scFailed = slices.Clone(sc.failedReleases)
			scArch = sc.arch
			var remoteClients []proto.ClientInfo
			if sc.hello != nil {
				remoteClients = slices.Clone(sc.hello.Clients)
			}
			sc.mu.Unlock()
			res.Users = m.computeUsers(ctx, userID, fp, sshUser, remoteClients)
		} else if fp != "" && sshUser != "" {
			res.Users = m.computeUsers(ctx, userID, fp, sshUser, nil)
		}
	}
	// Never report StateRunning when this host record is not attached to any
	// live connection (e.g. after a gateway restart before reconnect or while
	// verification/attachment is still in flight).
	if res.State == StateRunning && !liveConn {
		res.State = StateStopped
	}

	// Compute high-risk scope consent strictly per host so delta and manifest_hash
	// always come from the exact same (consented, target) pair.
	if res.State != StateOff && res.State != StateIncompatible && res.State != StateRemoving && res.State != StateRemovePending && res.State != StateRebind && res.State != StatePaused {
		if pending := m.computeHostScopeConsentForArch(ch, liveHello, dist, scFailed, scArch); pending != nil {
			res.ScopeChange = &ScopeChangeInfo{
				TargetVersion:    pending.TargetVersion,
				Added:            slices.Clone(pending.Added),
				ManifestHash:     pending.ManifestHash,
				BaseManifestHash: pending.BaseManifestHash,
			}
			if pending.ManifestHash != "" {
				res.ManifestHash = pending.ManifestHash
			}
		}
	}

	if canSeeShared && res.State != StateOff && m.store != nil {
		if items, aerr := m.store.ListCorraldAutoAddedScopes(ctx, hostID); aerr == nil && len(items) > 0 {
			res.AutoAddedScopes = make([]AutoAddedScopeEntry, 0, len(items))
			for _, it := range items {
				res.AutoAddedScopes = append(res.AutoAddedScopes, AutoAddedScopeEntry{
					Version: it.ToVersion,
					Added:   it.Added,
					At:      it.CreatedAt,
				})
			}
		}
	}

	if canSeeShared && !m.AdminDisabled() && (res.State == StateRunning || res.State == StateStopped) && ch.ConsentAt > 0 {
		if cmp := m.computeStatusPerfComparison(ctx, hostID, ch.ConsentAt); len(cmp) > 0 {
			res.PerfComparison = cmp
		}
	}

	return res, nil
}

// StartInstall authorizes and starts installing corrald on hostID.
func (m *Manager) StartInstall(ctx context.Context, userID, hostID int64, corralUser, manifestHash string, rebind bool) (*OpView, error) {
	dist := m.Dist()
	if dist == nil {
		return nil, ErrUnavailable
	}
	if m.AdminDisabled() {
		return nil, ErrAdminDisabled
	}
	manifestHash = strings.TrimSpace(manifestHash)
	if manifestHash == "" {
		return nil, ErrManifestRequired
	}
	if manifestHash != dist.ManifestHash {
		return nil, ErrManifestChanged
	}

	ch, err := m.store.CorraldHost(ctx, userID, hostID)
	if errors.Is(err, store.ErrNotFound) {
		ch = &store.CorraldHost{HostID: hostID, State: StateOff}
	} else if err != nil {
		return nil, err
	}

	tr := Transition(toSnapshot(ch), Event{Kind: EvInstallStart})
	if !tr.Allowed {
		if tr.Reason == proto.ErrRemoving {
			return nil, fmt.Errorf("%w: removal in progress", ErrInvalidState)
		}
		return nil, fmt.Errorf("%w: %s", ErrInvalidState, tr.Reason)
	}

	sshUser, fp, _ := m.ssh.HostBinding(ctx, userID, hostID)
	acct := accountKey{Fingerprint: fp, Username: sshUser}

	opID := newHexID()
	op := &store.CorraldOp{
		ID:         opID,
		HostID:     hostID,
		AccountKey: store.CorraldAccountKey(fp, sshUser),
		Kind:       OpInstall,
		State:      OpRunning,
		Step:       "check",
		CreatedBy:  userID,
	}

	opCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	rop := &runningOp{opID: opID, hostID: hostID, acct: acct, pendingAcct: acct, kind: OpInstall, step: "check", cancel: cancel, done: make(chan struct{})}
	waitPeer, err := m.registerInstallOp(rop)
	if err != nil {
		cancel()
		return nil, err
	}
	if waitPeer != nil {
		// Peer host on the same account is already installing: keep account_key
		// empty on this queued corrald_ops row so it satisfies the per-account
		// unique index until the peer install finishes and this op attaches.
		op.AccountKey = ""
	}
	if err := m.store.CreateCorraldOp(ctx, op, false); err != nil {
		m.clearRunningOp(rop)
		close(rop.done)
		cancel()
		return nil, err
	}
	if m.cfg.AfterInstallOpCreate != nil {
		m.cfg.AfterInstallOpCreate(hostID)
	}

	// Write authorization, binding, and active_op_id immediately when install starts (Item 4, Item 11).
	mb, _ := proto.MarshalManifest(dist.Manifest)
	uid := userID
	ch.State = StateInstalling
	ch.ConsentBy = &uid
	ch.ConsentAt = time.Now().Unix()
	ch.BoundFingerprint = fp
	ch.BoundUsername = sshUser
	ch.BoundGateway = m.gatewayID
	ch.ManifestJSON = string(mb)
	ch.ActiveOpID = opID
	ch.PendingRemoveAccount = ""
	ch.LastError = ""
	ch.RestartCount = 0
	if err := m.store.UpsertCorraldHost(ctx, ch); err != nil {
		op.State = OpFailed
		op.ErrorCode = "other"
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		m.clearRunningOp(rop)
		close(rop.done)
		cancel()
		return nil, err
	}
	_ = m.store.ClearCorraldAutoAddedScopes(ctx, hostID)

	view := m.toOpView(op)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		defer close(rop.done)
		defer m.clearRunningOp(rop)
		defer func() {
			if m.AdminDisabled() {
				op.State = OpCancelled
				if ok, _ := m.store.ReleaseCorraldHostOpAndFinish(context.Background(), hostID, op, StateRemovePending); ok {
					m.markPendingCleanup()
				}
				_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
				return
			}
			op.State = OpFailed
			if op.ErrorCode == "" {
				op.ErrorCode = "other"
			}
			_, _ = m.store.ReleaseCorraldHostOpAndFinish(context.Background(), hostID, op, StateOff)
			_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		}()
		m.runInstallOp(opCtx, rop, op, ch, dist, userID, hostID, corralUser, waitPeer, acct)
	}()

	return view, nil
}

// CancelInstall cancels an active install operation before the start step.
func (m *Manager) CancelInstall(ctx context.Context, userID, hostID int64) (*OpView, error) {
	if !m.Available() {
		return nil, ErrUnavailable
	}
	op, err := m.store.ActiveCorraldOp(ctx, hostID)
	if err != nil {
		return nil, ErrCannotCancel
	}
	if !StepCancellable(op.Kind, op.Step) {
		return nil, ErrCannotCancel
	}

	m.mu.Lock()
	rop := m.opsByHost[hostID]
	if rop != nil && rop.opID == op.ID {
		if !StepCancellable(rop.kind, rop.step) {
			m.mu.Unlock()
			return nil, ErrCannotCancel
		}
		rop.cancelled = true
		if rop.cancel != nil {
			rop.cancel()
		}
	}
	m.mu.Unlock()
	if rop != nil && m.cfg.AfterCancelRequested != nil {
		m.cfg.AfterCancelRequested(hostID, op.ID)
	}

	if rop != nil {
		select {
		case <-rop.done:
		case <-time.After(5 * time.Second):
		case <-ctx.Done():
		}
	} else {
		// No in-memory goroutine (e.g. post-restart stale op); cancel op and
		// release host row atomically in one transaction.
		op.State = OpCancelled
		if ch, err := m.store.CorraldHostByID(ctx, hostID); err == nil && ch.State == StateInstalling {
			ch.State = StateOff
			ch.ActiveOpID = ""
			_, _ = m.store.FinalizeCorraldOpWithHost(ctx, op, ch)
		} else {
			if released, _ := m.store.ReleaseCorraldHostOpAndFinish(ctx, hostID, op, ""); !released {
				_, _ = m.store.UpdateCorraldOpIfActive(ctx, op)
			}
		}
	}
	latest, err := m.store.LatestCorraldOp(ctx, hostID)
	if err != nil {
		return m.toOpView(op), nil
	}
	return m.toOpView(latest), nil
}

// Pause pauses corrald usage for userID on hostID only. If no other users
// remain on this host account, the daemon process is also stopped.
func (m *Manager) Pause(ctx context.Context, userID, hostID int64, corralUser string) error {
	if !m.Available() {
		return ErrUnavailable
	}
	ch, err := m.store.CorraldHost(ctx, userID, hostID)
	if err != nil {
		return ErrInvalidState
	}
	tr := Transition(toSnapshot(ch), Event{Kind: EvPause, UserID: userID})
	if !tr.Allowed {
		return ErrInvalidState
	}
	ch, err = m.store.SetCorraldUserPaused(ctx, hostID, userID, true)
	if err != nil {
		return err
	}

	sshUser, fp, _ := m.ssh.HostBinding(ctx, userID, hostID)
	if fp == "" {
		fp = ch.BoundFingerprint
	}
	if sshUser == "" {
		sshUser = ch.BoundUsername
	}
	sc := m.sharedConnForHost(hostID, fp, sshUser)
	if sc != nil {
		m.mu.Lock()
		if curKey, ok := m.hostConn[hostID]; ok && curKey == sc.key {
			delete(m.hostConn, hostID)
		}
		m.mu.Unlock()
		var (
			client  *Client
			hasFeat bool
			empty   bool
		)
		m.mutateWatchState(sc, []int64{hostID}, func() {
			client = sc.client
			hasFeat = sc.hello != nil && sc.hello.HasFeature(proto.FeatureCodexAppServer)
			delete(sc.hostRefs, hostID)
			empty = len(sc.hostRefs) == 0
		})
		m.forgetCodexHostOnConn(sc, hostID, client, hasFeat, !empty)
		m.notifyHostDisconnected([]HostUserRef{{
			HostID:      hostID,
			UserID:      userID,
			Fingerprint: sc.key.Fingerprint,
			SSHUser:     sc.key.Username,
		}})

		remaining := -1
		if client != nil && !client.Closed() {
			if fres, ferr := client.Forget(ctx, proto.ForgetParams{
				Gateway:    m.gatewayID,
				CorralUser: corralUser,
				HostID:     strconv.FormatInt(hostID, 10),
			}); ferr == nil && fres != nil {
				remaining = fres.RemainingClients
			}
		}

		// Also verify whether any other non-paused active peer exists on this gateway.
		otherActive := m.hasOtherActivePeers(ctx, userID, fp, sshUser)
		if !otherActive && remaining == 0 {
			if client != nil && !client.Closed() {
				_, _ = client.Shutdown(ctx, "paused_no_users")
				// Wait briefly for the daemon to close the stream so an
				// immediate Resume does not race against a still-exiting daemon (A2).
				select {
				case <-client.Done():
				case <-time.After(1 * time.Second):
				case <-ctx.Done():
				}
			}
			m.closeSharedConn(sc, true)
			_, _ = m.store.SetCorraldStateIfIdle(ctx, hostID, StateStopped, StateRunning, StatePaused, StateLost)
		} else {
			m.scheduleWatchReconcile(sc)
		}
	} else {
		m.notifyHostDisconnected([]HostUserRef{{
			HostID:      hostID,
			UserID:      userID,
			Fingerprint: fp,
			SSHUser:     sshUser,
		}})
	}
	m.notifyCoverageChanged([]int64{hostID})
	return nil
}

// Resume re-enables corrald for userID on hostID without re-consent.
func (m *Manager) Resume(ctx context.Context, userID, hostID int64, corralUser string) error {
	if !m.Available() {
		return ErrUnavailable
	}
	if m.AdminDisabled() {
		return ErrAdminDisabled
	}
	if _, err := m.store.CorraldHost(ctx, userID, hostID); err != nil {
		return ErrInvalidState
	}
	ch, err := m.store.SetCorraldUserPaused(ctx, hostID, userID, false)
	if err != nil {
		return err
	}
	if ch.State == StatePaused {
		_, _ = m.store.SetCorraldStateIfIdle(ctx, hostID, StateStopped, StatePaused)
	}
	// Best-effort reconnect/start immediately if host is reachable.
	sshClient, release, fp, sshUser, err := m.ssh.AcquireSSH(ctx, userID, hostID)
	if err == nil && sshClient != nil {
		own := newSSHOwnership(release)
		defer own.releaseIfOwned()
		m.onHostConnectedOwned(ctx, userID, hostID, corralUser, fp, sshUser, sshClient, own)
	}
	return nil
}

// StartRemove initiates withdrawal-first removal of corrald for all users on
// this host account. Any active install/update on the same host OR account is
// cancelled and awaited before removal begins (Items 3 & 4).
func (m *Manager) StartRemove(ctx context.Context, userID, hostID int64) (*OpView, error) {
	if !m.Available() {
		return nil, ErrUnavailable
	}
	ch, err := m.store.CorraldHost(ctx, userID, hostID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrInvalidState
	}
	if err != nil {
		return nil, err
	}
	tr := Transition(toSnapshot(ch), Event{Kind: EvRemoveStart})
	if !tr.Allowed {
		return nil, ErrInvalidState
	}

	sshUser, fp, _ := m.ssh.HostBinding(ctx, userID, hostID)
	if fp == "" {
		fp = ch.BoundFingerprint
	}
	if sshUser == "" {
		sshUser = ch.BoundUsername
	}
	// Fix15 Item #2: Never start a remove op whose account differs from the
	// row's pending removal account or current binding.
	if (ch.State == StateRemovePending || ch.State == StateRemoving) && fp != "" && sshUser != "" && !m.pendingRemoveMatchesBinding(ch, fp, sshUser) {
		m.dropPendingRemoveOnBindingChange(ctx, hostID, ch)
		return nil, ErrInvalidState
	}
	if ch.BoundFingerprint != "" && ch.BoundUsername != "" && fp != "" && sshUser != "" &&
		(fp != ch.BoundFingerprint || sshUser != ch.BoundUsername) {
		m.markRebindIfMismatch(ctx, hostID, ch.BoundFingerprint, ch.BoundUsername, ch.BoundGateway, fp, sshUser, false, "start_remove")
		return nil, ErrInvalidState
	}
	acct := accountKey{Fingerprint: fp, Username: sshUser}

	// Cancel and WAIT for any active install/update op on this host or account
	// to exit completely before creating and running the remove op (Item 4).
	m.recordAccountRemoval(acct)
	m.cancelAndWaitOps(ctx, hostID, acct, OpInstall, OpUpdate)

	opID := newHexID()
	op := &store.CorraldOp{
		ID:         opID,
		HostID:     hostID,
		AccountKey: store.CorraldAccountKey(fp, sshUser),
		Kind:       OpRemove,
		State:      OpRunning,
		Step:       "mark",
		CreatedBy:  userID,
	}

	opCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	rop := &runningOp{opID: opID, hostID: hostID, acct: acct, kind: OpRemove, step: "mark", cancel: cancel, done: make(chan struct{})}
	if err := m.registerRunningOp(rop); err != nil {
		cancel()
		return nil, err
	}
	if err := m.store.CreateCorraldOp(ctx, op, true); err != nil {
		m.clearRunningOp(rop)
		close(rop.done)
		cancel()
		return nil, err
	}

	if err := m.store.ClaimCorraldHostForRemove(ctx, hostID, opID); err != nil {
		op.State = OpFailed
		op.ErrorCode = "other"
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		m.clearRunningOp(rop)
		close(rop.done)
		cancel()
		return nil, err
	}
	if fresh, ferr := m.store.CorraldHostByID(ctx, hostID); ferr == nil {
		ch = fresh
	} else {
		ch.State = StateRemoving
		ch.ActiveOpID = opID
		ch.PendingRemoveAccount = ""
		ch.LastError = ""
	}

	view := m.toOpView(op)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		defer close(rop.done)
		defer m.clearRunningOp(rop)
		defer func() {
			op.State = OpUnknown
			_, _ = m.store.ReleaseCorraldHostOpAndFinish(context.Background(), hostID, op, "")
		}()
		m.runRemoveOp(opCtx, rop, op, ch, userID, hostID)
	}()

	return view, nil
}

// StartUpdate starts an explicit user-approved update (after scope growth or
// when replacing an incompatible daemon with the gateway's bundled version).
// IsOnlineForUpdate reports whether hostID currently has an online/running
// corrald daemon whose replace=false update can proceed without a cold SSH
// redial precondition.
func (m *Manager) IsOnlineForUpdate(ctx context.Context, userID, hostID int64) bool {
	if m == nil || m.store == nil {
		return false
	}
	ch, err := m.store.CorraldHost(ctx, userID, hostID)
	if err != nil {
		return false
	}
	if ch.State == StateRunning {
		return true
	}
	var sshUser, fp string
	if m.ssh != nil {
		sshUser, fp, _ = m.ssh.HostBinding(ctx, userID, hostID)
	}
	if fp == "" {
		fp = ch.BoundFingerprint
	}
	if sshUser == "" {
		sshUser = ch.BoundUsername
	}
	sc := m.sharedConnForHost(hostID, fp, sshUser)
	if sc == nil {
		return false
	}
	sc.mu.Lock()
	live := sc.client != nil && !sc.client.Closed() && sc.hello != nil
	sc.mu.Unlock()
	return live
}

func (m *Manager) StartUpdate(ctx context.Context, userID, hostID int64, corralUser, manifestHash string, replace bool) (*OpView, error) {
	return m.StartUpdateWithBase(ctx, userID, hostID, corralUser, manifestHash, "", replace)
}

func (m *Manager) StartUpdateWithBase(ctx context.Context, userID, hostID int64, corralUser, manifestHash, baseManifestHash string, replace bool) (*OpView, error) {
	dist := m.Dist()
	if dist == nil {
		return nil, ErrUnavailable
	}
	if m.AdminDisabled() {
		return nil, ErrAdminDisabled
	}
	manifestHash = strings.TrimSpace(manifestHash)
	baseManifestHash = strings.TrimSpace(baseManifestHash)
	if manifestHash == "" {
		return nil, ErrManifestRequired
	}
	ch, err := m.store.CorraldHost(ctx, userID, hostID)
	if err != nil {
		return nil, ErrInvalidState
	}
	// Refuse consent/update when the user has paused corrald on this host.
	if EffectiveUserState(toSnapshot(ch), userID) == StatePaused || slices.Contains(ch.PausedUsers, userID) {
		return nil, ErrInvalidState
	}

	sshUser, fp, _ := m.ssh.HostBinding(ctx, userID, hostID)
	if fp == "" {
		fp = ch.BoundFingerprint
	}
	if sshUser == "" {
		sshUser = ch.BoundUsername
	}

	var liveHello *proto.HelloResult
	var scFailed []int64
	var scArch string
	if sc := m.sharedConnForHost(hostID, fp, sshUser); sc != nil {
		sc.mu.Lock()
		if sc.client != nil && !sc.client.Closed() && sc.hello != nil {
			cp := *sc.hello
			liveHello = &cp
		}
		scFailed = slices.Clone(sc.failedReleases)
		scArch = sc.arch
		sc.mu.Unlock()
	}

	storedBaseHash := ""
	if curConsented, hasCur := parseManifestJSON(ch.ManifestJSON); hasCur {
		storedBaseHash, _ = proto.ManifestSHA256(curConsented)
	}

	commitLiveManifest := func(targetHello *proto.HelloResult) (*OpView, error) {
		tr := Transition(toSnapshot(ch), Event{Kind: EvUpdateStart})
		if !tr.Allowed {
			return nil, ErrInvalidState
		}
		acct := accountKey{Fingerprint: fp, Username: sshUser}
		opID := newHexID()
		op := &store.CorraldOp{
			ID:         opID,
			HostID:     hostID,
			AccountKey: store.CorraldAccountKey(fp, sshUser),
			Kind:       OpUpdate,
			State:      OpRunning,
			Step:       "verify",
			CreatedBy:  userID,
		}
		rop := &runningOp{opID: opID, hostID: hostID, acct: acct, kind: OpUpdate, step: "verify", done: make(chan struct{})}
		if err := m.registerRunningOp(rop); err != nil {
			return nil, err
		}
		defer func() {
			close(rop.done)
			m.clearRunningOp(rop)
		}()
		if err := m.store.CreateCorraldOp(ctx, op, false); err != nil {
			return nil, err
		}
		claimed, err := m.store.ClaimCorraldHostOpChecked(ctx, hostID, opID, "", "", ch.ManifestJSON, userID)
		if err != nil {
			op.State = OpFailed
			op.ErrorCode = "other"
			_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
			return nil, err
		}
		if !claimed {
			op.State = OpCancelled
			_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
			if fresh, ferr := m.store.CorraldHostByID(context.Background(), hostID); ferr == nil {
				if fresh.ManifestJSON != ch.ManifestJSON {
					return nil, ErrManifestChanged
				}
				if fresh.ActiveOpID != "" {
					return nil, store.ErrOpInProgress
				}
			}
			return nil, ErrInvalidState
		}
		opFinalized := false
		defer func() {
			if !opFinalized {
				// B-3: Always release active_op_id and finalize op atomically
				// on failure, context cancel, or panic so host is never wedged.
				op.State = OpFailed
				if op.ErrorCode == "" {
					op.ErrorCode = "other"
				}
				if released, _ := m.store.ReleaseCorraldHostOpAndFinish(context.Background(), hostID, op, ""); !released {
					_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
				}
			}
		}()
		if m.cfg.AfterScopeClaim != nil {
			m.cfg.AfterScopeClaim(hostID, opID)
		}
		mb, _ := proto.MarshalManifest(targetHello.Manifest)
		committed, err := m.store.CommitCorraldManifestAndOpChecked(ctx, hostID, op, string(mb), ch.ManifestJSON, targetHello.Version, targetHello.Release, userID)
		if err != nil {
			return nil, err
		}
		opFinalized = true
		if !committed {
			if fresh, ferr := m.store.CorraldHostByID(context.Background(), hostID); ferr == nil && fresh.ManifestJSON != ch.ManifestJSON {
				return nil, ErrManifestChanged
			}
			return nil, ErrInvalidState
		}
		m.setColdStartPending(hostID, nil)
		return m.toOpView(op), nil
	}

	if !replace {
		// Refuse stale dialogs whose base consented manifest no longer matches
		// the stored record (e.g. another tab updated or already consented).
		if baseManifestHash != "" && (storedBaseHash == "" || baseManifestHash != storedBaseHash) {
			return nil, ErrManifestChanged
		}

		pending := m.computeHostScopeConsentForArch(ch, liveHello, dist, scFailed, scArch)
		if pending != nil {
			// Server MUST reject any consent whose target or base hash does not
			// match the exact delta it would show for this host right now.
			if manifestHash != pending.ManifestHash {
				return nil, ErrManifestChanged
			}
			if pending.BaseManifestHash != "" && baseManifestHash != pending.BaseManifestHash {
				return nil, ErrManifestChanged
			}
			switch pending.Source {
			case scopeSourceLive:
				view, err := commitLiveManifest(liveHello)
				if err == nil {
					m.reEvaluateGroupUpdateAfterConsent(userID, hostID, corralUser, fp, sshUser)
				}
				return view, err
			case scopeSourceColdInstalled:
				failed := mergeReleaseLists(ch.FailedReleases, scFailed)
				if slices.Contains(failed, pending.TargetRelease) {
					return nil, ErrInvalidState
				}
				tr := Transition(toSnapshot(ch), Event{Kind: EvUpdateStart})
				if !tr.Allowed {
					return nil, ErrInvalidState
				}
				mb, _ := proto.MarshalManifest(pending.TargetManifest)
				expectedMJ := ch.ManifestJSON
				return m.launchUpdateOpChecked(ctx, userID, hostID, corralUser, fp, sshUser, ch, dist, string(mb), expectedMJ, userID, false)
			case scopeSourceDist:
				failed := mergeReleaseLists(ch.FailedReleases, scFailed)
				if slices.Contains(failed, dist.Release) {
					return nil, ErrInvalidState
				}
				tr := Transition(toSnapshot(ch), Event{Kind: EvUpdateStart})
				if !tr.Allowed {
					return nil, ErrInvalidState
				}
				mb, _ := proto.MarshalManifest(dist.Manifest)
				expectedMJ := ch.ManifestJSON
				return m.launchUpdateOpChecked(ctx, userID, hostID, corralUser, fp, sshUser, ch, dist, string(mb), expectedMJ, userID, false)
			}
		}

		// No pending high-risk scope consent: still allow explicit consent to a
		// newer already-running daemon's manifest hash if matched exactly.
		if liveHello != nil && liveHello.Release >= dist.Release {
			liveHash, _ := proto.ManifestSHA256(liveHello.Manifest)
			if liveHash != "" && manifestHash == liveHash {
				view, err := commitLiveManifest(liveHello)
				if err == nil {
					m.reEvaluateGroupUpdateAfterConsent(userID, hostID, corralUser, fp, sshUser)
				}
				return view, err
			}
		}
	}

	if manifestHash != dist.ManifestHash {
		return nil, ErrManifestChanged
	}

	// Never start a release already marked failed on this host (crash
	// rollback, failed handoff), even when a user confirms an update from a
	// page that still shows the old prompt: that release only comes back
	// with a newer gateway release.
	failed := mergeReleaseLists(ch.FailedReleases, scFailed)
	if !replace && slices.Contains(failed, dist.Release) {
		return nil, ErrInvalidState
	}

	tr := Transition(toSnapshot(ch), Event{Kind: EvUpdateStart})
	if !tr.Allowed {
		return nil, ErrInvalidState
	}

	mb, _ := proto.MarshalManifest(dist.Manifest)
	expectedMJ := ""
	if !replace {
		expectedMJ = ch.ManifestJSON
	}
	return m.launchUpdateOpChecked(ctx, userID, hostID, corralUser, fp, sshUser, ch, dist, string(mb), expectedMJ, userID, replace)
}

// Retry resets error/restart counters and attempts to reconnect/start corrald.
func (m *Manager) Retry(ctx context.Context, userID, hostID int64, corralUser string) (*OpView, error) {
	dist := m.Dist()
	if dist == nil {
		return nil, ErrUnavailable
	}
	if m.AdminDisabled() {
		return nil, ErrAdminDisabled
	}
	ch, err := m.store.CorraldHost(ctx, userID, hostID)
	if err != nil {
		return nil, ErrInvalidState
	}
	tr := Transition(toSnapshot(ch), Event{Kind: EvRetry})
	if !tr.Allowed {
		return nil, ErrInvalidState
	}

	sshUser, fp, _ := m.ssh.HostBinding(ctx, userID, hostID)
	if fp == "" {
		fp = ch.BoundFingerprint
	}
	if sshUser == "" {
		sshUser = ch.BoundUsername
	}
	acct := accountKey{Fingerprint: fp, Username: sshUser}

	opID := newHexID()
	op := &store.CorraldOp{
		ID:         opID,
		HostID:     hostID,
		AccountKey: store.CorraldAccountKey(fp, sshUser),
		Kind:       OpInstall,
		State:      OpRunning,
		Step:       "start",
		CreatedBy:  userID,
	}

	opCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	rop := &runningOp{opID: opID, hostID: hostID, acct: acct, kind: OpInstall, step: "start", cancel: cancel, done: make(chan struct{})}
	if err := m.registerRunningOp(rop); err != nil {
		cancel()
		return nil, err
	}
	if err := m.store.CreateCorraldOp(ctx, op, false); err != nil {
		m.clearRunningOp(rop)
		close(rop.done)
		cancel()
		return nil, err
	}
	if m.cfg.AfterRetryOpCreate != nil {
		m.cfg.AfterRetryOpCreate(hostID)
	}

	claimed, err := m.store.ClaimCorraldHostForRetry(ctx, hostID, opID, tr.Next.State)
	if err != nil || !claimed {
		op.State = OpCancelled
		if err != nil {
			op.State = OpFailed
			op.ErrorCode = "other"
		}
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		m.clearRunningOp(rop)
		close(rop.done)
		cancel()
		if err != nil {
			return nil, err
		}
		return nil, ErrInvalidState
	}
	ch.State = tr.Next.State
	ch.RestartCount = 0
	ch.LastError = ""
	ch.ActiveOpID = opID
	ch.PendingRemoveAccount = ""

	view := m.toOpView(op)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		defer close(rop.done)
		defer m.clearRunningOp(rop)
		defer func() {
			op.State = OpFailed
			if op.ErrorCode == "" {
				op.ErrorCode = "other"
			}
			_, _ = m.store.ReleaseCorraldHostOpAndFinish(context.Background(), hostID, op, StateError)
			_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		}()

		sshClient, release, gotFP, gotUser, err := m.ssh.AcquireSSH(opCtx, userID, hostID)
		if err != nil {
			m.finishOpFail(op, ch, &OpFailure{Code: "disconnected", Detail: err.Error(), KeepInstalled: true})
			return
		}
		own := newSSHOwnership(release)
		defer own.releaseIfOwned()
		// Fix15 Item #2: Refuse to run retry op against a different machine/account.
		if !CheckBinding(toSnapshot(ch), gotFP, gotUser, m.gatewayID) ||
			(op.AccountKey != "" && gotFP != "" && gotUser != "" && store.CorraldAccountKey(gotFP, gotUser) != op.AccountKey) {
			op.ErrorCode = "binding_changed"
			m.markRebindIfMismatch(context.Background(), hostID, ch.BoundFingerprint, ch.BoundUsername, ch.BoundGateway, gotFP, gotUser, true, "retry")
			return
		}

		probe, err := m.probeHost(opCtx, sshClient)
		if err != nil {
			m.finishOpFail(op, ch, &OpFailure{Code: "disconnected", Detail: err.Error(), KeepInstalled: true})
			return
		}
		if probe.HasTombstone {
			m.finishOpFail(op, ch, &OpFailure{Code: proto.ErrRemoving, KeepInstalled: true})
			return
		}
		if !probe.HasSymlink || !probe.HasInstall {
			// Binary or install.json missing (e.g. first install interrupted
			// between symlink creation and install.json); run full install.
			m.runInstallWithSSH(opCtx, rop, op, ch, dist, userID, hostID, corralUser, gotFP, gotUser, sshClient, own)
			return
		}
		probe, cand, _, selErr := m.resolveStartBinary(opCtx, sshClient, probe, hostID, gotFP, gotUser, ch, nil, StartSelectOptions{})
		if selErr != nil {
			m.finishOpFail(op, ch, &OpFailure{Code: "start_failed", Detail: selErr.Error(), MachineID: probe.MachineID, KeepInstalled: true})
			return
		}
		if allowed, cerr := m.checkColdStartCandidateScope(opCtx, sshClient, nil, hostID, gotFP, gotUser, cand); !allowed {
			if cerr != nil {
				m.finishOpFail(op, ch, &OpFailure{Code: "start_failed", Detail: cerr.Error(), MachineID: probe.MachineID, KeepInstalled: true})
				return
			}
			op.State = OpCancelled
			op.ErrorCode = ""
			_, _ = m.store.ReleaseCorraldHostOpAndFinish(context.Background(), hostID, op, StateStopped)
			return
		}
		_, sock, fail := RunServeWithRetry(opCtx, sshClient, cand.Path, m.gatewayID, probe.MachineID, probe.OS, probe.Arch, m.busyRetry)
		if fail != nil {
			m.finishOpFail(op, ch, fail)
			return
		}
		if sock == "" {
			sock = probe.SocketPath
		}
		if err := m.attachAndHello(opCtx, userID, hostID, corralUser, gotFP, gotUser, sshClient, own, probe, sock, ch, op.ID); err != nil {
			m.finishOpFail(op, ch, &OpFailure{Code: "start_failed", Detail: err.Error(), MachineID: probe.MachineID, KeepInstalled: true})
			return
		}
		op.State = OpDone
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
	}()

	return view, nil
}

// OnHostConnected is called when an SSH connection is established to a host
// (new terminal session or restored terminal after gateway restart).
func (m *Manager) OnHostConnected(ctx context.Context, userID, hostID int64, corralUser, fingerprint, sshUser string, sshClient *ssh.Client) {
	m.onHostConnectedOwned(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, nil)
}

func (m *Manager) onHostConnectedOwned(ctx context.Context, userID, hostID int64, corralUser, fingerprint, sshUser string, sshClient *ssh.Client, own *sshOwnership) {
	if m == nil || !m.Available() || sshClient == nil {
		return
	}
	if hostID > 0 {
		m.peerAttachMu.Lock()
		m.hostConnectInFlight[hostID]++
		m.peerAttachMu.Unlock()
		defer func() {
			m.peerAttachMu.Lock()
			if m.hostConnectInFlight[hostID] <= 1 {
				delete(m.hostConnectInFlight, hostID)
			} else {
				m.hostConnectInFlight[hostID]--
			}
			m.peerAttachMu.Unlock()
		}()
	}
	// A1: Ignore stale asynchronous OnHostConnected callbacks whose (fingerprint,
	// sshUser) no longer matches the host's current pinned binding (e.g. a
	// previous session's goroutine waking up after host key rotation / rebind).
	if curUser, curFP, berr := m.ssh.HostBinding(ctx, userID, hostID); berr == nil {
		if (curFP != "" && fingerprint != "" && curFP != fingerprint) ||
			(curUser != "" && sshUser != "" && curUser != sshUser) {
			return
		}
	}
	if fingerprint != "" && sshUser != "" {
		_ = m.store.RecordSSHVerified(ctx, hostID, fingerprint, sshUser)
	}
	ch, err := m.store.CorraldHost(ctx, userID, hostID)
	adopting := false
	if errors.Is(err, store.ErrNotFound) {
		if fingerprint == "" || sshUser == "" || m.AdminDisabled() {
			return
		}
		if m.hasRunningOp(hostID, accountKey{Fingerprint: fingerprint, Username: sshUser}) {
			return
		}
		// Never persist a StateRunning row before verifying the remote host
		// over this user's SSH connection and attaching hostID to a live
		// connection. Keep the adopted template in memory and commit it only
		// after m.hostConn[hostID] and sc.hostRefs[hostID] are populated.
		ch = m.buildAdoptablePeerTemplate(ctx, hostID, fingerprint, sshUser)
		if ch == nil {
			return
		}
		adopting = true
	} else if err != nil {
		return
	}

	if m.AdminDisabled() {
		switch ch.State {
		case StateRemovePending, StateRemoving:
			if !m.pendingRemoveMatchesBinding(ch, fingerprint, sshUser) {
				m.dropPendingRemoveOnBindingChange(ctx, hostID, ch)
				return
			}
			acct := accountKey{Fingerprint: fingerprint, Username: sshUser}
			if !m.hasRunningOp(hostID, acct) {
				m.handleAdminDisabledOnConnect(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, ch)
			}
		case StateRunning, StateStopped, StateLost, StateError, StatePaused, StateUpdating, StateInstalling, StateIncompatible:
			if CheckBinding(toSnapshot(ch), fingerprint, sshUser, m.gatewayID) {
				acct := accountKey{Fingerprint: fingerprint, Username: sshUser}
				if !m.hasRunningOp(hostID, acct) {
					m.handleAdminDisabledOnConnect(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, ch)
				}
			}
		}
		return
	}

	// Check if an in-memory op is already running for this host or account.
	acct := accountKey{Fingerprint: fingerprint, Username: sshUser}
	if m.hasRunningOp(hostID, acct) {
		return
	}
	if m.cfg.AfterConnectOpCheck != nil {
		m.cfg.AfterConnectOpCheck(hostID)
	}

	// Check authorization binding BEFORE connecting via atomic CAS SQL comparing
	// against the read binding so neither a concurrent reinstall nor a stale
	// callback identity can clobber a newer binding.
	if ch.State != StateOff && ch.State != StateRemoving && ch.State != StateRemovePending {
		mismatch := false
		if ch.State == StateInstalling {
			mismatch = (ch.BoundFingerprint != "" && ch.BoundFingerprint != fingerprint) ||
				(ch.BoundUsername != "" && ch.BoundUsername != sshUser) ||
				(ch.BoundGateway != "" && ch.BoundGateway != m.gatewayID)
		} else {
			mismatch = !CheckBinding(toSnapshot(ch), fingerprint, sshUser, m.gatewayID)
		}
		if mismatch {
			m.markRebindIfMismatch(ctx, hostID, ch.BoundFingerprint, ch.BoundUsername, ch.BoundGateway, fingerprint, sshUser, true, "on_host_connected")
			return
		}
	}

	if !adopting {
		// Self-heal any orphaned active_op_id pointing to a finished/missing op.
		if ch.ActiveOpID != "" {
			if cleared, _ := m.store.ClearStaleCorraldHostOp(ctx, hostID); cleared {
				ch.ActiveOpID = ""
			}
		}

		activeOp, activeErr := m.store.ActiveCorraldOp(ctx, hostID)
		// An op that started after the in-memory check above is this
		// manager's own live op: leave the host to it, as that check would
		// have (and stop if this manager was closed meanwhile).
		if activeErr == nil && m.reconcileMustSkip(hostID, activeOp) {
			return
		}
		if ch.State == StateRemovePending || ch.State == StateRemoving {
			if m.pendingRemoveMatchesBinding(ch, fingerprint, sshUser) {
				m.handleAdminDisabledOnConnect(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, ch)
			} else {
				m.dropPendingRemoveOnBindingChange(ctx, hostID, ch)
			}
			return
		}
		needsReconcile := activeErr == nil || ch.ActiveOpID != "" || ch.State == StateInstalling || ch.State == StateUpdating
		if needsReconcile {
			m.reconcileHost(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, ch, activeOp)
			ch, err = m.store.CorraldHostByID(ctx, hostID)
			if err != nil {
				return
			}
		}
	}

	// Nothing to connect if off, rebind, removing, remove_pending, or paused for this user.
	eff := EffectiveUserState(toSnapshot(ch), userID)
	switch eff {
	case StateOff, StateRebind, StateRemoving, StateRemovePending, StatePaused:
		return
	}

	dist := m.Dist()
	// In StateError after exhausted restarts, do NOT auto-restart the same release;
	// only retry if the gateway now carries a strictly newer Release.
	if ch.State == StateError && ch.RestartCount >= MaxAutoRestarts {
		if dist == nil || !proto.ShouldUpgrade(ch.Release, dist.Release) {
			return
		}
		_, _ = m.store.ClearCorraldErrorForUpgradeIfIdle(ctx, hostID)
		ch.RestartCount = 0
		ch.LastError = ""
	}

	// Reuse an existing shared connection ONLY after confirming via THIS user's
	// own SSH connection that <stateDir>/instance-token matches the runtime
	// instance token reported by corrald in HelloResult (constant-time compare).
	// Missing/unreadable/legacy/mismatched tokens never share a connection and
	// fall through to a dedicated connection over this user's SSH client.
	if cand, sshTok := m.matchShareableCandidate(ctx, fingerprint, sshUser, sshClient); cand != nil && !m.AdminDisabled() {
		sc := cand.sc
		key := cand.key
		client := cand.client
		stateDir := cand.stateDir
		cachedFailed := cand.failedRels
		hello, err := client.Hello(ctx, proto.HelloParams{
			Gateway:        m.gatewayID,
			GatewayVersion: m.gatewayVersion,
			ProtoMin:       m.protoMin,
			ProtoMax:       m.protoMax,
			Client:         proto.ClientIdentity{CorralUser: corralUser, HostID: strconv.FormatInt(hostID, 10)},
		})
		if err == nil && hello != nil &&
			m.verifyHostMatchesInstanceWithSocket(ctx, sshClient, stateDir, hello.InstanceToken, hello.RuntimeTokenPath, hello.BootID, hello.Hostname, cand.sockPath, true) &&
			daemon.InstanceTokensEqual(sshTok, hello.InstanceToken) {
			// Refresh failed.json on shared-conn fast path too (Item 15),
			// scoped to this OS instance's boot_id (Review #8).
			var failedRec *HostFailedRecord
			var failedRels []int64
			if stateDir != "" {
				if b, rerr := sftpReadFile(ctx, sshClient, stateDir+"/failed.json", 256<<10); rerr == nil {
					var fr HostFailedRecord
					if json.Unmarshal(b, &fr) == nil {
						failedRec = &fr
						failedRels = fr.ReleaseListForBootID(m.hostBootID(ctx, sshClient, sc))
						if !adopting && len(failedRels) > 0 {
							_ = m.store.RecordCorraldFailedReleasesForHosts(ctx, m.sharedGroupHostIDs(sc, hostID), failedRels)
						}
						sc.mu.Lock()
						sc.addFailedReleasesLocked(failedRels)
						cachedFailed = slices.Clone(sc.failedReleases)
						sc.mu.Unlock()
					}
				}
			}
			adoptTemplate := ch
			if adopting {
				adoptTemplate = m.peerTemplateForConn(ctx, hostID, fingerprint, sshUser, sc, ch)
			}
			m.policyMu.RLock()
			if m.adminDisabled.Load() {
				m.policyMu.RUnlock()
				if !adopting {
					m.handleAdminDisabledOnConnect(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, ch)
				}
				return
			}
			m.mu.Lock()
			stillActive := m.conns[key] == sc
			if stillActive {
				sc.mu.Lock()
				tokenStillMatches := sc.client == client && daemon.InstanceTokensEqual(sshTok, sc.instanceToken)
				sc.mu.Unlock()
				if !tokenStillMatches {
					stillActive = false
				}
			}
			var prevSC *sharedConn
			if stillActive {
				if prevKey, hadPrev := m.hostConn[hostID]; hadPrev && prevKey != key {
					prevSC = m.conns[prevKey]
				}
				m.hostConn[hostID] = key
			}
			m.mu.Unlock()
			if !stillActive {
				m.policyMu.RUnlock()
				if m.AdminDisabled() {
					if !adopting {
						m.handleAdminDisabledOnConnect(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, ch)
					}
					return
				}
			} else {
				sc.mu.Lock()
				sc.hello = hello
				sc.hostRefs[hostID] = &hostRef{HostID: hostID, OwnerID: userID, CorralUser: corralUser}
				sc.mu.Unlock()
				now := time.Now().Unix()
				adoptCommitted := true
				if adopting {
					adoptRow := *adoptTemplate
					adoptRow.HostID = hostID
					adoptRow.State = StateRunning
					adoptRow.Version = hello.Version
					adoptRow.Release = hello.Release
					if cand.sockPath != "" {
						adoptRow.SocketPath = cand.sockPath
					}
					if cand.machineID != "" {
						adoptRow.MachineID = cand.machineID
					}
					adoptRow.FailedReleases = mergeReleaseLists(adoptRow.FailedReleases, failedRels, cachedFailed)
					adoptRow.LastOKAt = now
					adoptRow.RestartCount = 0
					adoptRow.LastError = ""
					adoptCommitted = m.commitAdoptedRunning(
						context.Background(), userID, hostID, fingerprint, sshUser, &adoptRow,
						hello.Version, hello.Release, cand.sockPath, cand.machineID, nil, now, false,
					)
				} else {
					_, _ = m.store.UpdateCorraldRunningIfIdle(
						ctx, hostID, fingerprint, sshUser, m.gatewayID,
						hello.Version, hello.Release, "", "", nil, now, false, nil,
					)
				}
				if (!adopting || adoptCommitted) && m.store != nil {
					if instID := computeInstanceID(hello.InstanceToken, hello.BootID); instID != "" {
						_ = m.store.SetCorraldHostInstanceID(context.Background(), hostID, instID)
					}
				}
				m.policyMu.RUnlock()
				if adopting && !adoptCommitted {
					m.detachHostFromKey(hostID, key)
					return
				}
				if adopting && failedRec != nil && len(failedRels) > 0 {
					_ = m.store.RecordCorraldFailedReleasesForHosts(ctx, m.sharedGroupHostIDs(sc, hostID), failedRels)
				}
				if prevSC != nil && prevSC != sc {
					m.removeHostRefFromConn(hostID, prevSC)
				}
				m.scheduleWatchReconcile(sc)
				m.notifyCoverageChanged([]int64{hostID})
				m.evaluateUpdateAfterConnect(ctx, userID, hostID, corralUser, fingerprint, sshUser, nil, mergeReleaseLists(failedRels, cachedFailed, adoptTemplate.FailedReleases))
				return
			}
		}
	}

	// Review #10: When adopting (no corrald_hosts row yet) and no in-memory
	// shareable connection matched above:
	//  - If every adoptable DB peer is already attached to a live connection in
	//    memory, this SSH endpoint did not match any of them, so stay off.
	//  - If an adoptable DB peer is NOT yet attached in memory (e.g. after a
	//    gateway restart before the original owner reconnects), probe the remote
	//    socket and attach ONLY to an already-running daemon whose runtime
	//    identity verifies cleanly (never cold-starting).
	if adopting {
		if m.findUnattachedAdoptablePeer(ctx, hostID, fingerprint, sshUser, "") == nil {
			return
		}
	}

	// Probe host to discover socket, check tombstone, and start daemon if stopped.
	probe, err := m.probeHost(ctx, sshClient)
	if err != nil {
		return
	}
	if probe.HasTombstone {
		if !adopting {
			m.reconcileHost(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, ch, nil)
		}
		return
	}
	// If startup sweep interrupted this host's own install/update op, clean
	// ONLY that interrupted op's stage-<opID> directory on first reconnect.
	if !adopting && len(probe.Stages) > 0 && probe.HasSymlink {
		if latestOp, lerr := m.store.LatestCorraldOp(ctx, hostID); lerr == nil && latestOp != nil &&
			latestOp.State == OpFailed && latestOp.ErrorCode == "interrupted" &&
			(latestOp.Kind == OpInstall || latestOp.Kind == OpUpdate) {
			wantSuffix := "/stage-" + latestOp.ID
			for _, stage := range probe.Stages {
				if strings.HasSuffix(stage, wantSuffix) {
					_, _ = runSSH(ctx, sshClient, CleanStageCommand(probe.CurrentBin, "", stage, latestOp.ID), 4096, sshx.ExecOptions{})
				}
			}
		}
	}
	if !probe.HasSymlink {
		if !adopting {
			_, _ = m.store.SetCorraldStateIfIdle(ctx, hostID, StateOff, StateRunning, StateStopped, StateLost, StateError, StateIncompatible)
		}
		return
	}
	if adopting {
		peerTemplate := m.findUnattachedAdoptablePeer(ctx, hostID, fingerprint, sshUser, probe.MachineID)
		if peerTemplate == nil {
			return
		}
		ch = peerTemplate
	}

	files := ReadHostStateFiles(ctx, sshClient, probe, "")
	if files.Failed != nil {
		hostFailed := files.Failed.ReleaseListForBootID(m.hostBootID(ctx, sshClient, nil))
		if !adopting && len(hostFailed) > 0 {
			_ = m.store.RecordCorraldFailedReleasesForHosts(ctx, m.sharedGroupHostIDs(nil, hostID), hostFailed)
		}
		ch.FailedReleases = mergeReleaseLists(ch.FailedReleases, hostFailed)
	}
	sock := probe.SocketPath
	if files.Meta != nil && files.Meta.SocketPath != "" {
		sock = files.Meta.SocketPath
	}
	if files.Install != nil && len(files.Install.Files) > 0 {
		ch.Files = files.Install.Files
	}
	ch.MachineID = probe.MachineID

	// Try connecting directly first; if not listening, start via `corrald serve`
	// (never cold-start for an unadopted host record).
	if err := m.attachAndHelloOpt(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, own, probe, sock, ch, "", adopting); err != nil {
		if adopting {
			return
		}
		if errors.Is(err, ErrAdminDisabled) {
			return
		}
		var rpcErr *proto.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrProtoMismatch {
			return // already transitioned to StateIncompatible
		}
		if m.AdminDisabled() {
			if !adopting {
				m.handleAdminDisabledOnConnect(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, ch)
			}
			return
		}
		probe, cand, allFailed, selErr := m.resolveStartBinary(ctx, sshClient, probe, hostID, fingerprint, sshUser, ch, nil, StartSelectOptions{})
		if selErr != nil {
			if !adopting {
				_, _ = m.store.SetCorraldErrorIfIdle(ctx, hostID, encodeLastError(&OpFailure{Code: "start_failed", Detail: selErr.Error(), MachineID: probe.MachineID}))
			}
			return
		}
		ch.FailedReleases = allFailed
		if m.AdminDisabled() {
			if !adopting {
				m.handleAdminDisabledOnConnect(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, ch)
			}
			return
		}
		if allowed, cerr := m.checkColdStartCandidateScope(ctx, sshClient, nil, hostID, fingerprint, sshUser, cand); !allowed {
			if cerr != nil && !adopting {
				_, _ = m.store.SetCorraldErrorIfIdle(ctx, hostID, encodeLastError(&OpFailure{Code: "start_failed", Detail: cerr.Error(), MachineID: probe.MachineID}))
			}
			return
		}
		_, startedSock, fail := RunServeWithRetry(ctx, sshClient, cand.Path, m.gatewayID, probe.MachineID, probe.OS, probe.Arch, m.busyRetry)
		if fail != nil {
			if fail.Code == proto.ErrRemoving {
				if !adopting {
					m.reconcileHost(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, ch, nil)
				}
				return
			}
			if !adopting {
				_, _ = m.store.SetCorraldErrorIfIdle(ctx, hostID, encodeLastError(fail))
			}
			return
		}
		if m.AdminDisabled() {
			if !adopting {
				m.handleAdminDisabledOnConnect(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, ch)
			}
			return
		}
		if startedSock != "" {
			sock = startedSock
		}
		if err := m.attachAndHelloOpt(ctx, userID, hostID, corralUser, fingerprint, sshUser, sshClient, own, probe, sock, ch, "", adopting); err != nil {
			if errors.Is(err, ErrAdminDisabled) {
				return
			}
			if !adopting && (!errors.As(err, &rpcErr) || rpcErr.Code != proto.ErrProtoMismatch) {
				_, _ = m.store.SetCorraldErrorIfIdle(ctx, hostID, encodeLastError(&OpFailure{Code: "start_failed", Detail: err.Error(), MachineID: probe.MachineID}))
			}
			return
		}
	}

	if adopting && files.Failed != nil {
		_ = m.store.RecordCorraldFailedReleasesForHosts(ctx, m.sharedGroupHostIDs(nil, hostID), files.Failed.ReleaseList())
	}

	if sc := m.sharedConnForHost(hostID, "", ""); sc != nil && files.Failed != nil {
		sc.mu.Lock()
		sc.addFailedReleasesLocked(files.Failed.ReleaseList())
		sc.mu.Unlock()
	}

	// After connecting cleanly, evaluate automatic update or scope-change prompt.
	m.evaluateUpdateAfterConnect(ctx, userID, hostID, corralUser, fingerprint, sshUser, probe, mergeReleaseLists(files.Failed.ReleaseList(), ch.FailedReleases))
}

// DeleteHostCleanup handles corrald cleanup during DELETE /api/hosts/{id}.
// Always cancels and waits for any active operation on this host (Item 5).
// When removeCorrald is true and sshClient is reachable, probes the host even
// if no local corrald_hosts row exists (Item 18).
func (m *Manager) DeleteHostCleanup(ctx context.Context, userID, hostID int64, corralUser, fingerprint, sshUser string, removeCorrald bool, sshClient *ssh.Client) *DeleteCorraldOutcome {
	ch, err := m.store.CorraldHost(ctx, userID, hostID)
	hasLocalRow := err == nil && ch != nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return &DeleteCorraldOutcome{State: "error", Error: err.Error()}
	}
	if hasLocalRow {
		if ch.BoundFingerprint != "" && fingerprint == "" {
			fingerprint = ch.BoundFingerprint
		}
		if ch.BoundUsername != "" && sshUser == "" {
			sshUser = ch.BoundUsername
		}
	}
	acct := accountKey{Fingerprint: fingerprint, Username: sshUser}

	// Cancel and wait for any active install/update on this host (and account
	// if removing the shared daemon) BEFORE proceeding (Item 5).
	if removeCorrald {
		m.cancelAndWaitOps(ctx, hostID, acct, OpInstall, OpUpdate)
		_ = m.store.CancelActiveCorraldOps(ctx, hostID, store.CorraldAccountKey(fingerprint, sshUser), "host_deleted")
	} else {
		m.cancelAndWaitOps(ctx, hostID, accountKey{}, OpInstall, OpUpdate)
		_ = m.store.CancelActiveCorraldOps(ctx, hostID, "", "host_deleted")
	}

	if !removeCorrald {
		// Unregister this user from the running daemon (best-effort) without removing files.
		if hasLocalRow && ch.State != StateOff {
			if sc := m.sharedConnForHost(hostID, fingerprint, sshUser); sc != nil {
				sc.mu.Lock()
				client := sc.client
				sc.mu.Unlock()
				if client != nil && !client.Closed() {
					fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
					_, _ = client.Forget(fctx, proto.ForgetParams{
						Gateway:    m.gatewayID,
						CorralUser: corralUser,
						HostID:     strconv.FormatInt(hostID, 10),
					})
					cancel()
				}
			}
		}
		m.detachHost(hostID)
		return &DeleteCorraldOutcome{State: "skipped"}
	}

	if sshClient == nil {
		m.detachHost(hostID)
		if !hasLocalRow || ch.State == StateOff {
			return &DeleteCorraldOutcome{State: "skipped"}
		}
		return &DeleteCorraldOutcome{
			State:        "unreachable",
			UninstallCmd: DefaultUninstallCmd,
		}
	}

	// Always probe the host when remove_corrald=true and reachable, even if
	// local corrald_hosts is missing or off (Item 18).
	probe, err := m.probeHost(ctx, sshClient)
	if err != nil {
		m.detachHost(hostID)
		return &DeleteCorraldOutcome{
			State:        "unreachable",
			Error:        err.Error(),
			UninstallCmd: DefaultUninstallCmd,
		}
	}

	hasOnHost := probe.HasAnyOwnedFiles()
	if !hasOnHost {
		files := ReadHostStateFiles(ctx, sshClient, probe, "")
		hasOnHost = files.Install != nil || files.Meta != nil || len(files.Clients) > 0
	}
	if !hasOnHost {
		m.detachHost(hostID)
		return &DeleteCorraldOutcome{State: "skipped"}
	}

	// Close gateway connection to daemon before uninstalling; snapshot verified
	// group host IDs first so independent instances sharing (fp, sshUser) are
	// never reset by this uninstall.
	sc := m.sharedConnForHost(hostID, fingerprint, sshUser)
	groupHostIDs := m.sharedGroupHostIDs(sc, hostID)
	if sc != nil {
		m.closeSharedConn(sc, true)
	}
	m.detachHost(hostID)

	out := RunUninstallWithRetry(ctx, sshClient, m.Dist(), probe, newHexID(), m.busyRetry, nil)
	m.recordAccountRemoval(accountKey{Fingerprint: fingerprint, Username: sshUser})
	switch out.Result {
	case "removed":
		_ = m.store.CorraldResetHosts(ctx, groupHostIDs, "")
		return &DeleteCorraldOutcome{State: "removed"}
	case "partial":
		return &DeleteCorraldOutcome{State: "partial", Left: out.Left, UninstallCmd: DefaultUninstallCmd}
	case "stop_failed":
		return &DeleteCorraldOutcome{State: "stop_failed", PID: out.PID, Error: out.Detail, UninstallCmd: DefaultUninstallCmd}
	default:
		return &DeleteCorraldOutcome{State: "remove_pending", Error: out.Detail, UninstallCmd: DefaultUninstallCmd}
	}
}

// CleanupUserHosts handles corrald cleanup when a Corral user account is
// deleted or permanently disabled (NOT on password reset — Item 17).
// For each host owned by userID:
//   - Paused local peers count as users (Item 16).
//   - If remote user count cannot be determined, the helper daemon is preserved
//     and the result for that host is "not_cleaned" (Item 16).
//   - Only when no local peers (active or paused) AND confirmed zero remote
//     clients remain is the daemon uninstalled.
func (m *Manager) CleanupUserHosts(ctx context.Context, userID int64, corralUser string) map[int64]string {
	outcomes := make(map[int64]string)
	if m == nil {
		return outcomes
	}
	hosts, states, err := m.store.ListUserCorraldHosts(ctx, userID)
	if err != nil || len(hosts) == 0 {
		return outcomes
	}
	for i, h := range hosts {
		ch := states[i]
		fp := ch.BoundFingerprint
		sshUser := ch.BoundUsername
		if sshUser == "" {
			sshUser = h.Username
		}

		// Cancel any active install/update owned by this user on this host.
		m.cancelAndWaitOps(ctx, h.ID, accountKey{}, OpInstall, OpUpdate)

		// Paused peers still count as users who need the helper kept (Item 16).
		otherPeers := m.hasOtherPeersIncludingPaused(ctx, userID, fp, sshUser)

		// Check remote clients via live sharedConn first.
		remoteKnown := false
		remainingRemote := -1
		if sc := m.sharedConnForHost(h.ID, fp, sshUser); sc != nil {
			sc.mu.Lock()
			client := sc.client
			delete(sc.hostRefs, h.ID)
			sc.mu.Unlock()
			if client != nil && !client.Closed() {
				fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				if fres, ferr := client.Forget(fctx, proto.ForgetParams{
					Gateway:    m.gatewayID,
					CorralUser: corralUser,
					HostID:     strconv.FormatInt(h.ID, 10),
				}); ferr == nil && fres != nil {
					remoteKnown = true
					remainingRemote = fres.RemainingClients
				}
				cancel()
			}
		}

		if otherPeers || (remoteKnown && remainingRemote > 0) {
			m.detachHost(h.ID)
			outcomes[h.ID] = "kept_other_users"
			continue
		}

		// Acquire SSH to either check remote clients (if not yet known) and/or uninstall.
		sshClient, release, gotFP, gotUser, err := m.ssh.AcquireSSH(ctx, userID, h.ID)
		if err != nil || sshClient == nil {
			m.detachHost(h.ID)
			outcomes[h.ID] = "not_cleaned"
			continue
		}
		if fp != "" && (gotFP != fp || (sshUser != "" && gotUser != sshUser)) {
			release()
			m.detachHost(h.ID)
			outcomes[h.ID] = "not_cleaned"
			continue
		}

		// If remote users are still unknown, query daemon or clients.json over this SSH connection.
		if !remoteKnown {
			probe, perr := m.probeHost(ctx, sshClient)
			if perr == nil && probe != nil {
				files := ReadHostStateFiles(ctx, sshClient, probe, "")
				sock := probe.SocketPath
				if files.Meta != nil && files.Meta.SocketPath != "" {
					sock = files.Meta.SocketPath
				}
				if sock != "" {
					if tmpClient, derr := Dial(ctx, sshClient, sock, nil); derr == nil {
						_, herr := tmpClient.Hello(ctx, proto.HelloParams{
							Gateway:        m.gatewayID,
							GatewayVersion: m.gatewayVersion,
							ProtoMin:       m.protoMin,
							ProtoMax:       m.protoMax,
							Client:         proto.ClientIdentity{CorralUser: corralUser, HostID: strconv.FormatInt(h.ID, 10)},
						})
						if herr == nil {
							if fres, ferr := tmpClient.Forget(ctx, proto.ForgetParams{
								Gateway:    m.gatewayID,
								CorralUser: corralUser,
								HostID:     strconv.FormatInt(h.ID, 10),
							}); ferr == nil && fres != nil {
								remoteKnown = true
								remainingRemote = fres.RemainingClients
							}
						}
						_ = tmpClient.Close()
					}
				}
				// If daemon isn't running, fall back to clients.json on disk.
				if !remoteKnown && files.ClientsLoaded {
					otherRemote := 0
					hostIDStr := strconv.FormatInt(h.ID, 10)
					for _, rc := range files.Clients {
						if rc.Gateway == m.gatewayID && rc.CorralUser == corralUser && (rc.HostID == "" || rc.HostID == hostIDStr) {
							continue
						}
						otherRemote++
					}
					remoteKnown = true
					remainingRemote = otherRemote
				}
			}
		}

		if !remoteKnown {
			// Cannot confirm zero remote users -> preserve daemon! (Item 16)
			release()
			m.detachHost(h.ID)
			outcomes[h.ID] = "not_cleaned"
			continue
		}
		if remainingRemote > 0 {
			release()
			m.detachHost(h.ID)
			outcomes[h.ID] = "kept_other_users"
			continue
		}

		// Acquire per-account cleanup op lock, close our gateway connection
		// without unconditional shutdown, and execute host-side atomic
		// sole-gateway uninstall under .corrald-shared.lock so another gateway
		// joining concurrently can never have its daemon killed or deleted.
		acct := accountKey{Fingerprint: fp, Username: sshUser}
		var rop *runningOp
		if acct.valid() {
			var ok bool
			rop, ok = m.acquireCleanupOpLock(h.ID, acct)
			if !ok {
				release()
				m.detachHost(h.ID)
				outcomes[h.ID] = "not_cleaned"
				continue
			}
		}

		if sc := m.sharedConnForHost(h.ID, fp, sshUser); sc != nil {
			m.mu.Lock()
			if m.conns[sc.key] == sc {
				delete(m.conns, sc.key)
			}
			delete(m.hostConn, h.ID)
			m.mu.Unlock()
			m.closeSharedConn(sc, false)
		} else {
			m.detachHost(h.ID)
		}

		probe, perr := m.probeHost(ctx, sshClient)
		if perr != nil || probe == nil {
			if rop != nil {
				m.releaseCleanupOpLock(rop)
			}
			release()
			outcomes[h.ID] = "not_cleaned"
			continue
		}

		opID := newHexID()
		if rop != nil {
			opID = rop.opID
		}
		cleanupGroupIDs := m.sharedGroupHostIDs(m.sharedConnForHost(h.ID, fp, sshUser), h.ID)
		out := RunUninstallSoleGatewayWithRetry(ctx, sshClient, m.Dist(), probe, opID, m.gatewayID, m.busyRetry, nil)
		release()
		switch out.Result {
		case "removed":
			m.recordAccountRemoval(acct)
			if m.cfg.BeforeCleanupUserDBReset != nil {
				m.cfg.BeforeCleanupUserDBReset(h.ID)
			}
			_ = m.store.CorraldResetHostsIfIdle(ctx, cleanupGroupIDs, opID, "")
			outcomes[h.ID] = "removed"
		case "other_gateways":
			outcomes[h.ID] = "kept_other_users"
		default:
			outcomes[h.ID] = "not_cleaned"
		}
		// Keep per-account cleanup op lock held until AFTER the conditional DB
		// reset completes so a concurrent install on a peer host cannot start
		// and get clobbered between uninstall and DB reset.
		if rop != nil {
			m.releaseCleanupOpLock(rop)
		}
	}
	return outcomes
}

// --- Internal execution flows ---

func (m *Manager) runInstallOp(ctx context.Context, rop *runningOp, op *store.CorraldOp, ch *store.CorraldHost, dist *Dist, userID, hostID int64, corralUser string, waitPeer *runningOp, initialAcct accountKey) {
	if waitPeer != nil && initialAcct.valid() {
		if err := m.waitAndClaimInstallAccount(ctx, rop, initialAcct); err != nil {
			if m.isOpCancelled(rop) || errors.Is(err, context.Canceled) || m.AdminDisabled() {
				if m.AdminDisabled() {
					return // outer defer sets remove_pending + finishes op if host still installing
				}
				m.finishOpCancelled(op, ch)
				return
			}
			m.finishOpFail(op, ch, &OpFailure{Code: "other", Detail: err.Error()})
			return
		}
	}

	sshClient, release, fp, sshUser, err := m.ssh.AcquireSSH(ctx, userID, hostID)
	if err != nil {
		if m.isOpCancelled(rop) {
			m.finishOpCancelled(op, ch)
			return
		}
		m.finishOpFail(op, ch, &OpFailure{Code: "disconnected", Detail: err.Error()})
		return
	}
	own := newSSHOwnership(release)
	defer own.releaseIfOwned()

	// Record real SSH authentication for this host record so shared status is visible.
	if fp != "" && sshUser != "" {
		_ = m.store.RecordSSHVerified(ctx, hostID, fp, sshUser)
	}

	// If binding was unknown when StartInstall began, wait for any peer OpInstall
	// on the same account and claim account exclusivity instead of failing to off.
	acct := accountKey{Fingerprint: fp, Username: sshUser}
	if acct.valid() && !rop.acct.valid() {
		if err := m.waitAndClaimInstallAccount(ctx, rop, acct); err != nil {
			if m.isOpCancelled(rop) || errors.Is(err, context.Canceled) || m.AdminDisabled() {
				if m.AdminDisabled() {
					return
				}
				m.finishOpCancelled(op, ch)
				return
			}
			m.finishOpFail(op, ch, &OpFailure{Code: "other", Detail: err.Error()})
			return
		}
	}
	// Fix10 Item #3: Re-check per-account removal generation after binding is
	// known so an install queued before a completed account-level remove stops
	// cleanly (host off, op cancelled) instead of reinstalling.
	if acct.valid() && m.accountRemovedSince(acct, rop.startRemoveSeq) {
		m.finishOpCancelled(op, ch)
		return
	}
	if ch.BoundFingerprint == "" && fp != "" {
		ch.BoundFingerprint = fp
		ch.BoundUsername = sshUser
		ok, _ := m.store.UpdateCorraldHostIfOp(context.Background(), ch, op.ID, false)
		if !ok {
			op.State = OpCancelled
			_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
			return // superseded by remove
		}
	}

	// Fix9 Item #5: Before attaching or installing (especially after a queued
	// or late-binding wait), verify neither this host nor any peer on the same
	// account entered removal/remove_pending while we were waiting.
	if fresh, ferr := m.store.CorraldHostByID(context.Background(), hostID); ferr != nil || fresh.ActiveOpID != op.ID || fresh.State == StateRemoving || fresh.State == StateRemovePending {
		op.State = OpCancelled
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		return
	}
	if acct.valid() {
		if peers, perr := m.store.CorraldPeersByBinding(context.Background(), acct.Fingerprint, acct.Username); perr == nil {
			for _, p := range peers {
				if p.State == StateRemoving || p.State == StateRemovePending {
					m.finishOpCancelled(op, ch)
					return
				}
			}
		}
	}

	// Fast path for concurrent/subsequent peer host install on the same account:
	// if another host record already installed and attached a live sharedConn
	// on the exact same verified machine running Release >= dist.Release,
	// register this host on the live shared connection without disrupting the
	// peer or re-uploading.
	if acct.valid() && !m.AdminDisabled() && !m.isOpCancelled(rop) {
		if m.tryAttachInstallToLiveConn(ctx, rop, op, ch, dist, userID, hostID, corralUser, acct, sshClient) {
			return
		}
		if m.AdminDisabled() {
			return // outer defer sets remove_pending + finishes op
		}
		if m.isOpCancelled(rop) || ctx.Err() != nil {
			m.finishOpCancelled(op, ch)
			return
		}
	}

	m.runInstallWithSSH(ctx, rop, op, ch, dist, userID, hostID, corralUser, fp, sshUser, sshClient, own)
}

func (m *Manager) tryAttachInstallToLiveConn(ctx context.Context, rop *runningOp, op *store.CorraldOp, ch *store.CorraldHost, dist *Dist, userID, hostID int64, corralUser string, acct accountKey, sshClient *ssh.Client) bool {
	cand, sshTok := m.matchShareableCandidate(ctx, acct.Fingerprint, acct.Username, sshClient)
	if cand == nil {
		return false
	}
	sc := cand.sc
	key := cand.key
	client := cand.client
	hello := cand.hello
	sock := cand.sockPath
	mid := cand.machineID
	if client == nil || client.Closed() || hello == nil || hello.Release < dist.Release {
		return false
	}
	if !daemon.InstanceTokensEqual(sshTok, hello.InstanceToken) {
		return false
	}

	freshHello, err := client.Hello(ctx, proto.HelloParams{
		Gateway:        m.gatewayID,
		GatewayVersion: m.gatewayVersion,
		ProtoMin:       m.protoMin,
		ProtoMax:       m.protoMax,
		Client: proto.ClientIdentity{
			CorralUser: corralUser,
			HostID:     strconv.FormatInt(hostID, 10),
		},
	})
	if err != nil || freshHello == nil || freshHello.Release < dist.Release {
		return false
	}
	if !daemon.InstanceTokensEqual(sshTok, freshHello.InstanceToken) {
		return false
	}
	if m.cfg.AfterLiveAttachHello != nil {
		m.cfg.AfterLiveAttachHello(hostID)
	}

	forgetOnAbort := func() {
		fctx, fcancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer fcancel()
		_, _ = client.Forget(fctx, proto.ForgetParams{
			Gateway:    m.gatewayID,
			CorralUser: corralUser,
			HostID:     strconv.FormatInt(hostID, 10),
		})
	}

	var peerFiles []string
	if peers, perr := m.store.CorraldPeersByBinding(ctx, acct.Fingerprint, acct.Username); perr == nil {
		for _, p := range peers {
			if p.HostID != hostID {
				if pch, cerr := m.store.CorraldHostByID(ctx, p.HostID); cerr == nil && len(pch.Files) > 0 {
					peerFiles = slices.Clone(pch.Files)
					break
				}
			}
		}
	}

	// Fix9 Item #6: Re-check BOTH admin disable AND op cancellation/ctx before
	// committing running/done, and mark rop.step = "start" under m.mu so no
	// concurrent CancelInstall can be accepted once we commit.
	m.policyMu.RLock()
	if m.adminDisabled.Load() {
		m.policyMu.RUnlock()
		forgetOnAbort()
		return false
	}
	m.mu.Lock()
	tokenStillMatches := false
	if m.conns[key] == sc {
		sc.mu.Lock()
		tokenStillMatches = sc.client == client && daemon.InstanceTokensEqual(sshTok, sc.instanceToken)
		sc.mu.Unlock()
	}
	if m.closed || !tokenStillMatches || rop.cancelled || ctx.Err() != nil || m.acctRemovedSeq[acct] > rop.startRemoveSeq {
		m.mu.Unlock()
		m.policyMu.RUnlock()
		forgetOnAbort()
		return false
	}
	rop.step = "start"
	var prevSC *sharedConn
	if prevKey, hadPrev := m.hostConn[hostID]; hadPrev && prevKey != key {
		prevSC = m.conns[prevKey]
	}
	m.hostConn[hostID] = key
	m.mu.Unlock()

	sc.mu.Lock()
	sc.hello = freshHello
	sc.hostRefs[hostID] = &hostRef{HostID: hostID, OwnerID: userID, CorralUser: corralUser}
	sc.mu.Unlock()

	now := time.Now().Unix()
	ch.State = StateRunning
	ch.Version = freshHello.Version
	ch.Release = freshHello.Release
	if sock != "" {
		ch.SocketPath = sock
	}
	if mid != "" {
		ch.MachineID = mid
	}
	if len(peerFiles) > 0 {
		ch.Files = peerFiles
	}
	ch.LastOKAt = now
	ch.RestartCount = 0
	ch.LastError = ""
	op.State = OpDone
	op.Step = "start"
	op.ErrorCode = ""
	ok, _ := m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
	m.policyMu.RUnlock()
	if !ok {
		m.mu.Lock()
		if m.hostConn[hostID] == key {
			delete(m.hostConn, hostID)
		}
		m.mu.Unlock()
		sc.mu.Lock()
		delete(sc.hostRefs, hostID)
		sc.mu.Unlock()
		m.forgetCodexHostOnConn(sc, hostID, nil, false, false)
		forgetOnAbort()
		return false
	}
	if prevSC != nil && prevSC != sc {
		m.removeHostRefFromConn(hostID, prevSC)
	}
	// Fix9 Item #7: Reconcile agent.watch (including hostExtraLogs) just like
	// the normal connect path so browser watchers on this host receive events.
	m.scheduleWatchReconcile(sc)
	m.notifyCoverageForConn(sc)
	return true
}

func (m *Manager) runInstallWithSSH(ctx context.Context, rop *runningOp, op *store.CorraldOp, ch *store.CorraldHost, dist *Dist, userID, hostID int64, corralUser, fp, sshUser string, sshClient *ssh.Client, own *sshOwnership) {
	setStep := func(step string) {
		m.mu.Lock()
		rop.step = step
		m.mu.Unlock()
		op.Step = step
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
	}
	isCancelled := func() bool { return m.isOpCancelled(rop) }

	setStep("check")
	probe, err := m.probeHost(ctx, sshClient)
	if err != nil {
		if isCancelled() {
			m.finishOpCancelled(op, ch)
			return
		}
		m.finishOpFail(op, ch, &OpFailure{Code: "disconnected", Detail: err.Error()})
		return
	}
	bin, vfail := ValidateProbe(probe, dist)
	if vfail != nil {
		m.finishOpFail(op, ch, vfail)
		return
	}
	if isCancelled() {
		m.finishOpCancelled(op, ch)
		return
	}

	// Check existing installation on THIS machine (<mid>/install.json) before
	// staging/installing (C-4): a shared NFS symlink alone is NOT enough because
	// `corrald serve` requires this machine's own install.json. Only skip install
	// when this machine already has install.json with Release >= dist.Release.
	existingFiles := ReadHostStateFiles(ctx, sshClient, probe, "")
	if probe.HasSymlink && existingFiles.Install != nil {
		existingRel := existingFiles.Install.Release
		if existingFiles.Meta != nil && existingFiles.Meta.Release > existingRel {
			existingRel = existingFiles.Meta.Release
		}
		if existingRel > 0 && existingRel >= dist.Release {
			setStep("start")
			sock := probe.SocketPath
			if existingFiles.Meta != nil && existingFiles.Meta.SocketPath != "" {
				sock = existingFiles.Meta.SocketPath
			}
			ch.MachineID = probe.MachineID
			ch.SocketPath = sock
			if existingFiles.Install != nil && len(existingFiles.Install.Files) > 0 {
				ch.Files = existingFiles.Install.Files
			}
			if err := m.attachAndHello(ctx, userID, hostID, corralUser, fp, sshUser, sshClient, own, probe, sock, ch, op.ID); err != nil {
				if errors.Is(err, ErrAdminDisabled) {
					op.State = OpCancelled
					_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
					return
				}
				var rpcErr *proto.RPCError
				if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrProtoMismatch {
					op.State = OpFailed
					op.ErrorCode = proto.ErrProtoMismatch
					_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
					return
				}
				probe, cand, _, selErr := m.resolveStartBinary(ctx, sshClient, probe, hostID, fp, sshUser, ch, nil, StartSelectOptions{})
				if selErr != nil {
					m.finishOpFail(op, ch, &OpFailure{
						Code:          "start_failed",
						Detail:        selErr.Error(),
						MachineID:     probe.MachineID,
						OS:            probe.OS,
						Arch:          probe.Arch,
						KeepInstalled: true,
					})
					return
				}
				_, startedSock, serveFail := RunServeWithRetry(ctx, sshClient, cand.Path, m.gatewayID, probe.MachineID, probe.OS, probe.Arch, m.busyRetry)
				if serveFail != nil {
					m.finishOpFail(op, ch, serveFail)
					return
				}
				if startedSock != "" {
					sock = startedSock
					ch.SocketPath = sock
				}
				if err := m.attachAndHello(ctx, userID, hostID, corralUser, fp, sshUser, sshClient, own, probe, sock, ch, op.ID); err != nil {
					if errors.Is(err, ErrAdminDisabled) {
						op.State = OpCancelled
						_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
						return
					}
					if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrProtoMismatch {
						op.State = OpFailed
						op.ErrorCode = proto.ErrProtoMismatch
						_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
						return
					}
					m.finishOpFail(op, ch, &OpFailure{
						Code:          "start_failed",
						Detail:        err.Error(),
						MachineID:     probe.MachineID,
						OS:            probe.OS,
						Arch:          probe.Arch,
						KeepInstalled: true,
					})
					return
				}
			}
			op.State = OpDone
			op.ErrorCode = ""
			_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
			return
		}
	}

	_, sfail := StageAndInstallWithRetry(ctx, sshClient, dist, probe, bin, op.ID, m.gatewayID, corralUser, InstallOptions{}, m.busyRetry, setStep, isCancelled, m.cfg.VerifySHA256Hook)
	if sfail != nil {
		if sfail.Code == "cancelled" || isCancelled() {
			m.finishOpCancelled(op, ch)
			return
		}
		m.finishOpFail(op, ch, sfail)
		return
	}

	if m.cfg.BeforeInstallStart != nil {
		m.cfg.BeforeInstallStart(hostID, op.ID)
	}
	if isCancelled() {
		// Cancelled right before start: uninstall ONLY if confirmed sole gateway
		// under host-side locks; never delete another gateway's installation.
		if m.gatewayID != "" {
			out := RunUninstallSoleGatewayWithRetry(context.Background(), sshClient, m.Dist(), probe, op.ID, m.gatewayID, m.busyRetry, nil)
			switch out.Result {
			case "removed":
				m.finishOpCancelled(op, ch)
			case "other_gateways", "unsupported":
				op.State = OpCancelled
				op.ErrorCode = ""
				ch.State = StateStopped
				ch.LastError = ""
				_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
			default:
				op.State = OpCancelled
				op.ErrorCode = ""
				ch.State = StateRemovePending
				ch.LastError = ""
				_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
				m.markPendingCleanup()
			}
			return
		}
		op.State = OpCancelled
		op.ErrorCode = ""
		ch.State = StateStopped
		ch.LastError = ""
		_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
		return
	}

	// Step: start (no longer cancellable past this point).
	// Re-probe so SelectStartBinary observes the freshly installed symlink & version dirs.
	if m.AdminDisabled() {
		m.handleAdminDisabledWhileHoldingOp(context.Background(), userID, hostID, corralUser, fp, sshUser, sshClient, ch, op.ID)
		op.State = OpCancelled
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		return
	}
	setStep("start")
	freshProbe, cand, _, selErr := m.resolveStartBinary(ctx, sshClient, nil, hostID, fp, sshUser, ch, nil, StartSelectOptions{})
	if selErr != nil {
		ch.MachineID = probe.MachineID
		m.finishOpFail(op, ch, &OpFailure{
			Code:          "start_failed",
			Detail:        selErr.Error(),
			MachineID:     probe.MachineID,
			OS:            probe.OS,
			Arch:          probe.Arch,
			KeepInstalled: true,
		})
		return
	}
	if freshProbe != nil {
		probe = freshProbe
	}
	if m.AdminDisabled() {
		m.handleAdminDisabledWhileHoldingOp(context.Background(), userID, hostID, corralUser, fp, sshUser, sshClient, ch, op.ID)
		op.State = OpCancelled
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		return
	}
	_, sock, serveFail := RunServeWithRetry(ctx, sshClient, cand.Path, m.gatewayID, probe.MachineID, probe.OS, probe.Arch, m.busyRetry)
	if serveFail != nil {
		ch.MachineID = probe.MachineID
		m.finishOpFail(op, ch, serveFail)
		return
	}
	if m.cfg.AfterInstallServe != nil {
		m.cfg.AfterInstallServe(hostID, op.ID)
	}
	if m.AdminDisabled() {
		m.handleAdminDisabledWhileHoldingOp(context.Background(), userID, hostID, corralUser, fp, sshUser, sshClient, ch, op.ID)
		op.State = OpCancelled
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		return
	}
	if sock == "" {
		sock = probe.SocketPath
	}

	ch.MachineID = probe.MachineID
	ch.SocketPath = sock

	files := ReadHostStateFiles(ctx, sshClient, probe, op.ID)
	if files.Install != nil && len(files.Install.Files) > 0 {
		ch.Files = files.Install.Files
	}

	if err := m.attachAndHello(ctx, userID, hostID, corralUser, fp, sshUser, sshClient, own, probe, sock, ch, op.ID); err != nil {
		if errors.Is(err, ErrAdminDisabled) {
			op.State = OpCancelled
			_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
			return
		}
		var rpcErr *proto.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrProtoMismatch {
			op.State = OpFailed
			op.ErrorCode = proto.ErrProtoMismatch
			_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
			return
		}
		m.finishOpFail(op, ch, &OpFailure{
			Code:          "start_failed",
			Detail:        err.Error(),
			MachineID:     probe.MachineID,
			OS:            probe.OS,
			Arch:          probe.Arch,
			KeepInstalled: true,
		})
		return
	}

	op.State = OpDone
	op.ErrorCode = ""
	_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
}

func (m *Manager) runRemoveOp(ctx context.Context, rop *runningOp, op *store.CorraldOp, ch *store.CorraldHost, userID, hostID int64) {
	setStep := func(step string) {
		m.mu.Lock()
		rop.step = step
		m.mu.Unlock()
		op.Step = step
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
	}

	sshClient, release, fp, sshUser, err := m.ssh.AcquireSSH(ctx, userID, hostID)
	if err != nil {
		m.markRemovePending(op, ch, err.Error())
		return
	}
	defer release()
	if fp == "" {
		fp = ch.BoundFingerprint
	}
	if sshUser == "" {
		sshUser = ch.BoundUsername
	}
	// Fix16 Item #2: Never refuse an explicit remove due to a stale
	// pending_remove_account; compare the op's own account and the row's
	// current binding against the acquired SSH identity (fp, sshUser).
	bindingMismatch := fp == "" || sshUser == "" ||
		(op.AccountKey != "" && store.CorraldAccountKey(fp, sshUser) != op.AccountKey) ||
		((ch.BoundFingerprint != "" || ch.BoundUsername != "" || ch.BoundGateway != "") &&
			!CheckBinding(toSnapshot(ch), fp, sshUser, m.gatewayID))
	if bindingMismatch {
		op.State = OpFailed
		op.ErrorCode = "binding_changed"
		op.Detail = encodeOpDetail(opDetailPayload{Message: "host binding changed; removal aborted to protect new host"})
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		m.dropPendingRemoveOnBindingChange(context.Background(), hostID, ch)
		return
	}

	// Close any active gateway connection to the daemon before uninstalling;
	// snapshot verified group host IDs first so independent instances with the
	// same (fp, sshUser) are never reset to off.
	sc := m.sharedConnForHost(hostID, fp, sshUser)
	groupHostIDs := m.sharedGroupHostIDs(sc, hostID)
	if sc != nil {
		m.closeSharedConn(sc, true)
	}
	m.detachHost(hostID)

	probe, err := m.probeHost(ctx, sshClient)
	if err != nil {
		m.markRemovePending(op, ch, err.Error())
		return
	}

	out := RunUninstallWithRetry(ctx, sshClient, m.Dist(), probe, op.ID, m.busyRetry, setStep)
	m.recordAccountRemoval(accountKey{Fingerprint: fp, Username: sshUser})
	switch out.Result {
	case "removed":
		_ = m.store.CorraldResetHosts(context.Background(), groupHostIDs, op.ID)
		ch.State = StateOff
		ch.Version = ""
		ch.Release = 0
		ch.SocketPath = ""
		ch.Files = []string{}
		ch.PausedUsers = []int64{}
		ch.FailedReleases = []int64{}
		ch.PendingRemoveAccount = ""
		ch.LastError = ""
		ch.RestartCount = 0
		ch.UpdatedFromVer = ""
		ch.UpdatedFromRel = 0
		ch.UpdatedFromTarget = ""
		ch.UpdateTargetVer = ""
		ch.UpdateTargetRel = 0
		ch.UpdateReadyAt = 0
		ch.UpdateCrashCount = 0
		op.State = OpDone
		op.ErrorCode = ""
		op.Detail = encodeOpDetail(opDetailPayload{Result: "removed"})
		_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
		for _, gid := range groupHostIDs {
			_ = m.store.ClearCorraldAutoAddedScopes(context.Background(), gid)
		}
	case "partial":
		fail := &OpFailure{Code: "partial", Left: out.Left}
		ch.State = StateError
		ch.PendingRemoveAccount = ""
		ch.LastError = encodeLastError(fail)
		op.State = OpFailed
		op.ErrorCode = "partial"
		op.Detail = encodeOpDetail(opDetailPayload{Result: "partial", Left: out.Left})
		_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
	case "stop_failed":
		fail := &OpFailure{Code: "stop_failed", PID: out.PID, Detail: out.Detail}
		ch.State = StateError
		ch.PendingRemoveAccount = ""
		ch.LastError = encodeLastError(fail)
		op.State = OpFailed
		op.ErrorCode = "stop_failed"
		op.Detail = encodeOpDetail(opDetailPayload{Result: "stop_failed", PID: out.PID, Message: out.Detail})
		_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
	default:
		m.markRemovePending(op, ch, out.Detail)
	}
}

func (m *Manager) markRemovePending(op *store.CorraldOp, ch *store.CorraldHost, reason string) {
	ch.State = StateRemovePending
	if op != nil && op.AccountKey != "" {
		ch.PendingRemoveAccount = op.AccountKey
	} else if ch.PendingRemoveAccount == "" {
		ch.PendingRemoveAccount = store.CorraldAccountKey(ch.BoundFingerprint, ch.BoundUsername)
	}
	ch.LastError = ""
	op.State = OpUnknown
	op.ErrorCode = ""
	op.Detail = encodeOpDetail(opDetailPayload{Result: "pending", Message: reason})
	_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
}

func (m *Manager) launchUpdateOp(ctx context.Context, userID, hostID int64, corralUser, fp, sshUser string, ch *store.CorraldHost, dist *Dist, manifestJSON string, replace bool) (*OpView, error) {
	return m.launchUpdateOpChecked(ctx, userID, hostID, corralUser, fp, sshUser, ch, dist, manifestJSON, "", 0, replace)
}

func (m *Manager) launchUpdateOpChecked(ctx context.Context, userID, hostID int64, corralUser, fp, sshUser string, ch *store.CorraldHost, dist *Dist, manifestJSON, expectedManifestJSON string, rejectPausedUserID int64, replace bool) (*OpView, error) {
	if fp == "" {
		fp = ch.BoundFingerprint
	}
	if sshUser == "" {
		sshUser = ch.BoundUsername
	}
	acct := accountKey{Fingerprint: fp, Username: sshUser}

	opID := newHexID()
	op := &store.CorraldOp{
		ID:         opID,
		HostID:     hostID,
		AccountKey: store.CorraldAccountKey(fp, sshUser),
		Kind:       OpUpdate,
		State:      OpRunning,
		Step:       "upload",
		CreatedBy:  userID,
	}

	opCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	rop := &runningOp{opID: opID, hostID: hostID, acct: acct, kind: OpUpdate, step: "upload", cancel: cancel, done: make(chan struct{})}
	if err := m.registerRunningOp(rop); err != nil {
		cancel()
		return nil, err
	}
	if err := m.store.CreateCorraldOp(ctx, op, false); err != nil {
		m.clearRunningOp(rop)
		close(rop.done)
		cancel()
		return nil, err
	}

	claimed, err := m.store.ClaimCorraldHostOpChecked(ctx, hostID, opID, StateUpdating, manifestJSON, expectedManifestJSON, rejectPausedUserID)
	if err != nil || !claimed {
		op.State = OpCancelled
		if err != nil {
			op.State = OpFailed
			op.ErrorCode = "other"
		}
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		m.clearRunningOp(rop)
		close(rop.done)
		cancel()
		if err != nil {
			return nil, err
		}
		if fresh, ferr := m.store.CorraldHostByID(context.Background(), hostID); ferr == nil {
			if expectedManifestJSON != "" && fresh.ManifestJSON != expectedManifestJSON {
				return nil, ErrManifestChanged
			}
			if fresh.ActiveOpID != "" {
				return nil, store.ErrOpInProgress
			}
		}
		return nil, ErrInvalidState
	}
	// Only consume any pending cold-start consent AFTER the operation is claimed.
	m.setColdStartPending(hostID, nil)
	ch.State = StateUpdating
	ch.ActiveOpID = opID
	ch.LastError = ""
	if manifestJSON != "" {
		ch.ManifestJSON = manifestJSON
	}

	view := m.toOpView(op)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		defer close(rop.done)
		defer m.clearRunningOp(rop)
		defer func() {
			if m.AdminDisabled() {
				op.State = OpCancelled
				if ok, _ := m.store.ReleaseCorraldHostOpAndFinish(context.Background(), hostID, op, StateRemovePending); ok {
					m.markPendingCleanup()
				}
				// Fix8 Item #2: Always finalize the corrald_ops row by op.ID even
				// when runUpdateOp's exit cleanup already cleared active_op_id on
				// corrald_hosts, so idx_corrald_ops_active_* never blocks future ops.
				_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
				return
			}
			op.State = OpFailed
			if op.ErrorCode == "" {
				op.ErrorCode = "other"
			}
			_, _ = m.store.ReleaseCorraldHostOpAndFinish(context.Background(), hostID, op, StateRunning)
			_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		}()
		m.runUpdateOp(opCtx, rop, op, ch, dist, userID, hostID, corralUser, replace)
	}()

	return view, nil
}

func (m *Manager) runUpdateOp(ctx context.Context, rop *runningOp, op *store.CorraldOp, ch *store.CorraldHost, dist *Dist, userID, hostID int64, corralUser string, replace bool) {
	setStep := func(step string) {
		m.mu.Lock()
		rop.step = step
		m.mu.Unlock()
		op.Step = step
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
	}
	isCancelled := func() bool { return m.isOpCancelled(rop) || m.AdminDisabled() }

	prevVer := ch.Version
	prevRel := ch.Release

	sshClient, release, fp, sshUser, err := m.ssh.AcquireSSH(ctx, userID, hostID)
	if err != nil {
		if isCancelled() {
			return
		}
		m.finishUpdateFailKeepPrev(op, ch, prevVer, prevRel, dist.Version, err.Error())
		return
	}
	own := newSSHOwnership(release)
	defer own.releaseIfOwned()
	// Fix15 Item #2: Never run update/replace against a machine whose identity
	// differs from the row's binding or op.AccountKey.
	if !CheckBinding(toSnapshot(ch), fp, sshUser, m.gatewayID) ||
		(op.AccountKey != "" && fp != "" && sshUser != "" && store.CorraldAccountKey(fp, sshUser) != op.AccountKey) {
		op.State = OpFailed
		op.ErrorCode = "binding_changed"
		op.Detail = encodeOpDetail(opDetailPayload{Message: "host binding changed; update aborted"})
		_, _ = m.store.ReleaseCorraldHostOpAndFinish(context.Background(), hostID, op, "")
		m.markRebindIfMismatch(context.Background(), hostID, ch.BoundFingerprint, ch.BoundUsername, ch.BoundGateway, fp, sshUser, true, "update")
		return
	}
	// Item #2: If admin disabled corrald during an in-flight update and this
	// update op still owns the host row, run safe sole-gateway cleanup while we
	// still hold the account op lock and live SSH (fallback in StartUpdate's
	// outer defer records remove_pending if cleanup could not complete).
	defer func() {
		if m.AdminDisabled() {
			if fresh, ferr := m.store.CorraldHostByID(context.Background(), hostID); ferr == nil && fresh.ActiveOpID == op.ID {
				m.handleAdminDisabledWhileHoldingOp(context.Background(), userID, hostID, corralUser, fp, sshUser, sshClient, ch, op.ID)
			}
		}
	}()

	probe, err := m.probeHost(ctx, sshClient)
	if err != nil {
		if isCancelled() {
			return
		}
		m.finishUpdateFailKeepPrev(op, ch, prevVer, prevRel, dist.Version, err.Error())
		return
	}
	bin, vfail := ValidateProbe(probe, dist)
	if vfail != nil {
		if isCancelled() {
			return
		}
		m.finishUpdateFailKeepPrev(op, ch, prevVer, prevRel, dist.Version, vfail.Error())
		return
	}

	if m.cfg.BeforeUpdateStage != nil {
		m.cfg.BeforeUpdateStage(hostID, op.ID)
	}
	if isCancelled() {
		return
	}

	// Replace mode (from incompatible state or explicit gateway replacement):
	// stop current daemon, install with --replace so the shared symlink switches
	// even to a lower release, then start.
	if replace {
		if sc := m.sharedConnForHost(hostID, fp, sshUser); sc != nil {
			m.closeSharedConn(sc, true)
		}
		_, _ = runSSH(ctx, sshClient, StopCommand(probe.CurrentBin), 4096, sshx.ExecOptions{})
		_, sfail := StageAndInstallWithRetry(ctx, sshClient, dist, probe, bin, op.ID, m.gatewayID, corralUser, InstallOptions{Replace: true}, m.busyRetry, setStep, isCancelled, m.cfg.VerifySHA256Hook)
		if sfail != nil {
			if isCancelled() {
				return
			}
			ch.State = StateError
			ch.LastError = encodeLastError(sfail)
			op.State = OpFailed
			op.ErrorCode = sfail.Code
			op.Detail = encodeOpDetail(opDetailPayload{Message: sfail.Detail, Left: sfail.Left})
			_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
			return
		}
		setStep("handoff")
		freshProbe, cand, _, selErr := m.resolveStartBinary(ctx, sshClient, nil, hostID, fp, sshUser, ch, nil, StartSelectOptions{
			Rollback:        true,
			PreferredTarget: fmt.Sprintf("corrald-%s-%d/corrald", dist.Version, dist.Release),
		})
		if selErr != nil {
			if isCancelled() {
				return
			}
			ch.State = StateError
			ch.LastError = encodeLastError(&OpFailure{Code: "start_failed", Detail: selErr.Error(), MachineID: probe.MachineID})
			op.State = OpFailed
			op.ErrorCode = "start_failed"
			_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
			return
		}
		if freshProbe != nil {
			probe = freshProbe
		}
		// Review #4: Verify the target-arch binary's live manifest on the host
		// before cold-starting it for an update.
		if candManifest, notInst, merr := m.readBinaryManifest(ctx, sshClient, cand.Path); merr == nil && !notInst && candManifest.Schema > 0 {
			if extra := proto.ScopeGrew(dist.Manifest, candManifest); len(extra) > 0 {
				m.finishUpdateFailError(op, ch, dist.Version, probe.MachineID,
					fmt.Sprintf("installed binary manifest exceeds dist manifest: %s", strings.Join(extra, ", ")))
				return
			}
		}
		if isCancelled() {
			return
		}
		_, sock, serveFail := RunServeWithRetry(ctx, sshClient, cand.Path, m.gatewayID, probe.MachineID, probe.OS, probe.Arch, m.busyRetry)
		if serveFail != nil {
			if isCancelled() {
				return
			}
			ch.State = StateError
			ch.LastError = encodeLastError(serveFail)
			op.State = OpFailed
			op.ErrorCode = serveFail.Code
			_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
			return
		}
		if isCancelled() {
			if m.AdminDisabled() {
				m.handleAdminDisabledOnConnect(context.Background(), userID, hostID, corralUser, fp, sshUser, sshClient, ch)
			}
			return
		}
		setStep("verify")
		if sock == "" {
			sock = probe.SocketPath
		}
		if err := m.attachAndHello(ctx, userID, hostID, corralUser, fp, sshUser, sshClient, own, probe, sock, ch, op.ID); err != nil {
			if isCancelled() || errors.Is(err, ErrAdminDisabled) {
				return
			}
			ch.State = StateError
			ch.LastError = encodeLastError(&OpFailure{Code: "start_failed", Detail: err.Error()})
			op.State = OpFailed
			op.ErrorCode = "start_failed"
			_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
			return
		}
		op.State = OpDone
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		return
	}

	// Normal update path: determine whether a live daemon is connected.
	// C-2: Never manipulate the shared symlink directly from the gateway;
	// cold-start upgrade uses `corrald install` (no --upgrade, which holds
	// SharedLock and enforces no-downgrade) + `corrald serve`.
	sc := m.sharedConnForHost(hostID, fp, sshUser)
	var client *Client
	if sc != nil {
		sc.mu.Lock()
		client = sc.client
		sc.mu.Unlock()
	}

	runColdStartUpgrade := func() {
		_, sfail := StageAndInstallWithRetry(ctx, sshClient, dist, probe, bin, op.ID, m.gatewayID, corralUser, InstallOptions{}, m.busyRetry, setStep, isCancelled, m.cfg.VerifySHA256Hook)
		if sfail != nil {
			if sfail.Code == "cancelled" || isCancelled() {
				return
			}
			m.finishUpdateFailError(op, ch, dist.Version, probe.MachineID, sfail.Error())
			return
		}
		if isCancelled() {
			return
		}
		setStep("handoff")
		// Re-probe after install so SelectStartBinary inspects the actual
		// shared symlink target (e.g. an NFS peer's higher R3) and failed.json,
		// and returns an immutable versioned binary path (never the symlink).
		freshProbe, cand, _, selErr := m.resolveStartBinary(ctx, sshClient, nil, hostID, fp, sshUser, ch, sc, StartSelectOptions{})
		if selErr != nil {
			m.finishUpdateFailError(op, ch, dist.Version, probe.MachineID, selErr.Error())
			return
		}
		if freshProbe != nil {
			probe = freshProbe
		}
		// Review #4: Verify the target-arch binary's live manifest on the host
		// before cold-starting it for an update.
		if candManifest, notInst, merr := m.readBinaryManifest(ctx, sshClient, cand.Path); merr == nil && !notInst && candManifest.Schema > 0 {
			if extra := proto.ScopeGrew(dist.Manifest, candManifest); len(extra) > 0 {
				m.finishUpdateFailError(op, ch, dist.Version, probe.MachineID,
					fmt.Sprintf("installed binary manifest exceeds dist manifest: %s", strings.Join(extra, ", ")))
				return
			}
		}
		attemptedVer := cand.Version
		if attemptedVer == "" {
			attemptedVer = dist.Version
		}
		tryColdRollback := func(primaryErr string, failedRel int64, stopRunning bool) {
			_, rbCand, _, rberr := m.resolveStartBinary(ctx, sshClient, probe, hostID, fp, sshUser, ch, sc, StartSelectOptions{
				Rollback:     true,
				BelowRelease: failedRel,
			})
			if rberr != nil || rbCand.Path == "" {
				m.finishUpdateFailError(op, ch, attemptedVer, probe.MachineID, fmt.Sprintf("%s; rollback unavailable: %v", primaryErr, rberr))
				return
			}
			// Review #5: Check rollback candidate's manifest scope BEFORE starting it.
			if allowed, cerr := m.checkColdStartCandidateScope(ctx, sshClient, sc, hostID, fp, sshUser, rbCand); !allowed {
				detail := "rollback candidate requires permission consent"
				if cerr != nil {
					detail = cerr.Error()
				}
				m.finishUpdateFailError(op, ch, attemptedVer, probe.MachineID, fmt.Sprintf("%s; %s", primaryErr, detail))
				return
			}
			// Fix5 #3: When a running incompatible daemon is still holding the
			// socket/lock (e.g. hello returned proto_mismatch), stop it first
			// (verified via meta.json PID + start_time in `corrald stop`) before
			// launching the rollback binary.
			if stopRunning {
				stopRes, stopErr := runSSH(ctx, sshClient, StopCommand(rbCand.Path), 4096, sshx.ExecOptions{})
				sf := ParseKeyValues(stopRes.Out)
				if sf["error"] == "stop_failed" || (stopErr != nil && sf["result"] != "ok") {
					detail := firstNonEmpty(sf["detail"], sf["error"], errStr(stopErr))
					m.finishUpdateFailError(op, ch, attemptedVer, probe.MachineID, fmt.Sprintf("%s; stop incompatible daemon failed: %s", primaryErr, detail))
					return
				}
			}
			_, rbSock, rbFail := RunServeWithRetry(ctx, sshClient, rbCand.Path, m.gatewayID, probe.MachineID, probe.OS, probe.Arch, m.busyRetry)
			if rbFail != nil {
				m.finishUpdateFailError(op, ch, attemptedVer, probe.MachineID, fmt.Sprintf("%s; rollback serve failed: %s", primaryErr, rbFail.Error()))
				return
			}
			if rbSock == "" {
				rbSock = probe.SocketPath
			}
			// Only transition to StateRunning if we genuinely connect and complete
			// hello on the rolled-back daemon; otherwise enter StateError so Retry works.
			if aerr := m.attachAndHello(ctx, userID, hostID, corralUser, fp, sshUser, sshClient, own, probe, rbSock, ch, ""); aerr != nil {
				m.finishUpdateFailError(op, ch, attemptedVer, probe.MachineID, fmt.Sprintf("%s; rollback connect failed: %v", primaryErr, aerr))
				return
			}
			rbVer, rbRel := prevVer, prevRel
			if curSC := m.sharedConnForHost(hostID, fp, sshUser); curSC != nil {
				curSC.mu.Lock()
				if curSC.hello != nil && curSC.hello.Release > 0 {
					rbVer = curSC.hello.Version
					rbRel = curSC.hello.Release
				}
				curSC.mu.Unlock()
			}
			m.finishUpdateFailKeepPrev(op, ch, rbVer, rbRel, attemptedVer, primaryErr)
		}

		if isCancelled() {
			return
		}
		// Inspect the selected binary's manifest BEFORE starting it (e.g. a
		// higher release installed by another gateway): if any host in the
		// sharing group has a high-risk delta, do NOT start it.
		if allowed, cerr := m.checkColdStartCandidateScope(ctx, sshClient, sc, hostID, fp, sshUser, cand); !allowed {
			if cerr != nil {
				m.finishUpdateFailError(op, ch, attemptedVer, probe.MachineID, cerr.Error())
				return
			}
			op.State = OpCancelled
			op.ErrorCode = ""
			_, _ = m.store.ReleaseCorraldHostOpAndFinish(context.Background(), hostID, op, StateStopped)
			return
		}
		_, sock, serveFail := RunServeWithRetry(ctx, sshClient, cand.Path, m.gatewayID, probe.MachineID, probe.OS, probe.Arch, m.busyRetry)
		if serveFail != nil {
			// B-4: Attribute failure to the ACTUAL started release (cand.Release),
			// NEVER dist.Release when another NFS machine held a higher release!
			if serveFail.Code != proto.ErrBusy && serveFail.Code != "disconnected" && serveFail.Code != proto.ErrRemoving {
				if cand.Release > 0 {
					_ = m.recordFailedOnHost(ctx, sshClient, sc, probe.Home, probe.UIDInt64(), probe.FailedJSON, cand.Release, serveFail.Error())
					_ = m.store.RecordCorraldFailedReleasesForHosts(context.Background(), m.sharedGroupHostIDs(sc, hostID), []int64{cand.Release})
					ch.FailedReleases = mergeReleaseLists(ch.FailedReleases, []int64{cand.Release})
					if sc != nil {
						sc.mu.Lock()
						sc.addFailedReleasesLocked([]int64{cand.Release})
						sc.mu.Unlock()
					}
				}
			}
			tryColdRollback(serveFail.Error(), cand.Release, false)
			return
		}
		if isCancelled() {
			if m.AdminDisabled() {
				m.handleAdminDisabledOnConnect(context.Background(), userID, hostID, corralUser, fp, sshUser, sshClient, ch)
			}
			return
		}
		setStep("verify")
		if sock == "" {
			sock = probe.SocketPath
		}
		if err := m.attachAndHello(ctx, userID, hostID, corralUser, fp, sshUser, sshClient, own, probe, sock, ch, op.ID); err != nil {
			if errors.Is(err, ErrAdminDisabled) || isCancelled() {
				return
			}
			tryColdRollback(err.Error(), cand.Release, true)
			return
		}
		// Arm crash-loop rollback window using ONLY the actual running hello
		// version/release and window start time (rollback target is computed
		// dynamically at rollback time by SelectStartBinary).
		oldManifestJSON := ch.ManifestJSON
		var coldActualVer string
		var coldActualRel int64
		var coldHello *proto.HelloResult
		curSC := m.sharedConnForHost(hostID, fp, sshUser)
		if curSC != nil {
			curSC.mu.Lock()
			newHello := curSC.hello
			curSC.mu.Unlock()
			if newHello != nil {
				coldHello = newHello
				coldActualVer = newHello.Version
				coldActualRel = newHello.Release
				readyTime := time.Now()
				win := computePostUpdateCrashWindow(readyTime.Unix(), newHello.Version, newHello.Release, prevRel)
				if win.ReadyAt > 0 {
					curSC.mu.Lock()
					curSC.updatedAt = readyTime
					curSC.updateTargetVer = win.TargetVer
					curSC.updateTargetRel = win.TargetRel
					curSC.updateCrashCount = 0
					curSC.prevVersion = ""
					curSC.prevRelease = 0
					curSC.prevRelTarget = ""
					curSC.mu.Unlock()
					_ = m.store.UpdateCorraldCrashWindowForHosts(
						context.Background(), m.sharedGroupHostIDs(curSC, hostID),
						win.ReadyAt, win.TargetVer, win.TargetRel, "", 0, "", 0,
					)
				}
			}
		}
		m.setColdStartPending(hostID, nil)
		op.State = OpDone
		if updated, _ := m.store.UpdateCorraldOpIfActive(context.Background(), op); updated {
			if coldActualVer == "" {
				coldActualVer = dist.Version
				coldActualRel = dist.Release
			}
			var autoAdded []string
			// Always compute auto-extension strictly from the manifest the daemon
			// really runs (coldHello.Manifest), unioned onto oldConsented (never
			// lowering budgets or using Dist.Manifest).
			if coldHello != nil && coldHello.Manifest.Schema > 0 {
				if oldConsented, hasOld := parseManifestJSON(oldManifestJSON); hasOld {
					if nextManifest, diff := proto.ExtendManifestWithLowRisk(oldConsented, coldHello.Manifest); len(diff) > 0 {
						if mb, merr := proto.MarshalManifest(nextManifest); merr == nil {
							_, hostName, _ := m.store.HostMeta(context.Background(), hostID)
							casOK, _ := m.store.ApplyCorraldAutoScopeExtension(context.Background(), store.CorraldAutoScopeExtendParams{
								HostID:               hostID,
								HostName:             hostName,
								ExpectedManifestJSON: oldManifestJSON,
								NextManifestJSON:     string(mb),
								BoundFingerprint:     ch.BoundFingerprint,
								BoundUsername:        ch.BoundUsername,
								BoundGateway:         ch.BoundGateway,
								FromVersion:          prevVer,
								ToVersion:            coldActualVer,
								Added:                diff,
							})
							if casOK {
								ch.ManifestJSON = string(mb)
								autoAdded = diff
							}
						}
					}
				}
				m.postAutoScopeNotifyAndSyncPeers(curSC, hostID, prevVer, coldActualVer, coldActualRel, coldHello.Manifest, autoAdded, true)
			} else {
				m.recordUpdateNotices(curSC, hostID, prevVer, coldActualVer, coldActualRel, true, nil)
			}
		}
	}

	if client == nil || client.Closed() {
		runColdStartUpgrade()
		return
	}

	// Live daemon present: stage & install with --upgrade (symlink untouched until v2 READY).
	installedBin, sfail := StageAndInstallWithRetry(ctx, sshClient, dist, probe, bin, op.ID, m.gatewayID, corralUser, InstallOptions{Upgrade: true}, m.busyRetry, setStep, isCancelled, m.cfg.VerifySHA256Hook)
	if sfail != nil {
		if sfail.Code == "cancelled" || isCancelled() {
			return
		}
		m.finishUpdateFailKeepPrev(op, ch, prevVer, prevRel, dist.Version, sfail.Error())
		return
	}

	if isCancelled() {
		return
	}

	// Review #4: Verify the installed target-arch binary's live manifest on the
	// remote host before handoff so a mixed cross-arch dist package can never
	// hand off to a binary exceeding dist.Manifest.
	if installedManifest, notInst, merr := m.readBinaryManifest(ctx, sshClient, installedBin); merr == nil && !notInst && installedManifest.Schema > 0 {
		if extra := proto.ScopeGrew(dist.Manifest, installedManifest); len(extra) > 0 {
			m.finishUpdateFailKeepPrev(op, ch, prevVer, prevRel, dist.Version,
				fmt.Sprintf("installed binary manifest exceeds dist manifest: %s", strings.Join(extra, ", ")))
			return
		}
	}

	setStep("handoff")
	if sc != nil {
		sc.mu.Lock()
		sc.updating = true
		client = sc.client
		sc.mu.Unlock()
		defer func() {
			var triggerRecovery bool
			m.mutateWatchState(sc, nil, func() {
				sc.updating = false
				if sc.client == nil || sc.client.Closed() {
					sc.clearWatchStateLocked()
					if !sc.intentionalClose && !sc.reconnecting && !sc.recovering && len(sc.hostRefs) > 0 {
						triggerRecovery = true
					}
				}
			})
			if triggerRecovery {
				m.wg.Add(1)
				go func() {
					defer m.wg.Done()
					m.handleUnexpectedDisconnect(sc)
				}()
			}
		}()
	}

	if client == nil || client.Closed() {
		// Daemon exited between staging and handoff; run cold-start install + serve.
		runColdStartUpgrade()
		return
	}

	// Execute zero-gap daemon.handoff on the live daemon.
	// C-7: Use timeout > daemon's 60s lifecycle lock wait (default 75s).
	// C-6: On busy / handoff_in_progress / closed-conn, wait and reconnect
	// FIRST before retrying so we never keep hitting an exited old daemon, and
	// if another gateway already completed the upgrade, accept it cleanly.
	iv, maxRetries := m.busyRetry.effective()
	var herr error
	alreadyAtTarget := false
	for attempt := 0; ; attempt++ {
		hctx, hcancel := context.WithTimeout(ctx, m.handoffTimeout)
		_, herr = client.Handoff(hctx, proto.HandoffParams{
			Path:    installedBin,
			SHA256:  bin.SHA256,
			Release: dist.Release,
		})
		hcancel()
		if herr == nil {
			break
		}
		var rpcErr *proto.RPCError
		isRPC := errors.As(herr, &rpcErr)
		if isRPC && (rpcErr.Code == proto.ErrHandoffFailed || rpcErr.Code == proto.ErrRollbackFailed) {
			break // explicit handoff/rollback failure: do not retry
		}
		isRetryable := (isRPC && (rpcErr.Code == proto.ErrBusy || rpcErr.Code == proto.ErrHandoffInProgress)) ||
			errors.Is(herr, ErrClientClosed) || errors.Is(herr, io.EOF)
		if isRetryable && attempt < maxRetries {
			if !waitBusyRetry(ctx, iv, isCancelled) {
				break
			}
			// Reconnect before retrying to attach to any newly handed-off daemon.
			if rerr := m.reconnectSharedConnForHost(ctx, sc, sshClient, own, hostID); rerr == nil {
				sc.mu.Lock()
				newCl := sc.client
				newH := sc.hello
				sc.mu.Unlock()
				if newH != nil && newH.Release >= dist.Release {
					alreadyAtTarget = true
					herr = nil
					break
				}
				if newCl != nil && !newCl.Closed() {
					client = newCl
				}
			}
			continue
		}
		break
	}
	if herr != nil {
		if isCancelled() {
			return
		}
		// C-7: ONLY explicit handoff_failed / rollback_failed blacklist the release
		// in failed.json. Timeouts, disconnects, and busy errors NEVER blacklist.
		var rpcErr *proto.RPCError
		isExplicitHandoffFail := errors.As(herr, &rpcErr) && (rpcErr.Code == proto.ErrHandoffFailed || rpcErr.Code == proto.ErrRollbackFailed)
		if isExplicitHandoffFail {
			_ = m.recordFailedOnHost(ctx, sshClient, sc, probe.Home, probe.UIDInt64(), probe.FailedJSON, dist.Release, herr.Error())
			_ = m.store.RecordCorraldFailedReleasesForHosts(context.Background(), m.sharedGroupHostIDs(sc, hostID), []int64{dist.Release})
			ch.FailedReleases = mergeReleaseLists(ch.FailedReleases, []int64{dist.Release})
			sc.mu.Lock()
			sc.addFailedReleasesLocked([]int64{dist.Release})
			sc.mu.Unlock()
			m.finishUpdateFailKeepPrev(op, ch, prevVer, prevRel, dist.Version, herr.Error())
			return
		}
		// Non-explicit error (timeout/disconnect/busy): reconnect to inspect actual host version.
		if rerr := m.reconnectSharedConnForHost(ctx, sc, sshClient, own, hostID); rerr == nil {
			sc.mu.Lock()
			curH := sc.hello
			sc.mu.Unlock()
			if curH != nil && curH.Release >= dist.Release {
				alreadyAtTarget = true
				herr = nil
			} else if curH != nil {
				prevVer, prevRel = curH.Version, curH.Release
			}
		}
		if herr != nil {
			m.finishUpdateFailKeepPrev(op, ch, prevVer, prevRel, dist.Version, herr.Error())
			return
		}
	}

	// Step: verify — reconnect to the new process and confirm its Release.
	if isCancelled() {
		return
	}
	setStep("verify")
	if !alreadyAtTarget {
		if err := m.reconnectSharedConnForHost(ctx, sc, sshClient, own, hostID); err != nil {
			if isCancelled() || errors.Is(err, ErrAdminDisabled) {
				return
			}
			m.finishUpdateFailKeepPrev(op, ch, prevVer, prevRel, dist.Version, err.Error())
			return
		}
	}
	if isCancelled() {
		return
	}

	readyTime := time.Now()
	sc.mu.Lock()
	newHello := sc.hello
	sc.mu.Unlock()
	m.setColdStartPending(hostID, nil)

	actualVer := ""
	actualRel := int64(0)
	if newHello != nil {
		actualVer = newHello.Version
		actualRel = newHello.Release
	}

	// Unified crash-loop rollback window (Fix5 #4): record ONLY the actual
	// running version/release and window start time; rollback target is computed
	// dynamically at rollback time by SelectStartBinary (highest installed,
	// non-failed release strictly below actualRel).
	win := computePostUpdateCrashWindow(readyTime.Unix(), actualVer, actualRel, prevRel)

	sc.mu.Lock()
	if win.ReadyAt > 0 {
		sc.updatedAt = readyTime
	} else {
		sc.updatedAt = time.Time{}
	}
	sc.updateTargetVer = win.TargetVer
	sc.updateTargetRel = win.TargetRel
	sc.updateCrashCount = 0
	sc.prevVersion = ""
	sc.prevRelease = 0
	sc.prevRelTarget = ""
	sc.mu.Unlock()

	notifiedVer := actualVer
	notifiedRel := actualRel
	if notifiedVer == "" {
		notifiedVer = dist.Version
		notifiedRel = dist.Release
	}

	// Compute low-risk auto-extension strictly from newHello.Manifest (never
	// dist.Manifest), unioned onto the existing consented manifest so nothing
	// (budgets, old reads) is ever lowered, and persist manifest + audit +
	// history in the SAME transaction as op finalization.
	oldManifestJSON := ch.ManifestJSON
	var autoAdded []string
	var autoAudit *store.CorraldAutoScopeAudit
	if newHello != nil && newHello.Manifest.Schema > 0 {
		if oldConsented, hasOld := parseManifestJSON(oldManifestJSON); hasOld {
			if nextManifest, diff := proto.ExtendManifestWithLowRisk(oldConsented, newHello.Manifest); len(diff) > 0 {
				if mb, merr := proto.MarshalManifest(nextManifest); merr == nil {
					_, hostName, _ := m.store.HostMeta(context.Background(), hostID)
					ch.ManifestJSON = string(mb)
					autoAdded = diff
					autoAudit = &store.CorraldAutoScopeAudit{
						HostName:             hostName,
						FromVersion:          prevVer,
						ToVersion:            notifiedVer,
						Added:                diff,
						ExpectedManifestJSON: oldManifestJSON,
						BoundFingerprint:     ch.BoundFingerprint,
						BoundUsername:        ch.BoundUsername,
						BoundGateway:         ch.BoundGateway,
					}
				}
			}
		}
	}

	ch.State = StateRunning
	if actualVer != "" {
		ch.Version = actualVer
		ch.Release = actualRel
	}
	ch.UpdatedFromVer = ""
	ch.UpdatedFromRel = 0
	ch.UpdatedFromTarget = ""
	ch.UpdateTargetVer = win.TargetVer
	ch.UpdateTargetRel = win.TargetRel
	ch.UpdateReadyAt = win.ReadyAt
	ch.UpdateCrashCount = 0
	ch.LastOKAt = readyTime.Unix()
	ch.LastError = ""
	ch.RestartCount = 0
	if files := ReadHostStateFiles(ctx, sshClient, probe, op.ID); files.Install != nil && len(files.Install.Files) > 0 {
		ch.Files = files.Install.Files
	}
	op.State = OpDone
	op.ErrorCode = ""
	m.policyMu.RLock()
	if m.adminDisabled.Load() {
		m.policyMu.RUnlock()
		op.State = OpCancelled
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		return
	}
	if sc != nil {
		m.mu.Lock()
		stillReg := !m.closed && m.conns[sc.key] == sc
		m.mu.Unlock()
		if !stillReg {
			m.policyMu.RUnlock()
			op.State = OpCancelled
			_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
			return
		}
	}
	var finalizedOK bool
	if autoAudit != nil {
		finalizedOK, _ = m.store.FinalizeCorraldOpWithHostAndAutoScope(context.Background(), op, ch, autoAudit)
	} else {
		finalizedOK, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
	}
	m.policyMu.RUnlock()
	if finalizedOK {
		// Persist post-update crash window strictly across hosts verified to share this instance.
		_ = m.store.UpdateCorraldCrashWindowForHosts(
			context.Background(), m.sharedGroupHostIDs(sc, hostID),
			win.ReadyAt, win.TargetVer, win.TargetRel, "", 0, "", 0,
		)
		if newHello != nil && newHello.Manifest.Schema > 0 {
			m.postAutoScopeNotifyAndSyncPeers(sc, hostID, prevVer, notifiedVer, notifiedRel, newHello.Manifest, autoAdded, true)
		} else {
			m.recordUpdateNotices(sc, hostID, prevVer, notifiedVer, notifiedRel, true, nil)
		}
	}
	if sc != nil {
		m.scheduleWatchReconcile(sc)
		m.notifyCoverageForConn(sc)
	}
}

func (m *Manager) finishUpdateFailKeepPrev(op *store.CorraldOp, ch *store.CorraldHost, prevVer string, prevRel int64, targetVer, detail string) {
	fail := &OpFailure{
		Code:            "update_failed",
		Detail:          detail,
		TargetVersion:   targetVer,
		FallbackVersion: prevVer,
	}
	if prevVer != "" {
		ch.Version = prevVer
		ch.Release = prevRel
	}
	ch.LastError = encodeLastError(fail)
	op.State = OpFailed
	op.ErrorCode = "update_failed"
	op.Detail = encodeOpDetail(opDetailPayload{Message: detail})

	m.policyMu.RLock()
	if m.adminDisabled.Load() {
		m.policyMu.RUnlock()
		op.State = OpCancelled
		op.ErrorCode = ""
		_, _ = m.store.UpdateCorraldOpIfActive(context.Background(), op)
		return
	}
	if ch.BoundFingerprint != "" && ch.BoundUsername != "" {
		m.mu.Lock()
		closed := m.closed
		key, ok := m.hostConn[ch.HostID]
		_, hasConn := m.conns[key]
		hasConn = ok && hasConn
		m.mu.Unlock()
		if closed {
			m.policyMu.RUnlock()
			return
		}
		if hasConn {
			ch.State = StateRunning
		} else {
			ch.State = StateStopped
		}
	} else {
		ch.State = StateRunning
	}
	// Uses active_op_id IN ('', op.ID) so recovery after attachAndHello cleared
	// active_op_id (e.g. proto_mismatch) still writes the final state atomically.
	finalizedOK, _ := m.store.FinalizeCorraldOpErrorWithHost(context.Background(), op, ch)
	m.policyMu.RUnlock()
	if finalizedOK {
		m.recordUpdateNotices(m.sharedConnForHost(ch.HostID, "", ""), ch.HostID, prevVer, targetVer, 0, false, nil)
	}
}

func (m *Manager) finishUpdateFailError(op *store.CorraldOp, ch *store.CorraldHost, targetVer, machineID, detail string) {
	fail := &OpFailure{
		Code:          "update_failed",
		Detail:        detail,
		TargetVersion: targetVer,
		MachineID:     machineID,
	}
	ch.State = StateError
	ch.LastError = encodeLastError(fail)
	op.State = OpFailed
	op.ErrorCode = "update_failed"
	op.Detail = encodeOpDetail(opDetailPayload{Message: detail})
	// Fix5 #3: match active_op_id IN ('', op.ID) so error finalization still
	// succeeds even if an earlier step (e.g. proto_mismatch) cleared active_op_id.
	_, _ = m.store.FinalizeCorraldOpErrorWithHost(context.Background(), op, ch)
}

// attachAndHello dials socketPath via direct-streamlocal, performs daemon.hello
// and daemon.resume, creates/updates the sharedConn, and starts health/disconnect
// monitoring. If own is non-nil, ownership of the SSH release callback is
// transferred to sc so the caller will not close the live SSH connection (Item 2).
func (m *Manager) attachAndHello(
	ctx context.Context,
	userID, hostID int64,
	corralUser, fp, sshUser string,
	sshClient *ssh.Client,
	own *sshOwnership,
	probe *HostProbe,
	socketPath string,
	ch *store.CorraldHost,
	opID string,
) error {
	return m.attachAndHelloOpt(ctx, userID, hostID, corralUser, fp, sshUser, sshClient, own, probe, socketPath, ch, opID, false)
}

func (m *Manager) attachAndHelloOpt(
	ctx context.Context,
	userID, hostID int64,
	corralUser, fp, sshUser string,
	sshClient *ssh.Client,
	own *sshOwnership,
	probe *HostProbe,
	socketPath string,
	ch *store.CorraldHost,
	opID string,
	adoptIfAbsent bool,
) error {
	if m.AdminDisabled() {
		if adoptIfAbsent {
			return ErrAdminDisabled
		}
		// Item #5 / Fix5 #3: If serve just succeeded right before admin disabled,
		// do not abandon the newly started daemon — reuse held op lock when
		// called from install/update (opID != ""), or acquire cleanup op lock
		// on normal connect, and reliably record remove_pending on failure.
		if opID != "" {
			m.handleAdminDisabledWhileHoldingOp(context.Background(), userID, hostID, corralUser, fp, sshUser, sshClient, ch, opID)
		} else if sshClient != nil && ch != nil {
			m.handleAdminDisabledOnConnect(context.Background(), userID, hostID, corralUser, fp, sshUser, sshClient, ch)
		} else if m.store != nil {
			_ = m.store.MarkCorraldHostsRemovePendingIfOp(context.Background(), []int64{hostID}, fp, sshUser, opID)
			m.markPendingCleanup()
		}
		return ErrAdminDisabled
	}
	acct := accountKey{Fingerprint: fp, Username: sshUser}

	client, err := Dial(ctx, sshClient, socketPath, nil)
	if err != nil {
		return err
	}

	hello, err := client.Hello(ctx, proto.HelloParams{
		Gateway:        m.gatewayID,
		GatewayVersion: m.gatewayVersion,
		ProtoMin:       m.protoMin,
		ProtoMax:       m.protoMax,
		Client: proto.ClientIdentity{
			CorralUser: corralUser,
			HostID:     strconv.FormatInt(hostID, 10),
		},
	})
	if err != nil {
		_ = client.Close()
		var rpcErr *proto.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrProtoMismatch {
			lastErr := encodeLastError(&OpFailure{Code: proto.ErrProtoMismatch, Detail: rpcErr.Message})
			if opID != "" {
				ch.State = StateIncompatible
				ch.LastError = lastErr
				_, _ = m.store.UpdateCorraldHostIfOp(context.Background(), ch, opID, true)
			} else if !adoptIfAbsent {
				_, _ = m.store.SetCorraldIncompatibleIfIdle(context.Background(), hostID, "", 0, lastErr)
			}
		}
		return err
	}
	if !proto.ProtocolInRange(hello.Protocol, m.protoMin, m.protoMax) {
		_ = client.Close()
		lastErr := encodeLastError(&OpFailure{Code: proto.ErrProtoMismatch, Detail: fmt.Sprintf("protocol %d outside [%d,%d]", hello.Protocol, m.protoMin, m.protoMax)})
		if opID != "" {
			ch.State = StateIncompatible
			ch.Version = hello.Version
			ch.Release = hello.Release
			ch.LastError = lastErr
			_, _ = m.store.UpdateCorraldHostIfOp(context.Background(), ch, opID, true)
		} else if !adoptIfAbsent {
			_, _ = m.store.SetCorraldIncompatibleIfIdle(context.Background(), hostID, hello.Version, hello.Release, lastErr)
		}
		return &proto.RPCError{Code: proto.ErrProtoMismatch, Message: "daemon protocol out of gateway range"}
	}

	// Share a connection ONLY when both this user's SSH connection (reading
	// <stateDir>/instance-token) and corrald's HelloResult report the exact
	// same non-empty runtime instance token (constant-time compare). Legacy
	// daemons without instance_token and hosts whose token file is missing,
	// unreadable, or mismatched always get an isolated per-host connection.
	stateDir := ""
	if probe != nil {
		stateDir = probe.StateDir
	}
	helloTok, helloTokOK := daemon.NormalizeInstanceToken(hello.InstanceToken)
	verifiedToken := ""
	if helloTokOK && stateDir != "" {
		if m.verifyHostMatchesInstanceWithSocket(ctx, sshClient, stateDir, helloTok, hello.RuntimeTokenPath, hello.BootID, hello.Hostname, socketPath, true) {
			verifiedToken = helloTok
		}
	}

	if verifiedToken == "" && adoptIfAbsent {
		_ = client.Close()
		return errors.New("corrald instance identity unverified during peer adoption")
	}

	var key connKey
	var sc *sharedConn
	if verifiedToken != "" {
		m.mu.Lock()
		key, sc = m.findShareableConnByTokenLocked(fp, sshUser, verifiedToken, hello.BootID, hello.Hostname, hello.RuntimeTokenPath)
		if sc == nil {
			key = m.nextSharedConnKeyLocked(fp, sshUser)
			sc = newSharedConn(key)
			sc.instanceToken = verifiedToken
			sc.runtimeTokenPath = hello.RuntimeTokenPath
			sc.bootID = hello.BootID
			sc.hostname = hello.Hostname
		}
		m.mu.Unlock()
	} else {
		key = isolatedConnKey(fp, sshUser, hostID)
		m.mu.Lock()
		sc = m.conns[key]
		m.mu.Unlock()
		if sc == nil {
			sc = newSharedConn(key)
		}
	}
	cl := client
	cl.SetEventHandler(func(ev proto.Event) {
		m.handleDaemonEvent(sc, cl, ev)
	})
	cl.SetEventOverflowHandler(func(dropped uint64) {
		m.handleDaemonEventOverflow(sc, cl, dropped)
	})

	if m.cfg.AfterAttachHello != nil {
		m.cfg.AfterAttachHello(hostID)
	}
	refList := []*hostRef{{HostID: hostID, OwnerID: userID, CorralUser: corralUser}}
	if m.AdminDisabled() {
		if adoptIfAbsent {
			_ = client.Close()
			return ErrAdminDisabled
		}
		// Item #3: Use a non-cancelled context (ctx may be the cancelled install/update
		// opCtx) so Health/ShutdownConditional and immediate uninstall can execute.
		bgCtx := context.Background()
		exclusive := m.enforceAdminDisableOnClient(bgCtx, client, hello, refList, []int64{hostID}, acct, 0, opID)
		_ = client.Close()
		if exclusive {
			m.tryImmediateAdminUninstall(bgCtx, key, refList, []int64{hostID}, sshClient, 0, opID)
		}
		return ErrAdminDisabled
	}

	// Subscribe to events via daemon.resume. Register client as pendingClient
	// before Resume so any events from a previous client are immediately dropped
	// and any prior alerts on this account are cleared before Resume subscribes.
	sc.mu.Lock()
	prevEpoch, prevSeq := sc.epoch, sc.lastSeq
	sc.pendingClient = client
	sc.pendingHello = hello
	lostRefs := sc.hostRefsSnapshotLocked(true)
	sc.mu.Unlock()
	if len(lostRefs) > 0 {
		sc.eventMu.Lock()
		m.notifyHostDisconnected(lostRefs)
		sc.eventMu.Unlock()
	}
	defer func() {
		var failedRefs []HostUserRef
		sc.mu.Lock()
		if sc.pendingClient == client {
			sc.pendingClient = nil
			sc.pendingHello = nil
			failedRefs = sc.hostRefsSnapshotLocked(true)
		}
		sc.mu.Unlock()
		if len(failedRefs) > 0 {
			sc.eventMu.Lock()
			m.notifyHostDisconnected(failedRefs)
			sc.eventMu.Unlock()
		}
	}()
	if prevEpoch != "" && prevEpoch == hello.Epoch {
		if _, rerr := client.Resume(ctx, prevEpoch, prevSeq); rerr != nil {
			var rpcErr *proto.RPCError
			if errors.As(rerr, &rpcErr) && rpcErr.Code == proto.ErrResyncRequired {
				if m.cfg.OnResync != nil {
					m.cfg.OnResync(fp, sshUser)
				}
				_, _ = client.Resume(ctx, hello.Epoch, hello.Seq)
			}
		}
	} else {
		// Epoch changed (e.g. cold restart or hot-update new epoch): full resync cleanly.
		if prevEpoch != "" && m.cfg.OnResync != nil {
			m.cfg.OnResync(fp, sshUser)
		}
		_, _ = client.Resume(ctx, hello.Epoch, hello.Seq)
	}

	health, _ := client.Health(ctx)

	// Publish connection, transfer SSH ownership, register monitorConn in m.wg,
	// and transition DB to running under policyMu.RLock so BOTH concurrent
	// SetAdminDisabled(true) AND Close() (which take policyMu.Lock()) are
	// strictly ordered with respect to initialization, ownership, and wg.Wait().
	m.policyMu.RLock()
	if m.adminDisabled.Load() {
		m.policyMu.RUnlock()
		if adoptIfAbsent {
			_ = client.Close()
			return ErrAdminDisabled
		}
		bgCtx := context.Background()
		exclusive := m.enforceAdminDisableOnClient(bgCtx, client, hello, refList, []int64{hostID}, acct, 0, opID)
		_ = client.Close()
		if exclusive {
			m.tryImmediateAdminUninstall(bgCtx, key, refList, []int64{hostID}, sshClient, 0, opID)
		}
		return ErrAdminDisabled
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.policyMu.RUnlock()
		_ = client.Close()
		return errors.New("manager closed")
	}
	var prevSC *sharedConn
	switchedSC := false
	if verifiedToken != "" {
		if ek, existing := m.findShareableConnByTokenLocked(fp, sshUser, verifiedToken, hello.BootID, hello.Hostname, hello.RuntimeTokenPath); existing != nil {
			if existing != sc {
				switchedSC = true
			}
			key = ek
			sc = existing
		} else {
			m.conns[key] = sc
		}
	} else {
		if existing := m.conns[key]; existing != nil {
			if existing != sc {
				switchedSC = true
			}
			sc = existing
		} else {
			m.conns[key] = sc
		}
	}
	if prevKey, hadPrev := m.hostConn[hostID]; hadPrev && prevKey != key {
		prevSC = m.conns[prevKey]
	}
	m.hostConn[hostID] = key
	m.mu.Unlock()
	if switchedSC {
		targetSC := sc
		cl.SetEventHandler(func(ev proto.Event) {
			m.handleDaemonEvent(targetSC, cl, ev)
		})
		cl.SetEventOverflowHandler(func(dropped uint64) {
			m.handleDaemonEventOverflow(targetSC, cl, dropped)
		})
	}

	if m.cfg.AfterAttachConnsInsert != nil {
		m.cfg.AfterAttachConnsInsert(hostID)
	}

	// Transfer SSH release ownership to sc now that Dial+Hello succeeded and
	// Close() cannot observe sc until policyMu.RUnlock().
	newRelease := own.take()

	var oldClient *Client
	var oldSSH *ssh.Client
	var oldRelease func()
	sc.mu.Lock()
	oldClient = sc.client
	oldSSH = sc.sshClient
	oldRelease = sc.sshRelease
	if oldClient != client {
		sc.clearWatchStateLocked()
	}
	sc.client = client
	if sc.pendingClient == client {
		sc.pendingClient = nil
		sc.pendingHello = nil
	}
	sc.sshClient = sshClient
	if sshClient != oldSSH {
		sc.sshRelease = newRelease
	} else if newRelease != nil && oldRelease == nil {
		sc.sshRelease = newRelease
	}
	sc.socketPath = socketPath
	sc.instanceToken = verifiedToken
	sc.runtimeTokenPath = hello.RuntimeTokenPath
	sc.bootID = hello.BootID
	sc.hostname = hello.Hostname
	if probe != nil {
		sc.machineID = probe.MachineID
		if probe.Arch != "" {
			sc.arch = probe.Arch
		}
		sc.homeDir = probe.Home
		sc.uid = probe.UIDInt64()
		sc.libDir = probe.LibDir
		sc.stateDir = probe.StateDir
	}
	sc.hello = hello
	sc.health = health
	if sc.epoch != hello.Epoch {
		sc.epoch = hello.Epoch
		sc.lastSeq = hello.Seq
	} else if hello.Seq > sc.lastSeq {
		sc.lastSeq = hello.Seq
	}
	clear(sc.capFailures)
	clear(sc.capDegraded)
	sc.addFailedReleasesLocked(ch.FailedReleases)
	// Hydrate persisted post-update crash window after gateway restart (Item 22).
	if sc.updatedAt.IsZero() && ch.UpdateReadyAt > 0 && ch.UpdateTargetRel > 0 && ch.UpdateTargetRel == hello.Release {
		sc.updatedAt = time.Unix(ch.UpdateReadyAt, 0)
		sc.updateTargetVer = ch.UpdateTargetVer
		sc.updateTargetRel = ch.UpdateTargetRel
		sc.updateCrashCount = ch.UpdateCrashCount
		sc.prevVersion = ch.UpdatedFromVer
		sc.prevRelease = ch.UpdatedFromRel
		sc.prevRelTarget = ch.UpdatedFromTarget
	}
	sc.intentionalClose = false
	sc.hostRefs[hostID] = &hostRef{HostID: hostID, OwnerID: userID, CorralUser: corralUser}
	sc.mu.Unlock()

	now := time.Now().Unix()
	adoptCommitted := true
	if opID != "" {
		ch.State = StateRunning
		ch.Version = hello.Version
		ch.Release = hello.Release
		ch.SocketPath = socketPath
		ch.LastOKAt = now
		ch.RestartCount = 0
		if ch.LastError != "" {
			if le := decodeLastError(ch.LastError); le == nil || le.Code != "update_failed" {
				ch.LastError = ""
			}
		}
		_, _ = m.store.UpdateCorraldHostIfOp(context.Background(), ch, opID, true)
	} else if adoptIfAbsent {
		mid := ch.MachineID
		if probe != nil && probe.MachineID != "" {
			mid = probe.MachineID
		}
		adoptRow := *ch
		adoptRow.HostID = hostID
		adoptRow.State = StateRunning
		adoptRow.Version = hello.Version
		adoptRow.Release = hello.Release
		adoptRow.SocketPath = socketPath
		adoptRow.MachineID = mid
		adoptRow.LastOKAt = now
		adoptRow.RestartCount = 0
		adoptRow.LastError = ""
		adoptCommitted = m.commitAdoptedRunning(
			context.Background(), userID, hostID, fp, sshUser, &adoptRow,
			hello.Version, hello.Release, socketPath, mid, ch.Files, now, true,
		)
	} else {
		mid := ch.MachineID
		if probe != nil && probe.MachineID != "" {
			mid = probe.MachineID
		}
		_, _ = m.store.UpdateCorraldRunningIfIdle(
			context.Background(), hostID, fp, sshUser, m.gatewayID,
			hello.Version, hello.Release, socketPath, mid, ch.Files, now, true, nil,
		)
	}
	if (!adoptIfAbsent || adoptCommitted) && verifiedToken != "" && m.store != nil {
		if instID := computeInstanceID(verifiedToken, hello.BootID); instID != "" {
			_ = m.store.SetCorraldHostInstanceID(context.Background(), hostID, instID)
		}
	}
	// Register monitor goroutine in m.wg BEFORE releasing policyMu.RLock so
	// Close() can never call m.wg.Wait() before this Add(1) completes.
	m.wg.Add(1)
	m.policyMu.RUnlock()

	if oldClient != nil && oldClient != client {
		_ = oldClient.Close()
	}
	if oldRelease != nil && oldSSH != sshClient {
		oldRelease()
	}
	if prevSC != nil && prevSC != sc {
		m.removeHostRefFromConn(hostID, prevSC)
	}

	// Start monitor loop for this client generation.
	go func() {
		defer m.wg.Done()
		m.monitorConn(sc, client)
	}()

	if adoptIfAbsent && !adoptCommitted {
		m.detachHostFromKey(hostID, key)
		return errors.New("adopted corrald host conflicted with concurrent state")
	}

	m.scheduleWatchReconcile(sc)
	m.notifyCoverageForConn(sc)
	m.syncPermissionsAsync(sc, client, hello)

	return nil
}

func (m *Manager) handleDaemonEvent(sc *sharedConn, src *Client, ev proto.Event) {
	sc.eventMu.Lock()
	defer sc.eventMu.Unlock()

	sc.mu.Lock()
	active := sc.client
	if sc.pendingClient != nil {
		active = sc.pendingClient
	}
	if src != nil && (src.Closed() || active != src) {
		sc.mu.Unlock()
		return
	}
	if ev.Epoch != "" && ev.Epoch != sc.epoch {
		sc.epoch = ev.Epoch
		sc.lastSeq = ev.Seq
	} else if ev.Seq > sc.lastSeq {
		sc.lastSeq = ev.Seq
	}
	sc.mu.Unlock()

	if m.cfg.OnEvent != nil {
		m.cfg.OnEvent(sc.key.Fingerprint, sc.key.Username, ev)
	}

	switch ev.Event {
	case proto.EventDaemonReconnect:
		if m.AdminDisabled() {
			return
		}
		// Hot-update handoff completed: reconnect immediately unless runUpdateOp is already doing it.
		sc.mu.Lock()
		already := sc.reconnecting || sc.updating
		if !already {
			sc.reconnecting = true
		}
		sc.mu.Unlock()
		if !already {
			m.wg.Add(1)
			go func() {
				defer m.wg.Done()
				rctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				err := m.reconnectSharedConn(rctx, sc, nil, nil)
				cancel()
				if err != nil {
					var triggerRecovery bool
					m.mutateWatchState(sc, nil, func() {
						sc.reconnecting = false
						if sc.client == nil || sc.client.Closed() {
							sc.clearWatchStateLocked()
							if !sc.intentionalClose && !sc.updating && !sc.recovering && len(sc.hostRefs) > 0 {
								triggerRecovery = true
							}
						}
					})
					if triggerRecovery {
						m.handleUnexpectedDisconnect(sc)
					}
				}
			}()
		}
	case proto.EventAgentChanged:
		m.handleAgentChangedEvent(sc, ev)
	case proto.EventAgentStatus:
		m.handleAgentStatusEvent(sc, ev)
	case proto.EventPermissionRequest:
		m.handlePermissionRequestEvent(sc, ev)
	case proto.EventPermissionResolved:
		m.handlePermissionResolvedEvent(sc, ev)
	}
}

func (m *Manager) handleDaemonEventOverflow(sc *sharedConn, cl *Client, dropped uint64) {
	if m == nil || sc == nil || cl == nil {
		return
	}
	sc.mu.Lock()
	active := sc.client == cl && !cl.Closed()
	hello := sc.hello
	sc.mu.Unlock()
	if !active {
		return
	}
	if m.log != nil {
		m.log.Warn("corrald client event queue overflow; resyncing permissions", "dropped", dropped)
	}
	m.syncPermissionsAsync(sc, cl, hello)
	m.notifyCoverageForConn(sc)
}

func (m *Manager) reconnectSharedConn(ctx context.Context, sc *sharedConn, overrideSSH *ssh.Client, overrideOwn *sshOwnership) error {
	return m.reconnectSharedConnForHost(ctx, sc, overrideSSH, overrideOwn, 0)
}

func (m *Manager) reconnectSharedConnForHost(ctx context.Context, sc *sharedConn, overrideSSH *ssh.Client, overrideOwn *sshOwnership, primaryHostID int64) error {
	if m.AdminDisabled() {
		return ErrAdminDisabled
	}
	sc.mu.Lock()
	sock := sc.socketPath
	stateDir := sc.stateDir
	oldClient := sc.client
	prevEpoch := sc.epoch
	prevSeq := sc.lastSeq
	sshClient := overrideSSH
	own := overrideOwn
	if sshClient == nil {
		sshClient = sc.sshClient
	}
	refs := make([]*hostRef, 0, len(sc.hostRefs))
	for _, r := range sc.hostRefs {
		cp := *r
		refs = append(refs, &cp)
	}
	sc.mu.Unlock()
	sort.Slice(refs, func(i, j int) bool { return refs[i].HostID < refs[j].HostID })

	var acquiredOwn *sshOwnership
	matchedHostID := primaryHostID
	if sshClient == nil && len(refs) > 0 {
		c, rel, hid, err := m.acquireMatchingSSHWithHostID(ctx, sc.key, refs)
		if err != nil {
			return err
		}
		acquiredOwn = newSSHOwnership(rel)
		defer acquiredOwn.releaseIfOwned()
		sshClient = c
		own = acquiredOwn
		matchedHostID = hid
	}
	if sshClient == nil {
		return ErrNotConnected
	}

	var newClient *Client
	var dialErr error
	for attempt := 0; attempt < 5; attempt++ {
		newClient, dialErr = Dial(ctx, sshClient, sock, nil)
		if dialErr == nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if dialErr != nil {
		return dialErr
	}
	nc := newClient
	nc.SetEventHandler(func(ev proto.Event) {
		m.handleDaemonEvent(sc, nc, ev)
	})
	nc.SetEventOverflowHandler(func(dropped uint64) {
		m.handleDaemonEventOverflow(sc, nc, dropped)
	})

	// Pick primary ref for initial Hello so we verify the reconnected instance
	// BEFORE registering or keeping any other shared host records on sc.
	var primaryRef *hostRef
	for _, r := range refs {
		if matchedHostID > 0 && r.HostID == matchedHostID {
			primaryRef = r
			break
		}
	}
	if primaryRef == nil && len(refs) > 0 {
		primaryRef = refs[0]
	}

	var hello *proto.HelloResult
	if primaryRef != nil {
		h, err := newClient.Hello(ctx, proto.HelloParams{
			Gateway:        m.gatewayID,
			GatewayVersion: m.gatewayVersion,
			ProtoMin:       m.protoMin,
			ProtoMax:       m.protoMax,
			Client:         proto.ClientIdentity{CorralUser: primaryRef.CorralUser, HostID: strconv.FormatInt(primaryRef.HostID, 10)},
		})
		if err != nil {
			_ = newClient.Close()
			return err
		}
		hello = h
	} else {
		h, err := newClient.Hello(ctx, proto.HelloParams{
			Gateway:        m.gatewayID,
			GatewayVersion: m.gatewayVersion,
			ProtoMin:       m.protoMin,
			ProtoMax:       m.protoMax,
		})
		if err != nil {
			_ = newClient.Close()
			return err
		}
		hello = h
	}
	var verifiedToken string
	if sc.key.shareable() {
		helloTok, helloTokOK := daemon.NormalizeInstanceToken(hello.InstanceToken)
		if !helloTokOK || stateDir == "" || !m.verifyHostMatchesInstanceWithSocket(ctx, sshClient, stateDir, helloTok, hello.RuntimeTokenPath, hello.BootID, hello.Hostname, sock, true) {
			_ = newClient.Close()
			return errors.New("corrald instance token mismatch on reconnect")
		}
		verifiedToken = helloTok
	}

	// SecAudit Item #6: For shared connections with multiple host records,
	// re-verify EVERY other host record over its own SSH connection before
	// keeping it attached to the reconnected sharedConn. Any host record whose
	// binding changed or whose SSH endpoint does not match this instance is
	// detached from sharing.
	var verifiedRefs []*hostRef
	if primaryRef != nil {
		verifiedRefs = append(verifiedRefs, primaryRef)
	}
	var detachedRefs []HostUserRef
	for _, ref := range refs {
		if primaryRef != nil && ref.HostID == primaryRef.HostID {
			continue
		}
		keep := true
		if sc.key.shareable() && m.ssh != nil {
			refSSH, refRel, refFP, refUser, err := m.ssh.AcquireSSH(ctx, ref.OwnerID, ref.HostID)
			if err != nil || refSSH == nil {
				keep = false
			} else {
				if refFP != sc.key.Fingerprint || refUser != sc.key.Username {
					if refRel != nil {
						refRel()
					}
					keep = false
					if m.cfg.BeforeRebindMark != nil {
						m.cfg.BeforeRebindMark(ref.HostID, "reconnect_verify_peer")
					}
					changed, _ := m.store.MarkCorraldRebindIfMismatch(
						context.Background(), ref.HostID,
						sc.key.Fingerprint, sc.key.Username, m.gatewayID,
						refFP, refUser, m.gatewayID,
						false,
					)
					if changed {
						m.detachHost(ref.HostID)
					} else {
						m.detachHostFromKey(ref.HostID, sc.key)
					}
				} else {
					okMatch := refSSH == sshClient || m.verifyHostMatchesInstanceWithSocket(ctx, refSSH, stateDir, verifiedToken, hello.RuntimeTokenPath, hello.BootID, hello.Hostname, sock, false)
					if refRel != nil {
						refRel()
					}
					if !okMatch {
						keep = false
					}
				}
			}
		}
		if !keep {
			m.detachHostFromKey(ref.HostID, sc.key)
			if m.store != nil {
				_, _ = m.store.SetCorraldStateIfIdle(context.Background(), ref.HostID, StateStopped, StateRunning, StateLost)
			}
			detachedRefs = append(detachedRefs, HostUserRef{UserID: ref.OwnerID, HostID: ref.HostID})
			continue
		}
		if _, err := newClient.Hello(ctx, proto.HelloParams{
			Gateway:        m.gatewayID,
			GatewayVersion: m.gatewayVersion,
			ProtoMin:       m.protoMin,
			ProtoMax:       m.protoMax,
			Client:         proto.ClientIdentity{CorralUser: ref.CorralUser, HostID: strconv.FormatInt(ref.HostID, 10)},
		}); err != nil {
			_ = newClient.Close()
			return err
		}
		verifiedRefs = append(verifiedRefs, ref)
	}
	if len(detachedRefs) > 0 {
		sc.eventMu.Lock()
		m.notifyHostDisconnected(detachedRefs)
		sc.eventMu.Unlock()
	}
	refs = verifiedRefs

	// Register newClient as pendingClient BEFORE Resume: once pendingClient is
	// registered, events from the old client are immediately dropped regardless
	// of seq, and we serialize behind any in-flight old-client event to clear
	// prior corrald blocked state before Resume begins.
	sc.mu.Lock()
	sc.pendingClient = newClient
	sc.pendingHello = hello
	lostRefs := sc.hostRefsSnapshotLocked(true)
	sc.mu.Unlock()
	if len(lostRefs) > 0 {
		sc.eventMu.Lock()
		m.notifyHostDisconnected(lostRefs)
		sc.eventMu.Unlock()
	}
	defer func() {
		var failedRefs []HostUserRef
		sc.mu.Lock()
		if sc.pendingClient == newClient {
			sc.pendingClient = nil
			sc.pendingHello = nil
			failedRefs = sc.hostRefsSnapshotLocked(true)
		}
		sc.mu.Unlock()
		if len(failedRefs) > 0 {
			sc.eventMu.Lock()
			m.notifyHostDisconnected(failedRefs)
			sc.eventMu.Unlock()
		}
	}()

	// Replay missed events if epoch matches, otherwise signal resync.
	if prevEpoch != "" && prevEpoch == hello.Epoch {
		if _, err := newClient.Resume(ctx, prevEpoch, prevSeq); err != nil {
			var rpcErr *proto.RPCError
			if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrResyncRequired {
				if m.cfg.OnResync != nil {
					m.cfg.OnResync(sc.key.Fingerprint, sc.key.Username)
				}
				_, _ = newClient.Resume(ctx, hello.Epoch, hello.Seq)
			}
		}
	} else {
		if prevEpoch != "" && m.cfg.OnResync != nil {
			m.cfg.OnResync(sc.key.Fingerprint, sc.key.Username)
		}
		_, _ = newClient.Resume(ctx, hello.Epoch, hello.Seq)
	}

	health, _ := newClient.Health(ctx)

	// Re-subscribe agent.watch immediately on the new client before swapping
	// sc.client when any browser is actively watching this account (zero-gap
	// handoff / reconnect).
	var newWatchRemote bool
	var newWatchHealthy bool
	var newWatchSig string
	var newWatchDegraded bool
	if isWatchHealthOK(health) {
		var mf *proto.Manifest
		if hello != nil {
			mf = &hello.Manifest
		}
		if wantWatch, extraLogs := m.hasAnyRunningWatchDemand(ctx, sc, mf); wantWatch {
			wctx, wcancel := context.WithTimeout(ctx, m.watchRPCTimeout)
			wres, werr := newClient.Watch(wctx, extraLogs)
			wcancel()
			if werr != nil || wres == nil || !wres.Watching {
				newWatchDegraded = true
				var rpcErr *proto.RPCError
				if werr != nil && !errors.As(werr, &rpcErr) && !newClient.Closed() {
					// Ambiguous timeout/error while connection stays alive:
					// track possible remote subscription so Unwatch still runs.
					newWatchRemote = true
				}
			} else {
				newWatchRemote = true
				newWatchSig = watchLogsSignature(extraLogs)
				if watchResultHealthy(wres) {
					newWatchHealthy = true
				} else {
					newWatchDegraded = true
				}
			}
		}
	}

	// Re-check policy under policyMu.RLock before publishing the reconnected
	// client so a concurrent SetAdminDisabled(true) cannot be bypassed.
	m.policyMu.RLock()
	if m.adminDisabled.Load() {
		m.policyMu.RUnlock()
		hostIDs := make([]int64, 0, len(refs))
		for _, r := range refs {
			hostIDs = append(hostIDs, r.HostID)
		}
		bgCtx := context.Background()
		exclusive := m.enforceAdminDisableOnClient(bgCtx, newClient, hello, refs, hostIDs, sc.key.account(), 0, "")
		_ = newClient.Close()
		if exclusive {
			m.tryImmediateAdminUninstall(bgCtx, sc.key, refs, hostIDs, sshClient, 0, "")
		}
		return ErrAdminDisabled
	}
	m.mu.Lock()
	stillRegistered := !m.closed && m.conns[sc.key] == sc
	m.mu.Unlock()
	if !stillRegistered {
		m.policyMu.RUnlock()
		_ = newClient.Close()
		return ErrNotConnected
	}

	// Transfer SSH ownership to sc so caller does not close the live SSH conn (Item 2).
	newRelease := own.take()

	var oldSSH *ssh.Client
	var oldRelease func()
	sc.mu.Lock()
	isUpdating := sc.updating
	oldSSH = sc.sshClient
	oldRelease = sc.sshRelease
	sc.clearWatchStateLocked()
	sc.reconnecting = false
	sc.client = newClient
	if sc.pendingClient == newClient {
		sc.pendingClient = nil
		sc.pendingHello = nil
	}
	if sshClient != oldSSH {
		sc.sshClient = sshClient
		sc.sshRelease = newRelease
	} else if newRelease != nil && oldRelease == nil {
		sc.sshRelease = newRelease
	}
	if verifiedToken != "" {
		sc.instanceToken = verifiedToken
		sc.runtimeTokenPath = hello.RuntimeTokenPath
		sc.bootID = hello.BootID
		sc.hostname = hello.Hostname
	}
	sc.hello = hello
	sc.health = health
	if sc.epoch != hello.Epoch {
		sc.epoch = hello.Epoch
		sc.lastSeq = hello.Seq
	} else if hello.Seq > sc.lastSeq {
		sc.lastSeq = hello.Seq
	}
	clear(sc.capFailures)
	clear(sc.capDegraded)
	if newWatchDegraded {
		sc.capDegraded["watch"] = true
	}
	if newWatchRemote {
		sc.watchRemoteActive = true
		sc.watchHealthy = newWatchHealthy
		sc.watchClient = newClient
		sc.watchLogsSig = newWatchSig
	}
	sc.mu.Unlock()
	m.wg.Add(1)
	m.policyMu.RUnlock()

	if oldClient != nil && oldClient != newClient {
		_ = oldClient.Close()
	}
	if oldRelease != nil && oldSSH != sshClient {
		oldRelease()
	}

	go func() {
		defer m.wg.Done()
		m.monitorConn(sc, newClient)
	}()
	m.scheduleWatchReconcile(sc)
	m.notifyCoverageForConn(sc)
	m.syncPermissionsAsync(sc, newClient, hello)
	if !isUpdating && hello != nil {
		m.reviewRunningManifestAfterReconnect(sc, hello)
	}
	return nil
}

// monitorConn runs periodic daemon.health checks and handles unexpected disconnects.
func (m *Manager) monitorConn(sc *sharedConn, client *Client) {
	ticker := time.NewTicker(m.healthInterval)
	defer ticker.Stop()

	for {
		select {
		case <-sc.stopCh:
			return
		case <-client.Done():
			var isCurrent, intentional, hasPending bool
			m.mutateWatchState(sc, nil, func() {
				isCurrent = sc.client == client
				hasPending = sc.pendingClient != nil && sc.pendingClient != client
				intentional = sc.intentionalClose || sc.updating || sc.reconnecting
				if sc.watchClient == client {
					sc.clearWatchStateLocked()
				}
			})
			// Any loss of the active connection (including during hot update or
			// StateLost/reconnecting, unless a replacement pendingClient has
			// already taken over) immediately drops corrald blocked state.
			if isCurrent && !hasPending {
				sc.eventMu.Lock()
				sc.mu.Lock()
				var lostRefs []HostUserRef
				if sc.client == client && (sc.pendingClient == nil || sc.pendingClient == client) {
					lostRefs = sc.hostRefsSnapshotLocked(true)
				}
				sc.mu.Unlock()
				if len(lostRefs) > 0 {
					m.notifyHostDisconnected(lostRefs)
				}
				sc.eventMu.Unlock()
			}
			if !isCurrent || intentional {
				return
			}
			m.handleUnexpectedDisconnect(sc)
			if m.cfg.AfterDisconnectReturn != nil {
				m.cfg.AfterDisconnectReturn(sc.key.Fingerprint, sc.key.Username, client)
			}
			return
		case <-ticker.C:
			sc.mu.Lock()
			isCurrent := sc.client == client
			sc.mu.Unlock()
			if !isCurrent {
				return
			}
			hctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			health, err := client.Health(hctx)
			cancel()
			if err != nil {
				_ = client.Close()
				continue
			}
			now := time.Now().Unix()
			var prevWatchOK, nowWatchOK bool
			var refs []int64
			m.mutateWatchState(sc, nil, func() {
				prevWatchOK = isWatchHealthOK(sc.health)
				sc.health = health
				nowWatchOK = isWatchHealthOK(health)
				refs = make([]int64, 0, len(sc.hostRefs))
				for id := range sc.hostRefs {
					refs = append(refs, id)
				}
			})
			for _, hostID := range refs {
				_ = m.store.TouchCorraldLastOK(context.Background(), hostID, now)
			}
			if !prevWatchOK && nowWatchOK {
				m.scheduleWatchReconcile(sc)
			}
		}
	}
}

func (m *Manager) handleUnexpectedDisconnect(sc *sharedConn) {
	if m.AdminDisabled() {
		return
	}
	sc.mu.Lock()
	if sc.recovering || sc.intentionalClose {
		sc.mu.Unlock()
		return
	}
	sc.recovering = true
	refs := make([]*hostRef, 0, len(sc.hostRefs))
	for _, r := range sc.hostRefs {
		cp := *r
		refs = append(refs, &cp)
	}
	updatedAt := sc.updatedAt
	updateTargetVer := sc.updateTargetVer
	updateTargetRel := sc.updateTargetRel
	prevVer := sc.prevVersion
	prevRel := sc.prevRelease
	prevRelTarget := sc.prevRelTarget
	stateDir := sc.stateDir
	homeDir := sc.homeDir
	uid := sc.uid
	sockPath := sc.socketPath
	machineID := sc.machineID

	// Check 30-minute post-update crash loop window (spec §6 item 7, persisted via Item 22).
	triggerRollback := false
	newCrashCount := sc.updateCrashCount
	if !updatedAt.IsZero() && updateTargetRel > 0 {
		sc.updateCrashCount++
		newCrashCount = sc.updateCrashCount
		if ShouldRollbackOnCrash(sc.updateCrashCount, time.Since(updatedAt), m.crashWindow, m.crashThreshold) {
			triggerRollback = true
		}
	}
	sc.mu.Unlock()

	recovered := false
	defer func() {
		var retryDrop bool
		sc.mu.Lock()
		sc.recovering = false
		if recovered && !sc.intentionalClose && !sc.updating && !sc.reconnecting && len(sc.hostRefs) > 0 && sc.client != nil && sc.client.Closed() {
			retryDrop = true
		}
		sc.mu.Unlock()
		if retryDrop {
			m.wg.Add(1)
			go func() {
				defer m.wg.Done()
				m.handleUnexpectedDisconnect(sc)
			}()
		}
	}()

	if len(refs) == 0 {
		return
	}

	// Persist incremented crash count strictly for hosts verified on sc.
	if !updatedAt.IsZero() && updateTargetRel > 0 {
		_ = m.store.UpdateCorraldCrashWindowForHosts(
			context.Background(), m.sharedGroupHostIDs(sc, refs[0].HostID),
			updatedAt.Unix(), updateTargetVer, updateTargetRel, prevVer, prevRel, prevRelTarget, newCrashCount,
		)
	}

	// Transition all attached hosts to StateLost via conditional SQL.
	for _, ref := range refs {
		_, _ = m.store.SetCorraldStateIfIdle(context.Background(), ref.HostID, StateLost, StateRunning)
	}
	m.notifyCoverageForConn(sc)

	if triggerRollback {
		if m.attemptPostUpdateRollback(sc, refs, updateTargetVer, updateTargetRel, prevVer, prevRel, prevRelTarget, homeDir, uid, stateDir, sockPath, machineID) {
			return
		}
	}

	// Attempt automatic restart up to MaxAutoRestarts (3) with increasing backoff.
	for attempt := 0; attempt < MaxAutoRestarts; attempt++ {
		if m.AdminDisabled() {
			return
		}
		wait := m.restartBackoffs[min(attempt, len(m.restartBackoffs)-1)]
		select {
		case <-sc.stopCh:
			return
		case <-time.After(wait):
		}
		if m.AdminDisabled() {
			return
		}

		// Review #9: Snapshot currently attached refs before each attempt so
		// hosts detached during an earlier attempt are not retried or written back.
		sc.mu.Lock()
		curRefs := make([]*hostRef, 0, len(sc.hostRefs))
		for _, r := range sc.hostRefs {
			cp := *r
			curRefs = append(curRefs, &cp)
		}
		sc.mu.Unlock()
		if len(curRefs) == 0 {
			return
		}

		if m.tryRestartSharedConn(sc, curRefs) {
			if m.AdminDisabled() {
				return
			}
			recovered = true
			sc.mu.Lock()
			var restartVer string
			var restartRel int64
			var restartInstID string
			if sc.hello != nil {
				restartVer = sc.hello.Version
				restartRel = sc.hello.Release
				restartInstID = computeInstanceID(sc.instanceToken, sc.bootID)
			}
			// Review #9: Only mark hosts STILL attached to sc after recovery as running.
			activeRefs := make([]*hostRef, 0, len(sc.hostRefs))
			for _, r := range sc.hostRefs {
				cp := *r
				activeRefs = append(activeRefs, &cp)
			}
			sc.mu.Unlock()
			m.policyMu.RLock()
			if m.adminDisabled.Load() {
				m.policyMu.RUnlock()
				return
			}
			m.mu.Lock()
			stillReg := !m.closed && m.conns[sc.key] == sc
			m.mu.Unlock()
			if !stillReg {
				m.policyMu.RUnlock()
				return
			}
			now := time.Now().Unix()
			for _, ref := range activeRefs {
				_, _ = m.store.UpdateCorraldRunningIfIdle(
					context.Background(), ref.HostID, sc.key.Fingerprint, sc.key.Username, m.gatewayID,
					restartVer, restartRel, "", "", nil, now, false, nil,
				)
				if restartInstID != "" {
					_ = m.store.SetCorraldHostInstanceID(context.Background(), ref.HostID, restartInstID)
				}
			}
			m.policyMu.RUnlock()
			m.scheduleWatchReconcile(sc)
			m.notifyCoverageForConn(sc)
			if m.cfg.BeforeRecoveryDefer != nil {
				m.cfg.BeforeRecoveryDefer(sc.key.Fingerprint, sc.key.Username)
			}
			return
		}
		if m.AdminDisabled() {
			return
		}
		sc.mu.Lock()
		stillAttached := make([]*hostRef, 0, len(sc.hostRefs))
		for _, r := range sc.hostRefs {
			cp := *r
			stillAttached = append(stillAttached, &cp)
		}
		sc.mu.Unlock()
		for _, ref := range stillAttached {
			if ch, err := m.store.CorraldHostByID(context.Background(), ref.HostID); err == nil {
				tr := Transition(toSnapshot(ch), Event{Kind: EvRestartAttempt, ErrorCode: "start_failed"})
				if tr.Allowed {
					lastErr := ""
					if tr.Next.State == StateError {
						lastErr = encodeLastError(&OpFailure{Code: "start_failed", MachineID: machineID})
					}
					_, _ = m.store.RecordCorraldRestartAttemptIfLost(context.Background(), ref.HostID, tr.Next.State, tr.Next.RestartCount, lastErr)
				}
			}
		}
	}
}

func (m *Manager) attemptPostUpdateRollback(
	sc *sharedConn,
	refs []*hostRef,
	badVer string,
	badRel int64,
	prevVer string,
	prevRel int64,
	prevRelTarget, homeDir string,
	uid int64,
	stateDir, sockPath, machineID string,
) bool {
	rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	sshClient, relFn, matchedHostID, err := m.acquireMatchingSSHWithHostID(rctx, sc.key, refs)
	if err != nil {
		return false
	}
	own := newSSHOwnership(relFn)
	defer own.releaseIfOwned()

	firstHostID := matchedHostID
	if firstHostID == 0 && len(refs) > 0 {
		firstHostID = refs[0].HostID
	}

	// Record the broken release in failed.json on the host and in gateway DB/cache.
	if stateDir != "" && badRel > 0 {
		_ = m.recordFailedOnHost(rctx, sshClient, sc, homeDir, uid, stateDir+"/failed.json", badRel, "crash_loop_after_update")
	}
	if badRel > 0 && firstHostID > 0 {
		_ = m.store.RecordCorraldFailedReleasesForHosts(context.Background(), m.sharedGroupHostIDs(sc, firstHostID), []int64{badRel})
		sc.mu.Lock()
		sc.addFailedReleasesLocked([]int64{badRel})
		sc.mu.Unlock()
	}

	// Clear update window in memory & DB so we don't loop rollback.
	sc.mu.Lock()
	sc.updatedAt = time.Time{}
	sc.updateTargetVer = ""
	sc.updateTargetRel = 0
	sc.updateCrashCount = 0
	sc.prevVersion = ""
	sc.prevRelease = 0
	sc.prevRelTarget = ""
	sc.mu.Unlock()
	if firstHostID > 0 {
		_ = m.store.UpdateCorraldCrashWindowForHosts(
			context.Background(), m.sharedGroupHostIDs(sc, firstHostID),
			0, "", 0, "", 0, "", 0,
		)
	}

	// Fix5 #4: Dynamically compute rollback binary at rollback time via
	// SelectStartBinary: highest installed, non-failed release strictly below
	// the crashed actual release (badRel). Never lowers the shared symlink.
	freshProbe, rbCand, _, selErr := m.resolveStartBinary(rctx, sshClient, nil, firstHostID, sc.key.Fingerprint, sc.key.Username, nil, sc, StartSelectOptions{
		Rollback:     true,
		BelowRelease: badRel,
	})
	if selErr != nil || rbCand.Path == "" {
		return false
	}
	if freshProbe != nil {
		if freshProbe.MachineID != "" {
			machineID = freshProbe.MachineID
		}
		if freshProbe.LibDir != "" || freshProbe.StateDir != "" {
			sc.mu.Lock()
			if freshProbe.LibDir != "" {
				sc.libDir = freshProbe.LibDir
			}
			if freshProbe.StateDir != "" {
				sc.stateDir = freshProbe.StateDir
			}
			sc.mu.Unlock()
		}
	}

	if m.AdminDisabled() {
		return false
	}
	// Review #5: Check rollback candidate's manifest scope BEFORE starting it;
	// if any host in the group has not consented, do not start and notify user.
	if allowed, _ := m.checkColdStartCandidateScope(rctx, sshClient, sc, firstHostID, sc.key.Fingerprint, sc.key.Username, rbCand); !allowed {
		return false
	}
	_, _ = runSSH(rctx, sshClient, StopCommand(rbCand.Path), 4096, sshx.ExecOptions{})
	if m.AdminDisabled() {
		return false
	}
	_, startedSock, sfail := RunServeWithRetry(rctx, sshClient, rbCand.Path, m.gatewayID, machineID, "Linux", "", m.busyRetry)
	if sfail != nil {
		return false
	}
	if m.AdminDisabled() {
		return false
	}
	if startedSock != "" {
		sc.mu.Lock()
		sc.socketPath = startedSock
		sc.mu.Unlock()
	}
	if err := m.reconnectSharedConnForHost(rctx, sc, sshClient, own, matchedHostID); err != nil {
		return false
	}
	if m.cfg.AfterRollbackReconnect != nil {
		m.cfg.AfterRollbackReconnect(sc.key.Fingerprint, sc.key.Username)
	}

	// Use the actual running daemon's hello version/release for DB state & banner.
	actualVer := rbCand.Version
	actualRel := rbCand.Release
	sc.mu.Lock()
	if sc.hello != nil {
		if sc.hello.Version != "" {
			actualVer = sc.hello.Version
		}
		if sc.hello.Release > 0 {
			actualRel = sc.hello.Release
		}
	}
	activeRefs := make([]*hostRef, 0, len(sc.hostRefs))
	for _, r := range sc.hostRefs {
		cp := *r
		activeRefs = append(activeRefs, &cp)
	}
	sc.mu.Unlock()
	if actualVer == "" {
		actualVer = prevVer
	}
	if actualRel == 0 {
		actualRel = prevRel
	}

	failBanner := encodeLastError(&OpFailure{
		Code:            "update_failed",
		TargetVersion:   badVer,
		FallbackVersion: actualVer,
		MachineID:       machineID,
	})
	m.policyMu.RLock()
	if m.adminDisabled.Load() {
		m.policyMu.RUnlock()
		return false
	}
	m.mu.Lock()
	stillReg := !m.closed && m.conns[sc.key] == sc
	m.mu.Unlock()
	if !stillReg {
		m.policyMu.RUnlock()
		return false
	}
	now := time.Now().Unix()
	for _, ref := range activeRefs {
		_, _ = m.store.UpdateCorraldRunningIfIdle(
			context.Background(), ref.HostID, sc.key.Fingerprint, sc.key.Username, m.gatewayID,
			actualVer, actualRel, "", machineID, nil, now, false, &failBanner,
		)
	}
	m.policyMu.RUnlock()
	if firstHostID > 0 {
		m.recordUpdateNotices(sc, firstHostID, actualVer, badVer, badRel, false, nil)
	}
	return true
}

func (m *Manager) tryRestartSharedConn(sc *sharedConn, refs []*hostRef) bool {
	if m.AdminDisabled() {
		return false
	}
	rctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	sshClient, relFn, matchedHostID, err := m.acquireMatchingSSHWithHostID(rctx, sc.key, refs)
	if err != nil {
		return false
	}
	own := newSSHOwnership(relFn)
	defer own.releaseIfOwned()

	if m.AdminDisabled() {
		return false
	}
	// Try direct reconnect first (e.g. transient SSH blip while daemon kept running).
	if err := m.reconnectSharedConnForHost(rctx, sc, sshClient, own, matchedHostID); err == nil {
		return true
	} else if errors.Is(err, ErrAdminDisabled) {
		return false
	}

	firstHostID := matchedHostID
	if firstHostID == 0 && len(refs) > 0 {
		firstHostID = refs[0].HostID
	}

	// B-1: Always probe host + read failed.json + choose binary via the single
	// unified SelectStartBinary entrypoint so auto-restart NEVER relaunches a
	// blacklisted release via the shared symlink.
	probe, cand, _, selErr := m.resolveStartBinary(rctx, sshClient, nil, firstHostID, sc.key.Fingerprint, sc.key.Username, nil, sc, StartSelectOptions{})
	if selErr != nil || probe == nil || probe.HasTombstone || cand.Path == "" {
		return false
	}
	sc.mu.Lock()
	sc.libDir = probe.LibDir
	sc.stateDir = probe.StateDir
	sc.homeDir = probe.Home
	sc.uid = probe.UIDInt64()
	sc.machineID = probe.MachineID
	if probe.Arch != "" {
		sc.arch = probe.Arch
	}
	sc.mu.Unlock()

	if m.AdminDisabled() {
		return false
	}
	if allowed, _ := m.checkColdStartCandidateScope(rctx, sshClient, sc, firstHostID, sc.key.Fingerprint, sc.key.Username, cand); !allowed {
		return false
	}
	_, sock, fail := RunServeWithRetry(rctx, sshClient, cand.Path, m.gatewayID, probe.MachineID, probe.OS, probe.Arch, m.busyRetry)
	if fail != nil {
		return false
	}
	if m.AdminDisabled() {
		if len(refs) > 0 && m.store != nil {
			if ch, cerr := m.store.CorraldHostByID(rctx, refs[0].HostID); cerr == nil {
				m.handleAdminDisabledOnConnect(rctx, refs[0].OwnerID, refs[0].HostID, refs[0].CorralUser, sc.key.Fingerprint, sc.key.Username, sshClient, ch)
			}
		}
		return false
	}
	if sock != "" {
		sc.mu.Lock()
		sc.socketPath = sock
		sc.mu.Unlock()
	}
	return m.reconnectSharedConnForHost(rctx, sc, sshClient, own, matchedHostID) == nil
}

func (m *Manager) evaluateUpdateAfterConnect(
	ctx context.Context,
	userID, hostID int64,
	corralUser, fp, sshUser string,
	probe *HostProbe,
	failedReleases []int64,
) {
	dist := m.Dist()
	if dist == nil || m.AdminDisabled() {
		return
	}
	sc := m.sharedConnForHost(hostID, fp, sshUser)
	if sc == nil {
		return
	}
	sc.mu.Lock()
	hello := sc.hello
	alreadyUpdating := sc.updating
	scFailed := slices.Clone(sc.failedReleases)
	scArch := sc.arch
	sc.mu.Unlock()
	if hello == nil || alreadyUpdating {
		return
	}
	targetArch := scArch
	if probe != nil && probe.Arch != "" {
		targetArch = probe.Arch
	}

	ch, err := m.store.CorraldHostByID(ctx, hostID)
	if err != nil {
		return
	}
	switch ch.State {
	case "", StateOff, StateRemoving, StateRemovePending, StateRebind, StateInstalling, StateUpdating:
		return
	}
	if !CheckBinding(toSnapshot(ch), fp, sshUser, m.gatewayID) {
		return
	}
	m.setColdStartPending(hostID, nil)

	consented, ok := parseManifestJSON(ch.ManifestJSON)
	if !ok {
		return
	}

	// If the currently running daemon ALREADY grew beyond consented scope (Item 6):
	// auto-extend when every added item is low risk (union onto consented, in a
	// single tx with audit + history, refusing rebind/binding drift); on failed
	// CAS re-read stored record instead of carrying on from hello.Manifest.
	if runningAdded := proto.ScopeGrew(consented, hello.Manifest); len(runningAdded) > 0 {
		if proto.AllScopeItemsLowRisk(runningAdded) {
			nextManifest, actualAdded := proto.ExtendManifestWithLowRisk(consented, hello.Manifest)
			mb, merr := proto.MarshalManifest(nextManifest)
			if merr != nil || len(actualAdded) == 0 {
				return
			}
			oldMJ := ch.ManifestJSON
			fromVer := ch.Version
			_, hostName, _ := m.store.HostMeta(ctx, hostID)
			casOK, casErr := m.store.ApplyCorraldAutoScopeExtension(ctx, store.CorraldAutoScopeExtendParams{
				HostID:               hostID,
				HostName:             hostName,
				ExpectedManifestJSON: oldMJ,
				NextManifestJSON:     string(mb),
				BoundFingerprint:     ch.BoundFingerprint,
				BoundUsername:        ch.BoundUsername,
				BoundGateway:         ch.BoundGateway,
				FromVersion:          fromVer,
				ToVersion:            hello.Version,
				Added:                actualAdded,
			})
			if casErr != nil || !casOK {
				// Re-read the stored record instead of carrying on from hello.Manifest.
				fresh, ferr := m.store.CorraldHostByID(ctx, hostID)
				if ferr != nil {
					return
				}
				switch fresh.State {
				case "", StateOff, StateRemoving, StateRemovePending, StateRebind, StateInstalling, StateUpdating:
					return
				}
				if !CheckBinding(toSnapshot(fresh), fp, sshUser, m.gatewayID) {
					return
				}
				freshConsented, hasFresh := parseManifestJSON(fresh.ManifestJSON)
				if !hasFresh {
					return
				}
				if stillAdded := proto.ScopeGrew(freshConsented, hello.Manifest); len(stillAdded) > 0 {
					if !proto.AllScopeItemsLowRisk(stillAdded) {
						helloHash, _ := proto.ManifestSHA256(hello.Manifest)
						m.notifyScopeConsentNeededForHost(ctx, hostID, hello.Version, helloHash, stillAdded)
					}
					return
				}
				ch = fresh
				consented = freshConsented
			} else {
				ch.ManifestJSON = string(mb)
				consented = nextManifest
				m.postAutoScopeNotifyAndSyncPeers(sc, hostID, fromVer, hello.Version, hello.Release, hello.Manifest, actualAdded, false)
			}
		} else {
			helloHash, _ := proto.ManifestSHA256(hello.Manifest)
			m.notifyScopeConsentNeededForGroup(sc, hostID, hello.Version, helloHash, hello.Manifest)
			return
		}
	}

	allFailed := mergeReleaseLists(failedReleases, scFailed, ch.FailedReleases)
	dec := DecideUpdate(hello.Release, hello.Protocol, consented, dist.Release, dist.Manifest, allFailed, m.protoMin, m.protoMax)
	if dec.Action == UpdateAuto && !dist.ManifestVerifiedForArch(targetArch) {
		// Dist manifest.json is unbound or mismatched with the target binary:
		// never allow automatic update; treat as high-risk requiring explicit consent.
		if m.log != nil {
			m.log.Warn("corrald dist manifest not verified for arch; blocking auto-update", "host_id", hostID, "arch", targetArch, "version", dist.Version)
		}
		added := slices.Clone(dec.Added)
		if !slices.Contains(added, "manifest:unverified") {
			added = append(added, "manifest:unverified")
		}
		for _, hid := range m.sharedGroupHostIDs(sc, hostID) {
			m.notifyScopeConsentNeededForHost(ctx, hid, dist.Version, dist.ManifestHash, added)
		}
		return
	}
	switch dec.Action {
	case UpdateIncompatible:
		_, _ = m.store.SetCorraldIncompatibleIfIdle(ctx, hostID, hello.Version, hello.Release, "")
		m.closeSharedConn(sc, true)
	case UpdateNeedConsent:
		m.notifyScopeConsentNeededForGroup(sc, hostID, dist.Version, dist.ManifestHash, dist.Manifest)
	case UpdateAuto:
		if EffectiveUserState(toSnapshot(ch), userID) == StatePaused || slices.Contains(ch.PausedUsers, userID) {
			return
		}
		// Shared daemon auto-update is allowed ONLY when target dist is
		// low-risk-only (or no-growth) for EVERY active host sharing sc.
		allowed, blocked := m.checkGroupAutoUpdateAllowed(ctx, sc, hostID, dist.Manifest)
		if !allowed {
			for _, b := range blocked {
				m.notifyScopeConsentNeededForHost(ctx, b.hostID, dist.Version, dist.ManifestHash, b.added)
			}
			return
		}
		_, _ = m.launchUpdateOp(ctx, userID, hostID, corralUser, fp, sshUser, ch, dist, "", false)
	}
}

// reEvaluateGroupUpdateAfterConsent immediately re-runs the shared-group
// update decision after a consent write (e.g. when the sole blocker of a
// shared daemon auto-update consents to the running version), using the same
// code path as after SSH connect.
func (m *Manager) reEvaluateGroupUpdateAfterConsent(userID, hostID int64, corralUser, fp, sshUser string) {
	if m == nil || m.store == nil || m.AdminDisabled() || hostID <= 0 {
		return
	}
	sc := m.sharedConnForHost(hostID, fp, sshUser)
	if sc == nil {
		return
	}
	if fp == "" {
		fp = sc.key.Fingerprint
	}
	if sshUser == "" {
		sshUser = sc.key.Username
	}
	evalCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.evaluateUpdateAfterConnect(evalCtx, userID, hostID, corralUser, fp, sshUser, nil, nil)
}

func (m *Manager) reconcileHost(
	ctx context.Context,
	userID, hostID int64,
	corralUser, fp, sshUser string,
	sshClient *ssh.Client,
	ch *store.CorraldHost,
	activeOp *store.CorraldOp,
) {
	// Reconcile repairs what a dead process left behind. An op this process is
	// running is not that, even if the caller read it from the database after
	// its own in-memory check (the op registers in memory before its row is
	// written and finishes its row before it unregisters); and a closed
	// manager no longer owns anything, so a callback still running on it must
	// not finish the next manager's op.
	if m.reconcileMustSkip(hostID, activeOp) {
		return
	}
	probe, err := m.probeHost(ctx, sshClient)
	if err != nil {
		return
	}
	opID := ""
	opKind := ""
	if activeOp != nil {
		opID = activeOp.ID
		opKind = activeOp.Kind
	}
	files := ReadHostStateFiles(ctx, sshClient, probe, opID)
	if files.Failed != nil {
		_ = m.store.RecordCorraldFailedReleasesForHosts(ctx, m.sharedGroupHostIDs(nil, hostID), files.Failed.ReleaseList())
		ch.FailedReleases = mergeReleaseLists(ch.FailedReleases, files.Failed.ReleaseList())
	}

	daemonRunning := false
	if probe.HasSymlink {
		if sres, serr := runSSH(ctx, sshClient, StatusCommand(probe.CurrentBin), 8192, sshx.ExecOptions{}); serr == nil || sres.Ended {
			sf := ParseKeyValues(sres.Out)
			daemonRunning = sf["state"] == proto.StateRunning || sf["state"] == proto.StateDraining
		}
	}

	obs := HostObservedState{
		HasTombstone:   probe.HasTombstone,
		HasInstall:     probe.HasInstall || files.Install != nil,
		DaemonRunning:  daemonRunning,
		LeftoverStages: probe.Stages,
	}
	if files.Install != nil {
		obs.InstalledVer = files.Install.Version
		obs.InstalledRel = files.Install.Release
	}
	if files.Op != nil {
		obs.OpRecordResult = files.Op.Result
	}

	dec := ReconcileAfterRestart(ch.State, opKind, obs)

	// Fix13 Item #3: Clean ONLY this gateway's own interrupted op stage
	// (opID != "" && stageOpID == opID) via the already-installed verified
	// binary's `corrald clean-stage`. Never sweep stages when opID == "" or
	// stageOpID != opID so another gateway's in-progress upload, verification,
	// or selftest stage is never touched.
	for _, stage := range dec.CleanupStages {
		base := stage
		if idx := strings.LastIndexByte(stage, '/'); idx >= 0 {
			base = stage[idx+1:]
		}
		if !strings.HasPrefix(base, "stage-") {
			continue
		}
		stageOpID := strings.TrimPrefix(base, "stage-")
		if opID == "" || stageOpID != opID {
			continue
		}
		_, _ = runSSH(ctx, sshClient, CleanStageCommand(probe.CurrentBin, "", stage, stageOpID), 4096, sshx.ExecOptions{})
	}

	writeReconciled := func(opToFinalize *store.CorraldOp) {
		if m.reconcileMustSkip(hostID, activeOp) {
			return
		}
		_, _ = m.store.UpdateCorraldHostForReconcile(ctx, ch, opToFinalize, opID)
	}

	if m.reconcileMustSkip(hostID, activeOp) {
		return
	}
	switch dec.Action {
	case ReconcileFinishRemove:
		out := RunUninstallWithRetry(ctx, sshClient, m.Dist(), probe, opID, m.busyRetry, nil)
		switch out.Result {
		case "removed":
			// Fix11 Item #5: Bump per-account removal generation on automatic
			// recovery uninstall just like every other account removal path.
			m.recordAccountRemoval(accountKey{Fingerprint: fp, Username: sshUser})
			_ = m.store.CorraldResetHosts(ctx, m.sharedGroupHostIDs(nil, hostID), opID)
			ch.State = StateOff
			ch.Version = ""
			ch.Release = 0
			ch.Files = []string{}
			ch.ActiveOpID = ""
			ch.LastError = ""
			if activeOp != nil {
				activeOp.State = OpDone
				activeOp.Detail = encodeOpDetail(opDetailPayload{Result: "removed"})
			}
			writeReconciled(activeOp)
		case "partial":
			ch.State = StateError
			ch.ActiveOpID = ""
			ch.LastError = encodeLastError(&OpFailure{Code: "partial", Left: out.Left})
			if activeOp != nil {
				activeOp.State = OpFailed
				activeOp.ErrorCode = "partial"
				activeOp.Detail = encodeOpDetail(opDetailPayload{Result: "partial", Left: out.Left})
			}
			writeReconciled(activeOp)
		case "stop_failed":
			ch.State = StateError
			ch.ActiveOpID = ""
			ch.LastError = encodeLastError(&OpFailure{Code: "stop_failed", PID: out.PID, Detail: out.Detail})
			if activeOp != nil {
				activeOp.State = OpFailed
				activeOp.ErrorCode = "stop_failed"
				activeOp.Detail = encodeOpDetail(opDetailPayload{Result: "stop_failed", PID: out.PID, Message: out.Detail})
			}
			writeReconciled(activeOp)
		default:
			ch.State = StateRemovePending
			ch.ActiveOpID = ""
			writeReconciled(nil)
		}

	case ReconcileMarkOff:
		ch.State = StateOff
		ch.Version = ""
		ch.Release = 0
		ch.Files = []string{}
		ch.ActiveOpID = ""
		var opFin *store.CorraldOp
		if activeOp != nil && dec.OpFinalState != "" {
			activeOp.State = dec.OpFinalState
			activeOp.ErrorCode = dec.OpErrorCode
			opFin = activeOp
		}
		writeReconciled(opFin)

	case ReconcileMarkOpFailed:
		ch.State = dec.NextState
		ch.ActiveOpID = ""
		if dec.OpErrorCode != "" {
			ch.LastError = encodeLastError(&OpFailure{Code: dec.OpErrorCode})
		}
		if activeOp != nil {
			activeOp.State = dec.OpFinalState
			activeOp.ErrorCode = dec.OpErrorCode
		}
		writeReconciled(activeOp)

	case ReconcileConnect, ReconcileStartDaemon:
		if files.Install != nil {
			ch.Version = files.Install.Version
			ch.Release = files.Install.Release
			ch.Files = files.Install.Files
		}
		if ch.BoundFingerprint == "" && fp != "" {
			ch.BoundFingerprint = fp
		}
		if ch.BoundUsername == "" && sshUser != "" {
			ch.BoundUsername = sshUser
		}
		if ch.BoundGateway == "" {
			ch.BoundGateway = m.gatewayID
		}
		ch.State = dec.NextState
		ch.ActiveOpID = ""
		ch.MachineID = probe.MachineID
		var opFin *store.CorraldOp
		if activeOp != nil && dec.OpFinalState != "" {
			activeOp.State = dec.OpFinalState
			activeOp.ErrorCode = dec.OpErrorCode
			opFin = activeOp
		}
		writeReconciled(opFin)
	}
}

// --- Helpers ---

type postUpdateCrashWindow struct {
	ReadyAt   int64
	TargetVer string
	TargetRel int64
}

// computePostUpdateCrashWindow records ONLY the actual running daemon's
// version/release and window start timestamp when an upgrade succeeded
// (actualRel > prevRel). The rollback target is NOT pre-stored here — it is
// computed dynamically at rollback time by SelectStartBinary (highest
// installed, non-failed release strictly below TargetRel).
func computePostUpdateCrashWindow(readyAt int64, actualVer string, actualRel, prevRel int64) postUpdateCrashWindow {
	if actualRel <= 0 || actualRel <= prevRel {
		return postUpdateCrashWindow{}
	}
	return postUpdateCrashWindow{
		ReadyAt:   readyAt,
		TargetVer: actualVer,
		TargetRel: actualRel,
	}
}

// markRebindIfMismatch is the single gateway entrypoint for marking a host as
// StateRebind upon observing an identity mismatch. It uses an atomic CAS SQL
// update verifying both that the row's current binding still equals the
// caller's expected binding AND that it mismatches the observed identity, so
// neither concurrent reinstalls nor stale callbacks with an outdated observed
// identity can clobber a newer binding. Detaches only when the SQL update took effect.
func (m *Manager) markRebindIfMismatch(
	ctx context.Context,
	hostID int64,
	expectedBoundFP, expectedBoundUser, expectedBoundGW string,
	observedFP, observedUser string,
	includeInstalling bool,
	source string,
) bool {
	if m.cfg.BeforeRebindMark != nil {
		m.cfg.BeforeRebindMark(hostID, source)
	}
	changed, _ := m.store.MarkCorraldRebindIfMismatch(
		ctx, hostID,
		expectedBoundFP, expectedBoundUser, expectedBoundGW,
		observedFP, observedUser, m.gatewayID,
		includeInstalling,
	)
	if changed {
		m.detachHost(hostID)
	}
	return changed
}

// resolveStartBinary is the single gateway entrypoint for choosing which
// corrald binary to start on a host (first start, OnHostConnected, Retry,
// auto-restart, cold-start update, rollback). It always reads the host's
// actual files (probing fresh when probe == nil) and failed.json, unions them
// with gateway DB and sharedConn failed releases, and calls SelectStartBinary.
func (m *Manager) resolveStartBinary(
	ctx context.Context,
	sshClient *ssh.Client,
	probe *HostProbe,
	hostID int64,
	fp, sshUser string,
	ch *store.CorraldHost,
	sc *sharedConn,
	opts StartSelectOptions,
) (*HostProbe, StartCandidate, []int64, error) {
	if probe == nil {
		var err error
		probe, err = m.probeHost(ctx, sshClient)
		if err != nil {
			return nil, StartCandidate{}, nil, err
		}
	}
	if probe.HasTombstone {
		return probe, StartCandidate{}, nil, errors.New(proto.ErrRemoving)
	}
	files := ReadHostStateFiles(ctx, sshClient, probe, "")
	var hostFailed []int64
	if files.Failed != nil {
		hostFailed = files.Failed.ReleaseListForBootID(m.hostBootID(ctx, sshClient, sc))
		if len(hostFailed) > 0 && hostID > 0 {
			_ = m.store.RecordCorraldFailedReleasesForHosts(context.Background(), m.sharedGroupHostIDs(sc, hostID), hostFailed)
		}
	}
	var dbFailed []int64
	if ch != nil {
		dbFailed = ch.FailedReleases
	} else if hostID > 0 {
		if fresh, err := m.store.CorraldHostByID(context.Background(), hostID); err == nil {
			dbFailed = fresh.FailedReleases
		}
	}
	var memFailed []int64
	if sc != nil {
		sc.mu.Lock()
		if len(hostFailed) > 0 {
			sc.addFailedReleasesLocked(hostFailed)
		}
		memFailed = slices.Clone(sc.failedReleases)
		sc.mu.Unlock()
	}
	allFailed := mergeReleaseLists(hostFailed, dbFailed, memFailed)
	if ch != nil {
		ch.FailedReleases = allFailed
	}
	cand, ok := SelectStartBinary(probe, allFailed, opts)
	if !ok || cand.Path == "" {
		return probe, StartCandidate{}, allFailed, errors.New("no eligible non-failed corrald binary available")
	}
	return probe, cand, allFailed, nil
}

func (m *Manager) probeHost(ctx context.Context, c *ssh.Client) (*HostProbe, error) {
	if m.cfg.ProbeOverride != nil {
		return m.cfg.ProbeOverride(ctx, c)
	}
	return ProbeHost(ctx, c)
}

// acquireMatchingSSH acquires an SSH connection for one of refs, strictly
// verifying that the returned (fingerprint, sshUser) matches wantKey (Item 1).
// Any host ref whose identity changed is conditionally marked StateRebind via
// MarkCorraldRebindIfMismatch and detached from wantKey rather than attached
// back into the original shared group.
func (m *Manager) acquireMatchingSSH(ctx context.Context, wantKey connKey, refs []*hostRef) (*ssh.Client, func(), error) {
	c, rel, _, err := m.acquireMatchingSSHWithHostID(ctx, wantKey, refs)
	return c, rel, err
}

func (m *Manager) acquireMatchingSSHWithHostID(ctx context.Context, wantKey connKey, refs []*hostRef) (*ssh.Client, func(), int64, error) {
	var lastErr error
	for _, ref := range refs {
		c, rel, fp, sshUser, err := m.ssh.AcquireSSH(ctx, ref.OwnerID, ref.HostID)
		if err != nil || c == nil {
			lastErr = err
			continue
		}
		if fp != wantKey.Fingerprint || sshUser != wantKey.Username {
			// Host address/key/username changed: never attach to the old shared group!
			if rel != nil {
				rel()
			}
			// Atomic CAS SQL: only marks rebind if the row is still bound to
			// wantKey (never clobbers a host already rebound to a newer identity B)
			// and is not installing/terminal.
			if m.cfg.BeforeRebindMark != nil {
				m.cfg.BeforeRebindMark(ref.HostID, "acquire_matching_ssh")
			}
			changed, _ := m.store.MarkCorraldRebindIfMismatch(
				context.Background(), ref.HostID,
				wantKey.Fingerprint, wantKey.Username, m.gatewayID,
				fp, sshUser, m.gatewayID,
				false,
			)
			if changed {
				m.detachHost(ref.HostID)
			} else {
				m.detachHostFromKey(ref.HostID, wantKey)
			}
			lastErr = ErrInvalidState
			continue
		}
		return c, rel, ref.HostID, nil
	}
	if lastErr == nil {
		lastErr = ErrNotConnected
	}
	return nil, nil, 0, lastErr
}

type shareableCandidate struct {
	key              connKey
	sc               *sharedConn
	client           *Client
	hello            *proto.HelloResult
	stateDir         string
	sockPath         string
	machineID        string
	token            string
	runtimeTokenPath string
	bootID           string
	hostname         string
	failedRels       []int64
}

func (m *Manager) nextSharedConnKeyLocked(fp, sshUser string) connKey {
	m.nextSharedID++
	return connKey{
		Fingerprint: fp,
		Username:    sshUser,
		SharedID:    m.nextSharedID,
	}
}

func (m *Manager) findShareableConnByTokenLocked(fp, sshUser, token, bootID, hostname, runtimeTokenPath string) (connKey, *sharedConn) {
	if fp == "" || sshUser == "" || token == "" {
		return connKey{}, nil
	}
	for k, existing := range m.conns {
		if k.Fingerprint != fp || k.Username != sshUser || !k.shareable() || existing == nil {
			continue
		}
		existing.mu.Lock()
		tok := existing.instanceToken
		exBoot := existing.bootID
		exHost := existing.hostname
		exRT := existing.runtimeTokenPath
		existing.mu.Unlock()
		if !daemon.InstanceTokensEqual(tok, token) {
			continue
		}
		if (exBoot != "" || bootID != "") && exBoot != bootID {
			continue
		}
		// Hostname and runtimeTokenPath are auxiliary signals (Review #7) and
		// must not split an otherwise matching (instance_token, boot_id) instance.
		_ = exHost
		_ = exRT
		_ = hostname
		_ = runtimeTokenPath
		return k, existing
	}
	return connKey{}, nil
}

func (m *Manager) shareableCandidatesForAccount(fp, sshUser string) []shareableCandidate {
	if fp == "" || sshUser == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []shareableCandidate
	for k, sc := range m.conns {
		if k.Fingerprint != fp || k.Username != sshUser || !k.shareable() || sc == nil {
			continue
		}
		sc.mu.Lock()
		live := sc.client != nil && !sc.client.Closed()
		tok, tokOK := daemon.NormalizeInstanceToken(sc.instanceToken)
		if !tokOK && sc.hello != nil {
			tok, tokOK = daemon.NormalizeInstanceToken(sc.hello.InstanceToken)
		}
		rtPath := sc.runtimeTokenPath
		bootID := sc.bootID
		hostname := sc.hostname
		if sc.hello != nil {
			if rtPath == "" {
				rtPath = sc.hello.RuntimeTokenPath
			}
			if bootID == "" {
				bootID = sc.hello.BootID
			}
			if hostname == "" {
				hostname = sc.hello.Hostname
			}
		}
		if live && tokOK && sc.stateDir != "" {
			out = append(out, shareableCandidate{
				key:              k,
				sc:               sc,
				client:           sc.client,
				hello:            sc.hello,
				stateDir:         sc.stateDir,
				sockPath:         sc.socketPath,
				machineID:        sc.machineID,
				token:            tok,
				runtimeTokenPath: rtPath,
				bootID:           bootID,
				hostname:         hostname,
				failedRels:       slices.Clone(sc.failedReleases),
			})
		}
		sc.mu.Unlock()
	}
	return out
}

// matchShareableCandidate searches live shareable connections for (fp, sshUser)
// and verifies over the caller's own sshClient both the instance token (state
// dir + non-shared local runtime dir) and non-shared kernel host identity
// (boot_id + hostname) so cloned hosts sharing an NFS home directory never
// share a connection.
func (m *Manager) matchShareableCandidate(ctx context.Context, fp, sshUser string, sshClient *ssh.Client) (*shareableCandidate, string) {
	cands := m.shareableCandidatesForAccount(fp, sshUser)
	if len(cands) == 0 {
		return nil, ""
	}
	for i := range cands {
		cand := &cands[i]
		if m.verifyHostMatchesInstanceWithSocket(ctx, sshClient, cand.stateDir, cand.token, cand.runtimeTokenPath, cand.bootID, cand.hostname, cand.sockPath, false) {
			return cand, cand.token
		}
	}
	return nil, ""
}

// readInstanceToken reads <stateDir>/instance-token over the caller's own SSH
// connection via SFTP (capped at daemon.MaxInstanceTokenFileBytes) and
// validates its format. Returns "" if stateDir is empty, unreadable, or invalid.
func (m *Manager) readInstanceToken(ctx context.Context, sshClient *ssh.Client, stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return m.readInstanceTokenAtPath(ctx, sshClient, path.Clean(stateDir)+"/"+daemon.InstanceTokenFileName)
}

func (m *Manager) readInstanceTokenAtPath(ctx context.Context, sshClient *ssh.Client, tokenPath string) string {
	tokenPath = strings.TrimSpace(tokenPath)
	if tokenPath == "" || !strings.HasPrefix(tokenPath, "/") || strings.ContainsAny(tokenPath, "\x00\r\n") {
		return ""
	}
	cleanPath := path.Clean(tokenPath)
	if m != nil && m.cfg.InstanceTokenOverride != nil {
		raw, err := m.cfg.InstanceTokenOverride(ctx, sshClient, cleanPath)
		if err != nil {
			return ""
		}
		tok, ok := daemon.NormalizeInstanceToken(raw)
		if !ok {
			return ""
		}
		return tok
	}
	if sshClient == nil {
		return ""
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	b, err := sftpReadFile(rctx, sshClient, cleanPath, daemon.MaxInstanceTokenFileBytes)
	if err != nil {
		return ""
	}
	tok, ok := daemon.NormalizeInstanceToken(string(b))
	if !ok {
		return ""
	}
	return tok
}

func (m *Manager) readHostRuntimeIdentity(ctx context.Context, sshClient *ssh.Client) (bootID, hostname string, err error) {
	if m != nil && m.cfg.HostRuntimeIDOverride != nil {
		return m.cfg.HostRuntimeIDOverride(ctx, sshClient)
	}
	if sshClient == nil {
		return "", "", ErrNotConnected
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if b, berr := sftpReadFile(rctx, sshClient, "/proc/sys/kernel/random/boot_id", 256); berr == nil {
		bootID = strings.TrimSpace(string(b))
	}
	if h, herr := sftpReadFile(rctx, sshClient, "/proc/sys/kernel/hostname", 256); herr == nil {
		hostname = strings.TrimSpace(string(h))
	}
	return bootID, hostname, nil
}

func computeInstanceID(instanceToken, bootID string) string {
	tok, ok := daemon.NormalizeInstanceToken(instanceToken)
	if !ok {
		return ""
	}
	sum := sha256.Sum256([]byte("corrald-instance-v1:" + strings.TrimSpace(bootID) + ":" + tok))
	return hex.EncodeToString(sum[:16])
}

func (m *Manager) hostBootID(ctx context.Context, sshClient *ssh.Client, sc *sharedConn) string {
	if sc != nil {
		sc.mu.Lock()
		b := sc.bootID
		sc.mu.Unlock()
		if b != "" {
			return b
		}
	}
	if sshClient != nil {
		if b, _, err := m.readHostRuntimeIdentity(ctx, sshClient); err == nil && b != "" {
			return b
		}
	}
	return ""
}

func (m *Manager) recordFailedOnHost(ctx context.Context, sshClient *ssh.Client, sc *sharedConn, home string, uid int64, failedPath string, release int64, reason string) error {
	return RecordFailedOnHostWithBootID(ctx, sshClient, home, uid, failedPath, release, reason, m.hostBootID(ctx, sshClient, sc))
}

func (m *Manager) verifyLegacyDaemonTokenChallenge(ctx context.Context, sshClient *ssh.Client, socketPath, wantToken string) bool {
	if sshClient == nil || socketPath == "" || wantToken == "" {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cl, err := Dial(cctx, sshClient, socketPath, nil)
	if err != nil {
		return false
	}
	defer cl.Close()
	h, err := cl.Hello(cctx, proto.HelloParams{
		Gateway:        m.gatewayID,
		GatewayVersion: m.gatewayVersion,
		ProtoMin:       m.protoMin,
		ProtoMax:       m.protoMax,
	})
	return err == nil && h != nil && daemon.InstanceTokensEqual(h.InstanceToken, wantToken)
}

// verifyHostMatchesInstanceWithSocket confirms over sshClient that the remote endpoint
// is the exact same OS instance as the target daemon by anchoring on:
//  1. <stateDir>/instance-token == wantToken
//  2. /proc/sys/kernel/random/boot_id == wantBootID (when reported by daemon)
//
// Hostname and runtimeTokenPath are auxiliary signals (Review #7): a live
// hostname change or cleanup of /run/user/<uid> or /tmp must not reject the
// same instance when boot_id + instance_token match, while an active conflict
// in runtimeTokenPath (a different valid token) still rejects.
//
// For legacy daemons that report instance_token without boot_id or
// runtime_token_path (Review #8), it also requires a live daemon response to
// an instance_token challenge over this sshClient's host-local Unix socket, so
// shared-NFS clones without that daemon cannot attach via the home token file
// alone.
func (m *Manager) verifyHostMatchesInstanceWithSocket(
	ctx context.Context,
	sshClient *ssh.Client,
	stateDir, wantToken, wantRuntimeTokenPath, wantBootID, wantHostname, socketPath string,
	liveVerified bool,
) bool {
	if stateDir == "" {
		return false
	}
	sshTok := m.readInstanceToken(ctx, sshClient, stateDir)
	if !daemon.InstanceTokensEqual(sshTok, wantToken) {
		return false
	}
	if wantBootID != "" {
		gotBoot, _, err := m.readHostRuntimeIdentity(ctx, sshClient)
		if err != nil || gotBoot != wantBootID {
			return false
		}
	}
	cleanStateDir := path.Clean(stateDir)
	rtPath := strings.TrimSpace(wantRuntimeTokenPath)
	if rtPath != "" {
		cleanRT := path.Clean(rtPath)
		// Runtime token path must be clean, absolute, and NOT inside stateDir
		// (which may live on shared NFS home).
		if !strings.HasPrefix(cleanRT, "/") || strings.ContainsAny(rtPath, "\x00\r\n") ||
			cleanRT == cleanStateDir || strings.HasPrefix(cleanRT, cleanStateDir+"/") {
			return false
		}
		rtTok := m.readInstanceTokenAtPath(ctx, sshClient, cleanRT)
		if rtTok != "" {
			if !daemon.InstanceTokensEqual(rtTok, wantToken) {
				return false
			}
		} else if wantBootID == "" {
			// Without kernel boot_id, the non-shared runtime token file is the
			// sole local discriminator against shared-home clones.
			return false
		}
	}
	if wantBootID == "" && rtPath == "" && !liveVerified {
		// Review #8: Legacy daemon reports neither boot_id nor runtime_token_path.
		// Require a live instance_token challenge over this SSH connection's
		// local Unix socket so shared-NFS clones without the daemon cannot attach.
		if !m.verifyLegacyDaemonTokenChallenge(ctx, sshClient, socketPath, wantToken) {
			return false
		}
	}
	_ = wantHostname
	return true
}

func (m *Manager) tryAdoptPeerVerified(ctx context.Context, userID, hostID int64, fp, sshUser string, sshClient *ssh.Client) *store.CorraldHost {
	peers, err := m.store.CorraldPeersByBinding(ctx, fp, sshUser)
	if err != nil || len(peers) == 0 {
		return nil
	}
	for _, p := range peers {
		if p.HostID == hostID {
			continue
		}
		if p.State == StateRunning || p.State == StateStopped || p.State == StateLost || p.State == StateUpdating {
			src, err := m.store.CorraldHostByID(ctx, p.HostID)
			if err != nil || src.BoundGateway != m.gatewayID {
				continue
			}
			// Require a live shareable peer whose runtime instance token AND
			// non-shared local host identity (runtime token path, boot_id,
			// hostname) match over THIS user's SSH connection so cloned hosts
			// (even with shared NFS home) never adopt each other.
			sc := m.sharedConnForHost(p.HostID, fp, sshUser)
			if sc == nil || !sc.key.shareable() {
				continue
			}
			sc.mu.Lock()
			live := sc.client != nil && !sc.client.Closed()
			scTok := sc.instanceToken
			scStateDir := sc.stateDir
			scSockPath := sc.socketPath
			scRT := sc.runtimeTokenPath
			scBoot := sc.bootID
			scHost := sc.hostname
			sc.mu.Unlock()
			if !live || scStateDir == "" {
				continue
			}
			if !m.verifyHostMatchesInstanceWithSocket(ctx, sshClient, scStateDir, scTok, scRT, scBoot, scHost, scSockPath, false) {
				continue
			}
			adopted := &store.CorraldHost{
				HostID:            hostID,
				State:             src.State,
				ConsentBy:         src.ConsentBy,
				ConsentAt:         src.ConsentAt,
				BoundFingerprint:  src.BoundFingerprint,
				BoundUsername:     src.BoundUsername,
				BoundGateway:      src.BoundGateway,
				ManifestJSON:      src.ManifestJSON,
				Version:           src.Version,
				Release:           src.Release,
				MachineID:         src.MachineID,
				SocketPath:        src.SocketPath,
				Files:             slices.Clone(src.Files),
				PausedUsers:       []int64{},
				FailedReleases:    slices.Clone(src.FailedReleases),
				UpdatedFromVer:    src.UpdatedFromVer,
				UpdatedFromRel:    src.UpdatedFromRel,
				UpdatedFromTarget: src.UpdatedFromTarget,
				UpdateTargetVer:   src.UpdateTargetVer,
				UpdateTargetRel:   src.UpdateTargetRel,
				UpdateReadyAt:     src.UpdateReadyAt,
				UpdateCrashCount:  src.UpdateCrashCount,
				LastOKAt:          src.LastOKAt,
			}
			if inserted, err := m.store.InsertCorraldHostIfAbsent(ctx, adopted); err == nil {
				if inserted {
					return adopted
				}
				if existing, gerr := m.store.CorraldHostByID(ctx, hostID); gerr == nil {
					return existing
				}
			}
		}
	}
	return nil
}

func (m *Manager) removeHostRefFromConn(hostID int64, sc *sharedConn) {
	if sc == nil {
		return
	}
	var (
		empty   bool
		client  *Client
		hasFeat bool
	)
	m.mutateWatchState(sc, []int64{hostID}, func() {
		delete(sc.hostRefs, hostID)
		empty = len(sc.hostRefs) == 0
		client = sc.client
		hasFeat = sc.hello != nil && sc.hello.HasFeature(proto.FeatureCodexAppServer)
	})
	m.forgetCodexHostOnConn(sc, hostID, client, hasFeat, !empty)
	if empty {
		m.closeSharedConn(sc, true)
	} else {
		m.scheduleWatchReconcile(sc)
	}
}

const peerAttachRetryCooldown = 500 * time.Millisecond

func cloneAdoptedCorraldHost(hostID int64, src *store.CorraldHost) *store.CorraldHost {
	return &store.CorraldHost{
		HostID:            hostID,
		State:             StateStopped,
		ConsentBy:         src.ConsentBy,
		ConsentAt:         src.ConsentAt,
		BoundFingerprint:  src.BoundFingerprint,
		BoundUsername:     src.BoundUsername,
		BoundGateway:      src.BoundGateway,
		ManifestJSON:      src.ManifestJSON,
		Version:           src.Version,
		Release:           src.Release,
		MachineID:         src.MachineID,
		SocketPath:        src.SocketPath,
		Files:             slices.Clone(src.Files),
		PausedUsers:       []int64{},
		FailedReleases:    slices.Clone(src.FailedReleases),
		UpdatedFromVer:    src.UpdatedFromVer,
		UpdatedFromRel:    src.UpdatedFromRel,
		UpdatedFromTarget: src.UpdatedFromTarget,
		UpdateTargetVer:   src.UpdateTargetVer,
		UpdateTargetRel:   src.UpdateTargetRel,
		UpdateReadyAt:     src.UpdateReadyAt,
		UpdateCrashCount:  src.UpdateCrashCount,
		LastOKAt:          src.LastOKAt,
	}
}

func (m *Manager) hasAdoptablePeer(ctx context.Context, hostID int64, fp, sshUser string) bool {
	if len(m.shareableCandidatesForAccount(fp, sshUser)) > 0 {
		return m.buildAdoptablePeerTemplate(ctx, hostID, fp, sshUser) != nil
	}
	return m.findUnattachedAdoptablePeer(ctx, hostID, fp, sshUser, "") != nil
}

func (m *Manager) isHostAttachedLive(hostID int64, fp, sshUser string) bool {
	sc := m.sharedConnForHost(hostID, fp, sshUser)
	if sc == nil {
		return false
	}
	sc.mu.Lock()
	live := sc.client != nil && !sc.client.Closed()
	sc.mu.Unlock()
	return live
}

func (m *Manager) findUnattachedAdoptablePeer(ctx context.Context, hostID int64, fp, sshUser, probeMachineID string) *store.CorraldHost {
	peers, err := m.store.CorraldPeersByBinding(ctx, fp, sshUser)
	if err != nil || len(peers) == 0 {
		return nil
	}
	for _, p := range peers {
		if p.HostID == hostID {
			continue
		}
		if p.State != StateRunning && p.State != StateStopped && p.State != StateLost && p.State != StateUpdating {
			continue
		}
		if m.isHostAttachedLive(p.HostID, fp, sshUser) {
			continue
		}
		src, err := m.store.CorraldHostByID(ctx, p.HostID)
		if err != nil || src.BoundGateway != m.gatewayID {
			continue
		}
		if probeMachineID != "" && src.MachineID != "" && !strings.EqualFold(src.MachineID, probeMachineID) {
			continue
		}
		return cloneAdoptedCorraldHost(hostID, src)
	}
	return nil
}

func (m *Manager) buildAdoptablePeerTemplate(ctx context.Context, hostID int64, fp, sshUser string) *store.CorraldHost {
	peers, err := m.store.CorraldPeersByBinding(ctx, fp, sshUser)
	if err != nil || len(peers) == 0 {
		return nil
	}
	for _, p := range peers {
		if p.HostID == hostID {
			continue
		}
		if p.State == StateRunning || p.State == StateStopped || p.State == StateLost || p.State == StateUpdating {
			src, err := m.store.CorraldHostByID(ctx, p.HostID)
			if err != nil || src.BoundGateway != m.gatewayID {
				continue
			}
			return cloneAdoptedCorraldHost(hostID, src)
		}
	}
	return nil
}

func (m *Manager) peerTemplateForConn(ctx context.Context, hostID int64, fp, sshUser string, sc *sharedConn, fallback *store.CorraldHost) *store.CorraldHost {
	if sc != nil {
		sc.mu.Lock()
		peerIDs := make([]int64, 0, len(sc.hostRefs))
		for pid := range sc.hostRefs {
			if pid != hostID {
				peerIDs = append(peerIDs, pid)
			}
		}
		sc.mu.Unlock()
		for _, pid := range peerIDs {
			src, err := m.store.CorraldHostByID(ctx, pid)
			if err == nil && src != nil &&
				src.BoundFingerprint == fp && src.BoundUsername == sshUser && src.BoundGateway == m.gatewayID {
				return cloneAdoptedCorraldHost(hostID, src)
			}
		}
	}
	return fallback
}

// commitAdoptedRunning persists an adopted corrald_hosts row as StateRunning
// AFTER hostID has been attached to its live sharedConn. Returns false if a
// concurrent row already existed in an incompatible state (off, paused,
// removing, remove_pending, rebind, installing, updating, or mismatched
// binding), in which case the caller must detach hostID.
func (m *Manager) commitAdoptedRunning(
	ctx context.Context,
	userID, hostID int64,
	fp, sshUser string,
	adopted *store.CorraldHost,
	version string,
	release int64,
	socketPath, machineID string,
	files []string,
	lastOK int64,
	clearNonUpdateErr bool,
) bool {
	inserted, err := m.store.InsertCorraldHostIfAbsent(ctx, adopted)
	if err != nil {
		return false
	}
	if inserted {
		return true
	}
	existing, err := m.store.CorraldHostByID(ctx, hostID)
	if err != nil || existing == nil {
		return false
	}
	if !CheckBinding(toSnapshot(existing), fp, sshUser, m.gatewayID) {
		return false
	}
	switch EffectiveUserState(toSnapshot(existing), userID) {
	case StateOff, StateRebind, StateRemoving, StateRemovePending, StatePaused, StateInstalling, StateUpdating:
		return false
	}
	updated, uerr := m.store.UpdateCorraldRunningIfIdle(
		ctx, hostID, fp, sshUser, m.gatewayID,
		version, release, socketPath, machineID, files, lastOK, clearNonUpdateErr, nil,
	)
	return uerr == nil && updated
}

// triggerPeerAttachAsync schedules a deduplicated background SSH-verified
// attachment for a host record that has verified SSH access to (fp, sshUser)
// and an adoptable peer in DB, but no corrald_hosts row yet.
func (m *Manager) triggerPeerAttachAsync(userID, hostID int64, fp, sshUser string) {
	if m == nil || m.ssh == nil || hostID <= 0 || userID <= 0 || fp == "" || sshUser == "" {
		return
	}
	now := time.Now()
	m.peerAttachMu.Lock()
	if m.hostConnectInFlight[hostID] > 0 || m.peerAttachActive[hostID] || (!m.peerAttachAt[hostID].IsZero() && now.Sub(m.peerAttachAt[hostID]) < peerAttachRetryCooldown) {
		m.peerAttachMu.Unlock()
		return
	}
	m.peerAttachActive[hostID] = true
	m.peerAttachMu.Unlock()

	clearAttach := func() {
		m.peerAttachMu.Lock()
		delete(m.peerAttachActive, hostID)
		m.peerAttachAt[hostID] = time.Now()
		m.peerAttachMu.Unlock()
	}

	m.policyMu.RLock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.policyMu.RUnlock()
		clearAttach()
		return
	}
	m.wg.Add(1)
	m.mu.Unlock()
	m.policyMu.RUnlock()

	go func() {
		defer m.wg.Done()
		defer clearAttach()

		baseCtx := m.bgCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		ctx, cancel := context.WithTimeout(baseCtx, 25*time.Second)
		defer cancel()

		sshClient, rel, gotFP, gotUser, err := m.ssh.AcquireSSH(ctx, userID, hostID)
		if err != nil || sshClient == nil {
			return
		}
		own := newSSHOwnership(rel)
		defer own.releaseIfOwned()
		if gotFP != fp || gotUser != sshUser {
			return
		}
		corralUser := m.ssh.UserLabel(ctx, userID)
		m.onHostConnectedOwned(ctx, userID, hostID, corralUser, gotFP, gotUser, sshClient, own)
	}()
}

func (m *Manager) computeUsers(ctx context.Context, selfUserID int64, fp, sshUser string, remoteClients []proto.ClientInfo) *UsersInfo {
	others := make(map[string]struct{})
	selfLabel := m.ssh.UserLabel(ctx, selfUserID)

	if peers, err := m.store.CorraldPeersByBinding(ctx, fp, sshUser); err == nil {
		for _, p := range peers {
			if p.OwnerID == selfUserID {
				continue
			}
			if slices.Contains(p.PausedUsers, p.OwnerID) {
				continue
			}
			label := p.DisplayName
			if label == "" {
				label = p.Username
			}
			if label != "" {
				others[label] = struct{}{}
			}
		}
	}

	for _, rc := range remoteClients {
		if rc.Gateway == m.gatewayID && (rc.CorralUser == selfLabel || rc.CorralUser == "") {
			continue
		}
		label := rc.CorralUser
		if rc.Gateway != "" && rc.Gateway != m.gatewayID {
			label = rc.CorralUser + "@" + rc.Gateway
		}
		if label != "" && label != selfLabel {
			others[label] = struct{}{}
		}
	}

	list := make([]string, 0, len(others))
	for name := range others {
		list = append(list, name)
	}
	sort.Strings(list)
	return &UsersInfo{
		Count:  1 + len(list),
		Others: list,
	}
}

func (m *Manager) hasOtherActivePeers(ctx context.Context, selfUserID int64, fp, sshUser string) bool {
	peers, err := m.store.CorraldPeersByBinding(ctx, fp, sshUser)
	if err != nil {
		return false
	}
	for _, p := range peers {
		if p.OwnerID == selfUserID {
			continue
		}
		if slices.Contains(p.PausedUsers, p.OwnerID) {
			continue
		}
		if p.State == StateRunning || p.State == StateStopped || p.State == StateLost || p.State == StateUpdating {
			return true
		}
	}
	return false
}

// hasOtherPeersIncludingPaused reports whether any other Corral user on this
// gateway has a non-off corrald record for (fp, sshUser), INCLUDING paused
// users (Item 16).
func (m *Manager) hasOtherPeersIncludingPaused(ctx context.Context, selfUserID int64, fp, sshUser string) bool {
	peers, err := m.store.CorraldPeersByBinding(ctx, fp, sshUser)
	if err != nil {
		return true // fail-safe: preserve helper on DB error
	}
	for _, p := range peers {
		if p.OwnerID == selfUserID {
			continue
		}
		if p.State != StateOff && p.State != StateRemoving && p.State != StateRemovePending {
			return true
		}
	}
	return false
}

func (m *Manager) registerRunningOp(rop *runningOp) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("manager closed")
	}
	if _, exists := m.opsByHost[rop.hostID]; exists {
		return store.ErrOpInProgress
	}
	if rop.acct.valid() {
		if _, exists := m.opsByAcct[rop.acct]; exists {
			return store.ErrOpInProgress
		}
		m.opsByAcct[rop.acct] = rop
	}
	m.opsByHost[rop.hostID] = rop
	return nil
}

func (m *Manager) recordAccountRemoval(acct accountKey) {
	if !acct.valid() {
		return
	}
	m.mu.Lock()
	m.acctRemoveSeq++
	if m.acctRemovedSeq == nil {
		m.acctRemovedSeq = make(map[accountKey]uint64)
	}
	m.acctRemovedSeq[acct] = m.acctRemoveSeq
	m.mu.Unlock()
}

func (m *Manager) accountRemovedSince(acct accountKey, seq uint64) bool {
	if !acct.valid() {
		return false
	}
	m.mu.Lock()
	removed := m.acctRemovedSeq[acct] > seq
	m.mu.Unlock()
	return removed
}

func (m *Manager) registerInstallOp(rop *runningOp) (*runningOp, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("manager closed")
	}
	if _, exists := m.opsByHost[rop.hostID]; exists {
		return nil, store.ErrOpInProgress
	}
	rop.startRemoveSeq = m.acctRemoveSeq
	var waitPeer *runningOp
	if rop.acct.valid() {
		if existing, exists := m.opsByAcct[rop.acct]; exists {
			if existing.kind != OpInstall {
				return nil, store.ErrOpInProgress
			}
			// Fix8 Item #7: Another host record of the same account is already
			// installing corrald; queue behind it instead of returning 409 / silent off.
			waitPeer = existing
			rop.pendingAcct = rop.acct
			rop.acct = accountKey{}
		} else {
			m.opsByAcct[rop.acct] = rop
		}
	}
	m.opsByHost[rop.hostID] = rop
	return waitPeer, nil
}

func (m *Manager) waitAndClaimInstallAccount(ctx context.Context, rop *runningOp, acct accountKey) error {
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return errors.New("manager closed")
		}
		// Fix9 Item #5: Record pendingAcct immediately once the binding is
		// learned (BEFORE waiting on prev.done) so account-level cancel/remove
		// always discovers and cancels this queued install.
		if acct.valid() {
			rop.pendingAcct = acct
		}
		if rop.cancelled {
			m.mu.Unlock()
			return context.Canceled
		}
		if m.adminDisabled.Load() {
			m.mu.Unlock()
			return ErrAdminDisabled
		}
		// Fix10 Item #3: If an account-level remove started or completed for
		// acct after this install was queued, abort cleanly as cancelled.
		if acct.valid() && m.acctRemovedSeq[acct] > rop.startRemoveSeq {
			m.mu.Unlock()
			return context.Canceled
		}
		prev, exists := m.opsByAcct[acct]
		if !exists || prev == rop {
			rop.acct = acct
			m.opsByAcct[acct] = rop
			m.mu.Unlock()
			return nil
		}
		if prev.kind != OpInstall {
			m.mu.Unlock()
			return store.ErrOpInProgress
		}
		doneCh := prev.done
		m.mu.Unlock()

		select {
		case <-doneCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (m *Manager) clearRunningOp(rop *runningOp) {
	m.mu.Lock()
	if m.opsByHost[rop.hostID] == rop {
		delete(m.opsByHost, rop.hostID)
	}
	if rop.acct.valid() && m.opsByAcct[rop.acct] == rop {
		delete(m.opsByAcct, rop.acct)
	}
	m.mu.Unlock()
}

// reconcileMustSkip reports whether reconcileHost must leave hostID alone:
// the manager is closed, or activeOp is an op this manager is running.
func (m *Manager) reconcileMustSkip(hostID int64, activeOp *store.CorraldOp) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return true
	}
	if activeOp == nil {
		return false
	}
	if rop := m.opsByHost[hostID]; rop != nil && rop.opID == activeOp.ID {
		return true
	}
	return false
}

func (m *Manager) hasRunningOp(hostID int64, acct accountKey) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.opsByHost[hostID]; ok {
		return true
	}
	if acct.valid() {
		if _, ok := m.opsByAcct[acct]; ok {
			return true
		}
	}
	return false
}

// cancelAndWaitOps cancels all in-memory running ops matching hostID or acct
// (optionally filtered by kinds) and blocks until every cancelled op's
// goroutine has exited (Items 4 & 5).
func (m *Manager) cancelAndWaitOps(ctx context.Context, hostID int64, acct accountKey, kinds ...string) {
	m.mu.Lock()
	var toWait []*runningOp
	add := func(rop *runningOp) {
		if rop == nil {
			return
		}
		if len(kinds) > 0 && !slices.Contains(kinds, rop.kind) {
			return
		}
		for _, existing := range toWait {
			if existing == rop {
				return
			}
		}
		rop.cancelled = true
		if rop.cancel != nil {
			rop.cancel()
		}
		toWait = append(toWait, rop)
	}
	add(m.opsByHost[hostID])
	if acct.valid() {
		add(m.opsByAcct[acct])
		for _, rop := range m.opsByHost {
			if rop != nil && rop.pendingAcct == acct {
				add(rop)
			}
		}
	}
	m.mu.Unlock()

	for _, rop := range toWait {
		select {
		case <-rop.done:
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func (m *Manager) sharedConnForHost(hostID int64, _, _ string) *sharedConn {
	m.mu.Lock()
	defer m.mu.Unlock()
	if key, ok := m.hostConn[hostID]; ok {
		if sc, ok := m.conns[key]; ok {
			return sc
		}
	}
	return nil
}

// DetachHost removes hostID from its active shared connection (e.g. on rebind or host delete).
func (m *Manager) DetachHost(hostID int64) {
	m.detachHost(hostID)
}

func (m *Manager) detachHost(hostID int64) {
	m.mu.Lock()
	key, ok := m.hostConn[hostID]
	delete(m.hostConn, hostID)
	delete(m.hostExtraLogs, hostID)
	var sc *sharedConn
	if ok {
		sc = m.conns[key]
	}
	m.mu.Unlock()
	if sc != nil {
		var (
			empty   bool
			removed *HostUserRef
			client  *Client
			hasFeat bool
		)
		m.mutateWatchState(sc, []int64{hostID}, func() {
			if r := sc.hostRefs[hostID]; r != nil {
				removed = &HostUserRef{
					HostID:      r.HostID,
					UserID:      r.OwnerID,
					Fingerprint: sc.key.Fingerprint,
					SSHUser:     sc.key.Username,
				}
			}
			delete(sc.hostRefs, hostID)
			empty = len(sc.hostRefs) == 0
			client = sc.client
			hasFeat = sc.hello != nil && sc.hello.HasFeature(proto.FeatureCodexAppServer)
		})
		m.forgetCodexHostOnConn(sc, hostID, client, hasFeat, !empty)
		if removed != nil {
			m.notifyHostDisconnected([]HostUserRef{*removed})
		}
		if empty {
			m.closeSharedConn(sc, true)
		} else {
			m.scheduleWatchReconcile(sc)
		}
	} else {
		m.notifyCoverageChanged([]int64{hostID})
	}
}

func (m *Manager) detachHostFromKey(hostID int64, wantKey connKey) {
	m.mu.Lock()
	if curKey, ok := m.hostConn[hostID]; ok && curKey == wantKey {
		delete(m.hostConn, hostID)
	}
	delete(m.hostExtraLogs, hostID)
	sc := m.conns[wantKey]
	m.mu.Unlock()
	if sc != nil {
		var (
			empty   bool
			removed *HostUserRef
			client  *Client
			hasFeat bool
		)
		m.mutateWatchState(sc, []int64{hostID}, func() {
			if r := sc.hostRefs[hostID]; r != nil {
				removed = &HostUserRef{
					HostID:      r.HostID,
					UserID:      r.OwnerID,
					Fingerprint: sc.key.Fingerprint,
					SSHUser:     sc.key.Username,
				}
			}
			delete(sc.hostRefs, hostID)
			empty = len(sc.hostRefs) == 0
			client = sc.client
			hasFeat = sc.hello != nil && sc.hello.HasFeature(proto.FeatureCodexAppServer)
		})
		m.forgetCodexHostOnConn(sc, hostID, client, hasFeat, !empty)
		if removed != nil {
			m.notifyHostDisconnected([]HostUserRef{*removed})
		}
		if empty {
			m.closeSharedConn(sc, true)
		} else {
			m.scheduleWatchReconcile(sc)
		}
	} else {
		m.notifyCoverageChanged([]int64{hostID})
	}
}

func (m *Manager) closeSharedConn(sc *sharedConn, removeFromMap bool) {
	var client *Client
	var pending *Client
	var rel func()
	var refs []HostUserRef
	m.mutateWatchState(sc, nil, func() {
		sc.intentionalClose = true
		sc.clearWatchStateLocked()
		refs = sc.hostRefsSnapshotLocked(true)
		client = sc.client
		sc.client = nil
		pending = sc.pendingClient
		sc.pendingClient = nil
		sc.pendingHello = nil
		rel = sc.sshRelease
		sc.sshRelease = nil
		sc.sshClient = nil
	})
	m.clearCodexConnState(sc)

	sc.stop()
	if client != nil {
		_ = client.Close()
	}
	if pending != nil && pending != client {
		_ = pending.Close()
	}
	if rel != nil {
		rel()
	}
	if removeFromMap {
		m.mu.Lock()
		if m.conns[sc.key] == sc {
			delete(m.conns, sc.key)
		}
		m.mu.Unlock()
	}
	if len(refs) > 0 {
		sc.eventMu.Lock()
		m.notifyHostDisconnected(refs)
		sc.eventMu.Unlock()
	}
}

func (m *Manager) isOpCancelled(rop *runningOp) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return rop.cancelled
}

func (m *Manager) finishOpCancelled(op *store.CorraldOp, ch *store.CorraldHost) {
	op.State = OpCancelled
	op.ErrorCode = ""
	ch.State = StateOff
	ch.LastError = ""
	// Atomic single-transaction finalization prevents leaving a dangling active_op_id.
	_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
}

func (m *Manager) finishOpFail(op *store.CorraldOp, ch *store.CorraldHost, fail *OpFailure) {
	tr := Transition(toSnapshot(ch), Event{
		Kind:          EvInstallFail,
		ErrorCode:     fail.Code,
		KeepInstalled: fail.KeepInstalled,
	})
	if tr.Allowed {
		ch.State = tr.Next.State
	} else if fail.KeepInstalled {
		ch.State = StateError
	} else {
		ch.State = StateOff
	}
	ch.LastError = encodeLastError(fail)

	op.State = OpFailed
	op.ErrorCode = fail.Code
	hostInfo := ""
	if fail.OS != "" || fail.Arch != "" {
		hostInfo = strings.Trim(fail.OS+"/"+fail.Arch, "/")
	}
	op.Detail = encodeOpDetail(opDetailPayload{
		Message:  fail.Detail,
		Left:     fail.Left,
		PID:      fail.PID,
		HostInfo: hostInfo,
	})
	_, _ = m.store.FinalizeCorraldOpWithHost(context.Background(), op, ch)
}

func (m *Manager) toOpView(op *store.CorraldOp) *OpView {
	if op == nil {
		return nil
	}
	v := &OpView{
		ID:          op.ID,
		Kind:        op.Kind,
		State:       op.State,
		Step:        op.Step,
		Steps:       StepsForKind(op.Kind),
		Cancellable: (op.State == OpPending || op.State == OpRunning) && StepCancellable(op.Kind, op.Step),
		ErrorCode:   op.ErrorCode,
	}
	if op.Detail != "" {
		var p opDetailPayload
		if json.Unmarshal([]byte(op.Detail), &p) == nil && (p.Message != "" || p.Result != "" || len(p.Left) > 0 || p.PID > 0 || p.HostInfo != "") {
			v.Detail = p.Message
			v.Result = p.Result
			v.Left = p.Left
			v.PID = p.PID
			v.HostInfo = p.HostInfo
		} else {
			v.Detail = op.Detail
		}
	}
	return v
}

func toSnapshot(ch *store.CorraldHost) StateSnapshot {
	if ch == nil {
		return StateSnapshot{State: StateOff}
	}
	return StateSnapshot{
		State:            ch.State,
		Version:          ch.Version,
		Release:          ch.Release,
		RestartCount:     ch.RestartCount,
		BoundFingerprint: ch.BoundFingerprint,
		BoundUsername:    ch.BoundUsername,
		BoundGateway:     ch.BoundGateway,
		PausedUsers:      ch.PausedUsers,
	}
}

func mergeReleaseLists(lists ...[]int64) []int64 {
	var out []int64
	for _, l := range lists {
		for _, r := range l {
			if r > 0 && !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	return out
}

func parseManifestJSON(raw string) (proto.Manifest, bool) {
	if strings.TrimSpace(raw) == "" {
		return proto.Manifest{}, false
	}
	var m proto.Manifest
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return proto.Manifest{}, false
	}
	return m, true
}

func encodeLastError(f *OpFailure) string {
	if f == nil {
		return ""
	}
	b, _ := json.Marshal(f)
	return string(b)
}

func decodeLastError(raw string) *OpFailure {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var f OpFailure
	if err := json.Unmarshal([]byte(raw), &f); err == nil && f.Code != "" {
		return &f
	}
	return &OpFailure{Code: "other", Detail: raw}
}

func encodeOpDetail(p opDetailPayload) string {
	b, _ := json.Marshal(p)
	return string(b)
}

func extractDetailMessage(raw string) string {
	var p opDetailPayload
	if json.Unmarshal([]byte(raw), &p) == nil && p.Message != "" {
		return p.Message
	}
	return raw
}

func newHexID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// WaitOpsIdle waits until all active in-memory ops finish (helper for tests).
func (m *Manager) WaitOpsIdle(ctx context.Context) error {
	for {
		m.mu.Lock()
		var ch chan struct{}
		for _, op := range m.opsByHost {
			ch = op.done
			break
		}
		m.mu.Unlock()
		if ch == nil {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// SharedConnCount reports the number of active shared corrald connections (for tests).
func (m *Manager) SharedConnCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, sc := range m.conns {
		sc.mu.Lock()
		if sc.client != nil && !sc.client.Closed() {
			n++
		}
		sc.mu.Unlock()
	}
	return n
}

// ForceDropConn closes all underlying corrald Unix socket connections for
// (fingerprint, sshUser) without setting intentionalClose, simulating a daemon
// crash or disconnect in tests.
func (m *Manager) ForceDropConn(fp, sshUser string) bool {
	m.mu.Lock()
	var clients []*Client
	for k, sc := range m.conns {
		if k.Fingerprint == fp && k.Username == sshUser {
			sc.mu.Lock()
			if sc.client != nil {
				clients = append(clients, sc.client)
			}
			sc.mu.Unlock()
		}
	}
	m.mu.Unlock()
	if len(clients) == 0 {
		return false
	}
	for _, c := range clients {
		_ = c.Close()
	}
	return true
}

// SetHealthCapsForTest overrides cached health caps for a host (used in tests
// to verify single-capability fallback via ClientForCap).
func (m *Manager) SetHealthCapsForTest(hostID int64, caps map[string]string) {
	sc := m.sharedConnForHost(hostID, "", "")
	if sc == nil {
		return
	}
	var nowWatchOK bool
	m.mutateWatchState(sc, nil, func() {
		if sc.health == nil {
			sc.health = &proto.HealthResult{}
		}
		sc.health.Caps = caps
		nowWatchOK = isWatchHealthOK(sc.health)
	})
	if nowWatchOK {
		m.scheduleWatchReconcile(sc)
	}
}

// SetRunningManifestForTest overrides the cached hello manifest on the live
// sharedConn for testing scope-change enforcement against running daemons.
func (m *Manager) SetRunningManifestForTest(hostID int64, manifest proto.Manifest) {
	sc := m.sharedConnForHost(hostID, "", "")
	if sc == nil {
		return
	}
	sc.mu.Lock()
	if sc.hello != nil {
		cp := *sc.hello
		cp.Manifest = manifest
		sc.hello = &cp
	}
	sc.mu.Unlock()
}
