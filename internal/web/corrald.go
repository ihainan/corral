package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/codeserver"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

type webSSHProvider struct {
	s *Server
}

func (p *webSSHProvider) AcquireSSH(ctx context.Context, ownerID, hostID int64) (*ssh.Client, func(), string, string, error) {
	h, err := p.s.store.Host(ctx, ownerID, hostID)
	if err != nil {
		return nil, nil, "", "", err
	}
	cfg := hostConfig(h)
	// Reuse an open terminal SSH connection for this host if its settings still match.
	for _, rs := range p.s.terms.Running(ownerID, hostID) {
		if baseHostConfig(rs.HostConfig) == cfg && rs.Client() != nil {
			fp := ""
			if k, kerr := p.s.store.HostKey(ctx, ownerID, hostID); kerr == nil {
				fp = k.Fingerprint
			}
			if fp != "" {
				_ = p.s.store.RecordSSHVerified(ctx, hostID, fp, h.Username)
			}
			return rs.Client(), func() {}, fp, h.Username, nil
		}
	}
	// Otherwise dial using stored credentials + pinned host key.
	t, err := p.s.storedTarget(ctx, h)
	if err != nil {
		return nil, nil, "", "", gw.ErrNotConnected
	}
	dialed, err := sshx.Dial(ctx, p.s.guard, *t)
	if err != nil {
		return nil, nil, "", "", gw.ErrNotConnected
	}
	fp := ""
	if dialed.SeenKey != nil {
		fp = dialed.SeenKey.Fingerprint
		_ = p.s.store.RecordSSHVerified(ctx, hostID, fp, h.Username)
	}
	return dialed.Client, func() { _ = dialed.Client.Close() }, fp, h.Username, nil
}

func (p *webSSHProvider) HostBinding(ctx context.Context, ownerID, hostID int64) (string, string, error) {
	h, err := p.s.store.Host(ctx, ownerID, hostID)
	if err != nil {
		return "", "", err
	}
	fp := ""
	if k, kerr := p.s.store.HostKey(ctx, ownerID, hostID); kerr == nil {
		fp = k.Fingerprint
	}
	return h.Username, fp, nil
}

func (p *webSSHProvider) UserLabel(ctx context.Context, userID int64) string {
	u, err := p.s.store.UserByID(ctx, userID)
	if err != nil {
		return ""
	}
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Username
}

const corraldPolicySettingKey = "corrald_policy"

func (s *Server) corraldPolicyLockedByEnv() bool {
	return s.cfg != nil && s.cfg.CorraldAdminDisabledEnv
}

func (s *Server) corraldAdminDisabled() bool {
	if s.corraldPolicyLockedByEnv() {
		return s.cfg.CorraldAdminDisabled
	}
	if mgr := s.CorraldManager(); mgr != nil {
		return mgr.AdminDisabled()
	}
	if s.sysSettings != nil {
		return !s.sysSettings.CorraldEnabled()
	}
	if s.store != nil {
		if v, ok, err := s.store.AppSetting(context.Background(), corraldPolicySettingKey); err == nil && ok {
			return v == "disabled"
		}
	}
	return s.cfg != nil && s.cfg.CorraldAdminDisabled
}

func (s *Server) initCorrald() {
	var dist *gw.Dist
	if s.cfg != nil && s.cfg.CorraldDir != "" {
		d, err := gw.LoadDist(s.cfg.CorraldDir)
		if err != nil {
			if s.log != nil {
				s.log.Info("corrald binaries unavailable; helper daemon feature disabled", "dir", s.cfg.CorraldDir, "err", err)
			}
		} else {
			dist = d
			if s.log != nil {
				s.log.Info("corrald binaries loaded", "dir", s.cfg.CorraldDir, "version", d.Version, "release", d.Release)
			}
		}
	}
	gwID := ""
	adminDisabled := false
	if s.cfg != nil {
		gwID = s.cfg.GatewayID
		if gwID == "" && s.cfg.PublicURL != nil {
			gwID = s.cfg.PublicURL.Hostname()
		}
	}
	if s.sysSettings != nil {
		adminDisabled = !s.sysSettings.CorraldEnabled()
	} else if s.cfg != nil {
		if s.cfg.CorraldAdminDisabledEnv {
			adminDisabled = s.cfg.CorraldAdminDisabled
		} else if s.cfg.CorraldAdminDisabled {
			// Direct struct configuration in tests without env flag.
			adminDisabled = true
		} else if s.store != nil {
			if v, ok, err := s.store.AppSetting(context.Background(), corraldPolicySettingKey); err == nil && ok {
				adminDisabled = v == "disabled"
			}
		}
	}
	var perfCompare func(ctx context.Context, hostID, consentAt int64) []gw.PerfCompareItem
	if s.perfDaily != nil {
		perfCompare = s.perfDaily.Compare
	}
	s.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:          s.store,
		Dist:           dist,
		GatewayID:      gwID,
		GatewayVersion: Version,
		AdminDisabled:  adminDisabled,
		Log:            s.log,
		SSH:            &webSSHProvider{s: s},
		PerfCompare:    perfCompare,
	}))
	s.wireCorraldEvents()
}

