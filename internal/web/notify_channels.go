package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

const (
	webhookMaxURLLen    = 2048
	webhookMaxSecretLen = 512
)

func webhookKeyAAD(userID int64) []byte {
	return (store.SealedSecret{
		Table: store.SealedKindWebhook,
		ID:    userID,
	}).AAD()
}

func (s *Server) openWebhookSecrets(cfg *store.WebhookConfig) (notify.WebhookSecrets, error) {
	var sec notify.WebhookSecrets
	if cfg == nil || len(cfg.Ciphertext) == 0 {
		return sec, nil
	}
	if s.vault == nil {
		return sec, errors.New("vault is not initialized")
	}
	plain, err := s.vault.Open(vault.Sealed{
		Ciphertext: cfg.Ciphertext,
		WrappedKey: cfg.WrappedKey,
		KeyID:      cfg.KeyID,
	}, webhookKeyAAD(cfg.UserID))
	if err != nil {
		return sec, err
	}
	defer clear(plain)
	if err := json.Unmarshal(plain, &sec); err != nil {
		return sec, err
	}
	return sec, nil
}

func (s *Server) sealWebhookSecrets(userID int64, sec notify.WebhookSecrets) (vault.Sealed, error) {
	if s.vault == nil {
		return vault.Sealed{}, errors.New("vault is not initialized")
	}
	raw, err := json.Marshal(sec)
	if err != nil {
		return vault.Sealed{}, err
	}
	defer clear(raw)
	return s.vault.Seal(raw, webhookKeyAAD(userID))
}

func (s *Server) webhookEndpointFingerprint(channel, rawURL, topic string) string {
	if s.vault == nil {
		return ""
	}
	return s.vault.Fingerprint(
		notify.WebhookEndpointFingerprintPurpose,
		notify.WebhookEndpointFingerprintInput(channel, rawURL, topic),
	)
}

func (s *Server) webhookEndpointUnchanged(channel, rawURL, topic string, prev *store.WebhookConfig, prevSec notify.WebhookSecrets, prevSecOK bool) bool {
	if prev == nil || !prev.HasSaved {
		return false
	}
	input := notify.WebhookEndpointFingerprintInput(channel, rawURL, topic)
	if prev.EndpointFingerprint != "" && s.vault != nil {
		return s.vault.VerifyFingerprint(notify.WebhookEndpointFingerprintPurpose, input, prev.EndpointFingerprint)
	}
	if prevSecOK {
		prevInput := notify.WebhookEndpointFingerprintInput(prev.Channel, prevSec.URL, prevSec.Topic)
		return string(input) == string(prevInput)
	}
	return false
}

