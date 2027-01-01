package web

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// Work a Claude Code agent left running when its turn ended.
//
// herdr says an agent is done when its turn is over, subagents it sent off
// on their own still at work: those come back with a notice that starts
// another turn by itself, and the work is not over until they have. Claude
// Code writes, as each turn ends, how many such subagents are still out
// (system:turn_duration, pendingBackgroundAgentCount; left out when none).
// So when a Claude pane comes to done (or idle) in herdr, the end of its log
// is read once: with subagents out it is "working in the background", not
// done — no "finished" alert, not among those to look at. A subagent coming
// back starts a turn (working), whose end is read again. Commands left
// running in the background (a dev server) hold nothing up: they may run
// for good.
//
// Read: on the change to done or idle; for one already so when the watch
// begins (or another agent session in the pane); and once a minute, for
// one said to have subagents out, to catch a turn missed. A turn's record
// is told from the last one's by its uuid: one not written yet when read
// is read again, a little later, three times at most (then not known, and
// held up for nothing).

// bgRetry: how long before a log is read again for a turn's record not
// written yet (a variable for the tests).
var bgRetry = 1500 * time.Millisecond

// bgRecheck: how often one said to have subagents out is read again (a
// variable for the tests).
var bgRecheck = time.Minute

const (
	bgChecking = "checking" // read for, not known yet
	bgNone     = "none"     // nothing left out
	bgRunning  = "running"  // subagents out (bgN of them)
	bgUnknown  = "unknown"  // could not be told
	bgMoved    = "moved"    // (await only) worked again, or another session, meanwhile

	bgTries              = 3
	bgTail               = 64 << 10  // of each log
	bgFar                = 512 << 10 // of one whose end had no turn record (what came after the turn: request records, a compaction while idle)
	bgBatch              = 12        // logs read in one go
	bgWait               = 5 * time.Second
	maxBgTaken           = 256
	maxMarkersPerSession = 32
)

// seenMarkerSet tracks recently consumed marker keys (such as compact_boundary /
// idle informational UUIDs, or compact failure row UUIDs) per session with a
// bounded FIFO window per session so the same marker can never be consumed twice.
type seenMarkerSet struct {
	bySession map[string][]string
}

func (s *seenMarkerSet) hasAny(session string, keys []string) bool {
	if s == nil || session == "" || len(keys) == 0 || len(s.bySession) == 0 {
		return false
	}
	seen := s.bySession[session]
	if len(seen) == 0 {
		return false
	}
	for _, k := range keys {
		if k == "" {
			continue
		}
		for _, prev := range seen {
			if prev == k {
				return true
			}
		}
	}
	return false
}

func (s *seenMarkerSet) addAll(session string, keys []string) {
	if s == nil || session == "" || len(keys) == 0 {
		return
	}
	if s.bySession == nil {
		s.bySession = map[string][]string{}
	}
	seen := s.bySession[session]
	for _, k := range keys {
		if k == "" {
			continue
		}
		dup := false
		for _, prev := range seen {
			if prev == k {
				dup = true
				break
			}
		}
		if !dup {
			seen = append(seen, k)
		}
	}
	if len(seen) > maxMarkersPerSession {
		seen = append([]string(nil), seen[len(seen)-maxMarkersPerSession:]...)
	}
	s.bySession[session] = seen
}

func (s *seenMarkerSet) len() int {
	if s == nil {
		return 0
	}
	return len(s.bySession)
}

func (s *seenMarkerSet) prune(live map[string]bool, maxSessions int) {
	if s == nil || len(s.bySession) <= maxSessions {
		return
	}
	for k := range s.bySession {
		if !live[k] && len(s.bySession) > maxSessions {
			delete(s.bySession, k)
		}
	}
}

type bgPane struct {
	session     string
	round       int64
	state       string
	n           int
	since       int64 // (unix ms) when the turn ended, as this gateway saw it
	turnStart   time.Time
	tries       int
	far         bool // (its end had no turn record: read further back)
	due         time.Time
	settled     chan struct{} // closed once it is no longer checking
	said        string        // what the agent said last in the turn read (see lastSaidIn)
	failed      string        // the API error the turn read ended on (see failedIn)
	failedFresh bool          // true only when failed is proven to belong to this turn (via prior UUID or turnStart baseline)
	interrupted bool          // true when the latest turn ended via user interrupt ("[Request interrupted by user...]")
	compactOnly bool          // true when the latest turn was purely context compaction (suppress Done)
	liveRead    bool          // true ONLY after probe() performed an actual live host log read for readRound
	readRound   int64         // the exact round number whose live host log read produced the above fields
	sawIdle     bool          // true once StatusIdle was observed after this pane's Done round
}

type agyTurnErrEntry struct {
	session  string
	round    int64
	failKind string
	probeSeq uint64
}

// bgProber is one herdr watcher's: of its Claude panes, what each left
// running.
type bgProber struct {
	mu    sync.Mutex
	panes map[string]*bgPane
	// agyErrs records structured Antigravity CLI turn-end errors keyed by pane
	// and verified against (session, round, probeSeq), independent of push
	// notification settings.
	agyErrs map[string]*agyTurnErrEntry
	taken   map[string]string // agent session → the uuid of its last turn record taken
	// takenInterrupt: agent session → key of the last interrupt marker already
	// consumed by an interrupted round, so a subsequent completed round does
	// not mistake the previous round's interrupt for its own while waiting for
	// its new turn_duration record to flush.
	takenInterrupt map[string]string
	// takenCompact: agent session → bounded set of consumed compaction marker
	// keys (compact_boundary + idle informational UUIDs), so any compaction
	// marker can suppress at most one round even if a sibling marker scrolls
	// out of a later tail read.
	takenCompact seenMarkerSet
	// takenCompactFail: agent session → bounded set of already-reported
	// compaction failure row UUIDs, shared across pre- and post-turn_duration
	// paths and never cleared by normal turns.
	takenCompactFail seenMarkerSet
	// workSince: pane → when this watcher last saw the pane enter working,
	// used as a baseline on the very first probe before taken has a prior UUID.
	workSince map[string]time.Time
	// models: pane → the model its agent session's last turn read was of,
	// kept across its turns (a pane at work is not among panes).
	models map[string]paneModel
	wake   chan struct{}
	poke   func() // (the watcher's last summary goes again)
	read   func(ctx context.Context, sessions []string, tail int) (map[string]bgRecord, error)
	// back: told of a pane whose subagents a look of the prober's own found
	// back, no turn's end told meanwhile (two changes in one snapshot): the
	// "finished" held back goes.
	back func(pane string)
	// onInterrupt: invoked after a live probe confirms an interrupt for round,
	// routing through the server's whitelist gate (mayMarkRoundInterrupted).
	onInterrupt func(pane string, round int64, ev doneDecisionEvidence)
	// onCompact: invoked after a live probe confirms a compaction-only round,
	// routing through the server's whitelist gate (maySuppressDone).
	onCompact func(pane string, round int64, ev doneDecisionEvidence)
	// sameSession reports whether two session IDs for pane belong to the same
	// live process (across /branch or /clear).
	sameSession func(pane, a, b string) bool
}

// bgRecord is a log's last turn record: its uuid, and the subagents out.
type bgRecord struct {
	uuid               string
	n                  int
	said               string    // (the agent's last words before the record: lastSaidIn)
	failed             string    // (the API error or compact failure the turn ended on: failedInWithUUID)
	failedUUID         string    // (uuid of the error row that produced failed, when present)
	model              string    // (the model its last answer was of: modelIn)
	ts                 time.Time // (the turn_duration record's timestamp, when present)
	afterTurn          bool      // (true when non-sidechain turn messages exist after the turn_duration record)
	interrupted        bool      // (true when the latest turn ended via user interrupt)
	interruptUUID      string    // (uuid of the interrupt marker row, when present)
	interruptAfterTurn bool      // (true when the interrupt marker appears after the latest turn_duration record in log order)
	compactOnly        bool      // (true when the post-turn_duration window has a compaction marker and no real turn activity)
	compactUUIDs       []string  // (all compact_boundary / idle informational marker uuids in the post-turn_duration window)
	compactAfterTurn   bool      // (true when the compaction appears after the latest turn_duration record)
	compactFailed      string    // (failKind when a compaction after turn_duration ended with stderr or an API error)
	compactFailUUID    string    // (uuid of the compaction failure row)
	compactFailAfter   bool      // (true when the compaction failure appears after the latest turn_duration record)
	readErr            bool      // (an existing log failed to read on the host; distinct from missing)
}

