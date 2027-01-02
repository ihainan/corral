//go:build linux

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	agyACPPollInterval   = 1 * time.Second
	agyACPDialTimeout    = 5 * time.Second
	agyACPRPCTimeout     = 20 * time.Second
	agyACPMaxRecordBytes = 64 << 10
)

// AgyACPBridgeOptions configures an AgyACPBridge.
type AgyACPBridgeOptions struct {
	StateDir     string
	UID          uint32
	CheckUID     bool
	Reader       *capReader
	Perms        *PermissionRegistry
	Emit         func(eventName string, data any) (proto.Event, error)
	Logger       *slog.Logger
	PollInterval time.Duration
}

// AgyACPBridge discovers detached `corrald agy-acp-worker` processes under
// <state-dir>/acp/sessions/*.json, connects to each worker's Unix socket,
// caches live snapshots, relays `agy_acp.updated` events to gateways, projects
// pending permissions/elicitations into PermissionRegistry, and forwards RPCs.
type AgyACPBridge struct {
	stateDir     string
	sessionsDir  string
	uid          uint32
	checkUID     bool
	rd           *capReader
	perms        *PermissionRegistry
	emit         func(eventName string, data any) (proto.Event, error)
	log          *slog.Logger
	pollInterval time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// scanMu serializes ScanNow() across pollLoop(), Reconcile(), List(), and
	// getWorker() so concurrent callers never double-dial a worker or return
	// before wc.applySnapshot(snap) has finished projecting pending permissions.
	//
	// Lock order: scanMu -> mu.
	// Stop() must NOT acquire scanMu: it sets closed under mu and cancels ctx
	// so any in-flight dialAndSubscribe aborts immediately, allowing pollLoop()
	// to release scanMu and wg.Wait() to complete without deadlock.
	scanMu sync.Mutex

	mu      sync.Mutex
	closed  bool
	workers map[string]*acpWorkerConn // keyed by sid
}

// NewAgyACPBridge constructs and starts an AgyACPBridge background discovery loop.
func NewAgyACPBridge(opts AgyACPBridgeOptions) *AgyACPBridge {
	rd := opts.Reader
	if rd == nil {
		rd = newCapReader("/proc")
	}
	poll := opts.PollInterval
	if poll <= 0 {
		poll = agyACPPollInterval
	}
	ctx, cancel := context.WithCancel(context.Background())
	sessionsDir := ""
	if opts.StateDir != "" {
		sessionsDir = filepath.Join(opts.StateDir, "acp", "sessions")
	}
	b := &AgyACPBridge{
		stateDir:     opts.StateDir,
		sessionsDir:  sessionsDir,
		uid:          opts.UID,
		checkUID:     opts.CheckUID,
		rd:           rd,
		perms:        opts.Perms,
		emit:         opts.Emit,
		log:          opts.Logger,
		pollInterval: poll,
		ctx:          ctx,
		cancel:       cancel,
		workers:      make(map[string]*acpWorkerConn),
	}
	if b.sessionsDir != "" {
		b.wg.Add(1)
		go b.pollLoop()
	}
	return b
}

// Stop shuts down all worker connections without stopping the detached workers
// themselves (workers survive corrald restarts and handoffs!).
func (b *AgyACPBridge) Stop() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	conns := make([]*acpWorkerConn, 0, len(b.workers))
	for sid, wc := range b.workers {
		delete(b.workers, sid)
		conns = append(conns, wc)
	}
	b.mu.Unlock()

	b.cancel()
	for _, wc := range conns {
		wc.close()
	}
	b.wg.Wait()
}

// Reconcile discovers all live detached ACP workers and re-projects any
// pending permissions/elicitations before corrald handoff READY.
func (b *AgyACPBridge) Reconcile(_ context.Context) error {
	if b == nil {
		return nil
	}
	b.ScanNow()
	return nil
}

func (b *AgyACPBridge) pollLoop() {
	defer b.wg.Done()
	b.ScanNow()
	t := time.NewTicker(b.pollInterval)
	defer t.Stop()
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-t.C:
			b.ScanNow()
		}
	}
}

