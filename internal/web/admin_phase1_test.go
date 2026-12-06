package web

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/term"
)

func (c *client) doRaw(method, path string, body any) *http.Response {
	c.h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.h.ts.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", c.h.cfg.Origin())
	if c.cookie != "" {
		req.AddCookie(&http.Cookie{Name: c.h.srv.cookieName(), Value: c.cookie})
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.h.t.Fatal(err)
	}
	return res
}

func (c *client) dialWS(t *testing.T, path string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(c.h.ts.URL, "http") + path
	hdr := http.Header{
		"Origin": {c.h.cfg.Origin()},
		"Cookie": {c.h.srv.cookieName() + "=" + c.cookie},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	return conn
}

func readUntilState(t *testing.T, conn *websocket.Conn, timeout time.Duration) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for state frame: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var m map[string]any
		if json.Unmarshal(data, &m) == nil && m["t"] == "state" {
			return m
		}
	}
}

func TestAdminPhase1AccessControl(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	anon := &client{h: h}

	endpoints := []struct{ method, path string }{
		{"GET", "/api/admin/sessions"},
		{"POST", "/api/admin/sessions/fake-id/end"},
		{"GET", "/api/admin/invites"},
		{"POST", "/api/admin/invites/fake-id/revoke"},
		{"POST", "/api/admin/users/1/logout"},
		{"GET", "/api/admin/audit/export"},
	}
	for _, ep := range endpoints {
		mustStatus(t, anon.do(ep.method, ep.path, nil), http.StatusUnauthorized, "anon "+ep.method+" "+ep.path)
		mustStatus(t, bob.do(ep.method, ep.path, nil), http.StatusForbidden, "member "+ep.method+" "+ep.path)
	}
}

func TestAdminOnlineSessionsMetadataAndEnd(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	srv := h.sshServer(t.TempDir())

	r := bob.do("POST", "/api/hosts", map[string]any{
		"name": "bob-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create host")
	hostID := r.json()["id"].(float64)

	r = bob.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "shell"}})
	mustStatus(t, r, 201, "open bob session")
	sid := r.json()["id"].(string)

	// Upload a screen preview to make sure admin session list never leaks it.
	mustStatus(t, bob.do("PUT", "/api/sessions/"+sid+"/preview", map[string]any{
		"cols": 80, "lines": []string{"SECRET_TERMINAL_OUTPUT_LINE"},
	}), 204, "put preview")

	// Admin must NOT be able to view or attach to bob's terminal content.
	mustStatus(t, admin.do("GET", "/api/sessions/"+sid+"/preview", nil), 404, "admin cannot read preview")
	mustStatus(t, admin.do("GET", "/api/sessions/"+sid+"/ws", nil), 404, "admin cannot open ws")

	// List online sessions: strictly metadata only, zero terminal content fields.
	r = admin.do("GET", "/api/admin/sessions", nil)
	mustStatus(t, r, 200, "admin list sessions")
	if strings.Contains(string(r.Body), "SECRET_TERMINAL_OUTPUT_LINE") {
		t.Fatalf("admin sessions leaked terminal content: %s", r.Body)
	}
	var list []map[string]any
	if err := json.Unmarshal(r.Body, &list); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 online session, got %d: %s", len(list), r.Body)
	}
	allowed := map[string]bool{
		"id": true, "user_id": true, "username": true, "user_display_name": true,
		"user_avatar_at": true, "host_name": true, "persistence": true,
		"mux_session": true, "created_at": true, "last_activity_at": true,
		"state": true, "reconnect_attempt": true, // connection state, not terminal content
	}
	for k := range list[0] {
		if !allowed[k] {
			t.Errorf("unexpected field %q in admin session metadata (must not leak terminal content): %s", k, r.Body)
		}
	}
	if list[0]["username"] != "bob" || list[0]["host_name"] != "bob-box" || list[0]["persistence"] != "none" {
		t.Fatalf("unexpected session metadata: %v", list[0])
	}
	if list[0]["created_at"].(float64) <= 0 || list[0]["last_activity_at"].(float64) <= 0 {
		t.Fatalf("missing timestamps in session metadata: %v", list[0])
	}

	// Connect bob's terminal WebSocket, then have admin end bob's session.
	conn := bob.dialWS(t, "/api/sessions/"+sid+"/ws")
	// Wait for initial live marker before ending.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			cancel()
			t.Fatalf("waiting for live: %v", err)
		}
		if typ == websocket.MessageText && strings.Contains(string(data), `"t":"live"`) {
			break
		}
	}
	cancel()

	mustStatus(t, admin.do("POST", "/api/admin/sessions/"+sid+"/end", nil), 200, "admin end session")

	state := readUntilState(t, conn, 5*time.Second)
	if state["state"] != term.StateClosed || state["reason"] != term.ReasonAdminEnded {
		t.Fatalf("expected closed with %q, got %v", term.ReasonAdminEnded, state)
	}

	// Returning tab also sees ReasonAdminEnded.
	conn2 := bob.dialWS(t, "/api/sessions/"+sid+"/ws")
	state2 := readUntilState(t, conn2, 5*time.Second)
	if state2["state"] != term.StateClosed || state2["reason"] != term.ReasonAdminEnded {
		t.Fatalf("returning tab expected %q, got %v", term.ReasonAdminEnded, state2)
	}

	// No longer listed as online, and ending again returns 404.
	r = admin.do("GET", "/api/admin/sessions", nil)
	mustStatus(t, r, 200, "list sessions after end")
	if strings.TrimSpace(string(r.Body)) != "[]" {
		t.Fatalf("expected empty online sessions after end, got %s", r.Body)
	}
	mustStatus(t, admin.do("POST", "/api/admin/sessions/"+sid+"/end", nil), 404, "end already-ended session")

	// Audit log records session.admin_end.
	r = admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, r, 200, "audit")
	if !strings.Contains(string(r.Body), `"session.admin_end"`) || !strings.Contains(string(r.Body), `"bob"`) {
		t.Fatalf("audit missing session.admin_end: %s", r.Body)
	}
}

