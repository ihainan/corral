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

// Corrald background notifications — blocked-only, partitioned by herdr socket.
//
// Scope:
//   - This path sends ONLY "needs you" (blocked) alerts and their silent
//     replacement ("no longer waits for you") when the pane leaves blocked or
//     goes away ("gone").
//   - Offline "finished"/done alerts are deferred to a later phase; a daemon
//     done event is treated here strictly as "left blocked".
//   - Quick-answer buttons (Actions/Answer) are intentionally not offered by
//     this path because there is no open terminal session to type into.
//
// Partition:
//   - A corrald blocked event for (user, host account, socket, pane) is ignored
//     ONLY while a running terminal session of that user on that host account
//     has an active herdr watcher on that same socket (herdrSocks). Plain SSH
//     or tmux sessions without a herdr watcher on that socket do not block it.
//   - Opening a terminal session after corrald already sent "needs you" does
//     NOT drop corrald's wait record: while the socket is covered, leave-blocked
//     and gone events still replace any earlier corrald alert (replacement only,
//     never a new alert).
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

// Tunables (vars for deterministic tests).
var (
	// corraldMaxBlockedPerUser caps live blocked records per user; once reached,
	// new records are refused (logged once) rather than evicting live blocked
	// records that still need replacement when their panes move on.
	corraldMaxBlockedPerUser = 256

	// corraldOldHerdrStopGrace is the window after a terminal herdr watcher
	// stops during which corrald blocked events without (TerminalID, StateSeq)
	// are ignored for panes the watcher saw, preventing late duplicate alerts.
	corraldOldHerdrStopGrace = 5 * time.Second

	// corraldDisconnectGrace is how long sent corrald wait records are kept
	// marked unconfirmed across a transient disconnect before sending a silent
	// replacement and dropping them.
	corraldDisconnectGrace = 10 * time.Minute

	// Bounds for short-lived stopped-watcher watermarks (not live wait records).
	corraldStoppedPaneTTL = 10 * time.Minute
	corraldStoppedPaneMax = 4096
)

type corraldUserAcct struct {
	userID int64
	acct   hostAccountID
}

type corraldBlockedEntry struct {
	seq        uint64
	terminalID string
	stateSeq   int64
}

type corraldWaitRecord struct {
	seq         uint64
	tag         string
	terminalID  string
	stateSeq    int64
	agent       string
	agentZh     string
	where       string
	sent        bool
	unconfirmed bool
}

type corraldReplacement struct {
	key     corraldAgentKey
	tag     string
	agent   string
	agentZh string
	where   string
}

type unconfirmedTimer struct {
	gen   uint64
	timer *time.Timer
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

// corraldNotifier owns all notification state for the corrald-only path
// (completely separate from the terminal-session waitAlerts table).
//
// Lock ordering: waitMu -> Notifier.mu -> mu.
//   - mu is a strict leaf lock read by agentsWaiting under Notifier.mu; it is
//     never held across Notifier.Send or store calls.
//   - waitMu serializes "needs you" send vs replacement for a corrald agent key
//     and is never acquired while holding mu or from agentsWaiting.
type corraldNotifier struct {
	closed atomic.Bool

	mu           sync.Mutex
	blockSeq     uint64
	blocked      map[corraldAgentKey]corraldBlockedEntry
	userCounts   map[int64]int
	capWarned    map[int64]bool
	stoppedPanes map[corraldAgentKey]stoppedPaneWatermark
	closedLooks  map[string]closedSessionLook

	waitMu            sync.Mutex
	waits             map[corraldAgentKey]*corraldWaitRecord
	unconfirmedGen    uint64
	unconfirmedTimers map[corraldUserAcct]*unconfirmedTimer
}

func (c *corraldNotifier) isClosed() bool {
	return c.closed.Load()
}

// close marks the corrald notification path shut down (called from
// BeginShutdown) so all further events are ignored and all maps/timers are cleared.
func (c *corraldNotifier) close() {
	c.closed.Store(true)

	c.waitMu.Lock()
	for _, ut := range c.unconfirmedTimers {
		if ut != nil && ut.timer != nil {
			ut.timer.Stop()
		}
	}
	c.unconfirmedTimers = nil
	c.waits = nil
	c.waitMu.Unlock()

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

// enterBlocked records key as currently blocked (for badge count and seq dedup)
// unless closed, suppressed by a stopped terminal watcher watermark, duplicate
// of an already-recorded (TerminalID, StateSeq), or blocked by the per-user
// live record cap (which refuses NEW records rather than evicting live ones).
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

	if existing, exists := c.blocked[key]; exists {
		if tid != "" && stateSeq > 0 && existing.terminalID == tid && existing.stateSeq > 0 && stateSeq <= existing.stateSeq {
			return 0, enterBlockedDuplicate, false
		}
	} else {
		// New live blocked record: enforce per-user cap by refusing new records
		// instead of evicting any live blocked record.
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
			c.blocked = make(map[corraldAgentKey]corraldBlockedEntry)
		}
		if c.userCounts == nil {
			c.userCounts = make(map[int64]int)
		}
		c.userCounts[key.userID]++
	}

	c.blockSeq++
	c.blocked[key] = corraldBlockedEntry{
		seq:        c.blockSeq,
		terminalID: tid,
		stateSeq:   stateSeq,
	}
	return c.blockSeq, enterBlockedOK, false
}

