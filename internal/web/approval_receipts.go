package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// approvalServerKey returns a canonical remote-target key independent of
// per-user host row IDs so two Corral users attached to the same remote host
// and herdr/tmux server share approval receipts on the same pane.
func (s *Server) approvalServerKey(ctx context.Context, sess *term.Session) string {
	if s == nil || sess == nil {
		return ""
	}
	pers, muxName := sess.MuxSnapshot()
	mux := ""
	switch pers {
	case store.PersistHerdr:
		mux = strings.TrimSpace(s.herdrSocks.get(sess.ID))
		if mux == "" {
			mux = strings.TrimSpace(sess.CurrentHerdrSession())
		}
	case store.PersistTmux:
		_, sock := sess.CurrentTmuxServerIdentity()
		if sock != "" {
			mux = sock
		} else {
			mux = strings.TrimSpace(sess.CurrentTmuxSession())
		}
	default:
		mux = strings.TrimSpace(muxName)
	}
	if s.store != nil && sess.OwnerID > 0 && sess.HostID > 0 {
		if h, err := s.store.Host(ctx, sess.OwnerID, sess.HostID); err == nil && h != nil {
			return fmt.Sprintf("%s@%s:%d|%s|%s",
				strings.TrimSpace(h.Username),
				strings.ToLower(strings.TrimSpace(h.Address)),
				h.Port,
				pers,
				mux,
			)
		}
	}
	return fmt.Sprintf("host:%d|%s|%s", sess.HostID, pers, mux)
}

// approvalReceiptViewers returns all user IDs that should receive a live
// approval_receipt event for (sess, serverKey): the session owner, any
// read-only share watchers, and owners of other running sessions connected to
// the same canonical remote serverKey.
func (s *Server) approvalReceiptViewers(ctx context.Context, sess *term.Session, serverKey string) []int64 {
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
		add(uid)
	}
	if serverKey != "" && s.terms != nil {
		for _, other := range s.terms.RunningAll() {
			if other == nil || other.ID == sess.ID {
				continue
			}
			if _, ok := seen[other.OwnerID]; ok {
				continue
			}
			if s.approvalServerKey(ctx, other) == serverKey {
				add(other.OwnerID)
			}
		}
	}
	return out
}

// recordApprovalReceipt persists a confirmed approval receipt, appends a
// metadata-only audit log entry, retracts any active waiting push/in-page
// alert for the pane across devices, and broadcasts the receipt over
// /api/events/ws to concurrent viewers.
func (s *Server) recordApprovalReceipt(
	ctx context.Context,
	r *http.Request,
	sess *term.Session,
	receipt store.ApprovalReceipt,
	auditAction string,
) (store.ApprovalReceipt, error) {
	if s == nil || sess == nil {
		return store.ApprovalReceipt{}, fmt.Errorf("missing session")
	}
	if u := currentUser(r); u != nil {
		if receipt.UserID == 0 {
			receipt.UserID = u.ID
		}
		if strings.TrimSpace(receipt.Username) == "" {
			receipt.Username = u.Username
		}
	}
	if strings.TrimSpace(receipt.Username) == "" && receipt.UserID > 0 && s.store != nil {
		if u, err := s.store.UserByID(ctx, receipt.UserID); err == nil && u != nil {
			receipt.Username = u.Username
		}
	}
	receipt.SessionID = sess.ID
	receipt.HostID = sess.HostID
	if strings.TrimSpace(receipt.ServerKey) == "" {
		receipt.ServerKey = s.approvalServerKey(ctx, sess)
	}
	receipt.ChoiceLabel = clipWords(maskSecrets(normalizeSpace(receipt.ChoiceLabel)), 160)
	if receipt.Command != "" {
		receipt.Command = clipWords(maskSecrets(normalizeSpace(receipt.Command)), 200)
	}
	if receipt.CreatedAt <= 0 {
		receipt.CreatedAt = time.Now().UnixMilli()
	}

	saved := receipt
	if s.store != nil {
		var err error
		saved, err = s.store.CreateApprovalReceipt(ctx, receipt)
		if err != nil {
			return store.ApprovalReceipt{}, err
		}
	}

	if auditAction != "" && r != nil {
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
		s.audit(r.WithContext(actx), auditAction, sess.HostName, detail)
		acancel()
	}

	// Retract any active wait alert for this pane across all of the owner's
	// devices immediately once the approval is confirmed (B4).
	if saved.Pane != "" {
		s.retractPaneWaitAlert(sess, saved.Pane)
	}

	// Push to all connected tabs of all viewers (including multi-user peers
	// attached to the same remote server_key) over /api/events/ws (C4).
	if s.events != nil {
		viewers := s.approvalReceiptViewers(ctx, sess, saved.ServerKey)
		s.events.BroadcastApprovalReceipt(viewers, saved)
	}

	return saved, nil
}

