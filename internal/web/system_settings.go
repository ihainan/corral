package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

// System setting keys persisted in system_settings (and system_secrets for secret values).
const (
	SettingRecording                   = "recording"
	SettingRecordingDays               = "recording_days"
	SettingRecordingMaxMB              = "recording_max_mb"
	SettingUploadMaxMB                 = "upload_max_mb"
	SettingMaxSessionsPerUser          = "max_sessions_per_user"
	SettingSSHMaxSessions              = "ssh_max_sessions"
	SettingDetachTimeout               = "detach_timeout"
	SettingLoginIdleTimeout            = "login_idle_timeout"
	SettingLoginMaxAge                 = "login_max_age"
	SettingDefaultLanguage             = "default_language"
	SettingCodeServer                  = "code_server"
	SettingCorraldEnabled              = "corrald_enabled"
	SettingAuxLLMBaseURL               = "aux_llm_base_url"
	SettingAuxLLMModel                 = "aux_llm_model"
	SettingAuxLLMAPIKey                = "aux_llm_api_key"
	SettingAuxLLMAllowUser             = "aux_llm_allow_user"
	SettingAuxLLMThoughtDefaultEnabled = "aux_llm_thought_default_enabled"
	SettingAuxLLMThoughtDefaultMode    = "aux_llm_thought_default_mode"
	SettingAuxLLMThoughtDefaultLang    = "aux_llm_thought_default_lang"
	SettingAuxLLMRateLimitRPM          = "aux_llm_rate_limit_rpm"
	SettingAuxLLMDailyChars            = "aux_llm_daily_chars"
	SettingSpeechBaseURL               = "speech_base_url"
	SettingSpeechModel                 = "speech_model"
	SettingSpeechAPIKey                = "speech_api_key"
	SettingSpeechAllowUser             = "speech_allow_user"
	SettingSpeechDailyMinutes          = "speech_daily_minutes"
	SettingWebhookPrefixes             = "webhook_prefixes"
	SettingPersonalAccessTokens        = "personal_access_tokens"
	SettingReplyRefusalNotify          = "reply_refusal_notify"
)

// Setting sources in precedence order: env > db > default.
const (
	SettingSourceEnv     = "env"
	SettingSourceDB      = "db"
	SettingSourceDefault = "default"
)

// Setting lock reasons when a setting cannot be changed via the admin UI.
const (
	SettingLockEnv             = "env"
	SettingLockKeyEnv          = "key_env_override"
	SettingLockRestartRequired = "restart_required"
)

// Validation bounds shared by backend validation and API metadata.
const (
	defaultRecordingDays = 30
	minRecordingDays     = 1
	maxRecordingDays     = 3650

	defaultRecordingMaxMB = 200
	minRecordingMaxMB     = 1
	maxRecordingMaxMB     = 100000

	defaultUploadMaxMB = 100
	minUploadMaxMB     = 1
	maxUploadMaxMB     = 10240

	defaultMaxSessionsPerUser = 20
	minMaxSessionsPerUser     = 1
	maxMaxSessionsPerUser     = 1000

	defaultSSHMaxSessions = 9
	minSSHMaxSessions     = 4
	maxSSHMaxSessions     = 1000

	defaultDetachTimeout = 24 * time.Hour
	minDetachTimeout     = 1 * time.Minute
	maxDetachTimeout     = 30 * 24 * time.Hour

	defaultLoginIdleTimeout = 7 * 24 * time.Hour
	minLoginIdleTimeout     = 5 * time.Minute
	maxLoginIdleTimeout     = 365 * 24 * time.Hour

	defaultLoginMaxAge = 30 * 24 * time.Hour
	minLoginMaxAge     = 5 * time.Minute
	maxLoginMaxAge     = 365 * 24 * time.Hour

	defaultSpeechDailyMinutes = 60
	minSpeechDailyMinutes     = 0
	maxSpeechDailyMinutes     = 1440

	defaultAuxLLMRateLimitRPM = 30
	minAuxLLMRateLimitRPM     = 0
	maxAuxLLMRateLimitRPM     = 600

	defaultAuxLLMDailyChars = 500000
	minAuxLLMDailyChars     = 0
	maxAuxLLMDailyChars     = 50000000
)

type settingSpec struct {
	Key     string
	Env     string
	Group   string
	Type    string // "bool", "int", "duration", "enum", "string", "secret"
	Unit    string // optional display unit ("days", "mb", "sessions")
	Min     *int64
	Max     *int64
	Options []string
}

func i64p(v int64) *int64 { return &v }

var systemSettingSpecs = []settingSpec{
	{Key: SettingAuxLLMBaseURL, Env: "CORRAL_AUX_LLM_BASE_URL", Group: "aux_llm", Type: "string"},
	{Key: SettingAuxLLMModel, Env: "CORRAL_AUX_LLM_MODEL", Group: "aux_llm", Type: "string"},
	{Key: SettingAuxLLMAPIKey, Env: "CORRAL_AUX_LLM_API_KEY", Group: "aux_llm", Type: "secret"},
	{Key: SettingAuxLLMAllowUser, Env: "CORRAL_AUX_LLM_ALLOW_USER", Group: "aux_llm", Type: "bool"},
	{Key: SettingAuxLLMThoughtDefaultEnabled, Env: "CORRAL_AUX_LLM_THOUGHT_DEFAULT_ENABLED", Group: "aux_llm", Type: "bool"},
	{Key: SettingAuxLLMThoughtDefaultMode, Env: "CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE", Group: "aux_llm", Type: "enum", Options: []string{"translate", "summarize"}},
	{Key: SettingAuxLLMThoughtDefaultLang, Env: "CORRAL_AUX_LLM_THOUGHT_DEFAULT_LANG", Group: "aux_llm", Type: "enum", Options: []string{"zh-CN", "zh-TW", "en", "ja", "ko", "fr", "de", "es"}},
	{Key: SettingAuxLLMRateLimitRPM, Env: "CORRAL_AUX_LLM_RATE_LIMIT_RPM", Group: "aux_llm", Type: "int", Unit: "rpm", Min: i64p(minAuxLLMRateLimitRPM), Max: i64p(maxAuxLLMRateLimitRPM)},
	{Key: SettingAuxLLMDailyChars, Env: "CORRAL_AUX_LLM_DAILY_CHARS", Group: "aux_llm", Type: "int", Unit: "chars", Min: i64p(minAuxLLMDailyChars), Max: i64p(maxAuxLLMDailyChars)},
	{Key: SettingSpeechBaseURL, Env: "CORRAL_SPEECH_BASE_URL", Group: "speech", Type: "string"},
	{Key: SettingSpeechModel, Env: "CORRAL_SPEECH_MODEL", Group: "speech", Type: "string"},
	{Key: SettingSpeechAPIKey, Env: "CORRAL_SPEECH_API_KEY", Group: "speech", Type: "secret"},
	{Key: SettingSpeechAllowUser, Env: "CORRAL_SPEECH_ALLOW_USER", Group: "speech", Type: "bool"},
	{Key: SettingSpeechDailyMinutes, Env: "CORRAL_SPEECH_DAILY_MINUTES", Group: "speech", Type: "int", Unit: "minutes", Min: i64p(minSpeechDailyMinutes), Max: i64p(maxSpeechDailyMinutes)},
	{Key: SettingRecording, Env: "CORRAL_RECORDING", Group: "recording", Type: "bool"},
	{Key: SettingRecordingDays, Env: "CORRAL_RECORDING_DAYS", Group: "recording", Type: "int", Unit: "days", Min: i64p(minRecordingDays), Max: i64p(maxRecordingDays)},
	{Key: SettingRecordingMaxMB, Env: "CORRAL_RECORDING_MAX_MB", Group: "recording", Type: "int", Unit: "mb", Min: i64p(minRecordingMaxMB), Max: i64p(maxRecordingMaxMB)},
	{Key: SettingUploadMaxMB, Env: "CORRAL_UPLOAD_MAX_MB", Group: "files", Type: "int", Unit: "mb", Min: i64p(minUploadMaxMB), Max: i64p(maxUploadMaxMB)},
	{Key: SettingMaxSessionsPerUser, Env: "CORRAL_MAX_SESSIONS_PER_USER", Group: "sessions", Type: "int", Unit: "sessions", Min: i64p(minMaxSessionsPerUser), Max: i64p(maxMaxSessionsPerUser)},
	{Key: SettingSSHMaxSessions, Env: "CORRAL_SSH_MAX_SESSIONS", Group: "sessions", Type: "int", Unit: "sessions", Min: i64p(minSSHMaxSessions), Max: i64p(maxSSHMaxSessions)},
	{Key: SettingDetachTimeout, Env: "CORRAL_DETACH_TIMEOUT", Group: "sessions", Type: "duration", Min: i64p(int64(minDetachTimeout.Seconds())), Max: i64p(int64(maxDetachTimeout.Seconds()))},
	{Key: SettingLoginIdleTimeout, Env: "CORRAL_LOGIN_IDLE_TIMEOUT", Group: "auth", Type: "duration", Min: i64p(int64(minLoginIdleTimeout.Seconds())), Max: i64p(int64(maxLoginIdleTimeout.Seconds()))},
	{Key: SettingLoginMaxAge, Env: "CORRAL_LOGIN_MAX_AGE", Group: "auth", Type: "duration", Min: i64p(int64(minLoginMaxAge.Seconds())), Max: i64p(int64(maxLoginMaxAge.Seconds()))},
	{Key: SettingPersonalAccessTokens, Env: "", Group: "auth", Type: "bool"},
	{Key: SettingDefaultLanguage, Env: "CORRAL_DEFAULT_LANGUAGE", Group: "general", Type: "enum", Options: []string{"", "zh-CN", "en"}},
	{Key: SettingCodeServer, Env: "CORRAL_CODE_SERVER", Group: "features", Type: "bool"},
	{Key: SettingCorraldEnabled, Env: "CORRAL_CORRALD_DISABLED", Group: "features", Type: "bool"},
	{Key: SettingWebhookPrefixes, Env: "CORRAL_WEBHOOK_PREFIXES", Group: "features", Type: "string"},
	{Key: SettingReplyRefusalNotify, Env: "", Group: "features", Type: "bool"},
}