func (s *Server) wireCorraldEvents() {
	mgr := s.CorraldManager()
	if mgr == nil {
		return
	}
	if s.events != nil {
		mgr.SetWatchCallbacks(s.events.HandleAgentChanged, s.events.HandleCoverageChanged)
	}
	mgr.SetAgentStatusCallbacks(s.onCorraldAgentStatus, s.onCorraldHostDisconnected, s.hasCorraldNotifyDemand)
	mgr.SetPermissionCallbacks(s.onCorraldPermissionRequest, s.onCorraldPermissionResolved, s.permHooks.currentSeq, s.onCorraldPermissionSync)
	mgr.SetDevinPermissionCallbacks(s.onCorraldPermissionDelivered, s.onCorraldPermissionPostToolUse, s.onCorraldDevinCircuitBreak)
	mgr.SetAgyACPCallback(s.onCorraldAgyACPUpdated)
	mgr.SetScopeCallbacks(s.onCorraldScopeAutoExtended, s.onCorraldScopeConsentNeeded)
}

// CorraldManager exposes the gateway manager (for T3 integration and tests).
func (s *Server) CorraldManager() *gw.Manager {
	if s == nil {
		return nil
	}
	return s.corrald.Load()
}

func (s *Server) setCorraldManager(mgr *gw.Manager) {
	if s != nil {
		s.corrald.Store(mgr)
	}
}

// CorraldClient is the unified fallback entrypoint (spec §9) for stage 1
// features to obtain a connected corrald client when the given capability is
// healthy, or (nil, false) to fall back to the standard SSH path.
func (s *Server) CorraldClient(userID, hostID int64, capName string) (*gw.Client, bool) {
	mgr := s.CorraldManager()
	if mgr == nil {
		return nil, false
	}
	return mgr.ClientForCap(userID, hostID, capName)
}

// notifyCorraldConnected records successful SSH verification and triggers
// corrald's asynchronous OnHostConnected lifecycle reconciliation/attachment.
func (s *Server) notifyCorraldConnected(ownerID, hostID int64, corralUser, sshUser, fp string, c *ssh.Client) {
	if fp != "" && sshUser != "" {
		_ = s.store.RecordSSHVerified(context.Background(), hostID, fp, sshUser)
	}
	if mgr := s.CorraldManager(); mgr != nil && mgr.Available() && c != nil {
		go func(m *gw.Manager, uid, hid int64, uname, fpStr, sUser string, client *ssh.Client) {
			cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			m.OnHostConnected(cctx, uid, hid, uname, fpStr, sUser, client)
		}(mgr, ownerID, hostID, corralUser, fp, sshUser, c)
	}
}

func (s *Server) writeCorraldError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, gw.ErrUnavailable):
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
	case errors.Is(err, gw.ErrAdminDisabled):
		writeError(w, http.StatusForbidden, "corrald_disabled", "helper daemon is disabled by the administrator")
	case errors.Is(err, gw.ErrManifestRequired):
		writeError(w, http.StatusBadRequest, "bad_request", "manifest_hash is required")
	case errors.Is(err, gw.ErrManifestChanged):
		writeError(w, http.StatusConflict, "manifest_changed", "helper daemon manifest changed; reload and review details")
	case errors.Is(err, gw.ErrUnknownResult):
		writeError(w, http.StatusConflict, "corrald_unknown_result", "write operation result unknown; do not retry blindly")
	case errors.Is(err, store.ErrOpInProgress):
		writeError(w, http.StatusConflict, "op_in_progress", "another helper daemon operation is already in progress")
	case errors.Is(err, gw.ErrCannotCancel):
		writeError(w, http.StatusConflict, "cannot_cancel", "this operation can no longer be cancelled")
	case errors.Is(err, gw.ErrInvalidState):
		writeError(w, http.StatusConflict, "invalid_state", err.Error())
	case errors.Is(err, gw.ErrNotConnected):
		writeError(w, http.StatusBadGateway, "corrald_not_connected", "cannot connect to the host")
	default:
		s.internalError(w, r, err)
	}
}

