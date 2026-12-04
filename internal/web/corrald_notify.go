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
//   - Disconnects clear and silently replace all sent alerts for the affected
//     account. After a (re)connect, nothing is announced from a snapshot: an
//     agent already blocked across a disconnect is not re-announced, and its
//     next live transition alerts as usual.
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

	// Bounds for short-lived stopped-watcher watermarks (not live wait records).
	corraldStoppedPaneTTL = 10 * time.Minute
	corraldStoppedPaneMax = 4096

	// corraldShutdownReplaceTimeout caps how long BeginShutdown waits to send
	// silent replacements for already-sent corrald alerts so a slow or blocked
	// notifier cannot stall deployment shutdown.
	corraldShutdownReplaceTimeout = 3 * time.Second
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
	seq      uint64
	tag      string
	agent    string
	agentZh  string
	where    string
	sending  bool
	sent     bool
	canceled bool
}

type corraldReplacement struct {
	key     corraldAgentKey
	seq     uint64
	tag     string
	agent   string
	agentZh string
	where   string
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
// Lock ordering: sendMu -> Notifier.mu -> mu.
//   - mu is a strict leaf lock guarding all per-agent state (blocked, waits,
//     userCounts, capWarned, stoppedPanes, closedLooks) together so blocked
//     and wait records are always mutated and generation-checked atomically.
//     mu is read by agentsWaiting under Notifier.mu and is NEVER held across
//     Notifier.Send or store calls.
//   - sendMu serializes Notifier.Send calls ("needs you" vs silent replacement)
//     and is NEVER acquired while holding mu or from agentsWaiting.
type corraldNotifier struct {
	closed atomic.Bool

	sendMu sync.Mutex

	mu           sync.Mutex
	blockSeq     uint64
	blocked      map[corraldAgentKey]corraldBlockedEntry
	waits        map[corraldAgentKey]*corraldWaitRecord
	userCounts   map[int64]int
	capWarned    map[int64]bool
	stoppedPanes map[corraldAgentKey]stoppedPaneWatermark
	closedLooks  map[string]closedSessionLook
}

func (c *corraldNotifier) isClosed() bool {
	return c.closed.Load()
}

// close marks the corrald notification path shut down (called from
// BeginShutdown) so all further events are ignored and all maps are cleared.
// It returns silent replacements for any already-sent wait records and marks
// any currently in-flight sendWait record canceled so sendWait sends its own
// replacement when it finishes.
func (c *corraldNotifier) close() (replacements []corraldReplacement, hasInFlight bool) {
	c.closed.Store(true)

	c.mu.Lock()
	for k, w := range c.waits {
		if w.sending {
			w.canceled = true
			hasInFlight = true
		} else if w.sent {
			replacements = append(replacements, corraldReplacement{
				key:     k,
				seq:     w.seq,
				tag:     w.tag,
				agent:   w.agent,
				agentZh: w.agentZh,
				where:   w.where,
			})
		}
	}
	c.blocked = nil
	c.waits = nil
	c.userCounts = nil
	c.capWarned = nil
	c.stoppedPanes = nil
	c.closedLooks = nil
	c.mu.Unlock()

	return replacements, hasInFlight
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

// enterBlocked atomically records key as currently blocked (for badge count
// and seq dedup) and creates its wait record with the same generation seq under
// one lock, unless closed, suppressed by a stopped terminal watcher watermark,
// duplicate of an already-recorded (TerminalID, StateSeq), or blocked by the
// per-user live record cap (which refuses NEW records rather than evicting live
// ones).
func (c *corraldNotifier) enterBlocked(key corraldAgentKey, tid string, stateSeq int64, tag, agent, agentZh, where string) (seq uint64, res enterBlockedResult, warnCap bool) {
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
	seq = c.blockSeq
	c.blocked[key] = corraldBlockedEntry{
		seq:        seq,
		terminalID: tid,
		stateSeq:   stateSeq,
	}
	if c.waits == nil {
		c.waits = make(map[corraldAgentKey]*corraldWaitRecord)
	}
	prevSent := false
	if prev := c.waits[key]; prev != nil {
		if prev.sending {
			prev.canceled = true
		} else if prev.sent {
			// Preserve the fact that an alert on this key's tag is already live
			// on the device: if this new round is rate-limited (or watched),
			// subsequent done/gone/disconnect/shutdown must still replace it.
			prevSent = true
		}
	}
	c.waits[key] = &corraldWaitRecord{
		seq:     seq,
		tag:     tag,
		agent:   agent,
		agentZh: agentZh,
		where:   where,
		sent:    prevSent,
	}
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
	ent, ok := c.blocked[key]
	w := c.waits[key]
	return ok && ent.seq == seq && w != nil && w.seq == seq
}

// clearIfSeq removes key's blocked and wait records atomically under one lock
// ONLY if they still match generation seq, so a stale cleanup can never delete
// a newer generation's state. If the matching wait is currently sending, it is
// marked canceled so sendWait sends the silent replacement when the send returns.
// If it was already sent (including inherited from a prior round), its
// replacement payload is returned so the caller does not silently drop it.
func (c *corraldNotifier) clearIfSeq(key corraldAgentKey, seq uint64) (cleared bool, repl corraldReplacement, wasSent bool) {
	if seq == 0 {
		return false, corraldReplacement{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ent, ok := c.blocked[key]; ok && ent.seq == seq {
		c.deleteBlockedLocked(key)
		cleared = true
	}
	if w := c.waits[key]; w != nil && w.seq == seq {
		if w.sending {
			w.canceled = true
		} else if w.sent {
			repl = corraldReplacement{
				key:     key,
				seq:     w.seq,
				tag:     w.tag,
				agent:   w.agent,
				agentZh: w.agentZh,
				where:   w.where,
			}
			wasSent = true
		}
		delete(c.waits, key)
		cleared = true
	}
	return cleared, repl, wasSent
}

// leaveBlocked atomically clears key's blocked and wait records under one lock
// (used on leave-blocked and gone; never gated by seq dedup) and returns the
// replacement payload if an alert was previously sent. If the wait is currently
// sending, it is marked canceled so sendWait sends the silent replacement once
// the in-flight send returns.
func (c *corraldNotifier) leaveBlocked(key corraldAgentKey) (corraldReplacement, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteBlockedLocked(key)
	w := c.waits[key]
	delete(c.waits, key)
	if w == nil {
		return corraldReplacement{}, false
	}
	if w.sending {
		w.canceled = true
		return corraldReplacement{}, false
	}
	if !w.sent {
		return corraldReplacement{}, false
	}
	return corraldReplacement{
		key:     key,
		seq:     w.seq,
		tag:     w.tag,
		agent:   w.agent,
		agentZh: w.agentZh,
		where:   w.where,
	}, true
}

func (c *corraldNotifier) clearBlocked(key corraldAgentKey) {
	_, _ = c.leaveBlocked(key)
}

// sendWait delivers a "needs you" notification serialized by sendMu. Before
// releasing mu to call sendNote, the wait record is marked sending so any
// concurrent clear (Pause, DetachHost, clearAccount, dropUser, leaveBlocked)
// marks it canceled; when sendNote returns, sendWait immediately sends the
// silent replacement and drops the record so no alert is ever left on a device
// without a matching record.
func (c *corraldNotifier) sendWait(key corraldAgentKey, seq uint64, sendNote func() bool, sendReplace func(corraldReplacement) bool) bool {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.isClosed() {
		return false
	}
	c.mu.Lock()
	w := c.waits[key]
	ent, ok := c.blocked[key]
	if !ok || ent.seq != seq || w == nil || w.seq != seq || w.canceled {
		c.mu.Unlock()
		return false
	}
	w.sending = true
	c.mu.Unlock()

	delivered := sendNote()

	var canceledRepl *corraldReplacement
	c.mu.Lock()
	w.sending = false
	if delivered {
		w.sent = true
	}
	if w.canceled {
		if cur := c.waits[key]; cur == w {
			delete(c.waits, key)
		}
		if curB, hasB := c.blocked[key]; hasB && curB.seq == seq {
			c.deleteBlockedLocked(key)
		}
		if w.sent {
			canceledRepl = &corraldReplacement{
				key:     key,
				seq:     w.seq,
				tag:     w.tag,
				agent:   w.agent,
				agentZh: w.agentZh,
				where:   w.where,
			}
		}
		c.mu.Unlock()
		if canceledRepl != nil && sendReplace != nil {
			sendReplace(*canceledRepl)
		}
		return false
	}
	c.mu.Unlock()
	return delivered
}

func (c *corraldNotifier) sendReplacement(key corraldAgentKey, seq uint64, sendNote func() bool) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.mu.Lock()
	w := c.waits[key]
	waitingAgain := w != nil && (seq == 0 || w.seq > seq)
	if waitingAgain {
		// We suppressed the replacement for an already-sent alert because a
		// newer blocked generation is active on the same tag; mark the newer
		// record sent so if it is rate-limited, later done/gone still replaces.
		w.sent = true
	}
	c.mu.Unlock()
	if !waitingAgain {
		sendNote()
	}
}

// Cleanup operations: remove waits and blocked state together under one lock
// so a concurrent newer generation can never be half-deleted. Any wait record
// currently in flight (sending == true) is marked canceled so sendWait sends
// the silent replacement as soon as the send returns.

func (c *corraldNotifier) clearAccount(userID int64, acct hostAccountID) []corraldReplacement {
	if userID <= 0 || acct.fingerprint == "" {
		return nil
	}
	var replacements []corraldReplacement

	c.mu.Lock()
	for k, w := range c.waits {
		if k.userID == userID && k.acct == acct {
			delete(c.waits, k)
			if ent, ok := c.blocked[k]; ok && ent.seq == w.seq {
				c.deleteBlockedLocked(k)
			}
			if w.sending {
				w.canceled = true
			} else if w.sent {
				replacements = append(replacements, corraldReplacement{
					key:     k,
					seq:     w.seq,
					tag:     w.tag,
					agent:   w.agent,
					agentZh: w.agentZh,
					where:   w.where,
				})
			}
		}
	}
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

	return replacements
}

func (c *corraldNotifier) dropUser(userID int64) []corraldReplacement {
	if userID <= 0 {
		return nil
	}
	var replacements []corraldReplacement

	c.mu.Lock()
	for k, w := range c.waits {
		if k.userID == userID {
			delete(c.waits, k)
			if w.sending {
				w.canceled = true
			} else if w.sent {
				replacements = append(replacements, corraldReplacement{
					key:     k,
					seq:     w.seq,
					tag:     w.tag,
					agent:   w.agent,
					agentZh: w.agentZh,
					where:   w.where,
				})
			}
		}
	}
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
	if s == nil || s.closed.Load() || s.notifier == nil {
		return false
	}
	ok := s.notifier.Send(ctx, userID, note)
	if ok && s.onCorraldNotifySend != nil {
		s.onCorraldNotifySend(userID, note)
	}
	return ok
}

// shutdownCorraldNotify marks the corrald notification path closed so no
// further events are processed and agentsWaiting immediately drops to 0, then
// sends silent replacements for already-sent alerts (and lets any in-flight
// sendWait finish its cancel replacement), bounded by stop and
// corraldShutdownReplaceTimeout so shutdown never stalls deployment.
func (s *Server) shutdownCorraldNotify(stop context.Context) {
	if s == nil {
		return
	}
	replacements, hasInFlight := s.corraldNotify.close()
	if (len(replacements) == 0 && !hasInFlight) || s.notifier == nil || s.closed.Load() {
		return
	}
	if stop == nil {
		stop = context.Background()
	}
	rctx, cancel := context.WithTimeout(stop, corraldShutdownReplaceTimeout)
	defer cancel()
	if rctx.Err() != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.corraldNotify.sendMu.Lock()
		defer s.corraldNotify.sendMu.Unlock()
		for _, r := range replacements {
			if rctx.Err() != nil || s.closed.Load() {
				return
			}
			note := buildCorraldReplacementNote(r.tag, r.agent, r.agentZh, r.where)
			s.sendCorraldNotification(rctx, r.key.userID, note)
		}
	}()
	select {
	case <-done:
	case <-rctx.Done():
	}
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
	if s == nil || s.notifier == nil || s.closed.Load() || len(replacements) == 0 {
		return
	}
	for _, r := range replacements {
		if s.closed.Load() {
			return
		}
		note := buildCorraldReplacementNote(r.tag, r.agent, r.agentZh, r.where)
		s.corraldNotify.sendReplacement(r.key, r.seq, func() bool {
			return s.sendCorraldNotification(context.Background(), r.key.userID, note)
		})
	}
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
// for (userID, acct) when a host record is deleted, unless the user still has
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

// onCorraldHostDisconnected immediately sends silent replacements and drops
// all corrald wait records and blocked state for any lost corrald connection
// (including hot updates and StateLost/reconnecting) or detached/paused last
// host alias on that account.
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
// "needs you" alerts (when no terminal herdr watcher covers that user's socket)
// and silent replacements when a pane that corrald alerted on leaves blocked or
// goes away. Nothing is announced from snapshots on (re)connect; an agent
// already blocked across a disconnect is not re-announced and its next
// transition alerts as usual.
//
// Accepted trade-off on daemon.resume replay: a pane that went blocked and then
// moved on during a disconnect may produce one stale needs-you on Resume
// replay, immediately followed by its silent replacement.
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
			repl, wasSent := s.corraldNotify.leaveBlocked(key)
			if !wasSent {
				continue
			}
			s.deliverCorraldLeaveBlocked(key, eligible[0], eligible, ev, repl)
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

	tag := corraldAlertTag(key.userID, key.acct, ev.Socket, ev.PaneID)
	agent, agentZh, where := agentAlertLabels(h.Name, ev.Workspace, ev.Label, ev.Agent)

	seq, res, warnCap := s.corraldNotify.enterBlocked(key, ev.TerminalID, ev.StateSeq, tag, agent, agentZh, where)
	if warnCap && s.log != nil {
		s.log.Warn("corrald notify: per-user blocked record cap reached; refusing new records", "user", key.userID, "cap", corraldMaxBlockedPerUser)
	}
	if res != enterBlockedOK {
		return
	}

	if s.isCorraldAgentWatched(key.userID, key.acct, ev.Socket, ev.PaneID) {
		return
	}

	// Re-check host connected, not shut down, and pane still blocked right before sending.
	if s.corraldNotify.isClosed() || !s.corraldEligibleAny(key.userID, hostIDs) {
		_, repl, wasSent := s.corraldNotify.clearIfSeq(key, seq)
		if wasSent && !s.corraldNotify.isClosed() {
			s.sendCorraldReplacements([]corraldReplacement{repl})
		}
		return
	}
	if !s.corraldNotify.isBlockedSeq(key, seq) {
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
	}, func(r corraldReplacement) bool {
		return s.sendCorraldNotification(context.Background(), r.key.userID, buildCorraldReplacementNote(r.tag, r.agent, r.agentZh, r.where))
	})
}

func (s *Server) deliverCorraldLeaveBlocked(key corraldAgentKey, primaryHostID int64, hostIDs []int64, ev proto.AgentStatusEventData, repl corraldReplacement) {
	if s.closed.Load() || !s.corraldEligibleAny(key.userID, hostIDs) {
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
	if s.closed.Load() || !s.corraldEligibleAny(key.userID, hostIDs) {
		return
	}

	agent, agentZh, where := agentAlertLabels(h.Name, ev.Workspace, ev.Label, ev.Agent)
	note := buildCorraldReplacementNote(repl.tag, agent, agentZh, where)
	s.corraldNotify.sendReplacement(key, repl.seq, func() bool {
		return s.sendCorraldNotification(context.Background(), key.userID, note)
	})
}
