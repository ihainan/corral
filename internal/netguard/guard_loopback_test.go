package netguard

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

func TestGuardResolveLoopbackError(t *testing.T) {
	allowed := []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/0"),
		netip.MustParsePrefix("::/0"),
	}
	denied := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("169.254.0.0/16"),
	}
	g := New(allowed, denied)

	cases := []struct {
		addr         string
		wantLoopback bool
	}{
		{"127.0.0.1", true},
		{"127.0.0.2", true},
		{"::1", true},
		{"::ffff:127.0.0.1", true},
		{"64:ff9b::7f00:1", true},
		{"169.254.169.254", false},
	}
	for _, tc := range cases {
		t.Run(tc.addr, func(t *testing.T) {
			_, err := g.Resolve(context.Background(), tc.addr)
			if !errors.Is(err, ErrForbidden) {
				t.Fatalf("Resolve(%s) err = %v, want ErrForbidden", tc.addr, err)
			}
			if got := errors.Is(err, ErrForbiddenLoopback); got != tc.wantLoopback {
				t.Fatalf("Resolve(%s) Is(ErrForbiddenLoopback) = %v, want %v (err=%v)", tc.addr, got, tc.wantLoopback, err)
			}
		})
	}
}
