package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// hostAccountID uniquely identifies a remote login account independent of
// which host record in Corral's database points to it: SSH host-key
// fingerprint + login username (falling back to "host:<id>" when unpinned).
type hostAccountID struct {
	fingerprint string
	username    string
}

// agentNotifyKey is the canonical per-agent identity across both the terminal
// session herdr watcher and corrald's agent.status stream.
type agentNotifyKey struct {
	userID int64
	acct   hostAccountID
	socket string
	paneID string
}

// agentAlertLabels builds the user-facing agent name (English & Chinese) and
// location subtitle ("<host> · <workspace> · <program>") shared by both
// terminal-session herdr notifications and corrald background notifications.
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

// agentIdentityTag builds one deterministic, URL-safe notification tag
// ("herdr-<8hex>-<pane>", <= 32 chars in typical herdr pane naming so Web Push
// Topic preserves the pane id) keyed by canonical agent identity so newer
// alerts replace earlier ones on the device regardless of which source or host
// record alias sent them.
func agentIdentityTag(acct hostAccountID, socket, paneID string) string {
	cleanPane := strings.ReplaceAll(paneID, ":", "-")
	sum := sha256.Sum256([]byte(acct.fingerprint + "\x00" + acct.username + "\x00" + socket))
	return "herdr-" + hex.EncodeToString(sum[:4]) + "-" + cleanPane
}

type notifySource int

const (
	notifySourceTerminal notifySource = iota
	notifySourceCorrald
)

type agentTransitionInput struct {
	source notifySource
	key    agentNotifyKey

	hostID     int64
	hostName   string
	workspace  string
	paneLabel  string
	paneAgent  string
	paneTitle  string
	terminalID string
	stateSeq   int64
	from       string
	to         string

	// Terminal-source fields (nil/zero for corrald source).
	sess       *term.Session
	herdrTr    herdr.Transition
	herdrRound int64

	// Corrald-source fields (nil/zero for terminal source).
	corraldHostIDs []int64
	corraldEv      proto.AgentStatusEventData

	// pendingReplace carries a waitAlert already removed from waitAlerts when
	// handing off an aborted in-flight replacement to the other source.
	pendingReplace *waitAlert
}

type transitionEventID struct {
	to         string
	terminalID string
	stateSeq   int64
	round      int64
}

type transitionClaim struct {
	id            uint64
	source        notifySource
	to            string
	round         int64
	evID          transitionEventID
	fallback      *agentTransitionInput
	replacedAlert *waitAlert
}

type agentNotifyState struct {
	status      string
	round       int64
	maxSeqByTID map[string]int64
	corraldLive bool
	waitTag     string
	inFlight    *transitionClaim
	lastDecided *transitionEventID
	updatedAt   time.Time
}

type transitionDecision int

const (
	decisionNoop transitionDecision = iota
	decisionLeaveBlocked
	decisionBlocked
	decisionDone
)

type transitionTicket struct {
	decision transitionDecision
	claimID  uint64
	round    int64
	tag      string
	prevTag  string
}

type claimOutcome int

const (
	claimCompleted     claimOutcome = iota // delivered or cleanly suppressed (watched, quiet, moved)
	claimHeldForBg                         // suppressed only while background subagents run; allow re-check when they finish
	claimTransportLost                     // source session/connection died mid-flight; do not mark decided, hand off fallback
)

const (
	agentNotifyStateTTL = 24 * time.Hour
	agentNotifyStateMax = 4096
)

// agentNotifyPipeline holds one unified per-agent state machine shared by both
// the terminal-session herdr watcher and corrald's agent.status stream.
// Lock order: leaf lock (never calls Server/Store/gw methods while holding mu).
type agentNotifyPipeline struct {
	mu     sync.Mutex
	seq    uint64
	agents map[agentNotifyKey]*agentNotifyState
}

func matchesTransitionEvent(ev transitionEventID, in agentTransitionInput, curStatus string, curRound int64) bool {
	if ev.to != in.to {
		return false
	}
	if in.terminalID != "" && in.stateSeq > 0 && ev.terminalID != "" && ev.stateSeq > 0 {
		return ev.terminalID == in.terminalID && ev.stateSeq == in.stateSeq
	}
	return curStatus == in.to && ev.round == curRound
}

