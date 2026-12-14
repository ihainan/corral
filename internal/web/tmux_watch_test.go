package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"golang.org/x/crypto/ssh"
)

func tmuxPaneLineZoomed(
	sock, srvPID, sessID, sessName string, attached int,
	winID string, winIdx int, winName string, winActive, winZoomed int,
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
		fmt.Sprintf("%d", winZoomed),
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
	return strings.Join(cols, `\037`)
}

func tmuxPaneLine(
	sock, srvPID, sessID, sessName string, attached int,
	winID string, winIdx int, winName string, winActive int,
	paneID string, paneIdx int, panePID int64, tty, cmd, cwd string,
	paneActive, paneDead, ephemeral int, title string,
) string {
	return tmuxPaneLineZoomed(
		sock, srvPID, sessID, sessName, attached,
		winID, winIdx, winName, winActive, 0,
		paneID, paneIdx, panePID, tty, cmd, cwd,
		paneActive, paneDead, ephemeral, title,
	)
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
	res1 := tr.applyScan("dev", "", "", "", []tmuxPaneRecord{pane0, pane1, pane2}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2}, []convoProc{pClaude, pCodex}), nil, hostNow, t0, nil)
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
	res2 := tr.applyScan("dev", "$0", "1000", "", []tmuxPaneRecord{pane0, pane1, pane2}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2}, []convoProc{pClaude, pCodex}), nil, t1.UnixMilli(), t1, nil)
	if len(res2.transitions) != 1 || res2.transitions[0].tr.Pane.ID != "%0" || res2.transitions[0].tr.To != herdr.StatusBlocked {
		t.Fatalf("expected working->blocked on %%0, got %+v", res2.transitions)
	}
	if res2.summary.Waiting != 2 {
		t.Fatalf("waiting = %d, want 2", res2.summary.Waiting)
	}

	// 3. Claude transitions blocked -> working -> idle (becomes done!).
	t2 := t1.Add(5 * time.Second)
	pClaude.procStatus = "busy"
	pClaude.waitingFor = ""
	res3 := tr.applyScan("dev", "$0", "1000", "", []tmuxPaneRecord{pane0, pane1, pane2}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2}, []convoProc{pClaude, pCodex}), nil, t2.UnixMilli(), t2, nil)
	if len(res3.transitions) != 1 || res3.transitions[0].tr.From != herdr.StatusBlocked || res3.transitions[0].tr.To != herdr.StatusWorking {
		t.Fatalf("expected blocked->working on %%0, got %+v", res3.transitions)
	}
	t3 := t2.Add(5 * time.Second)
	pClaude.procStatus = "idle"
	res4 := tr.applyScan("dev", "$0", "1000", "", []tmuxPaneRecord{pane0, pane1, pane2}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2}, []convoProc{pClaude, pCodex}), nil, t3.UnixMilli(), t3, nil)
	if len(res4.transitions) != 1 || res4.transitions[0].tr.From != herdr.StatusWorking || res4.transitions[0].tr.To != herdr.StatusDone {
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
	res5 := tr.applyScan("dev", "$0", "1000", "", []tmuxPaneRecord{pane0, pane1, pane2Restarted}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2Restarted}, []convoProc{pClaude, pNewClaude}), nil, t4.UnixMilli(), t4, nil)
	if len(res5.relocPanes) != 1 || res5.relocPanes[0] != "%2" {
		t.Fatalf("expected relocPanes=[%%2], got %+v", res5.relocPanes)
	}
	if len(res5.transitions) != 1 || res5.transitions[0].tr.Pane.ID != "%2" || res5.transitions[0].tr.From != herdr.StatusBlocked || res5.transitions[0].tr.To != herdr.StatusGone {
		t.Fatalf("expected blocked->gone for restarted %%2, got %+v", res5.transitions)
	}
	if tr.panes["%2"].agent != "claude" || tr.panes["%2"].pid != 777 {
		t.Fatalf("%%2 occupant not updated: %+v", tr.panes["%2"])
	}

	// 5. Pane %0 agent exits back to plain shell -> retained as normal exited agent
	// (Exited=true, Status=idle) while still emitting gone transition, then pruned after retention TTL.
	t5 := t4.Add(5 * time.Second)
	res6 := tr.applyScan("dev", "$0", "1000", "", []tmuxPaneRecord{pane0, pane1, pane2Restarted}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2Restarted}, []convoProc{pNewClaude}), nil, t5.UnixMilli(), t5, nil)
	if len(res6.transitions) != 1 || res6.transitions[0].tr.Pane.ID != "%0" || res6.transitions[0].tr.To != herdr.StatusGone {
		t.Fatalf("expected gone transition for %%0, got %+v", res6.transitions)
	}
	var foundExited0 *herdrAgent
	for _, ws := range res6.summary.Workspaces {
		for i := range ws.Agents {
			if ws.Agents[i].PaneID == "%0" {
				foundExited0 = &ws.Agents[i]
			}
		}
	}
	if foundExited0 == nil || !foundExited0.Exited || foundExited0.Status != herdr.StatusIdle || foundExited0.ExitAbnormal {
		t.Fatalf("expected %%0 retained as normal exited idle agent, got %+v", foundExited0)
	}
	// After exitedAgentRetention elapses, %0 is pruned leaving only @1.
	t6 := t5.Add(exitedAgentRetention + time.Second)
	res7 := tr.applyScan("dev", "$0", "1000", "", []tmuxPaneRecord{pane0, pane1, pane2Restarted}, matchTmuxPaneProcs([]tmuxPaneRecord{pane0, pane1, pane2Restarted}, []convoProc{pNewClaude}), nil, t6.UnixMilli(), t6, nil)
	if len(res7.summary.Workspaces) != 1 || res7.summary.Workspaces[0].ID != "@1" {
		t.Fatalf("expected only @1 after %%0 exit retention expired, got %+v", res7.summary.Workspaces)
	}

	// 6. Mark lost preserves last snapshot with Lost=true.
	bLost, changed := tr.markLost(t6.Add(30 * time.Second).UnixMilli())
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
		case strings.Contains(cmd, ` corral 'tmux_all' `):
			return sshExecReply(tmuxAllOut, 0)
		case cmd == tmuxResolveSessionIDCommand("dev"):
			return sshExecReply("$0 900 /tmp/tmux/default\n", 0)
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
	_ = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 1 || !strings.Contains((*notes)[0].URL, "pane=%252") {
		t.Fatalf("expected only background window pane %%2 to notify while viewing terminal tab, got %+v", *notes)
	}
	mu.Unlock()
}

func TestTmuxListPanesEscaped35aSampleAndMaliciousFields(t *testing.T) {
	// Exact tmux 3.5a sample line reported from e2e-scene.sh实测 (19-col format with \037 delimiters).
	sample35a := `/tmp/tmux-1000/default\037504\037$6\037dev\0371\037@7\0370\037backend\0371\037%8\0370\037244005\037/dev/pts/5\037python3\037/home/alice/proj-api\0370\0370\0370\037Approve DB migration`
	// 20-col escaped line with \\ -> \, \007 control char (stripped), \037 inside title (kept in title and stripped), zoomed=1.
	escaped20 := strings.Join([]string{
		`/tmp/tmux-1000/default`,
		`504`,
		`$6`,
		`dev\\prod`,
		`1`,
		`@8`,
		`1`,
		`win\\name`,
		`1`,
		`1`, // window_zoomed_flag=1
		`%9`,
		`2`,
		`244006`,
		`/dev/tty1`,
		`claude`,
		`/home/alice/dir\\sub`,
		`1`,
		`0`,
		`0`,
		`Title\\ok\037injected\007end`,
	}, `\037`)

	// Malicious / malformed rows that MUST be discarded completely (zero misalignment):
	// 1. \037 inside cwd shifting pane_active into "sub" (fails 0/1 check).
	shiftedCwd := strings.Join([]string{
		`/tmp/tmux-1000/default`, `504`, `$6`, `dev`, `1`, `@7`, `0`, `backend`, `1`, `0`,
		`%10`, `0`, `244007`, `/dev/pts/6`, `bash`, `/home/alice/a\037sub`, `1`, `0`, `0`, `ok`,
	}, `\037`)
	// 2. Bad TTY (not /dev/pts/N or /dev/ttyN).
	badTTY := tmuxPaneLine(`/tmp/tmux-1000/default`, `504`, `$6`, `dev`, 1, `@7`, 0, `w`, 1, `%11`, 0, 244008, `/etc/passwd`, `bash`, `/home/alice`, 1, 0, 0, `bad`)
	// 3. Invalid 0/1 flag (window_active="2").
	badFlag := tmuxPaneLine(`/tmp/tmux-1000/default`, `504`, `$6`, `dev`, 1, `@7`, 0, `w`, 2, `%12`, 0, 244009, `/dev/pts/7`, `bash`, `/home/alice`, 1, 0, 0, `bad`)
	// 4. Invalid session_id / window_id / pane_pid=0.
	badSess := tmuxPaneLine(`/tmp/tmux-1000/default`, `504`, `6`, `dev`, 1, `@7`, 0, `w`, 1, `%13`, 0, 244010, `/dev/pts/8`, `bash`, `/home/alice`, 1, 0, 0, `bad`)
	badPID := tmuxPaneLine(`/tmp/tmux-1000/default`, `504`, `$6`, `dev`, 1, `@7`, 0, `w`, 1, `%14`, 0, 0, `/dev/pts/9`, `bash`, `/home/alice`, 1, 0, 0, `bad`)
	// 5. Relative socket path.
	badSock := tmuxPaneLine(`relative/sock`, `504`, `$6`, `dev`, 1, `@7`, 0, `w`, 1, `%15`, 0, 244011, `/dev/pts/10`, `bash`, `/home/alice`, 1, 0, 0, `bad`)

	raw := strings.Join([]string{sample35a, escaped20, shiftedCwd, badTTY, badFlag, badSess, badPID, badSock}, "\n")
	got := parseTmuxListPanes(raw)
	if len(got) != 2 {
		t.Fatalf("parseTmuxListPanes got %d records, want 2: %+v", len(got), got)
	}

	p0 := got[0]
	if p0.SocketPath != "/tmp/tmux-1000/default" || p0.ServerPID != "504" || p0.SessionID != "$6" || p0.SessionName != "dev" ||
		p0.WindowID != "@7" || p0.WindowName != "backend" || !p0.WindowActive || p0.WindowZoomed ||
		p0.PaneID != "%8" || p0.PanePID != 244005 || p0.PaneTTY != "/dev/pts/5" || p0.CurrentCmd != "python3" ||
		p0.CurrentPath != "/home/alice/proj-api" || p0.PaneActive || p0.PaneTitle != "Approve DB migration" {
		t.Fatalf("unexpected sample35a parsed record: %+v", p0)
	}

	p1 := got[1]
	if p1.SessionName != `dev\prod` || p1.WindowName != `win\name` || !p1.WindowZoomed ||
		p1.PaneTTY != "/dev/tty1" || p1.CurrentPath != `/home/alice/dir\sub` || p1.PaneTitle != `Title\okinjectedend` {
		t.Fatalf("unexpected escaped20 parsed record: %+v", p1)
	}
}

