package auth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

func newLockoutTestService(t *testing.T) (*Service, *time.Time) {
	t.Helper()
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := NewService(st, 7*24*time.Hour, 30*24*time.Hour)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc.SetClock(func() time.Time { return now })
	if _, err := svc.CreateUser(context.Background(), "alice", "Alice", "alice-password-1", store.RoleMember, false); err != nil {
		t.Fatal(err)
	}
	return svc, &now
}

func TestLoginLockoutScopedToIPAndDecays(t *testing.T) {
	svc, now := newLockoutTestService(t)
	ctx := context.Background()

	// 5 failed attempts from attacker IP lock that IP for alice.
	for i := 0; i < FreeAttempts; i++ {
		if _, _, err := svc.Login(ctx, "Alice", "wrong-pass", "203.0.113.1", "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("attempt %d: got %v, want ErrInvalidLogin", i+1, err)
		}
	}
	// 6th attempt from attacker IP is locked even with the right password (case-insensitive username).
	var locked *LockedError
	if _, _, err := svc.Login(ctx, "alice", "alice-password-1", "203.0.113.1", "ua"); !errors.As(err, &locked) || locked.RetryAfter <= 0 {
		t.Fatalf("expected LockedError from attacker IP, got %v", err)
	}

	// Legitimate user from another IP succeeds immediately with the right password.
	if _, tok, err := svc.Login(ctx, "alice", "alice-password-1", "198.51.100.7", "ua"); err != nil || tok == "" {
		t.Fatalf("other IP should not be locked: err=%v", err)
	}
	// Successful login from another IP does NOT clear the attacker's lock.
	if _, _, err := svc.Login(ctx, "alice", "alice-password-1", "203.0.113.1", "ua"); !errors.As(err, &locked) {
		t.Fatalf("attacker IP should remain locked after another IP logged in: got %v", err)
	}

	// Successful login from an IP clears that IP's own failure count.
	for i := 0; i < FreeAttempts-1; i++ {
		if _, _, err := svc.Login(ctx, "alice", "wrong-pass", "198.51.100.8", "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("ip8 fail %d: %v", i+1, err)
		}
	}
	if _, _, err := svc.Login(ctx, "alice", "alice-password-1", "198.51.100.8", "ua"); err != nil {
		t.Fatalf("ip8 success: %v", err)
	}
	for i := 0; i < FreeAttempts-1; i++ {
		if _, _, err := svc.Login(ctx, "alice", "wrong-pass", "198.51.100.8", "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("ip8 post-reset fail %d should not lock yet: %v", i+1, err)
		}
	}

	// After FailureDecayWindow (15m) with no new failures, attacker IP's count decays to 0
	// instead of immediately jumping back into a multi-minute lockout on 1 failure.
	*now = now.Add(FailureDecayWindow)
	if _, _, err := svc.Login(ctx, "alice", "wrong-pass", "203.0.113.1", "ua"); !errors.Is(err, ErrInvalidLogin) {
		t.Fatalf("after 15m decay, first failure should be ErrInvalidLogin, got %v", err)
	}
	// Only 1 failure counted since decay, so the correct password still works.
	if _, tok, err := svc.Login(ctx, "alice", "alice-password-1", "203.0.113.1", "ua"); err != nil || tok == "" {
		t.Fatalf("after decay and single failure, valid login should succeed: err=%v", err)
	}
}

func TestLoginGlobalDelayProtectsWithoutRejecting(t *testing.T) {
	svc, now := newLockoutTestService(t)
	ctx := context.Background()

	var delays []time.Duration
	svc.SetSleep(func(_ context.Context, d time.Duration) error {
		delays = append(delays, d)
		return nil
	})

	// Spread GlobalDelayThreshold failures across distinct IPs so no IP is locked.
	for i := 0; i < GlobalDelayThreshold; i++ {
		ip := fmt.Sprintf("198.51.100.%d", i+1)
		if _, _, err := svc.Login(ctx, "alice", "wrong-pass", ip, "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("distributed fail %d: %v", i+1, err)
		}
	}
	if len(delays) != 0 {
		t.Fatalf("expected no delay before reaching threshold, got %v", delays)
	}

	// Next attempt from a fresh IP incurs GlobalDelayStep but still succeeds with the right password.
	if _, tok, err := svc.Login(ctx, "alice", "alice-password-1", "198.51.100.200", "ua"); err != nil || tok == "" {
		t.Fatalf("global protection must delay rather than reject valid password: err=%v", err)
	}
	if len(delays) != 1 || delays[0] != GlobalDelayStep {
		t.Fatalf("delays = %v, want [%v]", delays, GlobalDelayStep)
	}

	// More distributed failures cap delay at GlobalDelayMax.
	for i := 0; i < 10; i++ {
		ip := fmt.Sprintf("198.51.101.%d", i+1)
		if _, _, err := svc.Login(ctx, "alice", "wrong-pass", ip, "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("extra distributed fail %d: %v", i+1, err)
		}
	}
	delays = nil
	if _, tok, err := svc.Login(ctx, "alice", "alice-password-1", "198.51.100.201", "ua"); err != nil || tok == "" {
		t.Fatalf("valid password under heavy spray should still succeed: err=%v", err)
	}
	if len(delays) != 1 || delays[0] != GlobalDelayMax {
		t.Fatalf("capped delay = %v, want [%v]", delays, GlobalDelayMax)
	}

	// After GlobalFailureWindow, delay resets to 0.
	*now = now.Add(GlobalFailureWindow + time.Second)
	delays = nil
	if _, tok, err := svc.Login(ctx, "alice", "alice-password-1", "198.51.100.202", "ua"); err != nil || tok == "" {
		t.Fatalf("after global window: err=%v", err)
	}
	if len(delays) != 0 {
		t.Fatalf("expected no delay after window expired, got %v", delays)
	}
}

