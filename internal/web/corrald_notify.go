package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
)

// Corrald background notifications — partitioned from the terminal-session path.
//
// Design: partition, not cross-path deduplication.
//   - The terminal-session notification path (notify.go: onHerdrTransition,
//     alertWaiting, waitAlerts, bgAwait, endSessionAlerts) runs unchanged and
//     owns notifications whenever the user has ANY open terminal session on the
//     remote host account (SSH host-key fingerprint + login username, across all
//     host records belonging to that user).
//   - This corrald path runs ONLY when the user has NO open terminal session on
//     that host account at all. While any such session exists, corrald
//     agent.status events for (user, host account) are ignored and any prior
//     corrald notification state for that account is cleared. When the last
//     terminal session closes, this path resumes handling subsequent
//     agent.status events fresh (re-baselining from the next event, no replay).
//   - Accepted edge case: a transition occurring right at the instant a
//     terminal session opens or closes may be missed. This trade-off avoids
//     shared dedup tables, 5-second windows, and regressions on hosts without
//     corrald.

// hostAccountID uniquely identifies a remote login account independent of
// which host record in Corral's database points to it: SSH host-key
// fingerprint + login username (falling back to "host:<id>" when unpinned).
type hostAccountID struct {
	fingerprint string
	username    string
}

type serverIdentity struct {
	acct   hostAccountID
	socket string
}

// corraldAgentKey scopes all corrald notification state per user so two users
// monitoring the same remote account, socket, and pane are completely isolated.
type corraldAgentKey struct {
	userID int64
	acct   hostAccountID
	socket string
	paneID string
}

// agentAlertLabels builds the user-facing agent name (English & Chinese) and
// location subtitle ("<host> · <workspace> · <program>") matching
// onHerdrTransition.
func agentAlertLabels(hostName, workspace, paneLabel, paneAgent string) (agent, agentZh, where string) {
	prog, progZh := agentProgram(paneAgent)
	agent = strings.TrimSpace(paneLabel)
	if agent == "" && workspace != "~" {
		agent = strings.TrimSpace(workspace)
	}
	if agent == "" {
		agent = prog
	}
	agentZh = agent
	if agent == prog {
		agentZh = progZh
	}
	where = hostName
	if workspace != "" && workspace != "~" && workspace != agent {
		where += " · " + workspace
	}
	if agent != prog {
		where += " · " + prog
	}
	return agent, agentZh, where
}

// corraldAlertTag builds a deterministic, URL-safe notification tag
// ("herdr-<8hex>-<pane>", <= 32 chars in typical herdr pane naming so Web Push
// Topic preserves the pane id) scoped by (userID, hostAccountID, socket,
// paneID) so two users on the same remote account never share tags, host
// aliases of the same user share one tag, and newer alerts replace earlier ones
// on the device.
func corraldAlertTag(userID int64, acct hostAccountID, socket, paneID string) string {
	cleanPane := strings.ReplaceAll(paneID, ":", "-")
	sum := sha256.Sum256([]byte(
		strconv.FormatInt(userID, 10) + "\x00" +
			acct.fingerprint + "\x00" +
			acct.username + "\x00" +
			socket,
	))
	return "herdr-" + hex.EncodeToString(sum[:4]) + "-" + cleanPane
}

// Tunables for corrald-path bounds and Claude background-subagent re-checks
// (vars for deterministic tests).
var (
	corraldStateTTL          = 24 * time.Hour
	corraldStateMax          = 2048
	corraldWaitTTL           = 24 * time.Hour
	corraldWaitMax           = 2048
	corraldBgRecheckInterval = 10 * time.Second
	corraldBgRecheckMaxWait  = 30 * time.Minute
)

type corraldAgentState struct {
	status    string
	round     uint64
	lastTID   string
	lastSeq   int64
	bgCancel  chan struct{}
	updatedAt time.Time
}

type corraldWaitRecord struct {
	seq  uint64
	tag  string
	sent bool
	at   time.Time
}

type closedSessionLook struct {
	userID int64
	acct   hostAccountID
	socket string
	at     time.Time
}

// corraldNotifier owns all notification state for the corrald-only path
// (completely separate from the terminal-session waitAlerts table).
//
// Lock ordering: waitMu -> Notifier.mu -> mu.
//   - mu is a strict leaf lock read by agentsWaiting under Notifier.mu; it is
//     never held across Notifier.Send, store calls, or RPCs.
//   - waitMu serializes "needs you" send vs replacement for a corrald agent key
//     and is never acquired while holding mu or from agentsWaiting.
type corraldNotifier struct {
	mu       sync.Mutex
	agents   map[corraldAgentKey]*corraldAgentState
	hostAcct map[int64]hostAccountID      // hostID -> acct cache for leaf-lock badge count
	closed   map[string]closedSessionLook // recently closed herdr sessionID -> (user, acct, socket)

	waitMu  sync.Mutex
	waitSeq uint64
	waits   map[corraldAgentKey]*corraldWaitRecord
}

