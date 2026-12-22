package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

func TestClaudeAuthInfoOfStatus(t *testing.T) {
	raw := []byte(`{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","email":"dev@example.com","subscriptionType":"max","rateLimitTier":"default_claude_max_20x"}`)
	plan, email := claudeAuthInfoOfStatus(raw)
	if plan != "Claude Max 20x" || email != "dev@example.com" {
		t.Fatalf("got plan=%q email=%q", plan, email)
	}
	// API key sign-in must yield empty plan and email.
	plan, email = claudeAuthInfoOfStatus([]byte(`{"loggedIn":true,"authMethod":"api_key","email":"dev@example.com","subscriptionType":"max"}`))
	if plan != "" || email != "" {
		t.Fatalf("api_key should be ignored, got plan=%q email=%q", plan, email)
	}
}

func TestSubscriptionsOverviewReadOnlyDedupAndCooldown(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")

	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	var refreshCalls atomic.Int32
	h.srv.subscriptionRefreshFn = func(ctx context.Context, ownerID int64, provider, accountKey string) (quotaInfo, string, error) {
		refreshCalls.Add(1)
		return quotaInfo{
			Known:     true,
			UpdatedAt: time.Now().Unix(),
			Plan:      "Claude Max 20x",
			FiveHour:  &quotaWindow{Used: 55, ResetsAt: time.Now().Add(2 * time.Hour).Unix()},
			Weekly:    &quotaWindow{Used: 77, ResetsAt: time.Now().Add(37 * time.Hour).Unix()},
		}, "alice@example.com", nil
	}

	now := time.Now().Unix()
	// Record the same Claude account from two different hosts: must deduplicate to 1 item.
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "claude", "uuid-claude-1", "alice@example.com", 101, "gpu-1", quotaInfo{
		Known:     true,
		UpdatedAt: now - 600,
		Plan:      "Claude Max 20x",
		FiveHour:  &quotaWindow{Used: 20, ResetsAt: now + 3600},
		Weekly:    &quotaWindow{Used: 40, ResetsAt: now + 86400},
	})
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "claude", "uuid-claude-1", "", 102, "gpu-2", quotaInfo{
		Known:     true,
		UpdatedAt: now - 120,
		Plan:      "Claude Max 20x",
		FiveHour:  &quotaWindow{Used: 33, ResetsAt: now + 3600},
		Weekly:    &quotaWindow{Used: 48, ResetsAt: now + 86400},
	})
	// Record a Codex snapshot, an OpenCode snapshot, and a legacy Agy snapshot.
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "codex", "host:101", "", 101, "gpu-1", quotaInfo{
		Known:     true,
		UpdatedAt: now - 3600,
		Plan:      "ChatGPT Pro",
		FiveHour:  &quotaWindow{Used: 15, ResetsAt: now + 7200},
		Weekly:    &quotaWindow{Used: 62, ResetsAt: now + 172800},
	})
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "opencode", "ws:oc1", "", 102, "gpu-2", quotaInfo{
		Known:     true,
		UpdatedAt: now - 2*86400, // stale (>1 day)
		Plan:      "OpenCode Go",
		FiveHour:  &quotaWindow{Used: 10, ResetsAt: now - 100},
	})
	// Record an Antigravity snapshot updated 5 minutes ago (within its 15-minute cooldown).
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "agy", "host:102", "", 102, "gpu-2", quotaInfo{
		Known:     true,
		UpdatedAt: now - 300,
		Plan:      "Google AI Ultra",
		Groups: []quotaGroup{
			{Name: "Gemini Models", FiveHour: &quotaWindow{Used: 10, ResetsAt: now + 3600}},
		},
	})

	// 1. GET /api/subscriptions returns cached snapshots (including agy) and triggers zero refresh calls.
	r := alice.do("GET", "/api/subscriptions", nil)
	mustStatus(t, r, http.StatusOK, "list subscriptions")
	if refreshCalls.Load() != 0 {
		t.Fatalf("opening subscriptions page must not call provider refresh, got %d calls", refreshCalls.Load())
	}
	var listResp subscriptionsListResponse
	if err := json.Unmarshal(r.Body, &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 4 {
		t.Fatalf("expected 4 deduplicated items (claude, codex, opencode, agy), got %d: %+v", len(listResp.Items), listResp.Items)
	}
	var agyItem *subscriptionItem
	for i := range listResp.Items {
		if listResp.Items[i].Provider == "agy" {
			agyItem = &listResp.Items[i]
		}
	}
	if agyItem == nil || len(agyItem.Quota.Groups) != 1 || agyItem.NextRefreshAt <= now {
		t.Fatalf("expected agy snapshot with 15-min next_refresh_at in future, got %+v", agyItem)
	}
	if listResp.CooldownSeconds != 300 {
		t.Fatalf("expected cooldown_seconds=300, got %d", listResp.CooldownSeconds)
	}
	var claudeItem, codexItem *subscriptionItem
	for i := range listResp.Items {
		switch listResp.Items[i].Provider {
		case "claude":
			claudeItem = &listResp.Items[i]
		case "codex":
			codexItem = &listResp.Items[i]
		}
	}
	if claudeItem == nil || len(claudeItem.Hosts) != 2 || claudeItem.HostName != "gpu-2" || claudeItem.AccountLabel != "alice@example.com" {
		t.Fatalf("unexpected deduplicated claude item: %+v", claudeItem)
	}
	if codexItem == nil || codexItem.CanRefresh || codexItem.RefreshReason != "passive_only" {
		t.Fatalf("codex should be passive_only: %+v", codexItem)
	}

	// 2. Cross-user isolation: bob sees empty list and gets 404 refreshing alice's account.
	rb := bob.do("GET", "/api/subscriptions", nil)
	mustStatus(t, rb, http.StatusOK, "bob list subscriptions")
	var bobList subscriptionsListResponse
	if err := json.Unmarshal(rb.Body, &bobList); err != nil {
		t.Fatal(err)
	}
	if len(bobList.Items) != 0 {
		t.Fatalf("bob should see 0 subscriptions, got %d", len(bobList.Items))
	}
	rbRef := bob.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "claude",
		"account_key": "uuid-claude-1",
	})
	mustStatus(t, rbRef, http.StatusNotFound, "bob cannot refresh alice's subscription")
	if refreshCalls.Load() != 0 {
		t.Fatalf("unauthorized refresh must not run, got %d calls", refreshCalls.Load())
	}

	// 3. Codex manual refresh is rejected cleanly.
	rCodex := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "codex",
		"account_key": "host:101",
	})
	mustStatus(t, rCodex, http.StatusBadRequest, "codex refresh unsupported")

	// 4. First manual refresh for claude succeeds, updates snapshot, and writes audit entry.
	r1 := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "claude",
		"account_key": "uuid-claude-1",
	})
	mustStatus(t, r1, http.StatusOK, "first manual refresh")
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected 1 refresh call, got %d", refreshCalls.Load())
	}
	var refResp subscriptionRefreshResponse
	if err := json.Unmarshal(r1.Body, &refResp); err != nil {
		t.Fatal(err)
	}
	if refResp.Item.Quota.Weekly == nil || refResp.Item.Quota.Weekly.Used != 77 {
		t.Fatalf("expected updated weekly quota 77, got %+v", refResp.Item.Quota)
	}
	if refResp.Item.NextRefreshAt <= time.Now().Unix() {
		t.Fatalf("expected future next_refresh_at, got %d", refResp.Item.NextRefreshAt)
	}

	// Verify audit entry recorded.
	entries, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, e := range entries {
		if e.Action == "subscription.refresh" && e.Username == "alice" {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf("expected subscription.refresh audit entry")
	}

	// 5. Immediate second manual refresh for Claude within 5-minute cooldown returns
	// 200 OK with unchanged=true (never 429) and invokes 0 additional refresh calls.
	r2 := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "claude",
		"account_key": "uuid-claude-1",
	})
	mustStatus(t, r2, http.StatusOK, "second Claude refresh within 5 min returns unchanged")
	if refreshCalls.Load() != 1 {
		t.Fatalf("cooldown Claude request must not invoke refresh, got %d calls", refreshCalls.Load())
	}
	var refResp2 subscriptionRefreshResponse
	if err := json.Unmarshal(r2.Body, &refResp2); err != nil {
		t.Fatal(err)
	}
	if !refResp2.Unchanged {
		t.Fatalf("expected unchanged=true for Claude within 5m cooldown, got %+v", refResp2)
	}
	if refResp2.Item.NextRefreshAt <= time.Now().Unix() {
		t.Fatalf("expected future next_refresh_at on cooldown unchanged response, got %d", refResp2.Item.NextRefreshAt)
	}

	// 6. Fresh Antigravity snapshot (5 min old < 15 min) is rejected with 429 rate_limited;
	// stale Antigravity snapshot (> 15 min old) refreshes once and then enforces 15-min cooldown.
	rAgyBlocked := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "agy",
		"account_key": "host:102",
	})
	mustStatus(t, rAgyBlocked, http.StatusTooManyRequests, "fresh agy refresh blocked within 15 min")
	if refreshCalls.Load() != 1 {
		t.Fatalf("fresh agy refresh must not invoke provider refresh, got %d calls", refreshCalls.Load())
	}
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "agy", "host:103", "", 103, "gpu-3", quotaInfo{
		Known:     true,
		UpdatedAt: now - 1000, // > 15 minutes old
		Plan:      "Google AI Pro",
		Groups: []quotaGroup{
			{Name: "Gemini Models", FiveHour: &quotaWindow{Used: 20, ResetsAt: now + 3600}},
		},
	})
	rAgyOk := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "agy",
		"account_key": "host:103",
	})
	mustStatus(t, rAgyOk, http.StatusOK, "stale agy refresh allowed")
	if refreshCalls.Load() != 2 {
		t.Fatalf("expected 2 total refresh calls after stale agy refresh, got %d", refreshCalls.Load())
	}
	rAgyRepeat := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "agy",
		"account_key": "host:103",
	})
	mustStatus(t, rAgyRepeat, http.StatusTooManyRequests, "repeat agy refresh blocked for 15 min")
	jAgy := rAgyRepeat.json()
	agyExtra, _ := jAgy["extra"].(map[string]any)
	if retryAfter, _ := agyExtra["retry_after"].(float64); retryAfter <= 800 || retryAfter > 900 {
		t.Fatalf("expected agy 15-min retry_after in (800, 900], got %+v", agyExtra)
	}
	r3 := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": "ws:oc1",
	})
	mustStatus(t, r3, http.StatusOK, "different account refresh allowed")
	if refreshCalls.Load() != 3 {
		t.Fatalf("expected 3 total refresh calls, got %d", refreshCalls.Load())
	}

	// 7. Without test hook and with no active session on host, refresh returns 409 host_offline.
	h.srv.subscriptionRefreshFn = nil
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "claude", "uuid-offline", "", 999, "offline-host", quotaInfo{
		Known:     true,
		UpdatedAt: now - 300,
		FiveHour:  &quotaWindow{Used: 10, ResetsAt: now + 3600},
	})
	rOff := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "claude",
		"account_key": "uuid-offline",
	})
	mustStatus(t, rOff, http.StatusConflict, "offline host refresh rejected")
}

func TestRefreshSubscriptionAccountChangedOnHost(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	resetFuture := now.Add(3 * time.Hour).UTC().Format(time.RFC3339)

	var (
		mu              sync.Mutex
		curClaudeConfig string
		curAuthStatus   string
		usageRefreshHit atomic.Int32
	)
	setHostAccount := func(uuid, email string, weeklyUsed float64, fetchedAt time.Time) {
		mu.Lock()
		defer mu.Unlock()
		curClaudeConfig = fmt.Sprintf(
			`{"oauthAccount":{"accountUuid":%q},"cachedUsageUtilization":{"fetchedAtMs":%d,"accountUuid":%q,"utilization":{"seven_day":{"utilization":%.1f,"resets_at":%q}}}}`,
			uuid, fetchedAt.UnixMilli(), uuid, weeklyUsed, resetFuture,
		)
		curAuthStatus = fmt.Sprintf(
			`{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","email":%q,"subscriptionType":"max","rateLimitTier":"default_claude_max_20x"}`,
			email,
		)
	}
	// Host is currently logged in as account B (changed from historical account A).
	setHostAccount("uuid-account-b", "b@example.com", 60, now.Add(-1*time.Minute))

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case strings.Contains(cmd, "cachedUsageUtilization"):
			return func(ch ssh.Channel) {
				mu.Lock()
				out := curClaudeConfig
				mu.Unlock()
				ch.Write([]byte(out + "\n"))
				ch.CloseWrite()
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		case strings.Contains(cmd, "claude auth status"):
			return func(ch ssh.Channel) {
				mu.Lock()
				out := curAuthStatus
				mu.Unlock()
				ch.Write([]byte(out + "\n"))
				ch.CloseWrite()
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		case strings.Contains(cmd, "claude -p /usage"):
			usageRefreshHit.Add(1)
			return func(ch ssh.Channel) {
				ch.CloseWrite()
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		return nil
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "gpu-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")

	// Seed historical snapshot for account A on this host.
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "claude", "uuid-account-a", "a@example.com", hostID, "gpu-box", quotaInfo{
		Known:     true,
		UpdatedAt: now.Add(-30 * time.Minute).Unix(),
		Plan:      "Claude Pro",
		Weekly:    &quotaWindow{Used: 25, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})

	// 1. Refreshing A while host is signed in as B returns 409 account_changed.
	r := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "claude",
		"account_key": "uuid-account-a",
	})
	mustStatus(t, r, http.StatusConflict, "refresh A when host has B")
	if r.code() != "account_changed" {
		t.Fatalf("expected error=account_changed, got %s", r.Body)
	}
	if usageRefreshHit.Load() != 0 {
		t.Fatalf("must not invoke claude -p /usage when host is signed in as a different account, got %d hits", usageRefreshHit.Load())
	}

	// 2. Account A was NOT overwritten and its cooldown was rolled back (last_refresh_at == 0).
	snA, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "claude", "uuid-account-a")
	if err != nil {
		t.Fatal(err)
	}
	if snA.LastRefreshAt != 0 {
		t.Fatalf("expected account A cooldown rolled back to 0, got %d", snA.LastRefreshAt)
	}
	var qA quotaInfo
	_ = json.Unmarshal(snA.QuotaJSON, &qA)
	if qA.Weekly == nil || qA.Weekly.Used != 25 {
		t.Fatalf("account A quota should remain 25, got %+v", qA)
	}

	// 3. Account B's reading WAS passively recorded.
	snB, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "claude", "uuid-account-b")
	if err != nil {
		t.Fatalf("expected account B to be passively persisted: %v", err)
	}
	var qB quotaInfo
	_ = json.Unmarshal(snB.QuotaJSON, &qB)
	if qB.Weekly == nil || qB.Weekly.Used != 60 || snB.AccountLabel != "b@example.com" {
		t.Fatalf("unexpected account B snapshot: sn=%+v q=%+v", snB, qB)
	}

	// 4. Once the host switches back to account A, refreshing A succeeds immediately (cooldown not consumed).
	setHostAccount("uuid-account-a", "a@example.com", 35, now.Add(-1*time.Minute))
	r2 := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "claude",
		"account_key": "uuid-account-a",
	})
	mustStatus(t, r2, http.StatusOK, "refresh A after host switches back")
	var refResp subscriptionRefreshResponse
	if err := json.Unmarshal(r2.Body, &refResp); err != nil {
		t.Fatal(err)
	}
	if refResp.Item.Quota.Weekly == nil || refResp.Item.Quota.Weekly.Used != 35 {
		t.Fatalf("expected account A updated to 35, got %+v", refResp.Item.Quota)
	}
}

