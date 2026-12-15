package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

// Supported notification webhook channel identifiers.
const (
	ChannelGeneric  = "generic"
	ChannelBark     = "bark"
	ChannelDingTalk = "dingtalk"
	ChannelWeCom    = "wecom"
	ChannelFeishu   = "feishu"
	ChannelTelegram = "telegram"
	ChannelNtfy     = "ntfy"
	ChannelSlack    = "slack"
	ChannelDiscord  = "discord"

	// DefaultTelegramBaseURL is the official Telegram Bot API origin.
	// It is NEVER exempted from CORRAL_WEBHOOK_PREFIXES.
	DefaultTelegramBaseURL = "https://api.telegram.org"

	// DefaultNtfyBaseURL is the default public ntfy server origin.
	// It is NEVER exempted from CORRAL_WEBHOOK_PREFIXES.
	DefaultNtfyBaseURL = "https://ntfy.sh"

	// WebhookEndpointFingerprintPurpose is the domain-separation purpose string
	// used with vault.Vault.Fingerprint to detect webhook URL/endpoint changes
	// without storing plaintext URL paths or query parameters in SQLite.
	WebhookEndpointFingerprintPurpose = "webhook-endpoint"
)

// AllWebhookChannels lists all supported webhook channel identifiers in UI order.
var AllWebhookChannels = []string{
	ChannelGeneric,
	ChannelBark,
	ChannelDingTalk,
	ChannelWeCom,
	ChannelFeishu,
	ChannelTelegram,
	ChannelNtfy,
	ChannelSlack,
	ChannelDiscord,
}

// ValidChannel reports whether ch is a supported webhook channel identifier.
func ValidChannel(ch string) bool {
	switch ch {
	case ChannelGeneric, ChannelBark, ChannelDingTalk, ChannelWeCom,
		ChannelFeishu, ChannelTelegram, ChannelNtfy, ChannelSlack, ChannelDiscord:
		return true
	default:
		return false
	}
}

// NormalizeChannel returns ch trimmed and lowercased, defaulting empty to ChannelGeneric.
func NormalizeChannel(ch string) string {
	s := strings.ToLower(strings.TrimSpace(ch))
	if s == "" {
		return ChannelGeneric
	}
	return s
}

// WebhookSecrets is the JSON structure encrypted with internal/vault inside
// user_webhook_config.ciphertext.
type WebhookSecrets struct {
	URL         string `json:"url,omitempty"`
	SignSecret  string `json:"sign_secret,omitempty"`
	BotToken    string `json:"bot_token,omitempty"`
	Topic       string `json:"topic,omitempty"`
	AccessToken string `json:"access_token,omitempty"`
}

// WebhookTarget holds the resolved, decrypted channel configuration used to
// construct an outgoing webhook HTTP request.
type WebhookTarget struct {
	Channel     string
	URL         string // full webhook URL, or base server URL for telegram/ntfy
	SignSecret  string // optional DingTalk / Feishu signing secret
	BotToken    string // Telegram bot token
	ChatID      string // Telegram chat_id
	Topic       string // ntfy topic
	AccessToken string // optional ntfy Bearer access token
}

// ValidateNtfyTopic validates an ntfy topic segment (single path segment, no
// slashes, query/fragment, dots, whitespace, or control chars).
func ValidateNtfyTopic(topic string) error {
	t := strings.TrimSpace(topic)
	if t == "" || len(t) > 128 {
		return errors.New("ntfy topic must be 1 to 128 characters")
	}
	if t == "." || t == ".." || strings.ContainsAny(t, "/\\?# \t\r\n") || strings.ContainsFunc(t, unicode.IsControl) {
		return errors.New("ntfy topic contains invalid characters")
	}
	return nil
}

// ValidateTelegramToken validates the basic syntax of a Telegram bot token
// so it cannot inject path segments, query parameters, or whitespace.
func ValidateTelegramToken(tok string) error {
	t := strings.TrimSpace(tok)
	if t == "" || len(t) > 256 {
		return errors.New("telegram bot token is required")
	}
	if strings.ContainsAny(t, "/\\?# \t\r\n@") || strings.ContainsFunc(t, unicode.IsControl) {
		return errors.New("telegram bot token contains invalid characters")
	}
	return nil
}