func stopBgLocked(st *corraldAgentState) {
	if st != nil && st.bgCancel != nil {
		close(st.bgCancel)
		st.bgCancel = nil
	}
}

func (c *corraldNotifier) pruneAgentsLocked(now time.Time) {
	if corraldStateTTL > 0 {
		for k, st := range c.agents {
			if !st.updatedAt.IsZero() && now.Sub(st.updatedAt) > corraldStateTTL {
				stopBgLocked(st)
				delete(c.agents, k)
			}
		}
	}
	if corraldStateMax > 0 && len(c.agents) > corraldStateMax {
		type item struct {
			k  corraldAgentKey
			at time.Time
		}
		items := make([]item, 0, len(c.agents))
		for k, st := range c.agents {
			items = append(items, item{k: k, at: st.updatedAt})
		}
		sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
		drop := len(items) - corraldStateMax
		for i := 0; i < drop; i++ {
			stopBgLocked(c.agents[items[i].k])
			delete(c.agents, items[i].k)
		}
	}
	for sid, cl := range c.closed {
		if now.Sub(cl.at) > lookTTL {
			delete(c.closed, sid)
		}
	}
}

func (c *corraldNotifier) pruneWaitsLocked(now time.Time) {
	if corraldWaitTTL > 0 {
		for k, w := range c.waits {
			if !w.at.IsZero() && now.Sub(w.at) > corraldWaitTTL {
				delete(c.waits, k)
			}
		}
	}
	if corraldWaitMax > 0 && len(c.waits) > corraldWaitMax {
		type item struct {
			k   corraldAgentKey
			at  time.Time
			seq uint64
		}
		items := make([]item, 0, len(c.waits))
		for k, w := range c.waits {
			items = append(items, item{k: k, at: w.at, seq: w.seq})
		}
		sort.Slice(items, func(i, j int) bool {
			if !items[i].at.Equal(items[j].at) {
				return items[i].at.Before(items[j].at)
			}
			return items[i].seq < items[j].seq
		})
		drop := len(items) - corraldWaitMax
		for i := 0; i < drop; i++ {
			delete(c.waits, items[i].k)
		}
	}
}

func (c *corraldNotifier) recordHostAccounts(hostIDs []int64, acct hostAccountID) {
	if acct.fingerprint == "" || len(hostIDs) == 0 {
		return
	}
	c.mu.Lock()
	if c.hostAcct == nil {
		c.hostAcct = make(map[int64]hostAccountID)
	}
	for _, hid := range hostIDs {
		if hid > 0 {
			c.hostAcct[hid] = acct
		}
	}
	c.mu.Unlock()
}

func (c *corraldNotifier) noteClosedSession(sessionID string, userID int64, acct hostAccountID, socket string) {
	if sessionID == "" || userID <= 0 || acct.fingerprint == "" || socket == "" {
		return
	}
	now := time.Now()
	c.mu.Lock()
	if c.closed == nil {
		c.closed = make(map[string]closedSessionLook)
	}
	if len(c.closed) > 256 {
		for sid, cl := range c.closed {
			if now.Sub(cl.at) > lookTTL {
				delete(c.closed, sid)
			}
		}
	}
	c.closed[sessionID] = closedSessionLook{userID: userID, acct: acct, socket: socket, at: now}
	c.mu.Unlock()
}

func (c *corraldNotifier) closedSessionsFor(userID int64, acct hostAccountID, socket string) []string {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for sid, cl := range c.closed {
		if now.Sub(cl.at) > lookTTL {
			delete(c.closed, sid)
			continue
		}
		if cl.userID == userID && cl.acct == acct && cl.socket == socket {
			out = append(out, sid)
		}
	}
	return out
}

// advance updates per-agent status/round on an incoming corrald event. Returns
// (prevStatus, round, ok); ok is false if the event is a stale or duplicate
// (terminalID, stateSeq) frame.
func (c *corraldNotifier) advance(key corraldAgentKey, to, tid string, seq int64) (prevStatus string, round uint64, ok bool) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.agents == nil {
		c.agents = make(map[corraldAgentKey]*corraldAgentState)
	}
	c.pruneAgentsLocked(now)

	st := c.agents[key]
	if st == nil {
		st = &corraldAgentState{}
		c.agents[key] = st
	}
	if tid != "" && seq > 0 {
		if st.lastTID == tid && seq <= st.lastSeq {
			return st.status, st.round, false
		}
		st.lastTID = tid
		st.lastSeq = seq
	}
	prevStatus = st.status
	stopBgLocked(st)
	st.status = to
	st.round++
	st.updatedAt = now
	return prevStatus, st.round, true
}

