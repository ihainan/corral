package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

const (
	herdrInstallIdle      = "idle"
	herdrInstallRunning   = "running"
	herdrInstallSucceeded = "succeeded"
	herdrInstallFailed    = "failed"
)

var herdrInstallTimeout = 3 * time.Minute

// herdrInstallStatus is returned by GET and POST /api/hosts/{id}/install-herdr.
type herdrInstallStatus struct {
	Available        bool                    `json:"available"`
	BundledVersion   string                  `json:"bundled_version,omitempty"`
	Target           string                  `json:"target,omitempty"`  // actual saved SSH target (user@address[:port])
	Version          int64                   `json:"version,omitempty"` // saved host record version matching Target
	State            string                  `json:"state"`
	Step             string                  `json:"step,omitempty"`
	OpID             string                  `json:"op_id,omitempty"`
	InstalledVersion string                  `json:"installed_version,omitempty"`
	InstalledPath    string                  `json:"installed_path,omitempty"`
	Error            string                  `json:"error,omitempty"`
	Detail           string                  `json:"detail,omitempty"`
	OS               string                  `json:"os,omitempty"`
	Arch             string                  `json:"arch,omitempty"`
	Machine          string                  `json:"machine,omitempty"`
	Distro           string                  `json:"distro,omitempty"`
	ExistingVersion  string                  `json:"existing_version,omitempty"`
	CanReplace       bool                    `json:"can_replace,omitempty"`
	Expected         string                  `json:"expected,omitempty"`
	Got              string                  `json:"got,omitempty"`
	CorraldEnabled   bool                    `json:"corrald_enabled,omitempty"`
	Host             *store.Host             `json:"host,omitempty"`
	Capabilities     *store.HostCapabilities `json:"capabilities,omitempty"`
	UpdatedAt        int64                   `json:"updated_at,omitempty"`
}

type herdrInstallJob struct {
	status      herdrInstallStatus
	running     bool
	completedAt time.Time
	cancel      context.CancelFunc
}

type herdrInstallManager struct {
	mu     sync.Mutex
	jobs   map[[2]int64]*herdrInstallJob
	closed bool
	wg     sync.WaitGroup
}

