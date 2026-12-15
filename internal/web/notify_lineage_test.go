package web

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// withNotifyTestTiming shortens alert timing vars and installs hooks for
// deterministic, fast unit tests, restoring everything on cleanup.
func withNotifyTestTiming(t *testing.T, screenFn func(*term.Session, string) (string, string, bool)) (notes *[]notify.Note, mu *sync.Mutex) {
	t.Helper()
	notifyTimingMu.Lock()
	origScreen := waitScreenDelay
	origConfirm := waitConfirmDelays
	origSub := subagentNotifyDelay
	origDoneSettle := doneSettleDelay
	origLineage := lineageConfirmWait
	origScreenHook := waitScreenHook
	origSendHook := sendAlertHook

	waitScreenDelay = 15 * time.Millisecond
	waitConfirmDelays = []time.Duration{25 * time.Millisecond, 25 * time.Millisecond}
	subagentNotifyDelay = 70 * time.Millisecond
	doneSettleDelay = 15 * time.Millisecond
	lineageConfirmWait = 80 * time.Millisecond
	waitScreenHook = screenFn

	var m sync.Mutex
	var got []notify.Note
	sendAlertHook = func(_ int64, n notify.Note) bool {
		m.Lock()
		got = append(got, n)
		m.Unlock()
		return true
	}
	notifyTimingMu.Unlock()

	t.Cleanup(func() {
		notifyTimingMu.Lock()
		waitScreenDelay = origScreen
		waitConfirmDelays = origConfirm
		subagentNotifyDelay = origSub
		doneSettleDelay = origDoneSettle
		lineageConfirmWait = origLineage
		waitScreenHook = origScreenHook
		sendAlertHook = origSendHook
		notifyTimingMu.Unlock()
	})
	return &got, &m
}

func waitForNotes(t *testing.T, notes *[]notify.Note, mu *sync.Mutex, want int, timeout time.Duration) []notify.Note {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(*notes)
		if n >= want {
			cp := append([]notify.Note(nil), (*notes)...)
			mu.Unlock()
			return cp
		}
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	return append([]notify.Note(nil), (*notes)...)
}

func newTestNotifyServer(sessID string, snap *herdr.Snapshot, lt *lineageTracker) (*Server, *term.Session, *store.Host) {
	s := &Server{}
	s.herdrSocks.path = map[string]string{sessID: "/tmp/herdr.sock"}
	s.herdrSocks.setServer(sessID, "srv1", 1, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	if lt != nil {
		s.herdrSocks.setLineage(sessID, lt)
	}
	sess := &term.Session{ID: sessID, OwnerID: 1, HostID: 10, HostName: "host-a"}
	host := &store.Host{ID: 10, Name: "host-a"}
	return s, sess, host
}

func makeLineageTracker(live map[string]livePaneInfo, rows []store.AgentLineage) *lineageTracker {
	return &lineageTracker{
		live: live,
		rows: rows,
	}
}

// 1. Subagent completion: no push notification and no done chime.
func TestSubagentDoneSuppressed(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	sessID := "0123456789abcdef"
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Acme-Blog"}},
		Panes: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, Label: "博客改版", TerminalID: "t-parent"},
			{ID: "w1:p2", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusDone, Label: "WP2 下载按钮", TerminalID: "t-child"},
		},
	}
	lt := makeLineageTracker(
		map[string]livePaneInfo{
			"w1:p1": {PaneID: "w1:p1", WorkspaceID: "w1", TerminalID: "t-parent", Agent: "claude", Status: herdr.StatusWorking},
			"w1:p2": {PaneID: "w1:p2", WorkspaceID: "w1", TerminalID: "t-child", Agent: "codex", Status: herdr.StatusDone},
		},
		[]store.AgentLineage{
			{ChildPane: "w1:p2", ChildTermID: "t-child", ParentPane: "w1:p1", ParentTermID: "t-parent", State: store.LineageConfirmed, Source: store.LineageMetadata},
		},
	)
	s, sess, host := newTestNotifyServer(sessID, snap, lt)
	chimes := newChimeCounts()
	s.herdrSocks.setChimes(sessID, chimes)

	tr := herdr.Transition{
		Pane:      snap.Panes[1],
		Workspace: "Acme-Blog",
		From:      herdr.StatusWorking,
		To:        herdr.StatusDone,
	}
	s.onAgentTransition(sess, host, tr)
	time.Sleep(100 * time.Millisecond)

	mu.Lock()
	gotNotes := len(*notes)
	mu.Unlock()
	if gotNotes != 0 {
		t.Fatalf("subagent done sent %d notifications, want 0", gotNotes)
	}
	chimes.mu.Lock()
	doneChime := chimes.n["w1:p2"].done
	chimes.mu.Unlock()
	if doneChime != 0 {
		t.Fatalf("subagent done incremented chime count to %d, want 0", doneChime)
	}
}

