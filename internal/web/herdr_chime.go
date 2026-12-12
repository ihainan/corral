package web

import (
	"sync"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
)

// Chimes: how many times each pane's agent finished, and came to need the
// person, as the gateway judges it (the "finished" alert's own judgement:
// subagents it sent off back, the round the same), counted for the page's
// sound. Counts, not changes: a turn begun and ended between two readings
// of the list is a count gone up all the same. They go with each summary;
// a watcher's own, so a page takes the first it sees (and one gone down:
// the gateway began again) as where they stand, and sounds only for more.

type chimeN struct {
	done, needs int64
}

type chimeCounts struct {
	mu      sync.Mutex
	n       map[string]chimeN // pane → its counts
	counted map[string]int64  // pane → the last round counted as finished
	// told: pane → the agent session whose finish was counted, not at work
	// since: another word of a finish of it (the same work looked at, its
	// subagents back) is not another — review588-4; another session's in
	// the pane is (review590-1).
	told        map[string]string
	poke        func() // (has the watcher's last summary go again)
	sameSession func(pane, a, b string) bool
}

func (c *chimeCounts) setSameSession(f func(pane, a, b string) bool) {
	c.mu.Lock()
	c.sameSession = f
	c.mu.Unlock()
}

func newChimeCounts() *chimeCounts {
	return &chimeCounts{n: map[string]chimeN{}, counted: map[string]int64{}, told: map[string]string{}}
}

// addRound counts a finish of pane's agent (of agent session sid, "" not
// known) in round (the watcher's numbering: see seenRounds), once a round
// and not one before the last counted; 0, none known: counted.
func (c *chimeCounts) addRound(pane, sid string, round int64) {
	c.mu.Lock()
	// (Told already, not at work since: the same session — or one of them
	// not known, taken as the same rather than told twice; another session
	// in the pane is news, whatever its round — review593. Not told: not a
	// round before the last counted.)
	t, ok := c.told[pane]
	sameTold := ok && (t == sid || t == "" || sid == "" || (c.sameSession != nil && c.sameSession(pane, t, sid)))
	if sameTold || (!ok && round != 0 && round <= c.counted[pane]) {
		c.mu.Unlock()
		return
	}
	if round != 0 {
		c.counted[pane] = round
	}
	c.told[pane] = sid
	c.mu.Unlock()
	c.add(pane, false)
}

// working: pane's agent is at work again: its next finish is news.
func (c *chimeCounts) working(pane string) {
	c.mu.Lock()
	delete(c.told, pane)
	c.mu.Unlock()
}

func (c *chimeCounts) setPoke(f func()) {
	c.mu.Lock()
	c.poke = f
	c.mu.Unlock()
}

func (c *chimeCounts) add(pane string, needs bool) {
	c.mu.Lock()
	x := c.n[pane]
	if needs {
		x.needs++
	} else {
		x.done++
	}
	c.n[pane] = x
	poke := c.poke
	c.mu.Unlock()
	if poke != nil {
		poke()
	}
}

// decorate puts the counts on the summary's agents (and forgets the panes
// no longer in it).
func (c *chimeCounts) decorate(sum *herdrSummary) {
	c.mu.Lock()
	defer c.mu.Unlock()
	here := map[string]bool{}
	for i := range sum.Workspaces {
		for j := range sum.Workspaces[i].Agents {
			a := &sum.Workspaces[i].Agents[j]
			here[a.PaneID] = true
			x := c.n[a.PaneID]
			a.ChimeDone, a.ChimeNeeds = x.done, x.needs
		}
	}
	if sum.Lost {
		return // (an old summary: what it lacks may be there still)
	}
	for p := range c.n {
		if !here[p] {
			delete(c.n, p)
			delete(c.counted, p)
			delete(c.told, p)
		}
	}
}

func (h *herdrSockets) setChimes(id string, c *chimeCounts) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.chimes == nil {
		h.chimes = map[string]*chimeCounts{}
	}
	h.chimes[id] = c
}

func (h *herdrSockets) chimesOf(id string) *chimeCounts {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.chimes[id]
}