func TestSubscriptionsDevinOpenCodeAndClaudeScopedFlows(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	var (
		mu            sync.Mutex
		curWSID       = "wrk_alpha"
		curWSName     = "SECRET-WORKSPACE-NAME"
		curWeeklyPct  = 36.0
		curExitStatus = byte(0)
		opencodeCalls atomic.Int32
	)
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "experimental.usage.limits") {
			opencodeCalls.Add(1)
			return func(ch ssh.Channel) {
				mu.Lock()
				wsID, wsName, weeklyPct, exitCode := curWSID, curWSName, curWeeklyPct, curExitStatus
				mu.Unlock()
				if exitCode != 0 {
					ch.CloseWrite()
					ch.SendRequest("exit-status", false, []byte{0, 0, 0, exitCode})
					return
				}
				wsJSON := fmt.Sprintf(`{"id":%q,"name":%q}`, wsID, wsName)
				if wsID == "" {
					wsJSON = fmt.Sprintf(`{"name":%q}`, wsName)
				}
				out := fmt.Sprintf(
					`{"location":{"directory":"/home/alice"},"data":{"workspace":%s,"go":{"rolling":{"percent":10,"limited":false,"resetsAt":%d},"weekly":{"percent":%.1f,"limited":false,"resetsAt":%d},"monthly":{"percent":38,"limited":false,"resetsAt":%d}},"budgets":[]}}`,
					wsJSON,
					now.Add(2*time.Hour).UnixMilli(),
					weeklyPct,
					now.Add(24*time.Hour).UnixMilli(),
					now.Add(15*24*time.Hour).UnixMilli(),
				)
				ch.Write([]byte(out + "\n"))
				ch.CloseWrite()
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		return nil
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "oc-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	// 1. Seed a Devin snapshot, an unfetched OpenCode host placeholder, and a Claude snapshot with weekly_scoped.
	cap50 := 50.0
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "claude", "uuid-scoped-1", "alice@example.com", hostID, "oc-box", quotaInfo{
		Known:     true,
		UpdatedAt: now.Unix(),
		Plan:      "Claude Max 20x",
		Weekly:    &quotaWindow{Used: 84, ResetsAt: now.Add(24 * time.Hour).Unix()},
		WeeklyScoped: []quotaScopedLimit{
			{Name: "Fable", Used: 0, ResetsAt: now.Add(24 * time.Hour).Unix(), IsActive: false, AllowancePctOfWeekly: &cap50},
		},
	})
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "devin", "user-devin-1", "alice@example.com", hostID, "oc-box", quotaInfo{
		Known:     true,
		UpdatedAt: now.Unix(),
		Plan:      "Devin Max",
		Weekly:    &quotaWindow{Used: 100, ResetsAt: now.Add(18 * time.Hour).Unix()},
	})
	ocPlaceholder := fmt.Sprintf("host:%d", hostID)
	if err := h.store.EnsureSubscriptionHost(context.Background(), aliceUser.ID, "opencode", ocPlaceholder, hostID, "oc-box"); err != nil {
		t.Fatal(err)
	}

	// 2. While host has no running session, opening /api/subscriptions makes ZERO SSH/CLI calls
	//    and classifies Devin and OpenCode as host_offline (can_refresh=false).
	rList := alice.do("GET", "/api/subscriptions", nil)
	mustStatus(t, rList, http.StatusOK, "list subscriptions")
	if opencodeCalls.Load() != 0 {
		t.Fatalf("GET /api/subscriptions on offline host must not invoke opencode CLI, got %d calls", opencodeCalls.Load())
	}
	var listResp subscriptionsListResponse
	if err := json.Unmarshal(rList.Body, &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(listResp.Items))
	}
	byProvider := map[string]subscriptionItem{}
	for _, it := range listResp.Items {
		byProvider[it.Provider] = it
	}
	if cl := byProvider["claude"]; len(cl.Quota.WeeklyScoped) != 1 || cl.Quota.WeeklyScoped[0].Name != "Fable" || cl.Quota.WeeklyScoped[0].AllowancePctOfWeekly == nil || *cl.Quota.WeeklyScoped[0].AllowancePctOfWeekly != 50 {
		t.Fatalf("claude weekly_scoped lost in round-trip: %+v", cl.Quota)
	}
	if dv := byProvider["devin"]; dv.CanRefresh || dv.RefreshReason != "host_offline" || dv.Plan != "Devin Max" || dv.AccountLabel != "" {
		t.Fatalf("devin offline classification mismatch: %+v", dv)
	}
	if oc := byProvider["opencode"]; oc.CanRefresh || oc.RefreshReason != "host_offline" || oc.UpdatedAt != 0 || oc.Quota.Known {
		t.Fatalf("opencode offline placeholder classification mismatch: %+v", oc)
	}

	// 3. Manual refresh on Devin while host is offline returns 409 host_offline.
	rDevinRef := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "devin",
		"account_key": "user-devin-1",
	})
	mustStatus(t, rDevinRef, http.StatusConflict, "devin offline refresh returns 409")

	// Open a running session on oc-box for the subsequent OpenCode manual refresh checks.
	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")

	// 4. Fix 2 [P1] & Fix2 Item 5 [P1]: When OpenCode service is not running (exit 75),
	//    Refresh returns 409 opencode_not_running AND keeps the host-level + card cooldown claimed
	//    so repeated attempts cannot bypass rate limits. Fails on 0f4911c.
	mu.Lock()
	curExitStatus = opencodeNotRunningExitCode
	mu.Unlock()
	callsBeforeNotRun := opencodeCalls.Load()
	rNotRun := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": ocPlaceholder,
	})
	mustStatus(t, rNotRun, http.StatusConflict, "opencode not running")
	if rNotRun.code() != "opencode_not_running" {
		t.Fatalf("expected error=opencode_not_running, got %s", rNotRun.Body)
	}
	if opencodeCalls.Load() != callsBeforeNotRun+1 {
		t.Fatalf("expected 1 call, got %d", opencodeCalls.Load()-callsBeforeNotRun)
	}
	// Immediate retry on placeholder MUST be rate-limited BEFORE any SSH call.
	rNotRunRetry := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": ocPlaceholder,
	})
	mustStatus(t, rNotRunRetry, http.StatusTooManyRequests, "rejected placeholder refresh must keep cooldown")
	if opencodeCalls.Load() != callsBeforeNotRun+1 {
		t.Fatalf("rate-limited placeholder retry must not run CLI again")
	}

	// Open a second host (host2) to test exit 76 (missing timeout -> opencode_unsupported).
	rHost2 := alice.do("POST", "/api/hosts", map[string]any{
		"name": "oc-box-2", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost2, http.StatusCreated, "create host2")
	host2ID := int64(rHost2.json()["id"].(float64))
	rSess2 := alice.do("POST", "/api/sessions", map[string]any{"host_id": host2ID})
	mustStatus(t, rSess2, http.StatusCreated, "open session2")
	ocPlaceholder2 := fmt.Sprintf("host:%d", host2ID)
	if err := h.store.EnsureSubscriptionHost(context.Background(), aliceUser.ID, "opencode", ocPlaceholder2, host2ID, "oc-box-2"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	curExitStatus = opencodeUnsupportedExitCode
	mu.Unlock()
	rUnsup := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": ocPlaceholder2,
	})
	mustStatus(t, rUnsup, http.StatusConflict, "opencode unsupported when host lacks timeout")
	if rUnsup.code() != "opencode_unsupported" {
		t.Fatalf("expected error=opencode_unsupported, got %s", rUnsup.Body)
	}

	// Open a third host (host3) for missing workspace.id check.
	rHost3 := alice.do("POST", "/api/hosts", map[string]any{
		"name": "oc-box-3", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost3, http.StatusCreated, "create host3")
	host3ID := int64(rHost3.json()["id"].(float64))
	rSess3 := alice.do("POST", "/api/sessions", map[string]any{"host_id": host3ID})
	mustStatus(t, rSess3, http.StatusCreated, "open session3")
	ocPlaceholder3 := fmt.Sprintf("host:%d", host3ID)
	if err := h.store.EnsureSubscriptionHost(context.Background(), aliceUser.ID, "opencode", ocPlaceholder3, host3ID, "oc-box-3"); err != nil {
		t.Fatal(err)
	}

	// 5. Fix 3 [P1]: When OpenCode returns output without workspace.id, nothing is stored.
	mu.Lock()
	curExitStatus = 0
	curWSID = ""
	mu.Unlock()
	rNoWS := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": ocPlaceholder3,
	})
	mustStatus(t, rNoWS, http.StatusBadGateway, "opencode missing workspace id fails")
	snapsAfterNoWS, _ := h.store.ListSubscriptionSnapshots(context.Background(), aliceUser.ID)
	for _, sn := range snapsAfterNoWS {
		if sn.Provider == "opencode" && strings.HasPrefix(sn.AccountKey, "ws:") {
			t.Fatalf("must not store opencode snapshot without workspace.id, found %+v", sn)
		}
	}

	// 6. Fix 3 & Fix 5 [P1]: Valid Refresh on host4 promotes host placeholder to ws:<sha256[:16]>,
	//    drops workspace.name, labels card with host name ("oc-box-4"), and enforces per-workspace + host cooldown.
	rHost4 := alice.do("POST", "/api/hosts", map[string]any{
		"name": "oc-box-4", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost4, http.StatusCreated, "create host4")
	host4ID := int64(rHost4.json()["id"].(float64))
	rSess4 := alice.do("POST", "/api/sessions", map[string]any{"host_id": host4ID})
	mustStatus(t, rSess4, http.StatusCreated, "open session4")
	ocPlaceholder4 := fmt.Sprintf("host:%d", host4ID)
	if err := h.store.EnsureSubscriptionHost(context.Background(), aliceUser.ID, "opencode", ocPlaceholder4, host4ID, "oc-box-4"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	curWSID = "wrk_alpha"
	curWSName = "SECRET-WORKSPACE-NAME"
	curWeeklyPct = 36
	mu.Unlock()

	rOC := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": ocPlaceholder4,
	})
	mustStatus(t, rOC, http.StatusOK, "opencode manual refresh")
	if strings.Contains(string(rOC.Body), "SECRET-WORKSPACE-NAME") || strings.Contains(string(rOC.Body), "wrk_alpha") {
		t.Fatalf("workspace name/raw id must not appear in response: %s", rOC.Body)
	}
	var refResp subscriptionRefreshResponse
	if err := json.Unmarshal(rOC.Body, &refResp); err != nil {
		t.Fatal(err)
	}
	wantAlphaKey := opencodeWorkspaceKey("wrk_alpha")
	if refResp.Item.AccountKey != wantAlphaKey || refResp.Item.AccountLabel != "oc-box-4" || refResp.Item.Plan != "OpenCode Go" {
		t.Fatalf("unexpected promoted opencode item: %+v (want key=%q label=oc-box-4)", refResp.Item, wantAlphaKey)
	}
	if refResp.Item.Quota.FiveHour == nil || refResp.Item.Quota.FiveHour.Used != 10 ||
		refResp.Item.Quota.Weekly == nil || refResp.Item.Quota.Weekly.Used != 36 ||
		refResp.Item.Quota.Monthly == nil || refResp.Item.Quota.Monthly.Used != 38 {
		t.Fatalf("unexpected opencode windows: %+v", refResp.Item.Quota)
	}
	// Placeholder must be removed after promotion.
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "opencode", ocPlaceholder4); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected host placeholder to be deleted after promotion, got err=%v", err)
	}

	// Immediate second refresh on ws:<alpha> hits 5-min cooldown without running CLI.
	callsBefore := opencodeCalls.Load()
	rOC2 := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": wantAlphaKey,
	})
	mustStatus(t, rOC2, http.StatusTooManyRequests, "opencode per-workspace cooldown enforced")
	if opencodeCalls.Load() != callsBefore {
		t.Fatalf("rate-limited opencode refresh must not run CLI again")
	}

	// 7. Fix2 Item 5 [P1]: Host5 has ws:<gamma> with no active cooldown, switched to ws:<delta>.
	//    First refresh on ws:<gamma> returns 409 account_changed, preserves ws:<gamma>, saves ws:<delta>,
	//    and MUST NOT release either the per-workspace or host-level cooldown: immediate retry on
	//    ws:<gamma>, ws:<delta>, or another card on host5 is blocked with 429 BEFORE any SSH call.
	//    Fails on 0f4911c.
	rHost5 := alice.do("POST", "/api/hosts", map[string]any{
		"name": "oc-box-5", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost5, http.StatusCreated, "create host5")
	host5ID := int64(rHost5.json()["id"].(float64))
	rSess5 := alice.do("POST", "/api/sessions", map[string]any{"host_id": host5ID})
	mustStatus(t, rSess5, http.StatusCreated, "open session5")

	wantGammaKey := opencodeWorkspaceKey("wrk_gamma")
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "opencode", wantGammaKey, "oc-box-5", host5ID, "oc-box-5", quotaInfo{
		Known:     true,
		UpdatedAt: now.Add(-10 * time.Minute).Unix(),
		Plan:      "OpenCode Go",
		Weekly:    &quotaWindow{Used: 22, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})
	mu.Lock()
	curWSID = "wrk_delta"
	curWSName = "OTHER-SECRET-WS"
	curWeeklyPct = 77
	mu.Unlock()

	callsBeforeSwitch := opencodeCalls.Load()
	rSwitch := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": wantGammaKey,
	})
	mustStatus(t, rSwitch, http.StatusConflict, "workspace switch returns account_changed")
	if rSwitch.code() != "account_changed" {
		t.Fatalf("expected error=account_changed, got %s", rSwitch.Body)
	}
	if opencodeCalls.Load() != callsBeforeSwitch+1 {
		t.Fatalf("expected exactly 1 CLI call on switch, got %d", opencodeCalls.Load()-callsBeforeSwitch)
	}
	// Workspace gamma must remain untouched at 22% AND its cooldown must NOT have been rolled back.
	snGammaAfter, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "opencode", wantGammaKey)
	if err != nil {
		t.Fatal(err)
	}
	if snGammaAfter.LastRefreshAt == 0 {
		t.Fatalf("opencode workspace cooldown must NOT be released on account_changed")
	}
	var qGamma quotaInfo
	_ = json.Unmarshal(snGammaAfter.QuotaJSON, &qGamma)
	if qGamma.Weekly == nil || qGamma.Weekly.Used != 22 {
		t.Fatalf("workspace gamma was overwritten! got %+v", qGamma)
	}
	// Workspace delta must be saved under its own key ws:<delta> with host label.
	wantDeltaKey := opencodeWorkspaceKey("wrk_delta")
	snDelta, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "opencode", wantDeltaKey)
	if err != nil {
		t.Fatalf("expected workspace delta saved under %q: %v", wantDeltaKey, err)
	}
	if snDelta.AccountLabel != "oc-box-5" || snDelta.LastRefreshAt == 0 {
		t.Fatalf("unexpected workspace delta metadata: %+v", snDelta)
	}
	var qDelta quotaInfo
	_ = json.Unmarshal(snDelta.QuotaJSON, &qDelta)
	if qDelta.Weekly == nil || qDelta.Weekly.Used != 77 {
		t.Fatalf("unexpected workspace delta quota: %+v", qDelta)
	}

	// Immediate repeated refresh on gamma MUST return 429 rate_limited without running CLI.
	rSwitchRetry := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": wantGammaKey,
	})
	mustStatus(t, rSwitchRetry, http.StatusTooManyRequests, "repeated refresh on gamma after account_changed must be rate limited")
	if opencodeCalls.Load() != callsBeforeSwitch+1 {
		t.Fatalf("repeated refresh after account_changed bypassed cooldown! calls=%d", opencodeCalls.Load()-callsBeforeSwitch)
	}

	// Even if a fresh un-cooled workspace card (ws:<epsilon>) points at host5, host-level cooldown
	// MUST block it with 429 BEFORE any remote call.
	wantEpsilonKey := opencodeWorkspaceKey("wrk_epsilon")
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "opencode", wantEpsilonKey, "oc-box-5", host5ID, "oc-box-5", quotaInfo{
		Known:     true,
		UpdatedAt: now.Add(-10 * time.Minute).Unix(),
		Plan:      "OpenCode Go",
		Weekly:    &quotaWindow{Used: 5, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})
	rHostBlocked := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": wantEpsilonKey,
	})
	mustStatus(t, rHostBlocked, http.StatusTooManyRequests, "host-level cooldown must block another workspace card on same host")
	if opencodeCalls.Load() != callsBeforeSwitch+1 {
		t.Fatalf("host-level cooldown did not prevent SSH call! calls=%d", opencodeCalls.Load()-callsBeforeSwitch)
	}
}

func TestAgyQuotaOnDemandNoBackgroundAndHostMarker(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	var clockMu sync.Mutex
	curTime := time.Now().Truncate(time.Second)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}
	h.srv.agyQuota.nowFn = clock
	h.store.SetClock(clock)

	// Prepare a real temporary $HOME on the simulated host with fake `agy` binary
	// and ~/.gemini/antigravity-cli so agyQuotaCommand runs its real shell logic
	// including the ~/.cache/corral/agy-usage-asked host marker file.
	hostHome := t.TempDir()
	binDir := filepath.Join(hostHome, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(hostHome, ".gemini", "antigravity-cli"), 0o700); err != nil {
		t.Fatal(err)
	}
	usageLog := filepath.Join(hostHome, "agy-invocations.log")
	usageCount := func() int {
		b, _ := os.ReadFile(usageLog)
		n := 0
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if strings.HasPrefix(line, "usage ") || line == "usage" || strings.Contains(line, "/usage") {
				n++
			}
		}
		return n
	}

	reset5h := curTime.Add(4 * time.Hour).UTC().Format(time.RFC3339)
	resetWk := curTime.Add(96 * time.Hour).UTC().Format(time.RFC3339)
	fakeAgy := filepath.Join(binDir, "agy")
	fakeScript := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1" = "usage" ] || [ "$2" = "/usage" ]; then
  printf '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.8,"reset_time":%q},{"id":"g-wk","window":"weekly","remaining_fraction":0.6,"reset_time":%q}]}]}}}\n'
elif [ "$2" = "/credits" ]; then
  printf '{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":12000,"plan_name":"Google AI Ultra"}}}\n'
