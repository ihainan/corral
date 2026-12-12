package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

const (
	translateMaxItems        = 16
	translateMaxItemChars    = 8000
	translateMaxTextBytes    = 16 << 10
	translateMaxBatchChars   = 32000
	translateMaxBatchBytes   = 64 << 10
	translateMaxReqBodyBytes = 128 << 10
	translateMaxRespBytes    = 256 << 10
	translateMaxBaseURLLen   = 512
	translateMaxModelLen     = 128
	translateMaxKeyLen       = 4096
	translateMaxConcurrency  = 4
	translateUpstreamTime    = 30 * time.Second
)

var (
	errAuxRateLimited   = errors.New("organization auxiliary model rate limit exceeded")
	errAuxQuotaExceeded = errors.New("organization auxiliary model daily character quota exceeded")
)

var translateLangNames = map[string]string{
	"zh-CN": "Simplified Chinese",
	"zh-TW": "Traditional Chinese",
	"en":    "English",
	"ja":    "Japanese",
	"ko":    "Korean",
	"fr":    "French",
	"de":    "German",
	"es":    "Spanish",
}

func translateAAD(userID int64) []byte {
	return []byte(fmt.Sprintf("translate:%d", userID))
}

func translateHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func normalizeTranslateBaseURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > translateMaxBaseURLLen {
		return "", errors.New("base URL is required and must be at most 512 characters")
	}
	if strings.ContainsAny(s, "?#") {
		return "", errors.New("base URL must not include a query string or fragment")
	}
	u, err := url.Parse(s)
	scheme := ""
	if u != nil {
		scheme = strings.ToLower(u.Scheme)
	}
	if err != nil || (scheme != "http" && scheme != "https") || u.Host == "" || u.Hostname() == "" {
		return "", errors.New("base URL must be a valid http or https URL")
	}
	if u.User != nil {
		return "", errors.New("base URL must not include embedded credentials")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("base URL must not include a query string or fragment")
	}
	hostname := strings.ToLower(u.Hostname())
	if strings.Contains(hostname, "%") {
		return "", errors.New("base URL host must not contain an IPv6 zone identifier")
	}
	port := u.Port()
	if port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return "", errors.New("base URL has an invalid port")
		}
		if (scheme == "http" && n == 80) || (scheme == "https" && n == 443) {
			port = ""
		} else {
			port = strconv.Itoa(n)
		}
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	if port != "" {
		host += ":" + port
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	return scheme + "://" + host + path, nil
}

func translateEndpointURL(baseURL string) (string, error) {
	norm, err := normalizeTranslateBaseURL(baseURL)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(norm)
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(u.Path, "/chat/completions") {
		return u.String(), nil
	}
	return url.JoinPath(u.String(), "chat", "completions")
}

var (
	reFencedCode = regexp.MustCompile("(?s)```.*?```")
	reInlineCode = regexp.MustCompile("`[^`]*`")
	reMdLink     = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	reURL        = regexp.MustCompile(`https?://\S+`)
	reUnixPath   = regexp.MustCompile(`(?:~|\.{1,2})?/(?:[A-Za-z0-9._-]+/)+[A-Za-z0-9._-]*`)
)

// needsThoughtTranslation performs fast local script detection after stripping
// code blocks, inline code, URLs, and file paths. Returns false when text is
// too short or already predominantly in targetLang, saving unnecessary API calls.
func needsThoughtTranslation(text, targetLang string) bool {
	if _, ok := translateLangNames[targetLang]; !ok {
		return false
	}
	clean := reFencedCode.ReplaceAllString(text, " ")
	clean = reInlineCode.ReplaceAllString(clean, " ")
	clean = reMdLink.ReplaceAllString(clean, "$1")
	clean = reURL.ReplaceAllString(clean, " ")
	clean = reUnixPath.ReplaceAllString(clean, " ")

	var han, kana, hangul, latin, total int
	for _, r := range clean {
		if !unicode.IsLetter(r) {
			continue
		}
		total++
		switch {
		case unicode.Is(unicode.Han, r):
			han++
		case unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			kana++
		case unicode.Is(unicode.Hangul, r):
			hangul++
		case unicode.Is(unicode.Latin, r):
			latin++
		}
	}
	if total < 8 {
		return false
	}
	switch targetLang {
	case "zh-CN", "zh-TW":
		return float64(han)/float64(total) < 0.30
	case "en":
		if han == 0 && kana == 0 && hangul == 0 && float64(latin)/float64(total) >= 0.75 {
			return false
		}
		return true
	case "ja":
		if kana > 0 && float64(kana+han)/float64(total) >= 0.30 {
			return false
		}
		return true
	case "ko":
		return float64(hangul)/float64(total) < 0.30
	default:
		// Latin-script European targets (fr/de/es): let the LLM decide & preserve if already in target.
		return true
	}
}

