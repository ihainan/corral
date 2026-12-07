package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/store"
)

func (h *harness) bearerDo(method, path, token string, body any, headers map[string]string) (resp, http.Header) {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, h.ts.URL+path, rd)
	if err != nil {
		h.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{Status: res.StatusCode, Body: b}, res.Header
}

func TestPersonalAccessTokenLifecycleAndStorage(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	// Create a read token with 30-day expiry.
	r := alice.do("POST", "/api/me/tokens", map[string]any{
		"name":            "ci-reader",
		"scope":           "read",
		"expires_in_days": 30,
	})
	mustStatus(t, r, http.StatusCreated, "create token")
	created := r.json()
	rawToken, _ := created["token"].(string)
	if !strings.HasPrefix(rawToken, "crl_") || len(rawToken) < 40 {
		t.Fatalf("unexpected token format: %q", rawToken)
	}
	if got, _ := created["prefix"].(string); got != rawToken[:8] {
		t.Fatalf("prefix = %q, want %q", got, rawToken[:8])
	}
	tokID := int64(created["id"].(float64))

	// Stored in SQLite as SHA-256 hash, never plaintext.
	stored, err := h.store.PersonalAccessTokenByID(context.Background(), tokID)
	if err != nil {
		t.Fatalf("PersonalAccessTokenByID: %v", err)
	}
	if stored.TokenHash != auth.HashToken(rawToken) {
		t.Fatalf("stored hash = %q, want SHA-256 of raw token", stored.TokenHash)
	}
	if stored.TokenHash == rawToken {
		t.Fatal("plaintext token stored in database")
	}

	// Subsequent list calls (user and admin) must never return the plaintext token.
	r = alice.do("GET", "/api/me/tokens", nil)
	mustStatus(t, r, http.StatusOK, "list my tokens")
	if strings.Contains(string(r.Body), rawToken) {
		t.Fatal("plaintext token leaked in GET /api/me/tokens")
	}
	if !strings.Contains(string(r.Body), rawToken[:8]) {
		t.Fatal("prefix missing from GET /api/me/tokens")
	}

	r = admin.do("GET", "/api/admin/tokens", nil)
	mustStatus(t, r, http.StatusOK, "admin list tokens")
	if strings.Contains(string(r.Body), rawToken) {
		t.Fatal("plaintext token leaked in GET /api/admin/tokens")
	}

	// Enforce 20 active tokens limit per user.
	for i := 2; i <= store.MaxActiveTokensPerUser; i++ {
		rr := alice.do("POST", "/api/me/tokens", map[string]any{
			"name":  fmt.Sprintf("tok-%d", i),
			"scope": "read",
		})
		mustStatus(t, rr, http.StatusCreated, fmt.Sprintf("create token %d", i))
	}
	r = alice.do("POST", "/api/me/tokens", map[string]any{
		"name":  "tok-21",
		"scope": "read",
	})
	mustStatus(t, r, http.StatusBadRequest, "21st active token rejected")
	if r.code() != "token_limit" {
		t.Fatalf("code = %q, want token_limit", r.code())
	}

	// Revoking one token frees a slot.
	r = alice.do("DELETE", fmt.Sprintf("/api/me/tokens/%d", tokID), nil)
	mustStatus(t, r, http.StatusOK, "revoke own token")
	r = alice.do("POST", "/api/me/tokens", map[string]any{
		"name":            "tok-replacement",
		"scope":           "write",
		"expires_in_days": 365,
	})
	mustStatus(t, r, http.StatusCreated, "create token after revoke")
	repID := int64(r.json()["id"].(float64))

	// Admin can revoke another user's token.
	r = admin.do("POST", fmt.Sprintf("/api/admin/tokens/%d/revoke", repID), nil)
	mustStatus(t, r, http.StatusOK, "admin revoke token")

	// Audit log contains token.create, token.revoke, token.admin_revoke and zero plaintext.
	entries, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 100})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Action] = true
		if strings.Contains(string(e.Detail), rawToken) || strings.Contains(e.Target, rawToken) {
			t.Fatalf("plaintext token leaked into audit log entry %+v", e)
		}
	}
	for _, want := range []string{"token.create", "token.revoke", "token.admin_revoke"} {
		if !seen[want] {
			t.Errorf("missing expected audit action %q", want)
		}
	}
}

