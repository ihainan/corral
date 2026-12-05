package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"golang.org/x/crypto/ssh"
)

func tmuxPaneLine(
	sock, srvPID, sessID, sessName string, attached int,
	winID string, winIdx int, winName string, winActive int,
	paneID string, paneIdx int, panePID int64, tty, cmd, cwd string,
	paneActive, paneDead, ephemeral int, title string,
) string {
	cols := []string{
		sock,
		srvPID,
		sessID,
		sessName,
		fmt.Sprintf("%d", attached),
		winID,
		fmt.Sprintf("%d", winIdx),
		winName,
		fmt.Sprintf("%d", winActive),
		paneID,
		fmt.Sprintf("%d", paneIdx),
		fmt.Sprintf("%d", panePID),
		tty,
		cmd,
		cwd,
		fmt.Sprintf("%d", paneActive),
		fmt.Sprintf("%d", paneDead),
		fmt.Sprintf("%d", ephemeral),
		title,
	}
	return strings.Join(cols, "\x1f")
}

func TestTmuxListPanesParsing(t *testing.T) {
	longTitle := strings.Repeat("字", 140)
	raw := strings.Join([]string{
		// Normal pane with spaces, pipe, Chinese in session/window names, and injected \x1f + control chars in title.
		tmuxPaneLine(
			"/tmp/tmux-1000/default", "1234", "$0", "项目 alpha | dev", 1,
			"@1", 0, "back | end", 1,
			"%3", 1, 5000, "/dev/pts/4", "claude", "/home/alice/my repo",
			1, 0, 0, "✳ Fix\x1fauth\x07\x1b[31m "+longTitle,
		),
		// Ephemeral Corral view session -> skipped.
		tmuxPaneLine(
			"/tmp/tmux-1000/default", "1234", "$9", "corral-view-abc", 1,
			"@1", 0, "back", 1,
			"%3", 1, 5000, "/dev/pts/4", "claude", "/home/alice/my repo",
			1, 0, 1, "ephemeral",
		),
		// Dead pane -> skipped.
		tmuxPaneLine(
			"/tmp/tmux-1000/default", "1234", "$0", "dev", 1,
			"@1", 0, "back", 1,
			"%4", 2, 5001, "/dev/pts/5", "bash", "/home/alice",
			0, 1, 0, "dead",
		),
		// Malformed line with bad pane_id -> skipped.
		tmuxPaneLine(
			"/tmp/tmux-1000/default", "1234", "$0", "dev", 1,
			"@1", 0, "back", 1,
			"notapane", 0, 5002, "/dev/pts/6", "bash", "/home/alice",
			0, 0, 0, "bad",
		),
		// Truncated line (<19 cols) -> skipped.
		"too\x1ffew\x1fcols",
	}, "\n")

	got := parseTmuxListPanes(raw)
	if len(got) != 1 {
		t.Fatalf("parseTmuxListPanes got %d records, want 1: %+v", len(got), got)
	}
	p := got[0]
	if p.ServerPID != "1234" || p.SessionID != "$0" || p.SessionName != "项目 alpha | dev" {
		t.Fatalf("unexpected session fields: %+v", p)
	}
	if p.WindowID != "@1" || p.WindowName != "back | end" || !p.WindowActive {
		t.Fatalf("unexpected window fields: %+v", p)
	}
	if p.PaneID != "%3" || p.PanePID != 5000 || p.PaneTTY != "/dev/pts/4" || p.CurrentPath != "/home/alice/my repo" || !p.PaneActive {
		t.Fatalf("unexpected pane fields: %+v", p)
	}
	if strings.ContainsAny(p.PaneTitle, "\x1f\x07\x1b") {
		t.Fatalf("control chars not stripped from pane title: %q", p.PaneTitle)
	}
	if len([]rune(p.PaneTitle)) > 120 {
		t.Fatalf("pane title not truncated to 120 runes: len=%d", len([]rune(p.PaneTitle)))
	}
}

