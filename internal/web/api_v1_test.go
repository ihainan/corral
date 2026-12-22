package web

import (
	"bytes"
	"context"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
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

	// Disabled user -> 401 and permanently revokes all personal access tokens.
	r = admin.do("PUT", fmt.Sprintf("/api/admin/users/%d", aliceID), map[string]any{"disabled": true})
	mustStatus(t, r, http.StatusOK, "disable alice")
	res, _ = h.bearerDo("GET", "/api/v1/me", permTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "disabled user -> 401")

	// Re-enable user -> old token issued before disabling remains permanently revoked (401).
	r = admin.do("PUT", fmt.Sprintf("/api/admin/users/%d", aliceID), map[string]any{"disabled": false})
	mustStatus(t, r, http.StatusOK, "re-enable alice")
	res, _ = h.bearerDo("GET", "/api/v1/me", permTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "old token stays revoked after re-enable")
	if tokRow, err := h.store.PersonalAccessTokenByID(context.Background(), permID); err != nil || tokRow.RevokedAt == nil {
		t.Fatalf("expected permID to have revoked_at set after disable, got tok=%+v err=%v", tokRow, err)
	}

	// Re-enabled user must sign in and create a fresh token; admin revoke -> 401.
	alice = h.login("alice")
	r = alice.do("POST", "/api/me/tokens", map[string]any{"name": "post-reenable", "scope": "read"})
	mustStatus(t, r, http.StatusCreated, "create new token after re-enable")
	newTok := r.json()["token"].(string)
	newTokID := int64(r.json()["id"].(float64))
	res, _ = h.bearerDo("GET", "/api/v1/me", newTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "new token works after re-enable")

	r = admin.do("POST", fmt.Sprintf("/api/admin/tokens/%d/revoke", newTokID), nil)
	mustStatus(t, r, http.StatusOK, "revoke token")
	res, _ = h.bearerDo("GET", "/api/v1/me", newTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "revoked token -> 401")

	// Deleted user -> 401 (cascade deletes tokens as well).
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

type v1LogRecord struct {
	Level slog.Level
	Msg   string
	Attrs map[string]string
}

type v1SlogCapture struct {
	mu      sync.Mutex
	records []v1LogRecord
}

func (c *v1SlogCapture) Enabled(_ context.Context, _ slog.Level) bool { return true }
func (c *v1SlogCapture) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]string{}
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	c.mu.Lock()
	c.records = append(c.records, v1LogRecord{Level: r.Level, Msg: r.Message, Attrs: attrs})
	c.mu.Unlock()
	return nil
}
func (c *v1SlogCapture) WithAttrs(_ []slog.Attr) slog.Handler { return c }
func (c *v1SlogCapture) WithGroup(_ string) slog.Handler      { return c }
func (c *v1SlogCapture) snapshot() []v1LogRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := make([]v1LogRecord, len(c.records))
	copy(cp, c.records)
	return cp
}

// Item 1: send input limits, pane validation before audit, 1 MiB v1 body limit.
func TestV1SendInputLimitsAndAuditSafety(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	r := alice.do("POST", "/api/me/tokens", map[string]any{"name": "alice-w", "scope": "write"})
	mustStatus(t, r, http.StatusCreated, "create alice write token")
	aliceTok := r.json()["token"].(string)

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

	// 1a. Oversized request body (> 1 MiB) rejected with 413 too_large before decoding full body.
	bigBody := map[string]any{
		"pane": "w1:p1",
		"text": strings.Repeat("a", (1<<20)+1024),
	}
	res, _ := h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", aliceTok, bigBody, nil)
	mustStatus(t, res, http.StatusRequestEntityTooLarge, "body over 1 MiB -> 413")
	if res.code() != "too_large" {
		t.Fatalf("code = %q, want too_large", res.code())
	}

	// 1a-escaped. A <= 100 KiB text whose JSON-escaped body exceeds 256 KiB (e.g. "<" -> "\u003c")
	// MUST be accepted by the 1 MiB body limit (reaching downstream validation, not 413).
	escapedText := strings.Repeat("<", 90<<10) // 90 KiB text -> ~540 KiB JSON body
	res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", aliceTok, map[string]any{
		"pane": "w1:p1",
		"text": escapedText,
	}, nil)
	mustStatus(t, res, http.StatusConflict, "JSON-escaped >256 KiB body passes 1 MiB limit and hits plain-shell 409")
	if res.code() != "unsupported" {
		t.Fatalf("code = %q, want unsupported", res.code())
	}

	// 1b. Invalid pane (> 64 chars, or containing forbidden chars / accidental secret)
	// MUST return 400 and MUST NOT write the raw pane into the audit log, even when text is empty.
	longPane := "badpane_" + strings.Repeat("Z", 100)
	secretLikePane := "bad pane " + aliceTok
	for _, tc := range []struct {
		name string
		pane string
		text string
	}{
		{"over_64_chars", longPane, "hello"},
		{"invalid_chars_empty_text", secretLikePane, "   "},
		{"path_traversal_pane", "../etc/passwd", "hello"},
		{"empty_pane", "", "hello"},
	} {
		res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", aliceTok, map[string]any{
			"pane": tc.pane,
			"text": tc.text,
		}, nil)
		mustStatus(t, res, http.StatusBadRequest, tc.name)
		if res.code() != "bad_request" {
			t.Fatalf("%s: code = %q, want bad_request", tc.name, res.code())
		}
	}

	// 1c. Text exceeding maxSendText (100 KiB + 1) with valid pane returns 400 text_too_long.
	res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", aliceTok, map[string]any{
		"pane": "w1:p1",
		"text": strings.Repeat("x", maxSendText+1),
	}, nil)
	mustStatus(t, res, http.StatusBadRequest, "text over maxSendText")
	if res.code() != "text_too_long" {
		t.Fatalf("code = %q, want text_too_long", res.code())
	}

	// Verify none of the invalid raw pane strings appeared in the audit table.
	entries, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 100})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	for _, e := range entries {
		rawDetail := string(e.Detail)
		if strings.Contains(rawDetail, longPane) || strings.Contains(rawDetail, secretLikePane) || strings.Contains(rawDetail, "../etc/passwd") || strings.Contains(rawDetail, aliceTok) {
			t.Fatalf("unvalidated pane or token leaked into audit log: %+v detail=%s", e, rawDetail)
		}
	}
}