func (c *corraldNotifier) stillIn(key corraldAgentKey, round uint64, wantStatus string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.agents[key]
	return st != nil && st.round == round && st.status == wantStatus
}

func (c *corraldNotifier) sameRound(key corraldAgentKey, round uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.agents[key]
	return st != nil && st.round == round
}

// startBgRecheck registers a cancellable background-subagent re-check channel
// for (key, round) if the agent is still in (round, StatusDone).
func (c *corraldNotifier) startBgRecheck(key corraldAgentKey, round uint64) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.agents[key]
	if st == nil || st.round != round || st.status != herdr.StatusDone {
		return nil
	}
	stopBgLocked(st)
	ch := make(chan struct{})
	st.bgCancel = ch
	return ch
}

func (c *corraldNotifier) finishBgRecheck(key corraldAgentKey, ch chan struct{}) {
	c.mu.Lock()
	if st := c.agents[key]; st != nil && st.bgCancel == ch {
		st.bgCancel = nil
	}
	c.mu.Unlock()
}

// Wait-alert operations (strictly isolated per corraldAgentKey; never touch
// Server.waitAlerts).

func (c *corraldNotifier) beginWait(key corraldAgentKey, tag string) uint64 {
	now := time.Now()
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	if c.waits == nil {
		c.waits = make(map[corraldAgentKey]*corraldWaitRecord)
	}
	c.waitSeq++
	seq := c.waitSeq
	c.waits[key] = &corraldWaitRecord{seq: seq, tag: tag, at: now}
	c.pruneWaitsLocked(now)
	return seq
}

func (c *corraldNotifier) sendWait(key corraldAgentKey, seq uint64, sendNote func() bool) bool {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	w := c.waits[key]
	if w == nil || w.seq != seq || !sendNote() {
		return false
	}
	w.sent = true
	w.at = time.Now()
	c.pruneWaitsLocked(w.at)
	return true
}

func (c *corraldNotifier) endWait(key corraldAgentKey) (tag string, wasSent bool) {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	w := c.waits[key]
	delete(c.waits, key)
	if w == nil || !w.sent {
		return "", false
	}
	return w.tag, true
}

func (c *corraldNotifier) sendReplacement(key corraldAgentKey, sendNote func() bool) {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	if _, waitingAgain := c.waits[key]; !waitingAgain {
		sendNote()
	}
}

// Cleanup operations: lock mu then waitMu separately (never nested).

func (c *corraldNotifier) clearAccount(userID int64, acct hostAccountID) {
	if userID <= 0 || acct.fingerprint == "" {
		return
	}
	c.mu.Lock()
	for k, st := range c.agents {
		if k.userID == userID && k.acct == acct {
			stopBgLocked(st)
			delete(c.agents, k)
		}
	}
	c.mu.Unlock()

	c.waitMu.Lock()
	for k := range c.waits {
		if k.userID == userID && k.acct == acct {
			delete(c.waits, k)
		}
	}
	c.waitMu.Unlock()
}

func (c *corraldNotifier) dropUser(userID int64) {
	if userID <= 0 {
		return
	}
	c.mu.Lock()
	for k, st := range c.agents {
		if k.userID == userID {
			stopBgLocked(st)
			delete(c.agents, k)
		}
	}
	for sid, cl := range c.closed {
		if cl.userID == userID {
			delete(c.closed, sid)
		}
	}
	c.mu.Unlock()

	c.waitMu.Lock()
	for k := range c.waits {
		if k.userID == userID {
			delete(c.waits, k)
		}
	}
	c.waitMu.Unlock()
}

func (c *corraldNotifier) clearAll() {
	c.mu.Lock()
	for k, st := range c.agents {
		stopBgLocked(st)
		delete(c.agents, k)
	}
	c.closed = nil
	c.mu.Unlock()

	c.waitMu.Lock()
	c.waits = nil
	c.waitMu.Unlock()
}

