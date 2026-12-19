//go:build linux

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/devinhook"
)

const (
	maxDevinBindings      = 512
	maxDevinPrechecks     = 256
	maxDevinDecidedCache  = 4096
	maxDevinDeliveries    = 1024
	maxDevinRecentDedup   = 4096
	devinPrecheckTTL      = 15 * time.Second
	devinDecidedRecordTTL = 4 * time.Hour
	devinDeliveryTTL      = 2 * time.Minute
	devinRecentDedupTTL   = 10 * time.Minute
	devinUnboundClaimTTL  = 60 * time.Second
	devinBindingTTL       = 24 * time.Hour
	maxDevinProcAncHops   = 16
	defaultDevinScope     = "default"
)

// DevinAdapterOptions configures a DevinAdapter (mainly for unit tests).
type DevinAdapterOptions struct {
	Locator             *Locator
	Perms               *PermissionRegistry
	Emit                func(eventName string, data any) (proto.Event, error)
	ConnectedGateways   func() int
	Logger              *slog.Logger
	NowFn               func() time.Time
	WebSubmitBudget     time.Duration
	RegistryHoldBudget  time.Duration
	HookClientBudget    time.Duration
	BindingPollInterval time.Duration
	UnboundClaimTTL     time.Duration
	// ProcVerifier overrides Linux /proc process-tree verification in unit tests.
	ProcVerifier func(peerPID int, b *DevinLaunchBinding, sessionID string) (DevinProcIdentity, bool)
}

// DevinProcIdentity holds the live process identity of an interactive Devin
// process and its `devin acp` child holding the unique session lock.
type DevinProcIdentity struct {
	DevinPID       int
	DevinStart     string
	ACPPID         int
	ACPStart       string
	DevinSessionID string
	HerdrPaneID    string
	HerdrSocket    string
	TmuxPane       string
	Foreground     bool
}

// DevinLaunchBinding is the authoritative per-launch identity binding held by corrald (v4 二.6.1).
type DevinLaunchBinding struct {
	LaunchToken       string
	Scope             string
	GatewayInstanceID string
	Mode              string // "herdr" or "tmux"
	HerdrSocket       string
	HerdrWorkspace    string
	Pane              string
	TmuxSocket        string
	TmuxSessionID     string
	TmuxPane          string
	WebSessionID      string
	DevinVersion      string
	ConfigHash        string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	UnboundDeadline   time.Time

	// Pinned once verified against live /proc on first hook invocation or PinNow.
	// Once ProcBound is true, if the process later exits the binding is permanently
	// tombstoned so a manually restarted devin in the same pane cannot reclaim it (P1-05).
	ProcBound      bool
	Tombstoned     bool
	DevinPID       int
	DevinStart     string
	ACPPID         int
	ACPStart       string
	DevinSessionID string
}

type devinPrecheckEntry struct {
	token             string
	peerPID           int
	eventType         string
	scope             string
	gatewayInstanceID string
	policyGen         uint64
	startedAt         time.Time
	launchToken       string
	sessionID         string
	promptID          string
	toolUseID         string
	toolName          string
	cwd               string
	allowDisabled     bool
	webSubmitDeadline time.Time
	holdDeadline      time.Time
	expiresAt         time.Time
	// Round 3 §9: For PostToolUse, Phase 1 pins the unique active decided request_id
	// and approved input snapshot so Phase 2 never re-queries by reusable native key.
	matchedReqID    string
	matchedInput    json.RawMessage
	matchedInputSHA string
}

type devinDecidedRecord struct {
	requestID    string
	dedupKey     string
	scope        string
	launchToken  string
	sessionID    string
	toolUseID    string
	toolName     string
	toolInput    json.RawMessage
	toolInputSHA string
	behavior     string
	postConsumed bool
	at           time.Time
}

type devinPendingDelivery struct {
	requestID   string
	scope       string
	peerPID     int
	launchToken string
	sessionID   string
	toolUseID   string
	consumed    bool
	at          time.Time
}

type devinScopedPolicy struct {
	scope             string
	policyGen         uint64
	policySeq         uint64
	gatewayConnID     uint64
	gatewayInstanceID string
	enabled           bool
	webOnline         bool
	devinVersion      string
	versionAdmitted   bool
	allowPermitted    bool
	capabilities      devinhook.CapabilitySet
	circuitBroken     bool
	circuitGen        int64
}

// DevinAdapter implements the AgentKind=devin structured approval pipeline on
// corrald without touching Claude Code's transcript tracker or output schema.
//
// Lock ordering invariant (P1-03): PermissionRegistry.mu -> DevinAdapter.mu.
// DevinAdapter MUST NEVER hold a.mu while calling into a.perms.
type DevinAdapter struct {
	locator             *Locator
	perms               *PermissionRegistry
	emit                func(eventName string, data any) (proto.Event, error)
	connectedGateways   func() int
	log                 *slog.Logger
	nowFn               func() time.Time
	webSubmitBudget     time.Duration
	registryHoldBudget  time.Duration
	hookClientBudget    time.Duration
	bindingPollInterval time.Duration
	unboundClaimTTL     time.Duration
	procVerifier        func(peerPID int, b *DevinLaunchBinding, sessionID string) (DevinProcIdentity, bool)

	// Optional deterministic test seams for concurrency regression tests.
	beforeRegisterHook     func()
	beforeDecideCommitHook func()

	mu                sync.Mutex
	closed            bool
	hostCircuitBroken bool
	policies          map[string]*devinScopedPolicy
	bindings          map[string]*DevinLaunchBinding
	prechecks         map[string]*devinPrecheckEntry
	decidedByReq      map[string]*devinDecidedRecord
	decidedByKey      map[string][]string // dedupKey -> active requestIDs (Round 3 §9)
	decidedOrder      []string            // FIFO eviction queue of requestIDs (P1-14)
	pendingDeliveries map[string]*devinPendingDelivery
	recentDedup       map[string]time.Time
}

// NewDevinAdapter creates a DevinAdapter bound to the shared PermissionRegistry.
func NewDevinAdapter(opts DevinAdapterOptions) *DevinAdapter {
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	webBudget := opts.WebSubmitBudget
	if webBudget <= 0 {
		webBudget = proto.DevinWebSubmitBudget
	}
	holdBudget := opts.RegistryHoldBudget
	if holdBudget <= 0 {
		holdBudget = proto.DevinRegistryHoldBudget
	}
	hookBudget := opts.HookClientBudget
	if hookBudget <= 0 {
		hookBudget = proto.DevinHookClientWaitBudget
	}
	poll := opts.BindingPollInterval
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	claimTTL := opts.UnboundClaimTTL
	if claimTTL <= 0 {
		claimTTL = devinUnboundClaimTTL
	}
	connFn := opts.ConnectedGateways
	if connFn == nil {
		connFn = func() int { return 1 }
	}
	a := &DevinAdapter{
		locator:             opts.Locator,
		perms:               opts.Perms,
		emit:                opts.Emit,
		connectedGateways:   connFn,
		log:                 opts.Logger,
		nowFn:               nowFn,
		webSubmitBudget:     webBudget,
		registryHoldBudget:  holdBudget,
		hookClientBudget:    hookBudget,
		bindingPollInterval: poll,
		unboundClaimTTL:     claimTTL,
		policies:            make(map[string]*devinScopedPolicy),
		bindings:            make(map[string]*DevinLaunchBinding),
		prechecks:           make(map[string]*devinPrecheckEntry),
		decidedByReq:        make(map[string]*devinDecidedRecord),
		decidedByKey:        make(map[string][]string),
		pendingDeliveries:   make(map[string]*devinPendingDelivery),
		recentDedup:         make(map[string]time.Time),
	}
	if opts.ProcVerifier != nil {
		a.procVerifier = opts.ProcVerifier
	} else {
		a.procVerifier = a.verifyDevinProcIdentity
	}
	return a
}

func normalizeDevinScope(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return defaultDevinScope
	}
	return s
}

func defaultCapabilitiesForAdmitted(versionAdmitted bool) devinhook.CapabilitySet {
	if !versionAdmitted {
		return devinhook.CapabilitySet{}
	}
	caps, _ := devinhook.EffectiveCapabilities(devinhook.BaselineWhitelistedVersion, nil)
	return caps
}

func effectiveScopeCaps(sp *devinScopedPolicy) devinhook.CapabilitySet {
	if sp == nil {
		return devinhook.CapabilitySet{}
	}
	// If caller did not populate Capabilities (legacy tests), derive baseline when VersionAdmitted.
	zero := devinhook.CapabilitySet{}
	if sp.capabilities == zero && sp.versionAdmitted {
		return defaultCapabilitiesForAdmitted(true)
	}
	return sp.capabilities
}

