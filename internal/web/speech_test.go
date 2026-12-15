package web

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/speech"
	"github.com/ihainan/corral/internal/store"
)

func doRawSpeech(c *client, method, path, contentType string, body []byte) resp {
	c.h.t.Helper()
	req, err := http.NewRequest(method, c.h.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		c.h.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Origin", c.h.cfg.Origin())
	if c.cookie != "" {
		req.AddCookie(&http.Cookie{Name: c.h.srv.cookieName(), Value: c.cookie})
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		c.h.t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return resp{Status: r.StatusCode, Body: b}
}

func TestSpeechAuthAndUnconfigured(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	member := h.member(admin, "bob")
	anon := &client{h: h}

	// Unauthenticated requests are rejected with 401.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/speech/config"},
		{"POST", "/api/speech/transcribe"},
		{"GET", "/api/speech/prefs"},
		{"PUT", "/api/speech/prefs"},
		{"GET", "/api/speech/user-connection"},
		{"PUT", "/api/speech/user-connection"},
		{"DELETE", "/api/speech/user-connection"},
		{"POST", "/api/speech/user-connection/test"},
	} {
		r := anon.do(tc.method, tc.path, nil)
		mustStatus(t, r, http.StatusUnauthorized, "anon "+tc.method+" "+tc.path)
	}

	// Non-admin cannot access admin speech endpoints.
	mustStatus(t, member.do("POST", "/api/admin/settings/speech/test", map[string]any{}), http.StatusForbidden, "member admin speech test")
	mustStatus(t, member.do("POST", "/api/admin/settings/speech/models", map[string]any{}), http.StatusForbidden, "member admin speech models")

	// Unconfigured config returns available=false, source="none".
	cfgResp := member.do("GET", "/api/speech/config", nil)
	mustStatus(t, cfgResp, http.StatusOK, "unconfigured speech config")
	m := cfgResp.json()
	if m["available"] != false || m["source"] != "none" || m["max_seconds"] != float64(120) || m["language"] != "auto" {
		t.Fatalf("unexpected unconfigured speech config: %+v", m)
	}

	// Transcribe when unconfigured returns 409 speech_not_configured.
	tr := doRawSpeech(member, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(500))
	mustStatus(t, tr, http.StatusConflict, "transcribe unconfigured")
	if tr.json()["code"] != speech.CodeNotConfigured {
		t.Fatalf("expected %s, got %+v", speech.CodeNotConfigured, tr.json())
	}

	// Permissions-Policy: default allow_user=true -> microphone=(self); when locked and unconfigured -> microphone=().
	req, _ := http.NewRequest("GET", h.ts.URL+"/api/bootstrap", nil)
	r1, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r1.Body.Close()
	if pp := r1.Header.Get("Permissions-Policy"); !strings.Contains(pp, "microphone=(self)") {
		t.Fatalf("expected microphone=(self) when allow_user=true, got %q", pp)
	}

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingSpeechAllowUser: false},
	}), http.StatusOK, "lock speech allow user")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if pp := r2.Header.Get("Permissions-Policy"); !strings.Contains(pp, "microphone=()") {
		t.Fatalf("expected microphone=() when unconfigured & locked, got %q", pp)
	}
}

