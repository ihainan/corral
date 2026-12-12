package auth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/store"
)

func TestSuggestUsername(t *testing.T) {
	for _, c := range []struct{ pref, email, sub, want string }{
		{"alice", "", "s", "alice"},
		{"Alice Smith", "", "s", "Alice-Smith"},
		{"", "bob.b+x@example.com", "s", "bob.b-x"},
		{"..x", "", "s", ""},
		{"张三", "", "s", ""},
		{"a", "", "s", ""},
		{strings.Repeat("z", 60), "", "s", strings.Repeat("z", 26)},
	} {
		got := SuggestUsername(c.pref, c.email, c.sub)
		if c.want == "" {
			if !strings.HasPrefix(got, "sso-") || CheckUsername(got) != nil {
				t.Errorf("%q: %q", c.pref, got)
			}
			continue
		}
		if got != c.want {
			t.Errorf("%q/%q: %q", c.pref, c.email, got)
		}
	}
}

func TestClaimAt(t *testing.T) {
	c := map[string]any{"groups": []any{"a", "b", 3}, "one": "x", "realm_access": map[string]any{"roles": []any{"r1"}}}
	if g, ok := claimAt(c, "groups"); !ok || len(g) != 2 {
		t.Errorf("groups: %v", g)
	}
	if g, _ := claimAt(c, "one"); len(g) != 1 || g[0] != "x" {
		t.Errorf("one: %v", g)
	}
	if g, _ := claimAt(c, "realm_access.roles"); len(g) != 1 || g[0] != "r1" {
		t.Errorf("path: %v", g)
	}
	if _, ok := claimAt(c, "missing"); ok {
		t.Errorf("missing found")
	}
}

func TestSetupPasswordAndSSOConcurrentOnlyOneSucceeds(t *testing.T) {
	for iter := range 5 {
		st, err := store.OpenMemory()
		if err != nil {
			t.Fatal(err)
		}
		svc := NewService(st, time.Hour, 24*time.Hour)
		svc.SetLocalLogin(config.LocalLoginAll)
		tok, err := svc.PrepareSetup(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		o := NewOIDC(&config.OIDCConfig{Issuer: "https://idp.example.com"}, svc, nil)
		claimed := &Claimed{
			Issuer:   "https://idp.example.com",
			Subject:  "sub-first-admin",
			Username: "ssoadmin",
			Name:     "SSO Admin",
			Setup:    true,
		}

		// Start password setup and SSO setup concurrently. Password setup hashes with
		// Argon2id before inserting, giving SSO setup ample time to commit mid-flight;
		// the atomic user-count check in both store paths ensures only one succeeds.
		start := make(chan struct{})
		var wg sync.WaitGroup
		var pwErr, ssoErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, pwErr = svc.CompleteSetup(t.Context(), tok, "pwadmin", "PW Admin", "strong-password-123")
		}()
		go func() {
			defer wg.Done()
			<-start
			// Small stagger on alternating iterations so both orderings are exercised.
			if iter%2 == 1 {
				time.Sleep(5 * time.Millisecond)
			}
			_, ssoErr = o.CompleteSetup(t.Context(), claimed)
		}()
		close(start)
		wg.Wait()

		wins := 0
		if pwErr == nil {
			wins++
		} else if !errors.Is(pwErr, ErrSetupDone) {
			t.Fatalf("iter %d: password setup unexpected err: %v", iter, pwErr)
		}
		if ssoErr == nil {
			wins++
		} else {
			var se *SSOError
			if !errors.As(ssoErr, &se) || se.Reason != ReasonFlow {
				t.Fatalf("iter %d: SSO setup unexpected err: %v", iter, ssoErr)
			}
		}
		if wins != 1 {
			t.Fatalf("iter %d: expected exactly 1 setup winner, got %d (pwErr=%v ssoErr=%v)", iter, wins, pwErr, ssoErr)
		}
		if n, err := st.CountUsers(t.Context()); err != nil || n != 1 {
			t.Fatalf("iter %d: CountUsers=%d err=%v, want 1", iter, n, err)
		}
		svc.setupMu.Lock()
		remHash := svc.setupHash
		svc.setupMu.Unlock()
		if remHash != "" {
			t.Fatalf("iter %d: setupHash still populated after setup finished", iter)
		}
		_ = st.Close()
	}
}

func TestOIDCCompleteSetupClearsTokenBeforeRead(t *testing.T) {
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := NewService(st, time.Hour, 24*time.Hour)
	svc.SetLocalLogin(config.LocalLoginOff)
	tok, err := svc.PrepareSetup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o := NewOIDC(&config.OIDCConfig{Issuer: "https://idp.example.com"}, svc, nil)

	readErr := errors.New("simulated read error after commit")
	tokenClearedBeforeRead := false
	o.loadUser = func(ctx context.Context, id int64) (*store.User, error) {
		svc.setupMu.Lock()
		tokenClearedBeforeRead = svc.setupHash == ""
		svc.setupMu.Unlock()
		return nil, readErr
	}

	_, err = o.CompleteSetup(t.Context(), &Claimed{
		Issuer:   "https://idp.example.com",
		Subject:  "sub-first-admin",
		Username: "ssoadmin",
		Name:     "SSO Admin",
		Setup:    true,
	})
	if !errors.Is(err, readErr) {
		t.Fatalf("CompleteSetup err = %v, want %v", err, readErr)
	}
	if !tokenClearedBeforeRead {
		t.Fatal("setup token was NOT cleared before UserByID read")
	}
	svc.setupMu.Lock()
	remHash := svc.setupHash
	svc.setupMu.Unlock()
	if remHash != "" {
		t.Fatal("setup token remained in memory after read failure")
	}
	if err := svc.VerifySetupToken(t.Context(), tok); !errors.Is(err, ErrSetupDone) {
		t.Fatalf("VerifySetupToken after committed admin: got %v, want ErrSetupDone", err)
	}
	if n, err := st.CountUsers(t.Context()); err != nil || n != 1 {
		t.Fatalf("CountUsers=%d err=%v, want 1", n, err)
	}
}
