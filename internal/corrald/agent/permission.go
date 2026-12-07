//go:build linux

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	// DefaultPermissionMaxPending caps concurrent pending PermissionRequest hooks
	// per corrald daemon; excess requests are released immediately with no output.
	DefaultPermissionMaxPending = 32

	// DefaultPermissionHoldTimeout is the maximum time corrald holds a pending
	// PermissionRequest hook before releasing it with no output (10 minutes).
	DefaultPermissionHoldTimeout = 10 * time.Minute

	// DefaultPermissionPollInterval controls how often corrald checks the
	// session transcript for terminal resolution of pending PermissionRequests.
	DefaultPermissionPollInterval = 400 * time.Millisecond

	// DefaultPermissionFallbackScanInterval bounds how often a negative
	// session_id fallback transcript scan may be retried for a single request.
	DefaultPermissionFallbackScanInterval = 5 * time.Second

	maxResolvedHistory   = 256
	maxPermMetadataBytes = 4096

	releasedSubagentTTL         = convo.DefaultReleasedSubagentTTL
	maxReleasedSubagentPerAgent = convo.DefaultReleasedSubagentMaxPerAgent
)

// PermissionRegistryOptions configures a PermissionRegistry (mainly for tests).
type PermissionRegistryOptions struct {
	Validator            *PathValidator
	Reader               *capReader
	Emit                 func(eventName string, data any) (proto.Event, error)
	Logger               *slog.Logger
	MaxPending           int
	HoldTimeout          time.Duration
	SubagentHoldTimeout  time.Duration
	PollInterval         time.Duration
	FallbackScanInterval time.Duration
	NowFn                func() time.Time
}

type permTranscriptCache struct {
	mu           sync.Mutex
	fallbackPath string    // non-empty once a fallback transcript path was found
	lastScanAt   time.Time // timestamp of the most recent fallback scan attempt
}

// ExternalDecideFunc delivers a gateway decision for a bridge-managed
// (non-hook) pending permission or form request (for example OpenCode 2.x).
type ExternalDecideFunc func(ctx context.Context, info proto.PermissionRequestInfo, params proto.PermissionDecideParams) *proto.RPCError

type pendingPermEntry struct {
	info             proto.PermissionRequestInfo
	conn             *daemon.Conn
	expiresAt        time.Time
	resCh            chan proto.PermissionRegisterResult
	tracker          convo.ClaudePermissionTracker
	txCache          *permTranscriptCache
	decideFn         ExternalDecideFunc // non-nil for bridge-managed requests
	deciding         bool
	decidingBehavior string
	addedSeq         uint64
}

type resolvedPermRecord struct {
	reason         string
	behavior       string
	at             time.Time
	transcriptPath string
	sessionID      string
	matchedID      string
}

type releasedSubagentRec struct {
	prompt      convo.ReleasedSubagentPrompt
	launchToken string
	sessionID   string
}

type permAdmittedKey struct{}

type permAdmission struct {
	params proto.PermissionRegisterParams
}

// PermissionRegistry holds pending Claude Code PermissionRequest hooks
// (main agent and subagent) on the host, broadcasts request/resolved events to
// gateways, accepts first-decision-wins answers, supports explicit release to
// the terminal, and releases hooks when answered in the terminal (main agent),
// when the hook connection closes, or when the hold deadline expires.
type PermissionRegistry struct {
	val                  *PathValidator
	rd                   *capReader
	emit                 func(eventName string, data any) (proto.Event, error)
	log                  *slog.Logger
	maxPending           int
	holdTimeout          time.Duration
	subagentHoldTimeout  time.Duration
	pollInterval         time.Duration
	fallbackScanInterval time.Duration
	nowFn                func() time.Time

	mu               sync.Mutex
	closed           bool
	admitted         int
	extSeq           uint64
	pending          map[string]*pendingPermEntry
	resolved         map[string]resolvedPermRecord
	resOrder         []string
	releasedSubagent map[string]releasedSubagentRec
	fallbackScans    atomic.Int64
}

// NewPermissionRegistry creates a PermissionRegistry with safe defaults.
func NewPermissionRegistry(opts PermissionRegistryOptions) *PermissionRegistry {
	maxPending := opts.MaxPending
	if maxPending <= 0 {
		maxPending = DefaultPermissionMaxPending
	}
	holdTimeout := opts.HoldTimeout
	if holdTimeout <= 0 {
		holdTimeout = DefaultPermissionHoldTimeout
	}
	subagentHoldTimeout := opts.SubagentHoldTimeout
	if subagentHoldTimeout <= 0 {
		subagentHoldTimeout = time.Duration(proto.DefaultPermissionSubagentHoldSec) * time.Second
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultPermissionPollInterval
	}
	fallbackScanInterval := opts.FallbackScanInterval
	if fallbackScanInterval <= 0 {
		fallbackScanInterval = DefaultPermissionFallbackScanInterval
	}
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	return &PermissionRegistry{
		val:                  opts.Validator,
		rd:                   opts.Reader,
		emit:                 opts.Emit,
		log:                  opts.Logger,
		maxPending:           maxPending,
		holdTimeout:          holdTimeout,
		subagentHoldTimeout:  subagentHoldTimeout,
		pollInterval:         pollInterval,
		fallbackScanInterval: fallbackScanInterval,
		nowFn:                nowFn,
		pending:              make(map[string]*pendingPermEntry),
		resolved:             make(map[string]resolvedPermRecord),
		releasedSubagent:     make(map[string]releasedSubagentRec),
	}
}

