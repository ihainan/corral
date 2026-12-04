package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// Corrald background notifications — send-once blocked alerts, no replacements.
//
// Scope:
//   - This path sends ONLY "needs you" (blocked) alerts, at most once per
//     (user, host account, socket, pane) while that pane remains blocked.
//   - Leaving blocked (working, done, gone, etc.) and later entering blocked
//     again sends another alert on the same deterministic tag, which naturally
//     replaces the earlier alert on the device.
//   - No replacement or silent-replacement pushes are ever sent: leaving
//     blocked, done, gone, disconnects, host pause/detach/delete, user removal,
//     and gateway BeginShutdown only clear in-memory state (for deduplication
//     and badge count).
//   - Offline "finished"/done alerts are not sent by this path; a daemon done
//     event is treated strictly as leaving blocked.
//   - Quick-answer buttons (Actions/Answer) are intentionally not offered by
//     this path because there is no open terminal session to type into.
//   - Delivery obeys the same user notification preferences as the terminal
//     session path via canSendNeedsAlert / allowsNeeds (notifyNeeds, looking at
//     the agent) plus active notification channels (Web Push or webhook).
//
// Partition:
//   - A corrald blocked event for (user, host account, socket, pane) is ignored
//     ONLY while a running terminal session of that user on that host account
//     has an active herdr watcher on that same socket (herdrSocks). Plain SSH
//     or tmux sessions without a herdr watcher on that socket do not block it.
//   - Leaving blocked or gone still clears any earlier in-memory blocked record
//     even while a terminal watcher covers the socket so future offline alerts
//     and badge counts stay accurate.
//   - Late-duplicate suppression after a terminal herdr watcher stops: when a
//     watcher stops, we record the last (TerminalID, StateSeq) it saw per
//     (user, account, socket, pane) and ignore corrald blocked events at or
//     below that sequence. For older herdr servers that omit TerminalID/StateSeq,
//     corrald blocked events for that pane are ignored for 5 s after the watcher
//     stopped (matching daemon screen-read latency).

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
// aliases of the same user share one tag, and a later blocked alert naturally
// replaces an earlier one on the device.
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

// Tunables (vars for deterministic tests).
var (
	// corraldMaxBlockedPerUser caps live blocked records per user; once reached,
	// new records are refused (logged once) rather than evicting live records.
	corraldMaxBlockedPerUser = 256

	// corraldOldHerdrStopGrace is the window after a terminal herdr watcher
	// stops during which corrald blocked events without (TerminalID, StateSeq)
	// are ignored for panes the watcher saw, preventing late duplicate alerts.
	corraldOldHerdrStopGrace = 5 * time.Second

	// Bounds for short-lived stopped-watcher watermarks.
	corraldStoppedPaneTTL = 10 * time.Minute
	corraldStoppedPaneMax = 4096
)

type corraldUserAcct struct {
	userID int64
	acct   hostAccountID
}

type stoppedPaneWatermark struct {
	terminalID string
	stateSeq   int64
	stoppedAt  time.Time
}

type closedSessionLook struct {
	userID int64
	acct   hostAccountID
	socket string
	at     time.Time
}

// corraldNotifier owns all in-memory notification dedup and badge state for the
// corrald-only path (completely separate from the terminal-session waitAlerts
// table).
//
// mu is a strict leaf lock read by agentsWaiting under Notifier.mu and is NEVER
// held across Notifier.Send or store calls.
type corraldNotifier struct {
	closed atomic.Bool

	mu           sync.Mutex
	blockSeq     uint64
	blocked      map[corraldAgentKey]uint64 // key -> generation seq while currently blocked
	userCounts   map[int64]int
	capWarned    map[int64]bool
	stoppedPanes map[corraldAgentKey]stoppedPaneWatermark
	closedLooks  map[string]closedSessionLook
}

func (c *corraldNotifier) isClosed() bool {
	return c.closed.Load()
}

// close marks the corrald notification path shut down (called from
// BeginShutdown) so all further events are ignored and in-memory state is
// cleared without sending any notifications or blocking shutdown.
func (c *corraldNotifier) close() {
	c.closed.Store(true)

	c.mu.Lock()
	c.blocked = nil
	c.userCounts = nil
	c.capWarned = nil
	c.stoppedPanes = nil
	c.closedLooks = nil
	c.mu.Unlock()
}

