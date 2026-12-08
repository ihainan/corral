package auth

import (
	"context"
	"hash/fnv"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Login failure backoff and distributed-attack protection parameters.
// These constants are documented in docs/security.md.
const (
	// FreeAttempts is the number of failed sign-ins for a (username, IP) pair
	// before exponential lockout starts for that IP.
	FreeAttempts = 5
	// MaxLockout caps exponential backoff per (username, IP): 1m, 2m, 4m, 8m, 15m.
	MaxLockout = 15 * time.Minute
	// FailureDecayWindow is the idle period after the last failed sign-in for a
	// (username, IP) pair after which its failure count resets to zero.
	FailureDecayWindow = 15 * time.Minute

	// GlobalFailureWindow is the sliding window over which failed sign-ins for
	// one username across all source IPs are counted.
	GlobalFailureWindow = 15 * time.Minute
	// GlobalDelayThreshold is the number of failed sign-ins for one username
	// across all source IPs within GlobalFailureWindow before login attempts
	// are serialized per username and incur an extra delay (correct passwords
	// from non-locked IPs are never rejected outright by global failures).
	GlobalDelayThreshold = 10
	// GlobalDelayStep is the additional delay added per failure at or above
	// GlobalDelayThreshold, capped at GlobalDelayMax.
	GlobalDelayStep = 500 * time.Millisecond
	// GlobalDelayMax is the maximum extra delay applied by global protection.
	GlobalDelayMax = 3 * time.Second
	// GlobalSerializeWait is the maximum time a login attempt waits for its turn
	// once per-username verification is serialized; waiting longer returns
	// LockedError without running password verification.
	GlobalSerializeWait = 10 * time.Second

	maxFailureEntries        = 50000
	maxGlobalFailureAccounts = 20000
	maxGlobalFailureHistory  = 64
	lockoutPruneBatch        = 16
	overflowShardCount       = 64
)

func overflowShardIndex(key string, shards int) int {
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	return int(h.Sum64() % uint64(shards))
}

// normalizeUsername folds a username the same way SQLite's COLLATE NOCASE
// matches users.username (trimmed, ASCII A-Z lowered).
func normalizeUsername(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, strings.TrimSpace(name))
}

// normalizeSourceIP returns the canonical bucket key for a client IP address:
// IPv4 addresses (including IPv4-mapped IPv6 addresses such as ::ffff:192.0.2.1)
// keep their full IPv4 address, while IPv6 addresses are masked to their /64
// prefix so cycling addresses within a /64 shares a single failure counter.
func normalizeSourceIP(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		s = s[1 : len(s)-1]
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		addr = addr.Unmap().WithZone("")
		if addr.Is4() {
			return addr.String()
		}
		if p, err := addr.Prefix(64); err == nil {
			return p.Masked().String()
		}
		return addr.String()
	}
	if p, err := netip.ParsePrefix(s); err == nil && p.Addr().Is6() && p.Bits() == 64 {
		return p.Masked().String()
	}
	return s
}

func lockoutDuration(failures int) time.Duration {
	if failures < FreeAttempts {
		return 0
	}
	return min(time.Minute<<min(failures-FreeAttempts, 4), MaxLockout)
}

type failPairKey struct {
	user string
	ip   string
}

func makePairKey(user, ip string) failPairKey {
	return failPairKey{user: user, ip: normalizeSourceIP(ip)}
}

type failPairEntry struct {
	key         failPairKey
	failures    int
	inFlight    int
	lastFail    time.Time
	lockedUntil time.Time
	prev, next  *failPairEntry
	inList      bool
}

type globalFailEntry struct {
	user       string
	times      []time.Time
	prev, next *globalFailEntry
	inList     bool
}

// userGate serializes password verification for one normalized username while
// at least one attempt is active or waiting. It is removed from loginTracker.gates
// as soon as refs drops back to zero.
type userGate struct {
	sem  chan struct{}
	refs int
}

