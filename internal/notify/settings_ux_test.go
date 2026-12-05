package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ihainan/corral/internal/store"
)

func TestSendTestTargetedAndOutcomes(t *testing.T) {
	ctx := context.Background()

	var (
		hookStatus atomic.Int32
		hookHits   atomic.Int32
	)
	hookStatus.Store(http.StatusOK)

	hookSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hookHits.Add(1)
		w.WriteHeader(int(hookStatus.Load()))
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer hookSrv.Close()

	n, st := newTestNotifier(t, Options{
		PublicURL:       "https://corral.test",
		WebhookPrefixes: []string{hookSrv.URL + "/"},
		Transport:       hookSrv.Client().Transport,
		RateMax:         50,
	})
	u, err := st.CreateUser(ctx, "alice", "Alice", "hash", "member")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveUserSettings(ctx, u.ID, `{"webhook":"`+hookSrv.URL+`/hook"}`); err != nil {
		t.Fatal(err)
	}

	note := Note{
		Title:   "Corral",
		Body:    "This is a test notification.",
		TitleZh: "Corral",
		BodyZh:  "这是一条测试通知。",
		URL:     "/settings",
		Tag:     "test-1",
		Kind:    "test",
	}

	cases := []struct {
		name           string
		target         string
		endpoint       string
		statusCode     int32
		wantChannel    string
		wantStatus     string
		wantReasonPart string
		wantHookDelta  int32
	}{
		{
			name:          "webhook target delivers and reports sent",
			target:        TestTargetWebhook,
			statusCode:    http.StatusOK,
			wantChannel:   ChannelGeneric,
			wantStatus:    store.DeliverySent,
			wantHookDelta: 1,
		},
		{
			name:           "webhook target surfaces actual HTTP failure",
			target:         TestTargetWebhook,
			statusCode:     http.StatusInternalServerError,
			wantChannel:    ChannelGeneric,
			wantStatus:     store.DeliveryFailed,
			wantReasonPart: "HTTP 500",
			wantHookDelta:  1,
		},
		{
			name:           "webpush target with unregistered endpoint does not hit webhook",
			target:         TestTargetWebPush,
			endpoint:       "https://push.example/missing",
			statusCode:     http.StatusOK,
			wantChannel:    "webpush",
			wantStatus:     store.DeliverySuppressed,
			wantReasonPart: "not_subscribed",
			wantHookDelta:  0,
		},
		{
			name:          "all target delivers to configured webhook",
			target:        TestTargetAll,
			statusCode:    http.StatusOK,
			wantChannel:   ChannelGeneric,
			wantStatus:    store.DeliverySent,
			wantHookDelta: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hookStatus.Store(tc.statusCode)
			beforeHits := hookHits.Load()
			results := n.SendTest(ctx, u.ID, tc.target, tc.endpoint, note)
			if len(results) != 1 {
				t.Fatalf("got %d results (%+v), want 1", len(results), results)
			}
			got := results[0]
			if got.Channel != tc.wantChannel || got.Status != tc.wantStatus {
				t.Fatalf("got %+v, want channel=%q status=%q", got, tc.wantChannel, tc.wantStatus)
			}
			if tc.wantReasonPart != "" && !strings.Contains(got.Reason, tc.wantReasonPart) {
				t.Fatalf("reason = %q, want substring %q", got.Reason, tc.wantReasonPart)
			}
			if delta := hookHits.Load() - beforeHits; delta != tc.wantHookDelta {
				t.Fatalf("webhook hits delta = %d, want %d", delta, tc.wantHookDelta)
			}
		})
	}
}