type paneModel struct{ session, model string }

func newBgProber(read func(context.Context, []string, int) (map[string]bgRecord, error)) *bgProber {
	return &bgProber{panes: map[string]*bgPane{}, agyErrs: map[string]*agyTurnErrEntry{}, taken: map[string]string{}, takenInterrupt: map[string]string{}, workSince: map[string]time.Time{}, models: map[string]paneModel{}, wake: make(chan struct{}, 1), read: read}
}

func (p *bgProber) ensureAgyErrLocked(pane string) *agyTurnErrEntry {
	if p.agyErrs == nil {
		p.agyErrs = map[string]*agyTurnErrEntry{}
	}
	e := p.agyErrs[pane]
	if e == nil {
		e = &agyTurnErrEntry{}
		p.agyErrs[pane] = e
	}
	return e
}

func (p *bgProber) clearAgyTurnErrLocked(pane, session string, round int64) bool {
	if pane == "" {
		return false
	}
	e := p.ensureAgyErrLocked(pane)
	had := e.failKind != ""
	e.probeSeq++
	e.session = strings.ToLower(strings.TrimSpace(session))
	e.round = round
	e.failKind = ""
	return had
}

// clearAgyTurnErr clears any recorded Antigravity turn error for pane and
// advances its monotonic probeSeq barrier so any in-flight slow DB query from
// an earlier round is dropped on return.
func (p *bgProber) clearAgyTurnErr(pane, session string, round int64) bool {
	if p == nil || pane == "" {
		return false
	}
	p.mu.Lock()
	changed := p.clearAgyTurnErrLocked(pane, session, round)
	p.mu.Unlock()
	return changed
}

// beginAgyTurnErrProbe reserves a monotonic probe sequence for an Antigravity
// turn-end outcome lookup on (pane, session, round).
func (p *bgProber) beginAgyTurnErrProbe(pane, session string, round int64) uint64 {
	if p == nil || pane == "" {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.ensureAgyErrLocked(pane)
	normSess := strings.ToLower(strings.TrimSpace(session))
	if !strings.EqualFold(e.session, normSess) || (round > 0 && e.round != round) {
		e.failKind = ""
	}
	e.session = normSess
	e.round = round
	e.probeSeq++
	if len(p.agyErrs) > maxBgTaken {
		for k, v := range p.agyErrs {
			if k != pane && v.failKind == "" && len(p.agyErrs) > maxBgTaken {
				delete(p.agyErrs, k)
			}
		}
	}
	return e.probeSeq
}

// recordAgyTurnErr stores a structured Antigravity turn error ONLY when
// (session, round, probeSeq) still matches the active idle/done round, so a
// delayed 429 DB query from a prior round can never overwrite a newer turn.
func (p *bgProber) recordAgyTurnErr(pane, session string, round int64, probeSeq uint64, failKind string) bool {
	if p == nil || pane == "" || probeSeq == 0 {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.agyErrs[pane]
	if e == nil || e.probeSeq != probeSeq {
		return false
	}
	normSess := strings.ToLower(strings.TrimSpace(session))
	if e.round > 0 && round > 0 && e.round != round {
		return false
	}
	if e.session != "" && normSess != "" && !strings.EqualFold(e.session, normSess) {
		return false
	}
	nextKind := normalizeAgyTurnFailKind(failKind)
	if e.failKind == nextKind {
		return false
	}
	e.failKind = nextKind
	return true
}

func (p *bgProber) pruneAgyErrs(seen map[string]bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	for id := range p.agyErrs {
		if !seen[id] {
			delete(p.agyErrs, id)
		}
	}
	p.mu.Unlock()
}

// consider: pane's agent is in status (in round, of agent session session):
// what it left running is read for once it comes to done or idle, and
// forgotten once it works again.
func (p *bgProber) consider(pane, agent, status, session string, round int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.workSince == nil {
		p.workSince = map[string]time.Time{}
	}
	if status == herdr.StatusWorking {
		if _, exists := p.workSince[pane]; !exists {
			p.workSince[pane] = time.Now()
		}
		if len(p.workSince) > maxBgTaken {
			for pn := range p.workSince {
				if p.panes[pn] == nil && pn != pane && len(p.workSince) > maxBgTaken {
					delete(p.workSince, pn)
				}
			}
		}
	} else if status == herdr.StatusGone {
		delete(p.workSince, pane)
	}
	b := p.panes[pane]
	ended := status == herdr.StatusDone || status == herdr.StatusIdle
	if session == "" && ended && b != nil && strings.Contains(strings.ToLower(agent), "claude") {
		// (Its session not told this time — keep what was known, but NEVER
		// overwrite b.round so a prior round's result cannot be rebound to a
		// newer round.)
		if status == herdr.StatusIdle {
			b.sawIdle = true
		}
		return
	}
	if isAgyAgent(agent) {
		if status == herdr.StatusWorking || status == herdr.StatusBlocked || status == herdr.StatusGone {
			p.clearAgyTurnErrLocked(pane, session, round)
		}
	}
	if !strings.Contains(strings.ToLower(agent), "claude") || !convoUUID.MatchString(session) || !ended {
		if b != nil {
			b.settle()
			delete(p.panes, pane)
		}
		return
	}
	session = strings.ToLower(session)
	if b != nil && b.session == session {
		if status == herdr.StatusIdle {
			// Done → Idle is the same turn's end: keep without re-reading and
			// WITHOUT updating b.round.
			b.sawIdle = true
			return
		}
		if !b.sawIdle {
			// Repeated Done snapshot for the same turn: keep WITHOUT rebinding
			// b.round to any different round number.
			return
		}
		// Done → Idle → Done (working snapshot missed in between): start a
		// fresh live probe for the new Done round instead of reusing the old one.
	}
	if b != nil {
		b.settle()
	}
	turnStart := p.workSince[pane]
	delete(p.workSince, pane)
	p.panes[pane] = &bgPane{session: session, round: round, state: bgChecking, since: time.Now().UnixMilli(), turnStart: turnStart, due: time.Now(), settled: make(chan struct{})}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (b *bgPane) settle() {
	select {
	case <-b.settled:
	default:
		close(b.settled)
	}
}

// await: what pane left running at the end of the turn of round (0: of
// whatever round it is in), once known (at the timeout: checking);
// bgMoved where it is another round's now, or none is read for it.
func (p *bgProber) await(ctx context.Context, pane string, round int64) string {
	p.mu.Lock()
	b := p.panes[pane]
	p.mu.Unlock()
	if b == nil {
		return bgNone
	}
	select {
	case <-b.settled:
	case <-ctx.Done():
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.panes[pane] != b || (round != 0 && b.round != round) {
		return bgMoved
	}
	return b.state
}

// runningCount returns the number of background tasks recorded for pane in
// round when state is bgRunning (0 when unavailable or for another round).
func (p *bgProber) runningCount(pane string, round int64) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.panes[pane]
	if b == nil || (round != 0 && b.round != round) || b.state != bgRunning || b.n <= 0 {
		return 0
	}
	return b.n
}

// said: what pane's agent said last in the turn of round, as read at its
// end ("" where not read, or of another round). After await.
func (p *bgProber) said(pane string, round int64) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.panes[pane]
	if b == nil || (round != 0 && b.round != round) || b.state == bgChecking {
		return ""
	}
	return b.said
}

// failed: the API error kind the turn of round ended on, as read at its end
// ("" where none, not read, not proven fresh for this turn, or of another
// round). After await.
func (p *bgProber) failed(pane string, round int64) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.panes[pane]
	if b == nil || (round != 0 && b.round != round) || b.state == bgChecking || !b.failedFresh {
		return ""
	}
	return b.failed
}

// interrupted reports whether the turn of round ended via user interrupt. After await.
func (p *bgProber) interrupted(pane string, round int64) bool {
	return p.interruptedEvidence(pane, round).allowedFor(round)
}

// interruptedEvidence returns honest whitelist evidence for a Claude Code
// interrupt detected by bgProber. LiveRead is true ONLY when probe() actually
// performed a live host log read for this exact round (b.liveRead &&
// b.readRound == round && b.round == round && round > 0); any in-memory or
// reused state reports LiveRead=false.
func (p *bgProber) interruptedEvidence(pane string, round int64) doneDecisionEvidence {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.panes[pane]
	if b == nil || b.state == bgChecking || !b.interrupted {
		return doneDecisionEvidence{}
	}
	live := b.liveRead && round > 0 && b.readRound == round && b.round == round
	return doneDecisionEvidence{
		LiveRead: live,
		Complete: live,
		Positive: b.interrupted,
		Round:    b.readRound,
		Source:   "claude_bg_prober",
	}
}

// compactOnlyEvidence returns honest whitelist evidence for a Claude Code
// compaction-only round detected by bgProber. LiveRead is true ONLY when
// once() actually performed a live host log read for this exact round
// (b.liveRead && b.readRound == round && b.round == round && round > 0);
// any in-memory or reused state reports LiveRead=false.
func (p *bgProber) compactOnlyEvidence(pane string, round int64) doneDecisionEvidence {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.panes[pane]
	if b == nil || b.state == bgChecking || !b.compactOnly {
		return doneDecisionEvidence{}
	}
	live := b.liveRead && round > 0 && b.readRound == round && b.round == round
	return doneDecisionEvidence{
		LiveRead: live,
		Complete: live,
		Positive: b.compactOnly,
		Round:    b.readRound,
		Source:   "claude_bg_prober_compact",
	}
}

func (p *bgProber) setBack(f func(pane string)) {
	p.mu.Lock()
	p.back = f
	p.mu.Unlock()
}

func (p *bgProber) setPoke(f func()) {
	p.mu.Lock()
	p.poke = f
	p.mu.Unlock()
}

func (p *bgProber) setOnInterrupt(f func(pane string, round int64, ev doneDecisionEvidence)) {
	p.mu.Lock()
	p.onInterrupt = f
	p.mu.Unlock()
}

func (p *bgProber) setOnCompact(f func(pane string, round int64, ev doneDecisionEvidence)) {
	p.mu.Lock()
	p.onCompact = f
	p.mu.Unlock()
}

func (p *bgProber) setSameSession(f func(pane, a, b string) bool) {
	p.mu.Lock()
	p.sameSession = f
	p.mu.Unlock()
}

func isHerdrEndedStatus(st string) bool {
	return st == herdr.StatusDone || st == herdr.StatusIdle
}

// decorate tells sum's agents what they left running. It NEVER mutates
// StatusDone to StatusIdle directly: interrupt suppression flows strictly
// through the whitelist gate (mayMarkRoundInterrupted → seenRounds.withSeen).
func (p *bgProber) decorate(sum *herdrSummary) {
	p.mu.Lock()
	same := p.sameSession
	defer p.mu.Unlock()
	matchSess := func(pane, a, b string) bool {
		if strings.EqualFold(a, b) {
			return true
		}
		return same != nil && same(pane, a, b)
	}
	for i := range sum.Workspaces {
		for j := range sum.Workspaces[i].Agents {
			a := &sum.Workspaces[i].Agents[j]
			if m, ok := p.models[a.PaneID]; ok && a.Session != "" && matchSess(a.PaneID, m.session, a.Session) {
				a.Model = m.model
			}
			if b := p.panes[a.PaneID]; b != nil && (a.Session == "" || matchSess(a.PaneID, b.session, a.Session)) {
				a.Bg, a.BgN, a.BgSince = b.state, b.n, b.since
				if b.state == bgNone {
					a.Failed = b.failed // (with subagents out, its turn is not over: not failed yet)
					if b.said != "" && a.LastSummary == "" {
						a.LastSummary = sanitizeInboxSummary(b.said)
					}
				}
			}
			if !a.Exited && isAgyAgent(a.Agent) {
				if e := p.agyErrs[a.PaneID]; e != nil && e.failKind != "" {
					ended := isHerdrEndedStatus(a.Status)
					roundOK := e.round <= 0 || a.Round <= 0 || e.round == a.Round
					sessOK := a.Session == "" || e.session == "" || matchSess(a.PaneID, e.session, a.Session)
					if ended && roundOK && sessOK {
						a.Failed = e.failKind
					} else if a.Status == herdr.StatusWorking || a.Status == herdr.StatusBlocked {
						a.Failed = ""
					}
				}
			}
		}
	}
}

// run reads what is due, until ctx ends.
func (p *bgProber) run(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		p.mu.Lock()
		next := time.Time{}
		for _, b := range p.panes {
			if b.state == bgChecking || b.state == bgRunning {
				if next.IsZero() || b.due.Before(next) {
					next = b.due
				}
			}
		}
		p.mu.Unlock()
		wait := time.Hour
		if !next.IsZero() {
			wait = max(0, time.Until(next))
		}
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		case <-timer.C:
		}
		p.once(ctx)
	}
}