// ValidateTelegramChatID validates a Telegram chat_id (numeric ID or @username).
func ValidateTelegramChatID(chatID string) error {
	c := strings.TrimSpace(chatID)
	if c == "" || len(c) > 128 {
		return errors.New("telegram chat ID is required")
	}
	if strings.ContainsAny(c, " \t\r\n") || strings.ContainsFunc(c, unicode.IsControl) {
		return errors.New("telegram chat ID contains invalid characters")
	}
	return nil
}

// DingTalkSign computes the official DingTalk custom robot HMAC-SHA256
// signature for timestampMillis (Unix milliseconds).
// Official specification:
//
//	stringToSign = fmt.Sprintf("%d\n%s", timestampMillis, secret)
//	sign = url.QueryEscape(base64(HMAC-SHA256(key=secret, msg=stringToSign)))
func DingTalkSign(secret string, timestampMillis int64) (timestamp, signBase64, signEscaped string) {
	timestamp = strconv.FormatInt(timestampMillis, 10)
	stringToSign := timestamp + "\n" + secret
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(stringToSign))
	signBase64 = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	signEscaped = url.QueryEscape(signBase64)
	return timestamp, signBase64, signEscaped
}

// FeishuSign computes the official Feishu custom bot HMAC-SHA256 signature
// for timestampSec (Unix seconds).
// Official specification:
//
//	stringToSign = fmt.Sprintf("%d\n%s", timestampSec, secret)
//	sign = base64(HMAC-SHA256(key=stringToSign, msg=""))
func FeishuSign(secret string, timestampSec int64) (timestamp, signBase64 string) {
	timestamp = strconv.FormatInt(timestampSec, 10)
	stringToSign := timestamp + "\n" + secret
	mac := hmac.New(sha256.New, []byte(stringToSign))
	_, _ = mac.Write([]byte{})
	signBase64 = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return timestamp, signBase64
}

// FinalURL computes the exact HTTP request URL for target at time now.
// Every channel's final URL must still pass Notifier.CheckWebhook.
func (t WebhookTarget) FinalURL(now time.Time) (string, error) {
	ch := NormalizeChannel(t.Channel)
	switch ch {
	case ChannelTelegram:
		base := strings.TrimRight(strings.TrimSpace(t.URL), "/")
		if base == "" {
			base = DefaultTelegramBaseURL
		}
		if err := ValidateTelegramToken(t.BotToken); err != nil {
			return "", err
		}
		if _, err := url.Parse(base); err != nil {
			return "", err
		}
		return base + "/bot" + strings.TrimSpace(t.BotToken) + "/sendMessage", nil

	case ChannelNtfy:
		base := strings.TrimRight(strings.TrimSpace(t.URL), "/")
		if base == "" {
			base = DefaultNtfyBaseURL
		}
		if err := ValidateNtfyTopic(t.Topic); err != nil {
			return "", err
		}
		if _, err := url.Parse(base); err != nil {
			return "", err
		}
		return base + "/" + url.PathEscape(strings.TrimSpace(t.Topic)), nil

	case ChannelDingTalk:
		raw := strings.TrimSpace(t.URL)
		if raw == "" {
			return "", errors.New("webhook URL is required")
		}
		if strings.TrimSpace(t.SignSecret) == "" {
			return raw, nil
		}
		u, err := url.Parse(raw)
		if err != nil {
			return "", err
		}
		ts, signB64, _ := DingTalkSign(strings.TrimSpace(t.SignSecret), now.UnixMilli())
		q := u.Query()
		q.Set("timestamp", ts)
		q.Set("sign", signB64)
		u.RawQuery = q.Encode()
		return u.String(), nil

	default:
		raw := strings.TrimSpace(t.URL)
		if raw == "" {
			return "", errors.New("webhook URL is required")
		}
		return raw, nil
	}
}

