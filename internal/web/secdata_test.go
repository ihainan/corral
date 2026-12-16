package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// L2 regression: POST /api/push/subscribe stores p256dh/auth vault-sealed and clears plaintext columns.
func TestPushSubscribeEncryptsKeysAtRest(t *testing.T) {
	h := newHarness(t)
	n, err := notify.New(t.Context(), h.store, h.srv.log, notify.Options{
		Vault:      h.srv.vault,
		Subscriber: h.cfg.Origin(),
	})
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}
	h.srv.notifier = n
	alice := h.admin()

	endpoint := "https://fcm.googleapis.com/fcm/send/secdata-sub-1"
	p256 := "BEl62iUYgUivxIkv69yViEuiBIa-Ib9-SkvMeAtA3LFgDzkrxZJjSgSnfckjBJuBkr3qBUYIHBQFLXYp5Nksh8U"
	auth := "tBHItJI5svbpez7KI4CCXg"

	r := alice.do("POST", "/api/push/subscriptions", map[string]any{
		"endpoint": endpoint,
		"keys":     map[string]string{"p256dh": p256, "auth": auth},
	})
	mustStatus(t, r, http.StatusOK, "subscribe push")

	u, err := h.store.UserByName(t.Context(), "root")
	if err != nil {
		t.Fatal(err)
	}
	subs, err := h.store.PushSubscriptions(t.Context(), u.ID)
	if err != nil || len(subs) != 1 {
		t.Fatalf("PushSubscriptions: len=%d err=%v", len(subs), err)
	}
	if subs[0].P256dh != "" || subs[0].Auth != "" {
		t.Fatalf("expected plaintext p256dh/auth empty, got (%q, %q)", subs[0].P256dh, subs[0].Auth)
	}
	if len(subs[0].KeysCiphertext) == 0 || bytes.Contains(subs[0].KeysCiphertext, []byte(p256)) || bytes.Contains(subs[0].KeysCiphertext, []byte(auth)) {
		t.Fatalf("expected vault-sealed ciphertext without plaintext")
	}
	gotP256, gotAuth, err := notify.OpenPushSubscriptionKeys(h.srv.vault, subs[0])
	if err != nil || gotP256 != p256 || gotAuth != auth {
		t.Fatalf("OpenPushSubscriptionKeys = (%q, %q, %v), want (%q, %q, nil)", gotP256, gotAuth, err, p256, auth)
	}
}