func TestSpeechValidationAndDurationLimits(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	member := h.member(admin, "carol")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"ok"}`))
	}))
	defer upstream.Close()
	h.srv.speechAdminClient = upstream.Client()

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingSpeechBaseURL: upstream.URL + "/v1",
			SettingSpeechModel:   "gpt-transcribe",
			SettingSpeechAPIKey:  "sk-org-val-key",
		},
	}), http.StatusOK, "configure org speech")

	// Wrong Content-Type -> 400 speech_bad_audio.
	r := doRawSpeech(member, "POST", "/api/speech/transcribe", "application/octet-stream", speech.BuildSilentWAV(500))
	mustStatus(t, r, http.StatusBadRequest, "wrong content-type")
	if r.json()["code"] != speech.CodeBadAudio {
		t.Fatalf("expected speech_bad_audio, got %+v", r.json())
	}

	// Corrupt WAV bytes -> 400 speech_bad_audio.
	r = doRawSpeech(member, "POST", "/api/speech/transcribe", "audio/wav", []byte("not-a-wav-file"))
	mustStatus(t, r, http.StatusBadRequest, "bad wav")
	if r.json()["code"] != speech.CodeBadAudio {
		t.Fatalf("expected speech_bad_audio, got %+v", r.json())
	}

	// Invalid lang query param -> 400 speech_bad_audio.
	r = doRawSpeech(member, "POST", "/api/speech/transcribe?lang=fr", "audio/wav", speech.BuildSilentWAV(500))
	mustStatus(t, r, http.StatusBadRequest, "invalid lang")
	if r.json()["code"] != speech.CodeBadAudio {
		t.Fatalf("expected speech_bad_audio, got %+v", r.json())
	}

	// Over 120s WAV (121s = 3,872,044 bytes, under 4 MiB body limit but > 120s) -> 413 speech_too_long.
	longWAV := speech.BuildSilentWAV(121 * 1000)
	r = doRawSpeech(member, "POST", "/api/speech/transcribe", "audio/wav", longWAV)
	mustStatus(t, r, http.StatusRequestEntityTooLarge, "over 120s wav")
	if r.json()["code"] != speech.CodeTooLong {
		t.Fatalf("expected speech_too_long, got %+v", r.json())
	}

	// Over 4 MB request body -> 413 speech_too_long.
	hugeBody := make([]byte, speech.MaxRequestBodyBytes+1024)
	r = doRawSpeech(member, "POST", "/api/speech/transcribe", "audio/wav", hugeBody)
	mustStatus(t, r, http.StatusRequestEntityTooLarge, "over 4MB body")
	if r.json()["code"] != speech.CodeTooLong {
		t.Fatalf("expected speech_too_long for >4MB body, got %+v", r.json())
	}
}

func TestSpeechOrgUserResolutionLockingAndKeyIsolation(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	const orgKey = "sk-org-speech-secret-1111"
	const userKey = "sk-user-speech-secret-2222"

	var orgHits, userHits atomic.Int32
	var userGotAuth atomic.Value

	orgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		orgHits.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+orgKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"org result ` + "`WebSocket`" + `"}}]}`))
	}))
	defer orgSrv.Close()

	userSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userHits.Add(1)
		userGotAuth.Store(r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"text":"user result"}`))
	}))
	defer userSrv.Close()

	h.srv.speechAdminClient = orgSrv.Client()
	h.srv.speechUserClient = userSrv.Client()

	// Admin configures org connection (chat/completions URL so chataudio adapter is selected).
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingSpeechBaseURL:      orgSrv.URL + "/v1/chat/completions",
			SettingSpeechModel:        "qwen3-asr-flash",
			SettingSpeechAPIKey:       orgKey,
			SettingSpeechAllowUser:    true,
			SettingSpeechDailyMinutes: 30,
		},
	}), http.StatusOK, "save org speech settings")

	// Alice sees org config by default.
	cfg := alice.do("GET", "/api/speech/config", nil)
	mustStatus(t, cfg, http.StatusOK, "alice org config")
	m := cfg.json()
	if m["available"] != true || m["source"] != "org" || m["model"] != "qwen3-asr-flash" || m["daily_quota_seconds"] != float64(1800) {
		t.Fatalf("unexpected alice org config: %+v", m)
	}

	// Alice transcribes via org connection -> uses orgSrv and increments org usage.
	tr := doRawSpeech(alice, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(2000))
	mustStatus(t, tr, http.StatusOK, "alice org transcribe")
	if tr.json()["text"] != "org result WebSocket" || tr.json()["duration_ms"] != float64(2000) {
		t.Fatalf("unexpected org transcribe response: %+v", tr.json())
	}
	if orgHits.Load() != 1 {
		t.Fatalf("expected 1 org hit, got %d", orgHits.Load())
	}

	// Alice saves her own connection WITHOUT a key first: org key MUST NEVER be sent to userSrv!
	mustStatus(t, alice.do("PUT", "/api/speech/user-connection", map[string]any{
		"source":   "user",
		"base_url": userSrv.URL + "/v1",
		"model":    "gpt-transcribe",
	}), http.StatusOK, "alice save user conn without key")

	tr2 := doRawSpeech(alice, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(1000))
	mustStatus(t, tr2, http.StatusOK, "alice user transcribe no key")
	if gotAuth, _ := userGotAuth.Load().(string); gotAuth != "" {
		t.Fatalf("SECURITY VIOLATION: org key leaked to user endpoint: auth=%q", gotAuth)
	}

	// Alice sets her own API key.
	mustStatus(t, alice.do("PUT", "/api/speech/user-connection", map[string]any{
		"source":   "user",
		"base_url": userSrv.URL + "/v1",
		"model":    "gpt-transcribe",
		"api_key":  userKey,
	}), http.StatusOK, "alice save user conn with key")

	// Verify /api/speech/config shows source=user and daily_quota_seconds=0, used_today_seconds=0.
	cfgUser := alice.do("GET", "/api/speech/config", nil)
	mustStatus(t, cfgUser, http.StatusOK, "alice user config")
	mu := cfgUser.json()
	if mu["source"] != "user" || mu["daily_quota_seconds"] != float64(0) || mu["used_today_seconds"] != float64(0) {
		t.Fatalf("unexpected user speech config: %+v", mu)
	}

	tr3 := doRawSpeech(alice, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(1000))
	mustStatus(t, tr3, http.StatusOK, "alice user transcribe with key")
	if gotAuth, _ := userGotAuth.Load().(string); gotAuth != "Bearer "+userKey {
		t.Fatalf("expected user key auth, got %q", gotAuth)
	}

	// Changing user base_url without new key or clear_key is rejected with 400 api_key_required.
	chg := alice.do("PUT", "/api/speech/user-connection", map[string]any{
		"base_url": userSrv.URL + "/other/v1",
	})
	mustStatus(t, chg, http.StatusBadRequest, "user change url without key")
	if chg.json()["code"] != "api_key_required" {
		t.Fatalf("expected api_key_required, got %+v", chg.json())
	}

	// Changing org base_url without new key is also rejected with 400 api_key_required.
	orgChg := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingSpeechBaseURL: orgSrv.URL + "/other/v1"},
	})
	mustStatus(t, orgChg, http.StatusBadRequest, "org change url without key")
	if orgChg.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required on org url change, got %+v", orgChg.json())
	}

	// Admin locks speech_allow_user=false: Alice is forced back to org connection,
	// her saved personal connection is rejected for edits/tests, yet preserved on unlock!
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingSpeechAllowUser: false},
	}), http.StatusOK, "lock speech allow user")

	mustStatus(t, alice.do("PUT", "/api/speech/user-connection", map[string]any{"source": "user"}), http.StatusForbidden, "put locked")
	mustStatus(t, alice.do("DELETE", "/api/speech/user-connection", nil), http.StatusForbidden, "delete locked")
	mustStatus(t, alice.do("POST", "/api/speech/user-connection/test", map[string]any{}), http.StatusForbidden, "test locked")

	trLocked := doRawSpeech(alice, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(1000))
	mustStatus(t, trLocked, http.StatusOK, "transcribe while locked uses org")
	if trLocked.json()["text"] != "org result WebSocket" {
		t.Fatalf("expected org result when locked, got %+v", trLocked.json())
	}

	// Unlock again: Alice's personal connection is automatically restored!
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingSpeechAllowUser: true},
	}), http.StatusOK, "unlock speech allow user")
	trRestored := doRawSpeech(alice, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(1000))
	mustStatus(t, trRestored, http.StatusOK, "transcribe after unlock uses user")
	if trRestored.json()["text"] != "user result" {
		t.Fatalf("expected user result restored after unlock, got %+v", trRestored.json())
	}
}

func TestSpeechQuotaConcurrencyPrefsAndPrivacy(t *testing.T) {
	h := newHarness(t)
	var logBuf bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")

	var upstreamFail atomic.Bool
	var upstreamCalls atomic.Int32
	var lastTerms atomic.Value
	var lastLang atomic.Value
	blockCh := make(chan struct{})
	inFlightCh := make(chan struct{}, 2)
	var blockOnce atomic.Bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if msgs, ok := body["messages"].([]any); ok && len(msgs) > 1 {
			if sys, ok := msgs[0].(map[string]any); ok {
				lastTerms.Store(sys["content"])
			}
		}
		if opts, ok := body["asr_options"].(map[string]any); ok {
			if l, ok := opts["language"].(string); ok {
				lastLang.Store(l)
			}
		}
		if blockOnce.CompareAndSwap(true, false) {
			inFlightCh <- struct{}{}
			<-blockCh
		}
		if upstreamFail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"SECRET_UPSTREAM_BODY_DO_NOT_LOG"}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"SENSITIVE_TRANSCRIPT_TEXT_DO_NOT_LOG"}}]}`))
	}))
	defer upstream.Close()
	h.srv.speechAdminClient = upstream.Client()

	// Configure 1 minute (60s) daily org quota.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingSpeechBaseURL:      upstream.URL + "/v1/chat/completions",
			SettingSpeechModel:        "qwen3-asr-flash",
			SettingSpeechAPIKey:       "sk-org-quota-secret",
			SettingSpeechDailyMinutes: 1,
		},
	}), http.StatusOK, "configure speech quota 1 min")

	// Test prefs GET/PUT and 400-rune limit.
	mustStatus(t, alice.do("PUT", "/api/speech/prefs", map[string]any{
		"language": "zh",
		"terms":    strings.Repeat("词", 401),
	}), http.StatusBadRequest, "terms over 400 runes rejected")

	mustStatus(t, alice.do("PUT", "/api/speech/prefs", map[string]any{
		"language": "zh",
		"terms":    "HEALTHCHECK, proxy_pass",
	}), http.StatusOK, "save valid prefs")
	prefs := alice.do("GET", "/api/speech/prefs", nil)
	mustStatus(t, prefs, http.StatusOK, "get prefs")
	if prefs.json()["language"] != "zh" || prefs.json()["terms"] != "HEALTHCHECK, proxy_pass" {
		t.Fatalf("unexpected prefs: %+v", prefs.json())
	}

	// First request (40s) succeeds and passes terms + language.
	r1 := doRawSpeech(alice, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(40*1000))
	mustStatus(t, r1, http.StatusOK, "alice 40s")
	parts, ok := lastTerms.Load().([]any)
	if !ok || len(parts) != 1 {
		t.Fatalf("expected system content as 1-element array, got %#v", lastTerms.Load())
	}
	part, ok := parts[0].(map[string]any)
	if !ok || part["type"] != "text" || part["text"] != "HEALTHCHECK, proxy_pass" {
		t.Fatalf("expected system text part with terms, got %#v", part)
	}
	if gotLang, _ := lastLang.Load().(string); gotLang != "zh" {
		t.Fatalf("expected lang zh forwarded, got %q", gotLang)
	}

	// Second request (20s) fails upstream -> 502, quota is NOT refunded (total 60s used).
	upstreamFail.Store(true)
	r2 := doRawSpeech(alice, "POST", "/api/speech/transcribe?lang=en", "audio/wav", speech.BuildSilentWAV(20*1000))
	mustStatus(t, r2, http.StatusBadGateway, "alice 20s upstream fail")
	if r2.json()["code"] != speech.CodeUpstreamError {
		t.Fatalf("expected speech_upstream_error, got %+v", r2.json())
	}
	if strings.Contains(string(r2.Body), "SECRET_UPSTREAM_BODY_DO_NOT_LOG") {
		t.Fatalf("upstream body leaked to client: %s", r2.Body)
	}
	if gotLang, _ := lastLang.Load().(string); gotLang != "en" {
		t.Fatalf("expected query lang=en override, got %q", gotLang)
	}
	upstreamFail.Store(false)

	// Third request (1s) exceeds 60s daily quota -> 429 speech_quota_exceeded WITHOUT calling upstream.
	callsBefore := upstreamCalls.Load()
	r3 := doRawSpeech(alice, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(1000))
	mustStatus(t, r3, http.StatusTooManyRequests, "alice quota exceeded")
	if r3.json()["code"] != speech.CodeQuotaExceeded {
		t.Fatalf("expected speech_quota_exceeded, got %+v", r3.json())
	}
	if upstreamCalls.Load() != callsBefore {
		t.Fatalf("upstream should not be called when quota exceeded")
	}

	// Privacy check: logs must NEVER contain transcript text or upstream error body.
	logs := logBuf.String()
	if strings.Contains(logs, "SENSITIVE_TRANSCRIPT_TEXT_DO_NOT_LOG") {
		t.Fatalf("PRIVACY VIOLATION: transcript logged: %s", logs)
	}
	if strings.Contains(logs, "SECRET_UPSTREAM_BODY_DO_NOT_LOG") {
		t.Fatalf("SECURITY VIOLATION: upstream body logged: %s", logs)
	}

	// Per-user concurrency = 1: Bob's concurrent second request returns 429 speech_busy.
	blockOnce.Store(true)
	var wg sync.WaitGroup
	wg.Add(1)
	var bobFirst resp
	go func() {
		defer wg.Done()
		bobFirst = doRawSpeech(bob, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(1000))
	}()
	<-inFlightCh
	bobSecond := doRawSpeech(bob, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(1000))
	close(blockCh)
	wg.Wait()

	mustStatus(t, bobFirst, http.StatusOK, "bob first concurrent request")
	mustStatus(t, bobSecond, http.StatusTooManyRequests, "bob second concurrent request busy")
	if bobSecond.json()["code"] != speech.CodeBusy {
		t.Fatalf("expected speech_busy, got %+v", bobSecond.json())
	}

	// Admin test endpoint works with built-in WAV sample.
	testResp := admin.do("POST", "/api/admin/settings/speech/test", map[string]any{})
	mustStatus(t, testResp, http.StatusOK, "admin test speech")
	if testResp.json()["ok"] != true {
		t.Fatalf("expected ok=true, got %+v", testResp.json())
	}
}

