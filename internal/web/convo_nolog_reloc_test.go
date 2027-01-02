package web

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
)

func TestClaudeNoLogSkipsLocateTTLAndRelocatesOnSend(t *testing.T) {
	t.Run("relocates_immediately_after_send_within_1s_window", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		srv, home, _ := startCountingCorraldSSH(t)
		agents := spawnE2EFakeAgents(t, home)

		// Fresh Claude Code session: sessions/<pid>.json exists with a real UUID,
		// but the first .jsonl log file has not been written yet.
		if err := os.Remove(agents.claudeLog); err != nil {
			t.Fatalf("remove initial claude log: %v", err)
		}

		_, sessID := createAndPinHost(t, admin, srv, "claude-nolog-send")
		uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
		sess, err := h.srv.terms.Get(uid, sessID)
		if err != nil {
			t.Fatalf("session not found: %v", err)
		}
		sess.SetPersistence(store.PersistHerdr)
		h.srv.herdrSocks.set(sessID, agents.herdrSock)

		var clockMu sync.Mutex
		cur := time.Now()
		h.srv.setLocateClock(func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return cur
		})

		// 1. Initial GET locates Claude PID with real session UUID but no log -> reason=no_log.
		r0 := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%s", sessID, agents.claudePane), nil)
		mustStatus(t, r0, http.StatusOK, "initial no-log conversation read")
		j0 := r0.json()
		if j0["reason"] != convoNoLog {
			t.Fatalf("expected initial reason=%q, got %+v", convoNoLog, j0)
		}
		bind0, _ := j0["bind"].(map[string]any)
		if bind0 == nil || bind0["session"] != agents.claudeSID || bind0["session"] == convoNoSession {
			t.Fatalf("expected real claude session UUID in bind, got %+v", bind0)
		}

		// 2. First message lands on disk and apiConversationPress defer marks relocAfter
		//    via convoRelocIfNoLog even inside the 1s shared-scan window and 10s locateTTL.
		firstReply := "claude-first-message-visible-without-10s-ttl"
		firstBody := strings.Join([]string{
			`{"type":"user","uuid":"u-nl-1","timestamp":"2026-12-22T09:00:00Z","message":{"role":"user","content":"hello"}}`,
			fmt.Sprintf(`{"type":"assistant","uuid":"a-nl-1","timestamp":"2026-12-22T09:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`, firstReply),
			"",
		}, "\n")
		if err := os.WriteFile(agents.claudeLog, []byte(firstBody), 0o600); err != nil {
			t.Fatalf("write claude first log: %v", err)
		}

		clockMu.Lock()
		cur = cur.Add(10 * time.Millisecond)
		clockMu.Unlock()
		h.srv.convoRelocIfNoLog(sess, agents.claudePane)

		st := h.srv.convos.peek(convoStateKey(sess, agents.claudePane))
		if st == nil || st.relocAfter.Load() == 0 {
			t.Fatalf("expected convoRelocIfNoLog to set relocAfter on no_log pane")
		}

		// 3. Immediate GET (still well inside 1s shared scan and 10s locateTTL) reads the first entry.
		r1 := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%s", sessID, agents.claudePane), nil)
		mustStatus(t, r1, http.StatusOK, "post-send conversation read")
		if !strings.Contains(string(r1.Body), firstReply) {
			t.Fatalf("post-send conversation read did not relocate to new claude log: %s", r1.Body)
		}

		// 4. Once bound to a log file, subsequent convoRelocIfNoLog calls must be no-ops.
		h.srv.convoRelocIfNoLog(sess, agents.claudePane)
		if st.relocAfter.Load() != 0 {
			t.Fatalf("expected convoRelocIfNoLog to stay 0 once log is bound, got %d", st.relocAfter.Load())
		}
	})

	t.Run("skips_10s_locate_ttl_with_1s_shared_scan_guard", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		srv, home, _ := startCountingCorraldSSH(t)
		agents := spawnE2EFakeAgents(t, home)

		if err := os.Remove(agents.claudeLog); err != nil {
			t.Fatalf("remove initial claude log: %v", err)
		}

		_, sessID := createAndPinHost(t, admin, srv, "claude-nolog-fresh")
		uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
		sess, err := h.srv.terms.Get(uid, sessID)
		if err != nil {
			t.Fatalf("session not found: %v", err)
		}
		sess.SetPersistence(store.PersistHerdr)
		h.srv.herdrSocks.set(sessID, agents.herdrSock)

		var clockMu sync.Mutex
		cur := time.Now()
		h.srv.setLocateClock(func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return cur
		})

		// 1. Initial GET binds Claude PID with reason=no_log.
		r0 := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%s", sessID, agents.claudePane), nil)
		mustStatus(t, r0, http.StatusOK, "initial no-log read")
		if r0.json()["reason"] != convoNoLog {
			t.Fatalf("expected reason=%q, got %s", convoNoLog, r0.Body)
		}

		// Write first log to disk without any push or relocAfter mark.
		firstReply := "claude-fresh-bypassed-10s-ttl"
		firstBody := strings.Join([]string{
			`{"type":"user","uuid":"u-nl-2","timestamp":"2026-12-22T09:05:00Z","message":{"role":"user","content":"ping"}}`,
			fmt.Sprintf(`{"type":"assistant","uuid":"a-nl-2","timestamp":"2026-12-22T09:05:01Z","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`, firstReply),
			"",
		}, "\n")
		if err := os.WriteFile(agents.claudeLog, []byte(firstBody), 0o600); err != nil {
			t.Fatalf("write claude log: %v", err)
		}

		// 2. Within 1s shared-scan window (200ms later), no new SSH scan starts (anti-storm guard).
		clockMu.Lock()
		cur = cur.Add(200 * time.Millisecond)
		clockMu.Unlock()
		r1 := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%s", sessID, agents.claudePane), nil)
		mustStatus(t, r1, http.StatusOK, "read within 1s shared window")
		if r1.json()["reason"] != convoNoLog {
			t.Fatalf("expected 1s shared scan cache to coalesce rapid poll, got %s", r1.Body)
		}

		// 3. Past 1s shared window (1.5s total) but still far below 10s convoLocateTTL:
		//    fresh=true bypasses 10s TTL and locates the new log immediately.
		clockMu.Lock()
		cur = cur.Add(1300 * time.Millisecond)
		clockMu.Unlock()
		r2 := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%s", sessID, agents.claudePane), nil)
		mustStatus(t, r2, http.StatusOK, "read past 1s window within 10s TTL")
		if !strings.Contains(string(r2.Body), firstReply) {
			t.Fatalf("expected fresh no_log claude pane to bypass 10s locateTTL and read log, got %s", r2.Body)
		}
	})
}

