package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

var Version = "dev"

// instance tells this run of the gateway from the one before (a restart, an
// update): a session the browser finds gone after one was not ended by anyone,
// and a tmux or herdr session is opened again by itself.
var instance = func() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}()

type meView struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	TOTP        bool   `json:"totp"`
	// The password was set by an administrator: nothing but changing it (and
	// signing out) is allowed until then.
	MustChangePassword bool `json:"must_change_password,omitempty"`
	// Security policy requires two-step sign-in on this password login: only
	// TOTP setup, /api/me and /api/logout are allowed until enabled.
	MFARequired bool `json:"mfa_required,omitempty"`
	// HasPassword: false for an account single sign-on is the only way into.
	HasPassword bool `json:"has_password"`
	// SSO: its bindings to single sign-on (where asked for: Settings).
	SSO []*store.OIDCIdentity `json:"sso,omitempty"`
	// AvatarAt: its picture's time (0: none; GET /api/users/{id}/avatar?v=…).
	AvatarAt int64 `json:"avatar_at,omitempty"`
}

func viewMe(u *store.User) *meView {
	return &meView{ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Role: u.Role, TOTP: u.TOTP, MustChangePassword: u.MustChangePassword, HasPassword: u.HasPassword(), AvatarAt: u.AvatarAt}
}

func (s *Server) viewMeFor(ctx context.Context, u *store.User, sessionHash string) *meView {
	v := viewMe(u)
	v.MFARequired = s.mfaRequiredFor(ctx, u, sessionHash)
	return v
}