func TestAdminEndTmuxAndHerdrSessions(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	fx := fakeMuxEndHost(t, h, bob)

	// Bob opens tmux "work" and herdr "lab".
	r := bob.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "bob open tmux")
	tmuxSID := r.json()["id"].(string)

	r = bob.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "herdr", "name": "lab"},
	})
	mustStatus(t, r, 201, "bob open herdr")
	herdrSID := r.json()["id"].(string)

	tmuxConn := bob.dialWS(t, "/api/sessions/"+tmuxSID+"/ws")
	herdrConn := bob.dialWS(t, "/api/sessions/"+herdrSID+"/ws")

	mustStatus(t, admin.do("POST", "/api/admin/sessions/"+tmuxSID+"/end", nil), 200, "admin end tmux")
	waitForLogContains(t, fx.logFile, "tmux kill-session -t $7")
	st1 := readUntilState(t, tmuxConn, 5*time.Second)
	if st1["reason"] != term.ReasonAdminEnded {
		t.Fatalf("tmux ws reason = %v, want %q", st1, term.ReasonAdminEnded)
	}

	mustStatus(t, admin.do("POST", "/api/admin/sessions/"+herdrSID+"/end", nil), 200, "admin end herdr")
	waitForLogContains(t, fx.logFile, "herdr session=lab server stop")
	st2 := readUntilState(t, herdrConn, 5*time.Second)
	if st2["reason"] != term.ReasonAdminEnded {
		t.Fatalf("herdr ws reason = %v, want %q", st2, term.ReasonAdminEnded)
	}
}

func TestAdminInvitesListAndRevoke(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	// 1. Create an invite and redeem it ("used").
	r := admin.do("POST", "/api/admin/invites", map[string]any{"role": "member", "note": "used-one", "ttl_hours": 24})
	mustStatus(t, r, 200, "create used invite")
	usedID := r.json()["id"].(string)
	usedURL := r.json()["url"].(string)
	usedTok := usedURL[strings.LastIndex(usedURL, "/")+1:]
	usedClient := &client{h: h}
	mustStatus(t, usedClient.do("POST", "/api/invites/"+usedTok+"/redeem", map[string]string{
		"username": "carol", "password": "carol-password-1",
	}), 200, "redeem invite")

	// 2. Create an invite that will expire ("expired") by inserting directly with past expiry.
	expTok, expHash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	adminID := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	expID, err := h.store.CreateInvite(context.Background(), expHash, "member", "expired-one", adminID, time.Now().Add(-time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}

	// 3. Create an active invite ("unused") and then revoke it ("revoked").
	r = admin.do("POST", "/api/admin/invites", map[string]any{"role": "admin", "note": "revoke-me", "ttl_hours": 72})
	mustStatus(t, r, 200, "create active invite")
	activeID := r.json()["id"].(string)
	activeURL := r.json()["url"].(string)
	activeTok := activeURL[strings.LastIndex(activeURL, "/")+1:]

	// List invites: tokens and hashes must NEVER appear.
	r = admin.do("GET", "/api/admin/invites", nil)
	mustStatus(t, r, 200, "list invites")
	body := string(r.Body)
	for _, secret := range []string{usedTok, auth.HashToken(usedTok), expTok, expHash, activeTok, auth.HashToken(activeTok)} {
		if strings.Contains(body, secret) {
			t.Fatalf("invite list leaked token/hash %q: %s", secret, body)
		}
	}
	var listed []map[string]any
	if err := json.Unmarshal(r.Body, &listed); err != nil {
		t.Fatalf("decode invites: %v", err)
	}
	byID := map[string]map[string]any{}
	for _, item := range listed {
		byID[item["id"].(string)] = item
	}
	if byID[usedID]["status"] != "used" || byID[expID]["status"] != "expired" || byID[activeID]["status"] != "unused" {
		t.Fatalf("unexpected statuses: used=%v exp=%v active=%v", byID[usedID]["status"], byID[expID]["status"], byID[activeID]["status"])
	}

	// Cannot revoke used, expired, or missing invites.
	mustStatus(t, admin.do("POST", "/api/admin/invites/"+usedID+"/revoke", nil), 409, "revoke used")
	mustStatus(t, admin.do("POST", "/api/admin/invites/"+expID+"/revoke", nil), 409, "revoke expired")
	mustStatus(t, admin.do("POST", "/api/admin/invites/nonexistent/revoke", nil), 404, "revoke missing")

	// Before revoke, active invite info works.
	anon := &client{h: h}
	mustStatus(t, anon.do("GET", "/api/invites/"+activeTok, nil), 200, "active invite info")

	// Revoke active invite.
	mustStatus(t, admin.do("POST", "/api/admin/invites/"+activeID+"/revoke", nil), 200, "revoke active")
	// Revoking again returns 409.
	mustStatus(t, admin.do("POST", "/api/admin/invites/"+activeID+"/revoke", nil), 409, "revoke twice")

	// After revoke, info and redeem both fail with bad_invite.
	r = anon.do("GET", "/api/invites/"+activeTok, nil)
	if r.Status != 404 || r.code() != "bad_invite" {
		t.Fatalf("revoked invite info: %d %s", r.Status, r.Body)
	}
	r = anon.do("POST", "/api/invites/"+activeTok+"/redeem", map[string]string{
		"username": "lateuser", "password": "late-password-1",
	})
	if r.Status != 404 || r.code() != "bad_invite" {
		t.Fatalf("revoked invite redeem: %d %s", r.Status, r.Body)
	}

	// Status in list is now "revoked".
	r = admin.do("GET", "/api/admin/invites", nil)
	mustStatus(t, r, 200, "list after revoke")
	listed = nil
	_ = json.Unmarshal(r.Body, &listed)
	for _, item := range listed {
		if item["id"] == activeID && item["status"] != "revoked" {
			t.Fatalf("expected revoked status, got %v", item["status"])
		}
	}

	// Audit log contains invite.revoke.
	r = admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, r, 200, "audit")
	if !strings.Contains(string(r.Body), `"invite.revoke"`) {
		t.Fatalf("audit missing invite.revoke: %s", r.Body)
	}
}

