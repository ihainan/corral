package web

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/store"
)

// A36: First deploy with CORRAL_LOCAL_LOGIN=off allows creating the first
// administrator via SSO using the one-time setup token and rejects password setup.
func TestUX12_A36_SetupOIDCWhenLocalLoginOff(t *testing.T) {
	op := newFakeOP(t)
	h := newHarness(t, withOIDC(op, config.LocalLoginOff, func(oc *config.OIDCConfig) {
		// Even when new SSO signups normally need approval, the first setup admin must be enabled.
		oc.OpenSignup = false
	}))

	setupTok, err := h.auth.PrepareSetup(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Direct password setup is rejected when CORRAL_LOCAL_LOGIN=off.
	c := &client{h: h}
	r := c.do("POST", "/api/setup", map[string]any{
		"token":    setupTok,
		"username": "root",
		"password": "root-password-1",
	})
	if r.Status != http.StatusForbidden || r.code() != "local_login_off" {
		t.Fatalf("password setup under local_login=off: status=%d body=%s", r.Status, r.Body)
	}
	if needed, _ := h.auth.SetupNeeded(t.Context()); !needed {
		t.Fatal("setup should still be needed after rejected password setup")
	}

	// 2. Unauthenticated normal SSO sign-in before setup is still rejected with setup_needed.
	if got := ssoError(t, newBrowser(t, h).signIn("/")); got != auth.ReasonSetup {
		t.Fatalf("normal SSO before setup: got %q, want %q", got, auth.ReasonSetup)
	}

	// 3. POST /api/setup/oidc with wrong token returns 403 bad_setup_token.
	r = c.do("POST", "/api/setup/oidc", map[string]any{"token": "wrong-token"})
	if r.Status != http.StatusForbidden || r.code() != "bad_setup_token" {
		t.Fatalf("wrong setup token: status=%d body=%s", r.Status, r.Body)
	}

	// 4. POST /api/setup/oidc with valid token completes setup and signs in as enabled admin.
	b := newBrowser(t, h)
	res := b.api("POST", "/api/setup/oidc", map[string]any{"token": setupTok})
	if res.Status != http.StatusOK {
		t.Fatalf("setup/oidc start: status=%d body=%s", res.Status, res.Body)
	}
	authURL, _ := res.json()["url"].(string)
	if authURL == "" {
		t.Fatalf("setup/oidc missing url: %s", res.Body)
	}
	landed := b.follow(authURL)
	if landed.StatusCode != http.StatusFound || landed.Header.Get("Location") != "/" {
		t.Fatalf("setup/oidc callback landed at %d %q (want 302 /)", landed.StatusCode, landed.Header.Get("Location"))
	}

	meResp := b.api("GET", "/api/me", nil)
	if meResp.Status != http.StatusOK {
		t.Fatalf("GET /api/me after SSO setup: status=%d body=%s", meResp.Status, meResp.Body)
	}
	me := meResp.json()
	if me["role"] != store.RoleAdmin {
		t.Fatalf("first SSO admin role = %v, want admin", me["role"])
	}
	if needed, _ := h.auth.SetupNeeded(t.Context()); needed {
		t.Fatal("setup should be marked complete")
	}

	// 5. Subsequent POST /api/setup/oidc returns 409 setup_done.
	r = c.do("POST", "/api/setup/oidc", map[string]any{"token": setupTok})
	if r.Status != http.StatusConflict || r.code() != "setup_done" {
		t.Fatalf("setup/oidc after completion: status=%d body=%s", r.Status, r.Body)
	}
}

// A37: Creating password users, creating invites, checking invites, and
// redeeming invites all respect CORRAL_LOCAL_LOGIN without consuming invites.
func TestUX12_A37_LocalLoginPolicyOnCreateAndInvite(t *testing.T) {
	op := newFakeOP(t)
	h := newHarness(t, withOIDC(op, config.LocalLoginAll, nil))
	root := h.admin()

	cases := []struct {
		name      string
		localMode string
		role      string
		wantOK    bool
	}{
		{name: "all_member", localMode: config.LocalLoginAll, role: store.RoleMember, wantOK: true},
		{name: "all_admin", localMode: config.LocalLoginAll, role: store.RoleAdmin, wantOK: true},
		{name: "admins_member_blocked", localMode: config.LocalLoginAdmins, role: store.RoleMember, wantOK: false},
		{name: "admins_admin_allowed", localMode: config.LocalLoginAdmins, role: store.RoleAdmin, wantOK: true},
		{name: "off_member_blocked", localMode: config.LocalLoginOff, role: store.RoleMember, wantOK: false},
		{name: "off_admin_blocked", localMode: config.LocalLoginOff, role: store.RoleAdmin, wantOK: false},
	}

	// Sign in root via SSO so root stays authenticated even when LocalLogin=off.
	op.who = fakeWho{Sub: "sub-root-a37", Username: "root-sso", Email: "root@example.com"}
	rootUser, err := h.store.UserByName(t.Context(), "root")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.LinkIdentity(t.Context(), rootUser.ID, &store.OIDCIdentity{
		Issuer: op.issuer(), Subject: "sub-root-a37",
	}); err != nil {
		t.Fatal(err)
	}
	ssoAdmin := newBrowser(t, h)
	if landed := ssoAdmin.signIn("/"); landed.StatusCode != http.StatusFound || landed.Header.Get("Location") != "/" {
		t.Fatalf("sso admin sign-in landed at %d %q", landed.StatusCode, landed.Header.Get("Location"))
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.auth.SetLocalLogin(tc.localMode)

			uResp := ssoAdmin.api("POST", "/api/admin/users", map[string]any{
				"username":    "u" + tc.name,
				"password":    "valid-password-123",
				"role":        tc.role,
				"must_change": false,
			})
			if tc.wantOK {
				if uResp.Status != http.StatusCreated {
					t.Errorf("create user: got %d %s, want 201", uResp.Status, uResp.Body)
				}
			} else {
				if uResp.Status != http.StatusForbidden || uResp.code() != "local_login_off" {
					t.Errorf("create user: got %d %s, want 403 local_login_off", uResp.Status, uResp.Body)
				}
			}

			iResp := ssoAdmin.api("POST", "/api/admin/invites", map[string]any{
				"role":      tc.role,
				"note":      "case-" + tc.name,
				"ttl_hours": 24,
			})
			if tc.wantOK {
				if iResp.Status != http.StatusOK {
					t.Errorf("create invite: got %d %s, want 200", iResp.Status, iResp.Body)
				}
			} else {
				if iResp.Status != http.StatusForbidden || iResp.code() != "local_login_off" {
					t.Errorf("create invite: got %d %s, want 403 local_login_off", iResp.Status, iResp.Body)
				}
			}
			_ = i
		})
	}

	// Create a member invite while local_login=all, then tighten to admins:
	// invite info & redeem must reject with 403 local_login_off and NOT consume the invite.
	h.auth.SetLocalLogin(config.LocalLoginAll)
	invRes := root.do("POST", "/api/admin/invites", map[string]any{"role": store.RoleMember, "note": "pre-tighten", "ttl_hours": 24})
	mustStatus(t, invRes, http.StatusOK, "create pre-tighten invite")
	invURL, _ := invRes.json()["url"].(string)
	invTok := invURL[strings.LastIndex(invURL, "/")+1:]

	h.auth.SetLocalLogin(config.LocalLoginAdmins)
	anon := &client{h: h}
	infoRes := anon.do("GET", "/api/invites/"+invTok, nil)
	if infoRes.Status != http.StatusForbidden || infoRes.code() != "local_login_off" {
		t.Fatalf("GET invite after tighten: got %d %s, want 403 local_login_off", infoRes.Status, infoRes.Body)
	}
	redeemRes := anon.do("POST", "/api/invites/"+invTok+"/redeem", map[string]any{
		"username": "late-member",
		"password": "valid-password-123",
	})
	if redeemRes.Status != http.StatusForbidden || redeemRes.code() != "local_login_off" {
		t.Fatalf("redeem invite after tighten: got %d %s, want 403 local_login_off", redeemRes.Status, redeemRes.Body)
	}

	// Verify invite was NOT consumed when policy relaxes back to all.
	h.auth.SetLocalLogin(config.LocalLoginAll)
	infoAgain := anon.do("GET", "/api/invites/"+invTok, nil)
	if infoAgain.Status != http.StatusOK {
		t.Fatalf("invite was consumed on rejected redeem: got %d %s", infoAgain.Status, infoAgain.Body)
	}
}