func TestPersonalAccessTokenAuthGates(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config) {
		cfg.LoginIdleTimeout = 60 * 24 * time.Hour
		cfg.LoginAbsoluteLimit = 60 * 24 * time.Hour
	})
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	h.srv.tokenNowFn = func() time.Time { return now }
	h.store.SetClock(func() time.Time { return now })
	h.auth.SetClock(func() time.Time { return now })

	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceID := h.userID(alice)

	r := alice.do("POST", "/api/me/tokens", map[string]any{
		"name":            "expiring-30d",
		"scope":           "read",
		"expires_in_days": 30,
	})
	mustStatus(t, r, http.StatusCreated, "create expiring token")
	expTok := r.json()["token"].(string)

	r = alice.do("POST", "/api/me/tokens", map[string]any{
		"name":  "permanent",
		"scope": "read",
	})
	mustStatus(t, r, http.StatusCreated, "create permanent token")
	permTok := r.json()["token"].(string)
	permID := int64(r.json()["id"].(float64))

	// Works initially.
	res, _ := h.bearerDo("GET", "/api/v1/me", expTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "valid token works")

	// Global switch turned off -> 401 immediately, without deleting tokens.
	r = admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{"personal_access_tokens": false},
	})
	mustStatus(t, r, http.StatusOK, "disable personal_access_tokens")
	res, _ = h.bearerDo("GET", "/api/v1/me", expTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "disabled global switch -> 401")
	res, _ = h.bearerDo("GET", "/api/v1/me", permTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "disabled global switch -> 401 for permanent")

	// Turning switch back on restores tokens (they were not deleted).
	r = admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{"personal_access_tokens": true},
	})
	mustStatus(t, r, http.StatusOK, "re-enable personal_access_tokens")
	res, _ = h.bearerDo("GET", "/api/v1/me", permTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "token works again after re-enable")

	// Expired token -> 401.
	now = now.Add(31 * 24 * time.Hour)
	res, _ = h.bearerDo("GET", "/api/v1/me", expTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "expired token -> 401")
	res, _ = h.bearerDo("GET", "/api/v1/me", permTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "never-expiring token still works")

	// Disabled user -> 401.
	r = admin.do("PUT", fmt.Sprintf("/api/admin/users/%d", aliceID), map[string]any{"disabled": true})
	mustStatus(t, r, http.StatusOK, "disable alice")
	res, _ = h.bearerDo("GET", "/api/v1/me", permTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "disabled user -> 401")

	// Re-enable user, then revoke token -> 401.
	r = admin.do("PUT", fmt.Sprintf("/api/admin/users/%d", aliceID), map[string]any{"disabled": false})
	mustStatus(t, r, http.StatusOK, "re-enable alice")
	res, _ = h.bearerDo("GET", "/api/v1/me", permTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "re-enabled user token works")

	r = admin.do("POST", fmt.Sprintf("/api/admin/tokens/%d/revoke", permID), nil)
	mustStatus(t, r, http.StatusOK, "revoke token")
	res, _ = h.bearerDo("GET", "/api/v1/me", permTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "revoked token -> 401")

	// Deleted user -> 401 (cascade deletes tokens as well).
	// Disabling alice revoked her earlier cookie login, so sign in again first.
	alice = h.login("alice")
	r = alice.do("POST", "/api/me/tokens", map[string]any{"name": "for-delete", "scope": "read"})
	mustStatus(t, r, http.StatusCreated, "create token before delete")
	delTok := r.json()["token"].(string)
	r = admin.do("PUT", fmt.Sprintf("/api/admin/users/%d", aliceID), map[string]any{"disabled": true})
	mustStatus(t, r, http.StatusOK, "disable before delete")
	r = admin.do("DELETE", fmt.Sprintf("/api/admin/users/%d", aliceID), map[string]any{"confirm": "alice"})
	mustStatus(t, r, http.StatusOK, "delete alice")
	res, _ = h.bearerDo("GET", "/api/v1/me", delTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "deleted user -> 401")
}

