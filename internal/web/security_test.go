package web

// These tests encode the six constraints from the design review. Each one is a
// class of bug that comparable projects shipped in 2025–2026; they run in CI so
// a regression fails the build rather than reaching users.

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
)

// 0. Every API route declares an access level, and the public surface is exactly what we expect.
func TestRouteTableIsExplicit(t *testing.T) {
	h := newHarness(t)
	public := map[string]bool{
		"GET /api/bootstrap": true, "POST /api/setup": true, "POST /api/setup/oidc": true, "POST /api/login": true,
		"POST /api/login/code":     true, // the code step; needs the token the password step returned
		"GET /api/invites/{token}": true, "POST /api/invites/{token}/redeem": true,
		"GET /fwd/{id}": true, // checks the sign-in itself and redirects to it
		// Single sign-on: off to the provider (rate-limited, the next page only this site's),
		// and back from it (the flow taken once, bound to the browser's cookie).
		"GET /api/auth/oidc/start": true, "GET /api/auth/oidc/callback": true,
	}
	// Called by another server, not a browser: no site check, no login (the
	// provider's back-channel logout, which verifies its own token).
	external := map[string]bool{"POST /api/auth/oidc/backchannel": true}
	for _, r := range h.srv.Routes() {
		key := r.Method + " " + r.Pattern
		if r.Access == Public && !public[key] {
			t.Errorf("route %s is public but not in the reviewed public list", key)
		}
		if r.Access == External && !external[key] {
			t.Errorf("route %s is external but not in the reviewed external list", key)
		}
		if strings.HasPrefix(r.Pattern, "/api/admin/") && r.Access != AdminOnly {
			t.Errorf("admin route %s is not admin-only", key)
		}
	}
	// Host-scoped routes added later are signed-in (and owner-checked by ownedHost).
	signedIn := map[string]bool{
		"GET /api/hosts/{id}/code":                             false,
		"POST /api/hosts/{id}/code":                            false,
		"POST /api/hosts/{id}/code/stop":                       false,
		"GET /api/hosts/{id}/install-herdr":                    false,
		"POST /api/hosts/{id}/install-herdr":                   false,
		"GET /api/hosts/{id}/agy-switch/preview":               false,
		"POST /api/hosts/{id}/agy-switch/start":                false,
		"GET /api/hosts/{id}/agy-switch/status":                false,
		"POST /api/hosts/{id}/agy-switch/submit":               false,
		"POST /api/hosts/{id}/agy-switch/cancel":               false,
		"POST /api/hosts/{id}/agy-switch/batch-restart":        false,
		"GET /api/changelog":                                   false,
		"GET /api/corrald/readme":                              false,
		"GET /api/corrald/changelog":                           false,
		"POST /api/corrald/changelog/seen":                     false,
		"GET /api/corrald/notices":                             false,
		"POST /api/corrald/notices/seen":                       false,
		"GET /api/corrald/hints":                               false,
		"GET /api/events/ws":                                   false,
		"GET /api/hosts/{id}/corrald":                          false,
		"POST /api/hosts/{id}/corrald/hint/shown":              false,
		"POST /api/hosts/{id}/corrald/hint/dismiss":            false,
		"POST /api/hosts/{id}/corrald/install":                 false,
		"POST /api/hosts/{id}/corrald/cancel":                  false,
		"POST /api/hosts/{id}/corrald/pause":                   false,
		"POST /api/hosts/{id}/corrald/resume":                  false,
		"POST /api/hosts/{id}/corrald/remove":                  false,
		"POST /api/hosts/{id}/corrald/update":                  false,
		"POST /api/hosts/{id}/corrald/retry":                   false,
		"GET /api/sessions/{id}/files/html":                    false,
		"GET /api/sessions/{id}/files/svg":                     false,
		"GET /api/sessions/{id}/pane-env":                      false,
		"POST /api/sessions/{id}/pane-env/reveal":              false,
		"GET /api/subscriptions":                               false,
		"POST /api/subscriptions/refresh":                      false,
		"POST /api/subscriptions/hidden":                       false,
		"POST /api/sessions/{id}/conversation/permission":      false,
		"POST /api/sessions/{id}/conversation/skip-update":     false,
		"POST /api/sessions/{id}/conversation/agy-account-ack": false,
		"GET /api/sessions/{id}/git/worktrees":                 false,
		"POST /api/sessions/{id}/agents/restart":               false,
		"GET /api/hosts/{id}/files":                            false,
		"POST /api/hosts/{id}/files/mkdir":                     false,
		"GET /api/hosts/{id}/git/worktrees":                    false,
	}
	for _, r := range h.srv.Routes() {
		if _, ok := signedIn[r.Method+" "+r.Pattern]; ok {
			signedIn[r.Method+" "+r.Pattern] = r.Access == SignedIn
		}
	}
	for k, ok := range signedIn {
		if !ok {
			t.Errorf("route %s missing or not signed-in", k)
		}
	}
	// An unknown API path must not fall through to anything else.
	c := &client{h: h}
	mustStatus(t, c.do("GET", "/api/hosts/1/../../admin/users", nil), http.StatusUnauthorized, "path traversal on API")
}

// 1. Ownership: user B can never see or touch user A's objects; every miss is "not found".
func TestCrossUserAccessIsNotFound(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	a := h.member(admin, "alice")
	b := h.member(admin, "bob")
	srv := h.sshServer(t.TempDir())

	r := a.do("POST", "/api/credentials", map[string]any{"name": "laptop", "mode": "generate"})
	mustStatus(t, r, 201, "create key")
	keyID := int64(r.json()["id"].(float64))

	r = a.do("POST", "/api/hosts", map[string]any{"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass"})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))

	r = a.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session")
	sessID := r.json()["id"].(string)
	mustStatus(t, a.upload(sessID, []byte("\x89PNG\r\n\x1a\nfake")), 201, "owner upload")

	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	h.srv.recordSubscriptionSnapshot(aliceUser.ID, "claude", "alice-sub-1", "alice@example.com", hostID, "box", quotaInfo{
		Known:     true,
		UpdatedAt: time.Now().Unix(),
		Plan:      "Claude Pro",
	})

	hostPath := fmt.Sprintf("/api/hosts/%d", hostID)
	checks := []struct {
		method, path string
		body         any
	}{
		{"GET", hostPath, nil},
		{"PUT", hostPath, map[string]any{"name": "x", "address": "127.0.0.1", "username": "bob", "auth": "ask"}},
		{"DELETE", hostPath, nil},
		{"GET", hostPath + "/hostkey", nil},
		{"DELETE", hostPath + "/hostkey", nil},
		{"GET", hostPath + "/install-herdr", nil},
		{"POST", hostPath + "/install-herdr", nil},
		{"GET", hostPath + "/agy-switch/preview", nil},
		{"POST", hostPath + "/agy-switch/start", nil},
		{"GET", hostPath + "/agy-switch/status?flow_id=0123456789abcdef0123456789abcdef", nil},
		{"POST", hostPath + "/agy-switch/submit", map[string]any{"flow_id": "0123456789abcdef0123456789abcdef", "code": "abc"}},
		{"POST", hostPath + "/agy-switch/cancel", map[string]any{"flow_id": "0123456789abcdef0123456789abcdef"}},
		{"POST", hostPath + "/agy-switch/batch-restart", map[string]any{"targets": []map[string]any{{"work_session_id": sessID, "pane": "w1:p1", "agy_sid": "11111111-1111-4111-8111-111111111111"}}}},
		{"GET", hostPath + "/corrald", nil},
		{"GET", hostPath + "/files", nil},
		{"POST", hostPath + "/files/mkdir", map[string]any{"dir": "/tmp", "name": "x"}},
		{"GET", hostPath + "/git/worktrees?dir=/tmp", nil},
		{"POST", hostPath + "/corrald/hint/shown", nil},
		{"POST", hostPath + "/corrald/hint/dismiss", nil},
		{"POST", hostPath + "/corrald/install", nil},
		{"POST", hostPath + "/corrald/cancel", nil},
		{"POST", hostPath + "/corrald/pause", nil},
		{"POST", hostPath + "/corrald/resume", nil},
		{"POST", hostPath + "/corrald/remove", nil},
		{"POST", hostPath + "/corrald/update", nil},
		{"POST", hostPath + "/corrald/retry", nil},
		{"PUT", fmt.Sprintf("/api/credentials/%d", keyID), map[string]any{"name": "mine"}},
		{"DELETE", fmt.Sprintf("/api/credentials/%d", keyID), nil},
		{"POST", "/api/sessions", map[string]any{"host_id": hostID}},
		{"DELETE", "/api/sessions/" + sessID, nil},
		{"GET", "/api/sessions/" + sessID + "/ws", nil},
		{"POST", "/api/sessions/" + sessID + "/herdr/panes/%250/seen", map[string]any{"round": 1, "session": "s1"}},
		{"POST", "/api/sessions/" + sessID + "/conversation/permission", map[string]any{"request_id": "req-1", "behavior": "allow"}},
		{"POST", "/api/sessions/" + sessID + "/conversation/skip-update", map[string]any{"pane": "w1:p1", "pid": 1, "start": 1, "update_digest": "0123456789abcdef"}},
		{"POST", "/api/sessions/" + sessID + "/conversation/agy-account-ack", map[string]any{"session": "11111111-1111-4111-8111-111111111111", "action": "sync_to_host"}},
		{"GET", "/api/sessions/" + sessID + "/git/worktrees?dir=/tmp", nil},
		{"POST", "/api/sessions/" + sessID + "/agents/restart", map[string]any{"pane": "w1:p1"}},
		{"POST", "/api/subscriptions/hidden", map[string]any{"provider": "claude", "account_key": "alice-sub-1", "hidden": true}},
	}
	for _, c := range checks {
		r := b.do(c.method, c.path, c.body)
		if r.Status != http.StatusNotFound {
			t.Errorf("bob %s %s: status %d, want 404: %s", c.method, c.path, r.Status, r.Body)
		}
	}
	if r := b.upload(sessID, []byte("x")); r.Status != http.StatusNotFound {
		t.Errorf("bob upload into alice's session: %d", r.Status)
	}
	// Referencing someone else's key from your own host is rejected as invalid.
	r = b.do("POST", "/api/hosts", map[string]any{"name": "steal", "address": "127.0.0.1", "username": "alice", "auth": "key", "credential_id": keyID})
	mustStatus(t, r, http.StatusUnprocessableEntity, "bob using alice's key")

	// Bob's lists show nothing of Alice's.
	for _, p := range []string{"/api/hosts", "/api/credentials", "/api/sessions"} {
		if r := b.do("GET", p, nil); strings.TrimSpace(string(r.Body)) != "[]" {
			t.Errorf("bob GET %s leaked: %s", p, r.Body)
		}
	}
	// And Alice's objects are still intact.
	mustStatus(t, a.do("GET", hostPath, nil), 200, "alice still owns host")
	if a.do("GET", "/api/sessions", nil).Body[0] != '[' {
		t.Error("alice session list broken")
	}
}

// 2. No endpoint ever returns stored secrets, including admin and audit views.
func TestSecretsNeverLeaveTheServer(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	a := h.member(admin, "alice")
	const password = "Sup3r-Secret-Host-Pass"
	const passphrase = "key-phrase-xyz"

	r := a.do("POST", "/api/credentials", map[string]any{"name": "gen", "mode": "generate"})
	mustStatus(t, r, 201, "generate key")
	r = a.do("POST", "/api/hosts", map[string]any{"name": "h", "address": "127.0.0.1", "username": "alice", "auth": "password", "password": password})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))
	// Rotate the password too, which re-seals it.
	mustStatus(t, a.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{"name": "h", "address": "127.0.0.1",
		"username": "alice", "auth": "password", "password": password + "2"}), 200, "update host")

	var bodies []string
	for _, p := range []string{"/api/hosts", fmt.Sprintf("/api/hosts/%d", hostID), "/api/credentials", "/api/me", "/api/me/settings", "/api/sessions", "/api/bootstrap"} {
		bodies = append(bodies, string(a.do("GET", p, nil).Body))
	}
	for _, p := range []string{"/api/admin/users", "/api/admin/audit"} {
		bodies = append(bodies, string(admin.do("GET", p, nil).Body))
	}
	for i, body := range bodies {
		for _, needle := range []string{password, passphrase, "PRIVATE KEY", "ciphertext", "wrapped_key", "password_hash", "argon2"} {
			if strings.Contains(body, needle) {
				t.Errorf("response %d contains %q: %s", i, needle, body)
			}
		}
	}
}

// 3. The gateway connects only to permitted networks, checked after resolution.
func TestTargetsOutsideAllowedNetworksAreRefused(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.AllowedNetworks = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	})
	admin := h.admin()
	srv := h.sshServer(t.TempDir())
	for _, addr := range []string{"127.0.0.1", "localhost", "169.254.169.254", "::ffff:169.254.169.254", "0.0.0.0"} {
		r := admin.do("POST", "/api/hosts", map[string]any{"name": addr, "address": addr, "port": srv.Addr.Port, "username": "alice", "auth": "password", "password": "alice-pass"})
		if r.Status != 201 {
			t.Fatalf("create host %s: %d %s", addr, r.Status, r.Body)
		}
		id := int64(r.json()["id"].(float64))
		r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id})
		if r.Status != http.StatusForbidden || r.code() != "target_forbidden" {
			t.Errorf("connect to %s: status %d %s, want 403 target_forbidden", addr, r.Status, r.Body)
		}
		if addr == "127.0.0.1" {
			adminID := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
			if err := h.store.PinHostKey(context.Background(), adminID, id, &store.HostKey{
				KeyType:     srv.HostKey.Type(),
				KeyData:     srv.HostKey.Marshal(),
				Fingerprint: "SHA256:netguard-test",
			}); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				method, path string
				body         any
			}{
				{"GET", fmt.Sprintf("/api/hosts/%d/files", id), nil},
				{"POST", fmt.Sprintf("/api/hosts/%d/files/mkdir", id), map[string]any{"dir": "/tmp", "name": "x"}},
				{"GET", fmt.Sprintf("/api/hosts/%d/git/worktrees?dir=/tmp", id), nil},
			} {
				hr := admin.do(tc.method, tc.path, tc.body)
				if hr.Status != http.StatusForbidden || hr.code() != "target_forbidden" {
					t.Errorf("host endpoint %s %s to %s: status %d %s, want 403 target_forbidden", tc.method, tc.path, addr, hr.Status, hr.Body)
				}
			}
		}
	}

	// An install that allows everything still never reaches denied ranges, in any spelling.
	open := newHarness(t, func(c *config.Config) {
		c.AllowedNetworks = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}
	})
	oadmin := open.admin()
	for _, addr := range []string{"169.254.169.254", "::ffff:169.254.169.254", "::ffff:a9fe:a9fe"} {
		r := oadmin.do("POST", "/api/hosts", map[string]any{"name": addr, "address": addr, "username": "alice", "auth": "password", "password": "x"})
		if r.Status != 201 {
			t.Fatalf("create host %s: %d %s", addr, r.Status, r.Body)
		}
		r = oadmin.do("POST", "/api/sessions", map[string]any{"host_id": int64(r.json()["id"].(float64))})
		if r.Status != http.StatusForbidden {
			t.Errorf("allow-all install reached denied %s: %d %s", addr, r.Status, r.Body)
		}
	}
}