// Item 5: Denied access audit for valid tokens (403, 404, 429 throttled) and
// IP-throttled slog Warn (no DB audit, no token plaintext) for 401.
func TestV1DeniedAccessAuditAndUnauthSlog(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC().Truncate(time.Second)
	h.srv.tokenNowFn = func() time.Time { return now }
	h.store.SetClock(func() time.Time { return now })
	h.auth.SetClock(func() time.Time { return now })

	logCap := &v1SlogCapture{}
	h.srv.log = slog.New(logCap)

	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")

	r := alice.do("POST", "/api/me/tokens", map[string]any{"name": "alice-read", "scope": "read"})
	mustStatus(t, r, http.StatusCreated, "alice read token")
	aliceReadTok := r.json()["token"].(string)
	aliceReadID := int64(r.json()["id"].(float64))

	r = bob.do("POST", "/api/me/tokens", map[string]any{"name": "bob-write", "scope": "write"})
	mustStatus(t, r, http.StatusCreated, "bob write token")
	bobTok := r.json()["token"].(string)
	bobTokID := int64(r.json()["id"].(float64))

	// Open a session owned by alice so bob's access produces 404.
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

	// 1. Valid read token -> 403 insufficient_scope MUST be audited.
	res, _ := h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", aliceReadTok, map[string]any{
		"pane": "w1:p1",
		"text": "hi",
	}, nil)
	mustStatus(t, res, http.StatusForbidden, "read token on send -> 403")

	// 2. Valid bob token -> 404 on alice's conversation and send MUST be audited.
	res, _ = h.bearerDo("GET", "/api/v1/sessions/"+sessID+"/conversation", bobTok, nil, nil)
	mustStatus(t, res, http.StatusNotFound, "bob read alice convo -> 404")
	res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", bobTok, map[string]any{
		"pane": "w1:p1",
		"text": "hi",
	}, nil)
	mustStatus(t, res, http.StatusNotFound, "bob send alice -> 404")

	// 3. Valid token hitting 429 multiple times within 1 minute -> at most 1 DB audit entry per minute.
	// Note: the earlier 403 request consumed 1 of the 120 slots in this window.
	for i := 0; i < personalTokenRateLimit-1; i++ {
		res, _ = h.bearerDo("GET", "/api/v1/me", aliceReadTok, nil, nil)
		mustStatus(t, res, http.StatusOK, fmt.Sprintf("fill rate limit %d", i))
	}
	for i := 0; i < 5; i++ {
		res, _ = h.bearerDo("GET", "/api/v1/me", aliceReadTok, nil, nil)
		mustStatus(t, res, http.StatusTooManyRequests, fmt.Sprintf("429 burst %d", i))
	}

	// Count audit entries before 401 attempts.
	entriesBefore401, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 500})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	found403 := false
	found404Convo := false
	found404Send := false
	count429 := 0
	for _, e := range entriesBefore401 {
		var d map[string]any
		_ = json.Unmarshal(e.Detail, &d)
		tid, _ := d["token_id"].(float64)
		status, _ := d["status"].(float64)
		reason, _ := d["reason"].(string)
		if int64(tid) == aliceReadID && int(status) == http.StatusForbidden && reason == "insufficient_scope" {
			found403 = true
		}
		if int64(tid) == bobTokID && int(status) == http.StatusNotFound && e.Action == "api.v1.conversation" {
			found404Convo = true
		}
		if int64(tid) == bobTokID && int(status) == http.StatusNotFound && e.Action == "api.v1.send" {
			found404Send = true
		}
		if int64(tid) == aliceReadID && int(status) == http.StatusTooManyRequests && reason == "rate_limited" {
			count429++
		}
	}
	if !found403 {
		t.Fatal("missing DB audit entry for 403 insufficient_scope")
	}
	if !found404Convo || !found404Send {
		t.Fatalf("missing DB audit entry for 404 (convo=%v, send=%v)", found404Convo, found404Send)
	}
	if count429 != 1 {
		t.Fatalf("expected exactly 1 throttled DB audit entry for 429 within 1 minute, got %d", count429)
	}

	// 4. Unrecognized token (401) -> NO DB audit row written; slog Warn throttled to 1/IP/min with no token content.
	badTok := "crl_unknownsecret99999999999999999999"
	for i := 0; i < 4; i++ {
		res, _ = h.bearerDo("GET", "/api/v1/me", badTok, nil, nil)
		mustStatus(t, res, http.StatusUnauthorized, fmt.Sprintf("bad token %d", i))
	}
	entriesAfter401, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 500})
	if err != nil {
		t.Fatalf("ListAudit after 401: %v", err)
	}
	if len(entriesAfter401) != len(entriesBefore401) {
		t.Fatalf("401 requests wrote %d audit DB rows, want 0", len(entriesAfter401)-len(entriesBefore401))
	}
	warns := 0
	for _, rec := range logCap.snapshot() {
		if rec.Level == slog.LevelWarn && strings.Contains(rec.Msg, "unauthorized") {
			warns++
			if strings.Contains(rec.Msg, badTok) || strings.Contains(rec.Msg, "crl_") {
				t.Fatalf("401 slog message leaked token: %+v", rec)
			}
			for k, v := range rec.Attrs {
				if strings.Contains(v, badTok) || strings.Contains(v, "crl_") {
					t.Fatalf("401 slog attr %s leaked token: %q", k, v)
				}
			}
		}
	}
	if warns != 1 {
		t.Fatalf("expected 1 throttled slog Warn for 401 within 1 minute, got %d", warns)
	}

	// Advancing > 1 minute allows another throttled Warn log.
	now = now.Add(61 * time.Second)
	res, _ = h.bearerDo("GET", "/api/v1/me", badTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "bad token after 1m")
	warns = 0
	for _, rec := range logCap.snapshot() {
		if rec.Level == slog.LevelWarn && strings.Contains(rec.Msg, "unauthorized") {
			warns++
		}
	}
	if warns != 2 {
		t.Fatalf("expected 2nd slog Warn after 1 minute window, got %d", warns)
	}
}

