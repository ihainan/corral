package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
//     (user, host account, socket, pane) wait round.
//   - Leaving blocked (working, done, gone, etc.) and later entering blocked
//     again — or receiving a blocked event with a strictly newer StateSeq or a
//     different TerminalID (e.g. blocked->working->blocked coalesced between
//     snapshots or across a transient read failure) — sends another alert on
//     the same deterministic tag, which naturally replaces the earlier alert on
//     the device.
//   - No replacement or silent-replacement pushes are ever sent: leaving
//     blocked, done, gone, disconnects, host pause/detach/delete, user removal,
//     disabling notifyNeeds, and gateway BeginShutdown only clear in-memory
//     state (for deduplication and badge count) and cancel any pending
//     rate-limited SummaryNeeds items for those panes.
//   - Offline "finished"/done alerts are not sent by this path; a daemon done
//     event is treated strictly as leaving blocked.
//   - Quick-answer buttons (Actions/Answer) are intentionally not offered by
//     this path because there is no open terminal session to type into.
//   - Delivery obeys the same user notification preferences as the terminal
//     session path via canSendNeedsAlert / allowsNeeds (notifyNeeds,
//     notifySubagents via persisted agent_lineage, looking at the agent) plus
//     active notification channels (Web Push or webhook).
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

// corraldAlertPrefix builds the deterministic per-(user, hostAccount, socket)
// prefix ("herdr-<8hex>") shared by corrald push notification tags, live
// herdrSummary metadata, and /api/exited-agents records so the browser can
// match a clicked notification to its exact herdr instance without heuristics
// or leaking host/socket details.
func corraldAlertPrefix(userID int64, acct hostAccountID, socket string) string {
	if userID <= 0 || socket == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(
		strconv.FormatInt(userID, 10) + "\x00" +
			acct.fingerprint + "\x00" +
			acct.username + "\x00" +
			socket,
	))
	return "herdr-" + hex.EncodeToString(sum[:4])
}

