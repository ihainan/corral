package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/sshx"
)

func settingByKey(t *testing.T, respBody map[string]any, key string) map[string]any {
	t.Helper()
	items, ok := respBody["settings"].([]any)
	if !ok {
		t.Fatalf("missing settings array in response: %+v", respBody)
	}
	for _, raw := range items {
		m := raw.(map[string]any)
		if m["key"] == key {
			return m
		}
	}
	t.Fatalf("setting %q not found in response", key)
	return nil
}

func TestAdminSettingsAccessControl(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	anon := &client{h: h}

	// Unauthenticated -> 401
	mustStatus(t, anon.do("GET", "/api/admin/settings", nil), http.StatusUnauthorized, "anon get")
	mustStatus(t, anon.do("PUT", "/api/admin/settings", map[string]any{"values": map[string]any{"upload_max_mb": 50}}), http.StatusUnauthorized, "anon put")
	mustStatus(t, anon.do("DELETE", "/api/admin/settings/upload_max_mb", nil), http.StatusUnauthorized, "anon delete")

	// Regular member -> 403
	mustStatus(t, bob.do("GET", "/api/admin/settings", nil), http.StatusForbidden, "member get")
	mustStatus(t, bob.do("PUT", "/api/admin/settings", map[string]any{"values": map[string]any{"upload_max_mb": 50}}), http.StatusForbidden, "member put")
	mustStatus(t, bob.do("DELETE", "/api/admin/settings/upload_max_mb", nil), http.StatusForbidden, "member delete")

	// Admin -> 200
	r := admin.do("GET", "/api/admin/settings", nil)
	mustStatus(t, r, http.StatusOK, "admin get")
	items := r.json()["settings"].([]any)
	if len(items) != 12 {
		t.Fatalf("expected 12 configurable settings, got %d", len(items))
	}
}

func TestAdminSettingsPriorityAndLocking(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.UploadMaxBytes = 50 << 20
		c.RecordingDays = 14
		c.ForwardDomain = "" // code_server requires CORRAL_FORWARD_DOMAIN + restart
		c.EnvSet = map[string]bool{
			"CORRAL_UPLOAD_MAX_MB": true,
		}
	})
	admin := h.admin()

	// Seed a DB override for an env-locked key to verify env > db > default.
	if err := h.store.SetSystemSetting(t.Context(), SettingUploadMaxMB, "200", nil); err != nil {
		t.Fatal(err)
	}
	h.srv.sysSettings.Reload(t.Context())

	r := admin.do("GET", "/api/admin/settings", nil)
	mustStatus(t, r, http.StatusOK, "get settings")

	// 1. Env wins over DB override and is locked.
	up := settingByKey(t, r.json(), SettingUploadMaxMB)
	if up["value"] != float64(50) || up["source"] != SettingSourceEnv || up["locked"] != true || up["lock_reason"] != SettingLockEnv {
		t.Fatalf("expected env-locked upload_max_mb=50, got %+v", up)
	}
	if got := h.srv.sysSettings.UploadMaxBytes(); got != 50<<20 {
		t.Fatalf("expected cached UploadMaxBytes=50MB, got %d", got)
	}

	// Backend rejects PUT and DELETE on env-locked item with 409 env_override.
	putEnv := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingUploadMaxMB: 120},
	})
	mustStatus(t, putEnv, http.StatusConflict, "put env-locked")
	if putEnv.json()["error"] != "env_override" {
		t.Fatalf("expected env_override, got %+v", putEnv.json())
	}
	delEnv := admin.do("DELETE", "/api/admin/settings/"+SettingUploadMaxMB, nil)
	mustStatus(t, delEnv, http.StatusConflict, "delete env-locked")
	if delEnv.json()["error"] != "env_override" {
		t.Fatalf("expected env_override on delete, got %+v", delEnv.json())
	}

	// 2. code_server without ForwardDomain is locked with restart_required.
	cs := settingByKey(t, r.json(), SettingCodeServer)
	if cs["locked"] != true || cs["lock_reason"] != SettingLockRestartRequired || cs["value"] != false {
		t.Fatalf("expected code_server locked restart_required, got %+v", cs)
	}
	putCS := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingCodeServer: true},
	})
	mustStatus(t, putCS, http.StatusConflict, "put restart_required")
	if putCS.json()["error"] != "restart_required" {
		t.Fatalf("expected restart_required, got %+v", putCS.json())
	}

	// 3. DB override overrides default, and DELETE restores default.
	rd := settingByKey(t, r.json(), SettingRecordingDays)
	if rd["source"] != SettingSourceDefault || rd["locked"] != false {
		t.Fatalf("expected recording_days default unlocked, got %+v", rd)
	}
	putRD := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingRecordingDays: 90},
	})
	mustStatus(t, putRD, http.StatusOK, "put recording_days")
	rdAfter := settingByKey(t, putRD.json(), SettingRecordingDays)
	if rdAfter["value"] != float64(90) || rdAfter["source"] != SettingSourceDB {
		t.Fatalf("expected recording_days=90 source=db, got %+v", rdAfter)
	}
	delRD := admin.do("DELETE", "/api/admin/settings/"+SettingRecordingDays, nil)
	mustStatus(t, delRD, http.StatusOK, "reset recording_days")
	rdReset := settingByKey(t, delRD.json(), SettingRecordingDays)
	if rdReset["value"] != float64(14) || rdReset["source"] != SettingSourceDefault {
		t.Fatalf("expected recording_days reset to base 14 source=default, got %+v", rdReset)
	}
}

