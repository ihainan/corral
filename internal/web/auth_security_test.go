package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/vault"
)

// TestSSOAllowedEmailDomains covers H-1 verified email domain restrictions
// (exact domain vs .domain subdomain matching, case insensitivity, email_verified).
func TestSSOAllowedEmailDomains(t *testing.T) {
	op := newFakeOP(t)
	h := newHarness(t, withOIDC(op, "", func(c *config.OIDCConfig) {
		c.OpenSignup = false
		c.AllowedEmailDomains = []string{"example.com"}
	}))
	h.admin()

	// Unverified email is rejected even if domain matches.
	op.who = fakeWho{Sub: "sub-unverified", Username: "u1", Email: "u1@example.com", EmailVerified: boolPtr(false), Name: "U1"}
	if got := ssoError(t, newBrowser(t, h).signIn("/")); got != "not_allowed" {
		t.Fatalf("email_verified=false: got %q, want not_allowed", got)
	}
	// Missing email_verified claim is rejected.
	op.who = fakeWho{Sub: "sub-missing", Username: "u2", Email: "u2@example.com", EmailVerified: boolPtr(true), Name: "U2"}
	op.tamper = func(claims map[string]any) { delete(claims, "email_verified") }
	if got := ssoError(t, newBrowser(t, h).signIn("/")); got != "not_allowed" {
		t.Fatalf("missing email_verified: got %q, want not_allowed", got)
	}
	// Subdomain is rejected when exact domain "example.com" is configured.
	op.who = fakeWho{Sub: "sub-subdom", Username: "u3", Email: "u3@eng.example.com", EmailVerified: boolPtr(true), Name: "U3"}
	if got := ssoError(t, newBrowser(t, h).signIn("/")); got != "not_allowed" {
		t.Fatalf("subdomain against exact rule: got %q, want not_allowed", got)
	}
	// Other domain is rejected.
	op.who = fakeWho{Sub: "sub-other", Username: "u4", Email: "u4@evil.example", EmailVerified: boolPtr(true), Name: "U4"}
	if got := ssoError(t, newBrowser(t, h).signIn("/")); got != "not_allowed" {
		t.Fatalf("wrong domain: got %q, want not_allowed", got)
	}
	if n, _ := h.store.CountUsers(t.Context()); n != 1 {
		t.Fatalf("rejected sign-ins should not create accounts; users=%d", n)
	}

	// Verified exact domain (case-insensitive) succeeds immediately.
	op.who = fakeWho{Sub: "sub-ok", Username: "alice", Email: "Alice@EXAMPLE.COM", EmailVerified: boolPtr(true), Name: "Alice"}
	b := newBrowser(t, h)
	if res := b.signIn("/"); ssoError(t, res) != "" || meOf(t, b) == nil {
		t.Fatalf("verified exact domain failed: %s", res.Header.Get("Location"))
	}

	// Leading-dot rule ".example.com" allows both example.com and subdomains, but not notexample.com.
	op2 := newFakeOP(t)
	h2 := newHarness(t, withOIDC(op2, "", func(c *config.OIDCConfig) {
		c.OpenSignup = false
		c.AllowedEmailDomains = []string{".example.com"}
	}))
	h2.admin()

	op2.who = fakeWho{Sub: "sub-lookalike", Username: "eve", Email: "eve@notexample.com", EmailVerified: boolPtr(true)}
	if got := ssoError(t, newBrowser(t, h2).signIn("/")); got != "not_allowed" {
		t.Fatalf("lookalike domain: got %q, want not_allowed", got)
	}
	op2.who = fakeWho{Sub: "sub-root", Username: "rootuser", Email: "rootuser@example.com", EmailVerified: boolPtr(true)}
	bRoot := newBrowser(t, h2)
	if res := bRoot.signIn("/"); ssoError(t, res) != "" || meOf(t, bRoot) == nil {
		t.Fatalf("root domain under .example.com failed: %s", res.Header.Get("Location"))
	}
	op2.who = fakeWho{Sub: "sub-child", Username: "childuser", Email: "child@team.eng.example.com", EmailVerified: boolPtr(true)}
	bChild := newBrowser(t, h2)
	if res := bChild.signIn("/"); ssoError(t, res) != "" || meOf(t, bChild) == nil {
		t.Fatalf("subdomain under .example.com failed: %s", res.Header.Get("Location"))
	}
}