// 4. Client-supplied forwarding headers are ignored unless the peer is a trusted proxy.
func TestForwardedHeadersAreNotTrustedByDefault(t *testing.T) {
	h := newHarness(t)
	h.admin()
	c := &client{h: h, extra: map[string]string{}}
	limited := false
	for i := 0; i < 40; i++ {
		c.extra["X-Forwarded-For"] = fmt.Sprintf("10.9.%d.%d", i/250, i%250)
		r := c.do("POST", "/api/login", map[string]string{"username": fmt.Sprintf("nobody%d", i), "password": "wrong-password"})
		if r.code() == "rate_limited" {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("rotating X-Forwarded-For bypassed the per-address login limit")
	}
	// The audit trail records the real peer, not the claimed one.
	entries, _ := h.store.ListAudit(context.Background(), storeAuditQuery())
	for _, e := range entries {
		if strings.HasPrefix(e.IP, "10.9.") {
			t.Fatalf("audit recorded spoofed address %s", e.IP)
		}
	}

	// With the peer configured as a trusted proxy, the header is honoured.
	h2 := newHarness(t, func(c *config.Config) {
		c.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	})
	h2.admin()
	c2 := &client{h: h2, extra: map[string]string{}}
	for i := 0; i < 40; i++ {
		c2.extra["X-Forwarded-For"] = fmt.Sprintf("10.9.%d.%d", i/250, i%250)
		if r := c2.do("POST", "/api/login", map[string]string{"username": fmt.Sprintf("nobody%d", i), "password": "wrong-password"}); r.code() == "rate_limited" {
			t.Fatal("trusted proxy: distinct client addresses should not share a limit")
		}
	}
}

// 5. Disabling a user ends everything at once: logins, terminals, sockets.
func TestDisablingUserEndsAllAccess(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	a := h.member(admin, "alice")
	srv := h.sshServer(t.TempDir())
	r := a.do("POST", "/api/hosts", map[string]any{"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port, "username": "alice", "auth": "password", "password": "alice-pass"})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))
	r = a.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session")
	sessID := r.json()["id"].(string)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	wsURL := strings.Replace(h.ts.URL, "http", "ws", 1) + "/api/sessions/" + sessID + "/ws"
	hdr := http.Header{}
	hdr.Set("Origin", h.cfg.Origin())
	hdr.Set("Cookie", h.srv.cookieName()+"="+a.cookie)
	ws, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, _, err := ws.Read(ctx); err != nil { // hello
		t.Fatal(err)
	}

	me := a.do("GET", "/api/me", nil)
	aliceID := int64(me.json()["id"].(float64))
	mustStatus(t, admin.do("PUT", fmt.Sprintf("/api/admin/users/%d", aliceID), map[string]any{"disabled": true}), 200, "disable")

	closed := make(chan struct{})
	go func() {
		for {
			if _, _, err := ws.Read(ctx); err != nil {
				close(closed)
				return
			}
		}
	}()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("terminal socket stayed open after the user was disabled")
	}
	mustStatus(t, a.do("GET", "/api/me", nil), http.StatusUnauthorized, "disabled user's cookie")
	mustStatus(t, a.do("GET", fmt.Sprintf("/api/hosts/%d/files", hostID), nil), http.StatusUnauthorized, "disabled user's host files")
	mustStatus(t, a.do("POST", fmt.Sprintf("/api/hosts/%d/files/mkdir", hostID), map[string]any{"dir": "/tmp", "name": "x"}), http.StatusUnauthorized, "disabled user's host mkdir")
	mustStatus(t, a.do("GET", fmt.Sprintf("/api/hosts/%d/git/worktrees?dir=/tmp", hostID), nil), http.StatusUnauthorized, "disabled user's host worktrees")
	for _, s := range h.terms.List(aliceID) {
		if s.State == "running" {
			t.Fatal("disabled user still has a running session")
		}
	}
	// Signing in again is refused too.
	c := &client{h: h}
	mustStatus(t, c.do("POST", "/api/login", map[string]string{"username": "alice", "password": "alice-password-1"}), http.StatusUnauthorized, "disabled login")
}

// 6a. Remote commands never splice user input into shell text unquoted.
func TestShellQuotingRoundTrips(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	cases := []string{"", "plain", "it's", `"double"`, "$(touch /tmp/pwned)", "`id`", "a;b|c&d", "new\nline", "back\\slash", "*?[]~{}"}
	rnd := rand.New(rand.NewSource(1))
	for i := 0; i < 200; i++ {
		b := make([]byte, rnd.Intn(24))
		for j := range b {
			b[j] = byte(1 + rnd.Intn(126))
		}
		cases = append(cases, string(b))
	}
	for _, s := range cases {
		out, err := exec.Command("sh", "-c", "printf %s "+sshx.QuoteShell(s)).Output()
		if err != nil || string(out) != s {
			t.Fatalf("quoting %q round-tripped to %q (err %v)", s, out, err)
		}
	}
}

// 6b. Only reviewed call sites start remote processes.
func TestRemoteExecCallSitesAreReviewed(t *testing.T) {
	allowed := map[string]bool{
		"term/manager.go: err = sess.Start(tmuxStartCommand(opt.TmuxSession, opt.TmuxSessionID, fallbackNonce, opt.TmuxSocket))":                                                                                                          true, // fixed script, validated session name/id/socket and gateway hex nonce shell-quoted
		"term/manager.go: err = sess.Start(tmuxAutoNewStartCommand(opt.TmuxSession, fallbackNonce, opt.TmuxSocket))":                                                                                                                      true, // auto_new: fixed script starting a new tmux session with startup-failure fallback to plain login shell; validated session name/socket and gateway hex nonce shell-quoted
		"term/manager.go: err = sess.Start(tmuxNewStartCommand(opt.TmuxSession, fallbackNonce, opt.TmuxSocket))":                                                                                                                          true, // fixed script, validated session name/socket and gateway hex nonce shell-quoted
		"term/manager.go: err = sess.Start(herdrAutoStartCommand(opt.HerdrSession, opt.FallbackTmuxSession, fallbackNonce, opt.FallbackTmuxSocket))":                                                                                      true, // auto_new: fixed script starting a new herdr session with startup-failure fallback to tmux and plain login shell; validated session names/socket and gateway hex nonce shell-quoted
		"term/manager.go: err = sess.Start(herdrStartCommand(opt.HerdrSession, fallbackNonce))":                                                                                                                                           true, // fixed script, validated session name and gateway hex nonce shell-quoted
		"term/manager.go: err = sess.Start(tmuxAttachStartCommand(opt.TmuxSession, opt.TmuxSessionID, opt.TmuxSocket))":                                                                                                                   true, // fixed script, validated session name/id/socket quoted; attaches only (no new session, no shell)
		"term/manager.go: err = sess.Start(HerdrAttachCommand(opt.HerdrSession))":                                                                                                                                                         true, // fixed script, the validated session name quoted; no shell where herdr is missing
		"term/manager.go: err = sess.Start(TmuxAttachByIDCommand(boundID, boundPID, boundSock, tmuxSocket))":                                                                                                                              true, // Reattach: fixed script verifying immutable tmux #{session_id} (validated $N) and optional #{pid}/socket_path on the host's validated tmux socket before exec'ing tmux attach-session by ID; all args shell-quoted; attaches only (no new session, no shell)
		"term/manager.go: err = sess.Start(TmuxAttachByIDCommand(opt.TmuxSessionID, opt.TmuxServerPID, opt.TmuxSocketPath, opt.TmuxSocket))":                                                                                              true, // AttachByIdentity: same fixed script verifying immutable tmux #{session_id} and optional #{pid}/socket_path on validated socket before exec'ing tmux attach-session by ID for on-demand attach of observed sessions; attaches only
		"term/manager.go: err = sess.Start(HerdrAttachByIdentityCommand(muxName, herdrSock, herdrDir))":                                                                                                                                   true, // Reattach: fixed script verifying discovered herdr socket and optional session_dir are live before exec'ing herdr bound to HERDR_SOCKET_PATH; exits 11 instead of starting a new session if original instance exited; all args shell-quoted
		"term/manager.go: err = sess.Start(HerdrAttachByIdentityCommand(opt.HerdrSession, opt.HerdrSocketPath, opt.HerdrSessionDir))":                                                                                                     true, // AttachByIdentity: same fixed script verifying discovered herdr socket and optional session_dir are live before exec'ing herdr bound to HERDR_SOCKET_PATH for on-demand attach of observed sessions
		"web/host_observer.go: res, err := sshx.Exec(ctx, client, hostObserveProbeCommand(configuredTmuxSocket), tmuxWatchMaxOutput+65536, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})":                                           true, // HostObserver: fixed read-only merged host probe (herdr session list --json, multi-socket tmux list-panes on default + validated host socket + active coding-agent /proc TMUX sockets, and shared /proc agent locate); validated socket quoted; non-interactive background priority
		"web/host_observer.go: res, err := sshx.Exec(ctx, client, observedTitlesCommand(agySIDs, codexSIDs), observerTitleProbeOutMax, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})":                                               true, // HostObserver cold-start title batch lookup: fixed read-only python3 -I reading agy conversation_summaries.db/conversation_metadata.json/transcript head and codex state_*.sqlite/session_index.jsonl (?mode=ro) for UUID-validated bare SIDs passed as quoted JSON; output capped at 128 KiB; non-interactive background priority
		"web/agents_restart.go: res, xerr := sshx.Exec(cctx, sess.Client(), herdrPaneProcFallbackCommand(socket, pane), restartFallbackProcMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                         true, // In-place restart fallback for older herdr without pane.process_info: fixed read-only python3 -I /proc scan for validated socket and herdr pane ID, shell-quoted
		"web/agents_restart.go: _, err := sshx.Exec(cctx, sess.Client(), killPaneFgGroupCommand(shellPID, fgPGID), 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                true, // In-place restart force-stop fallback: fixed POSIX sh script sending SIGTERM/SIGKILL to -fgPGID (dash-safe without --) only after validating numeric shellPID>1, fgPGID>1, fgPGID!=shellPID, and /proc/fgPGID owned by current SSH user
		"web/agents_restart.go: ires, ierr := sshx.Exec(ctx, sess.Client(), tmuxInspectRestartPaneCommand(tmuxSock, tmuxSID, tmuxName, pane), restartTmuxInspectOutMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})": true, // In-place tmux restart pre-check: fixed read-only python3 -I script inspecting verified tmux pane_pid, interactive shell vs /bin/sh -c wrapper, and live foreground agent kind/argv/cwd/pgid; all args validated and shell-quoted
		"web/agents_restart.go: res, err := sshx.Exec(ctx, sess.Client(), cmd, 16<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                  true, // In-place restart for tmux pane: fixed POSIX sh script (tmuxRestartPaneCommand) verifying tmux session_id + pane_id (%N) + expected pane_pid/fg_pgid on validated socket, stopping foreground agent process group (dash-safe kill without --) with post-stop verification or running respawn-pane -k with strictly validated and shell-quoted resume args
		"web/git_landed.go: res, err := sshx.Exec(ectx, client, gitLandedBatchCommand(dirs), gitLandedOutMax, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})":                                                                        true, // HostObserver local-only git landed probe: fixed read-only batched git status/rev-list/merge-base script with GIT_OPTIONAL_LOCKS=0 GIT_NO_LAZY_FETCH=1 (zero network fetch); validated normalized dirs passed as positional args "$@"; output capped at 64 KiB; non-interactive background priority
		"web/reconnect.go: idRes, ierr := sshx.Exec(rctx, probeClient, tmuxResolveSessionByIDCommandWithSocket(boundID, tmuxSocketOf(e.sess)), 256, sshx.ExecOptions{})":                                                                  true, // Reconnect probe: fixed read-only tmux display-message confirming the bound #{session_id} (validated $N) on the host's validated tmux socket when list-sessions output lacked IDs; args shell-quoted; output capped at 256 bytes
		"web/api_sessions.go: sess, err := s.terms.Start(ctx, res, u.ID, h.ID, h.Name, client, opts)":                                                                                                                                     true,
		`web/api_pane_ws.go: execOK, serr := ch.SendRequest("exec", true, ssh.Marshal(&struct{ Command string }{herdrTerminalAttachCommand(socket, hp.TerminalID)}))`:                                                                     true, // fixed script, discovered herdr socket and validated terminal_id (herdrTermID) quoted; direct single-pane attach only
		"web/restore.go: sess, err := s.terms.Start(ctx, res, t.OwnerID, t.HostID, h.Name, client, opts)":                                                                                                                                 true, // attach only; the recorded name checked as an open's
		"herdr/client.go: out, err := sshx.Output(ctx, c, DiscoverCommand, sshx.MaxOutput)":                                                                                                                                               true,
		"herdr/keys.go: out, err := sshx.Output(ctx, c, KeysCommand, keysLimit)":                                                                                                                                                          true, // fixed text, no input
		"web/herdr.go: w.Run(ctx)": true, // watcher loop, runs no remote command itself
		"web/herdr.go: out, err := sshx.Output(ctx, sess.Client(), cmdScanCommand(watched...), cmdScanMax)":                                                                                                                                                                                      true, // fixed script; its arguments the agent sessions watched, "w:"/"s:" and a UUID each (checked by cmdScanCommand), quoted: the SSH account's Claude Code processes' children whose output goes to a task file, those sessions' subagents out and background task ids
		"web/herdr.go: out, err := sshx.Output(ctx, sess.Client(), bgTailCommand(sids, tail), len(sids)*(tail+256))":                                                                                                                                                                             true, // fixed script; its arguments a size (a constant) and Claude Code session ids, validated (convoUUID) and quoted
		"web/notify_said.go: out, err := sshx.Output(ctx, sess.Client(), bgTailCommand([]string{sid}, tail), tail+256)":                                                                                                                                                                          true, // the same fixed script as herdr.go's bgTailCommand, for a tmux pane's compaction check; its arguments a constant size (bgTail then bgFar) and one Claude Code session id, validated (convoUUID) and quoted
		"web/codex_panes.go: res, err := sshx.Exec(ctx, sess.Client(), codexPanesCommand(socket, known, target), codexPanesMax, sshx.ExecOptions{Interactive: interactive, AwaitSlot: await})":                                                                                                   true, // fixed python3 script (codexPanesScript); its arguments, quoted: the herdr socket from discovery, the fixed convoEndpointSh (codex_ep, run per Codex as the scan runs it), "<pid>:<start>" numbers of the gateway's own earlier look, and a pane id of herdrPaneID's form (from the press, validated) whose title herdr pane get reads. Reads the SSH account's own Codex processes (/proc) and Codex's database read only (mode=ro); nothing of the person's
		"web/herdr.go: out, err := sshx.Output(lctx, sess.Client(), convoLocateTimesCommand(sess.CurrentPersistence(), tmuxName)+\"; \"+hostNowCommand, convoLocateMax)":                                                                                                                         true, // the same fixed script as conversation.go's, for when each agent last wrote to its log; then the fixed hostNowCommand (the host's time), nothing of the person's
		"web/herdr.go: locOut, locErr = sshx.Output(lctx, sess.Client(), convoLocateCommand(sess.CurrentPersistence(), sess.CurrentTmuxSession(), \"\")+\"; \"+hostNowCommand, convoLocateMax)":                                                                                                  true, // lineage fallback when corrald cannot locate: the same fixed read-only locate script as conversation.go plus the host clock; tmux name validated and quoted
		"web/ports.go: res, err := sshx.Exec(ctx, c, listenCommand, sshx.MaxOutput, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                                            true,
		`sshx/exec.go: ok, err := ch.SendRequest("exec", true, ssh.Marshal(&struct{ Command string }{cmd}))`:                                                                                                                                                                                     true, // Output's and Exec's own exec; their callers are listed here
		"web/code.go: r, err := sshx.Exec(ctx, c, cmd, sshx.MaxOutput, opt)":                                                                                                                                                                                                                     true, // codeRun: only codeserver commands, checked below
		"web/files.go: res, err := sshx.Exec(ctx, sess.Client(), cmd, 8192, sshx.ExecOptions{Interactive: interactive, AwaitSlot: await})":                                                                                                                                                       true, // paneCwd: tmuxCwdCommand or tmuxPaneCwdCommand, fixed scripts; the validated session name quoted, and a pane id of tmuxPaneID's form ("%3") quoted
		"web/files.go: res, err := sshx.Exec(ctx, sess.Client(), tmuxForegroundCommandWithIdentity(sess.CurrentTmuxSession(), tmuxTargetOf(sess)), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                       true, // fixed read-only script targeting bound tmux session_id (or validated session name fallback) and socket path, all quoted
		"web/files.go: _, err := sshx.Exec(ctx, sess.Client(), removeTreeCommand(target), 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                              true, // fixed script, validated and quoted absolute path
		"web/picker.go: out, err := sshx.Output(ctx, c, tmuxListCommandForSocket(sock), 512<<10)":                                                                                                                                                                                                true, // fixed script, validated tmux socket (-L name or -S /abs/path) shell-quoted
		"web/complete.go: res, err := sshx.Exec(ctx, sess.Client(), completeCommand(cwd), completeOutMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                      true, // fixed script, the folder quoted as its only argument
		"web/git_info.go: res, err := sshx.Exec(ctx, sess.Client(), gitCommand(pr, cwd, root, branch), gitOutMax, sshx.ExecOptions{Interactive: pr, AwaitSlot: await})":                                                                                                                          true, // fixed scripts (git state; gh pr view), read only; the pane's own folder, and for the PR a checked path and branch name, quoted as arguments
		"web/git_worktrees.go: res, err := sshx.Exec(ctx, client, gitWorktreesCommand(dir), gitWorktreesOutMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                true, // fixed read-only git worktree list script shared by session- and host-scoped worktree endpoints; validated absolute or ~/ dir quoted as $1
		"web/agent_worktree.go: res, err = sshx.Exec(ctx, client, agentWorktreeBatchCommand(batch), agentWorktreeOutMax, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})":                                                                                                                    true, // fixed read-only batch git rev-parse worktree probe; validated absolute or ~/ dirs (max 32) quoted as positional args "$@"; output capped at 64 KiB; non-interactive background priority
		"web/git_changes.go: res, err := sshx.Exec(ctx, sess.Client(), gitChangesCommand(cwd, against, file, from, nonce), gitChangesOut, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                      true, // fixed read-only git diff/ls-files script, output cut on the host; the pane's own folder, "work" or "base" (checked), a path and a renamed one's old path each checked by cleanRepoPath (relative, no "..", no control), quoted, after "--", literal pathspecs; a hex nonce of the gateway's
		"web/host_check.go: out, err := sshx.Exec(ectx, res.Client, installKeyCommand(nonce), 64<<10, sshx.ExecOptions{Stdin: strings.NewReader(line + \"\\n\"), Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                true, // install-key: the fixed installKeyScript (no quote nor backslash in it: the same under any login shell) run by sh on a connection signed in with the password typed once (never stored or logged), after the form was validated as save validates it and the host key decided as a connection decides it; its one argument a hex nonce of the gateway's, quoted; the key line, from the user's own credential re-marshalled by ssh.MarshalAuthorizedKey with its comment cut to [A-Za-z0-9@._:+=-], only on stdin; it makes ~/.ssh (700) and authorized_keys (600) where missing, appends only a key not there, refuses links and what is not a file; output cut at 64 KiB, read only for its nonce's line; rate-limited per user and audited (host.install_key) without the password
		"web/side_question.go: lr, err := sshx.Exec(lctx, sess.Client(), cmd, convoLocateMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                                  true, // the locating script (convoLocatePidsCommand fast path or convoLocateCommand fallback), fixed, mode/session/pane/pids validated and quoted
		"web/side_question.go: res, err := sshx.Exec(ctx, sess.Client(), sideQuestionCommand(b.PID, b.Start, b.Session, b.Model, nonce), sideAnswerCap+256, sshx.ExecOptions{Stdin: strings.NewReader(q), Interactive: true, AwaitSlot: 2 * time.Second})":                                       true, // fixed script running claude -p --resume --fork-session --no-session-persistence with no tools, no MCP servers and no hooks, under timeout, output cut on the host; only after the pane's process was checked to be that Claude Code at that session; pid and start numbers (re-checked against /proc on the host), the session a UUID, the model sideModel's, the nonce hex, each quoted; the question (sideQuestionText: capped, no control characters but \n \t) only on stdin, never in a command line; the process's start time and its session file's sessionId re-checked on the host before and after cwd and the environment of sideEnvNames are read from /proc (each variable read as one record, its own line breaks made \\001: none can pass for another; one with a line break or \\001 is not taken); run under setsid in a process group of its own, the whole group killed at its time (90s) and after it ends, the watch a group of its own killed too; marked CORRAL_SIDE_COPY=1 so the locating scan skips it; one at a time per session, held where it was not seen to end until its host timeout has surely ended it
		"web/agents_new.go: execRes, err := sshx.Exec(ctx, sess.Client(), cmd, 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                                         true, // startAgent: herdr's own agent start; the socket, name, kind, pane and session id each quoted (QuoteShell), the name made of letters, digits and dashes, the kind of agentKinds, the pane of herdrPaneID's form, the id a UUID; --settings merges fixed askhook.Inline JSON and/or shell-quoted host corrald hook permission-request binary+socket paths when corrald advertises permission_hook, quoted
		"web/agents_new.go: res, err := sshx.Exec(pctx, sess.Client(), herdrSpawnPathCommand, 32<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                          true, // resolveHerdrSpawnPath: fixed zero-argument read-only command evaluating agentExtraPathSh to resolve supplemental PATH for herdr agent launches; no user input
		"web/agents_new.go: res, err := sshx.Exec(pctx, sess.Client(), devinPaneProcCmd(mode, pane, socket, tgt), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                         true, // devinSendInitialPrompt: fixed read-only /proc scan locating the newly started foreground interactive Devin in its pane; validated mode/pane/socket/tmux target quoted
		"web/agents_new.go: res, err := sshx.Exec(pctx, sess.Client(), devinColorScreenCommandWithTmux(mode, pane, socket, tgt), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                      true, // devinSendInitialPrompt: fixed read-only screen capture checking Devin reached an idle input box before gated paste; validated mode/pane/socket/tmux target quoted
		"web/agents_new_check.go: res, err := sshx.Exec(cctx, sess.Client(), cmd, 512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                                         true, // checkTmuxSessionLive: fixed read-only tmuxResolveSessionByIDCommandWithSocket or tmuxResolveSessionIDCommandWithSocket verifying a launched tmux session still exists; session ID/name and socket validated and shell-quoted
		"web/askhook.go: res, err := sshx.Exec(ctx, c, askHookRead, 4<<20, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                                                     true, // a fixed read-only script reading ~/.claude/settings.json (and the managed settings), `claude --version`, and live Claude session log versions of the host account; nothing of the request in it
		"web/askhook.go: res, err := sshx.Exec(ctx, c, cmd, 4096, sshx.ExecOptions{Stdin: bytes.NewReader(next), Interactive: true, AwaitSlot: 2 * time.Second, Release: func() { s.askHook.forget(key); release() }})":                                                                          true, // a fixed script (askHookWrite) writing ~/.claude/settings.json; its arguments the sha256 hex read by the gateway (or "none"), write|remove and the new file's sha256 hex, each quoted; the new file on stdin
		"web/conversation.go: e.out, e.err = sshx.Output(sctx, sess.Client(), cmd, convoLocateMax)":                                                                                                                                                                                              true, // convoScans.run: cmd is convoLocateCommand's fixed script, its arguments the mode and the validated tmux name, quoted (its only caller, locateConvo)
		"web/conversation.go: lr, err := sshx.Exec(ctx, sess.Client(), cmd, convoLocateMax, sshx.ExecOptions{Interactive: pressInteractive(what), AwaitSlot: pressSlotWait(what)})":                                                                                                              true, // fixed script (convoLocatePidsCommand / convoLocateOpenCodeCommand fast path or convoLocateCommand fallback), mode/session/pane/pids validated and quoted
		"web/conversation.go: res, err := sshx.Exec(sctx, sess.Client(), convoColorScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: pressSlotWait(what)})":                                                                                        true, // a Codex's screen read before a message is typed (a draft in its input): fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane, mode/pane/socket quoted
		"web/conversation.go: tails, err := sshx.Output(ctx, sess.Client(), convoMessageTailsCommand(logs), maxScreenLogs*(72<<10))":                                                                                                                                                             true, // fixed read-only tail/awk script; quoted paths of logs held by the user's daemon, at most 64; reads 4 MiB and returns at most 64 KiB per log; no tool arguments are executed
		"web/conversation.go: out, err := sshx.Output(ctx, sess.Client(), convoScreenForSession(sess, target, s.herdrSocks.get(sess.ID)), 256<<10)":                                                                                                                                              true, // fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane, mode/pane/socket quoted
		"web/permission_opencode.go: res, serr := sshx.Exec(cctx, sess.Client(), cmd, convoLocateMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                          true, // live OpenCode session check before showing/answering a card, when corrald cannot locate: the same fixed read-only locate script as conversation.go (convoLocateWithSession, only opencode) with the validated tmux name/pane/session/server/socket quoted; nothing typed
		"web/permission_opencode.go: res, serr := sshx.Exec(cctx, sess.Client(), convoLocateOpenCodeCommand(\"herdr\", \"\"), convoLocateMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                  true, // live OpenCode session check (herdr), when corrald cannot locate: the same fixed read-only locate script as conversation.go with fixed arguments; nothing typed
		"web/conversation.go: chkRes, chkErr := sshx.Exec(cctx, sess.Client(), tmuxCheckPaneCommand(id.SocketPath, sess.CurrentTmuxSession(), id.SessionID, id.ServerPID, pane), 8<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                        true, // verifyTmuxPaneAccess: fixed read-only tmux display-message checking #{pid} #{session_id} #{pane_id} before serving cached conversation/turns/images/subagents state; all values validated and quoted
		"web/conversation.go: out, err := sshx.Output(ctx, sess.Client(), convoTitleCommand(log, sid, upto), 65536)":                                                                                                                                                                             true, // fixed grep, the log path found by locateConvo quoted
		"web/convo_model.go: res, err := sshx.Exec(ctx, sess.Client(), codexConfigReadCommand, maxSettings+16, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                 true, // fixed: reads Codex's config.toml (to say if it changed), nothing of the person's
		"web/convo_codex_model.go: res, err := sshx.Exec(cctx, sess.Client(), codexModelsCacheCommand(pid), codexModelsCacheMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                               true, // fixed read-only script reading Codex's models_cache.json from the bound Codex process's CODEX_HOME (validated pid number quoted); strips instructions_template with python3 or bounded head -c, nothing of the person's
		"web/convo_model.go: res, err := sshx.Exec(ctx, sess.Client(), settingsReadCommand, maxSettings+16, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                    true, // fixed: reads ~/.claude/settings.json
		"web/convo_model.go: _, err = sshx.Exec(rctx, sess.Client(), settingsWriteCommand(now, fixed), 4096, sshx.ExecOptions{Stdin: bytes.NewReader(fixed), Release: running.Done, Interactive: true, AwaitSlot: 2 * time.Second})":                                                             true, // fixed: writes it back only over what was read and only whole; its arguments hex digests and a length
		"web/convo_line_settle.go: _, err := sshx.Exec(ctx, sess.Client(), settingsWriteCommand(was, now), 4096, sshx.ExecOptions{Stdin: bytes.NewReader(now), Release: running.Done, Interactive: true, AwaitSlot: 2 * time.Second})":                                                           true, // as convo_model.go's: writes the settings back only over what was read and only whole; its arguments hex digests and a length
		"web/convo_line_settle.go: res, err := sshx.Exec(ctx, sess.Client(), cmd, limit, sshx.ExecOptions{Stdin: stdin, Release: running.Done, Interactive: true})":                                                                                                                              true, // lineExec, the one-line switch's commands, each a fixed script: convoScreenCommand and convoColorScreenCommand (mode, validated pane id, the socket from discovery quoted — or those of a line kept in the store, written there from the same; only read), lineAliveCommand (two numbers), convoGatedCommand with gate "free" (the line "/model " and one of four fixed words on its input) or "panel:" and a hex digest the gateway made (one key of modelKeys); validated session name, pane id and Claude session id quoted, numbers
		"web/convo_line_settle.go: res, err := sshx.Exec(ctx, sess.Client(), settingsIdentCommand, 8192, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                       true, // fixed, no arguments: prints the machine's id and name, the user's number and the settings file's path
		"web/corrald_gated.go: res, err := sshx.Exec(pctx, sess.Client(), cmd, maxOut, sshx.ExecOptions{":                                                                                                                                                                                        true, // unified runGated SSH fallback: convoGated fixed script with validated mode, tmux session name, pane id, discovered socket, session id, length spec, gate, and fixed keys; text on stdin only
		"web/corrald_gated.go: scrRes, serr := sshx.Exec(ctx, sess.Client(), convoScreenCommandWithTmux(req.Mode, req.Pane, req.Socket, tmuxTarget), 512<<10, sshx.ExecOptions{Release: steps.Done, Interactive: true, AwaitSlot: req.AwaitSlot})":                                               true, // the same fixed read-only screen capture (every argument quoted), read before a question's draft is cleared: the prompt must still be the one shown, with the cursor on its own-answer row; the request's deadline, the pane lock held until the channel closes
		"web/corrald_gated.go: scrRes, serr := sshx.Exec(pctx, sess.Client(), scrCmd, 512<<10, sshx.ExecOptions{Release: steps.Done, Interactive: true, AwaitSlot: req.AwaitSlot})":                                                                                                              true, // unified convo.PressMenuEnterFor live screen re-check in SSH fallback before pressing Enter on any approval/choice menu; fixed read-only convoScreenCommandWithTmux (or convoColorScreenCommandWithTmux for OpenCode ANSI focus) verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane; holds pane lock until channel closes
		"web/corrald_gated.go: scrRes, serr := sshx.Exec(rctx, sess.Client(), scrCmd, 512<<10, sshx.ExecOptions{Release: steps.Done, Interactive: true, AwaitSlot: req.AwaitSlot})":                                                                                                              true, // readTextScreen: runs only fixed convoScreenCommandWithTmux or agyScreenCommandWithTmux with all arguments quoted via sshx.QuoteShell; read-only screen capture verifying the live screen after pasting free text and before pressing Enter; holds pane lock until channel closes
		"web/conversation.go: res, err := sshx.Exec(ctx, sess.Client(), cmd, sendOut,":                                                                                                                                                                                                           true, // fixed script; a gate of a fixed set (Codex's "c"-prefixed too) or "reply:" and a checked hex digest (replyOK); mode, validated session name and pane id, the socket from discovery and the validated Claude session id quoted, numbers, keys of a fixed set (convoKeys) quoted; the checked text (sendText) on its input (a Codex message with pictures' paths in it: convoGatedPasteCommand, the same script, the message pasted in parts, their lengths checked numbers; a reply's text only pasted: convoGatedFillCommand, its length with \"-\", fillOK)
		"web/convo_model.go: res, err := sshx.Exec(ctx, sess.Client(), convoGatedCommand(gate, sess.CurrentPersistence(), sess.TmuxSession, pane, socket, pid, start, sid, len(text), press, read), 64<<10,":                                                                                     true, // fixed script; mode, validated session name and pane id, the socket from discovery and the validated Claude session id quoted, numbers, keys of a fixed set (convoKeys) quoted; the checked text (sendText) on its input
		"web/convo_opencode.go: res, qerr := sshx.Exec(ctx, sess.Client(), ocQueryCommand(p.log, \"find_title\", p.cwd, title), 4096, sshx.ExecOptions{Interactive: interactive, AwaitSlot: await})":                                                                                             true, // fixed script; the database found open by the user's OpenCode (convoLogOf), the folder it runs in (/proc, no newline) and its validated OSC pane title ("OC | …", no control chars), all quoted
		"web/convo_opencode.go: res, qerr := sshx.Exec(ctx, sess.Client(), ocQueryCommand(p.log, \"find\", p.cwd, strconv.FormatInt(since, 10)), 4096, sshx.ExecOptions{Interactive: interactive, AwaitSlot: await})":                                                                            true, // fixed script; the database found open by the user's OpenCode (convoLogOf), the folder it runs in (/proc, no newline) and a number, all quoted
		"web/convo_opencode.go: res, err := sshx.Exec(ctx, sess.Client(), ocQueryCommand(db, mode, args...), maxBytes, sshx.ExecOptions{Interactive: interactive, AwaitSlot: await})":                                                                                                            true, // fixed read-only python3 sqlite3 (?mode=ro) script (ocExec); db path from locate, fixed mode (tail/since/older/callcheck), validated session id (ocSessionID) and optional verbatim call_id/cursors, all shell-quoted
		"web/convo_devin.go: res, err := sshx.Exec(ctx, sess.Client(), dvQueryCommand(st.log, mode, append([]string{st.sid}, args...)...), dvReadMax, sshx.ExecOptions{Interactive: interactive, AwaitSlot: await})":                                                                             true, // fixed script; the database found open by the user's Devin (convoLogOf) or its default, a fixed mode, the session id (devinSessionID) and numbers, all quoted
		"web/convo_mode.go: res, err = sshx.Exec(ctx, sess.Client(), scrCmd, 256<<10, sshx.ExecOptions{Release: ended.Done, Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                     true, // fixed script (convoScreenCommand); mode, validated pane id and discovery socket quoted; nothing of the person's goes to the host
		"web/convo_reply.go: res, err := sshx.Exec(ctx, sess.Client(), convoScreenJoinedForSession(sess, pane, socket), 512<<10+unwrapMax+64, sshx.ExecOptions{Release: release, Interactive: true, AwaitSlot: 2 * time.Second})":                                                                true, // fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane (visible + joined lines up to unwrapMax); mode, validated pane and discovered socket quoted
		"web/convo_reply.go: res, err := sshx.Exec(ctx, sess.Client(), convoColorScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                true, // fixed read-only ANSI screen capture for OpenCode v2 horizontal focus parsing in /conversation/screen and /conversation/reply; verifies tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane; mode, validated pane and discovered socket quoted
		"web/conversation.go: res, err := sshx.Exec(sctx, sess.Client(), convoGatedCommand(\"free\", sess.CurrentPersistence(), sess.TmuxSession, b.Pane, socket, b.PID, b.Start, b.Session, 0, []string{}, 0), sendOut, sshx.ExecOptions{Stdin: strings.NewReader(\"\"), Release: ended.Done})": true, // a send's bringing the conversation's box back first (a subagent's shown), its words then read: fixed script as a send's, gate "free", no keys; validated pane id, the socket from discovery, the validated session id quoted, numbers; nothing typed
		"web/conversation.go: res, err := sshx.Exec(sctx, sess.Client(), convoColorScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                            true, // a send's look at the box first (words in it already): fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane, colours kept; validated pane id and discovered socket quoted; nothing typed
		"web/conversation.go: if r2, err := sshx.Exec(sctx, sess.Client(), pcmd, 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second}); err == nil {":                                                                                                                        true, // fixed script (convoColorScreenForSession or agyColorScreenForSession): the screen a panel's key left, in the same answer
		"web/convo_quota.go: res, err := sshx.Exec(ctx, sess.Client(), quotaReadCommand(), quotaReadMax, sshx.ExecOptions{})":                                                                                                                                                                    true, // fixed script, no arguments: prints only the account's id and the quota it keeps
		"web/convo_quota.go: _, _ = sshx.Exec(ctx, sess.Client(), quotaRefreshCommand(claudePID), 4<<10, sshx.ExecOptions{})":                                                                                                                                                                    true, // fixed script, numeric PID only: checks shell env, /proc/<pid>/environ, all current user's claude processes in /proc, and ~/.claude/settings.json on-host for CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC (printing only 'skipped', never env/config contents), then runs Claude Code /usage
		"web/convo_panel.go: res, err := sshx.Exec(ctx, sess.Client(), cmd, 512<<10, sshx.ExecOptions{Release: release})":                                                                                                                                                                        true, // fixed script (convoColorScreenForSession or agyColorScreenForSession); mode, validated pane id and discovery socket quoted; only reads
		"web/convo_subscan.go: res, err := sshx.Exec(xctx, sess.Client(), subScanCommand(strings.TrimSuffix(root, \".jsonl\"), detail), subScanOutMax, sshx.ExecOptions{})":                                                                                                                      true, // fixed script; the session's folder, from the log the gateway found, quoted; only reads
		"web/convo_subscan.go: res, err := sshx.Exec(xctx, sess.Client(), agySubScanCommand(root, knownIDs, detail), subScanOutMax, sshx.ExecOptions{})":                                                                                                                                         true, // fixed read-only python3 script; the verified parent agy transcript path and UUID-validated subagent IDs quoted; rejects symlinks via os.lstat
		"web/convo_suggest.go: res, err := sshx.Exec(ctx, sess.Client(), convoColorScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Release: release})":                                                                                                                           true, // fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane, its colours kept; validated pane id and discovery socket quoted; nothing typed
		"web/convo_suggest.go: res, err := sshx.Exec(ctx, sess.Client(), convoColorScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Release: running.Done, Interactive: true, AwaitSlot: 2 * time.Second})":                                                                       true, // greyedSuggestion, before a model/effort switch: fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane; validated pane id and discovery socket quoted; nothing typed
		"web/convo_sent.go: res, err := sshx.Exec(ctx, sess.Client(), convoGatedCommand(freeGate, sess.CurrentPersistence(), sess.TmuxSession, pane, socket, pid, start, sid, 0, enter, sendLines), sendOut,":                                                                                    true, // fixed script as a send's; its gate "free", or Codex's "cfree"; validated pane id, the socket from discovery, the validated session id quoted, numbers, Enter of a fixed set; nothing typed
		"web/convo_mode.go: res, err := sshx.Exec(ctx, sess.Client(), convoGatedCommand(gate, sess.CurrentPersistence(), sess.TmuxSession, pane, socket, pid, start, sid, 0, press, convoModeLines), 16<<10,":                                                                                    true, // fixed script as convoPress's; validated pane id, the socket from discovery, the validated session id quoted, numbers, keys of a fixed set (convoKeys); nothing typed
		"web/convo_codex_note.go: res, err := sshx.Exec(ctx, sess.Client(), convoScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                true, // the pane's screen, read (fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane), to tell Codex's "Implement this plan?" before a reply
		"web/agents_codex_rewind.go: _, err := rewindSend(ctx, p.sess, p.check()+\"tcmd send-keys -t \"+sshx.QuoteShell(p.pane)+\" \"+sshx.QuoteShell(k), 1<<10)":                                                                                                                                true, // a fixed key to that pane (its id checked to match) on validated tmux socket, only while the pane's process is the one found
		"web/agents_codex_rewind.go: out, err := rewindExec(ctx, p.sess, p.check()+\"tcmd capture-pane -p -t \"+sshx.QuoteShell(p.pane), 256<<10)":                                                                                                                                               true, // that pane's screen, likewise
		"web/agents_codex_rewind.go: _, err := rewindSend(ctx, p.sess, p.check()+\"tcmd send-keys -l -t \"+sshx.QuoteShell(p.pane)+\" -- \"+sshx.QuoteShell(text), 1<<10)":                                                                                                                       true, // "/rename <name>" typed (literal, quoted, after --) into the copy's own pane on validated tmux socket, only while its process is the one found
		"web/agents_codex_rewind.go: out, err := rewindExec(ctx, p.sess, p.check()+\"tcmd display-message -p -t \"+sshx.QuoteShell(p.pane)+\" '#{pane_title}'\", 4<<10)":                                                                                                                         true, // that pane's title, likewise
		"web/agents_codex_rewind.go: out, err := rewindSend(ctx, p.sess, \"sh -c \"+sshx.QuoteShell(p.sendSh(how, arg)), 64)":                                                                                                                                                                    true, // a fixed key, or "/rename <name>", to the copy's pane by herdr's own command, in one command with the check that the copy's Codex is still that process (pid and start numbers, the pane and socket quoted), in front, in that pane
		"web/agents_codex_rewind.go: res, err := sshx.Exec(ctx, sess.Client(), \"sh -c \"+sshx.QuoteShell(cmd), 128, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                           true, // whether a process (pid and start numbers) was started "codex fork <id>": its command line read
		"web/agents_codex_rewind.go: out, err = rewindExec(ctx, p.sess, \"sh -c \"+sshx.QuoteShell(cmd), 256)":                                                                                                                                                                                   true, // the copy's own tmux pane's Codex (its process, or that one's one child named codex): its pid, start and fork argument read (the pane's pid quoted)
		"web/agents_codex_rewind.go: res, err := sshx.Exec(ctx, sess.Client(), cmd, limit, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                                     true, // rewindExec: the reviewed commands above (each listed by its own call), run waiting for a side operation's slot
		"web/agents_codex_rewind.go: res, err := sshx.Exec(ctx, sess.Client(), cmd, limit, sshx.ExecOptions{Interactive: true})":                                                                                                                                                                 true, // rewindSend: the reviewed key and text commands above (each listed by its own call), not waiting for a slot
		"web/agents_codex_sessions.go: res, err := sshx.Exec(ctx, sess.Client(), codexSessionsCommand(dir), 256<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                           true, // a folder's Codex conversations from its own database, read only (fixed script; the folder quoted, a query parameter there)
		"web/agents_agy_sessions.go: res, err := sshx.Exec(ctx, sess.Client(), agySessionsCommand(dir), 256<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                               true, // a folder's Antigravity CLI conversations from its own database, read only (fixed script; the folder quoted, a query parameter there)
		"web/agents_new.go: res, err := sshx.Exec(ctx, sess.Client(), agentTmuxCmdWithSocket(name, dir, kind, home, how, tmuxSock), 8<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                     true, // a new agent in a tmux session of its own on the originating terminal's validated tmux socket: its name made here (agentName), the folder checked, optional CODEX_HOME (codex) or CLAUDE_CONFIG_DIR (claude) from forkSource, every value quoted
		"web/tmux_watch.go: res, err := sshx.Exec(cctx, client, checkCmd, 64<<10, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})":                                                                                                                                                           true, // fixed script (tmuxCheckLiveAndReadExitTokensCommand): validated tmux socket/session id + regex-validated exit tokens; checks live panes (detach guard) and reads session-owned exit files before closing StateExited SSH client
		"web/tmux_watch.go: _, derr := sshx.Exec(dctx, client, delCmd, 4<<10, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})":                                                                                                                                                               true, // fixed script (tmuxDeleteExitTokensCommand): regex-validated tokens only, deletes Corral's own ~/.cache/corral/exits/<tok> files after durable SQLite persistence
		"web/convo_mode.go: if r, err := sshx.Exec(ctx, sess.Client(), scrCmd, 256<<10, sshx.ExecOptions{Interactive: true}); err == nil {":                                                                                                                                                      true, // the pane's screen read again (convoScreenCommand or agyScreenCommand) after a Codex/Agy mode key, for its footer drawn late
		"web/convo_went.go: res, err := sshx.Exec(ctx, sess.Client(), wentCommand(strings.TrimSuffix(root, \".jsonl\")+\"/subagents\", minutes, frag), wentOut+(64<<10), sshx.ExecOptions{})":                                                                                                    true, // fixed script; the subagents' folder of the located log, a number and a fragment of the message (the person's own words, sent to that agent already) quoted; only reads, through no link
		"web/convo_sent.go: res, err = sshx.Exec(ctx, sess.Client(), scrCmd, 256<<10, sshx.ExecOptions{Release: release})":                                                                                                                                                                       true, // fixed script (convoScreenCommand or devinColorScreenForSession); mode, validated pane id and discovery socket quoted; nothing of the person's goes to the host
		"web/convo_effort.go: res, err := sshx.Exec(ctx, sess.Client(), convoGatedCommand(gate, sess.CurrentPersistence(), sess.TmuxSession, pane, socket, pid, start, sid, len(text), press, read), 64<<10,":                                                                                    true, // as convo_model.go: fixed script; mode, validated session name and pane id, the socket from discovery and the validated Claude session id quoted, numbers, keys of a fixed set (modelKeys) quoted; the typed "/effort" on its input
		"web/convo_sent.go: res, err = sshx.Exec(ctx, sess.Client(), scrCmd, 256<<10, sshx.ExecOptions{Release: held.Done, Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                      true, // sentEnter's look (convoScreenCommand or devinColorScreenForSession): as enterAgain's
		"web/convo_sent.go: _, err = sshx.Exec(ctx, sess.Client(), convoGatedCommand(freeGate, sess.CurrentPersistence(), sess.TmuxSession, pane, socket, pid, start, sid, 0, enter, sendLines), sendOut,":                                                                                       true, // sentEnter's Enter: as enterAgain's; validated pane id, the socket from discovery, the validated session id quoted, numbers, Enter of a fixed set; nothing typed
		"web/convo_card.go: res, err := sshx.Exec(ctx, sess.Client(), convoColorScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Release: held.Done, Interactive: true, AwaitSlot: 2 * time.Second})":                                                                             true, // cardPress's look: fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane; validated pane id and discovery socket quoted; nothing typed
		"web/convo_box_draft.go: res, err = sshx.Exec(ctx, sess.Client(), screenCmd, 512<<10, sshx.ExecOptions{Release: held.Done, Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                              true, // the box-draft press's screen check: fixed read-only convoColorScreenForSession verifying tmux #{pid}+#{session_id}+#{pane_id}, pane id validated, nothing of the user's executed
		"web/convo_card.go: _, err = sshx.Exec(ctx, sess.Client(), convoGatedCommand(\"card:\"+c.digest, sess.CurrentPersistence(), sess.TmuxSession, pane, socket, pid, start, sid, 0, replyPress(sess.CurrentPersistence(), []string{key}), 0), sendOut,":                                      true, // cardPress's key: the gated script, its card gate a hex digest the gateway made; the validated pane, socket and session id quoted; one digit (checked in convoPress)
		"web/conversation.go: res, err := sshx.Exec(ctx, sess.Client(), freshStatusCommand(b.PID), 64<<10, sshx.ExecOptions{Interactive: interactive, AwaitSlot: await})":                                                                                                                        true, // fixed head of Claude Code's session file in $HOME; the bound pid (a number found by locateConvo); nothing of the person's
		"web/notify_said.go: out, err := sshx.Output(ctx, sess.Client(), codexTailCommand(log, saidCodexTail), saidCodexTail+1024)":                                                                                                                                                              true, // fixed tail -c of a constant size; the Codex log the conversation located or the host's look found (an absolute rollout path, codexLogName), quoted; nothing of the person's
		"web/notify_said.go: out, err := sshx.Output(ctx, sess.Client(), agyTailCommand(l, saidAgyTail), saidAgyTail+1024)":                                                                                                                                                                      true, // fixed: a find -mmin of a constant, then tail -c of a constant size; the Antigravity transcript its conversation located (cleanRemotePath, under brain/, ending .system_generated/logs/transcript_full.jsonl), quoted; nothing of the person's
		"web/notify_said.go: out, err := sshx.Output(ctx, sess.Client(), agyTailCommand(cl, saidAgyTail), saidAgyTail+1024)":                                                                                                                                                                     true, // fixed read-only find -maxdepth 0 -mmin + tail -c fallback reading bounded tail of discovered agy transcript.jsonl when corrald convo.tails is unavailable; path shell-quoted via sshx.QuoteShell, output capped to saidAgyTail+1024
		"web/notify_said.go: out, err := sshx.Output(qctx, sess.Client(), dvTurnCommand(db, sid), 64<<10)":                                                                                                                                                                                       true, // fixed read-only python3 sqlite3 query (mode=ro) inspecting ONLY the latest Devin user turn (sessions.db path from locate/default and validated devinSessionID quoted); nothing of the person's executed
		"web/seen_recheck.go: out, err := sshx.Output(cctx, sess.Client(), logsWroteCommand(files)+\"; \"+hostNowCommand, 64*len(files)+256)":                                                                                                                                                    true, // when logs known for sure were written: Codex rollouts (absolute paths, codexLogName), each quoted; Claude Code sessions by id (claudeSessionID, a UUID, checked) under the account's config; the host's clock; nothing of the person's
		"web/seen_recheck.go: out, err := sshx.Output(ctx, sess.Client(), logsWroteCommand([]string{ref})+\"; \"+hostNowCommand, 512)":                                                                                                                                                           true, // the same, of one pane's log known for sure (paneLogRef), before a "finished" alert
		"web/convo_image.go: res, err := sshx.Exec(ctx, sess.Client(), imageRowCommand(log, uuid), imageLineMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                               true, // fixed grep -m 1 -F; its pattern the validated row uuid (convo.ImageAt) in a fixed "uuid":"…" and the conversation's own located log, both quoted; nothing of the person's
		"web/convo_tmux_cmds.go: out, err := sshx.Output(ctx, sess.Client(), cmdScanCommand(watched...), cmdScanMax)":                                                                                                                                                                            true, // the same fixed script as herdr.go's cmd prober (cmdScanCommand); watched arguments are validated ("w:"/"s:" + UUIDs) and shell-quoted
		"web/convo_codex_title.go: res, err := sshx.Exec(ctx, sess.Client(), codexTitleForSession(sess, b.Pane), 4<<10, sshx.ExecOptions{})":                                                                                                                                                     true, // fixed tmux display-message verifying #{pid}+#{session_id}+#{pane_id} before reading pane_title; validated pane id quoted; nothing of the person's
		"web/conversation.go: res, err = sshx.Exec(sctx, sess.Client(), convoScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                  true, // live read-only screen capture in /conversation/reply V2 path; fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane; mode, validated pane and discovered socket quoted
		"web/conversation.go: res, err := sshx.Exec(sctx, sess.Client(), convoScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                 true, // a Codex/approval command's look first: fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane; mode, validated pane id and discovery socket quoted; nothing typed
		"web/conversation.go: res, err := sshx.Exec(sctx, sess.Client(), agyColorScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                              true, // an agy send/command's look first: fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane (or herdr recent/visible ANSI); mode, validated pane id and discovery socket quoted; nothing typed
		"web/conversation.go: res, err := sshx.Exec(sctx, sess.Client(), devinColorScreenForSession(sess, b.Pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                            true, // a Devin send's look first: fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane (or herdr recent/visible ANSI); mode, validated pane id and discovery socket quoted; nothing typed
		"web/conversation.go: res, err := sshx.Exec(tctx, sess.Client(), initialSessionLogCommand(pid, logPath, initialSessionLogMaxBytes), initialSessionLogMaxBytes+64, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})":                                                          true, // fixed read-only non-symlink regular-file read (capped at 256 KiB, rejects log mtime predating /proc/<pid>) of the agent's own session log located by locateConvo (never from request), pid and path passed shell-quoted via sshx.QuoteShell as arguments to verify 0 completed user turns before marking initial_session_created
		"web/convo_model.go: res, err := sshx.Exec(ctx, sess.Client(), convoScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Release: running.Done, Interactive: true, AwaitSlot: 2 * time.Second})":                                                                              true, // Codex's model picker, each step looked at before its press (review493): fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane; nothing typed
		"web/convo_model.go: res, err := sshx.Exec(lctx, sess.Client(), convoScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Release: running.Done, Interactive: true, AwaitSlot: 2 * time.Second})":                                                                             true, // the same look, leaving its picker after a failure (review498: each Escape of a screen read): fixed script verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane; nothing typed
		"web/agents_fork.go: res, err := sshx.Exec(ctx, sess.Client(), forkFindCommand(kind, id), 8<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                       true, // fixed find in the account's own folders; the session id a UUID (sessionUUID), quoted
		"web/agents_fork.go: cutRes, err := sshx.Exec(ctx, sess.Client(), forkCutCommand(src, at), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                        true, // fixed grep/head; the log found by forkFindCommand and a UUID, quoted
		"web/agents_fork.go: copyRes, err := sshx.Exec(ctx, sess.Client(), forkCopyCommand(src, dst, off, from, id), 64, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                       true, // fixed head|sed; that log, its folder and a UUID the gateway made, quoted; a number; the sed expression of two UUIDs
		"web/agents_fork.go: _, _ = sshx.Exec(ctx, sess.Client(), forkDropCommand(src[:strings.LastIndexByte(src, '/')+1]+id+\".jsonl\"), 64, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                  true, // rm of the copy forkCopy made: that log's folder and the UUID the gateway made, quoted
		"web/convo_roomy.go: res, err := sshx.Exec(lctx, sess.Client(), paneLayoutCommand(pane, socket), 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                               true, // herdr's layout of the pane, read before its picker (2026-11-10): fixed script; the validated pane id and the socket from discovery quoted; nothing typed, nothing pressed
		"web/approval_receipts.go: res, err := sshx.Exec(tctx, sess.Client(), logFileSnapshotCommand(logPath, seedBytes), seedBytes+512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                       true, // receipt cursor: fixed sh script (logFileSnapshotCommand) that stats the agent log (dev, inode, size, last byte) and tails at most seedBytes; its arguments the conversation's own log path and a constant, both quoted; refuses symlinks; read only
		"web/approval_receipts.go: res, err := sshx.Exec(lctx, sess.Client(), locCmd, 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: time.Second})":                                                                                                                                      true, // the same read-only convoLocateCommand / convoLocateTmuxWithIdentity probe the conversation view runs, for the receipt's/reply's pane; validated tmux name, id, socket and pane, quoted; output capped at 64 KiB
		"web/permission_hook.go: res, err := sshx.Exec(cctx, sess.Client(), locCmd, 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                                    true, // verifyTmuxPaneClaudeSessionLive: the same read-only convoLocateTmuxWithIdentity probe, only with approval receipts on; validated tmux name, id, socket and pane, quoted; output capped at 64 KiB
		"web/approval_receipts.go: res, err := sshx.Exec(tctx, req.sess.Client(), cmd, claudeInstanceTailBytes+256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                            true, // receipt check: fixed sh script (logFileReadSinceCommand) that re-checks the log's dev, inode and size and reads only bytes after the recorded offset, at most claudeInstanceTailBytes; arguments quoted numbers and the log path; read only
		"web/convo_reply.go: res, err := sshx.Exec(tctx, sess.Client(), claudeInstanceTailBytesCommand(logPath, tailBytes), tailBytes+64, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                      true, // read-only non-symlink tail -c (bounded by claudeInstanceMaxTailBytes) of the Claude session log the gateway located itself (not from the request), the path passed quoted as an argument, never in the script
		"web/herdr_reply_verify.go: execRes, err := sshx.Exec(tctx, sess.Client(), cmd, tailBytes+convoLocateMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                              true, // fixed read-only probe script (herdrReplyClaudeProbeCommand): reads /proc (or non-symlink project log on non-/proc hosts) and the located Claude log; socket, pane, a UUID-only herdr session id and a numeric byte count are passed quoted as arguments, never in the script
		"web/convo_agy_model.go: res, err := sshx.Exec(mctx, sess.Client(), agyModelsCommand, 128<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                         true, // fixed read-only command listing available agy models (agy models 2>/dev/null), reused by conversation model picker and new-agent dialog; nothing of the request in it
		"web/convo_agy_model.go: res, err := sshx.Exec(ctx, sess.Client(), agySettingsReadCommand, maxSettings+16, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                             true, // fixed read-only script reading ~/.gemini/antigravity-cli/settings.json
		"web/convo_agy_model.go: scrRes, serr := sshx.Exec(sctx, sess.Client(), agyScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                              true, // fixed script reading live agy status bar verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane; nothing typed
		"web/convo_agy_model.go: rawRes, err := sshx.Exec(sctx, sess.Client(), agyColorScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                          true, // fixed script reading live agy screen with ANSI before /model or /effort verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane
		"web/convo_agy_model.go: _, werr := sshx.Exec(ctx2, sess.Client(), agySettingsWriteCommand(now, fixed), 4096, sshx.ExecOptions{Stdin: bytes.NewReader(fixed), Interactive: true, AwaitSlot: 2 * time.Second})":                                                                           true, // fixed CAS restore of ~/.gemini/antigravity-cli/settings.json top-level model key; arguments are hex sha256 digests and byte length
		"web/convo_agy_model.go: _, err = sshx.Exec(ctx, sess.Client(), cmd, sendOut, sshx.ExecOptions{Stdin: strings.NewReader(slashCmd), Interactive: true, AwaitSlot: pressSlotWait(\"model\")})":                                                                                             true, // convoGatedCommand with afree:<digest> gate sending validated /model <id> or /effort <level> on stdin
		"web/convo_agy_model.go: scrRes, serr := sshx.Exec(pctx, sess.Client(), agyScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Interactive: true})":                                                                                                                          true, // fixed script polling live agy status bar after /model or /effort verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane
		"web/convo_quota.go: res, err := sshx.Exec(ctx, client, agyQuotaCommand(), quotaReadMax, sshx.ExecOptions{})":                                                                                                                                                                            true, // fixed read-only command running unmodified agy login --status (when oauth token file exists), agy usage / -p /usage and -p /credits --output-format json in parallel on demand, gated by 15-min per-account gateway memory and ~/.cache/corral/agy-usage-asked* host markers (max 3 distinct accounts/host/15m); never reads token contents; nothing of the request in it
		"web/convo_quota.go: _, _ = sshx.Exec(cctx, client, agyQuotaClearMarkerForHashCommand(h), 256, sshx.ExecOptions{})":                                                                                                                                                                      true, // fixed cleanup removing only Corral's own ~/.cache/corral/agy-usage-asked.<hexHash> marker (strictly validated 16-hex SHA-256 prefix) after a timed-out or unparseable fetch; refuses symlinks and non-owned dirs
		"web/convo_quota.go: _, _ = sshx.Exec(cctx, client, agyQuotaClearMarkerCommand(), 256, sshx.ExecOptions{})":                                                                                                                                                                              true, // fixed cleanup removing only Corral's own ~/.cache/corral/agy-usage-asked marker after a timed-out or unparseable fetch; nothing of the request in it
		"web/convo_agy_account.go: res, err := sshx.Exec(pctx, client, agyHostAuthProbeCommand(sid, hintPID), agyAuthProbeOutMax, sshx.ExecOptions{})":                                                                                                                                           true, // fixed read-only python3 -I (with POSIX sh fallback) metadata probe: calls ONLY os.lstat (size+mtime, never opens or reads contents) on ~/.gemini/antigravity-cli/antigravity-oauth-token* and inspects current user's /proc for agy session/shared-server PID + start_ticks; validated UUID sid and numeric hintPID shell-quoted; output capped at 4 KiB
		"web/convo_agy_account.go: lres, lerr := sshx.Exec(lctx, client, agyLoginStatusCommand(), agyLoginStatusOutMax, sshx.ExecOptions{})":                                                                                                                                                     true, // fixed read-only command running Antigravity CLI's public `AGY_CLI_DISABLE_AUTO_UPDATE=true agy login --status` when token_sig changes (debounced 15s) or on explicit agy-account-ack; never reads credential files directly; output capped at 4 KiB
		"web/convo_agy_account.go: _, err := sshx.Exec(rctx, client, agyServerRestartCommand(), 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                          true, // fixed allowlisted command `AGY_CLI_DISABLE_AUTO_UPDATE=true agy server restart --force` invoked ONLY when the user explicitly confirms restart_shared_server=true on POST /api/sessions/{id}/agents/restart; zero user input
		"web/agy_account_switch.go: _, err := sshx.Exec(runCtx, client, agySwitchDriverCommand(), agySwitchDriverOutMax, sshx.ExecOptions{":                                                                                                                                                      true, // fixed zero-user-arg python3 -I driver running ONLY `AGY_CLI_DISABLE_AUTO_UPDATE=true agy logout` and `agy login --no-browser` inside pty.openpty()+os.setsid() with sys.stdin EOF process-group cleanup watchdog; OAuth code passed exclusively on stdin JSON pipe (never argv/logs), auth_url strictly validated to https://*.google.com, never touches antigravity-oauth-token* files
		"web/convo_quota.go: res, err := sshx.Exec(ctx, sess.Client(), claudeAuthStatusCommand(), claudeAuthStatusMax, sshx.ExecOptions{})":                                                                                                                                                      true, // fixed read-only command running Claude Code's public `claude auth status`; prints non-secret subscription status JSON, nothing of the request in it
		"web/convo_quota.go: res, err := sshx.Exec(ctx, sess.Client(), claudeLogoutCheckCommand(), claudeAuthStatusMax, sshx.ExecOptions{})":                                                                                                                                                     true, // fixed read-only command running Claude Code's public `claude auth status` only when ~/.claude.json or ~/.claude exists; prints non-secret subscription status JSON to prune explicitly logged-out hosts, nothing of the request in it
		"web/convo_agy_input.go: res, serr := sshx.Exec(ctx, sess.Client(), agyColorScreenForSession(sess, pane, socket), opts.MaxBytes, sshx.ExecOptions{":                                                                                                                                      true, // unified readAgyColorScreenWithColsOpts fallback: fixed read-only agyColorScreenForSession verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane (or herdr recent/visible ANSI); mode, validated pane id and discovery socket quoted; nothing typed
		"web/convo_agy_actions.go: lr, lerr := sshx.Exec(ctx, sess.Client(), locCmd, convoLocateMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                           true, // fixed read-only convoLocateCommand / convoLocateTmuxWithIdentity probe for agy-dismiss-survey, agy-trust, and skip-update foreground verification; validated tmux name, id, socket and pane quoted; output capped at convoLocateMax
		"web/convo_agy_actions.go: _, err := sshx.Exec(ctx, sess.Client(), tmuxStartupKeyCommand(sess, pane, tmuxKey), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                    true, // fixed tmux send-keys script for verified startup workspace-trust and update-skip dialogs (claude/codex only); checks bound tmux #{pid}+#{session_id}+#{pane_id} atomically before sending allowlisted Escape/Up/Down/Enter after foreground (pid, start), digest, and cursor verification
		"web/convo_agy_input.go: res, err = sshx.Exec(rctx, sess.Client(), agyColorScreenForSession(sess, b.Pane, \"\"), 256<<10, sshx.ExecOptions{})":                                                                                                                                           true, // fixed read-only tmux capture-pane -e for agy waiting/mode detection verifying #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane; nothing typed
		"web/convo_devin_input.go: res, err = sshx.Exec(rctx, sess.Client(), devinScreenForSession(sess, b.Pane, \"\"), 256<<10, sshx.ExecOptions{})":                                                                                                                                            true, // fixed read-only tmux capture-pane for Devin waiting detection verifying #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane; nothing typed
		"web/convo_opencode_input.go: res, err := sshx.Exec(rctx, sess.Client(), convoScreenForSession(sess, b.Pane, \"\"), 256<<10, sshx.ExecOptions{})":                                                                                                                                        true, // the same fixed read-only screen capture as the conversation's (convoScreenCommandWithTmux: the bound tmux #{session_id}/socket checked, then capture-pane of a validated pane id, quoted), for OpenCode 2's waiting detection on plain tmux; output capped at 256 KiB; nothing typed
		"web/convo_devin_model.go: res, err := sshx.Exec(rctx, sess.Client(), devinDBModelCommand(db, \"current\", sid), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                 true, // fixed read-only python3 -I sqlite3 (?mode=ro) query reading sessions.model for validated devinSessionID from discovered sessions.db; all args quoted
		"web/convo_devin_model.go: res, err := sshx.Exec(rctx, sess.Client(), devinDBModelCommand(db, \"known\"), 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                      true, // fixed read-only python3 -I sqlite3 (?mode=ro) query listing distinct sessions.model values from discovered sessions.db; db path quoted
		"web/convo_devin_model.go: res, err := sshx.Exec(cctx, sess.Client(), devinModelsCacheCommand(), devinModelCacheOutMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                true, // fixed read-only python3 -I script from cd / reading only $HOME/.cache/devin/cli/model_configs_v7.*.bin via dir_fd O_DIRECTORY|O_NOFOLLOW + uid/nlink/size checks; emits only non-secret model group metadata
		"web/convo_devin_model.go: res, err := sshx.Exec(rctx, sess.Client(), convoColorScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Release: running.Done, Interactive: true, AwaitSlot: 2 * time.Second})":                                                                  true, // fixed read-only screen capture with ANSI verifying tmux #{pid}+#{session_id}+#{pane_id} atomically before/after capture-pane for Devin /model picker; nothing typed
		"web/convo_agy_db.go: out, err := sshx.Output(qctx, sess.Client(), agyDBErrorsCommand(dbPath, minIdx), agyDBErrorsMax)":                                                                                                                                                                  true, // fixed read-only python3 sqlite3 (?mode=ro) query reading step_type=17 ERROR_MESSAGE rows from agy's conversations/<sid>.db; path derived from st.log + validated UUID, minIdx integer
		"web/convo_agy_db.go: res, err := sshx.Exec(qctx, sess.Client(), agyDBTurnStepsCommand(dbPath, plannerStepIdx), agyDBTurnStepsMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                     true, // fixed read-only python3 -I sqlite3 (?mode=ro) query reading step_type IN (15, 132) rows from agy's conversations/<sid>.db for multi-call approval disambiguation; path derived from st.log + validated UUID, plannerStepIdx integer
		"web/convo_agy_db.go: out, err := sshx.Output(qctx, sess.Client(), agyWaitingSubagentsCommand(dbPath, parentSID), agyWaitSubMax)":                                                                                                                                                        true, // fixed read-only python3 -I sqlite3 (?mode=ro) query reading non-killed descendant waiting subagents from agy's conversation_summaries.db; path derived from st.log + validated UUID, parentSID UUID quoted
		"web/approval_readonly.go: res, err := sshx.Exec(tctx, sess.Client(), agyReadonlyTailCommand(logPath, agyReadonlyTailBytes), agyReadonlyTailBytes+64, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                  true, // fixed read-only non-symlink tail -c of the Antigravity transcript_full.jsonl located by the gateway (not from request) for A+ read-only approval summary; path quoted as argument
		"web/approval_readonly.go: res, err := sshx.Exec(qctx, sess.Client(), dvPendingToolCommand(dbPath, resolvedSID), dvPendingReadMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                     true, // fixed read-only python3 -I sqlite3 (?mode=ro) query reading ONLY the latest pending tool_calls of validated devinSessionID from discovered sessions.db for A+ read-only approval summary; all args quoted
		"web/devinhook.go: res, err := sshx.Exec(ctx, c, devinHookRead, 4<<20, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                                                 true, // fixed read-only inspection of $HOME/.config/devin/config.json (symlink/nlink/base64/sha256 availability) and `devin --version` with timeout 5; zero user-supplied shell text
		"web/devinhook.go: res, err := sshx.Exec(ctx, c, cmd, 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second, Stdin: bytes.NewReader(body)})":                                                                                                                              true, // fixed atomic config writer (devinHookWrite) updating $HOME/.config/devin/config.json under lock directory with 0600 temp file + sha256 CAS check; only validated hex sha256 args quoted, JSON written via stdin after explicit user consent
		"web/devin_approval.go: res, err := sshx.Exec(ctx, sess.Client(), cmd, 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second, Stdin: strings.NewReader(pm.marker + \"\\n\")})":                                                                                            true, // fixed read-only python3 -I sqlite3 (?mode=ro) query checking message_nodes role=tool rejection adoption for validated devinSessionID and tool_use_id; reject marker passed exclusively on stdin (never argv) and never echoed
		"web/devin_approval.go: res, err := sshx.Exec(ctx, sess.Client(), dvToolCallStateCommand(dbPath, sid, callID), 2048, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                   true, // fixed read-only python3 -I sqlite3 (?mode=ro) query reading ONLY tool_call_state for validated devinSessionID and tool_use_id to cross-check Devin PostToolUse results; all args quoted
		"web/herdr_agytitle.go: res, err := sshx.Exec(ctx, sess.Client(), agyTitlesCommand(socket), agyTitleScanMax, sshx.ExecOptions{})":                                                                                                                                                        true, // fixed read-only python3 scan of the user's agy panes on this herdr socket, reading conversation_summaries.db (?mode=ro) and recent USER_INPUT lines; socket from discovery quoted
		"web/pane_inspect.go: res, err := sshx.Exec(ctx, sess.Client(), tmuxPaneInspectCommandWithSocket(sess.CurrentTmuxSession(), boundID, pane, tmuxSocketOf(sess)), 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                true, // fixed read-only tmux list-sessions + list-panes + display-message + ps inspection of validated tmux session, bound session_id, pane id, and socket; nothing of the user's executed
		"web/api_sessions.go: idRes, err := sshx.Exec(rctx, sess.Client(), tmuxResolveSessionIDCommandWithSocket(oldName, sock), 512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                          true, // fixed read-only tmux list-sessions/display-message to resolve and CAS-bind session_id before renaming; oldName and socket validated and shell-quoted
		"web/api_sessions.go: res, err := sshx.Exec(rctx, sess.Client(), tmuxRenameCommandWithSocket(oldName, name, boundID, sock), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                      true, // fixed script checking bound session_id and duplicate then running tmux rename-session by session_id on validated socket; oldName, name, boundID, and sock validated and shell-quoted
		"web/api_sessions.go: res, err := sshx.Exec(rctx, sess.Client(), cmd, 512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                                                             true, // bindTmuxSessionIDOnAttach: fixed read-only tmuxResolveSessionIDCommandWithSocket or tmuxResolveSessionByIDCommandWithSocket to bind immutable session_id and server identity on attach; all inputs validated and shell-quoted
		"web/api_sessions.go: vRes, vErr := sshx.Exec(vctx, client, tmuxResolveSessionByIDCommandWithSocket(choice.SessionID, targetSock), 512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                true, // openSession: fixed read-only tmux display-message verifying picker session_id still matches the displayed session_name on targetSock before attach; session_id and targetSock validated and shell-quoted
		"web/api_sessions.go: res, err := sshx.Exec(rctx, sess.Client(), tmuxPrefixCommandWithSession(name, boundID, sock), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                               true, // refreshTmuxPrefix: fixed read-only tmux show-options -v/-gv prefix on validated socket to drive the tmux shortcut panel; bound session_id ($N) separated from name fallback and sock shell-quoted, output strictly validated against C-x/M-x prefix grammar
		"web/api_sessions.go: idRes, err := sshx.Exec(rctx, sess.Client(), tmuxResolveSessionIDCommandWithSocket(muxName, sock), 512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                          true, // apiEndSession: fixed read-only tmux list-sessions/display-message when no ID was bound on attach, only to detect a missing session (an existing one is refused, never bound); muxName and sock validated and shell-quoted
		"web/api_sessions.go: vRes, err := sshx.Exec(vctx, sess.Client(), tmuxVerifySessionCommandWithSocket(muxName, boundID, sock), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                     true, // apiEndSession: fixed read-only tmux list-sessions verifying boundID ($<digits>) still exists with muxName on validated socket before ending; all inputs validated and shell-quoted
		"web/api_sessions.go: kRes, err := sshx.Exec(ectx, sess.Client(), tmuxKillSessionCommandWithSocket(boundID, sock), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                               true, // apiEndSession: fixed detached delayed script (sleep 0.5; exec tmux -u [-L/-S sock] kill-session -t $1) targeting strictly validated tmux session_id ($<digits>) and socket shell-quoted
		"web/api_sessions.go: sRes, serr := sshx.Exec(sctx, sess.Client(), herdrStopSessionSyncCommand(muxName), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                         true, // apiEndSession: fixed synchronous `herdr [--session $1] server stop` when herdr.Discover reports not running, to verify missing socket vs permission/connect error; validated name shell-quoted
		"web/api_sessions.go: res, err := sshx.Exec(ectx, sess.Client(), herdrStopSessionCommand(muxName), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                               true, // apiEndSession: fixed detached delayed script (sleep 0.5; exec herdr [--session $1] server stop); validated herdr session name shell-quoted
		"web/api_sessions.go: res, err := sshx.Exec(ctx, sess.Client(), tmuxScrollbackCommandWithTarget(muxName, sess.CurrentTmuxSessionID(), tmuxSocketOf(sess)), tmuxScrollbackMaxBytes, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                     true, // apiSessionScrollback: fixed read-only tmux capture-pane -p -J -S -3000 targeting immutable session_id on validated socket for owner's running tmux session; bounded to 1 MiB, nothing typed
		"web/api_sessions.go: res, err := sshx.Exec(ctx, sess.Client(), tmuxFocusPaneCommand(id.SocketPath, id.SessionID, id.ServerPID, b.Pane), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                          true, // apiSessionTmuxFocusPane: fixed script verifying required tmux #{pid}+#{session_id} binding and pane membership via list-panes -s then running session-scoped select-window -t $sid:@win \; select-pane -t $sid:@win.%pane for owner's running tmux session; all args validated and shell-quoted, no name fallback
		"web/pane_env.go: res, execErr := sshx.Exec(ctx, sess.Client(), procEnvironByPIDCommand(targetPID), paneEnvReadMax+512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                true, // fixed read-only /proc/<pid>/environ read of foreground PID resolved via herdr pane.process_info for the owner's session; pid is a positive integer, quoted
		"web/pane_env.go: res, execErr := sshx.Exec(ctx, sess.Client(), tmuxPaneEnvironCommandWithSocketAndWrapper(sess.CurrentTmuxSession(), boundID, pane, tmuxSocketOf(sess), s.exitedAgentsEnabled()), paneEnvReadMax+512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})": true, // fixed read-only tmux list-sessions + list-panes + foreground PID + /proc/<pid>/environ read of validated tmux session, bound session_id, pane id, socket, and fixed 0/1 wrapper-descent flag; nothing of the user's executed
		"web/subscriptions.go: res, err := sshx.Exec(ctx, sess.Client(), quotaReadCommand(), quotaReadMax, sshx.ExecOptions{})":                                                                                                                                                                  true, // same fixed quotaReadCommand as convo_quota.go on manual refresh, strictly 5-min rate-limited per account
		"web/subscriptions.go: _, execErr := sshx.Exec(ctx, sess.Client(), quotaRefreshCommand(claudePID), 4<<10, sshx.ExecOptions{})":                                                                                                                                                           true, // same fixed quotaRefreshCommand(claudePID) as convo_quota.go on manual refresh, strictly 5-min rate-limited per account and gated by 15-min on-host & gateway limit
		"web/subscriptions_providers.go: res, err := sshx.Exec(ctx, sess.Client(), devinQuotaReadCommand(), devinQuotaReadMax, sshx.ExecOptions{})":                                                                                                                                              true, // fixed read-only python3 -I script from cd / reading only $HOME/.cache/devin/cli one component at a time with O_DIRECTORY|O_NOFOLLOW + uid checks and file O_NOFOLLOW + fstat(S_ISREG, st_nlink==1, st_uid==getuid, <=4MiB) + bounded read; emits only numeric/bool plan/quota fields + user_id (no email), throttled per (owner, host)
		"web/subscriptions_providers.go: res, err := sshx.Exec(ctx, sess.Client(), opencodeQuotaCommand(), opencodeQuotaMax, sshx.ExecOptions{})":                                                                                                                                                true, // fixed read-only command requiring coreutils timeout -k 5 30 (exits 76 if absent), validating localhost URL from opencode service status (exits 75 if not running, no --standalone), querying experimental.usage.limits and (only when data is null) non-secret integration.get opencode metadata, strictly under both per-(user,host,provider) and per-workspace SQLite cooldowns
		"web/subscriptions_providers.go: res, err := sshx.Exec(ctx, sess.Client(), codexLogoutCheckCommand(), claudeAuthStatusMax, sshx.ExecOptions{})":                                                                                                                                          true, // fixed read-only command running `codex login status` across existing ~/.codex and up to 8 custom CODEX_HOME dirs from current user's /proc/[0-9]*/environ; prints non-secret login status lines to prune explicitly logged-out hosts, nothing of the request in it
		"web/agents_sessions_search.go: res, err := sshx.Exec(ctx, sess.Client(), agentSessionsListCommand(params), agentHistoryListOutMax, sshx.ExecOptions{":                                                                                                                                   true, // fixed read-only python3 -I script scanning claude/codex/devin/opencode/agy local session stores (?mode=ro) with bounded 384 KiB output and 5s soft deadline; JSON params shell-quoted, cached file manifest on stdin only
		"web/agents_sessions_body.go: res, err := sshx.Exec(execCtx, sess.Client(), agentSessionsBodyCommand(params), agentBodySearchOutMax, sshx.ExecOptions{":                                                                                                                                  true, // fixed read-only python3 -I full-text search under nice/ionice scanning visible user/assistant text across claude/codex/devin/opencode/agy (?mode=ro) with 6s soft deadline, 32 MiB byte cap, 384 KiB output cap, stdin-EOF watchdog for immediate process termination, and 1-per-host concurrency; JSON params shell-quoted
		"web/agents_sessions_preview.go: res, err := sshx.Exec(ctx, sess.Client(), agentSessionsPreviewCommand(params), agentPreviewOutMax, sshx.ExecOptions{":                                                                                                                                   true, // fixed read-only python3 -I preview script reading at most 2 MiB head+tail of one validated conversation across claude/codex/devin/opencode/agy (?mode=ro) with 128 KiB output cap; validated kind/session/dir/hit_loc JSON params shell-quoted
		"web/convo_opencode_model.go: res, err := sshx.Exec(rctx, sess.Client(), ocDefaultModelCommand(cwd), 256, sshx.ExecOptions{})":                                                                                                                                                           true, // fixed read-only python3 -I script parsing opencode.json{,c}/config.json on the host and returning only the model field (<=200 chars, bounded to 256 bytes); credentials/apiKeys are never returned; cwd from /proc quoted
		"web/convo_fresh_model.go: res, err := sshx.Exec(ctx, sess.Client(), agyColorScreenForSession(sess, b.Pane, \"\"), 256<<10, sshx.ExecOptions{})":                                                                                                                                         true, // fixed read-only tmux capture-pane -e verifying #{pid}+#{session_id}+#{pane_id} for fresh agy status bar model/mode detection; nothing typed
		"web/convo_fresh_model.go: res, err := sshx.Exec(ctx, sess.Client(), convoColorScreenForSession(sess, b.Pane, \"\"), 256<<10, sshx.ExecOptions{})":                                                                                                                                       true, // fixed read-only tmux capture-pane -e verifying #{pid}+#{session_id}+#{pane_id} for fresh Codex status bar model detection; nothing typed
		"web/convo_fresh_model.go: res, err := sshx.Exec(ctx, sess.Client(), convoScreenForSession(sess, b.Pane, \"\"), 256<<10, sshx.ExecOptions{})":                                                                                                                                            true, // fixed read-only tmux capture-pane verifying #{pid}+#{session_id}+#{pane_id} for fresh Claude Code screen model detection; nothing typed
		"web/convo_fresh_model.go: res, err := sshx.Exec(ctx, sess.Client(), cmd, 256, sshx.ExecOptions{})":                                                                                                                                                                                      true, // freshProcModelCommand: fixed read-only python3 -I script reading ONLY /proc/<pid>/stat (start-time check) and /proc/<pid>/cmdline (--model/-m/Codex -c model=..., skipping known option values, optional --resume/-r, stopping at --); never reads /proc/<pid>/environ or any config file; outputs only ASCII known-family model (<=64 chars); validated agent and numeric pid/start shell-quoted; stdout capped at 256 bytes
		"web/convo_opencode_model.go: mRes, err := sshx.Exec(apiCtx, sess.Client(), ocAPICommand(\"GET\", \"/api/model\", \"\"), 2<<20, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                        true, // fixed read-only opencode api GET /api/model listing configured models, reused by conversation model picker and new-agent dialog
		"web/convo_opencode_model.go: cliRes, cliErr := sshx.Exec(mctx, sess.Client(), ocModelsCLICommand(), 1<<20, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                                            true, // fixed read-only opencode models CLI fallback when opencode api GET /api/model returns empty or times out on cold v2.5+ daemon start; zero user input
		"web/convo_opencode_model.go: pRes, perr := sshx.Exec(mctx, sess.Client(), ocAPICommand(\"GET\", \"/api/provider\", \"\"), 256<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                    true, // fixed read-only opencode api GET /api/provider listing configured providers, reused by conversation model picker and new-agent dialog
		"web/convo_opencode_model.go: sRes, err := sshx.Exec(sctx, sess.Client(), ocAPICommand(\"GET\", \"/api/session/\"+sid, \"\"), 256<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})":                                                                                 true, // fixed read-only opencode api GET /api/session/<validated ocSessionID>
		"web/convo_opencode_model.go: if _, err := sshx.Exec(rctx, sess.Client(), ocAPICommand(\"POST\", \"/api/session/\"+sid+\"/agent\", string(body)), 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second}); err != nil {":                                                true, // fixed opencode api POST /api/session/<validated ocSessionID>/agent with validated mode (build|plan) JSON body
		"web/convo_opencode_model.go: if _, err := sshx.Exec(rctx, sess.Client(), ocAPICommand(\"POST\", \"/api/session/\"+sid+\"/model\", string(body)), 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second}); err != nil {":                                                true, // fixed opencode api POST /api/session/<validated ocSessionID>/model with validated provider/id/variant JSON body
		"web/convo_rewind.go: res, err := sshx.Exec(ctx, sess.Client(), cmd, limit, sshx.ExecOptions{Interactive: true, AwaitSlot: await, Release: inflight.Done})":                                                                                                                              true, // fixed Claude Code rewind scripts: convoLocateCommand, tmux pane_pid/capture-pane checks, and identity-gated send-keys with validated pane/pid/start/session and fixed allowlisted keys (esc, up, down, enter, ctrl+c), all quoted
		"term/session.go: s.rec.Output(p)":                                                                                                                                          true, // the session recorder, not a process
		"corrald/daemon/cli.go: proc, err := os.StartProcess(exe, argv, &os.ProcAttr{":                                                                                              true, // corrald serve detaching: re-executes its own binary (os.Executable) with fixed serve arguments; runs on the user's host, never anything from a request
		"corrald/daemon/handoff.go: proc, err := os.StartProcess(\"/proc/self/fd/6\", argv, &os.ProcAttr{":                                                                          true, // hot update: executes the pinned open FD (fd 6) of the new corrald only after LibDir/parent dir ownership & 0700 checks, O_NOFOLLOW open, fstat owner/0700 checks, release match, and SHA-256 verification on that open FD
		"corrald/agent/tmux_exec.go: if err := cmd.Run(); err != nil {":                                                                                                             true, // single allowlisted host tmux executor: runs tmux directly (never sh) from fixed paths with args passed individually and strictly validated against read-only display-message subcommand
		"corrald/gw/dist.go: return cmd.Output()":                                                                                                                                   true, // gateway startup: executes bundled local corrald binary with fixed subcommand ("version" or "manifest") to read metadata
		"web/corrald_agent.go: return sshx.Output(ctx, sess.Client(), convoTailsCommand(logs), maxBytes)":                                                                           true, // fixed read-only tail script fallback when corrald convo.tails is unavailable; quoted paths of discovered agent logs
		"web/host_caps.go: out, err := sshx.Exec(pctx, c, hostCapsCommandWithSocket(nonce, sock), 16<<10, sshx.ExecOptions{":                                                        true, // fixed read-only POSIX script probing uname -s/-m, /proc readability, python3/sqlite3, container/WSL hints, tmux -V/ls (on optional validated socket), herdr --version, and agent CLIs over an existing SSH client; nonce and sock shell-quoted
		"herdr/installer.go: return sshx.Exec(ctx, c, cmd, limit, sshx.ExecOptions{":                                                                                                true, // herdr gateway installer: single exec helper running only fixed POSIX scripts in internal/herdr/installer.go (probe, prepare dirs, verify --version, atomic mv, cleanup temp) with gateway-generated arguments quoted via sshx.QuoteShell
		"corrald/gw/exec.go: res, err := sshx.Exec(ctx, c, cmd, limit, opt)":                                                                                                        true, // corrald gateway installer/lifecycle: single exec helper running only fixed scripts from corrald/gw/commands.go with sshx.QuoteShell arguments
		"web/tmux_watch.go: res, err = sshx.Exec(rctx, client, cmd, tmuxWatchMaxOutput, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})":                                        true, // fixed read-only tmuxHostWatcher scan: runs convoLocateTmuxAllWithSocket(sock) with fixed list-panes -a -F format string, validated socket path, and /proc agent discovery over low-priority non-interactive SSH exec
		"web/tmux_watch.go: res, err := sshx.Exec(rctx, client, cmd, tmuxAgyEvidenceMaxBytes, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})":                                  true, // fixed read-only tmuxAgyEvidenceCommand probing agy transcript mtime/tail state, /proc/<pid>/task/*/children + fd, and tmux capture-pane status line for agy >8s silent-tool Working retention; all inputs validated and shell-quoted, output capped to tmuxAgyEvidenceMaxBytes, nothing typed
		"web/notify.go: res, err := sshx.Exec(ctx, sess.Client(), tmuxReadPaneScreenCommand(sid, srvPID, sock, pane), 256<<10, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})": true, // fixed read-only wait-alert screen capture for tmux: verifies pane #{pid} and #{session_id} match bound server/session identity on bound socket before capture-pane on validated tmuxPane; nothing typed
		"web/conversation.go: chkRes, chkErr := sshx.Exec(ctx, sess.Client(), tmuxCheckPaneCommand(boundSock, tmuxName, boundID, boundSrv, tmuxPaneArg), 8<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})": true, // fixed read-only lightweight tmux display-message ownership check when a pane is absent from the shared host list-panes cache; validated socket/session/server/pane args shell-quoted; no /proc scan, nothing typed
		"web/agent_launch_meta.go: res, err := sshx.Exec(rctx, sess.Client(), cmd, agentLaunchInfoOutMax, sshx.ExecOptions{":                                                                                                      true, // fixed read-only pre-launch probe & config reader: checks dir existence/access, optional agent CLI presence, herdr/tmux backend availability, and runs isolated python3 -I reading fixed CLI config paths (<=64 KiB, no external symlinks) emitting only validated model/effort fields with nonce prefix; raw config bytes and secrets never leave the host; all args shell-quoted; output capped at 8 KiB
		// Reviewed SSH OpenChannel and subsystem ("sftp") call sites:
		`sshx/exec.go: ch, reqs, err := c.OpenChannel("session", nil) // waits for the host to answer, or for the connection to end`: true, // sshx.Exec/Output session channel; exec callers are registered above
		`sshx/guard.go: return c.OpenChannel("direct-tcpip", ssh.Marshal(&struct {`:                                                  true, // sshx.DialVia TCP port forwarding through an already-authenticated SSH connection (bounded by netguard & session quotas)
		`sshx/guard.go: return c.OpenChannel("direct-streamlocal@openssh.com", ssh.Marshal(&struct {`:                                true, // sshx.DialVia Unix socket forwarding (herdr, corrald, code-server) through an already-authenticated SSH connection
		`corrald/gw/exec.go: ch, reqs, err := c.OpenChannel("session", nil)`:                                                         true, // corrald gateway SFTP session channel for uploading bundled corrald binary or reading instance-token
		`corrald/gw/exec.go: ok, err := ch.SendRequest("subsystem", true, ssh.Marshal(&struct{ Name string }{"sftp"}))`:              true, // corrald gateway SFTP subsystem request for uploading bundled corrald binary or reading instance-token
		`herdr/installer.go: ch, reqs, err := c.OpenChannel("session", nil)`:                                                         true, // herdr gateway installer SFTP session channel for uploading bundled herdr binary
		`herdr/installer.go: ok, err := ch.SendRequest("subsystem", true, ssh.Marshal(&struct{ Name string }{"sftp"}))`:              true, // herdr gateway installer SFTP subsystem request for uploading bundled herdr binary
		`web/api_sessions.go: ch, reqs, err := c.OpenChannel("session", nil)`:                                                        true, // web SFTP client session channel for file browser, upload/download, and agent log reads
		`web/api_sessions.go: ok, err := ch.SendRequest("subsystem", true, ssh.Marshal(&struct{ Name string }{"sftp"}))`:             true, // web SFTP client subsystem request for file browser, upload/download, and agent log reads
		`web/api_pane_ws.go: ch, reqs, serr := client.OpenChannel("session", nil)`:                                                   true, // single-pane WebSocket PTY session channel for direct herdr terminal attach
		`web/host_caps.go: ch, reqs, err := c.OpenChannel("session", nil)`:                                                           true, // probeSFTPSubsystem: read-only session channel opened under SessionSFTP slot and 2s timeout
		`web/host_caps.go: ok, serr := ch.SendRequest("subsystem", true, ssh.Marshal(&struct{ Name string }{"sftp"}))`:               true, // probeSFTPSubsystem: read-only SFTP subsystem availability check; transfers no files and closes immediately
		`web/host_caps.go: ch, reqs, err := c.OpenChannel("direct-streamlocal@openssh.com", ssh.Marshal(&struct {`:                   true, // probeStreamLocalForwarding: read-only probe against fixed non-existent path "/corral-streamlocal-probe-nonexistent" under 2s timeout to detect AllowStreamLocalForwarding policy
		// Antigravity ACP host worker & gateway conversion/launch call sites (all fixed POSIX scripts with sshx.QuoteShell positional args or allowlisted os.StartProcess):
		`corrald/daemon/acp_worker.go: return os.StartProcess(exe, argv, &attrCopy)`:                                                                                                                           true, // detached agy-acp-worker self-exec / direct agy acp spawn (allowlisted in daemon/static_test.go)
		`web/agents_convert_agy.go: if res, err := sshx.Exec(ctx, sess.Client(), cmd, 8<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second}); err == nil {`:                                   true, // read-only /proc/<pid>/cwd and /proc/<pid>/cmdline inspection for integer info.PID
		`web/agents_convert_agy.go: _, _ = sshx.Exec(ctx, sess.Client(), killPaneFgGroupCommand(info.HerdrShellPID, info.HerdrFgPGID), 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})`: true, // fixed killPaneFgGroupCommand helper from agents_restart.go during intentional Terminal->ACP conversion stop
		`web/agents_convert_agy.go: _, _ = sshx.Exec(ctx, sess.Client(), killCmd, 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})`:                                                      true, // fixed tmux C-c / TERM stop script with validated tsock, pane, and integer pid positional args
		`web/agents_convert_agy.go: res, err := sshx.Exec(ctx, client, cmd, 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 1 * time.Second})`:                                                             true, // read-only flock -n -x probe on validated UUID presence/<sid>.lock
		`web/agents_convert_agy.go: if err := sess.Start(cmd); err != nil {`:                                                                                                                                   true, // fixed flock -n 9 script on validated UUID <stateDir>/acp/locks/<sid>.convert.lock
		`web/agents_convert_agy.go: _, err := sshx.Exec(ctx, sess.Client(), cmd, 4<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})`:                                                      true, // rollbackTerminalAgyStart reusing reviewed tmuxRestartPaneCommand from agents_restart.go
		`web/agents_convert_agy.go: res, err := sshx.Exec(ctx, targetSess.Client(), "sh -c "+sshx.QuoteShell(script)+" corral-convert-tmux "+sshx.QuoteShell(sock)+" "+sshx.QuoteShell(target)+" "+sshx.QuoteShell(dir)+" "+sshx.QuoteShell("sh -c "+sshx.QuoteShell(agentCmd)), 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})`: true, // fixed tmux new-window script with validated tsock, target, dir, and shell-quoted agy --conversation args
		`web/agy_acp_web.go: if homeRes, herr := sshx.Exec(ctx, client, ` + "`" + `sh -c 'printf "%s\n" "$HOME"'` + "`" + `, 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second}); herr == nil {`:                                                                                                                                      true, // fixed read-only $HOME lookup when corrald target HomeDir is empty
		`web/agy_acp_web.go: res, xerr := sshx.Exec(lctx, client, cmd, 16<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 3 * time.Second})`:                                                                                                                                                                                                         true, // fixed buildSpawnAgyACPWorkerCmd script launching corrald agy-acp-worker --detach with shell-quoted validated args
	}
	re := regexp.MustCompile(`\.(Start|Run|Output|CombinedOutput|Exec|StartProcess|OpenChannel)\(|SendRequest\("(exec|subsystem)"`)
	root, _ := filepath.Abs("..")
	filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.Contains(p, "testutil") {
			return nil
		}
		b, _ := os.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "//") || !re.MatchString(line) {
				continue
			}
			if !allowed[rel+": "+line] {
				t.Errorf("unreviewed process start: %s: %s", rel, line)
			}
		}
		return nil
	})
	// codeRun runs whatever it is given, so it must only ever be given the
	// fixed scripts of the codeserver package.
	b, _ := os.ReadFile("code.go")
	calls := regexp.MustCompile(`s\.codeRun\(([^)]*)`).FindAllStringSubmatch(string(b), -1)
	if len(calls) == 0 {
		t.Fatal("no codeRun calls found")
	}
	for _, c := range calls {
		if args := strings.Split(c[1], ","); len(args) < 3 || !strings.HasPrefix(strings.TrimSpace(args[2]), "codeserver.") {
			t.Errorf("codeRun called with a command not from the codeserver package: %s", c[0])
		}
	}
}