// once reads the logs of the panes due (a batch), and takes what they say.
func (p *bgProber) once(ctx context.Context) {
	now := time.Now()
	p.mu.Lock()
	due := map[string]*bgPane{}
	var sessions []string
	seen := map[string]bool{}
	// (Those read near the end first; those to read further back, apart.)
	far := true
	for _, b := range p.panes {
		if (b.state == bgChecking || b.state == bgRunning) && !b.due.After(now) && !b.far {
			far = false
		}
	}
	for pane, b := range p.panes {
		if (b.state == bgChecking || b.state == bgRunning) && !b.due.After(now) && b.far == far {
			if !seen[b.session] && len(sessions) < bgBatch {
				seen[b.session] = true
				sessions = append(sessions, b.session)
			}
			if seen[b.session] {
				due[pane] = b
			}
		}
	}
	p.mu.Unlock()
	if len(sessions) == 0 {
		return
	}
	tail := bgTail
	if far {
		tail = bgFar
	}
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	got, err := p.read(rctx, sessions, tail)
	cancel()
	changed := false
	type bgIntEv struct {
		pane  string
		round int64
		ev    doneDecisionEvidence
	}
	var backs []string
	var interrupts []bgIntEv
	var compacts []bgIntEv
	p.mu.Lock()
	now = time.Now()
	for pane, b := range due {
		if p.panes[pane] != b {
			continue // (worked again, or another session, meanwhile: what was read is of before)
		}
		r, ok := got[b.session]
		if err == nil && ok && !r.readErr && r.model != "" {
			if m := p.models[pane]; m.session != b.session || m.model != r.model {
				p.models[pane] = paneModel{b.session, r.model}
				changed = true
			}
		}
		// (Not pruned by a summary: one sent again, of before a pane came, would take its model —
		// review of 11-23. Bounded instead: those of panes not watched now go first; a pane's
		// is told only while its session is the same, so one left of a pane gone says nothing.)
		if len(p.models) > maxBgTaken {
			for pn := range p.models {
				if p.panes[pn] == nil && len(p.models) > maxBgTaken {
					delete(p.models, pn)
				}
			}
		}
		was, have := p.taken[b.session]
		if p.takenInterrupt == nil {
			p.takenInterrupt = map[string]string{}
		}
		intKey := bgInterruptKey(r)
		// Determine interrupt freshness strictly by log-internal ordering and
		// UUIDs (never comparing remote log timestamps against gateway clock):
		//  - not already consumed by a prior interrupted round (takenInterrupt),
		//  - and either no prior turn_duration UUID exists, or the interrupt
		//    appears after the latest turn_duration in log order, or the latest
		//    turn_duration itself is a brand-new UUID (!have || r.uuid != was).
		freshInterrupt := r.interrupted &&
			(intKey == "" || p.takenInterrupt[b.session] != intKey) &&
			(r.uuid == "" || r.interruptAfterTurn || !have || r.uuid != was)
		// Compaction-only suppression requires a non-empty turn_duration anchor
		// that was ALREADY taken by a prior round (have && r.uuid == was).
		// Without an established baseline (first probe / gateway restart /
		// reconnect), never suppress — a real turn followed immediately by idle
		// compaction must still notify.
		// compactKeys carries only the latest compaction segment's marker UUIDs
		// (see compactStatusIn), so a second compaction after the same baseline
		// is not blocked by an already-consumed earlier marker.
		compactKeys := bgCompactKeys(r)
		freshCompact := b.state == bgChecking && r.compactOnly && r.compactAfterTurn &&
			r.uuid != "" && have && r.uuid == was &&
			!p.takenCompact.hasAny(b.session, compactKeys)
		compactFailKey := bgCompactFailKey(r.compactFailed, r.compactFailUUID, r.uuid)
		freshCompactFail := b.state == bgChecking && r.compactFailed != "" && r.compactFailAfter &&
			r.uuid != "" && (!have || r.uuid == was) &&
			(compactFailKey == "" || !p.takenCompactFail.hasAny(b.session, []string{compactFailKey}))
		applyCompactFail := func() {
			if compactFailKey != "" {
				p.takenCompactFail.addAll(b.session, []string{compactFailKey})
			}
			if r.uuid != "" && !have {
				p.taken[b.session] = r.uuid
			}
			changed = changed || b.state != bgNone || b.failed != r.compactFailed || b.compactOnly
			b.state, b.n, b.said, b.failed, b.failedFresh, b.interrupted, b.compactOnly = bgNone, 0, "", r.compactFailed, true, false, false
			b.liveRead, b.readRound = true, b.round
			b.due = now.Add(bgRecheck)
			b.settle()
		}
		applyCompactOnly := func() {
			p.takenCompact.addAll(b.session, compactKeys)
			if r.uuid != "" && !have {
				p.taken[b.session] = r.uuid
			}
			changed = changed || !b.compactOnly || b.state != bgNone || b.failed != ""
			b.state, b.n, b.said, b.failed, b.failedFresh, b.interrupted, b.compactOnly = bgNone, 0, "", "", false, false, true
			b.liveRead, b.readRound = true, b.round
			b.due = now.Add(bgRecheck)
			b.settle()
			compacts = append(compacts, bgIntEv{
				pane:  pane,
				round: b.round,
				ev: doneDecisionEvidence{
					LiveRead: true,
					Complete: true,
					Positive: true,
					Round:    b.round,
					Source:   "claude_bg_prober_compact",
				},
			})
		}
		switch {
		case err != nil || !ok || r.readErr || r.uuid == "":
			if err == nil && ok && !r.readErr && freshInterrupt {
				if intKey != "" {
					p.takenInterrupt[b.session] = intKey
				}
				changed = changed || !b.interrupted || b.state != bgNone
				b.state, b.n, b.said, b.failed, b.failedFresh, b.interrupted, b.compactOnly = bgNone, 0, "", "", false, true, false
				b.liveRead, b.readRound = true, b.round
				b.due = now.Add(bgRecheck)
				b.settle()
				interrupts = append(interrupts, bgIntEv{
					pane:  pane,
					round: b.round,
					ev: doneDecisionEvidence{
						LiveRead: true,
						Complete: true,
						Positive: true,
						Round:    b.round,
						Source:   "claude_bg_prober",
					},
				})
				continue
			}
			// Do NOT short-circuit compaction here when r.uuid == "": allow
			// b.far = true below to widen the next read to 512 KiB so a
			// turn_duration pushed past 64 KiB can still be read honestly.
			if err == nil && ok && !r.readErr {
				b.far = true // (none near the end: further back next)
			}
			if b.state == bgRunning {
				b.due = now.Add(bgRecheck) // (as it was, until read)
				continue
			}
			b.tries++
			if b.tries >= bgTries {
				b.state = bgUnknown
				b.settle()
				changed = true
			} else {
				b.due = now.Add(bgRetry)
			}
		case b.state == bgChecking && have && r.uuid == was:
			if freshInterrupt {
				if intKey != "" {
					p.takenInterrupt[b.session] = intKey
				}
				changed = changed || !b.interrupted || b.state != bgNone
				b.state, b.n, b.said, b.failed, b.failedFresh, b.interrupted, b.compactOnly = bgNone, 0, "", "", false, true, false
				b.liveRead, b.readRound = true, b.round
				b.due = now.Add(bgRecheck)
				b.settle()
				interrupts = append(interrupts, bgIntEv{
					pane:  pane,
					round: b.round,
					ev: doneDecisionEvidence{
						LiveRead: true,
						Complete: true,
						Positive: true,
						Round:    b.round,
						Source:   "claude_bg_prober",
					},
				})
				continue
			}
			if freshCompactFail {
				applyCompactFail()
				continue
			}
			if freshCompact {
				applyCompactOnly()
				continue
			}
			b.tries++ // (the last turn's: this one's not written yet)
			if b.tries >= bgTries {
				b.state = bgUnknown
				b.settle()
				changed = true
			} else {
				b.due = now.Add(bgRetry)
			}
		case b.state == bgRunning && have && r.uuid == was:
			b.due = now.Add(bgRecheck)
		default:
			if freshCompactFail {
				applyCompactFail()
				continue
			}
			if freshCompact {
				applyCompactOnly()
				continue
			}
			p.taken[b.session] = r.uuid
			if freshInterrupt && intKey != "" {
				p.takenInterrupt[b.session] = intKey
			} else if !r.interrupted {
				delete(p.takenInterrupt, b.session)
			}
			state := bgNone
			if r.n > 0 {
				state = bgRunning
			}
			if b.state == bgRunning && state == bgNone {
				backs = append(backs, pane)
			}
			// Only trust r.failed for "stopped with an error" notifications when
			// this turn_duration record is proven to belong to the current turn:
			// either we already had a prior turn UUID baseline (have && r.uuid != was),
			// or we recorded turnStart and the record carries a timestamp at/after it,
			// AND no newer turn messages appear after the turn_duration record.
			fresh := !r.afterTurn && ((have && r.uuid != was) || (!b.turnStart.IsZero() && !r.ts.IsZero() && !r.ts.Before(b.turnStart)))
			effFailed := r.failed
			if effFailed == "compact_failed" {
				fk := bgCompactFailKey(effFailed, r.failedUUID, r.uuid)
				if fk != "" && p.takenCompactFail.hasAny(b.session, []string{fk}) {
					// Already reported before turn_duration was flushed: never double-report.
					effFailed = ""
					fresh = false
				} else if fresh && fk != "" {
					p.takenCompactFail.addAll(b.session, []string{fk})
				}
			}
			changed = changed || state != b.state || r.n != b.n || effFailed != b.failed || freshInterrupt != b.interrupted || b.compactOnly
			b.state, b.n, b.said, b.failed, b.failedFresh, b.interrupted, b.compactOnly = state, r.n, r.said, effFailed, fresh, freshInterrupt, false
			b.liveRead, b.readRound = true, b.round
			b.due = now.Add(bgRecheck)
			b.settle()
			if freshInterrupt {
				interrupts = append(interrupts, bgIntEv{
					pane:  pane,
					round: b.round,
					ev: doneDecisionEvidence{
						LiveRead: true,
						Complete: true,
						Positive: true,
						Round:    b.round,
						Source:   "claude_bg_prober",
					},
				})
			}
		}
	}
	// (Kept across turns, the pane at work meanwhile: what tells this turn's
	// record from the last. Bounded: one of those no pane is of goes.)
	if len(p.taken) > maxBgTaken || len(p.takenInterrupt) > maxBgTaken || p.takenCompact.len() > maxBgTaken || p.takenCompactFail.len() > maxBgTaken {
		live := map[string]bool{}
		for _, b := range p.panes {
			live[b.session] = true
		}
		pruneTaken := func(m map[string]string) {
			if len(m) <= maxBgTaken {
				return
			}
			for s := range m {
				if !live[s] && len(m) > maxBgTaken {
					delete(m, s)
				}
			}
		}
		pruneTaken(p.taken)
		pruneTaken(p.takenInterrupt)
		p.takenCompact.prune(live, maxBgTaken)
		p.takenCompactFail.prune(live, maxBgTaken)
	}
	poke, back, onInt, onCmp := p.poke, p.back, p.onInterrupt, p.onCompact
	p.mu.Unlock()
	if onInt != nil {
		for _, it := range interrupts {
			onInt(it.pane, it.round, it.ev)
		}
	}
	if onCmp != nil {
		for _, cm := range compacts {
			onCmp(cm.pane, cm.round, cm.ev)
		}
	}
	if changed && poke != nil {
		poke()
	}
	if back != nil {
		for _, pane := range backs {
			back(pane)
		}
	}
}

