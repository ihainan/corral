package speech

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	// Error codes matching .brief/contract.md.
	CodeNotConfigured = "speech_not_configured"
	CodeBadAudio      = "speech_bad_audio"
	CodeTooLong       = "speech_too_long"
	CodeQuotaExceeded = "speech_quota_exceeded"
	CodeBusy          = "speech_busy"
	CodeProviderAuth  = "speech_provider_auth"
	CodeProviderQuota = "speech_provider_quota"
	CodeUpstreamError = "speech_upstream_error"
	CodeTimeout       = "speech_timeout"

	// Limits.
	MaxAudioSeconds       = 120
	MaxRequestBodyBytes   = 4 << 20  // 4 MiB
	MaxChatAudioDataBytes = 10 << 20 // 10 MiB base64 limit (Bailian)
	MaxUpstreamRespBytes  = 256 << 10
	UpstreamTimeout       = 60 * time.Second
	MaxTermsRunes         = 400
)

// Conn is an immutable snapshot of a resolved speech recognition connection.
type Conn struct {
	Source     string // "org" or "user"
	ProviderID string // preset id or "custom"
	Adapter    string // AdapterChatAudio or AdapterOpenAICompat
	BaseURL    string
	Model      string
	APIKey     string
	AdminRules bool
}

// Request is one transcription request passed to an adapter.
type Request struct {
	WAV        []byte
	DurationMs int64
	Language   string // "auto", "zh", or "en"
	Terms      string // optional comma/newline-separated terms (<= 400 runes)
}

// CallError represents a classified upstream failure. Detail may hold raw
// transport or upstream error text for admin/self connection tests ONLY;
// it must never be returned to regular users or written to logs.
type CallError struct {
	Code           string
	HTTPStatus     int
	UpstreamStatus int
	Kind           string // "timeout", "dns", "conn_refused", "tls", "upstream_status", "invalid_response", "network", "too_large"
	Detail         string
	Err            error
}

func (e *CallError) Unwrap() error {
	return e.Err
}

func (e *CallError) Error() string {
	return e.UserMessage()
}

// UserMessage returns a safe, user-facing message that never leaks secrets,
// internal URLs, or upstream response bodies.
func (e *CallError) UserMessage() string {
	switch e.Code {
	case CodeTimeout:
		return "speech recognition timed out; please try again"
	case CodeTooLong:
		return "recording is too long; please shorten it and try again"
	case CodeBadAudio:
		return "invalid audio format; please try again"
	}
	switch e.Kind {
	case "upstream_status":
		switch {
		case e.UpstreamStatus == http.StatusUnauthorized || e.UpstreamStatus == http.StatusForbidden:
			return "speech recognition authentication failed; contact your administrator or check your API key"
		case e.UpstreamStatus == http.StatusPaymentRequired || e.Code == CodeProviderQuota:
			return "speech recognition account balance or quota is insufficient; contact your administrator or check your account"
		case e.UpstreamStatus == http.StatusTooManyRequests:
			return "speech recognition service is rate-limited; please try again later"
		case e.UpstreamStatus >= 500:
			return "speech recognition service is temporarily unavailable; please try again later"
		default:
			return "speech recognition service rejected the request"
		}
	case "invalid_response":
		return "speech recognition service returned an invalid response"
	default:
		return "failed to connect to speech recognition service; please try again later"
	}
}

// Transcriber executes a single transcription call against a speech provider.
type Transcriber interface {
	Transcribe(ctx context.Context, client *http.Client, conn Conn, req *Request) (string, error)
}

// Transcribe dispatches req to the adapter indicated by conn.Adapter
// (defaulting via AdapterForURL if conn.Adapter is empty).
func Transcribe(ctx context.Context, client *http.Client, conn Conn, req *Request) (string, error) {
	adapter := conn.Adapter
	if adapter == "" {
		adapter = AdapterForURL(conn.BaseURL)
	}
	switch adapter {
	case AdapterChatAudio:
		return (ChatAudioAdapter{}).Transcribe(ctx, client, conn, req)
	default:
		return (OpenAICompatAdapter{}).Transcribe(ctx, client, conn, req)
	}
}

// ChatAudioAdapter implements OpenAI-compatible POST {base}/chat/completions
// with input_audio base64 Data URI (used by Alibaba Bailian qwen3-asr-flash
// and reusable for Gemini / Qwen-Omni multimodal chat endpoints).
type ChatAudioAdapter struct{}

func chatCompletionsURL(baseURL string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("invalid base URL")
	}
	if strings.HasSuffix(u.Path, "/chat/completions") {
		return u.String(), nil
	}
	return url.JoinPath(u.String(), "chat", "completions")
}

