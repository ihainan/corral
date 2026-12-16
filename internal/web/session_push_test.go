package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func waitSessionStateMsg(t *testing.T, rd *wsPushReader, wantSession, wantState string, timeout time.Duration) wsPushMsg {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			t.Fatalf("timed out waiting for session_state(session=%s, state=%s)", wantSession, wantState)
		}
		m := rd.next(t, rem)
		if m.T == "session_state" && m.Session == wantSession && m.State == wantState {
			return m
		}
	}
}

func expectNoSessionStateMsg(t *testing.T, rd *wsPushReader, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			return
		}
		select {
		case m := <-rd.ch:
			if m.T == "session_state" {
				t.Fatalf("unexpected session_state push: %+v", m)
			}
		case <-rd.closed:
			t.Fatalf("events ws closed unexpectedly")
		case <-time.After(rem):
			return
		}
	}
}

// TestSessionLifecyclePushPermissions verifies that opening, closing, and
// sharing/unsharing a session on a host WITHOUT corrald pushes session_state
// hints over /api/events/ws strictly to users who can view the session (never
// leaking the session or host ID to unrelated users).
func TestSessionLifecyclePushPermissions(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")
	charlie := h.member(admin, "charlie")

	srv := h.sshServer(t.TempDir())
	bobID := int64(bob.do("GET", "/api/me", nil).json()["id"].(float64))

	// Create Alice's host (no corrald installed, not covered).
	hostResp := alice.do("POST", "/api/hosts", map[string]any{
		"name":     "plain-box",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, hostResp, http.StatusCreated, "create alice host")
	hostID := int64(hostResp.json()["id"].(float64))

	// Connect /api/events/ws for Alice, Bob, and Charlie (none watching any host yet).
	wsAlice, _, err := dialEventsWS(t, h, alice, h.cfg.Origin())
	if err != nil {
		t.Fatal(err)
	}
	defer wsAlice.CloseNow()
	rdAlice := startPushReader(wsAlice)
	_ = rdAlice.next(t, 2*time.Second) // initial cover=[]

	wsBob, _, err := dialEventsWS(t, h, bob, h.cfg.Origin())
	if err != nil {
		t.Fatal(err)
	}
	defer wsBob.CloseNow()
	rdBob := startPushReader(wsBob)
	_ = rdBob.next(t, 2*time.Second) // initial cover=[]

	wsCharlie, _, err := dialEventsWS(t, h, charlie, h.cfg.Origin())
	if err != nil {
		t.Fatal(err)
	}
	defer wsCharlie.CloseNow()
	rdCharlie := startPushReader(wsCharlie)
	_ = rdCharlie.next(t, 2*time.Second) // initial cover=[]

	// 1. Alice opens a session on an uncovered host -> Alice receives running hint;
	//    Bob and Charlie receive nothing.
	openResp := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, openResp, http.StatusCreated, "open alice session 1")
	sessID := openResp.json()["id"].(string)

	gotOpen := waitSessionStateMsg(t, rdAlice, sessID, "running", 2*time.Second)
	if gotOpen.Host != hostID {
		t.Fatalf("alice open session_state host=%d, want %d", gotOpen.Host, hostID)
	}
	expectNoSessionStateMsg(t, rdBob, 150*time.Millisecond)
	expectNoSessionStateMsg(t, rdCharlie, 150*time.Millisecond)

	// 2. Alice shares the session with Bob -> Alice and Bob both receive hints
	//    (Bob MUST NOT receive Alice's private hostID); Charlie receives nothing.
	shareResp := alice.do("POST", "/api/sessions/"+sessID+"/shares", map[string]any{"username": "bob"})
	mustStatus(t, shareResp, http.StatusOK, "share with bob")

	_ = waitSessionStateMsg(t, rdAlice, sessID, "running", 2*time.Second)
	bobShare := waitSessionStateMsg(t, rdBob, sessID, "running", 2*time.Second)
	if bobShare.Host != 0 {
		t.Fatalf("bob share hint must not leak owner host_id, got %d", bobShare.Host)
	}
	expectNoSessionStateMsg(t, rdCharlie, 150*time.Millisecond)

	// 3. Alice revokes Bob's share -> Alice gets update, Bob gets closed (host=0),
	//    Charlie receives nothing.
	unshareResp := alice.do("DELETE", fmt.Sprintf("/api/sessions/%s/shares/%d", sessID, bobID), nil)
	mustStatus(t, unshareResp, http.StatusOK, "unshare bob")

	_ = waitSessionStateMsg(t, rdAlice, sessID, "running", 2*time.Second)
	bobRevoke := waitSessionStateMsg(t, rdBob, sessID, "closed", 2*time.Second)
	if bobRevoke.Host != 0 {
		t.Fatalf("bob unshare hint must not leak owner host_id, got %d", bobRevoke.Host)
	}
	expectNoSessionStateMsg(t, rdCharlie, 150*time.Millisecond)

	// 4. Re-share with Bob, then Alice closes the session -> Alice and Bob both
	//    receive closed; Charlie receives nothing.
	mustStatus(t, alice.do("POST", "/api/sessions/"+sessID+"/shares", map[string]any{"username": "bob"}), http.StatusOK, "re-share with bob")
	_ = waitSessionStateMsg(t, rdAlice, sessID, "running", 2*time.Second)
	_ = waitSessionStateMsg(t, rdBob, sessID, "running", 2*time.Second)

	mustStatus(t, alice.do("DELETE", "/api/sessions/"+sessID, nil), http.StatusOK, "close shared session")
	gotClose := waitSessionStateMsg(t, rdAlice, sessID, "closed", 2*time.Second)
	if gotClose.Host != hostID {
		t.Fatalf("alice close session_state host=%d, want %d", gotClose.Host, hostID)
	}
	bobClose := waitSessionStateMsg(t, rdBob, sessID, "closed", 2*time.Second)
	if bobClose.Host != 0 {
		t.Fatalf("bob close hint must not leak owner host_id, got %d", bobClose.Host)
	}
	expectNoSessionStateMsg(t, rdCharlie, 150*time.Millisecond)

	// 5. Alice opens and closes a private (unshared) session -> ONLY Alice receives hints.
	openResp2 := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, openResp2, http.StatusCreated, "open alice session 2")
	sessID2 := openResp2.json()["id"].(string)
	_ = waitSessionStateMsg(t, rdAlice, sessID2, "running", 2*time.Second)
	mustStatus(t, alice.do("DELETE", "/api/sessions/"+sessID2, nil), http.StatusOK, "close alice session 2")
	_ = waitSessionStateMsg(t, rdAlice, sessID2, "closed", 2*time.Second)
	expectNoSessionStateMsg(t, rdBob, 150*time.Millisecond)
	expectNoSessionStateMsg(t, rdCharlie, 150*time.Millisecond)
}