// bgSession: the agent session of a pane, preferring what this gateway located
// from the host process (sessions/<pid>.json matched by procStart for Claude
// Code; presence/<uuid>.lock for agy) over herdr's agent_session, which can
// lag behind /branch or /clear. Falls back to said only when no located
// session exists.
func (s *Server) bgSession(sess *term.Session, pane, said string) string {
	if s != nil && sess != nil && pane != "" {
		if loc, ok := s.locatedProcAcross(sess, sess.ID, pane); ok && loc.sid != "" {
			if hp, hasPane := s.herdrSocks.paneOf(sess.ID, pane); !hasPane || hp.TerminalID == "" || loc.termID == "" || sanitizeTermID(hp.TerminalID) == loc.termID {
				return loc.sid
			}
		}
	}
	return said
}

// locatedEverywhere notes what a herdr pane runs (sid; "" none) for each
// of the owner's connections to that herdr server: the pane is one.
func (s *Server) locatedEverywhere(sess *term.Session, pane, sid string, at time.Time) {
	s.locatedProcEverywhere(sess, pane, 0, 0, "", sid, "", "", at)
}

// bgTailCommand prints, for each validated Claude Code session id given,
// either "@@corral-bg <id>" followed by the end of its log (and
// "@@corral-bg-err <id>" if tail fails on an existing log), or
// "@@corral-bg-missing <id>" when the log is absent or ambiguous across
// multiple projects/config dirs (discovered via claude_cfg_dirs, deduplicated
// by physical path; never guesses by mtime). Always exits 0 so a missing log
// on the last item never discards earlier records in the batch.
func bgTailCommand(sessions []string, tail int) string {
	script := claudeConfigDirsSh + `n=$1; shift
claude_cfg_dirs
for s in "$@"; do
  _log= _found=0
  if [ "$cldirs_incomplete" = 0 ]; then
    while IFS= read -r _cd; do
      [ -n "$_cd" ] || continue
      for f in "$_cd"/projects/*/"$s".jsonl; do
        [ -f "$f" ] || continue
        _found=$((_found + 1))
        if [ "$_found" -eq 1 ]; then
          _log=$f
        else
          _log=
          break
        fi
      done
      [ "$_found" -le 1 ] || break
    done <<CORRAL_CLDIRS
$cldirs
CORRAL_CLDIRS
  fi
  if [ -n "$_log" ]; then
    printf '\n@@corral-bg %s\n' "$s"
    if ! tail -c "$n" "$_log"; then
      printf '\n@@corral-bg-err %s\n' "$s"
    fi
  else
    printf '\n@@corral-bg-missing %s\n' "$s"
  fi
done
exit 0`
	cmd := "sh -c " + sshx.QuoteShell(script) + " corral " + strconv.Itoa(tail)
	for _, s := range sessions {
		if convoUUID.MatchString(s) {
			cmd += " " + sshx.QuoteShell(strings.ToLower(s))
		}
	}
	return cmd
}