func (a *DevinAdapter) scopeEligibleLocked(sp *devinScopedPolicy) (bool, string) {
	if a.closed {
		return false, proto.PermissionReasonShutdown
	}
	if a.hostCircuitBroken || (sp != nil && sp.circuitBroken) {
		return false, proto.PermissionReasonCircuitBreaker
	}
	if sp == nil || !sp.enabled {
		return false, "host_disabled"
	}
	if !sp.versionAdmitted {
		return false, "version_not_admitted"
	}
	if !effectiveScopeCaps(sp).CanTakeOverStructuredApproval() {
		return false, "capability_degraded"
	}
	if !sp.webOnline || a.connectedGateways() <= 0 {
		return false, proto.PermissionReasonNoWebClient
	}
	return true, ""
}

// Close shuts down the adapter and revokes any pending Devin requests.
func (a *DevinAdapter) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.closed = true
	a.prechecks = make(map[string]*devinPrecheckEntry)
	a.mu.Unlock()
	if a.perms != nil {
		a.perms.RevokeByAgentKind(proto.PermissionAgentDevin, proto.PermissionReasonShutdown)
	}
}

// OnGatewayDisconnect invalidates online status for every scope owned by the
// disconnected gateway connection, bumps their policyGen, purges unconsumed
// prechecks, and immediately revokes pending Devin requests (P1-06).
func (a *DevinAdapter) OnGatewayDisconnect(conn *daemon.Conn) {
	if a == nil || conn == nil {
		return
	}
	connID := conn.ID()
	if connID == 0 {
		return
	}
	var affected []string
	a.mu.Lock()
	for scope, sp := range a.policies {
		if sp.gatewayConnID == connID {
			sp.webOnline = false
			sp.gatewayConnID = 0
			sp.policyGen++
			affected = append(affected, scope)
			a.purgePrechecksForScopeLocked(scope)
		}
	}
	a.mu.Unlock()
	if a.perms != nil {
		for _, scope := range affected {
			a.perms.RevokeByScope(proto.PermissionAgentDevin, scope, proto.PermissionReasonDisconnected)
		}
	}
}

func (a *DevinAdapter) purgePrechecksForScopeLocked(scope string) {
	for tok, pe := range a.prechecks {
		if scope == "" || pe.scope == scope {
			delete(a.prechecks, tok)
		}
	}
}

func (a *DevinAdapter) purgePrechecksForLaunchLocked(launchToken string) {
	for tok, pe := range a.prechecks {
		if pe.launchToken == launchToken {
			delete(a.prechecks, tok)
		}
	}
}

// HandleBind registers or unregisters an authoritative launch-token binding
// (v4 二.6.1, P1-05, P1-07, P3-03).
func (a *DevinAdapter) HandleBind(p proto.DevinBindParams) (proto.DevinBindResult, *proto.RPCError) {
	tok := strings.TrimSpace(p.LaunchToken)
	if !proto.ValidPermissionLaunchToken(tok) {
		return proto.DevinBindResult{}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "invalid launch_token"}
	}
	if p.Unbind {
		a.mu.Lock()
		if existing, ok := a.bindings[tok]; ok {
			existing.Tombstoned = true
			existing.UpdatedAt = a.nowFn()
		}
		a.purgePrechecksForLaunchLocked(tok)
		a.mu.Unlock()
		if a.perms != nil {
			a.perms.RevokeByLaunchToken(proto.PermissionAgentDevin, tok, proto.PermissionReasonBindingLost)
		}
		return proto.DevinBindResult{OK: true}, nil
	}

	mode := strings.TrimSpace(p.Mode)
	if mode != "herdr" && mode != "tmux" {
		return proto.DevinBindResult{}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "mode must be herdr or tmux"}
	}
	if mode == "herdr" && strings.TrimSpace(p.Pane) == "" {
		return proto.DevinBindResult{}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "pane is required for herdr mode"}
	}
	if mode == "tmux" && strings.TrimSpace(p.TmuxPane) == "" {
		return proto.DevinBindResult{}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "tmux_pane is required for tmux mode"}
	}

	scope := normalizeDevinScope(p.Scope)
	gwID := strings.TrimSpace(p.GatewayInstanceID)
	now := a.nowFn()

	// Round 3 §3: When restoring a previously pinned launch binding after corrald
	// restart, strictly verify the exact original (DevinPID, DevinStart, ACPPID, ACPStart)
	// is still alive in /proc; NEVER re-PinNow a newly started manual devin in that pane!
	if p.RequirePinned {
		if p.PinnedDevinPID <= 0 || strings.TrimSpace(p.PinnedDevinStart) == "" ||
			p.PinnedACPPID <= 0 || strings.TrimSpace(p.PinnedACPStart) == "" {
			return proto.DevinBindResult{OK: false}, nil
		}
		if !a.verifyPinnedProcAlive(p.PinnedDevinPID, strings.TrimSpace(p.PinnedDevinStart), p.PinnedACPPID, strings.TrimSpace(p.PinnedACPStart)) {
			return proto.DevinBindResult{OK: false, ProcBound: false}, nil
		}
	}

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return proto.DevinBindResult{}, &proto.RPCError{Code: proto.ErrShuttingDown, Message: "daemon shutting down"}
	}
	if len(a.bindings) >= maxDevinBindings {
		a.pruneLocked(now)
	}
	if existing, ok := a.bindings[tok]; ok {
		if existing.Tombstoned {
			a.mu.Unlock()
			return proto.DevinBindResult{}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "launch_token is tombstoned"}
		}
		existing.Scope = scope
		if gwID != "" {
			existing.GatewayInstanceID = gwID
		}
		existing.Mode = mode
		existing.HerdrSocket = strings.TrimSpace(p.HerdrSocket)
		existing.HerdrWorkspace = strings.TrimSpace(p.HerdrWorkspace)
		existing.Pane = strings.TrimSpace(p.Pane)
		existing.TmuxSocket = strings.TrimSpace(p.TmuxSocket)
		existing.TmuxSessionID = strings.TrimSpace(p.TmuxSessionID)
		existing.TmuxPane = strings.TrimSpace(p.TmuxPane)
		existing.WebSessionID = strings.TrimSpace(p.WebSessionID)
		if v := strings.TrimSpace(p.DevinVersion); v != "" {
			existing.DevinVersion = v
		}
		if h := strings.TrimSpace(p.ConfigHash); h != "" {
			existing.ConfigHash = h
		}
		if p.RequirePinned && !existing.ProcBound {
			existing.ProcBound = true
			existing.DevinPID = p.PinnedDevinPID
			existing.DevinStart = strings.TrimSpace(p.PinnedDevinStart)
			existing.ACPPID = p.PinnedACPPID
			existing.ACPStart = strings.TrimSpace(p.PinnedACPStart)
		}
		existing.UpdatedAt = now
		needPin := p.PinNow && !p.RequirePinned && !existing.ProcBound
		bc := *existing
		a.mu.Unlock()
		if needPin {
			a.tryPinLiveDevinByPane(tok, &bc)
		}
		return a.bindResultForToken(tok), nil
	}
	// Hard cap enforcement after pruning (P3-03): evict oldest unbound/inactive entry or reject.
	if len(a.bindings) >= maxDevinBindings {
		if !a.evictOldestBindingLocked() {
			a.mu.Unlock()
			return proto.DevinBindResult{}, &proto.RPCError{Code: proto.ErrCapacityFull, Message: "devin launch binding capacity reached"}
		}
	}
	nb := &DevinLaunchBinding{
		LaunchToken:       tok,
		Scope:             scope,
		GatewayInstanceID: gwID,
		Mode:              mode,
		HerdrSocket:       strings.TrimSpace(p.HerdrSocket),
		HerdrWorkspace:    strings.TrimSpace(p.HerdrWorkspace),
		Pane:              strings.TrimSpace(p.Pane),
		TmuxSocket:        strings.TrimSpace(p.TmuxSocket),
		TmuxSessionID:     strings.TrimSpace(p.TmuxSessionID),
		TmuxPane:          strings.TrimSpace(p.TmuxPane),
		WebSessionID:      strings.TrimSpace(p.WebSessionID),
		DevinVersion:      strings.TrimSpace(p.DevinVersion),
		ConfigHash:        strings.TrimSpace(p.ConfigHash),
		CreatedAt:         now,
		UpdatedAt:         now,
		UnboundDeadline:   now.Add(a.unboundClaimTTL),
	}
	if p.RequirePinned {
		nb.ProcBound = true
		nb.DevinPID = p.PinnedDevinPID
		nb.DevinStart = strings.TrimSpace(p.PinnedDevinStart)
		nb.ACPPID = p.PinnedACPPID
		nb.ACPStart = strings.TrimSpace(p.PinnedACPStart)
	}
	a.bindings[tok] = nb
	bc := *nb
	a.mu.Unlock()
	if p.PinNow && !p.RequirePinned {
		a.tryPinLiveDevinByPane(tok, &bc)
	}
	return a.bindResultForToken(tok), nil
}

