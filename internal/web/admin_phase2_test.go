package web

import (
	"context"
	"encoding/base32"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestAdminPhase2AccessControl(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	anon := &client{h: h}

	endpoints := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/admin/users/1", nil},
		{"DELETE", "/api/admin/users/2", nil},
		{"GET", "/api/admin/security-policy", nil},
		{"PUT", "/api/admin/security-policy", map[string]any{"require_totp": false}},
	}
	for _, ep := range endpoints {
		mustStatus(t, anon.do(ep.method, ep.path, ep.body), http.StatusUnauthorized, "anon "+ep.method+" "+ep.path)
		mustStatus(t, bob.do(ep.method, ep.path, ep.body), http.StatusForbidden, "member "+ep.method+" "+ep.path)
	}
}

func TestAdminUserDetailMetadataAndNoCredentials(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	bobUser, err := h.store.UserByName(context.Background(), "bob")
	if err != nil {
		t.Fatal(err)
	}

	// Give bob TOTP, a saved-password host, a private-key credential, an SSO
	// binding, a running session, and a fresh password login so last_login_at/ip exist.
	_, recoveryCodes := enableTOTP(t, bob, "bob-password-1")
	srv := h.sshServer(t.TempDir())
	r := bob.do("POST", "/api/credentials", map[string]any{"name": "my-key", "mode": "generate"})
	mustStatus(t, r, 201, "create key")
	r = bob.do("POST", "/api/hosts", map[string]any{
		"name": "bob-host", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create host")
	hostID := r.json()["id"].(float64)
	r = bob.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "shell"}})
	mustStatus(t, r, 201, "open bob session")

	// Also attach an SSO identity and record a login.success audit row with explicit IP.
	if err := h.store.LinkIdentity(context.Background(), bobUser.ID, &store.OIDCIdentity{
		Issuer: "https://idp.example.test", Subject: "sub-bob-1", UsernameHint: "bob.sso", Email: "bob@example.test", Name: "Bob SSO",
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.Audit(context.Background(), &bobUser.ID, "bob", "login.success", "bob", "203.0.113.42", nil); err != nil {
		t.Fatal(err)
	}

	r = admin.do("GET", "/api/admin/users/"+strconv.FormatInt(bobUser.ID, 10), nil)
	mustStatus(t, r, 200, "get user detail")
	raw := string(r.Body)

	// Strictly assert zero credential/secret values or keys appear in the response.
	forbiddenSubstrings := []string{
		"alice-pass",
		"bob-password-1",
		bob.cookie,
		recoveryCodes[0],
		"password_hash",
		"totp_ciphertext",
		"totp_wrapped_key",
		"totp_secret",
		"recovery_codes",
		"private_key",
		"ciphertext",
		"wrapped_key",
		"token_hash",
		"cookie",
	}
	for _, bad := range forbiddenSubstrings {
		if bad != "" && strings.Contains(raw, bad) {
			t.Fatalf("user detail response leaked forbidden token/field %q: %s", bad, raw)
		}
	}

	var detail map[string]any
	if err := json.Unmarshal(r.Body, &detail); err != nil {
		t.Fatal(err)
	}
	if detail["username"] != "bob" || detail["role"] != "member" || detail["disabled"] != false {
		t.Fatalf("basic fields mismatch: %+v", detail)
	}
	if detail["has_password"] != true || detail["totp"] != true {
		t.Fatalf("auth fields mismatch: %+v", detail)
	}
	if detail["last_login_ip"] != "203.0.113.42" || detail["last_login_at"].(float64) <= 0 {
		t.Fatalf("last login mismatch: at=%v ip=%v", detail["last_login_at"], detail["last_login_ip"])
	}
	if int(detail["host_count"].(float64)) != 1 {
		t.Fatalf("expected host_count=1, got %v", detail["host_count"])
	}
	sessions := detail["sessions"].([]any)
	if len(sessions) != 1 {
		t.Fatalf("expected 1 running session, got %d", len(sessions))
	}
	audits := detail["recent_audit"].([]any)
	if len(audits) == 0 || len(audits) > 20 {
		t.Fatalf("expected 1..20 recent audit rows, got %d", len(audits))
	}
	ssoList, ok := detail["sso"].([]any)
	if !ok || len(ssoList) != 1 {
		t.Fatalf("expected 1 SSO binding, got %v", detail["sso"])
	}
}

func TestAdminDeleteUserGuardsCascadeRecordingsAndAudit(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.DataDir = t.TempDir()
		c.Recording = true
		c.RecordingMaxBytes = 1 << 20
	})
	admin := h.admin()
	adminUser, err := h.store.UserByName(context.Background(), "root")
	if err != nil {
		t.Fatal(err)
	}

	// Create a second admin (alice) who creates an invite for bob, owns a host,
	// runs a recorded terminal session, and has audit rows.
	r := admin.do("POST", "/api/admin/invites", map[string]any{"role": "admin", "note": "make alice admin"})
	mustStatus(t, r, 200, "invite alice")
	aliceURL := r.json()["url"].(string)
	aliceTok := aliceURL[strings.LastIndex(aliceURL, "/")+1:]
	alice := &client{h: h}
	mustStatus(t, alice.do("POST", "/api/invites/"+aliceTok+"/redeem", map[string]any{
		"username": "alice", "display_name": "Alice", "password": "alice-password-1",
	}), 200, "redeem alice")
	aliceUser, _ := h.store.UserByName(context.Background(), "alice")

	// Alice creates an invite that bob redeems.
	r = alice.do("POST", "/api/admin/invites", map[string]any{"role": "member", "note": "by alice"})
	mustStatus(t, r, 200, "alice creates invite")
	bobInvID := r.json()["id"].(string)
	bobURL := r.json()["url"].(string)
	bobTok := bobURL[strings.LastIndex(bobURL, "/")+1:]
	bob := &client{h: h}
	mustStatus(t, bob.do("POST", "/api/invites/"+bobTok+"/redeem", map[string]any{
		"username": "bob", "display_name": "Bob", "password": "bob-password-1",
	}), 200, "redeem bob")
	_ = bob

	// Guards: cannot delete self, cannot delete enabled user.
	r = admin.do("DELETE", "/api/admin/users/"+strconv.FormatInt(adminUser.ID, 10), nil)
	if r.Status != 409 || r.code() != "cannot_delete_self" {
		t.Fatalf("self delete: status=%d body=%s", r.Status, r.Body)
	}
	r = admin.do("DELETE", "/api/admin/users/"+strconv.FormatInt(aliceUser.ID, 10), nil)
	if r.Status != 409 || r.code() != "user_not_disabled" {
		t.Fatalf("enabled delete: status=%d body=%s", r.Status, r.Body)
	}

	// Give alice a host and a recorded session (creating a real .cast.gz file on disk).
	srv := h.sshServer(t.TempDir())
	r = alice.do("POST", "/api/hosts", map[string]any{
		"name": "alice-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create alice host")
	hostID := r.json()["id"].(float64)
	r = alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "shell"}})
	mustStatus(t, r, 201, "open alice session")
	recID := r.json()["id"].(string)

	// Wait briefly until the recording row and .cast.gz file exist on disk.
	recPath := h.srv.recordingPath(recID)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(recPath); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(recPath); err != nil {
		t.Fatalf("expected recording file %s to exist before delete: %v", recPath, err)
	}

	// Mark alice disabled directly in DB while her real SSH session is still
	// running, so DELETE must end her running session with Phase 1 A's
	// ReasonAdminEnded semantics and remove the active recording file on disk.
	liveSess, err := h.terms.Get(aliceUser.ID, recID)
	if err != nil {
		t.Fatalf("get alice live session: %v", err)
	}
	if err := h.store.SetDisabled(context.Background(), aliceUser.ID, true); err != nil {
		t.Fatalf("disable alice in store: %v", err)
	}

	// Now delete alice.
	r = admin.do("DELETE", "/api/admin/users/"+strconv.FormatInt(aliceUser.ID, 10), nil)
	mustStatus(t, r, 200, "delete alice")
	if r.json()["username"] != "alice" || int(r.json()["hosts_deleted"].(float64)) != 1 || int(r.json()["recordings_deleted"].(float64)) != 1 || int(r.json()["sessions_ended"].(float64)) != 1 {
		t.Fatalf("unexpected delete response: %s", r.Body)
	}

	// Verify live session ended with Phase 1 A ReasonAdminEnded.
	snap := liveSess.Snapshot()
	if snap.State == term.StateRunning || snap.Reason != term.ReasonAdminEnded {
		t.Fatalf("expected live session ended with ReasonAdminEnded, got state=%v reason=%q", snap.State, snap.Reason)
	}

	// Verify recording file on disk and DB row are gone.
	if _, err := os.Stat(recPath); !os.IsNotExist(err) {
		t.Fatalf("expected recording file %s deleted, stat err=%v", recPath, err)
	}
	if _, err := h.store.RecordingByID(context.Background(), recID); err == nil {
		t.Fatalf("expected recording DB row deleted")
	}

	// Verify invite created by alice still appears with created_by_username="alice".
	r = admin.do("GET", "/api/admin/invites", nil)
	mustStatus(t, r, 200, "list invites")
	var invs []map[string]any
	_ = json.Unmarshal(r.Body, &invs)
	foundInv := false
	for _, inv := range invs {
		if inv["id"] == bobInvID {
			foundInv = true
			if inv["created_by_username"] != "alice" {
				t.Fatalf("expected preserved created_by_username=alice, got %+v", inv)
			}
		}
	}
	if !foundInv {
		t.Fatalf("invite created by deleted user missing: %s", r.Body)
	}

	// Recreate a new user with the SAME username "alice".
	time.Sleep(1100 * time.Millisecond)
	r = admin.do("POST", "/api/admin/users", map[string]any{
		"username": "alice", "display_name": "New Alice", "password": "new-alice-pass-1", "role": "member",
	})
	mustStatus(t, r, 201, "recreate alice")
	newAliceID := int64(r.json()["id"].(float64))
	if newAliceID == aliceUser.ID {
		t.Fatalf("expected fresh ID for recreated alice")
	}

	// Old audit records for original alice remain, have user_deleted=true and username="alice".
	r = admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, r, 200, "list audit")
	var auditRows []map[string]any
	_ = json.Unmarshal(r.Body, &auditRows)
	sawDeletedAlice := false
	sawDeleteAction := false
	for _, row := range auditRows {
		if row["action"] == "admin.user.delete" && row["target"] == "alice" {
			sawDeleteAction = true
		}
		if uid, ok := row["user_id"].(float64); ok && int64(uid) == aliceUser.ID {
			if row["username"] != "alice" || row["user_deleted"] != true {
				t.Fatalf("old alice audit row not marked deleted: %+v", row)
			}
			sawDeletedAlice = true
		}
	}
	if !sawDeletedAlice || !sawDeleteAction {
		t.Fatalf("expected deleted alice audit rows (%v) and admin.user.delete (%v)", sawDeletedAlice, sawDeleteAction)
	}

	// Filtering audit log by the NEW alice's ID must NOT include old alice's records.
	r = admin.do("GET", "/api/admin/audit?user="+strconv.FormatInt(newAliceID, 10), nil)
	mustStatus(t, r, 200, "filter audit by new alice")
	var newAliceRows []map[string]any
	_ = json.Unmarshal(r.Body, &newAliceRows)
	for _, row := range newAliceRows {
		if uid, ok := row["user_id"].(float64); ok && int64(uid) == aliceUser.ID {
			t.Fatalf("old alice audit row leaked into new alice filter: %+v", row)
		}
	}
}