func validatePermissionRegisterParams(params proto.PermissionRegisterParams) (proto.PermissionRegisterParams, string) {
	toolName := strings.TrimSpace(params.ToolName)
	if !proto.ValidPermissionToolName(toolName) {
		return proto.PermissionRegisterParams{}, "invalid_tool_name"
	}
	if toolName == "ExitPlanMode" || toolName == "EnterPlanMode" {
		return proto.PermissionRegisterParams{}, "unsupported_tool"
	}
	launchToken := strings.TrimSpace(params.LaunchToken)
	if launchToken != "" && !proto.ValidPermissionLaunchToken(launchToken) {
		return proto.PermissionRegisterParams{}, "invalid_launch_token"
	}
	sessionID := strings.TrimSpace(params.SessionID)
	transcriptPath := strings.TrimSpace(params.TranscriptPath)
	if sessionID == "" && transcriptPath == "" {
		return proto.PermissionRegisterParams{}, "missing_session"
	}
	cwd := strings.TrimSpace(params.CWD)
	promptID := strings.TrimSpace(params.PromptID)
	permMode := strings.TrimSpace(params.PermissionMode)
	toolUseID := strings.TrimSpace(params.ToolUseID)
	if len(sessionID) > maxPermMetadataBytes ||
		len(transcriptPath) > maxPermMetadataBytes ||
		len(cwd) > maxPermMetadataBytes ||
		len(promptID) > maxPermMetadataBytes ||
		len(permMode) > maxPermMetadataBytes ||
		len(toolUseID) > maxPermMetadataBytes {
		return proto.PermissionRegisterParams{}, "input_too_large"
	}
	toolInput := bytes.TrimSpace(params.ToolInput)
	if len(toolInput) > proto.MaxPermissionToolInputBytes {
		return proto.PermissionRegisterParams{}, "input_too_large"
	}
	if len(toolInput) > 0 && !json.Valid(toolInput) {
		return proto.PermissionRegisterParams{}, "invalid_tool_input"
	}
	agentID := strings.TrimSpace(params.AgentID)
	agentType := strings.TrimSpace(params.AgentType)
	holdSeconds := params.HoldSeconds
	if agentID == "" {
		// Main-session --agent runs carry agent_type without agent_id; treat as main agent.
		agentType = ""
		holdSeconds = 0
	} else {
		if len(agentID) > proto.MaxPermissionAgentIDBytes || len(agentType) > proto.MaxPermissionAgentTypeBytes {
			return proto.PermissionRegisterParams{}, "input_too_large"
		}
		if hasPermControlChar(agentID) || hasPermControlChar(agentType) {
			return proto.PermissionRegisterParams{}, "invalid_agent_metadata"
		}
		if holdSeconds < 0 {
			return proto.PermissionRegisterParams{}, "invalid_hold_seconds"
		}
		if holdSeconds > proto.MaxPermissionSubagentHoldSec {
			holdSeconds = proto.MaxPermissionSubagentHoldSec
		}
	}
	return proto.PermissionRegisterParams{
		LaunchToken:           launchToken,
		SessionID:             sessionID,
		TranscriptPath:        transcriptPath,
		CWD:                   cwd,
		PromptID:              promptID,
		PermissionMode:        permMode,
		ToolUseID:             toolUseID,
		ToolName:              toolName,
		ToolInput:             toolInput,
		PermissionSuggestions: params.PermissionSuggestions,
		AgentID:               agentID,
		AgentType:             agentType,
		HoldSeconds:           holdSeconds,
	}, ""
}

func hasPermControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// Admit runs synchronously on the daemon connection reader loop BEFORE starting
// a handler goroutine or reading the session transcript. It validates size
// limits, tool_name hygiene, and the 32-pending cap, returning an immediate
// empty-exit release when over cap or invalid.
func (r *PermissionRegistry) Admit(ctx context.Context, conn *daemon.Conn, raw json.RawMessage) (context.Context, any, *proto.RPCError, bool) {
	if conn != nil {
		conn.MarkHook()
	}
	if len(raw) == 0 {
		return nil, nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing params"}, true
	}
	if len(raw) > proto.MaxPermissionRegisterParamsBytes {
		return nil, proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: "input_too_large"}, nil, true
	}
	var p proto.PermissionRegisterParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}, true
	}
	clean, rejectReason := validatePermissionRegisterParams(p)
	if rejectReason != "" {
		return nil, proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: rejectReason}, nil, true
	}
	if reason := r.reserveSlot(clean.ToolName); reason != "" {
		return nil, proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: reason}, nil, true
	}
	return context.WithValue(ctx, permAdmittedKey{}, &permAdmission{params: clean}), nil, nil, false
}

func (r *PermissionRegistry) reserveSlot(validatedToolName string) string {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return proto.PermissionReasonShutdown
	}
	if len(r.pending)+r.admitted >= r.maxPending {
		r.mu.Unlock()
		if r.log != nil {
			r.log.Warn("permission request rejected: pending cap reached", "tool", validatedToolName, "cap", r.maxPending)
		}
		return proto.ErrCapacityFull
	}
	r.admitted++
	r.mu.Unlock()
	return ""
}