// Item 6: /api/v1/sessions/{id}/conversation returns agent identity + opaque target;
// POST /send verifies optional target/conversation and returns 409 agent_changed on mismatch.
func TestV1ConversationTargetAndSendExpect(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	_, sessID := herdrReplyEnv(t, h, admin, hd)

	r := admin.do("POST", "/api/me/tokens", map[string]any{"name": "target-test", "scope": "write"})
	mustStatus(t, r, http.StatusCreated, "create token")
	tok := r.json()["token"].(string)

	sess, err := h.terms.Get(h.userID(admin), sessID)
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}
	key := convoStateKey(sess, "w1:p1")
	st := h.srv.convos.get(key)
	st.mu.Lock()
	st.pane = "w1:p1"
	st.agent = "opencode"
	st.reason = convoNoReader // skip both locateConvo (unlike convoNoLog) and log read
	st.located = time.Now()
	st.bind = &convoBind{
		Pane:    "w1:p1",
		PID:     4242,
		Start:   987654,
		Session: sidA,
		Agent:   "opencode",
	}
	st.mu.Unlock()
	st.done()

	// 1. GET /conversation returns agent, conversation, and opaque target (no pid/start exposed).
	res, _ := h.bearerDo("GET", "/api/v1/sessions/"+sessID+"/conversation?pane=w1:p1", tok, nil, nil)
	mustStatus(t, res, http.StatusOK, "v1 conversation")
	body := res.json()
	target1, _ := body["target"].(string)
	convo1, _ := body["conversation"].(string)
	agent1, _ := body["agent"].(string)
	if target1 == "" {
		t.Fatalf("expected non-empty target in v1 conversation response, got %s", res.Body)
	}
	if convo1 != sidA || agent1 != "opencode" {
		t.Fatalf("got agent=%q conversation=%q, want opencode/%s", agent1, convo1, sidA)
	}
	if strings.Contains(string(res.Body), "4242") || strings.Contains(string(res.Body), "987654") {
		t.Fatalf("internal PID or start time leaked in v1 conversation response: %s", res.Body)
	}

	// 2. Sending with an overly long target returns 400 bad_request.
	res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", tok, map[string]any{
		"pane":   "w1:p1",
		"text":   "hello",
		"target": strings.Repeat("a", 200),
	}, nil)
	mustStatus(t, res, http.StatusBadRequest, "oversized target -> 400")

	// 3. Sending with a wrong/tampered target returns 409 agent_changed.
	res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", tok, map[string]any{
		"pane":   "w1:p1",
		"text":   "hello",
		"target": "t1_wrongtargetvalue",
	}, nil)
	mustStatus(t, res, http.StatusConflict, "wrong target -> 409")
	if res.code() != "agent_changed" {
		t.Fatalf("code = %q, want agent_changed", res.code())
	}

	// 4. Sending with a mismatched conversation returns 409 agent_changed.
	res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", tok, map[string]any{
		"pane":         "w1:p1",
		"text":         "hello",
		"conversation": sidB,
	}, nil)
	mustStatus(t, res, http.StatusConflict, "wrong conversation -> 409")
	if res.code() != "agent_changed" {
		t.Fatalf("code = %q, want agent_changed", res.code())
	}

	// 5. When the pane's agent changes (new PID / new conversation), old target1 returns 409 agent_changed.
	st = h.srv.convos.get(key)
	st.mu.Lock()
	st.bind = &convoBind{
		Pane:    "w1:p1",
		PID:     5555,
		Start:   987654,
		Session: sidA,
		Agent:   "opencode",
	}
	st.located = time.Now()
	st.mu.Unlock()
	st.done()

	res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", tok, map[string]any{
		"pane":   "w1:p1",
		"text":   "hello",
		"target": target1,
	}, nil)
	mustStatus(t, res, http.StatusConflict, "changed PID with old target -> 409")
	if res.code() != "agent_changed" {
		t.Fatalf("code = %q, want agent_changed", res.code())
	}

	// 6. When the agent disappears while caller passed target, returns 409 agent_changed.
	st = h.srv.convos.get(key)
	st.mu.Lock()
	st.bind = nil
	st.reason = convoNoAgent
	st.located = time.Now()
	st.mu.Unlock()
	st.done()

	res, _ = h.bearerDo("POST", "/api/v1/sessions/"+sessID+"/send", tok, map[string]any{
		"pane":   "w1:p1",
		"text":   "hello",
		"target": target1,
	}, nil)
	mustStatus(t, res, http.StatusConflict, "agent gone with target -> 409")
	if res.code() != "agent_changed" {
		t.Fatalf("code = %q, want agent_changed", res.code())
	}
}

