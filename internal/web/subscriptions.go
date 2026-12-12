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
// user's hosts and persisted in SQLite. GET /api/subscriptions returns cached
// snapshots immediately without waiting on SSH; when an online host needs an
// update, it launches a background singleflight refresh and sets
// `refreshing: true` on the response and affected items so the UI can poll
// until completion:
//   - Antigravity: missing (active agy pane) or older than 15 minutes (15-min limit).
//   - OpenCode: missing or older than 15 minutes (shared 5-min manual refresh path).
//   - Devin: re-reads local user_status.*.bin cache (5-min per-host limit, read-only).
//   - Codex: passive session-log collection only.
//
// Manual refresh is opt-in (user click only) and rate-limited per
// (user, provider, account) and per host in SQLite (15 minutes for Antigravity,
// 5 minutes for Claude Code, OpenCode, and Devin).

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

func (s *Server) subscriptionNow() time.Time {
	return s.agyQuota.now()
}

func subscriptionRefreshErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errSubscriptionAccountChanged):
		return "account_changed"
	case errors.Is(err, errOpenCodeNotRunning):
		return "opencode_not_running"
	case errors.Is(err, errOpenCodeUnsupported):
		return "opencode_unsupported"
	default:
		return "refresh_failed"
	}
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
	RefreshError  string                   `json:"refresh_error,omitempty"` // error code from latest background refresh attempt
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
	Unchanged       bool             `json:"unchanged,omitempty"` // true when a cache re-read (Devin, Claude) found no newer data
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
	now := s.subscriptionNow().Unix()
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
		out.FiveHour = &quotaWindow{Used: q.FiveHour.Used, ResetsAt: q.FiveHour.ResetsAt, At: q.FiveHour.At}
	}
	if q.Weekly != nil {
		out.Weekly = &quotaWindow{Used: q.Weekly.Used, ResetsAt: q.Weekly.ResetsAt, At: q.Weekly.At}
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
	if (sn.Provider == "opencode" || sn.Provider == "agy" || sn.Provider == "devin") && s.store != nil && targetHostID > 0 {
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
	if sn.Provider == "devin" && targetHostID > 0 {
		if memLast := s.devinQuota.lastRun(fmt.Sprintf("%d\x00%d", ownerID, targetHostID)); !memLast.IsZero() && memLast.Unix() > effectiveLastRefresh {
			effectiveLastRefresh = memLast.Unix()
		}
	}
	if effectiveLastRefresh > 0 && effectiveLastRefresh+cooldownSec > now {
		item.NextRefreshAt = effectiveLastRefresh + cooldownSec
	}
	switch sn.Provider {
	case "codex":
		item.CanRefresh = false
		item.RefreshReason = "passive_only"
	case "claude", "agy", "opencode", "devin":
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

// refreshStaleAgyOnSubscriptionsView reports host IDs with an in-flight
// Antigravity refresh and starts non-blocking on-demand refreshes strictly for
// online hosts whose cached snapshot is missing (with an active agy pane) or
// older than 15 minutes, subject to both gateway memory and SQLite host
// cooldowns. Never waits for SSH.
func (s *Server) refreshStaleAgyOnSubscriptionsView(ctx context.Context, ownerID int64, snaps []*store.SubscriptionSnapshot, nowTime time.Time) map[int64]bool {
	if s.terms == nil {
		return nil
	}
	var refreshing map[int64]bool
	markRefreshing := func(hid int64) {
		if refreshing == nil {
			refreshing = map[int64]bool{}
		}
		refreshing[hid] = true
	}
	checkedInFlight := map[int64]bool{}
	checkInFlight := func(hid int64) {
		if hid <= 0 || checkedInFlight[hid] {
			return
		}
		checkedInFlight[hid] = true
		cacheKey := fmt.Sprintf("%d\x00%d", ownerID, hid)
		if s.agyQuota.isInFlight(cacheKey) {
			markRefreshing(hid)
		}
	}
	for _, sn := range snaps {
		if sn.Provider != "agy" {
			continue
		}
		checkInFlight(sn.HostID)
		for _, h := range sn.Hosts {
			checkInFlight(h.HostID)
		}
	}
	runningAll := s.terms.RunningAll()
	for _, sess := range runningAll {
		if sess.OwnerID == ownerID && sess.State() == term.StateRunning && sess.HostID > 0 {
			checkInFlight(sess.HostID)
		}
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
	for _, sess := range runningAll {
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
		return refreshing
	}
	for _, sess := range targets {
		if refreshing[sess.HostID] {
			continue
		}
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

func hostSetMatches(set map[int64]bool, primaryHostID int64, hosts []store.SubscriptionHost) bool {
	if len(set) == 0 {
		return false
	}
	if set[primaryHostID] {
		return true
	}
	for _, h := range hosts {
		if set[h.HostID] {
			return true
		}
	}
	return false
}

// claimSubscriptionRefreshCooldowns atomically claims the per-account SQLite
// cooldown and, for host-scoped providers (opencode, agy, devin), the durable
// per-(user, host, provider) cooldown before any remote command runs. If the
// host claim fails or is rate-limited, the per-account claim is rolled back.
func (s *Server) claimSubscriptionRefreshCooldowns(
	ctx context.Context,
	ownerID int64,
	provider, accountKey string,
	targetHostID, prevRefreshAt, cooldownSec int64,
) (allowed bool, retryAfter, nextAt, claimedAt int64, hostBlocked bool, err error) {
	allowed, retryAfter, nextAt, err = s.store.TryClaimSubscriptionRefresh(ctx, ownerID, provider, accountKey, cooldownSec)
	if err != nil || !allowed {
		return allowed, retryAfter, nextAt, 0, false, err
	}
	claimedAt = nextAt - cooldownSec
	if (provider == "opencode" || provider == "agy" || provider == "devin") && targetHostID > 0 {
		hostAllowed, hostRetry, hostNextAt, herr := s.store.TryClaimSubscriptionHostRefresh(ctx, ownerID, targetHostID, provider, cooldownSec)
		if herr != nil {
			rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = s.store.ResetSubscriptionRefresh(rctx, ownerID, provider, accountKey, claimedAt, prevRefreshAt)
			rcancel()
			return false, 0, 0, 0, false, herr
		}
		if !hostAllowed {
			rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = s.store.ResetSubscriptionRefresh(rctx, ownerID, provider, accountKey, claimedAt, prevRefreshAt)
			rcancel()
			return false, hostRetry, hostNextAt, 0, true, nil
		}
	}
	return true, 0, nextAt, claimedAt, false, nil
}

func (s *Server) openCodeSnapInFlight(ownerID int64, sn *store.SubscriptionSnapshot) bool {
	checkHost := func(hid int64) bool {
		if hid <= 0 {
			return false
		}
		expKey, active := s.opencodeRefresh.inFlightAccount(fmt.Sprintf("%d\x00%d", ownerID, hid))
		return active && expKey == sn.AccountKey
	}
	if checkHost(sn.HostID) {
		return true
	}
	for _, h := range sn.Hosts {
		if checkHost(h.HostID) {
			return true
		}
	}
	return false
}

// refreshStaleOpenCodeOnSubscriptionsView reports OpenCode accounts with an
// in-flight refresh and starts non-blocking background refreshes strictly for
// accounts whose cached snapshot is missing or older than 15 minutes on an
// online host. Uses the exact same SQLite per-account + per-host 5-minute
// cooldowns, workspace account verification, and singleflight as manual Refresh.
func (s *Server) refreshStaleOpenCodeOnSubscriptionsView(ctx context.Context, ownerID int64, snaps []*store.SubscriptionSnapshot, nowTime time.Time) map[string]bool {
	if s.terms == nil || s.store == nil {
		return nil
	}
	nowSec := nowTime.Unix()
	staleSec := int64(quotaEvery / time.Second)
	cooldownSec := int64(subscriptionCooldownFor("opencode") / time.Second)

	var refreshing map[string]bool
	markRefreshing := func(accKey string) {
		if refreshing == nil {
			refreshing = map[string]bool{}
		}
		refreshing[accKey] = true
	}

	for _, sn := range snaps {
		if sn.Provider != "opencode" {
			continue
		}
		sess := s.findRunningSessionForHosts(ownerID, sn.HostID, sn.Hosts)
		if sess != nil {
			hostKey := fmt.Sprintf("%d\x00%d", ownerID, sess.HostID)
			if expKey, active := s.opencodeRefresh.inFlightAccount(hostKey); active {
				if expKey == sn.AccountKey {
					markRefreshing(sn.AccountKey)
				}
				continue
			}
		} else {
			if s.openCodeSnapInFlight(ownerID, sn) {
				markRefreshing(sn.AccountKey)
			}
			continue
		}
		if sn.UpdatedAt > 0 && nowSec-sn.UpdatedAt < staleSec {
			continue
		}
		if sn.LastRefreshAt > 0 && nowSec-sn.LastRefreshAt < cooldownSec {
			continue
		}
		hostKey := fmt.Sprintf("%d\x00%d", ownerID, sess.HostID)
		accountKey := sn.AccountKey
		runSess := sess
		fl, started, cerr := s.opencodeRefresh.claimAndStart(
			hostKey, accountKey, true,
			func() (bool, error) {
				rctx, rcancel := context.WithTimeout(ctx, 2*time.Second)
				defer rcancel()
				allowed, _, _, _, _, err := s.claimSubscriptionRefreshCooldowns(
					rctx, ownerID, "opencode", accountKey, runSess.HostID, sn.LastRefreshAt, cooldownSec,
				)
				return allowed, err
			},
			func(fctx context.Context) (string, error) {
				resolved, err := s.fetchOpenCodeQuota(fctx, runSess, accountKey)
				if err != nil {
					if !errors.Is(err, context.Canceled) {
						s.subRefreshErrors.set(ownerID, "opencode", accountKey, subscriptionRefreshErrorCode(err), s.subscriptionNow().Unix())
					}
					return "", err
				}
				s.subRefreshErrors.clear(ownerID, "opencode", accountKey)
				if resolved != "" {
					s.subRefreshErrors.clear(ownerID, "opencode", resolved)
				}
				return resolved, nil
			},
		)
		if cerr != nil || fl == nil {
			continue
		}
		if started || fl.expectedKey == accountKey {
			markRefreshing(accountKey)
		}
	}
	return refreshing
}

// refreshDevinOnSubscriptionsView reports host IDs with an in-flight Devin
// cache refresh and starts non-blocking read-only re-reads of Devin CLI's local
// user_status.*.bin cache on online hosts that have a recorded Devin
// subscription, subject to the shared 5-minute per-host limit and singleflight.
// Never invokes any Devin API, credential file, or devin CLI.
func (s *Server) refreshDevinOnSubscriptionsView(ctx context.Context, ownerID int64, snaps []*store.SubscriptionSnapshot, nowTime time.Time) map[int64]bool {
	if s.terms == nil || s.store == nil {
		return nil
	}
	var refreshing map[int64]bool
	markRefreshing := func(hid int64) {
		if refreshing == nil {
			refreshing = map[int64]bool{}
		}
		refreshing[hid] = true
	}
	checkedInFlight := map[int64]bool{}
	checkInFlight := func(hid int64) {
		if hid <= 0 || checkedInFlight[hid] {
			return
		}
		checkedInFlight[hid] = true
		hostKey := fmt.Sprintf("%d\x00%d", ownerID, hid)
		if s.devinQuota.isInFlight(hostKey) {
			markRefreshing(hid)
		}
	}

	nowSec := nowTime.Unix()
	cooldownSec := int64(devinQuotaPassive / time.Second)
	targets := map[int64]*term.Session{}
	targetAccounts := map[int64][]string{}
	for _, sn := range snaps {
		if sn.Provider != "devin" {
			continue
		}
		checkInFlight(sn.HostID)
		for _, h := range sn.Hosts {
			checkInFlight(h.HostID)
		}
		sess := s.findRunningSessionForHosts(ownerID, sn.HostID, sn.Hosts)
		if sess == nil {
			continue
		}
		checkInFlight(sess.HostID)
		targets[sess.HostID] = sess
		targetAccounts[sess.HostID] = append(targetAccounts[sess.HostID], sn.AccountKey)
	}
	if len(targets) == 0 {
		return refreshing
	}

	for hostID, sess := range targets {
		if refreshing[hostID] {
			continue
		}
		hostKey := fmt.Sprintf("%d\x00%d", ownerID, hostID)
		if s.devinQuota.isInFlight(hostKey) {
			markRefreshing(hostID)
			continue
		}
		if !s.devinQuota.nextAllowed(hostKey, nowTime).IsZero() {
			continue
		}
		rctx, rcancel := context.WithTimeout(ctx, 2*time.Second)
		hostLast, herr := s.store.GetSubscriptionHostRefreshAt(rctx, ownerID, hostID, "devin")
		rcancel()
		if herr == nil && hostLast > 0 && nowSec-hostLast < cooldownSec {
			continue
		}
		cctx, ccancel := context.WithTimeout(ctx, 2*time.Second)
		hostAllowed, _, _, cerr := s.store.TryClaimSubscriptionHostRefresh(cctx, ownerID, hostID, "devin", cooldownSec)
		ccancel()
		if cerr != nil || !hostAllowed {
			continue
		}
		runSess := sess
		expectedKeys := targetAccounts[hostID]
		if s.devinQuota.startAsync(hostKey, nowTime, func(fctx context.Context) (quotaInfo, string, error) {
			q, accKey, err := s.readDevinQuotaCache(fctx, runSess)
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					nowErr := s.subscriptionNow().Unix()
					for _, expKey := range expectedKeys {
						s.subRefreshErrors.set(ownerID, "devin", expKey, "refresh_failed", nowErr)
					}
				}
				return quotaInfo{}, "", err
			}
			if !q.Known {
				for _, expKey := range expectedKeys {
					s.subRefreshErrors.clear(ownerID, "devin", expKey)
				}
				return quotaInfo{}, "", nil
			}
			s.recordSubscriptionSnapshot(runSess.OwnerID, "devin", accKey, "", runSess.HostID, runSess.HostName, q)
			s.subRefreshErrors.clear(runSess.OwnerID, "devin", accKey)
			nowErr := s.subscriptionNow().Unix()
			for _, expKey := range expectedKeys {
				if strings.HasPrefix(expKey, "host:") && accKey != expKey {
					dctx, dcancel := context.WithTimeout(context.Background(), 3*time.Second)
					_ = s.store.DeleteSubscriptionSnapshot(dctx, runSess.OwnerID, "devin", expKey)
					dcancel()
					s.subRefreshErrors.clear(ownerID, "devin", expKey)
				} else if expKey != accKey {
					s.subRefreshErrors.set(ownerID, "devin", expKey, "account_changed", nowErr)
				} else {
					s.subRefreshErrors.clear(ownerID, "devin", expKey)
				}
			}
			return q, accKey, nil
		}) {
			markRefreshing(hostID)
		}
	}
	return refreshing
}

func (s *Server) subscriptionDoneGen() [3]uint64 {
	return [3]uint64{
		s.agyQuota.doneGen.Load(),
		s.opencodeRefresh.doneGen.Load(),
		s.devinQuota.doneGen.Load(),
	}
}

// GET /api/subscriptions — immediately returns all cached subscription snapshots
// owned by the signed-in user. Launches non-blocking background singleflight
// refreshes for online hosts when eligible (Antigravity >15m or missing,
// OpenCode >15m or missing, Devin local cache re-read within 5m per-host limit),
// marking `refreshing: true` on the response and affected items until complete.
//
// Known limitations: consistency is best-effort and does not guard against a
// workspace refreshing across multiple online hosts, post-loop metadata/cooldown
// drift, wall-clock jumps, SQLite write failures, or failed cooldown rollbacks.
func (s *Server) apiListSubscriptions(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	const maxConsistencyRounds = 3
	var (
		snaps                  []*store.SubscriptionSnapshot
		nowTime                time.Time
		refreshingAgyHosts     map[int64]bool
		refreshingOpenCodeKeys map[string]bool
		refreshingDevinHosts   map[int64]bool
		forceRefreshing        bool
	)
	// Re-read snapshots and recompute refreshing sets if any background refresh
	// finishes mid-request, so the response never combines stale snapshots with
	// refreshing=false. Each round may start eligible refreshes (cooldowns and
	// singleflight prevent duplicates); if completions are still churning after
	// maxConsistencyRounds, force refreshing=true so the client keeps polling.
	for round := 0; round < maxConsistencyRounds; round++ {
		genBefore := s.subscriptionDoneGen()
		var err error
		snaps, err = s.store.ListSubscriptionSnapshots(r.Context(), u.ID)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		nowTime = s.subscriptionNow()
		refreshingAgyHosts = s.refreshStaleAgyOnSubscriptionsView(r.Context(), u.ID, snaps, nowTime)
		refreshingOpenCodeKeys = s.refreshStaleOpenCodeOnSubscriptionsView(r.Context(), u.ID, snaps, nowTime)
		refreshingDevinHosts = s.refreshDevinOnSubscriptionsView(r.Context(), u.ID, snaps, nowTime)
		if s.subscriptionDoneGen() == genBefore {
			forceRefreshing = false
			break
		}
		forceRefreshing = true
	}
	now := nowTime.Unix()
	items := make([]subscriptionItem, 0, len(snaps))
	for _, sn := range snaps {
		item := s.subscriptionItemOf(sn, u.ID, now)
		switch sn.Provider {
		case "agy":
			if hostSetMatches(refreshingAgyHosts, sn.HostID, sn.Hosts) {
				item.Refreshing = true
			}
		case "opencode":
			if refreshingOpenCodeKeys[sn.AccountKey] {
				item.Refreshing = true
			}
		case "devin":
			if hostSetMatches(refreshingDevinHosts, sn.HostID, sn.Hosts) {
				item.Refreshing = true
			}
		}
		if !item.Refreshing {
			item.RefreshError = s.subRefreshErrors.get(u.ID, sn.Provider, sn.AccountKey, sn.UpdatedAt)
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, subscriptionsListResponse{
		Items:           items,
		ServerTime:      now,
		CooldownSeconds: int64(subscriptionRefreshCooldown / time.Second),
		Refreshing:      forceRefreshing || len(refreshingAgyHosts) > 0 || len(refreshingOpenCodeKeys) > 0 || len(refreshingDevinHosts) > 0,
	})
}

// POST /api/subscriptions/refresh — manually refreshes a single account on
// user click, strictly rate-limited in SQLite (15 minutes for Antigravity,
// 5 minutes for Claude Code, OpenCode, and Devin).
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
	case "claude", "agy", "opencode", "devin":
	case "codex":
		writeError(w, http.StatusBadRequest, "refresh_unsupported", "Codex quota is collected passively from session logs")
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
	nowTime := s.subscriptionNow()
	nowSec := nowTime.Unix()
	prevUpdatedAt := sn.UpdatedAt
	prevRefreshAt := sn.LastRefreshAt

	ctx, cancel := context.WithTimeout(r.Context(), subscriptionManualTimeout)
	defer cancel()

	resolvedKey := req.AccountKey
	var (
		refreshErr error
		unchanged  bool
		claimedAt  int64
		joined     bool
		handled    bool
	)

	// Share singleflight with any in-flight background refresh for the same host/account.
	// For OpenCode, cooldown claiming and flight registration happen under the same
	// tracker mutex so GET /api/subscriptions never observes a claimed cooldown
	// before the flight is registered.
	if s.subscriptionRefreshFn == nil && sess != nil {
		hostKey := fmt.Sprintf("%d\x00%d", u.ID, sess.HostID)
		switch req.Provider {
		case "opencode":
			var (
				retryAfter  int64
				nextAt      int64
				hostBlocked bool
			)
			fl, started, cerr := s.opencodeRefresh.claimAndStart(
				hostKey, req.AccountKey, false,
				func() (bool, error) {
					var allowed bool
					var err error
					allowed, retryAfter, nextAt, claimedAt, hostBlocked, err = s.claimSubscriptionRefreshCooldowns(
						r.Context(), u.ID, req.Provider, req.AccountKey, targetHostID, prevRefreshAt, cooldownSec,
					)
					return allowed, err
				},
				func(fctx context.Context) (string, error) {
					return s.fetchOpenCodeQuota(fctx, sess, req.AccountKey)
				},
			)
			if errors.Is(cerr, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "not_found", "subscription not found")
				return
			}
			if cerr != nil {
				s.internalError(w, r, cerr)
				return
			}
			if fl == nil {
				msg := "please wait before refreshing this account again"
				if hostBlocked {
					msg = "please wait before refreshing this host again"
				}
				writeErrorExtra(w, http.StatusTooManyRequests, "rate_limited", msg, map[string]any{
					"retry_after":     retryAfter,
					"next_refresh_at": nextAt,
				})
				return
			}
			handled = true
			joined = !started
			s.audit(r, "subscription.refresh", targetHost, map[string]any{
				"provider": req.Provider,
				"account":  req.AccountKey,
			})
			select {
			case <-fl.done:
				resolvedKey, refreshErr = fl.resolvedKey, fl.err
			case <-ctx.Done():
				refreshErr = ctx.Err()
			}
		case "devin":
			if fl := s.devinQuota.joinFlight(hostKey); fl != nil {
				handled = true
				joined = true
				s.audit(r, "subscription.refresh", targetHost, map[string]any{
					"provider": req.Provider,
					"account":  req.AccountKey,
				})
				select {
				case <-fl.done:
					resolvedKey, unchanged, refreshErr = s.evalDevinRefreshResult(u.ID, req.AccountKey, prevUpdatedAt, fl.q, fl.accKey, fl.err)
				case <-ctx.Done():
					refreshErr = ctx.Err()
				}
			}
		}
	}

	if !handled {
		// Antigravity is strictly capped at once every 15 minutes across all triggers
		// (popover, Subscriptions open, manual Refresh, and gateway memory).
		if req.Provider == "agy" {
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

		// Devin enforces the shared 5-minute per-host limit across passive,
		// page-view, and manual cache reads.
		if req.Provider == "devin" && targetHostID > 0 {
			if memNext := s.devinQuota.nextAllowed(fmt.Sprintf("%d\x00%d", u.ID, targetHostID), nowTime); !memNext.IsZero() && memNext.Unix() > nowSec {
				retryAfter := memNext.Unix() - nowSec
				if retryAfter < 1 {
					retryAfter = 1
				}
				writeErrorExtra(w, http.StatusTooManyRequests, "rate_limited", "please wait before refreshing this host again", map[string]any{
					"retry_after":     retryAfter,
					"next_refresh_at": memNext.Unix(),
				})
				return
			}
		}

		var allowed bool
		var retryAfter, nextAt int64
		var hostBlocked bool
		allowed, retryAfter, nextAt, claimedAt, hostBlocked, err = s.claimSubscriptionRefreshCooldowns(
			r.Context(), u.ID, req.Provider, req.AccountKey, targetHostID, prevRefreshAt, cooldownSec,
		)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "subscription not found")
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		if !allowed {
			if req.Provider == "claude" {
				item := s.subscriptionItemOf(sn, u.ID, nowSec)
				if nextAt > item.NextRefreshAt {
					item.NextRefreshAt = nextAt
				}
				writeJSON(w, http.StatusOK, subscriptionRefreshResponse{
					Item:            item,
					ServerTime:      nowSec,
					CooldownSeconds: cooldownSec,
					Unchanged:       true,
				})
				return
			}
			msg := "please wait before refreshing this account again"
			if hostBlocked {
				msg = "please wait before refreshing this host again"
			}
			writeErrorExtra(w, http.StatusTooManyRequests, "rate_limited", msg, map[string]any{
				"retry_after":     retryAfter,
				"next_refresh_at": nextAt,
			})
			return
		}

		s.audit(r, "subscription.refresh", targetHost, map[string]any{
			"provider": req.Provider,
			"account":  req.AccountKey,
		})

		if s.subscriptionRefreshFn != nil {
			var q quotaInfo
			var label string
			q, label, refreshErr = s.subscriptionRefreshFn(ctx, u.ID, req.Provider, req.AccountKey)
			if refreshErr == nil {
				if req.Provider == "claude" {
					unchanged = !q.Known || q.UpdatedAt <= 0 || (prevUpdatedAt > 0 && q.UpdatedAt <= prevUpdatedAt)
					if q.Known && (q.UpdatedAt > 0 || prevUpdatedAt <= 0) {
						s.recordSubscriptionSnapshot(u.ID, req.Provider, req.AccountKey, label, sn.HostID, sn.HostName, q)
					}
				} else {
					if req.Provider == "devin" {
						unchanged = !q.Known || (prevUpdatedAt > 0 && q.UpdatedAt <= prevUpdatedAt)
					}
					if q.Known {
						s.recordSubscriptionSnapshot(u.ID, req.Provider, req.AccountKey, label, sn.HostID, sn.HostName, q)
					}
				}
			}
		} else {
			switch req.Provider {
			case "devin":
				hostKey := fmt.Sprintf("%d\x00%d", u.ID, sess.HostID)
				q, accKey, throttled, throttledNext, derr := s.devinQuota.runSync(ctx, hostKey, nowTime, func(fctx context.Context) (quotaInfo, string, error) {
					q, accKey, err := s.readDevinQuotaCache(fctx, sess)
					if err != nil || !q.Known {
						return q, accKey, err
					}
					s.recordSubscriptionSnapshot(sess.OwnerID, "devin", accKey, "", sess.HostID, sess.HostName, q)
					s.subRefreshErrors.clear(sess.OwnerID, "devin", accKey)
					if strings.HasPrefix(req.AccountKey, "host:") && accKey != req.AccountKey && s.store != nil {
						rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
						_, _, _, _ = s.store.TryClaimSubscriptionRefresh(rctx, sess.OwnerID, "devin", accKey, cooldownSec)
						_ = s.store.DeleteSubscriptionSnapshot(rctx, sess.OwnerID, "devin", req.AccountKey)
						rcancel()
					}
					return q, accKey, nil
				})
				if throttled {
					nextSec := throttledNext.Unix()
					if nextSec <= nowSec {
						nextSec = nowSec + cooldownSec
					}
					retrySec := nextSec - nowSec
					if retrySec < 1 {
						retrySec = 1
					}
					writeErrorExtra(w, http.StatusTooManyRequests, "rate_limited", "please wait before refreshing this host again", map[string]any{
						"retry_after":     retrySec,
						"next_refresh_at": nextSec,
					})
					return
				}
				resolvedKey, unchanged, refreshErr = s.evalDevinRefreshResult(u.ID, req.AccountKey, prevUpdatedAt, q, accKey, derr)
			default:
				resolvedKey, unchanged, refreshErr = s.refreshSubscriptionOnSession(ctx, sess, req.Provider, req.AccountKey, prevUpdatedAt)
			}
		}
	}

	if refreshErr != nil {
		var agyThrottled *agyThrottledError
		if errors.As(refreshErr, &agyThrottled) {
			nowSec := s.subscriptionNow().Unix()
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
			// Never release OpenCode or Devin cooldowns on account_changed; Claude keeps its existing rollback.
			if req.Provider != "opencode" && req.Provider != "devin" && !joined {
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
	s.subRefreshErrors.clear(u.ID, req.Provider, req.AccountKey)
	s.subRefreshErrors.clear(u.ID, req.Provider, resolvedKey)
	updated, err := s.store.GetSubscriptionSnapshot(r.Context(), u.ID, req.Provider, resolvedKey)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if req.Provider == "claude" && (updated.UpdatedAt <= 0 || (prevUpdatedAt > 0 && updated.UpdatedAt <= prevUpdatedAt)) {
		unchanged = true
	}
	now := s.subscriptionNow().Unix()
	writeJSON(w, http.StatusOK, subscriptionRefreshResponse{
		Item:            s.subscriptionItemOf(updated, u.ID, now),
		ServerTime:      now,
		CooldownSeconds: cooldownSec,
		Unchanged:       unchanged,
	})
}

func (s *Server) evalDevinRefreshResult(ownerID int64, expectedAccountKey string, prevUpdatedAt int64, q quotaInfo, accKey string, err error) (string, bool, error) {
	if err != nil {
		return "", false, err
	}
	if !q.Known {
		s.subRefreshErrors.clear(ownerID, "devin", expectedAccountKey)
		return expectedAccountKey, true, nil
	}
	if !strings.HasPrefix(expectedAccountKey, "host:") && accKey != expectedAccountKey {
		return "", false, errSubscriptionAccountChanged
	}
	unchanged := q.UpdatedAt <= prevUpdatedAt
	return accKey, unchanged, nil
}

func (s *Server) refreshSubscriptionOnSession(ctx context.Context, sess *term.Session, provider, expectedAccountKey string, prevUpdatedAt int64) (string, bool, error) {
	now := s.subscriptionNow()
	switch provider {
	case "agy":
		q, throttled, nextAt, err := s.readAgyQuotaOnDemand(ctx, sess, nil)
		if throttled {
			return "", false, &agyThrottledError{nextAt: nextAt}
		}
		if err != nil {
			return "", false, err
		}
		if !q.Known {
			return "", false, errors.New("antigravity quota unavailable")
		}
		return expectedAccountKey, false, nil

	case "opencode":
		k, err := s.fetchOpenCodeQuota(ctx, sess, expectedAccountKey)
		return k, false, err

	case "claude":
		readClaude := func() (quotaInfo, string, bool, error) {
			res, err := sshx.Exec(ctx, sess.Client(), quotaReadCommand(), quotaReadMax, sshx.ExecOptions{})
			if err != nil {
				return quotaInfo{}, "", false, err
			}
			q, signedIn, ok := quotaOfConfig(res.Out, s.subscriptionNow())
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
		saveClaude := func(q quotaInfo, accUUID string, signedIn bool) {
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
		}

		q, accUUID, signedIn, err := readClaude()
		if err != nil {
			return "", false, err
		}
		if !accountMatches(accUUID, signedIn) {
			recordOtherAccount(q, accUUID, signedIn)
			return "", false, errSubscriptionAccountChanged
		}
		// Respect Claude Code's 15-minute minimum cadence both in gateway memory
		// and on-host (~/.cache/corral/usage-asked) before invoking `claude -p /usage`.
		old := !q.Known || q.UpdatedAt <= 0 || now.Unix()-q.UpdatedAt >= int64(quotaEvery/time.Second)
		if signedIn && old && s.quotaRuns.due(fmt.Sprintf("%d\x00%d", sess.OwnerID, sess.HostID), now) {
			claudePID := s.convos.claudePID(sess.ID, "")
			_, execErr := sshx.Exec(ctx, sess.Client(), quotaRefreshCommand(claudePID), 4<<10, sshx.ExecOptions{})
			if execErr != nil {
				if q.Known && q.UpdatedAt > 0 && q.UpdatedAt > prevUpdatedAt {
					saveClaude(q, accUUID, signedIn)
				}
				return "", false, execErr
			}
			q2, acc2, signedIn2, err2 := readClaude()
			if err2 != nil {
				if q.Known && q.UpdatedAt > 0 && q.UpdatedAt > prevUpdatedAt {
					saveClaude(q, accUUID, signedIn)
				}
				return "", false, err2
			}
			q, accUUID, signedIn = q2, acc2, signedIn2
		}
		if !accountMatches(accUUID, signedIn) {
			recordOtherAccount(q, accUUID, signedIn)
			return "", false, errSubscriptionAccountChanged
		}
		// If the cache lacks a collection timestamp (UpdatedAt == 0), treat it as
		// unchanged so we never report a timestamp-less cache as newly updated.
		if !q.Known || q.UpdatedAt <= 0 {
			if q.Known && prevUpdatedAt <= 0 {
				saveClaude(q, accUUID, signedIn)
			}
			return expectedAccountKey, true, nil
		}
		unchanged := prevUpdatedAt > 0 && q.UpdatedAt <= prevUpdatedAt
		saveClaude(q, accUUID, signedIn)
		return expectedAccountKey, unchanged, nil
	default:
		return "", false, errors.New("unsupported provider")
	}
}
