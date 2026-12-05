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

	"github.com/ihainan/corral/internal/corrald/proto"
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
	if masked, _ := dtView["masked_url"].(string); masked != "https://oapi.dingtalk.com/••••" {
		t.Fatalf("unexpected origin-only masked_url: %q", masked)
	}

	// Verify DB stores ciphertext + HMAC fingerprint (never plaintext token or path).
	dbCfg, err := h.store.WebhookConfigOf(context.Background(), uid)
	if err != nil || !dbCfg.HasSaved || len(dbCfg.Ciphertext) == 0 {
		t.Fatalf("expected vault-sealed webhook config, got %+v err=%v", dbCfg, err)
	}
	if strings.Contains(dbCfg.DisplayURL, dtToken) || strings.Contains(dbCfg.DisplayURL, "/robot/send") ||
		strings.Contains(dbCfg.EndpointFingerprint, dtToken) || strings.Contains(dbCfg.EndpointFingerprint, "dingtalk") ||
		!strings.HasPrefix(dbCfg.EndpointFingerprint, "v1:") ||
		strings.Contains(string(dbCfg.Ciphertext), dtToken) {
		t.Fatalf("DB row leaked plaintext token/path or missing HMAC fingerprint: %+v", dbCfg)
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

	// 6. ntfy: topic & access_token are vault-sealed (never echoed); changing server_url requires re-entering topic;
	// changing topic with saved token requires re-entering or clearing token.
	ntfyTopic := "corral-secret-topic-8844"
	ntfyTok := "tk_ntfy_super_secret_777"
	rNtfy := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel":      "ntfy",
		"server_url":   "https://ntfy.sh",
		"topic":        ntfyTopic,
		"access_token": ntfyTok,
	})
	mustStatus(t, rNtfy, http.StatusOK, "save ntfy")
	ntfyView := rNtfy.json()
	if ntfyView["has_topic"] != true || ntfyView["has_secret"] != true {
		t.Fatalf("unexpected ntfy view: %+v", ntfyView)
	}
	if _, hasPlainTopic := ntfyView["topic"]; hasPlainTopic {
		t.Fatalf("ntfy response must not include topic key: %+v", ntfyView)
	}
	if strings.Contains(string(rNtfy.Body), ntfyTopic) || strings.Contains(string(rNtfy.Body), ntfyTok) {
		t.Fatalf("ntfy PUT response leaked topic or access_token: %s", string(rNtfy.Body))
	}
	rNtfyGet := admin.do("GET", "/api/push/webhook", nil)
	mustStatus(t, rNtfyGet, http.StatusOK, "get ntfy")
	if strings.Contains(string(rNtfyGet.Body), ntfyTopic) || strings.Contains(string(rNtfyGet.Body), ntfyTok) {
		t.Fatalf("ntfy GET response leaked topic or access_token: %s", string(rNtfyGet.Body))
	}
	if rNtfyGet.json()["has_topic"] != true {
		t.Fatalf("expected has_topic=true on GET, got %+v", rNtfyGet.json())
	}
	ntfyDBCfg, err := h.store.WebhookConfigOf(context.Background(), uid)
	if err != nil || !ntfyDBCfg.HasSaved || !ntfyDBCfg.HasTopic || strings.Contains(string(ntfyDBCfg.Ciphertext), ntfyTopic) || strings.Contains(ntfyDBCfg.DisplayURL, ntfyTopic) {
		t.Fatalf("ntfy DB row did not seal topic properly: %+v err=%v", ntfyDBCfg, err)
	}
	// Changing topic with saved token without re-entering or clearing token -> 400 api_key_required.
	rNtfyChg := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel":    "ntfy",
		"server_url": "https://ntfy.sh",
		"topic":      "corral-other",
	})
	mustStatus(t, rNtfyChg, http.StatusBadRequest, "ntfy topic change requires token")
	if rNtfyChg.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required for ntfy topic change, got %s", string(rNtfyChg.Body))
	}
	// Keeping server_url and omitting topic allows clearing access_token while keeping encrypted topic.
	rNtfyClearTok := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel":      "ntfy",
		"server_url":   "https://ntfy.sh",
		"clear_secret": true,
	})
	mustStatus(t, rNtfyClearTok, http.StatusOK, "ntfy clear token keeping encrypted topic")
	if rNtfyClearTok.json()["has_topic"] != true || rNtfyClearTok.json()["has_secret"] != false {
		t.Fatalf("unexpected ntfy view after clearing token: %+v", rNtfyClearTok.json())
	}
	// Changing server_url without re-entering topic (even with no access token) -> 400 api_key_required.
	rNtfyMoveServer := admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel":    "ntfy",
		"server_url": "https://ntfy.internal.example",
	})
	mustStatus(t, rNtfyMoveServer, http.StatusBadRequest, "ntfy server_url change requires topic")
	if rNtfyMoveServer.json()["error"] != "api_key_required" {
		t.Fatalf("expected api_key_required when changing ntfy server_url without topic, got %s", string(rNtfyMoveServer.Body))
	}
	// Changing server_url WITH a new topic succeeds and delivers to the decrypted topic path.
	ntfyUser := h.member(admin, "ntfyuser")
	rNtfyLive := ntfyUser.do("PUT", "/api/push/webhook", map[string]any{
		"channel":    "ntfy",
		"server_url": hookSrv.URL,
		"topic":      ntfyTopic,
	})
	mustStatus(t, rNtfyLive, http.StatusOK, "save live ntfy")
	mustStatus(t, ntfyUser.do("POST", "/api/push/test", nil), http.StatusOK, "send ntfy test push")
	ntfyDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(ntfyDeadline) {
		mu.Lock()
		nPaths := len(gotPaths)
		mu.Unlock()
		if nPaths > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	if len(gotPaths) == 0 || gotPaths[len(gotPaths)-1] != "/"+ntfyTopic {
		t.Fatalf("expected live ntfy push to hit /%s, got paths=%v", ntfyTopic, gotPaths)
	}
	gotPaths = nil
	gotBody = nil
	mu.Unlock()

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
	// Suppressed delivery records must NEVER contain raw pane labels or workspace names.
	for _, it := range rawItems {
		m := it.(map[string]any)
		title, _ := m["title"].(string)
		if strings.Contains(title, "Deploy Task") || strings.Contains(title, "Proj") {
			t.Fatalf("delivery record leaked raw pane label or workspace: %+v", m)
		}
	}
}