func TestTmuxListPanesRealTmuxFixture(t *testing.T) {
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed on this host")
	}
	// Use a short temp dir so Unix socket sun_path (<108 bytes) never overflows
	// even when GOTMPDIR is a long path.
	tmpDir, err := os.MkdirTemp("", "ct-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	sockLabel := "corral-test-" + hex.EncodeToString(rnd[:])

	workDir := filepath.Join(tmpDir, "proj alpha")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runTmux := func(args ...string) (string, error) {
		full := append([]string{"-u", "-L", sockLabel, "-f", "/dev/null"}, args...)
		cmd := exec.Command(tmuxBin, full...)
		// Isolate TMUX_TMPDIR and clear TMUX/TMUX_PANE so the user's default
		// tmux server is never touched.
		env := make([]string, 0, len(os.Environ())+1)
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") || strings.HasPrefix(kv, "TMUX_TMPDIR=") {
				continue
			}
			env = append(env, kv)
		}
		env = append(env, "TMUX_TMPDIR="+tmpDir)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	t.Cleanup(func() {
		_, _ = runTmux("kill-server")
	})

	sessName := `dev\pipe|中文`
	winName := `win\name 中文`
	if out, err := runTmux("new-session", "-d", "-s", sessName, "-n", winName, "-c", workDir, "sleep 30"); err != nil {
		t.Fatalf("tmux new-session failed: %v (%s)", err, out)
	}
	if out, err := runTmux("split-window", "-t", "$0", "-c", workDir, "sleep 30"); err != nil {
		t.Fatalf("tmux split-window failed: %v (%s)", err, out)
	}
	if out, err := runTmux("select-pane", "-T", `Approve\x | 中文`); err != nil {
		t.Fatalf("tmux select-pane -T failed: %v (%s)", err, out)
	}
	if out, err := runTmux("resize-pane", "-Z"); err != nil {
		t.Fatalf("tmux resize-pane -Z failed: %v (%s)", err, out)
	}
	// Add a second window WITHOUT -n so tmux keeps automatic-rename=on and default host_short pane_title.
	if out, err := runTmux("new-window", "-t", "$0", "-c", workDir, "sleep 30"); err != nil {
		t.Fatalf("tmux new-window failed: %v (%s)", err, out)
	}

	us := "\x1f"
	formatStr := strings.Join([]string{
		"#{socket_path}", "#{pid}", "#{session_id}", "#{session_name}", "#{session_attached}",
		"#{window_id}", "#{window_index}", "#{window_name}", "#{window_active}", "#{window_zoomed_flag}",
		"#{?automatic-rename,1,0}",
		"#{pane_id}", "#{pane_index}", "#{pane_pid}", "#{pane_tty}", "#{pane_current_command}",
		"#{pane_current_path}", "#{pane_active}", "#{pane_dead}", "#{?@corral_ephemeral,1,0}",
		"#{host_short}", "#{pane_title}",
	}, us)
	raw, err := runTmux("list-panes", "-a", "-F", formatStr)
	if err != nil {
		t.Fatalf("tmux list-panes failed: %v (%s)", err, raw)
	}

	panes := parseTmuxListPanes(raw)
	if len(panes) != 3 {
		t.Fatalf("parseTmuxListPanes(real tmux) got %d panes, want 3 (raw=%q)", len(panes), raw)
	}
	foundZoomedActive := false
	foundExplicitWin := false
	foundAutoWin := false
	for _, p := range panes {
		if !strings.HasPrefix(p.SocketPath, tmpDir) {
			t.Fatalf("unexpected socket_path %q (want under %q)", p.SocketPath, tmpDir)
		}
		if !isDigits(p.ServerPID) || !tmuxSessionIDRE.MatchString(p.SessionID) || !tmuxWindowIDRE.MatchString(p.WindowID) || !tmuxPane.MatchString(p.PaneID) {
			t.Fatalf("invalid IDs in real tmux pane: %+v", p)
		}
		if p.SessionName != sessName {
			t.Fatalf("SessionName = %q, want %q (raw=%q)", p.SessionName, sessName, raw)
		}
		if p.CurrentPath != workDir {
			t.Fatalf("CurrentPath = %q, want %q", p.CurrentPath, workDir)
		}
		if !p.WindowAutoRenameSet {
			t.Fatalf("expected WindowAutoRenameSet=true in 22-col real tmux output: %+v", p)
		}
		if p.HostShort == "" {
			t.Fatalf("expected non-empty HostShort in 22-col real tmux output: %+v", p)
		}
		if p.WindowName == winName {
			foundExplicitWin = true
			if p.WindowAutoRename {
				t.Fatalf("explicitly named window %q should have WindowAutoRename=false: %+v", winName, p)
			}
			if !p.WindowZoomed {
				t.Fatalf("expected WindowZoomed=true after resize-pane -Z: %+v", p)
			}
			if p.PaneActive && p.PaneTitle == `Approve\x | 中文` {
				foundZoomedActive = true
			}
		} else {
			foundAutoWin = true
			if !p.WindowAutoRename {
				t.Fatalf("auto-renamed window %q should have WindowAutoRename=true: %+v", p.WindowName, p)
			}
			if !isTmuxDefaultHostTitle(p.PaneTitle, p.HostShort) {
				t.Fatalf("expected default pane title %q to match host_short %q", p.PaneTitle, p.HostShort)
			}
		}
	}
	if !foundZoomedActive || !foundExplicitWin || !foundAutoWin {
		t.Fatalf("expected zoomed explicit pane and auto-renamed window, got zoomed=%v explicit=%v auto=%v panes=%+v (raw=%q)", foundZoomedActive, foundExplicitWin, foundAutoWin, panes, raw)
	}
}