fi
`, usageLog, reset5h, resetWk)
	if err := os.WriteFile(fakeAgy, []byte(fakeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	var execHits atomic.Int32
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "agy-usage-asked") {
			execHits.Add(1)
			return func(ch ssh.Channel) {
				c := exec.Command("sh", "-c", cmd)
				c.Env = []string{"HOME=" + hostHome, "PATH=/usr/bin:/bin"}
				out, runErr := c.Output()
				var exitCode uint32
				if runErr != nil {
					var ee *exec.ExitError
					if errors.As(runErr, &ee) {
						exitCode = uint32(ee.ExitCode())
					} else {
						exitCode = 1
					}
				}
				if len(out) > 0 {
					_, _ = ch.Write(out)
				}
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{
					byte(exitCode >> 24), byte(exitCode >> 16), byte(exitCode >> 8), byte(exitCode),
				})
			}
		}
		return nil
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "agy-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create agy host")
	hostID := int64(rHost.json()["id"].(float64))

	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sessID := rSess.json()["id"].(string)

	// Register an active agy pane on the open session (simulating an open agy pane).
	h.srv.herdrSocks.setServer(sessID, "srv-agy", aliceUser.ID, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{{ID: "p1", Agent: "agy"}}}, clock()
	}, nil)
	h.srv.agyPanes.Store(sessID+"\x00p1", true)

	const convoSID = "11111111-1111-4111-8111-111111111111"

	// 1. Nobody viewing the popover or Subscriptions page: even with an agy pane open
	//    and hours passing (plus cached-only status-bar reads), agy -p runs 0 times.
	for i := 0; i < 36; i++ {
		advance(5 * time.Minute)
		rc := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+convoSID+"&agent=agy&cached=1", nil)
		mustStatus(t, rc, http.StatusOK, "cached-only status bar read")
		var q quotaInfo
		if err := json.Unmarshal(rc.Body, &q); err != nil {
			t.Fatal(err)
		}
		if q.Known {
			t.Fatalf("expected unknown before any viewer opens popover, got %+v", q)
		}
	}
	if usageCount() != 0 || execHits.Load() != 0 {
		t.Fatalf("with no viewer for 3 hours, agy -p must run 0 times (usage=%d exec=%d)", usageCount(), execHits.Load())
	}

	// 2. First viewer opens the conversation quota popover -> runs agy -p exactly once.
	r1 := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+convoSID+"&agent=agy", nil)
	mustStatus(t, r1, http.StatusOK, "first popover view")
	var q1 quotaInfo
	if err := json.Unmarshal(r1.Body, &q1); err != nil {
		t.Fatal(err)
	}
	if !q1.Known || q1.Plan != "Google AI Ultra" || len(q1.Groups) != 1 || q1.UpdatedAt != clock().Unix() {
		t.Fatalf("unexpected first popover quota: %+v", q1)
	}
	if usageCount() != 1 {
		t.Fatalf("first view must run agy -p once, got %d", usageCount())
	}

	// 3. Within 15 minutes (+5 min): popover, Subscriptions open, and manual Refresh
	//    must NOT run agy -p again.
	advance(5 * time.Minute)
	r2 := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+convoSID+"&agent=agy", nil)
	mustStatus(t, r2, http.StatusOK, "second popover view within 15m")
	if usageCount() != 1 {
		t.Fatalf("popover view within 15m must use cache, got %d runs", usageCount())
	}

	rSub := alice.do("GET", "/api/subscriptions", nil)
	mustStatus(t, rSub, http.StatusOK, "subscriptions list within 15m")
	var listResp subscriptionsListResponse
	if err := json.Unmarshal(rSub.Body, &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 1 || listResp.Items[0].Provider != "agy" || listResp.Items[0].NextRefreshAt <= clock().Unix() {
		t.Fatalf("expected 1 agy subscription item with future next_refresh_at, got %+v", listResp.Items)
	}
	if usageCount() != 1 {
		t.Fatalf("opening subscriptions within 15m must use cache, got %d runs", usageCount())
	}

	rMan := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "agy",
		"account_key": fmt.Sprintf("host:%d", hostID),
	})
	mustStatus(t, rMan, http.StatusTooManyRequests, "manual refresh within 15m blocked")
	if usageCount() != 1 {
		t.Fatalf("manual refresh within 15m must not run agy -p, got %d runs", usageCount())
	}

	// 4. Simulate gateway restart (clear in-memory cache/throttle AND remove SQLite row
	//    as if another gateway with fresh state connected within 15 min): on-host marker
	//    ~/.cache/corral/agy-usage-asked must prevent agy -p from running.
	h.srv.agyQuota.reset()
	_ = h.store.DeleteSubscriptionSnapshot(context.Background(), aliceUser.ID, "agy", fmt.Sprintf("host:%d", hostID))
	rRestart := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+convoSID+"&agent=agy", nil)
	mustStatus(t, rRestart, http.StatusOK, "post-restart popover view blocked by host marker")
	if usageCount() != 1 {
		t.Fatalf("host marker must block agy -p after gateway memory reset within 15m, got %d runs", usageCount())
	}

	// 5. Advance past 15 minutes (both clock and host marker mtime): opening Subscriptions
	//    returns immediately with refreshing=true, triggers the 2nd agy -p in the background,
	//    and once complete returns the fresh item and blocks immediate manual Refresh for 15 min.
	advance(16 * time.Minute)
	markerPath := filepath.Join(hostHome, ".cache", "corral", "agy-usage-asked")
	oldMtime := time.Now().Add(-agyQuotaEvery - time.Minute)
	if err := os.Chtimes(markerPath, oldMtime, oldMtime); err != nil {
		t.Fatal(err)
	}
	rSubAfter := alice.do("GET", "/api/subscriptions", nil)
	mustStatus(t, rSubAfter, http.StatusOK, "subscriptions list after 15m")
	var listAfter subscriptionsListResponse
	if err := json.Unmarshal(rSubAfter.Body, &listAfter); err != nil {
		t.Fatal(err)
	}
	if !listAfter.Refreshing {
		t.Fatalf("expected refreshing=true when stale/missing agy host starts background fetch, got %+v", listAfter)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rPoll := alice.do("GET", "/api/subscriptions", nil)
		mustStatus(t, rPoll, http.StatusOK, "poll subscriptions list")
		listAfter = subscriptionsListResponse{}
		if err := json.Unmarshal(rPoll.Body, &listAfter); err != nil {
			t.Fatal(err)
		}
		if !listAfter.Refreshing && len(listAfter.Items) == 1 && listAfter.Items[0].Quota.Known {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if listAfter.Refreshing || len(listAfter.Items) != 1 || listAfter.Items[0].Provider != "agy" || !listAfter.Items[0].Quota.Known {
		t.Fatalf("expected refreshed agy item with refreshing=false after 15m, got %+v", listAfter)
	}
	if usageCount() != 2 {
		t.Fatalf("expected 2nd agy -p run after >15m, got %d", usageCount())
	}
	rManAfter := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "agy",
		"account_key": fmt.Sprintf("host:%d", hostID),
	})
	mustStatus(t, rManAfter, http.StatusTooManyRequests, "manual refresh immediately after subscriptions refresh blocked for 15m")
	if usageCount() != 2 {
		t.Fatalf("manual refresh right after subscriptions refresh must not run agy -p, got %d", usageCount())
	}
}

func TestSubscriptionsListDoesNotBlockOnSlowAgyRefresh(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Truncate(time.Second)
	h.srv.agyQuota.nowFn = func() time.Time { return now }
	h.store.SetClock(func() time.Time { return now })

	gate := make(chan struct{})
	started := make(chan struct{}, 4)
	var fetchCalls atomic.Int32
	reset5h := now.Add(4 * time.Hour).UTC().Format(time.RFC3339)

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "agy-usage-asked") {
			fetchCalls.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			return func(ch ssh.Channel) {
				<-gate
				out := fmt.Sprintf(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.88,"reset_time":%q}]}]}}}`+"\n"+`{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":100,"plan_name":"Google AI Ultra"}}}`+"\n", reset5h)
				_, _ = ch.Write([]byte(out))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		return nil
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "slow-agy-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create slow agy host")
	hostID := int64(rHost.json()["id"].(float64))

	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")

	// Seed a stale (>15 min) Antigravity snapshot so opening Subscriptions triggers background refresh.
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "agy", fmt.Sprintf("host:%d", hostID), "", hostID, "slow-agy-box", quotaInfo{
		Known:     true,
		UpdatedAt: now.Add(-30 * time.Minute).Unix(),
		Plan:      "Google AI Pro",
		Groups:    []quotaGroup{{Name: "Gemini Models", FiveHour: &quotaWindow{Used: 50, ResetsAt: now.Add(time.Hour).Unix()}}},
	})

	// 1. First GET must return immediately (< 1s) with stale snapshot and refreshing=true.
	t0 := time.Now()
	r1 := alice.do("GET", "/api/subscriptions", nil)
	elapsed1 := time.Since(t0)
	mustStatus(t, r1, http.StatusOK, "first non-blocking GET")
	if elapsed1 >= time.Second {
		t.Fatalf("GET /api/subscriptions blocked for %v; must return immediately without waiting for agy", elapsed1)
	}
	var resp1 subscriptionsListResponse
	if err := json.Unmarshal(r1.Body, &resp1); err != nil {
		t.Fatal(err)
	}
	if !resp1.Refreshing || len(resp1.Items) != 1 || !resp1.Items[0].Refreshing {
		t.Fatalf("expected refreshing=true on response and agy item, got %+v", resp1)
	}
	if resp1.Items[0].Quota.Groups[0].FiveHour.Used != 50 {
		t.Fatalf("expected cached snapshot (50%%) immediately, got %+v", resp1.Items[0].Quota)
	}

	// Wait until the background SSH command has actually started.
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("background agy fetch did not start")
	}

	// 2. Repeated GETs while still in flight must also return immediately, keep refreshing=true,
	//    and NEVER start a second agy fetch.
	for i := 0; i < 3; i++ {
		tRep := time.Now()
		rRep := alice.do("GET", "/api/subscriptions", nil)
		mustStatus(t, rRep, http.StatusOK, "repeated poll GET")
		if time.Since(tRep) >= time.Second {
			t.Fatalf("repeated GET blocked for %v", time.Since(tRep))
		}
		var rep subscriptionsListResponse
		if err := json.Unmarshal(rRep.Body, &rep); err != nil {
			t.Fatal(err)
		}
		if !rep.Refreshing || len(rep.Items) != 1 || !rep.Items[0].Refreshing {
			t.Fatalf("expected refreshing=true during in-flight fetch, got %+v", rep)
		}
	}
	if fetchCalls.Load() != 1 {
		t.Fatalf("repeated GETs must not trigger a second fetch, got %d calls", fetchCalls.Load())
	}

	// 3. Unblock slow fetch; once completed, GET returns the fresh quota with refreshing=false.
	close(gate)
	deadline := time.Now().Add(3 * time.Second)
	var finalResp subscriptionsListResponse
	for time.Now().Before(deadline) {
		rDone := alice.do("GET", "/api/subscriptions", nil)
		mustStatus(t, rDone, http.StatusOK, "post-completion GET")
		finalResp = subscriptionsListResponse{}
		if err := json.Unmarshal(rDone.Body, &finalResp); err != nil {
			t.Fatal(err)
		}
		if !finalResp.Refreshing && len(finalResp.Items) == 1 && !finalResp.Items[0].Refreshing {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalResp.Refreshing || len(finalResp.Items) != 1 || finalResp.Items[0].Refreshing {
		t.Fatalf("expected refreshing=false after completion, got %+v", finalResp)
	}
	if finalResp.Items[0].Plan != "Google AI Ultra" || finalResp.Items[0].Quota.Groups[0].FiveHour.Used != 12 {
		t.Fatalf("expected refreshed quota (Google AI Ultra, 12%%), got %+v", finalResp.Items[0])
	}
	if fetchCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 total fetch call, got %d", fetchCalls.Load())
	}
}

func TestAgyQuotaFailureRemovesHostMarker(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	var clockMu sync.Mutex
	curTime := time.Now().Truncate(time.Second)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}
	h.srv.agyQuota.nowFn = clock
	h.store.SetClock(clock)

	hostHome := t.TempDir()
	binDir := filepath.Join(hostHome, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(hostHome, ".gemini", "antigravity-cli"), 0o700); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(hostHome, ".cache", "corral", "agy-usage-asked")
	usageLog := filepath.Join(hostHome, "agy-calls.log")
	usageCount := func() int {
		b, _ := os.ReadFile(usageLog)
		n := 0
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if strings.HasPrefix(line, "usage ") || line == "usage" || strings.Contains(line, "/usage") {
				n++
			}
		}
		return n
	}
	fakeAgy := filepath.Join(binDir, "agy")

	// Start with a hanging fake agy so fetch times out at fetchLimit.
	if err := os.WriteFile(fakeAgy, []byte(fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nexec sleep 10\n", usageLog)), 0o755); err != nil {
		t.Fatal(err)
	}
	h.srv.agyQuota.fetchLimit = 250 * time.Millisecond

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "agy-usage-asked") {
			return func(ch ssh.Channel) {
				c := exec.Command("sh", "-c", cmd)
				c.Env = []string{"HOME=" + hostHome, "PATH=/usr/bin:/bin"}
				out, runErr := c.Output()
				var exitCode uint32
				if runErr != nil {
					var ee *exec.ExitError
					if errors.As(runErr, &ee) {
						exitCode = uint32(ee.ExitCode())
					} else {
						exitCode = 1
					}
				}
				if len(out) > 0 {
					_, _ = ch.Write(out)
				}
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{
					byte(exitCode >> 24), byte(exitCode >> 16), byte(exitCode >> 8), byte(exitCode),
				})
			}
		}
		return nil
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "timeout-agy-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sessID := rSess.json()["id"].(string)

	const convoSID = "22222222-2222-4222-8222-222222222222"

	// 1. Timeout during popover fetch -> fails with 502 AND removes the host marker.
	rFail := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+convoSID+"&agent=agy", nil)
	mustStatus(t, rFail, http.StatusBadGateway, "timed-out fetch returns 502")
	if usageCount() != 1 {
		t.Fatalf("expected 1 agy /usage call on timeout, got %d", usageCount())
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("host marker must be removed after timeout")
	}

	// 2. Within 15 minutes after failure on the same gateway: even though host marker was removed
	//    and fake agy is now healthy, repeated popover requests MUST NOT run agy and still return 502.
	h.srv.agyQuota.fetchLimit = 5 * time.Second
	reset5h := clock().Add(4 * time.Hour).UTC().Format(time.RFC3339)
	okScript := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nif [ \"$1\" = \"usage\" ] || [ \"$2\" = \"/usage\" ]; then\n  printf '{\"status\":\"SUCCESS\",\"command\":{\"name\":\"usage\",\"data\":{\"groups\":[{\"name\":\"Gemini Models\",\"buckets\":[{\"id\":\"g-5h\",\"window\":\"5h\",\"remaining_fraction\":0.9,\"reset_time\":%q}]}]}}}\\n'\nfi\n", usageLog, reset5h)
	if err := os.WriteFile(fakeAgy, []byte(okScript), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, step := range []time.Duration{time.Minute, 5 * time.Minute, 8 * time.Minute} {
		advance(step) // total +14m < 15m
		rWithin := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+convoSID+"&agent=agy", nil)
		mustStatus(t, rWithin, http.StatusBadGateway, "failed popover within 15m stays 502 when no cached quota")
		if usageCount() != 1 {
			t.Fatalf("failed attempt must still enforce 15-min gateway limit; got %d calls", usageCount())
		}
	}

	// 3. Advance clock past 15 minutes -> malformed JSON parse failure runs once, removes host marker,
	//    and consecutive failure is AGAIN limited to 15 minutes on the popover path.
	advance(2 * time.Minute) // total +16m > 15m
	parseFailScript := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nif [ \"$1\" = \"usage\" ] || [ \"$2\" = \"/usage\" ]; then printf '{\"groups\":[broken\\n'; fi\n", usageLog)
	if err := os.WriteFile(fakeAgy, []byte(parseFailScript), 0o755); err != nil {
		t.Fatal(err)
	}
	rParseFail := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+convoSID+"&agent=agy", nil)
	mustStatus(t, rParseFail, http.StatusBadGateway, "parse failure returns 502")
	if usageCount() != 2 {
		t.Fatalf("expected 2nd agy call after >15m, got %d", usageCount())
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("host marker must be removed after parse failure")
	}
	advance(5 * time.Minute)
	rConsecFail := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+convoSID+"&agent=agy", nil)
	mustStatus(t, rConsecFail, http.StatusBadGateway, "consecutive failure within 15m stays 502")
	if usageCount() != 2 {
		t.Fatalf("consecutive popover failure within 15m must not re-run agy, got %d calls", usageCount())
	}

	// 4. Advance clock past 15 minutes with healthy agy -> executes once and succeeds, writing marker + SQLite snapshot.
	advance(11 * time.Minute) // total +16m since 2nd call
	if err := os.WriteFile(fakeAgy, []byte(okScript), 0o755); err != nil {
		t.Fatal(err)
	}
	rOk := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+convoSID+"&agent=agy", nil)
	mustStatus(t, rOk, http.StatusOK, "request after >15m succeeds")
	var qOk quotaInfo
	if err := json.Unmarshal(rOk.Body, &qOk); err != nil {
		t.Fatal(err)
	}
	if !qOk.Known || qOk.ReadFailed || len(qOk.Groups) != 1 {
		t.Fatalf("expected valid quota after recovery, got %+v", qOk)
	}
	if usageCount() != 3 {
		t.Fatalf("expected 3rd agy call after >15m, got %d", usageCount())
	}
	if _, err := os.Stat(markerPath); err != nil {
		t.Fatalf("host marker should be present after successful fetch: %v", err)
	}

	// 5. After >15m when a prior known quota exists in cache/SQLite, a failing popover fetch
	//    returns 200 with the last known quota + read_failed=true, and stays 15-min limited.
	advance(16 * time.Minute)
	oldMtime := time.Now().Add(-agyQuotaEvery - time.Minute)
	if err := os.Chtimes(markerPath, oldMtime, oldMtime); err != nil {
		t.Fatal(err)
	}
	exitFailScript := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nexit 1\n", usageLog)
	if err := os.WriteFile(fakeAgy, []byte(exitFailScript), 0o755); err != nil {
		t.Fatal(err)
	}
	rFailCached := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+convoSID+"&agent=agy", nil)
	mustStatus(t, rFailCached, http.StatusOK, "failing fetch with prior known quota serves cached with read_failed")
	var qCachedFail quotaInfo
	if err := json.Unmarshal(rFailCached.Body, &qCachedFail); err != nil {
		t.Fatal(err)
	}
	if !qCachedFail.Known || !qCachedFail.ReadFailed || len(qCachedFail.Groups) != 1 {
		t.Fatalf("expected cached quota with read_failed=true, got %+v", qCachedFail)
	}
	if usageCount() != 4 {
		t.Fatalf("expected 4th agy call, got %d", usageCount())
	}
	advance(5 * time.Minute)
	rFailCached2 := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+convoSID+"&agent=agy", nil)
	mustStatus(t, rFailCached2, http.StatusOK, "within 15m still serves cached with read_failed")
	var qCachedFail2 quotaInfo
	if err := json.Unmarshal(rFailCached2.Body, &qCachedFail2); err != nil {
		t.Fatal(err)
	}
	if !qCachedFail2.Known || !qCachedFail2.ReadFailed {
		t.Fatalf("expected cached quota with read_failed=true during failure window, got %+v", qCachedFail2)
	}
	if usageCount() != 4 {
		t.Fatalf("must not re-run agy within 15m of failed cached read, got %d", usageCount())
	}

	// 6. Subscriptions GET path: consecutive failures are ALSO capped at once per 15 minutes
	//    and polling stops (refreshing=false) as soon as the failed background fetch finishes.
	advance(11 * time.Minute) // total +16m since 4th call
	rSub1 := alice.do("GET", "/api/subscriptions", nil)
	mustStatus(t, rSub1, http.StatusOK, "subscriptions GET triggers failed bg fetch")
	deadline := time.Now().Add(3 * time.Second)
	var subResp subscriptionsListResponse
	for time.Now().Before(deadline) {
		rPoll := alice.do("GET", "/api/subscriptions", nil)
		mustStatus(t, rPoll, http.StatusOK, "subscriptions poll after failure")
		subResp = subscriptionsListResponse{}
		if err := json.Unmarshal(rPoll.Body, &subResp); err != nil {
			t.Fatal(err)
		}
		if !subResp.Refreshing && usageCount() >= 5 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if subResp.Refreshing || usageCount() != 5 {
		t.Fatalf("expected 5th agy call and refreshing=false after bg failure, got refreshing=%v calls=%d", subResp.Refreshing, usageCount())
	}
	// Repeated GET /api/subscriptions across 14 minutes must NOT re-trigger agy (stays at 5).
	for _, step := range []time.Duration{time.Minute, 5 * time.Minute, 8 * time.Minute} {
		advance(step)
		rSubWithin := alice.do("GET", "/api/subscriptions", nil)
		mustStatus(t, rSubWithin, http.StatusOK, "subscriptions GET within 15m of failure")
		var withinResp subscriptionsListResponse
		if err := json.Unmarshal(rSubWithin.Body, &withinResp); err != nil {
			t.Fatal(err)
		}
		if withinResp.Refreshing {
			t.Fatalf("subscriptions GET within 15m of failure must not start refreshing")
		}
		if usageCount() != 5 {
			t.Fatalf("subscriptions GET within 15m of failure must not re-run agy, got %d calls", usageCount())
		}
	}
	// After >15 minutes, GET /api/subscriptions triggers once more (6th call) and stops again.
	advance(2 * time.Minute) // total +16m since 5th call
	rSub2 := alice.do("GET", "/api/subscriptions", nil)
	mustStatus(t, rSub2, http.StatusOK, "subscriptions GET after >15m retries once")
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rPoll := alice.do("GET", "/api/subscriptions", nil)
		mustStatus(t, rPoll, http.StatusOK, "subscriptions poll after 2nd failure")
		subResp = subscriptionsListResponse{}
		if err := json.Unmarshal(rPoll.Body, &subResp); err != nil {
			t.Fatal(err)
		}
		if !subResp.Refreshing && usageCount() >= 6 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if subResp.Refreshing || usageCount() != 6 {
		t.Fatalf("expected 6th agy call after >15m and refreshing=false, got refreshing=%v calls=%d", subResp.Refreshing, usageCount())
	}
}

