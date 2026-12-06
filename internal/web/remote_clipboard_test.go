package web

import (
	"context"
	"net/http"
	"testing"
)

func TestRemoteClipboardSettingModesAndLegacyMigration(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	me := admin.do("GET", "/api/me", nil).json()
	uid := int64(me["id"].(float64))

	patch := func(seq int, val any) resp {
		return admin.do("PATCH", "/api/me/settings", map[string]any{
			"user":   uid,
			"writer": "clipwriter01",
			"seq":    seq,
			"set":    map[string]any{"remoteClipboard": val},
		})
	}

	// 1. Fresh user: remoteClipboard is absent (clients default to "ask").
	if got := admin.do("GET", "/api/me/settings", nil).json(); got["remoteClipboard"] != nil {
		t.Fatalf("fresh user should omit remoteClipboard, got %v", got["remoteClipboard"])
	}

	// 2. Valid three-tier modes are accepted and echoed back.
	for i, mode := range []string{"off", "ask", "allow"} {
		mustStatus(t, patch(i+1, mode), http.StatusOK, "set remoteClipboard="+mode)
		if got := admin.do("GET", "/api/me/settings", nil).json()["remoteClipboard"]; got != mode {
			t.Fatalf("remoteClipboard = %v, want %q", got, mode)
		}
	}

	// 3. Invalid values (including legacy booleans, null, unknown strings, numbers) are rejected on PATCH.
	for i, bad := range []any{nil, true, false, "always", "on", 1, map[string]any{}} {
		mustStatus(t, patch(10+i, bad), http.StatusBadRequest, "reject invalid remoteClipboard")
	}

	// 4. Legacy stored DB values are migrated on read:
	//    - explicit true in DB -> "allow"
	//    - explicit false in DB -> "off"
	//    - invalid stored type -> omitted
	ctx := context.Background()
	if err := h.store.SaveUserSettings(ctx, uid, `{"remoteClipboard":true,"fontSize":15}`); err != nil {
		t.Fatalf("SaveUserSettings legacy true: %v", err)
	}
	gotTrue := admin.do("GET", "/api/me/settings", nil).json()
	if gotTrue["remoteClipboard"] != "allow" || gotTrue["fontSize"] != float64(15) {
		t.Fatalf("legacy true migration: got %v, want remoteClipboard=allow", gotTrue)
	}

	if err := h.store.SaveUserSettings(ctx, uid, `{"remoteClipboard":false}`); err != nil {
		t.Fatalf("SaveUserSettings legacy false: %v", err)
	}
	gotFalse := admin.do("GET", "/api/me/settings", nil).json()
	if gotFalse["remoteClipboard"] != "off" {
		t.Fatalf("legacy false migration: got %v, want remoteClipboard=off", gotFalse)
	}

	if err := h.store.SaveUserSettings(ctx, uid, `{"remoteClipboard":123}`); err != nil {
		t.Fatalf("SaveUserSettings invalid: %v", err)
	}
	gotBad := admin.do("GET", "/api/me/settings", nil).json()
	if _, exists := gotBad["remoteClipboard"]; exists {
		t.Fatalf("invalid stored remoteClipboard should be dropped, got %v", gotBad["remoteClipboard"])
	}
}
