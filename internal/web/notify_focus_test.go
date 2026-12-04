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

type wsInPageAlertMsg struct {
	T        string   `json:"t"`
	Title    string   `json:"title"`
	TitleZh  string   `json:"title_zh"`
	Body     string   `json:"body"`
	BodyZh   string   `json:"body_zh"`
	Task     string   `json:"task"`
	TaskZh   string   `json:"task_zh"`
	Host     string   `json:"host"`
	Agent    string   `json:"agent"`
	AgentZh  string   `json:"agent_zh"`
	Parent   string   `json:"parent"`
	ParentZh string   `json:"parent_zh"`
	Detail   string   `json:"detail"`
	DetailZh string   `json:"detail_zh"`
	At       int64    `json:"at"`
	URL      string   `json:"url"`
	Targets  []string `json:"targets"`
	Tag      string   `json:"tag"`
	Seq      int64    `json:"seq"`
	Quiet    bool     `json:"quiet"`
	Kind     string   `json:"kind"`
	Replace  bool     `json:"replace"`
}

type wsReader struct {
	ch chan wsInPageAlertMsg
}

func startWSReader(ws *websocket.Conn) *wsReader {
	r := &wsReader{ch: make(chan wsInPageAlertMsg, 64)}
	go func() {
		defer close(r.ch)
		for {
			_, data, err := ws.Read(context.Background())
			if err != nil {
				return
			}
			var m wsInPageAlertMsg
			if json.Unmarshal(data, &m) == nil {
				r.ch <- m
			}
		}
	}()
	return r
}

func (r *wsReader) read(t *testing.T, timeout time.Duration) wsInPageAlertMsg {
	t.Helper()
	select {
	case m, ok := <-r.ch:
		if !ok {
			t.Fatal("ws reader closed unexpectedly")
		}
		return m
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for ws message after %v", timeout)
		return wsInPageAlertMsg{}
	}
}

func (r *wsReader) expectNone(t *testing.T, wait time.Duration) {
	t.Helper()
	select {
	case m, ok := <-r.ch:
		if ok {
			t.Fatalf("expected no WS message within %v, got %+v", wait, m)
		}
	case <-time.After(wait):
	}
}