func TestTmuxProcAssociationAndNestedTmux(t *testing.T) {
	// Two tmux servers (outer PID 1000, inner nested PID 2000) both have pane "%0".
	outerPane0 := tmuxPaneRecord{ServerPID: "1000", SessionID: "$0", WindowID: "@0", PaneID: "%0", PanePID: 1100, PaneTTY: "/dev/pts/1"}
	outerPane1 := tmuxPaneRecord{ServerPID: "1000", SessionID: "$0", WindowID: "@0", PaneID: "%1", PanePID: 1200, PaneTTY: "/dev/pts/2"}
	outerPane2 := tmuxPaneRecord{ServerPID: "1000", SessionID: "$0", WindowID: "@1", PaneID: "%2", PanePID: 1300, PaneTTY: "/dev/pts/3"}

	procs := []convoProc{
		// Inner nested tmux agent running in inner server 2000, pane %0, different TTY /dev/pts/9.
		// Must NOT match outerPane0 (server 1000, %0, /dev/pts/1).
		{pid: 9001, start: 500, fg: true, agent: "claude", sid: "11111111-1111-1111-1111-111111111111", tmuxServerPID: "2000", tmuxPane: "%0", tty: "/dev/pts/9", anc: []convoAnc{{pid: 2000, comm: "tmux"}}},
		// Env-stripped nested agent (no TMUX vars) with a nested tmux process in its ancestor chain -> must NOT match outerPane0!
		{pid: 9002, start: 510, fg: true, agent: "claude", sid: "22222222-2222-2222-2222-222222222222", tty: "/dev/pts/1", anc: []convoAnc{{pid: 2000, comm: "tmux: server"}, {pid: 1100, comm: "bash"}}},
		// Env-stripped legitimate agent (env -i) under outerPane1 (no nested tmux between it and PanePID 1200) -> MUST match outerPane1.
		{pid: 9003, start: 520, fg: true, agent: "codex", sid: "33333333-3333-3333-3333-333333333333", tty: "/dev/pts/2", anc: []convoAnc{{pid: 1205, comm: "env"}, {pid: 1200, comm: "bash"}}},
		// Multi-agent in outerPane2: parent Claude (pid 9010) spawned child Codex (pid 9011) in same pane -> parent (!under) must win.
		{pid: 9010, start: 600, fg: false, agent: "claude", sid: "44444444-4444-4444-4444-444444444444", tmuxServerPID: "1000", tmuxPane: "%2", tty: "/dev/pts/3", anc: []convoAnc{{pid: 1300, comm: "bash"}}},
		{pid: 9011, start: 650, fg: true, agent: "codex", sid: "55555555-5555-5555-5555-555555555555", tmuxServerPID: "1000", tmuxPane: "%2", tty: "/dev/pts/3", anc: []convoAnc{{pid: 9010, comm: "claude"}, {pid: 1300, comm: "bash"}}},
	}

	matched := matchTmuxPaneProcs([]tmuxPaneRecord{outerPane0, outerPane1, outerPane2}, procs)
	if got := matched[tmuxPaneMatchKey("1000", "%0")]; got != nil {
		t.Fatalf("outer %%0 should not match nested tmux processes, got pid=%d", got.pid)
	}
	if got := matched[tmuxPaneMatchKey("1000", "%1")]; got == nil || got.pid != 9003 {
		t.Fatalf("outer %%1 env-stripped fallback got %+v, want pid 9003", got)
	}
	if got := matched[tmuxPaneMatchKey("1000", "%2")]; got == nil || got.pid != 9010 {
		t.Fatalf("outer %%2 multi-agent disambiguation got %+v, want parent pid 9010", got)
	}
}