func TestTmuxScanFailureAndTruncationPreserveSnapshot(t *testing.T) {
	approvalScreen := "──────────────\nBash command\nnpm test\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return approvalScreen, "", true
	})
	h := newHarness(t)
	uid := int64(h.admin().do("GET", "/api/me", nil).json()["id"].(float64))

	sess := &term.Session{
		ID: "tmux-fail-sess", OwnerID: uid, HostID: 1, HostName: "devbox", HostConfig: "cfg1",
		Persistence: store.PersistTmux, TmuxSession: "dev",
	}
	sess.SetTmuxIdentity("$0", "900", "/tmp/tmux/default")
	host := &store.Host{ID: 1, Name: "devbox"}
	sidA := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"

	var scanMu sync.Mutex
	var currentScan string
	var currentErr error
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		scanMu.Lock()
		s, e := currentScan, currentErr
		scanMu.Unlock()
		return []byte(s), e
	}

	nowSec := time.Now().Unix()
	goodScan := func(pStatus, pWait string) string {
		return strings.Join([]string{
			"tmuxpanes=" + tmuxPaneLine("/tmp/tmux/default", "900", "$0", "dev", 1, "@0", 0, "main", 1, "%0", 0, 100, "/dev/pts/1", "claude", "/home/alice/api", 1, 0, 0, "API Task"),
			fmt.Sprintf("hostnow=%d", nowSec),
			fmt.Sprintf("pid=501\nstart=10\nbtime=1700000000\nhz=100\nfg=1\nprocstart=10\nsid=%s\nlog=/home/alice/.claude/projects/a/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/home/alice/api\nanc=100:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=%s\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%0", sidA, sidA, nowSec, pStatus, pWait),
		}, "\x00")
	}

	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: 1, hostConfig: "cfg1"},
		sessions: map[string]*tmuxWatchedSession{sess.ID: {sess: sess, host: host, tracker: newTmuxSessionTracker()}},
		nudgeCh:  make(chan struct{}, 1),
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		h.srv.tmuxWatch.remove(sess)
		h.srv.notifyWg.Wait()
	})

	// Prime working, then enter blocked (sends 1 alert).
	currentScan = goodScan("busy", "")
	w.scanOnce(context.Background())
	currentScan = goodScan("waiting", "permission prompt")
	w.scanOnce(context.Background())
	waitForNotes(t, notes, mu, 1, time.Second)
	mu.Lock()
	*notes = nil
	mu.Unlock()

	baseInterval := w.nextInterval()

	// 1. list-panes failure -> must keep last snapshot, NOT retract alert, increase failCount & backoff.
	scanMu.Lock()
	currentScan = "tmuxpanes_err=failed\x00hostnow=" + fmt.Sprintf("%d", nowSec)
	scanMu.Unlock()
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()

	// 2. list-panes truncated -> must keep last snapshot, NOT retract alert.
	scanMu.Lock()
	currentScan = "tmuxpanes_err=truncated\x00hostnow=" + fmt.Sprintf("%d", nowSec)
	scanMu.Unlock()
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()

	// Verify alert was NOT retracted and panes were NOT dropped.
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("failed/truncated scans must not retract alerts, got %+v", *notes)
	}
	mu.Unlock()
	if len(w.lastPanes) != 1 || w.failCount != 2 {
		t.Fatalf("expected preserved snapshot (1 pane) and failCount=2, got panes=%d failCount=%d", len(w.lastPanes), w.failCount)
	}
	if backed := w.nextInterval(); backed <= baseInterval {
		t.Fatalf("expected failure backoff > %v, got %v", baseInterval, backed)
	}

	// 3. Zero valid rows after validation (corrupt lines) with non-empty prior snapshot -> 3rd failure marks Lost=true while preserving panes!
	scanMu.Lock()
	currentScan = "tmuxpanes=corrupt\\037line\x00hostnow=" + fmt.Sprintf("%d", nowSec)
	scanMu.Unlock()
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()

	var sum tmuxSummary
	if err := json.Unmarshal(sess.Info().Meta, &sum); err != nil {
		t.Fatal(err)
	}
	if !sum.Lost || len(sum.Workspaces) != 1 || len(sum.Workspaces[0].Agents) != 1 {
		t.Fatalf("after 3 failures expected Lost=true with preserved panes, got %+v", sum)
	}
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("corrupt zero-row scan must not retract alerts, got %+v", *notes)
	}
	mu.Unlock()
}

func TestTmuxServerIdentityAndRestart(t *testing.T) {
	// 1. parseTmuxSessionIdentity handles full identity and legacy session-id-only output.
	if sid, spid, sock := parseTmuxSessionIdentity("$6 504 /tmp/tmux-1000/default\n"); sid != "$6" || spid != "504" || sock != "/tmp/tmux-1000/default" {
		t.Fatalf("parseTmuxSessionIdentity full = (%q, %q, %q)", sid, spid, sock)
	}
	if sid, spid, sock := parseTmuxSessionIdentity("$7\n"); sid != "$7" || spid != "" || sock != "" {
		t.Fatalf("parseTmuxSessionIdentity legacy = (%q, %q, %q)", sid, spid, sock)
	}

	// 2. Server PID changes (tmux server restarted and reused $0 for another session "other"):
	//    watcher must NOT accept $0 from server 999 under old binding (504, $0),
	//    must emit StatusGone for old panes, clear old binding, and mark Lost=true.
	h := newHarness(t)
	uid := int64(h.admin().do("GET", "/api/me", nil).json()["id"].(float64))
	sess := &term.Session{
		ID: "tmux-srv-restart", OwnerID: uid, HostID: 1, HostName: "devbox", HostConfig: "cfg1",
		Persistence: store.PersistTmux, TmuxSession: "dev",
	}
	sess.SetTmuxIdentity("$0", "504", "/tmp/tmux-1000/default")
	host := &store.Host{ID: 1, Name: "devbox"}
	sidA := "11111111-1111-1111-1111-111111111111"
	sidB := "22222222-2222-2222-2222-222222222222"
	nowSec := time.Now().Unix()

	var scanOut string
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		return []byte(scanOut), nil
	}
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: 1, hostConfig: "cfg1"},
		sessions: map[string]*tmuxWatchedSession{sess.ID: {sess: sess, host: host, tracker: newTmuxSessionTracker()}},
		nudgeCh:  make(chan struct{}, 1),
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })

	// Initial scan on server 504: binds and discovers %0.
	scanOut = strings.Join([]string{
		"tmuxpanes=" + tmuxPaneLine("/tmp/tmux-1000/default", "504", "$0", "dev", 1, "@0", 0, "main", 1, "%0", 0, 100, "/dev/pts/1", "claude", "/home/alice/dev", 1, 0, 0, "Dev Task"),
		fmt.Sprintf("hostnow=%d", nowSec),
		fmt.Sprintf("pid=501\nstart=10\nbtime=1700000000\nhz=100\nfg=1\nprocstart=10\nsid=%s\nlog=/home/alice/.claude/projects/a/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/home/alice/dev\nanc=100:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,504,0\nTMUX_PANE=%%0", sidA, sidA, nowSec),
	}, "\x00")
	w.scanOnce(context.Background())

	var sum1 tmuxSummary
	if err := json.Unmarshal(sess.Info().Meta, &sum1); err != nil {
		t.Fatal(err)
	}
	if sum1.ServerPID != "504" || sum1.SocketPath != "/tmp/tmux-1000/default" || len(sum1.Workspaces) != 1 {
		t.Fatalf("unexpected initial server-bound summary: %+v", sum1)
	}

	// Server restarts with PID 999 and reuses $0 for a completely different session "secret"!
	scanOut = strings.Join([]string{
		"tmuxpanes=" + tmuxPaneLine("/tmp/tmux-1000/default", "999", "$0", "secret", 1, "@0", 0, "priv", 1, "%0", 0, 200, "/dev/pts/2", "claude", "/home/alice/secret", 1, 0, 0, "Secret Task"),
		fmt.Sprintf("hostnow=%d", nowSec+5),
		fmt.Sprintf("pid=601\nstart=20\nbtime=1700000000\nhz=100\nfg=1\nprocstart=20\nsid=%s\nlog=/home/alice/.claude/projects/b/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/2\ncwd=/home/alice/secret\nanc=200:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,999,0\nTMUX_PANE=%%0", sidB, sidB, nowSec+5),
	}, "\x00")
	w.scanOnce(context.Background())

	var sum2 tmuxSummary
	if err := json.Unmarshal(sess.Info().Meta, &sum2); err != nil {
		t.Fatal(err)
	}
	if !sum2.Lost || len(sum2.Workspaces) != 0 {
		t.Fatalf("server PID change must mark session Lost with 0 workspaces (never adopt reused $0), got %+v", sum2)
	}
	if sess.CurrentTmuxSessionID() != "" {
		t.Fatalf("stale session_id binding must be cleared on server change, got %q", sess.CurrentTmuxSessionID())
	}
	if srvPID, _ := sess.CurrentTmuxServerIdentity(); srvPID != "" {
		t.Fatalf("stale server_pid binding must be cleared on server change, got %q", srvPID)
	}
	if _, _, _, state := h.srv.tmuxWatch.recentPane(sess, "%0", time.Minute); state == tmuxCacheHit {
		t.Fatal("recentPane must not hit after server PID changed")
	}
}

func TestTmuxWatcherSnapshotImmutableConcurrentRace(t *testing.T) {
	h := newHarness(t)
	uid := int64(h.admin().do("GET", "/api/me", nil).json()["id"].(float64))
	sess1 := &term.Session{ID: "tmux-race-1", OwnerID: uid, HostID: 1, HostName: "box", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "dev"}
	sess2 := &term.Session{ID: "tmux-race-2", OwnerID: uid, HostID: 1, HostName: "box", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "dev"}
	sess1.SetTmuxIdentity("$0", "900", "/tmp/tmux/default")
	sess2.SetTmuxIdentity("$0", "900", "/tmp/tmux/default")

	codexSID := "aaaaaaaa-1111-4222-8333-444444444444"
	codexLog := "/home/alice/.codex/sessions/2026/12/05/rollout-2026-12-05T10-00-00-" + codexSID + ".jsonl"
	nowMs := time.Now().UnixMilli()

	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch,
		key: tmuxHostKey{ownerID: uid, hostID: 1, hostConfig: "cfg1"},
		sessions: map[string]*tmuxWatchedSession{
			sess1.ID: {sess: sess1, tracker: newTmuxSessionTracker()},
			sess2.ID: {sess: sess2, tracker: newTmuxSessionTracker()},
		},
		lastSnapAt: time.Now(),
		lastPanes: []tmuxPaneRecord{
			{SocketPath: "/tmp/tmux/default", ServerPID: "900", SessionID: "$0", SessionName: "dev", WindowID: "@0", PaneID: "%0", PaneTTY: "/dev/pts/1"},
		},
		lastLocated: convoLocated{
			procs: []convoProc{
				{pid: 700, start: 100, started: nowMs - 60000, agent: "codex", sid: convoNoSession, log: "", cwd: "/home/alice/work", tmuxServerPID: "900", tmuxPane: "%0", tty: "/dev/pts/1"},
			},
			cands: []convoCand{
				{log: codexLog, cwd: "/home/alice/work", began: nowMs - 50000, wrote: nowMs - 1000},
			},
			hostNow: nowMs,
		},
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess1.ID: w, sess2.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		h.srv.tmuxWatch.remove(sess1)
		h.srv.tmuxWatch.remove(sess2)
	})

	// Concurrently read the same physical pane from two goroutines and perform
	// request-level mutations (daemonLogFor + OpenCode-style sid/log writes).
	var wg sync.WaitGroup
	for i, s := range []*term.Session{sess1, sess2} {
		wg.Add(1)
		go func(idx int, sess *term.Session) {
			defer wg.Done()
			for iter := 0; iter < 50; iter++ {
				rp, rl, _, state := h.srv.tmuxWatch.recentPane(sess, "%0", time.Minute)
				if state != tmuxCacheHit {
					t.Errorf("goroutine %d: expected tmuxCacheHit, got %v", idx, state)
					return
				}
				p := pickConvoProc(rl.procs, "tmux", rp.PaneID, "", rp.ServerPID, rp.PaneTTY, "")
				if p == nil {
					t.Errorf("goroutine %d: pickConvoProc returned nil", idx)
					return
				}
				h.srv.daemonLogFor("host:1", p, rl)
				p.sid = fmt.Sprintf("req-%d-%d", idx, iter)
				p.log = fmt.Sprintf("/tmp/req-%d-%d.jsonl", idx, iter)
			}
		}(i, s)
	}
	wg.Wait()

	// Shared watcher snapshot must remain completely untouched.
	if w.lastLocated.procs[0].sid != convoNoSession || w.lastLocated.procs[0].log != "" {
		t.Fatalf("watcher snapshot was mutated in place: %+v", w.lastLocated.procs[0])
	}
}

