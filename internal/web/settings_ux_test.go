package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ihainan/corral/internal/notify"
)

func TestAPIPushTestTargeted(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	hookSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer hookSrv.Close()

	n, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		PublicURL:       "https://corral.test",
		Vault:           h.srv.vault,
		WebhookPrefixes: []string{hookSrv.URL + "/"},
		Transport:       hookSrv.Client().Transport,
		RateMax:         50,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	h.srv.notifier = n

	mustStatus(t, admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "generic",
		"url":     hookSrv.URL + "/hook",
	}), http.StatusOK, "save generic webhook")

	cases := []struct {
		name       string
		body       any
		wantCode   int
		wantTarget string
		wantStatus string
	}{
		{
			name:       "webhook target succeeds synchronously",
			body:       map[string]any{"target": "webhook"},
			wantCode:   http.StatusOK,
			wantTarget: "webhook",
			wantStatus: "sent",
		},
		{
			name:       "webpush target with unknown endpoint reports suppressed",
			body:       map[string]any{"target": "webpush", "endpoint": "https://push.example/none"},
			wantCode:   http.StatusOK,
			wantTarget: "webpush",
			wantStatus: "suppressed",
		},
		{
			name:       "empty body defaults to all target",
			body:       nil,
			wantCode:   http.StatusOK,
			wantTarget: "all",
			wantStatus: "sent",
		},
		{
			name:     "invalid target rejected with 400",
			body:     map[string]any{"target": "sms"},
			wantCode: http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := admin.do("POST", "/api/push/test", tc.body)
			mustStatus(t, resp, tc.wantCode, tc.name)
			if tc.wantCode != http.StatusOK {
				return
			}
			j := resp.json()
			if j["target"] != tc.wantTarget {
				t.Fatalf("target = %v, want %q", j["target"], tc.wantTarget)
			}
			results, _ := j["results"].([]any)
			if len(results) == 0 {
				t.Fatalf("expected non-empty results, got %+v", j)
			}
			first := results[0].(map[string]any)
			if first["status"] != tc.wantStatus {
				t.Fatalf("first result status = %v, want %q (%+v)", first["status"], tc.wantStatus, first)
			}
		})
	}
}

func TestAdminWebhookPrefixesSetting(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	n, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		PublicURL: "https://corral.test",
		Vault:     h.srv.vault,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	h.srv.notifier = n

	// 1. Initially disabled; PUT valid prefixes enables webhooks live without restart.
	rPut := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			"webhook_prefixes": "https://api.day.app\nhttps://oapi.dingtalk.com/robot/send",
		},
	})
	mustStatus(t, rPut, http.StatusOK, "update webhook_prefixes")
	statusObj := rPut.json()["status"].(map[string]any)
	prefixes, _ := statusObj["webhook_prefixes"].([]any)
	if len(prefixes) != 2 {
		t.Fatalf("expected 2 live webhook_prefixes, got %+v", prefixes)
	}

	// Verify /api/push immediately reflects allowed channels.
	pushInfo := admin.do("GET", "/api/push", nil).json()
	if pushInfo["webhooks"] != true {
		t.Fatalf("expected webhooks=true after admin update, got %+v", pushInfo)
	}
	chAllowed := pushInfo["webhook_channels_allowed"].(map[string]any)
	if chAllowed["bark"] != true || chAllowed["dingtalk"] != true || chAllowed["slack"] != false {
		t.Fatalf("unexpected webhook_channels_allowed: %+v", chAllowed)
	}

	// 2. Invalid prefix rejected with 400.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{"webhook_prefixes": "https://api.day.app/?secret=1"},
	}), http.StatusBadRequest, "reject prefix with query string")

	// 3. Reset clears prefixes and disables webhooks.
	mustStatus(t, admin.do("DELETE", "/api/admin/settings/webhook_prefixes", nil), http.StatusOK, "reset webhook_prefixes")
	pushInfoAfter := admin.do("GET", "/api/push", nil).json()
	if pushInfoAfter["webhooks"] != false {
		t.Fatalf("expected webhooks=false after reset, got %+v", pushInfoAfter)
	}

	// 4. Env-locked CORRAL_WEBHOOK_PREFIXES rejects UI edits with 409 env_override.
	if h.srv.cfg.EnvSet == nil {
		h.srv.cfg.EnvSet = map[string]bool{}
	}
	h.srv.cfg.EnvSet["CORRAL_WEBHOOK_PREFIXES"] = true
	rLocked := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{"webhook_prefixes": "https://api.day.app/"},
	})
	mustStatus(t, rLocked, http.StatusConflict, "env-locked webhook_prefixes")
}

func TestUserLangSettingAndBootstrapCommit(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// Bootstrap exposes version and commit fields.
	prevVer, prevCommit := Version, Commit
	Version, Commit = "v0.9.9-test", "deadbeef1234"
	t.Cleanup(func() { Version, Commit = prevVer, prevCommit })

	boot := admin.do("GET", "/api/bootstrap", nil).json()
	if boot["version"] != "v0.9.9-test" || boot["commit"] != "deadbeef1234" {
		t.Fatalf("unexpected bootstrap version/commit: %+v", boot)
	}

	cases := []struct {
		name     string
		lang     any
		wantCode int
		wantPref string
	}{
		{name: "accept zh-CN", lang: "zh-CN", wantCode: http.StatusOK, wantPref: "zh-CN"},
		{name: "accept en", lang: "en", wantCode: http.StatusOK, wantPref: "en"},
		{name: "reject unsupported lang", lang: "fr-FR", wantCode: http.StatusBadRequest},
	}

	seq := 1
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seq++
			resp := admin.do("PATCH", "/api/me/settings", map[string]any{
				"user":   uid,
				"writer": "testwriter1234",
				"seq":    seq,
				"set":    map[string]any{"lang": tc.lang},
			})
			mustStatus(t, resp, tc.wantCode, tc.name)
			if tc.wantCode == http.StatusOK {
				if got := h.srv.notifyPrefs(uid).Lang; got != tc.wantPref {
					t.Fatalf("notifyPrefs.Lang = %q, want %q", got, tc.wantPref)
				}
			}
		})
	}
}