// corraldAlertTag builds a deterministic, URL-safe notification tag
// ("herdr-<8hex>-<pane>", <= 32 chars in typical herdr pane naming so Web Push
// Topic preserves the pane id) scoped by (userID, hostAccountID, socket,
// paneID) so two users on the same remote account never share tags, host
// aliases of the same user share one tag, and a later blocked alert naturally
// replaces an earlier one on the device.
func corraldAlertTag(userID int64, acct hostAccountID, socket, paneID string) string {
	prefix := corraldAlertPrefix(userID, acct, socket)
	if prefix == "" {
		return ""
	}
	return prefix + "-" + strings.ReplaceAll(paneID, ":", "-")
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

type corraldBlockedEntry struct {
	seq        uint64 // internal generation seq for atomic isBlockedSeq/clearIfSeq
	terminalID string // herdr terminal_id when alerted
	stateSeq   int64  // herdr state_change_seq when alerted
}

// isNewBlockedRound reports whether an incoming blocked event for an already-
// recorded pane represents a new wait round rather than a replay/duplicate of
// the currently tracked blocked state:
//   - A different non-empty TerminalID means a new terminal took over the pane
//     without an intervening "gone" event.
//   - A strictly higher StateSeq (> 0) means herdr recorded at least one new
//     state transition since the previous alert (e.g. blocked -> working ->
//     blocked coalesced between snapshots or across a transient read failure).
//   - Same or lower StateSeq for the same TerminalID, or events without
//     StateSeq (old herdr) on the same/unknown TerminalID, are treated as
//     replays/duplicates of the current blocked period.
func isNewBlockedRound(prev corraldBlockedEntry, tid string, stateSeq int64) bool {
	if tid != "" && prev.terminalID != "" && tid != prev.terminalID {
		return true
	}
	if stateSeq > 0 && stateSeq > prev.stateSeq {
		return true
	}
	return false
}

// corraldNotifier owns all in-memory notification dedup and badge state for the
// corrald-only path (completely separate from the terminal-session waitAlerts
// table).
//
// mu is a strict leaf lock read by agentsWaiting under Notifier.mu and is NEVER
// held across Notifier.Send, Notifier.CancelHeld, or store calls.
type corraldNotifier struct {
	closed atomic.Bool

	mu           sync.Mutex
	blockSeq     uint64
	blocked      map[corraldAgentKey]corraldBlockedEntry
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
// cleared without sending any notifications or blocking shutdown. It returns
// the (tag, round token) refs of all cleared blocked records grouped by userID
// so the caller can cancel matching pending rate-limited summary items outside
// c.mu.
func (c *corraldNotifier) close() map[int64][]notify.HeldRef {
	c.closed.Store(true)

	c.mu.Lock()
	var refsByUser map[int64][]notify.HeldRef
	if len(c.blocked) > 0 {
		refsByUser = make(map[int64][]notify.HeldRef)
		for k, entry := range c.blocked {
			refsByUser[k.userID] = append(refsByUser[k.userID], notify.HeldRef{
				Tag:   corraldAlertTag(k.userID, k.acct, k.socket, k.paneID),
				Token: entry.seq,
			})
		}
	}
	c.blocked = nil
	c.userCounts = nil
	c.capWarned = nil
	c.stoppedPanes = nil
	c.closedLooks = nil
	c.mu.Unlock()
	return refsByUser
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
		sort.Slice(items, func(i, j int) bool {
			if !items[i].at.Equal(items[j].at) {
				return items[i].at.Before(items[j].at)
			}
			ki, kj := items[i].k, items[j].k
			if ki.userID != kj.userID {
				return ki.userID < kj.userID
			}
			if ki.acct.fingerprint != kj.acct.fingerprint {
				return ki.acct.fingerprint < kj.acct.fingerprint
			}
			if ki.acct.username != kj.acct.username {
				return ki.acct.username < kj.acct.username
			}
			if ki.socket != kj.socket {
				return ki.socket < kj.socket
			}
			return ki.paneID < kj.paneID
		})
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
// during a single blocked round and badge count), unless closed, suppressed by
// a stopped terminal watcher watermark, already blocked in the same round, or
// refused by the per-user cap. When a newer wait round supersedes an existing
// blocked record in-place, prevSeq holds the superseded round's token so the
// caller can cancel any pending rate-limited summary from that finished round.
func (c *corraldNotifier) enterBlocked(key corraldAgentKey, tid string, stateSeq int64) (seq, prevSeq uint64, res enterBlockedResult, warnCap bool) {
	if c.isClosed() {
		return 0, 0, enterBlockedClosed, false
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.isClosed() {
		return 0, 0, enterBlockedClosed, false
	}
	c.pruneEphemeralLocked(now)

	// Late-duplicate check against stopped terminal herdr watchers.
	if wm, ok := c.stoppedPanes[key]; ok {
		if tid != "" && stateSeq > 0 {
			if wm.terminalID == tid && wm.stateSeq > 0 && stateSeq <= wm.stateSeq {
				return 0, 0, enterBlockedDuplicate, false
			}
		} else if now.Sub(wm.stoppedAt) < corraldOldHerdrStopGrace {
			// Old herdr without (TerminalID, StateSeq): ignore blocked events
			// for 5 s after the terminal watcher stopped.
			return 0, 0, enterBlockedDuplicate, false
		}
	}

	// Send-once per blocked round: suppress replays/duplicates of the already-
	// recorded blocked state, while allowing a strictly newer StateSeq or
	// different TerminalID to start a new wait round in-place (reusing the
	// existing per-user quota slot).
	if existing, exists := c.blocked[key]; exists {
		if !isNewBlockedRound(existing, tid, stateSeq) {
			return 0, 0, enterBlockedDuplicate, false
		}
		prevSeq = existing.seq
		c.blockSeq++
		seq = c.blockSeq
		c.blocked[key] = corraldBlockedEntry{
			seq:        seq,
			terminalID: tid,
			stateSeq:   stateSeq,
		}
		return seq, prevSeq, enterBlockedOK, false
	}

	if corraldMaxBlockedPerUser > 0 && c.userCounts[key.userID] >= corraldMaxBlockedPerUser {
		if c.capWarned == nil {
			c.capWarned = make(map[int64]bool)
		}
		if !c.capWarned[key.userID] {
			c.capWarned[key.userID] = true
			warnCap = true
		}
		return 0, 0, enterBlockedCapRefused, warnCap
	}
	if c.blocked == nil {
		c.blocked = make(map[corraldAgentKey]corraldBlockedEntry)
	}
	if c.userCounts == nil {
		c.userCounts = make(map[int64]int)
	}
	c.userCounts[key.userID]++
	c.blockSeq++
	seq = c.blockSeq
	c.blocked[key] = corraldBlockedEntry{
		seq:        seq,
		terminalID: tid,
		stateSeq:   stateSeq,
	}
	return seq, 0, enterBlockedOK, false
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
	return ok && cur.seq == seq
}

// clearIfSeq removes key's blocked record ONLY if it still matches generation
// seq, so a stale cleanup can never delete a newer generation's record.
func (c *corraldNotifier) clearIfSeq(key corraldAgentKey, seq uint64) bool {
	if seq == 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur, ok := c.blocked[key]; ok && cur.seq == seq {
		c.deleteBlockedLocked(key)
		return true
	}
	return false
}

// leaveBlocked removes key's blocked record in memory (used on leave-blocked
// and gone; never gated by seq dedup) so a future blocked transition can alert
// again. It returns the removed record's round token (seq) when one existed so
// the caller cancels only that round's held summary item.
func (c *corraldNotifier) leaveBlocked(key corraldAgentKey) (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.blocked[key]
	if !ok {
		return 0, false
	}
	c.deleteBlockedLocked(key)
	return cur.seq, true
}

func (c *corraldNotifier) clearAccount(userID int64, acct hostAccountID) []notify.HeldRef {
	if userID <= 0 || acct.fingerprint == "" {
		return nil
	}
	var refs []notify.HeldRef
	c.mu.Lock()
	for k, entry := range c.blocked {
		if k.userID == userID && k.acct == acct {
			refs = append(refs, notify.HeldRef{
				Tag:   corraldAlertTag(k.userID, k.acct, k.socket, k.paneID),
				Token: entry.seq,
			})
			c.deleteBlockedLocked(k)
		}
	}
	for k := range c.stoppedPanes {
		if k.userID == userID && k.acct == acct {
			delete(c.stoppedPanes, k)
		}
	}
	c.mu.Unlock()
	return refs
}

func (c *corraldNotifier) dropUser(userID int64) []notify.HeldRef {
	if userID <= 0 {
		return nil
	}
	var refs []notify.HeldRef
	c.mu.Lock()
	for k, entry := range c.blocked {
		if k.userID == userID {
			refs = append(refs, notify.HeldRef{
				Tag:   corraldAlertTag(k.userID, k.acct, k.socket, k.paneID),
				Token: entry.seq,
			})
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
	return refs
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

func (s *Server) cancelCorraldHeldSummaries(userID int64, refs ...notify.HeldRef) {
	if s == nil || s.notifier == nil || userID <= 0 || len(refs) == 0 {
		return
	}
	s.notifier.CancelHeldRefs(userID, refs...)
}

func (s *Server) dismissCorraldAlerts(userID int64, tags ...string) {
	if s == nil || s.events == nil || s.notifier == nil || userID <= 0 || len(tags) == 0 {
		return
	}
	for _, tag := range tags {
		if tag == "" {
			continue
		}
		s.events.BroadcastAlertDismiss(userID, "", tag, s.notifier.NextSeq())
	}
}

func (s *Server) closeCorraldNotify() {
	if s == nil {
		return
	}
	for uid, refs := range s.corraldNotify.close() {
		s.cancelCorraldHeldSummaries(uid, refs...)
	}
}

func (s *Server) reconcileCorraldWatchForUser(userID int64) {
	if s == nil || userID <= 0 {
		return
	}
	if !s.userHasCorraldNotifyDemand(userID) {
		s.dropCorraldUser(userID)
	}
	if mgr := s.CorraldManager(); mgr != nil {
		mgr.ReconcileWatchForUser(userID)
	}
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
	return s.notifier.UserHasWebhook(ctx, userID)
}

func (s *Server) userHasCorraldNotifyDemand(userID int64) bool {
	if s == nil || s.notifier == nil || userID <= 0 {
		return false
	}
	if !s.notifyPrefs(userID).allowsNeeds(false) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.userHasNotificationsEnabled(ctx, userID)
}

func (s *Server) hasCorraldNotifyDemand(userID, hostID int64) bool {
	if hostID <= 0 {
		return false
	}
	if s.userHasCorraldNotifyDemand(userID) {
		return true
	}
	// When background notification demand ends (e.g. notifyNeeds disabled or
	// all notification channels removed), clear all in-memory corrald records
	// and pending rate-limited summary items for this user without pushing, so
	// resubscribing later never suppresses a fresh wait or leaks quota slots.
	s.dropCorraldUser(userID)
	return false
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
	mgr := s.CorraldManager()
	if s == nil || mgr == nil || userID <= 0 {
		return false
	}
	for _, hid := range hostIDs {
		if mgr.IsAgentStatusEligible(userID, hid) {
			return true
		}
	}
	return false
}

func (s *Server) dropCorraldAccount(userID int64, acct hostAccountID) {
	if s == nil || userID <= 0 || acct.fingerprint == "" {
		return
	}
	refs := s.corraldNotify.clearAccount(userID, acct)
	s.cancelCorraldHeldSummaries(userID, refs...)
	if len(refs) > 0 {
		tags := make([]string, 0, len(refs))
		for _, ref := range refs {
			tags = append(tags, ref.Tag)
		}
		s.dismissCorraldAlerts(userID, tags...)
	}
}

func (s *Server) dropCorraldUser(userID int64) {
	if s == nil || userID <= 0 {
		return
	}
	refs := s.corraldNotify.dropUser(userID)
	s.cancelCorraldHeldSummaries(userID, refs...)
	if len(refs) > 0 {
		tags := make([]string, 0, len(refs))
		for _, ref := range refs {
			tags = append(tags, ref.Tag)
		}
		s.dismissCorraldAlerts(userID, tags...)
	}
}

// onCorraldHostRemoved clears in-memory corrald blocked state for (userID, acct)
// when a host record is deleted, unless the user still has another host record
// pointing at the same account. Never sends any push notification.
func (s *Server) onCorraldHostRemoved(ctx context.Context, userID int64, acct hostAccountID) {
	if s == nil || userID <= 0 || acct.fingerprint == "" {
		return
	}
	if mgr := s.CorraldManager(); mgr != nil && acct.username != "" &&
		mgr.HasEligibleAgentStatusForAccount(userID, acct.fingerprint, acct.username) {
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
	if s == nil {
		return
	}
	s.onCorraldPermissionHostDisconnected(refs)
	if s.corraldNotify.isClosed() {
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
		if mgr := s.CorraldManager(); !connLostByUA[ua] && mgr != nil && ua.acct.fingerprint != "" && ua.acct.username != "" &&
			mgr.HasEligibleAgentStatusForAccount(ua.userID, ua.acct.fingerprint, ua.acct.username) {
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
	mgr := s.CorraldManager()
	if s == nil || s.notifier == nil || mgr == nil || s.corraldNotify.isClosed() || s.closed.Load() || len(refs) == 0 || ev.PaneID == "" || ev.To == "" {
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
			if mgr.IsAgentStatusEligible(ua.userID, hid) {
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

		// Leaving blocked or pane gone: clear in-memory blocked record and
		// cancel any pending rate-limited summary item (never sends any
		// replacement push), even while a terminal herdr watcher covers this
		// socket, so future offline blocked periods alert again and badge
		// counts stay accurate.
		if ev.To != herdr.StatusBlocked {
			if prevSeq, ok := s.corraldNotify.leaveBlocked(key); ok {
				tag := corraldAlertTag(key.userID, key.acct, key.socket, key.paneID)
				s.cancelCorraldHeldSummaries(key.userID, notify.HeldRef{
					Tag:   tag,
					Token: prevSeq,
				})
				s.dismissCorraldAlerts(key.userID, tag)
			}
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

// corraldLivePanes converts ev.LivePanes (plus ev itself) into the exact
// (live, liveAgents) maps expected by the terminal path's resolveLineageEdges.
func corraldLivePanes(ev proto.AgentStatusEventData) (map[string]livePaneInfo, map[string]bool) {
	live := make(map[string]livePaneInfo, len(ev.LivePanes)+1)
	liveAgents := make(map[string]bool, len(ev.LivePanes)+1)
	for _, lp := range ev.LivePanes {
		if lp.PaneID == "" {
			continue
		}
		info := livePaneInfo{
			PaneID:     lp.PaneID,
			TerminalID: sanitizeTermID(lp.TerminalID),
			Session:    lp.AgentSession,
			Agent:      lp.Agent,
			Status:     lp.AgentStatus,
		}
		live[lp.PaneID] = info
		if info.Agent != "" && info.Status != herdr.StatusGone {
			liveAgents[lp.PaneID] = true
		}
	}
	if ev.PaneID != "" {
		cur := live[ev.PaneID]
		cur.PaneID = ev.PaneID
		if tid := sanitizeTermID(ev.TerminalID); tid != "" {
			cur.TerminalID = tid
		}
		if ev.AgentSession != "" {
			cur.Session = ev.AgentSession
		}
		if ev.Agent != "" {
			cur.Agent = ev.Agent
		}
		if ev.To != "" {
			cur.Status = ev.To
		}
		live[ev.PaneID] = cur
		if cur.Agent != "" && cur.Status != herdr.StatusGone {
			liveAgents[ev.PaneID] = true
		}
	}
	return live, liveAgents
}

// isCorraldPaneSubagent resolves whether the pane described by ev is a known
// subagent using the persisted agent_lineage table and the terminal path's own
// resolveLineageEdges (requiring a live, occupant-matching parent agent),
// issuing no remote commands. If no matching live parent edge exists, it
// returns false (treated as a top-level agent).
func (s *Server) isCorraldPaneSubagent(ctx context.Context, userID int64, primaryHost *store.Host, hostIDs []int64, ev proto.AgentStatusEventData) bool {
	if s == nil || s.store == nil || userID <= 0 || ev.Socket == "" || ev.PaneID == "" {
		return false
	}
	live, liveAgents := corraldLivePanes(ev)
	checkHost := func(h *store.Host) bool {
		if h == nil || h.ID <= 0 {
			return false
		}
		rows, err := s.store.ListAgentLineage(ctx, userID, h.ID, herdrServerKey(h, ev.Socket))
		if err != nil || len(rows) == 0 {
			return false
		}
		edges := resolveLineageEdges(rows, live, liveAgents)
		_, ok := edges[ev.PaneID]
		return ok
	}
	if checkHost(primaryHost) {
		return true
	}
	for _, hid := range hostIDs {
		if primaryHost != nil && hid == primaryHost.ID {
			continue
		}
		if hr, err := s.store.Host(ctx, userID, hid); err == nil && checkHost(hr) {
			return true
		}
	}
	return false
}

// deliverCorraldBlocked sends a "needs you" notification from the corrald path.
// Quick-answer buttons (Actions/Answer) are intentionally not offered by this
// path because there is no open terminal session to type the choice into.
func (s *Server) deliverCorraldBlocked(key corraldAgentKey, primaryHostID int64, hostIDs []int64, ev proto.AgentStatusEventData) {
	if s.corraldNotify.isClosed() || s.closed.Load() {
		return
	}
	// Fast-path check before touching SQLite: if notifyNeeds is disabled or
	// the user is actively looking at this pane, skip regardless of subagent status.
	watched := s.isCorraldAgentWatched(key.userID, key.acct, ev.Socket, ev.PaneID)
	if _, ok := s.canSendNeedsAlert(key.userID, false, watched); !ok {
		reason := "disabled_by_pref"
		if watched {
			reason = "viewing"
		}
		s.recordNotifySuppression(key.userID, "needs", ev.Agent, reason)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	enabled := s.userHasNotificationsEnabled(ctx, key.userID)
	var h *store.Host
	if enabled {
		h, _ = s.store.Host(ctx, key.userID, primaryHostID)
	}
	covered := s.hasActiveHerdrWatcherForSocket(ctx, key.userID, key.acct, ev.Socket)
	isSub := false
	if enabled && h != nil && !covered {
		isSub = s.isCorraldPaneSubagent(ctx, key.userID, h, hostIDs, ev)
	}
	cancel()
	if !enabled || h == nil || covered {
		return
	}
	if _, ok := s.canSendNeedsAlert(key.userID, isSub, s.isCorraldAgentWatched(key.userID, key.acct, ev.Socket, ev.PaneID)); !ok {
		return
	}

	seq, prevSeq, res, warnCap := s.corraldNotify.enterBlocked(key, ev.TerminalID, ev.StateSeq)
	if warnCap && s.log != nil {
		s.log.Warn("corrald notify: per-user blocked record cap reached; refusing new records", "user", key.userID, "cap", corraldMaxBlockedPerUser)
	}
	if res != enterBlockedOK {
		return
	}

	tag := corraldAlertTag(key.userID, key.acct, key.socket, key.paneID)
	if prevSeq != 0 {
		// Superseding an earlier blocked round on the same tag: cancel any
		// still-pending rate-limited summary item from the finished round
		// before sending the new alert (even if flushHeld is currently
		// filtering outside Notifier.mu).
		s.cancelCorraldHeldSummaries(key.userID, notify.HeldRef{Tag: tag, Token: prevSeq})
	}

	// Re-check preferences, watching state, host eligibility, shutdown, and
	// blocked generation right before sending.
	if _, ok := s.canSendNeedsAlert(key.userID, isSub, s.isCorraldAgentWatched(key.userID, key.acct, ev.Socket, ev.PaneID)); !ok ||
		s.corraldNotify.isClosed() || !s.corraldEligibleAny(key.userID, hostIDs) {
		if s.corraldNotify.clearIfSeq(key, seq) {
			s.cancelCorraldHeldSummaries(key.userID, notify.HeldRef{Tag: tag, Token: seq})
		}
		return
	}
	if !s.corraldNotify.isBlockedSeq(key, seq) {
		return
	}

	agent, agentZh, where := agentAlertLabels(h.Name, ev.Workspace, ev.Label, ev.Agent)
	fullProg, fullProgZh := agentProgram(ev.Agent)
	whereZh := h.Name
	if ev.Workspace != "" && ev.Workspace != "~" && ev.Workspace != agent {
		whereZh += " · " + ev.Workspace
	}
	if agent != fullProg {
		whereZh += " · " + fullProgZh
	}
	var progEn, progZh string
	if strings.TrimSpace(ev.Agent) != "" {
		progEn, progZh = fullProg, fullProgZh
	}

	var lineEn, lineZh string
	if ev.ScreenText != "" {
		w := waitQuestionFor(ev.Agent, ev.ScreenText)
		if w.kind != waitKindUnknown {
			rawEn, rawZh := w.reasonFor(ev.Agent)
			lineEn, lineZh = shownAlertLine(rawEn), shownAlertLine(rawZh)
		}
	}
	if lineEn == "" && lineZh == "" {
		if titleSays(ev.Title, ev.Agent) {
			tLine := shownAlertLine(strings.TrimSpace(ev.Title))
			lineEn, lineZh = tLine, tLine
		} else {
			rawEn, rawZh := (waitAsk{kind: waitKindUnknown}).reasonFor(ev.Agent)
			lineEn, lineZh = shownAlertLine(rawEn), shownAlertLine(rawZh)
		}
	}

	note := notify.Note{
		Title:       agent + " needs you",
		TitleZh:     agentZh + " 在等你处理",
		Body:        where + "\n" + lineEn,
		BodyZh:      whereZh + "\n" + lineZh,
		Host:        h.Name,
		Agent:       progEn,
		AgentZh:     progZh,
		Detail:      lineEn,
		DetailZh:    lineZh,
		Task:        agent,
		TaskZh:      agentZh,
		SummaryKind: notify.SummaryNeeds,
		Subagent:    isSub,
		HeldToken:   seq,
		URL:         "/agents",
		Tag:         tag,
		Distinct:    true,
		Kind:        "needs",
	}

	if !s.sendCorraldNotification(context.Background(), key.userID, note) && !s.corraldNotify.isBlockedSeq(key, seq) {
		// If the alert was rate-limited into a pending summary while a
		// concurrent leave/disconnect/pause/unwatch/shutdown or newer round
		// replaced this blocked record, cancel only this round's stale held
		// summary item without pushing or disturbing any newer round.
		s.cancelCorraldHeldSummaries(key.userID, notify.HeldRef{Tag: tag, Token: seq})
	}
}
