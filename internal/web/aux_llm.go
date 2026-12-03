package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"encoding/json"

	"github.com/ihainan/corral/internal/store"
)

var errAuxLLMNotConfigured = errors.New("auxiliary model is not configured")

// auxLLMTarget is a fully resolved auxiliary model connection ready to call.
// Construction is strictly split between resolveOrgAuxLLM and resolveUserAuxLLM
// so organization API keys can never be paired with a user-supplied URL.
type auxLLMTarget struct {
	Source     string // store.AuxSourceOrg ("org") or store.AuxSourceUser ("user")
	BaseURL    string
	Model      string
	APIKey     string
	AdminRules bool   // true only for organization / admin-tested connections
	EndUser    string // OpenAI standard "user" field; set only for org connections
}

func auxEndUserID(userID int64) string {
	if userID <= 0 {
		return ""
	}
	return fmt.Sprintf("corral-user-%d", userID)
}

// Blocked address prefixes for user-supplied auxiliary model endpoints (strict SSRF protection).
var blockedUserAuxPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("ff00::/8"),
}

// Blocked address prefixes for admin-configured auxiliary model endpoints.
// Private/internal/loopback addresses are intentionally permitted for internal gateways,
// while unspecified, link-local, cloud metadata, and multicast remain blocked.
var blockedAdminAuxPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.100.100.200/32"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
	netip.MustParsePrefix("ff00::/8"),
}

var (
	auxNAT64      = netip.MustParsePrefix("64:ff9b::/96")
	auxNAT64Local = netip.MustParsePrefix("64:ff9b:1::/48")
	auxSIIT       = netip.MustParsePrefix("::ffff:0:0:0/96")
	auxSixToFour  = netip.MustParsePrefix("2002::/16")
	auxTeredo     = netip.MustParsePrefix("2001::/32")
	auxCompat4    = netip.MustParsePrefix("::/96")
)

func auxEmbedded4(a netip.Addr) []netip.Addr {
	if !a.Is6() {
		return nil
	}
	b := a.As16()
	v4 := func(x, y, z, w byte) netip.Addr { return netip.AddrFrom4([4]byte{x, y, z, w}) }
	switch {
	case auxNAT64.Contains(a), auxSIIT.Contains(a):
		return []netip.Addr{v4(b[12], b[13], b[14], b[15])}
	case auxCompat4.Contains(a):
		if b[12] == 0 {
			return nil
		}
		return []netip.Addr{v4(b[12], b[13], b[14], b[15])}
	case auxNAT64Local.Contains(a):
		var out []netip.Addr
		for _, c := range []netip.Addr{
			v4(b[6], b[7], b[9], b[10]),
			v4(b[7], b[9], b[10], b[11]),
			v4(b[9], b[10], b[11], b[12]),
			v4(b[12], b[13], b[14], b[15]),
		} {
			if c.As4()[0] != 0 {
				out = append(out, c)
			}
		}
		return out
	case auxSixToFour.Contains(a):
		return []netip.Addr{v4(b[2], b[3], b[4], b[5])}
	case auxTeredo.Contains(a):
		return []netip.Addr{v4(b[4], b[5], b[6], b[7]), v4(^b[12], ^b[13], ^b[14], ^b[15])}
	}
	return nil
}

func addrMatchesAny(a netip.Addr, prefixes []netip.Prefix) bool {
	a = a.Unmap()
	if !a.IsValid() {
		return true
	}
	for _, p := range prefixes {
		if p.Contains(a) {
			return true
		}
	}
	for _, v4 := range auxEmbedded4(a) {
		for _, p := range prefixes {
			if p.Contains(v4) {
				return true
			}
		}
	}
	return false
}

func userAuxAddrBlocked(a netip.Addr) bool {
	return addrMatchesAny(a, blockedUserAuxPrefixes)
}

func adminAuxAddrBlocked(a netip.Addr) bool {
	return addrMatchesAny(a, blockedAdminAuxPrefixes)
}