func TestAdminInvitesStatusFilterAndCap(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	ctx := context.Background()
	adminID := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// Create one older unused invite first, then 6 newer expired invites, 1 used, 1 revoked.
	_, uHash, _ := auth.NewToken()
	unusedID, err := h.store.CreateInvite(ctx, uHash, "member", "old-unused", adminID, time.Now().Add(24*time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}

	r := admin.do("POST", "/api/admin/invites", map[string]any{"role": "member", "note": "to-revoke", "ttl_hours": 24})
	mustStatus(t, r, 200, "create revoke target")
	revokedID := r.json()["id"].(string)
	mustStatus(t, admin.do("POST", "/api/admin/invites/"+revokedID+"/revoke", nil), 200, "revoke")

	r = admin.do("POST", "/api/admin/invites", map[string]any{"role": "member", "note": "to-use", "ttl_hours": 24})
	mustStatus(t, r, 200, "create used target")
	usedID := r.json()["id"].(string)
	usedURL := r.json()["url"].(string)
	usedTok := usedURL[strings.LastIndex(usedURL, "/")+1:]
	mustStatus(t, (&client{h: h}).do("POST", "/api/invites/"+usedTok+"/redeem", map[string]string{
		"username": "dana", "password": "dana-password-1",
	}), 200, "redeem")

	for i := 0; i < 6; i++ {
		_, eHash, _ := auth.NewToken()
		if _, err := h.store.CreateInvite(ctx, eHash, "member", "exp-"+strconv.Itoa(i), adminID, time.Now().Add(-time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
	}

	// Invalid query parameters rejected.
	mustStatus(t, admin.do("GET", "/api/admin/invites?status=bogus", nil), 400, "bad status")
	mustStatus(t, admin.do("GET", "/api/admin/invites?limit=0", nil), 400, "zero limit")
	mustStatus(t, admin.do("GET", "/api/admin/invites?limit=abc", nil), 400, "non-int limit")

	// Status filters return exact sets.
	decode := func(path string) []map[string]any {
		t.Helper()
		res := admin.do("GET", path, nil)
		mustStatus(t, res, 200, path)
		var out []map[string]any
		if err := json.Unmarshal(res.Body, &out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}
	if got := decode("/api/admin/invites?status=unused"); len(got) != 1 || got[0]["id"] != unusedID {
		t.Fatalf("status=unused: got %v, want [%s]", got, unusedID)
	}
	if got := decode("/api/admin/invites?status=used"); len(got) != 1 || got[0]["id"] != usedID {
		t.Fatalf("status=used: got %v, want [%s]", got, usedID)
	}
	if got := decode("/api/admin/invites?status=revoked"); len(got) != 1 || got[0]["id"] != revokedID {
		t.Fatalf("status=revoked: got %v, want [%s]", got, revokedID)
	}
	if got := decode("/api/admin/invites?status=expired"); len(got) != 6 {
		t.Fatalf("status=expired: got %d, want 6", len(got))
	}

	// Cap enforcement: lower adminInvitesMaxRows to 5; total list caps at 5 even
	// if client asks for limit=100, while status=unused still finds the older unused row.
	prevCap := adminInvitesMaxRows
	adminInvitesMaxRows = 5
	t.Cleanup(func() { adminInvitesMaxRows = prevCap })

	if got := decode("/api/admin/invites"); len(got) != 5 {
		t.Fatalf("capped list: got %d, want 5", len(got))
	}
	if got := decode("/api/admin/invites?limit=100"); len(got) != 5 {
		t.Fatalf("capped limit=100: got %d, want 5", len(got))
	}
	if got := decode("/api/admin/invites?limit=2"); len(got) != 2 {
		t.Fatalf("smaller limit=2: got %d, want 2", len(got))
	}
	if got := decode("/api/admin/invites?status=unused"); len(got) != 1 || got[0]["id"] != unusedID {
		t.Fatalf("status=unused under cap: got %v, want [%s]", got, unusedID)
	}
}

func TestAdminLogoutAllDevicesKeepsSessionsAlive(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob1 := h.member(admin, "bob")
	bobID := int64(bob1.do("GET", "/api/me", nil).json()["id"].(float64))

	// Bob signs in on a second device.
	bob2 := &client{h: h}
	mustStatus(t, bob2.do("POST", "/api/login", map[string]string{"username": "bob", "password": "bob-password-1"}), 200, "bob2 login")

	// Bob opens a terminal session and connects a WebSocket.
	srv := h.sshServer(t.TempDir())
	r := bob1.do("POST", "/api/hosts", map[string]any{
		"name": "bob-dev", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "bob host")
	hostID := r.json()["id"].(float64)
	r = bob1.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "shell"}})
	mustStatus(t, r, 201, "bob session")
	sid := r.json()["id"].(string)

	wsConn := bob1.dialWS(t, "/api/sessions/"+sid+"/ws")
	// Wait for hello/live so the socket is tracked.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	for {
		typ, data, err := wsConn.Read(ctx)
		if err != nil {
			cancel()
			t.Fatalf("ws read before logout: %v", err)
		}
		if typ == websocket.MessageText && strings.Contains(string(data), `"t":"live"`) {
			break
		}
	}
	cancel()

	// Admin signs bob out of all devices.
	r = admin.do("POST", "/api/admin/users/"+strconv.FormatInt(bobID, 10)+"/logout", nil)
	mustStatus(t, r, 200, "admin logout bob")
	if r.json()["revoked"].(float64) < 2 {
		t.Fatalf("expected >= 2 logins revoked, got %s", r.Body)
	}

	// Both old cookies immediately fail with 401.
	mustStatus(t, bob1.do("GET", "/api/me", nil), 401, "bob1 invalidated")
	mustStatus(t, bob2.do("GET", "/api/me", nil), 401, "bob2 invalidated")

	// Existing WS closes (detached), NOT session-ended.
	// Drain any already-buffered frames (such as size/output) until close.
	rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
	var wsErr error
	for {
		typ, data, err := wsConn.Read(rctx)
		if err != nil {
			wsErr = err
			break
		}
		if typ == websocket.MessageText && strings.Contains(string(data), `"t":"state"`) {
			rcancel()
			t.Fatalf("unexpected session-end state frame on logout-all: %s", data)
		}
	}
	rcancel()
	if wsErr == nil || errors.Is(wsErr, context.DeadlineExceeded) {
		t.Fatalf("expected bob1 websocket to close after logout-all, err=%v", wsErr)
	}

	// Account is NOT disabled, and running session is STILL running!
	sess, err := h.terms.Get(bobID, sid)
	if err != nil || sess.State() != term.StateRunning {
		t.Fatalf("expected bob's session to stay running after logout-all, err=%v state=%v", err, sess)
	}

	// Bob signs back in and reattaches to the exact same running session.
	bob3 := &client{h: h}
	mustStatus(t, bob3.do("POST", "/api/login", map[string]string{"username": "bob", "password": "bob-password-1"}), 200, "bob re-login")
	r = bob3.do("GET", "/api/sessions", nil)
	mustStatus(t, r, 200, "bob list sessions")
	if !strings.Contains(string(r.Body), sid) {
		t.Fatalf("bob cannot see running session %s after re-login: %s", sid, r.Body)
	}

	// Audit log contains user.logout_all.
	r = admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, r, 200, "audit")
	if !strings.Contains(string(r.Body), `"user.logout_all"`) {
		t.Fatalf("audit missing user.logout_all: %s", r.Body)
	}

	// Admin executes logout-all on self: current cookie is invalidated too,
	// while admin's own session stays running and admin can sign back in.
	adminID := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	res := admin.doRaw("POST", "/api/admin/users/"+strconv.FormatInt(adminID, 10)+"/logout", nil)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("admin self logout: %d", res.StatusCode)
	}
	mustStatus(t, admin.do("GET", "/api/me", nil), 401, "admin old cookie invalidated after self logout")
}