// SafeTargetLabel returns a non-secret summary of the webhook destination
// suitable for storage in push_deliveries.target (protocol-less host:port only;
// never includes paths, topics, tokens, secrets, or query strings).
func (t WebhookTarget) SafeTargetLabel() string {
	ch := NormalizeChannel(t.Channel)
	raw := strings.TrimSpace(t.URL)
	if raw == "" {
		switch ch {
		case ChannelTelegram:
			raw = DefaultTelegramBaseURL
		case ChannelNtfy:
			raw = DefaultNtfyBaseURL
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ch
	}
	return clipRunes(strings.ToLower(u.Host), 80)
}

// WebhookEndpointFingerprintInput builds the canonical byte input hashed by
// vault.Vault.Fingerprint to detect any change to a channel's destination URL
// (including path segments, query credentials, or ntfy topic) without persisting
// the raw URL in plaintext.
func WebhookEndpointFingerprintInput(channel, rawURL, topic string) []byte {
	ch := NormalizeChannel(channel)
	raw := strings.TrimSpace(rawURL)
	switch ch {
	case ChannelTelegram:
		if raw == "" {
			raw = DefaultTelegramBaseURL
		}
		return []byte(ch + "\x00" + canonicalizeFingerprintURL(raw, true))
	case ChannelNtfy:
		if raw == "" {
			raw = DefaultNtfyBaseURL
		}
		return []byte(ch + "\x00" + canonicalizeFingerprintURL(raw, true) + "\x00" + strings.TrimSpace(topic))
	default:
		return []byte(ch + "\x00" + canonicalizeFingerprintURL(raw, false))
	}
}

func canonicalizeFingerprintURL(raw string, trimTrailingSlash bool) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return strings.TrimSpace(raw)
	}
	p := u.EscapedPath()
	if trimTrailingSlash {
		p = strings.TrimRight(p, "/")
	}
	out := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + p
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	return out
}

// WebhookServerURLSame reports whether two server base URLs for a channel
// (e.g. telegram or ntfy) refer to the same canonical base URL.
func WebhookServerURLSame(channel, rawA, rawB string) bool {
	ch := NormalizeChannel(channel)
	a, b := strings.TrimSpace(rawA), strings.TrimSpace(rawB)
	switch ch {
	case ChannelTelegram:
		if a == "" {
			a = DefaultTelegramBaseURL
		}
		if b == "" {
			b = DefaultTelegramBaseURL
		}
		return canonicalizeFingerprintURL(a, true) == canonicalizeFingerprintURL(b, true)
	case ChannelNtfy:
		if a == "" {
			a = DefaultNtfyBaseURL
		}
		if b == "" {
			b = DefaultNtfyBaseURL
		}
		return canonicalizeFingerprintURL(a, true) == canonicalizeFingerprintURL(b, true)
	default:
		return canonicalizeFingerprintURL(a, false) == canonicalizeFingerprintURL(b, false)
	}
}