type translateFlightState struct {
	mu      sync.Mutex
	calls   map[string]*translateCall
	sems    map[int64]chan struct{}
	rpmHits map[int64][]time.Time
}

func (f *translateFlightState) allowOrgRequest(userID int64, limitRPM int, now time.Time) bool {
	if limitRPM <= 0 {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rpmHits == nil {
		f.rpmHits = map[int64][]time.Time{}
	}
	cutoff := now.Add(-time.Minute)
	hits := f.rpmHits[userID]
	keep := hits[:0]
	for _, ts := range hits {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	if len(keep) >= limitRPM {
		f.rpmHits[userID] = keep
		return false
	}
	f.rpmHits[userID] = append(keep, now)
	return true
}

func (s *Server) auxUsageTodayDate() string {
	return s.store.Now().Local().Format("2006-01-02")
}

// checkAndConsumeOrgAuxQuota enforces per-user RPM and daily character limits
// for organization-level auxiliary LLM usage.
func (s *Server) checkAndConsumeOrgAuxQuota(ctx context.Context, userID int64, chars int) (snap orgAuxLLMSnapshot, err error) {
	if s.sysSettings != nil {
		snap = s.sysSettings.AuxOrgSnapshot()
	} else {
		snap.RateLimitRPM = defaultAuxLLMRateLimitRPM
		snap.DailyChars = defaultAuxLLMDailyChars
	}
	if !s.translateFlight.allowOrgRequest(userID, snap.RateLimitRPM, s.store.Now()) {
		return snap, errAuxRateLimited
	}
	if chars < 0 {
		chars = 0
	}
	_, allowed, qerr := s.store.ConsumeOrgAuxQuota(ctx, userID, s.auxUsageTodayDate(), chars, snap.DailyChars)
	if qerr != nil {
		return snap, qerr
	}
	if !allowed {
		return snap, errAuxQuotaExceeded
	}
	return snap, nil
}

type translateCall struct {
	done chan struct{}
	text string
	err  error
}

func (f *translateFlightState) sem(userID int64) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sems == nil {
		f.sems = map[int64]chan struct{}{}
	}
	ch := f.sems[userID]
	if ch == nil {
		ch = make(chan struct{}, translateMaxConcurrency)
		f.sems[userID] = ch
	}
	return ch
}

func (f *translateFlightState) do(key string, fn func() (string, error)) (string, error) {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[string]*translateCall{}
	}
	if c, ok := f.calls[key]; ok {
		f.mu.Unlock()
		<-c.done
		return c.text, c.err
	}
	c := &translateCall{done: make(chan struct{})}
	f.calls[key] = c
	f.mu.Unlock()

	c.text, c.err = fn()
	close(c.done)

	f.mu.Lock()
	delete(f.calls, key)
	f.mu.Unlock()
	return c.text, c.err
}

func normalizeTranslateMode(raw string) (string, bool) {
	switch strings.TrimSpace(raw) {
	case "", "translate":
		return "translate", true
	case "summarize":
		return "summarize", true
	default:
		return "", false
	}
}

func translateCacheLang(mode, targetLang string) string {
	if mode == "summarize" {
		// (sum2: the shorter summaries of 11-24 — the longer ones kept before are not shown again.)
		return "sum2:" + targetLang
	}
	return targetLang
}

func needsThoughtProcessing(text, targetLang, mode string) bool {
	if needsThoughtTranslation(text, targetLang) {
		return true
	}
	// In summarize mode, also summarize long reasoning traces that are already
	// in the target language so verbose multi-paragraph thinking gets a crisp TL;DR.
	if mode == "summarize" {
		if _, ok := translateLangNames[targetLang]; ok && len([]rune(strings.TrimSpace(text))) >= 180 {
			return true
		}
	}
	return false
}

func translateSystemPrompt(targetLang string) string {
	name := translateLangNames[targetLang]
	return "Translate the following AI coding assistant reasoning trace into " + name + ".\n" +
		"Rules:\n" +
		"- If the text is already in " + name + ", return it verbatim.\n" +
		"- Keep all code identifiers, file paths, symbol names, CLI commands, flags, URLs, and inline/fenced code blocks verbatim.\n" +
		"- Preserve Markdown structure (headings, lists, bold, code fences) and paragraph breaks.\n" +
		"- Keep the translation concise, natural, and accurate for software engineering context.\n" +
		"- Output ONLY the translated text with no preamble, explanations, or extra quotes."
}