func TestAdminAuditTimeFilterAndCSVExport(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	ctx := context.Background()

	// Seed audit rows at controlled timestamps plus formula-injection payloads.
	t1 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)

	h.store.SetClock(func() time.Time { return t1 })
	_ = h.store.Audit(ctx, nil, "=evil_user", "login.failed", "=CMD|' /C calc'!A0", "1.2.3.4", map[string]any{"as": "test"})

	h.store.SetClock(func() time.Time { return t2 })
	for i := 0; i < 110; i++ {
		target := "host-" + strconv.Itoa(i)
		switch i {
		case 0:
			target = "+1+1"
		case 1:
			target = "-2+3"
		case 2:
			target = "@SUM(A1:A2)"
		case 3:
			target = " =leading_space"
		case 4:
			target = "\t=tab_prefix"
		}
		_ = h.store.Audit(ctx, nil, "alice", "host.test", target, "10.0.0.1", map[string]any{"i": i})
	}

	h.store.SetClock(func() time.Time { return t3 })
	_ = h.store.Audit(ctx, nil, "bob", "session.open", "prod-box", "10.0.0.2", nil)
	h.store.SetClock(nil)

	// 1. Time range filter on JSON list: only t2 rows (100 per page).
	from := strconv.FormatInt(t2.Add(-time.Hour).Unix(), 10)
	to := strconv.FormatInt(t2.Add(time.Hour).Unix(), 10)
	r := admin.do("GET", "/api/admin/audit?from="+from+"&to="+to, nil)
	mustStatus(t, r, 200, "audit list time range")
	var page []map[string]any
	if err := json.Unmarshal(r.Body, &page); err != nil {
		t.Fatalf("decode audit: %v", err)
	}
	if len(page) != 100 {
		t.Fatalf("expected 100 rows on page 1, got %d", len(page))
	}

	// 2. CSV export returns ALL 110 matching rows (not capped at 100-row page),
	// with UTF-8 BOM, dated filename, and formula injection escaping.
	res := admin.doRaw("GET", "/api/admin/audit/export?from="+from+"&to="+to, nil)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("export status %d: %s", res.StatusCode, raw)
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/csv") {
		t.Fatalf("unexpected content-type: %s", res.Header.Get("Content-Type"))
	}
	cd := res.Header.Get("Content-Disposition")
	if !strings.Contains(cd, "corral-audit-") || !strings.Contains(cd, ".csv") {
		t.Fatalf("unexpected content-disposition: %s", cd)
	}
	if res.Header.Get("X-Corral-Audit-Truncated") != "false" {
		t.Fatalf("expected X-Corral-Audit-Truncated=false, got %q", res.Header.Get("X-Corral-Audit-Truncated"))
	}
	if !bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("expected UTF-8 BOM at start of CSV")
	}
	rows, err := csv.NewReader(bytes.NewReader(raw[3:])).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(rows) != 111 { // 1 header + 110 data rows
		t.Fatalf("expected 111 csv rows (header + 110), got %d", len(rows))
	}
	seen := map[string]bool{}
	for _, row := range rows[1:] {
		seen[row[5]] = true // target column
	}
	for _, want := range []string{"'+1+1", "'-2+3", "'@SUM(A1:A2)", "' =leading_space", "'\t=tab_prefix"} {
		if !seen[want] {
			t.Errorf("CSV missing formula-escaped target %q", want)
		}
	}

	// Also verify '=' in username and target is escaped on full export.
	resEq := admin.doRaw("GET", "/api/admin/audit/export?from="+strconv.FormatInt(t1.Add(-time.Minute).Unix(), 10)+"&to="+strconv.FormatInt(t1.Add(time.Minute).Unix(), 10), nil)
	rawEq, _ := io.ReadAll(resEq.Body)
	resEq.Body.Close()
	rowsEq, err := csv.NewReader(bytes.NewReader(rawEq[3:])).ReadAll()
	if err != nil || len(rowsEq) != 2 {
		t.Fatalf("parse t1 csv: err=%v rows=%v", err, rowsEq)
	}
	if rowsEq[1][3] != "'=evil_user" || rowsEq[1][5] != "'=CMD|' /C calc'!A0" {
		t.Fatalf("expected '=' cells escaped, got user=%q target=%q", rowsEq[1][3], rowsEq[1][5])
	}

	// 3. Export row limit truncation check.
	prevMax := auditExportMaxRows
	auditExportMaxRows = 5
	t.Cleanup(func() { auditExportMaxRows = prevMax })

	resLim := admin.doRaw("GET", "/api/admin/audit/export?from="+from+"&to="+to, nil)
	rawLim, _ := io.ReadAll(resLim.Body)
	resLim.Body.Close()
	if resLim.StatusCode != 200 {
		t.Fatalf("limited export status: %d", resLim.StatusCode)
	}
	if resLim.Header.Get("X-Corral-Audit-Truncated") != "true" || resLim.Header.Get("X-Corral-Audit-Limit") != "5" {
		t.Fatalf("unexpected truncation headers: truncated=%q limit=%q", resLim.Header.Get("X-Corral-Audit-Truncated"), resLim.Header.Get("X-Corral-Audit-Limit"))
	}
	rowsLim, err := csv.NewReader(bytes.NewReader(rawLim[3:])).ReadAll()
	if err != nil {
		t.Fatalf("parse limited csv: %v", err)
	}
	if len(rowsLim) != 6 { // 1 header + 5 rows
		t.Fatalf("expected 6 rows (header + 5), got %d", len(rowsLim))
	}

	// 4. Audit log records admin.audit_export.
	r = admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, r, 200, "audit list")
	if !strings.Contains(string(r.Body), `"admin.audit_export"`) {
		t.Fatalf("audit missing admin.audit_export: %s", r.Body)
	}
}

