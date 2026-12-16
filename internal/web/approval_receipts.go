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
// confirmation (overrideable in unit tests). Only hard post-cursor log evidence
// (verbatim tool_result matching tool_use_id for Claude, or terminal
// function_call_output / custom_tool_call_output / chained wait output matching
// call_id for Codex) may confirm a receipt; screen scraping is never used.
var (
	receiptConfirmMu      sync.RWMutex
	receiptConfirmDelays  = []time.Duration{250 * time.Millisecond, 400 * time.Millisecond, 600 * time.Millisecond, 900 * time.Millisecond, 1200 * time.Millisecond, 1650 * time.Millisecond, 2500 * time.Millisecond, 4000 * time.Millisecond}
	receiptLogConfirmHook func(ctx context.Context, req logReceiptConfirmReq) convo.LogCallOutcome
)

// logReceiptCursor captures the pre-submit log tail baseline so post-submit
// verification only accepts complete terminal records written strictly AFTER
// keys were sent (while preserving prefix metadata such as Codex cellID links).
type logReceiptCursor struct {
	captured     bool
	baselineTail []byte
}

type logReceiptConfirmReq struct {
	sess            *term.Session
	socket          string // herdr socket when herdr persistence, else tmux socket
	pane            string
	agentKind       string
	agentSession    string
	logPath         string
	origInstID      string // verbatim call_id / tool_use_id (never trimmed or truncated)
	toolName        string
	command         string
	choiceKey       string
	choiceLabel     string // web-clicked option label used ONLY to infer intendedVerdict
	intendedVerdict string // "allowed" | "denied" | "answered" | ""
	cursor          logReceiptCursor
	actorID         int64
	actorUsername   string
	isHerdr         bool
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
// broadcast, and listing are enabled. Defaults to false.
func (s *Server) approvalReceiptsOn() bool {
	return s != nil && s.approvalReceiptsEnabled
}

// screenMatchV2On reports whether v2 call-ID binding and strict screen
// readiness gating are enabled. Defaults to false.
func (s *Server) screenMatchV2On() bool {
	return s != nil && s.screenMatchV2Enabled
}

// receiptLabelForVerdict maps a canonical log/RPC verdict to its standard
// receipt display label.
func receiptLabelForVerdict(verdict string) string {
	switch verdict {
	case store.ReceiptVerdictAllowed:
		return "Allowed"
	case store.ReceiptVerdictDenied:
		return "Denied"
	case store.ReceiptVerdictAnswered:
		return "Answered"
	default:
		return ""
	}
}

// inferIntendedReceiptVerdict derives the intended canonical verdict from the
// web UI click so post-submit log confirmation can verify whether the web
// submission was actually the one that took effect before attributing an actor.
func inferIntendedReceiptVerdict(agentKind, toolName, choiceKey, choiceLabel string) string {
	if choiceKey == "esc" {
		return store.ReceiptVerdictDenied
	}
	low := strings.ToLower(strings.TrimSpace(choiceLabel))
	if low != "" {
		if low == "cancel" || low == "no" || strings.HasPrefix(low, "no,") || strings.HasPrefix(low, "no ") ||
			low == "deny" || strings.HasPrefix(low, "deny ") ||
			low == "reject" || strings.HasPrefix(low, "reject ") ||
			low == "decline" || strings.HasPrefix(low, "don't allow") || strings.HasPrefix(low, "do not allow") {
			return store.ReceiptVerdictDenied
		}
	}
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "askuserquestion", "request_user_input", "question":
		return store.ReceiptVerdictAnswered
	}
	if low != "" {
		if low == "yes" || strings.HasPrefix(low, "yes,") || strings.HasPrefix(low, "yes ") ||
			low == "allow" || strings.HasPrefix(low, "allow ") ||
			low == "always allow" || strings.HasPrefix(low, "always allow") ||
			low == "approve" || strings.HasPrefix(low, "approve ") ||
			low == "proceed" || strings.HasPrefix(low, "proceed ") ||
			low == "accept" || strings.HasPrefix(low, "accept ") ||
			low == "allowed" {
			return store.ReceiptVerdictAllowed
		}
		if low == "answered" || low == "submit" {
			return store.ReceiptVerdictAnswered
		}
	}
	return ""
}