func TestAdminDeleteVsReEnableConcurrentHTTP(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_ = h.member(admin, "bob")
	bobUser, _ := h.store.UserByName(context.Background(), "bob")
	mustStatus(t, admin.do("PUT", "/api/admin/users/"+strconv.FormatInt(bobUser.ID, 10), map[string]any{"disabled": true}), 200, "disable bob")

	start := make(chan struct{})
	var wg sync.WaitGroup
	var delRes, enRes resp
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		delRes = admin.do("DELETE", "/api/admin/users/"+strconv.FormatInt(bobUser.ID, 10), nil)
	}()
	go func() {
		defer wg.Done()
		<-start
		enRes = admin.do("PUT", "/api/admin/users/"+strconv.FormatInt(bobUser.ID, 10), map[string]any{"disabled": false})
	}()
	close(start)
	wg.Wait()

	if (delRes.Status == 200) == (enRes.Status == 200) {
		t.Fatalf("expected exactly one success: del=(%d %s) en=(%d %s)", delRes.Status, delRes.Body, enRes.Status, enRes.Body)
	}
	if delRes.Status == 200 {
		if enRes.Status != 404 {
			t.Fatalf("delete won, expected re-enable 404, got %d %s", enRes.Status, enRes.Body)
		}
		if _, err := h.store.UserByID(context.Background(), bobUser.ID); err == nil {
			t.Fatalf("deleted user still exists in DB")
		}
	} else {
		if delRes.Status != 409 || delRes.code() != "user_not_disabled" {
			t.Fatalf("re-enable won, expected delete 409 user_not_disabled, got %d %s", delRes.Status, delRes.Body)
		}
		u, err := h.store.UserByID(context.Background(), bobUser.ID)
		if err != nil || u.Disabled {
			t.Fatalf("re-enable won, expected enabled user, got %+v err=%v", u, err)
		}
	}
}

