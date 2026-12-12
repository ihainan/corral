package web

import (
	"slices"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
)

// maxPaneSIDHistory bounds the number of historical session IDs remembered per
// live agent process (pid + start ticks) so repeated /branch and /clear actions
// within one process never grow memory unboundedly.
const maxPaneSIDHistory = 16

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
	// process's background task directory SID, and herdr's reported SID when
	// it belongs to the same process).
	Aliases []string
	// Log is the located log path for Current, when known.
	Log string
	// PID and Start identify the located OS process (0 when unknown).
	PID   int64
	Start int64
	// TermID is the herdr terminal_id observed with the located process.
	TermID string
	// HasLocated is true when Current came from a valid process locate.
	HasLocated bool
	// TermMismatch is true when a cached locate entry exists for this pane but
	// its TerminalID disagrees with the live herdr pane's TerminalID.
	TermMismatch bool
}

func normalizeSessionID(sid string) string {
	sid = strings.TrimSpace(sid)
	if convoUUID.MatchString(sid) {
		return strings.ToLower(sid)
	}
	return sid
}

func appendBoundedSID(list []string, sid string, limit int) []string {
	sid = normalizeSessionID(sid)
	if sid == "" {
		return list
	}
	if slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, sid) }) {
		return list
	}
	out := append(append([]string(nil), list...), sid)
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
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