func (c *corraldNotifier) isBlockedSeq(key corraldAgentKey, seq uint64) bool {
	if c.isClosed() || seq == 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.blocked[key]
	return ok && ent.seq == seq
}

// clearBlocked removes key's live blocked entry (used on leave-blocked and
// gone; never gated by seq dedup).
func (c *corraldNotifier) clearBlocked(key corraldAgentKey) {
	c.mu.Lock()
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
	c.mu.Unlock()
}

// Wait-alert operations (strictly isolated per corraldAgentKey; never touch
// Server.waitAlerts; never evicted by TTL or capacity while blocked).

func (c *corraldNotifier) beginWait(key corraldAgentKey, seq uint64, tag, tid string, stateSeq int64, agent, agentZh, where string) {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	if c.isClosed() {
		return
	}
	if c.waits == nil {
		c.waits = make(map[corraldAgentKey]*corraldWaitRecord)
	}
	c.waits[key] = &corraldWaitRecord{
		seq:        seq,
		tag:        tag,
		terminalID: tid,
		stateSeq:   stateSeq,
		agent:      agent,
		agentZh:    agentZh,
		where:      where,
	}
}

func (c *corraldNotifier) sendWait(key corraldAgentKey, seq uint64, sendNote func() bool) bool {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	if c.isClosed() {
		return false
	}
	w := c.waits[key]
	if w == nil || w.seq != seq || !sendNote() {
		return false
	}
	w.sent = true
	return true
}

func (c *corraldNotifier) endWait(key corraldAgentKey) (tag string, wasSent bool) {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	w := c.waits[key]
	delete(c.waits, key)
	if w != nil && w.unconfirmed {
		c.maybeCancelUnconfirmedTimerLocked(corraldUserAcct{userID: key.userID, acct: key.acct})
	}
	if w == nil || !w.sent {
		return "", false
	}
	return w.tag, true
}

func (c *corraldNotifier) confirmWaitIfMatching(key corraldAgentKey, tid string, stateSeq int64) {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	w := c.waits[key]
	if w == nil || !w.unconfirmed {
		return
	}
	if w.terminalID == tid && w.stateSeq == stateSeq {
		w.unconfirmed = false
		c.maybeCancelUnconfirmedTimerLocked(corraldUserAcct{userID: key.userID, acct: key.acct})
	}
}

func (c *corraldNotifier) cancelUnconfirmedTimerLocked(ua corraldUserAcct) {
	if ut := c.unconfirmedTimers[ua]; ut != nil {
		if ut.timer != nil {
			ut.timer.Stop()
		}
		delete(c.unconfirmedTimers, ua)
	}
}

func (c *corraldNotifier) maybeCancelUnconfirmedTimerLocked(ua corraldUserAcct) {
	if c.unconfirmedTimers[ua] == nil {
		return
	}
	for k, w := range c.waits {
		if k.userID == ua.userID && k.acct == ua.acct && w.unconfirmed {
			return
		}
	}
	c.cancelUnconfirmedTimerLocked(ua)
}

