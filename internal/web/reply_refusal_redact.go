package web

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

const redactedToken = "[REDACTED]"

var (
	// Complete or truncated PEM private key blocks.
	reRedactPEMFull = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reRedactPEMOpen = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*$`)

	// Provider API keys / tokens by recognizable shape.
	reRedactOpenAIAnthropic = regexp.MustCompile(`\bsk-(?:proj-|ant-|live-|test-|svcacct-)?[A-Za-z0-9_-]{8,}`)
	reRedactGitHubClassic   = regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9_]{16,}`)
	reRedactGitHubFine      = regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`)
	reRedactSlack           = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`)
	reRedactAWSKey          = regexp.MustCompile(`\b(?:AKIA|ASIA|AIDA|AROA)[0-9A-Z]{16}\b`)
	reRedactGoogleKey       = regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{20,}`)
	reRedactOtherProvider   = regexp.MustCompile(`\b(?:glpat-[A-Za-z0-9_-]{16,}|npm_[A-Za-z0-9]{20,}|pypi-[A-Za-z0-9_-]{20,}|hf_[A-Za-z0-9]{20,})`)
	reRedactJWT             = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)

	// Authorization / Bearer / Basic tokens.
	reRedactAuthHeader = regexp.MustCompile(`(?i)\b(Bearer|Basic)([ \t]+)([A-Za-z0-9._~+/=-]{8,})`)

	// Credentials embedded in URLs: scheme://user:password@host
	reRedactURLCreds = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]{1,15}://)([^/\s:@"'<>]+):([^/\s@"'<>]+)@`)

	// Sensitive query parameters inside URLs.
	reRedactURLQuerySecret = regexp.MustCompile(`(?i)([?&](?:access_token|refresh_token|id_token|api_key|apikey|token|secret|password|passwd|pwd|client_secret|sig|signature|x-amz-signature|x-amz-credential|x-amz-security-token)=)([^&#\s"'<>]+)`)

	// Named secret key/value pairs in shell env assignments, headers, or configs.
	reRedactNamedKV = regexp.MustCompile(`(?i)\b([A-Z0-9_]*(?:password|passwd|passphrase|secret|api[_-]?key|access[_-]?key|private[_-]?key|auth[_-]?token|access[_-]?token|refresh[_-]?token|client[_-]?secret|session[_-]?token)|authorization)([ \t]*[:=][ \t]*)(?:(?:Bearer|Basic|Token)[ \t]+)?("[^"\r\n]*"|'[^'\r\n]*'|[^\s"'` + "`" + `,;)}\]]+)`)
)

// redactRefusalText masks common credentials, API keys, private key blocks,
// Bearer tokens, Corral launch tokens, and URL passwords before refusal
// diagnostics are persisted or exported.
func redactRefusalText(s string) string {
	if s == "" {
		return ""
	}
	s = redactPermLaunchTokens(s)
	if strings.Contains(s, "PRIVATE KEY-----") {
		s = reRedactPEMFull.ReplaceAllString(s, "[REDACTED PRIVATE KEY]")
		s = reRedactPEMOpen.ReplaceAllString(s, "[REDACTED PRIVATE KEY]")
	}
	s = reRedactURLCreds.ReplaceAllString(s, "${1}${2}:"+redactedToken+"@")
	s = reRedactURLQuerySecret.ReplaceAllString(s, "${1}"+redactedToken)
	s = reRedactAuthHeader.ReplaceAllString(s, "${1}${2}"+redactedToken)
	s = reRedactOpenAIAnthropic.ReplaceAllString(s, redactedToken)
	s = reRedactGitHubClassic.ReplaceAllString(s, redactedToken)
	s = reRedactGitHubFine.ReplaceAllString(s, redactedToken)
	s = reRedactSlack.ReplaceAllString(s, redactedToken)
	s = reRedactAWSKey.ReplaceAllString(s, redactedToken)
	s = reRedactGoogleKey.ReplaceAllString(s, redactedToken)
	s = reRedactOtherProvider.ReplaceAllString(s, redactedToken)
	s = reRedactJWT.ReplaceAllString(s, redactedToken)
	s = reRedactNamedKV.ReplaceAllStringFunc(s, func(match string) string {
		sub := reRedactNamedKV.FindStringSubmatch(match)
		if len(sub) < 4 {
			return match
		}
		key, sep, val := sub[1], sub[2], sub[3]
		if val == "" || val == redactedToken || val == `"`+redactedToken+`"` || val == `'`+redactedToken+`'` || val == "…" {
			return match
		}
		// Keep JSON/boolean/null placeholders intact when empty quotes or literal null.
		if val == `""` || val == `''` || strings.EqualFold(val, "null") || strings.EqualFold(val, "false") || strings.EqualFold(val, "true") {
			return match
		}
		if strings.HasPrefix(val, `"`) && strings.HasSuffix(val, `"`) {
			return key + sep + `"` + redactedToken + `"`
		}
		if strings.HasPrefix(val, `'`) && strings.HasSuffix(val, `'`) {
			return key + sep + `'` + redactedToken + `'`
		}
		return key + sep + redactedToken
	})
	return s
}

func isSensitiveJSONKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	switch k {
	case "password", "passwd", "pwd", "passphrase", "secret", "token",
		"api_key", "apikey", "access_key", "private_key", "client_secret",
		"access_token", "refresh_token", "id_token", "authorization",
		"auth_token", "cookie", "session_token", "launch_token", "launchtoken":
		return true
	}
	for _, suffix := range []string{"_password", "_secret", "_token", "_api_key", "_apikey", "_private_key", "_access_key"} {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

func redactJSONValue(v any) any {
	switch x := v.(type) {
	case string:
		return redactRefusalText(x)
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = redactJSONValue(elem)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if isSensitiveJSONKey(k) {
				if s, ok := val.(string); ok {
					if s == "" {
						out[k] = ""
					} else {
						out[k] = redactedToken
					}
					continue
				}
			}
			out[k] = redactJSONValue(val)
		}
		return out
	default:
		return v
	}
}

// redactRefusalJSON redacts secrets inside a JSON payload while preserving valid
// JSON structure. Non-JSON payloads fall back to string redaction wrapped as a
// JSON string.
func redactRefusalJSON(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		redacted := redactRefusalText(trimmed)
		b, _ := json.Marshal(redacted)
		return b
	}
	redacted := redactJSONValue(parsed)
	b, err := json.Marshal(redacted)
	if err != nil {
		return nil
	}
	return b
}

// truncateUTF8Bytes cuts s to at most maxBytes bytes without splitting a
// multi-byte UTF-8 rune.
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
