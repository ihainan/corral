package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

func TestClaudeInterruptMarkerStatusAndBgSuppression(t *testing.T) {
	// 1. Claude Code parser preserves "[Request interrupted by user]" even when isMeta is true.
	c := convo.NewClaude()
	c.Feed([]byte(strings.Join([]string{
		`{"type":"user","uuid":"u1","message":{"role":"user","content":"run a slow task"}}`,
		`{"type":"user","uuid":"u2","isMeta":true,"message":{"role":"user","content":"[Request interrupted by user]"}}`,
	}, "\n") + "\n"))
	es := c.Since(0)
	if len(es) != 2 || es[1].Role != convo.RoleNote || es[1].Parts[0].Text != "[Request interrupted by user]" {
		t.Fatalf("claude isMeta interrupt note: got %+v", es)
	}

	// 2. bgProber detects interrupted Claude turn and keeps status idle (not done) + marks interrupted.
	tail := "\n@@corral-bg " + bgSid1 + "\n" + strings.Join([]string{
		`{"type":"user","uuid":"u1","message":{"role":"user","content":"slow task"}}`,
		`{"type":"assistant","uuid":"a1","message":{"content":[{"type":"text","text":"Working..."}]}}`,
		`{"type":"user","uuid":"u2","message":{"role":"user","content":"[Request interrupted by user]"}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"t-int"}`,
	}, "\n") + "\n"
	parsed := parseBgTails([]byte(tail))
	rec := parsed[bgSid1]
	if !rec.interrupted {
		t.Fatalf("expected parseBgTails to mark interrupted=true, got %+v", rec)
	}

	p := newBgProber(nil)
	p.panes["w1:p1"] = &bgPane{session: bgSid1, round: 3, state: bgNone, interrupted: true}
	sum := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Session: bgSid1, Status: herdr.StatusDone, Round: 3}},
	}}}
	p.decorate(&sum)
	if got := sum.Workspaces[0].Agents[0].Status; got != herdr.StatusIdle {
		t.Fatalf("interrupted claude status after decorate = %q, want idle", got)
	}
	if !p.interrupted("w1:p1", 3) {
		t.Fatal("bgProber.interrupted must return true for interrupted round")
	}
}

func TestCodexInterruptedTurnOutcomeSuppressesDone(t *testing.T) {
	tail := strings.Join([]string{
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Partial work"}]}}`,
		`{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`,
	}, "\n") + "\n"
	out := codexTurnOutcome([]byte(tail))
	if !out.interrupted || out.failKind != "" {
		t.Fatalf("codexTurnOutcome interrupted = %+v, want interrupted=true failKind=''", out)
	}
}

func TestSeenRoundsSuppressesInterruptAndStartupTrustDone(t *testing.T) {
	// A. Startup suppression via suppressCurrentDone downgrades "done" to "idle" without setting Interrupted.
	r := newSeenRounds(nil, nil)
	r.changed("w1:p1", herdr.StatusBlocked, "")
	r.changed("w1:p1", herdr.StatusDone, "")
	r.suppressCurrentDone("w1:p1")
	cur, ok := r.current("w1:p1")
	if !ok || !r.isSuppressed("w1:p1", cur.n) {
		t.Fatalf("startup done suppressed via suppressCurrentDone: cur=%+v", cur)
	}
	sum := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusDone, Round: cur.n}},
	}}}
	got := r.withSeen(sum)
	if got.Workspaces[0].Agents[0].Status != herdr.StatusIdle || got.Workspaces[0].Agents[0].Interrupted {
		t.Fatalf("withSeen after startup suppressCurrentDone = %+v, want idle & interrupted=false", got.Workspaces[0].Agents[0])
	}

	// B. Next real turn is NOT suppressed by a prior suppressCurrentDone.
	r.changed("w1:p1", herdr.StatusWorking, "sess-1")
	r.changed("w1:p1", herdr.StatusDone, "sess-1")
	cur2, _ := r.current("w1:p1")
	if r.isSuppressed("w1:p1", cur2.n) {
		t.Fatalf("real work turn after startup suppressCurrentDone must NOT be suppressed: cur=%+v", cur2)
	}
	sum2 := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Session: "sess-1", Status: herdr.StatusDone, Round: cur2.n}},
	}}}
	if st := r.withSeen(sum2).Workspaces[0].Agents[0].Status; st != herdr.StatusDone {
		t.Fatalf("real work turn status = %q, want done", st)
	}

	// C. User interrupt suppresses the resulting working -> done transition AND marks Interrupted=true
	//    (so sidebar/header show "已中断" instead of "已完成"); next working/clearSuppress clears it.
	r.changed("w1:p3", herdr.StatusWorking, "sess-3")
	r.suppressNextDone("w1:p3", 20*time.Second)
	r.changed("w1:p3", herdr.StatusDone, "sess-3")
	cur4, _ := r.current("w1:p3")
	if !r.isSuppressed("w1:p3", cur4.n) {
		t.Fatalf("interrupted working->done must be suppressed: cur=%+v", cur4)
	}
	sum4 := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p3", Agent: "devin", Session: "sess-3", Status: herdr.StatusDone, Round: cur4.n}},
	}}}
	got4 := r.withSeen(sum4).Workspaces[0].Agents[0]
	if got4.Status != herdr.StatusIdle || !got4.Interrupted {
		t.Fatalf("interrupted turn withSeen = %+v, want status=idle & Interrupted=true", got4)
	}
	r.clearSuppress("w1:p3")
	r.changed("w1:p3", herdr.StatusWorking, "sess-3")
	r.changed("w1:p3", herdr.StatusDone, "sess-3")
	cur5, _ := r.current("w1:p3")
	if r.isSuppressed("w1:p3", cur5.n) {
		t.Fatalf("turn after clearSuppress must NOT be suppressed: cur=%+v", cur5)
	}
	sum5 := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p3", Agent: "devin", Session: "sess-3", Status: herdr.StatusDone, Round: cur5.n}},
	}}}
	got5 := r.withSeen(sum5).Workspaces[0].Agents[0]
	if got5.Status != herdr.StatusDone || got5.Interrupted {
		t.Fatalf("subsequent completed turn withSeen = %+v, want status=done & Interrupted=false", got5)
	}
}