func (c *corraldNotifier) sendReplacement(key corraldAgentKey, sendNote func() bool) {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	if c.isClosed() {
		return
	}
	if _, waitingAgain := c.waits[key]; !waitingAgain {
		sendNote()
	}
}

func (c *corraldNotifier) clearBlockedKeys(keys []corraldAgentKey) {
	if len(keys) == 0 {
		return
	}
	c.mu.Lock()
	for _, k := range keys {
		if _, existed := c.blocked[k]; existed {
			delete(c.blocked, k)
			if c.userCounts[k.userID] > 0 {
				c.userCounts[k.userID]--
				if c.userCounts[k.userID] == 0 {
					delete(c.userCounts, k.userID)
				}
				if corraldMaxBlockedPerUser > 0 && c.userCounts[k.userID] < corraldMaxBlockedPerUser {
					delete(c.capWarned, k.userID)
				}
			}
		}
	}
	c.mu.Unlock()
}

// markAccountUnconfirmed handles a transient host disconnect: sent wait records
// for (userID, acct) are kept marked unconfirmed for up to corraldDisconnectGrace
// so a quick reconnect can reconcile them without dropping or duplicating alerts.
// Unsent waits and stopped-watcher watermarks for the account are cleared.
func (c *corraldNotifier) markAccountUnconfirmed(userID int64, acct hostAccountID, onExpire func(ua corraldUserAcct, gen uint64)) {
	if c.isClosed() || userID <= 0 || acct.fingerprint == "" {
		return
	}
	ua := corraldUserAcct{userID: userID, acct: acct}
	kept := make(map[corraldAgentKey]struct{})

	c.waitMu.Lock()
	if c.isClosed() {
		c.waitMu.Unlock()
		return
	}
	for k, w := range c.waits {
		if k.userID != userID || k.acct != acct {
			continue
		}
		if !w.sent {
			delete(c.waits, k)
			continue
		}
		w.unconfirmed = true
		kept[k] = struct{}{}
	}
	if len(kept) == 0 {
		c.cancelUnconfirmedTimerLocked(ua)
	} else if c.unconfirmedTimers[ua] == nil && onExpire != nil {
		if c.unconfirmedTimers == nil {
			c.unconfirmedTimers = make(map[corraldUserAcct]*unconfirmedTimer)
		}
		c.unconfirmedGen++
		gen := c.unconfirmedGen
		grace := corraldDisconnectGrace
		if grace <= 0 {
			grace = 10 * time.Minute
		}
		ut := &unconfirmedTimer{gen: gen}
		ut.timer = time.AfterFunc(grace, func() {
			onExpire(ua, gen)
		})
		c.unconfirmedTimers[ua] = ut
	}
	c.waitMu.Unlock()

	c.mu.Lock()
	for k := range c.blocked {
		if k.userID == userID && k.acct == acct {
			if _, ok := kept[k]; !ok {
				delete(c.blocked, k)
				if c.userCounts[userID] > 0 {
					c.userCounts[userID]--
				}
			}
		}
	}
	if c.userCounts[userID] == 0 {
		delete(c.userCounts, userID)
	}
	if corraldMaxBlockedPerUser > 0 && c.userCounts[userID] < corraldMaxBlockedPerUser {
		delete(c.capWarned, userID)
	}
	for k := range c.stoppedPanes {
		if k.userID == userID && k.acct == acct {
			delete(c.stoppedPanes, k)
		}
	}
	c.mu.Unlock()
}

// expireAccountUnconfirmed drops all unconfirmed wait records for ua when the
// disconnect grace timer fires, returning the silent replacements to send.
func (c *corraldNotifier) expireAccountUnconfirmed(ua corraldUserAcct, gen uint64) []corraldReplacement {
	if c.isClosed() {
		return nil
	}
	var clearKeys []corraldAgentKey
	var replacements []corraldReplacement

	c.waitMu.Lock()
	if c.isClosed() {
		c.waitMu.Unlock()
		return nil
	}
	ut := c.unconfirmedTimers[ua]
	if ut == nil || ut.gen != gen {
		c.waitMu.Unlock()
		return nil
	}
	delete(c.unconfirmedTimers, ua)
	for k, w := range c.waits {
		if k.userID != ua.userID || k.acct != ua.acct || !w.unconfirmed {
			continue
		}
		delete(c.waits, k)
		clearKeys = append(clearKeys, k)
		if w.sent {
			replacements = append(replacements, corraldReplacement{
				key:     k,
				tag:     w.tag,
				agent:   w.agent,
				agentZh: w.agentZh,
				where:   w.where,
			})
		}
	}
	c.waitMu.Unlock()

	c.clearBlockedKeys(clearKeys)
	return replacements
}

