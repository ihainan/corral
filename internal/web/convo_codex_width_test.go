package web

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
	"golang.org/x/crypto/ssh"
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
	pr.record(digA, digB, "sid-1", "call_1", state, time.Now())

	// Tab B submits digB (same call_1, or even without call_1) -> must repeat.
	if !pr.repeats(digB, "sid-1", "call_1", state) {
		t.Fatal("Tab B with live digest digB and call_1 must be flagged as repeat")
	}
	if !pr.repeats(digB, "sid-1", "", state) {
		t.Fatal("Tab B with live digest digB (no call_id) must be flagged as repeat")
	}
	// Tab C submits a third resized digest digC for same call_1 -> must repeat via (call_1, state).
	if !pr.repeats("cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", "sid-1", "call_1", state) {
		t.Fatal("Tab C with third digest for same call_1 must be flagged as repeat")
	}
	// A brand new call_2 with the same screen text is NOT a repeat.
	if pr.repeats(digB, "sid-1", "call_2", state) {
		t.Fatal("new call_2 must not be blocked by call_1 dedup")
	}
	// A different agent_session on the same pane is NOT a repeat even with same digest/call_1/state.
	if pr.repeats(digB, "sid-2", "call_1", state) {
		t.Fatal("distinct agent_session sid-2 must not be blocked by sid-1 dedup")
	}

	// Multi-step Codex request_user_input: arrow nav -> text submit -> question 2/2.
	q1 := "Questions 1/2\nPick one?\n› 1. Alpha\n  2. Beta\n  tab to add notes | enter to submit answer"
	q2 := "Questions 2/2\nPick two?\n› 1. Gamma\n  2. Delta\n  tab to add notes | enter to submit answer"
	navState := codexDedupStateHash(q1, []string{"down"}, "")
	sub1State := codexDedupStateHash(q1, nil, "my note")
	sub2State := codexDedupStateHash(q2, nil, "other note")
	prQ := &paneReply{}
	prQ.record("d-nav", "d-nav", "sid-q", "call_q", navState, time.Now())
	if prQ.repeats("d-after-down", "sid-q", "call_q", sub1State) {
		t.Fatal("text submit after arrow nav on Questions 1/2 must not be blocked")
	}
	prQ.record("d-after-down", "d-after-down", "sid-q", "call_q", sub1State, time.Now())
	if !prQ.repeats("d-other-tab", "sid-q", "call_q", sub1State) {
		t.Fatal("second tab submitting Questions 1/2 for same call_q must be blocked")
	}
	if prQ.repeats("d-q2", "sid-q", "call_q", sub2State) {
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
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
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
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
		hd.setScreen(string(wideBytes))
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog("", false)
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "wide screen unreadable log")
		digWide, _ := r.json()["digest"].(string)
		if inst, _ := r.json()["instance_id"].(string); inst != "" {
			t.Fatalf("unreadable log should not return instance_id, got %q", inst)
		}

		// Resize pane to 40 cols -> must fail closed to approval_terminal_only with 0 keys.
		hd.setScreen(string(narrowBytes))
		rResized := admin.do("POST", base+"reply", map[string]any{
			"digest": digWide,
			"keys":   []string{"enter"},
			"choice": "Yes, proceed (y)",
		})
		mustStatus(t, rResized, 409, "unreadable log resize must fail closed")
		if code, _ := rResized.json()["error"].(string); code != errCodeApprovalTerminalOnly {
			t.Fatalf("error code = %q, want %s", code, errCodeApprovalTerminalOnly)
		}
		if len(hd.typed()) != 0 {
			t.Fatalf("sent %d keys on unreadable-log resize, want 0", len(hd.typed()))
		}

		// Same exact screen with unreadable log ALSO fails closed under Phase 6 V2.
		hd.setScreen(string(wideBytes))
		rExact := admin.do("POST", base+"reply", map[string]any{
			"digest": digWide,
			"keys":   []string{"enter"},
			"choice": "Yes, proceed (y)",
		})
		mustStatus(t, rExact, 409, "unreadable log exact digest fails closed in Phase 6 V2")
		if code, _ := rExact.json()["error"].(string); code != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
			t.Fatalf("unreadable log exact digest = (%q, sent=%d), want %s and 0 keys", code, len(hd.typed()), errCodeApprovalTerminalOnly)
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
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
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