// TestPairedAgentsPushSuppression reproduces the 1-second-apart paired agents
// push storm caused by HandleAgentChanged unconditionally turning short-lived
// AddedPIDs/RemovedPIDs pairs and unmatched ChangedLogs writes into {"t":"agents"}
// hints even when no session summary changed, while verifying real agent changes
// (herdr/tmux semantic summary changes) still notify immediately.
func TestPairedAgentsPushSuppression(t *testing.T) {
	v1Dir, _ := buildTestCorraldDist(t)
	h, _, _, uid, hostID, rd := setupCoveredAgentsEventsWS(t, v1Dir, "paired-push-box", nil)

	// 1. Short-lived child process appearing on tick T and exiting on tick T+1
	//    (AddedPIDs followed by RemovedPIDs) plus repeated unmatched log writes
	//    must NOT emit spurious {"t":"agents"} pushes.
	for round := 0; round < 3; round++ {
		pid := 91000 + round
		h.srv.events.HandleAgentChanged([]int64{hostID}, proto.AgentChangedEventData{
			AddedPIDs: []int{pid},
		})
		h.srv.events.HandleAgentChanged([]int64{hostID}, proto.AgentChangedEventData{
			ChangedLogs: []string{"/tmp/active-agent-stream.jsonl"},
		})
		time.Sleep(40 * time.Millisecond)
		h.srv.events.HandleAgentChanged([]int64{hostID}, proto.AgentChangedEventData{
			RemovedPIDs: []int{pid},
		})
		time.Sleep(40 * time.Millisecond)
	}
	expectNoAgentsPush(t, rd, hostID, 150*time.Millisecond)

	// 2. Real semantic change via NotifyAgentsChanged still notifies immediately.
	h.srv.events.NotifyAgentsChanged(uid, hostID)
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)

	// 3. Tmux session on a covered host: an unrelated transient PID nudges tmuxWatch
	//    without pushing when the tmux summary does not semantically change, while
	//    a real new agent appearing in a tmux pane pushes once as soon as the scan sees it.
	sess := &term.Session{
		ID: "tmux-pair-sess", OwnerID: uid, HostID: hostID, HostName: "paired-push-box", HostConfig: "cfg-pair",
		Persistence: store.PersistTmux, TmuxSession: "dev",
	}
	sess.SetTmuxIdentity("$0", "900", "/tmp/tmux/default")
	host := &store.Host{ID: hostID, Name: "paired-push-box"}
	sidA := "cccccccc-cccc-cccc-cccc-cccccccccccc"

	var scanMu sync.Mutex
	nowSec := time.Now().Unix()
	makeScan := func(paneTitle string, includeSecondAgent bool) string {
		parts := []string{
			"tmuxpanes=" + tmuxPaneLine("/tmp/tmux/default", "900", "$0", "dev", 1, "@0", 0, "main", 1, "%0", 0, 100, "/dev/pts/1", "claude", "/home/alice/api", 1, 0, 0, paneTitle),
			fmt.Sprintf("hostnow=%d", nowSec),
			fmt.Sprintf("pid=501\nstart=10\nbtime=1700000000\nhz=100\nfg=1\nprocstart=10\nsid=%s\nlog=/home/alice/.claude/projects/a/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/home/alice/api\nanc=100:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=busy\nwaitingfor=\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%0", sidA, sidA, nowSec),
		}
		if includeSecondAgent {
			sidB := "dddddddd-dddd-dddd-dddd-dddddddddddd"
			parts[0] += "\n" + tmuxPaneLine("/tmp/tmux/default", "900", "$0", "dev", 1, "@0", 0, "main", 1, "%1", 1, 101, "/dev/pts/2", "claude", "/home/alice/web", 0, 0, 0, "Build UI")
			parts = append(parts, fmt.Sprintf("pid=502\nstart=20\nbtime=1700000000\nhz=100\nfg=1\nprocstart=20\nsid=%s\nlog=/home/alice/.claude/projects/b/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/2\ncwd=/home/alice/web\nanc=101:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=busy\nwaitingfor=\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%1", sidB, sidB, nowSec))
		}
		return strings.Join(parts, "\x00")
	}
	currentScan := makeScan("◐ Working", false)
	h.srv.tmuxWatch.pidNudgeThrottle = 500 * time.Millisecond
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		scanMu.Lock()
		s := currentScan
		scanMu.Unlock()
		return []byte(s), nil
	}

	ws := &tmuxWatchedSession{sess: sess, host: host, tracker: newTmuxSessionTracker()}
	ctx, cancel := context.WithCancel(context.Background())
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: hostID, hostConfig: "cfg-pair"},
		sessions: map[string]*tmuxWatchedSession{sess.ID: ws},
		nudgeCh:  make(chan struct{}, 1),
		cancel:   cancel,
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		cancel()
		h.srv.tmuxWatch.remove(sess)
	})

	// Initial scan establishes baseline -> 1 push.
	w.scanOnce(ctx)
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)

	// Start watcher loop so nudges from HandleAgentChanged execute scans.
	go w.run(ctx)

	// Spinner frame swaps + unrelated AddedPIDs/RemovedPIDs -> 0 pushes!
	scanMu.Lock()
	currentScan = makeScan("◑ Working", false)
	scanMu.Unlock()
	h.srv.events.HandleAgentChanged([]int64{hostID}, proto.AgentChangedEventData{AddedPIDs: []int{99111}})
	time.Sleep(350 * time.Millisecond)
	h.srv.events.HandleAgentChanged([]int64{hostID}, proto.AgentChangedEventData{RemovedPIDs: []int{99111}})
	expectNoAgentsPush(t, rd, hostID, 450*time.Millisecond)

	// Real second agent appears in tmux pane + AddedPIDs -> nudged scan pushes ONCE!
	scanMu.Lock()
	currentScan = makeScan("◐ Working", true)
	scanMu.Unlock()
	h.srv.events.HandleAgentChanged([]int64{hostID}, proto.AgentChangedEventData{AddedPIDs: []int{502}})
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	expectNoAgentsPush(t, rd, hostID, 200*time.Millisecond)

	// Verify cover is still intact.
	if !slices.Equal(h.srv.events.computeCover(&eventSub{userID: uid, watchedHosts: map[int64]struct{}{hostID: {}}}), []int64{hostID}) {
		t.Fatalf("expected host %d to remain covered", hostID)
	}
}

