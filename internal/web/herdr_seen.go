package web

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
)

var nextSeenRoundsID atomic.Uint64

// seenKeptFor: how long a look is kept (see seenRounds.kept).
const seenKeptFor = 30 * 24 * time.Hour

// seenRounds is what one watcher of a herdr server knows of the agents
// looked at on the agents page.
//
// herdr's "done" (finished, not looked at since) goes only with the pane
// focused in herdr, which would move the person's herdr elsewhere: read on
// a phone, an agent stayed "done" on every screen. Each status an agent
// comes to here is a round, numbered as they come (two in one millisecond
// are two; another agent session in the pane is another round); the browser
// marks the round of "done" it showed as seen, and while the agent is in
// that round it is told as idle. A word that comes late, for a round that
// is over, marks nothing.
//
// One watcher's own: it is told of a change before the snapshot that has
// it, so what it numbers is never behind itself (shared between watchers,
// one behind another undid what the other had noted). A terminal session
// is one watcher, whichever browsers show it.
//
// What was looked at is kept too (keep: by pane, its agent session and
// when), beyond this watcher's life: a watcher begun anew (the gateway
// started again, the session reconnected) numbers rounds anew, and an
// agent "done" since before it, looked at before, would show "done" again.
// What was kept before this watcher (prior) stands for a pane only until
// this watcher sees it other than "done" (from then on its rounds tell);
// and what went on while no one watched is told by the agent's log: a
// round more writes to it, so one whose log was last written (wrote, by
// the first look over the host after this watcher began, or after herdr
// came back, its clock put to the gateway's) no later than it was looked
// at, of the same agent session, is the "done" looked at. Until that look
// is back it is taken as looked at (a "done" told a few seconds late,
// rather than one looked at told anew); a log not found, or written since:
// "done". (When it was looked at is taken while it is still that round,
// and kept before it is noted: kept, or not noted.)
//
// Where herdr names its statuses (see statusMark), what was kept says which
// one was looked at, and a "done" since a watcher began is told by that
// instead: the same status of the same terminal is the one looked at, a
// later one is not, whether the agent's log is found or not (a Codex that
// keeps none open, say). A terminal begun again (herdr started anew) is
// told by the log, as before.
type seenRounds struct {
	id uint64 // monotonic watcher instance ID assigned by newSeenRounds
	// Lock order: seenRounds.mu may call back into herdrSockets.mu (via
	// sameSessionLocked -> paneSameClaudeProcess -> paneOf). NEVER acquire
	// seenRounds.mu while holding herdrSockets.mu.
	mu     sync.Mutex
	at     map[string]seenRound // pane → the round it is in
	seen   map[string]seenRound // pane → the round of "done" looked at
	n      int64
	waitN  int64  // monotonic wait-round counter (does not advance on late AgentSession backfill)
	poke   func() // (has the watcher's last summary go again)
	prior  map[string]store.AgentSeen
	keep   func(pane string, a store.AgentSeen) error
	looked bool             // (the first look over the host is back)
	wrote  map[string]int64 // (what it found: pane → its log last written, unix ms)
	lost   bool             // (herdr lost: what went on meanwhile is looked for once it is back)
	gen    int64            // (looks begun before herdr was last lost or back count for nothing)

	// A "done" that may be one looked at, over again (see recheck): last,
	// the latest look at each pane (this watcher's, or kept from before
	// it); left, when it last went from "done" to another status (unix
	// ms); pending, the round of "done" its log is to be read for; quiet,
	// the round its log said was the one looked at, with the mark it had
	// (another mark, the agent's state changed since: read again).
	last    map[string]store.AgentSeen
	left    map[string]int64
	turnAt  map[string]int64 // pane → when its current working turn began (unix ms)
	pending map[string]int64
	quiet   map[string]seenCheck

	// suppressed: pane → round of "done" that must stay idle (interrupted turn
	// or startup/no-user-turn screen, never "done"). suppressUntil arms a
	// round-bound user Stop/Esc interrupt for the immediate transition out of
	// fromRound; interrupted marks panes whose latest ended turn was interrupted
	// so sidebar/header show "已中断".
	suppressed    map[string]int64
	suppressUntil map[string]suppressArm
	interrupted   map[string]bool
	// unread: pane → round explicitly marked as unread by this user (persisted
	// via agent_seen.unread = 1 so it survives reload/reconnect and syncs across
	// devices until opened again or a new working/blocked turn begins).
	unread map[string]int64
	// unseenDone: pane → latest unread StatusDone round in this watcher that
	// has not been seen, suppressed, or followed by a new working/blocked turn.
	// Used by preserveUnreadDoneWithBg so an unread finished main turn with
	// independent background commands still shows the green unread dot alongside
	// the background count badge even if herdr flickers to StatusIdle.
	unseenDone map[string]seenRound
	// ver: pane → highest monotonic seen/unread write version accepted so far.
	// Out-of-order concurrent markSeen/markUnread completions with an older
	// version are ignored in memory (and rejected by SQLite WHERE excluded.version > version).
	ver            map[string]int64
	inFlightUnread map[string]int64
	// sameSession reports whether two session IDs for pane belong to the same
	// live process (across /branch or /clear) so seen/recheck/wait state is
	// preserved instead of being reset as a new occupant.
	sameSession func(pane, a, b string) bool
}