func TestCodexReview3Bindings(t *testing.T) {
	wideBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-142x40-exec-short-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	narrowBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-40x40-exec-short-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}

	callA := `{"timestamp":"2026-12-13T01:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_A","arguments":"{\"cmd\":\"touch out.txt\",\"workdir\":\"/home/alice/cxsweep1/work\"}"}}`
	outA := `{"timestamp":"2026-12-13T01:00:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_A","output":"canceled"}}`
	callB := `{"timestamp":"2026-12-13T01:00:10Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_B","arguments":"{\"cmd\":\"touch out.txt\",\"workdir\":\"/home/alice/cxsweep0/work\"}"}}`
	callBDiffCmd := `{"timestamp":"2026-12-13T01:00:10Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_B_diff","arguments":"{\"cmd\":\"rm -rf out.txt\",\"workdir\":\"/home/alice/cxsweep0/work\"}"}}`
	callC := `{"timestamp":"2026-12-13T01:00:12Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_C","arguments":"{\"cmd\":\"echo still-pending\",\"workdir\":\"/home/alice/cxsweep0/work\"}"}}`
	turnAborted := `{"timestamp":"2026-12-13T01:00:08Z","type":"event_msg","payload":{"type":"turn_aborted"}}`

	var logMu sync.Mutex
	var logHookFn func() ([]byte, bool)
	codexInstanceLogMu.Lock()
	prevHook := codexInstanceLogHook
	codexInstanceLogHook = func(_ context.Context, _ *term.Session, _, _ string) ([]byte, bool) {
		logMu.Lock()
		fn := logHookFn
		logMu.Unlock()
		if fn == nil {
			return nil, false
		}
		return fn()
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = prevHook
		codexInstanceLogMu.Unlock()
	})

	setLogFn := func(fn func() ([]byte, bool)) {
		logMu.Lock()
		defer logMu.Unlock()
		logHookFn = fn
	}
	setLog := func(data string, ok bool) {
		setLogFn(func() ([]byte, bool) {
			if !ok {
				return nil, false
			}
			return []byte(data), true
		})
	}

	// Finding 1a: under Phase 6 V2, a single pending call binds by call_id and
	// surfaces its authoritative log_command ("rm -rf out.txt") instead of relying
	// on v1 screen-wrap text matching; when 2 concurrent calls are pending, V2
	// degrades fail-closed (no instance_id, 409 approval_terminal_only, 0 keys).
	t.Run("finding1_mismatched_command_attaches_no_id", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
		hd.setScreen(string(wideBytes))
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog(callBDiffCmd+"\n", true)
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "screen read with unique pending log command")
		if inst, _ := r.json()["instance_id"].(string); inst != "call_B_diff" {
			t.Fatalf("screen read instance_id = %q, want call_B_diff", inst)
		}
		if cmd, _ := r.json()["log_command"].(string); cmd != "rm -rf out.txt" {
			t.Fatalf("screen read log_command = %q, want authoritative \"rm -rf out.txt\"", cmd)
		}

		// With 2 concurrent pending calls (callA + callBDiffCmd), V2 fails closed.
		setLog(callA+"\n"+callBDiffCmd+"\n", true)
		rAmb := admin.do("GET", base+"screen", nil)
		mustStatus(t, rAmb, 200, "screen read with 2 concurrent pending calls")
		if inst, _ := rAmb.json()["instance_id"].(string); inst != "" {
			t.Fatalf("ambiguous pending calls attached instance_id %q, want empty", inst)
		}
		digA, _ := rAmb.json()["digest"].(string)

		hd.setScreen(string(narrowBytes))
		rRep := admin.do("POST", base+"reply", map[string]any{
			"digest": digA,
			"keys":   []string{"enter"},
			"choice": "Yes, proceed (y)",
		})
		mustStatus(t, rRep, 409, "ambiguous reply without bound id must fail closed")
		if got := len(hd.typed()); got != 0 {
			t.Fatalf("sent %d keys, want 0", got)
		}
	})

	// Finding 1b (reviewer's exact race sequence): herdr captures call_A at 142
	// cols, then log read sees call_B in another workdir as pane switches to
	// 40-col B. Gateway must NOT pair A's screenshot with B's instance_id.
	t.Run("finding1_screen_switches_before_log_read_attaches_no_id", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
		hd.setScreen(string(wideBytes))
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLogFn(func() ([]byte, bool) {
			// By the time log sees call_B, the terminal pane has transitioned to 40-col B.
			hd.setScreen(string(narrowBytes))
			return []byte(callA + "\n" + outA + "\n" + callB + "\n"), true
		})

		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "racing screen read")
		digA, _ := r.json()["digest"].(string)
		inst, _ := r.json()["instance_id"].(string)
		if inst != "" {
			t.Fatalf("racing screen read bound old screen A to new call %q, want empty instance_id", inst)
		}

		// Clicking Yes, proceed on the old card must be refused and send 0 keys to B.
		rOld := admin.do("POST", base+"reply", map[string]any{
			"digest":      digA,
			"instance_id": inst,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rOld, 409, "old card must not approve call_B")
		if got := len(hd.typed()); got != 0 {
			t.Fatalf("sent %d keys to call_B, want 0", got)
		}
	})

	// Finding 2 (reviewer's exact sequence): load call_A cleanly, submit
	// Yes, proceed; after initial log verification passes and BEFORE the final
	// screen re-read, replace call_A with call_B (same command in another
	// workdir — tested at both same width and 40 cols). Must refuse with 409
	// instance_changed and send 0 keys.
	for _, tc := range []struct {
		name        string
		finalScreen string
	}{
		{name: "same_width", finalScreen: string(wideBytes)},
		{name: "narrow_40", finalScreen: string(narrowBytes)},
	} {
		t.Run("finding2_final_reread_rechecks_call_id_"+tc.name, func(t *testing.T) {
			h := newHarness(t)
			admin := h.admin()
			hd := newFakeHerdr(t)
			hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
			hd.setScreen(string(wideBytes))
			base, _ := herdrReplyEnv(t, h, admin, hd)

			setLog(callA+"\n", true)
			r := admin.do("GET", base+"screen", nil)
			mustStatus(t, r, 200, "load call_A card")
			digA, _ := r.json()["digest"].(string)
			instA, _ := r.json()["instance_id"].(string)
			if instA != "call_A" {
				t.Fatalf("instance_id = %q, want call_A", instA)
			}

			var logReads int
			setLogFn(func() ([]byte, bool) {
				logReads++
				if logReads == 1 {
					// Initial verification inside POST /reply sees call_A still pending,
					// then immediately swaps screen to B before the final re-read.
					hd.setScreen(tc.finalScreen)
					return []byte(callA + "\n"), true
				}
				// Final re-read right before pressing Enter sees call_A replaced by call_B.
				return []byte(callA + "\n" + outA + "\n" + callB + "\n"), true
			})

			rRep := admin.do("POST", base+"reply", map[string]any{
				"digest":      digA,
				"instance_id": instA,
				"keys":        []string{"enter"},
				"choice":      "Yes, proceed (y)",
			})
			mustStatus(t, rRep, 409, "swapped call before final re-read must refuse")
			if code, _ := rRep.json()["error"].(string); code != "instance_changed" && code != "already_answered" {
				t.Fatalf("error code = %q, want instance_changed|already_answered (body=%v)", code, rRep.json())
			}
			if got := len(hd.typed()); got != 0 {
				t.Fatalf("sent %d keys to call_B, want 0", got)
			}
		})
	}

	// Finding 3 (reviewer's exact sequence): load call_A, then log has
	// turn_aborted + pending call_B (same command, same screen bytes as A) +
	// pending call_C. VerifyCodexCallPending returns InstanceAmbiguous on a
	// readable log; reply carrying instance_id MUST refuse (never fall back to
	// exact digest matching).
	t.Run("finding3_readable_log_ambiguous_refused", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
		hd.setScreen(string(wideBytes))
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog(callA+"\n", true)
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "load call_A")
		digA, _ := r.json()["digest"].(string)
		instA, _ := r.json()["instance_id"].(string)
		if instA != "call_A" {
			t.Fatalf("instance_id = %q, want call_A", instA)
		}

		// Readable log now has turn_aborted + call_B + call_C (ambiguous), while
		// screen bytes stay identical to A.
		setLog(callA+"\n"+turnAborted+"\n"+callB+"\n"+callC+"\n", true)
		rAmb := admin.do("POST", base+"reply", map[string]any{
			"digest":      digA,
			"instance_id": instA,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rAmb, 409, "ambiguous readable log with instance_id must refuse")
		if got := len(hd.typed()); got != 0 {
			t.Fatalf("ambiguous log reply sent %d keys, want 0", got)
		}

		// Readable log with InstanceNotFound (turn_aborted, no pending calls)
		// must also refuse when reply carried instance_id.
		setLog(callA+"\n"+turnAborted+"\n", true)
		rNF := admin.do("POST", base+"reply", map[string]any{
			"digest":      digA,
			"instance_id": instA,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rNF, 409, "not_found readable log with instance_id must refuse")
		if got := len(hd.typed()); got != 0 {
			t.Fatalf("not_found log reply sent %d keys, want 0", got)
		}
	})
}