// L3 regression: organization auxiliary model per-user RPM + daily character limits and strict request size bounds.
func TestOrgTranslateQuotasAndSizeLimits(t *testing.T) {
	h := newHarness(t)
	var now atomic.Int64
	baseTime := clearOfMidnight(time.Now()).Truncate(time.Second)
	now.Store(baseTime.Unix())
	h.store.SetClock(func() time.Time { return time.Unix(now.Load(), 0) })

	var calls atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": "这是一段中文译文"}},
			},
		})
	}))
	defer mockLLM.Close()
	h.srv.adminAuxClient = mockLLM.Client()
	h.srv.translateClient = mockLLM.Client()

	admin := h.admin()
	bob := h.member(admin, "bob")

	// Configure org aux model with tight RPM=2 and DailyChars=120.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL:               mockLLM.URL + "/v1",
			SettingAuxLLMModel:                 "org-fast",
			SettingAuxLLMAPIKey:                "sk-org-key-12345678",
			SettingAuxLLMThoughtDefaultEnabled: true,
			SettingAuxLLMRateLimitRPM:          2,
			SettingAuxLLMDailyChars:            120,
		},
	}), http.StatusOK, "configure org aux llm + quotas")

	// 1. Oversized single item (> 8000 chars) is rejected with 400 translate_text_too_long.
	hugeItem := strings.Repeat("Checking reasoning text. ", 400) // 10,000 chars
	rHuge := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": hugeItem}},
	})
	mustStatus(t, rHuge, http.StatusBadRequest, "oversized single thought rejected")
	if rHuge.json()["error"] != "translate_text_too_long" {
		t.Fatalf("expected translate_text_too_long, got %s", rHuge.Body)
	}

	// 2. Oversized batch total (> 32000 chars across multiple valid-sized items) is rejected.
	medItem := strings.Repeat("Inspecting cache lookup behavior now. ", 180) // ~6840 chars (< 8000)
	rBatch := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{
			{"text": medItem}, {"text": medItem}, {"text": medItem},
			{"text": medItem}, {"text": medItem},
		},
	})
	mustStatus(t, rBatch, http.StatusBadRequest, "oversized batch rejected")
	if rBatch.json()["error"] != "translate_text_too_long" {
		t.Fatalf("expected translate_text_too_long for oversized batch, got %s", rBatch.Body)
	}

	// 3. First 2 normal requests succeed and consume chars (~55 each = 110 <= 120).
	text1 := "Checking the first cache lookup before returning a reply."
	text2 := "Checking the second cache lookup before returning reply."
	mustStatus(t, bob.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": text1}},
	}), http.StatusOK, "req 1 ok")
	mustStatus(t, bob.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": text2}},
	}), http.StatusOK, "req 2 ok")

	// 4. Cached text1 still succeeds without hitting RPM or daily char quota.
	beforeCalls := calls.Load()
	mustStatus(t, bob.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": text1}},
	}), http.StatusOK, "cached req ok")
	if calls.Load() != beforeCalls {
		t.Fatalf("cached translation unexpectedly called upstream")
	}

	// 5. Third uncached request in the same minute triggers RPM limit (429 translate_rate_limited).
	text3 := "Checking the third cache lookup before returning a reply."
	rRPM := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": text3}},
	})
	mustStatus(t, rRPM, http.StatusTooManyRequests, "rpm limit hit")
	if rRPM.json()["error"] != "translate_rate_limited" {
		t.Fatalf("expected translate_rate_limited, got %s", rRPM.Body)
	}

	// 6. Advance clock by 65 seconds: RPM resets, now daily char limit (120) triggers 429 translate_quota_exceeded!
	now.Store(baseTime.Add(65 * time.Second).Unix())
	rDaily := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": text3}},
	})
	mustStatus(t, rDaily, http.StatusTooManyRequests, "daily char quota hit")
	if rDaily.json()["error"] != "translate_quota_exceeded" {
		t.Fatalf("expected translate_quota_exceeded, got %s", rDaily.Body)
	}

	// 7. Personal connection is NOT blocked by org quotas.
	mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
		"enabled":    true,
		"aux_source": store.AuxSourceUser,
		"base_url":   mockLLM.URL + "/v1",
		"model":      "user-m",
		"api_key":    "sk-bob-personal-12345678",
	}), http.StatusOK, "bob switch to personal")
	mustStatus(t, bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": text3}},
	}), http.StatusOK, "personal connection ignores org quota")

	// 8. Admin sets both limits to 0 (unlimited): org requests succeed again.
	mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
		"aux_source": store.AuxSourceOrg,
	}), http.StatusOK, "bob switch back to org")
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMRateLimitRPM: 0,
			SettingAuxLLMDailyChars:   0,
		},
	}), http.StatusOK, "set org quotas unlimited")
	text4 := "Checking unlimited organization quota after admin sets zero."
	mustStatus(t, bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": text4}},
	}), http.StatusOK, "unlimited org quota succeeds")
}

