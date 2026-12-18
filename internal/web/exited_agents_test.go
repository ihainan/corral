package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
)

// exitedTestNow is the base time of the exited-agent tests: the real one, since records and pending launches expire
// after a day or a week by the real clock. A fixed date passed on the day it was written and failed the day after.
func exitedTestNow() time.Time { return time.Now().UTC().Truncate(time.Second) }

func intPtr(v int) *int { return &v }

func TestClassifyAgentExit(t *testing.T) {
	cases := []struct {
		name     string
		code     *int
		signal   string
		reason   string
		abnormal bool
		failKind string
	}{
		{"normal exit code 0", intPtr(0), "", "", false, ""},
		{"unknown exit (no metadata, idle) defaults to normal", nil, "", "", false, ""},
		{"non-zero exit code 1", intPtr(1), "", "", true, "exit_code:1"},
		{"non-zero exit code 137", intPtr(137), "", "", true, "exit_code:137"},
		{"killed by SIGKILL", nil, "SIGKILL", "", true, "exit_signal:SIGKILL"},
		{"killed by numeric signal 9", intPtr(137), "9", "", true, "exit_signal:SIGKILL"},
		{"signal 0 with exit 0 is normal", intPtr(0), "0", "", false, ""},
		{"crash reason", nil, "", "process crashed", true, "crash"},
		{"oom reason", nil, "", "OOM killed", true, "crash"},
		{"clean reason", intPtr(0), "", "user exit", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			abn, fk := classifyAgentExit(tc.code, tc.signal, tc.reason)
			if abn != tc.abnormal || fk != tc.failKind {
				t.Fatalf("classifyAgentExit(%v, %q, %q) = (%v, %q), want (%v, %q)", tc.code, tc.signal, tc.reason, abn, fk, tc.abnormal, tc.failKind)
			}
		})
	}
}

func TestHerdrSummarizeExitedNormalAndAbnormalAcross5Agents(t *testing.T) {
	agents := []string{"claude", "codex", "devin", "opencode", "agy"}
	for _, ag := range agents {
		t.Run(ag+"_normal_exit", func(t *testing.T) {
			snap := &herdr.Snapshot{
				Workspaces: []herdr.Workspace{{ID: "w1", Label: "proj", Number: 1}},
				Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: ag, AgentStatus: "exited", Exited: true, ExitCode: intPtr(0)}},
				Agents:     []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: ag, AgentStatus: "exited", Exited: true, ExitCode: intPtr(0)}},
			}
			sum := summarize("s1", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
			if len(sum.Workspaces) != 1 || len(sum.Workspaces[0].Agents) != 1 {
				t.Fatalf("unexpected workspaces: %+v", sum.Workspaces)
			}
			got := sum.Workspaces[0].Agents[0]
			if !got.Exited || got.ExitAbnormal || got.Status != herdr.StatusIdle || got.Failed != "" {
				t.Fatalf("%s normal exit = %+v, want Exited=true ExitAbnormal=false Status=idle Failed=''", ag, got)
			}
		})

		t.Run(ag+"_abnormal_exit_code", func(t *testing.T) {
			snap := &herdr.Snapshot{
				Workspaces: []herdr.Workspace{{ID: "w1", Label: "proj", Number: 1}},
				Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: ag, AgentStatus: "exited", Exited: true, ExitCode: intPtr(1)}},
				Agents:     []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: ag, AgentStatus: "exited", Exited: true, ExitCode: intPtr(1)}},
			}
			sum := summarize("s1", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
			got := sum.Workspaces[0].Agents[0]
			if !got.Exited || !got.ExitAbnormal || got.Status != herdr.StatusDone || got.Failed != "exit_code:1" {
				t.Fatalf("%s abnormal exit = %+v, want Exited=true ExitAbnormal=true Status=done Failed=exit_code:1", ag, got)
			}
		})

		t.Run(ag+"_unknown_exit_defaults_normal", func(t *testing.T) {
			snap := &herdr.Snapshot{
				Workspaces: []herdr.Workspace{{ID: "w1", Label: "proj", Number: 1}},
				Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: ag, AgentStatus: "exited", Exited: true}},
				Agents:     []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: ag, AgentStatus: "exited", Exited: true}},
			}
			sum := summarize("s1", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
			got := sum.Workspaces[0].Agents[0]
			if !got.Exited || got.ExitAbnormal || got.Status != herdr.StatusIdle {
				t.Fatalf("%s unknown exit = %+v, want Exited=true ExitAbnormal=false Status=idle", ag, got)
			}
		})
	}
}

