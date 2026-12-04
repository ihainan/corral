package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/speech"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

const (
	speechUserConnLockedCode = "speech_user_conn_locked"
	speechBodyReadTimeout    = 40 * time.Second
)

var errSpeechNotConfigured = errors.New("speech recognition is not configured")

type speechAPIError struct {
	Code    string `json:"code"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeSpeechError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, speechAPIError{
		Code:    code,
		Error:   code,
		Message: msg,
	})
}

// speechFlightState enforces per-user concurrency=1 for /api/speech/transcribe.
type speechFlightState struct {
	mu     sync.Mutex
	active map[int64]struct{}
}

func (f *speechFlightState) acquire(userID int64) (func(), bool) {
	f.mu.Lock()
	if f.active == nil {
		f.active = make(map[int64]struct{})
	}
	if _, busy := f.active[userID]; busy {
		f.mu.Unlock()
		return nil, false
	}
	f.active[userID] = struct{}{}
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		delete(f.active, userID)
		f.mu.Unlock()
	}, true
}

func speechUserKeyAAD(userID int64) []byte {
	return (store.SealedSecret{
		Table: store.SealedKindSpeech,
		ID:    userID,
	}).AAD()
}

func newSpeechHTTPClient(blocked func(netip.Addr) bool, adminRules bool) *http.Client {
	c := newAuxHTTPClient(blocked, adminRules)
	c.Timeout = speech.UpstreamTimeout
	// Speech requests never follow redirects to prevent credential/audio redirection.
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errAuxRedirectBlocked
	}
	return c
}

func (s *Server) speechHTTPClient(adminRules bool) *http.Client {
	if adminRules {
		if s.speechAdminClient != nil {
			return s.speechAdminClient
		}
		s.speechAdminClientOnce.Do(func() {
			s.speechAdminDefaultClient = newSpeechHTTPClient(adminAuxAddrBlocked, true)
		})
		return s.speechAdminDefaultClient
	}
	if s.speechUserClient != nil {
		return s.speechUserClient
	}
	s.speechUserClientOnce.Do(func() {
		s.speechUserDefaultClient = newSpeechHTTPClient(userAuxAddrBlocked, false)
	})
	return s.speechUserDefaultClient
}

func (s *Server) speechNow() time.Time {
	if s.speechNowFn != nil {
		return s.speechNowFn()
	}
	return time.Now()
}

func (s *Server) speechTodayDate() string {
	return s.speechNow().Local().Format("2006-01-02")
}

func (s *Server) openSpeechUserKey(cfg *store.SpeechConfig) (string, error) {
	if cfg == nil || len(cfg.Ciphertext) == 0 {
		return "", nil
	}
	if s.vault == nil {
		return "", errors.New("vault is not initialized")
	}
	plain, err := s.vault.Open(vault.Sealed{
		Ciphertext: cfg.Ciphertext,
		WrappedKey: cfg.WrappedKey,
		KeyID:      cfg.KeyID,
	}, speechUserKeyAAD(cfg.UserID))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// resolveOrgSpeechFromSnap constructs a speech.Conn strictly from an immutable
// organization snapshot.
func resolveOrgSpeechFromSnap(snap orgSpeechSnapshot) (*speech.Conn, string, error) {
	if !snap.Configured {
		return nil, "", errSpeechNotConfigured
	}
	if snap.DecryptErr != nil {
		return nil, "", snap.DecryptErr
	}
	baseURL, err := normalizeTranslateBaseURL(snap.BaseURL)
	if err != nil {
		return nil, "", err
	}
	model := strings.TrimSpace(snap.Model)
	if model == "" {
		return nil, "", errSpeechNotConfigured
	}
	pid, labelZh, _, adapter := speech.InferProvider(baseURL)
	return &speech.Conn{
		Source:     store.SpeechSourceOrg,
		ProviderID: pid,
		Adapter:    adapter,
		BaseURL:    baseURL,
		Model:      model,
		APIKey:     snap.APIKey,
		AdminRules: true,
	}, labelZh, nil
}

// resolveUserSpeech constructs a speech.Conn strictly from the user's own
// saved connection. It NEVER reads organization settings or organization keys.
func (s *Server) resolveUserSpeech(cfg *store.SpeechConfig) (*speech.Conn, string, error) {
	if cfg == nil {
		return nil, "", errSpeechNotConfigured
	}
	rawURL := strings.TrimSpace(cfg.BaseURL)
	model := strings.TrimSpace(cfg.Model)
	if rawURL == "" || model == "" {
		return nil, "", errSpeechNotConfigured
	}
	baseURL, err := normalizeTranslateBaseURL(rawURL)
	if err != nil {
		return nil, "", err
	}
	if len(model) > translateMaxModelLen {
		return nil, "", errors.New("model is too long")
	}
	apiKey, err := s.openSpeechUserKey(cfg)
	if err != nil {
		return nil, "", err
	}
	pid, labelZh, _, adapter := speech.InferProvider(baseURL)
	return &speech.Conn{
		Source:     store.SpeechSourceUser,
		ProviderID: pid,
		Adapter:    adapter,
		BaseURL:    baseURL,
		Model:      model,
		APIKey:     apiKey,
		AdminRules: false,
	}, labelZh, nil
}

// resolveEffectiveSpeech selects the active speech connection for a user from
// one organization snapshot and the user's saved config.
func (s *Server) resolveEffectiveSpeech(snap orgSpeechSnapshot, cfg *store.SpeechConfig) (*speech.Conn, string, error) {
	if !snap.AllowUser {
		if !snap.Configured {
			return nil, "", errSpeechNotConfigured
		}
		return resolveOrgSpeechFromSnap(snap)
	}
	if cfg != nil && cfg.Source == store.SpeechSourceUser {
		return s.resolveUserSpeech(cfg)
	}
	if snap.Configured {
		return resolveOrgSpeechFromSnap(snap)
	}
	if cfg != nil && cfg.Source != store.SpeechSourceOrg && strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.Model) != "" {
		return s.resolveUserSpeech(cfg)
	}
	return nil, "", errSpeechNotConfigured
}

func (s *Server) speechOrgSnapshot() orgSpeechSnapshot {
	if s.sysSettings != nil {
		return s.sysSettings.SpeechOrgSnapshot()
	}
	return orgSpeechSnapshot{AllowUser: true, DailyMinutes: defaultSpeechDailyMinutes}
}

// validateUserSpeechURLAddress rejects loopback, private, CGNAT, ULA,
// link-local, metadata, and reserved literal IPs (and "localhost") immediately
// when saving a user speech endpoint, complementing dial-time enforcement.
func validateUserSpeechURLAddress(rawNormURL string) error {
	u, err := url.Parse(rawNormURL)
	if err != nil {
		return errors.New("base URL must be a valid http or https URL")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || strings.Contains(host, "%") {
		return errAuxAddrBlocked
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return errAuxAddrBlocked
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if userAuxAddrBlocked(ip) {
			return errAuxAddrBlocked
		}
	}
	return nil
}

func formatSpeechTestError(err error, secretToRedact string) string {
	var ce *speech.CallError
	if errors.As(err, &ce) {
		detail := strings.TrimSpace(ce.Detail)
		if detail != "" {
			if secretToRedact != "" {
				detail = strings.ReplaceAll(detail, secretToRedact, "…")
			}
			detail = reAuxAPIKey.ReplaceAllString(detail, "…")
			detail = maskSecrets(detail)
			detail = strings.Join(strings.Fields(detail), " ")
			detail = truncateRunes(detail, 200)
		}
		if ce.Kind == "upstream_status" && ce.UpstreamStatus > 0 {
			if detail != "" {
				return fmt.Sprintf("speech service returned %d (%s): %s", ce.UpstreamStatus, auxStatusCategory(ce.UpstreamStatus), detail)
			}
			return fmt.Sprintf("speech service returned %d: %s", ce.UpstreamStatus, auxStatusCategory(ce.UpstreamStatus))
		}
		if ce.Kind == "network" && detail != "" {
			if strings.Contains(detail, errAuxAddrBlocked.Error()) {
				return "目标地址受策略限制，不允许访问"
			}
			if strings.Contains(detail, errAuxRedirectBlocked.Error()) {
				return "语音识别请求不允许重定向"
			}
			return ce.UserMessage() + ": " + detail
		}
		return ce.UserMessage()
	}
	if errors.Is(err, errAuxAddrBlocked) {
		return "目标地址受策略限制，不允许访问"
	}
	return "语音识别连接测试失败"
}

// GET /api/speech/config (SignedIn)
// Response shape strictly matches .brief/contract.md.
func (s *Server) apiGetSpeechConfig(w http.ResponseWriter, r *http.Request) {
	uid := currentUser(r).ID
	snap := s.speechOrgSnapshot()
	cfg, err := s.store.SpeechConfigOf(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	resp := map[string]any{
		"available":           false,
		"source":              "none",
		"provider_id":         "",
		"provider_label":      "",
		"model":               "",
		"max_seconds":         speech.MaxAudioSeconds,
		"daily_quota_seconds": 0,
		"used_today_seconds":  0,
		"language":            cfg.Language,
	}

	conn, label, err := s.resolveEffectiveSpeech(snap, cfg)
	if err == nil && conn != nil {
		resp["available"] = true
		resp["source"] = conn.Source
		resp["provider_id"] = conn.ProviderID
		resp["provider_label"] = label
		resp["model"] = conn.Model
		if conn.Source == store.SpeechSourceOrg {
			resp["daily_quota_seconds"] = snap.DailyMinutes * 60
			used, uerr := s.store.GetOrgSpeechUsedSeconds(r.Context(), uid, s.speechTodayDate())
			if uerr != nil {
				s.internalError(w, r, uerr)
				return
			}
			resp["used_today_seconds"] = used
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

// POST /api/speech/transcribe (SignedIn)
// Strictly matches .brief/contract.md.
func (s *Server) apiSpeechTranscribe(w http.ResponseWriter, r *http.Request) {
	t0 := time.Now()
	uid := currentUser(r).ID

	// Validate Content-Type: audio/wav.
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if semi := strings.IndexByte(ct, ';'); semi >= 0 {
		ct = strings.TrimSpace(ct[:semi])
	}
	if ct != "audio/wav" && ct != "audio/wave" && ct != "audio/x-wav" {
		writeSpeechError(w, http.StatusBadRequest, speech.CodeBadAudio, "请上传 16 kHz 单声道 PCM16 WAV 音频")
		return
	}

	// Validate optional lang query param.
	queryLang := strings.TrimSpace(r.URL.Query().Get("lang"))
	if queryLang != "" && queryLang != store.SpeechLangAuto && queryLang != store.SpeechLangZh && queryLang != store.SpeechLangEn {
		writeSpeechError(w, http.StatusBadRequest, speech.CodeBadAudio, "不支持的识别语言参数")
		return
	}

	// Resolve effective connection before acquiring concurrency slot / reading audio.
	snap := s.speechOrgSnapshot()
	cfg, err := s.store.SpeechConfigOf(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	conn, _, err := s.resolveEffectiveSpeech(snap, cfg)
	if err != nil {
		if errors.Is(err, errSpeechNotConfigured) {
			writeSpeechError(w, http.StatusConflict, speech.CodeNotConfigured, "尚未配置语音识别服务")
			return
		}
		writeSpeechError(w, http.StatusBadGateway, speech.CodeUpstreamError, "语音识别配置不可用，请检查设置")
		return
	}

	// Enforce per-user concurrency = 1.
	release, ok := s.speechFlight.acquire(uid)
	if !ok {
		writeSpeechError(w, http.StatusTooManyRequests, speech.CodeBusy, "上一段语音还在识别中，请稍候")
		return
	}
	defer release()

	// Bound slow request body reads so they cannot pin the concurrency slot indefinitely.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(speechBodyReadTimeout))
	defer func() { _ = rc.SetReadDeadline(time.Time{}) }()

	body, err := io.ReadAll(io.LimitReader(r.Body, speech.MaxRequestBodyBytes+1))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeSpeechError(w, http.StatusRequestEntityTooLarge, speech.CodeTooLong, "音频体积超过 4 MB 上限")
			return
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			writeSpeechError(w, http.StatusGatewayTimeout, speech.CodeTimeout, "音频上传超时，请重试")
			return
		}
		writeSpeechError(w, http.StatusBadRequest, speech.CodeBadAudio, "读取音频数据失败")
		return
	}
	if len(body) > speech.MaxRequestBodyBytes {
		writeSpeechError(w, http.StatusRequestEntityTooLarge, speech.CodeTooLong, "音频体积超过 4 MB 上限")
		return
	}

	// Strict WAV validation & duration computation.
	wavInfo, err := speech.ParseWAV(body)
	if err != nil {
		writeSpeechError(w, http.StatusBadRequest, speech.CodeBadAudio, "音频格式无效，仅支持 16 kHz 单声道 PCM16 WAV")
		return
	}
	if wavInfo.DurationMs > int64(speech.MaxAudioSeconds)*1000 {
		writeSpeechError(w, http.StatusRequestEntityTooLarge, speech.CodeTooLong, "单次录音超过 120 秒上限")
		return
	}

	// Consume organization daily quota BEFORE calling upstream (no refund on failure).
	if conn.Source == store.SpeechSourceOrg {
		addSecs := int((wavInfo.DurationMs + 999) / 1000)
		if addSecs < 1 {
			addSecs = 1
		}
		limitSecs := snap.DailyMinutes * 60
		_, allowed, qerr := s.store.ConsumeOrgSpeechQuota(r.Context(), uid, s.speechTodayDate(), addSecs, limitSecs)
		if qerr != nil {
			s.internalError(w, r, qerr)
			return
		}
		if !allowed {
			writeSpeechError(w, http.StatusTooManyRequests, speech.CodeQuotaExceeded, "今日语音输入时长已用完")
			return
		}
	}

	lang := cfg.Language
	if queryLang != "" {
		lang = queryLang
	}

	tUp := time.Now()
	upCtx, cancel := context.WithTimeout(r.Context(), speech.UpstreamTimeout)
	defer cancel()
	text, callErr := speech.Transcribe(upCtx, s.speechHTTPClient(conn.AdminRules), *conn, &speech.Request{
		WAV:        body,
		DurationMs: wavInfo.DurationMs,
		Language:   lang,
		Terms:      cfg.Terms,
	})
	upMs := time.Since(tUp).Milliseconds()
	totalMs := time.Since(t0).Milliseconds()

	if callErr != nil {
		code := speech.CodeUpstreamError
		status := http.StatusBadGateway
		upstreamStatus := 0
		msg := "语音识别服务暂时不可用，请稍后重试"
		var ce *speech.CallError
		if errors.As(callErr, &ce) {
			code = ce.Code
			status = ce.HTTPStatus
			upstreamStatus = ce.UpstreamStatus
			msg = ce.UserMessage()
		}
		// Security log: strictly whitelisted metadata; NEVER log audio, text, keys, or upstream body.
		if s.log != nil {
			s.log.Warn("speech transcribe failed",
				"user_id", uid,
				"source", conn.Source,
				"provider_id", conn.ProviderID,
				"code", code,
				"upstream_status", upstreamStatus,
				"duration_ms", wavInfo.DurationMs,
				"bytes", len(body),
				"upstream_ms", upMs,
				"total_ms", totalMs,
			)
		}
		writeSpeechError(w, status, code, msg)
		return
	}

	if s.log != nil {
		s.log.Info("speech transcribe ok",
			"user_id", uid,
			"source", conn.Source,
			"provider_id", conn.ProviderID,
			"duration_ms", wavInfo.DurationMs,
			"bytes", len(body),
			"upstream_ms", upMs,
			"total_ms", totalMs,
		)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"text":        text,
		"duration_ms": wavInfo.DurationMs,
	})
}

// GET /api/speech/prefs (SignedIn)
func (s *Server) apiGetSpeechPrefs(w http.ResponseWriter, r *http.Request) {
	uid := currentUser(r).ID
	cfg, err := s.store.SpeechConfigOf(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"language": cfg.Language,
		"terms":    cfg.Terms,
	})
}

// PUT /api/speech/prefs (SignedIn)
func (s *Server) apiPutSpeechPrefs(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Language *string `json:"language"`
		Terms    *string `json:"terms"`
	}
	if err := readJSON(r, &b); err != nil {
		writeSpeechError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	uid := currentUser(r).ID
	cfg, err := s.store.SpeechConfigOf(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	lang := cfg.Language
	if b.Language != nil {
		l := strings.TrimSpace(*b.Language)
		if l != store.SpeechLangAuto && l != store.SpeechLangZh && l != store.SpeechLangEn {
			writeSpeechError(w, http.StatusBadRequest, "invalid_value", "language must be auto, zh, or en")
			return
		}
		lang = l
	}
	terms := cfg.Terms
	if b.Terms != nil {
		tStr := strings.TrimSpace(*b.Terms)
		if utf8.RuneCountInString(tStr) > speech.MaxTermsRunes {
			writeSpeechError(w, http.StatusBadRequest, "invalid_value", "常用术语最多 400 个字符")
			return
		}
		terms = tStr
	}
	if err := s.store.SaveSpeechPrefsKeepKey(r.Context(), uid, lang, terms); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"language": lang,
		"terms":    terms,
	})
}

func (s *Server) speechUserConnResponse(ctx context.Context, uid int64, snap orgSpeechSnapshot, cfg *store.SpeechConfig) (map[string]any, error) {
	orgPID, orgLabel := "", ""
	if snap.Configured {
		orgPID, orgLabel, _, _ = speech.InferProvider(snap.BaseURL)
	}
	activeSource := "none"
	activeModel := ""
	activePID := ""
	activeLabel := ""
	dailyQuotaSecs := 0
	usedTodaySecs := 0

	if conn, label, err := s.resolveEffectiveSpeech(snap, cfg); err == nil && conn != nil {
		activeSource = conn.Source
		activeModel = conn.Model
		activePID = conn.ProviderID
		activeLabel = label
		if conn.Source == store.SpeechSourceOrg {
			dailyQuotaSecs = snap.DailyMinutes * 60
			used, uerr := s.store.GetOrgSpeechUsedSeconds(ctx, uid, s.speechTodayDate())
			if uerr != nil {
				return nil, uerr
			}
			usedTodaySecs = used
		}
	}

	return map[string]any{
		"source":                cfg.Source,
		"active_source":         activeSource,
		"active_model":          activeModel,
		"active_provider_id":    activePID,
		"active_provider_label": activeLabel,
		"base_url":              cfg.BaseURL,
		"model":                 cfg.Model,
		"has_key":               len(cfg.Ciphertext) > 0,
		"language":              cfg.Language,
		"terms":                 cfg.Terms,
		"max_seconds":           speech.MaxAudioSeconds,
		"daily_quota_seconds":   dailyQuotaSecs,
		"used_today_seconds":    usedTodaySecs,
		"org_speech": map[string]any{
			"configured":     snap.Configured,
			"provider_id":    orgPID,
			"provider_label": orgLabel,
			"model":          snap.Model,
			"allow_user":     snap.AllowUser,
		},
	}, nil
}

// GET /api/speech/user-connection (SignedIn)
func (s *Server) apiGetSpeechUserConn(w http.ResponseWriter, r *http.Request) {
	uid := currentUser(r).ID
	snap := s.speechOrgSnapshot()
	cfg, err := s.store.SpeechConfigOf(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp, err := s.speechUserConnResponse(r.Context(), uid, snap, cfg)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// PUT /api/speech/user-connection (SignedIn)
func (s *Server) apiPutSpeechUserConn(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Source   *string `json:"source"`
		BaseURL  *string `json:"base_url"`
		Model    *string `json:"model"`
		APIKey   *string `json:"api_key"`
		ClearKey bool    `json:"clear_key"`
	}
	if err := readJSON(r, &b); err != nil {
		writeSpeechError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	snap := s.speechOrgSnapshot()
	if !snap.AllowUser {
		writeSpeechError(w, http.StatusForbidden, speechUserConnLockedCode, "管理员已统一配置语音识别服务，无法改用个人连接")
		return
	}

	uid := currentUser(r).ID
	cfg, err := s.store.SpeechConfigOf(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	prevHasSaved := cfg.HasSaved
	prevURL := cfg.BaseURL
	hadKey := len(cfg.Ciphertext) > 0

	if b.Source != nil {
		src := strings.TrimSpace(*b.Source)
		if src != "" && src != store.SpeechSourceOrg && src != store.SpeechSourceUser {
			writeSpeechError(w, http.StatusBadRequest, "bad_request", "source must be org or user")
			return
		}
		cfg.Source = src
	}

	if b.BaseURL != nil {
		raw := strings.TrimSpace(*b.BaseURL)
		if raw == "" {
			cfg.BaseURL = ""
		} else {
			norm, err := normalizeTranslateBaseURL(raw)
			if err != nil {
				writeSpeechError(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
			// Reject blocked literal IPs / localhost when using real strict policy.
			if s.speechUserClient == nil {
				if err := validateUserSpeechURLAddress(norm); err != nil {
					writeSpeechError(w, http.StatusBadRequest, "blocked_address", "个人连接不允许使用回环、内网或保留地址")
					return
				}
			}
			cfg.BaseURL = norm
		}
	}

	if b.Model != nil {
		m := strings.TrimSpace(*b.Model)
		if len(m) > translateMaxModelLen {
			writeSpeechError(w, http.StatusBadRequest, "bad_request", "model must be at most 128 characters")
			return
		}
		cfg.Model = m
	}

	keyTouched := false
	newKey := ""
	if b.APIKey != nil {
		k := strings.TrimSpace(*b.APIKey)
		if len(k) > translateMaxKeyLen {
			writeSpeechError(w, http.StatusBadRequest, "bad_request", "API key is too long")
			return
		}
		if k != "" {
			keyTouched = true
			newKey = k
		}
	}
	if b.ClearKey && newKey == "" {
		keyTouched = true
	}

	// Enforce strict key-URL binding:
	// - Clearing base_url without providing a new key clears the saved key so it
	//   cannot later be bound to a different endpoint.
	// - Saving any non-empty base_url that differs from the URL currently bound to
	//   the saved key (including empty -> new URL) without providing a new key or
	//   clearing the old key is rejected with api_key_required.
	if hadKey && !keyTouched {
		if cfg.BaseURL == "" {
			keyTouched = true
			newKey = ""
		} else if prevURL == "" || !sameNormalizedAuxURL(cfg.BaseURL, prevURL) {
			writeSpeechError(w, http.StatusBadRequest, "api_key_required", "更换地址需重新填写 API Key")
			return
		}
	}

	if keyTouched {
		if newKey == "" {
			cfg.Ciphertext = nil
			cfg.WrappedKey = nil
			cfg.KeyID = ""
		} else {
			if s.vault == nil {
				s.internalError(w, r, errors.New("vault is not initialized"))
				return
			}
			sealed, err := s.vault.Seal([]byte(newKey), speechUserKeyAAD(uid))
			if err != nil {
				s.internalError(w, r, err)
				return
			}
			cfg.Ciphertext = sealed.Ciphertext
			cfg.WrappedKey = sealed.WrappedKey
			cfg.KeyID = sealed.KeyID
		}
		if err := s.store.SaveSpeechConfig(r.Context(), cfg); err != nil {
			s.internalError(w, r, err)
			return
		}
	} else {
		if s.beforeSpeechKeepKeySave != nil {
			s.beforeSpeechKeepKeySave()
		}
		if err := s.store.SaveSpeechConfigKeepKey(r.Context(), cfg, prevHasSaved, prevURL, hadKey); err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeSpeechError(w, http.StatusConflict, "settings_conflict", "设置已被修改，请重新打开")
				return
			}
			s.internalError(w, r, err)
			return
		}
	}

	updated, err := s.store.SpeechConfigOf(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp, err := s.speechUserConnResponse(r.Context(), uid, snap, updated)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// DELETE /api/speech/user-connection (SignedIn)
func (s *Server) apiDeleteSpeechUserConn(w http.ResponseWriter, r *http.Request) {
	snap := s.speechOrgSnapshot()
	if !snap.AllowUser {
		writeSpeechError(w, http.StatusForbidden, speechUserConnLockedCode, "管理员已统一配置语音识别服务，无法修改个人连接")
		return
	}
	uid := currentUser(r).ID
	if err := s.store.ClearUserSpeechConnection(r.Context(), uid); err != nil {
		s.internalError(w, r, err)
		return
	}
	cfg, err := s.store.SpeechConfigOf(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp, err := s.speechUserConnResponse(r.Context(), uid, snap, cfg)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// POST /api/speech/user-connection/test (SignedIn)
func (s *Server) apiTestSpeechUserConn(w http.ResponseWriter, r *http.Request) {
	var b struct {
		BaseURL  string `json:"base_url"`
		Model    string `json:"model"`
		APIKey   string `json:"api_key"`
		ClearKey bool   `json:"clear_key"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeSpeechError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}

	snap := s.speechOrgSnapshot()
	if !snap.AllowUser {
		writeSpeechError(w, http.StatusForbidden, speechUserConnLockedCode, "管理员已统一配置语音识别服务，无法测试个人连接")
		return
	}

	uid := currentUser(r).ID
	cfg, err := s.store.SpeechConfigOf(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	rawURL := strings.TrimSpace(b.BaseURL)
	if rawURL == "" {
		rawURL = cfg.BaseURL
	}
	baseURL, err := normalizeTranslateBaseURL(rawURL)
	if err != nil {
		writeSpeechError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if s.speechUserClient == nil {
		if err := validateUserSpeechURLAddress(baseURL); err != nil {
			writeSpeechError(w, http.StatusBadRequest, "blocked_address", "个人连接不允许使用回环、内网或保留地址")
			return
		}
	}

	model := strings.TrimSpace(b.Model)
	if model == "" {
		model = strings.TrimSpace(cfg.Model)
	}
	if model == "" || len(model) > translateMaxModelLen {
		writeSpeechError(w, http.StatusBadRequest, "bad_request", "model is required")
		return
	}

	apiKey := strings.TrimSpace(b.APIKey)
	if len(apiKey) > translateMaxKeyLen {
		writeSpeechError(w, http.StatusBadRequest, "bad_request", "API key is too long")
		return
	}
	if apiKey == "" && !b.ClearKey {
		if cfg.BaseURL != "" && sameNormalizedAuxURL(baseURL, cfg.BaseURL) {
			apiKey, err = s.openSpeechUserKey(cfg)
			if err != nil {
				s.internalError(w, r, err)
				return
			}
		} else if len(cfg.Ciphertext) > 0 {
			writeSpeechError(w, http.StatusBadRequest, "api_key_required", "更换地址需重新填写 API Key")
			return
		}
	}

	pid, _, _, adapter := speech.InferProvider(baseURL)
	conn := speech.Conn{
		Source:     store.SpeechSourceUser,
		ProviderID: pid,
		Adapter:    adapter,
		BaseURL:    baseURL,
		Model:      model,
		APIKey:     apiKey,
		AdminRules: false,
	}

	t0 := time.Now()
	tctx, cancel := context.WithTimeout(r.Context(), speech.UpstreamTimeout)
	defer cancel()
	sample, callErr := speech.Transcribe(tctx, s.speechHTTPClient(false), conn, &speech.Request{
		WAV:        speech.TestSampleWAV(),
		DurationMs: 1000,
		Language:   store.SpeechLangAuto,
	})
	if callErr != nil {
		writeSpeechError(w, http.StatusBadGateway, speech.CodeUpstreamError, formatSpeechTestError(callErr, apiKey))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"sample":     sample,
		"latency_ms": time.Since(t0).Milliseconds(),
	})
}

