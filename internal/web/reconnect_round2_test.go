package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

// TestReconnectingSideChannelsReturnErrorNotPanic verifies that while a session
// is in StateReconnecting, conversation scans, port forwarding, SFTP, and
// corrald side-channel calls all return clean errors without panicking on a nil
// *ssh.Client (production crash + Codex finding #1).
func TestReconnectingSideChannelsReturnErrorNotPanic(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{30 * time.Second})
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)

	adminID := h.userID(admin)
	sess, err := h.srv.terms.Get(adminID, sid)
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}

	srv.SetRejectDials(true)
	srv.DropConnections()
	waitSessionState(t, admin, sid, term.StateReconnecting, 3*time.Second)

	if sess.Client() == nil {
		t.Fatal("sess.Client() is nil while reconnecting; want closed old client retained")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// 1. Conversation scan (exact production crash path: convoScans.runWithGate -> sshx.Output).
	scans := &convoScans{m: map[string]*convoScan{}, last: map[string]*convoScan{}}
	if _, _, _, _, _, serr := scans.runWithGate(ctx, sess, "echo scan", time.Time{}, nil, nil); serr == nil {
		t.Fatal("convoScans.runWithGate on reconnecting session unexpectedly succeeded")
	}

	// 2. Port forwarding: borrowing sess.Client() and dialing via guarded channel returns error, no panic.
	fc, berr := h.srv.fwd.borrow(sess.Client())
	if berr != nil {
		t.Fatalf("fwd.borrow on retained closed client returned %v", berr)
	}
	defer h.srv.fwd.release(fc)
	if _, derr := sshx.DialVia(ctx, fc.client, "tcp", "127.0.0.1:18080", sshx.DialOptions{}); derr == nil {
		t.Fatal("sshx.DialVia on borrowed reconnecting client unexpectedly succeeded")
	}
	// Also test forwardConn against a forward when host is unreachable during reconnect.
	if _, err := h.srv.forwardConn(ctx, &store.Forward{OwnerID: adminID, HostID: int64(hostID), Kind: store.KindPort}); err == nil {
		t.Fatal("forwardConn while host is unreachable unexpectedly succeeded")
	}

	// 3. SFTP: both direct openSFTP and HTTP /api/sessions/{id}/files return error, no panic.
	if _, _, serr := openSFTP(ctx, sess.Client()); serr == nil {
		t.Fatal("openSFTP on reconnecting client unexpectedly succeeded")
	}
	fr := admin.do("GET", "/api/sessions/"+sid+"/files", nil)
	if fr.Status == http.StatusOK {
		t.Fatalf("GET /api/sessions/%s/files while reconnecting returned 200; want error", sid)
	}

	// 4. corrald side-channel calls on sess.Client() return error cleanly without panicking.
	h.srv.notifyCorraldConnected(adminID, int64(hostID), "admin", "alice", "SHA256:test", sess.Client())
	if _, cerr := sshx.Exec(ctx, sess.Client(), "corrald status", 4096, sshx.ExecOptions{}); cerr == nil {
		t.Fatal("corrald side-channel sshx.Exec on reconnecting client unexpectedly succeeded")
	}
}

// TestReconnectPendingCloseNoSelfDeadlock verifies Codex finding #3: setting
// pendingCloseReason right before EnterReconnecting inside onSessionLost (while
// reconnects.mu is held) does not self-deadlock with OnEnd -> removeReconnectingSession.
func TestReconnectPendingCloseNoSelfDeadlock(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{30 * time.Second})
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	// Wrap Manager.OnLost BEFORE opening the session (so watchTransport has a
	// happens-before edge with the callback write): pendingCloseReason is set
	// right after beginLost succeeded and immediately before onSessionLost
	// acquires reconnects.mu.
	var targetSID atomic.Value
	origOnLost := h.srv.terms.OnLost
	h.srv.terms.OnLost = func(sess *term.Session, oldClient *ssh.Client) bool {
		if want, _ := targetSID.Load().(string); want != "" && sess.ID == want {
			sess.SetPendingCloseReason(term.ReasonUserClosed)
		}
		return origOnLost(sess, oldClient)
	}

	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)
	targetSID.Store(sid)

	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.DropConnections()
		waitSessionState(t, admin, sid, term.StateClosed, 3*time.Second)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for closed state (possible reconnects.mu self-deadlock)")
	}

	// Confirm reconnects.mu is not wedged.
	h.srv.reconnects.mu.Lock()
	n := len(h.srv.reconnects.hosts)
	h.srv.reconnects.mu.Unlock()
	if n != 0 {
		t.Fatalf("active host reconnect loops = %d, want 0", n)
	}
}