func TestHerdrPaneExitedEventDecoratesSummary(t *testing.T) {
	srv := &Server{cfg: &config.Config{ExitedAgents: true}}

	// Abnormal pane.exited with SIGKILL -> done + failed + Exited + ExitAbnormal.
	srv.noteHerdrPaneEvent("s1", "pane.exited", json.RawMessage(`{"pane_id":"w1:p1","signal":"SIGKILL"}`))
	sum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{{
				PaneID: "w1:p1",
				Agent:  "codex",
				Status: herdr.StatusIdle,
			}},
		}},
	}
	srv.herdrSocks.decorateExits("s1", &sum)
	a := sum.Workspaces[0].Agents[0]
	if !a.Exited || !a.ExitAbnormal || a.Status != herdr.StatusDone || a.Failed != "exit_signal:SIGKILL" {
		t.Fatalf("decorated abnormal exit = %+v", a)
	}

	// pane.closed / pane.removed right after pane.exited must NOT wipe the
	// retained exit info (herdr removes exited panes right after exit).
	srv.noteHerdrPaneEvent("s1", "pane.closed", json.RawMessage(`{"pane_id":"w1:p1"}`))
	sum2 := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID:     "w1",
			Agents: []herdrAgent{},
		}},
	}
	srv.herdrSocks.decorateExits("s1", &sum2)
	if len(sum2.Workspaces[0].Agents) != 1 || !sum2.Workspaces[0].Agents[0].Exited || !sum2.Workspaces[0].Agents[0].ExitAbnormal {
		t.Fatalf("pane.closed should preserve exit info until seen or expired, got %+v", sum2.Workspaces[0].Agents)
	}
	// Starting a new live agent in that pane (different instance) starts clean.
	sum3 := herdrSummary{
		snapEventSeq: srv.herdrSocks.currentEventSeq("s1"),
		Workspaces: []herdrWorkspace{{
			ID:     "w1",
			Agents: []herdrAgent{{PaneID: "w1:p1", TerminalID: "t-new", Agent: "codex", Status: herdr.StatusWorking}},
		}},
	}
	srv.herdrSocks.decorateExits("s1", &sum3)
	var liveNew *herdrAgent
	for i := range sum3.Workspaces[0].Agents {
		if sum3.Workspaces[0].Agents[i].TerminalID == "t-new" {
			liveNew = &sum3.Workspaces[0].Agents[i]
		}
	}
	if liveNew == nil || liveNew.Exited || liveNew.Status != herdr.StatusWorking {
		t.Fatalf("new working agent in same pane should start clean, got %+v", sum3.Workspaces[0].Agents)
	}
}