type blockingResponseWriter struct {
	hdr     http.Header
	status  int
	buf     bytes.Buffer
	once    sync.Once
	started chan struct{}
	unblock chan struct{}
}

func (b *blockingResponseWriter) Header() http.Header { return b.hdr }
func (b *blockingResponseWriter) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}
func (b *blockingResponseWriter) Write(p []byte) (int, error) {
	b.once.Do(func() {
		close(b.started)
		<-b.unblock
	})
	return b.buf.Write(p)
}

func TestAdminAuditExportDoesNotBlockDBWhileWritingResponse(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		_ = h.store.Audit(ctx, nil, "alice", "host.test", "box-"+strconv.Itoa(i), "127.0.0.1", nil)
	}

	bw := &blockingResponseWriter{
		hdr:     http.Header{},
		started: make(chan struct{}),
		unblock: make(chan struct{}),
	}
	req := httptest.NewRequest("GET", h.ts.URL+"/api/admin/audit/export", nil)
	req.Header.Set("Origin", h.cfg.Origin())
	req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: admin.cookie})

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.srv.Handler().ServeHTTP(bw, req)
	}()

	select {
	case <-bw.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for export to begin writing response")
	}

	// While the export response writer is blocked, DB reads, DB writes, and
	// authenticated HTTP requests must not be blocked on the single SQLite conn.
	qctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := h.store.ListUsers(qctx); err != nil {
		close(bw.unblock)
		t.Fatalf("ListUsers blocked during export write: %v", err)
	}
	if err := h.store.Audit(qctx, nil, "concurrent", "host.test", "live", "127.0.0.1", nil); err != nil {
		close(bw.unblock)
		t.Fatalf("Audit write blocked during export write: %v", err)
	}
	mustStatus(t, admin.do("GET", "/api/me", nil), 200, "GET /api/me during blocked export")

	close(bw.unblock)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("export handler did not finish after unblock")
	}
	if bw.status != 200 {
		t.Fatalf("export status = %d, want 200", bw.status)
	}
	rows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(bw.buf.Bytes(), []byte{0xEF, 0xBB, 0xBF}))).ReadAll()
	if err != nil || len(rows) < 21 {
		t.Fatalf("unexpected CSV rows after unblock: err=%v len=%d", err, len(rows))
	}
}