// parseBgTails reads what bgTailCommand printed: each log's last turn
// record (none where the end read has none). Missing/ambiguous entries are
// omitted; genuine read errors on an existing file are recorded with
// readErr=true (discarding any partial output).
func parseBgTails(out []byte) map[string]bgRecord {
	got := map[string]bgRecord{}
	for _, part := range bytes.Split(out, []byte("\n@@corral-bg"))[1:] {
		nl := bytes.IndexByte(part, '\n')
		if nl < 0 {
			continue
		}
		hdr := string(part[:nl])
		if rest, ok := strings.CutPrefix(hdr, "-missing "); ok {
			if convoUUID.MatchString(rest) {
				delete(got, strings.ToLower(rest))
			}
			continue
		}
		if rest, ok := strings.CutPrefix(hdr, "-err "); ok {
			if convoUUID.MatchString(rest) {
				got[strings.ToLower(rest)] = bgRecord{readErr: true}
			}
			continue
		}
		sid, ok := strings.CutPrefix(hdr, " ")
		if !ok || !convoUUID.MatchString(sid) {
			continue
		}
		sid = strings.ToLower(sid)
		lines := bytes.Split(part[nl+1:], []byte("\n"))
		rec := bgRecord{}
		at := -1
		for i := len(lines) - 1; i >= 0; i-- {
			l := lines[i]
			if !bytes.Contains(l, []byte(`"turn_duration"`)) {
				continue
			}
			var r struct {
				Type      string `json:"type"`
				Subtype   string `json:"subtype"`
				UUID      string `json:"uuid"`
				Timestamp string `json:"timestamp"`
				Pending   *int   `json:"pendingBackgroundAgentCount"`
				Side      bool   `json:"isSidechain"`
			}
			if json.Unmarshal(l, &r) != nil || r.Type != "system" || r.Subtype != "turn_duration" || r.Side || r.UUID == "" {
				continue // (cut by the tail's start, or not the record)
			}
			rec.uuid = clipStr(r.UUID, 128)
			if r.Timestamp != "" {
				if ts, err := time.Parse(time.RFC3339Nano, r.Timestamp); err == nil {
					rec.ts = ts
				}
			}
			if r.Pending != nil && *r.Pending > 0 {
				rec.n = min(*r.Pending, 999)
			}
			at = i
			rec.said = lastSaidIn(lines[:i])
			rec.failed, rec.failedUUID = failedInWithUUID(lines[:i])
			rec.afterTurn = hasTurnActivityAfter(lines[i+1:])
			break
		}
		// (Those back since, with no turn begun after — Claude Code at rest,
		// a compaction while idle after it —: not out. 11-13: else one stayed
		// "working in the background" for good, its subagent long done.)
		if rec.n > 0 && at >= 0 {
			back := map[string]bool{} // (each once: a notice may be written twice)
			for _, l := range lines[at+1:] {
				if bytes.Contains(l, []byte("task-notification")) {
					for _, id := range endedIn(l) {
						back[id] = true
					}
				}
			}
			rec.n = max(rec.n-len(back), 0)
		}
		intFound, intUUID, intIdx := interruptedIn(lines)
		rec.interrupted = intFound
		rec.interruptUUID = intUUID
		rec.interruptAfterTurn = intFound && (at < 0 || intIdx > at)
		ci := compactStatusIn(lines, at)
		rec.compactOnly = ci.compactOnly
		rec.compactUUIDs = ci.compactUUIDs
		rec.compactAfterTurn = ci.afterTurn
		rec.compactFailed = ci.failKind
		rec.compactFailUUID = ci.failUUID
		rec.compactFailAfter = ci.afterTurn
		rec.model = modelIn(lines)
		got[sid] = rec
	}
	return got
}

// modelIn: the model the last of the agent's own answers in lines was of
// (message.model; not a subagent's, nor one Claude Code wrote itself —
// "<synthetic>" —); "" where none, or a name not one.
func modelIn(lines [][]byte) string {
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if !bytes.Contains(l, []byte(`"type":"assistant"`)) || !bytes.Contains(l, []byte(`"model"`)) {
			continue
		}
		var r struct {
			Type    string `json:"type"`
			Side    bool   `json:"isSidechain"`
			Message struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil || r.Type != "assistant" || r.Side || r.Message.Model == "" || r.Message.Model == "<synthetic>" {
			continue
		}
		if !modelID.MatchString(r.Message.Model) {
			return ""
		}
		return r.Message.Model
	}
	return ""
}

// modelID: a model's id as an API names it ("claude-opus-5-5", "claude-sonnet-5-5[1m]", a provider's "us.anthropic.…", a Bedrock ARN: over 100 long).
var modelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/\[\]-]{0,254}$`)

// maxSaid: of the agent's last words, how much is kept (for an alert's
// body: the start of them).
const maxSaid = 400

// lastSaidIn: what the agent said last in lines, the end of a log up to a
// turn's record: the text of its last message that has any (not a
// subagent's), on one look back to the person's last message — where it
// said nothing since, "". Whitespace made single; cut at maxSaid.
func lastSaidIn(lines [][]byte) string {
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		isUser := bytes.Contains(l, []byte(`"type":"user"`))
		if !isUser && !bytes.Contains(l, []byte(`"type":"assistant"`)) {
			continue
		}
		var r struct {
			Type    string `json:"type"`
			Side    bool   `json:"isSidechain"`
			Meta    bool   `json:"isMeta"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil || r.Side {
			continue
		}
		var blocks []struct {
			Type      string `json:"type"`
			Text      string `json:"text"`
			Thinking  string `json:"thinking"`
			Signature string `json:"signature"`
		}
		var words string
		if json.Unmarshal(r.Message.Content, &words) != nil {
			_ = json.Unmarshal(r.Message.Content, &blocks)
		}
		if r.Type == "user" {
			// (The person's own message: nothing said after it. A tool's
			// result, or one Claude Code wrote itself, is looked past.)
			if r.Meta {
				continue
			}
			mine := words != ""
			for _, b := range blocks {
				mine = mine || b.Type == "text"
			}
			if mine {
				return ""
			}
			continue
		}
		if r.Type != "assistant" {
			continue
		}
		var parts []string
		for _, b := range blocks {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				parts = append(parts, b.Text)
			} else if b.Type == "thinking" && convo.ClaudeThinkingTag(b.Signature) == "narration" && strings.TrimSpace(b.Thinking) != "" {
				parts = append(parts, b.Thinking)
			}
		}
		if len(parts) == 0 {
			continue
		}
		return oneLineSaid(strings.Join(parts, "\n"))
	}
	return ""
}