func TestWebhookLanguageFollowsUserSetting(t *testing.T) {
	ctx := context.Background()

	var (
		mu         sync.Mutex
		lastTitle  string
		lastBody   string
	)
	hookSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var payload struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		}
		_ = json.Unmarshal(raw, &payload)
		mu.Lock()
		lastTitle = payload.Title
		lastBody = payload.Body
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	cases := []struct {
		name            string
		siteDefaultZh   bool
		userLang        string
		wantTitle       string
		wantBody        string
		wantDeliveryZh  bool
	}{
		{
			name:           "user zh-CN overrides English site default",
			siteDefaultZh:  false,
			userLang:       "zh-CN",
			wantTitle:      "需要你处理：Claude Code",
			wantBody:       "请批准执行命令。",
			wantDeliveryZh: true,
		},
		{
			name:           "user en overrides Chinese site default",
			siteDefaultZh:  true,
			userLang:       "en",
			wantTitle:      "Needs your attention: Claude Code",
			wantBody:       "Approve command.",
			wantDeliveryZh: false,
		},
		{
			name:           "unset user lang falls back to site default zh",
			siteDefaultZh:  true,
			userLang:       "",
			wantTitle:      "需要你处理：Claude Code",
			wantBody:       "请批准执行命令。",
			wantDeliveryZh: true,
		},
		{
			name:           "unset user lang falls back to site default en",
			siteDefaultZh:  false,
			userLang:       "",
			wantTitle:      "Needs your attention: Claude Code",
			wantBody:       "Approve command.",
			wantDeliveryZh: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, st := newTestNotifier(t, Options{
				PublicURL:       "https://corral.test",
				WebhookPrefixes: []string{hookSrv.URL + "/"},
				WebhookChinese:  tc.siteDefaultZh,
				Transport:       hookSrv.Client().Transport,
			})
			u, err := st.CreateUser(ctx, "u1", "User", "hash", "member")
			if err != nil {
				t.Fatal(err)
			}
			settings := map[string]any{"webhook": hookSrv.URL + "/hook"}
			if tc.userLang != "" {
				settings["lang"] = tc.userLang
			}
			rawSettings, _ := json.Marshal(settings)
			if err := st.SaveUserSettings(ctx, u.ID, string(rawSettings)); err != nil {
				t.Fatal(err)
			}

			note := Note{
				Title:   "Needs your attention: Claude Code",
				Body:    "Approve command.",
				TitleZh: "需要你处理：Claude Code",
				BodyZh:  "请批准执行命令。",
				Agent:   "Claude Code",
				Kind:    "needs",
				URL:     "/agents",
				Tag:     "tag-lang",
			}
			res := n.SendTest(ctx, u.ID, TestTargetWebhook, "", note)
			if len(res) != 1 || res[0].Status != store.DeliverySent {
				t.Fatalf("SendTest = %+v, want sent", res)
			}

			mu.Lock()
			gotTitle, gotBody := lastTitle, lastBody
			mu.Unlock()
			if gotTitle != tc.wantTitle || gotBody != tc.wantBody {
				t.Fatalf("webhook payload = (%q, %q), want (%q, %q)", gotTitle, gotBody, tc.wantTitle, tc.wantBody)
			}

			deliveries, err := st.ListPushDeliveries(ctx, u.ID, 5)
			if err != nil || len(deliveries) == 0 {
				t.Fatalf("ListPushDeliveries err=%v len=%d", err, len(deliveries))
			}
			isZh := strings.Contains(deliveries[0].Title, "需要你处理")
			if isZh != tc.wantDeliveryZh {
				t.Fatalf("delivery title = %q, wantDeliveryZh=%v", deliveries[0].Title, tc.wantDeliveryZh)
			}
		})
	}
}

func TestSetWebhookPrefixesRuntimeUpdate(t *testing.T) {
	n, _ := newTestNotifier(t, Options{})
	if n.WebhooksEnabled() {
		t.Fatal("expected webhooks disabled initially")
	}

	if err := n.SetWebhookPrefixes([]string{"https://api.day.app", "https://oapi.dingtalk.com/robot/send"}); err != nil {
		t.Fatalf("SetWebhookPrefixes failed: %v", err)
	}
	if !n.WebhooksEnabled() {
		t.Fatal("expected webhooks enabled after SetWebhookPrefixes")
	}
	allowed := n.WebhookAllowedChannels()
	if !allowed[ChannelBark] || !allowed[ChannelDingTalk] || allowed[ChannelSlack] {
		t.Fatalf("unexpected WebhookAllowedChannels: %+v", allowed)
	}
	if err := n.CheckWebhook("https://api.day.app/mykey"); err != nil {
		t.Fatalf("expected Bark URL allowed, got %v", err)
	}

	// Invalid update must fail without mutating existing allowed prefixes.
	if err := n.SetWebhookPrefixes([]string{"ftp://bad.example/"}); err == nil {
		t.Fatal("expected invalid prefix to fail")
	}
	if !n.WebhooksEnabled() || len(n.WebhookPrefixes()) != 2 {
		t.Fatalf("existing prefixes mutated on failed update: %+v", n.WebhookPrefixes())
	}

	// Clearing prefixes disables webhooks again.
	if err := n.SetWebhookPrefixes(nil); err != nil {
		t.Fatalf("clear prefixes failed: %v", err)
	}
	if n.WebhooksEnabled() {
		t.Fatal("expected webhooks disabled after clearing prefixes")
	}
}
