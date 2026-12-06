package web

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

// TestReconnectWSStaleGenFrameRejectedAndNewGenAccepted verifies Round-3 #1:
// a WebSocket binary frame sent during SSH generation 1 that is read by the
// server only after the session has reattached on generation 2 (before the
// browser acknowledges gen 2 via {"t":"gen","gen":2}) is rejected with
// input_rejected (reason="stale_generation", unsent, unsent_bytes) and never
// written to gen 2's remote stdin. Once the browser sends {"t":"gen","gen":2},
// subsequent frames are delivered normally.
func TestReconnectWSStaleGenFrameRejectedAndNewGenAccepted(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{25 * time.Millisecond})
	admin := h.admin()
	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	_ = os.MkdirAll(bin, 0o755)
	_ = os.WriteFile(filepath.Join(bin, "tmux"), []byte(`#!/bin/sh
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      case "$*" in
        *session_windows*) printf '$0\0371\0371\0371001\037/tmp/tmux-ws/default\037work\n' ;;
        *) printf '$0\037work\n' ;;
      esac
      exit 0 ;;
    display-message)
      for b in "$@"; do
        case "$b" in
          *'#{session_id}'*'#{pid}'*'#{socket_path}'*) printf '$0\0371001\037/tmp/tmux-ws/default\n'; exit 0 ;;
          *'#{session_id}'*) printf '$0\n'; exit 0 ;;
          *'#{pid}'*) printf '1001 /tmp/tmux-ws/default\n'; exit 0 ;;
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
`), 0o755)

	var gen2Mu sync.Mutex
	var gen2Stdin bytes.Buffer
	gen2Got := make(chan struct{}, 8)
	var captureGen2 atomic.Bool

	shellExec := testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "list-sessions") || strings.Contains(cmd, "display-message")
	})
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if strings.Contains(cmd, "attach-session") && captureGen2.Load() {
			return func(ch ssh.Channel) {
				buf := make([]byte, 4096)
				for {
					n, err := ch.Read(buf)
					if n > 0 {
						gen2Mu.Lock()
						gen2Stdin.Write(buf[:n])
						gen2Mu.Unlock()
						select {
						case gen2Got <- struct{}{}:
						default:
						}
					}
					if err != nil {
						if err != io.EOF {
							return
						}
						return
					}
				}
			}
		}
		return shellExec(cmd)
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

	ws := dialTerminalWS(t, h, admin, sid)
	hello := readJSONUntil(t, ws, 3*time.Second, func(m map[string]any) bool { return m["t"] == "hello" })
	if gen, _ := hello["conn_gen"].(float64); gen != 1 {
		t.Fatalf("hello conn_gen = %v, want 1", hello["conn_gen"])
	}
	readJSONUntil(t, ws, 3*time.Second, func(m map[string]any) bool { return m["t"] == "live" })

	// Disconnect and reconnect to gen 2.
	captureGen2.Store(true)
	srv.DropConnections()
	runEv := readJSONUntil(t, ws, 5*time.Second, func(m map[string]any) bool {
		return m["t"] == "state" && m["state"] == term.StateRunning
	})
	if gen, _ := runEv["conn_gen"].(float64); gen != 2 {
		t.Fatalf("running state conn_gen = %v, want 2", runEv["conn_gen"])
	}

	// Simulate a binary frame that was sent BEFORE the browser saw gen 2:
	// do NOT send {"t":"gen","gen":2} yet! Server must reject it with stale_generation.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stalePayload := "rm -rf /tmp/stale-gen1\r"
	if err := ws.Write(ctx, websocket.MessageBinary, []byte(stalePayload)); err != nil {
		t.Fatalf("ws write stale frame: %v", err)
	}
	rej := readJSONUntil(t, ws, 3*time.Second, func(m map[string]any) bool { return m["t"] == "input_rejected" })
	if rej["reason"] != "stale_generation" {
		t.Fatalf("input_rejected reason = %v, want stale_generation", rej["reason"])
	}
	if rej["unsent"] != stalePayload {
		t.Fatalf("input_rejected unsent = %q, want %q", rej["unsent"], stalePayload)
	}
	if nb, _ := rej["unsent_bytes"].(float64); int(nb) != len(stalePayload) {
		t.Fatalf("input_rejected unsent_bytes = %v, want %d", rej["unsent_bytes"], len(stalePayload))
	}

	// Verify gen 2 received ZERO bytes of the stale frame.
	time.Sleep(50 * time.Millisecond)
	gen2Mu.Lock()
	leaked := gen2Stdin.String()
	gen2Mu.Unlock()
	if leaked != "" {
		t.Fatalf("gen 2 remote stdin received stale gen-1 frame: %q", leaked)
	}

	// Now acknowledge gen 2 and send fresh input: must reach gen 2 cleanly.
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"t":"gen","gen":2}`)); err != nil {
		t.Fatalf("ws write gen ack: %v", err)
	}
	if err := ws.Write(ctx, websocket.MessageBinary, []byte("echo ok-gen2\r")); err != nil {
		t.Fatalf("ws write fresh frame: %v", err)
	}
	select {
	case <-gen2Got:
	case <-time.After(3 * time.Second):
		t.Fatal("gen 2 remote stdin did not receive fresh input after gen ack")
	}
	gen2Mu.Lock()
	got := gen2Stdin.String()
	gen2Mu.Unlock()
	if got != "echo ok-gen2\r" {
		t.Fatalf("gen 2 stdin = %q, want %q", got, "echo ok-gen2\r")
	}
}

// TestReconnectIdentityStrictUnboundMissingAndExitedBetweenSteps verifies Round-3 #2:
// (a) a tmux session that never bound its immutable #{session_id} does not enter
// auto-reconnect at all, transitioning directly to StateLost(identity_unbound);
// (b) a herdr session whose bound identity field (socket_path or session_dir) is
// missing in the new probe is treated as a mismatch and stops with session_not_found;
// (c) a herdr session whose original instance exits between probe and attach fails
// with session_not_found and never spawns a replacement session.
func TestReconnectIdentityStrictUnboundMissingAndExitedBetweenSteps(t *testing.T) {
	t.Run("tmux_unbound_goes_directly_lost_identity_unbound", func(t *testing.T) {
		h := newHarness(t)
		var loops atomic.Int32
		h.srv.reconnects.mu.Lock()
		h.srv.reconnects.backoffs = []time.Duration{25 * time.Millisecond}
		h.srv.reconnects.jitterFn = func(d time.Duration) time.Duration { return d }
		h.srv.reconnects.onLoopNew = func(_, _ int64) { loops.Add(1) }
		h.srv.reconnects.mu.Unlock()

		admin := h.admin()
		home := t.TempDir()
		srv := h.sshServer(home)
		bin := filepath.Join(home, ".local", "bin")
		_ = os.MkdirAll(bin, 0o755)
		// Fake tmux where display-message fails (returns missing / exit 11), so
		// bindTmuxSessionIDOnAttach leaves TmuxSessionID empty.
		_ = os.WriteFile(filepath.Join(bin, "tmux"), []byte(`#!/bin/sh