// Register records a new pending PermissionRequest from a local hook process
// and blocks until a gateway decides it, the matching tool call resolves in the
// terminal, the hook connection closes, the hold deadline passes, or the daemon
// shuts down.
func (r *PermissionRegistry) Register(ctx context.Context, conn *daemon.Conn, params proto.PermissionRegisterParams) (proto.PermissionRegisterResult, *proto.RPCError) {
	if conn != nil {
		conn.MarkHook()
	}

	var clean proto.PermissionRegisterParams
	if adm, ok := ctx.Value(permAdmittedKey{}).(*permAdmission); ok && adm != nil {
		clean = adm.params
	} else {
		var rejectReason string
		clean, rejectReason = validatePermissionRegisterParams(params)
		if rejectReason != "" {
			return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: rejectReason}, nil
		}
		if reason := r.reserveSlot(clean.ToolName); reason != "" {
			return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: reason}, nil
		}
	}

	transferred := false
	defer func() {
		if !transferred {
			r.mu.Lock()
			if r.admitted > 0 {
				r.admitted--
			}
			r.mu.Unlock()
		}
	}()

	isSubagent := clean.AgentID != ""
	holdDur := r.holdTimeout
	if isSubagent {
		if clean.HoldSeconds > 0 {
			holdDur = time.Duration(clean.HoldSeconds) * time.Second
		} else {
			holdDur = r.subagentHoldTimeout
		}
	}

	// Capture the transcript baseline for main-agent requests so earlier
	// answered calls with the same tool_name/tool_input in the same turn never
	// falsely resolve this hook. Subagent requests cannot be answered in the
	// terminal while held and do not read sidechain transcripts.
	var (
		tracker convo.ClaudePermissionTracker
		txCache *permTranscriptCache
		tail    []byte
		tailOK  bool
	)
	if !isSubagent {
		tracker = convo.ClaudePermissionTracker{
			ToolName:  clean.ToolName,
			ToolInput: clean.ToolInput,
			ToolUseID: clean.ToolUseID,
		}
		txCache = &permTranscriptCache{}
		tail, tailOK = r.readTranscriptTailCached(clean.TranscriptPath, clean.SessionID, txCache)
	}

	now := r.nowFn()
	expiresAt := now.Add(holdDur)
	id := daemon.RandomHex(16)
	info := proto.PermissionRequestInfo{
		ID:             id,
		LaunchToken:    clean.LaunchToken,
		SessionID:      clean.SessionID,
		TranscriptPath: clean.TranscriptPath,
		CWD:            clean.CWD,
		PromptID:       clean.PromptID,
		PermissionMode: clean.PermissionMode,
		ToolName:       clean.ToolName,
		ToolInput:      clean.ToolInput,
		AgentID:        clean.AgentID,
		AgentType:      clean.AgentType,
		CreatedAtMs:    now.UnixMilli(),
		ExpiresAtMs:    expiresAt.UnixMilli(),
	}

	if !isSubagent {
		r.mu.Lock()
		claimed := r.claimedToolUseIDsLocked("", clean.TranscriptPath, clean.SessionID)
		r.mu.Unlock()
		if tailOK {
			tracker.InitExcluding(tail, claimed)
		} else {
			tracker.InitExcluding(nil, claimed)
		}
	}

	entry := &pendingPermEntry{
		info:      info,
		conn:      conn,
		expiresAt: expiresAt,
		resCh:     make(chan proto.PermissionRegisterResult, 1),
		tracker:   tracker,
		txCache:   txCache,
	}

	r.mu.Lock()
	if r.admitted > 0 {
		r.admitted--
	}
	transferred = true
	if r.closed {
		r.mu.Unlock()
		return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: proto.PermissionReasonShutdown}, nil
	}
	if connIsDead(conn) {
		r.mu.Unlock()
		return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: proto.PermissionReasonClosed}, nil
	}
	if !isSubagent && entry.tracker.MatchedID != "" && entry.tracker.ToolUseID == "" {
		if latestClaimed := r.claimedToolUseIDsLocked("", clean.TranscriptPath, clean.SessionID); latestClaimed[entry.tracker.MatchedID] {
			// Another concurrent hook claimed this tool_use_id while we parsed;
			// re-init with the updated exclusion set so they do not share an ID.
			entry.tracker.MatchedID = ""
			if tailOK {
				entry.tracker.InitExcluding(tail, latestClaimed)
			}
		}
	}
	r.pending[id] = entry
	r.mu.Unlock()

	if r.log != nil {
		// Never log tool_input or launch_token; log only request id, tool name, and subagent metadata.
		r.log.Info("permission request registered", "id", id, "tool", clean.ToolName, "subagent", isSubagent, "agent_type", clean.AgentType)
	}
	if r.emit != nil {
		_, _ = r.emit(proto.EventPermissionRequest, info)
	}

	var connDone <-chan struct{}
	var connReadClosed <-chan struct{}
	if conn != nil {
		connDone = conn.Done()
		connReadClosed = conn.ReadClosed()
	}
	timer := time.NewTimer(holdDur)
	defer timer.Stop()

	var pollC <-chan time.Time
	var ticker *time.Ticker
	if !isSubagent && (info.TranscriptPath != "" || isSafeSessionLogID(info.SessionID)) {
		ticker = time.NewTicker(r.pollInterval)
		defer ticker.Stop()
		pollC = ticker.C
	}

	for {
		select {
		case res := <-entry.resCh:
			return res, nil
		case <-connDone:
			return r.releaseAndRecv(id, entry, proto.PermissionReasonClosed), nil
		case <-connReadClosed:
			return r.releaseAndRecv(id, entry, proto.PermissionReasonClosed), nil
		case <-ctx.Done():
			return r.releaseAndRecv(id, entry, proto.PermissionReasonShutdown), nil
		case <-timer.C:
			return r.releaseAndRecv(id, entry, proto.PermissionReasonTimeout), nil
		case <-pollC:
			if tail, ok := r.readTranscriptTailCached(info.TranscriptPath, info.SessionID, entry.txCache); ok {
				if r.checkTrackerResolved(id, entry, tail) {
					return r.releaseAndRecv(id, entry, proto.PermissionReasonTerminal), nil
				}
			}
		}
	}
}

func connIsDead(c *daemon.Conn) bool {
	if c == nil {
		return false
	}
	select {
	case <-c.Done():
		return true
	case <-c.ReadClosed():
		return true
	default:
		return false
	}
}

func (r *PermissionRegistry) claimedToolUseIDsLocked(excludeReqID, transcriptPath, sessionID string) map[string]bool {
	var claimed map[string]bool
	add := func(tp, sid, matchedID string) {
		if matchedID == "" {
			return
		}
		sameSession := (transcriptPath != "" && tp == transcriptPath) ||
			(sessionID != "" && sid == sessionID)
		if !sameSession {
			return
		}
		if claimed == nil {
			claimed = make(map[string]bool)
		}
		claimed[matchedID] = true
	}
	for reqID, ent := range r.pending {
		if reqID == excludeReqID {
			continue
		}
		add(ent.info.TranscriptPath, ent.info.SessionID, ent.tracker.MatchedID)
	}
	for _, rec := range r.resolved {
		add(rec.transcriptPath, rec.sessionID, rec.matchedID)
	}
	return claimed
}

func (r *PermissionRegistry) checkTrackerResolved(id string, entry *pendingPermEntry, tail []byte) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.pending[id]; !ok || cur != entry {
		return false
	}
	claimed := r.claimedToolUseIDsLocked(id, entry.info.TranscriptPath, entry.info.SessionID)
	return entry.tracker.CheckResolvedExcluding(tail, claimed)
}

func (r *PermissionRegistry) releaseAndRecv(id string, entry *pendingPermEntry, reason string) proto.PermissionRegisterResult {
	r.release(id, reason)
	// entry.resCh is guaranteed to receive exactly one winning outcome
	// (either our release or whichever concurrent Decide/Close won r.mu first).
	return <-entry.resCh
}

