package web

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/vault"
)

func TestHTTPSWithoutTrustedProxiesLogsWarning(t *testing.T) {
	cases := []struct {
		name      string
		publicURL string
		proxies   []netip.Prefix
		wantWarn  bool
	}{
		{name: "https without trusted proxies", publicURL: "https://ssh.example.com", proxies: nil, wantWarn: true},
		{name: "https with trusted proxy", publicURL: "https://ssh.example.com", proxies: []netip.Prefix{netip.MustParsePrefix("172.30.0.0/29")}, wantWarn: false},
		{name: "http without trusted proxies", publicURL: "http://127.0.0.1:8080", proxies: nil, wantWarn: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.OpenMemory()
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			u, _ := url.Parse(tc.publicURL)
			cfg := &config.Config{
				PublicURL:          u,
				MasterKey:          bytes.Repeat([]byte{3}, 32),
				TrustedProxies:     tc.proxies,
				DetachTimeout:      time.Hour,
				LoginIdleTimeout:   time.Hour,
				LoginAbsoluteLimit: 24 * time.Hour,
				MaxSessionsPerUser: 5,
				UploadMaxBytes:     1 << 20,
			}
			v, _ := vault.New(cfg.MasterKey)
			terms := term.NewManager(cfg.DetachTimeout, cfg.MaxSessionsPerUser)
			defer terms.Shutdown()
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
			srv := New(Deps{
				Config: cfg, Store: st, Auth: auth.NewService(st, time.Hour, 24*time.Hour),
				Vault: v, Guard: netguard.New(nil, nil), Terms: terms, Log: log,
			})
			defer srv.Close()

			gotWarn := strings.Contains(buf.String(), "CORRAL_PUBLIC_URL uses https:// without CORRAL_TRUSTED_PROXIES")
			if gotWarn != tc.wantWarn {
				t.Fatalf("warning present = %v, want %v; log:\n%s", gotWarn, tc.wantWarn, buf.String())
			}
		})
	}
}