func (r *seenRounds) setSameSession(f func(pane, a, b string) bool) {
	r.mu.Lock()
	r.sameSession = f
	r.mu.Unlock()
}

func (r *seenRounds) sameSessionLocked(pane, a, b string) bool {
	if a == b {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	return r.sameSession != nil && r.sameSession(pane, a, b)
}

type suppressArm struct {
	fromRound int64
	until     time.Time
}

// seenCheck: a round of "done" whose log is read for, and its mark when
// it was asked for (see recheck).
type seenCheck struct {
	n    int64
	mark string
}

// seenAwayMax: how long an agent may be away from "done" and still be
// taken, back, for a "done" looked at over again if its log says so
// (see recheck). Longer, it was at work.
const seenAwayMax = 60 * time.Second

// recheck: herdr counts every change of an agent's state, not its turns'
// ends only. herdr 0.8 seen (11-15): a Codex finished on 11-12, looked at
// on 11-14 and nothing written since, was told anew at 09:13 (from
// "#2535" to "#2746", its screen and log as they were), when another
// client of its app-server daemon came in; looked at, it was "done" in
// For you again. So a "done" of a pane looked at before, back after a
// short while at another status (or first seen by this watcher, kept
// from before it, its mark not that looked at), is read for in its log:
// one not written since that look is the "done" looked at. Till that is
// read, and where its log is not known for sure, it is "done": a turn's
// end hidden is worse than one told twice. (herdr's count is the same for
// every agent's: Codex's and Claude Code's are read for, their logs known
// for sure; OpenCode's are not — see recheckSeen.)

type seenRound struct {
	status, session string
	n               int64
	waitRound       int64  // advances only on status change, non-empty mark change, or non-empty session switch
	at              int64  // (seen: when it was looked at, unix ms)
	mark            string // which status of herdr's, as its last summary said (see statusMark)
}

func (r *seenRounds) nextVerLocked(pane string) int64 {
	if r.ver == nil {
		r.ver = map[string]int64{}
	}
	v := store.NextSeenVersion(r.ver[pane], time.Now())
	r.ver[pane] = v
	return v
}

// clearUnreadOnActiveLocked clears any in-memory or prior unread flag for pane
// when a new working/blocked turn starts and returns a DB persistence closure
// (to run outside r.mu) so the cleared unread cannot resurrect after restart.
func (r *seenRounds) clearUnreadOnActiveLocked(pane, session, mark string) func() {
	_, hasU := r.unread[pane]
	p, hasP := r.prior[pane]
	hadPriorUnread := hasP && p.Unread
	delete(r.unread, pane)
	if hadPriorUnread {
		delete(r.prior, pane)
	}
	if !hasU && !hadPriorUnread {
		return nil
	}
	keep := r.keep
	if keep == nil {
		return nil
	}
	if session == "" {
		session = p.Session
	}
	if mark == "" {
		mark = p.Mark
	}
	ver := r.nextVerLocked(pane)
	rec := store.AgentSeen{
		Session: session,
		At:      time.Now().UnixMilli(),
		Mark:    mark,
		Unread:  false,
		Version: ver,
	}
	return func() {
		_ = keep(pane, rec)
	}
}

// unreadPriorMatchesLocked reports whether a persisted prior unread record k
// still applies to the current idle/done agent state (matching session, and
// matching herdr mark / log write time so a stale unread from an earlier round
// never attaches to a newer round).
func (r *seenRounds) unreadPriorMatchesLocked(pane string, k store.AgentSeen, session, mark string) bool {
	if !k.Unread || !r.sameSessionLocked(pane, k.Session, session) {
		return false
	}
	if k.Mark != "" && mark != "" && k.Mark != mark {
		return false
	}
	if r.looked && k.At > 0 && r.wrote[pane] > k.At {
		return false
	}
	return true
}

// changed: pane's agent went to status to (gone: forgotten). session is
// the agent session the change says, "" where it says none (the one noted
// stands).
func (r *seenRounds) changed(pane, to, session string) {
	r.mu.Lock()
	var persistClear func()
	if to == herdr.StatusGone {
		r.forget(pane)
		r.mu.Unlock()
		return
	}
	was, ok := r.at[pane]
	if session == "" {
		session = was.session
	}
	if to != herdr.StatusDone {
		if k, hasP := r.prior[pane]; !hasP || !k.Unread {
			delete(r.prior, pane)
		}
	}
	if to == herdr.StatusWorking || to == herdr.StatusBlocked {
		persistClear = r.clearUnreadOnActiveLocked(pane, session, was.mark)
	}
	if ok && was.status == to && r.sameSessionLocked(pane, was.session, session) {
		if session != "" && was.session != session {
			was.session = session
			r.at[pane] = was
		}
		r.mu.Unlock()
		if persistClear != nil {
			go persistClear()
		}
		return
	}
	if !ok || was.status != to || !r.sameSessionLocked(pane, was.session, session) {
		r.next(pane, to, session, "")
	}
	r.mu.Unlock()
	if persistClear != nil {
		go persistClear()
	}
}

// (With r.mu held.)
func (r *seenRounds) next(pane, status, session, mark string) seenRound {
	if r.at == nil {
		r.at = map[string]seenRound{}
	}
	was, had := r.at[pane]
	now := time.Now().UnixMilli()
	if had && was.status == herdr.StatusDone && status != herdr.StatusDone {
		setMs(&r.left, pane, now)
	}
	if !had || !r.sameSessionLocked(pane, was.session, session) {
		setMs(&r.turnAt, pane, now)
	} else if status == herdr.StatusWorking && was.status != herdr.StatusWorking && was.status != herdr.StatusBlocked {
		setMs(&r.turnAt, pane, now)
	} else if status == herdr.StatusDone && r.turnAt[pane] == 0 {
		setMs(&r.turnAt, pane, now)
	}
	waitRound := was.waitRound
	sessionSwitched := was.session != "" && session != "" && !r.sameSessionLocked(pane, was.session, session)
	markChanged := was.mark != "" && mark != "" && was.mark != mark
	if !had || waitRound == 0 || was.status != status || sessionSwitched || markChanged {
		r.waitN++
		waitRound = r.waitN
	}
	r.n++
	x := seenRound{status: status, session: session, n: r.n, waitRound: waitRound, mark: mark}
	r.at[pane] = x
	delete(r.quiet, pane) // (of a round over)
	if status == herdr.StatusWorking || status == herdr.StatusBlocked {
		delete(r.interrupted, pane)
		delete(r.suppressUntil, pane)
		delete(r.unread, pane)
		delete(r.unseenDone, pane)
	}
	if sessionSwitched {
		delete(r.unseenDone, pane)
	}
	if status == herdr.StatusIdle {
		if arm, armed := r.suppressUntil[pane]; armed {
			delete(r.suppressUntil, pane)
			if had && was.n == arm.fromRound && time.Now().Before(arm.until) {
				if r.interrupted == nil {
					r.interrupted = map[string]bool{}
				}
				r.interrupted[pane] = true
			}
		}
	}
	if status == herdr.StatusDone {
		if arm, armed := r.suppressUntil[pane]; armed {
			delete(r.suppressUntil, pane)
			if had && was.n == arm.fromRound && time.Now().Before(arm.until) {
				setMs(&r.suppressed, pane, x.n)
				if r.interrupted == nil {
					r.interrupted = map[string]bool{}
				}
				r.interrupted[pane] = true
			}
		}
		// (Back to "done" soon, or first seen with a look kept from before
		// this watcher whose mark is not the one looked at: its log is read
		// for whether it is the one looked at. See recheck.)
		left, away := r.left[pane]
		k, kept := r.prior[pane]
		sameMark := kept && r.sameSessionLocked(pane, k.Session, session) && sameTerminal(k.Mark, mark) && k.Mark == mark
		if l, ok := r.last[pane]; ok && r.sameSessionLocked(pane, l.Session, session) && (had && away && now-left <= seenAwayMax.Milliseconds() || !had && kept && !sameMark) {
			setMs(&r.pending, pane, x.n)
		}
		delete(r.left, pane)
		// Only record unseenDone eagerly for a live completion transitioned
		// from working/blocked within this watcher (with no prior seen record
		// or pending recheck); initial/reconnected done snapshots are recorded
		// in withSeen only if they survive prior/seen/suppressed/quiet checks.
		_, hasPrior := r.prior[pane]
		if had && !hasPrior && (was.status == herdr.StatusWorking || was.status == herdr.StatusBlocked) && r.suppressed[pane] != x.n && r.pending[pane] != x.n {
			if r.unseenDone == nil {
				r.unseenDone = map[string]seenRound{}
			}
			r.unseenDone[pane] = x
		}
	}
	return x
}

// forget: pane is gone. (With r.mu held.)
func (r *seenRounds) forget(pane string) {
	delete(r.at, pane)
	delete(r.seen, pane)
	delete(r.prior, pane)
	delete(r.last, pane)
	delete(r.left, pane)
	delete(r.turnAt, pane)
	delete(r.pending, pane)
	delete(r.quiet, pane)
	delete(r.suppressed, pane)
	delete(r.suppressUntil, pane)
	delete(r.interrupted, pane)
	delete(r.unread, pane)
	delete(r.unseenDone, pane)
}

// suppressDoneRound suppresses pane's "done" round ONLY when round > 0 and pane
// is still at that exact round in StatusDone. Must only be called through
// Server.maySuppressDone.
func (r *seenRounds) suppressDoneRound(pane string, round int64) bool {
	if r == nil || pane == "" || round <= 0 {
		return false
	}
	r.mu.Lock()
	x, ok := r.at[pane]
	if !ok || x.status != herdr.StatusDone || x.n != round {
		r.mu.Unlock()
		return false
	}
	poked := false
	if r.suppressed[pane] != x.n {
		setMs(&r.suppressed, pane, x.n)
		poked = true
	}
	delete(r.unseenDone, pane)
	poke := r.poke
	r.mu.Unlock()
	if poked && poke != nil {
		poke()
	}
	return true
}

// markInterruptedRound suppresses pane's "done" round and marks the pane as
// interrupted ONLY when round > 0 and pane is still at that exact originating
// round. When pane is currently working/blocked at round, it only arms the
// immediate next transition out of round when armNext is true (explicit live
// user Stop/Esc); otherwise working/blocked rounds are rejected. Must only be
// called through Server.mayMarkRoundInterrupted.
func (r *seenRounds) markInterruptedRound(pane string, round int64, armNext bool) bool {
	if r == nil || pane == "" || round <= 0 {
		return false
	}
	r.mu.Lock()
	x, ok := r.at[pane]
	if !ok || x.n != round {
		r.mu.Unlock()
		return false
	}
	if x.status == herdr.StatusWorking || x.status == herdr.StatusBlocked {
		if !armNext {
			r.mu.Unlock()
			return false
		}
		if r.suppressUntil == nil {
			r.suppressUntil = map[string]suppressArm{}
		}
		r.suppressUntil[pane] = suppressArm{fromRound: round, until: time.Now().Add(20 * time.Second)}
		r.mu.Unlock()
		return true
	}
	poked := false
	if x.status == herdr.StatusDone && r.suppressed[pane] != x.n {
		setMs(&r.suppressed, pane, x.n)
		poked = true
	}
	delete(r.unseenDone, pane)
	if r.interrupted == nil {
		r.interrupted = map[string]bool{}
	}
	if !r.interrupted[pane] {
		r.interrupted[pane] = true
		poked = true
	}
	delete(r.suppressUntil, pane)
	poke := r.poke
	r.mu.Unlock()
	if poked && poke != nil {
		poke()
	}
	return true
}

// clearSuppress clears any pending next-done suppression and interrupted badge
// for pane (e.g. when a new user message is sent so a real work turn is never
// suppressed).
func (r *seenRounds) clearSuppress(pane string) {
	if r == nil || pane == "" {
		return
	}
	r.mu.Lock()
	delete(r.suppressUntil, pane)
	poked := r.interrupted[pane]
	delete(r.interrupted, pane)
	poke := r.poke
	r.mu.Unlock()
	if poked && poke != nil {
		poke()
	}
}

// isSuppressed reports whether pane's round of "done" was suppressed as an
// interrupted turn or startup/trust dialog.
func (r *seenRounds) isSuppressed(pane string, round int64) bool {
	if r == nil || pane == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if round > 0 && r.suppressed[pane] == round {
		return true
	}
	return false
}

// isPriorSeenOrSuppressed reports whether a raw StatusDone pane should NOT
// create a brand-new inbox delivery because it was suppressed (interrupted /
// startup / compaction-only) or was already marked seen prior to this watcher
// (or confirmed quiet by log recheck). Note: a pane marked seen IN THIS WATCHER
// (r.seen) is intentionally NOT skipped so non-destructive metadata enrichment
// still applies to its existing delivery row.
func (r *seenRounds) isPriorSeenOrSuppressed(pane string, round int64, session, mark string) bool {
	if r == nil || pane == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.interrupted[pane] {
		return true
	}
	if round > 0 && r.suppressed[pane] == round {
		return true
	}
	if k, ok := r.prior[pane]; ok && !k.Unread && r.sameSessionLocked(pane, k.Session, session) {
		if sameTerminal(k.Mark, mark) {
			if k.Mark == mark {
				return true
			}
		} else if !r.looked || (r.wrote[pane] > 0 && r.wrote[pane] <= k.At) {
			return true
		}
	}
	if q, ok := r.quiet[pane]; ok && round > 0 && q.n == round && q.mark == mark {
		return true
	}
	return false
}

func setMs(m *map[string]int64, k string, v int64) {
	if *m == nil {
		*m = map[string]int64{}
	}
	(*m)[k] = v
}

// toCheck: the panes whose log is to be read (see recheck), by the round
// of "done" each is to be read for.
// gen: the reads', for checked. (None while herdr is lost.)
func (r *seenRounds) toCheck() (map[string]seenCheck, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pending) == 0 || r.lost {
		return nil, r.gen
	}
	out := make(map[string]seenCheck, len(r.pending))
	for p, n := range r.pending {
		out[p] = seenCheck{n: n, mark: r.at[p].mark}
	}
	return out, r.gen
}