func TestAdminAuditExportExactBoundaryAndConcurrentInsert(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	ctx := context.Background()

	prevMax := auditExportMaxRows
	auditExportMaxRows = 5
	t.Cleanup(func() { auditExportMaxRows = prevMax })

	winStart := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	h.store.SetClock(func() time.Time { return winStart })
	for i := 0; i < 5; i++ {
		_ = h.store.Audit(ctx, nil, "alice", "host.test", "exact-"+strconv.Itoa(i), "10.0.0.1", nil)
	}
	h.store.SetClock(nil)

	from := strconv.FormatInt(winStart.Add(-time.Minute).Unix(), 10)
	to := strconv.FormatInt(winStart.Add(time.Minute).Unix(), 10)
	exportPath := "/api/admin/audit/export?from=" + from + "&to=" + to

	latestExportAudit := func() map[string]any {
		t.Helper()
		entries, err := h.store.ListAudit(ctx, storeAuditQuery())
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Action == "admin.audit_export" {
				var d map[string]any
				_ = json.Unmarshal(e.Detail, &d)
				return d
			}
		}
		t.Fatal("missing admin.audit_export audit entry")
		return nil
	}

	// 1. Exactly equal to limit (5 rows): truncated=false in header & audit, 5 CSV data rows.
	res := admin.doRaw("GET", exportPath, nil)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("X-Corral-Audit-Truncated") != "false" {
		t.Fatalf("exact limit: status=%d truncated=%q", res.StatusCode, res.Header.Get("X-Corral-Audit-Truncated"))
	}
	rows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))).ReadAll()
	if err != nil || len(rows) != 6 {
		t.Fatalf("exact limit CSV: err=%v len=%d", err, len(rows))
	}
	d := latestExportAudit()
	if d["truncated"] != false || d["rows"].(float64) != 5 {
		t.Fatalf("exact limit audit mismatch: %v", d)
	}

	// 2. Limit + 1 (6 rows): truncated=true in header & audit, 5 CSV data rows.
	h.store.SetClock(func() time.Time { return winStart })
	_ = h.store.Audit(ctx, nil, "alice", "host.test", "overflow-6", "10.0.0.1", nil)
	h.store.SetClock(nil)

	res = admin.doRaw("GET", exportPath, nil)
	raw, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("X-Corral-Audit-Truncated") != "true" {
		t.Fatalf("limit+1: status=%d truncated=%q", res.StatusCode, res.Header.Get("X-Corral-Audit-Truncated"))
	}
	rows, err = csv.NewReader(bytes.NewReader(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))).ReadAll()
	if err != nil || len(rows) != 6 {
		t.Fatalf("limit+1 CSV: err=%v len=%d", err, len(rows))
	}
	d = latestExportAudit()
	if d["truncated"] != true || d["rows"].(float64) != 5 {
		t.Fatalf("limit+1 audit mismatch: %v", d)
	}

	// 3. Concurrent inserts while exporting: header must never report truncated=false
	// when older matching rows exist beyond the exported 5 rows.
	winConc := time.Date(2026, 10, 2, 10, 0, 0, 0, time.UTC)
	fromC := strconv.FormatInt(winConc.Add(-time.Minute).Unix(), 10)
	toC := strconv.FormatInt(winConc.Add(time.Minute).Unix(), 10)
	concPath := "/api/admin/audit/export?from=" + fromC + "&to=" + toC
	h.store.SetClock(func() time.Time { return winConc })
	defer h.store.SetClock(nil)

	for i := 0; i < 4; i++ {
		_ = h.store.Audit(ctx, nil, "alice", "host.test", "seed-"+strconv.Itoa(i), "10.0.0.1", nil)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			_ = h.store.Audit(ctx, nil, "alice", "host.test", "conc-"+strconv.Itoa(i), "10.0.0.1", nil)
		}
	}()
	for i := 0; i < 15; i++ {
		resC := admin.doRaw("GET", concPath, nil)
		rawC, _ := io.ReadAll(resC.Body)
		resC.Body.Close()
		if resC.StatusCode != 200 {
			t.Fatalf("concurrent export %d: status=%d", i, resC.StatusCode)
		}
		truncHdr := resC.Header.Get("X-Corral-Audit-Truncated") == "true"
		csvRows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(rawC, []byte{0xEF, 0xBB, 0xBF}))).ReadAll()
		if err != nil {
			t.Fatalf("concurrent export %d csv: %v", i, err)
		}
		dataRows := csvRows[1:]
		if len(dataRows) > 5 {
			t.Fatalf("concurrent export %d exceeded cap: %d rows", i, len(dataRows))
		}
		if len(dataRows) == 5 {
			oldestID, _ := strconv.ParseInt(dataRows[len(dataRows)-1][0], 10, 64)
			older, err := h.store.ListAudit(ctx, storeAuditQuery())
			if err != nil {
				t.Fatal(err)
			}
			hasOlderInWin := false
			for _, e := range older {
				if e.TS >= winConc.Add(-time.Minute).Unix() && e.TS < winConc.Add(time.Minute).Unix() && e.ID < oldestID {
					hasOlderInWin = true
					break
				}
			}
			if hasOlderInWin != truncHdr {
				t.Fatalf("concurrent export %d mismatch: hasOlderInWin=%v header truncated=%v", i, hasOlderInWin, truncHdr)
			}
		}
	}
	wg.Wait()
}

