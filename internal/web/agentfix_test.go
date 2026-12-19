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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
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

	rs := newSeenRounds(nil, nil)
	rs.changed("w1:p1", herdr.StatusWorking, bgSid1)
	rs.changed("w1:p1", herdr.StatusDone, bgSid1)
	cur, _ := rs.current("w1:p1")

	f := &fakeTails{recs: map[string]bgRecord{bgSid1: rec}}
	p := newBgProber(f.read)
	p.setOnInterrupt(func(pane string, round int64, ev doneDecisionEvidence) {
		if ev.allowedFor(round) {
			rs.markInterruptedRound(pane, round, false)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go p.run(ctx)
	p.consider("w1:p1", "claude", herdr.StatusDone, bgSid1, cur.n)
	p.await(ctx, "w1:p1", cur.n)
	if !p.interrupted("w1:p1", cur.n) {
		t.Fatal("bgProber.interrupted must return true for live-probed interrupted round")
	}
	sum := rs.withSeen(herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Session: bgSid1, Status: herdr.StatusDone, Round: cur.n}},
	}}})
	p.decorate(&sum)
	ag := sum.Workspaces[0].Agents[0]
	if ag.Status != herdr.StatusIdle || !ag.Interrupted {
		t.Fatalf("interrupted claude status via whitelist gate = (%q, interrupted=%v), want (idle, true)", ag.Status, ag.Interrupted)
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
	// A. Startup suppression via suppressDoneRound downgrades "done" to "idle" without setting Interrupted.
	r := newSeenRounds(nil, nil)
	r.changed("w1:p1", herdr.StatusBlocked, "")
	r.changed("w1:p1", herdr.StatusDone, "")
	cur, ok := r.current("w1:p1")
	if !ok || !r.suppressDoneRound("w1:p1", cur.n) || !r.isSuppressed("w1:p1", cur.n) {
		t.Fatalf("startup done suppressed via suppressDoneRound: cur=%+v", cur)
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
	cur3w, _ := r.current("w1:p3")
	if !r.markInterruptedRound("w1:p3", cur3w.n, true) {
		t.Fatal("armNext on active working round must succeed")
	}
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
		if !h.srv.mayMarkRoundInterrupted(sess.ID, "w1:p1", cur.n, doneDecisionEvidence{LiveRead: true, Complete: true, Positive: true, Round: cur.n, Source: "test"}) {
			t.Fatal("mayMarkRoundInterrupted must accept live complete evidence bound to current round")
		}
		if !rs.isSuppressed("w1:p1", cur.n) {
			t.Fatal("mayMarkRoundInterrupted must suppress current done round so status stays idle")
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

		// 1a. Phase A: Devin approval cards are read-only (A+) and /reply is
		// unconditionally refused with 409 approval_terminal_only (0 keys).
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
		if ro, _ := r.json()["approval_readonly"].(bool); !ro {
			t.Fatalf("devin screen must set approval_readonly=true, got %v", r.json()["approval_readonly"])
		}
		dig1, _ := r.json()["digest"].(string)
		r = admin.do("POST", base+"reply", map[string]any{"digest": dig1, "keys": []string{"up", "up", "enter"}})
		mustStatus(t, r, 409, "devin approval reply must refuse in phase A")
		if r.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
			t.Fatalf("devin reply = (%q, typed=%v), want %s and 0 keys", r.code(), hd.typed(), errCodeApprovalTerminalOnly)
		}

		// 1b. Scope-escalation screen is likewise read-only and refused with 0 keys.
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
		mustStatus(t, r, 409, "devin escalation reply must return 409")
		if r.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
			t.Fatalf("devin escalation reply = (%q, typed=%v), want %s and 0 keys", r.code(), hd.typed(), errCodeApprovalTerminalOnly)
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
	//    and send ZERO keys.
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
	if r.code() != "menu_unreadable" && r.code() != errCodeApprovalTerminalOnly && r.code() != "screen_not_ready" {
		t.Fatalf("unreadable code = %q, want menu_unreadable/approval_terminal_only/screen_not_ready (%s)", r.code(), r.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("unreadable menu MUST NOT send any keys (not even arrows), sent: %v", hd.typed())
	}

	// 2. Narrow 60-col permanent-allow fixture: choice name mismatch MUST refuse
	//    with 409 menu_unreadable and send ZERO keys.
	const narrowSID = "aaaaaaaa-1111-4111-8111-111111111199"
	const narrowLog = "/home/demo/.claude/projects/-work/" + narrowSID + ".jsonl"
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{
			probed:        true,
			scanAt:        time.Now(),
			bootID:        "11111111-1111-4111-8111-111111111111",
			btime:         1700000000,
			hz:            100,
			fgClaudeCount: 1,
			fgClaude:      &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: narrowSID, log: narrowLog, herdrPane: pane, herdrSocket: sock},
			logBytes:      []byte(`{"type":"assistant","cwd":"/home/demo/projects/corral-gateway","message":{"content":[{"type":"tool_use","id":"toolu_narrow","name":"Bash","input":{"command":"touch /home/demo/projects/corral-gateway/internal/web/\nhandlers/out.txt","description":"Create output file"}}]}}` + "\n"),
			logOK:         true,
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})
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
	instNarrow, _ := r.json()["instance_id"].(string)
	if instNarrow == "" {
		instNarrow = "toolu_narrow"
	}
	// Frontend says user clicked "No", but keys=["enter"] would hit "Yes" -> MUST refuse!
	r = admin.do("POST", base+"reply", map[string]any{"digest": digNarrow, "instance_id": instNarrow, "keys": []string{"enter"}, "choice": "No"})
	mustStatus(t, r, 409, "choice mismatch must return 409")
	if (r.code() != "menu_unreadable" && r.code() != "menu_changed" && r.code() != "screen_not_ready") || len(hd.typed()) != 0 {
		t.Fatalf("choice mismatch = (%q, typed=%v), want menu_unreadable/menu_changed/screen_not_ready with 0 keys sent", r.code(), hd.typed())
	}

	// 3. Narrow 60-col permanent-allow: clicking No (down, down, enter) when arrow
	//    drops (cursor stays on 1. Yes) -> MUST refuse Enter with 409.
	r = admin.do("POST", base+"reply", map[string]any{"digest": digNarrow, "instance_id": instNarrow, "keys": []string{"down", "down", "enter"}, "choice": "No"})
	mustStatus(t, r, 409, "dropped arrow on narrow-60 must return 409")
	if r.code() != "menu_changed" && r.code() != "screen_not_ready" {
		t.Fatalf("dropped arrow code = %q, want menu_changed or screen_not_ready (%s)", r.code(), r.Body)
	}
	for _, call := range hd.typed() {
		if strings.Contains(fmt.Sprint(call["keys"]), "enter") {
			t.Fatalf("Enter MUST NOT be sent when cursor stayed on 1. Yes: %v", hd.typed())
		}
	}

	// 4. Verified 3-option approval menu: cursor moves to 3. No -> succeeds with 200!
	threeOptScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		" Bash command",
		"",
		"   touch /home/demo/projects/corral-gateway/internal/web/handlers/out.txt",
		"   Create output file",
		"",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. Yes, and always allow access to /home/demo/projects/corral-gateway/internal/web/handlers",
		"   3. No",
		"",
		" Esc to cancel · Tab to amend · ctrl+e to explain",
	}, "\n")
	threeOptAtNo := strings.Replace(
		strings.Replace(threeOptScreen, " ❯ 1. Yes", "   1. Yes", 1),
		"   3. No", " ❯ 3. No", 1,
	)
	hd.mu.Lock()
	hd.sent = nil
	hd.screen = threeOptScreen
	hd.onKeys = func(keys []any) {
		if len(keys) == 2 && keys[0] == "down" && keys[1] == "down" {
			hd.screen = threeOptAtNo
		}
	}
	hd.mu.Unlock()
	r = admin.do("GET", base+"screen", nil)
	mustStatus(t, r, 200, "get 3-option ok screen")
	digNarrowOK, _ := r.json()["digest"].(string)
	instNarrowOK, _ := r.json()["instance_id"].(string)
	if instNarrowOK == "" {
		t.Fatalf("expected instance_id on 3-option ok screen, got %+v", r.json())
	}
	r = admin.do("POST", base+"reply", map[string]any{"digest": digNarrowOK, "instance_id": instNarrowOK, "keys": []string{"down", "down", "enter"}, "choice": "No"})
	mustStatus(t, r, 200, "3-option No with verified cursor movement must succeed")
}