// A38: SSO failures log underlying details as server warnings and expose the
// latest sanitized failure reason & detail on GET /api/admin/settings.
func TestUX12_A38_SSOFailureLoggedAndExposedToAdmin(t *testing.T) {
	op := newFakeOP(t)
	h := newHarness(t, withOIDC(op, config.LocalLoginAll, nil))
	root := h.admin()

	var logBuf bytes.Buffer
	var logMu sync.Mutex
	h.srv.log = slog.New(slog.NewTextHandler(&lockedWriter{mu: &logMu, w: &logBuf}, &slog.HandlerOptions{Level: slog.LevelDebug}))

	// 1. Trigger token endpoint invalid_client failure by mismatching the secret on fakeOP.
	op.mu.Lock()
	origSecret := op.secret
	op.secret = "different-secret-on-provider"
	op.mu.Unlock()

	if got := ssoError(t, newBrowser(t, h).signIn("/")); got != auth.ReasonInvalidToken {
		t.Fatalf("expected invalid_token, got %q", got)
	}

	op.mu.Lock()
	op.secret = origSecret
	op.mu.Unlock()

	logMu.Lock()
	logged := logBuf.String()
	logMu.Unlock()
	if !strings.Contains(logged, "level=WARN") || !strings.Contains(logged, "invalid_client") {
		t.Fatalf("expected WARN log containing invalid_client, got:\n%s", logged)
	}
	if strings.Contains(logged, origSecret) {
		t.Fatalf("log leaked client secret!")
	}

	// Check admin settings status surfaces sso_last_failure.
	stRes := root.do("GET", "/api/admin/settings", nil)
	mustStatus(t, stRes, http.StatusOK, "admin settings")
	var parsed struct {
		Status struct {
			SSOConfigured  bool `json:"sso_configured"`
			SSOLastFailure *struct {
				At     int64  `json:"at"`
				Reason string `json:"reason"`
				Detail string `json:"detail"`
			} `json:"sso_last_failure"`
		} `json:"status"`
	}
	if err := json.Unmarshal(stRes.Body, &parsed); err != nil {
		t.Fatal(err)
	}
	if !parsed.Status.SSOConfigured {
		t.Fatal("expected status.sso_configured=true")
	}
	if parsed.Status.SSOLastFailure == nil {
		t.Fatal("expected status.sso_last_failure to be populated")
	}
	if parsed.Status.SSOLastFailure.Reason != auth.ReasonInvalidToken {
		t.Fatalf("sso_last_failure.reason = %q, want %q", parsed.Status.SSOLastFailure.Reason, auth.ReasonInvalidToken)
	}
	if !strings.Contains(parsed.Status.SSOLastFailure.Detail, "invalid_client") {
		t.Fatalf("sso_last_failure.detail = %q, want invalid_client", parsed.Status.SSOLastFailure.Detail)
	}

	// 2. Provider callback error (?error=access_denied&error_description=...) is recorded in server log & admin status,
	// while browser redirect only gets ?sso_error=provider_denied.
	b := newBrowser(t, h)
	landed := b.get("/api/auth/oidc/callback?error=access_denied&error_description=user+cancelled")
	loc, err := url.Parse(landed.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := loc.Query().Get("sso_error"); got != auth.ReasonDenied {
		t.Fatalf("callback provider error redirect sso_error = %q, want %q", got, auth.ReasonDenied)
	}
	if strings.Contains(loc.RawQuery, "cancelled") {
		t.Fatalf("browser redirect leaked provider error_description: %s", loc.RawQuery)
	}
	stRes2 := root.do("GET", "/api/admin/settings", nil)
	mustStatus(t, stRes2, http.StatusOK, "admin settings 2")
	var parsed2 struct {
		Status struct {
			SSOLastFailure *struct {
				Reason string `json:"reason"`
				Detail string `json:"detail"`
			} `json:"sso_last_failure"`
		} `json:"status"`
	}
	_ = json.Unmarshal(stRes2.Body, &parsed2)
	if parsed2.Status.SSOLastFailure == nil || !strings.Contains(parsed2.Status.SSOLastFailure.Detail, "access_denied") {
		t.Fatalf("expected access_denied in sso_last_failure, got %+v", parsed2.Status.SSOLastFailure)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (lw *lockedWriter) Write(p []byte) (int, error) {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	return lw.w.Write(p)
}

// A39: Audit filter kind=account (and CSV export) includes auth.sso.* events,
// and kind=other excludes them.
func TestUX12_A39_AuditAccountKindIncludesSSO(t *testing.T) {
	op := newFakeOP(t)
	h := newHarness(t, withOIDC(op, config.LocalLoginAll, nil))
	root := h.admin()

	// Trigger a real SSO login to record auth.sso.login.
	if landed := newBrowser(t, h).signIn("/"); landed.StatusCode != http.StatusFound || landed.Header.Get("Location") != "/" {
		t.Fatalf("sso sign-in landed at %d %q", landed.StatusCode, landed.Header.Get("Location"))
	}

	acctRes := root.do("GET", "/api/admin/audit?kind=account", nil)
	mustStatus(t, acctRes, http.StatusOK, "audit account")
	if !strings.Contains(string(acctRes.Body), `"auth.sso.login"`) {
		t.Fatalf("kind=account missing auth.sso.login: %s", acctRes.Body)
	}

	otherRes := root.do("GET", "/api/admin/audit?kind=other", nil)
	mustStatus(t, otherRes, http.StatusOK, "audit other")
	if strings.Contains(string(otherRes.Body), `"auth.sso.login"`) {
		t.Fatalf("kind=other unexpectedly contains auth.sso.login: %s", otherRes.Body)
	}

	csvAcct := root.do("GET", "/api/admin/audit/export?kind=account", nil)
	mustStatus(t, csvAcct, http.StatusOK, "audit export account")
	if !strings.Contains(string(csvAcct.Body), "auth.sso.login") {
		t.Fatalf("CSV export kind=account missing auth.sso.login")
	}

	csvOther := root.do("GET", "/api/admin/audit/export?kind=other", nil)
	mustStatus(t, csvOther, http.StatusOK, "audit export other")
	if strings.Contains(string(csvOther.Body), "auth.sso.login") {
		t.Fatalf("CSV export kind=other unexpectedly contains auth.sso.login")
	}
}

// A41: When CORRAL_AUX_LLM_API_KEY or CORRAL_SPEECH_API_KEY is supplied via
// environment variable, GET /api/admin/settings locks the paired base URL with
// lock_reason="key_env_override" so the UI does not appear editable.
func TestUX12_A41_KeyEnvLocksBaseURLView(t *testing.T) {
	cases := []struct {
		name     string
		envSet   map[string]bool
		cfgMut   func(*config.Config)
		urlKey   string
		wantLock bool
		wantRsn  string
	}{
		{
			name:   "aux_key_env_locks_aux_url",
			envSet: map[string]bool{"CORRAL_AUX_LLM_API_KEY": true},
			cfgMut: func(c *config.Config) {
				c.AuxLLMAPIKey = "sk-env-aux"
			},
			urlKey:   SettingAuxLLMBaseURL,
			wantLock: true,
			wantRsn:  SettingLockKeyEnv,
		},
		{
			name:   "speech_key_env_locks_speech_url",
			envSet: map[string]bool{"CORRAL_SPEECH_API_KEY": true},
			cfgMut: func(c *config.Config) {
				c.SpeechAPIKey = "sk-env-speech"
			},
			urlKey:   SettingSpeechBaseURL,
			wantLock: true,
			wantRsn:  SettingLockKeyEnv,
		},
		{
			name:   "both_url_and_key_env_keeps_env_lock",
			envSet: map[string]bool{"CORRAL_AUX_LLM_BASE_URL": true, "CORRAL_AUX_LLM_API_KEY": true},
			cfgMut: func(c *config.Config) {
				c.AuxLLMBaseURL = "https://api.example.com/v1"
				c.AuxLLMAPIKey = "sk-env-aux"
			},
			urlKey:   SettingAuxLLMBaseURL,
			wantLock: true,
			wantRsn:  SettingLockEnv,
		},
		{
			name:     "no_env_unlocked",
			envSet:   map[string]bool{},
			cfgMut:   func(*config.Config) {},
			urlKey:   SettingAuxLLMBaseURL,
			wantLock: false,
			wantRsn:  "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(c *config.Config) {
				c.EnvSet = tc.envSet
				tc.cfgMut(c)
			})
			root := h.admin()
			res := root.do("GET", "/api/admin/settings", nil)
			mustStatus(t, res, http.StatusOK, "get settings")
			var parsed struct {
				Settings []adminSettingView `json:"settings"`
			}
			if err := json.Unmarshal(res.Body, &parsed); err != nil {
				t.Fatal(err)
			}
			var found *adminSettingView
			for i := range parsed.Settings {
				if parsed.Settings[i].Key == tc.urlKey {
					found = &parsed.Settings[i]
					break
				}
			}
			if found == nil {
				t.Fatalf("setting %q not found", tc.urlKey)
			}
			if found.Locked != tc.wantLock || found.LockReason != tc.wantRsn {
				t.Fatalf("%s: locked=%v lock_reason=%q, want locked=%v lock_reason=%q",
					tc.urlKey, found.Locked, found.LockReason, tc.wantLock, tc.wantRsn)
			}
			if tc.wantRsn == SettingLockKeyEnv && found.Source == SettingSourceEnv {
				t.Fatalf("%s: source should not be %q when only the API key env is set", tc.urlKey, SettingSourceEnv)
			}
		})
	}
}

