package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const approvalReceiptMaxAge = 14 * 24 * time.Hour

// Package-level timing & read hook for server-side post-reply session-log
// confirmation (overrideable in unit tests). Only hard log evidence
// (tool_result matching tool_use_id for Claude, or function_call_output
// matching call_id for Codex) may confirm a receipt; screen scraping is never
// used.
var (
	receiptConfirmMu      sync.RWMutex
	receiptConfirmDelays  = []time.Duration{250 * time.Millisecond, 400 * time.Millisecond, 600 * time.Millisecond, 900 * time.Millisecond, 1200 * time.Millisecond, 1650 * time.Millisecond}
	receiptLogConfirmHook func(ctx context.Context, req logReceiptConfirmReq) bool
)

type logReceiptConfirmReq struct {
	sess          *term.Session
	socket        string // herdr socket when herdr persistence, else tmux socket
	pane          string
	agentKind     string
	agentSession  string
	logPath       string
	origInstID    string
	toolName      string
	command       string
	choiceKey     string
	choiceLabel   string
	actorID       int64
	actorUsername string
	isHerdr       bool
}

// approvalReceiptViewers returns ONLY the users authorized to read this
// specific Corral session: its owner and users explicitly granted read-only
// share access to this session. It never correlates across different users'
// sessions by shared host address, port, or tmux/herdr socket.
func (s *Server) approvalReceiptViewers(sess *term.Session) []int64 {
	if s == nil || sess == nil {
		return nil
	}
	seen := map[int64]struct{}{}
	var out []int64
	add := func(uid int64) {
		if uid <= 0 {
			return
		}
		if _, ok := seen[uid]; ok {
			return
		}
		seen[uid] = struct{}{}
		out = append(out, uid)
	}
	add(sess.OwnerID)
	for uid := range sess.Watchers() {
		if sess.Granted(uid) {
			add(uid)
		}
	}
	return out
}

// approvalReceiptsOn reports whether server-side approval receipt generation,
// broadcast, and listing are enabled. Defaults to false (off in Batch 1).
func (s *Server) approvalReceiptsOn() bool {
	return s != nil && s.approvalReceiptsEnabled
}

// recordApprovalReceipt persists a server-verified approval receipt atomically.
// Audit logging, alert retraction, and WS broadcast occur ONLY when this call
// actually inserted the row (inserted == true), preventing duplicate audit
// attribution on concurrent retries.
func (s *Server) recordApprovalReceipt(
	ctx context.Context,
	actorID int64,
	actorUsername string,
	r *http.Request,
	sess *term.Session,
	receipt store.ApprovalReceipt,
	auditAction string,
) (store.ApprovalReceipt, bool, error) {
	if s == nil || sess == nil {
		return store.ApprovalReceipt{}, false, fmt.Errorf("missing session")
	}
	if !s.approvalReceiptsOn() {
		return store.ApprovalReceipt{}, false, nil
	}
	if actorID <= 0 && r != nil {
		if u := currentUser(r); u != nil {
			actorID = u.ID
			if strings.TrimSpace(actorUsername) == "" {
				actorUsername = u.Username
			}
		}
	}
	if strings.TrimSpace(actorUsername) == "" && actorID > 0 && s.store != nil {
		if u, err := s.store.UserByID(ctx, actorID); err == nil && u != nil {
			actorUsername = u.Username
		}
	}
	receipt.SessionID = sess.ID
	receipt.OwnerID = sess.OwnerID
	receipt.HostID = sess.HostID
	receipt.UserID = actorID
	receipt.Username = strings.TrimSpace(actorUsername)
	receipt.ChoiceLabel = clipWords(maskSecrets(normalizeSpace(receipt.ChoiceLabel)), 160)
	if receipt.Command != "" {
		receipt.Command = clipWords(maskSecrets(normalizeSpace(receipt.Command)), 200)
	}
	if receipt.CreatedAt <= 0 {
		receipt.CreatedAt = time.Now().UnixMilli()
	}

	saved := receipt
	inserted := true
	if s.store != nil {
		var err error
		saved, inserted, err = s.store.CreateApprovalReceipt(ctx, receipt)
		if err != nil {
			return store.ApprovalReceipt{}, false, err
		}
	}
	if !inserted {
		return saved, false, nil
	}

	if auditAction != "" && s.store != nil {
		detail := map[string]any{
			"session":   sess.ID,
			"pane":      saved.Pane,
			"choice":    saved.ChoiceLabel,
			"confirmed": true,
		}
		if saved.ChoiceKey != "" {
			detail["choice_key"] = saved.ChoiceKey
		}
		if saved.ToolName != "" {
			detail["tool_name"] = saved.ToolName
		}
		if saved.InstanceID != "" {
			detail["instance_id"] = saved.InstanceID
		}
		actx, acancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if r != nil {
			s.audit(r.WithContext(actx), auditAction, sess.HostName, detail)
		} else {
			uid := saved.UserID
			_ = s.store.Audit(actx, &uid, saved.Username, auditAction, sess.HostName, "", detail)
		}
		acancel()
	}

	// Retract ONLY the alert matching this session + pane + instance (never
	// blindly clearing a newer prompt's alert on the same pane).
	if saved.Pane != "" {
		s.retractPaneWaitAlertForInstance(sess, saved.Pane, saved.InstanceID)
	}

	// Broadcast strictly to authorized viewers of THIS Corral session.
	if s.events != nil {
		viewers := s.approvalReceiptViewers(sess)
		s.events.BroadcastApprovalReceipt(viewers, saved)
	}

	return saved, true, nil
}