// checked takes in what pane's log said for its round of "done" round:
// when it was last written (unix ms, the gateway's clock), no earlier than
// lo and no later than hi (a clock in seconds: the second's first and last
// millisecond; 0: not known). Not written since pane was last looked at: that round is told
// as the one looked at. (Asked for a round no longer the pane's: nothing.
// Read before herdr was last lost or back, gen not the rounds': nothing,
// and it is read again.)
func (r *seenRounds) checked(pane string, c seenCheck, lo, hi, gen int64) {
	r.mu.Lock()
	if r.lost || gen != r.gen {
		r.mu.Unlock()
		return
	}
	x, ok := r.at[pane]
	if ok && x.n == c.n && x.mark != c.mark {
		r.mu.Unlock() // (its state changed while it was read: read again)
		return
	}
	if r.pending[pane] == c.n {
		delete(r.pending, pane)
	}
	l, looked := r.last[pane]
	if !ok || x.n != c.n || x.status != herdr.StatusDone || !looked || !r.sameSessionLocked(pane, l.Session, x.session) || lo <= 0 || hi < lo {
		r.mu.Unlock()
		return
	}
	if lo > l.At {
		// (Written since it was looked at: the look of its round, or kept
		// from before and told by an older read of its log, is of before —
		// unless herdr's own terminal+seq mark is still the exact one looked
		// at, e.g. when an idle agent touches its log file without a new turn.)
		if k, hasPrior := r.prior[pane]; hasPrior && r.sameSessionLocked(pane, k.Session, x.session) && sameTerminal(k.Mark, x.mark) && k.Mark == x.mark {
			r.mu.Unlock()
			return
		}
		delete(r.prior, pane)
		if sn, ok := r.seen[pane]; ok && sn.n == x.n {
			delete(r.seen, pane)
		}
		poke := r.poke
		r.mu.Unlock()
		if poke != nil {
			poke()
		}
		return
	}
	if hi > l.At { // (that second, before or after it was looked at: not told)
		r.mu.Unlock()
		return
	}
	if r.quiet == nil {
		r.quiet = map[string]seenCheck{}
	}
	r.quiet[pane] = c
	delete(r.unseenDone, pane)
	poke := r.poke
	r.mu.Unlock()
	if poke != nil {
		poke()
	}
}

