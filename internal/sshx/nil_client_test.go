package sshx

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

func TestNilClientReturnsError(t *testing.T) {
	ctx := context.Background()

	if _, err := Output(ctx, nil, "echo hi", 1024); !errors.Is(err, ErrNilClient) {
		t.Fatalf("Output(nil) err = %v, want ErrNilClient", err)
	}

	var execReleased atomic.Int32
	if _, err := Exec(ctx, nil, "echo hi", 1024, ExecOptions{
		Release: func() { execReleased.Add(1) },
	}); !errors.Is(err, ErrNilClient) {
		t.Fatalf("Exec(nil) err = %v, want ErrNilClient", err)
	}
	if execReleased.Load() != 1 {
		t.Fatalf("Exec(nil) Release calls = %d, want 1", execReleased.Load())
	}

	var dialReleased atomic.Int32
	if _, err := DialVia(ctx, nil, "tcp", "127.0.0.1:8080", DialOptions{
		Aux:     true,
		Release: func() { dialReleased.Add(1) },
	}); !errors.Is(err, ErrNilClient) {
		t.Fatalf("DialVia(nil) err = %v, want ErrNilClient", err)
	}
	if dialReleased.Load() != 1 {
		t.Fatalf("DialVia(nil) Release calls = %d, want 1", dialReleased.Load())
	}

	if _, _, err := openForwarded(nil, "tcp", "127.0.0.1:8080"); !errors.Is(err, ErrNilClient) {
		t.Fatalf("openForwarded(nil) err = %v, want ErrNilClient", err)
	}

	if _, err := AcquireSession(ctx, nil, SessionAux, true, 0); !errors.Is(err, ErrNilClient) {
		t.Fatalf("AcquireSession(nil) err = %v, want ErrNilClient", err)
	}
	if got := SessionInUse(nil); got != 0 {
		t.Fatalf("SessionInUse(nil) = %d, want 0", got)
	}
	if got := SessionClassInUse(nil, SessionAux); got != 0 {
		t.Fatalf("SessionClassInUse(nil) = %d, want 0", got)
	}
}
