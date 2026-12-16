package gw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
)

const (
	// adminDisableConcurrency bounds concurrent per-host admin disable/reconcile
	// workers launched in the background so SetAdminDisabled returns immediately
	// without overwhelming the gateway or remote hosts.
	adminDisableConcurrency = 4

	// pendingCleanupRetryCooldown rate-limits repeated background cleanup retries
	// for the same host on successive operations over an existing SSH connection.
	pendingCleanupRetryCooldown = 5 * time.Second
)

const (
	// PerfCompareMinEnabledAge is the minimum time corrald must be enabled
	// before showing measured before/after latency comparisons.
	PerfCompareMinEnabledAge = 24 * time.Hour

	// PerfCompareMinSamples is the minimum successful sample count required on
	// BOTH sides (before SSH and after corrald) for an operation to appear.
	PerfCompareMinSamples int64 = 20

	// PerfCompareBeforeDays limits "before enabling" SSH samples to the 30 days
	// preceding consent_at.
	PerfCompareBeforeDays = 30
)

// PerfCompareItem summarizes measured before-vs-after average latency for one
// operation on a host.
type PerfCompareItem struct {
	Op       string  `json:"op"` // "send", "card"
	AfterMs  float64 `json:"after_ms"`
	BeforeMs float64 `json:"before_ms"`
	AfterN   int64   `json:"after_n"`
	BeforeN  int64   `json:"before_n"`
}

// PerfCompareOps defines the deterministic display order of compared operations.
var PerfCompareOps = []string{"send", "card"}

// ComputePerfComparison computes before-vs-after latency comparisons from
// aggregated before (SSH) and after (corrald) totals.
func ComputePerfComparison(now time.Time, consentAt int64, before, after map[string]store.CorraldPerfTotal) []PerfCompareItem {
	if consentAt <= 0 {
		return nil
	}
	if now.Sub(time.Unix(consentAt, 0)) < PerfCompareMinEnabledAge {
		return nil
	}
	var out []PerfCompareItem
	for _, op := range PerfCompareOps {
		b := before[op]
		a := after[op]
		if b.Count < PerfCompareMinSamples || a.Count < PerfCompareMinSamples {
			continue
		}
		beforeMs := math.Round(float64(b.TotalUs)/float64(b.Count)/100.0) / 10.0
		afterMs := math.Round(float64(a.TotalUs)/float64(a.Count)/100.0) / 10.0
		out = append(out, PerfCompareItem{
			Op:       op,
			AfterMs:  afterMs,
			BeforeMs: beforeMs,
			AfterN:   a.Count,
			BeforeN:  b.Count,
		})
	}
	return out
}

// PerfCompareDateBounds returns the UTC YYYY-MM-DD bounds for before (SSH,
// [beforeMin, beforeMax], strictly before consentDay) and after (corrald,
// [afterMin, ""], strictly after consentDay). The enable day itself is excluded
// from both sides so post-enable SSH fallback traffic on consentDay never
// contaminates the "before" baseline and same-day corrald traffic is not mixed.
func PerfCompareDateBounds(consentAt int64) (beforeMin, beforeMax, afterMin string) {
	t := time.Unix(consentAt, 0).UTC()
	return t.AddDate(0, 0, -PerfCompareBeforeDays).Format("2006-01-02"),
		t.AddDate(0, 0, -1).Format("2006-01-02"),
		t.AddDate(0, 0, 1).Format("2006-01-02")
}

// AdminDisabled reports whether the administrator policy currently forbids corrald.
func (m *Manager) AdminDisabled() bool {
	if m == nil {
		return false
	}
	return m.adminDisabled.Load()
}

// SetAdminDisabled updates the administrator policy at runtime and returns
// immediately; per-host shutdown/cleanup runs asynchronously with bounded
// concurrency (adminDisableConcurrency = 4). Same-value updates are idempotent
// so repeated "disable" requests never invalidate in-flight cleanup workers.
func (m *Manager) SetAdminDisabled(ctx context.Context, disabled bool) {
	if m == nil {
		return
	}
	if !disabled {
		m.policyMu.Lock()
		if !m.adminDisabled.Load() {
			m.policyMu.Unlock()
			return
		}
		gen := m.policyGen.Add(1)
		m.adminDisabled.Store(false)
		m.mu.Lock()
		closed := m.closed
		launch := !closed && m.store != nil
		if launch {
			m.wg.Add(1)
		}
		m.mu.Unlock()
		m.policyMu.Unlock()

		if launch {
			go func() {
				defer m.wg.Done()
				m.reconcileRemovePendingOnAllow(gen)
			}()
		}
		return
	}

	// Acquire policyMu.Lock first so idempotency check, policyGen increment,
	// adminDisabled flip, and draining m.conns are atomic with respect to
	// in-flight attach/reconnect/rollback writes and duplicate SetAdminDisabled.
	m.policyMu.Lock()
	if m.adminDisabled.Load() {
		m.policyMu.Unlock()
		return
	}
	gen := m.policyGen.Add(1)
	m.adminDisabled.Store(true)

	m.mu.Lock()
	closed := m.closed
	for _, op := range m.opsByHost {
		if (op.kind == OpInstall || op.kind == OpUpdate) && op.cancel != nil {
			op.cancelled = true
			op.cancel()
		}
	}
	for _, op := range m.opsByAcct {
		if (op.kind == OpInstall || op.kind == OpUpdate) && op.cancel != nil {
			op.cancelled = true
			op.cancel()
		}
	}
	conns := make([]*sharedConn, 0, len(m.conns))
	var detachedHostIDs []int64
	for _, sc := range m.conns {
		conns = append(conns, sc)
	}
	for hid := range m.hostConn {
		detachedHostIDs = append(detachedHostIDs, hid)
	}
	m.conns = make(map[connKey]*sharedConn)
	m.hostConn = make(map[int64]connKey)
	if !closed && len(conns) > 0 {
		m.wg.Add(1)
	}
	m.mu.Unlock()
	m.policyMu.Unlock()

	if len(detachedHostIDs) > 0 {
		m.notifyCoverageChanged(detachedHostIDs)
	}
	if closed || len(conns) == 0 {
		return
	}

	go func() {
		defer m.wg.Done()
		bgCtx := m.bgCtx
		if bgCtx == nil {
			bgCtx = context.Background()
		}
		sem := make(chan struct{}, adminDisableConcurrency)
		var wg sync.WaitGroup
		for _, sc := range conns {
			sem <- struct{}{}
			wg.Add(1)
			go func(conn *sharedConn) {
				defer wg.Done()
				defer func() { <-sem }()
				m.enforceAdminDisableOnConn(bgCtx, conn, gen)
			}(sc)
		}
		wg.Wait()
	}()
}

func (m *Manager) isAdminDisableGen(gen uint64) bool {
	if gen == 0 {
		return m.AdminDisabled()
	}
	return m.AdminDisabled() && m.policyGen.Load() == gen
}

func (m *Manager) enforceAdminDisableOnConn(ctx context.Context, sc *sharedConn, gen uint64) {
	sc.mu.Lock()
	client := sc.client
	hello := sc.hello
	sshClient := sc.sshClient
	refs := make([]*hostRef, 0, len(sc.hostRefs))
	hostIDs := make([]int64, 0, len(sc.hostRefs))
	for hid, r := range sc.hostRefs {
		hostIDs = append(hostIDs, hid)
		if r != nil {
			cp := *r
			refs = append(refs, &cp)
		}
	}
	key := sc.key
	sc.mu.Unlock()

	defer func() {
		m.closeSharedConn(sc, false)
		if len(hostIDs) > 0 {
			m.notifyCoverageChanged(hostIDs)
		}
	}()

	if m.cfg.BeforeAdminDisableCheck != nil && len(hostIDs) > 0 {
		m.cfg.BeforeAdminDisableCheck(hostIDs[0])
	}

	if !m.isAdminDisableGen(gen) {
		return
	}

	exclusive := m.enforceAdminDisableOnClient(ctx, client, hello, refs, hostIDs, key.account(), gen, "")
	if !exclusive {
		return
	}
	if !m.isAdminDisableGen(gen) {
		return
	}

	// Close the daemon RPC stream before uninstalling so the daemon exits cleanly.
	if client != nil {
		_ = client.Close()
	}
	if !m.isAdminDisableGen(gen) {
		return
	}

	// Immediately borrow the existing SSH connection (sc.sshClient or pooled SSH
	// from m.ssh) and run host-side atomic sole-gateway uninstall under lock.
	m.tryImmediateAdminUninstall(ctx, key, refs, hostIDs, sshClient, gen, "")
}

