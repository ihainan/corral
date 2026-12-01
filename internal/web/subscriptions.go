package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// GET  /api/subscriptions
// POST /api/subscriptions/refresh
//
// The Subscriptions overview displays quota snapshots collected across the
// user's hosts and persisted in SQLite. For Antigravity, GET /api/subscriptions
// returns cached snapshots immediately without waiting on SSH; if an online
// host's Antigravity snapshot is missing (active agy pane) or older than
// 15 minutes and limits allow, it launches a background singleflight
// `agy -p /usage` & `/credits` fetch and sets `refreshing: true` on the
// response (and on affected items) so the UI can poll until completion.
// Manual refresh is opt-in (user click only) and rate-limited per
// (user, provider, account) in SQLite (15 minutes for Antigravity, 5 minutes
// for Claude Code and OpenCode).

const (
	subscriptionRefreshCooldown = 5 * time.Minute
	subscriptionManualTimeout   = 35 * time.Second
)

func subscriptionCooldownFor(provider string) time.Duration {
	if provider == "agy" {
		return agyQuotaEvery
	}
	return subscriptionRefreshCooldown
}

var errSubscriptionAccountChanged = errors.New("subscription account changed on host")

type agyThrottledError struct {
	nextAt time.Time
}

func (e *agyThrottledError) Error() string { return "antigravity quota rate limited" }

type subscriptionItem struct {
	Provider      string                   `json:"provider"`
	AccountKey    string                   `json:"account_key"`
	AccountLabel  string                   `json:"account_label,omitempty"`
	Plan          string                   `json:"plan,omitempty"`
	HostID        int64                    `json:"host_id"`
	HostName      string                   `json:"host_name"`
	Hosts         []store.SubscriptionHost `json:"hosts"`
	Quota         quotaInfo                `json:"quota"`
	UpdatedAt     int64                    `json:"updated_at"`
	SeenAt        int64                    `json:"seen_at"`
	CanRefresh    bool                     `json:"can_refresh"`
	RefreshReason string                   `json:"refresh_reason,omitempty"`
	NextRefreshAt int64                    `json:"next_refresh_at,omitempty"`
	Refreshing    bool                     `json:"refreshing,omitempty"` // true while an on-demand background refresh is in flight
}

type subscriptionsListResponse struct {
	Items           []subscriptionItem `json:"items"`
	ServerTime      int64              `json:"server_time"`
	CooldownSeconds int64              `json:"cooldown_seconds"`
	Refreshing      bool               `json:"refreshing,omitempty"` // true while any on-demand background refresh is in flight
}

type subscriptionRefreshRequest struct {
	Provider   string `json:"provider"`
	AccountKey string `json:"account_key"`
}

type subscriptionRefreshResponse struct {
	Item            subscriptionItem `json:"item"`
	ServerTime      int64            `json:"server_time"`
	CooldownSeconds int64            `json:"cooldown_seconds"`
}

// codexQuotaRecorded deduplicates in-memory writes of identical Codex rollout
// quota snapshots so repeated conversation polls do not hammer SQLite.
type codexQuotaRecorded struct {
	mu   sync.Mutex
	last map[string]string
}

func (c *codexQuotaRecorded) changed(key, sig string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = map[string]string{}
	}
	if c.last[key] == sig {
		return false
	}
	if len(c.last) > 256 {
		clear(c.last)
	}
	c.last[key] = sig
	return true
}

func shortAccountLabel(accountKey string) string {
	k := strings.TrimSpace(accountKey)
	if k == "" || strings.HasPrefix(k, "host:") || strings.HasPrefix(k, "ws:") {
		return ""
	}
	if len(k) > 12 {
		return k[:8] + "…"
	}
	return k
}

// recordSubscriptionSnapshot persists a non-secret quota snapshot in SQLite so
// the Subscriptions overview can render it later with zero provider calls.
func (s *Server) recordSubscriptionSnapshot(ownerID int64, provider, accountKey, accountLabel string, hostID int64, hostName string, q quotaInfo) {
	if s.store == nil || ownerID <= 0 || provider == "" || accountKey == "" || !q.Known {
		return
	}
	quotaBytes, err := json.Marshal(q)
	if err != nil {
		return
	}
	now := time.Now().Unix()
	updatedAt := q.UpdatedAt
	if updatedAt <= 0 {
		updatedAt = now
	}
	label := strings.TrimSpace(accountLabel)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = s.store.UpsertSubscriptionSnapshot(ctx, store.SubscriptionSnapshot{
		OwnerID:      ownerID,
		Provider:     provider,
		AccountKey:   accountKey,
		AccountLabel: label,
		Plan:         cleanPlanName(q.Plan),
		HostID:       hostID,
		HostName:     hostName,
		QuotaJSON:    quotaBytes,
		UpdatedAt:    updatedAt,
		SeenAt:       now,
	})
}

