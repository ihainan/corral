package speech

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseWAVValidAndErrors(t *testing.T) {
	sample := TestSampleWAV()
	info, err := ParseWAV(sample)
	if err != nil {
		t.Fatalf("ParseWAV(TestSampleWAV) failed: %v", err)
	}
	if info.SampleRate != 16000 || info.Channels != 1 || info.BitsPerSample != 16 || info.DurationMs != 1000 {
		t.Fatalf("unexpected info: %+v", info)
	}

	// Valid WAV with an extra odd-length JUNK chunk before fmt and LIST chunk after data.
	var extra bytes.Buffer
	junk := []byte("abc")     // odd length 3 -> requires 1 pad byte
	pcm := make([]byte, 3200) // 100 ms
	riffPayloadSize := 4 + (8 + len(junk) + 1) + (8 + 16) + (8 + len(pcm))
	extra.WriteString("RIFF")
	_ = binary.Write(&extra, binary.LittleEndian, uint32(riffPayloadSize))
	extra.WriteString("WAVE")
	extra.WriteString("JUNK")
	_ = binary.Write(&extra, binary.LittleEndian, uint32(len(junk)))
	extra.Write(junk)
	extra.WriteByte(0) // pad byte
	extra.WriteString("fmt ")
	_ = binary.Write(&extra, binary.LittleEndian, uint32(16))
	_ = binary.Write(&extra, binary.LittleEndian, uint16(1))
	_ = binary.Write(&extra, binary.LittleEndian, uint16(1))
	_ = binary.Write(&extra, binary.LittleEndian, uint32(16000))
	_ = binary.Write(&extra, binary.LittleEndian, uint32(32000))
	_ = binary.Write(&extra, binary.LittleEndian, uint16(2))
	_ = binary.Write(&extra, binary.LittleEndian, uint16(16))
	extra.WriteString("data")
	_ = binary.Write(&extra, binary.LittleEndian, uint32(len(pcm)))
	extra.Write(pcm)

	info2, err := ParseWAV(extra.Bytes())
	if err != nil {
		t.Fatalf("ParseWAV(extra chunks) failed: %v", err)
	}
	if info2.DurationMs != 100 || info2.DataBytes != 3200 {
		t.Fatalf("unexpected info2: %+v", info2)
	}

	makeMutated := func(fn func([]byte)) []byte {
		b := append([]byte(nil), BuildSilentWAV(500)...)
		fn(b)
		return b
	}

	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"too short", []byte("RIFF1234")},
		{"bad magic", []byte("OggS01234567890123456789")},
		{"truncated body", sample[:len(sample)-10]},
		{"trailing garbage", append(append([]byte(nil), sample...), []byte("garbage-bytes")...)},
		{"non-PCM format", makeMutated(func(b []byte) { binary.LittleEndian.PutUint16(b[20:22], 3) })},
		{"stereo channels", makeMutated(func(b []byte) {
			binary.LittleEndian.PutUint16(b[22:24], 2)
			binary.LittleEndian.PutUint32(b[28:32], 64000)
			binary.LittleEndian.PutUint16(b[32:34], 4)
		})},
		{"wrong sample rate 44100", makeMutated(func(b []byte) {
			binary.LittleEndian.PutUint32(b[24:28], 44100)
			binary.LittleEndian.PutUint32(b[28:32], 88200)
		})},
		{"wrong bits 8", makeMutated(func(b []byte) {
			binary.LittleEndian.PutUint16(b[34:36], 8)
			binary.LittleEndian.PutUint16(b[32:34], 1)
			binary.LittleEndian.PutUint32(b[28:32], 16000)
		})},
		{"odd pcm byte size", makeMutated(func(b []byte) {
			binary.LittleEndian.PutUint32(b[40:44], 15999)
		})},
		{"declared data exceeds buffer", makeMutated(func(b []byte) {
			binary.LittleEndian.PutUint32(b[40:44], 999999)
		})},
		{"zero data size", func() []byte {
			b := make([]byte, 44)
			copy(b, sample[:44])
			binary.LittleEndian.PutUint32(b[4:8], 36)
			binary.LittleEndian.PutUint32(b[40:44], 0)
			return b
		}()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseWAV(tc.data); !errors.Is(err, ErrBadWAV) {
				t.Fatalf("expected ErrBadWAV for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestInferProviderAndAdapter(t *testing.T) {
	cases := []struct {
		url     string
		wantID  string
		wantAdp string
	}{
		{"https://dashscope.aliyuncs.com/compatible-mode/v1", "bailian", AdapterChatAudio},
		{"https://dashscope-intl.aliyuncs.com/compatible-mode/v1/", "bailian", AdapterChatAudio},
		{"https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions", "bailian", AdapterChatAudio},
		{"https://api.openai.com/v1", "openai", AdapterOpenAICompat},
		{"https://openrouter.ai/api/v1", "openrouter", AdapterOpenAICompat},
		{"https://api.groq.com/openai/v1", "groq", AdapterOpenAICompat},
		{"https://api.siliconflow.cn/v1", "siliconflow", AdapterOpenAICompat},
		{"https://api.siliconflow.com/v1", "siliconflow", AdapterOpenAICompat},
		{"https://stt.internal.example/v1", "custom", AdapterOpenAICompat},
		{"https://gateway.example/v1/chat/completions", "custom", AdapterChatAudio},
	}
	for _, tc := range cases {
		id, _, _, adp := InferProvider(tc.url)
		if id != tc.wantID || adp != tc.wantAdp {
			t.Errorf("InferProvider(%q) = (%q, %q), want (%q, %q)", tc.url, id, adp, tc.wantID, tc.wantAdp)
		}
	}
}

func TestNormalizeTextAndT2S(t *testing.T) {
	// Backtick removal from qwen3-asr
	got := NormalizeText("  把 `HEALTHCHECK` 和 `proxy_pass` 加到配置裡  ", "qwen3-asr-flash")
	if got != "把 HEALTHCHECK 和 proxy_pass 加到配置裡" {
		t.Fatalf("unexpected qwen3-asr normalization: %q", got)
	}

	// Whisper t2s + backtick + control char cleanup
	gotW := NormalizeText("  請把這個 WebSocket 連線的錯誤碼記錄到檔案裡\x1b[31m  ", "whisper-large-v3-turbo")
	if gotW != "请把这个 WebSocket 连线的错误码记录到档案里[31m" {
		t.Fatalf("unexpected whisper normalization: %q", gotW)
	}

	// SenseVoice emotion emojis & inline tags stripped
	gotSV := NormalizeText("<|zh|><|HAPPY|><|Speech|>运行 pnpm test 通过了 😊👏", "FunAudioLLM/SenseVoiceSmall")
	if gotSV != "运行 pnpm test 通过了" {
		t.Fatalf("unexpected sensevoice normalization: %q", gotSV)
	}

	// Verify TraditionalToSimplified direct conversion
	if s := TraditionalToSimplified("開發環境測試網路設定"); s != "开发环境测试网路设定" {
		t.Fatalf("TraditionalToSimplified got %q", s)
	}
}

func TestChatAudioAdapterSuccessAndTerms(t *testing.T) {
	wav := BuildSilentWAV(500)
	wantDataURI := "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(wav)

	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"检查 ` + "`HEALTHCHECK`" + ` 和 ` + "`proxy_pass`" + ` 配置 😊"}}]}`))
	}))
	defer srv.Close()

	conn := Conn{
		Source:     "org",
		ProviderID: "bailian",
		Adapter:    AdapterChatAudio,
		BaseURL:    srv.URL + "/compatible-mode/v1",
		Model:      "qwen3-asr-flash",
		APIKey:     "sk-test-bailian-key",
	}
	text, err := Transcribe(context.Background(), srv.Client(), conn, &Request{
		WAV:        wav,
		DurationMs: 500,
		Language:   "zh",
		Terms:      "HEALTHCHECK, proxy_pass, WebSocket",
	})
	if err != nil {
		t.Fatalf("Transcribe failed: %v", err)
	}
	if text != "检查 HEALTHCHECK 和 proxy_pass 配置" {
		t.Fatalf("unexpected normalized text: %q", text)
	}
	if gotPath != "/compatible-mode/v1/chat/completions" {
		t.Fatalf("unexpected path: %q", gotPath)
	}
	if gotAuth != "Bearer sk-test-bailian-key" {
		t.Fatalf("unexpected auth header: %q", gotAuth)
	}
	if gotBody["model"] != "qwen3-asr-flash" {
		t.Fatalf("unexpected model: %v", gotBody["model"])
	}
	asrOpts, ok := gotBody["asr_options"].(map[string]any)
	if !ok || asrOpts["enable_itn"] != true || asrOpts["language"] != "zh" {
		t.Fatalf("unexpected asr_options: %#v", gotBody["asr_options"])
	}
	msgs, ok := gotBody["messages"].([]any)
	if !ok || len(msgs) != 2 {
		t.Fatalf("expected 2 messages (system + user), got %#v", gotBody["messages"])
	}
	sysMsg := msgs[0].(map[string]any)
	sysParts, _ := sysMsg["content"].([]any)
	var sysText any
	if len(sysParts) == 1 {
		if part, ok := sysParts[0].(map[string]any); ok && part["type"] == "text" {
			sysText = part["text"]
		}
	}
	if sysMsg["role"] != "system" || sysText != "HEALTHCHECK, proxy_pass, WebSocket" {
		t.Fatalf("unexpected system message: %#v", sysMsg)
	}
	userMsg := msgs[1].(map[string]any)
	parts := userMsg["content"].([]any)
	audioPart := parts[0].(map[string]any)
	if audioPart["type"] != "input_audio" {
		t.Fatalf("unexpected audio part type: %#v", audioPart)
	}
	inAudio := audioPart["input_audio"].(map[string]any)
	if inAudio["data"] != wantDataURI {
		t.Fatalf("input_audio.data mismatch")
	}
}

func TestChatAudioAdapterAutoLangAndNoTerms(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"text","text":"hello world"}]}}]}`))
	}))
	defer srv.Close()

	text, err := Transcribe(context.Background(), srv.Client(), Conn{
		ProviderID: "bailian",
		Adapter:    AdapterChatAudio,
		BaseURL:    srv.URL + "/v1",
		Model:      "qwen3-asr-flash",
	}, &Request{
		WAV:      BuildSilentWAV(300),
		Language: "auto",
	})
	if err != nil {
		t.Fatalf("Transcribe failed: %v", err)
	}
	if text != "hello world" {
		t.Fatalf("got %q, want %q", text, "hello world")
	}
	msgs := gotBody["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message when terms empty, got %d", len(msgs))
	}
	asrOpts := gotBody["asr_options"].(map[string]any)
	if _, hasLang := asrOpts["language"]; hasLang {
		t.Fatalf("language should be omitted when auto, got %#v", asrOpts)
	}
}

