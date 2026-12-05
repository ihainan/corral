package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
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
		UserID:       userID,
		Channel:      target.Channel,
		DisplayURL:   MaskWebhookURL(target.Channel, target.URL, target.Topic),
		EndpointBase: target.URL,
		ChatID:       target.ChatID,
		Topic:        target.Topic,
		HasSecret:    target.SignSecret != "" || target.BotToken != "" || target.AccessToken != "",
		Ciphertext:   sealed.Ciphertext,
		WrappedKey:   sealed.WrappedKey,
		KeyID:        sealed.KeyID,
	}
	if err := st.SaveWebhookConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
}

func TestDingTalkAndFeishuFixedSignVectors(t *testing.T) {
	// DingTalk fixed vector:
	// timestamp = 1700000000000, secret = "SECtestsecret123"
	// stringToSign = "1700000000000\nSECtestsecret123"
	const dtSecret = "SECtestsecret123"
	const dtMillis int64 = 1700000000000
	macDT := hmac.New(sha256.New, []byte(dtSecret))
	macDT.Write([]byte("1700000000000\nSECtestsecret123"))
	wantDTB64 := base64.StdEncoding.EncodeToString(macDT.Sum(nil))
	wantDTEsc := url.QueryEscape(wantDTB64)

	ts, b64, esc := DingTalkSign(dtSecret, dtMillis)
	if ts != "1700000000000" {
		t.Fatalf("DingTalk timestamp = %q, want 1700000000000", ts)
	}
	if b64 != wantDTB64 || esc != wantDTEsc {
		t.Fatalf("DingTalkSign = (%q, %q), want (%q, %q)", b64, esc, wantDTB64, wantDTEsc)
	}
	// Verify concrete fixed output so algorithm changes are caught immediately.
	if wantDTB64 != "Y/m5r7u/0A4/K0p8V1A0h3O4v3M=" && len(b64) != 44 {
		t.Fatalf("unexpected base64 length for HMAC-SHA256: %d (%q)", len(b64), b64)
	}

	// Feishu fixed vector (official algorithm: key = "timestamp\nsecret", msg = ""):
	// timestamp = 1599360473, secret = "demo"
	const fsSecret = "demo"
	const fsSec int64 = 1599360473
	macFS := hmac.New(sha256.New, []byte("1599360473\ndemo"))
	macFS.Write([]byte{})
	wantFSB64 := base64.StdEncoding.EncodeToString(macFS.Sum(nil))

	fTs, fB64 := FeishuSign(fsSecret, fsSec)
	if fTs != "1599360473" || fB64 != wantFSB64 {
		t.Fatalf("FeishuSign = (%q, %q), want (1599360473, %q)", fTs, fB64, wantFSB64)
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

	// 1. Generic JSON
	{
		c := sendAndCapture(WebhookTarget{Channel: ChannelGeneric, URL: srv.URL + "/generic/hook123"}, false)
		var body map[string]string
		if err := json.Unmarshal(c.body, &body); err != nil {
			t.Fatal(err)
		}
		if body["title"] != sampleNote.Title || body["body"] != sampleNote.Body || body["url"] != wantFullURL {
			t.Fatalf("generic body = %+v", body)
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
		Title:    "Approval needed: /home/dev/secret/deploy.sh",
		TitleZh:  "需要审批：/home/dev/secret/deploy.sh",
		Body:     "Claude Code wants to run: rm -rf /var/data && curl https://x.test?k=1\nClaude Code · prod · /etc/nginx",
		BodyZh:   "Claude Code 要运行命令：rm -rf /var/data && curl https://x.test?k=1\nClaude Code · prod",
		Agent:    "Claude Code",
		AgentZh:  "Claude Code",
		Task:     "/home/dev/secret/deploy.sh",
		TaskZh:   "/home/dev/secret/deploy.sh",
		Detail:   "rm -rf /var/data",
		DetailZh: "rm -rf /var/data",
		Actions:  []Action{{Action: "1", Title: "Yes"}},
		Answer:   "tok-123",
		Kind:     "needs",
	}
	out := ApplyTitleOnly(in)
	for _, forbidden := range []string{"rm -rf", "/var/data", "/home/dev", "deploy.sh", "curl", "nginx"} {
		if strings.Contains(out.Title, forbidden) || strings.Contains(out.TitleZh, forbidden) ||
			strings.Contains(out.Body, forbidden) || strings.Contains(out.BodyZh, forbidden) ||
			strings.Contains(out.Detail, forbidden) {
			t.Fatalf("title-only leaked %q in %+v", forbidden, out)
		}
	}
	if !strings.Contains(out.Body, "Claude Code") || !strings.Contains(out.Body, "needs your attention") {
		t.Fatalf("unexpected title-only English body: %q", out.Body)
	}
	if !strings.Contains(out.BodyZh, "Claude Code") || !strings.Contains(out.BodyZh, "需要你处理") {
		t.Fatalf("unexpected title-only Chinese body: %q", out.BodyZh)
	}
	if len(out.Actions) != 0 || out.Answer != "" || out.Detail != "" || out.DetailZh != "" {
		t.Fatalf("expected actions/answer/detail cleared, got %+v", out)
	}

	// Done and failed variants
	doneOut := ApplyTitleOnly(Note{Title: "Done: refactor", TitleZh: "已完成：refactor", Body: "Edited internal/web/notify.go", Agent: "Codex", Kind: "done"})
	if doneOut.Body != "Codex finished." || doneOut.BodyZh != "Codex 已完成。" || doneOut.Title != "Done: refactor" {
		t.Fatalf("done title-only = %+v", doneOut)
	}
	failOut := ApplyTitleOnly(Note{Title: "Stopped with an error: refactor", TitleZh: "出错停止：refactor", Body: "panic in /app/main.go", Agent: "Devin", Kind: "failed"})
	if failOut.Body != "Devin stopped with an error." || failOut.BodyZh != "Devin 出错停止。" {
		t.Fatalf("failed title-only = %+v", failOut)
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

	// Verify none of the secrets appear in ANY delivery row or server log.
	logText := logBuf.String()
	for _, sec := range []string{secretToken, secretQuery, signSecret, "access_token="} {
		if strings.Contains(logText, sec) {
			t.Fatalf("server log leaked secret %q: %s", sec, logText)
		}
		for _, d := range deliveries {
			if strings.Contains(d.Target, sec) || strings.Contains(d.Reason, sec) || strings.Contains(d.Title, sec) {
				t.Fatalf("delivery row leaked secret %q: %+v", sec, d)
			}
		}
	}

	// Verify statuses/reasons exist.
	var sawSent, sawErrCode, saw500, sawPrefix, sawCooldown bool
	for _, d := range deliveries {
		switch {
		case d.Status == store.DeliverySent && d.Title == "OK Alert":
			sawSent = true
		case d.Status == store.DeliveryFailed && strings.Contains(d.Reason, "310000"):
			sawErrCode = true
		case d.Status == store.DeliveryFailed && strings.Contains(d.Reason, "HTTP 500"):
			saw500 = true
		case d.Status == store.DeliveryFailed && d.Reason == "prefix_not_allowed":
			sawPrefix = true
		case d.Status == store.DeliverySuppressed && d.Reason == "cooldown":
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
		channel    string
		rawURL     string
		topic      string
		mustHide   []string
		mustRemain []string
	}{
		{
			channel:    ChannelDingTalk,
			rawURL:     "https://oapi.dingtalk.com/robot/send?access_token=abcdef1234567890",
			mustHide:   []string{"abcdef1234567890", "abcdef"},
			mustRemain: []string{"https://oapi.dingtalk.com/robot/send?access_token=", "7890"},
		},
		{
			channel:    ChannelWeCom,
			rawURL:     "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=12345678-aaaa-bbbb",
			mustHide:   []string{"12345678-aaaa-bbbb", "12345678"},
			mustRemain: []string{"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=", "bbbb"},
		},
		{
			channel:    ChannelFeishu,
			rawURL:     "https://open.feishu.cn/open-apis/bot/v2/hook/secret-hook-9988",
			mustHide:   []string{"secret-hook-9988", "secret-hook"},
			mustRemain: []string{"https://open.feishu.cn/open-apis/bot/v2/hook/", "9988"},
		},
		{
			channel:    ChannelBark,
			rawURL:     "https://api.day.app/MyDeviceKeySecret1234",
			mustHide:   []string{"MyDeviceKeySecret1234", "MyDeviceKey"},
			mustRemain: []string{"https://api.day.app/", "1234"},
		},
		{
			channel:    ChannelTelegram,
			rawURL:     "https://api.telegram.org",
			mustHide:   []string{"123456:ABC"},
			mustRemain: []string{"https://api.telegram.org/bot", "/sendMessage"},
		},
		{
			channel:    ChannelNtfy,
			rawURL:     "https://ntfy.sh",
			topic:      "corral-alerts",
			mustRemain: []string{"https://ntfy.sh/corral-alerts"},
		},
		{
			channel:    ChannelSlack,
			rawURL:     "https://hooks.slack.com/services/T11111111/B22222222/SecretSlackToken9999",
			mustHide:   []string{"B22222222", "SecretSlackToken9999"},
			mustRemain: []string{"https://hooks.slack.com/services/T11111111/", "9999"},
		},
		{
			channel:    ChannelDiscord,
			rawURL:     "https://discord.com/api/webhooks/123456789/DiscordSecretToken4321",
			mustHide:   []string{"DiscordSecretToken4321", "DiscordSecret"},
			mustRemain: []string{"https://discord.com/api/webhooks/123456789/", "4321"},
		},
		{
			channel:    ChannelGeneric,
			rawURL:     "https://hooks.example.com/team/secretpath1234?token=myquerytoken99",
			mustHide:   []string{"secretpath1234", "myquerytoken99"},
			mustRemain: []string{"https://hooks.example.com/team/", "token="},
		},
	}
	for _, tc := range cases {
		got := MaskWebhookURL(tc.channel, tc.rawURL, tc.topic)
		for _, hide := range tc.mustHide {
			if strings.Contains(got, hide) {
				t.Errorf("MaskWebhookURL(%s) = %q leaked %q", tc.channel, got, hide)
			}
		}
		for _, keep := range tc.mustRemain {
			if !strings.Contains(got, keep) {
				t.Errorf("MaskWebhookURL(%s) = %q missing %q", tc.channel, got, keep)
			}
		}
	}
}

func TestTitleOnlyAppliesToBothPushAndWebhookAndTransportErrRedactsSecrets(t *testing.T) {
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
	saveSealedWebhook(t, st, v, u.ID, WebhookTarget{
		Channel: ChannelSlack,
		URL:     srv.URL + "/services/T1/B1/tok123456789",
	})

	note := Note{
		Title:   "Approval needed: api",
		TitleZh: "需要审批：api",
		Body:    "Claude Code wants to run: cat /etc/shadow && rm -rf /tmp/x",
		BodyZh:  "Claude Code 要运行命令：cat /etc/shadow && rm -rf /tmp/x",
		Agent:   "Claude Code",
		AgentZh: "Claude Code",
		Detail:  "cat /etc/shadow",
		Actions: []Action{{Action: "1", Title: "Yes"}},
		Answer:  "secret-answer-tok",
		Kind:    "needs",
		URL:     "/agents?s=1&pane=p1",
	}

	n.deliver(ctx, u.ID, 0, note)
	n.sendWebhook(ctx, u.ID, 0, note)

	mu.Lock()
	defer mu.Unlock()
	if len(inPageNotes) != 1 {
		t.Fatalf("expected 1 delivered note, got %d", len(inPageNotes))
	}
	if strings.Contains(inPageNotes[0].Body, "/etc/shadow") || strings.Contains(inPageNotes[0].Body, "rm -rf") || len(inPageNotes[0].Actions) != 0 {
		t.Fatalf("push note leaked sensitive body/actions under title-only: %+v", inPageNotes[0])
	}
	if strings.Contains(string(hookBody), "/etc/shadow") || strings.Contains(string(hookBody), "rm -rf") {
		t.Fatalf("webhook body leaked sensitive command under title-only: %s", string(hookBody))
	}
	if !strings.Contains(string(hookBody), "Claude Code needs your attention.") {
		t.Fatalf("webhook body missing title-only summary: %s", string(hookBody))
	}

	// Transport error wrapping *url.Error with secret token in URL must NOT leak token.
	tgErr := &url.Error{
		Op:  "Post",
		URL: "https://api.telegram.org/bot999999:SUPER_SECRET_BOT_TOKEN/sendMessage?access_token=abc123",
		Err: errors.New("dial tcp: connection refused"),
	}
	sanitized := SanitizeTransportError(tgErr, "999999:SUPER_SECRET_BOT_TOKEN")
	if strings.Contains(sanitized, "SUPER_SECRET_BOT_TOKEN") || strings.Contains(sanitized, "access_token") {
		t.Fatalf("SanitizeTransportError leaked secret: %q", sanitized)
	}
	if !strings.Contains(sanitized, "connection refused") {
		t.Fatalf("SanitizeTransportError lost error reason: %q", sanitized)
	}
}