func newAuxHTTPClient(blocked func(netip.Addr) bool, allowSameHostRedirect bool) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if ip, err := netip.ParseAddr(host); err == nil {
				if blocked(ip) {
					return nil, errors.New("destination address is blocked")
				}
				return dialer.DialContext(ctx, network, addr)
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if blocked(ip) {
					return nil, errors.New("destination resolves to a blocked address")
				}
			}
			var lastErr error
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr == nil {
				lastErr = errors.New("no addresses resolved")
			}
			return nil, lastErr
		},
	}
	checkRedirect := func(*http.Request, []*http.Request) error {
		return errors.New("redirects are not allowed for auxiliary model requests")
	}
	if allowSameHostRedirect {
		checkRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) == 0 {
				return errors.New("redirects are not allowed")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("redirect to non-http scheme is not allowed")
			}
			orig := via[0].URL
			if !strings.EqualFold(req.URL.Host, orig.Host) || !strings.EqualFold(req.URL.Scheme, orig.Scheme) {
				return errors.New("cross-host redirects are not allowed for auxiliary model requests")
			}
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			return nil
		}
	}
	return &http.Client{
		Timeout:       translateUpstreamTime,
		Transport:     tr,
		CheckRedirect: checkRedirect,
	}
}

func (s *Server) userAuxHTTP() *http.Client {
	if s.translateClient != nil {
		return s.translateClient
	}
	s.translateClientOnce.Do(func() {
		s.translateDefaultClient = newAuxHTTPClient(userAuxAddrBlocked, false)
	})
	return s.translateDefaultClient
}

func (s *Server) adminAuxHTTP() *http.Client {
	if s.adminAuxClient != nil {
		return s.adminAuxClient
	}
	s.adminAuxClientOnce.Do(func() {
		s.adminAuxDefaultClient = newAuxHTTPClient(adminAuxAddrBlocked, true)
	})
	return s.adminAuxDefaultClient
}

func (s *Server) auxHTTPClient(adminRules bool) *http.Client {
	if adminRules {
		return s.adminAuxHTTP()
	}
	return s.userAuxHTTP()
}

// effectiveTranslateConfig returns the user's thinking-translation preferences,
// applying organization defaults for new users who have never saved settings.
func (s *Server) effectiveTranslateConfig(ctx context.Context, userID int64) (*store.TranslateConfig, error) {
	cfg, err := s.store.TranslateConfigOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !cfg.HasSaved && s.sysSettings != nil {
		cfg.Enabled = s.sysSettings.AuxLLMThoughtDefaultEnabled()
		cfg.Mode = s.sysSettings.AuxLLMThoughtDefaultMode()
		cfg.TargetLang = s.sysSettings.AuxLLMThoughtDefaultLang()
	}
	return cfg, nil
}

// resolveOrgAuxLLM builds an auxLLMTarget strictly from organization settings.
func (s *Server) resolveOrgAuxLLM(ctx context.Context, userID int64) (*auxLLMTarget, error) {
	if s.sysSettings == nil || !s.sysSettings.AuxLLMOrgConfigured() {
		return nil, errAuxLLMNotConfigured
	}
	baseURL, err := normalizeTranslateBaseURL(s.sysSettings.AuxLLMBaseURL())
	if err != nil {
		return nil, err
	}
	model := strings.TrimSpace(s.sysSettings.AuxLLMModel())
	if model == "" {
		return nil, errAuxLLMNotConfigured
	}
	apiKey, err := s.sysSettings.AuxLLMOpenAPIKey(ctx)
	if err != nil {
		return nil, err
	}
	return &auxLLMTarget{
		Source:     store.AuxSourceOrg,
		BaseURL:    baseURL,
		Model:      model,
		APIKey:     apiKey,
		AdminRules: true,
		EndUser:    auxEndUserID(userID),
	}, nil
}

// resolveUserAuxLLM builds an auxLLMTarget strictly from the user's own config.
// It never reads organization settings or organization API keys.
func (s *Server) resolveUserAuxLLM(cfg *store.TranslateConfig) (*auxLLMTarget, error) {
	baseURL, err := normalizeTranslateBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" || len(model) > translateMaxModelLen {
		return nil, errors.New("model is required")
	}
	apiKey, err := s.openTranslateKey(cfg)
	if err != nil {
		return nil, err
	}
	return &auxLLMTarget{
		Source:     store.AuxSourceUser,
		BaseURL:    baseURL,
		Model:      model,
		APIKey:     apiKey,
		AdminRules: false,
		EndUser:    "",
	}, nil
}

