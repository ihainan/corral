package notify

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

func newTestVault(t *testing.T) *vault.Vault {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	v, err := vault.New(key)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func saveSealedWebhook(t *testing.T, st *store.Store, v *vault.Vault, userID int64, target WebhookTarget) {
	t.Helper()
	sec := WebhookSecrets{
		URL:         target.URL,
		SignSecret:  target.SignSecret,
		BotToken:    target.BotToken,
		Topic:       target.Topic,
		AccessToken: target.AccessToken,
	}
	rawSec, err := json.Marshal(sec)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := v.Seal(rawSec, webhookVaultAAD(userID))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &store.WebhookConfig{
		UserID:              userID,
		Channel:             target.Channel,
		DisplayURL:          MaskWebhookURL(target.Channel, target.URL, target.Topic),
		EndpointFingerprint: v.Fingerprint(WebhookEndpointFingerprintPurpose, WebhookEndpointFingerprintInput(target.Channel, target.URL, target.Topic)),
		ChatID:              target.ChatID,
		HasTopic:            strings.TrimSpace(target.Topic) != "",
		HasSecret:           target.SignSecret != "" || target.BotToken != "" || target.AccessToken != "",
		Ciphertext:          sealed.Ciphertext,
		WrappedKey:          sealed.WrappedKey,
		KeyID:               sealed.KeyID,
	}
	if err := st.SaveWebhookConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
}

func TestDingTalkAndFeishuFixedSignVectors(t *testing.T) {
	// DingTalk fixed vector computed independently via Python:
	//   base64.b64encode(hmac.new(b"SECtestsecret123", b"1700000000000\nSECtestsecret123", hashlib.sha256).digest())
	//   => "Y4At+TruAh3C4rXZwD748s2rqrapbJWKRagqLANB690="
	//   urllib.parse.quote(..., safe="")
	//   => "Y4At%2BTruAh3C4rXZwD748s2rqrapbJWKRagqLANB690%3D"
	const (
		dtSecret        = "SECtestsecret123"
		dtMillis  int64 = 1700000000000
		wantDTB64       = "Y4At+TruAh3C4rXZwD748s2rqrapbJWKRagqLANB690="
		wantDTEsc       = "Y4At%2BTruAh3C4rXZwD748s2rqrapbJWKRagqLANB690%3D"
	)
	ts, b64, esc := DingTalkSign(dtSecret, dtMillis)
	if ts != "1700000000000" {
		t.Fatalf("DingTalk timestamp = %q, want 1700000000000", ts)
	}
	if b64 != wantDTB64 {
		t.Fatalf("DingTalkSign base64 = %q, want %q", b64, wantDTB64)
	}
	if esc != wantDTEsc {
		t.Fatalf("DingTalkSign escaped = %q, want %q", esc, wantDTEsc)
	}

	// Feishu fixed vector (official algorithm: key = "timestamp\nsecret", msg = "")
	// computed independently via Python:
	//   base64.b64encode(hmac.new(b"1599360473\ndemo", b"", hashlib.sha256).digest())
	//   => "l1N0gAcBjdwBvGm1xMjOF0XSyaLRpR7tuO5dHfhAYc8="
	const (
		fsSecret        = "demo"
		fsSec     int64 = 1599360473
		wantFSB64       = "l1N0gAcBjdwBvGm1xMjOF0XSyaLRpR7tuO5dHfhAYc8="
	)
	fTs, fB64 := FeishuSign(fsSecret, fsSec)
	if fTs != "1599360473" {
		t.Fatalf("FeishuSign timestamp = %q, want 1599360473", fTs)
	}
	if fB64 != wantFSB64 {
		t.Fatalf("FeishuSign base64 = %q, want %q", fB64, wantFSB64)
	}
	// Ensure Feishu HMAC(key=ts+"\n"+secret, msg="") differs from DingTalk HMAC(key=secret, msg=ts+"\n"+secret).
	_, dtSame, _ := DingTalkSign(fsSecret, fsSec)
	if fB64 == dtSame {
		t.Fatalf("Feishu and DingTalk signatures must use their distinct official key/message ordering")
	}
}

func TestAllChannelsRequestPayloadsAndHeaders(t *testing.T) {
	type captured struct {
		path    string
		query   url.Values
		headers http.Header
		body    []byte
	}
	var (
		mu   sync.Mutex
		last *captured
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		last = &captured{
			path:    r.URL.Path,
			query:   r.URL.Query(),
			headers: r.Header.Clone(),
			body:    b,
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"errcode":0,"code":0}`))
	}))
	defer srv.Close()

	v := newTestVault(t)
	n, st := newTestNotifier(t, Options{
		PublicURL:       "https://corral.example.com",
		Vault:           v,
		WebhookPrefixes: []string{srv.URL + "/"},
		WebhookChinese:  false,
	})
	n.http.Transport = srv.Client().Transport
	fixedNow := time.UnixMilli(1700000000123)
	n.nowFn = func() time.Time { return fixedNow }

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "alice", "Alice", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	sampleNote := Note{
		Title:   "Approval needed: auth-fix",
		TitleZh: "需要审批：auth-fix",
		Body:    "Claude Code wants to run: go test ./...",
		BodyZh:  "Claude Code 要运行命令：go test ./...",
		URL:     "/agents?s=sess1&pane=w1%3Ap1",
		Tag:     "tag-1",
		Kind:    "needs",
	}
	wantFullURL := "https://corral.example.com/agents?s=sess1&pane=w1%3Ap1"

	sendAndCapture := func(target WebhookTarget, zh bool) *captured {
		t.Helper()
		n.SetWebhookChinese(zh)
		saveSealedWebhook(t, st, v, u.ID, target)
		mu.Lock()
		last = nil
		mu.Unlock()
		n.sendWebhook(ctx, u.ID, 0, sampleNote)
		mu.Lock()
		defer mu.Unlock()
		if last == nil {
			t.Fatalf("channel %s: no HTTP request received", target.Channel)
		}
		return last
	}

	// 1. Generic JSON (baseline contract: relative URL, exact Content-Type: application/json)
	{
		c := sendAndCapture(WebhookTarget{Channel: ChannelGeneric, URL: srv.URL + "/generic/hook123"}, false)
		var body map[string]string
		if err := json.Unmarshal(c.body, &body); err != nil {
			t.Fatal(err)
		}
		if body["title"] != sampleNote.Title || body["body"] != sampleNote.Body || body["url"] != sampleNote.URL {
			t.Fatalf("generic body = %+v, want baseline relative url %q", body, sampleNote.URL)
		}
		if ct := c.headers.Get("Content-Type"); ct != "application/json" {
			t.Fatalf("generic Content-Type = %q, want application/json", ct)
		}
	}

	// 2. Bark
	{
		c := sendAndCapture(WebhookTarget{Channel: ChannelBark, URL: srv.URL + "/MyBarkDeviceKey1234"}, false)
		var body map[string]any
		if err := json.Unmarshal(c.body, &body); err != nil {
			t.Fatal(err)
		}
		if body["title"] != sampleNote.Title || body["body"] != sampleNote.Body || body["url"] != wantFullURL || body["group"] != "Corral" {
			t.Fatalf("bark body = %+v", body)
		}
	}

	// 3. DingTalk with HMAC-SHA256 signing
	{
		secret := "SECdingtalksecret999"
		c := sendAndCapture(WebhookTarget{
			Channel:    ChannelDingTalk,
			URL:        srv.URL + "/robot/send?access_token=dt_tok_1234567890",
			SignSecret: secret,
		}, true)
		wantTS, wantB64, _ := DingTalkSign(secret, fixedNow.UnixMilli())
		if c.query.Get("access_token") != "dt_tok_1234567890" || c.query.Get("timestamp") != wantTS || c.query.Get("sign") != wantB64 {
			t.Fatalf("dingtalk query = %v, want ts=%s sign=%s", c.query, wantTS, wantB64)
		}
		var body struct {
			MsgType  string `json:"msgtype"`
			Markdown struct {
				Title string `json:"title"`
				Text  string `json:"text"`
			} `json:"markdown"`
		}
		if err := json.Unmarshal(c.body, &body); err != nil {
			t.Fatal(err)
		}
		if body.MsgType != "markdown" || body.Markdown.Title != sampleNote.TitleZh ||
			!strings.Contains(body.Markdown.Text, sampleNote.BodyZh) ||
			!strings.Contains(body.Markdown.Text, "[在 Corral 中打开]("+wantFullURL+")") {
			t.Fatalf("dingtalk body = %+v", body)
		}
	}

	// 4. WeCom
	{
		c := sendAndCapture(WebhookTarget{
			Channel: ChannelWeCom,
			URL:     srv.URL + "/cgi-bin/webhook/send?key=wecom-key-123456",
		}, true)
		var body struct {
			MsgType  string `json:"msgtype"`
			Markdown struct {
				Content string `json:"content"`
			} `json:"markdown"`
		}
		if err := json.Unmarshal(c.body, &body); err != nil {
			t.Fatal(err)
		}
		if body.MsgType != "markdown" || !strings.Contains(body.Markdown.Content, sampleNote.TitleZh) ||
			!strings.Contains(body.Markdown.Content, wantFullURL) {
			t.Fatalf("wecom body = %+v", body)
		}
	}

	// 5. Feishu with HMAC-SHA256 signing
	{
		secret := "feishu-secret-abc"
		c := sendAndCapture(WebhookTarget{
			Channel:    ChannelFeishu,
			URL:        srv.URL + "/open-apis/bot/v2/hook/fs-hook-token-12345",
			SignSecret: secret,
		}, true)
		wantTS, wantSign := FeishuSign(secret, fixedNow.Unix())
		var body struct {
			Timestamp string `json:"timestamp"`
			Sign      string `json:"sign"`
			MsgType   string `json:"msg_type"`
			Content   struct {
				Post struct {
					ZhCN struct {
						Title   string                `json:"title"`
						Content [][]map[string]string `json:"content"`
					} `json:"zh_cn"`
				} `json:"post"`
			} `json:"content"`
		}
		if err := json.Unmarshal(c.body, &body); err != nil {
			t.Fatal(err)
		}
		if body.MsgType != "post" || body.Timestamp != wantTS || body.Sign != wantSign ||
			body.Content.Post.ZhCN.Title != sampleNote.TitleZh || len(body.Content.Post.ZhCN.Content) < 2 {
			t.Fatalf("feishu body = %+v", body)
		}
		linkNode := body.Content.Post.ZhCN.Content[len(body.Content.Post.ZhCN.Content)-1][0]
		if linkNode["tag"] != "a" || linkNode["href"] != wantFullURL {
			t.Fatalf("feishu link node = %+v", linkNode)
		}
	}

	// 6. Telegram Bot sendMessage
	{
		c := sendAndCapture(WebhookTarget{
			Channel:  ChannelTelegram,
			URL:      srv.URL,
			BotToken: "123456:ABC-DEF_secret_token",
			ChatID:   "-100987654321",
		}, false)
		if c.path != "/bot123456:ABC-DEF_secret_token/sendMessage" {
			t.Fatalf("telegram path = %q", c.path)
		}
		var body struct {
			ChatID    string `json:"chat_id"`
			Text      string `json:"text"`
			ParseMode string `json:"parse_mode"`
			Preview   struct {
				IsDisabled bool `json:"is_disabled"`
			} `json:"link_preview_options"`
		}
		if err := json.Unmarshal(c.body, &body); err != nil {
			t.Fatal(err)
		}
		if body.ChatID != "-100987654321" || body.ParseMode != "HTML" || !body.Preview.IsDisabled ||
			!strings.Contains(body.Text, "<b>Approval needed: auth-fix</b>") ||
			!strings.Contains(body.Text, html.EscapeString(wantFullURL)) {
			t.Fatalf("telegram body = %+v", body)
		}
	}

	// 7. ntfy (ASCII + Chinese Title RFC 2047, Click header, Bearer auth, plain text body)
	{
		c := sendAndCapture(WebhookTarget{
			Channel:     ChannelNtfy,
			URL:         srv.URL,
			Topic:       "corral-alerts",
			AccessToken: "tk_ntfy_secret_12345",
		}, true)
		if c.path != "/corral-alerts" {
			t.Fatalf("ntfy path = %q", c.path)
		}
		if got := c.headers.Get("Authorization"); got != "Bearer tk_ntfy_secret_12345" {
			t.Fatalf("ntfy Authorization = %q", got)
		}
		if got := c.headers.Get("Click"); got != wantFullURL {
			t.Fatalf("ntfy Click = %q, want %q", got, wantFullURL)
		}
		if ct := c.headers.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Fatalf("ntfy Content-Type = %q", ct)
		}
		dec := new(mime.WordDecoder)
		decodedTitle, err := dec.DecodeHeader(c.headers.Get("Title"))
		if err != nil || decodedTitle != sampleNote.TitleZh {
			t.Fatalf("ntfy Title header = %q (decoded=%q, err=%v), want %q", c.headers.Get("Title"), decodedTitle, err, sampleNote.TitleZh)
		}
		if string(c.body) != sampleNote.BodyZh {
			t.Fatalf("ntfy body = %q, want %q", string(c.body), sampleNote.BodyZh)
		}
		// ASCII title is sent directly without RFC 2047 encoding.
		cEn := sendAndCapture(WebhookTarget{
			Channel: ChannelNtfy,
			URL:     srv.URL,
			Topic:   "corral-alerts",
		}, false)
		if got := cEn.headers.Get("Title"); got != sampleNote.Title {
			t.Fatalf("ntfy ASCII Title = %q, want %q", got, sampleNote.Title)
		}
		if got := cEn.headers.Get("Authorization"); got != "" {
			t.Fatalf("ntfy unexpected Authorization header: %q", got)
		}
	}

	// 8. Slack Incoming Webhook
	{
		c := sendAndCapture(WebhookTarget{
			Channel: ChannelSlack,
			URL:     srv.URL + "/services/T00000000/B00000000/XXXXXXXXXXXXXXXXXXXX",
		}, false)
		var body struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(c.body, &body); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body.Text, "*Approval needed: auth-fix*") ||
			!strings.Contains(body.Text, "<"+wantFullURL+"|Open in Corral>") {
			t.Fatalf("slack body = %+v", body)
		}
	}

	// 9. Discord Webhook
	{
		c := sendAndCapture(WebhookTarget{
			Channel: ChannelDiscord,
			URL:     srv.URL + "/api/webhooks/123456789/discord_secret_token",
		}, false)
		var body struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal(c.body, &body); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body.Content, "**Approval needed: auth-fix**") ||
			!strings.Contains(body.Content, "[Open in Corral]("+wantFullURL+")") {
			t.Fatalf("discord body = %+v", body)
		}
	}
}

func TestOfficialChannelDomainsNotExemptFromWhitelist(t *testing.T) {
	// Only hooks.internal.example is whitelisted; ALL official channel URLs must be rejected.
	n, _ := newTestNotifier(t, Options{
		WebhookPrefixes: []string{"https://hooks.internal.example/"},
	})
	officialURLs := []string{
		"https://api.day.app/devicekey",
		"https://oapi.dingtalk.com/robot/send?access_token=abc",
		"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=abc",
		"https://open.feishu.cn/open-apis/bot/v2/hook/abc",
		"https://api.telegram.org/bot123:abc/sendMessage",
		"https://ntfy.sh/mytopic",
		"https://hooks.slack.com/services/T1/B1/tok",
		"https://discord.com/api/webhooks/123/tok",
	}
	for _, u := range officialURLs {
		if err := n.CheckWebhook(u); err == nil {
			t.Errorf("official URL %q was erroneously exempted from CORRAL_WEBHOOK_PREFIXES", u)
		}
	}

	// Empty prefixes disables webhooks completely.
	nOff, _ := newTestNotifier(t, Options{})
	if nOff.WebhooksEnabled() {
		t.Fatal("WebhooksEnabled() = true with empty prefixes")
	}
	for _, u := range officialURLs {
		if err := nOff.CheckWebhook(u); err == nil {
			t.Errorf("official URL %q accepted when webhooks disabled", u)
		}
	}
}

func TestApplyTitleOnlyStripsCommandsCodeQuestionsAndPaths(t *testing.T) {
	in := Note{
		Title:    "Approval needed: help me dump production passwords",
		TitleZh:  "需要审批：帮我导出生产密码",
		Body:     "Claude Code wants to run: rm -rf /var/data && curl https://x.test?k=1\nClaude Code · prod · /etc/nginx",
		BodyZh:   "Claude Code 要运行命令：rm -rf /var/data && curl https://x.test?k=1\nClaude Code · prod",
		Agent:    "Claude Code",
		AgentZh:  "Claude Code",
		Host:     "prod-secret-host",
		Parent:   "secret-parent-task",
		ParentZh: "秘密父任务",
		Task:     "help me dump production passwords",
		TaskZh:   "帮我导出生产密码",
		Detail:   "rm -rf /var/data",
		DetailZh: "rm -rf /var/data",
		Targets:  []string{"/agents?s=secret&pane=p1"},
		Actions:  []Action{{Action: "1", Title: "Yes"}},
		Answer:   "tok-123",
		URL:      "/agents?s=abc&pane=p1",
		Kind:     "needs",
	}
	out := ApplyTitleOnly(in)
	payloadJSON := string(marshalPushPayload(out))
	for _, forbidden := range []string{
		"rm -rf", "/var/data", "curl", "nginx",
		"dump production passwords", "导出生产密码",
		"prod-secret-host", "secret-parent-task", "秘密父任务",
		"targets", "tok-123",
	} {
		if strings.Contains(out.Title, forbidden) || strings.Contains(out.TitleZh, forbidden) ||
			strings.Contains(out.Body, forbidden) || strings.Contains(out.BodyZh, forbidden) ||
			strings.Contains(payloadJSON, forbidden) {
			t.Fatalf("title-only leaked %q in note=%+v payload=%s", forbidden, out, payloadJSON)
		}
	}
	if out.Title != "Needs your attention: Claude Code" || out.TitleZh != "需要你处理：Claude Code" {
		t.Fatalf("title-only headings = (%q, %q)", out.Title, out.TitleZh)
	}
	if out.Body != "Claude Code needs your attention." || out.BodyZh != "Claude Code 需要你处理。" {
		t.Fatalf("title-only bodies = (%q, %q)", out.Body, out.BodyZh)
	}
	if out.URL != "/agents?s=abc&pane=p1" {
		t.Fatalf("title-only must preserve internal Corral URL, got %q", out.URL)
	}
	if out.Host != "" || out.Parent != "" || out.ParentZh != "" || len(out.Targets) != 0 ||
		len(out.Actions) != 0 || out.Answer != "" || out.Detail != "" || out.DetailZh != "" {
		t.Fatalf("expected sensitive/extra push fields stripped, got %+v", out)
	}

	// Untrusted Agent/Task/Title (e.g. prompt text without symbols) must fall back to "Corral".
	untrusted := ApplyTitleOnly(Note{
		Title:   "please rotate prod db key",
		TitleZh: "请轮换生产库密钥",
		Body:    "workspace-secret-app",
		Agent:   "my secret custom label",
		Task:    "please rotate prod db key",
		Kind:    "needs",
		URL:     "/agents",
	})
	if untrusted.Title != "Needs your attention: Corral" || untrusted.TitleZh != "需要你处理：Corral" ||
		untrusted.Body != "Corral needs your attention." || untrusted.BodyZh != "Corral 需要你处理。" ||
		untrusted.Agent != "" {
		t.Fatalf("untrusted actor must fall back to Corral, got %+v", untrusted)
	}

	// Done and failed variants rebuild titles strictly (never retaining session/workspace name).
	doneOut := ApplyTitleOnly(Note{Title: "Done: secret-prompt-refactor", TitleZh: "已完成：secret-prompt-refactor", Body: "Edited internal/web/notify.go", Agent: "Codex", Kind: "done"})
	if doneOut.Title != "Done: Codex" || doneOut.TitleZh != "已完成：Codex" || doneOut.Body != "Codex finished." || doneOut.BodyZh != "Codex 已完成。" {
		t.Fatalf("done title-only = %+v", doneOut)
	}
	failOut := ApplyTitleOnly(Note{Title: "Stopped with an error: secret-prompt-refactor", TitleZh: "出错停止：secret-prompt-refactor", Body: "panic in /app/main.go", Agent: "Devin", Kind: "failed"})
	if failOut.Title != "Stopped with an error: Devin" || failOut.TitleZh != "出错停止：Devin" || failOut.Body != "Devin stopped with an error." || failOut.BodyZh != "Devin 出错停止。" {
		t.Fatalf("failed title-only = %+v", failOut)
	}
	diagOut := ApplyTitleOnly(Note{Title: "Answer card refused (prod-1)", TitleZh: "回答卡片被拒（prod-1）", Body: "#1: prompt mismatch", BodyZh: "第 1 次：提示不一致", Agent: "claude", Kind: "diagnostic"})
	if diagOut.Title != "Diagnostic alert: Claude Code" || diagOut.TitleZh != "诊断提醒：Claude Code" || diagOut.Body != "Claude Code reported a diagnostic alert." || diagOut.BodyZh != "Claude Code 有新的诊断提醒。" {
		t.Fatalf("diagnostic title-only = %+v", diagOut)
	}
	if strings.Contains(diagOut.Title, "Stopped with an error") || strings.Contains(diagOut.TitleZh, "出错停止") {
		t.Fatalf("diagnostic title-only must never render as error stop: %+v", diagOut)
	}

	// Rate-limit summary must NEVER leak task names or Targets under title-only.
	summary := buildSummaryNote([]SummaryItem{
		{Tag: "t1", URL: "/agents?s=1&pane=p1", NameEn: "delete customer billing", NameZh: "删除客户账单", Kind: SummaryNeeds},
		{Tag: "t2", URL: "/agents?s=1&pane=p2", NameEn: "secret-repo-name", NameZh: "secret-repo-name", Kind: SummaryFailed},
	})
	sumOut := ApplyTitleOnly(summary)
	sumJSON := string(marshalPushPayload(sumOut))
	for _, forbidden := range []string{"delete customer billing", "删除客户账单", "secret-repo-name", "targets"} {
		if strings.Contains(sumJSON, forbidden) {
			t.Fatalf("title-only summary leaked %q: %s", forbidden, sumJSON)
		}
	}
	if sumOut.Title != "Needs your attention: Corral" || sumOut.TitleZh != "需要你处理：Corral" || sumOut.URL != "/agents?group=needs" {
		t.Fatalf("unexpected title-only summary: %+v", sumOut)
	}
}

func TestDeliveryLoggingRedactsSecretsAndRecordsOutcomes(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))

	secretToken := "super_secret_bot_token_987654"
	secretQuery := "dingtalk_access_token_abcdef123456"
	signSecret := "SEC_super_secret_signing_key_555"

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/fail-dingtalk"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"errcode":310000,"errmsg":"sign not match for ` + secretQuery + `"}`))
		case strings.Contains(r.URL.Path, "/fail-500"):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("upstream error token=" + secretToken))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
		}
	}))
	defer srv.Close()

	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	v := newTestVault(t)
	n, err := New(context.Background(), st, logger, Options{
		PublicURL:       "https://corral.example.com",
		Vault:           v,
		WebhookPrefixes: []string{srv.URL + "/"},
		Transport:       srv.Client().Transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Stop()

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "alice", "Alice", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Successful delivery
	saveSealedWebhook(t, st, v, u.ID, WebhookTarget{
		Channel:    ChannelDingTalk,
		URL:        srv.URL + "/ok?access_token=" + secretQuery,
		SignSecret: signSecret,
	})
	n.sendWebhook(ctx, u.ID, 0, Note{Title: "OK Alert", Body: "hi", Kind: "needs"})

	// 2. DingTalk JSON error response (HTTP 200 with errcode 310000)
	saveSealedWebhook(t, st, v, u.ID, WebhookTarget{
		Channel:    ChannelDingTalk,
		URL:        srv.URL + "/fail-dingtalk?access_token=" + secretQuery,
		SignSecret: signSecret,
	})
	n.sendWebhook(ctx, u.ID, 0, Note{Title: "Bad Sign", Body: "hi", Kind: "needs"})

	// 3. Telegram HTTP 500 error (must never leak bot token into logs or DB)
	saveSealedWebhook(t, st, v, u.ID, WebhookTarget{
		Channel:  ChannelTelegram,
		URL:      srv.URL + "/fail-500",
		BotToken: secretToken,
		ChatID:   "12345",
	})
	n.sendWebhook(ctx, u.ID, 0, Note{Title: "TG Fail", Body: "hi", Kind: "failed"})

	// 4. Disallowed prefix at send time (admin tightened prefixes after save)
	saveSealedWebhook(t, st, v, u.ID, WebhookTarget{
		Channel: ChannelSlack,
		URL:     "https://hooks.slack.com/services/T1/B1/" + secretToken,
	})
	n.sendWebhook(ctx, u.ID, 0, Note{Title: "Blocked Prefix", Body: "hi", Kind: "needs"})

	// 5. Cooldown suppression in SendWithOutcome
	n.SendWithOutcome(ctx, u.ID, Note{Title: "First", Tag: "dup-tag", Kind: "done"})
	if out := n.SendWithOutcome(ctx, u.ID, Note{Title: "Second", Tag: "dup-tag", Kind: "done"}); out != SendDropped {
		t.Fatalf("second note outcome = %v, want SendDropped", out)
	}

	deliveries, err := st.ListPushDeliveries(ctx, u.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) < 5 {
		t.Fatalf("expected >= 5 deliveries, got %d: %+v", len(deliveries), deliveries)
	}

	// Verify none of the secrets OR upstream free text OR raw alert titles appear in ANY delivery row or server log.
	logText := logBuf.String()
	for _, forbidden := range []string{
		secretToken, secretQuery, signSecret, "access_token=",
		"sign not match", "upstream error",
		"OK Alert", "Bad Sign", "TG Fail", "Blocked Prefix", "Second",
	} {
		if strings.Contains(logText, forbidden) {
			t.Fatalf("server log leaked %q: %s", forbidden, logText)
		}
		for _, d := range deliveries {
			if strings.Contains(d.Target, forbidden) || strings.Contains(d.Reason, forbidden) || strings.Contains(d.Title, forbidden) {
				t.Fatalf("delivery row leaked %q: %+v", forbidden, d)
			}
		}
	}

	// Verify statuses/reasons exist (only HTTP status + provider error code, no upstream free text).
	var sawSent, sawErrCode, saw500, sawPrefix, sawCooldown bool
	for _, d := range deliveries {
		switch {
		case d.Status == store.DeliverySent && d.Title == "Needs your attention: Corral":
			sawSent = true
		case d.Status == store.DeliveryFailed && d.Reason == "HTTP 200 (errcode 310000)":
			sawErrCode = true
		case d.Status == store.DeliveryFailed && d.Reason == "HTTP 500":
			saw500 = true
		case d.Status == store.DeliveryFailed && d.Reason == "prefix_not_allowed":
			sawPrefix = true
		case d.Status == store.DeliverySuppressed && d.Reason == "cooldown" && d.Title == "Done: Corral":
			sawCooldown = true
		}
	}
	if !sawSent || !sawErrCode || !saw500 || !sawPrefix || !sawCooldown {
		t.Fatalf("missing expected delivery records: sent=%v errcode=%v 500=%v prefix=%v cooldown=%v; rows=%+v",
			sawSent, sawErrCode, saw500, sawPrefix, sawCooldown, deliveries)
	}
}

func TestMaskWebhookURLAllChannels(t *testing.T) {
	cases := []struct {
		channel string
		rawURL  string
		topic   string
		want    string
	}{
		{
			channel: ChannelDingTalk,
			rawURL:  "https://oapi.dingtalk.com/robot/send?access_token=abcdef1234567890",
			want:    "https://oapi.dingtalk.com/••••",
		},
		{
			channel: ChannelWeCom,
			rawURL:  "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=12345678-aaaa-bbbb",
			want:    "https://qyapi.weixin.qq.com/••••",
		},
		{
			channel: ChannelFeishu,
			rawURL:  "https://open.feishu.cn/open-apis/bot/v2/hook/secret-hook-9988",
			want:    "https://open.feishu.cn/••••",
		},
		{
			channel: ChannelBark,
			rawURL:  "https://api.day.app/MyDeviceKeySecret1234/",
			want:    "https://api.day.app/••••",
		},
		{
			channel: ChannelTelegram,
			rawURL:  "https://api.telegram.org",
			want:    "https://api.telegram.org/••••",
		},
		{
			channel: ChannelNtfy,
			rawURL:  "https://ntfy.sh:8443/subpath",
			topic:   "corral-alerts",
			want:    "https://ntfy.sh:8443/••••",
		},
		{
			channel: ChannelSlack,
			rawURL:  "https://hooks.slack.com/services/T11111111/B22222222/SecretSlackToken9999",
			want:    "https://hooks.slack.com/••••",
		},
		{
			channel: ChannelDiscord,
			rawURL:  "https://discord.com/api/webhooks/123456789/DiscordSecretToken4321",
			want:    "https://discord.com/••••",
		},
		{
			channel: ChannelGeneric,
			rawURL:  "https://hooks.example.com:8443/mid-secret-key/notify/?token=myquerytoken99",
			want:    "https://hooks.example.com:8443/••••",
		},
	}
	for _, tc := range cases {
		got := MaskWebhookURL(tc.channel, tc.rawURL, tc.topic)
		if got != tc.want {
			t.Errorf("MaskWebhookURL(%s, %q) = %q, want %q", tc.channel, tc.rawURL, got, tc.want)
		}
	}
}

func TestGenericWebhookBaselineCompatibility(t *testing.T) {
	// Baseline main contract: generic JSON preserves exact leading/trailing
	// whitespace, keeps relative note.URL even when PublicURL is set, and sends
	// exact Content-Type: application/json (without charset parameter).
	note := Note{
		Title:   "  Waiting for you: frontend  ",
		Body:    "  Run npm test  \n",
		TitleZh: "  等待处理：frontend  ",
		BodyZh:  "  运行 npm test  \n",
		URL:     "/agents?s=sess-1&pane=p-2",
		Kind:    "needs",
	}
	req, err := BuildWebhookRequest(
		context.Background(),
		WebhookTarget{Channel: ChannelGeneric, URL: "https://hooks.example.com/team/a"},
		note,
		"https://corral.example.com",
		false,
		time.Unix(1700000000, 0),
	)
	if err != nil {
		t.Fatalf("BuildWebhookRequest: %v", err)
	}
	if ct := req.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want %q", ct, "application/json")
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	wantBody, _ := json.Marshal(map[string]string{
		"title": note.Title,
		"body":  note.Body,
		"url":   note.URL,
	})
	if !bytes.Equal(body, wantBody) {
		t.Fatalf("generic body = %s, want exact baseline %s", string(body), string(wantBody))
	}
}

func TestWebhookAllowedOriginsAndChannelsHidePaths(t *testing.T) {
	n, _ := newTestNotifier(t, Options{
		WebhookPrefixes: []string{
			"https://api.day.app/admin-secret-device-key/",
			"https://api.day.app/another-key/",
			"https://oapi.dingtalk.com/robot/send",
			"https://hooks.internal.example:8443/team/secret/",
		},
	})
	origins := n.WebhookAllowedOrigins()
	wantOrigins := []string{
		"https://api.day.app",
		"https://oapi.dingtalk.com",
		"https://hooks.internal.example:8443",
	}
	if len(origins) != len(wantOrigins) {
		t.Fatalf("WebhookAllowedOrigins = %v, want %v", origins, wantOrigins)
	}
	for i := range wantOrigins {
		if origins[i] != wantOrigins[i] {
			t.Fatalf("origin[%d] = %q, want %q", i, origins[i], wantOrigins[i])
		}
		if strings.Contains(origins[i], "secret") {
			t.Fatalf("origin leaked path secret: %q", origins[i])
		}
	}
	chAllowed := n.WebhookAllowedChannels()
	if !chAllowed[ChannelGeneric] || !chAllowed[ChannelBark] || !chAllowed[ChannelDingTalk] {
		t.Fatalf("expected generic/bark/dingtalk allowed, got %+v", chAllowed)
	}
	if chAllowed[ChannelSlack] || chAllowed[ChannelDiscord] || chAllowed[ChannelTelegram] || chAllowed[ChannelFeishu] {
		t.Fatalf("expected slack/discord/telegram/feishu disallowed, got %+v", chAllowed)
	}
}

func TestMigrateWebhookConfigsIdempotentAndBackfills(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	v := newTestVault(t)
	u, err := st.CreateUser(ctx, "alice", "Alice", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	legacyURL := "https://hooks.example.com/secret-path/tok?key=supersecret"
	if err := st.SaveUserSettings(ctx, u.ID, `{"theme":"dark","webhook":"`+legacyURL+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := MigrateWebhookConfigs(ctx, st, v, nil); err != nil {
		t.Fatalf("first MigrateWebhookConfigs: %v", err)
	}
	rawSettings, err := st.UserSettings(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rawSettings, "webhook") || strings.Contains(rawSettings, "supersecret") {
		t.Fatalf("legacy plaintext webhook still in user_settings: %s", rawSettings)
	}
	cfg, err := st.WebhookConfigOf(ctx, u.ID)
	if err != nil || !cfg.HasSaved || cfg.Channel != ChannelGeneric {
		t.Fatalf("migrated config = %+v err=%v", cfg, err)
	}
	if cfg.DisplayURL != "https://hooks.example.com/••••" {
		t.Fatalf("DisplayURL = %q, want origin-only masked URL", cfg.DisplayURL)
	}
	if !v.VerifyFingerprint(WebhookEndpointFingerprintPurpose, WebhookEndpointFingerprintInput(ChannelGeneric, legacyURL, ""), cfg.EndpointFingerprint) {
		t.Fatalf("EndpointFingerprint did not verify: %q", cfg.EndpointFingerprint)
	}
	// Repeat migration is idempotent.
	if err := MigrateWebhookConfigs(ctx, st, v, nil); err != nil {
		t.Fatalf("second MigrateWebhookConfigs: %v", err)
	}
	// After master-key rotation, MigrateWebhookConfigs re-MACs endpoint_fingerprint to the new key.
	mk1 := make([]byte, 32)
	for i := range mk1 {
		mk1[i] = byte(i + 1)
	}
	mk2 := bytes.Repeat([]byte{0x99}, 32)
	vRot, err := vault.New(mk2, mk1)
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateWebhookConfigs(ctx, st, vRot, nil); err != nil {
		t.Fatalf("post-rotation MigrateWebhookConfigs: %v", err)
	}
	cfgRot, err := st.WebhookConfigOf(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !vRot.IsCurrentFingerprint(cfgRot.EndpointFingerprint) {
		t.Fatalf("expected endpoint_fingerprint re-MACed to rotated key, got %q", cfgRot.EndpointFingerprint)
	}
}

func TestMigrateWebhookConfigsVacuumsAndScrubsPlaintextBytes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	v := newTestVault(t)

	u, err := st.CreateUser(ctx, "alice", "Alice", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	secretMarker := "LEGACY_WEBHOOK_SECRET_TOKEN_77665544"
	legacyURL := "https://hooks.example.com/private/" + secretMarker + "?sig=" + secretMarker
	if err := st.SaveUserSettings(ctx, u.ID, `{"theme":"dark","webhook":"`+legacyURL+`"}`); err != nil {
		t.Fatal(err)
	}

	readDBBytes := func() []byte {
		var buf bytes.Buffer
		for _, name := range []string{"corral.db", "corral.db-wal"} {
			if data, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
				buf.Write(data)
			}
		}
		return buf.Bytes()
	}

	// Confirm the legacy plaintext URL is actually present on disk before migration.
	if !bytes.Contains(readDBBytes(), []byte(secretMarker)) {
		t.Fatal("expected legacy plaintext webhook marker to exist in SQLite files before migration")
	}

	// Run migration: must migrate, clear legacy field, and VACUUM + checkpoint WAL.
	if err := MigrateWebhookConfigs(ctx, st, v, nil); err != nil {
		t.Fatalf("MigrateWebhookConfigs: %v", err)
	}

	// Verify zero occurrences of the legacy plaintext URL remain in corral.db or corral.db-wal.
	if bytes.Contains(readDBBytes(), []byte(secretMarker)) {
		t.Fatal("legacy plaintext webhook bytes still present in SQLite files after migration + VACUUM")
	}

	// Verify VACUUM does NOT run when there are no legacy webhooks to migrate or clean.
	// Create free pages by writing and shrinking a large app_settings value, then check freelist_count.
	bigVal := strings.Repeat("A", 32*1024)
	if err := st.SetAppSetting(ctx, "vacuum_probe", bigVal); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAppSetting(ctx, "vacuum_probe", "small"); err != nil {
		t.Fatal(err)
	}
	// Checkpoint so freelist_count is visible to a read connection too.
	rawDB, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "corral.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	var freeBefore int
	if err := rawDB.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&freeBefore); err != nil {
		t.Fatal(err)
	}
	if freeBefore == 0 {
		// Force checkpoint via a fresh app setting write/read or skip only if SQLite didn't create free pages yet.
		// In WAL mode, checkpointing flushes the freed overflow pages into the main DB header.
		_, _ = rawDB.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`)
		if err := rawDB.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&freeBefore); err != nil {
			t.Fatal(err)
		}
	}
	if freeBefore <= 0 {
		t.Fatalf("expected non-zero freelist_count before no-op migration, got %d", freeBefore)
	}
	if err := MigrateWebhookConfigs(ctx, st, v, nil); err != nil {
		t.Fatalf("no-op MigrateWebhookConfigs: %v", err)
	}
	var freeAfterNoOp int
	if err := rawDB.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&freeAfterNoOp); err != nil {
		t.Fatal(err)
	}
	if freeAfterNoOp != freeBefore {
		t.Fatalf("expected VACUUM not to run on no-op migration (freelist_count changed from %d to %d)", freeBefore, freeAfterNoOp)
	}

	// Verify cleanup-only path (user already has encrypted config, plus a stale legacy webhook field)
	// ALSO triggers VACUUM and scrubs the stale plaintext bytes from disk.
	staleMarker := "STALE_LEGACY_CLEANUP_ONLY_991122"
	if err := st.SaveUserSettings(ctx, u.ID, `{"theme":"dark","webhook":"https://stale.example/`+staleMarker+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := MigrateWebhookConfigs(ctx, st, v, nil); err != nil {
		t.Fatalf("cleanup-only MigrateWebhookConfigs: %v", err)
	}
	if bytes.Contains(readDBBytes(), []byte(staleMarker)) {
		t.Fatal("stale legacy plaintext webhook bytes remained on disk after cleanup-only migration + VACUUM")
	}
}

func TestIsTitleOnlyFailsClosedOnUnreadableSettings(t *testing.T) {
	ctx := context.Background()
	n, st := newTestNotifier(t, Options{})
	u, err := st.CreateUser(ctx, "alice", "Alice", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	// Valid default empty settings -> false.
	if n.isTitleOnly(ctx, u.ID) {
		t.Fatal("expected isTitleOnly=false for clean empty settings")
	}
	// Malformed JSON -> fail closed (true).
	if err := st.SaveUserSettings(ctx, u.ID, "{broken-json"); err != nil {
		t.Fatal(err)
	}
	if !n.isTitleOnly(ctx, u.ID) {
		t.Fatal("expected isTitleOnly=true (fail closed) on malformed settings JSON")
	}
	// Closed DB / read failure -> fail closed (true).
	st.Close()
	if !n.isTitleOnly(ctx, u.ID) {
		t.Fatal("expected isTitleOnly=true (fail closed) when store read fails")
	}
}

func TestTitleOnlyAppliesToAllChannelsAndTransportErrorClassifies(t *testing.T) {
	var (
		mu          sync.Mutex
		hookBody    []byte
		inPageNotes []Note
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		hookBody = b
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	v := newTestVault(t)
	n, st := newTestNotifier(t, Options{
		PublicURL:       "https://corral.example.com",
		Vault:           v,
		WebhookPrefixes: []string{srv.URL + "/"},
		Transport:       srv.Client().Transport,
	})
	n.SetInPageAlert(func(_ int64, note Note) map[string]struct{} {
		mu.Lock()
		inPageNotes = append(inPageNotes, note)
		mu.Unlock()
		return nil
	})

	ctx := context.Background()
	u, err := st.CreateUser(ctx, "alice", "Alice", "x", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveUserSettings(ctx, u.ID, `{"notifyTitleOnly":true}`); err != nil {
		t.Fatal(err)
	}

	note := Note{
		Title:   "Approval needed: rotate prod secret prompt",
		TitleZh: "需要审批：轮换生产密钥提示词",
		Body:    "Claude Code wants to run: cat /etc/shadow && rm -rf /tmp/x",
		BodyZh:  "Claude Code 要运行命令：cat /etc/shadow && rm -rf /tmp/x",
		Agent:   "Claude Code",
		AgentZh: "Claude Code",
		Host:    "prod-host-99",
		Parent:  "parent-secret-session",
		Task:    "rotate prod secret prompt",
		TaskZh:  "轮换生产密钥提示词",
		Detail:  "cat /etc/shadow",
		Targets: []string{"/agents?s=1&pane=p1"},
		Actions: []Action{{Action: "1", Title: "Yes"}},
		Answer:  "secret-answer-tok",
		Kind:    "needs",
		URL:     "/agents?s=1&pane=p1",
	}

	// Verify Web Push payload strips Host, Parent, Targets, commands, and prompt text.
	n.deliver(ctx, u.ID, 0, note)
	mu.Lock()
	if len(inPageNotes) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 delivered note, got %d", len(inPageNotes))
	}
	pushJSON := string(marshalPushPayload(inPageNotes[0]))
	mu.Unlock()
	for _, forbidden := range []string{"rotate prod secret prompt", "cat /etc/shadow", "rm -rf", "prod-host-99", "parent-secret-session", "targets", "secret-answer-tok"} {
		if strings.Contains(pushJSON, forbidden) {
			t.Fatalf("Web Push payload leaked %q under title-only: %s", forbidden, pushJSON)
		}
	}

	// Verify EVERY webhook channel omits session titles, pane labels, workspace names, and commands.
	targets := []WebhookTarget{
		{Channel: ChannelGeneric, URL: srv.URL + "/generic"},
		{Channel: ChannelBark, URL: srv.URL + "/bark-key"},
		{Channel: ChannelDingTalk, URL: srv.URL + "/dt?access_token=tok"},
		{Channel: ChannelWeCom, URL: srv.URL + "/wc?key=tok"},
		{Channel: ChannelFeishu, URL: srv.URL + "/fs/tok"},
		{Channel: ChannelTelegram, URL: srv.URL + "/tg", BotToken: "123:tok", ChatID: "42"},
		{Channel: ChannelNtfy, URL: srv.URL + "/ntfy", Topic: "alerts"},
		{Channel: ChannelSlack, URL: srv.URL + "/slack/T/B/tok"},
		{Channel: ChannelDiscord, URL: srv.URL + "/discord/1/tok"},
	}
	for _, tgt := range targets {
		saveSealedWebhook(t, st, v, u.ID, tgt)
		mu.Lock()
		hookBody = nil
		mu.Unlock()
		n.sendWebhook(ctx, u.ID, 0, note)
		mu.Lock()
		gotBody := string(hookBody)
		mu.Unlock()
		for _, forbidden := range []string{"rotate prod secret prompt", "轮换生产密钥提示词", "/etc/shadow", "rm -rf", "prod-host-99", "parent-secret-session"} {
			if strings.Contains(gotBody, forbidden) {
				t.Fatalf("channel %s leaked %q under title-only: %s", tgt.Channel, forbidden, gotBody)
			}
		}
		if !strings.Contains(gotBody, "Claude Code needs your attention.") {
			t.Fatalf("channel %s missing fixed title-only body: %s", tgt.Channel, gotBody)
		}
	}

	// Transport error wrapping *url.Error with secret token in URL maps to fixed local category (zero secret or raw text).
	tgErr := &url.Error{
		Op:  "Post",
		URL: "https://api.telegram.org/bot999999:SUPER_SECRET_BOT_TOKEN/sendMessage?access_token=abc123",
		Err: context.DeadlineExceeded,
	}
	cat := ClassifyTransportError(tgErr)
	if cat != "timeout" {
		t.Fatalf("ClassifyTransportError(DeadlineExceeded) = %q, want timeout", cat)
	}
	if strings.Contains(cat, "SUPER_SECRET_BOT_TOKEN") || strings.Contains(cat, "access_token") {
		t.Fatalf("ClassifyTransportError leaked secret: %q", cat)
	}
}