// List returns all currently pending permission requests ordered oldest-first.
func (r *PermissionRegistry) List() []proto.PermissionRequestInfo {
	r.mu.Lock()
	out := make([]proto.PermissionRequestInfo, 0, len(r.pending))
	for _, e := range r.pending {
		out = append(out, e.info)
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAtMs != out[j].CreatedAtMs {
			return out[i].CreatedAtMs < out[j].CreatedAtMs
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func formatPermCursor(info proto.PermissionRequestInfo) string {
	return strconv.FormatInt(info.CreatedAtMs, 10) + ":" + info.ID
}

func parsePermCursor(cursor string) (int64, string, bool) {
	cursor = strings.TrimSpace(cursor)
	if cursor == "" {
		return 0, "", false
	}
	msStr, id, ok := strings.Cut(cursor, ":")
	if !ok || id == "" {
		return 0, "", false
	}
	ms, err := strconv.ParseInt(msStr, 10, 64)
	if err != nil {
		return 0, "", false
	}
	return ms, id, true
}

// ListPage returns a page of pending permission requests ordered oldest-first
// whose serialized JSON fits comfortably within maxBytes (capped at
// proto.MaxPermissionListFrameBytes < proto.MaxFrameSize).
func (r *PermissionRegistry) ListPage(cursor string, maxBytes int) proto.PermissionListResult {
	budget := maxBytes
	if budget <= 0 || budget > proto.MaxPermissionListFrameBytes {
		budget = proto.MaxPermissionListFrameBytes
	}
	all := r.List()
	curMs, curID, hasCursor := parsePermCursor(cursor)
	start := 0
	if hasCursor {
		for start < len(all) {
			item := all[start]
			if item.CreatedAtMs > curMs || (item.CreatedAtMs == curMs && item.ID > curID) {
				break
			}
			start++
		}
	}
	if start >= len(all) {
		return proto.PermissionListResult{Requests: []proto.PermissionRequestInfo{}}
	}

	// Reserve headroom for the outer PermissionListResult and Response envelope.
	const envelopeOverhead = 256
	used := envelopeOverhead
	page := make([]proto.PermissionRequestInfo, 0, len(all)-start)
	nextCursor := ""
	for i := start; i < len(all); i++ {
		item := all[i]
		b, err := json.Marshal(item)
		if err != nil {
			continue
		}
		need := len(b) + 1 // comma separator
		if len(page) > 0 && used+need > budget {
			nextCursor = formatPermCursor(page[len(page)-1])
			break
		}
		page = append(page, item)
		used += need
	}
	return proto.PermissionListResult{
		Requests:   page,
		NextCursor: nextCursor,
	}
}

func alreadyResolvedRPCError(reason string) *proto.RPCError {
	if reason == proto.PermissionReasonTerminal {
		return &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: "already answered in the terminal"}
	}
	return &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: reason}
}

// Decide resolves a pending permission request with the given decision. First
// decision wins; subsequent decisions for the same id return already_resolved.
// Before accepting a Corral decision, Decide synchronously re-checks the
// session transcript so a request already answered in the terminal returns an
// explicit "already answered in the terminal" error.
func (r *PermissionRegistry) Decide(params proto.PermissionDecideParams) (*proto.PermissionDecideResult, *proto.RPCError) {
	return r.DecideCtx(context.Background(), params)
}

// DecideCtx resolves a pending permission request with context propagation for
// bridge-managed requests (such as OpenCode 2.x HTTP replies).
func (r *PermissionRegistry) DecideCtx(ctx context.Context, params proto.PermissionDecideParams) (*proto.PermissionDecideResult, *proto.RPCError) {
	id := strings.TrimSpace(params.ID)
	if id == "" {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing request id"}
	}
	assertDeclaredAction(proto.ActionAnswerCard)

	r.mu.Lock()
	entry, ok := r.pending[id]
	if !ok {
		rec, wasResolved := r.resolved[id]
		r.mu.Unlock()
		if wasResolved {
			return nil, alreadyResolvedRPCError(rec.reason)
		}
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "permission request not found"}
	}

	if entry.decideFn != nil {
		if entry.deciding {
			r.mu.Unlock()
			return nil, alreadyResolvedRPCError(proto.PermissionReasonCorral)
		}
		behavior := strings.TrimSpace(params.Behavior)
		entry.deciding = true
		entry.decidingBehavior = behavior
		info := entry.info
		fn := entry.decideFn
		r.mu.Unlock()

		rpcErr := fn(ctx, info, params)

		r.mu.Lock()
		cur, stillPending := r.pending[id]
		if rpcErr != nil {
			if stillPending && cur == entry {
				entry.deciding = false
				entry.decidingBehavior = ""
				if rpcErr.Code == proto.ErrAlreadyResolved {
					r.finishLocked(id, entry, proto.PermissionRegisterResult{}, proto.PermissionReasonTerminal, "")
					r.mu.Unlock()
					r.logAndEmitResolved(info, proto.PermissionReasonTerminal, "")
					return nil, rpcErr
				}
			}
			r.mu.Unlock()
			return nil, rpcErr
		}
		if stillPending && cur == entry {
			r.finishLocked(id, entry, proto.PermissionRegisterResult{}, proto.PermissionReasonCorral, behavior)
			r.mu.Unlock()
			r.logAndEmitDecided(info, behavior)
		} else {
			r.mu.Unlock()
		}
		return &proto.PermissionDecideResult{
			OK:         true,
			ID:         id,
			ResolvedBy: proto.PermissionReasonCorral,
		}, nil
	}

	out, err := proto.BuildPermissionHookOutput(entry.info.ToolName, params.Behavior, params.Message, params.UpdatedInput)
	if err != nil {
		r.mu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}

	if entry.decideFn != nil {
		r.mu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "release is only supported for hook-held requests"}
	}
	if connIsDead(entry.conn) {
		info := r.finishLocked(id, entry, proto.PermissionRegisterResult{
			Action: proto.PermissionActionRelease,
			Reason: proto.PermissionReasonClosed,
		}, proto.PermissionReasonClosed, "")
		r.mu.Unlock()
		r.logAndEmitResolved(info, proto.PermissionReasonClosed, "")
		return nil, alreadyResolvedRPCError(proto.PermissionReasonClosed)
	}
	if !r.nowFn().Before(entry.expiresAt) {
		info := r.finishLocked(id, entry, proto.PermissionRegisterResult{
			Action: proto.PermissionActionRelease,
			Reason: proto.PermissionReasonTimeout,
		}, proto.PermissionReasonTimeout, "")
		r.mu.Unlock()
		r.logAndEmitResolved(info, proto.PermissionReasonTimeout, "")
		return nil, alreadyResolvedRPCError(proto.PermissionReasonTimeout)
	}

	transcriptPath := entry.info.TranscriptPath
	sessionID := entry.info.SessionID
	txCache := entry.txCache
	if entry.info.AgentID == "" && (transcriptPath != "" || sessionID != "") {
		r.mu.Unlock()
		tail, tailOK := r.readTranscriptTailCached(transcriptPath, sessionID, txCache)
		r.mu.Lock()

		cur, stillPending := r.pending[id]
		if !stillPending || cur != entry {
			rec, wasResolved := r.resolved[id]
			r.mu.Unlock()
			if wasResolved {
				return nil, alreadyResolvedRPCError(rec.reason)
			}
			return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "permission request not found"}
		}
		if entry.decideFn != nil {
		r.mu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "release is only supported for hook-held requests"}
	}
	if connIsDead(entry.conn) {
			info := r.finishLocked(id, entry, proto.PermissionRegisterResult{
				Action: proto.PermissionActionRelease,
				Reason: proto.PermissionReasonClosed,
			}, proto.PermissionReasonClosed, "")
			r.mu.Unlock()
			r.logAndEmitResolved(info, proto.PermissionReasonClosed, "")
			return nil, alreadyResolvedRPCError(proto.PermissionReasonClosed)
		}
		if !r.nowFn().Before(entry.expiresAt) {
			info := r.finishLocked(id, entry, proto.PermissionRegisterResult{
				Action: proto.PermissionActionRelease,
				Reason: proto.PermissionReasonTimeout,
			}, proto.PermissionReasonTimeout, "")
			r.mu.Unlock()
			r.logAndEmitResolved(info, proto.PermissionReasonTimeout, "")
			return nil, alreadyResolvedRPCError(proto.PermissionReasonTimeout)
		}
		if tailOK && entry.tracker.CheckResolvedExcluding(tail, r.claimedToolUseIDsLocked(id, transcriptPath, sessionID)) {
			info := r.finishLocked(id, entry, proto.PermissionRegisterResult{
				Action: proto.PermissionActionRelease,
				Reason: proto.PermissionReasonTerminal,
			}, proto.PermissionReasonTerminal, "")
			r.mu.Unlock()
			r.logAndEmitResolved(info, proto.PermissionReasonTerminal, "")
			return nil, alreadyResolvedRPCError(proto.PermissionReasonTerminal)
		}
	}

	behavior := strings.TrimSpace(params.Behavior)
	info := r.finishLocked(id, entry, proto.PermissionRegisterResult{
		Action: proto.PermissionActionDecision,
		Output: out,
		Reason: proto.PermissionReasonCorral,
	}, proto.PermissionReasonCorral, behavior)
	r.mu.Unlock()

	r.logAndEmitDecided(info, behavior)
	return &proto.PermissionDecideResult{
		OK:         true,
		ID:         id,
		ResolvedBy: proto.PermissionReasonCorral,
	}, nil
}