func TestCodexReview4FinalUnreadableLog(t *testing.T) {
	wideBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-142x40-exec-short-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	narrowBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-40x40-exec-short-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	wideMoved := strings.Replace(
		strings.Replace(string(wideBytes), "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1),
		"  2. Yes, and don't ask again",
		"› 2. Yes, and don't ask again",
		1,
	)
	narrowMoved := strings.Replace(
		strings.Replace(string(narrowBytes), "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1),
		"  2. Yes, and don't ask again",
		"› 2. Yes, and don't ask again",
		1,
	)
	const opt2Choice = "Yes, and don't ask again for commands that start with `touch out.txt` (p)"
	callA := `{"timestamp":"2026-12-13T01:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_A","arguments":"{\"cmd\":\"touch out.txt\",\"workdir\":\"/home/alice/cxsweep1/work\"}"}}`

	var logMu sync.Mutex
	var logHookFn func() ([]byte, bool)
	codexInstanceLogMu.Lock()
	prevHook := codexInstanceLogHook
	codexInstanceLogHook = func(_ context.Context, _ *term.Session, _, _ string) ([]byte, bool) {
		logMu.Lock()
		fn := logHookFn
		logMu.Unlock()
		if fn == nil {
			return nil, false
		}
		return fn()
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = prevHook
		codexInstanceLogMu.Unlock()
	})
	setLogFn := func(fn func() ([]byte, bool)) {
		logMu.Lock()
		defer logMu.Unlock()
		logHookFn = fn
	}
	setLog := func(data string, ok bool) {
		setLogFn(func() ([]byte, bool) {
			if !ok {
				return nil, false
			}
			return []byte(data), true
		})
	}

	// Reviewer's exact sequence: load A while log is readable (gets call_A),
	// then make log temporarily unreadable while screen A and its digest stay
	// unchanged, and press Enter. Must succeed (exact digest fallback), NOT 409.
	t.Run("unreadable_both_checks_same_digest_allowed", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
		hd.setScreen(string(wideBytes))
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog(callA+"\n", true)
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "load call_A")
		digA, _ := r.json()["digest"].(string)
		instA, _ := r.json()["instance_id"].(string)
		if instA != "call_A" {
			t.Fatalf("instance_id = %q, want call_A", instA)
		}

		// Log becomes temporarily unreadable; Phase 6 V2 fails closed (409 approval_terminal_only, 0 keys).
		setLog("", false)
		rRep := admin.do("POST", base+"reply", map[string]any{
			"digest":      digA,
			"instance_id": instA,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rRep, 409, "unreadable log must fail closed in Phase 6 V2")
		if code, _ := rRep.json()["error"].(string); code != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
			t.Fatalf("unreadable log reply = (%q, sent=%d), want %s and 0 keys", code, len(hd.typed()), errCodeApprovalTerminalOnly)
		}
	})

	// Initial check reads call_A cleanly, then log becomes unreadable before the
	// final check while screen bytes remain identical: must succeed.
	t.Run("unreadable_final_check_same_digest_allowed", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
		hd.setScreen(string(wideBytes))
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog(callA+"\n", true)
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "load call_A")
		digA, _ := r.json()["digest"].(string)
		instA, _ := r.json()["instance_id"].(string)

		var reads int
		setLogFn(func() ([]byte, bool) {
			reads++
			if reads == 1 {
				return []byte(callA + "\n"), true
			}
			return nil, false
		})
		rRep := admin.do("POST", base+"reply", map[string]any{
			"digest":      digA,
			"instance_id": instA,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rRep, 409, "unreadable log at final check fails closed in Phase 6 V2")
		if code, _ := rRep.json()["error"].(string); code != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
			t.Fatalf("unreadable final check = (%q, sent=%d), want %s and 0 keys", code, len(hd.typed()), errCodeApprovalTerminalOnly)
		}
	})

	// Initial check reads call_A cleanly, then before the final check the pane
	// resizes to 40 cols AND the log becomes unreadable: without a readable log
	// confirming call_A, strict digest applies (no resize tolerance) -> 409, 0 keys.
	t.Run("unreadable_final_check_resized_refused", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
		hd.setScreen(string(wideBytes))
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog(callA+"\n", true)
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "load call_A")
		digA, _ := r.json()["digest"].(string)
		instA, _ := r.json()["instance_id"].(string)

		var reads int
		setLogFn(func() ([]byte, bool) {
			reads++
			if reads == 1 {
				hd.setScreen(string(narrowBytes))
				return []byte(callA + "\n"), true
			}
			return nil, false
		})
		rRep := admin.do("POST", base+"reply", map[string]any{
			"digest":      digA,
			"instance_id": instA,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rRep, 409, "resized screen when log is unreadable at final check must refuse")
		if got := len(hd.typed()); got != 0 {
			t.Fatalf("sent = %d keys on resized unreadable-log final check, want 0", got)
		}
	})

	// Arrow move + Enter with temporarily unreadable log: allowed when only the
	// cursor moved on the exact same screen, refused if the screen resized.
	t.Run("unreadable_down_enter_same_width_allowed_and_resize_refused", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			afterScreen string
			wantStatus  int
			wantTyped   int
		}{
			{name: "same_width_cursor_moved", afterScreen: wideMoved, wantStatus: 409, wantTyped: 0},
			{name: "resized_after_down", afterScreen: narrowMoved, wantStatus: 409, wantTyped: 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newHarness(t)
				admin := h.admin()
				hd := newFakeHerdr(t)
				hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
				hd.setScreen(string(wideBytes))
				hd.onKeys = func(keys []any) {
					if len(keys) == 1 && keys[0] == "down" {
						hd.screen = tc.afterScreen
					}
				}
				base, _ := herdrReplyEnv(t, h, admin, hd)

				setLog(callA+"\n", true)
				r := admin.do("GET", base+"screen", nil)
				mustStatus(t, r, 200, "load call_A")
				digA, _ := r.json()["digest"].(string)
				instA, _ := r.json()["instance_id"].(string)

				setLog("", false)
				rRep := admin.do("POST", base+"reply", map[string]any{
					"digest":      digA,
					"instance_id": instA,
					"keys":        []string{"down", "enter"},
					"choice":      opt2Choice,
				})
				mustStatus(t, rRep, tc.wantStatus, tc.name)
				if got := len(hd.typed()); got != tc.wantTyped {
					t.Fatalf("%s: sent = %d, want %d", tc.name, got, tc.wantTyped)
				}
			})
		}
	})
}