// Item 8: sessionGate (mfa_required, password_change_required) applies to Bearer tokens;
// user password change and admin password reset revoke all user tokens.
func TestV1AccountGatesAndPasswordRevocation(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceID := h.userID(alice)

	// Enable TOTP on admin so admin can turn on require_totp.
	r := admin.do("POST", "/api/me/totp/begin", map[string]any{"password": "root-password-1"})
	mustStatus(t, r, http.StatusOK, "admin totp begin")
	adminSec, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(r.json()["secret"].(string))
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, admin.do("POST", "/api/me/totp/enable", map[string]any{"code": auth.TOTPCode(adminSec, time.Now())}), http.StatusOK, "admin totp enable")

	// Alice creates a token before require_totp is enabled.
	r = alice.do("POST", "/api/me/tokens", map[string]any{"name": "alice-tok", "scope": "read"})
	mustStatus(t, r, http.StatusCreated, "alice create token")
	aliceTok := r.json()["token"].(string)
	aliceTokID := int64(r.json()["id"].(float64))

	res, _ := h.bearerDo("GET", "/api/v1/me", aliceTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "token works before require_totp")

	// Admin enables require_totp -> alice's token gets 403 mfa_required.
	mustStatus(t, admin.do("PUT", "/api/admin/security-policy", map[string]any{"require_totp": true}), http.StatusOK, "enable require_totp")
	res, _ = h.bearerDo("GET", "/api/v1/me", aliceTok, nil, nil)
	mustStatus(t, res, http.StatusForbidden, "token blocked by require_totp -> 403")
	if res.code() != "mfa_required" {
		t.Fatalf("code = %q, want mfa_required", res.code())
	}

	// Alice enables TOTP -> token works again.
	r = alice.do("POST", "/api/me/totp/begin", map[string]any{"password": "alice-password-1"})
	mustStatus(t, r, http.StatusOK, "alice totp begin")
	aliceSec, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(r.json()["secret"].(string))
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, alice.do("POST", "/api/me/totp/enable", map[string]any{"code": auth.TOTPCode(aliceSec, time.Now())}), http.StatusOK, "alice totp enable")
	res, _ = h.bearerDo("GET", "/api/v1/me", aliceTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "token works again after TOTP setup")

	// Disable require_totp for the remaining sub-checks.
	mustStatus(t, admin.do("PUT", "/api/admin/security-policy", map[string]any{"require_totp": false}), http.StatusOK, "disable require_totp")

	// User changes own password -> revokes all existing tokens of that user.
	mustStatus(t, alice.do("POST", "/api/me/password", map[string]any{
		"current": "alice-password-1",
		"next":    "alice-password-2",
	}), http.StatusOK, "alice change password")
	res, _ = h.bearerDo("GET", "/api/v1/me", aliceTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "token revoked after self password change -> 401")
	tokRow, err := h.store.PersonalAccessTokenByID(context.Background(), aliceTokID)
	if err != nil || tokRow.RevokedAt == nil {
		t.Fatalf("expected token to be marked revoked after password change, got %+v err=%v", tokRow, err)
	}

	// Alice creates a fresh token; admin resets alice's password -> revokes all tokens of alice.
	r = alice.do("POST", "/api/me/tokens", map[string]any{"name": "alice-tok-2", "scope": "read"})
	mustStatus(t, r, http.StatusCreated, "alice create token 2")
	aliceTok2 := r.json()["token"].(string)
	aliceTok2ID := int64(r.json()["id"].(float64))

	mustStatus(t, admin.do("POST", fmt.Sprintf("/api/admin/users/%d/password", aliceID), map[string]any{
		"password":    "alice-temp-pass-3",
		"must_change": true,
	}), http.StatusOK, "admin reset password")
	res, _ = h.bearerDo("GET", "/api/v1/me", aliceTok2, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "token revoked after admin password reset -> 401")
	tokRow2, err := h.store.PersonalAccessTokenByID(context.Background(), aliceTok2ID)
	if err != nil || tokRow2.RevokedAt == nil {
		t.Fatalf("expected token to be marked revoked after admin password reset, got %+v err=%v", tokRow2, err)
	}

	// If an active token exists for a user whose must_change_password=true, Bearer auth returns 403 password_change_required.
	rawGateTok, hashGateTok, prefGateTok, err := generatePersonalAccessToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.CreatePersonalAccessToken(context.Background(), aliceID, "gate-test", hashGateTok, prefGateTok, store.TokenScopeRead, nil); err != nil {
		t.Fatal(err)
	}
	res, _ = h.bearerDo("GET", "/api/v1/me", rawGateTok, nil, nil)
	mustStatus(t, res, http.StatusForbidden, "must_change_password user -> 403")
	if res.code() != "password_change_required" {
		t.Fatalf("code = %q, want password_change_required", res.code())
	}
}