func TestUnknownUsernameLocksIdentically(t *testing.T) {
	svc, now := newLockoutTestService(t)
	ctx := context.Background()

	// Nonexistent username locks after FreeAttempts from the same IP, matching existing accounts.
	for i := 0; i < FreeAttempts; i++ {
		if _, _, err := svc.Login(ctx, "NoSuchUser", "wrong-pass", "203.0.113.50", "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("unknown user fail %d: got %v, want ErrInvalidLogin", i+1, err)
		}
	}
	var locked *LockedError
	if _, _, err := svc.Login(ctx, "nosuchuser", "wrong-pass", "203.0.113.50", "ua"); !errors.As(err, &locked) || locked.RetryAfter < 59*time.Second {
		t.Fatalf("unknown user should return LockedError after %d failures, got %v", FreeAttempts, err)
	}
	// Another IP is not locked for the unknown user either.
	if _, _, err := svc.Login(ctx, "nosuchuser", "wrong-pass", "203.0.113.51", "ua"); !errors.Is(err, ErrInvalidLogin) {
		t.Fatalf("other IP for unknown user should get ErrInvalidLogin, got %v", err)
	}

	// Bounded memory cap with overflow bucket on loginTracker.
	tr := &loginTracker{
		pairs:     map[failPairKey]*failPairEntry{},
		global:    map[string]*globalFailEntry{},
		maxPairs:  3,
		maxGlobal: 2,
	}
	for i := 0; i < 6; i++ {
		tr.recordFailure(fmt.Sprintf("user-%d", i), "203.0.113.1", now.Add(time.Duration(i)*time.Second))
	}
	if len(tr.pairs) > 3 {
		t.Fatalf("pairs exceeded cap: %d > 3", len(tr.pairs))
	}
	if len(tr.global) > 2 {
		t.Fatalf("global exceeded cap: %d > 2", len(tr.global))
	}
}

func TestLoginLockoutIPv6PrefixBucketing(t *testing.T) {
	svc, _ := newLockoutTestService(t)
	ctx := context.Background()

	// Fast checker so the test focuses on bucketing logic without burning CPU.
	svc.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		return encoded != dummyHash && pw == "alice-password-1", nil
	})

	// Fail FreeAttempts times using distinct IPv6 addresses within the same /64.
	samePrefixAddrs := []string{
		"2001:db8:1234:5678::1",
		"2001:db8:1234:5678::2",
		"2001:db8:1234:5678:1111:2222:3333:4444",
		"2001:0db8:1234:5678:aaaa:bbbb:cccc:dddd",
		"2001:db8:1234:5678::99",
	}
	for i, ip := range samePrefixAddrs {
		if _, _, err := svc.Login(ctx, "alice", "wrong-pass", ip, "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("same /64 attempt %d (%s): got %v, want ErrInvalidLogin", i+1, ip, err)
		}
	}

	// Yet another address in the same /64 is now locked even with the right password.
	var locked *LockedError
	if _, _, err := svc.Login(ctx, "alice", "alice-password-1", "2001:db8:1234:5678:ffff::1", "ua"); !errors.As(err, &locked) || locked.RetryAfter <= 0 {
		t.Fatalf("expected LockedError for another address in same /64, got %v", err)
	}

	// A different /64 is unaffected and can sign in immediately.
	if _, tok, err := svc.Login(ctx, "alice", "alice-password-1", "2001:db8:1234:5679::1", "ua"); err != nil || tok == "" {
		t.Fatalf("different /64 should not be locked: err=%v", err)
	}
	// Successful login from the other /64 must not unlock the original /64.
	if _, _, err := svc.Login(ctx, "alice", "alice-password-1", "2001:db8:1234:5678::42", "ua"); !errors.As(err, &locked) {
		t.Fatalf("original /64 should remain locked: got %v", err)
	}

	// IPv4-mapped IPv6 addresses share the same bucket as plain IPv4, while
	// distinct IPv4 addresses remain separate.
	v4Mix := []string{
		"203.0.113.10",
		"::ffff:203.0.113.10",
		"::ffff:cb00:710a",
		"203.0.113.10",
		"::ffff:203.0.113.10",
	}
	for i, ip := range v4Mix {
		if _, _, err := svc.Login(ctx, "alice", "wrong-pass", ip, "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("v4/mapped attempt %d (%s): got %v, want ErrInvalidLogin", i+1, ip, err)
		}
	}
	if _, _, err := svc.Login(ctx, "alice", "alice-password-1", "203.0.113.10", "ua"); !errors.As(err, &locked) {
		t.Fatalf("203.0.113.10 should be locked after mixed IPv4 + IPv4-mapped failures, got %v", err)
	}
	if _, _, err := svc.Login(ctx, "alice", "alice-password-1", "::ffff:203.0.113.10", "ua"); !errors.As(err, &locked) {
		t.Fatalf("::ffff:203.0.113.10 should also be locked, got %v", err)
	}
	// Adjacent IPv4 address is unaffected.
	if _, tok, err := svc.Login(ctx, "alice", "alice-password-1", "203.0.113.11", "ua"); err != nil || tok == "" {
		t.Fatalf("distinct IPv4 203.0.113.11 should not be locked: err=%v", err)
	}

	// Nonexistent usernames use the same /64 bucketing.
	for i, ip := range samePrefixAddrs {
		if _, _, err := svc.Login(ctx, "ghost", "wrong-pass", ip, "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("ghost same /64 attempt %d: got %v, want ErrInvalidLogin", i+1, err)
		}
	}
	if _, _, err := svc.Login(ctx, "ghost", "wrong-pass", "2001:db8:1234:5678::dead", "ua"); !errors.As(err, &locked) {
		t.Fatalf("ghost should lock across same /64, got %v", err)
	}
	if _, _, err := svc.Login(ctx, "ghost", "wrong-pass", "2001:db8:1234:5679::dead", "ua"); !errors.Is(err, ErrInvalidLogin) {
		t.Fatalf("ghost in different /64 should get ErrInvalidLogin, got %v", err)
	}
}

