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

	// Snapshot host SSH targets and any open_tabs before DeleteUserGuarded
	// removes hosts and credentials from SQLite. Zero network I/O happens here,
	// so rejected deletes (409/404) never touch remote hosts.
	userHosts, _ := s.store.ListHosts(r.Context(), id)
	dialTargets := make(map[int64]*sshx.Target, len(userHosts))
	for _, h := range userHosts {
		if t, err := s.storedTarget(r.Context(), h); err == nil {
			dialTargets[h.ID] = t
		}
	}
	userTabs, _ := s.store.OpenTabsOf(r.Context(), id)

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

	// End running sessions and any remaining remote persistent sessions
	// (tmux/herdr) left behind after disabling the account, using Phase 1 A's
	// remote-end semantics. Unreachable hosts do not block deletion; failures
	// are counted and recorded in the audit log.
	endedSessionIDs, sessionsEnded, sessionsEndFailed := s.endUserSessionsForDelete(ctx, id, userHosts, dialTargets, userTabs)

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
		"user_id":             id,
		"username":            summary.Username,
		"hosts_deleted":       summary.HostCount,
		"recordings_deleted":  len(summary.RecordingIDs),
		"recordings_failed":   failedRecordingCount,
		"sessions_ended":      sessionsEnded,
		"sessions_end_failed": sessionsEndFailed,
	}
	if failedRecordingCount > 0 {
		auditDetail["failed_recording_paths"] = failedRecordingPaths
		if failedRecordingCount > len(failedRecordingPaths) {
			auditDetail["failed_recording_paths_truncated"] = failedRecordingCount - len(failedRecordingPaths)
		}
	}
	s.audit(r.WithContext(ctx), "admin.user.delete", summary.Username, auditDetail)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"username":            summary.Username,
		"hosts_deleted":       summary.HostCount,
		"recordings_deleted":  len(summary.RecordingIDs),
		"recordings_failed":   failedRecordingCount,
		"sessions_ended":      sessionsEnded,
		"sessions_end_failed": sessionsEndFailed,
	})
}

type remoteKillOutcome int

const (
	remoteKillGone remoteKillOutcome = iota
	remoteKillEnded
	remoteKillFailed
)

type deleteMuxKey struct {
	hostID      int64
	persistence string
	muxKey      string
}

type deleteRemoteSpec struct {
	key         deleteMuxKey
	muxName     string
	boundID     string
	requireHost bool
}

func deleteMuxKeyFor(hostID int64, persistence, muxName string) deleteMuxKey {
	k := muxName
	if persistence == store.PersistHerdr {
		k = herdrDisplayKey(muxName)
	}
	return deleteMuxKey{hostID: hostID, persistence: persistence, muxKey: k}
}

// endUserSessionsForDelete terminates any still-running terminal sessions
// belonging to userID (closing locally with term.ReasonAdminEnded) AND ends
// remote persistent sessions (tmux/herdr) that remained on hosts after the
// account was disabled. Unreachable hosts never block deletion; failed remote
// terminations are counted and returned so they are recorded in the audit log.
func (s *Server) endUserSessionsForDelete(
	ctx context.Context,
	userID int64,
	userHosts []*store.Host,
	dialTargets map[int64]*sshx.Target,
	userTabs []*store.OpenTab,
) (endedSessionIDs []string, sessionsEnded int, sessionsEndFailed int) {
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

	seen := map[deleteMuxKey]bool{}
	hostsWithSessions := map[int64]bool{}
	var remoteSpecs []deleteRemoteSpec

	// 1. Inspect all sessions tracked in memory for this user: both running
	// sessions and closed sessions (such as those closed locally on disable).
	for _, sess := range s.terms.ForUser(userID) {
		hostsWithSessions[sess.HostID] = true
		persistence, snapMux := sess.MuxSnapshot()
		muxName := snapMux
		if persistence == store.PersistTmux {
			muxName = sess.CurrentTmuxSession()
		}
		if sess.State() == term.StateRunning {
			if persistence == store.PersistTmux || persistence == store.PersistHerdr {
				key := deleteMuxKeyFor(sess.HostID, persistence, muxName)
				seen[key] = true
				client := sess.Client()
				if client == nil {
					client = clientForHost(sess.HostID)
				}
				if client == nil {
					sessionsEndFailed++
				} else if s.killRemotePersistentSession(ctx, client, persistence, muxName, sess.CurrentTmuxSessionID()) == remoteKillFailed {
					sessionsEndFailed++
				}
			}
			sess.Close(term.ReasonAdminEnded)
			endedSessionIDs = append(endedSessionIDs, sess.ID)
			sessionsEnded++
			continue
		}
		if persistence != store.PersistTmux && persistence != store.PersistHerdr {
			continue
		}
		key := deleteMuxKeyFor(sess.HostID, persistence, muxName)
		if sess.Snapshot().Reason == term.ReasonAdminEnded {
			// Already ended remotely by an administrator.
			seen[key] = true
			continue
		}
		if !seen[key] {
			seen[key] = true
			remoteSpecs = append(remoteSpecs, deleteRemoteSpec{
				key:         key,
				muxName:     muxName,
				boundID:     sess.CurrentTmuxSessionID(),
				requireHost: true,
			})
		}
	}

	// 2. Include any remaining open_tabs records snapshotted before DB delete.
	for _, tab := range userTabs {
		hostsWithSessions[tab.HostID] = true
		if tab.Kind != store.PersistTmux && tab.Kind != store.PersistHerdr {
			continue
		}
		muxName := tab.Name
		if tab.Kind == store.PersistHerdr && tab.HerdrDefault {
			muxName = ""
		}
		key := deleteMuxKeyFor(tab.HostID, tab.Kind, muxName)
		if !seen[key] {
			seen[key] = true
			remoteSpecs = append(remoteSpecs, deleteRemoteSpec{
				key:         key,
				muxName:     muxName,
				requireHost: true,
			})
		}
	}

	// 3. Fallback for persistent hosts that were previously connected and have
	// no in-memory session or open_tabs record (e.g. ended sessions already
	// expired or the gateway restarted between disable and delete).
	for _, h := range userHosts {
		if h.LastConnectedAt <= 0 || hostsWithSessions[h.ID] {
			continue
		}
		if h.Persistence != store.PersistTmux && h.Persistence != store.PersistHerdr {
			continue
		}
		muxName := h.TmuxSession
		if h.Persistence == store.PersistHerdr {
			muxName = h.HerdrSession
		}
		key := deleteMuxKeyFor(h.ID, h.Persistence, muxName)
		if !seen[key] {
			seen[key] = true
			remoteSpecs = append(remoteSpecs, deleteRemoteSpec{
				key:         key,
				muxName:     muxName,
				requireHost: h.Auth != store.AuthAsk,
			})
		}
	}

	for _, spec := range remoteSpecs {
		client := clientForHost(spec.key.hostID)
		if client == nil {
			if spec.requireHost {
				sessionsEndFailed++
			}
			continue
		}
		switch s.killRemotePersistentSession(ctx, client, spec.key.persistence, spec.muxName, spec.boundID) {
		case remoteKillEnded:
			sessionsEnded++
		case remoteKillFailed:
			sessionsEndFailed++
		}
	}
	return endedSessionIDs, sessionsEnded, sessionsEndFailed
}