var systemSettingSpecByKey = func() map[string]settingSpec {
	m := make(map[string]settingSpec, len(systemSettingSpecs))
	for _, sp := range systemSettingSpecs {
		m[sp.Key] = sp
	}
	return m
}()

type settingError struct {
	Status  int
	Code    string
	Message string
	Field   string
	Env     string
}

func (e *settingError) Error() string { return e.Message }

// orgAuxLLMSnapshot is an immutable, atomically published view of the
// organization auxiliary model connection. All callers read a single snapshot
// so BaseURL, Model, APIKey, AllowUser, and Version are always from the same
// committed configuration generation.
type orgAuxLLMSnapshot struct {
	Configured     bool
	BaseURL        string
	Model          string
	APIKey         string
	KeySet         bool
	KeyHint        string
	KeyFingerprint string
	DecryptErr     error
	AllowUser      bool
	RateLimitRPM   int
	DailyChars     int
	Version        uint64
	ConfigTag      string // opaque 16-hex version tag safe to send to clients
}

// orgSpeechSnapshot is an immutable, atomically published view of the
// organization speech-to-text configuration.
type orgSpeechSnapshot struct {
	Configured   bool
	BaseURL      string
	Model        string
	APIKey       string
	KeySet       bool
	KeyHint      string
	DecryptErr   error
	AllowUser    bool
	DailyMinutes int
	Version      uint64
}

type resolvedSettings struct {
	recording                   bool
	recordingDays               int
	recordingMaxBytes           int64
	uploadMaxBytes              int64
	maxSessionsPerUser          int
	sshMaxSessions              int
	detachTimeout               time.Duration
	loginIdleTimeout            time.Duration
	loginMaxAge                 time.Duration
	defaultLanguage             string
	codeServer                  bool
	corraldEnabled              bool
	auxOrg                      orgAuxLLMSnapshot
	auxLLMThoughtDefaultEnabled bool
	auxLLMThoughtDefaultMode    string
	auxLLMThoughtDefaultLang    string
	speechOrg                   orgSpeechSnapshot
	webhookPrefixes             string
	webhookPrefixesManaged      bool
	personalAccessTokens        bool
	replyRefusalNotify          bool
}

// systemSettings caches effective runtime settings with precedence:
// environment variable > database (system_settings) > default.
// writeMu serializes DB writes, DB reads, cache publication, and runtime apply
// so concurrent updates can never leave DB, cache, and live state inconsistent.
type systemSettings struct {
	cfg   *config.Config
	store *store.Store
	vault *vault.Vault

	writeMu          sync.Mutex
	mu               sync.RWMutex
	rows             map[string]*store.SystemSettingRow
	secrets          map[string]*store.SystemSecretRow
	auxOrgVersion    uint64
	speechOrgVersion uint64
	resolved         resolvedSettings
	onApply          func(ctx context.Context, prev, next resolvedSettings, syncSSHMax bool)
	beforeWrite      func() // optional test hook invoked after validation and before DB write
	afterCommit      func() // optional test hook invoked after DB commit and before cache reload
}

func newSystemSettings(cfg *config.Config, st *store.Store, v *vault.Vault) *systemSettings {
	ss := &systemSettings{
		cfg:              cfg,
		store:            st,
		vault:            v,
		rows:             map[string]*store.SystemSettingRow{},
		secrets:          map[string]*store.SystemSecretRow{},
		auxOrgVersion:    1,
		speechOrgVersion: 1,
	}
	ss.resolved = ss.compute(ss.rows, ss.secrets, ss.auxOrgVersion, ss.speechOrgVersion)
	_ = ss.Reload(context.Background())
	return ss
}

// Reload refreshes the in-memory cache from SQLite. On query error it preserves
// the previous cache intact and returns the error.
func (ss *systemSettings) Reload(ctx context.Context) error {
	ss.writeMu.Lock()
	defer ss.writeMu.Unlock()
	return ss.reloadLocked(ctx)
}

func (ss *systemSettings) reloadLocked(ctx context.Context) error {
	rows := map[string]*store.SystemSettingRow{}
	secrets := map[string]*store.SystemSecretRow{}
	if ss.store != nil {
		list, secs, err := ss.store.ListSystemSettingsAndSecrets(ctx)
		if err != nil {
			return err
		}
		for _, r := range list {
			rows[r.Key] = r
		}
		secrets = secs
		// Compatibility fallback for tests or upgrades that populated legacy app_settings directly.
		if _, has := rows[SettingCorraldEnabled]; !has {
			v, ok, err := ss.store.AppSetting(ctx, corraldPolicySettingKey)
			if err != nil {
				return err
			}
			if ok {
				val := "true"
				if v == "disabled" {
					val = "false"
				}
				rows[SettingCorraldEnabled] = &store.SystemSettingRow{Key: SettingCorraldEnabled, Value: val}
			}
		}
	}
	prevOrg := ss.resolved.auxOrg
	prevSpeech := ss.resolved.speechOrg
	nextAuxVer := ss.auxOrgVersion
	if nextAuxVer == 0 {
		nextAuxVer = 1
	}
	nextSpeechVer := ss.speechOrgVersion
	if nextSpeechVer == 0 {
		nextSpeechVer = 1
	}
	candidate := ss.compute(rows, secrets, nextAuxVer, nextSpeechVer)
	changed := false
	if prevOrg.BaseURL != candidate.auxOrg.BaseURL ||
		prevOrg.Model != candidate.auxOrg.Model ||
		prevOrg.KeySet != candidate.auxOrg.KeySet ||
		prevOrg.APIKey != candidate.auxOrg.APIKey ||
		prevOrg.AllowUser != candidate.auxOrg.AllowUser ||
		prevOrg.RateLimitRPM != candidate.auxOrg.RateLimitRPM ||
		prevOrg.DailyChars != candidate.auxOrg.DailyChars ||
		(prevOrg.DecryptErr == nil) != (candidate.auxOrg.DecryptErr == nil) {
		nextAuxVer++
		changed = true
	}
	if prevSpeech.BaseURL != candidate.speechOrg.BaseURL ||
		prevSpeech.Model != candidate.speechOrg.Model ||
		prevSpeech.KeySet != candidate.speechOrg.KeySet ||
		prevSpeech.APIKey != candidate.speechOrg.APIKey ||
		prevSpeech.AllowUser != candidate.speechOrg.AllowUser ||
		prevSpeech.DailyMinutes != candidate.speechOrg.DailyMinutes ||
		(prevSpeech.DecryptErr == nil) != (candidate.speechOrg.DecryptErr == nil) {
		nextSpeechVer++
		changed = true
	}
	if changed {
		candidate = ss.compute(rows, secrets, nextAuxVer, nextSpeechVer)
	}
	ss.auxOrgVersion = nextAuxVer
	ss.speechOrgVersion = nextSpeechVer
	ss.mu.Lock()
	ss.rows = rows
	ss.secrets = secrets
	ss.resolved = candidate
	ss.mu.Unlock()
	return nil
}

func (ss *systemSettings) hasExplicitSSHMaxSessions() bool {
	if ss.cfg != nil && (ss.cfg.IsEnvSet("CORRAL_SSH_MAX_SESSIONS") || ss.cfg.SSHMaxSessions > 0) {
		return true
	}
	ss.mu.RLock()
	_, hasDB := ss.rows[SettingSSHMaxSessions]
	ss.mu.RUnlock()
	return hasDB
}

func auxKeyFingerprint(apiKey string) string {
	if apiKey == "" {
		return "none"
	}
	sum := sha256.Sum256([]byte("corral-aux-key-fp:" + apiKey))
	return hex.EncodeToString(sum[:8])
}

func auxOrgConfigTag(baseURL, model, keyFP string, ver uint64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("org|%d|%s|%s|%s", ver, baseURL, model, keyFP)))
	return hex.EncodeToString(sum[:8])
}