// MigrateWebhookConfigs runs idempotently at startup (once Vault is available)
// to:
//  1. Atomically migrate any legacy plaintext user_settings.data.webhook URLs
//     into vault-sealed user_webhook_config rows (channel "generic") and remove
//     the plaintext field from user_settings.data. If at least one row was
//     migrated or cleaned, VACUUM + WAL checkpoint(TRUNCATE) is executed once
//     so old plaintext bytes do not remain in SQLite free pages or WAL frames.
//  2. Backfill origin-only display_url and current-key HMAC endpoint_fingerprint
//     on existing user_webhook_config rows (for example after master-key
//     rotation).
func MigrateWebhookConfigs(ctx context.Context, st *store.Store, v *vault.Vault, log *slog.Logger) error {
	if st == nil || v == nil {
		return nil
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	// 1. Migrate legacy plaintext user_settings.data.webhook rows.
	uids, err := st.ListUserIDsWithLegacyWebhook(ctx)
	if err != nil {
		return fmt.Errorf("list legacy webhook settings: %w", err)
	}
	cleanedCount := 0
	for _, uid := range uids {
		migrated, cleaned, err := st.MigrateLegacyWebhookForUser(ctx, uid, func(rawURL string) (*store.WebhookConfig, error) {
			raw, err := json.Marshal(WebhookSecrets{URL: rawURL})
			if err != nil {
				return nil, err
			}
			defer clear(raw)
			sealed, err := v.Seal(raw, webhookVaultAAD(uid))
			if err != nil {
				return nil, err
			}
			return &store.WebhookConfig{
				UserID:              uid,
				Channel:             ChannelGeneric,
				DisplayURL:          MaskWebhookURL(ChannelGeneric, rawURL, ""),
				EndpointFingerprint: v.Fingerprint(WebhookEndpointFingerprintPurpose, WebhookEndpointFingerprintInput(ChannelGeneric, rawURL, "")),
				HasSecret:           false,
				Ciphertext:          sealed.Ciphertext,
				WrappedKey:          sealed.WrappedKey,
				KeyID:               sealed.KeyID,
			}, nil
		})
		if err != nil {
			return fmt.Errorf("migrate legacy webhook for user %d: %w", uid, err)
		}
		if cleaned {
			cleanedCount++
		}
		if migrated {
			log.Info("migrated legacy plaintext webhook to encrypted channel config", "user", uid)
		}
	}
	if cleanedCount > 0 {
		if err := st.Vacuum(ctx); err != nil {
			return fmt.Errorf("vacuum after legacy webhook migration: %w", err)
		}
		log.Info("vacuumed database after cleaning legacy plaintext webhooks", "count", cleanedCount)
	}

	// 2. Backfill/sanitize display_url and endpoint_fingerprint for existing rows.
	cfgs, err := st.ListAllWebhookConfigs(ctx)
	if err != nil {
		return fmt.Errorf("list webhook configs: %w", err)
	}
	for _, cfg := range cfgs {
		if len(cfg.Ciphertext) == 0 {
			continue
		}
		needFP := cfg.EndpointFingerprint == "" || !v.IsCurrentFingerprint(cfg.EndpointFingerprint)
		needDisplay := cfg.DisplayURL == "" || !isOriginOnlyMaskedURL(cfg.DisplayURL)
		if !needFP && !needDisplay {
			continue
		}
		plain, err := v.Open(vault.Sealed{
			Ciphertext: cfg.Ciphertext,
			WrappedKey: cfg.WrappedKey,
			KeyID:      cfg.KeyID,
		}, webhookVaultAAD(cfg.UserID))
		if err != nil {
			// Unreadable row (e.g. rotated key without previous key) is already
			// reported by auditSecretsAtStartup; never block startup on it.
			continue
		}
		var sec WebhookSecrets
		uerr := json.Unmarshal(plain, &sec)
		clear(plain)
		if uerr != nil {
			continue
		}
		ch := NormalizeChannel(cfg.Channel)
		safeDisplay := MaskWebhookURL(ch, sec.URL, sec.Topic)
		fp := v.Fingerprint(WebhookEndpointFingerprintPurpose, WebhookEndpointFingerprintInput(ch, sec.URL, sec.Topic))
		if err := st.UpdateWebhookMetadata(ctx, cfg.UserID, safeDisplay, fp, cfg.Version); err != nil {
			return fmt.Errorf("update webhook metadata for user %d: %w", cfg.UserID, err)
		}
	}
	return nil
}

func isOriginOnlyMaskedURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return u.Path == "/••••"
}

// ResolveNoteURL builds the absolute public URL for noteURL when publicURL is
// configured (CORRAL_PUBLIC_URL). fullAbsURL is non-empty only when an absolute
// http(s) URL is available; genericURL falls back to noteURL for backward
// compatibility with generic JSON webhooks when publicURL is empty.
func ResolveNoteURL(publicURL, noteURL string) (fullAbsURL, genericURL string) {
	u := strings.TrimSpace(noteURL)
	if u == "" {
		return "", ""
	}
	lower := strings.ToLower(u)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return u, u
	}
	base := strings.TrimRight(strings.TrimSpace(publicURL), "/")
	if base != "" {
		baseLower := strings.ToLower(base)
		if strings.HasPrefix(baseLower, "http://") || strings.HasPrefix(baseLower, "https://") {
			if !strings.HasPrefix(u, "/") {
				u = "/" + u
			}
			full := base + u
			return full, full
		}
	}
	return "", u
}

func openInCorralLabel(zh bool) string {
	if zh {
		return "在 Corral 中打开"
	}
	return "Open in Corral"
}

func encodeNtfyTitleHeader(title string) string {
	clean := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(strings.TrimSpace(title))
	if clean == "" {
		return ""
	}
	asciiOnly := true
	for i := 0; i < len(clean); i++ {
		if clean[i] < 0x20 || clean[i] >= 0x7f {
			asciiOnly = false
			break
		}
	}
	if asciiOnly {
		return clean
	}
	// Official ntfy docs: non-ASCII HTTP header values must use RFC 2047 encoding.
	return mime.BEncoding.Encode("UTF-8", clean)
}

func escapeSlackMrkdwn(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func clipUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const ellipsis = "…"
	if maxBytes <= len(ellipsis) {
		return s[:maxBytes]
	}
	limit := maxBytes - len(ellipsis)
	i := limit
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + ellipsis
}

