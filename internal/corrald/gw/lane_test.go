package gw

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestAccountLaneSerializesAndFlushesCallbacksOutOfLane(t *testing.T) {
	mgr := NewManager(ManagerConfig{GatewayID: "gw-lane-unit"})
	t.Cleanup(mgr.Close)

	acct := accountKey{Fingerprint: "fp-unit-1", Username: "svcuser"}
	reentered := make(chan struct{})
	mgr.SetWatchCallbacks(nil, func(_ []int64) {
		// Re-entering the same lane from a synchronous callback must not deadlock.
		if err := mgr.withLane(context.Background(), acct, laneJobAttach, func(context.Context, *laneEffects) error {
			return nil
		}); err != nil {
			t.Errorf("callback re-enter withLane: %v", err)
		}
		close(reentered)
	})

	if err := mgr.withLane(context.Background(), acct, laneJobAttach, func(_ context.Context, fx *laneEffects) error {
		fx.addCoverage(42)
		return nil
	}); err != nil {
		t.Fatalf("withLane: %v", err)
	}
	waitChan(t, reentered, "callback lane re-entry")
}

func TestAccountLaneCancelledRecoveryWhileQueuedDoesNotRun(t *testing.T) {
	laneWait := make(chan struct{}, 1)
	mgr := NewManager(ManagerConfig{
		GatewayID: "gw-lane-unit-2",
		OnLaneWait: func(_, _ string) {
			select {
			case laneWait <- struct{}{}:
			default:
			}
		},
	})
	t.Cleanup(mgr.Close)

	acct := accountKey{Fingerprint: "fp-unit-2", Username: "svcuser"}
	holdGate := newTestGate()
	t.Cleanup(holdGate.Release)

	holderDone := make(chan struct{})
	go func() {
		defer close(holderDone)
		_ = mgr.withLane(context.Background(), acct, laneJobAttach, func(context.Context, *laneEffects) error {
			holdGate.EnterAndWait()
			return nil
		})
	}()
	holdGate.WaitEntered(t, "lane holder")

	sc := newSharedConn(connKey{Fingerprint: acct.Fingerprint, Username: acct.Username, SharedID: 1})
	mgr.mu.Lock()
	mgr.conns[sc.key] = sc
	mgr.mu.Unlock()

	recCtx, recID, recCancel := mgr.registerConnRecovery(sc)
	t.Cleanup(func() { mgr.clearConnRecovery(sc, recID, recCancel) })

	var ran atomic.Bool
	recDone := make(chan error, 1)
	go func() {
		recDone <- mgr.withLane(recCtx, acct, laneJobRecovery, func(context.Context, *laneEffects) error {
			ran.Store(true)
			return nil
		})
	}()
	waitChan(t, laneWait, "recovery queued on lane")

	// Cancel the registered per-connection recovery while it is still queued.
	mgr.cancelConnRecovery(sc)
	holdGate.Release()

	waitChan(t, holderDone, "lane holder")
	select {
	case err := <-recDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled for cancelled queued recovery, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cancelled recovery")
	}
	if ran.Load() {
		t.Fatal("recovery cancelled while queued must not run when it gets the lane")
	}
}