// loginAttempt is a reserved attempt slot for a (username, source) pair.
// Exactly one of fail, succeed, or release must be called; extra calls are no-ops.
type loginAttempt struct {
	tracker    *loginTracker
	key        failPairKey
	entry      *failPairEntry
	isOverflow bool
	done       bool
}

// loginTracker tracks failed sign-ins in memory per (normalized username, source
// bucket) and globally per normalized username, with bounded size, fixed-count
// sharded overflow throttling (never evicting active/locked entries, with stable
// overflow shard assignment across table slot openings), atomic in-flight
// reservation, and amortized O(1) expiration cleanup. Existing and nonexistent
// usernames share the exact same tracking and serialization rules.
type loginTracker struct {
	mu            sync.Mutex
	pairs         map[failPairKey]*failPairEntry
	pairHead      *failPairEntry
	pairTail      *failPairEntry
	overflowPairs [overflowShardCount]failPairEntry

	global         map[string]*globalFailEntry
	globalHead     *globalFailEntry
	globalTail     *globalFailEntry
	overflowGlobal [overflowShardCount][]time.Time

	gates     map[string]*userGate
	maxPairs  int
	maxGlobal int
}

func newLoginTracker() *loginTracker {
	return &loginTracker{
		pairs:     map[failPairKey]*failPairEntry{},
		global:    map[string]*globalFailEntry{},
		gates:     map[string]*userGate{},
		maxPairs:  maxFailureEntries,
		maxGlobal: maxGlobalFailureAccounts,
	}
}

func (t *loginTracker) ensureInitLocked() {
	if t.pairs == nil {
		t.pairs = map[failPairKey]*failPairEntry{}
	}
	if t.global == nil {
		t.global = map[string]*globalFailEntry{}
	}
	if t.gates == nil {
		t.gates = map[string]*userGate{}
	}
}

func (t *loginTracker) isPairExpired(e *failPairEntry, now time.Time) bool {
	if e.inFlight > 0 || e.lockedUntil.After(now) {
		return false
	}
	return e.lastFail.IsZero() || !now.Before(e.lastFail.Add(FailureDecayWindow))
}

func (t *loginTracker) unlinkPairLocked(e *failPairEntry) {
	if !e.inList {
		return
	}
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		t.pairHead = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		t.pairTail = e.prev
	}
	e.prev = nil
	e.next = nil
	e.inList = false
}

func (t *loginTracker) pushPairTailLocked(e *failPairEntry) {
	if e.inList {
		t.unlinkPairLocked(e)
	}
	e.prev = t.pairTail
	e.next = nil
	if t.pairTail != nil {
		t.pairTail.next = e
	} else {
		t.pairHead = e
	}
	t.pairTail = e
	e.inList = true
}

func (t *loginTracker) removePairLocked(k failPairKey, e *failPairEntry) {
	delete(t.pairs, k)
	t.unlinkPairLocked(e)
}

func (t *loginTracker) prunePairsBatchLocked(now time.Time, limit int) {
	cur := t.pairHead
	checked := 0
	for cur != nil && checked < limit {
		next := cur.next
		checked++
		if cur.inFlight > 0 {
			cur = next
			continue
		}
		if t.isPairExpired(cur, now) {
			t.removePairLocked(cur.key, cur)
			cur = next
			continue
		}
		// Entries are appended/moved to the tail in non-decreasing lastFail order,
		// so once we reach an active idle entry the rest are also non-expired.
		break
	}
}

func (t *loginTracker) unlinkGlobalLocked(e *globalFailEntry) {
	if !e.inList {
		return
	}
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		t.globalHead = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		t.globalTail = e.prev
	}
	e.prev = nil
	e.next = nil
	e.inList = false
}

func (t *loginTracker) pushGlobalTailLocked(e *globalFailEntry) {
	if e.inList {
		t.unlinkGlobalLocked(e)
	}
	e.prev = t.globalTail
	e.next = nil
	if t.globalTail != nil {
		t.globalTail.next = e
	} else {
		t.globalHead = e
	}
	t.globalTail = e
	e.inList = true
}

func (t *loginTracker) removeGlobalLocked(user string, e *globalFailEntry) {
	delete(t.global, user)
	t.unlinkGlobalLocked(e)
}