// ScanNow discovers live worker session files under <state-dir>/acp/sessions
// and reconciles active Unix socket connections and projected permissions.
func (b *AgyACPBridge) ScanNow() {
	if b == nil || b.sessionsDir == "" {
		return
	}
	b.scanMu.Lock()
	defer b.scanMu.Unlock()

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()

	names, err := b.rd.readDirNames(proto.ReadAgyACP, b.sessionsDir)
	if err != nil {
		// Directory doesn't exist yet (no ACP workers started); clean up any dead conns.
		b.pruneMissing(nil)
		return
	}

	discovered := make(map[string]proto.AgyACPWorkerRecord)
	for _, name := range names {
		if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		fullPath := filepath.Join(b.sessionsDir, name)
		fi, err := b.rd.lstat(proto.ReadAgyACP, fullPath)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		if b.checkUID {
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok || st.Uid != b.uid {
				continue
			}
		}
		raw, err := b.rd.readFileLimit(proto.ReadAgyACP, fullPath, agyACPMaxRecordBytes)
		if err != nil || len(raw) == 0 {
			continue
		}
		var rec proto.AgyACPWorkerRecord
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		rec.SID = strings.TrimSpace(rec.SID)
		rec.WorkerInstanceID = strings.TrimSpace(rec.WorkerInstanceID)
		rec.SockPath = strings.TrimSpace(rec.SockPath)
		if rec.SID == "" || rec.WorkerInstanceID == "" || rec.SockPath == "" || !isCleanAbsPath(rec.SockPath) {
			continue
		}
		if !daemon.ProcessMatches(rec.PID, rec.StartTicks) {
			continue
		}
		sfi, serr := b.rd.lstat(proto.ReadAgyACP, rec.SockPath)
		if serr != nil || sfi.Mode()&os.ModeSocket == 0 {
			continue
		}
		if b.checkUID {
			if st, ok := sfi.Sys().(*syscall.Stat_t); !ok || st.Uid != b.uid {
				continue
			}
		}
		discovered[rec.SID] = rec
	}

	b.pruneMissing(discovered)

	for sid, rec := range discovered {
		b.ensureConnected(sid, rec)
	}
}

func (b *AgyACPBridge) pruneMissing(discovered map[string]proto.AgyACPWorkerRecord) {
	var stale []*acpWorkerConn
	b.mu.Lock()
	for sid, wc := range b.workers {
		if wc.closingInFlight.Load() {
			continue
		}
		rec, exists := discovered[sid]
		if !exists || wc.closed.Load() || wc.instanceID != rec.WorkerInstanceID || wc.sockPath != rec.SockPath {
			delete(b.workers, sid)
			stale = append(stale, wc)
		}
	}
	b.mu.Unlock()

	for _, wc := range stale {
		wc.close()
		if b.perms != nil {
			b.perms.ResolveExternalByPrefix(wc.permPrefix(), proto.PermissionReasonClosed)
		}
		// Only emit Removed if the session wasn't immediately replaced by a new worker instance.
		if _, replaced := discovered[wc.sid]; !replaced {
			b.emitUpdated(proto.AgyACPUpdatedEvent{
				SID:              wc.sid,
				WorkerInstanceID: wc.instanceID,
				Removed:          true,
			})
		}
	}
}

func (b *AgyACPBridge) ensureConnected(sid string, rec proto.AgyACPWorkerRecord) *acpWorkerConn {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	if cur, ok := b.workers[sid]; ok && !cur.closed.Load() && cur.instanceID == rec.WorkerInstanceID && cur.sockPath == rec.SockPath {
		b.mu.Unlock()
		return cur
	}
	b.mu.Unlock()

	wc, snap, err := b.dialAndSubscribe(rec)
	if err != nil {
		if b.log != nil {
			b.log.Debug("agy acp worker connect failed", "sid", sid, "error", err.Error())
		}
		return nil
	}

	var replaced *acpWorkerConn
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		wc.close()
		return nil
	}
	if cur, ok := b.workers[sid]; ok {
		if !cur.closed.Load() && cur.instanceID == rec.WorkerInstanceID && cur.sockPath == rec.SockPath {
			b.mu.Unlock()
			wc.close()
			return cur
		}
		replaced = cur
	}
	b.workers[sid] = wc
	b.mu.Unlock()

	if replaced != nil {
		replaced.close()
		if b.perms != nil {
			b.perms.ResolveExternalByPrefix(replaced.permPrefix(), proto.PermissionReasonClosed)
		}
	}

	wc.applySnapshot(snap)
	b.emitUpdated(proto.AgyACPUpdatedEvent{
		SID:              snap.SID,
		WorkerInstanceID: snap.WorkerInstanceID,
		Session:          &snap,
	})
	return wc
}

