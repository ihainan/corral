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
	"time"

	"github.com/ihainan/corral/internal/sshx"
)

// Commit is the git commit hash built into the gateway binary (set by cmd/corral).
var Commit = ""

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
	Version            string `json:"version"`
	Commit             string `json:"commit"`
	StartedAt          int64  `json:"started_at"`
	UptimeSeconds      int64  `json:"uptime_seconds"`
	DataDirBytes       int64  `json:"data_dir_bytes"`
	RecordingsDirBytes int64  `json:"recordings_dir_bytes"`
	OnlineSessions     int    `json:"online_sessions"`
	CorraldEnabled     bool   `json:"corrald_enabled"`
	CorraldAvailable   bool   `json:"corrald_available"`
}

type adminSystemSettingsResponse struct {
	Status   adminSystemStatusView `json:"status"`
	Settings []adminSettingView    `json:"settings"`
}

func dirSizeBytes(root string) int64 {
	if root == "" {
		return 0
	}
	if _, err := os.Lstat(root); err != nil {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func (s *Server) buildSystemStatus() adminSystemStatusView {
	uptime := int64(time.Since(s.startedAt).Seconds())
	if uptime < 0 {
		uptime = 0
	}
	var dataBytes, recBytes int64
	if s.cfg != nil && s.cfg.DataDir != "" {
		dataBytes = dirSizeBytes(s.cfg.DataDir)
		recBytes = dirSizeBytes(s.recordingsDir())
	}
	online := 0
	if s.terms != nil {
		online = len(s.terms.RunningAll())
	}
	return adminSystemStatusView{
		Version:            Version,
		Commit:             buildCommit(),
		StartedAt:          s.startedAt.Unix(),
		UptimeSeconds:      uptime,
		DataDirBytes:       dataBytes,
		RecordingsDirBytes: recBytes,
		OnlineSessions:     online,
		CorraldEnabled:     !s.corraldAdminDisabled(),
		CorraldAvailable:   s.corrald != nil && s.corrald.Available(),
	}
}

func (s *Server) applySystemSettingsToRuntime(ctx context.Context, syncSSHMax bool) {
	if s.sysSettings == nil {
		return
	}
	snap := s.sysSettings.snapshot()
	if s.auth != nil {
		s.auth.SetTimeouts(snap.loginIdleTimeout, snap.loginMaxAge)
	}
	if s.terms != nil {
		s.terms.SetDetachTimeout(snap.detachTimeout)
		s.terms.SetMaxPerUser(snap.maxSessionsPerUser)
	}
	if syncSSHMax {
		sshx.SetMaxSessionChannels(snap.sshMaxSessions)
	}
	if s.notifier != nil {
		s.notifier.SetWebhookChinese(strings.HasPrefix(strings.ToLower(snap.defaultLanguage), "zh"))
	}
	if s.corrald != nil {
		s.corrald.SetAdminDisabled(ctx, !snap.corraldEnabled)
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
		Status:   s.buildSystemStatus(),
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
	changes, err := s.sysSettings.Update(r.Context(), b.Values, actorID)
	if err != nil {
		s.writeSettingError(w, r, err)
		return
	}
	_, sshTouched := b.Values[SettingSSHMaxSessions]
	bg, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	s.applySystemSettingsToRuntime(bg, sshTouched)
	for _, ch := range changes {
		s.audit(r.WithContext(bg), "settings.update", ch.Key, map[string]any{
			"key": ch.Key,
			"old": ch.OldVal,
			"new": ch.NewVal,
		})
	}
	writeJSON(w, http.StatusOK, adminSystemSettingsResponse{
		Status:   s.buildSystemStatus(),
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
	change, existed, err := s.sysSettings.Reset(r.Context(), key)
	if err != nil {
		s.writeSettingError(w, r, err)
		return
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	s.applySystemSettingsToRuntime(bg, key == SettingSSHMaxSessions)
	if existed && change != nil {
		s.audit(r.WithContext(bg), "settings.reset", change.Key, map[string]any{
			"key": change.Key,
			"old": change.OldVal,
			"new": change.NewVal,
		})
	}
	writeJSON(w, http.StatusOK, adminSystemSettingsResponse{
		Status:   s.buildSystemStatus(),
		Settings: s.sysSettings.Views(),
	})
}
