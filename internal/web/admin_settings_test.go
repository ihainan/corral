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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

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
	if len(items) != len(systemSettingSpecs) {
		t.Fatalf("expected %d configurable settings, got %d", len(systemSettingSpecs), len(items))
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

	// Security policy view immediately reflects new login timeouts and lock state.
	pol := admin.do("GET", "/api/admin/security-policy", nil)
	mustStatus(t, pol, http.StatusOK, "security policy")
	if pol.json()["login_idle_timeout_seconds"] != float64(3600) || pol.json()["login_max_age_seconds"] != float64(86400) {
		t.Fatalf("unexpected security policy timeouts: %+v", pol.json())
	}
	if pol.json()["login_idle_timeout_locked"] != false || pol.json()["login_max_age_locked"] != false {
		t.Fatalf("expected unlocked login timeouts, got %+v", pol.json())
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
	rec2ID := waitSessionRecording(t, h, sess2ID)
	mustStatus(t, admin.do("DELETE", "/api/sessions/"+sess2ID, nil), http.StatusOK, "close session 2")
	waitFinished(t, h, rec2ID)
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

	// Wait briefly for the non-blocking background disk usage scan to populate.
	var st map[string]any
	deadline := time.Now().Add(3 * time.Second)
	for {
		r := admin.do("GET", "/api/admin/settings", nil)
		mustStatus(t, r, http.StatusOK, "get status")
		st = r.json()["status"].(map[string]any)
		if ts, ok := st["disk_usage_updated_at"].(float64); ok && ts > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background disk usage never populated: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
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
}

// Fix 1 regression: concurrent PUTs must never leave DB, cache, and live runtime
// state out of sync.
func TestAdminSettingsConcurrentUpdatesStayConsistent(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	for round := 0; round < 30; round++ {
		v1 := 100 + round*2
		v2 := 101 + round*2
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			r := admin.do("PUT", "/api/admin/settings", map[string]any{
				"values": map[string]any{SettingMaxSessionsPerUser: v1},
			})
			if r.Status != http.StatusOK {
				t.Errorf("round %d put %d: status %d %s", round, v1, r.Status, r.Body)
			}
		}()
		go func() {
			defer wg.Done()
			r := admin.do("PUT", "/api/admin/settings", map[string]any{
				"values": map[string]any{SettingMaxSessionsPerUser: v2},
			})
			if r.Status != http.StatusOK {
				t.Errorf("round %d put %d: status %d %s", round, v2, r.Status, r.Body)
			}
		}()
		wg.Wait()

		row, err := h.store.GetSystemSetting(t.Context(), SettingMaxSessionsPerUser)
		if err != nil {
			t.Fatalf("round %d GetSystemSetting: %v", round, err)
		}
		dbVal, err := strconv.Atoi(row.Value)
		if err != nil {
			t.Fatalf("round %d atoi %q: %v", round, row.Value, err)
		}
		cacheVal := h.srv.sysSettings.MaxSessionsPerUser()
		liveVal := h.terms.MaxPerUser()
		if dbVal != cacheVal || dbVal != liveVal {
			t.Fatalf("round %d mismatch: db=%d cache=%d live=%d", round, dbVal, cacheVal, liveVal)
		}
	}
}

// Fix 2 regression: Reload failure must keep prior cache intact, and cancelling
// the request right after DB commit must not revert newly saved or other settings
// back to defaults.
func TestAdminSettingsCancelledRequestDoesNotRevertCache(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	// Persist an unrelated setting first.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingRecordingDays: 45},
	}), http.StatusOK, "seed recording_days=45")

	// 1. Reload with a cancelled context returns an error and preserves cache.
	cancelledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if err := h.srv.sysSettings.Reload(cancelledCtx); err == nil {
		t.Fatal("expected Reload with cancelled context to fail")
	}
	if got := h.srv.sysSettings.RecordingDays(); got != 45 {
		t.Fatalf("failed Reload wiped cache: got recording_days=%d, want 45", got)
	}

	// 2. Request cancelled immediately after DB commit still reloads the new
	// value and preserves all other overrides.
	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	h.srv.sysSettings.afterCommit = func() {
		cancelReq()
	}
	defer func() { h.srv.sysSettings.afterCommit = nil }()

	raw := map[string]json.RawMessage{
		SettingRecordingMaxMB: json.RawMessage(`202`),
	}
	_, _, _, err := h.srv.sysSettings.Update(reqCtx, raw, nil)
	if err != nil {
		t.Fatalf("Update after post-commit cancel failed: %v", err)
	}
	if got := h.srv.sysSettings.RecordingMaxBytes(); got != 202<<20 {
		t.Fatalf("post-commit cancel reverted recording_max_mb: got %d MB, want 202 MB", got>>20)
	}
	if got := h.srv.sysSettings.RecordingDays(); got != 45 {
		t.Fatalf("post-commit cancel lost other override recording_days: got %d, want 45", got)
	}
}

