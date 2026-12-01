//go:build linux

package web

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
)

func makeTestPushSub(t *testing.T, userID int64, loginHash, endpoint string) *store.PushSubscription {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	return &store.PushSubscription{
		UserID:    userID,
		LoginHash: loginHash,
		Endpoint:  endpoint,
		P256dh:    base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
		Auth:      base64.RawURLEncoding.EncodeToString(auth),
	}
}

func sendFocusWithSub(t *testing.T, ws *websocket.Conn, focused bool, subHash string) {
	t.Helper()
	msg := map[string]any{"t": "focus", "focused": focused}
	if subHash != "" {
		msg["sub"] = subHash
	}
	b, _ := json.Marshal(msg)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatalf("write focus message: %v", err)
	}
}

func waitSubFocused(t *testing.T, h *harness, userID int64, subHash string, want bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h.srv.events.IsSubscriptionFocused(userID, subHash) == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("IsSubscriptionFocused(%d, %s) = %v, want %v", userID, subHash, h.srv.events.IsSubscriptionFocused(userID, subHash), want)
}

// TestPerSubscriptionFocusSuppression exercises the real Notifier.deliver path
// with two devices (desktop A + phone B) for the same account:
//   - A focused & active, B unfocused: "done" / "handled" / "session_ended"
//     skip ONLY A while B still receives them; skipped Replace alerts send
//     {"t":"alert_dismiss","tag":...,"seq":...} over /api/events/ws to A.
//   - "needs" and "failed" still deliver to BOTH A and B.
//   - A silently offline (within 45s TTL): B still receives "done".
//   - Plain {"t":"ping"} does NOT extend A's focus TTL; once expired, A
//     receives "done" again.
//   - {"t":"ping","focused":true,"sub":hashA} renews A's focus;
//     {"t":"ping","focused":false} (5-min idle) or blur or WS close immediately
//     restores delivery to A.
func TestPerSubscriptionFocusSuppression(t *testing.T) {
	var hitMu sync.Mutex
	hits := map[string]int{}
	pushSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitMu.Lock()
		hits[r.URL.Path]++
		hitMu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer pushSrv.Close()

	countOf := func(path string) int {
		hitMu.Lock()
		defer hitMu.Unlock()
		return hits[path]
	}
	waitCount := func(path string, want int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if countOf(path) >= want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("push count for %s = %d, want >= %d", path, countOf(path), want)
	}

	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	u, err := h.srv.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatalf("lookup alice: %v", err)
	}

	// Wire a real Notifier with per-subscription focus skipping onto h.srv.
	n, err := notify.New(context.Background(), h.srv.store, nil, notify.Options{
		ExtraPushHosts: []string{"127.0.0.1"},
		LoginValid:     func(context.Context, string) (bool, error) { return true, nil },
		Transport:      pushSrv.Client().Transport,
	})
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}
	t.Cleanup(n.Stop)
	n.SetSkipFocusedSubscription(h.srv.events.IsSubscriptionFocused, h.srv.events.BroadcastAlertDismiss)
	h.srv.notifier = n

	// Register two subscriptions for Alice: desktop A and phone B.
	ctx := context.Background()
	if err := h.srv.store.CreateLoginSession(ctx, "login-a", u.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.store.CreateLoginSession(ctx, "login-b", u.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	epA := pushSrv.URL + "/push/A"
	epB := pushSrv.URL + "/push/B"
	hashA := notify.EndpointHash(epA)
	if _, err := h.srv.store.SavePushSubscription(ctx, makeTestPushSub(t, u.ID, "login-a", epA), 10); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.store.SavePushSubscription(ctx, makeTestPushSub(t, u.ID, "login-b", epB), 10); err != nil {
		t.Fatal(err)
	}

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	h.srv.events.SetNowForTest(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	})
	h.srv.events.SetFocusTTL(45 * time.Second)

	wsA, resp, err := dialEventsWS(t, h, alice, h.cfg.Origin())
	if err != nil {
		t.Fatalf("dial /api/events/ws: %v (resp=%v)", err, resp)
	}
	defer wsA.Close(websocket.StatusNormalClosure, "")
	if m := readPushMsg(t, wsA, 3*time.Second); m.T != "cover" {
		t.Fatalf("first message = %+v, want cover", m)
	}

	// 1. Desktop A focuses with its subscription hash; B is unfocused.
	sendFocusWithSub(t, wsA, true, hashA)
	waitSubFocused(t, h, u.ID, hashA, true)

	// "done": skipped on A, delivered to B.
	if out := h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Done: Build", TitleZh: "已完成：Build", URL: "/agents?s=s1&pane=p1", Tag: "t-done-1", Kind: "done",
	}); out != notify.SendSent {
		t.Fatalf("done outcome = %v, want SendSent", out)
	}
	waitCount("/push/B", 1)
	time.Sleep(80 * time.Millisecond)
	if got := countOf("/push/A"); got != 0 {
		t.Fatalf("focused desktop A received %d done pushes, want 0", got)
	}

	// "handled" replacement: skipped on A (gets WS alert_dismiss with seq), delivered to B.
	if out := h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Handled: A", TitleZh: "已处理：A", URL: "/agents?s=s1&pane=p1", Tag: "t-handled-1", Kind: "handled", Replace: true, Quiet: true,
	}); out != notify.SendSent {
		t.Fatalf("handled outcome = %v, want SendSent", out)
	}
	waitCount("/push/B", 2)
	rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
	_, data, rerr := wsA.Read(rctx)
	rcancel()
	if rerr != nil {
		t.Fatalf("read alert_dismiss on A: %v", rerr)
	}
	var dismissMsg struct {
		T   string `json:"t"`
		Tag string `json:"tag"`
		Seq int64  `json:"seq"`
	}
	if err := json.Unmarshal(data, &dismissMsg); err != nil {
		t.Fatalf("unmarshal alert_dismiss: %v", err)
	}
	if dismissMsg.T != "alert_dismiss" || dismissMsg.Tag != "t-handled-1" || dismissMsg.Seq <= 0 {
		t.Fatalf("alert_dismiss = %+v, want tag=t-handled-1 with seq>0", dismissMsg)
	}
	if got := countOf("/push/A"); got != 0 {
		t.Fatalf("focused desktop A received %d handled pushes, want 0", got)
	}

	// "needs" & "failed": delivered to BOTH A and B.
	h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Approval needed: A", URL: "/agents?s=s1&pane=p1", Tag: "t-needs-1", Kind: "needs",
	})
	h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Stopped with an error: B", URL: "/agents?s=s1&pane=p2", Tag: "t-failed-1", Kind: "failed",
	})
	waitCount("/push/A", 2)
	waitCount("/push/B", 4)

	// 2. Plain {"t":"ping"} without focused field MUST NOT renew A's focus TTL.
	clockMu.Lock()
	curNow = curNow.Add(30 * time.Second)
	clockMu.Unlock()
	pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := wsA.Write(pctx, websocket.MessageText, []byte(`{"t":"ping"}`)); err != nil {
		pcancel()
		t.Fatalf("write plain ping: %v", err)
	}
	pcancel()
	if m := readPushMsg(t, wsA, 3*time.Second); m.T != "pong" {
		t.Fatalf("ping reply = %+v, want pong", m)
	}
	// Still within original 45s TTL at +30s; advance +20s (total 50s > 45s) -> expired!
	clockMu.Lock()
	curNow = curNow.Add(20 * time.Second)
	clockMu.Unlock()
	if h.srv.events.IsSubscriptionFocused(u.ID, hashA) {
		t.Fatal("plain ping must not extend focus TTL")
	}
	h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Done: After TTL", URL: "/agents?s=s1&pane=p1", Tag: "t-done-2", Kind: "done",
	})
	waitCount("/push/A", 3)
	waitCount("/push/B", 5)

	// 3. Re-focus A, renew explicitly via {"t":"ping","focused":true,"sub":hashA},
	// then report {"t":"ping","focused":false} (simulating 5-min user idle).
	sendFocusWithSub(t, wsA, true, hashA)
	waitSubFocused(t, h, u.ID, hashA, true)
	clockMu.Lock()
	curNow = curNow.Add(30 * time.Second)
	clockMu.Unlock()
	renewPing, _ := json.Marshal(map[string]any{"t": "ping", "focused": true, "sub": hashA})
	pctx, pcancel = context.WithTimeout(context.Background(), 3*time.Second)
	if err := wsA.Write(pctx, websocket.MessageText, renewPing); err != nil {
		pcancel()
		t.Fatalf("write focused ping: %v", err)
	}
	pcancel()
	if m := readPushMsg(t, wsA, 3*time.Second); m.T != "pong" {
		t.Fatalf("focused ping reply = %+v, want pong", m)
	}
	clockMu.Lock()
	curNow = curNow.Add(30 * time.Second)
	clockMu.Unlock()
	if !h.srv.events.IsSubscriptionFocused(u.ID, hashA) {
		t.Fatal("ping with explicit focused=true should renew focus TTL")
	}
	// While A is focused (or silently offline within TTL), B still receives "done".
	h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Done: While A active", URL: "/agents?s=s1&pane=p1", Tag: "t-done-3", Kind: "done",
	})
	waitCount("/push/B", 6)
	time.Sleep(80 * time.Millisecond)
	if got := countOf("/push/A"); got != 3 {
		t.Fatalf("A count while active = %d, want 3", got)
	}

	// Simulate 5-minute idle: ping sends focused=false -> A immediately resumes receiving.
	pctx, pcancel = context.WithTimeout(context.Background(), 3*time.Second)
	if err := wsA.Write(pctx, websocket.MessageText, []byte(`{"t":"ping","focused":false}`)); err != nil {
		pcancel()
		t.Fatalf("write idle ping: %v", err)
	}
	pcancel()
	if m := readPushMsg(t, wsA, 3*time.Second); m.T != "pong" {
		t.Fatalf("idle ping reply = %+v, want pong", m)
	}
	waitSubFocused(t, h, u.ID, hashA, false)
	h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Done: After 5m idle", URL: "/agents?s=s1&pane=p1", Tag: "t-done-4", Kind: "done",
	})
	waitCount("/push/A", 4)
	waitCount("/push/B", 7)

	// 4. Blur via focus=false and WS close also clear focus immediately.
	sendFocusWithSub(t, wsA, true, hashA)
	waitSubFocused(t, h, u.ID, hashA, true)
	sendFocusWithSub(t, wsA, false, hashA)
	waitSubFocused(t, h, u.ID, hashA, false)
	h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Done: After blur", URL: "/agents?s=s1&pane=p1", Tag: "t-done-5", Kind: "done",
	})
	waitCount("/push/A", 5)
	waitCount("/push/B", 8)
}