func TestTmuxSessionTrackerTransitionsAndRestart(t *testing.T) {
	tr := newTmuxSessionTracker()
	t0 := time.Unix(1733361600, 0)
	hostNow := t0.UnixMilli()

	pane0 := tmuxPaneRecord{ServerPID: "1000", SessionID: "$0", SessionName: "dev", WindowID: "@0", WindowIndex: 0, WindowName: "api", WindowActive: true, PaneID: "%0", PaneIndex: 0, PanePID: 100, PaneTTY: "/dev/pts/1", PaneActive: false, CurrentPath: "/home/alice/api", PaneTitle: "Fix API"}
	pane1 := tmuxPaneRecord{ServerPID: "1000", SessionID: "$0", SessionName: "dev", WindowID: "@0", WindowIndex: 0, WindowName: "api", WindowActive: true, PaneID: "%1", PaneIndex: 1, PanePID: 101, PaneTTY: "/dev/pts/2", PaneActive: true, CurrentPath: "/home/alice", PaneTitle: "bash"}
	pane2 := tmuxPaneRecord{ServerPID: "1000", SessionID: "$0", SessionName: "dev", WindowID: "@1", WindowIndex: 1, WindowName: "cli", WindowActive: false, PaneID: "%2", PaneIndex: 0, PanePID: 102, PaneTTY: "/dev/pts/3", PaneActive: true, CurrentPath: "/home/alice/cli", PaneTitle: "[ ! ] Action Required | Refactor"}

	sidA := "11111111-1111-1111-1111-111111111111"
	sidB := "22222222-2222-2222-2222-222222222222"
	sidC := "33333333-3333-3333-3333-333333333333"

	// 1. Initial scan (not primed yet): must NOT fire transitions, sets boundID and since from log mtime.
	pClaude := convoProc{pid: 500, start: 10, agent: "claude", sid: sidA, cwd: "/home/alice/api", tmuxServerPID: "1000", tmuxPane: "%0", tty: "/dev/pts/1", procStatus: "busy", wrote: hostNow - 2000}
	pCodex := convoProc{pid: 600, start: 20, agent: "codex", sid: sidB, cwd: "/home/alice/cli", tmuxServerPID: "1000", tmuxPane: "%2", tty: "/dev/pts/3", wrote: hostNow - 20000}
	res1 := tr.applyScan("dev", "", []tmuxPaneRecord{pane0, pane1, pane2}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2}, []convoProc{pClaude, pCodex}), nil, hostNow, t0)
	if res1.boundID != "$0" {
		t.Fatalf("initial scan boundID = %q, want $0", res1.boundID)
	}
	if len(res1.transitions) != 0 {
		t.Fatalf("initial scan should not fire transitions, got %+v", res1.transitions)
	}
	if res1.summary.Waiting != 1 || len(res1.summary.Workspaces) != 2 {
		t.Fatalf("unexpected initial summary: %+v", res1.summary)
	}
	if res1.summary.Workspaces[0].Agents[0].Status != herdr.StatusWorking || res1.summary.Workspaces[1].Agents[0].Status != herdr.StatusBlocked {
		t.Fatalf("unexpected initial agent statuses: %+v", res1.summary.Workspaces)
	}

	// 2. Claude transitions working -> blocked (permission prompt); Codex stays blocked.
	t1 := t0.Add(5 * time.Second)
	pClaude.procStatus = "waiting"
	pClaude.waitingFor = "permission prompt"
	res2 := tr.applyScan("dev", "$0", []tmuxPaneRecord{pane0, pane1, pane2}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2}, []convoProc{pClaude, pCodex}), nil, t1.UnixMilli(), t1)
	if len(res2.transitions) != 1 || res2.transitions[0].Pane.ID != "%0" || res2.transitions[0].To != herdr.StatusBlocked {
		t.Fatalf("expected working->blocked on %%0, got %+v", res2.transitions)
	}
	if res2.summary.Waiting != 2 {
		t.Fatalf("waiting = %d, want 2", res2.summary.Waiting)
	}

	// 3. Claude transitions blocked -> working -> idle (becomes done!).
	t2 := t1.Add(5 * time.Second)
	pClaude.procStatus = "busy"
	pClaude.waitingFor = ""
	res3 := tr.applyScan("dev", "$0", []tmuxPaneRecord{pane0, pane1, pane2}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2}, []convoProc{pClaude, pCodex}), nil, t2.UnixMilli(), t2)
	if len(res3.transitions) != 1 || res3.transitions[0].From != herdr.StatusBlocked || res3.transitions[0].To != herdr.StatusWorking {
		t.Fatalf("expected blocked->working on %%0, got %+v", res3.transitions)
	}
	t3 := t2.Add(5 * time.Second)
	pClaude.procStatus = "idle"
	res4 := tr.applyScan("dev", "$0", []tmuxPaneRecord{pane0, pane1, pane2}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2}, []convoProc{pClaude, pCodex}), nil, t3.UnixMilli(), t3)
	if len(res4.transitions) != 1 || res4.transitions[0].From != herdr.StatusWorking || res4.transitions[0].To != herdr.StatusDone {
		t.Fatalf("expected working->done on %%0, got %+v", res4.transitions)
	}
	if res4.summary.Workspaces[0].Agents[0].Status != herdr.StatusDone {
		t.Fatalf("expected %%0 status=done, got %q", res4.summary.Workspaces[0].Agents[0].Status)
	}

	// Mark %0 seen -> transitions done to idle.
	if _, changed := tr.markSeen("%0"); !changed {
		t.Fatal("markSeen should change %%0 from done to idle")
	}
	if tr.panes["%0"].status != herdr.StatusIdle {
		t.Fatalf("after markSeen %%0 status = %q, want idle", tr.panes["%0"].status)
	}

	// 4. Same pane %2 restarts/switches occupant from blocked Codex to idle Claude -> emits StatusGone for old blocked Codex and relocPanes.
	t4 := t3.Add(5 * time.Second)
	pane2Restarted := pane2
	pane2Restarted.PaneTitle = "Fresh Claude"
	pNewClaude := convoProc{pid: 777, start: 99, agent: "claude", sid: sidC, cwd: "/home/alice/cli", tmuxServerPID: "1000", tmuxPane: "%2", tty: "/dev/pts/3", procStatus: "idle"}
	res5 := tr.applyScan("dev", "$0", []tmuxPaneRecord{pane0, pane1, pane2Restarted}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2Restarted}, []convoProc{pClaude, pNewClaude}), nil, t4.UnixMilli(), t4)
	if len(res5.relocPanes) != 1 || res5.relocPanes[0] != "%2" {
		t.Fatalf("expected relocPanes=[%%2], got %+v", res5.relocPanes)
	}
	if len(res5.transitions) != 1 || res5.transitions[0].Pane.ID != "%2" || res5.transitions[0].From != herdr.StatusBlocked || res5.transitions[0].To != herdr.StatusGone {
		t.Fatalf("expected blocked->gone for restarted %%2, got %+v", res5.transitions)
	}
	if tr.panes["%2"].agent != "claude" || tr.panes["%2"].pid != 777 {
		t.Fatalf("%%2 occupant not updated: %+v", tr.panes["%2"])
	}

	// 5. Pane %0 agent exits back to plain shell -> removed from summary and emits gone transition + reloc.
	t5 := t4.Add(5 * time.Second)
	res6 := tr.applyScan("dev", "$0", []tmuxPaneRecord{pane0, pane1, pane2Restarted}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2Restarted}, []convoProc{pNewClaude}), nil, t5.UnixMilli(), t5)
	if len(res6.summary.Workspaces) != 1 || res6.summary.Workspaces[0].ID != "@1" {
		t.Fatalf("expected only @1 after %%0 exited, got %+v", res6.summary.Workspaces)
	}
	if len(res6.transitions) != 1 || res6.transitions[0].Pane.ID != "%0" || res6.transitions[0].To != herdr.StatusGone {
		t.Fatalf("expected gone transition for %%0, got %+v", res6.transitions)
	}

	// 6. Mark lost preserves last snapshot with Lost=true.
	bLost, changed := tr.markLost(t5.Add(30 * time.Second).UnixMilli())
	if !changed {
		t.Fatal("markLost should publish updated summary")
	}
	var lostSum tmuxSummary
	if err := json.Unmarshal(bLost, &lostSum); err != nil {
		t.Fatal(err)
	}
	if !lostSum.Lost || len(lostSum.Workspaces) != 1 {
		t.Fatalf("lost summary should keep last panes with Lost=true: %+v", lostSum)
	}
}