func TestSubscriptionsViewAutoRefreshOpenCodeAndDevin(t *testing.T) {
	type tc struct {
		name              string
		provider          string
		snapshotAge       time.Duration // negative => unfetched host placeholder (updated_at=0)
		hostOnline        bool
		preCooldown       string // "", "sqlite_account", "sqlite_host", "devin_passive"
		remoteAccountDiff bool
		remoteExitCode    byte
		slowGate          bool
		wantRefreshing    bool
		wantCalls         int32
		wantFinalWeekly   float64
		wantRefreshError  string
		wantPromotedToWS  bool
		wantSecondAccount bool
	}

	cases := []tc{
		{
			name:            "opencode_stale_online_refreshes",
			provider:        "opencode",
			snapshotAge:     20 * time.Minute,
			hostOnline:      true,
			wantRefreshing:  true,
			wantCalls:       1,
			wantFinalWeekly: 64,
		},
		{
			name:             "opencode_unfetched_online_refreshes_and_promotes",
			provider:         "opencode",
			snapshotAge:      -1,
			hostOnline:       true,
			wantRefreshing:   true,
			wantCalls:        1,
			wantFinalWeekly:  64,
			wantPromotedToWS: true,
		},
		{
			name:            "opencode_fresh_online_skips",
			provider:        "opencode",
			snapshotAge:     5 * time.Minute,
			hostOnline:      true,
			wantRefreshing:  false,
			wantCalls:       0,
			wantFinalWeekly: 20,
		},
		{
			name:            "opencode_stale_offline_skips",
			provider:        "opencode",
			snapshotAge:     2 * time.Hour,
			hostOnline:      false,
			wantRefreshing:  false,
			wantCalls:       0,
			wantFinalWeekly: 20,
		},
		{
			name:            "opencode_stale_online_account_cooldown_skips",
			provider:        "opencode",
			snapshotAge:     2 * time.Hour,
			hostOnline:      true,
			preCooldown:     "sqlite_account",
			wantRefreshing:  false,
			wantCalls:       0,
			wantFinalWeekly: 20,
		},
		{
			name:            "opencode_stale_online_host_cooldown_skips",
			provider:        "opencode",
			snapshotAge:     2 * time.Hour,
			hostOnline:      true,
			preCooldown:     "sqlite_host",
			wantRefreshing:  false,
			wantCalls:       0,
			wantFinalWeekly: 20,
		},
		{
			name:            "opencode_stale_online_singleflight",
			provider:        "opencode",
			snapshotAge:     30 * time.Minute,
			hostOnline:      true,
			slowGate:        true,
			wantRefreshing:  true,
			wantCalls:       1,
			wantFinalWeekly: 64,
		},
		{
			name:              "opencode_stale_online_account_changed",
			provider:          "opencode",
			snapshotAge:       30 * time.Minute,
			hostOnline:        true,
			remoteAccountDiff: true,
			wantRefreshing:    true,
			wantCalls:         1,
			wantFinalWeekly:   20,
			wantRefreshError:  "account_changed",
			wantSecondAccount: true,
		},
		{
			name:             "opencode_stale_online_not_running_records_item_error",
			provider:         "opencode",
			snapshotAge:      30 * time.Minute,
			hostOnline:       true,
			remoteExitCode:   opencodeNotRunningExitCode,
			wantRefreshing:   true,
			wantCalls:        1,
			wantFinalWeekly:  20,
			wantRefreshError: "opencode_not_running",
		},
		{
			name:            "devin_stale_online_rereads_cache",
			provider:        "devin",
			snapshotAge:     48 * time.Hour,
			hostOnline:      true,
			wantRefreshing:  true,
			wantCalls:       1,
			wantFinalWeekly: 75,
		},
		{
			name:            "devin_fresh_online_outside_5m_rereads_cache",
			provider:        "devin",
			snapshotAge:     6 * time.Minute,
			hostOnline:      true,
			wantRefreshing:  true,
			wantCalls:       1,
			wantFinalWeekly: 75,
		},
		{
			name:            "devin_stale_offline_skips",
			provider:        "devin",
			snapshotAge:     48 * time.Hour,
			hostOnline:      false,
			wantRefreshing:  false,
			wantCalls:       0,
			wantFinalWeekly: 10,
		},
		{
			name:            "devin_online_host_cooldown_skips",
			provider:        "devin",
			snapshotAge:     48 * time.Hour,
			hostOnline:      true,
			preCooldown:     "sqlite_host",
			wantRefreshing:  false,
			wantCalls:       0,
			wantFinalWeekly: 10,
		},
		{
			name:            "devin_online_passive_5m_throttle_skips",
			provider:        "devin",
			snapshotAge:     48 * time.Hour,
			hostOnline:      true,
			preCooldown:     "devin_passive",
			wantRefreshing:  false,
			wantCalls:       0,
			wantFinalWeekly: 10,
		},
		{
			name:            "devin_online_singleflight",
			provider:        "devin",
			snapshotAge:     48 * time.Hour,
			hostOnline:      true,
			slowGate:        true,
			wantRefreshing:  true,
			wantCalls:       1,
			wantFinalWeekly: 75,
		},
		{
			name:              "devin_online_account_changed",
			provider:          "devin",
			snapshotAge:       48 * time.Hour,
			hostOnline:        true,
			remoteAccountDiff: true,
			wantRefreshing:    true,
			wantCalls:         1,
			wantFinalWeekly:   10,
			wantRefreshError:  "account_changed",
			wantSecondAccount: true,
		},
		{
			name:            "codex_stale_online_remains_passive",
			provider:        "codex",
			snapshotAge:     48 * time.Hour,
			hostOnline:      true,
			wantRefreshing:  false,
			wantCalls:       0,
			wantFinalWeekly: 30,
		},
	}

	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	h.srv.agyQuota.nowFn = func() time.Time { return now }
	h.store.SetClock(func() time.Time { return now })

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var calls atomic.Int32
			gate := make(chan struct{})
			var closeGateOnce sync.Once
			closeGate := func() { closeGateOnce.Do(func() { close(gate) }) }
			started := make(chan struct{}, 4)

			srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
			srv.HandleExec(func(cmd string) func(ssh.Channel) {
				switch {
				case strings.Contains(cmd, "experimental.usage.limits"):
					calls.Add(1)
					select {
					case started <- struct{}{}:
					default:
					}
					return func(ch ssh.Channel) {
						if c.wantRefreshing {
							<-gate
						}
						if c.remoteExitCode != 0 {
							_ = ch.CloseWrite()
							_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, c.remoteExitCode})
							return
						}
						wsID := "wrk_main"
						if c.remoteAccountDiff {
							wsID = "wrk_other"
						}
						out := fmt.Sprintf(
							`{"data":{"workspace":{"id":%q,"name":"ignored"},"go":{"weekly":{"percent":64,"limited":false,"resetsAt":%d}}}}`,
							wsID, now.Add(48*time.Hour).UnixMilli(),
						)
						_, _ = ch.Write([]byte(out + "\n"))
						_ = ch.CloseWrite()
						_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					}
				case strings.Contains(cmd, "user_status"):
					calls.Add(1)
					select {
					case started <- struct{}{}:
					default:
					}
					return func(ch ssh.Channel) {
						if c.wantRefreshing {
							<-gate
						}
						userID := "user-devin-main"
						if c.remoteAccountDiff {
							userID = "user-devin-other"
						}
						out := fmt.Sprintf(
							`{"fetched_at":%d,"user_id":%q,"teams_tier":17,"is_devin":true,"hide_daily_quota":true,"has_weekly_remaining":true,"weekly_remaining_percent":25,"weekly_reset_at":%d}`,
							now.Unix(), userID, now.Add(72*time.Hour).Unix(),
						)
						_, _ = ch.Write([]byte(out + "\n"))
						_ = ch.CloseWrite()
						_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					}
				}
				return nil
			})

			rHost := alice.do("POST", "/api/hosts", map[string]any{
				"name": "box-1", "address": "127.0.0.1", "port": srv.Addr.Port,
				"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
			})
			mustStatus(t, rHost, http.StatusCreated, "create host")
			hostID := int64(rHost.json()["id"].(float64))

			var sessID string
			if c.hostOnline {
				rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
				mustStatus(t, rSess, http.StatusCreated, "open session")
				sessID = rSess.json()["id"].(string)
			}

			t.Cleanup(func() {
				closeGate()
				// Drain any in-flight background refreshes before closing the session/host.
				hostKey := fmt.Sprintf("%d\x00%d", aliceUser.ID, hostID)
				h.srv.opencodeRefresh.mu.Lock()
				ocFl := h.srv.opencodeRefresh.flight[hostKey]
				h.srv.opencodeRefresh.mu.Unlock()
				if ocFl != nil {
					<-ocFl.done
				}
				h.srv.devinQuota.mu.Lock()
				dvFl := h.srv.devinQuota.flight[hostKey]
				h.srv.devinQuota.mu.Unlock()
				if dvFl != nil {
					<-dvFl.done
				}
				if sessID != "" {
					_ = alice.do("DELETE", "/api/sessions/"+sessID, nil)
					deadline := time.Now().Add(5 * time.Second)
					for len(h.terms.List(aliceUser.ID)) > 0 && time.Now().Before(deadline) {
						time.Sleep(10 * time.Millisecond)
					}
				}
				snaps, _ := h.store.ListSubscriptionSnapshots(context.Background(), aliceUser.ID)
				for _, sn := range snaps {
					_ = h.store.DeleteSubscriptionSnapshot(context.Background(), aliceUser.ID, sn.Provider, sn.AccountKey)
				}
				_ = alice.do("DELETE", fmt.Sprintf("/api/hosts/%d", hostID), nil)
				h.srv.devinQuota.mu.Lock()
				clear(h.srv.devinQuota.last)
				h.srv.devinQuota.mu.Unlock()
				h.srv.subRefreshErrors.mu.Lock()
				clear(h.srv.subRefreshErrors.entries)
				h.srv.subRefreshErrors.mu.Unlock()
			})

			var seededKey string
			switch c.provider {
			case "opencode":
				if c.snapshotAge < 0 {
					seededKey = fmt.Sprintf("host:%d", hostID)
					if err := h.store.EnsureSubscriptionHost(context.Background(), aliceUser.ID, "opencode", seededKey, hostID, "box-1"); err != nil {
						t.Fatal(err)
					}
				} else {
					seededKey = opencodeWorkspaceKey("wrk_main")
					h.srv.recordSubscriptionSnapshot(aliceUser.ID, "opencode", seededKey, "box-1", hostID, "box-1", quotaInfo{
						Known:     true,
						UpdatedAt: now.Add(-c.snapshotAge).Unix(),
						Plan:      "OpenCode Go",
						Weekly:    &quotaWindow{Used: 20, ResetsAt: now.Add(24 * time.Hour).Unix()},
					})
				}
			case "devin":
				seededKey = "user-devin-main"
				h.srv.recordSubscriptionSnapshot(aliceUser.ID, "devin", seededKey, "", hostID, "box-1", quotaInfo{
					Known:     true,
					UpdatedAt: now.Add(-c.snapshotAge).Unix(),
					Plan:      "Devin Max",
					Weekly:    &quotaWindow{Used: 10, ResetsAt: now.Add(24 * time.Hour).Unix()},
				})
			case "codex":
				seededKey = fmt.Sprintf("host:%d", hostID)
				h.srv.recordSubscriptionSnapshot(aliceUser.ID, "codex", seededKey, "", hostID, "box-1", quotaInfo{
					Known:     true,
					UpdatedAt: now.Add(-c.snapshotAge).Unix(),
					Plan:      "ChatGPT Pro",
					Weekly:    &quotaWindow{Used: 30, ResetsAt: now.Add(24 * time.Hour).Unix()},
				})
			}

			switch c.preCooldown {
			case "sqlite_account":
				if ok, _, _, err := h.store.TryClaimSubscriptionRefresh(context.Background(), aliceUser.ID, c.provider, seededKey, 300); err != nil || !ok {
					t.Fatalf("seed account cooldown failed: ok=%v err=%v", ok, err)
				}
			case "sqlite_host":
				if ok, _, _, err := h.store.TryClaimSubscriptionHostRefresh(context.Background(), aliceUser.ID, hostID, c.provider, 300); err != nil || !ok {
					t.Fatalf("seed host cooldown failed: ok=%v err=%v", ok, err)
				}
			case "devin_passive":
				h.srv.devinQuota.mu.Lock()
				h.srv.devinQuota.last = map[string]time.Time{
					fmt.Sprintf("%d\x00%d", aliceUser.ID, hostID): now.Add(-1 * time.Minute),
				}
				h.srv.devinQuota.mu.Unlock()
			}

			// For refreshing cases, gate remains closed across r1 so returning from
			// GET /api/subscriptions deterministically proves it does not block on SSH.
			r1 := alice.do("GET", "/api/subscriptions", nil)
			mustStatus(t, r1, http.StatusOK, "GET /api/subscriptions")
			var resp1 subscriptionsListResponse
			if err := json.Unmarshal(r1.Body, &resp1); err != nil {
				t.Fatal(err)
			}
			if resp1.Refreshing != c.wantRefreshing {
				t.Fatalf("initial refreshing=%v, want %v (resp=%+v)", resp1.Refreshing, c.wantRefreshing, resp1)
			}
			if c.wantRefreshing {
				if len(resp1.Items) != 1 || !resp1.Items[0].Refreshing {
					t.Fatalf("expected item refreshing=true, got %+v", resp1.Items)
				}
			}

			if c.slowGate {
				select {
				case <-started:
				case <-time.After(10 * time.Second):
					t.Fatal("background fetch did not start")
				}
				for i := 0; i < 3; i++ {
					rRep := alice.do("GET", "/api/subscriptions", nil)
					mustStatus(t, rRep, http.StatusOK, "repeated GET during in-flight")
					var rep subscriptionsListResponse
					_ = json.Unmarshal(rRep.Body, &rep)
					if !rep.Refreshing || len(rep.Items) != 1 || !rep.Items[0].Refreshing {
						t.Fatalf("expected refreshing=true while in flight, got %+v", rep)
					}
				}
				if calls.Load() != 1 {
					t.Fatalf("singleflight broken: expected 1 SSH call while in flight, got %d", calls.Load())
				}
			}
			closeGate()

			var finalResp subscriptionsListResponse
			if c.wantRefreshing {
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					rPoll := alice.do("GET", "/api/subscriptions", nil)
					mustStatus(t, rPoll, http.StatusOK, "poll GET /api/subscriptions")
					finalResp = subscriptionsListResponse{}
					_ = json.Unmarshal(rPoll.Body, &finalResp)
					if !finalResp.Refreshing {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if finalResp.Refreshing {
					t.Fatalf("expected refreshing=false after completion, got %+v", finalResp)
				}
			} else {
				time.Sleep(40 * time.Millisecond)
				finalResp = resp1
			}

			if calls.Load() != c.wantCalls {
				t.Fatalf("calls=%d, want %d", calls.Load(), c.wantCalls)
			}

			wantKey := seededKey
			if c.wantPromotedToWS {
				wantKey = opencodeWorkspaceKey("wrk_main")
			}
			var targetItem *subscriptionItem
			for i := range finalResp.Items {
				if finalResp.Items[i].Provider == c.provider && finalResp.Items[i].AccountKey == wantKey {
					targetItem = &finalResp.Items[i]
				}
			}
			if targetItem == nil {
				t.Fatalf("expected item %s/%s in final list, got %+v", c.provider, wantKey, finalResp.Items)
			}
			if targetItem.Quota.Weekly == nil || targetItem.Quota.Weekly.Used != c.wantFinalWeekly {
				t.Fatalf("final weekly=%+v, want %.1f", targetItem.Quota.Weekly, c.wantFinalWeekly)
			}
			if targetItem.RefreshError != c.wantRefreshError {
				t.Fatalf("refresh_error=%q, want %q", targetItem.RefreshError, c.wantRefreshError)
			}
			if c.wantSecondAccount {
				if len(finalResp.Items) != 2 {
					t.Fatalf("expected switched account persisted separately (2 items), got %d: %+v", len(finalResp.Items), finalResp.Items)
				}
			}
		})
	}
}