func (t *loginTracker) pruneGlobalBatchLocked(now time.Time, limit int) {
	cutoff := now.Add(-GlobalFailureWindow)
	cur := t.globalHead
	checked := 0
	for cur != nil && checked < limit {
		next := cur.next
		checked++
		if len(cur.times) == 0 || !cur.times[len(cur.times)-1].After(cutoff) {
			t.removeGlobalLocked(cur.user, cur)
			cur = next
			continue
		}
		break
	}
}

func (t *loginTracker) pairLockedUntilLocked(e *failPairEntry, now time.Time) (time.Time, bool) {
	if e == nil {
		return time.Time{}, false
	}
	if e.lockedUntil.After(now) {
		return e.lockedUntil, true
	}
	if e.failures < FreeAttempts {
		if total := e.failures + e.inFlight; total >= FreeAttempts {
			return now.Add(lockoutDuration(total)), true
		}
		return time.Time{}, false
	}
	// Previous lockout window has expired (not yet decayed): allow at most one
	// in-flight check at a time so concurrent attempts cannot bypass the next lock.
	if e.inFlight > 0 {
		return now.Add(lockoutDuration(e.failures + e.inFlight)), true
	}
	return time.Time{}, false
}

func (t *loginTracker) pairOverflowShardLocked(ip string, now time.Time) (shard *failPairEntry, active bool) {
	shard = &t.overflowPairs[overflowShardIndex(ip, overflowShardCount)]
	if t.isPairExpired(shard, now) {
		shard.failures = 0
		shard.lastFail = time.Time{}
		shard.lockedUntil = time.Time{}
	}
	active = shard.inFlight > 0 || shard.failures > 0 || shard.lockedUntil.After(now)
	return shard, active
}

// beginAttempt atomically checks whether (user, ip) is locked or has already
// reached its attempt quota (including in-flight checks) and, if allowed,
// reserves one in-flight slot before password verification runs.
// When the attempt is rejected by a saturated overflow shard rather than an
// individual account's failure lockout, overloaded is true so callers can
// surface overload throttling separately from account lockout.
func (t *loginTracker) beginAttempt(user, ip string, now time.Time) (*loginAttempt, time.Time, bool, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensureInitLocked()
	t.prunePairsBatchLocked(now, lockoutPruneBatch)

	k := makePairKey(user, ip)
	e := t.pairs[k]
	if e != nil && t.isPairExpired(e, now) {
		t.removePairLocked(k, e)
		e = nil
	}

	isOverflow := false
	if e == nil {
		shard, shardActive := t.pairOverflowShardLocked(k.ip, now)
		if shardActive || (t.maxPairs > 0 && len(t.pairs) >= t.maxPairs) {
			e = shard
			isOverflow = true
		}
	}

	if until, locked := t.pairLockedUntilLocked(e, now); locked {
		return nil, until, true, isOverflow
	}

	if e == nil {
		e = &failPairEntry{key: k}
		t.pairs[k] = e
		t.pushPairTailLocked(e)
	}
	e.inFlight++
	return &loginAttempt{
		tracker:    t,
		key:        k,
		entry:      e,
		isOverflow: isOverflow,
	}, time.Time{}, false, false
}

// explicitLockoutUntil reports whether the reserved pair entry has an active
// lockout window at now (ignoring this attempt's own in-flight reservation).
func (a *loginAttempt) explicitLockoutUntil(now time.Time) (time.Time, bool) {
	if a == nil {
		return time.Time{}, false
	}
	t := a.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	if a.entry.lockedUntil.After(now) {
		return a.entry.lockedUntil, true
	}
	return time.Time{}, false
}

// release frees an in-flight reservation without recording failure or clearing
// existing failure history (used on ErrBusy, cancellation, disabled accounts, or
// pending MFA).
func (a *loginAttempt) release() {
	if a == nil {
		return
	}
	t := a.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	if a.done {
		return
	}
	a.done = true
	e := a.entry
	if e.inFlight > 0 {
		e.inFlight--
	}
	if !a.isOverflow && t.pairs[a.key] == e && e.inFlight == 0 && e.failures == 0 && e.lockedUntil.IsZero() {
		t.removePairLocked(a.key, e)
	}
}