// killRemotePersistentSession ends one remote tmux or herdr session using the
// same validated scripts and semantics as Phase 1 A's endSession.
func (s *Server) killRemotePersistentSession(ctx context.Context, client *ssh.Client, persistence, muxName, boundID string) remoteKillOutcome {
	switch persistence {
	case store.PersistTmux:
		if !tmuxNameRE.MatchString(muxName) {
			return remoteKillGone
		}
		if boundID != "" {
			vctx, vcancel := context.WithTimeout(ctx, 3*time.Second)
			vRes, err := sshx.Exec(vctx, client, tmuxVerifySessionCommand(muxName, boundID), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
			vcancel()
			if err != nil {
				var xe *sshx.ExitError
				if errors.As(err, &xe) {
					out := strings.TrimSpace(string(vRes.Out))
					if xe.Status == 11 || xe.Status == 127 || out == "missing" {
						return remoteKillGone
					}
					if xe.Status == 12 || out == "mismatch" {
						return remoteKillFailed
					}
				}
				return remoteKillFailed
			}
		} else {
			rctx, rcancel := context.WithTimeout(ctx, 3*time.Second)
			idRes, err := sshx.Exec(rctx, client, tmuxResolveSessionIDCommand(muxName), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
			rcancel()
			if err != nil {
				var xe *sshx.ExitError
				if errors.As(err, &xe) {
					out := strings.TrimSpace(string(idRes.Out))
					if xe.Status == 11 || xe.Status == 127 || out == "missing" {
						return remoteKillGone
					}
				}
				return remoteKillFailed
			}
			resolved := strings.TrimSpace(string(idRes.Out))
			if !tmuxSessionIDRE.MatchString(resolved) {
				return remoteKillGone
			}
			boundID = resolved
		}
		kctx, kcancel := context.WithTimeout(ctx, 5*time.Second)
		kRes, err := sshx.Exec(kctx, client, tmuxKillSessionCommand(boundID), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
		kcancel()
		if err != nil {
			var xe *sshx.ExitError
			if errors.As(err, &xe) && (xe.Status == 127 || remoteSessionAlreadyGone(store.PersistTmux, kRes.Out)) {
				return remoteKillGone
			}
			return remoteKillFailed
		}
		return remoteKillEnded

	case store.PersistHerdr:
		if muxName != "" && !tmuxNameRE.MatchString(muxName) {
			return remoteKillGone
		}
		vctx, vcancel := context.WithTimeout(ctx, 3*time.Second)
		remote, derr := herdr.Discover(vctx, client)
		vcancel()
		if derr != nil {
			return remoteKillFailed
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
					return remoteKillGone
				}
				return remoteKillFailed
			}
			return remoteKillEnded
		}
		kctx, kcancel := context.WithTimeout(ctx, 5*time.Second)
		kRes, err := sshx.Exec(kctx, client, herdrStopSessionCommand(muxName), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})
		kcancel()
		if err != nil {
			var xe *sshx.ExitError
			if errors.As(err, &xe) && (xe.Status == 127 || remoteSessionAlreadyGone(store.PersistHerdr, kRes.Out)) {
				return remoteKillGone
			}
			return remoteKillFailed
		}
		return remoteKillEnded
	}
	return remoteKillGone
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