func TestDevinManualRefreshEndpoint(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	var clockMu sync.Mutex
	curTime := time.Now().Truncate(time.Second)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}
	h.srv.agyQuota.nowFn = clock
	h.store.SetClock(clock)

	var (
		mu             sync.Mutex
		curFetchedAt   = curTime.Add(-48 * time.Hour).Unix()
		curUserID      = "user-devin-1"
		curWeeklyRem   = 100 // 0% used
		curEmpty       = false
		devinReadCalls atomic.Int32
	)
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "user_status") {
			devinReadCalls.Add(1)
			return func(ch ssh.Channel) {
				mu.Lock()
				fetchedAt, uid, rem, empty := curFetchedAt, curUserID, curWeeklyRem, curEmpty
				mu.Unlock()
				out := "{}"
				if !empty {
					out = fmt.Sprintf(
						`{"fetched_at":%d,"user_id":%q,"teams_tier":17,"is_devin":true,"hide_daily_quota":true,"has_weekly_remaining":true,"weekly_remaining_percent":%d,"weekly_reset_at":%d}`,
						fetchedAt, uid, rem, clock().Add(24*time.Hour).Unix(),
					)
				}
				_, _ = ch.Write([]byte(out + "\n"))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		return nil
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "devin-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	// Seed a stale Devin snapshot (matching curFetchedAt).
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "devin", "user-devin-1", "", hostID, "devin-box", quotaInfo{
		Known:     true,
		UpdatedAt: curFetchedAt,
		Plan:      "Devin Max",
		Weekly:    &quotaWindow{Used: 0, ResetsAt: curTime.Add(24 * time.Hour).Unix()},
	})

	// 1. Offline host returns 409 host_offline with 0 SSH calls.
	rOff := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "devin",
		"account_key": "user-devin-1",
	})
	mustStatus(t, rOff, http.StatusConflict, "offline devin refresh")
	if rOff.code() != "host_offline" || devinReadCalls.Load() != 0 {
		t.Fatalf("expected host_offline and 0 calls, got %s calls=%d", rOff.Body, devinReadCalls.Load())
	}

	// Open session on devin-box.
	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")

	// 2. First manual refresh when cache file has NOT changed -> 200 OK with unchanged=true.
	rUnchanged := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "devin",
		"account_key": "user-devin-1",
	})
	mustStatus(t, rUnchanged, http.StatusOK, "devin refresh unchanged cache")
	var respUnch subscriptionRefreshResponse
	if err := json.Unmarshal(rUnchanged.Body, &respUnch); err != nil {
		t.Fatal(err)
	}
	if !respUnch.Unchanged || respUnch.Item.UpdatedAt != curFetchedAt || respUnch.Item.NextRefreshAt <= clock().Unix() {
		t.Fatalf("expected unchanged=true with preserved updated_at and 5m next_refresh_at, got %+v", respUnch)
	}
	if devinReadCalls.Load() != 1 {
		t.Fatalf("expected 1 cache read, got %d", devinReadCalls.Load())
	}

	// 3. Immediate repeat within 5 minutes -> 429 rate_limited, 0 additional reads.
	rLimited := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "devin",
		"account_key": "user-devin-1",
	})
	mustStatus(t, rLimited, http.StatusTooManyRequests, "devin 5m rate limit enforced")
	if rLimited.code() != "rate_limited" || devinReadCalls.Load() != 1 {
		t.Fatalf("expected rate_limited with 1 total read, got %s calls=%d", rLimited.Body, devinReadCalls.Load())
	}

	// 4. Advance > 5 minutes and update the cache file -> 200 OK with unchanged=false and updated quota.
	advance(6 * time.Minute)
	newFetchedAt := clock().Add(-30 * time.Second).Unix()
	mu.Lock()
	curFetchedAt = newFetchedAt
	curWeeklyRem = 40 // 60% used
	mu.Unlock()
	rUpdated := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "devin",
		"account_key": "user-devin-1",
	})
	mustStatus(t, rUpdated, http.StatusOK, "devin refresh updated cache")
	var respUpd subscriptionRefreshResponse
	if err := json.Unmarshal(rUpdated.Body, &respUpd); err != nil {
		t.Fatal(err)
	}
	if respUpd.Unchanged || respUpd.Item.UpdatedAt != newFetchedAt || respUpd.Item.Quota.Weekly == nil || respUpd.Item.Quota.Weekly.Used != 60 {
		t.Fatalf("expected updated devin quota (60%%, unchanged=false), got %+v", respUpd)
	}
	if devinReadCalls.Load() != 2 {
		t.Fatalf("expected 2 cache reads, got %d", devinReadCalls.Load())
	}

	// 5. Advance > 5 minutes, trigger passive read via readDevinQuotaPassive -> shares 5m limit with manual refresh.
	advance(6 * time.Minute)
	sess := h.srv.findRunningSessionForHosts(aliceUser.ID, hostID, nil)
	if sess == nil {
		t.Fatal("expected running session")
	}
	h.srv.readDevinQuotaPassive(sess)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && devinReadCalls.Load() < 3 {
		time.Sleep(15 * time.Millisecond)
	}
	if devinReadCalls.Load() != 3 {
		t.Fatalf("expected passive read to run (3rd call), got %d", devinReadCalls.Load())
	}
	rAfterPassive := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "devin",
		"account_key": "user-devin-1",
	})
	mustStatus(t, rAfterPassive, http.StatusTooManyRequests, "manual refresh shares 5m limit with passive read")
	if devinReadCalls.Load() != 3 {
		t.Fatalf("rate-limited refresh after passive read must not run SSH, calls=%d", devinReadCalls.Load())
	}

	// 6. Advance > 5 minutes with missing/empty cache -> 200 OK with unchanged=true.
	advance(6 * time.Minute)
	mu.Lock()
	curEmpty = true
	mu.Unlock()
	rEmpty := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "devin",
		"account_key": "user-devin-1",
	})
	mustStatus(t, rEmpty, http.StatusOK, "devin empty cache returns unchanged")
	var respEmpty subscriptionRefreshResponse
	_ = json.Unmarshal(rEmpty.Body, &respEmpty)
	if !respEmpty.Unchanged || respEmpty.Item.UpdatedAt != newFetchedAt {
		t.Fatalf("expected unchanged=true preserving prior snapshot, got %+v", respEmpty)
	}

	// 7. Advance > 5 minutes with switched Devin user_id -> 409 account_changed, preserves original, saves new, keeps cooldown.
	advance(6 * time.Minute)
	mu.Lock()
	curEmpty = false
	curUserID = "user-devin-2"
	curFetchedAt = clock().Unix()
	curWeeklyRem = 80 // 20% used
	mu.Unlock()
	rSwitched := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "devin",
		"account_key": "user-devin-1",
	})
	mustStatus(t, rSwitched, http.StatusConflict, "devin account changed")
	if rSwitched.code() != "account_changed" {
		t.Fatalf("expected account_changed, got %s", rSwitched.Body)
	}
	sn2, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "devin", "user-devin-2")
	if err != nil {
		t.Fatalf("expected switched devin account persisted separately: %v", err)
	}
	if sn2.AccountKey != "user-devin-2" {
		t.Fatalf("unexpected switched snapshot: %+v", sn2)
	}
	rSwitchedRetry := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "devin",
		"account_key": "user-devin-1",
	})
	mustStatus(t, rSwitchedRetry, http.StatusTooManyRequests, "devin cooldown kept after account_changed")
}