func (b *AgyACPBridge) dialAndSubscribe(rec proto.AgyACPWorkerRecord) (*acpWorkerConn, proto.AgyACPSessionSnap, error) {
	assertDeclaredEgress(proto.EgressAgyACP)

	d := net.Dialer{Timeout: agyACPDialTimeout}
	raw, err := d.DialContext(b.ctx, "unix", rec.SockPath)
	if err != nil {
		return nil, proto.AgyACPSessionSnap{}, err
	}
	uconn, ok := raw.(*net.UnixConn)
	if !ok {
		_ = raw.Close()
		return nil, proto.AgyACPSessionSnap{}, errors.New("expected unix connection")
	}
	if b.checkUID {
		if _, _, credErr := daemon.CheckPeerCred(uconn, b.uid); credErr != nil {
			_ = uconn.Close()
			return nil, proto.AgyACPSessionSnap{}, credErr
		}
	}

	wc := &acpWorkerConn{
		bridge:        b,
		sid:           rec.SID,
		instanceID:    rec.WorkerInstanceID,
		sockPath:      rec.SockPath,
		conn:          uconn,
		waiters:       make(map[uint64]chan proto.Response),
		projectedKeys: make(map[string]struct{}),
		readDone:      make(chan struct{}),
	}
	go wc.readLoop()

	ctx, cancel := context.WithTimeout(b.ctx, agyACPDialTimeout)
	defer cancel()
	var snap proto.AgyACPSessionSnap
	if err := wc.call(ctx, proto.AgyACPWorkerMethodSubscribe, nil, &snap); err != nil {
		wc.close()
		return nil, proto.AgyACPSessionSnap{}, err
	}
	if snap.Phase == proto.AgyACPPhaseClosed {
		wc.close()
		return nil, proto.AgyACPSessionSnap{}, errors.New("acp worker already closed")
	}
	return wc, snap, nil
}

func (b *AgyACPBridge) getWorker(sid string) *acpWorkerConn {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return nil
	}
	b.mu.Lock()
	wc := b.workers[sid]
	b.mu.Unlock()
	if wc != nil && !wc.closed.Load() {
		return wc
	}
	b.ScanNow()
	b.mu.Lock()
	wc = b.workers[sid]
	b.mu.Unlock()
	if wc != nil && !wc.closed.Load() {
		return wc
	}
	return nil
}

func (b *AgyACPBridge) emitUpdated(ev proto.AgyACPUpdatedEvent) {
	if b.emit != nil {
		_, _ = b.emit(proto.EventAgyACPUpdated, ev)
	}
}

// List discovers active ACP workers and returns their latest snapshots.
func (b *AgyACPBridge) List(_ context.Context) []proto.AgyACPSessionSnap {
	if b == nil {
		return []proto.AgyACPSessionSnap{}
	}
	b.ScanNow()
	b.mu.Lock()
	conns := make([]*acpWorkerConn, 0, len(b.workers))
	for _, wc := range b.workers {
		if !wc.closed.Load() {
			conns = append(conns, wc)
		}
	}
	b.mu.Unlock()

	out := make([]proto.AgyACPSessionSnap, 0, len(conns))
	for _, wc := range conns {
		if snap, ok := wc.latestSnapshot(); ok {
			out = append(out, snap)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAtMs != out[j].CreatedAtMs {
			return out[i].CreatedAtMs < out[j].CreatedAtMs
		}
		return out[i].SID < out[j].SID
	})
	return out
}

// Get returns the current snapshot for sid.
func (b *AgyACPBridge) Get(ctx context.Context, sid string) (*proto.AgyACPSessionSnap, *proto.RPCError) {
	wc := b.getWorker(sid)
	if wc == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "acp session not found"}
	}
	var snap proto.AgyACPSessionSnap
	if err := wc.call(ctx, proto.AgyACPWorkerMethodGet, nil, &snap); err != nil {
		return nil, toACPRPCError(err)
	}
	wc.applySnapshot(snap)
	return &snap, nil
}

// Prompt forwards an async prompt/steer request to the worker for params.SID.
func (b *AgyACPBridge) Prompt(ctx context.Context, params proto.AgyACPPromptParams) (*proto.AgyACPPromptResult, *proto.RPCError) {
	wc := b.getWorker(params.SID)
	if wc == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "acp session not found"}
	}
	var res proto.AgyACPPromptResult
	if err := wc.call(ctx, proto.AgyACPWorkerMethodPrompt, params, &res); err != nil {
		return nil, toACPRPCError(err)
	}
	return &res, nil
}