// reconcileAccount reconciles unconfirmed wait records for ua against the first
// post-reconnect herdr pane snapshot. Panes still blocked with the exact same
// (TerminalID, StateSeq) keep their record (no new alert); everything else is
// dropped and returned for silent replacement.
func (c *corraldNotifier) reconcileAccount(ua corraldUserAcct, panes []proto.AgentStatusPane) []corraldReplacement {
	if c.isClosed() || ua.userID <= 0 || ua.acct.fingerprint == "" {
		return nil
	}
	type sockPane struct {
		socket string
		paneID string
	}
	byPane := make(map[sockPane]proto.AgentStatusPane, len(panes))
	for _, p := range panes {
		if p.Socket != "" && p.PaneID != "" {
			byPane[sockPane{socket: p.Socket, paneID: p.PaneID}] = p
		}
	}

	var clearKeys []corraldAgentKey
	var replacements []corraldReplacement

	c.waitMu.Lock()
	if c.isClosed() {
		c.waitMu.Unlock()
		return nil
	}
	c.cancelUnconfirmedTimerLocked(ua)
	for k, w := range c.waits {
		if k.userID != ua.userID || k.acct != ua.acct || !w.unconfirmed {
			continue
		}
		cur, found := byPane[sockPane{socket: k.socket, paneID: k.paneID}]
		if found && cur.Status == herdr.StatusBlocked && cur.TerminalID == w.terminalID && cur.StateSeq == w.stateSeq {
			w.unconfirmed = false
			continue
		}
		delete(c.waits, k)
		clearKeys = append(clearKeys, k)
		if w.sent {
			replacements = append(replacements, corraldReplacement{
				key:     k,
				tag:     w.tag,
				agent:   w.agent,
				agentZh: w.agentZh,
				where:   w.where,
			})
		}
	}
	c.waitMu.Unlock()

	c.clearBlockedKeys(clearKeys)
	return replacements
}

// Cleanup operations: lock waitMu and mu separately (never nested).

func (c *corraldNotifier) clearAccount(userID int64, acct hostAccountID) []corraldReplacement {
	if userID <= 0 || acct.fingerprint == "" {
		return nil
	}
	ua := corraldUserAcct{userID: userID, acct: acct}
	var replacements []corraldReplacement

	c.waitMu.Lock()
	c.cancelUnconfirmedTimerLocked(ua)
	for k, w := range c.waits {
		if k.userID == userID && k.acct == acct {
			delete(c.waits, k)
			if w.sent {
				replacements = append(replacements, corraldReplacement{
					key:     k,
					tag:     w.tag,
					agent:   w.agent,
					agentZh: w.agentZh,
					where:   w.where,
				})
			}
		}
	}
	c.waitMu.Unlock()

	c.mu.Lock()
	for k := range c.blocked {
		if k.userID == userID && k.acct == acct {
			delete(c.blocked, k)
			if c.userCounts[userID] > 0 {
				c.userCounts[userID]--
			}
		}
	}
	if c.userCounts[userID] == 0 {
		delete(c.userCounts, userID)
	}
	if corraldMaxBlockedPerUser > 0 && c.userCounts[userID] < corraldMaxBlockedPerUser {
		delete(c.capWarned, userID)
	}
	for k := range c.stoppedPanes {
		if k.userID == userID && k.acct == acct {
			delete(c.stoppedPanes, k)
		}
	}
	c.mu.Unlock()

	return replacements
}