func (ChatAudioAdapter) Transcribe(ctx context.Context, client *http.Client, conn Conn, req *Request) (string, error) {
	if client == nil {
		client = http.DefaultClient
	}
	const dataURIPrefix = "data:audio/wav;base64,"
	encLen := len(dataURIPrefix) + base64.StdEncoding.EncodedLen(len(req.WAV))
	if encLen > MaxChatAudioDataBytes {
		return "", &CallError{
			Code:       CodeTooLong,
			HTTPStatus: http.StatusRequestEntityTooLarge,
			Kind:       "too_large",
		}
	}

	endpoint, err := chatCompletionsURL(conn.BaseURL)
	if err != nil {
		return "", &CallError{
			Code:       CodeUpstreamError,
			HTTPStatus: http.StatusBadGateway,
			Kind:       "network",
			Detail:     err.Error(),
		}
	}

	dataURI := dataURIPrefix + base64.StdEncoding.EncodeToString(req.WAV)
	messages := make([]map[string]any, 0, 2)
	if terms := strings.TrimSpace(req.Terms); terms != "" {
		messages = append(messages, map[string]any{
			"role": "system",
			// DashScope's compatible mode rejects a plain-string system
			// content next to input_audio (HTTP 400); use the typed array.
			"content": []map[string]any{{"type": "text", "text": terms}},
		})
	}
	messages = append(messages, map[string]any{
		"role": "user",
		"content": []map[string]any{
			{
				"type": "input_audio",
				"input_audio": map[string]any{
					"data": dataURI,
				},
			},
		},
	})

	payload := map[string]any{
		"model":    conn.Model,
		"messages": messages,
		"stream":   false,
	}
	if conn.ProviderID == "bailian" || isQwenASRModel(conn.Model) {
		asrOpts := map[string]any{
			"enable_itn": true,
		}
		if req.Language == "zh" || req.Language == "en" {
			asrOpts["language"] = req.Language
		}
		payload["asr_options"] = asrOpts
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", &CallError{
			Code:       CodeUpstreamError,
			HTTPStatus: http.StatusBadGateway,
			Kind:       "network",
		}
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", &CallError{
			Code:       CodeUpstreamError,
			HTTPStatus: http.StatusBadGateway,
			Kind:       "network",
			Detail:     err.Error(),
		}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	if conn.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+conn.APIKey)
	}

	raw, callErr := doUpstreamRequest(client, httpReq)
	if callErr != nil {
		return "", callErr
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", &CallError{
			Code:       CodeUpstreamError,
			HTTPStatus: http.StatusBadGateway,
			Kind:       "invalid_response",
		}
	}

	text, ok := extractChatContent(parsed.Choices[0].Message.Content)
	if !ok {
		return "", &CallError{
			Code:       CodeUpstreamError,
			HTTPStatus: http.StatusBadGateway,
			Kind:       "invalid_response",
		}
	}
	return NormalizeText(text, conn.Model), nil
}

// extractChatContent accepts either a JSON string, null (empty), or an array
// of content parts with {"type":"text","text":"..."}.
func extractChatContent(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", true
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", false
		}
		return s, true
	}
	if trimmed[0] == '[' {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return "", false
		}
		var b strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				b.WriteString(p.Text)
			}
		}
		return b.String(), true
	}
	return "", false
}

// OpenAICompatAdapter implements POST {base}/audio/transcriptions using
// multipart/form-data (file, model, optional language, optional prompt).
type OpenAICompatAdapter struct{}

func audioTranscriptionsURL(baseURL string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("invalid base URL")
	}
	if strings.HasSuffix(u.Path, "/audio/transcriptions") {
		return u.String(), nil
	}
	return url.JoinPath(u.String(), "audio", "transcriptions")
}

func (OpenAICompatAdapter) Transcribe(ctx context.Context, client *http.Client, conn Conn, req *Request) (string, error) {
	if client == nil {
		client = http.DefaultClient
	}
	endpoint, err := audioTranscriptionsURL(conn.BaseURL)
	if err != nil {
		return "", &CallError{
			Code:       CodeUpstreamError,
			HTTPStatus: http.StatusBadGateway,
			Kind:       "network",
			Detail:     err.Error(),
		}
	}

	// Build multipart request without duplicating the WAV buffer:
	// head (fields + file part header) -> bytes.Reader(WAV) -> tail (closing boundary).
	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	boundary := mw.Boundary()

	if err := mw.WriteField("model", conn.Model); err != nil {
		return "", &CallError{Code: CodeUpstreamError, HTTPStatus: http.StatusBadGateway, Kind: "network"}
	}

	whisper := isWhisperModel(conn.Model)
	lang := req.Language
	if whisper {
		if lang != "zh" && lang != "en" {
			lang = "zh"
		}
		if err := mw.WriteField("language", lang); err != nil {
			return "", &CallError{Code: CodeUpstreamError, HTTPStatus: http.StatusBadGateway, Kind: "network"}
		}
	} else if lang == "zh" || lang == "en" {
		if err := mw.WriteField("language", lang); err != nil {
			return "", &CallError{Code: CodeUpstreamError, HTTPStatus: http.StatusBadGateway, Kind: "network"}
		}
	}

	prompt := buildOpenAICompatPrompt(conn.Model, req.Language, req.Terms)
	if prompt != "" {
		if err := mw.WriteField("prompt", prompt); err != nil {
			return "", &CallError{Code: CodeUpstreamError, HTTPStatus: http.StatusBadGateway, Kind: "network"}
		}
	}

	partHeader := make(textproto.MIMEHeader)
	partHeader.Set("Content-Disposition", `form-data; name="file"; filename="audio.wav"`)
	partHeader.Set("Content-Type", "audio/wav")
	if _, err := mw.CreatePart(partHeader); err != nil {
		return "", &CallError{Code: CodeUpstreamError, HTTPStatus: http.StatusBadGateway, Kind: "network"}
	}
	headBytes := head.Bytes()
	tailBytes := []byte("\r\n--" + boundary + "--\r\n")

	bodyReader := io.MultiReader(
		bytes.NewReader(headBytes),
		bytes.NewReader(req.WAV),
		bytes.NewReader(tailBytes),
	)
	contentLength := int64(len(headBytes)) + int64(len(req.WAV)) + int64(len(tailBytes))

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bodyReader)
	if err != nil {
		return "", &CallError{
			Code:       CodeUpstreamError,
			HTTPStatus: http.StatusBadGateway,
			Kind:       "network",
			Detail:     err.Error(),
		}
	}
	httpReq.ContentLength = contentLength
	httpReq.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	httpReq.Header.Set("Accept", "application/json")
	if conn.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+conn.APIKey)
	}

	raw, callErr := doUpstreamRequest(client, httpReq)
	if callErr != nil {
		return "", callErr
	}

	var parsed struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Text == nil {
		return "", &CallError{
			Code:       CodeUpstreamError,
			HTTPStatus: http.StatusBadGateway,
			Kind:       "invalid_response",
		}
	}
	return NormalizeText(*parsed.Text, conn.Model), nil
}