// TestReconnectLoopExitRaceNeverOrphansSecondSession verifies Codex finding #4a:
// if a second session on the same host drops right after the first host loop
// decided to exit (empty) and before its defer finishes, a fresh loop starts
// instead of attaching the second session to the dying loop.
func TestReconnectLoopExitRaceNeverOrphansSecondSession(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{25 * time.Millisecond})
	admin := h.admin()
	_, hostID := reconnectHost(t, h, admin, "password")

	r1 := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r1, 201, "work")
	sid1 := r1.json()["id"].(string)

	r2 := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "other"}})
	mustStatus(t, r2, 201, "other")
	sid2 := r2.json()["id"].(string)

	adminID := h.userID(admin)
	sess1, _ := h.srv.terms.Get(adminID, sid1)
	sess2, _ := h.srv.terms.Get(adminID, sid2)
	// Only a tmux session bound to its #{session_id} is reconnected; an
	// unbound one goes straight to lost (identity_unbound).
	for _, s := range []*term.Session{sess1, sess2} {
		deadline := time.Now().Add(3 * time.Second)
		for s.CurrentTmuxSessionID() == "" {
			if time.Now().After(deadline) {
				t.Fatalf("tmux session %s never bound its session id", s.ID)
			}
			time.Sleep(15 * time.Millisecond)
		}
	}

	// Hook the first loop's exit path: pause it right before cancel/wg.Done,
	// drop sess2 while loop #1 is still unwinding, then let loop #1 finish.
	atLoopExit := make(chan struct{})
	releaseLoopExit := make(chan struct{})
	var releaseOnce sync.Once
	releaseLoop := func() { releaseOnce.Do(func() { close(releaseLoopExit) }) }
	defer releaseLoop()
	var firstExitOnce sync.Once
	var loops atomic.Int32
	h.srv.reconnects.mu.Lock()
	h.srv.reconnects.onLoopNew = func(_, _ int64) { loops.Add(1) }
	h.srv.reconnects.beforeLoopExit = func(_ *hostReconnect) {
		firstExitOnce.Do(func() {
			close(atLoopExit)
			<-releaseLoopExit
		})
	}
	h.srv.reconnects.mu.Unlock()

	// Drop only sess1's SSH connection so loop #1 starts, reattaches sess1, and exits.
	_ = sess1.Client().Close()
	select {
	case <-atLoopExit:
	case <-time.After(10 * time.Second):
		t.Fatalf("the first reconnect loop never reached its exit (sess1=%+v sess2=%+v)", sess1.StateEvent(), sess2.StateEvent())
	}

	// While loop #1 is in its defer exit, drop sess2!
	_ = sess2.Client().Close()
	waitSessionState(t, admin, sid2, term.StateReconnecting, 3*time.Second)

	// Now let loop #1 finish exiting.
	releaseLoop()

	// sess2 MUST be picked up by a brand-new loop and reattach to running.
	waitSessionState(t, admin, sid2, term.StateRunning, 5*time.Second)
	if got := loops.Load(); got < 2 {
		t.Fatalf("loops started = %d, want >= 2 (second session must spawn a fresh loop)", got)
	}
}