func TestTmuxNotifyDedupMergedViewingZoomAndDevin(t *testing.T) {
	approvalScreen := "──────────────\nBash command\nnpm test\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return approvalScreen, "", true
	})

	h := newHarness(t)
	uid := int64(h.admin().do("GET", "/api/me", nil).json()["id"].(float64))

	// Two Corral sessions attached to the SAME tmux session ($0 on server 900).
	sessA := &term.Session{ID: "tmux-dup-aaaa", OwnerID: uid, HostID: 1, HostName: "devbox", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "dev"}
	sessB := &term.Session{ID: "tmux-dup-bbbb", OwnerID: uid, HostID: 1, HostName: "devbox", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "dev"}
	sessA.SetTmuxIdentity("$0", "900", "/tmp/tmux/default")
	sessB.SetTmuxIdentity("$0", "900", "/tmp/tmux/default")
	host := &store.Host{ID: 1, Name: "devbox"}

	sidA := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	sidB := "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	var scanMu sync.Mutex
	var currentScan string
	setScan := func(zoomed int, p0Status, p0Wait, p1Status, p1Wait string) {
		nowSec := time.Now().Unix()
		s := strings.Join([]string{
			"tmuxpanes=" + strings.Join([]string{
				// Both %0 (active) and %1 (inactive) live in active window @0.
				tmuxPaneLineZoomed("/tmp/tmux/default", "900", "$0", "dev", 2, "@0", 0, "main", 1, zoomed, "%0", 0, 100, "/dev/pts/1", "claude", "/home/alice/a", 1, 0, 0, "Pane 0"),
				tmuxPaneLineZoomed("/tmp/tmux/default", "900", "$0", "dev", 2, "@0", 0, "main", 1, zoomed, "%1", 1, 200, "/dev/pts/2", "claude", "/home/alice/b", 0, 0, 0, "Pane 1"),
			}, "\n"),
			fmt.Sprintf("hostnow=%d", nowSec),
			fmt.Sprintf("pid=501\nstart=10\nbtime=1700000000\nhz=100\nfg=1\nprocstart=10\nsid=%s\nlog=/home/alice/.claude/projects/a/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/home/alice/a\nanc=100:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=%s\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%0", sidA, sidA, nowSec, p0Status, p0Wait),
			fmt.Sprintf("pid=502\nstart=20\nbtime=1700000000\nhz=100\nfg=1\nprocstart=20\nsid=%s\nlog=/home/alice/.claude/projects/b/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/2\ncwd=/home/alice/b\nanc=200:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=%s\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%1", sidB, sidB, nowSec, p1Status, p1Wait),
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
	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch,
		key: tmuxHostKey{ownerID: uid, hostID: 1, hostConfig: "cfg1"},
		sessions: map[string]*tmuxWatchedSession{
			sessA.ID: {sess: sessA, host: host, tracker: newTmuxSessionTracker()},
			sessB.ID: {sess: sessB, host: host, tracker: newTmuxSessionTracker()},
		},
		nudgeCh: make(chan struct{}, 1),
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sessA.ID: w, sessB.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		h.srv.tmuxWatch.remove(sessA)
		h.srv.tmuxWatch.remove(sessB)
		h.srv.notifyWg.Wait()
	})
	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	// Prime both working.
	setScan(0, "busy", "", "busy", "")
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()
	resetNotes()

	// 1. Two Corral sessions watch the same tmux session -> %0 going blocked MUST push ONLY ONCE!
	setScan(0, "waiting", "permission prompt", "busy", "")
	w.scanOnce(context.Background())
	got := waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 1 {
		t.Fatalf("expected exactly 1 deduplicated alert across 2 sessions, got %d: %+v", len(*notes), *notes)
	}
	mu.Unlock()
	if got[0].Kind != "needs" {
		t.Fatalf("unexpected note kind: %+v", got[0])
	}

	// 2. Devin probe on the same already-blocked pane %0 must use paneID="%0" and NOT duplicate!
	stDevin := &convoState{bind: &convoBind{Pane: "%0", PID: 501, Start: 10, Session: "cuddly-dime", Agent: "devin"}}
	if fn := h.srv.prepareDevinWaitNotify(sessB, stDevin, &convo.DevinApproval{Kind: "exec", Title: "npm test"}, false, true); fn != nil {
		t.Fatal("prepareDevinWaitNotify must suppress duplicate wait when tmux watcher already tracks pane as blocked")
	}

	// Reset %0 back to working.
	resetNotes()
	setScan(0, "busy", "", "busy", "")
	w.scanOnce(context.Background())
	waitForNotes(t, notes, mu, 1, time.Second) // handled replacement
	h.srv.notifyWg.Wait()
	resetNotes()

	// 3. Merged viewing suppression: user views %0 via sessB -> sessA's notification MUST be suppressed!
	h.srv.looks.note(sessB.ID, "%0", "lookid-bbbbbbbb")
	if !h.srv.paneWatched(sessA.ID, "%0") {
		t.Fatal("paneWatched(sessA, %0) must be true when peer sessB is viewing %0")
	}
	setScan(0, "waiting", "permission prompt", "busy", "")
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("viewing via peer sessB must suppress alert on sessA too, got %+v", *notes)
	}
	mu.Unlock()
	h.srv.looks.end(sessB.ID, "%0", "lookid-bbbbbbbb")

	// Reset both to working.
	setScan(0, "busy", "", "busy", "")
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()
	resetNotes()

	// 4. Zoom visibility: sessA is open in a Terminal tab (vis.watched), and window @0 is ZOOMED on %0!
	//    %0 (active, zoomed) is visible -> suppressed; %1 (inactive, hidden by zoom) -> MUST STILL PUSH!
	ls := &liveSocket{}
	h.srv.vis.set(sessA.ID, ls, true)
	defer h.srv.vis.drop(sessA.ID, ls)

	setScan(1, "waiting", "permission prompt", "waiting", "permission prompt")
	w.scanOnce(context.Background())
	_ = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 1 || !strings.Contains((*notes)[0].URL, "pane=%251") {
		t.Fatalf("expected only zoom-hidden pane %%1 to notify, got %+v", *notes)
	}
	mu.Unlock()
}