func TestLoginGlobalSerializationAndQueueTimeout(t *testing.T) {
	svc, _ := newLockoutTestService(t)
	ctx := context.Background()

	svc.SetSleep(func(ctx context.Context, _ time.Duration) error {
		return ctx.Err()
	})
	svc.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		return encoded != dummyHash && pw == "alice-password-1", nil
	})

	// Prime alice to GlobalDelayThreshold failures across distinct IPs.
	for i := 0; i < GlobalDelayThreshold; i++ {
		ip := fmt.Sprintf("198.51.100.%d", i+1)
		if _, _, err := svc.Login(ctx, "alice", "wrong-pass", ip, "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("prime fail %d: %v", i+1, err)
		}
	}

	// 1. Concurrent wrong-password attempts for the same username must not overlap.
	var active atomic.Int32
	var maxActive atomic.Int32
	recordEnter := func() {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
	}
	svc.SetSleep(func(ctx context.Context, _ time.Duration) error {
		recordEnter()
		defer active.Add(-1)
		time.Sleep(8 * time.Millisecond)
		return ctx.Err()
	})
	svc.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		recordEnter()
		defer active.Add(-1)
		time.Sleep(12 * time.Millisecond)
		return encoded != dummyHash && pw == "alice-password-1", nil
	})

	const concurrency = 8
	var wg sync.WaitGroup
	errs := make([]error, concurrency)
	start := make(chan struct{})
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			name := "alice"
			if i%2 == 1 {
				name = "Alice" // case-insensitive normalization shares the same queue
			}
			ip := fmt.Sprintf("198.51.101.%d", i+1)
			_, _, errs[i] = svc.Login(ctx, name, "wrong-pass", ip, "ua")
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("concurrent wrong attempt %d: got %v, want ErrInvalidLogin", i, err)
		}
	}
	if got := maxActive.Load(); got != 1 {
		t.Fatalf("expected serialized verification (max concurrency 1), got %d", got)
	}

	// Gate map must clean up completely when no requests are in flight.
	svc.failures().mu.Lock()
	remainingGates := len(svc.failures().gates)
	svc.failures().mu.Unlock()
	if remainingGates != 0 {
		t.Fatalf("expected 0 remaining gates after requests finish, got %d", remainingGates)
	}

	// 2. Queue wait timeout returns LockedError without invoking password check,
	//    and request context cancellation exits early without invoking password check.
	svc.SetSleep(func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
	svc.SetGlobalSerializeWait(40 * time.Millisecond)

	entered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var verifyCalls atomic.Int32
	svc.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		n := verifyCalls.Add(1)
		if n == 1 {
			close(entered)
			<-releaseFirst
		}
		return encoded != dummyHash && pw == "alice-password-1", nil
	})

	firstDone := make(chan error, 1)
	go func() {
		_, _, err := svc.Login(ctx, "alice", "wrong-pass", "198.51.102.1", "ua")
		firstDone <- err
	}()
	<-entered

	var locked *LockedError
	if _, _, err := svc.Login(ctx, "alice", "wrong-pass", "198.51.102.2", "ua"); !errors.As(err, &locked) || locked.RetryAfter < time.Second {
		close(releaseFirst)
		<-firstDone
		t.Fatalf("expected LockedError with RetryAfter >= 1s on queue timeout, got %v", err)
	}

	cancelCtx, cancel := context.WithTimeout(ctx, 15*time.Millisecond)
	defer cancel()
	if _, _, err := svc.Login(cancelCtx, "alice", "wrong-pass", "198.51.102.3", "ua"); !errors.Is(err, context.DeadlineExceeded) {
		close(releaseFirst)
		<-firstDone
		t.Fatalf("expected context.DeadlineExceeded when ctx expires before queue wait, got %v", err)
	}

	if got := verifyCalls.Load(); got != 1 {
		close(releaseFirst)
		<-firstDone
		t.Fatalf("timed-out and cancelled waiters must not run password verification: verifyCalls=%d, want 1", got)
	}
	close(releaseFirst)
	if err := <-firstDone; !errors.Is(err, ErrInvalidLogin) {
		t.Fatalf("first attempt: got %v, want ErrInvalidLogin", err)
	}

	// 3. After threshold, the correct password still queues and succeeds.
	svc.SetGlobalSerializeWait(2 * time.Second)
	entered2 := make(chan struct{})
	release2 := make(chan struct{})
	var callNum atomic.Int32
	svc.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		if callNum.Add(1) == 1 {
			close(entered2)
			<-release2
		}
		return encoded != dummyHash && pw == "alice-password-1", nil
	})

	blockerDone := make(chan error, 1)
	go func() {
		_, _, err := svc.Login(ctx, "alice", "wrong-pass", "198.51.102.10", "ua")
		blockerDone <- err
	}()
	<-entered2

	type loginResult struct {
		tok string
		err error
	}
	goodDone := make(chan loginResult, 1)
	go func() {
		_, tok, err := svc.Login(ctx, "alice", "alice-password-1", "198.51.102.11", "ua")
		goodDone <- loginResult{tok: tok, err: err}
	}()
	// Give the valid-password request a moment to queue, then release the blocker.
	time.Sleep(15 * time.Millisecond)
	close(release2)

	if err := <-blockerDone; !errors.Is(err, ErrInvalidLogin) {
		t.Fatalf("blocker attempt: %v", err)
	}
	res := <-goodDone
	if res.err != nil || res.tok == "" {
		t.Fatalf("valid password after global threshold should queue and succeed: tok=%q err=%v", res.tok, res.err)
	}
}