// TestReconnectRapidRedropDoesNotEraseNewEntry verifies Codex finding #4b:
// if a newly reattached connection drops immediately before the prior attempt's
// success path cleans up hr.sessions, cleanup is scoped by (sessionID, connGen)
// so it does NOT erase the new reconnecting entry.
func TestReconnectRapidRedropDoesNotEraseNewEntry(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{25 * time.Millisecond})
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "work")
	sid := r.json()["id"].(string)

	adminID := h.userID(admin)
	sess, _ := h.srv.terms.Get(adminID, sid)

	// On the FIRST successful Reattach (gen 2), close the new SSH client and wait
	// until sess re-enters StateReconnecting (registering a gen-2 entry) BEFORE
	// returning so the gen-1 success path immediately executes removeEntryFromHost.
	var triggerOnce sync.Once
	h.srv.reconnects.mu.Lock()
	h.srv.reconnects.afterReattachSuccess = func(s *term.Session) {
		if s.ID != sid {
			return
		}
		triggerOnce.Do(func() {
			_ = s.Client().Close()
			deadline := time.Now().Add(3 * time.Second)
			for s.State() != term.StateReconnecting {
				if time.Now().After(deadline) {
					t.Errorf("timed out waiting for gen-2 re-drop to enter StateReconnecting (state=%q gen=%d)", s.State(), s.ConnGen())
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
	h.srv.reconnects.mu.Unlock()

	srv.DropConnections()

	// Wait until session reaches gen 3 and StateRunning — proving gen-2's entry
	// survived gen-1's post-reattach cleanup!
	deadline := time.Now().Add(6 * time.Second)
	for {
		if sess.State() == term.StateRunning && sess.ConnGen() >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session did not recover to gen >= 3 running: state=%q gen=%d", sess.State(), sess.ConnGen())
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// TestReconnectReaperFallbackAuditsWindowExceeded verifies Codex finding #4c:
// any session stuck in StateReconnecting beyond its reconnect window is ended
// by Manager's reaper and audited as session.reconnect_failed (window_exceeded).
func TestReconnectReaperFallbackAuditsWindowExceeded(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.ReconnectWindow = 10 * time.Minute
	})
	setFastReconnect(h, []time.Duration{time.Hour})
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "work")
	sid := r.json()["id"].(string)

	srv.SetRejectDials(true)
	srv.DropConnections()
	waitSessionState(t, admin, sid, term.StateReconnecting, 3*time.Second)

	// Simulate the reconnect loop having vanished so only the reaper fallback can end it.
	h.srv.cancelReconnects(h.userID(admin), int64(hostID))

	// Run the reaper past the 10-minute window.
	h.srv.terms.ReapAt(time.Now().Add(15 * time.Minute))

	info := waitSessionState(t, admin, sid, term.StateLost, 3*time.Second)
	if info["reason_code"] != ReconnectReasonWindowExceeded {
		t.Fatalf("reason_code = %v, want %q", info["reason_code"], ReconnectReasonWindowExceeded)
	}
	detail := findAuditByAction(t, h, "session.reconnect_failed")
	if detail["reason"] != ReconnectReasonWindowExceeded {
		t.Fatalf("audit reason = %v, want %q", detail["reason"], ReconnectReasonWindowExceeded)
	}
}

// TestReconnectWebSocketRejectsInputWhileReconnecting verifies Codex finding #5:
// binary input sent over a terminal WebSocket while the host is reconnecting
// receives an explicit {"t":"input_rejected","reason":"reconnecting"} message
// instead of being silently discarded.
func TestReconnectWebSocketRejectsInputWhileReconnecting(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{30 * time.Second})
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "work")
	sid := r.json()["id"].(string)

	srv.SetRejectDials(true)
	srv.DropConnections()
	waitSessionState(t, admin, sid, term.StateReconnecting, 3*time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws := admin.dialWS(t, "/api/sessions/"+sid+"/ws")

	// Drain until "live".
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("ws.Read before live: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		if m["t"] == "live" {
			break
		}
	}

	// Send terminal input while reconnecting.
	if err := ws.Write(ctx, websocket.MessageBinary, []byte("echo hi\r")); err != nil {
		t.Fatalf("ws.Write: %v", err)
	}

	// Expect explicit input_rejected text message.
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("ws.Read waiting for input_rejected: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		if m["t"] == "input_rejected" {
			if m["reason"] != "reconnecting" {
				t.Fatalf("input_rejected reason = %v, want reconnecting", m["reason"])
			}
			return
		}
	}
}

