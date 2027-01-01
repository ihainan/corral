package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// opaqueTurnMark converts a raw internal turn identifier (e.g. herdr's
// "term_6600...#200" or tmux's "4242:987654#turn-abc") into a deterministic,
// opaque public token ("tm1:<24 hex>") so raw internal terminal IDs are never
// leaked over JSON. Already-normalized prefixes ("seq:", "exit:", "tm1:") pass
// through unchanged.
func opaqueTurnMark(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "seq:") || strings.HasPrefix(s, "exit:") || strings.HasPrefix(s, "tm1:") {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return "tm1:" + hex.EncodeToString(sum[:12])
}

func isActiveInboxStatus(status string) bool {
	s := strings.TrimSpace(status)
	return s == herdr.StatusWorking || s == herdr.StatusBlocked || s == "waiting"
}

// canonicalServerForExitedAgent normalizes ExitedAgent.ServerKey (which may use
// internal exit-scope formats such as "tmux\x00<cfg>\x00<socket>\x00<pid>" or
// "<hostID>\x00<user@addr:port>\x00<jump>\x00<socket>") into the same
// term.CanonicalMuxServerKey format used by live watchers and inbox watermarks.
func canonicalServerForExitedAgent(rec store.ExitedAgent) string {
	raw := strings.TrimSpace(rec.ServerKey)
	if strings.HasPrefix(raw, "herdr:") || strings.HasPrefix(raw, "tmux:") || strings.HasPrefix(raw, "acp:") {
		return raw
	}
	var sock string
	if strings.Contains(raw, "\x00") {
		parts := strings.Split(raw, "\x00")
		if (rec.Backend == store.PersistTmux || (len(parts) > 0 && parts[0] == "tmux")) && len(parts) >= 3 {
			sock = strings.TrimSpace(parts[2])
		} else if len(parts) >= 4 {
			sock = strings.TrimSpace(parts[3])
		}
	} else if strings.HasPrefix(raw, "/") {
		sock = raw
	}
	if canon := term.CanonicalMuxServerKey(rec.Backend, sock, rec.MuxSession, rec.SessionID, ""); canon != "" {
		return canon
	}
	return raw
}

const inboxSummaryMaxRunes = 220

