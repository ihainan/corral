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
	maxDevinDecidedCache  = 512
	devinPrecheckTTL      = 15 * time.Second
	devinDecidedRecordTTL = 2 * time.Hour
	devinBindingTTL       = 24 * time.Hour
	maxDevinProcAncHops   = 16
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
	// ProcVerifier overrides Linux /proc process-tree verification in unit tests.
	ProcVerifier func(peerPID int, b *DevinLaunchBinding, sessionID string) (DevinProcIdentity, bool)
}

// DevinProcIdentity holds the live process identity of an interactive Devin
// process and its optional `devin acp` child holding the session lock.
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
	LaunchToken    string
	Mode           string // "herdr" or "tmux"
	HerdrSocket    string
	HerdrWorkspace string
	Pane           string
	TmuxSocket     string
	TmuxSessionID  string
	TmuxPane       string
	WebSessionID   string
	CreatedAt      time.Time
	UpdatedAt      time.Time

	// Pinned once verified against live /proc on first hook invocation.
	ProcBound      bool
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
}

type devinDecidedRecord struct {
	requestID   string
	launchToken string
	sessionID   string
	toolUseID   string
	toolName    string
	toolInput   json.RawMessage
	behavior    string
	at          time.Time
}

type devinRuntimePolicy struct {
	enabled         bool
	webOnline       bool
	devinVersion    string
	versionAdmitted bool
	allowPermitted  bool
}

// DevinAdapter implements the AgentKind=devin structured approval pipeline on
// corrald. It reuses PermissionRegistry for request tracking, mutex, expiration,
// and event fanout while keeping Devin's two-phase handshake, identity binding,
// deadline chain, marker generation, delivery ack, and PostToolUse circuit
// breaker completely separate from Claude Code's tracker and output format.
type DevinAdapter struct {
	locator           *Locator
	perms             *PermissionRegistry
	emit              func(eventName string, data any) (proto.Event, error)
	connectedGateways func() int
	log               *slog.Logger
	nowFn             func() time.Time

	webSubmitBudget     time.Duration
	registryHoldBudget  time.Duration
	hookClientBudget    time.Duration
	bindingPollInterval time.Duration
	procVerifier        func(peerPID int, b *DevinLaunchBinding, sessionID string) (DevinProcIdentity, bool)

	mu            sync.Mutex
	closed        bool
	policy        devinRuntimePolicy
	circuitBroken bool
	circuitReason string
	bindings      map[string]*DevinLaunchBinding
	prechecks     map[string]*devinPrecheckEntry
	decided       map[string]*devinDecidedRecord // key: devinCallKey(launchToken, sessionID, toolUseID)
}

// NewDevinAdapter creates a DevinAdapter attached to perms.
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
	pollInt := opts.BindingPollInterval
	if pollInt <= 0 {
		pollInt = 500 * time.Millisecond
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
		bindingPollInterval: pollInt,
		bindings:            make(map[string]*DevinLaunchBinding),
		prechecks:           make(map[string]*devinPrecheckEntry),
		decided:             make(map[string]*devinDecidedRecord),
	}
	if opts.ProcVerifier != nil {
		a.procVerifier = opts.ProcVerifier
	} else {
		a.procVerifier = a.verifyDevinProcIdentity
	}
	return a
}

// Close marks the adapter closed and revokes pending Devin requests.
func (a *DevinAdapter) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.closed = true
	clear(a.prechecks)
	a.mu.Unlock()
	if a.perms != nil {
		a.perms.RevokeByAgentKind(proto.PermissionAgentDevin, proto.PermissionReasonShutdown)
	}
}

func devinCallKey(launchToken, sessionID, toolUseID string) string {
	return launchToken + "\x00" + sessionID + "\x00" + toolUseID
}

func devinDedupKey(launchToken, sessionID, toolUseID string) string {
	return "devin:" + launchToken + ":" + sessionID + ":" + toolUseID
}

