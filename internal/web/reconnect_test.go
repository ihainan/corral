package web

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

func setFastReconnect(h *harness, backoffs []time.Duration) {
	h.srv.reconnects.mu.Lock()
	h.srv.reconnects.backoffs = backoffs
	h.srv.reconnects.jitterFn = func(d time.Duration) time.Duration { return d }
	h.srv.reconnects.mu.Unlock()
}

// reconnectHost creates a host with a fake tmux binary whose attach-session
// stays running while the SSH channel is open and exits as soon as stdin closes
// (using only POSIX sh built-ins, since PATH only exposes sh).
func reconnectHost(t *testing.T, h *harness, owner *client, auth string) (*testutil.SSHServer, float64) {
	t.Helper()
	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
for a in "$@"; do
  case "$a" in
    list-sessions)
      printf 'work|2|1|$0|1001|/tmp/tmux-reconnect/default\nother|1|0|$1|1001|/tmp/tmux-reconnect/default\nbad.name|1|0|$2|1001|/tmp/tmux-reconnect/default\n'
      exit 0
      ;;
    display-message)
      tgt=""
      prev=""
      for b in "$@"; do
        if [ "$prev" = "-t" ]; then tgt="$b"; fi
        prev="$b"
      done
      id='$0'
      case "$tgt" in *=other:*|'$1'*) id='$1' ;; esac
      for b in "$@"; do
        case "$b" in
          *'#{session_id}'*'#{pid}'*) printf '%s|1001\n' "$id"; exit 0 ;;
          *'#{session_id}'*) printf '%s\n' "$id"; exit 0 ;;
          *'#{pid}'*) printf '1001 /tmp/tmux-reconnect/default\n'; exit 0 ;;
        esac
      done
      exit 0
      ;;
    attach-session)
      while IFS= read -r _line; do :; done
      exit 0
      ;;
  esac
done
printf 'work|2|1|$0|1001|/tmp/tmux-reconnect/default\nother|1|0|$1|1001|/tmp/tmux-reconnect/default\nbad.name|1|0|$2|1001|/tmp/tmux-reconnect/default\n'
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// Only sh on PATH: whatever tmux or herdr this machine has is not seen.
	sys := filepath.Join(t.TempDir(), "sys")
	if err := os.MkdirAll(sys, 0o755); err != nil {
		t.Fatal(err)
	}
	if sh, err := exec.LookPath("sh"); err == nil {
		if err := os.Symlink(sh, filepath.Join(sys, "sh")); err != nil {
			t.Fatal(err)
		}
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "list-sessions") || strings.Contains(cmd, "display-message") || strings.Contains(cmd, "herdr")
	}, "PATH="+sys))
	body := map[string]any{"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port, "username": "alice", "auth": auth}
	if auth == "password" {
		body["password"] = "alice-pass"
	}
	r := owner.do("POST", "/api/hosts", body)
	mustStatus(t, r, 201, "host")
	return srv, r.json()["id"].(float64)
}

func waitSignal(t *testing.T, ch <-chan struct{}, timeout time.Duration, desc string, stateFn func() any) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(timeout):
		if stateFn != nil {
			t.Fatalf("timed out after %v waiting for %s; state=%+v", timeout, desc, stateFn())
		}
		t.Fatalf("timed out after %v waiting for %s", timeout, desc)
	}
}