// Cancel forwards a turn cancel request to the worker for params.SID.
func (b *AgyACPBridge) Cancel(ctx context.Context, params proto.AgyACPCancelParams) (*proto.AgyACPCancelResult, *proto.RPCError) {
	wc := b.getWorker(params.SID)
	if wc == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "acp session not found"}
	}
	var res proto.AgyACPCancelResult
	if err := wc.call(ctx, proto.AgyACPWorkerMethodCancel, params, &res); err != nil {
		return nil, toACPRPCError(err)
	}
	return &res, nil
}

// SetModel updates the active model on the worker for params.SID.
func (b *AgyACPBridge) SetModel(ctx context.Context, params proto.AgyACPSetModelParams) (*proto.AgyACPSetModelResult, *proto.RPCError) {
	wc := b.getWorker(params.SID)
	if wc == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "acp session not found"}
	}
	var res proto.AgyACPSetModelResult
	if err := wc.call(ctx, proto.AgyACPWorkerMethodSetModel, params, &res); err != nil {
		return nil, toACPRPCError(err)
	}
	return &res, nil
}

// SetMode updates the active mode on the worker for params.SID.
func (b *AgyACPBridge) SetMode(ctx context.Context, params proto.AgyACPSetModeParams) (*proto.AgyACPSetModeResult, *proto.RPCError) {
	wc := b.getWorker(params.SID)
	if wc == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "acp session not found"}
	}
	var res proto.AgyACPSetModeResult
	if err := wc.call(ctx, proto.AgyACPWorkerMethodSetMode, params, &res); err != nil {
		return nil, toACPRPCError(err)
	}
	return &res, nil
}

// SetEffort updates the `thought_level` config option on the worker for params.SID.
func (b *AgyACPBridge) SetEffort(ctx context.Context, params proto.AgyACPSetEffortParams) (*proto.AgyACPSetEffortResult, *proto.RPCError) {
	wc := b.getWorker(params.SID)
	if wc == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "acp session not found"}
	}
	var res proto.AgyACPSetEffortResult
	if err := wc.call(ctx, proto.AgyACPWorkerMethodSetEffort, params, &res); err != nil {
		return nil, toACPRPCError(err)
	}
	return &res, nil
}

// RetryAuth re-probes authentication on the worker for params.SID.
func (b *AgyACPBridge) RetryAuth(ctx context.Context, params proto.AgyACPRetryAuthParams) (*proto.AgyACPRetryAuthResult, *proto.RPCError) {
	wc := b.getWorker(params.SID)
	if wc == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "acp session not found"}
	}
	var res proto.AgyACPRetryAuthResult
	if err := wc.call(ctx, proto.AgyACPWorkerMethodRetryAuth, params, &res); err != nil {
		return nil, toACPRPCError(err)
	}
	return &res, nil
}

// CloseSession stops the detached worker and its `agy acp` process group,
// cleans up projected permissions, and removes the worker from the bridge.
func (b *AgyACPBridge) CloseSession(ctx context.Context, params proto.AgyACPCloseParams) (*proto.AgyACPCloseResult, *proto.RPCError) {
	wc := b.getWorker(params.SID)
	if wc == nil {
		return nil, &proto.RPCError{Code: proto.ErrNotFound, Message: "acp session not found"}
	}
	var res proto.AgyACPCloseResult
	wc.closingInFlight.Store(true)
	err := wc.call(ctx, proto.AgyACPWorkerMethodClose, params, &res)
	wc.closingInFlight.Store(false)
	if err != nil {
		return nil, toACPRPCError(err)
	}
	b.mu.Lock()
	if b.workers[wc.sid] == wc {
		delete(b.workers, wc.sid)
	}
	b.mu.Unlock()
	wc.close()
	if b.perms != nil {
		b.perms.ResolveExternalByPrefix(wc.permPrefix(), proto.PermissionReasonClosed)
	}
	b.emitUpdated(proto.AgyACPUpdatedEvent{
		SID:              wc.sid,
		WorkerInstanceID: wc.instanceID,
		Removed:          true,
	})
	return &res, nil
}