func (ss *systemSettings) compute(rows map[string]*store.SystemSettingRow, secrets map[string]*store.SystemSecretRow, auxOrgVersion, speechOrgVersion uint64) resolvedSettings {
	auxKeyRow := secrets[store.SystemSecretAuxLLMAPIKey]
	speechKeyRow := secrets[store.SystemSecretSpeechAPIKey]

	org := orgAuxLLMSnapshot{
		BaseURL:      ss.baseAuxLLMBaseURL(),
		Model:        ss.baseAuxLLMModel(),
		KeySet:       ss.baseAuxLLMAPIKeySet(),
		KeyHint:      ss.baseAuxLLMAPIKeyHint(),
		AllowUser:    ss.baseAuxLLMAllowUser(),
		RateLimitRPM: ss.baseAuxLLMRateLimitRPM(),
		DailyChars:   ss.baseAuxLLMDailyChars(),
		Version:      auxOrgVersion,
	}
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_AUX_LLM_API_KEY") {
		org.APIKey = ss.cfg.AuxLLMAPIKey
	}

	speechOrg := orgSpeechSnapshot{
		BaseURL:      ss.baseSpeechBaseURL(),
		Model:        ss.baseSpeechModel(),
		KeySet:       ss.baseSpeechAPIKeySet(),
		KeyHint:      ss.baseSpeechAPIKeyHint(),
		AllowUser:    ss.baseSpeechAllowUser(),
		DailyMinutes: ss.baseSpeechDailyMinutes(),
		Version:      speechOrgVersion,
	}
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_SPEECH_API_KEY") {
		speechOrg.APIKey = ss.cfg.SpeechAPIKey
	}

	res := resolvedSettings{
		recording:                   ss.baseRecording(),
		recordingDays:               ss.baseRecordingDays(),
		recordingMaxBytes:           ss.baseRecordingMaxBytes(),
		uploadMaxBytes:              ss.baseUploadMaxBytes(),
		maxSessionsPerUser:          ss.baseMaxSessionsPerUser(),
		sshMaxSessions:              ss.baseSSHMaxSessions(),
		detachTimeout:               ss.baseDetachTimeout(),
		loginIdleTimeout:            ss.baseLoginIdleTimeout(),
		loginMaxAge:                 ss.baseLoginMaxAge(),
		defaultLanguage:             ss.baseDefaultLanguage(),
		codeServer:                  ss.baseCodeServer(),
		corraldEnabled:              ss.baseCorraldEnabled(),
		auxOrg:                      org,
		auxLLMThoughtDefaultEnabled: ss.baseAuxLLMThoughtDefaultEnabled(),
		auxLLMThoughtDefaultMode:    ss.baseAuxLLMThoughtDefaultMode(),
		auxLLMThoughtDefaultLang:    ss.baseAuxLLMThoughtDefaultLang(),
		speechOrg:                   speechOrg,
		webhookPrefixes:             ss.baseWebhookPrefixes(),
		webhookPrefixesManaged:      ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_WEBHOOK_PREFIXES"),
		personalAccessTokens:        true,
		replyRefusalNotify:          true,
	}

	// Apply database overrides only when not locked by environment or prerequisite.
	if !ss.isLocked(SettingRecording) {
		if r := rows[SettingRecording]; r != nil {
			if b, err := strconv.ParseBool(r.Value); err == nil {
				res.recording = b
			}
		}
	}
	if !ss.isLocked(SettingRecordingDays) {
		if r := rows[SettingRecordingDays]; r != nil {
			if n, err := strconv.Atoi(r.Value); err == nil && n >= minRecordingDays && n <= maxRecordingDays {
				res.recordingDays = n
			}
		}
	}
	if !ss.isLocked(SettingRecordingMaxMB) {
		if r := rows[SettingRecordingMaxMB]; r != nil {
			if n, err := strconv.Atoi(r.Value); err == nil && n >= minRecordingMaxMB && n <= maxRecordingMaxMB {
				res.recordingMaxBytes = int64(n) << 20
			}
		}
	}
	if !ss.isLocked(SettingUploadMaxMB) {
		if r := rows[SettingUploadMaxMB]; r != nil {
			if n, err := strconv.Atoi(r.Value); err == nil && n >= minUploadMaxMB && n <= maxUploadMaxMB {
				res.uploadMaxBytes = int64(n) << 20
			}
		}
	}
	if !ss.isLocked(SettingMaxSessionsPerUser) {
		if r := rows[SettingMaxSessionsPerUser]; r != nil {
			if n, err := strconv.Atoi(r.Value); err == nil && n >= minMaxSessionsPerUser && n <= maxMaxSessionsPerUser {
				res.maxSessionsPerUser = n
			}
		}
	}
	if !ss.isLocked(SettingSSHMaxSessions) {
		if r := rows[SettingSSHMaxSessions]; r != nil {
			if n, err := strconv.Atoi(r.Value); err == nil && n >= minSSHMaxSessions && n <= maxSSHMaxSessions {
				res.sshMaxSessions = n
			}
		}
	}
	if !ss.isLocked(SettingDetachTimeout) {
		if r := rows[SettingDetachTimeout]; r != nil {
			if d, err := parseSettingDuration(r.Value); err == nil && d >= minDetachTimeout && d <= maxDetachTimeout {
				res.detachTimeout = d
			}
		}
	}
	if !ss.isLocked(SettingLoginIdleTimeout) {
		if r := rows[SettingLoginIdleTimeout]; r != nil {
			if d, err := parseSettingDuration(r.Value); err == nil && d >= minLoginIdleTimeout && d <= maxLoginIdleTimeout {
				res.loginIdleTimeout = d
			}
		}
	}
	if !ss.isLocked(SettingLoginMaxAge) {
		if r := rows[SettingLoginMaxAge]; r != nil {
			if d, err := parseSettingDuration(r.Value); err == nil && d >= minLoginMaxAge && d <= maxLoginMaxAge {
				res.loginMaxAge = d
			}
		}
	}
	if !ss.isLocked(SettingPersonalAccessTokens) {
		if r := rows[SettingPersonalAccessTokens]; r != nil {
			if b, err := strconv.ParseBool(r.Value); err == nil {
				res.personalAccessTokens = b
			}
		}
	}
	if !ss.isLocked(SettingReplyRefusalNotify) {
		if r := rows[SettingReplyRefusalNotify]; r != nil {
			if b, err := strconv.ParseBool(r.Value); err == nil {
				res.replyRefusalNotify = b
			}
		}
	}
	if !ss.isLocked(SettingDefaultLanguage) {
		if r := rows[SettingDefaultLanguage]; r != nil {
			if isValidLanguage(r.Value) {
				res.defaultLanguage = r.Value
			}
		}
	}
	if !ss.isLocked(SettingCodeServer) {
		if r := rows[SettingCodeServer]; r != nil {
			if b, err := strconv.ParseBool(r.Value); err == nil {
				res.codeServer = b
			}
		}
	}
	if !ss.isLocked(SettingCorraldEnabled) {
		if r := rows[SettingCorraldEnabled]; r != nil {
			if b, err := strconv.ParseBool(r.Value); err == nil {
				res.corraldEnabled = b
			}
		}
	}
	if !ss.isLocked(SettingAuxLLMBaseURL) {
		if r := rows[SettingAuxLLMBaseURL]; r != nil {
			if s := strings.TrimSpace(r.Value); s == "" {
				res.auxOrg.BaseURL = ""
			} else if u, err := normalizeTranslateBaseURL(s); err == nil {
				res.auxOrg.BaseURL = u
			}
		}
	}
	if !ss.isLocked(SettingAuxLLMModel) {
		if r := rows[SettingAuxLLMModel]; r != nil {
			if m := strings.TrimSpace(r.Value); len(m) <= translateMaxModelLen {
				res.auxOrg.Model = m
			}
		}
	}
	if !ss.isLocked(SettingAuxLLMAPIKey) {
		if auxKeyRow != nil && len(auxKeyRow.Ciphertext) > 0 {
			res.auxOrg.KeySet = true
			res.auxOrg.KeyHint = auxKeyRow.Hint
			if ss.vault == nil {
				res.auxOrg.DecryptErr = errors.New("vault is not initialized")
			} else {
				plain, err := ss.vault.Open(vault.Sealed{
					Ciphertext: auxKeyRow.Ciphertext,
					WrappedKey: auxKeyRow.WrappedKey,
					KeyID:      auxKeyRow.KeyID,
				}, auxLLMKeyAAD())
				if err != nil {
					res.auxOrg.DecryptErr = err
				} else {
					res.auxOrg.APIKey = string(plain)
				}
			}
		} else {
			res.auxOrg.KeySet = false
			res.auxOrg.KeyHint = ""
			res.auxOrg.APIKey = ""
			res.auxOrg.DecryptErr = nil
		}
	}
	if !ss.isLocked(SettingAuxLLMAllowUser) {
		if r := rows[SettingAuxLLMAllowUser]; r != nil {
			if b, err := strconv.ParseBool(r.Value); err == nil {
				res.auxOrg.AllowUser = b
			}
		}
	}
	if !ss.isLocked(SettingAuxLLMRateLimitRPM) {
		if r := rows[SettingAuxLLMRateLimitRPM]; r != nil {
			if n, err := strconv.Atoi(r.Value); err == nil && n >= minAuxLLMRateLimitRPM && n <= maxAuxLLMRateLimitRPM {
				res.auxOrg.RateLimitRPM = n
			}
		}
	}
	if !ss.isLocked(SettingAuxLLMDailyChars) {
		if r := rows[SettingAuxLLMDailyChars]; r != nil {
			if n, err := strconv.Atoi(r.Value); err == nil && n >= minAuxLLMDailyChars && n <= maxAuxLLMDailyChars {
				res.auxOrg.DailyChars = n
			}
		}
	}
	res.auxOrg.Configured = res.auxOrg.BaseURL != "" && res.auxOrg.Model != ""
	res.auxOrg.KeyFingerprint = auxKeyFingerprint(res.auxOrg.APIKey)
	res.auxOrg.ConfigTag = auxOrgConfigTag(res.auxOrg.BaseURL, res.auxOrg.Model, res.auxOrg.KeyFingerprint, res.auxOrg.Version)
	if !ss.isLocked(SettingAuxLLMThoughtDefaultEnabled) {
		if r := rows[SettingAuxLLMThoughtDefaultEnabled]; r != nil {
			if b, err := strconv.ParseBool(r.Value); err == nil {
				res.auxLLMThoughtDefaultEnabled = b
			}
		}
	}
	if !ss.isLocked(SettingAuxLLMThoughtDefaultMode) {
		if r := rows[SettingAuxLLMThoughtDefaultMode]; r != nil {
			if m, ok := normalizeTranslateMode(r.Value); ok {
				res.auxLLMThoughtDefaultMode = m
			}
		}
	}
	if !ss.isLocked(SettingAuxLLMThoughtDefaultLang) {
		if r := rows[SettingAuxLLMThoughtDefaultLang]; r != nil {
			lang := strings.TrimSpace(r.Value)
			if _, ok := translateLangNames[lang]; ok {
				res.auxLLMThoughtDefaultLang = lang
			}
		}
	}
	if !ss.isLocked(SettingSpeechBaseURL) {
		if r := rows[SettingSpeechBaseURL]; r != nil {
			if s := strings.TrimSpace(r.Value); s == "" {
				res.speechOrg.BaseURL = ""
			} else if u, err := normalizeTranslateBaseURL(s); err == nil {
				res.speechOrg.BaseURL = u
			}
		}
	}
	if !ss.isLocked(SettingSpeechModel) {
		if r := rows[SettingSpeechModel]; r != nil {
			if m := strings.TrimSpace(r.Value); len(m) <= translateMaxModelLen {
				res.speechOrg.Model = m
			}
		}
	}
	if !ss.isLocked(SettingSpeechAPIKey) {
		if speechKeyRow != nil && len(speechKeyRow.Ciphertext) > 0 {
			res.speechOrg.KeySet = true
			res.speechOrg.KeyHint = speechKeyRow.Hint
			if ss.vault == nil {
				res.speechOrg.DecryptErr = errors.New("vault is not initialized")
			} else {
				plain, err := ss.vault.Open(vault.Sealed{
					Ciphertext: speechKeyRow.Ciphertext,
					WrappedKey: speechKeyRow.WrappedKey,
					KeyID:      speechKeyRow.KeyID,
				}, speechOrgKeyAAD())
				if err != nil {
					res.speechOrg.DecryptErr = err
				} else {
					res.speechOrg.APIKey = string(plain)
				}
			}
		} else {
			res.speechOrg.KeySet = false
			res.speechOrg.KeyHint = ""
			res.speechOrg.APIKey = ""
			res.speechOrg.DecryptErr = nil
		}
	}
	if !ss.isLocked(SettingSpeechAllowUser) {
		if r := rows[SettingSpeechAllowUser]; r != nil {
			if b, err := strconv.ParseBool(r.Value); err == nil {
				res.speechOrg.AllowUser = b
			}
		}
	}
	if !ss.isLocked(SettingSpeechDailyMinutes) {
		if r := rows[SettingSpeechDailyMinutes]; r != nil {
			if n, err := strconv.Atoi(r.Value); err == nil && n >= minSpeechDailyMinutes && n <= maxSpeechDailyMinutes {
				res.speechOrg.DailyMinutes = n
			}
		}
	}
	if !ss.isLocked(SettingWebhookPrefixes) {
		if r := rows[SettingWebhookPrefixes]; r != nil {
			res.webhookPrefixesManaged = true
			if _, canonical, err := parseWebhookPrefixList(r.Value); err == nil {
				res.webhookPrefixes = canonical
			}
		}
	}
	res.speechOrg.Configured = res.speechOrg.BaseURL != "" && res.speechOrg.Model != ""
	return res
}