func waitSessionState(t *testing.T, admin *client, sid, want string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		r := admin.do("GET", "/api/sessions", nil)
		mustStatus(t, r, 200, "list sessions")
		var list []map[string]any
		_ = json.Unmarshal(r.Body, &list)
		for _, item := range list {
			if item["id"] == sid && item["state"] == want {
				return item
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("session %s did not reach state %q within %v; sessions=%s", sid, want, timeout, r.Body)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func findAuditByAction(t *testing.T, h *harness, action string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		list, err := h.store.ListAudit(context.Background(), storeAuditQuery())
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range list {
			if a.Action == action {
				var detail map[string]any
				_ = json.Unmarshal(a.Detail, &detail)
				return detail
			}
		}
		if time.Now().After(deadline) {
			actions := make([]string, 0, len(list))
			for _, a := range list {
				actions = append(actions, a.Action)
			}
			t.Fatalf("audit action %q not found within 5s; seen=%v", action, actions)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func dialTerminalWS(t *testing.T, h *harness, c *client, sid string) *websocket.Conn {
	t.Helper()
	wsURL := strings.Replace(h.ts.URL, "http://", "ws://", 1) + "/api/sessions/" + sid + "/ws"
	hdr := http.Header{
		"Cookie": []string{h.srv.cookieName() + "=" + c.cookie},
		"Origin": []string{h.cfg.Origin()},
	}
	conn, _, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("dial terminal ws: %v", err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn
}

func dialReconnectEventsWS(t *testing.T, h *harness, c *client) *websocket.Conn {
	t.Helper()
	wsURL := strings.Replace(h.ts.URL, "http://", "ws://", 1) + "/api/events/ws"
	hdr := http.Header{
		"Cookie": []string{h.srv.cookieName() + "=" + c.cookie},
		"Origin": []string{h.cfg.Origin()},
	}
	conn, _, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("dial events ws: %v", err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn
}

func readJSONUntil(t *testing.T, conn *websocket.Conn, timeout time.Duration, pred func(map[string]any) bool) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var m map[string]any
		if json.Unmarshal(data, &m) == nil && pred(m) {
			return m
		}
	}
}

func TestReconnectAutoReattachAfterDisconnect(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{25 * time.Millisecond, 25 * time.Millisecond})
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)

	// Attach both a terminal WebSocket and an /api/events/ws socket before disconnecting.
	ws := dialTerminalWS(t, h, admin, sid)
	readJSONUntil(t, ws, 3*time.Second, func(m map[string]any) bool { return m["t"] == "live" })
	evWS := dialReconnectEventsWS(t, h, admin)

	// Simulate host sleep / network outage: reject new dials and drop active connections.
	srv.SetRejectDials(true)
	srv.DropConnections()

	// Terminal WS receives a non-closing reconnecting state event with attempt & next_retry_at.
	ev := readJSONUntil(t, ws, 3*time.Second, func(m map[string]any) bool {
		return m["t"] == "state" && m["state"] == term.StateReconnecting
	})
	if attempt, _ := ev["attempt"].(float64); attempt < 1 {
		t.Fatalf("reconnecting event attempt = %v, want >= 1", ev["attempt"])
	}
	if nextAt, _ := ev["next_retry_at"].(float64); nextAt <= 0 {
		t.Fatalf("reconnecting event next_retry_at = %v, want > 0", ev["next_retry_at"])
	}
	// /api/events/ws also receives session_state=reconnecting.
	readJSONUntil(t, evWS, 3*time.Second, func(m map[string]any) bool {
		return m["t"] == "session_state" && m["session"] == sid && m["state"] == term.StateReconnecting
	})

	// API also reports state=reconnecting with attempt metadata.
	info := waitSessionState(t, admin, sid, term.StateReconnecting, 3*time.Second)
	if info["reconnect_attempt"] == nil {
		t.Fatalf("expected reconnect_attempt in session info: %+v", info)
	}

	// Let at least one retry fail while sleeping, then wake the host up.
	time.Sleep(80 * time.Millisecond)
	srv.SetRejectDials(false)

	// Terminal WS and /api/events/ws both receive running state, and session returns to running.
	readJSONUntil(t, ws, 5*time.Second, func(m map[string]any) bool {
		return m["t"] == "state" && m["state"] == term.StateRunning
	})
	readJSONUntil(t, evWS, 5*time.Second, func(m map[string]any) bool {
		return m["t"] == "session_state" && m["session"] == sid && m["state"] == term.StateRunning
	})
	waitSessionState(t, admin, sid, term.StateRunning, 3*time.Second)

	// Audit records session.reconnect with attempts and disconnected_ms.
	detail := findAuditByAction(t, h, "session.reconnect")
	if detail["session"] != sid {
		t.Fatalf("audit session = %v, want %s", detail["session"], sid)
	}
	if attempts, _ := detail["attempts"].(float64); attempts < 1 {
		t.Fatalf("audit attempts = %v, want >= 1", detail["attempts"])
	}
	if _, ok := detail["disconnected_ms"]; !ok {
		t.Fatalf("audit missing disconnected_ms: %+v", detail)
	}
}

func TestReconnectStopsOnAuthFailed(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{20 * time.Millisecond})
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)

	// Change the remote password so reconnection gets ErrAuthFailed.
	srv.SetPassword("wrong-now")
	srv.DropConnections()

	info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
	if info["reason_code"] != ReconnectReasonAuthFailed {
		t.Fatalf("reason_code = %v, want %q (info=%+v)", info["reason_code"], ReconnectReasonAuthFailed, info)
	}
	detail := findAuditByAction(t, h, "session.reconnect_failed")
	if detail["reason"] != ReconnectReasonAuthFailed {
		t.Fatalf("audit reason = %v, want %q", detail["reason"], ReconnectReasonAuthFailed)
	}
}

func TestReconnectStopsOnHostKeyMismatch(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{20 * time.Millisecond})
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)

	srv.RotateHostKey()
	srv.DropConnections()

	info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
	if info["reason_code"] != ReconnectReasonHostKeyMismatch {
		t.Fatalf("reason_code = %v, want %q (info=%+v)", info["reason_code"], ReconnectReasonHostKeyMismatch, info)
	}
	detail := findAuditByAction(t, h, "session.reconnect_failed")
	if detail["reason"] != ReconnectReasonHostKeyMismatch {
		t.Fatalf("audit reason = %v, want %q", detail["reason"], ReconnectReasonHostKeyMismatch)
	}
}

