package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	inboxMaxSnoozeDurationMs = 24 * 60 * 60 * 1000 // 24h upper bound
	inboxDefaultSnoozeMs     = 2 * 60 * 60 * 1000  // 2h default
	inboxMaxBatchReadItems   = 256
)

type inboxSnoozeBody struct {
	HostID     int64  `json:"host_id"`
	Server     string `json:"server"`
	Pane       string `json:"pane"`
	Session    string `json:"session"`
	DurationMs *int64 `json:"duration_ms"`
	Version    int64  `json:"version"`
}

type inboxOutcomeReadReqItem struct {
	HostID     int64  `json:"host_id"`
	Server     string `json:"server"`
	Pane       string `json:"pane"`
	Session    string `json:"session"`
	SessionID  string `json:"session_id"`
	Round      int64  `json:"round"`
	Mark       string `json:"mark"`
	ReadCursor string `json:"read_cursor"`
	Version    int64  `json:"version"`
}

type inboxMarkOutcomesReadBody struct {
	Items []inboxOutcomeReadReqItem `json:"items"`
}

// isInboxHardAskAgent reports whether an observed/live agent pane is currently
// in a hard-ask state (waiting for approval/question, blocked, or abnormal
// error/exit) that MUST NOT be snoozed or cleared by batch outcome read.
func isInboxHardAskAgent(ag herdrAgent) bool {
	if ag.Status == herdr.StatusBlocked || ag.Status == "waiting" {
		return true
	}
	if ag.ExitAbnormal || strings.TrimSpace(ag.Failed) != "" {
		return true
	}
	return false
}

type inboxMetaEnvelope struct {
	T          string           `json:"t"`
	Session    string           `json:"session"`
	SessionID  string           `json:"session_id"`
	ServerPID  string           `json:"server_pid"`
	SocketPath string           `json:"socket_path"`
	Lost       bool             `json:"lost"`
	Workspaces []herdrWorkspace `json:"workspaces"`
}

func isCanonicalOrSocketInboxServerKey(want string) bool {
	if strings.HasPrefix(want, "/") {
		return true
	}
	if strings.HasPrefix(want, "herdr:/") {
		return true
	}
	if rest, ok := strings.CutPrefix(want, "tmux:"); ok && strings.Contains(rest, ":") {
		return true
	}
	if strings.HasPrefix(want, "acp:") {
		return true
	}
	return false
}

func canonicalInboxServerForInfo(info term.Info, env inboxMetaEnvelope) string {
	if info.InboxServerKey != "" {
		return info.InboxServerKey
	}
	var tmuxSock string
	if info.TmuxSocket != nil {
		tmuxSock = *info.TmuxSocket
	}
	sock := env.SocketPath
	if sock == "" && info.IdentityTuple != nil {
		sock = info.IdentityTuple.SocketPath
	}
	sid := env.SessionID
	if sid == "" {
		sid = info.TmuxSessionID
	}
	if sid == "" && info.IdentityTuple != nil {
		sid = info.IdentityTuple.SessionID
	}
	muxSess := info.MuxSession
	if muxSess == "" {
		muxSess = env.Session
	}
	pers := info.Persistence
	if pers == "" {
		pers = env.T
	}
	return term.CanonicalMuxServerKey(pers, sock, muxSess, sid, tmuxSock)
}