func TestWaitKindStartupConfirmSuppressesClaudeNotFoundEscalation(t *testing.T) {
	wt := newWaitKindTracker()
	if wt.isStartupConfirm("w1:p1") {
		t.Fatal("empty tracker must not report startup confirm")
	}
	wt.set("w1:p1", waitKindConfirm)
	if !wt.isStartupConfirm("w1:p1") {
		t.Fatal("waitKindConfirm must report startup confirm")
	}
	wt.set("w1:p1", waitKindApprove)
	if wt.isStartupConfirm("w1:p1") {
		t.Fatal("waitKindApprove must not report startup confirm")
	}
	wt.set("w1:p1", waitKindRelogin)
	if !wt.isStartupConfirm("w1:p1") {
		t.Fatal("waitKindRelogin must report startup confirm")
	}
	wt.clear("w1:p1")
	if wt.isStartupConfirm("w1:p1") {
		t.Fatal("cleared pane must not report startup confirm")
	}
}

func TestTrustPromptWaitClassificationFixtures(t *testing.T) {
	codexRaw, err := os.ReadFile(filepath.Join("testdata", "trust-screens", "codex-0.172-trust.txt"))
	if err != nil {
		t.Fatalf("read codex fixture: %v", err)
	}
	wc := waitQuestionFor("codex", string(codexRaw))
	if wc.kind != waitKindConfirm {
		t.Fatalf("codex 0.172 trust waitKind = %q, want confirm (got %+v)", wc.kind, wc)
	}
	if len(wc.menu) != 2 || wc.menu[0].label != "Trust and continue" || wc.menu[1].label != "Back to Agent Command Center" {
		t.Fatalf("codex 0.172 trust menu = %+v", wc.menu)
	}
	if got := translateChoiceZh("Trust and continue"); got != "信任此文件夹并继续" {
		t.Errorf("zh choice Trust and continue = %q", got)
	}
	if got := translateChoiceZh("Back to Agent Command Center"); got != "返回智能体控制中心" {
		t.Errorf("zh choice Back to Agent Command Center = %q", got)
	}
	if got := translateQuestionZh("Trust this folder?"); got != "你信任这个文件夹吗？" {
		t.Errorf("zh question Trust this folder? = %q", got)
	}

	agyRaw, err := os.ReadFile(filepath.Join("testdata", "trust-screens", "agy-trust.txt"))
	if err != nil {
		t.Fatalf("read agy fixture: %v", err)
	}
	wa := waitQuestionFor("agy", string(agyRaw))
	if wa.kind != waitKindConfirm {
		t.Fatalf("agy trust waitKind = %q, want confirm (got %+v)", wa.kind, wa)
	}
	if wa.questionZh != "你信任这个项目的内容吗？" {
		t.Errorf("agy trust questionZh = %q, want 你信任这个项目的内容吗？", wa.questionZh)
	}

	codexUpRaw, err := os.ReadFile(filepath.Join("testdata", "trust-screens", "codex-0.172-update.txt"))
	if err != nil {
		t.Fatalf("read codex update fixture: %v", err)
	}
	wu := waitQuestionFor("codex", string(codexUpRaw))
	if wu.kind != waitKindConfirm {
		t.Fatalf("codex 0.172 update waitKind = %q, want confirm (got %+v)", wu.kind, wu)
	}
	if len(wu.menu) != 3 || !strings.HasPrefix(wu.menu[0].label, "Update now") || wu.menu[1].label != "Skip" || wu.menu[2].label != "Skip until next version" {
		t.Fatalf("codex 0.172 update menu = %+v", wu.menu)
	}
	if got := translateChoiceZh("Skip"); got != "跳过" {
		t.Errorf("zh choice Skip = %q", got)
	}
	if got := translateChoiceZh("Skip until next version"); got != "这个版本不再提示" {
		t.Errorf("zh choice Skip until next version = %q", got)
	}
	if got := translateChoiceZh("Update now (runs `npm install -g @openai/codex`)"); got != "立即更新（会运行 npm install -g @openai/codex）" {
		t.Errorf("zh choice Update now = %q", got)
	}
}

func TestBgProberPreviousInterruptDoesNotSwallowNextCompletion(t *testing.T) {
	// Round 1 finished with uuid "u1"; Round 2 was interrupted with marker "u-int2"
	// (no new turn_duration uuid). Then Round 3 finishes normally with "u3", but the
	// first probe sees the stale log still ending at "u-int2" (uuid=="u1").
	// Round 3 must NOT be marked interrupted; it must retry and settle on "u3".
	staleIntRec := bgRecord{
		uuid:               "u1",
		interrupted:        true,
		interruptUUID:      "u-int2",
		interruptAfterTurn: true,
	}
	freshDoneRec := bgRecord{
		uuid:        "u3",
		said:        "All done.",
		interrupted: false,
		ts:          time.Now().UTC(),
	}
	reads := 0
	p := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		reads++
		if reads <= 2 {
			return map[string]bgRecord{bgSid1: staleIntRec}, nil
		}
		return map[string]bgRecord{bgSid1: freshDoneRec}, nil
	})
	p.taken[bgSid1] = "u1"

	// Round 2: interrupted -> consumes "u-int2".
	p.consider("w1:p1", "claude", herdr.StatusDone, bgSid1, 2)
	p.once(context.Background())
	if !p.interrupted("w1:p1", 2) {
		t.Fatal("round 2 must be detected as interrupted")
	}

	// Round 3: working -> done. First probe sees stale "u-int2" and must retry.
	p.consider("w1:p1", "claude", herdr.StatusWorking, bgSid1, 3)
	p.consider("w1:p1", "claude", herdr.StatusDone, bgSid1, 4)
	p.once(context.Background())
	if p.interrupted("w1:p1", 4) {
		t.Fatal("round 3 must NOT inherit round 2's consumed interrupt marker")
	}
	if p.panes["w1:p1"].state != bgChecking {
		t.Fatalf("round 3 after stale read: state=%q, want bgChecking to retry", p.panes["w1:p1"].state)
	}
	// Make next retry due immediately and read fresh "u3".
	p.panes["w1:p1"].due = time.Now().Add(-time.Second)
	p.once(context.Background())
	if p.interrupted("w1:p1", 4) {
		t.Fatal("round 3 must not be interrupted after fresh completion u3")
	}
	if p.panes["w1:p1"].state != bgNone || p.panes["w1:p1"].said != "All done." {
		t.Fatalf("round 3 settled = %+v, want bgNone with said='All done.'", p.panes["w1:p1"])
	}
}