func TestReconnectStopsWhenRemoteSessionGone(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{20 * time.Millisecond})
	admin := h.admin()
	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	_ = os.MkdirAll(bin, 0o755)
	tmuxBin := filepath.Join(bin, "tmux")
	_ = os.WriteFile(tmuxBin, []byte("#!/bin/sh\nprintf 'work|1|1\\n'\n"), 0o755)
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "list-sessions")
	}))
	hr := admin.do("POST", "/api/hosts", map[string]any{"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port, "username": "alice", "auth": "password", "password": "alice-pass"})
	mustStatus(t, hr, 201, "host")
	hostID := hr.json()["id"].(float64)

	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)
	if sess, err := h.srv.terms.Get(h.userID(admin), sid); err == nil {
		sess.SetTmuxSessionID("$0")
	}

	// Remote tmux session "work" disappears while disconnected (e.g. host rebooted).
	_ = os.WriteFile(tmuxBin, []byte("#!/bin/sh\nprintf 'other|1|0\\n'\n"), 0o755)
	srv.DropConnections()

	info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
	if info["reason_code"] != ReconnectReasonSessionNotFound {
		t.Fatalf("reason_code = %v, want %q (info=%+v)", info["reason_code"], ReconnectReasonSessionNotFound, info)
	}
	detail := findAuditByAction(t, h, "session.reconnect_failed")
	if detail["reason"] != ReconnectReasonSessionNotFound {
		t.Fatalf("audit reason = %v, want %q", detail["reason"], ReconnectReasonSessionNotFound)
	}
}

func TestReconnectStopsWhenWindowExceeded(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.ReconnectWindow = 10 * time.Minute
	})
	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	h.srv.reconnects.mu.Lock()
	h.srv.reconnects.backoffs = []time.Duration{20 * time.Millisecond}
	h.srv.reconnects.jitterFn = func(d time.Duration) time.Duration { return d }
	h.srv.reconnects.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	h.srv.reconnects.mu.Unlock()

	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)

	srv.SetRejectDials(true)
	srv.DropConnections()
	waitSessionState(t, admin, sid, term.StateReconnecting, 3*time.Second)

	// Advance fake clock past the 10-minute reconnect window without waiting!
	clockMu.Lock()
	curTime = curTime.Add(11 * time.Minute)
	clockMu.Unlock()

	info := waitSessionState(t, admin, sid, term.StateLost, 5*time.Second)
	if info["reason_code"] != ReconnectReasonWindowExceeded {
		t.Fatalf("reason_code = %v, want %q (info=%+v)", info["reason_code"], ReconnectReasonWindowExceeded, info)
	}
	detail := findAuditByAction(t, h, "session.reconnect_failed")
	if detail["reason"] != ReconnectReasonWindowExceeded {
		t.Fatalf("audit reason = %v, want %q", detail["reason"], ReconnectReasonWindowExceeded)
	}
}