// retractPaneWaitAlertForInstance sends a quiet "handled" replacement ONLY if
// the currently active waitAlert on (sess, pane) belongs to this session and
// BOTH sides carry a matching non-empty instance ID.
func (s *Server) retractPaneWaitAlertForInstance(sess *term.Session, pane, instanceID string) {
	if s == nil || sess == nil || pane == "" {
		return
	}
	tag := s.paneAlertTag(sess, pane)
	al := s.waitAlerts.endIfMatch(tag, sess.ID, strings.TrimSpace(instanceID))
	if al == nil {
		return
	}
	s.sendHandledReplacement(al, agentAddress(sess.ID, pane))
}

func (s *Server) sendHandledReplacement(al *waitAlert, addr string) {
	if s == nil || al == nil {
		return
	}
	if addr == "" {
		addr = "/agents"
		if al.session != "" {
			addr = agentAddress(al.session, al.pane)
		}
	}
	tEn, tZh, bEn, bZh := alertText(alertHandled, al.subagent, al.taskEn, al.taskZh, "", "", al.ctxEn, al.ctxZh)
	note := notify.Note{
		Title: tEn, TitleZh: tZh, Body: bEn, BodyZh: bZh,
		URL:     addr,
		Tag:     al.tag,
		Replace: true,
		Quiet:   true,
		Kind:    "handled",
	}
	who := alertWhoMeta{
		taskEn:   al.taskEn,
		taskZh:   al.taskZh,
		ctxEn:    al.ctxEn,
		ctxZh:    al.ctxZh,
		host:     al.host,
		agentEn:  al.agentEn,
		agentZh:  al.agentZh,
		parentEn: al.parentEn,
		parentZh: al.parentZh,
	}
	who.applyTo(&note)
	s.replaceAlert(al.user, al, note, false)
}

// isApprovalChoiceReply reports whether keys represent a choice submission
// (digit key, Enter on a menu, or Esc cancel) rather than cursor navigation or
// checkbox toggling, and extracts the canonical choice key.
func isApprovalChoiceReply(keys []string, text string) (choiceKey string, ok bool) {
	if strings.TrimSpace(text) != "" || len(keys) == 0 {
		return "", false
	}
	if convo.IsMenuDigitKeys(keys) {
		return keys[0], true
	}
	if keysHasEnter(keys) {
		return "enter", true
	}
	if len(keys) == 1 && (keys[0] == "esc" || keys[0] == "Escape") {
		return "esc", true
	}
	return "", false
}