for a in "$@"; do
  case "$a" in
    list-sessions) printf 'work|1|1\n'; exit 0 ;;
    display-message) echo missing; exit 11 ;;
    attach-session|new-session)
      while IFS= read -r _line; do :; done
      exit 0
      ;;
  esac
done
exit 0
`), 0o755)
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
		if sess.CurrentTmuxSessionID() != "" {
			t.Fatalf("expected unbound tmux session, got %q", sess.CurrentTmuxSessionID())
		}

		srv.DropConnections()

		info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
		if info["reason_code"] != ReconnectReasonIdentityUnbound {
			t.Fatalf("reason_code = %v, want %q", info["reason_code"], ReconnectReasonIdentityUnbound)
		}
		if loops.Load() != 0 {
			t.Fatalf("reconnect loops started = %d, want 0 for unbound tmux session", loops.Load())
		}
	})

	t.Run("herdr_missing_bound_field_stops_session_not_found", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			json string
		}{
			{
				name: "missing_session_dir",
				json: `{"sessions":[{"name":"dev","default":false,"running":true,"socket_path":"/run/herdr/orig.sock","session_dir":""}]}`,
			},
			{
				name: "missing_socket_path",
				json: `{"sessions":[{"name":"dev","default":false,"running":true,"socket_path":"","session_dir":"/tmp/herdr-dev"}]}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newHarness(t)
				setFastReconnect(h, []time.Duration{25 * time.Millisecond})
				admin := h.admin()
				home := t.TempDir()
				srv := h.sshServer(home)
				bin := filepath.Join(home, ".local", "bin")
				_ = os.MkdirAll(bin, 0o755)
				probeFile := filepath.Join(home, "herdr-list.json")
				_ = os.WriteFile(probeFile, []byte(`{"sessions":[{"name":"dev","default":false,"running":true,"socket_path":"/run/herdr/orig.sock","session_dir":"/tmp/herdr-dev"}]}`), 0o644)
				_ = os.WriteFile(filepath.Join(bin, "herdr"), []byte(fmt.Sprintf("#!/bin/sh\ncat %q\nprintf '\\n'\n", probeFile)), 0o755)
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
				sess.SetHerdrIdentity("/run/herdr/orig.sock", "/tmp/herdr-dev")

				// Replace probe output with missing bound field, then drop transport.
				_ = os.WriteFile(probeFile, []byte(tc.json), 0o644)
				srv.DropConnections()

				info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
				if info["reason_code"] != ReconnectReasonSessionNotFound {
					t.Fatalf("reason_code = %v, want %q", info["reason_code"], ReconnectReasonSessionNotFound)
				}
				if sess.ConnGen() != 1 {
					t.Fatalf("connGen = %d, want 1", sess.ConnGen())
				}
			})
		}
	})

	t.Run("herdr_exited_between_probe_and_attach_never_creates_new_session", func(t *testing.T) {
		h := newHarness(t)
		setFastReconnect(h, []time.Duration{25 * time.Millisecond})
		admin := h.admin()
		home := t.TempDir()
		srv := h.sshServer(home)
		bin := filepath.Join(home, ".local", "bin")
		_ = os.MkdirAll(bin, 0o755)

		// Use a short prefix in TempDir (avoiding the long test name from t.TempDir)
		// so the Unix socket path stays well below Linux's 108-byte sun_path limit.
		sessDir, err := os.MkdirTemp("", "hr-")
		if err != nil {
			t.Fatalf("mkdir temp sock dir: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sessDir) })
		sockPath := filepath.Join(sessDir, "dev.sock")
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatalf("listen unix: %v", err)
		}
		t.Cleanup(func() { ln.Close() })

		aliveFlag := filepath.Join(home, "herdr-alive")
		_ = os.WriteFile(aliveFlag, []byte("1"), 0o644)
		spawnMarker := filepath.Join(home, "herdr-spawned")

		herdrScript := fmt.Sprintf(`#!/bin/sh
if [ "$1" = session ] && [ "$2" = list ]; then
  printf '{"sessions":[{"name":"dev","default":false,"running":true,"socket_path":"%s","session_dir":"%s"}]}\n'
  exit 0
fi
if [ "$1" = workspace ] && [ "$2" = list ]; then
  [ -f %q ] && exit 0
  exit 1
fi
touch %q
sleep 30
`, sockPath, sessDir, aliveFlag, spawnMarker)
		_ = os.WriteFile(filepath.Join(bin, "herdr"), []byte(herdrScript), 0o755)

		srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
			return strings.Contains(cmd, "herdr session list") || strings.Contains(cmd, "HERDR_SOCKET_PATH")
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
		sess.SetHerdrIdentity(sockPath, sessDir)

		// Between probe (herdr session list) and attach (HerdrAttachByIdentityCommand),
		// simulate the original herdr instance exiting (closing socket & stopping server).
		var once sync.Once
		h.srv.reconnects.mu.Lock()
		h.srv.reconnects.beforeReattach = func(s *term.Session) {
			if s.ID == sid {
				once.Do(func() {
					_ = os.Remove(aliveFlag)
					_ = ln.Close()
					_ = os.Remove(sockPath)
				})
			}
		}
		h.srv.reconnects.mu.Unlock()

		srv.DropConnections()

		info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
		if info["reason_code"] != ReconnectReasonSessionNotFound {
			t.Fatalf("reason_code = %v, want %q", info["reason_code"], ReconnectReasonSessionNotFound)
		}
		if _, err := os.Stat(spawnMarker); err == nil {
			t.Fatal("herdr attach command spawned a new session after original instance exited between probe and attach")
		}
		if sess.ConnGen() != 1 {
			t.Fatalf("connGen = %d, want 1", sess.ConnGen())
		}
	})
}