func TestParseTmuxDeadFieldAndDeadAgentRetention(t *testing.T) {
	// Live parser skips dead panes; watcher parser keeps dead panes with exit status/signal.
	raw := "/tmp/tmux-1000/default\x1f1234\x1f$0\x1fdev\x1f1\x1f@1\x1f0\x1fwork\x1f1\x1f0\x1f0\x1f%1\x1f0\x1f5000\x1f/dev/pts/1\x1fclaude\x1f/work\x1f1\x1f1:137:9\x1f0\x1fbox\x1fClaude Code\n"
	if live := parseTmuxListPanes(raw); len(live) != 0 {
		t.Fatalf("parseTmuxListPanes must skip dead pane, got %+v", live)
	}
	all := parseTmuxListPanesWithDead(raw)
	if len(all) != 1 || !all[0].PaneDead || all[0].DeadStatus == nil || *all[0].DeadStatus != 137 || all[0].DeadSignal != "9" {
		t.Fatalf("parseTmuxListPanesWithDead = %+v", all)
	}

	// Test all 5 agents transitioning from alive -> dead (normal vs abnormal) -> marked seen -> idle.
	for _, ag := range []string{"claude", "codex", "devin", "opencode", "agy"} {
		t.Run(ag+"_tmux_dead_lifecycle", func(t *testing.T) {
			tr := &tmuxSessionTracker{
				primed:              true,
				exitedAgentsEnabled: true,
				sessionID:           "$0",
				sessionName:         "dev",
				serverPID:           "1234",
				panes: map[string]*tmuxPaneState{
					"%1": {
						occupantID: ag + ":100:200",
						serverPID:  "1234",
						agent:      ag,
						pid:        100,
						start:      200,
						status:     herdr.StatusWorking,
						round:      1,
						lastTitle:  "Fix bug",
						lastCwd:    "/work",
						lastWindow: "work",
					},
					"%2": {
						occupantID: ag + ":101:201",
						serverPID:  "1234",
						agent:      ag,
						pid:        101,
						start:      201,
						status:     herdr.StatusDone,
						round:      1,
						lastTitle:  "Done task",
						lastCwd:    "/work",
						lastWindow: "work",
					},
				},
			}
			now := time.Now()
			panes := []tmuxPaneRecord{
				{
					SocketPath: "/tmp/tmux-1000/default", ServerPID: "1234", SessionID: "$0", SessionName: "dev",
					WindowID: "@1", WindowIndex: 0, WindowName: "work", WindowActive: true,
					PaneID: "%1", PaneIndex: 0, PanePID: 5000, PaneTTY: "/dev/pts/1",
					CurrentPath: "/work", PaneActive: true, PaneDead: true, DeadStatus: intPtr(1),
				},
				{
					SocketPath: "/tmp/tmux-1000/default", ServerPID: "1234", SessionID: "$0", SessionName: "dev",
					WindowID: "@1", WindowIndex: 0, WindowName: "work", WindowActive: true,
					PaneID: "%2", PaneIndex: 1, PanePID: 5001, PaneTTY: "/dev/pts/2",
					CurrentPath: "/work", PaneActive: false, PaneDead: true, DeadStatus: intPtr(0),
				},
			}
			// P1-6 (v9 §1/§2): A bare remain-on-exit dead pane WITHOUT wrapper exit
			// evidence must NEVER be adopted as an explicit abnormal exit code!
			res := tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", panes, nil, nil, now.Unix(), now, nil)
			if len(res.summary.Workspaces) != 1 || len(res.summary.Workspaces[0].Agents) != 2 {
				t.Fatalf("expected 2 exited agents, got %+v", res.summary.Workspaces)
			}
			byPane := map[string]herdrAgent{}
			for _, a := range res.summary.Workspaces[0].Agents {
				byPane[a.PaneID] = a
			}
			abnBare := byPane["%1"]
			norm := byPane["%2"]
			if !abnBare.Exited || abnBare.ExitAbnormal || abnBare.Status != herdr.StatusIdle || abnBare.Failed != "" {
				t.Fatalf("%s bare dead pane without wrapper exit must be non-abnormal inferred idle, got %+v", ag, abnBare)
			}
			if !norm.Exited || norm.ExitAbnormal || norm.Status != herdr.StatusIdle || norm.Failed != "" {
				t.Fatalf("%s normal dead pane = %+v", ag, norm)
			}

			// Now deliver explicit exit_code=1 for %1 (simulating verified explicit exit) ->
			// transitions to abnormal done ("Needs you"), then markSeenInst moves to idle.
			tr2 := &tmuxSessionTracker{
				primed:              true,
				exitedAgentsEnabled: true,
				sessionID:           "$0",
				sessionName:         "dev",
				serverPID:           "1234",
				panes: map[string]*tmuxPaneState{
					"%1": {
						occupantID: ag + ":100:200",
						serverPID:  "1234",
						panePID:    5000,
						agent:      ag,
						pid:        100,
						start:      200,
						status:     herdr.StatusWorking,
						round:      1,
						exitTok:    "cexit100000000001",
						lastTitle:  "Fix bug",
						lastCwd:    "/work",
						lastWindow: "work",
					},
				},
			}
			explicitEF := map[string]tmuxExitFileRecord{
				"tok:cexit100000000001": {Token: "cexit100000000001", ServerPID: "1234", PaneID: "%1", PanePID: 5000, ExitCode: intPtr(1)},
			}
			resExp := tr2.applyScanFull("dev", "$0", "1234", "/tmp/tmux-1000/default", panes[:1], nil, nil, now.Unix(), now, nil, nil, nil, explicitEF)
			if len(resExp.summary.Workspaces) != 1 || len(resExp.summary.Workspaces[0].Agents) != 1 {
				t.Fatalf("%s expected 1 explicit exited agent, got %+v", ag, resExp.summary.Workspaces)
			}
			abn := resExp.summary.Workspaces[0].Agents[0]
			if !abn.Exited || !abn.ExitAbnormal || abn.Status != herdr.StatusDone || abn.Failed != "exit_code:1" {
				t.Fatalf("%s explicit abnormal exit = %+v", ag, abn)
			}

			// Mark abnormal exit as seen -> moves from done (Needs you) to idle (normal list, still marked Exited).
			if _, ok := tr2.markSeenInst("%1", abn.InstanceID); !ok {
				t.Fatalf("%s markSeenInst(%q) failed", ag, abn.InstanceID)
			}
			res2 := tr2.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", panes[:1], nil, nil, now.Add(time.Second).Unix(), now.Add(time.Second), nil)
			var abnAfter herdrAgent
			for _, a := range res2.summary.Workspaces[0].Agents {
				if a.PaneID == "%1" {
					abnAfter = a
				}
			}
			if !abnAfter.Exited || !abnAfter.ExitAbnormal || abnAfter.Status != herdr.StatusIdle {
				t.Fatalf("%s abnormal exit after seen = %+v, want Status=idle Exited=true", ag, abnAfter)
			}
		})
	}
}