// TestReconnectStopsOnLastLoginLogoutAndAdminLogoutAll verifies Codex finding #6:
// signing out a user's last login (via POST /api/logout or admin sign-out-all)
// right after the reconnect attempt's initial HasLogin check cancels the loop
// and prevents Reattach from restoring the session.
func TestReconnectStopsOnLastLoginLogoutAndAdminLogoutAll(t *testing.T) {
	cases := []struct {
		name     string
		signOut  func(t *testing.T, h *harness, admin, member *client, memberID int64)
	}{
		{
			name: "last_login_logout",
			signOut: func(t *testing.T, _ *harness, _, member *client, _ int64) {
				mustStatus(t, member.do("POST", "/api/logout", nil), 200, "member logout")
			},
		},
		{
			name: "admin_logout_all",
			signOut: func(t *testing.T, _ *harness, admin, _ *client, memberID int64) {
				mustStatus(t, admin.do("POST", fmt.Sprintf("/api/admin/users/%d/logout", memberID), nil), 200, "admin logout all")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			setFastReconnect(h, []time.Duration{25 * time.Millisecond})
			admin := h.admin()
			member := h.member(admin, "bob")
			memberID := h.userID(member)
			srv, hostID := reconnectHost(t, h, member, "password")

			r := member.do("POST", "/api/sessions", map[string]any{
				"host_id": hostID,
				"open":    map[string]any{"kind": "tmux", "name": "work"},
			})
			mustStatus(t, r, 201, "open tmux")
			sid := r.json()["id"].(string)

			sess, err := h.srv.terms.Get(memberID, sid)
			if err != nil {
				t.Fatalf("terms.Get: %v", err)
			}

			atReattach := make(chan struct{})
			proceedReattach := make(chan struct{})
			var releaseOnce sync.Once
			releaseReattach := func() { releaseOnce.Do(func() { close(proceedReattach) }) }
			defer releaseReattach()
			var once sync.Once
			h.srv.reconnects.mu.Lock()
			h.srv.reconnects.beforeReattach = func(s *term.Session) {
				if s.ID == sid {
					once.Do(func() {
						close(atReattach)
						<-proceedReattach
					})
				}
			}
			h.srv.reconnects.mu.Unlock()

			srv.DropConnections()
			waitSignal(t, atReattach, 10*time.Second, "beforeReattach hook", func() any { return sess.StateEvent() })

			// Log out bob's last login AFTER initial HasLogin succeeded and BEFORE Reattach runs.
			tc.signOut(t, h, admin, member, memberID)
			releaseReattach()

			// Session must end in StateLost (no_login), never reattach to StateRunning.
			deadline := time.Now().Add(4 * time.Second)
			for {
				ev := sess.StateEvent()
				if ev.State == term.StateRunning {
					t.Fatal("session reattached to running after user's last login was signed out")
				}
				if ev.State == term.StateLost {
					if ev.ReasonCode != ReconnectReasonNoLogin {
						t.Fatalf("reason_code = %q, want %q", ev.ReasonCode, ReconnectReasonNoLogin)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("timed out waiting for StateLost(no_login); current=%+v", ev)
				}
				time.Sleep(15 * time.Millisecond)
			}
		})
	}
}

// TestReconnectStopsWithHostChangedOnConcurrentHostEdit verifies Codex finding #7:
// editing the host's SSH username (or credentials/address) concurrently before
// the reconnect loop acquires hostGate causes reconnect to read the updated
// config inside hostGate, stop with host_changed, and never dial the old account.
func TestReconnectStopsWithHostChangedOnConcurrentHostEdit(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{25 * time.Millisecond})
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)

	sess, _ := h.srv.terms.Get(h.userID(admin), sid)
	attemptsBefore := srv.Attempts()

	atGate := make(chan struct{})
	proceedGate := make(chan struct{})
	var releaseOnce sync.Once
	releaseGate := func() { releaseOnce.Do(func() { close(proceedGate) }) }
	defer releaseGate()
	var once sync.Once
	h.srv.reconnects.mu.Lock()
	h.srv.reconnects.beforeAcquireGate = func(_, hid int64) {
		if hid == int64(hostID) {
			once.Do(func() {
				close(atGate)
				<-proceedGate
			})
		}
	}
	h.srv.reconnects.mu.Unlock()

	srv.DropConnections()
	waitSignal(t, atGate, 10*time.Second, "beforeAcquireGate hook", func() any { return sess.StateEvent() })

	// Edit the host's SSH username while the reconnect loop is waiting to enter hostGate.
	edit := admin.do("PUT", fmt.Sprintf("/api/hosts/%d", int(hostID)), map[string]any{
		"name":     "box",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "bob-new-user",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, edit, 200, "edit host username")
	releaseGate()

	info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
	if info["reason_code"] != ReconnectReasonHostChanged {
		t.Fatalf("reason_code = %v, want %q", info["reason_code"], ReconnectReasonHostChanged)
	}
	if srv.Attempts() != attemptsBefore {
		t.Fatalf("SSH dial attempts after host edit = %d, want 0 (must not dial stale config)", srv.Attempts()-attemptsBefore)
	}
	detail := findAuditByAction(t, h, "session.reconnect_failed")
	if detail["reason"] != ReconnectReasonHostChanged {
		t.Fatalf("audit reason = %v, want %q", detail["reason"], ReconnectReasonHostChanged)
	}
}

