package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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
)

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
		return errors.New("Telegram bot token is required")
	}
	if strings.ContainsAny(t, "/\\?# \t\r\n@") || strings.ContainsFunc(t, unicode.IsControl) {
		return errors.New("Telegram bot token contains invalid characters")
	}
	return nil
}

// ValidateTelegramChatID validates a Telegram chat_id (numeric ID or @username).
func ValidateTelegramChatID(chatID string) error {
	c := strings.TrimSpace(chatID)
	if c == "" || len(c) > 128 {
		return errors.New("Telegram chat ID is required")
	}
	if strings.ContainsAny(c, " \t\r\n") || strings.ContainsFunc(c, unicode.IsControl) {
		return errors.New("Telegram chat ID contains invalid characters")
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
// suitable for storage in push_deliveries.target (never includes tokens,
// secrets, or query strings).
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
	host := strings.ToLower(u.Host)
	if ch == ChannelNtfy && strings.TrimSpace(t.Topic) != "" {
		return clipRunes(host+"/"+strings.TrimSpace(t.Topic), 80)
	}
	return clipRunes(host, 80)
}

// SecretsForRedaction returns every sensitive string associated with target
// so error messages and logs can scrub them completely.
func (t WebhookTarget) SecretsForRedaction() []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" {
			out = append(out, s)
		}
	}
	add(t.SignSecret)
	add(t.BotToken)
	add(t.AccessToken)
	if raw := strings.TrimSpace(t.URL); raw != "" {
		if u, err := url.Parse(raw); err == nil {
			for _, vals := range u.Query() {
				for _, v := range vals {
					if len(v) >= 4 {
						add(v)
					}
				}
			}
			segs := strings.Split(strings.Trim(u.Path, "/"), "/")
			if len(segs) > 0 {
				last := segs[len(segs)-1]
				if len(last) >= 8 && last != "send" && last != "push" && last != "sendMessage" {
					add(last)
				}
			}
		}
	}
	return out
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

	title, text := strings.TrimSpace(note.Title), strings.TrimSpace(note.Body)
	if zh && strings.TrimSpace(note.TitleZh) != "" {
		title = strings.TrimSpace(note.TitleZh)
		text = strings.TrimSpace(note.BodyZh)
	}
	if title == "" {
		title = "Corral"
	}
	fullURL, genericURL := ResolveNoteURL(publicURL, note.URL)
	linkLabel := openInCorralLabel(zh)

	var (
		bodyBytes   []byte
		contentType = "application/json; charset=utf-8"
		headers     = http.Header{}
	)

	switch ch {
	case ChannelGeneric:
		bodyBytes, err = json.Marshal(map[string]string{
			"title": title,
			"body":  text,
			"url":   genericURL,
		})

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

// CheckWebhookResponse evaluates HTTP status and channel-specific JSON error
// codes returned by providers such as DingTalk, WeCom, Feishu, Telegram, and Bark.
func CheckWebhookResponse(channel string, statusCode int, body []byte, secrets ...string) (bool, string) {
	ch := NormalizeChannel(channel)
	if statusCode < 200 || statusCode >= 300 {
		snippet := SanitizeDeliveryReason(string(body), secrets...)
		if snippet != "" {
			return false, clipRunes(fmt.Sprintf("HTTP %d: %s", statusCode, snippet), 200)
		}
		return false, fmt.Sprintf("HTTP %d", statusCode)
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return true, ""
	}
	switch ch {
	case ChannelDingTalk, ChannelWeCom:
		var r struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if json.Unmarshal(trimmed, &r) == nil && r.ErrCode != 0 {
			msg := SanitizeDeliveryReason(r.ErrMsg, secrets...)
			if msg != "" {
				return false, clipRunes(fmt.Sprintf("HTTP %d (errcode %d: %s)", statusCode, r.ErrCode, msg), 200)
			}
			return false, fmt.Sprintf("HTTP %d (errcode %d)", statusCode, r.ErrCode)
		}
	case ChannelFeishu:
		var r struct {
			Code       int    `json:"code"`
			Msg        string `json:"msg"`
			StatusCode int    `json:"StatusCode"`
			StatusMsg  string `json:"StatusMessage"`
		}
		if json.Unmarshal(trimmed, &r) == nil {
			code := r.Code
			msg := r.Msg
			if code == 0 && r.StatusCode != 0 {
				code = r.StatusCode
				msg = r.StatusMsg
			}
			if code != 0 {
				clean := SanitizeDeliveryReason(msg, secrets...)
				if clean != "" {
					return false, clipRunes(fmt.Sprintf("HTTP %d (code %d: %s)", statusCode, code, clean), 200)
				}
				return false, fmt.Sprintf("HTTP %d (code %d)", statusCode, code)
			}
		}
	case ChannelTelegram:
		var r struct {
			OK          *bool  `json:"ok"`
			ErrorCode   int    `json:"error_code"`
			Description string `json:"description"`
		}
		if json.Unmarshal(trimmed, &r) == nil && r.OK != nil && !*r.OK {
			desc := SanitizeDeliveryReason(r.Description, secrets...)
			if desc != "" {
				return false, clipRunes(fmt.Sprintf("HTTP %d (error %d: %s)", statusCode, r.ErrorCode, desc), 200)
			}
			return false, fmt.Sprintf("HTTP %d (error %d)", statusCode, r.ErrorCode)
		}
	case ChannelBark:
		var r struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(trimmed, &r) == nil && r.Code != 0 && r.Code != 200 {
			msg := SanitizeDeliveryReason(r.Message, secrets...)
			if msg != "" {
				return false, clipRunes(fmt.Sprintf("HTTP %d (code %d: %s)", statusCode, r.Code, msg), 200)
			}
			return false, fmt.Sprintf("HTTP %d (code %d)", statusCode, r.Code)
		}
	}
	return true, ""
}

// Masking & Sanitization -------------------------------------------------

func maskSecretSegment(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	r := []rune(s)
	if len(r) <= 8 {
		return "••••"
	}
	return "••••" + string(r[len(r)-4:])
}

// MaskWebhookURL produces a masked display URL for API responses and the UI.
// It never echoes plaintext access tokens, webhook keys, bot tokens, or
// sensitive path/query parameters.
func MaskWebhookURL(channel, rawURL, topic string) string {
	ch := NormalizeChannel(channel)
	raw := strings.TrimSpace(rawURL)
	if ch == ChannelTelegram {
		if raw == "" {
			raw = DefaultTelegramBaseURL
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return DefaultTelegramBaseURL + "/bot••••/sendMessage"
		}
		base := u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/")
		return base + "/bot••••/sendMessage"
	}
	if ch == ChannelNtfy {
		if raw == "" {
			raw = DefaultNtfyBaseURL
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return raw
		}
		base := u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/")
		if t := strings.TrimSpace(topic); t != "" {
			return base + "/" + t
		}
		return base
	}
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "••••"
	}

	// Mask query parameter values (preserving parameter names for clarity).
	maskedQuery := ""
	if u.RawQuery != "" {
		parts := strings.Split(u.RawQuery, "&")
		outParts := make([]string, 0, len(parts))
		for _, p := range parts {
			if p == "" {
				continue
			}
			k, v, hasEq := strings.Cut(p, "=")
			if !hasEq {
				outParts = append(outParts, k)
				continue
			}
			decV, err := url.QueryUnescape(v)
			if err != nil {
				decV = v
			}
			outParts = append(outParts, k+"="+maskSecretSegment(decV))
		}
		maskedQuery = strings.Join(outParts, "&")
	}

	// Mask sensitive path segments according to channel conventions.
	maskedPath := u.EscapedPath()
	segs := strings.Split(strings.TrimPrefix(maskedPath, "/"), "/")
	maskLastSeg := func() {
		if len(segs) > 0 && segs[len(segs)-1] != "" {
			segs[len(segs)-1] = maskSecretSegment(segs[len(segs)-1])
		}
	}
	switch ch {
	case ChannelBark:
		// https://api.day.app/<device_key> -> keep /push if exact, otherwise mask device key segment.
		if len(segs) > 0 && segs[len(segs)-1] != "" && !strings.EqualFold(segs[len(segs)-1], "push") {
			maskLastSeg()
		}
	case ChannelFeishu, ChannelDiscord:
		// .../hook/<token>, .../api/webhooks/<id>/<token>
		maskLastSeg()
	case ChannelSlack:
		// /services/<T>/<B>/<token> -> mask B and token
		if len(segs) >= 4 && segs[0] == "services" {
			segs[2] = "••••"
			segs[3] = maskSecretSegment(segs[3])
		} else {
			maskLastSeg()
		}
	case ChannelDingTalk, ChannelWeCom:
		// Credential is in query (?access_token= / ?key=); if path is non-standard and query empty, mask last segment.
		if maskedQuery == "" {
			maskLastSeg()
		}
	default: // ChannelGeneric
		// Mask the trailing path segment whenever present so path-embedded keys are never echoed.
		if len(segs) > 0 && segs[len(segs)-1] != "" {
			maskLastSeg()
		}
	}

	rebuiltPath := ""
	if maskedPath != "" {
		if strings.HasPrefix(maskedPath, "/") {
			rebuiltPath = "/" + strings.Join(segs, "/")
		} else {
			rebuiltPath = strings.Join(segs, "/")
		}
	}
	res := u.Scheme + "://" + u.Host + rebuiltPath
	if maskedQuery != "" {
		res += "?" + maskedQuery
	}
	return res
}