func (p *agentNotifyPipeline) pruneLocked(now time.Time) {
	if len(p.agents) <= agentNotifyStateMax {
		return
	}
	for k, st := range p.agents {
		if st.inFlight == nil && !st.corraldLive && now.Sub(st.updatedAt) > agentNotifyStateTTL {
			delete(p.agents, k)
		}
	}
	if len(p.agents) <= agentNotifyStateMax {
		return
	}
	type item struct {
		k  agentNotifyKey
		at time.Time
	}
	var evictable []item
	for k, st := range p.agents {
		if st.inFlight == nil && !(st.corraldLive && st.status == herdr.StatusBlocked) {
			evictable = append(evictable, item{k: k, at: st.updatedAt})
		}
	}
	sort.Slice(evictable, func(i, j int) bool { return evictable[i].at.Before(evictable[j].at) })
	drop := len(p.agents) - agentNotifyStateMax
	if drop > len(evictable) {
		drop = len(evictable)
	}
	for i := 0; i < drop; i++ {
		delete(p.agents, evictable[i].k)
	}
}

func (p *agentNotifyPipeline) beginTransition(in agentTransitionInput, computedTag string) transitionTicket {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.agents == nil {
		p.agents = make(map[agentNotifyKey]*agentNotifyState)
	}
	now := time.Now()
	p.pruneLocked(now)

	st := p.agents[in.key]
	if st == nil {
		st = &agentNotifyState{}
		p.agents[in.key] = st
	}
	st.updatedAt = now
	if in.source == notifySourceCorrald {
		st.corraldLive = true
	}

	// Ignore out-of-order stale events from a slower source when herdr provides
	// monotonic (terminal_id, state_change_seq).
	if in.terminalID != "" && in.stateSeq > 0 {
		if st.maxSeqByTID == nil {
			st.maxSeqByTID = make(map[string]int64, 2)
		}
		if prevMax := st.maxSeqByTID[in.terminalID]; in.stateSeq < prevMax {
			return transitionTicket{decision: decisionNoop}
		} else if in.stateSeq > prevMax {
			st.maxSeqByTID[in.terminalID] = in.stateSeq
		}
	}

	// If this exact transition is already in flight, attach the second source as
	// an emergency fallback (used ONLY if the first source's transport dies
	// before delivering) and return without sending a duplicate.
	if st.inFlight != nil && matchesTransitionEvent(st.inFlight.evID, in, st.status, st.round) {
		if st.inFlight.source != in.source && st.inFlight.fallback == nil {
			cp := in
			st.inFlight.fallback = &cp
		}
		return transitionTicket{decision: decisionNoop}
	}

	// If this exact transition was already decided (delivered or cleanly
	// suppressed), the second source's report is a no-op.
	if st.lastDecided != nil && matchesTransitionEvent(*st.lastDecided, in, st.status, st.round) {
		return transitionTicket{decision: decisionNoop}
	}

	prevStatus := st.status
	if st.status != in.to {
		st.status = in.to
		st.round++
		st.inFlight = nil
	} else {
		if st.round == 0 {
			st.round = 1
		} else if in.terminalID != "" && in.stateSeq > 0 && st.lastDecided != nil && st.lastDecided.round == st.round {
			st.round++
		}
		st.inFlight = nil
	}

	evID := transitionEventID{
		to:         in.to,
		terminalID: in.terminalID,
		stateSeq:   in.stateSeq,
		round:      st.round,
	}

	leavingBlocked := (in.from == herdr.StatusBlocked || prevStatus == herdr.StatusBlocked) && in.to != herdr.StatusBlocked
	if leavingBlocked {
		prevTag := st.waitTag
		if prevTag == "" {
			prevTag = computedTag
		}
		st.waitTag = ""
		p.seq++
		claim := &transitionClaim{
			id:            p.seq,
			source:        in.source,
			to:            in.to,
			round:         st.round,
			evID:          evID,
			replacedAlert: in.pendingReplace,
		}
		st.inFlight = claim
		return transitionTicket{
			decision: decisionLeaveBlocked,
			claimID:  claim.id,
			round:    st.round,
			tag:      computedTag,
			prevTag:  prevTag,
		}
	}

	if in.to == herdr.StatusBlocked {
		st.waitTag = computedTag
		p.seq++
		claim := &transitionClaim{
			id:     p.seq,
			source: in.source,
			to:     in.to,
			round:  st.round,
			evID:   evID,
		}
		st.inFlight = claim
		return transitionTicket{
			decision: decisionBlocked,
			claimID:  claim.id,
			round:    st.round,
			tag:      computedTag,
		}
	}

	if in.to == herdr.StatusDone && in.from == herdr.StatusWorking {
		p.seq++
		claim := &transitionClaim{
			id:     p.seq,
			source: in.source,
			to:     in.to,
			round:  st.round,
			evID:   evID,
		}
		st.inFlight = claim
		return transitionTicket{
			decision: decisionDone,
			claimID:  claim.id,
			round:    st.round,
			tag:      computedTag,
		}
	}

	// Non-alerting state change (e.g. done -> working, working -> idle): mark
	// decided so the second source does not advance round again.
	st.lastDecided = &evID
	return transitionTicket{decision: decisionNoop, round: st.round}
}

