package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestPushWebhookAPIEncryptionMaskingAndKeyBinding(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// 1. Webhooks disabled by default (empty prefixes) -> PUT rejected with 403.
	nOff, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		Vault: h.srv.vault,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nOff.Stop)
	h.srv.notifier = nOff

	rDisabled := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "dingtalk",
		"url":     "https://oapi.dingtalk.com/robot/send?access_token=tok123456789",
	})
	mustStatus(t, rDisabled, http.StatusForbidden, "webhooks disabled")

	// 2. Enable specific prefixes (do NOT include slack.com to verify official domains are not exempted).
	var (
		mu       sync.Mutex
		gotPaths []string
		gotBody  []byte
	)
	hookSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotPaths = append(gotPaths, r.URL.Path)
		gotBody = b
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer hookSrv.Close()

	nOn, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		PublicURL: "https://corral.test",
		Vault:     h.srv.vault,
		WebhookPrefixes: []string{
			"https://oapi.dingtalk.com/robot/send",
			"https://api.telegram.org/",
			"https://tg-proxy.example.com/",
			"https://ntfy.sh/",
			"https://ntfy.internal.example/",
			hookSrv.URL + "/",
		},
		Transport: hookSrv.Client().Transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nOn.Stop)
	h.srv.notifier = nOn

	// Official Slack URL not in CORRAL_WEBHOOK_PREFIXES must be rejected (422).
	mustStatus(t, admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "slack",
		"url":     "https://hooks.slack.com/services/T1/B1/SecretSlackToken1234",
	}), http.StatusUnprocessableEntity, "disallowed official slack prefix")

	// 3. Save DingTalk with access_token + sign_secret -> stored encrypted, returned masked.
	dtToken := "dingtalk_secret_token_998877"
	dtSign := "SEC_dingtalk_signing_secret_112233"
	rSaveDT := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel":     "dingtalk",
		"url":         "https://oapi.dingtalk.com/robot/send?access_token=" + dtToken,
		"sign_secret": dtSign,
	})
	mustStatus(t, rSaveDT, http.StatusOK, "save dingtalk")
	dtView := rSaveDT.json()
	if dtView["channel"] != "dingtalk" || dtView["configured"] != true || dtView["has_secret"] != true {
		t.Fatalf("unexpected dingtalk view: %+v", dtView)
	}
	if strings.Contains(string(rSaveDT.Body), dtToken) || strings.Contains(string(rSaveDT.Body), dtSign) {
		t.Fatalf("PUT /api/push/webhook echoed plaintext secret: %s", string(rSaveDT.Body))
	}
	if masked, _ := dtView["masked_url"].(string); !strings.Contains(masked, "https://oapi.dingtalk.com/robot/send?access_token=") || !strings.Contains(masked, "8877") {
		t.Fatalf("unexpected masked_url: %q", masked)
	}

	// Verify DB stores ciphertext (not plaintext secret or URL token).
	dbCfg, err := h.store.WebhookConfigOf(context.Background(), uid)
	if err != nil || !dbCfg.HasSaved || len(dbCfg.Ciphertext) == 0 {
		t.Fatalf("expected vault-sealed webhook config, got %+v err=%v", dbCfg, err)
	}
	if strings.Contains(dbCfg.DisplayURL, dtToken) || strings.Contains(dbCfg.EndpointBase, dtToken) || strings.Contains(string(dbCfg.Ciphertext), dtToken) {
		t.Fatalf("DB row leaked plaintext token: %+v", dbCfg)
	}

	// GET /api/push/webhook & GET /api/push must also not echo plaintext.
	rGet := admin.do("GET", "/api/push/webhook", nil)
	mustStatus(t, rGet, http.StatusOK, "get webhook")
	if strings.Contains(string(rGet.Body), dtToken) || strings.Contains(string(rGet.Body), dtSign) {
		t.Fatalf("GET /api/push/webhook leaked plaintext: %s", string(rGet.Body))
	}
	rPush := admin.do("GET", "/api/push", nil)
	mustStatus(t, rPush, http.StatusOK, "get push info")
	if rPush.json()["webhook_configured"] != true || rPush.json()["webhook_channel"] != "dingtalk" {
		t.Fatalf("GET /api/push missing webhook summary: %+v", rPush.json())
	}
	if strings.Contains(string(rPush.Body), dtToken) || strings.Contains(string(rPush.Body), dtSign) {
		t.Fatalf("GET /api/push leaked plaintext: %s", string(rPush.Body))
	}

	// 4. Key-URL binding: changing DingTalk URL without new sign_secret or clear_secret -> 400 api_key_required.
	rChgDT := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "dingtalk",
		"url":     "https://oapi.dingtalk.com/robot/send?access_token=different_token_5555",
	})
	mustStatus(t, rChgDT, http.StatusBadRequest, "dingtalk url change requires secret")
	if rChgDT.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required, got %s", string(rChgDT.Body))
	}
	// Passing clear_secret: true succeeds and clears has_secret.
	rClrDT := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel":      "dingtalk",
		"url":          "https://oapi.dingtalk.com/robot/send?access_token=different_token_5555",
		"clear_secret": true,
	})
	mustStatus(t, rClrDT, http.StatusOK, "dingtalk url change with clear_secret")
	if rClrDT.json()["has_secret"] != false {
		t.Fatalf("expected has_secret=false after clear_secret, got %+v", rClrDT.json())
	}

	// 5. Telegram: save bot_token + chat_id; updating chat_id keeps token; changing server_url requires bot_token.
	tgToken := "123456:TG_SECRET_TOKEN_XYZ"
	rTG := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel":    "telegram",
		"server_url": "https://api.telegram.org",
		"bot_token":  tgToken,
		"chat_id":    "-100123456",
	})
	mustStatus(t, rTG, http.StatusOK, "save telegram")
	if strings.Contains(string(rTG.Body), tgToken) {
		t.Fatalf("telegram response leaked bot_token: %s", string(rTG.Body))
	}
	// Update chat_id only (same server_url) without re-sending bot_token -> 200 OK.
	rTGChat := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel":    "telegram",
		"server_url": "https://api.telegram.org",
		"chat_id":    "-100999888",
	})
	mustStatus(t, rTGChat, http.StatusOK, "update telegram chat_id keeping token")
	if rTGChat.json()["chat_id"] != "-100999888" || rTGChat.json()["has_secret"] != true {
		t.Fatalf("unexpected telegram update view: %+v", rTGChat.json())
	}
	// Change server_url without bot_token -> 400 api_key_required.
	rTGServer := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel":    "telegram",
		"server_url": "https://tg-proxy.example.com",
		"chat_id":    "-100999888",
	})
	mustStatus(t, rTGServer, http.StatusBadRequest, "telegram server_url change requires bot_token")
	if rTGServer.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required, got %s", string(rTGServer.Body))
	}

	// 6. ntfy: save server_url + topic + access_token; changing topic requires re-entering or clearing token.
	ntfyTok := "tk_ntfy_super_secret_777"
	rNtfy := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel":      "ntfy",
		"server_url":   "https://ntfy.sh",
		"topic":        "corral-ops",
		"access_token": ntfyTok,
	})
	mustStatus(t, rNtfy, http.StatusOK, "save ntfy")
	if strings.Contains(string(rNtfy.Body), ntfyTok) {
		t.Fatalf("ntfy response leaked access_token: %s", string(rNtfy.Body))
	}
	rNtfyChg := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel":    "ntfy",
		"server_url": "https://ntfy.sh",
		"topic":      "corral-other",
	})
	mustStatus(t, rNtfyChg, http.StatusBadRequest, "ntfy topic change requires token")
	if rNtfyChg.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required for ntfy topic change, got %s", string(rNtfyChg.Body))
	}

	// 7. Live test push to httptest server records delivery in GET /api/push/deliveries.
	mustStatus(t, admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "dingtalk",
		"url":     hookSrv.URL + "/robot/send?access_token=" + dtToken,
	}), http.StatusOK, "save httptest dingtalk")
	mustStatus(t, admin.do("POST", "/api/push/test", nil), http.StatusOK, "send test push")

	deadline := time.Now().Add(3 * time.Second)
	var items []any
	for time.Now().Before(deadline) {
		rDel := admin.do("GET", "/api/push/deliveries", nil)
		mustStatus(t, rDel, http.StatusOK, "list deliveries")
		items, _ = rDel.json()["items"].([]any)
		if len(items) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(items) == 0 {
		t.Fatal("expected at least 1 delivery record after POST /api/push/test")
	}
	first := items[0].(map[string]any)
	if first["channel"] != "dingtalk" || first["status"] != "sent" {
		t.Fatalf("unexpected test delivery item: %+v", first)
	}
	mu.Lock()
	if len(gotPaths) == 0 || !strings.Contains(string(gotBody), `"msgtype":"markdown"`) {
		t.Fatalf("httptest server did not receive dingtalk markdown payload: paths=%v body=%s", gotPaths, string(gotBody))
	}
	mu.Unlock()

	// 8. DELETE /api/push/webhook removes config.
	mustStatus(t, admin.do("DELETE", "/api/push/webhook", nil), http.StatusOK, "delete webhook")
	afterDel := admin.do("GET", "/api/push/webhook", nil).json()
	if afterDel["configured"] != false {
		t.Fatalf("expected configured=false after delete, got %+v", afterDel)
	}
}