func quotaInfoFromConvo(q *convo.Quota) quotaInfo {
	if q == nil {
		return quotaInfo{}
	}
	out := quotaInfo{
		UpdatedAt: q.UpdatedAt,
		Plan:      cleanPlanName(q.Plan),
	}
	if q.FiveHour != nil {
		out.FiveHour = &quotaWindow{Used: q.FiveHour.Used, ResetsAt: q.FiveHour.ResetsAt}
	}
	if q.Weekly != nil {
		out.Weekly = &quotaWindow{Used: q.Weekly.Used, ResetsAt: q.Weekly.ResetsAt}
	}
	out.Known = out.FiveHour != nil || out.Weekly != nil
	return out
}

// recordCodexQuotaSnapshot passively persists Codex quota observed from a
// rollout log when its values or timestamp change.
func (s *Server) recordCodexQuotaSnapshot(sess *term.Session, q *convo.Quota) {
	if sess == nil || q == nil {
		return
	}
	qi := quotaInfoFromConvo(q)
	if !qi.Known {
		return
	}
	key := fmt.Sprintf("%d\x00%d", sess.OwnerID, sess.HostID)
	sig := fmt.Sprintf("%d|%s|%v|%v", qi.UpdatedAt, qi.Plan, qi.FiveHour, qi.Weekly)
	if !s.codexQuotaSeen.changed(key, sig) {
		return
	}
	s.recordSubscriptionSnapshot(sess.OwnerID, "codex", fmt.Sprintf("host:%d", sess.HostID), "", sess.HostID, sess.HostName, qi)
}

func (s *Server) findRunningSessionForHosts(ownerID, primaryHostID int64, hosts []store.SubscriptionHost) *term.Session {
	if s.terms == nil {
		return nil
	}
	tryHost := func(hid int64) *term.Session {
		if hid <= 0 {
			return nil
		}
		for _, sess := range s.terms.Running(ownerID, hid) {
			if sess.State() == term.StateRunning {
				return sess
			}
		}
		return nil
	}
	if sess := tryHost(primaryHostID); sess != nil {
		return sess
	}
	for _, h := range hosts {
		if h.HostID == primaryHostID {
			continue
		}
		if sess := tryHost(h.HostID); sess != nil {
			return sess
		}
	}
	return nil
}

func (s *Server) subscriptionItemOf(sn *store.SubscriptionSnapshot, ownerID, now int64) subscriptionItem {
	var q quotaInfo
	_ = json.Unmarshal(sn.QuotaJSON, &q)
	if q.Plan == "" {
		q.Plan = sn.Plan
	}
	if q.UpdatedAt == 0 {
		q.UpdatedAt = sn.UpdatedAt
	}
	label := sn.AccountLabel
	if label == "" {
		if sn.Provider == "opencode" {
			label = strings.TrimSpace(sn.HostName)
		} else {
			label = shortAccountLabel(sn.AccountKey)
		}
	}
	item := subscriptionItem{
		Provider:     sn.Provider,
		AccountKey:   sn.AccountKey,
		AccountLabel: label,
		Plan:         sn.Plan,
		HostID:       sn.HostID,
		HostName:     sn.HostName,
		Hosts:        sn.Hosts,
		Quota:        q,
		UpdatedAt:    sn.UpdatedAt,
		SeenAt:       sn.SeenAt,
	}
	cooldownSec := int64(subscriptionCooldownFor(sn.Provider) / time.Second)
	effectiveLastRefresh := sn.LastRefreshAt
	targetHostID := sn.HostID
	if sess := s.findRunningSessionForHosts(ownerID, sn.HostID, sn.Hosts); sess != nil {
		targetHostID = sess.HostID
	}
	if (sn.Provider == "opencode" || sn.Provider == "agy") && s.store != nil && targetHostID > 0 {
		rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
		if hostLast, err := s.store.GetSubscriptionHostRefreshAt(rctx, ownerID, targetHostID, sn.Provider); err == nil && hostLast > effectiveLastRefresh {
			effectiveLastRefresh = hostLast
		}
		rcancel()
	}
	if sn.Provider == "agy" {
		if sn.UpdatedAt > effectiveLastRefresh {
			effectiveLastRefresh = sn.UpdatedAt
		}
		if targetHostID > 0 {
			if memLast := s.agyQuota.lastRun(fmt.Sprintf("%d\x00%d", ownerID, targetHostID)); !memLast.IsZero() && memLast.Unix() > effectiveLastRefresh {
				effectiveLastRefresh = memLast.Unix()
			}
		}
	}
	if effectiveLastRefresh > 0 && effectiveLastRefresh+cooldownSec > now {
		item.NextRefreshAt = effectiveLastRefresh + cooldownSec
	}
	switch sn.Provider {
	case "codex", "devin":
		item.CanRefresh = false
		item.RefreshReason = "passive_only"
	case "claude", "agy", "opencode":
		if s.findRunningSessionForHosts(ownerID, sn.HostID, sn.Hosts) != nil {
			item.CanRefresh = true
		} else {
			item.CanRefresh = false
			item.RefreshReason = "host_offline"
		}
	default:
		item.CanRefresh = false
		item.RefreshReason = "passive_only"
	}
	if sn.Provider == "devin" {
		// Never expose historical email labels saved for Devin accounts.
		item.AccountLabel = ""
	}
	return item
}