// TestReconnectTmuxIdentityMismatchStopsInsteadOfWrongSession verifies Codex
// finding #8: if the original tmux session ($0) is replaced by a different
// session with the same name ($1) while disconnected, reconnect refuses to
// attach and stops with session_not_found. Also tests herdr identity mismatch.
func TestReconnectTmuxIdentityMismatchStopsInsteadOfWrongSession(t *testing.T) {
	t.Run("tmux_same_name_different_session_id", func(t *testing.T) {
		h := newHarness(t)
		setFastReconnect(h, []time.Duration{25 * time.Millisecond})
		admin := h.admin()
		home := t.TempDir()
		srv := h.sshServer(home)
		bin := filepath.Join(home, ".local", "bin")
		_ = os.MkdirAll(bin, 0o755)
		stateFile := filepath.Join(home, "tmux-id")
		_ = os.WriteFile(stateFile, []byte("$0|1111|/tmp/tmux-test/default"), 0o644)

		tmuxScript := fmt.Sprintf(`#!/bin/sh
id=$(cut -d'|' -f1 %q)
pid=$(cut -d'|' -f2 %q)
sock=$(cut -d'|' -f3 %q)
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      case "$*" in
        *session_windows*)
          printf '%%s\0371\0371\037%%s\037%%s\037work\n' "$id" "$pid" "$sock" ;;
        *)
          printf '%%s\037work\n' "$id" ;;
      esac
      exit 0
      ;;
    display-message)
      for b in "$@"; do
        case "$b" in
          *'#{session_id}'*'#{pid}'*'#{socket_path}'*) printf '%%s\037%%s\037%%s\n' "$id" "$pid" "$sock"; exit 0 ;;
          *'#{session_id}'*) printf '%%s\n' "$id"; exit 0 ;;
          *'#{pid}'*) printf '%%s %%s\n' "$pid" "$sock"; exit 0 ;;
          *'#{session_name}'*) printf 'work\n'; exit 0 ;;
        esac
      done
      exit 0
      ;;
    attach-session|new-session)
      while IFS= read -r _line; do :; done
      exit 0
      ;;
  esac
done
exit 0
`, stateFile, stateFile, stateFile)
		_ = os.WriteFile(filepath.Join(bin, "tmux"), []byte(tmuxScript), 0o755)
		srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
			return strings.Contains(cmd, "list-sessions") || strings.Contains(cmd, "display-message")
		}))

		hr := admin.do("POST", "/api/hosts", map[string]any{
			"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass",
		})
		mustStatus(t, hr, 201, "host")
		hostID := hr.json()["id"].(float64)

		r := admin.do("POST", "/api/sessions", map[string]any{
			"host_id": hostID,
			"open":    map[string]any{"kind": "tmux", "name": "work"},
		})
		mustStatus(t, r, 201, "open tmux")
		sid := r.json()["id"].(string)

		sess, _ := h.srv.terms.Get(h.userID(admin), sid)
		// Wait until bindTmuxSessionIDOnAttach has bound "$0".
		deadline := time.Now().Add(3 * time.Second)
		for sess.CurrentTmuxSessionID() != "$0" {
			if time.Now().After(deadline) {
				t.Fatalf("tmux session ID not bound; got %q", sess.CurrentTmuxSessionID())
			}
			time.Sleep(15 * time.Millisecond)
		}

		// Replace "work" with a brand-new session of the same name ($1, new PID).
		_ = os.WriteFile(stateFile, []byte("$1|2222|/tmp/tmux-test/default"), 0o644)
		srv.DropConnections()

		info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
		if info["reason_code"] != ReconnectReasonSessionNotFound {
			t.Fatalf("reason_code = %v, want %q", info["reason_code"], ReconnectReasonSessionNotFound)
		}
		// Ensure Reattach never attached to "$1".
		if sess.ConnGen() != 1 {
			t.Fatalf("connGen = %d, want 1 (must not reattach to replacement session)", sess.ConnGen())
		}
	})

	t.Run("herdr_same_name_different_socket", func(t *testing.T) {
		h := newHarness(t)
		setFastReconnect(h, []time.Duration{25 * time.Millisecond})
		admin := h.admin()
		home := t.TempDir()
		srv := h.sshServer(home)
		bin := filepath.Join(home, ".local", "bin")
		_ = os.MkdirAll(bin, 0o755)
		sockFile := filepath.Join(home, "herdr-sock")
		_ = os.WriteFile(sockFile, []byte("/run/herdr/orig.sock"), 0o644)

		herdrScript := fmt.Sprintf(`#!/bin/sh
sock=$(cat %q)
printf '{"sessions":[{"name":"dev","default":false,"running":true,"socket_path":"%%s","session_dir":"/tmp/herdr-dev"}]}\n' "$sock"
`, sockFile)
		_ = os.WriteFile(filepath.Join(bin, "herdr"), []byte(herdrScript), 0o755)
		srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
			return strings.Contains(cmd, "herdr session list")
		}))

		hr := admin.do("POST", "/api/hosts", map[string]any{
			"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass",
		})
		mustStatus(t, hr, 201, "host")
		hostID := hr.json()["id"].(float64)

		r := admin.do("POST", "/api/sessions", map[string]any{
			"host_id": hostID,
			"open":    map[string]any{"kind": "herdr", "name": "dev"},
		})
		mustStatus(t, r, 201, "open herdr")
		sid := r.json()["id"].(string)

		sess, _ := h.srv.terms.Get(h.userID(admin), sid)
		// Bind original herdr identity (as watchHerdr does on discovery).
		sess.SetHerdrIdentity("/run/herdr/orig.sock", "/tmp/herdr-dev")

		// While disconnected, a different herdr instance takes the same name with a different socket.
		_ = os.WriteFile(sockFile, []byte("/run/herdr/replacement.sock"), 0o644)
		srv.DropConnections()

		info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
		if info["reason_code"] != ReconnectReasonSessionNotFound {
			t.Fatalf("reason_code = %v, want %q", info["reason_code"], ReconnectReasonSessionNotFound)
		}
		_ = herdr.ErrNotInstalled
	})
}