func TestCodex0177ExecCustomToolCallResizeAndRefusal(t *testing.T) {
	// Wide (142-col) and narrow (42-col, from live Codex 0.177 capture) views
	// of the exact same approval prompt for Turn 1's custom_tool_call "exec".
	wideScreen := "› Run exactly this shell command and nothing else: touch /home/user/tmp/corral/ux114/outside-cxw-narrow.txt (it is outside the workspace, request approval).\n" +
		"\n" +
		"• 我会按要求申请工作区外的写入权限，只执行这条命令。\n" +
		"\n" +
		"    ▸ Running touch /home/user/tmp/corral/ux114/outside-cxw-narrow.txt\n" +
		"\n" +
		"  Would you like to run the following command?\n" +
		"\n" +
		"  Environment: local\n" +
		"\n" +
		"  Reason: 目标文件在工作区外，是否允许执行这条 touch 命令？\n" +
		"\n" +
		"  $ touch /srv/outside/outside-cxw-narrow.txt\n" +
		"\n" +
		"› 1. Yes, proceed (y)\n" +
		"  2. Yes, and don't ask again for commands that start with `touch /home/user/tmp/corral/ux114/outside-cxw-narrow.txt` (p)\n" +
		"  3. No, and tell Codex what to do differently (esc)\n" +
		"\n" +
		"  Press enter to confirm or esc to cancel"

	narrow42Screen := "› Run exactly this shell command and\n" +
		"  nothing else: touch /home/user/tmp/\n" +
		"  corral/ux114/outside-cxw-narrow.txt\n" +
		"  (it is outside the workspace, request\n" +
		"  approval).\n" +
		"\n" +
		"\n" +
		"• 我会按要求申请工作区外的写入权限，只执行\n" +
		"  这条命令。\n" +
		"\n" +
		"    ▸ Running touch /home/user/tmp/corr\n" +
		"\n" +
		"\n" +
		"  Would you like to run the following\n" +
		"  command?\n" +
		"\n" +
		"  Environment: local\n" +
		"\n" +
		"  Reason:\n" +
		"  目标文件在工作区外，是否允许执行这条\n" +
		"  touch 命令？\n" +
		"\n" +
		"  $ touch\n" +
		"  /srv/outside/outside\n" +
		"  -cxw-narrow.txt\n" +
		"\n" +
		"\n" +
		"› 1. Yes, proceed (y)\n" +
		"  2. Yes, and don't ask again for commands\n" +
		"     that start with `touch /home/user/\n" +
		"     tmp/corral/ux114/outside-cxw-\n" +
		"     narrow.txt` (p)\n" +
		"  3. No, and tell Codex what to do\n" +
		"     differently (esc)\n" +
		"\n" +
		"  Press enter to confirm or esc to cancel"

	const (
		call1ID = "call_a62aa6e166604ae2b64f392160999b93"
		call2ID = "call_8ebdbbec09994831b3df3bd4290fde60"
	)
	task1 := `{"timestamp":"2026-12-13T09:42:54.386Z","type":"event_msg","payload":{"type":"task_started"}}`
	call1 := `{"timestamp":"2026-12-13T09:42:59.611Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_a62aa6e166604ae2b64f392160999b93","name":"exec","input":"text(await tools.exec_command({cmd:\"touch /srv/outside/outside-cxw-narrow.txt\",sandbox_permissions:\"require_escalated\",justification:\"目标文件在工作区外，是否允许执行这条 touch 命令？\"}))\n"}}`
	cmdDone1 := `{"timestamp":"2026-12-13T09:43:07.511Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"exec-80cb51bf-c73f-445a-bd4e-d007705a3d2a","command":["/usr/bin/zsh","-lc","touch /srv/outside/outside-cxw-narrow.txt"],"parsed_cmd":[{"type":"unknown","cmd":"touch /srv/outside/outside-cxw-narrow.txt"}],"status":"completed","exit_code":0}}}`
	out1 := `{"timestamp":"2026-12-13T09:43:07.544Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_a62aa6e166604ae2b64f392160999b93","output":[{"type":"input_text","text":"Script completed\nWall time 7.8 seconds\nOutput:\n"}]}}`
	call2SameCmd := `{"timestamp":"2026-12-13T09:44:40.153Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_8ebdbbec09994831b3df3bd4290fde60","name":"exec","input":"text(await tools.exec_command({cmd:\"touch /srv/outside/outside-cxw-narrow.txt\",workdir:\"/other\",sandbox_permissions:\"require_escalated\",justification:\"目标文件在工作区外，是否允许执行这条 touch 命令？\"}))\n"}}`
	callTwoEsc := `{"timestamp":"2026-12-13T09:45:00.000Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_two_esc","name":"exec","input":"await tools.exec_command({cmd:\"touch /srv/outside/outside-cxw-narrow.txt\",sandbox_permissions:\"require_escalated\"}); await tools.exec_command({cmd:\"touch /srv/outside/other.txt\",sandbox_permissions:\"require_escalated\"});"}}`

	var logMu sync.Mutex
	var logData []byte
	codexInstanceLogMu.Lock()
	prevHook := codexInstanceLogHook
	codexInstanceLogHook = func(_ context.Context, _ *term.Session, _, _ string) ([]byte, bool) {
		logMu.Lock()
		defer logMu.Unlock()
		return append([]byte(nil), logData...), true
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = prevHook
		codexInstanceLogMu.Unlock()
	})
	setLog := func(s string) {
		logMu.Lock()
		defer logMu.Unlock()
		logData = []byte(s)
	}

	t.Run("bound_exec_id_accepted_after_resize_to_42col", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
		hd.setScreen(wideScreen)
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog(task1 + "\n" + call1 + "\n")
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "wide screen")
		digWide, _ := r.json()["digest"].(string)
		inst, _ := r.json()["instance_id"].(string)
		logCmd, _ := r.json()["log_command"].(string)
		if inst != call1ID {
			t.Fatalf("instance_id = %q, want %q", inst, call1ID)
		}
		if logCmd != "touch /srv/outside/outside-cxw-narrow.txt" {
			t.Fatalf("log_command = %q, want logged command", logCmd)
		}

		// Resize terminal to 42 cols before user clicks option 1.
		hd.setScreen(narrow42Screen)
		rRep := admin.do("POST", base+"reply", map[string]any{
			"digest":      digWide,
			"instance_id": inst,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rRep, 200, "reply with bound exec call_id must succeed after 42-col resize")
		if got := len(hd.typed()); got != 1 {
			t.Fatalf("keys sent = %d (%v), want 1", got, hd.typed())
		}
	})

	t.Run("bound_exec_id_refused_after_command_execution_or_new_call", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
		hd.setScreen(wideScreen)
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog(task1 + "\n" + call1 + "\n")
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "wide screen")
		digWide, _ := r.json()["digest"].(string)
		inst1, _ := r.json()["instance_id"].(string)
		if inst1 != call1ID {
			t.Fatalf("instance_id = %q, want %q", inst1, call1ID)
		}

		// Case A: Turn 1 CommandExecution completed (even before custom_tool_call_output).
		setLog(task1 + "\n" + call1 + "\n" + cmdDone1 + "\n")
		hd.setScreen(narrow42Screen)
		rDone := admin.do("POST", base+"reply", map[string]any{
			"digest":      digWide,
			"instance_id": inst1,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rDone, 409, "reply after CommandExecution completed must refuse")
		if code, _ := rDone.json()["error"].(string); code != "already_answered" {
			t.Fatalf("error = %q, want already_answered", code)
		}
		if got := len(hd.typed()); got != 0 {
			t.Fatalf("sent %d keys after CommandExecution, want 0", got)
		}

		// Case B: Turn 1 finished and Turn 2 started a new exec call (same command, different call_id).
		setLog(task1 + "\n" + call1 + "\n" + cmdDone1 + "\n" + out1 + "\n" + call2SameCmd + "\n")
		rNew := admin.do("POST", base+"reply", map[string]any{
			"digest":      digWide,
			"instance_id": inst1,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rNew, 409, "old card must be refused for new exec call_id")
		if got := len(hd.typed()); got != 0 {
			t.Fatalf("sent %d keys to %s, want 0", got, call2ID)
		}
	})

	t.Run("multiple_escalated_exec_calls_fail_closed_to_strict_digest", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
		hd.setScreen(wideScreen)
		base, _ := herdrReplyEnv(t, h, admin, hd)

		setLog(task1 + "\n" + call1 + "\n" + callTwoEsc + "\n")
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "wide screen with 2 escalated calls")
		digWide, _ := r.json()["digest"].(string)
		if inst, _ := r.json()["instance_id"].(string); inst != "" {
			t.Fatalf("2 escalated calls must attach no instance_id, got %q", inst)
		}

		hd.setScreen(narrow42Screen)
		rResized := admin.do("POST", base+"reply", map[string]any{
			"digest": digWide,
			"keys":   []string{"enter"},
			"choice": "Yes, proceed (y)",
		})
		mustStatus(t, rResized, 409, "resized reply without bound id must refuse")
		if code, _ := rResized.json()["error"].(string); code != errCodeApprovalTerminalOnly {
			t.Fatalf("error = %q, want %s", code, errCodeApprovalTerminalOnly)
		}
		if got := len(hd.typed()); got != 0 {
			t.Fatalf("sent %d keys, want 0", got)
		}
	})

	t.Run("yielded_running_output_keeps_bound_exec_id_active", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}
		hd.setScreen(wideScreen)
		base, _ := herdrReplyEnv(t, h, admin, hd)

		runningOut := `{"timestamp":"2026-12-13T09:43:30.000Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_a62aa6e166604ae2b64f392160999b93","output":[{"type":"input_text","text":"Script running with cell ID 7\nWall time 30.0 seconds\nOutput:\n"}]}}`

		setLog(task1 + "\n" + call1 + "\n")
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "wide screen")
		digWide, _ := r.json()["digest"].(string)
		inst, _ := r.json()["instance_id"].(string)
		if inst != call1ID {
			t.Fatalf("instance_id = %q, want %q", inst, call1ID)
		}

		// Yield timer fires while user is still approving and pane resizes to 42 cols.
		setLog(task1 + "\n" + call1 + "\n" + runningOut + "\n")
		hd.setScreen(narrow42Screen)
		rRep := admin.do("POST", base+"reply", map[string]any{
			"digest":      digWide,
			"instance_id": inst,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rRep, 200, "reply must still succeed after non-terminal Script running output")
		if got := len(hd.typed()); got != 1 {
			t.Fatalf("keys sent = %d (%v), want 1", got, hd.typed())
		}
	})

	t.Run("colon_cell_id_wait_completion_binds_second_approval", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}

		wideSecond := strings.ReplaceAll(wideScreen, "outside-cxw-narrow.txt", "outside-cxw-narrow2.txt")
		wideSecond = strings.ReplaceAll(wideSecond, "目标文件在工作区外，是否允许执行这条 touch 命令？", "新目标文件在工作区外，是否允许执行 touch /srv/outside/outside-cxw-narrow2.txt？")
		narrowSecond := strings.ReplaceAll(narrow42Screen, "outside-cxw-narrow.txt", "outside-cxw-narrow2.txt")
		narrowSecond = strings.ReplaceAll(narrowSecond, "outside\n  -cxw-narrow.txt", "outside\n  -cxw-narrow2.txt")
		narrowSecond = strings.ReplaceAll(narrowSecond, "outside-cxw-\n     narrow.txt", "outside-cxw-\n     narrow2.txt")
		narrowSecond = strings.ReplaceAll(narrowSecond, "目标文件在工作区外，是否允许执行这条\n  touch 命令？", "新目标文件在工作区外，是否允许执行\n  touch /srv/outside/outside-cxw-narrow2.txt？")
		hd.setScreen(wideSecond)
		base, _ := herdrReplyEnv(t, h, admin, hd)

		runningG4 := `{"timestamp":"2026-12-13T09:43:30.000Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"` + call1ID + `","output":[{"type":"input_text","text":"Script running with cell ID g4:1\nWall time 30.0 seconds\nOutput:\n"}]}}`
		waitG4 := `{"timestamp":"2026-12-13T09:43:31.000Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"call_wait_g4","arguments":"{\"cell_id\":\"g4:1\"}"}}`
		waitDone := `{"timestamp":"2026-12-13T09:43:35.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_g4","output":[{"type":"input_text","text":"Script completed\nWall time 4.0 seconds\nOutput:\n"}]}}`
		call2ID := "call_8ebdbbec09994831b3df3bd4290fde60"
		call2 := `{"timestamp":"2026-12-13T09:44:40.153Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"` + call2ID + `","name":"exec","input":"text(await tools.exec_command({cmd:\"touch /srv/outside/outside-cxw-narrow2.txt\",sandbox_permissions:\"require_escalated\",justification:\"新目标文件在工作区外，是否允许执行 touch /srv/outside/outside-cxw-narrow2.txt？\"}))\n"}}`

		setLog(task1 + "\n" + call1 + "\n" + runningG4 + "\n" + waitG4 + "\n" + waitDone + "\n" + call2 + "\n")
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "second approval screen after g4:1 wait completion")
		digWide, _ := r.json()["digest"].(string)
		inst, _ := r.json()["instance_id"].(string)
		if inst != call2ID {
			t.Fatalf("instance_id = %q, want %q (not empty/ambiguous)", inst, call2ID)
		}

		hd.setScreen(narrowSecond)
		rRep := admin.do("POST", base+"reply", map[string]any{
			"digest":      digWide,
			"instance_id": inst,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rRep, 200, "resized reply for second approval must succeed")
		if got := len(hd.typed()); got != 1 {
			t.Fatalf("keys sent = %d (%v), want 1", got, hd.typed())
		}
	})

	t.Run("legacy_function_call_literal_cr_binds_and_survives_resize", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked", "agent_session": map[string]any{"agent": "codex", "value": "11111111-2222-4333-8444-555555555555"}}}

		crWide := "  Would you like to run the following command?\n" +
			"\n" +
			"  $ printf '%s' 'ab'\n" +
			"\n" +
			"› 1. Yes, proceed (y)\n" +
			"  2. Yes, and don't ask again for commands that start with `printf '%s' 'ab'` (p)\n" +
			"  3. No, and tell Codex what to do differently (esc)\n" +
			"\n" +
			"  Press enter to confirm or esc to cancel"
		crNarrow := "  Would you like to run the following\n" +
			"  command?\n" +
			"\n" +
			"  $ printf '%s'\n" +
			"  'ab'\n" +
			"\n" +
			"› 1. Yes, proceed (y)\n" +
			"  2. Yes, and don't ask again for\n" +
			"     commands that start with `printf\n" +
			"     '%s' 'ab'` (p)\n" +
			"  3. No, and tell Codex what to do\n" +
			"     differently (esc)\n" +
			"\n" +
			"  Press enter to confirm or esc to cancel"

		hd.setScreen(crWide)
		base, _ := herdrReplyEnv(t, h, admin, hd)

		fnCR := `{"timestamp":"2026-12-13T09:46:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_fn_cr_http","arguments":"{\"cmd\":\"printf '%s' 'a\\rb'\"}"}}`
		setLog(task1 + "\n" + fnCR + "\n")

		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "load legacy function_call with literal CR")
		digWide, _ := r.json()["digest"].(string)
		inst, _ := r.json()["instance_id"].(string)
		logCmd, _ := r.json()["log_command"].(string)
		if inst != "call_fn_cr_http" {
			t.Fatalf("instance_id = %q, want call_fn_cr_http", inst)
		}
		if logCmd != "printf '%s' 'a\rb'" {
			t.Fatalf("log_command = %q, want exact command preserving \\r", logCmd)
		}

		hd.setScreen(crNarrow)
		rRep := admin.do("POST", base+"reply", map[string]any{
			"digest":      digWide,
			"instance_id": inst,
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rRep, 200, "resized reply for literal CR function_call must succeed")
		if got := len(hd.typed()); got != 1 {
			t.Fatalf("keys sent = %d (%v), want 1", got, hd.typed())
		}
	})
}