// 6c. Every approval/choice-menu Enter press goes through the single unified
// convo.PressMenuEnter verifier (herdr direct reply, corrald tmux/herdr, and
// SSH shell fallback), and no production code uses label-only Devin checking.
func TestApprovalMenuEnterUsesSingleVerifier(t *testing.T) {
	// All reviewed call sites in reply/key-sending files that send keys to a
	// pane (SendKeys / SendKey / tmux send-keys / herdr pane send-keys). Any new
	// call site added to these files fails CI until reviewed to ensure it cannot
	// bypass convo.PressMenuEnter for approval/choice menus.
	allowedKeySites := map[string]bool{
		// herdr.go: Esc interrupt, leading nav keys before PressMenuEnter, Enter inside PressMenuEnter callback, single-digit inside PressMenuDigitFor callback, non-menu keys
		`web/herdr.go: err = c.SendKeys(ctx, b.Target, []string{"esc"})`:              true,
		`web/herdr.go: err = typer.SendKeys(ctx, pane, keys[:len(keys)-1])`:           true,
		`web/herdr.go: sendErr := enterTyper.SendKeys(pctx, pane, []string{"enter"})`: true,
		`web/herdr.go: return typer.SendKeys(pctx, pane, keys)`:                       true,
		`web/herdr.go: err = typer.SendKeys(ctx, pane, keys)`:                         true,
		// herdr_v2_reply.go: v2 call-ID direct fallback — Enter routed through PressMenuEnterFor, single-digit through PressMenuDigitFor, two-step post-paste question Enter (fresh dial), Space toggle after VerifyDialogSpaceTarget (fresh dial), and non-menu keys
		`web/herdr_v2_reply.go: sendErr = enterTyper.SendKeys(ctx, pane, []string{"enter"})`: true,
		`web/herdr_v2_reply.go: sendErr = typer.SendKeys(ctx, pane, keys[:len(keys)-1])`:     true,
		`web/herdr_v2_reply.go: return enterTyper.SendKeys(pctx, pane, []string{"enter"})`:   true,
		`web/herdr_v2_reply.go: return typer.SendKeys(pctx, pane, keys)`:                     true,
		`web/herdr_v2_reply.go: sendErr = typer.SendKeys(ctx, pane, keys[:spaceIdx])`:        true,
		`web/herdr_v2_reply.go: sendErr = spaceTyper.SendKeys(ctx, pane, keys[spaceIdx:])`:   true,
		`web/herdr_v2_reply.go: sendErr = typer.SendKeys(ctx, pane, keys)`:                   true,
		// corrald/agent/pane_send.go: Esc/Enter for message paste/taken, Enter inside sendReplyMenuEnter (PressMenuEnter), and non-reply keys
		`corrald/agent/pane_send.go: func (r *gatedRun) tmuxSendKey(ctx context.Context, key string) error {`:      true,
		`corrald/agent/pane_send.go: return r.tmux.SendKey(ctx, r.actionCap, r.p.Pane, key)`:                       true,
		`corrald/agent/pane_send.go: func (r *gatedRun) herdrSendKeys(ctx context.Context, keys []string) error {`: true,
		`corrald/agent/pane_send.go: return r.ps.herdr.SendKeys(ctx, r.actionCap, r.p.Socket, r.p.Pane, keys)`:     true,
		`corrald/agent/pane_send.go: if err := r.tmuxSendKey(r.ctx, "Escape"); err != nil {`:                       true,
		`corrald/agent/pane_send.go: if err := r.herdrSendKeys(r.ctx, []string{"esc"}); err != nil {`:              true,
		`corrald/agent/pane_send.go: if err := r.tmuxSendKey(r.ctx, "Enter"); err != nil {`:                        true,
		`corrald/agent/pane_send.go: if err := r.herdrSendKeys(r.ctx, []string{"enter"}); err != nil {`:            true,
		`corrald/agent/pane_send.go: return r.tmuxSendKey(ctx, k)`:                                                 true,
		`corrald/agent/pane_send.go: if err := r.tmuxSendKey(r.ctx, k); err != nil {`:                              true,
		`corrald/agent/pane_send.go: if err := r.tmuxSendKey(r.ctx, submitKey); err != nil {`:                      true,
		`corrald/agent/pane_send.go: return r.herdrSendKeys(ctx, []string{k})`:                                     true,
		`corrald/agent/pane_send.go: if err := r.herdrSendKeys(r.ctx, []string{"alt+enter"}); err != nil {`:        true,
		`corrald/agent/pane_send.go: if err := r.herdrSendKeys(r.ctx, []string{k}); err != nil {`:                  true,
		`corrald/agent/pane_send.go: if err := r.herdrSendKeys(r.ctx, []string{"alt+m"}); err != nil {`:            true,
		// corrald/agent/pane_send.go: agy input-box mode recovery (BSpace/Escape on empty !/:) and two-stage draft clear (M->/BSpace/Escape/esc only — never Enter)
		`corrald/agent/pane_send.go: if err := r.tmuxSendKey(r.ctx, key); err != nil {`:                     true,
		`corrald/agent/pane_send.go: if err := r.herdrSendKeys(r.ctx, []string{"backspace"}); err != nil {`: true,
		`corrald/agent/pane_send.go: return r.tmuxSendKey(r.ctx, tmuxKey)`:                                  true,
		`corrald/agent/pane_send.go: return r.herdrSendKeys(r.ctx, []string{herdrKey})`:                     true,
		// convo_panel.go: live terminal panel key passthrough (not approval card)
		`web/convo_panel.go: serr = c.SendKeys(ctx, pane, []string{key})`: true,
		// convo_agy_actions.go: verified startup workspace-trust and startup update-skip navigation/confirm (claude/codex only; allowlisted esc/up/down/enter after foreground pid+start, 16-hex digest, and cursor row verification)
		`web/convo_agy_actions.go: serr := c.SendKeys(ctx, pane, []string{herdrKey})`: true,
		// agents_restart.go: graceful in-place restart stop sequence (only ever sends "esc" and "ctrl+c", never approval-menu Enter)
		`web/agents_restart.go: return c.SendKeys(cctx, pane, keys)`: true,
		// agents_convert_agy.go: intentional Terminal->ACP stop sequence (only ever sends "ctrl+c", never approval-menu Enter)
		`web/agents_convert_agy.go: _ = c.SendKeys(ctx, pane, []string{"ctrl+c"})`: true,
		// low-level transport declarations themselves
		`corrald/agent/herdr_exec.go: func (e *HerdrExecutor) SendKeys(ctx context.Context, actionCap, sockPath, paneID string, keys []string) error {`: true,
		`corrald/agent/tmux_exec.go: func (e *TmuxExecutor) SendKey(ctx context.Context, actionCap, paneID, key string) error {`:                        true,
		`herdr/client.go: func (c *Client) SendKeys(ctx context.Context, paneID string, keys []string) error {`:                                         true,
		`herdr/client.go: return c.w.SendKeys(ctx, paneID, keys)`:                                                                                       true,
		`herdr/wire/wire.go: func (c *Conn) SendKeys(ctx context.Context, paneID string, keys []string) error {`:                                        true,
		// rewind/session helpers (not approval menus)
		`web/agents_codex_rewind.go: _, err := rewindSend(ctx, p.sess, p.check()+"tmux send-keys -t "+sshx.QuoteShell(p.pane)+" "+sshx.QuoteShell(k), 1<<10)`:                                                                                                         true,
		`web/agents_codex_rewind.go: _, err := rewindSend(ctx, p.sess, p.check()+"tmux send-keys -l -t "+sshx.QuoteShell(p.pane)+" -- "+sshx.QuoteShell(text), 1<<10)`:                                                                                                true,
		`web/convo_rewind.go: b.WriteString(` + "`" + `if [ -n "$tsock" ]; then tmux -S "$tsock" send-keys -t "$pane" ` + "`" + ` + q(tk) + ` + "`" + ` 9>&-; else tmux send-keys -t "$pane" ` + "`" + ` + q(tk) + ` + "`" + ` 9>&-; fi || exit 6` + "`" + ` + "\n")`: true,
		`web/convo_rewind.go: b.WriteString(` + "`" + `HERDR_SOCKET_PATH="$sock" herdr pane send-keys "$pane" ` + "`" + ` + q(k) + ` + "`" + ` >/dev/null 2>&1 9>&- || exit 6` + "`" + ` + "\n")`:                                                                     true,
		`web/convo_rewind.go: b.WriteString(` + "`" + `if [ -n "$tsock" ]; then tmux -S "$tsock" send-keys -t "$pane" 'Enter' 9>&-; else tmux send-keys -t "$pane" 'Enter' 9>&-; fi || exit 6` + "`" + ` + "\n")`:                                                     true,
		`web/convo_rewind.go: b.WriteString(` + "`" + `HERDR_SOCKET_PATH="$sock" herdr pane send-keys "$pane" 'enter' >/dev/null 2>&1 9>&- || exit 6` + "`" + ` + "\n")`:                                                                                              true,
		// conversation.go convoGated shell script (invoked by corrald_gated.go through convo.PressMenuEnter for reply Enter; every tmux send-keys is immediately preceded by check_tmux_pane || exit 22)
		`web/conversation.go: case "$tsock" in '') tmux send-keys -t "$p" Escape 9>&- ;; /*) tmux -S "$tsock" send-keys -t "$p" Escape 9>&- ;; *) tmux -L "$tsock" send-keys -t "$p" Escape 9>&- ;; esac || exit 6`: true,
		`web/conversation.go: else HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" esc >/dev/null 2>&1 9>&- || exit 6; fi`:                                                                                        true,
		`web/conversation.go: else tmux send-keys -t "$p" Enter 9>&- || exit 18; fi`:                                                                                                                                true,
		`web/conversation.go: else HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" enter >/dev/null 2>&1 9>&- || exit 18; fi`:                                                                                     true,
		`web/conversation.go: else tmux send-keys -t "$p" "$k" 9>&- || exit 6; fi`:                                                                                                                                  true,
		`web/conversation.go: else tmux send-keys -t "$p" Tab 9>&- || exit 5; fi`:                                                                                                                                   true,
		`web/conversation.go: else tmux send-keys -t "$p" M-m 9>&- || exit 5; fi`:                                                                                                                                   true,
		`web/conversation.go: else tmux send-keys -t "$p" Enter 9>&- || exit 5; fi`:                                                                                                                                 true,
		`web/conversation.go: _kerr=$(HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" alt+enter 2>&1 9>&-)`:                                                                                                       true,
		`web/conversation.go: HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" "$k" >/dev/null 2>&1 9>&- || exit 6`:                                                                                                true,
		`web/conversation.go: HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" alt+m >/dev/null 2>&1 9>&- || HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "${e}m" >/dev/null 2>&1 9>&- || exit 5`:             true,
		// conversation.go: agy queue-flush alt+m key-send lines (never Enter; gated by front + agy_screen_guard + queue digest verification)
		`web/conversation.go: _kerr=$(HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" alt+m 2>&1 9>&-)`:            true,
		`web/conversation.go: _merr=$(HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" alt+m 2>&1 9>&-)`:            true,
		`web/conversation.go: HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" "$k" >/dev/null 2>&1 9>&- || exit 5`: true,
		// conversation.go: agy input-box mode recovery (backspace/esc on empty !/:) and two-stage draft clear (esc on Vim visual or leftover ":" — never Enter)
		`web/conversation.go: HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" backspace >/dev/null 2>&1 9>&- || HERDR_SOCKET_PATH=$sock herdr pane send-text "$p" "$(printf '\177')" >/dev/null 2>&1 9>&- || exit 6`: true,
		`web/conversation.go: HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" esc >/dev/null 2>&1 9>&- || exit 6`:                                                                                                    true,
		`web/conversation.go: if [ "$_is_vis" = 1 ]; then HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" esc >/dev/null 2>&1 9>&- || exit 6; fi`:                                                                    true,
		// asurvey:<16-hex> sends single explicit choice '0'|'1'|'2'|'3' (never approval-menu Enter); atrust:<16-hex>:<trust|exit> sends Esc or Up+Enter after strict WorkspaceTrustModel digest + selected_index verification (never digits '1'/'2')
		`corrald/agent/pane_send.go: serr = r.tmuxSendKey(r.ctx, choice)`:                                            true,
		`web/conversation.go: HERDR_SOCKET_PATH=$sock herdr pane send-keys "$p" "$2" >/dev/null 2>&1 9>&- || exit 6`: true,
	}
	// (tmuxSendKey and herdrSendKeys are corrald's own wrappers: their callers are the sites to review.)
	keyRe := regexp.MustCompile(`\bSendKeys?\(|\btmuxSendKey\(|\bherdrSendKeys\(|tmux send-keys|herdr pane send-keys`)
	mustUsePressMenuEnter := map[string]bool{
		"web/herdr_v2_reply.go":           false,
		"web/corrald_gated.go":            false,
		"corrald/agent/pane_send_call.go": false,
		"corrald/agent/pane_send.go":      false,
	}
	root, _ := filepath.Abs("..")
	filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.Contains(p, "testutil") {
			return nil
		}
		b, _ := os.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		src := string(b)
		if _, tracked := mustUsePressMenuEnter[rel]; tracked && (strings.Contains(src, "convo.PressMenuEnter(") || strings.Contains(src, "convo.PressMenuEnterFor(") || strings.Contains(src, "convo.VerifyDialogEnterTarget(")) {
			mustUsePressMenuEnter[rel] = true
		}
		for _, line := range strings.Split(src, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			// Forbid calling label-only DevinApprovalSelectedLabel in any production code.
			if rel != "convo/devin_screen.go" && strings.Contains(trimmed, "DevinApprovalSelectedLabel") {
				t.Errorf("label-only DevinApprovalSelectedLabel used in production code: %s: %s", rel, trimmed)
			}
			if !keyRe.MatchString(trimmed) {
				continue
			}
			if !allowedKeySites[rel+": "+trimmed] {
				t.Errorf("unreviewed key-send call site (verify approval-menu Enter uses convo.PressMenuEnter): %s: %s", rel, trimmed)
			}
		}
		return nil
	})
	for rel, used := range mustUsePressMenuEnter {
		if !used {
			t.Errorf("%s must route approval/choice-menu Enter through convo.PressMenuEnter", rel)
		}
	}
}