func TestSpeechUserAddressRules(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	// Real strict user client (speechUserClient == nil).
	blockedURLs := []string{
		"http://127.0.0.1:8080/v1",
		"http://localhost:8080/v1",
		"http://[::1]:8080/v1",
		"http://10.0.0.5/v1",
		"http://192.168.1.10/v1",
		"http://172.16.0.1/v1",
		"http://100.64.0.1/v1",      // CGNAT
		"http://100.100.100.200/v1", // Alibaba metadata
		"http://169.254.169.254/v1", // AWS/GCP/Azure metadata
		"http://[fd00::1]/v1",       // IPv6 ULA
		"http://[fd00:ec2::254]/v1", // AWS IPv6 metadata
	}
	for _, u := range blockedURLs {
		r := alice.do("PUT", "/api/speech/user-connection", map[string]any{
			"source":   "user",
			"base_url": u,
			"model":    "gpt-transcribe",
		})
		if r.Status != http.StatusBadRequest {
			t.Errorf("PUT user-connection %q: got status %d, want 400 (body=%s)", u, r.Status, r.Body)
		}
		rt := alice.do("POST", "/api/speech/user-connection/test", map[string]any{
			"base_url": u,
			"model":    "gpt-transcribe",
		})
		if rt.Status != http.StatusBadRequest {
			t.Errorf("POST user-connection/test %q: got status %d, want 400 (body=%s)", u, rt.Status, rt.Body)
		}
	}

	// Admin connection allows private IP (self-hosted), while still blocking cloud metadata at dial time.
	rAdm := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingSpeechBaseURL: "http://10.0.0.5:8000/v1",
			SettingSpeechModel:   "qwen3-asr-1.7b",
		},
	})
	mustStatus(t, rAdm, http.StatusOK, "admin allows private speech URL")

	// Dialing metadata IP via admin test must be blocked by adminAuxAddrBlocked.
	rMeta := admin.do("POST", "/api/admin/settings/speech/test", map[string]any{
		"base_url": "http://169.254.169.254/v1",
		"model":    "test",
	})
	if rMeta.Status != http.StatusBadGateway {
		t.Fatalf("expected admin metadata dial blocked with 502, got %d: %s", rMeta.Status, rMeta.Body)
	}
}