func (ss *systemSettings) lockReason(key string) string {
	sp, ok := systemSettingSpecByKey[key]
	if !ok {
		return ""
	}
	if sp.Env != "" && ss.cfg != nil && ss.cfg.IsEnvSet(sp.Env) {
		return SettingLockEnv
	}
	if key == SettingCodeServer {
		if ss.cfg == nil || ss.cfg.ForwardDomain == "" || len(ss.cfg.CodeServerSHA256) == 0 {
			return SettingLockRestartRequired
		}
	}
	return ""
}

func (ss *systemSettings) isLocked(key string) bool {
	return ss.lockReason(key) != ""
}

func (ss *systemSettings) baseRecording() bool {
	if ss.cfg != nil {
		return ss.cfg.Recording
	}
	return false
}

func (ss *systemSettings) baseRecordingDays() int {
	if ss.cfg != nil && ss.cfg.RecordingDays > 0 {
		return ss.cfg.RecordingDays
	}
	return defaultRecordingDays
}

func (ss *systemSettings) baseRecordingMaxBytes() int64 {
	if ss.cfg != nil && ss.cfg.RecordingMaxBytes > 0 {
		return ss.cfg.RecordingMaxBytes
	}
	return defaultRecordingMaxMB << 20
}

func (ss *systemSettings) baseUploadMaxBytes() int64 {
	if ss.cfg != nil && ss.cfg.UploadMaxBytes > 0 {
		return ss.cfg.UploadMaxBytes
	}
	return defaultUploadMaxMB << 20
}

func (ss *systemSettings) baseMaxSessionsPerUser() int {
	if ss.cfg != nil && ss.cfg.MaxSessionsPerUser > 0 {
		return ss.cfg.MaxSessionsPerUser
	}
	return defaultMaxSessionsPerUser
}

func (ss *systemSettings) baseSSHMaxSessions() int {
	if ss.cfg != nil && ss.cfg.SSHMaxSessions > 0 {
		return ss.cfg.SSHMaxSessions
	}
	return defaultSSHMaxSessions
}

func (ss *systemSettings) baseDetachTimeout() time.Duration {
	if ss.cfg != nil && ss.cfg.DetachTimeout > 0 {
		return ss.cfg.DetachTimeout
	}
	return defaultDetachTimeout
}

func (ss *systemSettings) baseLoginIdleTimeout() time.Duration {
	if ss.cfg != nil && ss.cfg.LoginIdleTimeout > 0 {
		return ss.cfg.LoginIdleTimeout
	}
	return defaultLoginIdleTimeout
}

func (ss *systemSettings) baseLoginMaxAge() time.Duration {
	if ss.cfg != nil && ss.cfg.LoginAbsoluteLimit > 0 {
		return ss.cfg.LoginAbsoluteLimit
	}
	return defaultLoginMaxAge
}

func (ss *systemSettings) baseDefaultLanguage() string {
	if ss.cfg != nil {
		return ss.cfg.DefaultLanguage
	}
	return ""
}

func (ss *systemSettings) baseCodeServer() bool {
	if ss.cfg != nil {
		return ss.cfg.CodeServer
	}
	return false
}

func (ss *systemSettings) baseCorraldEnabled() bool {
	if ss.cfg != nil {
		return !ss.cfg.CorraldAdminDisabled
	}
	return true
}

func (ss *systemSettings) baseAuxLLMBaseURL() string {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_AUX_LLM_BASE_URL") {
		return ss.cfg.AuxLLMBaseURL
	}
	return ""
}

func (ss *systemSettings) baseAuxLLMModel() string {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_AUX_LLM_MODEL") {
		return ss.cfg.AuxLLMModel
	}
	return ""
}

func (ss *systemSettings) baseAuxLLMAPIKeySet() bool {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_AUX_LLM_API_KEY") {
		return ss.cfg.AuxLLMAPIKey != ""
	}
	return false
}

func (ss *systemSettings) baseAuxLLMAPIKeyHint() string {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_AUX_LLM_API_KEY") {
		return secretHint(ss.cfg.AuxLLMAPIKey)
	}
	return ""
}

func (ss *systemSettings) baseAuxLLMAllowUser() bool {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_AUX_LLM_ALLOW_USER") {
		return ss.cfg.AuxLLMAllowUser
	}
	return true
}

func (ss *systemSettings) baseAuxLLMThoughtDefaultEnabled() bool {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_AUX_LLM_THOUGHT_DEFAULT_ENABLED") {
		return ss.cfg.AuxLLMThoughtDefaultEnabled
	}
	return false
}

func (ss *systemSettings) baseAuxLLMThoughtDefaultMode() string {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE") {
		if m, ok := normalizeTranslateMode(ss.cfg.AuxLLMThoughtDefaultMode); ok {
			return m
		}
	}
	return store.DefaultTranslateMode
}

func (ss *systemSettings) baseAuxLLMThoughtDefaultLang() string {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_AUX_LLM_THOUGHT_DEFAULT_LANG") {
		if _, ok := translateLangNames[ss.cfg.AuxLLMThoughtDefaultLang]; ok {
			return ss.cfg.AuxLLMThoughtDefaultLang
		}
	}
	return store.DefaultTranslateLang
}

func (ss *systemSettings) baseAuxLLMRateLimitRPM() int {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_AUX_LLM_RATE_LIMIT_RPM") {
		return ss.cfg.AuxLLMRateLimitRPM
	}
	return defaultAuxLLMRateLimitRPM
}

func (ss *systemSettings) baseAuxLLMDailyChars() int {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_AUX_LLM_DAILY_CHARS") {
		return ss.cfg.AuxLLMDailyChars
	}
	return defaultAuxLLMDailyChars
}

func (ss *systemSettings) baseSpeechBaseURL() string {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_SPEECH_BASE_URL") {
		return ss.cfg.SpeechBaseURL
	}
	return ""
}

func (ss *systemSettings) baseSpeechModel() string {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_SPEECH_MODEL") {
		return ss.cfg.SpeechModel
	}
	return ""
}