func (r *PermissionRegistry) logAndEmitDecided(info proto.PermissionRequestInfo, behavior string) {
	if r.log != nil {
		r.log.Info("permission request decided", "id", info.ID, "agent_kind", info.AgentKind, "kind", info.Kind, "tool", info.ToolName, "behavior", behavior, "subagent", info.AgentID != "", "agent_type", info.AgentType)
	}
	if r.emit != nil {
		_, _ = r.emit(proto.EventPermissionResolved, proto.PermissionResolvedEventData{
			ID:             info.ID,
			AgentKind:      info.AgentKind,
			Kind:           info.Kind,
			LaunchToken:    info.LaunchToken,
			SessionID:      info.SessionID,
			TranscriptPath: info.TranscriptPath,
			ToolName:       info.ToolName,
			AgentID:        info.AgentID,
			AgentType:      info.AgentType,
			Reason:         proto.PermissionReasonCorral,
			Behavior:       behavior,
		})
	}
}

// Release releases a pending PermissionRequest hook immediately with no output
// so Claude Code falls back to its terminal dialog.
func (r *PermissionRegistry) Release(params proto.PermissionReleaseParams) (*proto.PermissionReleaseResult, *proto.RPCError) {
	id := strings.TrimSpace(params.ID)
	if id == "" {
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: "missing request id"}
	}
	assertDeclaredAction(proto.ActionAnswerCard)

	r.mu.Lock()
	entry, ok := r.pending[id]
	if !ok {
		rec, wasResolved := r.resolved[id]
		r.mu.Unlock()
		if wasResolved {
			return nil, alreadyResolvedRPCError(rec.reason)
		}
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "permission request not found"}
	}
	if entry.decideFn != nil {
		r.mu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "release is only supported for hook-held requests"}
	}
	if connIsDead(entry.conn) {
		info := r.finishLocked(id, entry, proto.PermissionRegisterResult{
			Action: proto.PermissionActionRelease,
			Reason: proto.PermissionReasonClosed,
		}, proto.PermissionReasonClosed, "")
		r.mu.Unlock()
		r.logAndEmitResolved(info, proto.PermissionReasonClosed, "")
		return nil, alreadyResolvedRPCError(proto.PermissionReasonClosed)
	}
	if !r.nowFn().Before(entry.expiresAt) {
		info := r.finishLocked(id, entry, proto.PermissionRegisterResult{
			Action: proto.PermissionActionRelease,
			Reason: proto.PermissionReasonTimeout,
		}, proto.PermissionReasonTimeout, "")
		r.mu.Unlock()
		r.logAndEmitResolved(info, proto.PermissionReasonTimeout, "")
		return nil, alreadyResolvedRPCError(proto.PermissionReasonTimeout)
	}

	info := r.finishLocked(id, entry, proto.PermissionRegisterResult{
		Action: proto.PermissionActionRelease,
		Reason: proto.PermissionReasonToTerminal,
	}, proto.PermissionReasonToTerminal, "")
	r.mu.Unlock()

	r.logAndEmitResolved(info, proto.PermissionReasonToTerminal, "")
	return &proto.PermissionReleaseResult{
		OK:         true,
		ID:         id,
		ResolvedBy: proto.PermissionReasonToTerminal,
	}, nil
}

