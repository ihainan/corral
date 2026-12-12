package store

import (
	"errors"
	"sync"
	"testing"
)

func TestCreateFirstAdminAndSSOAdminAtomic(t *testing.T) {
	t.Run("password_then_sso_and_password_rejected", func(t *testing.T) {
		st, err := OpenMemory()
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		uid, err := st.CreateFirstAdmin(t.Context(), "root", "Root", "hash-1")
		if err != nil || uid == 0 {
			t.Fatalf("CreateFirstAdmin: uid=%d err=%v", uid, err)
		}
		if _, err := st.CreateFirstAdmin(t.Context(), "root2", "Root 2", "hash-2"); !errors.Is(err, ErrAlreadySetup) {
			t.Fatalf("second CreateFirstAdmin: got %v, want ErrAlreadySetup", err)
		}
		if _, err := st.CreateFirstSSOAdmin(t.Context(), &OIDCIdentity{
			Issuer: "https://idp.example.com", Subject: "sub-1",
		}, "sso-root", "SSO Root"); !errors.Is(err, ErrAlreadySetup) {
			t.Fatalf("CreateFirstSSOAdmin after password admin: got %v, want ErrAlreadySetup", err)
		}
		if n, err := st.CountUsers(t.Context()); err != nil || n != 1 {
			t.Fatalf("CountUsers: n=%d err=%v, want 1", n, err)
		}
	})

	t.Run("sso_then_password_rejected", func(t *testing.T) {
		st, err := OpenMemory()
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		uid, err := st.CreateFirstSSOAdmin(t.Context(), &OIDCIdentity{
			Issuer: "https://idp.example.com", Subject: "sub-1",
		}, "sso-root", "SSO Root")
		if err != nil || uid == 0 {
			t.Fatalf("CreateFirstSSOAdmin: uid=%d err=%v", uid, err)
		}
		if _, err := st.CreateFirstAdmin(t.Context(), "root", "Root", "hash-1"); !errors.Is(err, ErrAlreadySetup) {
			t.Fatalf("CreateFirstAdmin after SSO admin: got %v, want ErrAlreadySetup", err)
		}
		if n, err := st.CountUsers(t.Context()); err != nil || n != 1 {
			t.Fatalf("CountUsers: n=%d err=%v, want 1", n, err)
		}
	})

	t.Run("concurrent_password_and_sso_only_one_wins", func(t *testing.T) {
		for iter := range 10 {
			st, err := OpenMemory()
			if err != nil {
				t.Fatal(err)
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			errs := make([]error, 2)

			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_, errs[0] = st.CreateFirstAdmin(t.Context(), "root-pw", "Root PW", "hash-1")
			}()
			go func() {
				defer wg.Done()
				<-start
				_, errs[1] = st.CreateFirstSSOAdmin(t.Context(), &OIDCIdentity{
					Issuer: "https://idp.example.com", Subject: "sub-race",
				}, "root-sso", "Root SSO")
			}()
			close(start)
			wg.Wait()

			wins := 0
			already := 0
			for _, e := range errs {
				if e == nil {
					wins++
				} else if errors.Is(e, ErrAlreadySetup) {
					already++
				} else {
					t.Fatalf("iter %d: unexpected error %v", iter, e)
				}
			}
			if wins != 1 || already != 1 {
				t.Fatalf("iter %d: wins=%d already=%d errs=%v, want 1 win and 1 ErrAlreadySetup", iter, wins, already, errs)
			}
			if n, err := st.CountUsers(t.Context()); err != nil || n != 1 {
				t.Fatalf("iter %d: CountUsers=%d err=%v, want 1", iter, n, err)
			}
			_ = st.Close()
		}
	})
}