func (c *corraldNotifier) countWaiting(userID int64, covered map[serverIdentity]bool, openHostIDs []int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var openAccts map[hostAccountID]bool
	if len(openHostIDs) > 0 && len(c.hostAcct) > 0 {
		openAccts = make(map[hostAccountID]bool, len(openHostIDs))
		for _, hid := range openHostIDs {
			if acct, ok := c.hostAcct[hid]; ok {
				openAccts[acct] = true
			}
		}
	}
	n := 0
	for k, st := range c.agents {
		if k.userID != userID || st.status != herdr.StatusBlocked {
			continue
		}
		if openAccts[k.acct] {
			continue
		}
		if k.socket != "" && covered[serverIdentity{acct: k.acct, socket: k.socket}] {
			continue
		}
		n++
	}
	return n
}

// Server integration ---------------------------------------------------------

func (s *Server) sendCorraldNotification(ctx context.Context, userID int64, note notify.Note) bool {
	if s.notifier == nil {
		return false
	}
	ok := s.notifier.Send(ctx, userID, note)
	if ok && s.onCorraldNotifySend != nil {
		s.onCorraldNotifySend(userID, note)
	}
	return ok
}

func (s *Server) reconcileCorraldWatchForUser(userID int64) {
	if s == nil || s.corrald == nil || userID <= 0 {
		return
	}
	s.corrald.ReconcileWatchForUser(userID)
}

// corraldAgentsWaiting returns the number of waiting ("blocked") agents tracked
// by the corrald-only path for userID, excluding any host account that has an
// open terminal session or any (account, socket) already covered by a live
// terminal herdr watcher snapshot. Leaf locks only.
func (s *Server) corraldAgentsWaiting(userID int64) int {
	covered := s.herdrSocks.watchedServersOf(userID)
	var openHostIDs []int64
	if s.terms != nil {
		for _, rs := range s.terms.RunningAll() {
			if rs.OwnerID == userID {
				openHostIDs = append(openHostIDs, rs.HostID)
			}
		}
	}
	return s.corraldNotify.countWaiting(userID, covered, openHostIDs)
}

// hostAccountOf resolves the canonical remote account identity
// (SSH host-key fingerprint + login username) for (userID, hostID).
func (s *Server) hostAccountOf(ctx context.Context, userID, hostID int64, h *store.Host) hostAccountID {
	username := ""
	if h != nil {
		username = h.Username
	}
	fp := ""
	if s != nil && s.store != nil && userID > 0 && hostID > 0 {
		if username == "" {
			if hr, err := s.store.Host(ctx, userID, hostID); err == nil && hr != nil {
				username = hr.Username
			}
		}
		if k, err := s.store.HostKey(ctx, userID, hostID); err == nil && k != nil && k.Fingerprint != "" {
			fp = k.Fingerprint
		}
		if fp == "" || username == "" {
			if ch, err := s.store.CorraldHostByID(ctx, hostID); err == nil && ch != nil {
				if fp == "" && ch.BoundFingerprint != "" {
					fp = ch.BoundFingerprint
				}
				if username == "" && ch.BoundUsername != "" {
					username = ch.BoundUsername
				}
			}
		}
	}
	if fp == "" {
		fp = "host:" + strconv.FormatInt(hostID, 10)
	}
	return hostAccountID{fingerprint: fp, username: username}
}