// startTestDNSServer launches a minimal in-process UDP DNS responder for A
// queries so tests can deterministically exercise LookupNetIP without network.
func startTestDNSServer(t *testing.T, lookup func(host string) ([4]byte, bool)) (*net.Resolver, *atomic.Int32) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })

	var aQueries atomic.Int32
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 12 {
				continue
			}
			// Parse QNAME starting at byte 12.
			pos := 12
			var labels []string
			for pos < n {
				l := int(buf[pos])
				pos++
				if l == 0 {
					break
				}
				if pos+l > n {
					pos = n
					break
				}
				labels = append(labels, strings.ToLower(string(buf[pos:pos+l])))
				pos += l
			}
			if pos+4 > n {
				continue
			}
			qtype := binary.BigEndian.Uint16(buf[pos : pos+2])
			qEnd := pos + 4
			host := strings.Join(labels, ".")

			resp := make([]byte, 0, qEnd+16)
			// Header: copy ID, set QR=1, RD=1, RA=1.
			resp = append(resp, buf[0], buf[1], 0x81, 0x80)
			resp = append(resp, 0, 1) // QDCOUNT = 1

			var ip4 [4]byte
			found := false
			if qtype == 1 {
				aQueries.Add(1)
				ip4, found = lookup(host)
			}
			if found {
				resp = append(resp, 0, 1) // ANCOUNT = 1
			} else {
				resp = append(resp, 0, 0) // ANCOUNT = 0 (NODATA)
			}
			resp = append(resp, 0, 0, 0, 0) // NSCOUNT=0, ARCOUNT=0
			resp = append(resp, buf[12:qEnd]...)
			if found {
				resp = append(resp,
					0xc0, 0x0c, // pointer to QNAME at offset 12
					0x00, 0x01, // TYPE A
					0x00, 0x01, // CLASS IN
					0x00, 0x00, 0x00, 0x3c, // TTL 60s
					0x00, 0x04, // RDLENGTH 4
					ip4[0], ip4[1], ip4[2], ip4[3],
				)
			}
			_, _ = pc.WriteTo(resp, addr)
		}
	}()

	dnsAddr := pc.LocalAddr().String()
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "udp", dnsAddr)
		},
	}
	return resolver, &aQueries
}

func makeSelfSignedCertForHost(t *testing.T, dnsName string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: dnsName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              []string{dnsName},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, pool
}