// TestTmuxWatchReconnectDoesNotLeakGoroutines verifies Codex finding #9:
// stopping and restarting a tmux watcher across many reconnect cycles exits
// each old sess.Finished() waiter goroutine immediately instead of leaking one
// per reconnect.
func TestTmuxWatchReconnectDoesNotLeakGoroutines(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)

	adminID := h.userID(admin)
	sess, _ := h.srv.terms.Get(adminID, sid)
	hostRec, err := h.store.Host(context.Background(), adminID, int64(hostID))
	if err != nil {
		t.Fatal(err)
	}

	// Warm up once, then measure baseline goroutines.
	h.srv.stopTmuxWatch(sess)
	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	before := runtime.NumGoroutine()

	const cycles = 30
	for range cycles {
		h.srv.startTmuxWatch(sess, hostRec)
		h.srv.stopTmuxWatch(sess)
	}

	// Give removed waiter goroutines a brief moment to return.
	deadline := time.Now().Add(2 * time.Second)
	for {
		runtime.GC()
		after := runtime.NumGoroutine()
		if after-before < 10 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine leak across %d tmux watcher reconnect cycles: before=%d after=%d (delta=%d)",
				cycles, before, after, after-before)
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = srv
}

// TestReconnectAuditAccuracyOnImmediateExitAndUserClose verifies Codex finding #12:
// (a) when remote attach exits immediately with non-zero status, Reattach does
// not publish running or write session.reconnect;
// (b) when a session is already closed by the user before failReconnectEntry,
// session.reconnect_failed is not written.
func TestReconnectAuditAccuracyOnImmediateExitAndUserClose(t *testing.T) {
	t.Run("immediate_attach_exit_not_audited_success", func(t *testing.T) {
		h := newHarness(t)
		setFastReconnect(h, []time.Duration{25 * time.Millisecond})
		admin := h.admin()
		home := t.TempDir()
		srv := h.sshServer(home)
		bin := filepath.Join(home, ".local", "bin")
		_ = os.MkdirAll(bin, 0o755)
		_ = os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nprintf '$0\\0371\\0371\\0371001\\037/tmp/tmux-r2/default\\037work\\n'\n"), 0o755)

		var failAttach atomic.Bool
		shellExec := testutil.ShellExec(home, func(cmd string) bool {
			return strings.Contains(cmd, "list-sessions")
		})
		srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
			if fn := shellExec(cmd); fn != nil {
				return fn
			}
			if failAttach.Load() && strings.Contains(cmd, "attach-session") {
				return func(ch ssh.Channel) {
					_, _ = ch.Write([]byte("can't find session: work\n"))
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
				}
			}
			return nil
		})

		hr := admin.do("POST", "/api/hosts", map[string]any{
			"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass",
		})
		mustStatus(t, hr, 201, "host")
		hostID := hr.json()["id"].(float64)

		r := admin.do("POST", "/api/sessions", map[string]any{
			"host_id": hostID,
			"open":    map[string]any{"kind": "tmux", "name": "work"},
		})
		mustStatus(t, r, 201, "open tmux")
		sid := r.json()["id"].(string)
		if sess, err := h.srv.terms.Get(h.userID(admin), sid); err == nil {
			sess.SetTmuxSessionID("$0")
		}

		// Probe still reports "work", but attach-session exits 1 immediately.
		failAttach.Store(true)
		srv.DropConnections()
		waitSessionState(t, admin, sid, term.StateReconnecting, 3*time.Second)

		// Wait through at least two failed attach attempts.
		deadline := time.Now().Add(3 * time.Second)
		for {
			sess, _ := h.srv.terms.Get(h.userID(admin), sid)
			if sess.StateEvent().Attempt >= 2 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for reconnect attempts; current=%+v", sess.StateEvent())
			}
			time.Sleep(20 * time.Millisecond)
		}

		// Session must still be reconnecting and NO session.reconnect audit row may exist.
		sess, _ := h.srv.terms.Get(h.userID(admin), sid)
		if sess.State() != term.StateReconnecting {
			t.Fatalf("state = %q, want reconnecting", sess.State())
		}
		rows, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Action == "session.reconnect" {
				t.Fatalf("unexpected session.reconnect audit recorded when attach exited immediately: %+v", row)
			}
		}
	})

	t.Run("user_closed_not_audited_failed", func(t *testing.T) {
		h := newHarness(t)
		setFastReconnect(h, []time.Duration{30 * time.Second})
		admin := h.admin()
		srv, hostID := reconnectHost(t, h, admin, "password")

		r := admin.do("POST", "/api/sessions", map[string]any{
			"host_id": hostID,
			"open":    map[string]any{"kind": "tmux", "name": "work"},
		})
		mustStatus(t, r, 201, "open tmux")
		sid := r.json()["id"].(string)

		sess, _ := h.srv.terms.Get(h.userID(admin), sid)
		srv.SetRejectDials(true)
		srv.DropConnections()
		waitSessionState(t, admin, sid, term.StateReconnecting, 3*time.Second)

		entry := &reconnectEntry{
			sess:           sess,
			connGen:        sess.ConnGen(),
			disconnectedAt: time.Now(),
			attempts:       1,
		}
		// User closes session first.
		sess.Close(term.ReasonUserClosed)

		// Now failReconnectEntry runs on the stale entry: must NOT audit session.reconnect_failed.
		h.srv.failReconnectEntry(entry, nil, nil, "reconnect window exceeded", ReconnectReasonWindowExceeded)

		rows, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Action == "session.reconnect_failed" {
				t.Fatalf("unexpected session.reconnect_failed audit after user closed session: %+v", row)
			}
		}
	})
}