func (a *DevinAdapter) bindResultForToken(tok string) proto.DevinBindResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, ok := a.bindings[tok]
	if !ok || b.Tombstoned {
		return proto.DevinBindResult{OK: false}
	}
	return proto.DevinBindResult{
		OK:         true,
		ProcBound:  b.ProcBound,
		DevinPID:   b.DevinPID,
		DevinStart: b.DevinStart,
		ACPPID:     b.ACPPID,
		ACPStart:   b.ACPStart,
	}
}

// verifyPinnedProcAlive checks /proc directly for the exact previously pinned
// (DevinPID, DevinStart, ACPPID, ACPStart) pair so restored bindings after
// corrald restart can never attach to a manually restarted devin (Round 3 §3).
func (a *DevinAdapter) verifyPinnedProcAlive(devinPID int, devinStart string, acpPID int, acpStart string) bool {
	if a.locator == nil {
		// Unit tests without a /proc locator still allow explicit pinned restoration.
		return true
	}
	l := a.locator
	dStr := strconv.Itoa(devinPID)
	aStr := strconv.Itoa(acpPID)
	dComm, ok := l.readCommRaw(dStr)
	if !ok || dComm != "devin" {
		return false
	}
	dSt, ok := l.readProcStat(dStr)
	if !ok || dSt.start != devinStart {
		return false
	}
	aComm, ok := l.readCommRaw(aStr)
	if !ok || aComm != "devin" {
		return false
	}
	aSt, ok := l.readProcStat(aStr)
	if !ok || aSt.start != acpStart || aSt.ppid != dStr {
		return false
	}
	return isDevinACPArgs(l.readCmdlineArgs(aStr))
}

// tryPinLiveDevinByPane scans /proc immediately after Corral launches Devin so
// (DevinPID, DevinStart, ACPPID, ACPStart) are bound BEFORE any hook fires;
// if that first Devin later exits without firing a hook, a manually launched
// Devin in the same pane cannot reclaim the launch token (P1-05).
func (a *DevinAdapter) tryPinLiveDevinByPane(launchToken string, b *DevinLaunchBinding) {
	if a.locator == nil || b == nil {
		return
	}
	l := a.locator
	for _, pidStr := range l.listProcPIDs() {
		comm, ok := l.readCommRaw(pidStr)
		if !ok || comm != "devin" {
			continue
		}
		args := l.readCmdlineArgs(pidStr)
		if isDevinACPArgs(args) || !dvInterFromArgs(args) {
			continue
		}
		pid, err := strconv.Atoi(pidStr)
		if err != nil || pid <= 0 {
			continue
		}
		// Inspect pane env on candidate interactive devin.
		pidDir := filepath.Join(l.procRoot, pidStr)
		kvs, _ := l.rd.readProcEnv(pidDir, proto.ReadEnvHerdrPaneID, proto.ReadEnvHerdrSocketPath, proto.ReadEnvTmuxPane)
		if b.Mode == "herdr" {
			if b.Pane != "" && firstEnvVal(kvs, "HERDR_PANE_ID") != b.Pane {
				continue
			}
			if b.HerdrSocket != "" && firstEnvVal(kvs, "HERDR_SOCKET_PATH") != b.HerdrSocket {
				continue
			}
		} else if b.Mode == "tmux" {
			if b.TmuxPane != "" && firstEnvVal(kvs, "TMUX_PANE") != b.TmuxPane {
				continue
			}
		}
		// Locate its devin acp child and unique session lock if ready.
		st, ok := l.readProcStat(pidStr)
		if !ok || st.start == "" {
			continue
		}
		acpPID := 0
		acpStart := ""
		lockSID := ""
		for _, cpidStr := range l.listProcPIDs() {
			if cpidStr == pidStr {
				continue
			}
			ccomm, cok := l.readCommRaw(cpidStr)
			if !cok || ccomm != "devin" {
				continue
			}
			cst, cok := l.readProcStat(cpidStr)
			if !cok || cst.ppid != pidStr || cst.start == "" {
				continue
			}
			if isDevinACPArgs(l.readCmdlineArgs(cpidStr)) {
				if cid, cerr := strconv.Atoi(cpidStr); cerr == nil && cid > 0 {
					acpPID = cid
					acpStart = cst.start
					links := append(l.listFDLinks(filepath.Join(l.procRoot, cpidStr)), l.listFDLinks(pidDir)...)
					lockSID, _, _ = dvFdsFromLinks(links)
					break
				}
			}
		}
		if acpPID <= 0 {
			continue
		}
		a.mu.Lock()
		if live, exists := a.bindings[launchToken]; exists && !live.Tombstoned && !live.ProcBound {
			live.ProcBound = true
			live.DevinPID = pid
			live.DevinStart = st.start
			live.ACPPID = acpPID
			live.ACPStart = acpStart
			if lockSID != "" {
				live.DevinSessionID = lockSID
			}
			live.UpdatedAt = a.nowFn()
		}
		a.mu.Unlock()
		return
	}
}

// HandlePolicy applies scoped host policy, online web client presence,
// effective capability set, and circuit breaker state pushed by the gateway
// (P1-03, P1-06, P1-07, P1-15).
func (a *DevinAdapter) HandlePolicy(conn *daemon.Conn, p proto.DevinPolicyParams) (proto.DevinPolicyResult, *proto.RPCError) {
	scope := normalizeDevinScope(p.Scope)
	gwID := strings.TrimSpace(p.GatewayInstanceID)
	var connID uint64
	if conn != nil {
		connID = conn.ID()
	}

	a.mu.Lock()
	sp, ok := a.policies[scope]
	if !ok {
		sp = &devinScopedPolicy{scope: scope}
		a.policies[scope] = sp
	}
	// Round 3 §4: PolicySeq is only comparable within the SAME gateway instance /
	// connection generation. If the gateway restarted (new GatewayInstanceID) or
	// connected on a new daemon connection, reset policySeq so seq=1 is accepted.
	newGen := (gwID != "" && sp.gatewayInstanceID != "" && gwID != sp.gatewayInstanceID) ||
		(connID > 0 && sp.gatewayConnID > 0 && connID != sp.gatewayConnID)
	if newGen {
		sp.policySeq = 0
	}
	if p.PolicySeq > 0 && sp.policySeq > 0 && p.PolicySeq < sp.policySeq {
		res := proto.DevinPolicyResult{
			OK:            true,
			PolicyGen:     sp.policyGen,
			CircuitBroken: a.hostCircuitBroken || sp.circuitBroken,
		}
		a.mu.Unlock()
		return res, nil
	}
	if p.PolicySeq > 0 {
		sp.policySeq = p.PolicySeq
	}
	if connID > 0 {
		sp.gatewayConnID = connID
	}
	if gwID != "" {
		sp.gatewayInstanceID = gwID
	}

	prevAllow := sp.allowPermitted
	sp.enabled = p.Enabled
	sp.webOnline = p.WebOnline
	sp.devinVersion = strings.TrimSpace(p.DevinVersion)
	sp.versionAdmitted = p.VersionAdmitted
	sp.allowPermitted = p.AllowPermitted
	sp.capabilities = p.Capabilities
	revokeReason := strings.TrimSpace(p.RevokeReason)

	// Round 3 §6: Ordinary policy syncs MUST NEVER clear a tripped local circuit
	// breaker; ONLY an explicit RevokeReason == "reset_breaker" with an advancing
	// positive CircuitGen may clear it.
	if p.CircuitBroken {
		sp.circuitBroken = true
		if p.CircuitGen > sp.circuitGen {
			sp.circuitGen = p.CircuitGen
		}
		a.hostCircuitBroken = true
	} else if revokeReason == "reset_breaker" && p.CircuitGen > 0 && p.CircuitGen >= sp.circuitGen {
		sp.circuitBroken = false
		sp.circuitGen = p.CircuitGen
		anyOtherBroken := false
		for otherScope, other := range a.policies {
			if otherScope != scope && other.circuitBroken {
				anyOtherBroken = true
				break
			}
		}
		if !anyOtherBroken {
			a.hostCircuitBroken = false
		}
	}

	// Round 3 §11: Hydrate in-flight managed decisions (minimal non-sensitive
	// metadata + tool_input_hash) so PostToolUse after corrald restart still
	// passes Phase 1 and verifies tamper integrity.
	now := a.nowFn()
	for _, md := range p.ManagedDecisions {
		if strings.TrimSpace(md.RequestID) == "" || !proto.ValidPermissionLaunchToken(md.LaunchToken) ||
			strings.TrimSpace(md.SessionID) == "" || strings.TrimSpace(md.ToolUseID) == "" ||
			strings.TrimSpace(md.ToolInputHash) == "" {
			continue
		}
		if _, exists := a.decidedByReq[md.RequestID]; exists {
			continue
		}
		a.recordDecidedLocked(
			md.RequestID, scope, md.LaunchToken, md.SessionID, md.ToolUseID, md.ToolName,
			nil, md.ToolInputHash, md.Behavior, now,
		)
	}

	eligible, defaultReason := a.scopeEligibleLocked(sp)
	narrowedAllow := prevAllow && !sp.allowPermitted
	// Explicit "reset_breaker" is a recovery event, not a revocation trigger.
	explicitRevoke := revokeReason != "" && revokeReason != "reset_breaker"
	needRevoke := !eligible || narrowedAllow || explicitRevoke
	if revokeReason == "reset_breaker" {
		revokeReason = ""
	}
	if revokeReason == "" {
		if !eligible {
			revokeReason = defaultReason
		} else if narrowedAllow {
			revokeReason = "other_permission_hooks"
		}
	}
	if needRevoke {
		// Increment policyGen & purge unconsumed prechecks BEFORE unlocking (P1-03).
		sp.policyGen++
		a.purgePrechecksForScopeLocked(scope)
	}
	gen := sp.policyGen
	broken := a.hostCircuitBroken || sp.circuitBroken
	a.mu.Unlock()

	revoked := 0
	if needRevoke && a.perms != nil {
		if revokeReason == "" {
			revokeReason = proto.PermissionReasonClosed
		}
		revoked = a.perms.RevokeByScope(proto.PermissionAgentDevin, scope, revokeReason)
	}
	return proto.DevinPolicyResult{
		OK:            true,
		PolicyGen:     gen,
		CircuitBroken: broken,
		RevokedCount:  revoked,
	}, nil
}