func TestRound4DesignB_StartupSuppressionAtNotifyTime(t *testing.T) {
	h := newHarness(t)
	h.srv.doneSettleDelay = 20 * time.Millisecond
	sess := &term.Session{ID: "sess-design-b", OwnerID: 1, HostName: "devbox", Persistence: "herdr"}
	host := &store.Host{ID: 1, Name: "devbox"}
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sess.ID, rs)

	var sentMu sync.Mutex
	var sent []notify.Note
	clearSent := func() {
		sentMu.Lock()
		sent = nil
		sentMu.Unlock()
	}
	snapshotSent := func() []notify.Note {
		sentMu.Lock()
		cp := append([]notify.Note(nil), sent...)
		sentMu.Unlock()
		return cp
	}
	notifyTimingMu.Lock()
	origSendAlert := sendAlertHook
	origTurnOutcome := turnOutcomeHook
	sendAlertHook = func(_ int64, n notify.Note) bool {
		sentMu.Lock()
		sent = append(sent, n)
		sentMu.Unlock()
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
	clearSent()
	rs.changed("w1:p1", herdr.StatusWorking, "")
	rs.changed("w1:p1", herdr.StatusDone, "")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p1", Agent: "codex", AgentStatus: herdr.StatusDone},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	time.Sleep(80 * time.Millisecond)
	if got := snapshotSent(); len(got) != 0 {
		t.Fatalf("zero-user-turn startup done must NOT send alert, sent=%+v", got)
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
	clearSent()
	rs.changed("w1:p1", herdr.StatusWorking, "codex-s1")
	rs.changed("w1:p1", herdr.StatusDone, "codex-s1")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p1", Agent: "codex", AgentStatus: herdr.StatusDone, Label: "Demo"},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	eventually(t, "expected Done notification for real first user turn", func() bool {
		got := snapshotSent()
		return len(got) == 1 && got[0].Kind == "done"
	})

	// 4. Review #6: Normal tool approval (even without session log) NEVER enters startup suppression.
	rs.changed("w1:p2", herdr.StatusBlocked, "")
	h.srv.setPaneWaitKind(sess.ID, "w1:p2", waitKindApprove)
	rs.changed("w1:p2", herdr.StatusWorking, "")
	rs.changed("w1:p2", herdr.StatusDone, "")
	clearSent()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p2", Agent: "claude", AgentStatus: herdr.StatusDone, Label: "ToolTask"},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	eventually(t, "normal tool approval completion must fire Done alert", func() bool {
		got := snapshotSent()
		return len(got) == 1 && got[0].Kind == "done"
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
	h := newHarness(t, func(c *config.Config) {
		c.ExitedAgents = false
	})
	admin := h.admin()
	dir := t.TempDir()

	var scriptMode atomic.Int32 // 1=exit3 exited, 2=exit1 new-session failed, 3=exit4 kill failed, 4=EOF drop
	srv := h.sshServer(dir)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if !strings.Contains(cmd, "tcmd new-session") {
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

func TestRound5Item1_CodexUncertainBindingDoesNotSuppressDone(t *testing.T) {
	sshSrv := testutil.StartSSHServer(t, "alice", "pass", t.TempDir())
	var scanOut atomic.Value
	var tailOut atomic.Value
	scanOut.Store("")
	tailOut.Store("")
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "tail -c ") {
				_, _ = ch.Write([]byte(tailOut.Load().(string)))
			} else {
				_, _ = ch.Write([]byte(scanOut.Load().(string)))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial ssh: %v", err)
	}
	t.Cleanup(func() { _ = sshClient.Close() })

	h := newHarness(t)
	h.srv.doneSettleDelay = 20 * time.Millisecond
	sess := newTestTermSession(t, 1, 1, "herdr", sshClient)
	sess.Persistence = "herdr"
	h.srv.herdrSocks.set(sess.ID, "/tmp/test-herdr.sock")
	pane := herdr.Pane{ID: "w1:p1", Agent: "codex", Title: "demo", AgentStatus: herdr.StatusDone}

	// Build a real 17-field codexPanesScript record:
	// [0]pane [1]pid [2]start [3]started [4]cwd [5]thread [6]path [7]name
	// [8]title [9]first [10]fg [11]fresh [12]src [13]unexplained [14]via
	// [15]same_name [16]title_now
	makeRec := func(thread, path, fresh, src, unexplained string) string {
		fields := []string{
			"w1:p1", "1234", "5678", "1700000000000", "/home/alice/demo",
			thread, path, "", "", "",
			"1", fresh, src, unexplained, "", "0", "\x02",
		}
		return strings.Join(fields, "\x1f") + "\x00"
	}

	// 1. Review #1 repro: daemon Codex, unnamed thread, Fresh=false, Src="db",
	//    has real thread UUID & rollout path, no cached convo -> codexPaneSure rejects.
	//    Binding is UNCERTAIN -> checkedNoUser MUST be false and Done MUST NOT be suppressed!
	tid := "11111111-1111-4111-8111-111111111111"
	logPath := "/home/alice/.codex/sessions/2026/01/01/rollout-2026-01-01T00-00-00-" + tid + ".jsonl"
	scanOut.Store(makeRec(tid, logPath, "0", "db", "0"))
	out1 := h.srv.codexTurnOutcomeForPane(sess, pane, 2)
	if out1.checkedNoUser || out1.noUserEv.allowedFor(2) {
		t.Fatalf("uncertain daemon Codex binding must NOT set checkedNoUser/noUserEv: %+v", out1)
	}
	setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
		return "OpenAI Codex\n› \n", 0, true
	})
	defer setStartupDoneProbeHook(nil)
	if h.srv.shouldSuppressStartupDone(context.Background(), sess, pane, out1) {
		t.Fatal("uncertain daemon Codex binding MUST NOT suppress Done notification")
	}

	// 2. Confirmed fresh Codex (Fresh=true, no thread/log, unexplained=0) ->
	//    checkedNoUser=true so startup skip does not flash Done.
	h.srv.codexPanes.forget(sess.ID)
	scanOut.Store(makeRec("", "", "1", "", "0"))
	out2 := h.srv.codexTurnOutcomeForPane(sess, pane, 2)
	if !out2.checkedNoUser || !out2.noUserEv.allowedFor(2) {
		t.Fatalf("confirmed live fresh Codex with no conversation must set checkedNoUser & valid noUserEv: %+v", out2)
	}
	if !h.srv.shouldSuppressStartupDone(context.Background(), sess, pane, out2) {
		t.Fatal("confirmed fresh Codex with zero user turns must suppress startup Done")
	}

	// 3. Bound Codex log (Src="fd") whose 64 KiB tail is truncated and contains no
	//    user_message record -> uncertain -> checkedNoUser MUST be false.
	h.srv.codexPanes.forget(sess.ID)
	scanOut.Store(makeRec(tid, logPath, "0", "fd", "0"))
	// Fill >= saidCodexTail bytes of non-user tool output lines so tail is truncated.
	padLine := `{"type":"event_msg","payload":{"type":"agent_reasoning","text":"` + strings.Repeat("x", 1000) + `"}}` + "\n"
	tailOut.Store(strings.Repeat(padLine, (saidCodexTail/len(padLine))+2))
	out3 := h.srv.codexTurnOutcomeForPane(sess, pane, 2)
	if out3.checkedNoUser || out3.noUserEv.allowedFor(2) {
		t.Fatalf("truncated 64KiB Codex tail must NOT set checkedNoUser/noUserEv: %+v", out3)
	}
}

