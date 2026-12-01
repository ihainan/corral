package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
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

	// Snapshot SSH targets ONLY for hosts that have a closed tmux session in
	// memory still bound to an exact immutable session_id (boundID). Zero
	// network I/O happens here, so rejected deletes (409/404) never touch
	// remote hosts, and unverified/expired/host-default remote sessions are
	// never guessed or touched.
	dialTargets := map[int64]*sshx.Target{}
	for _, sess := range s.terms.ForUser(id) {
		if sess.State() == term.StateRunning {
			continue
		}
		persistence, _ := sess.MuxSnapshot()
		if persistence != store.PersistTmux || sess.Snapshot().Reason == term.ReasonAdminEnded {
			continue
		}
		boundID := sess.CurrentTmuxSessionID()
		muxName := sess.CurrentTmuxSession()
		if !tmuxSessionIDRE.MatchString(boundID) || !tmuxNameRE.MatchString(muxName) {
			continue
		}
		if _, exists := dialTargets[sess.HostID]; exists {
			continue
		}
		if h, herr := s.store.Host(r.Context(), id, sess.HostID); herr == nil {
			if t, terr := s.storedTarget(r.Context(), h); terr == nil {
				dialTargets[sess.HostID] = t
			}
		}
	}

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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
	defer cancel()

	// Request termination only for sessions this gateway can positively
	// attribute to the deleted user: live in-memory sessions and closed
	// in-memory tmux sessions that still carry an exact bound session_id.
	// Unverified or expired remote tmux/herdr sessions are left untouched.
	endedSessionIDs, sessionsEndRequested, sessionsEndFailed := s.endUserSessionsForDelete(ctx, id, dialTargets)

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
		"user_id":                id,
		"username":               summary.Username,
		"hosts_deleted":          summary.HostCount,
		"recordings_deleted":     len(summary.RecordingIDs),
		"recordings_failed":      failedRecordingCount,
		"sessions_end_requested": sessionsEndRequested,
		"sessions_end_failed":    sessionsEndFailed,
	}
	if failedRecordingCount > 0 {
		auditDetail["failed_recording_paths"] = failedRecordingPaths
		if failedRecordingCount > len(failedRecordingPaths) {
			auditDetail["failed_recording_paths_truncated"] = failedRecordingCount - len(failedRecordingPaths)
		}
	}
	s.audit(r.WithContext(ctx), "admin.user.delete", summary.Username, auditDetail)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                     true,
		"username":               summary.Username,
		"hosts_deleted":          summary.HostCount,
		"recordings_deleted":     len(summary.RecordingIDs),
		"recordings_failed":      failedRecordingCount,
		"sessions_end_requested": sessionsEndRequested,
		"sessions_end_failed":    sessionsEndFailed,
	})
}

type remoteEndOutcome int

const (
	remoteEndSkipped remoteEndOutcome = iota // already gone or replaced/unverified
	remoteEndRequested
	remoteEndFailed // failed to dispatch the end request itself
)

type deleteBoundTmuxKey struct {
	hostID  int64
	boundID string
}

type deleteBoundTmuxSpec struct {
	key     deleteBoundTmuxKey
	muxName string
}

// endUserSessionsForDelete ends only sessions this gateway can positively
// attribute to userID:
//  1. Live in-memory sessions (closed locally with term.ReasonAdminEnded; remote
//     tmux end is only dispatched when boundID is present and verified against
//     muxName; live herdr sessions use Phase 1 A's Discover + stop path).
//  2. Closed in-memory tmux sessions that still carry an exact immutable
//     boundID (e.g. closed locally when the account was disabled right before
//     deletion), verified via tmuxVerifySessionCommand before dispatching
//     tmuxKillSessionCommand(boundID).
//
// It never resolves tmux sessions by name and never falls back to host-default
// tmux/herdr configs. Only failures in issuing the end request itself (e.g.
// unreachable host or SSH exec failure) increment sessionsEndFailed.
func (s *Server) endUserSessionsForDelete(
	ctx context.Context,
	userID int64,
	dialTargets map[int64]*sshx.Target,
) (endedSessionIDs []string, sessionsEndRequested int, sessionsEndFailed int) {
	dialed := map[int64]*ssh.Client{}
	dialFailed := map[int64]bool{}
	defer func() {
		for _, c := range dialed {
			_ = c.Close()
		}
	}()
	clientForHost := func(hostID int64) *ssh.Client {
		if c, ok := dialed[hostID]; ok {
			return c
		}
		if dialFailed[hostID] {
			return nil
		}
		t := dialTargets[hostID]
		if t == nil {
			dialFailed[hostID] = true
			return nil
		}
		dctx, dcancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := sshx.Dial(dctx, s.guard, *t)
		dcancel()
		if err != nil {
			s.log.Warn("failed to dial host for deleted user session cleanup", "user_id", userID, "host_id", hostID, "err", err)
			dialFailed[hostID] = true
			return nil
		}
		dialed[hostID] = res.Client
		return res.Client
	}

	seenTmux := map[deleteBoundTmuxKey]bool{}
	var closedBoundTmux []deleteBoundTmuxSpec

	for _, sess := range s.terms.ForUser(userID) {
		persistence, snapMux := sess.MuxSnapshot()
		if sess.State() == term.StateRunning {
			switch persistence {
			case store.PersistTmux:
				muxName := sess.CurrentTmuxSession()
				boundID := sess.CurrentTmuxSessionID()
				if tmuxSessionIDRE.MatchString(boundID) && tmuxNameRE.MatchString(muxName) {
					seenTmux[deleteBoundTmuxKey{hostID: sess.HostID, boundID: boundID}] = true
					client := sess.Client()
					if client == nil {
						sessionsEndFailed++
					} else if s.requestRemoteTmuxEnd(ctx, client, muxName, boundID) == remoteEndFailed {
						sessionsEndFailed++
					}
				}
			case store.PersistHerdr:
				if snapMux == "" || tmuxNameRE.MatchString(snapMux) {
					client := sess.Client()
					if client == nil {
						sessionsEndFailed++
					} else if s.requestRemoteHerdrEnd(ctx, client, snapMux) == remoteEndFailed {
						sessionsEndFailed++
					}
				}
			}
			sess.Close(term.ReasonAdminEnded)
			endedSessionIDs = append(endedSessionIDs, sess.ID)
			sessionsEndRequested++
			continue
		}

		// Closed in-memory session: only touch remote tmux when we still hold
		// its exact immutable boundID and it was not already admin-ended.
		if persistence != store.PersistTmux {
			continue
		}
		boundID := sess.CurrentTmuxSessionID()
		muxName := sess.CurrentTmuxSession()
		if !tmuxSessionIDRE.MatchString(boundID) || !tmuxNameRE.MatchString(muxName) {
			continue
		}
		key := deleteBoundTmuxKey{hostID: sess.HostID, boundID: boundID}
		if sess.Snapshot().Reason == term.ReasonAdminEnded {
			seenTmux[key] = true
			continue
		}
		if !seenTmux[key] {
			seenTmux[key] = true
			closedBoundTmux = append(closedBoundTmux, deleteBoundTmuxSpec{
				key:     key,
				muxName: muxName,
			})
		}
	}

	for _, spec := range closedBoundTmux {
		client := clientForHost(spec.key.hostID)
		if client == nil {
			sessionsEndFailed++
			continue
		}
		switch s.requestRemoteTmuxEnd(ctx, client, spec.muxName, spec.key.boundID) {
		case remoteEndRequested:
			sessionsEndRequested++
		case remoteEndFailed:
			sessionsEndFailed++
		}
	}
	return endedSessionIDs, sessionsEndRequested, sessionsEndFailed
}