// BuildWebhookRequest builds the channel-specific HTTP POST request for note
// according to each provider's official API specification.
func BuildWebhookRequest(ctx context.Context, target WebhookTarget, note Note, publicURL string, zh bool, now time.Time) (*http.Request, error) {
	ch := NormalizeChannel(target.Channel)
	reqURL, err := target.FinalURL(now)
	if err != nil {
		return nil, err
	}

	// Preserve the exact pre-multi-channel baseline contract for generic JSON:
	// raw title/body (no trimming or fallback), original relative note.URL, and
	// exact Content-Type: application/json.
	if ch == ChannelGeneric {
		gTitle, gText := note.Title, note.Body
		if zh && note.TitleZh != "" {
			gTitle, gText = note.TitleZh, note.BodyZh
		}
		bodyBytes, err := json.Marshal(map[string]string{
			"title": gTitle,
			"body":  gText,
			"url":   note.URL,
		})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	}

	title, text := strings.TrimSpace(note.Title), strings.TrimSpace(note.Body)
	if zh && strings.TrimSpace(note.TitleZh) != "" {
		title = strings.TrimSpace(note.TitleZh)
		text = strings.TrimSpace(note.BodyZh)
	}
	if title == "" {
		title = "Corral"
	}
	fullURL, _ := ResolveNoteURL(publicURL, note.URL)
	linkLabel := openInCorralLabel(zh)

	var (
		bodyBytes   []byte
		contentType = "application/json; charset=utf-8"
		headers     = http.Header{}
	)

	switch ch {
	case ChannelBark:
		barkBody := text
		if barkBody == "" {
			barkBody = title
		}
		payload := map[string]any{
			"title": title,
			"body":  barkBody,
			"group": "Corral",
		}
		if fullURL != "" {
			payload["url"] = fullURL
		}
		if note.Quiet {
			payload["level"] = "passive"
		}
		bodyBytes, err = json.Marshal(payload)

	case ChannelDingTalk:
		var md strings.Builder
		md.WriteString("### ")
		md.WriteString(title)
		if text != "" {
			md.WriteString("\n\n")
			md.WriteString(text)
		}
		if fullURL != "" {
			md.WriteString("\n\n[")
			md.WriteString(linkLabel)
			md.WriteString("](")
			md.WriteString(fullURL)
			md.WriteString(")")
		}
		bodyBytes, err = json.Marshal(map[string]any{
			"msgtype": "markdown",
			"markdown": map[string]string{
				"title": title,
				"text":  md.String(),
			},
		})

	case ChannelWeCom:
		var md strings.Builder
		md.WriteString("### ")
		md.WriteString(title)
		if text != "" {
			md.WriteString("\n")
			md.WriteString(text)
		}
		if fullURL != "" {
			md.WriteString("\n[")
			md.WriteString(linkLabel)
			md.WriteString("](")
			md.WriteString(fullURL)
			md.WriteString(")")
		}
		bodyBytes, err = json.Marshal(map[string]any{
			"msgtype": "markdown",
			"markdown": map[string]string{
				"content": clipUTF8Bytes(md.String(), 4096),
			},
		})

	case ChannelFeishu:
		rows := make([][]map[string]string, 0, 3)
		if text != "" {
			for _, line := range strings.Split(text, "\n") {
				line = strings.TrimSpace(line)
				if line != "" {
					rows = append(rows, []map[string]string{{"tag": "text", "text": line}})
				}
			}
		}
		if fullURL != "" {
			rows = append(rows, []map[string]string{{"tag": "a", "text": linkLabel, "href": fullURL}})
		}
		if len(rows) == 0 {
			rows = append(rows, []map[string]string{{"tag": "text", "text": title}})
		}
		langKey := "en_us"
		if zh {
			langKey = "zh_cn"
		}
		payload := map[string]any{
			"msg_type": "post",
			"content": map[string]any{
				"post": map[string]any{
					langKey: map[string]any{
						"title":   title,
						"content": rows,
					},
				},
			},
		}
		if sec := strings.TrimSpace(target.SignSecret); sec != "" {
			ts, sign := FeishuSign(sec, now.Unix())
			payload["timestamp"] = ts
			payload["sign"] = sign
		}
		bodyBytes, err = json.Marshal(payload)

	case ChannelTelegram:
		if err := ValidateTelegramChatID(target.ChatID); err != nil {
			return nil, err
		}
		var sb strings.Builder
		sb.WriteString("<b>")
		sb.WriteString(html.EscapeString(title))
		sb.WriteString("</b>")
		if text != "" {
			sb.WriteString("\n")
			sb.WriteString(html.EscapeString(text))
		}
		if fullURL != "" {
			sb.WriteString("\n<a href=\"")
			sb.WriteString(html.EscapeString(fullURL))
			sb.WriteString("\">")
			sb.WriteString(html.EscapeString(linkLabel))
			sb.WriteString("</a>")
		}
		payload := map[string]any{
			"chat_id":    strings.TrimSpace(target.ChatID),
			"text":       clipRunes(sb.String(), 4096),
			"parse_mode": "HTML",
			"link_preview_options": map[string]bool{
				"is_disabled": true,
			},
		}
		if note.Quiet {
			payload["disable_notification"] = true
		}
		bodyBytes, err = json.Marshal(payload)

	case ChannelNtfy:
		contentType = "text/plain; charset=utf-8"
		plain := text
		if plain == "" {
			plain = title
		}
		bodyBytes = []byte(plain)
		if hdrTitle := encodeNtfyTitleHeader(title); hdrTitle != "" {
			headers.Set("Title", hdrTitle)
		}
		if fullURL != "" {
			headers.Set("Click", fullURL)
		}
		if tok := strings.TrimSpace(target.AccessToken); tok != "" {
			headers.Set("Authorization", "Bearer "+tok)
		}

	case ChannelSlack:
		var sb strings.Builder
		sb.WriteString("*")
		sb.WriteString(escapeSlackMrkdwn(title))
		sb.WriteString("*")
		if text != "" {
			sb.WriteString("\n")
			sb.WriteString(escapeSlackMrkdwn(text))
		}
		if fullURL != "" {
			sb.WriteString("\n<")
			sb.WriteString(fullURL)
			sb.WriteString("|")
			sb.WriteString(escapeSlackMrkdwn(linkLabel))
			sb.WriteString(">")
		}
		bodyBytes, err = json.Marshal(map[string]string{
			"text": sb.String(),
		})

	case ChannelDiscord:
		var sb strings.Builder
		sb.WriteString("**")
		sb.WriteString(title)
		sb.WriteString("**")
		if text != "" {
			sb.WriteString("\n")
			sb.WriteString(text)
		}
		if fullURL != "" {
			sb.WriteString("\n[")
			sb.WriteString(linkLabel)
			sb.WriteString("](")
			sb.WriteString(fullURL)
			sb.WriteString(")")
		}
		bodyBytes, err = json.Marshal(map[string]string{
			"content": clipRunes(sb.String(), 2000),
		})

	default:
		return nil, fmt.Errorf("unsupported webhook channel %q", target.Channel)
	}
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	return req, nil
}