func TestSeenRoundsMidSessionBlockedWithoutSessionNotStartupWait(t *testing.T) {
	// Under Design B, seenRounds has NO sticky startupWait/hadActivity flags:
	// a mid-session tool approval missing agent_session NEVER enters startup suppression.
	r := newSeenRounds(nil, nil)
	r.changed("w1:p1", herdr.StatusWorking, "sess-1")
	r.changed("w1:p1", herdr.StatusBlocked, "")
	r.changed("w1:p1", herdr.StatusWorking, "sess-1")
	r.changed("w1:p1", herdr.StatusDone, "sess-1")
	cur, ok := r.current("w1:p1")
	if !ok || r.isSuppressed("w1:p1", cur.n) {
		t.Fatalf("mid-session tool approval missing agent_session must NOT suppress real completion: cur=%+v", cur)
	}
}

func TestHerdrAgentStartRetriesNotAvailableShell(t *testing.T) {
	orig := shellReadyBackoff
	shellReadyBackoff = []time.Duration{0, 0, 0}
	defer func() { shellReadyBackoff = orig }()

	// 1. Succeeds after transient "not an available shell" errors.
	calls := 0
	failed, busy, why := runHerdrAgentStartWithRetry(context.Background(), func(context.Context) (bool, bool, string) {
		calls++
		if calls < 3 {
			return true, false, "agent target pane w8:p1 is not an available shell"
		}
		return false, false, ""
	})
	if failed || busy || why != "" || calls != 3 {
		t.Fatalf("transient shell-not-ready: got (failed=%v, busy=%v, why=%q, calls=%d), want success on 3rd call", failed, busy, why, calls)
	}

	// 2. Stops after bounded retries on persistent "not an available shell".
	calls = 0
	failed, busy, why = runHerdrAgentStartWithRetry(context.Background(), func(context.Context) (bool, bool, string) {
		calls++
		return true, false, "agent target pane w8:p1 is not an available shell"
	})
	if !failed || busy || !strings.Contains(why, "not an available shell") || calls != len(shellReadyBackoff)+1 {
		t.Fatalf("persistent shell-not-ready: got (failed=%v, busy=%v, why=%q, calls=%d), want %d calls", failed, busy, why, calls, len(shellReadyBackoff)+1)
	}

	// 3. Does not retry unrelated errors.
	calls = 0
	failed, busy, why = runHerdrAgentStartWithRetry(context.Background(), func(context.Context) (bool, bool, string) {
		calls++
		return true, false, "binary claude not found"
	})
	if !failed || busy || why != "binary claude not found" || calls != 1 {
		t.Fatalf("unrelated error: got (failed=%v, busy=%v, why=%q, calls=%d), want 1 call", failed, busy, why, calls)
	}
}

func TestRound3ReviewAndRealAgentFixes(t *testing.T) {
	// R2: Interrupt detection uses log-internal ordering & UUIDs, NEVER comparing
	// remote log timestamps against gateway wall-clock time (remote clock lagging
	// 10 minutes behind gateway must still detect a fresh interrupt).
	t.Run("r2_bgprober_clock_skew_interrupt", func(t *testing.T) {
		oldTs := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339Nano)
		logTail := strings.Join([]string{
			`{"type":"system","subtype":"turn_duration","uuid":"u-prev","timestamp":"` + oldTs + `"}`,
			`{"type":"user","uuid":"u-prompt","timestamp":"` + oldTs + `","message":{"content":"do slow work"}}`,
			`{"type":"user","uuid":"u-int-skew","timestamp":"` + oldTs + `","message":{"content":"[Request interrupted by user]"}}`,
		}, "\n") + "\n"
		parsed := parseBgTails([]byte("\n@@corral-bg " + bgSid1 + "\n" + logTail))
		rec, ok := parsed[bgSid1]
		if !ok || !rec.interrupted || !rec.interruptAfterTurn || rec.interruptUUID != "u-int-skew" {
			t.Fatalf("parseBgTails clock-skew interrupt = %+v (ok=%v)", rec, ok)
		}
		p := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
			return map[string]bgRecord{bgSid1: rec}, nil
		})
		p.taken[bgSid1] = "u-prev"
		p.consider("w1:p1", "claude", herdr.StatusWorking, bgSid1, 1)
		p.consider("w1:p1", "claude", herdr.StatusDone, bgSid1, 2)
		p.once(context.Background())
		if !p.interrupted("w1:p1", 2) {
			t.Fatal("fresh interrupt with lagging remote clock MUST be detected")
		}
	})

	// R3: "Update available" inside a Codex command approval body must classify
	// as waitKindApprove (with command extracted), NEVER waitKindConfirm.
	t.Run("r3_update_available_in_approval_body", func(t *testing.T) {
		screen := strings.Join([]string{
			"Would you like to run the following command?",
			"",
			"  $ printf 'Update available'",
			"",
			"› 1. Yes, proceed",
			"  2. No, and tell Codex what to do differently",
			"",
			"Press enter to confirm or esc to cancel",
		}, "\n")
		w := waitQuestionFor("codex", screen)
		if w.kind != waitKindApprove {
			t.Fatalf("command approval containing 'Update available' got kind=%q, want approve (%+v)", w.kind, w)
		}
		if !strings.Contains(w.command, "printf 'Update available'") {
			t.Fatalf("expected approval command to contain printf 'Update available', got %q", w.command)
		}
	})

	// Item 4: Devin canceled turn -> turnOutcomeFor returns interrupted=true
	// and marks pane interrupted (status idle + Interrupted=true, never done).
	t.Run("item4_devin_canceled_idle_no_done_alert", func(t *testing.T) {
		h := newHarness(t)
		sess := &term.Session{ID: "sess-devin-cancel", OwnerID: 1, HostName: "devbox", Persistence: "herdr"}
		rs := newSeenRounds(nil, nil)
		h.srv.herdrSocks.setRounds(sess.ID, rs)
		rs.changed("w1:p1", herdr.StatusWorking, "climbing-serpent")
		rs.changed("w1:p1", herdr.StatusDone, "climbing-serpent")

		d := convo.NewDevin()
		d.Feed([]byte(strings.Join([]string{
			`{"k":"u","n":1,"id":"u1","c":"run touch a.txt"}`,
			`{"k":"a","n":2,"id":"a1","fin":"tool_calls","tc":[{"id":"tc1","name":"exec","a":{"command":"touch a.txt"}}]}`,
			`{"k":"r","n":3,"id":"r1","call":"tc1","ok":false,"fail":"canceled","c":"Canceled due to user interrupt"}`,
		}, "\n") + "\n"))
		st := h.srv.convos.get(sess.ID + "\x00w1:p1")
		defer st.done()
		st.agent = "devin"
		st.parser = d

		if !h.srv.devinConvoLastCanceled(sess.ID, "w1:p1", "u1") {
			t.Fatal("devinConvoLastCanceled must match same turn user_id u1")
		}
		if h.srv.devinConvoLastCanceled(sess.ID, "w1:p1", "u2") {
			t.Fatal("devinConvoLastCanceled MUST NOT match a newer turn user_id u2")
		}
		if h.srv.devinConvoLastCanceled(sess.ID, "w1:p1", "") {
			t.Fatal("devinConvoLastCanceled MUST NOT match empty user_id")
		}
		cur, _ := rs.current("w1:p1")
		h.srv.markPaneInterrupted(sess.ID, "w1:p1")
		if !rs.isSuppressed("w1:p1", cur.n) {
			t.Fatal("markPaneInterrupted must suppress current done round so status stays idle")
		}
		sum := herdrSummary{Workspaces: []herdrWorkspace{{
			ID:     "w1",
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "devin", Session: "climbing-serpent", Status: herdr.StatusDone, Round: cur.n}},
		}}}
		got := rs.withSeen(sum).Workspaces[0].Agents[0]
		if got.Status != herdr.StatusIdle || !got.Interrupted {
			t.Fatalf("interrupted Devin agent summary = %+v, want status=idle & Interrupted=true", got)
		}
	})

	// Item 6: waitKindTracker.decorate applies overrideBlocked even while herdr
	// still reports StatusWorking, and devinPressed clears it immediately.
	t.Run("item6_override_blocked_during_working", func(t *testing.T) {
		w := newWaitKindTracker()
		w.setOverrideBlocked("w1:p1", waitKindApprove)
		sum := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: "w1:p1", Status: herdr.StatusWorking}}}}}
		w.decorate(&sum)
		if sum.Workspaces[0].Agents[0].Status != herdr.StatusBlocked || sum.Workspaces[0].Agents[0].WaitKind != string(waitKindApprove) {
			t.Fatalf("working Devin pane with approval override = (%q, %q), want (blocked, approve)", sum.Workspaces[0].Agents[0].Status, sum.Workspaces[0].Agents[0].WaitKind)
		}
		w.clearOverrideBlocked("w1:p1")
		sum2 := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: "w1:p1", Status: herdr.StatusWorking}}}}}
		w.decorate(&sum2)
		if sum2.Workspaces[0].Agents[0].Status != herdr.StatusWorking {
			t.Fatalf("after clearOverrideBlocked status = %q, want working", sum2.Workspaces[0].Agents[0].Status)
		}
	})
}