// hasTurnActivityAfter reports whether lines (following the latest
// turn_duration record) contain any non-sidechain assistant message or
// non-meta user text message, indicating a newer turn has already written
// output whose turn_duration has not yet been flushed.
func hasTurnActivityAfter(lines [][]byte) bool {
	for _, l := range lines {
		isUser := bytes.Contains(l, []byte(`"type":"user"`))
		if !isUser && !bytes.Contains(l, []byte(`"type":"assistant"`)) {
			continue
		}
		var r struct {
			Type    string `json:"type"`
			Side    bool   `json:"isSidechain"`
			Meta    bool   `json:"isMeta"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil || r.Side {
			continue
		}
		if r.Type == "assistant" {
			return true
		}
		if r.Type == "user" && !r.Meta {
			var words string
			if json.Unmarshal(r.Message.Content, &words) == nil && strings.TrimSpace(words) != "" {
				return true
			}
			var blocks []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(r.Message.Content, &blocks) == nil {
				for _, b := range blocks {
					if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
						return true
					}
				}
			}
		}
	}
	return false
}

// failedInWithUUID: the kind of the API error (or compact failure) a turn ended
// on, of lines (a log's end up to the turn's record), together with the error
// row's UUID when present — where the last of the agent's messages since the
// person's last is one Claude Code wrote for an error (isApiErrorMessage), or a
// compaction turn ended on <local-command-stderr> or an API error.
// One it went on past (retried, answered) is not; nor a subagent's. ""
// where none; "unknown" for a kind not named as one.
func failedInWithUUID(lines [][]byte) (string, string) {
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		isUser := bytes.Contains(l, []byte(`"type":"user"`))
		if !isUser && !bytes.Contains(l, []byte(`"type":"assistant"`)) {
			continue
		}
		var r struct {
			Type    string `json:"type"`
			UUID    string `json:"uuid"`
			Side    bool   `json:"isSidechain"`
			Meta    bool   `json:"isMeta"`
			APIErr  bool   `json:"isApiErrorMessage"`
			Kind    string `json:"error"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil || r.Side {
			continue
		}
		switch r.Type {
		case "assistant":
			if !r.APIErr {
				return "", ""
			}
			if compactOnlyContextBefore(lines[:i]) {
				return "compact_failed", clipStr(r.UUID, 128)
			}
			if !errorKind.MatchString(r.Kind) {
				return "unknown", clipStr(r.UUID, 128)
			}
			return r.Kind, clipStr(r.UUID, 128)
		case "user":
			// (The person's own words: the turn is of after them. A tool's
			// result, or a line Claude Code wrote itself, is looked past.)
			var words string
			if json.Unmarshal(r.Message.Content, &words) == nil {
				if hasLocalCommandStderr(words) {
					if compactOnlyContextBefore(lines[:i]) {
						return "compact_failed", clipStr(r.UUID, 128)
					}
					return "", ""
				}
				if r.Meta {
					continue
				}
				if words != "" {
					return "", ""
				}
				continue
			}
			if r.Meta {
				continue
			}
			var blocks []struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(r.Message.Content, &blocks) == nil {
				for _, b := range blocks {
					if b.Type == "text" || b.Type == "image" {
						return "", ""
					}
				}
			}
		}
	}
	return "", ""
}

// compactOnlyContextBefore reports whether the turn immediately preceding
// lines (strictly after the previous non-sidechain system/turn_duration
// baseline) is a compaction invocation (/compact, compact_boundary, or idle
// compact informational) with no real conversation activity (assistant replies,
// tool calls, user prompts, images, tool_result, queued_command, or unknown
// records carrying conversation content) in that turn. When no prior
// turn_duration baseline exists in lines, it returns false so truncated tails
// or missing baselines never misclassify a turn as compact_failed.
func compactOnlyContextBefore(lines [][]byte) bool {
	// Locate the previous turn_duration baseline strictly before the error.
	// Do NOT stop at an assistant row: a mid-turn tool call followed by
	// auto-compact and an API error is part of a real turn, not compact-only.
	start := -1
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if len(bytes.TrimSpace(l)) == 0 {
			continue
		}
		var b struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
			UUID    string `json:"uuid"`
			Side    bool   `json:"isSidechain"`
		}
		if json.Unmarshal(l, &b) != nil || b.Side {
			continue
		}
		if b.Type == "system" && b.Subtype == "turn_duration" && b.UUID != "" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return false
	}

	sawCompact := false
	sawMarker := false
	for _, l := range lines[start:] {
		if len(bytes.TrimSpace(l)) == 0 {
			continue
		}
		var r struct {
			Type           string          `json:"type"`
			Subtype        string          `json:"subtype"`
			UUID           string          `json:"uuid"`
			Role           string          `json:"role"`
			Side           bool            `json:"isSidechain"`
			Meta           bool            `json:"isMeta"`
			CompactSummary bool            `json:"isCompactSummary"`
			APIErr         bool            `json:"isApiErrorMessage"`
			Content        json.RawMessage `json:"content"`
			Attachment     *struct {
				Type        string `json:"type"`
				CommandMode string `json:"commandMode"`
			} `json:"attachment"`
			Message *struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil {
			return false
		}
		if r.Side {
			continue
		}
		switch {
		case isCompactMetadataType(r.Type) || (r.UUID == "" && isNeutralSideRecordType(r.Type) && !unknownRowHasConversationContent(l, r.Type, r.Role, r.Message != nil, r.Attachment != nil, r.Content)):
			// Neutral bookkeeping/metadata row outside the conversation chain
			// (including content-less queue-operation rows such as dequeue).
		case r.Type == "system":
			switch r.Subtype {
			case "away_summary":
				// Neutral: idle recap written by Claude Code itself.
			case "compact_boundary":
				sawCompact = true
				sawMarker = true
			case "informational":
				var s string
				// A standalone idle-compaction informational notice is itself
				// compaction evidence (by design; see notify_compact_test.go).
				if json.Unmarshal(r.Content, &s) == nil && isIdleCompactText(s) {
					sawCompact = true
					sawMarker = true
				}
			}
		case r.Type == "assistant":
			if !r.APIErr {
				// Any real assistant reply or tool_use after the previous
				// turn_duration means this turn had real work, not compact-only.
				return false
			}
		case r.Type == "attachment":
			if r.Attachment == nil || isCompactRealActivityAttachment(r.Attachment.Type, r.Attachment.CommandMode, sawMarker) {
				return false
			}
		case r.Type == "user":
			if r.Message == nil {
				return false
			}
			if r.CompactSummary {
				continue
			}
			var s string
			if json.Unmarshal(r.Message.Content, &s) != nil {
				// Any array/non-string content (image, tool_result, etc.) is not a compact-only turn.
				return false
			}
			if r.Meta {
				if isLocalCommandCaveat(s) {
					continue
				}
				return false
			}
			if isPlainCompactCommand(s) {
				sawCompact = true
				sawMarker = false
				continue
			}
			if isCompactCommandEnvelope(s) {
				sawCompact = true
				continue
			}
			if isLocalCommandStdout(s) || hasLocalCommandStderr(s) {
				continue
			}
			// Real user prompt in this turn: not a compact-only turn.
			return false
		default:
			if unknownRowHasConversationContent(l, r.Type, r.Role, r.Message != nil, r.Attachment != nil, r.Content) {
				return false
			}
		}
	}
	return sawCompact
}