func toACPRPCError(err error) *proto.RPCError {
	if err == nil {
		return nil
	}
	var rpcErr *proto.RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	return &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
}

type acpWorkerConn struct {
	bridge     *AgyACPBridge
	sid        string
	instanceID string
	sockPath   string
	conn       *net.UnixConn

	writeMu  sync.Mutex
	nextID   atomic.Uint64
	waiterMu sync.Mutex
	waiters  map[uint64]chan proto.Response

	snapMu        sync.Mutex
	hasSnap       bool
	snap          proto.AgyACPSessionSnap
	projectedKeys map[string]struct{}

	closed          atomic.Bool
	closingInFlight atomic.Bool
	closeOnce       sync.Once
	readDone        chan struct{}
}

func (wc *acpWorkerConn) permPrefix() string {
	return "acp:" + wc.sid + ":" + wc.instanceID + ":"
}

func (wc *acpWorkerConn) close() {
	wc.closeOnce.Do(func() {
		wc.closed.Store(true)
		_ = wc.conn.Close()
		wc.failWaiters(errors.New("acp worker connection closed"))
	})
	<-wc.readDone
}

func (wc *acpWorkerConn) failWaiters(err error) {
	wc.waiterMu.Lock()
	ws := wc.waiters
	wc.waiters = make(map[uint64]chan proto.Response)
	wc.waiterMu.Unlock()
	for id, ch := range ws {
		select {
		case ch <- proto.Response{ID: id, Error: &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}}:
		default:
		}
	}
}

func (wc *acpWorkerConn) latestSnapshot() (proto.AgyACPSessionSnap, bool) {
	wc.snapMu.Lock()
	defer wc.snapMu.Unlock()
	if !wc.hasSnap {
		return proto.AgyACPSessionSnap{}, false
	}
	return wc.snap, true
}

func (wc *acpWorkerConn) call(ctx context.Context, method string, params any, dst any) error {
	if wc.closed.Load() {
		return errors.New("acp worker connection closed")
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), agyACPRPCTimeout)
		defer cancel()
	} else if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, agyACPRPCTimeout)
		defer cancel()
	}

	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}

	id := wc.nextID.Add(1)
	ch := make(chan proto.Response, 1)
	wc.waiterMu.Lock()
	if wc.closed.Load() {
		wc.waiterMu.Unlock()
		return errors.New("acp worker connection closed")
	}
	wc.waiters[id] = ch
	wc.waiterMu.Unlock()

	wc.writeMu.Lock()
	err := proto.WriteJSON(wc.conn, proto.Request{ID: id, Method: method, Params: rawParams})
	wc.writeMu.Unlock()
	if err != nil {
		wc.waiterMu.Lock()
		delete(wc.waiters, id)
		wc.waiterMu.Unlock()
		return err
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return resp.Error
		}
		if dst != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, dst)
		}
		return nil
	case <-ctx.Done():
		wc.waiterMu.Lock()
		delete(wc.waiters, id)
		wc.waiterMu.Unlock()
		return ctx.Err()
	}
}

func (wc *acpWorkerConn) readLoop() {
	defer func() {
		wc.closed.Store(true)
		wc.failWaiters(errors.New("acp worker connection closed"))
		close(wc.readDone)
	}()

	for {
		var env proto.Envelope
		if err := proto.DecodeFrameJSON(wc.conn, &env); err != nil {
			return
		}
		if env.IsResponse() {
			resp := env.AsResponse()
			wc.waiterMu.Lock()
			ch, ok := wc.waiters[resp.ID]
			if ok {
				delete(wc.waiters, resp.ID)
			}
			wc.waiterMu.Unlock()
			if ok {
				ch <- resp
			}
			continue
		}
		if env.IsEvent() && env.Event == proto.EventAgyACPUpdated && len(env.Data) > 0 {
			var ev proto.AgyACPUpdatedEvent
			if json.Unmarshal(env.Data, &ev) != nil {
				continue
			}
			if ev.Removed {
				if wc.bridge.perms != nil {
					wc.bridge.perms.ResolveExternalByPrefix(wc.permPrefix(), proto.PermissionReasonClosed)
				}
				wc.bridge.emitUpdated(ev)
				continue
			}
			if ev.Session != nil {
				wc.applySnapshot(*ev.Session)
				wc.bridge.emitUpdated(ev)
			}
		}
	}
}