// 2. Delayed lineage confirmation: subagent done waits up to lineageConfirmWait
// and suppresses once lineage is confirmed; undecided lineage falls back to top-level.
func TestLineageConfirmWaitOnDone(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	sessID := "0123456789abcdef"
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Acme-Blog"}},
		Panes: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, Label: "主任务", TerminalID: "t-parent"},
			{ID: "w1:p2", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusDone, Label: "子任务", TerminalID: "t-child"},
		},
	}
	lt := makeLineageTracker(
		map[string]livePaneInfo{
			"w1:p1": {PaneID: "w1:p1", WorkspaceID: "w1", TerminalID: "t-parent", Agent: "claude", Status: herdr.StatusWorking},
			"w1:p2": {PaneID: "w1:p2", WorkspaceID: "w1", TerminalID: "t-child", Agent: "codex", Status: herdr.StatusDone},
		},
		nil,
	)
	s, sess, host := newTestNotifyServer(sessID, snap, lt)

	// Confirm lineage 25ms after transition (within 80ms lineageConfirmWait).
	go func() {
		time.Sleep(25 * time.Millisecond)
		lt.mu.Lock()
		lt.rows = []store.AgentLineage{
			{ChildPane: "w1:p2", ChildTermID: "t-child", ParentPane: "w1:p1", ParentTermID: "t-parent", State: store.LineageConfirmed, Source: store.LineageToolLog},
		}
		lt.mu.Unlock()
		lt.notify()
	}()
	s.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      snap.Panes[1],
		Workspace: "Acme-Blog",
		From:      herdr.StatusWorking,
		To:        herdr.StatusDone,
	})
	time.Sleep(120 * time.Millisecond)
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("delayed lineage confirmation still sent %d notes: %+v", len(*notes), *notes)
	}
	mu.Unlock()

	// Now test undecided pane (no lineage ever arrives) -> falls back to top-level after lineageConfirmWait.
	lt2 := makeLineageTracker(
		map[string]livePaneInfo{
			"w1:p1": {PaneID: "w1:p1", WorkspaceID: "w1", TerminalID: "t-parent", Agent: "claude", Status: herdr.StatusWorking},
			"w1:p3": {PaneID: "w1:p3", WorkspaceID: "w1", TerminalID: "t-other", Agent: "claude", Status: herdr.StatusDone},
		},
		nil,
	)
	s2, sess2, host2 := newTestNotifyServer("fedcba9876543210", snap, lt2)
	s2.onHerdrTransition(sess2, host2, herdr.Transition{
		Pane:      herdr.Pane{ID: "w1:p3", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone, Label: "独立任务", TerminalID: "t-other"},
		Workspace: "Acme-Blog",
		From:      herdr.StatusWorking,
		To:        herdr.StatusDone,
	})
	got := waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 || got[0].TitleZh != "已完成：独立任务" || !got[0].Quiet {
		t.Fatalf("undecided fallback note = %+v", got)
	}
}

// 3. Subagent waiting: resolved within delay -> not sent; still waiting past
// delay -> sent with "子智能体" prefix and parent task attribution on line 2.
func TestSubagentNeedsYouDelay(t *testing.T) {
	approveScreen := strings.Join([]string{
		"──────────────────────────────────────",
		"Would you like to run the following command?",
		"  $ npm test",
		"❯ 1. Yes, proceed (y)",
		"  2. No, cancel",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return approveScreen, "dig-1", true
	})

	sessID := "0123456789abcdef"
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Acme-Blog"}},
		Panes: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, Label: "博客改版", TerminalID: "t-parent"},
			{ID: "w1:p2", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusBlocked, Label: "WP2 下载按钮", TerminalID: "t-child"},
		},
	}
	lt := makeLineageTracker(
		map[string]livePaneInfo{
			"w1:p1": {PaneID: "w1:p1", WorkspaceID: "w1", TerminalID: "t-parent", Agent: "claude", Status: herdr.StatusWorking},
			"w1:p2": {PaneID: "w1:p2", WorkspaceID: "w1", TerminalID: "t-child", Agent: "codex", Status: herdr.StatusBlocked},
		},
		[]store.AgentLineage{
			{ChildPane: "w1:p2", ChildTermID: "t-child", ParentPane: "w1:p1", ParentTermID: "t-parent", State: store.LineageConfirmed, Source: store.LineageMetadata},
		},
	)
	s, sess, host := newTestNotifyServer(sessID, snap, lt)

	// Case A: handled before subagentNotifyDelay (70ms) -> cancelled, no alert.
	s.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      snap.Panes[1],
		Workspace: "Acme-Blog",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	time.Sleep(25 * time.Millisecond)
	s.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      herdr.Pane{ID: "w1:p2", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, Label: "WP2 下载按钮"},
		Workspace: "Acme-Blog",
		From:      herdr.StatusBlocked,
		To:        herdr.StatusWorking,
	})
	time.Sleep(90 * time.Millisecond)
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("subagent handled within delay still sent %+v", *notes)
	}
	mu.Unlock()

	// Case B: still blocked past subagentNotifyDelay -> sent with "子智能体" title and parent task.
	s.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      snap.Panes[1],
		Workspace: "Acme-Blog",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	got := waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("expected 1 subagent alert, got %d", len(got))
	}
	n := got[0]
	if n.TitleZh != "WP2 下载按钮：子智能体请求运行 npm test" || n.Title != "WP2 下载按钮: Subagent request to run npm test" {
		t.Fatalf("subagent titles: en=%q zh=%q", n.Title, n.TitleZh)
	}
	if n.BodyZh != "Codex 要运行命令：npm test\n由「博客改版」派出 · Codex · host-a" {
		t.Fatalf("subagent bodyZh = %q", n.BodyZh)
	}
	if n.Quiet {
		t.Fatal("subagent needs-you alert should not be quiet")
	}
	if len(n.Actions) != 0 || n.Answer != "" {
		t.Fatalf("subagent approval push must not attach quick-reply buttons or answer token: actions=%+v answer=%q", n.Actions, n.Answer)
	}
}