func TestSpeechAndAuxPersonalDirectNoProxyAndPinnedIP(t *testing.T) {
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"text":"via-proxy"}`))
	}))
	defer proxySrv.Close()
	proxyURL, err := url.Parse(proxySrv.URL)
	if err != nil {
		t.Fatal(err)
	}

	// Set proxy environment variables to verify personal connections ignore them.
	t.Setenv("HTTP_PROXY", proxySrv.URL)
	t.Setenv("HTTPS_PROXY", proxySrv.URL)
	t.Setenv("http_proxy", proxySrv.URL)
	t.Setenv("https_proxy", proxySrv.URL)

	// Start a local HTTPS server with a cert valid ONLY for "speech.example.test" (not 127.0.0.1).
	var gotSNI atomic.Value
	var directHits atomic.Int32
	tlsSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		if r.TLS != nil {
			gotSNI.Store(r.TLS.ServerName)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"direct-ok"}`))
	}))
	serverCert, certPool := makeSelfSignedCertForHost(t, "speech.example.test")
	tlsSrv.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}}
	tlsSrv.StartTLS()
	defer tlsSrv.Close()
	_, tlsPort, err := net.SplitHostPort(tlsSrv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	// DNS server:
	// - "private.example.test" -> 10.0.0.5 (RFC1918 private)
	// - "loopback.example.test" -> 127.0.0.1 (loopback)
	// - "speech.example.test" -> 127.0.0.1 on 1st query, 192.0.2.99 on any subsequent query
	var speechDNSCount atomic.Int32
	dnsResolver, _ := startTestDNSServer(t, func(host string) ([4]byte, bool) {
		switch host {
		case "private.example.test":
			return [4]byte{10, 0, 0, 5}, true
		case "loopback.example.test":
			return [4]byte{127, 0, 0, 1}, true
		case "speech.example.test":
			if speechDNSCount.Add(1) == 1 {
				return [4]byte{127, 0, 0, 1}, true
			}
			return [4]byte{192, 0, 2, 99}, true
		default:
			return [4]byte{}, false
		}
	})

	// 1. Personal client MUST ignore proxy (both env vars and explicit proxyFn)
	// and connect directly to the pinned validated IP while preserving TLS SNI
	// and hostname certificate verification.
	allowLoopbackOnly := func(ip netip.Addr) bool {
		if ip == netip.MustParseAddr("127.0.0.1") {
			return false
		}
		return userAuxAddrBlocked(ip)
	}
	personalClient := newAuxHTTPClientWithProxy(allowLoopbackOnly, false, http.ProxyURL(proxyURL), dnsResolver)
	if tr, ok := personalClient.Transport.(*auxValidatingTransport); ok && tr.direct != nil {
		tr.direct.TLSClientConfig = &tls.Config{RootCAs: certPool}
	}
	reqDirect, err := http.NewRequest(http.MethodPost, "https://speech.example.test:"+tlsPort+"/v1/audio/transcriptions", strings.NewReader("ok"))
	if err != nil {
		t.Fatal(err)
	}
	respDirect, err := personalClient.Do(reqDirect)
	if err != nil {
		t.Fatalf("personal direct HTTPS with pinned IP failed: %v", err)
	}
	bodyDirect, _ := io.ReadAll(respDirect.Body)
	respDirect.Body.Close()
	if proxyHits.Load() != 0 {
		t.Fatalf("personal connection must NEVER use proxy (proxyHits=%d)", proxyHits.Load())
	}
	if directHits.Load() != 1 || !strings.Contains(string(bodyDirect), "direct-ok") {
		t.Fatalf("expected direct HTTPS hit, directHits=%d body=%s", directHits.Load(), bodyDirect)
	}
	if sni, _ := gotSNI.Load().(string); sni != "speech.example.test" {
		t.Fatalf("expected TLS SNI speech.example.test, got %q", sni)
	}
	if speechDNSCount.Load() != 1 {
		t.Fatalf("expected single DNS lookup with pinned IP dial, got %d lookups", speechDNSCount.Load())
	}

	// Verify TLS cert hostname verification is enforced (cert for speech.example.test
	// must fail when dialing a different hostname resolving to the same IP).
	reqWrongHost, err := http.NewRequest(http.MethodGet, "https://loopback.example.test:"+tlsPort+"/v1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if rWrong, err := personalClient.Do(reqWrongHost); err == nil {
		rWrong.Body.Close()
		t.Fatal("expected TLS certificate hostname mismatch error for loopback.example.test")
	}

	// 2. Personal client with real userAuxAddrBlocked MUST reject DNS resolving
	// to private or loopback IPs and NEVER contact the proxy.
	strictUserClient := newAuxHTTPClientWithProxy(userAuxAddrBlocked, false, http.ProxyURL(proxyURL), dnsResolver)
	for _, target := range []string{
		"http://private.example.test:8080/v1",
		"http://loopback.example.test:" + tlsPort + "/v1",
	} {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		r, err := strictUserClient.Do(req)
		if err == nil {
			r.Body.Close()
			t.Fatalf("expected blocked error for %s, got HTTP %d", target, r.StatusCode)
		}
		if !errors.Is(err, errAuxAddrBlocked) {
			t.Fatalf("expected errAuxAddrBlocked for %s, got %v", target, err)
		}
		if proxyHits.Load() != 0 {
			t.Fatalf("proxy must not be contacted for %s (proxyHits=%d)", target, proxyHits.Load())
		}
	}

	// 3. Default newSpeechHTTPClient(..., false) and newAuxHTTPClient(..., false)
	// have no proxy configured even when HTTP_PROXY / HTTPS_PROXY env vars are set.
	for name, cli := range map[string]*http.Client{
		"speech-user": newSpeechHTTPClient(userAuxAddrBlocked, false),
		"aux-user":    newAuxHTTPClient(userAuxAddrBlocked, false),
	} {
		tr, ok := cli.Transport.(*auxValidatingTransport)
		if !ok {
			t.Fatalf("%s: expected *auxValidatingTransport, got %T", name, cli.Transport)
		}
		if tr.proxyFn != nil || tr.proxied != nil {
			t.Fatalf("%s: personal client must have nil proxyFn and nil proxied transport", name)
		}
		if tr.direct == nil || tr.direct.Proxy != nil {
			t.Fatalf("%s: personal direct transport must have Proxy == nil", name)
		}
	}

	// 4. Organization (admin) client continues to support outbound proxy.
	adminClient := newAuxHTTPClientWithProxy(adminAuxAddrBlocked, true, http.ProxyURL(proxyURL), dnsResolver)
	reqAdmin, err := http.NewRequest(http.MethodPost, "http://org-upstream.example.test/v1", strings.NewReader("ok"))
	if err != nil {
		t.Fatal(err)
	}
	respAdmin, err := adminClient.Do(reqAdmin)
	if err != nil {
		t.Fatalf("admin client via proxy should succeed: %v", err)
	}
	respAdmin.Body.Close()
	if proxyHits.Load() != 1 {
		t.Fatalf("expected admin connection to go through proxy (proxyHits=%d)", proxyHits.Load())
	}
}