func (c *corraldNotifier) dropUser(userID int64) []corraldReplacement {
	if userID <= 0 {
		return nil
	}
	var replacements []corraldReplacement

	c.waitMu.Lock()
	for ua := range c.unconfirmedTimers {
		if ua.userID == userID {
			c.cancelUnconfirmedTimerLocked(ua)
		}
	}
	for k, w := range c.waits {
		if k.userID == userID {
			delete(c.waits, k)
			if w.sent {
				replacements = append(replacements, corraldReplacement{
					key:     k,
					tag:     w.tag,
					agent:   w.agent,
					agentZh: w.agentZh,
					where:   w.where,
				})
			}
		}
	}
	c.waitMu.Unlock()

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

	return replacements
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

func buildCorraldReplacementNote(tag, agent, agentZh, where string) notify.Note {
	if agent == "" {
		agent = "Agent"
	}
	if agentZh == "" {
		agentZh = "智能体"
	}
	return notify.Note{
		Title:   agent + " no longer waits for you",
		TitleZh: agentZh + " 不再等你了",
		Body:    where,
		BodyZh:  where,
		URL:     "/agents",
		Tag:     tag,
		Replace: true,
		Quiet:   true,
	}
}

func (s *Server) sendCorraldReplacements(replacements []corraldReplacement) {
	if s == nil || s.notifier == nil || s.corraldNotify.isClosed() || len(replacements) == 0 {
		return
	}
	for _, r := range replacements {
		if s.corraldNotify.isClosed() {
			return
		}
		note := buildCorraldReplacementNote(r.tag, r.agent, r.agentZh, r.where)
		s.corraldNotify.sendReplacement(r.key, func() bool {
			return s.sendCorraldNotification(context.Background(), r.key.userID, note)
		})
	}
}

func (s *Server) expireCorraldUnconfirmed(ua corraldUserAcct, gen uint64) {
	if s == nil || s.corraldNotify.isClosed() {
		return
	}
	replacements := s.corraldNotify.expireAccountUnconfirmed(ua, gen)
	s.sendCorraldReplacements(replacements)
}

func (s *Server) dropCorraldAccount(userID int64, acct hostAccountID) {
	if s == nil || userID <= 0 || acct.fingerprint == "" {
		return
	}
	replacements := s.corraldNotify.clearAccount(userID, acct)
	s.sendCorraldReplacements(replacements)
}

func (s *Server) dropCorraldUser(userID int64) {
	if s == nil || userID <= 0 {
		return
	}
	replacements := s.corraldNotify.dropUser(userID)
	s.sendCorraldReplacements(replacements)
}

// onCorraldHostRemoved immediately replaces and drops any corrald wait records
// for (userID, acct) when a host record is deleted (including when the host was
// already disconnected with unconfirmed alerts), unless the user still has
// another host record pointing at the same account.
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

func (s *Server) onCorraldHostDisconnected(refs []gw.HostUserRef) {
	if s == nil || s.corraldNotify.isClosed() {
		return
	}
	permanentByUA := make(map[corraldUserAcct]bool, len(refs))
	var order []corraldUserAcct
	for _, ref := range refs {
		if ref.UserID <= 0 {
			continue
		}
		acct := s.accountFromHostUserRef(ref)
		ua := corraldUserAcct{userID: ref.UserID, acct: acct}
		if prev, seen := permanentByUA[ua]; !seen {
			order = append(order, ua)
			permanentByUA[ua] = ref.Permanent
		} else if ref.Permanent && !prev {
			permanentByUA[ua] = true
		}
	}
	for _, ua := range order {
		if s.corrald != nil && ua.acct.fingerprint != "" && ua.acct.username != "" &&
			s.corrald.HasEligibleAgentStatusForAccount(ua.userID, ua.acct.fingerprint, ua.acct.username) {
			continue
		}
		if permanentByUA[ua] {
			s.dropCorraldAccount(ua.userID, ua.acct)
			continue
		}
		s.corraldNotify.markAccountUnconfirmed(ua.userID, ua.acct, s.expireCorraldUnconfirmed)
	}
}

// onCorraldAgentStatusSnapshot reconciles unconfirmed wait records for every
// eligible user on the reconnected host account against the daemon's current
// herdr pane snapshot.
func (s *Server) onCorraldAgentStatusSnapshot(refs []gw.HostUserRef, panes []proto.AgentStatusPane) {
	if s == nil || s.notifier == nil || s.corrald == nil || s.corraldNotify.isClosed() || len(refs) == 0 {
		return
	}
	byUserAcct := make(map[corraldUserAcct][]int64)
	var order []corraldUserAcct
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		ua := corraldUserAcct{userID: ref.UserID, acct: s.accountFromHostUserRef(ref)}
		if _, exists := byUserAcct[ua]; !exists {
			order = append(order, ua)
		}
		byUserAcct[ua] = append(byUserAcct[ua], ref.HostID)
	}
	for _, ua := range order {
		if s.corraldNotify.isClosed() {
			return
		}
		if !s.corraldEligibleAny(ua.userID, byUserAcct[ua]) {
			continue
		}
		replacements := s.corraldNotify.reconcileAccount(ua, panes)
		s.sendCorraldReplacements(replacements)
	}
}