func (ss *systemSettings) baseSpeechAPIKeySet() bool {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_SPEECH_API_KEY") {
		return ss.cfg.SpeechAPIKey != ""
	}
	return false
}

func (ss *systemSettings) baseSpeechAPIKeyHint() string {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_SPEECH_API_KEY") {
		return secretHint(ss.cfg.SpeechAPIKey)
	}
	return ""
}

func (ss *systemSettings) baseSpeechAllowUser() bool {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_SPEECH_ALLOW_USER") {
		return ss.cfg.SpeechAllowUser
	}
	return true
}

func (ss *systemSettings) baseSpeechDailyMinutes() int {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_SPEECH_DAILY_MINUTES") {
		return ss.cfg.SpeechDailyMinutes
	}
	return defaultSpeechDailyMinutes
}

func (ss *systemSettings) baseWebhookPrefixes() string {
	if ss.cfg != nil && ss.cfg.IsEnvSet("CORRAL_WEBHOOK_PREFIXES") {
		if _, canonical, err := parseWebhookPrefixList(strings.Join(ss.cfg.WebhookPrefixes, "\n")); err == nil {
			return canonical
		}
	}
	return ""
}

func secretNameForSetting(key string) string {
	switch key {
	case SettingAuxLLMAPIKey:
		return store.SystemSecretAuxLLMAPIKey
	case SettingSpeechAPIKey:
		return store.SystemSecretSpeechAPIKey
	default:
		return ""
	}
}

func speechOrgKeyAAD() []byte {
	return (store.SealedSecret{
		Table: store.SealedKindSystemSecret,
		Name:  store.SystemSecretSpeechAPIKey,
	}).AAD()
}

func systemSecretAAD(secretName string) []byte {
	return (store.SealedSecret{
		Table: store.SealedKindSystemSecret,
		Name:  secretName,
	}).AAD()
}

func secretHint(raw string) string {
	if len(raw) < 8 {
		return ""
	}
	tail := raw[len(raw)-4:]
	for i := 0; i < len(tail); i++ {
		if tail[i] < 0x21 || tail[i] > 0x7e {
			return ""
		}
	}
	return tail
}

func auxLLMKeyAAD() []byte {
	return (store.SealedSecret{
		Table: store.SealedKindSystemSecret,
		Name:  store.SystemSecretAuxLLMAPIKey,
	}).AAD()
}

// Thread-safe cached getters used across the server.

func (ss *systemSettings) Recording() bool {
	ss.mu.RLock()
	v := ss.resolved.recording
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) RecordingDays() int {
	ss.mu.RLock()
	v := ss.resolved.recordingDays
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) RecordingMaxBytes() int64 {
	ss.mu.RLock()
	v := ss.resolved.recordingMaxBytes
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) UploadMaxBytes() int64 {
	ss.mu.RLock()
	v := ss.resolved.uploadMaxBytes
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) MaxSessionsPerUser() int {
	ss.mu.RLock()
	v := ss.resolved.maxSessionsPerUser
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) SSHMaxSessions() int {
	ss.mu.RLock()
	v := ss.resolved.sshMaxSessions
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) DetachTimeout() time.Duration {
	ss.mu.RLock()
	v := ss.resolved.detachTimeout
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) LoginIdleTimeout() time.Duration {
	ss.mu.RLock()
	v := ss.resolved.loginIdleTimeout
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) LoginMaxAge() time.Duration {
	ss.mu.RLock()
	v := ss.resolved.loginMaxAge
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) DefaultLanguage() string {
	ss.mu.RLock()
	v := ss.resolved.defaultLanguage
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) CodeServer() bool {
	ss.mu.RLock()
	v := ss.resolved.codeServer
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) CorraldEnabled() bool {
	ss.mu.RLock()
	v := ss.resolved.corraldEnabled
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) PersonalAccessTokens() bool {
	ss.mu.RLock()
	v := ss.resolved.personalAccessTokens
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) ReplyRefusalNotify() bool {
	if ss == nil {
		return true
	}
	ss.mu.RLock()
	v := ss.resolved.replyRefusalNotify
	ss.mu.RUnlock()
	return v
}

// AuxOrgSnapshot returns a single immutable snapshot of the organization
// auxiliary model configuration (BaseURL, Model, APIKey, AllowUser, Version).
func (ss *systemSettings) AuxOrgSnapshot() orgAuxLLMSnapshot {
	ss.mu.RLock()
	v := ss.resolved.auxOrg
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) AuxLLMBaseURL() string {
	return ss.AuxOrgSnapshot().BaseURL
}

func (ss *systemSettings) AuxLLMModel() string {
	return ss.AuxOrgSnapshot().Model
}

func (ss *systemSettings) AuxLLMOrgConfigured() bool {
	return ss.AuxOrgSnapshot().Configured
}

func (ss *systemSettings) AuxLLMAllowUser() bool {
	return ss.AuxOrgSnapshot().AllowUser
}

func (ss *systemSettings) AuxLLMThoughtDefaultEnabled() bool {
	ss.mu.RLock()
	v := ss.resolved.auxLLMThoughtDefaultEnabled
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) AuxLLMThoughtDefaultMode() string {
	ss.mu.RLock()
	v := ss.resolved.auxLLMThoughtDefaultMode
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) AuxLLMThoughtDefaultLang() string {
	ss.mu.RLock()
	v := ss.resolved.auxLLMThoughtDefaultLang
	ss.mu.RUnlock()
	return v
}

// SpeechOrgSnapshot returns a single immutable snapshot of the organization
// speech-to-text configuration.
func (ss *systemSettings) SpeechOrgSnapshot() orgSpeechSnapshot {
	ss.mu.RLock()
	v := ss.resolved.speechOrg
	ss.mu.RUnlock()
	return v
}

func (ss *systemSettings) snapshot() resolvedSettings {
	ss.mu.RLock()
	v := ss.resolved
	ss.mu.RUnlock()
	return v
}

// adminSettingView is one item in GET /api/admin/settings.
type adminSettingView struct {
	Key          string   `json:"key"`
	Env          string   `json:"env"`
	Group        string   `json:"group"`
	Type         string   `json:"type"`
	Unit         string   `json:"unit,omitempty"`
	Value        any      `json:"value"`
	DefaultValue any      `json:"default_value"`
	SecretHint   string   `json:"secret_hint,omitempty"`
	Min          *int64   `json:"min,omitempty"`
	Max          *int64   `json:"max,omitempty"`
	Options      []string `json:"options,omitempty"`
	Source       string   `json:"source"`
	Locked       bool     `json:"locked"`
	LockReason   string   `json:"lock_reason,omitempty"`
	UpdatedAt    int64    `json:"updated_at,omitempty"`
	UpdatedBy    string   `json:"updated_by,omitempty"`
}

func (ss *systemSettings) Views() []adminSettingView {
	ss.mu.RLock()
	rows := ss.rows
	secrets := ss.secrets
	res := ss.resolved
	ss.mu.RUnlock()

	out := make([]adminSettingView, 0, len(systemSettingSpecs))
	for _, sp := range systemSettingSpecs {
		lockReason := ss.lockReason(sp.Key)
		row := rows[sp.Key]
		secName := secretNameForSetting(sp.Key)
		var secRow *store.SystemSecretRow
		if secName != "" {
			secRow = secrets[secName]
		}
		source := SettingSourceDefault
		if lockReason == SettingLockEnv {
			source = SettingSourceEnv
		} else if secName != "" {
			if lockReason == "" && secRow != nil && len(secRow.Ciphertext) > 0 {
				source = SettingSourceDB
			}
		} else if lockReason == "" && row != nil {
			source = SettingSourceDB
		}
		if lockReason == "" {
			if sp.Key == SettingAuxLLMBaseURL && ss.lockReason(SettingAuxLLMAPIKey) == SettingLockEnv && res.auxOrg.KeySet {
				lockReason = SettingLockKeyEnv
			} else if sp.Key == SettingSpeechBaseURL && ss.lockReason(SettingSpeechAPIKey) == SettingLockEnv && res.speechOrg.KeySet {
				lockReason = SettingLockKeyEnv
			}
		}
		v := adminSettingView{
			Key:          sp.Key,
			Env:          sp.Env,
			Group:        sp.Group,
			Type:         sp.Type,
			Unit:         sp.Unit,
			Value:        resolvedAPIValue(sp.Key, res),
			DefaultValue: ss.defaultAPIValue(sp.Key),
			Min:          sp.Min,
			Max:          sp.Max,
			Options:      sp.Options,
			Source:       source,
			Locked:       lockReason != "",
			LockReason:   lockReason,
		}
		if secName != "" {
			if sp.Key == SettingAuxLLMAPIKey {
				v.SecretHint = res.auxOrg.KeyHint
			} else if sp.Key == SettingSpeechAPIKey {
				v.SecretHint = res.speechOrg.KeyHint
			}
			if source == SettingSourceDB && secRow != nil {
				v.UpdatedAt = secRow.UpdatedAt
				v.UpdatedBy = secRow.UpdatedByUsername
			}
		} else if source == SettingSourceDB && row != nil {
			v.UpdatedAt = row.UpdatedAt
			v.UpdatedBy = row.UpdatedByUsername
		}
		out = append(out, v)
	}
	return out
}