// Fix 3 regression: extending login_max_age refreshes existing session cookies
// (on the admin's PUT response and on other users' next HTTP request) and
// dynamically extends open terminal WebSocket connections past their old deadline.
func TestAdminSettingsLoginMaxAgeExtendsCookieAndTerminalWS(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.LoginIdleTimeout = 5 * time.Minute
		c.LoginAbsoluteLimit = 2 * time.Second
	})
	admin := h.admin()
	bob := h.member(admin, "bob")

	doRaw := func(c *client, method, path string, body any) *http.Response {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, h.ts.URL+path, rd)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Origin", h.cfg.Origin())
		req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: c.cookie})
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	findSessionCookie := func(res *http.Response) *http.Cookie {
		for _, ck := range res.Cookies() {
			if ck.Name == h.srv.cookieName() {
				return ck
			}
		}
		return nil
	}

	// Open a real terminal WebSocket for bob under the initial 2s LoginAbsoluteLimit.
	srv := h.sshServer(t.TempDir())
	hostID := h.hostFor(bob, srv.Addr.Port)
	openResp := bob.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, openResp, http.StatusCreated, "bob open session")
	sessID := openResp.json()["id"].(string)

	wsURL := strings.Replace(h.ts.URL, "http", "ws", 1) + "/api/sessions/" + sessID + "/ws"
	hdr := http.Header{
		"Origin": []string{h.cfg.Origin()},
		"Cookie": []string{h.srv.cookieName() + "=" + bob.cookie},
	}
	wsCtx, wsCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer wsCancel()
	ws, _, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")
	// Read initial hello frame.
	if _, _, err := ws.Read(wsCtx); err != nil {
		t.Fatalf("ws read hello: %v", err)
	}

	// Extend login_max_age to 3600s before the original 2s deadline elapses.
	putRes := doRaw(admin, "PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingLoginMaxAge: 3600},
	})
	putBody, _ := io.ReadAll(putRes.Body)
	putRes.Body.Close()
	if putRes.StatusCode != http.StatusOK {
		t.Fatalf("extend login_max_age: %d %s", putRes.StatusCode, putBody)
	}
	// Admin's own PUT response immediately refreshes the session cookie.
	adminCookie := findSessionCookie(putRes)
	if adminCookie == nil || adminCookie.MaxAge < 3500 {
		t.Fatalf("expected refreshed admin cookie >= 3500s on PUT response, got %+v", adminCookie)
	}

	// Bob's next HTTP request refreshes his session cookie once, and not again.
	me1 := doRaw(bob, "GET", "/api/me", nil)
	me1.Body.Close()
	if me1.StatusCode != http.StatusOK {
		t.Fatalf("bob /api/me 1: %d", me1.StatusCode)
	}
	bobCookie := findSessionCookie(me1)
	if bobCookie == nil || bobCookie.MaxAge < 3500 {
		t.Fatalf("expected refreshed bob cookie >= 3500s on next request, got %+v", bobCookie)
	}
	me2 := doRaw(bob, "GET", "/api/me", nil)
	me2.Body.Close()
	if ck := findSessionCookie(me2); ck != nil {
		t.Fatalf("expected no redundant Set-Cookie on second request, got %+v", ck)
	}

	// Wait past the original 2s deadline and verify bob's terminal WS is STILL alive.
	time.Sleep(2400 * time.Millisecond)
	if err := ws.Write(wsCtx, websocket.MessageText, []byte(`{"t":"ping","ts":12345}`)); err != nil {
		t.Fatalf("ws closed at old deadline instead of extending: %v", err)
	}
	gotPong := false
	pongCtx, pongCancel := context.WithTimeout(wsCtx, 2*time.Second)
	defer pongCancel()
	for !gotPong {
		_, data, err := ws.Read(pongCtx)
		if err != nil {
			t.Fatalf("ws read pong after old deadline: %v", err)
		}
		if strings.Contains(string(data), `"pong"`) {
			gotPong = true
		}
	}
}