func TestUnknownUsernameGlobalSerializationMatchesExisting(t *testing.T) {
	svc, _ := newLockoutTestService(t)
	ctx := context.Background()

	svc.SetSleep(func(ctx context.Context, _ time.Duration) error { return ctx.Err() })
	svc.SetPasswordChecker(func(pw, encoded string) (bool, error) { return false, nil })

	for i := 0; i < GlobalDelayThreshold; i++ {
		ip := fmt.Sprintf("203.0.113.%d", i+1)
		if _, _, err := svc.Login(ctx, "nonexistent", "wrong-pass", ip, "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("unknown prime fail %d: %v", i+1, err)
		}
	}

	// Concurrent requests for nonexistent username must also serialize (max concurrency 1).
	var active atomic.Int32
	var maxActive atomic.Int32
	svc.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)
		time.Sleep(10 * time.Millisecond)
		return false, nil
	})

	const concurrency = 6
	var wg sync.WaitGroup
	errs := make([]error, concurrency)
	start := make(chan struct{})
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ip := fmt.Sprintf("203.0.113.%d", 50+i)
			_, _, errs[i] = svc.Login(ctx, "NonExistent", "wrong-pass", ip, "ua")
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("unknown concurrent attempt %d: got %v, want ErrInvalidLogin", i, err)
		}
	}
	if got := maxActive.Load(); got != 1 {
		t.Fatalf("unknown username should serialize (max concurrency 1), got %d", got)
	}

	// Queue wait timeout for nonexistent username also returns LockedError without verifying.
	svc.SetGlobalSerializeWait(40 * time.Millisecond)
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	svc.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return false, nil
	})

	done := make(chan error, 1)
	go func() {
		_, _, err := svc.Login(ctx, "nonexistent", "wrong-pass", "203.0.113.100", "ua")
		done <- err
	}()
	<-entered

	var locked *LockedError
	if _, _, err := svc.Login(ctx, "nonexistent", "wrong-pass", "203.0.113.101", "ua"); !errors.As(err, &locked) || locked.RetryAfter < time.Second {
		close(release)
		<-done
		t.Fatalf("unknown username queue timeout should return LockedError, got %v", err)
	}
	if got := calls.Load(); got != 1 {
		close(release)
		<-done
		t.Fatalf("unknown username timed-out waiter must not run verify: calls=%d, want 1", got)
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrInvalidLogin) {
		t.Fatalf("unknown holder attempt: got %v, want ErrInvalidLogin", err)
	}
}