// enforceAdminDisableOnClient atomically requests conditional shutdown on the
// daemon (ShutdownParams.OnlyIfSoleGateway) ONLY after confirming the daemon
// advertises proto.FeatureConditionalShutdown in HelloResult.Features.
//
//   - Before every RPC and before every DB write (under policyMu.RLock), re-verifies
//     m.isAdminDisableGen(gen) so an obsolete disable worker superseded by a
//     subsequent "re-allow" can never shut down a new connection or overwrite DB state.
//   - Old daemons without FeatureConditionalShutdown: never sent unconditional
//     Shutdown; marked stopped (files preserved).
//   - Live Health/Hello failure: never falls back to cached health or unconditional
//     shutdown; leaves daemon running and marks stopped.
//   - Conditional Shutdown transport/timeout error (response lost): treated as
//     outcome unknown — marks remove_pending + markPendingCleanup so host-side
//     atomic retry resolves whether to clean up or preserve.
//   - Confirmed other gateway (Health.ConnectedGateways > 1 or ShutdownResult.OtherGateways):
//     marked stopped (files preserved).
//   - Confirmed sole gateway (atomic ShutdownConditional OK): daemon enters
//     shuttingDown (rejecting new Hello) and host is marked remove_pending.
func (m *Manager) enforceAdminDisableOnClient(ctx context.Context, client *Client, hello *proto.HelloResult, refs []*hostRef, hostIDs []int64, key accountKey, gen uint64, heldOpID string) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	writeIfActive := func(fn func()) bool {
		if m.store == nil {
			return true
		}
		m.policyMu.RLock()
		defer m.policyMu.RUnlock()
		if !m.isAdminDisableGen(gen) {
			return false
		}
		fn()
		return true
	}

	markCheckFailed := func() {
		if heldOpID != "" {
			// Item #3: When called from an in-flight install/update op (holding
			// heldOpID), never leave the host row in 'installing' with active_op_id
			// dangling (where outer defer would reset it to 'off') or drop retry:
			// record remove_pending and arm hasPendingCleanup.
			if writeIfActive(func() {
				_ = m.store.MarkCorraldHostsRemovePendingIfOp(context.Background(), hostIDs, key.Fingerprint, key.Username, heldOpID)
			}) {
				m.markPendingCleanup()
			}
			return
		}
		writeIfActive(func() {
			_ = m.store.MarkCorraldHostsStoppedIfOp(context.Background(), hostIDs, key.Fingerprint, key.Username, heldOpID)
		})
	}

	if !m.isAdminDisableGen(gen) {
		return false
	}
	if client == nil || client.Closed() || m.gatewayID == "" {
		markCheckFailed()
		return false
	}

	// Verify live daemon health first (never fall back to cached sc.health).
	hctx, hcancel := context.WithTimeout(ctx, 3*time.Second)
	h, herr := client.Health(hctx)
	hcancel()
	if !m.isAdminDisableGen(gen) {
		return false
	}
	if herr != nil || h == nil {
		markCheckFailed()
		return false
	}
	if h.ConnectedGateways > 1 {
		if writeIfActive(func() {
			_ = m.store.MarkCorraldHostsPreservedOtherGatewayIfOp(context.Background(), hostIDs, key.Fingerprint, key.Username, heldOpID)
		}) {
			m.refreshPendingCleanupFlag()
		}
		return false
	}

	// Verify daemon supports conditional shutdown via HelloResult.Features.
	// If hello was not cached yet, fetch it once without downgrading to
	// unconditional shutdown on older daemons.
	if hello == nil {
		if !m.isAdminDisableGen(gen) {
			return false
		}
		var ident proto.ClientIdentity
		if len(refs) > 0 {
			ident = proto.ClientIdentity{
				CorralUser: refs[0].CorralUser,
				HostID:     strconv.FormatInt(refs[0].HostID, 10),
			}
		}
		helloCtx, helloCancel := context.WithTimeout(ctx, 3*time.Second)
		freshHello, err := client.Hello(helloCtx, proto.HelloParams{
			Gateway:        m.gatewayID,
			GatewayVersion: m.gatewayVersion,
			ProtoMin:       m.protoMin,
			ProtoMax:       m.protoMax,
			Client:         ident,
		})
		helloCancel()
		if !m.isAdminDisableGen(gen) {
			return false
		}
		if err != nil || freshHello == nil {
			markCheckFailed()
			return false
		}
		hello = freshHello
	}
	if !hello.HasFeature(proto.FeatureConditionalShutdown) {
		// Older daemon cannot perform atomic sole-gateway shutdown: only
		// disconnect, mark stopped, and preserve files.
		if writeIfActive(func() {
			_ = m.store.MarkCorraldHostsPreservedOtherGatewayIfOp(context.Background(), hostIDs, key.Fingerprint, key.Username, heldOpID)
		}) {
			m.refreshPendingCleanupFlag()
		}
		return false
	}

	// Re-check policy generation right before sending conditional shutdown so an
	// obsolete worker superseded by a re-allow never sends ShutdownConditional.
	if !m.isAdminDisableGen(gen) {
		return false
	}

	// Atomically check exclusivity AND enter shuttingDown inside the daemon
	// under clientGateMu.
	sctx, scancel := context.WithTimeout(ctx, 3*time.Second)
	sres, serr := client.ShutdownConditional(sctx, "admin_disabled", m.gatewayID)
	scancel()
	if !m.isAdminDisableGen(gen) {
		return false
	}
	if serr != nil || sres == nil {
		// Response lost (EOF/disconnect/timeout): the daemon may have accepted
		// shutdown and exited before flushing the reply. Treat as unknown and
		// record remove_pending so host-side atomic sole-gateway retry finishes
		// cleanup (or preserves if another gateway is actually present).
		if writeIfActive(func() {
			_ = m.store.MarkCorraldHostsRemovePendingIfOp(context.Background(), hostIDs, key.Fingerprint, key.Username, heldOpID)
		}) {
			m.markPendingCleanup()
		}
		return false
	}
	if sres.OtherGateways || !sres.OK {
		if writeIfActive(func() {
			_ = m.store.MarkCorraldHostsPreservedOtherGatewayIfOp(context.Background(), hostIDs, key.Fingerprint, key.Username, heldOpID)
		}) {
			m.refreshPendingCleanupFlag()
		}
		return false
	}

	if !writeIfActive(func() {
		_ = m.store.MarkCorraldHostsRemovePendingIfOp(context.Background(), hostIDs, key.Fingerprint, key.Username, heldOpID)
	}) {
		return false
	}
	m.markPendingCleanup()
	return true
}

// acquireCleanupOpLock registers an exclusive per-account OpRemove operation
// lock so background cleanup never races with install, update, remove, or
// another cleanup on any host record sharing the same (fingerprint, sshUser).
func (m *Manager) acquireCleanupOpLock(hostID int64, acct accountKey) (*runningOp, bool) {
	opID := newHexID()
	rop := &runningOp{
		opID:   opID,
		hostID: hostID,
		acct:   acct,
		kind:   OpRemove,
		step:   "remove",
		done:   make(chan struct{}),
	}
	if err := m.registerRunningOp(rop); err != nil {
		return nil, false
	}
	return rop, true
}

func (m *Manager) releaseCleanupOpLock(rop *runningOp) {
	if rop == nil {
		return
	}
	close(rop.done)
	m.clearRunningOp(rop)
}

// tryImmediateAdminUninstall borrows an existing SSH connection (preferring
// scSSH, falling back to m.acquireMatchingSSH which reuses open terminal pool
// sessions first) and runs host-side atomic sole-gateway uninstall under the
// per-account operation lock. When heldOpID is non-empty, the caller already
// holds the account's runningOp lock and this function reuses it.
func (m *Manager) tryImmediateAdminUninstall(
	ctx context.Context,
	key connKey,
	refs []*hostRef,
	hostIDs []int64,
	scSSH *ssh.Client,
	gen uint64,
	heldOpID string,
) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !m.isAdminDisableGen(gen) {
		return
	}
	primaryHostID := int64(0)
	if len(hostIDs) > 0 {
		primaryHostID = hostIDs[0]
	}
	opID := heldOpID
	if heldOpID == "" {
		rop, ok := m.acquireCleanupOpLock(primaryHostID, key.account())
		if !ok {
			return
		}
		defer m.releaseCleanupOpLock(rop)
		opID = rop.opID
	}

	uctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	var (
		activeSSH *ssh.Client
		probe     *HostProbe
		release   func()
	)
	defer func() {
		if release != nil {
			release()
		}
	}()

	if scSSH != nil {
		if p, err := m.probeHost(uctx, scSSH); err == nil && p != nil {
			activeSSH = scSSH
			probe = p
		}
	}
	if activeSSH == nil && m.ssh != nil && len(refs) > 0 {
		if c, rel, err := m.acquireMatchingSSH(uctx, key, refs); err == nil && c != nil {
			release = rel
			if p, perr := m.probeHost(uctx, c); perr == nil && p != nil {
				activeSSH = c
				probe = p
			}
		}
	}
	if activeSSH == nil || probe == nil {
		// Transient SSH/probe failure: keep remove_pending for retry.
		return
	}
	if !m.isAdminDisableGen(gen) {
		return
	}

	// Re-check DB state/binding right before running host-side uninstall.
	if m.store != nil && primaryHostID > 0 {
		fresh, err := m.store.CorraldHostByID(uctx, primaryHostID)
		if err != nil || fresh.State == StateOff || !CheckBinding(toSnapshot(fresh), key.Fingerprint, key.Username, m.gatewayID) {
			return
		}
		if fresh.ActiveOpID != "" && fresh.ActiveOpID != heldOpID {
			return
		}
	}

	out := RunUninstallSoleGatewayWithRetry(uctx, activeSSH, m.Dist(), probe, opID, m.gatewayID, m.busyRetry, nil)
	m.applySoleGatewayUninstallOutcome(key.Fingerprint, key.Username, hostIDs, true, out, gen, heldOpID)
}

// applySoleGatewayUninstallOutcome updates DB state after host-side atomic
// sole-gateway uninstall, strictly distinguishing confirmed other_gateways /
// unsupported (marked stopped, files preserved) from transient failures
// (which preserve remove_pending for retry). When disableGen > 0, checks
// m.isAdminDisableGen(disableGen) under policyMu.RLock before writing DB.
func (m *Manager) applySoleGatewayUninstallOutcome(fp, sshUser string, hostIDs []int64, wasPending bool, out UninstallOutcome, disableGen uint64, heldOpID string) {
	m.applySoleGatewayUninstallOutcomeForInstance(fp, sshUser, hostIDs, wasPending, out, disableGen, heldOpID, "")
}