func TestV1AccessIsolationAndScopes(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	// Admin creates a write token to prove even an admin's Bearer token cannot
	// touch legacy /api/* or /api/admin/* endpoints.
	r := admin.do("POST", "/api/me/tokens", map[string]any{"name": "admin-write", "scope": "write"})
	mustStatus(t, r, http.StatusCreated, "admin create write token")
	adminTok := r.json()["token"].(string)

	r = alice.do("POST", "/api/me/tokens", map[string]any{"name": "alice-read", "scope": "read"})
	mustStatus(t, r, http.StatusCreated, "alice create read token")
	readTok := r.json()["token"].(string)

	// 1. Bearer cannot access legacy /api/ routes or /api/admin/ routes.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/me"},
		{"GET", "/api/hosts"},
		{"GET", "/api/sessions"},
		{"GET", "/api/credentials"},
		{"GET", "/api/me/tokens"},
		{"POST", "/api/me/tokens"},
		{"GET", "/api/admin/users"},
		{"GET", "/api/admin/tokens"},
		{"GET", "/api/admin/settings"},
	} {
		res, _ := h.bearerDo(tc.method, tc.path, adminTok, nil, map[string]string{"Origin": h.cfg.Origin()})
		mustStatus(t, res, http.StatusUnauthorized, fmt.Sprintf("bearer rejected on %s %s", tc.method, tc.path))
	}

	// 2. Cookie alone cannot access any /api/v1/ route.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/v1/me"},
		{"GET", "/api/v1/hosts"},
		{"GET", "/api/v1/sessions"},
		{"GET", "/api/v1/sessions/nonexistent/conversation"},
		{"POST", "/api/v1/sessions/nonexistent/send"},
	} {
		var body any
		if tc.method == "POST" {
			body = map[string]any{"pane": "%1", "text": "hello"}
		}
		rr := admin.do(tc.method, tc.path, body)
		mustStatus(t, rr, http.StatusUnauthorized, fmt.Sprintf("cookie rejected on %s %s", tc.method, tc.path))
	}

	// 3. Read token cannot call write endpoint -> 403 insufficient_scope.
	res, _ := h.bearerDo("POST", "/api/v1/sessions/any/send", readTok, map[string]any{
		"pane": "%1",
		"text": "hello",
	}, nil)
	mustStatus(t, res, http.StatusForbidden, "read token on write endpoint -> 403")
	if res.code() != "insufficient_scope" {
		t.Fatalf("code = %q, want insufficient_scope", res.code())
	}

	// 4. Bearer requests skip Origin check (even with foreign Origin header).
	res, _ = h.bearerDo("GET", "/api/v1/me", readTok, nil, map[string]string{"Origin": "https://other.example"})
	mustStatus(t, res, http.StatusOK, "cross-origin bearer request allowed")
	if got := res.json()["username"]; got != "alice" {
		t.Fatalf("username = %v, want alice", got)
	}
}