func TestHerdrClosePaneAndSeenPushAgentsHint(t *testing.T) {
	v1Dir, _ := buildTestCorraldDist(t)
	h, _, admin, uid, hostID, rd := setupCoveredAgentsEventsWS(t, v1Dir, "close-seen-push-box", nil)

	rSess := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	if rSess.Status != http.StatusOK && rSess.Status != http.StatusCreated {
		t.Fatalf("open session for herdr actions: status %d, want 200 or 201: %s", rSess.Status, rSess.Body)
	}
	sessID := rSess.json()["id"].(string)
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}

	hd := newFakeHerdr(t)
	sess.SetPersistence(store.PersistHerdr)
	h.srv.herdrSocks.set(sessID, hd.path)

	var poked atomic.Bool
	h.srv.herdrSocks.setServer(sessID, "srv-close-seen", uid,
		func() (*herdr.Snapshot, time.Time) { return nil, time.Time{} },
		func() { poked.Store(true) },
	)

	// 1. close_pane success pokes watcher and pushes {"t":"agents","host":hostID}.
	rClose := admin.do("POST", fmt.Sprintf("/api/sessions/%s/herdr", sessID), map[string]any{
		"action": "close_pane",
		"target": "w1:p1",
	})
	mustStatus(t, rClose, http.StatusOK, "herdr close_pane")
	if !poked.Load() {
		t.Fatalf("expected close_pane to poke herdr watcher")
	}
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)

	// Wait past the 25ms coalesce window before testing live-session seen push.
	time.Sleep(60 * time.Millisecond)

	// 2. Live-session seen success pushes {"t":"agents","host":hostID} even when
	//    seenRounds has no watcher poke/last summary attached.
	const liveSID = "33333333-3333-4333-8333-333333333333"
	rs := newSeenRounds(nil, nil)
	sum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{{
				PaneID:  "w1:p2",
				Agent:   "claude",
				Status:  herdr.StatusDone,
				Session: liveSID,
			}},
		}},
	}
	rs.number(&sum, false)
	h.srv.herdrSocks.setRounds(sessID, rs)

	rSeen := admin.do("POST", fmt.Sprintf("/api/sessions/%s/herdr/panes/w1:p2/seen", sessID), map[string]any{
		"round":   1,
		"session": liveSID,
	})
	mustStatus(t, rSeen, http.StatusOK, "herdr live seen")
	if seen, _ := rSeen.json()["seen"].(bool); !seen {
		t.Fatalf("expected seen=true, got %s", rSeen.Body)
	}
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
}