// Close releases all currently pending requests so blocked hook RPCs exit
// cleanly during daemon shutdown.
func (r *PermissionRegistry) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	infos := make([]proto.PermissionRequestInfo, 0, len(r.pending))
	for id, e := range r.pending {
		info := r.finishLocked(id, e, proto.PermissionRegisterResult{
			Action: proto.PermissionActionRelease,
			Reason: proto.PermissionReasonShutdown,
		}, proto.PermissionReasonShutdown, "")
		infos = append(infos, info)
	}
	r.mu.Unlock()

	for _, info := range infos {
		r.logAndEmitResolved(info, proto.PermissionReasonShutdown, "")
	}
}

func (r *PermissionRegistry) finishLocked(id string, entry *pendingPermEntry, res proto.PermissionRegisterResult, reason, behavior string) proto.PermissionRequestInfo {
	delete(r.pending, id)
	r.recordResolvedLocked(id, entry.info.TranscriptPath, entry.info.SessionID, entry.tracker.MatchedID, reason, behavior)
	r.recordReleasedSubagentLocked(entry.info, reason)
	if entry.resCh != nil {
		entry.resCh <- res
	}
	return entry.info
}

func releasedSubagentAgentScope(launchToken, sessionID string) string {
	if launchToken != "" {
		return "tok:" + launchToken
	}
	return "sid:" + sessionID
}

func (r *PermissionRegistry) pruneReleasedSubagentLocked(now time.Time) {
	if len(r.releasedSubagent) == 0 {
		return
	}
	for id, rec := range r.releasedSubagent {
		if now.Sub(rec.prompt.ReleasedAt) > releasedSubagentTTL {
			delete(r.releasedSubagent, id)
		}
	}
	perScope := make(map[string][]string)
	for id, rec := range r.releasedSubagent {
		k := releasedSubagentAgentScope(rec.launchToken, rec.sessionID)
		perScope[k] = append(perScope[k], id)
	}
	for _, ids := range perScope {
		if len(ids) <= maxReleasedSubagentPerAgent {
			continue
		}
		sort.Slice(ids, func(i, j int) bool {
			ai := r.releasedSubagent[ids[i]].prompt.ReleasedAt
			aj := r.releasedSubagent[ids[j]].prompt.ReleasedAt
			if !ai.Equal(aj) {
				return ai.Before(aj)
			}
			return ids[i] < ids[j]
		})
		for i := 0; i < len(ids)-maxReleasedSubagentPerAgent; i++ {
			delete(r.releasedSubagent, ids[i])
		}
	}
}

func (r *PermissionRegistry) recordReleasedSubagentLocked(info proto.PermissionRequestInfo, reason string) {
	now := r.nowFn()
	if reason == proto.PermissionReasonToTerminal || reason == proto.PermissionReasonTimeout {
		if info.AgentID != "" {
			if r.releasedSubagent == nil {
				r.releasedSubagent = make(map[string]releasedSubagentRec)
			}
			if prompt, ok := convo.ExtractReleasedSubagentPrompt(info.ID, info.ToolName, info.ToolInput, info.CWD, info.AgentID, info.AgentType, now); ok {
				r.releasedSubagent[info.ID] = releasedSubagentRec{
					prompt:      prompt,
					launchToken: info.LaunchToken,
					sessionID:   info.SessionID,
				}
			}
		}
	} else {
		delete(r.releasedSubagent, info.ID)
	}
	r.pruneReleasedSubagentLocked(now)
}

// VerifyReleasedSubagent checks whether reqID is an active, unexpired,
// unconsumed released subagent request for sessionID, and when sem is non-nil,
// verifies that sem matches reqID uniquely (exactly one active released record
// in the same agent scope matches sem).
func (r *PermissionRegistry) VerifyReleasedSubagent(reqID, sessionID string, sem *convo.PromptSemantic) convo.InstanceStatus {
	if r == nil {
		return convo.InstanceNotFound
	}
	reqID = strings.TrimSpace(reqID)
	sessionID = strings.TrimSpace(sessionID)
	if reqID == "" {
		return convo.InstanceNotFound
	}
	now := r.nowFn()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneReleasedSubagentLocked(now)
	target, ok := r.releasedSubagent[reqID]
	if !ok || now.Sub(target.prompt.ReleasedAt) > releasedSubagentTTL {
		return convo.InstanceNotFound
	}
	if sessionID != "" && target.sessionID != "" && target.sessionID != sessionID {
		return convo.InstanceNotFound
	}
	if sem == nil {
		return convo.InstanceOK
	}
	if !target.prompt.MatchesPromptSemantic(sem) {
		return convo.InstanceNotFound
	}
	scope := releasedSubagentAgentScope(target.launchToken, target.sessionID)
	var cands []convo.ReleasedSubagentPrompt
	for _, rec := range r.releasedSubagent {
		if now.Sub(rec.prompt.ReleasedAt) > releasedSubagentTTL {
			continue
		}
		if releasedSubagentAgentScope(rec.launchToken, rec.sessionID) != scope {
			continue
		}
		if sessionID != "" && rec.sessionID != "" && rec.sessionID != sessionID {
			continue
		}
		cands = append(cands, rec.prompt)
	}
	match := convo.MatchReleasedSubagentPrompts(cands, sem)
	if match.Status != convo.InstanceOK {
		return match.Status
	}
	if match.ID != convo.FormatReleasedSubagentInstanceID(reqID) {
		return convo.InstanceSuperseded
	}
	return convo.InstanceOK
}

// ConsumeReleasedSubagent drops reqID after keys have been sent so a released
// subagent prompt can only be answered once.
func (r *PermissionRegistry) ConsumeReleasedSubagent(reqID string) bool {
	if r == nil || strings.TrimSpace(reqID) == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.releasedSubagent[reqID]; !ok {
		return false
	}
	delete(r.releasedSubagent, reqID)
	return true
}

