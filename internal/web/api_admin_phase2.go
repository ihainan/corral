package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sort"
	"time"

	"github.com/ihainan/corral/internal/store"
)

// E. User detail (metadata only — never returns password hashes, private keys,
// TOTP secrets, recovery codes, cookies, or session tokens).

type adminUserDetailView struct {
	ID             int64                 `json:"id"`
	Username       string                `json:"username"`
	DisplayName    string                `json:"display_name"`
	Role           string                `json:"role"`
	Disabled       bool                  `json:"disabled"`
	HasPassword    bool                  `json:"has_password"`
	SSO            []*store.OIDCIdentity `json:"sso,omitempty"`
	TOTP           bool                  `json:"totp"`
	CreatedAt      int64                 `json:"created_at"`
	LastLoginAt    int64                 `json:"last_login_at,omitempty"`
	LastLoginIP    string                `json:"last_login_ip,omitempty"`
	LastSeenAt     int64                 `json:"last_seen_at,omitempty"`
	AvatarAt       int64                 `json:"avatar_at,omitempty"`
	HostCount      int                   `json:"host_count"`
	RecordingCount int                   `json:"recording_count"`
	OpenSessions   int                   `json:"open_sessions"`
	ActiveLogins   int                   `json:"active_logins"`
	ActiveTokens   int                   `json:"active_tokens"`
	OpenForwards   int                   `json:"open_forwards"`
	OpenCode       int                   `json:"open_code"`
	Sessions       []adminSessionView    `json:"sessions"`
	RecentAudit    []*store.AuditEntry   `json:"recent_audit"`
}

