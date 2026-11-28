package gw

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestWatchBackgroundNotifyDemandAndAgentStatusDelivery(t *testing.T) {
	d := startFakeWatchDaemon(t, "ep-notify-1")
	mgr, _, uid, hid, _, _ := setupWatchManagerHarness(t, d, 100*time.Millisecond, time.Hour)

	var notifyWanted atomic.Bool
	notifyWanted.Store(true)

	type statusDelivery struct {
		refs []HostUserRef
		ev   proto.AgentStatusEventData
	}
	statusCh := make(chan statusDelivery, 4)
	discCh := make(chan []HostUserRef, 4)

	mgr.SetAgentStatusCallbacks(
		func(refs []HostUserRef, ev proto.AgentStatusEventData) {
			statusCh <- statusDelivery{refs: refs, ev: ev}
		},
		func(refs []HostUserRef) {
			discCh <- refs
		},
		func(userID, hostID int64) bool {
			return notifyWanted.Load() && userID == uid && hostID == hid
		},
	)

	// No browsers connected at all: triggering watch reconcile for user should
	// subscribe agent.watch on the already-connected sharedConn.
	mgr.ReconcileWatchForUser(uid)
	select {
	case <-d.watchCallCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for agent.watch with background notify demand")
	}
	waitCond(t, 2*time.Second, "watch active without browsers", func() bool {
		return mgr.WatchSubscribedForHost(hid) && mgr.IsAgentStatusEligible(uid, hid)
	})

	// Emit agent.status from daemon -> gateway forwards to OnAgentStatus with HostUserRef.
	d.emitEvent(proto.EventAgentStatus, proto.AgentStatusEventData{
		Socket:    "/tmp/herdr.sock",
		PaneID:    "w1:p1",
		Workspace: "corral",
		Agent:     "claude",
		From:      "working",
		To:        "done",
	})
	select {
	case got := <-statusCh:
		if len(got.refs) != 1 || got.refs[0].HostID != hid || got.refs[0].UserID != uid {
			t.Fatalf("unexpected refs: %+v", got.refs)
		}
		if got.refs[0].Fingerprint == "" || got.refs[0].SSHUser == "" {
			t.Fatalf("expected canonical account identity on HostUserRef, got %+v", got.refs[0])
		}
		if got.ev.PaneID != "w1:p1" || got.ev.To != "done" || got.ev.From != "working" {
			t.Fatalf("unexpected event: %+v", got.ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnAgentStatus callback")
	}

	// User disables notifications (and no browsers are open) -> ReconcileWatchForUser
	// starts grace delay and unsubscribes agent.watch.
	notifyWanted.Store(false)
	mgr.ReconcileWatchForUser(uid)
	select {
	case <-d.unwatchCallCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for agent.unwatch after notify demand cleared")
	}

	// Detaching the host notifies OnHostDisconnected and marks host ineligible.
	mgr.DetachHost(hid)
	select {
	case refs := <-discCh:
		if len(refs) != 1 || refs[0].HostID != hid || refs[0].UserID != uid {
			t.Fatalf("unexpected disconnect refs: %+v", refs)
		}
		if refs[0].Fingerprint == "" || refs[0].SSHUser == "" {
			t.Fatalf("expected canonical account identity on disconnect HostUserRef, got %+v", refs[0])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnHostDisconnected")
	}
	if mgr.IsAgentStatusEligible(uid, hid) {
		t.Fatal("detached host must not be eligible for agent status notifications")
	}
}