// number gives each agent of sum its round: a status or an agent session
// other than the one noted begins another. old: the summary is of a
// snapshot no longer current (herdr lost); it notes nothing, and an agent
// not as noted has no round.
func (r *seenRounds) number(sum *herdrSummary, old bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	here := map[string]bool{}
	var persistClears []func()
	for i := range sum.Workspaces {
		for j := range sum.Workspaces[i].Agents {
			a := &sum.Workspaces[i].Agents[j]
			if a.Exited {
				// Exited instances manage their own monotonic round and seen/unread
				// state by instance_id (see exited_agents.go / herdr.go) so they
				// never collide with live panes sharing the same pane_id.
				continue
			}
			here[a.PaneID] = true
			if !old && a.Status != herdr.StatusDone {
				if k, ok := r.prior[a.PaneID]; !ok || !k.Unread {
					delete(r.prior, a.PaneID)
				}
			}
			if !old && (a.Status == herdr.StatusWorking || a.Status == herdr.StatusBlocked) {
				if fn := r.clearUnreadOnActiveLocked(a.PaneID, a.Session, a.Mark); fn != nil {
					persistClears = append(persistClears, fn)
				}
			}
			x, ok := r.at[a.PaneID]
			if ok && x.status == a.Status && x.session != a.Session && r.sameSessionLocked(a.PaneID, x.session, a.Session) {
				if !old {
					x.session = a.Session
					r.at[a.PaneID] = x
				}
			} else if !ok || x.status != a.Status || x.session != a.Session {
				if old {
					continue
				}
				x = r.next(a.PaneID, a.Status, a.Session, a.Mark)
			}
			if !old && a.Mark != "" && x.mark != a.Mark {
				was := x.mark
				x.mark = a.Mark // (the latest: a look keeps what it was when looked at)
				if was != "" {
					r.waitN++
					x.waitRound = r.waitN
				}
				r.at[a.PaneID] = x
				if was == "" {
					if k, kept := r.prior[a.PaneID]; kept && r.sameSessionLocked(a.PaneID, k.Session, x.session) && sameTerminal(k.Mark, a.Mark) && k.Mark == a.Mark {
						delete(r.pending, a.PaneID)
					}
				}
				// (Its state changed with no status between told — two
				// changes in one snapshot, say: what its log said is of
				// before, and a look stands only till its log is read and
				// says written since; read again. See recheck.)
				q, quiet := r.quiet[a.PaneID]
				l, looked := r.last[a.PaneID]
				if quiet && q.mark != a.Mark || was != "" && x.status == herdr.StatusDone && looked && r.sameSessionLocked(a.PaneID, l.Session, x.session) {
					delete(r.quiet, a.PaneID)
					setMs(&r.pending, a.PaneID, x.n)
				}
			}
			a.Round = x.n
		}
	}
	if old {
		return
	}
	if r.lost {
		r.lost = false // (back: a look begun from now)
		r.gen++
	}
	for p := range r.at {
		if !here[p] {
			delete(r.at, p)
			delete(r.seen, p)
			delete(r.left, p)
			delete(r.turnAt, p)
			delete(r.pending, p)
			delete(r.quiet, p)
			delete(r.suppressed, p)
			delete(r.suppressUntil, p)
			delete(r.interrupted, p)
			delete(r.unread, p)
			delete(r.unseenDone, p)
		}
	}
	for _, fn := range persistClears {
		go fn()
	}
}