// Item 9: Hard cap on tokenRateLimiter and tokenTouchTracker maps; purge stale first,
// then reject new tokens with 429 rather than growing past cap.
func TestV1TokenMemoryTableHardCaps(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	// 1. Rate limiter hard cap.
	rl := newTokenRateLimiterWithCap(personalTokenRateLimit, personalTokenRateWindow, 4)
	for id := int64(1); id <= 4; id++ {
		if ok, _ := rl.allow(id, now); !ok {
			t.Fatalf("token %d should be allowed while under cap", id)
		}
	}
	if ok, _ := rl.allow(5, now); ok {
		t.Fatal("5th distinct active token should be rate-limited when table is at hard cap")
	}
	if rl.size() > 4 {
		t.Fatalf("rate limiter grew past hard cap: size=%d", rl.size())
	}
	// Existing tracked token still allowed (within its per-token limit).
	if ok, _ := rl.allow(1, now); !ok {
		t.Fatal("existing token 1 should still be allowed within its limit")
	}
	// After window expires, purge clears stale entries and new token 5 succeeds.
	later := now.Add(personalTokenRateWindow + time.Second)
	if ok, _ := rl.allow(5, later); !ok {
		t.Fatal("token 5 should succeed after stale entries are purged")
	}
	if rl.size() > 4 {
		t.Fatalf("rate limiter size after purge = %d, want <= 4", rl.size())
	}

	// 2. Touch tracker hard cap.
	tt := newTokenTouchTrackerWithCap(4)
	for id := int64(1); id <= 4; id++ {
		touch, sat := tt.shouldTouch(id, now)
		if !touch || sat {
			t.Fatalf("token %d shouldTouch = (%v, %v), want (true, false)", id, touch, sat)
		}
	}
	touch, sat := tt.shouldTouch(5, now)
	if touch || !sat {
		t.Fatalf("5th active token shouldTouch = (%v, %v), want (false, true)", touch, sat)
	}
	if tt.size() > 4 {
		t.Fatalf("touch tracker grew past hard cap: size=%d", tt.size())
	}
	touch, sat = tt.shouldTouch(5, later)
	if !touch || sat {
		t.Fatalf("token 5 after purge shouldTouch = (%v, %v), want (true, false)", touch, sat)
	}

	// 3. End-to-end HTTP 429 when touch tracker is saturated for a new valid token.
	h := newHarness(t)
	h.srv.tokenNowFn = func() time.Time { return now }
	h.srv.tokenTouch = newTokenTouchTrackerWithCap(2)
	h.srv.tokenTouch.shouldTouch(9001, now)
	h.srv.tokenTouch.shouldTouch(9002, now)

	admin := h.admin()
	r := admin.do("POST", "/api/me/tokens", map[string]any{"name": "cap-tok", "scope": "read"})
	mustStatus(t, r, http.StatusCreated, "create token")
	tok := r.json()["token"].(string)

	res, _ := h.bearerDo("GET", "/api/v1/me", tok, nil, nil)
	mustStatus(t, res, http.StatusTooManyRequests, "saturated touch table -> 429")
	if res.code() != "rate_limited" {
		t.Fatalf("code = %q, want rate_limited", res.code())
	}
}