func (p *agentNotifyPipeline) attachReplacedAlert(key agentNotifyKey, claimID uint64, al *waitAlert) {
	if al == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if st := p.agents[key]; st != nil && st.inFlight != nil && st.inFlight.id == claimID {
		st.inFlight.replacedAlert = al
	}
}

func (p *agentNotifyPipeline) finishClaim(key agentNotifyKey, claimID uint64, outcome claimOutcome) (*agentTransitionInput, *waitAlert) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.agents[key]
	if st == nil || st.inFlight == nil || st.inFlight.id != claimID {
		return nil, nil
	}
	claim := st.inFlight
	st.inFlight = nil
	switch outcome {
	case claimCompleted:
		ev := claim.evID
		st.lastDecided = &ev
		return nil, nil
	case claimHeldForBg:
		return nil, nil
	case claimTransportLost:
		return claim.fallback, claim.replacedAlert
	default:
		return nil, nil
	}
}

func (p *agentNotifyPipeline) stillIn(key agentNotifyKey, round int64, wantStatus string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.agents[key]
	return st != nil && st.round == round && st.status == wantStatus
}

func (p *agentNotifyPipeline) sameRound(key agentNotifyKey, round int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.agents[key]
	return st != nil && st.round == round
}

func (p *agentNotifyPipeline) clearCorraldAccount(userID int64, acct hostAccountID) {
	if userID <= 0 || acct.fingerprint == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, st := range p.agents {
		if k.userID == userID && k.acct == acct {
			st.corraldLive = false
		}
	}
}