// HandleBind registers or updates an authoritative launch binding for a Corral-started Devin pane.
func (a *DevinAdapter) HandleBind(p proto.DevinBindParams) (proto.DevinBindResult, *proto.RPCError) {
	tok := strings.TrimSpace(p.LaunchToken)
	if !proto.ValidPermissionLaunchToken(tok) {
		return proto.DevinBindResult{}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "invalid launch_token"}
	}
	mode := strings.TrimSpace(p.Mode)
	if mode != "herdr" && mode != "tmux" {
		return proto.DevinBindResult{}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "mode must be herdr or tmux"}
	}
	if mode == "herdr" && strings.TrimSpace(p.Pane) == "" {
		return proto.DevinBindResult{}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "herdr binding requires pane"}
	}
	if mode == "tmux" && strings.TrimSpace(p.TmuxPane) == "" && strings.TrimSpace(p.TmuxSessionID) == "" {
		return proto.DevinBindResult{}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "tmux binding requires tmux_pane or tmux_session_id"}
	}

	now := a.nowFn()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked(now)
	if existing, ok := a.bindings[tok]; ok {
		// Allow completing pane/session details before proc pinning, never silently retargeting a pinned proc.
		if !existing.ProcBound {
			existing.Mode = mode
			if p.HerdrSocket != "" {
				existing.HerdrSocket = strings.TrimSpace(p.HerdrSocket)
			}
			if p.HerdrWorkspace != "" {
				existing.HerdrWorkspace = strings.TrimSpace(p.HerdrWorkspace)
			}
			if p.Pane != "" {
				existing.Pane = strings.TrimSpace(p.Pane)
			}
			if p.TmuxSocket != "" {
				existing.TmuxSocket = strings.TrimSpace(p.TmuxSocket)
			}
			if p.TmuxSessionID != "" {
				existing.TmuxSessionID = strings.TrimSpace(p.TmuxSessionID)
			}
			if p.TmuxPane != "" {
				existing.TmuxPane = strings.TrimSpace(p.TmuxPane)
			}
			if p.WebSessionID != "" {
				existing.WebSessionID = strings.TrimSpace(p.WebSessionID)
			}
		}
		existing.UpdatedAt = now
		return proto.DevinBindResult{OK: true}, nil
	}

	a.bindings[tok] = &DevinLaunchBinding{
		LaunchToken:    tok,
		Mode:           mode,
		HerdrSocket:    strings.TrimSpace(p.HerdrSocket),
		HerdrWorkspace: strings.TrimSpace(p.HerdrWorkspace),
		Pane:           strings.TrimSpace(p.Pane),
		TmuxSocket:     strings.TrimSpace(p.TmuxSocket),
		TmuxSessionID:  strings.TrimSpace(p.TmuxSessionID),
		TmuxPane:       strings.TrimSpace(p.TmuxPane),
		WebSessionID:   strings.TrimSpace(p.WebSessionID),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	return proto.DevinBindResult{OK: true}, nil
}

// HandlePolicy applies runtime policy updates from the gateway (host toggle,
// online web client status, version/capability admission, circuit breaker reset/trip)
// and revokes pending Devin cards whenever eligibility is lost.
func (a *DevinAdapter) HandlePolicy(p proto.DevinPolicyParams) (proto.DevinPolicyResult, *proto.RPCError) {
	a.mu.Lock()
	a.policy = devinRuntimePolicy{
		enabled:         p.Enabled,
		webOnline:       p.WebOnline,
		devinVersion:    strings.TrimSpace(p.DevinVersion),
		versionAdmitted: p.VersionAdmitted,
		allowPermitted:  p.AllowPermitted,
	}
	if p.CircuitBroken {
		a.circuitBroken = true
		if p.RevokeReason != "" {
			a.circuitReason = p.RevokeReason
		} else if a.circuitReason == "" {
			a.circuitReason = "policy_circuit_break"
		}
	} else if p.RevokeReason == "reset_breaker" {
		a.circuitBroken = false
		a.circuitReason = ""
	}
	broken := a.circuitBroken
	shouldRevoke := !p.Enabled || !p.VersionAdmitted || broken || !p.WebOnline
	revokeReason := strings.TrimSpace(p.RevokeReason)
	if revokeReason == "" || revokeReason == "reset_breaker" {
		switch {
		case broken:
			revokeReason = proto.PermissionReasonCircuitBreaker
		case !p.WebOnline:
			revokeReason = proto.PermissionReasonNoWebClient
		default:
			revokeReason = proto.PermissionReasonClosed
		}
	}
	a.mu.Unlock()

	revoked := 0
	if shouldRevoke && a.perms != nil {
		revoked = a.perms.RevokeByAgentKind(proto.PermissionAgentDevin, revokeReason)
	}
	return proto.DevinPolicyResult{
		OK:            true,
		CircuitBroken: broken,
		RevokedCount:  revoked,
	}, nil
}