// retractPaneWaitAlert sends a quiet "handled" replacement for any still-open
// waitAlert on (sess, pane) so other devices clear the notification immediately.
func (s *Server) retractPaneWaitAlert(sess *term.Session, pane string) {
	if s == nil || sess == nil || pane == "" {
		return
	}
	tag := s.paneAlertTag(sess, pane)
	al := s.waitAlerts.end(tag)
	if al == nil {
		return
	}
	tEn, tZh, bEn, bZh := alertText(alertHandled, al.subagent, al.taskEn, al.taskZh, "", "", al.ctxEn, al.ctxZh)
	note := notify.Note{
		Title: tEn, TitleZh: tZh, Body: bEn, BodyZh: bZh,
		URL:     agentAddress(sess.ID, pane),
		Tag:     tag,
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

// GET /api/sessions/{id}/approval-receipts?pane=...&agent_session=...
// Returns recent confirmed approval receipts for this pane (including receipts
// recorded by other Corral users connected to the same remote server pane).
func (s *Server) apiListApprovalReceipts(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	pane := strings.TrimSpace(r.URL.Query().Get("pane"))
	agentSession := strings.TrimSpace(r.URL.Query().Get("agent_session"))
	if len(pane) > 128 || len(agentSession) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid query parameter")
		return
	}
	serverKey := s.approvalServerKey(r.Context(), sess)
	list, err := s.store.ListApprovalReceipts(r.Context(), sess.ID, serverKey, pane, agentSession, 30)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to load approval receipts")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"receipts": list})
}

// POST /api/sessions/{id}/approval-receipts
// Records a screen-confirmed approval receipt after Corral sent the keypress
// and verified on a subsequent screen read that the approval prompt disappeared.
func (s *Server) apiCreateApprovalReceipt(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var b struct {
		Pane         string `json:"pane"`
		AgentSession string `json:"agent_session"`
		InstanceID   string `json:"instance_id"`
		ToolName     string `json:"tool_name"`
		Command      string `json:"command"`
		ChoiceKey    string `json:"choice_key"`
		ChoiceLabel  string `json:"choice_label"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	b.Pane = strings.TrimSpace(b.Pane)
	b.ChoiceLabel = strings.TrimSpace(b.ChoiceLabel)
	if b.ChoiceLabel == "" || len(b.ChoiceLabel) > 256 || len(b.Pane) > 128 || len(b.AgentSession) > 128 || len(b.InstanceID) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "choice_label is required")
		return
	}
	saved, err := s.recordApprovalReceipt(r.Context(), r, sess, store.ApprovalReceipt{
		Pane:         b.Pane,
		AgentSession: strings.TrimSpace(b.AgentSession),
		InstanceID:   strings.TrimSpace(b.InstanceID),
		ToolName:     strings.TrimSpace(b.ToolName),
		Command:      b.Command,
		ChoiceKey:    strings.TrimSpace(b.ChoiceKey),
		ChoiceLabel:  b.ChoiceLabel,
	}, "approval.confirmed")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to save approval receipt")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"receipt": saved})
}