func (r *seenRounds) isMarkedUnreadLocked(pane string, x seenRound) bool {
	if u, ok := r.unread[pane]; ok && u == x.n && x.n != 0 && (x.status == herdr.StatusIdle || x.status == herdr.StatusDone) {
		return true
	}
	if k, ok := r.prior[pane]; ok && r.unreadPriorMatchesLocked(pane, k, x.session, x.mark) && (x.status == herdr.StatusIdle || x.status == herdr.StatusDone) {
		return true
	}
	return false
}

// markSeen notes pane's agent looked at in its round of "done" round, of
// that agent session, and has the summary go again; false, nothing noted:
// that is not the round it is in.
func (r *seenRounds) markSeen(pane string, round int64, session string) (bool, error) {
	marked, _, err := r.markSeenWithSource(pane, round, session)
	return marked, err
}

// markSeenWithSource behaves like markSeen and also reports whether the pane
// itself was in herdr StatusDone (vs. only locally marked unread on an idle
// pane) so callers avoid mutating shared herdr focus when only clearing a
// per-user unread flag.
func (r *seenRounds) markSeenWithSource(pane string, round int64, session string) (marked bool, wasHerdrDone bool, err error) {
	r.mu.Lock()
	x, ok := r.at[pane]
	markedUnread := ok && (r.isMarkedUnreadLocked(pane, x) || r.inFlightUnread[pane] > 0)
	unseenBg, hasUnseenBg := r.unseenDone[pane]
	matchUnseenBg := ok && hasUnseenBg && x.status == herdr.StatusIdle && unseenBg.n == round && r.sameSessionLocked(pane, unseenBg.session, session) && r.sameSessionLocked(pane, x.session, unseenBg.session)
	if !ok || (!matchUnseenBg && ((x.status != herdr.StatusDone && !markedUnread) || x.n != round || !r.sameSessionLocked(pane, x.session, session))) {
		r.mu.Unlock()
		return false, false, nil
	}
	if matchUnseenBg {
		x = unseenBg
	}
	wasHerdrDone = x.status == herdr.StatusDone
	ver := r.nextVerLocked(pane)
	k := store.AgentSeen{Session: x.session, At: time.Now().UnixMilli(), Mark: x.mark, Unread: false, Version: ver}
	keep, gen := r.keep, r.gen
	r.mu.Unlock()
	if keep != nil {
		if err := keep(pane, k); err != nil {
			return false, false, err
		}
	}
	r.mu.Lock()
	// Reject stale completion if a newer concurrent markSeen/markUnread superseded ver.
	if r.ver[pane] != ver {
		r.mu.Unlock()
		return false, false, nil
	}
	y, ok := r.at[pane]
	curUnseen, hasCurUnseen := r.unseenDone[pane]
	staleUnseenBg := matchUnseenBg && (!hasCurUnseen || curUnseen.n != x.n || !r.sameSessionLocked(pane, curUnseen.session, x.session))
	if !ok || (!matchUnseenBg && y.n != x.n) || (matchUnseenBg && ((y.status != herdr.StatusIdle && y.n != x.n) || staleUnseenBg)) { // (its mark may have been filled in meanwhile: the same round)
		r.mu.Unlock()
		return false, false, nil // (another round meanwhile: what was kept is of before it)
	}
	delete(r.unread, pane)
	if hasCurUnseen && curUnseen.n == x.n && r.sameSessionLocked(pane, curUnseen.session, x.session) {
		delete(r.unseenDone, pane)
	}
	if p, hasPrior := r.prior[pane]; hasPrior && p.Unread {
		delete(r.prior, pane)
	}
	// (Another mark than it had while it was kept: its state changed
	// meanwhile, the look taken all the same; its log read for, as for a
	// mark moved on after it — see number and recheck.)
	moved := x.mark != "" && y.mark != x.mark
	if r.lost || r.gen != gen {
		// (herdr lost, or lost and back, since it was asked: its round may
		// be over unseen; told by the look, as what was kept before.)
		if p, ok := r.prior[pane]; !ok || p.Version <= k.Version {
			if r.prior == nil {
				r.prior = map[string]store.AgentSeen{}
			}
			r.prior[pane] = k
		}
	} else if was, ok := r.seen[pane]; !ok || was.n != x.n || was.at < k.At { // (two at once: the later stands)
		if r.seen == nil {
			r.seen = map[string]seenRound{}
		}
		x.at = k.At
		r.seen[pane] = x
	}
	if moved && y.status == herdr.StatusDone {
		setMs(&r.pending, pane, y.n)
	}
	if l, ok := r.last[pane]; !ok || l.Version <= k.Version { // (of its round still: see recheck)
		if r.last == nil {
			r.last = map[string]store.AgentSeen{}
		}
		r.last[pane] = k
	}
	poke := r.poke
	r.mu.Unlock()
	if poke != nil {
		poke()
	}
	return true, wasHerdrDone, nil
}