func TestHerdrDirectReplyUnifiedMenuEnter(t *testing.T) {
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	defer func() { convo.MenuEnterRepaintPause = origPause }()

	// 1. Devin 3000.16.11 with visible Once scope: navigating Deny -> Allow Once
	//    succeeds (200) via convo.PressMenuEnter (fixing Review #1 regression where
	//    DevinApprovalSelectedLabel caused 409 on normal navigation!), while scope
	//    widening Once -> Always between navigation and Enter returns 409 menu_changed
	//    and NEVER sends Enter!
	t.Run("devin_visible_scope_nav_and_escalation", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "devin", "agent_status": "blocked"}},
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "devin", "status": "blocked"}},
		)
		base, id := herdrReplyEnv(t, h, admin, hd)
		eventually(t, "devin herdr pane not registered", func() bool {
			return h.srv.isDevinHerdrPane(id, "w1:p1")
		})

		allowOnce := string(readDevinScreenFixture(t, "11-approve-exec-r2.txt"))
		denySelected := strings.Replace(
			strings.Replace(allowOnce, "❭ Allow", "  Allow", 1),
			"  Deny", "❭ Deny", 1,
		)
		allowAlways := strings.Replace(allowOnce, "→ Once", "→ Always", 1)

		// 1a. Normal navigation Deny -> Allow Once must succeed with 200 and send Enter!
		hd.mu.Lock()
		hd.sent = nil
		hd.screen = denySelected
		hd.onKeys = func(keys []any) {
			if len(keys) == 2 && keys[0] == "up" {
				hd.screen = allowOnce
			}
		}
		hd.mu.Unlock()
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "get deny-selected screen")
		dig1, _ := r.json()["digest"].(string)
		r = admin.do("POST", base+"reply", map[string]any{"digest": dig1, "keys": []string{"up", "up", "enter"}})
		mustStatus(t, r, 200, "normal Deny->Allow Once navigation must succeed")

		// 1b. Scope widened Once -> Always between nav and Enter -> 409 menu_changed, NO Enter!
		denySelected2 := "step 2\n" + denySelected
		hd.mu.Lock()
		hd.sent = nil
		hd.screen = denySelected2
		hd.onKeys = func(keys []any) {
			if len(keys) == 2 && keys[0] == "up" {
				hd.screen = "step 2\n" + allowAlways
			}
		}
		hd.mu.Unlock()
		r = admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "get deny screen for escalation")
		dig2, _ := r.json()["digest"].(string)
		r = admin.do("POST", base+"reply", map[string]any{"digest": dig2, "keys": []string{"up", "up", "enter"}})
		mustStatus(t, r, 409, "Once->Always scope escalation must return 409")
		if r.code() != "menu_changed" {
			t.Fatalf("scope escalation code = %q, want menu_changed (%s)", r.code(), r.Body)
		}
		for _, call := range hd.typed() {
			if strings.Contains(fmt.Sprint(call["keys"]), "enter") {
				t.Fatalf("Enter MUST NOT be sent after scope escalation: %v", hd.typed())
			}
		}
	})

	// 2. Codex 0.172 trust prompt ("enter continue · esc back"): arrow navigation
	//    + Enter verified via convo.PressMenuEnter; cursor drift returns 409 menu_changed.
	t.Run("codex_trust_prompt_arrow_enter_and_drift", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "agent_status": "blocked"}},
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "status": "blocked"}},
		)
		base, _ := herdrReplyEnv(t, h, admin, hd)
		trustRaw, err := os.ReadFile(filepath.Join("testdata", "trust-screens", "codex-0.172-trust-after.txt"))
		if err != nil {
			t.Fatal(err)
		}
		trust1 := string(trustRaw)
		trust2 := strings.Replace(
			strings.Replace(trust1, "› 1. Trust and continue", "  1. Trust and continue", 1),
			"  2. Back to Agent Command Center", "› 2. Back to Agent Command Center", 1,
		)

		// Option 1 (already selected): ["enter"] verifies cursor on 1 and sends enter.
		hd.mu.Lock()
		hd.sent = nil
		hd.screen = trust1
		hd.onKeys = nil
		hd.mu.Unlock()
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "get codex trust screen")
		dig1, _ := r.json()["digest"].(string)
		r = admin.do("POST", base+"reply", map[string]any{"digest": dig1, "keys": []string{"enter"}})
		mustStatus(t, r, 200, "codex trust option 1 enter must succeed")

		// Option 2 ("down", "enter") when terminal ignores arrow (cursor stays on 1):
		// MUST return 409 menu_changed and NEVER send enter!
		trust1b := "step 2\n" + trust1
		hd.mu.Lock()
		hd.sent = nil
		hd.screen = trust1b
		hd.onKeys = nil // cursor does NOT move to 2!
		hd.mu.Unlock()
		r = admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "get codex trust screen for drift")
		dig2, _ := r.json()["digest"].(string)
		r = admin.do("POST", base+"reply", map[string]any{"digest": dig2, "keys": []string{"down", "enter"}})
		mustStatus(t, r, 409, "codex trust cursor drift must return 409")
		if r.code() != "menu_changed" {
			t.Fatalf("codex trust drift code = %q, want menu_changed (%s)", r.code(), r.Body)
		}
		for _, call := range hd.typed() {
			if strings.Contains(fmt.Sprint(call["keys"]), "enter") {
				t.Fatalf("Enter MUST NOT be sent when cursor failed to reach option 2: %v", hd.typed())
			}
		}

		// Option 2 when arrow moves cursor to 2: succeeds with 200!
		trust1c := "step 3\n" + trust1
		hd.mu.Lock()
		hd.sent = nil
		hd.screen = trust1c
		hd.onKeys = func(keys []any) {
			if len(keys) == 1 && keys[0] == "down" {
				hd.screen = "step 3\n" + trust2
			}
		}
		hd.mu.Unlock()
		r = admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "get codex trust screen for nav")
		dig3, _ := r.json()["digest"].(string)
		r = admin.do("POST", base+"reply", map[string]any{"digest": dig3, "keys": []string{"down", "enter"}})
		mustStatus(t, r, 200, "codex trust option 2 down+enter must succeed when cursor moves")
	})
}

