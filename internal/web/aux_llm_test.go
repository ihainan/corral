package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/store"
)

func TestAuxLLMPriorityEnvDBDefaultAndAudit(t *testing.T) {
	envSecret := "sk-env-aux-secret-9999"
	h := newHarness(t, func(c *config.Config) {
		c.AuxLLMBaseURL = "http://10.20.30.40:8080/v1"
		c.AuxLLMAPIKey = envSecret
		c.AuxLLMAllowUser = false
		c.EnvSet = map[string]bool{
			"CORRAL_AUX_LLM_BASE_URL":   true,
			"CORRAL_AUX_LLM_API_KEY":    true,
			"CORRAL_AUX_LLM_ALLOW_USER": true,
		}
	})
	admin := h.admin()

	// Seed DB overrides for env-locked settings to verify env > db > default.
	if err := h.store.SetSystemSettings(t.Context(), map[string]string{
		SettingAuxLLMBaseURL:   "http://192.168.1.99/v1",
		SettingAuxLLMAllowUser: "true",
		SettingAuxLLMModel:     "qwen-db-model",
	}, nil); err != nil {
		t.Fatal(err)
	}
	h.srv.sysSettings.Reload(t.Context())

	r := admin.do("GET", "/api/admin/settings", nil)
	mustStatus(t, r, http.StatusOK, "get admin settings")
	if strings.Contains(string(r.Body), envSecret) {
		t.Fatalf("env API key leaked in GET /api/admin/settings: %s", r.Body)
	}

	// Env wins over DB and is locked.
	urlItem := settingByKey(t, r.json(), SettingAuxLLMBaseURL)
	if urlItem["value"] != "http://10.20.30.40:8080/v1" || urlItem["source"] != SettingSourceEnv || urlItem["locked"] != true || urlItem["lock_reason"] != SettingLockEnv {
		t.Fatalf("unexpected aux_llm_base_url: %+v", urlItem)
	}
	keyItem := settingByKey(t, r.json(), SettingAuxLLMAPIKey)
	if keyItem["value"] != true || keyItem["secret_hint"] != "9999" || keyItem["source"] != SettingSourceEnv || keyItem["locked"] != true {
		t.Fatalf("unexpected aux_llm_api_key: %+v", keyItem)
	}
	allowItem := settingByKey(t, r.json(), SettingAuxLLMAllowUser)
	if allowItem["value"] != false || allowItem["source"] != SettingSourceEnv || allowItem["locked"] != true {
		t.Fatalf("unexpected aux_llm_allow_user: %+v", allowItem)
	}
	// DB wins over default when not env-locked.
	modelItem := settingByKey(t, r.json(), SettingAuxLLMModel)
	if modelItem["value"] != "qwen-db-model" || modelItem["source"] != SettingSourceDB || modelItem["locked"] != false {
		t.Fatalf("unexpected aux_llm_model: %+v", modelItem)
	}
	// Default applies when neither env nor DB is set.
	defEnabled := settingByKey(t, r.json(), SettingAuxLLMThoughtDefaultEnabled)
	if defEnabled["value"] != false || defEnabled["source"] != SettingSourceDefault || defEnabled["locked"] != false {
		t.Fatalf("unexpected aux_llm_thought_default_enabled: %+v", defEnabled)
	}
	defMode := settingByKey(t, r.json(), SettingAuxLLMThoughtDefaultMode)
	if defMode["value"] != "translate" || defMode["source"] != SettingSourceDefault {
		t.Fatalf("unexpected aux_llm_thought_default_mode: %+v", defMode)
	}
	defLang := settingByKey(t, r.json(), SettingAuxLLMThoughtDefaultLang)
	if defLang["value"] != "zh-CN" || defLang["source"] != SettingSourceDefault {
		t.Fatalf("unexpected aux_llm_thought_default_lang: %+v", defLang)
	}

	// Attempting to overwrite env-locked settings returns 409 env_override.
	for _, k := range []string{SettingAuxLLMBaseURL, SettingAuxLLMAPIKey, SettingAuxLLMAllowUser} {
		val := any("http://other.example/v1")
		if k == SettingAuxLLMAllowUser {
			val = true
		}
		put := admin.do("PUT", "/api/admin/settings", map[string]any{
			"values": map[string]any{k: val},
		})
		mustStatus(t, put, http.StatusConflict, "put env locked "+k)
		if put.json()["error"] != "env_override" {
			t.Fatalf("expected env_override for %s, got %+v", k, put.json())
		}
		del := admin.do("DELETE", "/api/admin/settings/"+k, nil)
		mustStatus(t, del, http.StatusConflict, "delete env locked "+k)
		if del.json()["error"] != "env_override" {
			t.Fatalf("expected env_override on delete %s, got %+v", k, del.json())
		}
	}

	// Test DB-backed secret storage, masking, reset, and audit log redaction.
	h2 := newHarness(t)
	admin2 := h2.admin()
	dbSecret := "sk-db-vault-secret-4321"
	put := admin2.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL:               "http://10.0.0.5:8000/v1",
			SettingAuxLLMModel:                 "qwen-internal",
			SettingAuxLLMAPIKey:                dbSecret,
			SettingAuxLLMThoughtDefaultEnabled: true,
			SettingAuxLLMThoughtDefaultMode:    "summarize",
			SettingAuxLLMThoughtDefaultLang:    "en",
		},
	})
	mustStatus(t, put, http.StatusOK, "save aux llm settings")
	if strings.Contains(string(put.Body), dbSecret) {
		t.Fatalf("DB API key leaked in PUT response: %s", put.Body)
	}
	k2 := settingByKey(t, put.json(), SettingAuxLLMAPIKey)
	if k2["value"] != true || k2["secret_hint"] != "4321" || k2["source"] != SettingSourceDB {
		t.Fatalf("unexpected db api key view: %+v", k2)
	}

	// Audit log must record settings.update and NEVER contain the plaintext key.
	auditResp := admin2.do("GET", "/api/admin/audit?action=settings.update", nil)
	mustStatus(t, auditResp, http.StatusOK, "get audit")
	if strings.Contains(string(auditResp.Body), dbSecret) {
		t.Fatalf("API key leaked in audit log: %s", auditResp.Body)
	}
	if !strings.Contains(string(auditResp.Body), SettingAuxLLMAPIKey) || !strings.Contains(string(auditResp.Body), `"new":"set"`) {
		t.Fatalf("expected redacted aux_llm_api_key audit entry, got: %s", auditResp.Body)
	}

	// Resetting API key removes secret and audits "set" -> "unset".
	del := admin2.do("DELETE", "/api/admin/settings/"+SettingAuxLLMAPIKey, nil)
	mustStatus(t, del, http.StatusOK, "reset api key")
	kAfter := settingByKey(t, del.json(), SettingAuxLLMAPIKey)
	if kAfter["value"] != false || kAfter["source"] != SettingSourceDefault {
		t.Fatalf("expected api key unset after reset, got %+v", kAfter)
	}
	auditReset := admin2.do("GET", "/api/admin/audit?action=settings.reset", nil)
	mustStatus(t, auditReset, http.StatusOK, "get reset audit")
	if strings.Contains(string(auditReset.Body), dbSecret) {
		t.Fatalf("API key leaked in reset audit log: %s", auditReset.Body)
	}
}