func (m *Manager) applySoleGatewayUninstallOutcomeForInstance(fp, sshUser string, hostIDs []int64, wasPending bool, out UninstallOutcome, disableGen uint64, heldOpID, instanceID string) {
	if m.store == nil {
		return
	}
	if disableGen > 0 {
		m.policyMu.RLock()
		if !m.isAdminDisableGen(disableGen) {
			m.policyMu.RUnlock()
			return
		}
		defer m.policyMu.RUnlock()
	}
	switch out.Result {
	case "removed":
		m.recordAccountRemoval(accountKey{Fingerprint: fp, Username: sshUser})
		m.resetHostsOffForInstance(fp, sshUser, hostIDs, heldOpID, instanceID)
	case "other_gateways", "unsupported":
		_ = m.store.MarkCorraldHostsPreservedOtherGatewayIfOp(context.Background(), hostIDs, fp, sshUser, heldOpID)
		m.refreshPendingCleanupFlag()
	default:
		// Transient/incomplete failure (pending, partial, stop_failed, busy):
		// keep remove_pending so subsequent connections or host uses retry.
		if wasPending {
			m.markPendingCleanup()
		} else {
			_ = m.store.MarkCorraldHostsRemovePendingIfOp(context.Background(), hostIDs, fp, sshUser, heldOpID)
			m.markPendingCleanup()
		}
	}
}

func (m *Manager) resetHostsOff(fp, sshUser string, hostIDs []int64, allowedOpID string) {
	m.resetHostsOffForInstance(fp, sshUser, hostIDs, allowedOpID, "")
}

func (m *Manager) resetHostsOffForInstance(fp, sshUser string, hostIDs []int64, allowedOpID, instanceID string) {
	if m.store == nil {
		return
	}
	ctx := context.Background()
	// Review #11: Reset ONLY hostIDs verified to belong to this instance (plus
	// any row explicitly owned by allowedOpID, or any remove_pending/removing
	// sibling row carrying the exact same verified non-empty instance_id),
	// never by shared pending_remove_account which collides across clones.
	_ = fp
	_ = sshUser
	if instanceID == "" {
		for _, hid := range hostIDs {
			if hid <= 0 {
				continue
			}
			if ch, err := m.store.CorraldHostByID(ctx, hid); err == nil && ch != nil && ch.InstanceID != "" {
				instanceID = ch.InstanceID
				break
			}
		}
	}
	_ = m.store.CorraldResetHostsIfIdle(ctx, hostIDs, allowedOpID, instanceID)
	m.refreshPendingCleanupFlag()
}

// markPendingCleanup atomically advances the pending-flag generation and marks
// hasPendingCleanup = true so a concurrent stale refresh cannot clear it.
func (m *Manager) markPendingCleanup() {
	if m == nil {
		return
	}
	m.pendingFlagMu.Lock()
	m.pendingFlagGen++
	m.hasPendingCleanup.Store(true)
	m.pendingFlagMu.Unlock()
}

// refreshPendingCleanupFlag queries SQLite and publishes the result ONLY if no
// newer markPendingCleanup() occurred while the query was in flight.
func (m *Manager) refreshPendingCleanupFlag() {
	if m == nil || m.store == nil {
		return
	}
	m.pendingFlagMu.Lock()
	gen := m.pendingFlagGen
	m.pendingFlagMu.Unlock()

	has, err := m.store.HasCorraldHostsInStates(context.Background(), StateRemovePending, StateRemoving)
	if err != nil {
		return
	}
	m.pendingFlagMu.Lock()
	if m.pendingFlagGen == gen {
		m.hasPendingCleanup.Store(has)
	}
	m.pendingFlagMu.Unlock()
}

// MaybeRetryPendingCleanup triggers a rate-limited background cleanup retry for
// hostID's account when any host is still in remove_pending/removing, reusing
// sshClient (or borrowing an open pooled SSH connection). Deduplication is
// scoped by (fingerprint, sshUser) account and acquires the per-account op lock.
func (m *Manager) MaybeRetryPendingCleanup(userID, hostID int64, corralUser string, sshClient *ssh.Client) {
	if m == nil || m.store == nil || hostID <= 0 || !m.hasPendingCleanup.Load() {
		return
	}

	// Resolve account key for account-level dedup (fallback to hostID if unknown).
	var acct accountKey
	if m.ssh != nil && userID > 0 {
		if u, fp, err := m.ssh.HostBinding(context.Background(), userID, hostID); err == nil && fp != "" && u != "" {
			acct = accountKey{Fingerprint: fp, Username: u}
		}
	}

	now := time.Now()
	m.pendingRetryMu.Lock()
	if acct.valid() {
		if m.pendingRetryAcctActive[acct] || (!m.pendingRetryAcctAt[acct].IsZero() && now.Sub(m.pendingRetryAcctAt[acct]) < pendingCleanupRetryCooldown) {
			m.pendingRetryMu.Unlock()
			return
		}
		m.pendingRetryAcctActive[acct] = true
		m.pendingRetryAcctAt[acct] = now
	} else {
		if m.pendingRetryActive[hostID] || (!m.pendingRetryAt[hostID].IsZero() && now.Sub(m.pendingRetryAt[hostID]) < pendingCleanupRetryCooldown) {
			m.pendingRetryMu.Unlock()
			return
		}
		m.pendingRetryActive[hostID] = true
		m.pendingRetryAt[hostID] = now
	}
	m.pendingRetryMu.Unlock()

	clearDedup := func() {
		m.pendingRetryMu.Lock()
		if acct.valid() {
			delete(m.pendingRetryAcctActive, acct)
		} else {
			delete(m.pendingRetryActive, hostID)
		}
		m.pendingRetryMu.Unlock()
	}

	m.policyMu.RLock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.policyMu.RUnlock()
		clearDedup()
		return
	}
	m.wg.Add(1)
	m.mu.Unlock()
	m.policyMu.RUnlock()

	go func() {
		defer m.wg.Done()
		defer clearDedup()

		baseCtx := m.bgCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		ctx, cancel := context.WithTimeout(baseCtx, 25*time.Second)
		defer cancel()

		ch, err := m.store.CorraldHostByID(ctx, hostID)
		if err != nil {
			return
		}
		if ch.State != StateRemovePending && ch.State != StateRemoving {
			m.refreshPendingCleanupFlag()
			return
		}

		var fp, sshUser string
		if m.ssh != nil && userID > 0 {
			sshUser, fp, _ = m.ssh.HostBinding(ctx, userID, hostID)
		}
		if fp == "" {
			fp = ch.BoundFingerprint
		}
		if sshUser == "" {
			sshUser = ch.BoundUsername
		}
		if !m.pendingRemoveMatchesBinding(ch, fp, sshUser) {
			m.dropPendingRemoveOnBindingChange(ctx, hostID, ch)
			return
		}
		key := accountKey{Fingerprint: fp, Username: sshUser}
		rop, ok := m.acquireCleanupOpLock(hostID, key)
		if !ok {
			return
		}
		defer m.releaseCleanupOpLock(rop)

		if m.cfg.BeforePendingCleanupSSH != nil {
			m.cfg.BeforePendingCleanupSSH(hostID)
		}

		activeSSH := sshClient
		var release func()
		if activeSSH == nil && m.ssh != nil && userID > 0 {
			c, rel, gotFP, gotUser, aerr := m.ssh.AcquireSSH(ctx, userID, hostID)
			if aerr != nil || c == nil {
				return
			}
			if (gotFP != "" && fp != "" && gotFP != fp) || (gotUser != "" && sshUser != "" && gotUser != sshUser) {
				if rel != nil {
					rel()
				}
				return
			}
			activeSSH = c
			release = rel
		}
		if release != nil {
			defer release()
		}
		if activeSSH == nil {
			return
		}
		if corralUser == "" && m.ssh != nil && userID > 0 {
			corralUser = m.ssh.UserLabel(ctx, userID)
		}
		m.runSafeCleanupLocked(ctx, userID, hostID, corralUser, fp, sshUser, activeSSH, rop.opID, true, 0, "")
	}()
}