func TestV1SessionsCrossUserAndConversation(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")

	r := alice.do("POST", "/api/me/tokens", map[string]any{"name": "alice-w", "scope": "write"})
	mustStatus(t, r, http.StatusCreated, "alice token")
	aliceTok := r.json()["token"].(string)
	aliceTokID := int64(r.json()["id"].(float64))

	r = bob.do("POST", "/api/me/tokens", map[string]any{"name": "bob-w", "scope": "write"})
	mustStatus(t, r, http.StatusCreated, "bob token")
	bobTok := r.json()["token"].(string)

	// Start a test SSH session owned by alice (plain shell).
	srv := h.sshServer(t.TempDir())
	hostID := h.hostFor(alice, srv.Addr.Port)
	r = alice.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"cols":    80,
		"rows":    24,
		"open":    map[string]any{"kind": "shell"},
	})
	mustStatus(t, r, http.StatusCreated, "open alice session")
	sessID := r.json()["id"].(string)

	// Publish synthetic pane summary metadata so /api/v1/sessions exposes agent kind and status.
	sess, err := h.terms.Get(h.userID(alice), sessID)
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}
	metaBytes, _ := json.Marshal(herdrSummary{
		T:       "herdr",
		Session: "work",
		Workspaces: []herdrWorkspace{{
			ID:    "w1",
			Label: "main",
			Agents: []herdrAgent{
				{PaneID: "w1:p1", Agent: "claude", Status: "working", Title: "Refactor API"},
				{PaneID: "w1:p2", Agent: "codex", Status: "blocked", WaitKind: "approve", Title: "Run tests"},
				{PaneID: "w1:p3", Agent: "devin", Status: "idle", Title: "Done task"},
			},
		}},
	})
	sess.PublishMeta(metaBytes)

	// /api/v1/hosts returns alice's host only.
	res, _ := h.bearerDo("GET", "/api/v1/hosts", aliceTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "alice v1 hosts")
	var aliceHosts []v1Host
	_ = json.Unmarshal(res.Body, &aliceHosts)
	if len(aliceHosts) != 1 {
		t.Fatalf("alice hosts len = %d, want 1", len(aliceHosts))
	}
	res, _ = h.bearerDo("GET", "/api/v1/hosts", bobTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "bob v1 hosts")
	var bobHosts []v1Host
	_ = json.Unmarshal(res.Body, &bobHosts)
	if len(bobHosts) != 0 {
		t.Fatalf("bob hosts len = %d, want 0", len(bobHosts))
	}

	// /api/v1/sessions returns alice's session with panes and statuses.
	res, _ = h.bearerDo("GET", "/api/v1/sessions", aliceTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "alice v1 sessions")
	var aliceSessions []v1Session
	if err := json.Unmarshal(res.Body, &aliceSessions); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	if len(aliceSessions) != 1 || len(aliceSessions[0].Panes) != 3 {
		t.Fatalf("unexpected sessions payload: %+v", aliceSessions)
	}
	if aliceSessions[0].Panes[0].Agent != "claude" || aliceSessions[0].Panes[0].Status != "working" {
		t.Fatalf("unexpected pane 0: %+v", aliceSessions[0].Panes[0])
	}
	if aliceSessions[0].Panes[1].Status != "blocked" || aliceSessions[0].Panes[1].WaitKind != "approve" {
		t.Fatalf("unexpected pane 1: %+v", aliceSessions[0].Panes[1])
	}

	// Cross-user access to alice's session -> 404.
	res, _ = h.bearerDo("GET", "/api/v1/sessions/"+sessID+"/conversation", bobTok, nil, nil)
	mustStatus(t, res, http.StatusNotFound, "bob reading alice conversation -> 404")
	res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", bobTok, map[string]any{
		"pane": "w1:p1",
		"text": "hi",
	}, nil)
	mustStatus(t, res, http.StatusNotFound, "bob sending to alice session -> 404")

	// Alice reading plain-shell session conversation returns clean sanitized v1 response (no internal gen/rev/peers).
	res, _ = h.bearerDo("GET", "/api/v1/sessions/"+sessID+"/conversation", aliceTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "alice v1 conversation")
	m := res.json()
	for _, internalField := range []string{"gen", "rev", "peers", "bind", "default_changed"} {
		if _, exists := m[internalField]; exists {
			t.Errorf("v1 conversation exposed internal field %q", internalField)
		}
	}

	// Unit check of toV1ConvoEntries stripping Gone entries and internal fields.
	clean := toV1ConvoEntries([]convo.Entry{
		{Seq: 1, Rev: 9, ID: "internal-uuid", Role: convo.RoleUser, Parts: []convo.Part{{Kind: convo.KindText, Text: "hello"}}},
		{Seq: 2, Rev: 10, ID: "rewound", Role: convo.RoleAssistant, Gone: true, Parts: []convo.Part{{Kind: convo.KindText, Text: "gone"}}},
	})
	if len(clean) != 1 || clean[0].Parts[0].Text != "hello" {
		t.Fatalf("unexpected cleaned entries: %+v", clean)
	}

	// Send validation: empty text -> 400 text_invalid; plain shell -> 409 unsupported.
	res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", aliceTok, map[string]any{
		"pane": "w1:p1",
		"text": "   ",
	}, nil)
	mustStatus(t, res, http.StatusBadRequest, "empty text rejected")
	if res.code() != "text_invalid" {
		t.Fatalf("code = %q, want text_invalid", res.code())
	}
	res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", aliceTok, map[string]any{
		"pane": "w1:p1",
		"text": "hello agent",
	}, nil)
	mustStatus(t, res, http.StatusConflict, "plain shell send -> 409 unsupported")
	if res.code() != "unsupported" {
		t.Fatalf("code = %q, want unsupported", res.code())
	}

	// Verify audit logs tag token id & name for v1 calls (both read and write).
	entries, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 100})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	foundRead, foundWrite := false, false
	for _, e := range entries {
		var d map[string]any
		_ = json.Unmarshal(e.Detail, &d)
		if d["auth"] == "token" && int64(d["token_id"].(float64)) == aliceTokID && d["token_name"] == "alice-w" {
			if e.Action == "api.v1.sessions" {
				foundRead = true
			}
			if e.Action == "api.v1.send" {
				foundWrite = true
			}
		}
	}
	if !foundRead || !foundWrite {
		t.Fatalf("expected token-tagged audit entries for read (%v) and write (%v)", foundRead, foundWrite)
	}
}