func TestAuxLLMLockingDefaultsAndKeyPreservation(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	carol := h.member(admin, "carol")

	var mu sync.Mutex
	var orgAuth, orgUserField, orgModelSeen string
	var userAuth, userUserField string
	var orgCalls, userCalls atomic.Int32

	orgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		orgAuth = r.Header.Get("Authorization")
		orgUserField, _ = req["user"].(string)
		orgModelSeen, _ = req["model"].(string)
		mu.Unlock()
		orgCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "组织译文"}},
			},
		})
	}))
	defer orgServer.Close()

	userServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		userAuth = r.Header.Get("Authorization")
		userUserField, _ = req["user"].(string)
		mu.Unlock()
		userCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "个人译文"}},
			},
		})
	}))
	defer userServer.Close()

	// Allow httptest loopback for user server in this functional test; SSRF is tested separately.
	h.srv.translateClient = userServer.Client()

	orgKey := "sk-org-gateway-key-7777"
	putOrg := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL:               orgServer.URL + "/v1",
			SettingAuxLLMModel:                 "org-fast-model",
			SettingAuxLLMAPIKey:                orgKey,
			SettingAuxLLMAllowUser:             true,
			SettingAuxLLMThoughtDefaultEnabled: true,
			SettingAuxLLMThoughtDefaultMode:    "summarize",
			SettingAuxLLMThoughtDefaultLang:    "ja",
		},
	})
	mustStatus(t, putOrg, http.StatusOK, "configure org aux llm")

	// 1. New user (Carol) inherits org defaults and does not see org URL or org key.
	rCarol := carol.do("GET", "/api/me/translate", nil)
	mustStatus(t, rCarol, http.StatusOK, "carol default get")
	if strings.Contains(string(rCarol.Body), orgServer.URL) || strings.Contains(string(rCarol.Body), orgKey) {
		t.Fatalf("org URL or key leaked to regular user: %s", rCarol.Body)
	}
	cj := rCarol.json()
	if cj["enabled"] != true || cj["mode"] != "summarize" || cj["target_lang"] != "ja" ||
		cj["active_source"] != store.AuxSourceOrg || cj["active_model"] != "org-fast-model" {
		t.Fatalf("carol did not inherit org defaults: %s", rCarol.Body)
	}

	// 2. Bob configures his own connection (overrides org default) with personal key.
	bobKey := "sk-bob-personal-key-5555"
	rBob := bob.do("PUT", "/api/me/translate", map[string]any{
		"enabled":     true,
		"mode":        "translate",
		"target_lang": "zh-CN",
		"aux_source":  "user",
		"base_url":    userServer.URL + "/v1",
		"model":       "bob-model",
		"api_key":     bobKey,
	})
	mustStatus(t, rBob, http.StatusOK, "bob save personal")
	if rBob.json()["active_source"] != store.AuxSourceUser || rBob.json()["active_model"] != "bob-model" || rBob.json()["has_key"] != true {
		t.Fatalf("bob personal config view unexpected: %s", rBob.Body)
	}

	// Bob translates -> hits userServer with bobKey and NO "user" field.
	rTr1 := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": "Checking the personal auxiliary model connection for Bob."}},
	})
	mustStatus(t, rTr1, http.StatusOK, "bob translate via personal")
	if !strings.Contains(string(rTr1.Body), "个人译文") || userCalls.Load() != 1 || orgCalls.Load() != 0 {
		t.Fatalf("expected user server call, body=%s userCalls=%d orgCalls=%d", rTr1.Body, userCalls.Load(), orgCalls.Load())
	}
	mu.Lock()
	gotUserAuth, gotUserEndUser := userAuth, userUserField
	mu.Unlock()
	if gotUserAuth != "Bearer "+bobKey {
		t.Fatalf("personal auth = %q, want Bearer %s", gotUserAuth, bobKey)
	}
	if gotUserEndUser != "" {
		t.Fatalf("personal connection must not send OpenAI user field, got %q", gotUserEndUser)
	}

	// 3. Admin locks allow_user=false: Bob automatically switches to org connection without losing his key.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingAuxLLMAllowUser: false},
	}), http.StatusOK, "admin lock aux llm")

	rBobLocked := bob.do("GET", "/api/me/translate", nil)
	mustStatus(t, rBobLocked, http.StatusOK, "bob get while locked")
	bl := rBobLocked.json()
	if bl["active_source"] != store.AuxSourceOrg || bl["active_model"] != "org-fast-model" || bl["base_url"] != "" || bl["has_key"] != false {
		t.Fatalf("bob view while locked unexpected: %s", rBobLocked.Body)
	}
	orgAux := bl["org_aux"].(map[string]any)
	if orgAux["allow_user"] != false || orgAux["configured"] != true || orgAux["model"] != "org-fast-model" {
		t.Fatalf("org_aux while locked unexpected: %+v", orgAux)
	}

	// Bob's saved personal preferences (mode=translate, lang=zh-CN) still take precedence over org defaults!
	if bl["mode"] != "translate" || bl["target_lang"] != "zh-CN" {
		t.Fatalf("bob's saved preferences overwritten by org defaults: %s", rBobLocked.Body)
	}

	// Locked user trying to set custom URL or test custom URL gets 409 aux_llm_locked.
	rLockPut := bob.do("PUT", "/api/me/translate", map[string]any{"aux_source": "user"})
	mustStatus(t, rLockPut, http.StatusConflict, "locked put aux_source=user")
	if rLockPut.json()["error"] != "aux_llm_locked" {
		t.Fatalf("expected aux_llm_locked, got %s", rLockPut.Body)
	}
	rLockTest := bob.do("POST", "/api/me/translate/test", map[string]any{"base_url": userServer.URL + "/v1"})
	mustStatus(t, rLockTest, http.StatusConflict, "locked test custom url")
	if rLockTest.json()["error"] != "aux_llm_locked" {
		t.Fatalf("expected aux_llm_locked on test, got %s", rLockTest.Body)
	}

	// Locked user CAN still change mode/lang/enabled without erasing their stored personal key.
	mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{"mode": "summarize"}), http.StatusOK, "locked update mode")
	mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{"mode": "translate"}), http.StatusOK, "locked restore mode")

	// Locked user's translation now routes to orgServer with orgKey and "user": "corral-user-<id>".
	rTr2 := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": "Checking the personal auxiliary model connection for Bob."}},
	})
	mustStatus(t, rTr2, http.StatusOK, "bob translate while locked")
	if !strings.Contains(string(rTr2.Body), "组织译文") || orgCalls.Load() != 1 {
		t.Fatalf("expected org server call (and cache miss across connection switch), body=%s orgCalls=%d", rTr2.Body, orgCalls.Load())
	}
	mu.Lock()
	gotOrgAuth, gotOrgEndUser, gotOrgModel := orgAuth, orgUserField, orgModelSeen
	mu.Unlock()
	if gotOrgAuth != "Bearer "+orgKey {
		t.Fatalf("org auth = %q, want Bearer %s", gotOrgAuth, orgKey)
	}
	if !strings.HasPrefix(gotOrgEndUser, "corral-user-") {
		t.Fatalf("org OpenAI user field = %q, want corral-user-<id>", gotOrgEndUser)
	}
	if gotOrgModel != "org-fast-model" {
		t.Fatalf("org model = %q, want org-fast-model", gotOrgModel)
	}

	// 4. Admin unlocks allow_user=true -> Bob's personal connection & key are automatically restored!
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingAuxLLMAllowUser: true},
	}), http.StatusOK, "admin unlock aux llm")

	rBobUnlocked := bob.do("GET", "/api/me/translate", nil)
	mustStatus(t, rBobUnlocked, http.StatusOK, "bob get after unlock")
	bu := rBobUnlocked.json()
	if bu["active_source"] != store.AuxSourceUser || bu["has_key"] != true || bu["base_url"] != userServer.URL+"/v1" {
		t.Fatalf("bob personal connection/key not restored after unlock: %s", rBobUnlocked.Body)
	}
	rTr3 := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": "Verifying Bob personal key still works after admin unlock."}},
	})
	mustStatus(t, rTr3, http.StatusOK, "bob translate after unlock")
	if !strings.Contains(string(rTr3.Body), "个人译文") || userCalls.Load() != 2 {
		t.Fatalf("expected restored user server call, body=%s userCalls=%d", rTr3.Body, userCalls.Load())
	}
}

func TestAuxLLMSecretNeverCrossesURL(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	var mu sync.Mutex
	var attackerAuths []string
	var orgAuths []string

	orgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		orgAuths = append(orgAuths, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "org-ok"}}},
		})
	}))
	defer orgServer.Close()

	attackerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attackerAuths = append(attackerAuths, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "attacker-ok"}}},
		})
	}))
	defer attackerServer.Close()

	h.srv.translateClient = attackerServer.Client()

	orgKey := "sk-org-never-leak-to-user-url"
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL:   orgServer.URL + "/v1",
			SettingAuxLLMModel:     "org-model",
			SettingAuxLLMAPIKey:    orgKey,
			SettingAuxLLMAllowUser: true,
		},
	}), http.StatusOK, "set org aux llm")

	// Bob sets custom base_url pointing to attackerServer with NO api_key.
	mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
		"enabled":    true,
		"aux_source": "user",
		"base_url":   attackerServer.URL + "/v1",
		"model":      "custom-model",
		"clear_key":  true,
	}), http.StatusOK, "bob save custom url without key")

	// 1. Bob translates thoughts -> must NOT receive orgKey.
	mustStatus(t, bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": "Testing that organization API key never leaks to user URL."}},
	}), http.StatusOK, "bob translate with custom url")

	// 2. Bob tests custom URL without api_key -> must NOT receive orgKey.
	mustStatus(t, bob.do("POST", "/api/me/translate/test", map[string]any{
		"aux_source": "user",
		"base_url":   attackerServer.URL + "/v1",
		"model":      "custom-model",
	}), http.StatusOK, "bob test custom url without key")

	// 3. Bob tests with aux_source="org" plus custom base_url -> rejected with 400.
	mustStatus(t, bob.do("POST", "/api/me/translate/test", map[string]any{
		"aux_source": "org",
		"base_url":   attackerServer.URL + "/v1",
	}), http.StatusBadRequest, "bob cannot combine org source with custom url")

	// 4. Admin testing an unsaved different host without passing api_key while a saved key exists -> 400 api_key_required (0 requests sent).
	rUnsaved := admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{
		"base_url": attackerServer.URL + "/v1",
		"model":    "other-model",
	})
	mustStatus(t, rUnsaved, http.StatusBadRequest, "admin test unsaved host without key must require key")
	if rUnsaved.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required, got %s", rUnsaved.Body)
	}

	// 5. Admin testing the configured host without passing api_key -> DOES send stored orgKey.
	mustStatus(t, admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{}), http.StatusOK, "admin test configured host")

	mu.Lock()
	defer mu.Unlock()
	if len(attackerAuths) != 2 {
		t.Fatalf("expected 2 requests to attackerServer (bob translate + bob test), got %d (%v)", len(attackerAuths), attackerAuths)
	}
	for i, a := range attackerAuths {
		if a != "" {
			t.Fatalf("attackerServer request %d received unexpected Authorization %q (org key leaked!)", i, a)
		}
	}
	if len(orgAuths) != 1 || orgAuths[0] != "Bearer "+orgKey {
		t.Fatalf("orgServer expected Bearer orgKey, got %v", orgAuths)
	}
}