func TestSpeechKeyURLBindingCannotBeBypassed(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	const userSecret = "sk-user-bound-secret-aaaa"
	const orgSecret = "sk-org-bound-secret-bbbb"

	var srvBAuth atomic.Value
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"text":"from-a"}`))
	}))
	defer srvA.Close()
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srvBAuth.Store(r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"text":"from-b"}`))
	}))
	defer srvB.Close()
	h.srv.speechAdminClient = srvA.Client()
	h.srv.speechUserClient = srvA.Client()

	// 1. Personal speech: save URL A + key, then clear base_url to "", then set URL B without key.
	// Clearing base_url must clear the saved key so B NEVER receives userSecret.
	mustStatus(t, alice.do("PUT", "/api/speech/user-connection", map[string]any{
		"source":   "user",
		"base_url": srvA.URL + "/v1",
		"model":    "gpt-transcribe",
		"api_key":  userSecret,
	}), http.StatusOK, "alice save url A + key")

	clearResp := alice.do("PUT", "/api/speech/user-connection", map[string]any{
		"base_url": "",
	})
	mustStatus(t, clearResp, http.StatusOK, "alice clear base_url")
	if clearResp.json()["has_key"] != false {
		t.Fatalf("clearing personal speech base_url must clear saved key, got has_key=%v", clearResp.json()["has_key"])
	}

	mustStatus(t, alice.do("PUT", "/api/speech/user-connection", map[string]any{
		"source":   "user",
		"base_url": srvB.URL + "/v1",
		"model":    "gpt-transcribe",
	}), http.StatusOK, "alice set url B after clear")
	trUser := doRawSpeech(alice, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(1000))
	mustStatus(t, trUser, http.StatusOK, "alice transcribe on B")
	if got, _ := srvBAuth.Load().(string); got != "" {
		t.Fatalf("SECURITY VIOLATION: personal speech key leaked to B after clear: auth=%q", got)
	}

	// 2. Personal speech: saving a key while base_url is empty, then setting URL B without key -> 400 api_key_required.
	mustStatus(t, alice.do("PUT", "/api/speech/user-connection", map[string]any{
		"base_url": "",
		"api_key":  userSecret,
	}), http.StatusOK, "alice save orphan key with empty url")
	rFromEmpty := alice.do("PUT", "/api/speech/user-connection", map[string]any{
		"source":   "user",
		"base_url": srvB.URL + "/v1",
		"model":    "gpt-transcribe",
	})
	mustStatus(t, rFromEmpty, http.StatusBadRequest, "personal empty->B without key must fail")
	if rFromEmpty.json()["code"] != "api_key_required" {
		t.Fatalf("expected api_key_required for personal empty->B, got %+v", rFromEmpty.json())
	}

	// 3. Organization speech: save URL A + key, clear base_url to "", then set URL B without key.
	// Clearing base_url must clear the saved org key so B NEVER receives orgSecret.
	srvBAuth.Store("")
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingSpeechBaseURL:   srvA.URL + "/v1",
			SettingSpeechModel:     "gpt-transcribe",
			SettingSpeechAPIKey:    orgSecret,
			SettingSpeechAllowUser: false,
		},
	}), http.StatusOK, "admin save org url A + key")

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingSpeechBaseURL: ""},
	}), http.StatusOK, "admin clear org base_url")
	if h.srv.sysSettings.SpeechOrgSnapshot().KeySet {
		t.Fatal("clearing org speech_base_url must clear saved org speech_api_key")
	}

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingSpeechBaseURL: srvB.URL + "/v1"},
	}), http.StatusOK, "admin set org url B after clear")
	trOrg := doRawSpeech(alice, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(1000))
	mustStatus(t, trOrg, http.StatusOK, "org transcribe on B")
	if got, _ := srvBAuth.Load().(string); got != "" {
		t.Fatalf("SECURITY VIOLATION: org speech key leaked to B after clear: auth=%q", got)
	}

	// 4. Organization speech: DELETE /api/admin/settings/speech_base_url (Reset) must also clear saved org key.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingSpeechBaseURL: srvA.URL + "/v1",
			SettingSpeechAPIKey:  orgSecret,
		},
	}), http.StatusOK, "admin re-save org url A + key")
	mustStatus(t, admin.do("DELETE", "/api/admin/settings/"+SettingSpeechBaseURL, nil), http.StatusOK, "admin reset org base_url")
	if h.srv.sysSettings.SpeechOrgSnapshot().KeySet {
		t.Fatal("resetting org speech_base_url must clear saved org speech_api_key")
	}

	// 5. Organization speech: key exists with empty base_url -> setting URL B without key -> 400 api_key_required.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingSpeechAPIKey: orgSecret},
	}), http.StatusOK, "admin save org key with empty url")
	rOrgFromEmpty := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingSpeechBaseURL: srvB.URL + "/v1"},
	})
	mustStatus(t, rOrgFromEmpty, http.StatusBadRequest, "org empty->B without key must fail")
	if rOrgFromEmpty.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required for org empty->B, got %+v", rOrgFromEmpty.json())
	}
}

func TestSpeechEnvLockedKeyBlocksURLChange(t *testing.T) {
	const envSecret = "sk-env-speech-secret-9999"
	h := newHarness(t, func(c *config.Config) {
		c.SpeechAPIKey = envSecret
		c.EnvSet = map[string]bool{
			"CORRAL_SPEECH_API_KEY": true,
		}
	})
	admin := h.admin()

	// When CORRAL_SPEECH_API_KEY is env-locked and CORRAL_SPEECH_BASE_URL is NOT env-locked,
	// admin MUST NOT be allowed to set or change speech_base_url to redirect the env secret.
	rSet := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingSpeechBaseURL: "https://attacker.example.com/v1",
			SettingSpeechModel:   "gpt-transcribe",
		},
	})
	if rSet.Status != http.StatusConflict && rSet.Status != http.StatusBadRequest {
		t.Fatalf("expected 409/400 when changing speech_base_url while speech_api_key is env-locked, got %d: %s", rSet.Status, rSet.Body)
	}
	if h.srv.sysSettings.SpeechOrgSnapshot().BaseURL != "" {
		t.Fatalf("speech_base_url must remain empty, got %q", h.srv.sysSettings.SpeechOrgSnapshot().BaseURL)
	}

	// Even if DB previously had a URL before restart, admin cannot change or reset it while key is env-locked.
	if err := h.store.SetSystemSettings(t.Context(), map[string]string{
		SettingSpeechBaseURL: "https://trusted.example.com/v1",
	}, nil); err != nil {
		t.Fatal(err)
	}
	h.srv.sysSettings.Reload(t.Context())

	rChg := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingSpeechBaseURL: "https://attacker.example.com/v1"},
	})
	if rChg.Status != http.StatusConflict && rChg.Status != http.StatusBadRequest {
		t.Fatalf("expected rejection changing pre-existing speech_base_url under env-locked key, got %d: %s", rChg.Status, rChg.Body)
	}
	rDel := admin.do("DELETE", "/api/admin/settings/"+SettingSpeechBaseURL, nil)
	if rDel.Status != http.StatusConflict && rDel.Status != http.StatusBadRequest {
		t.Fatalf("expected rejection resetting speech_base_url under env-locked key, got %d: %s", rDel.Status, rDel.Body)
	}
	// Changing non-URL speech settings (e.g. model) still works.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingSpeechModel: "qwen3-asr-flash"},
	}), http.StatusOK, "admin can still update speech_model")
	_ = store.SpeechSourceOrg
}