// TestDoneSuppressionAndInterruptUseWhitelistGate uses Go AST parsing to
// enforce that ALL completion notification suppression and round-interrupted
// marking in internal/web goes strictly through the whitelist gate functions
// mayMarkRoundInterrupted and maySuppressDone in notify_gate.go.
//   - Forbidden legacy helpers (markPaneInterrupted*, suppressPaneDone*,
//     suppressCurrentPaneDone, markCurrentInterrupted, suppressCurrentDone,
//     suppressNextDone, armDirectUserInterrupt) are banned everywhere.
//   - Calls to low-level seenRounds mutators (markInterruptedRound /
//     suppressDoneRound) are allowed ONLY inside the bodies of
//     mayMarkRoundInterrupted and maySuppressDone themselves in notify_gate.go
//     — even other helper functions inside notify_gate.go fail this test.
//   - bgProber.decorate in herdr_bg.go must never mutate StatusDone/StatusIdle.
func TestDoneSuppressionAndInterruptUseWhitelistGate(t *testing.T) {
	forbiddenAnywhere := regexp.MustCompile(`^(?:markPaneInterrupted\w*|suppressPaneDone\w*|suppressCurrentPaneDone|markCurrentInterrupted|suppressCurrentDone|suppressNextDone|armDirectUserInterrupt)$`)
	mustUseGate := map[string]bool{
		"notify.go":       false,
		"herdr.go":        false,
		"conversation.go": false,
	}
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	foundMayMark := false
	foundMaySuppress := false

	callName := func(expr ast.Expr) string {
		switch fn := expr.(type) {
		case *ast.Ident:
			return fn.Name
		case *ast.SelectorExpr:
			return fn.Sel.Name
		}
		return ""
	}

	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fullPath := filepath.Join(dir, name)
		file, perr := parser.ParseFile(fset, fullPath, nil, 0)
		if perr != nil {
			t.Fatalf("parse %s: %v", name, perr)
		}
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			fnName := fd.Name.Name
			if name == "notify_gate.go" {
				if fnName == "mayMarkRoundInterrupted" {
					foundMayMark = true
				}
				if fnName == "maySuppressDone" {
					foundMaySuppress = true
				}
			}
			if forbiddenAnywhere.MatchString(fnName) {
				pos := fset.Position(fd.Pos())
				t.Errorf("forbidden suppression/interrupt function declared at %s:%d: %s", name, pos.Line, fnName)
			}
			if fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				// Forbid bgProber.decorate from mutating StatusDone/StatusIdle directly.
				if name == "herdr_bg.go" && fnName == "decorate" {
					if sel, ok := n.(*ast.SelectorExpr); ok && (sel.Sel.Name == "StatusDone" || sel.Sel.Name == "StatusIdle") {
						pos := fset.Position(sel.Pos())
						t.Errorf("herdr_bg.go decorate must not mutate %s directly (%s:%d); route through mayMarkRoundInterrupted", sel.Sel.Name, name, pos.Line)
					}
				}
				ce, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				called := callName(ce.Fun)
				if called == "" {
					return true
				}
				pos := fset.Position(ce.Pos())
				if _, tracked := mustUseGate[name]; tracked && (called == "mayMarkRoundInterrupted" || called == "maySuppressDone") {
					mustUseGate[name] = true
				}
				if forbiddenAnywhere.MatchString(called) {
					t.Errorf("forbidden suppression/interrupt call in %s:%d (%s): %s()", name, pos.Line, fnName, called)
				}
				if called == "markInterruptedRound" && !(name == "notify_gate.go" && fnName == "mayMarkRoundInterrupted") {
					t.Errorf("markInterruptedRound called outside mayMarkRoundInterrupted in %s:%d (%s)", name, pos.Line, fnName)
				}
				if called == "suppressDoneRound" && !(name == "notify_gate.go" && fnName == "maySuppressDone") {
					t.Errorf("suppressDoneRound called outside maySuppressDone in %s:%d (%s)", name, pos.Line, fnName)
				}
				return true
			})
		}
	}
	if !foundMayMark || !foundMaySuppress {
		t.Fatalf("notify_gate.go must define both mayMarkRoundInterrupted (%v) and maySuppressDone (%v)", foundMayMark, foundMaySuppress)
	}
	for name, used := range mustUseGate {
		if !used {
			t.Errorf("%s must route suppression/interrupt decisions through mayMarkRoundInterrupted / maySuppressDone", name)
		}
	}
}

// Cross-site requests and sockets are refused.
func TestCrossSiteRequestsAreRefused(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	evil := &client{h: h, cookie: admin.cookie, extra: map[string]string{"Origin": "https://evil.example"}}
	mustStatus(t, evil.do("POST", "/api/hosts", map[string]any{"name": "x", "address": "10.0.0.1", "username": "u", "auth": "ask"}), http.StatusForbidden, "cross-site POST")
	mustStatus(t, evil.do("GET", "/api/sessions/abc/ws", nil), http.StatusForbidden, "cross-site socket")

	req, _ := http.NewRequest("POST", h.ts.URL+"/api/logout", nil)
	req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: admin.cookie})
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("POST without Origin: %d, want 403", res.StatusCode)
	}
}