func (c *corraldNotifier) pruneEphemeralLocked(now time.Time) {
	for sid, cl := range c.closedLooks {
		if now.Sub(cl.at) > lookTTL {
			delete(c.closedLooks, sid)
		}
	}
	if corraldStoppedPaneTTL > 0 {
		for k, wm := range c.stoppedPanes {
			if now.Sub(wm.stoppedAt) > corraldStoppedPaneTTL {
				delete(c.stoppedPanes, k)
			}
		}
	}
	if corraldStoppedPaneMax > 0 && len(c.stoppedPanes) > corraldStoppedPaneMax {
		type item struct {
			k  corraldAgentKey
			at time.Time
		}
		items := make([]item, 0, len(c.stoppedPanes))
		for k, wm := range c.stoppedPanes {
			items = append(items, item{k: k, at: wm.stoppedAt})
		}
		sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
		drop := len(items) - corraldStoppedPaneMax
		for i := 0; i < drop; i++ {
			delete(c.stoppedPanes, items[i].k)
		}
	}
}

// noteHerdrWatcherStopped records the closing session's socket for lookTTL
// suppression AND snapshots each pane's last seen (TerminalID, StateSeq) so
// delayed corrald blocked events for transitions the terminal watcher already
// saw do not duplicate notifications.
func (c *corraldNotifier) noteHerdrWatcherStopped(sessionID string, userID int64, acct hostAccountID, socket string, snap *herdr.Snapshot) {
	if c.isClosed() || userID <= 0 || acct.fingerprint == "" || socket == "" {
		return
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.isClosed() {
		return
	}
	if sessionID != "" {
		if c.closedLooks == nil {
			c.closedLooks = make(map[string]closedSessionLook)
		}
		c.closedLooks[sessionID] = closedSessionLook{userID: userID, acct: acct, socket: socket, at: now}
	}
	if snap != nil {
		if c.stoppedPanes == nil {
			c.stoppedPanes = make(map[corraldAgentKey]stoppedPaneWatermark)
		}
		recordPane := func(p herdr.Pane) {
			if p.ID == "" {
				return
			}
			k := corraldAgentKey{userID: userID, acct: acct, socket: socket, paneID: p.ID}
			prev, had := c.stoppedPanes[k]
			next := stoppedPaneWatermark{
				terminalID: p.TerminalID,
				stateSeq:   p.StateSeq,
				stoppedAt:  now,
			}
			if had && prev.terminalID != "" && prev.terminalID == next.terminalID && prev.stateSeq > next.stateSeq {
				next.stateSeq = prev.stateSeq
			}
			if had && prev.stoppedAt.After(next.stoppedAt) {
				next.stoppedAt = prev.stoppedAt
			}
			c.stoppedPanes[k] = next
		}
		for _, p := range snap.Panes {
			recordPane(p)
		}
		for _, p := range snap.Agents {
			recordPane(p)
		}
	}
	c.pruneEphemeralLocked(now)
}

func (c *corraldNotifier) closedSessionsFor(userID int64, acct hostAccountID, socket string) []string {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for sid, cl := range c.closedLooks {
		if now.Sub(cl.at) > lookTTL {
			delete(c.closedLooks, sid)
			continue
		}
		if cl.userID == userID && cl.acct == acct && cl.socket == socket {
			out = append(out, sid)
		}
	}
	return out
}

type enterBlockedResult int

const (
	enterBlockedOK enterBlockedResult = iota
	enterBlockedDuplicate
	enterBlockedCapRefused
	enterBlockedClosed
)

// enterBlocked records key as currently blocked (for send-once deduplication
// during a single blocked period and badge count), unless closed, suppressed by
// a stopped terminal watcher watermark, already blocked, or refused by the
// per-user cap.
func (c *corraldNotifier) enterBlocked(key corraldAgentKey, tid string, stateSeq int64) (seq uint64, res enterBlockedResult, warnCap bool) {
	if c.isClosed() {
		return 0, enterBlockedClosed, false
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.isClosed() {
		return 0, enterBlockedClosed, false
	}
	c.pruneEphemeralLocked(now)

	// Late-duplicate check against stopped terminal herdr watchers.
	if wm, ok := c.stoppedPanes[key]; ok {
		if tid != "" && stateSeq > 0 {
			if wm.terminalID == tid && wm.stateSeq > 0 && stateSeq <= wm.stateSeq {
				return 0, enterBlockedDuplicate, false
			}
		} else if now.Sub(wm.stoppedAt) < corraldOldHerdrStopGrace {
			// Old herdr without (TerminalID, StateSeq): ignore blocked events
			// for 5 s after the terminal watcher stopped.
			return 0, enterBlockedDuplicate, false
		}
	}

	// Send-once per blocked period: ignore any repeated blocked events while
	// this pane is already recorded as blocked.
	if _, exists := c.blocked[key]; exists {
		return 0, enterBlockedDuplicate, false
	}

	if corraldMaxBlockedPerUser > 0 && c.userCounts[key.userID] >= corraldMaxBlockedPerUser {
		if c.capWarned == nil {
			c.capWarned = make(map[int64]bool)
		}
		if !c.capWarned[key.userID] {
			c.capWarned[key.userID] = true
			warnCap = true
		}
		return 0, enterBlockedCapRefused, warnCap
	}
	if c.blocked == nil {
		c.blocked = make(map[corraldAgentKey]uint64)
	}
	if c.userCounts == nil {
		c.userCounts = make(map[int64]int)
	}
	c.userCounts[key.userID]++
	c.blockSeq++
	seq = c.blockSeq
	c.blocked[key] = seq
	return seq, enterBlockedOK, false
}

func (c *corraldNotifier) deleteBlockedLocked(key corraldAgentKey) {
	if _, existed := c.blocked[key]; existed {
		delete(c.blocked, key)
		if c.userCounts[key.userID] > 0 {
			c.userCounts[key.userID]--
			if c.userCounts[key.userID] == 0 {
				delete(c.userCounts, key.userID)
			}
			if corraldMaxBlockedPerUser > 0 && c.userCounts[key.userID] < corraldMaxBlockedPerUser {
				delete(c.capWarned, key.userID)
			}
		}
	}
}

func (c *corraldNotifier) isBlockedSeq(key corraldAgentKey, seq uint64) bool {
	if c.isClosed() || seq == 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.blocked[key]
	return ok && cur == seq
}

// clearIfSeq removes key's blocked record ONLY if it still matches generation
// seq, so a stale cleanup can never delete a newer generation's record.
func (c *corraldNotifier) clearIfSeq(key corraldAgentKey, seq uint64) bool {
	if seq == 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur, ok := c.blocked[key]; ok && cur == seq {
		c.deleteBlockedLocked(key)
		return true
	}
	return false
}

// leaveBlocked removes key's blocked record in memory (used on leave-blocked
// and gone; never gated by seq dedup) so a future blocked transition can alert
// again.
func (c *corraldNotifier) leaveBlocked(key corraldAgentKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteBlockedLocked(key)
}

func (c *corraldNotifier) clearAccount(userID int64, acct hostAccountID) {
	if userID <= 0 || acct.fingerprint == "" {
		return
	}
	c.mu.Lock()
	for k := range c.blocked {
		if k.userID == userID && k.acct == acct {
			c.deleteBlockedLocked(k)
		}
	}
	for k := range c.stoppedPanes {
		if k.userID == userID && k.acct == acct {
			delete(c.stoppedPanes, k)
		}
	}
	c.mu.Unlock()
}

func (c *corraldNotifier) dropUser(userID int64) {
	if userID <= 0 {
		return
	}
	c.mu.Lock()
	for k := range c.blocked {
		if k.userID == userID {
			delete(c.blocked, k)
		}
	}
	delete(c.userCounts, userID)
	delete(c.capWarned, userID)
	for k := range c.stoppedPanes {
		if k.userID == userID {
			delete(c.stoppedPanes, k)
		}
	}
	for sid, cl := range c.closedLooks {
		if cl.userID == userID {
			delete(c.closedLooks, sid)
		}
	}
	c.mu.Unlock()
}

func (c *corraldNotifier) countWaiting(userID int64, covered map[serverIdentity]bool) int {
	if c.isClosed() {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for k := range c.blocked {
		if k.userID != userID {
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
	if s == nil || s.closed.Load() || s.notifier == nil {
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

func (s *Server) onSessionEndedForCorrald(sess *term.Session) {
	if s == nil || sess == nil {
		return
	}
	sock := s.herdrSocks.get(sess.ID)
	if sock == "" {
		return
	}
	acct := s.herdrSocks.accountOf(sess.ID)
	if acct.fingerprint == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		acct = s.hostAccountOf(ctx, sess.OwnerID, sess.HostID, nil)
		cancel()
	}
	snap, _ := s.herdrSocks.snapshotOf(sess.ID)
	s.corraldNotify.noteHerdrWatcherStopped(sess.ID, sess.OwnerID, acct, sock, snap)
}

// corraldAgentsWaiting returns the number of waiting ("blocked") agents tracked
// by the corrald-only path for userID, excluding any (account, socket) already
// covered by a live terminal herdr watcher snapshot. Leaf locks only.
func (s *Server) corraldAgentsWaiting(userID int64) int {
	if s.corraldNotify.isClosed() {
		return 0
	}
	return s.corraldNotify.countWaiting(userID, s.herdrSocks.watchedServersOf(userID))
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

// hasActiveHerdrWatcherForSocket reports whether userID currently has a running
// terminal session on host account acct with an active herdr watcher on socket
// (via herdrSocks). Plain SSH/tmux sessions and herdr watchers on other sockets
// do not match.
func (s *Server) hasActiveHerdrWatcherForSocket(ctx context.Context, userID int64, acct hostAccountID, socket string) bool {
	if s == nil || s.terms == nil || userID <= 0 || socket == "" {
		return false
	}
	for _, rs := range s.terms.RunningAll() {
		if rs.OwnerID != userID || s.herdrSocks.get(rs.ID) != socket {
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
	if !s.notifyPrefs(userID).allowsNeeds(false) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.userHasNotificationsEnabled(ctx, userID)
}

// isCorraldAgentWatched reports whether userID is looking at (acct, socket,
// paneID) — strictly scoped to both host account and herdr socket so viewing
// w1:p1 on socket A never suppresses w1:p1 on socket B.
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

func (s *Server) dropCorraldAccount(userID int64, acct hostAccountID) {
	if s == nil || userID <= 0 || acct.fingerprint == "" {
		return
	}
	s.corraldNotify.clearAccount(userID, acct)
}

func (s *Server) dropCorraldUser(userID int64) {
	if s == nil || userID <= 0 {
		return
	}
	s.corraldNotify.dropUser(userID)
}

// onCorraldHostRemoved clears in-memory corrald blocked state for (userID, acct)
// when a host record is deleted, unless the user still has another host record
// pointing at the same account. Never sends any push notification.
func (s *Server) onCorraldHostRemoved(ctx context.Context, userID int64, acct hostAccountID) {
	if s == nil || userID <= 0 || acct.fingerprint == "" {
		return
	}
	if s.corrald != nil && acct.username != "" &&
		s.corrald.HasEligibleAgentStatusForAccount(userID, acct.fingerprint, acct.username) {
		return
	}
	if s.store != nil {
		if hosts, err := s.store.ListHosts(ctx, userID); err == nil {
			for _, h := range hosts {
				if s.hostAccountOf(ctx, userID, h.ID, h) == acct {
					return
				}
			}
		}
	}
	s.dropCorraldAccount(userID, acct)
}

// onCorraldHostDisconnected clears in-memory corrald blocked state for any lost
// corrald connection (including hot updates and StateLost/reconnecting) or
// detached/paused last host alias on that account. Never sends any push
// notification.
func (s *Server) onCorraldHostDisconnected(refs []gw.HostUserRef) {
	if s == nil || s.corraldNotify.isClosed() {
		return
	}
	connLostByUA := make(map[corraldUserAcct]bool, len(refs))
	var order []corraldUserAcct
	for _, ref := range refs {
		if ref.UserID <= 0 {
			continue
		}
		acct := s.accountFromHostUserRef(ref)
		ua := corraldUserAcct{userID: ref.UserID, acct: acct}
		if prev, seen := connLostByUA[ua]; !seen {
			order = append(order, ua)
			connLostByUA[ua] = ref.ConnectionLost
		} else if ref.ConnectionLost && !prev {
			connLostByUA[ua] = true
		}
	}
	for _, ua := range order {
		if !connLostByUA[ua] && s.corrald != nil && ua.acct.fingerprint != "" && ua.acct.username != "" &&
			s.corrald.HasEligibleAgentStatusForAccount(ua.userID, ua.acct.fingerprint, ua.acct.username) {
			continue
		}
		s.dropCorraldAccount(ua.userID, ua.acct)
	}
}

// onCorraldAgentStatus turns corrald's live agent.status transitions into
// send-once "needs you" alerts when no terminal herdr watcher covers that
// user's socket, and clears in-memory blocked records when a pane leaves
// blocked or goes away (without sending any replacement push).
func (s *Server) onCorraldAgentStatus(refs []gw.HostUserRef, ev proto.AgentStatusEventData) {
	if s == nil || s.notifier == nil || s.corrald == nil || s.corraldNotify.isClosed() || s.closed.Load() || len(refs) == 0 || ev.PaneID == "" || ev.To == "" {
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
		if s.corraldNotify.isClosed() || s.closed.Load() {
			return
		}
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

		key := corraldAgentKey{
			userID: ua.userID,
			acct:   ua.acct,
			socket: ev.Socket,
			paneID: ev.PaneID,
		}

		// Leaving blocked or pane gone: clear in-memory blocked record only
		// (never sends any replacement push), even while a terminal herdr
		// watcher covers this socket, so future offline blocked periods alert
		// again and badge counts stay accurate.
		if ev.To != herdr.StatusBlocked {
			s.corraldNotify.leaveBlocked(key)
			continue
		}

		// Entering blocked: partitioned by socket. Ignore if a running terminal
		// session of this user on this host account already has an active herdr
		// watcher on the same socket.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		covered := s.hasActiveHerdrWatcherForSocket(ctx, ua.userID, ua.acct, ev.Socket)
		cancel()
		if covered {
			continue
		}

		s.deliverCorraldBlocked(key, eligible[0], eligible, ev)
	}
}

// deliverCorraldBlocked sends a "needs you" notification from the corrald path.
// Quick-answer buttons (Actions/Answer) are intentionally not offered by this
// path because there is no open terminal session to type the choice into.
func (s *Server) deliverCorraldBlocked(key corraldAgentKey, primaryHostID int64, hostIDs []int64, ev proto.AgentStatusEventData) {
	if s.corraldNotify.isClosed() || s.closed.Load() {
		return
	}
	if _, ok := s.canSendNeedsAlert(key.userID, false, s.isCorraldAgentWatched(key.userID, key.acct, ev.Socket, ev.PaneID)); !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	enabled := s.userHasNotificationsEnabled(ctx, key.userID)
	var h *store.Host
	if enabled {
		h, _ = s.store.Host(ctx, key.userID, primaryHostID)
	}
	covered := s.hasActiveHerdrWatcherForSocket(ctx, key.userID, key.acct, ev.Socket)
	cancel()
	if !enabled || h == nil || covered {
		return
	}

	seq, res, warnCap := s.corraldNotify.enterBlocked(key, ev.TerminalID, ev.StateSeq)
	if warnCap && s.log != nil {
		s.log.Warn("corrald notify: per-user blocked record cap reached; refusing new records", "user", key.userID, "cap", corraldMaxBlockedPerUser)
	}
	if res != enterBlockedOK {
		return
	}

	// Re-check preferences, watching state, host eligibility, shutdown, and
	// blocked generation right before sending.
	if _, ok := s.canSendNeedsAlert(key.userID, false, s.isCorraldAgentWatched(key.userID, key.acct, ev.Socket, ev.PaneID)); !ok ||
		s.corraldNotify.isClosed() || !s.corraldEligibleAny(key.userID, hostIDs) {
		s.corraldNotify.clearIfSeq(key, seq)
		return
	}
	if !s.corraldNotify.isBlockedSeq(key, seq) {
		return
	}

	tag := corraldAlertTag(key.userID, key.acct, ev.Socket, ev.PaneID)
	agent, agentZh, where := agentAlertLabels(h.Name, ev.Workspace, ev.Label, ev.Agent)

	note := notify.Note{
		Title:       agent + " needs you",
		TitleZh:     agentZh + " 在等你处理",
		Body:        where,
		BodyZh:      where,
		Task:        agent,
		TaskZh:      agentZh,
		SummaryKind: notify.SummaryNeeds,
		URL:         "/agents",
		Tag:         tag,
		Distinct:    true,
		Kind:        "needs",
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

	s.sendCorraldNotification(context.Background(), key.userID, note)
}