// POST /api/speech/user-connection/models (SignedIn)
func (s *Server) apiListSpeechUserModels(w http.ResponseWriter, r *http.Request) {
	var b struct {
		BaseURL string `json:"base_url"`
		APIKey  string `json:"api_key"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeSpeechError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	snap := s.speechOrgSnapshot()
	if !snap.AllowUser {
		writeSpeechError(w, http.StatusForbidden, speechUserConnLockedCode, "管理员已统一配置语音识别服务")
		return
	}
	uid := currentUser(r).ID
	cfg, err := s.store.SpeechConfigOf(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	rawURL := strings.TrimSpace(b.BaseURL)
	if rawURL == "" {
		rawURL = cfg.BaseURL
	}
	baseURL, err := normalizeTranslateBaseURL(rawURL)
	if err != nil {
		writeSpeechError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if s.speechUserClient == nil {
		if err := validateUserSpeechURLAddress(baseURL); err != nil {
			writeSpeechError(w, http.StatusBadRequest, "blocked_address", "个人连接不允许使用回环、内网或保留地址")
			return
		}
	}
	apiKey := strings.TrimSpace(b.APIKey)
	if len(apiKey) > translateMaxKeyLen {
		writeSpeechError(w, http.StatusBadRequest, "bad_request", "API key is too long")
		return
	}
	if apiKey == "" {
		if cfg.BaseURL != "" && sameNormalizedAuxURL(baseURL, cfg.BaseURL) {
			apiKey, err = s.openSpeechUserKey(cfg)
			if err != nil {
				s.internalError(w, r, err)
				return
			}
		} else if len(cfg.Ciphertext) > 0 {
			writeSpeechError(w, http.StatusBadRequest, "api_key_required", "更换地址需重新填写 API Key")
			return
		}
	}
	tctx, cancel := context.WithTimeout(r.Context(), auxModelsTimeout)
	defer cancel()
	models, err := s.fetchAuxModels(tctx, baseURL, apiKey, false)
	if err != nil {
		writeError(w, http.StatusBadGateway, "models_fetch_failed", formatAuxErrorForAdminOrSelfTest(err, apiKey))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

// POST /api/admin/settings/speech/test (AdminOnly)
func (s *Server) apiAdminTestSpeech(w http.ResponseWriter, r *http.Request) {
	var b struct {
		BaseURL  string `json:"base_url"`
		Model    string `json:"model"`
		APIKey   string `json:"api_key"`
		ClearKey bool   `json:"clear_key"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}

	snap := s.speechOrgSnapshot()
	baseURL := snap.BaseURL
	if raw := strings.TrimSpace(b.BaseURL); raw != "" {
		norm, err := normalizeTranslateBaseURL(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if s.sysSettings != nil && s.sysSettings.lockReason(SettingSpeechBaseURL) == SettingLockEnv && !sameNormalizedAuxURL(norm, snap.BaseURL) {
			writeErrorExtra(w, http.StatusConflict, "env_override", "speech_base_url is controlled by deployment configuration (CORRAL_SPEECH_BASE_URL)", map[string]any{
				"field": SettingSpeechBaseURL,
				"env":   "CORRAL_SPEECH_BASE_URL",
			})
			return
		}
		baseURL = norm
	}
	if baseURL == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "base URL is required")
		return
	}

	model := snap.Model
	if raw := strings.TrimSpace(b.Model); raw != "" {
		if len(raw) > translateMaxModelLen {
			writeError(w, http.StatusBadRequest, "bad_request", "model must be at most 128 characters")
			return
		}
		if s.sysSettings != nil && s.sysSettings.lockReason(SettingSpeechModel) == SettingLockEnv && raw != snap.Model {
			writeErrorExtra(w, http.StatusConflict, "env_override", "speech_model is controlled by deployment configuration (CORRAL_SPEECH_MODEL)", map[string]any{
				"field": SettingSpeechModel,
				"env":   "CORRAL_SPEECH_MODEL",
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
	if apiKey != "" && s.sysSettings != nil && s.sysSettings.lockReason(SettingSpeechAPIKey) == SettingLockEnv {
		writeErrorExtra(w, http.StatusConflict, "env_override", "speech_api_key is controlled by deployment configuration (CORRAL_SPEECH_API_KEY)", map[string]any{
			"field": SettingSpeechAPIKey,
			"env":   "CORRAL_SPEECH_API_KEY",
		})
		return
	}
	if apiKey == "" && !b.ClearKey {
		if snap.BaseURL != "" && sameNormalizedAuxURL(baseURL, snap.BaseURL) {
			if snap.DecryptErr != nil {
				s.internalError(w, r, snap.DecryptErr)
				return
			}
			apiKey = snap.APIKey
		} else if snap.KeySet {
			writeError(w, http.StatusBadRequest, "api_key_required", "更换地址需重新填写 API Key")
			return
		}
	}

	pid, _, _, adapter := speech.InferProvider(baseURL)
	conn := speech.Conn{
		Source:     store.SpeechSourceOrg,
		ProviderID: pid,
		Adapter:    adapter,
		BaseURL:    baseURL,
		Model:      model,
		APIKey:     apiKey,
		AdminRules: true,
	}

	t0 := time.Now()
	tctx, cancel := context.WithTimeout(r.Context(), speech.UpstreamTimeout)
	defer cancel()
	sample, callErr := speech.Transcribe(tctx, s.speechHTTPClient(true), conn, &speech.Request{
		WAV:        speech.TestSampleWAV(),
		DurationMs: 1000,
		Language:   store.SpeechLangAuto,
	})
	if callErr != nil {
		writeSpeechError(w, http.StatusBadGateway, speech.CodeUpstreamError, formatSpeechTestError(callErr, apiKey))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"sample":     sample,
		"latency_ms": time.Since(t0).Milliseconds(),
	})
}

// POST /api/admin/settings/speech/models (AdminOnly)
func (s *Server) apiAdminListSpeechModels(w http.ResponseWriter, r *http.Request) {
	var b struct {
		BaseURL string `json:"base_url"`
		APIKey  string `json:"api_key"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}

	snap := s.speechOrgSnapshot()
	baseURL := snap.BaseURL
	if raw := strings.TrimSpace(b.BaseURL); raw != "" {
		norm, err := normalizeTranslateBaseURL(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if s.sysSettings != nil && s.sysSettings.lockReason(SettingSpeechBaseURL) == SettingLockEnv && !sameNormalizedAuxURL(norm, snap.BaseURL) {
			writeErrorExtra(w, http.StatusConflict, "env_override", "speech_base_url is controlled by deployment configuration (CORRAL_SPEECH_BASE_URL)", map[string]any{
				"field": SettingSpeechBaseURL,
				"env":   "CORRAL_SPEECH_BASE_URL",
			})
			return
		}
		baseURL = norm
	}
	if baseURL == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "base URL is required")
		return
	}

	apiKey := strings.TrimSpace(b.APIKey)
	if len(apiKey) > translateMaxKeyLen {
		writeError(w, http.StatusBadRequest, "bad_request", "API key is too long")
		return
	}
	if apiKey != "" && s.sysSettings != nil && s.sysSettings.lockReason(SettingSpeechAPIKey) == SettingLockEnv {
		writeErrorExtra(w, http.StatusConflict, "env_override", "speech_api_key is controlled by deployment configuration (CORRAL_SPEECH_API_KEY)", map[string]any{
			"field": SettingSpeechAPIKey,
			"env":   "CORRAL_SPEECH_API_KEY",
		})
		return
	}
	if apiKey == "" {
		if snap.BaseURL != "" && sameNormalizedAuxURL(baseURL, snap.BaseURL) {
			if snap.DecryptErr != nil {
				s.internalError(w, r, snap.DecryptErr)
				return
			}
			apiKey = snap.APIKey
		} else if snap.KeySet {
			writeError(w, http.StatusBadRequest, "api_key_required", "更换地址需重新填写 API Key")
			return
		}
	}

	tctx, cancel := context.WithTimeout(r.Context(), auxModelsTimeout)
	defer cancel()
	models, err := s.fetchAuxModels(tctx, baseURL, apiKey, true)
	if err != nil {
		writeError(w, http.StatusBadGateway, "models_fetch_failed", formatAuxErrorForAdminOrSelfTest(err, apiKey))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}
