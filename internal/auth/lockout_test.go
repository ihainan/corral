package auth

import (
	"context"
	"errors"
	"fmt"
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
