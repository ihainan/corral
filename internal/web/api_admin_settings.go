package web

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/sshx"
)

// Commit is the git commit hash built into the gateway binary (set by cmd/corral).
var Commit = ""

const diskUsageDefaultTTL = 60 * time.Second

func buildCommit() string {
	if c := strings.TrimSpace(Commit); c != "" && c != "unknown" {
		return c
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && s.Value != "" {
				v := s.Value
				if len(v) > 12 {
					v = v[:12]
				}
				return v
			}
		}
	}
	return ""
}

type adminSystemStatusView struct {
	Version              string          `json:"version"`
	Commit               string          `json:"commit"`
	StartedAt            int64           `json:"started_at"`
	UptimeSeconds        int64           `json:"uptime_seconds"`
	DataDirBytes         int64           `json:"data_dir_bytes"`
	RecordingsDirBytes   int64           `json:"recordings_dir_bytes"`
	DiskUsageUpdatedAt   int64           `json:"disk_usage_updated_at,omitempty"`
	DiskUsageCalculating bool            `json:"disk_usage_calculating"`
	OnlineSessions       int             `json:"online_sessions"`
	CorraldEnabled       bool            `json:"corrald_enabled"`
	CorraldAvailable     bool            `json:"corrald_available"`
	WebhookPrefixes      []string        `json:"webhook_prefixes"`
	SSOConfigured        bool            `json:"sso_configured"`
	SSOLastFailure       *ssoFailureView `json:"sso_last_failure,omitempty"`
}

type adminSystemSettingsResponse struct {
	Status   adminSystemStatusView `json:"status"`
	Settings []adminSettingView    `json:"settings"`
}

// diskUsageCache computes DataDir and RecordingsDir sizes asynchronously in a
// single cancellable directory walk, caching results for ttl with single-flight
// refresh so GET/PUT/DELETE endpoints never block on large directories.
type diskUsageCache struct {
	dataDir string
	recDir  string
	ttl     time.Duration

	mu              sync.Mutex
	dataBytes       int64
	recordingsBytes int64
	updatedAt       time.Time
	computing       bool
	closed          bool
	walkFn          func(ctx context.Context, dataDir, recDir string) (int64, int64, error)

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newDiskUsageCache(dataDir, recDir string, ttl time.Duration) *diskUsageCache {
	if ttl <= 0 {
		ttl = diskUsageDefaultTTL
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &diskUsageCache{
		dataDir: dataDir,
		recDir:  recDir,
		ttl:     ttl,
		ctx:     ctx,
		cancel:  cancel,
		walkFn:  walkDiskUsage,
	}
	c.triggerRefreshIfStale()
	return c
}

func (c *diskUsageCache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.cancel()
	c.wg.Wait()
}

func (c *diskUsageCache) Snapshot(triggerRefresh bool) (dataBytes, recBytes int64, updatedAt int64, calculating bool) {
	if c == nil {
		return 0, 0, 0, false
	}
	if triggerRefresh {
		c.triggerRefreshIfStale()
	}
	c.mu.Lock()
	dataBytes = c.dataBytes
	recBytes = c.recordingsBytes
	if !c.updatedAt.IsZero() {
		updatedAt = c.updatedAt.Unix()
	}
	calculating = c.computing
	c.mu.Unlock()
	return dataBytes, recBytes, updatedAt, calculating
}

func (c *diskUsageCache) triggerRefreshIfStale() {
	if c == nil || c.dataDir == "" {
		return
	}
	c.mu.Lock()
	if c.closed || c.computing || (!c.updatedAt.IsZero() && time.Since(c.updatedAt) < c.ttl) {
		c.mu.Unlock()
		return
	}
	c.computing = true
	walk := c.walkFn
	c.wg.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.wg.Done()
		dataBytes, recBytes, err := walk(c.ctx, c.dataDir, c.recDir)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.computing = false
		if err == nil && c.ctx.Err() == nil {
			c.dataBytes = dataBytes
			c.recordingsBytes = recBytes
			c.updatedAt = time.Now()
		}
	}()
}

// walkDiskUsage walks dataDir once, summing regular non-symlink files for both
// dataDir and recDir (when recDir is inside dataDir) and respecting ctx cancel.
func walkDiskUsage(ctx context.Context, dataDir, recDir string) (int64, int64, error) {
	if dataDir == "" {
		return 0, 0, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if _, err := os.Lstat(dataDir); err != nil {
		return 0, 0, nil
	}
	cleanData := filepath.Clean(dataDir)
	cleanRec := ""
	recPrefix := ""
	recInsideData := false
	if recDir != "" {
		cleanRec = filepath.Clean(recDir)
		recPrefix = cleanRec + string(filepath.Separator)
		recInsideData = cleanRec == cleanData || strings.HasPrefix(cleanRec, cleanData+string(filepath.Separator))
	}
	var dataTotal, recTotal int64
	err := filepath.WalkDir(cleanData, func(path string, d fs.DirEntry, werr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if werr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
			sz := info.Size()
			dataTotal += sz
			if recInsideData && (path == cleanRec || strings.HasPrefix(path, recPrefix)) {
				recTotal += sz
			}
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	if cleanRec != "" && !recInsideData {
		if _, serr := os.Lstat(cleanRec); serr == nil {
			err = filepath.WalkDir(cleanRec, func(_ string, d fs.DirEntry, werr error) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				if werr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
					return nil
				}
				if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
					recTotal += info.Size()
				}
				return nil
			})
			if err != nil {
				return 0, 0, err
			}
		}
	}
	return dataTotal, recTotal, nil
}

func (s *Server) buildSystemStatus(refreshDisk bool) adminSystemStatusView {
	uptime := int64(time.Since(s.startedAt).Seconds())
	if uptime < 0 {
		uptime = 0
	}
	var dataBytes, recBytes, diskUpdatedAt int64
	var diskCalculating bool
	if s.diskUsage != nil {
		dataBytes, recBytes, diskUpdatedAt, diskCalculating = s.diskUsage.Snapshot(refreshDisk)
	}
	online := 0
	if s.terms != nil {
		online = len(s.terms.ActiveAll())
	}
	webhookPrefixes := []string{}
	if s.notifier != nil {
		webhookPrefixes = s.notifier.WebhookPrefixes()
	}
	corraldMgr := s.CorraldManager()
	return adminSystemStatusView{
		Version:              Version,
		Commit:               buildCommit(),
		StartedAt:            s.startedAt.Unix(),
		UptimeSeconds:        uptime,
		DataDirBytes:         dataBytes,
		RecordingsDirBytes:   recBytes,
		DiskUsageUpdatedAt:   diskUpdatedAt,
		DiskUsageCalculating: diskCalculating,
		OnlineSessions:       online,
		CorraldEnabled:       !s.corraldAdminDisabled(),
		CorraldAvailable:     corraldMgr != nil && corraldMgr.Available(),
		WebhookPrefixes:      webhookPrefixes,
		SSOConfigured:        s.oidc != nil,
		SSOLastFailure:       s.lastSSOFailure(),
	}
}

func (s *Server) applySystemSettingsSnapshot(ctx context.Context, prev, next resolvedSettings, syncSSHMax bool) {
	if s.auth != nil {
		s.auth.SetTimeouts(next.loginIdleTimeout, next.loginMaxAge)
	}
	if next.loginMaxAge != prev.loginMaxAge || next.loginIdleTimeout != prev.loginIdleTimeout {
		s.notifyLoginTimeoutsChanged()
	}
	if s.terms != nil {
		s.terms.SetDetachTimeout(next.detachTimeout)
		s.terms.SetMaxPerUser(next.maxSessionsPerUser)
	}
	if syncSSHMax {
		sshx.SetMaxSessionChannels(next.sshMaxSessions)
	}
	if s.notifier != nil {
		s.notifier.SetWebhookChinese(strings.HasPrefix(strings.ToLower(next.defaultLanguage), "zh"))
		if next.webhookPrefixesManaged || prev.webhookPrefixesManaged || next.webhookPrefixes != prev.webhookPrefixes {
			_ = s.notifier.SetWebhookPrefixes(splitWebhookPrefixLines(next.webhookPrefixes))
		}
	}
	if mgr := s.CorraldManager(); mgr != nil {
		mgr.SetAdminDisabled(ctx, !next.corraldEnabled)
	}
}

func (s *Server) writeSettingError(w http.ResponseWriter, r *http.Request, err error) {
	var se *settingError
	if errors.As(err, &se) {
		extra := map[string]any{}
		if se.Field != "" {
			extra["field"] = se.Field
		}
		if se.Env != "" {
			extra["env"] = se.Env
		}
		if len(extra) > 0 {
			writeErrorExtra(w, se.Status, se.Code, se.Message, extra)
		} else {
			writeError(w, se.Status, se.Code, se.Message)
		}
		return
	}
	s.internalError(w, r, err)
}

// GET /api/admin/settings
func (s *Server) apiAdminGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, adminSystemSettingsResponse{
		Status:   s.buildSystemStatus(true),
		Settings: s.sysSettings.Views(),
	})
}