// HandlePrecheck executes Phase 1 of the Devin hook handshake (v4 二.6.2, P1-01, P1-03).
// Only minimal identity metadata is accepted here; tool_input / tool_response are NOT sent yet.
// BOTH PermissionRequest and PostToolUse enforce full identity, scope, online, capability,
// and circuit-breaker admission; PostToolUse additionally requires a matching managed
// web-decided approval instance (P1-01).
func (a *DevinAdapter) HandlePrecheck(conn *daemon.Conn, p proto.DevinPrecheckParams) (proto.DevinPrecheckResult, *proto.RPCError) {
	if conn != nil {
		conn.MarkHook()
	}
	evType := strings.TrimSpace(p.EventType)
	if evType != proto.DevinEventPermissionRequest && evType != proto.DevinEventPostToolUse {
		return proto.DevinPrecheckResult{TakeOver: false, Reason: "invalid_event_type"}, nil
	}
	tok := strings.TrimSpace(p.LaunchToken)
	if !proto.ValidPermissionLaunchToken(tok) {
		return proto.DevinPrecheckResult{TakeOver: false, Reason: "invalid_launch_token"}, nil
	}
	sessionID := strings.TrimSpace(p.SessionID)
	toolUseID := strings.TrimSpace(p.ToolUseID)
	toolName := strings.TrimSpace(p.ToolName)
	if sessionID == "" || toolUseID == "" || !proto.ValidPermissionToolName(toolName) {
		return proto.DevinPrecheckResult{TakeOver: false, Reason: "invalid_metadata"}, nil
	}
	if len(sessionID) > maxPermMetadataBytes || len(toolUseID) > maxPermMetadataBytes ||
		len(p.PromptID) > maxPermMetadataBytes || len(p.CWD) > maxPermMetadataBytes {
		return proto.DevinPrecheckResult{TakeOver: false, Reason: "metadata_too_large"}, nil
	}

	now := a.nowFn()
	peerPID := 0
	if conn != nil {
		peerPID = conn.PeerPID()
	}
	dedupKey := devinDedupKey(tok, sessionID, toolUseID)

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonShutdown}, nil
	}
	binding, hasBinding := a.bindings[tok]
	if !hasBinding || binding.Tombstoned {
		a.mu.Unlock()
		return proto.DevinPrecheckResult{TakeOver: false, Reason: "unknown_launch_token"}, nil
	}
	if !binding.ProcBound && !binding.UnboundDeadline.IsZero() && now.After(binding.UnboundDeadline) {
		binding.Tombstoned = true
		a.mu.Unlock()
		return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonBindingLost}, nil
	}
	scope := normalizeDevinScope(binding.Scope)
	sp := a.policies[scope]
	if ok, reason := a.scopeEligibleLocked(sp); !ok {
		a.mu.Unlock()
		return proto.DevinPrecheckResult{TakeOver: false, Reason: reason}, nil
	}
	var (
		matchedReqID    string
		matchedInput    json.RawMessage
		matchedInputSHA string
	)
	if evType == proto.DevinEventPostToolUse {
		// P1-01 & Round 3 §9: PostToolUse only transfers Phase 2 payload when
		// there is a UNIQUE unconsumed web-decided approval instance; pin its
		// request_id right here in Phase 1 so Phase 2 never mis-attributes on key reuse.
		rec, rsn := a.findUniqueActiveDecidedLocked(dedupKey, now)
		if rec == nil {
			a.mu.Unlock()
			return proto.DevinPrecheckResult{TakeOver: false, Reason: rsn}, nil
		}
		matchedReqID = rec.requestID
		matchedInput = append(json.RawMessage(nil), rec.toolInput...)
		matchedInputSHA = rec.toolInputSHA
	} else {
		// P1-12: Reject duplicate re-delivery for recently completed calls too.
		if exp, recent := a.recentDedup[dedupKey]; recent && now.Before(exp) {
			a.mu.Unlock()
			return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonDuplicateCall}, nil
		}
	}
	policyGen := sp.policyGen
	allowPermitted := sp.allowPermitted
	gwID := binding.GatewayInstanceID
	if gwID == "" {
		gwID = sp.gatewayInstanceID
	}
	bindingCopy := *binding
	a.mu.Unlock()

	if evType == proto.DevinEventPermissionRequest && a.perms != nil {
		if a.perms.HasPendingExternalKey(dedupKey) {
			return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonDuplicateCall}, nil
		}
	}

	// Verify live /proc process ancestry (interactive devin + devin acp + unique session lock + pane env).
	procID, procOK := a.procVerifier(peerPID, &bindingCopy, sessionID)
	if !procOK {
		if bindingCopy.ProcBound {
			a.tombstoneBindingAndRevoke(tok)
		}
		return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonBindingLost}, nil
	}

	// Compute authoritative deadline chain anchored to hook start (v4 二.5, v5 §3).
	origin := now
	if p.StartedAtMs > 0 {
		hookStart := time.UnixMilli(p.StartedAtMs)
		if !hookStart.After(now.Add(5 * time.Second)) {
			if now.Sub(hookStart) < time.Duration(proto.DevinCLIHookTimeoutSec)*time.Second {
				origin = hookStart
			} else {
				return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonTimeout}, nil
			}
		}
	}
	webSubmitDeadline := origin.Add(a.webSubmitBudget)
	holdDeadline := origin.Add(a.registryHoldBudget)
	hookWaitDeadline := origin.Add(a.hookClientBudget)
	if evType == proto.DevinEventPermissionRequest && !now.Before(webSubmitDeadline) {
		return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonTimeout}, nil
	}

	precheckToken := daemon.RandomHex(16)

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonShutdown}, nil
	}
	spLive := a.policies[scope]
	if ok, reason := a.scopeEligibleLocked(spLive); !ok || spLive.policyGen != policyGen {
		if reason == "" {
			reason = proto.PermissionReasonClosed
		}
		a.mu.Unlock()
		return proto.DevinPrecheckResult{TakeOver: false, Reason: reason}, nil
	}
	liveBind, stillExists := a.bindings[tok]
	if !stillExists || liveBind.Tombstoned {
		a.mu.Unlock()
		return proto.DevinPrecheckResult{TakeOver: false, Reason: "unknown_launch_token"}, nil
	}
	if !liveBind.ProcBound {
		liveBind.ProcBound = true
		liveBind.DevinPID = procID.DevinPID
		liveBind.DevinStart = procID.DevinStart
		liveBind.ACPPID = procID.ACPPID
		liveBind.ACPStart = procID.ACPStart
		liveBind.DevinSessionID = sessionID
		liveBind.UpdatedAt = now
	} else {
		if !bindingMatchesProc(liveBind, procID, sessionID) {
			liveBind.Tombstoned = true
			a.purgePrechecksForLaunchLocked(tok)
			a.mu.Unlock()
			if a.perms != nil {
				a.perms.RevokeByLaunchToken(proto.PermissionAgentDevin, tok, proto.PermissionReasonBindingLost)
			}
			return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonBindingLost}, nil
		}
		liveBind.UpdatedAt = now
	}

	if len(a.prechecks) >= maxDevinPrechecks {
		a.prunePrechecksLocked(now)
	}
	// Hard cap enforced after pruning (P3-03).
	if len(a.prechecks) >= maxDevinPrechecks {
		a.mu.Unlock()
		return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.ErrCapacityFull}, nil
	}
	a.prechecks[precheckToken] = &devinPrecheckEntry{
		token:             precheckToken,
		peerPID:           peerPID,
		eventType:         evType,
		scope:             scope,
		gatewayInstanceID: gwID,
		policyGen:         policyGen,
		startedAt:         origin,
		launchToken:       tok,
		sessionID:         sessionID,
		promptID:          strings.TrimSpace(p.PromptID),
		toolUseID:         toolUseID,
		toolName:          toolName,
		cwd:               strings.TrimSpace(p.CWD),
		allowDisabled:     !allowPermitted,
		webSubmitDeadline: webSubmitDeadline,
		holdDeadline:      holdDeadline,
		expiresAt:         now.Add(devinPrecheckTTL),
		matchedReqID:      matchedReqID,
		matchedInput:      matchedInput,
		matchedInputSHA:   matchedInputSHA,
	}
	a.mu.Unlock()

	return proto.DevinPrecheckResult{
		TakeOver:            true,
		PrecheckToken:       precheckToken,
		AllowPermitted:      allowPermitted,
		WebSubmitDeadlineMs: webSubmitDeadline.UnixMilli(),
		HoldDeadlineMs:      holdDeadline.UnixMilli(),
		HookWaitDeadlineMs:  hookWaitDeadline.UnixMilli(),
	}, nil
}