func TestTmuxAdaptiveInterval(t *testing.T) {
	if got := tmuxPollInterval(true, true); got != 5*time.Second {
		t.Fatalf("active+online = %v, want 5s", got)
	}
	if got := tmuxPollInterval(false, true); got != 15*time.Second {
		t.Fatalf("idle+online = %v, want 15s", got)
	}
	if got := tmuxPollInterval(true, false); got != 30*time.Second {
		t.Fatalf("active+offline = %v, want 30s", got)
	}
	if got := tmuxPollInterval(false, false); got != 30*time.Second {
		t.Fatalf("idle+offline = %v, want 30s", got)
	}

	// Verify watcher.nextInterval integrates eventHub focus state.
	h := newHarness(t)
	uid := int64(h.admin().do("GET", "/api/me", nil).json()["id"].(float64))
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: 1, hostConfig: "cfg"},
		sessions: map[string]*tmuxWatchedSession{"s1": {tracker: newTmuxSessionTracker()}},
	}
	w.sessions["s1"].tracker.panes["%0"] = &tmuxPaneState{status: herdr.StatusWorking}

	// No focused frontend -> 30s.
	if got := w.nextInterval(); got != 30*time.Second {
		t.Fatalf("no frontend nextInterval = %v, want 30s", got)
	}

	// Focused eventSub -> 5s when working, 15s when idle.
	sub := &eventSub{userID: uid, sendCh: make(chan []byte, 4), coverCh: make(chan []byte, 1)}
	sub.setFocused(true, "", time.Now(), time.Minute)
	h.srv.events.addSub(sub)
	defer h.srv.events.removeSub(sub)

	if got := w.nextInterval(); got != 5*time.Second {
		t.Fatalf("focused+working nextInterval = %v, want 5s", got)
	}
	w.sessions["s1"].tracker.panes["%0"].status = herdr.StatusIdle
	if got := w.nextInterval(); got != 15*time.Second {
		t.Fatalf("focused+idle nextInterval = %v, want 15s", got)
	}
}