func (s *Server) apiAdminGetUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such user")
		return
	}
	u, err := s.store.UserByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "no such user")
			return
		}
		s.internalError(w, r, err)
		return
	}

	var sso []*store.OIDCIdentity
	if ids, err := s.store.IdentitiesOf(r.Context(), u.ID); err == nil {
		if s.oidc != nil {
			for _, item := range ids {
				if item.Issuer == s.oidc.Issuer() {
					sso = append(sso, item)
				}
			}
		} else if len(ids) > 0 {
			sso = ids
		}
	}

	lastLoginAt, lastLoginIP, err := s.store.LastLoginOf(r.Context(), u.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	seen, _ := s.store.LastSeenByUser(r.Context())

	hostCount, err := s.store.CountHosts(r.Context(), u.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	recCount, err := s.store.CountRecordings(r.Context(), u.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	activeLogins, err := s.store.CountUserLogins(r.Context(), u.ID, s.auth.LoginRule())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	activeTokens, err := s.store.CountActivePersonalAccessTokens(r.Context(), u.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	openForwards := s.countUserForwards(u.ID)
	openCode := s.countUserCode(u.ID)

	active := s.terms.ActiveAll()
	sessions := make([]adminSessionView, 0)
	for _, sess := range active {
		if sess.OwnerID != u.ID {
			continue
		}
		persistence, muxName := sess.MuxSnapshot()
		if persistence == "" {
			persistence = store.PersistNone
		}
		if persistence == store.PersistNone {
			muxName = ""
		}
		ev := sess.StateEvent()
		sessions = append(sessions, adminSessionView{
			ID:               sess.ID,
			UserID:           sess.OwnerID,
			Username:         u.Username,
			UserDisplayName:  u.DisplayName,
			UserAvatarAt:     u.AvatarAt,
			HostName:         sess.HostName,
			Persistence:      persistence,
			MuxSession:       muxName,
			State:            ev.State,
			ReconnectAttempt: ev.Attempt,
			CreatedAt:        sess.Created.Unix(),
			LastActivityAt:   sess.LastActivityAt(),
		})
	}
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].CreatedAt != sessions[j].CreatedAt {
			return sessions[i].CreatedAt > sessions[j].CreatedAt
		}
		return sessions[i].ID < sessions[j].ID
	})

	recentAudit, err := s.store.ListAudit(r.Context(), store.AuditQuery{
		UserID:      &u.ID,
		SignInAs:    u.Username,
		SignInSince: u.CreatedAt,
		Limit:       20,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	writeJSON(w, http.StatusOK, adminUserDetailView{
		ID:             u.ID,
		Username:       u.Username,
		DisplayName:    u.DisplayName,
		Role:           u.Role,
		Disabled:       u.Disabled,
		HasPassword:    u.HasPassword(),
		SSO:            sso,
		TOTP:           u.TOTP,
		CreatedAt:      u.CreatedAt,
		LastLoginAt:    lastLoginAt,
		LastLoginIP:    lastLoginIP,
		LastSeenAt:     seen[u.ID],
		AvatarAt:       u.AvatarAt,
		HostCount:      hostCount,
		RecordingCount: recCount,
		OpenSessions:   len(sessions),
		ActiveLogins:   activeLogins,
		ActiveTokens:   activeTokens,
		OpenForwards:   openForwards,
		OpenCode:       openCode,
		Sessions:       sessions,
		RecentAudit:    recentAudit,
	})
}

// F. Delete user (disabled accounts only; guarded in DB transaction against
// self-delete, enabled accounts, concurrent re-enable, and deleting the last
// active administrator).

func (s *Server) apiAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such user")
		return
	}
	actor := currentUser(r)

	summary, err := s.store.DeleteUserGuarded(r.Context(), id, actor.ID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrCannotDeleteSelf):
			writeError(w, http.StatusConflict, "cannot_delete_self", "you cannot delete your own account")
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", "no such user")
		case errors.Is(err, store.ErrUserNotDisabled):
			writeError(w, http.StatusConflict, "user_not_disabled", "disable this account before deleting it")
		case errors.Is(err, store.ErrLastAdmin):
			writeError(w, http.StatusConflict, "last_admin", "at least one active administrator must remain")
		default:
			s.internalError(w, r, err)
		}
		return
	}

	// Once committed, complete local Corral-side cleanup regardless of client
	// disconnect. No commands are sent to remote hosts: remote tmux/herdr
	// sessions are left untouched, and plain shells end naturally when their
	// SSH connections close.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()

	// Disconnect all online Corral connections (terminal, shared watch, pane,
	// events, in-flight file transfers, port forwards, VS Code) and close and
	// discard all gateway-memory terminal sessions belonging to this user.
	socketsClosed := s.closeSockets(id, "")
	s.cancelRestores(id, 0)
	s.cancelReconnects(id, 0)
	forwardsClosed := s.closeUserForwards(id)
	s.forgetUserCode(id)
	s.forgetUserHerdrInstall(id)
	s.corraldHints.forgetUser(id)
	s.invalidateNotifyPrefs(id)
	s.auth.ForgetUser(id)
	if s.notifier != nil {
		s.notifier.Revoke(id)
	}
	closedSessionIDs := s.terms.DropUser(id, "access revoked")
	connectionsDisconnected := socketsClosed + forwardsClosed + len(closedSessionIDs)

	// Collect all recording IDs (from DB snapshot + any running sessions just
	// closed) and wait briefly for any active recorder goroutine to finish
	// flushing before deleting files on disk.
	recSet := map[string]struct{}{}
	for _, rid := range summary.RecordingIDs {
		recSet[rid] = struct{}{}
	}
	for _, rid := range s.activeRecordingIDsForSessions(closedSessionIDs) {
		recSet[rid] = struct{}{}
	}
	if len(recSet) > 0 && s.rec != nil {
		s.waitRecordingsInactive(recSet, 2*time.Second)
	}
	recIDs := make([]string, 0, len(recSet))
	for rid := range recSet {
		recIDs = append(recIDs, rid)
	}
	sort.Strings(recIDs)

	const maxFailedRecordingPaths = 20
	var failedRecordingPaths []string
	var failedRecordingCount int
	for _, rid := range recIDs {
		if recordingIDRE.MatchString(rid) && s.cfg.DataDir != "" {
			p := s.recordingPath(rid)
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				s.log.Warn("failed to remove deleted user recording file", "recording", rid, "path", p, "err", err)
				failedRecordingCount++
				if len(failedRecordingPaths) < maxFailedRecordingPaths {
					failedRecordingPaths = append(failedRecordingPaths, p)
				}
			}
		}
		_ = s.store.DeleteRecording(ctx, rid)
	}

	auditDetail := map[string]any{
		"user_id":                  id,
		"username":                 summary.Username,
		"hosts_deleted":            summary.HostCount,
		"recordings_deleted":       len(summary.RecordingIDs),
		"recordings_failed":        failedRecordingCount,
		"connections_disconnected": connectionsDisconnected,
	}
	if failedRecordingCount > 0 {
		auditDetail["failed_recording_paths"] = failedRecordingPaths
		if failedRecordingCount > len(failedRecordingPaths) {
			auditDetail["failed_recording_paths_truncated"] = failedRecordingCount - len(failedRecordingPaths)
		}
	}
	s.audit(r.WithContext(ctx), "admin.user.delete", summary.Username, auditDetail)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                       true,
		"username":                 summary.Username,
		"hosts_deleted":            summary.HostCount,
		"recordings_deleted":       len(summary.RecordingIDs),
		"recordings_failed":        failedRecordingCount,
		"connections_disconnected": connectionsDisconnected,
	})
}