// markUnread explicitly marks a completed/idle pane as unread for this user,
// persists it via keep with a monotonic version, and notifies subscribers so
// all devices show it unread without touching shared herdr focus state.
func (r *seenRounds) markUnread(pane, session string) (bool, error) {
	r.mu.Lock()
	x, ok := r.at[pane]
	if !ok || (x.status != herdr.StatusIdle && x.status != herdr.StatusDone) {
		r.mu.Unlock()
		return false, nil
	}
	if session != "" && x.session != "" && !r.sameSessionLocked(pane, x.session, session) {
		r.mu.Unlock()
		return false, nil
	}
	now := time.Now().UnixMilli()
	if l, ok := r.last[pane]; ok && l.At >= now {
		now = l.At + 1
	}
	ver := r.nextVerLocked(pane)
	if r.inFlightUnread == nil {
		r.inFlightUnread = map[string]int64{}
	}
	r.inFlightUnread[pane] = ver
	k := store.AgentSeen{Session: x.session, At: now, Mark: x.mark, Unread: true, Version: ver}
	keep := r.keep
	r.mu.Unlock()
	if keep != nil {
		if err := keep(pane, k); err != nil {
			r.mu.Lock()
			if r.inFlightUnread[pane] == ver {
				delete(r.inFlightUnread, pane)
			}
			r.mu.Unlock()
			return false, err
		}
	}
	r.mu.Lock()
	if r.inFlightUnread[pane] == ver {
		delete(r.inFlightUnread, pane)
	}
	if r.ver[pane] != ver {
		r.mu.Unlock()
		return false, nil
	}
	y, ok := r.at[pane]
	if !ok || y.n != x.n || (y.status != herdr.StatusIdle && y.status != herdr.StatusDone) {
		r.mu.Unlock()
		return false, nil
	}
	delete(r.seen, pane)
	delete(r.quiet, pane)
	delete(r.suppressed, pane)
	if r.prior == nil {
		r.prior = map[string]store.AgentSeen{}
	}
	r.prior[pane] = k
	setMs(&r.unread, pane, y.n)
	poke := r.poke
	r.mu.Unlock()
	if poke != nil {
		poke()
	}
	return true, nil
}