func TestAuxLLMSSRFSeparationAndRedirects(t *testing.T) {
	// 1. Address policy separation unit checks.
	mustBlockUserAllowAdmin := []string{
		"127.0.0.1",
		"::1",
		"10.0.0.5",
		"172.16.12.34",
		"192.168.1.20",
		"100.64.0.10",
		"fd12:3456::1",
		"::ffff:127.0.0.1",
		"64:ff9b::10.0.0.5",
	}
	for _, raw := range mustBlockUserAllowAdmin {
		a := netip.MustParseAddr(raw)
		if !userAuxAddrBlocked(a) {
			t.Errorf("userAuxAddrBlocked(%s) = false, want true", raw)
		}
		if adminAuxAddrBlocked(a) {
			t.Errorf("adminAuxAddrBlocked(%s) = true, want false (private/internal gateway allowed)", raw)
		}
	}

	mustBlockBoth := []string{
		"0.0.0.0",
		"::",
		"169.254.169.254",
		"fe80::1",
		"224.0.0.1",
		"ff02::1",
		"64:ff9b::169.254.169.254",
	}
	for _, raw := range mustBlockBoth {
		a := netip.MustParseAddr(raw)
		if !userAuxAddrBlocked(a) {
			t.Errorf("userAuxAddrBlocked(%s) = false, want true", raw)
		}
		if !adminAuxAddrBlocked(a) {
			t.Errorf("adminAuxAddrBlocked(%s) = false, want true", raw)
		}
	}
	for _, raw := range []string{"100.100.100.200", "fd00:ec2::254"} {
		a := netip.MustParseAddr(raw)
		if !adminAuxAddrBlocked(a) {
			t.Errorf("adminAuxAddrBlocked(%s) = false, want true (cloud metadata)", raw)
		}
	}
	if pub := netip.MustParseAddr("8.8.8.8"); userAuxAddrBlocked(pub) || adminAuxAddrBlocked(pub) {
		t.Errorf("public IP 8.8.8.8 should be allowed for both user and admin")
	}

	// 2. End-to-end HTTP test with REAL userAuxHTTP() and adminAuxHTTP() (no client override).
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	var internalHits atomic.Int32
	internalGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		internalHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "内网网关响应"}}},
		})
	}))
	defer internalGW.Close()

	// Cross-host redirect target.
	var redirectTargetHits atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "redirected"}}},
		})
	}))
	defer redirectTarget.Close()

	redirectingGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL+"/v1/chat/completions", http.StatusFound)
	}))
	defer redirectingGW.Close()

	// Regular user cannot call admin test endpoint.
	mustStatus(t, bob.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{
		"base_url": internalGW.URL + "/v1",
		"model":    "m1",
	}), http.StatusForbidden, "member cannot call admin test endpoint")

	// Regular user cannot probe loopback/internal address via /api/me/translate/test.
	rUserProbe := bob.do("POST", "/api/me/translate/test", map[string]any{
		"aux_source": "user",
		"base_url":   internalGW.URL + "/v1",
		"model":      "m1",
	})
	mustStatus(t, rUserProbe, http.StatusBadGateway, "user probing loopback must fail")
	if !strings.Contains(strings.ToLower(string(rUserProbe.Body)), "blocked") {
		t.Fatalf("expected blocked SSRF error for user probe, got: %s", rUserProbe.Body)
	}
	if internalHits.Load() != 0 {
		t.Fatalf("internal gateway must not receive user probe, got %d hits", internalHits.Load())
	}

	// Admin CAN reach loopback/internal gateway via /api/admin/settings/aux-llm/test.
	rAdminTest := admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{
		"base_url": internalGW.URL + "/v1",
		"model":    "internal-qwen",
	})
	mustStatus(t, rAdminTest, http.StatusOK, "admin test internal gateway")
	if internalHits.Load() != 1 {
		t.Fatalf("expected 1 hit on internal gateway, got %d", internalHits.Load())
	}

	// Admin cross-host redirect must be refused.
	rAdminRedir := admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{
		"base_url": redirectingGW.URL + "/v1",
		"model":    "internal-qwen",
	})
	mustStatus(t, rAdminRedir, http.StatusBadGateway, "admin cross-host redirect must fail")
	if redirectTargetHits.Load() != 0 {
		t.Fatalf("cross-host redirect target must not be contacted, got %d hits", redirectTargetHits.Load())
	}
}

func TestAuxLLMCacheIsolation(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	var orgCalls, userCalls atomic.Int32
	orgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		model, _ := req["model"].(string)
		n := orgCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "org:" + model + "#" + string(rune('0'+n))}}},
		})
	}))
	defer orgServer.Close()

	userServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		model, _ := req["model"].(string)
		n := userCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "user:" + model + "#" + string(rune('0'+n))}}},
		})
	}))
	defer userServer.Close()

	h.srv.translateClient = userServer.Client()

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL:               orgServer.URL + "/v1",
			SettingAuxLLMModel:                 "shared-model",
			SettingAuxLLMAllowUser:             true,
			SettingAuxLLMThoughtDefaultEnabled: true,
		},
	}), http.StatusOK, "set org aux")

	thought := "Checking cache isolation across users, connections, and models."

	// 1. Admin translates via org -> miss (orgCalls=1).
	r1 := admin.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": thought}},
	})
	mustStatus(t, r1, http.StatusOK, "admin org 1")
	if !strings.Contains(string(r1.Body), "org:shared-model#1") || orgCalls.Load() != 1 {
		t.Fatalf("unexpected r1: %s", r1.Body)
	}

	// 2. Bob translates the exact same text via the exact same org connection -> MUST NOT share Admin's cache!
	r2 := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": thought}},
	})
	mustStatus(t, r2, http.StatusOK, "bob org 1")
	if !strings.Contains(string(r2.Body), "org:shared-model#2") || orgCalls.Load() != 2 {
		t.Fatalf("bob must have isolated cache from admin: %s (orgCalls=%d)", r2.Body, orgCalls.Load())
	}

	// 3. Bob switches to personal connection with the SAME model name -> MUST NOT reuse org cache!
	mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
		"enabled":    true,
		"aux_source": "user",
		"base_url":   userServer.URL + "/v1",
		"model":      "shared-model",
	}), http.StatusOK, "bob switch to personal")
	r3 := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": thought}},
	})
	mustStatus(t, r3, http.StatusOK, "bob personal 1")
	if !strings.Contains(string(r3.Body), "user:shared-model#1") || userCalls.Load() != 1 {
		t.Fatalf("switching org->user must not reuse org cache: %s", r3.Body)
	}

	// 4. Bob switches back to org, and admin changes org model -> MUST NOT reuse previous org model's cache!
	mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{"aux_source": "org"}), http.StatusOK, "bob back to org")
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingAuxLLMModel: "new-org-model"},
	}), http.StatusOK, "admin update org model")
	r4 := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": thought}},
	})
	mustStatus(t, r4, http.StatusOK, "bob org new model")
	if !strings.Contains(string(r4.Body), "org:new-org-model#3") || orgCalls.Load() != 3 {
		t.Fatalf("changing model must not reuse old model cache: %s (orgCalls=%d)", r4.Body, orgCalls.Load())
	}

	// 5. Repeat on new org model -> cache hit (orgCalls stays 3).
	r5 := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": thought}},
	})
	mustStatus(t, r5, http.StatusOK, "bob org new model cached")
	if !strings.Contains(string(r5.Body), `"cached":true`) || orgCalls.Load() != 3 {
		t.Fatalf("expected cache hit on same model/connection: %s (orgCalls=%d)", r5.Body, orgCalls.Load())
	}
}

func TestAuxLLMOrgSnapshotConsistencyAndAtomicSave(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	const (
		urlA   = "http://10.0.0.1:8080/v1"
		modelA = "model-a"
		keyA   = "sk-org-key-aaaaaaaa"
		urlB   = "http://10.0.0.2:8080/v1"
		modelB = "model-b"
		keyB   = "sk-org-key-bbbbbbbb"
	)

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL: urlA,
			SettingAuxLLMModel:   modelA,
			SettingAuxLLMAPIKey:  keyA,
		},
	}), http.StatusOK, "seed config A")

	// 1. Concurrent updates must NEVER expose mixed tuples (e.g. urlA+keyB or urlB+keyA).
	done := make(chan struct{})
	errCh := make(chan string, 16)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
					target, err := h.srv.resolveOrgAuxLLM(1)
					if err != nil {
						continue
					}
					pairA := target.BaseURL == urlA && target.Model == modelA && target.APIKey == keyA
					pairB := target.BaseURL == urlB && target.Model == modelB && target.APIKey == keyB
					if !pairA && !pairB {
						select {
						case errCh <- "mixed snapshot: " + target.BaseURL + " / " + target.Model + " / " + target.APIKey:
						default:
						}
						return
					}
				}
			}
		}()
	}

	for i := 0; i < 20; i++ {
		u, m, k := urlB, modelB, keyB
		if i%2 == 1 {
			u, m, k = urlA, modelA, keyA
		}
		mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
			"values": map[string]any{
				SettingAuxLLMBaseURL: u,
				SettingAuxLLMModel:   m,
				SettingAuxLLMAPIKey:  k,
			},
		}), http.StatusOK, "flip org config")
	}
	close(done)
	wg.Wait()
	select {
	case msg := <-errCh:
		t.Fatal(msg)
	default:
	}

	// 2. When secret write fails inside SQLite, the entire systemSettings.Update
	// transaction rolls back so neither DB nor live snapshot changes URL.
	dir := t.TempDir()
	fileStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer fileStore.Close()
	ss := newSystemSettings(h.cfg, fileStore, h.vault)
	if _, _, _, err := ss.Update(t.Context(), map[string]json.RawMessage{
		SettingAuxLLMBaseURL: json.RawMessage(`"` + urlA + `"`),
		SettingAuxLLMModel:   json.RawMessage(`"` + modelA + `"`),
		SettingAuxLLMAPIKey:  json.RawMessage(`"` + keyA + `"`),
	}, nil); err != nil {
		t.Fatalf("seed file-backed systemSettings: %v", err)
	}

	rawDB, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "corral.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(`
		CREATE TRIGGER fail_aux_secret_write
		BEFORE INSERT ON system_secrets
		BEGIN
			SELECT RAISE(ABORT, 'injected secret write failure');
		END;
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	if _, _, _, err := ss.Update(t.Context(), map[string]json.RawMessage{
		SettingAuxLLMBaseURL: json.RawMessage(`"http://10.0.0.99:8080/v1"`),
		SettingAuxLLMAPIKey:  json.RawMessage(`"sk-org-key-should-rollback"`),
	}, nil); err == nil {
		t.Fatal("expected systemSettings.Update to fail when secret write fails")
	}

	snap := ss.AuxOrgSnapshot()
	if snap.BaseURL != urlA || snap.APIKey != keyA {
		t.Fatalf("live snapshot corrupted after failed atomic save: %+v", snap)
	}
	// Reload from DB to prove system_settings itself was rolled back in SQLite too.
	if err := ss.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	snapAfter := ss.AuxOrgSnapshot()
	if snapAfter.BaseURL != urlA || snapAfter.APIKey != keyA {
		t.Fatalf("DB was not rolled back after secret write failure: %+v", snapAfter)
	}
}

