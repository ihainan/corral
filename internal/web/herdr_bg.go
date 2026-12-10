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

	bgTries    = 3
	bgTail     = 64 << 10  // of each log
	bgFar      = 512 << 10 // of one whose end had no turn record (what came after the turn: request records, a compaction while idle)
	bgBatch    = 12        // logs read in one go
	bgWait     = 5 * time.Second
	maxBgTaken = 256
)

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

// bgProber is one herdr watcher's: of its Claude panes, what each left
// running.
type bgProber struct {
	mu    sync.Mutex
	panes map[string]*bgPane
	taken map[string]string // agent session → the uuid of its last turn record taken
	// takenInterrupt: agent session → key of the last interrupt marker already
	// consumed by an interrupted round, so a subsequent completed round does
	// not mistake the previous round's interrupt for its own while waiting for
	// its new turn_duration record to flush.
	takenInterrupt map[string]string
	// takenCompact: agent session → key of the last compaction marker already
	// consumed by a suppressed round, so a single compact_boundary / idle
	// informational row can suppress at most one round.
	takenCompact map[string]string
	// takenCompactFail: agent session → key of the last compaction failure row
	// already reported for a round.
	takenCompactFail map[string]string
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
}

// bgRecord is a log's last turn record: its uuid, and the subagents out.
type bgRecord struct {
	uuid               string
	n                  int
	said               string    // (the agent's last words before the record: lastSaidIn)
	failed             string    // (the API error the turn ended on: failedIn)
	model              string    // (the model its last answer was of: modelIn)
	ts                 time.Time // (the turn_duration record's timestamp, when present)
	afterTurn          bool      // (true when non-sidechain turn messages exist after the turn_duration record)
	interrupted        bool      // (true when the latest turn ended via user interrupt)
	interruptUUID      string    // (uuid of the interrupt marker row, when present)
	interruptAfterTurn bool      // (true when the interrupt marker appears after the latest turn_duration record in log order)
	compactOnly        bool      // (true when the latest activity is context compaction only, with no reply/prompt/error)
	compactUUID        string    // (uuid of the compact_boundary or idle informational marker row)
	compactAfterTurn   bool      // (true when the compaction appears after the latest turn_duration record, or none present)
	compactFailed      string    // (failKind when a compaction ended with stderr or an API error)
	compactFailUUID    string    // (uuid of the compaction failure row)
	compactFailAfter   bool      // (true when the compaction failure appears after the latest turn_duration record, or none present)
	readErr            bool      // (an existing log failed to read on the host; distinct from missing)
}

type paneModel struct{ session, model string }