// GET /api/corrald/readme
func (s *Server) apiCorraldReadme(w http.ResponseWriter, r *http.Request) {
	mgr := s.CorraldManager()
	if mgr == nil || !mgr.Available() {
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
		return
	}
	if lang := strings.TrimSpace(r.URL.Query().Get("lang")); lang != "" {
		content, hash, err := mgr.ReadmeLocalized(lang)
		if err != nil {
			s.writeCorraldError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"content":       content,
			"manifest_hash": hash,
			"format":        "markdown",
		})
		return
	}
	content, hash, err := mgr.Readme()
	if err != nil {
		s.writeCorraldError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"content":       content,
		"manifest_hash": hash,
		"format":        "text",
	})
}

// GET /api/corrald/changelog
func (s *Server) apiCorraldChangelog(w http.ResponseWriter, r *http.Request) {
	mgr := s.CorraldManager()
	if mgr == nil || !mgr.Available() {
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
		return
	}
	reqVer := strings.TrimSpace(r.URL.Query().Get("version"))
	curVer, curRel, entries, err := mgr.Changelog(r.Context(), currentUser(r).ID, reqVer)
	if err != nil {
		s.writeCorraldError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"current_version": curVer,
		"current_release": curRel,
		"entries":         entries,
	})
}

// POST /api/corrald/changelog/seen
func (s *Server) apiCorraldChangelogSeen(w http.ResponseWriter, r *http.Request) {
	mgr := s.CorraldManager()
	if mgr == nil || !mgr.Available() {
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
		return
	}
	var b struct {
		Version string `json:"version"`
		Release int64  `json:"release"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	ver := strings.TrimSpace(b.Version)
	rel := b.Release
	if ver == "" {
		if dist := mgr.Dist(); dist != nil {
			ver = dist.Version
			if rel == 0 {
				rel = dist.Release
			}
		}
	}
	if err := s.store.SetCorraldChangelogSeen(r.Context(), currentUser(r).ID, ver, rel); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// GET /api/corrald/notices
func (s *Server) apiCorraldNotices(w http.ResponseWriter, r *http.Request) {
	uid := currentUser(r).ID
	notices, err := s.store.ListUnseenCorraldUpdateNotices(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if notices == nil {
		notices = []store.CorraldUpdateNotice{}
	}
	var scopeChanges []gw.PendingScopeChange
	if mgr := s.CorraldManager(); mgr != nil && mgr.Available() {
		scopeChanges = mgr.PendingScopeChanges(r.Context(), uid)
	}
	if scopeChanges == nil {
		scopeChanges = []gw.PendingScopeChange{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"notices":       notices,
		"scope_changes": scopeChanges,
	})
}

// POST /api/corrald/notices/seen
func (s *Server) apiCorraldNoticesSeen(w http.ResponseWriter, r *http.Request) {
	var b struct {
		IDs []int64 `json:"ids"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.store.MarkCorraldUpdateNoticesSeen(r.Context(), currentUser(r).ID, b.IDs); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// GET /api/admin/corrald
func (s *Server) apiAdminGetCorrald(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"allowed":       !s.corraldAdminDisabled(),
		"locked_by_env": s.corraldPolicyLockedByEnv(),
	})
}