func TestTmuxCodexCompletionAndInterruptSuppression(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return "", "", false
	})

	h := newHarness(t)
	uid := int64(h.admin().do("GET", "/api/me", nil).json()["id"].(float64))
	sess := &term.Session{ID: "tmux-codex-sess", OwnerID: uid, HostID: 1, HostName: "devbox", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "dev"}
	sess.SetTmuxIdentity("$0", "900", "/tmp/tmux/default")
	host := &store.Host{ID: 1, Name: "devbox"}
	sidC := "cccccccc-cccc-cccc-cccc-cccccccccccc"

	var scanMu sync.Mutex
	var currentScan string
	setCodexScan := func(hostNowSec, logMtimeSec int64, logState string) {
		s := strings.Join([]string{
			"tmuxpanes=" + tmuxPaneLine("/tmp/tmux/default", "900", "$0", "dev", 1, "@0", 0, "cli", 1, "%0", 0, 100, "/dev/pts/1", "codex", "/home/alice/cli", 1, 0, 0, "Refactor"),
			fmt.Sprintf("hostnow=%d", hostNowSec),
			fmt.Sprintf("pid=601\nstart=10\nbtime=1700000000\nhz=100\nfg=1\nprocstart=10\nsid=%s\nlog=/home/alice/.codex/sessions/2026/12/05/rollout-2026-12-05T10-00-00-%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/home/alice/cli\nanc=100:bash,\nagent=codex\nvia=\nep=\nauth=\nac=\nprocstatus=\nwaitingfor=\nlogstate=%s\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%0", sidC, sidC, logMtimeSec, logState),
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
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: 1, hostConfig: "cfg1"},
		sessions: map[string]*tmuxWatchedSession{sess.ID: {sess: sess, host: host, tracker: newTmuxSessionTracker()}},
		nudgeCh:  make(chan struct{}, 1),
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

	baseSec := time.Now().Unix()

	// 1. Prime Codex working (task_started).
	setCodexScan(baseSec, baseSec, "working:turn-1")
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()

	// 2. 30 seconds pass with NO writes (well past 8s window) and even unknown tail "":
	//    must stay working, NEVER falsely report done!
	setCodexScan(baseSec+30, baseSec, "")
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()
	if st, _, ok := h.srv.tmuxWatch.paneInfo(sess.ID, "%0"); !ok || st != herdr.StatusWorking {
		t.Fatalf("Codex without explicit end event must stay working, got %q (ok=%v)", st, ok)
	}
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("Codex pause must not push done alert, got %+v", *notes)
	}
	mu.Unlock()

	// 3. Explicit task_complete arrives -> transitions working -> done and pushes 1 done alert!
	setCodexScan(baseSec+35, baseSec+35, "complete:turn-1")
	w.scanOnce(context.Background())
	got := waitForNotes(t, notes, mu, 1, time.Second)
	if got[0].Kind != "done" {
		t.Fatalf("expected done alert on task_complete, got %+v", got[0])
	}
	h.srv.tmuxWatch.markSeen(sess, "%0")
	resetNotes()

	// 4. Fast turn starts AND finishes between two polls (idle with turn-1 -> complete:turn-2):
	//    detects new completion mark and pushes done alert!
	setCodexScan(baseSec+50, baseSec+49, "complete:turn-2")
	w.scanOnce(context.Background())
	got = waitForNotes(t, notes, mu, 1, time.Second)
	if got[0].Kind != "done" {
		t.Fatalf("expected done alert on fast turn between polls, got %+v", got[0])
	}
	h.srv.tmuxWatch.markSeen(sess, "%0")
	resetNotes()

	// 5. User clicks Stop (interrupt) in Corral while turn-3 is working:
	//    armed via notify_gate.go mayMarkRoundInterrupted -> when turn ends, NO done alert and Interrupted=true!
	setCodexScan(baseSec+60, baseSec+60, "working:turn-3")
	w.scanOnce(context.Background())
	rWorking := h.srv.paneRound(sess.ID, "%0")
	if rWorking <= 0 {
		t.Fatalf("paneRound must return positive round for tmux pane, got %d", rWorking)
	}
	if !h.srv.mayMarkRoundInterrupted(sess.ID, "%0", rWorking, doneDecisionEvidence{
		LiveRead: true, Complete: true, Positive: true, Round: rWorking, ArmNext: true, Source: "user_stop",
	}) {
		t.Fatal("mayMarkRoundInterrupted must accept live user_stop evidence for tmux pane")
	}
	setCodexScan(baseSec+62, baseSec+62, "complete:turn-3")
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("interrupted tmux turn must NOT push done alert, got %+v", *notes)
	}
	mu.Unlock()
	var sum tmuxSummary
	if err := json.Unmarshal(sess.Info().Meta, &sum); err != nil {
		t.Fatal(err)
	}
	if len(sum.Workspaces) != 1 || sum.Workspaces[0].Agents[0].Status != herdr.StatusIdle || !sum.Workspaces[0].Agents[0].Interrupted {
		t.Fatalf("expected idle+interrupted after user stop, got %+v", sum.Workspaces)
	}

	// 6. Codex turn_aborted(reason=interrupted) directly from log also suppresses done!
	h.srv.clearPaneDoneSuppress(sess.ID, "%0")
	setCodexScan(baseSec+70, baseSec+70, "working:turn-4")
	w.scanOnce(context.Background())
	setCodexScan(baseSec+72, baseSec+72, "aborted_interrupted:turn-4")
	w.scanOnce(context.Background())
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("turn_aborted(interrupted) must NOT push done alert, got %+v", *notes)
	}
	mu.Unlock()
}

func TestTmuxLegacyEmptyPaneConvoBoundAndReloc(t *testing.T) {
	h := newHarness(t)
	sess := &term.Session{ID: "tmux-legacy-sess", OwnerID: 1, HostID: 1, Persistence: store.PersistTmux, TmuxSession: "dev"}
	sid := "11111111-2222-4333-8444-555555555555"
	logPath := "/home/alice/.codex/sessions/2026/12/05/rollout-2026-12-05T10-00-00-" + sid + ".jsonl"

	// Legacy client reads without ?pane=, creating state under sess.ID + "\x00".
	legacySt := h.srv.convos.get(convoStateKey(sess, ""))
	defer legacySt.done()
	legacySt.mu.Lock()
	legacySt.bind = &convoBind{PID: 501, Start: 10, Session: sid, Agent: "codex", Pane: "%0"}
	legacySt.log = logPath
	legacySt.sid = sid
	legacySt.mu.Unlock()

	// Matching pane/PID/start falls back to legacy key cleanly.
	gotLog, gotSID, why := h.srv.convoBound(context.Background(), sess, "%0", 501, 10)
	if gotLog != logPath || gotSID != sid || why != "" {
		t.Fatalf("convoBound legacy fallback = (%q, %q, %q), want (%q, %q, \"\")", gotLog, gotSID, why, logPath, sid)
	}
	// Mismatched pane or PID must NOT match legacy key.
	if l, s, _ := h.srv.convoBound(context.Background(), sess, "%2", 501, 10); l != "" || s != "" {
		t.Fatalf("convoBound must reject wrong pane on legacy fallback, got (%q, %q)", l, s)
	}
	if l, s, _ := h.srv.convoBound(context.Background(), sess, "%0", 999, 10); l != "" || s != "" {
		t.Fatalf("convoBound must reject wrong PID on legacy fallback, got (%q, %q)", l, s)
	}

	// convoRelocNow on "%0" must invalidate BOTH per-pane state AND legacy empty-pane state.
	paneSt := h.srv.convos.get(convoStateKey(sess, "%0"))
	defer paneSt.done()
	h.srv.convoRelocNow(sess, "%0")
	if paneSt.relocAfter.Load() == 0 {
		t.Fatal("convoRelocNow did not invalidate per-pane state")
	}
	if legacySt.relocAfter.Load() == 0 {
		t.Fatal("convoRelocNow did not invalidate legacy empty-pane state")
	}
}

func TestTmuxOpenNPanesRemoteExecCount(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	sftpRoot := t.TempDir()
	const numPanes = 8

	nowSec := time.Now().Unix()
	var paneLines []string
	var procRecs []string
	for i := 0; i < numPanes; i++ {
		sid := fmt.Sprintf("11111111-1111-4111-8111-%012d", i+1)
		logPath := filepath.Join(sftpRoot, sid+".jsonl")
		body := fmt.Sprintf(`{"type":"user","uuid":"u%d","message":{"role":"user","content":"hi %d"}}`+"\n"+
			`{"type":"assistant","uuid":"a%d","message":{"role":"assistant","content":[{"type":"text","text":"reply %d"}]}}`+"\n", i, i, i, i)
		if err := os.WriteFile(logPath, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		paneLines = append(paneLines, tmuxPaneLine(
			"/tmp/tmux-1000/default", "900", "$0", "dev", 1,
			"@0", 0, "work", 1,
			fmt.Sprintf("%%%d", i), i, int64(100+i), fmt.Sprintf("/dev/pts/%d", i+1),
			"claude", "/home/alice/p", 0, 0, 0, fmt.Sprintf("Pane %d", i),
		))
		procRecs = append(procRecs, fmt.Sprintf(
			"pid=%d\nstart=%d\nbtime=1700000000\nhz=100\nfg=1\nprocstart=%d\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=\ntty=/dev/pts/%d\ncwd=/home/alice/p\nanc=%d:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-1000/default,900,0\nTMUX_PANE=%%%d",
			500+i, 10+i, 10+i, sid, logPath, nowSec, i+1, 100+i, i,
		))
	}
	tmuxAllOut := strings.Join(append([]string{
		"tmuxpanes=" + strings.Join(paneLines, "\n"),
		fmt.Sprintf("hostnow=%d", nowSec),
	}, procRecs...), "\x00")

	var locateExecs atomic.Int32
	var lightCheckExecs atomic.Int32
	srv := h.sshServer(sftpRoot)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case strings.Contains(cmd, ` corral 'tmux_all' `):
			locateExecs.Add(1)
			return sshExecReply(tmuxAllOut, 0)
		case cmd == tmuxResolveSessionIDCommand("dev"):
			return sshExecReply("$0 900 /tmp/tmux-1000/default\n", 0)
		case strings.Contains(cmd, "#{pid} #{session_id} #{pane_id} #{pane_tty} #{pane_title}"):
			lightCheckExecs.Add(1)
			return sshExecReply("panemissing=1\x00", 0)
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
	mustStatus(t, hr, http.StatusCreated, "create host")
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(hr.json()["id"].(float64))})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)

	// Wait until the initial watcher scan has fully completed and published meta
	// (ensuring lastSnapAt and convoScans.seed have already finished).
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	eventually(t, "initial watcher scan", func() bool {
		s, err := h.terms.Get(uid, sessID)
		return err == nil && s.CurrentTmuxSessionID() == "$0" && len(s.Info().Meta) > 0 && locateExecs.Load() >= 1
	})

	// Phase 1: With watcher cache fresh, opening panes reuses it with 0 extra scans.
	locateExecs.Store(0)
	rCached := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%250", sessID), nil)
	mustStatus(t, rCached, http.StatusOK, "cached pane %0")
	if got := locateExecs.Load(); got != 0 {
		t.Fatalf("fresh watcher cache should serve pane %%0 with 0 extra scans, got %d", got)
	}

	// Phase 2: Clear watcher cache, convoScans, and convo states so all N=8 panes
	// must locate cold simultaneously.
	h.srv.tmuxWatch.mu.Lock()
	if w := h.srv.tmuxWatch.sessToHost[sessID]; w != nil {
		w.mu.Lock()
		w.lastSnapAt = time.Time{}
		w.mu.Unlock()
	}
	h.srv.tmuxWatch.mu.Unlock()
	h.srv.convoScans.mu.Lock()
	h.srv.convoScans.m = nil
	h.srv.convoScans.last = nil
	h.srv.convoScans.mu.Unlock()
	h.srv.convos.mu.Lock()
	h.srv.convos.m = nil
	h.srv.convos.mu.Unlock()
	locateExecs.Store(0)

	// Open all N=8 panes concurrently.
	var wg sync.WaitGroup
	errs := make(chan string, numPanes)
	for i := 0; i < numPanes; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%25%d", sessID, idx), nil)
			if r.Status != http.StatusOK || !strings.Contains(string(r.Body), fmt.Sprintf("reply %d", idx)) {
				errs <- fmt.Sprintf("pane %%%d: status=%d body=%s", idx, r.Status, string(r.Body))
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}

	// Opening N=8 panes must coalesce onto 1 shared full-host scan (O(1), NOT linear in N)!
	if got := locateExecs.Load(); got != 1 {
		t.Fatalf("opening %d tmux panes executed %d full /proc scans, want 1 (O(1) shared scan)", numPanes, got)
	}
	if got := lightCheckExecs.Load(); got != 0 {
		t.Fatalf("expected 0 lightweight fallback checks when all panes were in shared list-panes, got %d", got)
	}

	// Querying a pane (%99) absent from the cached list-panes runs only the lightweight
	// display-message check without triggering a new /proc scan!
	rMissing := admin.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=%%2599", sessID), nil)
	mustStatus(t, rMissing, http.StatusOK, "missing pane check")
	if got := locateExecs.Load(); got != 1 {
		t.Fatalf("missing pane must reuse shared /proc scan (got %d full scans, want 1)", got)
	}
	if got := lightCheckExecs.Load(); got != 1 {
		t.Fatalf("missing pane must run 1 lightweight display-message check, got %d", got)
	}
}