func TestSubscriptionsListConsistencyLoop(t *testing.T) {
	t.Run("recomputes_refreshing_on_doneGen_change", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		alice := h.member(admin, "alice")
		aliceUser, err := h.store.UserByName(context.Background(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().Truncate(time.Second)
		h.store.SetClock(func() time.Time { return now })

		ocKey := opencodeWorkspaceKey("wrk_race")
		h.srv.recordSubscriptionSnapshot(aliceUser.ID, "opencode", ocKey, "box-oc", 11, "box-oc", quotaInfo{
			Known:     true,
			UpdatedAt: now.Add(-20 * time.Minute).Unix(),
			Plan:      "OpenCode Go",
			Weekly:    &quotaWindow{Used: 15, ResetsAt: now.Add(24 * time.Hour).Unix()},
		})
		h.srv.recordSubscriptionSnapshot(aliceUser.ID, "devin", "user-devin-race", "", 12, "box-dv", quotaInfo{
			Known:     true,
			UpdatedAt: now.Add(-20 * time.Minute).Unix(),
			Plan:      "Devin Max",
			Weekly:    &quotaWindow{Used: 10, ResetsAt: now.Add(24 * time.Hour).Unix()},
		})

		hostKey := fmt.Sprintf("%d\x00%d", aliceUser.ID, 11)
		var roundCalls atomic.Int32
		h.srv.agyQuota.nowFn = func() time.Time {
			if roundCalls.Add(1) == 1 {
				// Simulate a Devin refresh committing & bumping doneGen while an
				// OpenCode flight starts during round 0.
				h.srv.opencodeRefresh.mu.Lock()
				h.srv.opencodeRefresh.flight = map[string]*openCodeRefreshFlight{
					hostKey: {done: make(chan struct{}), expectedKey: ocKey},
				}
				h.srv.opencodeRefresh.mu.Unlock()
				_ = h.store.UpsertSubscriptionSnapshot(context.Background(), store.SubscriptionSnapshot{
					OwnerID:    aliceUser.ID,
					Provider:   "devin",
					AccountKey: "user-devin-race",
					Plan:       "Devin Max",
					HostID:     12,
					HostName:   "box-dv",
					QuotaJSON:  []byte(fmt.Sprintf(`{"known":true,"updated_at":%d,"plan":"Devin Max","weekly":{"used":55,"resets_at":%d}}`, now.Unix(), now.Add(24*time.Hour).Unix())),
					UpdatedAt:  now.Unix(),
					SeenAt:     now.Unix(),
				})
				h.srv.devinQuota.doneGen.Add(1)
			}
			return now
		}
		t.Cleanup(func() {
			h.srv.opencodeRefresh.mu.Lock()
			delete(h.srv.opencodeRefresh.flight, hostKey)
			h.srv.opencodeRefresh.mu.Unlock()
		})

		r := alice.do("GET", "/api/subscriptions", nil)
		mustStatus(t, r, http.StatusOK, "GET /api/subscriptions consistency retry")
		var resp subscriptionsListResponse
		if err := json.Unmarshal(r.Body, &resp); err != nil {
			t.Fatal(err)
		}
		if roundCalls.Load() != 2 {
			t.Fatalf("expected 2 consistency rounds, got %d", roundCalls.Load())
		}
		if !resp.Refreshing {
			t.Fatalf("expected top-level refreshing=true while OpenCode flight is active, got %+v", resp)
		}
		var gotOC, gotDV *subscriptionItem
		for i := range resp.Items {
			switch resp.Items[i].Provider {
			case "opencode":
				gotOC = &resp.Items[i]
			case "devin":
				gotDV = &resp.Items[i]
			}
		}
		if gotOC == nil || !gotOC.Refreshing {
			t.Fatalf("expected recomputed opencode item refreshing=true, got %+v", gotOC)
		}
		if gotDV == nil || gotDV.Quota.Weekly == nil || gotDV.Quota.Weekly.Used != 55 || gotDV.Refreshing {
			t.Fatalf("expected fresh devin snapshot (55%%, refreshing=false), got %+v", gotDV)
		}
	})

	t.Run("forces_refreshing_after_3_changing_rounds", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		alice := h.member(admin, "alice")
		aliceUser, err := h.store.UserByName(context.Background(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().Truncate(time.Second)
		h.store.SetClock(func() time.Time { return now })
		h.srv.recordSubscriptionSnapshot(aliceUser.ID, "devin", "user-devin-churn", "", 13, "box-churn", quotaInfo{
			Known:     true,
			UpdatedAt: now.Unix(),
			Plan:      "Devin Max",
			Weekly:    &quotaWindow{Used: 20, ResetsAt: now.Add(24 * time.Hour).Unix()},
		})

		var roundCalls atomic.Int32
		h.srv.agyQuota.nowFn = func() time.Time {
			roundCalls.Add(1)
			h.srv.devinQuota.doneGen.Add(1)
			return now
		}

		r := alice.do("GET", "/api/subscriptions", nil)
		mustStatus(t, r, http.StatusOK, "GET /api/subscriptions after 3 churning rounds")
		var resp subscriptionsListResponse
		if err := json.Unmarshal(r.Body, &resp); err != nil {
			t.Fatal(err)
		}
		if roundCalls.Load() != 3 {
			t.Fatalf("expected 3 consistency rounds, got %d", roundCalls.Load())
		}
		if !resp.Refreshing {
			t.Fatalf("expected refreshing=true when doneGen kept changing after 3 rounds, got %+v", resp)
		}
	})

	t.Run("reread_error_returns_500", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		alice := h.member(admin, "alice")
		aliceUser, err := h.store.UserByName(context.Background(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().Truncate(time.Second)
		h.store.SetClock(func() time.Time { return now })
		h.srv.recordSubscriptionSnapshot(aliceUser.ID, "devin", "user-devin-err", "", 14, "box-err", quotaInfo{
			Known:     true,
			UpdatedAt: now.Unix(),
			Plan:      "Devin Max",
			Weekly:    &quotaWindow{Used: 20, ResetsAt: now.Add(24 * time.Hour).Unix()},
		})

		var roundCalls atomic.Int32
		h.srv.agyQuota.nowFn = func() time.Time {
			if roundCalls.Add(1) == 1 {
				h.srv.devinQuota.doneGen.Add(1)
				_ = h.store.Close()
			}
			return now
		}

		r := alice.do("GET", "/api/subscriptions", nil)
		mustStatus(t, r, http.StatusInternalServerError, "GET /api/subscriptions must fail when snapshot re-read fails")
	})

	t.Run("starts_refresh_for_card_appearing_on_reread", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		alice := h.member(admin, "alice")
		aliceUser, err := h.store.UserByName(context.Background(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().Truncate(time.Second)
		h.store.SetClock(func() time.Time { return now })

		var ocCalls atomic.Int32
		gate := make(chan struct{})
		var closeGateOnce sync.Once
		closeGate := func() { closeGateOnce.Do(func() { close(gate) }) }
		started := make(chan struct{}, 2)

		srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
		srv.HandleExec(func(cmd string) func(ssh.Channel) {
			if !strings.Contains(cmd, "experimental.usage.limits") {
				return nil
			}
			ocCalls.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			return func(ch ssh.Channel) {
				<-gate
				out := fmt.Sprintf(
					`{"data":{"workspace":{"id":"wrk_reread","name":"ignored"},"go":{"weekly":{"percent":42,"limited":false,"resetsAt":%d}}}}`,
					now.Add(48*time.Hour).UnixMilli(),
				)
				_, _ = ch.Write([]byte(out + "\n"))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		})

		rHost := alice.do("POST", "/api/hosts", map[string]any{
			"name": "box-oc-late", "address": "127.0.0.1", "port": srv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
		})
		mustStatus(t, rHost, http.StatusCreated, "create host")
		hostID := int64(rHost.json()["id"].(float64))

		rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
		mustStatus(t, rSess, http.StatusCreated, "open session")

		hostKey := fmt.Sprintf("%d\x00%d", aliceUser.ID, hostID)
		placeholderKey := fmt.Sprintf("host:%d", hostID)

		t.Cleanup(func() {
			closeGate()
			h.srv.opencodeRefresh.mu.Lock()
			fl := h.srv.opencodeRefresh.flight[hostKey]
			h.srv.opencodeRefresh.mu.Unlock()
			if fl != nil {
				<-fl.done
			}
		})

		var roundCalls atomic.Int32
		var injectErr error
		h.srv.agyQuota.nowFn = func() time.Time {
			if roundCalls.Add(1) == 1 {
				// Simulate a background probe writing a new OpenCode placeholder
				// (no cooldown) after round 0's snapshot read, while another
				// provider's refresh completes and triggers round 1.
				injectErr = h.store.EnsureSubscriptionHost(context.Background(), aliceUser.ID, "opencode", placeholderKey, hostID, "box-oc-late")
				h.srv.devinQuota.doneGen.Add(1)
			}
			return now
		}

		r := alice.do("GET", "/api/subscriptions", nil)
		mustStatus(t, r, http.StatusOK, "GET /api/subscriptions starts refresh on reread")
		if injectErr != nil {
			t.Fatalf("EnsureSubscriptionHost failed: %v", injectErr)
		}
		var resp subscriptionsListResponse
		if err := json.Unmarshal(r.Body, &resp); err != nil {
			t.Fatal(err)
		}
		if roundCalls.Load() != 2 {
			t.Fatalf("expected 2 consistency rounds, got %d", roundCalls.Load())
		}
		if !resp.Refreshing {
			t.Fatalf("expected top-level refreshing=true for newly discovered OpenCode card, got %+v", resp)
		}
		var gotOC *subscriptionItem
		for i := range resp.Items {
			if resp.Items[i].Provider == "opencode" && resp.Items[i].AccountKey == placeholderKey {
				gotOC = &resp.Items[i]
				break
			}
		}
		if gotOC == nil || !gotOC.Refreshing {
			t.Fatalf("expected newly discovered opencode item refreshing=true, got %+v (items=%+v)", gotOC, resp.Items)
		}

		<-started
		if ocCalls.Load() != 1 {
			t.Fatalf("expected 1 opencode refresh call, got %d", ocCalls.Load())
		}
		h.srv.opencodeRefresh.mu.Lock()
		fl := h.srv.opencodeRefresh.flight[hostKey]
		h.srv.opencodeRefresh.mu.Unlock()
		closeGate()
		if fl != nil {
			<-fl.done
		}
	})
}

func TestSubscriptionsClaudeRefreshStatus(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	resetFuture := now.Add(48 * time.Hour).UTC().Format(time.RFC3339)

	makeConfig := func(uuid string, weeklyUsed float64, fetchedAt time.Time) string {
		return fmt.Sprintf(
			`{"oauthAccount":{"accountUuid":%q},"cachedUsageUtilization":{"fetchedAtMs":%d,"accountUuid":%q,"utilization":{"seven_day":{"utilization":%.1f,"resets_at":%q}}}}`,
			uuid, fetchedAt.UnixMilli(), uuid, weeklyUsed, resetFuture,
		)
	}

	makeConfigNoFetchedAt := func(uuid string, weeklyUsed float64) string {
		return fmt.Sprintf(
			`{"oauthAccount":{"accountUuid":%q},"cachedUsageUtilization":{"accountUuid":%q,"utilization":{"seven_day":{"utilization":%.1f,"resets_at":%q}}}}`,
			uuid, uuid, weeklyUsed, resetFuture,
		)
	}

	cases := []struct {
		name              string
		dbInitialAge      time.Duration // optional DB age; defaults to initialAge
		dbInitialWeekly   float64       // optional DB weekly; defaults to 40
		initialAge        time.Duration
		initialWeekly     float64 // defaults to 40
		omitFetchedAt     bool
		usageExitCode     byte
		updateOnUsage     bool
		failSecondRead    bool
		secondPostRefresh bool
		wantStatus        int
		wantCode          string
		wantUnchanged     bool
		wantUsageHits     int32
		wantWeeklyUsed    float64
		wantDBWeeklyAfter float64 // if > 0, assert persisted DB weekly used after request
		wantDBUpdatedAge  time.Duration
	}{
		{
			name:           "cached_within_15m_returns_unchanged",
			initialAge:     5 * time.Minute,
			usageExitCode:  0,
			updateOnUsage:  true,
			wantStatus:     http.StatusOK,
			wantUnchanged:  true,
			wantUsageHits:  0,
			wantWeeklyUsed: 40,
		},
		{
			name:              "within_5m_cooldown_returns_unchanged_not_429",
			initialAge:        20 * time.Minute,
			usageExitCode:     0,
			updateOnUsage:     true,
			secondPostRefresh: true,
			wantStatus:        http.StatusOK,
			wantUnchanged:     true,
			wantUsageHits:     1,
			wantWeeklyUsed:    55,
		},
		{
			name:              "missing_fetched_at_treated_as_unchanged",
			dbInitialAge:      20 * time.Minute,
			initialAge:        20 * time.Minute,
			omitFetchedAt:     true,
			usageExitCode:     0,
			updateOnUsage:     false,
			wantStatus:        http.StatusOK,
			wantUnchanged:     true,
			wantUsageHits:     1,
			wantWeeklyUsed:    40,
			wantDBWeeklyAfter: 40,
			wantDBUpdatedAge:  20 * time.Minute,
		},
		{
			name:           "stale_15m_fetches_new_data",
			initialAge:     20 * time.Minute,
			usageExitCode:  0,
			updateOnUsage:  true,
			wantStatus:     http.StatusOK,
			wantUnchanged:  false,
			wantUsageHits:  1,
			wantWeeklyUsed: 55,
		},
		{
			name:           "stale_15m_skipped_or_same_timestamp_returns_unchanged",
			initialAge:     20 * time.Minute,
			usageExitCode:  0,
			updateOnUsage:  false,
			wantStatus:     http.StatusOK,
			wantUnchanged:  true,
			wantUsageHits:  1,
			wantWeeklyUsed: 40,
		},
		{
			name:          "stale_15m_usage_command_error_returns_502",
			initialAge:    20 * time.Minute,
			usageExitCode: 1,
			wantStatus:    http.StatusBadGateway,
			wantCode:      "refresh_failed",
			wantUsageHits: 1,
		},
		{
			name:              "first_read_newer_saved_before_usage_error",
			dbInitialAge:      60 * time.Minute,
			dbInitialWeekly:   30,
			initialAge:        20 * time.Minute,
			initialWeekly:     48,
			usageExitCode:     1,
			wantStatus:        http.StatusBadGateway,
			wantCode:          "refresh_failed",
			wantUsageHits:     1,
			wantDBWeeklyAfter: 48,
			wantDBUpdatedAge:  20 * time.Minute,
		},
		{
			name:           "stale_15m_post_read_error_returns_502",
			initialAge:     20 * time.Minute,
			usageExitCode:  0,
			updateOnUsage:  true,
			failSecondRead: true,
			wantStatus:     http.StatusBadGateway,
			wantCode:       "refresh_failed",
			wantUsageHits:  1,
		},
		{
			name:              "first_read_newer_saved_before_second_read_error",
			dbInitialAge:      60 * time.Minute,
			dbInitialWeekly:   30,
			initialAge:        20 * time.Minute,
			initialWeekly:     48,
			usageExitCode:     0,
			updateOnUsage:     true,
			failSecondRead:    true,
			wantStatus:        http.StatusBadGateway,
			wantCode:          "refresh_failed",
			wantUsageHits:     1,
			wantDBWeeklyAfter: 48,
			wantDBUpdatedAge:  20 * time.Minute,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			admin := h.admin()
			alice := h.member(admin, "alice")
			aliceUser, err := h.store.UserByName(context.Background(), "alice")
			if err != nil {
				t.Fatal(err)
			}

			initWeekly := tc.initialWeekly
			if initWeekly == 0 {
				initWeekly = 40
			}
			dbWeekly := tc.dbInitialWeekly
			if dbWeekly == 0 {
				dbWeekly = 40
			}
			dbAge := tc.dbInitialAge
			if dbAge == 0 {
				dbAge = tc.initialAge
			}

			var (
				mu         sync.Mutex
				readCalls  int
				usageHits  atomic.Int32
				fetchedAt  = now.Add(-tc.initialAge)
				dbAt       = now.Add(-dbAge)
				curConfig  = makeConfig("uuid-claude-c49", initWeekly, fetchedAt)
				authStatus = `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","email":"c49@example.com","subscriptionType":"max","rateLimitTier":"default_claude_max_5x"}`
			)
			if tc.omitFetchedAt {
				curConfig = makeConfigNoFetchedAt("uuid-claude-c49", initWeekly)
			}

			h.srv.agyQuota.nowFn = func() time.Time { return now }

			srv := h.sshServer(t.TempDir())
			srv.HandleExec(func(cmd string) func(ssh.Channel) {
				switch {
				case strings.Contains(cmd, "cachedUsageUtilization"):
					return func(ch ssh.Channel) {
						mu.Lock()
						readCalls++
						callNum := readCalls
						out := curConfig
						mu.Unlock()
						if tc.failSecondRead && callNum >= 2 {
							ch.CloseWrite()
							ch.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
							return
						}
						ch.Write([]byte(out + "\n"))
						ch.CloseWrite()
						ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					}
				case strings.Contains(cmd, "claude auth status"):
					return func(ch ssh.Channel) {
						ch.Write([]byte(authStatus + "\n"))
						ch.CloseWrite()
						ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					}
				case strings.Contains(cmd, "claude -p /usage"):
					usageHits.Add(1)
					return func(ch ssh.Channel) {
						if tc.usageExitCode == 0 && tc.updateOnUsage {
							mu.Lock()
							curConfig = makeConfig("uuid-claude-c49", 55, now)
							mu.Unlock()
						}
						ch.CloseWrite()
						ch.SendRequest("exit-status", false, []byte{0, 0, 0, tc.usageExitCode})
					}
				}
				return nil
			})

			rHost := alice.do("POST", "/api/hosts", map[string]any{
				"name": "c49-box", "address": "127.0.0.1", "port": srv.Addr.Port,
				"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
			})
			mustStatus(t, rHost, http.StatusCreated, "create host")
			hostID := int64(rHost.json()["id"].(float64))

			rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
			mustStatus(t, rSess, http.StatusCreated, "open session")

			h.srv.recordSubscriptionSnapshot(aliceUser.ID, "claude", "uuid-claude-c49", "c49@example.com", hostID, "c49-box", quotaInfo{
				Known:     true,
				UpdatedAt: dbAt.Unix(),
				Plan:      "Claude Max 5x",
				Weekly:    &quotaWindow{Used: dbWeekly, ResetsAt: now.Add(48 * time.Hour).Unix()},
			})

			r := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
				"provider":    "claude",
				"account_key": "uuid-claude-c49",
			})
			if tc.secondPostRefresh {
				mustStatus(t, r, http.StatusOK, tc.name+" first refresh")
				r = alice.do("POST", "/api/subscriptions/refresh", map[string]any{
					"provider":    "claude",
					"account_key": "uuid-claude-c49",
				})
			}
			mustStatus(t, r, tc.wantStatus, tc.name)
			if usageHits.Load() != tc.wantUsageHits {
				t.Fatalf("usageHits = %d, want %d", usageHits.Load(), tc.wantUsageHits)
			}
			if tc.wantDBWeeklyAfter > 0 {
				sn, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "claude", "uuid-claude-c49")
				if err != nil {
					t.Fatal(err)
				}
				var persisted quotaInfo
				if err := json.Unmarshal(sn.QuotaJSON, &persisted); err != nil {
					t.Fatal(err)
				}
				if persisted.Weekly == nil || persisted.Weekly.Used != tc.wantDBWeeklyAfter {
					t.Fatalf("persisted weekly = %+v, want %.1f", persisted.Weekly, tc.wantDBWeeklyAfter)
				}
				if tc.wantDBUpdatedAge > 0 && sn.UpdatedAt != now.Add(-tc.wantDBUpdatedAge).Unix() {
					t.Fatalf("persisted updated_at = %d, want %d", sn.UpdatedAt, now.Add(-tc.wantDBUpdatedAge).Unix())
				}
			}
			if tc.wantStatus != http.StatusOK {
				if r.code() != tc.wantCode {
					t.Fatalf("error code = %q, want %q (body=%s)", r.code(), tc.wantCode, r.Body)
				}
				return
			}
			var resp subscriptionRefreshResponse
			if err := json.Unmarshal(r.Body, &resp); err != nil {
				t.Fatal(err)
			}
			if resp.Unchanged != tc.wantUnchanged {
				t.Fatalf("unchanged = %v, want %v (resp=%+v)", resp.Unchanged, tc.wantUnchanged, resp)
			}
			if resp.Item.Quota.Weekly == nil || resp.Item.Quota.Weekly.Used != tc.wantWeeklyUsed {
				t.Fatalf("weekly used = %+v, want %.1f", resp.Item.Quota.Weekly, tc.wantWeeklyUsed)
			}
		})
	}
}

func TestSubscriptionsQuotaInfoFromConvoPreservesPerWindowAt(t *testing.T) {
	now := time.Now().Unix()
	fiveAt := now - 120
	weekAt := now - 25*3600
	qi := quotaInfoFromConvo(&convo.Quota{
		UpdatedAt: weekAt,
		Plan:      "pro",
		FiveHour:  &convo.QuotaWindow{Used: 45, ResetsAt: now + 3*3600, At: fiveAt},
		Weekly:    &convo.QuotaWindow{Used: 70, ResetsAt: now + 4*86400, At: weekAt},
	})
	if !qi.Known || qi.FiveHour == nil || qi.Weekly == nil {
		t.Fatalf("expected known five_hour and weekly, got %+v", qi)
	}
	if qi.FiveHour.At != fiveAt || qi.Weekly.At != weekAt {
		t.Fatalf("expected per-window At (%d, %d), got (%d, %d)", fiveAt, weekAt, qi.FiveHour.At, qi.Weekly.At)
	}
}

func TestSubscriptionsHideUnhideAndSkipAutoRefresh(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")

	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Truncate(time.Second)
	h.srv.agyQuota.nowFn = func() time.Time { return now }
	h.store.SetClock(func() time.Time { return now })

	var agyHits, ocHits, devinHits atomic.Int32
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case strings.Contains(cmd, "agy-usage-asked"):
			agyHits.Add(1)
		case strings.Contains(cmd, "experimental.usage.limits"):
			ocHits.Add(1)
		case strings.Contains(cmd, "user_status"):
			devinHits.Add(1)
			return func(ch ssh.Channel) {
				out := fmt.Sprintf(
					`{"fetched_at":%d,"user_id":"user-devin-vis","teams_tier":17,"is_devin":true,"hide_daily_quota":true,"has_weekly_remaining":true,"weekly_remaining_percent":60,"weekly_reset_at":%d}`,
					now.Unix(), now.Add(48*time.Hour).Unix(),
				)
				_, _ = ch.Write([]byte(out + "\n"))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		return nil
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "hide-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sessID := rSess.json()["id"].(string)
	h.srv.agyPanes.Store(sessID+"\x00p1", true)

	staleAt := now.Add(-30 * time.Minute).Unix()
	agyKey := fmt.Sprintf("host:%d", hostID)
	ocKey := opencodeWorkspaceKey("wrk_hidden")
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "agy", agyKey, "", hostID, "hide-box", quotaInfo{
		Known:     true,
		UpdatedAt: staleAt,
		Plan:      "Google AI Pro",
		Groups:    []quotaGroup{{Name: "Gemini", FiveHour: &quotaWindow{Used: 20, ResetsAt: now.Add(time.Hour).Unix()}}},
	})
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "opencode", ocKey, "hide-box", hostID, "hide-box", quotaInfo{
		Known:     true,
		UpdatedAt: staleAt,
		Plan:      "OpenCode Go",
		Weekly:    &quotaWindow{Used: 15, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "devin", "user-devin-hid", "", hostID, "hide-box", quotaInfo{
		Known:     true,
		UpdatedAt: staleAt,
		Plan:      "Devin Max",
		Weekly:    &quotaWindow{Used: 10, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})

	// Validation & cross-user isolation.
	mustStatus(t, alice.do("POST", "/api/subscriptions/hidden", map[string]any{"provider": "", "account_key": agyKey, "hidden": true}), http.StatusBadRequest, "missing provider")
	mustStatus(t, alice.do("POST", "/api/subscriptions/hidden", map[string]any{"provider": "agy", "account_key": "missing", "hidden": true}), http.StatusNotFound, "missing account")
	rBob := bob.do("POST", "/api/subscriptions/hidden", map[string]any{"provider": "agy", "account_key": agyKey, "hidden": true})
	mustStatus(t, rBob, http.StatusNotFound, "bob cannot hide alice's subscription")
	if rBob.code() != "not_found" {
		t.Fatalf("bob error code = %q, want not_found", rBob.code())
	}

	// Hide all three stale snapshots.
	for _, target := range [][2]string{{"agy", agyKey}, {"opencode", ocKey}, {"devin", "user-devin-hid"}} {
		rHide := alice.do("POST", "/api/subscriptions/hidden", map[string]any{
			"provider":    target[0],
			"account_key": target[1],
			"hidden":      true,
		})
		mustStatus(t, rHide, http.StatusOK, "hide "+target[0])
		var hResp subscriptionHiddenResponse
		if err := json.Unmarshal(rHide.Body, &hResp); err != nil {
			t.Fatal(err)
		}
		if !hResp.Item.Hidden || hResp.Item.HiddenAt <= 0 {
			t.Fatalf("expected hidden=true with hidden_at>0 for %s, got %+v", target[0], hResp.Item)
		}
	}

	// GET /api/subscriptions must return hidden flags and start ZERO background auto-refreshes.
	rList := alice.do("GET", "/api/subscriptions", nil)
	mustStatus(t, rList, http.StatusOK, "list with all hidden")
	var listResp subscriptionsListResponse
	if err := json.Unmarshal(rList.Body, &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Refreshing {
		t.Fatalf("hidden subscriptions must not trigger background refreshing, got %+v", listResp)
	}
	if len(listResp.Items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(listResp.Items))
	}
	for _, it := range listResp.Items {
		if !it.Hidden || it.HiddenAt <= 0 {
			t.Fatalf("expected item hidden=true, got %+v", it)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if agyHits.Load() != 0 || ocHits.Load() != 0 || devinHits.Load() != 0 {
		t.Fatalf("hidden subscriptions triggered SSH calls: agy=%d oc=%d devin=%d", agyHits.Load(), ocHits.Load(), devinHits.Load())
	}

	// Adding a visible Devin snapshot on the same host allows Devin background refresh for that host.
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "devin", "user-devin-vis", "", hostID, "hide-box", quotaInfo{
		Known:     true,
		UpdatedAt: staleAt,
		Plan:      "Devin Max",
		Weekly:    &quotaWindow{Used: 10, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})
	rShared := alice.do("GET", "/api/subscriptions", nil)
	mustStatus(t, rShared, http.StatusOK, "list with shared host visible devin")
	var sharedResp subscriptionsListResponse
	if err := json.Unmarshal(rShared.Body, &sharedResp); err != nil {
		t.Fatal(err)
	}
	if !sharedResp.Refreshing {
		t.Fatalf("visible devin sharing host with hidden devin must still refresh")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if devinHits.Load() > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if devinHits.Load() == 0 {
		t.Fatalf("expected shared-host visible devin to trigger cache read")
	}

	// Unhide restores hidden=false.
	rUnhide := alice.do("POST", "/api/subscriptions/hidden", map[string]any{
		"provider":    "opencode",
		"account_key": ocKey,
		"hidden":      false,
	})
	mustStatus(t, rUnhide, http.StatusOK, "unhide opencode")
	var uResp subscriptionHiddenResponse
	if err := json.Unmarshal(rUnhide.Body, &uResp); err != nil {
		t.Fatal(err)
	}
	if uResp.Item.Hidden || uResp.Item.HiddenAt != 0 {
		t.Fatalf("expected unhidden item, got %+v", uResp.Item)
	}
}

func TestSubscriptionsMultiProviderLogoutCleanup(t *testing.T) {
	// 1. Unit tests for explicit sign-out parsers (empty/error/uninitialized must NEVER prune).
	if isClaudeExplicitlySignedOut(nil) || isClaudeExplicitlySignedOut([]byte("  ")) || isClaudeExplicitlySignedOut([]byte("not json")) {
		t.Fatalf("empty/invalid claude auth status must not report signed out")
	}
	if isClaudeExplicitlySignedOut([]byte(`{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstparty"}`)) {
		t.Fatalf("firstparty loggedIn=true must not report signed out")
	}
	for _, raw := range []string{
		`{"loggedIn":false,"authMethod":"none"}`,
		`{"loggedIn":true,"authMethod":"api_key"}`,
		`{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"bedrock"}`,
	} {
		if !isClaudeExplicitlySignedOut([]byte(raw)) {
			t.Fatalf("expected claude signed out for %s", raw)
		}
	}

	if isCodexExplicitlySignedOut(nil) || isCodexExplicitlySignedOut([]byte("Logged in using ChatGPT\n")) || isCodexExplicitlySignedOut([]byte("some unknown warning\n")) {
		t.Fatalf("codex signed-in/empty/unknown output must not report signed out")
	}
	for _, raw := range []string{"Not logged in\n", "Logged in using an API key\n"} {
		if !isCodexExplicitlySignedOut([]byte(raw)) {
			t.Fatalf("expected codex signed out for %q", raw)
		}
	}
	// Multi-CODEX_HOME sectioned output: signed out ONLY if every checked CODEX_HOME is explicitly signed out.
	if isCodexExplicitlySignedOut([]byte(codexStatusSectionMarker + "\nNot logged in\n" + codexStatusSectionMarker + "\nLogged in using ChatGPT\n")) {
		t.Fatalf("must not report codex signed out when any CODEX_HOME is logged in using ChatGPT")
	}
	if isCodexExplicitlySignedOut([]byte(codexStatusSectionMarker + "\nNot logged in\n" + codexStatusSectionMarker + "\nunexpected error\n")) {
		t.Fatalf("must not report codex signed out when any CODEX_HOME returns unknown output")
	}
	if !isCodexExplicitlySignedOut([]byte(codexStatusSectionMarker + "\nNot logged in\n" + codexStatusSectionMarker + "\nLogged in using an API key\n")) {
		t.Fatalf("expected codex signed out when all CODEX_HOME entries are explicitly signed out")
	}

	if !isOpenCodeUsageDataNull([]byte(`{"data":null}`)) || !isOpenCodeUsageDataNull([]byte(`{"location":{},"data": null}`)) {
		t.Fatalf("expected opencode data:null helper to match")
	}
	for _, raw := range []string{`{}`, `{"error":"upstream 503"}`, `{"data":{"workspace":{"id":""}}}`, `{"data":{"workspace":{"id":"wrk_1"},"go":null}}`} {
		if isOpenCodeUsageDataNull([]byte(raw)) {
			t.Fatalf("must not report opencode data:null for %s", raw)
		}
	}
	if !isOpenCodeSignedOut([]byte("{\"data\":null}\n" + opencodeIntegrationMarker + "\n{\"data\":{\"id\":\"opencode\",\"connections\":[]}}\n")) {
		t.Fatalf("expected opencode data:null + empty connections to report signed out")
	}
	if !isOpenCodeSignedOut([]byte("{\"data\":null}\n" + opencodeIntegrationMarker + "\n{\"data\":{\"id\":\"opencode\",\"connections\":[{\"type\":\"credential\",\"id\":\"c1\",\"method\":\"key\"}]}}\n")) {
		t.Fatalf("expected opencode data:null + key-only connections (no oauth) to report signed out")
	}
	if isOpenCodeSignedOut([]byte("{\"data\":null}\n" + opencodeIntegrationMarker + "\n{\"data\":{\"id\":\"opencode\",\"connections\":[{\"type\":\"credential\",\"id\":\"c1\",\"method\":\"oauth\"},{\"type\":\"credential\",\"id\":\"c2\",\"method\":\"key\"}]}}\n")) {
		t.Fatalf("must not report opencode signed out when oauth connection still exists")
	}
	if isOpenCodeSignedOut([]byte(`{"data":null}`)) {
		t.Fatalf("must not confirm opencode signed out without integration.get metadata")
	}

	// 2. Shell guard: empty $HOME without provider config dirs must exit 0 with empty output (never prune!).
	emptyHome := t.TempDir()
	fakeBin := filepath.Join(emptyHome, ".local", "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "claude"), []byte("#!/bin/sh\necho '{\"loggedIn\":false,\"authMethod\":\"none\"}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "codex"), []byte("#!/bin/sh\necho 'Not logged in'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, cmd := range map[string]string{
		"claudeLogoutCheckCommand": claudeLogoutCheckCommand(),
		"codexLogoutCheckCommand":  codexLogoutCheckCommand(),
	} {
		c := exec.Command("sh", "-c", cmd)
		c.Env = []string{"HOME=" + emptyHome, "PATH=/usr/bin:/bin"}
		out, err := c.Output()
		if err != nil {
			t.Fatalf("%s on empty HOME failed: %v", name, err)
		}
		if strings.TrimSpace(string(out)) != "" {
			t.Fatalf("%s on empty HOME must print nothing, got %q", name, out)
		}
	}

	// 3. Antigravity shell guard: initialized ~/.gemini/antigravity-cli (installation_id present)
	//    without oauth token files prints "signed_out" immediately without running agy.
	agyHome := t.TempDir()
	agyBin := filepath.Join(agyHome, ".local", "bin")
	agyDir := filepath.Join(agyHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(agyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyDir, "installation_id"), []byte("inst-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	agyCalledMarker := filepath.Join(agyHome, "agy-ran")
	if err := os.WriteFile(filepath.Join(agyBin, "agy"), []byte("#!/bin/sh\ntouch "+agyCalledMarker+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cAgy := exec.Command("sh", "-c", agyQuotaCommand())
	cAgy.Env = []string{"HOME=" + agyHome, "PATH=/usr/bin:/bin"}
	agyOut, err := cAgy.Output()
	if err != nil {
		t.Fatalf("agyQuotaCommand signed_out failed: %v", err)
	}
	if strings.TrimSpace(string(agyOut)) != "signed_out" {
		t.Fatalf("agyQuotaCommand signed_out output = %q, want signed_out", agyOut)
	}
	if _, err := os.Stat(agyCalledMarker); !os.IsNotExist(err) {
		t.Fatalf("agy binary must not be invoked when oauth token files are missing")
	}

	// 4. End-to-end HTTP logout cleanup across Claude, Codex, Antigravity, and OpenCode.
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	h.srv.agyQuota.nowFn = func() time.Time { return now }
	h.store.SetClock(func() time.Time { return now })

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case strings.Contains(cmd, "claude auth status"):
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte(`{"loggedIn":false,"authMethod":"none"}` + "\n"))
				_ = ch.CloseWrite()
				// Real `claude auth status` may exit 1 when logged out; must still parse JSON!
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
			}
		case strings.Contains(cmd, ".claude.json"):
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte("{}\n"))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		case strings.Contains(cmd, "codex login status"):
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte("Not logged in\n"))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		case strings.Contains(cmd, "agy-usage-asked"):
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte("signed_out\n"))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		case strings.Contains(cmd, "experimental.usage.limits"):
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte("{\"data\":null}\n" + opencodeIntegrationMarker + "\n{\"data\":{\"id\":\"opencode\",\"connections\":[]}}\n"))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		return nil
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "logout-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create logout host")
	hostID := int64(rHost.json()["id"].(float64))
	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")

	// 4a. Manual refresh on signed-out Claude returns 409 signed_out, deletes single-host snapshot,
	//     and prunes only logout-box from a multi-host Claude snapshot.
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "claude", "claude-single", "a@example.com", hostID, "logout-box", quotaInfo{
		Known: true, UpdatedAt: now.Add(-20 * time.Minute).Unix(), Plan: "Claude Pro",
		Weekly: &quotaWindow{Used: 15, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "claude", "claude-multi", "m@example.com", 999, "other-box", quotaInfo{
		Known: true, UpdatedAt: now.Add(-25 * time.Minute).Unix(), Plan: "Claude Max",
		Weekly: &quotaWindow{Used: 20, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "claude", "claude-multi", "m@example.com", hostID, "logout-box", quotaInfo{
		Known: true, UpdatedAt: now.Add(-20 * time.Minute).Unix(), Plan: "Claude Max",
		Weekly: &quotaWindow{Used: 25, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})

	rClaudeRef := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "claude",
		"account_key": "claude-single",
	})
	mustStatus(t, rClaudeRef, http.StatusConflict, "signed-out claude manual refresh")
	if rClaudeRef.code() != "signed_out" {
		t.Fatalf("claude error code = %q, want signed_out", rClaudeRef.code())
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "claude", "claude-single"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("claude-single must be deleted after signed_out, got err=%v", err)
	}
	multiAfter, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "claude", "claude-multi")
	if err != nil {
		t.Fatalf("claude-multi should remain for other-box: %v", err)
	}
	if multiAfter.HostID != 999 || len(multiAfter.Hosts) != 1 || multiAfter.Hosts[0].HostID != 999 {
		t.Fatalf("claude-multi should have promoted other-box (999), got %+v", multiAfter)
	}

	// 4b. Manual refresh on signed-out Antigravity returns 409 signed_out, prunes snapshot, and evicts memory cache.
	agyKey := fmt.Sprintf("host:%d", hostID)
	agyCacheKey := fmt.Sprintf("%d\x00%d", aliceUser.ID, hostID)
	h.srv.agyQuota.mu.Lock()
	h.srv.agyQuota.cache = map[string]agyQuotaEntry{
		agyCacheKey: {q: quotaInfo{Known: true, UpdatedAt: now.Add(-30 * time.Minute).Unix()}, at: now.Add(-30 * time.Minute)},
	}
	h.srv.agyQuota.mu.Unlock()
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "agy", agyKey, "", hostID, "logout-box", quotaInfo{
		Known: true, UpdatedAt: now.Add(-30 * time.Minute).Unix(), Plan: "Google AI Pro",
		Groups: []quotaGroup{{Name: "Gemini", FiveHour: &quotaWindow{Used: 10, ResetsAt: now.Add(time.Hour).Unix()}}},
	})
	rAgyRef := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "agy",
		"account_key": agyKey,
	})
	mustStatus(t, rAgyRef, http.StatusConflict, "signed-out agy manual refresh")
	if rAgyRef.code() != "signed_out" {
		t.Fatalf("agy error code = %q, want signed_out", rAgyRef.code())
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "agy", agyKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("agy snapshot must be deleted after signed_out, got err=%v", err)
	}
	if _, ok := h.srv.agyQuota.getCached(agyCacheKey); ok {
		t.Fatalf("agy in-memory cache must be evicted after signed_out")
	}

	// 4c. Manual refresh on signed-out OpenCode ({"data": null}) returns 409 signed_out and prunes snapshot.
	ocKey := opencodeWorkspaceKey("wrk_logged_out")
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "opencode", ocKey, "logout-box", hostID, "logout-box", quotaInfo{
		Known: true, UpdatedAt: now.Add(-30 * time.Minute).Unix(), Plan: "OpenCode Go",
		Weekly: &quotaWindow{Used: 30, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})
	rOCRef := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": ocKey,
	})
	mustStatus(t, rOCRef, http.StatusConflict, "signed-out opencode manual refresh")
	if rOCRef.code() != "signed_out" {
		t.Fatalf("opencode error code = %q, want signed_out", rOCRef.code())
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "opencode", ocKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("opencode snapshot must be deleted after signed_out, got err=%v", err)
	}

	// 4d. Automatic GET /api/subscriptions sweep prunes both signed-out Claude (with refreshing)
	//     and signed-out Codex (without marking Codex refreshing).
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "claude", "claude-auto-prune", "auto@example.com", hostID, "logout-box", quotaInfo{
		Known: true, UpdatedAt: now.Add(-10 * time.Minute).Unix(), Plan: "Claude Pro",
		Weekly: &quotaWindow{Used: 12, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "codex", fmt.Sprintf("host:%d", hostID), "", hostID, "logout-box", quotaInfo{
		Known: true, UpdatedAt: now.Add(-10 * time.Minute).Unix(), Plan: "ChatGPT Pro",
		Weekly: &quotaWindow{Used: 30, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})

	rSweep := alice.do("GET", "/api/subscriptions", nil)
	mustStatus(t, rSweep, http.StatusOK, "GET /api/subscriptions triggers logout sweeps")
	hostKey := fmt.Sprintf("%d\x00%d", aliceUser.ID, hostID)
	h.srv.claudeAuthSweep.drain(hostKey)
	h.srv.codexAuthSweep.drain(hostKey)

	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "claude", "claude-auto-prune"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("claude-auto-prune must be pruned by GET sweep, got err=%v", err)
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "codex", fmt.Sprintf("host:%d", hostID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("codex must be pruned by GET sweep, got err=%v", err)
	}
}

// P1-1 regression: after Codex logout sweep prunes a host, historical rollout logs
// (at or before the persisted sign-out watermark) must never recreate the deleted
// snapshot — even across gateway restarts — while newer post-relogin quota restores it.
func TestSubscriptionsCodexSignedOutWatermarkBlocksOldRollout(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	h.srv.agyQuota.nowFn = func() time.Time { return now }
	h.store.SetClock(func() time.Time { return now })

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "codex login status") {
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte(codexStatusSectionMarker + "\nNot logged in\n"))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		return nil
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "codex-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create codex host")
	hostID := int64(rHost.json()["id"].(float64))
	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	running := h.terms.Running(aliceUser.ID, hostID)
	if len(running) == 0 {
		t.Fatal("expected running session")
	}
	sess := running[0]

	oldTS := now.Add(-5 * time.Minute).Unix()
	h.srv.recordCodexQuotaSnapshot(sess, &convo.Quota{
		UpdatedAt: oldTS,
		Plan:      "pro",
		Weekly:    &convo.QuotaWindow{Used: 42, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})
	codexKey := fmt.Sprintf("host:%d", hostID)
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "codex", codexKey); err != nil {
		t.Fatalf("expected initial codex snapshot, got err=%v", err)
	}

	// Trigger GET /api/subscriptions sweep -> detects logout, sets watermark, prunes snapshot.
	mustStatus(t, alice.do("GET", "/api/subscriptions", nil), http.StatusOK, "trigger codex sweep")
	hostKey := fmt.Sprintf("%d\x00%d", aliceUser.ID, hostID)
	h.srv.codexAuthSweep.drain(hostKey)

	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "codex", codexKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("codex snapshot must be pruned after logout, got err=%v", err)
	}
	wm, err := h.store.GetSubscriptionHostSignedOutAt(context.Background(), aliceUser.ID, hostID, "codex")
	if err != nil || wm < now.Unix() {
		t.Fatalf("expected persisted signed_out_at >= %d, got %d (err=%v)", now.Unix(), wm, err)
	}

	// Replaying old rollout logs (same timestamp, older timestamp, or timestamp-less) must NOT resurrect snapshot.
	for _, ts := range []int64{oldTS, oldTS - 300, wm, 0} {
		h.srv.recordCodexQuotaSnapshot(sess, &convo.Quota{
			UpdatedAt: ts,
			Plan:      "pro",
			Weekly:    &convo.QuotaWindow{Used: 42, ResetsAt: now.Add(24 * time.Hour).Unix()},
		})
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "codex", codexKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("historical rollout log resurrected pruned codex snapshot (warm cache), got err=%v", err)
	}

	// Simulate gateway restart (empty in-memory codexQuotaSeen): DB watermark still blocks old rollout logs.
	h.srv.codexQuotaSeen = codexQuotaRecorded{}
	h.srv.recordCodexQuotaSnapshot(sess, &convo.Quota{
		UpdatedAt: oldTS,
		Plan:      "pro",
		Weekly:    &convo.QuotaWindow{Used: 42, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "codex", codexKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("historical rollout log resurrected pruned codex snapshot after restart, got err=%v", err)
	}

	// User logs back in and generates a genuinely newer quota event (> watermark): snapshot is restored and watermark cleared.
	newTS := wm + 30
	h.srv.recordCodexQuotaSnapshot(sess, &convo.Quota{
		UpdatedAt: newTS,
		Plan:      "pro",
		Weekly:    &convo.QuotaWindow{Used: 5, ResetsAt: now.Add(48 * time.Hour).Unix()},
	})
	restored, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "codex", codexKey)
	if err != nil {
		t.Fatalf("newer post-relogin codex quota should restore snapshot: %v", err)
	}
	if restored.UpdatedAt != newTS {
		t.Fatalf("restored UpdatedAt = %d, want %d", restored.UpdatedAt, newTS)
	}
	wmAfter, err := h.store.GetSubscriptionHostSignedOutAt(context.Background(), aliceUser.ID, hostID, "codex")
	if err != nil || wmAfter != 0 {
		t.Fatalf("expected signed_out_at cleared to 0 after new quota, got %d (err=%v)", wmAfter, err)
	}
}

