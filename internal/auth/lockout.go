package auth

import (
	"context"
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
)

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

type failPairKey struct {
	user string
	ip   string
}

func makePairKey(user, ip string) failPairKey {
	return failPairKey{user: user, ip: normalizeSourceIP(ip)}
}

type failPairEntry struct {
	failures    int
	lastFail    time.Time
	lockedUntil time.Time
}

// userGate serializes password verification for one normalized username while
// at least one attempt is active or waiting. It is removed from loginTracker.gates
// as soon as refs drops back to zero.
type userGate struct {
	sem  chan struct{}
	refs int
}

// loginTracker tracks failed sign-ins in memory per (normalized username, source
// bucket) and globally per normalized username, with bounded size and
// time-window decay. Existing and nonexistent usernames share the exact same
// tracking and serialization rules.
type loginTracker struct {
	mu        sync.Mutex
	pairs     map[failPairKey]*failPairEntry
	global    map[string][]time.Time
	gates     map[string]*userGate
	maxPairs  int
	maxGlobal int
}

func newLoginTracker() *loginTracker {
	return &loginTracker{
		pairs:     map[failPairKey]*failPairEntry{},
		global:    map[string][]time.Time{},
		gates:     map[string]*userGate{},
		maxPairs:  maxFailureEntries,
		maxGlobal: maxGlobalFailureAccounts,
	}
}

func (t *loginTracker) isPairExpired(e *failPairEntry, now time.Time) bool {
	return !e.lockedUntil.After(now) && !now.Before(e.lastFail.Add(FailureDecayWindow))
}

// lockoutUntil reports whether (user, ip) is currently locked and when the lock
// expires. Expired entries are lazily pruned.
func (t *loginTracker) lockoutUntil(user, ip string, now time.Time) (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := makePairKey(user, ip)
	e := t.pairs[k]
	if e == nil {
		return time.Time{}, false
	}
	if e.lockedUntil.After(now) {
		return e.lockedUntil, true
	}
	if t.isPairExpired(e, now) {
		delete(t.pairs, k)
	}
	return time.Time{}, false
}

// recordFailure records one failed sign-in attempt for (user, ip).
func (t *loginTracker) recordFailure(user, ip string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := makePairKey(user, ip)
	e := t.pairs[k]
	if e != nil && t.isPairExpired(e, now) {
		delete(t.pairs, k)
		e = nil
	}
	if e == nil {
		t.evictPairsLocked(now)
		e = &failPairEntry{}
		t.pairs[k] = e
	}
	e.failures++
	e.lastFail = now
	if e.failures >= FreeAttempts {
		wait := min(time.Minute<<min(e.failures-FreeAttempts, 4), MaxLockout)
		if until := now.Add(wait); until.After(e.lockedUntil) {
			e.lockedUntil = until
		}
	}

	recent := t.pruneGlobalLocked(user, now)
	if len(recent) == 0 {
		t.evictGlobalLocked(now)
	}
	recent = append(recent, now)
	if len(recent) > maxGlobalFailureHistory {
		recent = append([]time.Time(nil), recent[len(recent)-maxGlobalFailureHistory:]...)
	}
	t.global[user] = recent
}

// globalDelay returns the extra delay to apply for user based on recent
// failures across all source IPs within GlobalFailureWindow.
func (t *loginTracker) globalDelay(user string, now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	recent := t.pruneGlobalLocked(user, now)
	if len(recent) == 0 {
		delete(t.global, user)
		return 0
	}
	t.global[user] = recent
	if len(recent) < GlobalDelayThreshold {
		return 0
	}
	d := GlobalDelayStep * time.Duration(len(recent)-GlobalDelayThreshold+1)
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

// resetPair clears failure state for a single (user, ip) pair after a
// successful sign-in from that source.
func (t *loginTracker) resetPair(user, ip string) {
	t.mu.Lock()
	delete(t.pairs, makePairKey(user, ip))
	t.mu.Unlock()
}

// resetUser clears all failure and global-delay state for user (e.g. after an
// administrator password reset).
func (t *loginTracker) resetUser(user string) {
	t.mu.Lock()
	for k := range t.pairs {
		if k.user == user {
			delete(t.pairs, k)
		}
	}
	delete(t.global, user)
	t.mu.Unlock()
}

func (t *loginTracker) pruneGlobalLocked(user string, now time.Time) []time.Time {
	list := t.global[user]
	if len(list) == 0 {
		return nil
	}
	cutoff := now.Add(-GlobalFailureWindow)
	out := list[:0]
	for _, ts := range list {
		if ts.After(cutoff) {
			out = append(out, ts)
		}
	}
	return out
}

func (t *loginTracker) evictPairsLocked(now time.Time) {
	if len(t.pairs) < t.maxPairs {
		return
	}
	for k, e := range t.pairs {
		if t.isPairExpired(e, now) {
			delete(t.pairs, k)
		}
	}
	if len(t.pairs) < t.maxPairs {
		return
	}
	var oldestKey failPairKey
	var oldestTime time.Time
	first := true
	for k, e := range t.pairs {
		if first || e.lastFail.Before(oldestTime) {
			oldestKey, oldestTime, first = k, e.lastFail, false
		}
	}
	if !first {
		delete(t.pairs, oldestKey)
	}
}

func (t *loginTracker) evictGlobalLocked(now time.Time) {
	if len(t.global) < t.maxGlobal {
		return
	}
	cutoff := now.Add(-GlobalFailureWindow)
	for user, list := range t.global {
		if len(list) == 0 || !list[len(list)-1].After(cutoff) {
			delete(t.global, user)
		}
	}
	if len(t.global) < t.maxGlobal {
		return
	}
	var oldestUser string
	var oldestTime time.Time
	first := true
	for user, list := range t.global {
		last := list[len(list)-1]
		if first || last.Before(oldestTime) {
			oldestUser, oldestTime, first = user, last, false
		}
	}
	if !first {
		delete(t.global, oldestUser)
	}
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