func buildOpenAICompatPrompt(model, lang, rawTerms string) string {
	terms := strings.TrimSpace(rawTerms)
	if isWhisperModel(model) {
		if lang == "en" {
			return terms
		}
		if terms != "" {
			return "以下是普通话简体中文与英文编程术语：" + terms
		}
		return "以下是普通话简体中文句子。"
	}
	return terms
}

func doUpstreamRequest(client *http.Client, req *http.Request) ([]byte, *CallError) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, classifyTransportErr(err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxUpstreamRespBytes))
	if err != nil {
		return nil, classifyTransportErr(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := strings.TrimSpace(string(raw))
		if len(detail) > 512 {
			detail = detail[:512]
		}
		code := CodeUpstreamError
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			code = CodeProviderAuth
		case http.StatusPaymentRequired:
			code = CodeProviderQuota
		case http.StatusTooManyRequests:
			// OpenAI reports an exhausted balance as 429 with
			// error.code "insufficient_quota"; retrying cannot help.
			if strings.Contains(string(raw), "insufficient_quota") {
				code = CodeProviderQuota
			}
		}
		return nil, &CallError{
			Code:           code,
			HTTPStatus:     http.StatusBadGateway,
			UpstreamStatus: resp.StatusCode,
			Kind:           "upstream_status",
			Detail:         detail,
		}
	}
	return raw, nil
}

func isTLSTransportErr(err error) bool {
	var recErr tls.RecordHeaderError
	if errors.As(err, &recErr) {
		return true
	}
	var verErr *tls.CertificateVerificationError
	if errors.As(err, &verErr) {
		return true
	}
	var alertErr tls.AlertError
	if errors.As(err, &alertErr) {
		return true
	}
	var unkAuth x509.UnknownAuthorityError
	if errors.As(err, &unkAuth) {
		return true
	}
	var certInv x509.CertificateInvalidError
	if errors.As(err, &certInv) {
		return true
	}
	var hostErr x509.HostnameError
	if errors.As(err, &hostErr) {
		return true
	}
	var sysRoots x509.SystemRootsError
	if errors.As(err, &sysRoots) {
		return true
	}
	var constraintErr x509.ConstraintViolationError
	return errors.As(err, &constraintErr)
}

func classifyTransportErr(err error) *CallError {
	if errors.Is(err, context.DeadlineExceeded) {
		return &CallError{
			Code:       CodeTimeout,
			HTTPStatus: http.StatusGatewayTimeout,
			Kind:       "timeout",
			Detail:     err.Error(),
			Err:        err,
		}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &CallError{
			Code:       CodeTimeout,
			HTTPStatus: http.StatusGatewayTimeout,
			Kind:       "timeout",
			Detail:     err.Error(),
			Err:        err,
		}
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return &CallError{
			Code:       CodeUpstreamError,
			HTTPStatus: http.StatusBadGateway,
			Kind:       "dns",
			Detail:     err.Error(),
			Err:        err,
		}
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return &CallError{
			Code:       CodeUpstreamError,
			HTTPStatus: http.StatusBadGateway,
			Kind:       "conn_refused",
			Detail:     err.Error(),
			Err:        err,
		}
	}
	if isTLSTransportErr(err) {
		return &CallError{
			Code:       CodeUpstreamError,
			HTTPStatus: http.StatusBadGateway,
			Kind:       "tls",
			Detail:     err.Error(),
			Err:        err,
		}
	}
	return &CallError{
		Code:       CodeUpstreamError,
		HTTPStatus: http.StatusBadGateway,
		Kind:       "network",
		Detail:     err.Error(),
		Err:        err,
	}
}