// P1-3 regression: OpenCode returning {"data": null} when the user temporarily switched
// active connection to an API key / env / external credential (while keeping an OAuth
// connection) must NOT prune existing ws:* snapshots, whereas removing all OAuth
// connections prunes them cleanly.
func TestSubscriptionsOpenCodeApiKeySwitchKeepsWorkspaceSnapshot(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	h.srv.agyQuota.nowFn = func() time.Time { return now }
	h.store.SetClock(func() time.Time { return now })

	var ocResponse atomic.Value
	ocResponse.Store("{\"data\":null}\n" + opencodeIntegrationMarker + "\n{\"data\":{\"id\":\"opencode\",\"connections\":[{\"type\":\"credential\",\"id\":\"c1\",\"method\":\"oauth\"},{\"type\":\"credential\",\"id\":\"c2\",\"method\":\"key\"}]}}\n")

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "experimental.usage.limits") {
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte(ocResponse.Load().(string)))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		return nil
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "oc-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create oc host")
	hostID := int64(rHost.json()["id"].(float64))
	mustStatus(t, alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID}), http.StatusCreated, "open session")

	wsKey := opencodeWorkspaceKey("wrk_keep_me")
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "opencode", wsKey, "oc-box", hostID, "oc-box", quotaInfo{
		Known: true, UpdatedAt: now.Add(-30 * time.Minute).Unix(), Plan: "OpenCode Go",
		Weekly: &quotaWindow{Used: 25, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})

	// 1. OAuth connection still saved, active connection switched to API key -> 409 account_changed, ws:* preserved!
	r1 := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": wsKey,
	})
	mustStatus(t, r1, http.StatusConflict, "refresh ws:* while oauth connection exists")
	if r1.code() != "account_changed" {
		t.Fatalf("error code = %q, want account_changed", r1.code())
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "opencode", wsKey); err != nil {
		t.Fatalf("ws:* snapshot must NOT be deleted when oauth connection still exists: %v", err)
	}

	// 2. Older OpenCode CLI without integration.get output -> also preserves ws:*, but deletes host:<id> placeholder.
	now = now.Add(10 * time.Minute)
	ocResponse.Store("{\"data\":null}\n")
	r2 := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": wsKey,
	})
	mustStatus(t, r2, http.StatusConflict, "refresh ws:* without integration.get")
	if r2.code() != "account_changed" {
		t.Fatalf("error code without integration.get = %q, want account_changed", r2.code())
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "opencode", wsKey); err != nil {
		t.Fatalf("ws:* snapshot must NOT be deleted when integration.get is missing: %v", err)
	}

	now = now.Add(10 * time.Minute)
	phKey := fmt.Sprintf("host:%d", hostID)
	if err := h.store.UpsertSubscriptionSnapshot(context.Background(), store.SubscriptionSnapshot{
		OwnerID: aliceUser.ID, Provider: "opencode", AccountKey: phKey,
		HostID: hostID, HostName: "oc-box", QuotaJSON: json.RawMessage(`{"known":false}`), UpdatedAt: 0, SeenAt: now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	rPh := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": phKey,
	})
	mustStatus(t, rPh, http.StatusConflict, "refresh host:<id> placeholder when data:null")
	if rPh.code() != "signed_out" {
		t.Fatalf("placeholder error code = %q, want signed_out", rPh.code())
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "opencode", phKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("host:<id> placeholder should be deleted, got err=%v", err)
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "opencode", wsKey); err != nil {
		t.Fatalf("ws:* snapshot must still remain intact after placeholder cleanup: %v", err)
	}

	// 3. OAuth connection removed (only API key/env left) -> 409 signed_out and ws:* IS pruned!
	now = now.Add(10 * time.Minute)
	ocResponse.Store("{\"data\":null}\n" + opencodeIntegrationMarker + "\n{\"data\":{\"id\":\"opencode\",\"connections\":[{\"type\":\"credential\",\"id\":\"c2\",\"method\":\"key\"},{\"type\":\"env\",\"name\":\"OPENCODE_API_KEY\"}]}}\n")
	r3 := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "opencode",
		"account_key": wsKey,
	})
	mustStatus(t, r3, http.StatusConflict, "refresh ws:* with zero oauth connections")
	if r3.code() != "signed_out" {
		t.Fatalf("error code = %q, want signed_out", r3.code())
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "opencode", wsKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ws:* snapshot should be pruned when all oauth connections are gone, got err=%v", err)
	}
}