// 4. Confirmation wait: no question on screen -> recovers at 2s -> not sent;
// stays waiting through 6s -> sent as "等你处理" with fixed fallback text.
func TestConfirmWaitUnknownScreen(t *testing.T) {
	statusOnly := strings.Join([]string{
		"────────────────────────────────────────",
		"> ",
		"────────────────────────────────────────",
		"  ? for shortcuts   auto · Gemini 4 Neon · high",
	}, "\n")
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return statusOnly, "dig-empty", true
	})

	sessID := "1111222233334444"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "agy", AgentStatus: herdr.StatusBlocked}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Acme - Blog"}},
		Panes:      []herdr.Pane{pane},
	}
	s, sess, host := newTestNotifyServer(sessID, snap, nil)

	// Case A: recovers after first read (~25ms, representing 2s) -> no alert sent.
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Acme - Blog", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	time.Sleep(25 * time.Millisecond)
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Acme - Blog", From: herdr.StatusBlocked, To: herdr.StatusWorking})
	time.Sleep(90 * time.Millisecond)
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("transient blocked state sent alert: %+v", *notes)
	}
	mu.Unlock()

	// Case B: remains blocked through both confirmation waits (~65ms, representing 6s) -> sent.
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Acme - Blog", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got := waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("expected 1 confirm-wait alert, got %d", len(got))
	}
	n := got[0]
	if n.TitleZh != "等你处理：Acme - Blog" || n.Title != "Needs you: Acme - Blog" {
		t.Fatalf("confirm-wait titles: en=%q zh=%q", n.Title, n.TitleZh)
	}
	if strings.Contains(n.BodyZh, "Gemini 4 Neon") || n.BodyZh != "Antigravity CLI 停下来等你输入（没有读到具体问题）\nAntigravity CLI · host-a" {
		t.Fatalf("confirm-wait bodyZh = %q", n.BodyZh)
	}
	if n.Quiet {
		t.Fatal("confirm-wait alert should make a sound")
	}
}

// 5. Stopped with error: rate_limit in bgProber sends "出错停止" (not quiet)
// instead of "已完成" (quiet).
func TestFailedTurnSendsErrorStop(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	sessID := "aaaa1111bbbb2222"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		Label:        "修复登录跳转",
		AgentSession: &herdr.AgentSessionInfo{Value: bgSid1},
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Acme-Blog"}},
		Panes:      []herdr.Pane{pane},
	}
	s, sess, host := newTestNotifyServer(sessID, snap, nil)
	bg := newBgProber(nil)
	settled := make(chan struct{})
	close(settled)
	bg.panes["w1:p1"] = &bgPane{
		session:     bgSid1,
		round:       0,
		state:       bgNone,
		settled:     settled,
		failed:      "rate_limit",
		failedFresh: true,
		said:        "API Error: 429 rate_limit_error",
	}
	s.herdrSocks.setBg(sessID, bg)

	s.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      pane,
		Workspace: "Acme-Blog",
		From:      herdr.StatusWorking,
		To:        herdr.StatusDone,
	})
	got := waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("expected 1 failed alert, got %d", len(got))
	}
	n := got[0]
	if n.TitleZh != "出错停止：修复登录跳转" || n.Title != "Stopped with an error: 修复登录跳转" {
		t.Fatalf("failed titles: en=%q zh=%q", n.Title, n.TitleZh)
	}
	if n.BodyZh != "API 限流，这一轮没有完成\nClaude Code · host-a · Acme-Blog" {
		t.Fatalf("failed bodyZh = %q", n.BodyZh)
	}
	if n.Quiet {
		t.Fatal("error-stop notification should make a sound (Quiet=false)")
	}
}

// 6. Normal completion uses existing conversation title from convos.peek and is
// default muted (Quiet=true).
func TestDoneUsesConvoTitleAndIsQuiet(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	sessID := "cccc3333dddd4444"
	pane := herdr.Pane{
		ID:          "w1:p1",
		WorkspaceID: "w1",
		Agent:       "claude",
		AgentStatus: herdr.StatusDone,
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Acme-Blog"}},
		Panes:      []herdr.Pane{pane},
	}
	s, sess, host := newTestNotifyServer(sessID, snap, nil)
	p := convo.NewClaude()
	p.Feed([]byte(`{"type":"custom-title","customTitle":"修复登录跳转"}` + "\n"))
	s.convos.m = map[string]*convoState{
		sessID + "\x00w1:p1": {parser: p},
	}
	bg := newBgProber(nil)
	settled := make(chan struct{})
	close(settled)
	bg.panes["w1:p1"] = &bgPane{
		session: bgSid1,
		state:   bgNone,
		settled: settled,
		said:    "已修复重定向循环，测试全部通过。",
	}
	s.herdrSocks.setBg(sessID, bg)

	s.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      pane,
		Workspace: "Acme-Blog",
		From:      herdr.StatusWorking,
		To:        herdr.StatusDone,
	})
	got := waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("expected 1 done alert, got %d", len(got))
	}
	n := got[0]
	if n.TitleZh != "已完成：修复登录跳转" || n.Title != "Done: 修复登录跳转" {
		t.Fatalf("done titles: en=%q zh=%q", n.Title, n.TitleZh)
	}
	if n.BodyZh != "已修复重定向循环，测试全部通过。\nClaude Code · host-a · Acme-Blog" {
		t.Fatalf("done bodyZh = %q", n.BodyZh)
	}
	if !n.Quiet {
		t.Fatal("done notification should be quiet by default")
	}
}