// A43: Admin aux-llm test and models endpoints honor clear_key=true and do not
// reuse the saved organization API key when clear_key is set.
func TestUX12_A43_AuxLLMTestAndModelsHonorClearKey(t *testing.T) {
	var mu sync.Mutex
	var gotAuthHeaders []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuthHeaders = append(gotAuthHeaders, r.Header.Get("Authorization"))
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/models") {
			writeJSON(w, http.StatusOK, map[string]any{"data": []map[string]string{{"id": "demo-model"}}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": "ok"}}},
		})
	}))
	defer upstream.Close()

	h := newHarness(t)
	h.srv.adminAuxClient = upstream.Client()
	root := h.admin()

	mustStatus(t, root.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingAuxLLMBaseURL: upstream.URL + "/v1",
			SettingAuxLLMModel:   "demo-model",
			SettingAuxLLMAPIKey:  "sk-saved-org-key",
		},
	}), http.StatusOK, "save aux llm")

	// 1. Test without clear_key reuses saved key.
	mustStatus(t, root.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{
		"base_url": upstream.URL + "/v1",
		"model":    "demo-model",
	}), http.StatusOK, "test keep key")

	// 2. Test with clear_key=true sends NO Authorization header.
	mustStatus(t, root.do("POST", "/api/admin/settings/aux-llm/test", map[string]any{
		"base_url":  upstream.URL + "/v1",
		"model":     "demo-model",
		"clear_key": true,
	}), http.StatusOK, "test clear key")

	// 3. Models fetch with clear_key=true also sends NO Authorization header.
	mustStatus(t, root.do("POST", "/api/admin/settings/aux-llm/models", map[string]any{
		"base_url":  upstream.URL + "/v1",
		"clear_key": true,
	}), http.StatusOK, "models clear key")

	mu.Lock()
	headers := append([]string(nil), gotAuthHeaders...)
	mu.Unlock()
	if len(headers) != 3 {
		t.Fatalf("expected 3 upstream requests, got %d: %v", len(headers), headers)
	}
	if headers[0] != "Bearer sk-saved-org-key" {
		t.Errorf("request 0 auth = %q, want Bearer sk-saved-org-key", headers[0])
	}
	if headers[1] != "" {
		t.Errorf("request 1 (test clear_key=true) auth = %q, want empty", headers[1])
	}
	if headers[2] != "" {
		t.Errorf("request 2 (models clear_key=true) auth = %q, want empty", headers[2])
	}
}