// current: the round pane is in.
func (r *seenRounds) current(pane string) (seenRound, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	x, ok := r.at[pane]
	return x, ok
}

// snapshotAll returns a point-in-time map of paneID -> current round number so
// callers (such as herdrSockets.decorateExitsWithServer) can read rounds BEFORE
// acquiring herdrSockets.mu and avoid lock-order inversion.
func (r *seenRounds) snapshotAll() map[string]int64 {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.at) == 0 {
		return nil
	}
	out := make(map[string]int64, len(r.at))
	for pane, x := range r.at {
		out[pane] = x.n
	}
	return out
}

// turnStart returns when pane's current working turn began (unix ms on the
// gateway clock), or 0 when not recorded.
func (r *seenRounds) turnStart(pane string) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.turnAt[pane]
}

// newSeenRounds: prior, what was kept of what was looked at before this
// watcher; keep, how to keep more (as it is looked at, before it is said
// noted).
func newSeenRounds(prior map[string]store.AgentSeen, keep func(pane string, a store.AgentSeen) error) *seenRounds {
	last := make(map[string]store.AgentSeen, len(prior))
	ver := make(map[string]int64, len(prior))
	for p, k := range prior {
		last[p] = k
		if k.Version > 0 {
			ver[p] = k.Version
		}
	}
	return &seenRounds{id: nextSeenRoundsID.Add(1), prior: prior, keep: keep, last: last, ver: ver}
}

// wantsLook: a look over the host is wanted for what was kept (see
// seenRounds): there is some, the first look (since herdr came back) is
// not back, and herdr is not lost. gen: the look's, for lookedOver.
func (r *seenRounds) wantsLook() (bool, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.prior) > 0 && !r.looked && !r.lost, r.gen
}

// lostHerdr: herdr is lost; what went on meanwhile is looked for again once
// it is back (see number). What this watcher saw looked at goes with what
// was kept before: a round while it was lost would come back as the same.
func (r *seenRounds) lostHerdr() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for p, x := range r.seen {
		if k, ok := r.prior[p]; !ok || k.At < x.at {
			if r.prior == nil {
				r.prior = map[string]store.AgentSeen{}
			}
			r.prior[p] = store.AgentSeen{Session: x.session, At: x.at, Mark: x.mark}
		}
		delete(r.seen, p)
	}
	// (What a log said is of before: a round told by it is read for again
	// once herdr is back, a turn ended meanwhile in the same round.)
	for p, q := range r.quiet {
		if _, ok := r.pending[p]; !ok {
			setMs(&r.pending, p, q.n)
		}
	}
	r.quiet = nil
	r.lost, r.looked, r.wrote = true, false, nil
	r.gen++
}

// lookedOver takes in the first look over the host (nil: it failed, no
// log known) begun as gen, and has the summary go again.
func (r *seenRounds) lookedOver(wrote map[string]int64, gen int64) {
	r.mu.Lock()
	if r.looked || r.lost || gen != r.gen {
		r.mu.Unlock()
		return
	}
	r.looked, r.wrote = true, wrote
	poke := r.poke
	r.mu.Unlock()
	if poke != nil {
		poke()
	}
}

// lookedBefore: a, "done" now, is the "done" k was kept of — told by
// herdr's marks where both are of one terminal, else by its log. (With
// r.mu held.)
func (r *seenRounds) lookedBefore(k store.AgentSeen, a herdrAgent) bool {
	if sameTerminal(k.Mark, a.Mark) {
		return k.Mark == a.Mark
	}
	return !r.looked || r.wrote[a.PaneID] > 0 && r.wrote[a.PaneID] <= k.At
}

func (r *seenRounds) setPoke(f func()) {
	r.mu.Lock()
	r.poke = f
	r.mu.Unlock()
}

