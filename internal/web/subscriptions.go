package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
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
	case errors.Is(err, errSubscriptionSignedOut):
		return "signed_out"
	case errors.Is(err, errOpenCodeNotRunning):
		return "opencode_not_running"
	case errors.Is(err, errOpenCodeUnsupported):
		return "opencode_unsupported"
	default:
		return "refresh_failed"
	}
}

var (
	errSubscriptionAccountChanged = errors.New("subscription account changed on host")
	errSubscriptionSignedOut      = errors.New("subscription is signed out on host")
)

type agyThrottledError struct {
	nextAt time.Time
}

func (e *agyThrottledError) Error() string { return "antigravity quota rate limited" }

type subscriptionItem struct {
	Provider        string                   `json:"provider"`
	AccountKey      string                   `json:"account_key"`
	AccountLabel    string                   `json:"account_label,omitempty"`
	Plan            string                   `json:"plan,omitempty"`
	HostID          int64                    `json:"host_id"`
	HostName        string                   `json:"host_name"`
	Hosts           []store.SubscriptionHost `json:"hosts"`
	Quota           quotaInfo                `json:"quota"`
	UpdatedAt       int64                    `json:"updated_at"`
	SeenAt          int64                    `json:"seen_at"`
	ActiveOnHost    bool                     `json:"active_on_host,omitempty"`
	CanRefresh      bool                     `json:"can_refresh"`
	RefreshReason   string                   `json:"refresh_reason,omitempty"`
	RefreshError    string                   `json:"refresh_error,omitempty"` // error code from latest background refresh attempt
	NextRefreshAt   int64                    `json:"next_refresh_at,omitempty"`
	Refreshing      bool                     `json:"refreshing,omitempty"` // true while an on-demand background refresh is in flight
	Hidden          bool                     `json:"hidden,omitempty"`
	HiddenAt        int64                    `json:"hidden_at,omitempty"`
	HiddenUpdatedAt int64                    `json:"hidden_updated_at,omitempty"`
}

type subscriptionHiddenRequest struct {
	Provider   string `json:"provider"`
	AccountKey string `json:"account_key"`
	Hidden     bool   `json:"hidden"`
}

