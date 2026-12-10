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
	readErr            bool      // (an existing log failed to read on the host; distinct from missing)
}

type paneModel struct{ session, model string }

func newBgProber(read func(context.Context, []string, int) (map[string]bgRecord, error)) *bgProber {
	return &bgProber{panes: map[string]*bgPane{}, taken: map[string]string{}, takenInterrupt: map[string]string{}, workSince: map[string]time.Time{}, models: map[string]paneModel{}, wake: make(chan struct{}, 1), read: read}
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
		switch {
		case err != nil || !ok || r.readErr || r.uuid == "":
			if err == nil && ok && !r.readErr && freshInterrupt {
				if intKey != "" {
					p.takenInterrupt[b.session] = intKey
				}
				changed = changed || !b.interrupted || b.state != bgNone
				b.state, b.n, b.said, b.failed, b.failedFresh, b.interrupted = bgNone, 0, "", "", false, true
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
				b.state, b.n, b.said, b.failed, b.failedFresh, b.interrupted = bgNone, 0, "", "", false, true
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
			changed = changed || state != b.state || r.n != b.n || r.failed != b.failed || freshInterrupt != b.interrupted
			b.state, b.n, b.said, b.failed, b.failedFresh, b.interrupted = state, r.n, r.said, r.failed, fresh, freshInterrupt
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
	if len(p.taken) > maxBgTaken {
		live := map[string]bool{}
		for _, b := range p.panes {
			live[b.session] = true
		}
		for s := range p.taken {
			if !live[s] && len(p.taken) > maxBgTaken {
				delete(p.taken, s)
			}
		}
		if len(p.takenInterrupt) > maxBgTaken {
			for s := range p.takenInterrupt {
				if !live[s] && len(p.takenInterrupt) > maxBgTaken {
					delete(p.takenInterrupt, s)
				}
			}
		}
	}
	poke, back, onInt := p.poke, p.back, p.onInterrupt
	p.mu.Unlock()
	if onInt != nil {
		for _, it := range interrupts {
			onInt(it.pane, it.round, it.ev)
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
// (isApiErrorMessage: a rate limit, the server's error, a login gone).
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
			if !errorKind.MatchString(r.Kind) {
				return "unknown"
			}
			return r.Kind
		case "user":
			// (The person's own words: the turn is of after them. A tool's
			// result, or a line Claude Code wrote itself, is looked past.)
			if r.Meta {
				continue
			}
			var words string
			if json.Unmarshal(r.Message.Content, &words) == nil && words != "" {
				return ""
			}
			var blocks []struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(r.Message.Content, &blocks)
			for _, b := range blocks {
				if b.Type == "text" {
					return ""
				}
			}
		}
	}
	return ""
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