func (s *Server) sessionHasAgyPane(sessID string) bool {
	if snap, ok := s.herdrSocks.snapshotOf(sessID); ok && snap != nil {
		for _, p := range snap.Panes {
			if isAgyAgent(p.Agent) {
				return true
			}
		}
	}
	prefix := sessID + "\x00"
	found := false
	s.agyPanes.Range(func(k, _ any) bool {
		if ks, ok := k.(string); ok && strings.HasPrefix(ks, prefix) {
			found = true
			return false
		}
		return true
	})
	if found {
		return true
	}
	return s.convos.hasAgy(sessID)
}

// refreshStaleAgyOnSubscriptionsView starts non-blocking on-demand Antigravity
// quota refreshes when a user opens the Subscriptions page, strictly only for
// online hosts whose cached snapshot is missing (with an active agy pane) or
// older than 15 minutes, and only when both gateway memory and SQLite host
// cooldowns allow. Never waits for SSH; returns the set of host IDs that have
// an in-flight refresh (newly started or already running).
func (s *Server) refreshStaleAgyOnSubscriptionsView(ctx context.Context, ownerID int64, snaps []*store.SubscriptionSnapshot, nowTime time.Time) map[int64]bool {
	if s.terms == nil {
		return nil
	}
	nowSec := nowTime.Unix()
	agyCooldownSec := int64(agyQuotaEvery / time.Second)
	freshHosts := map[int64]bool{}
	for _, sn := range snaps {
		if sn.Provider != "agy" {
			continue
		}
		if sn.UpdatedAt > 0 && nowSec-sn.UpdatedAt < agyCooldownSec {
			if sn.HostID > 0 {
				freshHosts[sn.HostID] = true
			}
			for _, h := range sn.Hosts {
				if h.HostID > 0 {
					freshHosts[h.HostID] = true
				}
			}
		}
	}
	targets := map[int64]*term.Session{}
	for _, sn := range snaps {
		if sn.Provider != "agy" || freshHosts[sn.HostID] {
			continue
		}
		if sess := s.findRunningSessionForHosts(ownerID, sn.HostID, sn.Hosts); sess != nil && !freshHosts[sess.HostID] {
			targets[sess.HostID] = sess
		}
	}
	for _, sess := range s.terms.RunningAll() {
		if sess.OwnerID != ownerID || sess.State() != term.StateRunning || sess.HostID <= 0 {
			continue
		}
		if freshHosts[sess.HostID] || targets[sess.HostID] != nil {
			continue
		}
		if s.sessionHasAgyPane(sess.ID) {
			targets[sess.HostID] = sess
		}
	}
	if len(targets) == 0 {
		return nil
	}
	var refreshing map[int64]bool
	markRefreshing := func(hid int64) {
		if refreshing == nil {
			refreshing = map[int64]bool{}
		}
		refreshing[hid] = true
	}
	for _, sess := range targets {
		cacheKey := fmt.Sprintf("%d\x00%d", ownerID, sess.HostID)
		if s.agyQuota.isInFlight(cacheKey) {
			markRefreshing(sess.HostID)
			continue
		}
		if !s.agyQuota.nextAllowed(cacheKey, nowTime).IsZero() {
			continue
		}
		if s.store != nil {
			rctx, rcancel := context.WithTimeout(ctx, 2*time.Second)
			hostLast, herr := s.store.GetSubscriptionHostRefreshAt(rctx, ownerID, sess.HostID, "agy")
			rcancel()
			if herr == nil && hostLast > 0 && nowSec-hostLast < agyCooldownSec {
				continue
			}
		}
		if s.startAgyQuotaAsync(ctx, sess) {
			markRefreshing(sess.HostID)
		}
	}
	return refreshing
}