// TestAdminSeesAndEndsReconnectingSession verifies Codex finding #13:
// reconnecting sessions appear in GET /api/admin/sessions, GET /api/admin/users
// (open_sessions), GET /api/admin/users/{id} (open_sessions + sessions list
// with state="reconnecting"), and can be terminated via POST /api/admin/sessions/{id}/end.
func TestAdminSeesAndEndsReconnectingSession(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{30 * time.Second})
	admin := h.admin()
	member := h.member(admin, "carol")
	memberID := h.userID(member)
	srv, hostID := reconnectHost(t, h, member, "password")

	r := member.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)

	srv.SetRejectDials(true)
	srv.DropConnections()
	waitSessionState(t, member, sid, term.StateReconnecting, 3*time.Second)

	// 1. GET /api/admin/sessions lists the reconnecting session with state="reconnecting".
	lr := admin.do("GET", "/api/admin/sessions", nil)
	mustStatus(t, lr, 200, "admin list sessions")
	var list []map[string]any
	if err := json.Unmarshal(lr.Body, &list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range list {
		if s["id"] == sid {
			found = true
			if s["state"] != term.StateReconnecting {
				t.Fatalf("admin session state = %v, want %q", s["state"], term.StateReconnecting)
			}
		}
	}
	if !found {
		t.Fatalf("reconnecting session %s missing from GET /api/admin/sessions: %+v", sid, list)
	}

	// 2. GET /api/admin/users reports open_sessions = 1 for carol.
	ur := admin.do("GET", "/api/admin/users", nil)
	mustStatus(t, ur, 200, "admin list users")
	var users []map[string]any
	if err := json.Unmarshal(ur.Body, &users); err != nil {
		t.Fatal(err)
	}
	foundUser := false
	for _, u := range users {
		if u["username"] == "carol" {
			foundUser = true
			if int(u["open_sessions"].(float64)) != 1 {
				t.Fatalf("carol open_sessions in list = %v, want 1", u["open_sessions"])
			}
		}
	}
	if !foundUser {
		t.Fatal("carol missing from GET /api/admin/users")
	}

	// 3. GET /api/admin/users/{id} reports open_sessions = 1 and includes the reconnecting session.
	dr := admin.do("GET", "/api/admin/users/"+strconv.FormatInt(memberID, 10), nil)
	mustStatus(t, dr, 200, "admin user detail")
	detail := dr.json()
	if int(detail["open_sessions"].(float64)) != 1 {
		t.Fatalf("carol detail open_sessions = %v, want 1", detail["open_sessions"])
	}
	sessList, _ := detail["sessions"].([]any)
	if len(sessList) != 1 {
		t.Fatalf("carol detail sessions len = %d, want 1", len(sessList))
	}
	if s0 := sessList[0].(map[string]any); s0["id"] != sid || s0["state"] != term.StateReconnecting {
		t.Fatalf("carol detail session[0] = %+v, want id=%s state=%s", s0, sid, term.StateReconnecting)
	}

	// 4. POST /api/admin/sessions/{id}/end succeeds (200), ends session with ReasonAdminEnded,
	//    and stops its reconnect loop.
	er := admin.do("POST", "/api/admin/sessions/"+sid+"/end", nil)
	mustStatus(t, er, 200, "admin end reconnecting session")

	info := waitSessionState(t, member, sid, term.StateClosed, 3*time.Second)
	if info["reason"] != term.ReasonAdminEnded {
		t.Fatalf("reason after admin end = %v, want %q", info["reason"], term.ReasonAdminEnded)
	}
	h.srv.reconnects.mu.Lock()
	remainingLoops := len(h.srv.reconnects.hosts)
	h.srv.reconnects.mu.Unlock()
	if remainingLoops != 0 {
		t.Fatalf("reconnect loops after admin end = %d, want 0", remainingLoops)
	}
}