func TestSecurityPolicyRequireTOTP(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob") // already logged in via password BEFORE policy enabled

	// Create an SSO-logged-in user (carol) directly via store so we can verify SSO exemption.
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
	ssoClient := &client{h: h, cookie: ssoTok}

	// Admin without TOTP (password login) CANNOT enable require_totp.
	r := admin.do("PUT", "/api/admin/security-policy", map[string]any{"require_totp": true})
	if r.Status != 409 || r.code() != "admin_totp_required" {
		t.Fatalf("expected admin_totp_required, got %d %s", r.Status, r.Body)
	}

	// Admin enables TOTP on own account, then enables require_totp.
	enableTOTP(t, admin, "root-password-1")
	r = admin.do("GET", "/api/admin/security-policy", nil)
	mustStatus(t, r, 200, "get policy")
	if int(r.json()["users_without_totp"].(float64)) != 1 || r.json()["current_admin_can_require_totp"] != true {
		t.Fatalf("unexpected policy preview: %s", r.Body)
	}
	if int64(r.json()["login_idle_timeout_seconds"].(float64)) != int64(h.cfg.LoginIdleTimeout.Seconds()) ||
		int64(r.json()["login_max_age_seconds"].(float64)) != int64(h.cfg.LoginAbsoluteLimit.Seconds()) {
		t.Fatalf("unexpected timeout display values: %s", r.Body)
	}

	r = admin.do("PUT", "/api/admin/security-policy", map[string]any{"require_totp": true})
	mustStatus(t, r, 200, "enable require_totp")
	if r.json()["require_totp"] != true {
		t.Fatalf("expected require_totp=true: %s", r.Body)
	}

	// Already-logged-in password user bob is immediately blocked with 403 mfa_required
	// on normal API routes and new WebSocket upgrades.
	for _, ep := range []struct{ method, path string }{
		{"GET", "/api/hosts"},
		{"GET", "/api/sessions"},
		{"GET", "/api/credentials"},
		{"GET", "/api/me/settings"},
	} {
		r = bob.do(ep.method, ep.path, nil)
		if r.Status != 403 || r.code() != "mfa_required" {
			t.Fatalf("bob %s %s: expected 403 mfa_required, got %d %s", ep.method, ep.path, r.Status, r.Body)
		}
	}
	// New WebSocket upgrade is rejected with 403.
	wsURL := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/events/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, wsResp, wsErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Origin": {h.cfg.Origin()},
			"Cookie": {h.srv.cookieName() + "=" + bob.cookie},
		},
	})
	if wsErr == nil || wsResp == nil || wsResp.StatusCode != 403 {
		t.Fatalf("expected WS upgrade 403 for bob without TOTP, got resp=%v err=%v", wsResp, wsErr)
	}

	// Allowed routes for bob: /api/me, /api/me/totp, /api/me/totp/begin, /api/me/totp/enable, /api/logout.
	r = bob.do("GET", "/api/me", nil)
	mustStatus(t, r, 200, "bob /api/me")
	if r.json()["mfa_required"] != true {
		t.Fatalf("expected mfa_required=true on /api/me: %s", r.Body)
	}
	mustStatus(t, bob.do("GET", "/api/me/totp", nil), 200, "bob /api/me/totp")

	// SSO session (carol) is completely unaffected by require_totp.
	mustStatus(t, ssoClient.do("GET", "/api/hosts", nil), 200, "sso user /api/hosts")
	r = ssoClient.do("GET", "/api/me", nil)
	mustStatus(t, r, 200, "sso user /api/me")
	if r.json()["mfa_required"] == true {
		t.Fatalf("SSO user must not have mfa_required=true: %s", r.Body)
	}

	// Bob completes TOTP setup through the allowed endpoints and regains full access.
	r = bob.do("POST", "/api/me/totp/begin", map[string]string{"password": "bob-password-1"})
	mustStatus(t, r, 200, "bob begin totp")
	secretBytes, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(r.json()["secret"].(string))
	if err != nil {
		t.Fatal(err)
	}
	r = bob.do("POST", "/api/me/totp/enable", map[string]string{"code": auth.TOTPCode(secretBytes, time.Now())})
	mustStatus(t, r, 200, "bob enable totp")

	mustStatus(t, bob.do("GET", "/api/hosts", nil), 200, "bob regains /api/hosts after TOTP")
	r = bob.do("GET", "/api/me", nil)
	mustStatus(t, r, 200, "bob /api/me after TOTP")
	if r.json()["mfa_required"] == true {
		t.Fatalf("expected mfa_required cleared after TOTP: %s", r.Body)
	}
}