func sessionMatchesInboxServer(info term.Info, env inboxMetaEnvelope, wantServer string, unambiguousSingle bool) bool {
	want := strings.TrimSpace(wantServer)
	if want == "" {
		// Never wildcard-match across multiple multiplexer instances on a host.
		return unambiguousSingle
	}
	if info.ID == want {
		return true
	}
	if canon := canonicalInboxServerForInfo(info, env); canon != "" && canon == want {
		return true
	}
	if metaCanon := term.CanonicalMuxServerKey(env.T, env.SocketPath, env.Session, env.SessionID, ""); metaCanon != "" && metaCanon == want {
		return true
	}
	// If the caller supplied a canonical key or explicit socket path, NEVER
	// fall back to ambiguous session-name/source_label aliases or match across
	// a different socket path.
	if isCanonicalOrSocketInboxServerKey(want) {
		if strings.HasPrefix(want, "/") {
			if env.SocketPath != "" && env.SocketPath == want && unambiguousSingle {
				return true
			}
			if info.IdentityTuple != nil && info.IdentityTuple.SocketPath == want && unambiguousSingle {
				return true
			}
		}
		return false
	}
	// Legacy non-canonical aliases (e.g. "herdr:default", "tmux:main") are
	// accepted ONLY when the host has a single unambiguous mux instance.
	if !unambiguousSingle {
		return false
	}
	if info.SourceLabel == want || info.MuxSession == want {
		return true
	}
	if env.Session != "" && (env.Session == want || info.Persistence+":"+env.Session == want) {
		return true
	}
	if info.IdentityTuple != nil {
		id := info.IdentityTuple
		if id.ServerID == want || id.SessionID == want || id.SessionName == want {
			return true
		}
	}
	return false
}

type hostMuxMetaEntry struct {
	info term.Info
	env  inboxMetaEnvelope
}

func (s *Server) liveHostMuxEntries(ownerID, hostID int64) []hostMuxMetaEntry {
	if s == nil || ownerID <= 0 || hostID <= 0 {
		return nil
	}
	all := s.listMergedSessions(ownerID)
	out := make([]hostMuxMetaEntry, 0, len(all))
	for _, info := range all {
		if info.HostID != hostID || len(info.Meta) == 0 {
			continue
		}
		var env inboxMetaEnvelope
		if err := json.Unmarshal(info.Meta, &env); err != nil {
			continue
		}
		if env.Lost || (env.T != "herdr" && env.T != "tmux") {
			continue
		}
		out = append(out, hostMuxMetaEntry{info: info, env: env})
	}
	return out
}

func (s *Server) countHostMuxSessions(ownerID, hostID int64) int {
	if s == nil || ownerID <= 0 || hostID <= 0 {
		return 0
	}
	count := 0
	for _, info := range s.listMergedSessions(ownerID) {
		if info.HostID != hostID || info.Ephemeral {
			continue
		}
		if info.Persistence == store.PersistHerdr || info.Persistence == store.PersistTmux || info.Persistence == persistACP {
			count++
		}
	}
	return count
}

type liveAgentInboxInfo struct {
	foundTarget      bool
	isHardAsk        bool
	blockedByChild   bool
	isChild          bool
	exited           bool
	liveRound        int64
	matchedSessionID string
	matchedStatus    string
}