// A31: GET /api/admin/users/{id} returns live counts of active logins and active
// personal access tokens for accurate disable/reset impact confirmation dialogs.
func TestUX12_A31_AdminUserDetailIncludesImpactCounts(t *testing.T) {
	h := newHarness(t)
	root := h.admin()
	mustStatus(t, root.do("POST", "/api/admin/users", map[string]any{
		"username":    "bob",
		"password":    "bob-password-123",
		"role":        store.RoleMember,
		"must_change": false,
	}), http.StatusCreated, "create bob")

	bob := &client{h: h}
	mustStatus(t, bob.do("POST", "/api/login", map[string]any{
		"username": "bob",
		"password": "bob-password-123",
	}), http.StatusOK, "bob login")
	mustStatus(t, bob.do("POST", "/api/me/tokens", map[string]any{
		"name":  "ci-token",
		"scope": "read",
	}), http.StatusCreated, "bob token")

	bobUser, err := h.store.UserByName(t.Context(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	detailRes := root.do("GET", "/api/admin/users/"+url.PathEscape(strconvItoa64(bobUser.ID)), nil)
	mustStatus(t, detailRes, http.StatusOK, "admin user detail")
	var detail struct {
		ActiveLogins int `json:"active_logins"`
		ActiveTokens int `json:"active_tokens"`
		OpenSessions int `json:"open_sessions"`
		OpenForwards int `json:"open_forwards"`
		OpenCode     int `json:"open_code"`
	}
	if err := json.Unmarshal(detailRes.Body, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.ActiveLogins != 1 {
		t.Errorf("active_logins = %d, want 1", detail.ActiveLogins)
	}
	if detail.ActiveTokens != 1 {
		t.Errorf("active_tokens = %d, want 1", detail.ActiveTokens)
	}
}

func strconvItoa64(v int64) string {
	return string(appendInt64(nil, v))
}

func appendInt64(b []byte, v int64) []byte {
	if v == 0 {
		return append(b, '0')
	}
	var tmp [20]byte
	i := len(tmp)
	for v > 0 {
		i--
		tmp[i] = byte('0' + v%10)
		v /= 10
	}
	return append(b, tmp[i:]...)
}

// A17: Host diagnostics note reflects custom tmux socket when configured.
func TestUX12_A17_HostDiagCustomTmuxSocketNote(t *testing.T) {
	baseCaps := &store.HostCapabilities{
		OS:             "Linux",
		Arch:           "amd64",
		ProcStat:       store.ProcReadable,
		ProcEnviron:    store.ProcReadable,
		Tmux:           store.CapInstalled,
		TmuxVersion:    "tmux 3.4",
		TmuxSessions:   store.TriNo,
		Python3:        store.CapInstalled,
		Python3SQLite3: store.CapInstalled,
		InContainer:    store.TriNo,
		IsWSL:          store.TriNo,
	}

	cases := []struct {
		name       string
		socket     string
		wantCode   string
		wantSocket string
	}{
		{name: "default_socket", socket: "", wantCode: "tmux_no_sessions"},
		{name: "named_socket", socket: "team", wantCode: "tmux_no_sessions_custom_socket", wantSocket: "team"},
		{name: "path_socket", socket: "/tmp/tmux-custom.sock", wantCode: "tmux_no_sessions_custom_socket", wantSocket: "/tmp/tmux-custom.sock"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateHostDiagnostics(HostDiagInput{
				Auth:       store.AuthKey,
				TmuxSocket: tc.socket,
				Caps:       baseCaps,
			})
			var found *store.HostDiagIssue
			for i := range got.Notes {
				if got.Notes[i].Code == tc.wantCode {
					found = &got.Notes[i]
					break
				}
			}
			if found == nil {
				t.Fatalf("expected note %q, got %+v", tc.wantCode, got.Notes)
			}
			if tc.wantSocket != "" && found.Params["socket"] != tc.wantSocket {
				t.Fatalf("note socket param = %q, want %q", found.Params["socket"], tc.wantSocket)
			}
		})
	}
}