// captureLogReceiptCursor snapshots the pre-submit log tail right before reply
// keys are sent. It is ONLY called when approvalReceiptsOn() is true, keeping
// default-off behavior identical to main with zero extra SSH reads.
func (s *Server) captureLogReceiptCursor(ctx context.Context, sess *term.Session, socket, pane, agentKind, logPath string, isHerdr bool) logReceiptCursor {
	if !s.approvalReceiptsOn() || sess == nil || sess.State() != term.StateRunning {
		return logReceiptCursor{}
	}
	kind := strings.ToLower(strings.TrimSpace(agentKind))
	switch kind {
	case "claude":
		if strings.TrimSpace(logPath) == "" || sess.Client() == nil {
			return logReceiptCursor{}
		}
		raw, ok := s.readClaudeInstanceLogTail(ctx, sess, logPath)
		if !ok {
			return logReceiptCursor{}
		}
		return logReceiptCursor{captured: true, baselineTail: append([]byte(nil), raw...)}
	case "codex":
		lp := strings.TrimSpace(logPath)
		if lp == "" && isHerdr {
			lp = s.codexLogPathForHerdrPane(ctx, sess, socket, pane)
		}
		codexInstanceLogMu.RLock()
		hasHook := codexInstanceLogHook != nil
		codexInstanceLogMu.RUnlock()
		if lp == "" && !hasHook {
			return logReceiptCursor{}
		}
		if !hasHook && sess.Client() == nil {
			return logReceiptCursor{}
		}
		raw, ok := s.readCodexInstanceLogTail(ctx, sess, pane, lp)
		if !ok {
			return logReceiptCursor{}
		}
		return logReceiptCursor{captured: true, baselineTail: append([]byte(nil), raw...)}
	default:
		return logReceiptCursor{}
	}
}

// recordApprovalReceipt persists a server-verified v2 approval receipt
// atomically. Requires non-empty agent_session, verbatim instance_id, and valid
// evidence_source ('log_result' or 'rpc'). Audit logging, alert retraction, and
// WS broadcast occur ONLY when this call actually inserted the row
// (inserted == true), preventing duplicate audit attribution on concurrent
// retries. When actor_source is 'external' or 'unknown', web actor attribution
// is cleared so an external/terminal action is never misattributed.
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
	receipt.AgentSession = strings.TrimSpace(receipt.AgentSession)
	if receipt.AgentSession == "" || receipt.InstanceID == "" {
		return store.ApprovalReceipt{}, false, nil
	}
	if receipt.EvidenceSource != store.ReceiptEvidenceLogResult && receipt.EvidenceSource != store.ReceiptEvidenceRPC {
		return store.ApprovalReceipt{}, false, nil
	}
	unattributed := receipt.ActorSource == store.ReceiptActorExternal || receipt.ActorSource == store.ReceiptActorUnknown
	if unattributed {
		actorID = 0
		actorUsername = ""
		auditAction = ""
	} else {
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
	}
	receipt.SessionID = sess.ID
	receipt.OwnerID = sess.OwnerID
	receipt.HostID = sess.HostID
	receipt.UserID = actorID
	receipt.Username = strings.TrimSpace(actorUsername)
	if lbl := receiptLabelForVerdict(receipt.Verdict); lbl != "" {
		receipt.ChoiceLabel = lbl
	}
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
			"session":         sess.ID,
			"pane":            saved.Pane,
			"agent_session":   saved.AgentSession,
			"choice":          saved.ChoiceLabel,
			"confirmed":       true,
			"evidence_source": saved.EvidenceSource,
		}
		if saved.Verdict != "" {
			detail["verdict"] = saved.Verdict
		}
		if saved.ActorSource != "" {
			detail["actor_source"] = saved.ActorSource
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

	// Retract ONLY the alert matching this session + pane + agent_session + verbatim instance.
	if saved.Pane != "" {
		s.retractPaneWaitAlertForInstance(sess, saved.Pane, saved.AgentSession, saved.InstanceID)
	}

	// Broadcast strictly to authorized viewers of THIS Corral session.
	if s.events != nil {
		viewers := s.approvalReceiptViewers(sess)
		s.events.BroadcastApprovalReceipt(viewers, saved)
	}

	return saved, true, nil
}