func TestTmuxWatchLifecycleFallbackAndMonotonicPublish(t *testing.T) {
	h := newHarness(t)

	// 1. Session that already fell back to plain shell ("none") must not be registered.
	plainSess := &term.Session{ID: "plain-fallback-sess", OwnerID: 1, HostID: 1, Persistence: store.PersistNone}
	h.srv.tmuxWatch.add(plainSess, &store.Host{ID: 1, Name: "box"})
	h.srv.tmuxWatch.mu.Lock()
	_, registered := h.srv.tmuxWatch.sessToHost[plainSess.ID]
	h.srv.tmuxWatch.mu.Unlock()
	if registered {
		t.Fatal("tmuxWatch.add must reject sessions whose persistence is no longer tmux")
	}

	// 2. Monotonic publishMeta: newer seq=2 (idle) published before stale seq=1 (done)
	//    must NOT be overwritten by stale seq=1!
	tmuxSess := &term.Session{ID: "tmux-mono-sess", OwnerID: 1, HostID: 1, Persistence: store.PersistTmux, TmuxSession: "dev"}
	ws := &tmuxWatchedSession{sess: tmuxSess, tracker: newTmuxSessionTracker()}
	doneJSON := []byte(`{"t":"tmux","session":"dev","workspaces":[{"id":"@0","label":"w0","number":0,"status":"done","focused":true,"agents":[{"pane_id":"%0","agent":"claude","status":"done","title":"t","cwd":"/"}]}],"waiting":0}`)
	idleJSON := []byte(`{"t":"tmux","session":"dev","workspaces":[{"id":"@0","label":"w0","number":0,"status":"idle","focused":true,"agents":[{"pane_id":"%0","agent":"claude","status":"idle","title":"t","cwd":"/"}]}],"waiting":0}`)

	ws.publishMeta(2, idleJSON, nil)
	ws.publishMeta(1, doneJSON, nil)

	if string(tmuxSess.Info().Meta) != string(idleJSON) {
		t.Fatalf("stale seq=1 overwrote newer seq=2: got %s, want %s", string(tmuxSess.Info().Meta), string(idleJSON))
	}
}

func TestTmuxListPanes22ColAndSummaryTitles(t *testing.T) {
	// 22-col escaped lines (tmux 3.5a format): explicit window (auto_rename=0),
	// auto-renamed window (auto_rename=1) with default host_short title,
	// Codex thread title, and malformed rows that must be rejected.
	sep := `\037`
	goodExplicit := strings.Join([]string{
		`/tmp/tmux-1000/default`, `504`, `$6`, `dev`, `1`,
		`@7`, `0`, `backend`, `1`, `0`, `0`,
		`%8`, `0`, `244005`, `/dev/pts/5`, `python3`, `/home/alice/proj-api`,
		`0`, `0`, `0`, `dc200318ea8f`, `Approve DB migration`,
	}, sep)
	goodCodex := strings.Join([]string{
		`/tmp/tmux-1000/default`, `504`, `$6`, `dev`, `1`,
		`@8`, `1`, `frontend`, `0`, `0`, `0`,
		`%9`, `1`, `244010`, `/dev/pts/6`, `codex`, `/home/alice/proj-cli`,
		`1`, `0`, `0`, `dc200318ea8f`, `Fix auth | proj-cli`,
	}, sep)
	goodAutoHostTitle := strings.Join([]string{
		`/tmp/tmux-1000/default`, `504`, `$6`, `dev`, `1`,
		`@9`, `2`, `sleep`, `0`, `0`, `1`,
		`%10`, `0`, `244020`, `/dev/pts/7`, `sleep`, `/home/alice/proj-web`,
		`1`, `0`, `0`, `dc200318ea8f`, `dc200318ea8f`,
	}, sep)
	badAutoRename := strings.Join([]string{
		`/tmp/tmux-1000/default`, `504`, `$6`, `dev`, `1`,
		`@9`, `2`, `sleep`, `0`, `0`, `maybe`,
		`%11`, `0`, `244021`, `/dev/pts/8`, `sleep`, `/home/alice/proj-web`,
		`1`, `0`, `0`, `dc200318ea8f`, `ok`,
	}, sep)
	badHostShort := strings.Join([]string{
		`/tmp/tmux-1000/default`, `504`, `$6`, `dev`, `1`,
		`@9`, `2`, `sleep`, `0`, `0`, `1`,
		`%12`, `0`, `244022`, `/dev/pts/9`, `sleep`, `/home/alice/proj-web`,
		`1`, `0`, `0`, `bad host`, `ok`,
	}, sep)

	raw := strings.Join([]string{goodExplicit, goodCodex, goodAutoHostTitle, badAutoRename, badHostShort}, "\n")
	panes := parseTmuxListPanes(raw)
	if len(panes) != 3 {
		t.Fatalf("parseTmuxListPanes(22-col) got %d panes, want 3: %+v", len(panes), panes)
	}
	if panes[0].WindowAutoRename || !panes[0].WindowAutoRenameSet || panes[0].HostShort != "dc200318ea8f" {
		t.Fatalf("pane[0] unexpected auto_rename/host_short: %+v", panes[0])
	}
	if !panes[2].WindowAutoRename || !panes[2].WindowAutoRenameSet || panes[2].HostShort != "dc200318ea8f" {
		t.Fatalf("pane[2] unexpected auto_rename/host_short: %+v", panes[2])
	}

	// Verify applyScan propagates host_short, auto_rename, pane_index, current_cmd,
	// Codex thread_title, and bare_title for default host_short pane titles.
	tr := newTmuxSessionTracker()
	matched := map[string]*convoProc{
		tmuxPaneMatchKey("504", "%8"):  {agent: "claude", pid: 244005, start: 100, cwd: "/home/alice/proj-api", procStatus: "waiting", waitingFor: "permission prompt"},
		tmuxPaneMatchKey("504", "%9"):  {agent: "codex", pid: 244010, start: 200, cwd: "/home/alice/proj-cli", codexTurnState: "working"},
		tmuxPaneMatchKey("504", "%10"): {agent: "claude", pid: 244020, start: 300, cwd: "/home/alice/proj-web", procStatus: "idle"},
	}
	res := tr.applyScan("dev", "$6", "504", "/tmp/tmux-1000/default", panes, matched, nil, 10000, time.UnixMilli(10000), nil)
	if res.summary.HostShort != "dc200318ea8f" {
		t.Fatalf("summary.HostShort = %q, want dc200318ea8f", res.summary.HostShort)
	}
	if len(res.summary.Workspaces) != 3 {
		t.Fatalf("workspaces = %d, want 3", len(res.summary.Workspaces))
	}
	// Window 0 ("backend"): explicit (auto_rename=false), pane_index=0, non-bare title.
	w0 := res.summary.Workspaces[0]
	if w0.AutoRename == nil || *w0.AutoRename {
		t.Fatalf("w0.AutoRename = %v, want false", w0.AutoRename)
	}
	if w0.Agents[0].PaneIndex == nil || *w0.Agents[0].PaneIndex != 0 || w0.Agents[0].CurrentCmd != "python3" || w0.Agents[0].BareTitle {
		t.Fatalf("w0.Agents[0] unexpected metadata: %+v", w0.Agents[0])
	}
	// Window 1 ("frontend"): Codex extracts thread_title="Fix auth", pane_index=1.
	w1 := res.summary.Workspaces[1]
	if w1.Agents[0].ThreadTitle != "Fix auth" || w1.Agents[0].BareTitle || w1.Agents[0].PaneIndex == nil || *w1.Agents[0].PaneIndex != 1 {
		t.Fatalf("w1.Agents[0] unexpected codex metadata: %+v", w1.Agents[0])
	}
	// Window 2 ("sleep"): auto_rename=true, default host_short title marked bare_title=true.
	w2 := res.summary.Workspaces[2]
	if w2.AutoRename == nil || !*w2.AutoRename {
		t.Fatalf("w2.AutoRename = %v, want true", w2.AutoRename)
	}
	if !w2.Agents[0].BareTitle || w2.Agents[0].CurrentCmd != "sleep" {
		t.Fatalf("w2.Agents[0] expected BareTitle=true and CurrentCmd=sleep, got %+v", w2.Agents[0])
	}
}

