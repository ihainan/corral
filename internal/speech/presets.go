package speech

import (
	"net/url"
	"strings"
)

// Adapter names supported by the speech package.
const (
	AdapterChatAudio    = "chataudio"
	AdapterOpenAICompat = "openaicompat"
)

// Preset describes a built-in hosted speech-to-text provider preset.
type Preset struct {
	ID           string
	LabelZh      string
	LabelEn      string
	Adapter      string
	BaseURL      string
	Aliases      []string
	DefaultModel string
}

// Presets lists built-in speech-to-text providers in display order.
// Bailian (qwen3-asr-flash) is the Phase 1 default.
var Presets = []Preset{
	{
		ID:           "bailian",
		LabelZh:      "阿里云百炼",
		LabelEn:      "Alibaba Bailian",
		Adapter:      AdapterChatAudio,
		BaseURL:      "https://dashscope.aliyuncs.com/compatible-mode/v1",
		Aliases:      []string{"https://dashscope-intl.aliyuncs.com/compatible-mode/v1"},
		DefaultModel: "qwen3-asr-flash",
	},
	{
		ID:           "openai",
		LabelZh:      "OpenAI",
		LabelEn:      "OpenAI",
		Adapter:      AdapterOpenAICompat,
		BaseURL:      "https://api.openai.com/v1",
		DefaultModel: "gpt-transcribe",
	},
	{
		ID:           "openrouter",
		LabelZh:      "OpenRouter",
		LabelEn:      "OpenRouter",
		Adapter:      AdapterOpenAICompat,
		BaseURL:      "https://openrouter.ai/api/v1",
		DefaultModel: "qwen/qwen3-asr-1.7b",
	},
	{
		ID:           "groq",
		LabelZh:      "Groq",
		LabelEn:      "Groq",
		Adapter:      AdapterOpenAICompat,
		BaseURL:      "https://api.groq.com/openai/v1",
		DefaultModel: "whisper-large-v3-turbo",
	},
	{
		ID:           "siliconflow",
		LabelZh:      "硅基流动",
		LabelEn:      "SiliconFlow",
		Adapter:      AdapterOpenAICompat,
		BaseURL:      "https://api.siliconflow.cn/v1",
		Aliases:      []string{"https://api.siliconflow.com/v1"},
		DefaultModel: "FunAudioLLM/SenseVoiceSmall",
	},
}

// normalizeBaseForMatch strips scheme casing, default ports, trailing slashes,
// and trailing /chat/completions or /audio/transcriptions so preset matching
// is consistent regardless of how an admin pasted the URL.
func normalizeBaseForMatch(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	for _, suffix := range []string{"/chat/completions", "/audio/transcriptions"} {
		if strings.HasSuffix(path, suffix) {
			path = strings.TrimRight(strings.TrimSuffix(path, suffix), "/")
		}
	}
	return scheme + "://" + host + path
}

// InferProvider resolves a base URL to a known provider preset or "custom".
func InferProvider(baseURL string) (id, labelZh, labelEn, adapter string) {
	norm := normalizeBaseForMatch(baseURL)
	if norm != "" {
		for _, p := range Presets {
			if normalizeBaseForMatch(p.BaseURL) == norm {
				return p.ID, p.LabelZh, p.LabelEn, p.Adapter
			}
			for _, a := range p.Aliases {
				if normalizeBaseForMatch(a) == norm {
					return p.ID, p.LabelZh, p.LabelEn, p.Adapter
				}
			}
		}
	}
	return "custom", "自定义", "Custom", AdapterForURL(baseURL)
}

// AdapterForURL selects the protocol adapter for baseURL.
// Bailian endpoints and explicit /chat/completions URLs use chataudio;
// all other OpenAI-compatible endpoints use openaicompat.
func AdapterForURL(baseURL string) string {
	s := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if s == "" {
		return AdapterOpenAICompat
	}
	u, err := url.Parse(s)
	if err == nil {
		host := strings.ToLower(u.Hostname())
		if strings.HasSuffix(u.Path, "/chat/completions") {
			return AdapterChatAudio
		}
		if host == "dashscope.aliyuncs.com" || host == "dashscope-intl.aliyuncs.com" ||
			strings.HasSuffix(host, ".maas.aliyuncs.com") {
			return AdapterChatAudio
		}
	}
	return AdapterOpenAICompat
}

func isWhisperModel(model string) bool {
	return strings.Contains(strings.ToLower(model), "whisper")
}

func isSenseVoiceModel(model string) bool {
	return strings.Contains(strings.ToLower(model), "sensevoice")
}

func isQwenASRModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(m, "qwen3-asr") || strings.Contains(m, "qwen-audio") || strings.Contains(m, "qwen-asr")
}
