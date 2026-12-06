//go:build linux

package agent

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"sync"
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

	maxResolvedHistory = 256
)

// PermissionRegistryOptions configures a PermissionRegistry (mainly for tests).
type PermissionRegistryOptions struct {
	Validator    *PathValidator
	Reader       *capReader
	Emit         func(eventName string, data any) (proto.Event, error)
	Logger       *slog.Logger
	MaxPending   int
	HoldTimeout  time.Duration
	PollInterval time.Duration
	NowFn        func() time.Time
}

type pendingPermEntry struct {
	info    proto.PermissionRequestInfo
	conn    *daemon.Conn
	resCh   chan proto.PermissionRegisterResult
	tracker convo.ClaudePermissionTracker
}

type resolvedPermRecord struct {
	reason   string
	behavior string
	at       time.Time
}

// PermissionRegistry holds pending main-agent Claude Code PermissionRequest
// hooks on the host, broadcasts request/resolved events to gateways, accepts
// first-decision-wins answers, and releases hooks when answered in the
// terminal, when the hook connection closes, or when the hold deadline expires.
type PermissionRegistry struct {
	val          *PathValidator
	rd           *capReader
	emit         func(eventName string, data any) (proto.Event, error)
	log          *slog.Logger
	maxPending   int
	holdTimeout  time.Duration
	pollInterval time.Duration
	nowFn        func() time.Time

	mu       sync.Mutex
	closed   bool
	pending  map[string]*pendingPermEntry
	resolved map[string]resolvedPermRecord
	resOrder []string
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
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultPermissionPollInterval
	}
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	return &PermissionRegistry{
		val:          opts.Validator,
		rd:           opts.Reader,
		emit:         opts.Emit,
		log:          opts.Logger,
		maxPending:   maxPending,
		holdTimeout:  holdTimeout,
		pollInterval: pollInterval,
		nowFn:        nowFn,
		pending:      make(map[string]*pendingPermEntry),
		resolved:     make(map[string]resolvedPermRecord),
	}
}

// Register records a new pending PermissionRequest from a local hook process
// and blocks until a gateway decides it, the matching tool call resolves in the
// terminal, the hook connection closes, the hold deadline passes, or the daemon
// shuts down.
func (r *PermissionRegistry) Register(ctx context.Context, conn *daemon.Conn, params proto.PermissionRegisterParams) (proto.PermissionRegisterResult, *proto.RPCError) {
	if conn != nil {
		conn.MarkHook()
	}
	toolName := strings.TrimSpace(params.ToolName)
	if toolName == "" || toolName == "ExitPlanMode" || toolName == "EnterPlanMode" {
		return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: "unsupported_tool"}, nil
	}
	if strings.TrimSpace(params.SessionID) == "" && strings.TrimSpace(params.TranscriptPath) == "" {
		return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: "missing_session"}, nil
	}

	// Capture the transcript baseline before admitting and publishing so earlier
	// answered calls with the same tool_name/tool_input in the same turn never
	// falsely resolve this hook.
	tracker := convo.ClaudePermissionTracker{
		ToolName:  toolName,
		ToolInput: params.ToolInput,
	}
	if tail, ok := r.readTranscriptTail(params.TranscriptPath); ok {
		tracker.Init(tail)
	} else {
		tracker.Init(nil)
	}

	now := r.nowFn()
	id := daemon.RandomHex(16)
	info := proto.PermissionRequestInfo{
		ID:             id,
		SessionID:      strings.TrimSpace(params.SessionID),
		TranscriptPath: strings.TrimSpace(params.TranscriptPath),
		CWD:            strings.TrimSpace(params.CWD),
		PromptID:       strings.TrimSpace(params.PromptID),
		PermissionMode: strings.TrimSpace(params.PermissionMode),
		ToolName:       toolName,
		ToolInput:      params.ToolInput,
		CreatedAtMs:    now.UnixMilli(),
		ExpiresAtMs:    now.Add(r.holdTimeout).UnixMilli(),
	}
	entry := &pendingPermEntry{
		info:    info,
		conn:    conn,
		resCh:   make(chan proto.PermissionRegisterResult, 1),
		tracker: tracker,
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: proto.PermissionReasonShutdown}, nil
	}
	if len(r.pending) >= r.maxPending {
		r.mu.Unlock()
		if r.log != nil {
			r.log.Warn("permission request rejected: pending cap reached", "tool", toolName, "cap", r.maxPending)
		}
		return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: proto.ErrCapacityFull}, nil
	}
	r.pending[id] = entry
	r.mu.Unlock()

	if r.log != nil {
		// Never log tool_input content; log only the tool name and request id.
		r.log.Info("permission request registered", "id", id, "tool", toolName)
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
	timer := time.NewTimer(r.holdTimeout)
	defer timer.Stop()

	var pollC <-chan time.Time
	var ticker *time.Ticker
	if info.TranscriptPath != "" {
		ticker = time.NewTicker(r.pollInterval)
		defer ticker.Stop()
		pollC = ticker.C
	}

	for {
		select {
		case res := <-entry.resCh:
			return res, nil
		case <-connDone:
			r.release(id, proto.PermissionReasonClosed)
			return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: proto.PermissionReasonClosed}, nil
		case <-connReadClosed:
			r.release(id, proto.PermissionReasonClosed)
			return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: proto.PermissionReasonClosed}, nil
		case <-ctx.Done():
			r.release(id, proto.PermissionReasonShutdown)
			return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: proto.PermissionReasonShutdown}, nil
		case <-timer.C:
			r.release(id, proto.PermissionReasonTimeout)
			return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: proto.PermissionReasonTimeout}, nil
		case <-pollC:
			if tail, ok := r.readTranscriptTail(info.TranscriptPath); ok && entry.tracker.CheckResolved(tail) {
				if r.release(id, proto.PermissionReasonTerminal) {
					return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: proto.PermissionReasonTerminal}, nil
				}
				// Already resolved concurrently (e.g. by Decide); return its result.
				select {
				case res := <-entry.resCh:
					return res, nil
				default:
					return proto.PermissionRegisterResult{Action: proto.PermissionActionRelease, Reason: proto.PermissionReasonTerminal}, nil
				}
			}
		}
	}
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