// Review #1: herdr removes exited panes from subsequent snapshots and emits
// pane_exited without exit reason (v0.9.5) or with signal/code; Corral must
// retain an in-memory exited record until seen (abnormal) or TTL (normal), and
// supersede it when a new agent starts in the same pane.
func TestHerdrExitedAgentRetainedAfterPaneRemoved(t *testing.T) {
	now := exitedTestNow()
	prevNow := exitedNowFn
	exitedNowFn = func() time.Time { return now }
	t.Cleanup(func() { exitedNowFn = prevNow })

	srv := &Server{cfg: &config.Config{ExitedAgents: true}}
	sessID := "sess-herdr-removed-exit"
	times := &agentTimes{at: map[string]agentTime{}}

	// p1 was working -> SIGKILL abnormal; p2 was idle -> no-reason normal exit.
	snapLive := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, Label: "codex-task", Cwd: "/repo", TerminalID: "tid-1"},
			{ID: "w1:p2", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusIdle, Label: "claude-task", Cwd: "/repo", TerminalID: "tid-2"},
		},
	}
	sum1 := summarize("s", snapLive, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sum1)

	srv.noteHerdrPaneEvent(sessID, "pane_exited", json.RawMessage(`{"pane_id":"w1:p1","signal":"SIGKILL"}`))
	srv.noteHerdrPaneEvent(sessID, "pane_removed", json.RawMessage(`{"pane_id":"w1:p1"}`))
	srv.noteHerdrPaneEvent(sessID, "pane_exited", json.RawMessage(`{"pane_id":"w1:p2","workspace_id":"w1"}`))
	srv.noteHerdrPaneEvent(sessID, "pane_removed", json.RawMessage(`{"pane_id":"w1:p2"}`))

	snapEmpty := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}}, EventSeq: srv.herdrSocks.currentEventSeq(sessID)}
	sum2 := summarize("s", snapEmpty, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sum2)

	byPane := map[string]herdrAgent{}
	for _, ws := range sum2.Workspaces {
		for _, a := range ws.Agents {
			byPane[a.PaneID] = a
		}
	}
	p1, ok := byPane["w1:p1"]
	if !ok || !p1.Exited || !p1.ExitAbnormal || p1.Status != herdr.StatusDone || p1.Failed != "exit_signal:SIGKILL" || p1.Agent != "codex" {
		t.Fatalf("removed abnormal pane w1:p1 = %+v (ok=%v)", p1, ok)
	}
	p2, ok := byPane["w1:p2"]
	if !ok || !p2.Exited || p2.ExitAbnormal || p2.Status != herdr.StatusIdle || p2.Failed != "" || p2.Agent != "claude" {
		t.Fatalf("removed idle no-reason pane w1:p2 = %+v (ok=%v)", p2, ok)
	}

	now = now.Add(exitedAgentSeenTTL + time.Second)
	sum3 := summarize("s", snapEmpty, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sum3)
	byPane = map[string]herdrAgent{}
	for _, ws := range sum3.Workspaces {
		for _, a := range ws.Agents {
			byPane[a.PaneID] = a
		}
	}
	if _, exists := byPane["w1:p2"]; exists {
		t.Fatalf("normal exit w1:p2 should be pruned after 24h TTL, got %+v", byPane["w1:p2"])
	}
	if p1After, exists := byPane["w1:p1"]; !exists || p1After.Status != herdr.StatusDone {
		t.Fatalf("unseen abnormal exit w1:p1 must survive 24h TTL until seen or 7d, got %+v (exists=%v)", p1After, exists)
	}

	_, marked, _, err := srv.herdrSocks.markExitSeen(srv, context.Background(), sessID, "w1:p1", p1.InstanceID, p1.Round, p1.Session)
	if err != nil || !marked {
		t.Fatalf("markExitSeen = (%v, %v), want (true, nil)", marked, err)
	}
	sum4 := summarize("s", snapEmpty, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sum4)
	if len(sum4.Workspaces) != 1 || len(sum4.Workspaces[0].Agents) != 1 || sum4.Workspaces[0].Agents[0].Status != herdr.StatusIdle || !sum4.Workspaces[0].Agents[0].Exited || !sum4.Workspaces[0].Agents[0].ExitAbnormal || sum4.Workspaces[0].Agents[0].Failed != "exit_signal:SIGKILL" {
		t.Fatalf("after markExitSeen w1:p1 = %+v", sum4.Workspaces)
	}
	snapRestart := &herdr.Snapshot{
		EventSeq:   srv.herdrSocks.currentEventSeq(sessID),
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: "opencode", AgentStatus: herdr.StatusWorking, Label: "new-task", TerminalID: "tid-9"}},
	}
	sum5 := summarize("s", snapRestart, times, false, true)
	srv.herdrSocks.decorateExits(sessID, &sum5)
	var liveOpencode *herdrAgent
	for i := range sum5.Workspaces[0].Agents {
		if sum5.Workspaces[0].Agents[i].Agent == "opencode" {
			liveOpencode = &sum5.Workspaces[0].Agents[i]
		}
	}
	if liveOpencode == nil || liveOpencode.Exited || liveOpencode.Status != herdr.StatusWorking {
		t.Fatalf("restarted pane w1:p1 should start clean as opencode, got %+v", sum5.Workspaces[0].Agents)
	}
}