// succeed frees an in-flight reservation and resets failure state for a normal
// (non-overflow) pair entry. Overflow bucket failures are not cleared by a
// single successful login so unrelated sources cannot reset shared overflow state.
func (a *loginAttempt) succeed() {
	if a == nil {
		return
	}
	t := a.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	if a.done {
		return
	}
	a.done = true
	e := a.entry
	if e.inFlight > 0 {
		e.inFlight--
	}
	if !a.isOverflow && t.pairs[a.key] == e {
		e.failures = 0
		e.lastFail = time.Time{}
		e.lockedUntil = time.Time{}
		if e.inFlight == 0 {
			t.removePairLocked(a.key, e)
		}
	}
}

// fail converts an in-flight reservation into a recorded failed attempt and
// updates both per-(user, ip) backoff and global per-username failure history.
func (a *loginAttempt) fail(now time.Time) {
	if a == nil {
		return
	}
	t := a.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	if a.done {
		return
	}
	a.done = true
	e := a.entry
	if e.inFlight > 0 {
		e.inFlight--
	}
	if !a.isOverflow && t.pairs[a.key] != e {
		// Entry was explicitly cleared (e.g. admin password reset) while in flight.
		return
	}
	e.failures++
	e.lastFail = now
	if wait := lockoutDuration(e.failures); wait > 0 {
		if until := now.Add(wait); until.After(e.lockedUntil) {
			e.lockedUntil = until
		}
	}
	if !a.isOverflow {
		t.pushPairTailLocked(e)
	}
	t.recordGlobalFailureLocked(a.key.user, now)
}

// lockoutUntil reports whether (user, ip) is currently locked and when the lock
// expires. Expired entries are lazily pruned.
func (t *loginTracker) lockoutUntil(user, ip string, now time.Time) (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensureInitLocked()
	t.prunePairsBatchLocked(now, lockoutPruneBatch)

	k := makePairKey(user, ip)
	e := t.pairs[k]
	if e != nil && t.isPairExpired(e, now) {
		t.removePairLocked(k, e)
		e = nil
	}
	if e == nil {
		shard, shardActive := t.pairOverflowShardLocked(k.ip, now)
		if shardActive || (t.maxPairs > 0 && len(t.pairs) >= t.maxPairs) {
			e = shard
		}
	}
	return t.pairLockedUntilLocked(e, now)
}

// recordFailure records one failed sign-in attempt for (user, ip).
func (t *loginTracker) recordFailure(user, ip string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensureInitLocked()
	t.prunePairsBatchLocked(now, lockoutPruneBatch)

	k := makePairKey(user, ip)
	e := t.pairs[k]
	if e != nil && t.isPairExpired(e, now) {
		t.removePairLocked(k, e)
		e = nil
	}
	isOverflow := false
	if e == nil {
		shard, shardActive := t.pairOverflowShardLocked(k.ip, now)
		if shardActive || (t.maxPairs > 0 && len(t.pairs) >= t.maxPairs) {
			e = shard
			isOverflow = true
		} else {
			e = &failPairEntry{key: k}
			t.pairs[k] = e
		}
	}
	e.failures++
	e.lastFail = now
	if wait := lockoutDuration(e.failures); wait > 0 {
		if until := now.Add(wait); until.After(e.lockedUntil) {
			e.lockedUntil = until
		}
	}
	if !isOverflow {
		t.pushPairTailLocked(e)
	}
	t.recordGlobalFailureLocked(user, now)
}

func pruneTimes(list []time.Time, cutoff time.Time) []time.Time {
	if len(list) == 0 {
		return nil
	}
	out := list[:0]
	for _, ts := range list {
		if ts.After(cutoff) {
			out = append(out, ts)
		}
	}
	return out
}

func appendCappedTime(list []time.Time, now time.Time) []time.Time {
	list = append(list, now)
	if len(list) > maxGlobalFailureHistory {
		list = append([]time.Time(nil), list[len(list)-maxGlobalFailureHistory:]...)
	}
	return list
}

