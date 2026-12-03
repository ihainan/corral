package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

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

	// 4. Admin testing an unsaved different host without passing api_key -> must NOT send stored orgKey.
	mustStatus(t, admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{
		"base_url": attackerServer.URL + "/v1",
		"model":    "other-model",
	}), http.StatusOK, "admin test unsaved host without key")

	// 5. Admin testing the configured host without passing api_key -> DOES send stored orgKey.
	mustStatus(t, admin.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{}), http.StatusOK, "admin test configured host")

	mu.Lock()
	defer mu.Unlock()
	if len(attackerAuths) != 3 {
		t.Fatalf("expected 3 requests to attackerServer, got %d (%v)", len(attackerAuths), attackerAuths)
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
		"items": []map[string]string{{"text": thought}},
	})
	mustStatus(t, r1, http.StatusOK, "admin org 1")
	if !strings.Contains(string(r1.Body), "org:shared-model#1") || orgCalls.Load() != 1 {
		t.Fatalf("unexpected r1: %s", r1.Body)
	}

	// 2. Bob translates the exact same text via the exact same org connection -> MUST NOT share Admin's cache!
	r2 := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": thought}},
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