// Review #2: default tmux (remain-on-exit=off) deletes the pane when the agent
// exits; Corral retains a server-side exited record without leaving dead tmux
// panes around, prunes normal exits after TTL, keeps abnormal exits until seen,
// and supersedes the record when a new agent starts in that pane.
func TestTmuxDefaultRemainOnExitOffRetainsExitedAgent(t *testing.T) {
	now := exitedTestNow()
	prevNow := exitedNowFn
	exitedNowFn = func() time.Time { return now }
	t.Cleanup(func() { exitedNowFn = prevNow })

	tr := newTmuxSessionTracker()
	tr.exitedAgentsEnabled = true
	paneLive := tmuxPaneRecord{
		SocketPath: "/tmp/tmux-1000/default", ServerPID: "1234", SessionID: "$0", SessionName: "dev",
		WindowID: "@0", WindowIndex: 0, WindowName: "work", WindowActive: true,
		PaneID: "%5", PaneIndex: 0, PanePID: 100, PaneTTY: "/dev/pts/5",
		CurrentCmd: "codex", CurrentPath: "/repo", PaneTitle: "Codex Task",
	}
	proc := &convoProc{pid: 200, start: 50, agent: "codex", sid: "codex-s1", cwd: "/repo", procStatus: "idle"}
	tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneLive}, map[string]*convoProc{tmuxPaneMatchKey("1234", "%5"): proc}, nil, now.UnixMilli(), now, nil)

	now = now.Add(5 * time.Second)
	resGone := tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", nil, nil, nil, now.UnixMilli(), now, nil)
	if len(resGone.summary.Workspaces) != 1 || len(resGone.summary.Workspaces[0].Agents) != 1 {
		t.Fatalf("expected retained exited agent when tmux pane deleted, got %+v", resGone.summary.Workspaces)
	}
	ag := resGone.summary.Workspaces[0].Agents[0]
	if !ag.Exited || ag.ExitAbnormal || ag.Status != herdr.StatusIdle || ag.Agent != "codex" || ag.Title != "Codex Task" {
		t.Fatalf("retained tmux exited agent = %+v", ag)
	}
	now = now.Add(exitedAgentSeenTTL + time.Second)
	resPruned := tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", nil, nil, nil, now.UnixMilli(), now, nil)
	if len(resPruned.summary.Workspaces) != 0 {
		t.Fatalf("expected normal tmux exited agent pruned after 24h TTL, got %+v", resPruned.summary.Workspaces)
	}

	code7 := 7
	tr2 := newTmuxSessionTracker()
	tr2.exitedAgentsEnabled = true
	tr2.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneLive}, map[string]*convoProc{tmuxPaneMatchKey("1234", "%5"): proc}, nil, now.UnixMilli(), now, nil)
	tr2.panes["%5"].exitTok = "crem7000000000005"
	paneDead := paneLive
	paneDead.PaneDead = true
	paneDead.DeadStatus = &code7
	now = now.Add(2 * time.Second)
	// P1-6 (v9): Explicit abnormal exit arrives via verified exit token record
	// (not bare remain-on-exit pane_dead_status), then survives pane close.
	ef7 := map[string]tmuxExitFileRecord{
		"tok:crem7000000000005": {Token: "crem7000000000005", ServerPID: "1234", PaneID: "%5", PanePID: 100, ExitCode: &code7},
	}
	tr2.applyScanFull("dev", "$0", "1234", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneDead}, nil, nil, now.UnixMilli(), now, nil, nil, nil, ef7)
	now = now.Add(2 * time.Second)
	resClosed := tr2.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", nil, nil, nil, now.UnixMilli(), now, nil)
	if len(resClosed.summary.Workspaces) != 1 || len(resClosed.summary.Workspaces[0].Agents) != 1 {
		t.Fatalf("closed abnormal pane must remain in tr.exited: %+v", resClosed.summary.Workspaces)
	}
	agAbn := resClosed.summary.Workspaces[0].Agents[0]
	if !agAbn.Exited || !agAbn.ExitAbnormal || agAbn.Status != herdr.StatusDone || agAbn.Failed != "exit_code:7" {
		t.Fatalf("retained abnormal tmux exited agent = %+v", agAbn)
	}
	if _, changed := tr2.markSeenInst("%5", agAbn.InstanceID); !changed {
		t.Fatal("markSeenInst must mark retained abnormal tmux exit as seen")
	}
	if tr2.exited[agAbn.InstanceID].status != herdr.StatusIdle {
		t.Fatalf("after markSeenInst retained abnormal status = %q, want idle", tr2.exited[agAbn.InstanceID].status)
	}
}