// GET /api/subscriptions — immediately returns all cached subscription snapshots
// owned by the signed-in user. For Antigravity, kicks off a background
// singleflight refresh only when an online host's cached data is missing or
// older than 15 minutes (subject to 15-minute limits), marking `refreshing: true`
// on the response and affected items until the background fetch finishes.
func (s *Server) apiListSubscriptions(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	snaps, err := s.store.ListSubscriptionSnapshots(r.Context(), u.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	nowTime := s.agyQuota.now()
	refreshingHosts := s.refreshStaleAgyOnSubscriptionsView(r.Context(), u.ID, snaps, nowTime)
	now := nowTime.Unix()
	items := make([]subscriptionItem, 0, len(snaps))
	for _, sn := range snaps {
		item := s.subscriptionItemOf(sn, u.ID, now)
		if sn.Provider == "agy" && len(refreshingHosts) > 0 {
			if refreshingHosts[sn.HostID] {
				item.Refreshing = true
			} else {
				for _, h := range sn.Hosts {
					if refreshingHosts[h.HostID] {
						item.Refreshing = true
						break
					}
				}
			}
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, subscriptionsListResponse{
		Items:           items,
		ServerTime:      now,
		CooldownSeconds: int64(subscriptionRefreshCooldown / time.Second),
		Refreshing:      len(refreshingHosts) > 0,
	})
}

// POST /api/subscriptions/refresh — manually refreshes a single account on
// user click, strictly rate-limited in SQLite (15 minutes for Antigravity,
// 5 minutes for Claude Code and OpenCode).
func (s *Server) apiRefreshSubscription(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var req subscriptionRefreshRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	req.Provider = strings.TrimSpace(req.Provider)
	req.AccountKey = strings.TrimSpace(req.AccountKey)
	if req.AccountKey == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "account_key is required")
		return
	}
	switch req.Provider {
	case "claude", "agy", "opencode":
	case "codex":
		writeError(w, http.StatusBadRequest, "refresh_unsupported", "Codex quota is collected passively from session logs")
		return
	case "devin":
		writeError(w, http.StatusBadRequest, "refresh_unsupported", "Devin quota is collected passively from local cache")
		return
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "unsupported provider")
		return
	}

	sn, err := s.store.GetSubscriptionSnapshot(r.Context(), u.ID, req.Provider, req.AccountKey)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "subscription not found")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	var sess *term.Session
	if s.subscriptionRefreshFn == nil {
		sess = s.findRunningSessionForHosts(u.ID, sn.HostID, sn.Hosts)
		if sess == nil {
			writeError(w, http.StatusConflict, "host_offline", "no active session on this account's host")
			return
		}
	}

	cooldownSec := int64(subscriptionCooldownFor(req.Provider) / time.Second)
	targetHostID := sn.HostID
	targetHost := sn.HostName
	if sess != nil {
		targetHostID = sess.HostID
		targetHost = sess.HostName
	}
	// Antigravity is strictly capped at once every 15 minutes across all triggers
	// (popover, Subscriptions open, manual Refresh, and gateway memory).
	if req.Provider == "agy" {
		nowTime := s.agyQuota.now()
		nowSec := nowTime.Unix()
		var nextSec int64
		if sn.UpdatedAt > 0 && nowSec-sn.UpdatedAt < cooldownSec {
			nextSec = sn.UpdatedAt + cooldownSec
		}
		if targetHostID > 0 {
			if memNext := s.agyQuota.nextAllowed(fmt.Sprintf("%d\x00%d", u.ID, targetHostID), nowTime); !memNext.IsZero() && memNext.Unix() > nextSec {
				nextSec = memNext.Unix()
			}
		}
		if nextSec > nowSec {
			retryAfter := nextSec - nowSec
			if retryAfter < 1 {
				retryAfter = 1
			}
			writeErrorExtra(w, http.StatusTooManyRequests, "rate_limited", "please wait before refreshing this account again", map[string]any{
				"retry_after":     retryAfter,
				"next_refresh_at": nextSec,
			})
			return
		}
	}

	prevRefreshAt := sn.LastRefreshAt
	allowed, retryAfter, nextAt, err := s.store.TryClaimSubscriptionRefresh(r.Context(), u.ID, req.Provider, req.AccountKey, cooldownSec)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "subscription not found")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !allowed {
		writeErrorExtra(w, http.StatusTooManyRequests, "rate_limited", "please wait before refreshing this account again", map[string]any{
			"retry_after":     retryAfter,
			"next_refresh_at": nextAt,
		})
		return
	}
	claimedAt := nextAt - cooldownSec

	// For OpenCode and Antigravity, also check and claim a durable
	// (user, host, provider) cooldown BEFORE any remote call.
	if (req.Provider == "opencode" || req.Provider == "agy") && targetHostID > 0 {
		hostAllowed, hostRetry, hostNextAt, herr := s.store.TryClaimSubscriptionHostRefresh(r.Context(), u.ID, targetHostID, req.Provider, cooldownSec)
		if herr != nil {
			rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = s.store.ResetSubscriptionRefresh(rctx, u.ID, req.Provider, req.AccountKey, claimedAt, prevRefreshAt)
			rcancel()
			s.internalError(w, r, herr)
			return
		}
		if !hostAllowed {
			// No remote call was executed; restore the per-account claim and reject via host cooldown.
			rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = s.store.ResetSubscriptionRefresh(rctx, u.ID, req.Provider, req.AccountKey, claimedAt, prevRefreshAt)
			rcancel()
			writeErrorExtra(w, http.StatusTooManyRequests, "rate_limited", "please wait before refreshing this host again", map[string]any{
				"retry_after":     hostRetry,
				"next_refresh_at": hostNextAt,
			})
			return
		}
	}
	s.audit(r, "subscription.refresh", targetHost, map[string]any{
		"provider": req.Provider,
		"account":  req.AccountKey,
	})

	ctx, cancel := context.WithTimeout(r.Context(), subscriptionManualTimeout)
	defer cancel()

	resolvedKey := req.AccountKey
	var refreshErr error
	if s.subscriptionRefreshFn != nil {
		var q quotaInfo
		var label string
		q, label, refreshErr = s.subscriptionRefreshFn(ctx, u.ID, req.Provider, req.AccountKey)
		if refreshErr == nil && q.Known {
			s.recordSubscriptionSnapshot(u.ID, req.Provider, req.AccountKey, label, sn.HostID, sn.HostName, q)
		}
	} else {
		resolvedKey, refreshErr = s.refreshSubscriptionOnSession(ctx, sess, req.Provider, req.AccountKey)
	}
	if refreshErr != nil {
		var agyThrottled *agyThrottledError
		if errors.As(refreshErr, &agyThrottled) {
			nowSec := s.agyQuota.now().Unix()
			nextSec := agyThrottled.nextAt.Unix()
			if nextSec <= nowSec {
				nextSec = nowSec + cooldownSec
			}
			retryAfter := nextSec - nowSec
			if retryAfter < 1 {
				retryAfter = 1
			}
			writeErrorExtra(w, http.StatusTooManyRequests, "rate_limited", "please wait before refreshing this account again", map[string]any{
				"retry_after":     retryAfter,
				"next_refresh_at": nextSec,
			})
			return
		}
		if errors.Is(refreshErr, errSubscriptionAccountChanged) {
			// Never release OpenCode cooldowns on account_changed; Claude keeps its existing rollback.
			if req.Provider != "opencode" {
				rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = s.store.ResetSubscriptionRefresh(rctx, u.ID, req.Provider, req.AccountKey, claimedAt, prevRefreshAt)
				rcancel()
			}
			writeError(w, http.StatusConflict, "account_changed", "another account is currently signed in on this host")
			return
		}
		if errors.Is(refreshErr, errOpenCodeNotRunning) {
			writeError(w, http.StatusConflict, "opencode_not_running", "OpenCode is not running on this host")
			return
		}
		if errors.Is(refreshErr, errOpenCodeUnsupported) {
			writeError(w, http.StatusConflict, "opencode_unsupported", "OpenCode refresh is not supported on this host")
			return
		}
		if errors.Is(refreshErr, context.Canceled) {
			return
		}
		if errors.Is(refreshErr, sshx.ErrBusy) {
			writeSSHChannelsBusy(w)
			return
		}
		writeError(w, http.StatusBadGateway, "refresh_failed", "could not refresh subscription quota")
		return
	}

	if resolvedKey == "" {
		resolvedKey = req.AccountKey
	}
	updated, err := s.store.GetSubscriptionSnapshot(r.Context(), u.ID, req.Provider, resolvedKey)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	now := s.agyQuota.now().Unix()
	writeJSON(w, http.StatusOK, subscriptionRefreshResponse{
		Item:            s.subscriptionItemOf(updated, u.ID, now),
		ServerTime:      now,
		CooldownSeconds: cooldownSec,
	})
}