// onCorraldAgentStatus turns corrald's agent.status transitions into "needs
// you" alerts (when no terminal herdr watcher covers that user's socket) and
// silent replacements when a pane that corrald alerted on leaves blocked or
// goes away.
func (s *Server) onCorraldAgentStatus(refs []gw.HostUserRef, ev proto.AgentStatusEventData) {
	if s == nil || s.notifier == nil || s.corrald == nil || s.corraldNotify.isClosed() || len(refs) == 0 || ev.PaneID == "" || ev.To == "" {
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
		if s.corraldNotify.isClosed() {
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

		// Leaving blocked or pane gone: NEVER dropped by seq dedup, and ALWAYS
		// processed even while a terminal herdr watcher covers this socket so
		// any earlier corrald "needs you" alert on the device is replaced and
		// live blocked/badge state is cleared. Done events are treated strictly
		// as "left blocked" (offline "finished" alerts are a later phase).
		if ev.To != herdr.StatusBlocked {
			s.corraldNotify.clearBlocked(key)
			oldTag, wasSent := s.corraldNotify.endWait(key)
			if !wasSent {
				continue
			}
			s.deliverCorraldLeaveBlocked(key, eligible[0], eligible, ev, oldTag)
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
	if s.corraldNotify.isClosed() {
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
	if res == enterBlockedDuplicate {
		s.corraldNotify.confirmWaitIfMatching(key, ev.TerminalID, ev.StateSeq)
		return
	}
	if res != enterBlockedOK {
		return
	}

	tag := corraldAlertTag(key.userID, key.acct, ev.Socket, ev.PaneID)
	agent, agentZh, where := agentAlertLabels(h.Name, ev.Workspace, ev.Label, ev.Agent)
	s.corraldNotify.beginWait(key, seq, tag, ev.TerminalID, ev.StateSeq, agent, agentZh, where)

	if s.isCorraldAgentWatched(key.userID, key.acct, ev.Socket, ev.PaneID) {
		return
	}

	// Re-check host connected, not shut down, and pane still blocked right before sending.
	if s.corraldNotify.isClosed() || !s.corraldEligibleAny(key.userID, hostIDs) || !s.corraldNotify.isBlockedSeq(key, seq) {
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

	s.corraldNotify.sendWait(key, seq, func() bool {
		return s.sendCorraldNotification(context.Background(), key.userID, note)
	})
}

func (s *Server) deliverCorraldLeaveBlocked(key corraldAgentKey, primaryHostID int64, hostIDs []int64, ev proto.AgentStatusEventData, oldTag string) {
	if s.corraldNotify.isClosed() || !s.corraldEligibleAny(key.userID, hostIDs) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	enabled := s.userHasNotificationsEnabled(ctx, key.userID)
	var h *store.Host
	if enabled {
		h, _ = s.store.Host(ctx, key.userID, primaryHostID)
	}
	cancel()
	if !enabled || h == nil {
		return
	}
	if s.corraldNotify.isClosed() || !s.corraldEligibleAny(key.userID, hostIDs) {
		return
	}

	agent, agentZh, where := agentAlertLabels(h.Name, ev.Workspace, ev.Label, ev.Agent)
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
	s.corraldNotify.sendReplacement(key, func() bool {
		return s.sendCorraldNotification(context.Background(), key.userID, note)
	})
}