// TestInPageAlertsOverEventsWS verifies Phase 4 real-time inpage_alert delivery:
//   - Focused subscribed tab receives inpage_alert for every kind (needs, failed,
//     done, handled, session_ended, plus rate-limit summary targets), while done
//     still skips Web Push on that focused device (phone B still gets push).
//   - Unfocused / blurred / TTL-expired tab does NOT receive inpage_alert.
//   - Focused tab WITHOUT a Web Push subscription still receives inpage_alert
//     and does NOT suppress Web Push on other subscribed devices (f9729cd).
//   - Rate-limit and same-tag minGap dedup apply to the WS inpage_alert channel.
func TestInPageAlertsOverEventsWS(t *testing.T) {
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
	alice := h.member(admin, "alice-ip")
	u, err := h.srv.store.UserByName(context.Background(), "alice-ip")
	if err != nil {
		t.Fatalf("lookup alice-ip: %v", err)
	}

	n, err := notify.New(context.Background(), h.srv.store, nil, notify.Options{
		ExtraPushHosts: []string{"127.0.0.1"},
		LoginValid:     func(context.Context, string) (bool, error) { return true, nil },
		Transport:      pushSrv.Client().Transport,
		RateMax:        10,
		RateWindow:     time.Minute,
	})
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}
	t.Cleanup(n.Stop)
	n.SetSkipFocusedSubscription(h.srv.events.IsSubscriptionFocused, h.srv.events.BroadcastAlertDismiss)
	n.SetInPageAlert(h.srv.events.BroadcastInPageAlert)
	h.srv.notifier = n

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
	hashB := notify.EndpointHash(epB)
	if _, err := h.srv.store.SavePushSubscription(ctx, makeTestPushSub(t, u.ID, "login-a", epA), 10); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.store.SavePushSubscription(ctx, makeTestPushSub(t, u.ID, "login-b", epB), 10); err != nil {
		t.Fatal(err)
	}

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	h.srv.events.SetNowForTest(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	})
	h.srv.events.SetFocusTTL(45 * time.Second)

	// Dial two WS connections:
	// - wsFocusedSub: focused browser WITH push subscription hashA
	// - wsUnfocused: unfocused browser tab (never reports focused=true)
	wsFocusedSub, _, err := dialEventsWS(t, h, alice, h.cfg.Origin())
	if err != nil {
		t.Fatalf("dial wsFocusedSub: %v", err)
	}
	defer wsFocusedSub.Close(websocket.StatusNormalClosure, "")
	rdFocusedSub := startWSReader(wsFocusedSub)
	if m := rdFocusedSub.read(t, 3*time.Second); m.T != "cover" {
		t.Fatalf("first msg on wsFocusedSub = %+v, want cover", m)
	}

	wsUnfocused, _, err := dialEventsWS(t, h, alice, h.cfg.Origin())
	if err != nil {
		t.Fatalf("dial wsUnfocused: %v", err)
	}
	defer wsUnfocused.Close(websocket.StatusNormalClosure, "")
	rdUnfocused := startWSReader(wsUnfocused)
	if m := rdUnfocused.read(t, 3*time.Second); m.T != "cover" {
		t.Fatalf("first msg on wsUnfocused = %+v, want cover", m)
	}

	sendFocusWithSub(t, wsFocusedSub, true, hashA)
	waitSubFocused(t, h, u.ID, hashA, true)

	// 1. All kinds arrive as inpage_alert on focused tab; unfocused tab gets none.
	kinds := []notify.Note{
		{
			Title: "Approval needed: Task1", TitleZh: "需要批准：Task1", Body: "Run test", BodyZh: "运行测试",
			Task: "Task1 Full Name", TaskZh: "Task1 完整任务名",
			Host: "prod-dev-box", Agent: "Claude Code", AgentZh: "Claude Code",
			Parent: "Main Session", ParentZh: "主会话",
			Detail: "Claude Code wants to run: go test ./...", DetailZh: "Claude Code 要运行命令：go test ./...",
			URL: "/agents?s=s1&pane=p1", Targets: []string{"/agents?s=s1&pane=p1"}, Tag: "k-needs", Kind: "needs",
		},
		{Title: "Stopped with an error: Task2", TitleZh: "出错停止：Task2", Body: "Rate limit", BodyZh: "限流", Detail: "API rate limit reached", DetailZh: "API 限流，这一轮没有完成", Host: "gpu-01", Agent: "Codex", AgentZh: "Codex", URL: "/agents?s=s1&pane=p2", Tag: "k-failed", Kind: "failed"},
		{Title: "Done: Task3", TitleZh: "已完成：Task3", Body: "Finished", BodyZh: "已完成", Detail: "All 42 tests passed.", DetailZh: "全部 42 个测试通过。", Host: "gpu-02", Agent: "Antigravity CLI", AgentZh: "Antigravity CLI", URL: "/agents?s=s1&pane=p3", Tag: "k-done", Kind: "done", Quiet: true},
		{Title: "Handled: Task1", TitleZh: "已处理：Task1", URL: "/agents?s=s1&pane=p1", Tag: "k-needs", Kind: "handled", Replace: true, Quiet: true},
		{Title: "Session ended: Task4", TitleZh: "会话已结束：Task4", URL: "/", Tag: "k-ended", Kind: "session_ended", Replace: true, Quiet: true},
	}
	for _, note := range kinds {
		if out := h.srv.sendNoteOutcome(ctx, u.ID, note); out != notify.SendSent {
			t.Fatalf("send kind=%s outcome = %v, want SendSent", note.Kind, out)
		}
	}

	// Read all expected messages on wsFocusedSub (inpage_alert for all 5, plus
	// alert_dismiss for the 2 skipped replace kinds: handled & session_ended).
	gotAlerts := map[string]wsInPageAlertMsg{}
	gotDismiss := map[string]int64{}
	for len(gotAlerts) < len(kinds) || len(gotDismiss) < 2 {
		m := rdFocusedSub.read(t, 3*time.Second)
		switch m.T {
		case "inpage_alert":
			gotAlerts[m.Kind] = m
		case "alert_dismiss":
			gotDismiss[m.Tag] = m.Seq
		default:
			t.Fatalf("unexpected WS message on wsFocusedSub: %+v", m)
		}
	}

	if a := gotAlerts["needs"]; a.TitleZh != "需要批准：Task1" || a.Tag != "k-needs" || a.Seq <= 0 || len(a.Targets) != 1 || a.Targets[0] != "/agents?s=s1&pane=p1" ||
		a.Host != "prod-dev-box" || a.Agent != "Claude Code" || a.ParentZh != "主会话" ||
		a.DetailZh != "Claude Code 要运行命令：go test ./..." || a.TaskZh != "Task1 完整任务名" || a.At <= 0 {
		t.Fatalf("needs inpage_alert mismatch: %+v", a)
	}
	if a := gotAlerts["failed"]; a.TitleZh != "出错停止：Task2" || a.Tag != "k-failed" || a.Seq <= 0 || a.Host != "gpu-01" || a.Agent != "Codex" || a.DetailZh != "API 限流，这一轮没有完成" || a.At <= 0 {
		t.Fatalf("failed inpage_alert mismatch: %+v", a)
	}
	if a := gotAlerts["done"]; a.TitleZh != "已完成：Task3" || a.Tag != "k-done" || a.Seq <= 0 || a.URL != "/agents?s=s1&pane=p3" || a.Host != "gpu-02" || a.Agent != "Antigravity CLI" || a.DetailZh != "全部 42 个测试通过。" || a.At <= 0 {
		t.Fatalf("done inpage_alert mismatch: %+v", a)
	}
	if a := gotAlerts["handled"]; !a.Replace || a.Tag != "k-needs" || a.Seq <= 0 {
		t.Fatalf("handled inpage_alert mismatch: %+v", a)
	}
	if a := gotAlerts["session_ended"]; !a.Replace || a.Tag != "k-ended" || a.Seq <= 0 {
		t.Fatalf("session_ended inpage_alert mismatch: %+v", a)
	}
	if gotDismiss["k-needs"] != gotAlerts["handled"].Seq || gotDismiss["k-ended"] != gotAlerts["session_ended"].Seq {
		t.Fatalf("alert_dismiss seqs = %+v, want matching seqs for handled & session_ended", gotDismiss)
	}

	// Done/handled/session_ended still skip Web Push on focused device A;
	// phone B receives all 5 pushes, while A receives only needs + failed (2).
	waitCount("/push/B", 5)
	waitCount("/push/A", 2)
	time.Sleep(80 * time.Millisecond)
	if gotA := countOf("/push/A"); gotA != 2 {
		t.Fatalf("focused device A push count = %d, want 2 (done/handled/session_ended skipped)", gotA)
	}

	// Unfocused tab received ZERO messages.
	rdUnfocused.expectNone(t, 150*time.Millisecond)

	// 2. Duplicate same-tag done within minGap is collapsed on the WS channel too.
	if out := h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Done: Task3 duplicate", TitleZh: "已完成：Task3 重复", URL: "/agents?s=s1&pane=p3", Tag: "k-done", Kind: "done", Quiet: true,
	}); out != notify.SendDropped {
		t.Fatalf("duplicate same-tag done outcome = %v, want SendDropped", out)
	}
	rdFocusedSub.expectNone(t, 150*time.Millisecond)

	// 3. Blur wsFocusedSub and connect a tab WITHOUT any push subscription.
	//    It reports {"t":"focus","focused":true} (no sub), receives inpage_alert,
	//    and does NOT skip Web Push for subscribed devices A or B!
	sendFocusWithSub(t, wsFocusedSub, false, hashA)
	waitSubFocused(t, h, u.ID, hashA, false)

	wsNoSub, _, err := dialEventsWS(t, h, alice, h.cfg.Origin())
	if err != nil {
		t.Fatalf("dial wsNoSub: %v", err)
	}
	defer wsNoSub.Close(websocket.StatusNormalClosure, "")
	rdNoSub := startWSReader(wsNoSub)
	if m := rdNoSub.read(t, 3*time.Second); m.T != "cover" {
		t.Fatalf("first msg on wsNoSub = %+v, want cover", m)
	}

	sendFocusWithSub(t, wsNoSub, true, "")
	// Wait for the server to process focus message using a ping/pong barrier.
	pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := wsNoSub.Write(pctx, websocket.MessageText, []byte(`{"t":"ping"}`)); err != nil {
		pcancel()
		t.Fatalf("write ping on wsNoSub: %v", err)
	}
	pcancel()
	if m := rdNoSub.read(t, 3*time.Second); m.T != "pong" {
		t.Fatalf("ping reply on wsNoSub = %+v, want pong", m)
	}

	// No-sub focused tab must NOT mark any push subscription as focused.
	if h.srv.events.IsSubscriptionFocused(u.ID, hashA) || h.srv.events.IsSubscriptionFocused(u.ID, hashB) {
		t.Fatal("focused tab without push subscription must not suppress push for subscribed devices")
	}

	if out := h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Done: NoSub", TitleZh: "已完成：NoSub", Body: "All good", URL: "/agents?s=s2&pane=p9", Tag: "k-nosub", Kind: "done", Quiet: true,
	}); out != notify.SendSent {
		t.Fatalf("done with no-sub focused tab outcome = %v, want SendSent", out)
	}
	gotNoSub := rdNoSub.read(t, 3*time.Second)
	if gotNoSub.T != "inpage_alert" || gotNoSub.Kind != "done" || gotNoSub.Tag != "k-nosub" || gotNoSub.Seq <= 0 {
		t.Fatalf("wsNoSub got %+v, want inpage_alert kind=done tag=k-nosub", gotNoSub)
	}
	// Both subscribed unfocused devices A and B still received the done Web Push.
	waitCount("/push/A", 3)
	waitCount("/push/B", 6)
	// Blurred wsFocusedSub did NOT receive inpage_alert.
	rdFocusedSub.expectNone(t, 120*time.Millisecond)

	// 4. After focus TTL expires on wsNoSub (45s), it stops receiving inpage_alert.
	clockMu.Lock()
	curNow = curNow.Add(46 * time.Second)
	clockMu.Unlock()
	if out := h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Done: AfterTTL", URL: "/agents?s=s2&pane=p10", Tag: "k-afterttl", Kind: "done", Quiet: true,
	}); out != notify.SendSent {
		t.Fatalf("done after TTL outcome = %v, want SendSent", out)
	}
	waitCount("/push/A", 4)
	waitCount("/push/B", 7)
	rdNoSub.expectNone(t, 150*time.Millisecond)
}