// HandleRegister executes Phase 2 for PermissionRequest, blocking until a web
// decision, release, timeout, hook disconnect, policy disable, or binding loss occurs.
func (a *DevinAdapter) HandleRegister(ctx context.Context, conn *daemon.Conn, p proto.DevinRegisterParams) (proto.DevinRegisterResult, *proto.RPCError) {
	if conn != nil {
		conn.MarkHook()
	}
	pre, reason := a.consumePrecheck(conn, p.PrecheckToken, proto.DevinEventPermissionRequest)
	if pre == nil {
		return proto.DevinRegisterResult{Action: proto.PermissionActionRelease, Reason: reason}, nil
	}

	toolInput := bytes.TrimSpace(p.ToolInput)
	if len(toolInput) > proto.MaxPermissionToolInputBytes {
		return proto.DevinRegisterResult{Action: proto.PermissionActionRelease, Reason: "input_too_large"}, nil
	}
	if len(toolInput) > 0 && !json.Valid(toolInput) {
		return proto.DevinRegisterResult{Action: proto.PermissionActionRelease, Reason: "invalid_tool_input"}, nil
	}
	if len(toolInput) == 0 {
		toolInput = json.RawMessage(`{}`)
	}
	toolInputSHA := devinhook.ToolInputSHA256(toolInput)

	// Optional deterministic test seam right before entering PermissionRegistry (P1-03).
	if a.beforeRegisterHook != nil {
		a.beforeRegisterHook()
	}

	var reqIDHolder string
	info := proto.PermissionRequestInfo{
		AgentKind:         proto.PermissionAgentDevin,
		Kind:              proto.PermissionKindPermission,
		Scope:             pre.scope,
		GatewayInstanceID: pre.gatewayInstanceID,
		LaunchToken:       pre.launchToken,
		SessionID:         pre.sessionID,
		CWD:               pre.cwd,
		PromptID:          pre.promptID,
		ToolUseID:         pre.toolUseID,
		ToolName:          pre.toolName,
		ToolInput:         toolInput,
		AllowDisabled:     pre.allowDisabled,
	}
	dedupKey := devinDedupKey(pre.launchToken, pre.sessionID, pre.toolUseID)

	reg := DevinHookRegistration{
		Info:              info,
		Scope:             pre.scope,
		PolicyGen:         pre.policyGen,
		DedupKey:          dedupKey,
		WebSubmitDeadline: pre.webSubmitDeadline,
		HoldDeadline:      pre.holdDeadline,
		PollInterval:      a.bindingPollInterval,
		// Atomic pre-insert guard under PermissionRegistry.mu -> a.mu (P1-03).
		BeforeInsert: func(id string) (bool, string) {
			reqIDHolder = id
			a.mu.Lock()
			defer a.mu.Unlock()
			sp := a.policies[pre.scope]
			if ok, rsn := a.scopeEligibleLocked(sp); !ok {
				return false, rsn
			}
			if sp.policyGen != pre.policyGen {
				return false, proto.PermissionReasonClosed
			}
			b, has := a.bindings[pre.launchToken]
			if !has || b.Tombstoned {
				return false, proto.PermissionReasonBindingLost
			}
			if exp, recent := a.recentDedup[dedupKey]; recent && a.nowFn().Before(exp) {
				return false, proto.PermissionReasonDuplicateCall
			}
			return true, ""
		},
		CheckBinding: func() bool {
			return a.isBindingAndPolicyStillLive(pre.scope, pre.policyGen, pre.launchToken, pre.sessionID)
		},
		// Round 3 §1: CustomDecide runs WITHOUT holding r.mu and WITHOUT writing
		// a.decidedByReq / a.pendingDeliveries. All authoritative writes happen in
		// OnCommitDecision under r.mu -> a.mu right before waking the hook.
		CustomDecide: func(dp proto.PermissionDecideParams) (json.RawMessage, string, *proto.RPCError) {
			behavior := strings.TrimSpace(dp.Behavior)
			if behavior != proto.PermissionBehaviorAllow && behavior != proto.PermissionBehaviorDeny {
				return nil, "", &proto.RPCError{Code: proto.ErrInvalidParams, Message: "devin behavior must be allow or deny"}
			}
			a.mu.Lock()
			sp := a.policies[pre.scope]
			if ok, rsn := a.scopeEligibleLocked(sp); !ok {
				a.mu.Unlock()
				return nil, "", &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: rsn}
			}
			if sp.policyGen != pre.policyGen {
				a.mu.Unlock()
				return nil, "", &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: proto.PermissionReasonClosed}
			}
			if behavior == proto.PermissionBehaviorAllow && (pre.allowDisabled || !sp.allowPermitted) {
				a.mu.Unlock()
				return nil, "", &proto.RPCError{Code: proto.ErrNotSupported, Message: "web allow is disabled while other PermissionRequest hooks are configured"}
			}
			a.mu.Unlock()

			// Re-verify live process binding before committing decision (P1-04).
			if !a.isBindingStillLive(pre.launchToken, pre.sessionID) {
				return nil, "", &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: proto.PermissionReasonBindingLost}
			}
			if a.beforeDecideCommitHook != nil {
				a.beforeDecideCommitHook()
			}

			var marker string
			if behavior == proto.PermissionBehaviorDeny {
				// Generate >=128-bit single-use marker; NEVER log it (v5 §2, task §2).
				marker = daemon.RandomHex(16)
			}
			out, err := proto.BuildDevinPermissionHookOutput(behavior, dp.Message, marker)
			if err != nil {
				return nil, "", &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
			}
			return out, marker, nil
		},
		// Round 3 §1: Runs atomically under PermissionRegistry.mu -> a.mu right before
		// finishLocked wakes resCh. Re-verifies full policy/gen/binding/allow eligibility
		// and ONLY writes decided/pendingDeliveries on commit success.
		OnCommitDecision: func(dp proto.PermissionDecideParams, behavior string) *proto.RPCError {
			a.mu.Lock()
			defer a.mu.Unlock()
			sp := a.policies[pre.scope]
			if ok, rsn := a.scopeEligibleLocked(sp); !ok {
				return &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: rsn}
			}
			if sp.policyGen != pre.policyGen {
				return &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: proto.PermissionReasonClosed}
			}
			if behavior == proto.PermissionBehaviorAllow && (pre.allowDisabled || !sp.allowPermitted) {
				return &proto.RPCError{Code: proto.ErrNotSupported, Message: "web allow is disabled while other PermissionRequest hooks are configured"}
			}
			b, has := a.bindings[pre.launchToken]
			if !has || b.Tombstoned {
				return &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: proto.PermissionReasonBindingLost}
			}
			now := a.nowFn()
			if (!pre.webSubmitDeadline.IsZero() && !now.Before(pre.webSubmitDeadline)) ||
				(!pre.holdDeadline.IsZero() && !now.Before(pre.holdDeadline)) {
				return &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: proto.PermissionReasonTimeout}
			}
			a.recordDecidedLocked(
				dp.ID, pre.scope, pre.launchToken, pre.sessionID,
				pre.toolUseID, pre.toolName, toolInput, toolInputSHA, behavior, now,
			)
			a.recordDeliveryLocked(
				dp.ID, pre.scope, pre.peerPID, pre.launchToken, pre.sessionID, pre.toolUseID, now,
			)
			return nil
		},
		OnResolved: func(resInfo proto.PermissionRequestInfo, resReason, resBehavior string) {
			if reqIDHolder == "" {
				reqIDHolder = resInfo.ID
			}
			// Record short-lived dedup on decided calls so duplicate hook deliveries
			// cannot spawn a second conflicting instance (P1-12).
			if resReason == proto.PermissionReasonCorral {
				a.mu.Lock()
				now := a.nowFn()
				if len(a.recentDedup) >= maxDevinRecentDedup {
					a.pruneLocked(now)
				}
				a.recentDedup[dedupKey] = now.Add(devinRecentDedupTTL)
				a.mu.Unlock()
			}
		},
	}

	reqID, regRes := a.perms.RegisterDevinHook(ctx, conn, reg)
	return proto.DevinRegisterResult{
		Action:    regRes.Action,
		RequestID: reqID,
		Output:    regRes.Output,
		Reason:    regRes.Reason,
	}, nil
}