// verifiedChoiceLabelFromScreen extracts the server-verified option label from
// the parsed on-screen menu for choiceKey, ensuring client-supplied text cannot
// forge arbitrary receipt labels or sneak free-text content into receipts.
func verifiedChoiceLabelFromScreen(agentKind, screenText, choiceKey, verifiedTarget string) string {
	if choiceKey == "esc" {
		return "Cancel"
	}
	menu, ok := convo.ParseChoiceMenuFor(agentKind, screenText)
	if !ok || menu == nil || len(menu.Options) == 0 {
		return ""
	}
	if len(choiceKey) == 1 && choiceKey[0] >= '1' && choiceKey[0] <= '9' {
		wantNum := int(choiceKey[0] - '0')
		for _, o := range menu.Options {
			if o.Number == wantNum && strings.TrimSpace(o.Label) != "" {
				return strings.TrimSpace(o.Label)
			}
		}
		if wantNum >= 1 && wantNum <= len(menu.Options) && strings.TrimSpace(menu.Options[wantNum-1].Label) != "" {
			return strings.TrimSpace(menu.Options[wantNum-1].Label)
		}
		return ""
	}
	wantNorm := strings.ToLower(normalizeSpace(verifiedTarget))
	if wantNorm != "" {
		for _, o := range menu.Options {
			if strings.ToLower(normalizeSpace(o.Target)) == wantNorm || strings.ToLower(normalizeSpace(o.Label)) == wantNorm {
				if lbl := strings.TrimSpace(o.Label); lbl != "" {
					return lbl
				}
			}
		}
	}
	for _, o := range menu.Options {
		if o.Selected && strings.TrimSpace(o.Label) != "" {
			return strings.TrimSpace(o.Label)
		}
	}
	return ""
}

// canConfirmApprovalFromLog reports whether req has the exact call/tool ID
// required to verify an approval result in the agent's session log.
func canConfirmApprovalFromLog(req logReceiptConfirmReq) bool {
	instID := strings.TrimSpace(req.origInstID)
	if instID == "" || strings.HasPrefix(instID, "herdr-ambiguous:") {
		return false
	}
	if _, isSub := convo.ParseReleasedSubagentInstanceID(instID); isSub {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(req.agentKind)) {
	case "claude", "codex":
		return true
	default:
		return false
	}
}

// startLogApprovalConfirm launches background post-reply verification against
// the agent's session log ONLY when an exact call_id / tool_use_id is bound.
// If no hard log evidence is available or no result appears within the window,
// it exits silently without writing a receipt or emitting any error status.
func (s *Server) startLogApprovalConfirm(req logReceiptConfirmReq) {
	if !s.approvalReceiptsOn() || req.sess == nil || req.choiceLabel == "" || s.closed.Load() {
		return
	}
	if !canConfirmApprovalFromLog(req) {
		return
	}
	req.agentKind = strings.ToLower(strings.TrimSpace(req.agentKind))
	req.origInstID = strings.TrimSpace(req.origInstID)
	s.receiptVerifyWg.Add(1)
	go func() {
		defer s.receiptVerifyWg.Done()
		s.runLogApprovalConfirm(req)
	}()
}