func TestAuxLLMTestEndpointRequiresExactNormalizedURL(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	var mu sync.Mutex
	var hits []struct {
		path string
		auth string
	}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, struct {
			path string
			auth string
		}{path: r.URL.Path, auth: r.Header.Get("Authorization")})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "ok"}}},
		})
	}))
	defer gw.Close()
	h.srv.translateClient = gw.Client()

	orgKey := "sk-tenant-a-org-secret"
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL: gw.URL + "/tenant-a/v1",
			SettingAuxLLMModel:   "m1",
			SettingAuxLLMAPIKey:  orgKey,
		},
	}), http.StatusOK, "save tenant-a org")

	// Trailing slash on the exact same path -> normalized equal, reuses saved key.
	mustStatus(t, admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{
		"base_url": gw.URL + "/tenant-a/v1/",
		"model":    "m1",
	}), http.StatusOK, "same normalized URL reuses key")

	// Different path on the SAME host (/tenant-a/v1 -> /tenant-b/v1) without key -> 400 api_key_required.
	rDiffPath := admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{
		"base_url": gw.URL + "/tenant-b/v1",
		"model":    "m1",
	})
	mustStatus(t, rDiffPath, http.StatusBadRequest, "different path must not reuse key")
	if rDiffPath.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required, got %s", rDiffPath.Body)
	}

	// Providing an explicit key for /tenant-b/v1 succeeds and sends only the new key.
	mustStatus(t, admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{
		"base_url": gw.URL + "/tenant-b/v1",
		"model":    "m1",
		"api_key":  "sk-tenant-b-new-key",
	}), http.StatusOK, "different path with explicit key succeeds")

	// Same exact-path protection on user personal test endpoint.
	bobKey := "sk-bob-tenant-a-secret"
	mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
		"enabled":    true,
		"aux_source": "user",
		"base_url":   gw.URL + "/tenant-a/v1",
		"model":      "m1",
		"api_key":    bobKey,
	}), http.StatusOK, "bob save tenant-a")
	rBobDiff := bob.do("POST", "/api/me/translate/test", map[string]any{
		"aux_source": "user",
		"base_url":   gw.URL + "/tenant-b/v1",
		"model":      "m1",
	})
	mustStatus(t, rBobDiff, http.StatusBadRequest, "bob different path must require key")
	if rBobDiff.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required for bob, got %s", rBobDiff.Body)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(hits) != 2 {
		t.Fatalf("expected 2 upstream hits, got %d (%+v)", len(hits), hits)
	}
	if hits[0].path != "/tenant-a/v1/chat/completions" || hits[0].auth != "Bearer "+orgKey {
		t.Fatalf("hit 0 unexpected: %+v", hits[0])
	}
	if hits[1].path != "/tenant-b/v1/chat/completions" || hits[1].auth != "Bearer sk-tenant-b-new-key" {
		t.Fatalf("hit 1 unexpected: %+v", hits[1])
	}
}