// originOnlyServerURL returns "scheme://host[:port]" ONLY when rawURL has no
// non-root path, query, or fragment (so custom paths that may carry secrets
// are never echoed back to the client).
func originOnlyServerURL(rawURL string) string {
	v := strings.TrimSpace(rawURL)
	if v == "" {
		return ""
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	if u.Path != "" && u.Path != "/" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func validateBasicHTTPURL(raw string) error {
	if raw == "" || len(raw) > webhookMaxURLLen {
		return errors.New("enter a valid http(s) URL")
	}
	if strings.ContainsAny(raw, " \t\r\n") || strings.ContainsFunc(raw, unicode.IsControl) {
		return errors.New("URL must not contain whitespace or control characters")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Opaque != "" {
		return errors.New("enter a valid http(s) URL")
	}
	return nil
}

func normalizeServerBaseURL(raw, fallback string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		v = fallback
	}
	if err := validateBasicHTTPURL(v); err != nil {
		return "", err
	}
	u, err := url.Parse(v)
	if err != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("server URL must not contain query parameters or fragments")
	}
	return strings.TrimRight(u.Scheme+"://"+strings.ToLower(u.Host)+u.EscapedPath(), "/"), nil
}

func (s *Server) legacyWebhookURL(ctx context.Context, userID int64) string {
	raw, err := s.store.UserSettings(ctx, userID)
	if err != nil || raw == "" {
		return ""
	}
	var prefs struct {
		Webhook string `json:"webhook"`
	}
	if json.Unmarshal([]byte(raw), &prefs) != nil {
		return ""
	}
	return strings.TrimSpace(prefs.Webhook)
}

func (s *Server) webhookStatusSummary(ctx context.Context, userID int64) (configured bool, channel string, maskedURL string) {
	if s.notifier == nil || !s.notifier.WebhooksEnabled() {
		return false, "", ""
	}
	cfg, err := s.store.WebhookConfigOf(ctx, userID)
	if err == nil && cfg != nil && cfg.HasSaved {
		ch := notify.NormalizeChannel(cfg.Channel)
		disp := cfg.DisplayURL
		if disp == "" && len(cfg.Ciphertext) > 0 {
			if sec, oerr := s.openWebhookSecrets(cfg); oerr == nil {
				disp = notify.MaskWebhookURL(ch, sec.URL, "")
			}
		}
		return true, ch, disp
	}
	if legacy := s.legacyWebhookURL(ctx, userID); legacy != "" {
		return true, notify.ChannelGeneric, notify.MaskWebhookURL(notify.ChannelGeneric, legacy, "")
	}
	return false, "", ""
}

func (s *Server) webhookConfigView(ctx context.Context, userID int64) (map[string]any, error) {
	webhooksOn := s.notifier != nil && s.notifier.WebhooksEnabled()
	origins := []string{}
	channelAllowed := map[string]bool{}
	if s.notifier != nil {
		origins = s.notifier.WebhookAllowedOrigins()
		channelAllowed = s.notifier.WebhookAllowedChannels()
	}
	out := map[string]any{
		"enabled":         webhooksOn,
		"webhook_origins": origins,
		"channel_allowed": channelAllowed,
		"configured":      false,
		"channel":         notify.ChannelGeneric,
		"masked_url":      "",
		"server_url":      "",
		"chat_id":         "",
		"has_url":         false,
		"has_topic":       false,
		"has_secret":      false,
		"legacy":          false,
		"version":         int64(0),
	}
	if !webhooksOn {
		return out, nil
	}
	cfg, err := s.store.WebhookConfigOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	if cfg != nil && cfg.HasSaved {
		ch := notify.NormalizeChannel(cfg.Channel)
		disp := cfg.DisplayURL
		var sec notify.WebhookSecrets
		secOK := false
		if len(cfg.Ciphertext) > 0 && (disp == "" || ch == notify.ChannelTelegram || ch == notify.ChannelNtfy) {
			if opened, oerr := s.openWebhookSecrets(cfg); oerr == nil {
				sec = opened
				secOK = true
			}
		}
		if disp == "" && secOK {
			disp = notify.MaskWebhookURL(ch, sec.URL, "")
		}
		out["configured"] = true
		out["channel"] = ch
		out["masked_url"] = disp
		out["chat_id"] = cfg.ChatID
		out["has_url"] = disp != "" || len(cfg.Ciphertext) > 0
		out["has_topic"] = cfg.HasTopic || (ch == notify.ChannelNtfy && secOK && strings.TrimSpace(sec.Topic) != "")
		out["has_secret"] = cfg.HasSecret
		out["version"] = cfg.Version
		if (ch == notify.ChannelTelegram || ch == notify.ChannelNtfy) && secOK {
			// Echo server_url ONLY when it is a bare origin with no path/query,
			// so custom path-based proxy endpoints are never leaked back.
			out["server_url"] = originOnlyServerURL(sec.URL)
		}
		return out, nil
	}
	if legacy := s.legacyWebhookURL(ctx, userID); legacy != "" {
		out["configured"] = true
		out["channel"] = notify.ChannelGeneric
		out["masked_url"] = notify.MaskWebhookURL(notify.ChannelGeneric, legacy, "")
		out["has_url"] = true
		out["legacy"] = true
	}
	return out, nil
}

// GET /api/push/webhook (SignedIn)
func (s *Server) apiGetPushWebhook(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":         false,
			"webhook_origins": []string{},
			"channel_allowed": map[string]bool{},
			"configured":      false,
			"channel":         notify.ChannelGeneric,
			"masked_url":      "",
			"server_url":      "",
			"chat_id":         "",
			"has_url":         false,
			"has_topic":       false,
			"has_secret":      false,
			"legacy":          false,
			"version":         int64(0),
		})
		return
	}
	view, err := s.webhookConfigView(r.Context(), currentUser(r).ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, view)
}