func TestRound5Item1_DevinCompactionSummarizedFromAndIncompleteWalk(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "sessions.db")

	// Build a real-format Devin SQLite DB with four sessions:
	//  - s-compacted: user(1) -> asst(2) <-[summarized_from]- summary(3, parent=NULL) -> asst(4)
	//  - s-broken-sf: summary(3, parent=NULL, summarized_from=999 missing) -> asst(4)
	//  - s-broken-parent: asst(4, parent=888 missing)
	//  - s-empty: main_chain_id=NULL (truly no messages yet)
	buildPy := `import sqlite3, json, sys
db = sys.argv[1]
c = sqlite3.connect(db)
c.execute('create table sessions (id text primary key, title text, model text, agent_mode text, main_chain_id integer, metadata text)')
c.execute('create table message_nodes (row_id integer, session_id text, node_id integer, parent_node_id integer, created_at integer, metadata text, chat_message text)')

u1 = json.dumps({'message_id': 'u-comp-1', 'role': 'user', 'content': 'Refactor storage layer', 'metadata': {'is_user_input': True}})
a2 = json.dumps({'message_id': 'a-comp-2', 'role': 'assistant', 'content': 'Reading files...', 'metadata': {}})
s3 = json.dumps({'message_id': 's-comp-3', 'role': 'system', 'content': 'Compacted summary of earlier work', 'metadata': {}})
a4 = json.dumps({'message_id': 'a-comp-4', 'role': 'assistant', 'content': 'Compacted turn finished!', 'metadata': {'finish_reason': 'stop'}})

# 1. Valid compaction chain
c.execute('insert into sessions values (?, ?, ?, ?, ?, ?)', ('s-compacted', 'Compacted', 'swe-2-1-medium', 'normal', 4, '{}'))
c.execute('insert into message_nodes values (1, ?, 1, NULL, 100, "null", ?)', ('s-compacted', u1))
c.execute('insert into message_nodes values (2, ?, 2, 1, 101, "null", ?)', ('s-compacted', a2))
c.execute('insert into message_nodes values (3, ?, 3, NULL, 102, ?, ?)', ('s-compacted', json.dumps({'summarized_from': 2}), s3))
c.execute('insert into message_nodes values (4, ?, 4, 3, 103, "null", ?)', ('s-compacted', a4))

# 2. Broken summarized_from pointing to missing node 999
c.execute('insert into sessions values (?, ?, ?, ?, ?, ?)', ('s-broken-sf', 'BrokenSF', 'swe-2-1-medium', 'normal', 4, '{}'))
c.execute('insert into message_nodes values (10, ?, 3, NULL, 102, ?, ?)', ('s-broken-sf', json.dumps({'summarized_from': 999}), s3))
c.execute('insert into message_nodes values (11, ?, 4, 3, 103, "null", ?)', ('s-broken-sf', a4))

# 3. Broken parent_node_id pointing to missing node 888
c.execute('insert into sessions values (?, ?, ?, ?, ?, ?)', ('s-broken-parent', 'BrokenParent', 'swe-2-1-medium', 'normal', 4, '{}'))
c.execute('insert into message_nodes values (20, ?, 4, 888, 103, "null", ?)', ('s-broken-parent', a4))

# 4. Brand-new empty session (main_chain_id = NULL)
c.execute('insert into sessions values (?, ?, ?, ?, ?, ?)', ('s-empty', 'Empty', 'swe-2-1-medium', 'normal', None, '{}'))

c.commit()
`
	if out, err := exec.Command("python3", "-I", "-c", buildPy, dbPath).CombinedOutput(); err != nil {
		t.Fatalf("build devin compaction db failed: %v (%s)", err, out)
	}

	runTurn := func(sid string) devinTurnInfo {
		t.Helper()
		out, err := exec.Command("python3", "-I", "-c", dvTurnQueryScript, dbPath, sid).CombinedOutput()
		if err != nil {
			t.Fatalf("dvTurnQueryScript(%s) failed: %v (%s)", sid, err, out)
		}
		var info devinTurnInfo
		if err := json.Unmarshal(bytes.TrimSpace(out), &info); err != nil {
			t.Fatalf("unmarshal(%s): %v (%s)", sid, err, out)
		}
		return info
	}

	// 1. Valid compaction: dvTurnQueryScript MUST follow summarized_from, matching
	//    convo.Devin.HasUserTurn()==true, and return has_user=true & said.
	qOut, err := exec.Command("python3", "-I", "-c", dvQueryScript, dbPath, "tail", "s-compacted", "50").CombinedOutput()
	if err != nil {
		t.Fatalf("dvQueryScript failed: %v (%s)", err, qOut)
	}
	rows, _, _, ok := dvRows(qOut)
	if !ok {
		t.Fatalf("dvRows failed: %s", qOut)
	}
	d := convo.NewDevin()
	d.Feed(rows.lines)
	if !d.HasUserTurn() {
		t.Fatal("expected convo.Devin.HasUserTurn()==true on compacted chain")
	}
	infoComp := runTurn("s-compacted")
	if !infoComp.OK || !infoComp.Complete || !infoComp.HasUser || infoComp.UserID != "u-comp-1" || infoComp.Said != "Compacted turn finished!" {
		t.Fatalf("compacted turn info = %+v, want ok=true complete=true has_user=true user_id=u-comp-1 said='Compacted turn finished!'", infoComp)
	}

	// 2. Broken summarized_from: complete MUST be false, has_user=false, said preserved ->
	//    devinTurnOutcomeForPane treats as uncertain (checkedNoUser=false) and NEVER suppresses!
	infoBrokenSF := runTurn("s-broken-sf")
	if !infoBrokenSF.OK || infoBrokenSF.Complete || infoBrokenSF.HasUser || infoBrokenSF.Said != "Compacted turn finished!" {
		t.Fatalf("broken summarized_from info = %+v, want ok=true complete=false has_user=false said preserved", infoBrokenSF)
	}

	// 3. Broken parent_node_id: complete MUST be false -> uncertain, NEVER suppresses!
	infoBrokenP := runTurn("s-broken-parent")
	if !infoBrokenP.OK || infoBrokenP.Complete || infoBrokenP.HasUser {
		t.Fatalf("broken parent info = %+v, want ok=true complete=false has_user=false", infoBrokenP)
	}

	// 4. Empty brand-new session: complete=true, has_user=false -> suppresses startup Done.
	infoEmpty := runTurn("s-empty")
	if !infoEmpty.OK || !infoEmpty.Complete || infoEmpty.HasUser {
		t.Fatalf("empty session info = %+v, want ok=true complete=true has_user=false", infoEmpty)
	}

	// Verify end-to-end through devinTurnOutcomeForPane + shouldSuppressStartupDone for s-broken-sf.
	sshSrv := testutil.StartSSHServer(t, "alice", "pass", dir)
	sshSrv.HandleExec(testutil.ShellExec(dir, func(cmd string) bool { return strings.HasPrefix(cmd, "sh -c ") }))
	sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial ssh: %v", err)
	}
	t.Cleanup(func() { _ = sshClient.Close() })

	h := newHarness(t)
	h.srv.doneSettleDelay = 20 * time.Millisecond
	sess := newTestTermSession(t, 1, 1, "herdr", sshClient)
	sess.Persistence = "herdr"
	stDv := h.srv.convos.get(sess.ID + "\x00w1:p1")
	stDv.agent = "devin"
	stDv.sid = "s-broken-sf"
	stDv.log = dbPath
	setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
		return "Devin\n› \n", 0, true
	})
	defer setStartupDoneProbeHook(nil)

	pane := herdr.Pane{ID: "w1:p1", Agent: "devin", AgentStatus: herdr.StatusDone}
	outcome := h.srv.devinTurnOutcomeForPane(sess, pane, 2)
	if outcome.checkedNoUser {
		t.Fatalf("broken summarized_from must NOT set checkedNoUser=true: %+v", outcome)
	}
	if h.srv.shouldSuppressStartupDone(context.Background(), sess, pane, outcome) {
		t.Fatal("broken summarized_from MUST NOT suppress Done notification")
	}
}

func TestRound5Item2_StartupSuppressionStructuredCardsOnlyAndNeverOverridesUserTurn(t *testing.T) {
	h := newHarness(t)
	sess := &term.Session{ID: "sess-r5-item2", OwnerID: 1, HostName: "devbox", Persistence: "herdr"}
	defer setStartupDoneProbeHook(nil)

	// 1. Review #4 repro: normal assistant reply ending in "Do you trust this folder?"
	//    above an empty Codex input prompt (no startup menu) MUST NOT be classified
	//    as a startup prompt, even when user-turn state is unknown.
	proseScreen := strings.Join([]string{
		"• The configuration is ready. Do you trust this folder?",
		"",
		"› ",
		"  gpt-5.4 · 95% left · ~/demo",
	}, "\n")
	if isStartupPromptScreen("codex", proseScreen) {
		t.Fatal("normal assistant prose containing 'Do you trust this folder?' must NOT match isStartupPromptScreen")
	}
	setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
		return proseScreen, 0, true
	})
	pane := herdr.Pane{ID: "w1:p1", Agent: "codex", AgentStatus: herdr.StatusDone}
	if h.srv.shouldSuppressStartupDone(context.Background(), sess, pane, turnOutcome{}) {
		t.Fatal("normal assistant prose ending with trust question must NOT suppress Done (even with empty outcome)")
	}
	if h.srv.shouldSuppressStartupDone(context.Background(), sess, pane, turnOutcome{hasUserTurn: true}) {
		t.Fatal("normal assistant prose with hasUserTurn=true must NOT suppress Done")
	}

	// 2. Real structured startup cards (trust, update, relogin) DO match when no user turn yet.
	codexTrust := "  Folder access\n  /home/user/demo\n  Trust this folder?\n› 1. Trust and continue\n  2. Back to Agent Command Center\n  enter continue · esc back\n"
	codexUpdate := "✨ Update available! 0.172.0 -> 0.173.0\n› 1. Update now (runs npm install -g @openai/codex)\n  2. Skip\n  3. Skip until next version\n"
	agyTrust := "Do you trust the contents of this project?\n\n> Yes, I trust this folder\n  No, exit\n\n↑/↓ Navigate · enter Confirm\n"
	for name, scr := range map[string]string{
		"codex-trust":  codexTrust,
		"codex-update": codexUpdate,
		"agy-trust":    agyTrust,
	} {
		if !isStartupPromptScreen("codex", scr) {
			t.Fatalf("%s must match isStartupPromptScreen", name)
		}
		setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
			return scr, 0, true
		})
		if !h.srv.shouldSuppressStartupDone(context.Background(), sess, pane, turnOutcome{}) {
			t.Fatalf("%s with zero user turns must suppress startup Done", name)
		}
		// 3. Once a user turn already exists (outcome.hasUserTurn OR cached convo),
		//    NO startup check may override it!
		if h.srv.shouldSuppressStartupDone(context.Background(), sess, pane, turnOutcome{hasUserTurn: true}) {
			t.Fatalf("%s must NOT override existing outcome.hasUserTurn=true", name)
		}
	}

	// Verify cached conversation user turn also cannot be overridden by a startup screen.
	st := h.srv.convos.get(sess.ID + "\x00" + pane.ID)
	c := convo.NewClaude()
	c.Feed([]byte(`{"type":"user","uuid":"u1","message":{"role":"user","content":"hello"}}` + "\n"))
	st.agent = "claude"
	st.parser = c
	setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
		return codexTrust, 0, true
	})
	if h.srv.shouldSuppressStartupDone(context.Background(), sess, pane, turnOutcome{}) {
		t.Fatal("existing user turn in cached conversation MUST NOT be overridden by startup screen check")
	}
}