var (
	reDeliveryURL       = regexp.MustCompile(`(?i)\bhttps?://[^\s"'<>]+`)
	reTelegramBotSeg    = regexp.MustCompile(`/bot[^/\s?]+`)
	reSlackServiceSeg   = regexp.MustCompile(`/services/[^/\s?]+/[^/\s?]+/[^/\s?]+`)
	reDiscordHookSeg    = regexp.MustCompile(`/api/webhooks/[^/\s?]+/[^/\s?]+`)
	reFeishuHookSeg     = regexp.MustCompile(`/bot/v2/hook/[^/\s?]+`)
	reNamedSecretPair   = regexp.MustCompile(`(?i)\b(access_token|token|key|secret|sign|authorization|password)(\s*[:=]\s*)(?:(?:bearer|basic)\s+)?([^\s&"',;}\]]+)`)
	reBearerHeaderValue = regexp.MustCompile(`(?i)\bbearer\s+[^\s"',;}\]]+`)
)

// SanitizeDeliveryReason removes secrets, tokens, and URL query strings from
// an error or response snippet so nothing sensitive is ever written to logs or
// push_deliveries.
func SanitizeDeliveryReason(raw string, secrets ...string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for _, sec := range secrets {
		sec = strings.TrimSpace(sec)
		if len(sec) < 3 {
			continue
		}
		s = strings.ReplaceAll(s, sec, "***")
		if esc := url.QueryEscape(sec); esc != sec {
			s = strings.ReplaceAll(s, esc, "***")
		}
		if esc := url.PathEscape(sec); esc != sec {
			s = strings.ReplaceAll(s, esc, "***")
		}
	}
	s = reDeliveryURL.ReplaceAllStringFunc(s, func(rawU string) string {
		u, err := url.Parse(rawU)
		if err != nil || u.Host == "" {
			return "[redacted-url]"
		}
		p := u.EscapedPath()
		p = reTelegramBotSeg.ReplaceAllString(p, "/bot***")
		p = reSlackServiceSeg.ReplaceAllString(p, "/services/***")
		p = reDiscordHookSeg.ReplaceAllString(p, "/api/webhooks/***")
		p = reFeishuHookSeg.ReplaceAllString(p, "/bot/v2/hook/***")
		return u.Scheme + "://" + u.Host + p
	})
	s = reTelegramBotSeg.ReplaceAllString(s, "/bot***")
	s = reNamedSecretPair.ReplaceAllString(s, "$1$2***")
	s = reBearerHeaderValue.ReplaceAllString(s, "Bearer ***")
	s = strings.Join(strings.Fields(s), " ")
	return clipRunes(s, 200)
}