func resolvedAPIValue(key string, res resolvedSettings) any {
	switch key {
	case SettingRecording:
		return res.recording
	case SettingRecordingDays:
		return res.recordingDays
	case SettingRecordingMaxMB:
		return int(res.recordingMaxBytes >> 20)
	case SettingUploadMaxMB:
		return int(res.uploadMaxBytes >> 20)
	case SettingMaxSessionsPerUser:
		return res.maxSessionsPerUser
	case SettingSSHMaxSessions:
		return res.sshMaxSessions
	case SettingDetachTimeout:
		return int64(res.detachTimeout.Seconds())
	case SettingLoginIdleTimeout:
		return int64(res.loginIdleTimeout.Seconds())
	case SettingLoginMaxAge:
		return int64(res.loginMaxAge.Seconds())
	case SettingPersonalAccessTokens:
		return res.personalAccessTokens
	case SettingReplyRefusalNotify:
		return res.replyRefusalNotify
	case SettingDefaultLanguage:
		return res.defaultLanguage
	case SettingCodeServer:
		return res.codeServer
	case SettingCorraldEnabled:
		return res.corraldEnabled
	case SettingAuxLLMBaseURL:
		return res.auxOrg.BaseURL
	case SettingAuxLLMModel:
		return res.auxOrg.Model
	case SettingAuxLLMAPIKey:
		return res.auxOrg.KeySet
	case SettingAuxLLMAllowUser:
		return res.auxOrg.AllowUser
	case SettingAuxLLMThoughtDefaultEnabled:
		return res.auxLLMThoughtDefaultEnabled
	case SettingAuxLLMThoughtDefaultMode:
		return res.auxLLMThoughtDefaultMode
	case SettingAuxLLMThoughtDefaultLang:
		return res.auxLLMThoughtDefaultLang
	case SettingAuxLLMRateLimitRPM:
		return res.auxOrg.RateLimitRPM
	case SettingAuxLLMDailyChars:
		return res.auxOrg.DailyChars
	case SettingSpeechBaseURL:
		return res.speechOrg.BaseURL
	case SettingSpeechModel:
		return res.speechOrg.Model
	case SettingSpeechAPIKey:
		return res.speechOrg.KeySet
	case SettingSpeechAllowUser:
		return res.speechOrg.AllowUser
	case SettingSpeechDailyMinutes:
		return res.speechOrg.DailyMinutes
	case SettingWebhookPrefixes:
		return res.webhookPrefixes
	default:
		return nil
	}
}

func (ss *systemSettings) defaultAPIValue(key string) any {
	switch key {
	case SettingRecording:
		return false
	case SettingRecordingDays:
		return defaultRecordingDays
	case SettingRecordingMaxMB:
		return defaultRecordingMaxMB
	case SettingUploadMaxMB:
		return defaultUploadMaxMB
	case SettingMaxSessionsPerUser:
		return defaultMaxSessionsPerUser
	case SettingSSHMaxSessions:
		return defaultSSHMaxSessions
	case SettingDetachTimeout:
		return int64(defaultDetachTimeout.Seconds())
	case SettingLoginIdleTimeout:
		return int64(defaultLoginIdleTimeout.Seconds())
	case SettingLoginMaxAge:
		return int64(defaultLoginMaxAge.Seconds())
	case SettingPersonalAccessTokens:
		return true
	case SettingReplyRefusalNotify:
		return true
	case SettingDefaultLanguage:
		return ""
	case SettingCodeServer:
		return ss.cfg != nil && ss.cfg.ForwardDomain != ""
	case SettingCorraldEnabled:
		return true
	case SettingAuxLLMBaseURL:
		return ""
	case SettingAuxLLMModel:
		return ""
	case SettingAuxLLMAPIKey:
		return false
	case SettingAuxLLMAllowUser:
		return true
	case SettingAuxLLMThoughtDefaultEnabled:
		return false
	case SettingAuxLLMThoughtDefaultMode:
		return store.DefaultTranslateMode
	case SettingAuxLLMThoughtDefaultLang:
		return store.DefaultTranslateLang
	case SettingAuxLLMRateLimitRPM:
		return defaultAuxLLMRateLimitRPM
	case SettingAuxLLMDailyChars:
		return defaultAuxLLMDailyChars
	case SettingSpeechBaseURL:
		return ""
	case SettingSpeechModel:
		return ""
	case SettingSpeechAPIKey:
		return false
	case SettingSpeechAllowUser:
		return true
	case SettingSpeechDailyMinutes:
		return defaultSpeechDailyMinutes
	case SettingWebhookPrefixes:
		return ""
	default:
		return nil
	}
}

func auditValueFor(key string, apiVal any) any {
	sp, ok := systemSettingSpecByKey[key]
	if !ok {
		return apiVal
	}
	if sp.Type == "duration" {
		if secs, ok := apiVal.(int64); ok {
			return formatCanonicalDuration(time.Duration(secs) * time.Second)
		}
	}
	if key == SettingDefaultLanguage {
		if s, ok := apiVal.(string); ok && s == "" {
			return "auto"
		}
	}
	if key == SettingWebhookPrefixes {
		if s, ok := apiVal.(string); ok {
			return summarizeWebhookPrefixesForAudit(s)
		}
	}
	return apiVal
}

type settingChange struct {
	Key    string
	OldVal any
	NewVal any
}