func TestRound5Item3_StaleInterruptProbeDiscardedOnNewRound(t *testing.T) {
	h := newHarness(t)
	h.srv.doneSettleDelay = 20 * time.Millisecond
	sess := &term.Session{ID: "sess-r5-item3", OwnerID: 1, HostName: "devbox", Persistence: "herdr"}
	host := &store.Host{ID: 1, Name: "devbox"}
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sess.ID, rs)

	// Real-format Codex rollout JSONL for interrupted round 2 vs completed round 4.
	interruptedCodex := codexTurnOutcome([]byte(strings.Join([]string{
		`{"type":"event_msg","payload":{"type":"user_message","message":"Long task"}}`,
		`{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`,
	}, "\n") + "\n"))
	if !interruptedCodex.interrupted {
		t.Fatalf("expected real Codex turn_aborted(interrupted) to parse as interrupted=true: %+v", interruptedCodex)
	}
	completedCodex := codexTurnOutcome([]byte(strings.Join([]string{
		`{"type":"event_msg","payload":{"type":"user_message","message":"Quick fix"}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"Turn 4 finished cleanly"}}`,
	}, "\n") + "\n"))
	if completedCodex.interrupted || completedCodex.said != "Turn 4 finished cleanly" {
		t.Fatalf("expected real Codex task_complete to parse cleanly: %+v", completedCodex)
	}

	var sentMu sync.Mutex
	var sent []notify.Note
	r2ProbeStarted := make(chan struct{}, 1)
	releaseR2Probe := make(chan struct{})
	r2ProbeDone := make(chan struct{}, 1)

	notifyTimingMu.Lock()
	origSendAlert := sendAlertHook
	origTurnOutcome := turnOutcomeHook
	sendAlertHook = func(_ int64, n notify.Note) bool {
		sentMu.Lock()
		sent = append(sent, n)
		sentMu.Unlock()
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
	setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
		return "OpenAI Codex\n› \n", 0, true
	})

	// Round 1 (working) -> Round 2 (done, interrupted).
	rs.changed("w1:p1", herdr.StatusWorking, "codex-s1")
	rs.changed("w1:p1", herdr.StatusDone, "codex-s1")
	r2Cur, _ := rs.current("w1:p1")
	round2 := r2Cur.n

	notifyTimingMu.Lock()
	turnOutcomeHook = func(_ *term.Session, _ herdr.Transition, round int64) (turnOutcome, bool) {
		if round == round2 {
			select {
			case r2ProbeStarted <- struct{}{}:
			default:
			}
			<-releaseR2Probe
			defer func() {
				select {
				case r2ProbeDone <- struct{}{}:
				default:
				}
			}()
			return interruptedCodex, true
		}
		return completedCodex, true
	}
	notifyTimingMu.Unlock()

	// Kick off round 2's notification goroutine (blocks in turnOutcomeHook).
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p1", Agent: "codex", AgentStatus: herdr.StatusDone, Label: "Demo"},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	select {
	case <-r2ProbeStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("round 2 probe never started")
	}

	// Meanwhile, pane starts Round 3 (working) and completes Round 4 (done)!
	rs.changed("w1:p1", herdr.StatusWorking, "codex-s1")
	rs.changed("w1:p1", herdr.StatusDone, "codex-s1")
	r4Cur, _ := rs.current("w1:p1")
	round4 := r4Cur.n
	if round4 == round2 {
		t.Fatalf("expected round4 (%d) != round2 (%d)", round4, round2)
	}

	// Release stale round 2 interrupted probe BEFORE round 4's transition fires
	// (the exact race from Review #2 where stale round 2 used to corrupt round 4
	// before round 4 even checked isPaneDoneSuppressed!).
	close(releaseR2Probe)
	select {
	case <-r2ProbeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("round 2 probe did not finish")
	}
	time.Sleep(40 * time.Millisecond)

	// Stale round 2 probe MUST have been discarded: round 4 MUST NOT be suppressed or interrupted!
	if rs.isSuppressed("w1:p1", round4) {
		t.Fatalf("stale round %d interrupt probe MUST NOT suppress round %d", round2, round4)
	}
	sumBefore := rs.withSeen(herdrSummary{
		Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{PaneID: "w1:p1", Status: herdr.StatusDone, Round: round4, Session: "codex-s1"}},
		}},
	})
	ag := sumBefore.Workspaces[0].Agents[0]
	if ag.Status != herdr.StatusDone || ag.Interrupted {
		t.Fatalf("round 4 polluted by stale round 2 probe: got status=%q interrupted=%v, want done/false", ag.Status, ag.Interrupted)
	}

	// Now Round 4's own completion notification MUST fire cleanly!
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p1", Agent: "codex", AgentStatus: herdr.StatusDone, Label: "Demo"},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	eventually(t, "round 4 Done notification must fire without being suppressed by stale round 2 probe", func() bool {
		sentMu.Lock()
		defer sentMu.Unlock()
		return len(sent) == 1 && sent[0].Kind == "done"
	})

	// Direct unit check on markInterruptedRound: stale round rejected, current round accepted.
	if rs.markInterruptedRound("w1:p1", round2, false) {
		t.Fatalf("markInterruptedRound with stale round %d must return false at round %d", round2, round4)
	}
	if !rs.markInterruptedRound("w1:p1", round4, false) {
		t.Fatalf("markInterruptedRound with matching current round %d must return true", round4)
	}
}

func TestRound6_WhitelistGateRejectsInvalidEvidence(t *testing.T) {
	h := newHarness(t)
	sessID := "sess-r6-gate"
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	rs.changed("w1:p1", herdr.StatusWorking, "s1")
	rs.changed("w1:p1", herdr.StatusDone, "s1")
	cur, ok := rs.current("w1:p1")
	if !ok || cur.n <= 0 {
		t.Fatalf("expected positive round, got %+v", cur)
	}

	// Every non-whitelisted evidence shape MUST be rejected by BOTH entrypoints.
	badCases := []struct {
		name  string
		round int64
		ev    doneDecisionEvidence
	}{
		{"cached_not_live", cur.n, doneDecisionEvidence{LiveRead: false, Complete: true, Positive: true, Round: cur.n, Source: "cache"}},
		{"incomplete_read", cur.n, doneDecisionEvidence{LiveRead: true, Complete: false, Positive: true, Round: cur.n, Source: "truncated"}},
		{"not_positive", cur.n, doneDecisionEvidence{LiveRead: true, Complete: true, Positive: false, Round: cur.n, Source: "none"}},
		{"round_zero", 0, doneDecisionEvidence{LiveRead: true, Complete: true, Positive: true, Round: 0, Source: "unknown"}},
		{"evidence_round_zero", cur.n, doneDecisionEvidence{LiveRead: true, Complete: true, Positive: true, Round: 0, Source: "unbound"}},
		{"stale_round_mismatch", cur.n, doneDecisionEvidence{LiveRead: true, Complete: true, Positive: true, Round: cur.n - 1, Source: "stale"}},
		{"arg_round_mismatch", cur.n - 1, doneDecisionEvidence{LiveRead: true, Complete: true, Positive: true, Round: cur.n - 1, Source: "stale"}},
	}
	for _, tc := range badCases {
		if h.srv.maySuppressDone(sessID, "w1:p1", tc.round, tc.ev) {
			t.Fatalf("maySuppressDone unexpectedly accepted %s", tc.name)
		}
		if h.srv.mayMarkRoundInterrupted(sessID, "w1:p1", tc.round, tc.ev) {
			t.Fatalf("mayMarkRoundInterrupted unexpectedly accepted %s", tc.name)
		}
	}
	if rs.isSuppressed("w1:p1", cur.n) {
		t.Fatal("rejected evidence must not suppress current round")
	}

	// Valid live + complete + positive + matching round > 0 IS accepted.
	good := doneDecisionEvidence{LiveRead: true, Complete: true, Positive: true, Round: cur.n, Source: "live_test"}
	if !h.srv.mayMarkRoundInterrupted(sessID, "w1:p1", cur.n, good) {
		t.Fatal("mayMarkRoundInterrupted must accept valid live evidence bound to current round")
	}
	if !rs.isSuppressed("w1:p1", cur.n) {
		t.Fatal("accepted interrupt must suppress current done round")
	}
}