// CheckWebhookResponse evaluates HTTP status and channel-specific numeric JSON
// error codes returned by known providers (DingTalk, WeCom, Feishu, Telegram,
// Bark). It NEVER persists or returns upstream free-text error messages or
// response bodies so echoed credentials or signatures can never leak into logs
// or push_deliveries.
func CheckWebhookResponse(channel string, statusCode int, body []byte) (bool, string) {
	ch := NormalizeChannel(channel)
	providerCode := extractProviderErrorCode(ch, body)
	if statusCode < 200 || statusCode >= 300 {
		if providerCode != "" {
			return false, fmt.Sprintf("HTTP %d (%s)", statusCode, providerCode)
		}
		return false, fmt.Sprintf("HTTP %d", statusCode)
	}
	if providerCode != "" {
		return false, fmt.Sprintf("HTTP %d (%s)", statusCode, providerCode)
	}
	return true, ""
}

func extractProviderErrorCode(ch string, body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	switch ch {
	case ChannelDingTalk, ChannelWeCom:
		var r struct {
			ErrCode int `json:"errcode"`
		}
		if json.Unmarshal(trimmed, &r) == nil && r.ErrCode != 0 {
			return fmt.Sprintf("errcode %d", r.ErrCode)
		}
	case ChannelFeishu:
		var r struct {
			Code       int `json:"code"`
			StatusCode int `json:"StatusCode"`
		}
		if json.Unmarshal(trimmed, &r) == nil {
			code := r.Code
			if code == 0 {
				code = r.StatusCode
			}
			if code != 0 {
				return fmt.Sprintf("code %d", code)
			}
		}
	case ChannelTelegram:
		var r struct {
			OK        *bool `json:"ok"`
			ErrorCode int   `json:"error_code"`
		}
		if json.Unmarshal(trimmed, &r) == nil && r.OK != nil && !*r.OK {
			if r.ErrorCode != 0 {
				return fmt.Sprintf("error_code %d", r.ErrorCode)
			}
			return "error"
		}
	case ChannelBark:
		var r struct {
			Code int `json:"code"`
		}
		if json.Unmarshal(trimmed, &r) == nil && r.Code != 0 && r.Code != 200 {
			return fmt.Sprintf("code %d", r.Code)
		}
	}
	return ""
}