// 7. Claude Code pending AskUserQuestion in log is used immediately.
func TestClaudePendingLogAsk(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return "", "", false
	})
	sessID := "eeee5555ffff6666"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "博客改版"}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Acme-Blog"}},
		Panes:      []herdr.Pane{pane},
	}
	s, sess, host := newTestNotifyServer(sessID, snap, nil)
	p := convo.NewClaude()
	p.Feed([]byte(`{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{"questions":[{"question":"首页用哪种布局？","options":[{"label":"单栏"},{"label":"双栏"},{"label":"卡片"}]}]}}]}}` + "\n"))
	s.convos.m = map[string]*convoState{
		sessID + "\x00w1:p1": {parser: p},
	}

	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Acme-Blog", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got := waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("expected 1 question alert, got %d", len(got))
	}
	n := got[0]
	if n.TitleZh != "博客改版：提问：首页用哪种布局？" || n.Title != "博客改版: Question: 首页用哪种布局？" {
		t.Fatalf("question titles: en=%q zh=%q", n.Title, n.TitleZh)
	}
	if n.BodyZh != "首页用哪种布局？（3 个选项）\nClaude Code · host-a · Acme-Blog" {
		t.Fatalf("question bodyZh = %q", n.BodyZh)
	}
}

// 8. Redesign A: Approve/reject buttons are attached ONLY when the final
// displayed command/question matches the raw screen text verbatim (unmasked &
// unclipped). Covers the review counterexample (echo + 200 alnum + && rm -rf build),
// a short command with password=..., and a normal short command.
func TestTruncatedCommandHasNoApproveButtons(t *testing.T) {
	makeScr := func(cmd string) string {
		return strings.Join([]string{
			"╭──────────────────────────────────────╮",
			"│ Bash command                         │",
			"│   " + cmd + " │",
			"│ Do you want to proceed?              │",
			"│ ❯ 1. Yes                             │",
			"│   2. No                              │",
			"╰──────────────────────────────────────╯",
			"Esc to cancel",
		}, "\n")
	}
	var curScr string
	var scrMu sync.Mutex
	setScr := func(s string) {
		scrMu.Lock()
		curScr = s
		scrMu.Unlock()
	}
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		scrMu.Lock()
		defer scrMu.Unlock()
		return curScr, "dig-cmd", true
	})
	sessID := "1234abcd5678ef00"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "发布脚本"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	s, sess, host := newTestNotifyServer(sessID, snap, nil)

	// Case 1: Review counterexample (echo + 200 alternating alnum + && rm -rf build) -> NO buttons.
	alnum200 := strings.Repeat("a1b2c3d4e5", 20)
	setScr(makeScr("echo " + alnum200 + " && rm -rf build"))
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got := waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("case 1: expected 1 alert, got %d", len(got))
	}
	if len(got[0].Actions) != 0 || got[0].Answer != "" {
		t.Fatalf("200-alnum command MUST NOT carry buttons: actions=%+v answer=%q body=%q", got[0].Actions, got[0].Answer, got[0].Body)
	}
	if got[0].URL != agentAddressForSession(sess, "w1:p1") {
		t.Fatalf("expected conversation URL %q, got %q", agentAddressForSession(sess, "w1:p1"), got[0].URL)
	}

	// Case 2: Short command containing password=demo123 -> masked -> NO buttons.
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusWorking})
	mu.Lock()
	*notes = nil
	mu.Unlock()
	setScr(makeScr("curl -u admin password=demo123"))
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got = waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("case 2: expected 1 alert, got %d", len(got))
	}
	if len(got[0].Actions) != 0 || got[0].Answer != "" {
		t.Fatalf("secret-masked short command MUST NOT carry buttons: actions=%+v answer=%q body=%q", got[0].Actions, got[0].Answer, got[0].Body)
	}
	if strings.Contains(got[0].Body, "demo123") || !strings.Contains(got[0].Body, "password=…") {
		t.Fatalf("expected masked password in body, got %q", got[0].Body)
	}

	// Case 3: Normal short command with verified log instance -> HAS buttons.
	const npmSID = "aaaaaaaa-1111-4111-8111-111111111155"
	const npmLog = "/home/user/.claude/projects/-work/" + npmSID + ".jsonl"
	s.herdrSocks.setLocatedProc(sessID, "w1:p1", 100, 200, "claude", npmSID, npmLog, "", time.Now())
	notifyTimingMu.Lock()
	prevLogHook := alertInstanceLogHook
	alertInstanceLogHook = func(_ *term.Session, _ string) ([]byte, bool) {
		return []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_npm","name":"Bash","input":{"command":"npm test"}}]}}` + "\n"), true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		alertInstanceLogHook = prevLogHook
		notifyTimingMu.Unlock()
	})
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusWorking})
	mu.Lock()
	*notes = nil
	mu.Unlock()
	setScr(makeScr("npm test"))
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got = waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("case 3: expected 1 alert, got %d", len(got))
	}
	if len(got[0].Actions) != 0 || got[0].Answer != "" {
		t.Fatalf("approval push must NOT carry quick-reply buttons or answer token: actions=%+v answer=%q body=%q", got[0].Actions, got[0].Answer, got[0].Body)
	}
}