func TestAdminRevokeInviteAuditsAfterRequestCancel(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	r := admin.do("POST", "/api/admin/invites", map[string]any{"role": "member", "note": "cancel-after-commit", "ttl_hours": 24})
	mustStatus(t, r, 200, "create invite")
	invID := r.json()["id"].(string)

	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.srv.afterRevokeInvite = func() {
		cancel()
	}
	t.Cleanup(func() { h.srv.afterRevokeInvite = nil })

	req := httptest.NewRequest("POST", h.ts.URL+"/api/admin/invites/"+invID+"/revoke", nil).WithContext(reqCtx)
	req.Header.Set("Origin", h.cfg.Origin())
	req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: admin.cookie})
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, req)

	// Invite must be revoked in DB, and audit record must have been persisted
	// despite the request context being canceled right after commit.
	inv, err := h.store.InviteByID(context.Background(), invID)
	if err != nil || inv.RevokedAt == 0 {
		t.Fatalf("expected invite revoked, got inv=%+v err=%v", inv, err)
	}
	entries, err := h.store.ListAudit(context.Background(), storeAuditQuery())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Action == "invite.revoke" && strings.Contains(string(e.Detail), invID) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected invite.revoke audit entry after canceled request context, entries=%d", len(entries))
	}
}

func TestAdminAuditExportConcurrentBusy(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		_ = h.store.Audit(ctx, nil, "alice", "host.test", "busy-"+strconv.Itoa(i), "127.0.0.1", nil)
	}

	bw := &blockingResponseWriter{
		hdr:     http.Header{},
		started: make(chan struct{}),
		unblock: make(chan struct{}),
	}
	req1 := httptest.NewRequest("GET", h.ts.URL+"/api/admin/audit/export", nil)
	req1.Header.Set("Origin", h.cfg.Origin())
	req1.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: admin.cookie})

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.srv.Handler().ServeHTTP(bw, req1)
	}()

	select {
	case <-bw.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first export to start writing")
	}

	// Second concurrent export must be rejected with 409 export_busy.
	r2 := admin.do("GET", "/api/admin/audit/export", nil)
	if r2.Status != http.StatusConflict || r2.code() != "export_busy" {
		close(bw.unblock)
		t.Fatalf("concurrent export: status=%d code=%q body=%s", r2.Status, r2.code(), r2.Body)
	}

	// Unblock first export and wait for completion.
	close(bw.unblock)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("first export did not finish after unblock")
	}
	if bw.status != http.StatusOK {
		t.Fatalf("first export status = %d, want 200", bw.status)
	}

	// Once first export completes, a subsequent export succeeds.
	res3 := admin.doRaw("GET", "/api/admin/audit/export", nil)
	raw3, _ := io.ReadAll(res3.Body)
	res3.Body.Close()
	if res3.StatusCode != http.StatusOK || !bytes.HasPrefix(raw3, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("post-completion export failed: status=%d len=%d", res3.StatusCode, len(raw3))
	}
}