func TestAdminSettingsRangeValidationAndAtomicity(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	cases := []struct {
		name   string
		values map[string]any
		want   string
	}{
		{"negative_upload", map[string]any{SettingUploadMaxMB: -5}, "invalid_value"},
		{"zero_upload", map[string]any{SettingUploadMaxMB: 0}, "invalid_value"},
		{"huge_upload", map[string]any{SettingUploadMaxMB: 999999}, "invalid_value"},
		{"float_upload", map[string]any{SettingUploadMaxMB: 12.5}, "invalid_value"},
		{"string_upload", map[string]any{SettingUploadMaxMB: "100"}, "invalid_value"},
		{"negative_recording_days", map[string]any{SettingRecordingDays: -1}, "invalid_value"},
		{"huge_recording_days", map[string]any{SettingRecordingDays: 5000}, "invalid_value"},
		{"ssh_max_too_low", map[string]any{SettingSSHMaxSessions: 2}, "invalid_value"},
		{"ssh_max_too_high", map[string]any{SettingSSHMaxSessions: 2000}, "invalid_value"},
		{"max_sessions_zero", map[string]any{SettingMaxSessionsPerUser: 0}, "invalid_value"},
		{"detach_too_short", map[string]any{SettingDetachTimeout: 10}, "invalid_value"},
		{"detach_too_long", map[string]any{SettingDetachTimeout: 99999999}, "invalid_value"},
		{"idle_too_short", map[string]any{SettingLoginIdleTimeout: 60}, "invalid_value"},
		{"max_age_too_short", map[string]any{SettingLoginMaxAge: 60}, "invalid_value"},
		{"bad_language", map[string]any{SettingDefaultLanguage: "fr-FR"}, "invalid_value"},
		{"bad_bool", map[string]any{SettingRecording: "yes"}, "invalid_value"},
		{"unknown_key", map[string]any{"not_a_real_setting": 1}, "invalid_setting"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := admin.do("PUT", "/api/admin/settings", map[string]any{"values": tc.values})
			mustStatus(t, r, http.StatusBadRequest, tc.name)
			if r.json()["error"] != tc.want {
				t.Fatalf("%s: expected error %q, got %+v", tc.name, tc.want, r.json())
			}
		})
	}

	// Atomicity: one valid + one invalid in the same batch must persist neither.
	r := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingRecordingDays: 45,
			SettingUploadMaxMB:   -10,
		},
	})
	mustStatus(t, r, http.StatusBadRequest, "atomic batch reject")
	if h.srv.sysSettings.RecordingDays() == 45 {
		t.Fatal("valid item in failed batch was persisted")
	}
}

func TestAdminSettingsHotReloadUploadLimit(t *testing.T) {
	// Start with 2 MB upload limit; upload a 1.5 MB payload (succeeds), then
	// lower upload_max_mb to 1 MB via API and verify the same payload is
	// immediately rejected with 413 too_large without restarting.
	h := newHarness(t, func(c *config.Config) {
		c.UploadMaxBytes = 2 << 20
	})
	admin := h.admin()
	srv := h.sshServer(t.TempDir())
	hostID := h.hostFor(admin, srv.Addr.Port)
	openResp := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, openResp, http.StatusCreated, "open session")
	sessID := openResp.json()["id"].(string)

	// Valid PNG header + 1.5 MB payload.
	payload := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{'A'}, 1500*1024)...)

	up1 := admin.upload(sessID, payload)
	mustStatus(t, up1, http.StatusCreated, "upload under 2MB limit")

	// Hot-update upload_max_mb to 1 MB.
	put := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingUploadMaxMB: 1},
	})
	mustStatus(t, put, http.StatusOK, "lower upload_max_mb to 1")

	// Bootstrap immediately reflects 1 MB.
	boot := admin.do("GET", "/api/bootstrap", nil)
	mustStatus(t, boot, http.StatusOK, "bootstrap")
	if boot.json()["upload_max_bytes"] != float64(1<<20) {
		t.Fatalf("expected bootstrap upload_max_bytes=%d, got %v", 1<<20, boot.json()["upload_max_bytes"])
	}

	// Upload immediately rejected with 413 too_large.
	up2 := admin.upload(sessID, payload)
	mustStatus(t, up2, http.StatusRequestEntityTooLarge, "upload over new 1MB limit")
	if up2.json()["error"] != "too_large" {
		t.Fatalf("expected too_large, got %+v", up2.json())
	}

	// Raise back to 3 MB -> upload succeeds immediately again.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingUploadMaxMB: 3},
	}), http.StatusOK, "raise upload_max_mb to 3")
	up3 := admin.upload(sessID, payload)
	mustStatus(t, up3, http.StatusCreated, "upload after raising limit to 3MB")
}

