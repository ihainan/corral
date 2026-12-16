package gw

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

// DefaultCloseTimeout bounds how long Manager.Close waits for a lane job that
// ignores cancellation.
const DefaultCloseTimeout = 5 * time.Second

type laneJobKind uint8

const (
	laneJobNone laneJobKind = iota
	laneJobAttach
	laneJobReconnect
	laneJobRecovery
	laneJobRollback
	laneJobOp
	laneJobLifecycle
	laneJobClose
)

// accountLane serializes connection, daemon, and DB state mutations for one
// (fingerprint, SSH user) account. Lock order:
// accountLane -> policyMu -> m.mu -> sc.eventMu -> sc.mu.
type accountLane struct {
	ch             chan struct{} // capacity 1
	activeKind     laneJobKind
	activeCancel   context.CancelFunc
	recoveryID     uint64
	recoveryCancel context.CancelFunc
}

type permSyncReq struct {
	sc     *sharedConn
	client *Client
	hello  *proto.HelloResult
}

// laneEffects collects external callbacks while a lane is held and flushes them
// after release so synchronous callbacks cannot re-enter a lane.
type laneEffects struct {
	coverageIDs  []int64
	disconnected []HostUserRef
	watchSCs     []*sharedConn
	permSyncs    []permSyncReq
}

func (fx *laneEffects) addCoverage(ids ...int64) {
	if len(ids) > 0 {
		fx.coverageIDs = mergeUniqueHostIDs(fx.coverageIDs, ids)
	}
}

func (fx *laneEffects) addDisconnected(refs ...HostUserRef) {
	fx.disconnected = append(fx.disconnected, refs...)
}

func (fx *laneEffects) addWatch(sc *sharedConn) {
	if sc != nil && !slices.Contains(fx.watchSCs, sc) {
		fx.watchSCs = append(fx.watchSCs, sc)
	}
}

func (fx *laneEffects) addPermSync(sc *sharedConn, cl *Client, hello *proto.HelloResult) {
	if sc != nil && cl != nil {
		fx.permSyncs = append(fx.permSyncs, permSyncReq{sc: sc, client: cl, hello: hello})
	}
}

func (fx *laneEffects) flush(m *Manager) {
	if m == nil || fx == nil {
		return
	}
	if len(fx.disconnected) > 0 {
		m.notifyHostDisconnected(fx.disconnected)
	}
	for _, sc := range fx.watchSCs {
		m.scheduleWatchReconcile(sc)
	}
	if len(fx.coverageIDs) > 0 {
		m.notifyCoverageChanged(fx.coverageIDs)
	}
	for _, ps := range fx.permSyncs {
		m.syncPermissionsAsync(ps.sc, ps.client, ps.hello)
	}
}

func (m *Manager) laneForLocked(acct accountKey) *accountLane {
	if m.lanes == nil {
		m.lanes = make(map[accountKey]*accountLane)
	}
	if lane := m.lanes[acct]; lane != nil {
		return lane
	}
	lane := &accountLane{ch: make(chan struct{}, 1)}
	m.lanes[acct] = lane
	return lane
}

func (m *Manager) cancelLaneLocked(lane *accountLane, cancelRecovery, cancelRollback, cancelAll bool) {
	if lane == nil {
		return
	}
	if (cancelRecovery || cancelAll) && lane.recoveryCancel != nil {
		lane.recoveryCancel()
		lane.recoveryCancel = nil
	}
	if lane.activeCancel != nil && (cancelAll ||
		(cancelRecovery && lane.activeKind == laneJobRecovery) ||
		(cancelRollback && lane.activeKind == laneJobRollback)) {
		lane.activeCancel()
	}
}

// cancelLaneWork cancels the registered recovery (including sleeps) and/or the
// active lane job without blocking under m.mu.
func (m *Manager) cancelLaneWork(acct accountKey, cancelRecovery, cancelRollback, cancelAll bool) {
	if !acct.valid() {
		return
	}
	m.mu.Lock()
	m.cancelLaneLocked(m.lanes[acct], cancelRecovery, cancelRollback, cancelAll)
	m.mu.Unlock()
}

// registerRecovery installs one cancellable recovery context for acct spanning
// both lane work and backoff sleeps.
func (m *Manager) registerRecovery(acct accountKey) (context.Context, uint64, context.CancelFunc) {
	if !acct.valid() {
		return nil, 0, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.adminDisabled.Load() {
		return nil, 0, nil
	}
	lane := m.laneForLocked(acct)
	if lane.recoveryCancel != nil {
		lane.recoveryCancel()
	}
	recCtx, cancel := context.WithCancel(m.baseCtx())
	lane.recoveryID++
	lane.recoveryCancel = cancel
	return recCtx, lane.recoveryID, cancel
}

func (m *Manager) clearRecovery(acct accountKey, id uint64, cancel context.CancelFunc) {
	if acct.valid() {
		m.mu.Lock()
		if lane := m.lanes[acct]; lane != nil && lane.recoveryID == id {
			lane.recoveryCancel = nil
		}
		m.mu.Unlock()
	}
	if cancel != nil {
		cancel()
	}
}

func (m *Manager) setActiveLaneJob(acct accountKey, kind laneJobKind, cancel context.CancelFunc) {
	if !acct.valid() {
		return
	}
	m.mu.Lock()
	if lane := m.lanes[acct]; lane != nil {
		lane.activeKind = kind
		lane.activeCancel = cancel
	}
	m.mu.Unlock()
}

// withLane runs fn exclusively on acct's lane. Waiting ends on ctx or bgCtx.
// Callbacks recorded in fx are flushed after the lane is released.
func (m *Manager) withLane(ctx context.Context, acct accountKey, kind laneJobKind, fn func(jobCtx context.Context, fx *laneEffects) error) error {
	if ctx == nil {
		ctx = m.baseCtx()
	}
	var fx laneEffects
	defer fx.flush(m)
	if !acct.valid() {
		return fn(ctx, &fx)
	}
	waitCtx := ctx
	if kind != laneJobClose && m.bgCtx != nil && ctx != m.bgCtx {
		var waitCancel context.CancelFunc
		waitCtx, waitCancel = context.WithCancel(ctx)
		defer waitCancel()
		stopLink := context.AfterFunc(m.bgCtx, waitCancel)
		defer stopLink()
	}
	if err := waitCtx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	lane := m.laneForLocked(acct)
	m.mu.Unlock()
	select {
	case lane.ch <- struct{}{}:
	default:
		if m.cfg.OnLaneWait != nil {
			m.cfg.OnLaneWait(acct.Fingerprint, acct.Username)
		}
		select {
		case lane.ch <- struct{}{}:
		case <-waitCtx.Done():
			return waitCtx.Err()
		}
	}
	// A job cancelled while queued must not run when it gets the lane.
	if err := waitCtx.Err(); err != nil {
		<-lane.ch
		return err
	}
	jobCtx, jobCancel := context.WithCancel(waitCtx)
	m.mu.Lock()
	if kind != laneJobClose && m.closed {
		m.mu.Unlock()
		jobCancel()
		<-lane.ch
		return errors.New("manager closed")
	}
	lane.activeKind = kind
	lane.activeCancel = jobCancel
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		lane.activeKind = laneJobNone
		lane.activeCancel = nil
		m.mu.Unlock()
		jobCancel()
		<-lane.ch
	}()
	return fn(jobCtx, &fx)
}
