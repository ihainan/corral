package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	inboxMaxSnoozeDurationMs = 24 * 60 * 60 * 1000     // 24h upper bound (legacy running-task snooze)
	inboxMaxDeliverySnoozeMs = 7 * 24 * 60 * 60 * 1000 // 7d upper bound (Inbox v2 delivery snooze)
	inboxDefaultSnoozeMs     = 2 * 60 * 60 * 1000      // 2h default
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
// error/exit) that MUST NOT be snoozed or cleared by legacy batch outcome read.
func isInboxHardAskAgent(ag herdrAgent) bool {
	if ag.Status == herdr.StatusBlocked || ag.Status == "waiting" {
		return true
	}
	if ag.ExitAbnormal || strings.TrimSpace(ag.Failed) != "" {
		return true
	}
	return false
}

// isLiveBlockedAskAgent reports whether an agent pane is currently in a live
// hard-blocking approval/input state (status == "blocked" | "waiting").
// Completed error/rate-limit/abnormal-exit deliveries are NOT live-blocked and
// may be snoozed via POST /api/inbox/deliveries/update.
func isLiveBlockedAskAgent(ag herdrAgent) bool {
	if ag.Exited {
		return false
	}
	return ag.Status == herdr.StatusBlocked || ag.Status == "waiting"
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
	isLiveBlocked    bool
	blockedByChild   bool
	isChild          bool
	exited           bool
	liveRound        int64
	liveTurnMark     string
	liveSession      string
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
			res.liveSession = target.Session
			res.isChild = strings.TrimSpace(target.ParentPane) != "" || strings.TrimSpace(target.ParentSession) != ""
			res.liveRound = target.Round
			res.liveTurnMark = opaqueTurnMark(firstNonEmptyStr(target.TurnMark, target.Mark))
			if info.Persistence == store.PersistHerdr {
				if rs := s.herdrSocks.roundsOf(info.ID); rs != nil {
					if cur, curOK := rs.current(pane); curOK {
						if res.liveRound <= 0 && cur.n > 0 {
							res.liveRound = cur.n
						}
						if res.liveTurnMark == "" && cur.mark != "" {
							res.liveTurnMark = opaqueTurnMark(cur.mark)
						}
						if res.liveSession == "" && cur.session != "" {
							res.liveSession = cur.session
						}
					}
				}
				if res.liveTurnMark == "" {
					if snap, ok := s.herdrSocks.snapshotOf(info.ID); ok && snap != nil {
						for _, p := range snap.Agents {
							if p.ID == pane {
								res.liveTurnMark = opaqueTurnMark(statusMark(p))
								break
							}
						}
						if res.liveTurnMark == "" {
							for _, p := range snap.Panes {
								if p.ID == pane {
									res.liveTurnMark = opaqueTurnMark(statusMark(p))
									break
								}
							}
						}
					}
				}
			} else if info.Persistence == store.PersistTmux && res.liveTurnMark == "" {
				res.liveTurnMark = opaqueTurnMark(s.tmuxWatch.currentTurnMark(info.ID, pane))
			}
			if res.liveTurnMark == "" && !target.Exited && !isActiveInboxStatus(res.matchedStatus) && s.store != nil {
				canonSrv := canonicalInboxServerForInfo(info, env)
				if canonSrv == "" {
					canonSrv = strings.TrimSpace(server)
				}
				if canonSrv != "" {
					wctx, wcancel := context.WithTimeout(context.Background(), time.Second)
					wm, hadWM, werr := s.store.GetInboxScopeWatermark(wctx, ownerID, hostID, canonSrv+"\x00"+pane)
					wcancel()
					if werr == nil && hadWM && wm.Seq > 0 && !isActiveInboxStatus(wm.LastStatus) {
						res.liveTurnMark = "seq:" + strconv.FormatInt(wm.Seq, 10)
					}
				}
			}
			if isLiveBlockedAskAgent(target) {
				res.isLiveBlocked = true
			}
			if target.Exited {
				if isInboxHardAskAgent(target) {
					res.isHardAsk = true
					return res
				}
				res.matchedStatus = "exited"
			} else if isInboxHardAskAgent(target) {
				res.isHardAsk = true
				if res.isLiveBlocked {
					return res
				}
			}
		}

		// Walk ancestor chain for every hard-ask child Worker in this session.
		for _, ag := range allAgents {
			if !isInboxHardAskAgent(ag) {
				continue
			}
			agLiveBlocked := isLiveBlockedAskAgent(ag)
			// Direct parent_session match if target was found with a session ID.
			if ok && target.Session != "" && ag.ParentSession != "" && ag.ParentSession == target.Session && ag.PaneID != pane {
				res.foundTarget = true
				res.isHardAsk = true
				if agLiveBlocked {
					res.isLiveBlocked = true
				}
				res.blockedByChild = true
				res.matchedSessionID = info.ID
				res.matchedStatus = ag.Status
				if res.isLiveBlocked {
					return res
				}
				continue
			}
			// Walk parent_pane chain (guard against cycles with depth cap).
			curParent := ag.ParentPane
			for depth := 0; depth < 8 && curParent != ""; depth++ {
				if curParent == pane {
					res.isHardAsk = true
					if agLiveBlocked {
						res.isLiveBlocked = true
					}
					res.blockedByChild = true
					res.matchedSessionID = info.ID
					res.matchedStatus = ag.Status
					if res.isLiveBlocked {
						return res
					}
					break
				}
				parentAg, exists := agentsByPane[curParent]
				if !exists {
					break
				}
				curParent = parentAg.ParentPane
			}
		}
		if res.isHardAsk {
			return res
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
	nowMs := s.store.Now().UnixMilli()
	recentLimit := store.InboxDeliveryRecentDefaultLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("recent_limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			if n > store.InboxDeliveryRecentMaxLimit {
				n = store.InboxDeliveryRecentMaxLimit
			}
			recentLimit = n
		}
	}
	states, err := s.store.ListUserInboxSeenStates(r.Context(), u.ID, nowMs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load inbox state")
		return
	}
	deliveries, counts, err := s.store.ListUserInboxDeliveries(r.Context(), u.ID, nowMs, recentLimit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load inbox deliveries")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"states":     states,
		"deliveries": deliveries,
		"counts":     counts,
		"now":        nowMs,
	})
}

