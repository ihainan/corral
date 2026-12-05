package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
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
	return s.vault.Seal(raw, webhookKeyAAD(userID))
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

func webhookEndpointBase(channel, rawURL, topic string) string {
	ch := notify.NormalizeChannel(channel)
	switch ch {
	case notify.ChannelTelegram:
		b, err := normalizeServerBaseURL(rawURL, notify.DefaultTelegramBaseURL)
		if err != nil {
			return notify.DefaultTelegramBaseURL
		}
		return b
	case notify.ChannelNtfy:
		b, err := normalizeServerBaseURL(rawURL, notify.DefaultNtfyBaseURL)
		if err != nil {
			return notify.DefaultNtfyBaseURL
		}
		if t := strings.TrimSpace(topic); t != "" {
			return b + "/" + t
		}
		return b
	default:
		u, err := url.Parse(strings.TrimSpace(rawURL))
		if err != nil || u.Host == "" {
			return ""
		}
		return u.Scheme + "://" + strings.ToLower(u.Host) + u.EscapedPath()
	}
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

func (s *Server) clearLegacyWebhookSetting(ctx context.Context, userID int64) {
	_ = s.store.MergeUserSettings(ctx, userID, func(old string) (string, error) {
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(old), &obj) != nil || obj == nil {
			return old, nil
		}
		if _, exists := obj["webhook"]; !exists {
			return old, nil
		}
		delete(obj, "webhook")
		out, err := json.Marshal(obj)
		if err != nil {
			return "", err
		}
		return string(out), nil
	})
}

func (s *Server) webhookStatusSummary(ctx context.Context, userID int64) (configured bool, channel string, maskedURL string) {
	if s.notifier == nil || !s.notifier.WebhooksEnabled() {
		return false, "", ""
	}
	cfg, err := s.store.WebhookConfigOf(ctx, userID)
	if err == nil && cfg != nil && cfg.HasSaved {
		return true, notify.NormalizeChannel(cfg.Channel), cfg.DisplayURL
	}
	if legacy := s.legacyWebhookURL(ctx, userID); legacy != "" {
		return true, notify.ChannelGeneric, notify.MaskWebhookURL(notify.ChannelGeneric, legacy, "")
	}
	return false, "", ""
}