func TestSecurityPolicyForbidSavedPasswordAndJumpHosts(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	bobUser, _ := h.store.UserByName(context.Background(), "bob")
	srv := h.sshServer(t.TempDir())

	// Create a private key, a password-based jump host, a downstream host, and a key host.
	r := bob.do("POST", "/api/credentials", map[string]any{"name": "ed25519-key", "mode": "generate"})
	mustStatus(t, r, 201, "create key")
	keyID := int64(r.json()["id"].(float64))

	r = bob.do("POST", "/api/hosts", map[string]any{
		"name": "bastion", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "jump-secret-password",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create jump host")
	jumpID := int64(r.json()["id"].(float64))

	r = bob.do("POST", "/api/hosts", map[string]any{
		"name": "app-inner", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "inner-secret-password",
		"jump_host_id": jumpID, "persistence": "none",
	})
	mustStatus(t, r, 201, "create inner host")
	innerID := int64(r.json()["id"].(float64))

	r = bob.do("POST", "/api/hosts", map[string]any{
		"name": "key-only", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "key", "credential_id": keyID,
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create key host")
	keyHostID := int64(r.json()["id"].(float64))

	// Preview impact before turning on policy.
	r = admin.do("GET", "/api/admin/security-policy", nil)
	mustStatus(t, r, 200, "get policy impact")
	impact := r.json()["saved_password_impact"].(map[string]any)
	if int(impact["total_hosts"].(float64)) != 2 {
		t.Fatalf("expected 2 affected hosts, got %v", impact)
	}
	jumps := impact["jump_hosts"].([]any)
	if len(jumps) != 1 || jumps[0].(map[string]any)["host_name"] != "bastion" {
		t.Fatalf("expected bastion in jump_hosts impact, got %v", jumps)
	}

	// Enable forbid_saved_password.
	r = admin.do("PUT", "/api/admin/security-policy", map[string]any{"forbid_saved_password": true})
	mustStatus(t, r, 200, "enable forbid_saved_password")
	cleared := r.json()["cleared"].(map[string]any)
	if int(cleared["hosts_cleared"].(float64)) != 2 || int(cleared["credentials_deleted"].(float64)) != 2 {
		t.Fatalf("unexpected cleared summary: %v", cleared)
	}

	// Confirm in DB that password credentials are completely gone, while key credential survives.
	creds, err := h.store.ListCredentials(context.Background(), bobUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(creds) != 1 || creds[0].Kind != store.CredPrivateKey || creds[0].ID != keyID {
		t.Fatalf("expected only private key credential remaining, got %+v", creds)
	}

	// Confirm affected hosts are now auth='ask' and credential_id=nil; key host unchanged.
	jHost, _ := h.store.Host(context.Background(), bobUser.ID, jumpID)
	iHost, _ := h.store.Host(context.Background(), bobUser.ID, innerID)
	kHost, _ := h.store.Host(context.Background(), bobUser.ID, keyHostID)
	if jHost.Auth != store.AuthAsk || jHost.CredentialID != nil {
		t.Fatalf("jump host not converted to ask: %+v", jHost)
	}
	if iHost.Auth != store.AuthAsk || iHost.CredentialID != nil || iHost.JumpHostID == nil || *iHost.JumpHostID != jumpID {
		t.Fatalf("inner host mismatch: %+v", iHost)
	}
	if kHost.Auth != store.AuthKey || kHost.CredentialID == nil || *kHost.CredentialID != keyID {
		t.Fatalf("key host should be untouched: %+v", kHost)
	}

	// Connecting to inner host through cleared jump host fails with jump_no_credential.
	r = bob.do("POST", "/api/sessions", map[string]any{"host_id": innerID, "password": "pw", "open": map[string]any{"kind": "shell"}})
	if r.Status != 502 || r.code() != "jump_no_credential" {
		t.Fatalf("expected jump_no_credential through cleared jump host, got %d %s", r.Status, r.Body)
	}

	// Creating a new host with auth='password' is rejected with 422 saved_password_forbidden.
	r = bob.do("POST", "/api/hosts", map[string]any{
		"name": "new-pw", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "secret",
		"persistence": "none",
	})
	if r.Status != 422 || r.code() != "saved_password_forbidden" {
		t.Fatalf("create password host: expected 422 saved_password_forbidden, got %d %s", r.Status, r.Body)
	}

	// Editing an existing host to auth='password' is rejected with 422 saved_password_forbidden.
	r = bob.do("PUT", "/api/hosts/"+strconv.FormatInt(keyHostID, 10), map[string]any{
		"name": "key-only", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "secret",
		"persistence": "none",
	})
	if r.Status != 422 || r.code() != "saved_password_forbidden" {
		t.Fatalf("edit password host: expected 422 saved_password_forbidden, got %d %s", r.Status, r.Body)
	}

	// Creating an auth='ask' host and switching the jump host to auth='key' both succeed!
	mustStatus(t, bob.do("POST", "/api/hosts", map[string]any{
		"name": "ask-ok", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "ask", "persistence": "none",
	}), 201, "create ask host")
	mustStatus(t, bob.do("PUT", "/api/hosts/"+strconv.FormatInt(jumpID, 10), map[string]any{
		"name": "bastion", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "key", "credential_id": keyID,
		"persistence": "none",
	}), 200, "switch jump host to key")

	// Verify audit log recorded admin.security_policy with details.
	r = admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, r, 200, "list audit")
	if !strings.Contains(string(r.Body), "admin.security_policy") || !strings.Contains(string(r.Body), `"cleared_hosts":2`) {
		t.Fatalf("expected admin.security_policy audit entry with cleared_hosts:2, got %s", r.Body)
	}
}