func (m *herdrInstallManager) forget(match func([2]int64) bool) {
	m.mu.Lock()
	var cancels []context.CancelFunc
	for k, j := range m.jobs {
		if match(k) {
			if j.cancel != nil {
				cancels = append(cancels, j.cancel)
			}
			delete(m.jobs, k)
		}
	}
	m.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func (m *herdrInstallManager) shutdown() {
	m.mu.Lock()
	m.closed = true
	var cancels []context.CancelFunc
	for _, j := range m.jobs {
		if j.cancel != nil {
			cancels = append(cancels, j.cancel)
		}
	}
	m.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	m.wg.Wait()
}

func (s *Server) forgetHostHerdrInstall(ownerID, hostID int64) {
	s.herdrInstall.forget(func(k [2]int64) bool { return k == [2]int64{ownerID, hostID} })
}

func (s *Server) forgetUserHerdrInstall(ownerID int64) {
	s.herdrInstall.forget(func(k [2]int64) bool { return k[0] == ownerID })
}

// clearStaleSucceededHerdrInstall drops a completed succeeded install record
// only when a herdr-missing probe that started AFTER the install completed
// observes that herdr is no longer installed on the host, so an earlier-started
// probe finishing late cannot wipe out a newly succeeded install.
func (s *Server) clearStaleSucceededHerdrInstall(ownerID, hostID int64, probeStartedAt time.Time) {
	if probeStartedAt.IsZero() {
		return
	}
	key := [2]int64{ownerID, hostID}
	s.herdrInstall.mu.Lock()
	if j := s.herdrInstall.jobs[key]; j != nil && !j.running && j.status.State == herdrInstallSucceeded && !j.completedAt.IsZero() && probeStartedAt.After(j.completedAt) {
		delete(s.herdrInstall.jobs, key)
	}
	s.herdrInstall.mu.Unlock()
}

func (s *Server) initHerdrDist() {
	if s.cfg == nil || s.cfg.HerdrDir == "" {
		return
	}
	d, err := herdr.LoadDist(s.cfg.HerdrDir)
	if err != nil {
		if s.log != nil {
			s.log.Info("herdr binaries unavailable; one-click herdr installation disabled", "dir", s.cfg.HerdrDir, "err", err)
		}
		return
	}
	s.herdrDist = d
	if s.log != nil {
		s.log.Info("herdr binaries loaded", "dir", s.cfg.HerdrDir, "version", d.Version, "platforms", len(d.Binaries))
	}
}

// SetHerdrDist sets the bundled herdr distribution (for tests).
func (s *Server) SetHerdrDist(d *herdr.Dist) {
	s.herdrDist = d
}

func formatHerdrHostTarget(h *store.Host) string {
	if h == nil || h.Address == "" {
		return ""
	}
	base := h.Address
	if h.Port != 0 && h.Port != 22 {
		base += ":" + strconv.Itoa(h.Port)
	}
	if h.Username != "" {
		return h.Username + "@" + base
	}
	return base
}

func (s *Server) herdrInstallBaseStatus(h *store.Host) herdrInstallStatus {
	st := herdrInstallStatus{
		Available: s.herdrDist != nil,
		Target:    formatHerdrHostTarget(h),
		State:     herdrInstallIdle,
	}
	if h != nil {
		st.Version = h.Version
	}
	if s.herdrDist != nil {
		st.BundledVersion = s.herdrDist.Version
	}
	return st
}

// GET /api/hosts/{id}/install-herdr
func (s *Server) apiGetHerdrInstall(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	u := currentUser(r)
	key := [2]int64{u.ID, h.ID}

	s.herdrInstall.mu.Lock()
	j := s.herdrInstall.jobs[key]
	// If the host's cached capabilities report herdr is missing from a probe
	// strictly newer than this install's completion time, discard the stale
	// succeeded record so installation is offered again instead of staying stuck
	// on "herdr installed". Earlier-started probes (CheckedAt <= completedAt) do
	// not clear it.
	if j != nil && !j.running && j.status.State == herdrInstallSucceeded &&
		!j.completedAt.IsZero() &&
		h.Capabilities != nil && h.Capabilities.Herdr == store.CapMissing &&
		h.Capabilities.CheckedAt > j.completedAt.Unix() {
		delete(s.herdrInstall.jobs, key)
		j = nil
	}
	var st herdrInstallStatus
	if j != nil {
		st = j.status
		st.Available = s.herdrDist != nil
		st.Target = formatHerdrHostTarget(h)
		st.Version = h.Version
		if s.herdrDist != nil {
			st.BundledVersion = s.herdrDist.Version
		}
	} else {
		st = s.herdrInstallBaseStatus(h)
	}
	s.herdrInstall.mu.Unlock()

	writeJSON(w, http.StatusOK, st)
}

type installHerdrBody struct {
	Password          string `json:"password,omitempty"`
	AcceptFingerprint string `json:"accept_fingerprint,omitempty"`
	VerifyFirstUse    bool   `json:"verify_first_use,omitempty"`
	KeepCorrald       *bool  `json:"keep_corrald,omitempty"`
	Replace           bool   `json:"replace,omitempty"`
	ExpectedVersion   *int64 `json:"expected_version,omitempty"`
}

// POST /api/hosts/{id}/install-herdr
func (s *Server) apiInstallHerdr(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	var b installHerdrBody
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "the request could not be read")
			return
		}
	}
	if b.ExpectedVersion != nil && *b.ExpectedVersion != h.Version {
		writeHostChanged(w)
		return
	}
	dist := s.herdrDist
	if dist == nil {
		writeError(w, http.StatusServiceUnavailable, herdr.ErrCodeUnavailable, "herdr installer packages are not available on this gateway")
		return
	}

	u := currentUser(r)
	ctx := r.Context()

	// Build SSH target credentials before launching the background installation.
	// Temporary passwords for auth="ask" hosts are never persisted or audited.
	target := sshx.Target{Address: h.Address, Port: h.Port, User: h.Username}
	switch h.Auth {
	case store.AuthAsk:
		if b.Password == "" {
			writeError(w, http.StatusConflict, "password_required", "enter the password for this host")
			return
		}
		target.Password = b.Password
	case store.AuthPassword, store.AuthKey:
		if h.CredentialID == nil {
			writeError(w, http.StatusConflict, "credential_missing", "this host has no saved credential; edit the host")
			return
		}
		_, sec, err := s.openCredential(ctx, u.ID, *h.CredentialID)
		if err != nil {
			if errors.Is(err, vault.ErrDecrypt) {
				writeError(w, http.StatusConflict, "credential_unreadable", "stored credential cannot be decrypted; please re-enter it")
				return
			}
			s.internalError(w, r, err)
			return
		}
		target.Password = sec.Password
		target.PrivateKey = []byte(sec.PrivateKey)
		target.Passphrase = []byte(sec.Passphrase)
	}

	key := [2]int64{u.ID, h.ID}
	opID := installNonce()

	s.herdrInstall.mu.Lock()
	if s.herdrInstall.closed {
		s.herdrInstall.mu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "restarting", "the gateway is restarting; try again in a moment")
		return
	}
	if cur := s.herdrInstall.jobs[key]; cur != nil && cur.running {
		s.herdrInstall.mu.Unlock()
		writeError(w, http.StatusConflict, "install_in_progress", "herdr installation is already in progress for this host")
		return
	}
	if s.herdrInstall.jobs == nil {
		s.herdrInstall.jobs = map[[2]int64]*herdrInstallJob{}
	}
	jobCtx, cancel := context.WithTimeout(context.Background(), herdrInstallTimeout)
	initial := herdrInstallStatus{
		Available:      true,
		BundledVersion: dist.Version,
		Target:         formatHerdrHostTarget(h),
		Version:        h.Version,
		State:          herdrInstallRunning,
		Step:           "connecting",
		OpID:           opID,
		UpdatedAt:      time.Now().Unix(),
	}
	job := &herdrInstallJob{
		status:  initial,
		running: true,
		cancel:  cancel,
	}
	s.herdrInstall.jobs[key] = job
	s.herdrInstall.wg.Add(1)
	s.herdrInstall.mu.Unlock()

	hostCopy := *h
	auditIP := s.clientIP(r)
	auditTarget := hostTarget(h)
	acceptFP := strings.TrimSpace(b.AcceptFingerprint)
	verifyFirstUse := b.VerifyFirstUse
	keepCorrald := b.KeepCorrald != nil && *b.KeepCorrald
	replace := b.Replace
	userID := u.ID

	s.audit(r, "host.install_herdr", auditTarget, map[string]any{
		"host":           h.ID,
		"op_id":          opID,
		"phase":          "start",
		"replace":        replace,
		"target_version": dist.Version,
	})

	go func() {
		defer s.herdrInstall.wg.Done()
		defer cancel()
		s.runHerdrInstallJob(jobCtx, key, job, &hostCopy, userID, auditIP, auditTarget, target, dist, opID, acceptFP, verifyFirstUse, keepCorrald, replace)
	}()

	writeJSON(w, http.StatusAccepted, initial)
}