// HandlePrecheck executes Phase 1 of the Devin hook handshake (v4 二.6.2).
// Only minimal identity metadata is accepted here; tool_input is NOT sent yet.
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

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonShutdown}, nil
	}
	a.pruneLocked(now)
	binding, ok := a.bindings[tok]
	if !ok {
		a.mu.Unlock()
		return proto.DevinPrecheckResult{TakeOver: false, Reason: "unknown_launch_token"}, nil
	}
	bindingCopy := *binding
	pol := a.policy
	broken := a.circuitBroken
	a.mu.Unlock()

	if evType == proto.DevinEventPermissionRequest {
		if !pol.enabled {
			return proto.DevinPrecheckResult{TakeOver: false, Reason: "host_disabled"}, nil
		}
		if !pol.versionAdmitted {
			return proto.DevinPrecheckResult{TakeOver: false, Reason: "version_not_admitted"}, nil
		}
		if broken {
			return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonCircuitBreaker}, nil
		}
		if !pol.webOnline || a.connectedGateways() <= 0 {
			return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonNoWebClient}, nil
		}
	}

	// Verify live process lineage (devin / devin acp), foreground state, pane env, and session_id lock.
	procID, validProc := a.procVerifier(peerPID, &bindingCopy, sessionID)
	if !validProc {
		if bindingCopy.ProcBound {
			// Existing binding is no longer valid -> revoke any pending requests for this launch.
			if a.perms != nil {
				a.perms.RevokeByLaunchToken(proto.PermissionAgentDevin, tok, proto.PermissionReasonBindingLost)
			}
		}
		return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonBindingLost}, nil
	}

	// Compute single-origin deadline chain from hook startup time (v4 二.5, v5 §3).
	origin := now
	if p.StartedAtMs > 0 {
		hookStart := time.UnixMilli(p.StartedAtMs)
		if hookStart.Before(now) {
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
	if evType == proto.DevinEventPermissionRequest && a.perms != nil {
		dedupKey := devinDedupKey(tok, sessionID, toolUseID)
		if a.perms.HasPendingExternalKey(dedupKey) {
			return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonDuplicateCall}, nil
		}
	}

	precheckToken := daemon.RandomHex(16)

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return proto.DevinPrecheckResult{TakeOver: false, Reason: proto.PermissionReasonShutdown}, nil
	}
	liveBind, stillExists := a.bindings[tok]
	if !stillExists {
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
	a.prechecks[precheckToken] = &devinPrecheckEntry{
		token:             precheckToken,
		peerPID:           peerPID,
		eventType:         evType,
		startedAt:         origin,
		launchToken:       tok,
		sessionID:         sessionID,
		promptID:          strings.TrimSpace(p.PromptID),
		toolUseID:         toolUseID,
		toolName:          toolName,
		cwd:               strings.TrimSpace(p.CWD),
		allowDisabled:     !pol.allowPermitted,
		webSubmitDeadline: webSubmitDeadline,
		holdDeadline:      holdDeadline,
		expiresAt:         now.Add(devinPrecheckTTL),
	}
	a.mu.Unlock()

	return proto.DevinPrecheckResult{
		TakeOver:            true,
		PrecheckToken:       precheckToken,
		AllowPermitted:      pol.allowPermitted,
		WebSubmitDeadlineMs: webSubmitDeadline.UnixMilli(),
		HoldDeadlineMs:      holdDeadline.UnixMilli(),
		HookWaitDeadlineMs:  hookWaitDeadline.UnixMilli(),
	}, nil
}

