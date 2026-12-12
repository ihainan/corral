package web

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// maxPaneSIDHistory bounds the number of historical session IDs remembered per
// live agent process (pid + start ticks) so repeated /branch and /clear actions
// within one process never grow memory unboundedly.
const maxPaneSIDHistory = 16

// maxLocatedPanes bounds the number of pane locate records retained per
// watched terminal session. When full, closed panes and tombstones are evicted
// first, falling back to oldest-first (LRU) so newly created panes can always
// be recorded.
const maxLocatedPanes = 256

// claudeSessionInfo is the unified resolution of a pane's active Claude Code
// (or Antigravity CLI) session and the aliases observed for that exact live
// process (same pid + start ticks).
type claudeSessionInfo struct {
	// Current is the authoritative active session ID for the pane: the
	// /proc-located session ID (sessions/<pid>.json matched by procStart for
	// Claude Code; presence/<uuid>.lock for agy) when available, falling back
	// to herdr's agent_session only when no located session exists.
	Current string
	// Aliases lists all unique lowercase session IDs belonging to the same
	// process (Current, earlier SIDs observed on the same pid+start, the
	// process's verified background task directory SID, and herdr's reported
	// SID when it belongs to the same process).
	Aliases []string
	// Log is the located log path for Current, when known.
	Log string
	// Agent is the canonical agent kind of the located record ("claude", "agy", ...).
	Agent string
	// PID and Start identify the located OS process (0 when unknown).
	PID   int64
	Start int64
	// TermID is the herdr terminal_id observed with the located process.
	TermID string
	// BootID is the remote host boot_id observed with the located process.
	BootID string
	// HasLocated is true when Current came from a valid process locate.
	HasLocated bool
	// TermMismatch is true when a cached locate entry exists for this pane but
	// its TerminalID disagrees with the live herdr pane's TerminalID.
	TermMismatch bool
}

func isZeroSessionUUID(sid string) bool {
	return strings.EqualFold(strings.TrimSpace(sid), convoNoSession)
}

func isValidLocatedSID(sid string) bool {
	sid = strings.TrimSpace(sid)
	return convoUUID.MatchString(sid) && !isZeroSessionUUID(sid)
}

func normalizeSessionID(sid string) string {
	sid = strings.TrimSpace(sid)
	if isZeroSessionUUID(sid) {
		return ""
	}
	if convoUUID.MatchString(sid) {
		return strings.ToLower(sid)
	}
	return sid
}

func appendBoundedSID(list []string, sid string, limit int) []string {
	return appendBoundedSIDPinning(list, sid, limit)
}

// appendBoundedSIDPinning appends sid to list (deduplicated case-insensitively)
// and enforces limit by evicting the oldest entry that is NOT sid and NOT in
// pinned (e.g. the session ID herdr is still actively reporting for this pane).
func appendBoundedSIDPinning(list []string, sid string, limit int, pinned ...string) []string {
	sid = normalizeSessionID(sid)
	if sid == "" {
		return list
	}
	if slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, sid) }) {
		return list
	}
	out := append(append([]string(nil), list...), sid)
	if limit <= 0 || len(out) <= limit {
		return out
	}
	isPinned := func(candidate string) bool {
		if strings.EqualFold(candidate, sid) {
			return true
		}
		for _, p := range pinned {
			p = normalizeSessionID(p)
			if p != "" && strings.EqualFold(candidate, p) {
				return true
			}
		}
		return false
	}
	for len(out) > limit {
		evictIdx := -1
		for i, item := range out {
			if !isPinned(item) {
				evictIdx = i
				break
			}
		}
		if evictIdx < 0 {
			evictIdx = 0
		}
		out = append(out[:evictIdx], out[evictIdx+1:]...)
	}
	return out
}

func (c claudeSessionInfo) has(sid string) bool {
	sid = normalizeSessionID(sid)
	if sid == "" {
		return false
	}
	if c.Current != "" && strings.EqualFold(c.Current, sid) {
		return true
	}
	return slices.ContainsFunc(c.Aliases, func(s string) bool { return strings.EqualFold(s, sid) })
}

func (c claudeSessionInfo) all() []string {
	var out []string
	if c.Current != "" {
		out = append(out, c.Current)
	}
	for _, a := range c.Aliases {
		if a != "" && !slices.ContainsFunc(out, func(s string) bool { return strings.EqualFold(s, a) }) {
			out = append(out, a)
		}
	}
	return out
}

func isTrackedProcAgent(agent string) bool {
	a := strings.ToLower(strings.TrimSpace(agent))
	return strings.Contains(a, "claude") || strings.Contains(a, "agy") || strings.Contains(a, "antigravity")
}