// Fix 4 regression: slow directory scans must run asynchronously in the
// background with single-flight caching; GET never blocks, PUT/DELETE never
// trigger scans, and Close cancels in-flight scans cleanly.
func TestAdminSettingsDiskUsageNonBlockingAndCached(t *testing.T) {
	dataDir := t.TempDir()
	h := newHarness(t, func(c *config.Config) {
		c.DataDir = dataDir
	})
	admin := h.admin()

	// Replace diskUsage with a controlled slow scanner.
	h.srv.diskUsage.Close()
	var walkCalls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	slowCache := &diskUsageCache{
		dataDir: dataDir,
		recDir:  filepath.Join(dataDir, "recordings"),
		ttl:     60 * time.Second,
		ctx:     ctx,
		cancel:  cancel,
		walkFn: func(wctx context.Context, _, _ string) (int64, int64, error) {
			walkCalls.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return 98765, 12345, nil
			case <-wctx.Done():
				return 0, 0, wctx.Err()
			}
		},
	}
	h.srv.diskUsage = slowCache

	// PUT and DELETE must NOT trigger any directory scan.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingRecordingDays: 40},
	}), http.StatusOK, "put without scan")
	mustStatus(t, admin.do("DELETE", "/api/admin/settings/"+SettingRecordingDays, nil), http.StatusOK, "delete without scan")
	if n := walkCalls.Load(); n != 0 {
		t.Fatalf("PUT/DELETE triggered %d disk scans, want 0", n)
	}

	// Multiple concurrent GETs must return immediately without blocking on the
	// slow walk, and only trigger a single background scan.
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := admin.do("GET", "/api/admin/settings", nil)
			if r.Status != http.StatusOK {
				t.Errorf("concurrent GET: status %d", r.Status)
			}
		}()
	}
	wg.Wait()
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("GET blocked on slow disk scan: took %v", elapsed)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("background disk scan never started")
	}
	if n := walkCalls.Load(); n != 1 {
		t.Fatalf("expected single-flight 1 walk call, got %d", n)
	}

	// While the slow scan is in flight, GET must report disk_usage_calculating=true
	// so the frontend knows to poll status until completion.
	inFlight := admin.do("GET", "/api/admin/settings", nil)
	mustStatus(t, inFlight, http.StatusOK, "get while calculating")
	inFlightStatus := inFlight.json()["status"].(map[string]any)
	if calc, _ := inFlightStatus["disk_usage_calculating"].(bool); !calc {
		t.Fatalf("expected disk_usage_calculating=true while walk is running, got %+v", inFlightStatus)
	}

	// Release slow scan and verify cached values + updated timestamp are returned
	// and disk_usage_calculating flips to false without triggering another scan within TTL.
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	var st map[string]any
	for {
		r := admin.do("GET", "/api/admin/settings", nil)
		mustStatus(t, r, http.StatusOK, "get cached")
		st = r.json()["status"].(map[string]any)
		calc, _ := st["disk_usage_calculating"].(bool)
		if ts, ok := st["disk_usage_updated_at"].(float64); ok && ts > 0 && !calc {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cached disk usage never finished: %+v", st)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st["data_dir_bytes"] != float64(98765) || st["recordings_dir_bytes"] != float64(12345) {
		t.Fatalf("unexpected cached disk usage: %+v", st)
	}
	if calc, _ := st["disk_usage_calculating"].(bool); calc {
		t.Fatalf("expected disk_usage_calculating=false after walk completed, got %+v", st)
	}
	// Another GET within TTL must reuse cache without scanning again.
	mustStatus(t, admin.do("GET", "/api/admin/settings", nil), http.StatusOK, "get within ttl")
	if n := walkCalls.Load(); n != 1 {
		t.Fatalf("expected cache hit with walkCalls=1, got %d", n)
	}
}