// Item 10: POST /api/me/tokens returns 403 tokens_disabled when global switch is off.
func TestCreateTokenBlockedWhenGloballyDisabled(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	// Disable personal access tokens globally.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{"personal_access_tokens": false},
	}), http.StatusOK, "disable personal_access_tokens")

	// Creating a token while disabled returns 403 tokens_disabled.
	r := alice.do("POST", "/api/me/tokens", map[string]any{
		"name":  "blocked-tok",
		"scope": "read",
	})
	mustStatus(t, r, http.StatusForbidden, "create token while disabled -> 403")
	if r.code() != "tokens_disabled" {
		t.Fatalf("code = %q, want tokens_disabled", r.code())
	}

	// Confirm no token was inserted.
	list, err := h.store.ListPersonalAccessTokensByUser(context.Background(), h.userID(alice))
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("expected 0 tokens created while disabled, got %d", len(list))
	}

	// Re-enabling allows creation again.
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{"personal_access_tokens": true},
	}), http.StatusOK, "re-enable personal_access_tokens")
	r = alice.do("POST", "/api/me/tokens", map[string]any{
		"name":  "allowed-tok",
		"scope": "read",
	})
	mustStatus(t, r, http.StatusCreated, "create token after re-enable -> 201")
}

// Round 3 Item 4: Stored expired or revoked tokens returning 401 write a throttled
// audit entry (at most 1 per token per minute) containing token_id, token_name, and reason.
func TestV1ExpiredAndRevokedTokenAuditThrottled(t *testing.T) {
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

	r := alice.do("POST", "/api/me/tokens", map[string]any{
		"name":            "exp-audit-tok",
		"scope":           "read",
		"expires_in_days": 30,
	})
	mustStatus(t, r, http.StatusCreated, "create expiring token")
	expTok := r.json()["token"].(string)
	expID := int64(r.json()["id"].(float64))

	r = alice.do("POST", "/api/me/tokens", map[string]any{
		"name":  "rev-audit-tok",
		"scope": "read",
	})
	mustStatus(t, r, http.StatusCreated, "create revocable token")
	revTok := r.json()["token"].(string)
	revID := int64(r.json()["id"].(float64))

	countAudit := func(wantID int64, wantName, wantReason string) int {
		entries, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 200})
		if err != nil {
			t.Fatalf("ListAudit: %v", err)
		}
		n := 0
		for _, e := range entries {
			if e.Action != "api.v1.denied" {
				continue
			}
			var d map[string]any
			_ = json.Unmarshal(e.Detail, &d)
			tid, _ := d["token_id"].(float64)
			tname, _ := d["token_name"].(string)
			status, _ := d["status"].(float64)
			reason, _ := d["reason"].(string)
			if int64(tid) == wantID && tname == wantName && int(status) == http.StatusUnauthorized && reason == wantReason {
				n++
			}
		}
		return n
	}

	// 1. Expired token -> 401; 3 requests within 1 minute produce exactly 1 audit entry.
	now = now.Add(31 * 24 * time.Hour)
	for i := 0; i < 3; i++ {
		res, _ := h.bearerDo("GET", "/api/v1/me", expTok, nil, nil)
		mustStatus(t, res, http.StatusUnauthorized, fmt.Sprintf("expired req %d", i))
	}
	if got := countAudit(expID, "exp-audit-tok", "token_expired"); got != 1 {
		t.Fatalf("expired token audit count within 1m = %d, want 1", got)
	}

	// Advancing > 1 minute allows a second throttled audit entry.
	now = now.Add(61 * time.Second)
	res, _ := h.bearerDo("GET", "/api/v1/me", expTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "expired req after 1m")
	if got := countAudit(expID, "exp-audit-tok", "token_expired"); got != 2 {
		t.Fatalf("expired token audit count after 1m = %d, want 2", got)
	}

	// 2. Revoked token -> 401; 3 requests within 1 minute produce exactly 1 audit entry.
	mustStatus(t, alice.do("DELETE", fmt.Sprintf("/api/me/tokens/%d", revID), nil), http.StatusOK, "revoke token")
	for i := 0; i < 3; i++ {
		res, _ := h.bearerDo("GET", "/api/v1/me", revTok, nil, nil)
		mustStatus(t, res, http.StatusUnauthorized, fmt.Sprintf("revoked req %d", i))
	}
	if got := countAudit(revID, "rev-audit-tok", "token_revoked"); got != 1 {
		t.Fatalf("revoked token audit count within 1m = %d, want 1", got)
	}

	// Advancing > 1 minute allows another audit entry for the revoked token.
	now = now.Add(61 * time.Second)
	res, _ = h.bearerDo("GET", "/api/v1/me", revTok, nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "revoked req after 1m")
	if got := countAudit(revID, "rev-audit-tok", "token_revoked"); got != 2 {
		t.Fatalf("revoked token audit count after 1m = %d, want 2", got)
	}
}

