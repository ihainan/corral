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
	laneJobDisconnect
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
	ch           chan struct{} // capacity 1
	activeKind   laneJobKind
	activeSC     *sharedConn
	activeCancel context.CancelFunc
}

type permSyncReq struct {
	sc     *sharedConn
	client *Client
	hello  *proto.HelloResult
}

type deferredDisconnect struct {
	ref       HostUserRef
	attachGen uint64
}

// laneEffects collects external callbacks while a lane is held and flushes them
// after release so synchronous callbacks cannot re-enter a lane.
type laneEffects struct {
	coverageIDs  []int64
	disconnected []deferredDisconnect
	watchSCs     []*sharedConn
	permSyncs    []permSyncReq
}

func (fx *laneEffects) addCoverage(ids ...int64) {
	if len(ids) > 0 {
		fx.coverageIDs = mergeUniqueHostIDs(fx.coverageIDs, ids)
	}
}

func (fx *laneEffects) addDisconnected(attachGen uint64, refs ...HostUserRef) {
	for _, r := range refs {
		dup := false
		for i := range fx.disconnected {
			if fx.disconnected[i].ref.HostID == r.HostID {
				fx.disconnected[i].attachGen = attachGen
				if r.ConnectionLost {
					fx.disconnected[i].ref.ConnectionLost = true
				}
				dup = true
				break
			}
		}
		if !dup {
			fx.disconnected = append(fx.disconnected, deferredDisconnect{ref: r, attachGen: attachGen})
		}
	}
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
		if m.cfg.BeforeLaneEffectsFlush != nil {
			m.cfg.BeforeLaneEffectsFlush(fx.disconnected[0].ref.Fingerprint, fx.disconnected[0].ref.SSHUser)
		}
		liveRefs := make([]HostUserRef, 0, len(fx.disconnected))
		m.mu.Lock()
		for _, d := range fx.disconnected {
			// Skip if host is already served by a newer attachment.
			if _, attached := m.hostConn[d.ref.HostID]; attached && m.hostAttachGen[d.ref.HostID] != d.attachGen {
				continue
			}
			liveRefs = append(liveRefs, d.ref)
		}
		m.mu.Unlock()
		if len(liveRefs) > 0 {
			m.notifyHostDisconnected(liveRefs)
		}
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

func (m *Manager) cancelLaneLocked(lane *accountLane, targetSC *sharedConn, cancelRecovery, cancelRollback, cancelAll bool) {
	if lane == nil || lane.activeCancel == nil {
		return
	}
	if !cancelAll && targetSC != nil && lane.activeSC != targetSC {
		return
	}
	if cancelAll ||
		(cancelRecovery && lane.activeKind == laneJobRecovery) ||
		(cancelRollback && (lane.activeKind == laneJobRollback || lane.activeKind == laneJobDisconnect)) {
		lane.activeCancel()
	}
}

// cancelLaneWork cancels the active lane job matching the requested kinds
// without blocking under m.mu.
func (m *Manager) cancelLaneWork(acct accountKey, cancelRecovery, cancelRollback, cancelAll bool) {
	if !acct.valid() {
		return
	}
	m.mu.Lock()
	m.cancelLaneLocked(m.lanes[acct], nil, cancelRecovery, cancelRollback, cancelAll)
	m.mu.Unlock()
}

// cancelConnRecovery cancels the registered per-connection recovery loop
// (including backoff sleeps) on sc without affecting sibling connections.
func (m *Manager) cancelConnRecovery(sc *sharedConn) {
	if sc == nil {
		return
	}
	sc.mu.Lock()
	cancel := sc.recoveryCancel
	sc.recoveryCancel = nil
	sc.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// cancelConnWork cancels sc's registered recovery (if cancelRecovery) and any
// active recovery/rollback lane job running for sc.
func (m *Manager) cancelConnWork(sc *sharedConn, cancelRecovery, cancelRollback bool) {
	if sc == nil {
		return
	}
	if cancelRecovery {
		m.cancelConnRecovery(sc)
	}
	acct := sc.key.account()
	if !acct.valid() {
		return
	}
	m.mu.Lock()
	m.cancelLaneLocked(m.lanes[acct], sc, cancelRecovery, cancelRollback, false)
	m.mu.Unlock()
}

// cancelAccountRecoveriesLocked cancels per-connection recoveries matching acct.
// An invalid acct is a no-op so a host without a fingerprint never cancels other accounts.
// Caller holds m.mu.
func (m *Manager) cancelAccountRecoveriesLocked(acct accountKey) {
	if !acct.valid() {
		return
	}
	for k, sc := range m.conns {
		if sc != nil && k.account() == acct {
			m.cancelConnRecovery(sc)
		}
	}
}

// cancelAllRecoveriesLocked cancels per-connection recoveries across all accounts.
// Caller holds m.mu.
func (m *Manager) cancelAllRecoveriesLocked() {
	for _, sc := range m.conns {
		if sc != nil {
			m.cancelConnRecovery(sc)
		}
	}
}

// cancelHostConnIfLast cancels recovery/rollback for hostID's connection only
// when no other peer host remains attached to it (or to acct when detached).
func (m *Manager) cancelHostConnIfLast(hostID int64, acct accountKey, cancelRollback bool) accountKey {
	var cancelSC *sharedConn
	cancelAcctJob := false
	m.mu.Lock()
	if key, ok := m.hostConn[hostID]; ok {
		if !acct.valid() {
			acct = key.account()
		}
		if sc := m.conns[key]; sc != nil {
			sc.mu.Lock()
			if len(sc.hostRefs) <= 1 {
				cancelSC = sc
			}
			sc.mu.Unlock()
		}
	} else if acct.valid() {
		otherAttached := false
		for k, sc := range m.conns {
			if k.account() == acct && sc != nil {
				sc.mu.Lock()
				otherAttached = len(sc.hostRefs) > 0
				sc.mu.Unlock()
				if otherAttached {
					break
				}
			}
		}
		cancelAcctJob = !otherAttached
	}
	m.mu.Unlock()
	if cancelSC != nil {
		m.cancelConnWork(cancelSC, true, cancelRollback)
	} else if cancelAcctJob {
		m.cancelLaneWork(acct, true, cancelRollback, false)
	}
	return acct
}

// registerConnRecovery installs one cancellable recovery context on sc spanning
// both lane work and backoff sleeps without disturbing other connections.
func (m *Manager) registerConnRecovery(sc *sharedConn) (context.Context, uint64, context.CancelFunc) {
	if sc == nil || !sc.key.account().valid() {
		return nil, 0, nil
	}
	m.mu.Lock()
	if m.closed || m.closing.Load() || m.adminDisabled.Load() || m.conns[sc.key] != sc {
		m.mu.Unlock()
		return nil, 0, nil
	}
	sc.mu.Lock()
	prev := sc.recoveryCancel
	recCtx, cancel := context.WithCancel(m.baseCtx())
	sc.recoveryID++
	id := sc.recoveryID
	sc.recoveryCancel = cancel
	sc.mu.Unlock()
	m.mu.Unlock()
	if prev != nil {
		prev()
	}
	return recCtx, id, cancel
}

func (m *Manager) clearConnRecovery(sc *sharedConn, id uint64, cancel context.CancelFunc) {
	if sc != nil {
		sc.mu.Lock()
		if sc.recoveryID == id {
			sc.recoveryCancel = nil
		}
		sc.mu.Unlock()
	}
	if cancel != nil {
		cancel()
	}
}

func (m *Manager) setActiveLaneJob(acct accountKey, kind laneJobKind, sc *sharedConn, cancel context.CancelFunc) {
	if !acct.valid() {
		return
	}
	m.mu.Lock()
	if lane := m.lanes[acct]; lane != nil {
		lane.activeKind = kind
		if sc != nil {
			lane.activeSC = sc
		}
		if cancel != nil {
			lane.activeCancel = cancel
		}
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
	lane.activeSC = nil
	lane.activeCancel = jobCancel
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		lane.activeKind = laneJobNone
		lane.activeSC = nil
		lane.activeCancel = nil
		m.mu.Unlock()
		jobCancel()
		<-lane.ch
	}()
	return fn(jobCtx, &fx)
}