func TestAdminSettingsHotReloadRecordingAndRuntime(t *testing.T) {
	origSSHMax := sshx.GetMaxSessionChannels()
	t.Cleanup(func() { sshx.SetMaxSessionChannels(origSSHMax) })

	dataDir := t.TempDir()
	h := newHarness(t, func(c *config.Config) {
		c.DataDir = dataDir
		c.Recording = false
		c.ForwardDomain = "fwd.example.com"
		c.CodeServer = true
		c.CodeServerSHA256 = map[string]string{"amd64": strings.Repeat("a", 64)}
	})
	// Wire a real notifier so we can verify default_language hot-updates WebhookChinese.
	notif, err := notify.New(t.Context(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		Subscriber:     h.cfg.Origin(),
		WebhookChinese: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.srv.notifier = notif

	admin := h.admin()
	srv := h.sshServer(t.TempDir())
	hostID1 := h.hostFor(admin, srv.Addr.Port)
	hostID2 := h.hostFor(admin, srv.Addr.Port)
	hostID3 := h.hostFor(admin, srv.Addr.Port)

	// Session opened while recording=false is NOT recorded.
	s1 := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID1})
	mustStatus(t, s1, http.StatusCreated, "open session 1")
	if s1.json()["recording"] != false {
		t.Fatalf("expected session 1 not recorded, got %+v", s1.json())
	}

	// Hot-enable recording + update runtime settings in one batch.
	put := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingRecording:          true,
			SettingRecordingDays:      60,
			SettingRecordingMaxMB:     50,
			SettingMaxSessionsPerUser: 12,
			SettingSSHMaxSessions:     15,
			SettingDetachTimeout:      7200,
			SettingLoginIdleTimeout:   3600,
			SettingLoginMaxAge:        86400,
			SettingDefaultLanguage:    "zh-CN",
			SettingCodeServer:         false,
			SettingCorraldEnabled:     false,
		},
	})
	mustStatus(t, put, http.StatusOK, "hot update batch")

	// Session opened now IS recorded immediately.
	s2 := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID2})
	mustStatus(t, s2, http.StatusCreated, "open session 2")
	if s2.json()["recording"] != true {
		t.Fatalf("expected session 2 recorded after hot toggle, got %+v", s2.json())
	}
	sess2ID := s2.json()["id"].(string)

	// Runtime components updated immediately.
	if h.terms.MaxPerUser() != 12 {
		t.Fatalf("expected MaxPerUser=12, got %d", h.terms.MaxPerUser())
	}
	if h.terms.DetachTimeout() != 2*time.Hour {
		t.Fatalf("expected DetachTimeout=2h, got %v", h.terms.DetachTimeout())
	}
	if sshx.GetMaxSessionChannels() != 15 {
		t.Fatalf("expected sshx MaxSessionChannels=15, got %d", sshx.GetMaxSessionChannels())
	}
	idle, maxAge := h.auth.Timeouts()
	if idle != time.Hour || maxAge != 24*time.Hour {
		t.Fatalf("expected auth timeouts 1h/24h, got %v/%v", idle, maxAge)
	}
	if !notif.WebhookChinese() {
		t.Fatal("expected notifier WebhookChinese=true for zh-CN")
	}
	if !h.srv.corraldAdminDisabled() {
		t.Fatal("expected corrald disabled after hot toggle")
	}

	// VS Code endpoint immediately disabled.
	codeResp := admin.do("GET", "/api/hosts/1/code", nil)
	mustStatus(t, codeResp, http.StatusNotFound, "code disabled")
	if codeResp.json()["error"] != "code_disabled" {
		t.Fatalf("expected code_disabled, got %+v", codeResp.json())
	}

	// Security policy view immediately reflects new login timeouts.
	pol := admin.do("GET", "/api/admin/security-policy", nil)
	mustStatus(t, pol, http.StatusOK, "security policy")
	if pol.json()["login_idle_timeout_seconds"] != float64(3600) || pol.json()["login_max_age_seconds"] != float64(86400) {
		t.Fatalf("unexpected security policy timeouts: %+v", pol.json())
	}

	// Turning recording back off does not stop session 2 that is already recording.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingRecording: false},
	}), http.StatusOK, "turn recording off")
	s3 := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID3})
	mustStatus(t, s3, http.StatusCreated, "open session 3")
	if s3.json()["recording"] != false {
		t.Fatalf("expected session 3 not recorded after toggle off, got %+v", s3.json())
	}
	mustStatus(t, admin.do("DELETE", "/api/sessions/"+sess2ID, nil), http.StatusOK, "close session 2")
	waitFinished(t, h, sess2ID)
}

