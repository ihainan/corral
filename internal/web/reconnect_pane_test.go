package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/testutil"
)

// TestReconnectWSQueuedInputPaneBinding verifies Item 3:
//  1. Owner hello and live messages include pane_target (and watchers do NOT).
//  2. Pending meta updates published before live reach the browser before live,
//     and live carries the latest pane_target.
//  3. Queued input bound to a previous foreground pane is rejected with
//     input_rejected (reason="pane_changed") and writes zero bytes to remote stdin.
//  4. Queued input bound to the current foreground pane succeeds and reaches stdin.
func TestReconnectWSQueuedInputPaneBinding(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	viewer := h.member(admin, "bob")
	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	_ = os.MkdirAll(bin, 0o755)
	_ = os.WriteFile(filepath.Join(bin, "tmux"), []byte(`#!/bin/sh
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      case "$*" in
        *session_windows*) printf '$0\0371\0371\0371001\037/tmp/tmux-pane/default\037work\n' ;;
        *) printf '$0\037work\n' ;;
      esac
      exit 0 ;;
    display-message)
      for b in "$@"; do
        case "$b" in
          *'#{session_id}'*'#{pid}'*'#{socket_path}'*) printf '$0\0371001\037/tmp/tmux-pane/default\n'; exit 0 ;;
          *'#{session_id}'*) printf '$0\n'; exit 0 ;;
          *'#{pid}'*) printf '1001 /tmp/tmux-pane/default\n'; exit 0 ;;
          *'#{session_name}'*) printf 'work\n'; exit 0 ;;
        esac
      done
      exit 0 ;;
  esac
done
exit 0
`), 0o755)

	var stdinMu sync.Mutex
	var stdinBuf bytes.Buffer
	stdinGot := make(chan struct{}, 8)

	shellExec := testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "list-sessions") || strings.Contains(cmd, "display-message")
	})
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if strings.Contains(cmd, "attach-session") || strings.Contains(cmd, "new-session") {
			return func(ch ssh.Channel) {
				buf := make([]byte, 4096)
				for {
					n, err := ch.Read(buf)
					if n > 0 {
						stdinMu.Lock()
						stdinBuf.Write(buf[:n])
						stdinMu.Unlock()
						select {
						case stdinGot <- struct{}{}:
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

	// Retrieve live *term.Session so we can deterministically publish tmux pane metadata.
	sess, err := h.terms.Get(h.userID(admin), sid)
	if err != nil {
		t.Fatal(err)
	}

	// Prevent background tmux_watch polling from overwriting synthetic test metadata.
	h.srv.tmuxWatch.remove(sess)

	pane1Meta := []byte(`{"t":"tmux","session":"work","session_id":"$0","server_pid":"1001","socket_path":"/tmp/tmux-pane/default","focused_pane":"%1","workspaces":[]}`)
	pane2Meta := []byte(`{"t":"tmux","session":"work","session_id":"$0","server_pid":"1001","socket_path":"/tmp/tmux-pane/default","focused_pane":"%2","workspaces":[]}`)
	wantPane1 := "tmux:1001:/tmp/tmux-pane/default:$0:%1"
	wantPane2 := "tmux:1001:/tmp/tmux-pane/default:$0:%2"

	sess.PublishMeta(pane1Meta)

	// 1. Owner connect receives pane_target in hello, receives tmux meta BEFORE live, and receives pane_target in live.
	ws := dialTerminalWS(t, h, admin, sid)
	hello := readJSONUntil(t, ws, 3*time.Second, func(m map[string]any) bool { return m["t"] == "hello" })
	if got, _ := hello["pane_target"].(string); got != wantPane1 {
		t.Fatalf("hello pane_target = %q, want %q", got, wantPane1)
	}
	var sawMetaBeforeLive bool
	var live map[string]any
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		typ, data, err := ws.Read(ctx)
		cancel()
		if err != nil {
			t.Fatalf("ws.Read before live: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var m map[string]any
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m["t"] == "tmux" {
			sawMetaBeforeLive = true
		}
		if m["t"] == "live" {
			live = m
			break
		}
	}
	if !sawMetaBeforeLive {
		t.Fatal("expected initial tmux meta to be delivered before live")
	}
	if got, _ := live["pane_target"].(string); got != wantPane1 {
		t.Fatalf("live pane_target = %q, want %q", got, wantPane1)
	}

	// 2. Foreground pane switches to %2 on the host.
	sess.PublishMeta(pane2Meta)
	// Confirm owner WS receives updated tmux meta.
	metaEv := readJSONUntil(t, ws, 3*time.Second, func(m map[string]any) bool {
		return m["t"] == "tmux" && m["focused_pane"] == "%2"
	})
	if metaEv["focused_pane"] != "%2" {
		t.Fatalf("expected focused_pane %%2, got %+v", metaEv)
	}

	// 3. Stale queued_input targeting %1 must be rejected with pane_changed and NEVER written to stdin.
	stalePayload := "rm -rf /tmp/wrong-pane\r"
	frame, _ := json.Marshal(map[string]any{
		"t":           "queued_input",
		"pane_target": wantPane1,
		"data":        base64.StdEncoding.EncodeToString([]byte(stalePayload)),
	})
	wctx, wcancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := ws.Write(wctx, websocket.MessageText, frame); err != nil {
		wcancel()
		t.Fatalf("ws write stale queued_input: %v", err)
	}
	wcancel()

	rej := readJSONUntil(t, ws, 3*time.Second, func(m map[string]any) bool { return m["t"] == "input_rejected" })
	if rej["reason"] != "pane_changed" {
		t.Fatalf("input_rejected reason = %v, want pane_changed", rej["reason"])
	}
	if rej["unsent"] != stalePayload {
		t.Fatalf("input_rejected unsent = %q, want %q", rej["unsent"], stalePayload)
	}
	if nb, _ := rej["unsent_bytes"].(float64); int(nb) != len(stalePayload) {
		t.Fatalf("input_rejected unsent_bytes = %v, want %d", rej["unsent_bytes"], len(stalePayload))
	}
	time.Sleep(50 * time.Millisecond)
	stdinMu.Lock()
	leaked := stdinBuf.String()
	stdinMu.Unlock()
	if leaked != "" {
		t.Fatalf("remote stdin received stale-pane queued_input: %q", leaked)
	}

	// 4. Matching queued_input targeting %2 is accepted and written to remote stdin.
	goodPayload := "echo right-pane\r"
	goodFrame, _ := json.Marshal(map[string]any{
		"t":           "queued_input",
		"pane_target": wantPane2,
		"data":        base64.StdEncoding.EncodeToString([]byte(goodPayload)),
	})
	wctx2, wcancel2 := context.WithTimeout(context.Background(), 3*time.Second)
	if err := ws.Write(wctx2, websocket.MessageText, goodFrame); err != nil {
		wcancel2()
		t.Fatalf("ws write matching queued_input: %v", err)
	}
	wcancel2()

	select {
	case <-stdinGot:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for matching queued_input on remote stdin (current pane_target=%q)", paneTargetOfSession(sess))
	}
	stdinMu.Lock()
	gotStdin := stdinBuf.String()
	stdinMu.Unlock()
	if gotStdin != goodPayload {
		t.Fatalf("remote stdin = %q, want %q", gotStdin, goodPayload)
	}

	// 5. Read-only watcher must NOT receive owner pane_target in hello or live.
	sr := admin.do("POST", "/api/sessions/"+sid+"/shares", map[string]any{"username": "bob"})
	mustStatus(t, sr, 200, "share session")
	watchWS, err := h.dialWatch(viewer, sid)
	if err != nil {
		t.Fatalf("dial watcher ws: %v", err)
	}
	defer watchWS.Close(websocket.StatusNormalClosure, "")
	wHello := readJSONUntil(t, watchWS, 3*time.Second, func(m map[string]any) bool { return m["t"] == "hello" })
	if _, has := wHello["pane_target"]; has {
		t.Fatalf("watcher hello must not expose owner pane_target: %+v", wHello)
	}
	wLive := readJSONUntil(t, watchWS, 3*time.Second, func(m map[string]any) bool { return m["t"] == "live" })
	if _, has := wLive["pane_target"]; has {
		t.Fatalf("watcher live must not expose owner pane_target: %+v", wLive)
	}
}

func TestPaneTargetOfMeta(t *testing.T) {
	cases := []struct {
		name        string
		persistence string
		meta        string
		want        string
	}{
		{"plain none", "none", "", "none"},
		{"herdr focused", "herdr", `{"t":"herdr","session":"dev","focused_pane":"w1:p2"}`, "herdr:dev:w1:p2"},
		{"herdr lost", "herdr", `{"t":"herdr","session":"dev","focused_pane":"w1:p2","lost":true}`, ""},
		{"herdr missing pane", "herdr", `{"t":"herdr","session":"dev"}`, ""},
		{"tmux focused", "tmux", `{"t":"tmux","session":"work","session_id":"$3","server_pid":"99","socket_path":"/tmp/t","focused_pane":"%4"}`, "tmux:99:/tmp/t:$3:%4"},
		{"tmux fallback name", "tmux", `{"t":"tmux","session":"work","server_pid":"99","socket_path":"/tmp/t","focused_pane":"%4"}`, "tmux:99:/tmp/t:work:%4"},
		{"tmux lost", "tmux", `{"t":"tmux","session":"work","session_id":"$3","focused_pane":"%4","lost":true}`, ""},
		{"fallback meta none", "herdr", `{"t":"meta","persistence":"none"}`, "none"},
	}
	for _, tc := range cases {
		if got := paneTargetOfMeta(tc.persistence, []byte(tc.meta)); got != tc.want {
			t.Errorf("%s: paneTargetOfMeta = %q, want %q", tc.name, got, tc.want)
		}
	}
}