// inspectLiveAgentInboxDetails checks both live attached sessions and
// HostObserver sessions owned by ownerID to determine whether (hostID, server,
// pane) exists, its live status/round/parentage, and whether it OR any of its
// child Workers is currently in a hard-ask state.
func (s *Server) inspectLiveAgentInboxDetails(ownerID, hostID int64, server, pane string) liveAgentInboxInfo {
	var res liveAgentInboxInfo
	if s == nil || ownerID <= 0 || hostID <= 0 || pane == "" {
		return res
	}
	entries := s.liveHostMuxEntries(ownerID, hostID)
	unambiguousSingle := len(entries) == 1
	for _, entry := range entries {
		info, env := entry.info, entry.env
		if !sessionMatchesInboxServer(info, env, server, unambiguousSingle) {
			continue
		}

		// Collect all agents in this session to support parent-child walks.
		agentsByPane := make(map[string]herdrAgent)
		var allAgents []herdrAgent
		for _, ws := range env.Workspaces {
			for _, ag := range ws.Agents {
				if ag.PaneID == "" {
					continue
				}
				agentsByPane[ag.PaneID] = ag
				allAgents = append(allAgents, ag)
			}
		}

		target, ok := agentsByPane[pane]
		if ok {
			res.foundTarget = true
			res.matchedSessionID = info.ID
			res.matchedStatus = target.Status
			res.exited = target.Exited
			res.isChild = strings.TrimSpace(target.ParentPane) != "" || strings.TrimSpace(target.ParentSession) != ""
			res.liveRound = target.Round
			if res.liveRound <= 0 && info.Persistence == store.PersistHerdr {
				if rs := s.herdrSocks.roundsOf(info.ID); rs != nil {
					if cur, curOK := rs.current(pane); curOK && cur.n > 0 {
						res.liveRound = cur.n
					}
				}
			}
			if target.Exited {
				if isInboxHardAskAgent(target) {
					res.isHardAsk = true
					return res
				}
				res.matchedStatus = "exited"
			} else if isInboxHardAskAgent(target) {
				res.isHardAsk = true
				return res
			}
		}

		// Walk ancestor chain for every hard-ask child Worker in this session.
		for _, ag := range allAgents {
			if !isInboxHardAskAgent(ag) {
				continue
			}
			// Direct parent_session match if target was found with a session ID.
			if ok && target.Session != "" && ag.ParentSession != "" && ag.ParentSession == target.Session && ag.PaneID != pane {
				res.foundTarget = true
				res.isHardAsk = true
				res.blockedByChild = true
				res.matchedSessionID = info.ID
				res.matchedStatus = ag.Status
				return res
			}
			// Walk parent_pane chain (guard against cycles with depth cap).
			curParent := ag.ParentPane
			for depth := 0; depth < 8 && curParent != ""; depth++ {
				if curParent == pane {
					res.isHardAsk = true
					res.blockedByChild = true
					res.matchedSessionID = info.ID
					res.matchedStatus = ag.Status
					return res
				}
				parentAg, exists := agentsByPane[curParent]
				if !exists {
					break
				}
				curParent = parentAg.ParentPane
			}
		}
	}
	return res
}

// inspectLiveAgentInboxStatus checks both live attached sessions and
// HostObserver sessions owned by ownerID to determine whether (hostID, server,
// pane) exists, its live status, and whether it OR any of its child Workers is
// currently in a hard-ask state.
func (s *Server) inspectLiveAgentInboxStatus(ownerID, hostID int64, server, pane string) (foundTarget bool, isHardAsk bool, blockedByChild bool, matchedSessionID string, matchedStatus string) {
	info := s.inspectLiveAgentInboxDetails(ownerID, hostID, server, pane)
	return info.foundTarget, info.isHardAsk, info.blockedByChild, info.matchedSessionID, info.matchedStatus
}

// GET /api/inbox/state
func (s *Server) apiGetInboxState(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	nowMs := time.Now().UnixMilli()
	states, err := s.store.ListUserInboxSeenStates(r.Context(), u.ID, nowMs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load inbox state")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"states": states,
		"now":    nowMs,
	})
}