func TestIPLimiterHardCapAndOverflowWithoutEvictingActive(t *testing.T) {
	lim := &ipLimiter{
		limit:      3,
		window:     5 * time.Minute,
		maxEntries: 4,
		hits:       map[string]*ipWindowEntry{},
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Fill the table to capacity and exhaust ip-0's quota.
	for i := 0; i < 4; i++ {
		ip := fmt.Sprintf("198.51.100.%d", i)
		if !lim.allow(ip, now) {
			t.Fatalf("initial allow %s failed", ip)
		}
	}
	// Exhaust 198.51.100.0 (already has 1 hit; 2 more reach limit 3, 4th denied).
	if !lim.allow("198.51.100.0", now) {
		t.Fatalf("expected 2nd attempt for ip-0 to succeed")
	}
	if !lim.allow("198.51.100.0", now) {
		t.Fatalf("expected 3rd attempt for ip-0 to succeed")
	}
	if lim.allow("198.51.100.0", now) {
		t.Fatalf("expected 4th attempt for ip-0 to be denied")
	}

	// Flood 20 attempts from one overflow IP while table is full: table size must
	// remain capped at 4, that IP's overflow shard must enforce limit (3 allowed,
	// rest denied), ip-0 must NOT be evicted, and an unrelated IP hashing to a
	// different overflow shard must still be allowed (#5).
	attackerIP := "203.0.113.10"
	allowedOverflow := 0
	for i := 0; i < 10; i++ {
		if lim.allow(attackerIP, now.Add(time.Second)) {
			allowedOverflow++
		}
	}
	if len(lim.hits) != 4 {
		t.Fatalf("ipLimiter map size = %d, want hard cap 4", len(lim.hits))
	}
	if allowedOverflow != 3 {
		t.Fatalf("overflow shard allowed = %d, want 3", allowedOverflow)
	}
	if !lim.over(attackerIP, now.Add(2*time.Second)) {
		t.Fatalf("exhausted overflow IP should report over=true")
	}
	if lim.allow("198.51.100.0", now.Add(2*time.Second)) {
		t.Fatalf("active exhausted ip-0 must not have been evicted by overflow traffic")
	}
	// Pick a distinct IP that hashes to a different overflow shard and verify it
	// is NOT blocked by attackerIP's exhausted shard.
	attackerShard := overflowShardIndex(attackerIP, overflowShardCount)
	var otherIP string
	for i := 1; i < 250; i++ {
		cand := fmt.Sprintf("203.0.114.%d", i)
		if overflowShardIndex(cand, overflowShardCount) != attackerShard {
			otherIP = cand
			break
		}
	}
	if otherIP == "" {
		t.Fatal("failed to find IP in a distinct overflow shard")
	}
	if lim.over(otherIP, now.Add(2*time.Second)) {
		t.Fatalf("unrelated overflow IP %s in another shard should not be over limit", otherIP)
	}
	if !lim.allow(otherIP, now.Add(2*time.Second)) {
		t.Fatalf("unrelated overflow IP %s in another shard should be allowed", otherIP)
	}

	// Stable overflow window (#6): even if a primary entry expires and frees a
	// table slot before attackerIP's overflow shard window ends, attackerIP must
	// stay on its exhausted overflow shard until the shard window expires.
	// Advance ip-0..ip-3 slightly earlier by creating a fresh limiter where a
	// primary slot expires at t+1m while attackerIP's overflow shard started at t+30s.
	limStable := &ipLimiter{
		limit:      2,
		window:     5 * time.Minute,
		maxEntries: 2,
		hits:       map[string]*ipWindowEntry{},
	}
	limStable.allow("198.51.100.1", now)
	limStable.allow("198.51.100.2", now.Add(2*time.Minute))
	// Table full at now+2m. Exhaust attackerIP in its overflow shard at now+2m.
	if !limStable.allow(attackerIP, now.Add(2*time.Minute)) {
		t.Fatal("1st overflow attempt should succeed")
	}
	if !limStable.allow(attackerIP, now.Add(2*time.Minute)) {
		t.Fatal("2nd overflow attempt should succeed")
	}
	if limStable.allow(attackerIP, now.Add(2*time.Minute)) {
		t.Fatal("3rd overflow attempt should be denied")
	}
	// At now+5m10s, primary entry 198.51.100.1 has expired (freeing 1 slot in hits),
	// but attackerIP's overflow shard window (started at now+2m) is still active until now+7m.
	tMid := now.Add(5*time.Minute + 10*time.Second)
	if !limStable.over(attackerIP, tMid) {
		t.Fatal("attackerIP must remain over=true after a primary slot frees up while shard window is active")
	}
	if limStable.allow(attackerIP, tMid) {
		t.Fatal("attackerIP must remain denied after a primary slot frees up while shard window is active")
	}

	// Once the window expires, amortized pruning reclaims expired entries and allows
	// new IPs into the table cleanly.
	after := now.Add(5*time.Minute + 10*time.Second)
	if !lim.allow("203.0.113.200", after) {
		t.Fatalf("new IP after window expiry should be allowed")
	}
	if _, ok := lim.hits["203.0.113.200"]; !ok {
		t.Fatalf("new IP after window expiry should be inserted into table after pruning expired head")
	}
}

func TestLoginLockoutCapacityOverflowPreservesActiveLocks(t *testing.T) {
	tr := &loginTracker{
		pairs:     map[failPairKey]*failPairEntry{},
		global:    map[string]*globalFailEntry{},
		maxPairs:  3,
		maxGlobal: 2,
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Lock (alice, 203.0.113.1) with FreeAttempts failures.
	for i := 0; i < FreeAttempts; i++ {
		tr.recordFailure("alice", "203.0.113.1", now)
	}
	if _, locked := tr.lockoutUntil("alice", "203.0.113.1", now); !locked {
		t.Fatalf("expected (alice, 203.0.113.1) to be locked")
	}
	// Add global failures for alice to reach GlobalDelayThreshold.
	for i := 0; i < GlobalDelayThreshold-FreeAttempts; i++ {
		tr.recordFailure("alice", fmt.Sprintf("203.0.113.%d", i+2), now.Add(time.Second))
	}
	// Fill remaining pair and global slots with bob.
	tr.recordFailure("bob", "198.51.100.1", now.Add(2*time.Second))
	tr.recordFailure("bob", "198.51.100.2", now.Add(2*time.Second))

	// Exhaust one overflow source IP's shard with FreeAttempts failures while
	// tables are full:
	// - Neither map may exceed its hard cap.
	// - Active lockout on (alice, 203.0.113.1) must NOT be evicted early.
	// - Alice's global failure history must NOT be evicted early.
	// - That overflow source IP's shard must be throttled (overloaded=true),
	//   while an unrelated source IP in a different shard is NOT throttled (#5).
	overflowIP := "192.0.2.10"
	for i := 0; i < FreeAttempts; i++ {
		tr.recordFailure("spray-a", overflowIP, now.Add(3*time.Second))
	}
	if len(tr.pairs) > 3 {
		t.Fatalf("pairs exceeded cap: %d > 3", len(tr.pairs))
	}
	if len(tr.global) > 2 {
		t.Fatalf("global exceeded cap: %d > 2", len(tr.global))
	}
	if _, locked := tr.lockoutUntil("alice", "203.0.113.1", now.Add(4*time.Second)); !locked {
		t.Fatalf("active lockout for (alice, 203.0.113.1) must survive table saturation")
	}
	if d := tr.globalDelay("alice", now.Add(4*time.Second)); d <= 0 {
		t.Fatalf("alice global delay must survive global table saturation, got %v", d)
	}
	if attempt, _, locked, overloaded := tr.beginAttempt("spray-a", overflowIP, now.Add(4*time.Second)); !locked || !overloaded || attempt != nil {
		t.Fatalf("exhausted overflow shard should return locked=true overloaded=true, got locked=%v overloaded=%v attempt=%v", locked, overloaded, attempt)
	}

	// Unrelated source IP hashing to a different shard must NOT be locked/throttled (#5).
	ovShard := overflowShardIndex(normalizeSourceIP(overflowIP), overflowShardCount)
	var otherIP string
	for i := 1; i < 250; i++ {
		cand := fmt.Sprintf("192.0.2.%d", i)
		if overflowShardIndex(normalizeSourceIP(cand), overflowShardCount) != ovShard {
			otherIP = cand
			break
		}
	}
	if otherIP == "" {
		t.Fatal("failed to find IP in a distinct overflow shard")
	}
	if attempt, _, locked, overloaded := tr.beginAttempt("good-user", otherIP, now.Add(4*time.Second)); locked || overloaded || attempt == nil {
		t.Fatalf("unrelated source IP %s in distinct shard must not be blocked, got locked=%v overloaded=%v", otherIP, locked, overloaded)
	} else {
		attempt.release()
	}

	// Stable overflow assignment (#6): freeing a slot in pairs (e.g. alice at
	// 203.0.113.2, which is tracked in pairs, succeeds) must NOT prematurely
	// unlock overflowIP while its overflow shard is still locked.
	aliceAtt, _, aliceLocked, _ := tr.beginAttempt("alice", "203.0.113.2", now.Add(4*time.Second))
	if aliceLocked || aliceAtt == nil {
		t.Fatalf("expected (alice, 203.0.113.2) in primary table to be allowed, locked=%v", aliceLocked)
	}
	aliceAtt.succeed()
	if len(tr.pairs) >= tr.maxPairs {
		t.Fatalf("expected freeing alice's slot to drop pairs below cap, got %d", len(tr.pairs))
	}
	if attempt, _, locked, overloaded := tr.beginAttempt("spray-a", overflowIP, now.Add(5*time.Second)); !locked || !overloaded || attempt != nil {
		t.Fatalf("overflowIP must stay throttled after a primary slot frees up: locked=%v overloaded=%v", locked, overloaded)
	}

	// Global overflow shards isolate unrelated usernames (#5) and stay stable
	// until window expires (#6).
	for i := 0; i < GlobalDelayThreshold; i++ {
		tr.recordFailure("ov-user-a", fmt.Sprintf("198.51.101.%d", i+1), now.Add(6*time.Second))
	}
	if d := tr.globalDelay("ov-user-a", now.Add(7*time.Second)); d <= 0 {
		t.Fatalf("expected global overflow delay for ov-user-a, got %v", d)
	}
	ovUserShard := overflowShardIndex("ov-user-a", overflowShardCount)
	var otherUser string
	for i := 0; i < 200; i++ {
		cand := fmt.Sprintf("clean-user-%d", i)
		if overflowShardIndex(cand, overflowShardCount) != ovUserShard {
			otherUser = cand
			break
		}
	}
	if d := tr.globalDelay(otherUser, now.Add(7*time.Second)); d != 0 {
		t.Fatalf("unrelated username %s in distinct global shard should have 0 delay, got %v", otherUser, d)
	}

	// After FailureDecayWindow, expired entries are reclaimed and new sources get individual slots.
	later := now.Add(FailureDecayWindow + time.Minute)
	attempt, _, locked, overloaded := tr.beginAttempt("fresh", "192.0.2.252", later)
	if locked || overloaded || attempt == nil {
		t.Fatalf("fresh source after decay window should not be locked/overloaded: locked=%v overloaded=%v", locked, overloaded)
	}
	if attempt.isOverflow {
		t.Fatalf("fresh source after decay window should reclaim expired slot instead of overflowing")
	}
	attempt.release()
}

func TestLoginServiceSeparatesOverloadThrottleFromAccountLockout(t *testing.T) {
	svc, _ := newLockoutTestService(t)
	ctx := context.Background()
	svc.limiter = newIPLimiter(100, 5*time.Minute)
	svc.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		return encoded != dummyHash && pw == "alice-password-1", nil
	})
	svc.failures().maxPairs = 1

	// Occupy the single primary slot with alice from IP 1.
	if _, _, err := svc.Login(ctx, "alice", "wrong", "198.51.100.1", "ua"); !errors.Is(err, ErrInvalidLogin) {
		t.Fatalf("prime primary slot: %v", err)
	}

	// Overflow IP 2 exhausts its overflow shard -> subsequent attempts return
	// ErrRateLimited (overload throttle), NOT LockedError (account failure lockout).
	for i := 0; i < FreeAttempts; i++ {
		if _, _, err := svc.Login(ctx, "alice", "wrong", "203.0.113.50", "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("overflow fail %d: %v", i, err)
		}
	}
	_, _, err := svc.Login(ctx, "alice", "alice-password-1", "203.0.113.50", "ua")
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("saturated overflow shard must return ErrRateLimited (not LockedError), got %v", err)
	}
	var lk *LockedError
	if errors.As(err, &lk) {
		t.Fatalf("overload throttle must not masquerade as account LockedError: %v", err)
	}
}