// 9. Redesign B: Cached log questions are NEVER merged with live screen menus.
// Live screen menus always use only the screen's question, menu, and digest;
// when the screen has no menu, a pending log question is used as body text only
// with NO buttons and NO digest.
func TestStaleLogAskNotMergedWithLiveApproval(t *testing.T) {
	var curScr string
	var curDig string
	var curOK bool
	var scrMu sync.Mutex
	setScr := func(scr, dig string, ok bool) {
		scrMu.Lock()
		curScr, curDig, curOK = scr, dig, ok
		scrMu.Unlock()
	}
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		scrMu.Lock()
		defer scrMu.Unlock()
		return curScr, curDig, curOK
	})
	sessID := "2234abcd5678ef00"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "博客改版"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Acme-Blog"}}, Panes: []herdr.Pane{pane}}
	s, sess, host := newTestNotifyServer(sessID, snap, nil)

	// Cached log question: "部署到哪个环境" with Staging / Production.
	p := convo.NewClaude()
	p.Feed([]byte(`{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{"questions":[{"question":"部署到哪个环境？","options":[{"label":"Staging"},{"label":"Production"}]}]}}]}}` + "\n"))
	s.convos.m = map[string]*convoState{sessID + "\x00w1:p1": {parser: p}}

	// Case 1 (Review counterexample): Live screen asks "删除哪个数据库？" with Production / Test.
	// Overlapping option "Production" MUST NOT cause log question to replace screen question.
	dbDeleteScr := strings.Join([]string{
		"──────────────────────────────────────",
		"删除哪个数据库？",
		"❯ 1. Production",
		"  2. Test",
		"Enter to select · ↑/↓ to navigate · Esc to cancel",
	}, "\n")
	setScr(dbDeleteScr, "dig-db", true)
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Acme-Blog", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got := waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("case 1: expected 1 alert, got %d", len(got))
	}
	n := got[0]
	if !strings.Contains(n.BodyZh, "删除哪个数据库") || strings.Contains(n.BodyZh, "部署到哪个环境") {
		t.Fatalf("review counterexample failed: log question leaked onto live screen menu: bodyZh=%q", n.BodyZh)
	}
	if len(n.Actions) != 0 || n.Answer != "" {
		t.Fatalf("push alert must omit quick-reply actions/token, got actions=%+v answer=%q", n.Actions, n.Answer)
	}
	// Exercise notify.go:2973-2984 combined cached-log + live-screen path directly:
	// cached log question "部署到哪个环境" (Staging / Production) MUST NOT pollute
	// the live screen's question "删除哪个数据库" or menu (Production / Test).
	wLive, digLive := s.readWaitAsk(sess, pane)
	if digLive != "dig-db" || !strings.Contains(wLive.questionZh, "删除哪个数据库") || strings.Contains(wLive.questionZh, "部署到哪个环境") || len(wLive.menu) != 2 || wLive.menu[0].label != "Production" || wLive.menu[1].label != "Test" {
		t.Fatalf("readWaitAsk combined path leaked cached log onto live menu: w=%+v dig=%q", wLive, digLive)
	}

	// Case 2: Live screen shows Bash command approval with verified pending
	// instance -> uses screen approval, ignores cached log question.
	const bashSID = "bbbbbbbb-2222-4222-8222-222222222255"
	const bashLog = "/home/user/.claude/projects/-work/" + bashSID + ".jsonl"
	s.herdrSocks.setLocatedProc(sessID, "w1:p1", 100, 200, "claude", bashSID, bashLog, "", time.Now())
	notifyTimingMu.Lock()
	prevBashHook := alertInstanceLogHook
	alertInstanceLogHook = func(_ *term.Session, _ string) ([]byte, bool) {
		return []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_rm_build","name":"Bash","input":{"command":"rm -rf build"}}]}}` + "\n"), true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		alertInstanceLogHook = prevBashHook
		notifyTimingMu.Unlock()
	})
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Acme-Blog", From: herdr.StatusBlocked, To: herdr.StatusWorking})
	mu.Lock()
	*notes = nil
	mu.Unlock()
	approveScr := strings.Join([]string{
		"╭──────────────────────────────────────╮",
		"│ Bash command                         │",
		"│   rm -rf build                       │",
		"│ Do you want to proceed?              │",
		"│ ❯ 1. Yes                             │",
		"│   2. No                              │",
		"╰──────────────────────────────────────╯",
		"Esc to cancel",
	}, "\n")
	setScr(approveScr, "dig-bash", true)
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Acme-Blog", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got = waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("case 2: expected 1 alert, got %d", len(got))
	}
	n = got[0]
	if n.TitleZh != "博客改版：请求运行 rm -rf build" || !strings.Contains(n.BodyZh, "rm -rf build") || strings.Contains(n.BodyZh, "部署到哪个环境") {
		t.Fatalf("stale AskUserQuestion polluted live Bash approval: title=%q body=%q", n.TitleZh, n.BodyZh)
	}
	if len(n.Actions) != 0 || n.Answer != "" {
		t.Fatalf("live Bash push alert must omit quick-reply actions/token, got actions=%+v answer=%q", n.Actions, n.Answer)
	}
	wBash, digBash := s.readWaitAsk(sess, pane)
	if digBash != "dig-bash" || !strings.Contains(wBash.command, "rm -rf build") || strings.Contains(wBash.questionZh, "部署到哪个环境") || len(wBash.menu) != 2 || wBash.menu[0].label != "Yes" || wBash.menu[1].label != "No" {
		t.Fatalf("readWaitAsk combined path leaked cached log onto live Bash menu: w=%+v dig=%q", wBash, digBash)
	}

	// Case 3: Live screen has NO menu (status bar only) -> uses log question as text, NO buttons and NO digest.
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Acme-Blog", From: herdr.StatusBlocked, To: herdr.StatusWorking})
	mu.Lock()
	*notes = nil
	mu.Unlock()
	setScr("⏵⏵ bypass permissions on (shift+tab to cycle)\n? for shortcuts", "dig-status", true)
	w, dig := s.readWaitAsk(sess, pane)
	if w.kind != waitKindQuestion || dig != "" || w.complete || len(w.menu) != 0 || !strings.Contains(w.questionZh, "部署到哪个环境") {
		t.Fatalf("no-menu log fallback should carry text only (no menu, no digest): %+v dig=%q", w, dig)
	}
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Acme-Blog", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got = waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("case 3: expected 1 alert, got %d", len(got))
	}
	n = got[0]
	if !strings.Contains(n.BodyZh, "部署到哪个环境") || len(n.Actions) != 0 || n.Answer != "" {
		t.Fatalf("log-only notification must show log text with NO buttons: body=%q actions=%+v answer=%q", n.BodyZh, n.Actions, n.Answer)
	}
}