func TestTmuxHostWatcherSharedAcrossSessions(t *testing.T) {
	h := newHarness(t)
	uid := int64(h.admin().do("GET", "/api/me", nil).json()["id"].(float64))

	sid1 := "11111111-1111-1111-1111-111111111111"
	sid2 := "22222222-2222-2222-2222-222222222222"
	nowSec := time.Now().Unix()

	scanOutput := strings.Join([]string{
		"tmuxpanes=" + strings.Join([]string{
			tmuxPaneLine("/tmp/tmux/default", "900", "$0", "alpha", 1, "@0", 0, "main", 1, "%0", 0, 100, "/dev/pts/1", "claude", "/home/alice/a", 1, 0, 0, "Alpha task"),
			tmuxPaneLine("/tmp/tmux/default", "900", "$1", "beta", 1, "@1", 0, "work", 1, "%5", 0, 200, "/dev/pts/2", "claude", "/home/alice/b", 1, 0, 0, "Beta task"),
		}, "\n"),
		fmt.Sprintf("hostnow=%d", nowSec),
		fmt.Sprintf("pid=501\nstart=10\nbtime=1700000000\nhz=100\nfg=1\nprocstart=10\nsid=%s\nlog=/home/alice/.claude/projects/a/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/home/alice/a\nanc=100:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=waiting\nwaitingfor=permission prompt\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%0", sid1, sid1, nowSec),
		fmt.Sprintf("pid=502\nstart=20\nbtime=1700000000\nhz=100\nfg=1\nprocstart=20\nsid=%s\nlog=/home/alice/.claude/projects/b/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/2\ncwd=/home/alice/b\nanc=200:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=busy\nwaitingfor=\nTMUX=/tmp/tmux/default,900,1\nTMUX_PANE=%%5", sid2, sid2, nowSec),
	}, "\x00")

	var scans atomic.Int32
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		scans.Add(1)
		return []byte(scanOutput), nil
	}

	s1 := &term.Session{ID: "tmux-sess-1", OwnerID: uid, HostID: 1, HostName: "box", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "alpha"}
	s1.SetTmuxSessionID("$0")
	s2 := &term.Session{ID: "tmux-sess-2", OwnerID: uid, HostID: 1, HostName: "box", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "beta"}
	s2.SetTmuxSessionID("$1")
	host := &store.Host{ID: 1, Name: "box"}

	h.srv.tmuxWatch.add(s1, host)
	h.srv.tmuxWatch.add(s2, host)
	t.Cleanup(func() {
		h.srv.tmuxWatch.remove(s1)
		h.srv.tmuxWatch.remove(s2)
	})

	// Trigger one synchronous scan on the shared host watcher.
	h.srv.tmuxWatch.mu.Lock()
	if len(h.srv.tmuxWatch.hosts) != 1 {
		h.srv.tmuxWatch.mu.Unlock()
		t.Fatalf("expected 1 shared host watcher for 2 sessions, got %d", len(h.srv.tmuxWatch.hosts))
	}
	w := h.srv.tmuxWatch.sessToHost[s1.ID]
	h.srv.tmuxWatch.mu.Unlock()

	w.scanOnce(context.Background())

	var sum1, sum2 tmuxSummary
	if err := json.Unmarshal(s1.Info().Meta, &sum1); err != nil {
		t.Fatalf("s1 meta unmarshal failed: %v (raw=%s)", err, string(s1.Info().Meta))
	}
	if err := json.Unmarshal(s2.Info().Meta, &sum2); err != nil {
		t.Fatalf("s2 meta unmarshal failed: %v (raw=%s)", err, string(s2.Info().Meta))
	}
	if len(sum1.Workspaces) != 1 || len(sum1.Workspaces[0].Agents) != 1 || sum1.Workspaces[0].Agents[0].PaneID != "%0" || sum1.Workspaces[0].Agents[0].Status != herdr.StatusBlocked {
		t.Fatalf("unexpected s1 summary: %+v", sum1)
	}
	if len(sum2.Workspaces) != 1 || len(sum2.Workspaces[0].Agents) != 1 || sum2.Workspaces[0].Agents[0].PaneID != "%5" || sum2.Workspaces[0].Agents[0].Status != herdr.StatusWorking {
		t.Fatalf("unexpected s2 summary: %+v", sum2)
	}
	if badge := h.srv.agentsWaiting(uid); badge != 1 {
		t.Fatalf("agentsWaiting(uid) = %d, want 1", badge)
	}
}