// TestRound6_Review5CachedFreshDoesNotSwallowFirstCompletion reproduces r5 #1:
// codexPanes.of caches Fresh=true (3s TTL); within that 3s window the user sends
// their first task in the terminal and Codex finishes it. Completion evaluation
// MUST bypass the 3s cache, run a live scan + tail read, and fire the Done alert.
func TestRound6_Review5CachedFreshDoesNotSwallowFirstCompletion(t *testing.T) {
	sshSrv := testutil.StartSSHServer(t, "alice", "pass", t.TempDir())
	var scanOut atomic.Value
	var tailOut atomic.Value
	var scanCalls, tailCalls atomic.Int32
	scanOut.Store("")
	tailOut.Store("")

	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "tail -c ") {
				tailCalls.Add(1)
				_, _ = ch.Write([]byte(tailOut.Load().(string)))
			} else {
				scanCalls.Add(1)
				_, _ = ch.Write([]byte(scanOut.Load().(string)))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial ssh: %v", err)
	}
	t.Cleanup(func() { _ = sshClient.Close() })

	h := newHarness(t)
	h.srv.doneSettleDelay = 20 * time.Millisecond
	sess := newTestTermSession(t, 1, 1, "herdr", sshClient)
	sess.Persistence = "herdr"
	host := &store.Host{ID: 1, Name: "devbox"}
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.set(sess.ID, "/tmp/test-herdr.sock")
	h.srv.herdrSocks.setRounds(sess.ID, rs)

	makeRec := func(thread, path, fresh, src string) string {
		fields := []string{
			"w1:p1", "1234", "5678", "1700000000000", "/home/alice/demo",
			thread, path, "", "", "",
			"1", fresh, src, "0", "", "0", "\x02",
		}
		return strings.Join(fields, "\x1f") + "\x00"
	}

	// Step 1: Warm the 3-second codexPanes.of cache with Fresh=true right at startup.
	scanOut.Store(makeRec("", "", "1", ""))
	if _, err := h.srv.codexPanes.of(context.Background(), sess, "/tmp/test-herdr.sock"); err != nil {
		t.Fatalf("warm codexPanes cache: %v", err)
	}
	if scanCalls.Load() != 1 {
		t.Fatalf("expected 1 scan call to warm cache, got %d", scanCalls.Load())
	}

	// Step 2: Within 3s (cache STILL warm with Fresh=true!), user runs first task
	// in terminal and Codex completes it: host now has a real rollout log.
	tid := "22222222-2222-4222-8222-222222222222"
	logPath := "/home/alice/.codex/sessions/2026/01/01/rollout-2026-01-01T00-00-01-" + tid + ".jsonl"
	scanOut.Store(makeRec(tid, logPath, "0", "fd"))
	tailOut.Store(strings.Join([]string{
		`{"type":"event_msg","payload":{"type":"user_message","message":"Explain main.go"}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"First turn finished!"}}`,
	}, "\n") + "\n")

	var sentMu sync.Mutex
	var sent []notify.Note
	notifyTimingMu.Lock()
	origSendAlert := sendAlertHook
	sendAlertHook = func(_ int64, n notify.Note) bool {
		sentMu.Lock()
		sent = append(sent, n)
		sentMu.Unlock()
		return true
	}
	notifyTimingMu.Unlock()
	defer func() {
		notifyTimingMu.Lock()
		sendAlertHook = origSendAlert
		notifyTimingMu.Unlock()
		setStartupDoneProbeHook(nil)
	}()
	setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
		return "OpenAI Codex\n› \n", 0, true
	})

	rs.changed("w1:p1", herdr.StatusWorking, "")
	rs.changed("w1:p1", herdr.StatusDone, "")
	cur, _ := rs.current("w1:p1")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p1", Agent: "codex", Title: "demo", AgentStatus: herdr.StatusDone, Label: "Demo"},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})

	eventually(t, "real first completion within 3s Fresh cache window MUST fire Done alert", func() bool {
		sentMu.Lock()
		defer sentMu.Unlock()
		return len(sent) == 1 && sent[0].Kind == "done"
	})
	if tailCalls.Load() < 1 || scanCalls.Load() < 2 {
		t.Fatalf("expected live scan + tail read bypassing 3s cache, got scans=%d tails=%d", scanCalls.Load(), tailCalls.Load())
	}
	if rs.isSuppressed("w1:p1", cur.n) {
		t.Fatalf("first real completion round %d must NOT be suppressed", cur.n)
	}
	sentMu.Lock()
	body := sent[0].Body
	sentMu.Unlock()
	if !strings.Contains(body, "First turn finished!") {
		t.Fatalf("Done notification body = %q, want 'First turn finished!'", body)
	}
}

// TestRound6_Review5UnknownRoundConversationReadDoesNotPolluteNewRound reproduces
// r5 #2: during initial pane discovery (before watchHerdr installs rounds, so
// roundBeforeRead == 0), a slow GET /conversation read of an old canceled Devin
// turn finishes AFTER watchHerdr observes a brand-new completed turn. Because
// roundBeforeRead == 0 (unknown), the whitelist gate MUST discard it so the new
// turn stays done and fires its notification.
func TestRound6_Review5UnknownRoundConversationReadDoesNotPolluteNewRound(t *testing.T) {
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	readStarted := make(chan struct{}, 1)
	readRelease := make(chan struct{})
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "message_nodes") {
				select {
				case readStarted <- struct{}{}:
				default:
				}
				<-readRelease
				_, _ = ch.Write([]byte("{\"k\":\"s\",\"tip\":3}\n{\"k\":\"u\",\"n\":1,\"id\":\"u1\",\"c\":\"old task\"}\n{\"k\":\"int\",\"n\":3,\"id\":\"int1\"}\n{\"k\":\"cur\",\"tip\":3}\n"))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	client, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	h := newHarness(t)
	h.srv.doneSettleDelay = 20 * time.Millisecond
	admin := h.admin()
	resv, err := h.terms.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := h.terms.Start(context.Background(), resv, 1, 1, "test", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	sess.Persistence = "herdr"

	d := convo.NewDevin()
	st := h.srv.convos.get(sess.ID + "\x00w1:p1")
	defer st.done()
	st.bind = &convoBind{Pane: "w1:p1", PID: 10, Start: 20, Session: "climbing-serpent", Agent: "devin"}
	st.agent, st.sid, st.log, st.parser = "devin", "climbing-serpent", "/tmp/review-sessions.db", d
	st.located, st.dvTip, st.size = time.Now(), 0, -1
	st.pane = "w1:p1"

	// Initial discovery window: watchHerdr has NOT installed rounds yet -> roundBeforeRead == 0.
	if h.srv.herdrSocks.roundsOf(sess.ID) != nil {
		t.Fatal("rounds must initially be unknown")
	}

	respCh := make(chan resp, 1)
	go func() {
		respCh <- admin.do("GET", "/api/sessions/"+sess.ID+"/conversation?pane=w1:p1", nil)
	}()
	select {
	case <-readStarted:
	case r := <-respCh:
		t.Fatalf("conversation returned before read started: %d %s", r.Status, r.Body)
	case <-time.After(3 * time.Second):
		t.Fatal("conversation DB read never started")
	}

	// While the old canceled-turn read is in flight, watchHerdr installs rounds
	// and observes a brand-new work turn complete.
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sess.ID, rs)
	rs.changed("w1:p1", herdr.StatusWorking, "climbing-serpent")
	rs.changed("w1:p1", herdr.StatusDone, "climbing-serpent")
	cur, _ := rs.current("w1:p1")

	close(readRelease)
	select {
	case r := <-respCh:
		mustStatus(t, r, 200, "conversation")
	case <-time.After(3 * time.Second):
		t.Fatal("conversation read did not finish")
	}

	// Whitelist gate MUST have rejected roundBeforeRead==0: new round stays done & unsuppressed!
	if rs.isSuppressed("w1:p1", cur.n) {
		t.Fatalf("old read with unknown round (0) MUST NOT suppress newly observed round %d", cur.n)
	}
	sum := rs.withSeen(herdrSummary{
		Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "devin", Session: "climbing-serpent", Status: herdr.StatusDone, Round: cur.n}},
		}},
	})
	ag := sum.Workspaces[0].Agents[0]
	if ag.Status != herdr.StatusDone || ag.Interrupted {
		t.Fatalf("new Devin round polluted by round-0 read: got status=%q interrupted=%v, want done/false", ag.Status, ag.Interrupted)
	}

	// And the new round's Done notification MUST fire cleanly!
	var sentMu sync.Mutex
	var sent []notify.Note
	notifyTimingMu.Lock()
	origSendAlert := sendAlertHook
	origTurnOutcome := turnOutcomeHook
	sendAlertHook = func(_ int64, n notify.Note) bool {
		sentMu.Lock()
		sent = append(sent, n)
		sentMu.Unlock()
		return true
	}
	turnOutcomeHook = func(_ *term.Session, _ herdr.Transition, round int64) (turnOutcome, bool) {
		return turnOutcome{said: "New Devin turn finished!", hasUserTurn: true, round: round}, true
	}
	notifyTimingMu.Unlock()
	defer func() {
		notifyTimingMu.Lock()
		sendAlertHook = origSendAlert
		turnOutcomeHook = origTurnOutcome
		notifyTimingMu.Unlock()
		setStartupDoneProbeHook(nil)
	}()
	setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
		return "Devin\n› \n", 0, true
	})

	h.srv.onHerdrTransition(sess, &store.Host{ID: 1, Name: "devbox"}, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p1", Agent: "devin", AgentStatus: herdr.StatusDone, Label: "Demo"},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	eventually(t, "newly observed Devin round must fire Done notification", func() bool {
		sentMu.Lock()
		defer sentMu.Unlock()
		return len(sent) == 1 && sent[0].Kind == "done"
	})
}