type inboxDeliveriesUpdateBody struct {
	Action     string                          `json:"action"`
	Items      []store.InboxDeliveryUpdateItem `json:"items"`
	DurationMs *int64                          `json:"duration_ms"`
	UntilMs    *int64                          `json:"until_ms"`
}

// POST /api/inbox/deliveries/update
// Body: { action, items: [{ id, expected_version }], duration_ms, until_ms }
func (s *Server) apiInboxDeliveriesUpdate(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var b inboxDeliveriesUpdateBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	b.Action = strings.TrimSpace(b.Action)
	switch b.Action {
	case "mark_read", "mark_unread", "mark_done", "reopen", "snooze", "unsnooze", "restore":
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "invalid action")
		return
	}
	if len(b.Items) > inboxMaxBatchReadItems {
		writeError(w, http.StatusBadRequest, "bad_request", "too many items")
		return
	}

	nowMs := s.store.Now().UnixMilli()
	if b.Action == "restore" {
		for _, it := range b.Items {
			rs := strings.TrimSpace(it.RestoreState)
			if rs != "" && rs != store.InboxDeliveryStatePending && rs != store.InboxDeliveryStateSnoozed && rs != store.InboxDeliveryStateDone {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid restore_state")
				return
			}
			if it.RestoreReadAt != nil && *it.RestoreReadAt < 0 {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid restore_read_at")
				return
			}
			if it.RestoreSnoozedUntil != nil {
				if *it.RestoreSnoozedUntil < 0 || (*it.RestoreSnoozedUntil > nowMs && *it.RestoreSnoozedUntil-nowMs > inboxMaxDeliverySnoozeMs) {
					writeError(w, http.StatusBadRequest, "bad_request", "invalid restore_snoozed_until")
					return
				}
			}
		}
	}
	var snoozedUntilMs int64
	if b.Action == "snooze" {
		if b.UntilMs != nil && *b.UntilMs > 0 {
			until := *b.UntilMs
			if until <= nowMs || until-nowMs > inboxMaxDeliverySnoozeMs {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid until_ms (must be within 7 days)")
				return
			}
			snoozedUntilMs = until
		} else if b.DurationMs != nil {
			dur := *b.DurationMs
			if dur <= 0 || dur > inboxMaxDeliverySnoozeMs {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid duration_ms (must be within 7 days)")
				return
			}
			snoozedUntilMs = nowMs + dur
		} else {
			snoozedUntilMs = nowMs + inboxDefaultSnoozeMs
		}
	}

	submitItems := b.Items
	skippedBlocked := make([]int64, 0)

	// When restoring a snoozed item whose live pane (or child worker) has since
	// entered a live hard-blocking state, downgrade the restore target to pending
	// (snoozed_until=0) so Undo brings the card back without ever snoozing a live ask.
	if b.Action == "restore" && len(b.Items) > 0 {
		var checkIDs []int64
		for _, it := range b.Items {
			if it.ID > 0 && strings.TrimSpace(it.RestoreState) == store.InboxDeliveryStateSnoozed && it.RestoreSnoozedUntil != nil && *it.RestoreSnoozedUntil > nowMs {
				checkIDs = append(checkIDs, it.ID)
			}
		}
		if len(checkIDs) > 0 {
			existingByID, err := s.store.GetUserInboxDeliveriesByIDs(r.Context(), u.ID, checkIDs)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "store_error", "failed to inspect deliveries")
				return
			}
			adjusted := make([]store.InboxDeliveryUpdateItem, len(b.Items))
			copy(adjusted, b.Items)
			for i := range adjusted {
				it := &adjusted[i]
				if strings.TrimSpace(it.RestoreState) != store.InboxDeliveryStateSnoozed || it.RestoreSnoozedUntil == nil || *it.RestoreSnoozedUntil <= nowMs {
					continue
				}
				if d, exists := existingByID[it.ID]; exists && d.Pane != "" {
					info := s.inspectLiveAgentInboxDetails(u.ID, d.HostID, d.Server, d.Pane)
					if info.isHardAsk && info.isLiveBlocked {
						it.RestoreState = store.InboxDeliveryStatePending
						zero := int64(0)
						it.RestoreSnoozedUntil = &zero
					}
				}
			}
			submitItems = adjusted
		}
	}

	// When snoozing deliveries, reject any item whose live pane (or child worker)
	// is currently in a live hard-blocking approval/input state (status == "blocked" | "waiting").
	// Note: completed rate_limit / failed / abnormal_exit deliveries are allowed to be snoozed.
	if b.Action == "snooze" && len(b.Items) > 0 {
		ids := make([]int64, 0, len(b.Items))
		for _, it := range b.Items {
			if it.ID > 0 {
				ids = append(ids, it.ID)
			}
		}
		existingByID, err := s.store.GetUserInboxDeliveriesByIDs(r.Context(), u.ID, ids)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "store_error", "failed to inspect deliveries")
			return
		}
		filtered := make([]store.InboxDeliveryUpdateItem, 0, len(b.Items))
		for _, it := range b.Items {
			d, exists := existingByID[it.ID]
			if exists && d.Version == it.ExpectedVersion && d.Pane != "" {
				info := s.inspectLiveAgentInboxDetails(u.ID, d.HostID, d.Server, d.Pane)
				if info.isLiveBlocked {
					skippedBlocked = append(skippedBlocked, it.ID)
					continue
				}
			}
			filtered = append(filtered, it)
		}
		submitItems = filtered
	}

	res, err := s.store.UpdateUserInboxDeliveries(r.Context(), u.ID, b.Action, submitItems, snoozedUntilMs, nowMs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to update inbox deliveries")
		return
	}

	affectedHosts := make(map[int64]struct{})
	for _, rec := range res.UpdatedRecords {
		if rec.HostID > 0 {
			affectedHosts[rec.HostID] = struct{}{}
		}
	}

	if (b.Action == "mark_read" || b.Action == "mark_done") && len(res.UpdatedRecords) > 0 {
		s.syncUpdatedDeliveriesToLiveWatchers(r.Context(), u.ID, res.UpdatedRecords)
	}

	if len(res.Updated) > 0 && s.events != nil {
		for hid := range affectedHosts {
			s.events.NotifyAgentsChanged(u.ID, hid)
		}
		s.events.BroadcastInboxStateChanged(u.ID, b.Action, 0, "")
	}

	deliveries, counts, err := s.store.ListUserInboxDeliveries(r.Context(), u.ID, nowMs, store.InboxDeliveryRecentDefaultLimit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to reload inbox deliveries")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"updated":           res.Updated,
		"skipped_conflict":  res.SkippedConflict,
		"skipped_blocked":   skippedBlocked,
		"skipped_not_found": res.SkippedNotFound,
		"deliveries":        deliveries,
		"counts":            counts,
		"now":               nowMs,
	})
}