// TestReconnectLogoutAfterPreExecBeforeInstallNeverPublishesRunning verifies Round-3 #3:
// revoking the user's last login (via POST /api/logout or admin sign-out-all)
// AFTER PreExec login check passed and AFTER remote exec started, RIGHT BEFORE
// Reattach installs the new client, prevents StateRunning from being published
// and closes the new connection with StateLost(no_login).
func TestReconnectLogoutAfterPreExecBeforeInstallNeverPublishesRunning(t *testing.T) {
	cases := []struct {
		name    string
		signOut func(t *testing.T, admin, member *client, memberID int64)
	}{
		{
			name: "last_login_logout_before_install",
			signOut: func(t *testing.T, _, member *client, _ int64) {
				mustStatus(t, member.do("POST", "/api/logout", nil), 200, "member logout")
			},
		},
		{
			name: "admin_logout_all_before_install",
			signOut: func(t *testing.T, admin, _ *client, memberID int64) {
				mustStatus(t, admin.do("POST", fmt.Sprintf("/api/admin/users/%d/logout", memberID), nil), 200, "admin logout all")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			setFastReconnect(h, []time.Duration{25 * time.Millisecond})
			admin := h.admin()
			member := h.member(admin, "dave")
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
				t.Fatal(err)
			}

			atInstall := make(chan struct{})
			proceedInstall := make(chan struct{})
			var releaseOnce sync.Once
			releaseInstall := func() { releaseOnce.Do(func() { close(proceedInstall) }) }
			defer releaseInstall()
			var once sync.Once
			h.srv.reconnects.mu.Lock()
			h.srv.reconnects.beforeInstall = func(s *term.Session) {
				if s.ID == sid {
					once.Do(func() {
						close(atInstall)
						<-proceedInstall
					})
				}
			}
			h.srv.reconnects.mu.Unlock()

			srv.DropConnections()
			waitSignal(t, atInstall, 10*time.Second, "beforeInstall hook", func() any { return sess.StateEvent() })

			// Revoke login AFTER PreExec passed and remote exec ran, BEFORE install.
			tc.signOut(t, admin, member, memberID)
			releaseInstall()

			deadline := time.Now().Add(5 * time.Second)
			for {
				ev := sess.StateEvent()
				if ev.State == term.StateRunning {
					t.Fatal("session published StateRunning after login was revoked before install")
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
			if sess.ConnGen() != 1 {
				t.Fatalf("connGen = %d, want 1 (new client must never be installed)", sess.ConnGen())
			}
		})
	}
}

// TestReconnectJumpHostEditedAfterTargetGateStopsHostChanged verifies Round-3 #4:
// when a jump host edit commits AFTER the reconnect loop acquired the target host
// gate and dialed using the old jump config, the post-dial ConnVersion check
// discards the connection and stops with host_changed.
func TestReconnectJumpHostEditedAfterTargetGateStopsHostChanged(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{25 * time.Millisecond})
	admin := h.admin()

	jumpHome := t.TempDir()
	jsrv := h.sshServer(jumpHome)

	targetHome := t.TempDir()
	tsrv := h.sshServer(targetHome)
	tbin := filepath.Join(targetHome, ".local", "bin")
	_ = os.MkdirAll(tbin, 0o755)
	_ = os.WriteFile(filepath.Join(tbin, "tmux"), []byte(`#!/bin/sh
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      case "$*" in
        *session_windows*) printf '$0\0371\0371\0371001\037/tmp/tmux-jump/default\037work\n' ;;
        *) printf '$0\037work\n' ;;
      esac
      exit 0 ;;
    display-message)
      for b in "$@"; do
        case "$b" in
          *'#{session_id}'*'#{pid}'*'#{socket_path}'*) printf '$0\0371001\037/tmp/tmux-jump/default\n'; exit 0 ;;
          *'#{session_id}'*) printf '$0\n'; exit 0 ;;
          *'#{pid}'*) printf '1001 /tmp/tmux-jump/default\n'; exit 0 ;;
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
`), 0o755)
	tsrv.HandleExec(testutil.ShellExec(targetHome, func(cmd string) bool {
		return strings.Contains(cmd, "list-sessions") || strings.Contains(cmd, "display-message")
	}))

	jr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "jump", "address": "127.0.0.1", "port": jsrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, jr, 201, "create jump host")
	jumpID := jr.json()["id"].(float64)

	// Connect to jump host once so its host key is pinned.
	jopen := admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(jumpID)})
	mustStatus(t, jopen, 201, "pin jump host")
	admin.do("DELETE", "/api/sessions/"+jopen.json()["id"].(string), nil)

	tr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "inner", "address": "127.0.0.1", "port": tsrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"jump_host_id": int64(jumpID),
	})
	mustStatus(t, tr, 201, "create target host through jump")
	targetID := tr.json()["id"].(float64)

	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": int64(targetID),
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux through jump")
	sid := r.json()["id"].(string)
	sess, _ := h.srv.terms.Get(h.userID(admin), sid)

	atAfterDial := make(chan struct{})
	proceedAfterDial := make(chan struct{})
	var releaseOnce sync.Once
	releaseAfterDial := func() { releaseOnce.Do(func() { close(proceedAfterDial) }) }
	defer releaseAfterDial()
	var once sync.Once
	h.srv.reconnects.mu.Lock()
	h.srv.reconnects.afterDial = func(_, hid int64) {
		if hid == int64(targetID) {
			once.Do(func() {
				close(atAfterDial)
				<-proceedAfterDial
			})
		}
	}
	h.srv.reconnects.mu.Unlock()

	tsrv.DropConnections()
	waitSignal(t, atAfterDial, 10*time.Second, "afterDial hook", func() any { return sess.StateEvent() })

	// Edit jump host AFTER target hostGate was acquired and dial completed with old jump config.
	editJump := admin.do("PUT", fmt.Sprintf("/api/hosts/%d", int64(jumpID)), map[string]any{
		"name":        "jump",
		"address":     "127.0.0.1",
		"port":        jsrv.Addr.Port,
		"username":    "alice-edited",
		"auth":        "password",
		"password":    "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, editJump, 200, "edit jump host")
	releaseAfterDial()

	info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
	if info["reason_code"] != ReconnectReasonHostChanged {
		t.Fatalf("reason_code = %v, want %q", info["reason_code"], ReconnectReasonHostChanged)
	}
	if sess.ConnGen() != 1 {
		t.Fatalf("connGen = %d, want 1 (must discard connection dialed with stale jump config)", sess.ConnGen())
	}
	detail := findAuditByAction(t, h, "session.reconnect_failed")
	if detail["reason"] != ReconnectReasonHostChanged {
		t.Fatalf("audit reason = %v, want %q", detail["reason"], ReconnectReasonHostChanged)
	}
}

// TestReconnectInFlightDialAfterDeadlineStopsWindowExceeded verifies Round-3 #6:
// when a reconnect attempt begins before the deadline, dials successfully only
// AFTER the session deadline has passed (before the 30s reaper runs), the
// connection is discarded and the session ends with window_exceeded.
func TestReconnectInFlightDialAfterDeadlineStopsWindowExceeded(t *testing.T) {
	for _, stage := range []string{"after_dial", "before_install"} {
		t.Run(stage, func(t *testing.T) {
			h := newHarness(t, func(c *config.Config) {
				c.ReconnectWindow = 10 * time.Minute
			})
			var clockMu sync.Mutex
			curTime := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
			h.srv.reconnects.mu.Lock()
			h.srv.reconnects.backoffs = []time.Duration{25 * time.Millisecond}
			h.srv.reconnects.jitterFn = func(d time.Duration) time.Duration { return d }
			h.srv.reconnects.nowFn = func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return curTime
			}
			h.srv.reconnects.mu.Unlock()

			admin := h.admin()
			srv, hostID := reconnectHost(t, h, admin, "password")

			r := admin.do("POST", "/api/sessions", map[string]any{
				"host_id": hostID,
				"open":    map[string]any{"kind": "tmux", "name": "work"},
			})
			mustStatus(t, r, 201, "open tmux")
			sid := r.json()["id"].(string)
			sess, _ := h.srv.terms.Get(h.userID(admin), sid)

			paused := make(chan struct{})
			proceed := make(chan struct{})
			var releaseOnce sync.Once
			releaseProceed := func() { releaseOnce.Do(func() { close(proceed) }) }
			defer releaseProceed()
			var once sync.Once
			h.srv.reconnects.mu.Lock()
			if stage == "after_dial" {
				h.srv.reconnects.afterDial = func(_, hid int64) {
					if hid == int64(hostID) {
						once.Do(func() {
							close(paused)
							<-proceed
						})
					}
				}
			} else {
				h.srv.reconnects.beforeInstall = func(s *term.Session) {
					if s.ID == sid {
						once.Do(func() {
							close(paused)
							<-proceed
						})
					}
				}
			}
			h.srv.reconnects.mu.Unlock()

			srv.DropConnections()
			waitSignal(t, paused, 10*time.Second, stage+" hook", func() any { return sess.StateEvent() })

			// Advance fake clock past the 10-minute deadline while attempt is in flight.
			clockMu.Lock()
			curTime = curTime.Add(11 * time.Minute)
			clockMu.Unlock()
			releaseProceed()

			info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
			if info["reason_code"] != ReconnectReasonWindowExceeded {
				t.Fatalf("reason_code = %v, want %q", info["reason_code"], ReconnectReasonWindowExceeded)
			}
			if sess.ConnGen() != 1 {
				t.Fatalf("connGen = %d, want 1 (must not install expired reconnect)", sess.ConnGen())
			}
			detail := findAuditByAction(t, h, "session.reconnect_failed")
			if detail["reason"] != ReconnectReasonWindowExceeded {
				t.Fatalf("audit reason = %v, want %q", detail["reason"], ReconnectReasonWindowExceeded)
			}
		})
	}
}