// HandleRegister executes Phase 2 for PermissionRequest, blocking until a web
// decision, release, timeout, hook disconnect, or binding invalidation occurs.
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

	// Re-check policy & online web clients right before entering registry.
	a.mu.Lock()
	pol := a.policy
	broken := a.circuitBroken
	a.mu.Unlock()
	if !pol.enabled || !pol.versionAdmitted || broken || !pol.webOnline || a.connectedGateways() <= 0 {
		relReason := proto.PermissionReasonNoWebClient
		if broken {
			relReason = proto.PermissionReasonCircuitBreaker
		} else if !pol.enabled || !pol.versionAdmitted {
			relReason = proto.PermissionReasonClosed
		}
		return proto.DevinRegisterResult{Action: proto.PermissionActionRelease, Reason: relReason}, nil
	}

	var reqIDHolder string
	info := proto.PermissionRequestInfo{
		AgentKind:     proto.PermissionAgentDevin,
		Kind:          proto.PermissionKindPermission,
		LaunchToken:   pre.launchToken,
		SessionID:     pre.sessionID,
		CWD:           pre.cwd,
		PromptID:      pre.promptID,
		ToolUseID:     pre.toolUseID,
		ToolName:      pre.toolName,
		ToolInput:     toolInput,
		AllowDisabled: pre.allowDisabled,
	}

	reqID, res := a.perms.RegisterDevinHook(ctx, conn, DevinHookRegistration{
		Info:              info,
		DedupKey:          devinDedupKey(pre.launchToken, pre.sessionID, pre.toolUseID),
		WebSubmitDeadline: pre.webSubmitDeadline,
		HoldDeadline:      pre.holdDeadline,
		PollInterval:      a.bindingPollInterval,
		CheckBinding: func() bool {
			return a.isBindingStillLive(pre.launchToken, pre.sessionID)
		},
		CustomDecide: func(dec proto.PermissionDecideParams) (json.RawMessage, string, *proto.RPCError) {
			behavior := strings.TrimSpace(dec.Behavior)
			if behavior != proto.PermissionBehaviorAllow && behavior != proto.PermissionBehaviorDeny {
				return nil, "", &proto.RPCError{Code: proto.ErrInvalidParams, Message: "behavior must be allow or deny"}
			}
			a.mu.Lock()
			isBroken := a.circuitBroken
			allowPerm := a.policy.allowPermitted
			a.mu.Unlock()
			if isBroken {
				return nil, "", &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: proto.PermissionReasonCircuitBreaker}
			}
			if !a.isBindingStillLive(pre.launchToken, pre.sessionID) {
				return nil, "", &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: proto.PermissionReasonBindingLost}
			}
			if behavior == proto.PermissionBehaviorAllow && (pre.allowDisabled || !allowPerm) {
				return nil, "", &proto.RPCError{Code: proto.ErrInvalidParams, Message: "web allow is disabled while other PermissionRequest hooks are configured"}
			}
			marker := ""
			if behavior == proto.PermissionBehaviorDeny {
				// 128-bit cryptographically random marker, NEVER logged by corrald (v5 §2).
				marker = daemon.RandomHex(16)
			}
			out, err := proto.BuildDevinPermissionHookOutput(behavior, dec.Message, marker)
			if err != nil {
				return nil, "", &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
			}
			// Record decided tool_input for PostToolUse integrity verification (v4 二.7).
			a.recordDecided(dec.ID, pre.launchToken, pre.sessionID, pre.toolUseID, pre.toolName, toolInput, behavior)
			return out, marker, nil
		},
		OnResolved: func(ri proto.PermissionRequestInfo, _ string, _ string) {
			reqIDHolder = ri.ID
		},
	})
	if reqID == "" {
		reqID = reqIDHolder
	}
	return proto.DevinRegisterResult{
		Action:    res.Action,
		RequestID: reqID,
		Output:    res.Output,
		Reason:    res.Reason,
	}, nil
}