// setLocatedProc records what a pane was located to run by a scan begun at at,
// tracking per-(pid, start) session history across /branch and /clear and
// clearing that history whenever the underlying OS process or terminal changes.
func (h *herdrSockets) setLocatedProc(id, pane string, pid, start int64, agent, sid, log, termID string, at time.Time) {
	if h == nil || id == "" || pane == "" {
		return
	}
	sid = normalizeSessionID(sid)
	log = strings.TrimSpace(log)
	termID = sanitizeTermID(termID)
	agent = canonicalAgentKind(agent)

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
	if had && at.Before(was.at) {
		return
	}
	if !had && len(m) >= 256 {
		return
	}
	if sid == "" {
		m[pane] = locatedAt{at: at}
		return
	}

	next := locatedAt{
		sid:    sid,
		at:     at,
		pid:    pid,
		start:  start,
		agent:  agent,
		log:    log,
		termID: termID,
	}

	sameProc := had &&
		pid > 0 && start > 0 && was.pid == pid && was.start == start &&
		(termID == "" || was.termID == "" || termID == was.termID) &&
		(agent == "" || was.agent == "" || agent == was.agent)

	switch {
	case sameProc:
		if next.termID == "" {
			next.termID = was.termID
		}
		if next.agent == "" {
			next.agent = was.agent
		}
		if next.log == "" && strings.EqualFold(was.sid, sid) {
			next.log = was.log
		}
		next.taskSID = was.taskSID
		next.history = appendBoundedSID(was.history, sid, maxPaneSIDHistory)
	case had && was.pid == 0 && pid > 0 && start > 0 && strings.EqualFold(was.sid, sid) &&
		(termID == "" || was.termID == "" || termID == was.termID):
		// Upgrading an earlier pid-less locate of the exact same session ID.
		next.history = appendBoundedSID(was.history, sid, maxPaneSIDHistory)
		next.taskSID = was.taskSID
	default:
		// Process changed (pid/start/terminal/agent changed) or pid-less update:
		// clear prior process history so a new occupant never inherits old aliases.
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

// noteProcAliasByProc attaches an observed alias (e.g. startup background task
// directory SID or Monitor CLAUDE_CODE_SESSION_ID) to any pane whose located
// process matches (pid, start).
func (h *herdrSockets) noteProcAliasByProc(id string, pid, start int64, aliasSID string, isTaskDir bool) bool {
	if h == nil || id == "" || pid <= 0 || start <= 0 {
		return false
	}
	aliasSID = normalizeSessionID(aliasSID)
	if !convoUUID.MatchString(aliasSID) {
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
		if isTaskDir && !strings.EqualFold(loc.taskSID, aliasSID) {
			loc.taskSID = aliasSID
			changed = true
		}
		if !slices.ContainsFunc(loc.history, func(s string) bool { return strings.EqualFold(s, aliasSID) }) {
			loc.history = appendBoundedSID(loc.history, aliasSID, maxPaneSIDHistory)
			changed = true
		}
		m[pane] = loc
	}
	return changed
}

// locatedProcAcross returns the newest located record for pane across sessionID
// and any sibling running terminal sessions watching the same herdr socket.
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
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" {
		return best, ok
	}
	for _, o := range s.terms.Running(sess.OwnerID, sess.HostID) {
		if o.ID == sess.ID || s.herdrSocks.get(o.ID) != socket {
			continue
		}
		cand, cok := s.herdrSocks.locatedProcOf(o.ID, pane)
		if !cok {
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
// observed for that same (pid, start) process plus its background task
// directory ID, and herdr's reported ID only when it belongs to the same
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
	if s != nil && pane.ID != "" && (sessionID != "" || sess != nil) {
		if loc, ok := s.locatedProcAcross(sess, sessionID, pane.ID); ok && loc.sid != "" {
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
				PID:        loc.pid,
				Start:      loc.start,
				TermID:     loc.termID,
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
// /proc-located current session when known, else herdr's reported agent_session.
func (s *Server) herdrWantSID(sess *term.Session, paneID string) string {
	if s == nil || sess == nil || paneID == "" {
		return ""
	}
	if loc, ok := s.locatedProcAcross(sess, sess.ID, paneID); ok && loc.sid != "" {
		return loc.sid
	}
	return s.herdrSocks.sid(sess.ID, paneID)
}

// locatedProcEverywhere records a located process for pane across sess and all
// sibling terminal sessions watching the same herdr socket, and refreshes any
// active cmdProber with the pane's current session, aliases, and (pid, start).
func (s *Server) locatedProcEverywhere(sess *term.Session, pane string, pid, start int64, agent, sid, log, termID string, at time.Time) {
	if s == nil || sess == nil || pane == "" {
		return
	}
	note := func(id string) {
		pTerm := termID
		p, hasPane := s.herdrSocks.paneOf(id, pane)
		if pTerm == "" && hasPane {
			pTerm = p.TerminalID
		}
		s.herdrSocks.setLocatedProc(id, pane, pid, start, agent, sid, log, pTerm, at)
		if sid == "" {
			return
		}
		if cmds := s.herdrSocks.cmdsOf(id); cmds != nil && hasPane {
			info := s.paneTrackedSession(sess, id, p)
			cur := info.Current
			if cur == "" {
				cur = normalizeSessionID(sid)
			}
			cmds.considerProc(pane, p.Agent, p.AgentStatus, cur, info.all(), info.PID, info.Start)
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

// noteCmdScanAliases feeds process-owned task directory and Monitor session IDs
// discovered by cmdScanCommand back into herdrSockets' per-process alias cache
// (zero extra remote calls).
func (s *Server) noteCmdScanAliases(sess *term.Session, found map[string][]bgCmd) {
	if s == nil || sess == nil || len(found) == 0 {
		return
	}
	ids := []string{sess.ID}
	socket := s.herdrSocks.get(sess.ID)
	if socket != "" && s.terms != nil {
		for _, o := range s.terms.Running(sess.OwnerID, sess.HostID) {
			if o.ID != sess.ID && s.herdrSocks.get(o.ID) == socket {
				ids = append(ids, o.ID)
			}
		}
	}
	for sessKey, list := range found {
		if !convoUUID.MatchString(sessKey) {
			continue
		}
		for _, c := range list {
			if c.ownerPID <= 0 || c.ownerStart <= 0 {
				continue
			}
			isTaskDir := !c.quiet && !isSyntheticBgTask(c.Task)
			for _, id := range ids {
				s.herdrSocks.noteProcAliasByProc(id, c.ownerPID, c.ownerStart, sessKey, isTaskDir)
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
		// located process, check whether we can prove same process:
		// - When located has (pid, start) and herdrSID is NOT in info.Aliases,
		//   they cannot be reconciled (e.g. process restarted while herdr lagged
		//   on the old process's SID, or new process started and herdr updated
		//   ahead of locate): fail closed.
		if herdrSID != "" && !info.has(herdrSID) {
			return "", "session_conflict"
		}
		if info.Log != "" {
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