func TestLoginMFAPreCheckLockDoesNotExhaustChallengeTries(t *testing.T) {
	svc, _ := newLockoutTestService(t)
	ctx := context.Background()
	svc.limiter = newIPLimiter(100, 5*time.Minute)

	// Attach a test vault and enroll TOTP for alice.
	masterKey := make([]byte, 32)
	for i := range masterKey {
		masterKey[i] = byte(0x40 + i)
	}
	v, err := vault.New(masterKey)
	if err != nil {
		t.Fatal(err)
	}
	svc.UseVault(v)
	alice, err := svc.store.UserByName(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 20)
	for i := range secret {
		secret[i] = byte(i + 1)
	}
	sealed, err := v.Seal(secret, totpAAD(alice.ID))
	if err != nil {
		t.Fatal(err)
	}
	_, initTok, err := svc.Login(ctx, "alice", "alice-password-1", "127.0.0.1", "ua")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.store.EnableTOTP(ctx, alice.ID, store.TOTPSecret{
		Ciphertext: sealed.Ciphertext,
		WrappedKey: sealed.WrappedKey,
		KeyID:      sealed.KeyID,
	}, nil, alice.PasswordHash(), HashToken(initTok)); err != nil {
		t.Fatal(err)
	}

	// Sign in with correct password from IP to obtain an MFA challenge token.
	const ip = "203.0.113.90"
	_, _, err = svc.Login(ctx, "alice", "alice-password-1", ip, "ua")
	var mfaErr *MFARequiredError
	if !errors.As(err, &mfaErr) {
		t.Fatalf("expected MFARequiredError, got %v", err)
	}

	// Record 4 failures and hold a 5th in-flight attempt so beginAttempt rejects
	// LoginMFA before code verification starts.
	now := svc.Now()
	for i := 0; i < FreeAttempts-1; i++ {
		svc.failures().recordFailure("alice", ip, now)
	}
	held, _, locked, _ := svc.failures().beginAttempt("alice", ip, now)
	if locked || held == nil {
		t.Fatal("expected 5th in-flight slot to be reserved")
	}

	// Call LoginMFA challengeTries+2 times while the in-flight slot is full:
	// each call must return LockedError without consuming challenge tries.
	validCode := TOTPCode(secret, svc.now())
	for i := 0; i < challengeTries+2; i++ {
		_, _, err := svc.LoginMFA(ctx, mfaErr.Token, validCode, ip, "ua")
		var lk *LockedError
		if !errors.As(err, &lk) {
			held.release()
			t.Fatalf("attempt %d while pre-check locked: want LockedError, got %v", i, err)
		}
	}

	// Release the in-flight slot: the original MFA challenge must still work.
	held.release()
	u, sessTok, err := svc.LoginMFA(ctx, mfaErr.Token, validCode, ip, "ua")
	if err != nil || u == nil || sessTok == "" {
		t.Fatalf("LoginMFA should succeed after in-flight slot released, got u=%v tok=%q err=%v", u, sessTok, err)
	}
}