// HandleDelivered records the hook client's post-stdout-close delivery
// confirmation and emits EventPermissionDelivered to connected gateways (v4 二.4.2).
func (a *DevinAdapter) HandleDelivered(conn *daemon.Conn, p proto.DevinDeliveredParams) (proto.DevinDeliveredResult, *proto.RPCError) {
	if conn != nil {
		conn.MarkHook()
	}
	reqID := strings.TrimSpace(p.RequestID)
	tok := strings.TrimSpace(p.LaunchToken)
	sid := strings.TrimSpace(p.SessionID)
	tuid := strings.TrimSpace(p.ToolUseID)
	if reqID == "" || !proto.ValidPermissionLaunchToken(tok) || sid == "" || tuid == "" {
		return proto.DevinDeliveredResult{}, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "invalid delivery confirmation params"}
	}

	a.mu.Lock()
	_, knownBind := a.bindings[tok]
	a.mu.Unlock()
	if !knownBind {
		return proto.DevinDeliveredResult{}, &proto.RPCError{Code: proto.ErrUnauthorized, Message: "unknown launch_token"}
	}

	if a.log != nil {
		a.log.Info("devin permission decision delivery confirmed", "id", reqID, "delivered", p.Delivered)
	}
	if a.emit != nil {
		_, _ = a.emit(proto.EventPermissionDelivered, proto.PermissionDeliveredEventData{
			ID:          reqID,
			AgentKind:   proto.PermissionAgentDevin,
			LaunchToken: tok,
			SessionID:   sid,
			ToolUseID:   tuid,
			Delivered:   p.Delivered,
			Error:       strings.TrimSpace(p.Error),
			AtMs:        a.nowFn().UnixMilli(),
		})
	}
	return proto.DevinDeliveredResult{OK: true}, nil
}

// HandlePostToolUse executes Phase 2 for PostToolUse: verifies tool_input
// consistency against the approval card (tripping the host circuit breaker and
// revoking all pending Devin cards on mismatch per v4 二.7), parses verified
// execution semantics (Exit code: N / background ID per v5 §1.3 & §5.1), and
// emits EventPermissionPostToolUse to gateways.
func (a *DevinAdapter) HandlePostToolUse(conn *daemon.Conn, p proto.DevinPostToolUseParams) (proto.DevinPostToolUseResult, *proto.RPCError) {
	if conn != nil {
		conn.MarkHook()
	}
	pre, _ := a.consumePrecheck(conn, p.PrecheckToken, proto.DevinEventPostToolUse)
	if pre == nil {
		return proto.DevinPostToolUseResult{OK: false}, nil
	}

	toolInput := bytes.TrimSpace(p.ToolInput)
	if len(toolInput) > proto.MaxPermissionToolInputBytes {
		return proto.DevinPostToolUseResult{OK: false}, nil
	}
	if len(toolInput) > 0 && !json.Valid(toolInput) {
		return proto.DevinPostToolUseResult{OK: false}, nil
	}
	toolResp := bytes.TrimSpace(p.ToolResponse)
	if len(toolResp) > proto.MaxDevinPostToolResponseBytes {
		return proto.DevinPostToolUseResult{OK: false}, nil
	}

	callKey := devinCallKey(pre.launchToken, pre.sessionID, pre.toolUseID)
	now := a.nowFn()

	var (
		matchedReqID  string
		inputMismatch bool
		trippedNow    bool
	)
	a.mu.Lock()
	if rec, ok := a.decided[callKey]; ok && rec != nil {
		matchedReqID = rec.requestID
		if !devinhook.ToolInputMatches(rec.toolInput, toolInput) {
			inputMismatch = true
			if !a.circuitBroken {
				a.circuitBroken = true
				a.circuitReason = "tool_input_mismatch"
				trippedNow = true
			}
		}
	}
	a.mu.Unlock()

	if inputMismatch {
		if a.log != nil {
			a.log.Warn("devin PostToolUse tool_input mismatch; tripping circuit breaker", "id", matchedReqID, "tool", pre.toolName)
		}
		if a.perms != nil {
			a.perms.RevokeByAgentKind(proto.PermissionAgentDevin, proto.PermissionReasonCircuitBreaker)
		}
		if a.emit != nil && (trippedNow || inputMismatch) {
			_, _ = a.emit(proto.EventDevinCircuitBreak, proto.DevinCircuitBreakEventData{
				LaunchToken: pre.launchToken,
				SessionID:   pre.sessionID,
				ToolUseID:   pre.toolUseID,
				Reason:      "tool_input_mismatch",
				AtMs:        now.UnixMilli(),
			})
		}
	}

	outcome := devinhook.ParsePostToolUseResponse(toolResp)
	if a.emit != nil {
		_, _ = a.emit(proto.EventPermissionPostToolUse, proto.PermissionPostToolUseEventData{
			ID:            matchedReqID,
			AgentKind:     proto.PermissionAgentDevin,
			LaunchToken:   pre.launchToken,
			SessionID:     pre.sessionID,
			PromptID:      pre.promptID,
			ToolUseID:     pre.toolUseID,
			ToolName:      pre.toolName,
			ToolInput:     toolInput,
			InputMismatch: inputMismatch,
			OutcomeKind:   outcome.Kind,
			ExitCode:      outcome.ExitCode,
			BackgroundID:  outcome.BackgroundID,
			AtMs:          now.UnixMilli(),
		})
	}
	return proto.DevinPostToolUseResult{OK: true, InputMismatch: inputMismatch}, nil
}