func newBgProber(read func(context.Context, []string, int) (map[string]bgRecord, error)) *bgProber {
	return &bgProber{panes: map[string]*bgPane{}, taken: map[string]string{}, takenInterrupt: map[string]string{}, takenCompact: map[string]string{}, takenCompactFail: map[string]string{}, workSince: map[string]time.Time{}, models: map[string]paneModel{}, wake: make(chan struct{}, 1), read: read}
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

// decorate tells sum's agents what they left running. It NEVER mutates
// StatusDone to StatusIdle directly: interrupt suppression flows strictly
// through the whitelist gate (mayMarkRoundInterrupted → seenRounds.withSeen).
func (p *bgProber) decorate(sum *herdrSummary) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range sum.Workspaces {
		for j := range sum.Workspaces[i].Agents {
			a := &sum.Workspaces[i].Agents[j]
			if m, ok := p.models[a.PaneID]; ok && a.Session != "" && strings.EqualFold(m.session, a.Session) {
				a.Model = m.model
			}
			if b := p.panes[a.PaneID]; b != nil && (a.Session == "" || strings.EqualFold(b.session, a.Session)) {
				a.Bg, a.BgN, a.BgSince = b.state, b.n, b.since
				if b.state == bgNone {
					a.Failed = b.failed // (with subagents out, its turn is not over: not failed yet)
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
		if p.takenCompact == nil {
			p.takenCompact = map[string]string{}
		}
		if p.takenCompactFail == nil {
			p.takenCompactFail = map[string]string{}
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
		compactKey := bgCompactKey(r)
		freshCompact := b.state == bgChecking && r.compactOnly &&
			(compactKey == "" || p.takenCompact[b.session] != compactKey) &&
			(r.uuid == "" || r.compactAfterTurn || !have || r.uuid != was)
		compactFailKey := bgCompactFailKey(r)
		freshCompactFail := b.state == bgChecking && r.compactFailed != "" &&
			(compactFailKey == "" || p.takenCompactFail[b.session] != compactFailKey) &&
			(r.uuid == "" || r.compactFailAfter || !have || r.uuid != was)
		applyCompactFail := func() {
			if compactFailKey != "" {
				p.takenCompactFail[b.session] = compactFailKey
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
			if compactKey != "" {
				p.takenCompact[b.session] = compactKey
			}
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
			if err == nil && ok && !r.readErr && freshCompactFail {
				applyCompactFail()
				continue
			}
			if err == nil && ok && !r.readErr && freshCompact {
				applyCompactOnly()
				continue
			}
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
			if freshCompactFail && r.compactFailAfter {
				applyCompactFail()
				continue
			}
			if freshCompact && r.compactAfterTurn {
				applyCompactOnly()
				continue
			}
			p.taken[b.session] = r.uuid
			if freshInterrupt && intKey != "" {
				p.takenInterrupt[b.session] = intKey
			} else if !r.interrupted {
				delete(p.takenInterrupt, b.session)
			}
			if !r.compactOnly {
				delete(p.takenCompact, b.session)
			}
			if r.compactFailed == "" {
				delete(p.takenCompactFail, b.session)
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
			changed = changed || state != b.state || r.n != b.n || r.failed != b.failed || freshInterrupt != b.interrupted || b.compactOnly
			b.state, b.n, b.said, b.failed, b.failedFresh, b.interrupted, b.compactOnly = state, r.n, r.said, r.failed, fresh, freshInterrupt, false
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
	if len(p.taken) > maxBgTaken || len(p.takenInterrupt) > maxBgTaken || len(p.takenCompact) > maxBgTaken || len(p.takenCompactFail) > maxBgTaken {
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
		pruneTaken(p.takenCompact)
		pruneTaken(p.takenCompactFail)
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

// bgSession: the agent session of a pane, as herdr says (its integration
// does, in some versions), else as this gateway found it reading the
// pane's conversation, through this terminal session or another of the
// owner's to the same herdr server (the same host and socket).
func (s *Server) bgSession(sess *term.Session, pane, said string) string {
	if said != "" {
		return said
	}
	if sid := s.herdrSocks.locatedOf(sess.ID, pane); sid != "" {
		return sid
	}
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" || s.terms == nil {
		return ""
	}
	for _, o := range s.terms.Running(sess.OwnerID, sess.HostID) {
		if o.ID != sess.ID && socket != "" && s.herdrSocks.get(o.ID) == socket {
			if sid := s.herdrSocks.locatedOf(o.ID, pane); sid != "" {
				return sid
			}
		}
	}
	return ""
}

// locatedEverywhere notes what a herdr pane runs (sid; "" none) for each
// of the owner's connections to that herdr server: the pane is one.
func (s *Server) locatedEverywhere(sess *term.Session, pane, sid string, at time.Time) {
	note := func(id string) {
		s.herdrSocks.setLocated(id, pane, sid, at)
		if sid == "" {
			return
		}
		if cmds := s.herdrSocks.cmdsOf(id); cmds != nil {
			if p, ok := s.herdrSocks.paneOf(id, pane); ok {
				cmds.consider(pane, p.Agent, p.AgentStatus, sid)
			}
		}
	}
	note(sess.ID)
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" || s.terms == nil {
		return
	}
	for _, o := range s.terms.Running(sess.OwnerID, sess.HostID) {
		if o.ID != sess.ID && s.herdrSocks.get(o.ID) == socket {
			note(o.ID)
		}
	}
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
			rec.failed = failedIn(lines[:i])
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
		rec.compactUUID = ci.compactUUID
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

// failedIn: the kind of the API error a turn ended on, of lines (a log's
// end up to the turn's record) — where the last of the agent's messages
// since the person's last is one Claude Code wrote for an error
// (isApiErrorMessage: a rate limit, the server's error, a login gone), or a
// compaction turn ended on <local-command-stderr> or an API error.
// One it went on past (retried, answered) is not; nor a subagent's. ""
// where none; "unknown" for a kind not named as one.
func failedIn(lines [][]byte) string {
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
				return ""
			}
			if compactOnlyContextBefore(lines[:i]) {
				return "compact_failed"
			}
			if !errorKind.MatchString(r.Kind) {
				return "unknown"
			}
			return r.Kind
		case "user":
			// (The person's own words: the turn is of after them. A tool's
			// result, or a line Claude Code wrote itself, is looked past.)
			text, hasText, _ := claudeUserContent(r.Message.Content)
			if hasText && hasLocalCommandStderr(text) {
				if compactOnlyContextBefore(lines[:i]) {
					return "compact_failed"
				}
				return ""
			}
			if r.Meta {
				continue
			}
			if hasText {
				return ""
			}
		}
	}
	return ""
}

// compactOnlyContextBefore reports whether the turn immediately preceding
// lines (back to the previous turn_duration, normal assistant reply, or real
// user prompt) is a compaction invocation (/compact, compact_boundary, or idle
// compact informational) with no real user prompt in that turn.
func compactOnlyContextBefore(lines [][]byte) bool {
	sawCompact := false
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if len(bytes.TrimSpace(l)) == 0 {
			continue
		}
		var r struct {
			Type           string          `json:"type"`
			Subtype        string          `json:"subtype"`
			Side           bool            `json:"isSidechain"`
			Meta           bool            `json:"isMeta"`
			CompactSummary bool            `json:"isCompactSummary"`
			APIErr         bool            `json:"isApiErrorMessage"`
			Content        json.RawMessage `json:"content"`
			Message        *struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil || r.Side {
			continue
		}
		switch r.Type {
		case "system":
			switch r.Subtype {
			case "turn_duration":
				return sawCompact
			case "compact_boundary":
				sawCompact = true
			case "informational":
				var s string
				if json.Unmarshal(r.Content, &s) == nil && isIdleCompactText(s) {
					sawCompact = true
				}
			}
		case "assistant":
			if !r.APIErr {
				return sawCompact
			}
		case "user":
			if r.CompactSummary || r.Meta {
				continue
			}
			if r.Message == nil {
				continue
			}
			text, hasText, _ := claudeUserContent(r.Message.Content)
			if !hasText {
				continue
			}
			if isPlainCompactCommand(text) || isCompactCommandEnvelope(text) {
				sawCompact = true
				continue
			}
			if isLocalCommandCaveat(text) || isLocalCommandStdout(text) || hasLocalCommandStderr(text) {
				continue
			}
			// Real user prompt in this turn: not a compact-only turn.
			return false
		}
	}
	return sawCompact
}

// bgCompactKey returns a stable identity for a compaction-only marker in r so
// the same compaction can suppress at most one round.
func bgCompactKey(r bgRecord) string {
	if !r.compactOnly {
		return ""
	}
	if r.compactUUID != "" {
		return "u:" + r.compactUUID
	}
	return "after:" + r.uuid
}

// bgCompactFailKey returns a stable identity for a compaction failure marker
// in r so the same failure is reported at most once.
func bgCompactFailKey(r bgRecord) string {
	if r.compactFailed == "" {
		return ""
	}
	if r.compactFailUUID != "" {
		return "u:" + r.compactFailUUID
	}
	return "after:" + r.uuid
}

type bgCompactInfo struct {
	compactOnly bool
	compactUUID string
	failKind    string
	failUUID    string
	afterTurn   bool
}

// compactStatusIn inspects the tail of a Claude Code log after turnIdx (the
// latest non-sidechain system/turn_duration, or after the last real user input
// when turnIdx < 0) to determine whether the latest activity is purely context
// compaction (manual /compact or idle compaction) or a compaction failure
// (<local-command-stderr> or API error during compaction).
func compactStatusIn(lines [][]byte, turnIdx int) bgCompactInfo {
	start := 0
	lastRealUserIdx := -1
	if turnIdx >= 0 {
		start = turnIdx + 1
	} else {
		for i := len(lines) - 1; i >= 0; i-- {
			if isRealClaudeUserLine(lines[i]) {
				lastRealUserIdx = i
				start = i + 1
				break
			}
		}
	}
	if start >= len(lines) {
		return bgCompactInfo{}
	}
	window := lines[start:]
	var (
		hasRealUserInWindow bool
		hasAssistantInTurn  bool
		hasCompactContext   bool
		markerActive        bool
		markerExplicit      bool
		markerFromBoundary  bool
		markerUUID          string
		pendingFail         bool
		pendingFailUUID     string
	)
	for _, l := range window {
		if len(bytes.TrimSpace(l)) == 0 {
			continue
		}
		var r struct {
			Type            string          `json:"type"`
			Subtype         string          `json:"subtype"`
			UUID            string          `json:"uuid"`
			Side            bool            `json:"isSidechain"`
			Meta            bool            `json:"isMeta"`
			CompactSummary  bool            `json:"isCompactSummary"`
			APIErr          bool            `json:"isApiErrorMessage"`
			Content         json.RawMessage `json:"content"`
			CompactMetadata *struct {
				Trigger string `json:"trigger"`
			} `json:"compactMetadata"`
			Message *struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil || r.Side {
			continue
		}
		switch r.Type {
		case "system":
			switch r.Subtype {
			case "compact_boundary":
				hasCompactContext = true
				markerActive = true
				markerFromBoundary = true
				markerUUID = clipStr(r.UUID, 128)
				if r.CompactMetadata != nil && r.CompactMetadata.Trigger == "manual" {
					markerExplicit = true
				}
				pendingFail = false
				pendingFailUUID = ""
			case "informational":
				var s string
				if json.Unmarshal(r.Content, &s) == nil && isIdleCompactText(s) {
					hasCompactContext = true
					markerActive = true
					markerExplicit = true
					if !markerFromBoundary || markerUUID == "" {
						markerUUID = clipStr(r.UUID, 128)
					}
					pendingFail = false
					pendingFailUUID = ""
				}
			}
		case "assistant":
			if r.APIErr {
				markerActive = false
				markerFromBoundary = false
				if hasCompactContext && !hasRealUserInWindow {
					pendingFail = true
					pendingFailUUID = clipStr(r.UUID, 128)
				}
			} else {
				hasAssistantInTurn = true
				markerActive = false
				markerFromBoundary = false
				markerUUID = ""
				hasCompactContext = false
				pendingFail = false
				pendingFailUUID = ""
			}
		case "user":
			var text string
			var hasText, hasNonText bool
			if r.Message != nil {
				text, hasText, hasNonText = claudeUserContent(r.Message.Content)
			}
			if hasText && hasLocalCommandStderr(text) {
				markerActive = false
				markerFromBoundary = false
				if hasCompactContext && !hasRealUserInWindow {
					pendingFail = true
					pendingFailUUID = clipStr(r.UUID, 128)
				}
				continue
			}
			if r.CompactSummary || r.Meta {
				continue
			}
			if !hasText {
				if hasNonText && markerActive {
					// Tool result after compact_boundary indicates active turn work, not compact-only.
					markerActive = false
					markerFromBoundary = false
				}
				continue
			}
			if isLocalCommandCaveat(text) || isLocalCommandStdout(text) {
				continue
			}
			if isCompactCommandEnvelope(text) {
				hasCompactContext = true
				markerExplicit = true
				continue
			}
			if isPlainCompactCommand(text) {
				if markerActive {
					// A brand-new /compact command started after an earlier compact_boundary.
					markerActive = false
					markerFromBoundary = false
					markerUUID = ""
				}
				hasCompactContext = true
				markerExplicit = true
				pendingFail = false
				pendingFailUUID = ""
				continue
			}
			// Real user input.
			hasRealUserInWindow = true
			markerActive = false
			markerFromBoundary = false
			markerUUID = ""
			hasCompactContext = false
			pendingFail = false
			pendingFailUUID = ""
		}
	}
	if pendingFail {
		return bgCompactInfo{
			failKind:  "compact_failed",
			failUUID:  pendingFailUUID,
			afterTurn: true,
		}
	}
	if !markerActive {
		return bgCompactInfo{}
	}
	if turnIdx >= 0 {
		if hasRealUserInWindow || hasAssistantInTurn {
			return bgCompactInfo{}
		}
		return bgCompactInfo{
			compactOnly: true,
			compactUUID: markerUUID,
			afterTurn:   true,
		}
	}
	// turnIdx < 0: when a real user prompt immediately preceded an auto
	// compact_boundary with no assistant reply in between and no explicit
	// manual/idle marker, treat it as mid-turn auto-compact (never suppress).
	if lastRealUserIdx >= 0 && !hasAssistantInTurn && !markerExplicit {
		return bgCompactInfo{}
	}
	return bgCompactInfo{
		compactOnly: true,
		compactUUID: markerUUID,
		afterTurn:   true,
	}
}

func isRealClaudeUserLine(l []byte) bool {
	if !bytes.Contains(l, []byte(`"type":"user"`)) {
		return false
	}
	var r struct {
		Type           string `json:"type"`
		Side           bool   `json:"isSidechain"`
		Meta           bool   `json:"isMeta"`
		CompactSummary bool   `json:"isCompactSummary"`
		Message        *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(l, &r) != nil || r.Side || r.Type != "user" || r.Meta || r.CompactSummary || r.Message == nil {
		return false
	}
	text, hasText, _ := claudeUserContent(r.Message.Content)
	if !hasText {
		return false
	}
	if isPlainCompactCommand(text) || isCompactCommandEnvelope(text) || isLocalCommandCaveat(text) || isLocalCommandStdout(text) || hasLocalCommandStderr(text) {
		return false
	}
	return true
}

func claudeUserContent(raw json.RawMessage) (text string, hasText bool, hasNonText bool) {
	var words string
	if json.Unmarshal(raw, &words) == nil {
		if strings.TrimSpace(words) != "" {
			return words, true, false
		}
		return "", false, false
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", false, false
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			if strings.TrimSpace(b.Text) != "" {
				parts = append(parts, b.Text)
			}
		} else if b.Type != "" {
			hasNonText = true
		}
	}
	if len(parts) == 0 {
		return "", false, hasNonText
	}
	return strings.Join(parts, "\n"), true, hasNonText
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