// L4 regression: personal aux-model and speech test/models endpoints return only
// classified error categories (never raw resolver IPs, internal hostnames, or
// upstream response bodies) and write redacted details to server logs.
func TestPersonalConnectionTestErrorsClassifiedAndLogged(t *testing.T) {
	h := newHarness(t)
	var logBuf bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	admin := h.admin()
	bob := h.member(admin, "bob")

	resolverLeak := "192.0.2.11:53"
	internalHost := "secret-db.corp.internal"
	secretKey := "sk-bob-very-secret-token-987654"
	upstreamBodyLeak := "internal upstream stacktrace: bearer " + secretKey

	cases := []struct {
		name      string
		rt        roundTripFunc
		wantMsg   string
		forbid    []string
		wantInLog string
	}{
		{
			name: "dns_lookup_error",
			rt: func(*http.Request) (*http.Response, error) {
				return nil, &net.DNSError{
					Err:    "no such host",
					Name:   internalHost,
					Server: resolverLeak,
				}
			},
			wantMsg:   "could not resolve hostname",
			forbid:    []string{resolverLeak, internalHost, "no such host"},
			wantInLog: "kind=dns",
		},
		{
			name: "connection_refused",
			rt: func(*http.Request) (*http.Response, error) {
				return nil, &net.OpError{
					Op:   "dial",
					Net:  "tcp",
					Addr: &net.TCPAddr{IP: net.ParseIP("10.99.88.77"), Port: 8443},
					Err:  syscall.ECONNREFUSED,
				}
			},
			wantMsg:   "connection refused by remote host",
			forbid:    []string{"10.99.88.77", "8443", "connect: connection refused"},
			wantInLog: "kind=conn_refused",
		},
		{
			name: "timeout",
			rt: func(*http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("dial tcp 10.99.88.77:443: %w", context.DeadlineExceeded)
			},
			wantMsg:   "connection timed out",
			forbid:    []string{"10.99.88.77", "context deadline exceeded"},
			wantInLog: "kind=timeout",
		},
		{
			name: "tls_error",
			rt: func(*http.Request) (*http.Response, error) {
				return nil, &tls.CertificateVerificationError{
					Err: x509.UnknownAuthorityError{},
				}
			},
			wantMsg:   "TLS handshake or certificate verification failed",
			forbid:    []string{"x509:", "unknown authority"},
			wantInLog: "kind=tls",
		},
		{
			name: "blocked_policy",
			rt: func(*http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("%w: resolved to 10.0.0.5", errAuxAddrBlocked)
			},
			wantMsg:   "destination address is blocked by policy",
			forbid:    []string{"10.0.0.5"},
			wantInLog: "kind=blocked",
		},
		{
			name: "upstream_status",
			rt: func(req *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.WriteHeader(http.StatusUnauthorized)
				_, _ = rec.WriteString(upstreamBodyLeak)
				return rec.Result(), nil
			},
			wantMsg:   "401: authentication failed",
			forbid:    []string{"stacktrace", secretKey},
			wantInLog: "kind=upstream_status",
		},
	}

	endpoints := []struct {
		name string
		path string
		body map[string]any
	}{
		{
			name: "translate_test",
			path: "/api/me/translate/test",
			body: map[string]any{
				"aux_source": "user",
				"base_url":   "https://api.example.com/v1",
				"model":      "m",
				"api_key":    secretKey,
			},
		},
		{
			name: "translate_models",
			path: "/api/me/translate/models",
			body: map[string]any{
				"base_url": "https://api.example.com/v1",
				"api_key":  secretKey,
			},
		},
		{
			name: "speech_test",
			path: "/api/speech/user-connection/test",
			body: map[string]any{
				"base_url": "https://api.example.com/v1",
				"model":    "whisper-1",
				"api_key":  secretKey,
			},
		},
		{
			name: "speech_models",
			path: "/api/speech/user-connection/models",
			body: map[string]any{
				"base_url": "https://api.example.com/v1",
				"api_key":  secretKey,
			},
		},
	}

	for _, ep := range endpoints {
		for _, tc := range cases {
			t.Run(ep.name+"/"+tc.name, func(t *testing.T) {
				logBuf.Reset()
				cli := &http.Client{Transport: tc.rt}
				h.srv.translateClient = cli
				h.srv.speechUserClient = cli

				r := bob.do("POST", ep.path, ep.body)
				mustStatus(t, r, http.StatusBadGateway, ep.name+" "+tc.name)
				body := string(r.Body)
				if !strings.Contains(body, tc.wantMsg) {
					t.Fatalf("response %s does not contain expected category %q", body, tc.wantMsg)
				}
				for _, bad := range tc.forbid {
					if strings.Contains(body, bad) {
						t.Fatalf("response leaked %q: %s", bad, body)
					}
				}
				logStr := logBuf.String()
				if !strings.Contains(logStr, tc.wantInLog) {
					t.Fatalf("server log missing %q:\n%s", tc.wantInLog, logStr)
				}
				if strings.Contains(logStr, secretKey) {
					t.Fatalf("server log leaked user API key:\n%s", logStr)
				}
			})
		}
	}
}

// L6 regression: GET /api/me/translate reports safe org hostname (without path/key)
// and default_enabled when thought translation is enabled by admin default.
func TestTranslateConfigDisclosureAndDefaultEnabled(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL:               "https://llm.gateway.example.com:8443/secret-tenant/v1",
			SettingAuxLLMModel:                 "fast-model",
			SettingAuxLLMAPIKey:                "sk-org-hidden-key-123456",
			SettingAuxLLMThoughtDefaultEnabled: true,
		},
	}), http.StatusOK, "configure org aux with default enabled")

	r := bob.do("GET", "/api/me/translate", nil)
	mustStatus(t, r, http.StatusOK, "get translate config before user save")
	j := r.json()
	if j["enabled"] != true || j["default_enabled"] != true {
		t.Fatalf("expected enabled=true and default_enabled=true, got %+v", j)
	}
	if j["active_host"] != "llm.gateway.example.com" {
		t.Fatalf("active_host = %v, want llm.gateway.example.com", j["active_host"])
	}
	orgAux, _ := j["org_aux"].(map[string]any)
	if orgAux["host"] != "llm.gateway.example.com" {
		t.Fatalf("org_aux.host = %v, want llm.gateway.example.com", orgAux["host"])
	}
	// Never leak full path or API key.
	if strings.Contains(string(r.Body), "secret-tenant") || strings.Contains(string(r.Body), "sk-org-hidden") {
		t.Fatalf("GET /api/me/translate leaked path or key: %s", r.Body)
	}

	// Once the user saves personal preferences, default_enabled becomes false.
	r2 := bob.do("PUT", "/api/me/translate", map[string]any{"enabled": true})
	mustStatus(t, r2, http.StatusOK, "save user translate config")
	if r2.json()["default_enabled"] != false {
		t.Fatalf("expected default_enabled=false after user save, got %+v", r2.json())
	}
}
