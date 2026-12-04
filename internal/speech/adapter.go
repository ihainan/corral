package speech

import (
	"bytes"
	"context"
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
	"time"
)

const (
	// Error codes matching .brief/contract.md.
	CodeNotConfigured = "speech_not_configured"
	CodeBadAudio      = "speech_bad_audio"
	CodeTooLong       = "speech_too_long"
	CodeQuotaExceeded = "speech_quota_exceeded"
	CodeBusy          = "speech_busy"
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
	Kind           string // "timeout", "upstream_status", "invalid_response", "network", "too_large"
	Detail         string
}

func (e *CallError) Error() string {
	return e.UserMessage()
}

// UserMessage returns a safe, user-facing message that never leaks secrets,
// internal URLs, or upstream response bodies.
func (e *CallError) UserMessage() string {
	switch e.Code {
	case CodeTimeout:
		return "语音识别超时，请重试"
	case CodeTooLong:
		return "录音过长，请缩短后重试"
	case CodeBadAudio:
		return "录音格式无效，请重试"
	}
	switch e.Kind {
	case "upstream_status":
		switch {
		case e.UpstreamStatus == http.StatusUnauthorized || e.UpstreamStatus == http.StatusForbidden:
			return "语音识别服务鉴权失败，请联系管理员或检查 API Key"
		case e.UpstreamStatus == http.StatusPaymentRequired:
			return "语音识别服务余额不足，请联系管理员或检查账户额度"
		case e.UpstreamStatus == http.StatusTooManyRequests:
			return "语音识别服务限流，请稍后重试"
		case e.UpstreamStatus >= 500:
			return "语音识别服务暂时不可用，请稍后重试"
		default:
			return "语音识别服务拒绝了请求"
		}
	case "invalid_response":
		return "语音识别服务返回格式异常"
	default:
		return "语音识别服务连接失败，请稍后重试"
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
		return nil, &CallError{
			Code:           CodeUpstreamError,
			HTTPStatus:     http.StatusBadGateway,
			UpstreamStatus: resp.StatusCode,
			Kind:           "upstream_status",
			Detail:         detail,
		}
	}
	return raw, nil
}

func classifyTransportErr(err error) *CallError {
	if errors.Is(err, context.DeadlineExceeded) {
		return &CallError{
			Code:       CodeTimeout,
			HTTPStatus: http.StatusGatewayTimeout,
			Kind:       "timeout",
			Detail:     err.Error(),
		}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &CallError{
			Code:       CodeTimeout,
			HTTPStatus: http.StatusGatewayTimeout,
			Kind:       "timeout",
			Detail:     err.Error(),
		}
	}
	return &CallError{
		Code:       CodeUpstreamError,
		HTTPStatus: http.StatusBadGateway,
		Kind:       "network",
		Detail:     err.Error(),
	}
}