func TestRound4DesignA_FailClosedMenuEnter(t *testing.T) {
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	defer func() { convo.MenuEnterRepaintPause = origPause }()

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "claude", "agent_status": "blocked"}},
		[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "claude", "status": "blocked"}},
	)
	base, _ := herdrReplyEnv(t, h, admin, hd)

	// 1. Unreadable screen (no menu parsed): MUST refuse with 409 menu_unreadable
	//    ("终端里的选项没读清，请在终端里操作") and send ZERO keys.
	hd.mu.Lock()
	hd.sent = nil
	hd.screen = "Claude is waiting...\n(half-rendered terminal output)\n"
	hd.onKeys = nil
	hd.mu.Unlock()
	r := admin.do("GET", base+"screen", nil)
	mustStatus(t, r, 200, "get unreadable screen")
	digUnreadable, _ := r.json()["digest"].(string)
	r = admin.do("POST", base+"reply", map[string]any{"digest": digUnreadable, "keys": []string{"down", "down", "enter"}, "choice": "No"})
	mustStatus(t, r, 409, "unreadable menu Enter must return 409")
	if r.code() != "menu_unreadable" {
		t.Fatalf("unreadable code = %q, want menu_unreadable (%s)", r.code(), r.Body)
	}
	if !strings.Contains(string(r.Body), "终端里的选项没读清，请在终端里操作") {
		t.Fatalf("unreadable body missing Chinese hint: %s", r.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("unreadable menu MUST NOT send any keys (not even arrows), sent: %v", hd.typed())
	}

	// 2. Narrow 60-col permanent-allow fixture: choice name mismatch MUST refuse
	//    with 409 menu_unreadable and send ZERO keys.
	narrowBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "menu-parity", "claude-narrow-60-permanent-allow.txt"))
	if err != nil {
		t.Fatal(err)
	}
	narrowScreen := string(narrowBytes)
	hd.mu.Lock()
	hd.sent = nil
	hd.screen = narrowScreen
	hd.onKeys = nil
	hd.mu.Unlock()
	r = admin.do("GET", base+"screen", nil)
	mustStatus(t, r, 200, "get narrow-60 screen")
	digNarrow, _ := r.json()["digest"].(string)
	// Frontend says user clicked "No", but keys=["enter"] would hit "Yes" -> MUST refuse!
	r = admin.do("POST", base+"reply", map[string]any{"digest": digNarrow, "keys": []string{"enter"}, "choice": "No"})
	mustStatus(t, r, 409, "choice mismatch must return 409")
	if r.code() != "menu_unreadable" || len(hd.typed()) != 0 {
		t.Fatalf("choice mismatch = (%q, typed=%v), want menu_unreadable with 0 keys sent", r.code(), hd.typed())
	}

	// 3. Narrow 60-col permanent-allow: clicking No (down, down, enter) when arrow
	//    drops (cursor stays on 1. Yes) -> MUST refuse Enter with 409 menu_changed.
	r = admin.do("POST", base+"reply", map[string]any{"digest": digNarrow, "keys": []string{"down", "down", "enter"}, "choice": "No"})
	mustStatus(t, r, 409, "dropped arrow on narrow-60 must return 409")
	if r.code() != "menu_changed" {
		t.Fatalf("dropped arrow code = %q, want menu_changed (%s)", r.code(), r.Body)
	}
	for _, call := range hd.typed() {
		if strings.Contains(fmt.Sprint(call["keys"]), "enter") {
			t.Fatalf("Enter MUST NOT be sent when cursor stayed on 1. Yes: %v", hd.typed())
		}
	}

	// 4. Narrow 60-col permanent-allow: cursor moves to 3. No -> succeeds with 200!
	narrowAtNo := strings.Replace(
		strings.Replace(narrowScreen, " ❯ 1. Yes", "   1. Yes", 1),
		"   3. No", " ❯ 3. No", 1,
	)
	hd.mu.Lock()
	hd.sent = nil
	hd.screen = "step-ok\n" + narrowScreen
	hd.onKeys = func(keys []any) {
		if len(keys) == 2 && keys[0] == "down" && keys[1] == "down" {
			hd.screen = "step-ok\n" + narrowAtNo
		}
	}
	hd.mu.Unlock()
	r = admin.do("GET", base+"screen", nil)
	mustStatus(t, r, 200, "get narrow-60 ok screen")
	digNarrowOK, _ := r.json()["digest"].(string)
	r = admin.do("POST", base+"reply", map[string]any{"digest": digNarrowOK, "keys": []string{"down", "down", "enter"}, "choice": "No"})
	mustStatus(t, r, 200, "narrow-60 No with verified cursor movement must succeed")
}