// Round 3 Item 6: POST /api/me/tokens re-checks cookie session and global switch after
// reading the request body, and enforces sessionGate (password_change_required, mfa_required).
func TestCreateTokenPostBodyRecheckAndAccountGates(t *testing.T) {
	t.Run("cookie_session_invalidated_after_body_read", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		alice1 := h.member(admin, "alice")
		aliceID := h.userID(alice1)
		alice2 := h.login("alice")

		// While alice1's create request finishes reading its body, alice2 changes password
		// (which invalidates alice1's cookie session).
		h.srv.afterCreateTokenBody = func() {
			h.srv.afterCreateTokenBody = nil
			mustStatus(t, alice2.do("POST", "/api/me/password", map[string]any{
				"current": "alice-password-1",
				"next":    "alice-password-2",
			}), http.StatusOK, "alice2 change password")
		}
		r := alice1.do("POST", "/api/me/tokens", map[string]any{
			"name":  "race-pw-tok",
			"scope": "read",
		})
		mustStatus(t, r, http.StatusUnauthorized, "invalidated session after body read -> 401")
		list, err := h.store.ListPersonalAccessTokensByUser(context.Background(), aliceID)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 0 {
			t.Fatalf("expected 0 tokens after session invalidation race, got %d", len(list))
		}

		// Also verify admin password reset with must_change=false invalidating the cookie session mid-body.
		alice3 := &client{h: h}
		mustStatus(t, alice3.do("POST", "/api/login", map[string]string{"username": "alice", "password": "alice-password-2"}), http.StatusOK, "login alice3")
		h.srv.afterCreateTokenBody = func() {
			h.srv.afterCreateTokenBody = nil
			mustStatus(t, admin.do("POST", fmt.Sprintf("/api/admin/users/%d/password", aliceID), map[string]any{
				"password":    "alice-password-3",
				"must_change": false,
			}), http.StatusOK, "admin reset password must_change=false")
		}
		r = alice3.do("POST", "/api/me/tokens", map[string]any{
			"name":  "race-reset-tok",
			"scope": "read",
		})
		mustStatus(t, r, http.StatusUnauthorized, "admin reset invalidated session after body read -> 401")
		list, err = h.store.ListPersonalAccessTokensByUser(context.Background(), aliceID)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 0 {
			t.Fatalf("expected 0 tokens after admin reset race, got %d", len(list))
		}
	})

	t.Run("global_switch_disabled_after_body_read", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		alice := h.member(admin, "alice")

		h.srv.afterCreateTokenBody = func() {
			h.srv.afterCreateTokenBody = nil
			mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
				"values": map[string]any{"personal_access_tokens": false},
			}), http.StatusOK, "disable personal_access_tokens mid-body")
		}
		r := alice.do("POST", "/api/me/tokens", map[string]any{
			"name":  "race-disabled-tok",
			"scope": "read",
		})
		mustStatus(t, r, http.StatusForbidden, "disabled switch after body read -> 403")
		if r.code() != "tokens_disabled" {
			t.Fatalf("code = %q, want tokens_disabled", r.code())
		}
		list, err := h.store.ListPersonalAccessTokensByUser(context.Background(), h.userID(alice))
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 0 {
			t.Fatalf("expected 0 tokens after global disable race, got %d", len(list))
		}
	})

	t.Run("account_gates_block_create_including_sso_and_mid_body", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		alice := h.member(admin, "alice")
		bob := h.member(admin, "bob")

		// Enable TOTP on admin so require_totp can be toggled.
		enableTOTP(t, admin, "root-password-1")

		// Create an SSO-logged-in user (carol) who has no local TOTP.
		// SSO browser sessions bypass guardRequest's require_totp check, so this
		// directly exercises apiCreateMyToken's sessionGate(ctx, u, "") check.
		carol, err := h.store.CreateSSOUser(context.Background(), &store.OIDCIdentity{
			Issuer: "https://idp.example.test", Subject: "sub-carol", UsernameHint: "carol", Email: "carol@example.test", Name: "Carol",
		}, "carol", "Carol", store.RoleMember)
		if err != nil {
			t.Fatal(err)
		}
		ssoTok, ssoHash, err := auth.NewToken()
		if err != nil {
			t.Fatal(err)
		}
		if err := h.store.CreateSSOLogin(context.Background(), ssoHash, carol.ID, "", "127.0.0.1", "test-ua", "https://idp.example.test", "sub-carol", "sid-1"); err != nil {
			t.Fatal(err)
		}
		carolClient := &client{h: h, cookie: ssoTok}

		// 1. Mid-body require_totp enable blocks bob's in-flight create with 403 mfa_required.
		h.srv.afterCreateTokenBody = func() {
			h.srv.afterCreateTokenBody = nil
			mustStatus(t, admin.do("PUT", "/api/admin/security-policy", map[string]any{"require_totp": true}), http.StatusOK, "enable require_totp mid-body")
		}
		r := bob.do("POST", "/api/me/tokens", map[string]any{"name": "bob-mfa-race", "scope": "read"})
		mustStatus(t, r, http.StatusForbidden, "mid-body require_totp -> 403")
		if r.code() != "mfa_required" {
			t.Fatalf("bob code = %q, want mfa_required", r.code())
		}

		// 2. SSO user without TOTP cannot create a token while require_totp is active -> 403 mfa_required.
		r = carolClient.do("POST", "/api/me/tokens", map[string]any{"name": "carol-sso-tok", "scope": "read"})
		mustStatus(t, r, http.StatusForbidden, "SSO user under require_totp -> 403")
		if r.code() != "mfa_required" {
			t.Fatalf("carol code = %q, want mfa_required", r.code())
		}
		carolList, err := h.store.ListPersonalAccessTokensByUser(context.Background(), carol.ID)
		if err != nil || len(carolList) != 0 {
			t.Fatalf("expected 0 tokens for carol, got %d err=%v", len(carolList), err)
		}

		// Turn off require_totp, then verify password_change_required blocks create.
		mustStatus(t, admin.do("PUT", "/api/admin/security-policy", map[string]any{"require_totp": false}), http.StatusOK, "disable require_totp")

		// 3. User with must_change_password=true gets 403 password_change_required.
		aliceID := h.userID(alice)
		mustStatus(t, admin.do("POST", fmt.Sprintf("/api/admin/users/%d/password", aliceID), map[string]any{
			"password":    "alice-temp-pw",
			"must_change": true,
		}), http.StatusOK, "reset alice with must_change=true")
		aliceTemp := &client{h: h}
		mustStatus(t, aliceTemp.do("POST", "/api/login", map[string]string{"username": "alice", "password": "alice-temp-pw"}), http.StatusOK, "login alice temp")
		r = aliceTemp.do("POST", "/api/me/tokens", map[string]any{"name": "alice-pw-gate", "scope": "read"})
		mustStatus(t, r, http.StatusForbidden, "must_change_password user create token -> 403")
		if r.code() != "password_change_required" {
			t.Fatalf("alice code = %q, want password_change_required", r.code())
		}
		aliceList, err := h.store.ListPersonalAccessTokensByUser(context.Background(), aliceID)
		if err != nil || len(aliceList) != 0 {
			t.Fatalf("expected 0 tokens for alice, got %d err=%v", len(aliceList), err)
		}
	})

	t.Run("disable_and_reenable_after_final_check_login_blocks_insert", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		alice := h.member(admin, "alice")
		aliceID := h.userID(alice)

		// Pause right after the last CheckLogin and right before the DB insert
		// transaction; admin disables AND re-enables alice in the meantime.
		// Because the insert transaction checks both account enabled AND the
		// initiating login session, the stale request must fail with 401 and
		// insert zero tokens.
		h.srv.beforeInsertToken = func() {
			h.srv.beforeInsertToken = nil
			mustStatus(t, admin.do("PUT", fmt.Sprintf("/api/admin/users/%d", aliceID), map[string]any{"disabled": true}), http.StatusOK, "disable alice after final CheckLogin")
			mustStatus(t, admin.do("PUT", fmt.Sprintf("/api/admin/users/%d", aliceID), map[string]any{"disabled": false}), http.StatusOK, "re-enable alice before insert")
		}
		r := alice.do("POST", "/api/me/tokens", map[string]any{"name": "post-check-race", "scope": "read"})
		mustStatus(t, r, http.StatusUnauthorized, "disable after CheckLogin -> 401")
		list, err := h.store.ListPersonalAccessTokensByUser(context.Background(), aliceID)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 0 {
			t.Fatalf("expected 0 tokens after post-CheckLogin disable race, got %d", len(list))
		}
	})
}