// evictLocatedPaneLocked drops one entry from m when it is at capacity:
// closed panes (absent from live) and empty tombstones are preferred (oldest
// first), falling back to the overall oldest entry (LRU).
func evictLocatedPaneLocked(m map[string]locatedAt, live map[string]bool) {
	if len(m) == 0 {
		return
	}
	var closedKey string
	var closedAt time.Time
	hasClosed := false
	var oldestKey string
	var oldestAt time.Time
	hasOldest := false
	for k, v := range m {
		if !hasOldest || v.at.Before(oldestAt) {
			oldestKey, oldestAt, hasOldest = k, v.at, true
		}
		isClosed := v.sid == "" || (live != nil && !live[k])
		if isClosed && (!hasClosed || v.at.Before(closedAt)) {
			closedKey, closedAt, hasClosed = k, v.at, true
		}
	}
	if hasClosed {
		delete(m, closedKey)
		return
	}
	if hasOldest {
		delete(m, oldestKey)
	}
}

// setLocatedProc records what a pane was located to run by a scan begun at at,
// tracking per-(pid, start) session history across /branch and /clear and
// clearing that history whenever the underlying OS process or terminal changes.
func (h *herdrSockets) setLocatedProc(id, pane string, pid, start int64, agent, sid, log, termID string, at time.Time) {
	h.setLocatedProcBound(id, pane, pid, start, agent, sid, log, termID, "", "", "", at)
}