// summarizeSystemPrompt: what the agent is doing and will do next, in a sentence
// or two a person reads at a glance. (Doc item 46, 11-24: the summary ran nearly as
// long as the thought, a lead line and bullets for three sentences, and carried
// every file, route and status code over — "not how people talk". Now short by
// default, the internal names said as what they are unless the name is the point.)
func summarizeSystemPrompt(targetLang string) string {
	switch targetLang {
	case "zh-CN":
		return "你在帮一位工程师快速看懂 AI 编程助手此刻在想什么。把下面的原始思考过程压缩成一两句简体中文大白话。\n" +
			"要求：\n" +
			"- 只说清两件事：它现在在做什么或发现了什么，接下来打算做什么。原因只在关键时用半句带过。\n" +
			"- 默认 1–2 句，总共不超过 60 个字。只有原文里确实有几件互不相关的事时，才改用最多 3 条短列表，每条不超过 25 个字。\n" +
			"- 少用代号：文件名、函数名、命令、接口路径、状态码这类内部名字，能用它的作用来说就不要照搬（写「测试脚本」而不是 `batch.py`，写「读取屏幕的接口」而不是 `panel-screen`）。只有这个名字本身就是要点时才保留（例如要改的就是这个文件），用反引号包裹，一条总结里最多一个。\n" +
			"- 去掉自言自语、犹豫、重复和已经被推翻的想法；不要复述原文里的细节、数字和路径。\n" +
			"- 口语、直接，不要翻译腔和套话（不要出现「该思考过程」「助手认为」「综上所述」「值得注意的是」「为了确保」）。\n" +
			"- 忠于原文，不补充原文没有的结论或动作。\n" +
			"- 只输出总结本身，不加前缀、标题或引号。"
	case "zh-TW":
		return "你在幫一位工程師快速看懂 AI 程式助手此刻在想什麼。把下面的原始思考過程壓縮成一兩句繁體中文大白話。\n" +
			"要求：\n" +
			"- 只說清兩件事：它現在在做什麼或發現了什麼，接下來打算做什麼。原因只在關鍵時用半句帶過。\n" +
			"- 預設 1–2 句，總共不超過 60 個字。只有原文裡確實有幾件互不相關的事時，才改用最多 3 條短列表，每條不超過 25 個字。\n" +
			"- 少用代號：檔名、函式名、指令、介面路徑、狀態碼這類內部名字，能用它的作用來說就不要照搬（寫「測試腳本」而不是 `batch.py`）。只有這個名字本身就是重點時才保留，用反引號包裹，一條總結裡最多一個。\n" +
			"- 去掉自言自語、猶豫、重複和已被推翻的想法；不要複述原文裡的細節、數字和路徑。\n" +
			"- 口語、直接，不要翻譯腔和套話（不要出現「該思考過程」「助手認為」「綜上所述」）。\n" +
			"- 忠於原文，不補充原文沒有的結論或動作。\n" +
			"- 只輸出總結本身，不加前綴、標題或引號。"
	default:
		name := translateLangNames[targetLang]
		return "You help an engineer see at a glance what an AI coding assistant is thinking right now. Boil the raw reasoning trace below down to one or two plain sentences in " + name + ".\n" +
			"Rules:\n" +
			"- Say only two things: what it is doing or has found, and what it will do next. Give a reason only when it matters, in half a sentence.\n" +
			"- Default to 1-2 sentences, 40 words at most. Only when the trace really covers several unrelated things, use at most 3 short bullets of up to 15 words each.\n" +
			"- Avoid internal names: file names, functions, commands, endpoint paths and status codes are said as what they are ('the test script', not `batch.py`). Keep a name only when the name itself is the point (the file being changed), in backticks, at most one per summary.\n" +
			"- Drop self-talk, hesitation, repetition and ideas already abandoned; do not repeat details, numbers or paths from the trace.\n" +
			"- Conversational and direct; no stock phrases ('The assistant is considering...', 'In summary...', 'It is worth noting...').\n" +
			"- Stay faithful to the trace; never add conclusions or actions it does not contain.\n" +
			"- Output ONLY the summary with no preamble, heading, or quotes."
	}
}

func (s *Server) callTranslateLLM(ctx context.Context, target *auxLLMTarget, targetLang, mode, text string) (string, error) {
	if mode == "summarize" {
		return s.callAuxChatLLM(ctx, target, summarizeSystemPrompt(targetLang), text, 0.25)
	}
	return s.callAuxChatLLM(ctx, target, translateSystemPrompt(targetLang), text, 0.1)
}