func (s *Server) waitRecordingsInactive(ids map[string]struct{}, maxWait time.Duration) {
	deadline := time.Now().Add(maxWait)
	for {
		active := false
		s.rec.mu.Lock()
		for id := range ids {
			if s.rec.active[id] {
				active = true
				break
			}
		}
		s.rec.mu.Unlock()
		if !active || time.Now().After(deadline) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// G. Security policy (require two-step sign-in, forbid saved host passwords,
// read-only login timeout display).

type securityPolicyView struct {
	RequireTOTP             bool                           `json:"require_totp"`
	ForbidSavedPassword     bool                           `json:"forbid_saved_password"`
	UpdatedAt               int64                          `json:"updated_at,omitempty"`
	UsersWithoutTOTP        int                            `json:"users_without_totp"`
	CurrentAdminCanRequire  bool                           `json:"current_admin_can_require_totp"`
	CurrentLoginIsSSO       bool                           `json:"current_login_is_sso"`
	LoginIdleTimeoutSeconds int64                          `json:"login_idle_timeout_seconds"`
	LoginMaxAgeSeconds      int64                          `json:"login_max_age_seconds"`
	LoginIdleTimeoutLocked  bool                           `json:"login_idle_timeout_locked"`
	LoginMaxAgeLocked       bool                           `json:"login_max_age_locked"`
	SavedPasswordImpact     *store.SavedPasswordImpact     `json:"saved_password_impact,omitempty"`
	Cleared                 *store.ClearedPasswordsSummary `json:"cleared,omitempty"`
}

func (s *Server) buildSecurityPolicyView(ctx context.Context, r *http.Request, pol *store.SecurityPolicy, cleared *store.ClearedPasswordsSummary) (*securityPolicyView, error) {
	withoutTOTP, err := s.store.CountActiveUsersWithoutTOTP(ctx)
	if err != nil {
		return nil, err
	}
	impact, err := s.store.PreviewSavedPasswordImpact(ctx)
	if err != nil {
		return nil, err
	}
	if len(impact.AffectedHosts) > 0 || len(impact.DownstreamHosts) > 0 {
		affected := make(map[[2]int64]bool, len(impact.AffectedHosts)+len(impact.DownstreamHosts))
		for _, ref := range impact.AffectedHosts {
			affected[[2]int64{ref.OwnerID, ref.HostID}] = true
		}
		for _, ref := range impact.DownstreamHosts {
			affected[[2]int64{ref.OwnerID, ref.HostID}] = true
		}
		for _, sess := range s.terms.ActiveAll() {
			if affected[[2]int64{sess.OwnerID, sess.HostID}] {
				impact.ActiveSessionCount++
			}
		}
	}
	me := currentUser(r)
	_, _, _, isSSO, _ := s.store.OIDCLoginOf(ctx, loginHash(r))
	canRequire := (me != nil && me.TOTP) || isSSO

	return &securityPolicyView{
		RequireTOTP:             pol.RequireTOTP,
		ForbidSavedPassword:     pol.ForbidSavedPassword,
		UpdatedAt:               pol.UpdatedAt,
		UsersWithoutTOTP:        withoutTOTP,
		CurrentAdminCanRequire:  canRequire,
		CurrentLoginIsSSO:       isSSO,
		LoginIdleTimeoutSeconds: int64(s.sysSettings.LoginIdleTimeout().Seconds()),
		LoginMaxAgeSeconds:      int64(s.sysSettings.LoginMaxAge().Seconds()),
		LoginIdleTimeoutLocked:  s.sysSettings.isLocked(SettingLoginIdleTimeout),
		LoginMaxAgeLocked:       s.sysSettings.isLocked(SettingLoginMaxAge),
		SavedPasswordImpact:     impact,
		Cleared:                 cleared,
	}, nil
}

func (s *Server) apiAdminGetSecurityPolicy(w http.ResponseWriter, r *http.Request) {
	pol, err := s.store.SecurityPolicy(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view, err := s.buildSecurityPolicyView(r.Context(), r, pol, nil)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) apiAdminPutSecurityPolicy(w http.ResponseWriter, r *http.Request) {
	var b struct {
		RequireTOTP              *bool `json:"require_totp"`
		ForbidSavedPassword      *bool `json:"forbid_saved_password"`
		DisconnectActiveSessions bool  `json:"disconnect_active_sessions"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if b.RequireTOTP == nil && b.ForbidSavedPassword == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "at least one policy field is required")
		return
	}
	me := currentUser(r)
	if b.RequireTOTP != nil && *b.RequireTOTP {
		_, _, _, isSSO, _ := s.store.OIDCLoginOf(r.Context(), loginHash(r))
		if !me.TOTP && !isSSO {
			writeError(w, http.StatusConflict, "admin_totp_required", "enable two-step sign-in on your own account first")
			return
		}
	}

	pol, cleared, err := s.store.UpdateSecurityPolicy(r.Context(), me.ID, b.RequireTOTP, b.ForbidSavedPassword)
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	bg, cancelBg := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancelBg()
	if cleared != nil {
		for _, ref := range cleared.AffectedHosts {
			s.closeHostForwards(ref.OwnerID, ref.HostID)
			s.forgetHostCode(ref.OwnerID, ref.HostID)
			s.forgetHostHerdrInstall(ref.OwnerID, ref.HostID)
			s.forgetThrough(bg, ref.OwnerID, ref.HostID)
			s.picks.dropHost(ref.OwnerID, ref.HostID)
			if s.observer != nil {
				s.observer.InvalidateHost(ref.OwnerID, ref.HostID)
			}
		}
		for _, ref := range cleared.DownstreamHosts {
			if s.observer != nil {
				s.observer.InvalidateHost(ref.OwnerID, ref.HostID)
			}
		}
		if b.DisconnectActiveSessions {
			affected := make(map[[2]int64]bool, len(cleared.AffectedHosts)+len(cleared.DownstreamHosts))
			for _, ref := range cleared.AffectedHosts {
				affected[[2]int64{ref.OwnerID, ref.HostID}] = true
			}
			for _, ref := range cleared.DownstreamHosts {
				affected[[2]int64{ref.OwnerID, ref.HostID}] = true
			}
			for _, sess := range s.terms.ActiveAll() {
				if affected[[2]int64{sess.OwnerID, sess.HostID}] {
					s.cancelReconnects(sess.OwnerID, sess.HostID)
					sess.Close("disabled by administrator security policy")
					cleared.DisconnectedSessions++
				}
			}
		}
	}

	detail := map[string]any{
		"require_totp":          pol.RequireTOTP,
		"forbid_saved_password": pol.ForbidSavedPassword,
	}
	if cleared != nil {
		detail["cleared_hosts"] = cleared.HostsCleared
		detail["cleared_credentials"] = cleared.CredentialsDeleted
		if cleared.DisconnectedSessions > 0 {
			detail["disconnected_sessions"] = cleared.DisconnectedSessions
		}
		if len(cleared.JumpHosts) > 0 {
			names := make([]string, 0, len(cleared.JumpHosts))
			for _, j := range cleared.JumpHosts {
				names = append(names, j.OwnerUsername+"/"+j.HostName)
			}
			detail["affected_jump_hosts"] = names
		}
	}
	s.audit(r.WithContext(bg), "admin.security_policy", "security_policy", detail)

	view, err := s.buildSecurityPolicyView(bg, r, pol, cleared)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}