// reconcileRemovePendingOnAllow runs in the background (concurrency cap 4)
// after the administrator switches the policy back to "allowed": each
// remove_pending/removing host acquires the per-account op lock and re-reads
// DB state before touching SSH so a newly re-enabled installation is never
// disrupted. Never auto-reinstalls.
func (m *Manager) reconcileRemovePendingOnAllow(gen uint64) {
	if m == nil || m.store == nil || m.ssh == nil {
		return
	}
	baseCtx := m.bgCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	items, err := m.store.ListCorraldHostsByStates(baseCtx, StateRemovePending, StateRemoving)
	if err != nil || len(items) == 0 {
		m.refreshPendingCleanupFlag()
		return
	}

	// Deduplicate by account so multiple host records for the same account do
	// not contend needlessly.
	seenAcct := make(map[accountKey]struct{})
	var unique []store.CorraldHostWithOwner
	for _, it := range items {
		k := accountKey{Fingerprint: it.Host.BoundFingerprint, Username: it.Host.BoundUsername}
		if k.valid() {
			if _, dup := seenAcct[k]; dup {
				continue
			}
			seenAcct[k] = struct{}{}
		}
		unique = append(unique, it)
	}

	sem := make(chan struct{}, adminDisableConcurrency)
	var wg sync.WaitGroup
	for _, item := range unique {
		if m.AdminDisabled() || m.policyGen.Load() != gen {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(it store.CorraldHostWithOwner) {
			defer wg.Done()
			defer func() { <-sem }()
			if m.AdminDisabled() || m.policyGen.Load() != gen {
				return
			}
			ctx, cancel := context.WithTimeout(baseCtx, 25*time.Second)
			defer cancel()

			sshUser, fp, _ := m.ssh.HostBinding(ctx, it.OwnerID, it.HostID)
			if fp == "" {
				fp = it.Host.BoundFingerprint
			}
			if sshUser == "" {
				sshUser = it.Host.BoundUsername
			}
			key := accountKey{Fingerprint: fp, Username: sshUser}
			rop, ok := m.acquireCleanupOpLock(it.HostID, key)
			if !ok {
				return
			}
			defer m.releaseCleanupOpLock(rop)

			if m.cfg.BeforePendingCleanupSSH != nil {
				m.cfg.BeforePendingCleanupSSH(it.HostID)
			}

			// Re-verify fresh DB state BEFORE dialing SSH.
			fresh, ferr := m.store.CorraldHostByID(ctx, it.HostID)
			if ferr != nil || (fresh.State != StateRemovePending && fresh.State != StateRemoving) {
				return
			}
			if !m.pendingRemoveMatchesBinding(fresh, fp, sshUser) {
				m.dropPendingRemoveOnBindingChange(ctx, it.HostID, fresh)
				return
			}

			c, rel, gotFP, gotUser, aerr := m.ssh.AcquireSSH(ctx, it.OwnerID, it.HostID)
			if aerr != nil || c == nil {
				return
			}
			defer func() {
				if rel != nil {
					rel()
				}
			}()
			if (gotFP != "" && fp != "" && gotFP != fp) || (gotUser != "" && sshUser != "" && gotUser != sshUser) {
				return
			}
			if m.AdminDisabled() || m.policyGen.Load() != gen {
				return
			}
			m.runSafeCleanupLocked(ctx, it.OwnerID, it.HostID, it.CorralUser, fp, sshUser, c, rop.opID, true, gen, "")
		}(item)
	}
	wg.Wait()
	m.refreshPendingCleanupFlag()
}

// handleAdminDisabledOnConnect enforces safe host-side sole-gateway cleanup
// when an SSH connection arrives while corrald is disabled (or for a host
// remaining in remove_pending/removing). It acquires the per-account op lock
// and delegates to runSafeCleanupLocked.
func (m *Manager) handleAdminDisabledOnConnect(
	ctx context.Context,
	userID, hostID int64,
	corralUser, fp, sshUser string,
	sshClient *ssh.Client,
	ch *store.CorraldHost,
) {
	if m == nil || sshClient == nil || ch == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := accountKey{Fingerprint: fp, Username: sshUser}
	rop, ok := m.acquireCleanupOpLock(hostID, key)
	if !ok {
		return
	}
	defer m.releaseCleanupOpLock(rop)

	requirePending := !m.AdminDisabled()
	m.runSafeCleanupLocked(ctx, userID, hostID, corralUser, fp, sshUser, sshClient, rop.opID, requirePending, 0, "")
}

// handleAdminDisabledWhileHoldingOp enforces safe host-side sole-gateway
// cleanup when admin-disable fires mid-operation (e.g. inside runInstallWithSSH
// or attachAndHello while the caller ALREADY holds the account's runningOp lock).
// Reusing heldOpID avoids deadlocking/skipping on acquireCleanupOpLock and
// guarantees the host is either cleaned to off, preserved as stopped, or
// reliably marked remove_pending + hasPendingCleanup for retry.
func (m *Manager) handleAdminDisabledWhileHoldingOp(
	ctx context.Context,
	userID, hostID int64,
	corralUser, fp, sshUser string,
	sshClient *ssh.Client,
	ch *store.CorraldHost,
	heldOpID string,
) {
	if m == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if sshClient == nil || ch == nil {
		if m.store != nil {
			_ = m.store.MarkCorraldHostsRemovePendingIfOp(context.Background(), []int64{hostID}, fp, sshUser, heldOpID)
			m.markPendingCleanup()
		}
		return
	}
	opID := heldOpID
	if opID == "" {
		opID = newHexID()
	}
	m.runSafeCleanupLocked(ctx, userID, hostID, corralUser, fp, sshUser, sshClient, opID, false, 0, heldOpID)
}

func pendingRemoveTarget(ch *store.CorraldHost) string {
	if ch == nil {
		return ""
	}
	if ch.PendingRemoveAccount != "" {
		return ch.PendingRemoveAccount
	}
	return store.CorraldAccountKey(ch.BoundFingerprint, ch.BoundUsername)
}

// pendingRemoveMatchesBinding reports whether (fp, sshUser) is the exact
// machine/account that ch's pending removal targets AND matches ch's binding.
func (m *Manager) pendingRemoveMatchesBinding(ch *store.CorraldHost, fp, sshUser string) bool {
	if ch == nil || fp == "" || sshUser == "" {
		return false
	}
	curAcct := store.CorraldAccountKey(fp, sshUser)
	if target := pendingRemoveTarget(ch); target != "" && target != curAcct {
		return false
	}
	if ch.BoundFingerprint != "" || ch.BoundUsername != "" || ch.BoundGateway != "" {
		if !CheckBinding(toSnapshot(ch), fp, sshUser, m.gatewayID) {
			return false
		}
	}
	return true
}

// dropPendingRemoveOnBindingChange abandons a pending removal for hostID ONLY
// (leaving peer host rows targeting the old machine intact) when hostID now
// points to another machine/account, recording a leftover notice in last_error.
func (m *Manager) dropPendingRemoveOnBindingChange(ctx context.Context, hostID int64, ch *store.CorraldHost) bool {
	if m == nil || m.store == nil || hostID <= 0 || ch == nil {
		return false
	}
	notice := encodeLastError(&OpFailure{
		Code:   "pending_remove_abandoned",
		Detail: "host binding changed before previous machine cleanup finished; old host may still have corrald files",
	})
	dropped, err := m.store.DropPendingCorraldRemoveOnBindingChange(ctx, hostID, ch.PendingRemoveAccount, notice)
	if err == nil && dropped {
		m.detachHost(hostID)
		m.refreshPendingCleanupFlag()
		return true
	}
	return false
}

// runSafeCleanupLocked executes the host-side atomic sole-gateway uninstall
// flow while the caller holds the per-account runningOp lock.
//
// Before any destructive action (including detaching a shared connection), it
// re-reads the host row from SQLite and verifies:
//   - binding and pending_remove_account still match (fp, sshUser, m.gatewayID),
//   - if requirePending is true, DB state is STILL remove_pending/removing
//     (so a concurrent explicit reinstall is never touched!),
//   - if allowGen > 0, policyGen has not moved and admin has not re-disabled,
//   - no other live operation owns active_op_id.
func (m *Manager) runSafeCleanupLocked(
	ctx context.Context,
	userID, hostID int64,
	corralUser, fp, sshUser string,
	sshClient *ssh.Client,
	opID string,
	requirePending bool,
	allowGen uint64,
	heldOpID string,
) {
	if m == nil || sshClient == nil || m.store == nil {
		return
	}
	fresh, err := m.store.CorraldHostByID(ctx, hostID)
	if err != nil {
		return
	}
	if fresh.State == StateOff {
		m.refreshPendingCleanupFlag()
		return
	}
	if requirePending && fresh.State != StateRemovePending && fresh.State != StateRemoving {
		return
	}
	if !requirePending && !m.AdminDisabled() {
		return
	}
	if allowGen > 0 && (m.AdminDisabled() || m.policyGen.Load() != allowGen) {
		return
	}
	if fresh.State == StateRemovePending || fresh.State == StateRemoving {
		if !m.pendingRemoveMatchesBinding(fresh, fp, sshUser) {
			m.dropPendingRemoveOnBindingChange(ctx, hostID, fresh)
			return
		}
	} else if !CheckBinding(toSnapshot(fresh), fp, sshUser, m.gatewayID) {
		return
	}
	if fresh.ActiveOpID != "" && fresh.ActiveOpID != heldOpID {
		return
	}

	wasPending := fresh.State == StateRemovePending || fresh.State == StateRemoving

	// Detach any lingering gateway connection for this host before uninstalling
	// (only AFTER confirming state is still eligible for cleanup!).
	sc := m.sharedConnForHost(hostID, fp, sshUser)
	groupHostIDs := m.sharedGroupHostIDs(sc, hostID)
	if sc != nil {
		m.mu.Lock()
		if m.conns[sc.key] == sc {
			delete(m.conns, sc.key)
		}
		delete(m.hostConn, hostID)
		m.mu.Unlock()
		m.closeSharedConn(sc, false)
	} else {
		m.detachHost(hostID)
	}

	probe, perr := m.probeHost(ctx, sshClient)
	if perr != nil || probe == nil {
		// Transient probe failure: keep remove_pending if already pending;
		// otherwise mark remove_pending so future connections/uses retry safely.
		if !wasPending {
			_ = m.store.MarkCorraldHostsRemovePendingIfOp(context.Background(), groupHostIDs, fp, sshUser, heldOpID)
		}
		m.markPendingCleanup()
		return
	}

	// Capture the live host's verified instance identity BEFORE uninstall removes
	// instance-token so sibling remove_pending rows for this exact OS/daemon
	// instance can be cleared without affecting independent clones (Review #11).
	liveInstanceID := fresh.InstanceID
	if liveInstanceID == "" && probe.StateDir != "" {
		if tok := m.readInstanceToken(ctx, sshClient, probe.StateDir); tok != "" {
			liveInstanceID = computeInstanceID(tok, m.hostBootID(ctx, sshClient, nil))
		}
	}

	files := ReadHostStateFiles(ctx, sshClient, probe, "")
	// Fix11 Item #6: Count clients.json and any corrald-owned state/lib file so
	// hosts with leftover clients.json/locks still go through recovery instead
	// of flipping straight to off.
	hasOnHost := probe.HasAnyOwnedFiles() || files.Install != nil || files.Meta != nil || len(files.Clients) > 0
	if !hasOnHost {
		m.resetHostsOffForInstance(fp, sshUser, groupHostIDs, heldOpID, liveInstanceID)
		return
	}

	// Host-side atomic sole-gateway uninstall under .corrald-shared.lock ->
	// op.lock -> corrald.lock. Refuses without modifying files if another
	// gateway is connected/registered or if the host binary/daemon is too old.
	out := RunUninstallSoleGatewayWithRetry(ctx, sshClient, m.Dist(), probe, opID, m.gatewayID, m.busyRetry, nil)
	m.applySoleGatewayUninstallOutcomeForInstance(fp, sshUser, groupHostIDs, wasPending, out, 0, heldOpID, liveInstanceID)
}

// Changelog returns the filtered release notes for userID, showing the current
// version and any versions released after the user's last viewed changelog
// version (omitting versions with no notes).
func (m *Manager) Changelog(ctx context.Context, userID int64, currentVersion string) (curVer string, curRel int64, entries []proto.ChangelogEntry, err error) {
	dist := m.Dist()
	if dist == nil {
		return "", 0, nil, ErrUnavailable
	}
	curVer = strings.TrimSpace(currentVersion)
	if curVer == "" {
		curVer = dist.Version
	}
	curRel = dist.Release

	all := dist.Changelog
	if len(all) == 0 {
		all = proto.Changelog()
	}

	lastSeen := ""
	if m.store != nil && userID > 0 {
		seen, serr := m.store.GetCorraldChangelogSeen(ctx, userID)
		if serr != nil {
			return "", 0, nil, serr
		}
		if seen != nil {
			lastSeen = seen.LastVersion
		}
	}
	return curVer, curRel, proto.FilterChangelog(all, curVer, lastSeen), nil
}

// SetScopeCallbacks registers optional callbacks fired when a host's corrald
// scope is automatically extended (low-risk growth) or requires explicit user
// consent (high-risk growth).
func (m *Manager) SetScopeCallbacks(
	onAutoExtended func(userID, hostID int64, hostName, fromVer, toVer, manifestHash string, added []string),
	onConsentNeeded func(userID, hostID int64, hostName, targetVer, manifestHash string, added []string),
) {
	m.watchCbMu.Lock()
	m.onScopeAutoExtended = onAutoExtended
	m.onScopeConsentNeeded = onConsentNeeded
	m.watchCbMu.Unlock()
}

// sharedGroupHostIDs returns the sorted host IDs verified to share the same
// daemon instance as sc (same fingerprint, SSH login, and verified runtime
// instance token). Cloned machines with different or unverified instance tokens
// are never merged. When sc is nil or isolated, returns only [primaryHostID].
func (m *Manager) sharedGroupHostIDs(sc *sharedConn, primaryHostID int64) []int64 {
	if sc == nil && primaryHostID > 0 {
		sc = m.sharedConnForHost(primaryHostID, "", "")
	}
	if sc == nil || !sc.key.shareable() {
		if primaryHostID > 0 {
			return []int64{primaryHostID}
		}
		return nil
	}
	sc.mu.Lock()
	tok := sc.instanceToken
	sc.mu.Unlock()
	if tok == "" {
		if primaryHostID > 0 {
			return []int64{primaryHostID}
		}
		return nil
	}
	ids := m.connHostIDs(sc)
	if primaryHostID > 0 && !slices.Contains(ids, primaryHostID) {
		ids = append(ids, primaryHostID)
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	}
	return ids
}

type scopeConsentSource int

const (
	scopeSourceNone scopeConsentSource = iota
	scopeSourceLive
	scopeSourceColdInstalled
	scopeSourceDist
)

type coldStartPending struct {
	Version          string
	Release          int64
	Manifest         proto.Manifest
	ManifestHash     string
	BoundFingerprint string
	BoundUsername    string
	BoundGateway     string
}

type hostScopeConsent struct {
	Source           scopeConsentSource
	TargetVersion    string
	TargetRelease    int64
	TargetManifest   proto.Manifest
	ManifestHash     string
	BaseManifestHash string
	Added            []string
	ConsentedJSON    string
}

func (m *Manager) setColdStartPending(hostID int64, p *coldStartPending) {
	if m == nil || hostID <= 0 {
		return
	}
	m.mu.Lock()
	if m.pendingColdStart == nil {
		m.pendingColdStart = make(map[int64]*coldStartPending)
	}
	if p == nil {
		delete(m.pendingColdStart, hostID)
	} else {
		cp := *p
		m.pendingColdStart[hostID] = &cp
	}
	m.mu.Unlock()
}

func (m *Manager) getColdStartPending(hostID int64) *coldStartPending {
	if m == nil || hostID <= 0 {
		return nil
	}
	m.mu.Lock()
	p := m.pendingColdStart[hostID]
	var cp *coldStartPending
	if p != nil {
		c := *p
		cp = &c
	}
	m.mu.Unlock()
	return cp
}

// computeHostScopeConsentForArch computes the single authoritative high-risk
// scope consent delta and matching target manifest hash for a single host from
// its own consented manifest record, checking dist manifest binding against
// targetArch (or all arches when targetArch is empty). Never reuses another
// host's cached delta.
func (m *Manager) computeHostScopeConsentForArch(
	ch *store.CorraldHost,
	liveHello *proto.HelloResult,
	dist *Dist,
	extraFailed []int64,
	targetArch string,
) *hostScopeConsent {
	if ch == nil {
		return nil
	}
	consented, hasConsented := parseManifestJSON(ch.ManifestJSON)
	if !hasConsented {
		return nil
	}
	baseHash, err := proto.ManifestSHA256(consented)
	if err != nil || baseHash == "" {
		return nil
	}
	allFailed := mergeReleaseLists(ch.FailedReleases, extraFailed)

	// 1. Live daemon already running with unconsented high-risk scope growth.
	// Always pair the delta from liveHello.Manifest with liveHello's own hash
	// (never dist.ManifestHash), even when liveHello.Release < dist.Release.
	if liveHello != nil {
		if added := proto.ScopeGrew(consented, liveHello.Manifest); len(added) > 0 && !proto.AllScopeItemsLowRisk(added) {
			mh, err := proto.ManifestSHA256(liveHello.Manifest)
			if err == nil && mh != "" {
				return &hostScopeConsent{
					Source:           scopeSourceLive,
					TargetVersion:    liveHello.Version,
					TargetRelease:    liveHello.Release,
					TargetManifest:   liveHello.Manifest,
					ManifestHash:     mh,
					BaseManifestHash: baseHash,
					Added:            added,
					ConsentedJSON:    ch.ManifestJSON,
				}
			}
		}
	}

	// 2. Cold-start blocked on a newer installed binary from another gateway
	// whose manifest was inspected before starting it.
	if liveHello == nil {
		if cold := m.getColdStartPending(ch.HostID); cold != nil {
			if cold.BoundFingerprint == ch.BoundFingerprint &&
				cold.BoundUsername == ch.BoundUsername &&
				cold.BoundGateway == ch.BoundGateway &&
				!slices.Contains(allFailed, cold.Release) {
				if added := proto.ScopeGrew(consented, cold.Manifest); len(added) > 0 && !proto.AllScopeItemsLowRisk(added) {
					return &hostScopeConsent{
						Source:           scopeSourceColdInstalled,
						TargetVersion:    cold.Version,
						TargetRelease:    cold.Release,
						TargetManifest:   cold.Manifest,
						ManifestHash:     cold.ManifestHash,
						BaseManifestHash: baseHash,
						Added:            added,
						ConsentedJSON:    ch.ManifestJSON,
					}
				}
			}
			m.setColdStartPending(ch.HostID, nil)
		}
	}

	// 3. Gateway bundled Dist requires consent.
	if dist != nil {
		curRel := ch.Release
		curProto := proto.Protocol
		if liveHello != nil {
			curRel = liveHello.Release
			curProto = liveHello.Protocol
		}
		if curRel > 0 {
			dec := DecideUpdate(curRel, curProto, consented, dist.Release, dist.Manifest, allFailed, m.protoMin, m.protoMax)
			if dec.Action == UpdateAuto && !dist.ManifestVerifiedForArch(targetArch) {
				added := slices.Clone(dec.Added)
				if !slices.Contains(added, "manifest:unverified") {
					added = append(added, "manifest:unverified")
				}
				return &hostScopeConsent{
					Source:           scopeSourceDist,
					TargetVersion:    dist.Version,
					TargetRelease:    dist.Release,
					TargetManifest:   dist.Manifest,
					ManifestHash:     dist.ManifestHash,
					BaseManifestHash: baseHash,
					Added:            added,
					ConsentedJSON:    ch.ManifestJSON,
				}
			}
			if dec.Action == UpdateNeedConsent {
				return &hostScopeConsent{
					Source:           scopeSourceDist,
					TargetVersion:    dist.Version,
					TargetRelease:    dist.Release,
					TargetManifest:   dist.Manifest,
					ManifestHash:     dist.ManifestHash,
					BaseManifestHash: baseHash,
					Added:            dec.Added,
					ConsentedJSON:    ch.ManifestJSON,
				}
			}
		}
	}
	return nil
}

type hostConsentTarget struct {
	hostID int64
	added  []string
}

// checkGroupAutoUpdateAllowed verifies that targetManifest has NO high-risk
// scope growth for EVERY active host row sharing sc (by verified instance
// token). If any host in the group has a high-risk delta (or lacks a valid
// consented manifest), returns allowed=false along with the per-host high-risk
// deltas that need consent first.
func (m *Manager) checkGroupAutoUpdateAllowed(
	ctx context.Context,
	sc *sharedConn,
	primaryHostID int64,
	targetManifest proto.Manifest,
) (bool, []hostConsentTarget) {
	if m == nil || m.store == nil {
		return false, nil
	}
	hostIDs := m.sharedGroupHostIDs(sc, primaryHostID)
	if len(hostIDs) == 0 {
		return false, nil
	}
	allowed := true
	var blocked []hostConsentTarget
	for _, hid := range hostIDs {
		hch, err := m.store.CorraldHostByID(ctx, hid)
		if err != nil {
			continue
		}
		switch hch.State {
		case "", StateOff, StateRemoving, StateRemovePending, StateRebind:
			continue
		}
		consented, hasConsented := parseManifestJSON(hch.ManifestJSON)
		if !hasConsented {
			allowed = false
			continue
		}
		added := proto.ScopeGrew(consented, targetManifest)
		if len(added) > 0 && !proto.AllScopeItemsLowRisk(added) {
			allowed = false
			blocked = append(blocked, hostConsentTarget{
				hostID: hid,
				added:  added,
			})
		}
	}
	return allowed, blocked
}

// readBinaryManifest runs `<bin> manifest` over SSH (or ManifestOverride in
// tests) to inspect an installed corrald binary's manifest BEFORE starting it.
// Returns notInstalled=true only when the binary file is not executable on disk
// (in which case ServeCommand itself would fail with not_installed).
func (m *Manager) readBinaryManifest(ctx context.Context, sshClient *ssh.Client, binPath string) (mf proto.Manifest, notInstalled bool, err error) {
	if binPath == "" {
		return proto.Manifest{}, true, nil
	}
	if m != nil && m.cfg.ManifestOverride != nil {
		man, oerr := m.cfg.ManifestOverride(ctx, sshClient, binPath)
		if oerr != nil {
			if errors.Is(oerr, errManifestNotInstalled) {
				return proto.Manifest{}, true, nil
			}
			return proto.Manifest{}, false, oerr
		}
		return man, false, nil
	}
	if sshClient == nil {
		return proto.Manifest{}, false, ErrNotConnected
	}
	res, rerr := runSSH(ctx, sshClient, ManifestCommand(binPath), 64*1024, sshx.ExecOptions{})
	if rerr != nil {
		fields := ParseKeyValues(res.Out)
		if fields["error"] == "not_installed" {
			return proto.Manifest{}, true, nil
		}
		return proto.Manifest{}, false, fmt.Errorf("inspect manifest of %s: %w", binPath, rerr)
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(res.Out))), &mf); err != nil {
		return proto.Manifest{}, false, fmt.Errorf("parse manifest of %s: %w", binPath, err)
	}
	if mf.Schema <= 0 {
		return proto.Manifest{}, false, fmt.Errorf("invalid manifest schema from %s: %d", binPath, mf.Schema)
	}
	return mf, false, nil
}