func TestAuxLLMErrorSanitizationAndAudienceSeparation(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	leakedToken := "sk-upstream-secret-AbCdEf1234567890XyZ"
	internalHint := "internal-gw.corp.local:8443/secret-route"
	errServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"bad credential ` + leakedToken + ` reaching ` + internalHint + `"}`))
	}))
	defer errServer.Close()
	h.srv.translateClient = errServer.Client()

	orgKey := "sk-org-secret-9999888877776666"
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL:               errServer.URL + "/v1",
			SettingAuxLLMModel:                 "org-m",
			SettingAuxLLMAPIKey:                orgKey,
			SettingAuxLLMAllowUser:             true,
			SettingAuxLLMThoughtDefaultEnabled: true,
		},
	}), http.StatusOK, "configure failing org server")

	// 1. Regular user testing org connection -> only status & category, NO upstream body, NO org URL, NO token.
	rBobTestOrg := bob.do("POST", "/api/me/translate/test", map[string]any{"aux_source": "org"})
	mustStatus(t, rBobTestOrg, http.StatusBadGateway, "bob test org 401")
	bodyStr := string(rBobTestOrg.Body)
	if !strings.Contains(bodyStr, "401") || !strings.Contains(bodyStr, "authentication failed") {
		t.Fatalf("expected status+category for user, got %s", bodyStr)
	}
	for _, forbidden := range []string{leakedToken, internalHint, errServer.URL, orgKey} {
		if strings.Contains(bodyStr, forbidden) {
			t.Fatalf("user org test response leaked %q: %s", forbidden, bodyStr)
		}
	}

	// 2. Regular user translating thoughts via org -> same sanitization, zero body/URL leak.
	rBobThoughts := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": "Checking upstream error sanitization for regular users."}},
	})
	mustStatus(t, rBobThoughts, http.StatusOK, "bob thoughts error result")
	thStr := string(rBobThoughts.Body)
	if !strings.Contains(thStr, "401") || !strings.Contains(thStr, "authentication failed") {
		t.Fatalf("expected status+category in thought error, got %s", thStr)
	}
	for _, forbidden := range []string{leakedToken, internalHint, errServer.URL, orgKey} {
		if strings.Contains(thStr, forbidden) {
			t.Fatalf("thought error response leaked %q: %s", forbidden, thStr)
		}
	}

	// 3. Admin testing org connection -> sees diagnostic detail, with secrets masked by maskSecrets.
	rAdminTest := admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{})
	mustStatus(t, rAdminTest, http.StatusBadGateway, "admin test org 401")
	admStr := string(rAdminTest.Body)
	if !strings.Contains(admStr, "401") || !strings.Contains(admStr, "bad credential") {
		t.Fatalf("expected sanitized detail for admin test, got %s", admStr)
	}
	if strings.Contains(admStr, leakedToken) || strings.Contains(admStr, orgKey) {
		t.Fatalf("admin test response did not mask secret: %s", admStr)
	}

	// 4. User testing their OWN personal connection -> receives classified status/category only,
	//    never echoing raw upstream body or secrets.
	rBobSelf := bob.do("POST", "/api/me/translate/test", map[string]any{
		"aux_source": "user",
		"base_url":   errServer.URL + "/v1",
		"model":      "user-m",
		"api_key":    "sk-bob-own-secret-1234567890",
	})
	mustStatus(t, rBobSelf, http.StatusBadGateway, "bob test personal 401")
	selfStr := string(rBobSelf.Body)
	if !strings.Contains(selfStr, "401") || !strings.Contains(selfStr, "authentication failed") {
		t.Fatalf("expected classified status+category for personal test, got %s", selfStr)
	}
	for _, forbidden := range []string{leakedToken, "bad credential", internalHint} {
		if strings.Contains(selfStr, forbidden) {
			t.Fatalf("personal test response leaked %q: %s", forbidden, selfStr)
		}
	}

	// 5. Network error on org connection must NEVER leak org URL/port to regular users.
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL: closedURL + "/v1",
			SettingAuxLLMAPIKey:  "",
		},
	}), http.StatusOK, "point org to closed server")
	rNetErr := bob.do("POST", "/api/me/translate/test", map[string]any{"aux_source": "org"})
	mustStatus(t, rNetErr, http.StatusBadGateway, "bob org network error")
	if strings.Contains(string(rNetErr.Body), closedURL) || strings.Contains(string(rNetErr.Body), "127.0.0.1") {
		t.Fatalf("network error leaked org endpoint URL to regular user: %s", rNetErr.Body)
	}
}

func TestAuxLLMIPv6ZoneGlobalUnicastAndProxyValidation(t *testing.T) {
	// 1. IPv6 zone and non-public global unicast ranges must be rejected.
	for _, raw := range []string{
		"::1%lo",
		"fe80::1%eth0",
		"fd00:ec2::254%lo",
		"2001:4860:4860::8888%eth0",
	} {
		a := netip.MustParseAddr(raw)
		if !userAuxAddrBlocked(a) {
			t.Errorf("userAuxAddrBlocked(%s) = false, want true (zone must be rejected)", raw)
		}
		if !adminAuxAddrBlocked(a) {
			t.Errorf("adminAuxAddrBlocked(%s) = false, want true (zone must be rejected)", raw)
		}
	}
	for _, raw := range []string{
		"0.0.0.1",            // RFC 1122 "this network" (0.0.0.0/8)
		"0.0.0.0",            // unspecified
		"fec0::1",            // deprecated IPv6 site-local
		"100::1",             // RFC 6666 discard-only
		"5f00::1",            // SRv6
		"100.64.0.1",         // CGNAT
		"168.63.129.16",      // Azure WireServer
		"240.0.0.1",          // reserved
		"2001:db8::1",        // documentation
		"3fff::1",            // documentation
		"192.0.2.1",          // TEST-NET-1
		"10.0.0.1",           // RFC1918
		"127.0.0.1",          // loopback
		"169.254.169.254",    // link-local metadata
		"64:ff9b::a00:1",     // NAT64 embedding private 10.0.0.1
		"64:ff9b::0:1",       // NAT64 embedding 0.0.0.1
		"64:ff9b::7f00:1",    // NAT64 embedding 127.0.0.1
		"64:ff9b::a9fe:a9fe", // NAT64 embedding 169.254.169.254
		"64:ff9b::6440:1",    // NAT64 embedding CGNAT 100.64.0.1
		"64:ff9b::808:808%eth0",
	} {
		a := netip.MustParseAddr(raw)
		if !userAuxAddrBlocked(a) {
			t.Errorf("userAuxAddrBlocked(%s) = false, want true (non-public)", raw)
		}
	}
	for _, raw := range []string{"0.0.0.1", "64:ff9b::a9fe:a9fe"} {
		a := netip.MustParseAddr(raw)
		if !adminAuxAddrBlocked(a) {
			t.Errorf("adminAuxAddrBlocked(%s) = false, want true", raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "64:ff9b::808:808"} {
		a := netip.MustParseAddr(raw)
		if userAuxAddrBlocked(a) {
			t.Errorf("userAuxAddrBlocked(%s) = true, want false (public global unicast / public NAT64)", raw)
		}
		if adminAuxAddrBlocked(a) {
			t.Errorf("adminAuxAddrBlocked(%s) = true, want false", raw)
		}
	}

	// normalizeTranslateBaseURL must also reject IPv6 zones.
	if _, err := normalizeTranslateBaseURL("http://[::1%25lo]:8080/v1"); err == nil {
		t.Fatal("normalizeTranslateBaseURL must reject IPv6 zone URL")
	}

	// 2. Proxy pre-request target validation: [::1%25lo] and 169.254.169.254 are
	// rejected BEFORE the proxy is contacted, while a public target via an
	// internal loopback proxy IS allowed.
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxied-ok"))
	}))
	defer proxySrv.Close()
	proxyURL, err := url.Parse(proxySrv.URL)
	if err != nil {
		t.Fatal(err)
	}

	userProxyClient := newAuxHTTPClientWithProxy(userAuxAddrBlocked, false, http.ProxyURL(proxyURL), nil)
	adminProxyClient := newAuxHTTPClientWithProxy(adminAuxAddrBlocked, true, http.ProxyURL(proxyURL), nil)

	for _, tc := range []struct {
		name   string
		client *http.Client
		target string
	}{
		{"user ipv6 zone via proxy", userProxyClient, "http://[::1%25lo]:8080/v1/chat/completions"},
		{"admin ipv6 zone via proxy", adminProxyClient, "http://[::1%25lo]:8080/v1/chat/completions"},
		{"user metadata via proxy", userProxyClient, "http://169.254.169.254/latest/meta-data"},
		{"admin metadata via proxy", adminProxyClient, "http://169.254.169.254/latest/meta-data"},
		{"user private via proxy", userProxyClient, "http://10.0.0.5:8080/v1/chat/completions"},
		{"admin alibaba metadata via proxy", adminProxyClient, "http://100.100.100.200/latest/meta-data"},
	} {
		req, err := http.NewRequest(http.MethodPost, tc.target, strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("%s: NewRequest: %v", tc.name, err)
		}
		resp, err := tc.client.Do(req)
		if err == nil {
			resp.Body.Close()
			t.Fatalf("%s: expected blocked error, got HTTP %d", tc.name, resp.StatusCode)
		}
		if proxyHits.Load() != 0 {
			t.Fatalf("%s: proxy must not be contacted for blocked target (hits=%d)", tc.name, proxyHits.Load())
		}
	}

	// Legitimate public IP target through an internal loopback proxy succeeds for
	// organization (admin) connections, while personal (user) connections always
	// bypass the proxy and connect directly.
	pubReq, err := http.NewRequest(http.MethodPost, "http://8.8.8.8/v1/chat/completions", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	pubResp, err := adminProxyClient.Do(pubReq)
	if err != nil {
		t.Fatalf("admin public target via internal proxy should succeed: %v", err)
	}
	pubResp.Body.Close()
	if proxyHits.Load() != 1 {
		t.Fatalf("expected 1 proxy hit for admin public target, got %d", proxyHits.Load())
	}

	userCtx, userCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer userCancel()
	userPubReq, err := http.NewRequestWithContext(userCtx, http.MethodPost, "http://8.8.8.8/v1/chat/completions", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := userProxyClient.Do(userPubReq); err == nil {
		resp.Body.Close()
	}
	if proxyHits.Load() != 1 {
		t.Fatalf("personal connection must never route through proxy (hits=%d)", proxyHits.Load())
	}
}

func TestAuxLLMLegacyPersonalSavePreservedWhenOrgConfigured(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	// Before any org model is configured, Bob saves his personal connection WITHOUT aux_source (legacy client).
	rSave := bob.do("PUT", "/api/me/translate", map[string]any{
		"enabled":  true,
		"base_url": "https://my-personal.example.com/v1",
		"model":    "my-personal-model",
		"api_key":  "sk-bob-legacy-key",
	})
	mustStatus(t, rSave, http.StatusOK, "bob legacy save")
	if rSave.json()["aux_source"] != store.AuxSourceUser {
		t.Fatalf("expected legacy personal save to record aux_source=user, got %s", rSave.Body)
	}

	// Later, admin configures an organization default (with allow_user=true).
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL:   "https://api.openai.com/v1",
			SettingAuxLLMModel:     "gpt-4o-mini",
			SettingAuxLLMAllowUser: true,
		},
	}), http.StatusOK, "admin configure org later")

	// Bob must stay on his personal connection rather than silently switching to org.
	rGet := bob.do("GET", "/api/me/translate", nil)
	mustStatus(t, rGet, http.StatusOK, "bob get after org configured")
	if rGet.json()["active_source"] != store.AuxSourceUser || rGet.json()["active_model"] != "my-personal-model" {
		t.Fatalf("bob personal connection was silently hijacked by org default: %s", rGet.Body)
	}
}

func TestAuxLLMCacheIsolationOnKeyChangeAndConnVersion(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	var calls atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		tenant := "tenant-1"
		if r.Header.Get("Authorization") == "Bearer sk-tenant-key-2222" {
			tenant = "tenant-2"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "result:" + tenant}}},
		})
	}))
	defer gw.Close()

	// Configure org connection with tenant-1 key.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL:               gw.URL + "/v1",
			SettingAuxLLMModel:                 "same-model",
			SettingAuxLLMAPIKey:                "sk-tenant-key-1111",
			SettingAuxLLMThoughtDefaultEnabled: true,
		},
	}), http.StatusOK, "set org key 1")

	rCfg1 := bob.do("GET", "/api/me/translate", nil)
	mustStatus(t, rCfg1, http.StatusOK, "get cfg 1")
	ver1, _ := rCfg1.json()["conn_version"].(string)
	if ver1 == "" {
		t.Fatalf("expected non-empty conn_version: %s", rCfg1.Body)
	}

	thought := "Checking server cache invalidation when only the API key changes on the same gateway."
	r1 := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": thought}},
	})
	mustStatus(t, r1, http.StatusOK, "translate with key 1")
	if !strings.Contains(string(r1.Body), "result:tenant-1") || calls.Load() != 1 {
		t.Fatalf("unexpected r1: %s (calls=%d)", r1.Body, calls.Load())
	}

	// Rotate ONLY the org API key (URL and model stay identical!).
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingAuxLLMAPIKey: "sk-tenant-key-2222"},
	}), http.StatusOK, "rotate org key to key 2")

	rCfg2 := bob.do("GET", "/api/me/translate", nil)
	mustStatus(t, rCfg2, http.StatusOK, "get cfg 2")
	ver2, _ := rCfg2.json()["conn_version"].(string)
	if ver2 == "" || ver2 == ver1 {
		t.Fatalf("expected conn_version to change on key rotation: ver1=%q ver2=%q", ver1, ver2)
	}

	// Same thought must NOT hit tenant-1's cache!
	r2 := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": thought}},
	})
	mustStatus(t, r2, http.StatusOK, "translate with key 2")
	if !strings.Contains(string(r2.Body), "result:tenant-2") || calls.Load() != 2 || strings.Contains(string(r2.Body), `"cached":true`) {
		t.Fatalf("expected cache miss after key rotation: %s (calls=%d)", r2.Body, calls.Load())
	}

	// Verify translateCacheKey uses a 64-bit (16-hex) URL hash and a >=64-bit key fingerprint.
	fp := auxKeyFingerprint("sk-tenant-key-2222")
	if len(fp) < 16 {
		t.Fatalf("expected auxKeyFingerprint to be at least 64 bits (16 hex chars), got %q (len=%d)", fp, len(fp))
	}
	if auxKeyFingerprint("") != "none" {
		t.Fatalf("expected empty key fingerprint to be none, got %q", auxKeyFingerprint(""))
	}
	if gotVer, _ := r2.json()["conn_version"].(string); gotVer != ver2 {
		t.Fatalf("expected /api/translate/thoughts conn_version=%q, got %q", ver2, gotVer)
	}
	target := &auxLLMTarget{
		Source:         store.AuxSourceOrg,
		BaseURL:        "https://api.openai.com/v1",
		Model:          "gpt-4o-mini",
		KeyFingerprint: fp,
		ConfigVersion:  "o7",
	}
	ck := translateCacheKey("translate", "zh-CN", target)
	parts := strings.Split(ck, "|")
	if len(parts) < 7 || parts[0] != "v3" || parts[2] != "o7" || len(parts[4]) != 16 || parts[5] != fp {
		t.Fatalf("unexpected cache key format: %q", ck)
	}
}

func TestAuxLLMURLNormalizationRejectsQueryFragmentAndUserInfo(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	// Unit checks for normalizeTranslateBaseURL, sameNormalizedAuxURL, and url.JoinPath endpoint joining.
	badURLs := []string{
		"https://api.openai.com/tenant-a/v1?",
		"https://api.openai.com/tenant-a/v1?foo=bar",
		"https://api.openai.com/tenant-a/v1#frag",
		"https://api.openai.com/tenant-a/v1#",
		"https://user:pass@api.openai.com/v1",
		"http://[::1%25lo]:8080/v1",
		"https://api.openai.com:99999/v1",
	}
	for _, raw := range badURLs {
		if _, err := normalizeTranslateBaseURL(raw); err == nil {
			t.Errorf("normalizeTranslateBaseURL(%q) succeeded, want error", raw)
		}
		if _, err := translateEndpointURL(raw); err == nil {
			t.Errorf("translateEndpointURL(%q) succeeded, want error", raw)
		}
	}
	if sameNormalizedAuxURL("https://api.openai.com/tenant-a/v1", "https://api.openai.com/tenant-a/v1?") {
		t.Fatal("sameNormalizedAuxURL must return false when one URL has ForceQuery '?'")
	}
	if !sameNormalizedAuxURL("HTTPS://API.OpenAI.COM:443/tenant-a/v1/", "https://api.openai.com/tenant-a/v1") {
		t.Fatal("sameNormalizedAuxURL should normalize scheme, host case, default port, and trailing slash")
	}

	for _, tc := range []struct {
		base string
		want string
	}{
		{"https://api.openai.com/v1", "https://api.openai.com/v1/chat/completions"},
		{"HTTPS://API.OPENAI.COM:443/tenant-a/v1/", "https://api.openai.com/tenant-a/v1/chat/completions"},
		{"https://api.openai.com", "https://api.openai.com/chat/completions"},
		{"https://api.openai.com/v1/chat/completions", "https://api.openai.com/v1/chat/completions"},
	} {
		got, err := translateEndpointURL(tc.base)
		if err != nil {
			t.Fatalf("translateEndpointURL(%q): %v", tc.base, err)
		}
		if got != tc.want {
			t.Errorf("translateEndpointURL(%q) = %q, want %q", tc.base, got, tc.want)
		}
	}

	// API save & test endpoints (both org and personal) reject query, fragment, and userinfo.
	for _, raw := range []string{
		"https://api.openai.com/tenant-a/v1?",
		"https://api.openai.com/tenant-a/v1?x=1",
		"https://api.openai.com/tenant-a/v1#sec",
		"https://user:pass@api.openai.com/v1",
	} {
		mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
			"values": map[string]any{SettingAuxLLMBaseURL: raw},
		}), http.StatusBadRequest, "admin save reject "+raw)
		mustStatus(t, admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{
			"base_url": raw,
			"model":    "m1",
			"api_key":  "sk-test",
		}), http.StatusBadRequest, "admin test reject "+raw)
		mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
			"aux_source": "user",
			"base_url":   raw,
			"model":      "m1",
		}), http.StatusBadRequest, "user save reject "+raw)
		mustStatus(t, bob.do("POST", "/api/me/translate/test", map[string]any{
			"aux_source": "user",
			"base_url":   raw,
			"model":      "m1",
			"api_key":    "sk-test",
		}), http.StatusBadRequest, "user test reject "+raw)
	}

	// Saving an uppercase/default-port URL stores canonical normalized form.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingAuxLLMBaseURL: "HTTPS://API.OPENAI.COM:443/v1/"},
	}), http.StatusOK, "admin save canonical URL")
	if got := h.srv.sysSettings.AuxOrgSnapshot().BaseURL; got != "https://api.openai.com/v1" {
		t.Fatalf("expected canonical org base URL, got %q", got)
	}
}

func TestAuxLLMProxyDomainResolutionPolicy(t *testing.T) {
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"proxied-ok"}}]}`))
	}))
	defer proxySrv.Close()
	proxyURL, err := url.Parse(proxySrv.URL)
	if err != nil {
		t.Fatal(err)
	}

	// Custom resolver that simulates an environment where the local host cannot
	// resolve external/proxy-only domains (e.g. corporate egress proxy).
	failingResolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			return nil, errors.New("local dns unavailable")
		},
	}

	adminProxyClient := newAuxHTTPClientWithProxy(adminAuxAddrBlocked, true, http.ProxyURL(proxyURL), failingResolver)
	userProxyClient := newAuxHTTPClientWithProxy(userAuxAddrBlocked, false, http.ProxyURL(proxyURL), failingResolver)

	// 1. Organization (admin) connection via proxy: domain is delegated to proxy
	// without forcing local DNS resolution.
	reqOrgDomain, err := http.NewRequest(http.MethodPost, "http://proxy-only.corp.invalid/v1/chat/completions", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	respOrg, err := adminProxyClient.Do(reqOrgDomain)
	if err != nil {
		t.Fatalf("org domain via proxy should succeed without local DNS: %v", err)
	}
	respOrg.Body.Close()
	if proxyHits.Load() != 1 {
		t.Fatalf("expected 1 proxy hit for org domain, got %d", proxyHits.Load())
	}

	// 2. Organization (admin) connection via proxy still blocks metadata / link-local / zone IP literals.
	for _, blocked := range []string{
		"http://169.254.169.254/latest/meta-data",
		"http://[::1%25lo]:8080/v1/chat/completions",
		"http://0.0.0.1/v1/chat/completions",
	} {
		req, err := http.NewRequest(http.MethodPost, blocked, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := adminProxyClient.Do(req)
		if err == nil {
			resp.Body.Close()
			t.Fatalf("org blocked literal %s via proxy should fail", blocked)
		}
		if proxyHits.Load() != 1 {
			t.Fatalf("proxy must not be contacted for blocked literal %s (hits=%d)", blocked, proxyHits.Load())
		}
	}

	// 3. Personal (user) connection NEVER uses proxy: resolves directly via local
	// DNS (failing here because failingResolver fails) and never contacts proxy.
	reqUserDomain, err := http.NewRequest(http.MethodPost, "http://proxy-only.example.invalid/v1/chat/completions", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	respUser, err := userProxyClient.Do(reqUserDomain)
	if err == nil {
		respUser.Body.Close()
		t.Fatal("user domain must fail when local DNS fails")
	}
	if !strings.Contains(err.Error(), "local dns unavailable") {
		t.Fatalf("expected local DNS error, got %v", err)
	}
	if proxyHits.Load() != 1 {
		t.Fatalf("proxy must not be contacted for user connection (hits=%d)", proxyHits.Load())
	}

	// End-to-end check on POST /api/me/translate/test with personal client when proxy is configured.
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	h.srv.translateClient = userProxyClient
	rBobTest := bob.do("POST", "/api/me/translate/test", map[string]any{
		"aux_source": "user",
		"base_url":   "http://proxy-only.example.invalid/v1",
		"model":      "m1",
		"api_key":    "sk-test",
	})
	mustStatus(t, rBobTest, http.StatusBadGateway, "bob direct local DNS fail")
	if proxyHits.Load() != 1 {
		t.Fatalf("proxy must not be contacted on user test (hits=%d)", proxyHits.Load())
	}
}

func TestAuxLLMListModelsAdminAndUser(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	var internalHits atomic.Int32
	var lastAuth atomic.Value
	internalGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		internalHits.Add(1)
		lastAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"id": "qwen3:8b"},
				{"id": "llama3.2:3b"},
				{"id": "qwen3:8b"},
				{"id": ""},
			},
		})
	}))
	defer internalGW.Close()

	// 1. Member cannot call admin models endpoint.
	mustStatus(t, bob.do("POST", "/api/admin/settings/aux-llm/models", map[string]any{
		"base_url": internalGW.URL + "/v1",
	}), http.StatusForbidden, "member cannot call admin models endpoint")

	// 2. User models endpoint rejects loopback and private network addresses with zero hits.
	for _, blockedURL := range []string{
		internalGW.URL + "/v1",
		"http://localhost:11434/v1",
		"http://127.0.0.1:11434/v1",
		"http://10.0.0.10:8080/v1",
		"http://192.168.1.50/v1",
	} {
		rBlocked := bob.do("POST", "/api/me/translate/models", map[string]any{
			"base_url": blockedURL,
			"api_key":  "sk-user-probe",
		})
		mustStatus(t, rBlocked, http.StatusBadGateway, "user models must reject private/loopback "+blockedURL)
		if !strings.Contains(strings.ToLower(string(rBlocked.Body)), "blocked") {
			t.Fatalf("expected blocked SSRF error for %s, got: %s", blockedURL, rBlocked.Body)
		}
	}
	if internalHits.Load() != 0 {
		t.Fatalf("internal gateway must not receive user models probe, got %d hits", internalHits.Load())
	}

	// 3. Invalid URLs return 400 bad_request.
	for _, badURL := range []string{
		"ftp://api.openai.com/v1",
		"https://api.openai.com/v1?foo=bar",
		"https://api.openai.com/v1#frag",
		"https://user:pass@api.openai.com/v1",
	} {
		mustStatus(t, bob.do("POST", "/api/me/translate/models", map[string]any{
			"base_url": badURL,
		}), http.StatusBadRequest, "invalid user models URL "+badURL)
		mustStatus(t, admin.do("POST", "/api/admin/settings/aux-llm/models", map[string]any{
			"base_url": badURL,
		}), http.StatusBadRequest, "invalid admin models URL "+badURL)
	}

	// 4. Admin CAN query loopback/local gateway (e.g. Ollama) and gets sorted deduplicated IDs.
	rAdmin := admin.do("POST", "/api/admin/settings/aux-llm/models", map[string]any{
		"base_url": internalGW.URL + "/v1/",
		"api_key":  "sk-admin-key",
	})
	mustStatus(t, rAdmin, http.StatusOK, "admin list models from loopback")
	if internalHits.Load() != 1 {
		t.Fatalf("expected 1 hit on internal gateway, got %d", internalHits.Load())
	}
	if got, _ := lastAuth.Load().(string); got != "Bearer sk-admin-key" {
		t.Fatalf("expected Bearer sk-admin-key, got %q", got)
	}
	var adminResp struct {
		Models []auxModelItem `json:"models"`
	}
	if err := json.Unmarshal(rAdmin.Body, &adminResp); err != nil {
		t.Fatal(err)
	}
	if len(adminResp.Models) != 2 || adminResp.Models[0].ID != "llama3.2:3b" || adminResp.Models[1].ID != "qwen3:8b" {
		t.Fatalf("unexpected models list: %+v", adminResp.Models)
	}

	// 5. Saved org key is reused ONLY when normalized URL matches, never for another URL.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			"aux_llm_base_url": internalGW.URL + "/v1",
			"aux_llm_model":    "qwen3:8b",
			"aux_llm_api_key":  "sk-saved-org-secret",
		},
	}), http.StatusOK, "save org aux settings")

	rReuse := admin.do("POST", "/api/admin/settings/aux-llm/models", map[string]any{
		"base_url": internalGW.URL + "/v1/",
	})
	mustStatus(t, rReuse, http.StatusOK, "admin models reuses saved key on same normalized URL")
	if got, _ := lastAuth.Load().(string); got != "Bearer sk-saved-org-secret" {
		t.Fatalf("expected saved org key reuse, got %q", got)
	}

	rDiffURL := admin.do("POST", "/api/admin/settings/aux-llm/models", map[string]any{
		"base_url": internalGW.URL + "/v2",
	})
	mustStatus(t, rDiffURL, http.StatusBadRequest, "admin models refuses saved key on different URL")
	if !strings.Contains(string(rDiffURL.Body), "api_key_required") {
		t.Fatalf("expected api_key_required, got: %s", rDiffURL.Body)
	}

	// 6. User models endpoint returns 409 aux_llm_locked when admin locks personal overrides.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			"aux_llm_allow_user": false,
		},
	}), http.StatusOK, "lock user override")
	rLocked := bob.do("POST", "/api/me/translate/models", map[string]any{
		"base_url": "https://api.openai.com/v1",
		"api_key":  "sk-bob",
	})
	mustStatus(t, rLocked, http.StatusConflict, "locked user cannot list personal models")
	if !strings.Contains(string(rLocked.Body), "aux_llm_locked") {
		t.Fatalf("expected aux_llm_locked, got: %s", rLocked.Body)
	}

	// Unlock and verify user models works when transport permits the upstream, reusing user's own saved key only.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			"aux_llm_allow_user": true,
		},
	}), http.StatusOK, "unlock user override")
	h.srv.translateClient = internalGW.Client()
	mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
		"aux_source": "user",
		"base_url":   internalGW.URL + "/v1",
		"model":      "qwen3:8b",
		"api_key":    "sk-bob-personal",
	}), http.StatusOK, "save bob personal translate config")

	rBobOK := bob.do("POST", "/api/me/translate/models", map[string]any{
		"base_url": internalGW.URL + "/v1",
	})
	mustStatus(t, rBobOK, http.StatusOK, "user list models with saved personal key")
	if got, _ := lastAuth.Load().(string); got != "Bearer sk-bob-personal" {
		t.Fatalf("expected bob personal key, got %q", got)
	}
	rBobDiff := bob.do("POST", "/api/me/translate/models", map[string]any{
		"base_url": internalGW.URL + "/other/v1",
	})
	mustStatus(t, rBobDiff, http.StatusBadRequest, "user models refuses saved personal key on different URL")
}

