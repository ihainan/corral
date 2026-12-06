package web

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// A. Online sessions (metadata only; never returns terminal content, titles,
// screen previews, or herdr/agent state).

type adminSessionView struct {
	ID               string `json:"id"`
	UserID           int64  `json:"user_id"`
	Username         string `json:"username"`
	UserDisplayName  string `json:"user_display_name"`
	UserAvatarAt     int64  `json:"user_avatar_at,omitempty"`
	HostName         string `json:"host_name"`
	Persistence      string `json:"persistence"` // "none", "tmux", "herdr"
	MuxSession       string `json:"mux_session,omitempty"`
	State            string `json:"state"` // "running" or "reconnecting"
	ReconnectAttempt int    `json:"reconnect_attempt,omitempty"`
	CreatedAt        int64  `json:"created_at"`
	LastActivityAt   int64  `json:"last_activity_at"`
}

func (s *Server) apiAdminListSessions(w http.ResponseWriter, r *http.Request) {
	active := s.terms.ActiveAll()
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	byID := make(map[int64]*store.User, len(users))
	for _, u := range users {
		byID[u.ID] = u
	}
	out := make([]adminSessionView, 0, len(active))
	for _, sess := range active {
		persistence, muxName := sess.MuxSnapshot()
		if persistence == "" {
			persistence = store.PersistNone
		}
		if persistence == store.PersistNone {
			muxName = ""
		}
		ev := sess.StateEvent()
		v := adminSessionView{
			ID:               sess.ID,
			UserID:           sess.OwnerID,
			HostName:         sess.HostName,
			Persistence:      persistence,
			MuxSession:       muxName,
			State:            ev.State,
			ReconnectAttempt: ev.Attempt,
			CreatedAt:        sess.Created.Unix(),
			LastActivityAt:   sess.LastActivityAt(),
		}
		if u := byID[sess.OwnerID]; u != nil {
			v.Username = u.Username
			v.UserDisplayName = u.DisplayName
			v.UserAvatarAt = u.AvatarAt
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiAdminEndSession(w http.ResponseWriter, r *http.Request) {
	if _, err := s.auth.CheckLogin(r.Context(), loginHash(r)); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	id := r.PathValue("id")
	sess, err := s.terms.GetAny(id)
	if err != nil || !term.IsActiveState(sess.State()) {
		writeError(w, http.StatusNotFound, "not_found", "no such online session")
		return
	}
	ownerName := ""
	if u, err := s.store.UserByID(r.Context(), sess.OwnerID); err == nil {
		ownerName = u.Username
	}
	if sess.State() == term.StateReconnecting {
		persistence, muxName := sess.MuxSnapshot()
		if persistence == "" {
			persistence = store.PersistNone
		}
		sess.Close(term.ReasonAdminEnded)
		detail := map[string]any{
			"kind":           persistence,
			"result":         "local_closed",
			"remote_stopped": false,
			"state":          term.StateReconnecting,
			"owner":          ownerName,
			"owner_id":       sess.OwnerID,
		}
		if muxName != "" {
			detail["name"] = muxName
		}
		s.audit(r, "session.admin_end", sess.ID, detail)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"status":         "local_closed",
			"remote_stopped": false,
			"persistence":    persistence,
		})
		return
	}
	s.endSession(w, r, sess, endSessionOpts{
		auditAction: "session.admin_end",
		extraAudit: map[string]any{
			"owner":    ownerName,
			"owner_id": sess.OwnerID,
		},
		closeReason: term.ReasonAdminEnded,
		// Keep the closed session lingering in Manager so returning tabs see
		// ReasonAdminEnded ("ended by administrator"), while live lists filter
		// strictly on active states.
		closeLocal: func() { sess.Close(term.ReasonAdminEnded) },
	})
}

// B. Invite management (never returns raw tokens or token hashes).

type adminInviteView struct {
	ID                   string `json:"id"`
	Role                 string `json:"role"`
	Note                 string `json:"note"`
	CreatedBy            int64  `json:"created_by"`
	CreatedByUsername    string `json:"created_by_username"`
	CreatedByDisplayName string `json:"created_by_display_name"`
	CreatedAt            int64  `json:"created_at"`
	ExpiresAt            int64  `json:"expires_at"`
	UsedAt               int64  `json:"used_at,omitempty"`
	UsedByUsername       string `json:"used_by_username,omitempty"`
	RevokedAt            int64  `json:"revoked_at,omitempty"`
	Status               string `json:"status"` // "unused", "used", "expired", "revoked"
}

func inviteStatus(inv *store.Invite, now int64) string {
	switch {
	case inv.UsedAt > 0:
		return "used"
	case inv.RevokedAt > 0:
		return "revoked"
	case inv.ExpiresAt <= now:
		return "expired"
	default:
		return "unused"
	}
}

// adminInvitesMaxRows caps GET /api/admin/invites so historical invite growth
// never yields unbounded payloads; tests may override it.
var adminInvitesMaxRows = 500

func (s *Server) apiAdminListInvites(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	switch status {
	case "", "unused", "used", "expired", "revoked":
	default:
		writeError(w, http.StatusBadRequest, "invalid", "unknown invite status")
		return
	}
	capLimit := adminInvitesMaxRows
	if capLimit <= 0 || capLimit > 500 {
		capLimit = 500
	}
	limit := capLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "invalid", "invalid limit")
			return
		}
		if n < limit {
			limit = n
		}
	}
	invs, err := s.store.ListInvites(r.Context(), store.InviteQuery{Status: status, Limit: limit})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	now := s.store.Now().Unix()
	out := make([]adminInviteView, 0, len(invs))
	for _, inv := range invs {
		out = append(out, adminInviteView{
			ID:                   inv.ID,
			Role:                 inv.Role,
			Note:                 inv.Note,
			CreatedBy:            inv.CreatedBy,
			CreatedByUsername:    inv.CreatedByUsername,
			CreatedByDisplayName: inv.CreatedByDisplayName,
			CreatedAt:            inv.CreatedAt,
			ExpiresAt:            inv.ExpiresAt,
			UsedAt:               inv.UsedAt,
			UsedByUsername:       inv.UsedByUsername,
			RevokedAt:            inv.RevokedAt,
			Status:               inviteStatus(inv, now),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiAdminRevokeInvite(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusNotFound, "not_found", "no such invite")
		return
	}
	inv, err := s.store.RevokeInvite(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", "no such invite")
		case errors.Is(err, store.ErrInviteNotActive):
			writeError(w, http.StatusConflict, "invite_not_active", "this invite is already used, expired or revoked")
		default:
			s.internalError(w, r, err)
		}
		return
	}
	if s.afterRevokeInvite != nil {
		s.afterRevokeInvite()
	}
	s.audit(r, "invite.revoke", inv.Role, map[string]any{"invite": inv.ID, "note": inv.Note})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked_at": inv.RevokedAt})
}

