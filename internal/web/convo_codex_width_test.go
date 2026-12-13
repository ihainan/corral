package web

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/term"
)

func TestCodexResizeTolerantReplyGate(t *testing.T) {
	wideBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-142x40-exec-long-path-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	narrowBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-40x40-exec-long-path-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	otherBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-40x40-exec-cjk-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}

	_, wideDigest, _ := screenOf(wideBytes)
	_, narrowDigest, _ := screenOf(narrowBytes)
	if wideDigest == narrowDigest {
		t.Fatal("expected wide and narrow digests to differ")
	}

	srv := &Server{}
	sessID := "sess-1"
	pane := "%1"
	const call1 = "call_exec_1"
	srv.codexScreens.remember(semScreenKey(sessID, pane, wideDigest), codexPaneKey(sessID, pane), string(wideBytes), call1)

	// 1. Same Codex prompt resized from 142x40 -> 40x40 with SAME still-pending call_id succeeds.
	wantOpt2 := "Yes, and don't ask again for commands that start with `touch /home/alice/projects/corral-gateway/very-long-service-name/internal/pkg/sub-module/notifications/channels/made-by-codex-narrow-test.txt` (p)"
	target, liveDig, code, msg, ok := srv.replyMenuTargetForPane(sessID, pane, "codex", narrowBytes, wideDigest, []string{"down", "enter"}, wantOpt2, call1, call1)
	if !ok || liveDig != narrowDigest || target != "2. "+wantOpt2 {
		t.Fatalf("resized Codex reply = (target=%q, liveDig=%q, code=%q, msg=%q, ok=%v)", target, liveDig, code, msg, ok)
	}

	// 2. Finding 1: different live call_id (e.g. another workdir, same command) MUST refuse.
	if _, _, code, _, ok := srv.replyMenuTargetForPane(sessID, pane, "codex", narrowBytes, wideDigest, []string{"enter"}, "Yes, proceed (y)", call1, "call_exec_2"); ok || code != "screen_changed" {
		t.Fatalf("different call_id = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}

	// 3. Finding 1: missing/unreadable call_id falls back strictly to exact digest.
	if _, _, code, _, ok := srv.replyMenuTargetForPane(sessID, pane, "codex", narrowBytes, wideDigest, []string{"enter"}, "Yes, proceed (y)", "", ""); ok || code != "screen_changed" {
		t.Fatalf("missing call_id on resize = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}
	if _, _, code, _, ok := srv.replyMenuTargetForPane(sessID, pane, "codex", narrowBytes, wideDigest, []string{"enter"}, "Yes, proceed (y)", call1, ""); ok || code != "screen_changed" {
		t.Fatalf("unreadable live call_id on resize = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}
	if target, _, code, _, ok := srv.replyMenuTargetForPane(sessID, pane, "codex", wideBytes, wideDigest, []string{"enter"}, "Yes, proceed (y)", "", ""); !ok || code != "" || target != "1. Yes, proceed (y)" {
		t.Fatalf("exact digest with no call_id = (target=%q, code=%q, ok=%v), want ok", target, code, ok)
	}

	// 4. Different Codex command at 40x40 must still refuse even with same call_id.
	if _, _, code, _, ok := srv.replyMenuTargetForPane(sessID, pane, "codex", otherBytes, wideDigest, []string{"enter"}, "Yes, proceed (y)", call1, call1); ok || code != "screen_changed" {
		t.Fatalf("different Codex command = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}

	// 5. Cursor moved on resized screen must refuse with screen_changed.
	narrowAt2 := strings.Replace(
		strings.Replace(string(narrowBytes), "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1),
		"  2. Yes, and don't ask again for", "› 2. Yes, and don't ask again for", 1,
	)
	if _, _, code, _, ok := srv.replyMenuTargetForPane(sessID, pane, "codex", []byte(narrowAt2), wideDigest, []string{"enter"}, "Yes, proceed (y)", call1, call1); ok || code != "screen_changed" {
		t.Fatalf("resized Codex with moved cursor = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}

	// 6. Different pane cannot reuse another pane's remembered digest.
	if _, _, code, _, ok := srv.replyMenuTargetForPane(sessID, "%2", "codex", narrowBytes, wideDigest, []string{"enter"}, "Yes, proceed (y)", call1, call1); ok || code != "screen_changed" {
		t.Fatalf("wrong pane = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}

	// 7. Invalidation drops remembered screen immediately when call ends.
	srv.codexScreens.invalidateCall(codexPaneKey(sessID, pane), call1)
	if _, _, code, _, ok := srv.replyMenuTargetForPane(sessID, pane, "codex", narrowBytes, wideDigest, []string{"enter"}, "Yes, proceed (y)", call1, call1); ok || code != "screen_changed" {
		t.Fatalf("invalidated call_id = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}

	// 8. Remembering a new call_id on the same pane automatically evicts the previous call_id.
	srv.codexScreens.remember(semScreenKey(sessID, pane, wideDigest), codexPaneKey(sessID, pane), string(wideBytes), "call_old")
	srv.codexScreens.remember(semScreenKey(sessID, pane, narrowDigest), codexPaneKey(sessID, pane), string(narrowBytes), "call_new")
	if srv.codexScreens.matchesResize(semScreenKey(sessID, pane, wideDigest), string(narrowBytes), "call_old", "call_old") {
		t.Fatal("remembering a new call_id on the same pane must drop prior call_id entries")
	}

	// 9. Remembering with empty call_id is a no-op (never enables tolerant matching).
	var emptyCallStore codexScreenStore
	emptyCallStore.remember("k-empty", "p-empty", string(wideBytes), "")
	if emptyCallStore.matchesResize("k-empty", string(narrowBytes), "", "") {
		t.Fatal("empty call_id must never be remembered or matched")
	}

	// 10. Expired entry must refuse.
	var exp codexScreenStore
	t0 := time.Now()
	exp.rememberAt("k", "p", string(wideBytes), call1, t0)
	if exp.matchesResizeAt("k", string(narrowBytes), call1, call1, t0.Add(codexScreenTTL+time.Second)) {
		t.Fatal("expired codexScreenStore entry must not match")
	}

	// 11. Concurrent stress test under -race.
	var store codexScreenStore
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			for j := 0; j < 60; j++ {
				pk := fmt.Sprintf("pane%d", i)
				cid := fmt.Sprintf("call-%d", j%3)
				key := fmt.Sprintf("%s:%d", pk, j)
				store.remember(key, pk, string(wideBytes), cid)
				store.matchesResize(key, string(narrowBytes), cid, cid)
				if j%5 == 0 {
					store.invalidateCall(pk, cid)
				}
			}
		})
	}
	wg.Wait()
}

func TestCodexTwoTabDedupUnit(t *testing.T) {
	wideBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-142x40-exec-short-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	narrowBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-40x40-exec-short-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_, digA, _ := screenOf(wideBytes)
	_, digB, _ := screenOf(narrowBytes)
	state := codexDedupStateHash(string(narrowBytes), []string{"enter"}, "")

	// Tab A submits pre-resize digA, accepted on live digB for call_1.
	pr := &paneReply{}
	pr.record(digA, digB, "call_1", state, time.Now())

	// Tab B submits digB (same call_1, or even without call_1) -> must repeat.
	if !pr.repeats(digB, "call_1", state) {
		t.Fatal("Tab B with live digest digB and call_1 must be flagged as repeat")
	}
	if !pr.repeats(digB, "", state) {
		t.Fatal("Tab B with live digest digB (no call_id) must be flagged as repeat")
	}
	// Tab C submits a third resized digest digC for same call_1 -> must repeat via (call_1, state).
	if !pr.repeats("cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", "call_1", state) {
		t.Fatal("Tab C with third digest for same call_1 must be flagged as repeat")
	}
	// A brand new call_2 with the same screen text is NOT a repeat.
	if pr.repeats(digB, "call_2", state) {
		t.Fatal("new call_2 must not be blocked by call_1 dedup")
	}

	// Multi-step Codex request_user_input: arrow nav -> text submit -> question 2/2.
	q1 := "Questions 1/2\nPick one?\n› 1. Alpha\n  2. Beta\n  tab to add notes | enter to submit answer"
	q2 := "Questions 2/2\nPick two?\n› 1. Gamma\n  2. Delta\n  tab to add notes | enter to submit answer"
	navState := codexDedupStateHash(q1, []string{"down"}, "")
	sub1State := codexDedupStateHash(q1, nil, "my note")
	sub2State := codexDedupStateHash(q2, nil, "other note")
	prQ := &paneReply{}
	prQ.record("d-nav", "d-nav", "call_q", navState, time.Now())
	if prQ.repeats("d-after-down", "call_q", sub1State) {
		t.Fatal("text submit after arrow nav on Questions 1/2 must not be blocked")
	}
	prQ.record("d-after-down", "d-after-down", "call_q", sub1State, time.Now())
	if !prQ.repeats("d-other-tab", "call_q", sub1State) {
		t.Fatal("second tab submitting Questions 1/2 for same call_q must be blocked")
	}
	if prQ.repeats("d-q2", "call_q", sub2State) {
		t.Fatal("advancing to Questions 2/2 for same call_q must not be blocked")
	}
}

func TestCodexHerdrCallIDBindingAndTwoTabDedup(t *testing.T) {
	wideBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-142x40-exec-short-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	narrowBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-40x40-exec-short-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}

	call1 := `{"timestamp":"2026-12-13T01:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_wd1","arguments":"{\"cmd\":\"touch out.txt\",\"workdir\":\"/home/alice/cxsweep1/work\"}"}}`
	out1 := `{"timestamp":"2026-12-13T01:00:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wd1","output":"canceled"}}`
	call2 := `{"timestamp":"2026-12-13T01:00:10Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_wd2","arguments":"{\"cmd\":\"touch out.txt\",\"workdir\":\"/home/alice/cxsweep0/work\"}"}}`

	var logMu sync.Mutex
	var logData []byte
	logOK := true
	codexInstanceLogMu.Lock()
	prevHook := codexInstanceLogHook
	codexInstanceLogHook = func(_ context.Context, _ *term.Session, _, _ string) ([]byte, bool) {
		logMu.Lock()
		defer logMu.Unlock()
		if !logOK {
			return nil, false
		}
		return append([]byte(nil), logData...), true
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = prevHook
		codexInstanceLogMu.Unlock()
	})

	setLog := func(data string, ok bool) {
		logMu.Lock()
		defer logMu.Unlock()
		logData = []byte(data)
		logOK = ok
	}

	// Subtest 1 (Finding 1): Old card from 142-col call_wd1 (workdir cxsweep1)
	// MUST NOT approve new 40-col call_wd2 (workdir cxsweep0) even though both
	// run `touch out.txt`.
	t.Run("finding1_different_workdir_call_refused", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked"}}
		hd.setScreen(string(wideBytes))
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog(call1+"\n", true)
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "wide screen")
		digWide, _ := r.json()["digest"].(string)
		inst1, _ := r.json()["instance_id"].(string)
		if inst1 != "call_wd1" {
			t.Fatalf("wide screen instance_id = %q, want call_wd1", inst1)
		}

		// Cancel call_wd1 and start call_wd2 in another workdir at 40 cols.
		setLog(call1+"\n"+out1+"\n"+call2+"\n", true)
		hd.setScreen(string(narrowBytes))

		// Old card submits digWide + call_wd1 -> MUST be refused, 0 keys sent!
		rOld := admin.do("POST", base+"reply", map[string]any{
			"digest":      digWide,
			"instance_id": inst1,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rOld, 409, "stale card from previous workdir must be refused")
		if got := len(hd.typed()); got != 0 {
			t.Fatalf("stale workdir approval sent %d keys (%v), want 0", got, hd.typed())
		}
	})

	// Subtest 2 (Finding 1 unreadable log): Without readable rollout log,
	// server falls back strictly to exact digest (no resize tolerance).
	t.Run("finding1_unreadable_log_strict_digest_only", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked"}}
		hd.setScreen(string(wideBytes))
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog("", false)
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "wide screen unreadable log")
		digWide, _ := r.json()["digest"].(string)
		if inst, _ := r.json()["instance_id"].(string); inst != "" {
			t.Fatalf("unreadable log should not return instance_id, got %q", inst)
		}

		// Resize pane to 40 cols -> must be refused with screen_changed.
		hd.setScreen(string(narrowBytes))
		rResized := admin.do("POST", base+"reply", map[string]any{
			"digest": digWide,
			"keys":   []string{"enter"},
			"choice": "Yes, proceed (y)",
		})
		mustStatus(t, rResized, 409, "unreadable log resize must fail closed")
		if code, _ := rResized.json()["error"].(string); code != "screen_changed" {
			t.Fatalf("error code = %q, want screen_changed", code)
		}
		if len(hd.typed()) != 0 {
			t.Fatalf("sent %d keys on unreadable-log resize, want 0", len(hd.typed()))
		}

		// Same exact screen (no resize) succeeds via strict digest.
		hd.setScreen(string(wideBytes))
		rExact := admin.do("POST", base+"reply", map[string]any{
			"digest": digWide,
			"keys":   []string{"enter"},
			"choice": "Yes, proceed (y)",
		})
		mustStatus(t, rExact, 200, "unreadable log exact digest succeeds")
		if len(hd.typed()) != 1 {
			t.Fatalf("sent %d keys on exact digest, want 1", len(hd.typed()))
		}
	})

	// Subtest 3 (Finding 5): Two tabs hold pre-resize digA and post-resize digB
	// for the SAME still-pending call_wd1. Tab A submits digA (accepted across
	// resize -> 1 Enter sent); Tab B submits digB right after while pane still
	// shows digB -> refused with 409 already_answered (NO second Enter).
	t.Run("finding5_two_tabs_dedup_across_resize", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked"}}
		hd.setScreen(string(wideBytes))
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog(call1+"\n", true)
		// Tab A loads screen at 142 cols.
		rA := admin.do("GET", base+"screen", nil)
		mustStatus(t, rA, 200, "tab A screen")
		digA, _ := rA.json()["digest"].(string)
		instA, _ := rA.json()["instance_id"].(string)

		// Pane resizes to 40 cols; Tab B loads screen at 40 cols.
		hd.setScreen(string(narrowBytes))
		rB := admin.do("GET", base+"screen", nil)
		mustStatus(t, rB, 200, "tab B screen")
		digB, _ := rB.json()["digest"].(string)
		instB, _ := rB.json()["instance_id"].(string)
		if digA == digB || instA != "call_wd1" || instB != "call_wd1" {
			t.Fatalf("setup mismatch: digA==digB:%v instA=%q instB=%q", digA == digB, instA, instB)
		}

		// Tab A submits pre-resize digA while live screen is digB -> accepted (same call_wd1).
		rSubA := admin.do("POST", base+"reply", map[string]any{
			"digest":      digA,
			"instance_id": instA,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rSubA, 200, "tab A resized submit succeeds")
		if len(hd.typed()) != 1 {
			t.Fatalf("after tab A, sent = %d, want 1", len(hd.typed()))
		}

		// Tab B submits live digB while Codex hasn't redrawn yet -> MUST be refused with already_answered!
		rSubB := admin.do("POST", base+"reply", map[string]any{
			"digest":      digB,
			"instance_id": instB,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rSubB, 409, "tab B duplicate submit must be refused")
		if code, _ := rSubB.json()["error"].(string); code != "already_answered" {
			t.Fatalf("tab B error = %q, want already_answered", code)
		}
		if len(hd.typed()) != 1 {
			t.Fatalf("after tab B refusal, sent = %d, want still 1", len(hd.typed()))
		}
	})
}