func (t *loginTracker) recordGlobalFailureLocked(user string, now time.Time) {
	t.pruneGlobalBatchLocked(now, lockoutPruneBatch)
	cutoff := now.Add(-GlobalFailureWindow)
	ge := t.global[user]
	if ge != nil {
		ge.times = appendCappedTime(pruneTimes(ge.times, cutoff), now)
		t.pushGlobalTailLocked(ge)
		return
	}
	gshard := &t.overflowGlobal[overflowShardIndex(user, overflowShardCount)]
	*gshard = pruneTimes(*gshard, cutoff)
	if len(*gshard) > 0 || (t.maxGlobal > 0 && len(t.global) >= t.maxGlobal) {
		*gshard = appendCappedTime(*gshard, now)
		return
	}
	ge = &globalFailEntry{user: user, times: []time.Time{now}}
	t.global[user] = ge
	t.pushGlobalTailLocked(ge)
}

// globalDelay returns the extra delay to apply for user based on recent
// failures across all source IPs within GlobalFailureWindow.
func (t *loginTracker) globalDelay(user string, now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensureInitLocked()
	t.pruneGlobalBatchLocked(now, lockoutPruneBatch)

	cutoff := now.Add(-GlobalFailureWindow)
	if ge := t.global[user]; ge != nil {
		ge.times = pruneTimes(ge.times, cutoff)
		if len(ge.times) == 0 {
			t.removeGlobalLocked(user, ge)
			return 0
		}
		return computeGlobalDelay(len(ge.times))
	}
	gshard := &t.overflowGlobal[overflowShardIndex(user, overflowShardCount)]
	*gshard = pruneTimes(*gshard, cutoff)
	if len(*gshard) > 0 {
		return computeGlobalDelay(len(*gshard))
	}
	return 0
}

func computeGlobalDelay(n int) time.Duration {
	if n < GlobalDelayThreshold {
		return 0
	}
	d := GlobalDelayStep * time.Duration(n-GlobalDelayThreshold+1)
	return min(d, GlobalDelayMax)
}

// acquireUserGate acquires the per-username serialization lock, waiting up to
// waitLimit or until ctx is cancelled. If waitLimit elapses before the lock is
// acquired, timedOut is true and err is nil. The returned release function must
// be called when err == nil && !timedOut.
func (t *loginTracker) acquireUserGate(ctx context.Context, user string, waitLimit time.Duration) (release func(), timedOut bool, err error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	t.mu.Lock()
	if t.gates == nil {
		t.gates = map[string]*userGate{}
	}
	g := t.gates[user]
	if g == nil {
		g = &userGate{sem: make(chan struct{}, 1)}
		t.gates[user] = g
	}
	g.refs++
	t.mu.Unlock()

	dropRef := func() {
		t.mu.Lock()
		g.refs--
		if g.refs == 0 && t.gates[user] == g {
			delete(t.gates, user)
		}
		t.mu.Unlock()
	}

	acquired := false
	select {
	case g.sem <- struct{}{}:
		acquired = true
	default:
	}

	if !acquired {
		if waitLimit <= 0 {
			dropRef()
			return nil, true, nil
		}
		timer := time.NewTimer(waitLimit)
		defer timer.Stop()
		select {
		case g.sem <- struct{}{}:
			acquired = true
		case <-ctx.Done():
			dropRef()
			return nil, false, ctx.Err()
		case <-timer.C:
			dropRef()
			return nil, true, nil
		}
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			<-g.sem
			dropRef()
		})
	}, false, nil
}

// resetUser clears all failure and global-delay state for user (e.g. after an
// administrator password reset).
func (t *loginTracker) resetUser(user string) {
	t.mu.Lock()
	for k, e := range t.pairs {
		if k.user == user {
			t.removePairLocked(k, e)
		}
	}
	if ge := t.global[user]; ge != nil {
		t.removeGlobalLocked(user, ge)
	}
	t.mu.Unlock()
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