func TestNotifyTitleOnlyAndSuppressionDeliveries(t *testing.T) {
	approvalScreen := "──────────────\nBash command\nrm -rf /var/secret/files\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return approvalScreen, "dig-1", true
	})

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	n, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		Vault: h.srv.vault,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	h.srv.notifier = n
	h.srv.notifier.SetTitleOnlyCheck(func(u int64) bool { return h.srv.notifyPrefs(u).NotifyTitleOnly })

	// Enable notifyTitleOnly via PATCH /api/me/settings.
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "title-only-test", "seq": 1,
		"set": map[string]any{"notifyTitleOnly": true},
	}), http.StatusOK, "enable notifyTitleOnly")
	if got := admin.do("GET", "/api/me/settings", nil).json(); got["notifyTitleOnly"] != true {
		t.Fatalf("notifyTitleOnly = %v, want true", got["notifyTitleOnly"])
	}

	sessID := "1122334455667788"
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "Deploy Task", TerminalID: "t1"},
		},
	}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv1", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	h.srv.herdrSocks.setChimes(sessID, newChimeCounts())
	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "prod", Persistence: "herdr"}
	host := &store.Host{ID: 1, Name: "prod"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	if len(got) != 1 {
		t.Fatalf("expected 1 note, got %d", len(got))
	}
	if strings.Contains(got[0].Body, "rm -rf") || strings.Contains(got[0].Body, "/var/secret") || len(got[0].Actions) != 0 {
		t.Fatalf("notifyTitleOnly leaked command/path/actions: %+v", got[0])
	}
	if !strings.Contains(got[0].Body, "Claude Code") || !strings.Contains(got[0].BodyZh, "需要你处理") {
		t.Fatalf("notifyTitleOnly missing generic summary: %+v", got[0])
	}

	// Turn off notifyDone -> done transition records a suppressed(disabled_by_pref) delivery.
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "title-only-test", "seq": 2,
		"set": map[string]any{"notifyDone": false, "notifyFailed": false},
	}), http.StatusOK, "disable notifyDone and notifyFailed")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()

	// Viewing suppression: mark pane as looked at, trigger blocked -> records suppressed(viewing).
	h.srv.looks.note(sessID, "w1:p1", "look-1")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	h.srv.looks.end(sessID, "w1:p1", "look-1")

	rDel := admin.do("GET", "/api/push/deliveries", nil)
	mustStatus(t, rDel, http.StatusOK, "get deliveries")
	rawItems, _ := rDel.json()["items"].([]any)
	var sawDisabled, sawViewing bool
	for _, it := range rawItems {
		m := it.(map[string]any)
		if m["status"] == "suppressed" && m["reason"] == "disabled_by_pref" {
			sawDisabled = true
		}
		if m["status"] == "suppressed" && m["reason"] == "viewing" {
			sawViewing = true
		}
	}
	if !sawDisabled || !sawViewing {
		rawJSON, _ := json.Marshal(rawItems)
		t.Fatalf("missing expected suppression records (disabled=%v viewing=%v): %s", sawDisabled, sawViewing, string(rawJSON))
	}
}