// SanitizeTransportError extracts a safe, human-readable transport failure
// reason without embedding the request URL (Go's *url.Error includes the full
// URL including query strings and path tokens).
func SanitizeTransportError(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return SanitizeDeliveryReason(ue.Err.Error(), secrets...)
	}
	return SanitizeDeliveryReason(err.Error(), secrets...)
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

var (
	rePathLike = regexp.MustCompile(`(?:^|[\s("'\x60])(?:~?/[A-Za-z0-9._/@-]+|[A-Za-z]:\\[A-Za-z0-9._\\-]+)`)
	reCodeLike = regexp.MustCompile("`|[;&|]{1,2}|\\$\\(|=>|==|!=|:=|\\{[^}]*\\}")
)

func looksLikePathOrCode(s string) bool {
	if s == "" {
		return false
	}
	return strings.ContainsAny(s, "/\\`") || rePathLike.MatchString(s) || reCodeLike.MatchString(s)
}

func safeTitleOnlyActor(note Note) (en, zh string) {
	pick := func(primary, fallback, def string) string {
		p := strings.TrimSpace(primary)
		f := strings.TrimSpace(fallback)
		if p != "" && !looksLikePathOrCode(p) {
			return clipRunes(p, 32)
		}
		if f != "" && !looksLikePathOrCode(f) {
			return clipRunes(f, 32)
		}
		return def
	}
	en = pick(note.Agent, note.Task, "Agent")
	zh = pick(note.AgentZh, note.TaskZh, "智能体")
	if zh == "智能体" && en != "Agent" {
		zh = en
	}
	if en == "Agent" && zh != "智能体" {
		en = zh
	}
	return en, zh
}