func TestTmuxWatchAddAfterShutdownNoOp(t *testing.T) {
	var scans atomic.Int32
	var m tmuxWatchManager
	m.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		scans.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}

	host := &store.Host{ID: 1, Name: "box"}
	s1 := &term.Session{ID: "tmux-before-shutdown", OwnerID: 1, HostID: 1, HostName: "box", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "alpha"}
	m.add(s1, host)

	m.mu.Lock()
	if len(m.hosts) != 1 || len(m.sessToHost) != 1 {
		m.mu.Unlock()
		t.Fatalf("expected 1 watcher before shutdown, got hosts=%d sessToHost=%d", len(m.hosts), len(m.sessToHost))
	}
	m.mu.Unlock()

	m.shutdown()

	scansAfterShutdown := scans.Load()
	s2 := &term.Session{ID: "tmux-after-shutdown", OwnerID: 1, HostID: 1, HostName: "box", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "beta", TmuxSessionID: "$2"}
	m.add(s2, host)

	m.mu.Lock()
	hostsLen := len(m.hosts)
	sessLen := len(m.sessToHost)
	closed := m.closed
	m.mu.Unlock()

	if !closed || hostsLen != 0 || sessLen != 0 {
		t.Fatalf("add after shutdown must be a no-op: closed=%v hosts=%d sessToHost=%d", closed, hostsLen, sessLen)
	}
	if got := scans.Load(); got != scansAfterShutdown {
		t.Fatalf("add after shutdown launched watcher scan: before=%d after=%d", scansAfterShutdown, got)
	}
}

func TestTmuxSummaryFocusedCmd(t *testing.T) {
	tr := newTmuxSessionTracker()
	basePanes := func(cmd string, dead bool) []tmuxPaneRecord {
		return []tmuxPaneRecord{
			{
				SocketPath:   "/tmp/tmux-1000/default",
				ServerPID:    "700",
				SessionID:    "$1",
				SessionName:  "corral-admin",
				WindowID:     "@1",
				WindowIndex:  0,
				WindowName:   "main",
				WindowActive: true,
				PaneID:       "%0",
				PaneIndex:    0,
				PanePID:      1001,
				PaneTTY:      "/dev/pts/1",
				CurrentCmd:   cmd,
				PaneActive:   true,
				PaneDead:     dead,
			},
			{
				SocketPath:   "/tmp/tmux-1000/default",
				ServerPID:    "700",
				SessionID:    "$1",
				SessionName:  "corral-admin",
				WindowID:     "@1",
				WindowIndex:  0,
				WindowName:   "main",
				WindowActive: true,
				PaneID:       "%1",
				PaneIndex:    1,
				PanePID:      1002,
				PaneTTY:      "/dev/pts/2",
				CurrentCmd:   "2.1.76",
				PaneActive:   false,
				PaneDead:     false,
			},
		}
	}

	now := time.UnixMilli(20000)
	res1 := tr.applyScan("corral-admin", "$1", "700", "/tmp/tmux-1000/default", basePanes("bash", false), nil, nil, 20000, now, nil)
	if !res1.changed || res1.summary.FocusedPane != "%0" || res1.summary.FocusedCmd != "bash" || res1.summary.FocusedAgent != "" {
		t.Fatalf("bash pane: changed=%v focused_pane=%q focused_cmd=%q focused_agent=%q", res1.changed, res1.summary.FocusedPane, res1.summary.FocusedCmd, res1.summary.FocusedAgent)
	}
	if !strings.Contains(string(res1.summaryBytes), `"focused_cmd":"bash"`) {
		t.Fatalf("expected focused_cmd in JSON, got %s", string(res1.summaryBytes))
	}

	// Switching foreground command from bash to cat in a non-agent pane must mark changed and emit focused_cmd="cat".
	res2 := tr.applyScan("corral-admin", "$1", "700", "/tmp/tmux-1000/default", basePanes("cat", false), nil, nil, 21000, now.Add(time.Second), nil)
	if !res2.changed || res2.summary.FocusedCmd != "cat" {
		t.Fatalf("cat pane: changed=%v focused_cmd=%q", res2.changed, res2.summary.FocusedCmd)
	}

	// Dead focused pane must omit focused_cmd so clients fail closed.
	res3 := tr.applyScan("corral-admin", "$1", "700", "/tmp/tmux-1000/default", basePanes("bash", true), nil, nil, 22000, now.Add(2*time.Second), nil)
	if !res3.changed || res3.summary.FocusedCmd != "" {
		t.Fatalf("dead pane: changed=%v focused_cmd=%q, want empty", res3.changed, res3.summary.FocusedCmd)
	}

	// Focusing an agent pane reports both focused_cmd and focused_agent, and rebuildSummaryLocked preserves focused_cmd.
	panesAgentFocused := basePanes("cat", false)
	panesAgentFocused[0].PaneActive = false
	panesAgentFocused[1].PaneActive = true
	matched := map[string]*convoProc{
		tmuxPaneMatchKey("700", "%1"): {agent: "claude", pid: 1002, start: 100, cwd: "/repo", procStatus: "busy"},
	}
	res4 := tr.applyScan("corral-admin", "$1", "700", "/tmp/tmux-1000/default", panesAgentFocused, matched, nil, 23000, now.Add(3*time.Second), nil)
	if res4.summary.FocusedPane != "%1" || res4.summary.FocusedCmd != "2.1.76" || res4.summary.FocusedAgent != "claude" {
		t.Fatalf("agent pane: focused_pane=%q focused_cmd=%q focused_agent=%q", res4.summary.FocusedPane, res4.summary.FocusedCmd, res4.summary.FocusedAgent)
	}
	// Transition to done then markSeen -> rebuildSummaryLocked must retain focused_cmd.
	matched[tmuxPaneMatchKey("700", "%1")].procStatus = "idle"
	tr.applyScan("corral-admin", "$1", "700", "/tmp/tmux-1000/default", panesAgentFocused, matched, nil, 24000, now.Add(4*time.Second), nil)
	rebuilt, ok := tr.markSeen("%1")
	if !ok || !strings.Contains(string(rebuilt), `"focused_cmd":"2.1.76"`) {
		t.Fatalf("markSeen rebuild must preserve focused_cmd: ok=%v json=%s", ok, string(rebuilt))
	}
}

func TestHasForegroundChangeInput(t *testing.T) {
	triggers := [][]byte{
		[]byte("\r"),
		[]byte("\n"),
		[]byte{0x03}, // Ctrl+C
		[]byte{0x04}, // Ctrl+D
		[]byte{0x1a}, // Ctrl+Z
		[]byte("cat\r"),
		[]byte("\x1b[200~line1\rline2\x1b[201~"),
	}
	for _, in := range triggers {
		if !hasForegroundChangeInput(in) {
			t.Fatalf("expected hasForegroundChangeInput(%q) = true", in)
		}
	}
	nonTriggers := [][]byte{
		nil,
		[]byte(""),
		[]byte("cat"),
		[]byte("ls -la "),
		[]byte("\x1b[A"),
		[]byte("\x1b[<64;10;20M"),
		[]byte("\x1b[M`!!"),
	}
	for _, in := range nonTriggers {
		if hasForegroundChangeInput(in) {
			t.Fatalf("expected hasForegroundChangeInput(%q) = false", in)
		}
	}
}