// HandleDelivered records the independent post-stdout-close delivery confirmation
// sent by the Devin hook client after closing stdout (v4 二.4.2, P2-05).
// Requires exact binding to the original decided request, peer PID, launch token,
// session ID, and tool_use_id, with one-shot idempotent consumption.
func (a *DevinAdapter) HandleDelivered(conn *daemon.Conn, p proto.DevinDeliveredParams) (proto.DevinDeliveredResult, *proto.RPCError) {
	if conn != nil {
		conn.MarkHook()
	}
	reqID := strings.TrimSpace(p.RequestID)
	tok := strings.TrimSpace(p.LaunchToken)
	sid := strings.TrimSpace(p.SessionID)
	tid := strings.TrimSpace(p.ToolUseID)
	if reqID == "" || !proto.ValidPermissionLaunchToken(tok) || sid == "" || tid == "" {
		return proto.DevinDeliveredResult{OK: false}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing delivery confirmation fields"}
	}
	peerPID := 0
	if conn != nil {
		peerPID = conn.PeerPID()
	}

	a.mu.Lock()
	pd, exists := a.pendingDeliveries[reqID]
	if !exists {
		a.mu.Unlock()
		return proto.DevinDeliveredResult{OK: false}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "unknown request_id for delivery confirmation"}
	}
	if pd.launchToken != tok || pd.sessionID != sid || pd.toolUseID != tid {
		a.mu.Unlock()
		return proto.DevinDeliveredResult{OK: false}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "delivery confirmation metadata mismatch"}
	}
	if peerPID > 0 && pd.peerPID > 0 && peerPID != pd.peerPID {
		a.mu.Unlock()
		return proto.DevinDeliveredResult{OK: false}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "delivery confirmation peer PID mismatch"}
	}
	if pd.consumed {
		// One-shot idempotent replay with exact matching identity.
		a.mu.Unlock()
		return proto.DevinDeliveredResult{OK: true}, nil
	}
	pd.consumed = true
	scope := pd.scope
	a.mu.Unlock()

	if a.emit != nil {
		_, _ = a.emit(proto.EventPermissionDelivered, proto.PermissionDeliveredEventData{
			ID:          reqID,
			Scope:       scope,
			AgentKind:   proto.PermissionAgentDevin,
			LaunchToken: tok,
			SessionID:   sid,
			ToolUseID:   tid,
			Delivered:   p.Delivered,
			Error:       strings.TrimSpace(p.Error),
			AtMs:        a.nowFn().UnixMilli(),
		})
	}
	return proto.DevinDeliveredResult{OK: true}, nil
}

// HandlePostToolUse processes Phase 2 of a Corral-owned Devin PostToolUse hook:
//   - Re-checks scope policy & managed web-decided instance (P1-01).
//   - Compares canonical tool_input AND tool_input_sha against the approved request (P1-14).
//   - On mismatch, trips the host circuit breaker, revokes all pending Devin requests,
//     and pushes EventDevinCircuitBreak + EventPermissionPostToolUse(InputMismatch=true).
//   - Respects effective Capabilities.ExecutionResult (P1-15).
func (a *DevinAdapter) HandlePostToolUse(conn *daemon.Conn, p proto.DevinPostToolUseParams) (proto.DevinPostToolUseResult, *proto.RPCError) {
	if conn != nil {
		conn.MarkHook()
	}
	pre, reason := a.consumePrecheck(conn, p.PrecheckToken, proto.DevinEventPostToolUse)
	if pre == nil {
		return proto.DevinPostToolUseResult{OK: false}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: reason}
	}

	toolInput := bytes.TrimSpace(p.ToolInput)
	if len(toolInput) > proto.MaxPermissionToolInputBytes {
		toolInput = nil
	}
	if len(toolInput) > 0 && !json.Valid(toolInput) {
		toolInput = nil
	}
	toolInputSHA := strings.TrimSpace(p.ToolInputSHA)
	if toolInputSHA == "" && len(toolInput) > 0 {
		toolInputSHA = devinhook.ToolInputSHA256(toolInput)
	}

	toolResp := bytes.TrimSpace(p.ToolResponse)
	if len(toolResp) > proto.MaxDevinPostToolResponseBytes {
		toolResp = nil
	}

	// Round 3 §9: Use the exact unique request_id pinned during Phase 1 precheck;
	// never re-lookup by reusable native call key in Phase 2.
	reqID := strings.TrimSpace(pre.matchedReqID)
	if reqID == "" {
		return proto.DevinPostToolUseResult{OK: false}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "unmanaged_call"}
	}
	a.mu.Lock()
	sp := a.policies[pre.scope]
	if ok, rsn := a.scopeEligibleLocked(sp); !ok {
		a.mu.Unlock()
		return proto.DevinPostToolUseResult{OK: false}, &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: rsn}
	}
	dec, hasDec := a.decidedByReq[reqID]
	var decInput json.RawMessage
	var decInputSHA string
	if hasDec {
		if dec.postConsumed {
			a.mu.Unlock()
			return proto.DevinPostToolUseResult{OK: false}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "duplicate_post_tool_use"}
		}
		dec.postConsumed = true
		decInput = dec.toolInput
		decInputSHA = dec.toolInputSHA
	} else {
		decInput = pre.matchedInput
		decInputSHA = pre.matchedInputSHA
	}
	caps := effectiveScopeCaps(sp)
	a.mu.Unlock()

	// Verify tool_input integrity (both raw JSON and canonical SHA-256 fallback for oversized inputs, P1-14).
	inputMismatch := false
	if len(toolInput) > 0 && len(decInput) > 0 {
		if !devinhook.ToolInputMatches(decInput, toolInput) {
			inputMismatch = true
		}
	} else if toolInputSHA != "" && decInputSHA != "" {
		if toolInputSHA != decInputSHA {
			inputMismatch = true
		}
	} else {
		// Cannot verify executed tool_input against approved request -> fail closed (P1-14).
		inputMismatch = true
	}

	var parsed devinhook.PostToolUseOutcome
	if inputMismatch {
		parsed = devinhook.PostToolUseOutcome{Kind: "input_mismatch"}
	} else if caps.ExecutionResult {
		parsed = devinhook.ParsePostToolUseResponse(toolResp)
	} else {
		// P1-15: execution_result capability degraded -> do not claim completed/failed outcome.
		parsed = devinhook.PostToolUseOutcome{Kind: "unknown"}
	}

	if inputMismatch {
		a.mu.Lock()
		a.hostCircuitBroken = true
		for _, s := range a.policies {
			s.circuitBroken = true
			s.policyGen++
		}
		a.purgePrechecksForScopeLocked("")
		a.mu.Unlock()

		if a.log != nil {
			a.log.Warn("devin PostToolUse tool_input mismatch; tripping host circuit breaker",
				"request_id", reqID, "tool", pre.toolName, "scope", pre.scope)
		}
		if a.perms != nil {
			a.perms.RevokeByAgentKind(proto.PermissionAgentDevin, proto.PermissionReasonCircuitBreaker)
		}
		if a.emit != nil {
			_, _ = a.emit(proto.EventDevinCircuitBreak, proto.DevinCircuitBreakEventData{
				Scope:       pre.scope,
				LaunchToken: pre.launchToken,
				SessionID:   pre.sessionID,
				ToolUseID:   pre.toolUseID,
				Reason:      "post_tool_use_input_mismatch",
				AtMs:        a.nowFn().UnixMilli(),
			})
		}
	}

	if a.emit != nil {
		_, _ = a.emit(proto.EventPermissionPostToolUse, proto.PermissionPostToolUseEventData{
			ID:                reqID,
			Scope:             pre.scope,
			AgentKind:         proto.PermissionAgentDevin,
			LaunchToken:       pre.launchToken,
			SessionID:         pre.sessionID,
			PromptID:          pre.promptID,
			ToolUseID:         pre.toolUseID,
			ToolName:          pre.toolName,
			ToolInput:         toolInput,
			ToolInputSHA:      toolInputSHA,
			InputMismatch:     inputMismatch,
			OutcomeKind:       parsed.Kind,
			ExitCode:          parsed.ExitCode,
			BackgroundID:      parsed.BackgroundID,
			ResponseTruncated: p.ResponseTruncated,
			AtMs:              a.nowFn().UnixMilli(),
		})
	}

	return proto.DevinPostToolUseResult{
		OK:            true,
		InputMismatch: inputMismatch,
	}, nil
}