// syncUpdatedDeliveriesToLiveWatchers clears live unread dots ONLY when the
// live pane is still resting on the exact same ended turn (not working, not
// blocked, and BOTH delivery.TurnMark and info.liveTurnMark are non-empty and
// strictly equal — fail-closed so archiving round N while round N+1 is running
// or finished NEVER clears round N+1's green dot).
func (s *Server) syncUpdatedDeliveriesToLiveWatchers(ctx context.Context, ownerID int64, records []store.InboxDelivery) {
	if s == nil || len(records) == 0 {
		return
	}
	var toSync []inboxOutcomeReadReqItem
	for _, d := range records {
		if (d.OutcomeKind == store.InboxOutcomeAbnormalExit || strings.HasPrefix(d.EventKey, "exit:") || strings.HasPrefix(d.TurnMark, "exit:")) && d.InstanceID != "" && s.exitedAgentsEnabled() {
			if recs := s.exitedAgents.listForOwner(ctx, ownerID); len(recs) > 0 {
				for _, er := range recs {
					if er.HostID == d.HostID && er.InstanceID == d.InstanceID && !er.Seen && er.Round > 0 {
						if marked, updatedRec, _ := s.exitedAgents.markSeen(ctx, ownerID, er.HostID, er.InstanceID, er.Round, er.AgentSession); marked && updatedRec != nil {
							s.syncExitedRecordStateToWatchers(ownerID, *updatedRec)
						}
						break
					}
				}
			}
			continue
		}
		if d.Pane == "" {
			continue
		}
		delivMark := strings.TrimSpace(d.TurnMark)
		if delivMark == "" {
			// Fail-closed: refuse to touch live watcher unread dot without a turn_mark.
			continue
		}
		info := s.inspectLiveAgentInboxDetails(ownerID, d.HostID, d.Server, d.Pane)
		if !info.foundTarget || info.exited || info.isLiveBlocked || info.matchedStatus == herdr.StatusWorking {
			continue
		}
		liveMark := strings.TrimSpace(info.liveTurnMark)
		if liveMark == "" || liveMark != delivMark {
			// Fail-closed: live pane has moved on to another round or lacks a matching turn_mark.
			continue
		}
		if d.AgentSession != "" && info.liveSession != "" && info.liveSession != d.AgentSession {
			continue
		}
		toSync = append(toSync, inboxOutcomeReadReqItem{
			HostID:    d.HostID,
			Server:    d.Server,
			Pane:      d.Pane,
			Session:   d.AgentSession,
			SessionID: info.matchedSessionID,
			Round:     info.liveRound,
			Mark:      delivMark,
		})
	}
	if len(toSync) > 0 {
		s.syncMarkedOutcomesToLiveWatchers(ctx, ownerID, toSync)
	}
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
	type seenKey struct {
		hostID int64
		server string
		pane   string
	}
	prevSeenByKey := make(map[seenKey]store.InboxSeenState)
	if prevStates, serr := s.store.ListUserInboxSeenStates(r.Context(), u.ID, nowMs); serr == nil {
		for _, ps := range prevStates {
			prevSeenByKey[seenKey{hostID: ps.HostID, server: ps.Server, pane: ps.Pane}] = ps
		}
	}
	ownedHosts := make(map[int64]bool)
	allowed := make([]store.OutcomeReadItem, 0, len(b.Items))
	allowedReq := make([]inboxOutcomeReadReqItem, 0, len(b.Items))
	allowedDelivMarks := make([]string, 0, len(b.Items))
	allowedSkipDelivDone := make([]bool, 0, len(b.Items))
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
		effMark := opaqueTurnMark(firstNonEmptyStr(it.Mark, info.liveTurnMark))
		skipDelivDone := false
		if effMark == "" {
			if prev, ok := prevSeenByKey[seenKey{hostID: it.HostID, server: it.Server, pane: it.Pane}]; ok {
				if !prev.Unread && prev.ReadCursor != "" && prev.ReadCursor == cursor {
					// Duplicate retry of the same legacy read_cursor with no turn_mark:
					// skip archiving another pending delivery on this pane!
					skipDelivDone = true
				}
			}
		}
		allowedReq = append(allowedReq, it)
		allowedDelivMarks = append(allowedDelivMarks, effMark)
		allowedSkipDelivDone = append(allowedSkipDelivDone, skipDelivDone)
		affectedHosts[it.HostID] = struct{}{}
	}

	marked, err := s.store.BatchMarkOutcomesRead(r.Context(), u.ID, allowed)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to mark outcomes read")
		return
	}

	// Backward-compatible sync: archive ONLY the exact matching turn (or single
	// newest pending turn when no mark is available and this is not a duplicate
	// read_cursor retry), never sweeping older turns.
	for i, it := range allowed {
		if allowedSkipDelivDone[i] {
			continue
		}
		effMark := allowedDelivMarks[i]
		_, _ = s.store.MarkInboxDeliveriesDoneByPane(r.Context(), u.ID, it.HostID, it.Server, it.Pane, effMark, it.Session, nowMs)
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
					curMark := opaqueTurnMark(cur.mark)
					wantMark := opaqueTurnMark(it.Mark)
					if wantMark != "" && curMark != "" && curMark != wantMark {
						continue
					}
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
			if wantMark := opaqueTurnMark(it.Mark); wantMark != "" {
				if liveMark := opaqueTurnMark(s.tmuxWatch.currentTurnMark(targetSess.ID, it.Pane)); liveMark != "" && liveMark != wantMark {
					continue
				}
			}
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
	hasSnoozedDeliv, _ := s.store.HasActiveSnoozedDelivery(ctx, ownerID, hostID)
	if !hasSnooze && !hasSnoozedDeliv {
		return
	}

	wakePanes := make(map[string]struct{}, len(hardAsks)*2)
	liveBlockedPanes := make(map[string]struct{}, len(hardAsks)*2)
	for _, ag := range hardAsks {
		wakePanes[ag.PaneID] = struct{}{}
		liveBlocked := isLiveBlockedAskAgent(ag)
		if liveBlocked {
			liveBlockedPanes[ag.PaneID] = struct{}{}
		}
		curParent := ag.ParentPane
		for depth := 0; depth < 8 && curParent != ""; depth++ {
			wakePanes[curParent] = struct{}{}
			if liveBlocked {
				liveBlockedPanes[curParent] = struct{}{}
			}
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
		woke := false
		if hasSnooze {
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
			if err == nil && cleared {
				woke = true
			}
		}
		if hasSnoozedDeliv {
			if _, isBlocked := liveBlockedPanes[pane]; isBlocked {
				srv := server
				if srv == "" && !singleInstance {
					continue
				}
				if n, err := s.store.WakeSnoozedInboxDeliveries(ctx, ownerID, hostID, srv, pane); err == nil && n > 0 {
					woke = true
				}
			}
		}
		if woke && s.events != nil {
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