func TestTmuxInputNudgeThrottleAndPerSessionIsolation(t *testing.T) {
	var scans atomic.Int32
	scanHit := make(chan int32, 16)
	nowSec := time.Now().Unix()
	scanOut := strings.Join([]string{
		"tmuxpanes=" + strings.Join([]string{
			tmuxPaneLine("/tmp/tmux/default", "900", "$0", "alpha", 1, "@0", 0, "main", 1, "%0", 0, 100, "/dev/pts/1", "bash", "/home/alice/a", 1, 0, 0, "a"),
			tmuxPaneLine("/tmp/tmux/default", "900", "$1", "beta", 1, "@1", 0, "main", 1, "%1", 0, 200, "/dev/pts/2", "bash", "/home/alice/b", 1, 0, 0, "b"),
		}, "\n"),
		fmt.Sprintf("hostnow=%d", nowSec),
	}, "\x00")

	var m tmuxWatchManager
	m.inputNudgeThrottle = 120 * time.Millisecond
	m.nudgeDebounce = 15 * time.Millisecond
	m.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		n := scans.Add(1)
		select {
		case scanHit <- n:
		default:
		}
		return []byte(scanOut), nil
	}
	t.Cleanup(m.shutdown)

	host := &store.Host{ID: 1, Name: "box"}
	// Unbound sessions (no session_id yet) do not run an immediate initial scan on add,
	// so every scan observed below comes from our nudges.
	s1 := &term.Session{ID: "tmux-throttle-1", OwnerID: 1, HostID: 1, HostName: "box", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "alpha"}
	s2 := &term.Session{ID: "tmux-throttle-2", OwnerID: 1, HostID: 1, HostName: "box", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "beta"}
	m.add(s1, host)

	// Wait briefly to ensure no initial scan runs before nudge.
	select {
	case n := <-scanHit:
		t.Fatalf("unexpected scan #%d before any input nudge", n)
	case <-time.After(40 * time.Millisecond):
	}

	// Burst of 20 trigger inputs on s1 within the 120ms throttle window:
	// - First call triggers an immediate leading nudge (scan #1 after ~15ms debounce).
	// - Remaining 19 calls coalesce into a single trailing nudge after ~120ms (scan #2).
	for i := 0; i < 20; i++ {
		s1.NoteForegroundInput()
		m.nudgeForInput(s1.ID)
		time.Sleep(2 * time.Millisecond)
	}

	// Leading scan must arrive quickly.
	select {
	case <-scanHit:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for leading input-nudged scan")
	}
	// Trailing scan must arrive after the throttle window so the final input in the burst is covered.
	select {
	case <-scanHit:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for trailing input-nudged scan")
	}
	// No additional scans should follow once the burst ended.
	select {
	case n := <-scanHit:
		t.Fatalf("unexpected extra scan #%d after throttled burst (total=%d)", n, scans.Load())
	case <-time.After(150 * time.Millisecond):
	}
	if got := scans.Load(); got != 2 {
		t.Fatalf("expected exactly 2 scans (leading + trailing) for 20 rapid inputs, got %d", got)
	}

	// Per-session isolation: adding s2 and nudging s1 must not throttle s2's leading nudge.
	m.add(s2, host)
	// Drain the add-nudge scan for s2.
	select {
	case <-scanHit:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for add-nudge scan")
	}

	// Set s1's throttle window active, then immediately nudge s2.
	m.mu.Lock()
	w := m.sessToHost[s1.ID]
	m.mu.Unlock()
	w.mu.Lock()
	w.sessions[s1.ID].lastInputNudge = time.Now()
	w.sessions[s2.ID].lastInputNudge = time.Time{}
	w.mu.Unlock()

	s2.NoteForegroundInput()
	start := time.Now()
	m.nudgeForInput(s2.ID)
	select {
	case <-scanHit:
		if elapsed := time.Since(start); elapsed >= 100*time.Millisecond {
			t.Fatalf("s2 leading nudge took %v, expected immediate (not blocked by s1's throttle)", elapsed)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for s2 leading nudge scan")
	}
}

func TestTmuxScanSeqAndForegroundInputSeqAck(t *testing.T) {
	nowSec := time.Now().Unix()
	makeOut := func(cmd string) []byte {
		return []byte(strings.Join([]string{
			"tmuxpanes=" + tmuxPaneLine("/tmp/tmux/default", "900", "$0", "alpha", 1, "@0", 0, "main", 1, "%0", 0, 100, "/dev/pts/1", cmd, "/home/alice/a", 1, 0, 0, "a"),
			fmt.Sprintf("hostnow=%d", nowSec),
		}, "\x00"))
	}

	var curCmd atomic.Value
	curCmd.Store("bash")
	blockScan := make(chan struct{})
	scanStarted := make(chan struct{}, 1)
	var shouldBlock atomic.Bool

	var m tmuxWatchManager
	m.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		if shouldBlock.Load() {
			select {
			case scanStarted <- struct{}{}:
			default:
			}
			<-blockScan
		}
		return makeOut(curCmd.Load().(string)), nil
	}
	t.Cleanup(m.shutdown)

	host := &store.Host{ID: 1, Name: "box"}
	sess := &term.Session{ID: "tmux-seq-1", OwnerID: 1, HostID: 1, HostName: "box", HostConfig: "cfg1", Persistence: store.PersistTmux, TmuxSession: "alpha"}
	w := attachTmuxWatcherNoLoop(&m, sess, host)

	// 1. Initial scan produces scan_seq=1, fg_input_seq=0, focused_cmd="bash".
	w.scanOnce(context.Background())
	var sum tmuxSummary
	if err := json.Unmarshal(sess.CurrentMeta(), &sum); err != nil {
		t.Fatalf("unmarshal initial meta: %v", err)
	}
	if sum.ScanSeq != 1 || sum.FGInputSeq != 0 || sum.FocusedCmd != "bash" {
		t.Fatalf("initial summary = %+v, want scan_seq=1 fg_input_seq=0 focused_cmd=bash", sum)
	}

	// 2. Idle rescan with no input and no command change must not republish.
	w.scanOnce(context.Background())
	var sumIdle tmuxSummary
	if err := json.Unmarshal(sess.CurrentMeta(), &sumIdle); err != nil {
		t.Fatalf("unmarshal idle meta: %v", err)
	}
	if sumIdle.ScanSeq != 1 || sumIdle.FGInputSeq != 0 {
		t.Fatalf("idle rescan unexpectedly bumped seq: %+v", sumIdle)
	}

	// 3. In-flight scan started BEFORE input #1 must NOT claim fg_input_seq=1.
	shouldBlock.Store(true)
	curCmd.Store("vim") // semantic change forces publish so we can inspect stamped fg_input_seq
	doneInFlight := make(chan struct{})
	go func() {
		w.scanOnce(context.Background())
		close(doneInFlight)
	}()
	<-scanStarted
	// Input #1 arrives while scan is already in flight.
	if seq := sess.NoteForegroundInput(); seq != 1 {
		t.Fatalf("NoteForegroundInput() = %d, want 1", seq)
	}
	shouldBlock.Store(false)
	close(blockScan)
	<-doneInFlight

	var sumInFlight tmuxSummary
	if err := json.Unmarshal(sess.CurrentMeta(), &sumInFlight); err != nil {
		t.Fatalf("unmarshal in-flight meta: %v", err)
	}
	if sumInFlight.ScanSeq != 2 || sumInFlight.FGInputSeq != 0 {
		t.Fatalf("in-flight scan must keep pre-input fg_input_seq=0: got scan_seq=%d fg_input_seq=%d", sumInFlight.ScanSeq, sumInFlight.FGInputSeq)
	}

	// 4. Scan started AFTER input #1 transitions to "cat" and acknowledges fg_input_seq=1.
	curCmd.Store("cat")
	w.scanOnce(context.Background())
	var sumCat tmuxSummary
	if err := json.Unmarshal(sess.CurrentMeta(), &sumCat); err != nil {
		t.Fatalf("unmarshal cat meta: %v", err)
	}
	if sumCat.ScanSeq != 3 || sumCat.FGInputSeq != 1 || sumCat.FocusedCmd != "cat" {
		t.Fatalf("post-input scan = %+v, want scan_seq=3 fg_input_seq=1 focused_cmd=cat", sumCat)
	}

	// 5. Input #2 with UNCHANGED focused_cmd (e.g. fast command back to prompt) must still publish
	// a fresh summary with bumped scan_seq and fg_input_seq=2 so the browser clears staleness.
	if seq := sess.NoteForegroundInput(); seq != 2 {
		t.Fatalf("second NoteForegroundInput() = %d, want 2", seq)
	}
	w.scanOnce(context.Background())
	var sumAck tmuxSummary
	if err := json.Unmarshal(sess.CurrentMeta(), &sumAck); err != nil {
		t.Fatalf("unmarshal unchanged-cmd ack meta: %v", err)
	}
	if sumAck.ScanSeq != 4 || sumAck.FGInputSeq != 2 || sumAck.FocusedCmd != "cat" {
		t.Fatalf("unchanged-cmd input ack = %+v, want scan_seq=4 fg_input_seq=2 focused_cmd=cat", sumAck)
	}
}

// attachTmuxWatcherNoLoop registers sess with m the way add does, but without
// starting the background scan loop. Tests that drive scanOnce by hand and
// assert on scan counters or round state need this: with add, the loop runs
// its own scan as soon as the session is bound and races the test's scans
// (reliably so under GOMAXPROCS=1).
func attachTmuxWatcherNoLoop(m *tmuxWatchManager, sess *term.Session, host *store.Host) *tmuxHostWatcher {
	w := &tmuxHostWatcher{
		mgr: m,
		key: tmuxHostKey{ownerID: sess.OwnerID, hostID: sess.HostID, hostConfig: sess.HostConfig},
		sessions: map[string]*tmuxWatchedSession{
			sess.ID: {sess: sess, host: host, tracker: newTmuxSessionTracker(), removed: make(chan struct{})},
		},
		nudgeCh: make(chan struct{}, 1),
	}
	m.mu.Lock()
	if m.hosts == nil {
		m.hosts = map[tmuxHostKey]*tmuxHostWatcher{}
	}
	if m.sessToHost == nil {
		m.sessToHost = map[string]*tmuxHostWatcher{}
	}
	m.hosts[w.key] = w
	m.sessToHost[sess.ID] = w
	m.mu.Unlock()
	return w
}