func TestTmuxConvoPerPaneKeyAndCrossSessionOwnership(t *testing.T) {
	// 1. validSessionPane & convoStateKey unit checks.
	if !validSessionPane("tmux", "%0") || !validSessionPane("tmux", "%123") {
		t.Fatal("validSessionPane must accept tmux %N pane IDs")
	}
	if validSessionPane("tmux", "w1:p1") || validSessionPane("tmux", "../bad") {
		t.Fatal("validSessionPane must reject non-tmux pane IDs on tmux sessions")
	}
	if !validSessionPane("herdr", "w1:p1") || validSessionPane("herdr", "%0") {
		t.Fatal("validSessionPane must keep herdr rules intact")
	}

	tmuxSess := &term.Session{ID: "sid-tmux", Persistence: store.PersistTmux}
	if got := convoStateKey(tmuxSess, "%0"); got != "sid-tmux\x00%0" {
		t.Fatalf("convoStateKey(tmux, %%0) = %q, want sid-tmux\\x00%%0", got)
	}
	if got := convoStateKey(tmuxSess, "%2"); got != "sid-tmux\x00%2" {
		t.Fatalf("convoStateKey(tmux, %%2) = %q, want sid-tmux\\x00%%2", got)
	}
	if got := convoStateKey(tmuxSess, ""); got != "sid-tmux\x00" {
		t.Fatalf("convoStateKey(tmux, \"\") = %q, want legacy sid-tmux\\x00", got)
	}

	// 2. End-to-end HTTP conversation check via fake SSH + SFTP:
	//    per-pane JSONL reading (%0 vs %2), legacy active-pane read (no pane),
	//    and cross-session 403 rejection (%9 in $1).
	h := newHarness(t)
	admin := h.admin()
	sftpRoot := t.TempDir()
	sid0 := "11111111-1111-1111-1111-111111111111"
	sid2 := "22222222-2222-2222-2222-222222222222"
	log0 := filepath.Join(sftpRoot, sid0+".jsonl")
	log2 := filepath.Join(sftpRoot, sid2+".jsonl")
	if err := os.WriteFile(log0, []byte(`{"type":"user","uuid":"u0","message":{"role":"user","content":"hello pane zero"}}`+"\n"+`{"type":"assistant","uuid":"a0","message":{"role":"assistant","content":[{"type":"text","text":"reply from pane zero"}]}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log2, []byte(`{"type":"user","uuid":"u2","message":{"role":"user","content":"hello pane two"}}`+"\n"+`{"type":"assistant","uuid":"a2","message":{"role":"assistant","content":[{"type":"text","text":"reply from pane two"}]}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	nowSec := time.Now().Unix()
	proc0 := fmt.Sprintf("pid=501\nstart=10\nbtime=1700000000\nhz=100\nfg=1\nprocstart=10\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/home/alice/a\nanc=100:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%0", sid0, log0, nowSec)
	proc2 := fmt.Sprintf("pid=502\nstart=20\nbtime=1700000000\nhz=100\nfg=1\nprocstart=20\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/2\ncwd=/home/alice/b\nanc=200:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%2", sid2, log2, nowSec)
	tmuxAllOut := strings.Join([]string{
		"tmuxpanes=" + strings.Join([]string{
			tmuxPaneLine("/tmp/tmux/default", "900", "$0", "dev", 1, "@0", 0, "backend", 1, "%0", 0, 100, "/dev/pts/1", "claude", "/home/alice/a", 1, 0, 0, "Pane Zero"),
			tmuxPaneLine("/tmp/tmux/default", "900", "$0", "dev", 1, "@1", 1, "frontend", 0, "%2", 0, 200, "/dev/pts/2", "claude", "/home/alice/b", 1, 0, 0, "Pane Two"),
			tmuxPaneLine("/tmp/tmux/default", "900", "$1", "other", 1, "@9", 0, "secret", 1, "%9", 0, 300, "/dev/pts/9", "claude", "/home/alice/s", 1, 0, 0, "Other Session"),
		}, "\n"),
		fmt.Sprintf("hostnow=%d", nowSec),
		proc0,
		proc2,
	}, "\x00")
	// Legacy locate reply (active pane = %0).
	tmuxLegacyOut := strings.Join([]string{
		"tmux=%0 900 /dev/pts/1 Pane Zero",
		fmt.Sprintf("hostnow=%d", nowSec),
		proc0,
		proc2,
	}, "\x00")

	srv := h.sshServer(sftpRoot)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case cmd == convoLocateTmuxAllCommand():
			return sshExecReply(tmuxAllOut, 0)
		case cmd == tmuxResolveSessionIDCommand("dev"):
			return sshExecReply("$0\n", 0)
		case strings.Contains(cmd, ` corral 'tmux' 'dev' '%9'`):
			return sshExecReply("tmux=%0 900 /dev/pts/1 Pane Zero\x00paneother=1\x00hostnow="+fmt.Sprintf("%d", nowSec)+"\x00", 0)
		case strings.Contains(cmd, ` corral 'tmux' 'dev' ''`):
			return sshExecReply(tmuxLegacyOut, 0)
		case strings.Contains(cmd, ` corral 'tmux' 'dev' '%0'`):
			return sshExecReply("tmux=%0 900 /dev/pts/1 Pane Zero\x00panetty=/dev/pts/1\x00panetitle=Pane Zero\x00hostnow="+fmt.Sprintf("%d", nowSec)+"\x00"+proc0+"\x00"+proc2+"\x00", 0)
		case strings.Contains(cmd, ` corral 'tmux' 'dev' '%2'`):
			return sshExecReply("tmux=%0 900 /dev/pts/1 Pane Zero\x00panetty=/dev/pts/2\x00panetitle=Pane Two\x00hostnow="+fmt.Sprintf("%d", nowSec)+"\x00"+proc0+"\x00"+proc2+"\x00", 0)
		case strings.Contains(cmd, "capture-pane -p -t") && strings.Contains(cmd, `'%2'`):
			screenBody := "Do you want to proceed?\n❯ 1. Yes\n  2. No\n"
			return sshExecReply(fmt.Sprintf("%d\n%s%s", len(screenBody), screenBody, screenBody), 0)
		case strings.Contains(cmd, "sessions/"):
			return sshExecReply("", 0)
		}
		return nil
	})

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "tmux", "tmux_session": "dev",
	})
	mustStatus(t, hr, http.StatusCreated, "create tmux host")
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(hr.json()["id"].(float64))})
	mustStatus(t, sr, http.StatusCreated, "open tmux session")
	sessID := sr.json()["id"].(string)

	// Wait until the tmux watcher has published its first summary (binding $0).
	eventually(t, "tmux watcher did not publish initial summary", func() bool {
		uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
		s, err := h.terms.Get(uid, sessID)
		return err == nil && len(s.Info().Meta) > 0 && s.CurrentTmuxSessionID() == "$0"
	})

	// Cross-session pane %9 (belongs to $1, not $0) MUST be rejected with 403 Forbidden.
	rForbidden := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane=%259", nil)
	mustStatus(t, rForbidden, http.StatusForbidden, "cross-session tmux pane must be forbidden")
	if code := rForbidden.code(); code != "pane_not_in_session" {
		t.Fatalf("forbidden error code = %q, want pane_not_in_session (body=%s)", code, string(rForbidden.Body))
	}

	// Reading %0 and %2 returns each pane's own conversation and keeps separate convoState entries.
	r0 := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane=%250&look=lookid-12345678", nil)
	mustStatus(t, r0, http.StatusOK, "pane %0 conversation")
	if !strings.Contains(string(r0.Body), "reply from pane zero") || strings.Contains(string(r0.Body), "reply from pane two") {
		t.Fatalf("pane %%0 conversation mismatch: %s", string(r0.Body))
	}

	r2 := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane=%252&look=lookid-87654321", nil)
	mustStatus(t, r2, http.StatusOK, "pane %2 conversation")
	if !strings.Contains(string(r2.Body), "reply from pane two") || strings.Contains(string(r2.Body), "reply from pane zero") {
		t.Fatalf("pane %%2 conversation mismatch: %s", string(r2.Body))
	}

	// Backward compatibility: omitting pane reads the active pane (%0) under legacy key.
	rLegacy := admin.do("GET", "/api/sessions/"+sessID+"/conversation", nil)
	mustStatus(t, rLegacy, http.StatusOK, "legacy no-pane conversation")
	if !strings.Contains(string(rLegacy.Body), "reply from pane zero") {
		t.Fatalf("legacy conversation mismatch: %s", string(rLegacy.Body))
	}

	st0 := h.srv.convos.peek(sessID + "\x00%0")
	st2 := h.srv.convos.peek(sessID + "\x00%2")
	stLegacy := h.srv.convos.peek(sessID + "\x00")
	if st0 == nil || st2 == nil || stLegacy == nil || st0 == st2 || st0 == stLegacy {
		t.Fatalf("expected distinct convoState entries, got st0=%p st2=%p stLegacy=%p", st0, st2, stLegacy)
	}
	if !h.srv.looks.recent(sessID, "%0") || !h.srv.looks.recent(sessID, "%2") {
		t.Fatal("expected look tracking to record tmux panes %%0 and %%2")
	}

	// Unlook accepts tmux %0 pane ID without affecting %2.
	rUnlook := admin.do("POST", "/api/sessions/"+sessID+"/conversation/unlook", map[string]any{
		"pane": "%0",
		"look": "lookid-12345678",
	})
	mustStatus(t, rUnlook, http.StatusNoContent, "unlook tmux pane")
	if h.srv.looks.recent(sessID, "%0") {
		t.Fatal("expected %%0 to be unlooked immediately")
	}
	if !h.srv.looks.recent(sessID, "%2") {
		t.Fatal("unlooking %%0 must not affect %%2")
	}

	// Inactive tmux pane %2 supports approval screen read via convoPress (while active pane is %0).
	rScreen := admin.do("POST", "/api/sessions/"+sessID+"/conversation/screen", map[string]any{
		"pane":    "%2",
		"pid":     502,
		"start":   20,
		"session": sid2,
	})
	mustStatus(t, rScreen, http.StatusOK, "inactive tmux pane %2 screen read")
	if !strings.Contains(string(rScreen.Body), "Do you want to proceed?") {
		t.Fatalf("inactive pane %%2 screen response mismatch: %s", string(rScreen.Body))
	}

	// Cross-session pane %9 is also rejected with 403 on convoPress.
	rPressForbidden := admin.do("POST", "/api/sessions/"+sessID+"/conversation/screen", map[string]any{
		"pane":    "%9",
		"pid":     502,
		"start":   20,
		"session": sid2,
	})
	mustStatus(t, rPressForbidden, http.StatusForbidden, "cross-session pane on convoPress must be forbidden")
	if code := rPressForbidden.code(); code != "pane_not_in_session" {
		t.Fatalf("convoPress forbidden code = %q, want pane_not_in_session", code)
	}

	// Bad pane format rejected with 400.
	rBad := admin.do("GET", "/api/sessions/"+sessID+"/conversation?pane=w1:p1", nil)
	mustStatus(t, rBad, http.StatusBadRequest, "herdr pane id on tmux session must be 400")
}