// resolveEffectiveAuxLLM selects the active auxiliary model target for userID.
func (s *Server) resolveEffectiveAuxLLM(ctx context.Context, userID int64, cfg *store.TranslateConfig) (*auxLLMTarget, error) {
	orgConfigured := s.sysSettings != nil && s.sysSettings.AuxLLMOrgConfigured()
	allowUser := s.sysSettings == nil || s.sysSettings.AuxLLMAllowUser()

	if !allowUser {
		if !orgConfigured {
			return nil, errAuxLLMNotConfigured
		}
		return s.resolveOrgAuxLLM(ctx, userID)
	}
	if orgConfigured && cfg.AuxSource != store.AuxSourceUser {
		return s.resolveOrgAuxLLM(ctx, userID)
	}
	return s.resolveUserAuxLLM(cfg)
}

func sameURLHost(rawA, rawB string) bool {
	ua, errA := url.Parse(strings.TrimSpace(rawA))
	ub, errB := url.Parse(strings.TrimSpace(rawB))
	if errA != nil || errB != nil || ua.Host == "" || ub.Host == "" {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}

// translateCacheKey namespaces cached thought translations/summaries by effective
// connection (source + model + endpoint hash), mode, and target language so
// switching connections or models never reuses results from another connection.
func translateCacheKey(mode, targetLang, source, model, baseURL string) string {
	base := translateCacheLang(mode, targetLang)
	sum := sha256.Sum256([]byte(strings.TrimRight(strings.TrimSpace(baseURL), "/")))
	urlTag := hex.EncodeToString(sum[:4])
	return "v2|" + source + "|" + model + "|" + urlTag + "|" + base
}

func (s *Server) callAuxChatLLM(ctx context.Context, target *auxLLMTarget, systemPrompt, text string, temperature float64) (string, error) {
	out, retryNoReasoning, err := s.callAuxChatLLMOnce(ctx, target, systemPrompt, text, temperature, true)
	if err != nil && retryNoReasoning {
		out, _, err = s.callAuxChatLLMOnce(ctx, target, systemPrompt, text, temperature, false)
	}
	return out, err
}

func (s *Server) callAuxChatLLMOnce(ctx context.Context, target *auxLLMTarget, systemPrompt, text string, temperature float64, withReasoningOff bool) (string, bool, error) {
	payload := map[string]any{
		"model": target.Model,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": text},
		},
		"temperature": temperature,
	}
	if withReasoningOff {
		payload["reasoning_effort"] = "none"
	}
	// Send OpenAI standard "user" identifier only for organization connections so
	// internal gateways can attribute usage per Corral user.
	if target.Source == store.AuxSourceOrg && target.EndUser != "" {
		payload["user"] = target.EndUser
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, translateEndpointURL(target.BaseURL), bytes.NewReader(bodyBytes))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if target.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+target.APIKey)
	}
	resp, err := s.auxHTTPClient(target.AdminRules).Do(req)
	if err != nil {
		return "", false, fmt.Errorf("auxiliary model request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, translateMaxRespBytes))
	if err != nil {
		return "", false, fmt.Errorf("reading auxiliary model response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 240 {
			msg = msg[:240]
		}
		// Some OpenAI-compatible proxies reject reasoning_effort with HTTP 400; retry once without it.
		if withReasoningOff && resp.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(msg), "reasoning_effort") {
			return "", true, fmt.Errorf("upstream status %d: %s", resp.StatusCode, msg)
		}
		return "", false, fmt.Errorf("upstream status %d: %s", resp.StatusCode, msg)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", false, errors.New("unexpected auxiliary model response format")
	}
	out := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if out == "" {
		return "", false, errors.New("empty auxiliary model response")
	}
	return out, false, nil
}