func (r *PermissionRegistry) logAndEmitResolved(info proto.PermissionRequestInfo, reason, behavior string) {
	if r.log != nil {
		r.log.Info("permission request released", "id", info.ID, "agent_kind", info.AgentKind, "kind", info.Kind, "tool", info.ToolName, "reason", reason, "subagent", info.AgentID != "", "agent_type", info.AgentType)
	}
	if r.emit != nil {
		_, _ = r.emit(proto.EventPermissionResolved, proto.PermissionResolvedEventData{
			ID:             info.ID,
			AgentKind:      info.AgentKind,
			Kind:           info.Kind,
			LaunchToken:    info.LaunchToken,
			SessionID:      info.SessionID,
			TranscriptPath: info.TranscriptPath,
			ToolName:       info.ToolName,
			AgentID:        info.AgentID,
			AgentType:      info.AgentType,
			Reason:         reason,
			Behavior:       behavior,
		})
	}
}

// ExternalSeq returns the current monotonic sequence counter for bridge-managed
// upserts so a reconnect re-list never drops an item added while the list was
// in flight.
func (r *PermissionRegistry) ExternalSeq() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.extSeq
}

// UpsertExternal registers or updates a bridge-managed (non-hook) pending
// request in the registry and emits EventPermissionRequest when newly added.
func (r *PermissionRegistry) UpsertExternal(info proto.PermissionRequestInfo, decideFn ExternalDecideFunc) bool {
	if r == nil || decideFn == nil {
		return false
	}
	info.ID = strings.TrimSpace(info.ID)
	info.AgentKind = strings.TrimSpace(info.AgentKind)
	info.SessionID = strings.TrimSpace(info.SessionID)
	info.ToolName = strings.TrimSpace(info.ToolName)
	if info.ID == "" || info.AgentKind == "" || info.SessionID == "" || !proto.ValidPermissionToolName(info.ToolName) {
		return false
	}
	if len(info.ToolInput) > proto.MaxPermissionToolInputBytes {
		return false
	}
	if len(info.ToolInput) > 0 && !json.Valid(info.ToolInput) {
		return false
	}
	if info.CreatedAtMs <= 0 {
		info.CreatedAtMs = r.nowFn().UnixMilli()
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return false
	}
	if existing, ok := r.pending[info.ID]; ok {
		if existing.decideFn != nil {
			existing.info = info
			existing.decideFn = decideFn
		}
		r.mu.Unlock()
		return false
	}
	if len(r.pending)+r.admitted >= r.maxPending {
		r.mu.Unlock()
		if r.log != nil {
			r.log.Warn("external permission request dropped: pending cap reached", "id", info.ID, "agent_kind", info.AgentKind, "cap", r.maxPending)
		}
		return false
	}
	// Clear any prior disconnected resolution so a reconnect re-list restores it.
	if rec, wasResolved := r.resolved[info.ID]; wasResolved && rec.reason == proto.PermissionReasonDisconnected {
		delete(r.resolved, info.ID)
	}
	r.extSeq++
	r.pending[info.ID] = &pendingPermEntry{
		info:     info,
		decideFn: decideFn,
		addedSeq: r.extSeq,
	}
	r.mu.Unlock()

	if r.log != nil {
		r.log.Info("external permission request registered", "id", info.ID, "agent_kind", info.AgentKind, "kind", info.Kind, "tool", info.ToolName)
	}
	if r.emit != nil {
		_, _ = r.emit(proto.EventPermissionRequest, info)
	}
	return true
}