// chimeOn counts a change of an agent's status: to "needs you" at once;
// to "done" (or idle) from work once what it left running is known, as
// the "finished" alert does (onHerdrTransition) — whoever looks at it.
func (s *Server) chimeOn(sess *term.Session, tr herdr.Transition) {
	c := s.herdrSocks.chimesOf(sess.ID)
	if c == nil {
		return
	}
	switch {
	case tr.To == herdr.StatusWorking:
		c.working(tr.Pane.ID)
	case tr.To == herdr.StatusBlocked && tr.From != herdr.StatusBlocked:
		// (Waiting for the person: what comes after it is news, as after
		// work — review592-1.)
		c.working(tr.Pane.ID)
		if _, isSub := s.paneParent(sess.ID, tr.Pane.ID); isSub && s.notifyPrefs(sess.OwnerID).NotifySubagents == "off" {
			return
		}
		c.add(tr.Pane.ID, true)
	// (Idle, not done: it finished in sight in herdr — the agents page shows
	// it there, say. Finished all the same. From waiting for the person:
	// answered, it worked on too briefly to be seen at it — review590-2.)
	case (tr.To == herdr.StatusDone || tr.To == herdr.StatusIdle) && (tr.From == herdr.StatusWorking || tr.From == herdr.StatusBlocked):
		var round int64
		sid := s.paneClaudeSession(sess, tr.Pane).Current
		if rs := s.herdrSocks.roundsOf(sess.ID); rs != nil {
			if x, ok := rs.current(tr.Pane.ID); ok {
				round = x.n
				if sid == "" {
					sid = x.session
				}
			}
		}
		// (Fallback when paneClaudeSession had no entry: bgSession prefers located over herdr.)
		if sid == "" {
			sid = s.bgSession(sess, tr.Pane.ID, agentSession(tr.Pane))
		}
		go func() {
			// (Looked at meanwhile — done to idle, the agents page showing it
			// — another round at rest: what was left running is asked of that
			// one. At work again: not a finish to tell (the next one tells of
			// itself). Subagents out: their coming back tells it (bg.setBack).
			// A round counted once, whichever looks at it — review585-5.)
			var probedRound int64
			for try := 0; ; try++ {
				probedRound = round
				st := s.bgAwait(sess.ID, tr.Pane.ID, round)
				if st == bgRunning {
					return
				}
				rs := s.herdrSocks.roundsOf(sess.ID)
				if rs == nil || round == 0 {
					break
				}
				x, ok := rs.current(tr.Pane.ID)
				if !ok || x.status == herdr.StatusWorking || x.status == herdr.StatusBlocked {
					return
				}
				if (st != bgMoved && x.n == round) || try == 2 {
					round = x.n
					break
				}
				round = x.n
			}
			// Do not chime when this round was suppressed as compaction-only
			// (or already suppressed in seenRounds via maySuppressDone).
			// Checking bgProber.compactOnlyEvidence directly after bgAwait
			// closes the race where bgProber.once() settles b.settled before
			// its onCompact callback finishes calling maySuppressDone.
			if s.isPaneDoneSuppressed(sess.ID, tr.Pane.ID, round) || (probedRound > 0 && probedRound != round && s.isPaneDoneSuppressed(sess.ID, tr.Pane.ID, probedRound)) {
				return
			}
			if p := s.herdrSocks.bgOf(sess.ID); p != nil {
				checkRound := round
				if probedRound > 0 && p.compactOnlyEvidence(tr.Pane.ID, probedRound).allowedFor(probedRound) {
					checkRound = probedRound
				}
				if ev := p.compactOnlyEvidence(tr.Pane.ID, checkRound); ev.allowedFor(checkRound) {
					if s.maySuppressDone(sess.ID, tr.Pane.ID, checkRound, ev) {
						return
					}
					// If the pane already transitioned Done -> Idle (or finished
					// directly in Idle while focused in herdr), maySuppressDone
					// cannot downgrade Idle, but live-read positive compact-only
					// evidence for this exact round still suppresses the chime.
					if rs := s.herdrSocks.roundsOf(sess.ID); rs != nil {
						if x, ok := rs.current(tr.Pane.ID); ok && x.status == herdr.StatusIdle {
							return
						}
					}
				}
			}
			// Subagent completion does not chime unless notifySubagents == "all".
			// If lineage is not yet confirmed, wait up to lineageConfirmWait
			// (bound to the session's lifetime so closing it aborts cleanly).
			sctx, scancel := sessionCtx(sess)
			_, isSub := s.paneParentWait(sctx, sess.ID, tr.Pane.ID)
			scancel()
			if !sessRunning(sess) {
				return
			}
			if s.isPaneDoneSuppressed(sess.ID, tr.Pane.ID, round) {
				return
			}
			if isSub && s.notifyPrefs(sess.OwnerID).NotifySubagents != "all" {
				return
			}
			c.addRound(tr.Pane.ID, sid, round)
		}()
	}
}