// Round 3: when CORRAL_EXITED_AGENTS is off (default), the exact same event
// sequence across herdr and tmux must match the 9344b4eb baseline:
//   - no exit records retained
//   - no synthetic exited rows generated
//   - seen/unread semantics unchanged
//   - pane_exited ignored; pane_closed clears pane wait/perm state only
//   - dead/disappeared tmux panes are removed immediately (only live agents remain)
func TestExitedAgentsFlagOffMatchesBaseline9344b4eb(t *testing.T) {
	// 1. Herdr path with default flag OFF (cfg.ExitedAgents == false).
	srv := &Server{cfg: &config.Config{ExitedAgents: false}}
	if srv.exitedAgentsEnabled() {
		t.Fatal("default Server must have exitedAgentsEnabled() == false")
	}
	times := &agentTimes{at: map[string]agentTime{}}
	sessID := "sess-baseline-9344b4eb"

	snapLive := &herdr.Snapshot{
		Version: "1",
		Workspaces: []herdr.Workspace{
			{ID: "w1", Label: "work", Number: 1},
		},
		Panes: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusWorking, Label: "codex-task", Cwd: "/repo", TerminalID: "tid-1"},
			{ID: "w1:p2", WorkspaceID: "w1", Agent: "claude", AgentStatus: "exited", Exited: true, ExitCode: intPtr(1), Label: "claude-crashed", Cwd: "/repo", TerminalID: "tid-2"},
		},
	}
	// In 9344b4eb, summarize passed through p.AgentStatus verbatim without
	// setting Exited / ExitAbnormal / Failed or mutating status to done/idle.
	sumLive := summarize("dev", snapLive, times, false, srv.exitedAgentsEnabled())
	if len(sumLive.Workspaces) != 1 || len(sumLive.Workspaces[0].Agents) != 2 {
		t.Fatalf("baseline live summary unexpected: %+v", sumLive.Workspaces)
	}
	ag2 := sumLive.Workspaces[0].Agents[1]
	if ag2.Exited || ag2.ExitAbnormal || ag2.Failed != "" || ag2.Status != "exited" {
		t.Fatalf("flag OFF must match 9344b4eb summarize (no Exited/ExitAbnormal/Failed/Status rewrite), got %+v", ag2)
	}

	// Send pane_exited + pane_removed events with flag OFF.
	srv.noteHerdrPaneEvent(sessID, "pane_exited", json.RawMessage(`{"pane_id":"w1:p1","signal":"SIGKILL"}`))
	srv.noteHerdrPaneEvent(sessID, "pane_removed", json.RawMessage(`{"pane_id":"w1:p1"}`))
	if len(srv.herdrSocks.exitTrack) != 0 {
		t.Fatalf("flag OFF must not retain herdr exit records, got %+v", srv.herdrSocks.exitTrack)
	}
	// Next snapshot after pane removal has 0 agents, matching 9344b4eb.
	snapEmpty := &herdr.Snapshot{Version: "2", Workspaces: []herdr.Workspace{{ID: "w1", Label: "work", Number: 1}}}
	sumEmpty := summarize("dev", snapEmpty, times, false, srv.exitedAgentsEnabled())
	if srv.exitedAgentsEnabled() {
		srv.herdrSocks.decorateExits(sessID, &sumEmpty)
	}
	if len(sumEmpty.Workspaces) != 1 || len(sumEmpty.Workspaces[0].Agents) != 0 {
		t.Fatalf("flag OFF must not synthesize exited herdr rows after removal, got %+v", sumEmpty.Workspaces)
	}

	// 2. Tmux path with default flag OFF (tr.exitedAgentsEnabled == false).
	now := exitedTestNow()
	tr := newTmuxSessionTracker()
	if tr.exitedAgentsEnabled {
		t.Fatal("default tmuxSessionTracker must have exitedAgentsEnabled == false")
	}
	paneLive := tmuxPaneRecord{
		SocketPath: "/tmp/tmux-1000/default", ServerPID: "1234", SessionID: "$0", SessionName: "dev",
		WindowID: "@0", WindowIndex: 0, WindowName: "work", WindowActive: true,
		PaneID: "%5", PaneIndex: 0, PanePID: 100, PaneTTY: "/dev/pts/5",
		CurrentCmd: "codex", CurrentPath: "/repo", PaneTitle: "Codex Task",
	}
	proc := &convoProc{pid: 200, start: 50, agent: "codex", sid: "codex-s1", cwd: "/repo", procStatus: "busy"}
	tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneLive}, map[string]*convoProc{tmuxPaneMatchKey("1234", "%5"): proc}, nil, now.UnixMilli(), now, nil)

	// Dead pane with exit code 7 arrives: with flag OFF it is ignored and emits gone, leaving 0 workspaces (matching 9344b4eb).
	code7 := 7
	paneDead := paneLive
	paneDead.PaneDead = true
	paneDead.DeadStatus = &code7
	now = now.Add(2 * time.Second)
	resDead := tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", []tmuxPaneRecord{paneDead}, nil, nil, now.UnixMilli(), now, nil)
	if len(resDead.summary.Workspaces) != 0 {
		t.Fatalf("flag OFF must not retain dead tmux pane as exited row, got %+v", resDead.summary.Workspaces)
	}
	if len(resDead.transitions) != 1 || resDead.transitions[0].tr.To != herdr.StatusGone {
		t.Fatalf("flag OFF must still emit gone transition like 9344b4eb, got %+v", resDead.transitions)
	}
	if len(tr.exited) != 0 {
		t.Fatalf("flag OFF must not populate tr.exited, got %+v", tr.exited)
	}
}