// C. Sign out all devices (revokes all browser logins without disabling the
// account or closing running terminal sessions).

func (s *Server) apiAdminLogoutUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such user")
		return
	}
	target, err := s.store.UserByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such user")
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	s.loginRevokeMu.Lock()
	revoked, err := s.auth.LogoutAll(ctx, target.ID)
	var pendingReconnects []*reconnectEntry
	if err == nil {
		pendingReconnects = s.detachReconnectsNoLogin(target.ID)
	}
	s.loginRevokeMu.Unlock()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	// Disconnect active browser WebSockets, pending connects, login-bound
	// forward accesses, push subscriptions, and host reconnect loops — without
	// closing running terminal sessions in s.terms so the user can reattach
	// after signing in.
	s.closeSockets(target.ID, "")
	for _, e := range pendingReconnects {
		s.failReconnectEntry(e, nil, nil, "signed out", ReconnectReasonNoLogin)
	}
	s.endForwardOtherLogins(target.ID, "")
	if s.notifier != nil {
		s.notifier.Revoke(target.ID)
	}
	self := target.ID == currentUser(r).ID
	if self {
		s.clearSessionCookie(w)
	}
	s.audit(r.WithContext(ctx), "user.logout_all", target.Username, map[string]any{
		"sessions_revoked": revoked,
		"self":             self,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"revoked": revoked,
		"self":    self,
	})
}