func (s *Server) accountFromHostUserRef(ref gw.HostUserRef) hostAccountID {
	if ref.Fingerprint != "" && ref.SSHUser != "" {
		return hostAccountID{fingerprint: ref.Fingerprint, username: ref.SSHUser}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.hostAccountOf(ctx, ref.UserID, ref.HostID, nil)
}

// hasOpenSessionForAccount reports whether userID currently has ANY running
// terminal session on the remote host account (SSH host-key fingerprint + login
// username), across all of userID's host records pointing to that account.
func (s *Server) hasOpenSessionForAccount(ctx context.Context, userID int64, acct hostAccountID) bool {
	if s == nil || s.terms == nil || userID <= 0 {
		return false
	}
	for _, rs := range s.terms.RunningAll() {
		if rs.OwnerID != userID {
			continue
		}
		rsAcct := s.herdrSocks.accountOf(rs.ID)
		if rsAcct.fingerprint == "" {
			rsAcct = s.hostAccountOf(ctx, userID, rs.HostID, nil)
		}
		if rsAcct == acct {
			return true
		}
	}
	return false
}

// userHasNotificationsEnabled reports whether userID has at least one active
// notification delivery channel configured (a Web Push subscription or an
// admin-allowed webhook) and is not disabled.
func (s *Server) userHasNotificationsEnabled(ctx context.Context, userID int64) bool {
	if s == nil || s.notifier == nil || s.store == nil || userID <= 0 {
		return false
	}
	u, err := s.store.UserByID(ctx, userID)
	if err != nil || u.Disabled {
		return false
	}
	if subs, err := s.store.PushSubscriptions(ctx, userID); err == nil && len(subs) > 0 {
		return true
	}
	if s.notifier.WebhooksEnabled() {
		raw, err := s.store.UserSettings(ctx, userID)
		if err == nil {
			var prefs struct {
				Webhook string `json:"webhook"`
			}
			if json.Unmarshal([]byte(raw), &prefs) == nil && prefs.Webhook != "" && s.notifier.CheckWebhook(prefs.Webhook) == nil {
				return true
			}
		}
	}
	return false
}

func (s *Server) hasCorraldNotifyDemand(userID, hostID int64) bool {
	if s == nil || s.notifier == nil || userID <= 0 || hostID <= 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.userHasNotificationsEnabled(ctx, userID)
}

// isCorraldAgentWatched reports whether userID was looking at (acct, socket,
// paneID) within lookTTL — strictly scoped to both host account and herdr
// socket so viewing w1:p1 on socket A never suppresses w1:p1 on socket B.
func (s *Server) isCorraldAgentWatched(userID int64, acct hostAccountID, socket, paneID string) bool {
	if s == nil || userID <= 0 || socket == "" || paneID == "" {
		return false
	}
	for _, sid := range s.corraldNotify.closedSessionsFor(userID, acct, socket) {
		if s.looks.recent(sid, paneID) {
			return true
		}
	}
	if s.terms != nil {
		for _, rs := range s.terms.RunningAll() {
			if rs.OwnerID != userID || s.herdrSocks.get(rs.ID) != socket {
				continue
			}
			rsAcct := s.herdrSocks.accountOf(rs.ID)
			if rsAcct.fingerprint == "" {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				rsAcct = s.hostAccountOf(ctx, userID, rs.HostID, nil)
				cancel()
			}
			if rsAcct == acct && s.paneWatched(rs.ID, paneID) {
				return true
			}
		}
	}
	return false
}

func (s *Server) corraldEligibleAny(userID int64, hostIDs []int64) bool {
	if s == nil || s.corrald == nil || userID <= 0 {
		return false
	}
	for _, hid := range hostIDs {
		if s.corrald.IsAgentStatusEligible(userID, hid) {
			return true
		}
	}
	return false
}

func (s *Server) onCorraldHostDisconnected(refs []gw.HostUserRef) {
	if s == nil {
		return
	}
	type userAcct struct {
		userID int64
		acct   hostAccountID
	}
	seen := make(map[userAcct]struct{}, len(refs))
	for _, ref := range refs {
		if ref.UserID <= 0 {
			continue
		}
		acct := s.accountFromHostUserRef(ref)
		ua := userAcct{userID: ref.UserID, acct: acct}
		if _, dup := seen[ua]; dup {
			continue
		}
		seen[ua] = struct{}{}
		if s.corrald != nil && acct.fingerprint != "" && acct.username != "" &&
			s.corrald.HasEligibleAgentStatusForAccount(ref.UserID, acct.fingerprint, acct.username) {
			continue
		}
		s.corraldNotify.clearAccount(ref.UserID, acct)
	}
}

// onCorraldAgentStatus turns corrald's agent.status transitions into Web Push /
// webhook alerts ONLY for users who have NO open terminal session on that
// remote host account.
func (s *Server) onCorraldAgentStatus(refs []gw.HostUserRef, ev proto.AgentStatusEventData) {
	if s == nil || s.notifier == nil || s.corrald == nil || len(refs) == 0 || ev.PaneID == "" || ev.To == "" {
		return
	}

	type userAcctKey struct {
		userID int64
		acct   hostAccountID
	}
	byUserAcct := make(map[userAcctKey][]int64)
	var order []userAcctKey
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		k := userAcctKey{userID: ref.UserID, acct: s.accountFromHostUserRef(ref)}
		if _, exists := byUserAcct[k]; !exists {
			order = append(order, k)
		}
		byUserAcct[k] = append(byUserAcct[k], ref.HostID)
	}

	for _, ua := range order {
		hostIDs := byUserAcct[ua]
		var eligible []int64
		for _, hid := range hostIDs {
			if s.corrald.IsAgentStatusEligible(ua.userID, hid) {
				eligible = append(eligible, hid)
			}
		}
		if len(eligible) == 0 {
			continue
		}
		s.corraldNotify.recordHostAccounts(eligible, ua.acct)

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		// Partition: while the user has ANY open terminal session on this host
		// account (across all host records pointing to it), ignore corrald
		// events and clear any stale corrald-only state for this account.
		if s.hasOpenSessionForAccount(ctx, ua.userID, ua.acct) {
			cancel()
			s.corraldNotify.clearAccount(ua.userID, ua.acct)
			continue
		}
		primaryHostID := eligible[0]
		h, herr := s.store.Host(ctx, ua.userID, primaryHostID)
		cancel()
		if herr != nil || h == nil {
			continue
		}

		key := corraldAgentKey{
			userID: ua.userID,
			acct:   ua.acct,
			socket: ev.Socket,
			paneID: ev.PaneID,
		}
		prevStatus, round, ok := s.corraldNotify.advance(key, ev.To, ev.TerminalID, ev.StateSeq)
		if !ok {
			continue
		}

		tag := corraldAlertTag(ua.userID, ua.acct, ev.Socket, ev.PaneID)
		agent, agentZh, where := agentAlertLabels(h.Name, ev.Workspace, ev.Label, ev.Agent)

		// Leaving "blocked": replace any earlier corrald "needs you" alert on
		// this user's tag.
		if (ev.From == herdr.StatusBlocked || prevStatus == herdr.StatusBlocked) && ev.To != herdr.StatusBlocked {
			if oldTag, wasSent := s.corraldNotify.endWait(key); wasSent {
				s.deliverCorraldLeaveBlocked(key, round, primaryHostID, eligible, ev, oldTag, agent, agentZh, where)
				continue
			}
			// If no "needs you" alert had been sent (e.g. suppressed while
			// looked at) and we observed working -> done directly, fall through
			// to deliver "finished".
			if !(ev.From == herdr.StatusWorking && ev.To == herdr.StatusDone) {
				continue
			}
		}

		if ev.To == herdr.StatusBlocked {
			s.deliverCorraldBlocked(key, round, eligible, ev, tag, agent, agentZh, where)
			continue
		}

		if ev.To == herdr.StatusDone && ev.From == herdr.StatusWorking {
			s.deliverCorraldDone(key, round, primaryHostID, eligible, ev, tag, agent, agentZh, where)
		}
	}
}