type subscriptionHiddenResponse struct {
	Item       subscriptionItem `json:"item"`
	ServerTime int64            `json:"server_time"`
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
// quota snapshots and caches per-(owner, host) sign-out watermarks so repeated
// conversation polls do not hammer SQLite or resurrect pruned snapshots from
// historical rollout logs.
type codexQuotaRecorded struct {
	mu          sync.Mutex
	last        map[string]string
	signedOutAt map[string]int64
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

func (c *codexQuotaRecorded) getSignedOut(key string) (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.signedOutAt == nil {
		return 0, false
	}
	ts, ok := c.signedOutAt[key]
	return ts, ok
}

func (c *codexQuotaRecorded) setSignedOut(key string, ts int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.signedOutAt == nil {
		c.signedOutAt = map[string]int64{}
	}
	if len(c.signedOutAt) > 256 {
		clear(c.signedOutAt)
	}
	c.signedOutAt[key] = ts
}

func (c *codexQuotaRecorded) clearSignedOutIf(key string, prev int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.signedOutAt == nil {
		return
	}
	if cur, ok := c.signedOutAt[key]; ok && cur == prev {
		c.signedOutAt[key] = 0
	}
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
func (s *Server) recordSubscriptionSnapshot(ownerID int64, provider, accountKey, accountLabel string, hostID int64, hostName string, q quotaInfo) error {
	if s.store == nil || ownerID <= 0 || provider == "" || accountKey == "" || !q.Known {
		return nil
	}
	quotaBytes, err := json.Marshal(q)
	if err != nil {
		return err
	}
	now := s.subscriptionNow().Unix()
	updatedAt := q.UpdatedAt
	if updatedAt <= 0 {
		updatedAt = now
	}
	label := strings.TrimSpace(accountLabel)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.store.UpsertSubscriptionSnapshot(ctx, store.SubscriptionSnapshot{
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
// rollout log when its values or timestamp change, refusing historical logs at
// or before a recorded sign-out watermark for the host.
func (s *Server) recordCodexQuotaSnapshot(sess *term.Session, q *convo.Quota) {
	if sess == nil || q == nil {
		return
	}
	qi := quotaInfoFromConvo(q)
	if !qi.Known {
		return
	}
	key := fmt.Sprintf("%d\x00%d", sess.OwnerID, sess.HostID)
	signedOutAt, loaded := s.codexQuotaSeen.getSignedOut(key)
	if !loaded && s.store != nil {
		rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
		dbTS, err := s.store.GetSubscriptionHostSignedOutAt(rctx, sess.OwnerID, sess.HostID, "codex")
		rcancel()
		if err == nil {
			signedOutAt = dbTS
			s.codexQuotaSeen.setSignedOut(key, dbTS)
		}
	}
	if signedOutAt > 0 && qi.UpdatedAt <= signedOutAt {
		return
	}
	sig := fmt.Sprintf("%d|%s|%v|%v", qi.UpdatedAt, qi.Plan, qi.FiveHour, qi.Weekly)
	if !s.codexQuotaSeen.changed(key, sig) {
		return
	}
	if err := s.recordSubscriptionSnapshot(sess.OwnerID, "codex", fmt.Sprintf("host:%d", sess.HostID), "", sess.HostID, sess.HostName, qi); err == nil && signedOutAt > 0 {
		// UpsertSubscriptionSnapshot atomically checks and clears signed_out_at
		// inside the SQLite transaction; only clear the in-memory cache if no
		// concurrent sign-out has advanced it beyond signedOutAt.
		s.codexQuotaSeen.clearSignedOutIf(key, signedOutAt)
	}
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

func (s *Server) findRunningSessionForAgyAccount(ownerID int64, sn *store.SubscriptionSnapshot, hostAuths map[int64]*store.AgyHostAuthState) *term.Session {
	if s.terms == nil || sn == nil {
		return nil
	}
	if sn.Provider == "agy" && strings.HasPrefix(sn.AccountKey, "acct:") && len(hostAuths) > 0 {
		email := agyEmailFromAccountKey(sn.AccountKey)
		tryIfActive := func(hid int64) *term.Session {
			if hid <= 0 {
				return nil
			}
			st := hostAuths[hid]
			if st == nil || st.SignedOut || !strings.EqualFold(st.ActiveEmail, email) {
				return nil
			}
			for _, sess := range s.terms.Running(ownerID, hid) {
				if sess.State() == term.StateRunning {
					return sess
				}
			}
			return nil
		}
		if sess := tryIfActive(sn.HostID); sess != nil {
			return sess
		}
		for _, h := range sn.Hosts {
			if h.HostID == sn.HostID {
				continue
			}
			if sess := tryIfActive(h.HostID); sess != nil {
				return sess
			}
		}
	}
	return s.findRunningSessionForHosts(ownerID, sn.HostID, sn.Hosts)
}

func (s *Server) subscriptionItemOf(sn *store.SubscriptionSnapshot, ownerID, now int64) subscriptionItem {
	var hostAuths map[int64]*store.AgyHostAuthState
	if sn != nil && sn.Provider == "agy" && s.store != nil {
		rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
		hostAuths, _ = s.store.ListAgyHostAuthStates(rctx, ownerID)
		rcancel()
	}
	return s.subscriptionItemOfWithAuths(sn, ownerID, now, hostAuths)
}

func (s *Server) subscriptionItemOfWithAuths(sn *store.SubscriptionSnapshot, ownerID, now int64, hostAuths map[int64]*store.AgyHostAuthState) subscriptionItem {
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
		} else if sn.Provider == "agy" && strings.HasPrefix(sn.AccountKey, "acct:") {
			label = agyEmailFromAccountKey(sn.AccountKey)
		} else {
			label = shortAccountLabel(sn.AccountKey)
		}
	}
	item := subscriptionItem{
		Provider:        sn.Provider,
		AccountKey:      sn.AccountKey,
		AccountLabel:    label,
		Plan:            sn.Plan,
		HostID:          sn.HostID,
		HostName:        sn.HostName,
		Hosts:           sn.Hosts,
		Quota:           q,
		UpdatedAt:       sn.UpdatedAt,
		SeenAt:          sn.SeenAt,
		Hidden:          sn.HiddenAt > 0,
		HiddenAt:        sn.HiddenAt,
		HiddenUpdatedAt: sn.HiddenUpdatedAt,
	}
	cooldownSec := int64(subscriptionCooldownFor(sn.Provider) / time.Second)
	effectiveLastRefresh := sn.LastRefreshAt
	targetHostID := sn.HostID
	var runningSess *term.Session
	if sn.Provider == "agy" {
		runningSess = s.findRunningSessionForAgyAccount(ownerID, sn, hostAuths)
	} else {
		runningSess = s.findRunningSessionForHosts(ownerID, sn.HostID, sn.Hosts)
	}
	if runningSess != nil {
		targetHostID = runningSess.HostID
	}
	isAgyAcct := sn.Provider == "agy" && strings.HasPrefix(sn.AccountKey, "acct:")
	if (sn.Provider == "opencode" || (sn.Provider == "agy" && !isAgyAcct) || sn.Provider == "devin") && s.store != nil && targetHostID > 0 {
		rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
		if hostLast, err := s.store.GetSubscriptionHostRefreshAt(rctx, ownerID, targetHostID, sn.Provider); err == nil && hostLast > effectiveLastRefresh {
			effectiveLastRefresh = hostLast
		}
		rcancel()
	}
	var nextRefreshSec int64
	if sn.Provider == "agy" {
		if sn.UpdatedAt > effectiveLastRefresh {
			effectiveLastRefresh = sn.UpdatedAt
		}
		if isAgyAcct && targetHostID > 0 {
			if s.store != nil {
				rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
				if acctLast, err := s.store.GetAgyAccountRefreshAt(rctx, ownerID, targetHostID, sn.AccountKey); err == nil && acctLast > effectiveLastRefresh {
					effectiveLastRefresh = acctLast
				}
				if capNext, err := s.store.GetAgyHostDistinctRefreshCapNextAt(rctx, ownerID, targetHostID, sn.AccountKey, cooldownSec, agyMaxDistinctAccountsPerWindow); err == nil && capNext > nextRefreshSec {
					nextRefreshSec = capNext
				}
				rcancel()
			}
			cacheKey := agyQuotaCacheKey(ownerID, targetHostID, sn.AccountKey)
			if memLast := s.agyQuota.lastRun(cacheKey); !memLast.IsZero() && memLast.Unix() > effectiveLastRefresh {
				effectiveLastRefresh = memLast.Unix()
			}
			if memNext := s.agyQuota.nextAllowed(cacheKey, time.Unix(now, 0)); !memNext.IsZero() && memNext.Unix() > nextRefreshSec {
				nextRefreshSec = memNext.Unix()
			}
		} else if targetHostID > 0 {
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
	if effectiveLastRefresh > 0 && effectiveLastRefresh+cooldownSec > nextRefreshSec {
		nextRefreshSec = effectiveLastRefresh + cooldownSec
	}
	if nextRefreshSec > now {
		item.NextRefreshAt = nextRefreshSec
	}
	switch sn.Provider {
	case "codex":
		item.CanRefresh = false
		item.RefreshReason = "passive_only"
	case "agy":
		activeOnHost, knownInactive := agySnapshotActiveState(sn, hostAuths)
		item.ActiveOnHost = activeOnHost
		if knownInactive {
			item.CanRefresh = false
			item.RefreshReason = "account_inactive"
		} else if runningSess != nil {
			item.CanRefresh = true
		} else {
			item.CanRefresh = false
			item.RefreshReason = "host_offline"
		}
	case "claude", "opencode", "devin":
		if runningSess != nil {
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

// refreshStaleAgyOnSubscriptionsView reports host IDs and account keys with an
// in-flight Antigravity refresh and starts non-blocking on-demand refreshes
// strictly for online hosts whose active account's cached snapshot is missing
// (with an active agy pane) or older than 15 minutes, subject to gateway memory
// and SQLite cooldowns. Never waits for SSH.
func (s *Server) refreshStaleAgyOnSubscriptionsView(
	ctx context.Context,
	ownerID int64,
	snaps []*store.SubscriptionSnapshot,
	hostAuths map[int64]*store.AgyHostAuthState,
	nowTime time.Time,
) (map[int64]bool, map[string]bool) {
	if s.terms == nil {
		return nil, nil
	}
	var refreshingHosts map[int64]bool
	var refreshingAccts map[string]bool
	markRefreshing := func(hid int64, accKey string) {
		if refreshingHosts == nil {
			refreshingHosts = map[int64]bool{}
		}
		refreshingHosts[hid] = true
		if strings.HasPrefix(accKey, "acct:") {
			if refreshingAccts == nil {
				refreshingAccts = map[string]bool{}
			}
			refreshingAccts[accKey] = true
		}
	}
	activeAccountForHost := func(hid int64) (accKey string, signedOut bool) {
		if st := hostAuths[hid]; st != nil {
			if st.SignedOut {
				return "", true
			}
			if e := cleanAgyEmail(st.ActiveEmail); e != "" {
				return agyAccountKey(e), false
			}
		}
		return fmt.Sprintf("host:%d", hid), false
	}

	checkedInFlight := map[int64]bool{}
	checkInFlight := func(hid int64) {
		if hid <= 0 || checkedInFlight[hid] {
			return
		}
		checkedInFlight[hid] = true
		accKey, _ := activeAccountForHost(hid)
		if accKey != "" && s.agyQuota.isInFlight(agyQuotaCacheKey(ownerID, hid, accKey)) {
			markRefreshing(hid, accKey)
			return
		}
		if s.agyQuota.isInFlight(fmt.Sprintf("%d\x00%d", ownerID, hid)) {
			markRefreshing(hid, "")
		}
	}
	for _, sn := range snaps {
		if sn.Provider != "agy" || sn.HiddenAt > 0 {
			continue
		}
		checkInFlight(sn.HostID)
		for _, h := range sn.Hosts {
			checkInFlight(h.HostID)
		}
		if strings.HasPrefix(sn.AccountKey, "acct:") {
			if sn.HostID > 0 && s.agyQuota.isInFlight(agyQuotaCacheKey(ownerID, sn.HostID, sn.AccountKey)) {
				markRefreshing(sn.HostID, sn.AccountKey)
			}
			for _, h := range sn.Hosts {
				if h.HostID > 0 && s.agyQuota.isInFlight(agyQuotaCacheKey(ownerID, h.HostID, sn.AccountKey)) {
					markRefreshing(h.HostID, sn.AccountKey)
				}
			}
		}
	}
	hiddenAgyHosts := map[int64]bool{}
	visibleAgyHosts := map[int64]bool{}
	for _, sn := range snaps {
		if sn.Provider != "agy" {
			continue
		}
		if sn.HiddenAt > 0 {
			if sn.HostID > 0 {
				hiddenAgyHosts[sn.HostID] = true
			}
			for _, h := range sn.Hosts {
				if h.HostID > 0 {
					hiddenAgyHosts[h.HostID] = true
				}
			}
		} else {
			if sn.HostID > 0 {
				visibleAgyHosts[sn.HostID] = true
			}
			for _, h := range sn.Hosts {
				if h.HostID > 0 {
					visibleAgyHosts[h.HostID] = true
				}
			}
		}
	}
	runningAll := s.terms.RunningAll()
	for _, sess := range runningAll {
		if sess.OwnerID == ownerID && sess.State() == term.StateRunning && sess.HostID > 0 {
			if hiddenAgyHosts[sess.HostID] && !visibleAgyHosts[sess.HostID] {
				continue
			}
			checkInFlight(sess.HostID)
		}
	}
	nowSec := nowTime.Unix()
	agyCooldownSec := int64(agyQuotaEvery / time.Second)
	freshAccountKeys := map[string]bool{}
	freshLegacyHosts := map[int64]bool{}
	for _, sn := range snaps {
		if sn.Provider != "agy" || sn.HiddenAt > 0 {
			continue
		}
		if sn.UpdatedAt > 0 && nowSec-sn.UpdatedAt < agyCooldownSec {
			freshAccountKeys[sn.AccountKey] = true
			if !strings.HasPrefix(sn.AccountKey, "acct:") {
				if sn.HostID > 0 {
					freshLegacyHosts[sn.HostID] = true
				}
				for _, h := range sn.Hosts {
					if h.HostID > 0 {
						freshLegacyHosts[h.HostID] = true
					}
				}
			}
		}
	}

	hostNeedsRefresh := func(hid int64) (accKey string, needed bool) {
		ak, signedOut := activeAccountForHost(hid)
		if signedOut {
			return "", false
		}
		if strings.HasPrefix(ak, "acct:") {
			if freshAccountKeys[ak] {
				return ak, false
			}
			return ak, true
		}
		if freshLegacyHosts[hid] {
			return ak, false
		}
		return ak, true
	}

	targets := map[int64]*term.Session{}
	probeOnlyHosts := map[int64]*term.Session{}
	for _, sn := range snaps {
		if sn.Provider != "agy" || sn.HiddenAt > 0 {
			continue
		}
		if sess := s.findRunningSessionForAgyAccount(ownerID, sn, hostAuths); sess != nil {
			if _, needed := hostNeedsRefresh(sess.HostID); needed {
				targets[sess.HostID] = sess
			} else {
				probeOnlyHosts[sess.HostID] = sess
			}
		}
	}
	for _, sess := range runningAll {
		if sess.OwnerID != ownerID || sess.State() != term.StateRunning || sess.HostID <= 0 {
			continue
		}
		if hiddenAgyHosts[sess.HostID] && !visibleAgyHosts[sess.HostID] {
			continue
		}
		if !s.sessionHasAgyPane(sess.ID) {
			continue
		}
		if _, needed := hostNeedsRefresh(sess.HostID); needed {
			if targets[sess.HostID] == nil {
				targets[sess.HostID] = sess
			}
		} else if probeOnlyHosts[sess.HostID] == nil {
			probeOnlyHosts[sess.HostID] = sess
		}
	}

	// Best-effort non-blocking auth probe on fresh/signed-out hosts so switching
	// accounts on a host is detected without blocking GET /api/subscriptions.
	for hid, sess := range probeOnlyHosts {
		if targets[hid] != nil || s.closed.Load() {
			continue
		}
		hostKey := fmt.Sprintf("%d\x00%d", ownerID, hid)
		if !s.agyAuthProbe.tryStartAsync(hostKey) {
			continue
		}
		runSess := sess
		go func() {
			defer s.agyAuthProbe.finishAsync(hostKey)
			pctx, pcancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer pcancel()
			_, newAuth := s.probeAgyHostAuth(pctx, runSess, "", 0, false)
			if newAuth != nil && !newAuth.SignedOut && newAuth.ActiveEmail != "" {
				newKey := agyAccountKey(newAuth.ActiveEmail)
				if !freshAccountKeys[newKey] {
					s.startAgyQuotaAsyncForAccount(pctx, runSess, newKey)
				}
			}
		}()
	}

	if len(targets) == 0 {
		return refreshingHosts, refreshingAccts
	}
	for _, sess := range targets {
		accKey, needed := hostNeedsRefresh(sess.HostID)
		if !needed {
			continue
		}
		cacheKey := agyQuotaCacheKey(ownerID, sess.HostID, accKey)
		if s.agyQuota.isInFlight(cacheKey) {
			markRefreshing(sess.HostID, accKey)
			continue
		}
		if !s.agyQuota.nextAllowed(cacheKey, nowTime).IsZero() {
			continue
		}
		if s.store != nil {
			rctx, rcancel := context.WithTimeout(ctx, 2*time.Second)
			blocked := false
			if strings.HasPrefix(accKey, "acct:") {
				if acctLast, herr := s.store.GetAgyAccountRefreshAt(rctx, ownerID, sess.HostID, accKey); herr == nil && acctLast > 0 && nowSec-acctLast < agyCooldownSec {
					blocked = true
				}
				if !blocked {
					if capNext, cerr := s.store.GetAgyHostDistinctRefreshCapNextAt(rctx, ownerID, sess.HostID, accKey, agyCooldownSec, agyMaxDistinctAccountsPerWindow); cerr == nil && capNext > nowSec {
						blocked = true
					}
				}
			} else {
				if hostLast, herr := s.store.GetSubscriptionHostRefreshAt(rctx, ownerID, sess.HostID, "agy"); herr == nil && hostLast > 0 && nowSec-hostLast < agyCooldownSec {
					blocked = true
				}
			}
			rcancel()
			if blocked {
				continue
			}
		}
		if s.startAgyQuotaAsyncForAccount(ctx, sess, accKey) {
			markRefreshing(sess.HostID, accKey)
		}
	}
	return refreshingHosts, refreshingAccts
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
	if provider == "agy" && strings.HasPrefix(accountKey, "acct:") && targetHostID > 0 {
		acctAllowed, acctRetry, acctNextAt, aerr := s.store.TryClaimAgyAccountRefresh(ctx, ownerID, targetHostID, accountKey, cooldownSec, agyMaxDistinctAccountsPerWindow)
		if aerr != nil {
			rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = s.store.ResetSubscriptionRefresh(rctx, ownerID, provider, accountKey, claimedAt, prevRefreshAt)
			rcancel()
			return false, 0, 0, 0, false, aerr
		}
		if !acctAllowed {
			rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = s.store.ResetSubscriptionRefresh(rctx, ownerID, provider, accountKey, claimedAt, prevRefreshAt)
			rcancel()
			return false, acctRetry, acctNextAt, 0, true, nil
		}
		return true, 0, nextAt, claimedAt, false, nil
	}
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
		if sn.Provider != "opencode" || sn.HiddenAt > 0 {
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
					if errors.Is(err, errSubscriptionSignedOut) {
						s.subRefreshErrors.clear(ownerID, "opencode", accountKey)
					} else if !errors.Is(err, context.Canceled) {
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
		if sn.Provider != "devin" || sn.HiddenAt > 0 {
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
					_ = s.store.PromoteSubscriptionPlaceholder(dctx, runSess.OwnerID, "devin", expKey, accKey)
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

func (s *Server) sweepClaudeLogoutOnSubscriptionsView(ownerID int64, snaps []*store.SubscriptionSnapshot, nowTime time.Time) map[int64]bool {
	if s.terms == nil || s.store == nil || s.subscriptionRefreshFn != nil {
		return nil
	}
	var refreshing map[int64]bool
	markRefreshing := func(hid int64) {
		if refreshing == nil {
			refreshing = map[int64]bool{}
		}
		refreshing[hid] = true
	}
	targets := map[int64]*term.Session{}
	for _, sn := range snaps {
		if sn.Provider != "claude" || sn.HiddenAt > 0 {
			continue
		}
		checkHost := func(hid int64) {
			if hid <= 0 {
				return
			}
			hostKey := fmt.Sprintf("%d\x00%d", ownerID, hid)
			if s.claudeAuthSweep.isInFlight(hostKey) {
				markRefreshing(hid)
			}
			for _, sess := range s.terms.Running(ownerID, hid) {
				if sess.State() == term.StateRunning {
					targets[hid] = sess
					break
				}
			}
		}
		checkHost(sn.HostID)
		for _, h := range sn.Hosts {
			checkHost(h.HostID)
		}
	}
	for hid, sess := range targets {
		if refreshing[hid] {
			continue
		}
		hostKey := fmt.Sprintf("%d\x00%d", ownerID, hid)
		runSess := sess
		if s.claudeAuthSweep.startAsync(hostKey, nowTime, func(fctx context.Context) {
			if s.checkClaudeSignedOut(fctx, runSess) {
				pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
				_, _ = s.store.PruneSubscriptionHost(pctx, ownerID, "claude", runSess.HostID)
				pcancel()
			}
		}) {
			markRefreshing(hid)
		}
	}
	return refreshing
}

func (s *Server) sweepCodexLogoutOnSubscriptionsView(ownerID int64, snaps []*store.SubscriptionSnapshot, nowTime time.Time) {
	if s.terms == nil || s.store == nil || s.subscriptionRefreshFn != nil {
		return
	}
	targets := map[int64]*term.Session{}
	for _, sn := range snaps {
		if sn.Provider != "codex" || sn.HiddenAt > 0 {
			continue
		}
		checkHost := func(hid int64) {
			if hid <= 0 {
				return
			}
			for _, sess := range s.terms.Running(ownerID, hid) {
				if sess.State() == term.StateRunning {
					targets[hid] = sess
					break
				}
			}
		}
		checkHost(sn.HostID)
		for _, h := range sn.Hosts {
			checkHost(h.HostID)
		}
	}
	for hid, sess := range targets {
		hostKey := fmt.Sprintf("%d\x00%d", ownerID, hid)
		runSess := sess
		s.codexAuthSweep.startAsync(hostKey, nowTime, func(fctx context.Context) {
			if s.checkCodexSignedOut(fctx, runSess) {
				pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
				if watermark, _, err := s.store.PruneCodexHostOnSignOut(pctx, ownerID, runSess.HostID, s.subscriptionNow().Unix()); err == nil {
					s.codexQuotaSeen.setSignedOut(hostKey, watermark)
				}
				pcancel()
			}
		})
	}
}

func (s *Server) subscriptionDoneGen() [4]uint64 {
	return [4]uint64{
		s.agyQuota.doneGen.Load(),
		s.opencodeRefresh.doneGen.Load(),
		s.devinQuota.doneGen.Load(),
		s.claudeAuthSweep.doneGen.Load(),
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
		hostAuths              map[int64]*store.AgyHostAuthState
		nowTime                time.Time
		refreshingAgyHosts     map[int64]bool
		refreshingAgyAccounts  map[string]bool
		refreshingOpenCodeKeys map[string]bool
		refreshingDevinHosts   map[int64]bool
		refreshingClaudeHosts  map[int64]bool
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
		hostAuths, _ = s.store.ListAgyHostAuthStates(r.Context(), u.ID)
		nowTime = s.subscriptionNow()
		refreshingAgyHosts, refreshingAgyAccounts = s.refreshStaleAgyOnSubscriptionsView(r.Context(), u.ID, snaps, hostAuths, nowTime)
		refreshingOpenCodeKeys = s.refreshStaleOpenCodeOnSubscriptionsView(r.Context(), u.ID, snaps, nowTime)
		refreshingDevinHosts = s.refreshDevinOnSubscriptionsView(r.Context(), u.ID, snaps, nowTime)
		refreshingClaudeHosts = s.sweepClaudeLogoutOnSubscriptionsView(u.ID, snaps, nowTime)
		s.sweepCodexLogoutOnSubscriptionsView(u.ID, snaps, nowTime)
		if s.subscriptionDoneGen() == genBefore {
			forceRefreshing = false
			break
		}
		forceRefreshing = true
	}
	now := nowTime.Unix()
	items := make([]subscriptionItem, 0, len(snaps))
	for _, sn := range snaps {
		item := s.subscriptionItemOfWithAuths(sn, u.ID, now, hostAuths)
		if sn.HiddenAt == 0 {
			switch sn.Provider {
			case "agy":
				if strings.HasPrefix(sn.AccountKey, "acct:") {
					if refreshingAgyAccounts[sn.AccountKey] {
						item.Refreshing = true
					}
				} else if hostSetMatches(refreshingAgyHosts, sn.HostID, sn.Hosts) {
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
			case "claude":
				if hostSetMatches(refreshingClaudeHosts, sn.HostID, sn.Hosts) {
					item.Refreshing = true
				}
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
		Refreshing:      forceRefreshing || len(refreshingAgyHosts) > 0 || len(refreshingAgyAccounts) > 0 || len(refreshingOpenCodeKeys) > 0 || len(refreshingDevinHosts) > 0 || len(refreshingClaudeHosts) > 0,
	})
}

// POST /api/subscriptions/hidden — hides or unhides a subscription snapshot
// owned by the signed-in user.
func (s *Server) apiSetSubscriptionHidden(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var req subscriptionHiddenRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	req.Provider = strings.TrimSpace(req.Provider)
	req.AccountKey = strings.TrimSpace(req.AccountKey)
	if req.Provider == "" || req.AccountKey == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "provider and account_key are required")
		return
	}
	updated, err := s.store.SetSubscriptionHidden(r.Context(), u.ID, req.Provider, req.AccountKey, req.Hidden)
	if errors.Is(err, store.ErrNotFound) && req.Provider == "opencode" && strings.HasPrefix(req.AccountKey, "host:") {
		if hid, perr := strconv.ParseInt(strings.TrimPrefix(req.AccountKey, "host:"), 10, 64); perr == nil && hid > 0 {
			if snaps, lerr := s.store.ListSubscriptionSnapshots(r.Context(), u.ID); lerr == nil {
				var matchedKey string
				matchCount := 0
				for _, sn := range snaps {
					if sn.Provider != "opencode" || !strings.HasPrefix(sn.AccountKey, "ws:") {
						continue
					}
					found := sn.HostID == hid
					if !found {
						for _, h := range sn.Hosts {
							if h.HostID == hid {
								found = true
								break
							}
						}
					}
					if found {
						matchedKey = sn.AccountKey
						matchCount++
					}
				}
				if matchCount == 1 {
					updated, err = s.store.SetSubscriptionHidden(r.Context(), u.ID, req.Provider, matchedKey, req.Hidden)
				}
			}
		}
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "subscription not found")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	action := "subscription.unhide"
	if req.Hidden {
		action = "subscription.hide"
	}
	s.audit(r, action, updated.HostName, map[string]any{
		"provider": updated.Provider,
		"account":  updated.AccountKey,
	})
	now := s.subscriptionNow().Unix()
	writeJSON(w, http.StatusOK, subscriptionHiddenResponse{
		Item:       s.subscriptionItemOf(updated, u.ID, now),
		ServerTime: now,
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

	var hostAuths map[int64]*store.AgyHostAuthState
	if req.Provider == "agy" && s.store != nil {
		hostAuths, _ = s.store.ListAgyHostAuthStates(r.Context(), u.ID)
	}
	var sess *term.Session
	if s.subscriptionRefreshFn == nil {
		if req.Provider == "agy" {
			sess = s.findRunningSessionForAgyAccount(u.ID, sn, hostAuths)
		} else {
			sess = s.findRunningSessionForHosts(u.ID, sn.HostID, sn.Hosts)
		}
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
		// Antigravity is strictly capped at once every 15 minutes per account
		// (and at most 3 distinct accounts per host per 15 minutes) across all
		// triggers (popover, Subscriptions open, manual Refresh, and memory).
		if req.Provider == "agy" {
			var nextSec int64
			if sn.UpdatedAt > 0 && nowSec-sn.UpdatedAt < cooldownSec {
				nextSec = sn.UpdatedAt + cooldownSec
			}
			if targetHostID > 0 {
				cacheKey := agyQuotaCacheKey(u.ID, targetHostID, req.AccountKey)
				if memNext := s.agyQuota.nextAllowed(cacheKey, nowTime); !memNext.IsZero() && memNext.Unix() > nextSec {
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
						_ = s.store.PromoteSubscriptionPlaceholder(rctx, sess.OwnerID, "devin", req.AccountKey, accKey)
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
			// Never release OpenCode or Devin cooldowns on account_changed; Claude
			// and agy release the requested account's claim (for agy, the host's
			// actual account already had its fresh snapshot & cooldown recorded).
			if req.Provider != "opencode" && req.Provider != "devin" && !joined {
				rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = s.store.ResetSubscriptionRefresh(rctx, u.ID, req.Provider, req.AccountKey, claimedAt, prevRefreshAt)
				if req.Provider == "agy" && strings.HasPrefix(req.AccountKey, "acct:") && targetHostID > 0 {
					_ = s.store.ResetAgyAccountRefresh(rctx, u.ID, targetHostID, req.AccountKey, claimedAt, 0)
				}
				rcancel()
			}
			writeError(w, http.StatusConflict, "account_changed", "another account is currently signed in on this host")
			return
		}
		if errors.Is(refreshErr, errSubscriptionSignedOut) {
			writeError(w, http.StatusConflict, "signed_out", "this subscription is signed out on the host")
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
		q, throttled, nextAt, err := s.readAgyQuotaOnDemandForAccount(ctx, sess, expectedAccountKey, nil)
		if throttled {
			return "", false, &agyThrottledError{nextAt: nextAt}
		}
		if err != nil {
			return "", false, err
		}
		if !q.Known {
			return "", false, errors.New("antigravity quota unavailable")
		}
		if q.Account != "" {
			if actualKey := agyAccountKey(q.Account); actualKey != "" {
				return actualKey, false, nil
			}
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
		if !signedIn && accUUID == "" && s.checkClaudeSignedOut(ctx, sess) {
			if s.store != nil {
				pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
				_, _ = s.store.PruneSubscriptionHost(pctx, sess.OwnerID, "claude", sess.HostID)
				pcancel()
			}
			return "", false, errSubscriptionSignedOut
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
		if !signedIn && accUUID == "" && s.checkClaudeSignedOut(ctx, sess) {
			if s.store != nil {
				pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
				_, _ = s.store.PruneSubscriptionHost(pctx, sess.OwnerID, "claude", sess.HostID)
				pcancel()
			}
			return "", false, errSubscriptionSignedOut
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