func (h *herdrSockets) setLocatedProcBound(id, pane string, pid, start int64, agent, sid, log, termID, hostConfig, herdrInst, bootID string, at time.Time) {
	if h == nil || id == "" || pane == "" {
		return
	}
	// Never let the all-zero UUID sentinel (e.g. agy before its presence lock
	// is readable) enter current session or alias caches, nor clear a valid
	// existing record.
	if isZeroSessionUUID(sid) {
		return
	}
	sid = normalizeSessionID(sid)
	log = strings.TrimSpace(log)
	termID = sanitizeTermID(termID)
	agent = canonicalAgentKind(agent)
	hostConfig = strings.TrimSpace(hostConfig)
	herdrInst = strings.TrimSpace(herdrInst)
	bootID = strings.ToLower(strings.TrimSpace(bootID))
	if !convoUUID.MatchString(bootID) {
		bootID = ""
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.path[id]; !ok {
		return // (not watched: nothing reads it)
	}
	if h.located == nil {
		h.located = map[string]map[string]locatedAt{}
	}
	m := h.located[id]
	if m == nil {
		m = map[string]locatedAt{}
		h.located[id] = m
	}
	was, had := m[pane]
	if had && (at.Before(was.at) || (at.Equal(was.at) && !(was.pid == 0 && pid > 0 && sid != "" && strings.EqualFold(was.sid, sid)))) {
		return
	}
	if sid == "" {
		if !had {
			return
		}
		m[pane] = locatedAt{at: at}
		return
	}
	if !had && len(m) >= maxLocatedPanes {
		evictLocatedPaneLocked(m, h.livePanes[id])
	}

	next := locatedAt{
		sid:        sid,
		at:         at,
		pid:        pid,
		start:      start,
		agent:      agent,
		log:        log,
		termID:     termID,
		hostConfig: hostConfig,
		herdrInst:  herdrInst,
		bootID:     bootID,
	}

	sameProc := had &&
		pid > 0 && start > 0 && was.pid == pid && was.start == start &&
		(termID == "" || was.termID == "" || termID == was.termID) &&
		(agent == "" || was.agent == "" || agent == was.agent) &&
		(hostConfig == "" || was.hostConfig == "" || hostConfig == was.hostConfig) &&
		(herdrInst == "" || was.herdrInst == "" || herdrInst == was.herdrInst) &&
		(bootID == "" || was.bootID == "" || bootID == was.bootID)

	pinHerdr := normalizeSessionID(h.sids[id][pane])
	switch {
	case sameProc:
		if next.termID == "" {
			next.termID = was.termID
		}
		if next.agent == "" {
			next.agent = was.agent
		}
		if next.hostConfig == "" {
			next.hostConfig = was.hostConfig
		}
		if next.herdrInst == "" {
			next.herdrInst = was.herdrInst
		}
		if next.bootID == "" {
			next.bootID = was.bootID
		}
		if next.log == "" && strings.EqualFold(was.sid, sid) {
			next.log = was.log
		}
		next.taskSID = was.taskSID
		next.history = appendBoundedSIDPinning(was.history, sid, maxPaneSIDHistory, pinHerdr, was.taskSID)
	case had && was.pid == 0 && pid > 0 && start > 0 && strings.EqualFold(was.sid, sid) &&
		(termID == "" || was.termID == "" || termID == was.termID) &&
		(agent == "" || was.agent == "" || agent == was.agent):
		// Upgrading an earlier pid-less locate of the exact same session ID.
		next.history = appendBoundedSIDPinning(was.history, sid, maxPaneSIDHistory, pinHerdr, was.taskSID)
		next.taskSID = was.taskSID
	default:
		// Process changed (pid/start/terminal/agent/host/instance/boot changed)
		// or pid-less update: clear prior process history so a new occupant
		// never inherits old aliases.
		next.history = []string{sid}
	}
	m[pane] = next
}

// locatedProcOf returns the full located record for pane on terminal session id.
func (h *herdrSockets) locatedProcOf(id, pane string) (locatedAt, bool) {
	if h == nil || id == "" || pane == "" {
		return locatedAt{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	loc, ok := h.located[id][pane]
	if !ok {
		return locatedAt{}, false
	}
	if len(loc.history) > 0 {
		loc.history = append([]string(nil), loc.history...)
	}
	return loc, true
}

// locatedPanesOf returns all pane IDs that currently have a non-empty located
// session recorded under terminal session id.
func (h *herdrSockets) locatedPanesOf(id string) []string {
	if h == nil || id == "" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.located[id]
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for pane, loc := range m {
		if loc.sid != "" {
			out = append(out, pane)
		}
	}
	return out
}

// noteProcAliasByProc attaches a verified background task output directory SID
// (isTaskDir=true) to any pane whose located Claude process matches (pid, start).
// Monitor environment SIDs (isTaskDir=false) are NOT added to approval aliases
// (Monitor attribution to a pane uses direct process ancestry (ownerPID, ownerStart)).
func (h *herdrSockets) noteProcAliasByProc(id string, pid, start int64, aliasSID string, isTaskDir bool) bool {
	if h == nil || id == "" || pid <= 0 || start <= 0 || !isTaskDir {
		return false
	}
	aliasSID = normalizeSessionID(aliasSID)
	if !isValidLocatedSID(aliasSID) {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.located[id]
	if len(m) == 0 {
		return false
	}
	changed := false
	for pane, loc := range m {
		if loc.pid != pid || loc.start != start || loc.sid == "" {
			continue
		}
		if loc.agent != "" && loc.agent != "claude" {
			continue
		}
		if !strings.EqualFold(loc.taskSID, aliasSID) {
			loc.taskSID = aliasSID
			m[pane] = loc
			changed = true
		}
	}
	return changed
}

// noteProvenAliasByProc attaches a proven same-process session alias (verified
// via DB persistence or post-start log mtime proof) to any pane whose located
// Claude process matches (pid, start).
func (h *herdrSockets) noteProvenAliasByProc(id string, pid, start int64, aliasSID string) bool {
	if h == nil || id == "" || pid <= 0 || start <= 0 {
		return false
	}
	aliasSID = normalizeSessionID(aliasSID)
	if !isValidLocatedSID(aliasSID) {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.located[id]
	if len(m) == 0 {
		return false
	}
	changed := false
	for pane, loc := range m {
		if loc.pid != pid || loc.start != start || loc.sid == "" {
			continue
		}
		if loc.agent != "" && loc.agent != "claude" {
			continue
		}
		if !slices.ContainsFunc(loc.history, func(s string) bool { return strings.EqualFold(s, aliasSID) }) {
			pinHerdr := normalizeSessionID(h.sids[id][pane])
			loc.history = appendBoundedSIDPinning(loc.history, aliasSID, maxPaneSIDHistory, pinHerdr, loc.taskSID, aliasSID)
			m[pane] = loc
			changed = true
		}
	}
	return changed
}

// herdrLocateInstanceKey returns a deterministic identifier for the herdr
// server instance attached to sess, stable across gateway restarts while
// isolating distinct herdr instances sharing a socket path.
func (s *Server) herdrLocateInstanceKey(sess *term.Session, socket string) string {
	if sess == nil {
		return socket
	}
	idSock, idDir := sess.CurrentHerdrIdentity()
	if socket == "" {
		socket = idSock
	}
	if socket == "" && s != nil {
		socket = s.herdrSocks.get(sess.ID)
	}
	if idDir != "" {
		return socket + "\x00" + idDir
	}
	return socket
}

// sameHerdrLocateScope reports whether terminal sessions a and b are attached
// to the exact same remote host config, SSH account, and herdr server instance.
func (s *Server) sameHerdrLocateScope(a, b *term.Session) bool {
	if s == nil || a == nil || b == nil {
		return false
	}
	if a.ID == b.ID {
		return true
	}
	if a.OwnerID != b.OwnerID || a.HostID != b.HostID {
		return false
	}
	if peerHostConfig(a) != peerHostConfig(b) {
		return false
	}
	sockA := s.herdrSocks.get(a.ID)
	sockB := s.herdrSocks.get(b.ID)
	if sockA == "" || sockA != sockB {
		return false
	}
	_, dirA := a.CurrentHerdrIdentity()
	_, dirB := b.CurrentHerdrIdentity()
	if (dirA != "" || dirB != "") && dirA != dirB {
		return false
	}
	srvA := s.herdrSocks.rawServerKeyOf(a.ID)
	srvB := s.herdrSocks.rawServerKeyOf(b.ID)
	if srvA != "" && srvB != "" && srvA != srvB {
		return false
	}
	acctA := s.herdrSocks.accountOf(a.ID)
	acctB := s.herdrSocks.accountOf(b.ID)
	if (acctA.fingerprint != "" || acctB.fingerprint != "") && acctA != acctB {
		return false
	}
	bootA := s.herdrSocks.bootIDOf(a.ID)
	bootB := s.herdrSocks.bootIDOf(b.ID)
	if bootA != "" && bootB != "" && bootA != bootB {
		return false
	}
	return true
}

func (s *Server) siblingHerdrSessions(sess *term.Session) []*term.Session {
	if s == nil || sess == nil {
		return nil
	}
	out := []*term.Session{sess}
	if s.terms == nil || s.herdrSocks.get(sess.ID) == "" {
		return out
	}
	for _, o := range s.terms.Running(sess.OwnerID, sess.HostID) {
		if o.ID != sess.ID && s.sameHerdrLocateScope(sess, o) {
			out = append(out, o)
		}
	}
	return out
}

// locatedProcAcross returns the newest located record for pane across sessionID
// and any sibling running terminal sessions watching the exact same herdr
// server instance and host config.
func (s *Server) locatedProcAcross(sess *term.Session, sessionID, pane string) (locatedAt, bool) {
	if s == nil || pane == "" {
		return locatedAt{}, false
	}
	if sessionID == "" && sess != nil {
		sessionID = sess.ID
	}
	best, ok := s.herdrSocks.locatedProcOf(sessionID, pane)
	if sess == nil || s.terms == nil {
		return best, ok
	}
	if s.herdrSocks.get(sess.ID) == "" {
		return best, ok
	}
	var wantTerm string
	if hp, hasPane := s.herdrSocks.paneOf(sess.ID, pane); hasPane {
		wantTerm = sanitizeTermID(hp.TerminalID)
	}
	for _, o := range s.siblingHerdrSessions(sess) {
		if o.ID == sessionID {
			continue
		}
		cand, cok := s.herdrSocks.locatedProcOf(o.ID, pane)
		if !cok {
			continue
		}
		if wantTerm != "" && cand.termID != "" && cand.termID != wantTerm {
			continue
		}
		if !ok || cand.at.After(best.at) || (cand.at.Equal(best.at) && best.pid == 0 && cand.pid > 0) {
			best, ok = cand, true
		}
	}
	return best, ok
}

// paneClaudeSession resolves the unified session identity ({Current, Aliases})
// for pane on sess. Current prefers the /proc-located session ID (matched by
// procStart) over herdr's agent_session; Aliases contains every session ID
// observed for that same (pid, start) process plus its verified background
// task directory ID, and herdr's reported ID only when it belongs to the same
// process (or when no located session exists).
func (s *Server) paneClaudeSession(sess *term.Session, pane herdr.Pane) claudeSessionInfo {
	sessID := ""
	if sess != nil {
		sessID = sess.ID
	}
	return s.paneTrackedSession(sess, sessID, pane)
}

func (s *Server) paneClaudeSessionByID(sessionID string, pane herdr.Pane) claudeSessionInfo {
	var sess *term.Session
	if s != nil && s.terms != nil && sessionID != "" {
		sess, _ = s.terms.GetAny(sessionID)
	}
	return s.paneTrackedSession(sess, sessionID, pane)
}

func (s *Server) paneTrackedSession(sess *term.Session, sessionID string, pane herdr.Pane) claudeSessionInfo {
	herdrSID := normalizeSessionID(agentSession(pane))
	if pane.Agent != "" && !isTrackedProcAgent(pane.Agent) {
		if herdrSID == "" {
			return claudeSessionInfo{}
		}
		return claudeSessionInfo{Current: herdrSID, Aliases: []string{herdrSID}}
	}
	paneAgent := canonicalAgentKind(pane.Agent)
	if s != nil && pane.ID != "" && (sessionID != "" || sess != nil) {
		if loc, ok := s.locatedProcAcross(sess, sessionID, pane.ID); ok && isValidLocatedSID(loc.sid) {
			// If the pane switched agent kinds (e.g. agy -> claude), never reuse
			// the previous agent's located SID, log path, or alias history.
			if paneAgent != "" && loc.agent != "" && paneAgent != loc.agent {
				if herdrSID == "" {
					return claudeSessionInfo{}
				}
				return claudeSessionInfo{Current: herdrSID, Aliases: []string{herdrSID}}
			}
			paneTerm := sanitizeTermID(pane.TerminalID)
			if paneTerm != "" && loc.termID != "" && paneTerm != loc.termID {
				// Terminal occupant changed since last locate: never reuse the
				// old terminal's located SID or alias history.
				info := claudeSessionInfo{TermMismatch: true}
				if herdrSID != "" {
					info.Current = herdrSID
					info.Aliases = []string{herdrSID}
				}
				return info
			}
			info := claudeSessionInfo{
				Current:    loc.sid,
				Log:        loc.log,
				Agent:      loc.agent,
				PID:        loc.pid,
				Start:      loc.start,
				TermID:     loc.termID,
				BootID:     loc.bootID,
				HasLocated: true,
			}
			var aliases []string
			aliases = appendBoundedSID(aliases, loc.sid, 0)
			for _, h := range loc.history {
				aliases = appendBoundedSID(aliases, h, 0)
			}
			if loc.taskSID != "" {
				aliases = appendBoundedSID(aliases, loc.taskSID, 0)
			}
			// Include herdr's SID only when it is already known to belong to
			// this process (present in history/taskSID/current).
			if herdrSID != "" && slices.ContainsFunc(aliases, func(a string) bool { return strings.EqualFold(a, herdrSID) }) {
				aliases = appendBoundedSID(aliases, herdrSID, 0)
			}
			info.Aliases = aliases
			return info
		}
	}
	if herdrSID == "" {
		return claudeSessionInfo{}
	}
	return claudeSessionInfo{Current: herdrSID, Aliases: []string{herdrSID}}
}

// paneSameClaudeProcess reports whether sidA and sidB belong to the same live
// agent process in paneID. Returns true for equal SIDs or when both SIDs appear
// in the located process's (pid + start) alias set. When the process changed
// (clearing its alias history), returns false.
func (s *Server) paneSameClaudeProcess(sess *term.Session, paneID, sidA, sidB string) bool {
	sidA = normalizeSessionID(sidA)
	sidB = normalizeSessionID(sidB)
	if sidA == "" || sidB == "" {
		return sidA == sidB
	}
	if strings.EqualFold(sidA, sidB) {
		return true
	}
	if s == nil || paneID == "" {
		return false
	}
	var hp herdr.Pane
	if sess != nil {
		if p, ok := s.herdrSocks.paneOf(sess.ID, paneID); ok {
			hp = p
		}
	}
	if hp.ID == "" {
		hp.ID = paneID
	}
	info := s.paneClaudeSession(sess, hp)
	return info.HasLocated && info.PID > 0 && info.Start > 0 && info.has(sidA) && info.has(sidB)
}

// herdrWantSID returns the preferred session ID hint for pickConvoProc: the
// /proc-located current session when known and consistent with the pane's
// current agent/terminal, else herdr's reported agent_session.
func (s *Server) herdrWantSID(sess *term.Session, paneID string) string {
	if s == nil || sess == nil || paneID == "" {
		return ""
	}
	hp, hasHP := s.herdrSocks.paneOf(sess.ID, paneID)
	if loc, ok := s.locatedProcAcross(sess, sess.ID, paneID); ok && isValidLocatedSID(loc.sid) {
		agentOK := !hasHP || hp.Agent == "" || loc.agent == "" || canonicalAgentKind(hp.Agent) == loc.agent
		termOK := !hasHP || hp.TerminalID == "" || loc.termID == "" || sanitizeTermID(hp.TerminalID) == loc.termID
		if agentOK && termOK {
			return loc.sid
		}
	}
	return normalizeSessionID(s.herdrSocks.sid(sess.ID, paneID))
}

func (s *Server) persistClaudeProcSession(ctx context.Context, sess *term.Session, socket, bootID, termID string, pid, start int64, sid string, at time.Time) {
	if s == nil || s.store == nil || sess == nil || pid <= 0 || start <= 0 || !isValidLocatedSID(sid) {
		return
	}
	bootID = strings.ToLower(strings.TrimSpace(bootID))
	if !convoUUID.MatchString(bootID) {
		bootID = s.herdrSocks.bootIDOf(sess.ID)
	}
	termID = sanitizeTermID(termID)
	hc := peerHostConfig(sess)
	inst := s.herdrLocateInstanceKey(sess, socket)
	if bootID == "" || termID == "" || hc == "" || inst == "" || sess.OwnerID <= 0 || sess.HostID <= 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	obsMs := at.UnixMilli()
	if obsMs <= 0 {
		obsMs = time.Now().UnixMilli()
	}
	_ = s.store.RecordClaudeProcSession(dctx, store.ClaudeProcSession{
		OwnerID:       sess.OwnerID,
		HostID:        sess.HostID,
		HostConfig:    hc,
		BootID:        bootID,
		HerdrInstance: inst,
		TerminalID:    termID,
		PID:           pid,
		ProcStart:     start,
		SessionID:     normalizeSessionID(sid),
		ObservedAt:    obsMs,
	})
}

func (s *Server) hasPersistedClaudeProcSession(ctx context.Context, sess *term.Session, socket, bootID, termID string, pid, start int64, sid string) bool {
	if s == nil || s.store == nil || sess == nil || pid <= 0 || start <= 0 || !isValidLocatedSID(sid) {
		return false
	}
	bootID = strings.ToLower(strings.TrimSpace(bootID))
	if !convoUUID.MatchString(bootID) {
		bootID = s.herdrSocks.bootIDOf(sess.ID)
	}
	termID = sanitizeTermID(termID)
	hc := peerHostConfig(sess)
	inst := s.herdrLocateInstanceKey(sess, socket)
	if bootID == "" || termID == "" || hc == "" || inst == "" || sess.OwnerID <= 0 || sess.HostID <= 0 {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ok, err := s.store.HasClaudeProcSession(dctx, store.ClaudeProcSession{
		OwnerID:       sess.OwnerID,
		HostID:        sess.HostID,
		HostConfig:    hc,
		BootID:        bootID,
		HerdrInstance: inst,
		TerminalID:    termID,
		PID:           pid,
		ProcStart:     start,
		SessionID:     normalizeSessionID(sid),
	})
	return err == nil && ok
}

// locatedProcEverywhere records a located process for pane across sess and all
// sibling terminal sessions watching the exact same herdr server instance and
// host config, and refreshes any active cmdProber.
func (s *Server) locatedProcEverywhere(sess *term.Session, pane string, pid, start int64, agent, sid, log, termID string, at time.Time) {
	s.locatedProcEverywhereWithBoot(sess, pane, pid, start, agent, sid, log, termID, "", at)
}

func (s *Server) locatedProcEverywhereWithBoot(sess *term.Session, pane string, pid, start int64, agent, sid, log, termID, bootID string, at time.Time) {
	if s == nil || sess == nil || pane == "" {
		return
	}
	if isZeroSessionUUID(sid) {
		return
	}
	socket := s.herdrSocks.get(sess.ID)
	if bootID != "" {
		s.herdrSocks.setBootID(sess.ID, bootID)
	} else {
		bootID = s.herdrSocks.bootIDOf(sess.ID)
	}
	hc := peerHostConfig(sess)
	inst := s.herdrLocateInstanceKey(sess, socket)
	wantTerm := sanitizeTermID(termID)
	var persistedTerm string

	note := func(target *term.Session) {
		pTerm := wantTerm
		p, hasPane := s.herdrSocks.paneOf(target.ID, pane)
		if hasPane && p.TerminalID != "" {
			if pTerm != "" && sanitizeTermID(p.TerminalID) != pTerm {
				// Never overwrite a sibling connection whose live terminal_id disagrees.
				return
			}
			if pTerm == "" {
				pTerm = sanitizeTermID(p.TerminalID)
			}
		}
		if bootID != "" {
			s.herdrSocks.setBootID(target.ID, bootID)
		}
		if ag := canonicalAgentKind(agent); ag != "" && ag != "agy" {
			s.noteAgyPane(target.ID, pane, false)
		}
		s.herdrSocks.setLocatedProcBound(target.ID, pane, pid, start, agent, sid, log, pTerm, hc, inst, bootID, at)
		if pTerm != "" && persistedTerm == "" {
			persistedTerm = pTerm
		}
		if normalizeSessionID(sid) == "" {
			return
		}
		if cmds := s.herdrSocks.cmdsOf(target.ID); cmds != nil && hasPane {
			info := s.paneTrackedSession(target, target.ID, p)
			cur := info.Current
			if cur == "" {
				cur = normalizeSessionID(sid)
			}
			cmds.considerProc(pane, p.Agent, p.AgentStatus, cur, info.all(), info.PID, info.Start)
		}
	}
	for _, target := range s.siblingHerdrSessions(sess) {
		note(target)
	}
	if canonicalAgentKind(agent) == "claude" && pid > 0 && start > 0 && isValidLocatedSID(sid) && persistedTerm != "" {
		s.persistClaudeProcSession(context.Background(), sess, socket, bootID, persistedTerm, pid, start, sid, at)
	}
}

// clearLocatedProcEverywhere clears any stale located record for pane across
// sess and same-scope sibling sessions when a scan finds no foreground tracked
// agent in that pane.
func (s *Server) clearLocatedProcEverywhere(sess *term.Session, pane string, at time.Time) {
	if s == nil || sess == nil || pane == "" {
		return
	}
	for _, target := range s.siblingHerdrSessions(sess) {
		s.herdrSocks.setLocatedProc(target.ID, pane, 0, 0, "", "", "", "", at)
	}
}

// noteProvenAliasEverywhere records a proven same-process session alias across
// sess and all same-scope sibling sessions, refreshes active cmdProbers, and
// persists the proven observation to SQLite when bound metadata is available.
func (s *Server) noteProvenAliasEverywhere(sess *term.Session, pane string, pid, start int64, aliasSID, termID, bootID string, at time.Time) {
	if s == nil || sess == nil || pid <= 0 || start <= 0 || !isValidLocatedSID(aliasSID) {
		return
	}
	socket := s.herdrSocks.get(sess.ID)
	for _, target := range s.siblingHerdrSessions(sess) {
		if s.herdrSocks.noteProvenAliasByProc(target.ID, pid, start, aliasSID) {
			if cmds := s.herdrSocks.cmdsOf(target.ID); cmds != nil && pane != "" {
				if p, ok := s.herdrSocks.paneOf(target.ID, pane); ok {
					info := s.paneTrackedSession(target, target.ID, p)
					cur := info.Current
					if cur == "" {
						cur = normalizeSessionID(agentSession(p))
					}
					cmds.considerProc(pane, p.Agent, p.AgentStatus, cur, info.all(), info.PID, info.Start)
				}
			}
		}
	}
	if termID != "" {
		s.persistClaudeProcSession(context.Background(), sess, socket, bootID, termID, pid, start, aliasSID, at)
	}
}

// noteCmdScanAliases feeds process-owned background task directory session IDs
// discovered by cmdScanCommand back into herdrSockets' per-process taskSID
// cache for sess and its same-scope siblings (zero extra remote calls).
// Monitor environment SIDs (quiet / synthetic tasks) are NOT added to aliases.
func (s *Server) noteCmdScanAliases(sess *term.Session, found map[string][]bgCmd) {
	if s == nil || sess == nil || len(found) == 0 {
		return
	}
	targets := s.siblingHerdrSessions(sess)
	for sessKey, list := range found {
		if !isValidLocatedSID(sessKey) {
			continue
		}
		for _, c := range list {
			if c.ownerPID <= 0 || c.ownerStart <= 0 {
				continue
			}
			// Only verified background task output directories enter taskSID.
			// Monitor CLAUDE_CODE_SESSION_ID is used solely for pane attribution
			// via (ownerPID, ownerStart), never as an approval alias.
			isTaskDir := !c.quiet && !isSyntheticBgTask(c.Task)
			if !isTaskDir {
				continue
			}
			for _, target := range targets {
				if s.herdrSocks.noteProcAliasByProc(target.ID, c.ownerPID, c.ownerStart, sessKey, true) {
					if cmds := s.herdrSocks.cmdsOf(target.ID); cmds != nil {
						for _, pane := range s.herdrSocks.locatedPanesOf(target.ID) {
							loc, ok := s.herdrSocks.locatedProcOf(target.ID, pane)
							if !ok || loc.pid != c.ownerPID || loc.start != c.ownerStart {
								continue
							}
							if p, hasPane := s.herdrSocks.paneOf(target.ID, pane); hasPane {
								info := s.paneTrackedSession(target, target.ID, p)
								cur := info.Current
								if cur == "" {
									cur = loc.sid
								}
								cmds.considerProc(pane, p.Agent, p.AgentStatus, cur, info.all(), info.PID, info.Start)
							}
						}
					}
				}
			}
		}
	}
}

// resolveClaudeLogForPane resolves the current Claude Code JSONL log path for
// pane, prioritizing the /proc-located session over herdr's agent_session.
//
// Returns (logPath, conflict):
//   - conflict == "" and logPath != "": reconciled current log path to verify.
//   - conflict != "": irreconcilable process/session mismatch; callers MUST
//     fail closed and refuse approval rather than skipping verification.
//   - conflict == "" and logPath == "": no located/cached Claude log is known
//     yet (e.g. an unbound herdr pane before any locate or conversation open).
func (s *Server) resolveClaudeLogForPane(sess *term.Session, sessionID string, pane herdr.Pane) (logPath string, conflict string) {
	if s == nil || pane.ID == "" {
		return "", ""
	}
	if sessionID == "" && sess != nil {
		sessionID = sess.ID
	}
	info := s.paneTrackedSession(sess, sessionID, pane)
	if info.TermMismatch {
		return "", "process_changed"
	}
	if info.HasLocated && info.Agent != "" && info.Agent != "claude" {
		return "", "process_changed"
	}

	paneTerm := sanitizeTermID(pane.TerminalID)
	herdrSID := normalizeSessionID(agentSession(pane))

	var stLog, stSID string
	var stBind *convoBind
	stValid := false
	if st := s.convos.peek(sessionID + "\x00" + pane.ID); st != nil {
		st.mu.Lock()
		if !st.sub && st.reason == "" && (st.agent == "" || canonicalAgentKind(st.agent) == "claude") {
			stLog = strings.TrimSpace(st.log)
			stSID = normalizeSessionID(st.sid)
			if st.bind != nil {
				cp := *st.bind
				stBind = &cp
			}
			stValid = stLog != "" || stSID != "" || stBind != nil
		}
		st.mu.Unlock()
	}

	if stValid && stBind != nil && paneTerm != "" && stBind.TerminalID != "" && paneTerm != sanitizeTermID(stBind.TerminalID) {
		return "", "process_changed"
	}

	var ltLog, ltSID string
	if lt := s.herdrSocks.lineageOf(sessionID); lt != nil {
		if agent, id, l, ok := lt.paneLogOf(pane.ID); ok && canonicalAgentKind(agent) == "claude" {
			ltSID = normalizeSessionID(id)
			ltLog = strings.TrimSpace(l)
		}
	}

	if info.HasLocated {
		// If the conversation view is still bound to a DIFFERENT OS process,
		// the process in this pane genuinely changed: fail closed.
		if stValid && stBind != nil && info.PID > 0 && info.Start > 0 && stBind.PID > 0 && stBind.Start > 0 &&
			(stBind.PID != info.PID || stBind.Start != info.Start) {
			return "", "process_changed"
		}
		// If herdr reports a session ID that is NOT a known alias of the
		// located process, try persisted DB observation proof (8b) before
		// failing closed.
		if herdrSID != "" && !info.has(herdrSID) {
			if sess != nil && info.PID > 0 && info.Start > 0 && paneTerm != "" &&
				s.hasPersistedClaudeProcSession(context.Background(), sess, s.herdrSocks.get(sess.ID), info.BootID, paneTerm, info.PID, info.Start, herdrSID) {
				s.noteProvenAliasEverywhere(sess, pane.ID, info.PID, info.Start, herdrSID, paneTerm, info.BootID, time.Now())
			} else {
				return "", "session_conflict"
			}
		}
		if info.Log != "" && convoLogOf("claude", info.Log, info.Current) {
			return info.Log, ""
		}
		if stValid && stLog != "" && (stSID == "" || strings.EqualFold(stSID, info.Current)) {
			return stLog, ""
		}
		if ltLog != "" && (ltSID == "" || strings.EqualFold(ltSID, info.Current)) {
			return ltLog, ""
		}
		// Located knows the current SID, but the only log we have belongs to a
		// different SID: refuse rather than reading a stale log or skipping.
		if stValid && stLog != "" && stSID != "" && !strings.EqualFold(stSID, info.Current) {
			return "", "session_conflict"
		}
		return "", ""
	}

	// No located process info yet: use convoState or lineage log ONLY when it
	// agrees with herdr; if herdr disagrees without a located process proof,
	// fail closed rather than silently skipping verification.
	if stValid && stLog != "" {
		if herdrSID != "" && stSID != "" && !strings.EqualFold(herdrSID, stSID) && !strings.Contains(strings.ToLower(herdrSID), strings.ToLower(stSID)) {
			return "", "session_conflict"
		}
		return stLog, ""
	}
	if ltLog != "" {
		if herdrSID != "" && ltSID != "" && !strings.EqualFold(herdrSID, ltSID) {
			return "", "session_conflict"
		}
		return ltLog, ""
	}
	return "", ""
}
