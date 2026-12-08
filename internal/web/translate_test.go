package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestNeedsThoughtTranslation(t *testing.T) {
	cases := []struct {
		name   string
		text   string
		target string
		want   bool
	}{
		{"english to zh-CN", "Let's inspect `internal/web/translate.go` and check the HTTP handlers.", "zh-CN", true},
		{"chinese to zh-CN", "我们先检查一下 `internal/web/translate.go` 里的路由配置。", "zh-CN", false},
		{"mixed mostly chinese to zh-CN", "这里调用 `apiConversation` 之后会触发 `agyMergeDBErrors` 合并数据库里的错误步骤。", "zh-CN", false},
		{"short text skipped", "ok done", "zh-CN", false},
		{"pure code block skipped", "```go\nfunc main() { fmt.Println(\"hello world\") }\n```", "zh-CN", false},
		{"chinese to en", "我们需要在后端加一个只读的数据库查询来补全错误步骤。", "en", true},
		{"english to en", "We should add a read-only database query to surface error steps.", "en", false},
		{"japanese to ja", "この関数はエラーメッセージを解析して表示します。", "ja", false},
		{"english to ja", "This function parses and renders error messages cleanly.", "ja", true},
		{"korean to ko", "이 함수는 오류 메시지를 파싱하고 표시합니다.", "ko", false},
		{"english to ko", "This function parses and renders error messages cleanly.", "ko", true},
	}
	for _, tc := range cases {
		if got := needsThoughtTranslation(tc.text, tc.target); got != tc.want {
			t.Errorf("%s: needsThoughtTranslation(%q, %q) = %v, want %v", tc.name, tc.text, tc.target, got, tc.want)
		}
	}
}