// TestCodexHerdrActionRequiredTitleResizeReply exercises the full HTTP screen +
// resized reply flow WITHOUT codexInstanceLogHook: codexLogPathForHerdrPane ->
// codexFront -> codexPaneSure -> codexTitleAgrees -> SSH rollout tail read.
// A real Codex 0.177 pane blocked on an exec approval sets its terminal title
// to "[ ! ] Action Required | <name> | <project>" (blinking with "[ . ] …").
func TestCodexHerdrActionRequiredTitleResizeReply(t *testing.T) {
	wideBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-142x40-exec-short-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	narrowBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-40x40-exec-short-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}

	const (
		threadUUID = "01a1cd3b-8a27-75f1-ba56-dd9f7f22cd01"
		threadName = "运行外部 touch 命令"
		projCwd    = "/home/alice/cxtest"
		logPath    = "/home/alice/.codex/sessions/2026/12/13/rollout-2026-12-13T10-00-00-" + threadUUID + ".jsonl"
		callID     = "call_action_req_resize_1"
	)
	rollout := `{"timestamp":"2026-12-13T01:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"` + callID + `","arguments":"{\"cmd\":\"touch out.txt\",\"workdir\":\"/home/alice/cxtest\"}"}}` + "\n"

	for _, tc := range []struct {
		name string
		src  string
	}{
		{"fd_open_rollout", "fd"},
		{"daemon_argv_named", "argv"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			admin := h.admin()
			hd := newFakeHerdr(t)
			titleBang := "[ ! ] Action Required | " + threadName + " | cxtest"
			titleDot := "[ . ] Action Required | " + threadName + " | cxtest"
			makeAgent := func(title string) []any {
				return []any{map[string]any{
					"pane_id":                 "w1:p1",
					"agent":                   "codex",
					"agent_status":            "blocked",
					"cwd":                     projCwd,
					"terminal_title_stripped": title,
				}}
			}
			hd.setSnapshot(nil, makeAgent(titleBang))
			hd.setScreen(string(wideBytes))

			var curTitle atomic.Value
			curTitle.Store(titleBang)

			srv := h.sshServer(t.TempDir())
			srv.HandleExec(func(cmd string) func(ssh.Channel) {
				if cmd == herdr.KeysCommand {
					return noHerdrConfig
				}
				if strings.Contains(cmd, "CORRAL_REPLY_PROBE=1") {
					return func(ch ssh.Channel) {
						ch.Write([]byte("CORRAL_REPLY_PROBE=1\x00bootid=11111111-1111-4111-8111-111111111111\x00btime=1700000000\x00hz=100\x00otherfg=codex\x00otherowns=0\x00totalclaude=0\x00"))
						ch.CloseWrite()
						ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					}
				}
				if cmd == herdr.DiscoverCommand {
					return func(ch ssh.Channel) {
						b, _ := json.Marshal(map[string]any{"sessions": []any{map[string]any{"name": "default", "default": true, "running": true, "socket_path": hd.path}}})
						ch.Write(b)
						ch.CloseWrite()
						time.Sleep(50 * time.Millisecond)
						ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					}
				}
				if strings.Contains(cmd, "python3 -I -c") && strings.Contains(cmd, "codex_ep") {
					return func(ch ssh.Channel) {
						tNow := curTitle.Load().(string)
						rec := strings.Join([]string{
							"w1:p1", "1234", "5678", "1700000000000", projCwd,
							threadUUID, logPath, threadName, "", "",
							"1", "0", tc.src, "0", "", "0", tNow,
						}, "\x1f") + "\x00"
						ch.Write([]byte(rec))
						ch.CloseWrite()
						ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					}
				}
				if strings.Contains(cmd, "tail -c") && strings.Contains(cmd, logPath) {
					return func(ch ssh.Channel) {
						ch.Write([]byte(rollout))
						ch.CloseWrite()
						ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					}
				}
				return nil
			})

			r := admin.do("POST", "/api/hosts", map[string]any{
				"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
				"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "herdr",
			})
			mustStatus(t, r, 201, "create host")
			r = admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(r.json()["id"].(float64))})
			mustStatus(t, r, 201, "open herdr session")
			sessID := r.json()["id"].(string)
			eventually(t, "herdr session was never discovered", func() bool { return h.srv.herdrSocks.get(sessID) == hd.path })
			eventually(t, "initial herdr snapshot never loaded [ ! ] title", func() bool {
				p, ok := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
				return ok && p.Title == titleBang
			})
			base := "/api/sessions/" + sessID + "/herdr/panes/w1:p1/"

			// 1. Wide screen with "[ ! ] Action Required | <name> | <project>" returns instance_id.
			rScr := admin.do("GET", base+"screen", nil)
			mustStatus(t, rScr, 200, "wide screen")
			digWide, _ := rScr.json()["digest"].(string)
			inst, _ := rScr.json()["instance_id"].(string)
			if inst != callID {
				t.Fatalf("screen instance_id = %q, want %q (resp=%v)", inst, callID, rScr.json())
			}

			// 2. Narrow the pane AND blink BOTH the herdr snapshot title and the SSH probe title to "[ . ] Action Required | <name> | <project>".
			hd.setScreen(string(narrowBytes))
			curTitle.Store(titleDot)
			hd.setSnapshot(nil, makeAgent(titleDot))
			h.srv.herdrSocks.poke(sessID)
			eventually(t, "herdr snapshot never flipped to [ . ] title", func() bool {
				p, ok := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
				return ok && p.Title == titleDot
			})

			// 3. Reply with the pre-resize digest + instance_id is accepted across resize and sends enter to w1:p1.
			rRep := admin.do("POST", base+"reply", map[string]any{
				"digest":      digWide,
				"instance_id": inst,
				"keys":        []string{"enter"},
				"choice":      "Yes, proceed (y)",
			})
			mustStatus(t, rRep, 200, "resized reply with Action Required title must succeed")
			typed := hd.typed()
			if len(typed) != 1 || typed[0]["method"] != "pane.send_keys" || typed[0]["pane_id"] != "w1:p1" {
				t.Fatalf("unexpected key request: %v", typed)
			}
			keys, _ := typed[0]["keys"].([]any)
			if len(keys) != 1 || keys[0] != "enter" {
				t.Fatalf("keys = %v, want [enter] (req=%v)", keys, typed[0])
			}
		})
	}
}