type failingResponseWriter struct {
	hdr     http.Header
	status  int
	written int
	err     error
}

func (f *failingResponseWriter) Header() http.Header { return f.hdr }
func (f *failingResponseWriter) WriteHeader(code int) {
	if f.status == 0 {
		f.status = code
	}
}
func (f *failingResponseWriter) Write(p []byte) (int, error) {
	n := f.written
	if n > len(p) {
		n = len(p)
	}
	return n, f.err
}

func TestAdminAuditExportWriteFailureLogsError(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_ = h.store.Audit(context.Background(), nil, "alice", "host.test", "fail-write", "127.0.0.1", nil)

	var logBuf bytes.Buffer
	prevLog := h.srv.log
	h.srv.log = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelError}))
	t.Cleanup(func() { h.srv.log = prevLog })

	fw := &failingResponseWriter{
		hdr:     http.Header{},
		written: 12,
		err:     errors.New("broken pipe"),
	}
	req := httptest.NewRequest("GET", h.ts.URL+"/api/admin/audit/export", nil)
	req.Header.Set("Origin", h.cfg.Origin())
	req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: admin.cookie})
	h.srv.Handler().ServeHTTP(fw, req)

	logged := logBuf.String()
	for _, want := range []string{"level=ERROR", "audit export write failed", "bytes=12", "rows=", "broken pipe"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected error log containing %q, got: %s", want, logged)
		}
	}
}

func TestAdminSessionsMuxMetadata(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	bobUser, err := h.store.UserByName(context.Background(), "bob")
	if err != nil {
		t.Fatalf("lookup bob: %v", err)
	}
	fx := fakeMuxEndHost(t, h, bob)

	cases := []struct {
		name            string
		open            map[string]any
		wantPersistence string
		wantMuxSession  string
	}{
		{
			name:            "tmux named",
			open:            map[string]any{"kind": "tmux", "name": "work"},
			wantPersistence: "tmux",
			wantMuxSession:  "work",
		},
		{
			name:            "herdr named",
			open:            map[string]any{"kind": "herdr", "name": "lab"},
			wantPersistence: "herdr",
			wantMuxSession:  "lab",
		},
		{
			name:            "herdr default",
			open:            map[string]any{"kind": "herdr"},
			wantPersistence: "herdr",
			wantMuxSession:  "",
		},
		{
			name:            "plain shell",
			open:            map[string]any{"kind": "shell"},
			wantPersistence: "none",
			wantMuxSession:  "",
		},
	}

	ids := make(map[string]struct {
		wantPersistence string
		wantMuxSession  string
		caseName        string
	}, len(cases))

	for _, tc := range cases {
		r := bob.do("POST", "/api/sessions", map[string]any{
			"host_id": fx.hostID,
			"open":    tc.open,
		})
		mustStatus(t, r, 201, "bob open "+tc.name)
		sid := r.json()["id"].(string)
		ids[sid] = struct {
			wantPersistence string
			wantMuxSession  string
			caseName        string
		}{tc.wantPersistence, tc.wantMuxSession, tc.name}
	}

	checkList := func(label string, list []map[string]any) {
		t.Helper()
		if len(list) != len(cases) {
			t.Fatalf("%s: expected %d sessions, got %d", label, len(cases), len(list))
		}
		seen := 0
		for _, item := range list {
			sid, _ := item["id"].(string)
			want, ok := ids[sid]
			if !ok {
				t.Fatalf("%s: unexpected session id %q", label, sid)
			}
			seen++
			if got := item["persistence"]; got != want.wantPersistence {
				t.Errorf("%s [%s]: persistence = %v, want %q", label, want.caseName, got, want.wantPersistence)
			}
			rawMux, hasMux := item["mux_session"]
			if want.wantMuxSession == "" {
				if hasMux && rawMux != "" {
					t.Errorf("%s [%s]: mux_session = %v, want omitted/empty", label, want.caseName, rawMux)
				}
			} else if rawMux != want.wantMuxSession {
				t.Errorf("%s [%s]: mux_session = %v, want %q", label, want.caseName, rawMux, want.wantMuxSession)
			}
		}
		if seen != len(cases) {
			t.Fatalf("%s: matched %d sessions, want %d", label, seen, len(cases))
		}
	}

	// Verify GET /api/admin/sessions
	r := admin.do("GET", "/api/admin/sessions", nil)
	mustStatus(t, r, 200, "admin list sessions")
	var list []map[string]any
	if err := json.Unmarshal(r.Body, &list); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	checkList("GET /api/admin/sessions", list)

	// Verify GET /api/admin/users/:id sessions
	r = admin.do("GET", "/api/admin/users/"+strconv.FormatInt(bobUser.ID, 10), nil)
	mustStatus(t, r, 200, "admin get user detail")
	var detail struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(r.Body, &detail); err != nil {
		t.Fatalf("decode user detail: %v", err)
	}
	checkList("GET /api/admin/users/:id", detail.Sessions)
}