// Masking & Error Classification -----------------------------------------

// MaskWebhookURL produces a safe display URL containing ONLY scheme, host,
// optional port, and a fixed "/••••" path placeholder ("scheme://host/••••").
// It never retains any path segment, query parameter name/value, topic, or
// trailing characters from credentials.
func MaskWebhookURL(channel, rawURL, _ string) string {
	ch := NormalizeChannel(channel)
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		switch ch {
		case ChannelTelegram:
			raw = DefaultTelegramBaseURL
		case ChannelNtfy:
			raw = DefaultNtfyBaseURL
		default:
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "••••"
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + "/••••"
}

// ClassifyTransportError maps a Go HTTP/transport error to a fixed local error
// category without retaining upstream text, URLs, paths, or credentials.
func ClassifyTransportError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, http.ErrUseLastResponse) {
		return "redirect_blocked"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timeout"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns_error"
	}
	var (
		x509Unk  x509.UnknownAuthorityError
		x509Host x509.HostnameError
		x509Cert x509.CertificateInvalidError
		x509Sys  x509.SystemRootsError
		tlsRec   tls.RecordHeaderError
		tlsAlert tls.AlertError
	)
	if errors.As(err, &x509Unk) || errors.As(err, &x509Host) || errors.As(err, &x509Cert) ||
		errors.As(err, &x509Sys) || errors.As(err, &tlsRec) || errors.As(err, &tlsAlert) {
		return "tls_error"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return "connection_error"
	}
	return "request_failed"
}

// SummarizeUserAgent turns a browser User-Agent string into a concise,
// human-readable device label for the delivery log.
func SummarizeUserAgent(ua string) string {
	s := strings.TrimSpace(ua)
	if s == "" {
		return "Browser"
	}
	low := strings.ToLower(s)
	browser := "Browser"
	switch {
	case strings.Contains(low, "edg/") || strings.Contains(low, "edgios") || strings.Contains(low, "edga"):
		browser = "Edge"
	case strings.Contains(low, "firefox") || strings.Contains(low, "fxios"):
		browser = "Firefox"
	case strings.Contains(low, "crios") || (strings.Contains(low, "chrome") && !strings.Contains(low, "chromium")):
		browser = "Chrome"
	case strings.Contains(low, "safari") && !strings.Contains(low, "chrome"):
		browser = "Safari"
	}
	osName := ""
	switch {
	case strings.Contains(low, "iphone"):
		osName = "iPhone"
	case strings.Contains(low, "ipad"):
		osName = "iPad"
	case strings.Contains(low, "android"):
		osName = "Android"
	case strings.Contains(low, "mac os x") || strings.Contains(low, "macintosh"):
		osName = "macOS"
	case strings.Contains(low, "windows"):
		osName = "Windows"
	case strings.Contains(low, "linux"):
		osName = "Linux"
	}
	if osName != "" {
		return browser + " · " + osName
	}
	if browser != "Browser" {
		return browser
	}
	return clipRunes(s, 40)
}

// Title-Only Privacy Redaction -------------------------------------------

// trustedTitleOnlyProgram maps only recognized, server-classified agent program
// identifiers to their canonical display names. User-controlled strings (pane
// labels, session titles, workspace names, first prompts, hostnames) are never
// accepted here.
func trustedTitleOnlyProgram(agent string) (en, zh string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "claude", "claude code":
		return "Claude Code", "Claude Code", true
	case "codex":
		return "Codex", "Codex", true
	case "opencode":
		return "OpenCode", "OpenCode", true
	case "gemini", "gemini cli":
		return "Gemini CLI", "Gemini CLI", true
	case "agy", "antigravity", "antigravity cli":
		return "Antigravity CLI", "Antigravity CLI", true
	case "devin", "devin-cli":
		return "Devin", "Devin", true
	case "pi", "pi-coding-agent":
		return "pi", "pi", true
	default:
		return "", "", false
	}
}

