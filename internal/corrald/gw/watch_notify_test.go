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

	// Let Health + Watch finish and verify recovery promotes newClient.
	close(healthGate)
	waitCond(t, 2*time.Second, "reconnected client promoted", func() bool {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		return sc.client != nil && sc.client != oldClient && !sc.client.Closed() && sc.pendingClient == nil
	})
}

// p2c fix5 #3: once pendingClient is registered on a connection switch, events
// from the STILL-OPEN old client must be dropped regardless of their seq, and
// event delivery on the sharedConn must be strictly serialized (only one
// client's events delivered at a time).
func TestWatchConnectionSwitchDropsOldClientEventsEvenWithHigherSeqAndSerializes(t *testing.T) {
	d := startFakeWatchDaemon(t, "ep-switch-serial")
	mgr, _, uid, hid, _, _ := setupWatchManagerHarness(t, d, 100*time.Millisecond, time.Hour)

	var inCallback atomic.Int32
	var maxConcurrent atomic.Int32
	callbackBlock := make(chan struct{})
	callbackEntered := make(chan string, 8)
	statusCh := make(chan proto.AgentStatusEventData, 16)
	discCh := make(chan []HostUserRef, 8)

	mgr.SetAgentStatusCallbacks(
		func(refs []HostUserRef, ev proto.AgentStatusEventData) {
			cur := inCallback.Add(1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inCallback.Add(-1)
			callbackEntered <- ev.PaneID
			if ev.PaneID == "w1:serialize" {
				<-callbackBlock
			}
			statusCh <- ev
		},
		func(refs []HostUserRef) {
			discCh <- refs
		},
		func(userID, hostID int64) bool {
			return userID == uid && hostID == hid
		},
	)

	mgr.ReconcileWatchForUser(uid)
	select {
	case <-d.watchCallCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial agent.watch")
	}
	waitCond(t, 2*time.Second, "initial watch active", func() bool {
		return mgr.WatchSubscribedForHost(hid) && mgr.IsAgentStatusEligible(uid, hid)
	})

	mgr.mu.Lock()
	sc := mgr.conns[mgr.hostConn[hid]]
	mgr.mu.Unlock()
	sc.mu.Lock()
	oldClient := sc.client
	sc.mu.Unlock()

	healthGate := make(chan struct{})
	resumeSentCh := make(chan struct{}, 1)
	d.mu.Lock()
	d.healthBlockOnCall = d.healthCalls + 1
	d.healthBlockCh = healthGate
	d.onResumeReply = func(callNum int, c net.Conn) {
		if callNum != 2 {
			return
		}
		raw, _ := json.Marshal(proto.AgentStatusEventData{
			Socket:     "/tmp/herdr.sock",
			PaneID:     "w1:new",
			TerminalID: "tid-new",
			StateSeq:   4,
			From:       "working",
			To:         "blocked",
		})
		_ = proto.WriteJSON(c, proto.Event{
			Event: proto.EventAgentStatus,
			Epoch: "ep-switch-serial",
			Seq:   4,
			Data:  raw,
		})
		select {
		case resumeSentCh <- struct{}{}:
		default:
		}
	}
	d.mu.Unlock()

	// Trigger hot-update reconnect via EventDaemonReconnect while oldClient is STILL OPEN!
	d.emitEvent(proto.EventDaemonReconnect, proto.ReconnectEventData{Reason: "handoff", NewRelease: 2000})

	// Before Resume runs on newClient, reconnectSharedConn must fire OnHostDisconnected
	// with ConnectionLost=true to immediately clear prior alerts on the account.
	select {
	case refs := <-discCh:
		if len(refs) != 1 || !refs[0].ConnectionLost {
			close(healthGate)
			t.Fatalf("expected ConnectionLost=true disconnect notification on handoff switch, got %+v", refs)
		}
	case <-time.After(3 * time.Second):
		close(healthGate)
		t.Fatal("timed out waiting for ConnectionLost disconnect callback during handoff")
	}

	select {
	case <-resumeSentCh:
	case <-time.After(3 * time.Second):
		close(healthGate)
		t.Fatal("timed out waiting for new client Resume reply")
	}

	// New client's event must arrive first.
	select {
	case ev := <-statusCh:
		if ev.PaneID != "w1:new" || ev.To != "blocked" {
			close(healthGate)
			t.Fatalf("unexpected new client event: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		close(healthGate)
		t.Fatal("timed out waiting for new client post-Resume event")
	}
	<-callbackEntered

	// Confirm oldClient is STILL OPEN (not closed), and sc.pendingClient is the new client.
	if oldClient.Closed() {
		close(healthGate)
		t.Fatal("test setup expected oldClient to still be open during switch")
	}

	// Send events from the STILL-OPEN oldClient with BOTH lower seq (3) and higher seq (999):
	// BOTH must be dropped because pendingClient has already taken over.
	for _, tc := range []struct {
		seq  uint64
		pane string
	}{
		{seq: 3, pane: "w1:old-lower"},
		{seq: 999, pane: "w1:old-higher"},
	} {
		oldRaw, _ := json.Marshal(proto.AgentStatusEventData{
			Socket: "/tmp/herdr.sock",
			PaneID: tc.pane,
			From:   "blocked",
			To:     "working",
		})
		mgr.handleDaemonEvent(sc, oldClient, proto.Event{
			Event: proto.EventAgentStatus,
			Epoch: "ep-switch-serial",
			Seq:   tc.seq,
			Data:  oldRaw,
		})
	}
	select {
	case ev := <-statusCh:
		close(healthGate)
		t.Fatalf("event from still-open old client must be dropped once pendingClient is registered, got %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}

	// Verify serialization on sc: while one event callback is in progress, a concurrent
	// event from the active client must wait rather than overlapping.
	sc.mu.Lock()
	activeClient := sc.pendingClient
	sc.mu.Unlock()
	serRaw1, _ := json.Marshal(proto.AgentStatusEventData{Socket: "/tmp/herdr.sock", PaneID: "w1:serialize", From: "working", To: "blocked"})
	serRaw2, _ := json.Marshal(proto.AgentStatusEventData{Socket: "/tmp/herdr.sock", PaneID: "w1:after-serialize", From: "blocked", To: "working"})

	done1 := make(chan struct{})
	done2 := make(chan struct{})
	go func() {
		mgr.handleDaemonEvent(sc, activeClient, proto.Event{Event: proto.EventAgentStatus, Epoch: "ep-switch-serial", Seq: 5, Data: serRaw1})
		close(done1)
	}()
	if got := <-callbackEntered; got != "w1:serialize" {
		close(callbackBlock)
		close(healthGate)
		t.Fatalf("expected w1:serialize to enter callback, got %q", got)
	}
	go func() {
		mgr.handleDaemonEvent(sc, activeClient, proto.Event{Event: proto.EventAgentStatus, Epoch: "ep-switch-serial", Seq: 6, Data: serRaw2})
		close(done2)
	}()
	select {
	case got := <-callbackEntered:
		close(callbackBlock)
		close(healthGate)
		t.Fatalf("concurrent event %q overlapped in-flight callback", got)
	case <-time.After(60 * time.Millisecond):
	}
	close(callbackBlock)
	<-done1
	<-done2
	if maxConcurrent.Load() != 1 {
		close(healthGate)
		t.Fatalf("expected max 1 concurrent callback on sharedConn, got %d", maxConcurrent.Load())
	}

	close(healthGate)
	waitCond(t, 3*time.Second, "handoff completed", func() bool {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		return sc.client != nil && sc.client != oldClient && !sc.client.Closed() && sc.pendingClient == nil
	})
}

// p2c fix6 #5: Resume replay collapses replayed agent.status events to the
// last event per (socket, pane) before delivering:
//   - a pane that went blocked -> working during disconnect delivers ONLY working
//     (no stale blocked needs-you);
//   - a pane whose last replayed state is still blocked IS delivered as a normal transition;
//   - same pane ID on a different socket is tracked independently.
func TestWatchResumeReplayCollapsesPerSocketPane(t *testing.T) {
	d := startFakeWatchDaemon(t, "ep-replay-collapse")
	mgr, _, uid, hid, _, _ := setupWatchManagerHarness(t, d, 100*time.Millisecond, time.Hour)

	statusCh := make(chan proto.AgentStatusEventData, 16)
	mgr.SetAgentStatusCallbacks(
		func(refs []HostUserRef, ev proto.AgentStatusEventData) {
			statusCh <- ev
		},
		nil,
		func(userID, hostID int64) bool {
			return userID == uid && hostID == hid
		},
	)

	mgr.ReconcileWatchForUser(uid)
	select {
	case <-d.watchCallCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial agent.watch")
	}
	waitCond(t, 2*time.Second, "initial watch active", func() bool {
		return mgr.WatchSubscribedForHost(hid) && mgr.IsAgentStatusEligible(uid, hid)
	})

	mgr.mu.Lock()
	sc := mgr.conns[mgr.hostConn[hid]]
	mgr.mu.Unlock()
	sc.mu.Lock()
	oldClient := sc.client
	sc.mu.Unlock()

	d.mu.Lock()
	d.resumeReplayed = 4
	d.resumeCurrentSeq = 14
	d.onResumeReply = func(callNum int, c net.Conn) {
		if callNum != 2 {
			return
		}
		frames := []struct {
			seq uint64
			ev  proto.AgentStatusEventData
		}{
			{11, proto.AgentStatusEventData{Socket: "/tmp/a.sock", PaneID: "w1:p1", TerminalID: "t1", StateSeq: 1, From: "working", To: "blocked"}},
			{12, proto.AgentStatusEventData{Socket: "/tmp/a.sock", PaneID: "w1:p2", TerminalID: "t2", StateSeq: 2, From: "working", To: "blocked"}},
			{13, proto.AgentStatusEventData{Socket: "/tmp/a.sock", PaneID: "w1:p1", TerminalID: "t1", StateSeq: 2, From: "blocked", To: "working"}},
			{14, proto.AgentStatusEventData{Socket: "/tmp/b.sock", PaneID: "w1:p1", TerminalID: "tb", StateSeq: 1, From: "working", To: "blocked"}},
		}
		for _, f := range frames {
			raw, _ := json.Marshal(f.ev)
			_ = proto.WriteJSON(c, proto.Event{
				Event: proto.EventAgentStatus,
				Epoch: "ep-replay-collapse",
				Seq:   f.seq,
				Data:  raw,
			})
		}
	}
	d.mu.Unlock()

	mgr.restartBackoffs = []time.Duration{15 * time.Millisecond}
	_ = oldClient.Close()

	var got []proto.AgentStatusEventData
	deadline := time.After(4 * time.Second)
	for len(got) < 3 {
		select {
		case ev := <-statusCh:
			got = append(got, ev)
		case <-deadline:
			t.Fatalf("timed out waiting for 3 collapsed replay events; got %+v", got)
		}
	}
	// Ensure no 4th (stale blocked) event arrived.
	select {
	case extra := <-statusCh:
		t.Fatalf("stale replayed blocked event was not collapsed, got extra %+v (all=%+v)", extra, got)
	case <-time.After(100 * time.Millisecond):
	}

	if got[0].Socket != "/tmp/a.sock" || got[0].PaneID != "w1:p2" || got[0].To != "blocked" {
		t.Fatalf("event[0] expected (/tmp/a.sock, w1:p2, blocked), got %+v", got[0])
	}
	if got[1].Socket != "/tmp/a.sock" || got[1].PaneID != "w1:p1" || got[1].To != "working" {
		t.Fatalf("event[1] expected (/tmp/a.sock, w1:p1, working), got %+v", got[1])
	}
	if got[2].Socket != "/tmp/b.sock" || got[2].PaneID != "w1:p1" || got[2].To != "blocked" {
		t.Fatalf("event[2] expected (/tmp/b.sock, w1:p1, blocked), got %+v", got[2])
	}
}