// P1-4 & P1-5 regression: hiding an OpenCode host:<id> placeholder during first
// refresh preserves hidden state upon promotion to ws:<id>, undoing with the old
// host:<id> key succeeds via fallback instead of 404, and hidden_updated_at is
// strictly monotonic across hide/unhide calls in the same second.
func TestSubscriptionsOpenCodePromotionPreservesHiddenAndFallback(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	h.srv.agyQuota.nowFn = func() time.Time { return now }
	h.store.SetClock(func() time.Time { return now })

	entered := make(chan struct{})
	release := make(chan struct{})
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "experimental.usage.limits") {
			return func(ch ssh.Channel) {
				close(entered)
				<-release
				out := fmt.Sprintf(`{"data":{"workspace":{"id":"wrk_promo_1"},"go":{"rolling":{"percent":18,"limited":false,"resetsAt":%d}}}}`, now.Add(3*time.Hour).Unix()*1000)
				_, _ = ch.Write([]byte(out + "\n"))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		return nil
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "promo-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create promo host")
	hostID := int64(rHost.json()["id"].(float64))
	mustStatus(t, alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID}), http.StatusCreated, "open session")

	phKey := fmt.Sprintf("host:%d", hostID)
	wsKey := opencodeWorkspaceKey("wrk_promo_1")
	if err := h.store.EnsureSubscriptionHost(context.Background(), aliceUser.ID, "opencode", phKey, hostID, "promo-box"); err != nil {
		t.Fatal(err)
	}

	// Start background first refresh via GET /api/subscriptions.
	mustStatus(t, alice.do("GET", "/api/subscriptions", nil), http.StatusOK, "start initial opencode refresh")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("opencode background refresh did not start")
	}

	// While refresh is in flight, user hides the host:<id> placeholder.
	rHide := alice.do("POST", "/api/subscriptions/hidden", map[string]any{
		"provider":    "opencode",
		"account_key": phKey,
		"hidden":      true,
	})
	mustStatus(t, rHide, http.StatusOK, "hide placeholder during refresh")
	var hideResp subscriptionHiddenResponse
	if err := json.Unmarshal(rHide.Body, &hideResp); err != nil {
		t.Fatal(err)
	}
	if !hideResp.Item.Hidden || hideResp.Item.HiddenUpdatedAt <= 0 {
		t.Fatalf("expected hidden=true and hidden_updated_at>0, got %+v", hideResp.Item)
	}

	// Let the background refresh complete and promote host:<id> -> ws:<id>.
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "opencode", phKey); errors.Is(err, store.ErrNotFound) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	wsSnap, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "opencode", wsKey)
	if err != nil {
		t.Fatalf("expected promoted ws snapshot: %v", err)
	}
	if wsSnap.HiddenAt == 0 || wsSnap.HiddenUpdatedAt != hideResp.Item.HiddenUpdatedAt {
		t.Fatalf("promoted ws snapshot lost hidden state: got (%d,%d), want hidden with rev=%d", wsSnap.HiddenAt, wsSnap.HiddenUpdatedAt, hideResp.Item.HiddenUpdatedAt)
	}

	// Toast Undo still carries old host:<id> key -> fallback resolves unique ws:<id> and returns 200!
	rUndo := alice.do("POST", "/api/subscriptions/hidden", map[string]any{
		"provider":    "opencode",
		"account_key": phKey,
		"hidden":      false,
	})
	mustStatus(t, rUndo, http.StatusOK, "undo with superseded host:<id> key")
	var undoResp subscriptionHiddenResponse
	if err := json.Unmarshal(rUndo.Body, &undoResp); err != nil {
		t.Fatal(err)
	}
	if undoResp.Item.AccountKey != wsKey {
		t.Fatalf("fallback response account_key = %q, want %q", undoResp.Item.AccountKey, wsKey)
	}
	if undoResp.Item.Hidden || undoResp.Item.HiddenAt != 0 {
		t.Fatalf("expected unhidden item after undo, got %+v", undoResp.Item)
	}
	if undoResp.Item.HiddenUpdatedAt <= hideResp.Item.HiddenUpdatedAt {
		t.Fatalf("hidden_updated_at must strictly increase on undo: got %d, prev %d", undoResp.Item.HiddenUpdatedAt, hideResp.Item.HiddenUpdatedAt)
	}

	// GET /api/subscriptions exposes hidden_updated_at.
	rList := alice.do("GET", "/api/subscriptions", nil)
	mustStatus(t, rList, http.StatusOK, "list after undo")
	var listResp subscriptionsListResponse
	if err := json.Unmarshal(rList.Body, &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 1 || listResp.Items[0].HiddenUpdatedAt != undoResp.Item.HiddenUpdatedAt {
		t.Fatalf("GET list hidden_updated_at mismatch: got %+v, want %d", listResp.Items, undoResp.Item.HiddenUpdatedAt)
	}

	// Ambiguous case: if two ws:* snapshots share hostID, host:<id> fallback must return 404.
	wsKey2 := opencodeWorkspaceKey("wrk_promo_2")
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "opencode", wsKey2, "promo-box", hostID, "promo-box", quotaInfo{
		Known: true, UpdatedAt: now.Unix(), Plan: "OpenCode Go",
		Weekly: &quotaWindow{Used: 10, ResetsAt: now.Add(24 * time.Hour).Unix()},
	})
	rAmbig := alice.do("POST", "/api/subscriptions/hidden", map[string]any{
		"provider":    "opencode",
		"account_key": phKey,
		"hidden":      true,
	})
	mustStatus(t, rAmbig, http.StatusNotFound, "ambiguous host:<id> fallback must return 404")
}

// P1-2 regression: codexLogoutCheckCommand must only read CODEX_HOME from
// /proc/[0-9]*/environ entries whose HOME exactly matches the session's $HOME,
// so unrelated same-UID processes with a different HOME never leak into checks.
func TestCodexLogoutCheckCommandFiltersProcByHome(t *testing.T) {
	otherHome := t.TempDir()
	otherCodexHome := filepath.Join(otherHome, "custom-codex")
	if err := os.MkdirAll(otherCodexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	// Spawn a background helper process owned by the same UID with a DIFFERENT HOME and CODEX_HOME.
	otherProc := exec.Command("sh", "-c", "sleep 30")
	otherProc.Env = []string{"HOME=" + otherHome, "CODEX_HOME=" + otherCodexHome, "PATH=/usr/bin:/bin"}
	if err := otherProc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = otherProc.Process.Kill()
		_ = otherProc.Wait()
	})

	emptyHome := t.TempDir()
	fakeBin := filepath.Join(emptyHome, ".local", "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "codex"), []byte("#!/bin/sh\necho 'Not logged in'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cEmpty := exec.Command("sh", "-c", codexLogoutCheckCommand())
	cEmpty.Env = []string{"HOME=" + emptyHome, "PATH=/usr/bin:/bin"}
	outEmpty, err := cEmpty.Output()
	if err != nil {
		t.Fatalf("codexLogoutCheckCommand on isolated empty HOME failed: %v", err)
	}
	if strings.TrimSpace(string(outEmpty)) != "" {
		t.Fatalf("isolated empty HOME must ignore other HOME's CODEX_HOME, got %q", outEmpty)
	}

	// Now verify a matching HOME process's CODEX_HOME IS discovered.
	sameHome := t.TempDir()
	sameCodexHome := filepath.Join(sameHome, "custom-codex")
	sameBin := filepath.Join(sameHome, ".local", "bin")
	if err := os.MkdirAll(sameCodexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sameBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sameBin, "codex"), []byte("#!/bin/sh\necho \"Not logged in ($CODEX_HOME)\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sameProc := exec.Command("sh", "-c", "sleep 30")
	sameProc.Env = []string{"HOME=" + sameHome, "CODEX_HOME=" + sameCodexHome, "PATH=/usr/bin:/bin"}
	if err := sameProc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sameProc.Process.Kill()
		_ = sameProc.Wait()
	})

	cSame := exec.Command("sh", "-c", codexLogoutCheckCommand())
	cSame.Env = []string{"HOME=" + sameHome, "PATH=/usr/bin:/bin"}
	outSame, err := cSame.Output()
	if err != nil {
		t.Fatalf("codexLogoutCheckCommand on matching HOME failed: %v", err)
	}
	if !strings.Contains(string(outSame), sameCodexHome) || !isCodexExplicitlySignedOut(outSame) {
		t.Fatalf("matching HOME should discover sameCodexHome=%q and report signed out, got %q", sameCodexHome, outSame)
	}
	if strings.Contains(string(outSame), otherCodexHome) {
		t.Fatalf("matching HOME must not include otherCodexHome=%q, got %q", otherCodexHome, outSame)
	}
}