func (s *Server) corraldCanDeliver(userID int64, acct hostAccountID, hostIDs []int64) bool {
	if !s.corraldEligibleAny(userID, hostIDs) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if s.hasOpenSessionForAccount(ctx, userID, acct) {
		return false
	}
	return s.userHasNotificationsEnabled(ctx, userID)
}

// deliverCorraldBlocked sends a "needs you" notification from the corrald path.
// Quick-answer buttons (Actions/Answer) are intentionally not offered by this
// path because there is no open terminal session to type the choice into.
func (s *Server) deliverCorraldBlocked(key corraldAgentKey, round uint64, hostIDs []int64, ev proto.AgentStatusEventData, tag, agent, agentZh, where string) {
	waitSeq := s.corraldNotify.beginWait(key, tag)
	if s.isCorraldAgentWatched(key.userID, key.acct, ev.Socket, ev.PaneID) {
		return
	}
	if !s.corraldCanDeliver(key.userID, key.acct, hostIDs) {
		return
	}
	if !s.corraldNotify.stillIn(key, round, herdr.StatusBlocked) {
		return
	}

	note := notify.Note{
		Title:    agent + " needs you",
		TitleZh:  agentZh + " 在等你处理",
		Body:     where,
		BodyZh:   where,
		URL:      "/agents",
		Tag:      tag,
		Distinct: true,
	}
	if ev.ScreenText != "" {
		w := waitQuestion(ev.ScreenText)
		if w.question != "" {
			note.Body += "\n" + w.question
		}
	} else if ev.Title != "" {
		note.Body += "\n" + truncate(ev.Title, 120)
	}
	note.BodyZh = note.Body

	s.corraldNotify.sendWait(key, waitSeq, func() bool {
		return s.sendCorraldNotification(context.Background(), key.userID, note)
	})
}