// 10. Fix #4: First bgProber probe without a baseline MUST NOT report a
// previous turn's error as "stopped with an error"; with a prior UUID or
// turnStart baseline it DOES report "stopped with an error".
func TestBgFailedBaselinePreventsStaleErrorAlert(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	sessID := "3234abcd5678ef00"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		Label:        "修复登录",
		AgentSession: &herdr.AgentSessionInfo{Value: bgSid1},
	}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	s, sess, host := newTestNotifyServer(sessID, snap, nil)

	oldTS := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano)
	oldTail := "\n@@corral-bg " + bgSid1 + "\n" + strings.Join([]string{
		`{"type":"user","uuid":"u1","message":{"content":"first"}}`,
		`{"type":"assistant","uuid":"a1","isApiErrorMessage":true,"error":"rate_limit","message":{"content":[{"type":"text","text":"429"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"t-old","timestamp":"` + oldTS + `"}`,
		`{"type":"user","uuid":"u2","message":{"content":"second"}}`,
		`{"type":"assistant","uuid":"a2","message":{"content":[{"type":"text","text":"All good now."}]}}`,
	}, "\n")

	// Case A: First probe with no prior baseline (and newer reply after old turn_duration)
	// -> MUST fall back to quiet "已完成", NOT "出错停止".
	bg := newBgProber(func(context.Context, []string, int) (map[string]bgRecord, error) {
		return parseBgTails([]byte(oldTail)), nil
	})
	s.herdrSocks.setBg(sessID, bg)
	bg.consider("w1:p1", "claude", herdr.StatusDone, bgSid1, 1)
	bg.once(context.Background())
	if got := bg.failed("w1:p1", 1); got != "" {
		t.Fatalf("first probe without baseline reported stale failed=%q", got)
	}
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(got) != 1 || got[0].TitleZh != "已完成：修复登录" || !got[0].Quiet {
		t.Fatalf("stale error should fall back to quiet Done: %+v", got)
	}

	// Case B: Subsequent turn with prior taken UUID baseline ("t-old" -> "t-new") -> reports "出错停止".
	newTS := time.Now().UTC().Format(time.RFC3339Nano)
	newTail := "\n@@corral-bg " + bgSid1 + "\n" + strings.Join([]string{
		`{"type":"user","uuid":"u3","message":{"content":"third"}}`,
		`{"type":"assistant","uuid":"a3","isApiErrorMessage":true,"error":"rate_limit","message":{"content":[{"type":"text","text":"429"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"t-new","timestamp":"` + newTS + `"}`,
	}, "\n")
	bg.read = func(context.Context, []string, int) (map[string]bgRecord, error) {
		return parseBgTails([]byte(newTail)), nil
	}
	bg.consider("w1:p1", "claude", herdr.StatusWorking, bgSid1, 2)
	bg.consider("w1:p1", "claude", herdr.StatusDone, bgSid1, 3)
	bg.once(context.Background())
	if got := bg.failed("w1:p1", 3); got != "rate_limit" {
		t.Fatalf("fresh failed turn with baseline got %q, want rate_limit", got)
	}
}