// POST /api/admin/settings/aux-llm/test
func (s *Server) apiAdminTestAuxLLM(w http.ResponseWriter, r *http.Request) {
	var b struct {
		BaseURL    string `json:"base_url"`
		Model      string `json:"model"`
		APIKey     string `json:"api_key"`
		Mode       string `json:"mode"`
		TargetLang string `json:"target_lang"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}

	mode := s.sysSettings.AuxLLMThoughtDefaultMode()
	if strings.TrimSpace(b.Mode) != "" {
		var ok bool
		mode, ok = normalizeTranslateMode(b.Mode)
		if !ok {
			writeError(w, http.StatusBadRequest, "bad_request", "unsupported translation mode")
			return
		}
	}
	targetLang := s.sysSettings.AuxLLMThoughtDefaultLang()
	if strings.TrimSpace(b.TargetLang) != "" {
		targetLang = strings.TrimSpace(b.TargetLang)
	}
	if _, ok := translateLangNames[targetLang]; !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "unsupported target language")
		return
	}

	savedBaseURL := s.sysSettings.AuxLLMBaseURL()
	baseURL := savedBaseURL
	if raw := strings.TrimSpace(b.BaseURL); raw != "" {
		norm, err := normalizeTranslateBaseURL(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if s.sysSettings.lockReason(SettingAuxLLMBaseURL) == SettingLockEnv && norm != savedBaseURL {
			writeErrorExtra(w, http.StatusConflict, "env_override", "aux_llm_base_url is controlled by deployment configuration (CORRAL_AUX_LLM_BASE_URL)", map[string]any{
				"field": SettingAuxLLMBaseURL,
				"env":   "CORRAL_AUX_LLM_BASE_URL",
			})
			return
		}
		baseURL = norm
	}
	if baseURL == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "base URL is required")
		return
	}

	model := s.sysSettings.AuxLLMModel()
	if raw := strings.TrimSpace(b.Model); raw != "" {
		if len(raw) > translateMaxModelLen {
			writeError(w, http.StatusBadRequest, "bad_request", "model must be at most 128 characters")
			return
		}
		if s.sysSettings.lockReason(SettingAuxLLMModel) == SettingLockEnv && raw != model {
			writeErrorExtra(w, http.StatusConflict, "env_override", "aux_llm_model is controlled by deployment configuration (CORRAL_AUX_LLM_MODEL)", map[string]any{
				"field": SettingAuxLLMModel,
				"env":   "CORRAL_AUX_LLM_MODEL",
			})
			return
		}
		model = raw
	}
	if model == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "model is required")
		return
	}

	apiKey := strings.TrimSpace(b.APIKey)
	if len(apiKey) > translateMaxKeyLen {
		writeError(w, http.StatusBadRequest, "bad_request", "API key is too long")
		return
	}
	if apiKey != "" && s.sysSettings.lockReason(SettingAuxLLMAPIKey) == SettingLockEnv {
		writeErrorExtra(w, http.StatusConflict, "env_override", "aux_llm_api_key is controlled by deployment configuration (CORRAL_AUX_LLM_API_KEY)", map[string]any{
			"field": SettingAuxLLMAPIKey,
			"env":   "CORRAL_AUX_LLM_API_KEY",
		})
		return
	}
	// Only attach the stored/env organization API key when testing the configured
	// organization host so the org secret is never sent to an unsaved third-party host.
	if apiKey == "" && savedBaseURL != "" && sameURLHost(baseURL, savedBaseURL) {
		var err error
		apiKey, err = s.sysSettings.AuxLLMOpenAPIKey(r.Context())
		if err != nil {
			s.internalError(w, r, err)
			return
		}
	}

	sampleIn := "Checking the cache lookup before returning a response.\n\n- Verify `cache.get(key)` returns a fresh entry.\n- Fall back to the upstream API if the entry has expired."
	if targetLang == "en" {
		sampleIn = "先检查缓存命中情况，再返回结果。\n\n- 确认 `cache.get(key)` 返回的是有效条目。\n- 如果缓存已过期，则回退请求上游接口。"
	}

	var uid int64
	if me := currentUser(r); me != nil {
		uid = me.ID
	}
	target := &auxLLMTarget{
		Source:     store.AuxSourceOrg,
		BaseURL:    baseURL,
		Model:      model,
		APIKey:     apiKey,
		AdminRules: true,
		EndUser:    auxEndUserID(uid),
	}
	t0 := time.Now()
	tctx, cancel := context.WithTimeout(r.Context(), translateUpstreamTime)
	defer cancel()
	out, err := s.callTranslateLLM(tctx, target, targetLang, mode, sampleIn)
	if err != nil {
		writeError(w, http.StatusBadGateway, "translate_failed", err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"mode":       mode,
		"original":   sampleIn,
		"sample":     out,
		"latency_ms": time.Since(t0).Milliseconds(),
	})
}