// POST /api/inbox/snooze
// Body: { host_id, server, pane, session, duration_ms, version }
// duration_ms == 0 unsnoozes; duration_ms > 0 snoozes a running parent agent
// ONLY when neither the parent nor any of its child Workers is currently in a
// hard-ask / blocked / waiting-approval state (409 cannot_snooze_blocked).
func (s *Server) apiInboxSnooze(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var b inboxSnoozeBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	b.Server = strings.TrimSpace(b.Server)
	b.Pane = strings.TrimSpace(b.Pane)
	b.Session = strings.TrimSpace(b.Session)
	if b.HostID <= 0 || b.Pane == "" || len(b.Pane) > 128 || len(b.Server) > 256 || len(b.Session) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "host_id and pane are required")
		return
	}
	if _, err := s.store.Host(r.Context(), u.ID, b.HostID); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such host")
		return
	}

	durationMs := int64(inboxDefaultSnoozeMs)
	if b.DurationMs != nil {
		durationMs = *b.DurationMs
	}
	if durationMs < 0 || durationMs > inboxMaxSnoozeDurationMs {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid duration_ms")
		return
	}

	if durationMs > 0 {
		info := s.inspectLiveAgentInboxDetails(u.ID, b.HostID, b.Server, b.Pane)
		if info.isHardAsk {
			msg := "cannot snooze an agent awaiting approval or input"
			if info.blockedByChild {
				msg = "cannot snooze a parent agent while a child worker is blocked or awaiting approval"
			}
			writeError(w, http.StatusConflict, "cannot_snooze_blocked", msg)
			return
		}
		if info.foundTarget && info.isChild {
			writeError(w, http.StatusConflict, "target_not_parent", "cannot snooze a child worker; snooze its parent agent instead")
			return
		}
		if !info.foundTarget || info.exited || info.matchedStatus != herdr.StatusWorking {
			writeError(w, http.StatusConflict, "target_not_running", "cannot snooze an agent that is not currently running")
			return
		}
	}

	now := time.Now()
	nowMs := now.UnixMilli()
	snoozedUntil := int64(0)
	if durationMs > 0 {
		snoozedUntil = nowMs + durationMs
	}
	ver := b.Version
	if ver <= 0 {
		ver = store.NextSeenVersion(0, now)
	}
	if err := s.store.SetAgentSnooze(r.Context(), u.ID, b.HostID, b.Server, b.Pane, b.Session, snoozedUntil, ver); err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to save snooze state")
		return
	}
	if s.events != nil {
		s.events.BroadcastInboxStateChanged(u.ID, "snooze", b.HostID, b.Pane)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"host_id":       b.HostID,
		"server":        b.Server,
		"pane":          b.Pane,
		"snoozed_until": snoozedUntil,
		"version":       ver,
		"now":           nowMs,
	})
}