// TestRound6_PositiveLiveUserInterruptsAcrossAgents verifies that real live user
// interrupts bound to the current round (> 0) still mark "已中断" and suppress
// Done notifications for Codex, Claude Code, and Devin.
func TestRound6_PositiveLiveUserInterruptsAcrossAgents(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "sessions.db")
	sid := "calm-ceramic"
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
		t.Fatalf("build devin db: %v (%s)", err, out)
	}

	codexTid := "33333333-3333-4333-8333-333333333333"
	codexLog := "/home/alice/.codex/sessions/2026/01/01/rollout-2026-01-01T00-00-03-" + codexTid + ".jsonl"
	codexRec := strings.Join([]string{
		"w1:p-codex", "1234", "5678", "1700000000000", "/home/alice/demo",
		codexTid, codexLog, "", "", "",
		"1", "0", "fd", "0", "", "0", "\x02",
	}, "\x1f") + "\x00"
	codexTail := strings.Join([]string{
		`{"type":"event_msg","payload":{"type":"user_message","message":"Long refactor"}}`,
		`{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`,
	}, "\n") + "\n"

	sshSrv := testutil.StartSSHServer(t, "alice", "pass", dir)
	shellFallback := testutil.ShellExec(dir, func(cmd string) bool { return strings.HasPrefix(cmd, "sh -c ") })
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "codex_ep") || strings.Contains(cmd, "HERDR_SOCKET_PATH") {
			return func(ch ssh.Channel) {
				defer ch.Close()
				_, _ = io.Copy(io.Discard, ch)
				_, _ = ch.Write([]byte(codexRec))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		}
		if strings.Contains(cmd, "tail -c ") {
			return func(ch ssh.Channel) {
				defer ch.Close()
				_, _ = io.Copy(io.Discard, ch)
				_, _ = ch.Write([]byte(codexTail))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		}
		return shellFallback(cmd)
	})
	sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshClient.Close() })

	h := newHarness(t)
	h.srv.doneSettleDelay = 20 * time.Millisecond
	sess := newTestTermSession(t, 1, 1, "herdr", sshClient)
	sess.Persistence = "herdr"
	host := &store.Host{ID: 1, Name: "devbox"}
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.set(sess.ID, "/tmp/test-herdr.sock")
	h.srv.herdrSocks.setRounds(sess.ID, rs)

	var sentMu sync.Mutex
	var sent []notify.Note
	notifyTimingMu.Lock()
	origSendAlert := sendAlertHook
	sendAlertHook = func(_ int64, n notify.Note) bool {
		sentMu.Lock()
		sent = append(sent, n)
		sentMu.Unlock()
		return true
	}
	notifyTimingMu.Unlock()
	defer func() {
		notifyTimingMu.Lock()
		sendAlertHook = origSendAlert
		notifyTimingMu.Unlock()
		setStartupDoneProbeHook(nil)
	}()
	setStartupDoneProbeHook(func(_ *term.Session, _ herdr.Pane) (string, int, bool) {
		return "prompt\n› \n", 0, true
	})

	// 1. Codex live interrupt (live scan + live rollout tail, matching round > 0).
	rs.changed("w1:p-codex", herdr.StatusWorking, "")
	rs.changed("w1:p-codex", herdr.StatusDone, "")
	curCodex, _ := rs.current("w1:p-codex")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p-codex", Agent: "codex", Title: "demo", AgentStatus: herdr.StatusDone, Label: "Codex"},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	eventually(t, "live Codex interrupt must mark round interrupted", func() bool {
		sum := rs.withSeen(herdrSummary{Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{PaneID: "w1:p-codex", Agent: "codex", Status: herdr.StatusDone, Round: curCodex.n}},
		}}})
		ag := sum.Workspaces[0].Agents[0]
		return ag.Status == herdr.StatusIdle && ag.Interrupted
	})

	// 2. Devin live interrupt (live SQLite dvTurnQueryScript, matching round > 0).
	stDv := h.srv.convos.get(sess.ID + "\x00w1:p-devin")
	stDv.agent = "devin"
	stDv.sid = sid
	stDv.log = dbPath
	rs.changed("w1:p-devin", herdr.StatusWorking, sid)
	rs.changed("w1:p-devin", herdr.StatusDone, sid)
	curDevin, _ := rs.current("w1:p-devin")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p-devin", Agent: "devin", AgentStatus: herdr.StatusDone, Label: "Devin"},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	eventually(t, "live Devin interrupt must mark round interrupted", func() bool {
		sum := rs.withSeen(herdrSummary{Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{PaneID: "w1:p-devin", Agent: "devin", Session: sid, Status: herdr.StatusDone, Round: curDevin.n}},
		}}})
		ag := sum.Workspaces[0].Agents[0]
		return ag.Status == herdr.StatusIdle && ag.Interrupted
	})

	// 3. Claude Code live interrupt (real bgProber live read bound to matching round > 0).
	claudeTail := "\n@@corral-bg " + bgSid1 + "\n" + strings.Join([]string{
		`{"type":"user","uuid":"u1","message":{"role":"user","content":"slow task"}}`,
		`{"type":"assistant","uuid":"a1","message":{"content":[{"type":"text","text":"Working..."}]}}`,
		`{"type":"user","uuid":"u2","message":{"role":"user","content":"[Request interrupted by user]"}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"t-r6-int"}`,
	}, "\n") + "\n"
	claudeRecs := parseBgTails([]byte(claudeTail))
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		return claudeRecs, nil
	})
	bg.setOnInterrupt(func(pane string, round int64, ev doneDecisionEvidence) {
		h.srv.mayMarkRoundInterrupted(sess.ID, pane, round, ev)
	})
	h.srv.herdrSocks.setBg(sess.ID, bg)
	bgCtx, bgCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer bgCancel()
	go bg.run(bgCtx)
	rs.changed("w1:p-claude", herdr.StatusWorking, bgSid1)
	rs.changed("w1:p-claude", herdr.StatusDone, bgSid1)
	curClaude, _ := rs.current("w1:p-claude")
	bg.consider("w1:p-claude", "claude", herdr.StatusDone, bgSid1, curClaude.n)
	bg.await(bgCtx, "w1:p-claude", curClaude.n)
	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane: herdr.Pane{ID: "w1:p-claude", Agent: "claude", AgentStatus: herdr.StatusDone, Label: "Claude"},
		From: herdr.StatusWorking,
		To:   herdr.StatusDone,
	})
	eventually(t, "live Claude bgProber interrupt must mark round interrupted", func() bool {
		sum := rs.withSeen(herdrSummary{Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{PaneID: "w1:p-claude", Agent: "claude", Session: bgSid1, Status: herdr.StatusDone, Round: curClaude.n}},
		}}})
		ag := sum.Workspaces[0].Agents[0]
		return ag.Status == herdr.StatusIdle && ag.Interrupted
	})

	// Zero Done notifications may have fired across all three live user interrupts.
	time.Sleep(50 * time.Millisecond)
	sentMu.Lock()
	defer sentMu.Unlock()
	if len(sent) != 0 {
		t.Fatalf("live user interrupts must NOT send Done notifications, got %+v", sent)
	}
}