// PUT /api/admin/corrald
func (s *Server) apiAdminPutCorrald(w http.ResponseWriter, r *http.Request) {
	if s.corraldPolicyLockedByEnv() {
		writeError(w, http.StatusConflict, "env_override", "helper daemon policy is controlled by deployment configuration")
		return
	}
	var b struct {
		Allowed *bool `json:"allowed"`
	}
	if err := readJSON(r, &b); err != nil || b.Allowed == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "allowed boolean is required")
		return
	}
	allowed := *b.Allowed
	var actorID *int64
	if me := currentUser(r); me != nil {
		id := me.ID
		actorID = &id
	}
	if err := s.sysSettings.SetCorraldPolicy(r.Context(), allowed, actorID); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.audit(r, "corrald.policy", "corrald", map[string]any{"allowed": allowed})
	writeJSON(w, http.StatusOK, map[string]any{
		"allowed":       allowed,
		"locked_by_env": false,
	})
}

// GET /api/hosts/{id}/corrald
func (s *Server) apiGetHostCorrald(w http.ResponseWriter, r *http.Request) {
	mgr := s.CorraldManager()
	if mgr == nil || !mgr.Available() {
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
		return
	}
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	st, err := mgr.Status(r.Context(), currentUser(r).ID, h.ID)
	if err != nil {
		s.writeCorraldError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// checkCorraldSSHPrecondition verifies synchronously before launching an
// asynchronous corrald install/retry/update that the gateway either has an
// active SSH terminal session for this host or can dial it using stored
// credentials and a pinned host key. Otherwise it writes a clear 409 response
// instead of failing asynchronously with a misleading "disconnected" error (B51).
func (s *Server) checkCorraldSSHPrecondition(ctx context.Context, w http.ResponseWriter, ownerID int64, h *store.Host) bool {
	if h == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such host")
		return false
	}
	cfg := hostConfig(h)
	for _, rs := range s.terms.Running(ownerID, h.ID) {
		if baseHostConfig(rs.HostConfig) == cfg && rs.Client() != nil {
			return true
		}
	}
	if h.Auth == store.AuthAsk {
		writeError(w, http.StatusConflict, "corrald_needs_session", "open a terminal session on this host first, or switch to key authentication")
		return false
	}
	if h.CredentialID == nil {
		writeError(w, http.StatusConflict, "credential_missing", "this host has no saved credential; edit the host")
		return false
	}
	if _, _, err := s.openCredential(ctx, ownerID, *h.CredentialID); err != nil {
		if errors.Is(err, vault.ErrDecrypt) {
			writeError(w, http.StatusConflict, "credential_unreadable", "stored credential cannot be decrypted; please re-enter it")
			return false
		}
		writeError(w, http.StatusConflict, "corrald_needs_session", "open a terminal session on this host first")
		return false
	}
	if _, err := s.store.HostKey(ctx, ownerID, h.ID); err != nil {
		writeError(w, http.StatusConflict, "corrald_needs_session", "open a terminal session on this host first to verify its host key")
		return false
	}
	if h.JumpHostID != nil {
		if _, _, err := s.jumpTarget(ctx, h); err != nil {
			writeError(w, http.StatusConflict, "corrald_needs_session", "open a terminal session on this host first")
			return false
		}
	}
	return true
}

// POST /api/hosts/{id}/corrald/install
func (s *Server) apiInstallHostCorrald(w http.ResponseWriter, r *http.Request) {
	mgr := s.CorraldManager()
	if mgr == nil || !mgr.Available() {
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
		return
	}
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	var b struct {
		ManifestHash string `json:"manifest_hash"`
		Rebind       bool   `json:"rebind"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	u := currentUser(r)
	if !s.checkCorraldSSHPrecondition(r.Context(), w, u.ID, h) {
		return
	}
	op, err := mgr.StartInstall(r.Context(), u.ID, h.ID, u.Username, strings.TrimSpace(b.ManifestHash), b.Rebind)
	if err != nil {
		s.writeCorraldError(w, r, err)
		return
	}
	dist := mgr.Dist()
	detail := map[string]any{"op_id": op.ID, "rebind": b.Rebind}
	if dist != nil {
		detail["version"] = dist.Version
		detail["release"] = dist.Release
		detail["manifest_hash"] = dist.ManifestHash
	}
	s.audit(r, "corrald.install", hostTarget(h), detail)
	writeJSON(w, http.StatusAccepted, op)
}

// POST /api/hosts/{id}/corrald/cancel
func (s *Server) apiCancelHostCorrald(w http.ResponseWriter, r *http.Request) {
	mgr := s.CorraldManager()
	if mgr == nil || !mgr.Available() {
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
		return
	}
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	op, err := mgr.CancelInstall(r.Context(), currentUser(r).ID, h.ID)
	if err != nil {
		s.writeCorraldError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, op)
}

// POST /api/hosts/{id}/corrald/pause
func (s *Server) apiPauseHostCorrald(w http.ResponseWriter, r *http.Request) {
	mgr := s.CorraldManager()
	if mgr == nil || !mgr.Available() {
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
		return
	}
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	u := currentUser(r)
	if err := mgr.Pause(r.Context(), u.ID, h.ID, u.Username); err != nil {
		s.writeCorraldError(w, r, err)
		return
	}
	s.audit(r, "corrald.pause", hostTarget(h), nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// POST /api/hosts/{id}/corrald/resume
func (s *Server) apiResumeHostCorrald(w http.ResponseWriter, r *http.Request) {
	mgr := s.CorraldManager()
	if mgr == nil || !mgr.Available() {
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
		return
	}
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	u := currentUser(r)
	if err := mgr.Resume(r.Context(), u.ID, h.ID, u.Username); err != nil {
		s.writeCorraldError(w, r, err)
		return
	}
	s.audit(r, "corrald.resume", hostTarget(h), nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// POST /api/hosts/{id}/corrald/remove
func (s *Server) apiRemoveHostCorrald(w http.ResponseWriter, r *http.Request) {
	mgr := s.CorraldManager()
	if mgr == nil || !mgr.Available() {
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
		return
	}
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	op, err := mgr.StartRemove(r.Context(), currentUser(r).ID, h.ID)
	if err != nil {
		s.writeCorraldError(w, r, err)
		return
	}
	s.audit(r, "corrald.remove", hostTarget(h), map[string]any{"op_id": op.ID})
	writeJSON(w, http.StatusAccepted, op)
}

// POST /api/hosts/{id}/corrald/update
func (s *Server) apiUpdateHostCorrald(w http.ResponseWriter, r *http.Request) {
	mgr := s.CorraldManager()
	if mgr == nil || !mgr.Available() {
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
		return
	}
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	var b struct {
		ManifestHash     string `json:"manifest_hash"`
		BaseManifestHash string `json:"base_manifest_hash"`
		Replace          bool   `json:"replace"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	u := currentUser(r)
	if b.Replace || !mgr.IsOnlineForUpdate(r.Context(), u.ID, h.ID) {
		if !s.checkCorraldSSHPrecondition(r.Context(), w, u.ID, h) {
			return
		}
	}
	op, err := mgr.StartUpdateWithBase(r.Context(), u.ID, h.ID, u.Username, strings.TrimSpace(b.ManifestHash), strings.TrimSpace(b.BaseManifestHash), b.Replace)
	if err != nil {
		s.writeCorraldError(w, r, err)
		return
	}
	s.audit(r, "corrald.update", hostTarget(h), map[string]any{"op_id": op.ID, "replace": b.Replace})
	writeJSON(w, http.StatusAccepted, op)
}

// POST /api/hosts/{id}/corrald/retry
func (s *Server) apiRetryHostCorrald(w http.ResponseWriter, r *http.Request) {
	mgr := s.CorraldManager()
	if mgr == nil || !mgr.Available() {
		writeError(w, http.StatusNotFound, "corrald_unavailable", "helper daemon is not available on this gateway")
		return
	}
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	u := currentUser(r)
	if !s.checkCorraldSSHPrecondition(r.Context(), w, u.ID, h) {
		return
	}
	op, err := mgr.Retry(r.Context(), u.ID, h.ID, u.Username)
	if err != nil {
		s.writeCorraldError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, op)
}

// hasCorraldAuthForRotation reports whether hostID has a corrald authorization
// tied to expectedFP (including a host just frozen into rebind on key mismatch)
// so host-key-change confirmation dialogs know whether to offer rebind vs freeze.
func (s *Server) hasCorraldAuthForRotation(ctx context.Context, ownerID, hostID int64, expectedFP string) bool {
	if mgr := s.CorraldManager(); mgr == nil || !mgr.Available() {
		return false
	}
	ch, err := s.store.CorraldHost(ctx, ownerID, hostID)
	if err != nil {
		return false
	}
	switch ch.State {
	case "", gw.StateOff, gw.StateRemoving, gw.StateRemovePending:
		return false
	case gw.StateRebind:
		return expectedFP != "" && ch.BoundFingerprint == expectedFP
	default:
		return true
	}
}

// freezeCorraldOnHostKeyChanged immediately detaches and transitions corrald to
// rebind when a target or jump host presents a changed SSH host key so
// background corrald cannot keep running while waiting for user confirmation.
func (s *Server) freezeCorraldOnHostKeyChanged(ctx context.Context, ownerID, hostID int64) {
	if hostID <= 0 {
		return
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if mgr := s.CorraldManager(); mgr != nil {
		mgr.DetachHost(hostID)
	}
	if ch, err := s.store.CorraldHost(bg, ownerID, hostID); err == nil {
		switch ch.State {
		case "", gw.StateOff, gw.StateRebind, gw.StateRemoving, gw.StateRemovePending:
		default:
			_ = s.store.MarkCorraldRebind(bg, hostID)
		}
	}
}

// deleteHostCodeCleanup synchronously stops and/or removes VS Code on an
// already-established SSH connection during DELETE /api/hosts/{id}.
func (s *Server) deleteHostCodeCleanup(ctx context.Context, c *ssh.Client, stopVSCode, removeVSCode bool) map[string]any {
	res := map[string]any{}
	if !stopVSCode && !removeVSCode {
		return nil
	}
	if c == nil {
		res["error"] = "unreachable"
		return res
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, sock, err := s.probeCode(cctx, c)
	if err != nil {
		res["error"] = err.Error()
		return res
	}
	if removeVSCode {
		fields, _, rerr := s.codeRun(cctx, c, codeserver.RemoveCommand(sock, newTaskID()), 20*time.Second, sshx.ExecOptions{})
		if rerr != nil || fields["result"] != "ok" {
			if rerr != nil {
				res["error"] = rerr.Error()
			} else {
				res["error"] = fields["error"]
			}
			return res
		}
		res["stopped"] = true
		res["removed"] = true
		return res
	}
	fields, _, serr := s.codeRun(cctx, c, codeserver.ForceStopCommand(sock, newTaskID()), 20*time.Second, sshx.ExecOptions{})
	if serr != nil || fields["result"] != "ok" {
		if serr != nil {
			res["error"] = serr.Error()
		} else {
			res["error"] = fields["error"]
		}
		return res
	}
	res["stopped"] = true
	return res
}

func formatCorraldScopeItem(item string, zh bool) string {
	known := map[string][2]string{
		"reads:proc":                                {"进程列表", "process list"},
		"reads:agent-logs:claude":                   {"Claude Code 的会话日志", "Claude Code session logs"},
		"reads:agent-logs:codex":                    {"Codex 的会话日志", "Codex session logs"},
		"reads:agent-logs:opencode":                 {"OpenCode 的会话日志", "OpenCode session logs"},
		"reads:agent-logs:devin":                    {"Devin CLI 的会话日志", "Devin CLI session logs"},
		"reads:agent-logs:agy":                      {"Antigravity CLI 的会话日志", "Antigravity CLI session logs"},
		"reads:agent-logs:pi":                       {"Pi 的会话日志", "Pi session logs"},
		"reads:pane-screen:tmux":                    {"tmux 窗格屏幕", "tmux pane screens"},
		"reads:pane-screen:herdr":                   {"herdr 窗格屏幕", "herdr pane screens"},
		"reads:env:CLAUDE_CONFIG_DIR":               {"Claude 配置目录环境变量", "Claude config directory env"},
		"reads:env:CODEX_HOME":                      {"Codex 配置目录环境变量", "Codex home directory env"},
		"reads:env:PI_CODING_AGENT_DIR":             {"Pi 的配置目录", "Pi config directory"},
		"reads:env:PI_CODING_AGENT_SESSION_DIR":     {"Pi 的会话目录", "Pi session directory"},
		"reads:env:XDG_DATA_HOME":                   {"XDG 数据目录环境变量", "XDG data directory env"},
		"reads:env:XDG_STATE_HOME":                  {"XDG 状态目录环境变量", "XDG state directory env"},
		"reads:env:HERDR_PANE_ID":                   {"herdr 窗格标识环境变量", "herdr pane ID env"},
		"reads:env:HERDR_SOCKET_PATH":               {"herdr 套接字路径环境变量", "herdr socket path env"},
		"reads:env:TMUX":                            {"tmux 会话环境变量", "tmux session env"},
		"reads:env:TMUX_PANE":                       {"tmux 窗格环境变量", "tmux pane env"},
		"reads:env:CORRAL_PARENT_PANE":              {"Corral 父窗格标识环境变量", "Corral parent pane env"},
		"reads:env:CORRAL_PARENT_TERM":              {"Corral 父终端标识环境变量", "Corral parent terminal env"},
		"reads:env:CORRAL_PARENT_SESSION":           {"Corral 父会话标识环境变量", "Corral parent session env"},
		"reads:env:CORRAL_SIDE_COPY":                {"Corral 侧栏复制环境变量", "Corral side copy env"},
		"reads:env:ANTHROPIC_BASE_URL":              {"Anthropic 接口地址环境变量", "Anthropic base URL env"},
		"reads:env:ANTHROPIC_AUTH_TOKEN":            {"Anthropic 认证令牌存在性", "Anthropic auth token presence"},
		"reads:env:ANTHROPIC_API_KEY":               {"Anthropic API 密钥存在性", "Anthropic API key presence"},
		"reads:env:CLAUDE_CODE_USE_BEDROCK":         {"Claude Bedrock 开关环境变量", "Claude Bedrock toggle env"},
		"reads:env:CLAUDE_CODE_USE_VERTEX":          {"Claude Vertex 开关环境变量", "Claude Vertex toggle env"},
		"reads:env:CLAUDE_AUTOCOMPACT_PCT_OVERRIDE": {"Claude 自动压缩阈值环境变量", "Claude auto-compact threshold env"},
		"reads:env:OPENAI_BASE_URL":                 {"OpenAI 接口地址环境变量", "OpenAI base URL env"},
		"actions:pane-input":                        {"向窗格发送输入", "send input to panes"},
		"actions:answer-card":                       {"回答提问和审批卡片", "answer prompt and approval cards"},
		"writes:self":                               {"写入辅助进程自身文件", "write helper daemon files"},
		"egress:gateway":                            {"连接当前 Corral 网关", "connect to this Corral gateway"},
		"reads:codex-app-server":                    {"查看 Codex 正在等你确认的操作和提问", "see what Codex is waiting for you to approve or answer"},
		"egress:codex-app-server":                   {"在网页上回答 Codex 的确认和提问", "answer Codex's approvals and questions from the web"},
		"reads:opencode-service":                    {"查看 OpenCode 正在等你确认的操作和提问（并核对它的本机端口确实属于 OpenCode）", "see what OpenCode is waiting for you to approve or answer (and check its local port really belongs to OpenCode)"},
		"egress:opencode-local":                     {"在网页上回答 OpenCode 的确认和提问", "answer OpenCode's approvals and questions from the web"},
		"reads:agy-acp":                             {"查看 Antigravity ACP 会话状态与待确认请求", "see Antigravity ACP session status and pending requests"},
		"egress:agy-acp":                            {"通过原生协议向 Antigravity ACP 发送消息和审批决定", "send messages and decisions to Antigravity ACP over native protocol"},
		"budget:rss_mb":                             {"提高内存占用上限", "higher memory budget"},
		"budget:disk_mb":                            {"提高磁盘占用上限", "higher disk budget"},
		"budget:log_mb":                             {"提高日志大小上限", "higher log budget"},
	}
	if pair, ok := known[item]; ok {
		if zh {
			return pair[0]
		}
		return pair[1]
	}
	if rest, ok := strings.CutPrefix(item, "reads:agent-logs:"); ok && rest != "" {
		if zh {
			return rest + " 的会话日志"
		}
		return rest + " session logs"
	}
	if rest, ok := strings.CutPrefix(item, "reads:pane-screen:"); ok && rest != "" {
		if zh {
			return rest + " 窗格屏幕"
		}
		return rest + " pane screens"
	}
	if rest, ok := strings.CutPrefix(item, "reads:env:"); ok && rest != "" {
		if zh {
			return "环境变量 " + rest
		}
		return "env " + rest
	}
	// (Any other read without its own label: a phrase, never the raw id — as the web app does.)
	if rest, ok := strings.CutPrefix(item, "reads:"); ok && rest != "" {
		if zh {
			return "读取：" + rest
		}
		return "reads " + rest
	}
	return item
}

func formatCorraldScopeList(items []string, zh bool) string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, formatCorraldScopeItem(it, zh))
	}
	if zh {
		return strings.Join(out, "、")
	}
	return strings.Join(out, ", ")
}

func (s *Server) deliverCorraldScopeNote(ctx context.Context, userID int64, note notify.Note) bool {
	if hook := getSendAlertHook(); hook != nil {
		return hook(userID, note)
	}
	return s.sendCorraldNotification(ctx, userID, note)
}

func scopeNotifyTagSuffix(manifestHash string) string {
	h := strings.TrimSpace(manifestHash)
	if len(h) > 12 {
		return "-" + h[:12]
	}
	if h != "" {
		return "-" + h
	}
	return ""
}

func (s *Server) onCorraldScopeAutoExtended(userID, hostID int64, hostName, fromVer, toVer, manifestHash string, added []string) {
	if s == nil || s.closed.Load() || s.store == nil || userID <= 0 || hostID <= 0 || toVer == "" || len(added) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if getSendAlertHook() == nil && !s.userHasNotificationsEnabled(ctx, userID) {
		return
	}
	claimed, err := s.store.ClaimCorraldScopeNotification(ctx, userID, hostID, "auto_extended", toVer, manifestHash)
	if err != nil || !claimed {
		return
	}
	if hostName == "" {
		hostName = fmt.Sprintf("#%d", hostID)
	}
	note := notify.Note{
		Title:   fmt.Sprintf("Helper updated on %s", hostName),
		TitleZh: fmt.Sprintf("主机「%s」的辅助进程已自动更新", hostName),
		Body:    fmt.Sprintf("Helper daemon on %s updated automatically (%s). Added read scope: %s.", hostName, toVer, formatCorraldScopeList(added, false)),
		BodyZh:  fmt.Sprintf("主机「%s」的辅助进程已自动更新到新版本，新增读取：%s。", hostName, formatCorraldScopeList(added, true)),
		Host:    hostName,
		URL:     fmt.Sprintf("/hosts/%d/edit", hostID),
		Tag:     fmt.Sprintf("corrald-auto-%d-%s%s", hostID, toVer, scopeNotifyTagSuffix(manifestHash)),
		Quiet:   true,
		Kind:    "done",
		At:      time.Now().UnixMilli(),
	}
	if !s.deliverCorraldScopeNote(ctx, userID, note) {
		_ = s.store.ReleaseCorraldScopeNotification(context.Background(), userID, hostID, "auto_extended", toVer, manifestHash)
	}
}

func (s *Server) onCorraldScopeConsentNeeded(userID, hostID int64, hostName, targetVer, manifestHash string, added []string) {
	if s == nil || s.closed.Load() || s.store == nil || userID <= 0 || hostID <= 0 || targetVer == "" || len(added) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if getSendAlertHook() == nil && !s.userHasNotificationsEnabled(ctx, userID) {
		return
	}
	claimed, err := s.store.ClaimCorraldScopeNotification(ctx, userID, hostID, "need_consent", targetVer, manifestHash)
	if err != nil || !claimed {
		return
	}
	if hostName == "" {
		hostName = fmt.Sprintf("#%d", hostID)
	}
	note := notify.Note{
		Title:   fmt.Sprintf("Helper update needs approval on %s", hostName),
		TitleZh: fmt.Sprintf("主机「%s」的辅助进程更新需要确认", hostName),
		Body:    fmt.Sprintf("The helper daemon on %s has a new version that needs your OK for new permissions: %s.", hostName, formatCorraldScopeList(added, false)),
		BodyZh:  fmt.Sprintf("主机「%s」的辅助进程有新版本，需要你同意新增的权限后才会更新：%s。", hostName, formatCorraldScopeList(added, true)),
		Host:    hostName,
		URL:     fmt.Sprintf("/hosts/%d/edit", hostID),
		Tag:     fmt.Sprintf("corrald-consent-%d-%s%s", hostID, targetVer, scopeNotifyTagSuffix(manifestHash)),
		Quiet:   false,
		Kind:    "needs",
		At:      time.Now().UnixMilli(),
	}
	if !s.deliverCorraldScopeNote(ctx, userID, note) {
		_ = s.store.ReleaseCorraldScopeNotification(context.Background(), userID, hostID, "need_consent", targetVer, manifestHash)
	}
}