var errManifestNotInstalled = errors.New("not_installed")

// checkColdStartCandidateScope inspects an installed binary's manifest BEFORE
// starting it on cold start and compares it against each host's consented
// permission record in the sharing group (never skipping based on observed
// release numbers). If any host has a high-risk delta, records
// pendingColdStart, notifies consent, and returns allowed=false so the caller
// does NOT start the binary.
func (m *Manager) checkColdStartCandidateScope(
	ctx context.Context,
	sshClient *ssh.Client,
	sc *sharedConn,
	hostID int64,
	fp, sshUser string,
	cand StartCandidate,
) (allowed bool, err error) {
	if m == nil || m.store == nil || cand.Path == "" || cand.Release <= 0 {
		return true, nil
	}
	hostIDs := m.sharedGroupHostIDs(sc, hostID)
	if len(hostIDs) == 0 {
		return true, nil
	}
	// Review #5: On cold start (sc == nil, e.g. after gateway+daemon restart),
	// no live sharing group is established yet. Check consented scope across
	// ALL enabled unattached host records matching (fp, sshUser) and machine ID
	// so an unconsented sibling record on the same host blocks cold start.
	if sc == nil && fp != "" && sshUser != "" {
		var primaryMID string
		if hostID > 0 {
			if primaryRow, perr := m.store.CorraldHostByID(ctx, hostID); perr == nil && primaryRow != nil {
				primaryMID = primaryRow.MachineID
			}
		}
		if peers, perr := m.store.CorraldPeersByBinding(ctx, fp, sshUser); perr == nil {
			for _, p := range peers {
				if slices.Contains(hostIDs, p.HostID) {
					continue
				}
				switch p.State {
				case "", StateOff, StateRemoving, StateRemovePending, StateRebind:
					continue
				}
				if m.isHostAttachedLive(p.HostID, fp, sshUser) {
					continue
				}
				ph, herr := m.store.CorraldHostByID(ctx, p.HostID)
				if herr != nil || ph == nil || !CheckBinding(toSnapshot(ph), fp, sshUser, m.gatewayID) {
					continue
				}
				if primaryMID != "" && ph.MachineID != "" && !strings.EqualFold(primaryMID, ph.MachineID) {
					continue
				}
				hostIDs = append(hostIDs, p.HostID)
			}
		}
	}
	type hostRow struct {
		hid       int64
		ch        *store.CorraldHost
		consented proto.Manifest
	}
	var rows []hostRow
	for _, hid := range hostIDs {
		hch, herr := m.store.CorraldHostByID(ctx, hid)
		if herr != nil {
			continue
		}
		switch hch.State {
		case "", StateOff, StateRemoving, StateRemovePending, StateRebind:
			continue
		}
		if fp != "" && sshUser != "" && !CheckBinding(toSnapshot(hch), fp, sshUser, m.gatewayID) {
			continue
		}
		consented, hasConsented := parseManifestJSON(hch.ManifestJSON)
		if !hasConsented {
			continue
		}
		rows = append(rows, hostRow{hid: hid, ch: hch, consented: consented})
	}
	if len(rows) == 0 {
		return true, nil
	}

	candManifest, notInstalled, rerr := m.readBinaryManifest(ctx, sshClient, cand.Path)
	if notInstalled {
		return true, nil
	}
	if rerr != nil {
		return false, rerr
	}
	candHash, herr := proto.ManifestSHA256(candManifest)
	if herr != nil {
		return false, herr
	}

	var blocked []hostConsentTarget
	for _, r := range rows {
		added := proto.ScopeGrew(r.consented, candManifest)
		if len(added) > 0 && !proto.AllScopeItemsLowRisk(added) {
			m.setColdStartPending(r.hid, &coldStartPending{
				Version:          cand.Version,
				Release:          cand.Release,
				Manifest:         candManifest,
				ManifestHash:     candHash,
				BoundFingerprint: r.ch.BoundFingerprint,
				BoundUsername:    r.ch.BoundUsername,
				BoundGateway:     r.ch.BoundGateway,
			})
			blocked = append(blocked, hostConsentTarget{hostID: r.hid, added: added})
		}
	}
	if len(blocked) > 0 {
		for _, b := range blocked {
			m.notifyScopeConsentNeededForHost(ctx, b.hostID, cand.Version, candHash, b.added)
		}
		return false, nil
	}
	for _, r := range rows {
		m.setColdStartPending(r.hid, nil)
	}
	return true, nil
}