// 11. Fix #5: Closing a session while waiting on lineage confirmation MUST NOT
// send a completion notification.
func TestSessionClosedDuringLineageWaitSendsNoDone(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	notifyTimingMu.Lock()
	lineageConfirmWait = 250 * time.Millisecond
	notifyTimingMu.Unlock()

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	_, id := herdrReplyEnv(t, h, admin, hd)
	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	host := &store.Host{ID: sess.HostID, Name: "host-a"}
	lt := makeLineageTracker(
		map[string]livePaneInfo{
			"w1:p1": {PaneID: "w1:p1", WorkspaceID: "w1", TerminalID: "t-parent", Agent: "claude", Status: herdr.StatusWorking},
			"w1:p2": {PaneID: "w1:p2", WorkspaceID: "w1", TerminalID: "t-child", Agent: "codex", Status: herdr.StatusDone},
		},
		nil, // undecided -> enters waitParent
	)
	h.srv.herdrSocks.setLineage(id, lt)
	rs := newSeenRounds(nil, nil)
	rs.changed("w1:p2", herdr.StatusDone, "")
	h.srv.herdrSocks.setRounds(id, rs)

	h.srv.onHerdrTransition(sess, host, herdr.Transition{
		Pane:      herdr.Pane{ID: "w1:p2", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusDone, Label: "关闭测试"},
		Workspace: "Proj",
		From:      herdr.StatusWorking,
		To:        herdr.StatusDone,
	})
	// Close session & clear watcher state while paneParentWait is still waiting.
	time.Sleep(30 * time.Millisecond)
	h.srv.herdrSocks.set(id, "")
	h.srv.terms.CloseHost(me, sess.HostID, "closed in test")

	time.Sleep(320 * time.Millisecond)
	mu.Lock()
	got := append([]notify.Note(nil), (*notes)...)
	mu.Unlock()
	if len(got) != 0 {
		t.Fatalf("closed session still sent done alert: %+v", got)
	}
}

// 12. Fix #6: Concurrent write of confirmed lineage during waitParent MUST NOT
// race into returning ("", false).
func TestWaitParentConcurrentConfirmNoRace(t *testing.T) {
	for iter := 0; iter < 50; iter++ {
		lt := makeLineageTracker(
			map[string]livePaneInfo{
				"w1:p1": {PaneID: "w1:p1", WorkspaceID: "w1", TerminalID: "t-parent", Agent: "claude", Status: herdr.StatusWorking},
				"w1:p2": {PaneID: "w1:p2", WorkspaceID: "w1", TerminalID: "t-child", Agent: "codex", Status: herdr.StatusDone},
			},
			nil,
		)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			lt.mu.Lock()
			lt.rows = []store.AgentLineage{
				{ChildPane: "w1:p2", ChildTermID: "t-child", ParentPane: "w1:p1", ParentTermID: "t-parent", State: store.LineageConfirmed, Source: store.LineageToolLog},
			}
			lt.signalLocked()
			lt.mu.Unlock()
		}()
		parent, ok := lt.waitParent(ctx, "w1:p2")
		wg.Wait()
		cancel()
		if !ok || parent != "w1:p1" {
			t.Fatalf("iter %d: waitParent raced and returned (%q, %v), want (\"w1:p1\", true)", iter, parent, ok)
		}
	}
}