// TestSSODefaultPendingApprovalAndOpenSignup covers H-1 safe default (disabled
// pending account when no allowlist and OPEN_SIGNUP off), audit log, admin
// enablement, startup warning, and explicit OPEN_SIGNUP=true.
func TestSSODefaultPendingApprovalAndOpenSignup(t *testing.T) {
	op := newFakeOP(t)
	var logBuf bytes.Buffer
	h := newHarness(t, withOIDC(op, "", func(c *config.OIDCConfig) {
		c.OpenSignup = false
		c.Allowed = nil
		c.AllowedEmailDomains = nil
	}))
	// Verify startup warning when OIDC has no allowlist and OpenSignup is false.
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	cfgCopy := *h.srv.cfg
	srvWarn := New(Deps{
		Config: &cfgCopy, Store: h.store, Auth: h.auth, Vault: h.srv.vault,
		Guard: h.srv.guard, Terms: h.srv.terms, Log: logger, OIDCClient: op.srv.Client(),
	})
	t.Cleanup(srvWarn.Close)
	if !strings.Contains(logBuf.String(), "CORRAL_OIDC_OPEN_SIGNUP") {
		t.Fatalf("expected startup warning about missing OIDC allowlist/OPEN_SIGNUP, got %q", logBuf.String())
	}

	root := h.admin()
	// Pre-existing enabled SSO account is unaffected.
	existing, err := h.store.CreateSSOUser(t.Context(), &store.OIDCIdentity{Issuer: op.issuer(), Subject: "sub-existing", Email: "old@any.org"}, "existing", "Existing", store.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	op.who = fakeWho{Sub: "sub-existing", Username: "existing", Email: "old@any.org", Name: "Existing"}
	bExisting := newBrowser(t, h)
	if res := bExisting.signIn("/"); ssoError(t, res) != "" || meOf(t, bExisting) == nil {
		t.Fatalf("existing enabled SSO user should still sign in: %s", res.Header.Get("Location"))
	}
	_ = existing

	// First-time SSO sign-in creates a disabled pending account and does not log in.
	op.who = fakeWho{Sub: "sub-new", Username: "newcomer", Email: "newcomer@gmail.com", Name: "Newcomer"}
	b := newBrowser(t, h)
	res := b.signIn("/")
	if got := ssoError(t, res); got != "pending_approval" {
		t.Fatalf("first SSO signup without allowlist: got %q, want pending_approval", got)
	}
	if b.sessionCookie() != "" || meOf(t, b) != nil {
		t.Fatalf("pending SSO user must not receive a session")
	}
	if len(auditHas(t, h, "auth.sso.pending")) != 1 {
		t.Fatalf("expected auth.sso.pending audit entry, got %d", len(auditHas(t, h, "auth.sso.pending")))
	}

	// Second attempt before admin enables still shows pending_approval.
	if got := ssoError(t, newBrowser(t, h).signIn("/")); got != "pending_approval" {
		t.Fatalf("retry while pending: got %q, want pending_approval", got)
	}

	// Admin sees the pending user in GET /api/admin/users and enables with one PUT.
	listResp := root.do("GET", "/api/admin/users", nil)
	mustStatus(t, listResp, 200, "list users")
	var users []map[string]any
	if err := json.Unmarshal(listResp.Body, &users); err != nil {
		t.Fatal(err)
	}
	var newID int64
	for _, u := range users {
		if u["username"] == "newcomer" {
			if u["disabled"] != true {
				t.Fatalf("newcomer should be disabled in admin list: %v", u)
			}
			newID = int64(u["id"].(float64))
		}
	}
	if newID == 0 {
		t.Fatalf("newcomer not visible in admin user list")
	}
	mustStatus(t, root.do("PUT", "/api/admin/users/"+strconv.FormatInt(newID, 10), map[string]any{"disabled": false}), 200, "enable pending user")

	// Now newcomer can sign in.
	bAfter := newBrowser(t, h)
	if res := bAfter.signIn("/"); ssoError(t, res) != "" || meOf(t, bAfter) == nil {
		t.Fatalf("enabled SSO user should sign in: %s", res.Header.Get("Location"))
	}

	// If admin later disables newcomer, SSO sign-in reports disabled (not pending_approval).
	mustStatus(t, root.do("PUT", "/api/admin/users/"+strconv.FormatInt(newID, 10), map[string]any{"disabled": true}), 200, "disable user")
	if got := ssoError(t, newBrowser(t, h).signIn("/")); got != "disabled" {
		t.Fatalf("disabled user after having signed in: got %q, want disabled", got)
	}

	// Explicit CORRAL_OIDC_OPEN_SIGNUP=true creates an active account immediately.
	opOpen := newFakeOP(t)
	hOpen := newHarness(t, withOIDC(opOpen, "", func(c *config.OIDCConfig) {
		c.OpenSignup = true
		c.Allowed = nil
		c.AllowedEmailDomains = nil
	}))
	hOpen.admin()
	opOpen.who = fakeWho{Sub: "sub-open", Username: "openuser", Email: "open@gmail.com", Name: "Open"}
	bOpen := newBrowser(t, hOpen)
	if res := bOpen.signIn("/"); ssoError(t, res) != "" || meOf(t, bOpen) == nil {
		t.Fatalf("OPEN_SIGNUP=true should sign in immediately: %s", res.Header.Get("Location"))
	}
}

// TestTrustedProxyBroadSubnetWarning covers L-2 startup warning for trusted
// proxy CIDRs broader than /24 (IPv4) or /64 (IPv6).
func TestTrustedProxyBroadSubnetWarning(t *testing.T) {
	makeSrv := func(proxies []netip.Prefix) string {
		st, err := store.OpenMemory()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		v, _ := vault.New(make([]byte, 32))
		var buf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
		cfg := &config.Config{
			PublicURL:      &url.URL{Scheme: "https", Host: "ssh.example.com"},
			LocalLogin:     config.LocalLoginAll,
			TrustedProxies: proxies,
		}
		srv := New(Deps{
			Config: cfg, Store: st, Auth: auth.NewService(st, time.Hour, 24*time.Hour), Vault: v,
			Guard: netguard.New(nil, nil), Terms: term.NewManager(time.Hour, 5), Log: log,
		})
		t.Cleanup(srv.Close)
		return buf.String()
	}

	narrow := makeSrv([]netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("172.30.0.0/29"),
		netip.MustParsePrefix("10.0.0.0/24"),
		netip.MustParsePrefix("2001:db8::/64"),
	})
	if strings.Contains(narrow, "CORRAL_TRUSTED_PROXIES") {
		t.Fatalf("narrow trusted proxies should not warn, got %q", narrow)
	}

	broadV4 := makeSrv([]netip.Prefix{netip.MustParsePrefix("172.16.0.0/12")})
	if !strings.Contains(broadV4, "CORRAL_TRUSTED_PROXIES") || !strings.Contains(broadV4, "172.16.0.0/12") {
		t.Fatalf("expected broad IPv4 warning, got %q", broadV4)
	}

	broadV6 := makeSrv([]netip.Prefix{netip.MustParsePrefix("2001:db8::/48")})
	if !strings.Contains(broadV6, "CORRAL_TRUSTED_PROXIES") || !strings.Contains(broadV6, "2001:db8::/48") {
		t.Fatalf("expected broad IPv6 warning, got %q", broadV6)
	}
}