// POST /api/inbox/mark-outcomes-read
// Body: { items: [{ host_id, server, pane, session, session_id, round, mark, read_cursor }] }
// Persists read_cursor & unread=0 ONLY for finished outcome items. Any item
// currently in a hard-ask/blocked state (or with a blocked child Worker) is
// skipped server-side so batch mark-read can never clear hard asks.
func (s *Server) apiInboxMarkOutcomesRead(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var b inboxMarkOutcomesReadBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if len(b.Items) > inboxMaxBatchReadItems {
		writeError(w, http.StatusBadRequest, "bad_request", "too many items")
		return
	}

	now := time.Now()
	nowMs := now.UnixMilli()
	ownedHosts := make(map[int64]bool)
	allowed := make([]store.OutcomeReadItem, 0, len(b.Items))
	allowedReq := make([]inboxOutcomeReadReqItem, 0, len(b.Items))
	skippedBlocked := make([]string, 0)
	skippedRunning := make([]string, 0)
	skippedStale := make([]string, 0)
	affectedHosts := make(map[int64]struct{})

	for i, it := range b.Items {
		it.Server = strings.TrimSpace(it.Server)
		it.Pane = strings.TrimSpace(it.Pane)
		it.Session = strings.TrimSpace(it.Session)
		it.SessionID = strings.TrimSpace(it.SessionID)
		it.Mark = strings.TrimSpace(it.Mark)
		it.ReadCursor = strings.TrimSpace(it.ReadCursor)
		if it.HostID <= 0 || it.Pane == "" || len(it.Pane) > 128 || len(it.Server) > 256 || len(it.ReadCursor) > 256 {
			continue
		}
		owned, checked := ownedHosts[it.HostID]
		if !checked {
			_, err := s.store.Host(r.Context(), u.ID, it.HostID)
			owned = err == nil
			ownedHosts[it.HostID] = owned
		}
		if !owned {
			continue
		}
		// Never allow batch outcome mark-read to clear a hard-ask pane, an
		// actively working turn, or a newer turn round (prevents delayed
		// mark-read for round N from marking round N+1 as read).
		info := s.inspectLiveAgentInboxDetails(u.ID, it.HostID, it.Server, it.Pane)
		if info.isHardAsk {
			skippedBlocked = append(skippedBlocked, it.Pane)
			continue
		}
		if info.foundTarget && info.matchedStatus == herdr.StatusWorking {
			skippedRunning = append(skippedRunning, it.Pane)
			continue
		}
		if info.foundTarget && it.Round > 0 && info.liveRound > 0 && it.Round != info.liveRound {
			skippedStale = append(skippedStale, it.Pane)
			continue
		}
		ver := it.Version
		if ver <= 0 {
			ver = store.NextSeenVersion(int64(i), now) + int64(i)
		}
		cursor := it.ReadCursor
		if cursor == "" {
			if it.Mark != "" {
				cursor = it.Session + ":" + it.Mark
			} else if it.Session != "" {
				cursor = it.Session
			} else {
				cursor = it.Pane
			}
		}
		allowed = append(allowed, store.OutcomeReadItem{
			HostID:     it.HostID,
			Server:     it.Server,
			Pane:       it.Pane,
			Session:    it.Session,
			Mark:       it.Mark,
			ReadCursor: cursor,
			At:         nowMs,
			Version:    ver,
		})
		allowedReq = append(allowedReq, it)
		affectedHosts[it.HostID] = struct{}{}
	}

	marked, err := s.store.BatchMarkOutcomesRead(r.Context(), u.ID, allowed)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to mark outcomes read")
		return
	}

	// Also mark matching live herdr/tmux sessions as seen in memory so unread
	// dots clear immediately across Focus Inbox, Project Tree, and tab headers.
	s.syncMarkedOutcomesToLiveWatchers(r.Context(), u.ID, allowedReq)

	if s.events != nil {
		for hid := range affectedHosts {
			s.events.NotifyAgentsChanged(u.ID, hid)
		}
		if marked > 0 {
			s.events.BroadcastInboxStateChanged(u.ID, "mark_outcomes_read", 0, "")
		}
	}
	states, _ := s.store.ListUserInboxSeenStates(r.Context(), u.ID, nowMs)
	writeJSON(w, http.StatusOK, map[string]any{
		"marked":          marked,
		"skipped_blocked": skippedBlocked,
		"skipped_running": skippedRunning,
		"skipped_stale":   skippedStale,
		"states":          states,
		"now":             nowMs,
	})
}

func (s *Server) syncMarkedOutcomesToLiveWatchers(ctx context.Context, ownerID int64, items []inboxOutcomeReadReqItem) {
	if s == nil || len(items) == 0 {
		return
	}
	liveSessions := s.terms.List(ownerID)
	for _, it := range items {
		var targetSess *term.Session
		if it.SessionID != "" {
			if sess, err := s.terms.Get(ownerID, it.SessionID); err == nil {
				targetSess = sess
			}
		}
		if targetSess == nil {
			unambiguousSingle := s.countHostMuxSessions(ownerID, it.HostID) <= 1
			for _, info := range liveSessions {
				if info.HostID != it.HostID {
					continue
				}
				var env inboxMetaEnvelope
				_ = json.Unmarshal(info.Meta, &env)
				if !sessionMatchesInboxServer(info, env, it.Server, unambiguousSingle) {
					continue
				}
				if sess, err := s.terms.Get(ownerID, info.ID); err == nil {
					targetSess = sess
					break
				}
			}
		}
		if targetSess == nil {
			continue
		}
		switch targetSess.CurrentPersistence() {
		case store.PersistHerdr:
			if rs := s.herdrSocks.roundsOf(targetSess.ID); rs != nil {
				cur, ok := rs.current(it.Pane)
				if ok && cur.status != herdr.StatusBlocked && cur.status != herdr.StatusWorking {
					round := it.Round
					if round <= 0 {
						round = cur.n
					}
					sessName := it.Session
					if sessName == "" {
						sessName = cur.session
					}
					if marked, _, _ := rs.markSeenWithSource(it.Pane, round, sessName); marked {
						s.onPaneMarkedSeen(targetSess, it.Pane)
					}
				}
			}
		case store.PersistTmux:
			if it.Round > 0 {
				if marked, _ := s.tmuxWatch.markSeenRound(ctx, targetSess, it.Pane, it.Round, it.Session); marked {
					s.onPaneMarkedSeen(targetSess, it.Pane)
				}
			} else {
				s.tmuxWatch.markSeen(targetSess, it.Pane)
				s.onPaneMarkedSeen(targetSess, it.Pane)
			}
		}
	}
}

