package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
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

	// C. Subsequent real work turn after trust prompt IS reported as done normally.
	r.changed("w1:p2", herdr.StatusWorking, "sess-1")
	r.changed("w1:p2", herdr.StatusDone, "sess-1")
	cur3, _ := r.current("w1:p2")
	if r.isSuppressed("w1:p2", cur3.n) {
		t.Fatalf("real work turn after trust prompt must NOT be suppressed: cur=%+v", cur3)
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
}