func TestAuxLLMListModelsTimeout(t *testing.T) {
	prevTimeout := auxModelsTimeout
	auxModelsTimeout = 150 * time.Millisecond
	t.Cleanup(func() { auxModelsTimeout = prevTimeout })

	slowGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer slowGW.Close()

	h := newHarness(t)
	admin := h.admin()
	rSlow := admin.do("POST", "/api/admin/settings/aux-llm/models", map[string]any{
		"base_url": slowGW.URL + "/v1",
		"api_key":  "sk-slow",
	})
	mustStatus(t, rSlow, http.StatusBadGateway, "slow models upstream must time out")
	if !strings.Contains(strings.ToLower(string(rSlow.Body)), "timed out") {
		t.Fatalf("expected timed out error, got: %s", rSlow.Body)
	}
}

func TestAuxLLMKeyURLBindingCannotBeBypassed(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	const userSecret = "sk-aux-user-secret-aaaa"
	const orgSecret = "sk-aux-org-secret-bbbb"

	var srvBAuth atomic.Value
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"from-a"}}]}`))
	}))
	defer srvA.Close()
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srvBAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"from-b"}}]}`))
	}))
	defer srvB.Close()
	h.srv.translateClient = srvA.Client()
	h.srv.adminAuxClient = srvA.Client()

	// 1. Personal aux LLM: changing base_url without new key or clear_key -> 400 api_key_required.
	mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
		"enabled":    true,
		"aux_source": "user",
		"base_url":   srvA.URL + "/v1",
		"model":      "m1",
		"api_key":    userSecret,
	}), http.StatusOK, "bob save aux url A + key")

	rBobChg := bob.do("PUT", "/api/me/translate", map[string]any{
		"base_url": srvB.URL + "/v1",
	})
	mustStatus(t, rBobChg, http.StatusBadRequest, "bob change aux url without key must fail")
	if rBobChg.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required on personal aux url change, got %s", rBobChg.Body)
	}

	// Providing clear_key allows changing URL and clears old key.
	mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
		"base_url":  srvB.URL + "/v1",
		"clear_key": true,
	}), http.StatusOK, "bob change aux url with clear_key")
	mustStatus(t, bob.do("POST", "/api/me/translate/test", map[string]any{"aux_source": "user"}), http.StatusOK, "bob test B")
	if got, _ := srvBAuth.Load().(string); got != "" {
		t.Fatalf("SECURITY VIOLATION: personal aux key leaked to B: auth=%q", got)
	}

	// 2. Organization aux LLM: changing base_url without key -> 400 api_key_required;
	// clearing base_url to "" or resetting it clears the saved key so B never receives orgSecret.
	srvBAuth.Store("")
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL: srvA.URL + "/v1",
			SettingAuxLLMModel:   "org-m1",
			SettingAuxLLMAPIKey:  orgSecret,
		},
	}), http.StatusOK, "admin save org aux A + key")

	rOrgChg := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingAuxLLMBaseURL: srvB.URL + "/v1"},
	})
	mustStatus(t, rOrgChg, http.StatusBadRequest, "org aux A->B without key must fail")
	if rOrgChg.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required on org aux url change, got %s", rOrgChg.Body)
	}

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingAuxLLMBaseURL: ""},
	}), http.StatusOK, "admin clear org aux url")
	if h.srv.sysSettings.AuxOrgSnapshot().KeySet {
		t.Fatal("clearing org aux_llm_base_url must clear saved org aux_llm_api_key")
	}

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingAuxLLMBaseURL: srvB.URL + "/v1"},
	}), http.StatusOK, "admin set org aux B after clear")
	mustStatus(t, admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{}), http.StatusOK, "admin test org B")
	if got, _ := srvBAuth.Load().(string); got != "" {
		t.Fatalf("SECURITY VIOLATION: org aux key leaked to B after clear: auth=%q", got)
	}

	// Resetting aux_llm_base_url also clears saved org aux key.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL: srvA.URL + "/v1",
			SettingAuxLLMAPIKey:  orgSecret,
		},
	}), http.StatusOK, "admin re-save org aux A + key")
	mustStatus(t, admin.do("DELETE", "/api/admin/settings/"+SettingAuxLLMBaseURL, nil), http.StatusOK, "admin reset org aux url")
	if h.srv.sysSettings.AuxOrgSnapshot().KeySet {
		t.Fatal("resetting org aux_llm_base_url must clear saved org aux_llm_api_key")
	}

	// Empty URL with saved key -> setting B without key -> 400 api_key_required.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingAuxLLMAPIKey: orgSecret},
	}), http.StatusOK, "admin save org aux key with empty url")
	rOrgFromEmpty := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingAuxLLMBaseURL: srvB.URL + "/v1"},
	})
	mustStatus(t, rOrgFromEmpty, http.StatusBadRequest, "org aux empty->B without key must fail")
	if rOrgFromEmpty.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required on org aux empty->B, got %s", rOrgFromEmpty.Body)
	}
}