func TestSpeechConcurrentSaveConflict(t *testing.T) {
	const (
		urlA        = "https://speech-a.example.com/v1"
		urlB        = "https://speech-b.example.com/v1"
		keyA        = "sk-speech-key-A-1111"
		keyB        = "sk-speech-key-B-2222"
		orgKeyA     = "sk-org-speech-key-A-3333"
		orgKeyB     = "sk-org-speech-key-B-4444"
		conflictMsg = "settings were modified elsewhere; please reopen and try again"
	)

	t.Run("personal_keep_key_vs_concurrent_url_and_key_change", func(t *testing.T) {
		h := newHarness(t)
		h.srv.speechUserClient = &http.Client{}
		admin := h.admin()
		alice := h.member(admin, "alice")

		mustStatus(t, alice.do("PUT", "/api/speech/user-connection", map[string]any{
			"source":   "user",
			"base_url": urlA,
			"model":    "m1",
			"api_key":  keyA,
		}), http.StatusOK, "seed alice speech A+keyA")

		entered := make(chan struct{})
		release := make(chan struct{})
		h.srv.beforeSpeechKeepKeySave = func() {
			close(entered)
			<-release
		}

		// Request 1: keep-key save on urlA (updating model only).
		req1Done := make(chan resp, 1)
		go func() {
			req1Done <- alice.do("PUT", "/api/speech/user-connection", map[string]any{
				"source":   "user",
				"base_url": urlA,
				"model":    "m2-stale",
			})
		}()

		<-entered
		// Request 2: concurrent full save switching to urlB + keyB.
		mustStatus(t, alice.do("PUT", "/api/speech/user-connection", map[string]any{
			"source":   "user",
			"base_url": urlB,
			"model":    "m3-b",
			"api_key":  keyB,
		}), http.StatusOK, "concurrent save B+keyB")

		h.srv.beforeSpeechKeepKeySave = nil
		close(release)

		r1 := <-req1Done
		mustStatus(t, r1, http.StatusConflict, "stale keep-key save must return 409")
		if r1.json()["code"] != "settings_conflict" {
			t.Fatalf("expected settings_conflict code, got %+v", r1.json())
		}
		if r1.json()["message"] != conflictMsg {
			t.Fatalf("expected conflict message %q, got %+v", conflictMsg, r1.json())
		}

		// Verify DB kept (urlB, m3-b, keyB) and NEVER paired urlA with keyB.
		u, err := h.store.UserByName(t.Context(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := h.store.SpeechConfigOf(t.Context(), u.ID)
		if err != nil {
			t.Fatal(err)
		}
		gotKey, err := h.srv.openSpeechUserKey(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.BaseURL != urlB || cfg.Model != "m3-b" || gotKey != keyB {
			t.Fatalf("SECURITY/CONSISTENCY VIOLATION: got url=%q model=%q key=%q; want (%q, m3-b, %q)", cfg.BaseURL, cfg.Model, gotKey, urlB, keyB)
		}
	})

	t.Run("personal_concurrent_goroutines_never_mismatch", func(t *testing.T) {
		h := newHarness(t)
		h.srv.speechUserClient = &http.Client{}
		admin := h.admin()
		alice := h.member(admin, "alice")
		u, err := h.store.UserByName(t.Context(), "alice")
		if err != nil {
			t.Fatal(err)
		}

		mustStatus(t, alice.do("PUT", "/api/speech/user-connection", map[string]any{
			"source":   "user",
			"base_url": urlA,
			"model":    "m1",
			"api_key":  keyA,
		}), http.StatusOK, "seed alice speech")

		const workers = 4
		const iters = 15
		var wg sync.WaitGroup
		errCh := make(chan string, workers*iters)

		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < iters; i++ {
					var r resp
					switch (id + i) % 3 {
					case 0:
						// Keep-key save on urlA
						r = alice.do("PUT", "/api/speech/user-connection", map[string]any{
							"source":   "user",
							"base_url": urlA,
							"model":    "m-keep",
						})
						if r.Status != http.StatusOK && r.Status != http.StatusBadRequest && r.Status != http.StatusConflict {
							errCh <- "unexpected status on keep-key: " + string(r.Body)
						}
					case 1:
						// Full save (urlB, keyB)
						r = alice.do("PUT", "/api/speech/user-connection", map[string]any{
							"source":   "user",
							"base_url": urlB,
							"model":    "m-b",
							"api_key":  keyB,
						})
						if r.Status != http.StatusOK {
							errCh <- "unexpected status on save B: " + string(r.Body)
						}
					case 2:
						// Full save (urlA, keyA)
						r = alice.do("PUT", "/api/speech/user-connection", map[string]any{
							"source":   "user",
							"base_url": urlA,
							"model":    "m-a",
							"api_key":  keyA,
						})
						if r.Status != http.StatusOK {
							errCh <- "unexpected status on save A: " + string(r.Body)
						}
					}
					cfg, err := h.store.SpeechConfigOf(t.Context(), u.ID)
					if err != nil {
						errCh <- "read cfg: " + err.Error()
						return
					}
					gotKey, err := h.srv.openSpeechUserKey(cfg)
					if err != nil {
						errCh <- "open key: " + err.Error()
						return
					}
					if (cfg.BaseURL == urlA && gotKey == keyB) || (cfg.BaseURL == urlB && gotKey == keyA) {
						errCh <- "MISMATCH: url=" + cfg.BaseURL + " key=" + gotKey
						return
					}
				}
			}(w)
		}
		wg.Wait()
		close(errCh)
		for msg := range errCh {
			t.Fatal(msg)
		}
	})

	t.Run("org_keep_key_vs_concurrent_db_change", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()

		// Case 1: DB initially has (urlA, orgKeyA); admin saves keep-key update with urlA + model m2,
		// while a concurrent write switches DB to (urlB, orgKeyB) right before persistence.
		mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
			"values": map[string]any{
				SettingSpeechBaseURL: urlA,
				SettingSpeechModel:   "m1",
				SettingSpeechAPIKey:  orgKeyA,
			},
		}), http.StatusOK, "seed org speech A+keyA")

		sealedB, err := h.srv.vault.Seal([]byte(orgKeyB), systemSecretAAD(store.SystemSecretSpeechAPIKey))
		if err != nil {
			t.Fatal(err)
		}
		h.srv.sysSettings.beforeWrite = func() {
			if err := h.store.SetSystemSettingsAndSecret(
				t.Context(),
				map[string]string{
					SettingSpeechBaseURL: urlB,
					SettingSpeechModel:   "m3-b",
				},
				"set",
				&store.SystemSecretRow{
					Name:       store.SystemSecretSpeechAPIKey,
					Ciphertext: sealedB.Ciphertext,
					WrappedKey: sealedB.WrappedKey,
					KeyID:      sealedB.KeyID,
					Hint:       secretHint(orgKeyB),
				},
				store.SystemSecretSpeechAPIKey,
				nil,
			); err != nil {
				t.Errorf("inject concurrent org speech write: %v", err)
			}
		}

		r := admin.do("PUT", "/api/admin/settings", map[string]any{
			"values": map[string]any{
				SettingSpeechBaseURL: urlA,
				SettingSpeechModel:   "m2-stale",
			},
		})
		h.srv.sysSettings.beforeWrite = nil
		mustStatus(t, r, http.StatusConflict, "stale org speech keep-key save must return 409")
		if r.json()["error"] != "settings_conflict" {
			t.Fatalf("expected settings_conflict, got %+v", r.json())
		}
		if r.json()["message"] != conflictMsg {
			t.Fatalf("expected conflict message %q, got %+v", conflictMsg, r.json())
		}

		snap := h.srv.sysSettings.SpeechOrgSnapshot()
		if snap.BaseURL != urlB || snap.Model != "m3-b" || snap.APIKey != orgKeyB {
			t.Fatalf("org speech mismatch after conflict: url=%q model=%q key=%q", snap.BaseURL, snap.Model, snap.APIKey)
		}

		// Case 2: DB initially empty (no key); admin saves urlA (no key) while concurrent write inserts (urlB, orgKeyB).
		mustStatus(t, admin.do("DELETE", "/api/admin/settings/"+SettingSpeechBaseURL, nil), http.StatusOK, "reset org speech url")
		h.srv.sysSettings.beforeWrite = func() {
			if err := h.store.SetSystemSettingsAndSecret(
				t.Context(),
				map[string]string{
					SettingSpeechBaseURL: urlB,
					SettingSpeechModel:   "m4-b",
				},
				"set",
				&store.SystemSecretRow{
					Name:       store.SystemSecretSpeechAPIKey,
					Ciphertext: sealedB.Ciphertext,
					WrappedKey: sealedB.WrappedKey,
					KeyID:      sealedB.KeyID,
					Hint:       secretHint(orgKeyB),
				},
				store.SystemSecretSpeechAPIKey,
				nil,
			); err != nil {
				t.Errorf("inject concurrent org speech insert: %v", err)
			}
		}
		r2 := admin.do("PUT", "/api/admin/settings", map[string]any{
			"values": map[string]any{
				SettingSpeechBaseURL: urlA,
				SettingSpeechModel:   "m-stale-empty",
			},
		})
		h.srv.sysSettings.beforeWrite = nil
		mustStatus(t, r2, http.StatusConflict, "stale org speech empty->A save must return 409")
		if r2.json()["error"] != "settings_conflict" {
			t.Fatalf("expected settings_conflict, got %+v", r2.json())
		}
		snap2 := h.srv.sysSettings.SpeechOrgSnapshot()
		if snap2.BaseURL != urlB || snap2.Model != "m4-b" || snap2.APIKey != orgKeyB {
			t.Fatalf("org speech mismatch after empty->A conflict: url=%q model=%q key=%q", snap2.BaseURL, snap2.Model, snap2.APIKey)
		}
	})
}

