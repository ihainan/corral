//go:build linux

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ihainan/corral/internal/notify"
)

func sendFocusState(t *testing.T, ws *websocket.Conn, focused bool) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"t": "focus", "focused": focused})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatalf("write focus message: %v", err)
	}
}

func waitFocusedState(t *testing.T, h *harness, userID int64, want bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h.srv.userHasFocusedPage(userID) == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("userHasFocusedPage(%d) = %v, want %v", userID, h.srv.userHasFocusedPage(userID), want)
}

// TestFocusedClientSuppressesDonePush verifies that when a user has a focused,
// visible Corral page (/api/events/ws focus state within TTL):
//   - "done", "handled", and "session_ended" alerts are suppressed server-side
//     so no device (including Safari/Firefox) receives a push;
//   - suppressed "handled" replacements still broadcast {"t":"alert_dismiss"}
//     over /api/events/ws so open in-page pills clear immediately;
//   - "needs" and "failed" alerts are NEVER suppressed;
//   - blurring, expiring past focusTTL, or disconnecting immediately resumes
//     sending "done" pushes.
func TestFocusedClientSuppressesDonePush(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	u, err := h.srv.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatalf("lookup alice: %v", err)
	}

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	h.srv.events.SetNowForTest(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	})
	h.srv.events.SetFocusTTL(45 * time.Second)

	var sentMu sync.Mutex
	var sent []notify.Note
	notifyTimingMu.Lock()
	origSendHook := sendAlertHook
	sendAlertHook = func(userID int64, note notify.Note) bool {
		if userID != u.ID {
			return false
		}
		sentMu.Lock()
		sent = append(sent, note)
		sentMu.Unlock()
		return true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		sendAlertHook = origSendHook
		notifyTimingMu.Unlock()
	})

	ws, resp, err := dialEventsWS(t, h, alice, h.cfg.Origin())
	if err != nil {
		t.Fatalf("dial /api/events/ws: %v (resp=%v)", err, resp)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", resp.StatusCode)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")
	// Drain initial cover snapshot.
	if m := readPushMsg(t, ws, 3*time.Second); m.T != "cover" {
		t.Fatalf("first message = %+v, want cover", m)
	}

	// 1. Report focused=true: done / handled / session_ended suppressed; needs / failed still sent.
	sendFocusState(t, ws, true)
	waitFocusedState(t, h, u.ID, true)

	if out := h.srv.sendNoteOutcome(context.Background(), u.ID, notify.Note{
		Title: "Done: Build", TitleZh: "已完成：Build", URL: "/agents?s=s1&pane=p1", Tag: "t-done-1", Kind: "done",
	}); out != notify.SendDropped {
		t.Fatalf("focused done outcome = %v, want SendDropped", out)
	}
	if out := h.srv.sendNoteOutcome(context.Background(), u.ID, notify.Note{
		Title: "Handled: A", TitleZh: "已处理：A", URL: "/agents?s=s1&pane=p1", Tag: "t-handled-1", Kind: "handled", Replace: true, Quiet: true,
	}); out != notify.SendDropped {
		t.Fatalf("focused handled outcome = %v, want SendDropped", out)
	}
	if out := h.srv.sendNoteOutcome(context.Background(), u.ID, notify.Note{
		Title: "Session ended: A", TitleZh: "会话已结束：A", URL: "/", Tag: "t-ended-1", Kind: "session_ended", Replace: true, Quiet: true,
	}); out != notify.SendDropped {
		t.Fatalf("focused session_ended outcome = %v, want SendDropped", out)
	}

	// Suppressed replacement pushes must still broadcast alert_dismiss over /api/events/ws.
	var dismissedTags []string
	for len(dismissedTags) < 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, data, rerr := ws.Read(ctx)
		cancel()
		if rerr != nil {
			t.Fatalf("read alert_dismiss: %v", rerr)
		}
		var m struct {
			T   string `json:"t"`
			Tag string `json:"tag"`
		}
		if json.Unmarshal(data, &m) == nil && m.T == "alert_dismiss" {
			dismissedTags = append(dismissedTags, m.Tag)
		}
	}
	if dismissedTags[0] != "t-handled-1" || dismissedTags[1] != "t-ended-1" {
		t.Fatalf("dismissedTags = %v, want [t-handled-1 t-ended-1]", dismissedTags)
	}

	// "needs" and "failed" MUST NOT be suppressed while focused.
	if out := h.srv.sendNoteOutcome(context.Background(), u.ID, notify.Note{
		Title: "Approval needed: A", TitleZh: "需要批准：A", URL: "/agents?s=s1&pane=p1", Tag: "t-needs-1", Kind: "needs",
	}); out != notify.SendSent {
		t.Fatalf("focused needs outcome = %v, want SendSent", out)
	}
	if out := h.srv.sendNoteOutcome(context.Background(), u.ID, notify.Note{
		Title: "Stopped with an error: B", TitleZh: "出错停止：B", URL: "/agents?s=s1&pane=p2", Tag: "t-failed-1", Kind: "failed",
	}); out != notify.SendSent {
		t.Fatalf("focused failed outcome = %v, want SendSent", out)
	}
	sentMu.Lock()
	if len(sent) != 2 || sent[0].Kind != "needs" || sent[1].Kind != "failed" {
		t.Fatalf("sent while focused = %+v, want only [needs, failed]", sent)
	}
	sentMu.Unlock()

	// 2. Blur/hide (focused=false) immediately resumes sending "done" pushes.
	sendFocusState(t, ws, false)
	waitFocusedState(t, h, u.ID, false)

	if out := h.srv.sendNoteOutcome(context.Background(), u.ID, notify.Note{
		Title: "Done: After blur", TitleZh: "已完成：失焦后", URL: "/agents?s=s1&pane=p1", Tag: "t-done-2", Kind: "done",
	}); out != notify.SendSent {
		t.Fatalf("blurred done outcome = %v, want SendSent", out)
	}

	// 3. Re-focus, refresh via ping before TTL, then let TTL expire without ping.
	sendFocusState(t, ws, true)
	waitFocusedState(t, h, u.ID, true)

	clockMu.Lock()
	curNow = curNow.Add(30 * time.Second)
	clockMu.Unlock()
	pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := ws.Write(pctx, websocket.MessageText, []byte(`{"t":"ping"}`)); err != nil {
		pcancel()
		t.Fatalf("write ping: %v", err)
	}
	pcancel()
	if m := readPushMsg(t, ws, 3*time.Second); m.T != "pong" {
		t.Fatalf("ping reply = %+v, want pong", m)
	}
	// Still focused 30s after the ping (60s after initial focus, refreshed to +75s).
	clockMu.Lock()
	curNow = curNow.Add(30 * time.Second)
	clockMu.Unlock()
	if !h.srv.userHasFocusedPage(u.ID) {
		t.Fatal("ping should have refreshed focus TTL")
	}

	// Advance past TTL without another ping (simulating silent network drop).
	clockMu.Lock()
	curNow = curNow.Add(20 * time.Second)
	clockMu.Unlock()
	if h.srv.userHasFocusedPage(u.ID) {
		t.Fatal("focus should have expired after focusTTL without ping")
	}
	if out := h.srv.sendNoteOutcome(context.Background(), u.ID, notify.Note{
		Title: "Done: After TTL", TitleZh: "已完成：过期后", URL: "/agents?s=s1&pane=p1", Tag: "t-done-3", Kind: "done",
	}); out != notify.SendSent {
		t.Fatalf("expired-TTL done outcome = %v, want SendSent", out)
	}

	// 4. Re-focus then close WS -> focus immediately clears and done push resumes.
	sendFocusState(t, ws, true)
	waitFocusedState(t, h, u.ID, true)
	_ = ws.Close(websocket.StatusNormalClosure, "")
	waitFocusedState(t, h, u.ID, false)

	if out := h.srv.sendNoteOutcome(context.Background(), u.ID, notify.Note{
		Title: "Done: After close", TitleZh: "已完成：关闭后", URL: "/agents?s=s1&pane=p1", Tag: "t-done-4", Kind: "done",
	}); out != notify.SendSent {
		t.Fatalf("closed-WS done outcome = %v, want SendSent", out)
	}
}