func TestReconnectMultiSessionSingleHostLoop(t *testing.T) {
	h := newHarness(t)
	var loops atomic.Int32
	h.srv.reconnects.mu.Lock()
	h.srv.reconnects.backoffs = []time.Duration{40 * time.Millisecond, 40 * time.Millisecond}
	h.srv.reconnects.jitterFn = func(d time.Duration) time.Duration { return d }
	h.srv.reconnects.onLoopNew = func(_, _ int64) { loops.Add(1) }
	h.srv.reconnects.mu.Unlock()

	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r1 := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r1, 201, "work")
	sid1 := r1.json()["id"].(string)

	r2 := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "other"}})
	mustStatus(t, r2, 201, "other")
	sid2 := r2.json()["id"].(string)

	srv.SetRejectDials(true)
	srv.DropConnections()

	waitSessionState(t, admin, sid1, term.StateReconnecting, 3*time.Second)
	waitSessionState(t, admin, sid2, term.StateReconnecting, 3*time.Second)

	if got := loops.Load(); got != 1 {
		t.Fatalf("host reconnect loops started = %d, want 1", got)
	}

	// While asleep, let ~100ms pass and wake host up: both sessions reattach cleanly.
	time.Sleep(100 * time.Millisecond)
	srv.SetRejectDials(false)

	waitSessionState(t, admin, sid1, term.StateRunning, 5*time.Second)
	waitSessionState(t, admin, sid2, term.StateRunning, 5*time.Second)

	if got := loops.Load(); got != 1 {
		t.Fatalf("total host reconnect loops = %d, want 1", got)
	}
}

func TestReconnectManualRetryNowAndUserClose(t *testing.T) {
	h := newHarness(t)
	// Use a long backoff (30s) so only manual "Retry now" can wake it promptly.
	setFastReconnect(h, []time.Duration{30 * time.Second})
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "work")
	sid := r.json()["id"].(string)

	srv.DropConnections()
	waitSessionState(t, admin, sid, term.StateReconnecting, 3*time.Second)

	// Trigger immediate retry via API.
	mustStatus(t, admin.do("POST", "/api/sessions/"+sid+"/reconnect", nil), 200, "retry now")
	waitSessionState(t, admin, sid, term.StateRunning, 3*time.Second)

	// Drop again with rejecting server, then close session by user -> stops loop cleanly.
	srv.SetRejectDials(true)
	srv.DropConnections()
	waitSessionState(t, admin, sid, term.StateReconnecting, 3*time.Second)

	mustStatus(t, admin.do("DELETE", "/api/sessions/"+sid, nil), 200, "close reconnecting session")
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.srv.reconnects.mu.Lock()
		n := len(h.srv.reconnects.hosts)
		h.srv.reconnects.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("reconnect host loop still active after user closed session (active=%d)", n)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestReconnectDisabledOrUnrecoverableUnchanged(t *testing.T) {
	// 1. CORRAL_RECONNECT_WINDOW=0 (ReconnectDisabled) -> goes straight to lost.
	t.Run("window_zero", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ReconnectDisabled = true })
		admin := h.admin()
		srv, hostID := reconnectHost(t, h, admin, "password")
		r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
		mustStatus(t, r, 201, "tmux")
		sid := r.json()["id"].(string)

		srv.DropConnections()
		waitSessionState(t, admin, sid, term.StateLost, 3*time.Second)
	})

	// 2. Plain shell -> not recoverable, goes straight to lost.
	t.Run("plain_shell", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		srv, hostID := reconnectHost(t, h, admin, "password")
		r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "shell"}})
		mustStatus(t, r, 201, "shell")
		sid := r.json()["id"].(string)

		srv.DropConnections()
		waitSessionState(t, admin, sid, term.StateLost, 3*time.Second)
	})

	// 3. auth=ask (no saved credential) -> does not auto-reconnect, goes straight to lost.
	t.Run("ask_auth", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		srv, hostID := reconnectHost(t, h, admin, "ask")
		r := admin.do("POST", "/api/sessions", map[string]any{
			"host_id":  hostID,
			"password": "alice-pass",
			"open":     map[string]any{"kind": "tmux", "name": "work"},
		})
		mustStatus(t, r, 201, "tmux ask")
		sid := r.json()["id"].(string)

		srv.DropConnections()
		waitSessionState(t, admin, sid, term.StateLost, 3*time.Second)
	})
}
