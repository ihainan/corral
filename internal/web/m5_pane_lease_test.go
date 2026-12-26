package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
)

type paneLeaseFrame struct {
	T             string `json:"t"`
	State         string `json:"state"`
	HasController bool   `json:"has_controller"`
}

func readNextLease(t *testing.T, ctx context.Context, ws *websocket.Conn) paneLeaseFrame {
	t.Helper()
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("read lease frame: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg paneLeaseFrame
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatalf("unmarshal text frame %s: %v", data, err)
		}
		if msg.T == "lease" {
			return msg
		}
	}
}

func readNextBinary(t *testing.T, ctx context.Context, ws *websocket.Conn) string {
	t.Helper()
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("read binary frame: %v", err)
		}
		if typ == websocket.MessageBinary {
			return string(data)
		}
	}
}

// TestPaneLeaseMultiViewerControlTakeoverRelease verifies the M5 single-controller
// multi-viewer pane hub contract on GET /api/sessions/{id}/pane-ws:
//  1. 1st viewer gets state="control", has_controller=true.
//  2. 2nd viewer attaches simultaneously (NOT 409!) as state="readonly", has_controller=true,
//     receiving bounded recent replay bytes + live output.
//  3. Server strictly drops raw input and resize frames sent by non-controller viewers.
//  4. 2nd viewer sending {"t":"takeover"} promotes 2nd viewer to "control" and transitions
//     1st viewer to "replaced" (has_controller=true).
//  5. 2nd viewer sending {"t":"release"} demotes it to "readonly" with has_controller=false.
//  6. Closing all viewers cleanly tears down the shared remote SSH channel and releases the slot.
func TestPaneLeaseMultiViewerControlTakeoverRelease(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv := h.sshServer(t.TempDir())

	var (
		mu          sync.Mutex
		receivedIn  []string
		resizeCalls []paneWindowChangeMsg
		paneOpens   atomic.Int32
		armed       atomic.Bool
	)

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != "session" || !armed.Load() {
			return false
		}
		paneOpens.Add(1)
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go func() {
			defer ch.Close()
			for r := range reqs {
				switch r.Type {
				case "pty-req":
					_ = r.Reply(true, nil)
				case "exec":
					_ = r.Reply(true, nil)
					_, _ = ch.Write([]byte("HELLO_INITIAL_BANNER\r\n"))
					go func() {
						buf := make([]byte, 4096)
						for {
							n, rerr := ch.Read(buf)
							if n > 0 {
								s := string(buf[:n])
								mu.Lock()
								receivedIn = append(receivedIn, s)
								mu.Unlock()
								_, _ = ch.Write([]byte("ECHO:" + s))
							}
							if rerr != nil {
								return
							}
						}
					}()
				case "window-change":
					var w paneWindowChangeMsg
					if ssh.Unmarshal(r.Payload, &w) == nil {
						mu.Lock()
						resizeCalls = append(resizeCalls, w)
						mu.Unlock()
					}
					if r.WantReply {
						_ = r.Reply(true, nil)
					}
				case "signal":
					if r.WantReply {
						_ = r.Reply(true, nil)
					}
					return
				default:
					if r.WantReply {
						_ = r.Reply(false, nil)
					}
				}
			}
		}()
		return true
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": r.json()["id"]})
	mustStatus(t, r, 201, "open session")
	sessID := r.json()["id"].(string)
	sess, err := h.terms.Get(h.userID(admin), sessID)
	if err != nil {
		t.Fatal(err)
	}

	h.srv.herdrSocks.set(sessID, "/run/herdr.sock")
	h.srv.herdrSocks.setServer(sessID, "test", h.userID(admin), func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{
			Panes: []herdr.Pane{{ID: "w1:p1", TerminalID: "term_lease_1"}},
		}, time.Now()
	}, nil)
	armed.Store(true)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	wsURL := strings.Replace(h.ts.URL, "http", "ws", 1) + "/api/sessions/" + sessID + "/pane-ws?pane=w1:p1&cols=80&rows=24"
	hdr := http.Header{}
	hdr.Set("Origin", h.cfg.Origin())
	hdr.Set("Cookie", h.srv.cookieName()+"="+admin.cookie)

	// 1. First viewer connects -> control, has_controller=true.
	ws1, resp1, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("ws1 dial (status=%v): %v", resp1, err)
	}
	defer ws1.CloseNow()

	l1 := readNextLease(t, ctx, ws1)
	if l1.State != "control" || !l1.HasController {
		t.Fatalf("ws1 initial lease = %+v, want control/has_controller=true", l1)
	}
	if out1 := readNextBinary(t, ctx, ws1); !strings.Contains(out1, "HELLO_INITIAL_BANNER") {
		t.Fatalf("ws1 initial output = %q, want HELLO_INITIAL_BANNER", out1)
	}

	// 2. Second viewer connects simultaneously -> NOT 409; gets readonly, has_controller=true + replay.
	ws2, resp2, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("ws2 dial failed (status=%v): %v", resp2, err)
	}
	defer ws2.CloseNow()

	l2 := readNextLease(t, ctx, ws2)
	if l2.State != "readonly" || !l2.HasController {
		t.Fatalf("ws2 initial lease = %+v, want readonly/has_controller=true", l2)
	}
	if replay2 := readNextBinary(t, ctx, ws2); !strings.Contains(replay2, "HELLO_INITIAL_BANNER") {
		t.Fatalf("ws2 replay = %q, want HELLO_INITIAL_BANNER", replay2)
	}
	if got := paneOpens.Load(); got != 1 {
		t.Fatalf("expected 1 shared SSH pane channel, got %d", got)
	}

	// 3. Non-controller (ws2) sends binary input and resize -> server MUST drop both.
	if err := ws2.Write(ctx, websocket.MessageBinary, []byte("RO_SHOULD_DROP")); err != nil {
		t.Fatalf("ws2 write input: %v", err)
	}
	if err := ws2.Write(ctx, websocket.MessageText, []byte(`{"t":"resize","cols":132,"rows":40}`)); err != nil {
		t.Fatalf("ws2 write resize: %v", err)
	}
	// Send valid input from controller (ws1) to flush ordering and confirm only ws1 reached PTY.
	if err := ws1.Write(ctx, websocket.MessageBinary, []byte("CTRL1_OK")); err != nil {
		t.Fatalf("ws1 write input: %v", err)
	}
	if echo1 := readNextBinary(t, ctx, ws1); !strings.Contains(echo1, "ECHO:CTRL1_OK") {
		t.Fatalf("ws1 echo = %q, want ECHO:CTRL1_OK", echo1)
	}
	if echo2 := readNextBinary(t, ctx, ws2); !strings.Contains(echo2, "ECHO:CTRL1_OK") {
		t.Fatalf("ws2 live broadcast = %q, want ECHO:CTRL1_OK", echo2)
	}
	mu.Lock()
	joined := strings.Join(receivedIn, "|")
	resizesBefore := len(resizeCalls)
	mu.Unlock()
	if strings.Contains(joined, "RO_SHOULD_DROP") {
		t.Fatalf("server leaked readonly input to PTY: %q", joined)
	}
	if resizesBefore != 0 {
		t.Fatalf("server leaked readonly resize to PTY: %+v", resizeCalls)
	}

	// 4. ws2 sends takeover -> ws2 becomes control (and applies resize), ws1 transitions to replaced.
	if err := ws2.Write(ctx, websocket.MessageText, []byte(`{"t":"takeover","cols":120,"rows":36}`)); err != nil {
		t.Fatalf("ws2 takeover: %v", err)
	}
	l2Take := readNextLease(t, ctx, ws2)
	if l2Take.State != "control" || !l2Take.HasController {
		t.Fatalf("ws2 after takeover = %+v, want control/has_controller=true", l2Take)
	}
	l1Rep := readNextLease(t, ctx, ws1)
	if l1Rep.State != "replaced" || !l1Rep.HasController {
		t.Fatalf("ws1 after takeover = %+v, want replaced/has_controller=true", l1Rep)
	}

	// Replaced ws1 input & resize must now be dropped, while ws2 input succeeds.
	if err := ws1.Write(ctx, websocket.MessageBinary, []byte("REPLACED_DROP")); err != nil {
		t.Fatalf("ws1 write after replaced: %v", err)
	}
	if err := ws1.Write(ctx, websocket.MessageText, []byte(`{"t":"resize","cols":60,"rows":20}`)); err != nil {
		t.Fatalf("ws1 resize after replaced: %v", err)
	}
	if err := ws2.Write(ctx, websocket.MessageBinary, []byte("CTRL2_OK")); err != nil {
		t.Fatalf("ws2 write after takeover: %v", err)
	}
	if echo2 := readNextBinary(t, ctx, ws2); !strings.Contains(echo2, "ECHO:CTRL2_OK") {
		t.Fatalf("ws2 echo = %q, want ECHO:CTRL2_OK", echo2)
	}
	mu.Lock()
	joinedAfter := strings.Join(receivedIn, "|")
	resizesCopy := append([]paneWindowChangeMsg(nil), resizeCalls...)
	mu.Unlock()
	if strings.Contains(joinedAfter, "REPLACED_DROP") {
		t.Fatalf("server leaked replaced-viewer input to PTY: %q", joinedAfter)
	}
	if len(resizesCopy) != 1 || resizesCopy[0].Columns != 120 || resizesCopy[0].Rows != 36 {
		t.Fatalf("unexpected resize calls: %+v, want single 120x36 from takeover", resizesCopy)
	}

	// 5. ws2 sends release -> ws2 becomes readonly with has_controller=false; ws1 stays replaced with has_controller=false.
	if err := ws2.Write(ctx, websocket.MessageText, []byte(`{"t":"release"}`)); err != nil {
		t.Fatalf("ws2 release: %v", err)
	}
	l2Rel := readNextLease(t, ctx, ws2)
	if l2Rel.State != "readonly" || l2Rel.HasController {
		t.Fatalf("ws2 after release = %+v, want readonly/has_controller=false", l2Rel)
	}
	l1Rel := readNextLease(t, ctx, ws1)
	if l1Rel.State != "replaced" || l1Rel.HasController {
		t.Fatalf("ws1 after release = %+v, want replaced/has_controller=false", l1Rel)
	}

	// 6. Close both viewers and confirm the pane attach key is cleanly reclaimed.
	ws1.Close(websocket.StatusNormalClosure, "done")
	ws2.Close(websocket.StatusNormalClosure, "done")
	deadline := time.Now().Add(3 * time.Second)
	for {
		if rel, ok := h.srv.paneAttaches.claimKey(sess.Client(), "term_lease_1"); ok {
			rel()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pane attach key was not released after all viewers disconnected")
		}
		time.Sleep(15 * time.Millisecond)
	}
}