// 13. Redesign C: Subagent 30s delay uses a per-pane lastInput timestamp and a
// single re-arming timer:
// - pane_updated with unchanged screen does NOT postpone the alert;
// - real input (pane_input) resets the 30s countdown from the input timestamp;
// - input followed by the screen returning to its original digest STILL resets;
// - closing the session before alert fires cancels timers and clears all maps.
func TestSubagentDelayResetsOnInputOrScreenChange(t *testing.T) {
	approveScreen := strings.Join([]string{
		"──────────────────────────────────────",
		"Would you like to run the following command?",
		"  $ npm test",
		"❯ 1. Yes, proceed (y)",
		"  2. No, cancel",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	var digSeq atomic.Int32
	digSeq.Store(1)
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return approveScreen, "dig-" + string(rune('0'+digSeq.Load())), true
	})
	notifyTimingMu.Lock()
	subagentNotifyDelay = 100 * time.Millisecond
	notifyTimingMu.Unlock()

	sessID := "4234abcd5678ef00"
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Acme-Blog"}},
		Panes: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, Label: "博客改版", TerminalID: "t-parent"},
			{ID: "w1:p2", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusBlocked, Label: "WP2 下载按钮", TerminalID: "t-child"},
		},
	}
	lt := makeLineageTracker(
		map[string]livePaneInfo{
			"w1:p1": {PaneID: "w1:p1", WorkspaceID: "w1", TerminalID: "t-parent", Agent: "claude", Status: herdr.StatusWorking},
			"w1:p2": {PaneID: "w1:p2", WorkspaceID: "w1", TerminalID: "t-child", Agent: "codex", Status: herdr.StatusBlocked},
		},
		[]store.AgentLineage{
			{ChildPane: "w1:p2", ChildTermID: "t-child", ParentPane: "w1:p1", ParentTermID: "t-parent", State: store.LineageConfirmed, Source: store.LineageMetadata},
		},
	)
	s, sess, host := newTestNotifyServer(sessID, snap, lt)

	// Case A: Repeated pane_updated metadata events with unchanged screen ->
	// alert STILL fires right after subagentNotifyDelay (100ms), never starved.
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Acme-Blog", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	for i := 0; i < 4; i++ {
		time.Sleep(25 * time.Millisecond)
		s.noteHerdrPaneEvent(sessID, "pane_updated", json.RawMessage(`{"pane_id":"w1:p2"}`))
	}
	got := waitForNotes(t, notes, mu, 1, 150*time.Millisecond)
	if len(got) != 1 || got[0].TitleZh != "WP2 下载按钮：子智能体请求运行 npm test" {
		t.Fatalf("pane_updated must NOT postpone subagent alert, got %+v", got)
	}

	// Case B: One real pane_input at t=55ms -> resets countdown from input time
	// (no alert at t=115ms, fires after t=155ms).
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Acme-Blog", From: herdr.StatusBlocked, To: herdr.StatusWorking})
	mu.Lock()
	*notes = nil
	mu.Unlock()

	s.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Acme-Blog", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	time.Sleep(55 * time.Millisecond)
	s.noteHerdrPaneEvent(sessID, "pane_input", json.RawMessage(`{"pane_id":"w1:p2"}`))
	time.Sleep(60 * time.Millisecond) // t=115ms (past original 100ms, only 60ms after input)
	mu.Lock()
	earlyCount := len(*notes)
	mu.Unlock()
	if earlyCount != 0 {
		t.Fatalf("subagent alert fired early despite pane_input at 55ms: %d", earlyCount)
	}
	got = waitForNotes(t, notes, mu, 1, 200*time.Millisecond)
	if len(got) != 1 || got[0].TitleZh != "WP2 下载按钮：子智能体请求运行 npm test（第 2 次）" {
		t.Fatalf("expected subagent alert 100ms after pane_input, got %+v", got)
	}

	// Case C: Input changes screen and then returns screen to original digest (d1 == d0) ->
	// MUST STILL re-arm from input timestamp (never drop the input signal).
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Acme-Blog", From: herdr.StatusBlocked, To: herdr.StatusWorking})
	mu.Lock()
	*notes = nil
	mu.Unlock()

	digSeq.Store(1)
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Acme-Blog", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	time.Sleep(55 * time.Millisecond)
	digSeq.Store(2) // move cursor down
	s.noteHerdrPaneEvent(sessID, "pane_input", json.RawMessage(`{"pane_id":"w1:p2"}`))
	time.Sleep(5 * time.Millisecond)
	digSeq.Store(1) // move cursor back up -> screen restored to original digest d0
	s.noteHerdrPaneEvent(sessID, "pane_input", json.RawMessage(`{"pane_id":"w1:p2"}`))
	time.Sleep(55 * time.Millisecond) // t=115ms (past original 100ms, only 55ms after second input)
	mu.Lock()
	restoredEarly := len(*notes)
	mu.Unlock()
	if restoredEarly != 0 {
		t.Fatalf("input with restored screen digest must still reset timer, got %d early notes", restoredEarly)
	}
	got = waitForNotes(t, notes, mu, 1, 200*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("expected subagent alert after reset window on restored screen, got %d", len(got))
	}

	// Case D: Closing session BEFORE alert fires cancels timer and cleans ALL
	// waitAlerts maps (waiting, cancels, lastInput, sent).
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Acme-Blog", From: herdr.StatusBlocked, To: herdr.StatusWorking})
	mu.Lock()
	*notes = nil
	mu.Unlock()

	s.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Acme-Blog", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	time.Sleep(30 * time.Millisecond)
	s.noteHerdrPaneEvent(sessID, "pane_input", json.RawMessage(`{"pane_id":"w1:p2"}`))
	s.endSessionAlerts(sess)
	time.Sleep(150 * time.Millisecond)

	s.waitAlerts.mu.Lock()
	wLen, cLen, iLen, sLen := len(s.waitAlerts.waiting), len(s.waitAlerts.cancels), len(s.waitAlerts.lastInput), len(s.waitAlerts.sent)
	s.waitAlerts.mu.Unlock()
	if wLen != 0 || cLen != 0 || iLen != 0 || sLen != 0 {
		t.Fatalf("endSession before alert leaked waitAlerts maps: waiting=%d cancels=%d lastInput=%d sent=%d", wLen, cLen, iLen, sLen)
	}
	mu.Lock()
	afterClose := len(*notes)
	mu.Unlock()
	if afterClose != 0 {
		t.Fatalf("closed session before alert should send 0 notes, got %d", afterClose)
	}

	// Case E: Pane disappearing (StatusGone) stops timer and removes lastInput.
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Acme-Blog", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	time.Sleep(25 * time.Millisecond)
	s.noteHerdrPaneEvent(sessID, "pane_input", json.RawMessage(`{"pane_id":"w1:p2"}`))
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Acme-Blog", From: herdr.StatusBlocked, To: herdr.StatusGone})
	time.Sleep(150 * time.Millisecond)
	s.waitAlerts.mu.Lock()
	wLen, cLen, iLen = len(s.waitAlerts.waiting), len(s.waitAlerts.cancels), len(s.waitAlerts.lastInput)
	s.waitAlerts.mu.Unlock()
	if wLen != 0 || cLen != 0 || iLen != 0 {
		t.Fatalf("StatusGone leaked waitAlerts maps: waiting=%d cancels=%d lastInput=%d", wLen, cLen, iLen)
	}
}