func (s *Server) webhookConfigView(ctx context.Context, userID int64) (map[string]any, error) {
	webhooksOn := s.notifier != nil && s.notifier.WebhooksEnabled()
	prefixes := []string{}
	if s.notifier != nil {
		prefixes = s.notifier.WebhookPrefixes()
	}
	out := map[string]any{
		"enabled":          webhooksOn,
		"webhook_prefixes": prefixes,
		"configured":       false,
		"channel":          notify.ChannelGeneric,
		"masked_url":       "",
		"server_url":       "",
		"chat_id":          "",
		"topic":            "",
		"has_url":          false,
		"has_secret":       false,
		"legacy":           false,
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
		out["configured"] = true
		out["channel"] = ch
		out["masked_url"] = cfg.DisplayURL
		out["chat_id"] = cfg.ChatID
		out["topic"] = cfg.Topic
		out["has_url"] = cfg.DisplayURL != ""
		out["has_secret"] = cfg.HasSecret
		switch ch {
		case notify.ChannelTelegram:
			base := cfg.EndpointBase
			if base == "" {
				base = notify.DefaultTelegramBaseURL
			}
			out["server_url"] = base
		case notify.ChannelNtfy:
			base := cfg.EndpointBase
			if cfg.Topic != "" && strings.HasSuffix(base, "/"+cfg.Topic) {
				base = strings.TrimSuffix(base, "/"+cfg.Topic)
			}
			if base == "" {
				base = notify.DefaultNtfyBaseURL
			}
			out["server_url"] = base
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
			"enabled":          false,
			"webhook_prefixes": []string{},
			"configured":       false,
			"channel":          notify.ChannelGeneric,
			"masked_url":       "",
			"server_url":       "",
			"chat_id":          "",
			"topic":            "",
			"has_url":          false,
			"has_secret":       false,
			"legacy":           false,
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
		prevHasSecret   = prev != nil && prev.HasSaved && prev.HasSecret
		prevEndBase     = ""
		prevChannelName = ""
	)
	if prev != nil && prev.HasSaved {
		prevEndBase = prev.EndpointBase
		prevChannelName = notify.NormalizeChannel(prev.Channel)
	}

	switch ch {
	case notify.ChannelTelegram:
		serverURL, err := normalizeServerBaseURL(b.ServerURL, notify.DefaultTelegramBaseURL)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		chatID := strings.TrimSpace(b.ChatID)
		if err := notify.ValidateTelegramChatID(chatID); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		botToken := newBotToken
		if botToken == "" {
			if sameChannel && prevHasSecret {
				if serverURL != prevEndBase {
					writeError(w, http.StatusBadRequest, "api_key_required", "bot token is required when changing the server URL")
					return
				}
				if !prevSecOK || prevSec.BotToken == "" {
					writeError(w, http.StatusBadRequest, "api_key_required", "bot token must be re-entered")
					return
				}
				botToken = prevSec.BotToken
				keepSealedOnly = true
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
			UserID:       uid,
			Channel:      ch,
			DisplayURL:   notify.MaskWebhookURL(ch, serverURL, ""),
			EndpointBase: serverURL,
			ChatID:       chatID,
			HasSecret:    true,
		}

	case notify.ChannelNtfy:
		serverURL, err := normalizeServerBaseURL(b.ServerURL, notify.DefaultNtfyBaseURL)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		topic := strings.TrimSpace(b.Topic)
		if err := notify.ValidateNtfyTopic(topic); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		endBase := serverURL + "/" + topic
		accessToken := newAccessToken
		if accessToken == "" && !b.ClearSecret {
			if sameChannel && prevHasSecret {
				if endBase != prevEndBase {
					writeError(w, http.StatusBadRequest, "api_key_required", "access token is required when changing the server URL or topic (or clear it)")
					return
				}
				if prevSecOK {
					accessToken = prevSec.AccessToken
					keepSealedOnly = true
				}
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
			AccessToken: accessToken,
		}
		nextCfg = &store.WebhookConfig{
			UserID:       uid,
			Channel:      ch,
			DisplayURL:   notify.MaskWebhookURL(ch, serverURL, topic),
			EndpointBase: endBase,
			Topic:        topic,
			HasSecret:    accessToken != "",
		}

	case notify.ChannelDingTalk, notify.ChannelFeishu:
		rawURL := strings.TrimSpace(b.URL)
		urlChanged := false
		if rawURL == "" {
			if sameChannel && prevSecOK && prevSec.URL != "" {
				rawURL = prevSec.URL
			} else {
				writeError(w, http.StatusBadRequest, "bad_request", "webhook URL is required")
				return
			}
		} else {
			if err := validateBasicHTTPURL(rawURL); err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
			if sameChannel && prevSecOK {
				urlChanged = rawURL != prevSec.URL
			} else {
				urlChanged = true
			}
		}
		signSecret := newSignSecret
		if signSecret == "" && !b.ClearSecret {
			if sameChannel && prevHasSecret {
				if urlChanged {
					writeError(w, http.StatusBadRequest, "api_key_required", "signing secret is required when changing the webhook URL (or clear it)")
					return
				}
				if prevSecOK {
					signSecret = prevSec.SignSecret
					keepSealedOnly = !urlChanged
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
			UserID:       uid,
			Channel:      ch,
			DisplayURL:   notify.MaskWebhookURL(ch, rawURL, ""),
			EndpointBase: webhookEndpointBase(ch, rawURL, ""),
			HasSecret:    signSecret != "",
		}

	default: // generic, bark, wecom, slack, discord
		rawURL := strings.TrimSpace(b.URL)
		if rawURL == "" {
			if sameChannel && prevSecOK && prevSec.URL != "" {
				rawURL = prevSec.URL
				keepSealedOnly = true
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
			UserID:       uid,
			Channel:      ch,
			DisplayURL:   notify.MaskWebhookURL(ch, rawURL, ""),
			EndpointBase: webhookEndpointBase(ch, rawURL, ""),
			HasSecret:    false,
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
		if err := s.store.SaveWebhookConfigKeepSecret(r.Context(), nextCfg, prevChannelName, prevEndBase, prevHasSecret); err != nil {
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
		if err := s.store.SaveWebhookConfig(r.Context(), nextCfg); err != nil {
			s.internalError(w, r, err)
			return
		}
	}

	// Clear any legacy plaintext webhook in users.settings.
	s.clearLegacyWebhookSetting(r.Context(), uid)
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
	if err := s.store.DeleteWebhookConfig(r.Context(), uid); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.clearLegacyWebhookSetting(r.Context(), uid)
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