func (a *DevinAdapter) consumePrecheck(conn *daemon.Conn, token, wantEvent string) (*devinPrecheckEntry, string) {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return nil, "missing_precheck_token"
	}
	now := a.nowFn()
	peerPID := 0
	if conn != nil {
		peerPID = conn.PeerPID()
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, proto.PermissionReasonShutdown
	}
	pre, ok := a.prechecks[tok]
	if !ok {
		return nil, "unknown_precheck_token"
	}
	delete(a.prechecks, tok)
	if pre.eventType != wantEvent {
		return nil, "precheck_event_mismatch"
	}
	if !now.Before(pre.expiresAt) {
		return nil, proto.PermissionReasonTimeout
	}
	if peerPID > 0 && pre.peerPID > 0 && peerPID != pre.peerPID {
		return nil, "peer_pid_mismatch"
	}
	return pre, ""
}

// findUniqueActiveDecidedLocked returns the unique unconsumed, unexpired
// decided record for dedupKey. Returns nil with "unmanaged_call" if none exist,
// or "ambiguous_call" if multiple active instances share the same native call key
// (Round 3 §9).
func (a *DevinAdapter) findUniqueActiveDecidedLocked(dedupKey string, now time.Time) (*devinDecidedRecord, string) {
	ids := a.decidedByKey[dedupKey]
	if len(ids) == 0 {
		return nil, "unmanaged_call"
	}
	var active []*devinDecidedRecord
	kept := ids[:0]
	for _, id := range ids {
		rec, ok := a.decidedByReq[id]
		if !ok || now.Sub(rec.at) > devinDecidedRecordTTL {
			continue
		}
		kept = append(kept, id)
		if !rec.postConsumed {
			active = append(active, rec)
		}
	}
	if len(kept) == 0 {
		delete(a.decidedByKey, dedupKey)
	} else {
		a.decidedByKey[dedupKey] = kept
	}
	if len(active) == 0 {
		return nil, "unmanaged_call"
	}
	if len(active) > 1 {
		return nil, "ambiguous_call"
	}
	return active[0], ""
}

func (a *DevinAdapter) recordDecidedLocked(
	reqID, scope, launchToken, sessionID, toolUseID, toolName string,
	toolInput json.RawMessage,
	toolInputSHA, behavior string,
	now time.Time,
) {
	if reqID == "" {
		return
	}
	if len(a.decidedByReq) >= maxDevinDecidedCache {
		a.pruneLocked(now)
	}
	for len(a.decidedByReq) >= maxDevinDecidedCache && len(a.decidedOrder) > 0 {
		oldestID := a.decidedOrder[0]
		a.decidedOrder = a.decidedOrder[1:]
		a.deleteDecidedByReqLocked(oldestID)
	}
	key := devinDedupKey(launchToken, sessionID, toolUseID)
	if _, existed := a.decidedByReq[reqID]; !existed {
		a.decidedOrder = append(a.decidedOrder, reqID)
		a.decidedByKey[key] = append(a.decidedByKey[key], reqID)
	}
	a.decidedByReq[reqID] = &devinDecidedRecord{
		requestID:    reqID,
		dedupKey:     key,
		scope:        scope,
		launchToken:  launchToken,
		sessionID:    sessionID,
		toolUseID:    toolUseID,
		toolName:     toolName,
		toolInput:    append(json.RawMessage(nil), toolInput...),
		toolInputSHA: toolInputSHA,
		behavior:     behavior,
		at:           now,
	}
}

func (a *DevinAdapter) deleteDecidedByReqLocked(reqID string) {
	rec, ok := a.decidedByReq[reqID]
	if !ok {
		return
	}
	delete(a.decidedByReq, reqID)
	ids := a.decidedByKey[rec.dedupKey]
	if len(ids) == 0 {
		return
	}
	kept := ids[:0]
	for _, id := range ids {
		if id != reqID {
			kept = append(kept, id)
		}
	}
	if len(kept) == 0 {
		delete(a.decidedByKey, rec.dedupKey)
	} else {
		a.decidedByKey[rec.dedupKey] = kept
	}
}

func (a *DevinAdapter) recordDeliveryLocked(
	reqID, scope string,
	peerPID int,
	launchToken, sessionID, toolUseID string,
	now time.Time,
) {
	if reqID == "" {
		return
	}
	if len(a.pendingDeliveries) >= maxDevinDeliveries {
		a.pruneLocked(now)
	}
	a.pendingDeliveries[reqID] = &devinPendingDelivery{
		requestID:   reqID,
		scope:       scope,
		peerPID:     peerPID,
		launchToken: launchToken,
		sessionID:   sessionID,
		toolUseID:   toolUseID,
		at:          now,
	}
}

func (a *DevinAdapter) prunePrechecksLocked(now time.Time) {
	for k, v := range a.prechecks {
		if !now.Before(v.expiresAt) {
			delete(a.prechecks, k)
		}
	}
}

func (a *DevinAdapter) evictOldestBindingLocked() bool {
	var oldestKey string
	var oldestTime time.Time
	// Prefer tombstoned or unbound bindings first.
	for k, b := range a.bindings {
		if b.Tombstoned || !b.ProcBound {
			if oldestKey == "" || b.UpdatedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = b.UpdatedAt
			}
		}
	}
	if oldestKey == "" {
		for k, b := range a.bindings {
			if oldestKey == "" || b.UpdatedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = b.UpdatedAt
			}
		}
	}
	if oldestKey == "" {
		return false
	}
	delete(a.bindings, oldestKey)
	return true
}

func (a *DevinAdapter) pruneLocked(now time.Time) {
	a.prunePrechecksLocked(now)
	keptOrder := a.decidedOrder[:0]
	for _, id := range a.decidedOrder {
		v, ok := a.decidedByReq[id]
		if !ok {
			continue
		}
		if now.Sub(v.at) > devinDecidedRecordTTL {
			a.deleteDecidedByReqLocked(id)
			continue
		}
		keptOrder = append(keptOrder, id)
	}
	a.decidedOrder = keptOrder

	for k, b := range a.bindings {
		if b.Tombstoned && now.Sub(b.UpdatedAt) > devinRecentDedupTTL {
			delete(a.bindings, k)
			continue
		}
		if !b.ProcBound && !b.UnboundDeadline.IsZero() && now.After(b.UnboundDeadline) {
			delete(a.bindings, k)
			continue
		}
		if now.Sub(b.UpdatedAt) > devinBindingTTL {
			delete(a.bindings, k)
		}
	}
	for k, pd := range a.pendingDeliveries {
		if now.Sub(pd.at) > devinDeliveryTTL {
			delete(a.pendingDeliveries, k)
		}
	}
	for k, exp := range a.recentDedup {
		if !now.Before(exp) {
			delete(a.recentDedup, k)
		}
	}
}

func (a *DevinAdapter) tombstoneBindingAndRevoke(launchToken string) {
	a.mu.Lock()
	if b, ok := a.bindings[launchToken]; ok {
		b.Tombstoned = true
		b.UpdatedAt = a.nowFn()
	}
	a.purgePrechecksForLaunchLocked(launchToken)
	a.mu.Unlock()
	if a.perms != nil {
		a.perms.RevokeByLaunchToken(proto.PermissionAgentDevin, launchToken, proto.PermissionReasonBindingLost)
	}
}

func devinDedupKey(launchToken, sessionID, toolUseID string) string {
	return "devin:" + launchToken + ":" + sessionID + ":" + toolUseID
}