// Round 4 #1: when CORRAL_EXITED_AGENTS is off, the tmux list-panes format
// string must match 9344b4eb byte-for-byte (no pane_dead_status/pane_dead_signal).
func TestRound4_1_TmuxListPanesFormatMatches9344b4ebWhenFlagOff(t *testing.T) {
	const want9344b4eb = `tcmd list-panes -a -F "#{socket_path}${us}#{pid}${us}#{session_id}${us}#{session_name}${us}#{session_attached}${us}#{window_id}${us}#{window_index}${us}#{window_name}${us}#{window_active}${us}#{window_zoomed_flag}${us}#{?automatic-rename,1,0}${us}#{pane_id}${us}#{pane_index}${us}#{pane_pid}${us}#{pane_tty}${us}#{pane_current_command}${us}#{pane_current_path}${us}#{pane_active}${us}#{pane_dead}${us}#{?@corral_ephemeral,1,0}${us}#{host_short}${us}#{pane_title}"`
	offCmd := convoLocateTmuxAllWithSocketAndExits("", false)
	if !strings.Contains(offCmd, want9344b4eb) {
		t.Fatalf("flag OFF list-panes format does not match 9344b4eb verbatim:\n%s", offCmd)
	}
	if strings.Contains(offCmd, "pane_dead_status") || strings.Contains(offCmd, "pane_dead_signal") {
		t.Fatalf("flag OFF list-panes must not query pane_dead_status/pane_dead_signal")
	}
	if defCmd := convoLocateTmuxAllCommand(); defCmd != offCmd {
		t.Fatalf("default convoLocateTmuxAllCommand() must match flag-OFF command")
	}

	onCmd := convoLocateTmuxAllWithSocketAndExits("", true)
	if !strings.Contains(onCmd, `#{?pane_dead,1:#{pane_dead_status}:#{pane_dead_signal},0}`) {
		t.Fatalf("flag ON list-panes must query pane_dead_status/pane_dead_signal:\n%s", onCmd)
	}
	for _, removed := range []string{"@corral_exit_tok", "@corral_orig_pid", "@corral_starting", "@corral_start_until", "run-shell ':'"} {
		if strings.Contains(onCmd, removed) {
			t.Fatalf("v9 flag ON list-panes must NOT contain removed hook/option %q:\n%s", removed, onCmd)
		}
	}
}