func (s *Server) updateHerdrJob(key [2]int64, job *herdrInstallJob, fn func(*herdrInstallStatus)) {
	s.herdrInstall.mu.Lock()
	defer s.herdrInstall.mu.Unlock()
	if s.herdrInstall.jobs[key] != job {
		return
	}
	fn(&job.status)
	job.status.UpdatedAt = time.Now().Unix()
}

func (s *Server) finishHerdrJob(key [2]int64, job *herdrInstallJob, fn func(*herdrInstallStatus)) {
	s.herdrInstall.mu.Lock()
	defer s.herdrInstall.mu.Unlock()
	if s.herdrInstall.jobs[key] != job {
		return
	}
	fn(&job.status)
	now := time.Now()
	job.status.UpdatedAt = now.Unix()
	if job.status.State == herdrInstallSucceeded {
		job.completedAt = now
	}
	job.running = false
	job.cancel = nil
}

func (s *Server) auditHerdrDone(userID int64, ip, target string, detail map[string]any) {
	actx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	uid := userID
	_ = s.store.Audit(actx, &uid, "", "host.install_herdr", target, ip, detail)
}

func (s *Server) runHerdrInstallJob(
	ctx context.Context,
	key [2]int64,
	job *herdrInstallJob,
	h *store.Host,
	userID int64,
	auditIP, auditTarget string,
	target sshx.Target,
	dist *herdr.Dist,
	opID, acceptFP string,
	verifyFirstUse, keepCorrald, replace bool,
) {
	// Resolve jump host if configured.
	jt, _, err := s.jumpTarget(ctx, h)
	if err != nil {
		code := "jump_failed"
		detail := jumpProblem(err)
		if detail == "" {
			detail = "jump host unavailable"
		}
		s.finishHerdrJob(key, job, func(st *herdrInstallStatus) {
			st.State = herdrInstallFailed
			st.Error = code
			st.Detail = detail
		})
		s.auditHerdrDone(userID, auditIP, auditTarget, map[string]any{
			"host": h.ID, "op_id": opID, "phase": "done", "ok": false, "error": code,
		})
		return
	}
	target.Jump = jt
	target.Verify = func(seen *sshx.Pinned) error {
		return s.verifyHostKeyWithFirstUse(ctx, h, seen, acceptFP, verifyFirstUse)
	}

	dialed, err := sshx.Dial(ctx, s.guard, target)
	// Wipe in-memory credentials immediately after dialing.
	target.Password = ""
	clear(target.PrivateKey)
	clear(target.Passphrase)

	if err != nil {
		code, detail, expected, got := classifyHerdrDialError(err)
		var hk *sshx.HostKeyChangedError
		if code == "jump_failed" && errors.As(err, &hk) {
			if h.JumpHostID != nil {
				s.freezeCorraldOnHostKeyChanged(ctx, userID, *h.JumpHostID)
			}
			s.freezeCorraldOnHostKeyChanged(ctx, userID, h.ID)
		}
		corraldOn := code == "host_key_changed" && s.hasCorraldAuthForRotation(ctx, userID, h.ID, expected)
		if code == "host_key_changed" {
			s.freezeCorraldOnHostKeyChanged(ctx, userID, h.ID)
		}
		s.finishHerdrJob(key, job, func(st *herdrInstallStatus) {
			st.State = herdrInstallFailed
			st.Error = code
			st.Detail = detail
			st.Expected = expected
			st.Got = got
			st.CorraldEnabled = corraldOn
		})
		s.auditHerdrDone(userID, auditIP, auditTarget, map[string]any{
			"host": h.ID, "op_id": opID, "phase": "done", "ok": false, "error": code,
		})
		return
	}
	defer dialed.Client.Close()

	ok, accepted, kerr := s.trustHostKey(ctx, h, dialed.SeenKey, acceptFP)
	if kerr != nil || !ok {
		if kerr == nil {
			kerr = errHostKeyRejected
		}
		code, detail, expected, got := classifyHerdrDialError(kerr)
		corraldOn := code == "host_key_changed" && s.hasCorraldAuthForRotation(ctx, userID, h.ID, expected)
		if code == "host_key_changed" {
			s.freezeCorraldOnHostKeyChanged(ctx, userID, h.ID)
		}
		s.finishHerdrJob(key, job, func(st *herdrInstallStatus) {
			st.State = herdrInstallFailed
			st.Error = code
			st.Detail = detail
			st.Expected = expected
			st.Got = got
			st.CorraldEnabled = corraldOn
		})
		s.auditHerdrDone(userID, auditIP, auditTarget, map[string]any{
			"host": h.ID, "op_id": opID, "phase": "done", "ok": false, "error": code,
		})
		return
	}
	if accepted {
		actx, acancel := context.WithTimeout(context.Background(), 5*time.Second)
		uid := userID
		_ = s.store.Audit(actx, &uid, "", "hostkey.accept", auditTarget, auditIP, map[string]any{"fingerprint": dialed.SeenKey.Fingerprint})
		acancel()
		s.applyHostKeyRotation(ctx, userID, h.ID, dialed.SeenKey.Fingerprint, keepCorrald)
	}

	res, ierr := herdr.Install(ctx, dialed.Client, dist, herdr.InstallOptions{
		Replace: replace,
		OnStep: func(step string) {
			s.updateHerdrJob(key, job, func(st *herdrInstallStatus) {
				st.Step = step
			})
		},
	})
	if ierr != nil {
		safeOS := herdr.FriendlyOS(ierr.OS)
		safeArch := herdr.NormalizeArch(ierr.Arch)
		safeMachine := herdr.AllowlistedMachine(ierr.Machine)
		s.finishHerdrJob(key, job, func(st *herdrInstallStatus) {
			st.State = herdrInstallFailed
			st.Error = ierr.Code
			st.Detail = ierr.Detail
			st.OS = safeOS
			st.Arch = safeArch
			st.Machine = safeMachine
			st.ExistingVersion = ierr.ExistingVersion
			st.CanReplace = ierr.CanReplace
		})
		auditDetail := map[string]any{
			"host": h.ID, "op_id": opID, "phase": "done", "ok": false,
			"error": ierr.Code,
		}
		if aos := herdr.AuditOS(ierr.OS); aos != "" {
			auditDetail["os"] = aos
		}
		if aarch := herdr.AuditArch(ierr.Arch); aarch != "" {
			auditDetail["arch"] = aarch
		}
		s.auditHerdrDone(userID, auditIP, auditTarget, auditDetail)
		return
	}

	// Refresh cached host capabilities over the same SSH connection so the host's
	// experience level updates immediately and OpenPicker sees herdr.
	s.updateHerdrJob(key, job, func(st *herdrInstallStatus) {
		st.Step = "refreshing"
	})
	caps := probeHostCapabilities(ctx, dialed.Client, time.Now().Unix(), h.TmuxSocket)
	if caps == nil {
		caps = &store.HostCapabilities{CheckedAt: time.Now().Unix()}
	}
	caps.Herdr = store.CapInstalled
	if caps.HerdrVersion == "" {
		caps.HerdrVersion = res.InstalledVersion
	}
	if caps.OS == "" {
		caps.OS = res.OS
	}
	if caps.Arch == "" {
		caps.Arch = res.Arch
	}
	if caps.Machine == "" {
		caps.Machine = res.Machine
	}
	if caps.Distro == "" {
		caps.Distro = res.Distro
	}

	bg, cancelBg := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelBg()
	s.maybeCacheHostCapabilities(bg, userID, h.ID, h, caps, time.Time{})
	s.picks.dropHost(userID, h.ID)

	var updatedHost *store.Host
	if reloaded, rerr := s.store.Host(bg, userID, h.ID); rerr == nil {
		s.enrichHosts(bg, userID, reloaded)
		updatedHost = reloaded
	}

	safeOS := herdr.FriendlyOS(res.OS)
	safeArch := herdr.NormalizeArch(res.Arch)
	safeMachine := herdr.AllowlistedMachine(res.Machine)
	s.finishHerdrJob(key, job, func(st *herdrInstallStatus) {
		st.State = herdrInstallSucceeded
		st.Step = "done"
		st.InstalledVersion = res.InstalledVersion
		st.InstalledPath = res.InstalledPath
		st.OS = safeOS
		st.Arch = safeArch
		st.Machine = safeMachine
		st.Distro = res.Distro
		st.Capabilities = caps
		st.Host = updatedHost
	})
	s.auditHerdrDone(userID, auditIP, auditTarget, map[string]any{
		"host":     h.ID,
		"op_id":    opID,
		"phase":    "done",
		"ok":       true,
		"version":  res.InstalledVersion,
		"os":       herdr.AuditOS(res.OS),
		"arch":     herdr.AuditArch(res.Arch),
		"replaced": res.Replaced,
	})
}

func classifyHerdrDialError(err error) (code, detail, expected, got string) {
	var hk *sshx.HostKeyChangedError
	var hku *sshx.HostKeyUnknownError
	var je *sshx.JumpError
	switch {
	case errors.As(err, &je):
		return "jump_failed", jumpReason(err), "", ""
	case errors.As(err, &hk):
		return "host_key_changed", "host key changed", hk.Expected, hk.Got
	case errors.As(err, &hku):
		return "host_key_unknown", "host key not yet trusted", "", hku.Got
	case errors.Is(err, netguard.ErrForbidden):
		return "target_forbidden", "host address is outside allowed networks", "", ""
	case errors.Is(err, sshx.ErrInteractiveAuthRequired):
		return "auth_interactive_required", "interactive authentication required", "", ""
	case errors.Is(err, sshx.ErrAuthNotOffered):
		return "auth_not_offered", "authentication method not offered", "", ""
	case errors.Is(err, sshx.ErrAuthFailed):
		return "auth_failed", "authentication failed", "", ""
	default:
		return "connect_failed", failureReason(err), "", ""
	}
}