// Update validates and persists a batch of setting values, refreshes the cache,
// and applies the new state to runtime components atomically under writeMu.
// Returns the list of changed settings (for audit logging) and the before/after
// resolved snapshots.
func (ss *systemSettings) Update(ctx context.Context, raw map[string]json.RawMessage, actorID *int64) ([]settingChange, resolvedSettings, resolvedSettings, error) {
	if len(raw) == 0 {
		return nil, resolvedSettings{}, resolvedSettings{}, &settingError{Status: 400, Code: "bad_request", Message: "values must not be empty"}
	}
	ss.writeMu.Lock()
	defer ss.writeMu.Unlock()

	ss.mu.RLock()
	before := ss.resolved
	existingRows := make(map[string]*store.SystemSettingRow, len(ss.rows))
	for k, r := range ss.rows {
		existingRows[k] = r
	}
	existingSecrets := make(map[string]bool, len(ss.secrets))
	for name, r := range ss.secrets {
		if r != nil && len(r.Ciphertext) > 0 {
			existingSecrets[name] = true
		}
	}
	ss.mu.RUnlock()

	toWrite := map[string]string{}
	var changes []settingChange
	secretOps := map[string]store.SystemSecretOp{}
	secretPlains := map[string]string{}

	// Validate every key before writing anything to the database.
	for _, sp := range systemSettingSpecs {
		rawVal, ok := raw[sp.Key]
		if !ok {
			continue
		}
		if reason := ss.lockReason(sp.Key); reason != "" {
			if reason == SettingLockEnv {
				return nil, before, before, &settingError{
					Status:  409,
					Code:    "env_override",
					Message: fmt.Sprintf("%s is controlled by deployment configuration (%s)", sp.Key, sp.Env),
					Field:   sp.Key,
					Env:     sp.Env,
				}
			}
			return nil, before, before, &settingError{
				Status:  409,
				Code:    "restart_required",
				Message: fmt.Sprintf("%s requires deployment configuration and a server restart to enable", sp.Key),
				Field:   sp.Key,
			}
		}
		if sp.Type == "secret" {
			var s string
			if err := json.Unmarshal(rawVal, &s); err != nil {
				return nil, before, before, &settingError{
					Status:  400,
					Code:    "invalid_value",
					Message: fmt.Sprintf("%s must be a string", sp.Key),
					Field:   sp.Key,
				}
			}
			s = strings.TrimSpace(s)
			if len(s) > translateMaxKeyLen {
				return nil, before, before, &settingError{
					Status:  400,
					Code:    "invalid_value",
					Message: "API key is too long",
					Field:   sp.Key,
				}
			}
			secName := secretNameForSetting(sp.Key)
			hasExisting := existingSecrets[secName]
			if s == "" {
				if hasExisting {
					secretOps[secName] = store.SystemSecretOp{Op: "clear"}
					changes = append(changes, settingChange{
						Key:    sp.Key,
						OldVal: "set",
						NewVal: "unset",
					})
				}
			} else {
				if ss.vault == nil {
					return nil, before, before, errors.New("vault is not initialized")
				}
				secretOps[secName] = store.SystemSecretOp{Op: "set"}
				secretPlains[secName] = s
				oldState := "unset"
				newState := "set"
				if hasExisting {
					oldState = "set"
					newState = "updated"
				}
				changes = append(changes, settingChange{
					Key:    sp.Key,
					OldVal: oldState,
					NewVal: newState,
				})
			}
			continue
		}
		dbStr, parsedAPIVal, err := parseAndValidateSetting(sp, rawVal)
		if err != nil {
			var se *settingError
			if errors.As(err, &se) {
				return nil, before, before, se
			}
			return nil, before, before, &settingError{Status: 400, Code: "invalid_value", Message: err.Error(), Field: sp.Key}
		}
		oldAPIVal := resolvedAPIValue(sp.Key, before)
		if oldAPIVal == parsedAPIVal && existingRows[sp.Key] == nil {
			// Still at default and no DB override exists: no-op.
			continue
		}
		if oldAPIVal == parsedAPIVal && existingRows[sp.Key] != nil && existingRows[sp.Key].Value == dbStr {
			continue
		}
		toWrite[sp.Key] = dbStr
		if oldAPIVal != parsedAPIVal {
			changes = append(changes, settingChange{
				Key:    sp.Key,
				OldVal: auditValueFor(sp.Key, oldAPIVal),
				NewVal: auditValueFor(sp.Key, parsedAPIVal),
			})
		}
	}
	// Reject any unknown keys.
	for k := range raw {
		if _, ok := systemSettingSpecByKey[k]; !ok {
			return nil, before, before, &settingError{
				Status:  400,
				Code:    "invalid_setting",
				Message: fmt.Sprintf("unknown setting %q", k),
				Field:   k,
			}
		}
	}

	// Enforce strict API-key / base-URL binding for both speech and auxiliary LLM:
	// 1. If the API key is locked by deployment env (and non-empty) while the
	//    base URL is not env-locked, refuse any admin change to the base URL so
	//    the env secret can never be redirected to a different endpoint.
	// 2. If a DB-stored key exists and the base URL is cleared to "", clear the
	//    stored key atomically so it cannot later bind to a new URL.
	// 3. If a DB-stored key exists and the base URL changes to any non-empty URL
	//    different from its currently bound URL (including empty -> new URL)
	//    without supplying a new key or clearing the old key, reject with
	//    api_key_required.
	type orgKeyURLBinding struct {
		urlKey  string
		keyKey  string
		secName string
		prevURL string
		keySet  bool
		keyEnv  string
		urlEnv  string
	}
	var guards []store.SystemKeyURLGuard
	for _, b := range []orgKeyURLBinding{
		{
			urlKey:  SettingSpeechBaseURL,
			keyKey:  SettingSpeechAPIKey,
			secName: store.SystemSecretSpeechAPIKey,
			prevURL: before.speechOrg.BaseURL,
			keySet:  before.speechOrg.KeySet,
			keyEnv:  "CORRAL_SPEECH_API_KEY",
			urlEnv:  "CORRAL_SPEECH_BASE_URL",
		},
		{
			urlKey:  SettingAuxLLMBaseURL,
			keyKey:  SettingAuxLLMAPIKey,
			secName: store.SystemSecretAuxLLMAPIKey,
			prevURL: before.auxOrg.BaseURL,
			keySet:  before.auxOrg.KeySet,
			keyEnv:  "CORRAL_AUX_LLM_API_KEY",
			urlEnv:  "CORRAL_AUX_LLM_BASE_URL",
		},
	} {
		nextURL, urlWrite := toWrite[b.urlKey]
		_, urlInRaw := raw[b.urlKey]
		if !urlWrite && !urlInRaw {
			continue
		}
		if urlWrite {
			if ss.lockReason(b.keyKey) == SettingLockEnv && b.keySet {
				return nil, before, before, &settingError{
					Status:  409,
					Code:    "env_override",
					Message: fmt.Sprintf("%s cannot be changed while %s is controlled by deployment configuration (%s); set %s as well", b.urlKey, b.keyKey, b.keyEnv, b.urlEnv),
					Field:   b.urlKey,
					Env:     b.keyEnv,
				}
			}
			if existingSecrets[b.secName] && !ss.isLocked(b.keyKey) {
				if _, touched := secretOps[b.secName]; !touched {
					if nextURL == "" {
						secretOps[b.secName] = store.SystemSecretOp{Op: "clear"}
						changes = append(changes, settingChange{
							Key:    b.keyKey,
							OldVal: "set",
							NewVal: "unset",
						})
					} else if b.prevURL == "" || !sameNormalizedAuxURL(nextURL, b.prevURL) {
						return nil, before, before, &settingError{
							Status:  400,
							Code:    "api_key_required",
							Message: "API key is required when changing endpoint URL",
							Field:   b.keyKey,
						}
					}
				}
			}
		}
		// Any keep-key write touching (or asserting) a connection base_url must
		// conditionally check inside the DB transaction that neither the URL row
		// nor the paired secret's presence changed concurrently.
		if _, touched := secretOps[b.secName]; !touched {
			urlRow := existingRows[b.urlKey]
			guard := store.SystemKeyURLGuard{
				URLKey:          b.urlKey,
				SecretName:      b.secName,
				ExpectHasURLRow: urlRow != nil,
				ExpectHasSecret: existingSecrets[b.secName],
			}
			if urlRow != nil {
				guard.ExpectURLValue = urlRow.Value
			}
			guards = append(guards, guard)
		}
	}

	if len(toWrite) == 0 && len(secretOps) == 0 {
		return nil, before, before, nil
	}
	for secName, sop := range secretOps {
		if sop.Op != "set" {
			continue
		}
		plain := secretPlains[secName]
		sealed, err := ss.vault.Seal([]byte(plain), systemSecretAAD(secName))
		if err != nil {
			return nil, before, before, err
		}
		sop.Row = &store.SystemSecretRow{
			Name:       secName,
			Ciphertext: sealed.Ciphertext,
			WrappedKey: sealed.WrappedKey,
			KeyID:      sealed.KeyID,
			Hint:       secretHint(plain),
			UpdatedBy:  actorID,
		}
		secretOps[secName] = sop
	}
	if ss.beforeWrite != nil {
		ss.beforeWrite()
	}
	if err := ss.store.SetSystemSettingsAndSecretsGuarded(ctx, toWrite, secretOps, guards, actorID); err != nil {
		if errors.Is(err, store.ErrConflict) {
			bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_ = ss.reloadLocked(bgCtx)
			return nil, before, before, &settingError{
				Status:  409,
				Code:    "settings_conflict",
				Message: "settings were modified elsewhere; please reopen and try again",
			}
		}
		return nil, before, before, err
	}
	if ss.afterCommit != nil {
		ss.afterCommit()
	}
	// Once committed, sync legacy app_settings, reload cache, and apply to
	// runtime using a detached bounded context so request cancellation after
	// commit can never leave cache/runtime stale or reverted to defaults.
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if v, ok := toWrite[SettingCorraldEnabled]; ok {
		pol := "allowed"
		if v == "false" {
			pol = "disabled"
		}
		_ = ss.store.SetAppSetting(bgCtx, corraldPolicySettingKey, pol)
	}
	if err := ss.reloadLocked(bgCtx); err != nil {
		return nil, before, before, err
	}
	after := ss.snapshot()
	_, sshTouched := raw[SettingSSHMaxSessions]
	if ss.onApply != nil {
		ss.onApply(bgCtx, before, after, sshTouched)
	}
	return changes, before, after, nil
}

// Reset removes the DB override for key, restores its default value, reloads
// cache, and applies runtime changes atomically under writeMu.
func (ss *systemSettings) Reset(ctx context.Context, key string) (*settingChange, bool, resolvedSettings, resolvedSettings, error) {
	sp, ok := systemSettingSpecByKey[key]
	if !ok {
		return nil, false, resolvedSettings{}, resolvedSettings{}, &settingError{
			Status:  404,
			Code:    "not_found",
			Message: fmt.Sprintf("unknown setting %q", key),
			Field:   key,
		}
	}
	if reason := ss.lockReason(key); reason != "" {
		if reason == SettingLockEnv {
			return nil, false, resolvedSettings{}, resolvedSettings{}, &settingError{
				Status:  409,
				Code:    "env_override",
				Message: fmt.Sprintf("%s is controlled by deployment configuration (%s)", sp.Key, sp.Env),
				Field:   sp.Key,
				Env:     sp.Env,
			}
		}
		return nil, false, resolvedSettings{}, resolvedSettings{}, &settingError{
			Status:  409,
			Code:    "restart_required",
			Message: fmt.Sprintf("%s requires deployment configuration and a server restart to change", sp.Key),
			Field:   sp.Key,
		}
	}

	ss.writeMu.Lock()
	defer ss.writeMu.Unlock()

	before := ss.snapshot()

	// Enforce key-URL binding on Reset as well: resetting a base URL while its
	// paired API key is env-locked is rejected; otherwise resetting the base URL
	// atomically clears the paired DB secret so it cannot bind to a future URL.
	var pairedSecret string
	switch key {
	case SettingSpeechBaseURL:
		if ss.lockReason(SettingSpeechAPIKey) == SettingLockEnv && before.speechOrg.KeySet {
			return nil, false, before, before, &settingError{
				Status:  409,
				Code:    "env_override",
				Message: "speech_base_url cannot be reset while speech_api_key is controlled by deployment configuration (CORRAL_SPEECH_API_KEY); set CORRAL_SPEECH_BASE_URL as well",
				Field:   SettingSpeechBaseURL,
				Env:     "CORRAL_SPEECH_API_KEY",
			}
		}
		if !ss.isLocked(SettingSpeechAPIKey) {
			pairedSecret = store.SystemSecretSpeechAPIKey
		}
	case SettingAuxLLMBaseURL:
		if ss.lockReason(SettingAuxLLMAPIKey) == SettingLockEnv && before.auxOrg.KeySet {
			return nil, false, before, before, &settingError{
				Status:  409,
				Code:    "env_override",
				Message: "aux_llm_base_url cannot be reset while aux_llm_api_key is controlled by deployment configuration (CORRAL_AUX_LLM_API_KEY); set CORRAL_AUX_LLM_BASE_URL as well",
				Field:   SettingAuxLLMBaseURL,
				Env:     "CORRAL_AUX_LLM_API_KEY",
			}
		}
		if !ss.isLocked(SettingAuxLLMAPIKey) {
			pairedSecret = store.SystemSecretAuxLLMAPIKey
		}
	}

	var existed bool
	var err error
	if secName := secretNameForSetting(key); secName != "" {
		existed, err = ss.store.DeleteSystemSecret(ctx, secName)
	} else if pairedSecret != "" {
		existed, err = ss.store.DeleteSystemSettingAndSecret(ctx, key, pairedSecret)
	} else {
		existed, err = ss.store.DeleteSystemSetting(ctx, key)
	}
	if err != nil {
		return nil, false, before, before, err
	}
	if ss.afterCommit != nil {
		ss.afterCommit()
	}
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if key == SettingCorraldEnabled {
		if _, hasLegacy, _ := ss.store.AppSetting(bgCtx, corraldPolicySettingKey); hasLegacy {
			existed = true
		}
		_ = ss.store.DeleteAppSetting(bgCtx, corraldPolicySettingKey)
	}
	if err := ss.reloadLocked(bgCtx); err != nil {
		return nil, false, before, before, err
	}
	after := ss.snapshot()
	if ss.onApply != nil {
		ss.onApply(bgCtx, before, after, key == SettingSSHMaxSessions)
	}
	if !existed {
		return nil, false, before, after, nil
	}
	if secretNameForSetting(key) != "" {
		return &settingChange{
			Key:    key,
			OldVal: "set",
			NewVal: "unset",
		}, true, before, after, nil
	}
	oldAPIVal := resolvedAPIValue(key, before)
	newAPIVal := resolvedAPIValue(key, after)
	return &settingChange{
		Key:    key,
		OldVal: auditValueFor(key, oldAPIVal),
		NewVal: auditValueFor(key, newAPIVal),
	}, true, before, after, nil
}

