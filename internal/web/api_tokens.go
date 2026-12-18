package web

import (
	"context"
	"crypto/rand"
	"errors"
	"hash/fnv"
	"math"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/store"
)

const (
	personalTokenPrefix              = "crl_"
	personalTokenRawBytes            = 32
	personalTokenPrefixLen           = 8
	personalTokenMaxNameLen          = 64
	personalTokenTouchWindow         = time.Minute
	personalTokenRateLimit           = 120
	personalTokenRateWindow          = time.Minute
	personalTokenRateAuditWindow     = time.Minute
	personalTokenInactiveAuditWindow = time.Minute
	personalTokenUnauthLogWindow     = time.Minute
	personalTokenTableMaxEntries     = 10000
	personalTokenTableShards         = 16
	base62Alphabet                   = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

var (
	base62Radix = big.NewInt(62)
	// ceil(256 / log2(62)) = 43 characters represent 32 random bytes losslessly.
	base62EncodedLen = 43
)

func generatePersonalAccessToken() (raw, hash, prefix string, err error) {
	buf := make([]byte, personalTokenRawBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", err
	}
	n := new(big.Int).SetBytes(buf)
	out := make([]byte, base62EncodedLen)
	rem := new(big.Int)
	for i := base62EncodedLen - 1; i >= 0; i-- {
		n.QuoRem(n, base62Radix, rem)
		out[i] = base62Alphabet[rem.Int64()]
	}
	raw = personalTokenPrefix + string(out)
	hash = auth.HashToken(raw)
	prefix = raw[:personalTokenPrefixLen]
	return raw, hash, prefix, nil
}

func computeShardCaps(maxEntries int) []int {
	if maxEntries <= 0 {
		maxEntries = personalTokenTableMaxEntries
	}
	numShards := personalTokenTableShards
	if maxEntries < numShards {
		numShards = 1
	}
	caps := make([]int, numShards)
	base := maxEntries / numShards
	rem := maxEntries % numShards
	for i := range caps {
		caps[i] = base
		if i < rem {
			caps[i]++
		}
	}
	return caps
}

type tokenTouchShard struct {
	mu         sync.Mutex
	maxEntries int
	last       map[int64]time.Time
}

// tokenTouchTracker throttles last_used_at updates to at most once per minute
// per token, with a sharded hard cap on tracked entries.
type tokenTouchTracker struct {
	shards []tokenTouchShard
}

func newTokenTouchTracker() *tokenTouchTracker {
	return newTokenTouchTrackerWithCap(personalTokenTableMaxEntries)
}

func newTokenTouchTrackerWithCap(maxEntries int) *tokenTouchTracker {
	caps := computeShardCaps(maxEntries)
	shards := make([]tokenTouchShard, len(caps))
	for i, c := range caps {
		shards[i] = tokenTouchShard{
			maxEntries: c,
			last:       make(map[int64]time.Time),
		}
	}
	return &tokenTouchTracker{shards: shards}
}

// shouldTouch reports (touch, saturated). If the shard is at its hard cap even
// after purging expired entries, new tokens are not inserted and saturated=true
// is returned so the caller can respond with 429 rather than growing memory.
func (t *tokenTouchTracker) shouldTouch(id int64, now time.Time) (bool, bool) {
	if t == nil || len(t.shards) == 0 {
		return true, false
	}
	sh := &t.shards[uint64(id)%uint64(len(t.shards))]
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if prev, ok := sh.last[id]; ok {
		if now.Sub(prev) < personalTokenTouchWindow {
			return false, false
		}
		sh.last[id] = now
		return true, false
	}
	if len(sh.last) >= sh.maxEntries {
		cutoff := now.Add(-personalTokenTouchWindow)
		for k, v := range sh.last {
			if !v.After(cutoff) {
				delete(sh.last, k)
			}
		}
		if len(sh.last) >= sh.maxEntries {
			return false, true
		}
	}
	sh.last[id] = now
	return true, false
}

func (t *tokenTouchTracker) size() int {
	if t == nil {
		return 0
	}
	total := 0
	for i := range t.shards {
		t.shards[i].mu.Lock()
		total += len(t.shards[i].last)
		t.shards[i].mu.Unlock()
	}
	return total
}

type tokenRateShard struct {
	mu         sync.Mutex
	maxEntries int
	entries    map[int64][]time.Time
}

// tokenRateLimiter enforces a per-token sliding-window rate limit (120 req/min)
// with a sharded hard cap on tracked tokens.
type tokenRateLimiter struct {
	limit  int
	window time.Duration
	shards []tokenRateShard
}

func newTokenRateLimiter(limit int, window time.Duration) *tokenRateLimiter {
	return newTokenRateLimiterWithCap(limit, window, personalTokenTableMaxEntries)
}

func newTokenRateLimiterWithCap(limit int, window time.Duration, maxEntries int) *tokenRateLimiter {
	caps := computeShardCaps(maxEntries)
	shards := make([]tokenRateShard, len(caps))
	for i, c := range caps {
		shards[i] = tokenRateShard{
			maxEntries: c,
			entries:    make(map[int64][]time.Time),
		}
	}
	return &tokenRateLimiter{
		limit:  limit,
		window: window,
		shards: shards,
	}
}

func (l *tokenRateLimiter) allow(id int64, now time.Time) (bool, time.Duration) {
	if l == nil || len(l.shards) == 0 {
		return true, 0
	}
	sh := &l.shards[uint64(id)%uint64(len(l.shards))]
	sh.mu.Lock()
	defer sh.mu.Unlock()

	cutoff := now.Add(-l.window)
	ts, exists := sh.entries[id]
	if !exists && len(sh.entries) >= sh.maxEntries {
		for k, list := range sh.entries {
			if len(list) == 0 || !list[len(list)-1].After(cutoff) {
				delete(sh.entries, k)
			}
		}
		if len(sh.entries) >= sh.maxEntries {
			return false, time.Second
		}
	}
	// Drop timestamps outside the sliding window.
	keep := 0
	for keep < len(ts) && !ts[keep].After(cutoff) {
		keep++
	}
	if keep > 0 {
		ts = append([]time.Time(nil), ts[keep:]...)
	}
	if len(ts) >= l.limit {
		sh.entries[id] = ts
		retry := ts[0].Add(l.window).Sub(now)
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}
	ts = append(ts, now)
	sh.entries[id] = ts
	return true, 0
}

func (l *tokenRateLimiter) size() int {
	if l == nil {
		return 0
	}
	total := 0
	for i := range l.shards {
		l.shards[i].mu.Lock()
		total += len(l.shards[i].entries)
		l.shards[i].mu.Unlock()
	}
	return total
}

// tokenWindowThrottle limits an event per token ID to at most once per window,
// bounded by a sharded hard cap.
type tokenWindowThrottle struct {
	window time.Duration
	shards []tokenTouchShard
}

func newTokenWindowThrottle(window time.Duration, maxEntries int) *tokenWindowThrottle {
	caps := computeShardCaps(maxEntries)
	shards := make([]tokenTouchShard, len(caps))
	for i, c := range caps {
		shards[i] = tokenTouchShard{
			maxEntries: c,
			last:       make(map[int64]time.Time),
		}
	}
	return &tokenWindowThrottle{window: window, shards: shards}
}

func (t *tokenWindowThrottle) allow(id int64, now time.Time) bool {
	if t == nil || len(t.shards) == 0 {
		return true
	}
	sh := &t.shards[uint64(id)%uint64(len(t.shards))]
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if prev, ok := sh.last[id]; ok {
		if now.Sub(prev) < t.window {
			return false
		}
		sh.last[id] = now
		return true
	}
	if len(sh.last) >= sh.maxEntries {
		cutoff := now.Add(-t.window)
		for k, v := range sh.last {
			if !v.After(cutoff) {
				delete(sh.last, k)
			}
		}
		if len(sh.last) >= sh.maxEntries {
			return false
		}
	}
	sh.last[id] = now
	return true
}

type ipWindowShard struct {
	mu         sync.Mutex
	maxEntries int
	last       map[string]time.Time
}

// ipWindowThrottle limits an event per client IP to at most once per window,
// bounded by a sharded hard cap.
type ipWindowThrottle struct {
	window time.Duration
	shards []ipWindowShard
}

func newIPWindowThrottle(window time.Duration, maxEntries int) *ipWindowThrottle {
	caps := computeShardCaps(maxEntries)
	shards := make([]ipWindowShard, len(caps))
	for i, c := range caps {
		shards[i] = ipWindowShard{
			maxEntries: c,
			last:       make(map[string]time.Time),
		}
	}
	return &ipWindowThrottle{window: window, shards: shards}
}

func (t *ipWindowThrottle) allow(ip string, now time.Time) bool {
	if t == nil || len(t.shards) == 0 {
		return true
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(ip))
	sh := &t.shards[h.Sum64()%uint64(len(t.shards))]
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if prev, ok := sh.last[ip]; ok {
		if now.Sub(prev) < t.window {
			return false
		}
		sh.last[ip] = now
		return true
	}
	if len(sh.last) >= sh.maxEntries {
		cutoff := now.Add(-t.window)
		for k, v := range sh.last {
			if !v.After(cutoff) {
				delete(sh.last, k)
			}
		}
		if len(sh.last) >= sh.maxEntries {
			return false
		}
	}
	sh.last[ip] = now
	return true
}

func v1AuditRoute(r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	p := r.URL.Path
	if len(p) > 64 {
		p = p[:64]
	}
	return p
}

func (s *Server) logV1Unauthorized(r *http.Request, reason string) {
	if s.log == nil {
		return
	}
	ip := s.clientIP(r)
	if s.tokenUnauthLog != nil && !s.tokenUnauthLog.allow(ip, s.tokenNow()) {
		return
	}
	s.log.Warn("api v1 unauthorized", "ip", ip, "method", r.Method, "route", v1AuditRoute(r), "reason", reason)
}

func (s *Server) auditV1Denied(r *http.Request, u *store.User, tok *store.PersonalAccessToken, status int, reason string) {
	ctx := r.Context()
	target := ""
	if u != nil {
		ctx = context.WithValue(ctx, userKey, u)
		target = u.Username
	}
	if tok != nil {
		ctx = context.WithValue(ctx, tokenKey, tok)
		if target == "" {
			target = tok.Name
		}
	}
	ar := r.WithContext(ctx)
	s.audit(ar, "api.v1.denied", target, map[string]any{
		"status": status,
		"reason": reason,
		"route":  v1AuditRoute(r),
	})
}

func (s *Server) tokenNow() time.Time {
	if s.tokenNowFn != nil {
		return s.tokenNowFn()
	}
	if s.auth != nil {
		return s.auth.Now()
	}
	return time.Now()
}

func extractBearerToken(r *http.Request) (string, bool) {
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if hdr == "" {
		return "", false
	}
	scheme, rest, ok := strings.Cut(hdr, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	tok := strings.TrimSpace(rest)
	if !strings.HasPrefix(tok, personalTokenPrefix) || len(tok) < len(personalTokenPrefix)+16 || len(tok) > 256 {
		return "", false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if c <= 0x20 || c >= 0x7f {
			return "", false
		}
	}
	return tok, true
}

func (s *Server) authenticateBearer(w http.ResponseWriter, r *http.Request, access Access) (*store.User, *store.PersonalAccessToken, bool) {
	raw, ok := extractBearerToken(r)
	if !ok {
		s.logV1Unauthorized(r, "missing_or_malformed")
		writeError(w, http.StatusUnauthorized, "unauthorized", "valid bearer token required")
		return nil, nil, false
	}
	if s.sysSettings != nil && !s.sysSettings.PersonalAccessTokens() {
		s.logV1Unauthorized(r, "token_disabled")
		writeError(w, http.StatusUnauthorized, "token_disabled", "personal access tokens are disabled by the administrator")
		return nil, nil, false
	}
	tok, err := s.store.PersonalAccessTokenByHash(r.Context(), auth.HashToken(raw))
	if err != nil {
		s.logV1Unauthorized(r, "invalid_token")
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired token")
		return nil, nil, false
	}
	now := s.tokenNow()
	if !tok.IsActive(now.Unix()) {
		reason := "token_expired"
		if tok.RevokedAt != nil {
			reason = "token_revoked"
		}
		if s.tokenInactiveAudit == nil || s.tokenInactiveAudit.allow(tok.ID, now) {
			u, _ := s.store.UserByID(r.Context(), tok.UserID)
			s.auditV1Denied(r, u, tok, http.StatusUnauthorized, reason)
		}
		s.logV1Unauthorized(r, reason)
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired token")
		return nil, nil, false
	}
	u, err := s.store.UserByID(r.Context(), tok.UserID)
	if err != nil || u.Disabled {
		s.logV1Unauthorized(r, "user_inactive")
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired token")
		return nil, nil, false
	}
	if allowed, retry := s.tokenRate.allow(tok.ID, now); !allowed {
		if s.tokenRateAudit == nil || s.tokenRateAudit.allow(tok.ID, now) {
			s.auditV1Denied(r, u, tok, http.StatusTooManyRequests, "rate_limited")
		}
		secs := int(math.Ceil(retry.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeErrorExtra(w, http.StatusTooManyRequests, "rate_limited", "token rate limit exceeded", map[string]any{"retry_after": secs})
		return nil, nil, false
	}
	switch gate := s.sessionGate(r.Context(), u, ""); gate {
	case "password_change_required":
		s.auditV1Denied(r, u, tok, http.StatusForbidden, gate)
		writeError(w, http.StatusForbidden, "password_change_required", "choose your own password first")
		return nil, nil, false
	case "mfa_required":
		s.auditV1Denied(r, u, tok, http.StatusForbidden, gate)
		writeError(w, http.StatusForbidden, "mfa_required", "two-step sign-in is required by your administrator")
		return nil, nil, false
	}
	if (access == TokenWrite || access == TokenAdminWrite) && tok.Scope != store.TokenScopeWrite {
		s.auditV1Denied(r, u, tok, http.StatusForbidden, "insufficient_scope")
		writeError(w, http.StatusForbidden, "insufficient_scope", "this token does not have write scope")
		return nil, nil, false
	}
	touch, saturated := s.tokenTouch.shouldTouch(tok.ID, now)
	if saturated {
		if s.tokenRateAudit == nil || s.tokenRateAudit.allow(tok.ID, now) {
			s.auditV1Denied(r, u, tok, http.StatusTooManyRequests, "rate_limited")
		}
		w.Header().Set("Retry-After", "1")
		writeErrorExtra(w, http.StatusTooManyRequests, "rate_limited", "token rate limit exceeded", map[string]any{"retry_after": 1})
		return nil, nil, false
	}
	if touch {
		_ = s.store.TouchPersonalAccessToken(r.Context(), tok.ID, s.clientIP(r))
	}
	return u, tok, true
}

// requestAuthDeadline returns the expiration deadline for the current request's
// authentication (cookie login session or personal access token).
func (s *Server) requestAuthDeadline(r *http.Request) (time.Time, error) {
	if tok := currentToken(r); tok != nil {
		now := s.tokenNow()
		if !s.requestAuthValid(r.Context(), r) {
			return time.Time{}, auth.ErrUnauthorized
		}
		if tok.ExpiresAt != nil {
			exp := time.Unix(*tok.ExpiresAt, 0)
			if !exp.After(now) {
				return time.Time{}, auth.ErrUnauthorized
			}
			return exp, nil
		}
		return now.Add(time.Hour), nil
	}
	return s.auth.LoginExpiry(r.Context(), loginHash(r))
}

// requestAuthValid reports whether the request's login session or personal
// access token is still valid.
func (s *Server) requestAuthValid(ctx context.Context, r *http.Request) bool {
	if tok := currentToken(r); tok != nil {
		if s.sysSettings != nil && !s.sysSettings.PersonalAccessTokens() {
			return false
		}
		fresh, err := s.store.PersonalAccessTokenByID(ctx, tok.ID)
		if err != nil || !fresh.IsActive(s.tokenNow().Unix()) {
			return false
		}
		u, err := s.store.UserByID(ctx, fresh.UserID)
		return err == nil && !u.Disabled && s.sessionGate(ctx, u, "") == ""
	}
	_, err := s.auth.CheckLogin(ctx, loginHash(r))
	return err == nil
}

// Token management views & handlers (cookie-authenticated) -----------------

type tokenView struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Prefix     string `json:"prefix"`
	Scope      string `json:"scope"`
	CreatedAt  int64  `json:"created_at"`
	ExpiresAt  *int64 `json:"expires_at,omitempty"`
	LastUsedAt *int64 `json:"last_used_at,omitempty"`
	LastUsedIP string `json:"last_used_ip,omitempty"`
	RevokedAt  *int64 `json:"revoked_at,omitempty"`
	Status     string `json:"status"` // "active", "expired", "revoked"
}

type tokenCreateView struct {
	tokenView
	Token string `json:"token"`
}

type adminTokenView struct {
	tokenView
	UserID          int64  `json:"user_id"`
	Username        string `json:"username"`
	UserDisplayName string `json:"user_display_name"`
}

func tokenStatus(t *store.PersonalAccessToken, now int64) string {
	if t.RevokedAt != nil {
		return "revoked"
	}
	if t.ExpiresAt != nil && *t.ExpiresAt <= now {
		return "expired"
	}
	return "active"
}

func toTokenView(t *store.PersonalAccessToken, now int64) tokenView {
	return tokenView{
		ID:         t.ID,
		Name:       t.Name,
		Prefix:     t.Prefix,
		Scope:      t.Scope,
		CreatedAt:  t.CreatedAt,
		ExpiresAt:  t.ExpiresAt,
		LastUsedAt: t.LastUsedAt,
		LastUsedIP: t.LastUsedIP,
		RevokedAt:  t.RevokedAt,
		Status:     tokenStatus(t, now),
	}
}

func toAdminTokenView(t *store.PersonalAccessToken, now int64) adminTokenView {
	return adminTokenView{
		tokenView:       toTokenView(t, now),
		UserID:          t.UserID,
		Username:        t.Username,
		UserDisplayName: t.UserDisplayName,
	}
}

func validTokenName(name string) bool {
	if name == "" || utf8.RuneCountInString(name) > personalTokenMaxNameLen {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// GET /api/me/tokens
func (s *Server) apiListMyTokens(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	list, err := s.store.ListPersonalAccessTokensByUser(r.Context(), u.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	now := s.tokenNow().Unix()
	out := make([]tokenView, 0, len(list))
	for _, t := range list {
		out = append(out, toTokenView(t, now))
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/me/tokens
func (s *Server) apiCreateMyToken(w http.ResponseWriter, r *http.Request) {
	if s.sysSettings != nil && !s.sysSettings.PersonalAccessTokens() {
		writeError(w, http.StatusForbidden, "tokens_disabled", "personal access tokens are disabled by the administrator")
		return
	}
	u := currentUser(r)
	switch s.sessionGate(r.Context(), u, "") {
	case "password_change_required":
		writeError(w, http.StatusForbidden, "password_change_required", "choose your own password first")
		return
	case "mfa_required":
		writeError(w, http.StatusForbidden, "mfa_required", "two-step sign-in is required by your administrator")
		return
	}
	var b struct {
		Name          string `json:"name"`
		Scope         string `json:"scope"`
		ExpiresInDays *int   `json:"expires_in_days"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	name := strings.TrimSpace(b.Name)
	if !validTokenName(name) {
		writeError(w, http.StatusBadRequest, "invalid_name", "token name must be 1–64 characters with no control characters")
		return
	}
	if b.Scope != store.TokenScopeRead && b.Scope != store.TokenScopeWrite {
		writeError(w, http.StatusBadRequest, "invalid_scope", "scope must be 'read' or 'write'")
		return
	}
	var expiresAt *int64
	if b.ExpiresInDays != nil && *b.ExpiresInDays != 0 {
		switch *b.ExpiresInDays {
		case 30, 90, 365:
			exp := s.tokenNow().Add(time.Duration(*b.ExpiresInDays) * 24 * time.Hour).Unix()
			expiresAt = &exp
		default:
			writeError(w, http.StatusBadRequest, "invalid_expiry", "expires_in_days must be 30, 90, 365, or 0 (never)")
			return
		}
	}
	if s.afterCreateTokenBody != nil {
		s.afterCreateTokenBody()
	}
	// Re-check cookie session validity, global switch, and account setup gate
	// after reading the request body and before persisting the token.
	freshUser, err := s.auth.CheckLogin(r.Context(), loginHash(r))
	if err != nil {
		if errors.Is(err, auth.ErrUnauthorized) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return
		}
		s.internalError(w, r, err)
		return
	}
	if s.sysSettings != nil && !s.sysSettings.PersonalAccessTokens() {
		writeError(w, http.StatusForbidden, "tokens_disabled", "personal access tokens are disabled by the administrator")
		return
	}
	switch s.sessionGate(r.Context(), freshUser, "") {
	case "password_change_required":
		writeError(w, http.StatusForbidden, "password_change_required", "choose your own password first")
		return
	case "mfa_required":
		writeError(w, http.StatusForbidden, "mfa_required", "two-step sign-in is required by your administrator")
		return
	}
	if s.beforeInsertToken != nil {
		s.beforeInsertToken()
	}
	raw, hash, prefix, err := generatePersonalAccessToken()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	tok, err := s.store.CreatePersonalAccessTokenForLogin(r.Context(), freshUser.ID, loginHash(r), s.auth.LoginRule(), name, hash, prefix, b.Scope, expiresAt)
	if err != nil {
		if errors.Is(err, store.ErrNoLogin) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return
		}
		if errors.Is(err, store.ErrTokenLimit) {
			writeError(w, http.StatusBadRequest, "token_limit", "maximum of 20 active personal access tokens reached")
			return
		}
		s.internalError(w, r, err)
		return
	}
	detail := map[string]any{
		"token_id": tok.ID,
		"prefix":   tok.Prefix,
		"scope":    tok.Scope,
	}
	if tok.ExpiresAt != nil {
		detail["expires_at"] = *tok.ExpiresAt
	}
	s.audit(r, "token.create", tok.Name, detail)
	writeJSON(w, http.StatusCreated, tokenCreateView{
		tokenView: toTokenView(tok, s.tokenNow().Unix()),
		Token:     raw,
	})
}

// DELETE /api/me/tokens/{id}
func (s *Server) apiRevokeMyToken(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such token")
		return
	}
	u := currentUser(r)
	tok, changed, err := s.store.RevokePersonalAccessToken(r.Context(), u.ID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "no such token")
			return
		}
		s.internalError(w, r, err)
		return
	}
	if changed {
		s.audit(r, "token.revoke", tok.Name, map[string]any{
			"token_id": tok.ID,
			"prefix":   tok.Prefix,
		})
	}
	writeJSON(w, http.StatusOK, toTokenView(tok, s.tokenNow().Unix()))
}

// GET /api/admin/tokens
func (s *Server) apiAdminListTokens(w http.ResponseWriter, r *http.Request) {
	var userID int64
	if raw := strings.TrimSpace(r.URL.Query().Get("user_id")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid user_id")
			return
		}
		userID = id
	}
	list, err := s.store.ListAllPersonalAccessTokens(r.Context(), userID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	now := s.tokenNow().Unix()
	out := make([]adminTokenView, 0, len(list))
	for _, t := range list {
		out = append(out, toAdminTokenView(t, now))
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/admin/tokens/{id}/revoke
func (s *Server) apiAdminRevokeToken(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such token")
		return
	}
	tok, changed, err := s.store.AdminRevokePersonalAccessToken(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "no such token")
			return
		}
		s.internalError(w, r, err)
		return
	}
	if changed {
		s.audit(r, "token.admin_revoke", tok.Name, map[string]any{
			"token_id": tok.ID,
			"prefix":   tok.Prefix,
			"owner":    tok.Username,
			"owner_id": tok.UserID,
		})
	}
	writeJSON(w, http.StatusOK, toAdminTokenView(tok, s.tokenNow().Unix()))
}