// Decide resolves a pending permission request with the given decision. First
// decision wins; subsequent decisions for the same id return already_resolved.
func (r *PermissionRegistry) Decide(params proto.PermissionDecideParams) (*proto.PermissionDecideResult, *proto.RPCError) {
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
			return nil, &proto.RPCError{Code: proto.ErrAlreadyResolved, Message: rec.reason}
		}
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "permission request not found"}
	}

	out, err := proto.BuildPermissionHookOutput(entry.info.ToolName, params.Behavior, params.Message, params.UpdatedInput)
	if err != nil {
		r.mu.Unlock()
		return nil, &proto.RPCError{Code: proto.ErrInvalidParams, Message: err.Error()}
	}

	delete(r.pending, id)
	r.recordResolvedLocked(id, proto.PermissionReasonCorral, params.Behavior)
	entry.resCh <- proto.PermissionRegisterResult{
		Action: proto.PermissionActionDecision,
		Output: out,
		Reason: proto.PermissionReasonCorral,
	}
	info := entry.info
	r.mu.Unlock()

	if r.log != nil {
		r.log.Info("permission request decided", "id", id, "tool", info.ToolName, "behavior", params.Behavior)
	}
	if r.emit != nil {
		_, _ = r.emit(proto.EventPermissionResolved, proto.PermissionResolvedEventData{
			ID:             id,
			SessionID:      info.SessionID,
			TranscriptPath: info.TranscriptPath,
			ToolName:       info.ToolName,
			Reason:         proto.PermissionReasonCorral,
			Behavior:       params.Behavior,
		})
	}
	return &proto.PermissionDecideResult{
		OK:         true,
		ID:         id,
		ResolvedBy: proto.PermissionReasonCorral,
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
	entries := make([]*pendingPermEntry, 0, len(r.pending))
	for id, e := range r.pending {
		delete(r.pending, id)
		r.recordResolvedLocked(id, proto.PermissionReasonShutdown, "")
		entries = append(entries, e)
	}
	r.mu.Unlock()

	for _, e := range entries {
		e.resCh <- proto.PermissionRegisterResult{
			Action: proto.PermissionActionRelease,
			Reason: proto.PermissionReasonShutdown,
		}
		if r.log != nil {
			r.log.Info("permission request released", "id", e.info.ID, "tool", e.info.ToolName, "reason", proto.PermissionReasonShutdown)
		}
		if r.emit != nil {
			_, _ = r.emit(proto.EventPermissionResolved, proto.PermissionResolvedEventData{
				ID:             e.info.ID,
				SessionID:      e.info.SessionID,
				TranscriptPath: e.info.TranscriptPath,
				ToolName:       e.info.ToolName,
				Reason:         proto.PermissionReasonShutdown,
			})
		}
	}
}

func (r *PermissionRegistry) release(id, reason string) bool {
	r.mu.Lock()
	entry, ok := r.pending[id]
	if !ok {
		r.mu.Unlock()
		return false
	}
	delete(r.pending, id)
	r.recordResolvedLocked(id, reason, "")
	entry.resCh <- proto.PermissionRegisterResult{
		Action: proto.PermissionActionRelease,
		Reason: reason,
	}
	info := entry.info
	r.mu.Unlock()

	if r.log != nil {
		r.log.Info("permission request released", "id", id, "tool", info.ToolName, "reason", reason)
	}
	if r.emit != nil {
		_, _ = r.emit(proto.EventPermissionResolved, proto.PermissionResolvedEventData{
			ID:             id,
			SessionID:      info.SessionID,
			TranscriptPath: info.TranscriptPath,
			ToolName:       info.ToolName,
			Reason:         reason,
		})
	}
	return true
}

func (r *PermissionRegistry) recordResolvedLocked(id, reason, behavior string) {
	if _, exists := r.resolved[id]; !exists {
		r.resOrder = append(r.resOrder, id)
		if len(r.resOrder) > maxResolvedHistory {
			oldest := r.resOrder[0]
			r.resOrder = r.resOrder[1:]
			delete(r.resolved, oldest)
		}
	}
	r.resolved[id] = resolvedPermRecord{
		reason:   reason,
		behavior: behavior,
		at:       r.nowFn(),
	}
}

func (r *PermissionRegistry) readTranscriptTail(transcriptPath string) ([]byte, bool) {
	p := strings.TrimSpace(transcriptPath)
	if p == "" {
		return nil, false
	}
	if r.val != nil {
		f, capCat, ok := r.val.OpenChecked(p)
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
	if r.rd != nil {
		tail, err := r.rd.readTail(proto.ReadAgentLogsClaude, p, semLogTailBytes)
		if err != nil {
			return nil, false
		}
		return tail, true
	}
	return nil, false
}