// bgCompactKeys returns all stable dedup keys for compaction markers in r so
// every marker UUID in the window is recorded and checked together.
func bgCompactKeys(r bgRecord) []string {
	if !r.compactOnly {
		return nil
	}
	if len(r.compactUUIDs) > 0 {
		out := make([]string, 0, len(r.compactUUIDs))
		for _, u := range r.compactUUIDs {
			if u != "" {
				out = append(out, "u:"+u)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if r.uuid != "" {
		return []string{"after:" + r.uuid}
	}
	return nil
}

// bgCompactFailKey returns a stable dedup key for a compaction failure row so
// the same failure (whether read before or after turn_duration flushes) is
// reported at most once across both herdr and tmux.
func bgCompactFailKey(failKind, failUUID, turnUUID string) string {
	if failKind == "" {
		return ""
	}
	if failUUID != "" {
		return "u:" + failUUID
	}
	if turnUUID != "" {
		return "after:" + turnUUID
	}
	return ""
}

type bgCompactInfo struct {
	compactOnly  bool
	compactUUIDs []string
	failKind     string
	failUUID     string
	afterTurn    bool
}

// isCompactWhitelistAttachment reports whether an attachment.type is one of
// the fixed post-compaction metadata attachments emitted by Claude Code that
// are neutral even before a compact marker. Other attachments (notably
// queued_command) must never be whitelisted.
func isCompactWhitelistAttachment(attType string) bool {
	switch attType {
	case "deferred_tools_delta", "agent_listing_delta", "skill_listing", "environment", "model":
		return true
	default:
		return false
	}
}

// isCompactRealActivityAttachment reports whether an attachment row represents
// real conversation activity (or an unsafe pre-marker non-whitelist attachment).
// queued_command / task-notification and malformed/untyped attachments are
// always real activity. Other attachments outside the fixed whitelist (such as
// compact_file_reference, file, invoked_skills, mcp_instructions_delta,
// hook_success) are neutral after a compaction marker and conservatively real
// activity before one.
func isCompactRealActivityAttachment(attType, commandMode string, sawMarker bool) bool {
	if attType == "" || attType == "queued_command" || commandMode == "task-notification" {
		return true
	}
	if !sawMarker && !isCompactWhitelistAttachment(attType) {
		return true
	}
	return false
}

// isNeutralSideRecordType reports whether t is a uuid-less bookkeeping record
// type outside the conversation chain (e.g. ai-title, session-owner,
// data-flow-records, derived-from, pr-link, frame-link, api-request-route,
// content-less queue-operation). Task-notification types are never neutral.
func isNeutralSideRecordType(t string) bool {
	switch t {
	case "user", "assistant", "system", "attachment", "progress", "":
		return false
	}
	return !isTaskNotificationType(t)
}

func isConversationRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "assistant", "user":
		return true
	}
	return false
}

func isTaskNotificationType(rowType string) bool {
	lt := strings.ToLower(strings.TrimSpace(rowType))
	return strings.Contains(lt, "task-notification") || strings.Contains(lt, "task_notification")
}

// hasNonEmptyJSONValue reports whether raw is a non-null, non-empty JSON value
// (treating whitespace-only strings, empty arrays, and empty objects as empty).
func hasNonEmptyJSONValue(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return strings.TrimSpace(s) != ""
	}
	var arr []json.RawMessage
	if json.Unmarshal(trimmed, &arr) == nil {
		return len(arr) > 0
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &obj) == nil {
		return len(obj) > 0
	}
	return true
}