// autoWakeSnoozedIfHardAsk clears any persisted snooze when an agent pane (or
// one of its child Workers) enters a hard-ask/blocked/abnormal-error state and
// broadcasts an inbox_state_changed event so all tabs wake it immediately.
func (s *Server) autoWakeSnoozedIfHardAsk(ownerID, hostID int64, server string, workspaces []herdrWorkspace) {
	if s == nil || s.store == nil || ownerID <= 0 || hostID <= 0 || len(workspaces) == 0 {
		return
	}
	agentsByPane := make(map[string]herdrAgent)
	var hardAsks []herdrAgent
	for _, ws := range workspaces {
		for _, ag := range ws.Agents {
			if ag.PaneID == "" {
				continue
			}
			agentsByPane[ag.PaneID] = ag
			if isInboxHardAskAgent(ag) {
				hardAsks = append(hardAsks, ag)
			}
		}
	}
	if len(hardAsks) == 0 {
		return
	}

	now := time.Now()
	nowMs := now.UnixMilli()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	hasSnooze, _ := s.store.HasActiveSnooze(ctx, ownerID, hostID, nowMs)
	if !hasSnooze {
		return
	}

	wakePanes := make(map[string]struct{}, len(hardAsks)*2)
	for _, ag := range hardAsks {
		wakePanes[ag.PaneID] = struct{}{}
		curParent := ag.ParentPane
		for depth := 0; depth < 8 && curParent != ""; depth++ {
			wakePanes[curParent] = struct{}{}
			parentAg, ok := agentsByPane[curParent]
			if !ok {
				break
			}
			curParent = parentAg.ParentPane
		}
	}

	ver := store.NextSeenVersion(0, now)
	singleInstance := s.countHostMuxSessions(ownerID, hostID) <= 1
	for pane := range wakePanes {
		var cleared bool
		var err error
		if server != "" {
			cleared, err = s.store.ClearAgentSnooze(ctx, ownerID, hostID, server, pane, ver)
		}
		if err == nil && !cleared && singleInstance {
			// Single-instance backward-compat fallback ONLY when this host has
			// at most one mux instance; never wildcard across multi-socket hosts.
			cleared, err = s.store.ClearAgentSnooze(ctx, ownerID, hostID, "", pane, ver)
		}
		if err == nil && cleared && s.events != nil {
			s.events.BroadcastInboxStateChanged(ownerID, "auto_wake", hostID, pane)
		}
	}
}

// autoWakeSnoozedFromRawMeta parses a published herdr/tmux summary JSON blob
// and triggers autoWakeSnoozedIfHardAsk if any agent is in a hard-ask state.
func (s *Server) autoWakeSnoozedFromRawMeta(ownerID, hostID int64, serverKey string, raw []byte) {
	if s == nil || len(raw) == 0 || ownerID <= 0 || hostID <= 0 {
		return
	}
	var env inboxMetaEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Lost || len(env.Workspaces) == 0 {
		return
	}
	server := strings.TrimSpace(serverKey)
	if server == "" {
		server = term.CanonicalMuxServerKey(env.T, env.SocketPath, env.Session, env.SessionID, "")
	}
	s.autoWakeSnoozedIfHardAsk(ownerID, hostID, server, env.Workspaces)
}