// withSeen is sum as it is told: an agent "done" in a round looked at,
// idle. (At the moment it goes out, so that no summary made before a look,
// and sent after it, says otherwise.)
func (r *seenRounds) withSeen(sum herdrSummary) herdrSummary {
	r.mu.Lock()
	defer r.mu.Unlock()
	ws := make([]herdrWorkspace, len(sum.Workspaces))
	for i, w := range sum.Workspaces {
		w.Agents = append(make([]herdrAgent, 0, len(w.Agents)), w.Agents...) // (none: [], not null)
		for j, a := range w.Agents {
			if a.Exited {
				continue
			}
			if u, ok := r.unread[a.PaneID]; ok && u == a.Round && a.Round != 0 && (a.Status == herdr.StatusIdle || a.Status == herdr.StatusDone) {
				w.Agents[j].Status = herdr.StatusDone
				continue
			}
			if k, ok := r.prior[a.PaneID]; ok && r.unreadPriorMatchesLocked(a.PaneID, k, a.Session, a.Mark) && (a.Status == herdr.StatusIdle || a.Status == herdr.StatusDone) {
				w.Agents[j].Status = herdr.StatusDone
				continue
			}
			if r.interrupted[a.PaneID] && a.Status != herdr.StatusWorking && a.Status != herdr.StatusBlocked {
				if a.Status == herdr.StatusDone {
					w.Agents[j].Status = herdr.StatusIdle
				}
				w.Agents[j].Interrupted = true
				continue
			}
			if a.Status != herdr.StatusDone {
				continue
			}
			if x, ok := r.seen[a.PaneID]; ok && x.n == a.Round && r.sameSessionLocked(a.PaneID, x.session, a.Session) {
				w.Agents[j].Status = herdr.StatusIdle
				if u, has := r.unseenDone[a.PaneID]; has && u.n == a.Round {
					delete(r.unseenDone, a.PaneID)
				}
			} else if sup, ok := r.suppressed[a.PaneID]; ok && sup == a.Round && a.Round != 0 {
				w.Agents[j].Status = herdr.StatusIdle // (interrupted turn or startup/no-user-turn screen: never "done")
				if u, has := r.unseenDone[a.PaneID]; has && u.n == a.Round {
					delete(r.unseenDone, a.PaneID)
				}
			} else if k, ok := r.prior[a.PaneID]; ok && !k.Unread && r.sameSessionLocked(a.PaneID, k.Session, a.Session) && r.lookedBefore(k, a) {
				w.Agents[j].Status = herdr.StatusIdle // (looked at before this watcher: see seenRounds)
				if u, has := r.unseenDone[a.PaneID]; has && u.n == a.Round {
					delete(r.unseenDone, a.PaneID)
				}
			} else if q, ok := r.quiet[a.PaneID]; ok && q.n == a.Round && q.mark == a.Mark && a.Round != 0 {
				w.Agents[j].Status = herdr.StatusIdle // (its log not written since it was looked at: see recheck)
				if u, has := r.unseenDone[a.PaneID]; has && u.n == a.Round {
					delete(r.unseenDone, a.PaneID)
				}
			} else if cur, ok := r.at[a.PaneID]; ok && cur.status == herdr.StatusDone && cur.n == a.Round && a.Round != 0 {
				if r.unseenDone == nil {
					r.unseenDone = map[string]seenRound{}
				}
				r.unseenDone[a.PaneID] = cur
			}
		}
		ws[i] = w
	}
	sum.Workspaces = ws
	return sum
}

// preserveUnreadDoneWithBg keeps the green unread "done" indicator alive
// alongside the background command count badge when a main turn has already
// produced an unread final reply and only independent background commands
// remain running (no pending native subagent wakeup, a.Bg == ""), even if
// herdr briefly transitions the pane from StatusDone to StatusIdle before the
// user views it. Once markSeen runs, unseenDone is cleared so the green dot
// disappears while the background command badge persists until commands exit.
func (r *seenRounds) preserveUnreadDoneWithBg(sum *herdrSummary) {
	if r == nil || sum == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.unseenDone) == 0 {
		return
	}
	for i := range sum.Workspaces {
		for j := range sum.Workspaces[i].Agents {
			a := &sum.Workspaces[i].Agents[j]
			if a.Exited || a.Interrupted || a.Status != herdr.StatusIdle {
				continue
			}
			// Distinguish independent background commands (a.BgCmds > 0 with no
			// pending native subagent wakeup) from subagent-waiting turns.
			if a.BgCmds <= 0 || a.Bg != "" {
				continue
			}
			u, ok := r.unseenDone[a.PaneID]
			if !ok || u.n == 0 || !r.sameSessionLocked(a.PaneID, u.session, a.Session) {
				continue
			}
			if r.suppressed[a.PaneID] == u.n {
				continue
			}
			if x, ok := r.seen[a.PaneID]; ok && x.n == u.n && r.sameSessionLocked(a.PaneID, x.session, a.Session) {
				continue
			}
			if k, ok := r.prior[a.PaneID]; ok && !k.Unread && r.sameSessionLocked(a.PaneID, k.Session, a.Session) && r.lookedBefore(k, *a) {
				continue
			}
			if q, ok := r.quiet[a.PaneID]; ok && q.n == u.n && q.mark == u.mark {
				continue
			}
			a.Status = herdr.StatusDone
			a.Round = u.n
		}
	}
}
