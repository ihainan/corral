package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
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

	running := s.terms.RunningAll()
	sessions := make([]adminSessionView, 0)
	for _, sess := range running {
		if sess.OwnerID != u.ID {
			continue
		}
		persistence, _ := sess.MuxSnapshot()
		if persistence == "" {
			persistence = store.PersistNone
		}
		sessions = append(sessions, adminSessionView{
			ID:              sess.ID,
			UserID:          sess.OwnerID,
			Username:        u.Username,
			UserDisplayName: u.DisplayName,
			UserAvatarAt:    u.AvatarAt,
			HostName:        sess.HostName,
			Persistence:     persistence,
			CreatedAt:       sess.Created.Unix(),
			LastActivityAt:  sess.LastActivityAt(),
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

	// Once committed, complete cleanup regardless of client disconnect.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Second)
	defer cancel()

	// End any still-running terminal sessions using Phase 1 A's end semantics
	// (best-effort remote tmux/herdr kill when connected, then ReasonAdminEnded).
	endedSessionIDs := s.endUserRunningSessionsForDelete(ctx, id)

	// Clean up all in-memory connections/state for this user.
	s.closeSockets(id, "")
	s.cancelRestores(id, 0)
	s.closeUserForwards(id)
	s.forgetUserCode(id)
	s.forgetUserHerdrInstall(id)
	s.corraldHints.forgetUser(id)
	s.invalidateNotifyPrefs(id)
	s.auth.ForgetUser(id)
	if s.notifier != nil {
		s.notifier.Revoke(id)
	}

	// Collect all recording IDs (from DB snapshot + any sessions just ended)
	// and wait briefly for any active recorder goroutine to finish flushing
	// before deleting files on disk.
	recSet := map[string]struct{}{}
	for _, rid := range summary.RecordingIDs {
		recSet[rid] = struct{}{}
	}
	for _, sid := range endedSessionIDs {
		recSet[sid] = struct{}{}
	}
	if len(recSet) > 0 && s.rec != nil {
		s.waitRecordingsInactive(recSet, 2*time.Second)
	}
	for rid := range recSet {
		if recordingIDRE.MatchString(rid) && s.cfg.DataDir != "" {
			if err := os.Remove(s.recordingPath(rid)); err != nil && !errors.Is(err, os.ErrNotExist) {
				s.log.Warn("failed to remove deleted user recording file", "recording", rid, "err", err)
			}
		}
		_ = s.store.DeleteRecording(ctx, rid)
	}

	s.audit(r.WithContext(ctx), "admin.user.delete", summary.Username, map[string]any{
		"user_id":            id,
		"username":           summary.Username,
		"hosts_deleted":      summary.HostCount,
		"recordings_deleted": len(summary.RecordingIDs),
		"sessions_ended":     len(endedSessionIDs),
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"username":           summary.Username,
		"hosts_deleted":      summary.HostCount,
		"recordings_deleted": len(summary.RecordingIDs),
		"sessions_ended":     len(endedSessionIDs),
	})
}

// endUserRunningSessionsForDelete terminates any still-running terminal
// sessions belonging to userID using Phase 1 A's admin-end semantics
// (best-effort remote kill when connected, always closing locally with
// term.ReasonAdminEnded).
func (s *Server) endUserRunningSessionsForDelete(ctx context.Context, userID int64) []string {
	var ended []string
	for _, sess := range s.terms.RunningAll() {
		if sess.OwnerID != userID {
			continue
		}
		persistence, snapMux := sess.MuxSnapshot()
		if client := sess.Client(); client != nil {
			switch persistence {
			case store.PersistTmux:
				if muxName := sess.CurrentTmuxSession(); tmuxNameRE.MatchString(muxName) {
					boundID := sess.CurrentTmuxSessionID()
					if boundID == "" {
						rctx, rcancel := context.WithTimeout(ctx, 3*time.Second)
						if idRes, err := sshx.Exec(rctx, client, tmuxResolveSessionIDCommand(muxName), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second}); err == nil {
							if resolved := strings.TrimSpace(string(idRes.Out)); tmuxSessionIDRE.MatchString(resolved) {
								boundID = resolved
							}
						}
						rcancel()
					}
					if boundID != "" {
						kctx, kcancel := context.WithTimeout(ctx, 5*time.Second)
						_, _ = sshx.Exec(kctx, client, tmuxKillSessionCommand(boundID), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
						kcancel()
					}
				}
			case store.PersistHerdr:
				if snapMux == "" || tmuxNameRE.MatchString(snapMux) {
					kctx, kcancel := context.WithTimeout(ctx, 5*time.Second)
					_, _ = sshx.Exec(kctx, client, herdrStopSessionCommand(snapMux), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
					kcancel()
				}
			}
		}
		sess.Close(term.ReasonAdminEnded)
		ended = append(ended, sess.ID)
	}
	return ended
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
	RequireTOTP             bool                         `json:"require_totp"`
	ForbidSavedPassword     bool                         `json:"forbid_saved_password"`
	UpdatedAt               int64                        `json:"updated_at,omitempty"`
	UsersWithoutTOTP        int                          `json:"users_without_totp"`
	CurrentAdminCanRequire  bool                         `json:"current_admin_can_require_totp"`
	CurrentLoginIsSSO       bool                         `json:"current_login_is_sso"`
	LoginIdleTimeoutSeconds int64                        `json:"login_idle_timeout_seconds"`
	LoginMaxAgeSeconds      int64                        `json:"login_max_age_seconds"`
	SavedPasswordImpact     *store.SavedPasswordImpact   `json:"saved_password_impact,omitempty"`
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
		LoginIdleTimeoutSeconds: int64(s.cfg.LoginIdleTimeout.Seconds()),
		LoginMaxAgeSeconds:      int64(s.cfg.LoginAbsoluteLimit.Seconds()),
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
		RequireTOTP         *bool `json:"require_totp"`
		ForbidSavedPassword *bool `json:"forbid_saved_password"`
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
		}
	}

	detail := map[string]any{
		"require_totp":          pol.RequireTOTP,
		"forbid_saved_password": pol.ForbidSavedPassword,
	}
	if cleared != nil {
		detail["cleared_hosts"] = cleared.HostsCleared
		detail["cleared_credentials"] = cleared.CredentialsDeleted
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