func (s *Server) deliverCorraldLeaveBlocked(key corraldAgentKey, round uint64, primaryHostID int64, hostIDs []int64, ev proto.AgentStatusEventData, oldTag, agent, agentZh, where string) {
	note := notify.Note{
		Title:   agent + " no longer waits for you",
		TitleZh: agentZh + " 不再等你了",
		Body:    where,
		BodyZh:  where,
		URL:     "/agents",
		Tag:     oldTag,
		Replace: true,
		Quiet:   true,
	}
	if ev.To != herdr.StatusDone {
		if !s.corraldCanDeliver(key.userID, key.acct, hostIDs) || !s.corraldNotify.sameRound(key, round) {
			return
		}
		s.corraldNotify.sendReplacement(key, func() bool {
			return s.sendCorraldNotification(context.Background(), key.userID, note)
		})
		return
	}

	// Leaving "blocked" straight into "done": read tail asynchronously to check
	// Claude background subagents and last answer text, re-checking host
	// connectivity, session partition, and round before replacing.
	go func() {
		raw := s.corraldReadTail(key.userID, primaryHostID, ev)
		var (
			claudeRec bgRecord
			hasClaude bool
			bgOut     bool
		)
		if isClaudeAgentName(ev.Agent) && len(raw) > 0 {
			claudeRec = parseCorraldClaudeTail(raw)
			hasClaude = true
			bgOut = claudeRec.n > 0
		}

		if !s.corraldNotify.sameRound(key, round) {
			return
		}
		if !s.corraldCanDeliver(key.userID, key.acct, hostIDs) {
			return
		}

		if !bgOut && s.corraldNotify.stillIn(key, round, herdr.StatusDone) {
			body, bodyZh := corraldDoneBodyFromTail(ev, raw, claudeRec, hasClaude, where)
			note.Title, note.TitleZh = agent+" finished", agentZh+" 已完成"
			note.Body, note.BodyZh = body, bodyZh
		}

		s.corraldNotify.sendReplacement(key, func() bool {
			return s.sendCorraldNotification(context.Background(), key.userID, note)
		})

		// If background subagents are still running after sending "no longer
		// waits for you", schedule periodic convo.tails re-checks so "finished"
		// is still delivered once the subagents finish without requiring another
		// working -> done transition.
		if bgOut && s.corraldNotify.stillIn(key, round, herdr.StatusDone) {
			s.scheduleCorraldBgRecheck(key, round, primaryHostID, hostIDs, ev, oldTag, agent, agentZh, where)
		}
	}()
}

func (s *Server) deliverCorraldDone(key corraldAgentKey, round uint64, primaryHostID int64, hostIDs []int64, ev proto.AgentStatusEventData, tag, agent, agentZh, where string) {
	if s.isCorraldAgentWatched(key.userID, key.acct, ev.Socket, ev.PaneID) {
		return
	}
	if ev.LogMtimeMs > 0 && ev.HostNowMs > 0 && doneQuiet(ev.LogMtimeMs, ev.HostNowMs) {
		return
	}
	if !s.corraldCanDeliver(key.userID, key.acct, hostIDs) {
		return
	}

	go func() {
		raw := s.corraldReadTail(key.userID, primaryHostID, ev)
		var (
			claudeRec bgRecord
			hasClaude bool
		)
		if isClaudeAgentName(ev.Agent) && len(raw) > 0 {
			claudeRec = parseCorraldClaudeTail(raw)
			hasClaude = true
			if claudeRec.n > 0 {
				// Background subagents are still running: hold "finished" and
				// schedule periodic convo.tails re-checks until count reaches 0.
				s.scheduleCorraldBgRecheck(key, round, primaryHostID, hostIDs, ev, tag, agent, agentZh, where)
				return
			}
		}

		// Delivery-time re-checks after async read: host still connected, no
		// open terminal session on this account, notifications still enabled,
		// agent still in (round, done), and not watched.
		if !s.corraldNotify.stillIn(key, round, herdr.StatusDone) {
			return
		}
		if !s.corraldCanDeliver(key.userID, key.acct, hostIDs) {
			return
		}
		if s.isCorraldAgentWatched(key.userID, key.acct, ev.Socket, ev.PaneID) {
			return
		}

		body, bodyZh := corraldDoneBodyFromTail(ev, raw, claudeRec, hasClaude, where)
		note := notify.Note{
			Title:   agent + " finished",
			TitleZh: agentZh + " 已完成",
			Body:    body,
			BodyZh:  bodyZh,
			URL:     "/agents",
			Tag:     tag,
			Quiet:   !s.chimeOnDone(key.userID),
		}
		s.sendCorraldNotification(context.Background(), key.userID, note)
	}()
}