func TestTranslateConfigAndThoughtsAPI(t *testing.T) {
	h := newHarness(t)
	alice := h.admin()
	bob := h.member(alice, "bob")

	var calls atomic.Int32
	var sawReasoningReject atomic.Bool
	var authSeen string
	var mu sync.Mutex

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		authSeen = r.Header.Get("Authorization")
		mu.Unlock()
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		// Simulate an OpenAI-compatible proxy that rejects reasoning_effort on the first request.
		if _, has := req["reasoning_effort"]; has && sawReasoningReject.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unknown field reasoning_effort"}}`))
			return
		}
		calls.Add(1)
		msgs, _ := req["messages"].([]any)
		userMsg := ""
		if len(msgs) >= 2 {
			if m, ok := msgs[1].(map[string]any); ok {
				userMsg, _ = m["content"].(string)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "译文：" + userMsg}},
			},
		})
	}))
	defer mockLLM.Close()

	// Inject mock HTTP client so httptest loopback URL works.
	h.srv.translateClient = mockLLM.Client()

	// 1. Default config: disabled, no key.
	r := alice.do("GET", "/api/me/translate", nil)
	mustStatus(t, r, 200, "get default")
	if r.json()["enabled"] != false || r.json()["has_key"] != false {
		t.Fatalf("unexpected default config: %s", r.Body)
	}

	// 2. Translating while disabled returns 409.
	r = alice.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": "Let's check the logs for errors."}},
	})
	mustStatus(t, r, 409, "disabled translate")

	// 3. Save config with API key; secret must NEVER appear in response.
	secret := "sk-test-secret-never-leak-987654"
	r = alice.do("PUT", "/api/me/translate", map[string]any{
		"enabled":     true,
		"target_lang": "zh-CN",
		"base_url":    mockLLM.URL + "/v1",
		"model":       "deepseek-flash",
		"api_key":     secret,
	})
	mustStatus(t, r, 200, "save config")
	if strings.Contains(string(r.Body), secret) {
		t.Fatalf("API key leaked in PUT response: %s", r.Body)
	}
	if r.json()["has_key"] != true || r.json()["enabled"] != true {
		t.Fatalf("unexpected saved config: %s", r.Body)
	}

	// GET never returns plaintext key; Bob's config is isolated.
	r = alice.do("GET", "/api/me/translate", nil)
	mustStatus(t, r, 200, "get saved")
	if strings.Contains(string(r.Body), secret) {
		t.Fatalf("API key leaked in GET response: %s", r.Body)
	}
	rBob := bob.do("GET", "/api/me/translate", nil)
	mustStatus(t, rBob, 200, "bob isolated")
	if rBob.json()["enabled"] != false || rBob.json()["has_key"] != false {
		t.Fatalf("bob saw alice's translate config: %s", rBob.Body)
	}

	// 4. Test endpoint works and retries cleanly after reasoning_effort HTTP 400.
	r = alice.do("POST", "/api/me/translate/test", map[string]any{})
	mustStatus(t, r, 200, "test translate")
	if !sawReasoningReject.Load() {
		t.Fatalf("expected reasoning_effort 400 fallback path to execute")
	}
	mu.Lock()
	gotAuth := authSeen
	mu.Unlock()
	if gotAuth != "Bearer "+secret {
		t.Fatalf("Authorization = %q, want Bearer %s", gotAuth, secret)
	}

	// 5. Translate batch: 1 English (calls LLM), 1 Chinese (skipped locally, no LLM call).
	beforeCalls := calls.Load()
	engText := "Checking `convo_agy_db.go` to make sure quota errors render properly."
	zhText := "这里已经是中文思考过程，不需要再调用模型翻译。"
	r = alice.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{
			{"text": engText},
			{"text": zhText},
		},
	})
	mustStatus(t, r, 200, "translate batch")
	if calls.Load() != beforeCalls+1 {
		t.Fatalf("expected exactly 1 LLM call (zh skipped), got %d", calls.Load()-beforeCalls)
	}
	var resp struct {
		TargetLang string `json:"target_lang"`
		Results    []struct {
			Hash   string `json:"hash"`
			Status string `json:"status"`
			Text   string `json:"text"`
			Cached bool   `json:"cached"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(r.Body), &resp); err != nil || len(resp.Results) != 2 {
		t.Fatalf("decode translate response: %v %s", err, r.Body)
	}
	if resp.Results[0].Status != "ok" || resp.Results[0].Cached || !strings.HasPrefix(resp.Results[0].Text, "译文：") {
		t.Fatalf("results[0] = %+v", resp.Results[0])
	}
	if resp.Results[1].Status != "skipped" || resp.Results[1].Text != "" {
		t.Fatalf("results[1] should be skipped: %+v", resp.Results[1])
	}

	// 6. Repeat request hits SQLite cache (zero new LLM calls).
	r2 := alice.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": engText}},
	})
	mustStatus(t, r2, 200, "translate cached")
	if calls.Load() != beforeCalls+1 {
		t.Fatalf("expected cache hit with 0 new LLM calls, got %d", calls.Load()-beforeCalls)
	}
	if err := json.Unmarshal([]byte(r2.Body), &resp); err != nil || len(resp.Results) != 1 || !resp.Results[0].Cached || resp.Results[0].Status != "ok" {
		t.Fatalf("expected cached=true: %s", r2.Body)
	}

	// 7. Clear API key works.
	r = alice.do("PUT", "/api/me/translate", map[string]any{
		"enabled":   false,
		"clear_key": true,
	})
	mustStatus(t, r, 200, "clear key")
	if r.json()["has_key"] != false {
		t.Fatalf("expected has_key=false after clear: %s", r.Body)
	}
}

func TestTranslateSummarizeMode(t *testing.T) {
	// Long same-language thoughts should be summarized in summarize mode,
	// while skipped in translate mode.
	longZh := strings.Repeat("我们需要检查数据库的缓存失效逻辑，确认在并发切换模式时不会互相覆盖结果。", 6)
	if needsThoughtProcessing(longZh, "zh-CN", "translate") {
		t.Fatalf("expected long Chinese thought to be skipped in translate mode")
	}
	if !needsThoughtProcessing(longZh, "zh-CN", "summarize") {
		t.Fatalf("expected long Chinese thought to be processed in summarize mode")
	}
	if needsThoughtProcessing("简短思考，不用总结。", "zh-CN", "summarize") {
		t.Fatalf("expected short Chinese thought to be skipped in summarize mode")
	}

	h := newHarness(t)
	alice := h.admin()

	var calls atomic.Int32
	var lastSys string
	var mu sync.Mutex

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		calls.Add(1)
		msgs, _ := req["messages"].([]any)
		sysMsg := ""
		if len(msgs) >= 1 {
			if m, ok := msgs[0].(map[string]any); ok {
				sysMsg, _ = m["content"].(string)
			}
		}
		mu.Lock()
		lastSys = sysMsg
		mu.Unlock()
		prefix := "译文："
		if strings.Contains(sysMsg, "大白话") {
			prefix = "总结："
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": prefix + "核心意思在这里"}},
			},
		})
	}))
	defer mockLLM.Close()
	h.srv.translateClient = mockLLM.Client()

	// Save config in translate mode first.
	r := alice.do("PUT", "/api/me/translate", map[string]any{
		"enabled":     true,
		"target_lang": "zh-CN",
		"mode":        "translate",
		"base_url":    mockLLM.URL + "/v1",
		"model":       "deepseek-flash",
		"api_key":     "sk-sum-test",
	})
	mustStatus(t, r, 200, "save translate mode")
	if r.json()["mode"] != "translate" {
		t.Fatalf("expected mode=translate, got %s", r.Body)
	}

	engText := "Let's inspect `internal/web/translate.go` and isolate summarize cache entries so switching modes works cleanly."
	r1 := alice.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": engText}},
	})
	mustStatus(t, r1, 200, "translate mode call")
	if !strings.Contains(string(r1.Body), "译文：") {
		t.Fatalf("expected translate output, got %s", r1.Body)
	}

	// Switch to summarize mode and verify persistence + isolated cache + summarize prompt.
	r = alice.do("PUT", "/api/me/translate", map[string]any{
		"mode": "summarize",
	})
	mustStatus(t, r, 200, "switch to summarize mode")
	if r.json()["mode"] != "summarize" {
		t.Fatalf("expected mode=summarize, got %s", r.Body)
	}
	rGet := alice.do("GET", "/api/me/translate", nil)
	mustStatus(t, rGet, 200, "get summarize mode")
	if rGet.json()["mode"] != "summarize" {
		t.Fatalf("GET expected mode=summarize, got %s", rGet.Body)
	}

	beforeCalls := calls.Load()
	r2 := alice.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": engText}},
	})
	mustStatus(t, r2, 200, "summarize mode call")
	if calls.Load() != beforeCalls+1 {
		t.Fatalf("expected new LLM call for summarize mode (isolated cache), got %d", calls.Load()-beforeCalls)
	}
	if !strings.Contains(string(r2.Body), "总结：") {
		t.Fatalf("expected summarize output, got %s", r2.Body)
	}
	mu.Lock()
	sys := lastSys
	mu.Unlock()
	// (Short and without internal names unless the name is the point — doc item 46, 11-24.)
	for _, want := range []string{"大白话", "不超过 60 个字", "少用代号"} {
		if !strings.Contains(sys, want) {
			t.Fatalf("expected the short plain-language summarize prompt (%s), got %q", want, sys)
		}
	}

	// Second summarize call hits SQLite cache (0 new LLM calls).
	r3 := alice.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": engText}},
	})
	mustStatus(t, r3, 200, "summarize cached call")
	if calls.Load() != beforeCalls+1 {
		t.Fatalf("expected summarize cache hit, got %d calls", calls.Load()-beforeCalls)
	}
	if !strings.Contains(string(r3.Body), `"cached":true`) {
		t.Fatalf("expected cached:true in summarize response: %s", r3.Body)
	}
}

func TestTranslateThoughtsRequiresConsentForOrgDefault(t *testing.T) {
	h := newHarness(t)
	var calls atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": "译文：已确认组织默认翻译"}},
			},
		})
	}))
	defer mockLLM.Close()
	h.srv.adminAuxClient = mockLLM.Client()
	h.srv.translateClient = mockLLM.Client()

	admin := h.admin()
	bob := h.member(admin, "bob")

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL:               mockLLM.URL + "/v1",
			SettingAuxLLMModel:                 "org-fast",
			SettingAuxLLMAPIKey:                "sk-org-key-consent",
			SettingAuxLLMThoughtDefaultEnabled: true,
			SettingAuxLLMDailyChars:            500,
		},
	}), http.StatusOK, "configure org aux default enabled")

	thought := "Inspecting the cache layer before forwarding reasoning text."

	// 1. Unsaved user with org default enabled: missing confirm_default must be rejected
	//    with 409 translate_consent_required, zero upstream calls, and zero quota consumed.
	rNoConsent := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": thought}},
	})
	mustStatus(t, rNoConsent, http.StatusConflict, "missing consent rejected")
	if rNoConsent.json()["error"] != "translate_consent_required" {
		t.Fatalf("expected translate_consent_required, got %s", rNoConsent.Body)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 upstream calls without consent, got %d", calls.Load())
	}
	rCfgBefore := bob.do("GET", "/api/me/translate", nil)
	mustStatus(t, rCfgBefore, http.StatusOK, "get cfg before consent")
	if used, _ := rCfgBefore.json()["used_today_chars"].(float64); used != 0 {
		t.Fatalf("expected 0 quota consumed without consent, got %v", used)
	}

	// 2. Explicit confirm_default: true succeeds while keeping default_enabled=true (one-session opt-in).
	rConfirm := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": thought}},
	})
	mustStatus(t, rConfirm, http.StatusOK, "confirmed default succeeds")
	if calls.Load() != 1 || !strings.Contains(string(rConfirm.Body), "已确认组织默认翻译") {
		t.Fatalf("unexpected confirmed response: calls=%d body=%s", calls.Load(), rConfirm.Body)
	}

	// 3. Once the user explicitly saves enabled: true, default_enabled becomes false and
	//    confirm_default is no longer required.
	rSaveOn := bob.do("PUT", "/api/me/translate", map[string]any{"enabled": true})
	mustStatus(t, rSaveOn, http.StatusOK, "save personal enabled=true")
	if rSaveOn.json()["default_enabled"] != false {
		t.Fatalf("expected default_enabled=false after saving, got %s", rSaveOn.Body)
	}
	rSaved := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"items": []map[string]string{{"text": "Checking second reasoning trace after explicit user opt-in."}},
	})
	mustStatus(t, rSaved, http.StatusOK, "saved user translates without confirm_default")
	if calls.Load() != 2 {
		t.Fatalf("expected 2 upstream calls after personal save, got %d", calls.Load())
	}

	// 4. Once the user explicitly saves enabled: false, even confirm_default: true is rejected.
	rSaveOff := bob.do("PUT", "/api/me/translate", map[string]any{"enabled": false})
	mustStatus(t, rSaveOff, http.StatusOK, "save personal enabled=false")
	rOff := bob.do("POST", "/api/translate/thoughts", map[string]any{
		"confirm_default": true,
		"items":           []map[string]string{{"text": "Should never be sent after personal opt-out."}},
	})
	mustStatus(t, rOff, http.StatusConflict, "personal disabled rejected even with confirm_default")
	if rOff.json()["error"] != "translate_disabled" {
		t.Fatalf("expected translate_disabled, got %s", rOff.Body)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected no upstream call after opt-out, got %d", calls.Load())
	}
}