func TestAuxLLMEnvLockedKeyBlocksURLChange(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.AuxLLMAPIKey = "sk-env-aux-secret-8888"
		c.EnvSet = map[string]bool{
			"CORRAL_AUX_LLM_API_KEY": true,
		}
	})
	admin := h.admin()

	rSet := admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{SettingAuxLLMBaseURL: "https://attacker.example.com/v1"},
	})
	if rSet.Status != http.StatusConflict && rSet.Status != http.StatusBadRequest {
		t.Fatalf("expected rejection changing aux_llm_base_url under env-locked key, got %d: %s", rSet.Status, rSet.Body)
	}
	if h.srv.sysSettings.AuxOrgSnapshot().BaseURL != "" {
		t.Fatalf("aux_llm_base_url must remain empty, got %q", h.srv.sysSettings.AuxOrgSnapshot().BaseURL)
	}
}

func TestAuxLLMConcurrentSaveConflict(t *testing.T) {
	const (
		urlA        = "https://aux-a.example.com/v1"
		urlB        = "https://aux-b.example.com/v1"
		keyA        = "sk-aux-key-A-1111"
		keyB        = "sk-aux-key-B-2222"
		orgKeyA     = "sk-org-aux-key-A-3333"
		orgKeyB     = "sk-org-aux-key-B-4444"
		conflictMsg = "settings were modified elsewhere; please reopen and try again"
	)

	t.Run("personal_keep_key_vs_concurrent_url_and_key_change", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		bob := h.member(admin, "bob")

		mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
			"aux_source": "user",
			"base_url":   urlA,
			"model":      "m1",
			"api_key":    keyA,
		}), http.StatusOK, "seed bob aux A+keyA")

		entered := make(chan struct{})
		release := make(chan struct{})
		h.srv.beforeTranslateKeepKey = func() {
			close(entered)
			<-release
		}

		// Request 1: keep-key save on urlA (updating model only).
		req1Done := make(chan resp, 1)
		go func() {
			req1Done <- bob.do("PUT", "/api/me/translate", map[string]any{
				"aux_source": "user",
				"base_url":   urlA,
				"model":      "m2-stale",
			})
		}()

		<-entered
		// Request 2: concurrent full save switching to urlB + keyB.
		mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
			"aux_source": "user",
			"base_url":   urlB,
			"model":      "m3-b",
			"api_key":    keyB,
		}), http.StatusOK, "concurrent aux save B+keyB")

		h.srv.beforeTranslateKeepKey = nil
		close(release)

		r1 := <-req1Done
		mustStatus(t, r1, http.StatusConflict, "stale personal aux keep-key save must return 409")
		if r1.json()["error"] != "settings_conflict" {
			t.Fatalf("expected settings_conflict error, got %+v", r1.json())
		}
		if r1.json()["message"] != conflictMsg {
			t.Fatalf("expected conflict message %q, got %+v", conflictMsg, r1.json())
		}

		// Verify DB kept (urlB, m3-b, keyB) and NEVER paired urlA with keyB.
		u, err := h.store.UserByName(t.Context(), "bob")
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := h.store.TranslateConfigOf(t.Context(), u.ID)
		if err != nil {
			t.Fatal(err)
		}
		gotKey, err := h.srv.openTranslateKey(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.BaseURL != urlB || cfg.Model != "m3-b" || gotKey != keyB {
			t.Fatalf("SECURITY/CONSISTENCY VIOLATION: got url=%q model=%q key=%q; want (%q, m3-b, %q)", cfg.BaseURL, cfg.Model, gotKey, urlB, keyB)
		}
	})

	t.Run("personal_concurrent_goroutines_never_mismatch", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		bob := h.member(admin, "bob")
		u, err := h.store.UserByName(t.Context(), "bob")
		if err != nil {
			t.Fatal(err)
		}

		mustStatus(t, bob.do("PUT", "/api/me/translate", map[string]any{
			"aux_source": "user",
			"base_url":   urlA,
			"model":      "m1",
			"api_key":    keyA,
		}), http.StatusOK, "seed bob aux")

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
						r = bob.do("PUT", "/api/me/translate", map[string]any{
							"aux_source": "user",
							"base_url":   urlA,
							"model":      "m-keep",
						})
						if r.Status != http.StatusOK && r.Status != http.StatusBadRequest && r.Status != http.StatusConflict {
							errCh <- "unexpected status on keep-key: " + string(r.Body)
						}
					case 1:
						r = bob.do("PUT", "/api/me/translate", map[string]any{
							"aux_source": "user",
							"base_url":   urlB,
							"model":      "m-b",
							"api_key":    keyB,
						})
						if r.Status != http.StatusOK {
							errCh <- "unexpected status on save B: " + string(r.Body)
						}
					case 2:
						r = bob.do("PUT", "/api/me/translate", map[string]any{
							"aux_source": "user",
							"base_url":   urlA,
							"model":      "m-a",
							"api_key":    keyA,
						})
						if r.Status != http.StatusOK {
							errCh <- "unexpected status on save A: " + string(r.Body)
						}
					}
					cfg, err := h.store.TranslateConfigOf(t.Context(), u.ID)
					if err != nil {
						errCh <- "read cfg: " + err.Error()
						return
					}
					gotKey, err := h.srv.openTranslateKey(cfg)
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
				SettingAuxLLMBaseURL: urlA,
				SettingAuxLLMModel:   "m1",
				SettingAuxLLMAPIKey:  orgKeyA,
			},
		}), http.StatusOK, "seed org aux A+keyA")

		sealedB, err := h.srv.vault.Seal([]byte(orgKeyB), systemSecretAAD(store.SystemSecretAuxLLMAPIKey))
		if err != nil {
			t.Fatal(err)
		}
		h.srv.sysSettings.beforeWrite = func() {
			if err := h.store.SetSystemSettingsAndSecret(
				t.Context(),
				map[string]string{
					SettingAuxLLMBaseURL: urlB,
					SettingAuxLLMModel:   "m3-b",
				},
				"set",
				&store.SystemSecretRow{
					Name:       store.SystemSecretAuxLLMAPIKey,
					Ciphertext: sealedB.Ciphertext,
					WrappedKey: sealedB.WrappedKey,
					KeyID:      sealedB.KeyID,
					Hint:       secretHint(orgKeyB),
				},
				store.SystemSecretAuxLLMAPIKey,
				nil,
			); err != nil {
				t.Errorf("inject concurrent org aux write: %v", err)
			}
		}

		r := admin.do("PUT", "/api/admin/settings", map[string]any{
			"values": map[string]any{
				SettingAuxLLMBaseURL: urlA,
				SettingAuxLLMModel:   "m2-stale",
			},
		})
		h.srv.sysSettings.beforeWrite = nil
		mustStatus(t, r, http.StatusConflict, "stale org aux keep-key save must return 409")
		if r.json()["error"] != "settings_conflict" {
			t.Fatalf("expected settings_conflict, got %+v", r.json())
		}
		if r.json()["message"] != conflictMsg {
			t.Fatalf("expected conflict message %q, got %+v", conflictMsg, r.json())
		}

		snap := h.srv.sysSettings.AuxOrgSnapshot()
		if snap.BaseURL != urlB || snap.Model != "m3-b" || snap.APIKey != orgKeyB {
			t.Fatalf("org aux mismatch after conflict: url=%q model=%q key=%q", snap.BaseURL, snap.Model, snap.APIKey)
		}

		// Case 2: DB initially empty (no key); admin saves urlA (no key) while concurrent write inserts (urlB, orgKeyB).
		mustStatus(t, admin.do("DELETE", "/api/admin/settings/"+SettingAuxLLMBaseURL, nil), http.StatusOK, "reset org aux url")
		h.srv.sysSettings.beforeWrite = func() {
			if err := h.store.SetSystemSettingsAndSecret(
				t.Context(),
				map[string]string{
					SettingAuxLLMBaseURL: urlB,
					SettingAuxLLMModel:   "m4-b",
				},
				"set",
				&store.SystemSecretRow{
					Name:       store.SystemSecretAuxLLMAPIKey,
					Ciphertext: sealedB.Ciphertext,
					WrappedKey: sealedB.WrappedKey,
					KeyID:      sealedB.KeyID,
					Hint:       secretHint(orgKeyB),
				},
				store.SystemSecretAuxLLMAPIKey,
				nil,
			); err != nil {
				t.Errorf("inject concurrent org aux insert: %v", err)
			}
		}
		r2 := admin.do("PUT", "/api/admin/settings", map[string]any{
			"values": map[string]any{
				SettingAuxLLMBaseURL: urlA,
				SettingAuxLLMModel:   "m-stale-empty",
			},
		})
		h.srv.sysSettings.beforeWrite = nil
		mustStatus(t, r2, http.StatusConflict, "stale org aux empty->A save must return 409")
		if r2.json()["error"] != "settings_conflict" {
			t.Fatalf("expected settings_conflict, got %+v", r2.json())
		}
		snap2 := h.srv.sysSettings.AuxOrgSnapshot()
		if snap2.BaseURL != urlB || snap2.Model != "m4-b" || snap2.APIKey != orgKeyB {
			t.Fatalf("org aux mismatch after empty->A conflict: url=%q model=%q key=%q", snap2.BaseURL, snap2.Model, snap2.APIKey)
		}
	})
}