// TestPasswordSessionInvalidatedByLocalLoginAndDemotion covers L-3: tightening
// CORRAL_LOCAL_LOGIN or demoting an admin invalidates existing password
// sessions while keeping SSO sessions active.
func TestPasswordSessionInvalidatedByLocalLoginAndDemotion(t *testing.T) {
	op := newFakeOP(t)
	h := newHarness(t, withOIDC(op, config.LocalLoginAll, nil))
	root := h.admin()

	// Create a second admin ("bob") with a password and link SSO.
	mustStatus(t, root.do("POST", "/api/admin/users", map[string]any{
		"username": "bob", "password": "bob-password-1", "role": "admin", "must_change": false,
	}), 201, "create bob")
	bobUser, err := h.store.UserByName(t.Context(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.LinkIdentity(t.Context(), bobUser.ID, &store.OIDCIdentity{Issuer: op.issuer(), Subject: "sub-bob"}); err != nil {
		t.Fatal(err)
	}

	// Bob signs in via password AND via SSO.
	bobPW := &client{h: h}
	mustStatus(t, bobPW.do("POST", "/api/login", map[string]string{"username": "bob", "password": "bob-password-1"}), 200, "bob pw login")
	op.who = fakeWho{Sub: "sub-bob", Username: "bob", Email: "bob@example.com", Name: "Bob"}
	bobSSO := newBrowser(t, h)
	if res := bobSSO.signIn("/"); ssoError(t, res) != "" {
		t.Fatalf("bob sso login: %s", res.Header.Get("Location"))
	}

	// Create a regular member ("carol") with password + SSO.
	mustStatus(t, root.do("POST", "/api/admin/users", map[string]any{
		"username": "carol", "password": "carol-password-1", "role": "member", "must_change": false,
	}), 201, "create carol")
	carolUser, _ := h.store.UserByName(t.Context(), "carol")
	if err := h.store.LinkIdentity(t.Context(), carolUser.ID, &store.OIDCIdentity{Issuer: op.issuer(), Subject: "sub-carol"}); err != nil {
		t.Fatal(err)
	}
	carolPW := &client{h: h}
	mustStatus(t, carolPW.do("POST", "/api/login", map[string]string{"username": "carol", "password": "carol-password-1"}), 200, "carol pw login")
	op.who = fakeWho{Sub: "sub-carol", Username: "carol", Email: "carol@example.com", Name: "Carol"}
	carolSSO := newBrowser(t, h)
	if res := carolSSO.signIn("/"); ssoError(t, res) != "" {
		t.Fatalf("carol sso login: %s", res.Header.Get("Location"))
	}

	// 1. Tighten CORRAL_LOCAL_LOGIN from all -> admins:
	//    Carol's password session becomes 401; Carol's SSO session stays 200; Bob's admin password session stays 200.
	h.auth.SetLocalLogin(config.LocalLoginAdmins)
	mustStatus(t, carolPW.do("GET", "/api/me", nil), http.StatusUnauthorized, "carol pw invalidated under admins")
	if meOf(t, carolSSO) == nil {
		t.Fatalf("carol SSO session must remain valid under admins")
	}
	mustStatus(t, bobPW.do("GET", "/api/me", nil), http.StatusOK, "bob admin pw stays valid under admins")

	// 2. Demote Bob from admin -> member under CORRAL_LOCAL_LOGIN=admins:
	//    Bob's password session is immediately invalidated; Bob's SSO session stays valid.
	mustStatus(t, root.do("PUT", "/api/admin/users/"+strconv.FormatInt(bobUser.ID, 10), map[string]any{"role": "member"}), 200, "demote bob")
	mustStatus(t, bobPW.do("GET", "/api/me", nil), http.StatusUnauthorized, "demoted bob pw invalidated")
	if meOf(t, bobSSO) == nil {
		t.Fatalf("demoted bob SSO session must remain valid")
	}

	// 3. Tighten CORRAL_LOCAL_LOGIN to off:
	//    Even root admin's password session becomes 401; SSO sessions remain valid.
	h.auth.SetLocalLogin(config.LocalLoginOff)
	mustStatus(t, root.do("GET", "/api/me", nil), http.StatusUnauthorized, "root pw invalidated under off")
	if meOf(t, bobSSO) == nil || meOf(t, carolSSO) == nil {
		t.Fatalf("SSO sessions must remain valid under off")
	}

	// 4. Legacy session with empty auth_method is treated as password and invalidated under off.
	h.auth.SetLocalLogin(config.LocalLoginAll)
	tok, err := h.auth.StartSession(context.Background(), carolUser.ID, "127.0.0.1", "ua")
	if err != nil {
		t.Fatal(err)
	}
	// Verify valid under all, then simulate legacy empty auth_method and tighten to off.
	legacy := &client{h: h, cookie: tok}
	mustStatus(t, legacy.do("GET", "/api/me", nil), http.StatusOK, "legacy valid under all")
	h.auth.SetLocalLogin(config.LocalLoginOff)
	mustStatus(t, legacy.do("GET", "/api/me", nil), http.StatusUnauthorized, "legacy session treated as password under off")
}

// TestLoginLockoutPerIPAndUnknownUserHTTP verifies M-1 and L-1 end-to-end over
// HTTP with X-Forwarded-For behind a trusted proxy.
func TestLoginLockoutPerIPAndUnknownUserHTTP(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	})
	root := h.admin()
	mustStatus(t, root.do("POST", "/api/admin/users", map[string]any{
		"username": "alice", "password": "alice-password-1", "role": "member", "must_change": false,
	}), 201, "create alice")

	postFrom := func(xff, user, pass string) resp {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
		req, err := http.NewRequest("POST", h.ts.URL+"/api/login", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", h.ts.URL)
		req.Header.Set("X-Forwarded-For", xff)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(res.Body)
		return resp{Status: res.StatusCode, Body: out.Bytes()}
	}

	// Lock alice from attacker IP 203.0.113.10.
	for i := 0; i < auth.FreeAttempts; i++ {
		r := postFrom("203.0.113.10", "alice", "wrong-pass")
		if r.Status != http.StatusUnauthorized || r.code() != "invalid_login" {
			t.Fatalf("attacker attempt %d: %d %s", i+1, r.Status, r.Body)
		}
	}
	if r := postFrom("203.0.113.10", "alice", "alice-password-1"); r.Status != http.StatusTooManyRequests || r.code() != "locked" {
		t.Fatalf("attacker IP should be locked: %d %s", r.Status, r.Body)
	}
	// Legitimate IP 203.0.113.20 can still sign in as alice.
	if r := postFrom("203.0.113.20", "alice", "alice-password-1"); r.Status != http.StatusOK {
		t.Fatalf("legitimate IP should sign in: %d %s", r.Status, r.Body)
	}

	// Nonexistent username from 203.0.113.30 locks identically with 429 locked + retry_after.
	for i := 0; i < auth.FreeAttempts; i++ {
		r := postFrom("203.0.113.30", "nonexistent-user", "wrong-pass")
		if r.Status != http.StatusUnauthorized || r.code() != "invalid_login" {
			t.Fatalf("unknown user attempt %d: %d %s", i+1, r.Status, r.Body)
		}
	}
	r := postFrom("203.0.113.30", "nonexistent-user", "wrong-pass")
	if r.Status != http.StatusTooManyRequests || r.code() != "locked" {
		t.Fatalf("unknown user 6th attempt should be locked: %d %s", r.Status, r.Body)
	}
	extra, _ := r.json()["extra"].(map[string]any)
	if retry, _ := extra["retry_after"].(float64); retry < 50 {
		t.Fatalf("expected positive retry_after for unknown user lock, got %v", r.json())
	}
}

// TestLoginLockoutIPv6PrefixAndQueueTimeoutHTTP verifies IPv6 /64 bucketing
// and serialized queue-timeout responses over HTTP (/api/login).
func TestLoginLockoutIPv6PrefixAndQueueTimeoutHTTP(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	})
	root := h.admin()
	mustStatus(t, root.do("POST", "/api/admin/users", map[string]any{
		"username": "alice", "password": "alice-password-1", "role": "member", "must_change": false,
	}), 201, "create alice")

	h.auth.SetSleep(func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
	h.auth.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		return pw == "alice-password-1", nil
	})

	postFrom := func(xff, user, pass string) resp {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
		req, err := http.NewRequest("POST", h.ts.URL+"/api/login", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", h.ts.URL)
		req.Header.Set("X-Forwarded-For", xff)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(res.Body)
		return resp{Status: res.StatusCode, Body: out.Bytes()}
	}

	// 5 failures from different IPv6 addresses in the same /64 lock the whole /64.
	for i := 0; i < auth.FreeAttempts; i++ {
		ip := fmt.Sprintf("2001:db8:aaaa:1111::%x", i+1)
		if r := postFrom(ip, "alice", "wrong-pass"); r.Status != http.StatusUnauthorized || r.code() != "invalid_login" {
			t.Fatalf("ipv6 fail %d (%s): %d %s", i+1, ip, r.Status, r.Body)
		}
	}
	if r := postFrom("2001:db8:aaaa:1111:ffff::99", "alice", "alice-password-1"); r.Status != http.StatusTooManyRequests || r.code() != "locked" {
		t.Fatalf("same /64 should be locked: %d %s", r.Status, r.Body)
	}
	// A different /64 is unaffected and signs in normally.
	if r := postFrom("2001:db8:aaaa:2222::1", "alice", "alice-password-1"); r.Status != http.StatusOK {
		t.Fatalf("different /64 should sign in: %d %s", r.Status, r.Body)
	}

	// Push alice to GlobalDelayThreshold across distinct IPv4 addresses.
	for i := 0; i < auth.GlobalDelayThreshold; i++ {
		ip := fmt.Sprintf("198.51.100.%d", i+1)
		if r := postFrom(ip, "alice", "wrong-pass"); r.Status != http.StatusUnauthorized {
			t.Fatalf("global prime %d: %d %s", i+1, r.Status, r.Body)
		}
	}

	// Hold the per-username serialization gate with one in-flight request; a
	// second concurrent request that exceeds the queue wait cap must get 429 locked
	// with retry_after without executing password verification.
	h.auth.SetGlobalSerializeWait(50 * time.Millisecond)
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	h.auth.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return pw == "alice-password-1", nil
	})

	firstDone := make(chan resp, 1)
	go func() {
		firstDone <- postFrom("198.51.101.1", "alice", "wrong-pass")
	}()
	<-entered

	r := postFrom("198.51.101.2", "alice", "wrong-pass")
	if r.Status != http.StatusTooManyRequests || r.code() != "locked" {
		close(release)
		<-firstDone
		t.Fatalf("queue timeout over HTTP should return 429 locked: %d %s", r.Status, r.Body)
	}
	extra, _ := r.json()["extra"].(map[string]any)
	if retry, _ := extra["retry_after"].(float64); retry < 1 {
		close(release)
		<-firstDone
		t.Fatalf("expected positive retry_after on queue timeout, got %v", r.json())
	}
	if got := calls.Load(); got != 1 {
		close(release)
		<-firstDone
		t.Fatalf("timed-out HTTP request must not invoke password verification: calls=%d", got)
	}
	close(release)
	if r1 := <-firstDone; r1.Status != http.StatusUnauthorized {
		t.Fatalf("in-flight holder request: %d %s", r1.Status, r1.Body)
	}
}