// TestTmuxPIDNudgeThrottleAndBackoff verifies that raw PID events per tmux host
// watcher fire the first scan immediately, then throttle subsequent PID events
// with a single trailing scan so the final change is never lost, never fire
// earlier than failure back-off allows, and shut down cleanly with no stray timers.
func TestTmuxPIDNudgeThrottleAndBackoff(t *testing.T) {
	var scans atomic.Int32
	var failMode atomic.Bool
	scanHit := make(chan int32, 32)
	nowSec := time.Now().Unix()
	scanOut := strings.Join([]string{
		"tmuxpanes=" + tmuxPaneLine("/tmp/tmux/default", "900", "$0", "alpha", 1, "@0", 0, "main", 1, "%0", 0, 100, "/dev/pts/1", "bash", "/home/alice/a", 1, 0, 0, "a"),
		fmt.Sprintf("hostnow=%d", nowSec),
	}, "\x00")

	var m tmuxWatchManager
	m.pidNudgeThrottle = 180 * time.Millisecond
	m.nudgeDebounce = 10 * time.Millisecond
	m.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		n := scans.Add(1)
		select {
		case scanHit <- n:
		default:
		}
		if failMode.Load() {
			return nil, fmt.Errorf("simulated ssh failure")
		}
		return []byte(scanOut), nil
	}
	t.Cleanup(m.shutdown)

	host := &store.Host{ID: 1, Name: "box"}
	s1 := &term.Session{ID: "tmux-pid-throttle-1", OwnerID: 1, HostID: 1, HostName: "box", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "alpha"}
	m.add(s1, host)

	// 1. Send 6 PID nudges spaced 20ms apart (120ms total, well above 10ms debounce
	//    and below 180ms pidNudgeThrottle): leading scan fires immediately, and
	//    the remaining 5 coalesce into exactly 1 trailing scan after 180ms (total=2).
	for i := 0; i < 6; i++ {
		m.nudgeHost(1, 1)
		time.Sleep(20 * time.Millisecond)
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("expected 1 leading scan during PID burst (throttled), got %d", got)
	}
	// Wait for the single trailing scan.
	select {
	case <-scanHit: // leading scan #1
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for leading PID scan")
	}
	select {
	case <-scanHit: // trailing scan #2
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for trailing PID scan")
	}
	select {
	case n := <-scanHit:
		t.Fatalf("unexpected extra scan #%d after throttled PID burst (total=%d)", n, scans.Load())
	case <-time.After(120 * time.Millisecond):
	}
	if got := scans.Load(); got != 2 {
		t.Fatalf("expected exactly 2 scans (1 leading + 1 trailing) for 6 PID nudges, got %d", got)
	}

	// 2. Direct session nudge and user input nudge are NOT throttled by PID cooldown.
	m.nudgeHost(1, 1) // starts a fresh 180ms PID throttle window (leading scan #3)
	select {
	case <-scanHit:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for fresh leading PID scan")
	}
	s1.NoteForegroundInput()
	m.nudgeForInput(s1.ID) // must fire promptly even during PID throttle window
	select {
	case <-scanHit:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for input nudge during PID throttle window")
	}

	// 3. Failure back-off: force a scan failure, then verify PID nudges do NOT bypass back-off.
	failMode.Store(true)
	m.nudge(s1.ID) // direct session nudge triggers failing scan
	select {
	case <-scanHit:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for failing scan")
	}
	// Drain any earlier notifications.
	for len(scanHit) > 0 {
		<-scanHit
	}
	beforeBackoff := scans.Load()
	m.nudgeHost(1, 1)
	m.nudgeHost(1, 1)
	time.Sleep(240 * time.Millisecond) // longer than 180ms pidNudgeThrottle, still inside failure back-off
	if got := scans.Load(); got != beforeBackoff {
		t.Fatalf("PID nudge bypassed failure back-off: scans=%d, want %d", got, beforeBackoff)
	}

	// 4. Clean shutdown: pending trailing PID timer is stopped and never fires after shutdown.
	failMode.Store(false)
	m.shutdown()
	afterShutdown := scans.Load()
	m.nudgeHost(1, 1)
	time.Sleep(240 * time.Millisecond)
	if got := scans.Load(); got != afterShutdown {
		t.Fatalf("expected 0 scans after shutdown, got %d extra", got-afterShutdown)
	}
}