func (s *Server) openTranslateKey(cfg *store.TranslateConfig) (string, error) {
	if len(cfg.Ciphertext) == 0 {
		return "", nil
	}
	plain, err := s.vault.Open(vault.Sealed{
		Ciphertext: cfg.Ciphertext,
		WrappedKey: cfg.WrappedKey,
		KeyID:      cfg.KeyID,
	}, translateAAD(cfg.UserID))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func auxDisplayHost(baseURL string) string {
	s := strings.TrimSpace(baseURL)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

type auxOrgView struct {
	Configured bool   `json:"configured"`
	Model      string `json:"model,omitempty"`
	Host       string `json:"host,omitempty"`
	AllowUser  bool   `json:"allow_user"`
}

type translateConfigView struct {
	Enabled        bool       `json:"enabled"`
	DefaultEnabled bool       `json:"default_enabled"`
	Mode           string     `json:"mode"`
	TargetLang     string     `json:"target_lang"`
	AuxSource      string     `json:"aux_source"`
	ActiveSource   string     `json:"active_source"` // "org", "user", or "none"
	ActiveModel    string     `json:"active_model"`
	ActiveHost     string     `json:"active_host,omitempty"`
	ConnVersion    string     `json:"conn_version"` // opaque version token for browser cache isolation
	OrgAux         auxOrgView `json:"org_aux"`
	BaseURL        string     `json:"base_url"`
	Model          string     `json:"model"`
	HasKey         bool       `json:"has_key"`
	DailyCharLimit int        `json:"daily_char_limit,omitempty"`
	UsedTodayChars int        `json:"used_today_chars,omitempty"`
	RateLimitRPM   int        `json:"rate_limit_rpm,omitempty"`
}

func (s *Server) translateView(ctx context.Context, cfg *store.TranslateConfig) translateConfigView {
	mode := cfg.Mode
	if mode != "summarize" {
		mode = store.DefaultTranslateMode
	}
	var snap orgAuxLLMSnapshot
	if s.sysSettings != nil {
		snap = s.sysSettings.AuxOrgSnapshot()
	} else {
		snap.AllowUser = true
	}

	activeSource := store.AuxSourceUser
	activeModel := cfg.Model
	if !snap.AllowUser {
		if snap.Configured {
			activeSource = store.AuxSourceOrg
			activeModel = snap.Model
		} else {
			activeSource = "none"
			activeModel = ""
		}
	} else if snap.Configured && cfg.AuxSource != store.AuxSourceUser {
		activeSource = store.AuxSourceOrg
		activeModel = snap.Model
	}

	orgHost := ""
	if snap.Configured {
		orgHost = auxDisplayHost(snap.BaseURL)
	}
	activeHost := ""
	connVersion := "none"
	dailyCharLimit := 0
	usedTodayChars := 0
	rateLimitRPM := 0
	switch activeSource {
	case store.AuxSourceOrg:
		// Opaque tag derived from org snapshot (version + URL + model + key fingerprint);
		// changes whenever any org connection field changes without exposing URL or key.
		connVersion = "org:" + snap.ConfigTag
		activeHost = orgHost
		dailyCharLimit = snap.DailyChars
		rateLimitRPM = snap.RateLimitRPM
		if s.store != nil && cfg.UserID > 0 {
			if used, err := s.store.GetOrgAuxUsedChars(ctx, cfg.UserID, s.auxUsageTodayDate()); err == nil {
				usedTodayChars = used
			}
		}
	case store.AuxSourceUser:
		connVersion = auxUserConnVersion(cfg)
		activeHost = auxDisplayHost(cfg.BaseURL)
	}

	v := translateConfigView{
		Enabled:        cfg.Enabled,
		DefaultEnabled: !cfg.HasSaved && cfg.Enabled,
		Mode:           mode,
		TargetLang:     cfg.TargetLang,
		AuxSource:      cfg.AuxSource,
		ActiveSource:   activeSource,
		ActiveModel:    activeModel,
		ActiveHost:     activeHost,
		ConnVersion:    connVersion,
		OrgAux: auxOrgView{
			Configured: snap.Configured,
			Model:      snap.Model,
			Host:       orgHost,
			AllowUser:  snap.AllowUser,
		},
		BaseURL:        cfg.BaseURL,
		Model:          cfg.Model,
		HasKey:         len(cfg.Ciphertext) > 0,
		DailyCharLimit: dailyCharLimit,
		UsedTodayChars: usedTodayChars,
		RateLimitRPM:   rateLimitRPM,
	}
	if !snap.AllowUser {
		// Hide personal connection details while locked (kept intact in DB for unlock).
		v.BaseURL = ""
		v.Model = ""
		v.HasKey = false
	}
	return v
}

// GET /api/me/translate
func (s *Server) apiGetTranslateConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.effectiveTranslateConfig(r.Context(), currentUser(r).ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.translateView(r.Context(), cfg))
}

// PUT /api/me/translate
func (s *Server) apiPutTranslateConfig(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Enabled    *bool   `json:"enabled"`
		Mode       *string `json:"mode"`
		TargetLang *string `json:"target_lang"`
		AuxSource  *string `json:"aux_source"`
		BaseURL    *string `json:"base_url"`
		Model      *string `json:"model"`
		APIKey     *string `json:"api_key"`
		ClearKey   bool    `json:"clear_key"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	uid := currentUser(r).ID
	cfg, err := s.effectiveTranslateConfig(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	allowUser := s.sysSettings == nil || s.sysSettings.AuxLLMAllowUser()
	if !allowUser {
		if b.BaseURL != nil || b.Model != nil || b.APIKey != nil || b.ClearKey ||
			(b.AuxSource != nil && strings.TrimSpace(*b.AuxSource) == store.AuxSourceUser) {
			writeError(w, http.StatusConflict, "aux_llm_locked", "auxiliary model connection is managed by the administrator")
			return
		}
	}
	if b.Enabled != nil {
		cfg.Enabled = *b.Enabled
	}
	if b.Mode != nil {
		mode, ok := normalizeTranslateMode(*b.Mode)
		if !ok {
			writeError(w, http.StatusBadRequest, "bad_request", "unsupported translation mode")
			return
		}
		cfg.Mode = mode
	}
	if b.TargetLang != nil {
		lang := strings.TrimSpace(*b.TargetLang)
		if _, ok := translateLangNames[lang]; !ok {
			writeError(w, http.StatusBadRequest, "bad_request", "unsupported target language")
			return
		}
		cfg.TargetLang = lang
	}
	if b.AuxSource != nil && allowUser {
		src := strings.TrimSpace(*b.AuxSource)
		if src != "" && src != store.AuxSourceOrg && src != store.AuxSourceUser {
			writeError(w, http.StatusBadRequest, "bad_request", "unsupported auxiliary model source")
			return
		}
		cfg.AuxSource = src
	} else if allowUser && b.AuxSource == nil && (b.BaseURL != nil || b.Model != nil || (b.APIKey != nil && strings.TrimSpace(*b.APIKey) != "")) {
		// Legacy clients or forms saving personal endpoint/key before an org model
		// exists should persist as explicit personal overrides so later configuring
		// an organization default never silently hijacks their personal connection.
		cfg.AuxSource = store.AuxSourceUser
	}
	prevHasSaved := cfg.HasSaved
	prevURL := cfg.BaseURL
	hadKey := len(cfg.Ciphertext) > 0

	if b.BaseURL != nil {
		u, err := normalizeTranslateBaseURL(*b.BaseURL)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		cfg.BaseURL = u
	}
	if b.Model != nil {
		m := strings.TrimSpace(*b.Model)
		if m == "" || len(m) > translateMaxModelLen {
			writeError(w, http.StatusBadRequest, "bad_request", "model is required and must be at most 128 characters")
			return
		}
		cfg.Model = m
	}
	keyChanged := false
	if b.ClearKey {
		cfg.Ciphertext, cfg.WrappedKey, cfg.KeyID = nil, nil, ""
		keyChanged = true
	} else if b.APIKey != nil {
		key := strings.TrimSpace(*b.APIKey)
		if len(key) > translateMaxKeyLen {
			writeError(w, http.StatusBadRequest, "bad_request", "API key is too long")
			return
		}
		if key != "" {
			sealed, err := s.vault.Seal([]byte(key), translateAAD(uid))
			if err != nil {
				s.internalError(w, r, err)
				return
			}
			cfg.Ciphertext = sealed.Ciphertext
			cfg.WrappedKey = sealed.WrappedKey
			cfg.KeyID = sealed.KeyID
			keyChanged = true
		}
	}
	// Enforce strict key-URL binding: changing base URL (including from an
	// empty URL) while a saved key exists requires a new key or clear_key.
	if hadKey && !keyChanged && (cfg.BaseURL == "" || prevURL == "" || !sameNormalizedAuxURL(cfg.BaseURL, prevURL)) {
		writeError(w, http.StatusBadRequest, "api_key_required", "API key is required when changing endpoint URL")
		return
	}
	var saveErr error
	if keyChanged {
		saveErr = s.store.SaveTranslateConfig(r.Context(), cfg)
	} else {
		if s.beforeTranslateKeepKey != nil {
			s.beforeTranslateKeepKey()
		}
		saveErr = s.store.SaveTranslateConfigKeepKey(r.Context(), cfg, prevHasSaved, prevURL, hadKey)
	}
	if saveErr != nil {
		if errors.Is(saveErr, store.ErrConflict) {
			writeError(w, http.StatusConflict, "settings_conflict", "settings were modified elsewhere; please reopen and try again")
			return
		}
		s.internalError(w, r, saveErr)
		return
	}
	// Reload saved row so UpdatedAt (used for ConnVersion) reflects the new commit.
	if fresh, err := s.effectiveTranslateConfig(r.Context(), uid); err == nil {
		cfg = fresh
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.translateView(r.Context(), cfg))
}

// POST /api/me/translate/test
func (s *Server) apiTestTranslateConfig(w http.ResponseWriter, r *http.Request) {
	var b struct {
		AuxSource  string `json:"aux_source"`
		Mode       string `json:"mode"`
		TargetLang string `json:"target_lang"`
		BaseURL    string `json:"base_url"`
		Model      string `json:"model"`
		APIKey     string `json:"api_key"`
		ClearKey   bool   `json:"clear_key"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	uid := currentUser(r).ID
	cfg, err := s.effectiveTranslateConfig(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	mode := cfg.Mode
	if strings.TrimSpace(b.Mode) != "" {
		var ok bool
		mode, ok = normalizeTranslateMode(b.Mode)
		if !ok {
			writeError(w, http.StatusBadRequest, "bad_request", "unsupported translation mode")
			return
		}
	}
	targetLang := cfg.TargetLang
	if strings.TrimSpace(b.TargetLang) != "" {
		targetLang = strings.TrimSpace(b.TargetLang)
	}
	if _, ok := translateLangNames[targetLang]; !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "unsupported target language")
		return
	}

	reqSource := strings.TrimSpace(b.AuxSource)
	if reqSource != "" && reqSource != store.AuxSourceOrg && reqSource != store.AuxSourceUser {
		writeError(w, http.StatusBadRequest, "bad_request", "unsupported auxiliary model source")
		return
	}
	hasCustomFields := strings.TrimSpace(b.BaseURL) != "" || strings.TrimSpace(b.Model) != "" || strings.TrimSpace(b.APIKey) != "" || b.ClearKey
	var snap orgAuxLLMSnapshot
	if s.sysSettings != nil {
		snap = s.sysSettings.AuxOrgSnapshot()
	} else {
		snap.AllowUser = true
	}

	var target *auxLLMTarget
	if !snap.AllowUser {
		if reqSource == store.AuxSourceUser || hasCustomFields {
			writeError(w, http.StatusConflict, "aux_llm_locked", "auxiliary model connection is managed by the administrator")
			return
		}
		target, err = resolveOrgAuxLLMFromSnap(snap, uid)
		if errors.Is(err, errAuxLLMNotConfigured) {
			writeError(w, http.StatusConflict, "aux_llm_not_configured", "organization auxiliary model is not configured")
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
	} else if reqSource == store.AuxSourceOrg || (reqSource == "" && !hasCustomFields && snap.Configured && cfg.AuxSource != store.AuxSourceUser) {
		if hasCustomFields {
			writeError(w, http.StatusBadRequest, "bad_request", "custom endpoint parameters are not allowed when testing organization default")
			return
		}
		target, err = resolveOrgAuxLLMFromSnap(snap, uid)
		if errors.Is(err, errAuxLLMNotConfigured) {
			writeError(w, http.StatusConflict, "aux_llm_not_configured", "organization auxiliary model is not configured")
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
	} else {
		// Strictly user-owned target: never reads organization settings or organization API keys.
		baseURL := cfg.BaseURL
		if strings.TrimSpace(b.BaseURL) != "" {
			baseURL, err = normalizeTranslateBaseURL(b.BaseURL)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
		} else {
			baseURL, err = normalizeTranslateBaseURL(baseURL)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
		}
		model := cfg.Model
		if strings.TrimSpace(b.Model) != "" {
			model = strings.TrimSpace(b.Model)
		}
		if model == "" || len(model) > translateMaxModelLen {
			writeError(w, http.StatusBadRequest, "bad_request", "model is required")
			return
		}
		apiKey := strings.TrimSpace(b.APIKey)
		if len(apiKey) > translateMaxKeyLen {
			writeError(w, http.StatusBadRequest, "bad_request", "API key is too long")
			return
		}
		if apiKey == "" && !b.ClearKey {
			if sameNormalizedAuxURL(baseURL, cfg.BaseURL) {
				apiKey, err = s.openTranslateKey(cfg)
				if err != nil {
					s.internalError(w, r, err)
					return
				}
			} else if len(cfg.Ciphertext) > 0 {
				writeError(w, http.StatusBadRequest, "api_key_required", "API key is required when testing a different endpoint URL")
				return
			}
		}
		target = &auxLLMTarget{
			Source:         store.AuxSourceUser,
			BaseURL:        baseURL,
			Model:          model,
			APIKey:         apiKey,
			KeyFingerprint: auxKeyFingerprint(apiKey),
			ConfigVersion:  fmt.Sprintf("u%d", cfg.UpdatedAt),
			AdminRules:     false,
			EndUser:        "",
		}
	}

	sampleIn := "Checking the cache lookup before returning a response.\n\n- Verify `cache.get(key)` returns a fresh entry.\n- Fall back to the upstream API if the entry has expired."
	if targetLang == "en" {
		sampleIn = "先检查缓存命中情况，再返回结果。\n\n- 确认 `cache.get(key)` 返回的是有效条目。\n- 如果缓存已过期，则回退请求上游接口。"
	}
	if target.Source == store.AuxSourceOrg {
		qSnap, qerr := s.checkAndConsumeOrgAuxQuota(r.Context(), uid, utf8.RuneCountInString(sampleIn))
		if errors.Is(qerr, errAuxRateLimited) {
			s.audit(r, "translate.rate_limited", "aux_llm", map[string]any{"limit_rpm": qSnap.RateLimitRPM})
			writeError(w, http.StatusTooManyRequests, "translate_rate_limited", "translation rate limit exceeded; please try again shortly")
			return
		}
		if errors.Is(qerr, errAuxQuotaExceeded) {
			s.audit(r, "translate.quota_exceeded", "aux_llm", map[string]any{"limit_chars": qSnap.DailyChars})
			writeError(w, http.StatusTooManyRequests, "translate_quota_exceeded", "daily translation quota has been reached")
			return
		}
		if qerr != nil {
			s.internalError(w, r, qerr)
			return
		}
	}
	t0 := time.Now()
	tctx, cancel := context.WithTimeout(r.Context(), translateUpstreamTime)
	defer cancel()
	out, err := s.callTranslateLLM(tctx, target, targetLang, mode, sampleIn)
	if err != nil {
		// Return only classified error categories to users — never echo raw
		// underlying network errors (DNS resolver IPs, internal hostnames) or
		// upstream response bodies; record the redacted detail in server logs.
		if target.Source == store.AuxSourceUser {
			s.logPersonalConnectionTestError("translate_test", uid, err, target.APIKey)
		}
		writeError(w, http.StatusBadGateway, "translate_failed", formatAuxErrorForUser(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"source":     target.Source,
		"model":      target.Model,
		"mode":       mode,
		"original":   sampleIn,
		"sample":     out,
		"latency_ms": time.Since(t0).Milliseconds(),
	})
}

type translateThoughtResult struct {
	Hash   string `json:"hash"`
	Status string `json:"status"` // "ok", "skipped", "error"
	Text   string `json:"text,omitempty"`
	Cached bool   `json:"cached,omitempty"`
	Error  string `json:"error,omitempty"`
}

// POST /api/translate/thoughts
func (s *Server) apiTranslateThoughts(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, translateMaxReqBodyBytes)
	var b struct {
		Mode           string `json:"mode"`
		TargetLang     string `json:"target_lang"`
		ConfirmDefault bool   `json:"confirm_default"`
		Items          []struct {
			Text string `json:"text"`
		} `json:"items"`
	}
	if err := readJSON(r, &b); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "translate_text_too_long", "request body exceeds maximum allowed size")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if len(b.Items) == 0 || len(b.Items) > translateMaxItems {
		writeError(w, http.StatusBadRequest, "bad_request", "items must have between 1 and 16 entries")
		return
	}
	totalBatchBytes := 0
	totalBatchChars := 0
	for _, it := range b.Items {
		txt := strings.TrimSpace(it.Text)
		if len(txt) > translateMaxTextBytes || utf8.RuneCountInString(txt) > translateMaxItemChars {
			writeError(w, http.StatusBadRequest, "translate_text_too_long",
				fmt.Sprintf("each thought item must be at most %d characters (%d bytes)", translateMaxItemChars, translateMaxTextBytes))
			return
		}
		totalBatchBytes += len(txt)
		totalBatchChars += utf8.RuneCountInString(txt)
	}
	if totalBatchBytes > translateMaxBatchBytes || totalBatchChars > translateMaxBatchChars {
		writeError(w, http.StatusBadRequest, "translate_text_too_long",
			fmt.Sprintf("total thought text in one request must be at most %d characters (%d bytes)", translateMaxBatchChars, translateMaxBatchBytes))
		return
	}
	uid := currentUser(r).ID
	cfg, err := s.effectiveTranslateConfig(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !cfg.Enabled {
		writeError(w, http.StatusConflict, "translate_disabled", "thought translation is disabled")
		return
	}
	// When translation is only active via organization defaults (the user has
	// never saved personal preferences), require an explicit confirmation flag
	// on the request so raw thinking text is never forwarded silently before
	// the user is informed and opts in.
	if !cfg.HasSaved && !b.ConfirmDefault {
		writeError(w, http.StatusConflict, "translate_consent_required", "confirm organization default thought translation before sending")
		return
	}
	mode := cfg.Mode
	if strings.TrimSpace(b.Mode) != "" {
		var ok bool
		mode, ok = normalizeTranslateMode(b.Mode)
		if !ok {
			writeError(w, http.StatusBadRequest, "bad_request", "unsupported translation mode")
			return
		}
	}
	targetLang := cfg.TargetLang
	if strings.TrimSpace(b.TargetLang) != "" {
		targetLang = strings.TrimSpace(b.TargetLang)
	}
	if _, ok := translateLangNames[targetLang]; !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "unsupported target language")
		return
	}
	target, err := s.resolveEffectiveAuxLLM(uid, cfg)
	if errors.Is(err, errAuxLLMNotConfigured) {
		writeError(w, http.StatusConflict, "aux_llm_not_configured", "auxiliary model is not configured")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	cacheLang := translateCacheKey(mode, targetLang, target)

	results := make([]translateThoughtResult, len(b.Items))
	needIdx := make([]int, 0, len(b.Items))
	needHashes := make([]string, 0, len(b.Items))
	seenHash := map[string]bool{}
	for i, it := range b.Items {
		txt := strings.TrimSpace(it.Text)
		if txt == "" || len(txt) > translateMaxTextBytes {
			results[i] = translateThoughtResult{Status: "skipped"}
			continue
		}
		h := translateHash(txt)
		results[i].Hash = h
		if !needsThoughtProcessing(txt, targetLang, mode) {
			results[i].Status = "skipped"
			continue
		}
		needIdx = append(needIdx, i)
		if !seenHash[h] {
			seenHash[h] = true
			needHashes = append(needHashes, h)
		}
	}

	if len(needHashes) > 0 {
		cached, err := s.store.CachedThoughtTranslations(r.Context(), uid, cacheLang, needHashes)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		var misses []int
		for _, i := range needIdx {
			h := results[i].Hash
			if tr, ok := cached[h]; ok {
				results[i] = translateThoughtResult{Hash: h, Status: "ok", Text: tr, Cached: true}
			} else {
				misses = append(misses, i)
			}
		}

		if len(misses) > 0 {
			if target.Source == store.AuxSourceOrg {
				uniqueMissChars := 0
				countedHash := map[string]bool{}
				for _, idx := range misses {
					h := results[idx].Hash
					if !countedHash[h] {
						countedHash[h] = true
						uniqueMissChars += utf8.RuneCountInString(strings.TrimSpace(b.Items[idx].Text))
					}
				}
				qSnap, qerr := s.checkAndConsumeOrgAuxQuota(r.Context(), uid, uniqueMissChars)
				if errors.Is(qerr, errAuxRateLimited) {
					s.audit(r, "translate.rate_limited", "aux_llm", map[string]any{"limit_rpm": qSnap.RateLimitRPM})
					writeError(w, http.StatusTooManyRequests, "translate_rate_limited", "translation rate limit exceeded; please try again shortly")
					return
				}
				if errors.Is(qerr, errAuxQuotaExceeded) {
					s.audit(r, "translate.quota_exceeded", "aux_llm", map[string]any{"chars": uniqueMissChars, "limit_chars": qSnap.DailyChars})
					writeError(w, http.StatusTooManyRequests, "translate_quota_exceeded", "daily translation quota has been reached")
					return
				}
				if qerr != nil {
					s.internalError(w, r, qerr)
					return
				}
			}
			sem := s.translateFlight.sem(uid)
			var wg sync.WaitGroup
			for _, idx := range misses {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					txt := strings.TrimSpace(b.Items[i].Text)
					h := results[i].Hash
					flightKey := fmt.Sprintf("%d\x00%s\x00%s", uid, cacheLang, h)
					tr, err := s.translateFlight.do(flightKey, func() (string, error) {
						select {
						case sem <- struct{}{}:
							defer func() { <-sem }()
						case <-r.Context().Done():
							return "", r.Context().Err()
						}
						tctx, cancel := context.WithTimeout(r.Context(), translateUpstreamTime)
						defer cancel()
						out, err := s.callTranslateLLM(tctx, target, targetLang, mode, txt)
						if err != nil {
							return "", err
						}
						_ = s.store.PutThoughtTranslation(context.Background(), uid, h, cacheLang, out)
						return out, nil
					})
					if err != nil {
						results[i] = translateThoughtResult{Hash: h, Status: "error", Error: formatAuxErrorForUser(err)}
					} else {
						results[i] = translateThoughtResult{Hash: h, Status: "ok", Text: tr}
					}
				}(idx)
			}
			wg.Wait()
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":         mode,
		"target_lang":  targetLang,
		"conn_version": target.ConnVersion,
		"results":      results,
	})
}
