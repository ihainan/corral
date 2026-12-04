package web

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ihainan/corral/internal/speech"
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
	if gotTerms, _ := lastTerms.Load().(string); gotTerms != "HEALTHCHECK, proxy_pass" {
		t.Fatalf("expected terms forwarded, got %q", gotTerms)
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
		"http://100.64.0.1/v1",          // CGNAT
		"http://100.100.100.200/v1",     // Alibaba metadata
		"http://169.254.169.254/v1",     // AWS/GCP/Azure metadata
		"http://[fd00::1]/v1",           // IPv6 ULA
		"http://[fd00:ec2::254]/v1",     // AWS IPv6 metadata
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
