package web

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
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
	// A. Answering a trust/startup dialog: blocked -> done directly must stay idle (never flash done).
	r := newSeenRounds(nil, nil)
	r.changed("w1:p1", herdr.StatusBlocked, "")
	r.noteStartupWait("w1:p1")
	r.changed("w1:p1", herdr.StatusDone, "")
	cur, ok := r.current("w1:p1")
	if !ok || !r.isSuppressed("w1:p1", cur.n) {
		t.Fatalf("blocked->done after trust prompt must be suppressed: cur=%+v", cur)
	}
	sum := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusDone, Round: cur.n}},
	}}}
	got := r.withSeen(sum)
	if got.Workspaces[0].Agents[0].Status != herdr.StatusIdle {
		t.Fatalf("withSeen after trust blocked->done = %q, want idle", got.Workspaces[0].Agents[0].Status)
	}

	// B. Answering a trust/startup dialog via blocked -> working -> done (e.g. Claude/Agy loading workspace).
	r.changed("w1:p2", herdr.StatusBlocked, "")
	r.noteStartupWait("w1:p2")
	r.changed("w1:p2", herdr.StatusWorking, "")
	r.changed("w1:p2", herdr.StatusDone, "sess-1")
	cur2, _ := r.current("w1:p2")
	if !r.isSuppressed("w1:p2", cur2.n) {
		t.Fatalf("blocked->working->done after trust prompt must be suppressed: cur=%+v", cur2)
	}
	sum2 := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p2", Agent: "agy", Session: "sess-1", Status: herdr.StatusDone, Round: cur2.n}},
	}}}
	if st := r.withSeen(sum2).Workspaces[0].Agents[0].Status; st != herdr.StatusIdle {
		t.Fatalf("withSeen after trust blocked->working->done = %q, want idle", st)
	}

	// C. Before the user sends their first message, even another startup working -> done
	//    transition stays suppressed; once the user sends a message (clearSuppress),
	//    the real work turn IS reported as done normally.
	r.changed("w1:p2", herdr.StatusIdle, "sess-1")
	r.changed("w1:p2", herdr.StatusWorking, "sess-1")
	r.changed("w1:p2", herdr.StatusDone, "sess-1")
	curPreMsg, _ := r.current("w1:p2")
	if !r.isSuppressed("w1:p2", curPreMsg.n) {
		t.Fatalf("startup working->idle->working->done before first user message must stay suppressed: cur=%+v", curPreMsg)
	}
	r.clearSuppress("w1:p2")
	r.changed("w1:p2", herdr.StatusWorking, "sess-1")
	r.changed("w1:p2", herdr.StatusDone, "sess-1")
	cur3, _ := r.current("w1:p2")
	if r.isSuppressed("w1:p2", cur3.n) {
		t.Fatalf("real work turn after first user message must NOT be suppressed: cur=%+v", cur3)
	}
	sum3 := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p2", Agent: "agy", Session: "sess-1", Status: herdr.StatusDone, Round: cur3.n}},
	}}}
	if st := r.withSeen(sum3).Workspaces[0].Agents[0].Status; st != herdr.StatusDone {
		t.Fatalf("real work turn status = %q, want done", st)
	}

	// D. User interrupt suppresses the resulting working -> done transition, and a subsequent send clears suppression.
	r.changed("w1:p3", herdr.StatusWorking, "sess-3")
	r.suppressNextDone("w1:p3", 20*time.Second)
	r.changed("w1:p3", herdr.StatusDone, "sess-3")
	cur4, _ := r.current("w1:p3")
	if !r.isSuppressed("w1:p3", cur4.n) {
		t.Fatalf("interrupted working->done must be suppressed: cur=%+v", cur4)
	}
	r.suppressNextDone("w1:p3", 20*time.Second)
	r.clearSuppress("w1:p3")
	r.changed("w1:p3", herdr.StatusWorking, "sess-3")
	r.changed("w1:p3", herdr.StatusDone, "sess-3")
	cur5, _ := r.current("w1:p3")
	if r.isSuppressed("w1:p3", cur5.n) {
		t.Fatalf("turn after clearSuppress must NOT be suppressed: cur=%+v", cur5)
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
	r := newSeenRounds(nil, nil)
	// Pane previously established a real session.
	r.changed("w1:p1", herdr.StatusWorking, "sess-1")
	// Later, a normal tool approval arrives with missing agent_session in herdr.
	r.noteStartupWaitIfFresh("w1:p1", "")
	r.changed("w1:p1", herdr.StatusBlocked, "")
	// User approves -> working -> done within 20s -> must NOT be suppressed.
	r.changed("w1:p1", herdr.StatusWorking, "sess-1")
	r.changed("w1:p1", herdr.StatusDone, "sess-1")
	cur, ok := r.current("w1:p1")
	if !ok || r.isSuppressed("w1:p1", cur.n) {
		t.Fatalf("mid-session tool approval missing agent_session must NOT suppress real completion: cur=%+v", cur)
	}

	// On a brand-new pane with no session yet, blocked starts as startupWait,
	// but classifying it as waitKindApprove clears startupWait.
	r.noteStartupWaitIfFresh("w1:p2", "")
	r.changed("w1:p2", herdr.StatusBlocked, "")
	r.clearStartupWait("w1:p2")
	r.changed("w1:p2", herdr.StatusWorking, "")
	r.changed("w1:p2", herdr.StatusDone, "")
	cur2, _ := r.current("w1:p2")
	if r.isSuppressed("w1:p2", cur2.n) {
		t.Fatalf("approval-classified wait must NOT suppress completion: cur=%+v", cur2)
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

	// R4: clearStartupWait must record hadActivity so a subsequent blocked
	// snapshot missing agent_session cannot re-arm startupWait.
	t.Run("r4_clear_startup_wait_records_activity", func(t *testing.T) {
		r := newSeenRounds(nil, nil)
		r.noteStartupWaitIfFresh("w1:p1", "")
		r.changed("w1:p1", herdr.StatusBlocked, "")
		r.clearStartupWait("w1:p1")
		// Next snapshot arrives still blocked with empty session.
		r.noteStartupWaitIfFresh("w1:p1", "")
		r.changed("w1:p1", herdr.StatusWorking, "")
		r.changed("w1:p1", herdr.StatusDone, "")
		cur, _ := r.current("w1:p1")
		if r.isSuppressed("w1:p1", cur.n) {
			t.Fatalf("clearStartupWait must mark hadActivity so next snapshot does not re-arm startupWait: cur=%+v", cur)
		}
	})

	// Item 5: Skipping Codex update prompt (blocked -> working -> idle -> working
	// -> done -> idle) must stay suppressed across intermediate idle/working until
	// the user sends their first real message.
	t.Run("item5_codex_update_skip_no_done_flash", func(t *testing.T) {
		r := newSeenRounds(nil, nil)
		r.noteStartupWait("w1:p1")
		r.changed("w1:p1", herdr.StatusBlocked, "")
		r.noteStartupAnswered("w1:p1")
		r.changed("w1:p1", herdr.StatusWorking, "")
		r.changed("w1:p1", herdr.StatusIdle, "")
		r.changed("w1:p1", herdr.StatusWorking, "codex-sess-1")
		r.changed("w1:p1", herdr.StatusDone, "codex-sess-1")
		cur, _ := r.current("w1:p1")
		if !r.isSuppressed("w1:p1", cur.n) {
			t.Fatalf("startup-phase done after working->idle->working->done MUST be suppressed: cur=%+v", cur)
		}
		sum := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: "w1:p1", Status: herdr.StatusDone, Round: cur.n}}}}}
		got := r.withSeen(sum)
		if got.Workspaces[0].Agents[0].Status != herdr.StatusIdle {
			t.Fatalf("suppressed startup done status = %q, want idle", got.Workspaces[0].Agents[0].Status)
		}
		// Once user sends their first real message, subsequent real completion is NOT suppressed.
		r.clearSuppress("w1:p1")
		r.changed("w1:p1", herdr.StatusWorking, "codex-sess-1")
		r.changed("w1:p1", herdr.StatusDone, "codex-sess-1")
		cur2, _ := r.current("w1:p1")
		if r.isSuppressed("w1:p1", cur2.n) {
			t.Fatalf("real completion after first user message must NOT be suppressed: cur=%+v", cur2)
		}
	})

	// Item 4: Devin canceled approval -> turnOutcomeFor returns interrupted=true
	// and suppresses current done round back to idle.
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

		tr := herdr.Transition{
			Pane: herdr.Pane{ID: "w1:p1", Agent: "devin", AgentStatus: herdr.StatusDone},
			From: herdr.StatusWorking,
			To:   herdr.StatusDone,
		}
		cur, _ := rs.current("w1:p1")
		out := h.srv.devinTurnOutcomeForPane(sess, tr.Pane)
		if !out.interrupted {
			t.Fatal("Devin canceled approval must return turnOutcome.interrupted=true")
		}
		if !rs.isSuppressed("w1:p1", cur.n) {
			t.Fatal("Devin canceled approval must suppress current done round so status stays idle")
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