func (wc *acpWorkerConn) applySnapshot(snap proto.AgyACPSessionSnap) {
	wc.snapMu.Lock()
	wc.snap = snap
	wc.hasSnap = true
	prevKeys := make(map[string]struct{}, len(wc.projectedKeys))
	for k := range wc.projectedKeys {
		prevKeys[k] = struct{}{}
	}
	nextKeys := make(map[string]struct{}, len(snap.PendingPermissions))
	prefix := wc.permPrefix()
	for _, p := range snap.PendingPermissions {
		nextKeys[prefix+p.RequestID] = struct{}{}
	}
	wc.projectedKeys = nextKeys
	wc.snapMu.Unlock()

	if wc.bridge.perms == nil {
		return
	}

	// Register any new pending permissions/elicitations in PermissionRegistry.
	for _, p := range snap.PendingPermissions {
		extKey := prefix + p.RequestID
		wc.projectPendingPermission(snap, p, extKey)
	}

	// Resolve any previously projected permissions that are no longer pending.
	for oldKey := range prevKeys {
		if _, still := nextKeys[oldKey]; !still {
			wc.bridge.perms.ResolveExternal(oldKey, proto.PermissionReasonClosed, "")
		}
	}
}

func (wc *acpWorkerConn) projectPendingPermission(snap proto.AgyACPSessionSnap, p proto.AgyACPPendingPermission, extKey string) {
	var suggRaw json.RawMessage
	if len(p.PermissionSuggestions) > 0 {
		if b, err := json.Marshal(p.PermissionSuggestions); err == nil {
			suggRaw = b
		}
	}
	optSet := make(map[string]struct{}, len(p.PermissionSuggestions))
	for _, opt := range p.PermissionSuggestions {
		if opt.OptionID != "" {
			optSet[opt.OptionID] = struct{}{}
		}
	}
	reqID := p.RequestID
	reqKind := p.Kind
	if reqKind == "" {
		reqKind = proto.PermissionKindPermission
	}

	validate := func(dp proto.PermissionDecideParams) error {
		beh := strings.TrimSpace(dp.Behavior)
		switch reqKind {
		case proto.PermissionKindPermission:
			switch beh {
			case proto.PermissionBehaviorSelectOption:
				oid := strings.TrimSpace(dp.OptionID)
				if oid == "" {
					return errors.New("missing option_id")
				}
				if _, ok := optSet[oid]; !ok {
					return fmt.Errorf("unknown option_id %q", oid)
				}
				return nil
			case proto.PermissionBehaviorCancel:
				return nil
			default:
				return fmt.Errorf("unsupported agy_acp permission behavior %q", beh)
			}
		case proto.PermissionKindForm:
			switch beh {
			case proto.PermissionBehaviorAnswer:
				ans := bytes.TrimSpace(dp.Answer)
				if len(ans) == 0 || ans[0] != '{' || !json.Valid(ans) {
					return errors.New("answer must be a valid JSON object")
				}
				return nil
			case proto.PermissionBehaviorDecline, proto.PermissionBehaviorCancel:
				return nil
			default:
				return fmt.Errorf("unsupported agy_acp form behavior %q", beh)
			}
		default:
			return fmt.Errorf("unsupported agy_acp request kind %q", reqKind)
		}
	}

	respond := func(dp proto.PermissionDecideParams) error {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var res proto.AgyACPWorkerDecideResult
		err := wc.call(ctx, proto.AgyACPWorkerMethodDecidePermission, proto.AgyACPWorkerDecideParams{
			RequestID: reqID,
			Behavior:  strings.TrimSpace(dp.Behavior),
			OptionID:  strings.TrimSpace(dp.OptionID),
			Answer:    dp.Answer,
		}, &res)
		if err != nil {
			return err
		}
		if !res.OK {
			return errors.New("worker did not confirm permission response")
		}
		return nil
	}

	info := proto.PermissionRequestInfo{
		ID:                    reqID,
		AgentKind:             proto.PermissionAgentAgyACP,
		Kind:                  reqKind,
		SessionID:             snap.SID,
		CWD:                   snap.CWD,
		ToolUseID:             p.ToolCallID,
		ToolName:              p.ToolName,
		ToolInput:             p.ToolInput,
		PermissionSuggestions: suggRaw,
		CreatedAtMs:           p.CreatedAtMs,
	}
	wc.bridge.perms.RegisterExternal(info, extKey, validate, respond)
}