func sanitizeTitleOnlyHeading(rawTitle, actionEn, actor string, zh bool) string {
	t := strings.TrimSpace(rawTitle)
	if t == "" || looksLikePathOrCode(t) {
		if actor != "" {
			if zh {
				return actionEn + "：" + actor
			}
			return actionEn + ": " + actor
		}
		return actionEn
	}
	return t
}

// ApplyTitleOnly strips commands, code snippets, raw questions, file paths,
// rich details, and quick-action buttons from note while keeping a concise
// summary of which agent needs attention / finished / failed.
// Safe to call on both Web Push and Webhook notes; idempotent.
func ApplyTitleOnly(note Note) Note {
	if note.Kind == "test" {
		return note
	}
	out := note
	actorEn, actorZh := safeTitleOnlyActor(note)

	var (
		actionEn, actionZh string
		bodyEn, bodyZh     string
	)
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
	default:
		actionEn, actionZh = "Notification", "新提醒"
		bodyEn = actorEn + " has a new alert."
		bodyZh = actorZh + " 有新提醒。"
	}

	// Preserve non-path summary titles (e.g. "3 agents need you: ..."), or
	// fall back to a clean action + actor heading if the title contains paths/code.
	if note.Tag == "summary" {
		if looksLikePathOrCode(out.Title) {
			out.Title = actionEn
		}
		if looksLikePathOrCode(out.TitleZh) {
			out.TitleZh = actionZh
		}
	} else {
		out.Title = sanitizeTitleOnlyHeading(out.Title, actionEn, actorEn, false)
		out.TitleZh = sanitizeTitleOnlyHeading(out.TitleZh, actionZh, actorZh, true)
	}

	out.Body = bodyEn
	out.BodyZh = bodyZh
	out.Detail = ""
	out.DetailZh = ""
	out.Actions = nil
	out.Answer = ""
	return out
}