func (s *Server) refreshSubscriptionOnSession(ctx context.Context, sess *term.Session, provider, expectedAccountKey string) (string, error) {
	now := time.Now()
	switch provider {
	case "agy":
		q, throttled, nextAt, err := s.readAgyQuotaOnDemand(ctx, sess, nil)
		if throttled {
			return "", &agyThrottledError{nextAt: nextAt}
		}
		if err != nil {
			return "", err
		}
		if !q.Known {
			return "", errors.New("antigravity quota unavailable")
		}
		return expectedAccountKey, nil

	case "opencode":
		return s.fetchOpenCodeQuota(ctx, sess, expectedAccountKey)

	case "claude":
		readClaude := func() (quotaInfo, string, bool, error) {
			res, err := sshx.Exec(ctx, sess.Client(), quotaReadCommand(), quotaReadMax, sshx.ExecOptions{})
			if err != nil {
				return quotaInfo{}, "", false, err
			}
			q, signedIn, ok := quotaOfConfig(res.Out, time.Now())
			if !ok {
				return quotaInfo{}, "", false, errors.New("could not read claude config")
			}
			return q, quotaAccountOfConfig(res.Out), signedIn, nil
		}
		accountMatches := func(accUUID string, signedIn bool) bool {
			if strings.HasPrefix(expectedAccountKey, "host:") {
				return accUUID == ""
			}
			return signedIn && accUUID != "" && accUUID == expectedAccountKey
		}
		recordOtherAccount := func(q quotaInfo, accUUID string, signedIn bool) {
			if !q.Known || accUUID == "" || accUUID == expectedAccountKey {
				return
			}
			var email string
			if signedIn {
				planKey := fmt.Sprintf("%d\x00%d\x00%s", sess.OwnerID, sess.HostID, accUUID)
				q.Plan, email = s.claudePlan.getInfo(ctx, planKey, func(fctx context.Context) (string, string, error) {
					return s.fetchClaudeAuthInfo(fctx, sess)
				})
			}
			s.recordSubscriptionSnapshot(sess.OwnerID, "claude", accUUID, email, sess.HostID, sess.HostName, q)
		}

		q, accUUID, signedIn, err := readClaude()
		if err != nil {
			return "", err
		}
		if !accountMatches(accUUID, signedIn) {
			recordOtherAccount(q, accUUID, signedIn)
			return "", errSubscriptionAccountChanged
		}
		// Respect Claude Code's 15-minute minimum cadence both in gateway memory
		// and on-host (~/.cache/corral/usage-asked) before invoking `claude -p /usage`.
		old := !q.Known || time.Now().Unix()-q.UpdatedAt >= int64(quotaEvery/time.Second)
		if signedIn && old && s.quotaRuns.due(fmt.Sprintf("%d\x00%d", sess.OwnerID, sess.HostID), now) {
			claudePID := s.convos.claudePID(sess.ID, "")
			_, _ = sshx.Exec(ctx, sess.Client(), quotaRefreshCommand(claudePID), 4<<10, sshx.ExecOptions{})
			if q2, acc2, signedIn2, err2 := readClaude(); err2 == nil {
				q, accUUID, signedIn = q2, acc2, signedIn2
			}
		}
		if !accountMatches(accUUID, signedIn) {
			recordOtherAccount(q, accUUID, signedIn)
			return "", errSubscriptionAccountChanged
		}
		var email string
		if signedIn {
			planKey := fmt.Sprintf("%d\x00%d\x00%s", sess.OwnerID, sess.HostID, accUUID)
			q.Plan, email = s.claudePlan.getInfo(ctx, planKey, func(fctx context.Context) (string, string, error) {
				return s.fetchClaudeAuthInfo(fctx, sess)
			})
		}
		accountKey := accUUID
		if accountKey == "" {
			accountKey = expectedAccountKey
		}
		if q.Known && accountKey != "" {
			s.recordSubscriptionSnapshot(sess.OwnerID, "claude", accountKey, email, sess.HostID, sess.HostName, q)
		}
		return expectedAccountKey, nil
	default:
		return "", errors.New("unsupported provider")
	}
}
