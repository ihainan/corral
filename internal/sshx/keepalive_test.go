package sshx

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/testutil"
)

func TestKeepaliveDetectsDeadWithin60s(t *testing.T) {
	// Verify default production parameters detect a dead connection within 60s
	// even if the drop occurs right after a successful probe:
	// 3 ticks * 15s + 10s reply timeout = 55s <= 60s.
	worstCase := time.Duration(keepaliveMaxMisses)*keepaliveInterval + keepaliveTimeout
	if worstCase > 60*time.Second {
		t.Fatalf("default keepalive worst-case detection = %v, want <= 60s", worstCase)
	}

	origInterval, origTimeout, origMisses := keepaliveInterval, keepaliveTimeout, keepaliveMaxMisses
	keepaliveInterval = 20 * time.Millisecond
	keepaliveTimeout = 25 * time.Millisecond
	keepaliveMaxMisses = 2
	t.Cleanup(func() {
		keepaliveInterval = origInterval
		keepaliveTimeout = origTimeout
		keepaliveMaxMisses = origMisses
	})

	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	srv.SetDropKeepalives(true)
	guard := netguard.New([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}, nil)
	res, err := Dial(context.Background(), guard, Target{
		Address:  "127.0.0.1",
		Port:     srv.Addr.Port,
		User:     "u",
		Password: "p",
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer res.Client.Close()

	closed := make(chan struct{})
	go func() {
		_ = res.Client.Wait()
		close(closed)
	}()

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("keepalive did not close unresponsive SSH client in time")
	}
}