// TestRound7Item1_DelayedStopReceiptDiscardedAfterNewTurn reproduces r6 #1:
// Stop is initiated during turn A (round 1). Before its receipt arrives, turn A
// finishes and turn B runs and completes (round 4). When the delayed Stop
// receipt arrives, mayMarkRoundInterrupted MUST discard it because round 1 != 4,
// leaving turn B unsuppressed and firing its Done notification.
func TestRound7Item1_DelayedStopReceiptDiscardedAfterNewTurn(t *testing.T) {
	h := newHarness(t)
	sessID := "sess-r7-stop"
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	// 1. Positive case: Stop initiated during active working round 1, receipt
	//    arrives while still at round 1 -> arms immediate transition to round 2.
	rs.changed("w1:p-ok", herdr.StatusWorking, "s1")
	r1 := h.srv.paneRound(sessID, "w1:p-ok")
	if !h.srv.mayMarkRoundInterrupted(sessID, "w1:p-ok", r1, doneDecisionEvidence{
		LiveRead: true, Complete: true, Positive: true, Round: r1, ArmNext: true, Source: "user_stop",
	}) {
		t.Fatal("live user_stop on active working round must arm immediate transition")
	}
	rs.changed("w1:p-ok", herdr.StatusDone, "s1")
	r2 := h.srv.paneRound(sessID, "w1:p-ok")
	if !rs.isSuppressed("w1:p-ok", r2) {
		t.Fatalf("immediate Done after armed Stop must be suppressed (round %d)", r2)
	}

	// 2. Review r6 #1 repro: Stop initiated on turn A (round A1), delayed until
	//    turn B has started and completed (round B4). Delayed receipt MUST be discarded!
	rs.changed("w1:p-late", herdr.StatusWorking, "s2")
	turnARound := h.srv.paneRound(sessID, "w1:p-late")
	// Turn A finishes, Turn B starts and finishes before Turn A's Stop receipt returns.
	rs.changed("w1:p-late", herdr.StatusDone, "s2")
	rs.changed("w1:p-late", herdr.StatusWorking, "s2")
	rs.changed("w1:p-late", herdr.StatusDone, "s2")
	turnBRound := h.srv.paneRound(sessID, "w1:p-late")

	if h.srv.mayMarkRoundInterrupted(sessID, "w1:p-late", turnARound, doneDecisionEvidence{
		LiveRead: true, Complete: true, Positive: true, Round: turnARound, ArmNext: true, Source: "user_stop",
	}) {
		t.Fatalf("delayed Stop receipt from round %d MUST be discarded at round %d", turnARound, turnBRound)
	}
	if rs.isSuppressed("w1:p-late", turnBRound) {
		t.Fatalf("turn B (round %d) must NOT be suppressed by delayed Stop from round %d", turnBRound, turnARound)
	}
	sum := rs.withSeen(herdrSummary{Workspaces: []herdrWorkspace{{
		Agents: []herdrAgent{{PaneID: "w1:p-late", Agent: "claude", Session: "s2", Status: herdr.StatusDone, Round: turnBRound}},
	}}})
	ag := sum.Workspaces[0].Agents[0]
	if ag.Status != herdr.StatusDone || ag.Interrupted {
		t.Fatalf("turn B polluted by delayed Stop receipt: got status=%q interrupted=%v, want done/false", ag.Status, ag.Interrupted)
	}
}

// TestRound7Item2And5_ClaudeBgProberNoDecorateBypassAndNoCacheRebind reproduces
// r6 #3: an in-memory/reused bgPane must NEVER report LiveRead=true, consider
// must NEVER rebind an old interrupt to a newer round on Done→Idle→Done, and
// bgProber.decorate must NEVER flip StatusDone to StatusIdle directly.
func TestRound7Item2And5_ClaudeBgProberNoDecorateBypassAndNoCacheRebind(t *testing.T) {
	h := newHarness(t)
	sess := &term.Session{ID: "sess-r7-bg", OwnerID: 1, HostName: "devbox", Persistence: "herdr"}
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sess.ID, rs)

	// 1. In-memory bgPane without an actual live probe MUST report LiveRead=false.
	pMem := newBgProber(nil)
	pMem.panes["w1:p1"] = &bgPane{session: bgSid1, round: 4, state: bgNone, interrupted: true}
	h.srv.herdrSocks.setBg(sess.ID, pMem)
	outMem := h.srv.turnOutcomeFor(sess, herdr.Transition{Pane: herdr.Pane{ID: "w1:p1", Agent: "claude"}}, 4)
	if outMem.interruptEv.LiveRead || outMem.interruptEv.allowedFor(4) {
		t.Fatalf("in-memory bgPane without live read MUST NOT report LiveRead=true: %+v", outMem.interruptEv)
	}
	// decorate MUST NOT mutate StatusDone to StatusIdle directly!
	sumMem := herdrSummary{Workspaces: []herdrWorkspace{{
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Session: bgSid1, Status: herdr.StatusDone, Round: 4}},
	}}}
	pMem.decorate(&sumMem)
	if sumMem.Workspaces[0].Agents[0].Status != herdr.StatusDone {
		t.Fatalf("bgProber.decorate bypassed whitelist gate and mutated Done to %q", sumMem.Workspaces[0].Agents[0].Status)
	}

	// 2. Done(2, interrupted) → Idle(3) → Done(4, normal completion without intermediate Working):
	//    consider MUST NOT rebind round 2's cached interrupt to round 4!
	var mu sync.Mutex
	reads := 0
	rec := bgRecord{uuid: "t-r2", interrupted: true, interruptUUID: "int-r2", interruptAfterTurn: true}
	p := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		return map[string]bgRecord{bgSid1: rec}, nil
	})
	p.setOnInterrupt(func(pane string, round int64, ev doneDecisionEvidence) {
		h.srv.mayMarkRoundInterrupted(sess.ID, pane, round, ev)
	})
	h.srv.herdrSocks.setBg(sess.ID, p)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go p.run(ctx)

	rs.changed("w1:p1", herdr.StatusWorking, bgSid1)
	rs.changed("w1:p1", herdr.StatusDone, bgSid1)
	r2 := h.srv.paneRound(sess.ID, "w1:p1")
	p.consider("w1:p1", "claude", herdr.StatusDone, bgSid1, r2)
	p.await(ctx, "w1:p1", r2)
	if !p.interrupted("w1:p1", r2) {
		t.Fatal("round 2 live interrupt must be detected")
	}

	// Transition Done(2) → Idle(3): must NOT re-read AND must NOT overwrite b.round!
	rs.changed("w1:p1", herdr.StatusIdle, bgSid1)
	r3 := h.srv.paneRound(sess.ID, "w1:p1")
	p.consider("w1:p1", "claude", herdr.StatusIdle, bgSid1, r3)
	if ev3 := p.interruptedEvidence("w1:p1", r3); ev3.LiveRead || ev3.allowedFor(r3) {
		t.Fatalf("reused bgPane on Idle(3) MUST NOT claim LiveRead for round %d: %+v", r3, ev3)
	}

	// Now a new turn completes normally without an observed Working snapshot: Done(4)!
	mu.Lock()
	rec = bgRecord{uuid: "t-r4", said: "New turn finished!", interrupted: false}
	mu.Unlock()
	rs.changed("w1:p1", herdr.StatusDone, bgSid1)
	r4 := h.srv.paneRound(sess.ID, "w1:p1")
	p.consider("w1:p1", "claude", herdr.StatusDone, bgSid1, r4)
	p.await(ctx, "w1:p1", r4)

	mu.Lock()
	totalReads := reads
	mu.Unlock()
	if totalReads < 2 {
		t.Fatalf("Done(4) after Idle(3) must perform a fresh live read instead of reusing round 2 (reads=%d)", totalReads)
	}
	if p.interrupted("w1:p1", r4) {
		t.Fatalf("round 4 normal completion must NOT inherit round 2's interrupt")
	}
	if rs.isSuppressed("w1:p1", r4) {
		t.Fatalf("round 4 must NOT be suppressed by round 2's cached interrupt")
	}
}

// TestRound7Item4_DevinConversationNoneDoesNotPromoteCachedCancel reproduces r6 #2:
// when a Devin conversation already has a cached LastCanceled() parser and a new
// GET /conversation query returns {"k":"none"} (or 0 new rows), NO live interrupt
// evidence may be fabricated from the cached parser.
func TestRound7Item4_DevinConversationNoneDoesNotPromoteCachedCancel(t *testing.T) {
	var respPayload atomic.Value
	respPayload.Store("{\"k\":\"none\"}\n")
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "message_nodes") {
				_, _ = ch.Write([]byte(respPayload.Load().(string)))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	client, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	h := newHarness(t)
	h.srv.doneSettleDelay = 20 * time.Millisecond
	admin := h.admin()
	resv, err := h.terms.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := h.terms.Start(context.Background(), resv, 1, 1, "test", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	sess.Persistence = "herdr"

	d := convo.NewDevin()
	d.Feed([]byte("{\"k\":\"u\",\"n\":1,\"id\":\"old-u1\",\"c\":\"old task\"}\n{\"k\":\"int\",\"n\":3,\"id\":\"old-int1\"}\n"))
	st := h.srv.convos.get(sess.ID + "\x00w1:p1")
	defer st.done()
	st.bind = &convoBind{Pane: "w1:p1", PID: 10, Start: 20, Session: "calm-ceramic", Agent: "devin"}
	st.agent, st.sid, st.log, st.parser = "devin", "calm-ceramic", "/tmp/missing-review.db", d
	st.located, st.dvTip, st.size, st.pane = time.Now(), 3, 0, "w1:p1"

	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sess.ID, rs)
	rs.changed("w1:p1", herdr.StatusWorking, "calm-ceramic")
	rs.changed("w1:p1", herdr.StatusDone, "calm-ceramic")
	cur, _ := rs.current("w1:p1")

	// 1. Live query returns {"k":"none"} -> MUST NOT suppress round using cached LastCanceled()!
	r := admin.do("GET", "/api/sessions/"+sess.ID+"/conversation?pane=w1:p1", nil)
	mustStatus(t, r, 200, "conversation none")
	if rs.isSuppressed("w1:p1", cur.n) {
		t.Fatalf("GET with {\"k\":\"none\"} MUST NOT suppress round %d using cached LastCanceled()", cur.n)
	}

	// 2. Live query returns 0 new rows (since tip unchanged) -> still cached parser state -> MUST NOT suppress!
	respPayload.Store("{\"k\":\"s\",\"tip\":3}\n{\"k\":\"cur\",\"tip\":3}\n")
	r2 := admin.do("GET", "/api/sessions/"+sess.ID+"/conversation?pane=w1:p1", nil)
	mustStatus(t, r2, 200, "conversation unchanged tip")
	if rs.isSuppressed("w1:p1", cur.n) {
		t.Fatalf("GET with 0 new rows MUST NOT suppress round %d using cached LastCanceled()", cur.n)
	}
}