func TestTmuxNotificationsAndViewingSuppression(t *testing.T) {
	approvalScreen := "──────────────\nBash command\nnpm test\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return approvalScreen, "", true
	})

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	sess := &term.Session{
		ID:          "tmux-notify-sess",
		OwnerID:     uid,
		HostID:      1,
		HostName:    "devbox",
		HostConfig:  "cfg1",
		Persistence: store.PersistTmux,
		TmuxSession: "dev",
	}
	sess.SetTmuxSessionID("$0")
	host := &store.Host{ID: 1, Name: "devbox"}

	sidA := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	sidB := "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	var scanMu sync.Mutex
	var currentScan string
	setScan := func(p0Status, p0Wait, p2Status, p2Wait string) {
		nowSec := time.Now().Unix()
		s := strings.Join([]string{
			"tmuxpanes=" + strings.Join([]string{
				// Window 0 (focused): %0
				tmuxPaneLine("/tmp/tmux/default", "900", "$0", "dev", 1, "@0", 0, "backend", 1, "%0", 0, 100, "/dev/pts/1", "claude", "/home/alice/api", 1, 0, 0, "API Task"),
				// Window 1 (background): %2
				tmuxPaneLine("/tmp/tmux/default", "900", "$0", "dev", 1, "@1", 1, "frontend", 0, "%2", 0, 200, "/dev/pts/2", "claude", "/home/alice/web", 1, 0, 0, "Web Task"),
			}, "\n"),
			fmt.Sprintf("hostnow=%d", nowSec),
			fmt.Sprintf("pid=501\nstart=10\nbtime=1700000000\nhz=100\nfg=1\nprocstart=10\nsid=%s\nlog=/home/alice/.claude/projects/a/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/home/alice/api\nanc=100:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=%s\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%0", sidA, sidA, nowSec, p0Status, p0Wait),
			fmt.Sprintf("pid=502\nstart=20\nbtime=1700000000\nhz=100\nfg=1\nprocstart=20\nsid=%s\nlog=/home/alice/.claude/projects/b/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/2\ncwd=/home/alice/web\nanc=200:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=%s\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%2", sidB, sidB, nowSec, p2Status, p2Wait),
		}, "\x00")
		scanMu.Lock()
		currentScan = s
		scanMu.Unlock()
	}

	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		scanMu.Lock()
		s := currentScan
		scanMu.Unlock()
		return []byte(s), nil
	}

	setScan("busy", "", "busy", "")
	// Attach directly without background loop racing our deterministic scanOnce calls.
	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch,
		key: tmuxHostKey{ownerID: uid, hostID: 1, hostConfig: "cfg1"},
		sessions: map[string]*tmuxWatchedSession{
			sess.ID: {sess: sess, host: host, tracker: newTmuxSessionTracker()},
		},
		nudgeCh: make(chan struct{}, 1),
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		h.srv.tmuxWatch.remove(sess)
		h.srv.notifyWg.Wait()
	})

	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	// Prime scan (both working): no notifications.
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("prime scan sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()

	// 1. %0 enters blocked -> sends "needs" notification with URL pointing to /agents?s=...&pane=%250.
	setScan("waiting", "permission prompt", "busy", "")
	w.scanOnce(context.Background())
	got := waitForNotes(t, notes, mu, 1, time.Second)
	if got[0].Kind != "needs" || !strings.Contains(got[0].URL, "pane=%250") {
		t.Fatalf("unexpected blocked notification: %+v", got[0])
	}
	if len(got[0].Actions) != 0 {
		t.Fatalf("tmux notification should not attach herdr-only push actions: %+v", got[0].Actions)
	}

	// 2. %0 leaves blocked -> sends quiet "handled" replacement alert.
	resetNotes()
	setScan("busy", "", "busy", "")
	w.scanOnce(context.Background())
	got = waitForNotes(t, notes, mu, 1, time.Second)
	if got[0].Kind != "handled" || !got[0].Replace {
		t.Fatalf("expected handled replacement note, got %+v", got[0])
	}

	// 3. %0 finishes (working -> done) -> sends quiet "done" notification.
	resetNotes()
	setScan("idle", "", "busy", "")
	w.scanOnce(context.Background())
	got = waitForNotes(t, notes, mu, 1, time.Second)
	if got[0].Kind != "done" || !got[0].Quiet {
		t.Fatalf("expected quiet done note, got %+v", got[0])
	}

	// 4. Viewing suppression via AgentsChat (looks.note on %2): %2 going blocked does NOT push.
	resetNotes()
	h.srv.looks.note(sess.ID, "%2", "lookid-aaaaaaaa")
	setScan("idle", "", "waiting", "permission prompt")
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("pane being viewed in AgentsChat should not push, got %+v", *notes)
	}
	mu.Unlock()
	h.srv.looks.end(sess.ID, "%2", "lookid-aaaaaaaa")

	// Reset both to working for terminal-tab visibility test.
	setScan("busy", "", "busy", "")
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()
	resetNotes()

	// 5. Viewing terminal tab (vis.set on sess):
	//    %0 (in focused window @0) going blocked is suppressed,
	//    while %2 (in background window @1) going blocked STILL pushes!
	ls := &liveSocket{}
	h.srv.vis.set(sess.ID, ls, true)
	defer h.srv.vis.drop(sess.ID, ls)

	setScan("waiting", "permission prompt", "waiting", "permission prompt")
	w.scanOnce(context.Background())
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 1 || !strings.Contains((*notes)[0].URL, "pane=%252") {
		t.Fatalf("expected only background window pane %%2 to notify while viewing terminal tab, got %+v", *notes)
	}
	mu.Unlock()
}