func TestRound4DesignB_StartupSuppressionAtNotifyTime(t *testing.T) {
	h := newHarness(t)
	sess := &term.Session{ID: "sess-design-b", OwnerID: 1, HostName: "devbox", Persistence: "herdr"}
	host := &store.Host{ID: 1, Name: "devbox"}
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sess.ID, rs)

	var sent []notify.Note
	notifyTimingMu.Lock()
	origSendAlert := sendAlertHook
	origTurnOutcome := turnOutcomeHook
	sendAlertHook = func(_ int64, n notify.Note) bool {
		sent = append(sent, n)
		return true
	}
	notifyTimingMu.Unlock()
	defer func() {
		notifyTimingMu.Lock()
		sendAlertHook = origSendAlert
		turnOutcomeHook = origTurnOutcome
		notifyTimingMu.Unlock()
		setStartupDoneProbeHook(nil)
	}()

	trustScreen := "  Folder access\n  /home/user/demo\n  Trust this folder?\n› 1. Trust and continue\n  2. Back to Agent Command Center\n  enter continue · esc back\n"
	idleScreen := "OpenAI Codex\n› \n"

	// 1. Live screen is STILL showing a startup prompt -> suppress Done alert, status stays idle.
	setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
		return trustScreen, 0, true
	})
	if !h.srv.shouldSuppressStartupDone(context.Background(), sess, herdr.Pane{ID: "w1:p1", Agent: "codex"}, turnOutcome{}) {
		t.Fatal("still-visible trust startup prompt must suppress Done")
	}

	// 2. Startup prompt closed, user pressed arrows (no user turn yet: checkedNoUser=true) ->
	//    suppress Done alert, status stays idle (no keystroke timing heuristic!).
	setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
		return idleScreen, -1, true
	})
	sent = nil
	rs.changed("w1:p1", herdr.StatusWorking, "")
	rs.changed("w1:p1", herdr.StatusDone, "")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p1", Agent: "codex", AgentStatus: herdr.StatusDone},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	time.Sleep(80 * time.Millisecond)
	if len(sent) != 0 {
		t.Fatalf("zero-user-turn startup done must NOT send alert, sent=%+v", sent)
	}
	cur, _ := rs.current("w1:p1")
	if !rs.isSuppressed("w1:p1", cur.n) {
		t.Fatal("zero-user-turn startup done must suppress round to idle")
	}

	// 3. Review #3: User pastes & submits first message 0.2s after answering trust prompt ->
	//    agent has a user turn (hasUserTurn=true) and screen is NOT a startup prompt ->
	//    Done notification MUST FIRE!
	setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
		return idleScreen, 1, true
	})
	notifyTimingMu.Lock()
	turnOutcomeHook = func(_ *term.Session, _ herdr.Transition, _ int64) (turnOutcome, bool) {
		return turnOutcome{said: "All done.", hasUserTurn: true}, true
	}
	notifyTimingMu.Unlock()
	sent = nil
	rs.changed("w1:p1", herdr.StatusWorking, "codex-s1")
	rs.changed("w1:p1", herdr.StatusDone, "codex-s1")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p1", Agent: "codex", AgentStatus: herdr.StatusDone, Label: "Demo"},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	eventually(t, "expected Done notification for real first user turn", func() bool {
		return len(sent) == 1 && sent[0].Kind == "done"
	})

	// 4. Review #6: Normal tool approval (even without session log) NEVER enters startup suppression.
	rs.changed("w1:p2", herdr.StatusBlocked, "")
	h.srv.setPaneWaitKind(sess.ID, "w1:p2", waitKindApprove)
	rs.changed("w1:p2", herdr.StatusWorking, "")
	rs.changed("w1:p2", herdr.StatusDone, "")
	sent = nil
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p2", Agent: "claude", AgentStatus: herdr.StatusDone, Label: "ToolTask"},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	eventually(t, "normal tool approval completion must fire Done alert", func() bool {
		return len(sent) == 1 && sent[0].Kind == "done"
	})
}