// SetCorraldPolicy persists corrald policy from the legacy /api/admin/corrald
// endpoint under writeMu so it stays strictly serialized with /api/admin/settings.
func (ss *systemSettings) SetCorraldPolicy(ctx context.Context, allowed bool, actorID *int64) error {
	ss.writeMu.Lock()
	defer ss.writeMu.Unlock()
	before := ss.snapshot()
	val := "allowed"
	boolVal := "true"
	if !allowed {
		val = "disabled"
		boolVal = "false"
	}
	if err := ss.store.SetAppSetting(ctx, corraldPolicySettingKey, val); err != nil {
		return err
	}
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := ss.store.SetSystemSetting(bgCtx, SettingCorraldEnabled, boolVal, actorID); err != nil {
		return err
	}
	if err := ss.reloadLocked(bgCtx); err != nil {
		return err
	}
	after := ss.snapshot()
	if ss.onApply != nil {
		ss.onApply(bgCtx, before, after, false)
	}
	return nil
}

func parseAndValidateSetting(sp settingSpec, raw json.RawMessage) (string, any, error) {
	switch sp.Type {
	case "bool":
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return "", nil, &settingError{Status: 400, Code: "invalid_value", Message: fmt.Sprintf("%s must be a boolean", sp.Key), Field: sp.Key}
		}
		return strconv.FormatBool(b), b, nil

	case "int":
		n, err := parseStrictInt64(raw)
		if err != nil {
			return "", nil, &settingError{Status: 400, Code: "invalid_value", Message: fmt.Sprintf("%s must be an integer", sp.Key), Field: sp.Key}
		}
		if (sp.Min != nil && n < *sp.Min) || (sp.Max != nil && n > *sp.Max) {
			return "", nil, &settingError{
				Status:  400,
				Code:    "invalid_value",
				Message: fmt.Sprintf("%s must be between %d and %d", sp.Key, *sp.Min, *sp.Max),
				Field:   sp.Key,
			}
		}
		return strconv.FormatInt(n, 10), int(n), nil

	case "duration":
		var secs int64
		if n, err := parseStrictInt64(raw); err == nil {
			secs = n
		} else {
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return "", nil, &settingError{Status: 400, Code: "invalid_value", Message: fmt.Sprintf("%s must be a duration in seconds or duration string", sp.Key), Field: sp.Key}
			}
			d, err := parseSettingDuration(s)
			if err != nil || d%time.Second != 0 {
				return "", nil, &settingError{Status: 400, Code: "invalid_value", Message: fmt.Sprintf("%s has an invalid duration", sp.Key), Field: sp.Key}
			}
			secs = int64(d / time.Second)
		}
		if (sp.Min != nil && secs < *sp.Min) || (sp.Max != nil && secs > *sp.Max) {
			return "", nil, &settingError{
				Status:  400,
				Code:    "invalid_value",
				Message: fmt.Sprintf("%s must be between %s and %s", sp.Key, formatCanonicalDuration(time.Duration(*sp.Min)*time.Second), formatCanonicalDuration(time.Duration(*sp.Max)*time.Second)),
				Field:   sp.Key,
			}
		}
		d := time.Duration(secs) * time.Second
		return formatCanonicalDuration(d), secs, nil

	case "enum":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", nil, &settingError{Status: 400, Code: "invalid_value", Message: fmt.Sprintf("%s must be a string", sp.Key), Field: sp.Key}
		}
		s = strings.TrimSpace(s)
		valid := false
		for _, opt := range sp.Options {
			if s == opt {
				valid = true
				break
			}
		}
		if !valid {
			return "", nil, &settingError{
				Status:  400,
				Code:    "invalid_value",
				Message: fmt.Sprintf("%s must be one of %v", sp.Key, sp.Options),
				Field:   sp.Key,
			}
		}
		return s, s, nil

	case "string":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", nil, &settingError{Status: 400, Code: "invalid_value", Message: fmt.Sprintf("%s must be a string", sp.Key), Field: sp.Key}
		}
		s = strings.TrimSpace(s)
		switch sp.Key {
		case SettingAuxLLMBaseURL, SettingSpeechBaseURL:
			if s == "" {
				return "", "", nil
			}
			u, err := normalizeTranslateBaseURL(s)
			if err != nil {
				return "", nil, &settingError{Status: 400, Code: "invalid_value", Message: err.Error(), Field: sp.Key}
			}
			return u, u, nil
		case SettingAuxLLMModel, SettingSpeechModel:
			if len(s) > translateMaxModelLen {
				return "", nil, &settingError{Status: 400, Code: "invalid_value", Message: "model must be at most 128 characters", Field: sp.Key}
			}
			return s, s, nil
		case SettingWebhookPrefixes:
			_, canonical, err := parseWebhookPrefixList(s)
			if err != nil {
				return "", nil, &settingError{Status: 400, Code: "invalid_value", Message: err.Error(), Field: sp.Key}
			}
			return canonical, canonical, nil
		default:
			return s, s, nil
		}

	default:
		return "", nil, fmt.Errorf("unsupported setting type %q", sp.Type)
	}
}

func parseStrictInt64(raw json.RawMessage) (int64, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s[0] == '"' || s == "null" || s == "true" || s == "false" {
		return 0, errors.New("not a number")
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
		return 0, errors.New("not an integer")
	}
	if f < math.MinInt64 || f > math.MaxInt64 {
		return 0, errors.New("integer overflow")
	}
	return int64(f), nil
}

func parseSettingDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty duration")
	}
	// Support whole-day shorthand such as "7d" or "30d".
	if strings.HasSuffix(s, "d") && len(s) > 1 {
		daysStr := strings.TrimSuffix(s, "d")
		if days, err := strconv.ParseInt(daysStr, 10, 64); err == nil && days > 0 && days <= 3650 {
			return time.Duration(days) * 24 * time.Hour, nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, errors.New("invalid duration")
	}
	return d, nil
}

func formatCanonicalDuration(d time.Duration) string {
	secs := int64(d / time.Second)
	if secs <= 0 {
		return "0s"
	}
	if secs%3600 == 0 {
		return fmt.Sprintf("%dh", secs/3600)
	}
	if secs%60 == 0 {
		return fmt.Sprintf("%dm", secs/60)
	}
	return fmt.Sprintf("%ds", secs)
}

func isValidLanguage(s string) bool {
	return s == "" || s == "zh-CN" || s == "en"
}

const (
	maxWebhookPrefixes      = 64
	maxWebhookPrefixesBytes = 16 << 10
)

func splitWebhookPrefixLines(raw string) []string {
	var items []string
	for _, field := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ','
	}) {
		if p := strings.TrimSpace(field); p != "" {
			items = append(items, p)
		}
	}
	return items
}

func parseWebhookPrefixList(raw string) ([]string, string, error) {
	if len(raw) > maxWebhookPrefixesBytes {
		return nil, "", errors.New("webhook prefixes list is too long")
	}
	items := splitWebhookPrefixLines(raw)
	if len(items) == 0 {
		return nil, "", nil
	}
	if len(items) > maxWebhookPrefixes {
		return nil, "", fmt.Errorf("at most %d webhook prefixes are allowed", maxWebhookPrefixes)
	}
	parsed, err := notify.ParseWebhookPrefixes(items)
	if err != nil {
		return nil, "", err
	}
	seen := make(map[string]struct{}, len(parsed))
	deduped := make([]string, 0, len(parsed))
	for _, p := range parsed {
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		deduped = append(deduped, p)
	}
	return deduped, strings.Join(deduped, "\n"), nil
}

func summarizeWebhookPrefixesForAudit(canonical string) string {
	lines := splitWebhookPrefixLines(canonical)
	if len(lines) == 0 {
		return ""
	}
	seen := make(map[string]struct{}, len(lines))
	origins := make([]string, 0, len(lines))
	for _, line := range lines {
		origin := originOnlyServerURL(line)
		if origin == "" {
			if idx := strings.Index(line, "://"); idx > 0 {
				rest := line[idx+3:]
				if slash := strings.IndexByte(rest, '/'); slash >= 0 {
					origin = line[:idx+3+slash]
				} else {
					origin = line
				}
			} else {
				origin = line
			}
		}
		if _, dup := seen[origin]; dup {
			continue
		}
		seen[origin] = struct{}{}
		origins = append(origins, origin)
	}
	return strings.Join(origins, ", ")
}