// D. Audit log CSV export.

// auditExportMaxRows caps a single CSV export so unbounded queries cannot
// exhaust memory or bandwidth; tests may override it.
var auditExportMaxRows = 100_000

// csvSafeCell neutralizes spreadsheet formula injection (OWASP CSV injection)
// by prefixing a single quote when a cell starts with =, +, -, @, tab, or CR
// (including after leading spaces/tabs).
func csvSafeCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	trimmed := strings.TrimLeft(s, " \t")
	if trimmed != "" {
		switch trimmed[0] {
		case '=', '+', '-', '@':
			return "'" + s
		}
	}
	return s
}

func (s *Server) apiAdminAuditExport(w http.ResponseWriter, r *http.Request) {
	q, ok := s.parseAuditQuery(r, false)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid", "unknown kind")
		return
	}
	if !s.auditExportBusy.CompareAndSwap(false, true) {
		writeError(w, http.StatusConflict, "export_busy", "another audit export is already in progress")
		return
	}
	defer s.auditExportBusy.Store(false)

	limit := auditExportMaxRows
	if limit <= 0 {
		limit = 100_000
	}
	// Stream keyset-paged batches straight into a CSV buffer (closing SQLite rows
	// after each batch) so we never retain the full []*AuditEntry slice in memory
	// and never hold the single SQLite connection while writing to the network.
	var buf bytes.Buffer
	// UTF-8 BOM so Excel opens non-ASCII text (e.g. Chinese) cleanly.
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(&buf)
	_ = cw.Write([]string{"id", "time", "user_id", "username", "action", "target", "ip", "detail"})
	rowCount, truncated, err := s.store.VisitAuditBatches(r.Context(), q, limit, func(batch []*store.AuditEntry) error {
		for _, e := range batch {
			uid := ""
			if e.UserID != nil {
				uid = strconv.FormatInt(*e.UserID, 10)
			}
			if err := cw.Write([]string{
				strconv.FormatInt(e.ID, 10),
				time.Unix(e.TS, 0).UTC().Format(time.RFC3339),
				uid,
				csvSafeCell(e.Username),
				csvSafeCell(e.Action),
				csvSafeCell(e.Target),
				csvSafeCell(e.IP),
				csvSafeCell(string(e.Detail)),
			}); err != nil {
				return err
			}
		}
		cw.Flush()
		return cw.Error()
	})
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		s.internalError(w, r, err)
		return
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		s.internalError(w, r, err)
		return
	}
	detail := map[string]any{
		"rows":      rowCount,
		"truncated": truncated,
	}
	if q.UserID != nil {
		detail["user_id"] = *q.UserID
	}
	if k := r.URL.Query().Get("kind"); k != "" {
		detail["kind"] = k
	}
	if q.From > 0 {
		detail["from"] = q.From
	}
	if q.To > 0 {
		detail["to"] = q.To
	}
	// Record the export right after the snapshot is encoded (before writing to a
	// potentially stalled client); s.audit detaches cancellation internally.
	s.audit(r, "admin.audit_export", "", detail)

	filename := "corral-audit-" + time.Now().UTC().Format("2006-01-02") + ".csv"
	h := w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Corral-Audit-Limit", strconv.Itoa(limit))
	h.Set("X-Corral-Audit-Truncated", strconv.FormatBool(truncated))
	w.WriteHeader(http.StatusOK)
	if n, err := w.Write(buf.Bytes()); err != nil {
		s.log.Error("audit export write failed", "bytes", n, "rows", rowCount, "err", err)
	}
}