func (a *DevinAdapter) consumePrecheck(conn *daemon.Conn, token, wantEvent string) (*devinPrecheckEntry, string) {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return nil, "missing_precheck_token"
	}
	peerPID := 0
	if conn != nil {
		peerPID = conn.PeerPID()
	}
	now := a.nowFn()
	a.mu.Lock()
	defer a.mu.Unlock()
	ent, ok := a.prechecks[tok]
	if !ok {
		return nil, "unknown_precheck_token"
	}
	delete(a.prechecks, tok)
	if now.After(ent.expiresAt) {
		return nil, proto.PermissionReasonTimeout
	}
	if ent.eventType != wantEvent {
		return nil, "event_type_mismatch"
	}
	if peerPID > 0 && ent.peerPID > 0 && peerPID != ent.peerPID {
		return nil, "peer_pid_mismatch"
	}
	return ent, ""
}

func (a *DevinAdapter) recordDecided(reqID, launchToken, sessionID, toolUseID, toolName string, toolInput json.RawMessage, behavior string) {
	now := a.nowFn()
	key := devinCallKey(launchToken, sessionID, toolUseID)
	cp := append(json.RawMessage(nil), toolInput...)
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.decided) >= maxDevinDecidedCache {
		for k, v := range a.decided {
			if now.Sub(v.at) > devinDecidedRecordTTL {
				delete(a.decided, k)
			}
		}
		if len(a.decided) >= maxDevinDecidedCache {
			for k := range a.decided {
				delete(a.decided, k)
				break
			}
		}
	}
	a.decided[key] = &devinDecidedRecord{
		requestID:   reqID,
		launchToken: launchToken,
		sessionID:   sessionID,
		toolUseID:   toolUseID,
		toolName:    toolName,
		toolInput:   cp,
		behavior:    behavior,
		at:          now,
	}
}

func (a *DevinAdapter) prunePrechecksLocked(now time.Time) {
	for k, e := range a.prechecks {
		if now.After(e.expiresAt) {
			delete(a.prechecks, k)
		}
	}
}