func (s *Server) runLogApprovalConfirm(req logReceiptConfirmReq) {
	receiptConfirmMu.RLock()
	delays := append([]time.Duration(nil), receiptConfirmDelays...)
	readHook := receiptLogConfirmHook
	receiptConfirmMu.RUnlock()

	if len(delays) == 0 {
		return
	}

	sleepWait := func(d time.Duration) bool {
		if d <= 0 {
			return true
		}
		tm := time.NewTimer(d)
		defer tm.Stop()
		select {
		case <-tm.C:
			return !s.closed.Load() && req.sess.State() == term.StateRunning
		case <-req.sess.Finished():
			return false
		}
	}

	for _, waitDur := range delays {
		if !sleepWait(waitDur) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		var answered bool
		if readHook != nil {
			answered = readHook(ctx, req)
		} else {
			answered = s.checkLogCallAnswered(ctx, req)
		}
		cancel()
		if !answered {
			continue
		}
		rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _, _ = s.recordApprovalReceipt(rctx, req.actorID, req.actorUsername, nil, req.sess, store.ApprovalReceipt{
			Pane:         req.pane,
			AgentSession: req.agentSession,
			InstanceID:   req.origInstID,
			ToolName:     req.toolName,
			Command:      req.command,
			ChoiceKey:    req.choiceKey,
			ChoiceLabel:  req.choiceLabel,
		}, "approval.confirmed")
		rcancel()
		return
	}
}

// checkLogCallAnswered checks strictly for a recorded tool/call result matching
// req.origInstID in the session log:
//   - Claude: a complete JSONL user message with content block type=="tool_result"
//     and exact tool_use_id==origInstID (never raw byte search).
//   - Codex: a complete JSONL response_item with type=="function_call_output"
//     (or "custom_tool_call_output") and exact call_id==origInstID (never
//     turn_aborted, task_complete, thread_rolled_back, or item_completed).
//
// It never inspects terminal screen text.
func (s *Server) checkLogCallAnswered(ctx context.Context, req logReceiptConfirmReq) bool {
	if req.sess == nil || req.sess.State() != term.StateRunning || req.sess.Client() == nil {
		return false
	}
	switch req.agentKind {
	case "claude":
		if strings.TrimSpace(req.logPath) == "" {
			return false
		}
		raw, ok := s.readClaudeInstanceLogTail(ctx, req.sess, req.logPath)
		if !ok {
			return false
		}
		return convo.ContainsStrictToolResult(raw, req.origInstID)
	case "codex":
		logPath := strings.TrimSpace(req.logPath)
		if logPath == "" && req.isHerdr {
			logPath = s.codexLogPathForHerdrPane(ctx, req.sess, req.socket, req.pane)
		}
		if logPath == "" {
			codexInstanceLogMu.RLock()
			hasHook := codexInstanceLogHook != nil
			codexInstanceLogMu.RUnlock()
			if !hasHook {
				return false
			}
		}
		raw, ok := s.readCodexInstanceLogTail(ctx, req.sess, req.pane, logPath)
		if !ok {
			return false
		}
		return convo.HasStrictCodexCallOutput(raw, req.origInstID)
	default:
		return false
	}
}

// GET /api/sessions/{id}/approval-receipts?pane=...&agent_session=...
// Returns recent server-verified approval receipts strictly for this Corral
// session. Accessible only to the session owner or a user explicitly granted
// read-only share access to this session.
func (s *Server) apiListApprovalReceipts(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := r.PathValue("id")
	sess, err := s.terms.Get(u.ID, id)
	if err != nil {
		sess, err = s.terms.GetShared(u.ID, id)
		if err != nil {
			writeError(w, http.StatusNotFound, "not_found", "no such session")
			return
		}
	}
	pane := strings.TrimSpace(r.URL.Query().Get("pane"))
	agentSession := strings.TrimSpace(r.URL.Query().Get("agent_session"))
	if len(pane) > 128 || len(agentSession) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid query parameter")
		return
	}
	if pane != "" && !validSessionPane(sess.CurrentPersistence(), pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid pane")
		return
	}
	if !s.approvalReceiptsOn() {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"receipts": []store.ApprovalReceipt{}})
		return
	}
	list, err := s.store.ListApprovalReceipts(r.Context(), sess.ID, pane, agentSession, 30)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to load approval receipts")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"receipts": list})
}