// TestFocusTransitionDoesNotDropBothWSAndPush reproduces the race where a tab
// transitions from unfocused -> focused in the window between BroadcastInPageAlert
// and Web Push subscription dispatch. Because deliver() computes focus once and
// skips Web Push ONLY for subscriptions that actually received WS inpage_alert,
// the done alert is delivered via Web Push instead of being dropped by both
// channels. Conversely, when WS did deliver to a focused tab and the tab blurs
// immediately afterwards, Web Push is still skipped (no duplicate).
func TestFocusTransitionDoesNotDropBothWSAndPush(t *testing.T) {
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
	alice := h.member(admin, "alice-race")
	u, err := h.srv.store.UserByName(context.Background(), "alice-race")
	if err != nil {
		t.Fatalf("lookup alice-race: %v", err)
	}

	n, err := notify.New(context.Background(), h.srv.store, nil, notify.Options{
		ExtraPushHosts: []string{"127.0.0.1"},
		LoginValid:     func(context.Context, string) (bool, error) { return true, nil },
		Transport:      pushSrv.Client().Transport,
	})
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}
	t.Cleanup(n.Stop)

	ctx := context.Background()
	if err := h.srv.store.CreateLoginSession(ctx, "login-race", u.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	epA := pushSrv.URL + "/push/race-A"
	hashA := notify.EndpointHash(epA)
	if _, err := h.srv.store.SavePushSubscription(ctx, makeTestPushSub(t, u.ID, "login-race", epA), 10); err != nil {
		t.Fatal(err)
	}

	wsA, _, err := dialEventsWS(t, h, alice, h.cfg.Origin())
	if err != nil {
		t.Fatalf("dial wsA: %v", err)
	}
	defer wsA.Close(websocket.StatusNormalClosure, "")
	rdA := startWSReader(wsA)
	if m := rdA.read(t, 3*time.Second); m.T != "cover" {
		t.Fatalf("first msg on wsA = %+v, want cover", m)
	}

	// Deterministic scheduling hook: between BroadcastInPageAlert and push
	// dispatch, flip focus state so a separate second check would disagree.
	var hookMu sync.Mutex
	var afterBroadcast func()
	n.SetSkipFocusedSubscription(h.srv.events.IsSubscriptionFocused, h.srv.events.BroadcastAlertDismiss)
	n.SetInPageAlert(func(userID int64, note notify.Note) map[string]struct{} {
		delivered := h.srv.events.BroadcastInPageAlert(userID, note)
		hookMu.Lock()
		fn := afterBroadcast
		afterBroadcast = nil
		hookMu.Unlock()
		if fn != nil {
			fn()
		}
		return delivered
	})
	h.srv.notifier = n

	// Case 1: Unfocused during WS broadcast -> becomes focused right before push loop.
	// WS missed (0 WS messages), so Web Push MUST still deliver (1 push, not 0).
	hookMu.Lock()
	afterBroadcast = func() {
		sendFocusWithSub(t, wsA, true, hashA)
		waitSubFocused(t, h, u.ID, hashA, true)
	}
	hookMu.Unlock()

	if out := h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Done: Race Unfocused->Focused", URL: "/agents?s=s1&pane=p1", Tag: "race-1", Kind: "done", Quiet: true,
	}); out != notify.SendSent {
		t.Fatalf("race-1 outcome = %v, want SendSent", out)
	}
	waitCount("/push/race-A", 1)
	rdA.expectNone(t, 120*time.Millisecond)

	// Case 2: Focused during WS broadcast -> blurs right before push loop.
	// WS delivered (1 WS message), so Web Push MUST still be skipped (still 1 push).
	hookMu.Lock()
	afterBroadcast = func() {
		sendFocusWithSub(t, wsA, false, hashA)
		waitSubFocused(t, h, u.ID, hashA, false)
	}
	hookMu.Unlock()

	if out := h.srv.sendNoteOutcome(ctx, u.ID, notify.Note{
		Title: "Done: Race Focused->Blurred", URL: "/agents?s=s1&pane=p2", Tag: "race-2", Kind: "done", Quiet: true,
	}); out != notify.SendSent {
		t.Fatalf("race-2 outcome = %v, want SendSent", out)
	}
	gotWS := rdA.read(t, 3*time.Second)
	if gotWS.T != "inpage_alert" || gotWS.Tag != "race-2" || gotWS.Kind != "done" {
		t.Fatalf("wsA got %+v, want inpage_alert tag=race-2 kind=done", gotWS)
	}
	time.Sleep(100 * time.Millisecond)
	if got := countOf("/push/race-A"); got != 1 {
		t.Fatalf("push count after WS-delivered done = %d, want 1", got)
	}
}