// ResolveExternal removes a bridge-managed pending request and emits
// EventPermissionResolved. If a Corral decision is currently in flight for id,
// an arriving external settlement is attributed to PermissionReasonCorral.
func (r *PermissionRegistry) ResolveExternal(id, reason, behavior string) bool {
	if r == nil {
		return false
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	r.mu.Lock()
	entry, ok := r.pending[id]
	if !ok || entry.decideFn == nil {
		r.mu.Unlock()
		return false
	}
	if entry.deciding && (reason == proto.PermissionReasonTerminal || reason == proto.PermissionReasonClosed) {
		reason = proto.PermissionReasonCorral
		if behavior == "" {
			behavior = entry.decidingBehavior
		}
	}
	info := r.finishLocked(id, entry, proto.PermissionRegisterResult{}, reason, behavior)
	r.mu.Unlock()

	if reason == proto.PermissionReasonCorral {
		r.logAndEmitDecided(info, behavior)
	} else {
		r.logAndEmitResolved(info, reason, behavior)
	}
	return true
}

// ResolveExternalBySession resolves every pending bridge-managed request of
// agentKind belonging to sessionID.
func (r *PermissionRegistry) ResolveExternalBySession(agentKind, sessionID, reason string) int {
	if r == nil || agentKind == "" || sessionID == "" {
		return 0
	}
	r.mu.Lock()
	var infos []proto.PermissionRequestInfo
	for id, entry := range r.pending {
		if entry.decideFn == nil || entry.info.AgentKind != agentKind || entry.info.SessionID != sessionID {
			continue
		}
		infos = append(infos, r.finishLocked(id, entry, proto.PermissionRegisterResult{}, reason, ""))
	}
	r.mu.Unlock()
	for _, info := range infos {
		r.logAndEmitResolved(info, reason, "")
	}
	return len(infos)
}

// ResolveAllExternal resolves every pending bridge-managed request of agentKind.
func (r *PermissionRegistry) ResolveAllExternal(agentKind, reason string) int {
	if r == nil || agentKind == "" {
		return 0
	}
	r.mu.Lock()
	var infos []proto.PermissionRequestInfo
	for id, entry := range r.pending {
		if entry.decideFn == nil || entry.info.AgentKind != agentKind {
			continue
		}
		infos = append(infos, r.finishLocked(id, entry, proto.PermissionRegisterResult{}, reason, ""))
	}
	r.mu.Unlock()
	for _, info := range infos {
		r.logAndEmitResolved(info, reason, "")
	}
	return len(infos)
}

// ReconcileExternal drops pending bridge-managed requests of agentKind that
// were registered at or before beforeSeq and are absent from liveIDs.
func (r *PermissionRegistry) ReconcileExternal(agentKind string, liveIDs map[string]struct{}, beforeSeq uint64, reason string) int {
	if r == nil || agentKind == "" {
		return 0
	}
	r.mu.Lock()
	var infos []proto.PermissionRequestInfo
	for id, entry := range r.pending {
		if entry.decideFn == nil || entry.info.AgentKind != agentKind {
			continue
		}
		if entry.addedSeq > beforeSeq || entry.deciding {
			continue
		}
		if _, alive := liveIDs[id]; alive {
			continue
		}
		infos = append(infos, r.finishLocked(id, entry, proto.PermissionRegisterResult{}, reason, ""))
	}
	r.mu.Unlock()
	for _, info := range infos {
		r.logAndEmitResolved(info, reason, "")
	}
	return len(infos)
}

func (r *PermissionRegistry) release(id, reason string) bool {
	r.mu.Lock()
	entry, ok := r.pending[id]
	if !ok {
		r.mu.Unlock()
		return false
	}
	info := r.finishLocked(id, entry, proto.PermissionRegisterResult{
		Action: proto.PermissionActionRelease,
		Reason: reason,
	}, reason, "")
	r.mu.Unlock()

	r.logAndEmitResolved(info, reason, "")
	return true
}

func (r *PermissionRegistry) recordResolvedLocked(id, transcriptPath, sessionID, matchedID, reason, behavior string) {
	if _, exists := r.resolved[id]; !exists {
		r.resOrder = append(r.resOrder, id)
		if len(r.resOrder) > maxResolvedHistory {
			oldest := r.resOrder[0]
			r.resOrder = r.resOrder[1:]
			delete(r.resolved, oldest)
		}
	}
	r.resolved[id] = resolvedPermRecord{
		reason:         reason,
		behavior:       behavior,
		at:             r.nowFn(),
		transcriptPath: transcriptPath,
		sessionID:      sessionID,
		matchedID:      matchedID,
	}
}

func isSafeSessionLogID(sessionID string) bool {
	if sessionID == "" || len(sessionID) > 128 {
		return false
	}
	for i := 0; i < len(sessionID); i++ {
		c := sessionID[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlnum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func (r *PermissionRegistry) readValidatedClaudeTail(path string) ([]byte, bool) {
	if r.val == nil || !isCleanAbsPath(path) {
		return nil, false
	}
	f, capCat, ok := r.val.OpenChecked(path)
	if !ok || capCat != proto.ReadAgentLogsClaude {
		if f != nil {
			_ = f.Close()
		}
		return nil, false
	}
	defer f.Close()
	tail, err := readTailFromFile(f, semLogTailBytes)
	if err != nil {
		return nil, false
	}
	return tail, true
}

func (r *PermissionRegistry) scanFallbackTranscript(sid string) (string, []byte, bool) {
	r.fallbackScans.Add(1)
	wantBase := sid + ".jsonl"
	for _, cand := range r.val.KnownLogs() {
		if filepath.Base(cand) != wantBase {
			continue
		}
		if tail, ok := r.readValidatedClaudeTail(cand); ok {
			return cand, tail, true
		}
	}
	if r.rd != nil {
		for _, root := range r.val.ClaudeProjectRoots() {
			entries, err := r.rd.readDirNames(proto.ReadAgentLogsClaude, root)
			if err != nil {
				continue
			}
			for _, name := range entries {
				if name == "" || strings.HasPrefix(name, ".") {
					continue
				}
				cand := filepath.Join(root, name, wantBase)
				if tail, ok := r.readValidatedClaudeTail(cand); ok {
					return cand, tail, true
				}
			}
		}
	}
	return "", nil, false
}

func (r *PermissionRegistry) readTranscriptTail(transcriptPath, sessionID string) ([]byte, bool) {
	return r.readTranscriptTailCached(transcriptPath, sessionID, nil)
}

func (r *PermissionRegistry) readTranscriptTailCached(transcriptPath, sessionID string, cache *permTranscriptCache) ([]byte, bool) {
	p := strings.TrimSpace(transcriptPath)
	sid := strings.TrimSpace(sessionID)
	if p == "" && sid == "" {
		return nil, false
	}
	cleanPath := ""
	if p != "" && filepath.IsAbs(p) && !strings.ContainsAny(p, "\x00\n") {
		cleanPath = filepath.Clean(p)
	}
	if r.val != nil {
		// Always prefer the exact transcript_path whenever it is readable (cheap path).
		if cleanPath != "" {
			if tail, ok := r.readValidatedClaudeTail(cleanPath); ok {
				return tail, true
			}
			// If the hook's transcript_path traversed a symlinked parent (e.g.
			// CLAUDE_CONFIG_DIR resolved via evalSymlinks by Locator), check the
			// resolved path strictly through PathValidator.OpenChecked so
			// unauthorized symlink targets are still refused.
			if r.rd != nil {
				if realPath, err := r.rd.evalSymlinks(proto.ReadAgentLogsClaude, cleanPath); err == nil && realPath != "" && realPath != cleanPath {
					if tail, ok := r.readValidatedClaudeTail(filepath.Clean(realPath)); ok {
						return tail, true
					}
				}
			}
		}
		if isSafeSessionLogID(sid) {
			if cache == nil {
				_, tail, ok := r.scanFallbackTranscript(sid)
				return tail, ok
			}
			cache.mu.Lock()
			if cache.fallbackPath != "" {
				cachedPath := cache.fallbackPath
				cache.mu.Unlock()
				return r.readValidatedClaudeTail(cachedPath)
			}
			now := r.nowFn()
			if !cache.lastScanAt.IsZero() {
				elapsed := now.Sub(cache.lastScanAt)
				if elapsed >= 0 && elapsed < r.fallbackScanInterval {
					cache.mu.Unlock()
					return nil, false
				}
			}
			foundPath, tail, ok := r.scanFallbackTranscript(sid)
			cache.lastScanAt = r.nowFn()
			if ok {
				cache.fallbackPath = foundPath
			}
			cache.mu.Unlock()
			return tail, ok
		}
		return nil, false
	}
	if r.rd != nil && cleanPath != "" {
		tail, err := r.rd.readTail(proto.ReadAgentLogsClaude, cleanPath, semLogTailBytes)
		if err != nil {
			return nil, false
		}
		return tail, true
	}
	return nil, false
}