// recordUpdateNotices creates pending update notices for every active
// non-paused host verified to share sc (by instance token), or only hostID
// when sc is nil/isolated.
func (m *Manager) recordUpdateNotices(sc *sharedConn, hostID int64, oldVer, newVer string, newRel int64, success bool, addedScope []string) {
	if m == nil || m.store == nil {
		return
	}
	hostIDs := m.sharedGroupHostIDs(sc, hostID)
	if len(hostIDs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	type pair struct {
		userID int64
		hostID int64
	}
	seen := make(map[pair]struct{})
	var notices []store.CorraldUpdateNotice
	now := time.Now().Unix()

	for _, hid := range hostIDs {
		ownerID, err := m.store.HostOwnerID(ctx, hid)
		if err != nil || ownerID <= 0 {
			continue
		}
		ch, cerr := m.store.CorraldHostByID(ctx, hid)
		if cerr != nil {
			continue
		}
		if ch.State == "" || ch.State == StateOff || ch.State == StateRemoving || ch.State == StateRemovePending || ch.State == StateRebind {
			continue
		}
		if slices.Contains(ch.PausedUsers, ownerID) {
			continue
		}
		p := pair{userID: ownerID, hostID: hid}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		notices = append(notices, store.CorraldUpdateNotice{
			UserID:     ownerID,
			HostID:     hid,
			OldVersion: oldVer,
			NewVersion: newVer,
			NewRelease: newRel,
			Success:    success,
			AddedScope: slices.Clone(addedScope),
			CreatedAt:  now,
		})
	}

	if len(notices) > 0 {
		_ = m.store.RecordCorraldUpdateNotices(ctx, notices)
	}
}

// postAutoScopeNotifyAndSyncPeers records the in-app update notice and fires
// push/webhook for primaryHostID (whose manifest+audit+history were ALREADY
// committed atomically in one transaction), and reviews every peer host
// verified to share sc (by instance token) against actualManifest:
//   - low-risk delta -> atomic union extend (manifest+audit+history) + notice + push
//   - high-risk delta -> per-host consent push (banner computed live from DB)
//   - no delta -> standard update notice (when includeStandardNotices is true)
func (m *Manager) postAutoScopeNotifyAndSyncPeers(
	sc *sharedConn,
	primaryHostID int64,
	fromVer, toVer string,
	toRel int64,
	actualManifest proto.Manifest,
	primaryAdded []string,
	includeStandardNotices bool,
) {
	if m == nil || m.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	actualHash, _ := proto.ManifestSHA256(actualManifest)

	m.watchCbMu.RLock()
	onAuto := m.onScopeAutoExtended
	onConsent := m.onScopeConsentNeeded
	m.watchCbMu.RUnlock()

	type pair struct {
		userID int64
		hostID int64
	}
	seen := make(map[pair]struct{})
	var notices []store.CorraldUpdateNotice
	now := time.Now().Unix()

	type notifyItem struct {
		userID   int64
		hostID   int64
		hostName string
		added    []string
		consent  bool
	}
	var toNotify []notifyItem

	// Primary host: manifest_json + audit + history were already committed atomically.
	if primaryHostID > 0 {
		if ownerID, hostName, err := m.store.HostMeta(ctx, primaryHostID); err == nil && ownerID > 0 {
			if ch, cerr := m.store.CorraldHostByID(ctx, primaryHostID); cerr == nil {
				if ch.State != StateOff && ch.State != StateRemoving && ch.State != StateRemovePending && ch.State != StateRebind && !slices.Contains(ch.PausedUsers, ownerID) {
					seen[pair{userID: ownerID, hostID: primaryHostID}] = struct{}{}
					if len(primaryAdded) > 0 {
						notices = append(notices, store.CorraldUpdateNotice{
							UserID:     ownerID,
							HostID:     primaryHostID,
							OldVersion: fromVer,
							NewVersion: toVer,
							NewRelease: toRel,
							Success:    true,
							AddedScope: slices.Clone(primaryAdded),
							CreatedAt:  now,
						})
						toNotify = append(toNotify, notifyItem{
							userID:   ownerID,
							hostID:   primaryHostID,
							hostName: hostName,
							added:    slices.Clone(primaryAdded),
						})
					} else if includeStandardNotices {
						notices = append(notices, store.CorraldUpdateNotice{
							UserID:     ownerID,
							HostID:     primaryHostID,
							OldVersion: fromVer,
							NewVersion: toVer,
							NewRelease: toRel,
							Success:    true,
							CreatedAt:  now,
						})
					}
				}
			}
		}
	}

	// Peer hosts verified to share sc (same fingerprint, login, and verified instance token).
	for _, hid := range m.sharedGroupHostIDs(sc, primaryHostID) {
		if hid == primaryHostID {
			continue
		}
		peerCH, cerr := m.store.CorraldHostByID(ctx, hid)
		if cerr != nil {
			continue
		}
		if peerCH.State == "" || peerCH.State == StateOff || peerCH.State == StateRemoving || peerCH.State == StateRemovePending || peerCH.State == StateRebind {
			continue
		}
		if sc != nil && !CheckBinding(toSnapshot(peerCH), sc.key.Fingerprint, sc.key.Username, m.gatewayID) {
			continue
		}
		ownerID, peerHostName, merr := m.store.HostMeta(ctx, hid)
		if merr != nil || ownerID <= 0 {
			continue
		}
		paused := slices.Contains(peerCH.PausedUsers, ownerID)
		key := pair{userID: ownerID, hostID: hid}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		peerFromVer := peerCH.Version
		if peerFromVer == "" {
			peerFromVer = fromVer
		}
		peerConsented, hasPeer := parseManifestJSON(peerCH.ManifestJSON)
		if !hasPeer {
			if includeStandardNotices && !paused {
				notices = append(notices, store.CorraldUpdateNotice{
					UserID:     ownerID,
					HostID:     hid,
					OldVersion: peerFromVer,
					NewVersion: toVer,
					NewRelease: toRel,
					Success:    true,
					CreatedAt:  now,
				})
			}
			continue
		}
		peerDiff := proto.ScopeGrew(peerConsented, actualManifest)
		if len(peerDiff) == 0 {
			if includeStandardNotices && !paused {
				notices = append(notices, store.CorraldUpdateNotice{
					UserID:     ownerID,
					HostID:     hid,
					OldVersion: peerFromVer,
					NewVersion: toVer,
					NewRelease: toRel,
					Success:    true,
					CreatedAt:  now,
				})
			}
			continue
		}
		if proto.AllScopeItemsLowRisk(peerDiff) {
			nextPeerManifest, actualPeerAdded := proto.ExtendManifestWithLowRisk(peerConsented, actualManifest)
			nextPeerBytes, merr := proto.MarshalManifest(nextPeerManifest)
			if merr != nil || len(actualPeerAdded) == 0 {
				continue
			}
			casOK, _ := m.store.ApplyCorraldAutoScopeExtension(ctx, store.CorraldAutoScopeExtendParams{
				HostID:               hid,
				HostName:             peerHostName,
				ExpectedManifestJSON: peerCH.ManifestJSON,
				NextManifestJSON:     string(nextPeerBytes),
				BoundFingerprint:     peerCH.BoundFingerprint,
				BoundUsername:        peerCH.BoundUsername,
				BoundGateway:         peerCH.BoundGateway,
				FromVersion:          peerFromVer,
				ToVersion:            toVer,
				Added:                actualPeerAdded,
			})
			if casOK {
				m.setColdStartPending(hid, nil)
				if !paused {
					notices = append(notices, store.CorraldUpdateNotice{
						UserID:     ownerID,
						HostID:     hid,
						OldVersion: peerFromVer,
						NewVersion: toVer,
						NewRelease: toRel,
						Success:    true,
						AddedScope: slices.Clone(actualPeerAdded),
						CreatedAt:  now,
					})
					toNotify = append(toNotify, notifyItem{
						userID:   ownerID,
						hostID:   hid,
						hostName: peerHostName,
						added:    slices.Clone(actualPeerAdded),
					})
				}
			}
		} else if !paused {
			toNotify = append(toNotify, notifyItem{
				userID:   ownerID,
				hostID:   hid,
				hostName: peerHostName,
				added:    slices.Clone(peerDiff),
				consent:  true,
			})
		}
	}

	if len(notices) > 0 {
		_ = m.store.RecordCorraldUpdateNotices(ctx, notices)
	}
	for _, item := range toNotify {
		if item.consent {
			if onConsent != nil {
				go onConsent(item.userID, item.hostID, item.hostName, toVer, actualHash, item.added)
			}
		} else if onAuto != nil {
			go onAuto(item.userID, item.hostID, item.hostName, fromVer, toVer, actualHash, item.added)
		}
	}
}

// notifyScopeConsentNeededForHost triggers the Web Push / webhook consent
// callback for one specific host using THAT host's own delta and target hash.
func (m *Manager) notifyScopeConsentNeededForHost(ctx context.Context, hostID int64, targetVer, manifestHash string, added []string) {
	if m == nil || m.store == nil || hostID <= 0 || targetVer == "" || len(added) == 0 {
		return
	}
	m.watchCbMu.RLock()
	cb := m.onScopeConsentNeeded
	m.watchCbMu.RUnlock()
	if cb == nil {
		return
	}
	ownerID, hostName, err := m.store.HostMeta(ctx, hostID)
	if err != nil || ownerID <= 0 {
		return
	}
	ch, cerr := m.store.CorraldHostByID(ctx, hostID)
	if cerr != nil {
		return
	}
	if ch.State == "" || ch.State == StateOff || ch.State == StateRemoving || ch.State == StateRemovePending || ch.State == StateRebind {
		return
	}
	if slices.Contains(ch.PausedUsers, ownerID) {
		return
	}
	addedCopy := slices.Clone(added)
	go cb(ownerID, hostID, hostName, targetVer, manifestHash, addedCopy)
}

// notifyScopeConsentNeededForGroup evaluates targetManifest against each host
// verified to share sc (by instance token) and dispatches a consent push only
// to hosts whose own delta against targetManifest is high-risk, carrying each
// host's own delta and targetManifest's hash.
func (m *Manager) notifyScopeConsentNeededForGroup(sc *sharedConn, primaryHostID int64, targetVer, manifestHash string, targetManifest proto.Manifest) {
	if m == nil || m.store == nil || targetVer == "" {
		return
	}
	if manifestHash == "" {
		manifestHash, _ = proto.ManifestSHA256(targetManifest)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, hid := range m.sharedGroupHostIDs(sc, primaryHostID) {
		ch, err := m.store.CorraldHostByID(ctx, hid)
		if err != nil {
			continue
		}
		if ch.State == "" || ch.State == StateOff || ch.State == StateRemoving || ch.State == StateRemovePending || ch.State == StateRebind {
			continue
		}
		consented, hasConsented := parseManifestJSON(ch.ManifestJSON)
		if !hasConsented {
			continue
		}
		added := proto.ScopeGrew(consented, targetManifest)
		if len(added) > 0 && !proto.AllScopeItemsLowRisk(added) {
			m.notifyScopeConsentNeededForHost(ctx, hid, targetVer, manifestHash, added)
		}
	}
}

// reviewRunningManifestAfterReconnect runs the same scope-growth review on
// daemon reconnects (e.g. after another gateway hot-updated the daemon and the
// daemon sent daemon.reconnect or reconnected after restart):
//   - low-risk growth -> atomic union extend (manifest+audit+history) + notice + push
//   - high-risk growth -> consent banner (via PendingScopeChanges/Status) + one push
func (m *Manager) reviewRunningManifestAfterReconnect(sc *sharedConn, hello *proto.HelloResult) {
	if m == nil || m.store == nil || sc == nil || hello == nil || m.AdminDisabled() {
		return
	}
	if m.cfg.BeforeManifestReview != nil {
		m.cfg.BeforeManifestReview(sc.key.Fingerprint, sc.key.Username, hello)
	}
	if m.cfg.AfterManifestReview != nil {
		defer m.cfg.AfterManifestReview(sc.key.Fingerprint, sc.key.Username, hello)
	}
	hostIDs := m.sharedGroupHostIDs(sc, 0)
	if len(hostIDs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	helloHash, _ := proto.ManifestSHA256(hello.Manifest)
	now := time.Now().Unix()

	m.watchCbMu.RLock()
	onAuto := m.onScopeAutoExtended
	onConsent := m.onScopeConsentNeeded
	m.watchCbMu.RUnlock()

	var notices []store.CorraldUpdateNotice
	type notifyItem struct {
		userID   int64
		hostID   int64
		hostName string
		fromVer  string
		added    []string
		consent  bool
	}
	var toNotify []notifyItem
	var evalHostID, evalOwnerID int64

	for _, hid := range hostIDs {
		ch, err := m.store.CorraldHostByID(ctx, hid)
		if err != nil {
			continue
		}
		if ch.ActiveOpID != "" {
			continue
		}
		switch ch.State {
		case "", StateOff, StateRemoving, StateRemovePending, StateRebind, StateInstalling, StateUpdating:
			continue
		}
		if !CheckBinding(toSnapshot(ch), sc.key.Fingerprint, sc.key.Username, m.gatewayID) {
			continue
		}

		fromVer := ch.Version
		if hello.Version != "" && hello.Release > 0 && (hello.Version != ch.Version || hello.Release != ch.Release) {
			_, _ = m.store.UpdateCorraldRunningIfIdle(
				ctx, hid, sc.key.Fingerprint, sc.key.Username, m.gatewayID,
				hello.Version, hello.Release, "", "", nil, now, false, nil,
			)
		}

		consented, hasConsented := parseManifestJSON(ch.ManifestJSON)
		if !hasConsented {
			continue
		}
		added := proto.ScopeGrew(consented, hello.Manifest)
		if len(added) == 0 {
			m.setColdStartPending(hid, nil)
			continue
		}

		ownerID, hostName, merr := m.store.HostMeta(ctx, hid)
		if merr != nil || ownerID <= 0 {
			continue
		}
		paused := slices.Contains(ch.PausedUsers, ownerID)

		if proto.AllScopeItemsLowRisk(added) {
			nextManifest, actualAdded := proto.ExtendManifestWithLowRisk(consented, hello.Manifest)
			nextBytes, merr := proto.MarshalManifest(nextManifest)
			if merr != nil || len(actualAdded) == 0 {
				continue
			}
			casOK, _ := m.store.ApplyCorraldAutoScopeExtension(ctx, store.CorraldAutoScopeExtendParams{
				HostID:               hid,
				HostName:             hostName,
				ExpectedManifestJSON: ch.ManifestJSON,
				NextManifestJSON:     string(nextBytes),
				BoundFingerprint:     ch.BoundFingerprint,
				BoundUsername:        ch.BoundUsername,
				BoundGateway:         ch.BoundGateway,
				FromVersion:          fromVer,
				ToVersion:            hello.Version,
				Added:                actualAdded,
			})
			if casOK {
				m.setColdStartPending(hid, nil)
				if !paused && evalHostID == 0 {
					evalHostID = hid
					evalOwnerID = ownerID
				}
				if !paused {
					notices = append(notices, store.CorraldUpdateNotice{
						UserID:     ownerID,
						HostID:     hid,
						OldVersion: fromVer,
						NewVersion: hello.Version,
						NewRelease: hello.Release,
						Success:    true,
						AddedScope: slices.Clone(actualAdded),
						CreatedAt:  now,
					})
					toNotify = append(toNotify, notifyItem{
						userID:   ownerID,
						hostID:   hid,
						hostName: hostName,
						fromVer:  fromVer,
						added:    slices.Clone(actualAdded),
					})
				}
			}
		} else if !paused {
			toNotify = append(toNotify, notifyItem{
				userID:   ownerID,
				hostID:   hid,
				hostName: hostName,
				added:    slices.Clone(added),
				consent:  true,
			})
		}
	}

	if len(notices) > 0 {
		_ = m.store.RecordCorraldUpdateNotices(ctx, notices)
	}
	for _, item := range toNotify {
		if item.consent {
			if onConsent != nil {
				go onConsent(item.userID, item.hostID, item.hostName, hello.Version, helloHash, item.added)
			}
		} else if onAuto != nil {
			go onAuto(item.userID, item.hostID, item.hostName, item.fromVer, hello.Version, helloHash, item.added)
		}
	}
	if evalHostID > 0 {
		corralUser := ""
		sc.mu.Lock()
		if ref := sc.hostRefs[evalHostID]; ref != nil {
			corralUser = ref.CorralUser
		}
		sc.mu.Unlock()
		m.reEvaluateGroupUpdateAfterConsent(evalOwnerID, evalHostID, corralUser, sc.key.Fingerprint, sc.key.Username)
	}
}

// PendingScopeChanges returns all hosts owned by userID that currently require
// explicit user consent for a high-risk corrald scope change, for display in
// the app-wide top banner. Each entry's delta and manifest_hash are computed
// strictly per host from the same (consented manifest, target manifest) pair.
func (m *Manager) PendingScopeChanges(ctx context.Context, userID int64) []PendingScopeChange {
	if m == nil || m.store == nil || userID <= 0 || m.AdminDisabled() {
		return nil
	}
	dist := m.Dist()
	if dist == nil {
		return nil
	}
	hosts, states, err := m.store.ListUserCorraldHosts(ctx, userID)
	if err != nil || len(hosts) == 0 {
		return nil
	}
	var out []PendingScopeChange
	for i := range hosts {
		h := hosts[i]
		ch := states[i]
		if h == nil || ch == nil {
			continue
		}
		snap := toSnapshot(ch)
		eff := EffectiveUserState(snap, userID)
		switch eff {
		case StateOff, StateInstalling, StateUpdating, StateRemoving, StateRemovePending, StateRebind, StateIncompatible, StatePaused:
			continue
		}

		fp := ch.BoundFingerprint
		sshUser := ch.BoundUsername
		if (fp == "" || sshUser == "") && m.ssh != nil {
			if u, f, berr := m.ssh.HostBinding(ctx, userID, h.ID); berr == nil {
				if fp == "" {
					fp = f
				}
				if sshUser == "" {
					sshUser = u
				}
			}
		}

		var liveHello *proto.HelloResult
		var scFailed []int64
		scArch := ""
		if sc := m.sharedConnForHost(h.ID, fp, sshUser); sc != nil {
			sc.mu.Lock()
			if sc.client != nil && !sc.client.Closed() && sc.hello != nil {
				cp := *sc.hello
				liveHello = &cp
			}
			scFailed = slices.Clone(sc.failedReleases)
			scArch = sc.arch
			sc.mu.Unlock()
		}

		pending := m.computeHostScopeConsentForArch(ch, liveHello, dist, scFailed, scArch)
		if pending == nil || len(pending.Added) == 0 {
			continue
		}
		targetVer := pending.TargetVersion
		if targetVer == "" {
			targetVer = dist.Version
		}
		canConsent := h.OwnerID == userID && !m.AdminDisabled() && Transition(snap, Event{Kind: EvUpdateStart}).Allowed && eff != StatePaused
		out = append(out, PendingScopeChange{
			HostID:           h.ID,
			HostName:         h.Name,
			TargetVersion:    targetVer,
			Added:            slices.Clone(pending.Added),
			ManifestHash:     pending.ManifestHash,
			BaseManifestHash: pending.BaseManifestHash,
			CanConsent:       canConsent,
		})
	}
	return out
}

func (m *Manager) computeStatusPerfComparison(ctx context.Context, hostID, consentAt int64) []PerfCompareItem {
	if hostID <= 0 || consentAt <= 0 {
		return nil
	}
	if m.cfg.PerfCompare != nil {
		return m.cfg.PerfCompare(ctx, hostID, consentAt)
	}
	if m.store == nil {
		return nil
	}
	now := time.Now()
	if now.Sub(time.Unix(consentAt, 0)) < PerfCompareMinEnabledAge {
		return nil
	}
	beforeMin, beforeMax, afterMin := PerfCompareDateBounds(consentAt)
	before, err := m.store.CorraldPerfDailyTotals(ctx, hostID, "ssh", beforeMin, beforeMax)
	if err != nil {
		return nil
	}
	after, err := m.store.CorraldPerfDailyTotals(ctx, hostID, "corrald", afterMin, "")
	if err != nil {
		return nil
	}
	return ComputePerfComparison(now, consentAt, before, after)
}