// ApplyTitleOnly completely rebuilds note from fixed status copy and either a
// trusted agent program name (Claude Code, Codex, etc.) or "Corral". It never
// retains original titles, bodies, pane labels, session titles, workspace
// names, prompts, commands, Host, Parent, Targets, Detail, Actions, or Answer,
// while preserving Corral's internal navigation URL and delivery metadata.
// Safe to call on Web Push, Webhook, summary, and corrald notes; idempotent.
func ApplyTitleOnly(note Note) Note {
	if note.Kind == "test" {
		return note
	}

	out := Note{
		URL:          note.URL,
		Tag:          note.Tag,
		Quiet:        note.Quiet,
		Kind:         note.Kind,
		Replace:      note.Replace,
		Distinct:     note.Distinct,
		SummaryKind:  note.SummaryKind,
		Subagent:     note.Subagent,
		HeldToken:    note.HeldToken,
		SummaryCount: note.SummaryCount,
		Seq:          note.Seq,
		Badge:        note.Badge,
		BadgeFor:     note.BadgeFor,
		At:           note.At,
	}

	if note.Tag == "summary" {
		if note.Kind == "failed" {
			out.Title = "Stopped with an error: Corral"
			out.TitleZh = "出错停止：Corral"
			if note.SummaryCount > 1 {
				out.Body = fmt.Sprintf("%d agents stopped with an error.", note.SummaryCount)
				out.BodyZh = fmt.Sprintf("%d 个智能体出错停止。", note.SummaryCount)
			} else {
				out.Body = "An agent stopped with an error."
				out.BodyZh = "有智能体出错停止。"
			}
		} else {
			out.Title = "Needs your attention: Corral"
			out.TitleZh = "需要你处理：Corral"
			if note.SummaryCount > 1 {
				out.Body = fmt.Sprintf("%d agents need your attention.", note.SummaryCount)
				out.BodyZh = fmt.Sprintf("%d 个智能体需要你处理。", note.SummaryCount)
			} else {
				out.Body = "An agent needs your attention."
				out.BodyZh = "有智能体需要你处理。"
			}
		}
		return out
	}

	actorEn, actorZh := "Corral", "Corral"
	if progEn, progZh, ok := trustedTitleOnlyProgram(note.Agent); ok {
		actorEn, actorZh = progEn, progZh
		out.Agent, out.AgentZh = progEn, progZh
	}

	var actionEn, actionZh, bodyEn, bodyZh string
	switch note.Kind {
	case "needs":
		actionEn, actionZh = "Needs your attention", "需要你处理"
		bodyEn = actorEn + " needs your attention."
		bodyZh = actorZh + " 需要你处理。"
	case "failed":
		actionEn, actionZh = "Stopped with an error", "出错停止"
		bodyEn = actorEn + " stopped with an error."
		bodyZh = actorZh + " 出错停止。"
	case "done":
		actionEn, actionZh = "Done", "已完成"
		bodyEn = actorEn + " finished."
		bodyZh = actorZh + " 已完成。"
	case "handled":
		actionEn, actionZh = "Handled", "已处理"
		bodyEn = actorEn + " was handled."
		bodyZh = actorZh + " 已处理。"
	case "session_ended":
		actionEn, actionZh = "Session ended", "会话已结束"
		bodyEn = actorEn + " session ended."
		bodyZh = actorZh + " 会话已结束。"
	case "diagnostic":
		actionEn, actionZh = "Diagnostic alert", "诊断提醒"
		bodyEn = actorEn + " reported a diagnostic alert."
		bodyZh = actorZh + " 有新的诊断提醒。"
	default:
		actionEn, actionZh = "Notification", "新提醒"
		bodyEn = actorEn + " has a new alert."
		bodyZh = actorZh + " 有新提醒。"
	}

	out.Title = actionEn + ": " + actorEn
	out.TitleZh = actionZh + "：" + actorZh
	out.Body = bodyEn
	out.BodyZh = bodyZh
	return out
}