// TestAdminEndReconnectingSessionReportsLocalClosedTruthfully verifies Round-3 #7:
// ending a reconnecting tmux or herdr session via POST /api/admin/sessions/{id}/end
// returns status="local_closed", remote_stopped=false, and audits the same.
func TestAdminEndReconnectingSessionReportsLocalClosedTruthfully(t *testing.T) {
	for _, kind := range []string{"tmux", "herdr"} {
		t.Run(kind, func(t *testing.T) {
			h := newHarness(t)
			setFastReconnect(h, []time.Duration{30 * time.Second})
			admin := h.admin()
			member := h.member(admin, "erin")
			var srv *testutil.SSHServer
			var hostID float64
			if kind == "tmux" {
				srv, hostID = reconnectHost(t, h, member, "password")
			} else {
				srv, hostID = pickerHost(t, h, member, false, "password",
					`{"sessions":[{"name":"dev","default":false,"running":true,"socket_path":"/run/herdr/dev.sock","session_dir":"/tmp/herdr-dev"}]}`)
			}
			openName := "work"
			if kind == "herdr" {
				openName = "dev"
			}
			r := member.do("POST", "/api/sessions", map[string]any{
				"host_id": hostID,
				"open":    map[string]any{"kind": kind, "name": openName},
			})
			mustStatus(t, r, 201, "open "+kind)
			sid := r.json()["id"].(string)

			srv.SetRejectDials(true)
			srv.DropConnections()
			waitSessionState(t, member, sid, term.StateReconnecting, 3*time.Second)

			er := admin.do("POST", "/api/admin/sessions/"+sid+"/end", nil)
			mustStatus(t, er, 200, "admin end reconnecting "+kind)
			body := er.json()
			if body["status"] != "local_closed" {
				t.Fatalf("response status = %v, want local_closed (body=%+v)", body["status"], body)
			}
			if body["remote_stopped"] != false {
				t.Fatalf("response remote_stopped = %v, want false (body=%+v)", body["remote_stopped"], body)
			}
			if body["persistence"] != kind {
				t.Fatalf("response persistence = %v, want %q", body["persistence"], kind)
			}

			detail := findAuditByAction(t, h, "session.admin_end")
			if detail["result"] != "local_closed" {
				t.Fatalf("audit result = %v, want local_closed (detail=%+v)", detail["result"], detail)
			}
			if detail["remote_stopped"] != false {
				t.Fatalf("audit remote_stopped = %v, want false (detail=%+v)", detail["remote_stopped"], detail)
			}
		})
	}
}