func (s *Server) apiBootstrap(w http.ResponseWriter, r *http.Request) {
	needed, err := s.auth.SetupNeeded(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	rec := s.sysSettings.Recording()
	out := map[string]any{
		"version":                Version,
		"commit":                 buildCommit(),
		"instance":               instance,
		"setup_needed":           needed,
		"default_language":       s.sysSettings.DefaultLanguage(),
		"forwarding":             s.cfg.ForwardDomain != "",
		"code":                   s.sysSettings.CodeServer(),
		"upload_max_bytes":       s.sysSettings.UploadMaxBytes(),
		"recording":              rec,
		"user":                   nil,
		"local_login":            s.cfg.LocalLogin,
		"herdr_install":          s.herdrDist != nil,
		"corrald_admin_disabled": s.corraldAdminDisabled(),
		"personal_access_tokens": s.sysSettings.PersonalAccessTokens(),
		"exited_agents":          s.exitedAgentsEnabled(),
	}
	if s.herdrDist != nil {
		out["herdr_version"] = s.herdrDist.Version
	}
	if s.oidc != nil {
		out["oidc"] = map[string]any{"enabled": true, "button": s.oidc.Button()}
	}
	if pol, perr := s.store.SecurityPolicy(r.Context()); perr == nil {
		out["require_totp"] = pol.RequireTOTP
		out["forbid_saved_password"] = pol.ForbidSavedPassword
	}
	if u := currentUser(r); u != nil {
		me := s.viewMeFor(r.Context(), u, loginHash(r))
		out["user"] = me
		// Recordings stay reachable after recording was turned off. (Not said
		// to an account that must choose its password or set up two-step first.)
		if !rec && !u.MustChangePassword && !me.MFARequired {
			owner := u.ID
			if u.IsAdmin() {
				owner = 0
			}
			has, _ := s.store.HasRecordings(r.Context(), owner)
			out["recordings"] = has
		}
	}
	if rec {
		out["recordings"] = true
		if days := s.sysSettings.RecordingDays(); days > 0 {
			out["recording_days"] = days
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type credentialsBody struct {
	Token       string `json:"token"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

func (s *Server) apiSetup(w http.ResponseWriter, r *http.Request) {
	if !s.auth.AllowAttempt(s.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, try again later")
		return
	}
	var b credentialsBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	u, err := s.auth.CompleteSetup(r.Context(), b.Token, strings.TrimSpace(b.Username), strings.TrimSpace(b.DisplayName), b.Password)
	if err != nil {
		s.writeAccountError(w, r, err)
		return
	}
	s.auditAs(r, u, "setup.complete", u.Username, nil)
	s.signIn(w, r, u)
}

func (s *Server) apiSetupOIDC(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		writeError(w, http.StatusNotFound, "not_found", "single sign-on is not set up")
		return
	}
	if !s.auth.AllowAttempt(s.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, try again later")
		return
	}
	var b struct {
		Token string `json:"token"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.auth.VerifySetupToken(r.Context(), b.Token); err != nil {
		s.writeAccountError(w, r, err)
		return
	}
	u, cookie, err := s.oidc.BeginSetup(r.Context(), s.ssoOrigin(r))
	if err != nil {
		var se *auth.SSOError
		if errors.As(err, &se) {
			s.logAndRecordSSOFailure(r, se, false)
			writeError(w, http.StatusBadGateway, se.Reason, "single sign-on is not available now")
			return
		}
		s.internalError(w, r, err)
		return
	}
	s.setSSOCookie(w, cookie, int((10 * time.Minute).Seconds()))
	writeJSON(w, http.StatusOK, map[string]any{"url": u})
}

func (s *Server) apiLogin(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ip := s.clientIP(r)
	u, tok, err := s.auth.Login(r.Context(), b.Username, b.Password, ip, r.UserAgent())
	var needCode *auth.MFARequiredError
	if errors.As(err, &needCode) {
		// Password right; the one-time code comes next.
		s.auditAs(r, u, "login.password_ok", u.Username, nil)
		writeJSON(w, http.StatusOK, map[string]any{"code_required": true, "token": needCode.Token})
		return
	}
	if err != nil {
		var locked *auth.LockedError
		switch {
		case errors.As(err, &locked):
			s.auditAs(r, nil, "login.locked", b.Username, signInAs(b.Username))
			writeErrorExtra(w, http.StatusTooManyRequests, "locked", "too many failed attempts",
				map[string]any{"retry_after": int(locked.RetryAfter.Seconds())})
		case errors.Is(err, auth.ErrRateLimited):
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, try again later")
		case errors.Is(err, auth.ErrBusy):
			writeError(w, http.StatusServiceUnavailable, "busy", "the server is busy, try again in a moment")
		case errors.Is(err, auth.ErrInvalidLogin):
			s.auditAs(r, nil, "login.failed", truncate(b.Username, 64), signInAs(b.Username))
			writeError(w, http.StatusUnauthorized, "invalid_login", "wrong username or password")
		case errors.Is(err, auth.ErrLocalLoginOff):
			// (Said only once the password was right: a wrong one is the same whoever's account.)
			s.auditAs(r, u, "login.local_off", u.Username, nil)
			writeError(w, http.StatusForbidden, "local_login_off", "sign in with single sign-on")
		default:
			s.internalError(w, r, err)
		}
		return
	}
	s.auditAs(r, u, "login.success", u.Username, nil)
	s.setSessionCookie(w, tok)
	writeJSON(w, http.StatusOK, map[string]any{"user": s.viewMeFor(r.Context(), u, auth.HashToken(tok))})
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request, u *store.User) {
	tok, err := s.auth.StartSession(r.Context(), u.ID, s.clientIP(r), r.UserAgent())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.setSessionCookie(w, tok)
	writeJSON(w, http.StatusOK, map[string]any{"user": s.viewMeFor(r.Context(), u, auth.HashToken(tok))})
}

func (s *Server) apiLogout(w http.ResponseWriter, r *http.Request) {
	hash := loginHash(r)
	// Not tied to the request: a browser giving up must not leave the login
	// (and the push subscriptions and forward access hanging off it) behind.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	// (Asked before it ends: a login single sign-on made signs out at the provider too, where so set.)
	next := s.ssoLogoutURL(ctx, r, hash)
	uid := currentUser(r).ID
	s.loginRevokeMu.Lock()
	err := s.auth.Logout(ctx, hash)
	var pendingReconnects []*reconnectEntry
	if err == nil {
		if ok, lerr := s.auth.HasLogin(ctx, uid); lerr == nil && !ok {
			pendingReconnects = s.detachReconnectsNoLogin(uid)
		}
	}
	s.loginRevokeMu.Unlock()
	s.closeSockets(uid, hash) // what is open ends either way
	if err != nil {
		s.log.Error("sign-out failed", "err", err)
		writeError(w, http.StatusInternalServerError, "logout_failed", "could not sign out; try again")
		return
	}
	for _, e := range pendingReconnects {
		s.failReconnectEntry(e, nil, nil, "signed out", ReconnectReasonNoLogin)
	}
	s.audit(r, "logout", "", nil)
	s.clearSessionCookie(w)
	out := map[string]any{"ok": true}
	if next != "" {
		out["redirect"] = next
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiMe(w http.ResponseWriter, r *http.Request) {
	me := s.viewMeFor(r.Context(), currentUser(r), loginHash(r))
	if s.oidc != nil {
		ids, err := s.store.IdentitiesOf(r.Context(), me.ID)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		// (The provider configured now: a binding to one used before is none of its.)
		for _, i := range ids {
			if i.Issuer == s.oidc.Issuer() {
				me.SSO = append(me.SSO, i)
			}
		}
	}
	writeJSON(w, http.StatusOK, me)
}

func (s *Server) apiUpdateMe(w http.ResponseWriter, r *http.Request) {
	var b struct {
		DisplayName string `json:"display_name"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	name := strings.TrimSpace(b.DisplayName)
	if len([]rune(name)) > 64 {
		writeError(w, http.StatusBadRequest, "display_name_too_long", "display name is too long")
		return
	}
	u := currentUser(r)
	if err := s.store.SetDisplayName(r.Context(), u.ID, name); err != nil {
		s.internalError(w, r, err)
		return
	}
	u.DisplayName = name
	writeJSON(w, http.StatusOK, viewMe(u))
}

func (s *Server) apiChangePassword(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Current string `json:"current"`
		Next    string `json:"next"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	u := currentUser(r)
	keep := loginHash(r)
	if err := s.auth.ChangePassword(r.Context(), u, b.Current, b.Next, keep); err != nil {
		if errors.Is(err, auth.ErrInvalidLogin) {
			writeError(w, http.StatusUnprocessableEntity, "wrong_password", "current password is wrong")
			return
		}
		if errors.Is(err, auth.ErrNoPassword) {
			writeError(w, http.StatusConflict, "no_password", "this account has no password; an administrator can set one")
			return
		}
		s.writeAccountError(w, r, err)
		return
	}
	// Other browsers are signed out; their sockets and pending connects go with them.
	s.closeOtherLogins(u.ID, keep)
	s.audit(r, "password.change", u.Username, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// Settings are one JSON object of fields plus "_ws": for each writer (one
// page load of the app) heard from recently, the highest request number it
// sent for each field. A later arrival wins, which is all settings need,
// except that a writer's own older request never undoes its newer one (a
// keepalive sent while the page closed may overtake a normal save), also
// when other writers set the field in between. No client clock is involved.
// Every request also names the account it was made for, so a tab that
// missed a sign-in elsewhere cannot write into the new account.

const (
	settingsWriters = "_ws"
	// Writers remembered per account, the least recently heard from going
	// first; a request from a writer forgotten since is taken as new.
	maxSettingWriters = 16
)

// settingRules lists the known settings and checks their values.
var settingRules = map[string]func(json.RawMessage) bool{
	"theme":               oneOf("system", "light", "dark"),
	"termTheme":           matches(regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)),
	"termThemeDark":       matches(regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)),
	"termThemeLight":      matches(regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)),
	"fontSize":            intRange(9, 28),
	"fontSizePhone":       intRange(9, 28),
	"fontSizeTablet":      intRange(9, 28),
	"keybar":              isBool,
	"keybarPhone":         isBool,
	"keybarTablet":        isBool,
	"optionIsMeta":        isBool,
	"webgl":               isBool,
	"remoteClipboard":     oneOf("off", "ask", "allow"),
	"tapKeyboard":         isBool,
	"composerEnter":       oneOf("send", "newline"),
	"subagentPermHold":    intOneOf(0, 15, 30, 60, 120, 300, 600),
	"customKeys":          customKeys,
	"keyLayout":           keyLayout,
	"pinnedAgents":        pinnedAgents,
	"sidebarGroup":        oneOf("status", "project", "session"),
	"sidebarSort":         oneOf("recent", "smart", "name"),
	"sidebarView":         oneOf("inbox", "tree"),
	"defaultHome":         oneOf("agents", "hosts"),
	"pinFixedOrder":       isBool,
	"sidebarNestChildren": isBool,
	"webhook":             webhookURL,
	"notifyNeeds":         isBool,
	"notifyFailed":        isBool,
	"notifyDone":          isBool,
	"notifyDoneSound":     isBool,
	"notifySubagents":     oneOf("needs", "all", "off"),
	"notifySubagentDelay": intOneOf(0, 30, 60, 120),
	"notifyBells":         isBool,
	"notifyTitleOnly":     isBool,
	"chime":               oneOf("off", "done", "all"),
	"chimeTone":           oneOf("bell", "soft", "ping"),
	"chimeBells":          isBool,
	// Who has the keys with a terminal focused: it (Corral's own shortcuts let go) or Corral.
	"keysFirst":           oneOf("terminal", "corral"),
	"confirmLeave":        isBool,
	"corraldHints":        isBool,
	"installHints":        oneOf("ask", "never"),
	"onboardingDismissed": isBool,
	"lang":                oneOf("zh-CN", "en"),
}

// validSetting is true for a known setting with a valid value. null is no
// value (JSON decoding would take it as the zero value).
func validSetting(k string, v json.RawMessage) bool {
	rule, ok := settingRules[k]
	return ok && strings.TrimSpace(string(v)) != "null" && rule(v)
}

func oneOf(vals ...string) func(json.RawMessage) bool {
	return func(raw json.RawMessage) bool {
		var v string
		return json.Unmarshal(raw, &v) == nil && slices.Contains(vals, v)
	}
}

func matches(re *regexp.Regexp) func(json.RawMessage) bool {
	return func(raw json.RawMessage) bool {
		var v string
		return json.Unmarshal(raw, &v) == nil && re.MatchString(v)
	}
}

func intRange(lo, hi int) func(json.RawMessage) bool {
	return func(raw json.RawMessage) bool {
		var v int
		return json.Unmarshal(raw, &v) == nil && v >= lo && v <= hi && strings.TrimSpace(string(raw)) == strconv.Itoa(v)
	}
}

func intOneOf(vals ...int) func(json.RawMessage) bool {
	return func(raw json.RawMessage) bool {
		var v int
		return json.Unmarshal(raw, &v) == nil && slices.Contains(vals, v) && strings.TrimSpace(string(raw)) == strconv.Itoa(v)
	}
}

// webhookURL is empty (off) or an http(s) URL without spaces or control
// characters; whether webhooks are enabled and the prefix is allowed is
// checked in apiPatchSettings and when sending.
func webhookURL(raw json.RawMessage) bool {
	var v string
	if json.Unmarshal(raw, &v) != nil || len(v) > 2048 {
		return false
	}
	if v == "" {
		return true
	}
	if strings.ContainsAny(v, " \t\r\n") || strings.ContainsFunc(v, unicode.IsControl) {
		return false
	}
	u, err := url.Parse(v)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil && u.Opaque == ""
}

// customKeys are the user's own keys on the key bar: at most maxCustomKeys
// of {label, keys}, a short label and a sequence (checked in the browser,
// bounded here), neither with control characters.
const maxCustomKeys = 24

func customKeys(raw json.RawMessage) bool {
	if len(raw) > 64<<10 { // (stored escaped, & as \u0026: room for the longest valid list)
		return false
	}
	var v []struct {
		Label string `json:"label"`
		Keys  string `json:"keys"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil || v == nil || len(v) > maxCustomKeys {
		return false
	}
	text := func(s string, max int) bool {
		n := utf8.RuneCountInString(s)
		return n >= 1 && n <= max && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl) && !blank(s)
	}
	for _, k := range v {
		if !text(k.Label, 12) || !text(k.Keys, 200) {
			return false
		}
	}
	return true
}

// maxPinned: how many agents may be pinned at the top of the agents page.
const maxPinned = 20

// pinnedAgents are the agents pinned at the top of the agents page, in the
// order they were pinned: each by its key (web/src/terminal/sessionName.ts
// agentKey: host, herdr session, pane), none twice.
func pinnedAgents(raw json.RawMessage) bool {
	if len(raw) > 16<<10 {
		return false
	}
	var v []string
	if json.Unmarshal(raw, &v) != nil || v == nil || len(v) > maxPinned {
		return false
	}
	seen := map[string]bool{}
	for _, k := range v {
		if len(k) < 1 || len(k) > 200 || !utf8.ValidString(k) || strings.ContainsFunc(k, unicode.IsControl) || seen[k] {
			return false
		}
		seen[k] = true
	}
	return true
}

// keyLayout is the key bar's layout (web/src/terminal/layout.ts): keys pinned
// on the left and the scrolling row, each a built-in key (once at most) or
// the user's own {label, keys}, either with an optional long-press sequence
// ("" for none).
const (
	maxPinnedKeys = 6
	maxRowKeys    = 48
	maxKeyLayout  = 48 << 10 // bytes, as stored (escaped)
)

var builtinKeys = map[string]bool{
	"esc": true, "tab": true, "ctrl": true, "alt": true, "fn": true, "panel": true,
	"up": true, "down": true, "left": true, "right": true, "newline": true, "enter": true,
	"home": true, "end": true, "pgup": true, "pgdn": true, "del": true,
	"sym:|": true, "sym:/": true, "sym:~": true, "sym:-": true, "sym:`": true, "sym:\\": true,
	"sym:_": true, "sym::": true, "sym:*": true, "sym:&": true, "sym:$": true,
}

func keyLayout(raw json.RawMessage) bool {
	// (All settings together stay under the 64 KiB a request may carry.)
	if len(raw) > maxKeyLayout {
		return false
	}
	// Field names exactly as written, strings only: decoding into a struct
	// would take "K" for "k" and null for absent, which the browser does not.
	var v map[string][]map[string]json.RawMessage
	if json.Unmarshal(raw, &v) != nil || len(v) != 2 || v["pinned"] == nil || v["row"] == nil || len(v["pinned"]) > maxPinnedKeys || len(v["row"]) > maxRowKeys {
		return false
	}
	text := func(s string, max int, empty bool) bool {
		n := utf8.RuneCountInString(s)
		return n <= max && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl) && (empty || !blank(s))
	}
	seen := map[string]bool{}
	custom := 0
	for _, k := range append(v["pinned"], v["row"]...) {
		f := map[string]string{}
		for name, val := range k {
			var str string
			if (name != "k" && name != "label" && name != "keys" && name != "long") || json.Unmarshal(val, &str) != nil || strings.TrimSpace(string(val)) == "null" {
				return false
			}
			f[name] = str
		}
		if long, ok := f["long"]; ok && !text(long, 200, true) {
			return false
		}
		id, isBuiltin := f["k"]
		_, hasLabel := f["label"]
		_, hasKeys := f["keys"]
		switch {
		case isBuiltin:
			if hasLabel || hasKeys || !builtinKeys[id] || seen[id] {
				return false
			}
			seen[id] = true
		case hasLabel && hasKeys:
			if custom++; custom > maxCustomKeys || !text(f["label"], 12, false) || !text(f["keys"], 200, false) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// blank is true for text of white space only, as the browser's trim() sees
// it (which also takes U+FEFF for space).
func blank(s string) bool {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' }) == ""
}

func isBool(raw json.RawMessage) bool {
	var v bool
	return json.Unmarshal(raw, &v) == nil
}

// settingWriter is one writer's entry in settingsWriters.
type settingWriter struct {
	ID  string           `json:"id"`
	Seq map[string]int64 `json:"seq"` // per field, the highest request number it sent
}

var writerIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

// normalizeStoredSetting validates a stored setting value from user_settings.data
// and migrates legacy formats on read. For remoteClipboard, older versions stored a
// boolean only when the user explicitly changed it (the server only persists changed
// fields), so stored true maps to "allow" and stored false maps to "off".
func normalizeStoredSetting(k string, v json.RawMessage) (json.RawMessage, bool) {
	if k == "remoteClipboard" {
		if validSetting(k, v) {
			return v, true
		}
		var legacy bool
		if json.Unmarshal(v, &legacy) == nil {
			if legacy {
				return json.RawMessage(`"allow"`), true
			}
			return json.RawMessage(`"off"`), true
		}
		return nil, false
	}
	if validSetting(k, v) {
		return v, true
	}
	return nil, false
}

func (s *Server) apiGetSettings(w http.ResponseWriter, r *http.Request) {
	data, err := s.store.UserSettings(r.Context(), currentUser(r).ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(data), &obj) != nil || obj == nil {
		obj = map[string]json.RawMessage{}
	}
	webhooksOn := s.notifier != nil && s.notifier.WebhooksEnabled()
	out := map[string]json.RawMessage{}
	for k, v := range obj {
		if k == "webhook" {
			continue // never echo plaintext webhook URLs; handled masked below
		}
		if normalized, ok := normalizeStoredSetting(k, v); ok { // stored before validation existed: skip what no longer passes
			out[k] = normalized
		}
	}
	if webhooksOn {
		if configured, _, masked := s.webhookStatusSummary(r.Context(), currentUser(r).ID); configured && masked != "" {
			if rawMasked, merr := json.Marshal(masked); merr == nil {
				out["webhook"] = rawMasked
			}
		} else {
			out["webhook"] = json.RawMessage(`""`)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiPatchSettings(w http.ResponseWriter, r *http.Request) {
	var b struct {
		User   int64                      `json:"user"`
		Writer string                     `json:"writer"`
		Seq    int64                      `json:"seq"`
		Set    map[string]json.RawMessage `json:"set"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if b.User != currentUser(r).ID {
		writeError(w, http.StatusConflict, "user_mismatch", "these settings were made for another account")
		return
	}
	if !writerIDRE.MatchString(b.Writer) || b.Seq <= 0 || len(b.Set) == 0 || len(b.Set) > len(settingRules) {
		writeError(w, http.StatusBadRequest, "bad_request", "send a writer id, a positive seq and the changed settings")
		return
	}
	for k, v := range b.Set {
		if !validSetting(k, v) {
			writeError(w, http.StatusBadRequest, "bad_setting", "unknown setting or invalid value: "+k)
			return
		}
		if k == "webhook" {
			if s.notifier == nil || !s.notifier.WebhooksEnabled() {
				writeError(w, http.StatusForbidden, "webhooks_disabled", "webhooks are not enabled by the administrator")
				return
			}
			var rawURL string
			_ = json.Unmarshal(v, &rawURL)
			if rawURL != "" && s.notifier.CheckWebhook(rawURL) != nil {
				writeError(w, http.StatusUnprocessableEntity, "webhook_not_allowed", "webhook URL is not allowed by the administrator")
				return
			}
		}
	}
	uid := currentUser(r).ID
	var preparedWebhook *store.WebhookTxAction
	if rawWh, hasWh := b.Set["webhook"]; hasWh {
		var rawURL string
		_ = json.Unmarshal(rawWh, &rawURL)
		rawURL = strings.TrimSpace(rawURL)
		if rawURL == "" {
			preparedWebhook = &store.WebhookTxAction{Delete: true}
		} else {
			sealed, serr := s.sealWebhookSecrets(uid, notify.WebhookSecrets{URL: rawURL})
			if serr != nil {
				s.internalError(w, r, serr)
				return
			}
			preparedWebhook = &store.WebhookTxAction{
				Save: &store.WebhookConfig{
					UserID:              uid,
					Channel:             notify.ChannelGeneric,
					DisplayURL:          notify.MaskWebhookURL(notify.ChannelGeneric, rawURL, ""),
					EndpointFingerprint: s.webhookEndpointFingerprint(notify.ChannelGeneric, rawURL, ""),
					HasSecret:           false,
					Ciphertext:          sealed.Ciphertext,
					WrappedKey:          sealed.WrappedKey,
					KeyID:               sealed.KeyID,
				},
			}
		}
	}
	var accepted, superseded []string
	err := s.store.MergeUserSettingsWithHintMaxAndWebhook(r.Context(), uid, func(old string, maxHintTS int64) (string, *store.WebhookTxAction, error) {
		accepted, superseded = nil, nil
		var whAction *store.WebhookTxAction
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(old), &obj) != nil || obj == nil {
			obj = map[string]json.RawMessage{}
		}
		wasHintsDisabled := false
		if rawPrev, ok := obj["corraldHints"]; ok {
			var prevOn bool
			if json.Unmarshal(rawPrev, &prevOn) == nil && !prevOn {
				wasHintsDisabled = true
			}
		}
		var writers []settingWriter // least recently heard from first
		if raw, ok := obj[settingsWriters]; ok {
			_ = json.Unmarshal(raw, &writers)
		}
		delete(obj, "_ts") // bookkeeping of earlier formats
		// The previous format kept only the last writer of each field: carry
		// those numbers over, so a late request from that writer still loses.
		if raw, ok := obj["_w"]; ok {
			var last map[string]struct {
				ID  string `json:"id"`
				Seq int64  `json:"seq"`
			}
			_ = json.Unmarshal(raw, &last)
			for k, lw := range last {
				i := slices.IndexFunc(writers, func(w settingWriter) bool { return w.ID == lw.ID })
				if i < 0 {
					writers = append(writers, settingWriter{ID: lw.ID, Seq: map[string]int64{}})
					i = len(writers) - 1
				}
				if writers[i].Seq == nil {
					writers[i].Seq = map[string]int64{}
				}
				writers[i].Seq[k] = max(writers[i].Seq[k], lw.Seq)
			}
			delete(obj, "_w")
		}
		// This writer moves to the end (heard from last), with its record.
		me := settingWriter{ID: b.Writer, Seq: map[string]int64{}}
		if i := slices.IndexFunc(writers, func(w settingWriter) bool { return w.ID == b.Writer }); i >= 0 {
			if writers[i].Seq != nil {
				me.Seq = writers[i].Seq
			}
			writers = slices.Delete(writers, i, i+1)
		}
		for k, v := range b.Set {
			if me.Seq[k] >= b.Seq {
				superseded = append(superseded, k) // this writer already sent something newer
				continue
			}
			if k == "webhook" {
				// Webhook credentials are vault-sealed in user_webhook_config in the same transaction;
				// never retain plaintext webhook URLs in user_settings.data.
				delete(obj, k)
				me.Seq[k] = b.Seq
				accepted = append(accepted, k)
				whAction = preparedWebhook
				continue
			}
			obj[k], me.Seq[k] = v, b.Seq
			accepted = append(accepted, k)
			if k == "corraldHints" && wasHintsDisabled {
				var on bool
				if json.Unmarshal(v, &on) == nil && on {
					var prevReset int64
					if rawReset, ok := obj[store.CorraldHintsResetKey]; ok {
						_ = json.Unmarshal(rawReset, &prevReset)
					}
					nextReset := s.corraldHints.clock().UnixMilli()
					if nextReset <= prevReset {
						nextReset = prevReset + 1
					}
					if nextReset <= maxHintTS {
						nextReset = maxHintTS + 1
					}
					rawNext, _ := json.Marshal(nextReset)
					obj[store.CorraldHintsResetKey] = rawNext
				}
			}
		}
		writers = append(writers, me)
		if n := len(writers) - maxSettingWriters; n > 0 {
			writers = writers[n:]
		}
		rawW, _ := json.Marshal(writers)
		obj[settingsWriters] = rawW
		out, err := json.Marshal(obj)
		if err != nil {
			return "", nil, err
		}
		if len(out) > 64<<10 {
			return "", nil, errSettingsTooLarge
		}
		return string(out), whAction, nil
	})
	if errors.Is(err, errSettingsTooLarge) {
		writeError(w, http.StatusBadRequest, "bad_request", "settings must stay under 64 KiB")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.invalidateNotifyPrefs(uid)
	if slices.Contains(accepted, "webhook") || slices.Contains(accepted, "notifyNeeds") {
		s.reconcileCorraldWatchForUser(uid)
	}
	sort.Strings(accepted)
	sort.Strings(superseded)
	writeJSON(w, http.StatusOK, map[string]any{"accepted": accepted, "superseded": superseded})
}

var errSettingsTooLarge = errors.New("settings too large")

func (s *Server) apiInviteInfo(w http.ResponseWriter, r *http.Request) {
	inv, err := s.auth.InviteInfo(r.Context(), r.PathValue("token"))
	if err != nil {
		writeError(w, http.StatusNotFound, "bad_invite", "this invite link is invalid, used, revoked or expired")
		return
	}
	if !s.auth.RoleMayUsePassword(inv.Role) {
		writeError(w, http.StatusForbidden, "local_login_off", "signing in with a password is turned off for this role; sign in with single sign-on instead")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"role": inv.Role, "expires_at": inv.ExpiresAt})
}

func (s *Server) apiInviteRedeem(w http.ResponseWriter, r *http.Request) {
	if !s.auth.AllowAttempt(s.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, try again later")
		return
	}
	var b credentialsBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	u, err := s.auth.RedeemInvite(r.Context(), r.PathValue("token"), strings.TrimSpace(b.Username), strings.TrimSpace(b.DisplayName), b.Password)
	if err != nil {
		s.writeAccountError(w, r, err)
		return
	}
	s.auditAs(r, u, "invite.redeem", u.Username, map[string]any{"role": u.Role})
	s.signIn(w, r, u)
}

func (s *Server) writeAccountError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, auth.ErrBadUsername):
		writeError(w, http.StatusUnprocessableEntity, "bad_username", err.Error())
	case errors.Is(err, auth.ErrWeakPassword):
		writeError(w, http.StatusUnprocessableEntity, "weak_password", err.Error())
	case errors.Is(err, store.ErrUsernameTaken):
		writeError(w, http.StatusConflict, "username_taken", "this username is already in use")
	case errors.Is(err, auth.ErrBadInvite):
		writeError(w, http.StatusNotFound, "bad_invite", err.Error())
	case errors.Is(err, auth.ErrBadSetupToken):
		writeError(w, http.StatusForbidden, "bad_setup_token", "the setup link is wrong; copy it again from the server log")
	case errors.Is(err, auth.ErrSetupDone):
		writeError(w, http.StatusConflict, "setup_done", "setup is already complete")
	case errors.Is(err, auth.ErrBusy):
		writeError(w, http.StatusServiceUnavailable, "busy", "the server is busy, try again in a moment")
	case errors.Is(err, auth.ErrSamePassword):
		writeError(w, http.StatusUnprocessableEntity, "same_password", err.Error())
	case errors.Is(err, auth.ErrBadRole):
		writeError(w, http.StatusBadRequest, "invalid_field", err.Error())
	case errors.Is(err, auth.ErrLocalLoginOff):
		writeError(w, http.StatusForbidden, "local_login_off", "signing in with a password is turned off for this role; sign in with single sign-on instead")
	default:
		s.internalError(w, r, err)
	}
}

// Admin --------------------------------------------------------------------

type adminUserView struct {
	*store.User
	Sessions    int                   `json:"open_sessions"`
	LastSeen    int64                 `json:"last_seen_at,omitempty"` // (its sign-ins kept: when one was last used)
	HasPassword bool                  `json:"has_password"`
	SSO         []*store.OIDCIdentity `json:"sso,omitempty"`
}

func (s *Server) apiAdminListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	ids := map[int64][]*store.OIDCIdentity{}
	if all, err := s.store.AllIdentities(r.Context()); err == nil && s.oidc != nil {
		for _, i := range all {
			if i.Issuer == s.oidc.Issuer() {
				ids[i.UserID] = append(ids[i.UserID], i)
			}
		}
	}
	seen, _ := s.store.LastSeenByUser(r.Context()) // (not known: not said)
	out := make([]adminUserView, 0, len(users))
	for _, u := range users {
		n := 0
		for _, info := range s.terms.List(u.ID) {
			if term.IsActiveState(info.State) {
				n++
			}
		}
		out = append(out, adminUserView{User: u, Sessions: n, LastSeen: seen[u.ID], HasPassword: u.HasPassword(), SSO: ids[u.ID]})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiAdminUpdateUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such user")
		return
	}
	var b struct {
		Role     *string `json:"role"`
		Disabled *bool   `json:"disabled"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	target, err := s.store.UserByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such user")
		return
	}
	if b.Role != nil && *b.Role != store.RoleAdmin && *b.Role != store.RoleMember {
		writeError(w, http.StatusBadRequest, "invalid", "unknown role")
		return
	}
	if b.Role == nil && b.Disabled == nil {
		writeJSON(w, http.StatusOK, target)
		return
	}
	// One transaction: the change is refused if it would leave no active administrator.
	if err := s.store.UpdateUserGuarded(r.Context(), id, b.Role, b.Disabled); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "no such user")
			return
		}
		if errors.Is(err, store.ErrLastAdmin) {
			writeError(w, http.StatusConflict, "last_admin", "at least one active administrator must remain")
			return
		}
		s.internalError(w, r, err)
		return
	}
	if b.Role != nil {
		s.audit(r, "user.role", target.Username, map[string]any{"role": *b.Role})
		if (b.Disabled == nil || !*b.Disabled) && !s.auth.RoleMayUsePassword(*b.Role) {
			if ended, derr := s.store.DeleteUserPasswordLogins(context.WithoutCancel(r.Context()), id); derr == nil {
				for _, h := range ended {
					s.closeSockets(id, h)
				}
			}
		}
	}
	if b.Disabled != nil {
		if *b.Disabled {
			// Logins were removed in the same transaction; now close what is open and run disable cleanup.
			s.auth.DisableUserConnections(id)
			s.audit(r, "user.disable", target.Username, nil)
		} else {
			s.audit(r, "user.enable", target.Username, nil)
		}
	}
	target, _ = s.store.UserByID(r.Context(), id)
	writeJSON(w, http.StatusOK, target)
}

func (s *Server) apiAdminResetPassword(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such user")
		return
	}
	var b struct {
		Password string `json:"password"`
		// Whether the user must choose their own at the next sign-in; absent: yes.
		MustChange *bool `json:"must_change"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	target, err := s.store.UserByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such user")
		return
	}
	mustChange := b.MustChange == nil || *b.MustChange
	if err := s.auth.ResetPassword(r.Context(), id, b.Password, mustChange); err != nil {
		s.writeAccountError(w, r, err)
		return
	}
	s.audit(r, "user.password_reset", target.Username, map[string]any{"must_change": mustChange})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// POST /api/admin/users: an account made by an administrator, with a first
// password the user replaces at the first sign-in (unless must_change is false).
func (s *Server) apiAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
		Role        string `json:"role"`
		MustChange  *bool  `json:"must_change"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	name := strings.TrimSpace(b.DisplayName)
	if len([]rune(name)) > 64 {
		writeError(w, http.StatusBadRequest, "display_name_too_long", "display name is too long")
		return
	}
	mustChange := b.MustChange == nil || *b.MustChange
	u, err := s.auth.CreateUser(r.Context(), strings.TrimSpace(b.Username), name, b.Password, b.Role, mustChange)
	if err != nil {
		s.writeAccountError(w, r, err)
		return
	}
	s.audit(r, "user.create", u.Username, map[string]any{"role": u.Role, "must_change": mustChange})
	writeJSON(w, http.StatusCreated, adminUserView{User: u})
}

func (s *Server) apiAdminCreateInvite(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Role     string `json:"role"`
		Note     string `json:"note"`
		TTLHours int    `json:"ttl_hours"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if b.TTLHours <= 0 || b.TTLHours > 24*30 {
		b.TTLHours = 72
	}
	note := truncate(strings.TrimSpace(b.Note), 120)
	id, tok, exp, err := s.auth.CreateInvite(r.Context(), currentUser(r), b.Role, note, time.Duration(b.TTLHours)*time.Hour)
	if err != nil {
		if errors.Is(err, auth.ErrLocalLoginOff) {
			writeError(w, http.StatusForbidden, "local_login_off", "signing in with a password is turned off for this role; sign in with single sign-on instead")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	s.audit(r, "invite.create", b.Role, map[string]any{"invite": id, "note": note, "expires_at": exp})
	writeJSON(w, http.StatusOK, map[string]any{
		"id": id,
		// (By the way it was asked from: one made from outside opens from outside.)
		"url":        s.originOf(r) + "/invite/" + tok,
		"expires_at": exp,
	})
}

// signInAs: of a sign-in that failed, the name as sign-in looks it up
// (TrimSpace, any case), for the audit list to find under that user: what
// was typed stays the entry's target as it was.
func signInAs(name string) map[string]any {
	// (Cases folded as the database's NOCASE does: A–Z only — a Kelvin sign
	// is no k there, and is not here — review 3374eba.)
	return map[string]any{"as": strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, truncate(strings.TrimSpace(name), 64))}
}

// The kinds an audit list can be narrowed to, by the first part of an
// action ("login" of "login.failed"). Anything else is "other".
var auditKinds = map[string][]string{
	"account":  {"auth", "login", "logout", "password", "totp", "user", "admin", "invite", "setup", "push", "subscription"},
	"hosts":    {"host", "hostkey", "credential", "corrald"},
	"sessions": {"session", "recording", "file", "forward", "code"},
	"agents":   {"convo", "agents", "herdr"},
	"settings": {"settings"},
}

func (s *Server) parseAuditQuery(r *http.Request, allowBefore bool) (store.AuditQuery, bool) {
	q := store.AuditQuery{Limit: 100}
	if allowBefore {
		if v := r.URL.Query().Get("before"); v != "" {
			if n, err := parseInt(v); err == nil {
				q.BeforeID = n
			}
		}
	}
	if v := r.URL.Query().Get("user"); v != "" {
		if n, err := parseInt(v); err == nil {
			q.UserID = &n
			// (Their name too: a failed sign-in as them has no id — it is shown with theirs.)
			if u, err := s.store.UserByID(r.Context(), n); err == nil {
				q.SignInAs = u.Username
				q.SignInSince = u.CreatedAt
			}
		}
	}
	// A kind of action (pages-1105 3.2): by its first part. "other" is all no
	// kind takes in, so an action added later is never left out of every list.
	switch k := r.URL.Query().Get("kind"); k {
	case "":
	case "other":
		for _, heads := range auditKinds {
			q.NotHeads = append(q.NotHeads, heads...)
		}
	default:
		heads, ok := auditKinds[k]
		if !ok {
			return q, false
		}
		q.Heads = heads
	}
	for k, p := range map[string]*int64{"from": &q.From, "to": &q.To} {
		if v := r.URL.Query().Get(k); v != "" {
			if n, err := parseInt(v); err == nil && n > 0 {
				*p = n
			}
		}
	}
	return q, true
}

func (s *Server) apiAdminAudit(w http.ResponseWriter, r *http.Request) {
	q, ok := s.parseAuditQuery(r, true)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid", "unknown kind")
		return
	}
	entries, err := s.store.ListAudit(r.Context(), q)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