// PUT /api/push/webhook (SignedIn)
func (s *Server) apiPutPushWebhook(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil || !s.notifier.WebhooksEnabled() {
		writeError(w, http.StatusForbidden, "webhooks_disabled", "webhooks are not enabled by the administrator")
		return
	}
	var b struct {
		Channel     string `json:"channel"`
		URL         string `json:"url"`
		SignSecret  string `json:"sign_secret"`
		ClearSecret bool   `json:"clear_secret"`
		ServerURL   string `json:"server_url"`
		BotToken    string `json:"bot_token"`
		ChatID      string `json:"chat_id"`
		Topic       string `json:"topic"`
		AccessToken string `json:"access_token"`
		Version     *int64 `json:"version"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ch := notify.NormalizeChannel(b.Channel)
	if !notify.ValidChannel(ch) {
		writeError(w, http.StatusBadRequest, "invalid_channel", "unsupported notification channel")
		return
	}

	uid := currentUser(r).ID
	prev, err := s.store.WebhookConfigOf(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	var expectedVersion int64
	if b.Version != nil {
		expectedVersion = *b.Version
		if expectedVersion < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid version")
			return
		}
		if expectedVersion == 0 && prev != nil && prev.HasSaved {
			writeError(w, http.StatusConflict, "settings_conflict", "settings were modified elsewhere; please reopen and try again")
			return
		}
		if expectedVersion > 0 && (prev == nil || !prev.HasSaved || prev.Version != expectedVersion) {
			writeError(w, http.StatusConflict, "settings_conflict", "settings were modified elsewhere; please reopen and try again")
			return
		}
	} else if prev != nil && prev.HasSaved {
		expectedVersion = prev.Version
	}

	sameChannel := prev != nil && prev.HasSaved && notify.NormalizeChannel(prev.Channel) == ch
	var prevSec notify.WebhookSecrets
	prevSecOK := false
	if sameChannel && len(prev.Ciphertext) > 0 {
		if opened, oerr := s.openWebhookSecrets(prev); oerr == nil {
			prevSec = opened
			prevSecOK = true
		}
	}

	newSignSecret := strings.TrimSpace(b.SignSecret)
	newBotToken := strings.TrimSpace(b.BotToken)
	newAccessToken := strings.TrimSpace(b.AccessToken)
	if len(newSignSecret) > webhookMaxSecretLen || len(newBotToken) > webhookMaxSecretLen || len(newAccessToken) > webhookMaxSecretLen {
		writeError(w, http.StatusBadRequest, "bad_request", "secret is too long")
		return
	}

	var (
		target          notify.WebhookTarget
		sec             notify.WebhookSecrets
		nextCfg         *store.WebhookConfig
		keepSealedOnly  bool
		prevHasTopic    = prev != nil && prev.HasSaved && prev.HasTopic
		prevHasSecret   = prev != nil && prev.HasSaved && prev.HasSecret
		prevFingerprint = ""
		prevChannelName = ""
	)
	if prev != nil && prev.HasSaved {
		prevFingerprint = prev.EndpointFingerprint
		prevChannelName = notify.NormalizeChannel(prev.Channel)
	}

	switch ch {
	case notify.ChannelTelegram:
		rawSrv := strings.TrimSpace(b.ServerURL)
		var serverURL string
		if rawSrv == "" && sameChannel && prevSecOK && prevSec.URL != "" {
			serverURL = prevSec.URL
		} else {
			var err error
			serverURL, err = normalizeServerBaseURL(rawSrv, notify.DefaultTelegramBaseURL)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
		}
		chatID := strings.TrimSpace(b.ChatID)
		if err := notify.ValidateTelegramChatID(chatID); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		endpointSame := sameChannel && s.webhookEndpointUnchanged(ch, serverURL, "", prev, prevSec, prevSecOK)
		botToken := newBotToken
		if botToken == "" {
			if sameChannel && prevHasSecret {
				if !endpointSame {
					writeError(w, http.StatusBadRequest, "api_key_required", "bot token is required when changing the server URL")
					return
				}
				if !prevSecOK || prevSec.BotToken == "" {
					writeError(w, http.StatusBadRequest, "api_key_required", "bot token must be re-entered")
					return
				}
				botToken = prevSec.BotToken
				keepSealedOnly = prevFingerprint != "" && s.vault != nil && s.vault.IsCurrentFingerprint(prevFingerprint)
			} else {
				writeError(w, http.StatusBadRequest, "bad_request", "Telegram bot token is required")
				return
			}
		} else {
			if err := notify.ValidateTelegramToken(botToken); err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
		}
		target = notify.WebhookTarget{
			Channel:  ch,
			URL:      serverURL,
			BotToken: botToken,
			ChatID:   chatID,
		}
		sec = notify.WebhookSecrets{
			URL:      serverURL,
			BotToken: botToken,
		}
		nextCfg = &store.WebhookConfig{
			UserID:              uid,
			Channel:             ch,
			DisplayURL:          notify.MaskWebhookURL(ch, serverURL, ""),
			EndpointFingerprint: s.webhookEndpointFingerprint(ch, serverURL, ""),
			ChatID:              chatID,
			HasSecret:           true,
		}

	case notify.ChannelNtfy:
		rawSrv := strings.TrimSpace(b.ServerURL)
		var serverURL string
		if rawSrv == "" && sameChannel && prevSecOK && prevSec.URL != "" {
			serverURL = prevSec.URL
		} else {
			var err error
			serverURL, err = normalizeServerBaseURL(rawSrv, notify.DefaultNtfyBaseURL)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
		}
		serverSame := sameChannel && prevSecOK && notify.WebhookServerURLSame(ch, serverURL, prevSec.URL)
		newTopic := strings.TrimSpace(b.Topic)
		topic := newTopic
		if topic == "" {
			if sameChannel && prevHasTopic {
				if !serverSame {
					writeError(w, http.StatusBadRequest, "api_key_required", "ntfy topic is required when changing the server URL")
					return
				}
				if !prevSecOK || strings.TrimSpace(prevSec.Topic) == "" {
					writeError(w, http.StatusBadRequest, "api_key_required", "ntfy topic must be re-entered")
					return
				}
				topic = strings.TrimSpace(prevSec.Topic)
			} else {
				writeError(w, http.StatusBadRequest, "bad_request", "ntfy topic must be 1 to 128 characters")
				return
			}
		} else if err := notify.ValidateNtfyTopic(topic); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		endpointSame := sameChannel && s.webhookEndpointUnchanged(ch, serverURL, topic, prev, prevSec, prevSecOK)
		accessToken := newAccessToken
		if accessToken == "" && !b.ClearSecret {
			if sameChannel && prevHasSecret {
				if !endpointSame {
					writeError(w, http.StatusBadRequest, "api_key_required", "access token is required when changing the server URL or topic (or clear it)")
					return
				}
				if !prevSecOK {
					writeError(w, http.StatusBadRequest, "api_key_required", "access token must be re-entered")
					return
				}
				accessToken = prevSec.AccessToken
				keepSealedOnly = prevFingerprint != "" && s.vault != nil && s.vault.IsCurrentFingerprint(prevFingerprint)
			} else if endpointSame && !prevHasSecret && prevSecOK && newTopic == "" {
				keepSealedOnly = prevFingerprint != "" && s.vault != nil && s.vault.IsCurrentFingerprint(prevFingerprint)
			}
		}
		target = notify.WebhookTarget{
			Channel:     ch,
			URL:         serverURL,
			Topic:       topic,
			AccessToken: accessToken,
		}
		sec = notify.WebhookSecrets{
			URL:         serverURL,
			Topic:       topic,
			AccessToken: accessToken,
		}
		nextCfg = &store.WebhookConfig{
			UserID:              uid,
			Channel:             ch,
			DisplayURL:          notify.MaskWebhookURL(ch, serverURL, ""),
			EndpointFingerprint: s.webhookEndpointFingerprint(ch, serverURL, topic),
			HasTopic:            true,
			HasSecret:           accessToken != "",
		}

	case notify.ChannelDingTalk, notify.ChannelFeishu:
		rawURL := strings.TrimSpace(b.URL)
		endpointSame := false
		if rawURL == "" {
			if sameChannel && prevSecOK && prevSec.URL != "" {
				rawURL = prevSec.URL
				endpointSame = true
			} else {
				writeError(w, http.StatusBadRequest, "bad_request", "webhook URL is required")
				return
			}
		} else {
			if err := validateBasicHTTPURL(rawURL); err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
			endpointSame = sameChannel && s.webhookEndpointUnchanged(ch, rawURL, "", prev, prevSec, prevSecOK)
		}
		signSecret := newSignSecret
		if signSecret == "" && !b.ClearSecret {
			if sameChannel && prevHasSecret {
				if !endpointSame {
					writeError(w, http.StatusBadRequest, "api_key_required", "signing secret is required when changing the webhook URL (or clear it)")
					return
				}
				if prevSecOK {
					signSecret = prevSec.SignSecret
					keepSealedOnly = prevFingerprint != "" && s.vault != nil && s.vault.IsCurrentFingerprint(prevFingerprint)
				}
			}
		}
		target = notify.WebhookTarget{
			Channel:    ch,
			URL:        rawURL,
			SignSecret: signSecret,
		}
		sec = notify.WebhookSecrets{
			URL:        rawURL,
			SignSecret: signSecret,
		}
		nextCfg = &store.WebhookConfig{
			UserID:              uid,
			Channel:             ch,
			DisplayURL:          notify.MaskWebhookURL(ch, rawURL, ""),
			EndpointFingerprint: s.webhookEndpointFingerprint(ch, rawURL, ""),
			HasSecret:           signSecret != "",
		}

	default: // generic, bark, wecom, slack, discord
		rawURL := strings.TrimSpace(b.URL)
		if rawURL == "" {
			if sameChannel && prevSecOK && prevSec.URL != "" {
				rawURL = prevSec.URL
				keepSealedOnly = prevFingerprint != "" && s.vault != nil && s.vault.IsCurrentFingerprint(prevFingerprint)
			} else {
				writeError(w, http.StatusBadRequest, "bad_request", "webhook URL is required")
				return
			}
		} else if err := validateBasicHTTPURL(rawURL); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		target = notify.WebhookTarget{
			Channel: ch,
			URL:     rawURL,
		}
		sec = notify.WebhookSecrets{
			URL: rawURL,
		}
		nextCfg = &store.WebhookConfig{
			UserID:              uid,
			Channel:             ch,
			DisplayURL:          notify.MaskWebhookURL(ch, rawURL, ""),
			EndpointFingerprint: s.webhookEndpointFingerprint(ch, rawURL, ""),
			HasSecret:           false,
		}
	}

	// Enforce administrator CORRAL_WEBHOOK_PREFIXES on the FINAL request URL.
	finalURL, err := target.FinalURL(time.Now())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if s.notifier.CheckWebhook(finalURL) != nil {
		writeError(w, http.StatusUnprocessableEntity, "webhook_not_allowed", "webhook URL is not allowed by the administrator")
		return
	}

	if keepSealedOnly && sameChannel && len(prev.Ciphertext) > 0 {
		if err := s.store.SaveWebhookConfigKeepSecret(r.Context(), nextCfg, prevChannelName, prevFingerprint, prevHasTopic, prevHasSecret, expectedVersion); err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "settings_conflict", "settings were modified elsewhere; please reopen and try again")
				return
			}
			s.internalError(w, r, err)
			return
		}
	} else {
		sealed, err := s.sealWebhookSecrets(uid, sec)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		nextCfg.Ciphertext = sealed.Ciphertext
		nextCfg.WrappedKey = sealed.WrappedKey
		nextCfg.KeyID = sealed.KeyID
		if err := s.store.SaveWebhookConfigVersioned(r.Context(), nextCfg, expectedVersion); err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeError(w, http.StatusConflict, "settings_conflict", "settings were modified elsewhere; please reopen and try again")
				return
			}
			s.internalError(w, r, err)
			return
		}
	}

	s.reconcileCorraldWatchForUser(uid)
	s.audit(r, "push.webhook.save", ch, nil)

	view, err := s.webhookConfigView(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, view)
}

// DELETE /api/push/webhook (SignedIn)
func (s *Server) apiDeletePushWebhook(w http.ResponseWriter, r *http.Request) {
	uid := currentUser(r).ID
	var expectedVersion *int64
	if qv := strings.TrimSpace(r.URL.Query().Get("version")); qv != "" {
		v, err := strconv.ParseInt(qv, 10, 64)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid version")
			return
		}
		expectedVersion = &v
	}
	if r.Body != nil && (r.ContentLength != 0 || strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")) {
		var b struct {
			Version *int64 `json:"version"`
		}
		if err := readJSON(r, &b); err != nil {
			if !errors.Is(err, io.EOF) || strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				writeError(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
		} else if b.Version != nil {
			if *b.Version < 0 {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid version")
				return
			}
			if expectedVersion != nil && *expectedVersion != *b.Version {
				writeError(w, http.StatusBadRequest, "bad_request", "conflicting version parameter")
				return
			}
			expectedVersion = b.Version
		}
	}
	var err error
	if expectedVersion != nil {
		err = s.store.DeleteWebhookConfigVersioned(r.Context(), uid, *expectedVersion)
	} else {
		err = s.store.DeleteWebhookConfig(r.Context(), uid)
	}
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, http.StatusConflict, "settings_conflict", "settings were modified elsewhere; please reopen and try again")
			return
		}
		s.internalError(w, r, err)
		return
	}
	s.reconcileCorraldWatchForUser(uid)
	s.audit(r, "push.webhook.delete", "", nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// GET /api/push/deliveries (SignedIn)
func (s *Server) apiGetPushDeliveries(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListPushDeliveries(r.Context(), currentUser(r).ID, store.MaxPushDeliveriesPerUser)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