func TestLoopbackTargetForbiddenReturnsLoopbackReason(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.AllowedNetworks = []netip.Prefix{
			netip.MustParsePrefix("0.0.0.0/0"),
			netip.MustParsePrefix("::/0"),
		}
		c.DeniedNetworks = []netip.Prefix{
			netip.MustParsePrefix("127.0.0.0/8"),
			netip.MustParsePrefix("::1/128"),
			netip.MustParsePrefix("169.254.0.0/16"),
		}
	})
	admin := h.admin()

	// 1. POST /api/hosts/test distinguishes loopback from other forbidden ranges.
	rLoop := admin.do("POST", "/api/hosts/test", map[string]any{
		"name": "self", "address": "127.0.0.1", "port": 22, "username": "root", "auth": "ask",
	})
	mustStatus(t, rLoop, http.StatusOK, "test loopback")
	jLoop := rLoop.json()
	if jLoop["ok"] != false || jLoop["stage"] != "address" || jLoop["reason"] != "forbidden_loopback" {
		t.Fatalf("loopback test = %#v, want stage=address reason=forbidden_loopback", jLoop)
	}

	rMeta := admin.do("POST", "/api/hosts/test", map[string]any{
		"name": "meta", "address": "169.254.169.254", "port": 22, "username": "root", "auth": "ask",
	})
	mustStatus(t, rMeta, http.StatusOK, "test metadata")
	jMeta := rMeta.json()
	if jMeta["ok"] != false || jMeta["stage"] != "address" || jMeta["reason"] != "forbidden" {
		t.Fatalf("metadata test = %#v, want stage=address reason=forbidden", jMeta)
	}

	// 2. POST /api/sessions to a 127.0.0.1 host returns 403 target_forbidden with extra.reason="loopback".
	rHost := admin.do("POST", "/api/hosts", map[string]any{
		"name": "local", "address": "127.0.0.1", "port": 22, "username": "root", "auth": "password", "password": "dummy",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hid := int64(rHost.json()["id"].(float64))

	rSess := admin.do("POST", "/api/sessions", map[string]any{"host_id": hid})
	if rSess.Status != http.StatusForbidden || rSess.code() != "target_forbidden" {
		t.Fatalf("connect loopback = %d %s, want 403 target_forbidden", rSess.Status, rSess.Body)
	}
	extra, _ := rSess.json()["extra"].(map[string]any)
	if extra["reason"] != "loopback" {
		t.Fatalf("connect loopback extra = %#v, want reason=loopback", extra)
	}
}

func TestPushAPIDegradedWhenVAPIDUnreadable(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	admin := h.admin()

	// Seed VAPID with a different key, then create a Notifier with h.vault.
	vOld, err := vault.New(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := notify.New(ctx, h.store, nil, notify.Options{
		Vault: vOld, Subscriber: h.cfg.Origin(),
	}); err != nil {
		t.Fatal(err)
	}
	degraded, err := notify.New(ctx, h.store, nil, notify.Options{
		Vault:           h.vault,
		Subscriber:      h.cfg.Origin(),
		WebhookPrefixes: []string{"https://hooks.example.com/"},
	})
	if err != nil {
		t.Fatalf("degraded notify.New: %v", err)
	}
	h.srv.notifier = degraded

	rInfo := admin.do("GET", "/api/push", nil)
	mustStatus(t, rInfo, http.StatusOK, "GET /api/push")
	j := rInfo.json()
	if j["enabled"] != false || j["public_key"] != "" || j["webhooks"] != true {
		t.Fatalf("GET /api/push degraded = %#v, want enabled=false public_key=\"\" webhooks=true", j)
	}

	rSub := admin.do("POST", "/api/push/subscriptions", map[string]any{
		"endpoint": "https://fcm.googleapis.com/fcm/send/sub-1",
		"keys":     map[string]string{"p256dh": "abc", "auth": "def"},
	})
	if rSub.Status != http.StatusServiceUnavailable || rSub.code() != "push_unavailable" {
		t.Fatalf("POST /api/push/subscriptions degraded = %d %s, want 503 push_unavailable", rSub.Status, rSub.Body)
	}

	// Seed an existing browser subscription bound to vOld.
	u, err := h.store.UserByName(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.CreateLoginSession(ctx, "degraded-tok", u.ID, "127.0.0.1", "test"); err != nil {
		t.Fatal(err)
	}
	sealedSub, err := notify.SealPushSubscriptionKeys(vOld, u.ID, "https://fcm.googleapis.com/fcm/send/sub-keep",
		"BEl62iUYgUivxIkv69yViEuiBIa-Ib9-SkvMeAtA3LFgDzkrxZJjSgSnfckjBJuBkr3qBUYIHBQFLXYp5Nksh8U",
		"tBHItJI5svbpez7KI4CCXg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SavePushSubscription(ctx, &store.PushSubscription{
		UserID: u.ID, LoginHash: "degraded-tok", Endpoint: "https://fcm.googleapis.com/fcm/send/sub-keep",
		KeysCiphertext: sealedSub.Ciphertext, KeysWrappedKey: sealedSub.WrappedKey, KeysKeyID: sealedSub.KeyID,
	}, 10); err != nil {
		t.Fatal(err)
	}

	// POST /api/push/test targeting webpush or all (without webhook) returns 503 push_unavailable.
	rTestWebPush := admin.do("POST", "/api/push/test", map[string]any{"target": "webpush"})
	if rTestWebPush.Status != http.StatusServiceUnavailable || rTestWebPush.code() != "push_unavailable" {
		t.Fatalf("POST /api/push/test (webpush) degraded = %d %s, want 503 push_unavailable", rTestWebPush.Status, rTestWebPush.Body)
	}
	rTestAllNoHook := admin.do("POST", "/api/push/test", map[string]any{"target": "all"})
	if rTestAllNoHook.Status != http.StatusServiceUnavailable || rTestAllNoHook.code() != "push_unavailable" {
		t.Fatalf("POST /api/push/test (all, no webhook) degraded = %d %s, want 503 push_unavailable", rTestAllNoHook.Status, rTestAllNoHook.Body)
	}

	// With a webhook configured, target=all tests the webhook while skipping browser subscriptions intact.
	hookSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer hookSrv.Close()
	degradedWithHook, err := notify.New(ctx, h.store, nil, notify.Options{
		Vault:           h.vault,
		Subscriber:      h.cfg.Origin(),
		PublicURL:       h.cfg.Origin(),
		WebhookPrefixes: []string{hookSrv.URL + "/"},
		Transport:       hookSrv.Client().Transport,
		RateMax:         50,
	})
	if err != nil {
		t.Fatalf("degradedWithHook notify.New: %v", err)
	}
	t.Cleanup(degradedWithHook.Stop)
	h.srv.notifier = degradedWithHook

	mustStatus(t, admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "generic",
		"url":     hookSrv.URL + "/hook",
	}), http.StatusOK, "save webhook")

	rTestAllWithHook := admin.do("POST", "/api/push/test", map[string]any{"target": "all"})
	mustStatus(t, rTestAllWithHook, http.StatusOK, "POST /api/push/test (all, with webhook)")
	results, _ := rTestAllWithHook.json()["results"].([]any)
	if len(results) != 1 || results[0].(map[string]any)["status"] != "sent" {
		t.Fatalf("POST /api/push/test (all, with webhook) results = %#v, want 1 sent webhook result", results)
	}

	subs, err := h.store.PushSubscriptions(ctx, u.ID)
	if err != nil || len(subs) != 1 {
		t.Fatalf("PushSubscriptions after degraded test pushes = %+v (err=%v), want 1", subs, err)
	}
	for i := 0; i < 4; i++ {
		if err := h.store.MarkPushResult(ctx, subs[0].ID, subs[0].Version, false); err != nil {
			t.Fatal(err)
		}
	}
	subsAfter4, err := h.store.PushSubscriptions(ctx, u.ID)
	if err != nil || len(subsAfter4) != 1 {
		t.Fatalf("subscription failure count was incremented while Web Push was disabled")
	}
}
