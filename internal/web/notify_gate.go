package web

import (
	"context"
	"strings"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
)

// doneDecisionEvidence captures the provenance of positive evidence used to
// suppress a "Done" notification or mark a round as interrupted.
//
// Whitelist rule: suppressing a completion notification or marking a round as
// interrupted is ONLY permitted when ALL FOUR hold:
//  1. LiveRead == true  — read live during this evaluation (never from any
//     cache, including short-TTL scan caches such as codexPanes.of or reused
//     in-memory bgProber/parser state)
//  2. Complete == true  — no read error, timeout, truncation, or broken chain
//  3. Positive == true  — explicit positive evidence of interrupt or startup/no-user
//  4. Round > 0 && Round == currentRound — explicitly bound to a known round
//
// Anything else (cached data, round == 0 / unknown, round mismatch, read error,
// timeout, truncated tail, broken compaction chain) is treated as insufficient
// evidence: completion notifications go out normally and the round is NOT
// marked interrupted.
type doneDecisionEvidence struct {
	LiveRead bool
	Complete bool
	Positive bool
	Round    int64
	// ArmNext is true ONLY for an explicit live user Stop/Esc action initiated
	// while the pane is still working/blocked at Round, so the immediate next
	// transition out of Round is marked interrupted if Round has not changed.
	ArmNext bool
	Source  string
}

func (ev doneDecisionEvidence) allowedFor(round int64) bool {
	return ev.LiveRead && ev.Complete && ev.Positive && round > 0 && ev.Round == round
}

// paneRound returns the pane's current round number (> 0), or 0 if unknown.
func (s *Server) paneRound(sessionID, paneID string) int64 {
	if s == nil || sessionID == "" || paneID == "" {
		return 0
	}
	if rs := s.herdrSocks.roundsOf(sessionID); rs != nil {
		if cur, ok := rs.current(paneID); ok {
			return cur.n
		}
	}
	if rn, _, _, ok := s.tmuxWatch.currentRound(sessionID, paneID); ok {
		return rn
	}
	return 0
}

// paneWaitRound returns the pane's wait-round identifier (> 0), which only
// advances when the pane changes waiting/status round, herdr state mark, or
// switches between two distinct non-empty agent sessions (not when herdr
// late-populates AgentSession metadata on an unchanged blocked pane).
func (s *Server) paneWaitRound(sessionID, paneID string) int64 {
	if s == nil || sessionID == "" || paneID == "" {
		return 0
	}
	if rs := s.herdrSocks.roundsOf(sessionID); rs != nil {
		if cur, ok := rs.current(paneID); ok {
			if cur.waitRound > 0 {
				return cur.waitRound
			}
			return cur.n
		}
	}
	if rn, _, _, ok := s.tmuxWatch.currentRound(sessionID, paneID); ok {
		return rn
	}
	return 0
}

// mayMarkRoundInterrupted is the SINGLE whitelist entrypoint for marking a
// pane's round as interrupted (suppressing its "done" badge and notification),
// or arming the immediate next transition out of an active working/blocked
// round on an explicit live user Stop/Esc (ev.ArmNext). It rejects any
// non-live, incomplete, non-positive, unknown-round (round <= 0), or
// stale-round evidence, and verifies under seenRounds.mu (or tmuxWatch) that
// pane is still at that exact round.
func (s *Server) mayMarkRoundInterrupted(sessionID, paneID string, round int64, ev doneDecisionEvidence) bool {
	if s == nil || sessionID == "" || paneID == "" || !ev.allowedFor(round) {
		return false
	}
	if rs := s.herdrSocks.roundsOf(sessionID); rs != nil {
		return rs.markInterruptedRound(paneID, round, ev.ArmNext)
	}
	return s.tmuxWatch.markInterruptedRound(sessionID, paneID, round, ev.ArmNext)
}

// maySuppressDone is the SINGLE whitelist entrypoint for suppressing a pane's
// "done" round (keeping it idle without firing a completion notification).
// It rejects any non-live, incomplete, non-positive, unknown-round (round <= 0),
// or stale-round evidence, and verifies under seenRounds.mu (or tmuxWatch) that
// pane is still in StatusDone at that exact round.
func (s *Server) maySuppressDone(sessionID, paneID string, round int64, ev doneDecisionEvidence) bool {
	if s == nil || sessionID == "" || paneID == "" || !ev.allowedFor(round) {
		return false
	}
	if rs := s.herdrSocks.roundsOf(sessionID); rs != nil {
		return rs.suppressDoneRound(paneID, round)
	}
	return s.tmuxWatch.suppressDoneRound(sessionID, paneID, round)
}

// startupSuppressEvidence evaluates at notification time whether there is
// live-read, complete, positive evidence that round belongs to startup (never
// overriding an existing user turn, and never accepting cached Fresh scans or
// incomplete/broken reads).
func (s *Server) startupSuppressEvidence(ctx context.Context, sess *term.Session, pane herdr.Pane, round int64, outcome turnOutcome) doneDecisionEvidence {
	if s == nil || sess == nil {
		return doneDecisionEvidence{}
	}
	var liveScreen string
	hookHasUser := 0
	hookUsed := false
	if hook := getStartupDoneProbeHook(); hook != nil {
		if scr, hu, ok := hook(sess, pane); ok {
			liveScreen = scr
			hookHasUser = hu
			hookUsed = true
		}
	}
	// Existing user turn always wins: no startup screen check may override it.
	if hookHasUser > 0 {
		return doneDecisionEvidence{}
	}
	if outcome.said != "" || outcome.failKind != "" || outcome.hasUserTurn {
		return doneDecisionEvidence{}
	}
	if st := s.convos.peek(sess.ID + "\x00" + pane.ID); st != nil {
		st.mu.Lock()
		hasUser := st.parser != nil && st.reason == "" && convoHasUserTurn(st.parser)
		st.mu.Unlock()
		if hasUser {
			return doneDecisionEvidence{}
		}
	}
	if !hookUsed {
		liveScreen = s.readPaneScreenForStartupCheck(ctx, sess, pane)
	}
	if strings.TrimSpace(liveScreen) != "" && isStartupPromptScreen(pane.Agent, liveScreen) {
		return doneDecisionEvidence{
			LiveRead: true,
			Complete: true,
			Positive: true,
			Round:    round,
			Source:   "startup_screen_live",
		}
	}
	if hookHasUser < 0 {
		return doneDecisionEvidence{
			LiveRead: true,
			Complete: true,
			Positive: true,
			Round:    round,
			Source:   "startup_hook_no_user",
		}
	}
	if outcome.noUserEv.LiveRead && outcome.noUserEv.Complete && outcome.noUserEv.Positive && outcome.noUserEv.Round == round {
		return outcome.noUserEv
	}
	return doneDecisionEvidence{}
}

// shouldSuppressStartupDone reports whether live startup/no-user evidence is
// present for outcome (used by unit tests; production suppression always goes
// through maySuppressDone which additionally enforces round > 0 and live round
// matching under seenRounds.mu).
func (s *Server) shouldSuppressStartupDone(ctx context.Context, sess *term.Session, pane herdr.Pane, outcome turnOutcome) bool {
	ev := s.startupSuppressEvidence(ctx, sess, pane, outcome.round, outcome)
	return ev.LiveRead && ev.Complete && ev.Positive
}