var (
	inboxANSICSIRe  = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	inboxANSIOSCRe  = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	inboxCodeFence  = regexp.MustCompile("```[a-zA-Z0-9_+.-]*")
	inboxCtrlCharRe = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]`)
)

// sanitizeInboxSummary produces a sanitized, single-paragraph plain-text preview
// (<= 220 runes) suitable for herdrAgent.WaitSummary / LastSummary and
// inbox_deliveries.summary.
func sanitizeInboxSummary(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = inboxANSIOSCRe.ReplaceAllString(s, " ")
	s = inboxANSICSIRe.ReplaceAllString(s, " ")
	s = inboxCtrlCharRe.ReplaceAllString(s, " ")
	s = inboxCodeFence.ReplaceAllString(s, " ")
	s = maskSecrets(s)
	s = stripMarkdown(s)
	s = maskSecrets(normalizeSpace(s))
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) > inboxSummaryMaxRunes {
		s = clipWords(s, inboxSummaryMaxRunes)
	}
	return strings.TrimSpace(s)
}

// waitAskSummaryText extracts a concise sanitized preview from a parsed waitAsk.
func waitAskSummaryText(w waitAsk, agent string) string {
	if w.kind == waitKindApprove && strings.TrimSpace(w.command) != "" {
		return sanitizeInboxSummary(w.command)
	}
	for _, cand := range []string{w.questionTitle, w.questionZh, w.question} {
		if t := sanitizeInboxSummary(cand); t != "" {
			return t
		}
	}
	return ""
}

func isRateLimitFailure(failed string) bool {
	f := strings.ToLower(strings.TrimSpace(failed))
	if f == "" {
		return false
	}
	return f == "rate_limit" ||
		strings.Contains(f, "rate_limit") ||
		strings.Contains(f, "rate limit") ||
		strings.Contains(f, "quota") ||
		strings.Contains(f, "usage_limit") ||
		strings.Contains(f, "usage limit") ||
		strings.Contains(f, "429")
}

func hasLivingInboxParent(ag herdrAgent, agentsByPane map[string]herdrAgent) bool {
	if p := strings.TrimSpace(ag.ParentPane); p != "" && p != ag.PaneID {
		if parent, ok := agentsByPane[p]; ok && !parent.Exited {
			return true
		}
	}
	if ps := strings.TrimSpace(ag.ParentSession); ps != "" {
		for _, cand := range agentsByPane {
			if cand.PaneID != ag.PaneID && !cand.Exited && cand.Session != "" && cand.Session == ps {
				return true
			}
		}
	}
	return false
}

func inboxTitleForAgent(ag herdrAgent, wsLabel string) string {
	for _, cand := range []string{ag.ThreadTitle, ag.Title, ag.Label, ag.Name, wsLabel} {
		if t := strings.TrimSpace(cand); t != "" {
			return truncate(t, 120)
		}
	}
	return ""
}

func inboxBranchForAgent(ag herdrAgent) string {
	if ag.GitLanded != nil && strings.TrimSpace(ag.GitLanded.Branch) != "" {
		return strings.TrimSpace(ag.GitLanded.Branch)
	}
	if ag.Worktree != nil && strings.TrimSpace(ag.Worktree.Branch) != "" {
		return strings.TrimSpace(ag.Worktree.Branch)
	}
	return ""
}

func inboxSummaryForAgent(ag herdrAgent, outcomeKind string) string {
	if s := sanitizeInboxSummary(ag.LastSummary); s != "" {
		return s
	}
	failed := strings.TrimSpace(ag.Failed)
	if ag.Exited {
		var parts []string
		if ag.ExitCode != nil {
			parts = append(parts, fmt.Sprintf("exit code %d", *ag.ExitCode))
		}
		if sig := strings.TrimSpace(ag.ExitSignal); sig != "" {
			parts = append(parts, "signal "+sig)
		}
		if reason := strings.TrimSpace(ag.ExitReason); reason != "" {
			parts = append(parts, reason)
		}
		if unk := strings.TrimSpace(ag.ExitUnknownReason); unk != "" {
			parts = append(parts, unk)
		}
		if failed != "" && failed != "exit_unknown" {
			parts = append(parts, failed)
		}
		if len(parts) > 0 {
			return sanitizeInboxSummary(strings.Join(parts, " · "))
		}
	}
	if failed != "" {
		return sanitizeInboxSummary(failed)
	}
	return ""
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// applyResolvedTurnMarksToWorkspaces populates the public herdrAgent.TurnMark
// field on every agent in workspaces so frontend clients and live-watcher sync
// always observe the exact same turn_mark stored in inbox_deliveries.
// Returns true if any agent's TurnMark changed.
func applyResolvedTurnMarksToWorkspaces(workspaces []herdrWorkspace, resolved map[string]string) bool {
	changed := false
	for wi := range workspaces {
		for ai := range workspaces[wi].Agents {
			ag := &workspaces[wi].Agents[ai]
			var want string
			if ag.Exited && ag.InstanceID != "" {
				want = "exit:" + ag.InstanceID
			} else {
				if resolved != nil {
					want = strings.TrimSpace(resolved[ag.PaneID])
				}
				if want == "" {
					want = opaqueTurnMark(firstNonEmptyStr(ag.TurnMark, ag.Mark))
				}
			}
			if want != "" && ag.TurnMark != want {
				ag.TurnMark = want
				changed = true
			}
		}
	}
	return changed
}

// injectTurnMarksIntoTmuxMeta updates TurnMark fields in a serialized
// tmuxSummary JSON blob only when needed, preserving all fields intact.
func injectTurnMarksIntoTmuxMeta(raw []byte, resolved map[string]string) []byte {
	if len(raw) == 0 {
		return raw
	}
	var sum tmuxSummary
	if err := json.Unmarshal(raw, &sum); err != nil || len(sum.Workspaces) == 0 {
		return raw
	}
	if !applyResolvedTurnMarksToWorkspaces(sum.Workspaces, resolved) {
		return raw
	}
	if updated, err := json.Marshal(sum); err == nil {
		return updated
	}
	return raw
}

type inboxDeliveryWorkspaceInput struct {
	OwnerID            int64
	HostID             int64
	Server             string
	SourceLabel        string
	SourceKind         string // "herdr" | "tmux"
	AllowBaseline      bool
	Workspaces         []herdrWorkspace
	RawStatusByPane    map[string]string
	RawMarkByPane      map[string]string
	SkipDeliveryByPane map[string]bool
	NowMs              int64
}

// classifyAgentDelivery classifies one agent snapshot for the unified Inbox v2
// delivery pipeline. It returns:
//   - outcomeKind: non-empty only when this snapshot represents a deliverable outcome
//   - isDelivery: true when a delivery record should be upserted
//   - wmStatus: status string to persist in inbox_delivery_watermarks
func classifyAgentDelivery(ag herdrAgent, rawStatus string) (outcomeKind string, isDelivery bool, wmStatus string) {
	status := strings.TrimSpace(rawStatus)
	if status == "" {
		status = strings.TrimSpace(ag.Status)
	}
	failed := strings.TrimSpace(ag.Failed)

	if ag.Exited {
		if !ag.ExitAbnormal && failed == "" {
			return "", false, "exited"
		}
		if isRateLimitFailure(failed) {
			return store.InboxOutcomeRateLimit, true, "failed"
		}
		if ag.ExitAbnormal {
			return store.InboxOutcomeAbnormalExit, true, "exited"
		}
		return store.InboxOutcomeFailed, true, "failed"
	}

	if ag.Interrupted {
		return "", false, "interrupted"
	}

	if status == herdr.StatusWorking || status == herdr.StatusBlocked || status == "waiting" {
		return "", false, status
	}

	if failed != "" {
		if isRateLimitFailure(failed) {
			return store.InboxOutcomeRateLimit, true, "failed"
		}
		return store.InboxOutcomeFailed, true, "failed"
	}

	if status == herdr.StatusDone {
		// While native subagents are still running or being probed, the parent turn is not finished yet.
		if ag.Bg == bgRunning || ag.Bg == bgChecking {
			return "", false, herdr.StatusWorking
		}
		return store.InboxOutcomeDone, true, herdr.StatusDone
	}

	if status == "" {
		status = herdr.StatusIdle
	}
	return "", false, status
}

// recordInboxDeliveriesFromWorkspaces is the single unified server-side
// normalization entry point used by herdr, tmux, and HostObserver.
// It returns a map of paneID -> canonical TurnMark matching inbox_deliveries.turn_mark
// so callers can attach the exact same TurnMark onto outgoing herdrAgent summaries.
func (s *Server) recordInboxDeliveriesFromWorkspaces(in inboxDeliveryWorkspaceInput) map[string]string {
	if s == nil || s.store == nil || in.OwnerID <= 0 || in.HostID <= 0 || len(in.Workspaces) == 0 {
		return nil
	}
	server := strings.TrimSpace(in.Server)
	if server == "" {
		return nil
	}
	nowMs := in.NowMs
	if nowMs <= 0 {
		nowMs = s.store.Now().UnixMilli()
	}

	agentsByPane := make(map[string]herdrAgent)
	for _, ws := range in.Workspaces {
		for _, ag := range ws.Agents {
			if ag.PaneID == "" {
				continue
			}
			// Prefer live non-exited entry for parent-liveness checks if a pane has both live and exited rows.
			if prev, exists := agentsByPane[ag.PaneID]; !exists || (prev.Exited && !ag.Exited) {
				agentsByPane[ag.PaneID] = ag
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	resolvedMarks := make(map[string]string)
	var broadcastPane string
	anyBroadcast := false

	for _, ws := range in.Workspaces {
		for _, ag := range ws.Agents {
			if ag.PaneID == "" && !(ag.Exited && ag.InstanceID != "") {
				continue
			}

			rawStatus := ag.Status
			if !ag.Exited && in.RawStatusByPane != nil {
				if rs := strings.TrimSpace(in.RawStatusByPane[ag.PaneID]); rs != "" {
					rawStatus = rs
				}
			}

			outcomeKind, isDelivery, wmStatus := classifyAgentDelivery(ag, rawStatus)

			// Filter out normal completion of non-orphaned child workers.
			if isDelivery && outcomeKind == store.InboxOutcomeDone && hasLivingInboxParent(ag, agentsByPane) {
				isDelivery = false
			}

			// Skip suppressed/prior-seen live panes (still maintain watermark).
			if isDelivery && !ag.Exited && in.SkipDeliveryByPane != nil && in.SkipDeliveryByPane[ag.PaneID] {
				isDelivery = false
			}

			var scopeKey string
			if ag.Exited && ag.InstanceID != "" {
				scopeKey = "exit\x00" + ag.InstanceID
			} else {
				scopeKey = server + "\x00" + ag.PaneID
			}

			turnMark := firstNonEmptyStr(ag.TurnMark, ag.Mark)
			if !ag.Exited && in.RawMarkByPane != nil {
				if rm := strings.TrimSpace(in.RawMarkByPane[ag.PaneID]); rm != "" {
					turnMark = rm
				}
			}
			if ag.Exited && ag.InstanceID != "" {
				turnMark = "exit:" + ag.InstanceID
			} else if strings.HasPrefix(turnMark, "seq:") {
				// Never feed a previously watermark-assigned seq back in as a native turn_mark.
				turnMark = ""
			} else {
				turnMark = opaqueTurnMark(turnMark)
			}

			if !isDelivery {
				wm, hadWM, _ := s.store.ObserveInboxScopeStatus(ctx, in.OwnerID, in.HostID, scopeKey, wmStatus, nowMs)
				if !ag.Exited && ag.PaneID != "" {
					if turnMark != "" {
						resolvedMarks[ag.PaneID] = turnMark
					} else if hadWM && wm.Seq > 0 && !isActiveInboxStatus(wmStatus) {
						resolvedMarks[ag.PaneID] = "seq:" + strconv.FormatInt(wm.Seq, 10)
					}
				}
				continue
			}

			var eventKey, eventKeyPrefix string
			mergeExit := false
			requireTransition := false
			allowBaseline := in.AllowBaseline

			if ag.Exited && ag.InstanceID != "" {
				eventKey = "exit:" + ag.InstanceID
				turnMark = eventKey
				mergeExit = outcomeKind == store.InboxOutcomeAbnormalExit
				allowBaseline = true
			} else {
				srcKind := strings.TrimSpace(in.SourceKind)
				if srcKind == "" {
					srcKind = "herdr"
				}
				if turnMark != "" {
					eventKey = srcKind + ":" + server + ":" + ag.PaneID + ":" + turnMark
				} else {
					// Keep prefix watcher-independent (no per-watcher token suffix)
					// so HostObserver and tmux_watch produce identical event_keys
					// ("<srcKind>:<server>:<paneID>:seq<N>") for unmarked panes.
					eventKeyPrefix = srcKind + ":" + server + ":" + ag.PaneID
					if outcomeKind == store.InboxOutcomeDone {
						requireTransition = !allowBaseline
					}
				}
			}

			createdAt := ag.Since
			if createdAt <= 0 {
				createdAt = nowMs
			}

			res, err := s.store.RecordInboxDelivery(ctx, in.OwnerID, store.InboxDeliveryRecordInput{
				HostID:                      in.HostID,
				ScopeKey:                    scopeKey,
				EventKey:                    eventKey,
				EventKeyPrefix:              eventKeyPrefix,
				Status:                      wmStatus,
				AllowBaselineCreate:         allowBaseline,
				RequireTransitionFromActive: requireTransition,
				MergeInstanceExit:           mergeExit,
				NowMs:                       nowMs,
				Delivery: store.InboxDelivery{
					HostID:       in.HostID,
					Server:       server,
					Pane:         ag.PaneID,
					TurnMark:     turnMark,
					AgentSession: strings.TrimSpace(ag.Session),
					InstanceID:   strings.TrimSpace(ag.InstanceID),
					AgentKind:    canonicalAgentKind(ag.Agent),
					SourceLabel:  strings.TrimSpace(in.SourceLabel),
					Title:        inboxTitleForAgent(ag, ws.Label),
					Cwd:          strings.TrimSpace(ag.Cwd),
					Branch:       inboxBranchForAgent(ag),
					Summary:      inboxSummaryForAgent(ag, outcomeKind),
					OutcomeKind:  outcomeKind,
					CreatedAt:    createdAt,
				},
			})
			if !ag.Exited && ag.PaneID != "" {
				if res.TurnMark != "" {
					resolvedMarks[ag.PaneID] = res.TurnMark
				} else if turnMark != "" {
					resolvedMarks[ag.PaneID] = turnMark
				}
			}
			if err == nil && (res.Created || res.WokeSnoozed) {
				anyBroadcast = true
				broadcastPane = ag.PaneID
			}
		}
	}

	if anyBroadcast && s.events != nil {
		s.events.BroadcastInboxStateChanged(in.OwnerID, "delivery_recorded", in.HostID, broadcastPane)
	}
	return resolvedMarks
}

// recordInboxDeliveriesFromRawMeta parses a published tmux/herdr JSON meta blob
// and forwards it to the unified delivery pipeline, returning resolved turn_marks.
func (s *Server) recordInboxDeliveriesFromRawMeta(
	ownerID, hostID int64,
	serverKey, sourceLabel, sourceKind string,
	raw []byte,
	rawStatusByPane map[string]string,
	rawMarkByPane map[string]string,
	allowBaseline bool,
) map[string]string {
	if s == nil || s.store == nil || len(raw) == 0 || ownerID <= 0 || hostID <= 0 {
		return nil
	}
	var env inboxMetaEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Lost || len(env.Workspaces) == 0 {
		return nil
	}
	server := strings.TrimSpace(serverKey)
	if server == "" {
		server = term.CanonicalMuxServerKey(env.T, env.SocketPath, env.Session, env.SessionID, "")
	}
	if server == "" {
		return nil
	}
	if sourceKind == "" {
		sourceKind = env.T
	}
	if sourceLabel == "" && env.Session != "" {
		sourceLabel = env.T + ":" + env.Session
	}
	return s.recordInboxDeliveriesFromWorkspaces(inboxDeliveryWorkspaceInput{
		OwnerID:         ownerID,
		HostID:          hostID,
		Server:          server,
		SourceLabel:     sourceLabel,
		SourceKind:      sourceKind,
		AllowBaseline:   allowBaseline,
		Workspaces:      env.Workspaces,
		RawStatusByPane: rawStatusByPane,
		RawMarkByPane:   rawMarkByPane,
	})
}

// recordExitedAgentInboxDelivery forwards a persisted abnormal/failed exit
// record from exitedAgentManager into the unified inbox_deliveries pipeline.
func (s *Server) recordExitedAgentInboxDelivery(rec store.ExitedAgent) {
	if s == nil || s.store == nil || rec.OwnerID <= 0 || rec.HostID <= 0 || rec.InstanceID == "" {
		return
	}
	failed := strings.TrimSpace(rec.FailKind)
	if !rec.ExitAbnormal && failed == "" {
		return
	}

	outcomeKind := store.InboxOutcomeAbnormalExit
	if isRateLimitFailure(failed) {
		outcomeKind = store.InboxOutcomeRateLimit
	} else if !rec.ExitAbnormal && failed != "" {
		outcomeKind = store.InboxOutcomeFailed
	}

	server := canonicalServerForExitedAgent(rec)
	sourceLabel := ""
	if rec.Backend != "" && rec.MuxSession != "" {
		sourceLabel = rec.Backend + ":" + rec.MuxSession
	}

	var summaryParts []string
	if rec.ExitCode != nil {
		summaryParts = append(summaryParts, fmt.Sprintf("exit code %d", *rec.ExitCode))
	}
	if sig := strings.TrimSpace(rec.ExitSignal); sig != "" {
		summaryParts = append(summaryParts, "signal "+sig)
	}
	if reason := strings.TrimSpace(rec.ExitReason); reason != "" {
		summaryParts = append(summaryParts, reason)
	}
	if failed != "" && failed != "exit_unknown" {
		summaryParts = append(summaryParts, failed)
	}
	summary := sanitizeInboxSummary(strings.Join(summaryParts, " · "))

	title := firstNonEmptyStr(rec.ThreadTitle, rec.Title, rec.WorkspaceLabel)
	createdAt := rec.ExitedAt
	if createdAt <= 0 {
		createdAt = s.store.Now().UnixMilli()
	}

	exitKey := "exit:" + rec.InstanceID
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	res, err := s.store.RecordInboxDelivery(ctx, rec.OwnerID, store.InboxDeliveryRecordInput{
		HostID:              rec.HostID,
		ScopeKey:            "exit\x00" + rec.InstanceID,
		EventKey:            exitKey,
		Status:              "exited",
		AllowBaselineCreate: true,
		MergeInstanceExit:   outcomeKind == store.InboxOutcomeAbnormalExit,
		NowMs:               s.store.Now().UnixMilli(),
		Delivery: store.InboxDelivery{
			HostID:       rec.HostID,
			Server:       server,
			Pane:         strings.TrimSpace(rec.PaneID),
			TurnMark:     exitKey,
			AgentSession: strings.TrimSpace(rec.AgentSession),
			InstanceID:   rec.InstanceID,
			AgentKind:    canonicalAgentKind(rec.Agent),
			SourceLabel:  sourceLabel,
			Title:        truncate(title, 120),
			Cwd:          strings.TrimSpace(rec.Cwd),
			Summary:      summary,
			OutcomeKind:  outcomeKind,
			CreatedAt:    createdAt,
		},
	})
	if err == nil && (res.Created || res.WokeSnoozed) && s.events != nil {
		s.events.BroadcastInboxStateChanged(rec.OwnerID, "delivery_recorded", rec.HostID, rec.PaneID)
	}
}

// syncInboxDeliveryReadFromSeen records read_at on the matching delivery row
// when traditional /seen succeeds. It NEVER archives (state remains unchanged).
func (s *Server) syncInboxDeliveryReadFromSeen(ctx context.Context, sess *term.Session, pane, turnMark, agentSession, instanceID string, isExited bool) {
	if s == nil || s.store == nil || sess == nil || sess.OwnerID <= 0 || sess.HostID <= 0 {
		return
	}
	info := sess.Info()
	server := strings.TrimSpace(info.InboxServerKey)
	if server == "" {
		server = canonicalInboxServerForInfo(info, inboxMetaEnvelope{})
	}
	normMark := opaqueTurnMark(turnMark)
	if !isExited && normMark == "" && server != "" && pane != "" {
		if wm, hadWM, werr := s.store.GetInboxScopeWatermark(ctx, sess.OwnerID, sess.HostID, server+"\x00"+pane); werr == nil && hadWM && wm.Seq > 0 && !isActiveInboxStatus(wm.LastStatus) {
			normMark = "seq:" + strconv.FormatInt(wm.Seq, 10)
		}
	}
	nowMs := s.store.Now().UnixMilli()
	n, err := s.store.MarkInboxDeliveryReadByTurn(
		ctx, sess.OwnerID, sess.HostID, server, pane,
		normMark, strings.TrimSpace(agentSession), strings.TrimSpace(instanceID),
		isExited, nowMs,
	)
	if err == nil && n > 0 && s.events != nil {
		s.events.BroadcastInboxStateChanged(sess.OwnerID, "mark_read", sess.HostID, pane)
	}
}

// syncInboxDeliveryReadFromExitedSeen records read_at when POST /api/exited-agents/seen
// succeeds without changing delivery state to done. Strictly scoped to event_key = "exit:<instanceID>".
func (s *Server) syncInboxDeliveryReadFromExitedSeen(ctx context.Context, ownerID int64, rec store.ExitedAgent) {
	if s == nil || s.store == nil || ownerID <= 0 || rec.HostID <= 0 || rec.InstanceID == "" {
		return
	}
	nowMs := s.store.Now().UnixMilli()
	n, err := s.store.MarkInboxDeliveryReadByTurn(
		ctx, ownerID, rec.HostID, rec.ServerKey, rec.PaneID,
		"", rec.AgentSession, rec.InstanceID, true, nowMs,
	)
	if err == nil && n > 0 && s.events != nil {
		s.events.BroadcastInboxStateChanged(ownerID, "mark_read", rec.HostID, rec.PaneID)
	}
}

// syncInboxDeliveryUnreadFromExited resets read_at = 0 on the exact matching
// exited delivery (event_key = "exit:<instanceID>") when POST /api/exited-agents/unread succeeds.
func (s *Server) syncInboxDeliveryUnreadFromExited(ctx context.Context, ownerID int64, rec store.ExitedAgent) {
	if s == nil || s.store == nil || ownerID <= 0 || rec.HostID <= 0 || rec.InstanceID == "" {
		return
	}
	n, err := s.store.MarkInboxDeliveryUnreadByEventKey(ctx, ownerID, rec.HostID, "exit:"+rec.InstanceID)
	if err == nil && n > 0 && s.events != nil {
		s.events.BroadcastInboxStateChanged(ownerID, "mark_unread", rec.HostID, rec.PaneID)
	}
}

// enrichInboxDeliverySummaryFromTurn opportunistically enriches an existing
// delivery's summary when an async log read finishes (e.g. done notification).
func (s *Server) enrichInboxDeliverySummaryFromTurn(sess *term.Session, pane, turnMark, agentSession, rawSaid string) {
	if s == nil || s.store == nil || sess == nil || sess.OwnerID <= 0 || sess.HostID <= 0 || pane == "" {
		return
	}
	summary := sanitizeInboxSummary(rawSaid)
	if summary == "" {
		return
	}
	info := sess.Info()
	server := strings.TrimSpace(info.InboxServerKey)
	if server == "" {
		server = canonicalInboxServerForInfo(info, inboxMetaEnvelope{})
	}
	if server == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = s.store.EnrichInboxDeliverySummary(ctx, sess.OwnerID, sess.HostID, server, pane, opaqueTurnMark(turnMark), strings.TrimSpace(agentSession), summary)
}