// TestRound7Item6_CodexTruncated64KiBTailMarksInterruptIncomplete reproduces r6 #4:
// when tail -c 65536 hits the 64 KiB cap (fullRead=false), Codex interrupt evidence
// MUST honestly report Complete=false so the whitelist gate rejects it.
func TestRound7Item6_CodexTruncated64KiBTailMarksInterruptIncomplete(t *testing.T) {
	tid := "44444444-4444-4444-8444-444444444444"
	logPath := "/home/alice/.codex/sessions/2026/01/01/rollout-2026-01-01T00-00-04-" + tid + ".jsonl"
	scanRec := strings.Join([]string{
		"w1:p1", "1234", "5678", "1700000000000", "/home/alice/demo",
		tid, logPath, "", "", "",
		"1", "0", "fd", "0", "", "0", "\x02",
	}, "\x1f") + "\x00"
	// Build a >= 64 KiB tail ending in turn_aborted(interrupted) so fullRead == false.
	pad := `{"type":"event_msg","payload":{"type":"agent_reasoning","text":"` + strings.Repeat("a", 1000) + `"}}` + "\n"
	truncatedTail := strings.Repeat(pad, (saidCodexTail/len(pad))+2) +
		`{"type":"event_msg","payload":{"type":"user_message","message":"Big task"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}` + "\n"

	sshSrv := testutil.StartSSHServer(t, "alice", "pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "tail -c ") {
				_, _ = ch.Write([]byte(truncatedTail))
			} else {
				_, _ = ch.Write([]byte(scanRec))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshClient.Close() })

	h := newHarness(t)
	h.srv.doneSettleDelay = 20 * time.Millisecond
	sess := newTestTermSession(t, 1, 1, "herdr", sshClient)
	sess.Persistence = "herdr"
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.set(sess.ID, "/tmp/test-herdr.sock")
	h.srv.herdrSocks.setRounds(sess.ID, rs)
	rs.changed("w1:p1", herdr.StatusWorking, "")
	rs.changed("w1:p1", herdr.StatusDone, "")
	cur, _ := rs.current("w1:p1")

	pane := herdr.Pane{ID: "w1:p1", Agent: "codex", Title: "demo", AgentStatus: herdr.StatusDone}
	out := h.srv.codexTurnOutcomeForPane(sess, pane, cur.n)
	if out.interruptEv.Complete || out.interruptEv.allowedFor(cur.n) {
		t.Fatalf("truncated 64KiB Codex tail MUST report Complete=false: %+v", out.interruptEv)
	}
	if h.srv.mayMarkRoundInterrupted(sess.ID, "w1:p1", cur.n, out.interruptEv) {
		t.Fatal("whitelist gate must reject incomplete 64KiB Codex interrupt evidence")
	}
}

// TestRound7Item7_DevinIncompleteChainMarksInterruptIncomplete reproduces r6 #5:
// when the current Devin turn chain contains an unparseable node, dvTurnQueryScript
// returns Complete=false even if HasUser=true & Interrupted=true; devinTurnOutcomeForPane
// MUST preserve Complete=false instead of hardcoding true.
func TestRound7Item7_DevinIncompleteChainMarksInterruptIncomplete(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "sessions.db")
	sid := "corrupt-chain"
	buildPy := `import sqlite3, json, sys
db, sid = sys.argv[1], sys.argv[2]
c = sqlite3.connect(db)
c.execute('create table sessions (id text primary key, title text, model text, agent_mode text, main_chain_id integer, metadata text)')
c.execute('create table message_nodes (row_id integer, session_id text, node_id integer, parent_node_id integer, created_at integer, metadata text, chat_message text)')
u1 = json.dumps({'message_id': 'u-bad-1', 'role': 'user', 'content': 'Task', 'metadata': {'is_user_input': True}})
i3 = json.dumps({'message_id': 'i-bad-3', 'role': 'system', 'content': '[Response interrupted by user]', 'metadata': {'telemetry': {'source': 'response_interrupted'}}})
c.execute('insert into sessions values (?, ?, ?, ?, ?, ?)', (sid, 'BadChain', 'swe-2-1-medium', 'normal', 3, '{}'))
c.execute('insert into message_nodes values (1, ?, 1, NULL, 100, "null", ?)', (sid, u1))
c.execute('insert into message_nodes values (2, ?, 2, 1, 101, "null", "{broken-json")', (sid,))
c.execute('insert into message_nodes values (3, ?, 3, 2, 102, "null", ?)', (sid, i3))
c.commit()
`
	if out, err := exec.Command("python3", "-I", "-c", buildPy, dbPath, sid).CombinedOutput(); err != nil {
		t.Fatalf("build corrupt devin db: %v (%s)", err, out)
	}

	sshSrv := testutil.StartSSHServer(t, "alice", "pass", dir)
	sshSrv.HandleExec(testutil.ShellExec(dir, func(cmd string) bool { return strings.HasPrefix(cmd, "sh -c ") }))
	sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshClient.Close() })

	h := newHarness(t)
	h.srv.doneSettleDelay = 20 * time.Millisecond
	sess := newTestTermSession(t, 1, 1, "herdr", sshClient)
	sess.Persistence = "herdr"
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sess.ID, rs)
	stDv := h.srv.convos.get(sess.ID + "\x00w1:p1")
	stDv.agent, stDv.sid, stDv.log = "devin", sid, dbPath

	rs.changed("w1:p1", herdr.StatusWorking, sid)
	rs.changed("w1:p1", herdr.StatusDone, sid)
	cur, _ := rs.current("w1:p1")

	pane := herdr.Pane{ID: "w1:p1", Agent: "devin", AgentStatus: herdr.StatusDone}
	out := h.srv.devinTurnOutcomeForPane(sess, pane, cur.n)
	if !out.interrupted {
		t.Fatalf("expected interrupted=true from corrupt chain, got %+v", out)
	}
	if out.interruptEv.Complete || out.interruptEv.allowedFor(cur.n) {
		t.Fatalf("incomplete Devin chain MUST report Complete=false: %+v", out.interruptEv)
	}
	if h.srv.mayMarkRoundInterrupted(sess.ID, "w1:p1", cur.n, out.interruptEv) {
		t.Fatal("whitelist gate must reject incomplete Devin interrupt evidence")
	}
}

// TestRound7Item8_LateClaudeBgProberInterruptMarksUIInterrupted reproduces r6 #6:
// when a Claude Code pane is watched (or notifications disabled) and bgProber
// discovers a real live interrupt AFTER the initial transition check returned,
// bgProber's onInterrupt callback routes through mayMarkRoundInterrupted so the
// UI shows StatusIdle + Interrupted=true ("已中断") when the round still matches,
// and discards it if the pane already moved to a newer round.
func TestRound7Item8_LateClaudeBgProberInterruptMarksUIInterrupted(t *testing.T) {
	h := newHarness(t)
	sessID := "sess-r7-late-claude"
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	probeRelease := make(chan struct{})
	claudeTail := "\n@@corral-bg " + bgSid1 + "\n" + strings.Join([]string{
		`{"type":"user","uuid":"u1","message":{"role":"user","content":"long task"}}`,
		`{"type":"user","uuid":"u2","message":{"role":"user","content":"[Request interrupted by user]"}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"t-late-int"}`,
	}, "\n") + "\n"
	recs := parseBgTails([]byte(claudeTail))

	p := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		<-probeRelease
		return recs, nil
	})
	p.setOnInterrupt(func(pane string, round int64, ev doneDecisionEvidence) {
		h.srv.mayMarkRoundInterrupted(sessID, pane, round, ev)
	})
	h.srv.herdrSocks.setBg(sessID, p)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go p.run(ctx)

	rs.changed("w1:p1", herdr.StatusWorking, bgSid1)
	rs.changed("w1:p1", herdr.StatusDone, bgSid1)
	r2 := h.srv.paneRound(sessID, "w1:p1")
	p.consider("w1:p1", "claude", herdr.StatusDone, bgSid1, r2)

	// Before bgProber finishes reading, pane is not yet interrupted.
	if rs.isSuppressed("w1:p1", r2) {
		t.Fatal("round should not be suppressed before live probe finishes")
	}

	// Now bgProber finishes live read and finds the real interrupt!
	close(probeRelease)
	p.await(ctx, "w1:p1", r2)

	eventually(t, "late Claude bgProber interrupt must mark UI Interrupted=true via whitelist gate", func() bool {
		sum := rs.withSeen(herdrSummary{Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Session: bgSid1, Status: herdr.StatusDone, Round: r2}},
		}}})
		p.decorate(&sum)
		ag := sum.Workspaces[0].Agents[0]
		return ag.Status == herdr.StatusIdle && ag.Interrupted
	})
}