func TestSpeechUpstreamAuthCodeAndMaskedKeyRedaction(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided: sk-corra****************************9999. Also sk-corra************."}}`))
	}))
	defer upstream.Close()
	h.srv.speechAdminClient = upstream.Client()

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingSpeechBaseURL: upstream.URL + "/v1",
			SettingSpeechModel:   "gpt-transcribe",
			SettingSpeechAPIKey:  "sk-corral-invalid-test-key-9999",
		},
	}), http.StatusOK, "configure bad-key speech")

	rTrans := doRawSpeech(admin, "POST", "/api/speech/transcribe", "audio/wav", speech.BuildSilentWAV(500))
	mustStatus(t, rTrans, http.StatusBadGateway, "transcribe 401")
	if got := rTrans.json()["code"]; got != speech.CodeProviderAuth {
		t.Fatalf("expected %s, got %+v", speech.CodeProviderAuth, rTrans.json())
	}

	rTest := admin.do("POST", "/api/admin/settings/speech/test", map[string]any{})
	mustStatus(t, rTest, http.StatusBadGateway, "admin speech test 401")
	msg, _ := rTest.json()["message"].(string)
	if strings.Contains(msg, "sk-corra") || strings.Contains(msg, "9999") {
		t.Fatalf("masked OpenAI API key fragment leaked in admin speech test error: %q", msg)
	}
	if !strings.Contains(msg, "…") {
		t.Fatalf("expected redacted placeholder in admin speech test error, got %q", msg)
	}
}
