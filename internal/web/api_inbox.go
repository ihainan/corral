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

func sessionMatchesInboxServer(info term.Info, env inboxMetaEnvelope, wantServer string) bool {
	want := strings.TrimSpace(wantServer)
	if want == "" {
		return true
	}
	if info.ID == want || info.SourceLabel == want || info.MuxSession == want {
		return true
	}
	if env.Session != "" && (env.Session == want || info.Persistence+":"+env.Session == want) {
		return true
	}
	if env.SocketPath != "" && env.SocketPath == want {
		return true
	}
	if info.IdentityTuple != nil {
		id := info.IdentityTuple
		if id.SocketPath == want || id.ServerID == want || id.SessionID == want || id.SessionName == want {
			return true
		}
	}
	return false
}

// inspectLiveAgentInboxStatus checks both live attached sessions and
// HostObserver sessions owned by ownerID to determine whether (hostID, server,
// pane) OR any of its child Workers is currently in a hard-ask state.
func (s *Server) inspectLiveAgentInboxStatus(ownerID, hostID int64, server, pane string) (isHardAsk bool, blockedByChild bool, matchedSessionID string, matchedStatus string) {
	if s == nil || ownerID <= 0 || hostID <= 0 || pane == "" {
		return false, false, "", ""
	}
	all := s.listMergedSessions(ownerID)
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
		if !sessionMatchesInboxServer(info, env, server) {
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

		target, foundTarget := agentsByPane[pane]
		if foundTarget {
			matchedSessionID = info.ID
			matchedStatus = target.Status
			if isInboxHardAskAgent(target) {
				return true, false, info.ID, target.Status
			}
		}

		// Walk ancestor chain for every hard-ask child Worker in this session.
		for _, ag := range allAgents {
			if !isInboxHardAskAgent(ag) {
				continue
			}
			// Direct parent_session match if target was found with a session ID.
			if foundTarget && target.Session != "" && ag.ParentSession != "" && ag.ParentSession == target.Session && ag.PaneID != pane {
				return true, true, info.ID, ag.Status
			}
			// Walk parent_pane chain (guard against cycles with depth cap).
			curParent := ag.ParentPane
			for depth := 0; depth < 8 && curParent != ""; depth++ {
				if curParent == pane {
					return true, true, info.ID, ag.Status
				}
				parentAg, ok := agentsByPane[curParent]
				if !ok {
					break
				}
				curParent = parentAg.ParentPane
			}
		}
	}
	return false, false, matchedSessionID, matchedStatus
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
		hardAsk, byChild, _, _ := s.inspectLiveAgentInboxStatus(u.ID, b.HostID, b.Server, b.Pane)
		if hardAsk {
			msg := "cannot snooze an agent awaiting approval or input"
			if byChild {
				msg = "cannot snooze a parent agent while a child worker is blocked or awaiting approval"
			}
			writeError(w, http.StatusConflict, "cannot_snooze_blocked", msg)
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
		// Never allow batch outcome mark-read to clear a hard-ask pane.
		if hardAsk, _, _, _ := s.inspectLiveAgentInboxStatus(u.ID, it.HostID, it.Server, it.Pane); hardAsk {
			skippedBlocked = append(skippedBlocked, it.Pane)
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
			for _, info := range liveSessions {
				if info.HostID != it.HostID {
					continue
				}
				var env inboxMetaEnvelope
				_ = json.Unmarshal(info.Meta, &env)
				if !sessionMatchesInboxServer(info, env, it.Server) {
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
			s.tmuxWatch.markSeen(targetSess, it.Pane)
			s.onPaneMarkedSeen(targetSess, it.Pane)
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
	for pane := range wakePanes {
		cleared, err := s.store.ClearAgentSnooze(ctx, ownerID, hostID, server, pane, ver)
		if err == nil && !cleared && server != "" {
			// Fallback: if snooze was stored under a client source_label alias
			// rather than the internal server key, clear across the pane's host.
			cleared, err = s.store.ClearAgentSnooze(ctx, ownerID, hostID, "", pane, ver)
		}
		if err == nil && cleared && s.events != nil {
			s.events.BroadcastInboxStateChanged(ownerID, "auto_wake", hostID, pane)
		}
	}
}

// autoWakeSnoozedFromRawMeta parses a published herdr/tmux summary JSON blob
// and triggers autoWakeSnoozedIfHardAsk if any agent is in a hard-ask state.
func (s *Server) autoWakeSnoozedFromRawMeta(ownerID, hostID int64, raw []byte) {
	if s == nil || len(raw) == 0 || ownerID <= 0 || hostID <= 0 {
		return
	}
	var env inboxMetaEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Lost || len(env.Workspaces) == 0 {
		return
	}
	server := ""
	if env.T == "tmux" && env.Session != "" {
		server = "tmux:" + env.Session
	} else if env.T == "herdr" && env.Session != "" {
		server = "herdr:" + env.Session
	}
	s.autoWakeSnoozedIfHardAsk(ownerID, hostID, server, env.Workspaces)
}