func (a *DevinAdapter) pruneLocked(now time.Time) {
	a.prunePrechecksLocked(now)
	for k, v := range a.decided {
		if now.Sub(v.at) > devinDecidedRecordTTL {
			delete(a.decided, k)
		}
	}
	if len(a.bindings) > maxDevinBindings {
		for k, b := range a.bindings {
			if now.Sub(b.UpdatedAt) > devinBindingTTL {
				delete(a.bindings, k)
			}
		}
	}
}

func bindingMatchesProc(b *DevinLaunchBinding, id DevinProcIdentity, sessionID string) bool {
	if !id.Foreground || id.DevinPID <= 0 || id.DevinStart == "" {
		return false
	}
	if b.DevinPID > 0 && (id.DevinPID != b.DevinPID || id.DevinStart != b.DevinStart) {
		return false
	}
	if b.ACPPID > 0 && id.ACPPID > 0 && (id.ACPPID != b.ACPPID || id.ACPStart != b.ACPStart) {
		return false
	}
	if b.DevinSessionID != "" && sessionID != "" && b.DevinSessionID != sessionID {
		return false
	}
	if id.DevinSessionID != "" && sessionID != "" && id.DevinSessionID != sessionID {
		return false
	}
	if b.Mode == "herdr" && b.Pane != "" && id.HerdrPaneID != "" && id.HerdrPaneID != b.Pane {
		return false
	}
	if b.Mode == "tmux" && b.TmuxPane != "" && id.TmuxPane != "" && id.TmuxPane != b.TmuxPane {
		return false
	}
	return true
}

func (a *DevinAdapter) isBindingStillLive(launchToken, sessionID string) bool {
	a.mu.Lock()
	b, ok := a.bindings[launchToken]
	if !ok {
		a.mu.Unlock()
		return false
	}
	bc := *b
	a.mu.Unlock()

	if !bc.ProcBound || bc.DevinPID <= 0 {
		return false
	}
	// Delegate to procVerifier with DevinPID (or ACPPid when present) so both
	// production /proc checks and test overrides use the same contract.
	checkPID := bc.DevinPID
	if bc.ACPPID > 0 {
		checkPID = bc.ACPPID
	}
	id, ok := a.procVerifier(checkPID, &bc, sessionID)
	if !ok {
		return false
	}
	return bindingMatchesProc(&bc, id, sessionID)
}

// verifyDevinProcIdentity walks Linux /proc from peerPID using Locator's
// capability-checked capReader (proto.ReadProc + declared ReadEnv* caps) to
// verify the owning interactive `devin` process, its `devin acp` child
// relationship, pane environment variables, foreground state, and session lock.
func (a *DevinAdapter) verifyDevinProcIdentity(peerPID int, b *DevinLaunchBinding, sessionID string) (DevinProcIdentity, bool) {
	if a.locator == nil || peerPID <= 0 || b == nil {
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
	// locate its `devin acp` child process holding the session lock.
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

	acpPID := 0
	if acpPIDStr != "" {
		acpPID, _ = strconv.Atoi(acpPIDStr)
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
		if b.HerdrSocket != "" && herdrSock != "" && herdrSock != b.HerdrSocket {
			return DevinProcIdentity{}, false
		}
	} else if b.Mode == "tmux" {
		if b.TmuxPane != "" && tmuxPane != b.TmuxPane {
			return DevinProcIdentity{}, false
		}
	}

	// Check Devin session lock held by `devin acp` (preferred) or interactive `devin`.
	lockSID := ""
	if acpPIDStr != "" {
		if sid, _, _ := l.dvFds(filepath.Join(l.procRoot, acpPIDStr)); sid != "" {
			lockSID = sid
		}
	}
	if lockSID == "" {
		if sid, _, _ := l.dvFds(pidDir); sid != "" {
			lockSID = sid
		}
	}
	if lockSID != "" && sessionID != "" && lockSID != sessionID {
		return DevinProcIdentity{}, false
	}

	fg := devinStat.fg == "1"
	if !fg && acpPIDStr != "" && acpStat.fg == "1" {
		fg = true
	}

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