// bindingMatchesProc enforces strict verified Devin 3000.17.20 process identity (P1-04):
//   - interactive devin PID + start time
//   - devin acp child PID + start time (required!)
//   - foreground state
//   - unique non-empty DevinSessionID matching sessionID
//   - exact pane binding (HERDR_PANE_ID or TMUX_PANE)
func bindingMatchesProc(b *DevinLaunchBinding, id DevinProcIdentity, sessionID string) bool {
	if !id.Foreground || id.DevinPID <= 0 || id.DevinStart == "" {
		return false
	}
	// P1-04: devin acp child process is mandatory on verified Devin 3000.17.20.
	if id.ACPPID <= 0 || id.ACPStart == "" {
		return false
	}
	// P1-04: unique non-empty session lock matching sessionID is mandatory.
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(id.DevinSessionID) == "" || id.DevinSessionID != sessionID {
		return false
	}
	if b.DevinPID > 0 && (id.DevinPID != b.DevinPID || id.DevinStart != b.DevinStart) {
		return false
	}
	if b.ACPPID > 0 && (id.ACPPID != b.ACPPID || id.ACPStart != b.ACPStart) {
		return false
	}
	if b.DevinSessionID != "" && b.DevinSessionID != sessionID {
		return false
	}
	if b.Mode == "herdr" && b.Pane != "" && id.HerdrPaneID != b.Pane {
		return false
	}
	if b.Mode == "tmux" && b.TmuxPane != "" && id.TmuxPane != b.TmuxPane {
		return false
	}
	return true
}

func (a *DevinAdapter) isBindingAndPolicyStillLive(scope string, policyGen uint64, launchToken, sessionID string) bool {
	a.mu.Lock()
	sp := a.policies[scope]
	ok, _ := a.scopeEligibleLocked(sp)
	if !ok || sp.policyGen != policyGen {
		a.mu.Unlock()
		return false
	}
	a.mu.Unlock()
	return a.isBindingStillLive(launchToken, sessionID)
}

func (a *DevinAdapter) isBindingStillLive(launchToken, sessionID string) bool {
	a.mu.Lock()
	b, ok := a.bindings[launchToken]
	if !ok || b.Tombstoned {
		a.mu.Unlock()
		return false
	}
	bc := *b
	a.mu.Unlock()

	if !bc.ProcBound || bc.DevinPID <= 0 || bc.ACPPID <= 0 {
		return false
	}
	id, ok := a.procVerifier(bc.ACPPID, &bc, sessionID)
	if !ok || !bindingMatchesProc(&bc, id, sessionID) {
		// P1-05: Once a bound Devin process loses identity or exits, permanently
		// tombstone the launch token so a manually restarted devin cannot reclaim it.
		a.mu.Lock()
		if live, exists := a.bindings[launchToken]; exists && live.ProcBound {
			live.Tombstoned = true
			live.UpdatedAt = a.nowFn()
		}
		a.mu.Unlock()
		return false
	}
	return true
}

// verifyDevinProcIdentity walks Linux /proc from peerPID using Locator's
// capability-checked capReader (proto.ReadProc + declared ReadEnv* caps) to
// strictly verify:
//  1. owning interactive `devin` process + start time,
//  2. its `devin acp` child process (ppid == devinPID) + start time,
//  3. pane environment variables (HERDR_PANE_ID / HERDR_SOCKET_PATH or TMUX_PANE),
//  4. foreground status,
//  5. unique non-empty session lock file (`*.lock` under `/devin/cli/sessions/` or
//     `/devin/cli/`) matching sessionID (P1-04).
func (a *DevinAdapter) verifyDevinProcIdentity(peerPID int, b *DevinLaunchBinding, sessionID string) (DevinProcIdentity, bool) {
	if a.locator == nil || peerPID <= 0 || b == nil || strings.TrimSpace(sessionID) == "" {
		return DevinProcIdentity{}, false
	}
	l := a.locator

	var (
		devinPIDStr string
		devinStat   procStat
		acpPIDStr   string
		acpStat     procStat
	)

	// Walk ancestor chain from peerPID up to find `devin acp` and interactive `devin`.
	cur := strconv.Itoa(peerPID)
	seen := make(map[string]bool, maxDevinProcAncHops)
	for hop := 0; hop < maxDevinProcAncHops && cur != "" && cur != "0" && cur != "1"; hop++ {
		if seen[cur] {
			break
		}
		seen[cur] = true
		st, ok := l.readProcStat(cur)
		if !ok {
			break
		}
		comm, _ := l.readCommRaw(cur)
		if comm == "devin" {
			args := l.readCmdlineArgs(cur)
			if isDevinACPArgs(args) {
				if acpPIDStr == "" {
					acpPIDStr = cur
					acpStat = st
				}
			} else if dvInterFromArgs(args) {
				devinPIDStr = cur
				devinStat = st
				break
			}
		}
		cur = st.ppid
	}

	if devinPIDStr == "" {
		return DevinProcIdentity{}, false
	}
	devinPID, err := strconv.Atoi(devinPIDStr)
	if err != nil || devinPID <= 0 || devinStat.start == "" {
		return DevinProcIdentity{}, false
	}

	// If hook was spawned directly by interactive devin (not via devin acp),
	// locate its `devin acp` direct child process.
	if acpPIDStr == "" {
		for _, pid := range l.listProcPIDs() {
			if pid == devinPIDStr {
				continue
			}
			comm, ok := l.readCommRaw(pid)
			if !ok || comm != "devin" {
				continue
			}
			st, ok := l.readProcStat(pid)
			if !ok || st.ppid != devinPIDStr {
				continue
			}
			if isDevinACPArgs(l.readCmdlineArgs(pid)) {
				acpPIDStr = pid
				acpStat = st
				break
			}
		}
	}

	// P1-04: Both `devin` and its `devin acp` child MUST be alive and parent-child linked.
	if acpPIDStr == "" || acpStat.start == "" || acpStat.ppid != devinPIDStr {
		return DevinProcIdentity{}, false
	}
	acpPID, err := strconv.Atoi(acpPIDStr)
	if err != nil || acpPID <= 0 {
		return DevinProcIdentity{}, false
	}

	// Inspect declared pane environment variables on the interactive devin process.
	pidDir := filepath.Join(l.procRoot, devinPIDStr)
	kvs, _ := l.rd.readProcEnv(pidDir,
		proto.ReadEnvHerdrPaneID,
		proto.ReadEnvHerdrSocketPath,
		proto.ReadEnvTmux,
		proto.ReadEnvTmuxPane,
	)
	herdrPane := firstEnvVal(kvs, "HERDR_PANE_ID")
	herdrSock := firstEnvVal(kvs, "HERDR_SOCKET_PATH")
	tmuxPane := firstEnvVal(kvs, "TMUX_PANE")

	// Enforce pane binding against the interactive devin process's actual environment.
	if b.Mode == "herdr" {
		if b.Pane != "" && herdrPane != b.Pane {
			return DevinProcIdentity{}, false
		}
		if b.HerdrSocket != "" && herdrSock != b.HerdrSocket {
			return DevinProcIdentity{}, false
		}
	} else if b.Mode == "tmux" {
		if b.TmuxPane != "" && tmuxPane != b.TmuxPane {
			return DevinProcIdentity{}, false
		}
	}

	// P1-04: Enforce unique, non-empty session lock matching sessionID across devin acp & devin.
	acpLinks := l.listFDLinks(filepath.Join(l.procRoot, acpPIDStr))
	devLinks := l.listFDLinks(pidDir)
	combinedLinks := make([]string, 0, len(acpLinks)+len(devLinks))
	combinedLinks = append(combinedLinks, acpLinks...)
	combinedLinks = append(combinedLinks, devLinks...)
	lockSID, _, _ := dvFdsFromLinks(combinedLinks)
	if lockSID == "" || lockSID != sessionID {
		return DevinProcIdentity{}, false
	}

	fg := devinStat.fg == "1" || acpStat.fg == "1"

	id := DevinProcIdentity{
		DevinPID:       devinPID,
		DevinStart:     devinStat.start,
		ACPPID:         acpPID,
		ACPStart:       acpStat.start,
		DevinSessionID: lockSID,
		HerdrPaneID:    herdrPane,
		HerdrSocket:    herdrSock,
		TmuxPane:       tmuxPane,
		Foreground:     fg,
	}
	if !bindingMatchesProc(b, id, sessionID) {
		return DevinProcIdentity{}, false
	}
	return id, true
}

func isDevinACPArgs(args []string) bool {
	for i := 1; i < len(args); i++ {
		if args[i] == "acp" {
			return true
		}
	}
	return false
}
