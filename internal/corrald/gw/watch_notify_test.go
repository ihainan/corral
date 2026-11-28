package gw

import (
	"encoding/json"
	"net"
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

// p2c fix4 #4: events delivered on the new connection right after the Resume
// reply — BEFORE reconnectSharedConn finishes Health/Watch and assigns
// sc.client = newClient — must still be delivered and pass IsAgentStatusEligible,
// while events from an old, closed connection must NOT be delivered.
func TestWatchReconnectEventRightAfterResumeIsEligible(t *testing.T) {
	d := startFakeWatchDaemon(t, "ep-resume-gap")
	mgr, _, uid, hid, _, _ := setupWatchManagerHarness(t, d, 100*time.Millisecond, time.Hour)

	type statusCheck struct {
		ev       proto.AgentStatusEventData
		eligible bool
	}
	statusCh := make(chan statusCheck, 8)
	snapCh := make(chan []proto.AgentStatusPane, 4)

	mgr.SetAgentStatusCallbacks(
		func(refs []HostUserRef, ev proto.AgentStatusEventData) {
			statusCh <- statusCheck{
				ev:       ev,
				eligible: mgr.IsAgentStatusEligible(uid, hid),
			}
		},
		nil,
		func(userID, hostID int64) bool {
			return userID == uid && hostID == hid
		},
	)
	mgr.SetAgentStatusSnapshotCallback(func(refs []HostUserRef, panes []proto.AgentStatusPane) {
		snapCh <- append([]proto.AgentStatusPane(nil), panes...)
	})

	mgr.ReconcileWatchForUser(uid)
	select {
	case <-d.watchCallCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial agent.watch")
	}
	waitCond(t, 2*time.Second, "initial watch active", func() bool {
		return mgr.WatchSubscribedForHost(hid) && mgr.IsAgentStatusEligible(uid, hid)
	})

	// Locate sc and capture the old client so we can close it and simulate the
	// reconnect switch while MethodDaemonHealth holds before sc.client = newClient.
	mgr.mu.Lock()
	key := mgr.hostConn[hid]
	sc := mgr.conns[key]
	mgr.mu.Unlock()
	if sc == nil {
		t.Fatal("expected sharedConn")
	}
	sc.mu.Lock()
	oldClient := sc.client
	sc.mu.Unlock()

	healthGate := make(chan struct{})
	resumeSentCh := make(chan struct{}, 1)
	d.mu.Lock()
	// Next Health call on the reconnecting client will block until healthGate closes,
	// keeping sc.client pointing to the old closed client while the post-Resume event arrives.
	d.healthBlockOnCall = d.healthCalls + 1
	d.healthBlockCh = healthGate
	d.watchHerdrSnap = true
	d.watchHerdrPanes = []proto.AgentStatusPane{{
		Socket:     "/tmp/herdr.sock",
		PaneID:     "w1:p1",
		Status:     "blocked",
		TerminalID: "tid-r",
		StateSeq:   42,
	}}
	d.onResumeReply = func(callNum int, c net.Conn) {
		if callNum < 2 {
			return
		}
		// Immediately send an agent.status event right after the Resume reply,
		// before Health/Watch complete and before sc.client = newClient.
		raw, _ := json.Marshal(proto.AgentStatusEventData{
			Socket:     "/tmp/herdr.sock",
			PaneID:     "w1:p1",
			Workspace:  "corral",
			Agent:      "claude",
			TerminalID: "tid-r",
			StateSeq:   42,
			From:       "working",
			To:         "blocked",
		})
		_ = proto.WriteJSON(c, proto.Event{
			Event: proto.EventAgentStatus,
			Epoch: "ep-resume-gap",
			Seq:   99,
			Data:  raw,
		})
		select {
		case resumeSentCh <- struct{}{}:
		default:
		}
	}
	d.mu.Unlock()

	// Trigger real unexpected disconnect + automatic recovery so monitorConn
	// transitions the host through StateLost -> tryRestartSharedConn ->
	// reconnectSharedConn while MethodDaemonHealth holds before sc.client = newClient.
	mgr.restartBackoffs = []time.Duration{15 * time.Millisecond}
	_ = oldClient.Close()
	waitCond(t, 2*time.Second, "old client closed", func() bool { return oldClient.Closed() })

	// Wait for the event sent immediately after Resume reply (BEFORE closing healthGate!).
	select {
	case <-resumeSentCh:
	case <-time.After(3 * time.Second):
		close(healthGate)
		t.Fatal("timed out waiting for reconnect Resume reply")
	}

	select {
	case got := <-statusCh:
		if got.ev.PaneID != "w1:p1" || got.ev.To != "blocked" || got.ev.StateSeq != 42 {
			close(healthGate)
			t.Fatalf("unexpected event after Resume: %+v", got.ev)
		}
		if !got.eligible {
			close(healthGate)
			t.Fatal("IsAgentStatusEligible must be true for event delivered between Resume and sc.client swap")
		}
	case <-time.After(3 * time.Second):
		close(healthGate)
		t.Fatal("event delivered right after Resume reply was dropped before sc.client swap")
	}

	// An event arriving from the old, closed client during/after the switch must
	// still be ignored.
	oldRaw, _ := json.Marshal(proto.AgentStatusEventData{
		Socket: "/tmp/herdr.sock",
		PaneID: "w1:stale",
		From:   "working",
		To:     "blocked",
	})
	mgr.handleDaemonEvent(sc, oldClient, proto.Event{
		Event: proto.EventAgentStatus,
		Epoch: "ep-resume-gap",
		Seq:   100,
		Data:  oldRaw,
	})
	select {
	case got := <-statusCh:
		close(healthGate)
		t.Fatalf("event from old closed client must be dropped, got %+v", got)
	case <-time.After(80 * time.Millisecond):
	}

	// Let Health + Watch finish and verify recovery promotes newClient and emits the herdr snapshot.
	close(healthGate)
	select {
	case panes := <-snapCh:
		if len(panes) != 1 || panes[0].PaneID != "w1:p1" || panes[0].StateSeq != 42 {
			t.Fatalf("unexpected post-reconnect snapshot panes: %+v", panes)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-reconnect agent status snapshot callback")
	}
	waitCond(t, 2*time.Second, "reconnected client promoted", func() bool {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		return sc.client != nil && sc.client != oldClient && !sc.client.Closed() && sc.pendingClient == nil
	})
}