// scheduleCorraldBgRecheck polls convo.tails periodically for a Claude pane
// whose "done" alert was held because pendingBackgroundAgentCount > 0. Once the
// count reaches 0 while the agent is still in the same (round, done) state, it
// delivers the "finished" alert without needing a second working -> done event.
// Stops immediately on disconnect, state change, session open, user disable /
// removal, or deadline expiry.
func (s *Server) scheduleCorraldBgRecheck(key corraldAgentKey, round uint64, primaryHostID int64, hostIDs []int64, ev proto.AgentStatusEventData, tag, agent, agentZh, where string) {
	if ev.LogPath == "" {
		return
	}
	cancelCh := s.corraldNotify.startBgRecheck(key, round)
	if cancelCh == nil {
		return
	}
	interval := corraldBgRecheckInterval
	if interval <= 0 {
		interval = 10 * time.Second
	}
	maxWait := corraldBgRecheckMaxWait
	if maxWait <= 0 {
		maxWait = 30 * time.Minute
	}

	go func() {
		defer s.corraldNotify.finishBgRecheck(key, cancelCh)
		deadline := time.Now().Add(maxWait)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-cancelCh:
				return
			case <-ticker.C:
			}
			if time.Now().After(deadline) {
				return
			}
			if !s.corraldNotify.stillIn(key, round, herdr.StatusDone) {
				return
			}
			if !s.corraldCanDeliver(key.userID, key.acct, hostIDs) {
				return
			}

			raw := s.corraldReadTail(key.userID, primaryHostID, ev)

			// Re-check all invariants after async RPC.
			select {
			case <-cancelCh:
				return
			default:
			}
			if !s.corraldNotify.stillIn(key, round, herdr.StatusDone) {
				return
			}
			if !s.corraldCanDeliver(key.userID, key.acct, hostIDs) {
				return
			}
			if len(raw) == 0 {
				continue
			}

			rec := parseCorraldClaudeTail(raw)
			if rec.n > 0 {
				continue
			}
			if s.isCorraldAgentWatched(key.userID, key.acct, ev.Socket, ev.PaneID) {
				return
			}

			body, bodyZh := corraldDoneBodyFromTail(ev, raw, rec, true, where)
			note := notify.Note{
				Title:   agent + " finished",
				TitleZh: agentZh + " 已完成",
				Body:    body,
				BodyZh:  bodyZh,
				URL:     "/agents",
				Tag:     tag,
				Quiet:   !s.chimeOnDone(key.userID),
			}
			s.sendCorraldNotification(context.Background(), key.userID, note)
			return
		}
	}()
}

// parseCorraldClaudeTail reuses herdr_bg.go's parseBgTails directly so both
// paths apply identical Claude turn_duration / pendingBackgroundAgentCount /
// task-notification / lastSaidIn rules without modifying herdr_bg.go.
const corraldDummyBgUUID = "00000000-0000-0000-0000-000000000000"

func parseCorraldClaudeTail(raw []byte) bgRecord {
	buf := make([]byte, 0, len("\n@@corral-bg ")+len(corraldDummyBgUUID)+1+len(raw))
	buf = append(buf, "\n@@corral-bg "...)
	buf = append(buf, corraldDummyBgUUID...)
	buf = append(buf, '\n')
	buf = append(buf, raw...)
	return parseBgTails(buf)[corraldDummyBgUUID]
}

func isClaudeAgentName(agent string) bool {
	return strings.Contains(strings.ToLower(agent), "claude")
}

func (s *Server) corraldReadTail(userID, hostID int64, ev proto.AgentStatusEventData) []byte {
	if ev.LogPath == "" || s == nil || s.corrald == nil {
		return nil
	}
	cl, ok := s.CorraldClient(userID, hostID, "tails")
	if !ok || cl == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), saidCodexWait)
	out, err := cl.Tails(ctx, []string{ev.LogPath})
	cancel()
	if err != nil {
		return nil
	}
	parts := splitTails(string(out), []string{ev.LogPath})
	tail := parts[ev.LogPath]
	if tail == "" {
		return nil
	}
	return []byte(tail)
}

func corraldDoneBodyFromTail(ev proto.AgentStatusEventData, raw []byte, claudeRec bgRecord, hasClaude bool, where string) (string, string) {
	said := plainWords(corraldLastAnswerFromTail(ev.Agent, raw, claudeRec, hasClaude))
	if said == "" && titleSays(ev.Title, ev.Agent) {
		said = truncate(maskSecrets(ev.Title), doneSaidMax)
	}
	if said == "" {
		return where, where
	}
	return said + "\n" + where, said + "\n" + where
}

func corraldLastAnswerFromTail(agent string, raw []byte, claudeRec bgRecord, hasClaude bool) string {
	if len(raw) == 0 {
		return ""
	}
	a := strings.ToLower(agent)
	switch {
	case strings.Contains(a, "claude"):
		if hasClaude && claudeRec.said != "" {
			return claudeRec.said
		}
		return lastSaidIn(bytes.Split(raw, []byte("\n")))
	case strings.Contains(a, "codex"):
		return codexLastSaid(raw)
	case a == "agy" || strings.Contains(a, "antigravity"):
		return agyLastSaid(raw)
	default:
		return ""
	}
}