// Round 4 #2: pane_closed / pane_removed / pane_exited with unexpected field
// types (such as string "exit_code":"1" or unparseable exit_code) must NEVER
// fail unmarshaling or skip wait/permission cleanup whether the flag is OFF or ON.
func TestRound4_2_HerdrPaneEventTolerantDecodeCleanup(t *testing.T) {
	seedWait := func(srv *Server, sessID, paneID string) string {
		tag := srv.paneAlertTagByID(sessID, paneID)
		srv.waitAlerts.mu.Lock()
		if srv.waitAlerts.lastInput == nil {
			srv.waitAlerts.lastInput = map[string]time.Time{}
		}
		srv.waitAlerts.lastInput[tag] = time.Now()
		srv.waitAlerts.mu.Unlock()
		return tag
	}
	hasWait := func(srv *Server, tag string) bool {
		srv.waitAlerts.mu.Lock()
		defer srv.waitAlerts.mu.Unlock()
		_, ok := srv.waitAlerts.lastInput[tag]
		return ok
	}

	const sessID = "sess12345678"
	const paneID = "w1:p1"

	// Flag OFF: pane_closed & pane_removed with string "exit_code":"1" still clean up.
	for _, ev := range []string{"pane_closed", "pane_removed"} {
		srvOff := &Server{cfg: &config.Config{ExitedAgents: false}}
		tag := seedWait(srvOff, sessID, paneID)
		srvOff.noteHerdrPaneEvent(sessID, ev, json.RawMessage(`{"pane_id":"w1:p1","exit_code":"1"}`))
		if hasWait(srvOff, tag) {
			t.Fatalf("flag OFF %s with string exit_code failed to clear wait state", ev)
		}
	}

	// Flag ON: pane_closed / pane_removed with string exit_code still clean up,
	// AND pane_exited tolerates string "1", numeric 1, and invalid "oops".
	for _, tc := range []struct {
		name         string
		ev           string
		payload      string
		wantRecord   bool
		wantAbnormal bool
	}{
		{"closed_string_exit_code", "pane_closed", `{"pane_id":"w1:p1","exit_code":"1"}`, false, false},
		{"removed_string_exit_code", "pane_removed", `{"pane":{"pane_id":"w1:p1","exit_code":"1"}}`, false, false},
		{"exited_string_exit_code", "pane_exited", `{"pane_id":"w1:p1","exit_code":"1"}`, true, true},
		{"exited_int_exit_code", "pane_exited", `{"pane_id":"w1:p1","exit_code":1}`, true, true},
		{"exited_bad_exit_code", "pane_exited", `{"pane_id":"w1:p1","exit_code":"oops"}`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srvOn := &Server{cfg: &config.Config{ExitedAgents: true}}
			tag := seedWait(srvOn, sessID, paneID)
			srvOn.noteHerdrPaneEvent(sessID, tc.ev, json.RawMessage(tc.payload))
			if hasWait(srvOn, tag) {
				t.Fatalf("%s: failed to clear wait state", tc.name)
			}
			if tc.wantRecord {
				srvOn.herdrSocks.mu.Lock()
				tr := srvOn.herdrSocks.exitTrack[sessID]
				var pend *herdrPendingExit
				if tr != nil {
					pend = tr.pending["pane:"+paneID]
				}
				srvOn.herdrSocks.mu.Unlock()
				if pend == nil {
					t.Fatalf("%s: expected recorded pending exit", tc.name)
				}
				abn, _, _ := classifyAgentExitDetailed(pend.code, pend.signal, pend.reason, false)
				if abn != tc.wantAbnormal {
					t.Fatalf("%s: abnormal=%v, want %v (pend=%+v)", tc.name, abn, tc.wantAbnormal, pend)
				}
			}
		})
	}
}