// jsonHasNestedConversationContent checks nested JSON objects/arrays (up to
// depth levels) for fields that indicate assistant/user conversation payloads:
// role=="assistant"|"user", or non-empty content/message/attachment fields.
func jsonHasNestedConversationContent(raw json.RawMessage, depth int) bool {
	if depth <= 0 || len(raw) == 0 {
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	switch trimmed[0] {
	case '{':
		var obj map[string]json.RawMessage
		if json.Unmarshal(trimmed, &obj) != nil {
			return false
		}
		for k, v := range obj {
			switch k {
			case "role":
				var role string
				if json.Unmarshal(v, &role) == nil && isConversationRole(role) {
					return true
				}
			case "content", "message", "attachment":
				if hasNonEmptyJSONValue(v) {
					return true
				}
			default:
				if jsonHasNestedConversationContent(v, depth-1) {
					return true
				}
			}
		}
	case '[':
		var arr []json.RawMessage
		if json.Unmarshal(trimmed, &arr) != nil {
			return false
		}
		for _, elem := range arr {
			if jsonHasNestedConversationContent(elem, depth-1) {
				return true
			}
		}
	}
	return false
}

// unknownRowHasConversationContent reports whether an unrecognized (or
// non-core) log row carries any signal of real user/assistant conversation
// content or task-notification payload. Safe direction: any ambiguous record
// carrying assistant/user text or role is treated as real activity so Done
// notifications are never swallowed.
func unknownRowHasConversationContent(raw []byte, rowType, role string, msgPresent, attPresent bool, content json.RawMessage) bool {
	if msgPresent || attPresent || isConversationRole(role) || isTaskNotificationType(rowType) || hasNonEmptyJSONValue(content) {
		return true
	}
	return jsonHasNestedConversationContent(raw, 6)
}

func isCompactMetadataType(rowType string) bool {
	switch rowType {
	case "last-prompt", "mode", "permission-mode", "atis-latch", "file-history-snapshot":
		return true
	default:
		return false
	}
}

// compactStatusIn inspects the tail of a Claude Code log strictly AFTER turnIdx
// (the latest non-sidechain system/turn_duration). When turnIdx < 0 (no
// turn_duration in the read tail, e.g. truncated by 64 KiB or never written), it
// ALWAYS returns an empty result so callers never suppress on an incomplete tail
// and callers can widen their read to 512 KiB.
//
// For compactOnly to be true, the window after turnIdx must contain at least
// one compaction marker (compact_boundary, or a standalone idle-compaction
// system/informational notice — kept by design as compaction evidence) and no
// real conversation activity (assistant replies, non-meta user prompts,
// tool_result, images, queued_command, task-notification, pre-marker
// non-whitelist attachments, or any unknown record carrying assistant/user
// role or content). UUID-less bookkeeping rows without conversation content
// (ai-title, session-owner, data-flow-records, content-less queue-operation,
// etc.), system/away_summary, isCompactSummary rows, and post-marker context
// attachments are neutral.
//
// When multiple compactions occur after the same turn_duration baseline with
// no real activity between them, compactUUIDs records only the latest
// compaction segment's marker UUIDs so an already-consumed earlier compaction
// does not prevent suppressing the subsequent one.
func compactStatusIn(lines [][]byte, turnIdx int) bgCompactInfo {
	if turnIdx < 0 || turnIdx+1 >= len(lines) {
		return bgCompactInfo{}
	}
	window := lines[turnIdx+1:]
	var (
		whitelistOK       = true
		sawMarker         bool
		sawInfoMarker     bool
		markerUUIDs       []string
		markerUUIDSeen    = map[string]bool{}
		hasCompactContext bool
		hasRealActivity   bool
		pendingFail       bool
		pendingFailUUID   string
	)
	addMarkerUUID := func(raw string) {
		u := clipStr(raw, 128)
		if u == "" || markerUUIDSeen[u] {
			return
		}
		markerUUIDSeen[u] = true
		markerUUIDs = append(markerUUIDs, u)
	}
	markRealActivity := func() {
		whitelistOK = false
		hasRealActivity = true
		hasCompactContext = false
		pendingFail = false
		pendingFailUUID = ""
	}
	for _, l := range window {
		if len(bytes.TrimSpace(l)) == 0 {
			continue
		}
		var r struct {
			Type           string          `json:"type"`
			Subtype        string          `json:"subtype"`
			UUID           string          `json:"uuid"`
			Role           string          `json:"role"`
			Side           bool            `json:"isSidechain"`
			Meta           bool            `json:"isMeta"`
			CompactSummary bool            `json:"isCompactSummary"`
			APIErr         bool            `json:"isApiErrorMessage"`
			Content        json.RawMessage `json:"content"`
			Attachment     *struct {
				Type        string `json:"type"`
				CommandMode string `json:"commandMode"`
			} `json:"attachment"`
			Message *struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil {
			markRealActivity()
			continue
		}
		if r.Side {
			continue
		}
		switch {
		case isCompactMetadataType(r.Type) || (r.UUID == "" && isNeutralSideRecordType(r.Type) && !unknownRowHasConversationContent(l, r.Type, r.Role, r.Message != nil, r.Attachment != nil, r.Content)):
			// Neutral bookkeeping/metadata row outside the conversation chain
			// (including content-less queue-operation rows such as dequeue).
		case r.Type == "system":
			switch r.Subtype {
			case "away_summary":
				// Neutral: idle recap written by Claude Code itself.
			case "compact_boundary":
				// Each compact_boundary starts a new compaction segment: reset
				// markerUUIDs so dedup tracks only the latest compaction (and
				// its sibling idle informational notice, if any) under this
				// baseline.
				sawMarker = true
				sawInfoMarker = false
				hasCompactContext = true
				markerUUIDs = nil
				markerUUIDSeen = map[string]bool{}
				addMarkerUUID(r.UUID)
				pendingFail = false
				pendingFailUUID = ""
			case "informational":
				var s string
				// A standalone idle-compaction informational notice is itself
				// compaction evidence (by design; see notify_compact_test.go).
				if json.Unmarshal(r.Content, &s) == nil && isIdleCompactText(s) {
					if sawInfoMarker {
						// A subsequent idle informational notice without an
						// intervening compact_boundary starts a new segment.
						markerUUIDs = nil
						markerUUIDSeen = map[string]bool{}
					}
					sawMarker = true
					sawInfoMarker = true
					hasCompactContext = true
					addMarkerUUID(r.UUID)
					pendingFail = false
					pendingFailUUID = ""
				} else {
					whitelistOK = false
				}
			default:
				whitelistOK = false
			}
		case r.Type == "attachment":
			if r.Attachment == nil || isCompactRealActivityAttachment(r.Attachment.Type, r.Attachment.CommandMode, sawMarker) {
				markRealActivity()
			}
		case r.Type == "assistant":
			whitelistOK = false
			if r.APIErr {
				if hasCompactContext && !hasRealActivity {
					pendingFail = true
					pendingFailUUID = clipStr(r.UUID, 128)
				}
			} else {
				markRealActivity()
			}
		case r.Type == "user":
			if r.Message == nil {
				markRealActivity()
				continue
			}
			if r.CompactSummary {
				// Allowed compact summary row (string or array content).
				continue
			}
			var s string
			if json.Unmarshal(r.Message.Content, &s) != nil {
				// Any array/non-string content (image, tool_result, etc.) is real activity, never compact-only.
				markRealActivity()
				continue
			}
			if hasLocalCommandStderr(s) {
				whitelistOK = false
				if hasCompactContext && !hasRealActivity {
					pendingFail = true
					pendingFailUUID = clipStr(r.UUID, 128)
				}
				continue
			}
			switch {
			case r.Meta:
				if !isLocalCommandCaveat(s) {
					whitelistOK = false
				}
			case isCompactCommandEnvelope(s):
				hasCompactContext = true
			case isLocalCommandStdout(s):
				// Allowed local-command-stdout row.
			case isPlainCompactCommand(s):
				// A plain "/compact" (or "/compact <args>") user line at ANY
				// position in the window begins a fresh compaction segment:
				// clear the prior segment's markers and failure state so a
				// second consecutive /compact succeeds with its own new marker,
				// fails on its own stderr/API error, or stays neutral while in
				// progress (no marker and no error yet).
				sawMarker = false
				sawInfoMarker = false
				markerUUIDs = nil
				markerUUIDSeen = map[string]bool{}
				hasCompactContext = true
				pendingFail = false
				pendingFailUUID = ""
			default:
				markRealActivity()
			}
		default:
			// Any other row type (e.g. progress, unknown record with uuid or
			// conversation content) is outside compact-only suppression. Any
			// record carrying assistant/user role, non-empty content, message,
			// attachment, or task-notification type is treated as real activity.
			if unknownRowHasConversationContent(l, r.Type, r.Role, r.Message != nil, r.Attachment != nil, r.Content) {
				markRealActivity()
			} else {
				whitelistOK = false
			}
		}
	}
	if hasRealActivity {
		return bgCompactInfo{}
	}
	if pendingFail {
		return bgCompactInfo{
			failKind:  "compact_failed",
			failUUID:  pendingFailUUID,
			afterTurn: true,
		}
	}
	if whitelistOK && sawMarker {
		return bgCompactInfo{
			compactOnly:  true,
			compactUUIDs: markerUUIDs,
			afterTurn:    true,
		}
	}
	return bgCompactInfo{}
}

func isIdleCompactText(s string) bool {
	return strings.HasPrefix(s, "Compacted while idle") ||
		strings.HasPrefix(s, "Compacted using a summary written while you were away")
}

func isPlainCompactCommand(s string) bool {
	t := strings.TrimSpace(s)
	if t == "/compact" {
		return true
	}
	if !strings.HasPrefix(t, "/compact") {
		return false
	}
	c := t[len("/compact")]
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

var compactEnvelopeTagRe = regexp.MustCompile(`(?s)<(command-name|command-message|command-args)>(.*?)</(command-name|command-message|command-args)>`)

func isCompactCommandEnvelope(s string) bool {
	t := strings.TrimSpace(s)
	if !strings.Contains(t, "<command-name>") {
		return false
	}
	matches := compactEnvelopeTagRe.FindAllStringSubmatch(t, -1)
	if len(matches) == 0 {
		return false
	}
	foundCompactName := false
	for _, m := range matches {
		if m[1] != m[3] {
			return false
		}
		if m[1] == "command-name" {
			if strings.TrimSpace(m[2]) != "/compact" {
				return false
			}
			foundCompactName = true
		}
	}
	if !foundCompactName {
		return false
	}
	rem := compactEnvelopeTagRe.ReplaceAllString(t, "")
	return strings.TrimSpace(rem) == ""
}

func isLocalCommandCaveat(s string) bool {
	t := strings.TrimSpace(s)
	return strings.HasPrefix(t, "<local-command-caveat>") && strings.HasSuffix(t, "</local-command-caveat>")
}

func isLocalCommandStdout(s string) bool {
	t := strings.TrimSpace(s)
	return strings.HasPrefix(t, "<local-command-stdout>") && strings.HasSuffix(t, "</local-command-stdout>")
}

func hasLocalCommandStderr(s string) bool {
	const openTag = "<local-command-stderr>"
	const closeTag = "</local-command-stderr>"
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, openTag) || !strings.HasSuffix(t, closeTag) {
		return false
	}
	inner := t[len(openTag) : len(t)-len(closeTag)]
	return strings.TrimSpace(inner) != ""
}

// bgInterruptKey returns a stable identity for an interrupt marker in r so the
// same marker cannot be consumed by two consecutive rounds.
func bgInterruptKey(r bgRecord) string {
	if !r.interrupted {
		return ""
	}
	if r.interruptUUID != "" {
		return "u:" + r.interruptUUID
	}
	return "after:" + r.uuid
}

// interruptedIn reports whether the latest non-sidechain conversational event
// in lines is a Claude Code user-interrupt marker ("[Request interrupted by
// user...]"), stopping at the latest normal assistant reply or user prompt,
// along with that marker's uuid and line index in lines.
func interruptedIn(lines [][]byte) (bool, string, int) {
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		isUser := bytes.Contains(l, []byte(`"type":"user"`))
		if !isUser && !bytes.Contains(l, []byte(`"type":"assistant"`)) {
			continue
		}
		var r struct {
			Type    string `json:"type"`
			UUID    string `json:"uuid"`
			Side    bool   `json:"isSidechain"`
			Meta    bool   `json:"isMeta"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil || r.Side {
			continue
		}
		if r.Type == "assistant" {
			return false, "", -1
		}
		var words string
		var texts []string
		if json.Unmarshal(r.Message.Content, &words) == nil {
			if strings.TrimSpace(words) != "" {
				texts = append(texts, words)
			}
		} else {
			var blocks []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(r.Message.Content, &blocks) == nil {
				for _, b := range blocks {
					if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
						texts = append(texts, b.Text)
					}
				}
			}
		}
		for _, tx := range texts {
			t := strings.TrimSpace(tx)
			if strings.HasPrefix(t, "[Request interrupted by user") && strings.HasSuffix(t, "]") && len(t) < 80 {
				return true, r.UUID, i
			}
		}
		if !r.Meta && len(texts) > 0 {
			return false, "", -1
		}
	}
	return false, "", -1
}

var errorKind = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// endedIn is the subagents a log's line says ended (their task ids): a notice of
// Claude Code's, as a queued command's attachment or a user row's words
// (see convo.EndedAgents); not a subagent's own line.
func endedIn(l []byte) []string {
	var r struct {
		Type       string `json:"type"`
		Side       bool   `json:"isSidechain"`
		Attachment *struct {
			Type        string          `json:"type"`
			CommandMode string          `json:"commandMode"`
			Prompt      json.RawMessage `json:"prompt"`
		} `json:"attachment"`
		Message *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(l, &r) != nil || r.Side {
		return nil
	}
	var s string
	switch {
	case r.Attachment != nil && r.Attachment.Type == "queued_command" && r.Attachment.CommandMode == "task-notification":
		_ = json.Unmarshal(r.Attachment.Prompt, &s)
	case r.Type == "user" && r.Message != nil:
		if json.Unmarshal(r.Message.Content, &s) != nil {
			var parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(r.Message.Content, &parts) == nil {
				for _, p := range parts {
					if p.Type == "text" {
						s += p.Text
					}
				}
			}
		}
	}
	return convo.EndedAgents(s)
}

func clipStr(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