// PUT /api/admin/settings
func (s *Server) apiAdminPutSettings(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Values map[string]json.RawMessage `json:"values"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if len(b.Values) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "values is required")
		return
	}
	me := currentUser(r)
	var actorID *int64
	if me != nil {
		id := me.ID
		actorID = &id
	}
	changes, before, after, err := s.sysSettings.Update(r.Context(), b.Values, actorID)
	if err != nil {
		s.writeSettingError(w, r, err)
		return
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	for _, ch := range changes {
		s.audit(r.WithContext(bg), "settings.update", ch.Key, map[string]any{
			"key": ch.Key,
			"old": ch.OldVal,
			"new": ch.NewVal,
		})
	}
	if after.loginMaxAge != before.loginMaxAge {
		s.syncSessionCookieExpiry(w, r.WithContext(bg), s.sessionCookie(r), loginHash(r))
	}
	writeJSON(w, http.StatusOK, adminSystemSettingsResponse{
		Status:   s.buildSystemStatus(false),
		Settings: s.sysSettings.Views(),
	})
}

// DELETE /api/admin/settings/{key}
func (s *Server) apiAdminResetSetting(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.PathValue("key"))
	if key == "" {
		writeError(w, http.StatusNotFound, "not_found", "unknown setting")
		return
	}
	change, existed, before, after, err := s.sysSettings.Reset(r.Context(), key)
	if err != nil {
		s.writeSettingError(w, r, err)
		return
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	if existed && change != nil {
		s.audit(r.WithContext(bg), "settings.reset", change.Key, map[string]any{
			"key": change.Key,
			"old": change.OldVal,
			"new": change.NewVal,
		})
	}
	if after.loginMaxAge != before.loginMaxAge {
		s.syncSessionCookieExpiry(w, r.WithContext(bg), s.sessionCookie(r), loginHash(r))
	}
	writeJSON(w, http.StatusOK, adminSystemSettingsResponse{
		Status:   s.buildSystemStatus(false),
		Settings: s.sysSettings.Views(),
	})
}