func TestAdminSettingsAuditAndFilter(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	// Update a setting, then reset it.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingRecordingDays: 45},
	}), http.StatusOK, "update recording_days")
	mustStatus(t, admin.do("DELETE", "/api/admin/settings/"+SettingRecordingDays, nil), http.StatusOK, "reset recording_days")

	// Filter audit log by kind=settings.
	r := admin.do("GET", "/api/admin/audit?kind=settings", nil)
	mustStatus(t, r, http.StatusOK, "audit kind=settings")
	var entries []map[string]any
	if err := json.Unmarshal(r.Body, &entries); err != nil {
		t.Fatalf("decode audit: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 settings audit entries, got %d: %s", len(entries), r.Body)
	}
	// Newest first: reset, then update.
	if entries[0]["action"] != "settings.reset" || entries[0]["target"] != SettingRecordingDays {
		t.Fatalf("unexpected reset audit entry: %+v", entries[0])
	}
	resetDetail := entries[0]["detail"].(map[string]any)
	if resetDetail["old"] != float64(45) || resetDetail["new"] != float64(30) {
		t.Fatalf("unexpected reset detail: %+v", resetDetail)
	}
	if entries[1]["action"] != "settings.update" || entries[1]["target"] != SettingRecordingDays {
		t.Fatalf("unexpected update audit entry: %+v", entries[1])
	}
	updDetail := entries[1]["detail"].(map[string]any)
	if updDetail["old"] != float64(30) || updDetail["new"] != float64(45) {
		t.Fatalf("unexpected update detail: %+v", updDetail)
	}

	// Ensure kind=other excludes settings.* entries.
	other := admin.do("GET", "/api/admin/audit?kind=other", nil)
	mustStatus(t, other, http.StatusOK, "audit kind=other")
	if strings.Contains(string(other.Body), "settings.update") || strings.Contains(string(other.Body), "settings.reset") {
		t.Fatalf("settings entries should not appear in kind=other: %s", other.Body)
	}
}

func TestAdminSettingsStatusPanelData(t *testing.T) {
	dataDir := t.TempDir()
	recDir := filepath.Join(dataDir, "recordings")
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "sample.bin"), bytes.Repeat([]byte{'x'}, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, "rec1.cast.gz"), bytes.Repeat([]byte{'y'}, 2048), 0o600); err != nil {
		t.Fatal(err)
	}

	origVer, origCommit := Version, Commit
	Version, Commit = "v9.9.9-test", "deadbeef1234"
	t.Cleanup(func() { Version, Commit = origVer, origCommit })

	h := newHarness(t, func(c *config.Config) {
		c.DataDir = dataDir
	})
	admin := h.admin()
	srv := h.sshServer(t.TempDir())
	hostID := h.hostFor(admin, srv.Addr.Port)
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID}), http.StatusCreated, "open session")

	r := admin.do("GET", "/api/admin/settings", nil)
	mustStatus(t, r, http.StatusOK, "get status")
	st := r.json()["status"].(map[string]any)
	if st["version"] != "v9.9.9-test" || st["commit"] != "deadbeef1234" {
		t.Fatalf("unexpected version/commit: %+v", st)
	}
	if st["online_sessions"] != float64(1) {
		t.Fatalf("expected 1 online session, got %v", st["online_sessions"])
	}
	if st["recordings_dir_bytes"].(float64) < 2048 {
		t.Fatalf("expected recordings_dir_bytes >= 2048, got %v", st["recordings_dir_bytes"])
	}
	if st["data_dir_bytes"].(float64) < 6144 {
		t.Fatalf("expected data_dir_bytes >= 6144, got %v", st["data_dir_bytes"])
	}
	if st["corrald_enabled"] != true {
		t.Fatalf("expected corrald_enabled=true, got %v", st["corrald_enabled"])
	}
	_ = context.Background()
}