func TestOpenAICompatAdapterWhisperAndTerms(t *testing.T) {
	wav := BuildSilentWAV(500)
	var gotPath, gotAuth, gotModel, gotLang, gotPrompt, gotFilename string
	var gotFileBytes []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		mr, err := r.MultipartReader()
		if err != nil {
			t.Fatalf("MultipartReader: %v", err)
		}
		for {
			p, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("NextPart: %v", err)
			}
			b, _ := io.ReadAll(p)
			switch p.FormName() {
			case "model":
				gotModel = string(b)
			case "language":
				gotLang = string(b)
			case "prompt":
				gotPrompt = string(b)
			case "file":
				gotFilename = p.FileName()
				gotFileBytes = b
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"這個 Kubernetes 叢集設定好了"}`))
	}))
	defer srv.Close()

	conn := Conn{
		Source:     "org",
		ProviderID: "groq",
		Adapter:    AdapterOpenAICompat,
		BaseURL:    srv.URL + "/openai/v1",
		Model:      "whisper-large-v3-turbo",
		APIKey:     "gsk-secret-test",
	}
	text, err := Transcribe(context.Background(), srv.Client(), conn, &Request{
		WAV:        wav,
		DurationMs: 500,
		Language:   "auto",
		Terms:      "Kubernetes, pnpm",
	})
	if err != nil {
		t.Fatalf("Transcribe failed: %v", err)
	}
	if gotPath != "/openai/v1/audio/transcriptions" {
		t.Fatalf("unexpected path: %q", gotPath)
	}
	if gotAuth != "Bearer gsk-secret-test" {
		t.Fatalf("unexpected auth: %q", gotAuth)
	}
	if gotModel != "whisper-large-v3-turbo" {
		t.Fatalf("unexpected model: %q", gotModel)
	}
	if gotLang != "zh" {
		t.Fatalf("expected whisper auto language to default to zh, got %q", gotLang)
	}
	if !strings.Contains(gotPrompt, "简体中文") || !strings.Contains(gotPrompt, "Kubernetes, pnpm") {
		t.Fatalf("expected simplified Chinese prompt with terms, got %q", gotPrompt)
	}
	if gotFilename != "audio.wav" || !bytes.Equal(gotFileBytes, wav) {
		t.Fatalf("file part mismatch: filename=%q len=%d", gotFilename, len(gotFileBytes))
	}
	if text != "这个 Kubernetes 丛集设定好了" {
		t.Fatalf("expected t2s output, got %q", text)
	}
}

func TestOpenAICompatAdapterSenseVoiceAndErrorMapping(t *testing.T) {
	t.Run("sensevoice emoji stripping", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"text":"<|zh|><|NEUTRAL|>测试一下录音 😀🎼"}`))
		}))
		defer srv.Close()
		text, err := Transcribe(context.Background(), srv.Client(), Conn{
			ProviderID: "siliconflow",
			Adapter:    AdapterOpenAICompat,
			BaseURL:    srv.URL + "/v1",
			Model:      "FunAudioLLM/SenseVoiceSmall",
		}, &Request{WAV: BuildSilentWAV(300), Language: "auto"})
		if err != nil {
			t.Fatalf("Transcribe: %v", err)
		}
		if text != "测试一下录音" {
			t.Fatalf("got %q", text)
		}
	})

	t.Run("upstream 401 hides raw body and secret", func(t *testing.T) {
		secret := "sk-super-secret-leak-check"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid api key ` + secret + ` at http://10.0.0.8/internal"}`))
		}))
		defer srv.Close()

		for _, adapter := range []string{AdapterChatAudio, AdapterOpenAICompat} {
			_, err := Transcribe(context.Background(), srv.Client(), Conn{
				Adapter: adapter,
				BaseURL: srv.URL + "/v1",
				Model:   "test-model",
				APIKey:  secret,
			}, &Request{WAV: BuildSilentWAV(200)})
			var ce *CallError
			if !errors.As(err, &ce) {
				t.Fatalf("%s: expected CallError, got %v", adapter, err)
			}
			if ce.Code != CodeProviderAuth || ce.HTTPStatus != http.StatusBadGateway || ce.UpstreamStatus != 401 {
				t.Fatalf("%s: unexpected CallError: %+v", adapter, ce)
			}
			msg := ce.UserMessage()
			if strings.Contains(msg, secret) || strings.Contains(msg, "10.0.0.8") {
				t.Fatalf("%s: user message leaked secret or internal URL: %q", adapter, msg)
			}
		}
	})

	t.Run("upstream 402 and 500 error codes", func(t *testing.T) {
		cases := []struct {
			status   int
			body     string
			wantCode string
		}{
			{http.StatusForbidden, `{"error":"upstream fail"}`, CodeProviderAuth},
			{http.StatusPaymentRequired, `{"error":"upstream fail"}`, CodeProviderQuota},
			{http.StatusTooManyRequests, `{"error":{"code":"insufficient_quota","type":"insufficient_quota"}}`, CodeProviderQuota},
			{http.StatusTooManyRequests, `{"error":{"code":"rate_limit_exceeded"}}`, CodeUpstreamError},
			{http.StatusInternalServerError, `{"error":"upstream fail"}`, CodeUpstreamError},
		}
		for _, tc := range cases {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			_, err := Transcribe(context.Background(), srv.Client(), Conn{
				Adapter: AdapterOpenAICompat,
				BaseURL: srv.URL + "/v1",
				Model:   "gpt-transcribe",
			}, &Request{WAV: BuildSilentWAV(200)})
			srv.Close()
			var ce *CallError
			if !errors.As(err, &ce) {
				t.Fatalf("status %d: expected CallError, got %v", tc.status, err)
			}
			if ce.Code != tc.wantCode || ce.HTTPStatus != http.StatusBadGateway || ce.UpstreamStatus != tc.status {
				t.Fatalf("status %d: got %+v, want code %q", tc.status, ce, tc.wantCode)
			}
			if tc.wantCode == CodeProviderQuota && !strings.Contains(ce.UserMessage(), "quota") {
				t.Fatalf("status %d: quota error got user message %q", tc.status, ce.UserMessage())
			}
		}
	})

	t.Run("timeout maps to speech_timeout 504", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
			}
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer cancel()
		_, err := Transcribe(ctx, srv.Client(), Conn{
			Adapter: AdapterChatAudio,
			BaseURL: srv.URL + "/v1",
			Model:   "qwen3-asr-flash",
		}, &Request{WAV: BuildSilentWAV(200)})
		var ce *CallError
		if !errors.As(err, &ce) {
			t.Fatalf("expected CallError, got %v", err)
		}
		if ce.Code != CodeTimeout || ce.HTTPStatus != http.StatusGatewayTimeout {
			t.Fatalf("expected speech_timeout 504, got %+v", ce)
		}
	})
}