func TestRound4DesignC_DevinCanceledStreamAndTurnScopedCache(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	rawFixture, err := os.ReadFile(filepath.Join("testdata", "devin-canceled-stream.json"))
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "sessions.db")
	sid := "calm-ceramic"

	// Build real SQLite DB from sanitized devin-canceled-stream.json fixture.
	buildPy := `import sqlite3, json, sys
db, sid, fixture = sys.argv[1], sys.argv[2], sys.argv[3]
rows = json.load(open(fixture))
c = sqlite3.connect(db)
c.execute('create table sessions (id text primary key, title text, model text, agent_mode text, main_chain_id integer, metadata text)')
c.execute('create table message_nodes (row_id integer, session_id text, node_id integer, parent_node_id integer, created_at integer, metadata text, chat_message text)')
c.execute('insert into sessions values (?, ?, ?, ?, ?, ?)', (sid, 'Song porcelain', 'swe-2-1-medium', 'normal', 54, '{}'))
for r in rows:
    c.execute('insert into message_nodes values (?, ?, ?, ?, ?, ?, ?)', (r['row_id'], sid, r['node_id'], r['parent'], r['created_at'], r['metadata'], r['chat_message']))
c.commit()
`
	if out, err := exec.Command("python3", "-I", "-c", buildPy, dbPath, sid, filepath.Join("testdata", "devin-canceled-stream.json")).CombinedOutput(); err != nil {
		t.Fatalf("build devin fixture db failed: %v (%s)", err, out)
	}
	_ = rawFixture

	// 1. dvQueryScript + convo.Devin parses [Response interrupted by user] into
	//    [Request interrupted by user] note, Status=idle, LastCanceled=true bound to turn 1 user ID.
	qOut, err := exec.Command("python3", "-I", "-c", dvQueryScript, dbPath, "tail", sid, "50").CombinedOutput()
	if err != nil {
		t.Fatalf("dvQueryScript failed: %v (%s)", err, qOut)
	}
	rows, _, _, ok := dvRows(qOut)
	if !ok {
		t.Fatalf("dvRows failed: %s", qOut)
	}
	d := convo.NewDevin()
	d.Feed(rows.lines)
	if d.Status() != "idle" {
		t.Fatalf("Devin status after canceled stream = %q, want idle", d.Status())
	}
	wantUID1 := "11111111-1111-4111-8111-111111111151"
	if !d.LastCanceled() || d.LastUserID() != wantUID1 || d.CanceledUserID() != wantUID1 {
		t.Fatalf("Devin canceled stream state = (canceled=%v, uid=%q, cuid=%q), want (true, %q, %q)",
			d.LastCanceled(), d.LastUserID(), d.CanceledUserID(), wantUID1, wantUID1)
	}
	entries := d.Since(0)
	if len(entries) != 3 || entries[2].Role != convo.RoleNote || len(entries[2].Parts) == 0 || entries[2].Parts[0].Text != "[Request interrupted by user]" {
		t.Fatalf("expected [user, partial assistant, interrupted note], got %+v", entries)
	}

	// 2. dvTurnQueryScript detects turn 1 as interrupted with user_id=wantUID1.
	tOut, err := exec.Command("python3", "-I", "-c", dvTurnQueryScript, dbPath, sid).CombinedOutput()
	if err != nil {
		t.Fatalf("dvTurnQueryScript failed: %v (%s)", err, tOut)
	}
	var info1 devinTurnInfo
	if err := json.Unmarshal(bytes.TrimSpace(tOut), &info1); err != nil {
		t.Fatalf("unmarshal turn1: %v (%s)", err, tOut)
	}
	if !info1.OK || !info1.HasUser || !info1.Interrupted || info1.UserID != wantUID1 {
		t.Fatalf("turn1 info = %+v, want ok=true has_user=true interrupted=true user_id=%q", info1, wantUID1)
	}

	// 3. Review #4: Turn 2 starts and completes in DB while cached parser still holds
	//    turn 1's canceled state. Turn 2 MUST report interrupted=false, said="Finished turn 2!",
	//    and stale turn-1 cancel cache MUST NOT match turn 2's user ID!
	wantUID2 := "22222222-2222-4222-8222-222222222255"
	addTurn2Py := `import sqlite3, json, sys
db, sid, uid2 = sys.argv[1], sys.argv[2], sys.argv[3]
c = sqlite3.connect(db)
u2 = json.dumps({'message_id': uid2, 'role': 'user', 'content': 'Second task', 'metadata': {'is_user_input': True}})
a2 = json.dumps({'message_id': '22222222-2222-4222-8222-222222222256', 'role': 'assistant', 'content': 'Finished turn 2!', 'metadata': {'finish_reason': 'stop'}})
c.execute('insert into message_nodes values (1005, ?, 55, 54, 1700000200, "null", ?)', (sid, u2))
c.execute('insert into message_nodes values (1006, ?, 56, 55, 1700000205, "null", ?)', (sid, a2))
c.execute('update sessions set main_chain_id = 56 where id = ?', (sid,))
c.commit()
`
	if out, err := exec.Command("python3", "-I", "-c", addTurn2Py, dbPath, sid, wantUID2).CombinedOutput(); err != nil {
		t.Fatalf("append turn2 failed: %v (%s)", err, out)
	}
	tOut2, err := exec.Command("python3", "-I", "-c", dvTurnQueryScript, dbPath, sid).CombinedOutput()
	if err != nil {
		t.Fatalf("dvTurnQueryScript turn2 failed: %v (%s)", err, tOut2)
	}
	var info2 devinTurnInfo
	if err := json.Unmarshal(bytes.TrimSpace(tOut2), &info2); err != nil {
		t.Fatalf("unmarshal turn2: %v (%s)", err, tOut2)
	}
	if !info2.OK || !info2.HasUser || info2.Interrupted || info2.UserID != wantUID2 || info2.Said != "Finished turn 2!" {
		t.Fatalf("turn2 info = %+v, want ok=true has_user=true interrupted=false user_id=%q said='Finished turn 2!'", info2, wantUID2)
	}
	h := newHarness(t)
	st := h.srv.convos.get("sess-r4\x00w1:p1")
	defer st.done()
	st.agent = "devin"
	st.parser = d // still stale from turn 1!
	if h.srv.devinConvoLastCanceled("sess-r4", "w1:p1", info2.UserID) {
		t.Fatal("stale turn-1 cancel cache MUST NOT match turn 2's user ID")
	}
}