func TestWebhookPrefixVisibilityAdminVsMemberAndOptimisticConcurrency(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	member := h.member(admin, "bob")

	secretAdminPath := "admin-only-bark-device-secret-999"
	n, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		Vault: h.srv.vault,
		WebhookPrefixes: []string{
			"https://api.day.app/" + secretAdminPath + "/",
			"https://oapi.dingtalk.com/robot/send",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	h.srv.notifier = n

	// 1. Member GET /api/push and GET /api/push/webhook must NEVER see full path prefix.
	rMemberPush := member.do("GET", "/api/push", nil)
	mustStatus(t, rMemberPush, http.StatusOK, "member /api/push")
	if strings.Contains(string(rMemberPush.Body), secretAdminPath) {
		t.Fatalf("GET /api/push leaked admin path secret: %s", string(rMemberPush.Body))
	}
	rMemberWH := member.do("GET", "/api/push/webhook", nil)
	mustStatus(t, rMemberWH, http.StatusOK, "member /api/push/webhook")
	if strings.Contains(string(rMemberWH.Body), secretAdminPath) {
		t.Fatalf("GET /api/push/webhook leaked admin path secret: %s", string(rMemberWH.Body))
	}
	whBody := rMemberWH.json()
	if _, hasRaw := whBody["webhook_prefixes"]; hasRaw {
		t.Fatalf("GET /api/push/webhook must not return webhook_prefixes: %+v", whBody)
	}
	chAllowed, _ := whBody["channel_allowed"].(map[string]any)
	if chAllowed["bark"] != true || chAllowed["dingtalk"] != true || chAllowed["slack"] != false {
		t.Fatalf("unexpected channel_allowed: %+v", chAllowed)
	}

	// 2. Admin GET /api/admin/settings DOES return full webhook_prefixes; member gets 403.
	mustStatus(t, member.do("GET", "/api/admin/settings", nil), http.StatusForbidden, "member admin settings forbidden")
	rAdminSettings := admin.do("GET", "/api/admin/settings", nil)
	mustStatus(t, rAdminSettings, http.StatusOK, "admin settings")
	statusObj, _ := rAdminSettings.json()["status"].(map[string]any)
	adminPrefixes, _ := statusObj["webhook_prefixes"].([]any)
	if len(adminPrefixes) != 2 || adminPrefixes[0] != "https://api.day.app/"+secretAdminPath+"/" {
		t.Fatalf("admin system settings missing full webhook_prefixes: %+v", adminPrefixes)
	}

	// 3. Optimistic concurrency control on PUT /api/push/webhook -> 409 settings_conflict.
	rSave1 := member.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "dingtalk",
		"url":     "https://oapi.dingtalk.com/robot/send?access_token=tok1",
		"version": 0,
	})
	mustStatus(t, rSave1, http.StatusOK, "first save version 0")
	v1 := int64(rSave1.json()["version"].(float64))
	if v1 != 1 {
		t.Fatalf("expected version 1 after first save, got %d", v1)
	}
	// Stale version 0 now conflicts with 409 settings_conflict.
	rConflict0 := member.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "dingtalk",
		"url":     "https://oapi.dingtalk.com/robot/send?access_token=tok2",
		"version": 0,
	})
	mustStatus(t, rConflict0, http.StatusConflict, "stale version 0 conflict")
	if rConflict0.json()["error"] != "settings_conflict" {
		t.Fatalf("expected settings_conflict, got %s", string(rConflict0.Body))
	}
	// Save with current version 1 -> succeeds and advances to version 2.
	rSave2 := member.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "dingtalk",
		"url":     "https://oapi.dingtalk.com/robot/send?access_token=tok2",
		"version": v1,
	})
	mustStatus(t, rSave2, http.StatusOK, "second save version 1")
	if v2 := int64(rSave2.json()["version"].(float64)); v2 != 2 {
		t.Fatalf("expected version 2, got %d", v2)
	}
	// Replaying version 1 returns 409 settings_conflict.
	rConflict1 := member.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "dingtalk",
		"url":     "https://oapi.dingtalk.com/robot/send?access_token=tok3",
		"version": v1,
	})
	mustStatus(t, rConflict1, http.StatusConflict, "stale version 1 conflict")
	if rConflict1.json()["error"] != "settings_conflict" {
		t.Fatalf("expected settings_conflict, got %s", string(rConflict1.Body))
	}

	// DELETE with stale version 1 returns 409 settings_conflict and leaves config intact.
	rDelStale := member.do("DELETE", "/api/push/webhook", map[string]any{"version": v1})
	mustStatus(t, rDelStale, http.StatusConflict, "delete with stale version 1")
	if rDelStale.json()["error"] != "settings_conflict" {
		t.Fatalf("expected settings_conflict on stale delete, got %s", string(rDelStale.Body))
	}
	if member.do("GET", "/api/push/webhook", nil).json()["configured"] != true {
		t.Fatal("stale delete removed config")
	}

	// DELETE with current version 2 succeeds.
	mustStatus(t, member.do("DELETE", "/api/push/webhook", map[string]any{"version": 2}), http.StatusOK, "delete with current version 2")
	if member.do("GET", "/api/push/webhook", nil).json()["configured"] != false {
		t.Fatal("expected configured=false after versioned delete")
	}

	// Recreating after delete MUST NOT reuse old versions (1 or 2).
	rRecreate := member.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "dingtalk",
		"url":     "https://oapi.dingtalk.com/robot/send?access_token=tok_recreated",
		"version": 0,
	})
	mustStatus(t, rRecreate, http.StatusOK, "recreate after delete")
	v3 := int64(rRecreate.json()["version"].(float64))
	if v3 <= 2 {
		t.Fatalf("expected recreated version > 2 (never reusing deleted versions), got %d", v3)
	}
	// Stale tab holding old version 1 or 2 cannot overwrite OR delete the recreated config.
	rStalePutAfterRecreate := member.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "dingtalk",
		"url":     "https://oapi.dingtalk.com/robot/send?access_token=tok_stale",
		"version": v1,
	})
	mustStatus(t, rStalePutAfterRecreate, http.StatusConflict, "stale PUT version 1 after delete+recreate")
	if rStalePutAfterRecreate.json()["error"] != "settings_conflict" {
		t.Fatalf("expected settings_conflict, got %s", string(rStalePutAfterRecreate.Body))
	}
	rStaleDelAfterRecreate := member.do("DELETE", "/api/push/webhook?version=2", nil)
	mustStatus(t, rStaleDelAfterRecreate, http.StatusConflict, "stale DELETE query version 2 after delete+recreate")
	if rStaleDelAfterRecreate.json()["error"] != "settings_conflict" {
		t.Fatalf("expected settings_conflict, got %s", string(rStaleDelAfterRecreate.Body))
	}

	// 4. Compatible PATCH /api/me/settings: older seq must never overwrite newer webhook atomically.
	memberUID := int64(member.do("GET", "/api/me", nil).json()["id"].(float64))
	mustStatus(t, member.do("PATCH", "/api/me/settings", map[string]any{
		"user": memberUID, "writer": "seq-writer", "seq": 10,
		"set": map[string]any{"webhook": "https://oapi.dingtalk.com/robot/send?access_token=newer_seq_10"},
	}), http.StatusOK, "patch seq 10")
	rStale := member.do("PATCH", "/api/me/settings", map[string]any{
		"user": memberUID, "writer": "seq-writer", "seq": 5,
		"set": map[string]any{"webhook": "https://oapi.dingtalk.com/robot/send?access_token=older_seq_5"},
	})
	mustStatus(t, rStale, http.StatusOK, "patch stale seq 5")
	cfgAfterStale, err := h.store.WebhookConfigOf(context.Background(), memberUID)
	if err != nil {
		t.Fatal(err)
	}
	secAfterStale, err := h.srv.openWebhookSecrets(cfgAfterStale)
	if err != nil {
		t.Fatal(err)
	}
	if secAfterStale.URL != "https://oapi.dingtalk.com/robot/send?access_token=newer_seq_10" {
		t.Fatalf("stale seq overwrote newer webhook: got %q", secAfterStale.URL)
	}
}