// requestRemoteTmuxEnd verifies that muxName still maps to the exact immutable
// boundID (matching Phase 1 A's endSession) and dispatches tmuxKillSessionCommand.
// Missing or renamed/replaced (mismatch) sessions are left untouched and never
// resolved by name.
func (s *Server) requestRemoteTmuxEnd(ctx context.Context, client *ssh.Client, muxName, boundID string) remoteEndOutcome {
	if !tmuxNameRE.MatchString(muxName) || !tmuxSessionIDRE.MatchString(boundID) {
		return remoteEndSkipped
	}
	vctx, vcancel := context.WithTimeout(ctx, 3*time.Second)
	vRes, err := sshx.Exec(vctx, client, tmuxVerifySessionCommand(muxName, boundID), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
	vcancel()
	if err != nil {
		var xe *sshx.ExitError
		if errors.As(err, &xe) {
			out := strings.TrimSpace(string(vRes.Out))
			if xe.Status == 11 || xe.Status == 127 || out == "missing" || xe.Status == 12 || out == "mismatch" {
				return remoteEndSkipped
			}
		}
		return remoteEndFailed
	}
	kctx, kcancel := context.WithTimeout(ctx, 5*time.Second)
	kRes, err := sshx.Exec(kctx, client, tmuxKillSessionCommand(boundID), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
	kcancel()
	if err != nil {
		var xe *sshx.ExitError
		if errors.As(err, &xe) && (xe.Status == 127 || remoteSessionAlreadyGone(store.PersistTmux, kRes.Out)) {
			return remoteEndSkipped
		}
		return remoteEndFailed
	}
	return remoteEndRequested
}

// requestRemoteHerdrEnd requests termination of a live attached herdr session
// using the same Discover + stop scripts as Phase 1 A's endSession.
func (s *Server) requestRemoteHerdrEnd(ctx context.Context, client *ssh.Client, muxName string) remoteEndOutcome {
	if muxName != "" && !tmuxNameRE.MatchString(muxName) {
		return remoteEndSkipped
	}
	vctx, vcancel := context.WithTimeout(ctx, 3*time.Second)
	remote, derr := herdr.Discover(vctx, client)
	vcancel()
	if derr != nil {
		return remoteEndFailed
	}
	var target *herdr.SessionInfo
	for i := range remote {
		si := &remote[i]
		if muxName == "" {
			if si.Default || si.Name == "default" {
				target = si
				break
			}
		} else if si.Name == muxName {
			target = si
			break
		}
	}
	if target == nil || !target.Running {
		sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
		sRes, serr := sshx.Exec(sctx, client, herdrStopSessionSyncCommand(muxName), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
		scancel()
		if serr != nil {
			var xe *sshx.ExitError
			if errors.As(serr, &xe) && (xe.Status == 127 || remoteSessionAlreadyGone(store.PersistHerdr, sRes.Out)) {
				return remoteEndSkipped
			}
			return remoteEndFailed
		}
		return remoteEndRequested
	}
	kctx, kcancel := context.WithTimeout(ctx, 5*time.Second)
	kRes, err := sshx.Exec(kctx, client, herdrStopSessionCommand(muxName), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
	kcancel()
	if err != nil {
		var xe *sshx.ExitError
		if errors.As(err, &xe) && (xe.Status == 127 || remoteSessionAlreadyGone(store.PersistHerdr, kRes.Out)) {
			return remoteEndSkipped
		}
		return remoteEndFailed
	}
	return remoteEndRequested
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