func TestRound4Fix1_SSHFallbackHoldsLockUntilRemoteEnds(t *testing.T) {
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	defer func() { convo.MenuEnterRepaintPause = origPause }()

	// golang.org/x/crypto/ssh's server mux auto-replies CHANNEL_CLOSE as soon
	// as it receives a client's CHANNEL_CLOSE. Interpose a TCP relay and freeze
	// client->server traffic after exec is accepted so the server truly does not
	// close the channel until we unfreeze it (matching sshd waiting on a child).
	sshSrv := testutil.StartSSHServer(t, "alice", "pass", t.TempDir())
	var holdUp atomic.Bool
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		relay := func(dst, src net.Conn, gate *atomic.Bool) {
			defer dst.Close()
			buf := make([]byte, 32<<10)
			for {
				n, rerr := src.Read(buf)
				for gate != nil && gate.Load() {
					time.Sleep(5 * time.Millisecond)
				}
				if n > 0 {
					if _, werr := dst.Write(buf[:n]); werr != nil {
						return
					}
				}
				if rerr != nil {
					return
				}
			}
		}
		for {
			in, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			out, derr := net.Dial("tcp", sshSrv.Addr.String())
			if derr != nil {
				_ = in.Close()
				return
			}
			go relay(out, in, &holdUp)
			go relay(in, out, nil)
		}
	}()

	remoteStarted := make(chan struct{}, 1)
	sshSrv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != "session" {
			return false
		}
		ch, reqs, aerr := nc.Accept()
		if aerr != nil {
			return true
		}
		go func() {
			for r := range reqs {
				switch r.Type {
				case "pty-req", "env", "window-change":
					if r.WantReply {
						_ = r.Reply(true, nil)
					}
				case "shell":
					_ = r.Reply(true, nil)
					_, _ = ch.Write([]byte("ready\r\n"))
					go io.Copy(io.Discard, ch)
				case "exec":
					// Freeze client->server BEFORE replying so client's CHANNEL_CLOSE
					// on ctx cancel does not reach the server until we unfreeze.
					holdUp.Store(true)
					_ = r.Reply(true, nil)
					select {
					case remoteStarted <- struct{}{}:
					default:
					}
					go io.Copy(io.Discard, ch)
				default:
					if r.WantReply {
						_ = r.Reply(false, nil)
					}
				}
			}
		}()
		return true
	})

	sshClient, err := ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial ssh via relay: %v", err)
	}
	t.Cleanup(func() {
		holdUp.Store(false)
		_ = sshClient.Close()
	})

	sess := newTestTermSession(t, 1, 1, "tmux", sshClient)
	srv := &Server{} // corrald == nil forces SSH fallback path

	ctx, cancel := context.WithCancel(context.Background())
	var released atomic.Bool
	doneCh := make(chan error, 1)
	go func() {
		_, rerr := srv.runGated(ctx, sess, gatedReq{
			Gate:     "reply:" + strings.Repeat("b", 64),
			Mode:     "tmux",
			Session:  "s1",
			Pane:     "%0",
			PID:      100,
			Start:    200,
			SID:      "11111111-1111-4111-8111-111111111111",
			Keys:     []string{"Down", "Enter"},
			MenuWant: "2. No",
			Release:  func() { released.Store(true) },
			What:     "reply",
		})
		doneCh <- rerr
	}()

	select {
	case <-remoteStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("remote nav SSH command never started")
	}
	// Cancel request while remote SSH channel is still open on host.
	cancel()
	select {
	case rerr := <-doneCh:
		if !errors.Is(rerr, context.Canceled) {
			t.Fatalf("runGated err = %v, want context.Canceled", rerr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runGated did not return after ctx cancel")
	}
	// Lock MUST STILL BE HELD while remote SSH channel remains open!
	time.Sleep(150 * time.Millisecond)
	if released.Load() {
		t.Fatal("SSH fallback released pane lock early while remote SSH channel was still running")
	}
	// Once remote channel closes, lock MUST be released promptly.
	holdUp.Store(false)
	eventually(t, "pane lock was not released after remote SSH channel ended", func() bool {
		return released.Load()
	})
}

func TestRound4Fix2_TmuxStartFailedClosedTrue(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	dir := t.TempDir()

	var scriptMode atomic.Int32 // 1=exit3 exited, 2=exit1 new-session failed, 3=exit4 kill failed, 4=EOF drop
	srv := h.sshServer(dir)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if !strings.Contains(cmd, "tmux new-session") {
			return nil
		}
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch scriptMode.Load() {
			case 1:
				_, _ = ch.Write([]byte("exited\ncommand not found: devin\n"))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{3}))
			case 2:
				_, _ = ch.Write([]byte("duplicate session: demo\n"))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{1}))
			case 3:
				_, _ = ch.Write([]byte("exited\nboom\n"))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{4}))
			case 4:
				// Drop channel without exit-status -> Ended=false (uncertain).
				return
			}
		}
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "tmuxbox", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "tmux",
	})
	mustStatus(t, r, 201, "create tmux host")
	hostID := int64(r.json()["id"].(float64))
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open tmux session")
	sessID := r.json()["id"].(string)

	callNew := func(mode int32, key string) resp {
		scriptMode.Store(mode)
		return admin.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir": dir, "kind": "claude", "label": "demo", "key": key,
		})
	}

	// 1. Immediate exit with session cleaned up (exit 3 + "exited") -> 422 start_failed with closed: true.
	r1 := callNew(1, "key-tmux-exit3-0001")
	mustStatus(t, r1, 422, "tmux immediate exit cleaned up")
	extra1, _ := r1.json()["extra"].(map[string]any)
	if r1.code() != "start_failed" || extra1["closed"] != true {
		t.Fatalf("exit3 exited: code=%q extra=%v, want start_failed & closed=true", r1.code(), extra1)
	}

	// 2. tmux new-session itself failed (exit 1) -> 422 start_failed with closed: true.
	r2 := callNew(2, "key-tmux-exit1-0002")
	mustStatus(t, r2, 422, "tmux new-session failed")
	extra2, _ := r2.json()["extra"].(map[string]any)
	if r2.code() != "start_failed" || extra2["closed"] != true {
		t.Fatalf("exit1 new-session failed: code=%q extra=%v, want start_failed & closed=true", r2.code(), extra2)
	}

	// 3. tmux kill-session failed (exit 4) -> 422 start_failed with closed: false.
	r3 := callNew(3, "key-tmux-exit4-0003")
	mustStatus(t, r3, 422, "tmux kill failed")
	extra3, _ := r3.json()["extra"].(map[string]any)
	if r3.code() != "start_failed" || extra3["closed"] != false {
		t.Fatalf("exit4 kill failed: code=%q extra=%v, want start_failed & closed=false", r3.code(), extra3)
	}

	// 4. SSH channel dropped without exit-status (uncertain) -> 422 start_failed WITHOUT closed: true.
	r4 := callNew(4, "key-tmux-drop-0004")
	mustStatus(t, r4, 422, "tmux ssh drop uncertain")
	extra4, _ := r4.json()["extra"].(map[string]any)
	if r4.code() != "start_failed" || (extra4 != nil && extra4["closed"] == true) {
		t.Fatalf("ssh drop uncertain: code=%q extra=%v, want start_failed without closed=true", r4.code(), extra4)
	}
}
