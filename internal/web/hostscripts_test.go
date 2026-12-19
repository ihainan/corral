package web

import (
	"os/exec"
	"strings"
	"testing"
)

// The scripts run on hosts parse, in the shell they are run with there
// ("sh -c '…'"): a quote too many in one of them breaks every part of it
// on every host, and nothing else would say so before a host did.
func TestHostScriptsParse(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh here")
	}
	cmds := map[string]string{
		"host caps":                 hostCapsCommand("deadbeef0123"),
		"locate herdr":              convoLocateCommand("herdr", "", ""),
		"locate pids":               convoLocatePidsCommand(50, []int{100, 200}),
		"locate tmux":               convoLocateCommand("tmux", "main", "%1"),
		"locate tmux all":           convoLocateTmuxAllCommand(),
		"locate tmux all sock":      convoLocateTmuxAllWithSocket("/tmp/tmux-1000/default"),
		"check tmux pane":           tmuxCheckPaneCommand("/tmp/tmux-1000/default", "main", "$0", "504", "%1"),
		"tmux wait screen":          tmuxReadPaneScreenCommand("$0", "504", "/tmp/tmux-1000/default", "%1"),
		"resolve tmux id":           tmuxResolveSessionIDCommand("main"),
		"tmux prefix":               tmuxPrefixCommand("main"),
		"tmux prefix global":        tmuxPrefixCommand(""),
		"rename tmux":               tmuxRenameCommand("main", "work-2", "$0"),
		"rename tmux missing id":    tmuxRenameCommand("main", "work-2", ""),
		"tmux pane env":             tmuxPaneEnvironCommand("main", "$0", "%1"),
		"tmux pane env unbound":     tmuxPaneEnvironCommand("main", "", "%1"),
		"tmux pane inspect":         tmuxPaneInspectCommand("main", "$0", "%1"),
		"tmux pane inspect unbound": tmuxPaneInspectCommand("main", "", "%1"),
		"fresh status":              freshStatusCommand(123),
		"line alive":                lineAliveCommand(123, 456),
		"bg tail":                   bgTailCommand([]string{"11111111-2222-4333-8444-555555555501"}, 4096),
		"cmd scan":                  cmdScanCommand("w:11111111-2222-4333-8444-555555555501"),
		"subscan claude":            subScanCommand("/home/u/.claude/projects/-w/11111111-2222-4333-8444-555555555501", true),
		"subscan agy":               agySubScanCommand("/home/u/.gemini/antigravity-cli/brain/11111111-2222-4333-8444-555555555501/.system_generated/logs/transcript_full.jsonl", []string{"11111111-2222-4333-8444-555555555502:1700000000", "11111111-2222-4333-8444-555555555503:idle"}, true),
		"fork find claude":          forkFindCommand("claude", "11111111-2222-4333-8444-555555555501"),
		"logs wrote claude":         logsWroteCommand([]string{"claude:11111111-2222-4333-8444-555555555501"}) + "; " + hostNowCommand,
		"gated herdr":               convoGatedCommand("free", "herdr", "", "w1:p1", "/tmp/herdr.sock", 100, 200, "11111111-2222-4333-8444-555555555501", 0, []string{"enter"}, 0),
		"gated tmux":                convoGatedWithTmux("free", "tmux", "main", "%1", "", 100, 200, "11111111-2222-4333-8444-555555555501", "keys", []string{"Up", "Enter"}, 0, tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"}),
		"rewind check herdr":        claudeRewindCheckSh("herdr", "w1:p1", "/tmp/herdr.sock", "", 100, 200, "11111111-2222-4333-8444-555555555501"),
		"rewind check tmux":         claudeRewindCheckShWithTmux("tmux", "%1", "", "9001", 100, 200, "11111111-2222-4333-8444-555555555501", tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"}),
		"rewind tmux pane":          claudeRewindTmuxPaneShWithIdentity("%1", tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"}),
		"side question":             sideQuestionCommand(100, 200, "11111111-2222-4333-8444-555555555501", "claude-opus-5-5", "f00d"),
		"tmux claude fork":          agentTmuxCmd("fork-1", "/tmp/work", "claude", "/tmp/my cfg/.claude-alt", agentStart{resume: "11111111-2222-4333-8444-555555555501"}),
		"screen":                    convoScreenCommand("herdr", "w1:p1", "/tmp/herdr.sock"),
		"screen tmux":               convoScreenCommandWithTmux("tmux", "%1", "", tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"}),
		"screen color tmux":         convoColorScreenCommandWithTmux("tmux", "%1", "", tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"}),
		"screen joined":             convoScreenJoinedCommandWithTmux("tmux", "%1", "", tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"}),
		"tmux cwd id":               tmuxCwdCommandWithIdentity("main", tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"}),
		"tmux pane cwd id":          tmuxPaneCwdCommandWithIdentity("main", "%1", tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"}),
		"tmux fg id":                tmuxForegroundCommandWithIdentity("main", tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"}),
		"codex title tmux":          codexTitleCommandWithTmux("%1", tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"}),
		"tails":                     convoTailsCommand([]string{"/home/u/.claude/projects/-w/a.jsonl"}),
		"title":                     convoTitleCommand("/home/u/.claude/projects/-w/a.jsonl", "11111111-2222-4333-8444-555555555501", 4096),
		"complete":                  completeCommand("/home/u/proj"),
		"opencode read":             ocQueryCommand("/home/u/.local/share/opencode/opencode.db", "tail", "ses_x"),
		"opencode callcheck":        ocQueryCommand("/home/u/.local/share/opencode/opencode.db", "callcheck", "ses_x", "call_1"),
		"devin read":                dvQueryCommand("/home/u/.local/share/devin/cli/sessions.db", "tail", "x-y", "200"),
		"codex models cache":        codexModelsCacheCommand(123),
		"fresh proc model claude":   freshProcModelCommand("claude", 123, 456),
		"fresh proc model codex":    freshProcModelCommand("codex", 123, 456),
		"fresh proc model agy":      freshProcModelCommand("agy", 123, 456),
		"herdr reply probe":         herdrReplyClaudeProbeCommand("/tmp/herdr.sock", "w1:p1", "11111111-2222-4333-8444-555555555501", 4096),
		"agent worktree batch":      agentWorktreeBatchCommand([]string{"/home/u/repo", "~/wt/a"}),
		"tmux check live and exits": tmuxCheckLiveAndReadExitTokensCommand("", "$0", []string{"c0123456789abcdef"}, []string{"cfedcba9876543210"}),
		"tmux delete exit tokens":   tmuxDeleteExitTokensCommand([]string{"c0123456789abcdef"}),
	}
	shells := []string{sh}
	if dash, err := exec.LookPath("dash"); err == nil && dash != sh {
		shells = append(shells, dash)
	}
	if bash, err := exec.LookPath("bash"); err == nil && bash != sh {
		shells = append(shells, bash)
	}
	for name, cmd := range cmds {
		// Linux MAX_ARG_STRLEN is 131072 bytes per argv element; keep every
		// remote command safely under 120 KiB so `sh -c <cmd>` never fails
		// with E2BIG ("argument list too long") even with longer session/socket names.
		if len(cmd) >= 120*1024 {
			t.Errorf("%s: command length %d exceeds 120 KiB safety budget (Linux MAX_ARG_STRLEN=131072)", name, len(cmd))
		}
		for _, bin := range shells {
			// (Read, not run: "sh -n", a script's quoting undone by the shell
			// around it; a command line itself as it is.)
			check := exec.Command(bin, "-n", "-c", cmd)
			if rest, ok := strings.CutPrefix(cmd, "sh -c "); ok {
				check = exec.Command(bin, "-c", bin+" -n -c "+rest)
			}
			if out, err := check.CombinedOutput(); err != nil {
				t.Errorf("%s (%s): does not parse: %v %s", name, bin, err, out)
			}
		}
	}
}