// TestReconnectDelayedAttachExitAfter200msAuditsFailure verifies Round-3 #8:
// if the remote attach process survives the initial 200ms check (so running is
// published) but exits shortly afterward (e.g. at 350ms), the gateway does NOT
// record a session.reconnect success audit and instead writes session.reconnect_failed.
func TestReconnectDelayedAttachExitAfter200msAuditsFailure(t *testing.T) {
	h := newHarness(t)
	h.srv.reconnects.mu.Lock()
	h.srv.reconnects.backoffs = []time.Duration{25 * time.Millisecond}
	h.srv.reconnects.jitterFn = func(d time.Duration) time.Duration { return d }
	h.srv.reconnects.auditStableWait = 900 * time.Millisecond
	h.srv.reconnects.mu.Unlock()

	admin := h.admin()
	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	_ = os.MkdirAll(bin, 0o755)
	_ = os.WriteFile(filepath.Join(bin, "tmux"), []byte(`#!/bin/sh
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      case "$*" in
        *session_windows*) printf '$0\0371\0371\0371001\037/tmp/tmux-delay/default\037work\n' ;;
        *) printf '$0\037work\n' ;;
      esac
      exit 0 ;;
    display-message)
      for b in "$@"; do
        case "$b" in
          *'#{session_id}'*'#{pid}'*'#{socket_path}'*) printf '$0\0371001\037/tmp/tmux-delay/default\n'; exit 0 ;;
          *'#{session_id}'*) printf '$0\n'; exit 0 ;;
          *'#{pid}'*) printf '1001 /tmp/tmux-delay/default\n'; exit 0 ;;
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
`), 0o755)

	var delayedFail atomic.Bool
	shellExec := testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "list-sessions") || strings.Contains(cmd, "display-message")
	})
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if delayedFail.Load() && strings.Contains(cmd, "attach-session") {
			return func(ch ssh.Channel) {
				// Survive past the 200ms pre-publish verify wait, then fail at 350ms.
				time.Sleep(350 * time.Millisecond)
				_, _ = ch.Write([]byte("can't find session: $0\n"))
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
			}
		}
		return shellExec(cmd)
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

	delayedFail.Store(true)
	srv.DropConnections()

	// Session first becomes running (after 200ms verify) and then exits at ~350ms.
	waitSessionState(t, admin, sid, term.StateExited, 5*time.Second)

	// Audit must record session.reconnect_failed (attach_exited) and NEVER session.reconnect.
	detail := findAuditByAction(t, h, "session.reconnect_failed")
	if detail["reason"] != ReconnectReasonAttachExited {
		t.Fatalf("audit reason = %v, want %q (detail=%+v)", detail["reason"], ReconnectReasonAttachExited, detail)
	}

	// Wait past auditStableWait to verify no delayed session.reconnect is written.
	time.Sleep(700 * time.Millisecond)
	rows, err := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Action == "session.reconnect" {
			t.Fatalf("unexpected session.reconnect audit recorded after delayed 350ms exit: %+v", row)
		}
	}
}