func TestCorraldTitleOnlyAndFailClosedPrefs(t *testing.T) {
	var (
		mu       sync.Mutex
		gotBody  []byte
	)
	hookSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = b
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	n, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		Vault:           h.srv.vault,
		WebhookPrefixes: []string{hookSrv.URL + "/"},
		Transport:       hookSrv.Client().Transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	h.srv.notifier = n
	h.srv.notifier.SetTitleOnlyCheck(func(u int64) bool { return h.srv.notifyPrefs(u).NotifyTitleOnly })

	mustStatus(t, admin.do("PUT", "/api/push/webhook", map[string]any{
		"channel": "generic",
		"url":     hookSrv.URL + "/corrald-hook",
	}), http.StatusOK, "save webhook")

	// Corrupt user_settings JSON -> notifyPrefs must fail closed (NotifyTitleOnly == true).
	if err := h.store.SaveUserSettings(context.Background(), uid, "{malformed-json"); err != nil {
		t.Fatal(err)
	}
	h.srv.invalidateNotifyPrefs(uid)
	if !h.srv.notifyPrefs(uid).NotifyTitleOnly {
		t.Fatal("notifyPrefs must fail closed (NotifyTitleOnly=true) on unreadable settings JSON")
	}

	// Restore valid settings with notifyTitleOnly: true and trigger corrald blocked delivery.
	if err := h.store.SaveUserSettings(context.Background(), uid, `{"notifyNeeds":true,"notifyTitleOnly":true}`); err != nil {
		t.Fatal(err)
	}
	h.srv.invalidateNotifyPrefs(uid)
	host, err := h.store.CreateHost(context.Background(), &store.Host{OwnerID: uid, Name: "prod-db-secret", Address: "10.0.0.1", Port: 22, Username: "root"})
	if err != nil {
		t.Fatal(err)
	}
	// Mark corrald eligible for host via direct delivery call after registering host.
	h.srv.deliverCorraldBlocked(
		corraldAgentKey{userID: uid, acct: hostAccountID{fingerprint: "fp1", username: "root"}, socket: "/run/herdr.sock", paneID: "p1"},
		host.ID,
		[]int64{host.ID},
		proto.AgentStatusEventData{
			Socket:     "/run/herdr.sock",
			PaneID:     "p1",
			Agent:      "codex",
			Workspace:  "secret-payroll-workspace",
			Label:      "dump all customer passwords",
			Title:      "please print /etc/shadow",
			TerminalID: "term-1",
			StateSeq:   1,
		},
	)
	// Even if corraldEligibleAny returns false in a bare harness, also verify note directly via Notifier.
	note := notify.Note{
		Title:   "dump all customer passwords needs you",
		TitleZh: "dump all customer passwords 在等你处理",
		Body:    "secret-payroll-workspace\nplease print /etc/shadow",
		BodyZh:  "secret-payroll-workspace\nplease print /etc/shadow",
		Agent:   "Codex",
		AgentZh: "Codex",
		Task:    "dump all customer passwords",
		TaskZh:  "dump all customer passwords",
		URL:     "/agents",
		Tag:     "corrald-test-1",
		Kind:    "needs",
	}
	n.Send(context.Background(), uid, note)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		has := len(gotBody) > 0
		mu.Unlock()
		if has {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	bodyStr := string(gotBody)
	mu.Unlock()
	if bodyStr == "" {
		t.Fatal("timed out waiting for corrald webhook delivery")
	}
	for _, forbidden := range []string{"dump all customer passwords", "secret-payroll-workspace", "/etc/shadow", "prod-db-secret"} {
		if strings.Contains(bodyStr, forbidden) {
			t.Fatalf("corrald title-only webhook leaked %q: %s", forbidden, bodyStr)
		}
	}
	if !strings.Contains(bodyStr, "Needs your attention: Codex") || !strings.Contains(bodyStr, "Codex needs your attention.") {
		t.Fatalf("unexpected corrald title-only payload: %s", bodyStr)
	}
}

func TestTmuxNotificationTitleMatchesAgentRowAndRespectsTitleOnly(t *testing.T) {
	approvalScreen := "──────────────\nBash command\nnpm test\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return approvalScreen, "", true
	})

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	sess := &term.Session{
		ID:          "tmux-title-sess-1",
		OwnerID:     uid,
		HostID:      1,
		HostName:    "devbox",
		Persistence: store.PersistTmux,
	}
	host := &store.Host{ID: 1, Name: "devbox"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	// Case 1: tmux window is named "frontend", Codex pane has session thread title "Fix login race".
	// Notification title must use "Fix login race", NOT window name "frontend".
	paneWithThread := herdr.Pane{
		ID:          "%1",
		Agent:       "codex",
		AgentStatus: herdr.StatusBlocked,
		Title:       "Fix login race | my-app",
		Cwd:         "/home/alice/my-app",
	}
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      paneWithThread,
		Workspace: "frontend",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	if len(got) != 1 || !strings.Contains(got[0].Title, "Fix login race") || strings.Contains(got[0].Title, "frontend") {
		t.Fatalf("tmux notification title with thread_title = %q, want Fix login race (not window name frontend)", got[0].Title)
	}
	h.srv.endSessionAlerts(sess)
	resetNotes()

	// Case 2: tmux window is named "frontend", Claude pane has only bare launch command title, cwd is /home/alice/corral-web.
	// Notification title must fall back to cwd basename "corral-web", NOT window name "frontend".
	paneWithCwd := herdr.Pane{
		ID:          "%2",
		Agent:       "claude",
		AgentStatus: herdr.StatusBlocked,
		Title:       "✳ claude --dangerously-skip-permissions",
		Cwd:         "/home/alice/corral-web",
	}
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      paneWithCwd,
		Workspace: "frontend",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	if len(got) != 1 || !strings.Contains(got[0].Title, "corral-web") || strings.Contains(got[0].Title, "frontend") {
		t.Fatalf("tmux notification title with cwd fallback = %q, want corral-web (not frontend)", got[0].Title)
	}
	h.srv.endSessionAlerts(sess)
	resetNotes()

	// Case 3: Home directory cwd -> "~" (matching tmuxRow.ts), NOT window name "frontend".
	paneHome := herdr.Pane{
		ID:          "%3",
		Agent:       "claude",
		AgentStatus: herdr.StatusBlocked,
		Title:       "claude",
		Cwd:         "/home/alice",
	}
	if en, _ := h.srv.tmuxPaneTaskName(sess.ID, paneHome); en != "~" {
		t.Fatalf("tmuxPaneTaskName(home) = %q, want ~", en)
	}

	// Case 4: When notifyTitleOnly is ON, tmux notification uses fixed rule (NOT session title / cwd / window name).
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "tmux-title-only", "seq": 1,
		"set": map[string]any{"notifyTitleOnly": true},
	}), http.StatusOK, "enable notifyTitleOnly")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      paneWithThread,
		Workspace: "frontend",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	if len(got) != 1 {
		t.Fatalf("expected 1 title-only note, got %d", len(got))
	}
	if got[0].Title != "Needs your attention: Codex" || got[0].TitleZh != "需要你处理：Codex" ||
		strings.Contains(got[0].Title, "Fix login race") || strings.Contains(got[0].Title, "frontend") ||
		strings.Contains(got[0].Body, "npm test") {
		t.Fatalf("tmux title-only notification leaked content: %+v", got[0])
	}
}