func TestV1TokenRateLimitAndTouchThrottle(t *testing.T) {
	h := newHarness(t)
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	h.srv.tokenNowFn = func() time.Time { return now }
	h.store.SetClock(func() time.Time { return now })
	h.auth.SetClock(func() time.Time { return now })

	admin := h.admin()
	alice := h.member(admin, "alice")
	r := alice.do("POST", "/api/me/tokens", map[string]any{"name": "burst", "scope": "read"})
	mustStatus(t, r, http.StatusCreated, "create burst token")
	tok := r.json()["token"].(string)
	tokID := int64(r.json()["id"].(float64))

	// First request sets last_used_at = now.
	res, _ := h.bearerDo("GET", "/api/v1/me", tok, nil, nil)
	mustStatus(t, res, http.StatusOK, "req 1")
	row1, err := h.store.PersonalAccessTokenByID(context.Background(), tokID)
	if err != nil || row1.LastUsedAt == nil || *row1.LastUsedAt != now.Unix() {
		t.Fatalf("unexpected initial last_used_at: %+v", row1)
	}

	// Advance 30 seconds (< 1 minute): last_used_at must be throttled (unchanged).
	now = now.Add(30 * time.Second)
	res, _ = h.bearerDo("GET", "/api/v1/me", tok, nil, nil)
	mustStatus(t, res, http.StatusOK, "req 2")
	row2, _ := h.store.PersonalAccessTokenByID(context.Background(), tokID)
	if row2.LastUsedAt == nil || *row2.LastUsedAt != *row1.LastUsedAt {
		t.Fatalf("last_used_at updated within 1m throttle window: got %v, want %v", row2.LastUsedAt, row1.LastUsedAt)
	}

	// Remaining 118 requests within the same minute succeed (total 120).
	for i := 3; i <= personalTokenRateLimit; i++ {
		res, _ = h.bearerDo("GET", "/api/v1/me", tok, nil, nil)
		mustStatus(t, res, http.StatusOK, fmt.Sprintf("req %d", i))
	}

	// 121st request within the minute -> 429 rate_limited with Retry-After header.
	res, hdr := h.bearerDo("GET", "/api/v1/me", tok, nil, nil)
	mustStatus(t, res, http.StatusTooManyRequests, "121st req -> 429")
	if res.code() != "rate_limited" {
		t.Fatalf("code = %q, want rate_limited", res.code())
	}
	if hdr.Get("Retry-After") == "" {
		t.Fatal("missing Retry-After header on 429")
	}

	// Advance past 1 minute from all prior requests -> rate limit resets AND last_used_at updates.
	now = now.Add(61 * time.Second)
	res, _ = h.bearerDo("GET", "/api/v1/me", tok, nil, nil)
	mustStatus(t, res, http.StatusOK, "req after window reset")
	row3, _ := h.store.PersonalAccessTokenByID(context.Background(), tokID)
	if row3.LastUsedAt == nil || *row3.LastUsedAt != now.Unix() {
		t.Fatalf("last_used_at did not update after 1m throttle window: got %v, want %d", row3.LastUsedAt, now.Unix())
	}
}