// Round-2 Fix 1 regression: cookie expiry synchronization compares persisted
// cookie_expires_at against created_at + current login_max_age (no in-memory
// generation counter), so extending login_max_age and restarting the gateway
// still refreshes existing users' cookies on their next request, without
// re-issuing redundant Set-Cookie headers on subsequent requests or restarts.
func TestAdminSettingsCookieRefreshSurvivesRestart(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.LoginAbsoluteLimit = 300 * time.Second
		c.LoginIdleTimeout = 60 * time.Second
	})
	admin := h.admin()
	bob := h.member(admin, "bob")

	doRaw := func(cl *client, method, path string, body any) *http.Response {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, h.ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Origin", h.cfg.Origin())
		if cl.cookie != "" {
			req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: cl.cookie})
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	findSessionCookie := func(res *http.Response) *http.Cookie {
		for _, ck := range res.Cookies() {
			if ck.Name == h.srv.cookieName() {
				return ck
			}
		}
		return nil
	}

	// Before any change, bob's persisted cookie_expires_at already matches
	// created_at + 300s, so GET /api/me must not re-issue Set-Cookie.
	me0 := doRaw(bob, "GET", "/api/me", nil)
	me0.Body.Close()
	if me0.StatusCode != http.StatusOK {
		t.Fatalf("bob /api/me before change: %d", me0.StatusCode)
	}
	if ck := findSessionCookie(me0); ck != nil {
		t.Fatalf("expected no Set-Cookie before login_max_age change, got %+v", ck)
	}

	// Admin extends login_max_age to 7200s, then the gateway restarts BEFORE bob
	// makes any request.
	putRes := doRaw(admin, "PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingLoginMaxAge: 7200},
	})
	putBody, _ := io.ReadAll(putRes.Body)
	putRes.Body.Close()
	if putRes.StatusCode != http.StatusOK {
		t.Fatalf("extend login_max_age: %d %s", putRes.StatusCode, putBody)
	}

	h.restart()

	// After restart, bob's first request MUST receive Set-Cookie with the new ~7200s MaxAge.
	me1 := doRaw(bob, "GET", "/api/me", nil)
	me1.Body.Close()
	if me1.StatusCode != http.StatusOK {
		t.Fatalf("bob /api/me after restart: %d", me1.StatusCode)
	}
	bobCookie := findSessionCookie(me1)
	if bobCookie == nil || bobCookie.MaxAge < 7100 || bobCookie.MaxAge > 7200 {
		t.Fatalf("expected refreshed bob cookie in [7100,7200]s after restart, got %+v", bobCookie)
	}

	// Second request (and even after another restart) must NOT emit redundant Set-Cookie.
	me2 := doRaw(bob, "GET", "/api/me", nil)
	me2.Body.Close()
	if ck := findSessionCookie(me2); ck != nil {
		t.Fatalf("expected no redundant Set-Cookie on second request, got %+v", ck)
	}
	h.restart()
	me3 := doRaw(bob, "GET", "/api/me", nil)
	me3.Body.Close()
	if me3.StatusCode != http.StatusOK {
		t.Fatalf("bob /api/me after second restart: %d", me3.StatusCode)
	}
	if ck := findSessionCookie(me3); ck != nil {
		t.Fatalf("expected no redundant Set-Cookie after second restart, got %+v", ck)
	}

	// Shortening login_max_age back to 300s does not re-issue the cookie (it is only
	// ever lengthened); server-side expiry is what enforces the shorter limit.
	putShort := doRaw(admin, "PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingLoginMaxAge: 300},
	})
	putShort.Body.Close()
	if putShort.StatusCode != http.StatusOK {
		t.Fatalf("shorten login_max_age: %d", putShort.StatusCode)
	}
	h.restart()
	me4 := doRaw(bob, "GET", "/api/me", nil)
	me4.Body.Close()
	if me4.StatusCode != http.StatusOK {
		t.Fatalf("bob /api/me after shorten+restart: %d", me4.StatusCode)
	}
	if shortCookie := findSessionCookie(me4); shortCookie != nil {
		t.Fatalf("shortening must not re-issue the cookie, got %+v", shortCookie)
	}

	// Verify server-side enforcement wins when shortened below the session's age
	// even though the client still sends a cookie whose MaxAge was 300s.
	time.Sleep(1100 * time.Millisecond)
	h.auth.SetTimeouts(60*time.Second, 1*time.Second)
	meExpired := doRaw(bob, "GET", "/api/me", nil)
	meExpired.Body.Close()
	if meExpired.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 once server login_max_age is exceeded, got %d", meExpired.StatusCode)
	}
}

func TestSecurityPolicyLoginTimeoutLocks(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.LoginIdleTimeout = 2 * time.Hour
		c.LoginAbsoluteLimit = 48 * time.Hour
		c.EnvSet = map[string]bool{
			"CORRAL_LOGIN_IDLE_TIMEOUT": true,
		}
	})
	admin := h.admin()

	pol := admin.do("GET", "/api/admin/security-policy", nil)
	mustStatus(t, pol, http.StatusOK, "security policy partial lock")
	body := pol.json()
	if body["login_idle_timeout_seconds"] != float64(2*3600) || body["login_max_age_seconds"] != float64(48*3600) {
		t.Fatalf("unexpected effective timeouts: %+v", body)
	}
	if body["login_idle_timeout_locked"] != true || body["login_max_age_locked"] != false {
		t.Fatalf("expected only idle timeout locked, got %+v", body)
	}

	hBoth := newHarness(t, func(c *config.Config) {
		c.EnvSet = map[string]bool{
			"CORRAL_LOGIN_IDLE_TIMEOUT": true,
			"CORRAL_LOGIN_MAX_AGE":      true,
		}
	})
	polBoth := hBoth.admin().do("GET", "/api/admin/security-policy", nil)
	mustStatus(t, polBoth, http.StatusOK, "security policy both locked")
	both := polBoth.json()
	if both["login_idle_timeout_locked"] != true || both["login_max_age_locked"] != true {
		t.Fatalf("expected both login timeouts locked, got %+v", both)
	}
}