func (p *agentNotifyPipeline) countCorraldWaiting(userID int64, covered map[serverIdentity]bool) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for k, st := range p.agents {
		if k.userID != userID || !st.corraldLive || st.status != herdr.StatusBlocked {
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

func (s *Server) sendNotification(ctx context.Context, userID int64, note notify.Note) bool {
	if s.notifier == nil {
		return false
	}
	ok := s.notifier.Send(ctx, userID, note)
	if ok && s.onNotifySend != nil {
		s.onNotifySend(userID, note)
	}
	return ok
}

func (s *Server) reconcileCorraldWatchForUser(userID int64) {
	if s == nil || s.corrald == nil || userID <= 0 {
		return
	}
	s.corrald.ReconcileWatchForUser(userID)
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

func (s *Server) isHostCorraldEnabled(userID, hostID int64, acct hostAccountID) bool {
	if s == nil || s.corrald == nil || userID <= 0 {
		return false
	}
	if hostID > 0 && (s.corrald.IsAgentStatusEligible(userID, hostID) || s.corrald.IsHostEnabled(userID, hostID)) {
		return true
	}
	if acct.fingerprint != "" && acct.username != "" &&
		s.corrald.HasEligibleAgentStatusForAccount(userID, acct.fingerprint, acct.username) {
		return true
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

// isAgentWatched reports whether userID is currently looking at (acct, socket,
// paneID) on any running terminal session (agents page look or visible terminal
// focused on that pane), strictly scoped to the same host account AND herdr
// socket so viewing w1:p1 on socket A never suppresses w1:p1 on socket B.
func (s *Server) isAgentWatched(userID int64, acct hostAccountID, socket, paneID string, directSess *term.Session) bool {
	if s == nil || paneID == "" {
		return false
	}
	if directSess != nil && s.paneWatched(directSess.ID, paneID) {
		return true
	}
	if s.terms == nil || userID <= 0 {
		return false
	}
	for _, rs := range s.terms.RunningAll() {
		if rs.OwnerID != userID {
			continue
		}
		if directSess != nil && rs.ID == directSess.ID {
			continue
		}
		rsSock := s.herdrSocks.get(rs.ID)
		if socket != "" {
			if rsSock != socket {
				continue
			}
		} else if rsSock != "" {
			continue
		}
		rsAcct := s.herdrSocks.accountOf(rs.ID)
		if rsAcct.fingerprint == "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			rsAcct = s.hostAccountOf(ctx, userID, rs.HostID, nil)
			cancel()
		}
		if rsAcct != acct {
			continue
		}
		if s.paneWatched(rs.ID, paneID) {
			return true
		}
	}
	return false
}

// herdrSessionForAccountSocket finds a running terminal session for (userID,
// acct, socket) so alerts sent via corrald can open directly to that agent
// card when a live session exists, falling back to "/agents" otherwise.
func (s *Server) herdrSessionForAccountSocket(userID int64, acct hostAccountID, socket string) *term.Session {
	if s == nil || s.terms == nil || userID <= 0 || socket == "" {
		return nil
	}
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
		if rsAcct == acct {
			return rs
		}
	}
	return nil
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

func (s *Server) sourceLive(in agentTransitionInput) bool {
	switch in.source {
	case notifySourceTerminal:
		return in.sess != nil && in.sess.State() == term.StateRunning
	case notifySourceCorrald:
		return s.corraldEligibleAny(in.key.userID, in.corraldHostIDs)
	default:
		return false
	}
}

func (s *Server) stillDone(in agentTransitionInput, round int64) bool {
	if !s.agentNotify.stillIn(in.key, round, herdr.StatusDone) {
		return false
	}
	if in.source == notifySourceTerminal && in.sess != nil && in.herdrRound > 0 {
		if rs := s.herdrSocks.roundsOf(in.sess.ID); rs != nil {
			x, ok := rs.current(in.key.paneID)
			return ok && x.n == in.herdrRound && x.status == herdr.StatusDone
		}
	}
	return true
}

func (s *Server) movedRound(in agentTransitionInput, round int64) bool {
	if !s.agentNotify.sameRound(in.key, round) {
		return true
	}
	if in.source == notifySourceTerminal && in.sess != nil && in.herdrRound > 0 {
		if rs := s.herdrSocks.roundsOf(in.sess.ID); rs != nil {
			x, ok := rs.current(in.key.paneID)
			return !ok || x.n != in.herdrRound
		}
	}
	return false
}

func (s *Server) agentAlertTag(in agentTransitionInput) string {
	if in.source == notifySourceTerminal {
		if in.key.socket == "" || !s.isHostCorraldEnabled(in.key.userID, in.hostID, in.key.acct) {
			return waitTagPrefix(in.sess.ID) + strings.ReplaceAll(in.key.paneID, ":", "-")
		}
	}
	return agentIdentityTag(in.key.acct, in.key.socket, in.key.paneID)
}

func (s *Server) agentAlertURL(in agentTransitionInput) string {
	if in.source == notifySourceTerminal && in.sess != nil {
		return agentAddress(in.sess.ID, in.key.paneID)
	}
	if rs := s.herdrSessionForAccountSocket(in.key.userID, in.key.acct, in.key.socket); rs != nil {
		return agentAddress(rs.ID, in.key.paneID)
	}
	return "/agents"
}

func (s *Server) onCorraldHostDisconnected(refs []gw.HostUserRef) {
	if s == nil {
		return
	}
	type userAcct struct {
		userID int64
		acct   hostAccountID
	}
	seen := make(map[userAcct]struct{}, len(refs))
	for _, ref := range refs {
		if ref.UserID <= 0 {
			continue
		}
		acct := s.accountFromHostUserRef(ref)
		ua := userAcct{userID: ref.UserID, acct: acct}
		if _, dup := seen[ua]; dup {
			continue
		}
		seen[ua] = struct{}{}
		if s.corrald != nil && acct.fingerprint != "" && acct.username != "" &&
			s.corrald.HasEligibleAgentStatusForAccount(ref.UserID, acct.fingerprint, acct.username) {
			continue
		}
		s.agentNotify.clearCorraldAccount(ref.UserID, acct)
		s.waitAlerts.dropAccount(ref.UserID, acct)
	}
}

// onCorraldAgentStatus normalizes corrald's agent.status event per (user,
// canonical host account) and feeds it into the unified notification pipeline.
func (s *Server) onCorraldAgentStatus(refs []gw.HostUserRef, ev proto.AgentStatusEventData) {
	if s == nil || s.notifier == nil || s.corrald == nil || len(refs) == 0 || ev.PaneID == "" || ev.To == "" {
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
		primaryHostID := eligible[0]
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		h, herr := s.store.Host(ctx, ua.userID, primaryHostID)
		cancel()
		if herr != nil || h == nil {
			continue
		}

		s.handleAgentTransition(agentTransitionInput{
			source: notifySourceCorrald,
			key: agentNotifyKey{
				userID: ua.userID,
				acct:   ua.acct,
				socket: ev.Socket,
				paneID: ev.PaneID,
			},
			hostID:         primaryHostID,
			hostName:       h.Name,
			workspace:      ev.Workspace,
			paneLabel:      ev.Label,
			paneAgent:      ev.Agent,
			paneTitle:      ev.Title,
			terminalID:     ev.TerminalID,
			stateSeq:       ev.StateSeq,
			from:           ev.From,
			to:             ev.To,
			corraldHostIDs: eligible,
			corraldEv:      ev,
		})
	}
}

// handleAgentTransition is the single notification pipeline for both the
// terminal-session herdr watcher and corrald's agent.status stream. Every
// transition is decided once per canonical agent identity regardless of which
// source reports it first, and all safeguards (bgAwait / Claude pending
// background subagent checks, still/moved re-checks, socket-scoped watching
// suppression, delivery-time connection/session liveness checks, chime rules)
// apply uniformly.
func (s *Server) handleAgentTransition(in agentTransitionInput) {
	if s == nil || s.notifier == nil || in.key.userID <= 0 || in.key.paneID == "" || in.to == "" {
		return
	}

	tag := s.agentAlertTag(in)
	ticket := s.agentNotify.beginTransition(in, tag)
	if ticket.decision == decisionNoop {
		return
	}

	agent, agentZh, where := agentAlertLabels(in.hostName, in.workspace, in.paneLabel, in.paneAgent)
	note := notify.Note{
		Body:   where,
		BodyZh: where,
		URL:    s.agentAlertURL(in),
		Tag:    ticket.tag,
	}

	switch ticket.decision {
	case decisionLeaveBlocked:
		s.deliverLeaveBlocked(in, ticket, note, agent, agentZh, where)
	case decisionBlocked:
		s.deliverBlocked(in, ticket, note, agent, agentZh)
	case decisionDone:
		s.deliverDone(in, ticket, note, agent, agentZh, where)
	}
}

func (s *Server) handoffTransportLost(in agentTransitionInput, claimID uint64) {
	fb, repAl := s.agentNotify.finishClaim(in.key, claimID, claimTransportLost)
	if fb != nil {
		if repAl != nil {
			fb.pendingReplace = repAl
		}
		go s.handleAgentTransition(*fb)
	}
}

func (s *Server) deliverLeaveBlocked(in agentTransitionInput, ticket transitionTicket, note notify.Note, agent, agentZh, where string) {
	al := in.pendingReplace
	if al == nil {
		al = s.waitAlerts.end(ticket.prevTag)
		if al == nil && ticket.prevTag != ticket.tag {
			al = s.waitAlerts.end(ticket.tag)
		}
	}
	if al == nil {
		// If an intermediate blocked -> working transition was coalesced away
		// (so the caller observed working -> done) and no "needs you" alert was
		// shown while blocked (e.g. the user was looking at it then), deliver
		// the normal "finished" alert instead of dropping it.
		if in.from == herdr.StatusWorking && in.to == herdr.StatusDone {
			s.deliverDone(in, ticket, note, agent, agentZh, where)
			return
		}
		s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
		return
	}
	s.agentNotify.attachReplacedAlert(in.key, ticket.claimID, al)

	note.Tag = al.tag
	note.Replace, note.Quiet = true, true
	note.Title, note.TitleZh = agent+" no longer waits for you", agentZh+" 不再等你了"

	if in.to != herdr.StatusDone {
		if !s.sourceLive(in) {
			s.handoffTransportLost(in, ticket.claimID)
			return
		}
		s.replaceAlert(in.key.userID, al, note)
		s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
		return
	}

	// Leaving "blocked" straight into "done": upgrade the replacement to
	// "finished" unless background subagents are still running or another round
	// started meanwhile. Re-check source liveness after every async read.
	go func() {
		var (
			bgSt      = bgNone
			tailRaw   []byte
			claudeRec bgRecord
			hasClaude bool
		)
		switch in.source {
		case notifySourceTerminal:
			bgSt = s.bgAwait(in.sess.ID, in.key.paneID, in.herdrRound)
		case notifySourceCorrald:
			tailRaw = s.corraldReadTail(in.key.userID, in.hostID, in.corraldEv)
			if isClaudeAgentName(in.paneAgent) && len(tailRaw) > 0 {
				claudeRec = parseClaudeTurnTail(tailRaw)
				hasClaude = true
				if claudeRec.n > 0 {
					bgSt = bgRunning
				}
			}
		}

		if s.movedRound(in, ticket.round) {
			s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
			return
		}
		if !s.sourceLive(in) {
			s.handoffTransportLost(in, ticket.claimID)
			return
		}

		if bgSt != bgRunning && bgSt != bgMoved && s.stillDone(in, ticket.round) {
			var body, bodyZh string
			switch in.source {
			case notifySourceTerminal:
				body, bodyZh = s.doneBody(in.sess, in.herdrTr, in.herdrRound, where)
			case notifySourceCorrald:
				body, bodyZh = corraldDoneBodyFromTail(in.corraldEv, tailRaw, claudeRec, hasClaude, where)
			}
			if s.movedRound(in, ticket.round) {
				s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
				return
			}
			if !s.sourceLive(in) {
				s.handoffTransportLost(in, ticket.claimID)
				return
			}
			if s.stillDone(in, ticket.round) {
				note.Title, note.TitleZh = agent+" finished", agentZh+" 已完成"
				note.Body, note.BodyZh = body, bodyZh
			}
		}

		if !s.sourceLive(in) {
			s.handoffTransportLost(in, ticket.claimID)
			return
		}
		s.replaceAlert(in.key.userID, al, note)
		s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
	}()
}

func (s *Server) deliverBlocked(in agentTransitionInput, ticket transitionTicket, note notify.Note, agent, agentZh string) {
	sessID := ""
	if in.source == notifySourceTerminal && in.sess != nil {
		sessID = in.sess.ID
	}
	wait := s.waitAlerts.beginFor(ticket.tag, in.key.userID, sessID, in.key.acct)
	if s.isAgentWatched(in.key.userID, in.key.acct, in.key.socket, in.key.paneID, in.sess) {
		s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
		return
	}

	note.Title, note.TitleZh = agent+" needs you", agentZh+" 在等你处理"
	note.Distinct = true

	if in.source == notifySourceTerminal {
		go func() {
			al := &waitAlert{
				tag:     ticket.tag,
				wait:    wait,
				user:    in.key.userID,
				session: in.sess.ID,
				acct:    in.key.acct,
				pane:    in.key.paneID,
			}
			if text, digest, ok := s.waitingScreen(in.sess, in.key.paneID); ok {
				w := waitQuestion(text)
				if w.question != "" {
					note.Body += "\n" + w.question
				}
				if w.complete && len(w.menu) >= 2 {
					first, last := w.menu[0], w.menu[len(w.menu)-1]
					if len([]rune(first.label)) <= waitLabelMax && len([]rune(last.label)) <= waitLabelMax {
						al.digest, al.token, al.keys = digest, randomToken(), map[string]bool{}
						for _, c := range []waitChoice{first, last} {
							note.Actions = append(note.Actions, notify.Action{Action: c.key, Title: c.label})
							al.keys[c.key] = true
						}
						note.Answer = al.token
					}
				}
			} else if in.paneTitle != "" {
				note.Body += "\n" + truncate(in.paneTitle, 120)
			}
			note.BodyZh = note.Body

			// Delivery-time liveness check: if the terminal session closed
			// during the screen read, hand off to corrald's fallback (or leave
			// undecided for a subsequent corrald report) instead of dropping
			// the alert altogether.
			if !s.sourceLive(in) {
				s.handoffTransportLost(in, ticket.claimID)
				return
			}
			if !s.agentNotify.stillIn(in.key, ticket.round, herdr.StatusBlocked) ||
				s.isAgentWatched(in.key.userID, in.key.acct, in.key.socket, in.key.paneID, in.sess) {
				s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
				return
			}
			s.waitAlerts.send(al, func() bool { return s.sendNotification(context.Background(), in.key.userID, note) })
			s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
		}()
		return
	}

	// Corrald source: screen text was captured at transition time.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	enabled := s.userHasNotificationsEnabled(ctx, in.key.userID)
	cancel()
	if !enabled {
		s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
		return
	}
	if in.corraldEv.ScreenText != "" {
		w := waitQuestion(in.corraldEv.ScreenText)
		if w.question != "" {
			note.Body += "\n" + w.question
		}
	} else if in.paneTitle != "" {
		note.Body += "\n" + truncate(in.paneTitle, 120)
	}
	note.BodyZh = note.Body

	if !s.sourceLive(in) {
		s.handoffTransportLost(in, ticket.claimID)
		return
	}
	if !s.agentNotify.stillIn(in.key, ticket.round, herdr.StatusBlocked) ||
		s.isAgentWatched(in.key.userID, in.key.acct, in.key.socket, in.key.paneID, nil) {
		s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
		return
	}
	al := &waitAlert{
		tag:  ticket.tag,
		wait: wait,
		user: in.key.userID,
		acct: in.key.acct,
		pane: in.key.paneID,
	}
	s.waitAlerts.send(al, func() bool { return s.sendNotification(context.Background(), in.key.userID, note) })
	s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
}

func (s *Server) deliverDone(in agentTransitionInput, ticket transitionTicket, note notify.Note, agent, agentZh, where string) {
	if s.isAgentWatched(in.key.userID, in.key.acct, in.key.socket, in.key.paneID, in.sess) {
		s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
		return
	}
	if in.source == notifySourceCorrald {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		enabled := s.userHasNotificationsEnabled(ctx, in.key.userID)
		cancel()
		if !enabled {
			s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
			return
		}
		if in.corraldEv.LogMtimeMs > 0 && in.corraldEv.HostNowMs > 0 && doneQuiet(in.corraldEv.LogMtimeMs, in.corraldEv.HostNowMs) {
			s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
			return
		}
	}

	doneAt := time.Now().UnixMilli()
	note.Title, note.TitleZh, note.Quiet = agent+" finished", agentZh+" 已完成", true

	go func() {
		var (
			tailRaw   []byte
			claudeRec bgRecord
			hasClaude bool
		)
		switch in.source {
		case notifySourceTerminal:
			switch s.bgAwait(in.sess.ID, in.key.paneID, in.herdrRound) {
			case bgRunning:
				s.agentNotify.finishClaim(in.key, ticket.claimID, claimHeldForBg)
				return
			case bgMoved:
				s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
				return
			}
		case notifySourceCorrald:
			tailRaw = s.corraldReadTail(in.key.userID, in.hostID, in.corraldEv)
			if isClaudeAgentName(in.paneAgent) && len(tailRaw) > 0 {
				claudeRec = parseClaudeTurnTail(tailRaw)
				hasClaude = true
				if claudeRec.n > 0 {
					s.agentNotify.finishClaim(in.key, ticket.claimID, claimHeldForBg)
					return
				}
			}
		}

		if !s.sourceLive(in) {
			s.handoffTransportLost(in, ticket.claimID)
			return
		}
		if !s.stillDone(in, ticket.round) ||
			s.isAgentWatched(in.key.userID, in.key.acct, in.key.socket, in.key.paneID, in.sess) {
			s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
			return
		}

		switch in.source {
		case notifySourceTerminal:
			lctx, cancel := context.WithTimeout(context.Background(), seenRecheckWait)
			wrote, known := s.paneLogWrote(lctx, in.sess, in.herdrTr.Pane)
			cancel()
			if known && doneQuiet(wrote, doneAt) {
				s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
				return
			}
			note.Body, note.BodyZh = s.doneBody(in.sess, in.herdrTr, in.herdrRound, where)
		case notifySourceCorrald:
			note.Body, note.BodyZh = corraldDoneBodyFromTail(in.corraldEv, tailRaw, claudeRec, hasClaude, where)
		}

		// Delivery-time rule: re-check source liveness, state/round, and
		// looking-at-it after all async reads before sending.
		if !s.sourceLive(in) {
			s.handoffTransportLost(in, ticket.claimID)
			return
		}
		if !s.stillDone(in, ticket.round) ||
			s.isAgentWatched(in.key.userID, in.key.acct, in.key.socket, in.key.paneID, in.sess) {
			s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
			return
		}

		note.Quiet = !s.chimeOnDone(in.key.userID)
		s.sendNotification(context.Background(), in.key.userID, note)
		s.agentNotify.finishClaim(in.key, ticket.claimID, claimCompleted)
	}()
}

func isClaudeAgentName(agent string) bool {
	return strings.Contains(strings.ToLower(agent), "claude")
}

func (s *Server) corraldReadTail(userID, hostID int64, ev proto.AgentStatusEventData) []byte {
	if ev.LogPath == "" || s == nil || s.corrald == nil {
		return nil
	}
	cl, ok := s.CorraldClient(userID, hostID, "tails")
	if !ok || cl == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), saidCodexWait)
	out, err := cl.Tails(ctx, []string{ev.LogPath})
	cancel()
	if err != nil {
		return nil
	}
	parts := splitTails(string(out), []string{ev.LogPath})
	tail := parts[ev.LogPath]
	if tail == "" {
		return nil
	}
	return []byte(tail)
}

func corraldDoneBodyFromTail(ev proto.AgentStatusEventData, raw []byte, claudeRec bgRecord, hasClaude bool, where string) (string, string) {
	said := plainWords(corraldLastAnswerFromTail(ev.Agent, raw, claudeRec, hasClaude))
	if said == "" && titleSays(ev.Title, ev.Agent) {
		said = truncate(maskSecrets(ev.Title), doneSaidMax)
	}
	if said == "" {
		return where, where
	}
	return said + "\n" + where, said + "\n" + where
}

func corraldLastAnswerFromTail(agent string, raw []byte, claudeRec bgRecord, hasClaude bool) string {
	if len(raw) == 0 {
		return ""
	}
	a := strings.ToLower(agent)
	switch {
	case strings.Contains(a, "claude"):
		if hasClaude && claudeRec.said != "" {
			return claudeRec.said
		}
		return lastSaidIn(bytes.Split(raw, []byte("\n")))
	case strings.Contains(a, "codex"):
		return codexLastSaid(raw)
	case a == "agy" || strings.Contains(a, "antigravity"):
		return agyLastSaid(raw)
	default:
		return ""
	}
}
