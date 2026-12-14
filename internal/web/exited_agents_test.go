package web

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/herdr"
)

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
		{"unknown exit (no metadata) defaults to normal", nil, "", "", false, ""},
		{"non-zero exit code 1", intPtr(1), "", "", true, "exit_code:1"},
		{"non-zero exit code 137", intPtr(137), "", "", true, "exit_code:137"},
		{"killed by SIGKILL", nil, "SIGKILL", "", true, "exit_signal:SIGKILL"},
		{"killed by numeric signal 9", intPtr(137), "9", "", true, "exit_signal:9"},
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
			sum := summarize("s1", snap, &agentTimes{at: map[string]agentTime{}}, false)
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
			sum := summarize("s1", snap, &agentTimes{at: map[string]agentTime{}}, false)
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
			sum := summarize("s1", snap, &agentTimes{at: map[string]agentTime{}}, false)
			got := sum.Workspaces[0].Agents[0]
			if !got.Exited || got.ExitAbnormal || got.Status != herdr.StatusIdle {
				t.Fatalf("%s unknown exit = %+v, want Exited=true ExitAbnormal=false Status=idle", ag, got)
			}
		})
	}
}

func TestHerdrPaneExitedEventDecoratesSummary(t *testing.T) {
	srv := &Server{}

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

	// pane.closed clears the stored exit state.
	srv.noteHerdrPaneEvent("s1", "pane.closed", json.RawMessage(`{"pane_id":"w1:p1"}`))
	sum2 := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID:     "w1",
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "codex", Status: herdr.StatusIdle}},
		}},
	}
	srv.herdrSocks.decorateExits("s1", &sum2)
	if sum2.Workspaces[0].Agents[0].Exited {
		t.Fatalf("pane.closed should clear exit info, got %+v", sum2.Workspaces[0].Agents[0])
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
				primed:      true,
				sessionID:   "$0",
				sessionName: "dev",
				serverPID:   "1234",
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
			res := tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", panes, nil, nil, now.Unix(), now, nil)
			if len(res.summary.Workspaces) != 1 || len(res.summary.Workspaces[0].Agents) != 2 {
				t.Fatalf("expected 2 exited agents, got %+v", res.summary.Workspaces)
			}
			abn := res.summary.Workspaces[0].Agents[0]
			norm := res.summary.Workspaces[0].Agents[1]
			if !abn.Exited || !abn.ExitAbnormal || abn.Status != herdr.StatusDone || abn.Failed != "exit_code:1" {
				t.Fatalf("%s abnormal dead pane = %+v", ag, abn)
			}
			if !norm.Exited || norm.ExitAbnormal || norm.Status != herdr.StatusIdle || norm.Failed != "" {
				t.Fatalf("%s normal dead pane = %+v", ag, norm)
			}

			// Mark abnormal pane as seen -> moves from done (Needs you) to idle (normal list, still marked Exited).
			tr.panes["%1"].seenRound = abn.Round
			res2 := tr.applyScan("dev", "$0", "1234", "/tmp/tmux-1000/default", panes, nil, nil, now.Add(time.Second).Unix(), now.Add(time.Second), nil)
			abnAfter := res2.summary.Workspaces[0].Agents[0]
			if !abnAfter.Exited || !abnAfter.ExitAbnormal || abnAfter.Status != herdr.StatusIdle {
				t.Fatalf("%s abnormal dead pane after seen = %+v, want Status=idle Exited=true", ag, abnAfter)
			}
		})
	}
}
