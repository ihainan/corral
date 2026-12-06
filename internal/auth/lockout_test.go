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

	// Bounded memory cap & eviction on loginTracker.
	tr := &loginTracker{
		pairs:     map[failPairKey]*failPairEntry{},
		global:    map[string][]time.Time{},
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