func TestConcurrentLoginRespectsLockoutThreshold(t *testing.T) {
	svc, _ := newLockoutTestService(t)
	ctx := context.Background()
	// Raise per-IP limiter above 50 so all 50 concurrent requests reach the
	// per-(username, IP) lockout reservation path.
	svc.limiter = newIPLimiter(100, 5*time.Minute)

	var verifyCount atomic.Int32
	gate := make(chan struct{})
	entered := make(chan struct{}, 50)
	svc.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		verifyCount.Add(1)
		entered <- struct{}{}
		<-gate
		return encoded != dummyHash && pw == "alice-password-1", nil
	})

	const total = 50
	var wg sync.WaitGroup
	errs := make([]error, total)
	start := make(chan struct{})
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, _, errs[i] = svc.Login(ctx, "alice", "wrong-pass", "203.0.113.77", "ua")
		}(i)
	}
	close(start)

	// Wait until FreeAttempts checks have entered verification, then give the
	// remaining goroutines a brief moment to hit the reservation barrier before releasing.
	for i := 0; i < FreeAttempts; i++ {
		<-entered
	}
	time.Sleep(20 * time.Millisecond)
	close(gate)
	wg.Wait()

	if got := verifyCount.Load(); got > FreeAttempts {
		t.Fatalf("password verification ran %d times concurrently, must not exceed FreeAttempts (%d)", got, FreeAttempts)
	}
	if got := verifyCount.Load(); got != FreeAttempts {
		t.Fatalf("password verification ran %d times, expected %d", got, FreeAttempts)
	}
	invalidCount, lockedCount := 0, 0
	for i, err := range errs {
		var lk *LockedError
		switch {
		case errors.Is(err, ErrInvalidLogin):
			invalidCount++
		case errors.As(err, &lk):
			lockedCount++
		default:
			t.Fatalf("request %d: unexpected error %v", i, err)
		}
	}
	if invalidCount != FreeAttempts || lockedCount != total-FreeAttempts {
		t.Fatalf("results: invalid=%d locked=%d, want invalid=%d locked=%d", invalidCount, lockedCount, FreeAttempts, total-FreeAttempts)
	}

	// Also verify the race where 4 failures already exist and a wrong-password
	// attempt is in flight: a concurrent right-password attempt cannot sneak past.
	svc2, _ := newLockoutTestService(t)
	svc2.limiter = newIPLimiter(100, 5*time.Minute)
	svc2.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		return encoded != dummyHash && pw == "alice-password-1", nil
	})
	for i := 0; i < FreeAttempts-1; i++ {
		if _, _, err := svc2.Login(ctx, "alice", "wrong-pass", "203.0.113.88", "ua"); !errors.Is(err, ErrInvalidLogin) {
			t.Fatalf("prime %d: %v", i, err)
		}
	}
	inCheck := make(chan struct{})
	unblock := make(chan struct{})
	svc2.SetPasswordChecker(func(pw, encoded string) (bool, error) {
		if pw == "wrong-pass" {
			close(inCheck)
			<-unblock
		}
		return encoded != dummyHash && pw == "alice-password-1", nil
	})
	wrongDone := make(chan error, 1)
	go func() {
		_, _, err := svc2.Login(ctx, "alice", "wrong-pass", "203.0.113.88", "ua")
		wrongDone <- err
	}()
	<-inCheck

	var lk *LockedError
	if _, _, err := svc2.Login(ctx, "alice", "alice-password-1", "203.0.113.88", "ua"); !errors.As(err, &lk) {
		close(unblock)
		<-wrongDone
		t.Fatalf("concurrent right-password attempt while 5th wrong attempt is in flight must be locked, got %v", err)
	}
	close(unblock)
	if err := <-wrongDone; !errors.Is(err, ErrInvalidLogin) {
		t.Fatalf("5th wrong attempt: got %v, want ErrInvalidLogin", err)
	}
}