// retractPaneWaitAlertForInstance sends a quiet "handled" replacement ONLY if
// the currently active waitAlert on (sess, pane) belongs to this session,
// matches agentSession (when set on the alert), and BOTH sides carry a matching
// non-empty verbatim instance ID.
func (s *Server) retractPaneWaitAlertForInstance(sess *term.Session, pane, agentSession, instanceID string) {
	if s == nil || sess == nil || pane == "" {
		return
	}
	tag := s.paneAlertTag(sess, pane)
	al := s.waitAlerts.endIfMatch(tag, sess.ID, agentSession, instanceID)
	if al == nil {
		return
	}
	s.sendHandledReplacement(al, agentAddressForSession(sess, pane))
}

func (s *Server) sendHandledReplacement(al *waitAlert, addr string) {
	if s == nil || al == nil {
		return
	}
	if addr == "" {
		addr = agentAddressForAlert(al)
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
// the parsed on-screen menu for choiceKey, used solely to infer intendedVerdict
// for actor attribution (never written as the receipt verdict itself).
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

// canConfirmApprovalFromLog reports whether req has the verbatim call/tool ID
// and non-empty agent_session required to verify a final approval result in
// the agent's session log.
func canConfirmApprovalFromLog(req logReceiptConfirmReq) bool {
	if req.origInstID == "" || strings.TrimSpace(req.agentSession) == "" {
		return false
	}
	if strings.HasPrefix(req.origInstID, "herdr-ambiguous:") {
		return false
	}
	if _, isSub := convo.ParseReleasedSubagentInstanceID(req.origInstID); isSub {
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
// the agent's session log ONLY when an exact verbatim call_id / tool_use_id
// and agent_session are bound. If no hard post-cursor final log result appears
// within the window (or the turn aborts / process exits), it exits silently
// without writing a receipt or emitting any error status.
func (s *Server) startLogApprovalConfirm(req logReceiptConfirmReq) {
	if !s.approvalReceiptsOn() || req.sess == nil || s.closed.Load() {
		return
	}
	if !canConfirmApprovalFromLog(req) {
		return
	}
	req.agentKind = strings.ToLower(strings.TrimSpace(req.agentKind))
	req.agentSession = strings.TrimSpace(req.agentSession)
	// Preserve req.origInstID verbatim (do NOT TrimSpace or truncate).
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
			return !s.closed.Load() && req.sess.State() == term.StateRunning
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

	intended := req.intendedVerdict
	if intended == "" {
		intended = inferIntendedReceiptVerdict(req.agentKind, req.toolName, req.choiceKey, req.choiceLabel)
	}

	for _, waitDur := range delays {
		if !sleepWait(waitDur) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		var outcome convo.LogCallOutcome
		if readHook != nil {
			outcome = readHook(ctx, req)
		} else {
			outcome = s.checkLogCallOutcome(ctx, req)
		}
		cancel()
		if outcome.Aborted && !outcome.Resolved {
			// Turn aborted / interrupted without a final tool result: stop
			// polling immediately and never fabricate a receipt.
			return
		}
		if !outcome.Resolved {
			continue
		}
		verdict := string(outcome.Verdict)
		label := receiptLabelForVerdict(verdict)
		if label == "" {
			return
		}
		var actorSource string
		var actorID int64
		var actorUsername string
		var auditAction string
		switch {
		case intended != "" && intended == verdict:
			actorSource = store.ReceiptActorWebKey
			actorID = req.actorID
			actorUsername = req.actorUsername
			auditAction = "approval.confirmed"
		case intended != "" && intended != verdict:
			// Log verdict disagrees with the web choice (e.g. terminal user
			// rejected before web Allow took effect): record the factual log
			// outcome with NO web actor attribution.
			actorSource = store.ReceiptActorExternal
		default:
			actorSource = store.ReceiptActorUnknown
		}

		rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _, _ = s.recordApprovalReceipt(rctx, actorID, actorUsername, nil, req.sess, store.ApprovalReceipt{
			Pane:           req.pane,
			AgentSession:   req.agentSession,
			InstanceID:     req.origInstID,
			ToolName:       req.toolName,
			Command:        req.command,
			ChoiceKey:      req.choiceKey,
			ChoiceLabel:    label,
			EvidenceSource: store.ReceiptEvidenceLogResult,
			Verdict:        verdict,
			ActorSource:    actorSource,
		}, auditAction)
		rcancel()
		return
	}
}

// checkLogCallOutcome checks strictly for a post-cursor final tool/call result
// matching req.origInstID verbatim in the session log:
//   - Claude: a complete JSONL user message with content block type=="tool_result"
//     and verbatim tool_use_id==origInstID strictly after req.cursor.
//   - Codex: a complete JSONL terminal execution output (function_call_output,
//     custom_tool_call_output, or chained wait output; never Script running,
//     turn_aborted, task_complete, thread_rolled_back, or item_completed)
//     matching call_id==origInstID verbatim strictly after req.cursor.
//
// It never inspects terminal screen text.
func (s *Server) checkLogCallOutcome(ctx context.Context, req logReceiptConfirmReq) convo.LogCallOutcome {
	if req.sess == nil || req.sess.State() != term.StateRunning {
		return convo.LogCallOutcome{}
	}
	if !req.cursor.captured {
		return convo.LogCallOutcome{}
	}
	switch req.agentKind {
	case "claude":
		if strings.TrimSpace(req.logPath) == "" || req.sess.Client() == nil {
			return convo.LogCallOutcome{}
		}
		latest, ok := s.readClaudeInstanceLogTail(ctx, req.sess, req.logPath)
		if !ok {
			return convo.LogCallOutcome{}
		}
		fromOffset, aligned := convo.ComputePostCursorOffset(req.cursor.baselineTail, latest)
		if !aligned {
			return convo.LogCallOutcome{}
		}
		return convo.CheckClaudeToolResultAfter(latest, req.origInstID, fromOffset)
	case "codex":
		logPath := strings.TrimSpace(req.logPath)
		if logPath == "" && req.isHerdr {
			logPath = s.codexLogPathForHerdrPane(ctx, req.sess, req.socket, req.pane)
		}
		codexInstanceLogMu.RLock()
		hasHook := codexInstanceLogHook != nil
		codexInstanceLogMu.RUnlock()
		if logPath == "" && !hasHook {
			return convo.LogCallOutcome{}
		}
		if !hasHook && req.sess.Client() == nil {
			return convo.LogCallOutcome{}
		}
		latest, ok := s.readCodexInstanceLogTail(ctx, req.sess, req.pane, logPath)
		if !ok {
			return convo.LogCallOutcome{}
		}
		fromOffset, aligned := convo.ComputePostCursorOffset(req.cursor.baselineTail, latest)
		if !aligned {
			return convo.LogCallOutcome{}
		}
		return convo.CheckCodexCallOutcomeAfter(latest, req.origInstID, fromOffset)
	default:
		return convo.LogCallOutcome{}
	}
}

// GET /api/sessions/{id}/approval-receipts?pane=...&agent_session=...
// Returns recent server-verified v2 approval receipts strictly for this Corral
// session + pane + non-empty agent_session. Accessible only to the session
// owner or a user explicitly granted read-only share access to this session.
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
	if !s.approvalReceiptsOn() || agentSession == "" {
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
